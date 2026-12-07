package vmware

import (
	"errors"
	"strings"
	"testing"
)

// Two managers on one vCenter: a reader removes its own manager's leftovers
// and old-format ones, stops at another manager's snapshot without removing
// it, and removes that one only when told to take over from it.
func TestSnapshotsOfAnotherManagerAreLeftAlone(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)

	// Manager A copies: its snapshot carries its id and name.
	a, err := c.Open("vm-1", Options{Owner: "aaaa1111", OwnerName: "Bangkok DC"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(a.SnapshotName(), "hcimig-maaaa1111-") || SnapshotOwner(a.SnapshotName()) != "aaaa1111" {
		t.Fatalf("name %q", a.SnapshotName())
	}
	// Manager B copies the same VM meanwhile: refused, nothing removed.
	_, err = c.Open("vm-1", Options{Owner: "bbbb2222", OwnerName: "Chiang Mai"})
	var om *OtherManagerError
	if !errors.As(err, &om) || om.Owner != "aaaa1111" || om.OwnerName != "Bangkok DC" || len(f.removed) != 0 || len(vm.snaps) != 1 {
		t.Fatalf("B: %v; removed %v", err, f.removed)
	}
	if !strings.Contains(err.Error(), `manager "Bangkok DC" (aaaa1111) is copying this VM`) {
		t.Fatalf("message: %v", err)
	}
	// A reader without an id (an old build) does not remove it either.
	if _, err := c.Open("vm-1", Options{}); !errors.As(err, &om) {
		t.Fatalf("old reader: %v", err)
	}
	// A crashes (its snapshot stays); B is told to take over from A.
	s, err := c.Open("vm-1", Options{Owner: "bbbb2222", Adopt: []string{"aaaa1111"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.removed) != 1 || SnapshotOwner(f.removed[0]) != "aaaa1111" {
		t.Fatalf("take over: removed %v", f.removed)
	}
	s.Close()
	// Old-format leftovers (before ids) are removed by any reader.
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-old", name: "hcimig-20260101T000000Z"})
	s, err = c.Open("vm-1", Options{Owner: "bbbb2222"})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if f.removed[len(f.removed)-2] != "hcimig-20260101T000000Z" {
		t.Fatalf("old leftover: %v", f.removed)
	}
	if !ValidOwner("aaaa1111") || ValidOwner("AAAA1111") || ValidOwner("aaa") {
		t.Fatal("ValidOwner")
	}
}
