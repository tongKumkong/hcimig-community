package manager

// A source that is gone before its cutover.
//
// A cutover begins with a final copy from the source. An old server whose disks
// die between its first copy and that evening cannot give one, and until
// 2026-12-25 hcimig then held a complete copy of it and had no way to start it.
//
// The order "start-from-copy" is that way: the new VM is started from the last
// copy that ended well. It is a cutover without a final copy: the copied system
// is adapted, and from there on all goes as after one (an address of the source
// that answers, the switch to its own disk, SCP, the hook, the start, the check).
// What is different:
//
//   - it is taken only when no final copy can be made: the source does not report,
//     or the last copy from it failed. What was written after the last copy is
//     lost: the order says so, and so do the record, the page and the report
//     (Job.FromCopy);
//   - a source that does not report is taken as gone, on the person's word.
//     Nothing is ordered from it and nothing waits for it. The job gets a new
//     token, so that the old machine cannot write to the new VM should somebody
//     switch it on again. When it reports again before the start, the new VM is
//     not started; after the start the check says it;
//   - a copy that broke off after the last good one may have written a part of its
//     changes: the new VM's disks are then of two different times, and its system
//     may not start. A person says that they go on all the same ("mixed").

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// FromCopy: the new VM of this machine is started from its last good copy
// (Job.FromCopy).
type FromCopy struct {
	At time.Time `json:"at"`           // when a person ordered it
	By string    `json:"by,omitempty"` // the account's name
	LastCopy
	// Gone: the source did not report: nothing was ordered from it.
	Gone bool `json:"gone,omitempty"`
	// Back: when a source that was gone reported again.
	Back *time.Time `json:"back,omitempty"`
	// Answers: what answered at its address when the start was ordered.
	Answers string `json:"answers,omitempty"`
	// Asked: the order to adapt the copied system, until the new VM answered it.
	Asked *AdaptAsked `json:"asked,omitempty"`

	goes bool // its answer is being taken (fromCopyGoes)
}

// LastCopy: the last copy that ended well, as far as the new VM holds it.
type LastCopy struct {
	// DataAt: the new VM holds the source as it was then. DataTo: that copy read
	// the machine at work, so what it holds is from between the two.
	DataAt time.Time  `json:"data_at"`
	DataTo *time.Time `json:"data_to,omitempty"`
	// Mixed: when a later copy began that broke off, after it had written a part
	// of its changes to the new VM's disks (or nothing says that it had not).
	Mixed *time.Time `json:"mixed,omitempty"`
}

// AdaptAsked is the order to adapt the copied system.
type AdaptAsked struct {
	At time.Time `json:"at"`
	// Run, Was: the new VM's program that has the order, and when its status had
	// last changed by then, by its own clock. A program that does not say which
	// order its status is about (an older one: no Status.Kept) is taken by that.
	Run string    `json:"run,omitempty"`
	Was time.Time `json:"was"`
	Try int       `json:"try"`
}

var (
	// goneAfter: how long a source is silent before the console offers a start
	// without it. A server that restarts takes minutes.
	goneAfter = 10 * time.Minute
	// adaptBegins: how long the new VM may take to begin with the order, and
	// adaptSilent: how long it may be silent.
	adaptBegins = 5 * time.Minute
	adaptSilent = 10 * time.Minute
)

// afterGone: what became of such a source at the cutover (Job.CutAfter);
// goneUntouched says it where a cutover stops.
const (
	afterGone     = "gone"
	goneUntouched = "the source does not report any more, and nothing was ordered from it"
)

// adaptTries: how often a new VM that is restarted in the middle of it is told.
const adaptTries = 3

// fromCopyRunning is the machine's line until its system is adapted.
const fromCopyRunning = "starting from the last copy: the copied system is prepared for the new VM. Nothing is read from the source"

// fromCopyCut: j's cutover is such a start: no copy runs in it.
func (j *Job) fromCopyCut() bool { return j.State == "cutover" && j.FromCopy != nil }

