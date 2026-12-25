package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const roundMiB = int64(1) << 20

// roundsRig: a machine of 2 TiB that is read at 95 MiB/s and whose copy of
// six hours, its first, ended five minutes ago (the workloads review,
// 2026-12-24).
func roundsRig(t *testing.T, interval int) (*Manager, *Job, *Node) {
	m, j, src := lateRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.Waves, "w")
	j.CutoverPlan, j.IntervalMin = nil, interval
	took := 2 * 1024 * 1024 / 95 * time.Second // 2 TiB at 95 MiB/s: 6.1 h
	j.Passes = []Pass{{OK: true, Start: time.Now().Add(-5*time.Minute - took), Seconds: took.Seconds(), Compared: 2 << 40, Changed: 2 << 40, CompareAll: true}}
	return m, j, src
}

// round ends the running copy of j as one that took as long as it takes to
// bring over what a machine writing rate MiB/s wrote since the copy before,
// at 95 MiB/s, and open seconds to open and close the source. m.mu held.
func round(t *testing.T, m *Manager, j *Job, rate, open float64) time.Duration {
	t.Helper()
	if j.State != "syncing" {
		t.Fatalf("no copy runs: %s %s", j.State, j.Detail)
	}
	n := len(j.Passes)
	written := int64(rate * j.Passes[n-1].Start.Sub(j.Passes[n-2].Start).Seconds() * float64(roundMiB))
	took := time.Duration((float64(written)/float64(95*roundMiB) + open) * float64(time.Second))
	later(m, j, took)
	blocks := written / roundMiB
	m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 2 << 40, Blocks: 2 << 20, Written: blocks, NotRead: 2<<20 - blocks, SentBytes: written}}}, "")
	return took
}

// The final copy brings over what was written since the START of the copy
// before it, with the source paused or off: rounds before it, while the
// source serves, until about half a minute is left.
func TestRoundsBeforeTheFinalCopy(t *testing.T) {
	for _, c := range []struct {
		name       string
		rate, open float64
		rounds     int
		last       time.Duration // the last round took at most this
		log        string
	}{
		{"10 MiB/s", 10, 5, 2, 5 * time.Minute, "round 2 before the final copy"},
		{"2 MiB/s, a minute to open the source", 2, 60, 1, 9 * time.Minute, ""},
		{"nothing written, a minute to open the source", 0, 60, 1, 2 * time.Minute, ""},
		{"writes nearly as fast as it is read", 80, 5, 1, 6 * time.Hour, "Another round would not make the final copy shorter"},
		{"writes half as fast as it is read", 47, 5, 5, 20 * time.Minute, "round 5 before the final copy"},
	} {
		m, j, src := roundsRig(t, 0)
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(c.name, err)
		}
		m.mu.Lock()
		j.CutoverUntil = nil // its time limit has its own test
		rounds, last := 0, time.Duration(0)
		for j.State == "syncing" && rounds < 9 {
			if finalOrders(src) != 0 {
				t.Fatalf("%s: the final copy was ordered before a round ended", c.name)
			}
			last = round(t, m, j, c.rate, c.open)
			rounds++
		}
		if rounds != c.rounds || last > c.last || j.State != "cutover" || finalOrders(src) != 1 {
			t.Errorf("%s: %d rounds, the last took %s, then %s with %d final copies", c.name, rounds, last, j.State, finalOrders(src))
		}
		if !strings.Contains(logOf(j), c.log) {
			t.Errorf("%s: the record does not say %q:\n%s", c.name, c.log, logOf(j))
		}
		m.mu.Unlock()
	}
}

// A copy of a few minutes that ended just now and left little: no round. One
// that left more than half a minute, by what the copies so far say: a round.
func TestRoundOnlyWhereItPays(t *testing.T) {
	short := func(ago time.Duration, rate float64) []Pass {
		// Copied every 30 minutes, the last time ago.
		w := int64(rate * 1800 * float64(roundMiB))
		p := Pass{OK: true, Seconds: float64(w) / float64(95*roundMiB), Written: w, NotRead: 1 << 40, Changed: w}
		a, b := p, p
		a.Start, b.Start = time.Now().Add(-ago-30*time.Minute), time.Now().Add(-ago)
		return []Pass{a, b}
	}
	for _, c := range []struct {
		name   string
		passes []Pass
		round  bool
	}{
		{"begun 9 min ago, 10 MiB/s: 57 s to bring over", short(9*time.Minute, 10), true},
		{"begun 9 min ago, 2 MiB/s: 11 s", short(9*time.Minute, 2), false},
		{"begun 9 min ago, 80 MiB/s: a round would leave as much", short(9*time.Minute, 80), false},
		{"begun 11 min ago, 2 MiB/s", short(11*time.Minute, 2), true},
		{"the first copy, begun 9 min ago", short(9*time.Minute, 2)[1:], false},
		{"the first copy, begun 11 min ago and ended now", []Pass{{OK: true, Start: time.Now().Add(-11 * time.Minute), Seconds: 660, Changed: 60 << 30}}, true},
	} {
		m, j, _ := roundsRig(t, 0)
		m.mu.Lock()
		j.Passes = c.passes
		if got := m.cutoverCheckOf(j).Steps; (len(got) == 2) != c.round {
			t.Errorf("%s: steps %v", c.name, got)
		}
		m.mu.Unlock()
	}
}

