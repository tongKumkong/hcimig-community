package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// servicesOf gives this test's machine the services of f and a record of its
// own, and returns what the agent says.
func servicesOf(t *testing.T, f svcControl) *safeBuf {
	t.Helper()
	svcMu.Lock() // what a final copy before this one still writes down (servicesAfterFinal) is not taken for this one's
	here, known, file := servicesHere, servicesKnown, svcRecordFile
	p := filepath.Join(t.TempDir(), "hcimig", "stopped-services.json")
	servicesHere = func(*trace.Logger) svcControl { return f }
	servicesKnown = func() bool { return true }
	svcRecordFile = func() string { return p }
	svcNow.Store(nil)
	svcMu.Unlock()
	said := &safeBuf{}
	trace.SetDefault(trace.New(trace.Options{Node: "db01", Role: "source", Stderr: said}))
	t.Cleanup(func() {
		svcMu.Lock()
		defer svcMu.Unlock()
		servicesHere, servicesKnown, svcRecordFile = here, known, file
		svcNow.Store(nil)
	})
	return said
}

func backSaid(r manager.Report) bool { return r.Services != nil && r.Services.Back }

// Services are stopped only when the new VM has answered: with the link down
// they run on through all attempts.
func TestServicesRunUntilTheNewVMAnswers(t *testing.T) {
	defer func(a, b time.Duration) { retryStep, preDialFor = a, b }(retryStep, preDialFor)
	retryStep, preDialFor = 5*time.Millisecond, 200*time.Millisecond
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	asked := 0
	src.stopServices = func() error { asked++; return nil }
	o := (&agentFlags{blockKB: 256, workers: 1}).sendOptions(nil)
	o.Final = true
	_, err := runPassCtl(svcLog(), src, closedPort(t), "job1", "tok-services-01234567", false, nil, o, 2, nil, newPassCtl("job1", 3))
	if err == nil || !strings.Contains(err.Error(), "No service was stopped") || asked != 0 {
		t.Fatalf("the pass ends with %v; services were stopped %d time(s)", err, asked)
	}
}

// finalWith runs one final copy with services to stop, against a new VM that
// answers.
func finalWith(t *testing.T, c *mgrClient, src *passSource, cmd manager.Command) error {
	t.Helper()
	return finalThat(t, c, src, cmd, nil)
}

// finalThat: the new VM adapts the system it received with finalize.
func finalThat(t *testing.T, c *mgrClient, src *passSource, cmd manager.Command, finalize transfer.FinalizeFunc) error {
	t.Helper()
	const tok = "tok-services-0123456789"
	addr := e2eReceiverThat(t, filepath.Join(t.TempDir(), "out.img"), 1<<20, "job1", tok, finalize)
	cmd.Job, cmd.Pass, cmd.Token, cmd.Targets, cmd.Final, cmd.ServicesAlone, cmd.Options = "job1", 3, tok, []string{addr}, true, 900, map[string]string{}
	_, err := managedPass(c, &agentFlags{blockKB: 256, workers: 1, retries: 1}, src, cmd, newPassCtl("job1", 3))
	return err
}

// The final copy fails after its services were stopped: they are started at
// once, without an order, and the manager hears both.
func TestServicesComeBackWhenTheFinalCopyFails(t *testing.T) {
	f := newFakeSvc("db", "app")
	f.deps["db"] = []string{"app"}
	servicesOf(t, f)
	fm, c := newFakeMgr(t)
	ran := true
	src := &passSource{open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		ran = f.running["db"] || f.running["app"]
		return nil, nil, nil, errors.New("the disk does not open")
	}}
	if err := finalWith(t, c, src, manager.Command{StopServices: []string{"db"}}); err == nil || !strings.Contains(err.Error(), "does not open") || ran {
		t.Fatalf("error %v, services running when the source was opened: %v", err, ran)
	}
	fm.wait(t, func(r manager.Report) bool {
		return r.Services != nil && !r.Services.Back && reflect.DeepEqual(r.Services.Stopped, []string{"app", "db"})
	})
	r := fm.wait(t, backSaid)
	if !reflect.DeepEqual(r.Services.Started, []string{"db", "app"}) || r.Job != "job1" || r.Pass != 3 {
		t.Fatalf("the word: %+v", r.Services)
	}
	svcMu.Lock()
	defer svcMu.Unlock()
	if !f.running["db"] || !f.running["app"] || servicesHeld() != nil {
		t.Fatalf("running %v", f.running)
	}
}

