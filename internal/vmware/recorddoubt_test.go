package vmware

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

func (f *fakeVC) now() string {
	return f.began.Add(f.ahead + time.Duration(f.clock)*time.Minute).Format(time.RFC3339)
}

// revert sets a VM back to a snapshot, as vCenter tells it.
func (f *fakeVC) revert(vm string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.clock++
	if f.reverts == nil {
		f.reverts = map[string][]string{}
	}
	f.reverts[vm] = append(f.reverts[vm], f.now())
}

func (f *fakeVC) events(w http.ResponseWriter, req *node) (string, bool) {
	fi := req.child("filter")
	if f.deny["events"] {
		writeFault(w, "NoPermission", "Permission to perform this operation was denied.", "")
		return "", true
	}
	if fi.str("eventTypeId") != "com.vmware.vc.vm.VmStateRevertedToSnapshot" || fi.str("entity", "recursion") != "self" || fi.str("time", "beginTime") == "" {
		f.t.Errorf("QueryEvents asked too much: %s", fi.encode("filter"))
	}
	var b strings.Builder
	for _, at := range f.reverts[fi.child("entity").child("entity").ref().Value] {
		if at >= fi.str("time", "beginTime") {
			b.WriteString(`<returnval xsi:type="EventEx"><key>7</key><createdTime>` + at + `</createdTime><eventTypeId>com.vmware.vc.vm.VmStateRevertedToSnapshot</eventTypeId></returnval>`)
		}
	}
	return b.String(), false
}

// judged opens the VM as a copy does and has every disk judge its record
// against what the copy before left; it returns the kinds of doubt and the
// words, by device key, and keeps what the next copy needs.
type judged struct {
	t    *testing.T
	c    *Client
	last map[int32]transfer.RecordPoint
}

func (j *judged) copy(o Options) (kinds map[int32]string, why string, notes string) {
	j.t.Helper()
	o.EnableCBT = true
	s, err := j.c.Open("vm-1", o)
	if err != nil {
		j.t.Fatal(err)
	}
	kinds = map[int32]string{}
	next := map[int32]transfer.RecordPoint{}
	for _, sd := range s.Disks {
		d := sd.(*Disk)
		was := j.last[d.DeviceKey()]
		doubt, kept := d.JudgeRecord(was)
		if doubt.Why != "" {
			kinds[d.DeviceKey()] = doubt.Kind
			why = doubt.Why
		}
		if _, ok := d.Allocated(); ok != (o.SkipUnused && doubt.Why == "") {
			j.t.Errorf("%s, doubt %q: its list of areas in use is used: %v", d.info.Name, doubt.Kind, ok)
		}
		tok := d.ChangeToken()
		if tok == "" {
			tok = was.Token // as the copy engine keeps it for a powered-off VM
		}
		next[d.DeviceKey()] = transfer.RecordPoint{Token: tok, Size: d.size, Kept: kept}
	}
	j.last = next
	if err := s.Close(); err != nil {
		j.t.Fatal(err)
	}
	return kinds, why, strings.Join(s.Machine.Notes, "\n") + s.TrackingReset()
}

func judging(t *testing.T) (*fakeVC, *fakeVM, *judged) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	f.cbtSince = map[string]map[int][]transfer.Extent{}
	return f, vm, &judged{t: t, c: connect(t, f)}
}

