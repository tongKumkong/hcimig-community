package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

const (
	sourceInLine = "waits: the source is not reporting in; it keeps its place in the line, and its copy starts when it is back"
	vmInLine     = "waits: the new VM is not reporting in; it keeps its place in the line, and its copy starts when it is back"
)

// A server that is restarted, or whose site has no line for a while, keeps its place in
// the line, as a PC that sleeps does: the next one goes, and its copy starts when it is
// back, a day later too. Nobody has to order it again.
func TestAServerThatIsSilentKeepsItsPlace(t *testing.T) {
	for side, says := range map[string]string{"s-": sourceInLine, "r-": vmInLine} {
		w := newPaceWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.Options.CopiesPerHost = 1
			first, next, last := w.job("first", "esx01"), w.job("next", "esx01"), w.job("last", "esx01")
			for _, j := range []*Job{first, next, last} {
				w.start(j)
			}
			n := m.Nodes[side+"next"]
			n.LastSeen = time.Now().Add(-time.Hour)
			m.queueTick()
			lines := len(next.Log)
			if next.QueuedAt == nil || next.QueuePos != 1 || next.Detail != says || last.QueuePos != 2 || !strings.HasPrefix(last.Detail, "waits its turn") {
				t.Fatalf("%s silent: in the line %v, place %d: %s; the one behind it, place %d: %s", side, next.QueuedAt, next.QueuePos, next.Detail, last.QueuePos, last.Detail)
			}
			first.State, w.now = "synced", w.now.Add(24*time.Hour)
			if m.queueTick(); last.State != "syncing" || next.State != "ready" || next.QueuedAt == nil || next.Detail != says || len(next.Log) != lines {
				t.Fatalf("%s: a place is free: the one behind it is %s, itself %s, in the line %v: %s\n%s", side, last.State, next.State, next.QueuedAt, next.Detail, logOf(next))
			}
			n.LastSeen = time.Now()
			if m.queueTick(); next.QueuePos != 1 || !strings.HasPrefix(next.Detail, "waits its turn") {
				t.Fatalf("%s: back, and no place is free: %d: %s", side, next.QueuePos, next.Detail)
			}
			next.queueKey, n.LastSeen = "", time.Now().Add(-time.Hour) // a new manager, which nobody has called yet
			if m.queueTick(); next.QueuedAt == nil || next.State != "ready" || next.Detail != says {
				t.Fatalf("%s: a new manager: %s, %v: %s", side, next.State, next.QueuedAt, next.Detail)
			}
			n.LastSeen, last.State = time.Now(), "synced"
			if m.queueTick(); next.State != "syncing" || next.QueuedAt != nil {
				t.Fatalf("%s: back, and a place is free: %s: %s", side, next.State, next.Detail)
			}
		}()
	}
}

// What keeps such a machine from being read is said, a place in the line is kept for it too,
// and what an earlier copy of it failed with stays to be read. A copy that belongs to a
// cutover keeps none: a person decides about that.
func TestWhoKeepsAPlaceInTheLine(t *testing.T) {
	const keeps = "; it keeps its place in the line, and its copy starts when it is back"
	for name, c := range map[string]struct {
		is   func(m *Manager, j *Job, src *Node)
		says string // "": the place is given up
	}{
		"the collector that reads it is silent": {func(m *Manager, j *Job, src *Node) {
			src.VMRef, src.Via, src.Conn = "vm-9", "col1", "vc-a"
			m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", password: "p", Collector: &Collector{Name: "col1", State: "ready"}}
		}, `waits: the reader of this VM runs on the collector "col1", which is not reporting in` + keeps},
		"it needs a sign-in to be read": {func(m *Manager, j *Job, src *Node) {
			src.VMRef, src.Conn = "vm-9", "vc-a"
			m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere"}
		}, "waits: this VM is not read, because hcimig has no sign-in that vc-a takes: sign in again on that connection's card; it keeps its place in the line, and its copy starts after that"},
		"hcimig starts its reader again": {func(m *Manager, j *Job, src *Node) {
			src.VMRef, src.Conn = "vm-9", "vc-a"
			m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", password: "p"}
		}, "waits: the reader of this VM is not reporting in" + keeps},
		"its last copy had failed": {func(m *Manager, j *Job, src *Node) {
			j.State, j.Detail = "failed", "disk0 could not be read"
		}, "disk0 could not be read"},
		"its cutover follows":             {func(m *Manager, j *Job, src *Node) { j.ThenCutover = true }, ""},
		"its connection is gone":          {func(m *Manager, j *Job, src *Node) { src.VMRef, src.Conn = "vm-9", "vc-a" }, ""},
		"its new VM is on its own disk":   {func(m *Manager, j *Job, src *Node) { m.Nodes["r-j"].LastSeen, j.GivenUpSwitched = src.LastSeen, true }, ""},
		"another machine claims to be it": {func(m *Manager, j *Job, src *Node) { j.Claimed = &ClaimNote{} }, ""},
	} {
		w := newPaceWorld(t)
		m := w.m
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.Options.CopiesPerHost = 1
			first, j := w.job("first", "esx01"), w.job("j", "esx01")
			w.start(first)
			w.start(j)
			src := m.Nodes["s-j"]
			src.LastSeen = time.Now().Add(-time.Hour)
			c.is(m, j, src)
			m.queueTick()
			m.queueTick()
			if got := j.QueuedAt != nil; got != (c.says != "") || got && (j.Detail != c.says || j.QueuePos != 1) {
				t.Errorf("%s: keeps its place %v, number %d: %s", name, got, j.QueuePos, j.Detail)
			}
		}()
	}
}

