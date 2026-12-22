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
		return errors.New("hcimig no longer knows this machine's source (it was removed from hcimig): there is nothing it could bring back")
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
		return fmt.Errorf("this machine is a domain controller: once its new VM has replicated with the others, starting the old one again damages the directory (USN rollback). Repair the new VM, or remove it from the domain and promote a new one. Only when it is the only domain controller, or the new VM never reached another one: give the name and the word %q as the argument (%s %s)", inventory.RoleDC, j.Name, inventory.RoleDC)
	}
	if named != j.Name {
		return fmt.Errorf("going back changes production machines: give the machine's name (%s) as the argument to confirm", j.Name)
	}
	b := &WentBack{At: time.Now().UTC()}
	if c := j.Check; c != nil {
		b.Check, b.Why = c.State, c.Why
	}
	j.logStep(trace.Warn, stepGoBack, trace.PhStart, "a person chose to go back after this machine's cutover: the new VM is powered off first (it is not deleted and its disks are not touched), then the source is brought back the way hcimig took it off. What was written on the new VM since the cutover stays on the new VM only",
		trace.F{"check": b.Check})
	drv, derr := m.driverFor(j)
	var st dest.Stopper
	if derr == nil && !drv.Manual() {
		st, _ = drv.(dest.Stopper)
	}
	switch {
	case j.VM == nil:
		b.VM = "hcimig knows no new VM of this machine: nothing was powered off"
	case st == nil:
		b.VM = fmt.Sprintf("hcimig does not operate the destination %s: the new VM was NOT powered off by hcimig. The person who went back was told to shut it down first", j.Destination)
	default:
		m.traceDriver(drv, j)
		if err := m.platform(j, "powering off the new VM", func() error { return st.Stop(j.VM) }); err != nil {
			j.logStep(trace.Warn, stepGoBack, trace.PhFail, "the new VM could not be powered off ("+err.Error()+"): nothing else was done. The source is left as it is, so that the two are never on the network together. Shut the new VM down on the platform, then choose Go back again", nil)
			return fmt.Errorf("the new VM could not be powered off: %v. Nothing else was done and the source is left as it is. Shut the new VM down on the platform, then choose Go back again", err)
		}
		if j.State != "done" || j.VM == nil {
			return errors.New("the machine changed while its new VM was powered off: look at its page")
		}
		b.VM = fmt.Sprintf("the new VM %q was powered off through its platform (not deleted; its disks are as they were at that moment)", j.VM.Name)
	}
	b.Source, b.ByHand = m.goBackSource(j, cutAfter(j), leadGoingBack)
	b.LeftOff = strings.HasPrefix(b.Source, leftOffSaid)
	if n := len(j.Passes); n > 0 {
		j.Passes[n-1].GivenUp = true
	}
	j.State, j.FailedStep = "failed", stepGoBack
	m.newJobToken(j, "the migration was undone after its cutover")
	j.Detail = "went back after the cutover: " + b.VM + ". " + b.Source +
		". " + goBackAgain + goBackCompare + ". Until then, what was written on the new VM since the cutover is on its disks only"
	j.Tools, j.ToolsSince, j.ToolsSeen, j.toolsErr, j.toolsHinted = "", nil, nil, "", false
	// The new VM is off: nothing is waited for from it, and what was found
	// in it is found again by the next cutover's adaptation.
	j.OldTools, j.OldToolsSince = nil, nil
	j.ThenCutover, j.CutoverPlan, j.PlanWait = false, nil, ""
	m.waveHoldFixed(j, "a person went back after its cutover")
	j.Check, j.Back = nil, b
	delete(m.checkOpen, j.ID)
	lvl := trace.Info
	if b.ByHand {
		lvl = trace.Warn
	}
	j.logStep(lvl, stepGoBack, trace.PhOK, j.Detail, trace.F{"by_hand": b.ByHand})
	m.save()
	return nil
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
	left := ""
	if l := svcLeftOnSource(j); len(l) > 0 {
		left = "; the services that were stopped on it before the final copy stay stopped: start them by hand (" + strings.Join(l, ", ") + ")"
	}
	switch {
	case src.Machine != nil && src.Machine.BootImage:
		return "THE SOURCE MACHINE IS NOT RUNNING ITS OWN SYSTEM: it was started from the hcimig image for the copy. Start it from its own disk by hand" + left, true
	case leftAloneFor(src) == leftAloneFiles:
		return "the source is a disk image file: there is no machine to bring back", false
	}
	reader := src.VMRef != "" && src.AgentFiles == nil
	switch after {
	case "shutdown":
		switch {
		case j.SrcWasOff:
			// The lab, release 144: this said "the source, which was shut
			// down for the cutover, is started again" of a source hcimig had
			// found off and never shut down.
			j.logStep(trace.Info, "power.source-on", trace.PhSkip, lead+": the source was off already before the final copy, and hcimig did not shut it down, so hcimig does not start it", trace.F{"source": src.Name, "was_off": true})
			return leftOffSaid + left, left != ""
		case reader && src.online():
			m.enqueue(src, Command{Cmd: "start-source", Job: j.ID, Pass: j.PassNo})
			j.logStep(trace.Info, "power.source-on", trace.PhStart, lead+": the source, which was shut down for the cutover, is asked to start again by its reader", trace.F{"source": src.Name})
			said = "The source's reader was told to start the source VM again" + goBackAsked
			m.srcBackAsked(j, lead, said, false)
			return said + left, false
		case reader:
			return "THE SOURCE IS STILL OFF: its reader is not reporting, so hcimig cannot start it. Start it on its own platform by hand" + left, true
		}
		return "THE SOURCE IS STILL OFF: it was shut down from inside for the cutover, and hcimig cannot start a machine that is off. Power it on by hand" + left, true
	case "disconnect":
		switch {
		case reader && src.online() && len(j.SrcNetCards) > 0:
			m.enqueue(src, Command{Cmd: "reconnect-source", Job: j.ID, Pass: j.PassNo, Cards: j.SrcNetCards})
			j.logStep(trace.Info, "power.source-on", trace.PhStart, fmt.Sprintf(lead+": the source's %d network card(s) that were disconnected for the cutover are asked to be connected again by its reader", len(j.SrcNetCards)),
				trace.F{"source": src.Name, "how": "reconnect", "cards": len(j.SrcNetCards)})
			n := len(j.SrcNetCards)
			j.SrcNetCards = nil
			said = fmt.Sprintf("The source's reader was told to connect again the %d network card(s) it had disconnected", n) + goBackAsked
			m.srcBackAsked(j, lead, said, true)
			return said + left, false
		case reader && !src.online():
			return "THE SOURCE IS STILL OFF THE NETWORK: its reader is not reporting, so hcimig cannot connect its network cards. Connect them on its own platform by hand" + left, true
		case reader:
			return "THE SOURCE IS STILL OFF THE NETWORK: hcimig has no record of which of its network cards were disconnected. Connect them on its own platform by hand" + left, true
		}
		return "THE SOURCE IS STILL OFF THE NETWORK: its network cards were disabled from inside for the cutover. Enable them on its own console by hand (Windows: Enable-NetAdapter -Name *; Linux: nmcli networking on, or restart it)" + left, true
	}
	said = "Nothing was done to the source at the cutover: it is as it was. Check that its application answers and that nothing else took its address"
	if agentRemovedBy(src, j) {
		// Lab, 2026-12-10: "it is as it was" although hcimig had removed
		// itself from it at that cutover.
		said = "The source was left running at the cutover, and hcimig removed itself from it then: install hcimig on it again before the next copy (the same machine is taken as the same source). Check that its application answers and that nothing else took its address"
	}
	return said + left, left != ""
}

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
	if b == nil || j.State != "failed" || j.FailedStep != stepGoBack {
		return m.givenUpSourceEvent(j, e)
	}
	at := e.When().UTC().Format("15:04:05 MST")
	what := "started the source VM again"
	if cutAfter(j) == "disconnect" {
		what = "connected the source's network cards again"
	}
	old := b.Source
	switch {
	case e.Ph == trace.PhOK && fieldTrue(e.F, "was_running"):
		// The reader found it running: somebody started it outside
		// hcimig (the lab, release 148). An older reader sends no field
		// and keeps the sentence below.
		b.Source, b.ByHand, b.SourceAt = "The source VM was running already when hcimig went back (started outside hcimig): nothing was started. Check that its application answers and that nothing else took its address", false, ptrTime(e.When().UTC())
	case e.Ph == trace.PhOK && fieldTrue(e.F, "already_connected"):
		b.Source, b.ByHand, b.SourceAt = "The source's network cards were connected already when hcimig went back (connected outside hcimig): nothing was changed. Check that its application answers and that nothing else took its address", false, ptrTime(e.When().UTC())
	case e.Ph == trace.PhOK:
		b.Source, b.ByHand, b.SourceAt = "The source's reader "+what+" at "+at+". Check that its application answers and that nothing else took its address", false, ptrTime(e.When().UTC())
	default:
		why := orText(e.Err, e.Msg)
		b.Source, b.ByHand = "THE SOURCE WAS NOT BROUGHT BACK: its reader could not do it ("+why+"). Do it on its own platform by hand", true
	}
	if i := strings.Index(old, "; the services that were stopped"); i >= 0 {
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
}

