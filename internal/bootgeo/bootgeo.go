// Package bootgeo lets a copied Windows XP or Server 2003 find its loader on
// the disk of its new VM.
//
// The program in the boot sector of these systems (and of the ones before
// them) reads the first 8.4 GB of its disk by cylinder, head and sector. It
// works these out with two numbers that were written beside it when the volume
// was formatted: the sectors per track and the heads the BIOS of that machine
// gave the disk. The BIOS that reads turns them back with its own numbers.
// Most machines say 63 and 255, but a Smart Array controller says 32 and 255,
// some laptops 63 and 240, and many BIOSes fewer heads for a small disk. Where
// the new VM's BIOS says something else, other sectors are read than were
// meant, and the VM stops before Windows begins: "A disk read error occurred",
// "NTLDR is missing", "Error loading operating system", or a black screen.
// (Some BIOSes take the heads from the volume's boot sector and answer with those:
// on the lab's HCI, 2026-12-25, a Server 2003 with 63 and 240 started as it was,
// and one with 32 and 255 did not.)
//
// Fit writes the numbers of the new VM's BIOS in their place. Windows itself
// does not use them: it reads by sector number from its first driver on. From
// Vista on the boot sector does so too, and such a disk is not touched.
package bootgeo

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
)

const sector = 512

// Geometry is what a BIOS says of a disk (INT 13h, function 8).
type Geometry struct{ Cylinders, Heads, Sectors int64 }

// reach is the first sector that the old boot programs read by its number:
// below it they use cylinder, head and sector. SeaBIOS keeps the last cylinder
// for itself, so it is one cylinder less than the disk has.
func (g Geometry) reach() int64 { return (g.Cylinders - 1) * g.Heads * g.Sectors }

// chs is a sector as a partition table has it (head, sector with the upper bits
// of the cylinder, cylinder), or the last one that can be said so.
func (g Geometry) chs(lba int64) [3]byte {
	c, h, s := lba/g.Sectors/g.Heads, lba/g.Sectors%g.Heads, lba%g.Sectors+1
	if c > 1023 {
		c, h, s = 1023, g.Heads-1, g.Sectors
	}
	return [3]byte{byte(h), byte(s) | byte(c>>2)&0xC0, byte(c)}
}

// answer is what the BIOS of a QEMU virtual machine (SeaBIOS) says of a disk of
// n sectors with this partition table: on an IDE disk, and on a VirtIO or SATA
// disk. QEMU gives the disk 16 heads, or fewer when the end of its first
// partition says so (hw/block/hd-geometry.c). SeaBIOS then makes numbers of it
// with 1024 cylinders at most (src/block.c), on an IDE disk in the way QEMU
// asks for.
func answer(n int64, mbr []byte) (ide, other Geometry) {
	p := physical(n)
	said := tableEnd(n, mbr)
	switch {
	case said.Heads == 0:
		if ide = p; p.Cylinders > 1024 {
			ide = byLBA(n)
		}
	case said.Heads > 16:
		ide = translated(n, p)
	default:
		p, ide = said, said
	}
	return clip(ide), clip(translated(n, p))
}

// physical is the geometry QEMU gives a disk of n sectors.
func physical(n int64) Geometry {
	c := n / (16 * 63)
	if c > 16383 {
		c = 16383
	} else if c < 2 {
		c = 2
	}
	return Geometry{c, 16, 63}
}

// translated is what SeaBIOS makes of p: up to 8 GB by doubling the heads,
// above by the size alone.
func translated(n int64, p Geometry) Geometry {
	if p.Cylinders*p.Heads > 131072 || p.Cylinders*p.Heads*p.Sectors > n {
		return byLBA(n)
	}
	return doubled(p)
}

// tableEnd is the geometry QEMU reads from the end of the first partition that
// says one, zero when none does.
func tableEnd(n int64, mbr []byte) Geometry {
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return Geometry{}
	}
	for i := 0; i < 4; i++ {
		e := entry(mbr, i)
		h, s := int64(e[5])+1, int64(e[6]&63)
		if e.sectors() == 0 || h == 1 || s == 0 {
			continue
		}
		if c := n / (h * s); c >= 1 && c <= 16383 {
			return Geometry{c, h, s}
		}
	}
	return Geometry{}
}

