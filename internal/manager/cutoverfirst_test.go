package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// V1, the lab 2026-12-11: a cutover's final copy read 2-7 MB/s for ten
// minutes while another machine's first copy read 55 MB/s from the same
// ESXi host. While a final copy reads its source, the copies that share
// its host give way: the running one is paused at a block boundary and
// goes back in the line, a due one waits, and both go on by themselves
// when the final copy is over.
func TestCopiesGiveWayToAFinalCopy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 3 // the host has room for b, c and the cutover
	cut, b, c := w.job("cut", "esx01"), w.job("b", "esx01"), w.job("c", "esx01")
	other := w.job("other", "esx02")
	cut.State = "synced"
	w.start(b)
	w.start(other)
	if err := m.startPass(cut, true); err != nil {
		t.Fatal(err)
	}
	if cut.State != "cutover" || !cut.final {
		t.Fatalf("the cutover runs: %s", cut.State)
	}
	m.cutoverFirstTick()
	if b.Stopping == nil || !strings.Contains(logOf(b), "paused by the manager (gives way to the cutover of cut: its final copy reads the same host (esx01)") {
		t.Fatalf("b gives way: stopping %v log %v", b.Stopping, b.Log)
	}
	if other.Stopping != nil {
		t.Fatal("a copy from another host goes on")
	}
	if cut.Stopping != nil {
		t.Fatal("the final copy itself is never paused")
	}
	m.passStopped(b, true, "") // the source confirms at a block boundary
	p := b.Passes[len(b.Passes)-1]
	if b.State != "ready" || b.QueuedAt == nil || !p.Paused || b.QueueFor != "the cutover of cut" || !strings.Contains(b.Detail, "gives way to the cutover of cut") ||
		!strings.Contains(logOf(b), "it goes on by itself when that final copy is over") {
		t.Fatalf("b waits for the cutover: state %s queued %v pass %+v for %q detail %q log %v", b.State, b.QueuedAt, p, b.QueueFor, b.Detail, b.Log)
	}
	// A copy that is due waits too, although the host has room for it.
	w.start(c)
	if c.State != "ready" || c.QueuedAt == nil || !strings.Contains(c.Detail, "gives way to the cutover of cut") || !strings.Contains(logOf(c), "this copy gives way to the cutover of cut") {
		t.Fatalf("c waits: %s %q %v", c.State, c.Detail, c.Log)
	}
	m.queueTick()
	if b.State != "ready" || c.State != "ready" {
		t.Fatal("nothing starts from that host while the final copy reads it")
	}
	// The final copy has read its source; the new VM adapts the system:
	// the others go on.
	cut.Progress = &transfer.Progress{Phase: "finalizing"}
	m.queueTick()
	if b.State != "syncing" || !strings.Contains(logOf(b), "the cutover of cut is over (its final copy has read its source): this copy goes on") {
		t.Fatalf("b goes on: %s %q %q %v", b.State, b.QueueFor, b.Detail, b.Log)
	}
	if c.State != "syncing" {
		t.Fatalf("c goes on as well: %s %q", c.State, c.Detail)
	}
	if strings.HasPrefix(b.Detail, "gives way") || strings.HasPrefix(c.Detail, "gives way") {
		t.Fatalf("the details move on: %q %q", b.Detail, c.Detail)
	}
}

// C3, the lab, release 146: a waiting copy was told "the cutover of X is
// over", 15 s later "gives way to the cutover of X", 30 s later "is over"
// again. A cutover walks: the copy before it (the source keeps running),
// its final copy, the adaptation, and after the final pass's end the
// switch, the start and its group's wait, still in the state "cutover".
// It is first only while its final copy reads the source.
func TestACutoverIsFirstOnlyWhileItsFinalCopyReads(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := w.job("cut", "esx01")
	cut.State = "synced"
	// The compare before the cutover: the source keeps running, nothing
	// gives way to it (cutoverfirst.go, at the top).
	cut.ThenCutover = true
	w.start(cut)
	if m.cutoverFirst(cut) {
		t.Fatal("the copy before the cutover is first")
	}
	cut.ThenCutover = false
	m.passStopped(cut, true, "")
	cut.State = "synced"
	if err := m.startPass(cut, true); err != nil {
		t.Fatal(err)
	}
	if !m.cutoverFirst(cut) {
		t.Fatalf("the final copy reads its source: %s final %v", cut.State, cut.final)
	}
	cut.Progress = &transfer.Progress{Phase: "finalizing"}
	if m.cutoverFirst(cut) {
		t.Fatal("adapting")
	}
	// The final pass has ended; the job is still in its cutover (the
	// switch, the start, the group's wait).
	cut.Progress = &transfer.Progress{Phase: "done"}
	p := &cut.Passes[len(cut.Passes)-1]
	p.OK, p.Finalized, p.Seconds = true, true, 42
	if cut.State != "cutover" || m.cutoverFirst(cut) {
		t.Fatalf("after its final copy ended (state %s): first again", cut.State)
	}
}

