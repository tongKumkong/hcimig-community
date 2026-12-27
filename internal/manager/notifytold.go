package manager

// What was said of planned cutovers (notifystart.go), and what follows from it.
//
// Who was told a time counts on it. A cutover that gets another time after that, or none, is said to
// them once more: when it was to be, and when it is now. Until 2026-12-27 whoever changed it had to
// think of them. And a time that was planned long before is easily forgotten: more than two weeks
// ahead of it, it is said on the last working day before it as well.
//
// Both need a memory that a restart leaves alone: for each machine the time that was told, to whom and
// when (NotifySettings.Told), and the times that were planned so long ahead (Manager.LongPlans).

import (
	"sort"
	"time"
)

const (
	startLong  = 14 * 24 * time.Hour // planned longer than that before its time, it is said a working day ahead too
	startHour  = 8                   // from this hour of that day on: the office hours of times.js
	startQuiet = 2 * time.Minute     // a change stands for so long before it is said: who cancels a time often plans another
	startOver  = 24 * time.Hour      // so long after the time that was told that is forgotten
)

// startTold is what was said of the planned cutover of one machine.
type startTold struct {
	At    time.Time            `json:"at"` // the minute that was told
	To    map[string]time.Time `json:"to"` // the destinations that know it, and when they were told last
	Name  string               `json:"name"`
	Wave  string               `json:"wave,omitempty"` // of its startUnit
	Group string               `json:"app_group,omitempty"`
	Waits bool                 `json:"waits,omitempty"` // that something is in its way was said

	next, since time.Time // what the last look found instead (zero: no time), and the first look that found that
}

// last: when it was told last.
func (e *startTold) last() (t time.Time) {
	for _, at := range e.To {
		if at.After(t) {
			t = at
		}
	}
	return t
}

// startDest is a destination that is told about planned cutovers.
type startDest struct {
	id   string
	zone *time.Location
}

// startsTo: those destinations. m.mu held.
func (m *Manager) startsTo() (to []startDest) {
	if m.Notify == nil {
		return nil
	}
	for _, d := range m.Notify.Destinations {
		if !d.Off && d.wants(catStart) {
			to = append(to, startDest{d.ID, m.nameZone(zoneOf(d.Zone))})
		}
	}
	return to
}

// plannedMinute: the minute for which a person planned the cutover of j; zero: for none. Of one that
// was ordered for now and waits it is the time that was told before, if there is one: it was not
// cancelled, and whoever counts on that time is to hear of its start. m.mu held.
func (m *Manager) plannedMinute(j *Job) time.Time {
	at := m.plannedAt(j)
	if at == nil {
		return time.Time{}
	}
	ordered := j.orderedNow()
	if j.CutoverPlan == nil {
		ordered = m.AppGroups[j.AppGroup].PlanBy != "" // or it is the next part of a cutover that began
	}
	if !ordered {
		return at.Truncate(time.Minute).UTC()
	}
	if m.Notify != nil && m.Notify.Told[j.ID] != nil {
		return m.Notify.Told[j.ID].At
	}
	return time.Time{}
}

// untold: d does not know that the cutover of j is planned for at, or was told so before since. Where
// it knows another time, that it is moved is still to be said. m.mu held.
func (m *Manager) untold(j *Job, at time.Time, d startDest, since time.Time) bool {
	e := m.Notify.Told[j.ID]
	return e == nil || e.At.Equal(at) && e.To[d.id].Before(since)
}

// isTold: d knows now that the cutovers of js are planned for at. m.mu held.
func (m *Manager) isTold(js []*Job, at time.Time, d startDest, now time.Time) {
	if m.Notify.Told == nil {
		m.Notify.Told = map[string]*startTold{}
	}
	for _, j := range js {
		e := m.Notify.Told[j.ID]
		if e == nil || !e.At.Equal(at) {
			e = &startTold{At: at, To: map[string]time.Time{}, Name: j.Name}
			m.Notify.Told[j.ID] = e
		}
		e.To[d.id] = now.Truncate(time.Second).UTC()
	}
	m.save()
}

