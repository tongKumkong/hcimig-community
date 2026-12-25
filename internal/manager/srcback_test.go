package manager

import (
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// backRig is a VMware VM in its final copy, ordered with "shut down first"
// (or "disconnect first"); it ran when it was told.
type backRig struct {
	t   *testing.T
	m   *Manager
	j   *Job
	src *Node
	clk *fakeClock
}

func newBackRig(t *testing.T, after string) *backRig {
	t.Helper()
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	src.Machine = &inventory.Machine{Platform: "vmware", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	src.AgentFiles, src.VMRef = nil, "vm-7"
	m.notePower(src, false, time.Now())
	j.setAfter(after)
	m.upSince = time.Now().Add(-time.Hour)
	err := m.startPass(j, true)
	src.queue = nil // taken by the reader
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return &backRig{t, m, j, src, clk}
}

func (r *backRig) says(rep Report) {
	r.t.Helper()
	rep.Job = r.j.ID
	if rep.Pass == 0 {
		rep.Pass = r.j.PassNo
	}
	if err := r.m.report(r.src.ID, r.src.Secret, &rep); err != nil {
		r.t.Fatal(err)
	}
}

// round runs the scheduler's round for the sources that are to be put back
// and returns the orders the reader finds.
func (r *backRig) round(online bool) (cmds []string) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.src.LastSeen = time.Now()
	if !online {
		r.src.LastSeen = time.Now().Add(-time.Hour)
	}
	r.m.srcBackOnTick()
	for _, c := range r.src.queue {
		cmds = append(cmds, c.Cmd)
	}
	r.src.queue = nil
	return cmds
}

func (r *backRig) want(step string, cmds []string, detail string, not ...string) {
	r.t.Helper()
	got := strings.Join(r.round(true), ",")
	if got != strings.Join(cmds, ",") {
		r.t.Fatalf("%s: the reader is told %q, want %q", step, got, cmds)
	}
	r.line(step, detail, not...)
}

func (r *backRig) line(step, detail string, not ...string) {
	r.t.Helper()
	r.m.mu.Lock()
	line := r.j.Detail
	r.m.mu.Unlock()
	if !strings.Contains(line, detail) {
		r.t.Fatalf("%s: the machine's line is %q, want %q in it", step, line, detail)
	}
	for _, n := range not {
		if strings.Contains(line, n) {
			r.t.Fatalf("%s: the machine's line still says %q: %q", step, n, line)
		}
	}
}

// needsPerson: the machine is among those that need a person, because its
// source is off, or it is not for that.
func (r *backRig) needsPerson(want bool) {
	r.t.Helper()
	r.m.mu.Lock()
	row := r.m.jobRow(r.j, r.m.rowContext())
	r.m.mu.Unlock()
	if got := row.Group == "problem" && row.Turn == "you" && row.Cause == "source-off"; got != want {
		r.t.Fatalf("needs a person because its source is off: %v, want %v (%s, %s, %q)", got, want, row.Group, row.Turn, row.Cause)
	}
}

// look: the scheduler asks the reader what the platform says of the source,
// and it answers.
func (r *backRig) look(l SourceLook) {
	r.t.Helper()
	r.m.mu.Lock()
	r.src.LastSeen, r.src.Knows = time.Now(), []string{KnowsSourceLook}
	r.m.srcWatchTick()
	q := r.src.queue
	r.src.queue = nil
	r.m.mu.Unlock()
	if len(q) != 1 || q[0].Cmd != CmdSourceLook {
		r.t.Fatalf("the reader is not asked for the source: %+v", q)
	}
	l.ID = q[0].Options["id"]
	r.says(Report{SourceLook: &l})
	r.clk.add(srcWatchEvery)
}

func (r *backRig) answers(ph, err string, f trace.F) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.backSourceEvent(r.j, &trace.Event{T: time.Now(), Step: "power.source-on", Role: "source", Ph: ph, Err: err, Pass: r.j.PassNo, F: f})
}

const adaptFailed = "write errors on the new VM's disk" // not tried again by itself

