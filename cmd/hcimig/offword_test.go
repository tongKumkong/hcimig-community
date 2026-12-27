package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
)

// The manager is away when the source goes off: until 2026-12-24 the reader
// gave its word up after ten seconds, and nobody started the source again.
func TestTheWordThatTheSourceIsOffIsNotGivenUp(t *testing.T) {
	tries, pause := offWordTries, offWordPause
	offWordTries, offWordPause = 2, time.Millisecond
	defer func() { offWordTries, offWordPause = tries, pause }()
	var mu sync.Mutex
	away := true
	var got []manager.Report
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if away {
			w.WriteHeader(502)
			return
		}
		var rep manager.Report
		json.NewDecoder(r.Body).Decode(&rep)
		got = append(got, rep)
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	on := true
	src := &passSource{name: "db1", platform: "vmware", shutdown: justShut(func() error { on = false; return nil }), isOff: func() (bool, error) { return !on, nil }}
	cmd := manager.Command{Job: "j1", Pass: 3, Final: true, ShutdownFirst: true}
	if err := shutSourceFirst(c, tl().With("j1", 3), src, cmd, newPassCtl("j1", 3)); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if on || len(got) != 0 {
		t.Errorf("on %v, heard %d", on, len(got))
	}
	away = false
	mu.Unlock()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the source is off and the manager is never told")
		}
	}
	if r := got[0]; !r.SourceOff || r.Job != "j1" || r.Pass != 3 || r.Done || r.SourceDone != "" {
		t.Fatalf("the word: %+v", r)
	}
	// The end of the copy says it once more; another copy's says nothing.
	var end manager.Report
	if w := src.off.say("j1", 3, &end); w != "off" || !end.SourceOff {
		t.Fatalf("the end's word: %q %+v", w, end)
	}
	end = manager.Report{}
	if w := src.off.say("j1", 4, &end); w != "nothing" || end.SourceOff {
		t.Fatalf("another copy's end: %q %+v", w, end)
	}
}

// The copy waited for the manager's answer to that word with the source off: a manager that
// takes the connection and does not answer (its host stands still, its link is dead) held it up
// for a minute a try, five times over.
func TestTheCopyDoesNotWaitForTheManagerToHearThatTheSourceIsOff(t *testing.T) {
	const silent = 2 * time.Second
	heard := make(chan manager.Report, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep manager.Report
		json.NewDecoder(r.Body).Decode(&rep)
		time.Sleep(silent)
		w.Write([]byte("{}"))
		heard <- rep
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	off := false
	src := &passSource{name: "db1", platform: "vmware", shutdown: justShut(func() error { off = true; return nil }), isOff: func() (bool, error) { return off, nil }}
	cmd := manager.Command{Job: "j1", Pass: 3, Final: true, ShutdownFirst: true}
	t0 := time.Now()
	if err := shutSourceFirst(c, tl().With("j1", 3), src, cmd, newPassCtl("j1", 3)); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(t0); d >= silent {
		t.Errorf("the source is off and its copy waited %s for the manager", d.Round(time.Millisecond))
	}
	if r := <-heard; !r.SourceOff || r.Job != "j1" || r.Pass != 3 {
		t.Errorf("the word: %+v", r)
	}
}

// A second try finds the source off: this program shut it down for the first
// one, and says so, not "off already" (which is never started again).
func TestASecondTryKnowsWhoShutTheSourceDown(t *testing.T) {
	on, shut := true, 0
	src := &passSource{name: "db1", platform: "vmware", isOff: func() (bool, error) { return !on, nil },
		shutdown: justShut(func() error { on = false; shut++; return nil }), start: func() error { on = true; return nil }}
	lt := tl().With("j1", 3)
	try := func(job string, pass int) (string, manager.Report) {
		did, was, _ := shutJob(lt, src, job)
		if did || was {
			src.off.done(job, pass, map[bool]string{true: "off", false: "was-off"}[did], nil, nil)
		}
		var r manager.Report
		return src.off.say(job, pass, &r), r
	}
	if w, _ := try("j1", 3); w != "off" || shut != 1 {
		t.Fatalf("first: %s, shut down %d times", w, shut)
	}
	if w, r := try("j1", 4); w != "off" || shut != 1 || !r.SourceOff || r.SourceWasOff {
		t.Fatalf("second: %s, shut down %d times, %+v", w, shut, r)
	}
	// Started again by hcimig, then shut down by a person.
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 4}); err != nil || !on {
		t.Fatal(err, on)
	}
	on = false
	if w, r := try("j1", 5); w != "was-off" || !r.SourceWasOff {
		t.Fatalf("shut down by a person: %s", w)
	}
	// Off for another machine's cutover is not off for this one.
	on = true
	try("j1", 6)
	if w, _ := try("j2", 1); w != "was-off" {
		t.Fatalf("another job: %s", w)
	}
}

