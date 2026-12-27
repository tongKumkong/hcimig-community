package manager

// Putting back a source that went off for a cutover that did not happen.
//
// The source is shut down, or taken off the network, before the final copy
// (shutfirst.go). When the cutover is over without the new VM taking over,
// nothing serves until the source is back, so the wish to put it back stays
// until it is done:
//
//   - its reader does not report just then (the manager or the reader's
//     computer was restarted, the link is down): the order waits for it, and
//     the machine's line says so and what a person can do meanwhile. Until
//     2026-12-24 the one round of the scheduler that met the silence ended
//     it: a line in the record, and the source stayed off for good;
//   - the order or its answer is lost: it is given again;
//   - nobody heard whether the source went off at all (its reader was started
//     again while it shut the source down): Job.SrcOffOrder;
//   - the reader cannot do it: a person has to, and the machine is among
//     those that need one until the source runs (Job.SrcDown). Where the
//     source's platform did not answer, the order is given again as well.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

var (
	// srcBackAgain: an order to put a source back that nobody answered for
	// this long is given again (the reader starts nothing that runs already).
	srcBackAgain = 5 * time.Minute
	// srcBackTries: how often in all.
	srcBackTries = 6
	// srcBackOld: such an order that nobody was told of (the manager was off
	// for so long, or it is one of a release that did not say it) is not given
	// again after this long: somebody has seen to the source since, and may
	// have shut it down for good.
	srcBackOld = 24 * time.Hour
	// srcBackGrace: how long after its own start the manager waits before it
	// says that a reader does not report: they come back within a minute.
	srcBackGrace = 2 * time.Minute
)

// SrcOffOrder is what a source was told before a final copy, kept until its
// reader's word on it.
type SrcOffOrder struct {
	At  time.Time `json:"at"`
	Net bool      `json:"net,omitempty"` // off the network, not shut down
	// Ran: the source was known to run when it was told.
	Ran bool `json:"ran,omitempty"`
	// Lost: the copy it was given with ended without that word.
	Lost bool `json:"lost,omitempty"`
	// RanOn: its reader said that the shutdown failed and the source ran on. It
	// may go off later all the same.
	RanOn bool `json:"ran_on,omitempty"`
	// Still: its reader says that the source is still at it (offwait.go).
	Still bool `json:"still,omitempty"`
}

// What the machine's line says while the reader of a source that is to be put
// back does not report.
const (
	stillOff       = "The source is still off"
	stillOffNet    = "The source is still off the network"
	srcBackOffWait = stillOff + ": it was shut down, and hcimig cannot start it now, because its reader is not reporting in. It does so as soon as the reader reports; if you need the source sooner, start it on its own platform"
	srcBackCutWait = stillOff + ": its power was cut, and hcimig cannot start it now, because its reader is not reporting in. It does so as soon as the reader reports; if you need the source sooner, start it on its own platform"
	srcBackMayWait = "The source may be off: it was told to shut down, and hcimig cannot start it now, because its reader is not reporting in. It does so as soon as the reader reports; if you need the source sooner, start it on its own platform"
	srcBackNetWait = stillOffNet + ": its network cards were disconnected for the cutover, and hcimig cannot connect them now, because its reader is not reporting in. It does so as soon as the reader reports; if you need the source sooner, connect them on its own platform (the log line of the disconnect names each card and where it was)"
)

// srcUnheardSaid: the source was told to go off and nobody knows whether it
// did, or it is still at it.
func srcUnheardSaid(o *SrcOffOrder) string {
	if o.Net {
		return "the source was told to go off the network before the final copy, and it is not known whether it did: look on its platform whether its network cards are connected"
	}
	if o.Still {
		return srcBackStillSaid
	}
	if o.Ran {
		return "the source was told to shut down before the final copy, and it is not known whether it did: hcimig starts it again if it is off (the log says whether that worked)"
	}
	return "the source was told to shut down before the final copy, and it is not known whether it did: look on its platform whether it runs"
}

