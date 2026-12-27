package manager

// Shut down first, then the final copy.
//
// A source VM that is read through its platform keeps running while the
// final copy reads a snapshot of it, and was shut down only after the new
// VM had been adapted: what it wrote in between (about 80 s on the lab,
// VMware to HCI, 2026-12-05) was on neither side. The guide tells people to
// stop the services on the source for the cutover; a person who chose "shut
// the source down" has said that the source's work ends here, so hcimig
// ends it at the one moment that loses nothing: before the final copy. The
// copy then reads the disks of a VM that is off, as they are, with no
// snapshot. This is the order of a planned failover in the replication
// products people know.
//
// Only where the reader's path for a powered-off VM uses the platform's
// record of changes (VMware; Hyper-V and Nutanix, whose readers take their
// checkpoint or snapshot of a VM that is off too and ask what was written):
// elsewhere a final copy
// of a VM that is off could mean reading every disk in full with the
// source down. The job setting shutdown_order=after keeps the old order.
//
// Hyper-V was added after the lab run of 2026-12-10 (a Windows Server 2022
// guest, generation 1): shut down after the cutover, the source had run 63
// s past the final copy's checkpoint, and three rounds of its writer were
// on the old VM only, with the job "done" and no word of it.
//
// Disconnect first, then the final copy (2026-12-10). The same holds for a
// source whose network cards are to be disconnected: disconnected after the
// cutover, it took requests from the network for about a minute after the
// final copy's snapshot, and they were on the old VM only. Where the
// platform takes the cards off (VMware, Hyper-V) the reader does not need
// the guest's network, so the cards go first and the final copy reads a
// snapshot of a VM nothing reaches any more. The VM keeps running: what it
// writes by itself after that snapshot is still on it alone. If the
// cutover does not happen, exactly the cards the reader disconnected are
// connected again as they were (Job.SrcNetCards). shutdown_order=after
// keeps the old order here too.
//
// If the cutover then does not happen (the final copy failed for good or
// was stopped, the guest could not be adapted, the new VM could not be
// switched to its own disk), the reader is told to start the source again:
// hcimig switched it off for a cutover, and without the cutover it puts it
// back as it was. While an automatic try of the final copy is pending the
// source stays off for it. Once the cutover has passed the point where the
// source used to be shut down, it stays off as after any cutover.

