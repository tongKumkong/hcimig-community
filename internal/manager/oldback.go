package manager

// The old machine after its cutover: is it on again?
//
// hcimig deletes no source, so that a person can go back. The old machine has the
// new VM's name and its IP addresses. It comes back when its host starts what it
// had on its list, when somebody powers a whole folder of VMs on, or when a branch
// has its electricity again; then two machines answer at one address, and what
// people write on the old one is lost. Nobody looked at it any more after the
// cutover: the first sign was a call from the users.
//
// Now the lists of the platforms are read again, seldom and a few connections at a
// time, for as long as finished machines are in hcimig's list. An old VM that was
// off and runs is said on its page, in the list and in a message. That ends by
// itself when it is off again. An agent that was left on the old machine says so
// by reporting.
//
// A platform's list can be behind (SCP's by minutes): what it says counts only from
// a while after the source was last known to be off. A source that was left running
// and is off in one list may have been caught in the middle of a restart: the next
// one, soon after, says whether it stays off.

import (
	"fmt"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// OldMachine is what became of a source after its cutover was done (Job.Old).
type OldMachine struct {
	// SeenOff: its platform listed it as off, first then: a source that was left
	// running, or off the network. StaysOff: a later list had it so too.
	SeenOff  *time.Time `json:"seen_off,omitempty"`
	StaysOff bool       `json:"stays_off,omitempty"`
	// Order: a person ordered it to be shut down, and it is not known to be off yet
	// (oldoff.go). ShutAt, ShutBy: such an order was carried out then, and who had
	// given it. Failed: why the last one was not.
	Order  *OldOrder  `json:"order,omitempty"`
	ShutAt *time.Time `json:"shut_at,omitempty"`
	ShutBy string     `json:"shut_by,omitempty"`
	Failed string     `json:"failed,omitempty"`
	// StartsWith: the host that starts it by itself, also when it was off: hcimig
	// could not change that.
	StartsWith string `json:"starts_with,omitempty"`
}

// tookOver: j is cut over and its new VM has its place. One whose hand-over to SCP
// failed is "done" too, but its new VM is still off: until a person decides, its
// source is the machine at work, or the one it can go back to.
func tookOver(j *Job) bool { return j.State == "done" && !handOverOpen(j) }

// What was found of a source after its cutover (SrcUnsure.Found).
const (
	foundOnAgain  = "on-again"      // it was off, and runs
	foundNotShut  = "not-shut-down" // a person ordered it off, and that did not work
	stepOldBack   = "source.on-again"
	oldBackKind   = "source.on-again" // the kind of its message
	oldLookEvery  = time.Minute       // the walk over the machines
	oldSettles    = 10 * time.Minute  // a list that began sooner after the source went off says nothing of it (oldSettled)
	oldOpened     = 2 * time.Minute   // how old a list may be when somebody opens the report
	oldListsMost  = 4                 // connections that are asked at a time
	oldListShare  = 100               // a list that takes 5 s is not read again before 500 s
	oldAgentQuiet = 5 * time.Minute   // an agent that reports so long after its machine went off: it did not, or is on again
	oldHostAge    = 6 * time.Minute   // how old the list of a Hyper-V host can be: its agent sends one every five minutes
	oldHostEvery  = 4 * time.Minute   // ... so that a new one is not looked for before
)

// How old the list of a connection may be, by the newest of its finished machines.
const (
	oldWhileOn    = 5 * time.Minute // an old VM runs that should not: its end is wanted soon
	oldFirstDay   = 30 * time.Minute
	oldFirstMonth = time.Hour
	oldLater      = 24 * time.Hour
)

// oldAsk is the last time a connection was asked for this.
type oldAsk struct {
	busy   bool
	at     time.Time
	failed bool
}

// powerSays reads a platform's word for a VM's power: "on", "off", or "" for one that
// says neither (a VM in the middle of something).
func powerSays(p string) string {
	if srcOff(p) {
		return "off"
	}
	switch strings.ToLower(p) {
	case "poweredon", "running", "on":
		return "on"
	}
	return ""
}

// oldVM: the source of j, where the lists of its platform say whether that old VM
// runs, after j's cutover; nil: they do not, or that is no question any more. m.mu
// held.
func (m *Manager) oldVM(j *Job) *Node {
	src := m.Nodes[j.SourceNode]
	if !tookOver(j) || j.Check == nil || j.sourceGone() || src == nil || src.JobID != j.ID || !readThrough(src) || src.Conn == "" {
		return nil
	}
	return src
}

// oldOff: since when the source of a finished migration is off, as far as hcimig
// knows; zero: it runs, it is only off its network, or nobody knows (one that somebody
// had started before the new VM was: SrcStarted).
func (j *Job) oldOff() time.Time {
	o, u := j.Old, j.SrcUnsure
	switch {
	case !tookOver(j) || j.sourceGone() || u != nil && u.Off == nil:
		return time.Time{}
	case u != nil:
		return *u.Off
	case o != nil && o.ShutAt != nil:
		return *o.ShutAt
	case o != nil && o.SeenOff != nil:
		return *o.SeenOff
	case (j.CutSrc == "off" || j.CutSrc == "was-off") && j.SrcStarted == nil:
		return j.cutOverAt()
	}
	return time.Time{}
}

// cutOverAt: when the new VM of a finished migration took over.
func (j *Job) cutOverAt() time.Time {
	at := doneAt(j)
	if c := j.Check; c != nil && c.Since.After(at) {
		at = c.Since // it was started later
	}
	return at
}

// oldOn: the source of a finished migration runs, as far as hcimig knows: it was left
// running, or is on again. Not one that is only off its network, and no disk image
// file. m.mu held.
func (m *Manager) oldOn(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	if !tookOver(j) || j.sourceGone() || src == nil || src.JobID != j.ID || j.Origin != nil && j.Origin.Gone || leftAloneFor(src) == leftAloneFiles {
		return false
	}
	if u := j.SrcUnsure; u != nil && u.Off == nil {
		return u.On
	}
	return j.CutSrc == "" && j.oldOff().IsZero()
}

// oldPower takes what a list of connection c says of the sources whose cutover is
// over. m.mu held.
func (m *Manager) oldPower(c *Connection, l *listing) {
	if c.Kind == "hyperv" {
		return // (oldHyperv)
	}
	for _, j := range m.Jobs {
		src := m.oldVM(j)
		if src == nil || src.Conn != c.Name {
			continue
		}
		if i, ok := l.byRef[src.VMRef]; ok {
			m.oldSays(j, powerSays(l.Rows[i].Power), l.At.Add(-l.Took), l.At, oldSettled(c.Kind))
		}
	}
}

// oldSays: a list that was begun and ended then has the source of j as "on" or "off".
// m.mu held.
func (m *Manager) oldSays(j *Job, power string, began, at time.Time, settled time.Duration) {
	switch power {
	case "off":
		m.oldSeenOff(j, at)
	case "on":
		m.oldSeenOn(j, began, at, settled)
	}
}

// oldSettled: how long after a source went off the list of a platform of this kind has
// it so, whatever it says before. SCP's own list can be half an hour behind.
func oldSettled(kind string) time.Duration {
	if kind == "scp" {
		return 45 * time.Minute
	}
	return oldSettles
}

// oldSeenOff: the platform lists the source of j as off. m.mu held.
func (m *Manager) oldSeenOff(j *Job, at time.Time) {
	at = at.UTC()
	switch o := j.Old; {
	case j.Old.ordered() != nil:
		if !at.Before(j.Old.Order.At) {
			m.oldIsOff(j, at, nil)
		}
	case j.SrcUnsure != nil && j.SrcUnsure.Off == nil:
		if u := j.SrcUnsure; !at.After(u.At) {
			return
		} else if u.later() {
			m.oldOver(j, "its platform shows it so ("+clockDay(at)+")", at)
		} else {
			m.srcUnsureOver(j, "its platform", at)
		}
	case o != nil && o.SeenOff != nil:
		if !o.StaysOff && at.After(*o.SeenOff) {
			o.StaysOff = true
			j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is off: its platform shows it so since "+clockDay(*o.SeenOff)+". hcimig did not shut it down", trace.F{"seen": *o.SeenOff})
			m.save()
		}
	case j.oldOff().IsZero():
		if o == nil {
			j.Old = &OldMachine{}
		}
		j.Old.SeenOff = &at
		m.verdictWanted(j)
		m.save()
	}
}

// oldSeenOn: the platform lists the source of j as running. m.mu held.
func (m *Manager) oldSeenOn(j *Job, began, at time.Time, settled time.Duration) {
	if j.Old.ordered() != nil || j.SrcShutting != nil {
		return // it is being shut down
	}
	if u := j.SrcUnsure; u != nil && u.Off == nil {
		if !u.On && began.After(u.At) {
			u.On, u.Text = true, "the source is still on: its platform showed it running at "+at.UTC().Format(checkTime)
			j.logStep(trace.Warn, "power.source-off", trace.PhFail, u.Text, trace.F{"seen": at.UTC()})
			m.oldFound(j)
		}
		return
	}
	o, off := j.Old, j.oldOff()
	if off.IsZero() && j.SrcUnsure == nil && (j.CutSrc == "off" || j.CutSrc == "was-off") {
		off = j.cutOverAt() // somebody had started it before the new VM was: until now nobody knew whether it still runs
	}
	if o != nil && o.ShutAt == nil && o.SeenOff != nil && (!o.StaysOff || j.CutSrc == "net-off") {
		settled = 0 // this list is newer than the one that had it off, which nobody had ordered
	}
	if off.IsZero() || began.Before(off.Add(settled)) {
		return
	}
	if o != nil && (o.ShutAt == nil && o.SeenOff != nil && !o.StaysOff || j.CutSrc == "net-off") {
		// It was in the middle of a restart, as it seems; or its network cards are
		// disconnected, and it disturbs nobody.
		o.SeenOff, o.StaysOff, o.ShutAt, o.ShutBy = nil, false, nil, ""
		m.verdictWanted(j)
		m.save()
		return
	}
	m.oldOnAgain(j, at, "the source is on again: its platform showed it running at "+at.UTC().Format(checkTime))
}

// oldOnAgain: the source of j runs, which had been off. what: how that is known. m.mu
// held.
func (m *Manager) oldOnAgain(j *Job, at time.Time, what string) {
	at = at.UTC()
	j.SrcUnsure = &SrcUnsure{At: at, On: true, Text: what, Found: foundOnAgain}
	if o := j.Old; o != nil {
		o.SeenOff, o.StaysOff, o.ShutAt, o.ShutBy, o.Failed = nil, false, nil, "", ""
	}
	line, told := ". hcimig did not start it. The new VM has taken over: what is written on the source is not on the new VM, and where both have one IP address, people may reach the wrong one",
		", although its new VM has taken over. Shut it down on the machine's page, or go back to it there"
	if j.newOff() {
		line = ". hcimig did not start it. The new VM was left off, and what is written on the source now is not on it: whoever needs this machine shuts the source down and starts the new VM"
		told = ". What is written on it is not on its new VM, which was left off. Shut it down on the machine's page and start the new VM there, or go back to it"
	}
	j.logStep(trace.Warn, stepOldBack, trace.PhFail, what+line, trace.F{"seen": at})
	m.oldFound(j)
	m.notify("problem", oldBackKind, j, what+told)
}

// oldFound puts what was found of j's source after its cutover into the check. What a
// person said of an earlier finding does not cover it, and no wave waits for it: the
// new VM is not in question. m.mu held.
func (m *Manager) oldFound(j *Job) {
	c := j.Check
	if c == nil {
		m.save()
		return
	}
	if p := c.Person; p != nil {
		for i, k := range p.Rows {
			if k == rowSource {
				p.Rows = append(p.Rows[:i:i], p.Rows[i+1:]...)
				break
			}
		}
	}
	c.Settled = withoutMark(c.Settled, rowSource)
	if j.SrcUnsure.Found == foundOnAgain && !c.ByWord {
		c.Told = checkLook // it is told in a message of its own (oldOnAgain)
	}
	m.srcUnsureRow(j, time.Now())
	m.checkJudge(j, time.Now())
	m.save()
}

// later: what this says was found when the cutover was over, and is no fault of it.
func (u *SrcUnsure) later() bool { return u != nil && u.Found != "" }

// oldOver: the source of j, which was found on, is off. how: how that is known, where
// the record does not have it yet. m.mu held.
func (m *Manager) oldOver(j *Job, how string, at time.Time) {
	u := j.SrcUnsure
	if u == nil || u.Off != nil {
		return
	}
	at = at.UTC()
	u.Off = &at
	if j.Old != nil {
		j.Old.Failed = ""
	}
	if how != "" {
		j.logStep(trace.Info, stepOldBack, trace.PhOK, "the source is off now: "+how, trace.F{"seen": at})
	}
	if j.Check != nil {
		m.srcUnsureRow(j, time.Now())
		m.checkJudge(j, time.Now())
	}
	m.save()
}

// oldFacts is what became of the old machine after the cutover, for the report.
type oldFacts struct {
	State string // OldNow.State
	// Off: a source that was left running, or was on again, is off since then. Shut: a
	// person ordered that, By.
	Off  time.Time
	Shut bool
	By   string
	// Found: what was found of it (foundOnAgain, foundNotShut), at that time and in the
	// record's words, and is not over. Again: when it was found on again, which is over.
	Found, Text string
	At, Again   time.Time
	Can         bool   // it can be shut down from here
	StartsWith  string // OldMachine.StartsWith, while that VM is there
}

// oldReport: what became of j's source after the cutover. m.mu held.
func (m *Manager) oldReport(j *Job) oldFacts {
	var r oldFacts
	if j.State != "done" {
		return r
	}
	r.State = m.oldState(j)
	o, u := j.Old, j.SrcUnsure
	switch {
	case !u.later():
	case u.Off == nil:
		r.Found, r.Text, r.At = u.Found, u.Text, u.At
	default:
		r.Off = *u.Off
		if u.Found == foundOnAgain {
			r.Again = u.At
		}
	}
	if o != nil && r.State == "off" && (o.ShutAt != nil || o.SeenOff != nil) {
		r.Off, r.Shut, r.By = j.oldOff(), o.ShutAt != nil, o.ShutBy
	}
	if o != nil && (j.Origin == nil || !j.Origin.Gone) {
		r.StartsWith = o.StartsWith
	}
	return r
}

// sourceIs: how the source stands now, as after() says it of the cutover.
func (r *reportMachine) sourceIs() string {
	switch was := r.after(); {
	case was == afterGone:
		return was
	case r.toldOff():
		return "told"
	case r.OldLater.State == "off":
		return "shutdown"
	case r.OldLater.State == "net-off":
		return "disconnect"
	case r.OldLater.State != "":
		return "keep"
	default:
		return was
	}
}

// startsWithHost takes a reader's word on the host that starts j's source by itself,
// also when it was off. m.mu held.
func (m *Manager) startsWithHost(j *Job, e *trace.Event) bool {
	if e.Role != "source" || e.Step != "power.source-off" {
		return false
	}
	host, _ := e.F["starts_with_host"].(string)
	if host == "" && (e.F["automatic_start"] != "nothing" || j.Old == nil || j.Old.StartsWith == "") {
		return false
	}
	if j.Old == nil {
		j.Old = &OldMachine{}
	}
	j.Old.StartsWith = host
	return true
}

// OldNow is what is known of the old machine of one that is cut over, for its page
// and for ctl (old_now).
type OldNow struct {
	// State: "on", "net-off" (it runs, off the network), "going" (a person had it shut
	// down, and it is not off yet), "off", "" (nobody knows). Since: off since then.
	State string     `json:"state"`
	Since *time.Time `json:"since,omitempty"`
	// CanShut: it can be shut down from here (action old-off). Else CannotShut says
	// why, for one that is not off.
	CanShut    bool   `json:"can_shut,omitempty"`
	CannotShut string `json:"cannot_shut,omitempty"`
}

// oldNow: nil for a machine that is not cut over, and where there is no old machine
// (any more). m.mu held.
func (m *Manager) oldNow(j *Job) *OldNow {
	src := m.Nodes[j.SourceNode]
	if !tookOver(j) || src == nil || src.JobID != j.ID || leftAloneFor(src) == leftAloneFiles || j.Origin != nil && j.Origin.Gone {
		return nil
	}
	o := &OldNow{State: m.oldState(j)}
	switch o.State {
	case "off":
		at := j.oldOff()
		o.Since = &at
		return o
	case "going":
		return o
	}
	if err := m.oldOffRefused(j); err != nil {
		o.CannotShut = err.Error()
	} else {
		o.CanShut = true
	}
	return o
}

// oldState is OldNow.State. m.mu held.
func (m *Manager) oldState(j *Job) string {
	switch {
	case j.Old.ordered() != nil:
		return "going"
	case !j.oldOff().IsZero():
		return "off"
	case j.CutSrc == "net-off" && !j.SrcUnsure.later() && j.SrcStarted == nil:
		return "net-off"
	case m.oldOn(j):
		return "on"
	}
	return ""
}

// ---------------------------------------------------------------------------
// When the platforms are asked

// oldTick asks for the lists that are due, and hears the agents that report from an
// old machine. m.mu held.
func (m *Manager) oldTick() {
	now := m.now()
	if now.Sub(m.oldAt) < oldLookEvery {
		return
	}
	m.oldAt = now
	want := map[string]time.Duration{} // by connection: how old its list may be
	var hyperv []*Job
	for _, j := range m.Jobs {
		if !tookOver(j) || j.Check == nil {
			continue
		}
		m.oldAgent(j, now)
		m.oldWorksTick(j)
		src := m.oldVM(j)
		if src == nil {
			continue
		}
		if c := m.Conns[src.Conn]; c != nil && c.Kind == "hyperv" {
			hyperv = append(hyperv, j)
			continue
		}
		if j.Origin != nil && j.Origin.Gone {
			continue
		}
		d, age := oldLater, now.Sub(doneAt(j))
		if u := j.SrcUnsure; u != nil && u.Off == nil && now.Sub(u.At) < 24*time.Hour && !j.Check.settled(rowSource) {
			d = oldWhileOn
		} else if o := j.Old; o != nil && o.SeenOff != nil && !o.StaysOff && o.ShutAt == nil {
			d = oldSettles
		} else if age < 24*time.Hour {
			d = oldFirstDay
		} else if age < 30*24*time.Hour {
			d = oldFirstMonth
		}
		if was, ok := want[src.Conn]; !ok || d < was {
			want[src.Conn] = d
		}
	}
	for name, d := range want {
		m.oldList(name, d, now)
	}
	m.oldHyperv(hyperv, now)
}

// oldHost is the last list of a Hyper-V host.
type oldHost struct {
	// As the host wrote it; when it was taken here; and before that it was not made.
	listed, seen, began time.Time
	power               map[string]string // by the VM's id in lower case, as powerSays; oldReplica
}

const oldReplica = "replica" // the copy that Hyper-V Replica keeps of a VM

// oldHyperv takes what the Hyper-V hosts sent of these machines' sources. Their agents
// send their lists by themselves, so nobody is asked. A VM of a cluster moves without a
// word: it is on the one other host that has it when its own does not. m.mu held.
func (m *Manager) oldHyperv(jobs []*Job, now time.Time) {
	if len(jobs) == 0 {
		m.oldHosts = nil
		return
	}
	if m.oldHosts == nil {
		m.oldHosts = map[string]*oldHost{}
	}
	fresh, silent := map[string]bool{}, false
	for _, c := range m.Conns {
		if c.Kind != "hyperv" {
			continue
		}
		_, n := m.collectorOf(c)
		if n == nil || !n.online() {
			delete(m.oldHosts, c.Name)
			silent = true
			continue
		}
		h := m.oldHosts[c.Name]
		if h != nil && now.Sub(h.seen) < oldHostEvery {
			continue
		}
		st := collectorStatus(n).Host
		if st == nil || st.ListError != "" || st.ListedAt.IsZero() {
			delete(m.oldHosts, c.Name)
			silent = true
			continue
		}
		if h != nil && st.ListedAt.Equal(h.listed) {
			continue
		}
		began := now.Add(-oldHostAge)
		if h != nil && h.seen.After(began) {
			began = h.seen // that one was another
		}
		h = &oldHost{listed: st.ListedAt, seen: now, began: began, power: make(map[string]string, len(st.VMs))}
		for i := range st.VMs {
			v := &st.VMs[i]
			p := powerSays(v.State)
			if isReplica(v) {
				p = oldReplica
			}
			h.power[strings.ToLower(v.ID)] = p
		}
		m.oldHosts[c.Name], fresh[c.Name] = h, true
	}
	for _, j := range jobs {
		src := m.Nodes[j.SourceNode]
		own, id, at := m.oldHosts[src.Conn], strings.ToLower(src.VMRef), src.Conn
		if own == nil {
			continue
		}
		p, found := own.power[id]
		if !found {
			n := 0
			for name, h := range m.oldHosts {
				if q, ok := h.power[id]; ok && q != oldReplica {
					n, p, at = n+1, q, name
				}
			}
			if n == 0 && fresh[src.Conn] && !silent {
				m.oldPlace(j, src, true)
			}
			found = n == 1
		}
		if found && fresh[at] {
			m.oldPlace(j, src, false)
			m.oldSays(j, p, m.oldHosts[at].began, now, oldSettles)
		}
	}
}

// oldPlace: the source VM of j is no longer on its platform, or it is. m.mu held.
func (m *Manager) oldPlace(j *Job, src *Node, gone bool) {
	if j.Origin == nil || j.Origin.Gone == gone {
		return
	}
	j.Origin = j.Origin.clone()
	j.Origin.Gone = gone
	src.Origin = j.Origin.clone()
	m.save()
}

// oldList asks connection name for its list when the one there is is older than most.
// m.mu held.
func (m *Manager) oldList(name string, most time.Duration, now time.Time) {
	c, busy := m.Conns[name], 0
	for _, a := range m.oldAsks {
		if a.busy {
			busy++
		}
	}
	a := m.oldAsks[name]
	if c == nil || busy >= oldListsMost || a != nil && a.busy || !m.canList(c) {
		return
	}
	at, took := m.listedAt(name)
	if d := oldListShare * took; d > most {
		most = d
	}
	if a != nil && a.failed {
		if at.Before(a.at) {
			at = a.at
		}
		most *= 4 // it did not answer the last time
	}
	if now.Sub(at) < most {
		return
	}
	if a == nil {
		a = &oldAsk{}
		if m.oldAsks == nil {
			m.oldAsks = map[string]*oldAsk{}
		}
		m.oldAsks[name] = a
	}
	a.busy = true
	oldLists(func() {
		_, err := m.listConn(c, time.Minute)
		m.mu.Lock()
		defer m.mu.Unlock()
		a.busy, a.failed, a.at = false, err != nil, m.now()
	})
}

// oldLists runs the asking of one connection beside the tick. Tests replace it.
var oldLists = func(f func()) { go f() }

// canList: connection c can be asked for its VMs now, without a person. m.mu held.
func (m *Manager) canList(c *Connection) bool {
	return connKinds[c.Kind] != nil && c.Kind != "hyperv" && c.password != "" && c.Refused == nil && !c.needsSignIn()
}

// listedAt: when the list of connection name that hcimig has was taken, and how long
// that took.
func (m *Manager) listedAt(name string) (time.Time, time.Duration) {
	m.lists.mu.Lock()
	defer m.lists.mu.Unlock()
	if l := m.lists.m[name]; l != nil {
		return l.At, l.Took
	}
	return time.Time{}, 0
}

// oldLook: somebody opened the report of these machines. What it says of their sources
// is to be as it is now.
func (m *Manager) oldLook(ms []*reportMachine) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now, asked := m.now(), map[string]bool{}
	for _, r := range ms {
		j := m.Jobs[r.ID]
		if j == nil {
			continue
		}
		if src := m.oldVM(j); src != nil && !asked[src.Conn] && (j.Origin == nil || !j.Origin.Gone) {
			asked[src.Conn] = true
			m.oldList(src.Conn, oldOpened, now)
		}
	}
}

