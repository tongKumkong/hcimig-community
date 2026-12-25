package vmware

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// chainVM: a VM that runs on delta files, readable over NFC only. snap: its
// owner's snapshot of last week, "" for a linked clone.
func chainVM(t *testing.T, power, snap string) (*fakeVC, *fakeVM, [][]byte, *fakeNFC, *Client) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", power)
	vm.chain = true
	if snap != "" {
		vm.snaps = []fakeSnap{{id: "snapshot-a", name: snap, created: time.Now().Add(-7 * 24 * time.Hour).UTC().Format(time.RFC3339)}}
	}
	nf := &fakeNFC{disks: map[string][]byte{
		"[datastore 1] web01/web01-000001.vmdk":   data[0],
		"[datastore 1] web01/web01_1-000001.vmdk": data[1],
		"[datastore 1] web01/web01_2-000001.vmdk": data[2],
	}}
	useFakeNFC(t, nf)
	c := connect(t, f)
	c.backoff = time.Microsecond
	return f, vm, data, nf, c
}

func noteWith(s *Session, part string) bool {
	return strings.Contains(strings.Join(s.Machine.Notes, "\n"), part)
}

// A VM with an old snapshot was refused with the advice to delete it: a change
// on a production VM, and a list of exceptions at a site with thousands. It is
// read as it is, its owner's snapshot stays, and no tracking begins on top.
func TestAVMWithItsOwnersSnapshotIsReadAsItIs(t *testing.T) {
	for _, tc := range []struct{ power, snap, says string }{
		{"poweredOn", "before patching", `"before patching"`}, {"poweredOff", "before patching", `"before patching"`},
		{"poweredOn", "", "linked clone"}, {"poweredOff", "", "linked clone"},
	} {
		f, vm, data, _, c := chainVM(t, tc.power, tc.snap)
		was := len(vm.snaps)
		if err := c.WouldRefuse("vm-1", Options{}, false); err != nil {
			t.Fatalf("%+v: before a cutover: %v", tc, err)
		}
		s, err := c.Open("vm-1", Options{EnableCBT: true, SkipUnused: true, ResetCBT: true})
		if err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		for _, d := range s.Disks {
			name := d.Info().Name // "Hard disk 1" is data[0]
			if !bytes.Equal(readAll(t, d), data[name[len(name)-1]-'1']) {
				t.Fatalf("%+v: %s is not the source's", tc, name)
			}
		}
		if vm.cbtAsked != 0 || vm.cbtOff != 0 || !noteWith(s, "was not switched on") || !noteWith(s, tc.says) || s.TrackingReset() == "" || s.TrackingReset() == "done" {
			t.Fatalf("%+v: tracking was touched (%d, %d), reset %q:\n%s", tc, vm.cbtAsked, vm.cbtOff, s.TrackingReset(), strings.Join(s.Machine.Notes, "\n"))
		}
		if err := s.Close(); err != nil {
			t.Fatalf("%+v: %v", tc, err)
		}
		own := 0
		if tc.power == "poweredOn" {
			own = 1
		}
		if len(f.created) != own || len(f.removed) != own || len(vm.snaps) != was || was == 1 && vm.snaps[0].id != "snapshot-a" || vm.merges != 0 {
			t.Fatalf("%+v: created %v, removed %v, left %+v, %d merges", tc, f.created, f.removed, vm.snaps, vm.merges)
		}
	}
}

// A leftover of hcimig's own on top of the owner's snapshot goes, and the copy
// goes on; the owner's is not counted as one that did not go.
func TestOwnLeftoverOnTopOfTheOwnersSnapshot(t *testing.T) {
	f, vm, _, _, c := chainVM(t, "poweredOn", "before patching")
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-h", name: "hcimig-20260101T000000Z"})
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil || len(vm.snaps) != 1 || vm.snaps[0].id != "snapshot-a" || len(f.removed) != 2 {
		t.Fatalf("%v, left %+v, removed %v", err, vm.snaps, f.removed)
	}
}

// Files of a removed snapshot that VMware has still to merge are not taken for
// a chain that stays: hcimig would merge them when its own snapshot goes.
func TestUnmergedFilesAreNotAChainThatStays(t *testing.T) {
	_, vm, _, _, c := chainVM(t, "poweredOn", "before patching")
	vm.unmerged = true
	if _, err := c.Open("vm-1", Options{}); err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "Consolidate") || vm.merges != 0 {
		t.Fatalf("%v, %d merges", err, vm.merges)
	}
}

// The owner deletes the snapshot below hcimig's while the disks are read:
// VMware merges the file that is being read into another, and the name is free
// for the next snapshot's.
func TestSnapshotBelowOursDeletedMeanwhile(t *testing.T) {
	f, vm, _, _, c := chainVM(t, "poweredOn", "before patching")
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	vm.chain, vm.snaps = false, vm.snaps[1:]
	f.mu.Unlock()
	if err := s.Close(); !errors.Is(err, ErrSnapshotDeleted) || !strings.Contains(err.Error(), "below hcimig's") || len(vm.snaps) != 0 {
		t.Fatalf("%v, left %+v", err, vm.snaps)
	}
}

// Without the host's NFC service the refusal stays, with what to do.
func TestChainWithoutNFC(t *testing.T) {
	_, vm, _, nf, c := chainVM(t, "poweredOn", "before patching")
	nf.refuse = errors.New("connection refused")
	if _, err := c.Open("vm-1", Options{}); err == nil || !strings.Contains(err.Error(), "902") || !strings.Contains(err.Error(), "Delete All") || len(vm.snaps) != 1 {
		t.Fatalf("%v, left %+v", err, vm.snaps)
	}
}

// Tracking that was on before the snapshot is used; one that somebody switched
// on beside it is not, also after the snapshot is gone, until it is reset.
func TestTrackingBesideASnapshot(t *testing.T) {
	_, vm, _, _, c := chainVM(t, "poweredOn", "before patching")
	vm.cbt = true
	judge := func(was transfer.RecordPoint) (transfer.RecordDoubt, transfer.RecordPoint) {
		t.Helper()
		s, err := c.Open("vm-1", Options{EnableCBT: true})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		d := s.Disks[0].(*Disk)
		doubt, kept := d.JudgeRecord(was)
		return doubt, transfer.RecordPoint{Token: d.changeID, Size: d.size, Kept: kept}
	}
	for _, on := range []string{"true", ""} {
		vm.snaps[0].tracked = on
		if doubt, _ := judge(transfer.RecordPoint{}); doubt.Kind != "" {
			t.Fatalf("tracking from before the snapshot (%q): %+v", on, doubt)
		}
	}
	vm.snaps[0].tracked = "false"
	doubt, last := judge(transfer.RecordPoint{})
	if doubt.Kind != doubtBeside || !strings.Contains(doubt.Why, "before patching") {
		t.Fatalf("switched on beside the snapshot: %+v", doubt)
	}
	vm.snaps = nil
	if doubt, last = judge(last); doubt.Kind != doubtBeside {
		t.Fatalf("the snapshot is gone, the tracking is the same: %+v", doubt)
	}
	vm.changeUUID = "52 bb"
	if doubt, _ = judge(last); doubt.Kind != "" {
		t.Fatalf("after a reset: %+v", doubt)
	}
}
