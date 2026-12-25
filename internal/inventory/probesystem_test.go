package inventory

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

func TestProbeSystem(t *testing.T) {
	disk := func(parts ...func(b []byte, at int)) []byte {
		b := make([]byte, 4<<20)
		for i, p := range parts {
			at := (i + 1) << 20
			e := b[446+i*16:]
			e[4] = 0x83
			binary.LittleEndian.PutUint32(e[8:], uint32(at/512))
			p(b, at)
		}
		b[510], b[511] = 0x55, 0xaa
		return b
	}
	ntfs := func(b []byte, at int) { copy(b[at+3:], "NTFS    ") }
	// Windows XP on FAT32, and a FAT32 of data.
	fat := func(name string) func(b []byte, at int) {
		return func(b []byte, at int) {
			copy(b[at:], "\xeb\x58\x90MSDOS5.0\x00\x02")
			copy(b[at+0x52:], "FAT32   ")
			copy(b[at+0x170:], name)
			b[at+510], b[at+511] = 0x55, 0xaa
		}
	}
	ext := func(b []byte, at int) { binary.LittleEndian.PutUint16(b[at+1024+56:], 0xEF53) }
	xfs := func(b []byte, at int) { copy(b[at:], "XFSB") }
	refs := func(b []byte, at int) { copy(b[at+3:], "ReFS\x00\x00\x00\x00FSRS") }
	lvm := func() []byte {
		b := make([]byte, 1<<20)
		copy(b[512:], "LABELONE")
		copy(b[536:], "LVM2 001")
		return b
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"windows":               {disk(ntfs, ntfs), "windows"},
		"windows on ReFS":       {disk(refs), "windows"},
		"windows on FAT32":      {disk(fat("NTLDR      ")), "windows"},
		"a FAT32 of data":       {disk(fat("")), ""},
		"linux ext4":            {disk(ext), "linux"},
		"linux xfs":             {disk(xfs, ext), "linux"},
		"both: not said":        {disk(ntfs, ext), ""},
		"empty":                 {make([]byte, 1<<20), ""},
		"LVM on the whole disk": {lvm(), "linux"},
	} {
		if got := ProbeSystem(bytes.NewReader(c.b), 512); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// wholeSectors is a disk with sectors of 4096 bytes read without a cache: no
// read of less than a sector.
type wholeSectors struct{ *bytes.Reader }

func (w wholeSectors) ReadAt(p []byte, off int64) (int, error) {
	if len(p)%4096 != 0 || off%4096 != 0 {
		return 0, errors.New("not whole sectors")
	}
	return w.Reader.ReadAt(p, off)
}

func TestHoldsWindows(t *testing.T) {
	const ntfs, refs, bitlocker, fat = "NTFS    ", "ReFS\x00\x00\x00\x00", "-FVE-FS-", "MSDOS5.0"
	// Partitions from 1 MiB on, one per MiB, in a table made for 4096 bytes.
	gpt := func(fs ...string) []byte {
		b := make([]byte, 5<<20)
		copy(b[4096:], "EFI PART")
		binary.LittleEndian.PutUint64(b[4096+72:], 2)
		binary.LittleEndian.PutUint32(b[4096+80:], 128)
		binary.LittleEndian.PutUint32(b[4096+84:], 128)
		for i, f := range fs {
			e := b[2*4096+i*128:]
			e[0] = 1
			binary.LittleEndian.PutUint64(e[32:], uint64(i+1)*256)
			copy(b[(i+1)<<20+3:], f)
		}
		return b
	}
	mbr := func(fs string) []byte {
		b := make([]byte, 5<<20)
		b[446+4] = 7
		binary.LittleEndian.PutUint32(b[446+8:], 256)
		b[510], b[511] = 0x55, 0xaa
		copy(b[1<<20+3:], fs)
		return b
	}
	whole := make([]byte, 5<<20)
	copy(whole[3:], ntfs)
	for name, c := range map[string]struct {
		b    []byte
		want bool
	}{
		"GPT, NTFS":           {gpt(ntfs), true},
		"GPT, ReFS":           {gpt(refs), true},
		"GPT, BitLocker":      {gpt(bitlocker), true},
		"GPT, NTFS is second": {gpt("", ntfs), true},
		"MBR, NTFS":           {mbr(ntfs), true},
		"no table, NTFS":      {whole, true},
		"GPT, FAT and Linux":  {gpt(fat, ""), false},
		"MBR, Linux":          {mbr(""), false},
		"empty":               {make([]byte, 5<<20), false},
	} {
		if got := HoldsWindows(wholeSectors{bytes.NewReader(c.b)}, 4096); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	for os, want := range map[string]bool{"": false, UnnamedGuest(1): false, UnnamedGuest(2): false, "Windows Server 2022 Standard": true, "AlmaLinux 9.4": true, "FreeBSD": true} {
		if SystemNamed(os) != want {
			t.Errorf("%q named: %v", os, !want)
		}
	}
}
