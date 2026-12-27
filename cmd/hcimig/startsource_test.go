package main

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// The source VM is started again only when nothing reads its disks any
// more: a copy that still runs here is ended first, one that is at the
// guest adaptation keeps the source off, and a shutdown that is still going
// on is waited for.
func TestStartSourceAgain(t *testing.T) {
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	old := abortGrace
	abortGrace = 200 * time.Millisecond
	defer func() { abortGrace = old }()
	cmd := manager.Command{Cmd: "start-source", Job: "j1", Pass: 3}
	var started int32
	src := &passSource{name: "vm", platform: "vmware", start: func() error { atomic.AddInt32(&started, 1); return nil }}

	// Nothing runs: started.
	if err := startSourceAgain(&agentBusy{}, src, cmd); err != nil || atomic.LoadInt32(&started) != 1 {
		t.Fatalf("idle: err %v, started %d", err, started)
	}
	// A copy still runs: it is told to stop, and the start waits for its end.
	st := &agentBusy{}
	ctl := newPassCtl("j1", 3)
	st.running, st.ctl = true, ctl
	var endedAt, startedAt atomic.Int64
	src.start = func() error { startedAt.Store(time.Now().UnixNano()); return nil }
	go func() {
		for !ctl.stopped() {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond) // releasing the source
		endedAt.Store(time.Now().UnixNano())
		close(ctl.done)
	}()
	if err := startSourceAgain(st, src, cmd); err != nil || endedAt.Load() == 0 || startedAt.Load() < endedAt.Load() {
		t.Fatalf("with a running copy: err %v, copy ended %d, source started %d", err, endedAt.Load(), startedAt.Load())
	}
	// A copy that hangs: released after the grace time, then started.
	st = &agentBusy{}
	hung := newPassCtl("j1", 3)
	st.running, st.ctl = true, hung
	var released int32
	hung.setRelease(func() { atomic.AddInt32(&released, 1) })
	if err := startSourceAgain(st, src, cmd); err != nil || atomic.LoadInt32(&released) != 1 || st.running {
		t.Fatalf("with a hanging copy: err %v, released %d, still busy %v", err, released, st.running)
	}
	// At the guest adaptation: the cutover is happening, the source stays off.
	st = &agentBusy{}
	fin := newPassCtl("j1", 3)
	fin.markFinalizing()
	st.running, st.ctl = true, fin
	n := startedAt.Load()
	if err := startSourceAgain(st, src, cmd); err == nil || !strings.Contains(err.Error(), "is not started") || startedAt.Load() != n {
		t.Fatalf("at the adaptation: err %v, started again %v", err, startedAt.Load() != n)
	}
	// A shutdown of it still going on: the start comes after it.
	var order []string
	src.start = func() error { order = append(order, "start"); return nil }
	srcPower.Lock()
	go func() {
		time.Sleep(80 * time.Millisecond)
		order = append(order, "shutdown ended")
		srcPower.Unlock()
	}()
	if err := startSourceAgain(&agentBusy{}, src, cmd); err != nil || strings.Join(order, ", ") != "shutdown ended, start" {
		t.Fatalf("during a shutdown: err %v, order %v", err, order)
	}
	// It cannot be started: said in capitals; a platform without the call says so.
	src.start = func() error { return errors.New("vmware: no permission") }
	if err := startSourceAgain(&agentBusy{}, src, cmd); err == nil || !strings.Contains(err.Error(), "the source is still off") {
		t.Fatalf("a failed start: %v", err)
	}
	if err := startSourceAgain(&agentBusy{}, &passSource{name: "vm", platform: "hyperv"}, cmd); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("a platform without the call: %v", err)
	}
	// The lab, release 148: the source had been started by hand after the
	// cutover. It is not started, and the step says so with a field the
	// manager words its record by.
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	starts := 0
	running := &passSource{name: "vm", platform: "hyperv", isOff: func() (bool, error) { return false, nil }, start: func() error { starts++; return nil }}
	running.off.done(cmd.Job, cmd.Pass, "off", nil, nil)
	err := startSourceAgain(&agentBusy{}, running, cmd)
	var end *trace.Event
	for _, e := range tl().Recent(50) {
		if e.Step == "power.source-on" && e.Ph == trace.PhOK {
			e := e
			end = &e
		}
	}
	if err != nil || starts != 0 || end == nil || end.Msg != "the source VM was running already (started outside hcimig): nothing was started" || end.F["was_running"] != true {
		t.Fatalf("running already: err %v, started %d, end %+v", err, starts, end)
	}
	// Off: started as before.
	running.isOff = func() (bool, error) { return true, nil }
	if err := startSourceAgain(&agentBusy{}, running, cmd); err != nil || starts != 1 {
		t.Fatalf("off: err %v, started %d", err, starts)
	}
	// The readers' words for cards found connected already.
	for _, s := range []string{"every card hcimig had disconnected is connected already", "every adapter hcimig had disconnected is on a virtual switch already"} {
		if !cardsAlreadyOn(s) {
			t.Fatal(s)
		}
	}
	if cardsAlreadyOn("connected again as before: Network adapter 1") {
		t.Fatal("a reconnect taken for cards found connected")
	}
}

