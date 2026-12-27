package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

func recordOnce(t *testing.T, j *Job, words string) {
	t.Helper()
	if n := recordHas(j, words); n != 1 {
		t.Fatalf("the record says %d times %q:\n%s", n, words, strings.Join(j.Log, "\n"))
	}
}

// levelOf: how the last event with these words is recorded.
func levelOf(m *Manager, words string) (level string) {
	for _, e := range m.tr.Recent(1000) {
		if strings.Contains(e.Msg, words) {
			level = e.Level
		}
	}
	return level
}

// order starts a copy of j, or its cutover, and returns what its reader is told.
func (r *backRig) order(final bool) Command {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.src.LastSeen = time.Now()
	if final {
		r.m.cutoverBegins(r.j)
	}
	if err := r.m.startPass(r.j, final); err != nil {
		r.t.Fatal(err)
	}
	c := lastCmdLocked(r.src)
	r.src.queue = nil
	return c
}

func (r *backRig) ends(err string) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.passDone(r.j, nil, err)
}

// Windows installs its updates while it shuts down: its reader says every half
// minute that the source is still on and works. The line says it with the time, the
// record once, and the copy is not taken for a dead one.
func TestASourceThatIsStillShuttingDown(t *testing.T) {
	r := newBackRig(t, "shutdown")
	j := r.j
	r.says(Report{OffWait: &OffWait{S: 300, Works: true, Load: "0.9 processors busy, 85 writes/s"}})
	s := j.SrcShutting
	if s == nil || !s.Since.Equal(r.clk.now().UTC().Add(-5*time.Minute)) || s.Then != "final-copy" || s.Until != nil {
		t.Fatalf("heard after five minutes: %+v", s)
	}
	since := s.Since
	r.line("within the usual time", shutsFirst)
	r.clk.add(7 * time.Minute)
	j.srcShutUntil = time.Time{}
	for i := 0; i < 2; i++ {
		// (Rounded seconds do not move when it was told.)
		r.says(Report{OffWait: &OffWait{S: 719, Works: true, Load: "0.9 processors busy, 85 writes/s"}})
	}
	r.line("it works on", "the source was told to shut down at "+clockAt(since)+" and is still on; its system still works. The final copy begins when it is off")
	recordOnce(t, j, "still works (0.9 processors busy, 85 writes/s). The final copy begins when it is off")
	if !j.SrcShutting.Since.Equal(since) {
		t.Fatalf("told at %v, now %v", since, j.SrcShutting.Since)
	}
	r.m.mu.Lock()
	if why := r.m.passDeadCause(j, time.Now().Add(srcShutAllow-time.Minute)); why != "" {
		t.Fatalf("called dead while it works: %s", why)
	}
	r.m.mu.Unlock()
	r.says(Report{OffWait: &OffWait{S: 720}})
	r.line("it does nothing now", shutsFirst, "still works")
	r.clk.add(20 * time.Minute)
	r.says(Report{SourceOff: true})
	if j.SrcShutting != nil || j.SrcCut != nil || j.switchedOff() != "shut down" {
		t.Fatalf("off: %+v, %+v", j.SrcShutting, j.SrcCut)
	}
	r.line("off", finalRunning+" (the source is off)")
	recordOnce(t, j, "the source is off: its system ended by itself, 32 min after it was told to shut down")
	// Reports can overtake each other.
	r.says(Report{OffWait: &OffWait{S: 1910, Works: true}})
	if j.SrcShutting != nil {
		t.Fatal("still shutting down, by a word from before it was off")
	}
}

