package manager

// "See why it does not start".
//
// A machine is cut over, its new VM was started, and nothing says that its system is up.
// In many cases its disks say why: the stop code of Windows, the end of the journal of
// Linux, a disk that /etc/fstab wants and that is not there. Nobody can read that while
// the VM hangs. So a person has hcimig look: the VM is powered off and started from the
// boot image, which reads the disks and says what it found; then the VM gets its own disk
// back and is started again.
//
// People wait for that VM by then. So:
//
//   - Only a person orders it, and only for a new VM that nothing says is up. The VM and
//     its platform are asked once more right before it is powered off.
//   - Nothing is written to its disks. The first answer the image gets from the manager
//     says that it only looks (nsRole). It closes the disks for writing before it opens
//     them and never becomes the new VM of a copy in that start. An image that does not
//     know the answer is not given it (RoleReq.Knows): it is told to do nothing.
//   - The job stays "done" all the time, and a job that is done takes no copy, no final
//     copy and no plan; every other order that touches the VM is refused (nsRefuses).
//   - What the VM had is on the manager's disk before anything is changed, and every way
//     out goes through "back", which is tried until the platform says that it is done.
//
// The states:
//
//	state  the new VM                               goes on when
//	asks   is as it was; the platform gets the      nothing says that it is up: off
//	       boot image and is asked about the VM
//	off    is powered off, gets the image, starts   the platform says that it runs: waits
//	waits  starts from the image                    the image asks what it is: looks
//	looks  is read by the image                     the image says what it found: back
//	back   gets its own disk and is started         the platform says so: over
//	over   starts from its own disk
//
// The ways out. "back" is the state of that name, and after it always over:
//
//	what happens                          in asks    in off     in waits, looks     in back
//	its system is up after all            over (a)   -          back (b)            over (b)
//	the platform refuses                  over (a)   back       -                   again (c)
//	the VM is no longer there             over       over       over, by "back"     over
//	the image asks nothing for 15 min     -          -          back                -
//	the image is too old to look          -          -          back                -
//	the image cannot read the disks       -          -          back                -
//	the image says nothing for 10 min     -          -          back                -
//	the VM is restarted on the platform   -          -          the image asks      the image is
//	                                                            again, looks again  told to do nothing
//	a person took the image out           -          -          over, by "back"(b)  over (b)
//	a person ends it                      over (a)   refused(d) back                refused: it is
//	                                                                                on its way
//	a person goes back to the source      over (a)   refused(d) off; then own disk, not started (e)
//	the machine is removed from hcimig    over (a)   refused(d) own disk and start first (f)
//	the manager stops and starts again    over (a)   back       goes on by its time again
//
//	(a) Nothing was changed: the VM is as it was.
//	(b) A VM that runs its own system is never powered off: only the image is taken out.
//	(c) With growing pauses, also without a sign-in to the platform. The page says what
//	    keeps it and how to do it there by hand; after a while people are told.
//	(d) As every order while the platform is at work on the machine; it takes a minute.
//	(e) The source is started, so the VM must not be. Tried once: when its disk cannot be
//	    given back, that is said, and the next cutover starts it from the image anyway.
//	(f) Refused when that fails, with the reason. Asked again within ten minutes a person
//	    has seen it, and the record says what is left to do on the platform.
//
// A new machine on a platform that hcimig does not operate, and a physical one: a person
// does with it what is done above through the platform (Hand). hcimig says what, reads the
// disks when the machine asks, and there is no "off" and no "back".

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// The states of a look.
const (
	nsAsks  = "asks"
	nsOff   = "off"
	nsWaits = "waits"
	nsLooks = "looks"
	nsBack  = "back"
	nsOver  = "over"
)

// How a look ended (NoStart.End).
const (
	nsLooked   = "looked"    // the disks were read; Found says what was found, or nothing says why
	nsUp       = "up"        // its system was up after all
	nsRefused  = "refused"   // the platform did not take an order
	nsSilent   = "silent"    // the image did not ask
	nsLate     = "late"      // it asked, and never said what it found
	nsOldImage = "old-image" // it does not know how to look
	nsFailed   = "failed"    // it could not read the disks
	nsEnded    = "ended"     // a person ended it, or went back to the source
	nsStopped  = "stopped"   // the manager was stopped meanwhile
	nsGone     = "gone"      // the VM is no longer on its platform
)

