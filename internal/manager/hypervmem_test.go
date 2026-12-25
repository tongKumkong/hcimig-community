package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

// A Hyper-V VM with dynamic memory: the list, the plan, the capacity and the
// new VM carry the most it was seen with, and that is kept over a restart of
// the host's agent, for a VM that is off by now, and until its VM is made.
func TestDynamicMemoryDecidesTheNewVMsSize(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	m.hostListWait = 50 * time.Millisecond
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	const id, off = "6F1C2A1E-0d6b-4d1e-9a51-1f2e3d4c5b6a", "11111111-2222-3333-4444-555555555555"
	list := func(most int64) {
		t.Helper()
		d := &inventory.DynamicMemory{Startup: 2048, Most: most, Maximum: 32768}
		b, _ := json.Marshal(collector.Status{Collector: true, Host: &collector.HostInfo{Name: "HV01", ListedAt: time.Now(), VMs: []collector.HostVM{
			{ID: id, Name: "db01", State: "Running", Generation: 2, CPUs: 4, MemoryMB: d.Need(), Dynamic: d, Disks: 1, DiskBytes: 1 << 30},
			{ID: off, Name: "old-app", State: "Off", Generation: 1, CPUs: 2, MemoryMB: 2048, Dynamic: &inventory.DynamicMemory{Startup: 2048, Maximum: 16384}, Disks: 1, DiskBytes: 1 << 30},
		}}})
		pollCmds(t, m, n, b)
	}
	list(24576)
	list(4096) // the host's agent was started again, at night
	_, vms := api(t, m, srv, "GET", "/api/connections/HV01/vms", nil)
	rows, _ := vms["vms"].([]interface{})
	if len(rows) != 2 {
		t.Fatalf("%v", vms)
	}
	db, old := rows[0].(map[string]interface{}), rows[1].(map[string]interface{})
	if db["memory_mb"].(float64) != 24576 || db["notes"] != nil {
		t.Errorf("the list says %v", db)
	}
	if b, _ := json.Marshal(old["notes"]); old["memory_mb"].(float64) != 2048 || !strings.Contains(string(b), "2 GB is what it starts with, not what it uses (its maximum is 16 GB)") {
		t.Errorf("the VM that is off: %v", old)
	}
	code, r := api(t, m, srv, "POST", "/api/mappings/resolve", map[string]interface{}{"connection": "HV01", "refs": []string{id}})
	if b, _ := json.Marshal(r); code != 200 || !strings.Contains(string(b), `"memory_mb":24576`) {
		t.Errorf("counted for the destination: %d %s", code, b)
	}

	machine := func(most int64) *inventory.Machine {
		d := &inventory.DynamicMemory{Startup: 2048, Most: most, Maximum: 32768}
		return &inventory.Machine{Platform: "hyperv", Firmware: "uefi", CPUs: 4, MemoryMB: d.Need(), Dynamic: d, Notes: []string{"first", d.Note(), "last"},
			Disks: []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:01"}}}
	}
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "db01", Via: "HV01", VMRef: id, Machine: machine(4096)}, "10.1.1.5")
	if err != nil {
		t.Fatal(err)
	}
	j, err := m.CreateJob(&Job{SourceNode: src.ID})
	if err != nil {
		t.Fatal(err)
	}
	mem := func() int64 { m.mu.Lock(); defer m.mu.Unlock(); return m.Jobs[j.ID].Spec.MemoryMB }
	log := func() string { m.mu.Lock(); defer m.mu.Unlock(); return strings.Join(m.Jobs[j.ID].Log, "\n") }
	if mem() != 24576 || !strings.Contains(log(), "the new VM gets 24 GB, the most this VM was seen with (it starts with 2 GB; its maximum is 32 GB)") {
		t.Fatalf("the new VM gets %d MB\n%s", mem(), log())
	}
	// More is seen while the machine waits for its wave.
	m.noteMachine(src.ID, src.Secret, machine(28672))
	if mem() != 28672 || !strings.Contains(log(), "the new VM gets 28 GB of memory instead of 24 GB") {
		t.Fatalf("after more was seen: %d MB\n%s", mem(), log())
	}
	// Less, or off: nothing changes and nothing is said.
	before := log()
	m.noteMachine(src.ID, src.Secret, machine(0))
	if mem() != 28672 || log() != before {
		t.Fatalf("after the VM was switched off: %d MB\n%s", mem(), strings.TrimPrefix(log(), before))
	}
	// A person's own number stays.
	m.mu.Lock()
	m.Jobs[j.ID].Spec.MemoryMB = 8192
	m.mu.Unlock()
	m.noteMachine(src.ID, src.Secret, machine(32768))
	if mem() != 8192 {
		t.Fatalf("a person's size became %d MB", mem())
	}
}