// VMware's tracking left writes out after a disk was resized (ESX 4 and 5,
// ESXi 8.0 U2) and gave no error. The size counts, not the release; the doubt
// is about that disk's tracking and ends when the tracking is started anew.
func TestTrackingIsNotTrustedAfterADiskWasResized(t *testing.T) {
	f, vm, j := judging(t)
	for i := 0; i < 2; i++ {
		if k, _, _ := j.copy(Options{}); len(k) != 0 {
			t.Fatalf("copy %d of a VM nothing happened to: %v", i, k)
		}
	}
	f.addDiskFiles("datastore 1", "web01/web01_1.vmdk", append(randDisk(size2, 2), make([]byte, 1<<20)...))
	f.mu.Lock()
	for i := range vm.disks {
		if vm.disks[i].key == 2001 {
			vm.disks[i].capacity += 1 << 20
		}
	}
	f.mu.Unlock()
	for i := 0; i < 3; i++ {
		// Not once only: the defect is in the tracking.
		if k, why, _ := j.copy(Options{SkipUnused: true}); len(k) != 1 || k[2001] != "resized" || !strings.Contains(why, "Hard disk 2 was resized") {
			t.Fatalf("copy %d after the disk was resized: %v %q", i, k, why)
		}
	}
	if k, _, _ := j.copy(Options{ResetCBT: true}); len(k) != 0 {
		t.Fatalf("after the tracking was started anew: %v", k)
	}
	if k, _, _ := j.copy(Options{}); len(k) != 0 {
		t.Fatalf("one copy later: %v", k)
	}
}

// The same for a memo of a reader that kept no word yet: it has the size and
// the change id.
func TestAResizedDiskIsSeenWithAnOlderMemo(t *testing.T) {
	_, vm, j := judging(t)
	j.copy(Options{})
	for k, p := range j.last {
		p.Kept = ""
		if k == 2001 {
			p.Size -= 1 << 20
		}
		j.last[k] = p
	}
	if k, _, _ := j.copy(Options{}); len(k) != 1 || k[2001] != "resized" {
		t.Fatalf("%v", k)
	}
	if vm.cbtOff != 0 {
		t.Fatal("the tracking was touched without an order")
	}
}

// A VM that was set back to a snapshot: vCenter has an event of it, and
// without vCenter the number of the change id went back. (ESXi 5.1 to 6.0
// kept the tracking and its wrong answers.)
func TestTrackingIsNotTrustedAfterARevert(t *testing.T) {
	f, vm, j := judging(t)
	j.copy(Options{})
	j.copy(Options{})
	f.revert("vm-other")
	if k, _, _ := j.copy(Options{}); len(k) != 0 {
		t.Fatalf("another VM's revert: %v", k)
	}
	f.revert("vm-1")
	for i := 0; i < 2; i++ {
		if k, why, _ := j.copy(Options{}); len(k) != 3 || k[2000] != "reverted" || !strings.Contains(why, "set back to a snapshot") {
			t.Fatalf("copy %d after the revert: %v %q", i, k, why)
		}
	}
	if n := f.count("QueryEvents"); n > 5 {
		t.Fatalf("vCenter's events were asked %d times for 5 copies", n)
	}
	if k, _, _ := j.copy(Options{ResetCBT: true}); len(k) != 0 {
		t.Fatalf("after the tracking was started anew: %v", k)
	}
	if k, _, _ := j.copy(Options{}); len(k) != 0 {
		t.Fatalf("the revert of before that counts again: %v", k)
	}

	// No events to be had: the number tells.
	f.mu.Lock()
	f.deny = map[string]bool{"events": true}
	vm.changeGen = 1
	f.mu.Unlock()
	if k, _, _ := j.copy(Options{}); k[2000] != "reverted" {
		t.Fatalf("a change number that went back: %v", k)
	}
	// A powered-off VM names no change id of its own; the doubt stays.
	f.mu.Lock()
	vm.power, vm.noOwnChangeID = "poweredOff", true
	f.mu.Unlock()
	if k, _, _ := j.copy(Options{}); k[2000] != "reverted" {
		t.Fatalf("powered off: %v", k)
	}
}

