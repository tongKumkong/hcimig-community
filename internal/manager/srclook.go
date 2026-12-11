package manager

// The source looked at before a cutover goes on from a final copy taken
// with the source off.
//
// The lab, release 143 (G7, 2026-12-11): a domain controller was shut down
// before its final copy, the cutover was held (an address answered), and
// while it waited somebody started the source on the Hyper-V host by hand.
// "start-held look" then went on: the record said "the source is off: it
// was shut down before the final copy, as chosen, so nothing was written on
// it after what the new VM holds" (the host said Running, up 3 minutes) and
// the new VM was started beside the running source. srcRanAgain knew only
// what hcimig itself had done to the source; nobody asked the platform.
//
// Now the source's reader is asked (Command source-look; the platform's own
// word on the power state, the start time where it gives one, and the
// network cards that are connected) before a held cutover goes on from such
// a copy, before the new VM of an application group's machine is started,
// and on the straight way when more than a moment passed since the final
// copy ended (a hand-over to SCP can take minutes). While a cutover waits
// with its source off, the reader is asked about once a minute too, so that
// a source started meanwhile is in the job's record before anybody
// releases the cutover.
//
// The answer decides:
//
//   - off (or, for a copy taken off the network, no card connected): the
//     cutover goes on, and its record says when the platform said so;
//   - on (or a card connected): the source ran after the final copy. A
//     domain controller is refused, as when hcimig itself put the source
//     back. Another machine is NOT shut down again by hcimig: somebody
//     started it, perhaps on purpose (the service it gives was needed while
//     the cutover waited), and hcimig does not know why. The cutover waits
//     for a person: Cut over again (a new final copy; the source is shut
//     down first, as chosen), or shut the source down yourself and start the
//     new VM from the old copy on your word (start-held anyway), which the
//     record then says misses what the source wrote while it ran. A source
//     that runs now is never started beside: "anyway" is refused while it
//     runs;
//   - no answer within srcLookWait, an answer with an error, or a reader
//     older than the question: "could not be confirmed". An automatic
//     release (look, the address clear, a group's start) does not go on;
//     a person's word (anyway) does, recorded as theirs.
//
// What this cannot see: a source that was started and shut down again
// while the cutover waited, by something outside hcimig, is off when it is
// asked (none of the platforms keeps a start time for a VM that is off).

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// CmdSourceLook asks a reader what the platform says of its source VM now;
// KnowsSourceLook is how a reader says it answers it (RegisterReq.Knows).
const (
	CmdSourceLook   = "source-look"
	KnowsSourceLook = "source-look"
)

// srcLookWait: how long a release waits for the reader's answer. The
// reader polls with a long poll that the order wakes at once; the look is
// one platform call (vSphere: one property read, under a second; Hyper-V:
// one PowerShell script, 1 to 3 s on the lab; SCP: one GET). srcLookAfter:
// on the straight way, a final copy that ended longer ago than this is
// looked at again before the start. srcLookFresh: an answer this young is
// not asked again. srcWatchEvery: how often a source is looked at while
// its cutover waits.
var (
	srcLookWait   = 20 * time.Second
	srcLookAfter  = time.Minute
	srcLookFresh  = time.Minute
	srcWatchEvery = time.Minute
)

// SourceLook is a reader's answer to CmdSourceLook.
type SourceLook struct {
	ID string `json:"id"`
	// On: the platform says the VM is not off (running, paused, saved: it
	// has run). State: the platform's own word.
	On    bool   `json:"on"`
	State string `json:"state,omitempty"`
	// Since: when the platform says the VM was last started (vSphere
	// runtime.bootTime; Hyper-V: now less its uptime). nil: not said (SCP,
	// or the VM is off).
	Since *time.Time `json:"since,omitempty"`
	// Cards: the network cards were looked at; CardsOn: those connected now.
	Cards   bool     `json:"cards,omitempty"`
	CardsOn []string `json:"cards_on,omitempty"`
	// Err: the platform could not be asked.
	Err string `json:"error,omitempty"`
	// At: when the manager took the answer in (set by the manager).
	At time.Time `json:"at,omitempty"`
}

