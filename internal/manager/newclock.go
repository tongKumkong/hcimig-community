package manager

// The clock of a new VM's system, looked at after its cutover.
//
// A new VM starts with the clock of its host. Where the platform has no time server that
// clock can be minutes off, and a system that knows no time server itself keeps it: its
// logs, its jobs and the time it hands to others are wrong, and nobody sees it before two
// records are laid side by side. A hardware clock that shows local time to a system which
// reads it as UTC makes it hours.
//
// So every report of the first start carries what the new system's clock shows
// (cmd/hcimig-report). A time service in the system sets a wrong clock right within
// minutes. Until then the program there says it again (newlook.go), and after that a
// person is told. hcimig sets no clock.

import (
	"net/http"
	"time"

	"hcimig/internal/trace"
)

// rowClock: the new system has the right time. Only where one of its reports said it.
const rowClock = "clock"

// guestTimeHeader: with each report of a first start, what the system's clock shows.
const guestTimeHeader = "X-Hcimig-Time"

// clockSettles: a time service has set a wrong clock by then.
const clockSettles = 10 * time.Minute

// NewClock is Job.NewClock: what the reports of the new system said of its clock.
type NewClock struct {
	// OffMS: how far it was behind the manager's at At (negative: ahead).
	OffMS   int64     `json:"off_ms"`
	At      time.Time `json:"at"`
	FirstAt time.Time `json:"first_at"`
	// FirstMS: how far it was from the right time at FirstAt, when that was too much.
	FirstMS int64 `json:"first_ms,omitempty"`
}

// guestTime: the time in a report's header; zero: an older program sent it.
func guestTime(h http.Header) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, h.Get(guestTimeHeader))
	return t
}

// clockSaid takes what the new system's clock showed (t) in a report that came at now. m.mu
// held.
func (m *Manager) clockSaid(j *Job, t, now time.Time) {
	c := j.Check
	if t.IsZero() || c == nil || j.State != "done" {
		return // (the start was ordered, and the cutover is not at its end: the next one says it)
	}
	k := j.NewClock
	if k == nil {
		k = &NewClock{FirstAt: now.UTC()}
		j.NewClock = k
	}
	k.OffMS, k.At = now.Round(0).Sub(t).Milliseconds(), now.UTC()
	if off, right, before := m.newClockOff(j); !right && !before && k.FirstAt.Equal(k.At) {
		k.FirstMS = off.Milliseconds()
	}
	m.clockJudge(j, now)
	if c.Closed && j.clockOpen() {
		m.checkReopen(j)
	}
}

// newClockOff: how far the new system's clock is from the right time, and whether that is
// near enough. The right time is the manager's, or that of the source machines where they
// agree and it is the manager's that is off (clocksTick). before: the old machine's clock is
// off by the same, so the migration has not changed it. m.mu held.
func (m *Manager) newClockOff(j *Job) (off time.Duration, right, before bool) {
	ms := time.Duration(j.NewClock.OffMS) * time.Millisecond
	off = ms - m.clocks.base
	if near(off, 0, clockRight) {
		return off, true, false
	}
	src := m.Nodes[j.SourceNode]
	return off, false, agentInside(src) && src.ClockAt != nil && near(ms, time.Duration(src.ClockOffMS)*time.Millisecond, clockRight)
}

// clockJudge says in the check's row what is known of that clock now. m.mu held.
func (m *Manager) clockJudge(j *Job, now time.Time) {
	c, k := j.Check, j.NewClock
	off, right, before := m.newClockOff(j)
	whose, _ := m.clocks.whose()
	how := func(off time.Duration, whose string) string {
		n, way, _ := clockWords(off)
		return n + " " + way + " " + whose
	}
	is, state, text := how(off, whose), rowChecked, ""
	switch {
	case right && k.FirstMS != 0:
		text = "its clock was " + how(time.Duration(k.FirstMS)*time.Millisecond, "the right time") + " at first, and has been set right since"
	case right:
		text = "its clock and " + whose + " agree within a minute"
	case before:
		text = "its clock is " + is + ", as the old machine's was"
	case now.Sub(k.FirstAt) < clockSettles:
		state = rowUnknown
		text = "its clock is " + is + ". A time service in the new system may still set it right: hcimig looks again"
	case k.At.Sub(k.FirstAt) < clockSettles: // nothing was heard after that time
		state = rowLook
		text = "its clock was " + is + " when it reported last. Look at the time on the new VM, and set a time server for it"
	default:
		state = rowLook
		text = "its clock is " + is + ", and no time service has set it right. "
		if near(m.clocks.base, 0, clockRight) { // it is the manager's word alone (the lab, 2026-12-27: that was the wrong one)
			text += "Look at the time on the new VM. If it is wrong, set it, and a time server for it. If it is right, the manager's clock is wrong: set a time server where the manager runs, then restart it"
		} else {
			text += "Set the time on the new VM, and a time server for it"
		}
	}
	if r := c.row(rowClock); r != nil && r.State == rowLook && state == rowLook {
		return // it is said; a clock that drifts is not said again with each report
	}
	m.wayRow(j, rowClock, state, text, false, trace.F{"clock_off_ms": k.OffMS})
}

// clockOpen: it is not decided yet whether this clock is right.
func (j *Job) clockOpen() bool {
	r := j.Check.row(rowClock)
	return r != nil && r.State == rowUnknown && j.NewClock != nil
}

// clockTick decides when no more is heard of it. m.mu held.
func (m *Manager) clockTick(j *Job, now time.Time) {
	if j.clockOpen() && now.Sub(j.NewClock.FirstAt) > clockSettles+2*openAgain {
		m.clockJudge(j, now)
	}
}

// clockAgain: when the program in the new system is to say its time again; 0: it need not.
// m.mu held.
func (m *Manager) clockAgain(j *Job, now time.Time) time.Duration {
	k := j.NewClock
	if k == nil || now.Sub(k.FirstAt) > checkStopAfter {
		return 0
	}
	if _, right, before := m.newClockOff(j); right || before {
		return 0
	}
	if j.clockOpen() {
		return openAgain
	}
	return openAgainLate
}
