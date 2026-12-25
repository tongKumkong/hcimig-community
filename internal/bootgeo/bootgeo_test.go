package bootgeo

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"testing"
)

// disk is a disk of any size that keeps only the sectors written to it.
type disk struct {
	n      int64 // sectors
	s      map[int64][]byte
	writes int
}

func (d *disk) ReadAt(p []byte, off int64) (int, error) {
	for i := range p {
		at := off + int64(i)
		if at >= d.n*sector {
			return i, io.EOF
		}
		p[i] = 0
		if b := d.s[at/sector]; b != nil {
			p[i] = b[at%sector]
		}
	}
	return len(p), nil
}

func (d *disk) WriteAt(p []byte, off int64) (int, error) {
	d.writes++
	for i, c := range p {
		at := off + int64(i)
		if d.s[at/sector] == nil {
			d.s[at/sector] = make([]byte, sector)
		}
		d.s[at/sector][at%sector] = c
	}
	return len(p), nil
}

type area struct {
	active     bool
	kind       byte
	start, len int64
}

// oldDisk is a disk of n sectors as a machine whose BIOS answered g for it
// left it: the partition table, and in the active partition a volume of the
// file system named, whose boot sector starts the loader named.
func oldDisk(n int64, g Geometry, fs, loader string, parts ...area) *disk {
	d := &disk{n: n, s: map[int64][]byte{}}
	mbr := make([]byte, sector)
	mbr[510], mbr[511] = 0x55, 0xAA
	for i, p := range parts {
		e := mbr[446+16*i:]
		if p.active {
			e[0] = 0x80
		}
		a, z := g.chs(p.start), g.chs(p.start+p.len-1)
		copy(e[1:], a[:])
		e[4] = p.kind
		copy(e[5:], z[:])
		binary.LittleEndian.PutUint32(e[8:], uint32(p.start))
		binary.LittleEndian.PutUint32(e[12:], uint32(p.len))
		if p.active {
			d.volume(p, g, fs, loader)
		}
	}
	d.s[0] = mbr
	d.writes = 0
	return d
}

func (d *disk) volume(p area, g Geometry, fs, loader string) {
	b := make([]byte, 2*sector)
	copy(b, "\xEB\x52\x90")
	binary.LittleEndian.PutUint16(b[0x0B:], 512)
	binary.LittleEndian.PutUint16(b[0x18:], uint16(g.Sectors))
	binary.LittleEndian.PutUint16(b[0x1A:], uint16(g.Heads))
	binary.LittleEndian.PutUint32(b[0x1C:], uint32(p.start))
	b[510], b[511] = 0x55, 0xAA
	spare := int64(0)
	switch fs {
	case "NTFS":
		copy(b[3:], "NTFS    ")
		binary.LittleEndian.PutUint64(b[0x28:], uint64(p.len-1))
		b[sector] = byte(len(loader))
		for i, c := range loader {
			b[sector+2+2*i] = byte(c)
		}
		spare = p.start + p.len - 1
	case "FAT32":
		copy(b[3:], "MSDOS5.0")
		binary.LittleEndian.PutUint16(b[0x32:], 6)
		copy(b[0x170:], fmt.Sprintf("%-11s", loader))
		spare = p.start + 6
	case "FAT16":
		copy(b[3:], "MSDOS5.0")
		binary.LittleEndian.PutUint16(b[0x16:], 200)
		copy(b[0x170:], fmt.Sprintf("%-11s", loader))
	}
	d.WriteAt(b, p.start*sector)
	if spare > 0 {
		d.WriteAt(b[:sector], spare*sector)
	}
}

func (d *disk) copyOf() *disk {
	c := &disk{n: d.n, s: map[int64][]byte{}}
	for k, v := range d.s {
		c.s[k] = append([]byte(nil), v...)
	}
	return c
}

