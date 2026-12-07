package source

import (
	"sync"

	"hcimig/internal/transfer"
)

// freeHist remembers, for one disk of a running source, which areas each
// pass did not read because the file system called them free (or because
// they held a page or hibernation file): the new VM holds zeros there.
//
// A record of writes cannot speak for these areas. Space that was free at
// one pass and belongs to a file at the next was not necessarily written
// in between: a file system hands out clusters without writing them (a
// file made larger ahead of its data, the storage area of a shadow copy,
// SetFileValidData), and what the disk holds there is then whatever lay in
// the free space, while the new VM holds zeros. Seen on the lab (Windows 7
// SP1): six check blocks next to the volume's free space differed and no
// write was recorded for them; the record was blamed and every later pass
// compared the whole disk. So a pass that relies on a record also reads
// what was free then and is in use now (usedSince).
type freeHist struct {
	mu     sync.Mutex
	passes []freePass // oldest first
}

type freePass struct {
	token string
	free  []transfer.Extent // sorted, merged
}

// freeHistMost: how many passes are remembered. More than a few is a job
// whose passes keep failing; asking from a forgotten pass answers "not
// known", and the disk is compared in full.
const freeHistMost = 8

// add notes what the pass with this token leaves unread.
func (h *freeHist) add(token string, free []transfer.Extent) {
	if token == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.passes = append(h.passes, freePass{token: token, free: mergeExtents(free)})
	if len(h.passes) > freeHistMost {
		h.passes = append([]freePass(nil), h.passes[len(h.passes)-freeHistMost:]...)
	}
}

// usedSince returns the areas that the pass named by token, or a pass
// started after it, left unread and that are not in now (what the current
// pass, whose token is cur, leaves unread): the new VM may hold zeros there
// and the source holds something. ok false: the pass is not remembered.
// Passes before token are forgotten: nothing asks from them again.
func (h *freeHist) usedSince(token, cur string, now []transfer.Extent) (used []transfer.Extent, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	at := -1
	for i, p := range h.passes {
		if p.token == token {
			at = i
			break
		}
	}
	if at < 0 {
		return nil, false
	}
	h.passes = h.passes[at:]
	var all []transfer.Extent
	for _, p := range h.passes {
		if p.token == cur {
			continue
		}
		all = append(all, p.free...)
	}
	return subtractExtents(mergeExtents(all), mergeExtents(now)), true
}

// subtractExtents returns the parts of a that are not in b. Both sorted
// and merged (mergeExtents in fsfiles.go).
func subtractExtents(a, b []transfer.Extent) []transfer.Extent {
	var out []transfer.Extent
	j := 0
	for _, e := range a {
		pos, end := e.Offset, e.Offset+e.Length
		for j < len(b) && b[j].Offset+b[j].Length <= pos {
			j++
		}
		for k := j; k < len(b) && b[k].Offset < end; k++ {
			if b[k].Offset > pos {
				out = append(out, transfer.Extent{Offset: pos, Length: b[k].Offset - pos})
			}
			if e := b[k].Offset + b[k].Length; e > pos {
				pos = e
			}
		}
		if pos < end {
			out = append(out, transfer.Extent{Offset: pos, Length: end - pos})
		}
	}
	return out
}
