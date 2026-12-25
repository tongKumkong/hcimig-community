package inventory

import (
	"strings"
	"testing"
)

// A migration that copies some disks of a set and not the others is warned
// about; one that copies all of them, or none, is not.
func TestLeftOut(t *testing.T) {
	sets := []DiskSet{
		{Name: "md RAID set md5 (raid5)", Disks: []string{"vdb", "vdc", "vdd"}},
		{Name: "md RAID set md1 (raid1)", Disks: []string{"vdb", "vdc"}},
		{Name: "volume M: (made of pieces on 2 disks by Windows' disk management)", Disks: []string{"PhysicalDrive1", "PhysicalDrive2"}},
	}
	have := map[string]bool{"vda": true, "vdb": true, "vdc": true}
	got := LeftOut(sets, have)
	if len(got) != 1 || !strings.HasPrefix(got[0], "md RAID set md5 (raid5) has parts on disks that are not in this migration: vdd (copied: vdb, vdc)") ||
		!strings.Contains(got[0], "Add the missing disks") {
		t.Fatalf("%q", got)
	}
	if got := LeftOut(sets, map[string]bool{"vda": true, "vdb": true, "vdc": true, "vdd": true, "PhysicalDrive1": true, "PhysicalDrive2": true}); len(got) != 0 {
		t.Fatalf("every disk copied: %q", got)
	}
	if got := LeftOut(sets, map[string]bool{"vda": true}); len(got) != 0 {
		t.Fatalf("none of a set's disks copied is the operator's choice: %q", got)
	}
	if got := LeftOut(sets, map[string]bool{"vdb": true, "PhysicalDrive2": true}); len(got) != 3 || !strings.Contains(got[0], "not in this migration: vdc, vdd (copied") ||
		!strings.Contains(got[2], "volume M:") || !strings.Contains(got[2], "not in this migration: PhysicalDrive1 (copied") {
		t.Fatalf("%q", got)
	}
	if got := LeftOut(nil, have); got != nil {
		t.Fatalf("no sets: %q", got)
	}
}
