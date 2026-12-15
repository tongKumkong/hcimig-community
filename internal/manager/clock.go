package manager

// Clocks. The manager's clock is the reference: nothing a node does is
// judged by the node's own clock (codes, tokens, retries and pass numbers
// are the manager's; nodes pin the manager's certificate by its
// fingerprint, so its dates are not checked). Every answer of the node API
// carries the manager's time (X-Hcimig-Now); a node measures how far its
// clock is off on its short calls and says it in its poll (Node.ClockOffMS).
// The trail shows node events on the manager's clock (Event.Skew; the
// node's own time stays in "t"). hcimig's own appliances (the boot image,
// the collector) set their clock from it; an agent in a running source
// only measures it: the source's clock is the customer's.

import (
	"fmt"
	"net/http"
	"time"

	"hcimig/internal/trace"
)

// NowHeader carries the manager's time on every answer.
const NowHeader = "X-Hcimig-Now"

func withNow(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(NowHeader, time.Now().UTC().Format(time.RFC3339Nano))
		h.ServeHTTP(w, r)
	})
}

// noteClock keeps what a node measured.
func (m *Manager) noteClock(id, secret string, off time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		return
	}
	now := time.Now()
	n.ClockAt = &now
	m.clockSeen(n, off)
}

// clockSeen records a node's offset (positive: its clock is behind) and
// warns once when it is clockWarnAfter or more, again after it was right
// for a while. m.mu held.
func (m *Manager) clockSeen(n *Node, off time.Duration) {
	n.ClockOffMS = off.Milliseconds()
	abs := off
	if abs < 0 {
		abs = -abs
	}
	switch {
	case abs >= clockWarnAfter && !n.clockWarned:
		n.clockWarned = true
	case abs < clockWarnAfter/2:
		n.clockWarned = false
		return
	default:
		return
	}
	way := "behind"
	if off < 0 {
		way = "ahead of"
	}
	what := "Set its time right (NTP) if anything on it depends on the time: snapshot names, certificates, the guest's own logs. hcimig does not change the clock of a source"
	if n.Kind == "receiver" || n.Kind == "collector" {
		what = "hcimig sets this appliance's clock from the manager's by itself; if this stays, look at the trail of that machine"
	}
	m.tr.Log(trace.Event{Level: trace.Warn, Step: "node.clock", Job: n.JobID, Msg: fmt.Sprintf("the clock of %s %q is %s %s the manager's: the trail shows its lines on the manager's clock. %s",
		roleOf(n.Kind), n.Name, abs.Round(time.Second), way, what),
		F: trace.F{"node_id": n.ID, "clock_off_ms": off.Milliseconds()}})
}
