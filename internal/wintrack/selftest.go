package wintrack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

// Area is a byte range of a disk that the program wrote itself (the probe
// file), with the start of the volume that holds it.
type Area struct {
	Disk     uint32
	Offset   uint64 // from the start of the disk
	Length   uint64
	VolStart uint64 // where the volume of the probe file starts on the disk
}

// maxSpans bounds what a probe keeps of the events it sees.
const maxSpans = 4096

type span struct{ off, end uint64 }

// probe is a check in progress: did the trace show writes covering these
// areas, with a time after from? It is used for the self-test at start
// and for the marker of every cut.
type probe struct {
	areas []Area
	from  int64
	got   [][]span // per area: parts seen written, on the right disk
	shift [][]span // per area: parts seen at the offset relative to the volume
	other [][]span // per area: parts seen at the right offset of another disk
	disk  int      // writes seen on the probe's disk after from, anywhere
	seen  uint64   // bytes of the areas, counted as often as they were shown
	full  bool     // a span list hit maxSpans
}

func newProbe(areas []Area, from int64) *probe {
	n := len(areas)
	return &probe{areas: areas, from: from, got: make([][]span, n), shift: make([][]span, n), other: make([][]span, n)}
}

func clip(l []span, off, end, aoff, aend uint64, full *bool) []span {
	if off < aoff {
		off = aoff
	}
	if end > aend {
		end = aend
	}
	if off >= end {
		return l
	}
	if len(l) >= maxSpans {
		*full = true
		return l
	}
	return append(l, span{off, end})
}

// see records one write event (t.mu held).
func (p *probe) see(ev Event) {
	if ev.Time <= p.from {
		return
	}
	end := ev.Offset + ev.Length
	counted := false
	for i, a := range p.areas {
		aend := a.Offset + a.Length
		if ev.Disk == a.Disk {
			if !counted {
				p.disk++
				counted = true
			}
			n := len(p.got[i])
			p.got[i] = clip(p.got[i], ev.Offset, end, a.Offset, aend, &p.full)
			for _, s := range p.got[i][n:] {
				p.seen += s.end - s.off
			}
			p.shift[i] = clip(p.shift[i], ev.Offset+a.VolStart, end+a.VolStart, a.Offset, aend, &p.full)
		} else {
			p.other[i] = clip(p.other[i], ev.Offset, end, a.Offset, aend, &p.full)
		}
	}
}

// covered returns how many bytes of [a.Offset, a.Offset+a.Length) the spans
// cover.
func covered(l []span, a Area) uint64 {
	s := append([]span(nil), l...)
	sort.Slice(s, func(i, j int) bool { return s[i].off < s[j].off })
	var n, pos uint64
	pos = a.Offset
	for _, x := range s {
		if x.end <= pos {
			continue
		}
		if x.off > pos {
			pos = x.off
		}
		n += x.end - pos
		pos = x.end
	}
	return n
}

func total(areas []Area) uint64 {
	var n uint64
	for _, a := range areas {
		n += a.Length
	}
	return n
}

// done reports whether every byte of the areas was seen written.
func (p *probe) done() bool {
	if len(p.areas) == 0 {
		return false
	}
	for i, a := range p.areas {
		if covered(p.got[i], a) < a.Length {
			return false
		}
	}
	return true
}

// judge says whether the self-test passed and, if not, what the trace
// showed instead, in words for the log.
func (p *probe) judge(waited string) (bool, string) {
	if len(p.areas) == 0 {
		return false, "the test file has no area on a disk"
	}
	want := total(p.areas)
	var got, shift, other uint64
	for i, a := range p.areas {
		got += covered(p.got[i], a)
		shift += covered(p.shift[i], a)
		other += covered(p.other[i], a)
	}
	disk := p.areas[0].Disk
	switch {
	case got >= want:
		return true, ""
	case shift >= want:
		return false, fmt.Sprintf("the trace showed the test write at offsets counted from the start of the volume, not of PhysicalDrive%d; this program does not read the events that way", disk)
	case other >= want:
		return false, fmt.Sprintf("the trace showed the test write on another disk number than PhysicalDrive%d; the disk numbers of the trace are not those of the drives", disk)
	case got > 0:
		return false, fmt.Sprintf("the trace showed only %d of the %d bytes of the test write within %s", got, want, waited)
	case p.disk > 0:
		return false, fmt.Sprintf("the trace showed %d write(s) on PhysicalDrive%d within %s, none where the test file is", p.disk, disk, waited)
	}
	return false, fmt.Sprintf("the trace showed no write on PhysicalDrive%d within %s, though a test file was written and flushed there", disk, waited)
}

