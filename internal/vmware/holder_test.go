package vmware

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A backup proxy that still has a disk of the VM attached: VMware cannot
// merge the VM's disks and does not name the proxy. (Two cases of a site,
// 2026-12-23, are explained by that.)
func TestWhoHoldsTheDiskIsNamed(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	proxy := &fakeVM{id: "vm-7", name: "backup-proxy", power: "poweredOn", ctrls: ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, label: "Hard disk 1", file: "[datastore 1] backup-proxy/backup-proxy.vmdk", capacity: size2},
			{key: 2001, ctrl: 1000, unit: 1, label: "Hard disk 2", file: "[datastore 1] web01/web01_1-000003.vmdk", capacity: size2}}}
	f.addVM(proxy)
	vm.leavesDelta, vm.locked = true, 1000
	c := connect(t, f)
	c.backoff = time.Microsecond
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	err = s.Close()
	var left *LeftError
	if !errors.As(err, &left) || !strings.Contains(left.Holder, `Hard disk 2 is in use by VM "backup-proxy" too`) || strings.Contains(left.Holder, "Hard disk 1") ||
		!strings.Contains(err.Error(), "do not delete the disk's files") {
		t.Fatalf("%v", err)
	}
	// What the manager shows of it begins with that VM.
	if !strings.HasPrefix(left.Why(), `Hard disk 2 is in use by VM "backup-proxy" too`) {
		t.Errorf("%q", left.Why())
	}
	// Tried again while it is held: the same word, nothing else is touched.
	tidy := func() error {
		stay, err := c.RemoveLeft("vm-1", left.Left(), func(string, ...interface{}) {})
		if (err == nil) != (len(stay) == 0) {
			t.Errorf("%v stays, %v", stay, err)
		}
		return err
	}
	var again *LeftError
	if err := tidy(); !errors.As(err, &again) || !again.Disks || again.Holder != left.Holder {
		t.Fatalf("still held: %v", err)
	}
	// A backup's snapshot is on the VM: not now.
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-b", name: "BACKUP", created: time.Now().UTC().Format(time.RFC3339)})
	tries := vm.merges
	if err := tidy(); err == nil || !strings.Contains(err.Error(), `it has snapshot "BACKUP"`) || vm.merges != tries || len(vm.snaps) != 1 {
		t.Fatalf("beside a backup's snapshot: %v, %d tries, %d snapshots", err, vm.merges-tries, len(vm.snaps))
	}
	vm.snaps, vm.locked = nil, 0
	if err := tidy(); err != nil || vm.unmerged {
		t.Fatalf("let go: %v, unmerged %v", err, vm.unmerged)
	}
	// Nothing left to do, also while that backup runs again.
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-b", name: "BACKUP", created: time.Now().UTC().Format(time.RFC3339)})
	if err := tidy(); err != nil {
		t.Fatal(err)
	}
}

// A tracking that VMware cannot read because the disk is attached elsewhere:
// said with the copy's result, and not reset for nothing.
func TestTrackingOfADiskInUseElsewhere(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.cbt, vm.ctkBroken = true, true
	f.addVM(&fakeVM{id: "vm-7", name: "backup-proxy", power: "poweredOn", ctrls: ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, label: "Hard disk 1", file: "[datastore 1] web01/web01.vmdk", capacity: size1}}})
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true, ResetCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if vm.cbtOff != 0 || !strings.Contains(s.TrackingReset(), "backup-proxy") {
		t.Fatalf("reset %d time(s): %q", vm.cbtOff, s.TrackingReset())
	}
	for i := 0; i < 2; i++ {
		if err := s.Disks[0].(*Disk).ProbeChanges(); err == nil || !IsFault(err, "FileFault") || !strings.Contains(err.Error(), "backup-proxy") {
			t.Fatalf("%v", err)
		}
	}
}
