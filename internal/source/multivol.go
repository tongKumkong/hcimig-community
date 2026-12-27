package source

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"hcimig/internal/transfer"
)

// VolPiece is one piece of a disk that a Windows volume is made of.
type VolPiece struct {
	Disk          int
	Start, Length int64
}

// pieceRun says how the bytes of one piece of disk lie in its volume: byte d
// of the piece is byte Voff + (d/Unit)*Step + d%Unit of the volume. Unit 0:
// the piece is one straight run of the volume from Voff on (a simple,
// extended, spanned or mirrored volume). Unit > 0: the piece carries every
// Step/Unit-th stripe of the volume (a striped volume).
type pieceRun struct{ Voff, Unit, Step int64 }

func (r pieceRun) logical(d int64) int64 {
	if r.Unit == 0 {
		return r.Voff + d
	}
	return r.Voff + (d/r.Unit)*r.Step + d%r.Unit
}

// span: how many bytes from byte d of the piece on are one straight run of
// the volume.
func (r pieceRun) span(d int64) int64 {
	if r.Unit == 0 {
		return math.MaxInt64
	}
	return r.Unit - d%r.Unit
}

// below: how many bytes of the piece lie before byte v of the volume (the
// inverse of logical, for any v).
func (r pieceRun) below(v int64) int64 {
	x := v - r.Voff
	if x <= 0 {
		return 0
	}
	if r.Unit == 0 {
		return x
	}
	d := x / r.Step * r.Unit
	if rem := x % r.Step; rem < r.Unit {
		d += rem
	} else {
		d += r.Unit
	}
	return d
}

// checkPlaces names the places of a piece (byte offsets in it, blk bytes
// each) at which the disk and the shadow copy are compared: the first 16
// blocks in use (on the volume's first piece: its boot sector, never
// zeros) and 32 more spread evenly over the blocks in use. skip: the
// piece's bytes that a shadow copy does not keep (free space, page files,
// shadow copy storage), sorted, counted from the start of the piece; a
// block that touches one of them is not looked at. Without skip the places
// are spread over the whole piece.
func checkPlaces(r pieceRun, length, blk int64, skip []transfer.Extent) []int64 {
	type blocks struct{ off, n int64 } // n whole blocks from byte off
	var used []blocks
	var total int64
	use := func(a, b int64) { // bytes [a, b) of the piece are kept
		a = (a + blk - 1) / blk * blk
		b = b / blk * blk
		if b > a {
			used = append(used, blocks{a, (b - a) / blk})
			total += (b - a) / blk
		}
	}
	pos := int64(0)
	for _, e := range skip {
		a, b := e.Offset, e.Offset+e.Length
		if a > length {
			a = length
		}
		if a > pos {
			use(pos, a)
		}
		if b > pos {
			pos = b
		}
		if pos >= length {
			break
		}
	}
	if pos < length {
		use(pos, length)
	}
	at := func(k int64) int64 { // the k-th block in use
		for _, u := range used {
			if k < u.n {
				return u.off + k*blk
			}
			k -= u.n
		}
		return -1
	}
	var out []int64
	seen := map[int64]bool{}
	add := func(d int64) {
		if d < 0 || d+blk > length || r.span(d) < blk || seen[d] {
			return
		}
		seen[d] = true
		out = append(out, d)
	}
	for k := int64(0); k < 16 && k < total; k++ {
		add(at(k))
	}
	for i := int64(1); i <= 32; i++ {
		add(at(total * i / 33))
	}
	return out
}

