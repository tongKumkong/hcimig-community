package manager

import (
	"strings"
	"testing"
	"time"
)

// gateSetup: a deployed collector that is older than the manager, a source
// read through it and its job, copied once (synced).
func gateSetup(t *testing.T) (*esxFake, *Manager, *Node, *Job) {
	f := newESX(t)
	m, srv := collectorManager(t, t.TempDir())
	signIn(m, f)
	name, n := deployedCollector(t, m, srv, f, nil)
	src, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", Version: newBuild, Via: name, Machine: agentMachine("web01", "00:50:56:00:00:21")}, "192.0.2.21")
	if err != nil {
		t.Fatal(err)
	}
	j, _ := readyJob(t, m, src, &Job{Name: "web01"})
	m.mu.Lock()
	j.State, j.Passes = "synced", []Pass{{Start: time.Now().Add(-time.Minute), Seconds: 30, OK: true}}
	m.mu.Unlock()
	return f, m, n, j
}

// hold makes the next upload wait until release (or the end of the test).
func hold(t *testing.T, f *esxFake) {
	f.mu.Lock()
	f.putHold = make(chan struct{})
	f.mu.Unlock()
	t.Cleanup(func() { release(f) })
}

func release(f *esxFake) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.putHold != nil {
		close(f.putHold)
		f.putHold = nil
	}
}

func destroyed(f *esxFake) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Contains(strings.Join(f.calls, ","), "Destroy_Task")
}

// The update first: a copy waits for it, and after its time starts on the
// old collector; the update is then put off before it touches the VM.
func TestCollectorGateUpdateFirstCopyWaits(t *testing.T) {
	old := collectorWaitMax
	collectorWaitMax = 200 * time.Millisecond
	defer func() { collectorWaitMax = old }()
	f, m, n, j := gateSetup(t)
	hold(t, f)
	pollCmds(t, m, n, statusJSON()) // the automatic update starts
	waitUpdate(t, m, "upload")
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	st, det := j.State, j.Detail
	m.mu.Unlock()
	if st != "synced" || !strings.Contains(det, "is being updated") {
		t.Fatalf("the copy started during the update: %s %q", st, det)
	}
	time.Sleep(250 * time.Millisecond)
	m.mu.Lock()
	m.collectorWaitTick()
	st = j.State
	m.mu.Unlock()
	if st != "syncing" {
		for _, e := range m.tr.Recent(500) {
			t.Log(e.Step, e.Msg)
		}
		t.Fatalf("the copy did not start on the old collector after its time: %s %q", st, j.Detail)
	}
	release(f)
	waitUpdate(t, m, "")
	if destroyed(f) {
		t.Fatal("the collector VM was replaced under a running copy")
	}
	m.mu.Lock()
	after := m.Conns["esx"].Collector.updateAfter
	m.mu.Unlock()
	if !after.After(time.Now()) {
		t.Fatal("the update was not put off")
	}
}

// The update first, a cutover asked during the upload: the cutover goes
// at once and the update is put off.
func TestCollectorGateCutoverWinsBeforeTheVMIsTouched(t *testing.T) {
	f, m, n, j := gateSetup(t)
	hold(t, f)
	pollCmds(t, m, n, statusJSON())
	waitUpdate(t, m, "upload")
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	st := j.State
	m.mu.Unlock()
	if st != "cutover" && st != "syncing" {
		t.Fatalf("the cutover waited for the update: %s", st)
	}
	release(f)
	waitUpdate(t, m, "")
	if destroyed(f) {
		t.Fatal("the collector VM was replaced during a cutover")
	}
}

// The update past its point of no return: a cutover waits for the
// collector to be back and then starts by itself.
func TestCollectorGateCutoverWaitsForTheNewCollector(t *testing.T) {
	afterTheUpdate(t, "cutover", func(m *Manager, j *Job) {
		if j.State != "synced" || j.CutoverPlan == nil {
			t.Fatalf("cutover during the replacement: %s plan %v", j.State, j.CutoverPlan)
		}
	}, (*Manager).cutoverPlanTick)
}

// So does an ordinary copy that is asked for only then: until 2026-12-25 it was
// told so and forgotten, unless the machine had an interval.
func TestCollectorGateCopyWaitsForTheNewCollector(t *testing.T) {
	afterTheUpdate(t, "sync", func(m *Manager, j *Job) {
		if m.collectorWaitTick(); j.State != "synced" || !strings.Contains(j.Detail, "is being replaced by its update") {
			t.Fatalf("a copy during the replacement: %s %q", j.State, j.Detail)
		}
	}, (*Manager).collectorWaitTick)
}

// afterTheUpdate: what is asked for while the collector is replaced (meanwhile)
// is started by tick when it is back.
func afterTheUpdate(t *testing.T, action string, meanwhile func(*Manager, *Job), tick func(*Manager)) {
	t.Helper()
	_, m, n, j := gateSetup(t)
	pollCmds(t, m, n, statusJSON())
	waitUpdate(t, m, "enroll")
	if err := m.Action(j.ID, action, ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	meanwhile(m, j)
	m.mu.Unlock()
	m.mu.Lock()
	name := m.Conns["esx"].Collector.Name
	m.mu.Unlock()
	if _, err := m.register(&RegisterReq{Kind: "collector", Name: name, Version: newBuild}, "192.0.2.99"); err != nil {
		t.Fatal(err)
	}
	waitUpdate(t, m, "")
	m.mu.Lock()
	defer m.mu.Unlock()
	if tick(m); j.State != "cutover" && j.State != "syncing" {
		t.Fatalf("the %s did not follow the update: %s", action, j.State)
	}
}

// A copy or a near cutover first: the update does not begin.
func TestCollectorGateCopyFirst(t *testing.T) {
	_, m, n, j := gateSetup(t)
	soon := time.Now().Add(10 * time.Minute)
	m.mu.Lock()
	j.CutoverPlan = &soon
	m.mu.Unlock()
	pollCmds(t, m, n, statusJSON())
	time.Sleep(50 * time.Millisecond)
	if u := colUpdate(m); u != nil {
		t.Fatalf("updated with a cutover planned in 10 minutes: %+v", u)
	}
	m.mu.Lock()
	j.CutoverPlan = nil
	m.mu.Unlock()
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, n, statusJSON())
	time.Sleep(50 * time.Millisecond)
	if u := colUpdate(m); u != nil {
		t.Fatalf("updated during a copy: %+v", u)
	}
}
