package manager

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Live updates for the web console: GET /api/events is a Server-Sent Events
// stream that says "changed" whenever the state the console shows changes,
// plus a heartbeat so the page can tell a quiet manager from a dead one.
// The page then fetches /api/state as usual; the stream carries no data.
//
// One watcher goroutine runs while at least one console is connected. It
// compares a fingerprint of the state once a second (and right after any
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
	last := m.stateSum()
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
		sum := m.stateSum()
		if sum == last {
			continue
		}
		last = sum
		m.events.mu.Lock()
		for ch := range m.events.subs {
			select {
			case ch <- struct{}{}:
			default: // that console has an event pending already
			}
		}
		m.events.mu.Unlock()
	}
}

// stateSum is a fingerprint of what the console shows. It is cheaper than
// encoding the whole view (job logs can be long) and covers every field that
// changes after a job is created.
func (m *Manager) stateSum() [32]byte {
	type jobSum struct {
		ID, State, Detail, LastLog, Receiver, Dest string
		Logs, Passes, Interval                     int
		LastPass                                   *Pass
		Progress                                   interface{}
		Next                                       time.Time
		VM                                         interface{}
	}
	type nodeSum struct {
		ID, Name, Job string
		Online        bool
		Seen          time.Time
		IPs           []string
	}
	var js []jobSum
	var ns []nodeSum
	var ds []*Destination
	m.mu.Lock()
	for _, j := range m.Jobs {
		s := jobSum{ID: j.ID, State: j.State, Detail: j.Detail, Receiver: j.Receiver, Dest: j.Destination,
			Logs: j.logN, Passes: len(j.Passes), Interval: j.IntervalMin, Next: j.NextSync, VM: j.VM}
		if len(j.Log) > 0 {
			s.LastLog = j.Log[len(j.Log)-1]
		}
		if len(j.Passes) > 0 {
			p := j.Passes[len(j.Passes)-1]
			s.LastPass = &p
		}
		if j.Progress != nil {
			p := *j.Progress
			s.Progress = p
		}
		js = append(js, s)
	}
	for _, n := range m.Nodes {
		// When it was last heard only for one that is offline (where the
		// console says it, and where it stands still). An online node polls
		// every 20 s: with its moment in the sum, or its minute, an idle
		// fleet changed the sum every second or two, and every open console
		// read and drew everything again.
		s := nodeSum{ID: n.ID, Name: n.Name, Job: n.JobID, Online: n.online(), IPs: n.IPs}
		if !s.Online {
			s.Seen = n.LastSeen
		}
		ns = append(ns, s)
	}
	for _, d := range m.Dests {
		ds = append(ds, d)
	}
	conns := m.connView()
	// Map order is random; sort so that equal state gives an equal sum.
	// Encoded under the lock: the destinations and connections are live.
	sort.Slice(js, func(a, b int) bool { return js[a].ID < js[b].ID })
	sort.Slice(ns, func(a, b int) bool { return ns[a].ID < ns[b].ID })
	sort.Slice(ds, func(a, b int) bool { return ds[a].Name < ds[b].Name })
	b, _ := json.Marshal([]interface{}{js, ns, ds, conns})
	m.mu.Unlock()
	return sha256.Sum256(b)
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
