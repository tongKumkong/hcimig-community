package manager

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/inventory"
	"hcimig/internal/nutanix"
)

// keptRig: a manager that no longer reads VM u-1 of the Nutanix connection pe,
// a clock, and what the cluster answers to a try (say; each try is in tries).
func keptRig(t *testing.T) (m *Manager, url string, clk *fakeClock, say *error, tries chan string) {
	m, srv := testManager(t)
	clk = &fakeClock{t: time.Now()}
	m.Tune(Tuning{Now: clk.now})
	say, tries = new(error), make(chan string, 20)
	was := nutanixGiveBack
	nutanixGiveBack = func(_ context.Context, m *Manager, c *Connection, ref string) error {
		m.mu.Lock()
		defer m.mu.Unlock()
		tries <- c.Name + "/" + ref + "/" + c.password
		return *say
	}
	t.Cleanup(func() { nutanixGiveBack = was })
	m.ntf.mu.Lock()
	m.ntf.running = true
	m.ntf.mu.Unlock()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Conns["pe"] = &Connection{Name: "pe", Kind: "nutanix", URL: "https://192.0.2.5:9440", password: "pw-1",
		Check: &compat.Report{Kind: "nutanix", Checks: []compat.Check{{ID: "list-vms", Status: compat.OK}}}}
	m.Nodes["r1"] = &Node{ID: "r1", Name: "web01", Kind: "agent", Conn: "pe", VMRef: "u-1", Machine: &inventory.Machine{Platform: "nutanix"}}
	m.nutanixRelease(m.Conns["pe"], "u-1")
	return m, srv.URL, clk, say, tries
}

// round lets d pass; it returns the tries that came (at most one is due).
func keptRound(t *testing.T, m *Manager, clk *fakeClock, tries chan string, d time.Duration) (n int) {
	t.Helper()
	clk.add(d)
	m.mu.Lock()
	m.keptTick()
	m.keptTick() // one at a time
	started := 0
	for _, k := range m.Conns["pe"].Kept {
		if k.busy {
			started++
		}
	}
	m.mu.Unlock()
	for i := 0; i < started; i++ {
		if got := <-tries; got != "pe/u-1/pw-1" {
			t.Errorf("tried %s", got)
		}
	}
	waitFor(t, "the end of the try", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, k := range m.Conns["pe"].Kept {
			if k.busy {
				return false
			}
		}
		return true
	})
	return started
}

func keptState(m *Manager) (left int, line *compat.Check, told int) {
	m.mu.Lock()
	c := m.Conns["pe"]
	left, line = len(c.Kept), c.Check.Get(keptCheckID)
	m.mu.Unlock()
	m.ntf.mu.Lock()
	defer m.ntf.mu.Unlock()
	for _, ev := range m.ntf.queue {
		if ev.Kind == "source.left" {
			told++
		}
	}
	return
}

// The manager is started again within the two minutes: what is to be taken away
// is still known, and is taken away.
func TestKeptOnTheClusterOutlivesTheManager(t *testing.T) {
	m, _, clk, _, tries := keptRig(t)
	if n := keptRound(t, m, clk, tries, time.Minute); n != 0 {
		t.Fatalf("%d tries while the reader still closes its copy", n)
	}
	m.Close()
	m2, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	m2.Tune(Tuning{Now: clk.now})
	m2.mu.Lock()
	m2.Conns["pe"].password = "pw-1"
	m2.mu.Unlock()
	if n := keptRound(t, m2, clk, tries, time.Minute); n != 1 {
		t.Fatalf("%d tries", n)
	}
	if left, line, _ := keptState(m2); left != 0 || line != nil {
		t.Fatalf("%d tasks left, line %+v", left, line)
	}
}

// Somebody else's snapshot holds the domain: tried again, in the end once a day,
// a quiet line in the platform check, nobody is told. A cluster that refuses is
// a warning there, and a person is told once.
func TestKeptOnTheClusterIsTriedUntilItIsGone(t *testing.T) {
	m, _, clk, say, tries := keptRig(t)
	*say = errors.New("nutanix: protection domain \"hcimig-x-pd\" " + nutanix.HeldText + " (1, the last one until 2027-01-23 22:00)")
	waits := append(append([]time.Duration{}, keptWaits...), keptWaits[len(keptWaits)-1])
	for i, w := range waits {
		if n := keptRound(t, m, clk, tries, w); n != 1 {
			t.Fatalf("try %d: %d tries after %s", i+1, n, w)
		}
	}
	left, line, told := keptState(m)
	if left != 1 || line == nil || line.Status != compat.OK || !strings.HasPrefix(line.Detail, "web01: protection domain \"hcimig-x-pd\" holds") || told != 0 {
		t.Fatalf("%d tasks, told %d, line %+v", left, told, line)
	}
	m.mu.Lock()
	*say = errors.New("nutanix: HTTP 403: not allowed")
	m.mu.Unlock()
	for i := 0; i < keptTold+1; i++ {
		if _, line, told = keptState(m); line.Status != compat.OK && i < keptTold || told != 0 && i < keptTold {
			t.Fatalf("refused %d times: told %d, line %+v", i, told, line)
		}
		if n := keptRound(t, m, clk, tries, keptWaits[len(keptWaits)-1]); n != 1 {
			t.Fatalf("%d tries a day later", n)
		}
	}
	if _, line, told = keptState(m); line == nil || line.Status != compat.Warn || !strings.Contains(line.Fix, "Prism") || told != 1 {
		t.Fatalf("refused: told %d, line %+v", told, line)
	}
	m.mu.Lock()
	*say = nil
	m.mu.Unlock()
	keptRound(t, m, clk, tries, keptWaits[len(keptWaits)-1])
	if left, line, _ = keptState(m); left != 0 || line != nil {
		t.Fatalf("gone, and still %d tasks, line %+v", left, line)
	}
}

