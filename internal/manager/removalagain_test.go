package manager

import (
	"io"
	"strings"
	"testing"
	"time"
)

// startedAnew: the manager is started again on m's data. What only its memory
// held is gone; every node reported in just now, and at says when the removals
// that are not confirmed were ordered.
func startedAnew(t *testing.T, m *Manager, at time.Time) *Manager {
	t.Helper()
	m.Close()
	m, err := New(Config{DataDir: m.cfg.DataDir, Version: m.cfg.Version, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range m.Nodes {
		n.LastSeen = time.Now()
		if n.Removal != nil {
			n.Removal.At = at
		}
	}
	return m
}

func removalOf(m *Manager, id string) (r Removal) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Nodes[id]; n != nil && n.Removal != nil {
		r = *n.Removal
	}
	return r
}

// The source of a finished migration was silent when it was told to remove
// hcimig, or the manager was started anew before it fetched the order: it is told
// when it reports in, and never to switch itself off (a person may have started
// it again since). On the lab, 2026-12-25, such an agent was never told again.
func TestARemovalOutlivesAManagersRestart(t *testing.T) {
	long := time.Now().Add(-24 * time.Hour)
	for _, state := range []string{"removing", "unreachable"} {
		for _, anew := range []bool{false, true} { // its program too, with the secret it had
			m, _ := testManager(t)
			src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
			j, _ := readyJob(t, m, src, &Job{ShutdownSrc: true})
			cutover(t, m, src, j, finalizeLogWithCleanup) // told to remove itself and to shut down; not fetched
			m.locked(func() { src.Removal.State = state })
			m = startedAnew(t, m, long)
			src = m.Nodes[src.ID]
			if anew {
				if _, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", ID: src.ID, Secret: src.Secret, Machine: src.Machine, AgentFiles: linuxFiles()}, "192.0.2.5"); err != nil {
					t.Fatal(err)
				}
			}
			q := pollCmds(t, m, src, nil)
			if len(q) != 1 || q[0].Cmd != "uninstall" || q[0].Shutdown || q[0].Disconnect || q[0].Job != j.ID {
				t.Fatalf("%s, its program started anew %v: it reports in and gets %+v", state, anew, q)
			}
			if r := removalOf(m, src.ID); r.State != "removing" || time.Since(r.At) > time.Minute {
				t.Fatalf("%s: the record of it: %+v", state, r)
			}
			if q := pollCmds(t, m, src, nil); len(q) != 0 {
				t.Fatalf("%s: told twice in a row: %+v", state, q)
			}
			if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Uninstall: &UninstallResult{State: "removed"}}); err != nil {
				t.Fatal(err)
			}
			if r := removalOf(m, src.ID); r.State != "removed" {
				t.Fatalf("%s: confirmed, and yet %+v", state, r)
			}
		}
	}
}

// An agent that is still wanted is not told to go by an order from before: its
// cutover did not happen, a migration was set up with it since, or a person
// installed it again. One that a cutover waits for is left to that cutover.
func TestAnAgentThatIsWantedIsNotRemovedLater(t *testing.T) {
	long := time.Now().Add(-24 * time.Hour)
	for _, c := range []struct {
		name  string
		set   func(m *Manager, j *Job, src *Node)
		want  string // the order it gets when it reports in
		state string // what is kept of the removal then
	}{
		{"its cutover did not happen", func(m *Manager, j *Job, src *Node) { j.State = "synced" }, "", ""},
		{"it is copied", func(m *Manager, j *Job, src *Node) { j.State = "syncing" }, "", ""},
		{"a person went back", func(m *Manager, j *Job, src *Node) {
			j.State, j.FailedStep, j.Back = "failed", stepGoBack, &WentBack{}
		}, "", ""},
		{"set up again since", func(m *Manager, j *Job, src *Node) { j.State, src.Removal.Job = "ready", "gone" }, "", ""},
		{"its cutover waits for it", func(m *Manager, j *Job, src *Node) {
			j.State, j.SourceHold = "failed", &SourceHold{At: long, Why: "silent", After: "shutdown", Again: true}
		}, "", "unreachable"},
		{"its cutover failed after the final copy", func(m *Manager, j *Job, src *Node) {
			j.State, j.FailedStep, j.Passes = "failed", "boot.switch-to-disk", []Pass{{Final: true, OK: true}}
		}, "", "unreachable"},
		{"that cutover was given up", func(m *Manager, j *Job, src *Node) {
			j.State, j.Passes = "failed", []Pass{{Final: true, OK: true, GivenUp: true}}
		}, "", ""},
		{"a person removed it from a migration that goes on", func(m *Manager, j *Job, src *Node) { j.State, src.Removal.Asked = "synced", true }, "uninstall ", "removing"},
		{"... and its copy runs", func(m *Manager, j *Job, src *Node) { j.State, src.Removal.Asked = "syncing", true }, "", "unreachable"},
		{"no migration is left", func(m *Manager, j *Job, src *Node) { delete(m.Jobs, j.ID) }, "uninstall ", "removing"},
	} {
		m, _ := testManager(t)
		src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
		j, _ := readyJob(t, m, src, &Job{})
		m.locked(func() {
			src.Removal = &Removal{State: "unreachable", Job: j.ID, At: long}
			c.set(m, j, src)
		})
		var got string
		for _, q := range pollCmds(t, m, src, nil) {
			if q.Cmd == "uninstall" {
				got += q.Cmd + " "
			}
		}
		if r := removalOf(m, src.ID); got != c.want || r.State != c.state {
			t.Errorf("%s: it gets %q, want %q; kept of the removal: %q, want %q", c.name, got, c.want, r.State, c.state)
		}
	}

	// Installed again by a person while the old order is not confirmed.
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	m.locked(func() {
		src.Removal = &Removal{State: "removing", At: time.Now()}
		m.enqueue(src, Command{Cmd: "uninstall"})
	})
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "web01", Machine: src.Machine, AgentFiles: linuxFiles()}, "127.0.0.1")
	if err != nil || n.ID != src.ID {
		t.Fatalf("not taken as the same source: %v", err)
	}
	if q := pollCmds(t, m, n, nil); len(q) != 0 || n.Removal != nil {
		t.Errorf("installed again, and it gets %+v; removal %+v", q, n.Removal)
	}
}

