package scpdest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/trace"
)

var ways = []string{"cut", "502", "500", "late", "done-cut", "done-502", "done-500", "done-late"}

// Orders that can be put off besides: all but the creation of a VM.
var waysOfASwitch = append([]string{"later"}, ways...)

func lostSpec(os string) *dest.VMSpec {
	return &dest.VMSpec{Name: "web01", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{40960, 10240}, DiskBus: "virtio",
		OS: os, NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}}}
}

// lostRig is an SCP with one VM of hcimig (when os is given) that runs the
// boot image.
func lostRig(t *testing.T, os string) (*Driver, *scptest.Fake, *dest.VM) {
	t.Helper()
	d, f := newDriver(t, nil)
	if os == "" {
		return d, f, nil
	}
	return d, f, made(t, d, lostSpec(os))
}

// made is a VM of this kind that runs the boot image.
func made(t *testing.T, d *Driver, spec *dest.VMSpec) *dest.VM {
	t.Helper()
	vm, err := d.Create(spec)
	if err == nil {
		err = d.BootImage(vm, spec)
	}
	if err != nil {
		t.Fatal(err)
	}
	return vm
}

// record and loseNth: the calls a step makes, and the same step with the
// answer of one of them lost.
func record(f *scptest.Fake, calls *[]string) {
	f.Lose = func(m, p string) string { *calls = append(*calls, m+" "+p); return "" }
}

func loseNth(f *scptest.Fake, n int, how string) {
	i, done := 0, false
	f.Lose = func(method, _ string) string {
		// SCP puts off an order, never a question. The nth call is one when a slow machine
		// asked once more before it (the race detector, 2026-12-25).
		if i++; done || i < n || how == "later" && method == "GET" {
			return ""
		}
		done = true
		return how
	}
}

func quickLost(t *testing.T) {
	ow, mw, ew, ss, sa := outageWait, madeWait, ownErrorWait, startSettles, stopAgainWait
	outageWait, madeWait, ownErrorWait, startSettles, stopAgainWait = 5*time.Second, 30*time.Millisecond, 60*time.Millisecond, 30*time.Millisecond, 30*time.Millisecond
	t.Cleanup(func() { outageWait, madeWait, ownErrorWait, startSettles, stopAgainWait = ow, mw, ew, ss, sa })
}

// One answer of SCP lost while a VM is made: there is one VM, never two,
// and the caller knows it. An order that never reached SCP ends in an error
// that says that SCP did not answer.
func TestSCPCreateWithOneAnswerLost(t *testing.T) {
	quickLost(t)
	os := "Debian GNU/Linux 12"
	d, f, _ := lostRig(t, "")
	var calls []string
	record(f, &calls)
	if _, err := d.Create(lostSpec(os)); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= len(calls); n++ {
		for _, how := range ways {
			d, f, _ := lostRig(t, "")
			loseNth(f, n, how)
			spec, told := lostSpec(os), dest.VM{}
			spec.Asked = func(v dest.VM) { told = v }
			vm, err := d.Create(spec)
			f.Lose = nil
			at := fmt.Sprintf("call %d (%s) %s", n, calls[n-1], how)
			made := 0
			for i := 0; i < 20; i++ {
				if f.Record(fmt.Sprintf("cfg00000-0000-4000-8000-%012d", i)) != nil {
					made++
				}
			}
			if strings.HasSuffix(calls[n-1], "/servers/config") && (how == "502" || how == "500" || how == "late") {
				if !errors.Is(err, dest.ErrNoAnswer) || made != 0 || told.Mark == "" || told.ID != "" {
					t.Errorf("%s: %+v %v, %d VMs, told %+v", at, vm, err, made, told)
				}
				if vm, _, err := d.FindAsked(&told, 2); vm != nil || err != nil {
					t.Errorf("%s: looked for: %+v %v", at, vm, err)
				}
				continue
			}
			if err != nil || made != 1 || vm == nil || f.Record(vm.ID) == nil || told.ID != vm.ID || len(vm.MACs) != 1 {
				t.Errorf("%s: %+v %v, %d VMs, told %+v", at, vm, err, made, told)
				continue
			}
			ims, err := d.c.Images(context.Background(), "")
			if err != nil || len(ims) != 1 || ims[0].Status != "active" {
				t.Errorf("%s: images in SCP: %+v %v", at, ims, err)
			}
			// Known by its mark alone, as after a restart in between.
			told.ID = ""
			if again, whole, err := d.FindAsked(&told, 2); err != nil || again == nil || again.ID != vm.ID || !whole {
				t.Errorf("%s: looked for: %+v %v %v", at, again, whole, err)
			}
		}
	}
}