// Shutting the source down before the final copy: counted as done by this
// program only when it was running. A source that was off already is not
// shut down, and so is not started again if the cutover does not happen.
func TestShutFirstLeavesASourceThatWasOff(t *testing.T) {
	lt := tl().With("j1", 3)
	shut := 0
	src := &passSource{shutdown: justShut(func() error { shut++; return nil }), isOff: func() (bool, error) { return true, nil }}
	if did, wasOff, _ := shutJob(lt, src, "j1"); did || !wasOff || shut != 0 {
		t.Fatalf("a source that was off: counted as shut down by this program, shutdown called %d time(s)", shut)
	}
	src.isOff = func() (bool, error) { return false, nil }
	if did, wasOff, _ := shutJob(lt, src, "j1"); !did || wasOff || shut != 1 {
		t.Fatalf("a running source: not shut down (calls: %d)", shut)
	}
	// The platform cannot say: as before, it is shut down and counted.
	src.isOff = func() (bool, error) { return false, errors.New("no answer") }
	if did, _, _ := shutJob(lt, src, "j1"); !did || shut != 2 {
		t.Fatalf("power state not known: calls %d", shut)
	}
	src.isOff = nil
	if did, _, _ := shutJob(lt, src, "j1"); !did || shut != 3 {
		t.Fatalf("a platform without the question: calls %d", shut)
	}
	src.shutdown = justShut(func() error { return errors.New("refused") })
	if did, wasOff, _ := shutJob(lt, src, "j1"); did || wasOff {
		t.Fatal("a shutdown that failed is counted as done")
	}
	// An order that ended with an error: what the VM does counts. When nobody
	// can say it, the copy does not begin.
	for _, c := range []struct {
		off       bool
		err       error
		did, ends bool
	}{
		{off: true, did: true},
		{off: false},
		{err: errors.New("no answer"), ends: true},
	} {
		asked := 0
		src.isOff = func() (bool, error) {
			if asked++; asked == 1 {
				return false, nil
			}
			return c.off, c.err
		}
		if did, wasOff, err := shutJob(lt, src, "j1"); did != c.did || wasOff || (err != nil) != c.ends {
			t.Errorf("%+v: shut down %v, off before %v, %v", c, did, wasOff, err)
		}
	}
}

// Taking the source off the network before the final copy: the cards the
// platform call changed go to the manager; a failure is not counted, and
// the copy goes on with the source as it is.
func TestDisconnectFirst(t *testing.T) {
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	lt := tl().With("j1", 3)
	src := &passSource{name: "vm", platform: "hyperv", disconnect: func() (string, []manager.NetCard, error) {
		return `disconnected: a was on virtual switch "s"`, []manager.NetCard{{ID: "nic-1", Name: "a", Net: "s"}}, nil
	}}
	cards, ok, _ := disconnectFirst(lt, src)
	if !ok || len(cards) != 1 || cards[0].Net != "s" {
		t.Fatalf("disconnected: ok %v, cards %+v", ok, cards)
	}
	src.disconnect = func() (string, []manager.NetCard, error) { return "", nil, errors.New("hyperv: access denied") }
	if cards, ok, err := disconnectFirst(lt, src); ok || cards != nil || err != nil {
		t.Fatalf("a failed disconnect is counted: ok %v, cards %+v", ok, cards)
	}
	// Cards that may be off when it failed: the manager hears of them, or nobody
	// connects them again, and the copy does not begin.
	src.disconnect = func() (string, []manager.NetCard, error) {
		return "", []manager.NetCard{{ID: "nic-1", Name: "a"}}, errors.New("no answer")
	}
	if cards, ok, err := disconnectFirst(lt, src); !ok || len(cards) != 1 || err == nil {
		t.Fatalf("ok %v, cards %+v, %v", ok, cards, err)
	}
}