// The VM is migrated again before the next try: its copies need what is kept.
func TestKeptOnTheClusterIsLeftToANewMigration(t *testing.T) {
	m, _, clk, _, tries := keptRig(t)
	m.mu.Lock()
	m.Jobs["j1"] = &Job{ID: "j1", SourceNode: "r1", State: "ready"}
	m.mu.Unlock()
	if n := keptRound(t, m, clk, tries, time.Hour); n != 0 {
		t.Fatal("taken away under a migration that reads the VM")
	}
	if left, _, _ := keptState(m); left != 0 {
		t.Fatal("the task stays")
	}
}

// The connection is removed, and its sign-in with it: what is due is still
// done; a person is told when it cannot be.
func TestKeptOnTheClusterWhenTheConnectionGoes(t *testing.T) {
	was := keptWaits
	keptWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { keptWaits = was })
	m, url, _, say, tries := keptRig(t)
	*say = errors.New("nutanix: HTTP 500")
	if code, body := callAs(t, url+"/api/connections/pe", "DELETE", m.Admin, ""); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	for i := 0; i < 3; i++ {
		if got := <-tries; got != "pe/u-1/pw-1" {
			t.Errorf("tried %s", got)
		}
	}
	waitFor(t, "a word to a person", func() bool {
		m.ntf.mu.Lock()
		defer m.ntf.mu.Unlock()
		return len(m.ntf.queue) == 1 && strings.Contains(m.ntf.queue[0].Text, "for VM web01 is not all removed")
	})
}

// The VM is migrated again while what its earlier migration kept is being taken
// away: that ends, the first copy waits for its end and then starts by itself. The
// same for the tries that go on after the connection was removed.
func TestKeptOnTheClusterGivesWayToACopy(t *testing.T) {
	for _, gone := range []bool{false, true} {
		t.Run(map[bool]string{false: "connection there", true: "connection removed"}[gone], func(t *testing.T) {
			was := keptWaits
			keptWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
			t.Cleanup(func() { keptWaits = was })
			m, url, clk, _, _ := keptRig(t)
			runs, ended := make(chan bool, 5), make(chan bool)
			var once sync.Once
			end := func() { once.Do(func() { close(ended) }) }
			t.Cleanup(end)
			nutanixGiveBack = func(ctx context.Context, m *Manager, c *Connection, ref string) error {
				runs <- true
				<-ctx.Done()
				<-ended
				return ctx.Err()
			}
			if gone {
				if code, body := callAs(t, url+"/api/connections/pe", "DELETE", m.Admin, ""); code != 200 {
					t.Fatalf("%d %s", code, body)
				}
			} else {
				clk.add(time.Hour)
				m.mu.Lock()
				m.keptTick()
				m.mu.Unlock()
			}
			<-runs
			m.mu.Lock()
			now := time.Now()
			m.Nodes["r1"].LastSeen = now
			m.Nodes["v1"] = &Node{ID: "v1", Name: "web01-new", Kind: "receiver", JobID: "j1", LastSeen: now}
			j := &Job{ID: "j1", Name: "web01", SourceNode: "r1", Receiver: "v1", State: "ready"}
			m.Jobs["j1"] = j
			err := m.startPass(j, false)
			state, detail := j.State, j.Detail
			m.mu.Unlock()
			if err != nil || state != "ready" || !strings.HasPrefix(detail, "waits: hcimig is still removing the snapshot") {
				t.Fatalf("%v; %s: %s", err, state, detail)
			}
			end()
			waitFor(t, "the copy to start", func() bool {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.keptTick()
				m.sourceWaitTick()
				return j.State == "syncing"
			})
			m.mu.Lock()
			defer m.mu.Unlock()
			if len(runs) != 0 {
				t.Fatal("taken away under the new migration")
			}
			for _, c := range m.Conns {
				if len(c.Kept) != 0 {
					t.Fatalf("still %d tasks", len(c.Kept))
				}
			}
		})
	}
}

// The reader still removes what the last copy made on the cluster: what was kept for a
// next copy goes after it.
func TestKeptOnTheClusterWaitsForTheRemoval(t *testing.T) {
	m, _, clk, _, tries := keptRig(t)
	m.mu.Lock()
	m.Nodes["r1"].LastSeen = time.Now()
	j := &Job{ID: "j1", SourceNode: "r1", State: "done", LeftAgain: &LeftAgain{Going: true}}
	m.Jobs["j1"] = j
	m.mu.Unlock()
	if n := keptRound(t, m, clk, tries, time.Hour); n != 0 {
		t.Fatal("removed beside the reader")
	}
	m.mu.Lock()
	j.LeftAgain = nil
	m.mu.Unlock()
	if n := keptRound(t, m, clk, tries, time.Minute); n != 1 {
		t.Fatalf("%d tries after it", n)
	}
}
