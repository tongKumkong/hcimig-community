package manager

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// A PC that goes to sleep while its copy waits its turn keeps its place: the next
// one goes, and its copy starts when it is back. (The lab, 25 December 2026: "the
// copy that waited its turn could not be started", and nothing started it again.)
func TestAPCAsleepInTheLineKeepsItsPlace(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	add := func(id string, os string) *Job {
		m.Nodes["s"+id] = &Node{ID: "s" + id, Kind: "agent", Name: "src" + id, LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "pc" + id, Platform: "windows", OS: os, Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}}
		m.Nodes["r"+id] = &Node{ID: "r" + id, Kind: "receiver", Name: "vm" + id, LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: id, IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		m.Jobs[id] = &Job{ID: id, Name: id, SourceNode: "s" + id, Receiver: "r" + id, State: "ready", Destination: "manual", Path: "auto", Token: "t",
			VM: &dest.VM{ID: id, Name: id}, Spec: &dest.VMSpec{Name: id}}
		return m.Jobs[id]
	}
	m.Options.CopiesPerDatastoreMax = 1
	first, pc, server := add("1", "Windows 11 Pro"), add("2", "Windows 11 Pro"), add("3", "Windows Server 2019 Standard")
	for _, j := range []*Job{first, pc, server} {
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
	}
	if first.State != "syncing" || pc.QueuedAt == nil || server.QueuedAt == nil {
		t.Fatalf("not the case that is meant: %s, %v, %v", first.State, pc.QueuedAt, server.QueuedAt)
	}
	gone := time.Now().Add(-m.silentAfter - time.Minute)
	m.Nodes["s2"].LastSeen = gone
	m.queueTick()
	if pc.QueuedAt == nil || pc.Detail != awayInLine || pc.QueuePos != 1 || !strings.HasPrefix(server.Detail, "waits its turn") || server.QueuePos != 2 {
		t.Fatalf("asleep: in the line %v, place %d: %s; the one behind it, place %d: %s", pc.QueuedAt, pc.QueuePos, pc.Detail, server.QueuePos, server.Detail)
	}
	first.State = "synced"
	if m.queueTick(); server.State != "syncing" || pc.QueuedAt == nil || pc.State != "ready" {
		t.Fatalf("the place is free: the one behind it is %s, the PC's copy %s, in the line %v", server.State, pc.State, pc.QueuedAt)
	}
	m.Nodes["s2"].LastSeen = time.Now()
	if m.queueTick(); pc.QueuedAt == nil || !strings.HasPrefix(pc.Detail, "waits its turn") {
		t.Fatalf("back, and no place is free: %s", pc.Detail)
	}
	m.Nodes["s2"].LastSeen, server.State = gone, "synced"
	pc.queueKey = "" // a new manager
	if m.queueTick(); pc.QueuedAt == nil || pc.State != "ready" || pc.Detail != awayInLine {
		t.Fatalf("away again: %s, %v: %s", pc.State, pc.QueuedAt, pc.Detail)
	}
	m.Nodes["s2"].LastSeen = time.Now()
	if m.queueTick(); pc.State != "syncing" || pc.QueuedAt != nil {
		t.Fatalf("back, and a place is free: %s: %s", pc.State, pc.Detail)
	}
	// A server that does not answer keeps its place as well, and is not said to sleep.
	server.State, first.State = "synced", "synced"
	if err := m.startPass(server, false); err != nil || server.QueuedAt == nil {
		t.Fatalf("%v, %v", err, server.QueuedAt)
	}
	m.Nodes["s3"].LastSeen = gone
	if m.queueTick(); server.QueuedAt == nil || server.Detail != sourceInLine {
		t.Fatalf("a server that is gone: in the line %v: %s", server.QueuedAt, server.Detail)
	}
}

