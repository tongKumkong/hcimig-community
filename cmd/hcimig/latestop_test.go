package main

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// line stands between the agent and the new VM. cut drops what goes over it;
// while it is down nothing new gets through either.
type line struct {
	addr  string
	down  atomic.Bool
	calls atomic.Int32
	mu    sync.Mutex
	open  []net.Conn
}

func newLine(t *testing.T, to string) *line {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &line{addr: ln.Addr().String()}
	t.Cleanup(func() { ln.Close(); l.cut(true) })
	pipe := func(dst, src net.Conn) {
		b := make([]byte, 32<<10)
		for {
			n, err := src.Read(b)
			if n > 0 {
				dst.Write(b[:n])
			}
			if err != nil {
				dst.Close()
				return
			}
		}
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			l.calls.Add(1)
			d, err := net.Dial("tcp", to)
			if err != nil || l.down.Load() {
				c.Close()
				if d != nil {
					d.Close()
				}
				continue
			}
			l.mu.Lock()
			l.open = append(l.open, c, d)
			l.mu.Unlock()
			go pipe(d, c)
			go pipe(c, d)
		}
	}()
	return l
}

func (l *line) cut(down bool) {
	l.down.Store(down)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.open {
		c.Close()
	}
	l.open = nil
}

// stopSettler is a fakeSettler with a word at each step and each flush.
type stopSettler struct {
	*fakeSettler
	step  func() error
	whole func()
}

func (s *stopSettler) FlushDisks() error {
	if s.whole != nil {
		s.whole()
	}
	return nil
}

func (s *stopSettler) Step(first bool) (time.Time, []transfer.StepAreas, error) {
	if s.step != nil {
		if err := s.step(); err != nil {
			return time.Now(), nil, err
		}
	}
	return s.fakeSettler.Step(first)
}

// stopSvc is a fakeSvc that says when it stops or starts a service.
type stopSvc struct {
	*fakeSvc
	stopping, starting func(name string)
	ended              time.Time
}

func (s *stopSvc) Stop(name string, wait time.Duration) error {
	if s.stopping != nil {
		s.stopping(name)
	}
	err := s.fakeSvc.Stop(name, wait)
	s.ended = time.Now()
	return err
}

func (s *stopSvc) Start(name string, wait time.Duration) error {
	if s.starting != nil {
		s.starting(name)
	}
	return s.fakeSvc.Start(name, wait)
}

// lateRun is a running Linux machine read by its own agent, with the services
// db and app, which needs db. recorded: its writes are.
type lateRun struct {
	t        *testing.T
	f        *stopSettler
	svc      *stopSvc
	fm       *fakeMgr
	c        *mgrClient
	src      *passSource
	img, out string
	line     *line
	recorded bool
	older    bool // the manager is one from before 2026-12-24: it names no moment
	opened   func()
	ranAt    []bool // db ran when the source was opened
	copies   int    // each has a number of its own: the new VM takes none whose number is over
	mu       sync.Mutex
	events   []trace.Event
}

const lateTok = "tok-latestop-0123456789"

func newLateRun(t *testing.T) *lateRun {
	t.Helper()
	step := retryStep
	retryStep = time.Millisecond
	dir := t.TempDir()
	r := &lateRun{t: t, f: &stopSettler{fakeSettler: &fakeSettler{busy: 3}}, svc: &stopSvc{fakeSvc: newFakeSvc("db", "app")}, recorded: true,
		img: randImage(t, dir, 1<<20), out: filepath.Join(dir, "out.img")}
	r.svc.deps["db"] = []string{"app"}
	servicesOf(t, r.svc)
	trace.SetDefault(trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said{}, Sink: func(e *trace.Event) {
		r.mu.Lock()
		r.events = append(r.events, *e)
		r.mu.Unlock()
	}}))
	r.fm, r.c = newFakeMgr(t)
	// Only a new VM that adapts what it received keeps a final copy's result.
	adapt := func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) { return "", nil }
	r.line = newLine(t, e2eReceiverThat(t, r.out, 1<<20, "job1", lateTok, adapt))
	r.src = (&fakeSource{img: r.img}).pass()
	r.src.opensStop = true
	open := r.src.open
	r.src.open = func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		// As source.Open does it: left for the end where the writes are
		// recorded, else done before anything is read.
		r.src.settle, r.src.held, r.src.stopLeft = r.f, func() error { return nil }, r.src.stopLate && r.recorded
		if r.src.stopLate && !r.recorded {
			if err := r.src.stopServices(); err != nil {
				return nil, nil, nil, err
			}
		}
		r.ranAt = append(r.ranAt, r.runs())
		if r.opened != nil {
			r.opened()
		}
		return open(lt, quiesce, disks)
	}
	t.Cleanup(func() { r.back(); retryStep = step })
	return r
}

