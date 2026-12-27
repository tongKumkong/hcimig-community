package manager

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// cloneDriver is a platform that can clone a new VM for a test start.
type cloneDriver struct {
	mu        sync.Mutex
	calls     []string
	boot      map[string]dest.BootOptions
	failBoot  string
	failClone string
}

func (*cloneDriver) Check(*dest.VMSpec) error { return nil }
func (*cloneDriver) Create(*dest.VMSpec) (*dest.VM, error) {
	return &dest.VM{ID: "1", Name: "mig_x", MACs: []string{"fe:fc:fe:00:00:aa"}}, nil
}
func (*cloneDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (*cloneDriver) Manual() bool                           { return false }
func (d *cloneDriver) note(s string)                        { d.mu.Lock(); d.calls = append(d.calls, s); d.mu.Unlock() }
func (d *cloneDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "disk "+vm.ID)
	if d.failBoot != "" {
		return errors.New(d.failBoot)
	}
	d.boot[vm.ID] = o
	return nil
}
func (d *cloneDriver) CloneForTest(vm *dest.VM, name string) (*dest.VM, error) {
	d.note("clone " + vm.ID + " as " + name)
	if d.failClone != "" {
		return nil, errors.New(d.failClone)
	}
	return &dest.VM{ID: "77", Name: name, MACs: []string{"fe:fc:fe:00:00:77"}}, nil
}
func (d *cloneDriver) Reimage(vm *dest.VM) error { d.note("image " + vm.ID); return nil }
func (d *cloneDriver) LoadTools(vm *dest.VM) error {
	d.note("tools " + vm.ID)
	return nil
}
func (d *cloneDriver) Remove(vm *dest.VM) error { d.note("remove " + vm.ID); return nil }
func (d *cloneDriver) said() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return strings.Join(d.calls, "; ")
}