// A PC that goes to sleep in the middle of a copy is waited for, a night or a
// weekend, and the copy goes on when it is back. A server, a cutover and the
// copy right before one keep the few tries of a lost connection.
func TestCopyWaitsForAPCThatIsAsleep(t *testing.T) {
	asleep := func(os string, then bool) (*Manager, *Job, *Node) {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "pc", Platform: "windows", OS: os, Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30}}}}
		m.Nodes["s"] = src
		m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", Spec: &dest.VMSpec{Name: "j1"}}
		m.Jobs["j1"] = j
		err := m.startPass(j, false)
		j.ThenCutover = then
		src.queue = nil
		src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		m.schedulerTick()
		return m, j, src
	}
	due := func(j *Job) { at := time.Now().Add(-time.Second); j.RetryAt = &at }

	m, j, src := asleep("Windows 11 Pro", false)
	waits := func(when string) {
		t.Helper()
		row := m.jobRow(j, m.rowContext())
		if j.State != "failed" || j.RetryWhy != retryWhyAway || j.RetryNo != 1 || !strings.HasPrefix(j.Detail, awayWaits) || strings.Contains(j.Detail, "check that it is on") || row.Turn != "auto" || row.Cause != "retrying:source.away" {
			t.Fatalf("%s: %s, waits for %q, try %d: %s; in the list: %s, %s", when, j.State, j.RetryWhy, j.RetryNo, j.Detail, row.Turn, row.Cause)
		}
	}
	m.mu.Lock()
	waits("asleep")
	due(j)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if waits("the whole night"); j.PassNo != 1 || !j.RetryAt.After(time.Now()) {
		t.Fatalf("a try was spent on a PC that sleeps: pass %d, next at %s", j.PassNo, j.RetryAt)
	}
	src.LastSeen = time.Now()
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if j.State != "failed" || time.Until(*j.RetryAt) > awayGrace {
		t.Fatalf("back again: %s, goes on at %s", j.State, j.RetryAt)
	}
	due(j)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	if j.State != "syncing" || j.PassNo != 2 {
		t.Fatalf("the copy did not go on: %s, pass %d: %s", j.State, j.PassNo, j.Detail)
	}
	src.queue, src.LastSeen = nil, time.Now().Add(-m.silentAfter-time.Second)
	m.mu.Unlock()
	m.schedulerTick()
	m.mu.Lock()
	waits("asleep the next evening too")
	m.mu.Unlock()

	for what, c := range map[string]struct {
		os   string
		then bool
	}{"a server": {"Windows Server 2019 Standard", false}, "the copy before a cutover": {"Windows 11 Pro", true}} {
		m, j, _ := asleep(c.os, c.then)
		m.mu.Lock()
		if j.State != "failed" || j.RetryWhy != "" || j.RetryMax != m.retryMax() {
			t.Errorf("%s: %s, waits for %q, %d tries: %s", what, j.State, j.RetryWhy, j.RetryMax, j.Detail)
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pcAway(j, true) {
		t.Error("a cutover waits for a PC until the next morning")
	}
}

// A PC that goes down in the middle of its copy again and again may be brought down
// by it: after the third time a person decides. One that sleeps, one that is restarted
// now and then while its copy gets on, and one that ended a copy well in between
// are copied on.
func TestAPCThatItsCopyBringsDownIsNotCopiedWithoutEnd(t *testing.T) {
	const gib = 1 << 30
	type round struct {
		slept bool
		ran   time.Duration // how long the copy had run
		done  int64         // and how far it was
	}
	again := func(n int, r round) (out []round) {
		for ; n > 0; n-- {
			out = append(out, r)
		}
		return out
	}
	far := func(ran time.Duration) (out []round) {
		for i := int64(1); i <= 6; i++ {
			out = append(out, round{false, ran, i * 40 * gib})
		}
		return out
	}
	for name, c := range map[string]struct {
		rounds []round
		stops  int // after so many; 0: not
	}{
		"at the same place":                 {again(4, round{false, 2 * time.Hour, 132 * gib}), 3},
		"soon after each start":             {far(10 * time.Minute), 3},
		"it sleeps every night":             {again(6, round{true, time.Hour, 40 * gib}), 0},
		"restarted, and the copy gets on":   {far(3 * time.Hour), 0},
		"twice, then a night's sleep":       {append(append(again(2, round{false, time.Minute, gib}), round{true, time.Hour, gib}), again(2, round{false, time.Minute, gib})...), 0},
		"a person restarts it each time":    {again(5, round{false, time.Minute, gib}), 0},
		"the third one with a slow restart": {append(again(2, round{false, time.Hour, 9 * gib}), round{false, 5 * time.Hour, 9*gib + 5}), 3},
	} {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "pc", Platform: "windows", OS: "Windows 11 Pro", Disks: []inventory.Disk{{Name: "disk0", Size: 256 * gib}}}}
		m.Nodes["s"] = src
		m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", IntervalMin: 60, Spec: &dest.VMSpec{Name: "j1"}}
		m.Jobs["j1"] = j
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		stopped := 0
		for i, r := range c.rounds {
			j.Progress, j.progPass, src.queue = &transfer.Progress{TotalDone: r.done}, j.PassNo, nil
			src.LastSeen = time.Now().Add(-m.silentAfter - time.Second)
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
			if j.State != "failed" || j.RetryWhy != retryWhyAway {
				t.Fatalf("%s, %d: it does not wait: %s, %q", name, i+1, j.State, j.Detail)
			}
			p := &j.Passes[len(j.Passes)-1]
			p.Start, p.Seconds = time.Now().Add(-r.ran-time.Hour), r.ran.Seconds()
			booted := time.Now().Add(-time.Minute)
			src.LastSeen, src.Booted, src.fell = time.Now(), &booted, name != "a person restarts it each time"
			j.NextSync = time.Now().Add(-time.Minute) // the time of its next planned copy went by meanwhile
			if r.slept {
				booted = p.Start.Add(-time.Hour)
			}
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
			if j.RetryAt == nil {
				stopped = i + 1
				break
			}
			at := time.Now().Add(-time.Second)
			j.RetryAt = &at
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
			if j.State != "syncing" {
				t.Fatalf("%s, %d: the copy did not go on: %s, %s", name, i+1, j.State, j.Detail)
			}
		}
		if stopped != c.stops {
			t.Errorf("%s: a person is asked after %d, not %d", name, stopped, c.stops)
		}
		if stopped > 0 {
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
			if j.State != "failed" || !strings.HasPrefix(j.Detail, "the machine was restarted 3 times in a row") || j.PCFell != nil {
				t.Errorf("%s: %s, %+v: %s", name, j.State, j.PCFell, j.Detail)
			}
			if err := m.startPass(j, false); err != nil || j.State != "syncing" {
				t.Errorf("%s: a person starts it: %v, %s", name, err, j.State)
			}
		}
		m.mu.Unlock()
	}
}

