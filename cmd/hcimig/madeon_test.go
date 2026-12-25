package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
)

const (
	uuidA = "4c4c4544-0051-4810-8052-b4c04f4a3131"
	uuidB = "9a1f0c52-7d3e-4a51-8c0e-2f6b1d9c0a77"
)

// onMachine makes this test's machine the one of that UUID and those cards.
func onMachine(t *testing.T, uuid string, macs ...string) {
	t.Helper()
	was := machineHere
	machineHere = func() *madeOn { return &madeOn{uuid, macs} }
	t.Cleanup(func() { machineHere = was })
}

func TestWhichMachineSomethingWasMadeOn(t *testing.T) {
	here := machineHere()
	if here.elsewhere() || strings.Contains(here.UUID, "=") || strings.ToLower(strings.Join(here.MACs, " ")) != strings.Join(here.MACs, " ") {
		t.Errorf("this machine: %+v", here)
	}
	const a, b, c = "00:50:56:01:02:03", "00:50:56:01:02:04", "fe:fc:fe:0a:0b:0c"
	for _, x := range []struct {
		what  string
		m     *madeOn
		uuid  string
		macs  []string
		other bool
	}{
		{"this very machine", &madeOn{uuidA, []string{a, b}}, uuidA, []string{a, b}, false},
		{"the new VM", &madeOn{uuidA, []string{a, b}}, uuidB, []string{c}, true},
		{"the new VM, with the source's network addresses", &madeOn{uuidA, []string{a}}, uuidB, []string{a}, false},
		{"a new mainboard, one card stayed", &madeOn{uuidA, []string{a, b}}, uuidB, []string{strings.ToUpper(b), c}, false},
		{"all cards replaced", &madeOn{uuidA, []string{a, b}}, uuidA, []string{c}, false},
		{"no UUID on either", &madeOn{"", []string{a}}, "", []string{c}, true},
		{"no UUID on either, the same card", &madeOn{"", []string{a}}, "", []string{a}, false},
		{"a UUID only on the new VM", &madeOn{"", []string{a}}, uuidB, []string{c}, true},
		{"no card is seen yet", &madeOn{uuidA, []string{a}}, uuidB, nil, false},
		{"no card was seen then", &madeOn{uuidA, nil}, uuidB, []string{c}, false},
		{"by an older version", nil, uuidB, []string{c}, false},
	} {
		onMachine(t, x.uuid, x.macs...)
		if got := x.m.elsewhere(); got != x.other {
			t.Errorf("%s: another machine %v, want %v", x.what, got, x.other)
		}
	}
}

// The new VM starts with the source's record of stopped services: the final
// copy that they were stopped for reads it before it ends. Its agent takes the
// record away, starts nothing for it and has nothing to say.
func TestTheSourcesStoppedServicesAreNotTheNewVMs(t *testing.T) {
	for _, stage := range []string{svcInFinal, svcCopied, svcKept, ""} {
		f := newFakeSvc()
		f.running["db"] = false
		said := servicesOf(t, f)
		fm, c := newFakeMgr(t)
		onMachine(t, uuidA, "00:50:56:01:02:03")
		at := time.Now()
		if err := svcStoreHere().save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: stage, Copied: &at, AloneS: 900}); err != nil {
			t.Fatal(err)
		}
		svcNow.Store(nil) // another process
		onMachine(t, uuidB, "fe:fc:fe:0a:0b:0c")
		servicesLeft(c)
		if f.running["db"] || len(f.calls) != 0 || servicesHeld() != nil || fileExists(svcRecordFile()) {
			t.Errorf("stage %q: calls %v, a poll says %+v, the record is there: %v", stage, f.calls, servicesHeld(), fileExists(svcRecordFile()))
		}
		if n := strings.Count(said.String(), "was made on another machine"); n != 1 || !strings.Contains(said.String(), "start them by hand: ") {
			t.Errorf("stage %q: %d line(s) say it:\n%s", stage, n, said.String())
		}
		if strings.Contains(said.String(), "job1") {
			t.Errorf("stage %q: said in the name of the source's job:\n%s", stage, said.String())
		}
		servicesBeforeRemoval(tl(), false)
		time.Sleep(50 * time.Millisecond)
		fm.mu.Lock()
		if len(fm.reports) != 0 || len(f.calls) != 0 {
			t.Errorf("stage %q: the manager hears %+v; calls %v", stage, fm.reports, f.calls)
		}
		fm.mu.Unlock()
	}
}

// The timer's command finds the record of another machine too, and has nothing
// to do.
func TestTheTimerLeavesAnotherMachinesServices(t *testing.T) {
	f := newFakeSvc()
	f.running["db"] = false
	servicesOf(t, f)
	onMachine(t, uuidA, "00:50:56:01:02:03")
	if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcInFinal, On: machineHere()}); err != nil {
		t.Fatal(err)
	}
	onMachine(t, uuidB, "fe:fc:fe:0a:0b:0c")
	over := make(chan struct{})
	go func() { servicesBackMain(); close(over) }()
	select {
	case <-over:
	case <-time.After(2 * time.Second):
		t.Fatal("it waits to start the services of another machine")
	}
	if f.running["db"] || fileExists(svcRecordFile()) {
		t.Fatalf("running %v, the record is there: %v", f.running["db"], fileExists(svcRecordFile()))
	}
}