// After an hour somebody is told, once for each such wait, what it waits for and what
// a person can do: nobody sits in front of the page for so long.
func TestAnHourOfShuttingDownIsTold(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.m.ntf.running = true // as if somebody were to be told: the queue shows it
	told := func(what string, want ...string) {
		t.Helper()
		r.m.ntf.mu.Lock()
		defer r.m.ntf.mu.Unlock()
		var got []string
		for _, ev := range r.m.ntf.queue {
			if ev.Kind == "source.shutting-down" && ev.Category == "problem" && ev.ID == r.j.ID {
				got = append(got, ev.Text)
			}
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%s: told\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	const first = `the source was told to shut down an hour ago and is still on. Its system still works: it may be installing updates. `
	const can = `Wait, or press "Switch it off now" on the machine's page: what its system has not finished is lost then`
	says := func(d time.Duration, works bool) {
		t.Helper()
		r.says(Report{OffWait: &OffWait{S: int(d / time.Second), Works: works}})
	}
	says(59*time.Minute, true)
	told("before the hour")
	r.clk.add(2 * time.Minute)
	says(61*time.Minute, false)
	told("it does nothing just now")
	says(61*time.Minute, true)
	says(61*time.Minute+30*time.Second, true)
	one := first + "The final copy begins when it is off. " + can
	told("after the hour, once", one)
	// Its reader says nothing for a while and comes back: the same wait.
	r.clk.add(offWaitHeard)
	r.m.mu.Lock()
	r.m.srcShutTick(r.j)
	r.m.mu.Unlock()
	if r.j.SrcShutting != nil {
		t.Fatal("still shutting down, and nobody says so")
	}
	says(64*time.Minute+2*time.Second, true)
	told("the same wait, after its reader was silent", one)
	// The manager was started again: the same wait.
	r.j.offTold = time.Time{}
	says(65*time.Minute, true)
	told("the same wait, after the manager was started again", one)
	// Another cutover, with a time that is over soon.
	r.says(Report{SourceOff: true})
	r.clk.add(24 * time.Hour)
	until := r.clk.now().UTC().Add(30 * time.Minute)
	r.m.mu.Lock()
	r.j.SrcOffFinal, r.j.CutoverUntil = "", &until
	r.m.mu.Unlock()
	says(62*time.Minute, true)
	told("the next one", one, first+"The final copy begins when it is off, but not after "+clockAt(until)+". "+can)
}

// One that was off within the usual time: nothing is said of how.
func TestASourceThatWentOffSoon(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.says(Report{OffWait: &OffWait{S: 60, Works: true}})
	r.says(Report{SourceOff: true})
	if n := recordHas(r.j, "ended by itself") + recordHas(r.j, "told to shut down at"); n != 0 {
		t.Fatalf("said %d times:\n%s", n, strings.Join(r.j.Log, "\n"))
	}
}

// How a source went off whose power was cut: never "it was shut down".
func TestAPowerCutIsNoShutdown(t *testing.T) {
	for _, c := range []struct {
		cut  PowerCut
		want string
	}{
		{PowerCut{platform.CutLate, 640}, "its power was cut after 11 min, because its system did not end by itself"},
		{PowerCut{platform.CutUnasked, 4}, "its power was cut, because its system could not be asked to shut down"},
		{PowerCut{platform.CutOrdered, 2460}, "its power was cut after 41 min, as a person ordered"},
		{PowerCut{platform.CutOrdered, 20}, "its power was cut within a minute, as a person ordered"},
	} {
		if got := c.cut.String(); got != c.want {
			t.Errorf("%+v: %q", c.cut, got)
		}
	}
	r := newBackRig(t, "shutdown")
	j, cut := r.j, &PowerCut{platform.CutLate, 640}
	r.says(Report{SourceOff: true, SourceCut: cut})
	r.says(Report{SourceOff: true, SourceCut: cut}) // its reader repeats its word until it is answered
	recordOnce(t, j, "the source is off: its power was cut after 11 min, because its system did not end by itself")
	ordered := PowerCut{platform.CutOrdered, 2460}
	r.m.mu.Lock()
	r.m.srcWentOff(&Job{ID: "j2"}, &ordered)
	r.m.mu.Unlock()
	for words, want := range map[string]string{"did not end by itself": trace.Warn, "as a person ordered": trace.Info} {
		if got := levelOf(r.m, words); got != want {
			t.Errorf("%q is recorded as %q, want %q", words, got, want)
		}
	}
	if s := j.offBefore(); strings.Contains(s, "was shut down") || !strings.Contains(s, offFirstMark) || !strings.HasSuffix(s, cut.String()) {
		t.Errorf("the record: %q", s)
	}
	r.m.mu.Lock()
	held := srcHeldSaid(j, "")
	j.CutSrc = "off"
	for _, said := range []string{held, r.m.heldSrcState(j), j.offWord("shutdown")} {
		if strings.Contains(said, "shut down") || !strings.Contains(said, "switched off") {
			t.Errorf("while the cutover waits: %q", said)
		}
	}
	j.CutSrc = ""
	r.m.mu.Unlock()
	// The cutover does not happen, and its reader is away.
	r.says(Report{Done: true, Error: adaptFailed})
	r.round(false)
	r.line("its reader is away", "The source is still off: its power was cut, and", "was shut down")
	r.want("it is back", []string{"start-source"}, "is started again through its platform")
	// The next cutover: nothing was cut yet.
	r.m.mu.Lock()
	r.m.cutoverBegins(j)
	r.m.mu.Unlock()
	if j.SrcCut == nil || !j.SrcOffFirst {
		t.Fatalf("not heard to run again, so still off by that cut: %+v, off first %v", j.SrcCut, j.SrcOffFirst)
	}
	j.SrcOffFirst = false
	r.m.mu.Lock()
	r.m.cutoverBegins(j)
	r.m.mu.Unlock()
	if j.SrcCut != nil {
		t.Fatalf("%+v is said of the next cutover", j.SrcCut)
	}
}

// For how long the reader may wait: until the final copy would not begin by itself
// any more. A cutover that a person started without a window: while it works.
func TestHowLongASourceMayTakeToShutDown(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.ends(adaptFailed)
	now := r.clk.now()
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	for _, c := range []struct {
		name  string
		plan  *time.Time
		wave  *Wave
		asked *time.Time
		want  int
	}{
		{"a person started it", nil, nil, at(0), offWaitAny},
		{"planned", at(-10 * time.Minute), nil, nil, int((cutoverPlanGrace - 10*time.Minute) / time.Second)},
		{"in its wave's window", nil, &Wave{Name: "w", WindowStart: at(-time.Hour), WindowEnd: at(25 * time.Minute)}, at(0), 1500},
		{"its window is over", nil, &Wave{Name: "w", WindowStart: at(-time.Hour), WindowEnd: at(-time.Minute)}, at(-2 * time.Minute), 1},
	} {
		r.m.mu.Lock()
		r.j.CutoverFor, r.j.CutoverAsked, r.j.Wave, r.m.Waves = c.plan, c.asked, "", map[string]*Wave{}
		if c.wave != nil {
			r.j.Wave, r.m.Waves["w"] = "w", c.wave
		}
		if got := r.m.offTime(r.j); got != c.want {
			t.Errorf("%s: %d s, want %d", c.name, got, c.want)
		}
		r.m.mu.Unlock()
	}
	// The order has it, and the page hears until when.
	r.m.mu.Lock()
	r.j.Wave, r.j.CutoverAsked, r.j.CutoverFor = "", nil, at(-10*time.Minute)
	r.m.mu.Unlock()
	if c := r.order(true); !c.ShutdownFirst || c.OffWait != 3000 {
		t.Fatalf("ordered: %+v", c)
	}
	r.clk.add(20 * time.Minute)
	r.says(Report{OffWait: &OffWait{S: 1200, Works: true}})
	if u := r.j.SrcShutting.Until; u == nil || !u.Equal(now.Add(50*time.Minute)) {
		t.Fatalf("until %v", u)
	}
	r.line("planned", "The final copy begins when it is off, but not after "+clockAt(now.Add(50*time.Minute)))
	// A copy that is not the final one waits for nothing.
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "nothing"})
	if c := r.order(false); c.Cmd != "sync" || c.ShutdownFirst || c.OffWait != 0 || c.OffTold != 0 {
		t.Fatalf("a copy: %+v", c)
	}
}

