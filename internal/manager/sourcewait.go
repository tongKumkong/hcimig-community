package manager

// A copy that waits for its source to be free.
//
// A source is not always ready for the next copy when the manager is:
//
//   - A copy was stopped and the source has not said within stopWait that it
//     ended it. It still does: a shadow copy, snapshot or checkpoint that is
//     being made cannot be interrupted, and removing one takes its time. A
//     site, 2026-12-23: a copy of a large file server stopped at 13:50:50,
//     the source free at 13:53:24. The update that its agent was asked for in
//     between was answered "not now" and not asked for again for an hour; a
//     copy ordered in between ended "still busy with the previous pass" and
//     was not tried again.
//   - A source answers the order of a copy with SourceBusy: an earlier one
//     that the manager does not count any more still runs there, or still
//     releases what it held (a Hyper-V merge can take an hour).
//   - The agent is updating itself (agentupdate.go).
//   - The program that reads the source ended a moment ago, or lost its line
//     (left).
//   - The source is still off for a cutover that did not happen
//     (sourceComesBack).
//   - What an earlier migration of the same Nutanix VM kept on the cluster is
//     being removed (keptGate).
//
// In all of these the copy waits, says for what, and starts by itself when the
// source is free: at once when the source says so (the end of that copy, or
// a new run of its program), and otherwise by asking again every
// sourceAskAgain. An order the source refused is withdrawn: nothing was read
// for it. A cutover waits the same way, as one planned for now (PlanWait).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

var (
	// sourceAskAgain: a source that was busy is asked for the copy again
	// this long after its last word, when it does not say itself that it is
	// free.
	sourceAskAgain = 2 * time.Minute
	// sourceEndingMax: how long a source that says nothing more counts as
	// ending its copy. Its own limit for that is shorter (cmd/hcimig,
	// abortGrace and openGrace).
	sourceEndingMax = 15 * time.Minute
)

// srcEnding: a source that still ends an earlier copy (Node.ending).
type srcEnding struct {
	job   string    // that copy's job
	pass  int       // its number; 0: a copy the manager does not know
	since time.Time // since when: the stop was asked, or the source first said that it is busy
	asked time.Time // the source's last word on it, or when the manager stopped waiting for one
	busy  bool      // the source said that it is busy; false: only a stop it has not confirmed
	said  string    // with what, in its words
}

// errSourceGate: a cutover that must wait for its source (startCutover makes
// it a cutover planned for now).
type errSourceGate string

func (e errSourceGate) Error() string { return string(e) }

// sourceEnds: j's source was told to end its copy and has not said yet that
// it did. m.mu held.
func (m *Manager) sourceEnds(j *Job) {
	n := m.Nodes[j.SourceNode]
	if n == nil {
		return
	}
	now := m.now()
	e := &srcEnding{job: j.ID, pass: j.PassNo, since: now, asked: now}
	if j.Stopping != nil {
		e.since = j.Stopping.At
	}
	n.ending = e
}

// sourceEnding: n still ends an earlier copy, as far as is known. m.mu held.
func (m *Manager) sourceEnding(n *Node) bool {
	if n.ending != nil && m.now().Sub(n.ending.asked) >= sourceEndingMax {
		n.ending = nil // nothing more was heard: it counts as free
	}
	return n.ending != nil
}

// sourceGate: why a copy from src has to wait ("": it can be ordered), and
// what a copy does then. m.mu held.
func (m *Manager) sourceGate(src *Node) (why, then string) {
	if m.sourceEnding(src) && m.now().Sub(src.ending.asked) < sourceAskAgain {
		e := src.ending
		then = "this copy starts by itself when the source is free"
		if e.busy {
			with := ""
			if e.said != "" {
				with = " (" + e.said + ")"
			}
			return fmt.Sprintf("the source %s is still busy with an earlier copy%s", src.Name, with), then
		}
		return fmt.Sprintf("the source %s is still ending the copy that was stopped at %s (making or removing a shadow copy, snapshot or checkpoint can take minutes)", src.Name, clockAt(e.since)), then
	}
	if why := m.keptGate(src); why != "" {
		return why, "this copy starts by itself after that"
	}
	return m.agentUpdateGate(src)
}