// back waits until nothing is stopped for a copy that has ended.
func (r *lateRun) back() {
	for i := 0; i < 500; i++ {
		if n := svcNow.Load(); n == nil || n.Stage != svcInFinal {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	r.t.Error("services stay stopped after a final copy that ended")
}

func (r *lateRun) runs() bool { svcMu.Lock(); defer svcMu.Unlock(); return r.svc.running["db"] }

func (r *lateRun) calls() string {
	svcMu.Lock()
	defer svcMu.Unlock()
	return strings.Join(r.svc.calls, ", ")
}

func (r *lateRun) final(ctl *passCtl, cmd manager.Command) (*transfer.SendResult, error) {
	r.copies++
	cmd.Job, cmd.Pass, cmd.Token, cmd.Targets, cmd.Final, cmd.ServicesAlone, cmd.Options = "job1", 2+r.copies, lateTok, []string{r.line.addr}, true, 900, map[string]string{}
	if cmd.StopServices = []string{"db"}; !r.older {
		cmd.Moment = manager.MomentOne
	}
	r.line.calls.Add(-1) // a pass looks first whether the new VM can be reached
	return managedPass(r.c, &agentFlags{blockKB: 256, workers: 1, retries: 20}, r.src, cmd, ctl)
}

// says is where the first event with these words is in the record; -1: none.
func (r *lateRun) says(words string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, e := range r.events {
		if strings.Contains(e.Msg+" "+e.Err, words) {
			return i
		}
	}
	return -1
}

// failed are the steps that ended with an error, in their order.
func (r *lateRun) failed() (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e.Ph == trace.PhFail {
			out = append(out, e.Step)
		}
	}
	return out
}

func (r *lateRun) waitSaid(words string) {
	r.t.Helper()
	for i := 0; r.says(words) < 0; i++ {
		if i == 2000 {
			r.t.Fatalf("never said: %s", words)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// A machine of an application group whose writes are recorded: its services
// run while the copy reads the disks and while it waits for its turn. Then
// they are stopped, app before db which it needs, and the copy shows a moment
// after that. The manager hears what was stopped.
func TestServicesRunUntilLittleIsLeft(t *testing.T) {
	r := newLateRun(t)
	ctl := newPassCtl("job1", 3)
	ctl.turn = make(chan struct{})
	var res *transfer.SendResult
	var err error
	done := make(chan struct{})
	go func() { defer close(done); res, err = r.final(ctl, manager.Command{MomentWait: true}) }()
	r.waitSaid("waits with its own")
	time.Sleep(20 * time.Millisecond)
	if got := r.calls(); got != "" || !r.runs() {
		t.Fatalf("before its turn: %s", got)
	}
	ctl.itsTurn(tl())
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if got := r.calls(); got != "stop app, stop db" || !reflect.DeepEqual(r.ranAt, []bool{true}) {
		t.Errorf("%s; running when the source was opened: %v", got, r.ranAt)
	}
	if a, b, c := r.says(turnText), r.says("stopping app"), r.says("db is stopped"); a < 0 || b < a || c < b || r.says("at one moment") < c {
		t.Errorf("the record's order: turn %d, first stop %d, last %d, moment %d", a, b, c, r.says("at one moment"))
	}
	if res.Moment == nil || !res.Moment.Exact || !res.Moment.At.After(r.svc.ended) {
		t.Errorf("the moment %+v, the last service ended %s", res.Moment, r.svc.ended)
	}
	r.fm.wait(t, func(w manager.Report) bool {
		return w.Services != nil && !w.Services.Back && reflect.DeepEqual(w.Services.Stopped, []string{"app", "db"})
	})
}

// A service that cannot be stopped ends the copy at its end as it does before
// it: the same words, nothing is tried again, what was stopped runs again,
// and the step that failed is the one of the services.
func TestServiceThatWillNotStopAtTheEnd(t *testing.T) {
	r := newLateRun(t)
	r.svc.noStop["db"] = true
	_, err := r.final(newPassCtl("job1", 3), manager.Command{})
	if err == nil || !strings.HasPrefix(err.Error(), "the service db could not be stopped: ") || !strings.HasSuffix(err.Error(), "The final copy is not made, and nothing was switched. Started again: app") {
		t.Fatalf("%v", err)
	}
	if got := r.calls(); got != "stop app, stop db, start app" || r.line.calls.Load() != 1 || !reflect.DeepEqual(r.failed(), []string{"source.services"}) {
		t.Errorf("%s; %d connections; failed steps %v", got, r.line.calls.Load(), r.failed())
	}
}

// One that this machine does not have, or that could not be started again, is
// said before the copy reads anything: its stop comes at the end.
func TestServiceThatCannotBeStoppedIsSaidFirst(t *testing.T) {
	for _, look := range []bool{false, true} {
		r := newLateRun(t)
		say := "there is no service called \"db\""
		if r.svc.lookFail["db"] = look; look {
			say = "the service db could not be looked up: "
		} else {
			delete(r.svc.running, "db")
		}
		_, err := r.final(newPassCtl("job1", 3), manager.Command{})
		if err == nil || !strings.HasPrefix(err.Error(), say) || !strings.HasSuffix(err.Error(), "The final copy is not made, and nothing was stopped or switched") {
			t.Fatalf("%v", err)
		}
		if len(r.ranAt) != 0 || r.calls() != "" || !reflect.DeepEqual(r.failed(), []string{"source.services"}) {
			t.Errorf("the source was opened %d times; services: %s; failed steps %v", len(r.ranAt), r.calls(), r.failed())
		}
	}
}

// The connection is lost. Before the services are stopped the copy tries as
// often as any other, and they run. After that it tries for about three
// minutes, they stay stopped over it, and a line that comes back finds the
// copy going on with them stopped. They come back when it gives up.
func TestLineLostAroundTheStopOfTheServices(t *testing.T) {
	for _, x := range []struct {
		name          string
		stopped, down bool
		calls         string
		says          string
		conns         int32
	}{
		{"before, for good", false, true, "", "giving up after 21 attempts", 21},
		{"after, for good", true, true, "stop app, stop db, start db, start app", "giving up after 9 attempts", 9},
		{"before, once", false, false, "stop app, stop db", "", 2},
		{"after, once", true, false, "stop app, stop db", "", 2},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newLateRun(t)
			cut := false
			r.f.step = func() error {
				if !cut && r.runs() != x.stopped {
					cut = true
					r.line.cut(x.down)
				}
				return nil
			}
			_, err := r.final(newPassCtl("job1", 3), manager.Command{})
			if x.says == "" && err != nil || x.says != "" && (err == nil || !strings.Contains(err.Error(), x.says)) {
				t.Fatalf("%v", err)
			}
			if err != nil {
				r.back()
			}
			if got := r.calls(); got != x.calls || r.runs() == (err == nil) {
				t.Errorf("services: %s; db runs %v", got, r.runs())
			}
			if n := r.line.calls.Load(); n < x.conns || n > x.conns+1 {
				t.Errorf("%d connections, want %d", n, x.conns)
			}
		})
	}
}

// The next try comes while the services of the one before it are still being
// started: it waits for that. They run on until its own end, and what the new
// VM may hold of the earlier one is not taken: they ran in between.
func TestNextTryWhileTheServicesComeBack(t *testing.T) {
	r := newLateRun(t)
	began, end := make(chan struct{}), make(chan struct{})
	r.svc.starting = func(n string) {
		if n == "db" {
			close(began)
			<-end
		}
	}
	r.f.step = func() error {
		if !r.runs() {
			r.line.cut(true)
		}
		return nil
	}
	if _, err := r.final(newPassCtl("job1", 3), manager.Command{FinalID: "f1"}); err == nil {
		t.Fatal("the line was down")
	}
	<-began
	r.f.step = nil
	r.line.down.Store(false)
	done := make(chan error, 1)
	go func() {
		_, err := r.final(newPassCtl("job1", 4), manager.Command{FinalID: "f1", Resume: true})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("it did not wait: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if n := r.line.calls.Load(); n > 9 {
		t.Errorf("%d connections before the services were back", n)
	}
	close(end)
	if err := <-done; err != nil || !reflect.DeepEqual(r.ranAt, []bool{true, true}) {
		t.Errorf("%v; db ran when the source was opened: %v", err, r.ranAt)
	}
	if got := r.calls(); got != "stop app, stop db, start db, start app, stop app, stop db" || r.says("the chosen services ran in between") < 0 {
		t.Errorf("services: %s", got)
	}
}

// A person stops the copy. Before the services were stopped they are not
// touched. While one is being stopped the pass ends when that has ended: no
// further one is stopped, and the one that was runs again.
func TestStopOfACopyThatStopsServices(t *testing.T) {
	r := newLateRun(t)
	ctl := newPassCtl("job1", 3)
	ctl.turn = make(chan struct{})
	done := make(chan error, 1)
	run := func() { _, err := r.final(ctl, manager.Command{MomentWait: true}); done <- err }
	go run()
	r.waitSaid("waits with its own")
	ctl.abort()
	if err := <-done; err == nil || err.Error() != errStopped.Error() || r.calls() != "" {
		t.Fatalf("stopped while it waits: %v, services: %s", err, r.calls())
	}

	ctl = newPassCtl("job1", 3)
	began, end := make(chan struct{}), make(chan struct{})
	r.svc.stopping = func(string) { close(began); <-end }
	go run()
	<-began
	ctl.abort()
	select {
	case err := <-done:
		t.Fatalf("ended while a service was being stopped: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if !ctl.opening() || !ctl.servicesStopping() {
		t.Error("a stop does not wait for the service that is being stopped")
	}
	close(end)
	if err := <-done; err == nil || err.Error() != errStopped.Error() {
		t.Errorf("stopped while a service was being stopped: %v", err)
	}
	r.back()
	if got := r.calls(); got != "stop app, start app" || ctl.servicesStopping() {
		t.Errorf("services: %s", got)
	}
}

// The record of the writes fails. The services are not stopped any more, or
// come back when the one being stopped has ended; the next final copy stops
// them before it opens the source, and the one after that at its end again.
func TestRecordLostAroundTheStopOfTheServices(t *testing.T) {
	for _, during := range []bool{false, true} {
		r := newLateRun(t)
		lost := errors.New("the kernel dropped 12 events")
		began, end := make(chan struct{}), make(chan struct{})
		if during {
			r.svc.stopping = func(n string) {
				if n == "app" {
					close(began)
					<-end
				}
			}
			go func() {
				<-began
				time.Sleep(20 * time.Millisecond) // the copy goes on meanwhile, and hears of the loss
				close(end)
			}()
		}
		r.f.step = func() error {
			select {
			case <-began:
				return lost
			default:
			}
			if during {
				return nil
			}
			return lost
		}
		_, err := r.final(newPassCtl("job1", 3), manager.Command{})
		r.back()
		want := map[bool]string{false: "", true: "stop app, stop db, start db, start app"}[during]
		if !transfer.IsRecordLost(err) || r.calls() != want || !r.runs() || r.line.calls.Load() != 1 {
			t.Fatalf("during %v: %v; services: %s; %d connections", during, err, r.calls(), r.line.calls.Load())
		}
		r.f.step, r.svc.stopping = nil, nil
		if _, err = r.final(newPassCtl("job1", 3), manager.Command{}); err != nil || !reflect.DeepEqual(r.ranAt, []bool{true, false}) {
			t.Fatalf("during %v: the next one: %v, db ran when the source was opened %v", during, err, r.ranAt)
		}
		servicesBackHere(tl(), "job1", "the cutover did not happen")
		if _, err = r.final(newPassCtl("job1", 3), manager.Command{}); err != nil || !reflect.DeepEqual(r.ranAt, []bool{true, false, true}) {
			t.Fatalf("during %v: the one after it: %v, db ran when the source was opened %v", during, err, r.ranAt)
		}
	}
}

// Writes that are not recorded, a manager that knows no moment, and services
// that an earlier try left stopped: stopped before the source is read. What they
// left in the system's memory is waited for at the end all the same.
func TestServicesThatAreStoppedFirst(t *testing.T) {
	for _, name := range []string{"not recorded", "still stopped", "another reader", "an older manager"} {
		r := newLateRun(t)
		switch name {
		case "not recorded":
			r.recorded = false
		case "still stopped":
			if _, err := r.final(newPassCtl("job1", 3), manager.Command{FinalID: "f1"}); err != nil {
				t.Fatal(err)
			}
			for i := 0; servicesHeld() == nil && i < 500; i++ {
				time.Sleep(2 * time.Millisecond)
			}
		case "another reader":
			r.src.opensStop = false
		case "an older manager":
			r.older = true
		}
		r.ranAt = nil
		var written atomic.Bool
		r.f.whole = func() { time.Sleep(100 * time.Millisecond); written.Store(true) }
		if _, err := r.final(newPassCtl("job1", 3), manager.Command{FinalID: "f2"}); err != nil || !written.Load() || !reflect.DeepEqual(r.ranAt, []bool{false}) {
			t.Errorf("%s: %v; written out what they left: %v; db ran when the source was opened: %v", name, err, written.Load(), r.ranAt)
		}
		if got := r.calls(); got != "stop app, stop db" {
			t.Errorf("%s: %s", name, got)
		}
		r.back()
	}
}

// In an application group they run until it is this machine's turn: the copies
// of the machines before it can take hours.
func TestServicesThatAreStoppedFirstWaitForTheTurn(t *testing.T) {
	r := newLateRun(t)
	r.recorded = false
	ctl, done := newPassCtl("job1", 3), make(chan error, 1)
	ctl.turn = make(chan struct{})
	go func() { _, err := r.final(ctl, manager.Command{FinalID: "f1"}); done <- err }()
	r.waitSaid("waits with its own")
	if got := r.calls(); got != "" {
		t.Errorf("before the turn: %s", got)
	}
	ctl.itsTurn(tl())
	if err := <-done; err != nil || r.calls() != "stop app, stop db" {
		t.Errorf("%v, %s", err, r.calls())
	}
	r.back()
}

// The new VM holds the result of an earlier try, and the services ran since:
// it is not taken for this copy's, also when the line broke before the new VM
// heard what this copy is.
func TestResultFromBeforeTheServicesRan(t *testing.T) {
	r := newLateRun(t)
	if _, err := r.final(newPassCtl("job1", 3), manager.Command{FinalID: "f1"}); err != nil {
		t.Fatal(err)
	}
	r.back()
	servicesBackHere(tl(), "job1", "the cutover did not happen")
	b := bytes.Repeat([]byte("written since"), 1<<20/13+1)[:1<<20]
	if err := os.WriteFile(r.img, b, 0o600); err != nil {
		t.Fatal(err)
	}
	r.opened = func() { r.line.cut(false) }
	res, err := r.final(newPassCtl("job1", 3), manager.Command{FinalID: "f1", Resume: true})
	if err != nil || res.AlreadyFinal || r.line.calls.Load() != 3 {
		t.Fatalf("%v, %+v, %d connections", err, res, r.line.calls.Load())
	}
	if got, _ := os.ReadFile(r.out); !bytes.Equal(got, b) {
		t.Fatal("the new VM lacks what was written since")
	}
}

// Whether a copy that shows several moments may be used is the manager's word:
// "one" has it refused, for good; "any" is a person's yes.
func TestManagersWordOnACopyOfSeveralMoments(t *testing.T) {
	for _, moment := range []string{manager.MomentOne, manager.MomentAny} {
		t.Run(moment, func(t *testing.T) {
			r := newLateRun(t)
			r.f.lost = &transfer.NoRecordError{Why: "tracefs is not there"}
			r.line.calls.Add(-1) // a pass looks first whether the new VM can be reached
			res, err := managedPass(r.c, &agentFlags{blockKB: 256, workers: 1, retries: 20}, r.src,
				manager.Command{Job: "job1", Pass: 3, Token: lateTok, Targets: []string{r.line.addr}, Final: true, Moment: moment, Options: map[string]string{}}, newPassCtl("job1", 3))
			if moment == manager.MomentOne {
				if !transfer.IsMixed(err) || !transfer.IsFinal(err) {
					t.Fatalf("not refused: %v", err)
				}
			} else if err != nil || res.Moment == nil || !res.Moment.Mixed() {
				t.Fatalf("%v, %+v", err, res)
			}
		})
	}
}

// The connection is lost while the new VM adapts its system. What moment the copy
// shows is still known with the answer that is fetched after that, so that the
// manager warns of a copy without one, and a person's word for it is used up.
func TestMomentOfACopyWhoseAnswerWasLost(t *testing.T) {
	r := newLateRun(t)
	r.f.lost = &transfer.NoRecordError{Why: "tracefs is not there"}
	r.line = newLine(t, e2eReceiverThat(t, filepath.Join(t.TempDir(), "new.img"), 1<<20, "job1", lateTok,
		func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
			r.line.cut(false)
			return "adapted", nil
		}))
	res, err := managedPass(r.c, &agentFlags{blockKB: 256, workers: 1, retries: 20}, r.src,
		manager.Command{Job: "job1", Pass: 3, Token: lateTok, Targets: []string{r.line.addr}, Final: true, FinalID: "f1", Moment: manager.MomentAny, Options: map[string]string{}}, newPassCtl("job1", 3))
	if err != nil || r.line.calls.Load() < 2 || res.FinalizeLog != "adapted" || res.Moment == nil || !res.Moment.Mixed() || res.Moment.Why == "" {
		t.Fatalf("%v, %+v", err, res)
	}
}

// The answer of a final copy was lost with the connection, and the agent has
// started anew since: only the new VM still knows what moment the copy shows.
func TestMomentThatOnlyTheNewVMKnows(t *testing.T) {
	r := newLateRun(t)
	r.f.lost = &transfer.NoRecordError{Why: "tracefs is not there"}
	r.line = newLine(t, e2eReceiverThat(t, filepath.Join(t.TempDir(), "new.img"), 1<<20, "job1", lateTok,
		func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
			return "adapted", nil
		}))
	for i, again := range []bool{false, true} {
		res, err := managedPass(r.c, &agentFlags{blockKB: 256, workers: 1, retries: 20}, r.src,
			manager.Command{Job: "job1", Pass: 3 + i, Token: lateTok, Targets: []string{r.line.addr}, Final: true, FinalID: "f1", Resume: again, Moment: manager.MomentAny, Options: map[string]string{}}, newPassCtl("job1", 3))
		if err != nil || res.AlreadyFinal != again || res.Moment == nil || !res.Moment.Mixed() {
			t.Fatalf("again %v: %v, %+v", again, err, res)
		}
	}
}