// The reader is not there in the round after the cutover failed: until
// 2026-12-24 that round ended it, and the source stayed off for good.
func TestSourceIsPutBackWhenItsReaderReturns(t *testing.T) {
	for _, c := range []struct{ after, cmd, wait, asked, done string }{
		{"shutdown", "start-source", "The source is still off: it was shut down for the cutover, and hcimig cannot start it now", "is started again through its platform", "The source VM was started again at"},
		{"disconnect", "reconnect-source", "The source is still off the network: its network cards were disconnected for the cutover, and hcimig cannot connect them now", "has its network cards connected again", "The source's network cards were connected again at"},
	} {
		r := newBackRig(t, c.after)
		if c.after == "shutdown" {
			r.says(Report{SourceOff: true})
		} else {
			r.says(Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}})
		}
		r.says(Report{Done: true, Error: adaptFailed})
		for i := 0; i < 3; i++ {
			if got := r.round(false); len(got) != 0 {
				t.Fatalf("%s: ordered of a reader that does not report: %v", c.after, got)
			}
		}
		r.line("waiting", c.wait)
		if n := logCount(r.j, "source is still off"); n != 1 || r.j.SrcDown == nil || !r.j.SrcDown.Wait || r.j.SrcDown.Net != (c.after == "disconnect") {
			t.Fatalf("%s: said %d times, down %+v", c.after, n, r.j.SrcDown)
		}
		r.needsPerson(true)
		r.want("the reader is back", []string{c.cmd}, c.asked, "still off")
		r.needsPerson(false)
		r.answers(trace.PhOK, "", nil)
		r.want("answered", nil, c.done, "still off", "is asked")
	}
}

// The manager was started again: nothing is said of a reader that has not
// had the time to come back, and the wish is kept.
func TestSourceIsPutBackAfterAManagerRestart(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed})
	r.m.Close()
	m2, err := New(Config{DataDir: r.m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	r.m, r.j, r.src = m2, m2.Jobs[r.j.ID], m2.Nodes[r.src.ID]
	m2.mu.Lock()
	// The manager was down for four minutes. (Not set before the restart:
	// when a reader last reported is not written at every change.)
	r.src.LastSeen = time.Now().Add(-4 * time.Minute)
	m2.srcBackOnTick()
	m2.mu.Unlock()
	if n := logCount(r.j, "source is still off"); n != 0 || !r.j.SrcOffFirst {
		t.Fatalf("right after the start: said %d times, wish kept %v", n, r.j.SrcOffFirst)
	}
	r.want("the reader reports", []string{"start-source"}, "is started again through its platform")
}

// The word that the source is off did not get through at once.
func TestTheEndOfTheCopySaysWhatWasDoneToTheSource(t *testing.T) {
	// With the end of the copy.
	r := newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "off", SourceOff: true})
	r.want("off", []string{"start-source"}, "is started again through its platform")
	// It was heard before: the end does not say it anew, after a person
	// started the source in between.
	r = newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.m.mu.Lock()
	r.m.srcSeenOn(r.j, &SourceLook{At: time.Now(), On: true, State: "poweredOn"})
	r.m.mu.Unlock()
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "off", SourceOff: true})
	r.want("started meanwhile", nil, adaptFailed)
	// Nobody heard what became of the first try's order, and the second try ended
	// before it came to the source: its "nothing" says nothing of the first one.
	r = newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.j.State = "failed"
	err := r.m.startPass(r.j, true)
	r.src.queue = nil
	r.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "nothing"})
	r.want("the word on the first try was lost", []string{"start-source"}, "is started again through its platform")
	// Nothing was done to it (it could not be shut down).
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "nothing"})
	r.want("nothing", nil, adaptFailed, "source")
	// Its platform does not say whether it went off, and the last look at it was
	// before the order: its reader starts it if it is off.
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "unknown", SourcePower: "on", SourcePowerAt: time.Now().Add(time.Second)})
	r.want("unknown", []string{"start-source"}, "is started again through its platform")
	// Its shutdown failed, and may have ended since: its reader looks.
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "unsure"})
	r.want("unsure", []string{"start-source"}, "is started again through its platform")
	// Off already: left off.
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "was-off", SourceWasOff: true})
	r.want("was off", nil, adaptFailed)
	if !r.j.SrcWasOff {
		t.Fatal("a source that was off already is not known as such")
	}
	// After the manager gave the copy up: the wish comes with the late word.
	r = newBackRig(t, "disconnect")
	r.m.mu.Lock()
	r.m.passDone(r.j, nil, adaptFailed)
	r.m.mu.Unlock()
	r.says(Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}})
	r.want("late", []string{"reconnect-source"}, "has its network cards connected again")
	// A reader from before this word: what it found when it opened the VM.
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourcePower: "off", SourcePowerAt: time.Now().Add(time.Second)})
	r.want("an older reader, off", []string{"start-source"}, "is started again through its platform")
	r = newBackRig(t, "shutdown")
	r.says(Report{Done: true, Error: adaptFailed, SourcePower: "on", SourcePowerAt: time.Now().Add(time.Second)})
	r.want("an older reader, on", nil, adaptFailed, "source")
}

