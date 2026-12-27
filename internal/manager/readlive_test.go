package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// runningWindows: a Windows machine with the agent, where its copies are read
// while Windows runs. copyRuns lets the copy that runs, or one that it starts,
// take d and end with res; the agent makes its shadow copies unless it was told
// not to. It returns the order.
func runningWindows(t *testing.T) (m *Manager, j *Job, src *Node, copyRuns func(d time.Duration, res *transfer.SendResult) Command) {
	m, j, src = winRig(t)
	m.mu.Lock()
	m.Options.WindowsLiveCopies, j.State = true, "synced"
	m.mu.Unlock()
	return m, j, src, func(d time.Duration, res *transfer.SendResult) Command {
		t.Helper()
		c := begins(t, m, j, src)
		n := &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}, Writers: []string{"NTDS"}}
		if c.ReadLive {
			n = &ShadowNote{Mode: "volumes", ByRecord: []string{"C:", "D:"}}
		}
		ends(t, m, j, src, d, &Report{Result: res, Shadow: n})
		return c
	}
}

// begins: the order of the copy of j that runs; none does: one starts.
func begins(t *testing.T, m *Manager, j *Job, src *Node) Command {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "syncing" && j.State != "cutover" {
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
	}
	return lastOrder(src)
}

func ends(t *testing.T, m *Manager, j *Job, src *Node, d time.Duration, r *Report) {
	t.Helper()
	m.mu.Lock()
	later(m, j, d)
	r.Job, r.Pass, r.Done = j.ID, j.PassNo, true
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, r); err != nil {
		t.Fatal(err)
	}
}

// passes: later, by itself.
func passes(m *Manager, j *Job, d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	later(m, j, d)
}

// whole: a copy that read everything; tracked: one that went by the record.
func whole() *transfer.SendResult   { return leaves(true) }
func tracked() *transfer.SendResult { return brought(short(leaves(true)), 1<<20) }

func lastShadow(j *Job) string { return j.Passes[len(j.Passes)-1].Shadow }

