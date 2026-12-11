package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// V2, the lab 2026-12-11: after reimage the new VM had no record of its
// disks; the compare the manager queued for that waited behind another
// copy, and the cutover went ahead of it: its final copy compared 60 GiB
// with the source off, "record trusted", and the forecast blamed VMware's
// changed-block tracking. Now a cutover while the new VM has no record
// runs the compare first, with the source on, and says the real reason.
func TestCutoverAfterRestartComparesFirst(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	busy, j := w.job("busy", "esx01"), w.job("g1", "esx01")
	j.State = "synced"
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 600, OK: true, Compared: 60 << 30}, {Start: time.Now().Add(-20 * time.Minute), Seconds: 60, OK: true, NotRead: 100}}
	j.Memo = &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: []string{"t"}, Sizes: []int64{60 << 30}, Changes: []string{"52 aa/3"}}
	w.start(busy)
	rcv := m.Nodes[j.Receiver]
	rcv.Run, rcv.JobID = "run-1", j.ID
	// The new VM was restarted from the boot image (reimage, or a restart
	// by its platform): it reports a new run.
	rcv.Status = json.RawMessage(`{"run":"run-2"}`)
	m.receiverRun(rcv)
	if j.Memo != nil || j.RecordLost == nil {
		t.Fatalf("the record is gone: memo %v lost %v", j.Memo, j.RecordLost)
	}
	if j.QueuedAt == nil || j.State != "synced" {
		t.Fatalf("the copy that restores the record waits behind busy: %s %v", j.State, j.QueuedAt)
	}
	// The forecast and the machine's short-cutover line say why.
	sc := m.shortCutover(m.Nodes[j.SourceNode], j)
	if sc == nil || strings.Contains(sc.Why, "changed-block tracking was not available") || !strings.Contains(sc.Why, "the new VM was restarted") {
		t.Fatalf("short cutover: %+v", sc)
	}
	if f := m.forecastFor(j); f == nil || !f.CompareFirst || !strings.Contains(f.Why, "the new VM was restarted") {
		t.Fatalf("forecast: %+v", f)
	}
	// The cutover: the compare first, with the source on; never the
	// final copy straight away.
	if err := m.startCutover(j); err != nil {
		t.Fatal(err)
	}
	last := j.Passes[len(j.Passes)-1]
	if last.Final || !j.ThenCutover || strings.Contains(logOf(j), "record trusted") || !strings.Contains(logOf(j), "has no record of what is on its disks since then: hcimig compares the whole disk first") {
		t.Fatalf("cutover after the restart: final %v then %v state %s log %v", last.Final, j.ThenCutover, j.State, j.Log)
	}
}

// The words of a final copy that compared everything say why (the lab:
// "the source could not say what had changed" after a reimage).
func TestNoRecordWhy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("g1", "esx01")
	c := &Command{}
	if why := m.noRecordWhy(j, c); why != "" {
		t.Fatalf("a first copy: %q", why)
	}
	j.Passes = []Pass{{OK: true}}
	j.RecordLost = &RecordLost{At: time.Date(2026, 12, 11, 3, 52, 0, 0, time.UTC), Reimage: true}
	if why := m.noRecordWhy(j, c); why != "the new VM was restarted from the boot image at 03:52 UTC and has no record of what is on its disks since then" {
		t.Fatalf("after reimage: %q", why)
	}
	c.Last = &transfer.PassMemo{}
	if why := m.noRecordWhy(j, c); why != "" {
		t.Fatalf("with a record: %q", why)
	}
}

// V5c, the lab 2026-12-11: after the reimage of a machine that went back,
// its line said "the next copy compares everything and sends only what
// differs" twice and still "(the record says whether it did)".
func TestGoBackLineAfterReimage(t *testing.T) {
	j := &Job{ID: "a", Name: "a", State: "failed", FailedStep: stepGoBack}
	b := &WentBack{VM: "the new VM \"a\" was powered off through its platform", Source: "The source's reader was told to start the source VM again" + goBackAsked}
	j.Back = b
	j.Detail = "went back after the cutover: " + b.VM + ". " + b.Source + ". " + goBackAgain + goBackCompare + ". Until then, what was written on the new VM since the cutover is on its disks only"
	m := &Manager{}
	m.backReimaged(j)
	if n := strings.Count(j.Detail, "compares"); n != 1 {
		t.Fatalf("said %d times: %q", n, j.Detail)
	}
	if strings.Contains(j.Detail, "the record says whether it did") || !strings.Contains(j.Detail, "it has not said yet that it did") || !strings.Contains(b.Source, "it has not said yet") {
		t.Fatalf("detail %q source %q", j.Detail, b.Source)
	}
}

// M4, the lab, release 143: after a go-back the new VM's restart from the
// boot image starts no copy, while one of a machine that waits between
// copies starts the compare by itself. Deliberate (a person went back and
// decides when the machine is copied again): the record says why, and no
// longer that the cutover would take as long as a full comparison (a
// cutover then runs the compare first, with the source on).
func TestRestartAfterGoBackSaysWhyNothingStarts(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	j := w.job("back", "esx01")
	j.State, j.FailedStep = "failed", stepGoBack
	j.Back = &WentBack{At: time.Now().UTC(), VM: "powered off", Source: "started again"}
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 600, OK: true}, {Final: true, OK: true, Finalized: true, GivenUp: true}}
	rcv := m.Nodes[j.Receiver]
	rcv.Run, rcv.JobID = "run-1", j.ID
	rcv.Status = json.RawMessage(`{"run":"run-2"}`)
	m.receiverRun(rcv)
	l := logOf(j)
	if j.State != "failed" || len(j.Passes) != 2 || !strings.Contains(l, "No copy is started by itself, because a person went back after the cutover") ||
		strings.Contains(l, "takes as long as a full comparison") || j.RecordLost == nil {
		t.Fatalf("after going back: %s passes %d\n%s", j.State, len(j.Passes), l)
	}
}
