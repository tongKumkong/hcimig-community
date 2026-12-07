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