// onPiece lays byte ranges of a volume (sorted, as its file system names
// them: free space, the clusters of a file) onto one piece of it and
// returns them as byte ranges of the disk: the piece starts at start on
// the disk and length bytes of it are read from the shadow copy. A range
// of a striped volume becomes one range of each piece (the piece's stripes
// lie side by side on the disk); a range of a mirrored volume is on every
// piece.
func onPiece(vol []transfer.Extent, r pieceRun, start, length int64) []transfer.Extent {
	var out []transfer.Extent
	for _, e := range vol {
		a, b := r.below(e.Offset), r.below(e.Offset+e.Length)
		if b > length {
			b = length
		}
		if a >= b {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Offset+out[n-1].Length == start+a {
			out[n-1].Length += b - a
			continue
		}
		out = append(out, transfer.Extent{Offset: start + a, Length: b - a})
	}
	return out
}

// mapPiece establishes how one piece of disk lies in its volume by asking
// Windows where single bytes of it are (p2l: IOCTL_VOLUME_PHYSICAL_TO_LOGICAL)
// and never by assuming a layout: the answer for the piece's first byte, the
// first place where the piece stops being a straight run (a stripe's end),
// and then a few hundred places all over the piece that must fit the rule
// found. Anything that does not fit (RAID-5, whose parity belongs to no
// place in the volume; a layout this does not know; an answer that fails)
// is an error, and the caller then reads that volume as before, without a
// shadow copy, and says so.
func mapPiece(p VolPiece, volLen int64, p2l func(disk int, off int64) (int64, error)) (pieceRun, error) {
	const sector = 512
	if p.Length < 2*sector {
		return pieceRun{}, fmt.Errorf("a piece of %d bytes", p.Length)
	}
	ask := func(d int64) (int64, error) {
		l, err := p2l(p.Disk, p.Start+d)
		if err != nil {
			return 0, fmt.Errorf("Windows does not say where byte %d of the piece on PhysicalDrive%d lies in the volume: %v", d, p.Disk, err)
		}
		return l, nil
	}
	v0, err := ask(0)
	if err != nil {
		return pieceRun{}, err
	}
	run := pieceRun{Voff: v0}
	for d := int64(sector); d < p.Length; d *= 2 {
		l, err := ask(d)
		if err != nil {
			return pieceRun{}, err
		}
		if l != v0+d {
			step := l - v0
			if step <= d || step%d != 0 || step/d > 32 {
				return pieceRun{}, fmt.Errorf("byte %d of the piece on PhysicalDrive%d is byte %d of the volume: no layout this program knows", d, p.Disk, l)
			}
			run.Unit, run.Step = d, step
			break
		}
	}
	// The places that must fit: the ends, every power of two, the start,
	// middle and end of the first stripes, and 256 places spread evenly.
	places := []int64{p.Length - sector}
	for d := int64(sector); d < p.Length; d *= 2 {
		places = append(places, d, d-sector, d+sector)
	}
	if run.Unit > 0 {
		for k := int64(0); k < 40 && k*run.Unit < p.Length; k++ {
			places = append(places, k*run.Unit, k*run.Unit+run.Unit/2, (k+1)*run.Unit-sector)
		}
	}
	for i := int64(1); i <= 256; i++ {
		places = append(places, (p.Length/257*i)&^(sector-1), (p.Length/257*i+7*sector)&^(sector-1))
	}
	for _, d := range places {
		if d < 0 || d >= p.Length {
			continue
		}
		l, err := ask(d)
		if err != nil {
			return pieceRun{}, err
		}
		if want := run.logical(d); l != want {
			return pieceRun{}, fmt.Errorf("byte %d of the piece on PhysicalDrive%d is byte %d of the volume, not %d as the rest of the piece says: no layout this program knows", d, p.Disk, l, want)
		}
		if l < 0 || (volLen > 0 && l >= volLen) {
			return pieceRun{}, fmt.Errorf("byte %d of the piece on PhysicalDrive%d would be byte %d of a volume of %d bytes", d, p.Disk, l, volLen)
		}
	}
	return run, nil
}

// mapVolume: mapPiece for every piece, and the layout's name for the log.
func mapVolume(pieces []VolPiece, volLen int64, p2l func(disk int, off int64) (int64, error)) ([]pieceRun, string, error) {
	var runs []pieceRun
	zero, striped := 0, false
	for _, p := range pieces {
		r, err := mapPiece(p, volLen, p2l)
		if err != nil {
			return nil, "", err
		}
		if r.Voff == 0 {
			zero++
		}
		if r.Unit > 0 {
			striped = true
		}
		runs = append(runs, r)
	}
	kind := "spanned or extended"
	switch {
	case striped:
		kind = "striped"
	case len(pieces) > 1 && zero == len(pieces):
		kind = "mirrored"
	}
	return runs, kind, nil
}

// clipPiece: how much of a piece can be read from a shadow copy of shadowLen
// bytes (it may be a little shorter than the pieces together).
func clipPiece(r pieceRun, length, shadowLen int64) int64 {
	const sector = 512
	length &^= sector - 1
	for i := 0; i < 64 && length > 0 && r.logical(length-sector)+sector > shadowLen; i++ {
		if r.Unit == 0 {
			length = (shadowLen - r.Voff) &^ (sector - 1)
		} else {
			length = (length - 1) / r.Unit * r.Unit
		}
	}
	if length < 0 || (length > 0 && r.logical(length-sector)+sector > shadowLen) {
		return 0
	}
	return length
}

// pieceCheckLine is the trail's line for one piece of a volume of several:
// what comparing the disk with the shadow copy showed. A check that
// compared nothing is said as that, with the reason.
func pieceCheckLine(label string, n int, disk string, length, start int64, same, differ, empty, unread int, rerr error) string {
	head := fmt.Sprintf("%s piece %d on %s (%s from byte %d)", label, n, disk, transfer.Human(length), start)
	switch {
	case same+differ > 0:
		s := fmt.Sprintf("%s: %d of %d places hold the same data on the disk and in the shadow copy", head, same, same+differ)
		if same+differ < 8 {
			// Said, not hidden: one place agreeing is thin evidence.
			s += " (few places to compare: little of this piece holds data)"
		}
		if unread > 0 {
			s += fmt.Sprintf("; %d more could not be read (%v)", unread, rerr)
		}
		return s
	case unread > 0:
		return fmt.Sprintf("%s: where it lies in the volume is Windows' answer alone. The data on the disk and in the shadow copy could not be compared: none of %d places could be read (%v)", head, unread, rerr)
	default:
		return fmt.Sprintf("%s: where it lies in the volume is Windows' answer alone. The %d places looked at are empty on the disk and in the shadow copy", head, empty)
	}
}

// invertExtents returns the byte ranges of [0, length) that ext (sorted, not
// overlapping) does not cover.
func invertExtents(ext []transfer.Extent, length int64) []transfer.Extent {
	var out []transfer.Extent
	pos := int64(0)
	for _, e := range ext {
		if e.Offset > pos {
			end := e.Offset
			if end > length {
				end = length
			}
			if end > pos {
				out = append(out, transfer.Extent{Offset: pos, Length: end - pos})
			}
		}
		if e.Offset+e.Length > pos {
			pos = e.Offset + e.Length
		}
		if pos >= length {
			return out
		}
	}
	return append(out, transfer.Extent{Offset: pos, Length: length - pos})
}

// runText says how a piece lies in its volume, for a person.
func (r pieceRun) text() string {
	if r.Unit == 0 {
		return fmt.Sprintf("one straight run of the volume from its byte %d", r.Voff)
	}
	return fmt.Sprintf("stripes of %d bytes, one in every %d bytes of the volume, from its byte %d", r.Unit, r.Step, r.Voff)
}

// placeSide says what one side of a compared place holds without showing
// it: "all zeros", or "data".
func placeSide(b []byte) string {
	for _, c := range b {
		if c != 0 {
			return "data"
		}
	}
	return "all zeros"
}

// firstDifference names the first place of a piece where the disk and the
// shadow copy did not hold the same data: where each side was read and
// whether it held anything. No content: this line goes to the manager.
func firstDifference(disk int, diskOff, shadowOff int64, a, b []byte) string {
	at := 0
	for at < len(a) && at < len(b) && a[at] == b[at] {
		at++
	}
	return fmt.Sprintf("the first: byte %d of PhysicalDrive%d holds %s, byte %d of the shadow copy holds %s, and they part at byte %d of the 4096 read",
		diskOff, disk, placeSide(a), shadowOff, placeSide(b), at)
}

// multiVolumeMappedNote is the pre-check's line for a volume of several
// pieces whose layout the agent knows. The pre-check has no shadow copy, so
// it cannot promise what the copy's own check of each piece will find: the
// line says what happens either way.
func multiVolumeMappedNote(label, fs, kind string, pieces []VolPiece) string {
	seen := map[int]bool{}
	var names []string
	for _, p := range pieces {
		if !seen[p.Disk] {
			seen[p.Disk] = true
			names = append(names, fmt.Sprintf("PhysicalDrive%d", p.Disk))
		}
	}
	sort.Strings(names)
	if fs == "" {
		fs = "no file system named"
	}
	return fmt.Sprintf("volume %s (%s) is a %s volume of Windows' disk management, made of %d pieces on %s. It is copied with its disks, and Windows puts it together again on the new VM, so every one of these disks must be in the migration. At each copy the agent compares every piece on its disk with the shadow copy: when they agree the volume is read from its shadow copy like any other volume; when one does not, the copy says so and reads this volume while Windows runs",
		label, fs, kind, len(pieces), strings.Join(names, ", "))
}

// multiVolumeLine is what the agent says, in the pre-check and at every
// copy, about a Windows volume made of several pieces of disk: a volume of
// Windows' own disk management (dynamic disks) that was extended or is
// spanned, striped, mirrored or RAID-5. The agent copies whole disks, so
// the volume arrives on the new VM as it is and Windows puts it together
// again there. But the agent's shadow copies are used only for volumes
// that are one piece of one disk (where a byte of another volume lies on
// the disks is not a plain sum), so this one is read while Windows runs.
func multiVolumeLine(label, fs string, pieces []VolPiece, why string) string {
	seen := map[int]bool{}
	var disks []int
	var total int64
	equal := true
	for _, p := range pieces {
		if !seen[p.Disk] {
			seen[p.Disk] = true
			disks = append(disks, p.Disk)
		}
		total += p.Length
		if p.Length != pieces[0].Length {
			equal = false
		}
	}
	sort.Ints(disks)
	var names []string
	for _, d := range disks {
		names = append(names, fmt.Sprintf("PhysicalDrive%d", d))
	}
	kind := "a volume of Windows' disk management"
	if equal && len(disks) == len(pieces) && len(pieces) >= 3 {
		kind = "a RAID-5 or striped volume of Windows' disk management"
	}
	if fs == "" {
		fs = "no file system named"
	}
	if why != "" {
		why = " (" + why + ")"
	}
	return fmt.Sprintf("volume %s (%s) is made of %d pieces, %s of disk in all, on %s (%s). It is copied with its disks and Windows puts it together again on the new VM, so every one of these disks must be in the migration. "+
		"The agent cannot read this volume from a shadow copy"+why+": it is read while Windows runs", label, fs, len(pieces), transfer.Human(total), strings.Join(names, ", "), kind)
}

// multiVolumeNote is what the pre-check says of it, before a copy knows more
// (livesettle.go).
func multiVolumeNote(label, fs string, pieces []VolPiece, why string) string {
	return multiVolumeLine(label, fs, pieces, why) + settlesAhead + ": then stop what writes to this volume before the cutover, or migrate this machine powered off from the source boot image, or read it through its platform (agentless)"
}
