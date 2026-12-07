//go:build linux

package source

import (
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A local disk without write tracking (not asked for, not possible here, or
// given up) names no cut and answers every question with "not known", so
// the copy engine compares the whole disk as before.
func TestLocalDiskWithoutTracking(t *testing.T) {
	d := &localDisk{FileDisk: &transfer.FileDisk{DiskInfo: inventory.Disk{Name: "sda"}}}
	var ct transfer.ChangeTracker = d
	if tok := ct.ChangeToken(); tok != "" {
		t.Fatalf("token without tracking: %q", tok)
	}
	if ext, err := ct.ChangedSince("linux-trace v1|boot=x|sess=y|dev=8:0|cut=1"); err == nil {
		t.Fatalf("an answer without tracking: %v", ext)
	}
}
