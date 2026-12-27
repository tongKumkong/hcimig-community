package source

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// guidOf: a GUID as a partition table keeps it.
func guidOf(s string) (g [16]byte) {
	b, _ := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	for i, from := range []int{3, 2, 1, 0, 5, 4, 7, 6, 8, 9, 10, 11, 12, 13, 14, 15} {
		g[i] = b[from]
	}
	return g
}

const (
	diskESP      = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	diskLinux    = "0fc63daf-8483-4772-8e79-3d69d8477de4"
	diskRecovery = "de94bba4-06d1-4d40-a16a-bfd50179d6ac"
)

// What a disk holds decides whether it can be made again, and the reason is one that a
// person understands. Real file systems: receiver.TestNewDiskIsLikeTheOldOne.
func TestADiskThatCannotBeNew(t *testing.T) {
	const size, at = 64 * mib, mib
	gpt := func(typ string) []byte {
		return append(soundGPT(size, gptPart{guidOf(typ), 1, at / 512, size/512 - 34}), make([]byte, size-64<<10)...)
	}
	mbr := func(typ byte, active bool) []byte {
		b := make([]byte, size)
		b[510], b[511], b[446+4] = 0x55, 0xaa, typ
		binary.LittleEndian.PutUint32(b[446+8:], uint32(at/512))
		binary.LittleEndian.PutUint32(b[446+12:], uint32((size-at)/512))
		if active {
			b[446] = 0x80
		}
		return b
	}
	put := func(b []byte, off int64, what string) []byte { copy(b[off:], what); return b }
	for _, c := range []struct {
		name string
		disk []byte
		want string // Why, Who
	}{
		{"an EFI partition", gpt(diskESP), "start "},
		{"the partition that a BIOS starts from", gpt(gptBIOS), "start "},
		{"the active partition of an older table", mbr(7, true), "start "},
		{"Windows' recovery", gpt(diskRecovery), "system "},
		{"Storage Spaces", gpt(gptSpaces), "joined Storage Spaces"},
		{"a dynamic disk", gpt(gptLDMData), "joined a dynamic disk"},
		{"a dynamic disk with an older table", mbr(0x42, false), "joined a dynamic disk"},
		{"LVM", put(gpt(diskLinux), at+512, "LABELONE"), "joined LVM"},
		{"a member of a RAID", put(gpt(diskLinux), at+4096, "\xfc\x4e\x2b\xa9"), "joined RAID"},
		{"LUKS", put(gpt(diskLinux), at, "LUKS\xba\xbe\x00\x02"), "encrypted LUKS, partition 1"},
		{"ReFS", put(gpt(diskLinux), at+3, "ReFS\x00\x00\x00\x00"), "kind ReFS"},
		{"exFAT", put(gpt(diskLinux), at+3, "EXFAT   "), "kind exFAT"},
		{"Btrfs", put(gpt(diskLinux), at+65536+64, "_BHRfS_M"), "kind Btrfs"},
		{"FAT on the whole disk", put(put(make([]byte, size), 510, "\x55\xaa"), 82, "FAT32   "), "kind FAT"},
		{"something that nobody here knows", put(gpt(diskLinux), at, "RECORDER 7"), "kind "},
		{"a disk that was never used", make([]byte, size), "kind "},
	} {
		d, no, err := describeNew(bytes.NewReader(c.disk), size, 512)
		if err != nil || no == nil {
			t.Errorf("%s: %v %+v", c.name, err, d)
			continue
		}
		if got := no.Why + " " + no.Who; got != c.want {
			t.Errorf("%s: %q, not %q", c.name, got, c.want)
		}
	}
	// A swap area is all that is on this one, and it is made again.
	b := put(put(gpt(diskLinux), at+4086, "SWAPSPACE2"), at+1052, "pages")
	d, no, err := describeNew(bytes.NewReader(b), size, 512)
	if err != nil || no != nil || len(d.FS) != 1 || d.FS[0].Kind != "swap" || d.FS[0].Label != "pages" || d.FS[0].At != at || !strings.HasPrefix(d.FS[0].Part, "part ") {
		t.Errorf("a disk with a swap area: %v %+v %+v", err, no, d)
	}
}

