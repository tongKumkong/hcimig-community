package manager

// A machine that is copied, or cut over, once more after a cutover that did
// not happen or that waits for a person.
//
// That cutover left two things in the job.
//
//   - Its new VM could still be started from its final copy (cutoverHeld).
//     The next copy writes over that one, so the wait ends with it. Until
//     2026-12-24 it did not: when the next copy failed, the machine counted
//     as one that waits again, and the new VM was started from half a copy
//     as soon as its source was found off.
//   - Its source may still be off, and only the job knows that hcimig took it
//     off (Job.SrcBackAsk, Job.SrcDown, Job.CutSrc). Its reader may have been
//     started anew since: it finds a source that is off and cannot say why,
//     and a source that "was off already" is never started again. So that
//     stays in the job until the source is back; and a cutover that is
//     refused leaves everything as the one before it did.
//
// A final copy that was given up because its source did not report
// (Job.LostPass) may run on there, and end well. The cutover goes on from it
// when the source is heard again (resumeLost), but only as long as the source is
// held as it was for that copy and nobody chose anything else. Until 2026-12-25
// it went on also when the source had been started again, or the services on it,
// or a person had stopped the cutover: what was written in between was missing
// on the new VM.

import (
	"errors"
	"fmt"
	"time"

	"hcimig/internal/trace"
)

// cutLeftOff: j's last cutover took its source off (net: off the network),
// its new VM did not take over, and nothing has put the source back. Only for
// a source that its platform's reader can put back: one that went off from
// inside is on again when it reports. m.mu held.
func (m *Manager) cutLeftOff(j *Job) (net, off bool) {
	net = j.CutSrc == "net-off"
	src, h := m.Nodes[j.SourceNode], j.SourceHold
	switch {
	case !net && j.CutSrc != "off", src == nil, src.VMRef == "", src.AgentFiles != nil:
		return net, false
	case j.SrcStarted != nil, h != nil && h.Untaken, offOrderWaits(j, src), h != nil && h.Why == "failed" && net && len(j.SrcNetCards) == 0:
		return net, false // started by somebody since, or it never went off
	}
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if j.Passes[i].Final {
			return net, !j.Passes[i].GivenUp // given up, or gone back from: dealt with then
		}
	}
	return net, true
}

// stillOurs keeps in the job that hcimig took the source off, for the copy or
// the cutover that begins now: it is put back when that one does not happen
// either (srcBackOnTick). m.mu held.
func (j *Job) stillOurs(net bool, cards []NetCard) {
	if !net {
		j.SrcOffFirst = true
		return
	}
	j.SrcNetOffFirst = true
	if len(cards) > 0 {
		j.SrcNetCards = cards
	}
}

// heldOver: a copy of j starts. A cutover that waited for a person, or whose
// new VM could not be started, is over with it. m.mu held.
func (m *Manager) heldOver(j *Job) {
	if j.SourceHold == nil && j.HookHold == nil && j.StartRefused == "" && j.CutSrc == "" {
		return
	}
	if net, off := m.cutLeftOff(j); off {
		j.stillOurs(net, nil)
	}
	m.offOrderBack(j, m.Nodes[j.SourceNode]) // the order to go off that the source has not taken yet
	if cutoverHeld(j) && !heldBeforeSwitch(j) {
		j.logStep(trace.Info, "cutover.held", trace.PhSkip, "the cutover that waited is over: a new copy starts, and the new VM is not started from the earlier final copy any more", nil)
	}
	j.SourceHold, j.HookHold, j.StartRefused, j.CutSrc = nil, nil, "", ""
}

// lostGone: the copy that was given up is not taken up again, and no try of the
// cutover takes its result from the new VM (Command.Resume).
func (j *Job) lostGone() { j.LostPass, j.FinalID = 0, "" }

