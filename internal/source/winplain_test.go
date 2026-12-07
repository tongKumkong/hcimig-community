package source

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

const (
	gS = "11111111-2222-3333-4444-555555555555"
	gE = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
	gX = "0badcafe-0000-4000-8000-000000000001"
)

func ntfsBoot(volLen int64) []byte {
	b := make([]byte, 512)
	copy(b[3:], "NTFS    ")
	binary.LittleEndian.PutUint16(b[0x0b:], 512)
	binary.LittleEndian.PutUint64(b[0x28:], uint64(volLen/512-1))
	return b
}

type memDisk []byte

func (m memDisk) ReadAt(b []byte, off int64) (int, error) { return copy(b, m[off:]), nil }
func (m memDisk) readAt(b []byte, off int64) (int, error) { return copy(b, m[off:]), nil }
func (m memDisk) close()                                  {}

// The table made for a volume's plain disk is a GPT that any reader takes:
// both copies with right checksums, one basic-data partition of the
// volume's exact length whose id is the volume's, on a disk of whole GiB.
func TestPlainTableOfAVolume(t *testing.T) {
	const volLen = 8<<30 - 3<<20 // as a volume on an 8 GiB dynamic disk
	head, tail, size := winPlainTable(gS, volLen)
	if size != 8<<30 || len(head) != 34*512 || len(tail) != 33*512 {
		t.Fatalf("size %d, head %d, tail %d", size, len(head), len(tail))
	}
	if h2, t2, _ := winPlainTable(gS, volLen); !bytes.Equal(head, h2) || !bytes.Equal(tail, t2) {
		t.Fatal("the table is not the same at every copy")
	}
	if table, esp, boot, _ := inventory.ProbeDisk(bytes.NewReader(head), 512); table != "gpt" || esp || boot {
		t.Fatalf("read as %q esp=%v bootable=%v", table, esp, boot)
	}
	if inventory.ProbeDynamic(bytes.NewReader(head), 512) {
		t.Fatal("the plain disk reads as a dynamic disk")
	}
	last := uint64(size/512 - 1)
	check := func(what string, h []byte, self, other, ents uint64, entBytes []byte) {
		t.Helper()
		if string(h[:8]) != "EFI PART" || binary.LittleEndian.Uint64(h[24:]) != self || binary.LittleEndian.Uint64(h[32:]) != other || binary.LittleEndian.Uint64(h[72:]) != ents {
			t.Fatalf("%s header: self %d other %d entries %d", what, binary.LittleEndian.Uint64(h[24:]), binary.LittleEndian.Uint64(h[32:]), binary.LittleEndian.Uint64(h[72:]))
		}
		c := append([]byte(nil), h[:92]...)
		want := binary.LittleEndian.Uint32(c[16:])
		binary.LittleEndian.PutUint32(c[16:], 0)
		if crc32.ChecksumIEEE(c) != want || crc32.ChecksumIEEE(entBytes) != binary.LittleEndian.Uint32(h[88:]) {
			t.Fatalf("%s: checksums do not fit", what)
		}
		if binary.LittleEndian.Uint64(h[40:]) != 34 || binary.LittleEndian.Uint64(h[48:]) != last-33 {
			t.Fatalf("%s: usable %d..%d", what, binary.LittleEndian.Uint64(h[40:]), binary.LittleEndian.Uint64(h[48:]))
		}
	}
	check("first", head[512:1024], 1, last, 2, head[1024:])
	check("second", tail[32*512:], last, 1, last-32, tail[:32*512])
	e := head[1024:]
	if first, end := binary.LittleEndian.Uint64(e[32:]), binary.LittleEndian.Uint64(e[40:]); first != 2048 || (end-first+1)*512 != volLen {
		t.Fatalf("partition %d..%d", first, end)
	}
	// The volume's id as Windows keeps it: first three groups swapped.
	if want := []byte{0x11, 0x11, 0x11, 0x11, 0x22, 0x22, 0x33, 0x33, 0x44, 0x44, 0x55, 0x55, 0x55, 0x55, 0x55, 0x55}; !bytes.Equal(e[16:32], want) {
		t.Fatalf("partition id % x", e[16:32])
	}
	id := guidBytes("01020304-0506-0708-090a-0b0c0d0e0f10")
	if want := []byte{4, 3, 2, 1, 6, 5, 8, 7, 9, 10, 11, 12, 13, 14, 15, 16}; !bytes.Equal(id[:], want) {
		t.Fatalf("guid bytes % x", id)
	}
	if head[450] != 0xee || head[510] != 0x55 || head[511] != 0xaa {
		t.Fatal("no protective MBR")
	}

	// Read as a disk: table, a megabyte of nothing, the volume, nothing,
	// the second table; a read may cross every border.
	vol := make(memDisk, 3<<20)
	for i := range vol {
		vol[i] = byte(i%251) + 1
	}
	head, tail, size = winPlainTable(gS, int64(len(vol)))
	r := &plainRaw{head: head, tail: tail, size: size, volLen: int64(len(vol)), vol: vol}
	buf := make([]byte, 5<<20)
	for i := range buf {
		buf[i] = 0xcc
	}
	if n, err := r.readAt(buf, 0); err != nil || n != len(buf) {
		t.Fatalf("read: %d, %v", n, err)
	}
	if !bytes.Equal(buf[:len(head)], head) || !bytes.Equal(buf[1<<20:4<<20], vol) {
		t.Fatal("table or volume not where they belong")
	}
	for _, i := range []int{len(head), 1<<20 - 1, 4 << 20, 5<<20 - 1} {
		if buf[i] != 0 {
			t.Fatalf("byte %d is %#x, want 0", i, buf[i])
		}
	}
	end := make([]byte, 64<<10)
	if n, err := r.readAt(end, size-int64(len(end))); err != nil || n != len(end) || !bytes.Equal(end[len(end)-len(tail):], tail) || end[0] != 0 {
		t.Fatalf("end of the disk: %d, %v", n, err)
	}
	if _, err := r.readAt(end, size-512); err == nil {
		t.Fatal("a read past the end was served")
	}
}