type heldDisk struct {
	b []byte
	d inventory.Disk
}

func (h *heldDisk) Info() inventory.Disk { return h.d }
func (h *heldDisk) ReadAt(p []byte, off int64) (int, error) {
	return bytes.NewReader(h.b).ReadAt(p, off)
}

// Of a VM that is read from outside, the disks that are to be new and empty are taken out
// of those that are read, each with its place, and one that its own file system calls a
// part of the system is refused.
func TestDisksSetApart(t *testing.T) {
	ext := func(last string) []byte { // on the whole disk, as far as this looks at it
		b := make([]byte, 8*mib)
		le := binary.LittleEndian
		sb := b[1024:]
		le.PutUint32(sb[0:], 512)  // inodes
		le.PutUint32(sb[4:], 8192) // blocks of 1024
		le.PutUint32(sb[20:], 1)   // the first one
		le.PutUint32(sb[40:], 512) // inodes of a group
		le.PutUint16(sb[56:], 0xef53)
		le.PutUint32(sb[76:], 1)
		le.PutUint16(sb[88:], 128)
		le.PutUint32(b[2048+8:], 5) // where the first inodes lie
		le.PutUint16(b[5*1024+128:], 0o40755)
		copy(sb[136:], last)
		return b
	}
	disk := func(name string, b []byte) (inventory.Disk, transfer.SourceDisk) {
		d := inventory.Disk{Name: name, Size: int64(len(b))}
		return d, &heldDisk{b, d}
	}
	for _, c := range []struct{ last, want string }{
		{"/srv/rec", ""}, {"", ""},
		{"/var", "disk Hard disk 2 cannot be new and empty on the new VM: a part of the system lies on it (/var). Choose to copy it"},
		{"/home", "disk Hard disk 2 cannot be new and empty on the new VM: folders of accounts lie on it (/home). Choose to copy it"},
	} {
		m := &inventory.Machine{}
		var sd []transfer.SourceDisk
		for i, b := range [][]byte{make([]byte, mib), ext(c.last), make([]byte, mib)} {
			d, s := disk(fmt.Sprintf("Hard disk %d", i+1), b)
			m.Disks, sd = append(m.Disks, d), append(sd, s)
		}
		rest, err := SetEmptyApart(m, sd, []string{"hard disk 2"})
		if c.want != "" {
			if err == nil || err.Error() != c.want || !transfer.IsFinal(err) {
				t.Errorf("%s: %v", c.last, err)
			}
			continue
		}
		if err != nil || len(rest) != 2 || rest[1] != sd[2] || len(m.Disks) != 2 || m.Disks[1].Name != "Hard disk 3" || m.Disks[1].Index != 1 {
			t.Fatalf("%q: %v, read: %d, %+v", c.last, err, len(rest), m.Disks)
		}
		if e := m.EmptyDisks; len(e) != 1 || e[0].Index != 1 || e[0].New == nil || e[0].New.FS[0].Kind != "ext2" || e[0].New.FS[0].Mode != 0o755 {
			t.Fatalf("%q: apart: %+v", c.last, e)
		}
	}
	m := &inventory.Machine{Disks: []inventory.Disk{{Name: "a"}, {Name: "b"}}}
	if _, err := SetEmptyApart(m, []transfer.SourceDisk{nil, nil}, []string{"c"}); err == nil {
		t.Error("a disk that is gone is not missed")
	}
	_, s := disk("a", ext(""))
	if _, err := SetEmptyApart(&inventory.Machine{Disks: []inventory.Disk{{Name: "a"}}}, []transfer.SourceDisk{s}, []string{"a"}); err == nil || !strings.Contains(err.Error(), "the machine starts from it") {
		t.Errorf("the first disk: %v", err)
	}
}
