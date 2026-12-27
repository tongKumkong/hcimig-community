package manager

import (
	"errors"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// reimageDriver counts restarts from the current boot image.
type reimageDriver struct {
	autoDriver
	n   *int32
	err error
}

func (d reimageDriver) Reimage(*dest.VM) error {
	if d.err != nil {
		return d.err
	}
	atomic.AddInt32(d.n, 1)
	return nil
}

// A new VM that runs an older build than the manager can be restarted from
// the current boot image: when asked, in any state where no copy runs; by
// itself only while no copy was ever started, because then nothing is lost.
func TestNewVMOnAnOlderBuildIsRestartedFromTheCurrentImage(t *testing.T) {
	var n int32
	cnt := func() int32 { return atomic.LoadInt32(&n) }
	var drvMu sync.Mutex
	var drv reimageDriver
	dest.Register("reimage-test", func(map[string]string) (dest.Driver, error) {
		drvMu.Lock()
		defer drvMu.Unlock()
		return drv, nil
	})
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.cfg.Version = "2026.12.02.1338"
	m.Dests["d"] = &Destination{Name: "d", Driver: "reimage-test"}
	drvMu.Lock()
	drv = reimageDriver{n: &n}
	drvMu.Unlock()
	mk := func(id, state, rcvVersion string, okPass bool) (*Job, *Node) {
		rcv := &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, Version: rcvVersion, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
		m.Nodes[rcv.ID] = rcv
		j := &Job{ID: id, Name: id, Destination: "d", State: state, Receiver: rcv.ID, VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}}
		if okPass {
			j.Passes, j.PassNo = []Pass{{OK: true, Start: time.Now()}}, 1
		}
		rcv.JobID = id
		m.Jobs[id] = j
		return j, rcv
	}
	synced, rcv := mk("synced", "synced", "2026.12.02.1100", true)
	if m.receiverOlder(synced) != "2026.12.02.1100" {
		t.Fatal("the older build is not seen")
	}
	// With a copy (finished or cut short): not by itself (the next copy would compare everything).
	m.reimageTick()
	m.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if cnt() != 0 {
		t.Fatal("a VM with a finished copy was restarted without being asked")
	}
	// When asked: restarted, and what reported in until now is offline at once.
	if err := m.Action("synced", "reimage", ""); err != nil || cnt() != 1 {
		t.Fatalf("asked: %v n=%d", err, cnt())
	}
	m.mu.Lock()
	if rcv.online() || !strings.Contains(strings.Join(synced.Log, "\n"), "restarted from the current boot image") {
		t.Fatalf("after the restart: online=%v log=%v", rcv.online(), synced.Log)
	}
	// Not while a copy runs.
	busy, _ := mk("busy", "syncing", "2026.12.02.1100", true)
	m.mu.Unlock()
	if err := m.Action(busy.ID, "reimage", ""); err == nil || cnt() != 1 {
		t.Fatalf("a VM that copies was restarted: %v", err)
	}
	// A first copy that was cut short: not by itself either.
	m.mu.Lock()
	part, _ := mk("part", "ready", "2026.12.02.1100", false)
	part.Passes, part.PassNo = []Pass{{Start: time.Now(), Error: "stopped"}}, 1
	m.reimageTick()
	m.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if cnt() != 1 {
		t.Fatal("a VM with part of a first copy was restarted without being asked")
	}
	// No copy started yet: by itself, once.
	m.mu.Lock()
	delete(m.Jobs, part.ID)
	fresh, _ := mk("fresh", "ready", "2026.12.02.1100", false)
	same, _ := mk("same", "ready", "2026.12.02.1338", false)
	m.reimageTick()
	m.mu.Unlock()
	for i := 0; i < 200 && cnt() < 2; i++ {
		time.Sleep(5 * time.Millisecond)
	}
	m.mu.Lock()
	if cnt() != 2 || fresh.reimagedFor != m.cfg.Version || same.reimagedFor != "" {
		t.Fatalf("by itself: n=%d fresh=%q same=%q", cnt(), fresh.reimagedFor, same.reimagedFor)
	}
	m.Nodes[fresh.Receiver].LastSeen = time.Now().Add(time.Second) // it reports in again, still as the older build
	m.reimageTick()
	m.mu.Unlock()
	time.Sleep(30 * time.Millisecond)
	if cnt() != 2 {
		t.Fatal("restarted a second time by itself for the same build")
	}
	// A restart that fails says so and is not repeated by itself.
	m.mu.Lock()
	drvMu.Lock()
	drv = reimageDriver{n: &n, err: errors.New("HCI said no")}
	drvMu.Unlock()
	failing, _ := mk("failing", "ready", "2026.12.02.1100", false)
	m.mu.Unlock()
	if err := m.Action("failing", "reimage", ""); err == nil || !strings.Contains(err.Error(), "HCI said no") {
		t.Fatalf("a failed restart: %v", err)
	}
	m.mu.Lock()
	if !strings.Contains(strings.Join(failing.Log, "\n"), "could not be restarted") || failing.State != "ready" {
		t.Fatalf("failed restart: %q %v", failing.State, failing.Log)
	}
	m.mu.Unlock()
}

