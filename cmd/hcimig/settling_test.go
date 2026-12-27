package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// fakeSettler is a running machine whose writes are recorded. busy: that many
// steps in a row name the first block as written to again.
type fakeSettler struct {
	mu      sync.Mutex
	paused  bool
	want    bool
	busy    int
	lost    error
	of      string // source.Session.SettleOf
	did     []string
	resumed []bool
}

func (f *fakeSettler) say(s string)             { f.mu.Lock(); f.did = append(f.did, s); f.mu.Unlock() }
func (f *fakeSettler) Flush(time.Duration) bool { return true }
func (f *fakeSettler) Still() bool              { return false }
func (f *fakeSettler) Room() int64              { return 16 << 20 }

func (f *fakeSettler) Wait(time.Duration) (bool, error) { return false, nil }
func (f *fakeSettler) WillStop() bool                   { return false }
func (f *fakeSettler) Stop() error                      { return nil }
func (f *fakeSettler) Stopped() bool                    { return false }
func (f *fakeSettler) FlushDisks() error                { return nil }

func (f *fakeSettler) WillPause() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.want && !f.paused }
func (f *fakeSettler) Step(bool) (time.Time, []transfer.StepAreas, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lost != nil {
		return time.Now(), nil, f.lost
	}
	var a transfer.StepAreas
	if f.busy > 0 && !f.paused {
		f.busy--
		a.Written = []transfer.Extent{{Offset: 0, Length: 4096}}
		a.Begun = a.Written
	}
	return time.Now(), []transfer.StepAreas{a}, nil
}
func (f *fakeSettler) Pause() error {
	if !writesArePaused() {
		return errors.New("a freeze began before this program knew of it")
	}
	f.say("pause")
	f.mu.Lock()
	f.paused = true
	f.mu.Unlock()
	return nil
}
func (f *fakeSettler) Resume(bool) {
	f.say("resume")
	f.mu.Lock()
	f.paused = false
	f.mu.Unlock()
}

// lookingSettler is one whose steps take long: a Windows machine's.
type lookingSettler struct {
	fakeSettler
	looks int
}

func (f *lookingSettler) Looks() bool { return true }
func (f *lookingSettler) StepAround(before, after []func()) (time.Time, []transfer.StepAreas, error) {
	before[0]()
	at, areas, err := f.Step(false)
	after[0]()
	f.mu.Lock()
	f.looks++
	f.mu.Unlock()
	return at, areas, err
}

// What the agent puts around a source's settler hands its looks on.
func TestLooksPassTheAgent(t *testing.T) {
	if (&passSettler{Settler: &fakeSettler{}}).Looks() {
		t.Fatal("a source whose steps are short has none")
	}
	f := &lookingSettler{fakeSettler: fakeSettler{busy: 5}}
	if _, _, res, err := settlingPass(t, f, false, false); err != nil || !res.Moment.Exact || f.looks == 0 {
		t.Fatalf("%v, %d looks", err, f.looks)
	}
}

// settlingPass makes a final copy of a fake running machine.
func settlingPass(t *testing.T, f transfer.Settler, late, hold bool) (string, *fakeSource, *transfer.SendResult, error) {
	t.Helper()
	ctl := newPassCtl("j1", 1)
	ctl.holdPause = hold
	return settlingPassOf(t, f, late, ctl, &said{})
}

// said is a record that can be read while it is written.
type said struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *said) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *said) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func settlingPassOf(t *testing.T, f transfer.Settler, late bool, ctl *passCtl, said *said) (string, *fakeSource, *transfer.SendResult, error) {
	t.Helper()
	dir := t.TempDir()
	fs := &fakeSource{img: randImage(t, dir, 3<<20)}
	src := fs.pass()
	open := src.open
	src.open = func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		m, sd, done, err := open(lt, quiesce, disks)
		src.settle, src.latePause, src.held = f, late, func() error { return nil }
		if f, ok := f.(*fakeSettler); ok {
			src.settleOf = f.of
		}
		return m, sd, done, err
	}
	addr := e2eReceiver(t, filepath.Join(dir, "dst.img"), 3<<20, "j1", "tok")
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: said})
	res, err := runPassCtl(lt, src, addr, "j1", "tok", late, nil, transfer.SendOptions{Final: true, RefuseMixed: true, FinalizeOptions: map[string]string{}}, 2, nil, ctl)
	return said.String(), fs, res, err
}