// Nobody can say whether the source went off: this copy does not begin, and the
// manager does not hear that nothing was done. The next try finds the source off
// and knows who shut it down.
func TestASourceThatMayBeOff(t *testing.T) {
	off, silent := false, errors.New("no answer")
	src := &passSource{name: "db1", platform: "scp", isOff: func() (bool, error) { return off, silent },
		shutdown: justShut(func() error { return silent })}
	lt := tl().With("j1", 3)
	err := shutSourceFirst(nil, lt, src, manager.Command{Job: "j1", Pass: 3}, newPassCtl("j1", 3))
	var r manager.Report
	if w := src.off.say("j1", 3, &r); err == nil || w != "unknown" || r.SourceOff || r.SourceWasOff {
		t.Fatalf("%q %+v, %v", w, r, err)
	}
	off, silent = true, nil
	if did, wasOff, err := shutJob(lt, src, "j1"); !did || wasOff || err != nil {
		t.Fatalf("shut down %v, off before %v, %v", did, wasOff, err)
	}
	// It runs, and cannot be shut down: what that first try did is over.
	off = false
	src.shutdown = justShut(func() error { return errors.New("refused") })
	shutJob(lt, src, "j1")
	if src.off.shutFor("j1") {
		t.Fatal("a source that ran since counts as shut down by hcimig")
	}
}

// Cards may be off after a first try, and the second cannot disconnect them: the
// manager believes the source is off its network, so no copy may begin.
func TestCardsThatStayOnAfterAFirstTry(t *testing.T) {
	src := &passSource{name: "db1", platform: "scp", disconnect: func() (string, []manager.NetCard, error) {
		return "", nil, errors.New("refused")
	}}
	lt, cmd := tl().With("j1", 4), manager.Command{Job: "j1", Pass: 4}
	if err := disconnectSourceFirst(nil, lt, src, cmd); err != nil {
		t.Fatalf("the copy reads the source as it is: %v", err)
	}
	src.off.done("j1", 3, "net-off", []manager.NetCard{{ID: "net0"}}, nil)
	if err := disconnectSourceFirst(nil, lt, src, cmd); err == nil {
		t.Fatal("the copy began")
	}
}

// The cards of two tries: the second finds them disconnected and names none.
func TestTheCardsOfTwoTriesAddUp(t *testing.T) {
	var w offWord
	w.done("j1", 3, "net-off", []manager.NetCard{{ID: "4000"}}, nil)
	w.done("j1", 4, "net-off", nil, nil)
	w.done("j1", 4, "net-off", []manager.NetCard{{ID: "4000"}, {ID: "4001"}}, nil)
	var r manager.Report
	if got := w.say("j1", 4, &r); got != "net-off" || r.SourceNetOff == nil || len(r.SourceNetOff.Cards) != 2 {
		t.Fatalf("%s %+v", got, r.SourceNetOff)
	}
	w.back()
	if got := w.say("j1", 4, &r); got != "nothing" {
		t.Fatalf("connected again: %s", got)
	}
}

// A shutdown that failed may still end: its answer was lost, or the guest takes
// longer than its platform waits. The reader does not say that it did nothing,
// and a source it finds off later was not "off already".
func TestAFailedShutdownMayStillEnd(t *testing.T) {
	on := true
	src := &passSource{name: "db1", platform: "hyperv", isOff: func() (bool, error) { return !on, nil },
		shutdown: justShut(func() error { return errors.New("hyperv: shutdown: no answer within 10m0s") })}
	lt := tl().With("j1", 3)
	shutSourceFirst(nil, lt, src, manager.Command{Job: "j1", Pass: 3, Final: true, ShutdownFirst: true}, newPassCtl("j1", 3))
	var r manager.Report
	if w := src.off.say("j1", 3, &r); w != "unsure" || r.SourceOff || r.SourceWasOff {
		t.Fatalf("the end's word: %q %+v", w, r)
	}
	if w := src.off.say("j1", 4, &r); w != "unsure" {
		t.Fatalf("a next try that is refused before its shutdown: %q", w)
	}
	on = false // the guest is through with its updates
	if did, wasOff, _ := shutJob(lt, src, "j1"); !did || wasOff {
		t.Fatal("the next try takes it for off already, not by hcimig: it would never be started again")
	}
	src.off.back()
	on, src.shutdown = true, justShut(func() error { on = false; return errors.New("scp: no answer") })
	if did, wasOff, _ := shutJob(lt, src, "j1"); !did || wasOff {
		t.Fatal("the answer was lost, the source is off, and that is not known")
	}
}