// fromCopyRuns: the new VM was told to adapt the copied system and has not
// answered.
func (j *Job) fromCopyRuns() bool { return j.fromCopyCut() && j.FromCopy.Asked != nil }

// sourceGone: this cutover goes on without its source, which did not report.
func (j *Job) sourceGone() bool { return j.FromCopy != nil && j.FromCopy.Gone }

// heldFromCopy: j's cutover was such a start, and waits for a person before the switch. It
// can be ordered again as it is, for one with another address for the new VM.
func heldFromCopy(j *Job) bool {
	n := len(j.Passes)
	return cutoverHeld(j) && heldBeforeSwitch(j) && n > 0 && j.Passes[n-1].FromCopy
}

// silent: nothing was heard from src for a while. Not one whose reader rests
// between two copies (readerrest.go).
func silent(src *Node) bool { return src == nil || src.Rest == nil && !src.online() }

// goodCopy: the last copy of j that ended well (nil: none), a final one that was
// given up included.
func (m *Manager) goodCopy(j *Job) (*LastCopy, *Pass) {
	var good, broke *Pass
	for i := len(j.Passes) - 1; i >= 0 && good == nil; i-- {
		switch p := &j.Passes[i]; {
		case p.FromCopy:
		case p.OK:
			good = p
		case p.Compared > 0 || p.Changed > 0:
			broke = p
		}
	}
	if good == nil {
		return nil, nil
	}
	c := &LastCopy{DataAt: good.Start.UTC()}
	if good.Final && j.FinalMoment != nil {
		c.DataAt = *j.FinalMoment
	} else if src := m.Nodes[j.SourceNode]; !good.Final && (good.Shadow == passLive || len(liveIn(j, good)) > 0 || liveLinux(src)) {
		to := good.Start.Add(time.Duration(good.Seconds * float64(time.Second))).UTC()
		c.DataTo = &to
	}
	if broke != nil {
		if st, ok := m.receiverStatus(j); !ok || st.Kept == nil || !*st.Kept {
			at := broke.Start.UTC()
			c.Mixed = &at
		}
	}
	if j.strayWrote() != nil && c.Mixed == nil {
		at := j.RecordLost.At
		c.Mixed = &at
	}
	return c, good
}

// lastCopyOf: what the console offers a start from, for a machine whose source
// cannot give a final copy (Job view, last_copy); nil: it can, as far as is
// known, or there is nothing to start. m.mu held.
func (m *Manager) lastCopyOf(j *Job) *LastCopy {
	if j.State != "synced" && j.State != "failed" || j.busy != "" || cutoverHeld(j) && !heldFromCopy(j) || startUnknown(j) || len(j.Passes) == 0 {
		return nil
	}
	src := m.Nodes[j.SourceNode]
	if silent(src) {
		if src != nil && m.now().Sub(src.LastSeen) < goneAfter {
			return nil
		}
	} else if !unreadableNow(j) {
		return nil
	}
	c, good := m.goodCopy(j)
	if good == nil || good.Final && good.Finalized && !good.GivenUp {
		return nil // (a final copy that is complete: the new VM is started from it)
	}
	return c
}

// unreadableNow: the last copy from j's source failed, and none is tried again
// by itself within minutes.
func unreadableNow(j *Job) bool {
	n := len(j.Passes)
	return j.State == "failed" && (j.RetryAt == nil || j.notThrough()) && n > 0 && !j.Passes[n-1].OK && !j.Passes[n-1].Stopped
}