// A pause that was asked for begins at the end of the copy and ends with the
// last read; this program knows of it for exactly as long.
func TestLatePauseIsShort(t *testing.T) {
	f := &fakeSettler{want: true, busy: 4}
	out, fs, res, err := settlingPass(t, f, true, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := strings.Join(f.did, " "); got != "pause resume" {
		t.Errorf("did: %s", got)
	}
	if res.Moment == nil || !res.Moment.Exact || writesArePaused() || fs.held != 0 {
		t.Errorf("moment %+v, paused %v, source held %d", res.Moment, writesArePaused(), fs.held)
	}
	i, k, l := strings.Index(out, "source.freeze"), strings.Index(out, "source.thaw"), strings.Index(out, "at one moment")
	if i < 0 || k < i || l < 0 {
		t.Errorf("the record does not say pause, go on, moment:\n%s", out)
	}
}

// Kept until the machine is off the network: the last read does not end it.
func TestLatePauseIsKept(t *testing.T) {
	f := &fakeSettler{want: true}
	out, _, _, err := settlingPass(t, f, true, true)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	defer takePause(nil)
	want := map[bool]string{true: "pause", false: "pause resume"}[runtime.GOOS == "linux"] // only there it can be kept
	if got := strings.Join(f.did, " "); got != want || writesArePaused() != (runtime.GOOS == "linux") {
		t.Errorf("did: %s; paused %v", got, writesArePaused())
	}
}

// A machine too busy to follow ends the final copy at once, for good; a record
// that failed ends it too, but not for good.
func TestFinalCopyThatDoesNotSettleIsNotRepeated(t *testing.T) {
	f := &fakeSettler{lost: &transfer.NoRecordError{Why: "tracefs is not there"}}
	out, fs, _, err := settlingPass(t, f, false, false)
	if !transfer.IsMixed(err) || !transfer.IsFinal(err) || strings.Contains(out, "retrying in") || fs.held != 0 {
		t.Errorf("%v (held %d)\n%s", err, fs.held, out)
	}
	f = &fakeSettler{lost: errors.New("the kernel dropped 12 events")}
	out, _, _, err = settlingPass(t, f, false, false)
	if !transfer.IsRecordLost(err) || transfer.IsFinal(err) || strings.Contains(out, "retrying in") {
		t.Errorf("%v\n%s", err, out)
	}
}

// A Windows machine, of which only some volumes are read while it runs: the
// outcome says that it is about those.
func TestOutcomeNamesTheVolumesItIsAbout(t *testing.T) {
	f := &fakeSettler{of: "D:, F:", busy: 2}
	out, _, res, err := settlingPass(t, f, false, false)
	if err != nil || res.Moment == nil || res.Moment.Of != "D:, F:" || !res.Moment.Exact || !strings.Contains(out, "the final copy shows D:, F: as of one moment") {
		t.Errorf("%v: %+v\n%s", err, res, out)
	}
	f = &fakeSettler{of: "D:", lost: &transfer.NoRecordError{Why: "PhysicalDrive1: 3 events were lost", Lost: true}}
	if out, _, _, err = settlingPass(t, f, false, false); !transfer.IsMixed(err) || transfer.IsRecordLost(err) {
		t.Errorf("a record that failed is for a person to decide on here: %v\n%s", err, out)
	}
}

// What the source says of its shadow copies reaches the manager whole.
func TestManagerHearsAllOfTheShadowCopies(t *testing.T) {
	src := &passSource{}
	if n := src.shadowSaid(); n != nil {
		t.Fatalf("no Windows machine, and %+v", n)
	}
	src.shadow = &source.ShadowNote{}
	v := reflect.ValueOf(src.shadow).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch name := v.Type().Field(i).Name; v.Field(i).Interface().(type) {
		case string:
			v.Field(i).SetString(name)
		case []string:
			v.Field(i).Set(reflect.ValueOf([]string{name}))
		}
	}
	b, _ := json.Marshal(src.shadowSaid())
	var got source.ShadowNote
	if err := json.Unmarshal(b, &got); err != nil || !reflect.DeepEqual(got, *src.shadow) {
		t.Fatalf("%v: the manager hears\n%s\nof\n%+v", err, b, *src.shadow)
	}
}

// The pause at the end needs the record of writes. When that failed in this
// machine's last final copy, the next one is paused from its start; the one
// after a final copy that did not fail for it is not, nor another job's.
func TestPauseComesFirstAfterALostRecord(t *testing.T) {
	vm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	var says error
	src := &passSource{name: "db01"}
	late := false
	src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		late = src.lateMoment
		return nil, nil, nil, says
	}
	run := func(job string, freeze bool, e error) bool {
		says = e
		managedPass(c, &agentFlags{}, src, manager.Command{Job: job, Pass: 3, Token: "t", Targets: []string{vm.Addr().String()}, Options: map[string]string{},
			Final: true, Freeze: freeze, Moment: manager.MomentOne}, newPassCtl(job, 3))
		return late
	}
	lost, other := &transfer.RecordLostError{Err: errors.New("the kernel dropped 12 events")}, errors.New("no route to host")
	for i, x := range []struct {
		job    string
		freeze bool
		err    error
		late   bool
	}{
		{"j1", true, lost, true}, {"j2", true, other, true}, {"j1", true, lost, true},
		{"j1", true, lost, false}, {"j1", true, other, false}, {"j1", true, other, true},
		{"j1", false, lost, true}, {"j1", false, other, true},
	} {
		if got := run(x.job, x.freeze, x.err); got != x.late {
			t.Errorf("final copy %d of %s: its pause waits for the end: %v", i+1, x.job, got)
		}
	}
}