import (
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// srcShutAllow: how long the reader may take to shut the source down before
// the copy's silence is looked at: the guest's own shutdown (ten minutes at
// most, cmd/hcimig) and the power-off that follows when it did not end
// (five), with a margin.
const srcShutAllow = 17 * time.Minute

// srcUntouched is what a cutover that ends without the switch says of its
// source: usual when nothing was done to it, and the plain fact when it was
// shut down before the final copy (srcBackOnTick then starts it again).
func srcUntouched(j *Job, usual string) string {
	if j.sourceGone() {
		return goneUntouched
	}
	if j.SrcOffFirst {
		return srcBackOffSaid
	}
	if j.SrcNetOffFirst {
		return srcBackNetSaid
	}
	if j.SrcWasOff && j.SrcStarted == nil {
		return "the source was off before the final copy already and stays off: hcimig did not shut it down and does not start it"
	}
	if o := j.SrcOffOrder; o != nil {
		return srcUnheardSaid(o)
	}
	return usual
}

// srcBackOffSaid, srcBackNetSaid: what the machine's line says of a source
// put back for a cutover that did not happen until its reader answers
// (givenUpSourceEvent). srcBackStillSaid: of one that is still at its shutdown.
const (
	srcBackOffSaid   = "the source VM is started again through its platform" + goBackAsked
	srcBackStillSaid = "the source was told to shut down for this cutover and is still on: it is started again through its platform as soon as it is off" + goBackAsked
	srcBackNetSaid   = "the source, which was taken off the network for this cutover, has its network cards connected again through its platform" + goBackAsked
)

// srcUntouchedNow is srcUntouched for a source that is to be left as it is
// and that hcimig knows is off: said, so that a person is not left to
// assume that it runs (the lab, release 146: "Nothing was done to the
// source" of a VM that was off). m.mu held.
func (m *Manager) srcUntouchedNow(j *Job, usual string) string {
	s := srcUntouched(j, usual)
	if s == usual && m.keptOff(j) {
		s = keptOffText
	}
	return begunLike(usual, s)
}

// begunLike: s with a capital first letter where usual has one, which then
// stands after a full stop.
func begunLike(usual, s string) string {
	if usual != "" && usual[0] >= 'A' && usual[0] <= 'Z' {
		return sentenceStart(s)
	}
	return s
}

const keptOffText = "nothing was done to the source: it was off before the cutover and stays off"

// keptOff: j's source is to be left as it is, and hcimig knows it is off
// and has not seen it started during this cutover. m.mu held.
func (m *Manager) keptOff(j *Job) bool {
	return j.after() == "keep" && j.SrcStarted == nil && m.srcKnownOff(j)
}

// heldSourceBack: a cutover that waited for a person is given up (Stop on
// the machine, or its application group gave up). A hold after the order
// to the source (a before-start hook that did not agree, a source not
// confirmed off) comes after the source was shut down or taken off the
// network for this cutover: it is put back here the way going back does
// it (goBackSource), and the sentence says what was done. A hold before
// that order (an address that answered) leaves a source that went off
// before its final copy to srcBackOnTick, as before (srcUntouched). The
// lab, release 145: a cutover held by its hook was given up with "Nothing
// was done to the source", and the source stayed off. m.mu held.
func (m *Manager) heldSourceBack(j *Job, usual string) string {
	cut := j.CutSrc
	if cut == "" || cut == "was-off" && !j.SrcWasOff { // it was to be left as it is
		j.CutSrc = ""
		return m.srcUntouchedNow(j, usual)
	}
	j.CutSrc = ""
	if cut == "net-off" { // put back here, not again by srcBackOnTick
		j.SrcNetOffFirst = false
	} else {
		j.SrcOffFirst = false
	}
	if j.SrcStarted != nil {
		return "The source was started (or connected) again while the cutover waited, not by hcimig: it is left as it is"
	}
	after := "shutdown" // also for "was-off": goBackSource leaves it off (SrcWasOff)
	if cut == "net-off" {
		after = "disconnect"
	}
	said, _ := m.goBackSource(j, after, "the cutover was given up")
	return sentenceStart(said)
}

// srcNotTaken: what there is to say of the source of a held cutover that is
// given up, when this cutover did not take it off after all, or nothing says
// that it did (heldSourceBack is then not to bring it back, nor to call it
// off): the order never reached it and is taken back here, it said that it
// could not go off, it was still seen on, or it said nothing. m.mu held;
// before heldGivenUp.
func (m *Manager) srcNotTaken(j *Job) string {
	const nothing = "Nothing was done to the source"
	h, src := j.SourceHold, m.Nodes[j.SourceNode]
	if m.offOrderBack(j, src) || h != nil && h.Untaken {
		j.CutSrc = ""
		return nothing + ": the order had not reached it and is taken back"
	}
	if h == nil || !heldForSource(j) || h.TooLate != nil || j.CutSrc != "off" && j.CutSrc != "net-off" {
		return nothing // not told, or known to be off
	}
	net := j.CutSrc == "net-off"
	how, undo := "shut down", "start it yourself if it is off"
	if net {
		how, undo = "taken off the network", "connect its network cards yourself if they are off"
	}
	a := h.Answers
	var said string
	switch {
	case !agentInside(src) && src != nil && !(net && len(j.SrcNetCards) == 0):
		// Its reader puts it back, and says so where it was on (goBackSource). Also
		// after an order that failed: the guest may go off yet, or cards are off.
		return nothing
	case h.Why == "failed":
		said = "The source could not be " + how + " for this cutover: it works on"
	case a != nil && h.QuietSince == nil:
		said = "The source was told to be " + how + " for this cutover and was still on at " + clockAt(a.At) + " (" + a.words() + "): a slow shutdown may still come to its end. Look at it, and " + undo
	default:
		said = "The source was told to be " + how + " for this cutover and did not say whether it was: look at it, and " + undo
	}
	j.CutSrc = ""
	if agentRemovedBy(src, j) {
		said += ". hcimig removed itself from it before that: install hcimig on it again before the next copy (the same machine is taken as the same source)"
	}
	return said
}

// givenUpVMOf: what the give-up of a held cutover says of the new VM. m.mu
// held; before heldGivenUp.
func givenUpVMOf(j *Job) string {
	if n := j.VMCardsOff; n != nil && n.Runs {
		return "the new VM ran with its network cards disconnected and is taken back"
	}
	return "the new VM was not started"
}

// givenUpReimage: a cutover was given up after its new VM was switched to
// its own disk and before it was started. The new VM is restarted from the
// hcimig image, as for a machine whose application group gave its cutover
// up, so that the next copy reaches it without a hand step; where that
// fails it is tried again (givenUpImage), and the record says what a person
// can do (GivenUpSwitched keeps that until it is done). step, f: the record's step and fields for the line. m.mu held;
// the restart runs on its own.
func (m *Manager) givenUpReimage(j *Job, why, step string, f trace.F) {
	// Tried again from here also when the manager is stopped meanwhile.
	at := time.Now().Add(imageAgain[0]).UTC()
	j.GivenUpSwitched, j.ImageAgain, j.ImageTries = true, &at, 0
	id := j.ID
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if j := m.Jobs[id]; j != nil && j.GivenUpSwitched {
			m.givenUpImage(j, why, step, f)
		}
	}()
}