// left: the program that reads n ended, or its line did; "" when nothing says
// so. It asks for work without a pause, so that is known at once by a call that
// is cut and has none after it. A copy ordered then stood as running with
// nothing read, until the source had been silent for three minutes, and
// failed. Not for a PC (away.go), nor for a VM read from outside, whose reader
// hcimig starts again (readerback.go).
func (n *Node) left() string {
	at := n.cutAt
	if !n.stopped.IsZero() && !n.online() {
		at = n.stopped // it said so
	} else if n.LastSeen.After(at) {
		return ""
	}
	if at.IsZero() || aPC(n) || n.VMRef != "" {
		return ""
	}
	return fmt.Sprintf("the hcimig that reads %s was ended, or lost its connection, at %s", n.Name, clockAt(at))
}

// sourceComesBack: a copy of j that belongs to no cutover is to start while
// its source is off, or off the network, for one that did not happen. The
// source comes first: its reader ends a copy that runs before it puts the
// source back, so the order for that waits until a copy is over (orderStands),
// and the source would stay off for as long as the copy takes. why: what the
// copy waits for until the reader has answered, or a person was told that it
// does not ("": for nothing). m.mu held.
func (m *Manager) sourceComesBack(j *Job) (why string) {
	if m.groupKeepsCopies(j) {
		return "" // the group's cutover goes on, or gives its sources back itself
	}
	m.heldOver(j)
	if j.SrcOffFirst || j.SrcNetOffFirst || j.SrcOffOrder != nil {
		m.srcBack(j)
	}
	switch a := j.SrcBackAsk; {
	case a == nil:
		return ""
	case a.Net:
		return "the network cards of the source are being connected again after the cutover that did not happen"
	case j.SrcShutting != nil:
		return "the source is still shutting down for the cutover that did not happen, and is started again as soon as it is off"
	}
	return "the source is being started again after the cutover that did not happen"
}

// waitForSource: a copy of j waits because of why; then: when it starts.
// m.mu held.
func (m *Manager) waitForSource(j *Job, why, then string) {
	line := "waits: " + why + "; " + then
	if j.SourceWait == nil {
		now := m.now().UTC()
		j.SourceWait = &now
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "copy.wait-source", Ph: trace.PhStart, Msg: "this copy " + line})
		m.save()
	}
	if j.Detail != line {
		j.Detail = line
		m.save()
	}
}

// waitsAnew: a copy that waited when the manager stopped waits on. Its time
// starts again: nothing could report in meanwhile. A copy that waited for
// its source keeps its time (nothing is given up there, sourceWaitLook).
func waitsAnew(j *Job) {
	for _, w := range []**time.Time{&j.CollectorWait, &j.ReaderWait} {
		if *w != nil {
			now := time.Now()
			*w = &now
		}
	}
}

// copyStands: a copy of j was asked for and has not begun: it waits its turn, or
// for its source, its collector or its reader. m.mu held.
func copyStands(j *Job) bool {
	return j.QueuedAt != nil || j.SourceWait != nil || j.CollectorWait != nil || j.ReaderWait != nil
}

// waitOver: no copy of j waits for its source, its collector or its reader
// any more; a line that said so goes with it. m.mu held.
func waitOver(j *Job) bool {
	if j.SourceWait == nil && j.CollectorWait == nil && j.ReaderWait == nil {
		return false
	}
	reader := j.ReaderWait != nil
	j.SourceWait, j.CollectorWait, j.ReaderWait = nil, nil, nil
	if strings.HasPrefix(j.Detail, "waits: ") || reader && strings.HasSuffix(j.Detail, readerStarts) || strings.HasPrefix(j.Detail, "the collector ") {
		j.Detail = ""
	}
	return true
}

// sourceWaitTick starts the copies whose source is free again. m.mu held.
func (m *Manager) sourceWaitTick() {
	for _, j := range m.Jobs {
		m.sourceWaitLook(j)
	}
}

