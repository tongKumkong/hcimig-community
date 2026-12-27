package manager

// Going back after a cutover, and the hold of a wave.
//
// hcimig never undoes a cutover by itself. A person may: the action
// "go-back" on a machine whose cutover is done (the machine's name typed
// as its argument). It does, in this order:
//
//  1. Powers the new VM off through its platform. The VM is not deleted
//     and its disks are not touched: what was written on it since the
//     cutover stays there, and only there. If the platform refuses,
//     nothing else is done: the source is never brought back while the
//     new VM may still be on the network with the same address.
//  2. Brings the source back the way hcimig took it off, where it can: a
//     VM its reader shut down is started by that reader, cards its reader
//     disconnected are connected again (exactly those). Where it cannot
//     (a machine shut down from inside by its agent, cards an agent
//     disabled, a reader that does not report), the record and the page
//     say in plain words what a person must do.
//  3. Leaves the machine as one whose cutover did not happen: its last
//     copy counts as given up (the source works on, so the new VM is not
//     started from that copy again), and after its new VM is restarted
//     from the hcimig image it can be copied to and cut over again; the
//     next copy compares everything and sends only what differs.
//
// It is refused when hcimig no longer knows the source (removed from
// hcimig, or no longer on its platform): there is nothing to go back to.
//
// The hold of a wave: the first machine of a wave whose check after the
// cutover says "needs a look" makes the planned cutovers that are left in
// that wave wait (a setting of the wave, on unless switched off). Nothing
// that runs is stopped and a cutover a person starts by hand is not held.
// A person releases the hold; it also ends when that machine is checked
// or gone back.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// WentBack is Job.Back: a person went back after this machine's cutover.
type WentBack struct {
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`
	// VM, Source: what was done to the new VM and to the source, in
	// words. ByHand: the source needs a person (Source says what).
	VM     string `json:"vm"`
	Source string `json:"source"`
	ByHand bool   `json:"by_hand,omitempty"`
	// LeftOff: the source was off already before the final copy, hcimig
	// did not shut it down, so going back left it off (leftOffSaid). Not
	// something hcimig failed to do: the page words it as what it is.
	LeftOff bool `json:"left_off,omitempty"`
	// SourceAt: when the source's reader said it brought the source back
	// (nil: it has not said, or it cannot be brought back by hcimig).
	SourceAt *time.Time `json:"source_at,omitempty"`
	// Reimaged: when its new VM was restarted from the hcimig image after
	// going back (nil: not yet).
	Reimaged *time.Time `json:"reimaged,omitempty"`
	// Check, Why: what the check after the cutover said at that moment.
	Check string `json:"check,omitempty"`
	Why   string `json:"why,omitempty"`
}

const stepGoBack = "cutover.go-back"

// goBackRefused: why this machine cannot go back through hcimig, or nil.
// m.mu held.
func (m *Manager) goBackRefused(j *Job) error {
	if j.State != "done" {
		return errors.New("there is no finished cutover to go back from")
	}
	src := m.Nodes[j.SourceNode]
	if src == nil {
		return errors.New("this machine's source was removed from hcimig: there is nothing that hcimig could bring back")
	}
	if j.Origin != nil && j.Origin.Gone {
		return errors.New("the source VM is no longer on its platform: there is nothing to go back to")
	}
	return nil
}

// goBack is the action "go-back". m.mu held; released for the platform.
func (m *Manager) goBack(j *Job, typed string) error {
	if err := m.goBackRefused(j); err != nil {
		return err
	}
	// A domain controller whose new VM has replicated must not come back as
	// it was (docs/after-migration.md, 13): only on a word of its own, after
	// the name ("dc01 domain-controller"), or one given at the cutover.
	named, dcWord := strings.TrimSpace(typed), false
	if s := strings.TrimSuffix(named, " "+inventory.RoleDC); s != named {
		named, dcWord = strings.TrimSpace(s), true
	}
	if named == j.Name && inventory.HasRole(rolesOf(j), inventory.RoleDC) && !dcWord && (j.RoleAck == nil || j.RoleAck.Kind != inventory.RoleDC) {
		return fmt.Errorf("this machine is a domain controller. Once its new VM has replicated with the others, starting the old one again damages the directory (USN rollback): repair the new VM, or remove it from the domain and promote a new one. Only when it is the only domain controller, or its new VM never reached another one, type its name and the word %q (%s %s)", inventory.RoleDC, j.Name, inventory.RoleDC)
	}
	if named != j.Name {
		return fmt.Errorf("going back changes machines in use: type the machine's name (%s) to confirm", j.Name)
	}
	const again = "Shut the new VM down on the platform, then choose Go back again"
	b, err := m.goBackVM(j, "a person chose to go back after this machine's cutover", again, time.Since(j.giveUpAsked) < giveUpAgain)
	if err == nil {
		m.goBackRest(j, b)
		return nil
	}
	if errors.As(err, &errAway{}) {
		j.giveUpAsked = time.Now() // asked for again soon, they have done that
	}
	return fmt.Errorf("%w. Nothing else was done and the source is left as it is. %s", err, again)
}

// errAway: the platform of a new VM can be told nothing now: hcimig is not signed in
// there, or no longer knows it.
type errAway struct{ error }

// goBackVM is the first half of going back, asked for by a person for this machine (goBack)
// or for its application group (groupMemberOff): the new VM is powered off. goBackRest is
// the other one. why: who chose it; again: what is next when the new VM cannot be powered
// off, both for the record. off: where its platform can be told nothing, a person has seen
// to that. m.mu held; released for the platform.
func (m *Manager) goBackVM(j *Job, why, again string, off bool) (*WentBack, error) {
	b := &WentBack{At: time.Now().UTC()}
	if c := j.Check; c != nil {
		b.Check, b.Why = c.State, c.Why
	}
	j.logStep(trace.Warn, stepGoBack, trace.PhStart, why+": the new VM is powered off first (it is not deleted and its disks are not touched), then the source is brought back the way hcimig took it off. What was written on the new VM since the cutover stays on the new VM only",
		trace.F{"check": b.Check})
	drv, derr := m.driverFor(j)
	var st dest.Stopper
	if derr == nil && !drv.Manual() {
		st, _ = drv.(dest.Stopper)
	}
	stays := func(err error) (*WentBack, error) {
		j.logStep(trace.Warn, stepGoBack, trace.PhFail, "the new VM could not be powered off ("+err.Error()+"): nothing else was done. The source is left as it is, so that the two are never on the network together. "+again, nil)
		return nil, fmt.Errorf("the new VM could not be powered off: %w", err)
	}
	switch {
	case j.VM == nil:
		b.VM = "hcimig knows no new VM of this machine: nothing was powered off"
	case derr != nil && !off:
		return stays(errAway{derr})
	case derr != nil:
		b.VM = fmt.Sprintf("hcimig could not reach the destination %s and did not power the new VM off: whoever went back was told to shut it down first", j.Destination)
	case st == nil:
		b.VM = fmt.Sprintf("hcimig does not operate the destination %s and did not power the new VM off: whoever went back was told to shut it down first", j.Destination)
	default:
		m.traceDriver(drv, j)
		if err := m.platform(j, "powering off the new VM", func() error { return st.Stop(j.VM) }); err != nil {
			return stays(err)
		}
		if j.State != "done" || j.VM == nil {
			return nil, errors.New("something else happened to this machine while its new VM was powered off: look at its page")
		}
		b.VM = fmt.Sprintf("the new VM %q was powered off through its platform (not deleted; its disks are as they were at that moment)", j.VM.Name)
	}
	return b, nil
}

// goBackRest: the new VM is off (b): the source is brought back, and the machine is one whose
// cutover did not happen. m.mu held.
func (m *Manager) goBackRest(j *Job, b *WentBack) {
	m.nsWentBack(j)
	m.oldOffBack(j)
	b.Source, b.ByHand = m.goBackSource(j, cutAfter(j), leadGoingBack)
	b.LeftOff = strings.HasPrefix(b.Source, leftOffSaid)
	if n := len(j.Passes); n > 0 {
		j.Passes[n-1].GivenUp = true
	}
	j.State, j.FailedStep = "failed", stepGoBack
	m.newJobToken(j, "the migration was undone after its cutover")
	j.Detail = "went back after the cutover: " + b.VM + ". " + b.Source +
		". " + goBackAgain + goBackCompare + ". " + goBackOnly
	if s := domainTrust(j, m.Nodes[j.SourceNode], b.At); s != "" {
		j.Detail += ". " + s
	}
	j.Tools, j.ToolsSince, j.ToolsSeen, j.toolsErr, j.toolsHinted = "", nil, nil, "", false
	// The new VM is off: nothing is waited for from it, and what was found
	// in it is found again by the next cutover's adaptation.
	j.OldTools, j.OldToolsSince = nil, nil
	j.noCutoverAfter()
	j.CutoverPlan, j.PlanWait = nil, ""
	m.waveHoldFixed(j, "a person went back after its cutover")
	j.Check, j.Back, j.Marks, j.SameNode = nil, b, nil, nil
	delete(m.checkOpen, j.ID)
	lvl := trace.Info
	if b.ByHand {
		lvl = trace.Warn
	}
	j.logStep(lvl, stepGoBack, trace.PhOK, j.Detail, trace.F{"by_hand": b.ByHand})
	m.save()
}

// domainTrust: what may keep people from signing in on a Windows that comes
// back after its new VM was the same computer of its domain for more than a
// day, and the repair. "" for another system, a member of no domain, and a
// domain controller (goBack has words of its own for it).
func domainTrust(j *Job, src *Node, now time.Time) string {
	if src == nil || src.Machine == nil || !strings.Contains(strings.ToLower(src.Machine.OS), "windows") || src.Machine.Domain == inventory.NoDomain ||
		inventory.HasRole(rolesOf(j), inventory.RoleDC) || now.Sub(doneAt(j)) < 24*time.Hour {
		return ""
	}
	said, dom := "If the source is a member of a domain, the new VM may have changed the password of the computer account they share there", "DOMAIN"
	if d := src.Machine.Domain; d != "" {
		said, dom = "The new VM may have changed the password of the computer account it shares with the source in the domain "+d, d
	}
	return said + ": if Windows on the source says that the trust relationship with the domain failed, sign in as a local administrator and run Test-ComputerSecureChannel -Repair -Credential " + dom + `\administrator in PowerShell`
}

// goBackSource brings the source back the way hcimig took it off, where
// it can, and says what was done or what a person must do. after: what
// the cutover was set to do to the source; lead: what the record's lines
// begin with (going back, or a held cutover that was given up,
// heldSourceBack). m.mu held.
func (m *Manager) goBackSource(j *Job, after, lead string) (said string, byHand bool) {
	src := m.Nodes[j.SourceNode]
	if src == nil {
		return "hcimig no longer knows the source: nothing was done to it", true
	}
	if after == afterGone && !src.online() {
		return "The source did not report any more when the new VM was started from its last copy, and hcimig did nothing to it. If the old machine works, start it yourself", true
	}
	left, leftHand := "", false
	if l := svcLeftOnSource(j); len(l) > 0 {
		if src.AgentFiles != nil && !agentRemovedBy(src, j) && contains(src.Knows, KnowsServices) {
			// Its agent is still there: it does it now, or as soon as it
			// reports (noteServicesHeld).
			src.svcOrder.due(j.ID, "start-services", m.now())
			m.enqueue(src, Command{Cmd: "start-services", Job: j.ID, Services: l})
			left = "; the services that were stopped on it before the final copy are started again by its agent (" + strings.Join(l, ", ") + ")"
		} else {
			left, leftHand = "; the services that were stopped on it before the final copy stay stopped: start them yourself ("+strings.Join(l, ", ")+")", true
		}
	}
	switch {
	case src.Machine != nil && src.Machine.BootImage && m.hciSourceOff(src) != "":
		return m.hciSourceOff(src) + left, true
	case src.Machine != nil && src.Machine.BootImage:
		return "The source does not run its own system: it was started from the hcimig boot image for the copy. Start it from its own disk" + left, true
	case leftAloneFor(src) == leftAloneFiles:
		return "the source is a disk image file: there is no machine to bring back", false
	}
	reader := src.VMRef != "" && src.AgentFiles == nil
	gone := ""
	if agentRemovedBy(src, j) {
		// Else a person starts it, nothing here changes, and the next copy finds nobody
		// (the lab, 2026-12-26).
		gone = agentGoneSaid
	}
	if c := j.Check; after != "keep" && !reader && c != nil && src.online() && src.LastSeen.After(c.Since.Add(90*time.Second)) && src.LastSeen.After(j.oldShut.Add(90*time.Second)) {
		return srcReports + srcReportsLook + left, leftHand // it is on, and on the network, since before
	}
	switch after {
	case "shutdown":
		j.SrcNetOffFirst = len(j.SrcNetCards) > 0 // still off from the cutover before: they follow (srcBack)
		switch {
		case j.SrcWasOff:
			// The lab, release 144: this said "the source, which was shut
			// down for the cutover, is started again" of a source hcimig had
			// found off and never shut down.
			j.logStep(trace.Info, "power.source-on", trace.PhSkip, lead+": the source was off already before the final copy, and hcimig did not shut it down, so hcimig does not start it", trace.F{"source": src.Name, "was_off": true})
			return leftOffSaid + left, leftHand
		case reader && src.online() && m.groupReturns(j):
			// The wish, for its tier's turn (srcBackDue).
			j.SrcOffFirst, said = true, sentenceStart(srcBackOffSaid)
			if s := j.SrcShutting; s != nil {
				j.SrcOffOrder, said = &SrcOffOrder{At: s.Since, Ran: true, Still: true}, sentenceStart(srcBackStillSaid)
			}
			return said + left, false
		case reader && src.online():
			var still *SrcOffOrder
			said = "The source VM is started again through its platform" + goBackAsked
			if s := j.SrcShutting; s != nil {
				still = &SrcOffOrder{At: s.Since, Ran: true, Still: true}
				said = "The source is still shutting down: it is started again through its platform as soon as it is off" + goBackAsked
			}
			m.enqueue(src, startSource(j, j.PassNo, still))
			j.logStep(trace.Info, "power.source-on", trace.PhStart, lead+": the source, which was told to shut down, is asked to start again by its reader", trace.F{"source": src.Name})
			m.srcBackAsked(j, lead, said, false, nil)
			j.SrcBackAsk.Unheard = still
			return said + left, false
		case reader:
			// The wish stays (srcback.go).
			j.SrcOffFirst = true
			wait := srcBackOffWait
			if j.SrcCut != nil {
				wait = srcBackCutWait
			}
			m.srcDown(j, SrcDown{Wait: true, Said: wait})
			return wait + left, true
		}
		return stillOff + ": it was shut down from inside, and hcimig cannot start a machine that is off. Start it yourself" + gone + left, true
	case "disconnect":
		switch {
		case reader && src.online() && len(j.SrcNetCards) > 0 && m.groupReturns(j):
			j.SrcNetOffFirst = true
			return sentenceStart(srcBackNetSaid) + left, false
		case reader && src.online() && len(j.SrcNetCards) > 0:
			m.enqueue(src, Command{Cmd: "reconnect-source", Job: j.ID, Pass: j.PassNo, Cards: j.SrcNetCards})
			j.logStep(trace.Info, "power.source-on", trace.PhStart, fmt.Sprintf(lead+": the source's %d network card(s) that were disconnected for the cutover are asked to be connected again by its reader", len(j.SrcNetCards)),
				trace.F{"source": src.Name, "how": "reconnect", "cards": len(j.SrcNetCards)})
			cards := j.SrcNetCards
			j.SrcNetCards = nil
			said = fmt.Sprintf("The source's network cards that were disconnected (%d) are connected again through its platform", len(cards)) + goBackAsked
			m.srcBackAsked(j, lead, said, true, cards)
			return said + left, false
		case reader && len(j.SrcNetCards) > 0:
			j.SrcNetOffFirst = true
			m.srcDown(j, SrcDown{Net: true, Wait: true, Said: srcBackNetWait})
			return srcBackNetWait + left, true
		case reader:
			return stillOffNet + ": hcimig has no record of which of its network cards were disconnected. Connect them on its own platform" + left, true
		}
		return stillOffNet + ": its network cards were disabled from inside for the cutover. Enable them on its console (Windows: in Network Connections, ncpa.cpl, or with Enable-NetAdapter -Name *, which Windows 7 and Server 2008 R2 do not have; Linux with NetworkManager: nmcli networking on, a restart does not do it; another Linux: restart it)" + gone + left, true
	}
	if j.CutSrc == "was-off" {
		return leftOffSaid + left, leftHand
	}
	said = "Nothing was done to the source at the cutover: it is as it was. Check that its application answers and that nothing else took its IP address"
	if agentRemovedBy(src, j) {
		// Lab, 2026-12-10: "it is as it was" although hcimig had removed
		// itself from it at that cutover.
		said = "The source was left running at the cutover, and hcimig removed itself from it then: install hcimig on it again before the next copy (the same machine is taken as the same source). Check that its application answers and that nothing else took its IP address"
	}
	return said + left, leftHand
}

// agentGoneSaid follows what a person has to do with a source that hcimig's agent took off,
// and itself after that.
const agentGoneSaid = ". At the cutover hcimig removed itself from it too: install hcimig on it again before the next copy (the same machine is taken as the same source)"

// agentRemovedBy: hcimig was told to remove itself from src at job j's
// cutover (it may still be at it, or have said it did). m.mu held.
func agentRemovedBy(src *Node, j *Job) bool {
	if src == nil || j.KeepAgent || src.VMRef != "" && src.AgentFiles == nil {
		return false
	}
	if r := src.Removal; r != nil && r.Job == j.ID {
		switch r.State {
		case "removing", "removed", "partial", "after-off", "unreachable":
			return true
		}
	}
	return src.AgentFiles == nil && src.VMRef == ""
}

// backSourceEvent takes the reader's word that it started the source again
// or connected its cards, after a person went back (step power.source-on):
// the record of the going back says it from then on, instead of "was told
// (the record says whether it did)" (lab, 2026-12-10). m.mu held.
//
// The same answer to a source put back for a cutover that did not happen
// (a held cutover given up, alone or with its group, or a cutover that
// failed or was stopped) goes to givenUpSourceEvent: the record said "is
// started again" and the machine's line "was told ... (the record says
// whether it did)", although the reader had answered that the source was
// running already (the lab, release 148).
func (m *Manager) backSourceEvent(j *Job, e *trace.Event) bool {
	if e.Step != "power.source-on" || e.Role != "source" || (e.Ph != trace.PhOK && e.Ph != trace.PhFail) {
		return false
	}
	b := j.Back
	if !wentBackNow(j) {
		return m.givenUpSourceEvent(j, e)
	}
	net := cutAfter(j) == "disconnect"
	if a := j.SrcBackAsk; a != nil {
		net = a.Net
	}
	j.SrcBackAsk, j.SrcDown = nil, nil // answered
	m.srcShuttingOver(j)
	at := e.When().UTC().Format("15:04:05 MST")
	what := "The source VM was started again"
	if net {
		what = "The source's network cards were connected again"
	}
	old := b.Source
	if e.Ph == trace.PhOK && cutAfter(j) == "shutdown" {
		m.notePower(m.Nodes[j.SourceNode], false, time.Now())
	}
	switch {
	case e.Ph == trace.PhOK && fieldTrue(e.F, "was_running"):
		// The reader found it running: somebody started it outside
		// hcimig (the lab, release 148). An older reader sends no field
		// and keeps the sentence below.
		said := "The source VM was running already when you went back, not started by hcimig: nothing was started"
		if u := j.SrcUnsure; u != nil && u.Off == nil {
			said = "The source VM runs: there was nothing to start" // nothing had said that it was off
		}
		b.Source, b.ByHand, b.SourceAt = said+". Check that its application answers and that nothing else took its IP address", false, ptrTime(e.When().UTC())
	case e.Ph == trace.PhOK && fieldTrue(e.F, "already_connected"):
		b.Source, b.ByHand, b.SourceAt = "The source's network cards were connected already when you went back, not by hcimig: nothing was changed. Check that its application answers and that nothing else took its IP address", false, ptrTime(e.When().UTC())
	case e.Ph == trace.PhOK:
		b.Source, b.ByHand, b.SourceAt = what+" at "+at+". Check that its application answers and that nothing else took its IP address", false, ptrTime(e.When().UTC())
	default:
		why := orText(e.Err, e.Msg)
		b.Source, b.ByHand = "The source was not brought back ("+why+"). Do it on its own platform", true
		m.srcDown(j, SrcDown{Net: net, Said: b.Source})
	}
	if i := strings.Index(old, svcLeftMark); i >= 0 {
		b.Source += old[i:]
	}
	j.Detail = strings.Replace(j.Detail, old, b.Source, 1)
	lvl := trace.Info
	if b.ByHand {
		lvl = trace.Warn
	}
	j.logStep(lvl, stepGoBack, "", "going back: "+b.Source, trace.F{"by_hand": b.ByHand})
	return true
}

func ptrTime(t time.Time) *time.Time { return &t }

// SrcBackAsk: the source's reader was told to start the source again, or
// to connect its cards again (Net), for a cutover that did not happen, and
// has not answered yet. Pass: the copy the order was given with; Said: the
// sentence of the machine's line that waits for the answer ("" where the
// line does not speak of the source); Lead: what the record's lines begin
// with.
type SrcBackAsk struct {
	At   time.Time `json:"at"`
	Pass int       `json:"pass,omitempty"`
	Net  bool      `json:"net,omitempty"`
	Lead string    `json:"lead,omitempty"`
	Said string    `json:"said,omitempty"`
	// Tries: how often the order was given again for want of an answer;
	// Cards: what it names (Net), kept for that (srcback.go).
	Tries int       `json:"tries,omitempty"`
	Cards []NetCard `json:"cards,omitempty"`
	// Silent: the reader did answer: the source's platform did not.
	Silent bool `json:"silent,omitempty"`
	// Unheard: the order to shut down before, of whose end nobody heard: the
	// source may go off yet.
	Unheard *SrcOffOrder `json:"unheard,omitempty"`
}

// leadGoingBack: what the record's lines of going back begin with. Going
// back takes the reader's answer into its own record (WentBack).
const leadGoingBack = "going back"

// svcLeftMark: what goBackSource adds to its sentence on the source when
// services on it stay stopped begins so.
const svcLeftMark = "; the services that were stopped"

// srcBackAsked keeps that the reader was told to put the source back for
// a cutover that did not happen, so that its answer reaches the record
// and the machine's line (givenUpSourceEvent), and that it is told again
// when no answer comes (srcback.go). m.mu held.
func (m *Manager) srcBackAsked(j *Job, lead, said string, net bool, cards []NetCard) {
	j.SrcBackAsk = &SrcBackAsk{At: m.now().UTC(), Pass: j.PassNo, Net: net, Lead: lead, Said: said, Cards: cards}
}

// givenUpSourceEvent takes the reader's answer to the order of
// srcBackAsked: the record says what was done, and the machine's line
// says it instead of "was told". An older reader that sends no field for
// a source found running keeps "started again". m.mu held.
func (m *Manager) givenUpSourceEvent(j *Job, e *trace.Event) bool {
	a := j.SrcBackAsk
	if a == nil || e.Pass != a.Pass {
		return false
	}
	at := e.When().UTC().Format("15:04:05 MST")
	var said string
	byHand := false
	if e.Ph == trace.PhOK {
		j.lostGone() // the source works on from here
		if !a.Net {
			m.notePower(m.Nodes[j.SourceNode], false, time.Now())
		}
	}
	switch {
	case e.Ph == trace.PhOK && fieldTrue(e.F, "was_running"):
		said = "The source VM was running already, not started by hcimig: nothing was started. Check that its application answers"
		if j.SrcOffFinal != "off" { // nothing had said so before the final copy: it may never have gone off
			said = "The source VM runs: there was nothing to start. Check that its application answers"
		}
	case e.Ph == trace.PhOK && fieldTrue(e.F, "already_connected"):
		said = "The source's network cards were connected already, not by hcimig: nothing was changed. Check that its application answers"
	case e.Ph == trace.PhOK && a.Net:
		said = "The source's network cards were connected again at " + at + ". Check that its application answers"
	case e.Ph == trace.PhOK:
		said = "The source VM was started again at " + at + ". Check that its application answers"
	case a.Net:
		said, byHand = stillOffNet+": its network cards could not be connected again ("+orText(e.Err, e.Msg)+"). Connect them on its own platform", true
	default:
		said, byHand = stillOff+": it could not be started again ("+orText(e.Err, e.Msg)+"). Start it on its own platform", true
	}
	// Where its platform did not answer, it may do so in some minutes, and at
	// night nobody is there to do it by hand: the order is given again
	// (srcBackAgainTick).
	again := byHand && a.Tries+1 < srcBackTries && networkFailure(orText(e.Err, e.Msg))
	if again {
		said += ". hcimig has it tried again in a few minutes"
	}
	j.Detail, _ = putSaid(j.Detail, a.Said, said)
	m.srcShuttingOver(j)
	if j.SrcBackAsk, j.SrcDown = nil, nil; again {
		a.At, a.Said, a.Silent = m.now().UTC(), said, true
		j.SrcBackAsk = a
	}
	lvl := trace.Info
	if byHand {
		lvl = trace.Warn
		m.srcDown(j, SrcDown{Net: a.Net, Said: said})
	}
	j.logStep(lvl, "", "", a.Lead+": "+said, trace.F{"by_hand": byHand})
	return true
}

// leftOffSaid: what going back (or giving up a held cutover) says of a
// source that was off already before the final copy. The lab, release
// 145: "Bring the source back by hand: hcimig could not" for a source
// hcimig rightly did not start.
const leftOffSaid = "the source was off before the cutover and was left off: hcimig did not shut it down, so it does not start it. Start it on its own platform if it is wanted"

// cutAfter: what the last cutover was set to do to the source, as it was
// then (Job.CutAfter); the current setting for a cutover recorded before
// that was kept.
func cutAfter(j *Job) string {
	if j.CutAfter != "" {
		return j.CutAfter
	}
	return j.after()
}

// srcReports, srcReportsSince, srcReportsLook: a source whose own agent reports
// after its cutover. Each is written out: the console's Thai texts go by them.
const (
	srcReports      = "The source is on again: hcimig's agent on it reports"
	srcReportsSince = "The source is on again: hcimig's agent on it reports since "
	srcReportsLook  = ". Check that its application answers and that nothing else took its IP address"
)

// backSourceSeen: the agent on a source that went back reports again, so
// the source a person had to power on (or put back on the network) is on
// again. The going back said "THE SOURCE IS STILL OFF" until then, and
// kept saying it after the source was on and copied again (the lab,
// release 141). m.mu held.
func (m *Manager) backSourceSeen(n *Node) {
	if n.Kind != "agent" || n.JobID == "" || n.Machine != nil && n.Machine.BootImage || n.VMRef != "" && n.AgentFiles == nil {
		return // (a reader through the platform reports whether its VM is on or not)
	}
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != n.ID || j.Back == nil || j.State != "failed" || j.FailedStep != stepGoBack || !stillOffSaid(j.Back.Source) {
		return
	}
	b, now := j.Back, time.Now().UTC()
	old := b.Source
	b.Source, b.ByHand, b.SourceAt = srcReportsSince+clockAt(now)+srcReportsLook, false, &now
	if i := strings.Index(old, svcLeftMark); i >= 0 {
		b.Source += old[i:]
		b.ByHand = true
	}
	j.Detail = strings.Replace(j.Detail, old, b.Source, 1)
	j.logStep(trace.Info, stepGoBack, "", "going back: "+b.Source, trace.F{"by_hand": b.ByHand})
	m.save()
}

// stillOffSaid: s is the word that the source is still off, or off the network;
// releases before this one wrote it in capitals.
func stillOffSaid(s string) bool {
	return strings.HasPrefix(s, stillOff) || strings.HasPrefix(s, strings.ToUpper(stillOff))
}

// goBackAgain: the step a machine that went back still needs, in its line.
const goBackAgain = "To cut over again later: start the new VM from the boot image again (on this page), then copy and cut over"

// goBackCompare follows goBackAgain in the line of a machine that went
// back, and goBackOnly that; goBackAsked: a reader was told to bring the
// source back and has not said yet that it did.
const (
	goBackCompare = "; the next copy compares everything and sends only what differs"
	goBackOnly    = "Until then, what was written on the new VM since the cutover is on its disks only. The next copy overwrites it: save what is still needed of it first"
	goBackAsked   = " (the log says whether that worked)"
)

// backReimaged: the new VM of a machine that went back was restarted from
// the hcimig image. Its line says so from now on, instead of "was powered
// off" and "restart the new VM" (the lab, 2026-12-11: a new VM running the
// boot image again was still "powered off" on its machine's line). m.mu
// held.
func (m *Manager) backReimaged(j *Job) {
	b := j.Back
	if b == nil || j.State != "failed" || j.FailedStep != stepGoBack {
		return
	}
	now := time.Now().UTC()
	b.Reimaged = &now
	vm := "the new VM was powered off for going back and started from the boot image again at " + clockAt(now) + ": its disks are kept"
	if j.VM != nil {
		vm = fmt.Sprintf("the new VM %q was powered off for going back and started from the boot image again at %s: its disks are kept", j.VM.Name, clockAt(now))
	}
	d := strings.Replace(j.Detail, b.VM, vm, 1)
	// Said once (the lab, 2026-12-11: "the next copy compares everything
	// and sends only what differs" twice, and a third time of the VM).
	again := "To cut over again: copy, then cut over (the next copy compares everything and sends only what differs)"
	if strings.Contains(d, goBackAgain+goBackCompare) {
		d = strings.Replace(d, goBackAgain+goBackCompare, again, 1)
	} else {
		d = strings.Replace(d, goBackAgain, again, 1)
	}
	if b.SourceAt == nil && strings.Contains(b.Source, goBackAsked) {
		// The reader has not said yet that it brought the source back:
		// not left as a promise of a record line that may never come.
		src := strings.Replace(b.Source, goBackAsked, "; that is not confirmed yet: look at the source on its platform", 1)
		d = strings.Replace(d, b.Source, src, 1)
		b.Source = src
	}
	if d == j.Detail {
		d = "went back after the cutover: " + vm + ". " + b.Source
	}
	j.Detail = d
	j.logStep(trace.Info, stepGoBack, "", "going back: "+vm, nil)
}

// goBackBy records who went back (the hand-off record's "by"), after the
// action went through. m.mu held.
func (m *Manager) goBackBy(j *Job, who string) {
	if j.Back == nil || j.Back.By != "" || who == "" {
		return
	}
	j.Back.By = who
	j.logStep(trace.Info, stepGoBack, "", "going back was chosen by "+who, trace.F{"by": who})
}

// WaveHold is Wave.Hold: the planned cutovers left in the wave wait.
type WaveHold struct {
	Job  string    `json:"job"`
	Name string    `json:"name"`
	Why  string    `json:"why"`
	At   time.Time `json:"at"`
}

// holdsWave: the row of j's check for which the planned cutovers of its wave wait, of those
// that were found after since (nil: of all), or nil. They wait neither for what is told and
// no more (wayRows) nor for the old machine that is found on when the cutover is long over
// (later): the new VM is not in question then. Of several it is the one that the machine
// itself names first (worst).
func (j *Job) holdsWave(since *time.Time) *CheckRow {
	c := j.Check
	if j.State != "done" || c == nil || c.State != checkLook || c.ByWord {
		return nil
	}
	var first *CheckRow
	for i := range c.Rows {
		r := &c.Rows[i]
		if r.State == rowLook && !c.settled(r.Key) && !wayRows[r.Key] && !(r.Key == rowSource && j.SrcUnsure.later()) && (since == nil || r.At.After(*since)) && (first == nil || r.Key == rowSource) {
			first = r
		}
	}
	return first
}

// waveHoldBy: a machine needs a look after its cutover, and what for may have changed. Its
// wave is held when the wave is set so (the default) and has machines that are not cut over
// yet. One that it holds already says what is still found there, and goes on when that is
// no reason to wait. m.mu held.
func (m *Manager) waveHoldBy(j *Job) {
	w := m.Waves[j.Wave]
	switch {
	case w == nil:
	case w.Hold == nil:
		if w.NoCheckHold {
			return
		}
		if planned, left := m.waveHoldFor(w, j); left > 0 {
			m.notify("problem", "check.wave-held", j, fmt.Sprintf("it needs a look after its cutover, so the planned cutovers of its wave wait (%d planned now, %d machines not cut over). Fix it, or press Let the others go on on the wave's page", planned, left))
		}
	case w.Hold.Job == j.ID:
		if r := j.holdsWave(w.HoldReleased); r != nil {
			w.Hold.Why = truncRunes(r.Text, 300)
			return
		}
		m.waveHoldFixed(j, "what its check after the cutover still finds is no reason for the others to wait")
	}
}

// waveHoldFor holds w because of j, unless what needs a look there is no reason to, or did
// already when a person let the others go on. left: how many machines are not cut over; 0:
// it is not held. m.mu held.
func (m *Manager) waveHoldFor(w *Wave, j *Job) (planned, left int) {
	r := j.holdsWave(w.HoldReleased)
	if r == nil {
		return 0, 0
	}
	for _, o := range m.Jobs {
		if o.Wave != j.Wave || o.ID == j.ID || o.State == "done" {
			continue
		}
		left++
		if g := m.AppGroups[o.AppGroup]; o.CutoverPlan != nil || g != nil && g.Plan != nil {
			planned++ // its own plan, or its application group's
		}
	}
	if left == 0 {
		return 0, 0
	}
	w.Hold = &WaveHold{Job: j.ID, Name: j.Name, Why: truncRunes(r.Text, 300), At: time.Now().UTC()}
	text := fmt.Sprintf("the planned cutovers of wave %s wait: %s needs a look after its cutover (%d planned now, %d machines not cut over). What runs is not stopped, and you can still start a cutover yourself. Fix this machine, or let the others go on (on the wave's page)",
		w.Name, j.Name, planned, left)
	j.logStep(trace.Warn, "check.wave-hold", trace.PhStart, text, trace.F{"wave": w.Name, "planned": planned, "left": left})
	return planned, left
}

// waveHoldNext: the machine that held w (but) does not any more. The one that has needed a
// look the longest of the others holds it from here on, and no message goes out: the planned
// cutovers wait as before. False when there is none. m.mu held.
func (m *Manager) waveHoldNext(w *Wave, but string) bool {
	w.Hold = nil
	if w.NoCheckHold {
		return false
	}
	var next *Job
	var at time.Time
	for _, o := range m.Jobs {
		if o.Wave != w.Name || o.ID == but {
			continue
		}
		if r := o.holdsWave(w.HoldReleased); r != nil && (next == nil || r.At.Before(at) || r.At.Equal(at) && o.ID < next.ID) {
			next, at = o, r.At
		}
	}
	if next != nil {
		m.waveHoldFor(w, next)
	}
	return w.Hold != nil
}

// waveHoldFixed: the machine that holds its wave is checked now, or was
// gone back: the hold ends by itself. m.mu held.
func (m *Manager) waveHoldFixed(j *Job, how string) {
	w := m.Waves[j.Wave]
	if w == nil || w.Hold == nil || w.Hold.Job != j.ID {
		return
	}
	text := fmt.Sprintf("wave %s is no longer held: %s. Its planned cutovers start at their times again", w.Name, how)
	if m.waveHoldNext(w, j.ID) { // which one is not said here: not everybody who reads this sees it (holderHidden)
		text = fmt.Sprintf("wave %s no longer waits for this machine: %s. Another machine of the wave needs a look, and its planned cutovers wait for that one", w.Name, how)
	}
	j.logStep(trace.Info, "check.wave-hold", trace.PhOK, text, trace.F{"wave": w.Name})
}

// waveHeld: why a planned cutover of j waits for its wave, or "". A hold
// whose machine is gone, left the wave or no longer needs a look ends
// here, or goes on to another machine. m.mu held.
func (m *Manager) waveHeld(j *Job) string {
	w := m.Waves[j.Wave]
	if w == nil || w.Hold == nil {
		return ""
	}
	h := m.Jobs[w.Hold.Job]
	if w.NoCheckHold || h == nil || h.Wave != w.Name || h.holdsWave(w.HoldReleased) == nil {
		if !m.waveHoldNext(w, "") {
			return ""
		}
		h = m.Jobs[w.Hold.Job]
	}
	if m.holderHidden(j, h) {
		// The text goes into j's own record (its wait reason, its log and a
		// missed plan), which every account that sees j reads: it names the
		// holder only when all of them see the holder too.
		return fmt.Sprintf("the planned cutovers of wave %s wait: one of its machines needs a look after its cutover. An admin, or whoever sees that machine, lets the others go on (on the wave's page)", w.Name)
	}
	return fmt.Sprintf("the planned cutovers of wave %s wait: %s needs a look after its cutover. Fix that machine, or let the others go on (on the wave's page)", w.Name, w.Hold.Name)
}

// holderHidden: an account that is not an admin sees j but not h, the
// machine that holds j's wave. m.mu held.
func (m *Manager) holderHidden(j, h *Job) bool {
	for _, a := range m.Accounts {
		if a != nil && a.Role != RoleAdmin && m.seesJob(a, j) && !m.seesJob(a, h) {
			return true
		}
	}
	return false
}

// waveRelease: a person releases the hold. The machine that caused it
// stays as it is; neither it nor another one that needs a look by now
// holds the wave again, unless something new is found. m.mu held.
func (m *Manager) waveRelease(w *Wave, by string) error {
	if w.Hold == nil {
		return errors.New("the wave is not held")
	}
	h := w.Hold
	w.Hold, w.HoldReleased = nil, ptrTime(time.Now().UTC())
	text := fmt.Sprintf("the hold of wave %s was released by %s: its planned cutovers start at their times again. %s still needs a look", w.Name, orText(by, "a person"), h.Name)
	if j := m.Jobs[h.Job]; j != nil {
		j.logStep(trace.Info, "check.wave-hold", trace.PhOK, text, trace.F{"wave": w.Name, "by": by})
	} else {
		m.tr.Event(trace.Info, "check.wave-hold", text, trace.F{"wave": w.Name, "by": by})
	}
	return nil
}