// Switched off, nothing is different. Switched on, a copy that reads everything
// is made while Windows runs and one from shadow copies follows at once, also
// where no copies are scheduled; the others go by the record.
func TestCopiesOfARunningWindows(t *testing.T) {
	m, j, src, copyRuns := runningWindows(t)
	under(m, func() { m.Options.WindowsLiveCopies = false })
	c := copyRuns(time.Hour, whole())
	if b, _ := json.Marshal(c); c.ReadLive || strings.Contains(string(b), "read_live") || lastShadow(j) != "writers" || j.ShadowAt != nil || !j.NextSync.IsZero() {
		t.Fatalf("switched off: %s, %s, %v", b, lastShadow(j), j.ShadowAt)
	}
	under(m, func() { m.Options.WindowsLiveCopies = true })
	if c := copyRuns(time.Minute, tracked()); c.ReadLive || j.ShadowAt == nil {
		t.Fatal("no copy from shadow copies is known since it was switched on")
	}
	if c := copyRuns(time.Minute, tracked()); !c.ReadLive || lastShadow(j) != passLive {
		t.Fatalf("by the record: %v, %s", c.ReadLive, lastShadow(j))
	}
	if !j.NextSync.IsZero() {
		t.Fatal("a short copy needs none after it")
	}

	// (Who orders the first copy wants a first copy, not a day of shadow copies.)
	m, j, src, copyRuns = runningWindows(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	if c := copyRuns(10*time.Hour, whole()); !c.ReadLive || lastShadow(j) != passLive || c.Options[transfer.LookOption] != "" {
		t.Fatalf("the first copy: %v, %s, %v", c.ReadLive, lastShadow(j), c.Options)
	}
	under(m, func() { src.queue = nil })
	m.schedulerTick()
	if c := lastOrder(src); j.State != "syncing" || c.Pass != 2 || c.ReadLive || c.Options[transfer.LookOption] != "1" {
		t.Fatalf("what follows it, and is looked at: %s, %+v", j.State, c)
	}
	ends(t, m, j, src, time.Minute, &Report{Error: "the shadow copies could not be made"})
	j.RetryAt = nil
	m.schedulerTick()
	if j.State != "failed" {
		t.Fatalf("one that failed starts again and again: %s", j.State)
	}
	for i, live := range []bool{false, true, true} {
		if c := copyRuns(time.Minute, tracked()); c.ReadLive != live {
			t.Fatalf("copy %d after it: read while Windows runs: %v", i+1, c.ReadLive)
		}
	}
	m.schedulerTick()
	if j.State != "synced" {
		t.Fatalf("a copy that nobody ordered: %s", j.State)
	}

	// The same later in its life: the record of writes was lost, or the source
	// turned out to have none, and a copy read everything again.
	for _, lost := range []bool{true, false} {
		if lost {
			m.mu.Lock()
			j.Memo, j.RecordLost = nil, &RecordLost{At: time.Now(), Source: true}
			m.mu.Unlock()
		}
		if c := copyRuns(50*time.Hour, whole()); !c.ReadLive || !shadowDue(j) || j.NextSync.IsZero() {
			t.Fatalf("everything again (record lost: %v): %v, due %v at %v", lost, c.ReadLive, shadowDue(j), j.NextSync)
		}
		if c := copyRuns(time.Minute, tracked()); c.ReadLive || shadowDue(j) {
			t.Fatalf("right after it (record lost: %v): %v", lost, c.ReadLive)
		}
		if c := copyRuns(time.Minute, tracked()); !c.ReadLive {
			t.Fatalf("and then (record lost: %v): from shadow copies", lost)
		}
	}
}

// Which copies keep their shadow copies, seen from a machine whose next copy
// would do without.
func TestWhichCopiesOfAWindowsKeepTheirShadowCopies(t *testing.T) {
	steady := func(t *testing.T) (*Manager, *Job, *Node, func(time.Duration, *transfer.SendResult) Command) {
		m, j, src, copyRuns := runningWindows(t)
		copyRuns(time.Hour, whole())
		copyRuns(time.Minute, tracked())
		if c := copyRuns(time.Minute, tracked()); !c.ReadLive {
			t.Fatal("not one that would do without")
		}
		return m, j, src, copyRuns
	}
	for _, c := range []struct {
		name string
		live bool
		with func(m *Manager, j *Job, src *Node)
	}{
		{"as it is", true, func(*Manager, *Job, *Node) {}},
		{"six days later", true, func(m *Manager, j *Job, _ *Node) { later(m, j, 6*24*time.Hour) }},
		{"a week later", false, func(m *Manager, j *Job, _ *Node) { later(m, j, 7*24*time.Hour) }},
		{"compares with the source", false, func(_ *Manager, j *Job, _ *Node) { j.RehashNext = true }},
		{"compares everything", false, func(_ *Manager, j *Job, _ *Node) { j.AuditNext = true }},
		{"the new VM lost its record", false, func(_ *Manager, j *Job, _ *Node) { j.NoMemo = true }},
		{"the last copy left no record", false, func(_ *Manager, j *Job, _ *Node) { j.NoRecord = 1 }},
		{"the record is not used", false, func(_ *Manager, j *Job, _ *Node) { j.Params = map[string]string{"change_record": RecordOff} }},
		{"the record is checked", false, func(m *Manager, _ *Job, _ *Node) {
			m.Options.ChangeRecord = map[string]string{"windows": RecordChecked}
		}},
		{"no copy before the final one", false, func(_ *Manager, j *Job, _ *Node) { j.Params = map[string]string{"catch_up": "off"} }},
		{"on the way to a cutover", false, func(_ *Manager, j *Job, _ *Node) { j.ThenCutover = true }},
		{"the source's record was lost", true, func(_ *Manager, j *Job, _ *Node) { j.RecordLost = &RecordLost{} }},
		{"lost on the way to a cutover", true, func(_ *Manager, j *Job, _ *Node) { j.RecordLost, j.ThenCutover = &RecordLost{}, true }},
		{"lost again before the one from shadow copies", false, func(_ *Manager, j *Job, _ *Node) { j.RecordLost, j.ShadowAt = &RecordLost{}, nil }},
		{"written to by another job", false, func(_ *Manager, j *Job, _ *Node) { j.RecordLost = &RecordLost{Stray: true} }},
		{"its cutover is planned for tonight", true, func(_ *Manager, j *Job, _ *Node) { at := time.Now().Add(9 * time.Hour); j.CutoverPlan = &at }},
		{"its cutover was planned for now", false, func(_ *Manager, j *Job, _ *Node) { at := time.Now().Add(-time.Second); j.CutoverPlan = &at }},
		{"from the boot image", false, func(_ *Manager, _ *Job, src *Node) { src.Machine.BootImage = true }},
		{"a Linux machine", false, func(_ *Manager, _ *Job, src *Node) { src.Machine.Platform = "linux" }},
	} {
		m, j, src, _ := steady(t)
		m.mu.Lock()
		c.with(m, j, src)
		if got := m.readsLive(j, src, false); got != c.live {
			t.Errorf("%s: read while Windows runs: %v", c.name, got)
		}
		if m.readsLive(j, src, true) {
			t.Errorf("%s: the final copy too", c.name)
		}
		m.mu.Unlock()
	}

	// A person's copy is from shadow copies, and so are those of the day after it,
	// counted from one that was made.
	m, j, src, copyRuns := steady(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	passes(m, j, 30*time.Hour) // it waits in the line
	if c := begins(t, m, j, src); c.ReadLive {
		t.Fatal("the copy that a person ordered")
	}
	ends(t, m, j, src, time.Minute, &Report{Error: "broke off"})
	for i, c := range []struct {
		after time.Duration
		live  bool
	}{{0, false}, {time.Hour, true}} {
		passes(m, j, c.after)
		if o := copyRuns(time.Minute, tracked()); o.ReadLive != c.live {
			t.Fatalf("30 hours after the order, copy %d: %v", i+1, o.ReadLive)
		}
	}
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	copyRuns(time.Minute, tracked())
	for i, c := range []struct {
		after time.Duration
		live  bool
	}{{22 * time.Hour, false}, {3 * time.Hour, true}} {
		passes(m, j, c.after)
		if o := copyRuns(time.Minute, tracked()); o.ReadLive != c.live {
			t.Fatalf("the day after a person's copy, copy %d: %v", i+1, o.ReadLive)
		}
	}
}

// The final copy never comes right after a copy that was read while Windows ran:
// the one between them, from shadow copies, is what finds out how the final one
// goes. Where the cutover has no time left for it, it is left out.
func TestARoundFromShadowCopiesBeforeTheFinalCopy(t *testing.T) {
	m, j, src, copyRuns := runningWindows(t)
	copyRuns(time.Hour, whole())
	copyRuns(time.Minute, tracked())
	copyRuns(time.Minute, tracked())
	if lastShadow(j) != passLive {
		t.Fatal(lastShadow(j))
	}
	now := time.Now()
	m.mu.Lock()
	if n := m.nextRound(j, now, now.Add(time.Second), now); n.what != "" {
		t.Errorf("one second is left: %+v", n)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	if !loggedIn(j, "is copied first, from shadow copies this time, while the source keeps running. The final copy follows by itself, while the source keeps running, and") {
		t.Errorf("the log: %q", j.Log)
	}
	if c := copyRuns(20*time.Second, tracked()); c.Final || c.ReadLive {
		t.Fatalf("before the final copy: %+v", c)
	}
	if c := lastOrder(src); !c.Final || c.ReadLive || strings.Join(c.NeedShadow, ",") != "C:,D:" {
		t.Fatalf("then: %+v", c)
	}

	// The first copy, ordered with the cutover, takes days.
	m, j, src, copyRuns = runningWindows(t)
	j.State = "ready"
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	for i, live := range []bool{true, false} {
		if c := copyRuns(time.Minute, []*transfer.SendResult{whole(), tracked()}[i]); c.Final || c.ReadLive != live {
			t.Fatalf("copy %d of a cutover without one: final %v, read while Windows runs %v", i+1, c.Final, c.ReadLive)
		}
	}
	if !loggedIn(j, "is copied now as well, from shadow copies this time, the machine keeps running") {
		t.Errorf("the log: %q", j.Log)
	}
	if c := lastOrder(src); !c.Final {
		t.Fatalf("then: %+v", c)
	}
}

// What a copy from shadow copies said of the volumes stands until the next one:
// the hold on a cutover, and what the final copy has to hold to.
func TestACopyOfARunningWindowsSaysNothingOfItsVolumes(t *testing.T) {
	m, j, src, _ := runningWindows(t)
	one := func(n *ShadowNote) {
		begins(t, m, j, src)
		ends(t, m, j, src, time.Minute, &Report{Result: tracked(), Shadow: n})
	}
	one(readLive())
	was, held := j.Shadow, m.cutoverHold(j)
	if was == nil || held == "" {
		t.Fatalf("%+v, %q", was, held)
	}
	one(&ShadowNote{Mode: "volumes", ByRecord: []string{"C:"}, Volumes: []string{"D:"}})
	if j.Shadow != was || m.cutoverHold(j) != held || lastShadow(j) != passLive {
		t.Fatalf("after one that was read while Windows ran: %+v, %q, %s", j.Shadow, m.cutoverHold(j), lastShadow(j))
	}
	// But for a volume whose end the final copy can make good now (its disk was too busy to
	// tell, say): that has nothing to do with shadow copies.
	one(&ShadowNote{Mode: "volumes", ByRecord: []string{"C:", "D:"}, Live: []string{liveF}, Settles: []string{"F:"}})
	if h := m.cutoverHold(j); j.Shadow != was || strings.Contains(h, "F:") || !strings.Contains(h, liveD) {
		t.Fatalf("F: can: %q", h)
	}
	one(&ShadowNote{Mode: "volumes", ByRecord: []string{"C:"}, Live: []string{liveD, liveF}, Settles: []string{"D:", "F:"}})
	if h := m.cutoverHold(j); h != "" || j.ShadowLive != nil || !loggedIn(j, "what is written to D: during the final copy is read again at its end") {
		t.Fatalf("D: can, too: %q, %v", h, j.Log)
	}
}

// What the agent did decides, not what it was told: one that keeps its shadow
// copies has made a copy as before. One that never says is taken at its order.
func TestAnAgentThatKeepsItsShadowCopies(t *testing.T) {
	for _, c := range []struct {
		note   *ShadowNote
		shadow string
		next   bool // one from shadow copies follows
	}{
		{&ShadowNote{Mode: "set", Volumes: []string{"C:"}}, "set", false},
		{nil, passLive, true},
	} {
		m, j, src, _ := runningWindows(t)
		if o := begins(t, m, j, src); !o.ReadLive {
			t.Fatal("not told")
		}
		ends(t, m, j, src, time.Hour, &Report{Result: whole(), Shadow: c.note})
		if lastShadow(j) != c.shadow || shadowDue(j) != c.next || j.NextSync.IsZero() == c.next {
			t.Errorf("%+v: %s, one follows: %v, %v", c.note, lastShadow(j), shadowDue(j), j.NextSync)
		}
	}
}

// The shadow copies of a large file server take minutes. A cutover needs that
// long too, whatever its rounds leave to read, and also when the last copy did
// without them.
func TestTheForecastKnowsHowLongTheShadowCopiesTake(t *testing.T) {
	m, j, src, copyRuns := runningWindows(t)
	opened := func(step string, d time.Duration) {
		begins(t, m, j, src)
		m.mu.Lock()
		m.sourceMoment(j, &trace.Event{Role: "source", Pass: j.PassNo, Step: step, Ph: trace.PhOK, DurMS: d.Milliseconds()})
		m.mu.Unlock()
	}
	long := func() time.Duration { return time.Duration(finalSeconds(j, "written") * float64(time.Second)) }

	opened("source.open", 5*time.Second) // read while Windows runs
	copyRuns(50*time.Hour, whole())
	opened("source.vss", 8*time.Minute)
	copyRuns(9*time.Minute, tracked())
	if got := long(); got < 8*time.Minute || got > 10*time.Minute {
		t.Errorf("after a copy from shadow copies: %s", got)
	}
	passes(m, j, 24*time.Hour)
	opened("source.open", 5*time.Second)
	copyRuns(time.Minute, tracked())
	if got := long(); got < 8*time.Minute || got > 10*time.Minute {
		t.Errorf("after one that was read while Windows ran: %s", got)
	}
	if got := catchUpTime(j, time.Minute); got != 8*time.Minute {
		t.Errorf("a copy before the final one: %s", got)
	}
}

func TestTheSwitchForCopiesOfARunningWindows(t *testing.T) {
	dir := t.TempDir()
	m, srv := collectorManager(t, dir)
	said := func(method, body string) bool {
		t.Helper()
		code, b := apiDo(t, m, method, srv.URL+"/api/options", body)
		if code != 200 {
			t.Fatalf("%s %s: %d %s", method, body, code, b)
		}
		return strings.Contains(string(b), `"windows_live_copies":true`)
	}
	if said("GET", "") || !said("POST", `{"windows_live_copies": true}`) || !said("GET", "") || !m.Options.WindowsLiveCopies {
		t.Fatal("not switched on")
	}
	if !said("POST", `{"skip_unused": true}`) || said("POST", `{"windows_live_copies": false}`) || said("GET", "") {
		t.Fatal("not switched off")
	}
}