// The new system is told which services ran as the final copy began: before hcimig stopped
// any, and with those that an earlier try has left stopped. By hand it starts them only
// where the manager says so.
func TestWhatRanIsToldToTheNewSystem(t *testing.T) {
	f := newFakeSvc("db", "app")
	servicesOf(t, f)
	was := ownServices
	t.Cleanup(func() { ownServices = was })
	var asked []string
	ownServices = func(stopped []string) (auto, hand []string) {
		asked = append(asked, fmt.Sprintf("db runs %v, stopped %q", f.running["db"], stopped))
		return []string{"db", "app"}, []string{"till.service", "My Sync"}
	}
	_, c := newFakeMgr(t)
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	for _, how := range []string{manager.OwnServicesStart, manager.OwnServicesLook, ""} {
		if err := finalWith(t, c, src, manager.Command{StopServices: []string{"db"}, OwnServices: how}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []string{`db runs true, stopped []`, `db runs false, stopped ["db"]`}; !reflect.DeepEqual(asked, want) {
		t.Errorf("asked: %q, want %q", asked, want)
	}
	for how, want := range map[string]map[string]string{
		manager.OwnServicesLook:  {"ran_auto": "db;app"},
		manager.OwnServicesStart: {"ran_auto": "db;app", "ran_by_hand": "till.service;My Sync"},
	} {
		opts := map[string]string{}
		if ranBefore(svcLog(), manager.Command{Job: "job1", OwnServices: how}, opts); !reflect.DeepEqual(opts, want) {
			t.Errorf("%s: %v, want %v", how, opts, want)
		}
	}
}

// A good final copy: its services stay stopped, each poll says so, and they
// come back by themselves when the manager is gone.
func TestServicesOfAFinalCopyWhoseManagerIsGone(t *testing.T) {
	f := newFakeSvc("db")
	servicesOf(t, f)
	fm, c := newFakeMgr(t)
	src := (&pausingSource{img: randImage(t, t.TempDir(), 1<<20)}).pass()
	if err := finalWith(t, c, src, manager.Command{StopServices: []string{"db"}}); err != nil {
		t.Fatal(err)
	}
	for i := 0; servicesHeld() == nil && i < 200; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if h := servicesHeld(); h == nil || h.Job != "job1" || h.Stage != manager.ServicesCopied || !reflect.DeepEqual(h.Services, []string{"db"}) {
		t.Fatalf("a poll says %+v", h)
	}
	now := time.Now()
	servicesWatch(c, now.Add(14*time.Minute), now)
	if f.running["db"] {
		t.Fatal("started after 14 minutes")
	}
	servicesWatch(c, now.Add(16*time.Minute), now)
	r := fm.wait(t, backSaid)
	if !f.running["db"] || servicesHeld() != nil || !strings.Contains(r.Services.Why, "the manager was not heard for 15m0s") {
		t.Fatalf("running %v, the word %+v", f.running["db"], r.Services)
	}
}

// The word with the end of a final copy is as true when it goes out as when that
// copy ended: the manager may hear it only after the services were started again.
func TestTheEndOfAFinalCopySaysThatServicesRanAgain(t *testing.T) {
	f := newFakeSvc("db", "app")
	servicesOf(t, f)
	at := time.Now()
	svcMu.Lock()
	f.running["db"], f.running["app"] = false, false
	err := svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"app", "db"}, Stage: svcCopied, Copied: &at, AloneS: 900})
	svcMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	word := servicesStopped("job1")
	if w := servicesSince(word, "job1"); w != word {
		t.Fatalf("still stopped: %+v", w)
	}
	_, c := newFakeMgr(t)
	servicesWatch(c, time.Now().Add(16*time.Minute), time.Now())
	w := servicesSince(word, "job1")
	if !w.Back || !reflect.DeepEqual(w.Started, []string{"app", "db"}) || len(w.Stopped) != 0 {
		t.Fatalf("started again: %+v", w)
	}
	if again := servicesSince(w, "job1"); again != w {
		t.Fatalf("the next try: %+v", again)
	}
	for _, w := range []*manager.ServicesReport{nil, {}} { // none chosen; none was running
		if got := servicesSince(w, "job1"); got != w {
			t.Fatalf("nothing was stopped: %+v", got)
		}
	}
}