// The time of the cutover was over before the source was off. The cutover did not
// happen, nothing is tried again by itself, and the source is started again as soon
// as it is off, however long its shutdown takes.
func TestTheTimeIsOverBeforeTheSourceIsOff(t *testing.T) {
	const over = "the source was still shutting down 58 min after it was told to, when the time of this cutover was over: the final copy did not begin"
	r := newBackRig(t, "shutdown")
	j := r.j
	r.clk.add(58 * time.Minute)
	r.says(Report{OffWait: &OffWait{S: 3480, Works: true}})
	r.says(Report{Done: true, Error: over, SourceDone: "unknown"})
	if j.State != "failed" || j.RetryAt != nil {
		t.Fatalf("%s, tried again at %v", j.State, j.RetryAt)
	}
	r.line("over", over)
	r.m.mu.Lock()
	r.src.LastSeen = time.Now()
	r.m.srcBackOnTick()
	c := lastCmdLocked(r.src)
	r.src.queue = nil
	if why := r.m.sourceComesBack(j); !strings.Contains(why, "still shutting down for the cutover that did not happen") {
		t.Errorf("a copy ordered now waits because: %q", why)
	}
	r.m.mu.Unlock()
	if c.Cmd != "start-source" || c.OffWait != offWaitAny {
		t.Fatalf("its reader is told: %+v", c)
	}
	r.line("over", over)
	r.line("over", "is still on: it is started again through its platform as soon as it is off")
	r.needsPerson(false)
	// Its reader is at it, and says so: the order is not lost.
	for i := 0; i < 2*srcBackTries; i++ {
		r.clk.add(srcBackAgain - time.Minute)
		r.says(Report{OffWait: &OffWait{S: 3480 + int((time.Duration(i+1)*(srcBackAgain-time.Minute))/time.Second), Works: true}})
		if got := r.round(true); len(got) != 0 {
			t.Fatalf("told again while it is at it: %v", got)
		}
	}
	if j.SrcShutting == nil || j.SrcShutting.Then != "source" {
		t.Fatalf("%+v", j.SrcShutting)
	}
	// A new cutover meanwhile: when it was told goes with the order.
	if next := r.order(true); next.OffTold != 3480+2*srcBackTries*240 || next.OffWait != offWaitAny {
		t.Fatalf("told %d s ago, says the order: %+v", next.OffTold, j.SrcOffOrder)
	}
	r.says(Report{SourceWasOff: true})
	if !j.SrcOffFirst || j.SrcWasOff {
		t.Fatalf("found off by the next try: off first %v, off by itself %v", j.SrcOffFirst, j.SrcWasOff)
	}
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "off", SourceOff: true})
	r.want("that one failed too", []string{"start-source"}, "is started again through its platform")
	r.answers(trace.PhOK, "", nil)
	r.want("answered", nil, "The source VM was started again at")
	if j.SrcShutting != nil {
		t.Fatalf("still shutting down: %+v", j.SrcShutting)
	}
}

