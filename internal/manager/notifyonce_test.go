package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// One problem is told once: a job that failed before the watch began is
// not told when its source, offline meanwhile, reports again and the row's
// cause turns back to the failure (the lab, 2026-12-10: a job failed on
// 12-05 was sent as machine.failed 39 s after its reader enrolled again).
// Once the machine is fine again, its next failure is news.
func TestNotifyOldProblemIsNotNewWhenItsCauseChanges(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(-48 * time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "failed", FailedStep: "finalize", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{Start: time.Now().Add(-48 * time.Hour), Seconds: 5}}}
	m.Jobs["a"] = j
	m.save()
	m.mu.Unlock()
	now := time.Now()
	m.testWatch(now)
	m.notifyFlush()
	m.ntf.wg.Wait()
	// The source reports again: the row is the old failure again.
	m.mu.Lock()
	src.LastSeen = time.Now().Add(time.Hour)
	m.save()
	m.mu.Unlock()
	for i := 1; i <= 3; i++ {
		m.testWatch(now.Add(time.Duration(i) * 11 * time.Minute))
	}
	m.notifyFlush()
	m.ntf.wg.Wait()
	if msgs := h.msgs(t); len(msgs) != 0 {
		t.Fatalf("an old problem was told as new: %+v", msgs)
	}
	// A copy runs (the machine is fine), then fails anew: told.
	m.mu.Lock()
	j.State, j.FailedStep = "syncing", ""
	m.save()
	m.mu.Unlock()
	m.testWatch(now.Add(40 * time.Minute))
	m.mu.Lock()
	j.State, j.FailedStep = "failed", "pass.done"
	m.save()
	m.mu.Unlock()
	m.testRound()
	if msgs := h.msgs(t); len(msgs) != 1 || msgs[0].Kind != "machine.failed" {
		t.Fatalf("the new failure: %+v", msgs)
	}
}

// What is over when the gathered events are sent is not sent: a cutover
// held by the hook before the start, started by a person before the
// message went out, is told as cut over only (the lab, 2026-12-10: the
// "held" message came 15 s after the start, with "cutover.done").
func TestNotifyDoesNotSendAStateThatIsOver(t *testing.T) {
	h := newHookSrv(t)
	m, _, _ := notifyTestManager(t, h, nil)
	old := notifyRetry
	notifyRetry = []time.Duration{0}
	defer func() { notifyRetry = old }()
	m.mu.Lock()
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now().Add(time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes["s"] = src
	j := &Job{ID: "a", Name: "a", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
		Passes: []Pass{{OK: true, Start: time.Now(), Seconds: 5}}}
	m.Jobs["a"] = j
	m.save()
	m.mu.Unlock()
	m.testRound()
	m.mu.Lock()
	j.State, j.FailedStep = "failed", "hook.before-start"
	m.save()
	m.mu.Unlock()
	m.testWatch(time.Now())
	m.ntf.mu.Lock()
	queued := len(m.ntf.queue)
	m.ntf.mu.Unlock()
	if queued != 1 {
		t.Fatalf("the hold was not gathered (%d)", queued)
	}
	m.mu.Lock()
	j.State, j.FailedStep = "done", ""
	m.save()
	m.mu.Unlock()
	m.testRound()
	msgs := h.msgs(t)
	if len(msgs) != 1 || msgs[0].Kind != "cutover.done" {
		t.Fatalf("sent: %+v", msgs)
	}
}

// A source is silent since the afternoon, and at night its planned cutover does not start: that
// is told too, once, also when the source was silent already as the manager was started.
func TestNotifySaysThatTheCutoverOfASilentSourceDidNotStart(t *testing.T) {
	for _, before := range []bool{false, true} {
		h := newHookSrv(t)
		m, _, _ := notifyTestManager(t, h, nil)
		old := notifyRetry
		notifyRetry = []time.Duration{0}
		defer func() { notifyRetry = old }()
		now := time.Now()
		look := func(at time.Time) {
			m.testWatch(at)
			m.notifyFlush()
			m.ntf.wg.Wait()
		}
		change := func(f func(j *Job, src *Node)) {
			m.mu.Lock()
			f(m.Jobs["a"], m.Nodes["s"])
			m.save()
			m.mu.Unlock()
		}
		m.mu.Lock()
		m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: now, wake: make(chan struct{}, 1)}
		m.Jobs["a"] = &Job{ID: "a", Name: "web01", SourceNode: "s", State: "synced", Destination: "manual", Spec: &dest.VMSpec{Name: "a"},
			Passes: []Pass{{OK: true, Start: now, Seconds: 5}}}
		if before {
			m.Nodes["s"].LastSeen = now.Add(-time.Hour)
		}
		m.save()
		m.mu.Unlock()
		look(now)
		change(func(_ *Job, src *Node) { src.LastSeen = now.Add(-time.Hour) })
		look(now.Add(time.Minute))
		look(now.Add(12 * time.Minute))
		change(func(j *Job, _ *Node) {
			j.PlanMissed = &PlanMiss{At: now.Add(time.Hour), When: now.Add(2 * time.Hour), Why: "the source is not reporting in"}
		})
		look(now.Add(2 * time.Hour))
		look(now.Add(3 * time.Hour))
		change(func(_ *Job, src *Node) { src.LastSeen = now.Add(24 * time.Hour) }) // it is there again: no news of the cutover
		look(now.Add(4 * time.Hour))
		var got []string
		for _, x := range h.msgs(t) {
			got = append(got, x.Kind+" "+x.Category)
			if x.Kind == "cutover.missed" && !strings.Contains(x.Text, "web01: its cutover did not start: the source is not reporting in.") {
				t.Errorf("silent before the start %v: %s", before, x.Text)
			}
		}
		want := "source.offline offline, cutover.missed problem"
		if before {
			want = "cutover.missed problem"
		}
		if s := strings.Join(got, ", "); s != want {
			t.Errorf("silent before the start %v: told %q, want %q", before, s, want)
		}
	}
}

