package manager

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"hcimig/internal/transfer"
)

// Live updates for the web console: GET /api/events is a Server-Sent Events
// stream that says "changed" whenever the state the console shows changes,
// plus a heartbeat so the page can tell a quiet manager from a dead one.
// The page then fetches /api/state as usual; the stream carries no data.
//
// One watcher goroutine runs while at least one console is connected. It
// compares the state with what it was once a second (and right after any
// change made through the admin API), so no code that changes state has to
// remember to announce it.

var (
	eventsCheckEvery = time.Second
	heartbeatEvery   = 15 * time.Second
)

type eventHub struct {
	mu      sync.Mutex
	subs    map[chan struct{}]bool
	poke    chan struct{}
	running bool
}

func (m *Manager) subscribe() chan struct{} {
	h := &m.events
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs == nil {
		h.subs = map[chan struct{}]bool{}
		h.poke = make(chan struct{}, 1)
	}
	h.subs[ch] = true
	if !h.running {
		h.running = true
		go m.watchState()
	}
	return ch
}

func (m *Manager) unsubscribe(ch chan struct{}) {
	m.events.mu.Lock()
	delete(m.events.subs, ch)
	m.events.mu.Unlock()
}

// nudge makes the watcher look now instead of at its next tick.
func (m *Manager) nudge() {
	m.events.mu.Lock()
	p := m.events.poke
	m.events.mu.Unlock()
	if p != nil {
		select {
		case p <- struct{}{}:
		default:
		}
	}
}

func (m *Manager) watchState() {
	t := time.NewTicker(eventsCheckEvery)
	defer t.Stop()
	m.events.mu.Lock()
	poke := m.events.poke
	m.events.mu.Unlock()
	w := newStateLook()
	m.changedSince(w)
	for {
		select {
		case <-t.C:
		case <-poke:
		}
		m.events.mu.Lock()
		if len(m.events.subs) == 0 {
			m.events.running = false
			m.events.mu.Unlock()
			return
		}
		m.events.mu.Unlock()
		began := time.Now()
		changed := m.changedSince(w)
		took := time.Since(began)
		if changed {
			m.events.mu.Lock()
			for ch := range m.events.subs {
				select {
				case ch <- struct{}{}:
				default: // that console has an event pending already
				}
			}
			m.events.mu.Unlock()
		}
		time.Sleep(4 * took) // at a large site, changed by many orders, it does not look all the time
	}
}

// stateLook is what the console shows, as the watcher last saw it: what changes of a job or
// a node after it was made, and the connections and destinations encoded. It is compared
// piece by piece: the whole of it encoded once a second held the lock for 0.8 s at 20,000
// machines, and every agent and every order waited for that, for as long as a page was open.
type stateLook struct {
	jobs  map[string]jobLook
	nodes map[string]nodeLook
	rest  map[string][32]byte
}

type jobLook struct {
	state, detail, lastLog, receiver, dest string
	logs, passes, interval                 int
	pass                                   Pass // the last one
	progress                               transfer.Progress
	link                                   transfer.LinkUse // what progress points to
	next                                   int64
	vm                                     string
	shutting                               int64 // the minute, while its source shuts down: the page counts them
}

type nodeLook struct {
	name, job, ips string
	online         bool
	seen           int64
}

func newStateLook() *stateLook {
	return &stateLook{map[string]jobLook{}, map[string]nodeLook{}, map[string][32]byte{}}
}

// otherNow puts v in the place of what was known of id, and says whether it is different.
func otherNow[T comparable](all map[string]T, id string, v T) bool {
	was, had := all[id]
	all[id] = v
	return !had || was != v
}

// dropGone drops what is not among ids any more, and says whether there was any.
func dropGone[T any](all map[string]T, ids []string) bool {
	if len(all) <= len(ids) {
		return false
	}
	there := make(map[string]bool, len(ids))
	for _, id := range ids {
		there[id] = true
	}
	for id := range all {
		if !there[id] {
			delete(all, id)
		}
	}
	return true
}