// Many creations lost their answer at the same time, on an SCP that has too much to do.
// Each looked for its VM by a list of all VMs of its own, every few seconds.
func TestCreationsThatLostTheirAnswerLookTogether(t *testing.T) {
	const many = 10
	d, f, _ := lostRig(t, "")
	var lists atomic.Int32
	first, others := make(chan struct{}), make(chan struct{})
	f.Under = func(method, path string) {
		if method == "GET" && strings.HasSuffix(path, "/servers") && lists.Add(1) == 1 {
			close(first)
			<-others
		}
	}
	var came, over sync.WaitGroup
	look := func(i int) {
		defer over.Done()
		came.Done()
		if _, there, _, err := d.vmMade(context.Background(), &dest.VM{Name: fmt.Sprintf("web%02d", i), Mark: "0a0b0c0d"}, 1); there || err != nil {
			t.Errorf("VM %d: there %v, %v", i, there, err)
		}
	}
	over.Add(many)
	came.Add(many)
	go look(0)
	<-first
	for i := 1; i < many; i++ {
		go look(i)
	}
	came.Wait()
	time.Sleep(20 * time.Millisecond) // until they wait
	close(others)
	over.Wait()
	// The second serves all that came during the first; a third for one that was slow.
	if n := lists.Load(); n > 3 {
		t.Fatalf("%d lists of all VMs for %d creations", n, many)
	}
}

// The same where SCP has the boot image's file at none of the paths, and the
// image goes into the CD drive by its id: also when the creation's answer was
// lost.
func TestSCPCreateByImageIDWithItsAnswerLost(t *testing.T) {
	quickLost(t)
	os := "Debian GNU/Linux 12"
	config := func(m, p string) bool { return m == "POST" && strings.HasSuffix(p, "/servers/config") }
	d, f, _ := lostRig(t, "")
	f.OtherImageFiles = true
	last := 0
	f.Lose = func(m, p string) string {
		if config(m, p) {
			last++
		}
		return ""
	}
	if _, err := d.Create(lostSpec(os)); err != nil || last < 2 {
		t.Fatalf("%d tries, %v", last, err)
	}
	for _, how := range []string{"cut", "done-cut", "done-502", "done-500"} {
		d, f, _ := lostRig(t, "")
		f.OtherImageFiles = true
		n := 0
		f.Lose = func(m, p string) string {
			if config(m, p) {
				if n++; n == last {
					return how
				}
			}
			return ""
		}
		vm, err := d.Create(lostSpec(os))
		if err != nil {
			t.Errorf("%s: %v", how, err)
			continue
		}
		if cds := f.Record(vm.ID)["cdroms"].([]interface{}); len(cds) != 1 || cds[0].(map[string]interface{})["image_id"] != f.Images()["hcimig-site-abc123"] {
			t.Errorf("%s: the VM starts from %v", how, cds)
		}
	}
}

