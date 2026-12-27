package manager

import (
	"strings"
	"testing"
	"time"
)

// startsAnew: n's program enrols anew, as after a restart of its machine.
func startsAnew(t *testing.T, m *Manager, n *Node) *Node {
	t.Helper()
	m.mu.Lock()
	r := &RegisterReq{Kind: "agent", Name: n.Name, Version: n.Version, ID: n.ID, Secret: n.Secret, Machine: n.Machine, Service: true}
	m.mu.Unlock()
	n, err := m.register(r, "192.0.2.5")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A copy is ordered while the program that reads the source is away for a moment (its
// machine restarts, its service comes after the install command). When it signs in,
// nobody has begun that copy: it is ordered anew at once, for the program that is there
// now, and nothing has failed. In the lab's emulator, 2026-12-26, 3 of 3 copies ordered
// within ten seconds of the program's end were said to have been running in it, counted
// as failed, and began a minute later.
func TestACopyNobodyHadBegunIsOrderedAnew(t *testing.T) {
	m, j, src, clk := retryRig(t)
	runs := func(what string, copies, tries int) {
		t.Helper()
		m.mu.Lock()
		if j.State != "syncing" || len(j.Passes) != copies || j.PassNo != copies || j.RetryNo != tries || j.Passes[copies-1].Error != "" {
			t.Errorf("%s: %s (%s), %d copies, number %d, try %d\n%s", what, j.State, j.Detail, len(j.Passes), j.PassNo, j.RetryNo, logOf(j))
		}
		m.mu.Unlock()
	}
	startFor(t, m, j, false)
	src = startsAnew(t, m, src)
	runs("the first time", 1, 0)
	if got := kinds(pollAs(t, m, src, "", &NodeRuns{})); strings.Count(got, "sync ") != 1 {
		t.Errorf("the new program gets %q", got)
	}
	m.mu.Lock()
	if l := logOf(j); strings.Contains(l, "failed") || strings.Contains(l, "connection lost") {
		t.Errorf("something is said to have failed:\n%s", l)
	}
	// The next copies, one after the other. One that nobody had begun within ten minutes
	// of the last such one counts as a try: a program that is started anew again and
	// again is not given an order without an end.
	m.passDone(j, nil, "stopped here")
	j.State, j.Passes, j.PassNo, j.RetryNo, j.RetryAt = "synced", j.Passes[:1], 1, 0, nil
	m.mu.Unlock()
	clk.add(9 * time.Minute)
	startFor(t, m, j, false)
	src = startsAnew(t, m, src)
	runs("again within ten minutes", 3, 1)
	src = startsAnew(t, m, src)
	m.mu.Lock()
	want := "the program that reads the source was just starting \u2014 trying again at " + clockAt(clk.now().Add(2*time.Minute)) + " (2 of 5)"
	if j.State != "failed" || j.RetryAt == nil || j.Detail != want || j.Passes[len(j.Passes)-1].Error != notBegunWords {
		t.Errorf("and again: %s, %q, not %q", j.State, j.Detail, want)
	}
	j.State, j.Detail, j.Passes, j.PassNo, j.RetryNo, j.RetryAt = "synced", "", j.Passes[:1], 1, 0, nil
	m.mu.Unlock()
	clk.add(10 * time.Minute)
	startFor(t, m, j, false)
	src = startsAnew(t, m, src)
	runs("ten minutes later", 2, 0)
	// An automatic try nobody had begun is one of the five all the same.
	m.mu.Lock()
	j.anewAt, j.RetryNo, j.RetryMax = time.Time{}, 2, 5
	m.mu.Unlock()
	startsAnew(t, m, src)
	m.mu.Lock()
	if j.State != "failed" || j.RetryNo != 3 || j.RetryAt == nil || !j.RetryAt.Equal(clk.now().Add(5*time.Minute)) {
		t.Errorf("the second try: %s, now try %d at %v", j.State, j.RetryNo, j.RetryAt)
	}
	m.mu.Unlock()
}

// An order that the program before had fetched is another matter: that copy may have
// run, and is tried again as after any break. So is a final copy that the new VM is
// finishing: it is asked for its answer when it is through.
func TestACopyThatWasFetchedIsNotOrderedAnew(t *testing.T) {
	m, j, src, _ := retryRig(t)
	startFor(t, m, j, false)
	pollAs(t, m, src, "", &NodeRuns{})
	startsAnew(t, m, src)
	m.mu.Lock()
	if j.State != "failed" || j.RetryAt == nil || !strings.Contains(j.Passes[0].Error, "the reader was restarted while the copy ran") {
		t.Fatalf("%s, %q", j.State, j.Passes[0].Error)
	}
	m.mu.Unlock()

	m, j, src, clk := retryRig(t)
	startFor(t, m, j, true)
	m.mu.Lock()
	rcvSays(m.Nodes[j.Receiver], "finalizing", "")
	m.mu.Unlock()
	src = startsAnew(t, m, src)
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "cutover" || len(j.Passes) != 1 || src.ordered("sync") || !j.readerNew.Equal(clk.now()) {
		t.Fatalf("while the new VM adapts the system: %s, %d copies, ordered again %v, asked later %v", j.State, len(j.Passes), src.ordered("sync"), j.readerNew)
	}
}

// A final copy nobody had begun goes on at once too, as an automatic try of the cutover
// that has begun; its source was not told to go off.
func TestAFinalCopyNobodyHadBegunGoesOnAtOnce(t *testing.T) {
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	j.State, j.Passes, j.PassNo = "synced", []Pass{{OK: true, Start: time.Now(), Seconds: 1}}, 1
	m.mu.Unlock()
	startFor(t, m, j, true)
	m.mu.Lock()
	id := j.FinalID
	j.SrcOffOrder = &SrcOffOrder{At: time.Now(), Ran: true}
	m.mu.Unlock()
	src = startsAnew(t, m, src)
	m.mu.Lock()
	if j.State != "cutover" || !j.final || j.FinalID != id || j.PassNo != 3 || j.Passes[1].Error != notBegunWords || j.SrcOffOrder != nil || strings.Contains(logOf(j), "connection lost") {
		t.Errorf("%s (%s), final %v, the same one %v, copy %d, %q, told to go off %v\n%s", j.State, j.Detail, j.final, j.FinalID == id, j.PassNo, j.Passes[1].Error, j.SrcOffOrder, logOf(j))
	}
	// One of its earlier tries was told so and never answered: that is not forgotten.
	j.SrcOffOrder = &SrcOffOrder{At: time.Now(), Ran: true, Lost: true}
	m.mu.Unlock()
	src = startsAnew(t, m, src)
	m.mu.Lock()
	if j.SrcOffOrder == nil || !j.SrcOffOrder.Lost || j.State != "failed" || !j.RetryFinal {
		t.Errorf("the order before it: %+v; %s, a final copy again %v", j.SrcOffOrder, j.State, j.RetryFinal)
	}
	now := clk.now()
	j.RetryAt = &now
	m.runRetry(j)
	m.mu.Unlock()
	if got := kinds(pollAs(t, m, src, "", &NodeRuns{})); strings.Count(got, "sync ") != 1 {
		t.Errorf("the new program gets %q", got)
	}
}

// A copy that is ordered anew has had its turn: it goes on, also when its host takes
// fewer copies by now. When its new VM does not answer at that moment it waits for it.
func TestACopyOrderedAnewKeepsItsTurn(t *testing.T) {
	m, a, src, _ := retryRig(t)
	other := addAgent(t, m, "web02", "00:11:22:33:44:66")
	b := addJob(t, m, other)
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm2", MACs: []string{"52:54:00:00:00:02"}, DiskMB: []int64{1 << 20}}, "192.0.2.12")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	b.State, b.VM = "provisioned", nil
	m.bind(b, rcv)
	for _, n := range []*Node{src, other} {
		n.Machine.Platform, n.Machine.Host = "vmware", "esx01"
	}
	m.Options.CopiesPerHost = 2
	m.mu.Unlock()
	startFor(t, m, a, false)
	startFor(t, m, b, false)
	m.mu.Lock()
	if a.State != "syncing" || b.State != "syncing" {
		t.Fatalf("not both at once: %s, %s", a.State, b.State)
	}
	m.Options.CopiesPerHost = 1
	m.mu.Unlock()
	src = startsAnew(t, m, src)
	m.mu.Lock()
	if a.State != "syncing" || a.QueuedAt != nil || a.skipTurn {
		t.Errorf("it lost its turn: %s (%s); the next copy goes without a turn too: %v", a.State, a.Detail, a.skipTurn)
	}
	m.Nodes[a.Receiver].LastSeen = time.Now().Add(-time.Hour)
	a.anewAt = time.Time{}
	m.mu.Unlock()
	startsAnew(t, m, src)
	m.mu.Lock()
	if a.State != "ready" || a.SourceWait == nil || len(a.Passes) != 0 {
		t.Errorf("without its new VM: %s, waits since %v, %d copies", a.State, a.SourceWait, len(a.Passes))
	}
	m.sourceWaitTick()
	if !strings.Contains(a.Detail, "the new VM is not reporting in") {
		t.Errorf("what it waits for: %q", a.Detail)
	}
	m.Nodes[a.Receiver].LastSeen = time.Now()
	b.State = "synced"
	m.sourceWaitTick()
	if a.State != "syncing" {
		t.Errorf("with its new VM back: %s (%s)", a.State, a.Detail)
	}
	m.mu.Unlock()
}

// A copy that a person has start in the hours without copies starts too when its source's
// program was just starting. One that was ordered before them, and that nobody had begun,
// waits for their end like any other.
func TestACopyNobodyHadBegunAndTheHoursWithoutCopies(t *testing.T) {
	for _, person := range []bool{true, false} {
		m, j, src, clk := retryRig(t)
		m.mu.Lock()
		now := clk.now().UTC()
		if !person {
			m.mu.Unlock()
			startFor(t, m, j, false)
			m.mu.Lock()
			j.Passes[0].Start = now.Add(-time.Minute)
		}
		if _, err := m.setTimes(timesAll, "", noCopiesFrom(now.Add(-time.Hour).Format("15:04"), now.Add(2*time.Hour).Format("15:04"), "UTC"), nil); err != nil {
			t.Fatal(err)
		}
		m.mu.Unlock()
		if person {
			if err := m.Action(j.ID, "sync", "now"); err != nil {
				t.Fatal(err)
			}
		}
		src = startsAnew(t, m, src)
		m.mu.Lock()
		if person && (j.State != "syncing" || len(j.Passes) != 1 || !src.ordered("sync") || j.QueuedAt != nil || j.AheadOfLine) {
			t.Errorf("a person had it start: %s (%s), %d copies, ordered %v\n%s", j.State, j.Detail, len(j.Passes), src.ordered("sync"), logOf(j))
		}
		if !person && (j.State == "syncing" || src.ordered("sync") || j.QueueFor != timesWait || !strings.HasPrefix(j.Detail, "waits: no copies until ")) {
			t.Errorf("ordered before them: %s (%s), ordered %v, waits for %q", j.State, j.Detail, src.ordered("sync"), j.QueueFor)
		}
		m.mu.Unlock()
	}
}