// startFromCopy is the job action start-from-copy. arg: "yes", what was written
// after the last copy is lost, and a source that is silent stays off; "mixed", that
// and the new VM's disks may be of two times. m.mu held; released during the
// platform calls.
func (m *Manager) startFromCopy(j *Job, arg string) error {
	src, rcv := m.Nodes[j.SourceNode], m.Nodes[j.Receiver]
	c, good := m.goodCopy(j)
	switch {
	case j.State != "synced" && j.State != "failed":
		if good == nil && j.State != "done" && j.State != "cutover" {
			return errNoGoodCopy
		}
		return errors.New("a new VM is started from its last copy only before its cutover; this machine is " + stateWords(j.State))
	case good == nil:
		return errNoGoodCopy
	case cutoverHeld(j) && !heldFromCopy(j):
		return errors.New("the cutover of this machine waits for a person already, with all of its data on the new VM: start the new VM there, or give that cutover up first")
	case good.Final && good.Finalized && !good.GivenUp:
		return errors.New("the final copy of this machine is complete: start the new VM, nothing is missing on it")
	case !silent(src) && !unreadableNow(j):
		return fmt.Errorf("the source reports in, and its last copy ended well: cut over instead. The final copy brings over what was written there since %s", clockDay(c.DataAt))
	case j.Claimed != nil:
		return errors.New(m.claimText(j))
	case rcv == nil:
		return errors.New("this machine has no new VM yet")
	case !rcv.online():
		return errors.New("the new VM is not reporting in. Start it from the hcimig boot image again (on this machine's page), and give this order when it reports: what was copied is kept on its disks")
	}
	if inventory.HasRole(rolesOf(j), inventory.RoleDC) && (j.RoleAck == nil || j.RoleAck.Kind != inventory.RoleDC) {
		return errors.New(dcFromCopy)
	}
	if why := m.stayHold(j); why != "" {
		return errors.New(why)
	}
	if u := j.Unreadable; u != nil && !u.Accepted {
		return fmt.Errorf("%s of the source could not be read in the last copy, and the new VM has zeros there: its data may be damaged. To start it all the same, say first that the zeros are accepted (on this machine's page)", unreadableAmount(u.Bytes))
	}
	mc := m.copiedMachine(j)
	if mc == nil {
		return errors.New("hcimig does not know the disks of the copied machine any more, so its system cannot be prepared for the new VM")
	}
	if c.Mixed != nil && arg != "mixed" {
		return fmt.Errorf("a copy that began at %s broke off after it had changed some of the new VM's disks: they hold parts from %s and parts from then. The system may not start, and files and databases may be damaged. Make a snapshot of the new VM on its platform first; then order it with \"mixed\"", clockDay(*c.Mixed), clockDay(c.DataAt))
	}
	if arg != "yes" && arg != "mixed" {
		off := ""
		if silent(src) {
			off = ", and the old machine must stay off the network"
		}
		return fmt.Errorf("this needs your word (\"yes\"): the new VM is started as the source was %s. What was written there after that is lost%s", fromWords(c), off)
	}
	if err := m.scpCheckBeforeCutover(j, true); err != nil {
		return fmt.Errorf("SCP would not take the new VM: %v", err)
	}
	m.cancelRetry(j, "start-from-copy")
	m.heldOver(j)
	now := m.now()
	j.cutoverAsked(now)
	j.CutoverPlan, j.CutoverPlanBy = nil, ""
	m.cutoverBegins(j)
	m.answerBeforeStart(j)
	if src != nil {
		m.sourceDrop(j, src)
	}
	if silent(src) {
		j.SrcOffFirst, j.SrcNetOffFirst, j.SrcOffOrder = false, false, nil // nothing brings it back
	}
	m.loadTools(j)
	if rcv = m.Nodes[j.Receiver]; rcv == nil || j.State != "synced" && j.State != "failed" {
		return errors.New("this machine changed while the platform was asked: look at it, then give the order again") // (the lock was let go)
	}
	j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen, j.queueKey = nil, "", "", 0, 0, ""
	j.SourceWait, j.ReaderWait, j.PausedCopy, j.Paused, j.AheadOfLine = nil, nil, false, false, false
	j.RetryNo, j.FailedStep, j.Progress, j.final, j.GivenUpSwitched = 0, "", nil, true, false
	if r := j.RecordLost; r != nil {
		r.Stray = false // a person knows it, and the next copy, should there be one, compares everything
	}
	j.Memo = nil
	finalMomentsReset(j, true)
	at := c.DataAt
	j.FinalMoment = &at
	j.PassNo++
	j.Passes = append(j.Passes, Pass{Start: now, Final: true, FromCopy: true})
	j.FromCopy = &FromCopy{At: now.UTC(), LastCopy: *c, Gone: silent(src)}
	j.State, j.Detail = "cutover", fromCopyRunning
	m.newJobToken(j, "the new VM is started from its last copy: the source copies to it no more")
	m.serve(j, rcv)
	m.askAdapt(j, rcv, mc, 1)
	f := trace.F{"data_at": c.DataAt, "source_silent": j.FromCopy.Gone}
	msg := "CUTOVER started without a final copy, as ordered: the new VM is started from the last copy that ended well, as the source was " + fromWords(c) + ". What was written on the source after that is not on it"
	if c.Mixed != nil {
		f["mixed_since"] = *c.Mixed
		msg += ". A copy that began at " + clockDay(*c.Mixed) + " broke off after it had changed some of the disks: they are of two different times, and a person chose to go on"
	}
	j.logStep(trace.Warn, "cutover.from-copy", trace.PhStart, msg, f)
	m.save()
	return nil
}

