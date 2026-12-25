package source

import (
	"encoding/binary"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"

	"hcimig/internal/transfer"
)

// The partitions of a Windows source's disk, and what a copy that relies
// on the record of writes does when they change, or lies outside them.
//
// The record of writes names what Windows wrote. A disk can also hand back
// other data where nothing was written: a virtual or thin disk returns
// zeros where Windows told it the space is no longer used (TRIM / UNMAP,
// sent when a volume is shrunk, deleted or formatted), and that is no
// write. Inside a volume read from a shadow copy this does not matter: such
// space is free in the volume's bitmap and is not read. Outside the
// volumes it does. Seen on the lab (2026-12-11): between two copies D: was
// shrunk by 400 MB and a new 300 MB FAT32 partition was made after it; the
// compare before the cutover found 31 blocks past the end of every
// partition where the source now reads zeros, took the record for wrong
// and turned short cutovers off.
//
// So each copy keeps the partition layout of each disk (where each
// partition lies, its own id and the volume in it). A copy whose last good
// copy had another layout reads and compares, whatever the record says,
// every part of the disk that is not the same volume at the same place in
// both (layoutChange), and says so. The space outside every volume
// (partition tables, the space between and after the partitions, a
// partition without a volume) was read and compared at every copy when it
// was small (outsideMost) until release 142; from release 143 it is read
// where the record names a write, like the volumes read without a shadow
// copy, and a difference there is never evidence against the record
// (byRecordWords). The old way stays for a disk whose table cannot be read.

// partSlot is one partition of a disk's table.
type partSlot struct {
	Start, Length int64
	// ID: the partition's own id (GPT: its unique id and type; MBR: the
	// disk's signature and the type), then, when a volume lies there,
	// "|" its name and file system. The same ID at the same place in two
	// layouts is the same volume there.
	ID string
	// Dev: the device Windows made for that volume. It makes a new one every
	// time the volume arrives: also when the disk was offline in between, or
	// with another node of a failover cluster, whose writes are in no record
	// of this machine.
	Dev string
	// Kind: "esp" (EFI system partition), "msr" (Microsoft reserved),
	// "recovery", "" another. Label: how the record names it.
	Kind, Label string
}

// GPT partition types that are named.
var (
	typeESP      = [16]byte{0x28, 0x73, 0x2a, 0xc1, 0x1f, 0xf8, 0xd2, 0x11, 0xba, 0x4b, 0x00, 0xa0, 0xc9, 0x3e, 0xc9, 0x3b}
	typeMSR      = [16]byte{0x16, 0xe3, 0xc9, 0xe3, 0x5c, 0x0b, 0xb8, 0x4d, 0x81, 0x7d, 0xf9, 0x2d, 0xf0, 0x02, 0x15, 0xae}
	typeRecovery = [16]byte{0xa4, 0xbb, 0x94, 0xde, 0xd1, 0x06, 0x40, 0x4d, 0xa1, 0x6a, 0xbf, 0xd5, 0x01, 0x79, 0xd6, 0xac}
)

func guidText(g []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(g), binary.LittleEndian.Uint16(g[4:]), binary.LittleEndian.Uint16(g[6:]), g[8:10], g[10:16])
}

