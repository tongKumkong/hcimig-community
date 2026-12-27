package inventory

import (
	"encoding/binary"
	"fmt"
	"io"
	"strings"

	"hcimig/internal/bootgeo"
)

// UnnamedGuest is what a VM read through Hyper-V has for a system while its
// guest does not name it.
func UnnamedGuest(generation int) string { return fmt.Sprintf("Hyper-V generation %d VM", generation) }

// NotNamed begins the note of a machine that has UnnamedGuest: true until its
// guest or its copied disks name the system.
const NotNamed = "which system runs in this VM is not known yet"

// SystemNamed: os is a system's name, not nothing and not UnnamedGuest.
func SystemNamed(os string) bool {
	return os != "" && !strings.HasPrefix(os, "Hyper-V generation ")
}

// ProbeSystem says which kind of system a disk holds, by the file systems
// at the start of its partitions (the first 16) or of the whole disk:
// "windows" for NTFS, ReFS, BitLocker or a FAT32 from which Windows XP starts,
// "linux" for ext2/3/4, XFS, Btrfs, an LVM physical volume, Linux swap or an
// md RAID member; "" when it finds neither, or both. It reads a few sectors
// only. For a reader through a platform that does not say what runs in the
// guest (Hyper-V), so that what it says of the guest fits the guest.
func ProbeSystem(r io.ReaderAt, sectorSize int) string {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	win, lin := false, false
	look := func(off int64) {
		switch fsAt(r, off) {
		case "windows":
			win = true
		case "linux":
			lin = true
		}
	}
	look(0) // a file system or a volume on the whole disk
	starts := partStarts(r, sectorSize)
	for i, off := range starts {
		if i >= 16 {
			break
		}
		look(off)
	}
	switch {
	case win && !lin:
		return "windows"
	case lin && !win:
		return "linux"
	}
	return ""
}

// HoldsWindows: a partition of the disk, or the whole disk, is a volume that
// only Windows makes: NTFS, ReFS, or one under BitLocker. The cutover looks for
// the same three (finalize.sh, sectors_512).
func HoldsWindows(r io.ReaderAt, sectorSize int) bool {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	b := make([]byte, 4096)
	for _, off := range append(partStarts(r, sectorSize), 0) {
		if n, _ := r.ReadAt(b, off); n == len(b) && windowsVolume(b) {
			return true
		}
	}
	return false
}

// windowsVolume: b, the first bytes of a volume, are Windows' own.
func windowsVolume(b []byte) bool {
	n := string(b[3:11])
	return n == "NTFS    " || n == "-FVE-FS-" || strings.HasPrefix(n, "ReFS\x00")
}

// fsAt: the kind of system of the file system or volume that starts at off.
func fsAt(r io.ReaderAt, off int64) string {
	b := make([]byte, 4096)
	if n, _ := r.ReadAt(b, off); n < 1024 {
		return ""
	}
	switch {
	case windowsVolume(b), bootgeo.StartsNTLDR(b[:1024]):
		return "windows"
	case string(b[:4]) == "XFSB",
		string(b[512:520]) == "LABELONE" && string(b[536:544]) == "LVM2 001",
		string(b[4086:4096]) == "SWAPSPACE2":
		return "linux"
	}
	// ext2/3/4: the superblock at 1024, its magic 0xEF53 at 56.
	sb := make([]byte, 64)
	if n, _ := r.ReadAt(sb, off+1024); n == 64 && binary.LittleEndian.Uint16(sb[56:]) == 0xEF53 {
		return "linux"
	}
	// Btrfs: "_BHRfS_M" at 64 KiB + 64; md RAID 1.1/1.2: a9 2b 4e fc at 0 or 4 KiB.
	if n, _ := r.ReadAt(sb[:8], off+65536+64); n == 8 && string(sb[:8]) == "_BHRfS_M" {
		return "linux"
	}
	for _, at := range []int64{0, 4096} {
		if n, _ := r.ReadAt(sb[:4], off+at); n == 4 && binary.LittleEndian.Uint32(sb[:4]) == 0xa92b4efc {
			return "linux"
		}
	}
	return ""
}

