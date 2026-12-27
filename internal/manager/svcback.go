package manager

// Services stopped on a source for its final copy, and their way back.
//
// The setting and the order are in winsource.go, the agent's side is in
// cmd/hcimig/services.go. A service that was stopped on a machine in use has
// to come back whenever the cutover does not happen, whoever is gone at that
// moment, so neither side trusts one order:
//
//   - the agent says with each poll what is stopped on its machine for a
//     final copy that is over (ServicesHeld), and the manager answers with
//     the order that fits its job: start them, or keep them stopped because
//     the new VM took over. An order that was lost, a manager that was
//     restarted, a job that is gone: the next poll sets it right;
//   - an order to start them stands until the agent has said what became of
//     it (ServicesReport.Back);
//   - an agent that does not hear this manager for servicesAlone after the
//     final copy starts them by itself. It is told as soon as the new VM took
//     over (CmdKeepServices), and then does not;
//   - a machine that is started again starts its services itself, and a
//     person or a monitor can start one: the agent looks, says with each poll
//     that they do not count as stopped any more (ServicesHeld.Again), and is
//     asked once more right before the new VM is started (servicesFresh);
//   - from that start on, silence is no sign any more that the source is the
//     machine in use. So the same question tells it that they stay stopped
//     whatever becomes of this manager, and the new VM is started when the agent
//     has that on its disk (ServicesStay). Until it has said so the cutover waits
//     (servicesWait): it goes on by itself with that word, or on a person's.
//
// An agent from before 2026-12-24 says and knows none of this: it gets one
// order, as before.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const (
	// KnowsServices: this agent does all of the above, on Windows and on
	// Linux (RegisterReq.Knows).
	KnowsServices = "services-back"
	// KnowsServicesLook: this agent looks whether what it stopped is stopped
	// still (ServicesHeld.Again), and at once when it is asked
	// (CmdServicesLook; the option "id" is the mark of the question).
	KnowsServicesLook = "services-look"
	CmdServicesLook   = "services-look"
	// KnowsServicesStay: with that question this agent takes that they stay
	// stopped until this manager says otherwise (the option "stay").
	KnowsServicesStay = "services-stay"
	// CmdKeepServices: the new VM took over; what was stopped for its final
	// copy stays stopped on the old machine.
	CmdKeepServices = "keep-services"
	// KnowsServiceNames: this agent takes every name that a Windows service can
	// have here (winSvcName), and what the Services window displays.
	KnowsServiceNames = "service-names"
	// The stages an agent says of what it stopped (ServicesHeld.Stage).
	ServicesCopied = "copied" // the final copy ended well, no word yet that the new VM took over
	ServicesStay   = "stay"   // the new VM is about to be started: the agent does not start them by itself any more
	ServicesKept   = "kept"   // the word that it took over came
)

var (
	// servicesAlone: Command.ServicesAlone. Longer than a restart of this
	// manager or of its machine takes, and as long as a kept pause lasts.
	servicesAlone = 15 * time.Minute
	// svcAskAgain: an order nobody answered is given again after this long,
	// each time after twice as long, at most svcAskMost.
	svcAskAgain = time.Minute
	svcAskMost  = 15 * time.Minute
	// svcLookWait: how long the start of a new VM waits for the answer to
	// CmdServicesLook. An agent that reports has the order at once.
	svcLookWait = 20 * time.Second
)

// Job.SrcSvcStay.
const (
	svcStayAsked = "asked"
	svcStaySaid  = "said"
)

// holdServices: SourceHold.Why of a cutover that waits for the source's word
// that they stay stopped (servicesWait).
const holdServices = "services"

// ServicesHeld is an agent's word, with a poll, on the services that are
// stopped on its machine for a final copy that is over.
type ServicesHeld struct {
	Job      string   `json:"job"`
	Services []string `json:"services"`
	Stage    string   `json:"stage,omitempty"` // "": from a release that did not note it
	// Again: why they do not count as stopped since that copy any more: the
	// machine was restarted, or one of them was started there.
	Again string `json:"again,omitempty"`
	// Look: this answers the question of that mark (CmdServicesLook).
	// LookError: whether they are stopped could not be seen. StayError: that
	// they stay so could not be written down there (the option "stay").
	Look      string `json:"look,omitempty"`
	LookError string `json:"look_error,omitempty"`
	StayError string `json:"stay_error,omitempty"`
}

// svcOrder is the last order a node was given about them.
type svcOrder struct {
	job, cmd string
	at       time.Time
	times    int
}

