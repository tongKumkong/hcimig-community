package manager

// Who says how fast a copy goes (times.go), and what all of them together say.
//
// Somebody can say it for one machine, a wave, the source it is read from (a connection,
// or the place that agents report from), its destination, and for everything. All that
// say something hold together:
//
//   - Nobody may say "no copies": one of them is enough to keep a copy back.
//   - A limit of a machine or a wave is for each copy. One of a source, of a destination
//     or of everything is for all their copies together (timeshare.go). The copy keeps to
//     every one of them.
//   - Whether it gives way, the nearest one decides that says "automatic" or "full speed",
//     in the order above. Nobody says it: automatic.
//
// A machine and a wave had one limit for all times before they had this, and a machine
// its copy_priority. These are the same thing still, in the time that no row names
// (Times.Rest): one of them is changed with the other.

import (
	"fmt"
	"strings"
	"time"
)

// The kinds of those who can say it, the nearest to a copy first.
const (
	timesMachine = "machine"
	timesWave    = "wave"
	timesSource  = "source"
	timesSite    = "site"
	timesDest    = "destination"
	timesAll     = "all"
)

// timesBy is one that says something for a copy.
type timesBy struct {
	Kind string `json:"for"`
	Name string `json:"name,omitempty"`
	t    *Times
}

// whose names it for the record.
func (b timesBy) whose() string {
	switch b.Kind {
	case timesMachine:
		return "this machine"
	case timesWave:
		return "wave " + b.Name
	case timesSite:
		return "the machines at " + b.Name
	case timesDest:
		return "destination " + b.Name
	case timesAll:
		return "all copies"
	}
	return b.Name
}

// shared: its limit is one for all copies together.
func (b timesBy) shared() bool { return b.Kind != timesMachine && b.Kind != timesWave }

func (b timesBy) key() string { return b.Kind + ":" + b.Name }

// times: what is said for j itself, nil: nothing.
func (j *Job) times() *Times {
	switch {
	case j.Times != nil:
		return j.Times
	case j.LimitMbps > 0:
		return &Times{Rest: doLimit, Mbps: j.LimitMbps}
	case copyPriority(j) == "normal":
		return &Times{Rest: doFull}
	}
	return nil
}

// setTimes gives j that setting, or none.
func (j *Job) setTimes(t *Times) {
	j.Times, j.LimitMbps = nil, 0
	delete(j.Params, "copy_priority")
	if t == nil {
		return
	}
	switch t.Rest {
	case doLimit:
		j.LimitMbps = t.Mbps
	case doFull:
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		j.Params["copy_priority"] = "normal"
	}
	if len(t.Rows) > 0 || t.Rest == doAuto { // else these two say it all
		j.Times = t
	}
}

// restIs: limit_mbps or copy_priority of j was changed by itself. It is what holds in the
// time that no row names.
func (j *Job) restIs(limit, full bool) {
	if j.Times == nil {
		return
	}
	t := &Times{Rest: j.Times.Rest, Mbps: j.Times.Mbps, Rows: j.Times.Rows, Zone: j.Times.Zone, Set: j.Times.Set}
	switch {
	case limit && j.LimitMbps > 0:
		t.Rest, t.Mbps = doLimit, j.LimitMbps
	case full && copyPriority(j) == "normal" && j.LimitMbps == 0:
		t.Rest, t.Mbps = doFull, 0
	case t.Rest == doLimit && j.LimitMbps == 0, t.Rest == doFull && copyPriority(j) != "normal":
		t.Rest, t.Mbps = doAuto, 0
	}
	j.Times = t
}

// times: what is said for the copies of a wave, nil: nothing.
func (w *Wave) times() *Times {
	if w.Times == nil && w.LimitMbps > 0 {
		return &Times{Rest: doLimit, Mbps: w.LimitMbps}
	}
	return w.Times
}