// srcOffOrdered: a final copy goes out with the order to shut the source down
// first, or to take it off the network. m.mu held.
func (m *Manager) srcOffOrdered(j *Job, src *Node, net bool) {
	if j.SrcOffFirst || j.SrcNetOffFirst {
		j.SrcOffOrder = nil
		return // an earlier try of this cutover did it, and said so
	}
	if o := j.SrcOffOrder; o != nil && o.Net == net {
		o.Lost, o.RanOn = true, false // the same order again: the word on the first one never came
		return
	}
	j.SrcOffOrder = &SrcOffOrder{At: m.now().UTC(), Net: net, Ran: src != nil && src.Power == "on" && !m.srcKnownOff(j)}
}

// sourceOffSaid takes the reader's word on what it did to the source before
// the final copy. It comes at once and, when it was not heard then, with the
// copy's end (Report.SourceDone). m.mu held.
func (m *Manager) sourceOffSaid(j *Job, r *Report) {
	if r.Pass != 0 && r.Pass != j.PassNo && (j.SrcOffOrder == nil || r.Pass > j.PassNo || j.State == "done") {
		// Late: the copy it belongs to is over, and a later one has said
		// what became of the source, or it is where it belongs.
		return
	}
	// Nobody had said in time whether it went off, and a person was told to look
	// (srcBack): the reader's word is welcome whenever it comes.
	late := j.SrcDown != nil && j.SrcDown.Unsure
	if n := len(j.Passes); !r.Done && !late && j.SrcOffOrder == nil && n > 0 && j.Passes[n-1].Seconds > 0 {
		// Late too: the reader tries this word again beside the copy, with
		// pauses of up to a minute, and the copy's end, which says the same,
		// was heard first. The cutover has gone on from there.
		return
	}
	final := j.final && (r.Pass == 0 || r.Pass == j.PassNo)
	if o := j.SrcOffOrder; o != nil && r.Done && r.SourceDone == "" && !o.Net && r.SourcePowerAt.After(o.At) {
		// A reader from before SourceDone: what it found when it opened the
		// source after the order.
		switch {
		case r.SourcePower == "on":
			j.SrcOffOrder = nil
		case r.SourcePower == "off" && o.Ran:
			r.SourceOff = true
		}
	}
	if final && j.readAtWork(r) {
		// It is told to go off now (sourceOff).
		j.SrcOffFinal, j.SrcOnForFinal = "", true
	}
	if r.SourceDone == "nothing" {
		// Not when it is late, of an earlier try: the later one has its own order.
		// Nor when this try failed, perhaps before it came to the source, and
		// nobody heard what became of the order of the try before.
		if o := j.SrcOffOrder; (r.Pass == 0 || r.Pass == j.PassNo) && (o == nil || !o.Lost || r.Error == "") {
			j.SrcOffOrder = nil
		}
		return
	}
	if r.SourceDone != "" && j.SrcOffOrder == nil && !late && !(final && j.SrcOffFinal == "" && (j.SrcOffFirst || j.SrcNetOffFirst || j.lostFinal())) {
		// Heard before. Not so for a source that an earlier cutover left off
		// (stillOurs), or a copy that was given up: no word on this one's
		// final copy has come yet.
		r.SourceOff, r.SourceWasOff, r.SourceNetOff = false, false, nil
		return
	}
	if o := j.SrcOffOrder; o != nil && r.SourceDone != "" {
		o.RanOn = r.SourceDone == "unsure"
	}
	unheard := j.SrcOffOrder
	if r.SourceOff || r.SourceWasOff || r.SourceNetOff != nil {
		j.SrcOffOrder = nil
	}
	if r.SourceWasOff && unheard != nil && unheard.Lost && unheard.Ran && !unheard.Net {
		r.SourceOff, r.SourceWasOff = true, false
		j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is off: it ran when its reader was told to shut it down at "+clockAt(unheard.At)+", and the word on that was lost. It is taken as shut down for this cutover: hcimig starts it again if the cutover does not happen", trace.F{"before_final": true, "ordered": unheard.At})
	}
	now := m.now().UTC()
	if final && (r.SourceOff || r.SourceWasOff || r.SourceNetOff != nil) {
		j.srcShutUntil, j.progAt = time.Time{}, time.Now() // the copy's own silence counts from here
		if j.State == "cutover" {
			j.Detail = finalRunning + " (the source is off)"
			if r.SourceNetOff != nil {
				j.Detail = finalRunning + " (the source is off the network)"
			}
		}
	}
	if r.SourceOff || r.SourceWasOff {
		m.notePower(m.Nodes[j.SourceNode], true, time.Now())
	}
	if r.SourceOff {
		m.srcWentOff(j, r.SourceCut)
		if final && j.SrcOffFinal == "" {
			j.SrcOffFinal = "off"
		}
		if !j.SrcOffFirst {
			j.SrcOffFirst = true
			j.SrcOffSaid = &now
			m.save()
			m.groupPoke(j)
		}
	}
	if r.SourceWasOff && final && j.SrcOffFinal == "" {
		// The lab, release 144: such a source was not watched while the
		// cutover was held and not looked at before the new VM started;
		// started by hand meanwhile, the new VM was started beside it.
		// (With SrcOffFirst: shut down by hcimig for an earlier try.)
		j.SrcOffFinal, j.SrcWasOff = "off", !j.SrcOffFirst
		j.SrcOffSaid = &now
		m.save()
	}
	if r.SourceNetOff != nil {
		// A second try of the final copy finds the cards disconnected
		// already and names none: what the first one named is kept.
		j.SrcNetOffFirst = true
		if final && j.SrcOffFinal == "" {
			j.SrcOffFinal = "net-off"
		}
		if j.SrcOffSaid == nil {
			j.SrcOffSaid = &now
		}
		j.tookCards(r.SourceNetOff.Cards)
		m.save()
		m.groupPoke(j)
	}
}