// So may a server. One that went down with nobody shutting it down is not brought down by the
// next try, minutes after it is back, and by the one after that, all night. One that is shut down
// and started again, however often, is copied on.
func TestAServerThatItsCopyBringsDownIsNotCopiedWithoutEnd(t *testing.T) {
	for _, c := range []struct {
		name       string
		away       time.Duration // how long it was silent when it is back
		shut, line bool          // it was shut down; its next try waits in a line
		stops      int           // after so many; 0: not
	}{
		{"down for ten minutes", 10 * time.Minute, false, false, 3},
		{"back within two minutes", 80 * time.Second, false, false, 3},
		{"its next try waits its turn", 10 * time.Minute, false, true, 3},
		{"shut down", 10 * time.Minute, true, false, 0},
		{"shut down, and back soon", 80 * time.Second, true, false, 0},
	} {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Secret: "a", JobID: "j1", wake: make(chan struct{}, 1),
			Machine: &inventory.Machine{Hostname: "db", Platform: "linux", OS: "Ubuntu 22.04", Disks: []inventory.Disk{{Name: "sda", Size: 256 << 30}}}}
		m.Nodes["s"] = src
		m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now().Add(time.Hour), Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t", IntervalMin: 60, Spec: &dest.VMSpec{Name: "j1"}}
		m.Jobs["j1"] = j
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		tick := func() {
			m.mu.Unlock()
			m.schedulerTick()
			m.mu.Lock()
		}
		stopped := 0
		for i := 1; i <= 5 && stopped == 0; i++ {
			j.Progress, j.progPass, src.queue, src.given = &transfer.Progress{TotalDone: 5 << 30}, j.PassNo, nil, nil
			j.Passes[len(j.Passes)-1].Start = time.Now().Add(-time.Hour)
			src.LastSeen, src.cutAt = time.Now().Add(-c.away), time.Time{}
			if c.shut {
				src.cutAt = src.LastSeen.Add(time.Second) // its call for work was cut
			}
			tick()
			m.mu.Unlock()
			_, err := m.register(&RegisterReq{ID: "s", Secret: src.Secret, Kind: "agent", Name: "src", Up: 20}, "192.0.2.4")
			m.mu.Lock()
			if err != nil || j.State != "failed" || j.RetryAt == nil {
				t.Fatalf("%s, %d: not the case that is meant: %v, %s: %s", c.name, i, err, j.State, j.Detail)
			}
			at := time.Now().Add(-time.Second)
			if j.RetryAt = &at; c.line {
				j.QueuedAt, j.RetryAt = &at, nil
			}
			if tick(); j.State == "failed" && j.RetryAt == nil && !copyStands(j) {
				stopped = i
			} else if j.State != "syncing" {
				t.Fatalf("%s, %d: the copy did not go on: %s: %s", c.name, i, j.State, j.Detail)
			}
		}
		if stopped != c.stops {
			t.Errorf("%s: a person is asked after %d, not %d", c.name, stopped, c.stops)
		}
		if stopped > 0 {
			if tick(); j.State != "failed" || !strings.HasPrefix(j.Detail, "the machine was restarted 3 times in a row") || !j.NextSync.IsZero() {
				t.Errorf("%s: %s, next copy %v: %s", c.name, j.State, j.NextSync, j.Detail)
			}
			m.mu.Unlock()
			err := m.Action("j1", "sync", "")
			m.mu.Lock()
			if err != nil || j.State != "syncing" {
				t.Errorf("%s: a person starts it: %v, %s: %s", c.name, err, j.State, j.Detail)
			}
		}
		m.mu.Unlock()
	}
}