// Nobody says whether the source went off: its reader was started again.
func TestNobodyHeardWhetherTheSourceWentOff(t *testing.T) {
	// It ran when it was told: its reader looks, and starts it if it is off.
	r := newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.m.passDone(r.j, nil, adaptFailed)
	r.m.mu.Unlock()
	r.want("it ran", []string{"start-source"}, "is started again through its platform")
	r.answers(trace.PhOK, "", trace.F{"was_running": true})
	r.line("it ran on", "The source VM runs: there was nothing to start", "not started by hcimig")
	// Stopped by a person: the line does not say that it keeps running.
	r = newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.m.passStopped(r.j, false, "")
	r.m.mu.Unlock()
	r.line("stopped", "it is not known whether it did", "keeps running")
	r.want("stopped", []string{"start-source"}, "is started again through its platform", "it is not known whether")
	// Not known to have run: a person looks.
	r = newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.j.SrcOffOrder.Ran = false
	r.m.passDone(r.j, nil, adaptFailed)
	r.m.mu.Unlock()
	r.want("not known", nil, "look on its platform whether it runs")
	r.want("not known, later", nil, "look on its platform whether it runs")
	if n := logCount(r.j, "look on its platform"); n != 1 {
		t.Fatalf("said %d times", n)
	}
	// Its cards: hcimig cannot know which.
	r = newBackRig(t, "disconnect")
	r.m.mu.Lock()
	r.m.passDone(r.j, nil, adaptFailed)
	r.m.mu.Unlock()
	r.want("cards", nil, "look on its platform whether its network cards are connected")
	// The next try of the same cutover finds it off: that was hcimig.
	r = newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.m.passDone(r.j, nil, "the reader was restarted while the pass ran (connection lost)")
	err := r.m.startPass(r.j, true)
	r.src.queue = nil
	r.m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	r.says(Report{SourceWasOff: true})
	if !r.j.SrcOffFirst || r.j.SrcWasOff || r.j.SrcOffFinal != "off" {
		t.Fatalf("the second try: off first %v, was off %v, final %q", r.j.SrcOffFirst, r.j.SrcWasOff, r.j.SrcOffFinal)
	}
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "was-off", SourceWasOff: true})
	r.want("the second try failed", []string{"start-source"}, "is started again through its platform")
}

