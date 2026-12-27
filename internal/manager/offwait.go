package manager

// A source VM that was told to shut down and is still on.
//
// A system that installs its updates while it shuts down must not lose its
// power, and a copy that reads its disks meanwhile holds half of them. So its
// reader waits for one that works (cmd/hcimig/offwait.go), and says every half
// minute how long ago the source was told and whether its system works. With that:
//
//   - the page says so, with the minutes (Job.SrcShutting), and a person can have
//     the power cut;
//   - a copy that waits for it is not taken for a dead one (srcShutUntil), and
//     neither is an order to start the source again that has no answer yet;
//   - how the source went off in the end is said as it was (Job.SrcCut). A guest
//     that hangs still loses its power, on the platforms where that was done
//     before, and a new VM made of such disks starts as after a power failure.
//
// The reader learns with its order for how long the cutover has time
// (Command.OffWait): the final copy of a planned one does not begin by itself
// after its window (finalUntil), whatever it waited for. That cutover did not
// happen then, and the source is started again as soon as it is off (srcback.go).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// CmdCutPower orders a reader to cut the power of its VM, which was told to shut
// down and is still on.
const CmdCutPower = "cut-power"

// stepOffWait: a final copy did not begin, because its source was not off, or
// nobody could say so.
const stepOffWait = "power.source-wait"

// OffUsual: what every guest has for its shutdown before anybody asks what it does.
const OffUsual = 10 * time.Minute

// offWaitHeard: what a reader said of a source that is still on counts for so
// long: it says it every half minute.
const offWaitHeard = 3 * time.Minute

// OffWait is a reader's word that its VM was told to shut down and is still on.
type OffWait struct {
	S int `json:"s"` // told so many seconds ago
	// Works: its platform shows that its system works. Load: what it shows, for the
	// record.
	Works bool   `json:"works,omitempty"`
	Load  string `json:"load,omitempty"`
	// CutFailed: why its power could not be cut, as a person had ordered.
	CutFailed string `json:"cut_failed,omitempty"`
}

// PowerCut says that a source did not shut down: its power was cut. Why:
// platform.CutLate, CutUnasked or CutOrdered. After: so many seconds after it was
// told to shut down.
type PowerCut struct {
	Why   string `json:"why"`
	After int    `json:"after_s"`
}

// String: how the source went off, for a sentence of its own or within one.
func (c *PowerCut) String() string {
	after := "within a minute"
	if d := time.Duration(c.After) * time.Second; d >= time.Minute {
		after = "after " + roundMin(d)
	}
	switch c.Why {
	case platform.CutUnasked:
		return "its power was cut, because its system could not be asked to shut down"
	case platform.CutOrdered:
		return "its power was cut " + after + ", as a person ordered"
	}
	return "its power was cut " + after + ", because its system did not end by itself"
}

// switchedOff: what this cutover did to a source that is off: "shut down", or what
// is true of one whose power was cut.
func (j *Job) switchedOff() string {
	if j.SrcCut != nil {
		return "switched off"
	}
	return "shut down"
}

// offBefore says how a source went off before its final copy, behind "it" or "the
// source".
func (j *Job) offBefore() string {
	at := ""
	if t := j.SrcOffSaid; t != nil {
		at = " at " + clockAt(*t)
	}
	if j.SrcCut != nil {
		return "was told to shut down " + offFirstMark + ", as chosen, and" + at + " " + j.SrcCut.String()
	}
	return "was shut down " + offFirstMark + at + ", as chosen"
}

// SrcShutting: a source was told to shut down and is still on.
type SrcShutting struct {
	Since time.Time `json:"since"` // told then
	Heard time.Time `json:"heard"` // its reader said so last
	Works bool      `json:"works,omitempty"`
	// Then: for what it goes off: "final-copy", which begins when it is off;
	// "new-vm", after the final copy; "source": the cutover did not happen, and
	// it is started again; "old": a person ordered it, long after the cutover.
	Then string `json:"then"`
	// Until: the final copy that waits for it does not begin after that.
	Until *time.Time `json:"until,omitempty"`
	// Said: the record has it that this takes long. Told: somebody was told that it
	// takes an hour.
	Said bool `json:"said,omitempty"`
	Told bool `json:"told,omitempty"`
	// CutOrdered: a person ordered its power to be cut; CutFailed: why it was not.
	CutOrdered *time.Time `json:"cut_ordered,omitempty"`
	CutFailed  string     `json:"cut_failed,omitempty"`
}

