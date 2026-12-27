package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A copy could not remove its snapshot from the source VM: the job says so,
// the reader is told to try again, less and less often, a person is told when
// that does not help, and all of it ends when the snapshot is gone.
func TestWhatACopyLeftOnTheSourceIsTriedAgain(t *testing.T) {
	m, j, src, clk := retryRig(t)
	m.ntf.mu.Lock()
	m.ntf.running = true
	m.ntf.mu.Unlock()
	left := []inventory.Left{{Kind: "snapshot", Name: "hcimig-m0a0a0a0a-20260101T000000Z"}}
	m.mu.Lock()
	src.Knows = []string{KnowsTidySource}
	m.mu.Unlock()
	startFor(t, m, j, false)
	pass := lastCmd(m, src).Pass
	pollAs(t, m, src, "", nil)
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Error: "the disk could not be read", SourceLeft: &LeftWord{Left: left, Why: "another task is in progress"}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	l := j.SourceLeft
	m.mu.Unlock()
	if l == nil || l.Names != "snapshot hcimig-m0a0a0a0a-20260101T000000Z" || l.Why != "another task is in progress" {
		t.Fatalf("the job keeps %+v", l)
	}
	// round lets time pass, and gives the orders to tidy that went out.
	round := func(d time.Duration) (orders int) {
		clk.add(d)
		m.mu.Lock()
		defer m.mu.Unlock()
		j.State, j.RetryAt = "ready", nil
		src.LastSeen = time.Now()
		m.srcLeftTick()
		m.srcLeftTick() // one order at a time
		q := m.takeOrders(src, m.orderNo)
		src.given = nil // its next poll says that it has them
		for _, c := range q {
			if c.Cmd == CmdTidySource {
				if orders++; len(c.Left) != 1 || c.Left[0] != left[0] || c.Job != j.ID {
					t.Errorf("the order: %+v", c)
				}
			}
		}
		return orders
	}
	answer := func(left []inventory.Left) {
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, SourceLeft: &LeftWord{Left: left, Why: "another task is in progress", Asked: true}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := round(time.Minute); n != 0 {
		t.Errorf("%d orders after a minute", n)
	}
	for i, wait := range leftWaits[:leftTold] {
		if n := round(wait); n != 1 {
			t.Fatalf("try %d: %d orders after %s", i+1, n, wait)
		}
		if n := round(time.Minute); n != 0 {
			t.Errorf("try %d: ordered again before the answer", i+1)
		}
		answer(left)
	}
	told := func() (s string) {
		m.ntf.mu.Lock()
		defer m.ntf.mu.Unlock()
		for _, ev := range m.ntf.queue {
			s += ev.Kind + " "
		}
		return s
	}
	if n := strings.Count(told(), "source.left"); n != 1 {
		t.Errorf("a person was told %d times", n)
	}
	// Restarted, the reader has no order any more: it gets it again.
	if n := round(leftWaits[leftTold]); n != 1 {
		t.Errorf("%d orders", n)
	}
	m.mu.Lock()
	m.readerEnrolled(src, "192.0.2.1", false)
	m.mu.Unlock()
	if n := round(time.Second); n != 1 {
		t.Errorf("after the reader's restart %d orders", n)
	}
	answer(nil)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.SourceLeft != nil {
		t.Errorf("it is gone, and the job still says %+v", j.SourceLeft)
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "is no longer on the source VM") {
		t.Error("the record does not say that it is gone")
	}
}

// The platform did not say that the snapshot is gone, and does not show it: nobody
// is told, and the reader looks for it twice more. One that came back and stays is
// then what a copy left.
func TestTheSourceIsLookedAtOnceMore(t *testing.T) {
	for _, back := range []bool{false, true} {
		m, j, src, clk := retryRig(t)
		m.mu.Lock()
		src.Knows = []string{KnowsTidySource}
		m.mu.Unlock()
		startFor(t, m, j, false)
		pass := lastCmd(m, src).Pass
		pollAs(t, m, src, "", nil)
		again := []inventory.Left{{Kind: "snapshot", Name: "hcimig-1", ID: "s1"}}
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Error: "the disk could not be read", SourceLeft: &LeftWord{Again: again}}); err != nil {
			t.Fatal(err)
		}
		round := func(d time.Duration) (orders int) {
			clk.add(d)
			m.mu.Lock()
			defer m.mu.Unlock()
			if j.SourceLeft != nil {
				t.Errorf("shown as left: %+v", j.SourceLeft)
			}
			j.State, j.RetryAt = "ready", nil
			src.LastSeen = time.Now()
			m.srcLeftTick()
			m.srcLeftTick()
			q := m.takeOrders(src, m.orderNo)
			src.given = nil
			for _, c := range q {
				if c.Cmd == CmdTidySource {
					if orders++; len(c.Left) != 1 || c.Left[0] != again[0] || c.Job != j.ID {
						t.Errorf("the order: %+v", c)
					}
				}
			}
			return orders
		}
		answer := func(left []inventory.Left) {
			if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, SourceLeft: &LeftWord{Left: left, Why: "busy", Asked: true}}); err != nil {
				t.Fatal(err)
			}
		}
		if n := round(time.Minute); n != 0 {
			t.Errorf("%d orders after a minute", n)
		}
		if n := round(leftAgain[0]); n != 1 {
			t.Fatalf("%d orders", n)
		}
		if back {
			answer(again)
			m.mu.Lock()
			if j.LeftAgain != nil || j.SourceLeft == nil || j.SourceLeft.Names != "snapshot hcimig-1" || j.SourceLeft.Why != "busy" || !strings.Contains(strings.Join(j.Log, "\n"), "did not let go") {
				t.Errorf("it came back: %+v %+v", j.LeftAgain, j.SourceLeft)
			}
			m.mu.Unlock()
			continue
		}
		answer(nil)
		if n := round(time.Minute); n != 0 {
			t.Errorf("%d orders a minute after the first look", n)
		}
		if n := round(leftAgain[1]); n != 1 {
			t.Fatalf("%d orders for the second look", n)
		}
		answer(nil)
		m.mu.Lock()
		if j.LeftAgain != nil || strings.Contains(strings.Join(j.Log, "\n"), "hcimig-1") {
			t.Errorf("after both looks: %+v\n%s", j.LeftAgain, strings.Join(j.Log, "\n"))
		}
		// No reader to look: it ends by itself.
		j.LeftAgain, src.Knows = &LeftAgain{Left: again, Next: clk.now()}, nil
		m.mu.Unlock()
		if n := round(time.Hour); n != 0 || j.LeftAgain == nil {
			t.Errorf("a reader that does not know the order: %d orders, %+v", n, j.LeftAgain)
		}
		if round(leftAgainEnds); j.LeftAgain != nil {
			t.Error("it is looked for without an end")
		}
	}
}