// An agent that does not say what became of the order is told three times. Then a
// person has to look, and it counts as busy no longer: its program is updated.
func TestAnUnansweredRemovalEnds(t *testing.T) {
	m, _ := testManager(t)
	m.cfg.Version = "2026.12.25.0900"
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	m.locked(func() {
		src.Service, src.Version = true, "2026.12.24.0900"
		src.Removal = &Removal{State: "removing", Command: "hcimig agent --uninstall"}
	})
	var got []string
	for i := 0; i < 6; i++ {
		m.locked(func() {
			if src.Removal != nil {
				src.Removal.At = time.Now().Add(-removalWait - time.Second)
			}
		})
		for _, q := range pollCmds(t, m, src, nil) {
			got = append(got, q.Cmd)
		}
	}
	if s := strings.Join(got, " "); s != "uninstall uninstall uninstall update" {
		t.Fatalf("it gets %q", s)
	}
	if r := removalOf(m, src.ID); r.State != "refused" || !strings.Contains(r.Detail, "3 times") {
		t.Fatalf("%+v", r)
	}
	if _, err := m.UninstallNode(src.ID, false); err != nil {
		t.Fatalf("a person cannot ask for it again: %v", err)
	}
}

// The new secret of a source whose old one is on the copied disks waits in the
// manager's memory too: it is handed again, once, after a start of the manager.
func TestANewSecretOutlivesAManagersRestart(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	m.locked(func() {
		src.Knows = []string{KnowsRekey}
		m.rekeySource(src)
	})
	m = startedAnew(t, m, time.Time{})
	src = m.Nodes[src.ID]
	next := src.NextSecret
	if q := pollCmds(t, m, src, nil); next == "" || len(q) != 1 || q[0].Cmd != CmdRekey || q[0].Secret != next {
		t.Fatalf("it reports in with the secret of the copied disks and gets %d order(s); a new one waits: %v", len(q), next != "")
	}
	if q := pollCmds(t, m, src, nil); len(q) != 0 {
		t.Fatalf("handed at every poll: %d order(s)", len(q))
	}
	old := src.Secret
	if _, err := m.poll(src.ID, next, nil, time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := m.poll(src.ID, old, nil, time.Millisecond); err == nil {
		t.Fatal("the secret of the copied disks is still taken")
	}
}

// A Hyper-V host whose removal was cut short by a start of the manager can be
// asked again from the console.
func TestAHostsRemovalCanBeAskedAgainAfterARestart(t *testing.T) {
	m, _ := testManager(t)
	m.locked(func() {
		m.Nodes["h"] = &Node{ID: "h", Kind: "hyperv-host", Name: "HV01", Secret: "a", LastSeen: time.Now(), wake: make(chan struct{}, 1), AgentFiles: linuxFiles()}
		m.Conns["HV01"] = &Connection{Name: "HV01", Kind: "hyperv", Collector: &Collector{Name: "HV01", NodeID: "h", State: "ready"}}
		if _, pending, err := m.removeHost(m.Conns["HV01"]); !pending || err != nil {
			t.Errorf("pending %v: %v", pending, err)
		}
		m.save()
	})
	m = startedAnew(t, m, time.Now())
	m.locked(func() {
		if _, pending, err := m.removeHost(m.Conns["HV01"]); !pending || err != nil || !m.Nodes["h"].ordered("uninstall") {
			t.Errorf("asked again: pending %v, %v, ordered %v", pending, err, m.Nodes["h"].ordered("uninstall"))
		}
	})
}