// The way back: exactly the cards the manager names are connected again;
// never while a final copy that cannot be stopped any more runs here; a
// failure is said in capitals.
func TestReconnectSource(t *testing.T) {
	trace.SetDefault(trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}))
	old := abortGrace
	abortGrace = 200 * time.Millisecond
	defer func() { abortGrace = old }()
	cards := []manager.NetCard{{ID: "4000", Name: "Network adapter 1 (VM Network)", Was: "start=true conn=true"}}
	cmd := manager.Command{Cmd: "reconnect-source", Job: "j1", Pass: 3, Cards: cards}
	var got []manager.NetCard
	src := &passSource{name: "vm", platform: "vmware", reconnect: func(c []manager.NetCard) (string, error) {
		got = c
		return "connected again as before: Network adapter 1 (VM Network)", nil
	}}
	if err := reconnectSource(&agentBusy{}, src, cmd); err != nil || len(got) != 1 || got[0].ID != "4000" {
		t.Fatalf("idle: err %v, cards handed on %+v", err, got)
	}
	// Nothing was disconnected for the cutover: nothing is asked of the platform.
	got = nil
	if err := reconnectSource(&agentBusy{}, src, manager.Command{Cmd: "reconnect-source", Job: "j1", Pass: 3}); err != nil || got != nil {
		t.Fatalf("no card: err %v, asked %+v", err, got)
	}
	// At the guest adaptation: the cutover is happening, the cards stay off.
	st := &agentBusy{}
	fin := newPassCtl("j1", 3)
	fin.markFinalizing()
	st.running, st.ctl = true, fin
	if err := reconnectSource(st, src, cmd); err == nil || !strings.Contains(err.Error(), "are not connected again") || got != nil {
		t.Fatalf("at the adaptation: err %v, asked %+v", err, got)
	}
	// A copy the manager gave up still runs: ended first.
	st = &agentBusy{}
	ctl := newPassCtl("j1", 3)
	st.running, st.ctl = true, ctl
	go func() {
		for !ctl.stopped() {
			time.Sleep(5 * time.Millisecond)
		}
		close(ctl.done)
	}()
	if err := reconnectSource(st, src, cmd); err != nil || !ctl.stopped() || len(got) != 1 {
		t.Fatalf("with a running copy: err %v, copy stopped %v, asked %+v", err, ctl.stopped(), got)
	}
	// It fails, or the platform has no call.
	src.reconnect = func([]manager.NetCard) (string, error) { return "", errors.New("vmware: no permission") }
	if err := reconnectSource(&agentBusy{}, src, cmd); err == nil || !strings.Contains(err.Error(), "still off the network") {
		t.Fatalf("a failed reconnect: %v", err)
	}
	if err := reconnectSource(&agentBusy{}, &passSource{name: "vm", platform: "nutanix"}, cmd); err == nil || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("a platform without the call: %v", err)
	}
}

// Nobody heard what became of the order to shut the source down, the cutover is
// given up, and the guest is still at it: the source is not called running while
// it goes off. It is started when it is off.
func TestStartOfASourceThatIsStillGoingOff(t *testing.T) {
	was := goesOffLook
	goesOffLook = time.Millisecond
	defer func() { goesOffLook = was }()
	looks, started := 0, 0
	src := &passSource{name: "db1", platform: "scp", isOff: func() (bool, error) { looks++; return looks > 3, nil },
		start: func() error { started++; return nil }}
	src.off.done("j1", 3, "unknown", nil, nil)
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 3}); err != nil || started != 1 {
		t.Fatalf("started %d times after %d looks: %v", started, looks, err)
	}
	// One that runs without such an order is left alone at once.
	looks = 0
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 4}); err != nil || started != 1 || looks != 1 {
		t.Fatalf("started %d times after %d looks: %v", started, looks, err)
	}
	// The order came after the final copy, and failed.
	looks = 0
	src.shutdown = justShut(func() error { return errors.New("scp: the task failed") })
	if _, err := shutdownSource(src, manager.Command{Job: "j1", Pass: 5}); err == nil {
		t.Fatal("the failed shutdown is not said")
	}
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 5}); err != nil || started != 2 {
		t.Fatalf("after a shutdown that failed: started %d times after %d looks: %v", started, looks, err)
	}
	// It worked: a source that runs later was started by somebody.
	src.shutdown = justShut(func() error { return nil })
	shutdownSource(src, manager.Command{Job: "j1", Pass: 6})
	looks = 0
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 6}); err != nil || started != 2 || looks != 1 {
		t.Fatalf("after a shutdown that worked: started %d times after %d looks: %v", started, looks, err)
	}
}
