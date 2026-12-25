package scp_test

import (
	"context"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A snapshot a copy could not delete is taken away later by its id; no other
// one is.
func TestWhatIsLeftIsRemovedByID(t *testing.T) {
	r := newRig(t)
	ours := r.f.AddSnapshot(r.vm, "hcimig-m0a0a0a0a-20260101-000000")
	theirs := r.f.AddSnapshot(r.vm, "before the upgrade")
	left := []inventory.Left{{Kind: "snapshot", Name: "hcimig-m0a0a0a0a-20260101-000000", ID: ours}, {Kind: "snapshot", Name: "before the upgrade", ID: theirs}}
	for i := 0; i < 2; i++ {
		stay, err := r.c.RemoveLeft(context.Background(), r.vm, left)
		if err != nil || len(stay) != 0 {
			t.Fatalf("try %d: %v stays, %v", i+1, stay, err)
		}
		if names := strings.Join(r.f.Backup(r.vm).Snapshots, "|"); !strings.Contains(names, "before the upgrade") || strings.Contains(names, "hcimig-m0a0a0a0a") {
			t.Fatalf("try %d: snapshots now %s", i+1, names)
		}
	}
}