// timesOfWave: what the wave as somebody sends it says of the times. A client that does not know
// them sends a limit only: that is what holds in the time that no row names, and the rows
// stay. told: the request named them. m.mu held.
func (m *Manager) timesOfWave(old, in *Wave, told bool, asked *time.Location) (*Times, error) {
	var was *Times
	if old != nil {
		was = old.times()
	}
	if !told {
		lim := (&Wave{LimitMbps: in.LimitMbps}).times()
		if was.simple() {
			return was.kept(lim), nil
		}
		t := &Times{Rest: was.Rest, Mbps: was.Mbps, Rows: was.Rows, Zone: was.Zone, Set: was.Set}
		if lim != nil {
			t.Rest, t.Mbps = doLimit, lim.Mbps
		} else if t.Rest == doLimit {
			t.Rest, t.Mbps = doAuto, 0
		}
		return was.kept(t), nil
	}
	if in.Times == nil {
		return nil, nil
	}
	t, err := in.Times.check(m.nameZone(asked), m.now())
	if err != nil {
		return nil, fmt.Errorf("times: %w", err)
	}
	if in.LimitMbps != 0 && (t.Rest != doLimit || t.Mbps != in.LimitMbps) {
		return nil, fmt.Errorf("limit_mbps (%d) and times (%s) do not say the same: give one of the two", in.LimitMbps, t.Words())
	}
	return was.kept(t), nil
}

// setTimes gives w that setting, or none.
func (w *Wave) setTimes(t *Times) {
	w.Times, w.LimitMbps = t, 0
	if t != nil && t.Rest == doLimit {
		w.LimitMbps = t.Mbps
		if len(t.Rows) == 0 {
			w.Times = nil
		}
	}
}

// limitFor: the Mbit/s that the final copy of j keeps to (0: none): what is said for the
// machine or its wave for all times. By day or by night, a cutover is not made to wait:
// no row slows it, and no limit that it would share. m.mu held.
func (m *Manager) limitFor(j *Job) int {
	most := 0
	take := func(t *Times) {
		if t != nil && t.simple() && t.Rest == doLimit && (most == 0 || t.Mbps < most) {
			most = t.Mbps
		}
	}
	take(j.times())
	if w := m.Waves[j.Wave]; w != nil {
		take(w.times())
	}
	return most
}

// connOf: the connection j's source is read through, "" for none.
func connOf(j *Job) string {
	if j.Origin == nil {
		return ""
	}
	return j.Origin.Connection
}

// agentPlace names the place from which the agent in a machine reports, "" where a
// connection stands for its source.
func agentPlace(n *Node) string {
	if n == nil || n.Kind != "agent" || n.Conn != "" || n.Via != "" {
		return ""
	}
	return strings.TrimPrefix(placeOf(n), "@site:")
}

// timesOf: all that say something for the copies of j, the nearest first. m.mu held.
func (m *Manager) timesOf(j *Job) (out []timesBy) {
	add := func(kind, name string, t *Times) {
		if t != nil {
			out = append(out, timesBy{kind, name, t})
		}
	}
	add(timesMachine, "", j.times())
	if w := m.Waves[j.Wave]; w != nil {
		add(timesWave, w.Name, w.times())
	}
	if c := m.Conns[connOf(j)]; c != nil {
		add(timesSource, c.Name, c.Times)
	} else if len(m.Options.SiteTimes) > 0 {
		if at := agentPlace(m.Nodes[j.SourceNode]); at != "" {
			add(timesSite, at, m.Options.SiteTimes[at])
		}
	}
	if d := m.Dests[j.Destination]; d != nil {
		add(timesDest, d.Name, d.Times)
	}
	add(timesAll, "", m.Options.Times)
	return out
}

// copyTimes is what all of them say for a copy at one moment.
type copyTimes struct {
	none     []timesBy    // those that say "no copies" ...
	noneFrom time.Time    // ... the last of them since then
	full     bool         // it gives way to nobody, and who says so
	fullBy   timesBy      //
	mbps     int          // the limit of its machine or its wave, the lower one; 0: none
	mbpsBy   timesBy      //
	totals   []speedTotal // the limits that it shares with others
	next     time.Time    // when any of them says something else; zero: never
}

