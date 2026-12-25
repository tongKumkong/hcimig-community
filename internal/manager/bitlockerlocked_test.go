package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// The agent inside Windows gets a BitLocker volume decrypted, except one
// that is locked there: the pre-check, the record at the cutover's end and
// the report told of both that the copy on HCI is not encrypted.
func TestLockedBitLockerVolumeIsNotSaidToBeDecrypted(t *testing.T) {
	mach := &inventory.Machine{Platform: "windows", Disks: []inventory.Disk{
		{Name: "PhysicalDrive0", Size: 1 << 30, Boot: true, Bootable: true, Encrypted: "BitLocker, partition 3"},
		{Name: "PhysicalDrive1", Size: 1 << 30, Encrypted: "BitLocker locked, partition 2"},
	}}
	open, locked := encryptedLines(mach, mach.Disks[0]), encryptedLines(mach, mach.Disks[1])
	if len(open) != 1 || !strings.Contains(open[0], "it is not encrypted on the new VM") {
		t.Fatalf("the open volume: %v", open)
	}
	if len(locked) != 1 || !strings.Contains(locked[0], "still encrypted") || strings.Contains(locked[0], "not encrypted on the new VM") {
		t.Fatalf("the locked volume: %v", locked)
	}
	if got := bitlockerAgent(mach, nil); len(got) != 1 || !strings.HasPrefix(got[0], "PhysicalDrive0") {
		t.Fatalf("said to be decrypted on the new VM: %v", got)
	}
	// Read from outside, nothing is decrypted, whatever Windows had open.
	mach.BootImage = true
	if l := encryptedLines(mach, mach.Disks[0]); len(l) != 1 || !strings.Contains(l[0], "still encrypted") {
		t.Fatalf("read by the boot image: %v", l)
	}
}