// heardMgr is a manager that accepts everything and notes what it hears, in
// order.
type heardMgr struct {
	mu    sync.Mutex
	heard []string
}

func newHeardMgr(t *testing.T) (*heardMgr, string) {
	h := &heardMgr{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.heard = append(h.heard, strings.TrimPrefix(r.URL.Path, "/api/node/"))
		h.mu.Unlock()
		if r.URL.Path == "/api/node/register" {
			io.WriteString(w, `{"ID":"n1","Secret":"s1"}`)
			return
		}
		io.WriteString(w, `{"acked":1000000}`)
	}))
	t.Cleanup(srv.Close)
	return h, srv.URL
}

func (h *heardMgr) all() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.heard...)
}

// An agent that was stopped during a final copy starts the services again at
// once, with or without a manager. Its word on them, and its log, go out after
// the manager has accepted its registration: this may be the new VM with the
// source's network addresses, and the file that proves the source is on its disks.
func TestTheWordOnServicesWaitsForTheRegistration(t *testing.T) {
	for i, x := range []struct {
		what string
		on   *madeOn
	}{
		{"the machine was started again", &madeOn{uuidA, []string{"00:50:56:01:02:03"}}},
		{"another mainboard, the same card", &madeOn{uuidB, []string{"00:50:56:01:02:03"}}},
		{"the record of an older version", nil},
	} {
		f := newFakeSvc()
		f.running["db"] = false
		servicesOf(t, f)
		onMachine(t, uuidA, "00:50:56:01:02:03")
		h, url := newHeardMgr(t)
		c := newMgrClient(url, nodeFileEnroll)
		c.id, c.secret = "n1", "s1" // the node file's
		if err := (svcFile{svcRecordFile()}).save(&svcRecord{Job: "job1", Stopped: []string{"db"}, Stage: svcInFinal, On: x.on}); err != nil {
			t.Fatal(err)
		}
		servicesLeft(c)
		if !f.running["db"] {
			t.Errorf("%s: the services wait for the manager", x.what)
		}
		c.flushLogs(100 * time.Millisecond) // told to end now: what it still has is not sent either
		time.Sleep(100 * time.Millisecond)
		if got := h.all(); len(got) != 0 {
			t.Errorf("%s: before its registration the manager hears %v", x.what, got)
		}
		if i > 0 {
			continue // the rest is the same for all three
		}
		c.register(&manager.RegisterReq{Kind: "agent", Name: "db01"})
		for end := time.Now().Add(5 * time.Second); !hasName(h.all(), "report") && time.Now().Before(end); {
			time.Sleep(10 * time.Millisecond)
		}
		if got := h.all(); len(got) < 3 || got[0] != "register" || !hasName(got, "report") || !hasName(got, "logs") {
			t.Errorf("%s: the manager hears %v", x.what, got)
		}
	}
}

// The node file came over with the disks too. A removal by hand on the new VM
// is not the source's, and an install there does not begin as the source: the
// manager would refuse it although its command is a new one.
func TestTheSourcesNodeFileOnTheNewVM(t *testing.T) {
	servicesOf(t, newFakeSvc())
	onMachine(t, uuidA, "00:50:56:01:02:03")
	h, url := newHeardMgr(t)
	c := newMgrClient(url, "enroll-secret-for-test")
	c.nodeFile = filepath.Join(t.TempDir(), "node.json")
	c.register(&manager.RegisterReq{Kind: "agent", Name: "db01"})
	c.rekey("s2")
	ns, err := readNodeState(c.nodeFile)
	if err != nil || ns.Secret != "s2" || !reflect.DeepEqual(ns.On, &madeOn{uuidA, []string{"00:50:56:01:02:03"}}) {
		t.Fatalf("the node file: %+v, %v", ns, err)
	}
	ns.Manager = url // no fingerprint here

	// removed: how often the manager heard of a removal.
	removed := func() int {
		reportUninstall(ns, &manager.UninstallResult{State: "removed"})
		return strings.Count(strings.Join(h.all(), " "), "install")
	}
	n := removed()
	if id, _ := keptIdentity(c.nodeFile, url, "db01"); id != "n1" || n == 0 {
		t.Fatalf("on the source: id %q, the manager hears %v", id, h.all())
	}

	onMachine(t, uuidB, "fe:fc:fe:0a:0b:0c")
	if id, _ := keptIdentity(c.nodeFile, url, "db01"); id != "" || removed() != n {
		t.Fatalf("on the new VM: id %q, the manager hears %v", id, h.all())
	}
}
