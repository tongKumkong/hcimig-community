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
// record of changes (VMware; Hyper-V, whose reader takes its checkpoint of
// a VM that is off too and asks what was written): elsewhere a final copy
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
	if j.SrcOffFirst {
		return srcBackOffSaid
	}
	if j.SrcNetOffFirst {
		return srcBackNetSaid
	}
	if j.SrcWasOff && j.SrcStarted == nil {
		return "the source, which was off already before the final copy, stays off: hcimig did not shut it down and does not start it"
	}
	return usual
}

// srcBackOffSaid, srcBackNetSaid: what the machine's line says of a source
// put back for a cutover that did not happen until its reader answers
// (givenUpSourceEvent).
const (
	srcBackOffSaid = "the source, which was shut down before the final copy, is asked to start again by its reader (see the record for the result)"
	srcBackNetSaid = "the source, which was taken off the network before the final copy, is asked to have its network cards connected again by its reader (see the record for the result)"
)

// srcUntouchedNow is srcUntouched for a source that is to be left as it is
// and that hcimig knows is off: said, so that a person is not left to
// assume that it runs (the lab, release 146: "Nothing was done to the
// source" of a VM that was off). usual's first letter decides the case of
// the sentence. m.mu held.
func (m *Manager) srcUntouchedNow(j *Job, usual string) string {
	s := srcUntouched(j, usual)
	if s != usual || !m.keptOff(j) {
		return s
	}
	if usual != "" && usual[0] >= 'A' && usual[0] <= 'Z' {
		return sentenceStart(keptOffText)
	}
	return keptOffText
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
	if cut == "" {
		return m.srcUntouchedNow(j, usual)
	}
	j.CutSrc = ""
	j.SrcOffFirst, j.SrcNetOffFirst = false, false // put back here, not again by srcBackOnTick
	if j.SrcStarted != nil {
		return "The source was started (or connected) again outside hcimig while the cutover waited: hcimig does nothing to it"
	}
	after := "shutdown" // also for "was-off": goBackSource leaves it off (SrcWasOff)
	if cut == "net-off" {
		after = "disconnect"
	}
	said, _ := m.goBackSource(j, after, "the cutover was given up")
	return sentenceStart(said)
}

// givenUpReimage: a cutover was given up after its new VM was switched to
// its own disk and before it was started. The new VM is restarted from the
// hcimig image, as for a machine whose application group gave its cutover
// up, so that the next copy reaches it without a hand step; where hcimig
// cannot, the record says what to do (GivenUpSwitched keeps that until it
// is done). step, f: the record's step and fields for the line. m.mu held;
// the restart runs on its own.
func (m *Manager) givenUpReimage(j *Job, why, step string, f trace.F) {
	j.GivenUpSwitched = true
	id := j.ID
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil || !j.GivenUpSwitched {
			return
		}
		if err := m.reimage(j, why); err != nil {
			j.logStep(trace.Warn, step, trace.PhFail, "the new VM could not be restarted from the hcimig image ("+err.Error()+"): it stays switched to its own disk and off. "+restartFirst, f)
		}
		m.save()
	}()
}

// heldSrcState: what a cutover held after its order to the source (a
// before-start hook) says of the source while it waits: the state the
// order left it in, how long it stays so, and what a give-up does. m.mu
// held.
func (m *Manager) heldSrcState(j *Job) string {
	watched := ""
	if srcMeantOff(j) {
		watched = ". Its platform is asked about once a minute whether it still is; a change meanwhile is said here, and the new VM is not started from this copy then"
	}
	back := ": if the cutover is given up (Stop on this machine), hcimig puts it back as it was where it can, or says what to do by hand"
	switch {
	case j.SrcStarted != nil:
		return "the source was started (or connected) again outside hcimig after the final copy: the new VM is not started from this copy"
	case j.CutSrc == "off":
		return "the source was shut down for this cutover and STAYS OFF while the cutover waits (for as long as it waits; there is no time limit)" + back + watched
	case j.CutSrc == "net-off":
		return "the source was taken off the network for this cutover and STAYS OFF THE NETWORK while the cutover waits (for as long as it waits; there is no time limit)" + back + watched
	case j.CutSrc == "was-off":
		return "the source was off already before the final copy (hcimig did not shut it down, and does not start it): it stays off while the cutover waits, and also if the cutover is given up" + watched
	}
	if m.keptOff(j) {
		return keptOffText + ", while the cutover waits and also if it is given up"
	}
	return "nothing was done to the source: it stays as it is while the cutover waits"
}

// givenUpVM: what the give-up line says of a new VM that was switched to
// its own disk.
const givenUpVM = "The new VM was switched to its own disk and was not started: it is restarted from the hcimig image, so that it can be copied to again (the record says whether that worked; the next copy compares everything)"

// restartFirst: what a person does before the next copy of a machine whose
// new VM is still switched to its own disk after a given-up cutover.
const restartFirst = "Restart the new VM from the hcimig image first (on the machine's page: Start it from the boot image again), then copy or cut over again"

// switchedBeforeHold: the held cutover of j had switched its new VM to its
// own disk (every hold but the address one, which comes before the
// switch, on a destination hcimig operates). m.mu held.
func (m *Manager) switchedBeforeHold(j *Job) bool {
	if j.VM == nil || m.starterFor(j) == nil {
		return false
	}
	return j.HookHold != nil || j.SourceHold != nil && j.SourceHold.Why != "address"
}