// Nobody waits for a machine that is away: a host is not made to take one copy more for it,
// and the disks of the copy that runs are not read fewer at once. And a person who stops that
// copy is told what it waited for, and nothing says any more that it waits.
func TestNobodyWaitsForAMachineThatIsAway(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	first, j := w.job("first", "esx01"), w.job("j", "esx01")
	w.start(first)
	w.start(j)
	if m.queueTick(); !m.standsInLine(j.queueKey) {
		t.Fatal("it waits for its host, and nothing says so")
	}
	m.Nodes["s-j"].LastSeen = time.Now().Add(-time.Hour)
	if m.queueTick(); m.standsInLine(j.queueKey) {
		t.Error("its host is asked for one more copy, for a machine that is away")
	}
	copied, cutover, why := m.dropWaiting(j)
	if copied != "the copy that waited" || cutover != "" || why != "the source is not reporting in" || j.Detail != "" || j.QueuedAt != nil {
		t.Errorf("stopped: %q, %q, it waited: %q; its line: %q", copied, cutover, why, j.Detail)
	}
}

// What a copy does after the time without copies is no different: it was told to start by
// itself then, and does when its machine is back.
func TestAwayWhenTheHoursAreOver(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	w.now = time.Date(2026, 12, 10, 23, 0, 0, 0, time.UTC)
	j := w.job("j", "esx01")
	now := w.now
	j.QueuedAt = &now
	j.waitsForTime()
	j.Detail = "waits: until 23:00 no copies"
	m.Nodes["r-j"].LastSeen = time.Now().Add(-time.Hour)
	if m.queueTick(); j.QueuedAt == nil || j.Detail != vmInLine || copyWaitsFor(j) != "the new VM is not reporting in" {
		t.Fatalf("%v: %s (%s)", j.QueuedAt, j.Detail, copyWaitsFor(j))
	}
	m.Nodes["r-j"].LastSeen = time.Now()
	if m.queueTick(); j.State != "syncing" {
		t.Fatalf("%s: %s", j.State, j.Detail)
	}
}

