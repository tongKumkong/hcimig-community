package manager

// A planned cutover is said before it comes (category cutover-start): half an hour ahead, when it
// starts, and when its time has come and something is in its way. Who works with a machine at that
// hour has to know the minute, to be through with it and to expect it back, and does not look at the
// console. Until 2026-12-27 a message came when it was over, or when it had not started.
//
// One message for all that start together: the machines of a wave, those of an application group, and
// those without either that are planned for the same minute. One that had something in its way is told
// when it does start. Only what a person planned for a time is said: whoever orders a cutover for now
// knows of it.
//
// It is found in the jobs, at every look of the watcher (notifyWatch), and only while a destination is
// told about it: those of before did not ask for it (NotifyDest.events). Who knows of which time already,
// what is said when it changes, and the message a working day ahead are in notifytold.go.

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const catStart = "cutover-start"

const (
	startAhead = 30 * time.Minute // so long before its time it is said
	startShort = 5 * time.Minute  // planned for sooner than that, its start alone is
	startStuck = time.Minute      // it waits for so long before that is said: many a copy ends by then
	startMost  = 5                // so many messages say of one unit that it starts; the rest had "waits" as their last word
)

// startUnit is what starts together, and what was told of it.
type startUnit struct {
	at          time.Time
	seen        time.Time       // the look that found it so
	wave, group string          // group: all of it is that application group
	js          []*Job          // whose cutover has not begun, by name
	begun       map[string]bool // whose start was said, at their time or after it (by id)
	starts      int             // in so many messages
	waits       bool            // that some of them wait was said
}

// all: how many machines it is, with those that have begun.
func (u *startUnit) all() int {
	n := len(u.begun)
	for _, j := range u.js {
		if !u.begun[j.ID] {
			n++
		}
	}
	return n
}

// startSaid is what one message says: of a unit, or of those of it that wait.
type startSaid struct {
	wave, group string
	machines    []notifyMachine
	all         int // of how many
	now         time.Time
	times       NotifyCutover
	why         string // they wait, or (times.Held) will not start as they are now
	named       bool   // why names them
	away        startAway
	to          []string // only for these destinations (none: for all that are told about it)
}

// NotifyCutover: the times of a message about planned cutovers.
type NotifyCutover struct {
	PlannedAt time.Time  `json:"planned_at"`
	MovedFrom *time.Time `json:"moved_from,omitempty"` // the time that was told before
	Finish    *time.Time `json:"finish,omitempty"`     // about when all are finished, as far as that is known
	Unknown   int        `json:"unknown,omitempty"`    // machines that Finish does not count: how long they take is not known
	Until     *time.Time `json:"until,omitempty"`      // of those that wait: after that they do not start by themselves
	Held      int        `json:"held,omitempty"`       // machines that will not start as they are now: something is to be decided first
	Silent    int        `json:"silent,omitempty"`     // machines that start only when their source or new VM reports in, which it does not now
	Copying   int        `json:"copying,omitempty"`    // machines whose copy runs beyond their time: they start after it, or not at all
	Failed    int        `json:"failed,omitempty"`     // machines whose last copy failed: they start only after one that ends well
}