// The time for a creation, the upload of the boot image included, ends while
// SCP carries out the order; or SCP refuses to say what became of it, because
// the account lost its rights meanwhile. The VM is there: it is found, or the
// caller is told that this is open, and never that nothing was made.
func TestSCPCreationLeftOpen(t *testing.T) {
	quickLost(t)
	os := "Debian GNU/Linux 12"
	long := createTimeout
	t.Cleanup(func() { createTimeout = long })
	d, _, _ := lostRig(t, "")
	start := time.Now()
	if _, err := d.Create(lostSpec(os)); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	d, f, _ := lostRig(t, "")
	createTimeout = 10*took + 200*time.Millisecond
	f.Lose = func(m, p string) string {
		if m == "POST" && strings.HasSuffix(p, "/servers/config") {
			time.Sleep(createTimeout)
			return "done-cut"
		}
		return ""
	}
	vm, err := d.Create(lostSpec(os))
	if err != nil || vm == nil || f.Record(vm.ID) == nil {
		t.Errorf("the time ended in the middle of the order: %+v %v", vm, err)
	}
	createTimeout = long

	d, f, _ = lostRig(t, "")
	ordered := false
	f.Lose = func(m, p string) string {
		if ordered {
			return "403"
		}
		ordered = m == "POST" && strings.HasSuffix(p, "/servers/config")
		return ""
	}
	told := dest.VM{}
	spec := lostSpec(os)
	spec.Asked = func(v dest.VM) { told = v }
	if vm, err := d.Create(spec); !errors.Is(err, dest.ErrNoAnswer) || told.ID == "" {
		t.Errorf("SCP refuses to say what became of the order: %+v %v, told %+v", vm, err, told)
	}
}

// SCP says that it switched the VM to its own disk, and the boot image is still in the
// drive: the second try leaves the disk on what the first one gave it. A system that was not
// found to carry the VirtIO driver does not start from a VirtIO disk.
func TestSCPSwitchAgainKeepsTheDiskType(t *testing.T) {
	for _, virtio := range []bool{false, true} {
		quickLost(t)
		d, f, vm := lostRig(t, "Microsoft Windows Server 2008 R2")
		f.KeepCDs = 1
		if err := d.BootDisk(vm, dest.BootOptions{OS: "Microsoft Windows Server 2008 R2", Virtio: virtio}); err != nil || f.KeepCDs != 0 {
			t.Fatalf("%v, %d left", err, f.KeepCDs)
		}
		rec := f.Record(vm.ID)
		if onVirtIO(rec) != virtio || cdsOf(rec)["ide2"] != "" {
			t.Errorf("VirtIO %v: the disks %v, drives %v", virtio, rec["disks"], cdsOf(rec))
		}
	}
}

// One answer lost in the switch to the VM's own disk changes nothing about
// how it ends.
func TestSCPSwitchWithOneAnswerLost(t *testing.T) {
	quickLost(t)
	os := "Microsoft Windows Server 2019 Standard"
	o := dest.BootOptions{Start: true, OS: os, Virtio: true, CPUs: 1, NICModel: "e1000", MACs: []string{"00:50:56:aa:bb:01"}}
	d, f, vm := lostRig(t, os)
	var calls []string
	record(f, &calls)
	if err := d.BootDisk(vm, o); err != nil {
		t.Fatal(err)
	}
	for n := 1; n <= len(calls); n++ {
		for _, how := range waysOfASwitch {
			if how == "later" && strings.HasPrefix(calls[n-1], "GET ") {
				continue
			}
			d, f, vm := lostRig(t, os)
			loseNth(f, n, how)
			err := d.BootDisk(vm, o)
			f.Lose = nil
			at := fmt.Sprintf("call %d (%s) %s", n, calls[n-1], how)
			rec, st := f.Record(vm.ID), f.Server("web01")
			ap := rec["advance_param"].(map[string]interface{})
			if err != nil || st.Status != "running" || !strings.EqualFold(st.MAC, "00:50:56:aa:bb:01") || st.Model != "e1000" || vm.NICNote != "" {
				t.Errorf("%s: %v, %+v, note %q", at, err, st, vm.NICNote)
			}
			if rec["_kernel"] != "windows" || ap["boot_order"] != "dc" || !onVirtIO(rec) || fmt.Sprint(rec["cores"]) != "1" {
				t.Errorf("%s: %v %v, %v cores", at, rec["_kernel"], ap, rec["cores"])
			}
			for id, loc := range cdsOf(rec) {
				if loc != "" {
					t.Errorf("%s: CD drive %s still holds %s", at, id, loc)
				}
			}
		}
	}
}