// ESXi 6.0 before build 3247720 leaves writes out after any snapshot's
// removal, which is how every copy ends. Nothing tells of it but the build:
// tracking is not switched on there, not reset there, and one that is on is
// not trusted, also not when the host is updated, until it is started anew.
func TestTrackingOnAnEarlyESXi60(t *testing.T) {
	f, vm, j := judging(t)
	host := func(version, build string) {
		f.mu.Lock()
		f.extra["host-9"] = map[string]string{"summary.config.product": val("AboutInfo", "<name>VMware ESXi</name><version>"+version+"</version><build>"+build+"</build>")}
		f.mu.Unlock()
	}
	host("6.0.0", "3029758")
	k, why, notes := j.copy(Options{})
	if vm.cbtAsked != 0 || len(k) != 3 || k[2000] != "host" || !strings.Contains(why, "3247720") || !strings.Contains(notes, "was not switched on") {
		t.Fatalf("switched on %d time(s), %v, %q, notes %q", vm.cbtAsked, k, why, notes)
	}
	f.mu.Lock()
	vm.cbt = true // another program switched it on
	f.mu.Unlock()
	if k, _, _ = j.copy(Options{}); k[2000] != "host" {
		t.Fatalf("tracking that is on: %v", k)
	}
	if k, _, notes = j.copy(Options{ResetCBT: true}); vm.cbtOff != 0 || k[2000] != "host" || !strings.Contains(notes, "it would change nothing") {
		t.Fatalf("a reset there: off %d time(s), %v, %q", vm.cbtOff, k, notes)
	}
	host("6.0.0", "3247720")
	if k, why, _ = j.copy(Options{}); k[2000] != "host-was" || !strings.Contains(why, "reset the tracking") {
		t.Fatalf("the host was updated, the tracking is the old one: %v %q", k, why)
	}
	if k, _, _ = j.copy(Options{ResetCBT: true}); vm.cbtOff != 1 || len(k) != 0 {
		t.Fatalf("after the reset: off %d time(s), %v", vm.cbtOff, k)
	}
	for _, h := range [][2]string{{"6.5.0", "4564106"}, {"5.5.0", "1331820"}, {"6.0.0", ""}} {
		host(h[0], h[1])
		if k, _, _ = j.copy(Options{}); len(k) != 0 {
			t.Fatalf("host %v: %v", h, k)
		}
	}
}

// vCenter does not answer the question for a revert, or for its clock: the
// next copy asks about the whole time, and not only since the copy that did
// not learn it.
func TestARevertIsAskedForUntilVCenterAnswers(t *testing.T) {
	for _, silent := range []string{"events", "clock"} {
		f, _, j := judging(t)
		j.copy(Options{})
		deny := func(on bool) {
			f.mu.Lock()
			f.deny = map[string]bool{silent: on}
			f.mu.Unlock()
		}
		if silent == "events" {
			f.revert("vm-1")
			deny(true)
			j.copy(Options{})
		} else {
			deny(true)
			j.copy(Options{})
			f.revert("vm-1")
		}
		deny(false)
		if k, _, _ := j.copy(Options{}); k[2000] != "reverted" {
			t.Fatalf("no answer from the %s once, and the revert is forgotten: %v", silent, k)
		}
	}
}

// A copy that does not look at the tracking (it is told not to use it) says
// nothing against it: what happened before that copy is found by the next one
// that looks.
func TestAnEventBeforeACopyWithoutTheRecord(t *testing.T) {
	f, vm, j := judging(t)
	j.copy(Options{})
	f.addDiskFiles("datastore 1", "web01/web01_1.vmdk", append(randDisk(size2, 2), make([]byte, 1<<20)...))
	f.mu.Lock()
	for i := range vm.disks {
		if vm.disks[i].key == 2001 {
			vm.disks[i].capacity += 1 << 20
		}
	}
	f.mu.Unlock()
	if k, _, _ := j.copy(Options{IgnoreCBT: true}); len(k) != 0 {
		t.Fatalf("not looked at: %v", k)
	}
	if k, _, _ := j.copy(Options{}); len(k) != 1 || k[2001] != "resized" {
		t.Fatalf("resized before the copy that did not look: %v", k)
	}
	if d := (&Disk{}); d.RecordID("52 aa/9") != "52 aa" || d.RecordID("") != "" {
		t.Fatal("the name of a tracking")
	}
}