// ---------------------------------------------------------------------------
// The agent on an old machine

// oldAgent: hcimig was left on the source of j, whose machine is meant to be off: its
// reports say whether it is. m.mu held.
func (m *Manager) oldAgent(j *Job, now time.Time) {
	src := m.Nodes[j.SourceNode]
	if j.sourceGone() || src == nil || src.JobID != j.ID || !agentInside(src) || readThrough(src) || j.Old.ordered() != nil {
		return
	}
	if u := j.SrcUnsure; u != nil && u.Off == nil {
		if u.On && !src.online() && src.LastSeen.After(u.At) && now.Sub(src.LastSeen) >= goneAfter {
			m.oldOver(j, "the hcimig on it has not reported since "+clockDay(src.LastSeen), src.LastSeen)
		}
		return
	}
	off, again := j.oldOff(), "the source is on again"
	if off.IsZero() && j.CutSrc == "net-off" {
		off, again = j.cutOverAt(), "the source is on the network again" // its cards were disabled from inside
	}
	if off.IsZero() || !src.online() || src.LastSeen.Before(off.Add(oldAgentQuiet)) {
		return
	}
	if src.startedAt.After(off) || j.CutSrc == "net-off" {
		since := src.LastSeen
		if src.startedAt.After(off) {
			since = src.startedAt
		}
		m.oldOnAgain(j, src.LastSeen, fmt.Sprintf("%s: the hcimig on it reports since %s", again, since.UTC().Format(checkTime)))
		return
	}
	j.SrcUnsure = &SrcUnsure{At: now.UTC(), On: true, Found: foundNotShut, Text: "the source did not shut down: the hcimig on it still reports at " + src.LastSeen.UTC().Format(checkTime)}
	if o := j.Old; o != nil {
		o.ShutAt, o.ShutBy = nil, ""
	}
	j.logStep(trace.Warn, "power.source-off", trace.PhFail, j.SrcUnsure.Text+". It had said that it would. A program on it may have stopped that: look at its screen", nil)
	m.oldFound(j)
}