// The agent died while the final copy ran, or the machine was restarted: the
// next one starts what the record names. One that died after the copy leaves
// it to the manager.
func TestServicesLeftByAnAgentThatDied(t *testing.T) {
	for _, stage := range []string{svcInFinal, svcCopied, svcKept, ""} {
		f := newFakeSvc()
		f.running["db"] = false
		servicesOf(t, f)
		fm, c := newFakeMgr(t)
		at := time.Now()
		if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: stage, Copied: &at, AloneS: 900}); err != nil {
			t.Fatal(err)
		}
		servicesLeft(c)
		if want := stage == svcInFinal; f.running["db"] != want {
			t.Fatalf("stage %q: running %v, want %v", stage, f.running["db"], want)
		}
		if stage == svcInFinal {
			fm.wait(t, backSaid)
		} else if h := servicesHeld(); h == nil || h.Stage != stage {
			t.Fatalf("stage %q: a poll says %+v", stage, h)
		}
	}
}

// The agent died during a final copy, and the next one started the services. Its
// word on that found no manager until the next try had stopped them once more:
// the manager would take it for that stop, and have them run beside the new VM.
func TestTheWordOnServicesThatAreStoppedOnceMoreIsNotSent(t *testing.T) {
	servicesOf(t, newFakeSvc())
	fm, c := newFakeMgr(t)
	word := &manager.ServicesReport{Back: true, Started: []string{"app"}, Failed: []string{"db: it does not start"}, Why: "the agent died"}
	noteRecord(&svcRecord{Job: "job1", At: time.Now().Add(time.Minute), Stopped: []string{"app", "db"}, Stage: svcInFinal})
	tellServices(c, "job1", 0, word)
	fm.mu.Lock()
	n := len(fm.reports)
	fm.mu.Unlock()
	if n != 0 {
		t.Fatalf("stopped again since, and the manager is told that they run: %+v", fm.reports)
	}
	// What could not be started is still on the record of that stop.
	noteRecord(&svcRecord{Job: "job1", At: time.Now().Add(-time.Minute), Stopped: []string{"db"}, Stage: svcInFinal})
	tellServices(c, "job1", 0, word)
	fm.wait(t, backSaid)
}

// hcimig is removed while services are stopped: they are started, unless the
// new VM took over or the machine goes off for it.
func TestServicesBeforeHcimigIsRemoved(t *testing.T) {
	for _, x := range []struct {
		stage   string
		goesOff bool
		want    bool
	}{{svcInFinal, false, true}, {svcCopied, false, true}, {svcCopied, true, false}, {svcStay, false, false}, {svcKept, false, false}, {"", false, false}} {
		f := newFakeSvc()
		f.running["db"] = false
		said := servicesOf(t, f)
		if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: x.stage}); err != nil {
			t.Fatal(err)
		}
		servicesBeforeRemoval(tl(), x.goesOff)
		if f.running["db"] != x.want {
			t.Errorf("%+v: running %v", x, f.running["db"])
		}
		if !x.want && !strings.Contains(said.String(), "stay stopped: db") {
			t.Errorf("%+v: nobody is told:\n%s", x, said.String())
		}
	}
}

// A final copy asked for again may hand out the result of the earlier try
// only while the services stayed stopped since.
func TestFinalCopyAgainAfterTheServicesRan(t *testing.T) {
	const words = "the chosen services ran in between"
	for _, still := range []bool{true, false} {
		f := newFakeSvc("db")
		said := servicesOf(t, f)
		fm, c := newFakeMgr(t)
		if still {
			f.running["db"] = false
			svcMu.Lock()
			svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcCopied})
			svcMu.Unlock()
		}
		var opened int32
		src := &passSource{open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			atomic.AddInt32(&opened, 1)
			return nil, nil, nil, errors.New("opened")
		}}
		finalWith(t, c, src, manager.Command{StopServices: []string{"db"}, Resume: true, FinalID: "f1"})
		if got := !strings.Contains(said.String(), words); got != still || opened != 1 {
			t.Errorf("still stopped %v: the earlier result may be used %v, opened %d", still, got, opened)
		}
		fm.wait(t, backSaid) // it failed: they are started again beside this test
	}
}

