package source

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// modelVolume is a volume at work, a byte for a cluster: files come and go
// while a copy reads, some take clusters without writing them.
type modelVolume struct {
	r     *rand.Rand
	data  []byte
	used  []bool
	wrote map[int]bool // the record of writes since the last cut
	// With these two set: what is not on the disk yet, and the page file.
	cached map[int]byte
	page   map[int]bool
}

func (m *modelVolume) work(n int) {
	for ; n > 0; n-- {
		c := m.r.Intn(len(m.data))
		if m.page != nil && m.r.Intn(6) == 0 {
			m.pageOrCache(c)
			continue
		}
		delete(m.cached, c)
		delete(m.page, c)
		switch {
		case m.used[c] && m.r.Intn(3) == 0:
			m.used[c] = false // deleted: nothing is written there
		case !m.used[c] && m.r.Intn(4) == 0:
			m.used[c] = true // taken without a write
		default:
			m.used[c], m.data[c], m.wrote[c] = true, byte(1+m.r.Intn(255)), true
		}
	}
}

// pageOrCache: cluster c is written to later, or gets to the page file, or
// what is in memory gets to the disk.
func (m *modelVolume) pageOrCache(c int) {
	switch m.r.Intn(3) {
	case 0:
		if !m.page[c] {
			m.used[c], m.cached[c] = true, byte(1+m.r.Intn(255))
		}
	case 1:
		if !m.used[c] {
			m.used[c], m.page[c] = true, true
		}
	default:
		for k := range m.data {
			at := (c + k) % len(m.data)
			if b, ok := m.cached[at]; ok {
				m.data[at], m.wrote[at] = b, true
				delete(m.cached, at)
				return
			}
		}
	}
}

func (m *modelVolume) free() (ext []transfer.Extent) {
	for c, u := range m.used {
		if !u {
			ext = append(ext, transfer.Extent{Offset: int64(c), Length: 1})
		}
	}
	return mergeExtents(ext)
}

func inExtents(ext []transfer.Extent, c int) bool {
	for _, e := range ext {
		if e.Offset <= int64(c) && int64(c) < e.Offset+e.Length {
			return true
		}
	}
	return false
}

func TestNothingIsMissingAfterCopiesThatLeftOutLiveFreeSpace(t *testing.T) {
	for seed := int64(0); seed < 300; seed++ {
		m := &modelVolume{r: rand.New(rand.NewSource(seed)), data: make([]byte, 400), used: make([]bool, 400), wrote: map[int]bool{}}
		m.work(500)
		vm, h := make([]byte, len(m.data)), &freeHist{}
		copies := 2 + m.r.Intn(4)
		skipped, read := 0, 0
		for n := 1; n <= copies; n++ {
			final := n == copies
			byRecord := n > 1 && m.r.Intn(4) > 0 // else the record was lost
			// The cut, then the look, with work between and after.
			since := m.wrote
			m.wrote = map[int]bool{}
			if !final {
				m.work(3)
			}
			live := m.free()
			tok, before := fmt.Sprint(n), fmt.Sprint(n-1)
			want := []transfer.Extent{{Offset: 0, Length: int64(len(m.data))}}
			if byRecord {
				for c := range m.wrote {
					since[c] = true
				}
				want = nil
				for c := range since {
					want = append(want, transfer.Extent{Offset: int64(c), Length: 1})
				}
				used, ok := h.usedSince(before, tok, unreadAreas(nil, live))
				if !ok {
					t.Fatal("the copy before is not remembered")
				}
				want = mergeExtents(append(want, used...))
			}
			h.add(tok, unreadAreas(nil, live))
			out := leftOut(nil, live, final)
			if final && len(out) != 0 {
				t.Fatal("the final copy leaves out what a running volume called free")
			}
			for c := range vm {
				if !final && m.r.Intn(8) == 0 {
					m.work(1)
				}
				switch {
				case !inExtents(want, c):
				case inExtents(out, c):
					skipped++
				default:
					vm[c] = m.data[c]
					read++
				}
			}
		}
		for c := range vm {
			if m.used[c] && vm[c] != m.data[c] {
				t.Fatalf("seed %d, %d copies: cluster %d holds %d on the new VM, %d on the source", seed, copies, c, vm[c], m.data[c])
			}
		}
		if skipped == 0 {
			t.Fatalf("seed %d: nothing was left out (%d read)", seed, read)
		}
	}
}

// A file server that got a shadow copy for the copy before and none for this
// one: 6 TiB of free space were read again, because nothing said that they were
// free still.
func TestOldFreeSpaceIsNotReadAgainWithoutAShadowCopy(t *testing.T) {
	const tib = int64(1) << 40
	h := &freeHist{}
	h.add("p1", []transfer.Extent{{Offset: 2 * tib, Length: 6 * tib}}) // as its shadow copy said
	now := []transfer.Extent{{Offset: 2*tib + 1<<30, Length: 6*tib - 1<<30}}
	used, ok := h.usedSince("p1", "p2", unreadAreas(nil, now))
	if !ok || len(used) != 1 || used[0].Length != 1<<30 {
		t.Errorf("read again: %v %v", used, ok)
	}
	vf := &volumeFree{ClusterSize: 4096, Clusters: 1000, FreeClusters: 600, FreeBytes: 600 * 4096}
	if l := liveFreeLine("E:", 1000*4096, vf, nil, true); !strings.Contains(l, "only if this final copy compares everything") {
		t.Error(l)
	}
	if l := liveFreeLine("E:", 1000*4096, vf, nil, false); !strings.Contains(l, "is not read") || !strings.Contains(l, "1.6 MiB in use") {
		t.Error(l)
	}
	if l := liveFreeLine("E:", 1000*4096, nil, fmt.Errorf("access denied"), false); !strings.Contains(l, "read whole, free space included (access denied)") {
		t.Error(l)
	}
}
