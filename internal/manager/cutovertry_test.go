package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// The copy before a cutover broke off and no try of it could even start: the cutover is taken
// back with the last of them, and a copy hours later is a copy only (review, 27 December: the
// source was shut down after the next copy of its schedule).
func TestACutoverEndsWithTheLastTryOfItsCopy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	j := w.job("j", "esx01")
	j.State, j.IntervalMin = "ready", 60
	m.save()
	m.mu.Unlock()
	if err := m.Action("j", "cutover", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !j.ThenCutover {
		t.Fatalf("the case: %s, %s", j.State, j.Detail)
	}
	m.passDone(j, nil, "relay: i/o timeout")
	m.Nodes["r-j"].LastSeen = time.Now().Add(-time.Hour) // the new VM is away
	for i := 0; i < 8 && j.RetryAt != nil; i++ {
		if !j.ThenCutover {
			t.Fatalf("taken back while try %d is to come", j.RetryNo)
		}
		w.now = *j.RetryAt
		m.runRetry(j)
	}
	if j.ThenCutover || j.CutoverUntil != nil || j.State != "failed" || !strings.Contains(strings.Join(j.Log, "\n"), "the copy before the cutover failed, so the cutover did not start") {
		t.Fatalf("after the last try: %s, a cutover follows %v\n%s", j.State, j.ThenCutover, strings.Join(j.Log, "\n"))
	}
	m.Nodes["r-j"].LastSeen = time.Now().Add(time.Hour)
	w.now = w.now.Add(5 * time.Minute)
	if err := m.startPass(j, false); err != nil { // as the schedule does
		t.Fatal(err)
	}
	m.passDone(j, &transfer.SendResult{Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}}}, "")
	if j.State != "synced" {
		t.Errorf("after a copy of its schedule: %s, %s", j.State, j.Detail)
	}
}

// The source is shut down in the middle of the copy before its cutover, for an update that asks for
// a restart: the copy is tried again, or waits for it in its line, and the cutover with it.
func TestACutoverStaysWhileItsCopyWaitsForTheSource(t *testing.T) {
	w := newWaitWorld(t, "2026.12.24.0900")
	w.m.mu.Lock()
	w.src.Machine.OS = "Windows Server 2022"
	if err := w.m.startPass(w.j, false); err != nil {
		t.Fatal(err)
	}
	w.j.copyComesFirst(time.Now(), 0)
	w.m.mu.Unlock()
	w.says(Report{Pass: 2, Done: true, Error: saidStopped})
	w.m.schedulerTick()
	w.m.mu.Lock()
	defer w.m.mu.Unlock()
	if !w.j.ThenCutover || w.j.QueuedAt == nil && w.j.RetryAt == nil || strings.Contains(strings.Join(w.j.Log, "\n"), "the cutover did not start") {
		t.Errorf("%s, %s: a cutover follows %v, in the line %v", w.j.State, w.j.Detail, w.j.ThenCutover, w.j.QueuedAt)
	}
	now := time.Now()
	w.j.RetryAt, w.j.QueuedAt = nil, &now
	if w.m.cutoverNeedsTry(w.j); !w.j.ThenCutover {
		t.Error("taken back while its copy has a place in the line")
	}
}
