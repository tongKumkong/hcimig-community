package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

const (
	siteWas = "203.0.113.9"  // a branch's line before a power cut
	siteNow = "198.51.100.7" // and after it
	aBoard  = "4c4c4544-0042-4a10-8053-b7c04f4d3732"
	bBoard  = "4c4c4544-0042-4a10-8053-b7c04f4d3733"
	aDisk   = "naa.5000c500a1b2c3d4"
)

// A branch's Hyper-V host reads its VMs for the manager in the head office. Its line
// gets another public address: every reader that starts afterwards comes from there, and
// was refused.
func TestReadersOfASiteWithAnotherAddress(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	hv := hostWith(t, m, "HV01", siteWas, collector.HostVM{ID: movedVM, Name: "erp-hv", State: "Running", Generation: 2})
	reader := func(from string) (*Node, error) {
		code, _, err := m.childCode(hv, movedVM)
		if err != nil {
			t.Fatal(err)
		}
		return m.registerWith(&RegisterReq{Kind: "agent", Name: "erp-hv", Via: "HV01", VMRef: movedVM, Machine: &inventory.Machine{Platform: "hyperv", Firmware: "uefi",
			Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}}, from, code, false)
	}
	src, err := reader(siteWas)
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Also at once: its host knows whether the one before still runs.
	for _, at := range []struct {
		from   string
		silent bool
	}{{siteNow, false}, {siteWas, true}} {
		if at.silent {
			nodeSilent(m, src.ID)
		}
		again, err := reader(at.from)
		if err != nil || again != src || again.JobID != j.ID {
			t.Fatalf("the reader from %s: %+v, %v", at.from, again, err)
		}
	}
	if log := logOf(j); strings.Count(log, "the source reports from another address now: "+siteNow+", before "+siteWas+" (its reader was started by HV01)") != 1 {
		t.Errorf("the record:\n%s", log)
	}
}

// elseWorld: a server at a branch, started from the boot image, with a migration.
type elseWorld struct {
	*againWorld
	code string // of its stick
	src  *Node
}

func bootReq(name, board, mac string, disks ...inventory.Disk) *RegisterReq {
	return &RegisterReq{Kind: "agent", Name: name, Version: "test", MACs: []string{mac}, Board: board, IPs: []string{"192.168.1.20"}, Machine: &inventory.Machine{Hostname: name, Platform: "windows",
		BootImage: true, Disks: disks, NICs: []inventory.NIC{{Name: "eth0", MAC: mac}}}}
}

func newElseWorld(t *testing.T, r *RegisterReq) *elseWorld {
	w := &elseWorld{againWorld: newAgainWorld(t)}
	w.code = w.command("")
	n, err := w.m.registerWith(r, siteWas, w.code, false)
	if err != nil {
		t.Fatal(err)
	}
	w.src = n
	w.m.locked(func() {
		w.j = &Job{ID: "site7", Name: "site-7", State: "failed", SourceNode: n.ID, PassNo: 1}
		n.JobID, w.m.Jobs["site7"] = "site7", w.j
		w.m.track(w.j)
	})
	return w
}

func ownDisk(id string) inventory.Disk {
	return inventory.Disk{Name: "sda", Path: "/dev/sda", Place: id, Size: 400 << 30}
}