func TestPlainPlanOfDynamicVolumes(t *testing.T) {
	disks := []inventory.Disk{
		{Name: "PhysicalDrive0", Size: 60 << 30, Boot: true, Bootable: true, Table: "gpt", HasESP: true},
		{Name: "PhysicalDrive1", Size: 8 << 30}, {Name: "PhysicalDrive2", Size: 8 << 30}, {Name: "PhysicalDrive3", Size: 8 << 30},
	}
	const lenS, lenE = 12 << 30, 4<<30 + 512*100
	vols := func() []winVolFact {
		return []winVolFact{
			{Name: `\\?\Volume{99999999-0000-0000-0000-000000000000}\`, Label: "C:", FS: "NTFS", Length: 59 << 30, Pieces: []VolPiece{{Disk: 0, Start: 1 << 20, Length: 59 << 30}}, System: true},
			{Name: `\\?\Volume{` + gS + `}\`, Label: "S:", FS: "NTFS", Length: lenS, Boot0: ntfsBoot(lenS),
				Pieces: []VolPiece{{Disk: 2, Start: 1 << 20, Length: 6 << 30}, {Disk: 1, Start: 1 << 20, Length: 6 << 30}}, AsIs: "volume S: (NTFS) is a spanned volume of Windows' disk management, made of 2 pieces"},
			{Name: `\\?\Volume{` + strings.ToUpper(gE) + `}\`, Label: `C:\mnt\e\`, FS: "NTFS", Length: lenE, Boot0: ntfsBoot(lenE), Pieces: []VolPiece{{Disk: 3, Start: 1 << 20, Length: lenE}}},
		}
	}
	dyn := map[int]bool{1: true, 2: true, 3: true}

	// No volume on a dynamic disk: no plan.
	if p := winPlain(disks, winPlainFacts{Dynamic: map[int]bool{}, Vols: vols()}); p != nil {
		t.Fatalf("a plan for a machine without dynamic disks: %+v", p)
	}

	p := winPlain(disks, winPlainFacts{Dynamic: dyn, Vols: vols()})
	if p == nil || len(p.Changes) != 2 || len(p.Kept) != 0 || strings.Join(p.Dropped, ",") != "PhysicalDrive1,PhysicalDrive2,PhysicalDrive3" {
		t.Fatalf("plan: %+v", p)
	}
	if len(p.Disks) != 3 || p.Disks[0].Name != "PhysicalDrive0" {
		t.Fatalf("disks: %+v", p.Disks)
	}
	byName := map[string]inventory.Disk{}
	for _, d := range p.Disks {
		byName[d.Name] = d
	}
	s := byName["vol-S"]
	if s.Plain == nil || s.Plain.Kind != "winvol" || s.Plain.ID != gS || s.Plain.Dev != `\\?\Volume{`+gS+`}` || s.Size != 13<<30 || s.Table != "gpt" ||
		strings.Join(s.Plain.Under, ",") != "PhysicalDrive1,PhysicalDrive2" {
		t.Fatalf("vol-S: %+v %+v", s, s.Plain)
	}
	// A volume without a letter is named by its id, in lower case.
	e := byName["vol-aaaaaaaa"]
	if e.Plain == nil || e.Plain.ID != gE || e.Size != 5<<30 {
		t.Fatalf("the volume without a letter: %+v", p.Disks)
	}
	var cs inventory.PlainChange
	for _, c := range p.Changes {
		if c.Disk == "vol-S" {
			cs = c
		}
	}
	if cs.Set != "volume S: (made of pieces on 2 disks by Windows' disk management)" || !strings.Contains(cs.Note, "same drive letter") || !strings.Contains(cs.Note, "PhysicalDrive1 and PhysicalDrive2") || cs.AsIs == "" {
		t.Fatalf("change: %+v", cs)
	}

	// The machine in its plain form: the note of the turned volume takes
	// the place of the as-it-is one, and its set is no longer a set.
	m := &inventory.Machine{Disks: disks, Plain: p, Notes: []string{"volume S: (NTFS, spanned) is a spanned volume of Windows' disk management, made of 2 pieces", "other"},
		Sets: []inventory.DiskSet{{Name: cs.Set, Disks: []string{"PhysicalDrive1", "PhysicalDrive2"}}}}
	pm, err := m.AsPlain(nil)
	if err != nil || len(pm.Disks) != 3 || len(pm.Sets) != 0 {
		t.Fatalf("as plain: %v %+v", err, pm)
	}
	if n := strings.Join(pm.Notes, "\n"); strings.Contains(n, "is a spanned volume") || strings.Count(n, "arrives as one plain disk") != 2 {
		t.Fatalf("notes:\n%s", n)
	}

	// One volume that cannot be turned keeps them all, each with its why.
	for _, tc := range []struct {
		name string
		edit func(v []winVolFact, f *winPlainFacts)
		own  string // in the line of the volume that cannot
	}{
		{"not NTFS", func(v []winVolFact, f *winPlainFacts) { v[2].FS = "ReFS" }, "its file system is ReFS"},
		{"no file system", func(v []winVolFact, f *winPlainFacts) { v[2].FS = "" }, "reads no file system"},
		{"4K sectors", func(v []winVolFact, f *winPlainFacts) { binary.LittleEndian.PutUint16(v[2].Boot0[0x0b:], 4096) }, "4096-byte sectors"},
		{"longer than the volume", func(v []winVolFact, f *winPlainFacts) { binary.LittleEndian.PutUint64(v[2].Boot0[0x28:], lenE/512+1) }, "does not fit the volume"},
		{"not a whole sector", func(v []winVolFact, f *winPlainFacts) { v[2].Length++ }, "not a whole number of sectors"},
		{"a disk left out", func(v []winVolFact, f *winPlainFacts) { v[2].Pieces[0].Disk = 7; f.Dynamic[7] = true }, "PhysicalDrive7, which is not among the disks"},
		{"the system on it", func(v []winVolFact, f *winPlainFacts) { v[2].System = true }, "Windows itself is on it"},
	} {
		f := winPlainFacts{Dynamic: map[int]bool{1: true, 2: true, 3: true}, Vols: vols()}
		tc.edit(f.Vols, &f)
		p := winPlain(disks, f)
		if p == nil || p.HasChanges() || len(p.Dropped) != 0 || len(p.Disks) != len(disks) || len(p.Kept) != 2 {
			t.Fatalf("%s: %+v", tc.name, p)
		}
		var own, other string
		for _, k := range p.Kept {
			if strings.HasPrefix(k.Set, "volume S:") {
				other = k.Why
			} else {
				own = k.Why
			}
		}
		if !strings.Contains(own, tc.own) || !strings.Contains(other, "either all of them are turned or none") || !strings.Contains(other, tc.own) {
			t.Fatalf("%s:\n own: %s\n other: %s", tc.name, own, other)
		}
	}
	// A machine that starts from a dynamic disk.
	f := winPlainFacts{Dynamic: map[int]bool{0: true, 1: true, 2: true, 3: true}, Vols: vols()}
	f.Vols[0].System = false
	if p := winPlain(disks, f); p.HasChanges() || len(p.Kept) != 3 || !strings.Contains(p.Kept[0].Why, "which the machine can start from") {
		t.Fatalf("a system on dynamic disks: %+v", p)
	}
	// A list of volumes that may not be complete: nothing is turned.
	f = winPlainFacts{Dynamic: dyn, Vols: vols(), Unseen: "Windows' disk management lists 6 volumes and 5 of them can be opened"}
	if p := winPlain(disks, f); p.HasChanges() || len(p.Kept) != 2 || !strings.Contains(p.Kept[0].Why, "lists 6 volumes") {
		t.Fatalf("an incomplete list: %+v", p)
	}
}

func TestPlainWrittenAndToken(t *testing.T) {
	const mib = int64(1) << 20
	volLen := 8 * mib
	// A straight piece: the second half of a spanned volume, at 100 MiB of its drive.
	span := plainPiece{VolPiece: VolPiece{Disk: 3, Start: 100 * mib, Length: 4 * mib}, run: pieceRun{Voff: 4 * mib}}
	got := plainWritten(span, []transfer.Extent{
		{Offset: 10 * mib, Length: mib},      // before the piece: another volume's
		{Offset: 99*mib + 512, Length: mib},  // runs into the piece
		{Offset: 103 * mib, Length: 2 * mib}, // runs out of it
		{Offset: 200 * mib, Length: mib},     // after it
	}, volLen)
	want := []transfer.Extent{
		{Offset: winPlainPartStart + 4*mib, Length: 512},
		{Offset: winPlainPartStart + 7*mib, Length: mib},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("a straight piece:\n got %v\nwant %v", got, want)
	}
	// A striped volume of two pieces, 64 KiB stripes: the second piece
	// carries stripes 1, 3, 5, ... of the volume.
	const unit = int64(64) << 10
	stripe := plainPiece{VolPiece: VolPiece{Disk: 4, Start: 16 * mib, Length: 4 * mib}, run: pieceRun{Voff: unit, Unit: unit, Step: 2 * unit}}
	got = plainWritten(stripe, []transfer.Extent{{Offset: 16*mib + unit - 4096, Length: 8192}}, volLen)
	want = []transfer.Extent{
		{Offset: winPlainPartStart + 2*unit - 4096, Length: 4096}, // the end of volume stripe 1
		{Offset: winPlainPartStart + 3*unit, Length: 4096},        // the start of volume stripe 3
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("a striped piece:\n got %v\nwant %v", got, want)
	}
	// Every byte of a piece lands where logical says, and nothing past the volume's end.
	whole := plainWritten(stripe, []transfer.Extent{{Offset: 0, Length: 1 << 40}}, volLen-unit)
	var sum int64
	for _, e := range whole {
		if e.Offset < winPlainPartStart || e.Offset+e.Length > winPlainPartStart+volLen-unit {
			t.Fatalf("a range outside the volume: %v", e)
		}
		sum += e.Length
	}
	if sum != 4*mib-unit {
		t.Fatalf("the whole piece gave %d bytes of the volume, want %d (its last stripe lies past the end)", sum, 4*mib-unit)
	}
	// A mirror: both pieces hold the whole volume; a write shows on each and the ranges join.
	m1 := plainPiece{VolPiece: VolPiece{Disk: 3, Start: 50 * mib, Length: volLen}}
	m2 := plainPiece{VolPiece: VolPiece{Disk: 4, Start: 70 * mib, Length: volLen}}
	both := mergeExtents(append(plainWritten(m1, []transfer.Extent{{Offset: 51 * mib, Length: mib}}, volLen),
		plainWritten(m2, []transfer.Extent{{Offset: 71 * mib, Length: mib}, {Offset: 75 * mib, Length: 4096}}, volLen)...))
	if fmt.Sprint(both) != fmt.Sprint([]transfer.Extent{{Offset: winPlainPartStart + mib, Length: mib}, {Offset: winPlainPartStart + 5*mib, Length: 4096}}) {
		t.Fatalf("a mirror: %v", both)
	}

	// The token names where each piece lies; another layout is "not known".
	pieces := []plainPiece{span, stripe}
	tok := plainToken(pieces, []string{"windows-etw v1|sess=ab|disk=3|cut=5", "windows-etw v1|sess=ab|disk=4|cut=9"})
	parts, err := plainTokenParts(tok, pieces)
	if err != nil || len(parts) != 2 || parts[0] != "windows-etw v1|sess=ab|disk=3|cut=5" || parts[1] != "windows-etw v1|sess=ab|disk=4|cut=9" {
		t.Fatalf("token parts: %v %v", parts, err)
	}
	if _, err := plainTokenParts(tok, pieces[:1]); err == nil || !strings.Contains(err.Error(), "2 piece(s) of disk at the pass before and is made of 1 now") {
		t.Fatalf("a piece fewer: %v", err)
	}
	moved := []plainPiece{span, stripe}
	moved[1].Start += mib
	if _, err := plainTokenParts(tok, moved); err == nil || !strings.Contains(err.Error(), "in another way") {
		t.Fatalf("a piece moved: %v", err)
	}
	if _, err := plainTokenParts("windows-etw v1|sess=ab|disk=3|cut=5", pieces[:1]); err == nil {
		t.Fatal("a drive's own token taken for a plain disk's")
	}
}

func TestDiskpartVolumeCount(t *testing.T) {
	out := "\r\nMicrosoft DiskPart version 10.0.20348.1\r\n\r\nDISKPART> \r\n" +
		"  Volume ###  Ltr  Label        Fs     Type        Size     Status     Info\r\n" +
		"  ----------  ---  -----------  -----  ----------  -------  ---------  --------\r\n" +
		"  Volume 0     D                       DVD-ROM         0 B  No Media           \r\n" +
		"  Volume 1     C                NTFS   Partition     59 GB  Healthy    Boot    \r\n" +
		"  Volume 2     S   span         NTFS   Spanned       12 GB  Healthy            \r\n" +
		"  Volume 3     R                NTFS   RAID-5        16 GB  Failed             \r\n" +
		"\r\nDISKPART> \r\n"
	if n := diskpartVolumes(out); n != 4 {
		t.Fatalf("counted %d", n)
	}
	// As a Windows Server 2022 printed it: the folder a volume is mounted in
	// has a line of its own under the volume, and the chosen volume a star.
	out = "DISKPART> \r\n" +
		"  Volume ###  Ltr  Label        Fs     Type        Size     Status     Info\r\n" +
		"  ----------  ---  -----------  -----  ----------  -------  ---------  --------\r\n" +
		"  Volume 0     R   WD2RAID5     NTFS   RAID-5      2048 MB  Healthy            \r\n" +
		"* Volume 3     S   WD2SPAN      NTFS   Spanned     2048 MB  Healthy            \r\n" +
		"    C:\\mnt\\span\\\r\n" +
		"    C:\\mnt\\a 12345\\\r\n" +
		"  Volume 6         System Rese  NTFS   Partition    500 MB  Healthy    System  \r\n" +
		"\r\nDISKPART> \r\n"
	if n := diskpartVolumes(out); n != 3 {
		t.Fatalf("with mount folders: counted %d, want 3", n)
	}
	if n := diskpartVolumes("There are no volumes.\r\n"); n != -1 {
		t.Fatalf("no table: %d", n)
	}
}

func TestProbeDynamic(t *testing.T) {
	mbr := make([]byte, 64<<10)
	mbr[510], mbr[511] = 0x55, 0xaa
	mbr[446+4] = 0x07
	if inventory.ProbeDynamic(bytes.NewReader(mbr), 512) {
		t.Fatal("a basic MBR disk read as dynamic")
	}
	mbr[446+4] = 0x42
	if !inventory.ProbeDynamic(bytes.NewReader(mbr), 512) {
		t.Fatal("an MBR dynamic disk not seen")
	}
	// A GPT dynamic disk: the two partition types of Windows' disk management.
	head, _, _ := winPlainTable(gX, 1<<30)
	g := append([]byte(nil), head...)
	ldm := guidBytes("af9b60a0-1431-4f62-bc68-3311714a69ad")
	copy(g[1024:], ldm[:])
	if !inventory.ProbeDynamic(bytes.NewReader(g), 512) {
		t.Fatal("a GPT dynamic disk not seen")
	}
}
