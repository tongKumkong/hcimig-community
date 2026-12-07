package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// paceWorld is a manager with machines on one host and a clock the test
// moves.
type paceWorld struct {
	t   *testing.T
	m   *Manager
	now time.Time
}

func newPaceWorld(t *testing.T) *paceWorld {
	m, _ := collectorManager(t, t.TempDir())
	w := &paceWorld{t: t, m: m, now: time.Now()}
	m.mu.Lock()
	m.now = func() time.Time { return w.now }
	m.mu.Unlock()
	return w
}

func (w *paceWorld) job(id, host string) *Job {
	m := w.m
	m.Nodes["s-"+id] = &Node{ID: "s-" + id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Platform: "vmware", Host: host, Hostname: id}}
	m.Nodes["r-"+id] = &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	j := &Job{ID: id, Name: id, SourceNode: "s-" + id, Receiver: "r-" + id, State: "ready", Destination: "manual", Path: "auto", Token: "t",
		VM: &dest.VM{Name: id}, Spec: &dest.VMSpec{Name: id}}
	m.Jobs[id] = j
	return j
}

func (w *paceWorld) start(j *Job) {
	w.t.Helper()
	if err := w.m.startPass(j, false); err != nil {
		w.t.Fatalf("%s: %v", j.ID, err)
	}
}

// measure lets the copies running from the host read for one window: each
// at mbps megabytes a second, the host taking cost ms per MiB.
func (w *paceWorld) measure(key string, mbps, cost float64) {
	m := w.m
	m.paceTick() // notices other copies than before
	w.now = w.now.Add(paceSettle)
	m.paceTick() // the window starts
	hp := m.pace[key]
	w.now = w.now.Add(paceWindow)
	secs := w.now.Sub(hp.baseAt).Seconds()
	for _, j := range m.Jobs {
		if (j.State == "syncing" || j.State == "cutover") && turnKey(m.Nodes[j.SourceNode]) == key {
			b := int64(mbps * 1e6 * secs)
			j.paceBytes += b
			j.paceMS += int64(cost * float64(b) / (1 << 20))
		}
	}
	m.paceTick()
}

func logOf(j *Job) string { return strings.Join(j.Log, "\n") }

// A host that takes more than one copy is found: one more is tried when a
// machine waits, it stays when the host delivers more without answering
// slower, and the try that does not stay is paused and waits its turn.
func TestCopiesAtOnceAreFoundPerHost(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const key = "vmware/esx01"
	a, b, c, d := w.job("a", "esx01"), w.job("b", "esx01"), w.job("c", "esx01"), w.job("d", "esx01")
	w.start(a)
	w.start(b)
	if b.State != "ready" || b.QueuedAt == nil {
		t.Fatalf("nothing is measured yet: b waits (%s)", b.State)
	}
	// Not before the running copy is measured.
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("a try needs a measurement first")
	}
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "syncing" || !strings.Contains(logOf(b), "one more copy at once is tried on host esx01") {
		t.Fatalf("b starts as a try: %s %v", b.State, b.Log)
	}
	if m.hostLimit(key) != 1 {
		t.Fatal("the number changes only when the try stays")
	}
	// Two together read twice as much and the host answers as before: two stays.
	w.measure(key, 50, 11)
	if m.hostLimit(key) != 2 || !strings.Contains(logOf(b), "takes 2 copies at once") {
		t.Fatalf("limit %d, log %v", m.hostLimit(key), b.Log)
	}
	v := m.paceView()
	if len(v) != 1 || v[0]["host"] != "esx01" || v[0]["at_once"] != 2 || v[0]["last"].(*paceNote).Kind != "kept" {
		t.Fatalf("view: %v", v)
	}
	// The next try is not at once.
	w.start(c)
	if c.State != "ready" {
		t.Fatal("c must wait: the last step up was just now")
	}
	w.now = w.now.Add(paceAgain)
	m.queueTick()
	if c.State != "syncing" {
		t.Fatalf("c is the try with three: %s", c.State)
	}
	// Three deliver hardly more in total and the host takes three times as
	// long per MiB: back to two, and c is paused.
	w.measure(key, 36, 33)
	if m.hostLimit(key) != 2 || c.Stopping == nil || c.pacePaused == "" {
		t.Fatalf("limit %d stopping %v paused %q", m.hostLimit(key), c.Stopping, c.pacePaused)
	}
	if !strings.Contains(logOf(c), "paused by the manager (with 3 copies at once host esx01 delivered") {
		t.Fatalf("the record says who stopped it and why: %v", c.Log)
	}
	m.passStopped(c, true, "") // the source confirms
	p := c.Passes[len(c.Passes)-1]
	if c.State != "ready" || c.QueuedAt == nil || c.QueuedBehind == "" || !p.Paused || !p.Stopped || p.Error != PausedByManager || !strings.Contains(c.Detail, "waits its turn") {
		t.Fatalf("c is back in the line: state %s queued %v behind %q pass %+v detail %q", c.State, c.QueuedAt, c.QueuedBehind, p, c.Detail)
	}
	if n := m.pace[key].note; n.Kind != "back" || n.N != 2 || n.Tried != 3 {
		t.Fatalf("note: %+v", n)
	}
	// No new try for a while; then one may come again.
	w.measure(key, 50, 11)
	m.queueTick()
	if c.State != "ready" {
		t.Fatal("c must wait: a try was just taken back")
	}
	w.now = w.now.Add(paceBackoff)
	w.measure(key, 50, 11)
	m.queueTick()
	if c.State != "syncing" {
		t.Fatalf("after the wait c is tried again: %s", c.State)
	}
	// This time more in total, but the host answers twice as slow: that is
	// the sign of getting in production's way. Back, and the wait doubles.
	w.measure(key, 45, 22)
	if m.hostLimit(key) != 2 || c.Stopping == nil || m.pace[key].backoff != 2*paceBackoff {
		t.Fatalf("limit %d stopping %v backoff %s", m.hostLimit(key), c.Stopping, m.pace[key].backoff)
	}
	m.passStopped(c, true, "")
	// The host gets busy with its own work: three measurements in a row at
	// more than twice the time per MiB, and new copies wait at one fewer.
	// The copies that run go on.
	for i := 0; i < paceGuardN; i++ {
		if m.hostLimit(key) != 2 {
			t.Fatalf("one fewer only after %d measurements, not %d", paceGuardN, i)
		}
		w.measure(key, 20, 30)
	}
	if m.hostLimit(key) != 1 || a.State != "syncing" || b.State != "syncing" || a.Stopping != nil || m.pace[key].note.Kind != "guard" {
		t.Fatalf("limit %d a=%s b=%s note %+v", m.hostLimit(key), a.State, b.State, m.pace[key].note)
	}
	_ = d
}

