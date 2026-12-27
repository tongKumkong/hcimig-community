package inventory

import "testing"

// A PC's boot menu shows a stick twice, and the boot image runs either way. The new VM
// has to be of the kind that its disks can be started with.
func TestFirmwareOfAMachineStartedFromAStick(t *testing.T) {
	var (
		winMBR  = Disk{Name: "sda", Table: "mbr", Bootable: true}
		grubMBR = Disk{Name: "sda", Table: "mbr"} // GRUB needs no active partition
		dataMBR = Disk{Name: "sdb", Table: "mbr"}
		efi     = Disk{Name: "sda", Table: "gpt", HasESP: true, Bootable: true}
		efiMBR  = Disk{Name: "sda", Table: "mbr", HasESP: true, Bootable: true}
		both    = Disk{Name: "sda", Table: "gpt", HasESP: true, BIOSBoot: true, Bootable: true}
		grubGPT = Disk{Name: "sda", Table: "gpt", BIOSBoot: true, Bootable: true}
		data    = Disk{Name: "sdb", Table: "gpt"}
		empty   = Disk{Name: "sdc", Table: "none"}
	)
	for _, c := range []struct {
		name       string
		disks      []Disk
		uefi, bios string // what a stick started so gives
	}{
		{"Windows on an MBR disk", []Disk{winMBR, data}, "bios", "bios"},
		{"GRUB on an MBR disk", []Disk{grubMBR, data}, "bios", "bios"},
		{"GRUB on a GPT disk, for BIOS", []Disk{grubGPT}, "bios", "bios"},
		{"an EFI partition", []Disk{efi, data, empty}, "uefi", "uefi"},
		{"an EFI partition, and data on an MBR disk", []Disk{efi, dataMBR}, "uefi", "uefi"},
		{"it starts either way", []Disk{both}, "uefi", "bios"},
		{"an EFI partition on an MBR disk", []Disk{efiMBR}, "uefi", "bios"},
		{"two systems, one of each kind", []Disk{winMBR, efi}, "uefi", "bios"},
		{"nothing that starts", []Disk{data, empty}, "uefi", "bios"},
		{"no disk", nil, "uefi", "bios"},
	} {
		if u, b := StartsAs("uefi", c.disks), StartsAs("bios", c.disks); u != c.uefi || b != c.bios {
			t.Errorf("%s: started as UEFI %q, want %q; as BIOS %q, want %q", c.name, u, c.uefi, b, c.bios)
		}
	}
}

// One disk with a loader for each: that is what "either way" means where the machine
// itself says how it starts. A second disk that was once started from does not count.
func TestDisksThatStartEitherWay(t *testing.T) {
	win := Disk{Name: "sda", Table: "gpt", HasESP: true, Bootable: true}
	old := Disk{Name: "sdb", Table: "mbr", Bootable: true}
	for _, c := range []struct {
		name          string
		disks         []Disk
		either, known bool
	}{
		{"both loaders on one disk", []Disk{{Table: "gpt", HasESP: true, BIOSBoot: true}}, true, false},
		{"an active partition beside the EFI partition", []Disk{{Table: "mbr", HasESP: true, Bootable: true}}, true, false},
		{"an old system disk beside it", []Disk{win, old}, false, false},
		{"an EFI partition", []Disk{win}, false, true},
		{"an MBR disk", []Disk{old}, false, true},
		{"nothing that starts", []Disk{{Table: "gpt"}}, false, false},
		{"no disk", nil, false, false},
	} {
		if e, k := StartsEither(c.disks), StartsKnown(c.disks); e != c.either || k != c.known {
			t.Errorf("%s: either %v, known %v; want %v, %v", c.name, e, k, c.either, c.known)
		}
	}
}
