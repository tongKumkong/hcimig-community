package vmware

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// A site, 2026-12-23 (vCenter 6.0): the snapshot was removed, merging the
// VM's disks ended with FileLocked, the second try did not find the snapshot
// any more, and the record said "removed snapshot" while the VM went on
// running on its delta files.
func TestDisksAreMergedAfterTheSnapshot(t *testing.T) {
	setup := func(t *testing.T, locked int) (*fakeVC, *fakeVM, *Client, *strings.Builder) {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOn")
		vm.leavesDelta, vm.locked = true, locked
		c := connect(t, f)
		c.backoff = time.Microsecond
		var said strings.Builder
		return f, vm, c, &said
	}
	log := func(b *strings.Builder) func(string, ...interface{}) {
		return func(f string, a ...interface{}) { fmt.Fprintf(b, f+"\n", a...) }
	}

	// The file is let go after a moment: merged at the third try.
	_, vm, c, said := setup(t, 2)
	s, err := c.Open("vm-1", Options{Logf: log(said)})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil || vm.unmerged || vm.merges != 3 {
		t.Fatalf("locked twice: %v, unmerged %v after %d tries", err, vm.unmerged, vm.merges)
	}
	if !strings.Contains(said.String(), "removed snapshot") {
		t.Fatalf("the record does not say that it is removed:\n%s", said)
	}

	// It stays locked: said as what it is, not as removed.
	f, vm, c, said := setup(t, 1000)
	s, err = c.Open("vm-1", Options{Logf: log(said)})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Close()
	var left *LeftError
	if !errors.As(err, &left) || !left.Disks || !IsFault(err, "FileLocked") || !strings.Contains(err.Error(), "could not consolidate") {
		t.Fatalf("locked for good: %v", err)
	}
	if len(vm.snaps) != 0 || len(f.removed) != 1 || strings.Contains(said.String(), "removed snapshot") || strings.Contains(err.Error(), "was not removed") {
		t.Fatalf("removed %v; %v; record:\n%s", f.removed, err, said)
	}

	// Another reader does not merge disks that are not its doing; it says
	// what to do, and takes no snapshot.
	tries := vm.merges
	_, err = c.Open("vm-1", Options{})
	if err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "Snapshots, Consolidate") || vm.merges != tries || len(f.created) != 1 {
		t.Fatalf("unmerged disks: %v; %d more tries, snapshots %v", err, vm.merges-tries, f.created)
	}
	// The reader that left them asks again, and says so when it still fails.
	_, err = c.Open("vm-1", Options{Consolidate: true})
	if !errors.As(err, &left) || !left.Disks || !strings.Contains(err.Error(), "the last copy's snapshot") || len(f.created) != 1 {
		t.Fatalf("asked again while locked: %v", err)
	}
	// The lock is gone: the next copy merges them and goes on.
	vm.locked, vm.leavesDelta = 0, false
	s, err = c.Open("vm-1", Options{Consolidate: true})
	if err != nil || vm.unmerged {
		t.Fatalf("asked again: %v, unmerged %v", err, vm.unmerged)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}

// The removal itself can fail at the merge and take the snapshot off the VM
// all the same (the next try answers that it does not exist).
func TestSnapshotGoneAfterAFailedRemoval(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	c.backoff = time.Microsecond
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	vm.failsAtMerge = true
	if err := s.Close(); err != nil || vm.unmerged || vm.merges != 1 {
		t.Fatalf("%v, unmerged %v after %d tries", err, vm.unmerged, vm.merges)
	}
}