// The answer to that order never came, and the reader is not there. Nobody knows
// whether the source is off: that is said, and its reader's late word is taken.
func TestItsReaderIsAwayWhileTheSourceShutsDown(t *testing.T) {
	r := newBackRig(t, "shutdown")
	j := r.j
	r.says(Report{OffWait: &OffWait{S: 60, Works: true}})
	r.m.mu.Lock()
	r.m.passStopped(j, false, "")
	r.m.mu.Unlock()
	r.line("a person stopped it", "and is still on: it is started again")
	r.clk.add(offWaitHeard)
	r.m.mu.Lock()
	r.m.srcShutTick(j)
	r.m.mu.Unlock()
	r.line("nothing was heard for minutes", "it is not known whether it did", "still on")
	r.round(false)
	r.line("its reader is silent", "the source may be off: it was told to shut down, and", "still on", "is still off")
	if d := j.SrcDown; j.SrcShutting != nil || d == nil || !d.Wait || !d.Unsure || j.SrcOffOrder == nil {
		t.Fatalf("shutting %+v, down %+v, order %+v", j.SrcShutting, d, j.SrcOffOrder)
	}
	r.needsPerson(true)
	cut := &PowerCut{platform.CutLate, 700}
	r.says(Report{SourceOff: true, SourceCut: cut})
	if !j.SrcOffFirst || j.SrcCut == nil || *j.SrcCut != *cut {
		t.Fatalf("its late word: off first %v, %+v", j.SrcOffFirst, j.SrcCut)
	}
	r.want("its reader is back", []string{"start-source"}, "is started again through its platform")
	// Told to start it, and not answered: the platform says that it runs. It may be
	// at its shutdown yet, so the order stays.
	r = newBackRig(t, "shutdown")
	r.ends(adaptFailed)
	r.want("unheard", []string{"start-source"}, "is started again through its platform")
	r.clk.add(srcBackAgain)
	r.round(false)
	if r.j.SrcDown == nil {
		t.Fatal("a person is not told that nobody answered")
	}
	r.look(SourceLook{On: true, State: "poweredOn"})
	if r.j.SrcBackAsk == nil {
		t.Fatal("the order to start it is dropped while the source may go off yet")
	}
	r.clk.add(srcBackAgain)
	r.m.mu.Lock()
	r.src.LastSeen = time.Now()
	r.m.srcBackOnTick()
	c := lastCmdLocked(r.src)
	r.m.mu.Unlock()
	if c.Cmd != "start-source" || c.OffWait != offWaitAny {
		t.Fatalf("told again: %+v", c)
	}
}