// startsSay: what the destinations hear of u, each of the machines that of gives for it (none:
// nothing): one event for all that hear of the same ones. m.mu held.
func (m *Manager) startsSay(kind string, u *startUnit, all int, to []startDest, now time.Time, of func(d startDest) []*Job) (evs []notifyEvent) {
	by := map[string]int{}
	for _, d := range to {
		js := of(d)
		if len(js) == 0 {
			continue
		}
		k := ""
		for _, j := range js {
			k += j.ID + " "
		}
		if _, have := by[k]; !have {
			by[k] = len(evs)
			evs = append(evs, *m.startEvent(kind, u, js, all, now))
		}
		s := evs[by[k]].start
		s.to = append(s.to, d.id)
		m.isTold(js, u.at, d, now)
	}
	return evs
}

// toldWith notes what starts together in u, for what is said when a time changes. m.mu held.
func (m *Manager) toldWith(u *startUnit) {
	for _, j := range u.js {
		if e := m.Notify.Told[j.ID]; e != nil && e.At.Equal(u.at) && (e.Name != j.Name || e.Wave != u.wave || e.Group != u.group) {
			e.Name, e.Wave, e.Group = j.Name, u.wave, u.group
			m.save()
		}
	}
}

// unitsTold: what somebody was told of, as of then. That one of them began long ago is no news now. m.mu held.
func (m *Manager) unitsTold(now time.Time) map[string]*startUnit {
	units := map[string]*startUnit{}
	for id, e := range m.Notify.Told {
		u := unitIn(units, e.At, e.Wave, e.Group)
		if u.waits = u.waits || e.Waits; e.last().After(u.seen) {
			u.seen = e.last()
		}
		if j := m.Jobs[id]; j != nil && now.Sub(e.At) < cutoverPlanGrace {
			u.js = append(u.js, j)
		}
	}
	return units
}

// saidSoon: half an hour before its time u is said to those who were not told so in the hour before. m.mu held.
func (m *Manager) saidSoon(u *startUnit, to []startDest, now time.Time) []notifyEvent {
	if left := u.at.Sub(now); left < startShort || left > startAhead {
		return nil
	}
	return m.startsSay("cutover.soon", u, len(u.js), to, now, func(d startDest) (js []*Job) {
		for _, j := range u.js {
			if m.untold(j, u.at, d, u.at.Add(-2*startAhead)) {
				js = append(js, j)
			}
		}
		if u.group != "" && len(js) > 0 && len(js) < len(u.js) {
			m.isTold(js, u.at, d, now) // it was said of the whole group
			return nil
		}
		return js
	})
}

// workdayBefore: when the last working day before the day of at begins, by the clock of l. Public
// holidays are not known here.
func workdayBefore(at time.Time, l *time.Location) time.Time {
	at = at.In(l)
	for n := 1; ; n++ {
		if d := time.Date(at.Year(), at.Month(), at.Day()-n, startHour, 0, 0, 0, l); weekend(d) == 0 {
			return d
		}
	}
}

// saidAhead: what was planned long before is said on the last working day before it, with all that
// starts with it. m.mu held.
func (m *Manager) saidAhead(to []startDest, now time.Time) (evs []notifyEvent) {
	is := func(j *Job, at time.Time, d startDest) bool {
		if !m.LongPlans[j.ID].Equal(at) || at.Sub(now) <= startAhead {
			return false
		}
		day := workdayBefore(at, d.zone)
		return !now.Before(day) && m.untold(j, at, d, day)
	}
	due := map[int64]bool{}
	for id, at := range m.LongPlans {
		if j := m.Jobs[id]; j != nil && m.plannedMinute(j).Equal(at) {
			for _, d := range to {
				if is(j, at, d) {
					due[at.Unix()] = true
				}
			}
		}
	}
	if len(due) == 0 {
		return nil
	}
	units := m.unitsOf(now, func(_ *Job, at time.Time) bool { return due[at.Unix()] })
	for _, k := range unitKeys(units) {
		u := units[k]
		evs = append(evs, m.startsSay("cutover.ahead", u, len(u.js), to, now, func(d startDest) []*Job {
			for _, j := range u.js {
				if is(j, u.at, d) {
					return u.js
				}
			}
			return nil
		})...)
	}
	return evs
}

