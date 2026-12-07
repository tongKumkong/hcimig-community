package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// A node whose clock is 10 minutes behind: its lines carry the skew and are
// shown on the manager's clock, one node.clock warning is given, and a line
// without a pass number gets the pass its job runs.
func TestClockSkewAndPassOnIngest(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	n := addAgent(t, m, "src1", "52:54:00:00:00:01")
	j := addJob(t, m, n)
	m.mu.Lock()
	j.State, j.PassNo = "syncing", 3
	n.JobID = j.ID
	m.mu.Unlock()
	nodeNow := time.Now().Add(-10 * time.Minute)
	send := func(seq uint64) {
		line := trace.MarshalLine(&trace.Event{T: nodeNow, Seq: seq, Level: trace.Warn, Step: "copy.read", Msg: "slow read"})
		b := &trace.Batch{Stream: "s1", FromSeq: seq, Events: []json.RawMessage{json.RawMessage(strings.TrimSpace(string(line)))}, Now: nodeNow}
		if _, err := m.ingest(n.ID, n.Secret, b, 100); err != nil {
			t.Fatal(err)
		}
	}
	send(1)
	send(2)
	evs, _ := m.store.trail(j.ID, trailQuery{})
	var got *trace.Event
	for i := range evs {
		if evs[i].Step == "copy.read" {
			got = &evs[i]
		}
	}
	if got == nil || got.Pass != 3 || got.Skew < int64(9*time.Minute/time.Millisecond) {
		t.Fatalf("event: %+v", got)
	}
	if d := time.Since(got.When()); d < -time.Minute || d > time.Minute {
		t.Fatalf("shown %s off the manager's clock", d)
	}
	line := TrailLineIn(got, time.UTC)
	if !strings.Contains(line, " p3 ") || !strings.Contains(line, "(clock -10m)") {
		t.Fatalf("line: %s", line)
	}
	warned := 0
	for _, e := range m.tr.Recent(200) {
		if e.Step == "node.clock" {
			warned++
		}
	}
	if warned != 1 {
		t.Fatalf("%d clock warnings, want 1", warned)
	}
}

// A node whose clock is 3 hours behind, as it measured and said in its
// poll: its lines come out on the manager's clock in arrival order between
// the manager's own, its own time is kept, one warning, nothing refused.
func TestNodeClockHoursOff(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	n := addAgent(t, m, "src2", "52:54:00:00:00:02")
	j := addJob(t, m, n)
	m.mu.Lock()
	n.JobID = j.ID
	m.mu.Unlock()
	off := 3 * time.Hour
	m.noteClock(n.ID, n.Secret, off)
	m.noteClock(n.ID, n.Secret, off)
	m.noteClock(n.ID, "wrong", 0)
	m.jt(j).Event(trace.Info, "job", "manager line before", nil)
	nodeT := time.Now().Add(-off)
	line := trace.MarshalLine(&trace.Event{T: nodeT, Seq: 1, Level: trace.Info, Step: "copy.read", Msg: "node line"})
	if _, err := m.ingest(n.ID, n.Secret, &trace.Batch{Stream: "s2", FromSeq: 1, Events: []json.RawMessage{json.RawMessage(strings.TrimSpace(string(line)))}}, 100); err != nil {
		t.Fatal(err)
	}
	m.jt(j).Event(trace.Info, "job", "manager line after", nil)
	evs, _ := m.store.trail(j.ID, trailQuery{})
	var order []string
	for _, e := range evs {
		order = append(order, e.Msg)
		if e.Msg == "node line" {
			if !e.T.Equal(nodeT) {
				t.Fatalf("the node's own time is kept in t: %v", e.T)
			}
			if d := time.Since(e.When()); d < -time.Minute || d > time.Minute {
				t.Fatalf("shown %s off the manager's clock", d)
			}
		}
	}
	if s := strings.Join(order, "|"); !strings.Contains(s, "manager line before|node line|manager line after") {
		t.Fatalf("order: %s", s)
	}
	m.mu.Lock()
	got := n.ClockOffMS
	m.mu.Unlock()
	if got != off.Milliseconds() {
		t.Fatalf("node clock_off_ms %d", got)
	}
	warned := 0
	for _, e := range m.tr.Recent(200) {
		if e.Step == "node.clock" {
			warned++
		}
	}
	if warned != 1 {
		t.Fatalf("%d warnings", warned)
	}
}

// Lines a node wrote while it could not reach the manager arrive together
// when the link is back: the job's short log shows each with the time it
// was written, not three retries in the second of their arrival.
func TestLateLinesKeepTheirOwnTimeInTheShortLog(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	n := addAgent(t, m, "src3", "52:54:00:00:00:03")
	j := addJob(t, m, n)
	m.mu.Lock()
	j.State, j.PassNo = "syncing", 1
	n.JobID = j.ID
	m.mu.Unlock()
	now := time.Now()
	var raws []json.RawMessage
	for i, ago := range []time.Duration{95 * time.Second, 60 * time.Second, 20 * time.Second} {
		line := trace.MarshalLine(&trace.Event{T: now.Add(-ago), Seq: uint64(i + 1), Level: trace.Warn, Step: "connect", Msg: "connection lost; retrying"})
		raws = append(raws, json.RawMessage(strings.TrimSpace(string(line))))
	}
	if _, err := m.ingest(n.ID, n.Secret, &trace.Batch{Stream: "s3", FromSeq: 1, Events: raws, Now: now}, 300); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var got []string
	for _, l := range j.Log {
		if strings.Contains(l, "connection lost; retrying") {
			got = append(got, l)
		}
	}
	if len(got) != 3 {
		t.Fatalf("lines: %q", j.Log)
	}
	for i, ago := range []time.Duration{95 * time.Second, 60 * time.Second, 20 * time.Second} {
		if want := stamp(now.Add(-ago)); !strings.HasPrefix(got[i], want+" ") {
			t.Fatalf("line %d is stamped %q; want the time it was written, %s", i, got[i], want)
		}
	}
	// A node whose line claims a time ahead of the manager's clock gets the
	// manager's time.
	j.addLogAt(now.Add(time.Hour), "from the future")
	if l := j.Log[len(j.Log)-1]; strings.HasPrefix(l, stamp(now.Add(time.Hour))[:13]) {
		t.Fatalf("a line ahead of the clock was stamped %q", l)
	}
}
