package vmware

import (
	"errors"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// What a copy left is taken off the VM later, by its name; nothing else is.
func TestWhatIsLeftIsRemovedByName(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	c.backoff = time.Microsecond
	quiet := func(string, ...interface{}) {}
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-ours", name: "hcimig-m0a0a0a0a-20260101T000000Z"}, fakeSnap{id: "snapshot-b", name: "BACKUP"})
	left := (&LeftError{VM: "vm-1", Snapshot: "hcimig-m0a0a0a0a-20260101T000000Z", Err: errors.New("busy")}).Left()
	left = append(left, inventory.Left{Kind: "snapshot", Name: "BACKUP"})
	for i := 0; i < 2; i++ { // carried out twice: nothing to do the second time
		stay, err := c.RemoveLeft("vm-1", left, quiet)
		if err != nil || len(stay) != 0 {
			t.Fatalf("try %d: %v stays, %v", i+1, stay, err)
		}
		if len(vm.snaps) != 1 || vm.snaps[0].name != "BACKUP" || len(f.removed) != 1 {
			t.Fatalf("try %d: on the VM %v, removed %v", i+1, vm.snaps, f.removed)
		}
	}

	// Files that were not merged: asked again until VMware does it.
	vm.snaps, vm.unmerged, vm.locked = nil, true, 1000
	left = (&LeftError{VM: "vm-1", Disks: true, Err: errors.New("locked")}).Left()
	if stay, err := c.RemoveLeft("vm-1", left, quiet); err == nil || len(stay) != 1 || stay[0] != left[0] {
		t.Errorf("while the file is locked: %v stays, %v", stay, err)
	}
	vm.locked = 0
	if stay, err := c.RemoveLeft("vm-1", left, quiet); err != nil || len(stay) != 0 || vm.unmerged {
		t.Errorf("then: %v stays, %v; unmerged %v", stay, err, vm.unmerged)
	}
}