// Retrieval pointers (FSCTL_GET_RETRIEVAL_POINTERS) as the documentation
// describes RETRIEVAL_POINTERS_BUFFER:
//
//	DWORD         ExtentCount  0
//	LARGE_INTEGER StartingVcn  8
//	{ LARGE_INTEGER NextVcn; LARGE_INTEGER Lcn; } Extents[]  16, 16 bytes each

// sectorSize: the smallest piece asked about (toDisk).
const sectorSize = 512

// firstPhysical reads a VOLUME_PHYSICAL_OFFSETS (the answer of
// IOCTL_VOLUME_LOGICAL_TO_PHYSICAL): the first place named.
//
//	ULONG NumberOfPhysicalOffsets  0   (8 with padding)
//	{ ULONG DiskNumber; LONGLONG Offset; } PhysicalOffset[]  8, 16 bytes each
func firstPhysical(out []byte) (disk uint32, off uint64, err error) {
	if len(out) < 24 {
		return 0, 0, fmt.Errorf("an answer of %d bytes about a place in the volume", len(out))
	}
	if n := binary.LittleEndian.Uint32(out); n == 0 {
		return 0, 0, errors.New("Windows names no place on a disk for a byte of the volume")
	}
	o := int64(binary.LittleEndian.Uint64(out[16:]))
	if o < 0 {
		return 0, 0, fmt.Errorf("Windows names offset %d on a disk", o)
	}
	return binary.LittleEndian.Uint32(out[8:]), uint64(o), nil
}

// straightArea: an area of the volume (a.Offset from the volume's start)
// whose first sector lies at o0 on disk d0 and whose last at o1 on disk d1
// is one straight run of that disk, or an error (the file lies across two
// pieces of a spanned volume, or on a striped one).
func straightArea(a Area, d0 uint32, o0 uint64, d1 uint32, o1 uint64) (Area, error) {
	if a.Length < sectorSize {
		return Area{}, fmt.Errorf("an area of %d bytes", a.Length)
	}
	if d1 != d0 || o1 != o0+a.Length-sectorSize {
		return Area{}, fmt.Errorf("the test file does not lie in one straight run of a disk (bytes %d to %d of the volume: PhysicalDrive%d at %d to PhysicalDrive%d at %d): a striped or spanned volume",
			a.Offset, a.Offset+a.Length, d0, o0, d1, o1)
	}
	out := Area{Disk: d0, Offset: o0, Length: a.Length}
	if o0 >= a.Offset {
		out.VolStart = o0 - a.Offset // where this piece of the volume would start on the disk
	}
	return out, nil
}

// areasOf turns the retrieval pointers of a file into areas of its disk:
// the first want bytes of the file. An LCN of -1 (not allocated, or
// compressed) is an error: the file must be plainly allocated.
func areasOf(buf []byte, cluster, volStart, want uint64, disk uint32) ([]Area, error) {
	if len(buf) < 16 || cluster == 0 {
		return nil, errors.New("short retrieval pointers")
	}
	n := int(binary.LittleEndian.Uint32(buf))
	if len(buf) < 16+16*n {
		return nil, errors.New("short retrieval pointers")
	}
	vcn := binary.LittleEndian.Uint64(buf[8:])
	var out []Area
	var done uint64
	for i := 0; i < n && done < want; i++ {
		e := buf[16+16*i:]
		next := binary.LittleEndian.Uint64(e)
		lcn := int64(binary.LittleEndian.Uint64(e[8:]))
		if next <= vcn {
			return nil, errors.New("retrieval pointers out of order")
		}
		if lcn < 0 {
			return nil, errors.New("the test file is not plainly allocated (sparse or compressed)")
		}
		l := (next - vcn) * cluster
		if l > want-done {
			l = want - done
		}
		off := volStart + uint64(lcn)*cluster
		if k := len(out); k > 0 && out[k-1].Offset+out[k-1].Length == off {
			out[k-1].Length += l
		} else {
			out = append(out, Area{Disk: disk, Offset: off, Length: l, VolStart: volStart})
		}
		done += l
		vcn = next
	}
	if done < want {
		return nil, fmt.Errorf("the test file holds %d bytes on the disk, %d expected", done, want)
	}
	return out, nil
}