// An order to start the VM gets no answer. It is given again soon when SCP goes
// on calling the VM stopped, and only then. SCP's no to the second one is not
// the end while the first is under way. Nothing else is ordered meanwhile.
func TestStartWithoutAnswer(t *testing.T) {
	quickLost(t)
	pw := powerWait
	t.Cleanup(func() { powerWait = pw })
	for _, c := range []struct {
		what   string
		how    []string // what becomes of the first calls; one that is cut is sent once more by the client
		shows  string   // the VM's status while it starts
		on     int      // it runs a few looks after this call
		calls  int      // the calls to start it
		starts int      // of these, reached SCP
		fails  string
	}{
		{what: "never arrived", how: []string{"502"}, calls: 2, starts: 1},
		{what: "never arrived, three times", how: []string{"502", "cut", "cut", "502"}, calls: 5, starts: 1},
		{what: "answered with an error of SCP's own", how: []string{"500", "500"}, calls: 3, starts: 1},
		{what: "put off while SCP is at work on the VM", how: []string{"later", "later"}, calls: 3, starts: 1},
		{what: "carried out at once", how: []string{"done-502"}, calls: 1, starts: 1},
		{what: "answered with an error, and under way", how: []string{"done-500"}, shows: "starting", on: 1, calls: 1, starts: 1},
		{what: "under way, and SCP says so", how: []string{"done-502"}, shows: "starting", on: 1, calls: 1, starts: 1},
		{what: "under way, and SCP calls it stopped", how: []string{"done-502"}, shows: "stopped", on: 2, calls: 2, starts: 2},
		{what: "never answered", how: []string{"502", "502", "502", "502", "502"}, calls: startTries, fails: "did not answer"},
		{what: "refused, and never on", how: []string{"done-502"}, shows: "stopped", calls: 2, starts: 2, fails: "being operated"},
	} {
		d, f, _ := lostRig(t, "")
		vm, err := d.Create(lostSpec("Debian GNU/Linux 12"))
		if err != nil {
			t.Fatal(err)
		}
		powerWait = 5 * time.Second
		if c.fails != "" && c.shows != "" {
			powerWait = 100 * time.Millisecond
		}
		f.SlowStart = c.shows
		before, calls, looks := len(f.Calls("")), 0, 0
		f.Lose = func(m, p string) string {
			if !strings.HasSuffix(p, "/start") {
				if looks++; calls > 0 && calls == c.on && looks == 3 {
					go f.Start("web01")
				}
				return ""
			}
			if calls, looks = calls+1, 0; calls <= len(c.how) {
				return c.how[calls-1]
			}
			return ""
		}
		start := time.Now()
		err = d.Start(vm)
		took := time.Since(start)
		f.Lose = nil
		starts := 0
		for _, call := range f.Calls("")[before:] {
			switch p := strings.SplitN(call, "?", 2)[0]; {
			case strings.HasSuffix(p, "/start"):
				starts++
			case !strings.HasPrefix(p, "GET "):
				t.Errorf("%s: also ordered: %s", c.what, call)
			}
		}
		if calls != c.calls || starts != c.starts {
			t.Errorf("%s: %d calls to start it, %d of them reached SCP, want %d and %d", c.what, calls, starts, c.calls, c.starts)
		}
		st, _ := d.Power(vm)
		switch {
		case c.fails == "":
			if err != nil || st != "running" || took >= powerWait {
				t.Errorf("%s: %v, the VM is %s, after %s", c.what, err, st, took)
			}
		case err == nil || !strings.Contains(err.Error(), c.fails) || errors.Is(err, dest.ErrNoAnswer) != (c.shows == ""):
			t.Errorf("%s: %v", c.what, err)
		case c.shows != "" && !strings.Contains(err.Error(), "still says the VM is stopped"):
			t.Errorf("%s: %v", c.what, err)
		}
	}
}