// due counts an order about to be given; false: the same one is still young.
func (o *svcOrder) due(job, cmd string, now time.Time) bool {
	if o.job != job || o.cmd != cmd {
		*o = svcOrder{job: job, cmd: cmd}
	}
	wait := svcAskAgain << uint(o.times)
	if o.times > 4 || wait > svcAskMost {
		wait = svcAskMost
	}
	if o.times > 0 && now.Sub(o.at) < wait/2 {
		return false
	}
	o.at, o.times = now, o.times+1
	return true
}

// StartServicesBy is what a person types on the machine to start services
// again, in this order. Names of systemd units carry their kind.
func StartServicesBy(goos string, names []string) string {
	var c []string
	if goos == "windows" {
		for _, n := range names {
			c = append(c, `net start "`+n+`"`)
		}
		return strings.Join(c, " & ")
	}
	units := true
	for _, n := range names {
		units = units && strings.Contains(n, ".")
	}
	for _, n := range names {
		if strings.Contains(n, `\`) {
			n = "'" + n + "'"
		}
		if units {
			c = append(c, n)
		} else {
			c = append(c, "service "+strings.TrimSuffix(n, ".service")+" start")
		}
	}
	if units {
		return "systemctl start " + strings.Join(c, " ")
	}
	return strings.Join(c, "; ")
}

// svcUndecided: it is still open whether j's cutover happens, or it goes on:
// what was stopped for it stays stopped. Not any more once the source reports
// on an ordinary copy: its final copy is over. Before that it may still run
// it, and refuse the ordinary one (resumeLost). Also while the platform is
// asked whether the new VM runs (it may serve already), and while a hand-over
// to SCP that failed waits for a person (the machine is "done" then, and its
// new VM is not started). m.mu held.
func svcUndecided(j *Job) bool {
	copyOpen := j.State == "syncing" && (j.Progress == nil || j.progPass != j.PassNo)
	return j.State == "cutover" || copyOpen || j.RetryAt != nil && !j.notThrough() || j.busy != "" || j.Stopping != nil || j.GroupWait != nil || j.SourceHold != nil || cutoverHeld(j) || startUnknown(j) || handOverOpen(j)
}

// servicesOut: the source of a cutover that waits runs, and the services that
// were stopped on it for the final copy do not: a person who is told that the
// source was not touched would think that it serves ("": none are stopped).
func servicesOut(j *Job) string {
	if len(j.SrcSvcStopped) == 0 || j.SrcSvcAgain != "" {
		return ""
	}
	return "the source runs, " + servicesOutWords(j)
}

func servicesOutWords(j *Job) string {
	return "but the services stopped on it for the final copy are still stopped (" + strings.Join(j.SrcSvcStopped, ", ") + "), so nobody can use them"
}

const servicesOutUntil = " while the cutover waits, with no time limit. If you give this cutover up, hcimig starts them again"

// noteServicesHeld takes an agent's word with its poll (hPoll).
func (m *Manager) noteServicesHeld(id, secret string, h *ServicesHeld) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Nodes[id]; n != nil && n.Kind == "agent" && m.secretOK(n, secret) && h.Job != "" {
		m.servicesHeldSaid(n, h)
	}
}

// servicesHeldSaid takes that word, with a poll or as the answer to
// CmdServicesLook. m.mu held.
func (m *Manager) servicesHeldSaid(n *Node, h *ServicesHeld) {
	j := m.Jobs[h.Job]
	if j != nil && j.SourceNode != n.ID {
		j = nil
	}
	if j != nil && j.State == "cutover" && !finalOver(j) {
		return // the word on the copy before: the one ordered now stops them again
	}
	switch {
	case h.Stage == ServicesCopied, h.Stage == ServicesStay && j != nil:
	case h.Stage == ServicesStay:
		if n.svcOrder.due(h.Job, "", m.now()) && n.svcOrder.times == 1 {
			m.logf("%s: services stay stopped on this source (%s) for a new VM that was about to be started. This manager does not have that migration any more and cannot know whether the new VM took over. If the source is the machine in use, start them there", n.Name, clipWords(strings.Join(h.Services, ", "), 400))
		}
		return
	case h.Stage == ServicesKept && j != nil:
		m.servicesStaySaid(j)
		if !wentBackNow(j) && (j.State == "done" || j.SrcSvcStay == "") {
			return // (told so before the start of a new VM that did not take over: as one that says "stay")
		}
	default:
		return
	}
	switch {
	case h.Again != "" && j != nil:
		m.servicesRun(j, h.Again, servicesOutWords(j), trace.F{"stopped": h.Services, "why": clipWords(h.Again, 400)})
	case h.Stage == ServicesStay:
		m.servicesStaySaid(j)
	case h.Stage == ServicesCopied && j != nil && j.SrcSvcStay == svcStaySaid:
		j.SrcSvcStay = svcStayAsked
	}
	switch {
	case j != nil && j.State == "done" && !handOverOpen(j):
		if n.svcOrder.due(h.Job, CmdKeepServices, m.now()) {
			m.enqueue(n, Command{Cmd: CmdKeepServices, Job: h.Job})
		}
	case j != nil && svcUndecided(j) && (h.Again == "" || j.StartOrdered != nil):
		if h.Look == "" {
			m.servicesAskAgain(j, true)
		}
	default:
		// With Again also while the cutover waits: the source is the machine
		// in use again, and a part of its services helps nobody. Not while the
		// new VM is being started (on a person's word).
		if !n.svcOrder.due(h.Job, "start-services", m.now()) {
			return
		}
		m.enqueue(n, Command{Cmd: "start-services", Job: h.Job, Services: h.Services})
		if j != nil && (j.toldToRun() || j.LostPass != 0) {
			j.lostGone() // they run from here
			m.save()
		}
		if n.svcOrder.times == 1 && (j == nil || len(j.SrcServices) == 0) {
			msg := fmt.Sprintf("%s: services are still stopped on this source for a cutover that did not happen (%s): it is told to start them again", n.Name, clipWords(strings.Join(h.Services, ", "), 400))
			if j != nil {
				j.logStep(trace.Warn, "source.services", "", msg, trace.F{"services": h.Services})
			} else {
				m.logf("%s", msg)
			}
		}
	}
}

// toldToRun notes that the source is told to start them again after a complete
// final copy. A person who has the new VM started from it all the same hears that
// first (servicesRanAgain), also while the order is on its way: it may be carried
// out during that start. Reports whether this is new. m.mu held.
func (j *Job) toldToRun() bool {
	if _, whole := finalCopyEnd(j); !whole || j.SrcSvcAgain != "" {
		return false
	}
	j.SrcSvcAgain = "hcimig told it to start them, because the cutover did not happen"
	return true
}

// servicesKeep tells the source of a cutover that is done to leave stopped
// what it stopped for it, before anything else is asked of it. m.mu held.
func (m *Manager) servicesKeep(j *Job) {
	src := m.Nodes[j.SourceNode]
	if j.SrcSvcAgain != "" && j.CutSrc == "" {
		// The new VM runs all the same: on a person's word, or because its
		// start was not known to have worked (startUnknown).
		j.logStep(trace.Warn, "source.services", "", "the source is at work again beside the new VM: the services that were stopped for the final copy run on it ("+j.SrcSvcAgain+"). What reaches it is not on the new VM: shut it down, or stop them there", nil)
	}
	if len(j.SrcServices) == 0 || src == nil || !contains(src.Knows, KnowsServices) || svcSourceGone(j) {
		return
	}
	src.svcOrder.due(j.ID, CmdKeepServices, m.now())
	m.enqueue(src, Command{Cmd: CmdKeepServices, Job: j.ID, Pass: j.PassNo})
	if m.svcUnconfirmed(j) {
		u := &SvcUnsure{At: m.now().UTC(), Services: j.SrcSvcStopped, Back: m.svcAloneAt(j)}
		j.SvcUnsure = u
		j.logStep(trace.Warn, "source.services", "", "the source has not confirmed that the services stopped on it for the final copy stay stopped ("+strings.Join(u.Services, ", ")+"): its agent starts them again at "+clockAt(u.Back)+", beside the new VM, unless it hears this manager before. Shut the source down, or keep them stopped there by hand",
			trace.F{"services": u.Services, "alone_s": int(servicesAlone / time.Second), "back": u.Back})
	}
}

// SvcUnsure: the new VM was started although the source had not confirmed that
// what was stopped on it for the final copy stays stopped (Job.SvcUnsure). It is
// a row of the check after the cutover until the source has said what became of
// them.
type SvcUnsure struct {
	At       time.Time `json:"at"`
	Services []string  `json:"services"`
	// Back: its agent starts them again then, unless it hears this manager before.
	Back time.Time `json:"back"`
	// Said: when it confirmed. Ran: why they run there again instead.
	Said *time.Time `json:"said,omitempty"`
	Ran  string     `json:"ran,omitempty"`
}

// rowServices: the check's row for that.
const rowServices = "services-stay"

// svcUnsureRow puts it into the check. m.mu held.
func (m *Manager) svcUnsureRow(j *Job, now time.Time) {
	u := j.SvcUnsure
	if u == nil || j.Check == nil {
		return
	}
	names := strings.Join(u.Services, ", ")
	switch {
	case u.Ran != "":
		j.Check.set(rowServices, rowLook, "the source is at work beside the new VM: "+u.Ran+". What reaches it is not on the new VM. Shut it down, or stop its services", now)
	case u.Said != nil:
		j.Check.set(rowServices, rowChecked, "the services stopped on the source stay stopped ("+names+"): it confirmed that at "+u.Said.Format(checkTime)+", after the new VM was started", now)
	default:
		j.Check.set(rowServices, rowLook, "the source has not confirmed that the services stopped on it stay stopped ("+names+"): its agent starts them again at "+u.Back.Format(checkTime)+", beside the new VM, unless it hears this manager before. Shut the source down, or keep them stopped there yourself", now)
	}
}

// svcUnsureOver: the source has said what became of them (ran: why they run
// again; "": they stay stopped). m.mu held.
func (m *Manager) svcUnsureOver(j *Job, ran string) {
	u := j.SvcUnsure
	if u == nil || u.Ran != "" || ran == "" && u.Said != nil {
		return
	}
	if u.Ran = ran; ran == "" {
		at := m.now().UTC()
		u.Said = &at
		j.logStep(trace.Info, "source.services", trace.PhOK, "the source has confirmed now that the services stopped on it for the final copy stay stopped ("+strings.Join(u.Services, ", ")+")", nil)
	}
	if j.Check != nil {
		m.svcUnsureRow(j, time.Now())
		m.checkJudge(j, time.Now())
	}
	m.save()
}

// svcUnconfirmed: services were stopped on j's source for its final copy, and
// it has not said that it leaves them stopped also when it does not hear this
// manager any more. An agent from before 2026-12-24 never starts them by itself.
// One that took the order to go off does not either: it removed itself first, and
// its record of them. m.mu held.
func (m *Manager) svcUnconfirmed(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return !j.sourceGone() && len(j.SrcSvcStopped) > 0 && j.SrcSvcAgain == "" && j.SrcSvcStay != svcStaySaid && src != nil && contains(src.Knows, KnowsServices) && (j.CutSrc == "" || !offOrderTaken(j, src))
}

// svcHolds: j's new VM is not started before that word, because nothing else
// keeps the two from serving at once: the source is left at work. (One that
// goes off: offWaits.) m.mu held.
func (m *Manager) svcHolds(j *Job) bool {
	return m.svcUnconfirmed(j) && j.after() == "keep" && m.hcimigStarts(j)
}

// svcAloneAt: when the source's agent starts them by itself, unless it hears
// this manager before. m.mu held.
func (m *Manager) svcAloneAt(j *Job) time.Time {
	at := m.now()
	if src := m.Nodes[j.SourceNode]; src != nil {
		at = src.LastSeen
	}
	if end, ok := finalCopyEnd(j); ok && end.After(at) {
		at = end
	}
	return at.Add(servicesAlone).UTC()
}

// servicesWait holds j's cutover, its new VM ready and not started, until the
// source has confirmed that they stay stopped. Reports whether it does. m.mu held.
func (m *Manager) servicesWait(j *Job) bool {
	if !m.svcHolds(j) {
		return false
	}
	h := &SourceHold{At: m.now().UTC(), Why: holdServices, After: j.after(), Final: finalFrom(j), Reason: j.svcAskWhy}
	j.SourceHold = h
	m.holdServicesToo(j)
	j.State, j.Detail = "failed", m.heldDetail(j)
	j.logStep(trace.Warn, "source.services", trace.PhFail, j.Detail, trace.F{"services": h.Services, "back": h.ServicesBack})
	j.failStep(stepSvcStay)
	m.save()
	return true
}

// stepSvcStay: Job.FailedStep of a cutover that waits so.
const stepSvcStay = "source.services-stay"

const directoryWaits = ". It is a domain controller, and both at work would damage the directory, so the new VM cannot be started by hand here: it starts by itself as soon as the source has confirmed. Otherwise give this cutover up and cut over again. If the source is lost for good, start the new VM on the platform, then here"

// servicesHoldText is the line of a machine that waits so. m.mu held.
func (m *Manager) servicesHoldText(j *Job) string {
	h, heard := j.SourceHold, "it did not answer"
	if src := m.Nodes[j.SourceNode]; h.Reason != "" {
		heard = "it says: " + h.Reason
	} else if src != nil && !src.LastSeen.IsZero() {
		heard += ", and was last heard at " + clockAt(src.LastSeen)
	}
	line := "the new VM is ready but was not started: the source has not confirmed that the services stopped on it for the final copy stay stopped (" + strings.Join(h.Services, ", ") + "); " + heard
	if h.ServicesBack != nil {
		line += ". Its agent starts them again at " + clockAt(*h.ServicesBack) + " unless it reaches this manager before, and both machines would be at work"
	}
	if directoryStopped(j) {
		return line + directoryWaits
	}
	return line + ". The new VM starts by itself as soon as the source has confirmed. If the source is off, or you made sure that they stay stopped there, start the new VM here"
}

// servicesStaySaid: j's source has it on its disk that they stay stopped,
// whatever becomes of this manager. A cutover that waited for that goes on.
// m.mu held.
func (m *Manager) servicesStaySaid(j *Job) {
	if src := m.Nodes[j.SourceNode]; src == nil || !contains(src.Knows, KnowsServicesStay) {
		j.svcLookID = "" // its poll is the answer (servicesAsk)
	}
	if j.SrcSvcStay == svcStayAsked {
		j.SrcSvcStay, j.svcAskWhy = svcStaySaid, ""
		m.save()
	}
	m.svcUnsureOver(j, "")
	h := j.SourceHold
	if h == nil || h.Why != holdServices || h.going || j.State != "failed" || j.busy != "" || j.SrcSvcStay != svcStaySaid {
		return
	}
	h.going = true
	j.logStep(trace.Info, "source.services", trace.PhOK, "the source has confirmed that the services stopped for the final copy stay stopped ("+strings.Join(h.Services, ", ")+"). The new VM that waited for this is started", nil)
	go m.startHeld(j.ID, 0)
}

// runsAlready: the platform says that j's new VM runs. m.mu held; released for
// the platform.
func (m *Manager) runsAlready(j *Job) bool {
	drv, err := m.driverFor(j)
	if err != nil {
		return false
	}
	runs, err := m.newVMRuns(j, drv)
	return err == nil && runs
}

// servicesFresh asks j's source, right before it is told to go off and the new
// VM is started, whether the services stopped for the final copy are stopped
// still (what its polls say can be a minute old), and to leave them so whatever
// becomes of this manager. It waits for the answer, svcLookWait at most. A
// source that does not report, was not heard since the cutover waits for it, or
// was told to go off, is not asked. m.mu held; released while it waits.
func (m *Manager) servicesFresh(j *Job) {
	if j.CutSrc != "" || heldForSource(j) {
		return
	}
	if h, src := j.SourceHold, m.Nodes[j.SourceNode]; h != nil && h.Why == holdServices && src != nil && !src.LastSeen.After(h.At) || !m.servicesAsk(j, false) {
		return
	}
	m.platform(j, "asking the source whether its services are still stopped", func() error {
		for wait := true; wait && !m.closedNow(); time.Sleep(20 * time.Millisecond) {
			m.locked(func() { wait = m.servicesAwaited(j) })
		}
		return nil
	})
}

// servicesAsk puts the question to j's source; false: there is nothing to ask,
// or nobody who would answer. Where the start waits for the second part of the
// answer (svcHolds), an agent that does not know that part gets the order to keep
// them stopped now, after the first one (servicesLooked), and its next poll says
// that it took it (ServicesKept). heard: this is its poll. m.mu held.
func (m *Manager) servicesAsk(j *Job, heard bool) bool {
	src := m.Nodes[j.SourceNode]
	if len(j.SrcSvcStopped) == 0 || j.SrcSvcAgain != "" || src == nil || !heard && !src.online() {
		return false
	}
	id := proto.NewToken()[:12]
	c := Command{Cmd: CmdServicesLook, Job: j.ID, Pass: j.PassNo, Options: map[string]string{"id": id}}
	switch {
	case contains(src.Knows, KnowsServicesStay):
		c.Options["stay"] = "1"
	case contains(src.Knows, KnowsServicesLook):
	case m.svcHolds(j):
		c = Command{Cmd: CmdKeepServices, Job: j.ID, Pass: j.PassNo}
	default:
		return false
	}
	j.svcLookID, j.svcLookAt = id, time.Now()
	if j.SrcSvcStay == "" {
		j.SrcSvcStay = svcStayAsked
		m.save()
	}
	m.enqueue(src, c)
	return true
}

// servicesAskAgain puts the question to the source of a cutover that waits for its
// word (servicesWait) once more, as soon as it is heard again: with its poll
// (heard), or in the scheduler's round, because its polls say nothing of services
// that it started again before it could say so. m.mu held.
func (m *Manager) servicesAskAgain(j *Job, heard bool) {
	h, src, wait := j.SourceHold, m.Nodes[j.SourceNode], svcLookWait
	if h == nil || h.Why != holdServices || h.going || j.busy != "" || src == nil || !heard && !src.LastSeen.After(j.svcLookAt) {
		return
	}
	if h.Reason != "" {
		wait = svcAskAgain // it answers, and cannot
	}
	if time.Since(j.svcLookAt) > wait {
		m.servicesAsk(j, heard)
	}
}

// servicesAwaited: the answer is still waited for. m.mu held.
func (m *Manager) servicesAwaited(j *Job) bool {
	if j.svcLookID == "" {
		return false
	}
	if time.Since(j.svcLookAt) < svcLookWait {
		return true
	}
	if j.svcLookID, j.svcAskWhy = "", ""; m.svcHolds(j) {
		return false // the cutover waits, and says so (servicesWait)
	}
	j.logStep(trace.Warn, "source.services", trace.PhSkip, fmt.Sprintf("the source did not say within %s whether the services stopped for the final copy (%s) are stopped still. The cutover goes on: by its last word they were",
		svcLookWait, strings.Join(j.SrcSvcStopped, ", ")), nil)
	return false
}

// servicesLooked: h answers the question asked last. m.mu held.
func (m *Manager) servicesLooked(j *Job, h *ServicesHeld) {
	if h.Look == "" || h.Look != j.svcLookID {
		return
	}
	j.svcAskWhy = clipWords(orText(h.StayError, h.LookError), 300)
	older := h.Again == "" && m.svcHolds(j) && !contains(m.Nodes[j.SourceNode].Knows, KnowsServicesStay)
	if older {
		m.enqueue(m.Nodes[j.SourceNode], Command{Cmd: CmdKeepServices, Job: j.ID, Pass: j.PassNo}) // the rest of the question (servicesAsk)
	} else {
		j.svcLookID = ""
	}
	if s := j.SourceHold; s != nil && s.Why == holdServices && s.Reason != j.svcAskWhy {
		s.Reason = j.svcAskWhy
		j.Detail = m.heldDetail(j)
		m.save()
	}
	if h.LookError != "" && h.Again == "" && (older || !m.svcHolds(j)) {
		j.logStep(trace.Warn, "source.services", trace.PhSkip, "the source could not see whether the services stopped for the final copy are stopped still ("+clipWords(h.LookError, 300)+"). The cutover goes on: by its last word they were", nil)
	}
}

// directoryRan: the services that ran again since the final copy are those of
// a domain controller whose directory service was stopped for it, on its agent's
// word or on hcimig's own order. The other domain controllers may have had
// changes from it that the copy does not hold, and a new VM that starts from
// there cannot notice that (USN rollback). m.mu held.
func directoryRan(j *Job) bool { return j.SrcSvcAgain != "" && directoryStopped(j) }

// directoryStopped: the directory service of a domain controller is stopped for
// j's final copy. m.mu held.
func directoryStopped(j *Job) bool {
	return containsFold(stopServices(j), inventory.DirectoryService)
}

const directoryRanText = ". It is a domain controller: the others may have changes from it that this copy does not hold, so the new VM cannot be started from this copy. Give this cutover up if it still waits, and cut over again"

// servicesBar: why j's new VM is not started now, because the services stopped
// for its final copy ran again ("": it may be). A person who was told that may
// have it started all the same (srcSvcTold), but not a domain controller.
// m.mu held.
func (m *Manager) servicesBar(j *Job) string {
	if j.srcSvcTold && !directoryRan(j) {
		return ""
	}
	return m.servicesRanAgain(j)
}

// servicesRanAgain is asked right before the source is told to go off and the
// new VM is started: the services that were stopped for the final copy run
// again on the source ("": they do not). What they write is on no copy, and
// the source is the machine in use. m.mu held.
func (m *Manager) servicesRanAgain(j *Job) string {
	why := m.servicesRanBy(j, m.now())
	if why == "" {
		return ""
	}
	run, next := "run", "The source is the machine in use: cut over again"
	if j.CutSrc != "" { // told to go off before that was known (startRefused)
		run, next = "ran", "Give this cutover up and cut over again, or start the new VM from this copy anyway"
	}
	text := "the new VM was not started: the services stopped for the final copy " + run + " again on the source (" + why + ")"
	if directoryRan(j) {
		return text + directoryRanText
	}
	return text + ", and what they write is not on the new VM. " + next
}

// servicesRanBy: why they ran again by at, on a source that was at work until
// then ("": they did not): its agent said so, or had heard nobody for so long
// that it had started them. m.mu held.
func (m *Manager) servicesRanBy(j *Job, at time.Time) string {
	if j.SrcSvcAgain != "" {
		return j.SrcSvcAgain
	}
	src := m.Nodes[j.SourceNode]
	if len(j.SrcSvcStopped) == 0 || src == nil || !contains(src.Knows, KnowsServices) || j.SrcSvcStay == svcStaySaid {
		return ""
	}
	quiet := at.Sub(src.LastSeen)
	if quiet <= servicesAlone {
		return ""
	}
	return fmt.Sprintf("the source has not reported for %s, and its agent starts them by itself after %s without this manager", quiet.Round(time.Second), servicesAlone)
}

// svcSourceGone: the source went off, or off the network, for this cutover.
func svcSourceGone(j *Job) bool {
	return (j.CutSrc == "off" || j.CutSrc == "net-off") && !j.srcOffAt.IsZero() && j.srcOffOK
}

func firstList(a, b []string) []string {
	if len(a) > 0 {
		return a
	}
	return b
}

// servicesBackSaid takes the source's word that it started again what it had
// stopped for j's final copy: on an order, or by itself. m.mu held.
func (m *Manager) servicesBackSaid(j *Job, r *ServicesReport) {
	stopped, out := firstList(j.SrcSvcStopped, j.SvcLeftStopped), servicesOutWords(j)
	j.SrcServices, j.SrcSvcStopped, j.SrcSvcHeard, j.SvcLeftStopped = nil, nil, false, nil
	if len(r.Started)+len(r.Failed) == 0 {
		return // nothing of it was stopped any more
	}
	lim := func(l []string) string { return clipWords(strings.Join(l, "; "), 600) }
	f := trace.F{"started": r.Started, "failed": r.Failed, "stopped": stopped, "why": clipWords(r.Why, 400)}
	j.lostGone() // with the copy they were stopped for
	switch {
	case j.State == "done" && !handOverOpen(j):
		m.svcUnsureOver(j, "it started the services that were stopped for the final copy ("+lim(r.Started)+")")
		j.logStep(trace.Warn, "source.services", "", "the source is at work again beside the new VM: it started the services that were stopped for the final copy ("+lim(r.Started)+"): "+clipWords(r.Why, 400)+
			". What reaches it is not on the new VM: shut it down, or stop them there", f)
	case j.SrcSvcAgain != "":
		// Known, with its reason: this is what became of the order to start
		// them all.
		j.logStep(trace.Info, "source.services", "", "the services stopped for the final copy run on the source: "+lim(r.Started), f)
		j.Detail = servicesRunText(j.Detail, out)
	default:
		m.servicesRun(j, orText(r.Why, "its agent said so"), out, f)
		// Whoever looks at a cutover that failed asks this first.
		if j.State == "failed" && len(r.Started) > 0 && !strings.Contains(j.Detail, servicesBackWords) && !strings.Contains(j.Detail, servicesRunWords) {
			j.Detail = strings.TrimSuffix(j.Detail, ".") + ". " + servicesBackWords + " (" + lim(r.Started) + ")"
		}
	}
	if len(r.Failed) > 0 {
		msg := "Services are still stopped on the source, and it could not start them. Start them there: " + lim(r.Failed)
		j.logStep(trace.Warn, "source.services", "", msg, f)
		if j.State != "done" {
			j.Detail = msg
		}
	}
}

const servicesBackWords = "The services stopped for the final copy run again on the source"

const servicesRunWords = "the chosen services run again on the source: what they write from now on is not on the new VM"

// servicesRun notes that what was stopped for j's final copy does not count as
// stopped any more, before its new VM was started or beside it, and says so
// once. out: what the machine's line said of them until now. m.mu held.
func (m *Manager) servicesRun(j *Job, why, out string, f trace.F) {
	if j.SrcSvcAgain != "" {
		return
	}
	switch why = clipWords(why, 400); {
	case j.State == "done" && !handOverOpen(j):
		m.svcUnsureOver(j, why)
		j.logStep(trace.Warn, "source.services", "", "the source is at work beside the new VM: "+why+". What reaches it is not on the new VM: shut it down, or stop the services there", f)
	case svcWaits(j):
		j.logStep(trace.Warn, "source.services", "", servicesRunWords+" ("+why+"). Cut over again instead of starting the new VM from this copy", f)
	default:
		// Its cutover did not happen; a person may still have the new VM started
		// from a complete copy, and hears it then (servicesRanAgain).
		if _, whole := finalCopyEnd(j); whole {
			j.SrcSvcAgain = why
			m.save()
		}
		return
	}
	j.SrcSvcAgain = why
	if h := j.SourceHold; h != nil && h.Why == holdServices {
		// It waited for the word that they stay stopped. A person who has it
		// started just now has not read this yet.
		j.SourceHold = nil
		j.State, j.Detail, j.srcSvcTold = "failed", m.servicesRanAgain(j), j.busy == ""
		j.failStep("source.services")
		if j.VM != nil && j.VM.OwnDisk { // as in servicesFailed; a source's poll does not wait for the platform
			at := time.Now().UTC()
			j.GivenUpSwitched, j.ImageAgain, j.ImageTries = true, &at, 0 // imageAgainTick
			j.Detail += ". " + givenUpVM
		}
	} else if j.State != "done" {
		if j.Detail = servicesRunText(j.Detail, out); !strings.Contains(j.Detail, servicesRunWords) {
			j.Detail += ". " + servicesRunWords
		}
	}
	m.keptAtWork(j)
	m.save()
}

// keptAtWork takes back the order to go off that j's source has not fetched yet: its
// services ran again, so its new VM is not started from this copy (servicesBar), and
// with the source off as well nobody would be served. m.mu held.
func (m *Manager) keptAtWork(j *Job) {
	src := m.Nodes[j.SourceNode]
	if j.CutSrc == "" || j.StartOrdered != nil || !offOrderWaits(j, src) || m.servicesBar(j) == "" {
		return
	}
	m.offOrderBack(j, src)
	j.CutSrc = ""
	j.SrcPaused, j.SrcNetKeep = j.srcOffHeld, false // srcPauseTick lets it go
	j.logStep(trace.Info, "power.source-off", trace.PhSkip, "the source has not fetched the order to go off yet, and is the machine in use again: the order is taken back", trace.F{"source": src.Name})
}

// svcWaits: j's cutover goes on, or waits.
func svcWaits(j *Job) bool {
	return j.State == "cutover" || j.GroupWait != nil || cutoverHeld(j) || startUnknown(j) || handOverOpen(j)
}

// finalOver: j's last copy is a final one that ended well.
func finalOver(j *Job) bool {
	n := len(j.Passes)
	return n > 0 && j.Passes[n-1].Final && j.Passes[n-1].OK
}

// servicesRunText is a machine's line that said of the stopped services out.
func servicesRunText(line, out string) string {
	for _, s := range []string{out + servicesOutUntil, out} {
		line = strings.Replace(line, s, "and "+servicesRunWords, 1)
	}
	return line
}

// servicesRanError: right before the platform is told to start the new VM, the
// services stopped for its final copy are known to have run again.
type servicesRanError string

func (e servicesRanError) Error() string { return string(e) }

// servicesLast is the last look at that, on the agent's word alone: a source
// that was told to go off reports no more. m.mu held.
func (m *Manager) servicesLast(j *Job) error {
	if j.SrcSvcAgain == "" {
		return nil
	}
	why := m.servicesBar(j)
	if why == "" {
		return nil
	}
	j.srcSvcTold = true
	j.logStep(trace.Warn, "source.services", trace.PhFail, why, nil)
	return servicesRanError(why)
}

// servicesStop ends j's cutover before its new VM is started, when servicesBar
// says why. m.mu held.
func (m *Manager) servicesStop(j *Job) bool {
	why := m.servicesBar(j)
	if why == "" {
		return false
	}
	m.servicesFailed(j, why)
	j.logStep(trace.Warn, "source.services", trace.PhFail, why, nil)
	return true
}

// servicesFailed: j's cutover stops for that, with its source at work. A new VM that
// was switched to its own disk goes back to the boot image, as after a cutover that is
// given up: the next one reaches it then. Not one that somebody has started on the
// platform. m.mu held; released for the platform.
func (m *Manager) servicesFailed(j *Job, why string) {
	j.State, j.Detail, j.srcSvcTold = "failed", why, true
	j.failStep("source.services")
	if j.VM == nil || !j.VM.OwnDisk {
		return
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return
	}
	if runs, _ := m.newVMRuns(j, drv); !runs {
		j.Detail += ". " + givenUpVM
		m.givenUpReimage(j, "its cutover stopped after the switch to its own disk: the services on the source ran again", "source.services", nil)
	}
}