var errNoGoodCopy = errors.New("no copy of this machine has ended well yet: there is nothing on the new VM to start from")

// dcFromCopy: an old state of a domain controller beside others that went on.
const dcFromCopy = "this machine is a domain controller, and its last copy is an old state of the directory. When the domain has other domain controllers, do not start this one: remove it from the domain there and build a new one. " +
	"When it was the only one, confirm that first (accept-role domain-controller)"

// sourceDrop takes back what src was told for j and has not fetched. m.mu held.
func (m *Manager) sourceDrop(j *Job, src *Node) {
	var q []Command
	for _, c := range src.queue {
		if c.Job != j.ID {
			q = append(q, c)
		}
	}
	src.queue = q
}

// fromWords: as of when the new VM holds the source: "at 14:05" or "between
// 14:05 and 15:10".
func fromWords(c *LastCopy) string {
	if c.DataTo == nil {
		return "at " + clockDay(c.DataAt)
	}
	return "between " + clockDay(c.DataAt) + " and " + clockDay(*c.DataTo)
}

// clockDay: a moment for a sentence, with its day.
func clockDay(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 MST") }

// copiedMachine: the machine as the sender of its last copy described it. The new
// VM keeps that in memory; when it was restarted since, it is put together from
// what is known of the source and from the set of its disks (Job.SrcDisks).
// m.mu held.
func (m *Manager) copiedMachine(j *Job) *inventory.Machine {
	if st, ok := m.receiverStatus(j); ok && st.Machine != nil && len(st.Machine.Disks) > 0 {
		return st.Machine
	}
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return nil
	}
	mc := *jobMachine(j, src.Machine)
	by := map[string]inventory.Disk{}
	var disks []inventory.Disk
	for _, d := range mc.Disks {
		by[d.Name] = d
		if j.copied(d.Name) {
			disks = append(disks, d)
		}
	}
	if len(j.SrcDisks) > 0 {
		disks = nil
		for _, r := range j.SrcDisks {
			d, known := by[r.Name]
			if !known {
				d = inventory.Disk{Name: r.Name}
			}
			d.Size = r.Size
			disks = append(disks, d)
		}
	}
	if len(disks) == 0 {
		return nil
	}
	mc.Disks, mc.EmptyDisks = disks, j.EmptyAs
	return &mc
}