// tookCards adds network cards that a reader disconnected for j's cutover to those
// known. m.mu held.
func (j *Job) tookCards(cards []NetCard) {
	for _, c := range cards {
		known := false
		for _, k := range j.SrcNetCards {
			known = known || k.ID == c.ID
		}
		if !known {
			j.SrcNetCards = append(j.SrcNetCards, c)
		}
	}
}

// readAtWork: r ends a good final copy of a source that was taken off before,
// by an earlier try of this copy or for an earlier cutover (stillOurs), or was
// found off then, and that ran again when this copy read it: somebody started
// it, or it was just coming back, and it could not be taken off once more. Its
// reader says so with "unsure", with the VM's power where it asks for that, or
// by having no word at all on what became of the source in this cutover: one of
// the release before tells the manager only of a source that did go off. m.mu
// held.
func (j *Job) readAtWork(r *Report) bool {
	if !r.Done || r.Error != "" || r.SourceOff || r.SourceWasOff || r.SourceNetOff != nil {
		return false
	}
	off := j.SrcOffFirst || j.SrcWasOff
	if !off && !j.SrcNetOffFirst {
		return false
	}
	switch r.SourceDone {
	case "unsure":
		return true
	case "nothing":
		return j.SrcOffFinal == "" || j.SrcNetOffFirst || r.SourcePower == "on"
	case "":
		return j.SrcOffFinal == "" || off && r.SourcePower == "on" && j.SrcOffSaid != nil && r.SourcePowerAt.After(*j.SrcOffSaid)
	}
	return false
}

// wentBackNow: j is as a person left it by going back after its cutover.
func wentBackNow(j *Job) bool {
	return j.Back != nil && j.State == "failed" && j.FailedStep == stepGoBack
}

// wentBack: wentBackNow, by the machine's id.
func (m *Manager) wentBack(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	return j != nil && wentBackNow(j)
}

// onlyThere: why the new VM of a machine is not deleted together with those of others.
const onlyThere = "a person went back after its cutover, and what was written on its new VM in between is only there: delete that VM with this machine alone, on its own page"

