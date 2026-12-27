package inventory

import "testing"

// What a disk says of itself tells one machine from another with a copy of its content.
// The place it sits at does not, nor the numbers by which QEMU counts the disks of each
// of its VMs, nor what makers leave in place of a number.
func TestDiskOwnID(t *testing.T) {
	for _, c := range []struct{ place, serial, want string }{
		{"naa.5000c500a1b2c3d4", "", "naa.5000c500a1b2c3d4"},
		{"eui.0025385b71b01234", "", "eui.0025385b71b01234"},
		{"t10.ATA     WDC WD10EZEX-08WN4A0                     WD-WCC6Y1234567", "", "t10.ata wdc wd10ezex-08wn4a0 wd-wcc6y1234567"},
		{"serial 3f2a91c07b", "", "serial 3f2a91c07b"},
		{"", "  S3Z9NB0K123456V ", "s3z9nb0k123456v"},
		{"/sys/devices/pci0000:00/0000:00:1f.2/ata1:0:0:0", "", ""}, // where it sits
		{"sda", "", ""},
		{"{6f1e8b2a-1b2c-4d3e-9f40-112233445566}", "", ""}, // the id in its partition table: copied with it
		{"0x1b2c3d4e", "", ""},
		{"t10.ATA     QEMU HARDDISK                           QM00001", "", ""},
		{"", "QM00005", ""},
		{"serial drive-scsi0", "", ""},
		{"", "drive-virtio1", ""},
		{"", "0000000000000000", ""},
		{"", "2020202020202020", ""},
		{"", "0123456789ABCDEF", ""},
		{"", "1234567890", ""},
		{"", "none", ""},
		{"naa.5000c500a1b2c3d4", "WFL1ABCD", "naa.5000c500a1b2c3d4"}, // an earlier version reported the first alone
		{"gpt 6f1e8b2a1b2c4d3e9f40112233445566", "WFL1ABCD", "wfl1abcd"},
		{"", "", ""},
	} {
		if got := (Disk{Place: c.place, Serial: c.serial}).OwnID(); got != c.want {
			t.Errorf("place %q serial %q: %q, want %q", c.place, c.serial, got, c.want)
		}
	}
}

// A new disk can be given a serial number that a VirtIO disk can show whole.
func TestTheSerialNumberADiskCanBeGiven(t *testing.T) {
	for serial, want := range map[string]string{
		"     WD-WCC4E0123456":             "WD-WCC4E0123456",
		"S3Z9NB0K123456V":                  "S3Z9NB0K123456V",
		"QM00001":                          "QM00001",
		"8268304405126-1":                  "8268304405126-1",
		"12345678901234567890":             "12345678901234567890",
		"123456789012345678901":            "", // the 21st is cut off
		"6000c29a1b2c3d4e5f60718293a4b5c6": "", // VMware
		"0025_3858_9100_5C21.":             "0025_3858_9100_5C21.",
		"a,b":                              "", "a=b": "", "a b": "", "é": "", "": "",
	} {
		if got := (Disk{Serial: serial}).GiveSerial(); got != want {
			t.Errorf("%q: %q, want %q", serial, got, want)
		}
	}
}

func TestBoardUUID(t *testing.T) {
	for id, want := range map[string]string{
		"dmi=4C4C4544-0042-3510-8050-B4C04F4D4A32;mid=0123456789abcdef0123456789abcdef": "4c4c4544-0042-3510-8050-b4c04f4d4a32",
		"dmi=4c4c4544-0042-3510-8050-b4c04f4d4a32":                                      "4c4c4544-0042-3510-8050-b4c04f4d4a32",
		"guid=6f1e8b2a-1b2c-4d3e-9f40-112233445566":                                     "", // what Windows gave itself: in every copy
		"": "",
	} {
		if got := BoardUUID(id); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
	for _, u := range []string{"6ab5b300-538d-1014-9fb5-b0684d007b53", "00b3b56a-8d53-1410-9fb5-b0684d007b53", "03000200-0400-0500-0006-000700080009"} {
		if UsableUUID(u) {
			t.Errorf("%s is on many boards", u)
		}
	}
}