// startWaited starts the copy of j that waited for its source, its reader or its collector. Where not
// enough time is left for it before its planned cutover, it waits for that as one from a line does
// (cutoverTurn): the cutover would wait for it, and be given up an hour later. m.mu held.
func (m *Manager) startWaited(j *Job) error {
	if m.copyTooLate(j, m.now()) == nil {
		return m.startPass(j, false)
	}
	if j.QueuedAt == nil {
		j.intoLine(m.now())
	}
	m.cutoverTurn(j)
	return nil
}

func (m *Manager) sourceWaitLook(j *Job) {
	// A copy that also waits its turn, or whose automatic try is due, is
	// started there (queueTick, runRetry).
	if j.SourceWait == nil || j.Paused || j.busy != "" || j.QueuedAt != nil || j.RetryAt != nil {
		return
	}
	switch j.State {
	case "ready", "synced", "failed":
	default:
		j.SourceWait = nil
		return
	}
	src := m.Nodes[j.SourceNode]
	if src != nil {
		if why, then := m.sourceGate(src); why != "" {
			m.waitForSource(j, why, then)
			return
		}
	}
	if m.waitsOn(j) || m.mayGoOn(j) {
		return
	}
	since := *j.SourceWait
	if !m.notThere(j) && (m.now().Sub(since) < sourceEndingMax || src != nil && src.left() != "" || firstWaits(j)) {
		if src == nil || !src.online() {
			return // its program may be starting again
		}
		if rcv := m.Nodes[j.Receiver]; rcv != nil && !rcv.online() {
			m.waitForSource(j, vmSilent, startsBack)
			return
		}
	}
	if err := m.startWaited(j); err != nil {
		j.SourceWait = nil
		j.noCutoverAfter()
		j.Detail = "the copy that waited for its source could not start: " + err.Error()
		j.logStep(trace.Warn, "copy.wait-source", trace.PhFail, j.Detail, nil)
		m.save()
		return
	}
	if j.State == "syncing" {
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "copy.wait-source", Ph: trace.PhOK, Msg: fmt.Sprintf("the source is free after %s: the copy that waited for it starts", m.now().Sub(since).Round(time.Second))})
	}
}

// firstWaits: j was told with its set-up to start by itself ("Save and start") and has
// copied nothing yet. Its first copy waits for a source that is away as long as it takes:
// nobody comes back only to press a button. m.mu held.
func firstWaits(j *Job) bool { return j.AutoStart && len(j.Passes) == 0 }

// sourceWord: what a report says about an earlier copy the source still
// ended. Called when the rest of the report is dealt with. m.mu held.
func (m *Manager) sourceWord(n *Node, j *Job, r *Report) {
	e := n.ending
	if e == nil || strings.HasPrefix(r.Error, SourceBusy) {
		return
	}
	switch {
	case r.Done && (r.Pass == 0 || r.Pass >= e.pass):
		how := fmt.Sprintf("the source said, %s after the stop, that it ended the copy and released what it held for it: it is free again", m.now().Sub(e.since).Round(time.Second))
		if e.pass == 0 {
			how = "the source said that its earlier copy is over: it is free again"
		}
		m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.stop", Ph: trace.PhOK, Msg: how, F: trace.F{"pass": r.Pass}})
		m.sourceFree(n)
	case r.Progress != nil && r.Pass == j.PassNo && (j.State == "syncing" || j.State == "cutover"):
		n.ending = nil // it runs the new one
	}
}

// sourceFree: the source can take orders again. An agent older than the
// manager updates itself first: the copy that waits then runs on the new
// one. m.mu held.
func (m *Manager) sourceFree(n *Node) {
	n.ending = nil
	if n.Kind == "agent" {
		m.autoUpdateAgent(n)
	}
	m.sourceWaitOf(n)
}

// sourceWaitOf starts the copy that waits for n, if one does. m.mu held.
func (m *Manager) sourceWaitOf(n *Node) {
	for _, j := range m.Jobs {
		if j.SourceNode == n.ID && j.SourceWait != nil {
			m.sourceWaitLook(j)
		}
	}
}