// askAdapt orders the new VM to adapt the copied system. m.mu held.
func (m *Manager) askAdapt(j *Job, rcv *Node, mc *inventory.Machine, try int) {
	var q []Command
	for _, c := range rcv.queue {
		if c.Cmd != "adapt" {
			q = append(q, c)
		}
	}
	rcv.queue = q
	st, _ := m.receiverStatus(j)
	j.FromCopy.Asked = &AdaptAsked{At: m.now().UTC(), Run: st.Run, Was: st.Updated, Try: try}
	o := map[string]string{}
	m.adaptOptions(j, m.Nodes[j.SourceNode], rcv, o, false)
	for i, c := range m.addrsNow(j) {
		for len(j.AddrsTold) <= i {
			j.AddrsTold = append(j.AddrsTold, nil)
		}
		if c != nil {
			l := []string{c.ip}
			for _, a := range j.AddrsTold[i] {
				if a != c.ip {
					l = append(l, a)
				}
			}
			j.AddrsTold[i] = l
		}
	}
	m.enqueue(rcv, Command{Cmd: "adapt", Final: true, Job: j.ID, Pass: j.PassNo, Machine: mc, Options: o, Tools: m.toolsFor(j, rcv)})
}

// fromCopyStatus: n, a new VM, said something of itself. m.mu held.
func (m *Manager) fromCopyStatus(n *Node) {
	if j := m.Jobs[n.JobID]; j != nil && j.Receiver == n.ID && j.fromCopyRuns() {
		m.fromCopyLook(j)
	}
}

// fromCopyLook: how the new VM of j is getting on with that order. m.mu held.
func (m *Manager) fromCopyLook(j *Job) {
	f, rcv := j.FromCopy, m.Nodes[j.Receiver]
	if f.goes || j.busy != "" {
		return
	}
	a, now := f.Asked, m.now()
	st, ok := m.receiverStatus(j)
	about := st.Adapt == j.PassNo || st.Kept == nil && !st.Updated.Equal(a.Was)
	switch {
	case rcv == nil:
		m.fromCopyStuck(j, "the new VM is not known to hcimig any more")
	case !rcv.online():
		if now.Sub(rcv.LastSeen) > adaptSilent {
			m.fromCopyStuck(j, "the new VM stopped reporting while the copied system was prepared")
		}
	case ok && a.Run != "" && st.Run != a.Run:
		// Its program is another one: the VM was restarted. What the adaptation did
		// so far stays on the disks, and it is run again on them.
		mc := m.copiedMachine(j)
		if a.Try >= adaptTries || mc == nil {
			m.fromCopyStuck(j, "the new VM was restarted while the copied system was prepared")
			return
		}
		j.logStep(trace.Warn, "cutover.from-copy", "", "the new VM was restarted while the copied system was prepared: that begins again", trace.F{"try": a.Try + 1})
		m.serve(j, rcv)
		m.askAdapt(j, rcv, mc, a.Try+1)
		m.save()
	case ok && about && (st.Phase == "finalized" || st.Phase == "failed"):
		f.goes = true
		go m.fromCopyGoes(j.ID, st)
	case ok && !about && now.Sub(a.At) > adaptBegins:
		m.fromCopyStuck(j, "the new VM did not begin to prepare the copied system")
	}
}

// fromCopyStuck ends such a start before anything was switched. m.mu held.
func (m *Manager) fromCopyStuck(j *Job, why string) {
	j.FromCopy.Asked = nil
	p := &j.Passes[len(j.Passes)-1]
	p.Seconds, p.Error = time.Since(p.Start).Seconds(), why
	j.State, j.Detail = "failed", why+". Look at its screen on the platform. When it reports again, start from the last copy again: what was copied is kept"
	j.failStep("finalize")
	j.logStep(trace.Error, "cutover.from-copy", trace.PhFail, j.Detail, nil)
	m.save()
}

// fromCopyGoes takes the new VM's answer and goes on with the cutover.
func (m *Manager) fromCopyGoes(id string, st transfer.Status) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || !j.fromCopyRuns() {
		return
	}
	j.FromCopy.Asked, j.FromCopy.goes = nil, false
	p := &j.Passes[len(j.Passes)-1]
	p.Seconds, p.OK = time.Since(p.Start).Seconds(), true // the data is that of the last good copy
	log := st.Log
	if strings.TrimSpace(log) == "" {
		log = "FINALIZE FAILED: " + orText(st.LastError, "the new VM gave no reason")
	}
	j.adapted(p, st.Phase == "finalized" && st.Finalized, log)
	if !m.goneCameBack(j, false) {
		m.finalAdapted(j, p)
	}
	m.save()
}