// heldSrcState: what a cutover held after its order to the source (a
// before-start hook) says of the source while it waits: the state the
// order left it in, how long it stays so, and what a give-up does. m.mu
// held.
func (m *Manager) heldSrcState(j *Job) string {
	watched := ""
	if m.leftOff(j) != "" {
		watched = ". " + srcWatched
	}
	back := ". If you give this cutover up, hcimig puts it back as it was, or says what is left for you to do"
	switch {
	case j.SrcStarted != nil:
		return "the source was started (or connected) again after the final copy, not by hcimig: the new VM is not started from this copy"
	case j.CutSrc == "off":
		return "the source was " + j.switchedOff() + " for this cutover and stays off while the cutover waits, with no time limit" + back + watched
	case j.CutSrc == "net-off":
		return "the source was taken off the network for this cutover and stays off it while the cutover waits, with no time limit" + back + watched
	case j.CutSrc == "was-off":
		return "the source was off before the final copy already: hcimig leaves it off, also if this cutover is given up" + watched
	}
	if s := servicesOut(j); s != "" {
		return s + servicesOutUntil
	}
	if m.keptOff(j) {
		return keptOffText + ", while the cutover waits and also if it is given up"
	}
	return "nothing was done to the source: it stays as it is while the cutover waits"
}

// givenUpVM: what the give-up line says of a new VM that was switched to
// its own disk.
const givenUpVM = "The new VM is started from the boot image again, so that it can be copied to (the log says whether that worked). The next copy compares everything"

// restartFirst: what a person does before the next copy of a machine whose
// new VM is still switched to its own disk after a given-up cutover.
const restartFirst = "Start the new VM from the boot image again first (on the machine's page), then copy or cut over again"

// switchedBeforeHold: the held cutover of j had switched its new VM to its
// own disk (every hold but those that come before the switch, on a
// destination hcimig operates). m.mu held.
func (m *Manager) switchedBeforeHold(j *Job) bool {
	if j.VM == nil || m.starterFor(j) == nil {
		return false
	}
	return j.HookHold != nil || j.SourceHold != nil && !heldBeforeSwitch(j) || j.StartRefused != ""
}

// srcWatched: what hcimig does while the source of a waiting cutover is to stay
// as it is.
const srcWatched = "hcimig asks its platform about once a minute: if it is started or connected meanwhile, that is said here, and the new VM is not started from this copy"

