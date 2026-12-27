package manager

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// Copies from one platform host take turns: the second machine of a host
// waits and starts by itself when the first is done; a machine of another
// host, or one whose source names no host, starts at once; a cutover never
// waits; the number at once can be raised in Settings.
func TestCopiesFromOneHostTakeTurns(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	job := func(id, host string) *Job {
		m.Nodes["s-"+id] = &Node{ID: "s-" + id, Kind: "agent", Name: id, LastSeen: time.Now(), wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Platform: "vmware", Host: host, Hostname: id}}
		m.Nodes["r-"+id] = &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: time.Now(), IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: id, Name: id, SourceNode: "s-" + id, Receiver: "r-" + id, State: "ready", Destination: "manual", Path: "auto", Token: "t",
			VM: &dest.VM{Name: id}, Spec: &dest.VMSpec{Name: id}}
		m.Jobs[id] = j
		return j
	}
	a, b, c, d := job("a", "esx01"), job("b", "esx01"), job("c", "esx02"), job("d", "")
	e := job("e", "esx01")
	start := func(j *Job) {
		t.Helper()
		if err := m.startPass(j, false); err != nil {
			t.Fatalf("%s: %v", j.ID, err)
		}
	}
	start(a)
	start(b)
	start(c)
	start(d)
	if a.State != "syncing" || c.State != "syncing" || d.State != "syncing" {
		t.Fatalf("a, c and d copy at once: %s %s %s", a.State, c.State, d.State)
	}
	if b.State != "ready" || b.QueuedAt == nil || b.QueuedBehind != "a" || b.PassNo != 0 {
		t.Fatalf("b waits its turn behind a: state %s queued %v behind %q pass %d", b.State, b.QueuedAt, b.QueuedBehind, b.PassNo)
	}
	if !strings.Contains(strings.Join(b.Log, "\n"), "waits its turn") {
		t.Fatalf("the record says why: %v", b.Log)
	}
	// The answer of the order says that it waits, where and for what.
	place := func(id string) string {
		m.mu.Unlock()
		defer m.mu.Lock()
		out := map[string]interface{}{}
		m.sayInLine(id, out)
		return fmt.Sprint(out)
	}
	if got := place("b"); got != "map[queue_for:host esx01 queue_len:1 queue_pos:1 queued:true]" {
		t.Fatalf("the answer for b: %s", got)
	}
	if got := place("a"); got != "map[]" {
		t.Fatalf("a copies: %s", got)
	}
	// Asked again while waiting: still one entry, the same place in the line.
	at := *b.QueuedAt
	start(b)
	if !b.QueuedAt.Equal(at) {
		t.Fatal("asking again must not move it back in the line")
	}
	m.queueTick()
	if b.State != "ready" {
		t.Fatal("b must not start while a copies")
	}
	// A cutover of another machine of the host does not wait.
	e.State = "synced"
	if err := m.startPass(e, true); err != nil || e.State != "cutover" || e.QueuedAt != nil {
		t.Fatalf("a cutover never waits: %v %s", err, e.State)
	}
	// a and e finish: b's turn comes by itself.
	m.passDone(a, &transfer.SendResult{}, "")
	m.queueTick()
	if b.State != "ready" {
		t.Fatalf("e still reads from the host: b waits (%s)", b.State)
	}
	e.State = "done"
	m.queueTick()
	if b.State != "syncing" || b.QueuedAt != nil || b.QueuedBehind != "" {
		t.Fatalf("b starts when the host is free: %s %v", b.State, b.QueuedAt)
	}
	// Two at once when Settings says so.
	m.passDone(b, &transfer.SendResult{}, "")
	m.passDone(c, &transfer.SendResult{}, "")
	m.Options.CopiesPerHost = 2
	a.State, b.State = "synced", "synced"
	start(a)
	start(b)
	if a.State != "syncing" || b.State != "syncing" {
		t.Fatalf("two at once: %s %s", a.State, b.State)
	}
	// Each reader is told how many read from its host, for its part of the
	// host's memory for readers; a final copy, and a source whose host is not
	// known, are not.
	copies := func(j *Job) int {
		q := m.Nodes[j.SourceNode].queue
		for i := len(q) - 1; i >= 0; i-- {
			if q[i].Cmd == "sync" {
				return q[i].HostCopies
			}
		}
		t.Fatalf("%s was sent no order to copy", j.ID)
		return 0
	}
	if copies(a) != 1 || copies(b) != 2 || copies(c) != 1 || copies(d) != 0 || copies(e) != 0 {
		t.Fatalf("copies from the host said with the order: a %d b %d c %d d %d e %d", copies(a), copies(b), copies(c), copies(d), copies(e))
	}
	// One whose source went away keeps its place, and starts when it is back.
	f := job("f", "esx01")
	start(f)
	if f.QueuedAt == nil {
		t.Fatal("f waits behind two")
	}
	m.Nodes["s-f"].LastSeen = time.Now().Add(-time.Hour)
	m.passDone(a, &transfer.SendResult{}, "")
	m.queueTick()
	if f.QueuedAt == nil || f.State != "ready" || f.Detail != sourceInLine {
		t.Fatalf("f keeps its place and says for what it waits: %v %s %q", f.QueuedAt, f.State, f.Detail)
	}
	m.Nodes["s-f"].LastSeen = time.Now()
	if m.queueTick(); f.State != "syncing" || f.QueuedAt != nil {
		t.Fatalf("its source is back: %s, waits since %v: %s", f.State, f.QueuedAt, f.Detail)
	}
}