// saySource puts now where j's line says old of its source, as a sentence of
// its own or within one; a line that does not speak of the source gets it as
// its last sentence. The record of a going back says the same; byHand: a person
// has to do something about the source, or look at it.
func (j *Job) saySource(old, now string, byHand bool) {
	if b := j.Back; wentBackNow(j) && b != nil {
		more := ""
		if i := strings.Index(b.Source, svcLeftMark); i >= 0 {
			more = b.Source[i:]
		}
		b.Source, b.ByHand = sentenceStart(now)+more, more != "" || byHand
	}
	if line, ok := putSaid(j.Detail, old, now); ok {
		j.Detail = line
	} else if _, there := putSaid(j.Detail, now, now); !there {
		j.Detail = strings.TrimSuffix(j.Detail, ".")
		if j.Detail != "" {
			j.Detail += ". "
		}
		j.Detail += sentenceStart(now)
	}
}

// putSaid puts now in the place of old in line, where old stands as a
// sentence of its own or within one, with the first letter that fits there.
func putSaid(line, old, now string) (string, bool) {
	if old == "" {
		return line, false
	}
	i := strings.Index(line, old)
	if i < 0 {
		i = strings.Index(line, sentenceStart(old))
	}
	if i < 0 && strings.HasPrefix(old, "The ") {
		i = strings.Index(line, "the "+old[4:])
	}
	if i < 0 {
		return line, false
	}
	if i == 0 || strings.HasSuffix(line[:i], ". ") {
		now = sentenceStart(now)
	} else if strings.HasPrefix(now, "The ") {
		now = "the " + now[4:]
	}
	return line[:i] + now + line[i+len(old):], true
}

// SrcDown: a cutover that did not happen left the source off, or off the
// network (Net), and a person should know: its reader does not report (Wait:
// hcimig puts it back as soon as it does), could not put it back or did not
// answer, or nobody knows whether the source went off (Unsure). Its machine
// is among those that need a person (jobRow, cause source-off) until the
// source runs again: its reader says so, or its platform, which is asked
// about once a minute (srcWatchTick), or its next cutover begins. Said: what
// the machine's line says.
type SrcDown struct {
	At     time.Time `json:"at"`
	Net    bool      `json:"net,omitempty"`
	Wait   bool      `json:"wait,omitempty"`
	Unsure bool      `json:"unsure,omitempty"`
	Said   string    `json:"said,omitempty"`
}

// srcDown sets that state; since when is kept from the first. m.mu held.
func (m *Manager) srcDown(j *Job, d SrcDown) {
	d.At = m.now().UTC()
	if j.SrcDown != nil {
		d.At = j.SrcDown.At
	}
	if j.SrcDown == nil || *j.SrcDown != d {
		j.wrongs++
	}
	j.SrcDown = &d
}

// srcSays puts now on j's line as what it says of the source, in place of
// what it said before (old, where nothing kept that); byHand as in saySource.
// m.mu held.
func (j *Job) srcSays(old, now string, byHand bool) {
	if a := j.SrcBackAsk; a != nil {
		if a.Said != "" {
			old = a.Said
		}
		a.Said = now
	}
	if d := j.SrcDown; d != nil {
		if d.Said != "" {
			old = d.Said
		}
		d.Said = now
	}
	j.saySource(old, now, byHand)
}

// srcBackOnTick puts back the sources that were shut down, or taken off the
// network, for a cutover that is over without having happened. A cutover
// that waits for a person is not over: its source stays as it is
// (srcHeldText). m.mu held.
func (m *Manager) srcBackOnTick() {
	for _, j := range m.Jobs {
		m.srcShutTick(j)
		m.srcBackAgainTick(j)
		m.srcBackDue(j)
	}
}