// Not beside a copy, not to a reader that does not know the order; a person
// can say that it is gone.
func TestWhenTheSourceIsNotTidied(t *testing.T) {
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	j.SourceLeft = &SourceLeft{Left: []inventory.Left{{Kind: "checkpoint", ID: "c1"}}, Names: "checkpoint c1", Since: clk.now()}
	m.mu.Unlock()
	if err := m.Action(j.ID, "tidy-source", ""); err == nil || !strings.Contains(err.Error(), "older than this order") {
		t.Errorf("an older reader: %v", err)
	}
	m.mu.Lock()
	src.Knows = []string{KnowsTidySource}
	m.mu.Unlock()
	startFor(t, m, j, false)
	if err := m.Action(j.ID, "tidy-source", ""); err == nil || !strings.Contains(err.Error(), "a copy") {
		t.Errorf("beside a copy: %v", err)
	}
	m.mu.Lock()
	j.State = "ready"
	m.mu.Unlock()
	if err := m.Action(j.ID, "tidy-source", ""); err != nil || lastCmd(m, src).Cmd != CmdTidySource {
		t.Errorf("a person asks: %v, %q", err, lastCmd(m, src).Cmd)
	}
	if err := m.Action(j.ID, "tidy-source", "gone"); err != nil {
		t.Error(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.SourceLeft != nil {
		t.Error("a person said that it is gone")
	}
}

// The reader of a source of which nothing is ordered after the final copy is told so,
// and then it does not wait for the end of its snapshot's removal.
func TestAFinalCopyIsOverBeforeTheRemoval(t *testing.T) {
	for name, c := range map[string]struct {
		platform, after, order string
		agent, copy, want      bool
	}{
		"it stays as it is":            {platform: "vmware", after: "keep", want: true},
		"it is shut down first":        {platform: "scp", after: "shutdown", want: true},
		"it is disconnected first":     {platform: "vmware", after: "disconnect", want: true},
		"it is shut down after":        {platform: "scp", after: "shutdown", order: "after"},
		"it is disconnected after":     {platform: "scp", after: "disconnect", order: "after"},
		"an agent, shut down after":    {after: "shutdown", agent: true},
		"a copy that is not the final": {platform: "vmware", after: "keep", copy: true},
	} {
		m, j, src, _ := retryRig(t)
		m.mu.Lock()
		if !c.agent {
			src.AgentFiles, src.Machine.Platform = nil, c.platform
		}
		j.SourceAfter, j.ShutdownSrc = c.after, c.after == "shutdown"
		if c.order != "" {
			j.Params = map[string]string{"shutdown_order": c.order}
		}
		m.mu.Unlock()
		startFor(t, m, j, !c.copy)
		if got := lastCmd(m, src); got.Cmd != "sync" || got.FreeLater != c.want {
			t.Errorf("%s: %s, free later %v", name, got.Cmd, got.FreeLater)
		}
	}
}

// What a final copy made on the source is still being removed when it is over: the job
// has it looked for as long as the reader does not say that it is through, and
// nothing of it is a warning. What stays then is what a copy left.
func TestTheRemovalGoesOnAfterTheFinalCopy(t *testing.T) {
	what := []inventory.Left{{Kind: "snapshot", Name: "hcimig-1", ID: "s1"}}
	for name, c := range map[string]struct {
		end  *LeftWord // nil: the reader's program is gone before it
		left bool
	}{
		"removed":         {end: &LeftWord{Over: true}},
		"it stays":        {end: &LeftWord{Over: true, Left: what, Why: "locked"}, left: true},
		"the reader dies": {},
	} {
		t.Run(name, func(t *testing.T) {
			m, j, src, clk := retryRig(t)
			m.mu.Lock()
			src.AgentFiles, src.Machine.Platform, src.Knows = nil, "scp", []string{KnowsTidySource}
			j.SourceAfter = "keep"
			m.mu.Unlock()
			startFor(t, m, j, true)
			pass := lastCmd(m, src).Pass
			pollAs(t, m, src, "", nil)
			if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Done: true, Error: "the disk could not be read", SourceLeft: &LeftWord{Again: what, Going: true}}); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			going, mark := reportMark(j), ""
			if !j.removing() || j.SourceLeft != nil {
				t.Fatalf("the job keeps %+v, %+v", j.LeftAgain, j.SourceLeft)
			}
			if c.end == nil {
				m.readerEnrolled(src, "192.0.2.7", false)
			}
			m.mu.Unlock()
			if c.end != nil {
				if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, SourceLeft: c.end}); err != nil {
					t.Fatal(err)
				}
			}
			clk.add(leftAgain[0])
			m.mu.Lock()
			defer m.mu.Unlock()
			if mark = reportMark(j); j.removing() || mark == going {
				t.Errorf("it still counts as going on: %+v, %s", j.LeftAgain, mark)
			}
			j.State, j.RetryAt = "ready", nil
			src.LastSeen = time.Now()
			m.srcLeftTick()
			orders := 0
			for _, o := range src.queue {
				if o.Cmd == CmdTidySource {
					orders++
				}
			}
			if (orders == 1) != (c.end == nil || c.left) || c.left != (j.SourceLeft != nil) || c.end != nil && j.LeftAgain != nil {
				t.Errorf("%d orders to look for it; kept: %+v, %+v", orders, j.LeftAgain, j.SourceLeft)
			}
			if said := strings.Contains(strings.Join(j.Log, "\n"), "hcimig-1"); said != c.left {
				t.Errorf("the record names it: %v\n%s", said, strings.Join(j.Log, "\n"))
			}
		})
	}
}