// boots plays the start of Windows XP or Server 2003 on a disk for which the
// BIOS answers g, and returns what goes wrong, "" when nothing does. The
// program in the MBR takes the cylinder, head and sector of the active entry
// as they stand there; the one in the boot sector works out its own with the
// two numbers beside it. Both do so below g.reach(), and read by number above.
func boots(d *disk, g Geometry) string {
	mbr, _ := read(d, 0, 1)
	for i := 0; i < 4; i++ {
		e := mbr[446+16*i : 462+16*i]
		if e[0] != 0x80 {
			continue
		}
		start := int64(binary.LittleEndian.Uint32(e[8:]))
		if start < g.reach() {
			c, h, s := int64(e[3])|int64(e[2]&0xC0)<<2, int64(e[1]), int64(e[2]&63)
			if at := (c*g.Heads+h)*g.Sectors + s - 1; at != start {
				return fmt.Sprintf("the MBR reads sector %d for the boot sector %d", at, start)
			}
		}
		b, _ := read(d, start, 1)
		spt, heads := int64(binary.LittleEndian.Uint16(b[0x18:])), int64(binary.LittleEndian.Uint16(b[0x1A:]))
		n := int64(binary.LittleEndian.Uint32(e[12:]))
		// From the sector after the boot sector over the whole volume, and the
		// last ones that are read this way.
		for _, want := range []int64{start + 1, start + 15, start + n/7, start + n/3, start + n/2, g.reach() - 1, start + n - 2} {
			if want < start || want >= start+n || want >= g.reach() {
				continue
			}
			c, h, s := want/spt/heads, want/spt%heads, want%spt+1
			if at := (c*g.Heads+h)*g.Sectors + s - 1; at != want || c > 1023 {
				return fmt.Sprintf("the boot sector reads sector %d for %d", at, want)
			}
		}
	}
	return ""
}

const (
	mb = 2048 // in sectors
	gb = 1024 * mb
)

// What QEMU 10.2.1 with its SeaBIOS answered to INT 13h, function 8, for disks
// of these sizes whose first partition ends as a disk of this geometry has it
// (run on 2026-12-24 with a boot sector that prints the answer; a SATA disk
// answered like a VirtIO disk).
func TestAnswerIsWhatSeaBIOSGave(t *testing.T) {
	for _, c := range answered {
		mbr := make([]byte, sector)
		mbr[510], mbr[511] = 0x55, 0xAA
		if c.heads > 0 {
			mbr[446+5], mbr[446+6], mbr[446+7] = byte(c.heads-1), byte(c.spt)|0xC0, 0xFF
			mbr[446+8], mbr[446+12] = 63, 1
		}
		ide, other := answer(c.n, mbr)
		if ide != c.ide || other != c.other {
			t.Errorf("%d sectors, table says %d heads and %d sectors: answer %v and %v, SeaBIOS gave %v and %v", c.n, c.heads, c.spt, ide, other, c.ide, c.other)
		}
	}
}