// sourceRefused: the source answered the order of a copy that it is still
// busy (SourceBusy). It read nothing and changed nothing for it: the order is
// withdrawn, the machine is what it was before, and the copy, or the
// cutover, starts by itself when the source is free. Reports whether it did
// so; a final copy that takes up an earlier one again, and one of a group
// that is cutting over, are failures as before (the group holds for a
// person). m.mu held.
func (m *Manager) sourceRefused(j *Job, n *Node, r *Report) bool {
	if !r.Done || !strings.HasPrefix(r.Error, SourceBusy) || r.Pass == 0 || r.Pass != j.PassNo || len(j.Passes) == 0 || j.busy != "" || j.Stopping != nil ||
		j.State != "syncing" && j.State != "cutover" {
		return false
	}
	final := j.Passes[len(j.Passes)-1].Final
	if final && (j.RetryFinal || m.groupKeepsCopies(j)) {
		return false
	}
	now := m.now()
	said := strings.TrimPrefix(strings.TrimPrefix(r.Error, SourceBusy), ": ")
	if n.ending == nil {
		n.ending = &srcEnding{job: j.ID, since: now}
	}
	n.ending.asked, n.ending.busy, n.ending.said = now, true, said
	j.unstart()
	m.jt(j).Log(trace.Event{Level: trace.Info, Step: "pass.start", Ph: trace.PhSkip, Msg: "the source could not take this copy yet: " + r.Error + ". Nothing was read or changed for it", F: trace.F{"final": final}})
	why, then := m.sourceGate(n)
	if !final {
		m.waitForSource(j, why, then)
		return true
	}
	if j.State == "synced" {
		m.cutoverWaits(j, now, why)
		return true
	}
	j.Detail = cutoverNotNow(why)
	j.logStep(trace.Warn, "cutover.wait-source", trace.PhSkip, j.Detail, nil)
	return true
}

// unstart: nobody has begun the copy of j that counts as running: j is what it was
// before that copy was ordered. m.mu held.
func (j *Job) unstart() {
	j.backBeforePass()
	j.Passes = j.Passes[:len(j.Passes)-1]
	j.PassNo--
	j.final, j.Progress, j.LinkTrouble, j.Detail = false, nil, nil, ""
	j.RetryNo, j.RetryMax, j.RetryAt, j.RetryFinal, j.RetryWhy = 0, 0, nil, false, ""
}

// cutoverWaits: the cutover that was asked for starts by itself when its
// source is free: a cutover planned for now, which a person can take back
// like any planned one. m.mu held.
func (m *Manager) cutoverWaits(j *Job, now time.Time, why string) {
	waitOver(j) // a copy that waited: the cutover makes the copy it needs
	j.waitsToCutOver(now, why)
	j.logStep(trace.Info, "cutover.wait-source", trace.PhStart, "the cutover waits: "+why+". It starts by itself as soon as that is over, until "+clockAt(now.Add(cutoverPlanGrace)), nil)
	m.save()
}

// cutoverNotNow: a machine without a good copy has no planned cutover to
// wait with; a person asks again.
func cutoverNotNow(why string) string {
	return "the cutover was not started, and nothing was changed: " + why + ". Ask for it again in a few minutes"
}

// updatePutOff: an agent that was asked to update itself runs a copy the
// manager does not count: the try does not count either, and it is asked
// again when the source is free. m.mu held.
func (m *Manager) updatePutOff(n *Node, said string) {
	now := m.now()
	if n.ending == nil {
		n.ending = &srcEnding{since: now}
	}
	n.ending.asked, n.ending.busy, n.ending.said = now, true, said
	if u := n.Updating; u != nil {
		if u.Tries--; u.Tries <= 0 {
			n.Updating = nil
		} else {
			u.At = time.Time{}
		}
	}
	m.tr.Event(trace.Info, "agent.update", fmt.Sprintf("the agent %s updates itself later: %s", n.Name, said), trace.F{"node": n.Name, "node_id": n.ID})
}

// sourceGated: err is a cutover's wait for its source. m.mu held.
func (m *Manager) sourceGated(j *Job, now time.Time, err error) (bool, error) {
	var g errSourceGate
	if !errors.As(err, &g) || j.CutoverPlan != nil {
		return false, err
	}
	if j.State != "synced" {
		return true, errors.New(cutoverNotNow(string(g)))
	}
	m.cutoverWaits(j, now, string(g))
	return true, nil
}