// A new VM that was made and never reported in (it could not be started
// from the image, or stayed silent): asked for, hcimig starts it from the
// boot image again, and the machine is waited for again, not left failed.
func TestNewVMThatNeverReportedInIsStartedAgain(t *testing.T) {
	var n int32
	dest.Register("reimage-test-2", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &n}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "reimage-test-2"}
	old := time.Now().Add(-3 * time.Hour)
	j := &Job{ID: "a", Name: "a", Destination: "d", State: "failed", FailedStep: "provision.power-on", Detail: "VM created but could not be booted from the hcimig ISO: HCI said no",
		VM: &dest.VM{ID: "1", Name: "a"}, Spec: &dest.VMSpec{Name: "a"}, ProvisionedAt: &old}
	m.Jobs["a"] = j
	m.mu.Unlock()
	if err := m.Action("a", "reimage", ""); err != nil || atomic.LoadInt32(&n) != 1 {
		t.Fatalf("asked: %v n=%d", err, n)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.State != "provisioned" || j.FailedStep != "" || !strings.Contains(j.Detail, "waiting for the new VM") || j.ProvisionedAt == nil || time.Since(*j.ProvisionedAt) > time.Minute {
		t.Fatalf("not waited for again: state %s step %q detail %q at %v", j.State, j.FailedStep, j.Detail, j.ProvisionedAt)
	}
}

// A cutover on a new VM that runs an older build than the manager: that build
// adapts the copied system. The page said so before the cutover; the record and
// the answer the command line asks for did not (the lab, 2026-12-25).
func TestACutoverSaysThatTheNewVMRunsAnOlderBuild(t *testing.T) {
	if s := vmOlderText(&Job{Name: "db"}, "1", "2", true); strings.Contains(s, "reimage") || !strings.Contains(s, "To use the current one, start the VM from a new download of its boot image before a cutover") {
		t.Errorf("hcimig cannot restart a VM that a person starts: %s", s)
	}
	for _, v := range []string{"2026.12.22.0633", "2026.12.24.1953"} {
		a := newAgain(t, "vmware")
		a.with(func(m *Manager) { m.cfg.Version, a.rcv.Version = "2026.12.24.1953", v })
		older := v != "2026.12.24.1953"
		w := httptest.NewRecorder()
		a.m.hJobAction(w, httptest.NewRequest("GET", "/api/jobs/db", nil))
		if strings.Contains(w.Body.String(), `"vm_older":"2026.12.22.0633"`) != older {
			t.Errorf("%s: the machine's answer: %.300s", v, w.Body.String())
		}
		a.with(func(m *Manager) {
			a.src.Version = v // the program that reads the source: named as well
			want := map[bool]string{true: v}[older]
			if c := m.cutoverCheckOf(a.j); c.VMOlder != want || c.AgentOlder != want || !c.Can {
				t.Errorf("%s: the check names the new VM's build %q and the reader's %q; it can start: %v %s", v, c.VMOlder, c.AgentOlder, c.Can, c.NotNow)
			}
		})
		a.do("cutover", "")
		a.with(func(*Manager) {
			if loggedIn(a.j, "still runs the boot image of build 2026.12.22.0633, this manager is build 2026.12.24.1953") != older {
				t.Errorf("%s: %s", v, strings.Join(a.j.Log, "\n"))
			}
		})
	}
}
