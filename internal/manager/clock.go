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
//
// Two of these clocks can make trouble later, and are told to a person (clocksTick): that
// of a destination's hosts, with which every new VM starts, and the manager's own, by
// which planned cutovers start. What the new system's clock shows then is in newclock.go.

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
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
	} else if b := m.clocks.base; !near(b, 0, clockRight) && near(off, b, clockSame) {
		what = "The clocks of the other source machines agree with it: look at the manager's own clock"
	}
	m.tr.Log(trace.Event{Level: trace.Warn, Step: "node.clock", Job: n.JobID, Msg: fmt.Sprintf("the clock of %s %q is %s %s the manager's: the trail shows its lines on the manager's clock. %s",
		roleOf(n.Kind), n.Name, abs.Round(time.Second), way, what),
		F: trace.F{"node_id": n.ID, "clock_off_ms": off.Milliseconds()}})
}

const (
	clockRight  = time.Minute      // clocks that differ by no more are taken for right
	clockSame   = 15 * time.Second // ... and for machines that have the same time
	clocksEvery = 30 * time.Second
)

// clockNews is what all these clocks say together, as of at.
type clockNews struct {
	at time.Time
	// base: how far the clocks of the source machines are behind the manager's, where
	// they agree with each other: a manager is often a VM itself, and the one that is
	// wrong. 0: the manager's is what others are compared with.
	base  time.Duration
	notes []Notice
	said  map[string]bool // what was said and not found right since: a destination, "" the manager
}

// noteHWClock keeps how far the hardware clock of a new VM is behind the manager's.
func (m *Manager) noteHWClock(id, secret string, off time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Nodes[id]; n != nil && m.secretOK(n, secret) {
		n.hwClock = &off
	}
}

// clocksTick compares the clocks twice a minute. A new VM on the boot image says what its
// hardware clock shows: that is its host's, and the copied system starts with it. One line
// for a destination, not one for each of its machines; it goes when the clock is right.
// m.mu held.
func (m *Manager) clocksTick(now time.Time) {
	c := &m.clocks
	if now.Sub(c.at) < clocksEvery {
		return
	}
	c.at = now
	var srcs []time.Duration
	last := map[string]*Node{} // by destination: the new VM that was started last
	for _, n := range m.Nodes {
		switch {
		case !n.online():
		case n.Kind == "agent" && agentInside(n) && n.ClockAt != nil && now.Sub(*n.ClockAt) < 15*time.Minute:
			srcs = append(srcs, time.Duration(n.ClockOffMS)*time.Millisecond)
		case n.Kind == "receiver" && n.hwClock != nil:
			if j := m.Jobs[firstOf(n.TestOf, n.JobID)]; j != nil {
				if o := last[j.Destination]; o == nil || n.startedAt.After(o.startedAt) || n.startedAt.Equal(o.startedAt) && n.ID < o.ID {
					last[j.Destination] = n
				}
			}
		}
	}
	c.base, c.notes = agreed(srcs), nil
	if c.wrong("", c.base) {
		off, way, wayTH := clockWords(-c.base) // what the machines are behind, the manager is ahead
		do, doTH := "Check the time on the manager's computer, and set a time server there.", "ตรวจเวลาบนเครื่องของ manager และตั้ง time server ที่เครื่องนั้น"
		if m.ownVM { // nothing can be set in it, and it starts with its host's clock
			do, doTH = "Set a time server on the platform that the manager's VM runs on, then restart that VM.", "ตั้ง time server บนแพลตฟอร์มที่รัน VM ของ manager แล้วรีสตาร์ต VM นั้น"
		}
		m.clockNote(Notice{ID: "clock-manager",
			Text:   "The manager's clock is " + off + " " + way + " the clocks of the source machines, which agree with each other. Planned cutovers start by the manager's clock. " + do,
			TextTH: "นาฬิกาของ manager " + wayTH + "ของเครื่องต้นทาง " + minTH(off) + " และเครื่องต้นทางเหล่านั้นตรงกันเอง Cutover ที่ตั้งเวลาไว้เริ่มตามนาฬิกาของ manager " + doTH})
	}
	names := make([]string, 0, len(last))
	for name := range last {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		shown := *last[name].hwClock - c.base
		d, rel := m.Dests[name], lessZone(shown)
		if d == nil || d.Driver == "manual" || !c.wrong(name, rel) {
			continue
		}
		off, way, wayTH := clockWords(rel)
		whose, whoseTH := c.whose()
		by, byTH := off+" "+way+" "+whose, wayTH+whoseTH+" "+minTH(off)
		if rel != shown { // local time: whole quarters of an hour may be the zone or an error
			by, byTH = "at least "+off+" off "+whose, "ต่างจาก"+whoseTH+" อย่างน้อย "+minTH(off)
		}
		what, whatTH := platformWord(d.Driver)+" \""+name+"\"", platformWord(d.Driver)+" \""+name+"\""
		do, doTH := "Set a time server in "+platformWord(d.Driver)+".", "ให้ตั้ง time server ใน "+platformWord(d.Driver)
		if d.Driver == "scp" { // the hosts are those of its clusters, which others run, often
			what, whatTH = "the clusters of "+what, "cluster ของ "+whatTH
			do, doTH = "Have a time server set on those clusters.", "ให้ผู้ดูแล SCP ตั้ง time server ให้ cluster เหล่านั้น"
		}
		m.clockNote(Notice{ID: "clock-destination", dest: name,
			Text:   "The clock of " + what + " is " + by + ". New VMs start with it. " + do,
			TextTH: "นาฬิกาของ " + whatTH + " " + byTH + " VM ใหม่จะเริ่มด้วยเวลานี้ " + doTH})
	}
}