// srcBackDue puts back the source of j when its cutover is over. The restart of a new VM
// from the image after a cutover that was given up takes a minute or two and is not waited
// for: nothing of its own system runs in it. m.mu held.
func (m *Manager) srcBackDue(j *Job) {
	if !j.srcAway() || j.State == "cutover" || j.State == "syncing" || j.RetryAt != nil || j.busy != "" && !j.GivenUpSwitched || j.Stopping != nil {
		return
	}
	if cutoverHeld(j) || handOverOpen(j) || startUnknown(j) {
		return // a person decides; what is known of the source is kept for that
	}
	if m.endComes(j) {
		return // the cutover may still go through
	}
	if m.groupKeepsSourceOff(j) {
		// Its application group's cutover is not decided yet: the
		// sources of a group come back together, in start order, when
		// a person gives the cutover up (appgroupcut.go).
		return
	}
	m.srcBack(j)
}

// srcAway: j's source is off, or off the network, for its cutover, or may be, and hcimig
// is to put it back when that does not happen.
func (j *Job) srcAway() bool { return j.SrcOffFirst || j.SrcNetOffFirst || j.SrcOffOrder != nil }

// srcBack: j's cutover is over and its source is, or may be, off. m.mu held.
func (m *Manager) srcBack(j *Job) {
	if j.State == "done" {
		// The cutover happened: the source stays off, or off the network.
		j.SrcOffFirst, j.SrcNetOffFirst, j.SrcOffOrder, j.SrcDown = false, false, nil, nil
		return
	}
	j.FinalID = "" // from here on the source may write: the next try makes a copy of its own
	lead := "the cutover did not happen"
	if wentBackNow(j) {
		lead = leadGoingBack
	}
	asked, wait, how := srcBackOffSaid, srcBackOffWait, trace.F(nil)
	if j.SrcCut != nil {
		wait = srcBackCutWait
	}
	var unheard *SrcOffOrder
	if o := j.SrcOffOrder; o != nil {
		if said := srcUnheardSaid(o); o.Net || !o.Ran {
			j.SrcOffOrder = nil
			m.srcDown(j, SrcDown{Net: o.Net, Unsure: true, Said: said})
			j.logStep(trace.Warn, "power.source-on", "", lead+": "+said, trace.F{"ordered": o.At, "how": map[bool]string{true: "disconnect", false: "shutdown"}[o.Net]})
			j.saySource(said, said, true)
			m.save()
		} else {
			// It ran when it was told to shut down. Its reader looks first,
			// and starts nothing that runs. (The order stays until then: its
			// reader's word may still come.)
			unheard, wait = o, srcBackMayWait
			if o.Still {
				asked = srcBackStillSaid
			}
			if !j.SrcOffFirst {
				j.SrcOffFirst = true
				j.saySource(said, asked, false) // from here on its reader's answer replaces that
			}
		}
		if !j.SrcOffFirst && !j.SrcNetOffFirst {
			return
		}
	}
	// Both only when it was shut down while its cards were still off from the
	// cutover before (stillOurs): it is started first, and they are connected
	// when that is answered.
	net := !j.SrcOffFirst
	if a := j.SrcBackAsk; a != nil && a.Net != net {
		return
	}
	if net {
		asked, wait, how = srcBackNetSaid, srcBackNetWait, trace.F{"how": "reconnect"}
	}
	src := m.Nodes[j.SourceNode]
	if src == nil || net && len(j.SrcNetCards) == 0 {
		said := stillOff + ": hcimig no longer has a way to it. Start it on its own platform"
		switch {
		case net && src != nil:
			said = stillOffNet + ": hcimig has no record of which of its network cards it disconnected. Connect them on its own platform"
		case net:
			said = stillOffNet + ": hcimig no longer has a way to it. Connect its network cards on its own platform (the log line of the disconnect names each card and where it was)"
		}
		j.putBack(net)
		m.srcDown(j, SrcDown{Net: net, Said: said})
		j.logStep(trace.Warn, "power.source-on", "", lead+": "+said, how)
		j.saySource(asked, said, true)
		m.save()
		return
	}
	if !src.online() {
		// Said once; the wish stays, and is done when the reader reports.
		if j.SrcDown != nil && j.SrcDown.Wait || m.now().Sub(m.upSince) < srcBackGrace {
			return
		}
		m.srcDown(j, SrcDown{Net: net, Wait: true, Unsure: !net && unheard != nil, Said: wait})
		j.logStep(trace.Warn, "power.source-on", "", lead+": "+wait, how)
		j.saySource(asked, wait, true)
		m.save()
		return
	}
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK && !j.Passes[n-1].GivenUp {
		// The source works on from here: its new VM is not started from that
		// copy any more, and what was half done to it is taken back.
		j.Passes[n-1].GivenUp = true
		if j.FailedStep == "boot.switch-to-disk" || j.VM != nil && j.VM.OwnDisk {
			m.givenUpReimage(j, "its cutover did not happen, and its source works on", "power.source-on", nil)
		}
	}
	back := ""
	if d := j.SrcDown; d != nil && d.Wait {
		back = " (its reader reports again; it had not since " + clockAt(d.At) + ")"
	}
	j.srcSays(wait, asked, false)
	j.SrcDown = nil
	if net {
		cards := j.SrcNetCards
		m.enqueue(src, Command{Cmd: "reconnect-source", Job: j.ID, Pass: j.PassNo, Cards: cards})
		j.logStep(trace.Info, "power.source-on", trace.PhStart, lead+": the source, which was taken off the network for this cutover, is asked to have its network cards connected again by its reader"+back, trace.F{"source": src.Name, "how": "reconnect", "cards": len(cards)})
		m.srcBackAsked(j, lead, asked, true, cards)
	} else {
		was := ": the source, which was " + j.switchedOff() + " for this cutover, is asked to start again by its reader"
		if unheard != nil {
			was = ": the source, which was told to shut down for this cutover, is started again by its reader if it is off or goes off"
		}
		m.enqueue(src, startSource(j, j.PassNo, unheard))
		j.logStep(trace.Info, "power.source-on", trace.PhStart, lead+was+back, trace.F{"source": src.Name})
		m.srcBackAsked(j, lead, asked, false, nil)
		j.SrcBackAsk.Unheard = unheard
	}
	j.putBack(net)
	m.save()
}