// A copy that a person asks for while its machine is away waits for it, however long that takes,
// and is the copy that was asked for. What a person has to do first is said at once, and nothing
// waits then; and so it is for a cutover that waits, and for a machine that is cut over.
func TestAnOrderedCopyWaitsForItsMachine(t *testing.T) {
	const back = "; this copy starts by itself when it is back"
	collector := func(state string) func(m *Manager, j *Job, src *Node) {
		return func(m *Manager, j *Job, src *Node) {
			src.VMRef, src.Conn = "vm-9", "vc-a"
			c := &Connection{Name: "vc-a", Kind: "vsphere", password: "p"}
			if state == "silent" {
				src.Via, c.Collector = "col1", &Collector{Name: "col1", State: "ready"}
			} else if state == "no sign-in" {
				c.password = ""
			}
			if state != "removed" {
				m.Conns["vc-a"] = c
			}
		}
	}
	for name, c := range map[string]struct {
		order string
		is    func(m *Manager, j *Job, src *Node)
		says  string // refused: a part of the reason
		waits bool
	}{
		"copy again":                      {"sync", nil, "waits: the source is not reporting in" + back, true},
		"start":                           {"start", nil, "waits: the source is not reporting in" + back, true},
		"compare every block":             {"verify", nil, "waits: the source is not reporting in" + back, true},
		"the new VM":                      {"sync", func(m *Manager, j *Job, src *Node) { m.Nodes["r-j"].LastSeen, src.LastSeen = src.LastSeen, time.Now() }, "waits: the new VM is not reporting in" + back, true},
		"its last copy had failed":        {"sync", func(m *Manager, j *Job, src *Node) { j.State, j.Detail = "failed", "disk0 could not be read" }, "waits: the source is not reporting in" + back, true},
		"its collector":                   {"sync", collector("silent"), `waits: the reader of this VM runs on the collector "col1", which is not reporting in` + back, true},
		"it was ended by somebody":        {"sync", func(m *Manager, j *Job, src *Node) { src.cutAt = src.LastSeen.Add(time.Second) }, "waits: the hcimig that reads j was ended, or lost its connection, at ", true},
		"a sign-in is missing":            {"sync", collector("no sign-in"), "sign in again on that connection's card", false},
		"its connection was removed":      {"sync", collector("removed"), "", false},
		"its new VM is on its own disk":   {"sync", func(m *Manager, j *Job, src *Node) { m.Nodes["r-j"].LastSeen, j.GivenUpSwitched = src.LastSeen, true }, "it still starts from its own disk", false},
		"another machine claims to be it": {"sync", func(m *Manager, j *Job, src *Node) { j.Claimed = &ClaimNote{} }, "", false},
		"its cutover waits for a person":  {"sync", func(m *Manager, j *Job, src *Node) { j.State, j.SourceHold = "failed", &SourceHold{Why: "silent"} }, "the source is not reporting in", false},
		"it is cut over":                  {"sync", func(m *Manager, j *Job, src *Node) { j.State = "done" }, "no copy can start now", false},
		"it is cut over, compare anyway":  {"verify", func(m *Manager, j *Job, src *Node) { j.State = "done" }, "the cutover has started or is over", false},
		"it has no new VM yet":            {"sync", func(m *Manager, j *Job, src *Node) { j.Receiver, j.VM = "", nil }, "no new VM yet", false},
		"its new VM never reported in":    {"sync", func(m *Manager, j *Job, src *Node) { j.Receiver, j.VM = "", &dest.VM{ID: "9"} }, "check that it is on and was started from the hcimig boot image", false},
	} {
		w := newPaceWorld(t)
		m := w.m
		m.mu.Lock()
		j := w.job("j", "esx01")
		src := m.Nodes["s-j"]
		src.LastSeen = time.Now().Add(-time.Hour)
		if c.is != nil {
			c.is(m, j, src)
		}
		was := j.Detail
		m.mu.Unlock()
		err := m.Action("j", c.order, "")
		m.mu.Lock()
		if !c.waits {
			if err == nil || !strings.Contains(err.Error(), c.says) || copyStands(j) || j.Detail != was {
				t.Errorf("%s: %v; it waits %v: %s", name, err, copyStands(j), j.Detail)
			}
			m.mu.Unlock()
			continue
		}
		if err != nil || j.SourceWait == nil || !strings.HasPrefix(j.Detail, c.says) || copyWaitsFor(j) == "" || strings.Contains(copyWaitsFor(j), "this copy") {
			t.Errorf("%s: %v; waits since %v: %s (%s)", name, err, j.SourceWait, j.Detail, copyWaitsFor(j))
		}
		says := j.Detail
		for _, d := range []time.Duration{time.Minute, sourceEndingMax, 24 * time.Hour, 30 * 24 * time.Hour} {
			w.now = w.now.Add(d)
			if m.sourceWaitTick(); j.SourceWait == nil || j.Detail != says || j.PassNo != 0 {
				t.Errorf("%s: %s later: waits since %v: %s", name, d, j.SourceWait, j.Detail)
			}
		}
		m.Nodes["r-j"].LastSeen, src.LastSeen = time.Now(), time.Now()
		if m.sourceWaitTick(); j.State != "syncing" || j.SourceWait != nil || j.Detail != "" || j.Passes[0].Rehash != (c.order == "verify") {
			t.Errorf("%s: back: %s: %s, compares everything %v", name, j.State, j.Detail, len(j.Passes) > 0 && j.Passes[0].Rehash)
		}
		m.mu.Unlock()
	}
}

