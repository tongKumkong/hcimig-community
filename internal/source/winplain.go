package source

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"sort"
	"strings"
	"unicode/utf16"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Volumes of Windows' dynamic disks turned into plain disks
// (inventory/plain.go says why).
//
// Windows already presents what such a volume holds as one device, whatever
// it is made of (extended, spanned, striped, mirrored, RAID-5) and whatever
// state its pieces are in. So the plain disk is that device's content,
// from a shadow copy like any other volume, behind a partition table made
// here: one GPT disk per volume with one partition of the volume's exact
// length. The partition's own id is the volume's id, and with that Windows
// on the new VM gives it the same drive letter, the same \\?\Volume{...}
// name and the same mount folders with nothing changed inside it (tried by
// hand on Windows Server 2022, 2026-12-06). The
// dynamic disks themselves are not copied.
//
// It is all or nothing for a machine: every dynamic disk carries the list
// of all volumes and disks of its group, so a dynamic disk that is copied
// beside the plain disks shows the turned volumes a second time, as failed
// ones on missing disks. And only data volumes are turned here: a machine
// that starts from a dynamic disk keeps its disks as they are.

// winVolFact is what the plan needs to know of one fixed volume.
type winVolFact struct {
	Name   string     // \\?\Volume{GUID}\ as Windows lists it
	Label  string     // "S:", a mount folder, or the name again
	FS     string     // "NTFS"; "" when Windows reads no file system on it
	Length int64      // the volume device's length in bytes; 0: not read
	Pieces []VolPiece // where it lies on the disks
	Boot0  []byte     // its first sector, read through the volume
	System bool       // Windows itself is on it
	AsIs   string     // the pre-check's line for it when it is copied as it is ("" when it has none)
}

// winPlainFacts is what the plan needs to know of the running system
// besides the disks of the migration.
type winPlainFacts struct {
	// Dynamic: the PhysicalDrive numbers that are dynamic disks, among
	// every disk a volume has a piece on and every disk of the migration.
	Dynamic map[int]bool
	Vols    []winVolFact
	// Unseen: why the list of volumes may not be all there is on the
	// dynamic disks (a failed volume has no device and is not listed);
	// "" when Windows' disk management names as many volumes as were found.
	Unseen string
}

const (
	winPlainPartStart = 1 << 20 // where the volume begins on its plain disk
	gptEntries        = 128
	gptEntrySize      = 128
	gptTableSectors   = 1 + gptEntries*gptEntrySize/512 // header + entries
)

// winPlainName is the plain disk's name in the migration: the volume's
// letter where it has one, else the start of its id.
func winPlainName(label, guid string) string {
	if len(label) == 2 && label[1] == ':' {
		return "vol-" + strings.ToUpper(label[:1])
	}
	if len(guid) >= 8 {
		return "vol-" + guid[:8]
	}
	return "vol-" + guid
}

// volumeGUID takes the id out of \\?\Volume{GUID}\, in lower case; "" when
// the name has none.
func volumeGUID(name string) string {
	i := strings.Index(name, "{")
	j := strings.Index(name, "}")
	if i < 0 || j < i {
		return ""
	}
	g := strings.ToLower(name[i+1 : j])
	if len(g) != 36 || g[8] != '-' || g[13] != '-' || g[18] != '-' || g[23] != '-' {
		return ""
	}
	if _, err := hex.DecodeString(strings.ReplaceAll(g, "-", "")); err != nil {
		return ""
	}
	return g
}

// guidBytes writes a GUID the way a partition table and Windows keep it:
// the first three groups with their bytes swapped.
func guidBytes(g string) [16]byte {
	var out [16]byte
	b, _ := hex.DecodeString(strings.ReplaceAll(g, "-", ""))
	if len(b) != 16 {
		return out
	}
	out[0], out[1], out[2], out[3] = b[3], b[2], b[1], b[0]
	out[4], out[5] = b[5], b[4]
	out[6], out[7] = b[7], b[6]
	copy(out[8:], b[8:])
	return out
}

// winPlainDiskSize: the plain disk for a volume of that length. A whole
// number of GiB, which is what HCI makes of any size: so the second copy
// of the partition table lies where the disk really ends.
func winPlainDiskSize(volLen int64) int64 {
	need := int64(winPlainPartStart) + volLen + int64(gptTableSectors)*512
	const gib = 1 << 30
	return (need + gib - 1) / gib * gib
}