// A round that cannot end while the final copy may still start by itself is
// not made: the final copy starts now, and the cutover is not lost for it.
func TestRoundsStayInsideTheTimeOfTheCutover(t *testing.T) {
	for _, left := range []time.Duration{20 * time.Minute, 2 * time.Minute} {
		m, j, src := roundsRig(t, 0)
		if err := m.Action("j1", "cutover", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		first := 6*time.Hour + 13*time.Minute
		first = first * 10 / 95 // about 39 minutes
		until := time.Now().Add(first + left)
		j.CutoverUntil = &until
		round(t, m, j, 10, 5)
		if again := j.State == "syncing"; again != (left > 10*time.Minute) || again == (finalOrders(src) == 1) || j.PlanMissed != nil {
			t.Errorf("%s left for a round of 4 minutes: %s, %d final copies, missed %+v", left, j.State, finalOrders(src), j.PlanMissed)
		}
		m.mu.Unlock()
	}
}

// After a long copy the next scheduled one brings over the writes of hours: it
// does not wait as long as the copy took. A source that is read in full each
// time still gets that rest, and one whose copies do not get shorter as well.
func TestNoLongRestWhenTheNextCopyIsShort(t *testing.T) {
	m, j, _ := roundsRig(t, 30)
	m.mu.Lock()
	defer m.mu.Unlock()
	next := func(took time.Duration, before []Pass, memo *transfer.PassMemo) time.Duration {
		j.State, j.Memo = "syncing", nil
		j.Passes = append(append([]Pass{}, before...), Pass{Start: time.Now().Add(-took)})
		m.passDone(j, &transfer.SendResult{Memo: memo}, "")
		return time.Until(j.NextSync).Round(time.Minute)
	}
	tracked := j.Memo
	quiet := &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}}
	if w := next(6*time.Hour, nil, tracked); w != 0 {
		t.Errorf("after a first copy of 6 h, the next in %s", w)
	}
	said := false
	for _, e := range m.tr.Recent(20) {
		said = said || strings.HasPrefix(e.Msg, "the next scheduled copy starts now and not in 30 min")
	}
	if !said {
		t.Error("the record does not say why")
	}
	if w := next(2*time.Minute, nil, tracked); w != 30*time.Minute {
		t.Errorf("after a copy of 2 min, the next in %s", w)
	}
	if w := next(6*time.Hour, nil, nil); w != 6*time.Hour {
		t.Errorf("a source that is read in full: the next in %s", w)
	}
	if w := next(6*time.Hour, nil, quiet); w != 6*time.Hour {
		t.Errorf("a source that only says whether it was written to: the next in %s", w)
	}
	if w := next(50*time.Minute, []Pass{{OK: true, Start: time.Now().Add(-110 * time.Minute), Seconds: 3600}}, tracked); w != 50*time.Minute {
		t.Errorf("its copies take as long as what they bring over took to be written: the next in %s", w)
	}
}

// A cutover of a machine that was never copied: its first copy comes before the final
// one while the source is at work, or it would be paused or off for all of it. Where
// nothing serves there is nothing to spare, and one copy is enough.
func TestTheFirstCopyComesBeforeACutover(t *testing.T) {
	for name, c := range map[string]struct {
		set   func(m *Manager, j *Job, src *Node)
		first bool
	}{
		"a running machine": {func(*Manager, *Job, *Node) {}, true},
		"its copies only broke off": {func(_ *Manager, j *Job, _ *Node) {
			j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Error: "the connection broke"}}
		}, true},
		"it is off":                   {func(m *Manager, _ *Job, src *Node) { m.notePower(src, true, time.Now()) }, false},
		"started from the boot image": {func(_ *Manager, _ *Job, src *Node) { src.Machine.BootImage = true }, false},
		"a disk image file":           {func(_ *Manager, _ *Job, src *Node) { src.Machine.Platform = "image" }, false},
		"switched off for it":         {func(_ *Manager, j *Job, _ *Node) { j.Params["catch_up"] = "off" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			m, j, src := roundsRig(t, 0)
			m.mu.Lock()
			j.State, j.Passes, j.Memo = "ready", nil, nil
			c.set(m, j, src)
			steps := strings.Join(m.cutoverCheckOf(j).Steps, ",")
			m.mu.Unlock()
			if err := m.Action("j1", "cutover", ""); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			defer m.mu.Unlock()
			if want := map[bool]string{true: "first,final", false: "final"}[c.first]; steps != want {
				t.Errorf("the page says %q, not %q", steps, want)
			}
			if !c.first {
				if j.State != "cutover" || finalOrders(src) != 1 {
					t.Fatalf("no final copy at once: %s %q", j.State, j.Detail)
				}
				return
			}
			if j.State != "syncing" || !j.ThenCutover || finalOrders(src) != 0 || !strings.Contains(logOf(j), "the first one is made now, and the machine keeps running") {
				t.Fatalf("no first copy: %s %q, then a cutover: %v\n%s", j.State, j.Detail, j.ThenCutover, logOf(j))
			}
			later(m, j, time.Hour)
			m.passDone(j, &transfer.SendResult{Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{2 << 40}, Changes: []string{"52 aa/7"}},
				Disks: []transfer.DiskStats{{Size: 2 << 40, Blocks: 2 << 20, Written: 2 << 20, SentBytes: 2 << 40}}}, "")
			for i := 0; j.State == "syncing" && i < roundsMax; i++ {
				later(m, j, time.Second)
				m.passDone(j, &transfer.SendResult{Memo: j.Memo, Disks: []transfer.DiskStats{{Size: 2 << 40, Blocks: 2 << 20, NotRead: 2 << 20}}}, "")
			}
			if j.State != "cutover" || finalOrders(src) != 1 {
				t.Fatalf("the final copy did not follow: %s %q\n%s", j.State, j.Detail, logOf(j))
			}
		})
	}
}