// After a good final copy the machine is restarted, and its services with it, or
// somebody starts one. The next hcimig looks before a poll says that they are
// stopped; what it found is said with every poll, by a later one too, and what
// becomes of the others is the manager's to say.
func TestServicesThatRanAgainAfterTheFinalCopy(t *testing.T) {
	defer func(f func() time.Duration) { svcUp = f }(svcUp)
	const long = 5 * time.Hour
	copied := time.Now().Add(-10 * time.Minute)
	for _, x := range []struct {
		name string
		up   time.Duration // the machine runs for this long
		run  string
		was  time.Time // its clock when the final copy ended
		want string
	}{
		{"nothing happened", long, "", copied, ""},
		{"for how long it runs is not known", 0, "", copied, ""},
		{"restarted, and they start late", time.Minute, "", copied, "this machine was restarted after the final copy"},
		{"restarted", time.Minute, "db", copied, "this machine was restarted after the final copy; running now: db"},
		{"restarted, with a clock that went back", time.Minute, "", time.Now().Add(24 * time.Hour), "this machine was restarted after the final copy"},
		{"started by hand", long, "app", copied, "something on this machine started them again: app"},
	} {
		f := newFakeSvc()
		f.running["db"], f.running["app"] = x.run == "db", x.run == "app"
		servicesOf(t, f)
		f.atRuns = func() {
			if h := servicesHeld(); h != nil {
				t.Errorf("%s: a poll says %+v before it was looked at", x.name, h)
			}
		}
		_, c := newFakeMgr(t)
		svcUp = func() time.Duration { return x.up }
		was := x.was
		if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"app", "db"}, Stage: svcCopied, Copied: &was, AloneS: 900, UpS: int64((long - 10*time.Minute) / time.Second)}); err != nil {
			t.Fatal(err)
		}
		servicesLeft(c)
		if h := servicesHeld(); h == nil || h.Again != x.want || h.Stage != manager.ServicesCopied || len(h.Services) != 2 {
			t.Errorf("%s: a poll says %+v", x.name, h)
		}
		if len(f.calls) != 0 || servicesStillStopped("job1") != (x.want == "") {
			t.Errorf("%s: %v; still stopped %v", x.name, f.calls, servicesStillStopped("job1"))
		}
		// Stopped by hand since, and hcimig is started once more.
		f.running["db"], f.running["app"], f.atRuns = false, false, nil
		svcUp = func() time.Duration { return long }
		svcNow.Store(nil)
		servicesLeft(c)
		if h := servicesHeld(); h == nil || h.Again != x.want {
			t.Errorf("%s: the next one says %+v", x.name, h)
		}
	}
}

// A service that is started while this program runs is found by the look that
// goes on, and at once when the manager asks before it starts the new VM. What
// cannot be seen is not said to run.
func TestServicesAreLookedAtWhileTheCutoverWaits(t *testing.T) {
	at := time.Now()
	for _, x := range []struct {
		name, stage, run string
		fail, paused     bool
		watch, ask, err  string
	}{
		{name: "stopped still", stage: svcCopied},
		{name: "started", stage: svcCopied, run: "db", watch: "started them again: db", ask: "started them again: db"},
		{name: "started, and that the copy is over is not written down yet", stage: svcInFinal, run: "db", ask: "started them again: db"},
		{name: "it cannot be seen", stage: svcCopied, run: "db", fail: true, err: "db: no answer from Windows"},
		{name: "its writes are paused", stage: svcCopied, run: "db", paused: true},
		{name: "the new VM took over", stage: svcKept, run: "db"},
	} {
		f := newFakeSvc()
		f.running["db"], f.running["app"], f.lookFail["db"] = x.run == "db", false, x.fail
		servicesOf(t, f)
		if x.paused {
			atomic.AddInt32(&writesPaused, 1)
		}
		svcMu.Lock()
		svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"app", "db"}, Stage: x.stage, Copied: &at})
		servicesLook(tl(), false)
		again := svcNow.Load().Again
		svcMu.Unlock()
		if (again == "") != (x.watch == "") || !strings.Contains(again, x.watch) {
			t.Errorf("%s: the look that goes on says %q", x.name, again)
		}
		h := servicesAnswer(tl(), "job1", "q7", false)
		if h.Look != "q7" || h.Job != "job1" || (h.Again == "") != (x.ask == "") || !strings.Contains(h.Again, x.ask) || (h.LookError == "") != (x.err == "") || !strings.Contains(h.LookError, x.err) {
			t.Errorf("%s: the answer is %+v", x.name, h)
		}
		if x.paused {
			atomic.AddInt32(&writesPaused, -1)
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: %v", x.name, f.calls)
		}
	}
	// They were started again on an order, or because the manager was gone.
	servicesOf(t, newFakeSvc("db"))
	fm, c := newFakeMgr(t)
	servicesAsked(c, manager.Command{Job: "job1", Pass: 3, Options: map[string]string{"id": "q8"}})
	r := fm.wait(t, func(r manager.Report) bool { return r.ServicesHeld != nil })
	if h := r.ServicesHeld; r.Job != "job1" || r.Pass != 3 || h.Look != "q8" || h.Again == "" || h.Stage != manager.ServicesCopied {
		t.Errorf("without a record: %+v", h)
	}
}