// winPlainTable makes the partition table of a volume's plain disk: head
// is the disk's first 34 sectors (protective MBR, header, entries), tail
// its last 33 (entries, header). Nothing in it depends on when it is made:
// every copy reads the same bytes.
func winPlainTable(guid string, volLen int64) (head, tail []byte, diskSize int64) {
	diskSize = winPlainDiskSize(volLen)
	last := uint64(diskSize/512 - 1)
	first := uint64(winPlainPartStart / 512)
	ents := make([]byte, gptEntries*gptEntrySize)
	basicData := guidBytes("ebd0a0a2-b9e5-4433-87c0-68b6b72699c7")
	copy(ents[0:], basicData[:])
	id := guidBytes(guid)
	copy(ents[16:], id[:])
	binary.LittleEndian.PutUint64(ents[32:], first)
	binary.LittleEndian.PutUint64(ents[40:], first+uint64(volLen/512)-1)
	for i, u := range utf16.Encode([]rune("Basic data partition")) {
		binary.LittleEndian.PutUint16(ents[56+2*i:], u)
	}
	entCRC := crc32.ChecksumIEEE(ents)
	// The disk's own id: made from the volume's, so it is the same at
	// every copy and no two plain disks share one.
	sum := sha256.Sum256([]byte("hcimig plain disk of volume " + guid))
	var diskID [16]byte
	copy(diskID[:], sum[:16])
	diskID[7] = diskID[7]&0x0f | 0x40 // a random-kind GUID, as Windows makes them
	diskID[8] = diskID[8]&0x3f | 0x80
	header := func(self, other, entLBA uint64) []byte {
		h := make([]byte, 512)
		copy(h, "EFI PART")
		binary.LittleEndian.PutUint32(h[8:], 0x00010000)
		binary.LittleEndian.PutUint32(h[12:], 92)
		binary.LittleEndian.PutUint64(h[24:], self)
		binary.LittleEndian.PutUint64(h[32:], other)
		binary.LittleEndian.PutUint64(h[40:], uint64(gptTableSectors+1))
		binary.LittleEndian.PutUint64(h[48:], last-uint64(gptTableSectors))
		copy(h[56:], diskID[:])
		binary.LittleEndian.PutUint64(h[72:], entLBA)
		binary.LittleEndian.PutUint32(h[80:], gptEntries)
		binary.LittleEndian.PutUint32(h[84:], gptEntrySize)
		binary.LittleEndian.PutUint32(h[88:], entCRC)
		binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
		return h
	}
	mbr := make([]byte, 512)
	e := mbr[446:]
	e[1], e[2], e[3] = 0x00, 0x02, 0x00
	e[4] = 0xee
	e[5], e[6], e[7] = 0xff, 0xff, 0xff
	binary.LittleEndian.PutUint32(e[8:], 1)
	size := last
	if size > 0xffffffff {
		size = 0xffffffff
	}
	binary.LittleEndian.PutUint32(e[12:], uint32(size))
	mbr[510], mbr[511] = 0x55, 0xaa
	head = append(append(mbr, header(1, last, 2)...), ents...)
	tail = append(append([]byte(nil), ents...), header(last, 1, last-uint64(gptTableSectors-1))...)
	return head, tail, diskSize
}

// ntfsFits reads a volume's first sector: "" when it is an NTFS file
// system for 512-byte sectors that lies within the volume, else why not.
func ntfsFits(boot []byte, volLen int64) string {
	if len(boot) < 512 {
		return "its first sector could not be read"
	}
	if string(boot[3:11]) != "NTFS    " {
		return "its first sector is not that of an NTFS file system"
	}
	bps := int64(binary.LittleEndian.Uint16(boot[0x0b:]))
	if bps != 512 {
		return fmt.Sprintf("its file system was made for %d-byte sectors, and the plain disk has 512-byte ones", bps)
	}
	total := int64(binary.LittleEndian.Uint64(boot[0x28:]))
	if total <= 0 || total > volLen/bps {
		return fmt.Sprintf("its file system says it is %d sectors long, which does not fit the volume (%d bytes)", total, volLen)
	}
	return ""
}

