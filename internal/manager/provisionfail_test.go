package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// halfDriver: the platform began the VM and then failed.
type halfDriver struct{ autoDriver }

// halfState: what the test platform holds of VM 4711.
var halfState struct {
	name    string // "" = gone
	deleted int
	creates int
	fail    bool
}

func (halfDriver) RemoveHalfMade(id, name string) (bool, error) {
	switch {
	case halfState.name == "":
		return true, nil
	case halfState.name != name:
		return false, errors.New("the VM with id " + id + " on HCI is called \"" + halfState.name + "\", not \"" + name + "\": hcimig does not delete it. Look at it in HCI")
	}
	halfState.name = ""
	halfState.deleted++
	return false, nil
}

func (halfDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	halfState.creates++
	if !halfState.fail {
		return &dest.VM{ID: "4712", Name: s.Name}, nil
	}
	halfState.name = s.Name
	return &dest.VM{ID: "4711", Name: s.Name}, errors.New("The guest memory size (MB) must be an integral multiple of 512")
}

// A creation a person asked for that fails: the job is failed with the
// reason (said once), the step and a log line, the machine list shows it as
// a problem with its cause, and the half-made VM is named. The manager's own
// warnings of the job reach its log too.
func TestProvisionFailureReachesTheJob(t *testing.T) {
	dest.Register("half-test", func(map[string]string) (dest.Driver, error) { return halfDriver{}, nil })
	halfState.fail, halfState.creates, halfState.deleted, halfState.name = true, 0, 0, ""
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "half-test"}
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "s1", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "s1", Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "h"})
	if err != nil {
		t.Fatal(err)
	}
	m.jt(j).Event(trace.Warn, "api.hci", "HCI task \"create VM\" (VM 4711): failed after 39s", nil)
	err = m.Action(j.ID, "provision", "")
	if err == nil || strings.Count(err.Error(), "creating the VM failed") != 1 || !strings.Contains(err.Error(), "half-made VM (id 4711") {
		t.Fatalf("answer: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "failed" || j.FailedStep != "provision.create" || j.HalfMadeVM != "4711" {
		t.Fatalf("state %q step %q half %q", j.State, j.FailedStep, j.HalfMadeVM)
	}
	if !strings.Contains(j.Detail, "multiple of 512") || strings.Contains(j.Detail, "creating the VM failed") {
		t.Fatalf("detail: %q", j.Detail)
	}
	log := strings.Join(j.Log, "\n")
	if !strings.Contains(log, "the new VM could not be created") || !strings.Contains(log, `HCI task "create VM" (VM 4711): failed`) {
		t.Fatalf("log:\n%s", log)
	}
	r := m.jobRow(j, m.rowContext())
	if r.Group != "problem" || r.Cause != "failed:provision.create" {
		t.Fatalf("row: group %q cause %q", r.Group, r.Cause)
	}
}

// A new VM that was started and never reports in: one warning in its trail
// and log, and the machine list shows it as a problem with its cause.
func TestVMLateReportIn(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().Add(-6 * time.Minute)
	j := &Job{ID: "jl1", Name: "web07", State: "provisioned", Destination: "h", ProvisionedAt: &at, VM: &dest.VM{ID: "88"}}
	m.Jobs[j.ID] = j
	m.track(j)
	m.warnLateVMs()
	m.warnLateVMs()
	m.applyJobNotes()
	n := strings.Count(strings.Join(j.Log, "\n"), "has not reported in")
	if n != 1 {
		t.Fatalf("%d warnings in the log:\n%s", n, strings.Join(j.Log, "\n"))
	}
	r := m.jobRow(j, m.rowContext())
	if r.Group != "problem" || r.Cause != "vm-late:h" || !strings.Contains(causeText(r.Cause), "has not reported in") {
		t.Fatalf("row: %q %q", r.Group, r.Cause)
	}
	fresh := time.Now()
	j.ProvisionedAt = &fresh
	if r := m.jobRow(j, m.rowContext()); r.Cause != "" {
		t.Fatalf("a VM started a moment ago is not late: %q", r.Cause)
	}
}