// The agent of a PC is told while a copy of it is to begin by itself, or the PC would be
// asleep when its turn comes; no server's agent, and not when a person has to do something.
func TestAPCIsKeptAwakeForACopyToCome(t *testing.T) {
	quickPolls(t)
	m, _ := collectorManager(t, t.TempDir())
	pc := &Node{ID: "pc", Kind: "agent", Name: "pc", LastSeen: time.Now(), Secret: "s1", JobID: "j", wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "pc", Platform: "windows", OS: "Windows 11 Pro"}}
	j := &Job{ID: "j", Name: "pc", SourceNode: "pc", State: "ready", Destination: "hci-a"}
	m.mu.Lock()
	m.Nodes["pc"], m.Jobs["j"] = pc, j
	m.Dests["hci-a"] = &Destination{Driver: "hci"}
	m.mu.Unlock()
	h := m.Handler()
	now := time.Now()
	for _, c := range []struct {
		name string
		is   func()
		want bool
	}{
		{"nothing is asked for", func() {}, false},
		{"its new VM is made first", func() { j.State, j.AutoStart = "new", true }, true},
		{"its new VM starts", func() { j.State, j.AutoStart = "provisioned", true }, true},
		{"its new VM could not be made", func() { j.State, j.AutoStart = "failed", true }, false},
		{"it waits its turn", func() { j.QueuedAt = &now }, true},
		{"paused in the line", func() { j.QueuedAt, j.Paused = &now, true }, false},
		{"it is tried again", func() { j.State, j.RetryAt = "failed", &now }, true},
		{"it was copied", func() { j.State, j.AutoStart = "synced", true }, false},
		{"a server", func() { j.QueuedAt, pc.Machine.OS = &now, "Windows Server 2022 Standard" }, false},
	} {
		m.mu.Lock()
		j.State, j.AutoStart, j.QueuedAt, j.RetryAt, j.Paused = "ready", false, nil, nil, false
		c.is()
		m.mu.Unlock()
		q := httptest.NewRequest("POST", "https://192.0.2.1/api/node/poll", strings.NewReader(`{"order":""}`))
		q.Header.Set("X-Hcimig-Node", "pc:s1")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		var out struct{ Awake bool }
		if json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || out.Awake != c.want {
			t.Errorf("%s: awake %v (%d %s), want %v", c.name, out.Awake, w.Code, w.Body, c.want)
		}
	}
}