// A cutover is given up whose start SCP did not answer for: the new VM is ordered
// off although SCP shows it as off, and nil means that SCP has that order.
func TestAStartIsTakenBack(t *testing.T) {
	quickLost(t)
	ow := optionalWait
	optionalWait = 800 * time.Millisecond
	t.Cleanup(func() { optionalWait = ow })
	for _, c := range []struct {
		what  string
		how   []string // what becomes of the first orders
		stays bool     // their tasks never end
		late  bool     // the start is carried out as the first of them is lost
		calls int
		fails string
	}{
		{what: "off all the while", calls: 1},
		{what: "off, and the task stays", stays: true, calls: 1},
		{what: "answered with an error of SCP's own", how: []string{"500"}, calls: 2},
		{what: "carried out, and answered with one", how: []string{"done-500"}, calls: 2},
		{what: "started right then", how: []string{"500"}, late: true, calls: 2},
		{what: "never answered", how: []string{"502", "502", "502", "502", "502", "502", "502", "502"}, calls: stopTries, fails: "did not answer"},
	} {
		d, f, _ := lostRig(t, "")
		vm, err := d.Create(lostSpec("Debian GNU/Linux 12"))
		if err != nil {
			t.Fatal(err)
		}
		f.TasksStay = c.stays
		calls := 0
		f.Lose = func(m, p string) string {
			if !strings.HasSuffix(p, "/stop") {
				return ""
			}
			if calls++; calls == 1 && c.late {
				f.StartNow("web01")
			}
			if calls <= len(c.how) {
				return c.how[calls-1]
			}
			return ""
		}
		err = d.TakeStartBack(vm)
		f.Lose = nil
		if calls != c.calls {
			t.Errorf("%s: ordered off %d times, want %d", c.what, calls, c.calls)
		}
		if c.fails != "" {
			if err == nil || !strings.Contains(err.Error(), c.fails) {
				t.Errorf("%s: %v", c.what, err)
			}
			continue
		}
		if st, _ := d.Power(vm); err != nil || st != "stopped" {
			t.Errorf("%s: %v, the VM is %s", c.what, err, st)
		}
	}
}

// SCP 6.12 was seen carrying out its orders and leaving their tasks on
// "waiting" for good. The VM's record says what was done: nothing waits for the
// tasks, and nothing is ordered twice.
func TestTasksThatStayWaiting(t *testing.T) {
	quickLost(t)
	ow := optionalWait
	optionalWait = 2 * time.Second
	t.Cleanup(func() { optionalWait = ow })
	for _, c := range []struct {
		os, nic string
		virtio  bool
		said    string
	}{
		{"Microsoft Windows Server 2019 Standard", "e1000", true, "SCP carried out the order (SCP shows the VM as stopped), though its task"},
		{"Microsoft Windows Server 2019 Standard", "e1000", false, ""},
		{"Debian GNU/Linux 12", "virtio", true, ""},
		{"Ubuntu 22.04", "virtio", true, "the guest type Ubuntu 22.04 of the new VM is not confirmed"}, // the type it copied with
	} {
		d, f, vm := lostRig(t, c.os)
		var rec bytes.Buffer
		d.SetTrace(trace.New(trace.Options{Stderr: &rec}))
		f.TasksStay = true
		if strings.Contains(c.said, "the guest type") {
			vm.GuestOS = "" // made by an older hcimig, which gave each VM the same
		}
		before := len(f.Calls(""))
		start := time.Now()
		err := d.BootDisk(vm, dest.BootOptions{Start: true, OS: c.os, Virtio: c.virtio, CPUs: 1, NICModel: c.nic, MACs: []string{"00:50:56:aa:bb:01"}})
		if took := time.Since(start); err != nil || took > 5*time.Second {
			t.Errorf("%s: %v after %s\n%s", c.os, err, took, rec.String())
			continue
		}
		r, st := f.Record(vm.ID), f.Server("web01")
		ap := r["advance_param"].(map[string]interface{})
		if st.Status != "running" || !strings.EqualFold(st.MAC, "00:50:56:aa:bb:01") || st.Model != c.nic || vm.NICNote != "" || ap["boot_order"] != "dc" || onVirtIO(r) != c.virtio || fmt.Sprint(r["cores"]) != "1" {
			t.Errorf("%s: %+v, %v, %v cores, note %q", c.os, st, ap, r["cores"], vm.NICNote)
		}
		seen := map[string]int{}
		for _, call := range f.Calls("")[before:] {
			if p := strings.SplitN(call, "?", 2)[0]; !strings.HasPrefix(p, "GET ") {
				seen[p]++
			}
		}
		if seen["POST /janus/20180725/servers/"+vm.ID+"/stop"] != 1 || seen["POST /janus/20180725/servers/"+vm.ID+"/start"] != 1 {
			t.Errorf("%s: orders %v", c.os, seen)
		}
		if !strings.Contains(rec.String(), c.said) {
			t.Errorf("%s: not said: %q\n%s", c.os, c.said, rec.String())
		}
		if err := d.Stop(vm); err != nil || f.Server("web01").Status != "stopped" {
			t.Errorf("%s: powered off: %v, %s", c.os, err, f.Server("web01").Status)
		}
	}
}