func drives(nums []int) string {
	var s []string
	for _, n := range nums {
		s = append(s, fmt.Sprintf("PhysicalDrive%d", n))
	}
	switch len(s) {
	case 0:
		return "no disk"
	case 1:
		return s[0]
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

func pieceDisks(ps []VolPiece) []int {
	seen := map[int]bool{}
	var nums []int
	for _, p := range ps {
		if !seen[p.Disk] {
			seen[p.Disk] = true
			nums = append(nums, p.Disk)
		}
	}
	sort.Ints(nums)
	return nums
}

// winSetName is how a volume of dynamic disks is named as a set: the name
// inventory.DiskSet has for one that lies on several disks.
func winSetName(label string, ndisks int) string {
	if ndisks < 2 {
		return "volume " + label + " (on a dynamic disk of Windows' disk management)"
	}
	return fmt.Sprintf("volume %s (made of pieces on %d disks by Windows' disk management)", label, ndisks)
}

// winPlain builds the plan from the disks of this migration and what the
// running Windows says of its volumes. nil when the machine has no volume
// on a dynamic disk.
func winPlain(disks []inventory.Disk, f winPlainFacts) *inventory.PlainPlan {
	num := func(d inventory.Disk) int {
		var n int
		if _, err := fmt.Sscanf(d.Name, "PhysicalDrive%d", &n); err != nil {
			return -1
		}
		return n
	}
	chosen := map[int]inventory.Disk{}
	for _, d := range disks {
		if n := num(d); n >= 0 {
			chosen[n] = d
		}
	}
	var dyn []winVolFact
	used := map[int]bool{} // dynamic disks a listed volume lies on
	for _, v := range f.Vols {
		on := false
		for _, p := range v.Pieces {
			if f.Dynamic[p.Disk] {
				on = true
				used[p.Disk] = true
			}
		}
		if on {
			dyn = append(dyn, v)
		}
	}
	if len(dyn) == 0 {
		return nil
	}
	sort.SliceStable(dyn, func(i, j int) bool { return dyn[i].Label < dyn[j].Label })
	// Why a volume cannot be turned; one that cannot keeps them all.
	why := make([]string, len(dyn))
	for i, v := range dyn {
		nums := pieceDisks(v.Pieces)
		guid := volumeGUID(v.Name)
		var startsFrom, notChosen []int
		for _, n := range nums {
			d, ok := chosen[n]
			if !ok {
				notChosen = append(notChosen, n)
			} else if d.Boot || d.Bootable || d.HasESP {
				startsFrom = append(startsFrom, n)
			}
		}
		switch {
		case v.System:
			why[i] = "Windows itself is on it, and a system volume on dynamic disks is not turned yet"
		case len(startsFrom) > 0:
			why[i] = "it lies on " + drives(startsFrom) + ", which the machine can start from, and such a disk is not turned yet"
		case len(notChosen) > 0:
			why[i] = "a piece of it lies on " + drives(notChosen) + ", which is not among the disks of this migration"
		case guid == "":
			why[i] = "Windows gives it no name with an id of its own"
		case v.FS != "NTFS":
			if v.FS == "" {
				why[i] = "Windows reads no file system on it"
			} else {
				why[i] = "its file system is " + v.FS + ", and only NTFS volumes are turned yet"
			}
		case v.Length <= 0:
			why[i] = "its length could not be read"
		case v.Length%512 != 0:
			why[i] = fmt.Sprintf("its length (%d bytes) is not a whole number of sectors", v.Length)
		default:
			why[i] = ntfsFits(v.Boot0, v.Length)
		}
	}
	first := -1
	for i := range dyn {
		if why[i] != "" {
			first = i
			break
		}
	}
	plan := &inventory.PlainPlan{}
	if first >= 0 || f.Unseen != "" {
		plan.Disks = append([]inventory.Disk(nil), disks...)
		for i, v := range dyn {
			w := why[i]
			switch {
			case w != "":
			case f.Unseen != "":
				w = f.Unseen
			default:
				w = "Windows keeps one list of all its dynamic disks and volumes, so either all of them are turned or none, and volume " + dyn[first].Label + " cannot be (" + why[first] + ")"
			}
			plan.Kept = append(plan.Kept, inventory.PlainKept{Set: winSetName(v.Label, len(pieceDisks(v.Pieces))), Why: w})
		}
		return plan
	}
	// Every volume is turned: the dynamic disks they lie on are not copied.
	for _, d := range disks {
		if n := num(d); n >= 0 && used[n] {
			plan.Dropped = append(plan.Dropped, d.Name)
			continue
		}
		plan.Disks = append(plan.Disks, d)
	}
	taken := map[string]bool{}
	for _, v := range dyn {
		guid := volumeGUID(v.Name)
		name := winPlainName(v.Label, guid)
		if taken[name] {
			name = "vol-" + guid // two volumes without a letter whose ids begin alike
		}
		taken[name] = true
		nums := pieceDisks(v.Pieces)
		_, _, size := winPlainTable(guid, v.Length)
		pd := inventory.Disk{Name: name, Path: strings.TrimRight(v.Name, `\`), Size: size, SectorSize: 512, Table: "gpt",
			Model: "volume " + v.Label + " as a plain disk",
			Plain: &inventory.PlainDisk{Kind: "winvol", Dev: strings.TrimRight(v.Name, `\`), ID: guid}}
		if v.Label != v.Name {
			pd.Plain.Names = []string{v.Label}
		}
		for _, n := range nums {
			pd.Plain.Under = append(pd.Plain.Under, fmt.Sprintf("PhysicalDrive%d", n))
		}
		plan.Disks = append(plan.Disks, pd)
		note := fmt.Sprintf("volume %s (%s, %s, %d piece(s) on %s) arrives as one plain disk of its own, %s (%s; one partition that carries the volume's own id, so Windows on the new VM gives it the same drive letter and mount folders). "+
			"It is read from a shadow copy as one stream, whatever it is made of. The dynamic disks it lies on are not copied",
			v.Label, v.FS, transfer.Human(v.Length), len(v.Pieces), drives(nums), name, transfer.Human(size))
		plan.Changes = append(plan.Changes, inventory.PlainChange{Set: winSetName(v.Label, len(nums)), Disk: name, Size: size, From: pd.Plain.Under, Note: note, AsIs: v.AsIs})
	}
	return plan
}

// plainRaw is what a volume's plain disk is before any shadow copy is laid
// over it: the partition table made here, the volume itself between its
// two copies, zeros elsewhere.
type plainRaw struct {
	head, tail []byte
	size       int64
	volLen     int64
	vol        interface {
		readAt(b []byte, off int64) (int, error)
		close()
	}
}

func (r *plainRaw) close() {
	if r.vol != nil {
		r.vol.close()
	}
}

func (r *plainRaw) readAt(b []byte, off int64) (int, error) {
	total := 0
	for total < len(b) {
		pos := off + int64(total)
		if pos >= r.size {
			return total, fmt.Errorf("read past the end of the plain disk (%d of %d bytes)", pos, r.size)
		}
		rest := int64(len(b) - total)
		if end := r.size - pos; rest > end {
			rest = end
		}
		seg := b[total : total+int(rest)]
		volEnd := int64(winPlainPartStart) + r.volLen
		tailAt := r.size - int64(len(r.tail))
		switch {
		case pos < int64(len(r.head)):
			n := copy(seg, r.head[pos:])
			total += n
		case pos >= tailAt:
			n := copy(seg, r.tail[pos-tailAt:])
			total += n
		case pos >= winPlainPartStart && pos < volEnd:
			if lim := volEnd - pos; int64(len(seg)) > lim {
				seg = seg[:lim]
			}
			n, err := r.vol.readAt(seg, pos-winPlainPartStart)
			total += n
			if err != nil {
				return total, err
			}
			if n == 0 {
				return total, fmt.Errorf("the volume returned nothing at byte %d", pos-winPlainPartStart)
			}
		default:
			// Between the table and the volume, or after the volume.
			lim := tailAt - pos
			if pos < winPlainPartStart {
				lim = winPlainPartStart - pos
			}
			if int64(len(seg)) > lim {
				seg = seg[:lim]
			}
			for i := range seg {
				seg[i] = 0
			}
			total += len(seg)
		}
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// The record of writes for a volume read as a plain disk.
//
// Windows' writes are recorded per physical drive (internal/wintrack). A
// volume read as a plain disk lies on pieces of such drives, and how each
// piece lies in the volume is asked of Windows and checked (mapVolume): a
// straight run, or every n-th stripe. So what was written on a piece's
// drive, inside the piece, is turned into byte ranges of the volume and
// from there of the plain disk. A mirrored volume has the whole volume on
// every piece: a write shows on each, and the ranges are joined. A volume
// whose layout is not known (RAID-5: where a byte lies depends on where
// the parity is) gets no record, and each copy compares it in full, as
// before.

// plainPiece is one piece of disk of such a volume, with how it lies in
// the volume.
type plainPiece struct {
	VolPiece
	run pieceRun
}

// plainWritten turns byte ranges of a piece's drive (sorted) into the byte
// ranges of the plain disk that hold the same bytes of the volume. Ranges
// outside the piece, and what would lie past the volume's end, fall away.
func plainWritten(p plainPiece, drive []transfer.Extent, volLen int64) []transfer.Extent {
	var out []transfer.Extent
	for _, e := range drive {
		a, b := e.Offset, e.Offset+e.Length
		if a < p.Start {
			a = p.Start
		}
		if b > p.Start+p.Length {
			b = p.Start + p.Length
		}
		for d := a - p.Start; d < b-p.Start; {
			n := b - p.Start - d
			if s := p.run.span(d); s < n {
				n = s
			}
			v := p.run.logical(d)
			d += n
			if v >= volLen || v < 0 {
				continue
			}
			if v+n > volLen {
				n = volLen - v
			}
			out = append(out, transfer.Extent{Offset: winPlainPartStart + v, Length: n})
		}
	}
	return out
}

const plainTokenPrefix = "windows-etw plain v1"

// plainToken is the change token of a plain disk: the tokens of its
// pieces' drives, each with where the piece lies. A later pass whose
// volume is laid out in any other way gets "not known" for it.
func plainToken(pieces []plainPiece, toks []string) string {
	parts := []string{plainTokenPrefix}
	for i, p := range pieces {
		parts = append(parts, fmt.Sprintf("%d:%d:%d:%d:%d:%d,%s", p.Disk, p.Start, p.Length, p.run.Voff, p.run.Unit, p.run.Step, toks[i]))
	}
	return strings.Join(parts, " ; ")
}

// plainTokenParts returns the drives' tokens of a plain disk's token, in
// the order of pieces, when the token was made for exactly these pieces.
func plainTokenParts(token string, pieces []plainPiece) ([]string, error) {
	f := strings.Split(token, " ; ")
	if f[0] != plainTokenPrefix {
		return nil, errors.New("not a write-tracking token of a volume read as a plain disk")
	}
	if len(f)-1 != len(pieces) {
		return nil, fmt.Errorf("the volume was made of %d piece(s) of disk at the pass before and is made of %d now: what was written in between is not known", len(f)-1, len(pieces))
	}
	toks := make([]string, len(pieces))
	for i, p := range pieces {
		geom := fmt.Sprintf("%d:%d:%d:%d:%d:%d,", p.Disk, p.Start, p.Length, p.run.Voff, p.run.Unit, p.run.Step)
		if !strings.HasPrefix(f[i+1], geom) {
			return nil, errors.New("the volume lies on its disks in another way than at the pass before: what was written in between is not known")
		}
		toks[i] = strings.TrimPrefix(f[i+1], geom)
	}
	return toks, nil
}

// diskpartVolumes counts the volumes in the answer of diskpart's "list
// volume": the rows under the line of dashes, whatever language the
// column titles are in. A row starts in the column the dashes start in;
// under a volume's row diskpart prints each folder the volume is mounted
// in on a line of its own, further in, and those are not volumes (seen on
// Windows Server 2022: one volume with a mount folder counted as two, and
// the machine's plan was refused). -1 when the answer has no such table.
func diskpartVolumes(out string) int {
	n, col := -1, 0
	for _, l := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		t := strings.TrimSpace(l)
		if n < 0 {
			if len(t) >= 20 && strings.Trim(t, "- ") == "" {
				n, col = 0, strings.Index(l, "-")
			}
			continue
		}
		if t == "" {
			break
		}
		if len(l) > col && l[col] != ' ' && l[col] != '\t' {
			n++
		}
	}
	return n
}