// changedSince brings w up to date and says whether anything of it is different. The lock is
// held for some machines, or for one connection, at a time.
func (m *Manager) changedSince(w *stateLook) (changed bool) {
	m.mu.Lock()
	jobs := make([]string, 0, len(m.Jobs))
	for id := range m.Jobs {
		jobs = append(jobs, id)
	}
	nodes := make([]string, 0, len(m.Nodes))
	for id := range m.Nodes {
		nodes = append(nodes, id)
	}
	var rest []string
	for name := range m.Conns {
		rest = append(rest, "c "+name)
	}
	for name := range m.Dests {
		rest = append(rest, "d "+name)
	}
	m.mu.Unlock()
	each := func(ids []string, atOnce int, look func(id string) bool) {
		for len(ids) > 0 {
			if atOnce > len(ids) {
				atOnce = len(ids)
			}
			m.mu.Lock()
			for _, id := range ids[:atOnce] {
				changed = look(id) || changed
			}
			m.mu.Unlock()
			ids = ids[atOnce:]
		}
	}
	each(jobs, machineChunk, func(id string) bool {
		j := m.Jobs[id]
		return j != nil && otherNow(w.jobs, id, m.lookOfJob(j))
	})
	each(nodes, machineChunk, func(id string) bool {
		n := m.Nodes[id]
		if n == nil {
			return false
		}
		// When it was last heard only for one that is offline (where the
		// console says it, and where it stands still). An online node polls
		// every 20 s: with its moment in the look, or its minute, an idle
		// fleet changed it every second or two, and every open console
		// read and drew everything again.
		l := nodeLook{name: n.Name, job: n.JobID, ips: strings.Join(n.IPs, " "), online: n.online()}
		if !l.online {
			l.seen = n.LastSeen.UnixNano()
		}
		return otherNow(w.nodes, id, l)
	})
	each(rest, 1, func(id string) bool {
		var v interface{}
		if c := m.Conns[id[2:]]; id[0] == 'c' && c != nil {
			cv := m.connViewOf(c)
			for _, reader := range []string{"collector", "host"} { // a node as well
				if r, _ := cv[reader].(map[string]interface{}); r["online"] == true {
					delete(r, "last_seen")
				}
			}
			v = cv
		} else if d := m.Dests[id[2:]]; id[0] == 'd' && d != nil {
			v = d
		} else {
			return false
		}
		b, _ := json.Marshal(v) // under the lock: both are live
		return otherNow(w.rest, id, sha256.Sum256(b))
	})
	for _, gone := range []bool{dropGone(w.jobs, jobs), dropGone(w.nodes, nodes), dropGone(w.rest, rest)} {
		changed = changed || gone
	}
	return changed
}

// lookOfJob: m.mu held.
func (m *Manager) lookOfJob(j *Job) jobLook {
	l := jobLook{state: j.State, detail: j.Detail, receiver: j.Receiver, dest: j.Destination, logs: j.logN, passes: len(j.Passes), interval: j.IntervalMin}
	if t := m.nextSyncOf(j); t != nil {
		l.next = t.UnixNano()
	}
	if len(j.Log) > 0 {
		l.lastLog = j.Log[len(j.Log)-1]
	}
	if len(j.Passes) > 0 {
		l.pass = j.Passes[len(j.Passes)-1]
	}
	if j.Progress != nil {
		l.progress = *j.Progress
		if l.progress.Link != nil {
			l.link, l.progress.Link = *l.progress.Link, nil
		}
	}
	if j.VM != nil {
		b, _ := json.Marshal(j.VM)
		l.vm = string(b)
	}
	if j.SrcShutting != nil {
		l.shutting = time.Now().Unix() / 60
	}
	return l
}

// hEvents: GET /api/events (admin). Event "changed" on connect and on every
// change, "heartbeat" every heartbeatEvery.
func (m *Manager) hEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, 500, errors.New("streaming is not supported here"))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	ch := m.subscribe()
	defer m.unsubscribe(ch)
	send := func(event string) bool {
		_, err := fmt.Fprintf(w, "event: %s\ndata: {\"t\":%d}\n\n", event, time.Now().UnixMilli())
		fl.Flush()
		return err == nil
	}
	if _, err := fmt.Fprint(w, "retry: 3000\n\n"); err != nil || !send("changed") {
		return
	}
	hb := time.NewTicker(heartbeatEvery)
	defer hb.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !send("changed") {
				return
			}
		case <-hb.C:
			// Signed out (or the password changed, or the account was
			// disabled) since the stream opened. whoami, not isAdmin: a
			// named account's stream closed at the first heartbeat
			// (round 10).
			if m.whoami(r) == nil {
				return
			}
			if !send("heartbeat") {
				return
			}
		}
	}
}
