package vmware

import (
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// A site, 2026-12-23: tracking is on and gives change ids, and VMware
// refuses every question with FileFault. The copy finds out by asking from
// its own state, and a reset (off, a snapshot, on) repairs it.
func TestTrackingThatDoesNotAnswerIsFoundAndReset(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.cbt, vm.ctkBroken = true, true
	f.cbtSince = map[string]map[int][]transfer.Extent{}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	d := s.Disks[0].(*Disk)
	old := d.ChangeToken()
	if err := d.ProbeChanges(); err == nil || !IsFault(err, "FileFault") {
		t.Fatalf("a record that cannot be read: %v", err)
	}
	if _, err := d.ChangedSince(old); err == nil || !IsFault(err, "FileFault") || !strings.Contains(err.Error(), "still the same tracking") {
		t.Fatalf("the refusal in words: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if vm.cbtOff != 0 || s.TrackingReset() != "" {
		t.Fatal("the tracking was touched without an order")
	}

	said := ""
	s, err = c.Open("vm-1", Options{EnableCBT: true, ResetCBT: true, ResetSaid: func(how string) { said = how }})
	if err != nil {
		t.Fatal(err)
	}
	if n := s.SnapshotName(); n == "" || strings.Contains(n, "tracking") || said != "done" {
		t.Fatalf("the copy's own snapshot after the reset is named %q, the reset is said to be %q", n, said)
	}
	if s.TrackingReset() != "done" || vm.cbtOff != 1 || !vm.cbt || len(vm.snaps) != 1 {
		t.Fatalf("reset %q, off %d time(s), on %v, %d snapshot(s)", s.TrackingReset(), vm.cbtOff, vm.cbt, len(vm.snaps))
	}
	d = s.Disks[0].(*Disk)
	if err := d.ProbeChanges(); err != nil {
		t.Fatalf("after the reset: %v", err)
	}
	if _, err := d.ChangedSince(old); err == nil || !strings.Contains(err.Error(), "started anew") {
		t.Fatalf("asked from before the reset: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 0 {
		t.Fatalf("snapshots left: %v", vm.snaps)
	}
}

// Whatever goes wrong in between, tracking is switched on again and the copy
// goes on; a powered-off VM is left alone.
func TestTrackingResetThatCannotBeDone(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOff")
	vm.cbt = true
	s, err := connect(t, f).Open("vm-1", Options{EnableCBT: true, ResetCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if vm.cbtOff != 0 || !strings.Contains(s.TrackingReset(), "powered off") {
		t.Fatalf("a powered-off VM: %d, %q", vm.cbtOff, s.TrackingReset())
	}

	f = newFake(t)
	vm, _ = f.webVM("vm-1", "poweredOn")
	vm.cbt, vm.noSnapPerm = true, true
	if s, err := connect(t, f).Open("vm-1", Options{EnableCBT: true, ResetCBT: true}); err == nil {
		s.Close()
		t.Fatal("a copy without a snapshot")
	}
	if vm.cbtOff != 1 || !vm.cbt {
		t.Fatalf("tracking stayed off: off %d, on %v", vm.cbtOff, vm.cbt)
	}
}