// "Switch it off now": only while the source shuts down for a cutover, as an order
// that ends with that.
func TestAPersonHasThePowerCut(t *testing.T) {
	r := newBackRig(t, "shutdown")
	j := r.j
	refused := func(why string) {
		t.Helper()
		if err := r.m.Action(j.ID, CmdCutPower, ""); err == nil || !strings.Contains(err.Error(), why) || len(r.src.queue) != 0 {
			t.Fatalf("%v; queued %d", err, len(r.src.queue))
		}
	}
	under(r.m, func() { r.src.LastSeen = time.Now() })
	refused("the source is not being shut down now")
	r.says(Report{OffWait: &OffWait{S: 1500, Works: true}})
	under(r.m, func() { r.src.LastSeen = time.Now().Add(-time.Hour) })
	refused("its reader is not reporting in. Switch it off on its own platform")
	// Also while its application group cuts over, and beside a try that waits.
	under(r.m, func() { r.src.LastSeen = time.Now() })
	again := time.Now().Add(time.Minute)
	r.m.mu.Lock()
	j.AppGroup, j.RetryAt = "shop", &again
	r.m.AppGroups = map[string]*AppGroup{"shop": {Name: "shop", Cut: &GroupCut{Phase: "final-copies", Members: map[string]*GroupMember{j.ID: {}}}}}
	r.m.mu.Unlock()
	if err := r.m.Action(j.ID, CmdCutPower, ""); err != nil || j.RetryAt == nil {
		t.Fatalf("%v, tried again at %v", err, j.RetryAt)
	}
	r.m.mu.Lock()
	j.AppGroup, j.RetryAt, r.m.AppGroups = "", nil, nil
	c := lastCmdLocked(r.src)
	if c.Cmd != CmdCutPower || c.Job != j.ID || c.Pass != j.PassNo || !r.m.orderStands(r.src, &c) || j.SrcShutting.CutOrdered == nil {
		t.Fatalf("ordered: %+v, %+v", c, j.SrcShutting)
	}
	r.m.mu.Unlock()
	recordOnce(t, j, "a person ordered the power of the source to be cut")
	// It could not be done: said, and it can be ordered again.
	r.says(Report{OffWait: &OffWait{S: 1530, Works: true, CutFailed: "permission denied"}})
	if s := j.SrcShutting; s.CutOrdered != nil || s.CutFailed != "permission denied" {
		t.Fatalf("%+v", s)
	}
	r.says(Report{OffWait: &OffWait{S: 1560, Works: true}})
	if j.SrcShutting.CutFailed == "" {
		t.Fatal("why it failed is gone with the next word")
	}
	if err := r.m.Action(j.ID, CmdCutPower, ""); err != nil || j.SrcShutting.CutFailed != "" {
		t.Fatalf("%v, %+v", err, j.SrcShutting)
	}
	r.says(Report{SourceOff: true, SourceCut: &PowerCut{platform.CutOrdered, 1600}})
	recordOnce(t, j, "the source is off: its power was cut after 27 min, as a person ordered")
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.m.orderStands(r.src, &c) {
		t.Fatal("the order still stands for a source that is off")
	}
}

// An agent inside the machine cannot say such a thing of it.
func TestAnAgentInItsMachineDoesNotSayItShutsDown(t *testing.T) {
	r := newBackRig(t, "shutdown")
	under(r.m, func() { r.src.AgentFiles = &inventory.AgentFiles{InGuest: true} })
	r.says(Report{OffWait: &OffWait{S: 1500, Works: true}})
	if r.j.SrcShutting != nil {
		t.Fatalf("taken: %+v", r.j.SrcShutting)
	}
}

// The final copy did not begin, because the source was not off. That is no cutover
// that waits for a person's word on its source, and it is not tried again by itself
// but where only the way to the platform was lost.
func TestAFinalCopyThatWaitedForItsSource(t *testing.T) {
	r := newBackRig(t, "shutdown")
	j := r.j
	ev := trace.Event{T: time.Now(), Seq: 1, Job: j.ID, Pass: j.PassNo, Step: "power.source-off", Ph: trace.PhFail, Level: trace.Error, Err: "it took too long", F: trace.F{"before_final": true}}
	raw := json.RawMessage(strings.TrimSpace(string(trace.MarshalLine(&ev))))
	if _, err := r.m.ingest(r.src.ID, r.src.Secret, &trace.Batch{Stream: "s", FromSeq: 1, Events: []json.RawMessage{raw}}, len(raw)); err != nil {
		t.Fatal(err)
	}
	if j.FailedStep != stepOffWait || heldWhy(j.FailedStep) != "" {
		t.Fatalf("failed at %q", j.FailedStep)
	}
	for text, again := range map[string]bool{
		"the source was still shutting down 58 min after it was told to, when the time of this cutover was over: the final copy did not begin":                                                              false,
		"the final copy did not begin: the source was told to shut down; its platform does not say whether it is off (Post \"https://192.0.2.9/sdk\": dial tcp 192.0.2.9:443: connect: connection refused)": true,
	} {
		if networkFailure(text) != again {
			t.Errorf("tried again: %v, want %v: %s", !again, again, text)
		}
	}
}