// notifyStarts puts in line what is to be said of planned cutovers since the last look.
func (m *Manager) notifyStarts(now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	to := m.startsTo()
	if len(to) == 0 {
		m.starts = nil
		return
	}
	was := m.starts
	if was == nil {
		was = m.unitsTold(now) // before a restart
	}
	evs := append(m.plansChanged(to, now), m.saidAhead(to, now)...)
	is := m.startsDue(now)
	m.starts = is
	for _, k := range unitKeys(was, is) {
		u, d := was[k], is[k]
		if u != nil {
			if d == nil {
				d = &startUnit{at: u.at} // all have begun, or nothing is planned any more
			}
			d.begun, d.starts, d.waits = u.begun, u.starts, u.waits
			var js []*Job
			for _, j := range u.js {
				if m.cutsOver(j, u.seen) && !u.begun[j.ID] {
					js = append(js, j)
				}
			}
			if len(js) > 0 {
				x, all := *u, len(js)
				if len(d.js) > 0 && now.Before(u.at) {
					x.group = "" // a person began with these alone, and the others keep their time
				} else {
					for _, j := range d.js {
						if why, _, _, _ := m.inTheWay(j); why == "" && !d.begun[j.ID] {
							js = append(js, j) // it follows in a moment
						}
					}
					for _, j := range js {
						d.begun[j.ID] = true
					}
					d.starts, all = d.starts+1, d.all()
				}
				if d.starts <= startMost {
					evs = append(evs, *m.startEvent("cutover.starts", &x, js, all, now))
				}
			}
		}
		evs = append(evs, m.saidSoon(d, to, now)...)
		if d.waits || now.Sub(d.at) < startStuck {
			continue
		}
		if js, why, named, until := m.startsWait(d); len(js) > 0 {
			d.waits = true
			for _, ev := range m.startsSay("cutover.waits", d, d.all(), to, now, func(startDest) []*Job { return js }) {
				ev.start.why, ev.start.named, ev.start.times.Until = why, named, &until
				evs = append(evs, ev)
			}
			for _, j := range js {
				delete(d.begun, j.ID) // it was to follow in a moment, and did not
				m.Notify.Told[j.ID].Waits = true
			}
		}
	}
	for _, u := range is {
		m.toldWith(u)
	}
	m.notifyPush(evs...)
}

// cutsOver: the cutover of j runs, or it began after since. (Between two looks a small machine is
// through, and one whose final copy cannot start has failed.) m.mu held.
func (m *Manager) cutsOver(j *Job, since time.Time) bool {
	if g := m.AppGroups[j.AppGroup]; g != nil && g.Cut != nil && (g.Cut.active() || g.Cut.Asked.After(since)) {
		return true
	}
	return j.State == "cutover" || j.ThenCutover || j.CutoverAsked != nil && j.CutoverAsked.After(since)
}

// unitIn: the unit of what starts then and is said together, in units.
func unitIn(units map[string]*startUnit, at time.Time, wave, group string) *startUnit {
	k := fmt.Sprintf("%d\x00%s", at.Unix(), wave)
	if wave == "" {
		k += "\x00" + group
	}
	u := units[k]
	if u == nil {
		u = &startUnit{at: at, wave: wave, group: group, begun: map[string]bool{}}
		units[k] = u
	}
	if u.group != group {
		u.group = ""
	}
	return u
}