// doubled halves the cylinders and doubles the heads until 1024 are enough.
func doubled(g Geometry) Geometry {
	for g.Cylinders > 1024 {
		g.Cylinders, g.Heads = g.Cylinders/2, g.Heads*2
		if g.Heads > 127 {
			break
		}
	}
	return g
}

// byLBA goes by the size alone.
func byLBA(n int64) Geometry {
	h := int64(255)
	if n <= 63*255*1024 {
		switch q := n / 63 / 1024; {
		case q > 128:
		case q > 64:
			h = 128
		case q > 32:
			h = 64
		case q > 16:
			h = 32
		default:
			h = 16
		}
	}
	return Geometry{n / 63 / h, h, 63}
}

func clip(g Geometry) Geometry {
	if g.Cylinders > 1024 {
		g.Cylinders = 1024
	}
	return g
}

// part is one entry of a partition table.
type part []byte

func entry(mbr []byte, i int) part { return part(mbr[446+16*i : 462+16*i]) }

func (e part) start() int64   { return int64(binary.LittleEndian.Uint32(e[8:])) }
func (e part) sectors() int64 { return int64(binary.LittleEndian.Uint32(e[12:])) }

// Fit looks at a disk of n sectors of 512 bytes and, when an old Windows
// starts from it and would not find its loader, writes the numbers of the new
// VM's BIOS into its boot sector and partition table. The line it returns
// begins with
//
//	none  no Windows of before Vista starts from this disk
//	fits  one does, and nothing needs a change
//	set   the numbers were written; the line has the old bytes
//	left  they do not fit, but this disk is not as such a Windows leaves it
func Fit(d interface {
	io.ReaderAt
	io.WriterAt
}, n int64) (string, error) {
	mbr, err := read(d, 0, 1)
	if err != nil {
		return "", err
	}
	active := activeOf(mbr)
	if active == nil || active.start() < 1 || active.start()+2 > n {
		return "none", nil
	}
	start := active.start()
	boot, err := read(d, start, 2)
	if err != nil {
		return "", err
	}
	if !StartsNTLDR(boot) {
		return "none", nil
	}
	boot = boot[:sector]
	if fits(n, mbr, boot, start) {
		return fmt.Sprintf("fits: boot sector %d says %d sectors per track and %d heads", start, le16(boot[0x18:]), le16(boot[0x1A:])), nil
	}
	if at := int64(binary.LittleEndian.Uint32(boot[0x1C:])); at != start {
		return fmt.Sprintf("left as it is: boot sector %d says %d sectors per track and %d heads, but also that it lies at %d", start, le16(boot[0x18:]), le16(boot[0x1A:]), at), nil
	}

	table, sec := append([]byte(nil), mbr...), append([]byte(nil), boot...)
	// What the BIOS says when the table does not make QEMU think otherwise.
	g := clip(translated(n, physical(n)))
	var was []string
	for i := 0; i < 4; i++ {
		e := entry(table, i)
		if e.sectors() == 0 {
			continue
		}
		cyl := g.Heads * g.Sectors
		a, z := g.chs(e.start()), g.chs((e.start()+e.sectors()+cyl-1)/cyl*cyl-1)
		if bytes.Equal(e[1:4], a[:]) && bytes.Equal(e[5:8], z[:]) {
			continue
		}
		was = append(was, fmt.Sprintf("partition %d was % x to % x", i+1, []byte(e[1:4]), []byte(e[5:8])))
		copy(e[1:], a[:])
		copy(e[5:], z[:])
	}
	if le16(sec[0x18:]) != g.Sectors || le16(sec[0x1A:]) != g.Heads {
		was = append([]string{fmt.Sprintf("boot sector %d said %d and %d", start, le16(sec[0x18:]), le16(sec[0x1A:]))}, was...)
		binary.LittleEndian.PutUint16(sec[0x18:], uint16(g.Sectors))
		binary.LittleEndian.PutUint16(sec[0x1A:], uint16(g.Heads))
	}
	if !fits(n, table, sec, start) {
		return fmt.Sprintf("left as it is: no numbers fit boot sector %d on a disk of %d sectors", start, n), nil
	}
	if spare := spareOf(boot, start); spare > 0 && spare < n {
		if b, err := read(d, spare, 1); err == nil && bytes.Equal(b, boot) {
			if err := write(d, spare, sec); err != nil {
				return "", err
			}
		}
	}
	if err := write(d, start, sec); err != nil {
		return "", err
	}
	if err := write(d, 0, table); err != nil {
		return "", err
	}
	return fmt.Sprintf("set %d sectors per track and %d heads (%s)", g.Sectors, g.Heads, strings.Join(was, "; ")), nil
}