// putBack: the source is told to run again (net: to have its network cards
// connected), or a person is. m.mu held.
func (j *Job) putBack(net bool) {
	if net {
		j.SrcNetOffFirst, j.SrcNetCards = false, nil
	} else {
		j.SrcOffFirst, j.SrcOffOrder = false, nil
	}
}

// startSource is the order to start the source of j again. unheard: the order to
// shut it down before, of whose end nobody heard: one that runs is watched for that
// first, for as long as its system works. m.mu held.
func startSource(j *Job, pass int, unheard *SrcOffOrder) Command {
	c := Command{Cmd: "start-source", Job: j.ID, Pass: pass}
	if unheard != nil {
		c.OffWait = offWaitAny
	}
	return c
}

// srcBackAgainTick gives an order to put a source back again when nobody
// answered it: it, or its answer, went lost with a restart or a connection.
// m.mu held.
func (m *Manager) srcBackAgainTick(j *Job) {
	a := j.SrcBackAsk
	if j.State == "done" {
		// A later cutover happened: the source stays where that put it.
		j.SrcBackAsk, j.SrcDown = nil, nil
		return
	}
	if a == nil || j.State == "cutover" || j.State == "syncing" || m.now().Sub(a.At) < srcBackAgain {
		return
	}
	what, cmd := "start it again", startSource(j, a.Pass, a.Unheard)
	if a.Net {
		what, cmd = "connect its network cards again", Command{Cmd: "reconnect-source", Job: j.ID, Pass: a.Pass, Cards: a.Cards}
	}
	src := m.Nodes[j.SourceNode]
	old := j.SrcDown == nil && m.now().Sub(a.At) > srcBackOld
	if !old && (src == nil || !src.online()) {
		if j.SrcDown == nil && m.now().Sub(m.upSince) >= srcBackGrace {
			said := "The source may still be off: its reader was told to start it again and stopped reporting before it said that it did"
			if a.Net {
				said = "The source may still be off the network: its reader was told to connect its network cards again and stopped reporting before it said that it did"
			}
			said += ". It is told again as soon as it reports; until then look at the source on its own platform"
			m.srcDown(j, SrcDown{Net: a.Net, Wait: true, Said: a.Said})
			j.srcSays("", said, true)
			j.logStep(trace.Warn, "power.source-on", "", a.Lead+": "+said, nil)
			m.save()
		}
		return
	}
	if a.Tries++; old || a.Tries >= srcBackTries {
		said := ""
		switch at := stamp(a.At); { // whole sentences: the console has each in Thai (core.js, SAID)
		case old && a.Net:
			said = "The source may still be off the network: its reader was told to connect its network cards again on " + at + " and never said whether it did; it is not told again so long after"
		case old:
			said = "The source may still be off: its reader was told to start it again on " + at + " and never said whether it did; it is not told again so long after"
		case a.Net:
			said = fmt.Sprintf("The source may still be off the network: its reader was told %d times to connect its network cards again and never said whether it did", a.Tries)
		default:
			said = fmt.Sprintf("The source may still be off: its reader was told %d times to start it again and never said whether it did", a.Tries)
		}
		said += ". Look at the source on its own platform, and do it there if it is still needed"
		m.srcDown(j, SrcDown{Net: a.Net, Said: a.Said})
		j.srcSays("", said, true)
		j.SrcBackAsk = nil
		j.logStep(trace.Warn, "power.source-on", trace.PhFail, a.Lead+": "+said, trace.F{"by_hand": true})
		m.save()
		return
	}
	why := fmt.Sprintf("the source's reader was told to %s and did not say within %s whether it did: it is told once more", what, srcBackAgain)
	if a.Silent {
		why = "the source's platform did not answer when the source's reader was to " + what + ": it is told once more"
	}
	a.At, a.Silent = m.now().UTC(), false
	m.enqueue(src, cmd)
	m.srcDown(j, SrcDown{Net: a.Net, Said: a.Said})
	j.srcSays("", map[bool]string{true: srcBackNetSaid, false: srcBackOffSaid}[a.Net], false)
	j.logStep(trace.Info, "power.source-on", trace.PhStart, a.Lead+": "+why, trace.F{"try": a.Tries + 1})
	m.save()
}