// A half-made VM is never left next to a second one: the VM is not created
// again while one is on record; a person has it deleted (only under the
// name hcimig gave it), or says it is gone; then the creation runs again.
func TestHalfMadeVMIsClearedBeforeTheNextTry(t *testing.T) {
	dest.Register("half-test", func(map[string]string) (dest.Driver, error) { return halfDriver{}, nil })
	halfState.fail, halfState.creates, halfState.deleted, halfState.name = true, 0, 0, ""
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["h"] = &Destination{Name: "h", Driver: "half-test"}
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "s1", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "s1", Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "provision", ""); err == nil {
		t.Fatal("the creation should fail")
	}
	halfState.fail = false
	// Not created again next to it.
	err = m.Action(j.ID, "provision", "")
	if err == nil || !strings.Contains(err.Error(), "half-made VM (id 4711") || !strings.Contains(err.Error(), "Delete it first") || halfState.creates != 1 {
		t.Fatalf("a second try: %v (creates %d)", err, halfState.creates)
	}
	// Another VM has the id under another name: refused, nothing deleted.
	own := halfState.name
	halfState.name = "somebody-elses-vm"
	if err := m.Action(j.ID, "remove-half-made", ""); err == nil || !strings.Contains(err.Error(), "hcimig does not delete it") || halfState.deleted != 0 {
		t.Fatalf("another VM under the id: %v", err)
	}
	m.mu.Lock()
	if j.HalfMadeVM != "4711" {
		t.Fatal("the mark must stay after a refusal")
	}
	m.mu.Unlock()
	// Its own: deleted, said in the record, the detail no longer speaks of it.
	halfState.name = own
	if err := m.Action(j.ID, "remove-half-made", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	log := strings.Join(j.Log, "\n")
	if j.HalfMadeVM != "" || halfState.deleted != 1 || strings.Contains(j.Detail, "half-made") || !strings.Contains(j.Detail, "multiple of 512") || !strings.Contains(log, "was deleted on the platform, with its empty disks") {
		t.Fatalf("after the delete: half %q deleted %d detail %q\n%s", j.HalfMadeVM, halfState.deleted, j.Detail, log)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "remove-half-made", ""); err == nil || !strings.Contains(err.Error(), "no half-made VM on record") {
		t.Fatalf("nothing to delete: %v", err)
	}
	// Now it is created.
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.VM == nil || j.VM.ID != "4712" || halfState.creates != 2 {
		t.Fatalf("vm %+v creates %d", j.VM, halfState.creates)
	}
	m.mu.Unlock()

	// Deleted by hand on the platform: the person says so, hcimig deletes nothing.
	halfState.fail = true
	m.mu.Lock()
	m.Nodes["s2"] = &Node{ID: "s2", Kind: "agent", Name: "s2", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "s2", Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j2, err := m.CreateJob(&Job{SourceNode: "s2", Destination: "h"})
	if err != nil {
		t.Fatal(err)
	}
	m.Action(j2.ID, "provision", "")
	if err := m.Action(j2.ID, "remove-half-made", "gone"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j2.HalfMadeVM != "" || halfState.deleted != 1 || !strings.Contains(strings.Join(j2.Log, "\n"), "as a person confirmed: nothing was deleted by hcimig") {
		t.Fatalf("gone: half %q deleted %d\n%s", j2.HalfMadeVM, halfState.deleted, strings.Join(j2.Log, "\n"))
	}
	m.mu.Unlock()
	// Removed with its new VM: a half-made one goes too.
	m.Action(j2.ID, "provision", "")
	if err := m.Action(j2.ID, "delete", "with-vm"); err != nil {
		t.Fatal(err)
	}
	if halfState.deleted != 2 || halfState.name != "" {
		t.Fatalf("removed with its VM: deleted %d, still there %q", halfState.deleted, halfState.name)
	}
}
