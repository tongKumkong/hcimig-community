package vmware

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// Another program at work on the VM: whatever moment of it the copy meets,
// it waits (transfer.HeldText) and leaves the VM as it was. Found 2026-12-24:
// only a snapshot on the VM's list was known as such; the merge after it, a
// refused call and a running task ended the copy, one with the advice to
// consolidate disks that were being consolidated.
func TestACopyWaitsForWhateverABackupDoes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		vm    func(vm *fakeVM)
		words []string
	}{
		{"its snapshot is being merged", func(vm *fakeVM) { vm.unmerged, vm.doing = true, []string{"RemoveSnapshot_Task"} }, []string{"files merged", `EXAMPLE\\backup`}},
		{"powered off, while the files are merged", func(vm *fakeVM) { vm.power, vm.doing = "poweredOff", []string{"ConsolidateVMDisks_Task"} }, []string{"being merged"}},
		{"the merge did not work and is tried again hours later", func(vm *fakeVM) { vm.unmerged = true }, []string{"Snapshots, Consolidate"}},
		{"another task runs", func(vm *fakeVM) { vm.snapFault = "TaskInProgress" }, []string{"another task runs"}},
		{"the call is switched off", func(vm *fakeVM) { vm.snapFault = "MethodDisabled" }, []string{"switched off"}},
		{"changed in the same moment", func(vm *fakeVM) { vm.snapFault = "ConcurrentAccess" }, []string{"changes the VM"}},
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOn")
		tc.vm(vm)
		c := connect(t, f)
		c.backoff = time.Microsecond
		_, err := c.Open("vm-1", Options{Quiesce: true})
		if err == nil || !transfer.IsHeld(err.Error()) {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		for _, w := range tc.words {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: %q is not said: %v", tc.name, w, err)
			}
		}
		if len(vm.snaps) != 0 || vm.merges != 0 {
			t.Errorf("%s: left %d snapshot(s), merged %d time(s)", tc.name, len(vm.snaps), vm.merges)
		}
	}
	// Any other refusal ends the copy as before.
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.noSnapPerm = true
	if _, err := connect(t, f).Open("vm-1", Options{}); err == nil || transfer.IsHeld(err.Error()) {
		t.Fatalf("a missing privilege: %v", err)
	}
}

// Asked before a cutover does anything to the source: a running task and a
// call that is switched off count too, as far as they stand in the way.
func TestBeforeACutoverRunningTasksCount(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	ask := func(off bool, doing, disabled string) error {
		f.mu.Lock()
		vm.doing, vm.disabled = strings.Fields(doing), strings.Fields(disabled)
		f.mu.Unlock()
		return c.WouldRefuse("vm-1", Options{}, off)
	}
	for _, tc := range []struct {
		doing, disabled string
		on, off         bool // the final copy waits: of a VM that stays on, of one shut down first
	}{
		{"", "", false, false},
		{"RemoveSnapshot_Task", "", true, true},
		{"RelocateVM_Task", "", true, true},
		{"CloneVM_Task", "", true, false},
		{"ReconfigVM_Task", "", false, false}, // no reason: over in a moment, and vSphere says so itself
		{"", "PowerOnVM_Task CreateSnapshot_Task", true, false},
		{"", "PowerOnVM_Task", false, false},
	} {
		for off, want := range map[bool]bool{false: tc.on, true: tc.off} {
			if err := ask(off, tc.doing, tc.disabled); (err != nil) != want || err != nil && !transfer.IsHeld(err.Error()) {
				t.Errorf("task %q, switched off %q, shut down first %v: %v", tc.doing, tc.disabled, off, err)
			}
		}
	}
}