// The site has no power for ten minutes in the middle of a first copy of days. The
// server starts from its stick again, and the line has another address.
func TestAServerComesBackFromAnotherAddress(t *testing.T) {
	const mac, seat = "00:25:90:00:00:21", "/sys/devices/pci0000:00/0000:00:1f.2/ata1:0:0:0"
	for _, c := range []struct {
		what   string
		was    *RegisterReq
		now    *RegisterReq
		by     string // what it is taken for the source by; "": a person is asked
		differ bool   // it is no machine that is known
	}{
		{what: "by its board", was: bootReq("SITE-7", aBoard, mac, ownDisk(seat)), now: bootReq("SITE-7", strings.ToUpper(aBoard), mac, ownDisk(seat)), by: "the same network card and hardware UUID"},
		{what: "by its disk", was: bootReq("SITE-7", "", mac, ownDisk(aDisk)), now: bootReq("SITE-7", "", mac, ownDisk("naa.5000c500ffffffff"), ownDisk(aDisk)), by: "the same network card and disk"},
		{what: "from an older image: only its place", was: bootReq("SITE-7", "", mac, ownDisk(seat)), now: bootReq("SITE-7", "", mac, ownDisk(seat))},
		{what: "a board number that many boards have", was: bootReq("SITE-7", "03000200-0400-0500-0006-000700080009", mac, ownDisk(seat)), now: bootReq("SITE-7", "03000200-0400-0500-0006-000700080009", mac, ownDisk(seat))},
		{what: "a disk number that QEMU gives every VM", was: bootReq("SITE-7", "", mac, ownDisk("t10.ATA     QEMU HARDDISK                           QM00001")), now: bootReq("SITE-7", "", mac, ownDisk("t10.ATA     QEMU HARDDISK                           QM00001"))},
		{what: "another board and other disks", was: bootReq("SITE-7", aBoard, mac, ownDisk(aDisk)), now: bootReq("SITE-7", bBoard, mac, ownDisk("naa.5000c500ffffffff"))},
		{what: "another card", was: bootReq("SITE-7", aBoard, mac, ownDisk(aDisk)), now: bootReq("SITE-7", aBoard, "00:25:90:00:00:22", ownDisk(aDisk)), differ: true},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newElseWorld(t, c.was)
			come := func(from string) (*Node, error) { return w.m.registerWith(c.now, from, w.code, false) }
			if !c.differ {
				// It was heard from seconds ago: it may be another machine, or the start of
				// this one was quick.
				if _, err := come(siteNow); !errors.As(err, new(errEarlier)) {
					t.Fatalf("while the one before may still run: %v", err)
				}
			}
			nodeSilent(w.m, w.src.ID)
			n, err := come(siteNow)
			log := logOf(w.j)
			switch {
			case c.differ:
				if err != nil || n == w.src {
					t.Fatalf("another machine: %v, %v", n == w.src, err)
				}
				return
			case c.by != "":
				if err != nil || n != w.src || w.j.SrcElsewhere != nil {
					t.Fatalf("not taken back: %v, %v", n == w.src, err)
				}
				if want := "the source reports from another address now: " + siteNow + ", before " + siteWas + " (" + c.by + "). What was copied stays"; strings.Count(log, want) != 1 {
					t.Errorf("the record has no %q:\n%s", want, log)
				}
				return
			}
			var ee errEnrol
			if !errors.As(err, &ee) || ee.reason != "source-elsewhere" || !strings.Contains(ee.msg, "another address ("+siteWas+")") || !strings.Contains(ee.msg, `on the page of site-7: "It is the same machine"`) {
				t.Fatalf("a machine that shows nothing of itself: %v, %v", n, err)
			}
			come(siteNow)
			if log = logOf(w.j); strings.Count(log, "a person has to say whether it is") != 1 || !strings.Contains(log, "192.168.1.20 (reported through "+siteNow+")") || strings.Contains(log, "delete its migration") {
				t.Errorf("the record:\n%s", log)
			}
			row := func() (r *machineRow) {
				w.m.locked(func() { r = w.m.jobRow(w.j, w.m.rowContext()) })
				return r
			}
			r := row()
			if r.Cause != "source-elsewhere:"+siteNow || r.Turn != "you" || r.Group != "problem" || !strings.Contains(causeText(r.Cause), "say whether it is the same machine") {
				t.Errorf("its row: %q %s %s", r.Cause, r.Turn, r.Group)
			}
			if kind, cat := notifyKind(r); kind != "machine.waiting" || cat != "problem" {
				t.Errorf("told as %s, %s", kind, cat)
			}
			if code, body := apiPost(t, w.m, w.url+"/api/jobs/site7/claim-take", ""); code != 400 || w.j.SrcElsewhere.Taken != nil {
				t.Fatalf("the answer to another question: %d %s", code, body)
			}
			soon := time.Now().Add(time.Minute)
			w.m.locked(func() { w.j.RetryAt = &soon })
			if code, body := apiPost(t, w.m, w.url+"/api/jobs/site7/source-take", ""); code != 200 {
				t.Fatalf("the answer of a person: %d %s", code, body)
			}
			if r := row(); strings.HasPrefix(r.Cause, "source-elsewhere") {
				t.Errorf("answered, and still asked: %q", r.Cause)
			}
			if w.j.RetryAt == nil {
				t.Error("the answer took the pending retry away")
			}
			// The word is for the machine in that network. One that asks from a third
			// one does not take it away.
			if _, err := come("192.0.2.77"); !errors.As(err, &ee) || ee.reason != "source-elsewhere" || w.j.SrcElsewhere.From != siteNow || w.j.SrcElsewhere.Taken == nil {
				t.Fatalf("another one: %v, %+v", err, w.j.SrcElsewhere)
			}
			if n, err := come(siteNow); err != nil || n != w.src || w.j.SrcElsewhere != nil {
				t.Fatalf("after the answer: %v, %v, %+v", n == w.src, err, w.j.SrcElsewhere)
			}
			if log = logOf(w.j); strings.Count(log, "(a person said that it is the same machine). What was copied stays") != 1 {
				t.Errorf("the record:\n%s", log)
			}
		})
	}
}

