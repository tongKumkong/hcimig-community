package manager

import (
	"testing"
	"time"

	"hcimig/internal/trace"
)

// What a machine writes after it was set back to a snapshot has numbers that are known
// already. It is told from a line sent again by its time (the lab, 2026-12-25: the
// moment of a final copy was among 218 lines that were acknowledged and thrown away, and the page
// did not say that 851 confirmed lines were missing on the new VM).
func TestLinesOfAMachineThatWasSetBackAreKept(t *testing.T) {
	s, err := newLogStore(t.TempDir(), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	lines := func(from, to int, at time.Time) (l []*trace.Event) {
		for i := from; i <= to; i++ {
			l = append(l, &trace.Event{Seq: uint64(i), T: at.Add(time.Duration(i) * time.Second), Msg: "x"})
		}
		return l
	}
	for _, c := range []struct {
		what   string
		node   string
		lines  []*trace.Event
		stored int
		acked  uint64
	}{
		{"new lines", "a", lines(1, 100, at), 100, 100},
		{"sent again, the answer was lost", "a", lines(90, 100, at), 0, 100},
		{"a part of them new", "a", lines(95, 110, at), 10, 110},
		{"set back: some from before the snapshot, then new ones", "a", append(lines(35, 40, at), lines(41, 60, at.Add(time.Hour))...), 20, 60},
		{"sent again", "a", lines(41, 60, at.Add(time.Hour)), 0, 60},
		{"it goes on", "a", lines(61, 120, at.Add(time.Hour)), 60, 120},
		{"a clone of the machine: the same stream", "b", lines(41, 45, at), 5, 45},
		{"the clock was set back meanwhile", "a", lines(121, 130, at), 10, 130},
		{"sent again after that", "a", lines(115, 130, at), 0, 130},
	} {
		got, acked := s.dedupe(c.node, "stream", c.lines)
		if len(got) != c.stored || acked != c.acked {
			t.Errorf("%s: %d stored, acknowledged %d; want %d, %d", c.what, len(got), acked, c.stored, c.acked)
		}
	}
}
