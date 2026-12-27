package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// autoDriver creates a VM (or fails to) and counts.
type autoDriver struct {
	created   *int
	createErr error
}

func (autoDriver) Check(*dest.VMSpec) error { return nil }
func (d autoDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	if d.createErr != nil {
		return nil, d.createErr
	}
	*d.created++
	return &dest.VM{ID: "9", Name: s.Name, MACs: []string{"fe:fc:fe:00:00:01"}}, nil
}
func (autoDriver) BootImage(*dest.VM, *dest.VMSpec) error    { return nil }
func (autoDriver) BootDisk(*dest.VM, dest.BootOptions) error { return nil }
func (autoDriver) Manual() bool                              { return false }

// "Save and start": the new VM is created without a further click, and the
// first copy starts when the VM reports in. A creation that fails ends as
// a failed job and is not tried again by itself. Without the option
// nothing happens by itself.
func TestSaveAndStart(t *testing.T) {
	created := 0
	var drv autoDriver
	dest.Register("auto-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["a"] = &Destination{Name: "a", Driver: "auto-test"}
	source := func(id string) {
		m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: id, Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
				Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	}
	source("s1")
	source("s2")
	source("s3")
	m.mu.Unlock()
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 200; i++ {
			m.mu.Lock()
			done := ok()
			m.mu.Unlock()
			if done {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for: %s", what)
	}

	drv = autoDriver{created: &created}
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "a", AutoStart: true})
	if err != nil {
		t.Fatal(err)
	}
	waitFor("the VM created by itself", func() bool { return j.State == "provisioned" && j.VM != nil })
	if created != 1 {
		t.Fatalf("created %d VMs", created)
	}
	// The new VM reports in with empty disks: bound, and the first copy starts.
	m.mu.Lock()
	n := &Node{ID: "r1", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, MACs: j.VM.MACs,
		DiskMB: j.Spec.DiskMB, DiskData: []bool{false}, wake: make(chan struct{}, 1)}
	m.Nodes["r1"] = n
	// The manager measures how long the VM took from "created and started"
	// to reporting in, and the console is told the middle value.
	if j.ProvisionedAt == nil {
		t.Fatal("the time the VM was created is not recorded")
	}
	*j.ProvisionedAt = time.Now().Add(-90 * time.Second)
	m.matchReceiver(n)
	if j.State != "syncing" || j.PassNo != 1 {
		t.Fatalf("the first copy did not start by itself: state %q pass %d (%s)", j.State, j.PassNo, j.Detail)
	}
	if ri := m.reportInView(); j.ReportInSec < 89 || j.ReportInSec > 95 || ri["of"] != 1 || ri["typical_seconds"].(int) < 89 || ri["typical_seconds"].(int) > 95 ||
		!strings.Contains(strings.Join(j.Log, "\n"), "after it was created") {
		t.Fatalf("report-in time: %v %v", j.ReportInSec, ri)
	}
	sent := false
	for _, c := range m.Nodes["s1"].queue {
		if c.Cmd == "sync" && c.Job == j.ID && !c.Final {
			sent = true
		}
	}
	if !sent {
		t.Fatal("the source was not told to copy")
	}
	m.mu.Unlock()

	// Without the option: saved, nothing else.
	j2, err := m.CreateJob(&Job{SourceNode: "s2", Destination: "a"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	m.mu.Lock()
	m.autoStartTick()
	if j2.State != "new" || j2.VM != nil || created != 1 {
		t.Fatalf("a job saved without the option changed: %q", j2.State)
	}
	m.mu.Unlock()

	// A creation that fails: the job says so, once.
	drv = autoDriver{created: &created, createErr: errors.New("the datastore is full")}
	j3, err := m.CreateJob(&Job{SourceNode: "s3", Destination: "a", AutoStart: true})
	if err != nil {
		t.Fatal(err)
	}
	waitFor("the failure on the job", func() bool { return j3.State == "failed" })
	m.mu.Lock()
	defer m.mu.Unlock()
	if !strings.Contains(j3.Detail, "the new VM could not be created") || !strings.Contains(j3.Detail, "the datastore is full") {
		t.Fatalf("detail: %q", j3.Detail)
	}
	m.autoStartTick()
	if j3.autoRunning {
		t.Fatal("a failed creation must not be tried again by itself")
	}
}

// Set up while its source is away: the new VM is made, and the first copy begins by itself
// when the source reports in, hours later too. Nobody has to come back for it.
func TestSaveAndStartOfASourceThatIsAway(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s1", Kind: "agent", Name: "scanner", LastSeen: time.Now().Add(-time.Hour), JobID: "j", wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "scanner", Platform: "windows", OS: "Windows 10 Pro", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 1 << 30, Boot: true}}}}
	rcv := &Node{ID: "r1", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, MACs: []string{"fe:fc:fe:00:00:01"},
		DiskMB: []int64{1024}, DiskData: []bool{false}, wake: make(chan struct{}, 1)}
	j := &Job{ID: "j", Name: "scanner", SourceNode: "s1", Destination: "a", State: "provisioned", AutoStart: true, Path: "auto",
		VM: &dest.VM{ID: "9", Name: "scanner", MACs: rcv.MACs}, Spec: dest.SpecFor(src.Machine, "scanner", false)}
	m.Dests["a"] = &Destination{Name: "a", Driver: "auto-test"}
	m.Nodes["s1"], m.Nodes["r1"], m.Jobs["j"] = src, rcv, j
	const waits = "waits: the PC may be asleep or switched off; this copy starts by itself when it is back"
	m.matchReceiver(rcv)
	if j.State != "ready" || j.SourceWait == nil || j.Detail != waits {
		t.Fatalf("the source is away: %q, %q", j.State, j.Detail)
	}
	*j.SourceWait = time.Now().Add(-30 * time.Hour)
	m.sourceWaitTick()
	if j.State != "ready" || j.SourceWait == nil || j.Detail != waits {
		t.Fatalf("a day later: %q, %q", j.State, j.Detail)
	}
	src.LastSeen = time.Now()
	m.sourceWaitTick()
	if j.State != "syncing" || j.PassNo != 1 || j.SourceWait != nil {
		t.Fatalf("it is back: %q, pass %d, %q", j.State, j.PassNo, j.Detail)
	}
	// Without "start by itself" a person starts it: as before.
	j.State, j.PassNo, j.Passes, j.AutoStart, j.Receiver, rcv.JobID, src.LastSeen = "provisioned", 0, nil, false, "", "", time.Now().Add(-time.Hour)
	m.matchReceiver(rcv)
	if j.State != "ready" || j.SourceWait != nil || j.Detail != "" {
		t.Fatalf("saved only: %q, %q", j.State, j.Detail)
	}
}

// A new VM that hcimig made and that has never reported in is there: an order to copy
// says to look at it, not that this machine has none.
func TestACopyToANewVMThatNeverReported(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s1", Kind: "agent", Name: "web01", LastSeen: time.Now(), JobID: "j", wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "web01", Platform: "linux", Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	j := &Job{ID: "j", Name: "web01", SourceNode: "s1", Destination: "a", State: "failed", Path: "auto", Spec: dest.SpecFor(src.Machine, "web01", false)}
	m.Nodes["s1"], m.Jobs["j"] = src, j
	for _, c := range []struct {
		vm   *dest.VM
		want string
	}{{&dest.VM{ID: "9", Name: "web01"}, "the new VM is not reporting in: check that it is on"}, {nil, "this machine has no new VM yet"}} {
		j.VM = c.vm
		if err := m.startPass(j, false); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("made: %v, the answer: %v", c.vm != nil, err)
		}
	}
}