// What shows that a machine is the source, besides its network card. A server that its
// agent copied first is started from the boot image for its last copy: its board and its
// disks say who it is, whatever runs on it.
func TestWhatShowsThatItIsTheSource(t *testing.T) {
	card := []inventory.NIC{{MAC: "00:25:90:00:00:21"}}
	agent := func(id string, disks ...inventory.Disk) *inventory.Machine {
		return &inventory.Machine{Platform: "windows", MachineID: id, NICs: card, Disks: disks}
	}
	stick := func(disks ...inventory.Disk) *inventory.Machine {
		return &inventory.Machine{Platform: "windows", BootImage: true, NICs: card, Disks: disks}
	}
	image := func(id string) *inventory.Machine { return &inventory.Machine{Platform: "image", MachineID: id} }
	const board, disk, id = "the same network card and hardware UUID", "the same network card and disk", "the same network card and machine identity"
	for i, c := range []struct {
		was, now           *inventory.Machine
		wasBoard, nowBoard string
		want               string
	}{
		{agent("dmi=" + aBoard + ";mid=7"), stick(), "", aBoard, board},
		{agent("dmi=" + aBoard + ";mid=7"), stick(), "", bBoard, ""},
		{stick(), agent("dmi=" + aBoard + ";mid=7"), aBoard, "", board},
		{agent("mid=7", ownDisk(aDisk)), stick(ownDisk(aDisk)), "", aBoard, disk},
		{agent("dmi=" + aBoard + ";mid=7"), agent("dmi=" + aBoard + ";mid=8"), "", "", board},
		{agent("mid=7"), agent("mid=7"), "", "", id},
		{agent("mid=7"), agent("mid=8"), "", "", ""},
		{agent(""), agent(""), "", "", ""},
		{agent("mid=7"), nil, "", aBoard, ""},
		{nil, stick(), aBoard, aBoard, ""},
		{&inventory.Machine{MachineID: "dmi=" + aBoard, NICs: []inventory.NIC{{MAC: "00:25:90:00:00:22"}}}, stick(), aBoard, aBoard, ""},
		{image("img=01"), image("img=01"), "", "", "the same image file on the same computer"},
		{image("img=01"), image("img=02"), "", "", ""},
		{image("dmi=" + aBoard), image("dmi=" + aBoard), "", "", ""},
	} {
		if got := proof(&Node{Machine: c.was, Board: c.wasBoard}, &RegisterReq{Machine: c.now, Board: c.nowBoard}); got != c.want {
			t.Errorf("%d: %q, want %q", i, got, c.want)
		}
	}
}