// parsePartTable reads a disk's partition table (GPT, else MBR with its
// logical partitions) from r: its partitions sorted by start. A disk with
// no table has none (not an error).
func parsePartTable(r io.ReaderAt, sectorSize int) ([]partSlot, error) {
	if sectorSize <= 0 {
		sectorSize = 512
	}
	for _, ss := range []int{sectorSize, 512, 4096} {
		buf := make([]byte, 2*ss)
		if n, _ := r.ReadAt(buf, 0); n < 2*ss || string(buf[ss:ss+8]) != "EFI PART" {
			continue
		}
		hdr := buf[ss:]
		entLBA := int64(binary.LittleEndian.Uint64(hdr[72:]))
		num := int(binary.LittleEndian.Uint32(hdr[80:]))
		esz := int(binary.LittleEndian.Uint32(hdr[84:]))
		if esz < 128 || esz > 4096 || num <= 0 || num > 1024 {
			return nil, fmt.Errorf("its GPT header names %d entries of %d bytes", num, esz)
		}
		ents := make([]byte, num*esz)
		if n, err := r.ReadAt(ents, entLBA*int64(ss)); n < len(ents) && err != nil {
			return nil, fmt.Errorf("its GPT entries cannot be read: %v", err)
		}
		var out []partSlot
		for i := 0; i < num; i++ {
			e := ents[i*esz:]
			var typ [16]byte
			copy(typ[:], e)
			if typ == ([16]byte{}) {
				continue
			}
			first, last := int64(binary.LittleEndian.Uint64(e[32:])), int64(binary.LittleEndian.Uint64(e[40:]))
			if last < first {
				continue
			}
			s := partSlot{Start: first * int64(ss), Length: (last - first + 1) * int64(ss), ID: "gpt " + guidText(e[16:32]) + " " + guidText(typ[:])}
			switch typ {
			case typeESP:
				s.Kind = "esp"
			case typeMSR:
				s.Kind = "msr"
			case typeRecovery:
				s.Kind = "recovery"
			}
			out = append(out, s)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
		return out, nil
	}
	mbr := make([]byte, 512)
	if n, _ := r.ReadAt(mbr, 0); n < 512 || mbr[510] != 0x55 || mbr[511] != 0xaa {
		return nil, nil
	}
	ss := int64(sectorSize)
	sig := binary.LittleEndian.Uint32(mbr[440:])
	var out []partSlot
	add := func(typ byte, start, n int64) {
		s := partSlot{Start: start * ss, Length: n * ss, ID: fmt.Sprintf("mbr %08x %02x", sig, typ)}
		switch typ {
		case 0xef:
			s.Kind = "esp"
		case 0x27:
			s.Kind = "recovery"
		}
		out = append(out, s)
	}
	for i := 0; i < 4; i++ {
		e := mbr[446+16*i:]
		typ := e[4]
		start, n := int64(binary.LittleEndian.Uint32(e[8:])), int64(binary.LittleEndian.Uint32(e[12:]))
		if typ == 0 || n == 0 {
			continue
		}
		if typ == 0x05 || typ == 0x0f || typ == 0x85 {
			// The logical partitions: a chain of tables inside this one.
			ebr := make([]byte, 512)
			at := start
			for k := 0; k < 128; k++ {
				if m, _ := r.ReadAt(ebr, at*ss); m < 512 || ebr[510] != 0x55 || ebr[511] != 0xaa {
					break
				}
				l := ebr[446:]
				if lt, ls, ln := l[4], int64(binary.LittleEndian.Uint32(l[8:])), int64(binary.LittleEndian.Uint32(l[12:])); lt != 0 && ln != 0 {
					add(lt, at+ls, ln)
				}
				nx := ebr[462:]
				next := int64(binary.LittleEndian.Uint32(nx[8:]))
				if nx[4] == 0 || next == 0 {
					break
				}
				at = start + next
			}
			continue
		}
		add(typ, start, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out, nil
}

// slotWords names a partition for the record.
func slotWords(s partSlot) string {
	what := s.Label
	if what == "" {
		switch s.Kind {
		case "esp":
			what = "the EFI system partition"
		case "msr":
			what = "the Microsoft reserved partition"
		case "recovery":
			what = "a recovery partition"
		default:
			what = "a partition"
		}
	}
	return fmt.Sprintf("%s (%s from byte %d)", what, transfer.Human(s.Length), s.Start)
}

func partOwnID(id string) string {
	if i := strings.IndexByte(id, '|'); i >= 0 {
		return id[:i]
	}
	return id
}

// layoutChange compares the layout of a disk at the last good copy (old)
// with this copy's (cur). areas: every part of the disk (size bytes) that
// is not the same volume at the same place in both, to be read and
// compared whatever the record says; none when nothing changed. changes:
// what changed, in words.
func layoutChange(old, cur []partSlot, size int64) (areas []transfer.Extent, changes []string) {
	key := func(s partSlot) string { return fmt.Sprintf("%d+%d %s %s", s.Start, s.Length, s.ID, s.Dev) }
	inOld, inCur := map[string]bool{}, map[string]bool{}
	for _, s := range old {
		inOld[key(s)] = true
	}
	var same []transfer.Extent
	for _, s := range cur {
		inCur[key(s)] = true
		if inOld[key(s)] {
			same = append(same, transfer.Extent{Offset: s.Start, Length: s.Length})
		}
	}
	curByID, curAt := map[string]partSlot{}, map[int64]partSlot{}
	for _, s := range cur {
		if !inOld[key(s)] {
			curByID[partOwnID(s.ID)], curAt[s.Start] = s, s
		}
	}
	said := map[string]bool{}
	for _, s := range old {
		if inCur[key(s)] {
			continue
		}
		c, ok := curAt[s.Start]
		if !ok || partOwnID(c.ID) != partOwnID(s.ID) {
			c, ok = curByID[partOwnID(s.ID)]
		}
		if ok {
			said[key(c)] = true
			switch {
			case c.Start == s.Start && c.Length == s.Length && c.ID == s.ID:
				changes = append(changes, slotWords(c)+": it was offline in between, or with another node of a cluster")
			case c.Start == s.Start && c.Length == s.Length:
				changes = append(changes, slotWords(c)+": another volume or file system in it")
			case c.Start == s.Start:
				changes = append(changes, fmt.Sprintf("%s: was %s long", slotWords(c), transfer.Human(s.Length)))
			default:
				changes = append(changes, fmt.Sprintf("%s: moved, was %s from byte %d", slotWords(c), transfer.Human(s.Length), s.Start))
			}
			continue
		}
		changes = append(changes, slotWords(s)+": gone")
	}
	for _, s := range cur {
		if !inOld[key(s)] && !said[key(s)] {
			changes = append(changes, slotWords(s)+": new")
		}
	}
	if len(changes) == 0 {
		return nil, nil
	}
	whole := []transfer.Extent{{Offset: 0, Length: size}}
	return subtractExtents(whole, mergeExtents(same)), changes
}

// layoutLine is the record's line for a disk whose partitions changed.
func layoutLine(disk string, changes []string, areas []transfer.Extent) string {
	var n int64
	for _, e := range areas {
		n += e.Length
	}
	return fmt.Sprintf("the partitions of %s changed since the last copy: %s. The record of writes does not say what became of the places a volume no longer covers or newly covers (a disk may hand back zeros there without a write), nor what another machine wrote: %s of the disk outside the volumes that stayed where they were are read and compared at this copy whatever the record says",
		disk, strings.Join(changes, "; "), transfer.Human(n))
}

// outsideMost: the space outside every volume of a disk that is read and
// compared at every copy. A table, the gaps Windows leaves between
// partitions, a Microsoft reserved partition and an EFI system partition
// are a few hundred MiB together; a disk with more than this outside its
// volumes (a disk made larger and its volume not) leaves it to the record.
const outsideMost int64 = 1 << 30

// outsideVolumes: the parts of a disk of size bytes that no volume (vols:
// byte ranges of the disk) covers.
func outsideVolumes(size int64, vols []transfer.Extent) []transfer.Extent {
	return subtractExtents([]transfer.Extent{{Offset: 0, Length: size}}, mergeExtents(append([]transfer.Extent(nil), vols...)))
}

// outsideLine is the record's line for the space outside every volume of a
// disk: read at every copy, or (more than outsideMost) left to the record.
// byRecord (release 143, when the disk's partition layout is known): read
// where the record of writes names a write, in full at the first copy and
// where the partitions changed, and never taken as evidence against the
// record (liveAreas).
func outsideLine(disk string, outside []transfer.Extent, byRecord bool) (line string, read bool) {
	var n int64
	for _, e := range outside {
		n += e.Length
	}
	if n == 0 {
		return "", false
	}
	if byRecord {
		return fmt.Sprintf("%s: %s in %d area(s) outside every volume (partition tables, the space between and after the partitions, partitions without a volume) %s", disk, transfer.Human(n), len(outside), byRecordWords), false
	}
	if n <= outsideMost {
		return fmt.Sprintf("%s: %s in %d area(s) outside every volume (partition tables, the space between and after the partitions, partitions without a volume) are read and compared at every copy whatever the record of writes says: a disk may hand back other data there without a write (zeros after a partition was shrunk or deleted)", disk, transfer.Human(n), len(outside)), true
	}
	return fmt.Sprintf("%s: %s outside every volume is more than the %s read at every copy: it is left to the record of writes, and read in full when the partitions change", disk, transfer.Human(n), transfer.Human(outsideMost)), false
}

// byRecordWords: how the places read as they lie on the disk while Windows
// runs are read (release 143). Until release 142 they were read and
// compared in full at every copy: on the lab's 8 GiB data disk 1.2 GiB of
// every changed-only copy (517 MiB outside the volumes, a 300 MiB FAT32
// volume, the 260 MiB EFI system partition on the other disk), more than
// what had changed. The record of writes is kept per physical disk below
// every file system, so it names their writes like any other; what it
// cannot give is a moment held still, nor zeros a disk hands back after a
// trim.
const byRecordWords = "are read where the record of writes names a write, as the rest of the disk (in full at the first copy and where the partitions changed). They are read as they lie on the disk while Windows runs, so a difference found there is never taken as a write the record missed"

// liveAreasLine is the record's line for the volumes read without a shadow
// copy on one disk (named: those with a drive letter or mount folder), read
// by the record (byRecord) or in full at every copy.
func liveAreasLine(disk string, sum int64, named []string, byRecord bool) string {
	if byRecord {
		return fmt.Sprintf("%s: %s of volumes read without a shadow copy (%s) %s", disk, transfer.Human(sum), strings.Join(named, ", "), byRecordWords)
	}
	return fmt.Sprintf("%s: %s of volumes read without a shadow copy (%s) are read and compared in full at every copy whatever the record of writes says (the partition table of this disk could not be read)", disk, transfer.Human(sum), strings.Join(named, ", "))
}

// liveAreasReadLine: how much of a disk's places read as they lie on the
// disk this copy reads because the record names a write there ("" when it
// has none).
func liveAreasReadLine(disk string, live, read []transfer.Extent) string {
	var all, n int64
	for _, e := range live {
		all += e.Length
	}
	if all == 0 {
		return ""
	}
	for _, e := range read {
		n += overlapLen(live, e)
	}
	return fmt.Sprintf("%s: %s of the %s outside every volume or in volumes read without a shadow copy are read at this copy, where the record of writes names a write or the partitions changed", disk, transfer.Human(n), transfer.Human(all))
}

// overlapLen: the bytes of e inside the sorted, merged extents.
func overlapLen(ext []transfer.Extent, e transfer.Extent) int64 {
	var n int64
	for _, x := range ext {
		a, b := x.Offset, x.Offset+x.Length
		if a < e.Offset {
			a = e.Offset
		}
		if b > e.Offset+e.Length {
			b = e.Offset + e.Length
		}
		if b > a {
			n += b - a
		}
	}
	return n
}

// liveVolumeWhy: why a volume of one piece with a file system other than
// NTFS and ReFS is read without a shadow copy. The agent asks Windows for
// shadow copies of NTFS and ReFS volumes only. Whether Windows' own
// provider would take a FAT32 or exFAT volume into a set (with its shadow
// copy storage on an NTFS volume) has not been tried on a lab, so it is not
// asked for.
func liveVolumeWhy(fs string) string {
	if fs == "" {
		fs = "without a file system Windows names"
	}
	return "no shadow copy is made of it: it is " + fs + ", and hcimig takes only NTFS and ReFS volumes into a shadow copy set"
}

// liveVolumeLine is the record's warning for such a volume.
func liveVolumeLine(label, fs string, size int64, disk, why string) string {
	if fs == "" {
		fs = "no file system named"
	}
	return fmt.Sprintf("volume %s (%s, %s) on %s is read while Windows runs (%s). It is read in full at the first copy and then where the record of writes names a write; what is written to it while a copy reads it may not fit together on the new VM, so a cutover is held until a person accepts that (accept-live yes); stop what writes to it before the final copy",
		label, fs, transfer.Human(size), disk, why)
}

// quietVolume names a volume without a drive letter that no shadow copy is
// made of, for quietLine.
func quietVolume(fs string, size int64) string {
	if fs == "" {
		fs = "no file system named"
	}
	return fmt.Sprintf("%s, %s", fs, transfer.Human(size))
}

// quietLine: volumes without a drive letter or mount folder that are read
// without a shadow copy (the EFI system partition): nothing writes to them
// while a machine runs and is migrated, so they are not named among the
// volumes read live and hold no cutover.
func quietLine(disk string, vols []string, byRecord bool) string {
	how := fmt.Sprintf("each is read and compared in full at every copy when it is at most %s", transfer.Human(outsideMost))
	if byRecord {
		how = "they are read where the record of writes names a write (in full at the first copy and where the partitions changed), and a difference there is never taken as a write the record missed"
	}
	return fmt.Sprintf("%s: %d volume(s) without a drive letter (%s; such as the EFI system partition) are read as they lie on the disk, without a shadow copy: they are not written while a machine runs (only an update of Windows' boot files does), so they are not counted among the volumes read live; %s",
		disk, len(vols), strings.Join(vols, "; "), how)
}

// outsideNote names, for the record of a block the compare found missed,
// the part of it that lies outside every volume read from a shadow copy
// (shadowed: their byte ranges of the disk, sorted and merged); "" when it
// lies wholly in them.
func outsideNote(off, bs int64, shadowed []transfer.Extent) string {
	out := subtractExtents([]transfer.Extent{{Offset: off, Length: bs}}, shadowed)
	if len(out) == 0 {
		return ""
	}
	var n int64
	for _, e := range out {
		n += e.Length
	}
	return fmt.Sprintf("(bytes %d to %d of the disk: %s outside every volume read from a shadow copy: a partition table, the space between or after the partitions, or a volume read live)", out[0].Offset, out[len(out)-1].Offset+out[len(out)-1].Length, transfer.Human(n))
}

// layoutHist remembers, for one disk of a running source, the partition
// layout each pass read, by the pass's token, as freeHist does for what it
// left unread.
type layoutHist struct {
	mu     sync.Mutex
	passes []layoutPass
}

type layoutPass struct {
	token string
	slots []partSlot
}

func (h *layoutHist) add(token string, slots []partSlot) {
	if token == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.passes = append(h.passes, layoutPass{token: token, slots: append([]partSlot{}, slots...)})
	if len(h.passes) > freeHistMost {
		h.passes = append([]layoutPass(nil), h.passes[len(h.passes)-freeHistMost:]...)
	}
}

// at: the layout of the pass with this token (ok false: not remembered).
func (h *layoutHist) at(token string) ([]partSlot, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.passes {
		if p.token == token {
			return p.slots, true
		}
	}
	return nil, false
}