// A record that said "stopped" before the order to power off says nothing about
// the order: only SCP's task does.
func TestPowerOrderNotProvenByAnOldRecord(t *testing.T) {
	d, f, vm := lostRig(t, "Debian GNU/Linux 12")
	f.TasksStay = true
	if err := d.c.Stop(context.Background(), vm.ID, true); err != nil {
		t.Fatalf("a VM that ran: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := d.c.Stop(ctx, vm.ID, true); err == nil || !strings.Contains(err.Error(), `still says "waiting"`) {
		t.Fatalf("a VM that was off before: %v", err)
	}
}

// The same SCP while a new VM is made, from the upload of the boot image on, is
// started again from it, and is removed.
func TestSCPCreateWithTasksThatStay(t *testing.T) {
	quickLost(t)
	d, f, _ := lostRig(t, "")
	f.TasksStay = true
	start, spec := time.Now(), lostSpec("Debian GNU/Linux 12")
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(f.Calls("POST /janus/20180725/servers/config")); n != 1 || len(vm.MACs) != 1 || vm.NoTools {
		t.Errorf("%d creations, %+v", n, vm)
	}
	if err := d.BootImage(vm, spec); err != nil || f.Server("web01").Status != "running" {
		t.Errorf("the boot image: %v, %s", err, f.Server("web01").Status)
	}
	if err := d.Reimage(vm); err != nil || f.Server("web01").Status != "running" {
		t.Errorf("the boot image again: %v, %s", err, f.Server("web01").Status)
	}
	if err := d.Remove(vm); err != nil || len(f.Deleted()) != 1 {
		t.Errorf("removed: %v, %v", err, f.Deleted())
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("took %s", took)
	}
}

// SCP too busy to take the boot image (the lab, 2026-12-25: "try again later" for minutes) has
// not been asked for the VM yet. That is no failure of the machine: the manager asks again.
func TestSCPTooBusyForTheBootImage(t *testing.T) {
	quickLost(t)
	d, f, _ := lostRig(t, "")
	says := "The system or another user is performing operations on the target resource. Please try again later."
	f.Lose = func(method, path string) string {
		if method == "POST" && path == "/janus/20180725/images" {
			return "500:" + says
		}
		return ""
	}
	spec, asked := lostSpec("Debian GNU/Linux 12"), 0
	spec.Asked = func(dest.VM) { asked++ }
	if vm, err := d.Create(spec); vm != nil || !errors.Is(err, dest.ErrNoAnswer) || !strings.Contains(err.Error(), says) || asked != 0 {
		t.Fatalf("busy: %+v %v, asked for the VM %d times", vm, err, asked)
	}
	says = "exceptions.BaseException: no such pool" // its program fails on it each time
	if _, err := d.Create(spec); err == nil || errors.Is(err, dest.ErrNoAnswer) {
		t.Fatalf("an SCP that fails on the image: %v", err)
	}
	f.Lose = nil
	if vm, err := d.Create(spec); err != nil || vm == nil || asked == 0 {
		t.Fatalf("no longer busy: %+v %v", vm, err)
	}
}