// SrcStarted is what the manager saw of a source that ran after the final
// copy its cutover waits with, started (or connected) outside hcimig.
type SrcStarted struct {
	Seen  time.Time  `json:"seen"`            // when hcimig saw it
	Since *time.Time `json:"since,omitempty"` // when the platform says it started
	Net   bool       `json:"net,omitempty"`   // its cards were connected again (a copy taken off the network)
	Cards []string   `json:"cards,omitempty"` // the cards that were connected
}

// srcMeantOff: j's cutover waits with (or goes on from) a final copy taken
// with the source off or off the network, and the source is meant to be
// so still: hcimig has not put it back.
func srcMeantOff(j *Job) bool {
	switch j.SrcOffFinal {
	case "off":
		return j.SrcOffFirst || j.SrcWasOff || j.OffBeforeFinal == "off" || j.SrcStarted != nil
	case "net-off":
		return j.SrcNetOffFirst || j.OffBeforeFinal == "net-off" || j.SrcStarted != nil
	}
	return false
}

// lookSays reads an answer for a copy taken "off" or "net-off": "off" (as
// it was left), "ran" (on now, or a card connected), "" (cannot tell, why).
func lookSays(kind string, l *SourceLook) (verdict, why string) {
	if l == nil {
		return "", "no answer"
	}
	if l.Err != "" {
		return "", "its platform could not be asked: " + l.Err
	}
	if !l.On {
		return "off", "" // a VM that is off is on no network either
	}
	if kind == "net-off" {
		if !l.Cards {
			return "", "its reader cannot see the network cards"
		}
		if len(l.CardsOn) == 0 {
			return "off", ""
		}
	}
	return "ran", ""
}

// askSourceLook sends the question to j's reader and returns where the
// answer arrives. m.mu held.
func (m *Manager) askSourceLook(j *Job, src *Node) chan *SourceLook {
	id := proto.NewToken()[:12]
	ch := make(chan *SourceLook, 1)
	j.srcLookID, j.srcLookCh = id, ch
	m.enqueue(src, Command{Cmd: CmdSourceLook, Job: j.ID, Pass: j.PassNo, Options: map[string]string{"id": id}})
	return ch
}

// srcLookable: j's reader can be asked now; why not, in words.
func (m *Manager) srcLookable(j *Job) (*Node, string) {
	src := m.Nodes[j.SourceNode]
	switch {
	case src == nil:
		return nil, "its reader is not known to this manager any more"
	case !src.online():
		return nil, "its reader is not reporting"
	case !contains(src.Knows, KnowsSourceLook):
		return nil, "its reader is older than this question (update it)"
	}
	return src, ""
}

// lookSourceNow asks j's reader and waits for its answer, srcLookWait at
// most. m.mu held; released while it waits (j.busy says so).
func (m *Manager) lookSourceNow(j *Job) (*SourceLook, string) {
	src, why := m.srcLookable(j)
	if src == nil {
		return nil, why
	}
	ch := m.askSourceLook(j, src)
	var got *SourceLook
	m.platform(j, "asking the source's platform whether the source is still "+offState(j), func() error {
		t := time.NewTimer(srcLookWait)
		defer t.Stop()
		select {
		case got = <-ch:
		case <-t.C:
		}
		return nil
	})
	if j.srcLookCh == ch {
		j.srcLookID, j.srcLookCh = "", nil
	}
	if got == nil {
		return nil, fmt.Sprintf("its reader did not answer within %s", srcLookWait.Round(time.Second))
	}
	return got, ""
}

// sourceLookSaid takes a reader's answer in. One a release waits for goes
// to it; one of the watch while the cutover waits is read here. m.mu held.
func (m *Manager) sourceLookSaid(j *Job, l *SourceLook) {
	if l.ID == "" || l.ID != j.srcLookID {
		return // not the question asked last
	}
	l.At = m.now()
	if l.Err == "" {
		m.notePower(m.Nodes[j.SourceNode], !l.On, l.At)
	}
	ch := j.srcLookCh
	j.srcLookID, j.srcLookCh = "", nil
	if ch != nil && j.busy != "" {
		select {
		case ch <- l:
		default:
		}
		return
	}
	if !srcWatched(j) {
		return
	}
	if v, _ := lookSays(j.SrcOffFinal, l); v == "ran" {
		m.srcSeenOn(j, l)
		m.save()
	}
}

