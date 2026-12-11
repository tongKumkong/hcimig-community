package transfer

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"
)

// Free space of the source's file systems (FreeSpaceHinter): the helpers the
// sender uses. ext is always sorted and merged (normExtents).

// coveredBy: [off, off+ln) lies wholly inside the extents.
func coveredBy(ext []Extent, off, ln int64) bool {
	for ln > 0 {
		i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
		if i == len(ext) || ext[i].Offset > off {
			return false
		}
		end := ext[i].Offset + ext[i].Length
		if end >= off+ln {
			return true
		}
		// Merged extents do not touch, so the next byte is not free; kept
		// general all the same.
		ln -= end - off
		off = end
	}
	return true
}

// zeroFree sets to zero the bytes of p (read from off) that lie inside the
// extents, and says whether it found any.
func zeroFree(p []byte, ext []Extent, off int64) bool {
	end := off + int64(len(p))
	i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
	found := false
	for ; i < len(ext) && ext[i].Offset < end; i++ {
		a, b := ext[i].Offset, ext[i].Offset+ext[i].Length
		if a < off {
			a = off
		}
		if b > end {
			b = end
		}
		q := p[a-off : b-off]
		for k := range q {
			q[k] = 0
		}
		found = true
	}
	return found
}

// checksOffFree moves check blocks that touch free space to the next block
// that does not (and is not already a check block): a block in free space
// tests nothing, its content does not matter. A check block with no such
// block after it stays where it was. The result is sorted.
func checksOffFree(checks []int64, free []Extent, bs, n int64) []int64 {
	if len(free) == 0 {
		return checks
	}
	used := make(map[int64]bool, len(checks))
	out := make([]int64, 0, len(checks))
	for _, b := range checks {
		c := b
		for c < n {
			off := c * bs
			i := sort.Search(len(free), func(i int) bool { return free[i].Offset+free[i].Length > off })
			if i < len(free) && free[i].Offset < off+bs {
				end := free[i].Offset + free[i].Length
				c = (end + bs - 1) / bs // the first block that starts at or after the end of this free range
				continue
			}
			if used[c] {
				c++
				continue
			}
			break
		}
		if c >= n {
			c = b
		}
		if used[c] {
			continue
		}
		used[c] = true
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// touchesFree: block b (of size bs) has bytes in free space.
func (sd *sendDisk) touchesFree(b, bs int64) bool {
	return len(sd.free) > 0 && overlaps(sd.free, b*bs, bs)
}

// touchesLive: block b (of size bs) has bytes in a range read as it lies on
// a running machine (LiveAreaHinter).
func (sd *sendDisk) touchesLive(b, bs int64) bool {
	return len(sd.liveAreas) > 0 && overlaps(sd.liveAreas, b*bs, bs)
}

// overlapBytes: how many bytes of [off, off+ln) lie inside the extents.
func overlapBytes(ext []Extent, off, ln int64) int64 {
	end := off + ln
	i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
	var n int64
	for ; i < len(ext) && ext[i].Offset < end; i++ {
		a, b := ext[i].Offset, ext[i].Offset+ext[i].Length
		if a < off {
			a = off
		}
		if b > end {
			b = end
		}
		if b > a {
			n += b - a
		}
	}
	return n
}

// notReadFS counts a block that is not read because it lies wholly in the
// free areas: as free space, or as a block that holds bytes of files whose
// content does not matter (FreeFileHinter). The bytes are split exactly.
func (sd *sendDisk) notReadFS(off, ln int64) {
	fb := int64(0)
	if len(sd.files) > 0 {
		fb = overlapBytes(sd.files, off, ln)
	}
	if fb > 0 {
		add(&sd.stats.FSFiles, 1)
		add(&sd.filesBytes, fb)
	} else {
		add(&sd.stats.FSFree, 1)
	}
	add(&sd.freeBytes, ln-fb)
}

// freeNote ends a disk's closing line when free space was skipped.
func (sd *sendDisk) freeNote() string {
	fr, fi := get(&sd.freeBytes), get(&sd.filesBytes)
	switch {
	case fr == 0 && fi == 0:
		return ""
	case fi == 0:
		return fmt.Sprintf("; %s of it free space of the file system, not read (%d blocks)", human(fr), get(&sd.stats.FSFree))
	}
	return fmt.Sprintf("; %s of it free space of the file system and %s page files, hibernation file and shadow copy storage, not read (%d blocks)",
		human(fr), human(fi), get(&sd.stats.FSFree)+get(&sd.stats.FSFiles))
}

// Naming what holds blocks the record missed (ClusterOwnerNamer).
const (
	ownerLookups = 32  // differing blocks asked about, the first ones by offset
	ownerNames   = 8   // names kept
	ownerNameLen = 160 // bytes of one name kept (its end, which names the file)
)

// ownersOf asks the source disk, when it can say, which files hold the
// first differing blocks. offs need not be sorted. The answer is bounded
// and cleaned for the trail (ownerList).
func ownersOf(src SourceDisk, offs []int64, bs int64) []string {
	n, ok := src.(ClusterOwnerNamer)
	if !ok || len(offs) == 0 {
		return nil
	}
	o := append([]int64(nil), offs...)
	sort.Slice(o, func(i, j int) bool { return o[i] < o[j] })
	if len(o) > ownerLookups {
		o = o[:ownerLookups]
	}
	return ownerList(n.ClusterOwners(o, bs))
}

// ownerList keeps distinct names (case ignored, as NTFS does), in the
// order given, at most ownerNames, each cut to ownerNameLen bytes from its
// end (marked with "…") and without control characters.
func ownerList(names []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range names {
		s = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if len(s) > ownerNameLen {
			cut := len(s) - ownerNameLen
			for cut < len(s) && !utf8.RuneStart(s[cut]) {
				cut++
			}
			s = "…" + s[cut:]
		}
		k := strings.ToLower(s)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, s)
		if len(out) == ownerNames {
			break
		}
	}
	return out
}

// ownersText is a part of a warning line:
// " (they lie in: \pagefile.sys, \Windows\…)" ("" without names).
func ownersText(names []string) string {
	if len(names) == 0 {
		return ""
	}
	return " (they lie in: " + strings.Join(names, ", ") + ")"
}
