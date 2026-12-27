package source

import (
	"testing"

	"hcimig/internal/inventory"
)

// On a Windows with iSCSI disks (the lab): each says which target it is from.
func TestISCSIOfThisWindows(t *testing.T) {
	disks, err := localDisks(&Options{})
	if err != nil {
		t.Skip(err)
	}
	n := 0
	for _, d := range disks {
		if d.Bus == "iscsi" {
			n++
		}
	}
	if n == 0 {
		t.Skip("this Windows has no iSCSI disk")
	}
	favourites, starts := inventory.ISCSIFavourites(liveRegistry{})
	got := localISCSI(disks)
	t.Logf("%d disks; favourites %v, the service starts by itself: %v; %+v", n, favourites, starts, got)
	for _, i := range got {
		if i.Target == "" {
			t.Errorf("no target of %v", i.LUNs)
		}
	}
}