// The next try of the final copy stops them again: what was said of the one before
// is over.
func TestANewFinalCopyForgetsThatServicesRan(t *testing.T) {
	f := newFakeSvc("db")
	at := time.Now()
	st := &memStore{rec: &svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcCopied, Copied: &at, UpS: 7, Again: "this machine was restarted after the final copy"}}
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"db"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if st.rec.Again != "" || st.rec.UpS != 0 || f.running["db"] {
		t.Fatalf("%+v, running %v", st.rec, f.running)
	}
}

// The manager asks a few seconds after the final copy whether they are stopped still.
// What is written down at the copy's end does not hold that up: on Windows each full
// look is a PowerShell, and a directory service has half a dozen services with it.
func TestTheEndOfAFinalCopyIsWrittenDownAtOnce(t *testing.T) {
	f := newFakeSvc("db")
	f.running["app"] = false
	st := &memStore{rec: &svcRecord{Job: "job1", Stopped: []string{"app", "db"}, Stage: svcInFinal}}
	again, err := finalCopyWell(f, st, "job1", 15*time.Minute, time.Now())
	if err != nil || !reflect.DeepEqual(again, []string{"db"}) || st.rec.Stage != svcCopied || f.looks != 0 {
		t.Fatalf("%v, %v, %+v, %d full look(s)", again, err, st.rec, f.looks)
	}
}

// Right before the new VM is started the manager says that they stay stopped. From
// then on a manager that is not heard is no sign that this machine is in use: nothing
// is started here by itself, by this hcimig or by the next one. A start by somebody
// else and a restart of the machine are noticed as before.
func TestServicesStayStoppedOnceTheNewVMIsAboutToStart(t *testing.T) {
	defer func(f func() time.Duration) { svcUp = f }(svcUp)
	svcUp = func() time.Duration { return 5 * time.Hour }
	ago := time.Now().Add(-time.Hour)
	for _, stage := range []string{svcInFinal, svcCopied} {
		f := newFakeSvc()
		f.running["db"] = false
		servicesOf(t, f)
		rec := &svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: stage}
		if stage == svcCopied {
			rec.Copied, rec.AloneS, rec.UpS = &ago, 900, 1
		}
		svcMu.Lock()
		svcStoreHere().save(rec)
		svcMu.Unlock()
		fm, c := newFakeMgr(t)
		servicesAsked(c, manager.Command{Job: "job1", Pass: 3, Options: map[string]string{"id": "q1", "stay": "1"}})
		r := fm.wait(t, func(r manager.Report) bool { return r.ServicesHeld != nil })
		if h := r.ServicesHeld; h.Stage != manager.ServicesStay || h.Again+h.LookError+h.StayError != "" || h.Look != "q1" {
			t.Fatalf("%q: the answer is %+v", stage, h)
		}
		disk, err := (svcFile{svcRecordFile()}).load()
		if err != nil || disk.Stage != svcStay || disk.Copied == nil || disk.UpS == 0 {
			t.Fatalf("%q: on the disk is %+v (%v)", stage, disk, err)
		}
		// The end of the final copy is written down late: it does not take that back.
		servicesAfterFinal(c, tl(), manager.Command{Job: "job1", ServicesAlone: 900}, nil)
		time.Sleep(20 * time.Millisecond)
		for i := 0; i < 2; i++ {
			servicesWatch(c, time.Now().Add(24*time.Hour), ago)
			if h := servicesHeld(); f.running["db"] || h == nil || h.Stage != manager.ServicesStay || h.Again != "" {
				t.Fatalf("%q: after a day without the manager: running %v, a poll says %+v", stage, f.running["db"], h)
			}
			svcNow.Store(nil)
			servicesLeft(c) // the next hcimig on this machine
		}
		// Somebody starts it.
		f.running["db"] = true
		svcMu.Lock()
		servicesLook(tl(), false)
		svcMu.Unlock()
		if h := servicesHeld(); !strings.Contains(h.Again, "started them again: db") {
			t.Errorf("%q: started by hand: %+v", stage, h)
		}
	}
}

