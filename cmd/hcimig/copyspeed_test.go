package main

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// A copy goes the way that it was told last, with what the clock changes later, and says in each
// report what it keeps to. An answer that a later one has overtaken changes nothing.
func TestACopyGoesTheWayItWasToldLast(t *testing.T) {
	const kbps = 1000 * 95 / 8 // bytes a second for each Mbit/s on the wire
	give := func(mbps int64, reads bool) transfer.Speed {
		return transfer.Speed{Yield: true, Line: proto.GiveWay, BytesPerSec: mbps * kbps * 10, Reads: reads}
	}
	full := transfer.Speed{Line: proto.TakeAll}
	s := newCopySpeed(&manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 40000}, Next: []manager.SpeedStep{
		{InS: 60, SpeedWay: manager.SpeedWay{Full: true}},
		{InS: 120, SpeedWay: manager.SpeedWay{Kbps: 256, Reads: true, Stands: true}},
		{InS: 180},
	}}, true)
	defer s.end()
	is := func(step string, want transfer.Speed) {
		t.Helper()
		if got := s.now(); got != want {
			t.Errorf("%s: %+v, want %+v", step, got, want)
		}
	}
	later := func(d time.Duration) { s.at = s.at.Add(-d) }
	is("as ordered", give(40, false))
	later(59 * time.Second)
	is("a second before", give(40, false))
	later(time.Second)
	is("nobody comes first for a while", full)
	later(time.Minute)
	stands := give(0, true)
	stands.BytesPerSec = manager.WireRate(256)
	is("it stands", stands)
	later(24 * time.Hour)
	is("as ever, however long it is that the manager was not reached", give(0, false))

	var rep manager.Report
	first := s.says(&rep)
	second := s.says(&manager.Report{})
	if rep.Speed == nil || *rep.Speed != (manager.SpeedWay{}) {
		t.Errorf("it says %+v", rep.Speed)
	}
	s.hears(second, &manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 20000, Reads: true}})
	s.hears(first, &manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 90000}})
	is("the later answer holds", give(20, true))
	s.hears(s.says(&rep), nil)
	is("nothing new", give(20, true))
	if *rep.Speed != (manager.SpeedWay{Kbps: 20000, Reads: true}) {
		t.Errorf("it says %+v", rep.Speed)
	}
	s.hears(s.says(&rep), &manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 30000}, Next: []manager.SpeedStep{{InS: 60, SpeedWay: manager.SpeedWay{Full: true}}}})
	is("its minute begins when it is told", give(30, false))
	later(time.Minute)
	is("a minute after that", full)

	// Not a machine with programs of its own: a reader beside its platform.
	if got := newCopySpeed(&manager.CopySpeed{}, false).now(); got != (transfer.Speed{Line: proto.GiveWay}) {
		t.Errorf("a reader: %+v", got)
	}
	var none *copySpeed // a final copy
	none.hears(none.says(&rep), &manager.CopySpeed{})
	// It keeps to what its order says, and that counts what goes over the wire too.
	a := agentFlags{limitMbps: 20, final: true}
	if o := a.sendOptions(nil); o.Speed != nil || o.LimitBytesPerSec != manager.WireRate(20000) || o.LimitBytesPerSec >= 20e6/8 {
		t.Errorf("a final copy with a limit of 20 Mbit/s: %d bytes a second", o.LimitBytesPerSec)
	}
}

// This program runs at normal priority for as long as its copy gives way to nobody, and not a
// moment longer.
func TestThePriorityFollowsTheSpeedOfTheCopy(t *testing.T) {
	prioMu.Lock()
	on, low, raised, ask := prioOn, prioLow, prioRaised, lowPriority
	runsLow, asked := true, 0
	prioOn, prioLow, prioRaised = true, true, 0
	lowPriority = func(low bool) error { runsLow, asked = low, asked+1; return nil }
	prioMu.Unlock()
	defer func() {
		prioMu.Lock()
		prioOn, prioLow, prioRaised, lowPriority = on, low, raised, ask
		prioMu.Unlock()
	}()
	is := func(step string, low bool, times int) {
		t.Helper()
		if runsLow != low || asked != times {
			t.Errorf("%s: low %v, asked of the system %d times; want %v, %d", step, runsLow, asked, low, times)
		}
	}
	full := &manager.CopySpeed{SpeedWay: manager.SpeedWay{Full: true}}
	s := newCopySpeed(full, true)
	is("ordered at full speed", false, 1)
	s.now()
	is("asked again", false, 1)
	s.hears(s.says(&manager.Report{}), &manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 1000}})
	s.now()
	is("a limit", true, 2)
	s.hears(s.says(&manager.Report{}), full)
	s.now()
	is("full speed again", false, 3)
	s.end()
	is("it is over", true, 4)
	s.now() // the copy's last look can come after that
	is("still over", true, 4)
}

// The order says how a copy begins, and an answer to one of its reports changes it: this one
// would take a quarter of an hour as it was ordered. What reads its source hears it too (a VMware
// VM's reader gives way to the VM). Its final copy hears nothing of it.
func TestAnAnswerOfTheManagerSetsACopyFree(t *testing.T) {
	dir := t.TempDir()
	img := randImage(t, dir, 4<<20)
	const tok = "tok-speed-0123456789"
	addr := e2eReceiver(t, filepath.Join(dir, "out.img"), 4<<20, "job1", tok)
	fm, c := newFakeMgr(t)
	fm.answer = `{"ok":true,"speed":{"full":true}}`
	a := &agentFlags{blockKB: 256, workers: 1}
	cmd := manager.Command{Job: "job1", Pass: 1, Token: tok, Targets: []string{addr}, Options: map[string]string{}, LimitMbps: 1,
		Speed: &manager.CopySpeed{SpeedWay: manager.SpeedWay{Kbps: 40}}}
	type end struct {
		res *transfer.SendResult
		err error
	}
	done := make(chan end, 1)
	src := (&fakeSource{img: img}).pass()
	go func() {
		res, err := managedPass(c, a, src, cmd, newPassCtl("job1", 1))
		done <- end{res, err}
	}()
	select {
	case e := <-done:
		if e.err != nil || e.res == nil {
			t.Fatal(e.err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the answer did not reach the copy")
	}
	if src.full == nil || !src.full() {
		t.Error("its source does not hear that the copy gives way to nobody")
	}
	first := fm.wait(t, func(r manager.Report) bool { return r.Speed != nil })
	if b, _ := json.Marshal(first.Speed); string(b) != `{"kbps":40}` {
		t.Errorf("its first report says %s", b)
	}
}