// srcHeldText is what a cutover that waits for a person (a hold the person
// can release: an address that answered, a hook) says of a source that went
// off before its final copy: it stays so while the cutover waits. The lab,
// 2026-12-11: a domain controller shut down before its final copy was
// started again 2 s after the hold, wrote 520 directory objects, and the
// release went on from the old copy.
func srcHeldText(j *Job, usual string) string {
	if j.SrcOffFirst {
		return "the source, which was shut down before the final copy, STAYS OFF while the cutover waits (for as long as it waits; there is no time limit): it is started again only when the cutover is given up (Stop on this machine). Its platform is asked about once a minute whether it is still off; a source started meanwhile is said here, and the new VM is not started from this copy then"
	}
	if j.SrcNetOffFirst {
		return "the source, which was taken off the network before the final copy, STAYS OFF THE NETWORK while the cutover waits (for as long as it waits; there is no time limit): its cards are connected again only when the cutover is given up (Stop on this machine). Its platform is asked about once a minute whether they are still disconnected; a card connected meanwhile is said here, and the new VM is not started from this copy then"
	}
	if j.SrcWasOff && j.SrcStarted == nil {
		return "the source was off already before the final copy (hcimig did not shut it down, and does not start it): it is to stay off while the cutover waits. Its platform is asked about once a minute whether it is still off; a source started meanwhile is said here, and the new VM is not started from this copy then"
	}
	return usual
}

// cutoverHeld: j's cutover waits for a person who can let it go on from its
// final copy (Job.SourceHold, Job.HookHold).
func cutoverHeld(j *Job) bool {
	return j.State == "failed" && (j.SourceHold != nil || j.HookHold != nil)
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

// srcBackOnTick puts back the sources that were shut down, or taken off the
// network, for a cutover that is over without having happened. A cutover
// that waits for a person is not over: its source stays as it is
// (srcHeldText). m.mu held.
func (m *Manager) srcBackOnTick() {
	for _, j := range m.Jobs {
		if !j.SrcOffFirst && !j.SrcNetOffFirst || j.State == "cutover" || j.State == "syncing" || j.RetryAt != nil || j.busy != "" || j.Stopping != nil {
			continue
		}
		if cutoverHeld(j) || handOverOpen(j) || startUnknown(j) {
			continue // a person decides; what is known of the source is kept for that
		}
		if m.groupKeepsSourceOff(j) {
			// Its application group's cutover is not decided yet: the
			// sources of a group come back together, in start order, when
			// a person gives the cutover up (appgroupcut.go).
			continue
		}
		wasOff, wasNetOff := j.SrcOffFirst, j.SrcNetOffFirst
		j.SrcOffFirst, j.SrcNetOffFirst = false, false
		if j.State == "done" {
			continue // the cutover happened: the source stays off, or off the network
		}
		src := m.Nodes[j.SourceNode]
		if wasOff {
			if src == nil || !src.online() {
				j.logStep(trace.Warn, "power.source-on", "", "THE SOURCE IS STILL OFF: it was shut down before the final copy, the cutover did not happen, and its reader is not reporting, so hcimig cannot start it again. Start it on its own platform", nil)
			} else {
				m.enqueue(src, Command{Cmd: "start-source", Job: j.ID, Pass: j.PassNo})
				j.logStep(trace.Info, "power.source-on", trace.PhStart, "the cutover did not happen: the source, which was shut down before the final copy, is asked to start again by its reader", trace.F{"source": src.Name})
				m.srcBackAsked(j, "the cutover did not happen", srcBackOffSaid, false)
			}
		}
		if wasNetOff {
			if src == nil || !src.online() {
				j.logStep(trace.Warn, "power.source-on", "", "THE SOURCE IS STILL OFF THE NETWORK: its network cards were disconnected before the final copy, the cutover did not happen, and its reader is not reporting, so hcimig cannot connect them again. Connect them on its own platform (the record of the disconnect names each card and where it was)", trace.F{"how": "reconnect"})
			} else {
				m.enqueue(src, Command{Cmd: "reconnect-source", Job: j.ID, Pass: j.PassNo, Cards: j.SrcNetCards})
				j.logStep(trace.Info, "power.source-on", trace.PhStart, "the cutover did not happen: the source, which was taken off the network before the final copy, is asked to have its network cards connected again by its reader", trace.F{"source": src.Name, "how": "reconnect", "cards": len(j.SrcNetCards)})
				m.srcBackAsked(j, "the cutover did not happen", srcBackNetSaid, true)
			}
			j.SrcNetCards = nil
		}
		m.save()
	}
}

// shutdownFirst: is the source of j shut down before its final copy?
func shutdownFirst(j *Job, src *Node) bool {
	if j.after() != "shutdown" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil {
		return false // an agent in the guest cannot outlive its machine's shutdown
	}
	return offFirstPlatform(src.Machine.Platform)
}

// offFirstPlatform: the platforms whose reader takes a snapshot (or, for
// VMware, reads the plain disks) of a VM that is off and asks the
// platform's own record what was written, so a final copy of a VM that is
// off reads no more than one of a VM that runs; and whose reader does not
// need the guest's network. SCP was added 2026-12-10 (owner: "on scp also
// need same things").
func offFirstPlatform(p string) bool { return p == "vmware" || p == "hyperv" || p == "scp" }

// disconnectFirst: is the source of j taken off the network before its
// final copy? Where its platform disconnects the cards, so that the reader
// keeps reading: an agent that disabled its own machine's cards could send
// nothing any more, and the reader of a Nutanix VM cannot disconnect one at
// all (cannotDisconnect).
func disconnectFirst(j *Job, src *Node) bool {
	if j.after() != "disconnect" || j.Params["shutdown_order"] == "after" {
		return false
	}
	if src == nil || src.Machine == nil || src.AgentFiles != nil || src.Machine.BootImage {
		return false
	}
	return offFirstPlatform(src.Machine.Platform)
}