// plansChanged: who was told a time hears that the cutover has another one now, or is cancelled. What
// has begun, or was not started in time, is over here: that is said as such. m.mu held.
func (m *Manager) plansChanged(to []startDest, now time.Time) (evs []notifyEvent) {
	type unit struct { // what was told together
		at          int64
		wave, group string
	}
	type changeKey struct {
		unit
		next int64
	}
	type change struct {
		u           startUnit
		next, since time.Time
	}
	var ids []string
	var order []changeKey
	for id := range m.Notify.Told {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	all, changes := map[unit]int{}, map[changeKey]*change{}
	for _, id := range ids {
		e, j := m.Notify.Told[id], m.Jobs[id]
		if j == nil {
			j = &Job{ID: id, Name: e.Name} // it was removed from hcimig
		}
		at := m.plannedMinute(j)
		missed := at.IsZero() && j.PlanMissed != nil && j.PlanMissed.At.Truncate(time.Minute).Equal(e.At)
		if j.State == "done" || m.cutsOver(j, e.last()) || missed {
			delete(m.Notify.Told, id)
			m.save()
			continue
		}
		k := changeKey{unit{e.At.Unix(), e.Wave, e.Group}, at.Unix()}
		all[k.unit]++
		if at.Equal(e.At) {
			e.since = time.Time{}
			continue
		}
		if e.since.IsZero() || !e.next.Equal(at) {
			e.next, e.since = at, now
		}
		c := changes[k]
		if c == nil {
			c = &change{u: startUnit{at: e.At, wave: e.Wave, group: e.Group}, next: at}
			changes[k], order = c, append(order, k)
		}
		if c.u.js = append(c.u.js, j); e.since.After(c.since) {
			c.since = e.since
		}
	}
	for _, k := range order {
		c := changes[k]
		if now.Sub(c.since) < startQuiet {
			continue // a person may still be at it
		}
		kind, u, n := "cutover.moved", &c.u, all[k.unit]
		if c.next.IsZero() {
			kind = "cutover.cancelled"
		}
		if len(u.js) < n && u.group != "" {
			u.group, n = "", len(u.js) // these alone, not the group
		}
		if u.wave == "" && u.group == "" {
			n = len(u.js)
		}
		said := m.startsSay(kind, u, n, to, now, func(d startDest) (js []*Job) {
			for _, j := range u.js {
				if !m.Notify.Told[j.ID].To[d.id].IsZero() {
					js = append(js, j)
				}
			}
			return js
		})
		for _, j := range u.js {
			e := m.Notify.Told[j.ID]
			knows := map[string]time.Time{}
			for _, d := range to {
				if t := e.To[d.id]; !t.IsZero() {
					knows[d.id] = t
				}
			}
			if e.At, e.To, e.Waits, e.since = c.next, knows, false, (time.Time{}); c.next.IsZero() || len(knows) == 0 {
				delete(m.Notify.Told, j.ID)
			}
		}
		m.save()
		if !c.next.IsZero() {
			from := u.at.UTC()
			for i := range said {
				said[i].start.times.PlannedAt, said[i].start.times.MovedFrom = c.next, &from
			}
		}
		evs = append(evs, said...)
	}
	return evs
}

// toldTick forgets what was told long ago: while every destination is off nobody looks at it. m.mu held.
func (m *Manager) toldTick(now time.Time) {
	if m.Notify == nil {
		return
	}
	for id, e := range m.Notify.Told {
		if now.Sub(e.At) > startOver {
			delete(m.Notify.Told, id)
			m.save()
		}
	}
}

// longPlansTick notes which cutovers are planned more than two weeks ahead: later nothing tells when
// that was done. Also while nobody is told: a destination may be set up in the days before. m.mu held.
func (m *Manager) longPlansTick(now time.Time) {
	for id, at := range m.LongPlans {
		if j := m.Jobs[id]; j == nil || !m.plannedMinute(j).Equal(at) {
			delete(m.LongPlans, id)
			m.save()
		}
	}
	for _, j := range m.Jobs {
		if at := m.plannedMinute(j); at.Sub(now) > startLong && !m.LongPlans[j.ID].Equal(at) {
			if m.LongPlans == nil {
				m.LongPlans = map[string]time.Time{}
			}
			m.LongPlans[j.ID] = at
			m.save()
		}
	}
}