// srcDownLooked takes what the platform says of a source that a person was
// told of (SrcDown). m.mu held.
func (m *Manager) srcDownLooked(j *Job, l *SourceLook) {
	d, kind := j.SrcDown, "off"
	if d.Net {
		kind = "net-off"
	}
	switch v, _ := lookSays(kind, l); {
	case v == "ran" && j.SrcBackAsk != nil && j.SrcBackAsk.Unheard != nil:
		// It may be at its shutdown yet: its reader watches it for that.
	case v == "ran":
		said := "The source runs (its platform says so"
		if l.Since != nil {
			said += ", since " + clockAt(*l.Since)
		}
		if d.Net {
			said = "The source is connected to the network (its platform says so"
		}
		m.srcUp(j, said+"). Check that its application answers")
	case v == "off" && d.Unsure && j.SrcBackAsk == nil && !d.Wait:
		// It was not known whether it went off: now it is.
		d.Unsure = false
		said := "The source is off (its platform says so). hcimig does not know whether it ran before the cutover, so it does not start it: start it on its own platform if it is wanted"
		if d.Net {
			said = "The source is off the network (its platform says that none of its network cards is connected), and hcimig has no record of which cards were. Connect them on its own platform"
		}
		j.srcSays("", said, true)
		j.logStep(trace.Warn, "power.source-on", "", said, trace.F{"by_hand": true})
		m.save()
	}
}

// srcUp: the source that was off after a cutover that did not happen runs
// again. said: what the line says from now on. m.mu held.
func (m *Manager) srcUp(j *Job, said string) {
	if j.SrcDown == nil {
		return
	}
	j.srcSays("", said, false)
	j.putBack(j.SrcDown.Net)
	j.SrcDown, j.SrcBackAsk = nil, nil
	j.lostGone()
	j.logStep(trace.Info, "power.source-on", trace.PhOK, said, nil)
	m.save()
}