// srcWatched: j's cutover waits, with its source meant off, for a person or
// for its application group; nothing has seen the source run yet.
func srcWatched(j *Job) bool {
	return srcMeantOff(j) && j.SrcStarted == nil && (cutoverHeld(j) || j.GroupWait != nil)
}

// srcWatchTick asks the readers of the sources that wait off for a cutover
// what their platform says, about once a minute. m.mu held.
func (m *Manager) srcWatchTick() {
	now := m.now()
	for _, j := range m.Jobs {
		if !srcWatched(j) || j.busy != "" || j.srcLookID != "" && now.Sub(j.srcWatchAt) < srcLookWait {
			continue
		}
		if now.Sub(j.srcWatchAt) < srcWatchEvery {
			continue
		}
		src, _ := m.srcLookable(j)
		if src == nil {
			continue
		}
		j.srcWatchAt = now
		m.askSourceLook(j, src)
	}
}

// offState: "off" or "off the network", by how the final copy was taken.
func offState(j *Job) string {
	if j.SrcOffFinal == "net-off" {
		return "off the network"
	}
	return "off"
}

// ranWords says when a source ran: "since about 09:52 UTC" (its platform's
// start time), or "seen running at 09:54 UTC".
func ranWords(s *SrcStarted) string {
	if s.Since != nil {
		return "since about " + clockAt(*s.Since)
	}
	return "seen at " + clockAt(s.Seen)
}

// srcSeenOn records that the source of a waiting cutover runs (or is on
// the network) again, started outside hcimig: once, as a warning with the
// machine and its application group, before anybody releases the
// cutover. m.mu held.
func (m *Manager) srcSeenOn(j *Job, l *SourceLook) {
	if j.SrcStarted != nil {
		return
	}
	s := &SrcStarted{Seen: l.At.UTC(), Net: j.SrcOffFinal == "net-off" && l.On && len(l.CardsOn) > 0, Cards: l.CardsOn}
	if l.Since != nil && (j.SrcOffSaid == nil || l.Since.After(*j.SrcOffSaid)) {
		t := l.Since.UTC()
		s.Since = &t
	}
	if s.Seen.IsZero() {
		s.Seen = m.now().UTC()
	}
	j.SrcStarted = s
	if j.SrcOffFinal == "off" {
		// It runs: there is nothing to start again if the cutover is
		// given up (srcBackOnTick).
		j.SrcOffFirst = false
	}
	what := "THE SOURCE WAS STARTED OUTSIDE HCIMIG"
	how := "its platform says it runs (" + l.State + ")"
	if s.Net {
		what = "THE SOURCE WAS CONNECTED TO THE NETWORK AGAIN OUTSIDE HCIMIG"
		how = "its platform says these cards are connected: " + strings.Join(l.CardsOn, "; ")
	}
	at := ranWords(s)
	if s.Since == nil {
		at = "before " + clockAt(s.Seen)
	}
	text := fmt.Sprintf("%s (%s) %s while its cutover waits: the final copy the cutover waits with does not hold what the source did since, so the new VM is not started from it. ", what, at, how) + ranNext(j, m.Nodes[j.SourceNode])
	j.logStep(trace.Warn, "cutover.held", trace.PhFail, text, trace.F{"since": s.Since, "seen": s.Seen, "state": l.State, "cards_on": l.CardsOn})
	short := fmt.Sprintf("%s (%s): the new VM is not started from the old final copy. ", what, at) + ranNext(j, m.Nodes[j.SourceNode])
	if !strings.HasPrefix(j.Detail, what) {
		j.Detail = short + ". " + j.Detail
	}
	if g := m.AppGroups[j.AppGroup]; g != nil && g.Cut.active() {
		m.groupLog(g, trace.Warn, trace.PhFail, j.Name+": "+short, trace.F{"job": j.ID})
		if h := g.Cut.Hold; h != nil && !strings.Contains(h.Text, what) {
			h.Text = j.Name + ": " + short + ". " + h.Text
		}
	}
}