// speedTotal is a limit for several copies together.
type speedTotal struct {
	timesBy
	mbps int
}

// timesAt: what all say for a copy of j at t. m.mu held.
func (m *Manager) timesAt(j *Job, t time.Time) copyTimes {
	return sayAt(m.timesOf(j), copyPriority(j) == "normal", t)
}

// sayAt: what all of these say at t, the nearest one first. full: the machine has the
// priority that was there before (copy_priority): it takes all, within its limit.
//
// Some copies run at a time without copies all the same: one that is nearly over, one that a
// person has started, one before a cutover. For them a limit that held until that time began
// goes on, and who says "no copies" wants nobody to wait for them. m.mu held.
func sayAt(all []timesBy, full bool, t time.Time) (c copyTimes) {
	said := false
	for _, by := range all {
		s := by.t.at(t)
		if !s.until.IsZero() && (c.next.IsZero() || s.until.Before(c.next)) {
			c.next = s.until
		}
		if s.do == doNone {
			from := s.from
			if from.Before(by.t.Set) {
				from = by.t.Set
			}
			if c.none = append(c.none, by); from.After(c.noneFrom) {
				c.noneFrom = from
			}
			if s = by.t.at(s.from.Add(-time.Second)); s.do != doLimit {
				s.do = doAuto
			}
		}
		switch s.do {
		case doLimit:
			if by.shared() {
				c.totals = append(c.totals, speedTotal{by, s.mbps})
			} else if c.mbps == 0 || s.mbps < c.mbps {
				c.mbps, c.mbpsBy = s.mbps, by
			}
			if !said && by.Kind == timesMachine && full {
				said, c.full, c.fullBy = true, true, by
			}
		default:
			if !said {
				said, c.full, c.fullBy = true, s.do == doFull, by
			}
		}
	}
	return c
}

// takesAll: a copy of j that began now would give way to nobody. m.mu held.
func (m *Manager) takesAll(j *Job) bool { return j != nil && m.timesAt(j, m.now()).full }

// copiesAgain: when, from t on, all of them let j copy (zero: at no time that they name),
// and who keeps it back until then. m.mu held.
func (m *Manager) copiesAgain(j *Job, t time.Time) (again time.Time, who []timesBy) {
	of := m.timesOf(j)
	keeps := make([]bool, len(of))
	for last := t.AddDate(0, 0, timesAhead); t.Before(last); {
		next := t
		for i, by := range of {
			if s := by.t.at(t); s.do == doNone {
				keeps[i] = true
				if s.until.After(next) {
					next = s.until
				}
			}
		}
		if next.Equal(t) {
			again = t
			break
		}
		t = next
	}
	for i, by := range of {
		if keeps[i] {
			who = append(who, by)
		}
	}
	return again, who
}

// copiesFor: how long, from t on, all of them let j copy without a break. m.mu held.
func (m *Manager) copiesFor(j *Job, t time.Time) time.Duration {
	from, last := t, t.AddDate(0, 0, timesAhead)
	for t.Before(last) {
		c := m.timesAt(j, t)
		if len(c.none) > 0 {
			return t.Sub(from)
		}
		if c.next.IsZero() {
			break
		}
		t = c.next
	}
	return last.Sub(from)
}

// whoSays names those that keep a copy back.
func whoSays(by []timesBy) string {
	var s []string
	for _, b := range by {
		s = append(s, b.whose())
	}
	return andList(s)
}

// dayClock is clockAt with the day, where that is not today's or tonight's.
func dayClock(t, now time.Time) string {
	if d := t.Sub(now); d < 20*time.Hour && d > -20*time.Hour {
		return clockAt(t)
	}
	l := showZone()
	return fmt.Sprintf("%s %s", t.In(l).Format("2006-01-02 15:04"), ZoneLabel(l, t))
}