// n sectors, the heads and sectors per track at the end of the first partition.
var answered = []struct {
	n, heads, spt int64
	ide, other    Geometry
}{
	{1033700, 0, 0, Geometry{1024, 16, 63}, Geometry{512, 32, 63}},
	{1033700, 15, 63, Geometry{1024, 15, 63}, Geometry{546, 30, 63}},
	{1033700, 16, 63, Geometry{1024, 16, 63}, Geometry{512, 32, 63}},
	{1033700, 255, 63, Geometry{512, 32, 63}, Geometry{512, 32, 63}},
	{1228800, 0, 0, Geometry{609, 32, 63}, Geometry{609, 32, 63}},
	{1228800, 15, 63, Geometry{1024, 15, 63}, Geometry{650, 30, 63}},
	{1228800, 16, 63, Geometry{1024, 16, 63}, Geometry{609, 32, 63}},
	{1228800, 255, 63, Geometry{609, 32, 63}, Geometry{609, 32, 63}},
	{4133808, 0, 0, Geometry{1024, 64, 63}, Geometry{512, 128, 63}},
	{4133808, 15, 63, Geometry{1024, 15, 63}, Geometry{546, 120, 63}},
	{4133808, 16, 63, Geometry{1024, 16, 63}, Geometry{512, 128, 63}},
	{4133808, 255, 63, Geometry{512, 128, 63}, Geometry{512, 128, 63}},
	{4194304, 0, 0, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 15, 63, Geometry{1024, 15, 63}, Geometry{554, 120, 63}},
	{4194304, 16, 63, Geometry{1024, 16, 63}, Geometry{520, 128, 63}},
	{4194304, 32, 63, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 64, 32, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 128, 63, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 240, 63, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 255, 32, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{4194304, 255, 63, Geometry{520, 128, 63}, Geometry{520, 128, 63}},
	{8322047, 0, 0, Geometry{1024, 128, 63}, Geometry{1024, 128, 63}},
	{8322047, 15, 63, Geometry{1024, 15, 63}, Geometry{1024, 128, 63}},
	{8322047, 16, 63, Geometry{1024, 16, 63}, Geometry{1024, 128, 63}},
	{8322047, 255, 63, Geometry{1024, 128, 63}, Geometry{1024, 128, 63}},
	{8322048, 0, 0, Geometry{518, 255, 63}, Geometry{518, 255, 63}},
	{8322048, 15, 63, Geometry{1024, 15, 63}, Geometry{518, 255, 63}},
	{8322048, 16, 63, Geometry{1024, 16, 63}, Geometry{518, 255, 63}},
	{8322048, 255, 63, Geometry{518, 255, 63}, Geometry{518, 255, 63}},
	{8388608, 0, 0, Geometry{522, 255, 63}, Geometry{522, 255, 63}},
	{8388608, 15, 63, Geometry{1024, 15, 63}, Geometry{522, 255, 63}},
	{8388608, 16, 63, Geometry{1024, 16, 63}, Geometry{522, 255, 63}},
	{8388608, 255, 63, Geometry{522, 255, 63}, Geometry{522, 255, 63}},
	{10485760, 0, 0, Geometry{652, 255, 63}, Geometry{652, 255, 63}},
	{10485760, 15, 63, Geometry{1024, 15, 63}, Geometry{652, 255, 63}},
	{10485760, 16, 63, Geometry{1024, 16, 63}, Geometry{652, 255, 63}},
	{10485760, 255, 63, Geometry{652, 255, 63}, Geometry{652, 255, 63}},
	{83886080, 0, 0, Geometry{1024, 255, 63}, Geometry{1024, 255, 63}},
	{83886080, 15, 63, Geometry{1024, 255, 63}, Geometry{1024, 255, 63}},
	{83886080, 16, 63, Geometry{1024, 255, 63}, Geometry{1024, 255, 63}},
	{83886080, 255, 63, Geometry{1024, 255, 63}, Geometry{1024, 255, 63}},
}

// The numbers old machines gave their disks: Smart Array controllers (32
// sectors per track), laptops with 240 heads, VMware's small disks, and the
// usual ones.
var olds = []Geometry{{1024, 255, 32}, {1024, 240, 63}, {1024, 64, 32}, {1024, 128, 32}, {1024, 128, 63}, {1024, 16, 63}, {1024, 15, 63}, {1024, 255, 63}}

func TestOldWindowsFindsItsLoaderWhateverItsOldDiskSaid(t *testing.T) {
	broken := 0
	for _, n := range []int64{600 * mb, 1 * gb, 2 * gb, 3 * gb, 4*gb - 5*mb, 4 * gb, 5 * gb, 6 * gb, 8 * gb, 9 * gb, 40 * gb, 500 * gb, 2047 * gb} {
		for _, g := range olds {
			for _, fs := range []string{"NTFS", "FAT32", "FAT16"} {
				for _, start := range []int64{g.Sectors, 63, 2048, 80 * mb} {
					tab := []area{{true, 7, start, n - start - 40*mb}}
					if start == 80*mb { // a maker's diagnostics in front
						tab = []area{{false, 0x12, g.Sectors, 20 * mb}, {true, 7, start, n - start - 100*mb}, {false, 0x0F, n - 90*mb, 70 * mb}}
					}
					d := oldDisk(n, g, fs, "NTLDR", tab...)
					was := d.copyOf()
					if ide, other := answer(n, d.s[0]); boots(d, ide) != "" || boots(d, other) != "" {
						broken++
					}
					name := fmt.Sprintf("%d MB, %d/%d, %s at %d", n/mb, g.Heads, g.Sectors, fs, start)
					line, err := Fit(d, n)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					ide, other := answer(n, d.s[0])
					if ide != other {
						t.Fatalf("%s: an IDE disk answers %v, another %v", name, ide, other)
					}
					if why := boots(d, ide); why != "" {
						t.Fatalf("%s: %s (%s)", name, why, line)
					}
					onlyNumbersChanged(t, name, was, d)
					if strings.HasPrefix(line, "fits") != (d.writes == 0) {
						t.Fatalf("%s: %q after %d writes", name, line, d.writes)
					}
					d.writes = 0
					if line, err = Fit(d, n); err != nil || !strings.HasPrefix(line, "fits") || d.writes != 0 {
						t.Fatalf("%s: the second time: %q, %v, %d writes", name, line, err, d.writes)
					}
				}
			}
		}
	}
	if broken < 500 {
		t.Fatalf("only %d of the disks do not start as they are: this test proves nothing", broken)
	}
}

// Of the disk only the numbers may change: in the partition table the
// cylinder, head and sector of the entries in use, in the boot sector and its
// copy the two numbers.
func onlyNumbersChanged(t *testing.T, name string, was, is *disk) {
	t.Helper()
	for k, b := range is.s {
		old := was.s[k]
		if old == nil {
			t.Fatalf("%s: sector %d was written", name, k)
		}
		for i := range b {
			if b[i] == old[i] {
				continue
			}
			if e := (i - 446) % 16; k == 0 && i >= 446 && i < 510 && (e >= 1 && e <= 3 || e >= 5 && e <= 7) && old[i-e+4] != 0 {
				continue
			}
			if k != 0 && i >= 0x18 && i < 0x1C {
				continue
			}
			t.Fatalf("%s: byte %#x of sector %d changed", name, i, k)
		}
	}
}

func TestTheCopyOfTheBootSectorFollows(t *testing.T) {
	g, n := Geometry{1024, 255, 32}, int64(40*gb)
	for fs, at := range map[string]int64{"NTFS": 32 + n - 40*mb - 1, "FAT32": 32 + 6} {
		d := oldDisk(n, g, fs, "NTLDR", area{true, 7, 32, n - 40*mb})
		if _, err := Fit(d, n); err != nil || !bytes.Equal(d.s[32], d.s[at]) {
			t.Errorf("%s: the copy at %d differs: %v", fs, at, err)
		}
		// Something else in its place stays.
		d = oldDisk(n, g, fs, "NTLDR", area{true, 7, 32, n - 40*mb})
		d.s[at][100] = 1
		was := append([]byte(nil), d.s[at]...)
		if _, err := Fit(d, n); err != nil || !bytes.Equal(was, d.s[at]) {
			t.Errorf("%s: what is not a copy of the boot sector was written: %v", fs, err)
		}
	}
}

func TestTheRecordHasTheOldBytes(t *testing.T) {
	d := oldDisk(40*gb, Geometry{1024, 255, 32}, "NTFS", "NTLDR", area{true, 7, 32, 30 * gb})
	line, err := Fit(d, d.n)
	want := "set 63 sectors per track and 255 heads (boot sector 32 said 32 and 255; partition 1 was 01 01 00 to fe e0 ff)"
	if err != nil || line != want {
		t.Errorf("%q, %v\nwant %q", line, err, want)
	}
}

func TestWhatIsNoOldWindowsStaysAsItIs(t *testing.T) {
	g := Geometry{1024, 255, 32}
	tab := area{true, 7, 32, 30 * gb}
	cases := map[string]func() *disk{
		"Vista and later": func() *disk { return oldDisk(40*gb, g, "NTFS", "BOOTMGR", tab) },
		"Windows 98":      func() *disk { return oldDisk(40*gb, g, "FAT32", "IO      SYS", tab) },
		"no active partition": func() *disk {
			d := oldDisk(40*gb, g, "NTFS", "NTLDR", tab)
			d.s[0][446] = 0
			return d
		},
		"two active partitions": func() *disk {
			d := oldDisk(40*gb, g, "NTFS", "NTLDR", tab, area{false, 7, 31 * gb, gb})
			d.s[0][446+16] = 0x80
			return d
		},
		"a GPT disk": func() *disk {
			return oldDisk(40*gb, g, "NTFS", "NTLDR", area{false, 0xEE, 1, 31}, tab)
		},
		"no partition table": func() *disk {
			d := oldDisk(40*gb, g, "NTFS", "NTLDR", tab)
			d.s[0][510] = 0
			return d
		},
		"a partition outside the disk": func() *disk {
			d := oldDisk(40*gb, g, "NTFS", "NTLDR", tab)
			d.n = 32
			return d
		},
		"empty": func() *disk { return &disk{n: 40 * gb, s: map[int64][]byte{}} },
	}
	for name, mk := range cases {
		d := mk()
		if line, err := Fit(d, d.n); err != nil || line != "none" || d.writes != 0 {
			t.Errorf("%s: %q, %v, %d writes", name, line, err, d.writes)
		}
	}
	// A boot sector that says it lies somewhere else was made by something
	// this program does not know: named, not touched.
	d := oldDisk(40*gb, g, "NTFS", "NTLDR", tab)
	d.s[32][0x1C] = 63
	if line, err := Fit(d, d.n); err != nil || !strings.HasPrefix(line, "left ") || d.writes != 0 {
		t.Errorf("hidden sectors: %q, %v, %d writes", line, err, d.writes)
	}
}

// refusing is a disk that takes no write, or loses it.
type refusing struct {
	*disk
	silent bool
}

func (r refusing) WriteAt(p []byte, off int64) (int, error) {
	if r.silent {
		return len(p), nil
	}
	return 0, io.ErrShortWrite
}

func TestAWriteThatFailsIsSaid(t *testing.T) {
	for _, silent := range []bool{false, true} {
		d := oldDisk(40*gb, Geometry{1024, 255, 32}, "NTFS", "NTLDR", area{true, 7, 32, 30 * gb})
		if line, err := Fit(refusing{d, silent}, d.n); err == nil {
			t.Errorf("silent %v: %q and no error", silent, line)
		}
	}
}