// endSoon: how long a reader that is heard again may take to say how its final copy
// ended; endMost: one that says with its polls that it has that copy still (NodeRuns).
var endSoon, endMost = 2 * time.Minute, 15 * time.Minute

// lostFinal: j's last copy is a final one that was given up, and nobody has said how
// it ended.
func (j *Job) lostFinal() bool {
	n := len(j.Passes)
	return j.State == "failed" && j.LostPass != 0 && j.LostPass == j.PassNo && n > 0 && j.Passes[n-1].Final
}

// endComes: the reader of j is heard again and may be about to say how that copy ended.
// Its source is not told to run again before that: the reader of a copy that ended well
// does not do it (endCopyStillRunning in cmd/hcimig), and the cutover can still go
// through. m.mu held.
func (m *Manager) endComes(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	if !j.lostFinal() || src == nil || !src.online() {
		j.endSince = time.Time{}
		return false
	}
	most := endSoon
	if r := src.runs; r != nil {
		if r.Job != j.ID || r.Pass != j.PassNo {
			return false
		}
		most = endMost
	}
	now := m.now()
	if j.endSince.IsZero() {
		j.endSince = now
		j.logStep(trace.Info, "power.source-on", "", fmt.Sprintf("the source's reader is heard again and may still have to say how the final copy ended: the cutover goes on when it ended well. Until then, for %s at the longest, the source stays as it is", most), nil)
	}
	return now.Sub(j.endSince) < most
}

// lostWentOn: the final copy that was given up ended well after all, but its
// source is not held for the rest of the cutover any more, as it was to be, or
// has worked on for longer than a cutover goes on by itself after (heldAutoFor).
// The next try makes a new final copy. m.mu held.
func (m *Manager) lostWentOn(j *Job, r *Report) bool {
	p := j.Passes[len(j.Passes)-1]
	if !r.Done || r.Error != "" || r.Result == nil || j.State != "failed" || r.Pass != j.LostPass || !p.Final {
		return false
	}
	why := m.sourceWentOn(j, p.Start.Add(time.Duration(r.Result.Duration*float64(time.Second))), r.Paused, r.NetShutMS != 0)
	if why == "" {
		return false
	}
	j.lostGone()
	next := "Cut over again"
	if j.RetryAt != nil {
		next = "A new final copy is made at " + clockAt(*j.RetryAt)
	}
	j.logStep(trace.Warn, "pass.resumed", trace.PhSkip, "the source reports again: the final copy that was given up ended well there, but "+why+". What was written to it since that copy is not on the new VM, so the cutover does not go on from it. "+next, trace.F{"pass": j.PassNo})
	m.save()
	return true
}

// sourceWentOn says why too much may be missing on the new VM when it is started
// from the final copy that ended at end and j's source goes off only now ("": not
// so). The source was to be held until it is off and was let go, or it has worked on
// for longer than a cutover goes on by itself after (heldAutoFor). paused, shut: its
// writes are still paused, its network is still shut. m.mu held.
func (m *Manager) sourceWentOn(j *Job, end time.Time, paused, shut bool) string {
	src, on := m.Nodes[j.SourceNode], m.now().Sub(end)
	still := j.SrcOffFirst || j.SrcNetOffFirst || j.SrcWasOff || j.OffBeforeFinal != "" || src != nil && src.Machine != nil && src.Machine.BootImage
	switch {
	case holdPause(j, src) && !paused:
		return "its writes, which were to stay paused until it is off the network, went on meanwhile"
	case netShutFits(j, src, j.after()) && !shut:
		return "its network, which was to stay shut until it is off, was opened meanwhile"
	case !still && j.after() != "keep" && on > heldAutoFor:
		return "it has worked on for " + durWords(on.Seconds(), nil) + " since"
	}
	return ""
}