// wrong: is it to be said that this clock is off? What was said stays until it is
// clearly right.
func (c *clockNews) wrong(what string, off time.Duration) bool {
	limit := clockRight
	if c.said[what] {
		limit /= 2
	}
	if near(off, 0, limit) {
		delete(c.said, what)
		return false
	}
	return true
}

// whose: the clock that others are compared with.
func (c *clockNews) whose() (en, th string) {
	if near(c.base, 0, clockRight) {
		return "the manager's", "ของ manager"
	}
	return "those of the source machines", "ของเครื่องต้นทาง"
}

// clockNote puts a note among those that Today shows, and once into the log. m.mu held.
func (m *Manager) clockNote(n Notice) {
	c := &m.clocks
	if c.notes = append(c.notes, n); !c.said[n.dest] {
		if c.said == nil {
			c.said = map[string]bool{}
		}
		c.said[n.dest] = true
		m.tr.Event(trace.Warn, "node.clock", n.Text, nil)
	}
}

// agreed: what most of these clocks are off, when three or more of them, and two thirds of
// all, show the same time; else 0.
func agreed(l []time.Duration) time.Duration {
	if len(l) < 3 {
		return 0
	}
	sort.Slice(l, func(a, b int) bool { return l[a] < l[b] })
	mid, n := l[len(l)/2], 0
	for _, d := range l {
		if near(d, mid, clockSame) {
			n++
		}
	}
	if n < 3 || 3*n < 2*len(l) {
		return 0
	}
	return mid
}

// lessZone takes the time zone off what a hardware clock differs by: that of a VM can show
// local time. Zones differ by whole quarters of an hour, the nearest to UTC by an hour.
func lessZone(off time.Duration) time.Duration {
	if q := off.Round(15 * time.Minute); q >= time.Hour && q <= 12*time.Hour || q <= -time.Hour && q >= -14*time.Hour {
		return off - q
	}
	return off
}

func near(a, b, by time.Duration) bool { return a-b <= by && b-a <= by }

// clockWords: how far a clock is off (positive: behind), a minute at least, and which way.
func clockWords(off time.Duration) (n, way, wayTH string) {
	way, wayTH = "behind", "ช้ากว่า"
	if off < 0 {
		off, way, wayTH = -off, "ahead of", "เร็วกว่า"
	}
	if off < time.Minute {
		off = time.Minute
	}
	return roundMin(off), way, wayTH
}

// minTH: a length of time as roundMin writes it, in Thai.
func minTH(s string) string {
	return strings.NewReplacer(" min", " นาที", " h", " ชม.").Replace(s)
}