// A test start asks nothing of the source: the platform clones the new
// VM, the clone adapts its own disks (no copy, never the source's
// addresses) and starts with its cards disconnected; the job stays as it
// was; ending the test removes the clone.
func TestTestStart(t *testing.T) {
	drv := &cloneDriver{boot: map[string]dest.BootOptions{}}
	dest.Register("clone-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["cl"] = &Destination{Name: "cl", Driver: "clone-test"}
	m.mu.Unlock()
	mach := &inventory.Machine{Hostname: "erp-01", OS: "Debian GNU/Linux 12", Platform: "linux", Firmware: "uefi", CPUs: 1, MemoryMB: 2048,
		Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 1 << 30, Bus: "scsi", Boot: true, Bootable: true}},
		NICs:  []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:03:01"}}}
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "erp-01", Version: "test", Machine: mach}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.CreateJob(&Job{SourceNode: src.ID, Destination: "cl", KeepMAC: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Fatal(err)
	}
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm-erp-01", MACs: []string{"fe:fc:fe:00:00:aa"}, DiskMB: []int64{2048}, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, rcv, nil)
	state := func() (string, *TestRun) {
		m.mu.Lock()
		defer m.mu.Unlock()
		if j.Test == nil {
			return j.State, nil
		}
		c := *j.Test
		return j.State, &c
	}

	// Before a copy has ended there is nothing to look at.
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "run a copy") {
		t.Fatalf("test start without a copy: %v", err)
	}
	st, _ := json.Marshal(transfer.Status{Phase: "idle", Machine: mach, Disks: 1, Passes: 1})
	pollCmds(t, m, rcv, st)
	m.mu.Lock()
	j.State, j.Passes, j.PassNo = "synced", []Pass{{Start: time.Now().Add(-10 * time.Minute), Seconds: 60, OK: true}}, 1
	m.mu.Unlock()

	// Its clone would hold what nobody has looked at.
	reads, _ := json.Marshal(transfer.Status{Phase: "idle", Machine: mach, Disks: 1, Passes: 1, Blank: &transfer.Blank{Left: 5 << 30, Total: 1 << 40}})
	pollCmds(t, m, rcv, reads)
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "still reads its new disks through") {
		t.Fatalf("test start while the new VM reads its disks: %v", err)
	}
	pollCmds(t, m, rcv, st)
	// Nor what a copy left that a person stopped: the machine counts as copied
	// still, and its disks hold parts of two moments.
	m.mu.Lock()
	j.Passes = append(j.Passes, Pass{Start: time.Now().Add(-5 * time.Minute), Seconds: 30, Error: StoppedByOperator, Stopped: true, Changed: 1 << 20})
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "data of two different times") {
		t.Fatalf("test start after a copy that was stopped: %v", err)
	}
	// Nor what a copy left that was read while Windows ran, until one from shadow
	// copies has been made.
	m.mu.Lock()
	j.Passes = append(j.Passes[:1], Pass{Start: time.Now().Add(-5 * time.Minute), Seconds: 30, OK: true, Shadow: passLive})
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err == nil || err.Error() != testLive {
		t.Fatalf("test start after a copy that was read while Windows ran: %v", err)
	}
	m.mu.Lock()
	j.Passes[1].Shadow = "writers"
	j.Shadow = &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Live: []string{"F: (it is exFAT)"}, Settles: []string{"F:"}}
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err != nil {
		t.Fatal(err)
	}
	// The action answers at once; the platform's work goes on behind it.
	waitTest := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, tr := state(); tr != nil && tr.State == want {
				return
			} else if time.Now().After(deadline) {
				t.Fatalf("the test did not get to %q: %+v (%s)", want, tr, drv.said())
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	waitTest("booting")
	m.mu.Lock()
	if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "That copy read F: without a shadow copy") {
		t.Errorf("the volume that was read while Windows wrote to it is not named:\n%s", l)
	}
	m.mu.Unlock()
	js, tr := state()
	if js != "synced" || tr == nil || tr.State != "booting" || tr.VM.ID != "77" || tr.VM.Name != "mig_x-test" || tr.DataAsOf == nil {
		t.Fatalf("after the test start: job %s, test %+v", js, tr)
	}
	// The platform's tools image goes into the test VM as at a cutover
	// (a Windows system takes its VirtIO disk driver from it).
	for end := time.Now().Add(5 * time.Second); !strings.HasSuffix(drv.said(), "tools 77") && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if got := drv.said(); got != "clone 1 as mig_x-test; image 77; tools 77" {
		t.Fatalf("platform calls: %s", got)
	}
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "end that test first") {
		t.Fatalf("a second test start: %v", err)
	}

	// The clone reports in, through the rule that admits new VMs: the
	// new VMs' key AND the MAC addresses of a test VM the manager made.
	m.mu.Lock()
	key := m.receiverKey().Key
	m.mu.Unlock()
	enrol := func(name, mac, cred, ip string) (*Node, error) {
		return m.registerWith(&RegisterReq{Kind: "receiver", Name: name, MACs: []string{mac}, DiskMB: []int64{2048}, DiskData: []bool{true}, IPs: []string{ip}}, ip, cred, false)
	}
	if _, err := enrol("stranger", "fe:fc:fe:00:00:77", "not-the-key", "127.0.0.9"); err == nil {
		t.Fatal("the test VM's MAC without the new VMs' key was admitted")
	}
	if _, err := enrol("stranger", "fe:fc:fe:00:00:78", key, "127.0.0.9"); err == nil {
		t.Fatal("the key with a MAC no test VM has was admitted")
	}
	// Taken as the test copy, told to adapt, never to take a copy; the job
	// keeps its new VM.
	tn, err := enrol("vm-clone", "FE:FC:FE:00:00:77", key, "127.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	cmds := pollCmds(t, m, tn, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "adapt" || cmds[0].Job != j.ID || cmds[0].Machine == nil || cmds[0].Machine.Hostname != "erp-01" {
		t.Fatalf("the test copy was told: %+v", cmds)
	}
	if o := cmds[0].Options; o["restore_ip"] != "0" || o["restore_ip_why"] != "test" || o["keep_mac"] != "" {
		t.Fatalf("a test copy must not get the source's addresses: %v", o)
	}
	m.mu.Lock()
	if j.Receiver != rcv.ID || tn.TestOf != j.ID || j.Test.Node != tn.ID || j.Test.State != "adapting" || j.ToolsKey != nil {
		t.Fatalf("receiver %s (want %s), test node of %q, test %+v, tools key %v", j.Receiver, rcv.ID, tn.TestOf, j.Test, j.ToolsKey)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "bind", tn.ID); err == nil || !strings.Contains(err.Error(), "test copy") {
		t.Fatalf("binding the test copy as the new VM: %v", err)
	}
	// It enrols again (its program restarted): adapted again, still no copy.
	if _, err := enrol("vm-clone", "fe:fc:fe:00:00:77", key, "127.0.0.2"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	tn = m.Nodes[j.Test.Node]
	m.mu.Unlock()
	if cmds = pollCmds(t, m, tn, nil); len(cmds) != 1 || cmds[0].Cmd != "adapt" {
		t.Fatalf("the test copy enrolled again and was told: %+v", cmds)
	}

	// Adapted: switched to its disk with the cards disconnected, started.
	fin, _ := json.Marshal(transfer.Status{Phase: "finalized", Finalized: true, Log: "[finalize] RESULT virtio=yes\n[finalize] finished\n"})
	// The manager takes the test VM's record away as soon as it starts it from
	// its disk: the poll that brought the word may still wait then, and ends
	// with "unknown node" (the real one is off by then).
	m.mu.Lock()
	secret := tn.Secret
	m.mu.Unlock()
	if _, err := m.poll(tn.ID, secret, fin, 50*time.Millisecond); err != nil && !strings.Contains(err.Error(), "unknown node") {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, tr = state(); tr != nil && tr.State == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the test VM was not started: %+v (%s)", tr, drv.said())
		}
		time.Sleep(10 * time.Millisecond)
	}
	drv.mu.Lock()
	o := drv.boot["77"]
	_, touched := drv.boot["1"]
	drv.mu.Unlock()
	if !o.Disconnect || !o.Start || !o.Virtio || len(o.MACs) != 0 || o.CPUs != 1 || touched {
		t.Fatalf("the test VM's switch: %+v (new VM touched: %v)", o, touched)
	}
	if js, _ = state(); js != "synced" {
		t.Fatalf("the job is %s after a test start, want synced", js)
	}
	if err := m.Action(j.ID, "delete", ""); err == nil || !strings.Contains(err.Error(), "end the test first") {
		t.Fatalf("removing a machine with a test VM: %v", err)
	}

	// End of the test: the clone goes, the job is as before.
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatal(err)
	}
	js, tr = state()
	m.mu.Lock()
	_, nodeLeft := m.Nodes[tn.ID]
	m.mu.Unlock()
	if js != "synced" || tr != nil || nodeLeft || !strings.HasSuffix(drv.said(), "disk 77; remove 77") {
		t.Fatalf("after the end: job %s, test %+v, node left %v, calls %s", js, tr, nodeLeft, drv.said())
	}
	if err := m.Action(j.ID, "test-end", ""); err == nil {
		t.Fatal("ending a test that is not there was accepted")
	}
	// After the end a machine with those addresses is nobody's.
	if _, err := enrol("vm-clone", "fe:fc:fe:00:00:77", key, "127.0.0.2"); err == nil {
		t.Fatal("a test VM was admitted after its test had ended")
	}

	// An adaptation that fails is said, and the test can be ended.
	if err := m.Action(j.ID, "test-start", ""); err != nil {
		t.Fatal(err)
	}
	waitTest("booting")
	tn, err = enrol("vm-clone2", "fe:fc:fe:00:00:77", key, "127.0.0.3")
	if err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, tn, nil)
	bad, _ := json.Marshal(transfer.Status{Phase: "failed", LastError: "finalize failed", Log: "[finalize] no system found on the disks\nFINALIZE FAILED: exit status 1\n"})
	pollCmds(t, m, tn, bad)
	if _, tr = state(); tr == nil || tr.State != "failed" || !strings.Contains(tr.Detail, "FINALIZE FAILED") {
		t.Fatalf("a failed adaptation: %+v", tr)
	}
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatal(err)
	}

	// A clone the platform refuses: said on the test, nothing to remove,
	// and the job is free again.
	drv.mu.Lock()
	drv.failClone, drv.calls = "not enough room on the datastore", nil
	drv.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err != nil {
		t.Fatal(err)
	}
	waitTest("failed")
	if _, tr = state(); !strings.Contains(tr.Detail, "not enough room on the datastore") {
		t.Fatalf("a refused clone: %+v", tr)
	}
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatal(err)
	}
	if js, tr = state(); js != "synced" || tr != nil || strings.Contains(drv.said(), "remove") {
		t.Fatalf("after a refused clone: job %s, test %+v, calls %s", js, tr, drv.said())
	}
	if err := m.Action(j.ID, "sync", ""); isBusy(err) {
		t.Fatalf("the job stayed busy after a refused clone: %v", err)
	}
}

// A destination hcimig cannot clone on says so; nothing is changed.
func TestTestStartNeedsAPlatformThatClones(t *testing.T) {
	var got dest.BootOptions
	dest.Register("noclone-test", func(map[string]string) (dest.Driver, error) { return ideDriver{&got}, nil })
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["nc"] = &Destination{Name: "nc", Driver: "noclone-test"}
	m.mu.Unlock()
	src := disksSource(t, m, "nc01", "scsi", 1)
	j, err := m.CreateJob(&Job{SourceNode: src.ID, Destination: "nc"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM, j.Passes = "synced", &dest.VM{ID: "1", Name: "x"}, []Pass{{OK: true}}
	m.mu.Unlock()
	if err := m.Action(j.ID, "test-start", ""); err == nil || !strings.Contains(err.Error(), "clone") {
		t.Fatalf("test start on a platform without a clone: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Test != nil || j.State != "synced" {
		t.Fatalf("job %s, test %+v", j.State, j.Test)
	}
}
