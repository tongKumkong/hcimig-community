package manager

import (
	"errors"
	"strings"
	"testing"

	"hcimig/internal/scp/scptest"
)

// A cutover whose source was shut down before the final copy, and whose
// hand-over to SCP then fails: both machines are off. That is said (it read
// "nothing was done to the source"), the source is not forgotten, and giving
// the cutover up brings it back without starting the new VM.
func TestHandOverFailedWithTheSourceOff(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	// It works on, for hours perhaps: said before a person goes on from here.
	if !handOverOpen(j) || !strings.Contains(j.Detail, "nothing was done to the source") || !strings.Contains(j.Detail, "What the source writes after the final copy is not on the new VM") {
		t.Fatalf("a source that was left alone: %q", j.Detail)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.Nodes["s1"]
	src.Machine.Platform = "vmware"
	src.queue = nil
	j.SrcOffFirst = true // what the final copy of "Shut it down" leaves
	m.handOverFailed(j, errors.New("insufficient quota for CPU"))
	if strings.Contains(j.Detail, "nothing was done") || !strings.Contains(j.Detail, "the source is off") || !strings.Contains(j.Detail, "give this cutover up") {
		t.Fatalf("what is said: %q", j.Detail)
	}
	asked := func() (n int) {
		for _, c := range src.queue {
			if c.Cmd == "start-source" {
				n++
			}
		}
		return n
	}
	// While a person decides, nothing is started and nothing is forgotten.
	for i := 0; i < 3; i++ {
		m.srcBackOnTick()
	}
	if !j.SrcOffFirst || asked() != 0 {
		t.Fatalf("while it waits: off first %v, asked to start %d times", j.SrcOffFirst, asked())
	}
	m.mu.Unlock()
	err = m.Action(j.ID, "stop", "")
	m.mu.Lock()
	if err != nil {
		t.Fatalf("giving up: %v", err)
	}
	m.srcBackOnTick()
	m.srcBackOnTick()
	if j.State != "failed" || j.SCP.Pending || asked() != 1 || started("vm-"+j.ID) {
		t.Fatalf("given up: state %s pending %v, source asked to start %d times, new VM started %v\n%s", j.State, j.SCP.Pending, asked(), started("vm-"+j.ID), j.Detail)
	}
}

// The same in an application group: the member counts as failed (it was
// "done", so the group waited for nothing and then gave up around it), its
// own hand-over is not made out of the group's order, and a give-up brings
// its source back like the others'.
func TestGroupMemberWhoseHandOverFails(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "shutdown", "vmware", "esx-1")
	f.post("/api/app-groups/shop/cutover", "")
	// The one whose source is shut down for it is copied first.
	f.until("app's final copy", func(m *Manager) bool { return app.State == "cutover" })
	f.with(func(m *Manager) {
		app.Target = &Target{SCP: "scp", Pool: "p", Tenant: "t1", TenantName: "tenant-one"}
		app.State, app.SrcOffFirst = "done", true
		app.SCP = &Handover{State: "failed", Pending: true, Error: "quota"}
		app.Passes = append(app.Passes, Pass{OK: true, Final: true, Finalized: true})
		m.groupPoke(app)
	})
	f.until("held for it", func(m *Manager) bool {
		h := m.AppGroups["shop"].Cut.Hold
		return h != nil && h.Why == "member-failed" && h.Name == "app"
	})
	for _, a := range []string{"handover", "start-anyway", "stop"} {
		if err := f.m.Action("app", a, ""); err == nil || !strings.Contains(err.Error(), "this machine is part of it") {
			t.Fatalf("%s on the member alone, while its group cuts over: %v", a, err)
		}
	}
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("give up: %d %v", code, out["_raw"])
	}
	f.until("the source is asked to start", func(m *Manager) bool { m.srcBackOnTick(); return len(f.cmds("app", "start-source")) == 1 })
	f.with(func(m *Manager) {
		if app.State != "failed" || handOverOpen(app) {
			t.Fatalf("app: %s %q", app.State, app.Detail)
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started: %v", got)
	}
}

// The hand-over to SCP is tried again, and hcimig has lost the way to the
// destination meanwhile (its sign-in is asked for again after a restart). The
// new VM stays off by choice. The source is told nothing before the cutover can
// end, and the cutover goes on waiting.
func TestHandOverGoesOnWithItsDestinationOnly(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	f.FailAllocations(1, "Resource pool Pool-A: insufficient quota for CPU")
	cutOver(t, m, f, j, 0)
	m.mu.Lock()
	was := m.Dests[j.Destination]
	j.StartDest = false
	j.setAfter("shutdown")
	m.Nodes["s1"].queue = nil
	delete(m.Dests, j.Destination)
	m.mu.Unlock()
	again := func() (open bool, state, detail, told string, err error) {
		err = m.Action(j.ID, "handover", "")
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, c := range m.Nodes["s1"].queue {
			told += c.Cmd + " "
		}
		return handOverOpen(j), j.State, j.Detail, told, err
	}
	if open, st, d, told, err := again(); err == nil || !open || told != "" {
		t.Fatalf("without its destination: %v; %s %q, waits %v, the source is told %q", err, st, d, open, told)
	}
	m.mu.Lock()
	m.Dests[j.Destination] = was
	m.mu.Unlock()
	if open, st, d, told, err := again(); err != nil || open || st != "done" || told != "shutdown-source " {
		t.Fatalf("with it: %v; %s %q, waits %v, the source is told %q", err, st, d, open, told)
	}
}