// stoppedAtSwitch: j's cutover has a whole final copy and stopped before its source was
// told anything: the new VM could not be switched to its own disk, the copied system could
// not be prepared for it, or the services on the source ran again.
func stoppedAtSwitch(j *Job) bool {
	n := len(j.Passes)
	return j.State == "failed" && !cutoverHeld(j) && !startUnknown(j) && j.CutSrc == "" && j.VM != nil &&
		n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK && !j.Passes[n-1].GivenUp
}

// wentOnSince: such a cutover, and why too much may be missing on its new VM by now when
// it goes on from that copy ("": not so). startByHand refuses that once, so the page
// offers a new final copy first. m.mu held.
func (m *Manager) wentOnSince(j *Job) string {
	if j.FromCopy != nil || !stoppedAtSwitch(j) {
		return ""
	}
	end, _ := finalCopyEnd(j)
	return m.sourceWentOn(j, end, j.SrcPaused, j.SrcNetShut != nil)
}

// goOnFromCopy: a person has such a cutover go on from its final copy, with all that
// is left of it. Until 2026-12-25 the new VM was only switched and started: its
// source, which was to go off, worked on beside it. m.mu held; released during the
// platform calls.
func (m *Manager) goOnFromCopy(j *Job) error {
	st, err := m.starterOf(j)
	if err != nil {
		return needsDest(err)
	}
	if !j.Passes[len(j.Passes)-1].Finalized && m.goneAnswersNow(j) {
		return errors.New(j.Detail)
	}
	if ok, err := m.releaseAfterRun(j, true); !ok {
		m.save()
		return err
	}
	j.SrcDown = nil // it is off for this cutover again, not to be put back
	// Nor is its new VM restarted from the image any more (servicesFailed).
	j.GivenUpSwitched, j.ImageAgain, j.ImageTries = false, nil, 0
	m.noteFinalAge(j, "boot")
	p := &j.Passes[len(j.Passes)-1]
	if !p.Finalized && j.StartedAnyway != startedUnfit+notPrepared {
		j.logStep(trace.Warn, "boot.switch-to-disk", "", "a person started the new VM although "+notPrepared+" (everything is copied; the adaptation failed). It may not find its disks or its network", nil)
		j.StartedAnyway = startedUnfit + notPrepared
		j.IntervalMin, j.Guest = 0, guestCleanup(j, m.Nodes[j.SourceNode], p.Finalize)
	}
	end, _ := finalCopyEnd(j)
	waited := m.now().Sub(end)
	p.Held += waited.Seconds()
	j.State, j.Detail, j.FailedStep = "cutover", toOwnDisk, ""
	if j.VM.OwnDisk { // switched already, and perhaps started on the platform since
		m.cutoverFinish(j, p, st, j.Target != nil && j.Target.Pool != "", nil, 0, m.now(), 0, nil, waited)
	} else {
		m.cutoverRest(j, p, m.Nodes[j.SourceNode], waited)
	}
	m.save()
	if j.State == "failed" {
		return errors.New(j.Detail)
	}
	return nil
}

// notPrepared: the adaptation of the copied system failed, inside a sentence.
const notPrepared = "the copied system could not be prepared for the new VM"

// lostOver: something else is to happen (action) with j, whose copy was given up
// while its source did not report. The copy is not taken up again, and the
// source is told to end it when it still runs it. An ordinary copy only when it,
// or trying it again, is stopped; a final one also when another copy starts, the
// new VM is made or started anew for it, or the cutover is put off. Reports
// whether there was one. m.mu held.
func (m *Manager) lostOver(j *Job, action string) bool {
	if j.LostPass == 0 || j.LostPass != j.PassNo || j.State != "failed" || len(j.Passes) == 0 {
		return false
	}
	switch action {
	case "stop", "stop-retry", "pause":
	case "sync", "start", "verify", "provision", "reimage", "put off":
		if !j.Passes[len(j.Passes)-1].Final {
			return false
		}
	default:
		return false
	}
	j.lostGone()
	if src := m.Nodes[j.SourceNode]; src != nil {
		m.enqueue(src, Command{Cmd: "abort", Job: j.ID, Pass: j.PassNo, PersonPause: action == "pause"})
	}
	j.logStep(trace.Info, "pass.stop", trace.PhStart, "the copy that was given up while its source did not report is not taken up again: the source is told to end it, if it still runs it", trace.F{"pass": j.PassNo})
	m.save()
	return true
}