// Copies of what changed are over in minutes and go before first copies, which take
// hours: by the time alone a machine that was copied waited behind a whole wave of new
// ones. The first copies keep half of the places, and where only one copy runs at a time
// one of them begins after an hour.
func TestCopiesOfWhatChangedGoBeforeFirstCopies(t *testing.T) {
	w := newPaceWorld(t)
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	jobs := map[string]*Job{}
	order := func(names ...string) { // u...: was copied before
		t.Helper()
		for _, id := range names {
			j := jobs[id]
			if j == nil {
				if j = w.job(id, "esx01"); id[0] == 'u' {
					j.Passes = []Pass{{OK: true}}
				}
				jobs[id] = j
			}
			w.start(j)
		}
		m.queueTick()
	}
	over := func(id string) {
		jobs[id].State = "synced"
		jobs[id].Passes = append(jobs[id].Passes, Pass{OK: true})
		m.queueTick()
	}
	want := func(when, runs, line string) {
		t.Helper()
		var r []string
		l := make([]string, len(m.Jobs))
		for id, j := range m.Jobs {
			if j.State == "syncing" {
				r = append(r, id)
			}
			if j.QueuedAt == nil || j.Paused {
				continue
			}
			l[j.QueuePos-1] = id
			out := map[string]interface{}{}
			m.mu.Unlock()
			m.sayInLine(id, out)
			m.mu.Lock()
			if out["queue_pos"] != j.QueuePos || out["queue_len"] != j.QueueLen {
				t.Errorf("%s: %s is told %v of %v, and stands at %d of %d", when, id, out["queue_pos"], out["queue_len"], j.QueuePos, j.QueueLen)
			}
		}
		sort.Strings(r)
		if got := strings.Join(r, " "); got != runs {
			t.Fatalf("%s: %s run, want %s", when, got, runs)
		}
		if got := strings.TrimSpace(strings.Join(l, " ")); got != line {
			t.Fatalf("%s: the line is %s, want %s", when, got, line)
		}
	}
	m.Options.CopiesPerHost = 1
	order("a", "b", "c", "u1", "u2")
	want("one at a time", "a", "u1 u2 b c")
	over("a")
	over("u1")
	w.now = w.now.Add(passedMost - time.Minute)
	order("u1")
	want("less than an hour", "u2", "u1 b c")
	w.now = w.now.Add(2 * time.Minute)
	m.queueTick()
	want("after an hour", "u2", "b u1 c")
	over("u2")
	order("u2")
	want("its turn came", "b", "u1 u2 c")
	jobs["u1"].RehashNext = true // one that compares everything takes hours too
	m.queueTick()
	want("compares everything", "b", "u2 c u1")
	for _, id := range []string{"b", "u2", "c", "u1"} {
		over(id)
	}
	want("empty", "", "")

	jobs = map[string]*Job{}
	m.Options.CopiesPerHost = 4
	order("d", "e", "f", "g", "h", "i", "u3", "u4")
	want("four at a time", "d e f g", "u3 u4 h i")
	over("d")
	over("e")
	order("u5")
	want("half of them are first copies", "f g u3 u4", "u5 h i")
	jobs["h"].Paused = true // it does not count
	over("f")
	want("fewer than half", "g i u3 u4", "u5")
	jobs["h"].Paused = false
	over("u3")
	want("half again", "g i u4 u5", "h")
	w.now = w.now.Add(2 * passedMost)
	order("u3")
	want("half is theirs, and no more after an hour", "g i u4 u5", "u3 h")

	// One that waited for something else, which is over, takes no place before those that
	// waited longer for it.
	for _, id := range []string{"g", "i", "u4", "u5", "h", "u3"} {
		over(id)
	}
	jobs = map[string]*Job{}
	order("j", "k", "l", "m", "n", "o", "p", "u6")
	jobs["p"].queueKey = "@limit:1 vc-a"
	over("j")
	want("the short one first", "k l m u6", "n o p")
	jobs["p"].queueKey = "@limit:1 vc-a"
	over("k")
	want("then the one that waited longest", "l m n u6", "o p")
}
