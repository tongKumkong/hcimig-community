package main

import (
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A backup is at work on the VM when a cutover's final copy is ordered: until
// 2026-12-24 the source was shut down first, and only then the copy was
// refused. Now it is asked before anything is done to the source.
func TestTheSourceIsLeftAloneForAFinalCopyThatCannotBegin(t *testing.T) {
	vm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	var why error
	var asked []bool
	var q finalAsk
	on, connected, opened := true, true, 0
	src := &passSource{name: "db1", platform: "vmware",
		refuses:  func(a finalAsk) error { q = a; asked = append(asked, a.off); return why },
		shutdown: justShut(func() error { on = false; return nil }), isOff: func() (bool, error) { return !on, nil },
		disconnect: func() (string, []manager.NetCard, error) { connected = false; return "card 1", nil, nil },
		open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			opened++
			return nil, nil, nil, errors.New("opened")
		}}
	run := func(cmd manager.Command) error {
		cmd.Job, cmd.Pass, cmd.Token, cmd.Targets, cmd.Options = "j1", 3, "t", []string{vm.Addr().String()}, map[string]string{}
		_, err := managedPass(c, &agentFlags{}, src, cmd, newPassCtl("j1", 3))
		return err
	}
	why = errors.New("vmware: " + transfer.HeldText + ": a backup's snapshot")
	for _, cmd := range []manager.Command{{Final: true, ShutdownFirst: true}, {Final: true, DisconnectFirst: true}} {
		if err := run(cmd); err == nil || !transfer.IsHeld(err.Error()) || !on || !connected || opened != 0 {
			t.Fatalf("%+v: %v, on %v, connected %v, opened %d times", cmd, err, on, connected, opened)
		}
	}
	if len(asked) != 2 || !asked[0] || asked[1] {
		t.Fatalf("asked for a source that goes off, then for one that stays on: %v", asked)
	}
	// Services chosen to be stopped for the final copy: another program's
	// shadow copy is waited for while they run (until 2026-12-24 they were
	// stopped first, and the wait cost an outage).
	asked = nil
	if err := run(manager.Command{Final: true, StopServices: []string{"MSSQLSERVER"}, NeedShadow: []string{"C:", "D:"}}); err == nil || !transfer.IsHeld(err.Error()) || len(asked) != 1 || asked[0] || opened != 0 {
		t.Fatalf("%v, asked %v, opened %d times", err, asked, opened)
	}
	if strings.Join(q.need, " ") != "C: D:" || q.most != 0 {
		t.Fatalf("the question before the services are stopped: %+v", q)
	}
	// Nothing in the way: the source goes off, then its disks are opened.
	why = nil
	if err := run(manager.Command{Final: true, ShutdownFirst: true}); err == nil || err.Error() != "opened" || on || opened != 1 {
		t.Fatalf("%v, on %v, opened %d times", err, on, opened)
	}
	// A copy that does nothing to the source does not ask first: opening
	// the source says it.
	asked, why = nil, errors.New("not asked")
	for _, cmd := range []manager.Command{{}, {Final: true}} {
		if err := run(cmd); err == nil || err.Error() != "opened" || len(asked) != 0 {
			t.Fatalf("%+v: %v, asked %v", cmd, err, asked)
		}
	}
}

// An agent in the machine itself has no platform to ask, but it says whether
// a final copy could begin: its application group waits for that before the
// first source goes off.
func TestAnAgentSaysWhetherAFinalCopyCouldBegin(t *testing.T) {
	var got manager.Report
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = manager.Report{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Write([]byte("{}"))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	why := errors.New(transfer.HeldText + ": it is making its shadow copy")
	var q finalAsk
	src := &passSource{name: "db1", refuses: func(a finalAsk) error { q = a; return why }}
	ask := func(o map[string]string) *manager.SourceLook {
		o["id"] = "q1"
		c.sourceLook(src, manager.Command{Job: "j1", Pass: 3, Options: o, NeedShadow: []string{"D:"}})
		if got.SourceLook == nil || got.SourceLook.ID != "q1" {
			t.Fatalf("no answer: %+v", got)
		}
		return got.SourceLook
	}
	if l := ask(map[string]string{"final": "1"}); l.Refuses != why.Error() || l.Err != "" || !l.On {
		t.Fatalf("another program is at it: %+v", l)
	}
	// The volumes come with the question: the last pass was an ordinary copy
	// and was told of none. And the group switches its first source off when
	// it has no answer after 20 s.
	if strings.Join(q.need, " ") != "D:" || q.most <= 0 || q.most > 15*time.Second {
		t.Fatalf("the question: %+v", q)
	}
	why = nil
	if l := ask(map[string]string{"final": "1"}); l.Refuses != "" || l.Err != "" || !l.On {
		t.Fatalf("nothing in its way: %+v", l)
	}
	if l := ask(map[string]string{}); l.Err == "" {
		t.Fatalf("it has no platform to ask: %+v", l)
	}
}

// Opening a Windows source can wait for minutes (another program's shadow
// copy): the source is told what the copy before had, and hears of a stop.
func TestOpeningHearsWhatTheManagerNeedsAndAStop(t *testing.T) {
	ctl := newPassCtl("j1", 3)
	src := &passSource{name: "db1"}
	src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		if len(src.needShadow) != 1 || src.needShadow[0] != "D:" || src.stopped == nil || src.stopped() {
			t.Errorf("need %v", src.needShadow)
		}
		if !src.liveRounds || strings.Join(src.needMoment, ",") != "F:" {
			t.Errorf("one moment: %v, needed for %v", src.liveRounds, src.needMoment)
		}
		ctl.mu.Lock()
		ctl.aborted = true
		ctl.mu.Unlock()
		if !src.stopped() {
			t.Error("the stop is not heard")
		}
		return nil, nil, nil, errors.New("the wait ended")
	}
	vm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	_, err = managedPass(&mgrClient{clock: newNodeClock(false)}, &agentFlags{}, src,
		manager.Command{Job: "j1", Pass: 3, Token: "t", Final: true, Targets: []string{vm.Addr().String()}, Options: map[string]string{}, NeedShadow: []string{"D:"}, LiveRounds: true, NeedMoment: []string{"F:"}}, ctl)
	if !errors.Is(err, errStopped) {
		t.Fatalf("%v", err)
	}
}

// The manager orders an ordinary copy of a Windows to be read while it runs. A
// final copy never is, whatever the order says.
func TestTheFinalCopyIsNotReadWhileWindowsRuns(t *testing.T) {
	vm, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer vm.Close()
	for _, c := range []struct{ order, final, want bool }{{true, false, true}, {true, true, false}, {false, false, false}} {
		src, opened := &passSource{name: "fs1", readLive: !c.want}, false
		src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			opened = true
			if src.readLive != c.want {
				t.Errorf("%+v: %v", c, src.readLive)
			}
			return nil, nil, nil, errors.New("seen")
		}
		managedPass(&mgrClient{clock: newNodeClock(false)}, &agentFlags{}, src,
			manager.Command{Job: "j1", Pass: 3, Token: "t", Final: c.final, ReadLive: c.order, Targets: []string{vm.Addr().String()}, Options: map[string]string{}}, newPassCtl("j1", 3))
		if !opened {
			t.Errorf("%+v: not opened", c)
		}
	}
}
