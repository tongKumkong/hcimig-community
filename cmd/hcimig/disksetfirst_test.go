package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// V5b, the lab 2026-12-11: a Hyper-V copy that was going to be refused
// for its disks took its guest checkpoint first (17 s, the guest's writes
// held, backup marks in Active Directory and SQL Server) although the
// changed inventory had been read already. A reader through the platform
// now checks the disk set against the VM's description before it opens
// anything.
func TestDiskSetCheckedBeforeTheSnapshot(t *testing.T) {
	var said bytes.Buffer
	tl := trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	inv := []inventory.Disk{{Name: "Hard disk SCSI 0:0", Size: 40 << 30}, {Name: "Hard disk SCSI 0:1", Size: 8 << 30}, {Name: "Hard disk SCSI 0:2", Size: 1 << 30}}
	opened := 0
	errOpened := errors.New("opened")
	src := &passSource{
		checkFirst: true,
		inventory:  func() (*inventory.Machine, error) { return &inventory.Machine{Disks: inv}, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			opened++
			return nil, nil, nil, errOpened
		},
	}
	o := transfer.SendOptions{Expect: []transfer.DiskRef{{Name: "Hard disk SCSI 0:0", Size: 40 << 30}, {Name: "Hard disk SCSI 0:1", Size: 8 << 30}}, ExpectNames: true}
	_, err := runPassCtl(tl.With("job-14", 8), src, "127.0.0.1:1", "job-14", "tok", true, nil, o, 0, nil, nil)
	if opened != 0 || err == nil || !transfer.IsFinal(err) || !strings.Contains(err.Error(), transfer.DiskSetChanged) || !strings.Contains(err.Error(), "new: Hard disk SCSI 0:2") {
		t.Fatalf("opened %d, err %v", opened, err)
	}
	if !strings.Contains(said.String(), "no snapshot or checkpoint was taken") {
		t.Fatalf("record:\n%s", said.String())
	}
	// The disks fit: the source is opened, and the check after it decides.
	inv = inv[:2]
	if _, err := runPassCtl(tl.With("job-14", 9), src, "127.0.0.1:1", "job-14", "tok", true, nil, o, 0, nil, nil); opened != 1 || !errors.Is(err, errOpened) {
		t.Fatalf("opened %d err %v", opened, err)
	}
	// Disks not chosen are left out as the reader leaves them out.
	inv = append(inv, inventory.Disk{Name: "Hard disk SCSI 0:2", Size: 1 << 30})
	if _, err := runPassCtl(tl.With("job-14", 10), src, "127.0.0.1:1", "job-14", "tok", true, []string{"Hard disk SCSI 0:0", "Hard disk SCSI 0:1"}, o, 0, nil, nil); opened != 2 || !errors.Is(err, errOpened) {
		t.Fatalf("chosen disks: opened %d err %v", opened, err)
	}
	// Where only the number is held to, the same number goes on to the
	// check after the snapshot (the place of each is the sender's to judge).
	o2 := transfer.SendOptions{Expect: []transfer.DiskRef{{Name: "sda", Size: 40 << 30, ID: "x"}, {Name: "sdb", Size: 8 << 30, ID: "y"}}}
	inv = []inventory.Disk{{Name: "sda", Size: 40 << 30, Ident: "y"}, {Name: "sdb", Size: 8 << 30, Ident: "x"}}
	if _, err := runPassCtl(tl.With("job-14", 11), src, "127.0.0.1:1", "job-14", "tok", true, nil, o2, 0, nil, nil); opened != 3 || !errors.Is(err, errOpened) {
		t.Fatalf("positions: opened %d err %v", opened, err)
	}
	// A reader that is not through a platform (an agent): no such check.
	src.checkFirst = false
	inv = inv[:1]
	if _, err := runPassCtl(tl.With("job-14", 12), src, "127.0.0.1:1", "job-14", "tok", true, nil, o2, 0, nil, nil); opened != 4 {
		t.Fatalf("an agent: opened %d err %v", opened, err)
	}
}
