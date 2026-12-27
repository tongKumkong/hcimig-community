package source

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// A volume that Linux has written to: its journal is empty, and its structures have the
// numbers from before.
func TestJournalMark(t *testing.T) {
	for seed := int64(0); seed < 60; seed++ {
		r := rand.New(rand.NewSource(seed))
		d := &openDisk{madeDisk: &madeDisk{t: t, name: "disk", size: 24 * mib, page: map[int64][]byte{}}}
		v := newMadeNTFS(d.madeDisk, r, 0, 20*mib)
		v.work()
		copy(v.shown, v.used)
		v.store()
		highest := uint64(0)
		number := func(rec int64, n uint64) {
			b := make([]byte, 8)
			put64(b, n)
			v.put(v.mft, rec*v.rec+8, b)
			if rec < 4 {
				v.put(v.mirror, rec*v.rec+8, b)
			}
		}
		for _, rec := range []int64{0, 1, 2, 3, 5, 6, 40, 41} {
			n := uint64(r.Int63n(1 << uint(20+r.Intn(30))))
			if number(rec, n); n > highest {
				highest = n
			}
		}
		// A file record that was written in part only says nothing.
		torn := fileRecord(int(v.rec), true, resAttr(attrFileName, "", make([]byte, 66)))
		torn[510]++
		v.put(v.mft, 45*v.rec, torn)
		number(45, 1<<59)
		if line, err := MarkJournal(d, 20*mib); err != nil || line != "nothing to do: the journal is not empty" || d.wrote != 0 {
			t.Fatalf("seed %d, a journal in use: %q, %v, %d bytes written", seed, line, err, d.wrote)
		}
		length := v.needs(64<<10) * v.cs
		v.put(v.log, 0, bytes.Repeat([]byte{0xFF}, int(length)))
		highest += uint64(length) >> 3
		want := *v
		want.d = d.copied()
		want.put(want.log, 0, append(journalMark(highest, length), journalMark(highest, length)...))
		line, err := MarkJournal(d, 20*mib)
		if err != nil || line != fmt.Sprintf("marked: Windows counts its changes on from %x", highest) || !d.same(want.d) {
			t.Fatalf("seed %d: %q, %v, not from %x; the disk is as it should be: %v", seed, line, err, highest, d.same(want.d))
		}
		d.wrote = 0
		if line, err := MarkJournal(d, 20*mib); err != nil || !strings.HasPrefix(line, "nothing to do") || d.wrote != 0 {
			t.Fatalf("seed %d, the second time: %q, %v", seed, line, err)
		}
	}
}

func TestJournalMarkRefuses(t *testing.T) {
	d := &openDisk{madeDisk: &madeDisk{t: t, name: "disk", size: 24 * mib, page: map[int64][]byte{}}}
	if line, err := MarkJournal(d, 20*mib); err != nil || line != "none" {
		t.Errorf("no NTFS: %q, %v", line, err)
	}
	v := newMadeNTFS(d.madeDisk, rand.New(rand.NewSource(1)), 0, 20*mib)
	v.store()
	v.put(v.log, 0, bytes.Repeat([]byte{0xFF}, 64<<10))
	if line, err := MarkJournal(d, 20*mib); err != nil || line != "nothing to do: nothing on the volume has a number yet" || d.wrote != 0 {
		t.Errorf("no number anywhere: %q, %v", line, err)
	}
	b := make([]byte, 8)
	put64(b, 1<<61)
	v.put(v.mft, 40*v.rec+8, b)
	if line, err := MarkJournal(d, 20*mib); err == nil || !strings.Contains(err.Error(), "make no sense (2000000000000000)") || d.wrote != 0 {
		t.Errorf("a number that no volume reaches: %q, %v", line, err)
	}
}

// The page that a Server 2008 R2 and a Server 2025 took on the lab, 2026-12-26: both went
// on above its number. A change of it has to be tried on a Windows again.
func TestJournalMarkIsTheOneThatWindowsTook(t *testing.T) {
	p := journalMark(0x1b776cf, 2<<20)
	got := fmt.Sprintf("%x", p[:144])
	want := "43484b441e000900cf76b701000000000010000000100000300001000100" + "0100" + strings.Repeat("0", 32) +
		"cf76b70100000000" + "01000000ffff0100" + "2d000000e0004000" + "0000200000000000" + "0000000030004000" + "cf76b701" + "00000000" + strings.Repeat("0", 32) +
		strings.Repeat("0", 32) + "ffffffff" + strings.Repeat("0", 24)
	if got != want {
		t.Errorf("the page is\n%s, not\n%s", got, want)
	}
	for i, c := range p[144:] {
		if at := 144 + i; at%512 >= 510 {
			if c != map[int]byte{510: 1, 511: 0}[at%512] {
				t.Errorf("byte %d of the page is %x", at, c)
			}
		} else if c != 0 {
			t.Errorf("byte %d of the page is %x", at, c)
		}
	}
}