// What keeps a try from starting: a fixed number in Settings, the ceiling,
// a cutover on that host, copies that do not say what they read.
func TestNoTryWhere(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const key = "vmware/esx01"
	a, b := w.job("a", "esx01"), w.job("b", "esx01")
	w.start(a)
	w.start(b)
	// A reader of an older build does not say what it read: nothing is measured.
	m.paceTick()
	w.now = w.now.Add(paceSettle)
	m.paceTick()
	w.now = w.now.Add(paceWindow)
	m.paceTick()
	m.queueTick()
	if b.State != "ready" || m.pace[key].last != nil {
		t.Fatal("no measurement, no try")
	}
	// A fixed number: never a try.
	w.measure(key, 50, 10)
	m.Options.CopiesPerHost = 1
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("a fixed number is kept")
	}
	// The ceiling.
	m.Options.CopiesPerHost, m.Options.CopiesPerHostMax = 0, 1
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("not beyond the most the manager may go to")
	}
	// Next to a cutover: no try.
	m.Options.CopiesPerHostMax = 0
	a.State = "cutover"
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("never a try next to a cutover")
	}
	a.State = "syncing"
	w.measure(key, 50, 10)
	m.queueTick()
	if b.State != "syncing" {
		t.Fatalf("and now the try: %s", b.State)
	}
	// The other copy ends during the try: no result, nothing changes, b goes on.
	a.State = "synced"
	m.paceTick()
	if m.pace[key].probe != nil || m.hostLimit(key) != 1 || b.State != "syncing" || !strings.Contains(logOf(b), "ended without a result") {
		t.Fatalf("probe %v limit %d b=%s log %v", m.pace[key].probe, m.hostLimit(key), b.State, b.Log)
	}
}

// The copy's own counters start again at each disk and each pass; the
// job's totals only grow.
func TestPaceFeed(t *testing.T) {
	j := &Job{paceDisk: -1}
	for _, p := range []transfer.Progress{
		{Disk: 0, ReadBytes: 100, ReadMS: 10}, {Disk: 0, ReadBytes: 300, ReadMS: 25},
		{Disk: 1, ReadBytes: 50, ReadMS: 5}, {Disk: 1, ReadBytes: 90, ReadMS: 9},
		{Disk: 1, ReadBytes: 20, ReadMS: 2}, // the next pass, same disk number
		{Disk: 1, ReadMS: 7},                // an older reader: no bytes, nothing added
	} {
		p := p
		j.paceFeed(&p)
	}
	if j.paceBytes != 300+90+20 || j.paceMS != 25+9+2 {
		t.Fatalf("bytes %d ms %d", j.paceBytes, j.paceMS)
	}
}
