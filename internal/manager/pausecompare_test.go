package manager

import (
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// M3, the lab, release 143: a compare of every block (after a reimage: the
// new VM's record of its disks was gone) was paused by a pace try with
// "this one waits its turn and goes on from the blocks already copied",
// and its next pass compared all 60 GiB again. A paused compare keeps
// nothing of what it compared: the record says so. A copy that goes by the
// record keeps the old words.
func TestPausedCompareSaysItComparesAgain(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 3
	pause := func(j *Job) {
		t.Helper()
		j.pacePaused = "with 2 copies at once host esx01 answered 7.1 times slower than with one"
		if err := m.stopPass(j, false); err != nil {
			t.Fatal(err)
		}
		m.passStopped(j, true, "")
	}

	cmp := w.job("cmp", "esx01") // no record of the last good copy: compares everything
	cmp.Passes = []Pass{{OK: true}}
	w.start(cmp)
	if p := cmp.Passes[len(cmp.Passes)-1]; !p.CompareAll {
		t.Fatalf("a pass without a record compares everything: %+v", p)
	}
	pause(cmp)
	if l := logOf(cmp); !strings.Contains(l, "this one waits its turn and compares every block again when it goes on") || strings.Contains(l, "goes on from the blocks already copied") ||
		!strings.Contains(cmp.Detail, "compares every block again") {
		t.Fatalf("paused compare: %q\n%s", cmp.Detail, l)
	}

	rec := w.job("rec", "esx01") // goes by the record of its last good copy
	rec.Passes = []Pass{{OK: true}}
	rec.Memo = &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: []string{"a"}, Sizes: []int64{1 << 30}, Changes: []string{"52 1"}}
	w.start(rec)
	if p := rec.Passes[len(rec.Passes)-1]; p.CompareAll {
		t.Fatalf("a pass with a record does not compare everything: %+v", p)
	}
	pause(rec)
	if l := logOf(rec); !strings.Contains(l, "this one waits its turn and goes on from the blocks already copied") || strings.Contains(l, "compares every block again") {
		t.Fatalf("paused copy with a record:\n%s", l)
	}

	// Q1, release 145: a reader that keeps what a paused compare compared
	// (KnowsGoOn): the record says the next pass goes on from it where the
	// source has provably not changed, and compares again elsewhere.
	cmp2 := w.job("cmp2", "esx01")
	cmp2.Passes = []Pass{{OK: true}}
	n := m.Nodes[cmp2.SourceNode]
	if n == nil {
		t.Fatal("no reader node")
	}
	n.Knows = append(n.Knows, KnowsGoOn)
	w.start(cmp2)
	pause(cmp2)
	if l := logOf(cmp2); !strings.Contains(l, "this one waits its turn and goes on from what it compared where the source has provably not changed since") ||
		!strings.Contains(l, "otherwise it compares every block again") || !strings.Contains(cmp2.Detail, "goes on from what it compared") {
		t.Fatalf("paused compare, reader that keeps it: %q\n%s", cmp2.Detail, l)
	}
}