// It says so in its answer, for the page and for ctl.
func TestTheAnswerSaysWhatAnOrderedCopyWaitsFor(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("j", "esx01")
	m.Nodes["s-j"].LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if err := m.Action("j", "sync", ""); err != nil {
		t.Fatal(err)
	}
	out := map[string]interface{}{}
	if m.sayInLine("j", out); len(out) != 1 || out["copy_waits"] != "the source is not reporting in" {
		t.Errorf("%v", out)
	}
	m.mu.Lock()
	m.Nodes["s-j"].LastSeen = time.Now()
	m.sourceWaitTick()
	running := j.State == "syncing"
	m.mu.Unlock()
	out = map[string]interface{}{}
	if m.sayInLine("j", out); !running || len(out) != 0 {
		t.Errorf("it runs %v: %v", running, out)
	}
}

// A copy that waited for its machine and then waits its turn says so: until 2026-12-27 a machine
// whose copy before had failed was "not reporting in" for hours after it was back.
func TestTheLineSaysWhatACopyWaitsForNow(t *testing.T) {
	for _, hours := range []bool{false, true} {
		w := hoursWorld(t)
		m := w.m
		m.mu.Lock()
		m.Options.CopiesPerHost = 1
		first, j := w.job("first", "esx01"), w.job("j", "esx01")
		j.State, j.Detail = "failed", "disk0 could not be read"
		src := m.Nodes["s-j"]
		src.LastSeen = time.Now().Add(-time.Hour)
		m.mu.Unlock()
		if err := m.Action("j", "sync", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.SourceWait == nil || !strings.HasPrefix(j.Detail, "waits: ") {
			t.Fatalf("ordered while its machine is away: %v %q", j.SourceWait, j.Detail)
		}
		src.LastSeen = time.Now()
		if hours {
			w.clockTo("23:00")
			m.sourceWaitTick()
			if m.queueTick(); j.QueuedAt == nil || j.SourceWait != nil || !strings.HasPrefix(j.Detail, "waits: no copies ") {
				t.Errorf("back at a time without copies: %v %q", j.SourceWait, j.Detail)
			}
			w.clockTo("04:00")
		}
		w.start(first)
		m.sourceWaitTick()
		m.queueTick()
		if first.State != "syncing" || j.QueuedAt == nil || j.SourceWait != nil || !strings.HasPrefix(j.Detail, "waits its turn: ") {
			t.Errorf("hours %v: back while its host is busy: %s, %v %v %q", hours, first.State, j.QueuedAt, j.SourceWait, j.Detail)
		}
		m.mu.Unlock()
	}
}

// "Copy now" on a machine that is tried again by itself, while its host is busy: its line says its
// place, not that nothing starts by itself any more.
func TestAnOrderedCopyInPlaceOfATrySaysItsPlace(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	m.Options.CopiesPerHost = 1
	first, j := w.job("first", "esx01"), w.job("j", "esx01")
	w.breaksOff(j)
	w.start(first)
	if j.RetryAt == nil || first.State != "syncing" {
		t.Fatalf("%v %q, %s", j.RetryAt, j.Detail, first.State)
	}
	m.mu.Unlock()
	if err := m.Action("j", "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queueTick(); j.QueuedAt == nil || !strings.HasPrefix(j.Detail, "waits its turn: ") {
		t.Errorf("in its line (%v): %q", j.QueuedAt, j.Detail)
	}
}

// It waits for the end of a time without copies, its machine goes away, and a person wants it now:
// it waits for the machine alone then, says so at once, and starts within that time when it is back.
func TestACopyWantedNowWaitsForItsMachineAlone(t *testing.T) {
	w := hoursWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("j", "esx01")
	w.clockTo("23:00")
	w.start(j)
	line := j.Detail
	m.Nodes["s-j"].LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	for _, c := range []struct{ arg, says string }{{"", line}, {"now", sourceInLine}, {"", sourceInLine}} {
		if err := m.Action("j", "sync", c.arg); err != nil {
			t.Fatal(err)
		}
		out := map[string]interface{}{}
		m.sayInLine("j", out)
		if away := c.says == sourceInLine; j.Detail != c.says || (out["queue_until"] != nil) == away || (out["copy_waits"] != nil) != away {
			t.Errorf("asked for %q: %s; the answer: %v", c.arg, j.Detail, out)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.queueTick(); j.Detail != sourceInLine || m.queueUntil(j) != nil {
		t.Errorf("later: %s", j.Detail)
	}
	m.Nodes["s-j"].LastSeen = time.Now()
	if m.queueTick(); j.State != "syncing" {
		t.Errorf("it is back: %s: %s", j.State, j.Detail)
	}
}

// The final copy of a cutover that was given up while its source was silent goes on when that
// ends well there (resumeLost). Not after a person has asked for a copy instead: that one waits
// for the source, the source is told to end the other, and nothing is cut over.
func TestAnOrderedCopyEndsTheLostFinalOne(t *testing.T) {
	for _, order := range []string{"sync", "verify", "start"} {
		m, j, src := lostCopy(t, true)
		if err := m.Action("j1", order, ""); err != nil {
			t.Fatalf("%s: %v", order, err)
		}
		m.mu.Lock()
		if l := ordersOf(src, "abort"); j.SourceWait == nil || j.RetryAt != nil || j.LostPass != 0 || len(l) != 1 {
			t.Errorf("%s: waits since %v, tried again at %v, the lost copy %d, told to end it: %+v", order, j.SourceWait, j.RetryAt, j.LostPass, l)
		}
		m.mu.Unlock()
		if err := m.report("s", "a", &Report{Job: "j1", Pass: 1, Done: true, Result: &transfer.SendResult{}}); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.State == "cutover" || j.State == "done" {
			t.Errorf("%s: it cuts over all the same: %s", order, j.State)
		}
		src.LastSeen = time.Now()
		m.sourceWaitTick()
		if j.State != "syncing" || j.PassNo != 2 || j.Passes[1].Final {
			t.Errorf("%s: the copy that was asked for: %s, number %d: %s", order, j.State, j.PassNo, j.Detail)
		}
		m.mu.Unlock()
	}
}

// A reader that hcimig started again and that does not come: after a while it is said what to
// look at, and the copy waits on. (That of a cutover: TestNoCutoverFollowsACopyThatNeverStarted.)
func TestACopyWaitsOnForItsReader(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("j", "esx01")
	src := m.Nodes["s-j"]
	src.VMRef, src.Conn, src.LastSeen = "vm-9", "vc-a", time.Now().Add(-time.Hour)
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", password: "p"}
	since := time.Now().Add(-readerWaitMax - time.Minute)
	j.ReaderWait = &since
	m.readerWaitTick()
	const says = "waits: the reader of this VM is not reporting in; this copy starts by itself when it is back"
	if j.ReaderWait != nil || j.SourceWait == nil || j.Detail != says {
		t.Fatalf("waits for its reader %v, for its source %v: %s", j.ReaderWait, j.SourceWait, j.Detail)
	}
	if n := recordHas(j, "did not report in within 15 min of being started on"); n != 1 || recordHas(j, "check that hcimig runs there. Its copy starts by itself when it is back") != 1 {
		t.Errorf("its record says it %d times:\n%s", n, logOf(j))
	}
	w.now = w.now.Add(48 * time.Hour)
	if m.sourceWaitTick(); j.Detail != says {
		t.Errorf("two days later: %s", j.Detail)
	}
	src.LastSeen = time.Now()
	if m.sourceWaitTick(); j.State != "syncing" {
		t.Errorf("it is there: %s: %s", j.State, j.Detail)
	}
}

// A machine with a schedule that is switched off for a night: its record had the same warning every
// two minutes, without the reason (lab, 2026-12-27). It says it once, with the reason.
func TestTheScheduleOfAMachineThatIsAwayIsSaidOnce(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("db", "esx01")
	j.State, j.IntervalMin = "synced", 240
	src := m.Nodes[j.SourceNode]
	back := src.LastSeen
	m.mu.Unlock()
	due := func(seen time.Time) {
		m.mu.Lock()
		j.State, j.NextSync, src.LastSeen = "synced", time.Now().Add(-time.Minute), seen
		m.mu.Unlock()
		m.schedulerTick()
	}
	said := func() (n int) {
		for _, e := range readEvents(t, m.store.jobPath(j.ID)) {
			if strings.HasPrefix(e.Msg, "the scheduled copy could not start: ") {
				if n++; !strings.HasPrefix(e.Msg, "the scheduled copy could not start: the source is not reporting in") || !strings.HasSuffix(e.Msg, ". It is tried again every 2 minutes until it can") {
					t.Errorf("it says %q", e.Msg)
				}
			}
		}
		return n
	}
	for i := 0; i < 4; i++ {
		due(time.Now().Add(-time.Hour))
	}
	if n := said(); n != 1 {
		t.Errorf("away for four rounds: said %d times", n)
	}
	if due(back); j.State != "syncing" {
		t.Fatalf("it is back: %s: %s", j.State, j.Detail)
	}
	if due(time.Now().Add(-time.Hour)); said() != 2 {
		t.Errorf("away again after a copy: said %d times in all", said())
	}
}
