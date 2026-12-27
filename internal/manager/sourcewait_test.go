package manager

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// waitWorld: one machine with an agent that runs as the service, copied
// once, with no schedule: what a person orders is the only thing that
// starts a copy.
type waitWorld struct {
	t   *testing.T
	m   *Manager
	j   *Job
	src *Node
}

func newWaitWorld(t *testing.T, version string) *waitWorld {
	t.Helper()
	m, _ := collectorManager(t, t.TempDir())
	m.cfg.Version = "2026.12.24.0900"
	m.stopWait = time.Hour // closed by the test, not by a timer
	w := &waitWorld{t: t, m: m}
	w.enrol(version)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	start := time.Now().Add(-10 * time.Minute)
	w.j = &Job{ID: "j1", Name: "files01", SourceNode: w.src.ID, Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t", PassNo: 1,
		Spec: &dest.VMSpec{Name: "files01"}, Passes: []Pass{{Start: start, Seconds: 60, OK: true}}}
	m.Jobs["j1"] = w.j
	return w
}

// enrol: the agent reports in, as a new process does.
func (w *waitWorld) enrol(version string) {
	w.t.Helper()
	n, err := w.m.registerWith(&RegisterReq{Kind: "agent", Name: "files01", Version: version, Service: true,
		Machine: &inventory.Machine{Hostname: "files01", Platform: "windows", NICs: []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:41"}}}}, "192.0.2.41", w.m.AgentKey, false)
	if err != nil {
		w.t.Fatal(err)
	}
	w.src = n
}

// polls: the commands the agent takes with its next poll.
func (w *waitWorld) polls() []string {
	w.t.Helper()
	q, err := w.m.poll(w.src.ID, w.src.Secret, nil, time.Millisecond)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, c := range q {
		out = append(out, c.Cmd)
	}
	return out
}

func (w *waitWorld) act(action, arg string) error {
	w.t.Helper()
	return w.m.Action("j1", action, arg)
}

func (w *waitWorld) says(r Report) {
	w.t.Helper()
	r.Job = "j1"
	if err := w.m.report(w.src.ID, w.src.Secret, &r); err != nil {
		w.t.Fatal(err)
	}
}

// state: the job's state, its last pass number and its line.
func (w *waitWorld) state() (state string, pass int, detail string) {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	return w.j.State, w.j.PassNo, w.j.Detail
}

func (w *waitWorld) want(when, state string, pass int, detail string) {
	w.t.Helper()
	s, p, d := w.state()
	if s != state || p != pass || !strings.Contains(d, detail) || detail == "" && d != "" {
		w.t.Fatalf("%s: state %q pass %d (%q), want %q pass %d with %q", when, s, p, d, state, pass, detail)
	}
}

// A copy a person ordered while the agent updates itself said "the copy
// starts when it is back", and nothing started it: only a schedule or an
// automatic try that was due did.
func TestCopyAskedDuringAnAgentUpdateStartsAfterIt(t *testing.T) {
	w := newWaitWorld(t, "2026.12.20.0900")
	if c := w.polls(); len(c) != 1 || c[0] != "update" {
		t.Fatalf("the older agent was not asked to update itself: %v", c)
	}
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.want("while it updates itself", "synced", 1, "is updating itself to 2026.12.24.0900")
	w.enrol("2026.12.24.0900")
	w.m.schedulerTick()
	w.want("after the update", "syncing", 2, "")
	if c := w.polls(); len(c) != 1 || c[0] != "sync" {
		t.Fatalf("the agent got %v", c)
	}
}

// leaves: the agent's open call for work is cut, and none follows: its program ended, or its
// line did.
func (w *waitWorld) leaves() {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := w.m.pollCtx(ctx, w.src.ID, w.src.Secret, nodeWord{}, time.Minute); err == nil {
		w.t.Fatal("a call that was cut had an answer")
	}
}

// A copy asked for right after the program that reads its source ended stood as running with
// nothing read for three minutes and failed. It waits for that program, for as long as it
// takes, and its next call for work has the order.
func TestACopyWaitsForASourceThatLeft(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	server := func(yes bool) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		if w.src.Machine.OS = "Windows 11 Pro"; yes {
			w.src.Machine.OS = "Windows Server 2022"
		}
	}
	server(true)
	w.leaves()
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	const line = "waits: the hcimig that reads files01 was ended, or lost its connection, at "
	w.want("nobody is there", "synced", 1, line)
	w.m.schedulerTick()
	w.want("a round later", "synced", 1, "; this copy starts by itself when it reports in. If it was ended by hand, start it again there")
	w.m.mu.Lock()
	w.src.LastSeen, w.src.cutAt = w.src.LastSeen.Add(-time.Hour), w.src.cutAt.Add(-time.Hour)
	w.m.mu.Unlock()
	w.clock(time.Hour)
	w.m.schedulerTick()
	w.want("an hour later", "synced", 1, line)
	if c := w.polls(); len(c) != 1 || c[0] != "sync" {
		t.Fatalf("it is back and was told %v", c)
	}
	w.want("it is back", "syncing", 2, "")

	// Another call came in after the one that was cut: it is there.
	w = newWaitWorld(t, "2026.12.24.0900")
	server(true)
	w.leaves()
	w.polls()
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.want("it is there", "syncing", 2, "")

	// A PC goes to sleep or is switched off: that has a wait of its own (away.go).
	w = newWaitWorld(t, "2026.12.24.0900")
	server(false)
	w.leaves()
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.want("a PC", "syncing", 2, "")
}

// A cutover did not happen, the source starts again the services that were stopped for it,
// which can take minutes, and a manager that was updated meanwhile told its older agent to
// update itself: the agent ended in the middle of that, and the rest of them stayed stopped
// until the new one had asked. The update waits for the agent's word that they run.
func TestAnAgentIsUpdatedWhenItsServicesRunAgain(t *testing.T) {
	stopped := func() *waitWorld {
		w := newWaitWorld(t, "2026.12.20.0900")
		w.m.mu.Lock()
		w.src.Knows = []string{KnowsServices}
		w.j.State, w.j.SrcServices, w.j.SrcSvcStopped = "failed", []string{"MSSQLSERVER"}, []string{"MSSQLSERVER"}
		w.m.mu.Unlock()
		return w
	}
	told := func(w *waitWorld, when, want string) {
		t.Helper()
		if got := strings.Join(w.polls(), " "); got != want {
			t.Fatalf("%s: the agent is told %q, want %q", when, got, want)
		}
	}
	w := stopped()
	w.m.schedulerTick()
	told(w, "the cutover did not happen", "start-services")
	told(w, "it starts them", "")
	if err := w.act("update-agent", ""); err == nil || !strings.Contains(err.Error(), "services on it are being started again") {
		t.Errorf("a person orders the update meanwhile: %v", err)
	}
	w.says(Report{Pass: 1, Services: &ServicesReport{Back: true, Started: []string{"MSSQLSERVER"}}})
	told(w, "they run", "update")

	// Its migration is removed from hcimig: the same, for as long as the start may take.
	w = stopped()
	if err := w.act("delete", ""); err != nil {
		t.Fatal(err)
	}
	told(w, "removed", "start-services")
	told(w, "removed, and it starts them", "")
	w.clock(svcAskMost + time.Second)
	told(w, "a quarter of an hour later", "update")
}

// clock moves the manager's clock forward.
func (w *waitWorld) clock(d time.Duration) {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	now := w.m.now
	w.m.now = func() time.Time { return now().Add(d) }
}

// stopUnheard: a copy runs, a person stops it, and the source does not
// confirm in time: the manager closes it (stopPass, after stopWait).
func (w *waitWorld) stopUnheard() {
	w.t.Helper()
	if err := w.act("sync", ""); err != nil {
		w.t.Fatal(err)
	}
	w.want("the copy", "syncing", 2, "")
	if err := w.act("stop", ""); err != nil {
		w.t.Fatal(err)
	}
	w.m.mu.Lock()
	w.m.passStopped(w.j, false, "")
	w.m.mu.Unlock()
	w.want("closed without the source's word", "synced", 2, "stopped by a person")
	w.polls() // it takes the copy and the stop
}

func (w *waitWorld) log() string {
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	return strings.Join(w.j.Log, "\n")
}

// The site of 2026-12-23: a copy stopped at 13:50:50, the source free at
// 13:53:24. The update asked for in between was refused and not asked for
// again for an hour, and a copy ordered in between ended "still busy".
func TestCopyAfterAStopWaitsUntilTheSourceIsFree(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.stopUnheard()
	w.m.cfg.Version = "2026.12.24.1000" // the manager was updated meanwhile
	if c := w.polls(); len(c) != 0 {
		t.Fatalf("the agent was asked for something while it still ends the stopped copy: %v", c)
	}
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.want("ordered too early", "synced", 2, "is still ending the copy that was stopped at")
	w.m.schedulerTick()
	if c := w.polls(); len(c) != 0 {
		t.Fatalf("the source was asked before it was free: %v", c)
	}
	// It says that the stopped copy is over: the older agent updates itself
	// first, the copy follows on the new one.
	w.says(Report{Pass: 2, Done: true, Stopped: true, Error: "stopped by the operator"})
	w.want("the agent updates itself first", "synced", 2, "is updating itself to 2026.12.24.1000")
	if c := w.polls(); len(c) != 1 || c[0] != "update" {
		t.Fatalf("the agent got %v", c)
	}
	w.enrol("2026.12.24.1000")
	w.want("on the new agent", "syncing", 3, "")
	if c := w.polls(); len(c) != 1 || c[0] != "sync" {
		t.Fatalf("the agent got %v", c)
	}
}

// Without an update to wait for, the copy starts with the source's word, and
// a source that says nothing is asked again after sourceAskAgain.
func TestSourceThatSaysNothingIsAskedAgain(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.stopUnheard()
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.want("ordered too early", "synced", 2, "waits: ")
	w.clock(sourceAskAgain + time.Second)
	w.m.schedulerTick()
	w.want("asked again", "syncing", 3, "")
	// Still busy: that order is withdrawn, nothing counts as failed.
	w.says(Report{Pass: 3, Done: true, Error: SourceBusy + ": it is releasing the previous copy's snapshot or checkpoint, since 13:51:02 UTC (2m30s)"})
	w.want("refused", "synced", 2, "is still busy with an earlier copy (it is releasing the previous copy's snapshot")
	w.m.schedulerTick()
	w.want("not asked at once", "synced", 2, "waits: ")
	// A word on a pass before the one it still ends says nothing about it.
	w.says(Report{Pass: 1, Done: true, Error: "late"})
	w.want("an older word", "synced", 2, "waits: ")
	w.says(Report{Pass: 2, Done: true, Stopped: true, Error: "stopped by the operator"})
	w.want("the source is free", "syncing", 3, "")
	w.m.mu.Lock()
	n, passes := w.m.Nodes[w.src.ID].ending, len(w.j.Passes)
	w.m.mu.Unlock()
	if n != nil || passes != 3 {
		t.Fatalf("mark %+v, %d pass records", n, passes)
	}
}

// A copy that waits for its source is taken back by stop and by pause, and a
// source that is offline when its time comes ends the wait with a reason.
func TestCopyThatWaitsForItsSourceCanBeTakenBack(t *testing.T) {
	for _, how := range []string{"stop", "pause"} {
		w := newWaitWorld(t, "2026.12.24.0900")
		w.stopUnheard()
		if err := w.act("sync", ""); err != nil {
			t.Fatal(err)
		}
		if err := w.act(how, ""); err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		w.says(Report{Pass: 2, Done: true, Stopped: true, Error: "stopped by the operator"})
		w.m.schedulerTick()
		if s, p, d := w.state(); s != "synced" || p != 2 || strings.HasPrefix(d, "waits") {
			t.Fatalf("after %s: %q pass %d %q", how, s, p, d)
		}
	}
	w := newWaitWorld(t, "2026.12.24.0900")
	w.stopUnheard()
	if err := w.act("sync", ""); err != nil {
		t.Fatal(err)
	}
	w.m.mu.Lock()
	w.m.Nodes[w.src.ID].LastSeen = time.Now().Add(-time.Hour)
	w.m.mu.Unlock()
	w.clock(sourceAskAgain + time.Second)
	w.m.schedulerTick()
	const away = "waits: the PC may be asleep or switched off; this copy starts by itself when it is back"
	w.want("its program may be starting again", "synced", 2, away)
	w.clock(3 * 24 * time.Hour)
	w.m.schedulerTick()
	w.want("gone", "synced", 2, away)
	w.m.mu.Lock()
	w.m.Nodes[w.src.ID].LastSeen = time.Now()
	w.m.mu.Unlock()
	w.m.schedulerTick()
	w.want("back", "syncing", 3, "")
}

// A cutover ordered right after a stop waits the same way and starts by
// itself; it can be taken back like a planned one. A final copy that the
// source refuses goes back to that wait.
func TestCutoverAfterAStopWaitsUntilTheSourceIsFree(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.stopUnheard()
	w.m.cfg.Version = "2026.12.24.1000"
	if err := w.act("cutover", ""); err != nil {
		t.Fatal(err)
	}
	plan := func() (bool, string) {
		w.m.mu.Lock()
		defer w.m.mu.Unlock()
		return w.j.CutoverPlan != nil, w.j.PlanWait
	}
	if on, why := plan(); !on || !strings.Contains(why, "is still ending the copy that was stopped at") {
		t.Fatalf("the cutover: planned %v, %q\n%s", on, why, w.log())
	}
	w.m.schedulerTick()
	w.want("while the source is busy", "synced", 2, "stopped by a person")
	// Free: the cutover goes before the agent's update.
	w.says(Report{Pass: 2, Done: true, Stopped: true, Error: "stopped by the operator"})
	if c := w.polls(); len(c) != 0 {
		t.Fatalf("asked for %v before the cutover that waits", c)
	}
	w.m.schedulerTick()
	s, p, _ := w.state()
	if on, _ := plan(); on || p != 3 || s != "syncing" && s != "cutover" {
		t.Fatalf("the cutover did not start: %q pass %d, planned %v\n%s", s, p, on, w.log())
	}
}

// A final copy that the source refuses as busy has changed nothing: the
// cutover goes back to its wait instead of failing.
func TestFinalCopyRefusedAsBusyWaits(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.m.mu.Lock()
	err := w.m.startPass(w.j, true)
	w.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	w.want("the final copy", "cutover", 2, finalRunning)
	w.says(Report{Pass: 2, Done: true, Error: SourceBusy + ": hcimig on it is updating itself"})
	w.m.mu.Lock()
	on, why := w.j.CutoverPlan != nil, w.j.PlanWait
	w.m.mu.Unlock()
	if s, p, d := w.state(); s != "synced" || p != 1 || d != "" || !on || !strings.Contains(why, "updating itself") {
		t.Fatalf("after the refusal: %q pass %d, %q, planned %v (%q)", s, p, d, on, why)
	}
	// A machine that has no good copy yet cannot wait as a planned cutover:
	// the person is told, and nothing is left behind.
	w = newWaitWorld(t, "2026.12.24.0900")
	w.m.mu.Lock()
	w.j.State, w.j.Passes, w.j.PassNo = "ready", nil, 0
	err = w.m.startPass(w.j, true)
	w.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	w.says(Report{Pass: 1, Done: true, Error: SourceBusy})
	w.want("no copy yet", "ready", 0, "the cutover was not started, and nothing was changed: the source files01 is still busy with an earlier copy. Ask for it again")
}

// An agent that answers "not now" to an update because a copy runs there is
// asked again when it is free; the try does not count.
func TestUpdatePutOffByACopyIsAskedAgain(t *testing.T) {
	w := newWaitWorld(t, "2026.12.20.0900")
	if c := w.polls(); len(c) != 1 || c[0] != "update" {
		t.Fatalf("first: %v", c)
	}
	w.m.mu.Lock()
	_, err := w.m.installReport(w.src, &InstallReport{Phase: "update-failed", Version: w.m.cfg.Version, Reason: SourceBusy + ": that copy runs since 13:50:50 UTC (35s)"}, time.Now())
	w.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if c := w.polls(); len(c) != 0 {
		t.Fatalf("asked again while it is busy: %v", c)
	}
	w.says(Report{Pass: 1, Done: true, Stopped: true, Error: "stopped by the operator"})
	if c := w.polls(); len(c) != 1 || c[0] != "update" {
		t.Fatalf("when it is free: %v", c)
	}
	w.m.mu.Lock()
	u := *w.m.Nodes[w.src.ID].Updating
	w.m.mu.Unlock()
	if u.Tries != 1 || u.Error != "" {
		t.Fatalf("the try that was put off counts: %+v", u)
	}
}

// The order outlives a restart of the manager, and a scheduled copy that
// waits does not say every round that it started.
func TestWaitForTheSourceIsKeptAndQuiet(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.stopUnheard()
	w.m.mu.Lock()
	w.j.IntervalMin, w.j.NextSync = 30, time.Now().Add(-time.Minute)
	w.m.mu.Unlock()
	for i := 0; i < 5; i++ {
		w.m.schedulerTick()
	}
	w.want("due while the source is busy", "synced", 2, "waits: ")
	if n := strings.Count(w.log(), "scheduled copy started"); n != 0 {
		t.Fatalf("%d lines say that a copy started that waits", n)
	}
	b, err := json.Marshal(w.j)
	if err != nil {
		t.Fatal(err)
	}
	var back Job
	if err := json.Unmarshal(b, &back); err != nil || back.SourceWait == nil {
		t.Fatalf("not kept in the state: %v %v", err, back.SourceWait)
	}
}

// A source is shut down or restarted in the middle of its copy, for an update: its program is told to
// stop, says so with the end of the copy and is gone. The copy goes back to its place and starts when
// the program is back, at once and however often that happens: nothing failed, and no person is asked.
// A PC that its user switches off at the end of the day waits in its own words (away.go).
func TestACopyGoesOnAfterItsSourceWasShutDown(t *testing.T) {
	const said = "this program was told to stop while the copy ran: the copy is cut off here and nothing is retried"
	for _, c := range []struct{ os, line string }{
		{"Windows Server 2022", "waits: the hcimig that reads files01 was ended, or lost its connection, at "},
		{"Windows 11 Pro", "waits: the PC may be asleep or switched off"},
	} {
		w := newWaitWorld(t, "2026.12.24.0900")
		os := func() {
			w.m.mu.Lock()
			w.src.Machine.OS = c.os
			w.m.mu.Unlock()
		}
		os()
		if err := w.act("sync", ""); err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 5; i++ {
			pass := 1 + i
			w.want(c.os+": it runs", "syncing", pass, "")
			w.polls()
			w.says(Report{Pass: pass, Done: true, Error: said})
			w.polls() // its last call for work, before it ends
			w.want(c.os+": it was shut down", "failed", pass, c.line)
			w.m.schedulerTick()
			w.want(c.os+": a round later", "failed", pass, c.line)
			w.m.mu.Lock()
			if w.src.online() || w.j.RetryNo != 0 && w.j.RetryWhy == "" || w.j.Passes[len(w.j.Passes)-1].Error != endedThere {
				t.Fatalf("%s: it counts as there %v, try %d, and its copy ended with: %s", c.os, w.src.online(), w.j.RetryNo, w.j.Passes[len(w.j.Passes)-1].Error)
			}
			w.m.mu.Unlock()
			up := func(sec int64) {
				t.Helper()
				if _, err := w.m.register(&RegisterReq{ID: w.src.ID, Secret: w.src.Secret, Kind: "agent", Name: "files01", Version: "2026.12.24.0900", Service: true, Up: sec,
					Machine: &inventory.Machine{Hostname: "files01", Platform: "windows", OS: c.os, NICs: []inventory.NIC{{Name: "Ethernet0", MAC: "00:50:56:00:00:41"}}}}, "192.0.2.41"); err != nil {
					t.Fatal(err)
				}
			}
			up(20)
			w.m.schedulerTick()
			if c.os == "Windows 11 Pro" { // it has a moment to say itself that it goes on
				w.m.mu.Lock()
				at := time.Now().Add(-time.Second)
				if w.j.RetryAt == nil {
					t.Fatalf("a PC, %d: %s", i, w.j.Detail)
				}
				w.j.RetryAt = &at
				w.m.mu.Unlock()
				w.m.schedulerTick()
			}
		}
		w.want(c.os+": and on", "syncing", 7, "")
	}

	// Its cutover follows: tried again as after a line that broke, and given up in the end. The source
	// is known to be away at once.
	w := newWaitWorld(t, "2026.12.24.0900")
	w.m.mu.Lock()
	w.src.Machine.OS = "Windows Server 2022"
	if err := w.m.startPass(w.j, true); err != nil {
		t.Fatal(err)
	}
	w.m.mu.Unlock()
	w.says(Report{Pass: 2, Done: true, Error: said})
	w.want("the final copy", "failed", 2, endedThere+" \u2014 trying again at ")
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	if w.src.online() || !w.j.RetryFinal || w.j.QueuedAt != nil || w.j.RetryNo != 1 {
		t.Errorf("the final copy: there %v, tried again as a final one %v, in the line %v, try %d", w.src.online(), w.j.RetryFinal, w.j.QueuedAt, w.j.RetryNo)
	}
	// A program that is still heard after that lives on.
	w.src.LastSeen = time.Now()
	w.src.stopped = time.Now().Add(-stopGrace - time.Second)
	if !w.src.online() || w.src.left() != "" {
		t.Errorf("heard since: there %v: %s", w.src.online(), w.src.left())
	}
}