var (
	nsReportIn = 15 * time.Minute // from the start until the image asks
	nsTakes    = 10 * time.Minute // from then until it says what it found
	nsSlow     = 3 * time.Minute  // so long without a word, and the page says what may keep it
	nsByHand   = 2 * time.Hour    // for a person to start the machine from the image
	nsHeard    = 90 * time.Second // so long after its last question the image counts as running: it asks every few seconds
	// nsAgain: the pauses between the tries to give the VM its own disk back.
	nsAgain = []time.Duration{15 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}
)

// nsTellAfter: after so many tries that failed people are told.
const nsTellAfter = 3

// NoStart is the look into a new VM that does not start: the one under way, or the last.
type NoStart struct {
	State string `json:"state"`
	// At: when it was ordered. Since: in this state since.
	At    time.Time `json:"at"`
	Since time.Time `json:"since"`
	// Started: when the new VM's own system was started before: what is older on its disks
	// is the source's.
	Started time.Time `json:"started"`
	// Detail: what is going on; when it is over, what became of the VM.
	Detail string `json:"detail,omitempty"`
	// End: how it ended (above). Why: that in a sentence, when it is not "looked" or "up".
	End string `json:"end,omitempty"`
	Why string `json:"why,omitempty"`
	// Found: what was read, the most telling first, or that nothing says why. Log: the
	// last lines of LogFrom.
	Found   []NoStartFound `json:"found,omitempty"`
	Log     string         `json:"log,omitempty"`
	LogFrom string         `json:"log_from,omitempty"`
	// Hand: a person starts the machine from the image and takes it out again.
	Hand bool `json:"hand,omitempty"`
	// Was: what the VM had, for "back". StaysOff: it is not started then.
	Was      *dest.LookWas `json:"was,omitempty"`
	StaysOff bool          `json:"stays_off,omitempty"`
	// Tries: how often "back" was tried in vain. Gen: the new VMs' key in the image it
	// was started from (dropDeadKeys).
	Tries int `json:"tries,omitempty"`
	Gen   int `json:"gen,omitempty"`

	next     time.Time // of the next try
	heard    time.Time // the image asked last
	going    bool      // a goroutine is at it
	removeAt time.Time // a person asked to remove the machine, and it was refused
}

// nsOpen: a look at j's new VM is under way.
func (j *Job) nsOpen() bool { return j.NoStart != nil && j.NoStart.State != nsOver }

// nsKept: the VM of j runs the image, or may: only the look touches it.
func (j *Job) nsKept() bool { return j.nsOpen() && j.NoStart.State != nsAsks && !j.NoStart.Hand }

const (
	stepNoStart = "check.why"

	// What the machine is busy with (Job.busy).
	nsOffWhat  = "starting the new VM from the boot image to look at its disks"
	nsBackWhat = "giving the new VM its own disk back"
)

// nsSaidUp: what said that the new VM's own system is up; "" while nothing did. m.mu held.
func (j *Job) nsSaidUp() string {
	if j.Check != nil {
		if r := j.Check.row(rowUp); r != nil && r.State == rowChecked {
			return r.Text
		}
	}
	return ""
}

// set puts a look into a state. m.mu held.
func (l *NoStart) set(state, detail string, now time.Time) {
	l.State, l.Since, l.Detail = state, now.UTC(), detail
}

// nsRefuses: an order for a machine whose new VM hcimig looks at. What does not touch the
// VM goes on, and what ends the look does. m.mu held.
func (m *Manager) nsRefuses(j *Job, action string) error {
	if !j.nsOpen() {
		return nil
	}
	switch action {
	case "see-why", "see-why-end", "go-back", "delete", "rename", "set-wave", "set-app-group", "cut-power", "old-off":
		return nil
	}
	return errors.New(nsRunsText)
}

const nsRunsText = "hcimig is looking why the new VM does not start: wait until it is done, or end it on the machine's page"