// offUntil: until when a final copy of j that waits for its source to be off may
// begin; zero: at any time. m.mu held.
func (m *Manager) offUntil(j *Job) time.Time {
	if m.groupKeepsCopies(j) {
		return m.groupFinalUntil(m.AppGroups[j.AppGroup].Cut, j)
	}
	until, _ := m.finalUntil(j)
	return until
}

// offTime is offUntil as Command.OffWait says it. m.mu held.
func (m *Manager) offTime(j *Job) int {
	until := m.offUntil(j)
	if until.IsZero() {
		return offWaitAny
	}
	if s := int(until.Sub(m.now()) / time.Second); s > 0 {
		return s
	}
	return 1 // over already: it has what every guest has
}

// offTold is Command.OffTold for a final copy of j that is ordered now. m.mu held.
func (m *Manager) offTold(j *Job) int {
	at := time.Time{}
	if s, o := j.SrcShutting, j.SrcOffOrder; s != nil {
		at = s.Since
	} else if o != nil && !o.Net && !o.RanOn {
		at = o.At
	}
	if at.IsZero() {
		return 0
	}
	return int(m.now().Sub(at) / time.Second)
}

// offWaitAny: Command.OffWait for a source that may take as long as it works.
const offWaitAny = -1

// offWaitSaid takes the reader's word on a source that is still on, and any other
// word that ends that. m.mu held.
func (m *Manager) offWaitSaid(j *Job, r *Report) {
	if r.Pass != 0 && r.Pass != j.PassNo {
		return
	}
	o := r.OffWait
	if o == nil {
		if r.SourceOff || r.SourceWasOff || r.Progress != nil {
			m.srcShuttingOver(j) // off, or the copy goes on without that
		}
		return
	}
	// Reports can overtake each other: not after the word that it is off, or that
	// it was started again.
	final := j.State == "cutover" && j.final && j.SrcOffFinal == ""
	after := j.CutSrc == "off" && j.srcOffAt.IsZero()
	back := j.SrcBackAsk != nil && !j.SrcBackAsk.Net
	old := j.State == "done" && j.Old.ordered() != nil
	if !final && !after && !back && !old {
		return
	}
	now := m.now().UTC()
	s := j.SrcShutting
	if s == nil {
		s = &SrcShutting{Since: now}
		j.SrcShutting = s
		m.save()
	}
	if since := now.Add(-time.Duration(o.S) * time.Second); since.Before(s.Since) {
		s.Since = since
	}
	s.Heard, s.Works, s.Then, s.Until = now, o.Works, "new-vm", nil
	if o.CutFailed != "" {
		s.CutOrdered, s.CutFailed = nil, o.CutFailed
		m.save()
	}
	then := ""
	if old {
		s.Then = "old"
	}
	if final {
		s.Then = "final-copy"
		if o := j.SrcOffOrder; o != nil && !o.Net {
			o.Ran, o.Still = true, true
		}
		j.srcShutUntil = time.Now().Add(srcShutAllow)
		then = ". The final copy begins when it is off"
		if u := m.offUntil(j); !u.IsZero() {
			s.Until = &u
			then += ", but not after " + clockAt(u)
		}
	}
	if back {
		s.Then = "source"
		j.SrcBackAsk.At = now // its reader is at it (srcBackAgainTick)
		then = ". It is started again as soon as it is off"
	}
	if !s.Works || now.Sub(s.Since) < OffUsual {
		j.offLine(shutsFirst)
		return
	}
	line := offLineLead + clockAt(s.Since) + " and is still on; its system still works"
	if final {
		j.Detail = line + then
	}
	if !s.Said {
		s.Said = true
		if o.Load != "" {
			line += " (" + o.Load + ")"
		}
		m.logEvent(j, line+then, trace.Event{Level: trace.Info, Step: stepOffWait, Ph: trace.PhStart, Msg: line + then, F: trace.F{"told": s.Since, "until": s.Until}})
		m.save()
	}
	m.offHour(j, s, then)
}

// offTellAfter: a source that still works at its shutdown for so long is told to
// somebody.
const offTellAfter = time.Hour

