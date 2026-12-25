package main

import (
	"errors"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

type lookedAtDisk struct{ reads int }

func (d *lookedAtDisk) Info() inventory.Disk { return inventory.Disk{Name: "disk", Size: 1 << 20} }
func (d *lookedAtDisk) ReadAt(p []byte, off int64) (int, error) {
	d.reads++
	return len(p), nil
}

// The map of free space on a disk is right only when nobody works with it: a source
// was started from the boot image, or is off before its disks are opened and after
// that, or they are read whole.
func TestFreeSpaceIsLookedUpOnlyWhereTheSourceIsOff(t *testing.T) {
	for _, k := range []struct {
		what        string
		wasOff, now bool
		err         error
		want        bool
	}{
		{"off", true, true, nil, true},
		{"it runs", false, false, nil, false},
		{"started meanwhile", true, false, nil, false},
		{"shut down meanwhile", false, true, nil, false},
		{"its platform does not answer", true, true, errors.New("no answer"), false},
	} {
		d := &lookedAtDisk{}
		src := &passSource{isOff: func() (bool, error) { return k.now, k.err }}
		closedFree(src, &inventory.Machine{}, k.wasOff, []transfer.SourceDisk{d}, 0, func(string, ...interface{}) {})
		if (d.reads > 0) != k.want {
			t.Errorf("%s: %d reads", k.what, d.reads)
		}
	}
	here, d := &passSource{}, &lookedAtDisk{}
	if closedFree(here, &inventory.Machine{}, sourceOff(here), []transfer.SourceDisk{d}, 0, nil); d.reads > 0 {
		t.Error("a source that cannot tell was taken for one that is off")
	}
	if closedFree(here, &inventory.Machine{BootImage: true}, sourceOff(here), []transfer.SourceDisk{d}, 0, func(string, ...interface{}) {}); d.reads == 0 {
		t.Error("a machine that was started from the boot image is read whole")
	}
}