// fromCopyBy records who ordered it (noteCutoverBy). m.mu held.
func (m *Manager) fromCopyBy(j *Job, who string) {
	if f := j.FromCopy; f != nil && f.By == "" {
		f.By, j.CutoverBy = who, who
	}
}

// rowFromCopy: the check's row for a new VM that was started from a copy which is
// not of one point in time.
const rowFromCopy = "from-copy"

// fromCopyRow puts it into the check after the cutover. m.mu held.
func (m *Manager) fromCopyRow(j *Job, now time.Time) {
	f := j.FromCopy
	if f == nil || f.DataTo == nil && f.Mixed == nil {
		return
	}
	why := "the new VM was started from a copy that was read while the source was running (" + fromWords(&LastCopy{DataAt: f.DataAt, DataTo: f.DataTo}) + ")"
	if f.Mixed != nil {
		why = "the new VM was started from its last copy, and a later one, begun at " + clockDay(*f.Mixed) + ", had changed some of its disks before it broke off"
	}
	j.Check.set(rowFromCopy, rowLook, why+". File systems, files and databases may be damaged: check them on the new VM", now)
}

// ---------------------------------------------------------------------------
// The old machine

// goneCameBack: j's source, which was gone when the start from the last copy was
// ordered, has reported since, and the new VM is not started yet. It is not started
// then: there is something to bring over again. switched: the new VM was set to
// its own disk already, so that it takes no copy before it is restarted from the
// boot image. m.mu held.
func (m *Manager) goneCameBack(j *Job, switched bool) bool {
	f := j.FromCopy
	if f == nil || !f.Gone || f.Back == nil && silent(m.Nodes[j.SourceNode]) {
		return false
	}
	if f.Back == nil {
		now := m.now().UTC()
		f.Back = &now
	}
	f.Gone = false // from here on it is a source like any other
	j.SourceHold, j.HookHold, j.StartRefused = nil, nil, ""
	j.Passes[len(j.Passes)-1].GivenUp = true
	j.GivenUpSwitched = switched
	do := "Cut over: the final copy brings over what is new on the source"
	if switched {
		do = "Start the new VM from the boot image again, then cut over: the final copy brings over what is new on the source"
	}
	j.State, j.Detail = "failed", "the new VM was not started: the source reports again since "+clockAt(*f.Back)+". "+do+
		". If the old machine is not to be used any more, take it off the network and start from the last copy again"
	j.addLog(j.Detail)
	j.failStep("power.source-off")
	m.save()
	return true
}

// goneAnswers: something answers at the address of a source that was given up as
// gone (the look from the manager when the cutover began, answerBeforeStart). It may
// still be at work, with only the hcimig on it gone: said once, before the new VM is
// switched, and a person starts it or not. m.mu held.
func (m *Manager) goneAnswers(j *Job) bool {
	b := j.AnswerBefore
	if !j.sourceGone() {
		return false
	}
	j.AnswerBefore, j.WebLook = nil, nil // it says nothing about what the new VM has to do
	if b == nil || b.How == "none" || j.FromCopy.Answers != "" || !m.hcimigStarts(j) {
		return false
	}
	j.FromCopy.Answers = b.words()
	lead := "the new VM is ready but was not started: "
	if n := len(j.Passes); n > 0 && !j.Passes[n-1].Finalized {
		lead = "the new VM was not started, because something answers at its address: "
	}
	j.State, j.Detail = "failed", lead+b.words()+". That is the source's address, so the old machine may still be at work, or another machine has its address. Take it off the network, then start the new VM"
	j.addLog(j.Detail)
	j.failStep("address.look")
	m.save()
	return true
}