// srcHeldText is what a cutover that waits for a person (a hold the person
// can release: an address that answered, a hook) says of a source that went
// off before its final copy: it stays so while the cutover waits. The lab,
// 2026-12-11: a domain controller shut down before its final copy was
// started again 2 s after the hold, wrote 520 directory objects, and the
// release went on from the old copy.
func srcHeldText(j *Job, usual string) string { return begunLike(usual, srcHeldSaid(j, usual)) }

func srcHeldSaid(j *Job, usual string) string {
	if j.sourceGone() {
		return goneUntouched
	}
	if j.SrcOffFirst {
		return "the source was " + j.switchedOff() + " before the final copy and stays off while the cutover waits, with no time limit. If you give this cutover up, it is started again. " + srcWatched
	}
	if j.SrcNetOffFirst {
		return "the source was taken off the network before the final copy and stays off it while the cutover waits, with no time limit. If you give this cutover up, its network cards are connected again. " + srcWatched
	}
	if j.SrcWasOff && j.SrcStarted == nil {
		return "the source was off before the final copy already: leave it off while the cutover waits. " + srcWatched
	}
	if s := servicesOut(j); s != "" {
		return s + servicesOutUntil
	}
	return usual
}

// cutoverHeld: j's cutover waits for a person who can let it go on from its
// final copy (Job.SourceHold, Job.HookHold, Job.StartRefused).
func cutoverHeld(j *Job) bool {
	return j.State == "failed" && (j.SourceHold != nil || j.HookHold != nil || j.StartRefused != "")
}

// srcRanAgain: the final copy of j's cutover was taken with its source off
// (or off the network), and the source has been put back since by hcimig,
// or was seen started (or connected) outside hcimig (srclook.go): the new
// VM does not hold what it wrote after. m.mu held. (releaseAfterRun, which
// reads it, is in srclook.go.)
func srcRanAgain(j *Job) bool {
	if j.SrcStarted != nil && j.SrcOffFinal != "" {
		return true
	}
	switch j.SrcOffFinal {
	case "off":
		return !j.SrcOffFirst && !j.SrcWasOff && j.OffBeforeFinal == ""
	case "net-off":
		return !j.SrcNetOffFirst && j.OffBeforeFinal == ""
	}
	return false
}

// hasRole: a role of that kind was found on j's machine.
func hasRole(j *Job, src *Node, kind string) bool {
	roles := rolesOf(j)
	if len(roles) == 0 && src != nil && src.Machine != nil {
		roles = src.Machine.Roles
	}
	for _, r := range roles {
		if r.Kind == kind {
			return true
		}
	}
	return false
}

// shutdownFirst: is the source of j shut down before its final copy?
func shutdownFirst(j *Job, src *Node) bool {
	if j.after() != "shutdown" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil {
		return false // an agent in the guest cannot outlive its machine's shutdown
	}
	return offFirst(src.Machine)
}

// offFirst: the reader of this machine takes a snapshot (or, for VMware, reads
// the plain disks) of a VM that is off and asks the platform's own record what
// was written, so a final copy of a VM that is off reads no more than one of a
// VM that runs; it does not need the guest's network; and it can put the VM
// back as it was. SCP was added 2026-12-10 (owner: "on scp also need same
// things"). A Nutanix reader says so itself (inventory.Machine.OffFirst): one
// of an earlier release can shut its VM down but not start it again.
func offFirst(mc *inventory.Machine) bool {
	return mc.Platform == "vmware" || mc.Platform == "hyperv" || mc.Platform == "scp" || mc.OffFirst
}

// disconnectFirst: is the source of j taken off the network before its
// final copy? Where its platform disconnects the cards, so that the reader
// keeps reading: an agent that disabled its own machine's cards could send
// nothing any more.
func disconnectFirst(j *Job, src *Node) bool {
	if j.after() != "disconnect" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil || src.Machine.BootImage {
		return false
	}
	return offFirst(src.Machine)
}