// ranNext: what a person can do about a source that ran after the final
// copy, by the kind of machine.
func ranNext(j *Job, src *Node) string {
	if hasRole(j, src, inventory.RoleDC) {
		return "It is a domain controller: Cut over again (a new final copy, with the source off first); its directory on the new VM would not notice what it misses"
	}
	return "hcimig does not shut it down again by itself (somebody started it, perhaps on purpose). Cut over again (a new final copy; the source is shut down first, as chosen), or shut the source down yourself and then start the new VM from the old copy on your word (start-held anyway), without what the source wrote while it ran"
}

// releaseAfterRun is asked when a held cutover is let go on from its final
// copy (a person's word, or the manager's own when the address that held it
// is clear). person: a person's word to start anyway. When the final copy
// was taken with the source off (or off the network), the platform is asked
// first (lookSourceNow). When the source ran after the copy the cutover does
// not go on from it: a domain controller is refused (its directory on the
// new VM would not notice what it misses); a source hcimig itself put back
// gets a new final copy first, its source off again; one started outside
// hcimig waits for a person (srcSeenOn), who may start the new VM from the
// old copy once the source is off again. ok: go on from the copy as asked.
// m.mu held; released while the platform is asked.
func (m *Manager) releaseAfterRun(j *Job, person bool) (ok bool, err error) {
	verdict := ""
	if srcMeantOff(j) {
		l, why := m.lookSourceNow(j)
		v, w := lookSays(j.SrcOffFinal, l)
		if why == "" {
			why = w
		}
		verdict = v
		switch v {
		case "ran":
			m.srcSeenOn(j, l)
		case "off":
			j.srcLooked, j.srcLookUnsure = l, ""
		default:
			state := offState(j)
			if !person {
				j.logStep(trace.Warn, "cutover.held", trace.PhSkip, "the cutover still waits: hcimig could not confirm that the source is still "+state+", as it was for the final copy ("+why+"). Check the source; then start the new VM on your word (start-held anyway), or cut over again", trace.F{"why": why})
				return false, errors.New("the source could not be confirmed " + state + " (" + why + "): the cutover still waits. Check the source, then start the new VM on your word (start-held anyway), or cut over again")
			}
			if j.SrcStarted == nil {
				// A source seen running outside hcimig is refused below with
				// its own line: "let the cutover go on" would be false there
				// (the lab, release 144: both lines at every try).
				j.logStep(trace.Warn, "cutover.held", trace.PhOK, "a person let the cutover go on although hcimig could not confirm that the source is still "+state+", as it was for the final copy ("+why+"): theirs to have checked", trace.F{"why": why})
			}
			j.srcLooked, j.srcLookUnsure = nil, why
		}
	}
	if !srcRanAgain(j) {
		return true, nil
	}
	src := m.Nodes[j.SourceNode]
	how := "was started again"
	if j.SrcOffFinal == "net-off" {
		how = "was connected to the network again"
	}
	if s := j.SrcStarted; s != nil {
		how += " outside hcimig (" + ranWords(s) + ")"
	}
	if hasRole(j, src, inventory.RoleDC) {
		j.logStep(trace.Warn, "cutover.held", trace.PhSkip, "the new VM is NOT started from this final copy: the source, a domain controller, "+how+" after it, and what its directory wrote since is not on the new VM (which cannot notice it). Cut over again: a new final copy, with the source off first", nil)
		return false, errors.New("the source of this machine, a domain controller, " + how + " after its final copy: the new VM is not started from that copy. Cut over again (a new final copy, with the source off first)")
	}
	if s := j.SrcStarted; s != nil {
		// Started outside hcimig: a person decides (srcSeenOn said what).
		state := offState(j)
		if !person {
			return false, errors.New("the source " + how + " after the final copy this cutover waits with: the new VM is not started from that copy. Cut over again, or shut the source down yourself and start the new VM on your word (start-held anyway)")
		}
		if verdict != "off" {
			now := "it is not " + state + " now"
			if verdict == "" {
				now = "hcimig cannot see that it is " + state + " now"
			}
			j.logStep(trace.Warn, "cutover.held", trace.PhSkip, "the new VM is NOT started: the source "+how+" after the final copy, and "+now+". hcimig does not start the new VM beside it, and does not shut down a machine somebody started. Shut it down yourself (or take it off the network), then start the new VM on your word again; or cut over again", nil)
			return false, errors.New("the source " + how + " after the final copy, and " + now + ": the new VM is not started beside it. Shut the source down yourself, then start-held anyway again; or cut over again")
		}
		j.logStep(trace.Warn, "cutover.held", trace.PhOK, fmt.Sprintf("a person started the new VM from the final copy although the source %s after it; it is %s again now (its platform said so at %s). What the source wrote while it ran is NOT on the new VM: theirs to have checked", how, state, clockAt(j.srcLooked.At)), trace.F{"since": s.Since, "seen": s.Seen})
		if j.SrcOffFinal == "off" && !j.SrcWasOff {
			// It is off now, as the platform said: nothing is ordered of
			// it at the start (sourceOff takes it as off, with this fact).
			// Not for one that was off already: hcimig did not shut it
			// down and must not start it (SrcWasOff does the same here).
			j.SrcOffFirst = true
		}
		return true, nil
	}
	j.logStep(trace.Warn, "cutover.held", trace.PhStart, "the source "+how+" after the final copy this cutover waited with: a new final copy is made first (the source goes off again), then the cutover goes on", nil)
	j.SourceHold, j.HookHold = nil, nil
	return false, m.startCutover(j)
}