// A Windows that installs updates while it shuts down can take an hour, and the
// final copy reads nothing until it is off. The other copies go on meanwhile, also
// where their host takes one at once, and give way again when it begins.
func TestCopiesGoOnWhileASourceTakesLongToShutDown(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 1
	cut, b := w.job("cut", "esx01"), w.job("b", "esx01")
	cut.State = "synced"
	if err := m.startPass(cut, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	cut.SrcShutting = &SrcShutting{Since: now, Heard: now, Works: true, Then: "final-copy"}
	w.start(b)
	m.queueTick()
	if b.State != "ready" || !strings.Contains(b.Detail, "gives way to the cutover of cut") {
		t.Fatalf("the final copy is about to begin: %s %q", b.State, b.Detail)
	}
	cut.SrcShutting.Said = true
	m.queueTick()
	if l := logOf(b); b.State != "syncing" || strings.Contains(l, "the cutover of cut is over") ||
		!strings.Contains(l, "the source of cut takes long to shut down, and its final copy reads nothing until it is off: this copy goes on") {
		t.Fatalf("it takes long: %s %q %v", b.State, b.Detail, b.Log)
	}
	m.cutoverFirstTick()
	if b.Stopping != nil {
		t.Fatal("paused again although the source is still on")
	}
	m.srcShuttingOver(cut)
	m.cutoverFirstTick()
	if b.Stopping == nil {
		t.Fatal("the final copy reads its source, and b goes on beside it")
	}
}

// The copy before a cutover (its source keeps running) and another final
// copy do not give way, and a datastore shared with a final copy pauses
// nothing that runs.
func TestWhatDoesNotGiveWay(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 3
	cut, before, cut2 := w.job("cut", "esx01"), w.job("before", "esx01"), w.job("cut2", "esx01")
	same := w.job("same-ds", "esx09") // other host, the same destination datastore ("manual")
	for _, j := range []*Job{cut, cut2} {
		j.State = "synced"
	}
	w.start(before)
	before.ThenCutover = true
	w.start(same)
	if err := m.startPass(cut, true); err != nil {
		t.Fatal(err)
	}
	if err := m.startPass(cut2, true); err != nil {
		t.Fatal(err)
	}
	m.cutoverFirstTick()
	if before.Stopping != nil || cut2.Stopping != nil || cut.Stopping != nil || same.Stopping != nil {
		t.Fatalf("paused: before %v cut2 %v cut %v same-ds %v", before.Stopping, cut2.Stopping, cut.Stopping, same.Stopping)
	}
	// A new copy to the same datastore from another host does not wait for
	// the final copy (release 143 on the lab: every due copy waited 45 s to
	// 4.5 min for unrelated cutovers on the one datastore of the HCI). It
	// keeps the datastore's own count of copies at once (4 run there now).
	late := w.job("late", "esx09")
	w.start(late)
	if l := logOf(late); strings.Contains(l, "gives way") || late.yieldTo != "" || !strings.Contains(l, "datastore manual takes 4 copies at once") {
		t.Fatalf("late: %s %q %v", late.State, late.Detail, late.Log)
	}
}

// The end of a give-way says what the copy does then: "goes on" only when
// it starts; when the host's own line still holds it, that it takes its
// place in that line again, and for what (the lab, release 143: "this copy
// goes on" and then 18 minutes in the host's line).
func TestGiveWayEndSaysTheLine(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Options.CopiesPerHost = 2
	cut, b, c := w.job("cut", "esx01"), w.job("b", "esx01"), w.job("c", "esx01")
	cut.State = "synced"
	if err := m.startPass(cut, true); err != nil {
		t.Fatal(err)
	}
	w.start(b) // gives way although the host has room
	if b.State != "ready" || !strings.Contains(b.Detail, "gives way to the cutover of cut") {
		t.Fatalf("b gives way: %s %q", b.State, b.Detail)
	}
	// The final copy has read its source; meanwhile c took the host's
	// other place (a person's start, say): b's turn is not yet.
	cut.Progress = &transfer.Progress{Phase: "finalizing"}
	w.start(c)
	if c.State != "syncing" {
		t.Fatalf("c: %s %q", c.State, c.Detail)
	}
	m.queueTick()
	l := logOf(b)
	if b.State != "ready" || strings.Contains(l, "this copy goes on") || !strings.Contains(l, "the cutover of cut is over (its final copy has read its source): this copy takes its place in the line again (waits for host esx01, which takes 2 at once") ||
		strings.HasPrefix(b.Detail, "gives way") {
		t.Fatalf("b after the cutover, host full: %s %q\n%v", b.State, b.Detail, b.Log)
	}
}

// The try of one more copy at once that ends without a result does not
// stay as an extra copy while the others still run (the lab, 2026-12-11:
// "ended without a result ... this copy goes on", three copies from a host
// that takes one).
func TestUndecidedTryIsNotAnExtraCopy(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const key = "vmware/esx01"
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	w.start(a)
	w.start(b)
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "syncing" || m.pace[key].probe == nil {
		t.Fatalf("b is the try: %s", b.State)
	}
	// The try ends without a result while a still runs.
	m.paceUndecided(key, m.pace[key], "the copies read too little to tell")
	if b.Stopping == nil || b.pacePaused == "" || !strings.Contains(logOf(b), "ended without a result (the copies read too little to tell); the number at once stays 1") {
		t.Fatalf("b is paused: stopping %v log %v", b.Stopping, b.Log)
	}
	m.passStopped(b, true, "")
	if b.State != "ready" || b.QueuedAt == nil {
		t.Fatalf("b waits its turn: %s", b.State)
	}
	if a.Stopping != nil {
		t.Fatal("the copy that was there first goes on")
	}
}