// Such a machine holds a good code and guesses nothing: its site is not shut out,
// however often it asks. The question ends when it is switched off.
func TestAnotherAddressShutsNobodyOut(t *testing.T) {
	const mac = "00:25:90:00:00:21"
	r := bootReq("SITE-7", "", mac)
	w := newElseWorld(t, r)
	w.n = w.src
	post := func(r *RegisterReq, code string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(r)
		q := httptest.NewRequest("POST", "/api/node/register", bytes.NewReader(b))
		q.RemoteAddr = siteNow + ":50000"
		q.Header.Set("X-Hcimig-Enroll", code)
		rec := httptest.NewRecorder()
		w.m.hRegisterOn(true)(rec, q)
		return rec
	}
	const tries = 8 // five wrong passwords shut an address out
	// It runs where it was, and answers: what asks is another machine, or a copy.
	stop := w.runs()
	for i := 0; i < tries; i++ {
		if rec := post(r, w.code); rec.Code != 401 || !strings.Contains(rec.Body.String(), "That one runs, so this is another one. To copy this one too, start it from a new boot image") {
			t.Fatalf("a second machine, try %d: %d %s", i, rec.Code, rec.Body)
		}
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(auditText(t, w.m), "this is another one"); n != 1 {
		t.Errorf("the audit record says it %d times", n)
	}
	// It is silent: a person is asked.
	nodeSilent(w.m, w.src.ID)
	for i := 0; i < tries; i++ {
		if rec := post(r, w.code); rec.Code != 429 || rec.Header().Get("Retry-After") != "20" || !strings.Contains(rec.Body.String(), "somebody has to say so in hcimig") {
			t.Fatalf("try %d: %d %s %s", i, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
		}
	}
	if rec := post(bootReq("OTHER", bBoard, "00:25:90:00:00:31"), w.command("")); rec.Code != 200 {
		t.Fatalf("another machine of the site: %d %s", rec.Code, rec.Body)
	}
	// Switched off, it asks no more. Then the word of a person has nothing to be about.
	w.m.locked(func() {
		w.m.elsewhereTick()
		if w.j.SrcElsewhere == nil {
			t.Error("the question went away while the machine asks")
			return
		}
		w.j.SrcElsewhere.At = time.Now().Add(-refusedFor - time.Second)
		w.m.elsewhereTick()
		if w.j.SrcElsewhere != nil {
			t.Error("the question stayed for a machine that is off")
		}
	})
	if code, body := apiPost(t, w.m, w.url+"/api/jobs/site7/source-take", ""); code != 400 || !strings.Contains(string(body), "no machine asks from another network") {
		t.Errorf("an answer to no question: %d %s", code, body)
	}
	// Its migration is done: there is nothing to go on with, and it says what to do.
	w.m.locked(func() {
		w.j.SrcElsewhere, w.j.State = &SrcElsewhere{At: time.Now(), From: siteNow}, "done"
		if w.m.elsewhereAsked(w.j) {
			t.Error("asked about a finished migration")
		}
		w.m.elsewhereTick()
		if w.j.SrcElsewhere != nil {
			t.Error("the question stayed on a finished migration")
		}
	})
	if rec := post(r, w.code); rec.Code != 401 || !strings.Contains(rec.Body.String(), "remove the finished migration in hcimig first") {
		t.Errorf("after its migration: %d %s", rec.Code, rec.Body)
	}
}

// The word of a person is for one machine. When that one does not come any more (its
// line has got yet another address), the page asks about the one that does.
func TestAWordForAMachineThatDoesNotCome(t *testing.T) {
	r := bootReq("SITE-7", "", "00:25:90:00:00:21")
	w := newElseWorld(t, r)
	nodeSilent(w.m, w.src.ID)
	w.m.registerWith(r, siteNow, w.code, false)
	if code, body := apiPost(t, w.m, w.url+"/api/jobs/site7/source-take", ""); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	long := time.Now().Add(-elsewhereGone - time.Second)
	w.m.locked(func() { w.j.SrcElsewhere.At, w.j.SrcElsewhere.Taken = long, &long })
	w.m.registerWith(r, "192.0.2.77", w.code, false)
	if e := w.j.SrcElsewhere; e == nil || e.Taken != nil || e.From != "192.0.2.77" {
		t.Fatalf("asked about %+v", e)
	}
	// The source itself reports again: nobody has to say anything.
	w.m.locked(func() {
		w.src.LastSeen = time.Now()
		if err := w.m.takeElsewhere(w.j); err == nil || !strings.Contains(err.Error(), "the source reports in") {
			t.Errorf("a word against a source that reports: %v", err)
		}
		if w.m.elsewhereAsked(w.j) {
			t.Error("asked while the source reports")
		}
		w.m.elsewhereTick()
		if w.j.SrcElsewhere != nil {
			t.Error("the question stayed")
		}
	})
}

// A site's collector starts again from its image: its own code and the hardware UUID of
// its VM take it back, wherever its line is now. Without that number: as before.
func TestCollectorOfASiteWithAnotherAddress(t *testing.T) {
	for _, c := range []struct {
		was, now string
		ok       bool
	}{{aBoard, strings.ToUpper(aBoard), true}, {aBoard, bBoard, false}, {aBoard, "", false}, {"", aBoard, false}} {
		m, _ := collectorManager(t, t.TempDir())
		reg := func(board, from string) (*Node, error) {
			return m.register(&RegisterReq{Kind: "collector", Name: "hcimig-collector-7a1c", Version: "test", Board: board}, from)
		}
		n, err := reg(c.was, siteWas)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reg(c.now, siteNow); err == nil {
			t.Errorf("%+v: taken while the first one reports", c)
		}
		nodeSilent(m, n.ID)
		again, err := reg(c.now, siteNow)
		if c.ok && (err != nil || again != n || again.Remote != siteNow) || !c.ok && (err == nil || !strings.Contains(err.Error(), "its join code is not accepted from "+siteNow)) {
			t.Errorf("%+v: %v, %v", c, again == n, err)
		}
	}
}

// A new VM that something else restarted and that has another address now: its hardware
// UUID says that it is the one, and nobody is asked. Another VM with its network card is
// asked about, as before.
func TestNewVMAtAnotherAddressIsKnownByItsBoard(t *testing.T) {
	for _, board := range []string{aBoard, bBoard} {
		w := newBackWorld(t)
		w.see(func(*Job) { w.rcv.Board = aBoard })
		n, err := w.m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{backMAC}, IPs: []string{"192.0.2.77"}, Board: board}, "192.0.2.77", rkey(w.m), false)
		if board == aBoard {
			w.is(n, err, "192.0.2.77")
			continue
		}
		w.see(func(j *Job) {
			if err == nil || j.Claimed == nil {
				t.Errorf("another VM: %v, claim %+v", err, j.Claimed)
			}
		})
	}
	// One that claimed to be it while it still reported is another one, whatever number it
	// gives (a copy that kept it): it does not become the new VM by waiting for its silence.
	w := newBackWorld(t)
	w.see(func(j *Job) {
		w.rcv.Board, j.Claimed = aBoard, &ClaimNote{At: time.Now(), From: "192.0.2.77"}
	})
	if n, err := w.m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{backMAC}, Board: aBoard}, "192.0.2.77", rkey(w.m), false); err == nil {
		t.Fatalf("the one that claimed to be it was taken: %+v", n)
	}
	// Restarted within seconds, it is waited for: the first one still counts as reporting.
	w = newBackWorld(t)
	w.see(func(*Job) { w.rcv.Board, w.rcv.LastSeen = aBoard, time.Now() })
	if _, err := w.m.registerWith(&RegisterReq{Kind: "receiver", Name: "newvm", MACs: []string{backMAC}, Board: aBoard}, "192.0.2.77", rkey(w.m), false); err == nil || !strings.Contains(err.Error(), "Trying again by itself") {
		t.Fatalf("while the first one may still run: %v", err)
	}
	w.see(func(j *Job) {
		if j.Claimed != nil {
			t.Errorf("a claim: %+v", j.Claimed)
		}
	})
}