// asItWas: what puts back all that the start of a cutover clears of the one
// before it (cutoverAsked, cutoverBegins, answerBeforeStart), for a cutover
// that is refused. The looks at the source's address begin anew by themselves
// (offWatchTick). Call it before the start, under m.mu.
func (j *Job) asItWas() (back func()) {
	asked, missed, forAt, until := j.CutoverAsked, j.PlanMissed, j.CutoverFor, j.CutoverUntil
	before, later, seen, anyway, final := j.OffBeforeFinal, j.AgentLater, j.AddrSrcSeen, j.StartedAnyway, j.SrcOffFinal
	apart, since, unsure, svcUnsure, answer := j.NetApart, j.SrcWaitSince, j.SrcUnsure, j.SvcUnsure, j.AnswerBefore
	wasOff, onFinal, after, cut, said, started := j.SrcWasOff, j.SrcOnForFinal, j.CutAfter, j.CutSrc, j.SrcOffSaid, j.SrcStarted
	looked, lookUnsure, ask, down, told := j.srcLooked, j.srcLookUnsure, j.SrcBackAsk, j.SrcDown, j.srcToldAt
	off, netOff, cards, order, powerCut := j.SrcOffFirst, j.SrcNetOffFirst, j.SrcNetCards, j.SrcOffOrder, j.SrcCut
	addrs, id := j.SrcAddrsCut, j.SrcMachineID
	shut, keep, stays, tries, why := j.SrcNetShut, j.SrcNetKeep, j.SrcNetStays, j.FinalTries, j.FinalWhy
	old, fromCopy := j.Old, j.FromCopy
	vmAddrs, tools, between, first := j.VMAddrs, j.ToolsReport, j.AnswerBetween, j.lookFirst
	look, drives, udp, users, calls, web, desk := j.NewLook, j.NewDrives, j.ServesUDP, j.Users, j.Calls, j.WebLook, j.Desk
	return func() {
		j.CutoverAsked, j.PlanMissed, j.CutoverFor, j.CutoverUntil = asked, missed, forAt, until
		j.OffBeforeFinal, j.AgentLater, j.AddrSrcSeen, j.StartedAnyway, j.SrcOffFinal = before, later, seen, anyway, final
		j.NetApart, j.SrcWaitSince, j.SrcUnsure, j.SvcUnsure, j.AnswerBefore = apart, since, unsure, svcUnsure, answer
		j.SrcWasOff, j.SrcOnForFinal, j.CutAfter, j.CutSrc, j.SrcOffSaid, j.SrcStarted = wasOff, onFinal, after, cut, said, started
		j.srcLooked, j.srcLookUnsure, j.SrcBackAsk, j.SrcDown, j.srcToldAt = looked, lookUnsure, ask, down, told
		j.SrcOffFirst, j.SrcNetOffFirst, j.SrcNetCards, j.SrcOffOrder, j.SrcCut = off, netOff, cards, order, powerCut
		j.SrcAddrsCut, j.SrcMachineID = addrs, id
		j.SrcNetShut, j.SrcNetKeep, j.SrcNetStays, j.FinalTries, j.FinalWhy = shut, keep, stays, tries, why
		j.Old, j.FromCopy = old, fromCopy
		j.VMAddrs, j.ToolsReport, j.AnswerBetween, j.lookFirst = vmAddrs, tools, between, first
		j.NewLook, j.NewDrives, j.ServesUDP, j.Users, j.Calls, j.WebLook, j.Desk = look, drives, udp, users, calls, web, desk
	}
}