// offHour tells somebody, once for each such wait, that it takes an hour already:
// nobody sits in front of the page for so long, and a person can have the power
// cut. then: for what it is waited. m.mu held.
func (m *Manager) offHour(j *Job, s *SrcShutting, then string) {
	if s.Since.Sub(j.offTold).Abs() < time.Minute {
		s.Told = true // the same wait: its reader was silent meanwhile (srcShutTick)
	}
	if s.Told || m.now().Sub(s.Since) < offTellAfter {
		return
	}
	s.Told, j.offTold = true, s.Since
	m.notify("problem", "source.shutting-down", j, "the source was told to shut down an hour ago and is still on. Its system still works: it may be installing updates"+then+
		`. Wait, or press "Switch it off now" on the machine's page: what its system has not finished is lost then`)
	m.save()
}

// shutsFirst: a machine's line while its source shuts down for the final copy.
// offLineLead: how it begins once that has taken longer than it does as a rule.
const (
	shutsFirst  = "shutting the source down, then the final copy"
	offLineLead = "the source was told to shut down at "
)

// offLine puts now in the place of the line about a source that takes long.
func (j *Job) offLine(now string) {
	if strings.HasPrefix(j.Detail, offLineLead) {
		j.Detail = now
	}
}

// srcShuttingOver: the source is off, or nobody waits for that any more. m.mu held.
func (m *Manager) srcShuttingOver(j *Job) {
	if j.SrcShutting != nil {
		j.SrcShutting = nil
		m.save()
	}
	j.offLine(finalRunning)
}

// srcWentOff: the source is off. The record has how, where its power was cut or it
// took long. m.mu held.
func (m *Manager) srcWentOff(j *Job, cut *PowerCut) {
	s, lvl, line := j.SrcShutting, trace.Info, ""
	switch {
	case cut != nil:
		if j.SrcCut != nil && *j.SrcCut == *cut {
			return // heard before
		}
		j.SrcCut, line = cut, cut.String()
		if cut.Why != platform.CutOrdered {
			lvl = trace.Warn
		}
	case s != nil && s.Said:
		line = "its system ended by itself, " + roundMin(m.now().Sub(s.Since)) + " after it was told to shut down"
	default:
		return
	}
	line = "the source is off: " + line
	m.logEvent(j, line, trace.Event{Level: lvl, Step: stepOffWait, Ph: trace.PhOK, Msg: line, F: trace.F{"cut": cut}})
	m.save()
}

// offTakesLong: the final copy of j reads nothing yet: its source still works at
// its shutdown after the time that this takes as a rule. m.mu held.
func (j *Job) offTakesLong() bool { return j.SrcShutting != nil && j.SrcShutting.Said }

// srcShutTick: its reader says nothing any more of a source that was still on.
// m.mu held.
func (m *Manager) srcShutTick(j *Job) {
	if s := j.SrcShutting; s == nil || m.now().Sub(s.Heard) < offWaitHeard {
		return
	}
	j.offLine(shutsFirst)
	m.srcShuttingOver(j)
	if o := j.SrcOffOrder; o != nil && o.Still {
		was := srcUnheardSaid(o)
		o.Still = false
		j.Detail, _ = putSaid(j.Detail, was, srcUnheardSaid(o))
	}
}

// cutPower: a person orders the power of a source to be cut that was told to shut
// down and is still on. m.mu held.
func (m *Manager) cutPower(j *Job) error {
	s, src := j.SrcShutting, m.Nodes[j.SourceNode]
	if s == nil {
		return errors.New("the source is not being shut down now: hcimig does not cut its power")
	}
	if src == nil || !src.online() {
		return errors.New("the source cannot be switched off from here: its reader is not reporting in. Switch it off on its own platform")
	}
	now := m.now().UTC()
	s.CutOrdered, s.CutFailed = &now, ""
	m.enqueue(src, Command{Cmd: CmdCutPower, Job: j.ID, Pass: j.PassNo})
	j.logStep(trace.Warn, "power.source-cut", trace.PhStart, fmt.Sprintf("a person ordered the power of the source to be cut: it was told to shut down at %s and is still on", clockAt(s.Since)),
		trace.F{"source": src.Name, "told": s.Since, "works": s.Works})
	m.save()
	return nil
}