// fits: whatever kind of disk the new VM gives it, the program in the MBR
// finds the boot sector, and the one in the boot sector its next sectors.
func fits(n int64, mbr, boot []byte, start int64) bool {
	ide, other := answer(n, mbr)
	for _, g := range []Geometry{ide, other} {
		if start >= g.reach() {
			continue // read by number from the first sector on
		}
		a := g.chs(start)
		if le16(boot[0x18:]) != g.Sectors || le16(boot[0x1A:]) != g.Heads || !bytes.Equal(activeOf(mbr)[1:4], a[:]) {
			return false
		}
	}
	return true
}

// activeOf is the one active partition of an MBR disk, nil when there is not
// exactly one, or when the disk is a GPT disk.
func activeOf(mbr []byte) part {
	if mbr[510] != 0x55 || mbr[511] != 0xAA {
		return nil
	}
	var found part
	for i := 0; i < 4; i++ {
		e := entry(mbr, i)
		switch {
		case e[4] == 0xEE || e[0] != 0 && e[0] != 0x80 || e[0] == 0x80 && found != nil:
			return nil
		case e[0] == 0x80:
			found = e
		}
	}
	return found
}

// StartsNTLDR: a volume's first two sectors are those of Windows NT to Server
// 2003, whose boot program looks for the file NTLDR. NTFS has the name at the
// beginning of the second one, FAT in the first.
func StartsNTLDR(b []byte) bool {
	if b[510] != 0x55 || b[511] != 0xAA || le16(b[0x0B:]) != sector {
		return false
	}
	if string(b[3:11]) == "NTFS    " {
		return bytes.HasPrefix(b[sector:], []byte("\x05\x00N\x00T\x00L\x00D\x00R\x00"))
	}
	return bytes.Contains(b[0x3E:510], []byte("NTLDR      "))
}

// spareOf is where the volume keeps a copy of its boot sector, 0 when it has
// none: NTFS behind its last sector, FAT32 where the boot sector says.
func spareOf(boot []byte, start int64) int64 {
	switch {
	case string(boot[3:11]) == "NTFS    ":
		if l := binary.LittleEndian.Uint64(boot[0x28:]); l < 1<<32 {
			return start + int64(l)
		}
	case le16(boot[0x16:]) == 0: // FAT32
		if at := le16(boot[0x32:]); at > 0 && at != 0xFFFF {
			return start + at
		}
	}
	return 0
}

func le16(b []byte) int64 { return int64(binary.LittleEndian.Uint16(b)) }

func read(d io.ReaderAt, at, count int64) ([]byte, error) {
	b := make([]byte, count*sector)
	if k, err := d.ReadAt(b, at*sector); k < len(b) {
		return nil, fmt.Errorf("sector %d cannot be read: %w", at, err)
	}
	return b, nil
}

// write writes one sector and reads it again.
func write(d interface {
	io.ReaderAt
	io.WriterAt
}, at int64, b []byte) error {
	if _, err := d.WriteAt(b, at*sector); err != nil {
		return fmt.Errorf("sector %d cannot be written: %w", at, err)
	}
	if is, err := read(d, at, 1); err != nil {
		return err
	} else if !bytes.Equal(is, b) {
		return errors.New("a sector that was written reads back as it was")
	}
	return nil
}