// nsRefused: why hcimig does not look at j's new VM, or nil. m.mu held.
func (m *Manager) nsRefused(j *Job) error {
	switch {
	case j.State != "done":
		return errors.New("only a new VM that is cut over can be looked at; this machine is " + stateWords(j.State))
	case j.nsOpen():
		return errors.New("hcimig is looking at the new VM already")
	case handOverOpen(j):
		return errors.New("the new VM is not started yet: its hand-over to SCP has to end first")
	case j.Check == nil:
		return errors.New("this machine was cut over by a version of hcimig that kept no record of its new VM's start")
	}
	if up := j.nsSaidUp(); up != "" {
		return errors.New("the new VM's system is up: " + up)
	}
	if j.Check.Person != nil && j.Check.State == checkOK {
		return errors.New("a person looked at the new VM and says that it is in order")
	}
	if j.VMCardsOff != nil {
		return errors.New("the new VM's network cards are disconnected, and the boot image reports over the network: connect them first")
	}
	if j.KeepMAC && m.oldOn(j) {
		// Started from the image its card would ask DHCP for the source's address.
		return errors.New("the source is on, and the new VM has its MAC addresses: from the boot image it would take the source's place on the network. Shut the source down first")
	}
	return nil
}

// seeWhy is the action "see-why". m.mu held.
func (m *Manager) seeWhy(j *Job) error {
	if err := m.nsRefused(j); err != nil {
		return err
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	lk, _ := drv.(dest.Looker)
	now := m.now()
	l := &NoStart{At: now.UTC(), Started: j.Check.Since}
	if drv.Manual() || lk == nil || j.VM == nil || j.VM.ID == "" {
		l.Hand, l.Was = true, &dest.LookWas{MACs: m.nsCards(j)}
		l.set(nsWaits, nsHandText, now)
		j.logStep(trace.Info, stepNoStart, trace.PhStart, "a person has hcimig look why the new machine does not start. hcimig does not operate its platform: a person starts it from its boot image", nil)
	} else {
		l.going = true
		l.set(nsAsks, "hcimig asks once more whether its system is up. Nothing was changed yet", now)
		j.logStep(trace.Info, stepNoStart, trace.PhStart, "a person has hcimig look why the new VM does not start: it is powered off, started from the boot image, which reads its disks and writes nothing to them, and gets its own disk back", trace.F{"vmid": j.VM.ID})
		m.traceDriver(drv, j)
	}
	j.NoStart, j.NoStartKey = l, nil
	m.save()
	if l.going {
		go m.nsPrepare(j.ID, l, drv, lk)
	}
	return nil
}

const nsHandText = "hcimig does not operate this platform. Switch the new machine off, start it from its hcimig boot image and wait: hcimig reads its disks and says here what it found"

// nsCards: the MAC addresses by which the new machine of j is known. m.mu held.
func (m *Manager) nsCards(j *Job) (macs []string) {
	if j.VM != nil {
		macs = append(macs, j.VM.MACs...)
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil {
		macs = append(macs, nodeMACs(rcv)...)
	}
	return macs
}

// nsPrepare does what comes before the VM is touched, and then starts it from the image.
func (m *Manager) nsPrepare(id string, l *NoStart, drv dest.Driver, lk dest.Looker) {
	m.mu.Lock()
	defer m.mu.Unlock()
	defer func() { l.going = false }()
	j := m.Jobs[id]
	mine := func() bool { return m.Jobs[id] == j && j.NoStart == l && l.State == nsAsks && j.VM != nil }
	if j == nil || !mine() {
		return
	}
	was := dest.LookWas{Virtio: len(j.Passes) > 0 && j.onVirtio(&j.Passes[len(j.Passes)-1]), OS: adaptedOS(j)}
	addr, _ := m.answerTarget(j)
	ports, _ := m.portsAfter(j)
	vm := *j.VM

	m.mu.Unlock()
	was, err := lk.LookReady(&vm, was)
	tools, res := false, AnswerLook{}
	if err == nil && was.On {
		if tr, ok := drv.(dest.ToolsReporter); ok {
			tools, _ = tr.ToolsRunning(&vm)
		}
		if addr != "" {
			res = nsAnswers(addr, ports)
		}
	}
	m.mu.Lock()

	if !mine() {
		return // ended meanwhile, and nothing was changed
	}
	m.applyJobNotes()
	untouched := func(end, why, detail string) {
		l.End, l.Why = end, why
		l.set(nsOver, detail, m.now())
		lvl, ph := trace.Warn, trace.PhFail
		if end == nsUp {
			lvl, ph = trace.Info, trace.PhOK
		}
		j.logStep(lvl, stepNoStart, ph, sentenceStart(strings.TrimPrefix(why+". ", ". ")+detail), trace.F{"end": end})
		m.save()
	}
	if err != nil {
		untouched(nsEndOf(err), "the platform did not take it: "+nsErr(err), nsUntouched)
		return
	}
	if m.nsUpNow(j, tools, res) {
		untouched(nsUp, "", "the new VM's system is up, so it was not switched off")
		return
	}
	l.Was, l.Gen = &was, m.receiverKey().Gen
	l.set(nsOff, "the new VM is switched off and started from the boot image", m.now())
	m.save()
	gen := m.gen
	j.busy = nsOffWhat
	m.mu.Unlock()
	err = m.startOnDisk(gen)
	m.mu.Lock()
	j.busy = ""
	if err != nil {
		untouched(nsRefused, "the manager cannot write down what the new VM has now: "+nsErr(err), nsUntouched)
		return
	}
	err = m.platform(j, nsOffWhat, func() error { return lk.LookStart(&vm, was) })
	j.copyCard(&vm)
	if err != nil {
		m.nsEnd(j, nsEndOf(err), "the platform did not take it: "+nsErr(err))
		return
	}
	l.set(nsWaits, nsWaitsText, m.now())
	j.logStep(trace.Info, stepNoStart, "", "the new VM runs from the boot image and is waited for", trace.F{"vmid": vm.ID, "was_on": was.On})
	m.save()
}

// nsAnswers asks the new VM's address. Any: everything there accepts a connection, also a
// port that nobody uses: something between answers for it.
func nsAnswers(addr string, ports []AnswerPort) AnswerLook {
	res := answerLook(addr, ports, false)
	if res.How == "accepted" {
		how, _ := offLook(addr, offLookNobody, answerTimeout)
		res.Any = how == "accepted"
	}
	return res
}

const (
	nsUntouched = "Nothing was changed: the new VM is as it was"
	nsWaitsText = "the new VM starts from the boot image, which only reads its disks"
	nsSlowText  = "the new VM was started from the boot image and has not reported yet. Where its network gives no IP address by itself, open its console, press 2 and type one"
)

// nsUpNow: what was asked right before the VM would be powered off says that its system is
// up. The check after the cutover learns it too. m.mu held.
func (m *Manager) nsUpNow(j *Job, tools bool, res AnswerLook) bool {
	if tools {
		m.toolsAnswer(j, true, nil)
		m.checkUp(j, "the platform reports its guest tools from inside the VM (seen "+m.now().UTC().Format(checkTime)+")") // as in latelook.go: the page has a row for these words
	}
	if res.How == "accepted" && !res.Any && !j.strangersPort(res.Addr, res.Port) {
		m.answerSaid(j, res, j.Check.Looks)
	}
	if j.nsSaidUp() != "" {
		return true
	}
	// Its network card answers. A Windows that stopped at its start does not get so far. A
	// Linux in its repair shell can: some set up their network before the disks are mounted
	// (systemd-networkd; the lab, 2026-12-26: Ubuntu refused port 22 from there).
	return res.How == "refused" && !j.refusedByOthers(res.Addr) && m.windowsThere(j)
}

// windowsThere: the system on the new VM is a Windows. m.mu held.
func (m *Manager) windowsThere(j *Job) bool {
	os := adaptedOS(j)
	if n := m.Nodes[j.SourceNode]; os == "" && n != nil && n.Machine != nil {
		os = n.Machine.OS
	}
	return strings.Contains(strings.ToLower(os), "windows") || os == "" && specWindows(j)
}

// nsEndOf: how a look ends that the platform refused with err.
func nsEndOf(err error) string {
	if vmGone(err) {
		return nsGone
	}
	return nsRefused
}

// nsErr: a platform's words, for a page and the state.
func nsErr(err error) string { return clip(trace.Redact(err.Error()), 300) }

// nsEnd: the look is over, and the VM gets its own disk back. m.mu held.
func (m *Manager) nsEnd(j *Job, end, why string) {
	l := j.NoStart
	l.End, l.Why, l.next, l.Tries = end, why, time.Time{}, 0
	if l.Hand {
		m.nsOver(j, "take the boot image out of the new machine and start it from its own disk")
		return
	}
	l.set(nsBack, "the new VM gets its own disk back and is started", m.now())
	m.save()
}

// nsOver: the look is over and nothing is left to do. m.mu held.
func (m *Manager) nsOver(j *Job, detail string) {
	l := j.NoStart
	l.set(nsOver, detail, m.now())
	j.NoStartKey = nil
	said, lvl, ph := l.Why, trace.Info, trace.PhOK
	if l.End == nsLooked {
		said = "what hcimig found: " + l.foundWords()
	} else if l.End != nsUp && l.End != nsEnded {
		lvl, ph = trace.Warn, trace.PhFail
	}
	if said != "" {
		detail = said + ". " + sentenceStart(detail)
	}
	j.logStep(lvl, stepNoStart, ph, detail, trace.F{"end": l.End})
	m.save()
}

// upRow: what the check after the cutover says of a new VM that was started again: until
// its system is up a person has to look at it.
func (l *NoStart) upRow() string {
	if l.End != nsLooked || len(l.Found) == 0 {
		return "it did not start, and hcimig could not look why: " + l.Why
	}
	return "it did not start: " + l.Found[0].Text
}

// foundWords: what was found, for the record.
func (l *NoStart) foundWords() string {
	var out []string
	for _, f := range l.Found {
		out = append(out, f.Text)
	}
	return strings.Join(out, ". ")
}

// seeWhyEnd is the action "see-why-end". m.mu held.
func (m *Manager) seeWhyEnd(j *Job) error {
	switch l := j.NoStart; {
	case !j.nsOpen():
		return errors.New("hcimig is not looking at this machine's new VM")
	case l.State == nsBack:
		return errors.New("that is done: " + l.Detail)
	case l.State == nsAsks:
		l.End, l.Why = nsEnded, "a person ended it"
		m.nsOver(j, nsUntouched)
	default:
		m.nsEnd(j, nsEnded, "a person ended it")
	}
	return nil
}

// nsTick: the times of the looks, and the tries to give a VM its own disk back. m.mu held.
func (m *Manager) nsTick() {
	now := m.now()
	for _, j := range m.Jobs {
		l := j.NoStart
		if !j.nsOpen() || l.going || j.busy != "" {
			continue
		}
		in := now.Sub(l.Since)
		if j.nsSaidUp() != "" && (l.State == nsWaits || l.State == nsLooks) {
			m.nsEnd(j, nsUp, "") // it did not start from the image, and its own system reported
			continue
		}
		switch l.State {
		case nsAsks: // nobody is at it: the manager was stopped meanwhile
			l.End, l.Why = nsStopped, "the manager was stopped before it began"
			m.nsOver(j, nsUntouched)
		case nsOff:
			m.nsEnd(j, nsStopped, "the manager was stopped while the new VM was being started from the boot image")
		case nsWaits:
			switch {
			case l.Hand && in >= nsByHand:
				l.End, l.Why = nsSilent, fmt.Sprintf("the new machine did not report from the boot image within %s", durWords(nsByHand.Seconds(), nil))
				m.nsOver(j, "to try again, order it once more and start the machine from the image")
			case l.Hand:
			case in >= nsReportIn:
				m.nsEnd(j, nsSilent, fmt.Sprintf("the new VM did not report from the boot image within %s: it got no IP address there, or it cannot reach this manager", durWords(nsReportIn.Seconds(), nil)))
			case in >= nsSlow && l.Detail == nsWaitsText:
				l.Detail = nsSlowText
				m.save()
			}
		case nsLooks:
			if in >= nsTakes {
				m.nsEnd(j, nsLate, fmt.Sprintf("the boot image did not say within %s what is on the new VM's disks", durWords(nsTakes.Seconds(), nil)))
			}
		case nsBack:
			if !now.Before(l.next) {
				l.going = true
				go func(j *Job) {
					m.mu.Lock()
					defer m.mu.Unlock()
					if m.Jobs[j.ID] == j && j.NoStart == l && l.State == nsBack && j.busy == "" {
						m.nsPutBack(j, true)
					}
					l.going = false
				}(j)
			}
		}
	}
}

// nsPutBack gives j's new VM its own disk back and starts it, when start says so and it ran
// before. m.mu held; released for the platform.
func (m *Manager) nsPutBack(j *Job, start bool) error {
	l := j.NoStart
	drv, err := m.driverFor(j)
	lk, _ := drv.(dest.Looker)
	if err == nil && lk == nil {
		err = errors.New("hcimig does not operate this destination any more")
	}
	own, on := false, start && l.Was.On && !l.StaysOff
	if err == nil {
		m.traceDriver(drv, j)
		now := m.now()
		end := dest.LookBack{Start: on, Runs: j.nsSaidUp() != "", Image: !l.heard.IsZero() && now.Sub(l.heard) < nsHeard}
		vm, was, res := *j.VM, *l.Was, AnswerLook{}
		addr, _ := m.answerTarget(j)
		ports, _ := m.portsAfter(j)
		ask := addr != "" && !end.Runs && !end.Image && l.End == nsSilent && l.Tries == 0
		err = m.platform(j, nsBackWhat, func() (e error) {
			if ask {
				// The image was never heard: perhaps the platform went on to the VM's disk,
				// and this time its system came up. The image takes no connection.
				res = nsAnswers(addr, ports)
				m.mu.Lock()
				end.Runs = res.How == "accepted" && !res.Any && !j.strangersPort(res.Addr, res.Port)
				m.mu.Unlock()
			}
			own, e = lk.LookEnd(&vm, was, end)
			return e
		})
		j.copyCard(&vm)
		if end.Runs && res.How == "accepted" && j.Check != nil {
			m.answerSaid(j, res, j.Check.Looks)
		}
	}
	if m.Jobs[j.ID] != j || j.NoStart != l {
		return errors.New("something else happened to this machine meanwhile: look at its page")
	}
	switch {
	case vmGone(err):
		if l.End == "" || l.End == nsRefused {
			l.End, l.Why = nsGone, "the new VM is no longer on its platform"
		}
		m.nsOver(j, "the new VM is no longer on its platform")
	case err != nil && l.StaysOff:
		// The source is what counts now. The next cutover starts this VM from the image
		// anyway, and gives it its own disk itself.
		j.VM.OwnDisk = false
		m.nsOver(j, "the new VM is off and would start from the boot image: "+nsErr(err)+". Before you start it from its own disk, take the image out of its CD drive")
	case err != nil:
		wait := nsAgain[len(nsAgain)-1]
		if l.Tries < len(nsAgain) {
			wait = nsAgain[l.Tries]
		}
		l.next = m.now().Add(wait)
		l.Tries++
		keeps, hand := nsKeeps, nsHandBack
		if own {
			keeps, hand = nsImageIn, nsHandOut
		}
		l.Detail = keeps + nsErr(err) + ". hcimig tries it again. " + hand
		j.logStep(trace.Warn, stepNoStart, trace.PhFail, l.Detail, trace.F{"try": l.Tries, "own_system": own})
		if l.Tries == nsTellAfter {
			m.notify("problem", stepNoStart, j, l.Detail)
		}
		m.save()
		return errors.New(l.Detail)
	case own && (l.Tries == 0 || !on): // after a try that failed it may be hcimig's own start
		m.nsOver(j, "the new VM runs its own system and was not switched off")
		if j.nsSaidUp() == "" { // whether this system is up is not known
			m.checkAgain(j, "somebody gave the new VM its own disk on the platform, or it started from that by itself", l.upRow())
		}
	case on:
		m.nsOver(j, "the new VM has its own disk back and was started")
		m.checkAgain(j, "hcimig looked at its disks and started the new VM again at "+time.Now().UTC().Format(checkTime), l.upRow())
	default:
		m.nsOver(j, "the new VM has its own disk back and is off, as before")
	}
	return nil
}

const (
	nsKeeps    = "the new VM does not have its own disk back yet: "
	nsHandBack = "To do it by hand on the platform: switch the new VM off, take the hcimig image out of its CD drive, let it start from its disk, and start it"
	// Its own system runs, and at its next start it would get the image again.
	nsImageIn = "the new VM runs its own system, and the boot image is still in its CD drive: "
	nsHandOut = "To do it by hand on the platform: take the hcimig image out of the new VM's CD drive, and let it start from its disk"
)

// nsWentBack: a person goes back to the source, and the new VM was powered off for it. It
// gets its own disk back (nsTick) and is not started any more. m.mu held.
func (m *Manager) nsWentBack(j *Job) {
	l := j.NoStart
	switch {
	case !j.nsOpen():
	case l.State == nsAsks || l.Hand:
		l.End, l.Why = nsEnded, nsBackWhy
		m.nsOver(j, nsUntouched)
	default:
		if l.State != nsBack {
			l.End, l.Why = nsEnded, nsBackWhy
		}
		l.StaysOff, l.next = true, time.Time{}
		l.set(nsBack, "the new VM gets its own disk back and stays off", m.now())
	}
}

const nsBackWhy = "a person went back to the source"

// nsRemove: the machine is removed from hcimig. Its new VM gets its own disk back first,
// because nobody would do it afterwards. m.mu held; released for the platform.
func (m *Manager) nsRemove(j *Job) error {
	l := j.NoStart
	switch {
	case !j.nsOpen():
		return nil
	case l.State == nsAsks || l.Hand:
		l.End, l.Why = nsEnded, "a person ended it"
		m.nsOver(j, nsUntouched)
		return nil
	}
	if l.State != nsBack {
		m.nsEnd(j, nsEnded, "a person ended it")
	}
	err := m.nsPutBack(j, true)
	if err == nil || !j.nsOpen() {
		return nil
	}
	if now := m.now(); now.Sub(l.removeAt) > giveUpAgain {
		l.removeAt = now
		return fmt.Errorf("the machine was not removed: %w; then remove the machine once more", err)
	}
	m.logf("machine %s was removed from hcimig on a person's word, and its new VM %q (id %s) on destination %s is left as it is: %v", j.Name, j.VM.Name, j.VM.ID, j.Destination, err)
	return nil
}

// LookTask is what the boot image is told that only looks (RoleAnswer.Look).
type LookTask struct {
	Job  string `json:"job"`
	Code string `json:"code"` // for its one report
	// Since: when the new VM's own system was started; what is older on the disks is the
	// source's. Virtio: the system gets its disks as VirtIO disks, not as IDE.
	Since  time.Time `json:"since"`
	Virtio bool      `json:"virtio"`
	// Disks: how many the copied machine had. Hand: a person takes the image out again.
	Disks int  `json:"disks,omitempty"`
	Hand  bool `json:"hand,omitempty"`
}

// KnowsLook: the boot image can look (RoleReq.Knows).
const KnowsLook = "look"

// nsRole answers a machine that was started from the boot image and asks what it is, when it
// is a new VM that hcimig looks at. own: the migration whose own boot image it runs. m.mu
// held.
func (m *Manager) nsRole(macs, knows []string, own *Job) (RoleAnswer, bool) {
	for _, j := range m.Jobs {
		l := j.NoStart
		if !j.nsOpen() || l.State == nsAsks {
			continue // it is as it was: whoever starts it from the image is told what it was told before
		}
		if !(l.Was != nil && overlap(l.Was.MACs, macs)) && !(l.Hand && own == j) {
			continue
		}
		l.heard = m.now()
		hold := func(why string) (RoleAnswer, bool) {
			return RoleAnswer{Role: "hold", Name: j.Name, Reason: why}, true
		}
		switch {
		case l.State == nsOff:
			return hold("the manager is still preparing this VM; it asks again in a moment")
		case l.State == nsBack:
			return hold("hcimig has looked at the disks of this new VM of " + j.Name + " and gives it its own disk back. Nothing is done here")
		case !contains(knows, KnowsLook):
			m.nsEnd(j, nsOldImage, "the boot image it was started from is older than this manager and cannot look")
			return hold("this boot image is older than its manager and cannot look at the disks. Nothing is done here")
		}
		code := proto.NewToken()
		trace.Secret(code)
		now := m.now()
		j.NoStartKey = &ToolsKey{Hash: hashToolsCode(code), Issued: now, Expires: now.Add(2 * nsTakes)}
		if l.State == nsWaits {
			l.set(nsLooks, "hcimig reads the new VM's disks. Nothing is written to them", now)
			j.logStep(trace.Info, stepNoStart, "", "the new VM reported from the boot image, and its disks are read", nil)
		}
		m.save()
		t := &LookTask{Job: j.ID, Code: code, Since: l.Started, Virtio: l.Was != nil && l.Was.Virtio, Hand: l.Hand}
		if j.Spec != nil {
			t.Disks = len(j.Spec.DiskMB)
		}
		return RoleAnswer{Role: "look", Name: j.Name, Look: t}, true
	}
	return RoleAnswer{}, false
}

// LookReport is what the boot image says it found. All of it is another machine's text.
type LookReport struct {
	Job   string      `json:"job"`
	Error string      `json:"error,omitempty"` // it could not read the disks
	Found []LookFound `json:"found,omitempty"`
	// Log: the last lines of what LogFrom names.
	Log     string `json:"log,omitempty"`
	LogFrom string `json:"log_from,omitempty"`
	// Bus: what the new VM's Windows last had its disk on, "virtio" or "ide", as far as its
	// registry says that.
	Bus string `json:"bus,omitempty"`
	// Firmware: what this VM was started with, "bios" or "uefi".
	Firmware string `json:"firmware,omitempty"`
}

// LookFound is one thing it found: a code of nsFinds and what belongs to it.
type LookFound struct {
	Code string            `json:"code"`
	Args map[string]string `json:"args,omitempty"`
}

const (
	lookReportBytes = 64 << 10
	failLookReport  = "look-report"
)

// hNodeLook is POST /api/node/look: the one report of the boot image that only looks.
func (m *Manager) hNodeLook(w http.ResponseWriter, r *http.Request) {
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failLookReport, ip); d > 0 {
		tooMany(w, d)
		return
	}
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var in LookReport
	if err := json.NewDecoder(io.LimitReader(r.Body, lookReportBytes)).Decode(&in); err != nil {
		fail(w, http.StatusBadRequest, errors.New("the report is not JSON, or too long"))
		return
	}
	code := strings.TrimSpace(strings.TrimPrefix(r.Header.Get("Authorization"), "HcimigLook "))
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[in.Job]
	if j == nil || !j.nsOpen() || j.NoStartKey == nil || code == "" || m.now().After(j.NoStartKey.Expires) ||
		subtle.ConstantTimeCompare([]byte(hashToolsCode(code)), []byte(j.NoStartKey.Hash)) != 1 {
		m.guard.fail(failLookReport, ip)
		fail(w, http.StatusUnauthorized, errors.New("nobody waits for this report"))
		return
	}
	m.guard.ok(failLookReport, ip)
	j.NoStartKey = nil
	l := j.NoStart
	if in.Error != "" {
		if l.State == nsLooks {
			m.nsEnd(j, nsFailed, "the boot image could not read the new VM's disks: "+clean(in.Error, 300, false))
		}
	} else {
		if l.Was != nil && l.Was.Unsure && (in.Bus == "ide" || in.Bus == "virtio") {
			l.Was.Virtio = in.Bus == "virtio" // it gets back what it ran on, not what the cutover gave it
		}
		l.Found = nsFound(j, m.foundStart(j, in))
		l.Log, l.LogFrom = clean(in.Log, 8000, true), clean(in.LogFrom, 120, false)
		if l.State == nsLooks {
			m.nsEnd(j, nsLooked, "")
		} else { // it was late: the VM is on its way back, and what was found counts all the same
			l.End, l.Why = nsLooked, ""
			m.save()
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