// A machine whose check after the cutover found something is told to a person once: "migrated, needs
// a look" says that it is cut over too. A program that takes the webhook goes by the kinds and gets
// both, and so does one who asked for finished cutovers only.
func TestNotifyTellsACutoverThatNeedsALookOnce(t *testing.T) {
	h := newHookSrv(t)
	f := newSMTPFake(t, h, false, "")
	m, srv, _ := notifyTestManager(t, h, nil)
	mail := func(to string, events ...string) {
		if code, out := api(t, m, srv, "POST", "/api/notifications", map[string]interface{}{"destination": map[string]interface{}{"name": to, "kind": "email",
			"host": "127.0.0.1", "port": f.port(), "tls": "none", "from": "hcimig@example.invalid", "to": []string{to + "@example.invalid"}, "events": events}}); code != 200 {
			t.Fatalf("%s: %d %v", to, code, out)
		}
	}
	mail("all", "problem", "cutover-done")
	mail("done", "cutover-done")
	const why = "1 warning from the adaptation"
	m.notifyPush(notifyEvent{Kind: "check.look", Category: "problem", ID: "a", Name: "app-01", Text: "migrated, needs a look: " + why},
		notifyEvent{Kind: "cutover.done", Category: "cutover-done", ID: "a", Name: "app-01", Detail: why},
		notifyEvent{Kind: "cutover.done", Category: "cutover-done", ID: "b", Name: "db-01"})
	m.notifyFlush()
	m.ntf.wg.Wait()
	got := map[string]string{}
	mails, _ := f.got()
	for _, x := range mails {
		who := strings.TrimSuffix(strings.Trim(x.to[0], "<>"), "@example.invalid")
		for _, l := range strings.Split(x.data, "\n") {
			if strings.HasPrefix(l, "Subject: ") {
				got[who] += strings.TrimSpace(strings.TrimPrefix(l, "Subject: [hcimig] ")) + "|"
			}
		}
	}
	if want := "app-01: migrated, needs a look: " + why + "|db-01 is cut over|"; got["all"] != want {
		t.Errorf("one who wants all is told %q, want %q", got["all"], want)
	}
	if !strings.Contains(got["done"], "app-01, db-01") {
		t.Errorf("one who wants finished cutovers is told %q", got["done"])
	}
	kinds := map[string]int{}
	for _, x := range h.msgs(t) {
		kinds[x.Kind] += x.Count
	}
	if kinds["check.look"] != 1 || kinds["cutover.done"] != 2 {
		t.Errorf("the webhook gets %v", kinds)
	}
}
