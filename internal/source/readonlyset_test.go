package source

import (
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// A set that nobody writes into is used when Windows says of every shadow copy
// that it is one; else the set is made as always, and the record says why.
func TestReadOnlySet(t *testing.T) {
	all := func(string) bool { return true }
	ntds := func(state int) []VSSWriter {
		return []VSSWriter{{Name: "System Writer", State: 1}, {Name: "NTDS", State: state}}
	}
	usual := fakeSession{before: prepWriters, after: okWriters}
	for _, c := range []struct {
		name  string
		first fakeSession
		why   string // "": it is used
	}{
		{"as asked for", fakeSession{before: prepWriters, after: okWriters, readOnly: all}, ""},
		{"a writer that could not recover in it", fakeSession{before: ntds(1), after: ntds(writerFailedPostSnapshot), readOnly: all, recovers: []recovering{{Writer: "NTDS"}}}, ""},
		{"one that can be written into", fakeSession{before: prepWriters, after: okWriters, readOnly: func(v string) bool { return !strings.Contains(v, "{d}") }}, "D: can be written into"},
		{"not known to this Windows", fakeSession{openErr: errors.New("the kind of shadow copy was not accepted")}, "not accepted"},
		{"not made", fakeSession{before: prepWriters, doErr: errors.New("0x8004230F")}, "0x8004230F"},
		{"a writer that failed", fakeSession{before: prepWriters, after: sqlFailed, readOnly: all}, "SqlServerWriter"},
	} {
		ro := &fakeVSS{t: t, plans: []fakeSession{c.first}}
		as := &fakeVSS{t: t, plans: []fakeSession{usual}}
		set := readOnlySet(ro.opener, as.opener, threeVols, quick())
		said := strings.Join(set.lines, "\n")
		if set.note.Mode != ShadowWriters || len(set.ids()) != 3 || set.warn || len(set.note.Failed) != 0 {
			t.Fatalf("%s: %+v\n%s", c.name, set.note, said)
		}
		if used := as.open == 0; used != (c.why == "") || set.writtenInto() == used || set.readOnly != used {
			t.Fatalf("%s: used %v, taken for written into %v", c.name, used, set.writtenInto())
		}
		if c.why == "" {
			if !strings.HasPrefix(said, "one shadow copy set of 3 volumes") || !strings.Contains(said, "nothing is read again for that") {
				t.Fatalf("%s: %s", c.name, said)
			}
			continue
		}
		if !strings.Contains(set.lines[len(set.lines)-1], c.why) || !strings.Contains(calls(ro), "1:close") && c.first.openErr == nil {
			t.Fatalf("%s: %s\n%s", c.name, said, calls(ro))
		}
		if strings.Contains(calls(ro), "1:do") && c.first.doErr == nil && !strings.Contains(calls(ro), "1:delete") {
			t.Fatalf("%s: a set is left behind: %s", c.name, calls(ro))
		}
	}
	// Without the switch what Windows says of a shadow copy changes nothing.
	if set := makeShadowSet((&fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, readOnly: all}}}).opener, threeVols, "", quick()); !set.writtenInto() {
		t.Fatal("a set made as always is taken for one that nobody writes into")
	}
}

// Sets of both kinds after each other, writers that write into the shadow copy
// wherever they can, files that move, copies that break off: what a copy reads
// (the record of writes, what the copy before did not rely on it for, and
// where the writers write, unless nobody could) leaves the new VM with exactly
// what that copy's shadow copy holds.
func TestNothingIsMissedWhoeverWritesIntoTheShadowCopy(t *testing.T) {
	const places = 200
	blind := 0 // differences there would be if every set were taken for one that nobody writes into
	for seed := int64(0); seed < 400; seed++ {
		r := rand.New(rand.NewSource(seed))
		disk, vm, h := make([]byte, places), make([]byte, places), &freeHist{}
		stores := []transfer.Extent{{Offset: 10, Length: 20}, {Offset: 90, Length: 5}}
		last, since := "", map[int]bool{} // the last copy that ended, and what was written since its cut
		var cut map[int]bool
		write := func(n int) {
			for ; n > 0; n-- {
				p := r.Intn(places)
				disk[p] = byte(1 + r.Intn(255))
				since[p] = true
				if cut != nil {
					cut[p] = true
				}
			}
		}
		for n := 1; n <= 9; n++ {
			write(r.Intn(30))
			if r.Intn(4) == 0 { // a store is made anew at another place
				stores[r.Intn(2)].Offset = int64(r.Intn(places - 20))
			}
			token := fmt.Sprint(n)
			cut = map[int]bool{}
			write(r.Intn(5))
			keeps := r.Intn(3) > 0 // whether Windows does as asked
			ro := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, readOnly: func(string) bool { return keeps }}}}
			as := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters}}}
			var set *shadowSet
			if r.Intn(2) == 0 {
				set = readOnlySet(ro.opener, as.opener, threeVols, quick())
			} else {
				set = makeShadowSet(as.opener, threeVols, "", quick())
			}
			shadow := append([]byte(nil), disk...)
			var unstable []transfer.Extent
			at := mergeExtents(append([]transfer.Extent(nil), stores...))
			if as.open > 0 { // the set in use is one that can be written into
				for i := r.Intn(12); i > 0; i-- {
					s := stores[r.Intn(2)]
					shadow[s.Offset+int64(r.Intn(int(s.Length)))] = byte(1 + r.Intn(255))
				}
			}
			if set.writtenInto() {
				unstable = at
			}
			h.add(token, unstable)
			read := make([]bool, places)
			if last == "" {
				for p := range read {
					read[p] = true
				}
			} else {
				used, ok := h.usedSince(last, token, nil)
				if !ok {
					t.Fatalf("seed %d copy %d: the copy before is not remembered", seed, n)
				}
				for p := range read {
					read[p] = since[p] || inExtents(used, p) || inExtents(unstable, p)
					if !since[p] && vm[p] != shadow[p] {
						blind++
					}
				}
			}
			write(r.Intn(10)) // while the copy runs
			end := places
			if r.Intn(4) == 0 {
				end = r.Intn(places)
			}
			for p := 0; p < end; p++ {
				if read[p] {
					vm[p] = shadow[p]
				}
			}
			if end < places {
				cut = nil
				continue // broken off: the next one asks from the same copy
			}
			last, since, cut = token, cut, nil
			for p := range vm {
				if vm[p] != shadow[p] {
					t.Fatalf("seed %d copy %d (read-only %v): place %d is not as on the shadow copy", seed, n, set.readOnly, p)
				}
			}
		}
	}
	if blind == 0 {
		t.Fatal("the model has no write into a shadow copy that the record does not know: it proves nothing")
	}
}
