package source

import (
	"bytes"
	"encoding/binary"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

var typeBasic = [16]byte{0xa2, 0xa0, 0xd0, 0xeb, 0xe5, 0xb9, 0x33, 0x44, 0x87, 0xc0, 0x68, 0xb6, 0xb7, 0x26, 0x99, 0xc7}

type gptPart struct {
	typ         [16]byte
	id          byte
	first, last int64 // LBAs
}

func gptDisk(size int64, parts ...gptPart) []byte {
	img := make([]byte, 64*1024)
	h := img[512:]
	copy(h, "EFI PART")
	binary.LittleEndian.PutUint64(h[72:], 2)
	binary.LittleEndian.PutUint32(h[80:], 128)
	binary.LittleEndian.PutUint32(h[84:], 128)
	for i, p := range parts {
		e := img[1024+128*i:]
		copy(e, p.typ[:])
		e[16] = p.id
		e[17] = 0x42
		binary.LittleEndian.PutUint64(e[32:], uint64(p.first))
		binary.LittleEndian.PutUint64(e[40:], uint64(p.last))
	}
	return img
}

const mib = int64(1) << 20

// The lab, release 141 (2026-12-11), disk 1 of hv-win-g2: D: from 16 MiB
// on, 8152678400 bytes; then shrunk by 400 MB, and a new 300 MiB FAT32
// partition F: at 8169455616. The compare found 31 blocks past F: where
// the source now reads zeros.
func labLayouts(t *testing.T) (old, cur []partSlot) {
	t.Helper()
	msr := gptPart{typeMSR, 1, 34, 32767}
	dOld := gptPart{typeBasic, 2, 32768, 32768 + 8152678400/512 - 1}
	dNew := gptPart{typeBasic, 2, 32768, 32768 + 7733248000/512 - 1}
	f := gptPart{typeBasic, 3, 8169455616 / 512, 8169455616/512 + 300*mib/512 - 1}
	var err error
	if old, err = parsePartTable(bytes.NewReader(gptDisk(8<<30, msr, dOld)), 512); err != nil {
		t.Fatal(err)
	}
	if cur, err = parsePartTable(bytes.NewReader(gptDisk(8<<30, f, msr, dNew)), 512); err != nil {
		t.Fatal(err)
	}
	// As diskEdges names them: the volume in each.
	name := func(s []partSlot) {
		for i := range s {
			switch s[i].Start {
			case 16 * mib:
				s[i].ID += `|\\?\volume{d}\|NTFS`
				s[i].Label = "D:"
			case 8169455616:
				s[i].ID += `|\\?\volume{f}\|FAT32`
				s[i].Label = "F:"
			}
		}
	}
	name(old)
	name(cur)
	return old, cur
}

func TestPartTableGPT(t *testing.T) {
	old, cur := labLayouts(t)
	if len(old) != 2 || old[0].Kind != "msr" || old[0].Start != 34*512 || old[1].Start != 16*mib || old[1].Length != 8152678400 {
		t.Fatalf("old %+v", old)
	}
	if len(cur) != 3 || cur[2].Start != 8169455616 || cur[2].Length != 300*mib || cur[1].Length != 7733248000 {
		t.Fatalf("sorted by start: %+v", cur)
	}
	if !strings.HasPrefix(cur[1].ID, "gpt ") || cur[1].ID == cur[2].ID {
		t.Fatalf("ids %q %q", cur[1].ID, cur[2].ID)
	}
}

func TestLayoutChangeOfTheLab(t *testing.T) {
	old, cur := labLayouts(t)
	const size = 8 << 30
	areas, changes := layoutChange(old, cur, size)
	// Everything but the Microsoft reserved partition, which stayed.
	want := []transfer.Extent{{Offset: 0, Length: 34 * 512}, {Offset: 16 * mib, Length: size - 16*mib}}
	if !reflect.DeepEqual(areas, want) {
		t.Fatalf("areas %+v", areas)
	}
	// The lab's 31 blocks at 8556380160 to 8588 MB lie in them.
	for _, off := range []int64{8556380160, 8588886016} {
		if !hasOffset(areas, off) {
			t.Fatalf("%d not compared", off)
		}
	}
	if len(changes) != 2 || !strings.Contains(changes[0], "D: (") || !strings.Contains(changes[0], "was 7.6 GiB long") || !strings.Contains(changes[1], "F: (300.0 MiB from byte 8169455616): new") {
		t.Fatalf("changes %q", changes)
	}
	l := layoutLine("PhysicalDrive1", changes, areas)
	if !strings.HasPrefix(l, "the partitions of PhysicalDrive1 changed since the last copy: D: (") || !strings.Contains(l, "8.0 GiB of the disk outside the volumes that stayed where they were are read and compared") {
		t.Fatal(l)
	}
	// Nothing changed: nothing.
	if a, c := layoutChange(cur, cur, size); a != nil || c != nil {
		t.Fatalf("%v %v", a, c)
	}
	// Gone, moved, and another file system at the same place.
	moved := append([]partSlot(nil), cur...)
	moved[1].Start += mib
	fs := append([]partSlot(nil), cur[:2]...)
	fs[1].ID = strings.Replace(fs[1].ID, "NTFS", "ReFS", 1)
	_, c := layoutChange(cur, moved, size)
	if len(c) != 1 || !strings.Contains(c[0], "moved, was 7.2 GiB from byte 16777216") {
		t.Fatalf("moved: %q", c)
	}
	a, c := layoutChange(cur, fs, size)
	if len(c) != 2 || !strings.Contains(c[0], "another volume or file system in it") || !strings.Contains(c[1], "F: (300.0 MiB from byte 8169455616): gone") || len(a) == 0 {
		t.Fatalf("fs: %q", c)
	}
}

// A disk of a failover cluster was with another node between two copies and
// came back: Windows made new devices for its volumes. What the other node
// wrote is in no record of this one, so all of both volumes is read again.
func TestAVolumeThatWasAwayIsReadAgain(t *testing.T) {
	const size = 8 << 30
	disk := func(e, f string) []partSlot {
		return []partSlot{
			{Start: mib, Length: 4 << 30, ID: "mbr a1b2c3d4 07|volume{1}|NTFS", Label: "E:", Dev: `\Device\HarddiskVolume` + e},
			{Start: mib + 4<<30, Length: 3 << 30, ID: "mbr a1b2c3d4 07|volume{2}|NTFS", Label: "F:", Dev: `\Device\HarddiskVolume` + f},
		}
	}
	if a, c := layoutChange(disk("5", "6"), disk("5", "6"), size); a != nil || c != nil {
		t.Fatalf("it stayed: %v %q", a, c)
	}
	a, c := layoutChange(disk("5", "6"), disk("9", "10"), size)
	if !reflect.DeepEqual(a, []transfer.Extent{{Offset: 0, Length: size}}) {
		t.Fatalf("read again: %+v", a)
	}
	if len(c) != 2 || !strings.HasPrefix(c[0], "E: (4.0 GiB from byte 1048576): it was offline in between, or with another node") || !strings.HasPrefix(c[1], "F: (") {
		t.Fatalf("said: %q", c)
	}
	// Only F: went offline.
	if a, c = layoutChange(disk("5", "6"), disk("5", "10"), size); len(c) != 1 || !hasOffset(a, 5<<30) || hasOffset(a, 1<<30) {
		t.Fatalf("one of two: %+v %q", a, c)
	}
}

func hasOffset(ext []transfer.Extent, off int64) bool {
	for _, e := range ext {
		if off >= e.Offset && off < e.Offset+e.Length {
			return true
		}
	}
	return false
}

func TestPartTableMBRWithLogical(t *testing.T) {
	img := make([]byte, 4<<20)
	mbr := img[:512]
	binary.LittleEndian.PutUint32(mbr[440:], 0xA1B2C3D4)
	mbr[510], mbr[511] = 0x55, 0xaa
	put := func(e []byte, typ byte, start, n uint32) {
		e[4] = typ
		binary.LittleEndian.PutUint32(e[8:], start)
		binary.LittleEndian.PutUint32(e[12:], n)
	}
	put(mbr[446:], 0x07, 2048, 1024) // C:
	put(mbr[462:], 0x0f, 4096, 2048) // extended
	ebr1 := img[4096*512:]
	ebr1[510], ebr1[511] = 0x55, 0xaa
	put(ebr1[446:], 0x07, 63, 500)   // logical 1 at 4096+63
	put(ebr1[462:], 0x05, 1024, 600) // next table at 4096+1024
	ebr2 := img[(4096+1024)*512:]
	ebr2[510], ebr2[511] = 0x55, 0xaa
	put(ebr2[446:], 0x0b, 63, 400) // logical 2 at 5120+63
	got, err := parsePartTable(bytes.NewReader(img), 512)
	if err != nil {
		t.Fatal(err)
	}
	var starts []int64
	for _, s := range got {
		starts = append(starts, s.Start/512)
	}
	if !reflect.DeepEqual(starts, []int64{2048, 4096 + 63, 5120 + 63}) || got[2].ID != "mbr a1b2c3d4 0b" {
		t.Fatalf("%+v", got)
	}
	// No table at all: no partitions, no error.
	if got, err := parsePartTable(bytes.NewReader(make([]byte, 8192)), 512); got != nil || err != nil {
		t.Fatalf("%v %v", got, err)
	}
}

func TestOutsideVolumes(t *testing.T) {
	_, cur := labLayouts(t)
	const size = 8 << 30
	vols := []transfer.Extent{{Offset: cur[1].Start, Length: cur[1].Length}, {Offset: cur[2].Start, Length: cur[2].Length}}
	out := outsideVolumes(size, vols)
	if len(out) != 3 || out[0] != (transfer.Extent{Offset: 0, Length: 16 * mib}) || out[2].Offset != 8169455616+300*mib || out[2].Offset+out[2].Length != size {
		t.Fatalf("%+v", out)
	}
	l, read := outsideLine("PhysicalDrive1", out, false)
	if !read || !strings.Contains(l, "outside every volume") || !strings.Contains(l, "read and compared at every copy") {
		t.Fatalf("%v %s", read, l)
	}
	// A disk made larger and its volume not: left to the record.
	l, read = outsideLine("PhysicalDrive2", []transfer.Extent{{Offset: 1 << 30, Length: 500 << 30}}, false)
	if read || !strings.Contains(l, "left to the record of writes, and read in full when the partitions change") {
		t.Fatalf("%v %s", read, l)
	}
	if l, read := outsideLine("PhysicalDrive3", nil, true); l != "" || read {
		t.Fatal(l)
	}
	// Release 143, the partition table known: read by the record, never
	// evidence against it (the lab: 517 MiB outside, F: 300 MiB, read in
	// full at every copy by release 142).
	l, read = outsideLine("PhysicalDrive1", out, true)
	if read || !strings.Contains(l, "read where the record of writes names a write") || !strings.Contains(l, "never taken as a write the record missed") {
		t.Fatalf("%v %s", read, l)
	}
	live := mergeExtents(append(append([]transfer.Extent(nil), out...), transfer.Extent{Offset: 8169455616, Length: 300 * mib}))
	// Only of those that it names: a volume that is read without a shadow copy because
	// that was ordered has a line of its own. (The lab, 2026-12-26: "99.0 GiB of volumes
	// read without a shadow copy (F:)", where F: had 4 and D:, not named, the rest.)
	fd := []transfer.Extent{{Offset: 16 * mib, Length: 95 << 30}, {Offset: 8169455616, Length: 300 * mib}}
	if l := liveAreasLine("PhysicalDrive1", fd, []string{"", "F:"}, true); !strings.Contains(l, "300.0 MiB of volumes read without a shadow copy (F:) are read where the record") {
		t.Fatal(l)
	}
	if l := liveAreasLine("PhysicalDrive1", fd, []string{"D:", "F:"}, false); !strings.Contains(l, "95.3 GiB of volumes read without a shadow copy (D:, F:) are read and compared in full") {
		t.Fatal(l)
	}
	if l := liveAreasLine("PhysicalDrive1", fd, []string{"", ""}, true); l != "" {
		t.Fatal(l)
	}
	// What one copy reads of them: where the record named a write (1 MiB
	// of F:) and nothing else.
	rd := liveAreasReadLine("PhysicalDrive1", live, []transfer.Extent{{Offset: 8169455616 + 4*mib, Length: mib}, {Offset: 64 * mib, Length: 10 * mib}})
	if !strings.HasPrefix(rd, "PhysicalDrive1: 1.0 MiB of the ") {
		t.Fatal(rd)
	}
	if liveAreasReadLine("PhysicalDrive0", nil, nil) != "" {
		t.Fatal("a line without such places")
	}
	// A missed block past F: is named so by the compare.
	shadowed := []transfer.Extent{{Offset: 16 * mib, Length: 7733248000}}
	if n := outsideNote(8556380160, mib, shadowed); !strings.Contains(n, "bytes 8556380160 to 8557428736 of the disk: 1.0 MiB outside every volume read from a shadow copy") {
		t.Fatal(n)
	}
	if n := outsideNote(32*mib, mib, shadowed); n != "" {
		t.Fatal(n)
	}
}

func TestLayoutHist(t *testing.T) {
	old, cur := labLayouts(t)
	h := &layoutHist{}
	h.add("p1", old)
	h.add("", cur) // a pass without a token is not kept
	h.add("p2", cur)
	if s, ok := h.at("p1"); !ok || !reflect.DeepEqual(s, old) {
		t.Fatal("p1")
	}
	if _, ok := h.at("p0"); ok {
		t.Fatal("p0")
	}
	for i := 0; i < freeHistMost+1; i++ {
		h.add("x", cur)
	}
	if _, ok := h.at("p1"); ok {
		t.Fatal("kept too many")
	}
}

func TestLiveVolumeWords(t *testing.T) {
	why := liveVolumeWhy("FAT32")
	if !strings.Contains(why, "it is FAT32, and hcimig takes only NTFS and ReFS volumes into a shadow copy set") {
		t.Fatal(why)
	}
	l := liveVolumeLine("F:", "FAT32", 300*mib, "PhysicalDrive1", why)
	if !strings.HasPrefix(l, "volume F: (FAT32, 300.0 MiB) on PhysicalDrive1 is read while Windows runs") || !strings.HasSuffix(l, "read in full at the first copy and then where the record of writes names a write") {
		t.Fatal(l)
	}
	q := quietLine("PhysicalDrive0", []string{quietVolume("FAT32", 100*mib)}, true)
	if !strings.Contains(q, "1 volume(s) without a drive letter (FAT32, 100.0 MiB; such as the EFI system partition)") {
		t.Fatal(q)
	}
	// Said live through readLive: in the copy's list, not among the volumes.
	n := ShadowNote{Mode: ShadowWriters, Volumes: []string{"C:", "D:"}}
	n.readLive("F:", why)
	if len(n.Live) != 1 || !strings.HasPrefix(n.Live[0], "F: (no shadow copy is made of it: it is FAT32") || len(n.Volumes) != 2 {
		t.Fatalf("%+v", n)
	}
}
