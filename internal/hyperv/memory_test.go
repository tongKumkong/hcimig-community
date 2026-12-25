package hyperv

import (
	"context"
	"strings"
	"testing"
)

// A VM with dynamic memory needs what it works with, not what it starts
// with: a database server that starts with 2 GB and has 24 now. The most it
// was seen with counts, also when it breathes out or is switched off later.
func TestDynamicMemoryIsWhatTheVMUses(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.vm["dynamic_memory"], f.vm["memory"], f.vm["memory_maximum"] = true, int64(2)<<30, int64(32)<<30
	c := New(Config{Runner: f})
	for _, look := range []struct {
		assigned, demand, want int64
		unknown                bool
	}{
		{0, 0, 2048, true},
		{4300 << 20, 0, 4608, false},
		{24 << 30, 20 << 30, 24576, false},
		{6 << 30, 5 << 30, 24576, false},
		{6 << 30, 28 << 30, 28672, false}, // a host that is short of memory
		{0, 0, 28672, false},
		{40 << 30, 0, 32768, false},
	} {
		f.vm["memory_assigned"], f.vm["memory_demand"] = look.assigned, look.demand
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		if m.MemoryMB != look.want || m.Dynamic == nil || m.Dynamic.Unknown() != look.unknown || !strings.Contains(strings.Join(m.Notes, "\n"), m.Dynamic.Note()) {
			t.Fatalf("assigned %d, demand %d: %d MB, want %d (%+v)\n%s", look.assigned, look.demand, m.MemoryMB, look.want, m.Dynamic, strings.Join(m.Notes, "\n"))
		}
	}
	// A VM with a fixed size is as it was.
	f.vm["dynamic_memory"], f.vm["memory_assigned"] = false, int64(2)<<30
	if m, err := c.Inventory(context.Background(), vmID); err != nil || m.MemoryMB != 2048 || m.Dynamic != nil {
		t.Fatalf("%+v %v", m, err)
	}
	// The host's list says the same.
	f.listRaw = `{"host":"HV01","os":"x","vms":[{"id":"` + vmID + `","name":"db","state":"Running","memory":2147483648,"dynamic_memory":true,"memory_assigned":6442450944,"memory_demand":1,"memory_maximum":34359738368},` +
		`{"id":"11111111-2222-3333-4444-555555555555","name":"off","state":"Off","memory":2147483648,"dynamic_memory":true,"memory_assigned":0,"memory_maximum":34359738368},` +
		`{"id":"21111111-2222-3333-4444-555555555555","name":"fixed","state":"Off","memory":4294967296,"dynamic_memory":false}]}`
	_, vms, err := New(Config{Runner: f}).ListVMs(context.Background())
	if err != nil || len(vms) != 3 || vms[0].MemoryMB != 6144 || vms[0].Dynamic.Unknown() || vms[1].MemoryMB != 4096 || vms[1].Dynamic != nil || vms[2].MemoryMB != 2048 || !vms[2].Dynamic.Unknown() {
		t.Fatalf("%+v %v", vms, err)
	}
	for _, s := range []string{scriptList(), scriptInventory(vmID)} {
		for _, w := range []string{"MemoryStartup", "DynamicMemoryEnabled", "MemoryAssigned", "MemoryDemand", "MemoryMaximum"} {
			if !strings.Contains(s, "$vm."+w) {
				t.Errorf("the script does not ask for %s", w)
			}
		}
	}
}