// goneAnswersNow is goneAnswers for a person who starts the new VM although the copied system
// could not be prepared: nobody was told then what answers there, and that look is as old
// as the start from the last copy, so it is made again. m.mu held; released meanwhile.
func (m *Manager) goneAnswersNow(j *Job) bool {
	if b := j.AnswerBefore; b != nil && j.sourceGone() && j.FromCopy.Answers == "" && m.hcimigStarts(j) {
		ports, _ := m.portsBefore(j)
		var now AnswerLook
		m.platform(j, "looking whether something answers at the source's address", func() error {
			now = answerLook(b.Addr, ports, true)
			return nil
		})
		j.AnswerBefore = &now
	}
	return m.goneAnswers(j)
}

// goneNotTold: nothing is ordered from a source that is gone. The check after the
// cutover keeps what is known of it. m.mu held.
func (m *Manager) goneNotTold(j *Job, src *Node) {
	last := ""
	if src != nil && !src.LastSeen.IsZero() {
		last = " (last heard " + clockDay(src.LastSeen) + ")"
	}
	j.CutAfter = afterGone
	j.SrcUnsure = &SrcUnsure{At: m.now().UTC(), Text: "the source does not report any more" + last + ", and a person said that it is gone", Person: true}
	j.logStep(trace.Info, "power.source-off", trace.PhSkip, "nothing is ordered from the source: it does not report any more"+last+". Keep the old machine off the network: it and the new VM are the same machine", nil)
}

// goneSourceSeen: n reported. It was given up as gone for a start from the last
// copy: before the start, that is stopped (goneCameBack); after it, the check says
// that the old machine is there again. m.mu held.
func (m *Manager) goneSourceSeen(n *Node) {
	if n.Kind != "agent" || n.JobID == "" {
		return
	}
	j := m.Jobs[n.JobID]
	if j == nil || j.SourceNode != n.ID || !j.sourceGone() || j.FromCopy.Back != nil {
		return
	}
	now := m.now().UTC()
	switch {
	case j.State == "cutover" || cutoverHeld(j):
		j.FromCopy.Back = &now
		j.logStep(trace.Warn, "power.source-off", "", "the source reports again, before the new VM is started", nil)
	case j.State == "done":
		if m.srcKnownOff(j) {
			return // its platform is there again, and the old VM is off
		}
		j.FromCopy.Back = &now
		who := "the old machine reports again since "
		if n.VMRef != "" && n.AgentFiles == nil {
			who = "the old VM can be read again through its platform since "
		} else if n.Machine != nil && n.Machine.BootImage {
			who = "the old machine reports from the hcimig boot image since "
		}
		j.SrcUnsure = &SrcUnsure{At: now, On: true, Person: true, Text: who + clockDay(now) + ". It is the same machine as the new VM, and holds what was written after the last copy. Take it off the network"}
		j.logStep(trace.Warn, "power.source-off", "", j.SrcUnsure.Text, nil)
		m.srcUnsureRow(j, time.Now())
		m.checkJudge(j, time.Now())
	default:
		j.FromCopy.Gone = false // that start did not happen, and the source can be read again
	}
	m.save()
}

// goneTick: an old machine that had come back after the start is silent again: a
// person took it off, or it died for good. m.mu held.
func (m *Manager) goneTick() {
	for _, j := range m.Jobs {
		if j.State != "done" || !j.sourceGone() || j.FromCopy.Back == nil || j.SrcUnsure == nil || !j.SrcUnsure.On {
			continue
		}
		src := m.Nodes[j.SourceNode]
		if src != nil && !m.srcKnownOff(j) && (!silent(src) || m.now().Sub(src.LastSeen) < goneAfter) {
			continue
		}
		j.FromCopy.Back = nil
		j.SrcUnsure.On, j.SrcUnsure.Text = false, "the old machine had reported again since "+clockDay(j.SrcUnsure.At)+", and is off or silent now"
		j.logStep(trace.Info, "power.source-off", trace.PhOK, j.SrcUnsure.Text, nil)
		m.srcUnsureRow(j, time.Now())
		m.checkJudge(j, time.Now())
		m.save()
	}
}