// An LVMPart is a part of a disk that was given to an LVM volume group: the
// group's id, and the part's own.
type LVMPart struct{ Group, ID string }

// LVMParts: what a disk, whole or by its partitions, gives to volume groups, as
// its own labels say. That is known without the group being in use.
func LVMParts(r io.ReaderAt, sectorSize int) (parts []LVMPart) {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	for _, off := range append(partStarts(r, sectorSize), 0) {
		b := make([]byte, 4096)
		if n, _ := r.ReadAt(b, off); n < len(b) {
			continue
		}
		at := 0
		for at < 2048 && (string(b[at:at+8]) != "LABELONE" || string(b[at+24:at+32]) != "LVM2 001") {
			at += 512
		}
		if at == 2048 {
			continue
		}
		num := func(b []byte) int64 { return int64(binary.LittleEndian.Uint64(b)) }
		// The label's header: the id, a size, then where the data and where the
		// descriptions of the group are: two lists of places, each ends with zeros.
		h := at + int(binary.LittleEndian.Uint32(b[at+20:]))
		if h < 0 || h > 2560 {
			continue
		}
		p := LVMPart{ID: string(b[h : h+32])}
		l := h + 40
		for l < 4000 && num(b[l:]) != 0 {
			l += 16
		}
		if l += 16; l > 4000 {
			continue
		}
		// A description is text, and begins with the group's name and its id.
		area, text := off+num(b[l:]), make([]byte, 4096)
		if n, _ := r.ReadAt(text[:512], area); n < 512 || string(text[4:20]) != " LVM2 x[5A%r0N*>" {
			continue
		}
		n, _ := r.ReadAt(text, area+num(text[40:]))
		if _, id, ok := strings.Cut(string(text[:n]), "id = \""); ok {
			p.Group, _, _ = strings.Cut(id, "\"")
			parts = append(parts, p)
		}
	}
	return parts
}

// partStarts: the byte offsets of the partitions of a GPT or MBR disk, in
// table order, without the empty entries; nil when it has no table.
func partStarts(r io.ReaderAt, sectorSize int) []int64 {
	var starts []int64
	for _, ss := range []int{sectorSize, 512, 4096} {
		buf := make([]byte, 64*1024)
		n, _ := r.ReadAt(buf, 0)
		if n < 2*ss+92 || string(buf[ss:ss+8]) != "EFI PART" {
			continue
		}
		hdr := buf[ss:]
		entLBA := binary.LittleEndian.Uint64(hdr[72:])
		num := int(binary.LittleEndian.Uint32(hdr[80:]))
		esz := int(binary.LittleEndian.Uint32(hdr[84:]))
		if esz < 128 || esz > 4096 || num <= 0 || num > 1024 {
			return nil
		}
		if num > 128 {
			num = 128
		}
		ents := make([]byte, num*esz)
		if _, err := r.ReadAt(ents, int64(entLBA)*int64(ss)); err != nil && err != io.EOF {
			return nil
		}
		var zero [16]byte
		for i := 0; i < num; i++ {
			e := ents[i*esz:]
			if string(e[:16]) == string(zero[:]) {
				continue
			}
			starts = append(starts, int64(binary.LittleEndian.Uint64(e[32:]))*int64(ss))
		}
		return starts
	}
	buf := make([]byte, 4096) // a whole sector of any disk: some are read no other way
	if n, _ := r.ReadAt(buf, 0); n >= 512 && buf[510] == 0x55 && buf[511] == 0xaa {
		for i := 0; i < 4; i++ {
			e := buf[446+i*16:]
			if e[4] == 0 || e[4] == 0xee {
				continue
			}
			starts = append(starts, int64(binary.LittleEndian.Uint32(e[8:]))*int64(sectorSize))
		}
	}
	return starts
}
