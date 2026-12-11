package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// Q4, the lab, release 144: the copy the manager started by itself after
// a reimage (to make the new VM's record of its disks again) waited its
// turn; a person paused the machine and resumed it, and that copy was gone
// (no line, no next sync) while the record still said "That copy was
// started now". The record says it waits; resume starts it again.
func TestOwedCopyKeptOverPauseAndResume(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	busy, j := w.job("busy", "esx01"), w.job("g1", "esx01")
	j.State = "synced"
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 600, OK: true, Compared: 60 << 30}}
	j.Memo = &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: []string{"t"}, Sizes: []int64{60 << 30}, Changes: []string{"52 aa/3"}}
	w.start(busy)
	rcv := m.Nodes[j.Receiver]
	rcv.Run, rcv.JobID = "run-1", j.ID
	rcv.Status = json.RawMessage(`{"run":"run-2"}`)
	m.receiverRun(rcv)
	if j.QueuedAt == nil || j.RecordLost == nil || !j.RecordLost.Copy {
		t.Fatalf("the copy for the record does not wait its turn: %v %+v", j.QueuedAt, j.RecordLost)
	}
	if l := logOf(j); strings.Contains(l, "That copy was started now") || !strings.Contains(l, "That copy waits its turn now") {
		t.Fatalf("the record says the waiting copy was started:\n%s", l)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "pause", ""); err != nil {
		m.mu.Lock()
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.QueuedAt != nil || !j.Paused || !strings.Contains(logOf(j), "is started again when it is resumed") {
		t.Fatalf("after the pause: queued %v paused %v\n%s", j.QueuedAt, j.Paused, logOf(j))
	}
	busy.State = "synced" // the host is free again
	m.mu.Unlock()
	if err := m.Action(j.ID, "resume", ""); err != nil {
		m.mu.Lock()
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.State != "syncing" || !strings.Contains(logOf(j), "the copy that makes the new VM's record of its disks again (the pause stopped it) is started again") {
		t.Fatalf("after resume: %s queued %v\n%s", j.State, j.QueuedAt, logOf(j))
	}
}