// A machine of an application group whose final copy runs ahead: the copy
// waits with its moment, goes on when the manager says that it is its turn,
// and ends at once when it is stopped.
func TestFinalCopyWaitsForItsTurn(t *testing.T) {
	run := func(end func(ctl *passCtl, lt *trace.Logger)) (string, error) {
		ctl := newPassCtl("j1", 1)
		ctl.turn = make(chan struct{})
		out := &said{}
		var err error
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, _, _, err = settlingPassOf(t, &fakeSettler{}, false, ctl, out)
		}()
		for i := 0; i < 2000 && !strings.Contains(out.String(), "waits for its turn"); i++ {
			select {
			case <-done:
				t.Errorf("ended before its turn: %v", err)
				return out.String(), err
			case <-time.After(5 * time.Millisecond):
			}
		}
		if s := out.String(); !strings.Contains(s, "waits for its turn") || strings.Contains(s, "at one moment") {
			t.Errorf("not waiting:\n%s", s)
		}
		end(ctl, trace.New(trace.Options{Node: "db01", Role: "source", Stderr: out}))
		<-done
		return out.String(), err
	}
	out, err := run(func(ctl *passCtl, lt *trace.Logger) { ctl.itsTurn(lt); ctl.itsTurn(lt) })
	if err != nil || strings.Count(out, turnText) != 1 || strings.Index(out, "at one moment") < strings.Index(out, turnText) {
		t.Errorf("%v\n%s", err, out)
	}
	if _, err = run(func(ctl *passCtl, _ *trace.Logger) { ctl.abort() }); err == nil || !strings.Contains(err.Error(), errStopped.Error()) {
		t.Errorf("a stop while it waits: %v", err)
	}
}

// What the manager goes by: a machine that says that it waits has not heard that
// it is its turn; the good end of the step says so, and it is there also for a
// copy that never had to wait (manager: groupTurnSaid).
func TestOnlyTheEndOfTheWaitSaysThatTheTurnWasHeard(t *testing.T) {
	for want, waits := range map[string]bool{trace.PhStart + ",," + trace.PhOK: true, trace.PhOK: false} {
		var mu sync.Mutex
		var ph []string
		lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said{}, Sink: func(e *trace.Event) {
			if e.Step == "source.turn" {
				mu.Lock()
				ph = append(ph, e.Ph)
				mu.Unlock()
			}
		}})
		ctl := newPassCtl("j1", 1)
		ctl.turn = make(chan struct{})
		if waits {
			for i := 0; i < 2; i++ {
				if more, err := ctl.awaitTurn(lt, time.Millisecond); !more || err != nil {
					t.Fatalf("did not wait: %v", err)
				}
			}
		}
		ctl.itsTurn(lt)
		mu.Lock()
		if got := strings.Join(ph, ","); got != want {
			t.Errorf("waits %v: the step says %q, not %q", waits, got, want)
		}
		mu.Unlock()
	}
}

// A pause that has to last as long as the copy waits for the turn before it
// begins; a copy that waits for nothing has nothing to wait for.
func TestPauseForTheWholeCopyWaitsForTheTurn(t *testing.T) {
	lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said{}})
	if newPassCtl("j1", 1).turnFirst(lt) != nil || (*passCtl)(nil).turnFirst(lt) != nil {
		t.Fatal("a copy at its turn waits")
	}
	ctl := newPassCtl("j1", 1)
	ctl.turn = make(chan struct{})
	wait, done := ctl.turnFirst(lt), make(chan error, 1)
	go func() { done <- wait() }()
	select {
	case err := <-done:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	ctl.itsTurn(lt)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	defer func(d time.Duration) { turnMax = d }(turnMax)
	turnMax = 0
	ctl = newPassCtl("j1", 1)
	ctl.turn = make(chan struct{})
	if err := ctl.turnFirst(lt)(); err == nil || !transfer.IsFinal(err) || !strings.Contains(err.Error(), "did not become this machine's turn") {
		t.Fatalf("waited for ever: %v", err)
	}
}

// The manager hears with every copy which disks' writes are not recorded, and
// how long the writes of this machine can be paused at most.
func TestManagerHearsHowLongAPauseLasts(t *testing.T) {
	src := localSource(source.Options{FreezeMaxMinutes: 240})
	if m := src.recordSaid(); m != nil {
		t.Fatalf("no copy of a running Linux machine yet: %+v", m)
	}
	src.unrecorded = &[]string{"sda (no event for it)"}
	if m := src.recordSaid(); m == nil || len(m.Unrecorded) != 1 || m.PauseMax != 240 {
		t.Fatalf("said %+v", m)
	}
}