// A new VM at another site, started again from the image made for it.
func TestNewVMOfASiteStartsFromItsImageAgain(t *testing.T) {
	h := newHandVM(t)
	h.req.Board = aBoard
	code := h.image()
	n := h.copied(code)
	h.silent(n, 5*time.Minute)
	other := h.req
	other.Board = bBoard
	if _, err := h.start(code, siteNow, other); err == nil || !strings.Contains(err.Error(), "used there already") {
		t.Fatalf("another VM with its image and network card: %v", err)
	}
	got, err := h.start(code, siteNow, h.req)
	if err != nil || got.ID != n.ID || h.j.Receiver != n.ID || len(h.j.Passes) != 1 {
		t.Fatalf("the new VM: %v, %+v", err, h.j.Passes)
	}
}

// Many PCs are made from one finished disk, and their boards all give the same number.
// While the first one was off, the second was taken for it.
func TestMachinesMadeFromOneDisk(t *testing.T) {
	for _, c := range []struct {
		what        string
		first, next string // the number of its disk
		mac         string
		same        bool
	}{
		{"another PC", "WD-WX11A1234567", "WD-WX11A7654321", "00:50:56:00:09:0a", false},
		{"its network card was replaced", "WD-WX11A1234567", "WD-WX11A1234567", "00:50:56:00:09:0a", true},
		{"its disk was replaced", "WD-WX11A1234567", "WD-WX11A7654321", againMAC, true},
		{"an older agent said nothing of the disk", "", "WD-WX11A7654321", "00:50:56:00:09:0a", true},
		{"QEMU counts its disks", "QM00001", "QM00002", "00:50:56:00:09:0a", true},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newAgainWorld(t)
			w.m.locked(func() {
				w.n.LastSeen = time.Now().Add(-time.Hour)
				w.n.Machine.Disks = []inventory.Disk{{Name: "PhysicalDrive0", Size: 256 << 30, Serial: c.first}}
			})
			r := againReq("app9", againID, c.mac)
			r.Machine.Disks = []inventory.Disk{{Name: "PhysicalDrive0", Size: 256 << 30, Serial: c.next}}
			n, err := w.m.registerWith(r, againIP, w.second, false)
			if err != nil || (n == w.n) != c.same {
				t.Fatalf("taken for the first: %v, %v", n == w.n, err)
			}
			if !c.same && (n.JobID != "" || w.j.SourceNode != w.n.ID) {
				t.Errorf("the migration of the first went to the second")
			}
			said := 0
			for _, e := range w.m.tr.Recent(100) {
				if strings.Contains(e.Msg, `"app9" has the machine identity of the source`) && strings.Contains(e.Msg, "it is a source of its own") {
					said++
				}
			}
			if want := map[bool]int{false: 1}[c.same]; said != want {
				t.Errorf("said %d times that they are two, want %d", said, want)
			}
		})
	}
}