// srcLookBeforeStart: before the new VM of a cutover whose final copy was
// taken with the source off is started, at a moment that is not right
// after that copy (an application group's start; a straight cutover whose
// copy ended over srcLookAfter ago), the platform is asked whether the
// source is still so. stop: it is not, or that could not be confirmed: the
// cutover waits for a person (Job.SourceHold "ran" or "silent"). group:
// the start is an application group's. m.mu held; released while asked.
func (m *Manager) srcLookBeforeStart(j *Job, p *Pass, group bool) (stop bool) {
	if !srcMeantOff(j) || j.srcLookUnsure != "" {
		return false
	}
	if l := j.srcLooked; l != nil && m.now().Sub(l.At) < srcLookFresh {
		return false
	}
	if !group && j.SrcStarted == nil {
		if p == nil || p.Start.IsZero() || m.now().Sub(p.Start.Add(time.Duration(p.Seconds*float64(time.Second)))) < srcLookAfter {
			return false
		}
	}
	l, why := m.lookSourceNow(j)
	v, w := lookSays(j.SrcOffFinal, l)
	if why == "" {
		why = w
	}
	if v == "off" && j.SrcStarted == nil {
		j.srcLooked = l
		return false
	}
	state := offState(j)
	h := &SourceHold{At: m.now().UTC(), Why: "silent", After: j.after()}
	if v == "ran" || j.SrcStarted != nil {
		if l != nil && v == "ran" {
			m.srcSeenOn(j, l)
		}
		h.Why = "ran"
		j.Detail = "the new VM was NOT started: the source ran after the final copy (" + ranWords(j.SrcStarted) + "), started outside hcimig. " + ranNext(j, m.Nodes[j.SourceNode])
	} else {
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the new VM was NOT started: hcimig could not confirm that the source is still "+state+", as it was for the final copy ("+why+"). Check the source; then start the new VM on your word, or cut over again", trace.F{"why": why})
		j.Detail = "the new VM was NOT started: the source could not be confirmed " + state + " (" + why + "). Check the source, then start the new VM on your word (start-held anyway), or cut over again"
	}
	j.SourceHold = h
	j.State = "failed"
	j.addLog(j.Detail)
	j.failStep("power.source-off")
	m.save()
	return true
}

// srcOffAgainWord is the record's line for a source that ran after the
// final copy (started outside hcimig) and is off (or off the network)
// again when a person starts the new VM on their word. It does not carry
// offFirstMark: the report must not read it as a source that did not change
// after the final copy. m.mu held.
func (m *Manager) srcOffAgainWord(j *Job) string {
	at := ""
	if j.srcLooked != nil {
		at = " (its platform said so at " + clockAt(j.srcLooked.At) + ")"
	}
	return "the source is " + offState(j) + " again" + at + ", but it ran after the final copy, started outside hcimig (" + ranWords(j.SrcStarted) + "): what it did while it ran is NOT on the new VM. A person started the new VM on their word all the same"
}