// What cannot be written down is not confirmed, and the manager hears why.
func TestServicesThatCannotBeKeptAreNotConfirmed(t *testing.T) {
	for why, set := range map[string]func(t *testing.T) (undo func()){
		"writes are still paused": func(*testing.T) func() {
			atomic.AddInt32(&writesPaused, 1)
			return func() { atomic.AddInt32(&writesPaused, -1) }
		},
		"could not be written down": func(t *testing.T) func() {
			file, no := svcRecordFile, filepath.Join(t.TempDir(), "no-folder")
			if err := os.WriteFile(no, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			svcRecordFile = func() string { return filepath.Join(no, "stopped-services.json") }
			return func() { svcRecordFile = file }
		},
	} {
		f := newFakeSvc()
		f.running["db"] = false
		servicesOf(t, f)
		at := time.Now()
		svcMu.Lock()
		svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcCopied, Copied: &at, AloneS: 900})
		svcMu.Unlock()
		undo := set(t)
		h := servicesAnswer(tl(), "job1", "q1", true)
		undo()
		if h.Stage != manager.ServicesCopied || !strings.Contains(h.StayError, why) || h.LookError+h.Again != "" {
			t.Errorf("%s: %+v", why, h)
		}
		if r := svcNow.Load(); r.overdue(at.Add(time.Hour), at) == "" {
			t.Errorf("%s: they would stay stopped without the manager, and nobody was told", why)
		}
	}
}

// The order to start them comes right before the one to remove hcimig: they are
// started, although the new VM was about to be.
func TestServicesOrderedBackBeforeTheRemoval(t *testing.T) {
	f := newFakeSvc()
	f.running["db"] = false
	servicesOf(t, f)
	defer svcStartFor.Store("")
	svcStartFor.Store("job1")
	if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcStay}); err != nil {
		t.Fatal(err)
	}
	servicesBeforeRemoval(tl(), false)
	if !f.running["db"] {
		t.Fatal("hcimig is gone, and nobody would start them")
	}
}

// The writes are kept paused until the source is off the network. That the services
// stay stopped cannot be written down before, and no word of the manager comes after it: it
// is written down once the writes go on (the lab, 2026-12-25: fifteen minutes
// after a good cutover two sources started their databases again).
func TestServicesStayStoppedOnASourceThatLeftTheNetworkPaused(t *testing.T) {
	defer func(f func() time.Duration) { svcUp = f }(svcUp)
	svcUp = func() time.Duration { return 5 * time.Hour }
	ago := time.Now().Add(-time.Hour)
	for _, then := range []string{"disconnect", "shutdown"} {
		f := newFakeSvc()
		f.running["db"] = false
		servicesOf(t, f)
		svcMu.Lock()
		svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcCopied, Copied: &ago, AloneS: 900, UpS: 1})
		svcMu.Unlock()
		var pz *pauseWatch
		pz = newPauseWatch(func() { pz.gone() })
		parkPause(tl().With("job1", 7), "job1", 7, pz.release, func() error { return nil })
		if h := servicesAnswer(tl(), "job1", "q1", true); h.Stage != svcCopied || !strings.Contains(h.StayError, "still paused") {
			t.Fatalf("%s: under the pause: %+v", then, h)
		}
		if !offWhilePaused(tl(), then, pausedOff{
			cards:    func() ([]string, error) { return []string{"eth0"}, nil },
			say:      func(string, []string) error { return nil },
			down:     func([]string) []string { return nil },
			stay:     func() error { return servicesStayOff("job1") },
			persist:  func(string) error { return nil },
			shutdown: func() error { return nil },
		}) {
			t.Fatalf("%s: not carried out", then)
		}
		if disk, err := (svcFile{svcRecordFile()}).load(); err != nil || disk.Stage != svcStay {
			t.Fatalf("%s: on the disk is %+v (%v)", then, disk, err)
		}
		_, c := newFakeMgr(t)
		servicesWatch(c, time.Now().Add(24*time.Hour), ago)
		if f.running["db"] {
			t.Fatalf("%s: the old machine's database runs again", then)
		}
	}
}