// The reader could not do it, or nobody knows: the machine needs a person
// until its platform says that the source runs.
func TestASourceThatIsStillOffNeedsAPersonUntilItRuns(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.m.mu.Lock()
	r.m.passStopped(r.j, true, "") // stopped by a person: the machine is as before the cutover
	r.m.mu.Unlock()
	r.want("stopped", []string{"start-source"}, "is started again through its platform")
	r.needsPerson(false)
	r.answers(trace.PhFail, "the host is in maintenance mode", nil)
	r.line("could not", "the source is still off: it could not be started again (the host is in maintenance mode)", "is started again through")
	r.needsPerson(true)
	r.look(SourceLook{On: false, State: "poweredOff"})
	r.line("still off", "could not be started again")
	r.look(SourceLook{Err: "the platform does not answer"})
	r.needsPerson(true)
	r.look(SourceLook{On: true, State: "poweredOn"})
	r.line("started by hand", "the source runs (its platform says so)", "could not")
	r.needsPerson(false)
	r.want("nothing is left to do", nil, "the source runs")
	// Its cards: one that is connected is enough.
	r = newBackRig(t, "disconnect")
	r.says(Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("failed", []string{"reconnect-source"}, "has its network cards connected again")
	r.answers(trace.PhFail, "the network is gone", nil)
	r.needsPerson(true)
	r.look(SourceLook{On: true, State: "poweredOn", Cards: true})
	r.needsPerson(true)
	r.look(SourceLook{On: true, State: "poweredOn", Cards: true, CardsOn: []string{"Network adapter 1"}})
	r.line("connected by hand", "The source is connected to the network", "could not")
	r.needsPerson(false)
	// Not known whether it went off, and it is off.
	r = newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.j.SrcOffOrder.Ran = false
	r.m.passDone(r.j, nil, adaptFailed)
	r.m.mu.Unlock()
	r.want("not known", nil, "look on its platform whether it runs")
	r.needsPerson(true)
	r.look(SourceLook{On: false, State: "poweredOff"})
	r.line("it is off", "The source is off (its platform says so)", "look on its platform")
	r.needsPerson(true)
	// A new cutover takes it off again: no longer a thing to look at.
	r.m.mu.Lock()
	r.m.cutoverBegins(r.j)
	r.m.mu.Unlock()
	r.needsPerson(false)
}

// The order, or its answer, goes lost: it is given again, and not for ever.
func TestAnOrderToPutTheSourceBackIsRepeated(t *testing.T) {
	r := newBackRig(t, "disconnect")
	r.says(Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("first", []string{"reconnect-source"}, "has its network cards connected again")
	r.clk.add(srcBackAgain / 2)
	r.want("too early", nil, "has its network cards")
	r.needsPerson(false)
	r.clk.add(srcBackAgain)
	if got := r.round(false); len(got) != 0 {
		t.Fatalf("while the reader is away: %v", got)
	}
	r.line("while the reader is away", "The source may still be off the network", "has its network cards")
	r.needsPerson(true)
	r.m.mu.Lock()
	r.src.LastSeen = time.Now()
	r.m.srcBackOnTick()
	q := r.src.queue
	r.src.queue = nil
	r.m.mu.Unlock()
	if len(q) != 1 || len(q[0].Cards) != 1 {
		t.Fatalf("again: %+v", q)
	}
	r.line("told again", "has its network cards connected again", "may still be")
	r.needsPerson(true)
	for i := 2; i < srcBackTries; i++ {
		r.clk.add(srcBackAgain)
		r.want("again", []string{"reconnect-source"}, "has its network cards")
	}
	r.clk.add(srcBackAgain)
	r.want("no answer at all", nil, "and never said whether it did", "has its network cards")
	r.clk.add(srcBackAgain)
	r.want("over", nil, "and never said whether it did")
	r.needsPerson(true)
	// A new cutover ends it: the source goes off for that one.
	r = newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("first", []string{"start-source"}, "is started again")
	r.m.mu.Lock()
	r.m.cutoverBegins(r.j)
	r.j.State = "done"
	r.m.mu.Unlock()
	r.clk.add(time.Hour)
	r.want("the next cutover happened", nil, "")
}

// An order to start the source that has no answer after weeks, and nobody was
// told so (the release before kept that and said nothing): the source may be
// off for good by now. A person looks; its platform's word is enough.
func TestAnOldOrderToPutTheSourceBackIsNotGivenAgain(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("first", []string{"start-source"}, "is started again")
	r.clk.add(21 * 24 * time.Hour)
	r.want("three weeks later", nil, "it is not told again so long after. Look at the source on its own platform", "is started again through")
	r.needsPerson(true)
	r.look(SourceLook{On: true, State: "poweredOn"})
	r.line("its platform has answered", "The source runs (its platform says so", "never said whether")
	r.needsPerson(false)
	r.clk.add(srcBackAgain)
	r.want("over", nil, "The source runs")
}

// The source's platform does not answer when its reader is to start it. It is
// tried again, in case nobody is there to do it by hand, and not for ever.
func TestTheSourceIsStartedWhenItsPlatformIsBack(t *testing.T) {
	const silent = "SCP did not answer POST /janus/20180725/servers/4f1c/start: HTTP 502: THE SOURCE IS STILL OFF, start it on its platform by hand"
	failed := func() *backRig {
		r := newBackRig(t, "shutdown")
		r.says(Report{SourceOff: true})
		r.says(Report{Done: true, Error: adaptFailed})
		return r
	}
	r := failed()
	r.want("first", []string{"start-source"}, "is started again through its platform")
	r.answers(trace.PhFail, silent, nil)
	r.want("at once", nil, "could not be started again")
	r.needsPerson(true)
	r.clk.add(srcBackAgain)
	r.want("later", []string{"start-source"}, "is started again through its platform", "could not")
	r.answers(trace.PhOK, "", nil)
	r.needsPerson(false)
	r.clk.add(srcBackAgain)
	r.want("it runs", nil, "The source VM was started again at", "could not")
	r = failed()
	told := 0
	for i := 0; i < srcBackTries+3; i++ {
		if len(r.round(true)) > 0 {
			told++
			r.answers(trace.PhFail, silent, nil)
		}
		r.clk.add(srcBackAgain)
	}
	r.line("given up", "Start it on its own platform", "tried again")
	if r.needsPerson(true); told != srcBackTries {
		t.Fatalf("told %d times", told)
	}
}

// Going back while the reader is away: the source is started when it returns.
func TestGoingBackWaitsForTheReader(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.m.mu.Lock()
	r.j.SrcOffOrder = nil
	r.src.LastSeen = time.Now().Add(-time.Hour)
	said, byHand := r.m.goBackSource(r.j, "shutdown", leadGoingBack)
	r.j.Back = &WentBack{Source: said, ByHand: byHand}
	r.j.State, r.j.FailedStep, r.j.Detail = "failed", stepGoBack, "went back after the cutover: the new VM was powered off. "+said+". Next"
	r.m.mu.Unlock()
	if !byHand || !strings.Contains(said, "It does so as soon as the reader reports") {
		t.Fatalf("%v %q", byHand, said)
	}
	if got := r.round(false); len(got) != 0 {
		t.Fatalf("told: %v", got)
	}
	// The reader's report is not the source's.
	r.m.mu.Lock()
	r.src.LastSeen, r.src.JobID = time.Now(), r.j.ID
	r.m.backSourceSeen(r.src)
	r.m.mu.Unlock()
	if !stillOffSaid(r.j.Back.Source) {
		t.Fatalf("a reader that reports was taken for the source: %q", r.j.Back.Source)
	}
	r.want("the reader is back", []string{"start-source"}, "is started again through its platform", stillOff)
	if stillOffSaid(r.j.Back.Source) || r.j.Back.ByHand {
		t.Fatalf("the going back's record: %+v", r.j.Back)
	}
	// Its answer does not come: a person looks, until the order goes out again.
	r.clk.add(srcBackAgain)
	r.round(false)
	if !strings.HasPrefix(r.j.Back.Source, "The source may still be off: ") || !r.j.Back.ByHand {
		t.Fatalf("the going back's record without an answer: %+v", r.j.Back)
	}
	r.want("told again", []string{"start-source"}, "is started again through its platform", "may still be off")
	if r.j.Back.ByHand {
		t.Fatalf("the going back's record, told again: %+v", r.j.Back)
	}
	r.answers(trace.PhOK, "", nil)
	r.line("answered", "The source VM was started again at", "is started again through")
	if r.j.SrcBackAsk != nil || !strings.Contains(r.j.Back.Source, "The source VM was started again") {
		t.Fatalf("after the answer: %+v, %+v", r.j.SrcBackAsk, r.j.Back)
	}
}

// A cutover is stopped before the reader fetched the order for its final copy
// (it was out of reach): nothing was done to the source, so nobody is sent to
// look, and nothing is started.
func TestAStopBeforeTheFinalCopyWasFetched(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		for _, fetched := range []bool{true, false} {
			r := newBackRig(t, after)
			r.m.mu.Lock()
			if !fetched {
				r.m.enqueue(r.src, Command{Cmd: "sync", Job: r.j.ID, Pass: r.j.PassNo, Final: true})
			}
			err := r.m.stopPass(r.j)
			r.src.queue = nil
			r.m.passStopped(r.j, false, "")
			r.m.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			cmds := strings.Join(r.round(true), ",")
			r.needsPerson(fetched && after == "disconnect")
			if (cmds != "") != (fetched && after == "shutdown") {
				t.Fatalf("%s, fetched %v: the reader is told %q", after, fetched, cmds)
			}
		}
	}
}

// Nobody was heard in time, and a person is told to look at the source. Then its
// reader is heard after all, alone or with the end of its copy: what it did to
// the source is taken back by hcimig all the same.
func TestTheWordOnTheSourceComesAfterAPersonWasToldToLook(t *testing.T) {
	for _, c := range []struct {
		after, look, back, line, done string
		word                          Report
	}{
		{"disconnect", "look on its platform whether its network cards are connected", "reconnect-source", "has its network cards connected again", "net-off", Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}}},
		{"shutdown", "look on its platform whether it runs", "start-source", "is started again through its platform", "off", Report{SourceOff: true}},
	} {
		for _, end := range []bool{false, true} {
			r := newBackRig(t, c.after)
			r.m.mu.Lock()
			r.j.SrcOffOrder.Ran = false
			r.m.passDone(r.j, nil, adaptFailed)
			r.m.mu.Unlock()
			r.want("nobody was heard", nil, c.look)
			w := c.word
			if end {
				w.Done, w.Error, w.SourceDone = true, adaptFailed, c.done
			}
			r.says(w)
			r.want("heard", []string{c.back}, c.line, "look on its platform")
			if c.after == "disconnect" && len(r.j.SrcBackAsk.Cards) != 1 {
				t.Fatalf("the order names the cards %+v", r.j.SrcBackAsk.Cards)
			}
		}
	}
}