// srcLookedAtRelease is the record's line when a cutover held by its hook
// is released and the platform said that the source is still off (or off
// the network): the same words as the line of the order to the source,
// with the look's time. The report goes by it (reportMachine.unlookedAfterHold).
// m.mu held.
func (m *Manager) srcLookedAtRelease(j *Job) {
	f := trace.F{"before_final": true, "looked": true, "released": true}
	text := ""
	switch {
	case j.SrcWasOff:
		f["was_off"] = true
		text = m.srcWasOffWord(j)
	case j.SrcOffFinal == "net-off":
		text = m.srcOffWord(j, true)
	default:
		text = m.srcOffWord(j, false)
	}
	if src := m.Nodes[j.SourceNode]; src != nil {
		f["source"] = src.Name
	}
	j.logStep(trace.Info, "power.source-off", trace.PhOK, text, f)
}

// goesOnWords: how the cutover goes on after a final copy taken with the
// source off: at once, or after its before-start hook was asked (the lab,
// release 145: "at once" before three holds by the hook). m.mu held.
func (m *Manager) goesOnWords(j *Job) string {
	if m.hcimigStarts(j) && m.hookApplies(j, hookStart) {
		return "the cutover goes on after that copy (its before-start hook is asked first)"
	}
	return "the cutover goes on at once after that copy"
}

// srcWasOffWord is the record's line for a source that was off already
// when the final copy was to shut it down, at the moment the cutover takes
// it as off. m.mu held.
func (m *Manager) srcWasOffWord(j *Job) string {
	if j.srcLooked != nil {
		return "the source is off: its platform said so at " + clockAt(j.srcLooked.At) + ". It was off already before the final copy (hcimig did not shut it down and does not start it), so nothing was written on it after what the new VM holds"
	}
	if j.srcLookUnsure != "" {
		return "the source was off already before the final copy (hcimig did not shut it down and does not start it); that it is still off could not be confirmed (" + j.srcLookUnsure + "), and a person let the cutover go on"
	}
	return "the source is off: it was off already before the final copy (hcimig did not shut it down and does not start it), and " + m.goesOnWords(j) + ", so nothing was written on it after what the new VM holds"
}

// srcOffWord is the record's line for a source that was shut down (or
// taken off the network) before the final copy, at the moment the cutover
// takes it as off: only what is known. m.mu held.
func (m *Manager) srcOffWord(j *Job, net bool) string {
	said := ""
	if t := j.SrcOffSaid; t != nil {
		said = " at " + clockAt(*t)
	}
	if j.GroupWait != nil && j.srcLooked == nil && j.srcLookUnsure == "" {
		// Its application group tells its sources in order; its new VM
		// starts later, in its tier's turn (srcLookBeforeStart).
		what := "shut down"
		if net {
			what = "taken off the network"
		}
		return "the source was " + what + " before the final copy" + said + ", as chosen; its platform is asked again whether it is still " + offState(j) + " right before its new VM is started, in its tier's turn"
	}
	if net {
		switch {
		case j.srcLooked != nil:
			return "the source is off the network: its platform said at " + clockAt(j.srcLooked.At) + " that none of its cards is connected. Its cards were disconnected before the final copy" + said + ", as chosen, so nothing reached it over the network after what the new VM holds. It keeps running: what it writes by itself from here on stays on it alone"
		case j.srcLookUnsure != "":
			return "the source's network cards were disconnected before the final copy" + said + ", as chosen; whether they are still disconnected could not be confirmed (" + j.srcLookUnsure + "), and a person let the cutover go on"
		}
		return "the source is off the network: its network cards were disconnected before the final copy" + said + ", as chosen, and " + m.goesOnWords(j) + ", so nothing reached it over the network after what the new VM holds. It keeps running: what it writes by itself from here on stays on it alone"
	}
	switch {
	case j.srcLooked != nil:
		return "the source is off: its platform said so at " + clockAt(j.srcLooked.At) + ". It was shut down before the final copy" + said + ", as chosen, so nothing was written on it after what the new VM holds"
	case j.srcLookUnsure != "":
		return "the source was shut down before the final copy" + said + ", as chosen; that it is still off could not be confirmed (" + j.srcLookUnsure + "), and a person let the cutover go on"
	}
	return "the source is off: it was shut down before the final copy" + said + ", as chosen, and " + m.goesOnWords(j) + ", so nothing was written on it after what the new VM holds"
}
