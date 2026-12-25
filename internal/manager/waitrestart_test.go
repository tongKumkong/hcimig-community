package manager

import (
	"testing"
	"time"
)

// A copy that waited for its reader or its collector was forgotten when the
// manager restarted, and its line went on saying that it waits: no copy
// started, and the schedule had nothing to say about it.
func TestCopyThatWaitsIsKeptOverARestart(t *testing.T) {
	const vm = "6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"
	setup := func(t *testing.T, dir string) (hostID, srcID, jobID string) {
		m, _ := collectorManager(t, dir)
		host, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "10.1.1.5")
		if err != nil {
			t.Fatal(err)
		}
		pollCmds(t, m, host, hostStatus(time.Now()))
		src := hvReader(t, m, "erp-hv", vm, "00:15:5d:00:00:01")
		j, err := m.CreateJob(&Job{SourceNode: src.ID})
		if err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		rcv := &Node{ID: "rcv1", Kind: "receiver", Name: "new-vm", LastSeen: time.Now(), JobID: j.ID, wake: make(chan struct{}, 1)}
		m.Nodes[rcv.ID] = rcv
		j.Receiver, j.State = rcv.ID, "ready"
		src.LastSeen = time.Now().Add(-time.Hour)
		m.mu.Unlock()
		if err := m.Action(j.ID, "sync", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		if j.ReaderWait == nil {
			t.Errorf("the copy does not wait for its reader: %s %q", j.State, j.Detail)
		}
		// The manager was off for longer than a copy waits.
		old := time.Now().Add(-2 * readerWaitMax)
		j.ReaderWait = &old
		m.save()
		m.mu.Unlock()
		m.Close()
		return host.ID, src.ID, j.ID
	}

	t.Run("reader", func(t *testing.T) {
		dir := t.TempDir()
		hostID, srcID, jobID := setup(t, dir)
		m, _ := collectorManager(t, dir)
		m.mu.Lock()
		j, host, src := m.Jobs[jobID], m.Nodes[hostID], m.Nodes[srcID]
		host.LastSeen, src.LastSeen = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
		m.readerWaitTick()
		waits := j.ReaderWait != nil
		m.mu.Unlock()
		if !waits {
			t.Fatalf("given up at the first look after the restart: %q", j.Detail)
		}
		// Its host reports in: asked once more to start the reader (the
		// order given before may have gone with the restart).
		cmds := pollCmds(t, m, host, hostStatus(time.Now()))
		m.mu.Lock()
		m.readerWaitTick()
		m.readerWaitTick()
		m.mu.Unlock()
		n := 0
		for _, c := range append(cmds, pollCmds(t, m, host, hostStatus(time.Now()))...) {
			if c.Cmd == "attach" && c.Attach != nil && c.Attach.VM == vm {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("the host was asked %d times to start the reader, want once", n)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.Nodes["rcv1"].LastSeen = time.Now()
		src.LastSeen = time.Now()
		m.readerWaitTick()
		if j.ReaderWait != nil || j.State != "syncing" && j.QueuedAt == nil {
			t.Fatalf("the reader reported in: %s %q", j.State, j.Detail)
		}
	})

	t.Run("collector", func(t *testing.T) {
		dir := t.TempDir()
		hostID, srcID, jobID := setup(t, dir)
		m, _ := collectorManager(t, dir)
		m.mu.Lock()
		defer m.mu.Unlock()
		j, host, src := m.Jobs[jobID], m.Nodes[hostID], m.Nodes[srcID]
		// The same machine, waiting for its host's update instead.
		j.CollectorWait, j.ReaderWait = j.ReaderWait, nil
		host.LastSeen, src.LastSeen = time.Now().Add(-time.Hour), time.Now().Add(-time.Hour)
		m.collectorWaitTick()
		if j.CollectorWait == nil || j.State != "ready" {
			t.Fatalf("before anything reported in: %s %q", j.State, j.Detail)
		}
		host.LastSeen, src.LastSeen, m.Nodes["rcv1"].LastSeen = time.Now(), time.Now(), time.Now()
		m.collectorWaitTick()
		if j.CollectorWait != nil || j.State != "syncing" && j.QueuedAt == nil {
			t.Fatalf("host and reader reported in: %s %q", j.State, j.Detail)
		}
	})

	// A person takes it back: nothing starts later, and the line is gone.
	t.Run("stop", func(t *testing.T) {
		dir := t.TempDir()
		_, _, jobID := setup(t, dir)
		m, _ := collectorManager(t, dir)
		if err := m.Action(jobID, "stop", ""); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if j := m.Jobs[jobID]; j.ReaderWait != nil || j.Detail != "" {
			t.Fatalf("after the stop: waits %v, %q", j.ReaderWait != nil, j.Detail)
		}
	})
}