// leadGoingBack: what the record's lines of going back begin with. Going
// back takes the reader's answer into its own record (WentBack).
const leadGoingBack = "going back"

// srcBackAsked keeps that the reader was told to put the source back for
// a cutover that did not happen, so that its answer reaches the record
// and the machine's line (givenUpSourceEvent). m.mu held.
func (m *Manager) srcBackAsked(j *Job, lead, said string, net bool) {
	if lead == leadGoingBack {
		j.SrcBackAsk = nil
		return
	}
	j.SrcBackAsk = &SrcBackAsk{At: time.Now().UTC(), Pass: j.PassNo, Net: net, Lead: lead, Said: said}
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
	j.SrcBackAsk = nil
	at := e.When().UTC().Format("15:04:05 MST")
	var said string
	byHand := false
	switch {
	case e.Ph == trace.PhOK && fieldTrue(e.F, "was_running"):
		said = "The source VM was running already when its reader was to start it again (started outside hcimig): nothing was started. Check that its application answers"
	case e.Ph == trace.PhOK && fieldTrue(e.F, "already_connected"):
		said = "The source's network cards were connected already when its reader was to connect them again (connected outside hcimig): nothing was changed. Check that its application answers"
	case e.Ph == trace.PhOK && a.Net:
		said = "The source's reader connected the source's network cards again at " + at + ". Check that its application answers"
	case e.Ph == trace.PhOK:
		said = "The source's reader started the source VM again at " + at + ". Check that its application answers"
	case a.Net:
		said, byHand = "THE SOURCE'S NETWORK CARDS COULD NOT BE CONNECTED AGAIN: its reader could not do it ("+orText(e.Err, e.Msg)+"). Connect them on its own platform by hand", true
	default:
		said, byHand = "THE SOURCE COULD NOT BE STARTED AGAIN: its reader could not do it ("+orText(e.Err, e.Msg)+"). Start it on its own platform by hand", true
	}
	if a.Said != "" {
		// The line may say it as a sentence or after a semicolon.
		if strings.Contains(j.Detail, a.Said) {
			in := said
			if a.Said[0] >= 'a' && a.Said[0] <= 'z' && strings.HasPrefix(in, "The ") {
				in = "the " + in[4:]
			}
			j.Detail = strings.Replace(j.Detail, a.Said, in, 1)
		} else {
			j.Detail = strings.Replace(j.Detail, sentenceStart(a.Said), said, 1)
		}
	}
	lvl := trace.Info
	if byHand {
		lvl = trace.Warn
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

// backSourceSeen: the agent on a source that went back reports again, so
// the source a person had to power on (or put back on the network) is on
// again. The going back said "THE SOURCE IS STILL OFF" until then, and
// kept saying it after the source was on and copied again (the lab,
// release 141). m.mu held.
func (m *Manager) backSourceSeen(n *Node) {
	if n.Kind != "agent" || n.JobID == "" || n.Machine != nil && n.Machine.BootImage {
		return
	}
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != n.ID || j.Back == nil || j.State != "failed" || j.FailedStep != stepGoBack || !strings.HasPrefix(j.Back.Source, "THE SOURCE IS STILL OFF") {
		return
	}
	b, now := j.Back, time.Now().UTC()
	old := b.Source
	b.Source, b.ByHand, b.SourceAt = "The source is on again: hcimig's agent on it reports since "+clockAt(now)+". Check that its application answers and that nothing else took its address", false, &now
	if i := strings.Index(old, "; the services that were stopped"); i >= 0 {
		b.Source += old[i:]
		b.ByHand = true
	}
	j.Detail = strings.Replace(j.Detail, old, b.Source, 1)
	j.logStep(trace.Info, stepGoBack, "", "going back: "+b.Source, trace.F{"by_hand": b.ByHand})
	m.save()
}

// goBackAgain: the step a machine that went back still needs, in its line.
const goBackAgain = "To cut over again later: restart the new VM from the hcimig image (on this page), then copy and cut over"

// goBackCompare follows goBackAgain in the line of a machine that went
// back; goBackAsked: a reader was told to bring the source back and has
// not said yet that it did.
const (
	goBackCompare = "; the next copy compares everything and sends only what differs"
	goBackAsked   = " (the record says whether it did)"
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
	vm := "the new VM was powered off for going back and restarted from the hcimig image at " + clockAt(now) + ": it runs the boot image now and its disks are kept"
	if j.VM != nil {
		vm = fmt.Sprintf("the new VM %q was powered off for going back and restarted from the hcimig image at %s: it runs the boot image now and its disks are kept", j.VM.Name, clockAt(now))
	}
	d := strings.Replace(j.Detail, b.VM, vm, 1)
	// Said once (the lab, 2026-12-11: "the next copy compares everything
	// and sends only what differs" twice, and a third time of the VM).
	again := "To cut over again: copy and cut over (the next copy compares everything and sends only what differs; a cutover started before that copy runs it first, with the source on)"
	if strings.Contains(d, goBackAgain+goBackCompare) {
		d = strings.Replace(d, goBackAgain+goBackCompare, again, 1)
	} else {
		d = strings.Replace(d, goBackAgain, again, 1)
	}
	if b.SourceAt == nil && strings.Contains(b.Source, goBackAsked) {
		// The reader has not said yet that it brought the source back:
		// not left as a promise of a record line that may never come.
		src := strings.Replace(b.Source, goBackAsked, "; it has not said yet that it did: look at the source on its platform", 1)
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

// waveHoldBy: a machine's check after the cutover turned to "needs a
// look". Its wave is held when the wave is set so (the default), is not
// held already, and has machines that are not cut over yet. m.mu held.
func (m *Manager) waveHoldBy(j *Job, why string) {
	w := m.Waves[j.Wave]
	if w == nil || w.NoCheckHold || w.Hold != nil {
		return
	}
	left, planned := 0, 0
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
		return
	}
	w.Hold = &WaveHold{Job: j.ID, Name: j.Name, Why: truncRunes(why, 300), At: time.Now().UTC()}
	text := fmt.Sprintf("wave %s is held: %s needs a look after its cutover, so the planned cutovers that are left in the wave wait (%d planned now, %d machines not cut over). Nothing that runs is stopped, and a cutover started by hand is not held. Release the hold on the wave's page, or fix this machine",
		w.Name, j.Name, planned, left)
	j.logStep(trace.Warn, "check.wave-hold", trace.PhStart, text, trace.F{"wave": w.Name, "planned": planned, "left": left})
	m.notify("problem", "check.wave-held", j, text)
}

// waveHoldFixed: the machine that holds its wave is checked now, or was
// gone back: the hold ends by itself. m.mu held.
func (m *Manager) waveHoldFixed(j *Job, how string) {
	w := m.Waves[j.Wave]
	if w == nil || w.Hold == nil || w.Hold.Job != j.ID {
		return
	}
	w.Hold = nil
	j.logStep(trace.Info, "check.wave-hold", trace.PhOK, fmt.Sprintf("wave %s is no longer held: %s. Its planned cutovers start at their times again", w.Name, how), trace.F{"wave": w.Name})
}

// waveHeld: why a planned cutover of j waits for its wave, or "". A hold
// whose machine is gone, left the wave or no longer needs a look ends
// here. m.mu held.
func (m *Manager) waveHeld(j *Job) string {
	w := m.Waves[j.Wave]
	if w == nil || w.Hold == nil {
		return ""
	}
	h := m.Jobs[w.Hold.Job]
	if w.NoCheckHold || h == nil || h.Wave != w.Name || h.Check == nil || h.Check.State != checkLook {
		w.Hold = nil
		return ""
	}
	if m.holderHidden(j, h) {
		// The text goes into j's own record (its wait reason, its log and a
		// missed plan), which every account that sees j reads: it names the
		// holder only when all of them see the holder too.
		return fmt.Sprintf("wave %s is held: a machine of the wave needs a look after its cutover. The wave's page names it to an admin and to the accounts that see it; they release the hold there", w.Name)
	}
	return fmt.Sprintf("wave %s is held: %s needs a look after its cutover. Release the hold on the wave's page, or fix that machine", w.Name, w.Hold.Name)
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
// stays as it is; it does not hold the wave again. m.mu held.
func (m *Manager) waveRelease(w *Wave, by string) error {
	if w.Hold == nil {
		return errors.New("the wave is not held")
	}
	h := w.Hold
	w.Hold = nil
	text := fmt.Sprintf("the hold of wave %s was released by %s: its planned cutovers start at their times again. %s still needs a look", w.Name, orText(by, "a person"), h.Name)
	if j := m.Jobs[h.Job]; j != nil {
		j.logStep(trace.Info, "check.wave-hold", trace.PhOK, text, trace.F{"wave": w.Name, "by": by})
	} else {
		m.tr.Event(trace.Info, "check.wave-hold", text, trace.F{"wave": w.Name, "by": by})
	}
	return nil
}