// unitKeys: of all of them, by time.
func unitKeys(units ...map[string]*startUnit) (keys []string) {
	for i, us := range units {
		for k := range us {
			if i == 0 || units[0][k] == nil {
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// startsDue: what is planned for the next startAhead, or was to have begun, and what somebody was told
// of before that. m.mu held.
func (m *Manager) startsDue(now time.Time) map[string]*startUnit {
	return m.unitsOf(now, func(j *Job, at time.Time) bool {
		e := m.Notify.Told[j.ID]
		return at.Sub(now) <= startAhead || e != nil && e.At.Equal(at)
	})
}

// unitsOf: the cutovers that a person planned for a time and that have not begun, those for which is
// holds. m.mu held.
func (m *Manager) unitsOf(now time.Time, is func(j *Job, at time.Time) bool) map[string]*startUnit {
	var js []*Job
	waves := map[*AppGroup]string{} // the wave that all of its machines are in
	for _, j := range m.Jobs {
		at := m.plannedMinute(j)
		if at.IsZero() || !is(j, at) || j.State == "done" || m.cutsOver(j, now) {
			continue
		}
		if j.CutoverPlan == nil {
			g := m.AppGroups[j.AppGroup]
			if w, more := waves[g]; !more {
				waves[g] = j.Wave
			} else if w != j.Wave {
				waves[g] = ""
			}
		}
		js = append(js, j)
	}
	sort.Slice(js, func(a, b int) bool { return js[a].Name < js[b].Name })
	units := map[string]*startUnit{}
	for _, j := range js {
		wave, group := j.Wave, ""
		if j.CutoverPlan == nil {
			group = j.AppGroup
			wave = waves[m.AppGroups[group]]
		}
		u := unitIn(units, m.plannedMinute(j), wave, group)
		u.seen, u.js = now, append(u.js, j)
	}
	return units
}

// inTheWay: what keeps the planned cutover of j from beginning though its time has come ("": nothing
// that is known), of whom that is said, and until when it still starts by itself. turn: it comes after
// a machine that stands in for it, which is as it should be. m.mu held.
func (m *Manager) inTheWay(j *Job) (why, of string, turn bool, by time.Time) {
	at := *m.plannedAt(j)
	why, of, turn, by = j.PlanWait, j.Name, j.PairWait != nil && j.PlanWait == j.PairWait.why, j.planUntil(at)
	if j.CutoverPlan == nil {
		g := m.AppGroups[j.AppGroup]
		why, of, turn, by = g.PlanWait, "application group "+g.Name, g.PlanWaitFor != nil, at.Add(cutoverPlanGrace)
		if g.PlanUntil != nil && g.PlanUntil.After(by) {
			by = *g.PlanUntil
		}
	}
	if w := m.Waves[j.Wave]; w != nil && w.WindowEnd != nil && w.WindowEnd.Before(by) && !at.After(*w.WindowEnd) { // as planTooLate
		by = *w.WindowEnd
	}
	return strings.TrimSuffix(truncRunes(why, 300), "."), of, turn, by
}

// whyList: what keeps machines from beginning, each reason once, with whom it is said of.
type whyList struct {
	whys []string
	of   map[string][]string
}

func (l *whyList) add(why, name string) {
	if l.of == nil {
		l.of = map[string][]string{}
	}
	if l.of[why] == nil {
		l.whys = append(l.whys, why)
	}
	if !listHas(l.of[why], name) {
		l.of[why] = append(l.of[why], name)
	}
}

// named: the reasons, each with its names.
func (l *whyList) named() string {
	var out []string
	for _, w := range l.whys {
		out = append(out, w+" ("+namesOf(l.of[w])+")")
	}
	return strings.Join(out, "; ")
}

// startsWait: the machines of u that something keeps from beginning, what that is (named: with their
// names), and until when they still start by themselves. m.mu held.
func (m *Manager) startsWait(u *startUnit) (js []*Job, why string, named bool, until time.Time) {
	var l whyList
	for _, j := range u.js {
		w, name, turn, by := m.inTheWay(j)
		if w == "" || turn {
			continue
		}
		if js = append(js, j); until.IsZero() || by.Before(until) {
			until = by
		}
		l.add(w, name)
	}
	if len(l.whys) == 1 {
		return js, l.whys[0], false, until
	}
	return js, l.named(), true, until
}

// startEvent: that of js, who are some or all of u. m.mu held.
func (m *Manager) startEvent(kind string, u *startUnit, js []*Job, all int, now time.Time) *notifyEvent {
	s := &startSaid{wave: u.wave, group: u.group, all: all, now: now, times: NotifyCutover{PlannedAt: u.at.UTC()}}
	for _, j := range js {
		s.machines = append(s.machines, notifyMachine{ID: j.ID, Name: j.Name, whose: whoseJob(j)})
	}
	sort.Slice(s.machines, func(a, b int) bool { return s.machines[a].Name < s.machines[b].Name })
	if kind == "cutover.soon" || kind == "cutover.ahead" || kind == "cutover.moved" { // of some it is known that they will not start (planheld.go)
		var l whyList
		var begin []*Job
		for _, j := range js {
			if v := m.planNeedsOf(j); v != nil && j.PlanHeld == "" && u.at.Sub(now) <= startAhead { // days before, that says nothing
				s.away.add(j.Name, v)
				continue
			}
			held := j.PlanHeld
			if held == "" && j.Paused {
				held = planPaused
			}
			if held == "" {
				begin = append(begin, j)
				continue
			}
			s.times.Held++
			l.add(strings.TrimSuffix(truncRunes(held, 300), "."), j.Name)
		}
		if s.times.Held > 0 {
			if s.why = l.named(); all == 1 {
				s.why = l.whys[0]
			}
		}
		if s.times.Silent, s.times.Copying, s.times.Failed = s.away.silent(), s.away.copying(), len(s.away.bad); s.times.Held+s.times.Silent+s.times.Copying+s.times.Failed > 0 {
			if js = begin; u.group != "" {
				js = nil // a group waits for each of its machines
			}
		}
	}
	if f := m.finishOf(js, time.Time{}); f != nil {
		if s.times.Finish = &f.At; f.Unknown != nil {
			s.times.Unknown = f.Unknown.N
		}
	}
	return &notifyEvent{Kind: kind, Category: catStart, At: now.UTC(), start: s}
}

// fill makes it the message to a destination whose people read times in zone.
func (s *startSaid) fill(msg *NotifyMessage, console string, zone *time.Location) {
	msg.Count, msg.Wave, msg.AppGroup, msg.Cutover, msg.Detail = len(s.machines), s.wave, s.group, &s.times, s.why
	page := "machines?view=table"
	switch {
	case s.group != "":
		page = "groups/" + pathEscape(s.group)
	case s.all == 1:
		page = "machine/" + pathEscape(s.machines[0].ID)
	case s.wave != "":
		page = "waves/" + pathEscape(s.wave)
	}
	if console != "" {
		msg.Link = console + "/#/" + page
	}
	if len(s.machines) == 1 {
		msg.Machine = &s.machines[0]
	} else if msg.Machines = s.machines; len(msg.Machines) > notifyListMax {
		msg.Machines = msg.Machines[:notifyListMax]
	}
	msg.Text = s.text(msg.Kind, zone)
}

// text says which cutovers, when, and until about when; where they wait, why and until when; where
// their time was changed, both.
func (s *startSaid) text(kind string, zone *time.Location) string {
	clock := func(t time.Time) string {
		if t.Sub(s.now) > 20*time.Hour {
			return t.In(zone).Format("2006-01-02 15:04")
		}
		return t.In(zone).Format("15:04")
	}
	when := func(t time.Time) string { // it is planned
		if kind == "cutover.ahead" || t.Sub(s.now) > 20*time.Hour {
			return t.In(zone).Format("Monday 2006-01-02 15:04")
		}
		return clock(t)
	}
	n, off := len(s.machines), " ("+zoneOffset(zone, s.times.PlannedAt)+")"
	names, whose := notifyNames(s.machines)
	who, its, in := fmt.Sprintf("%d machines", s.all), "their cutover", ""
	switch {
	case s.group != "":
		who, its, in = "Application group "+s.group, "its cutover", s.wave
	case s.all == 1:
		who, its, in = s.machines[0].Name, "its cutover", s.wave
	case s.wave != "":
		if who, its, whose = "Wave "+s.wave, fmt.Sprintf("the cutover of %d machines", n), ""; n < s.all {
			its = fmt.Sprintf("the cutover of %d of %d machines", n, s.all) // of those planned together: the wave can have more
		}
	case n < s.all:
		its = fmt.Sprintf("the cutover of %d of them", n)
	}
	if in != "" {
		in = "wave " + in
	}
	if whose != "" {
		in += map[bool]string{true: ", "}[in != ""] + whose
	}
	if in != "" {
		who += " (" + in + ")"
	}
	out := who + ": " + its
	switch planned := when(s.times.PlannedAt) + off; {
	case s.times.Until != nil:
		out += ", planned for " + planned + ", waits: " + s.why + ". It starts by itself as soon as that is over, at the latest at " + clock(*s.times.Until) + ". After that it does not"
	case s.times.MovedFrom != nil:
		out, off = out+", planned for "+when(*s.times.MovedFrom)+", is moved to "+planned, ""
	case kind == "cutover.cancelled":
		out += ", planned for " + planned + ", is cancelled. No other time is planned"
	case kind == "cutover.starts":
		out += " has started"
	default:
		out, off = out+" is planned for "+planned, ""
	}
	if h := s.times.Held; h == n || h > 0 && s.group != "" {
		out += ", but will not start as things are now: " + s.why
	} else if h > 0 {
		out += fmt.Sprintf(". %d of them will not start as things are now: %s", h, s.why)
	}
	out += s.away.text(s.all == 1 && s.group == "", s.group != "", s.times.Held > 0, clock)
	if f := s.times.Finish; f != nil && s.times.Until == nil {
		out += ". It is expected to be finished at about " + clock(*f) + off
		if u := s.times.Unknown; u > 0 {
			out += fmt.Sprintf(", %d %s not counted", u, plural(u, "machine", "machines"))
		}
	}
	if kind == "cutover.ahead" {
		out += ". If that no longer suits, the time can still be changed in hcimig"
	}
	if s.all > 1 && s.group == "" && !s.named {
		out += ". " + plural(n, "Machine", "Machines") + ": " + namesOf(names)
	}
	return out
}
