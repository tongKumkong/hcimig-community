package manager

// Whether a source that was told to go off is off (2026-12-24).
//
// A VM's platform says when the VM is off. The agent inside a machine
// cannot: it goes off with it. It says "in ten seconds" at best, and when
// that word is lost (the machine went down before it was sent, a connection
// that broke, an order that never arrived) the manager used to start the
// new VM when a fixed time had passed, although nothing said that the
// source was off: two machines with one name, one address and one database
// at work. The other way round, an order that a platform did not confirm
// always held the new VM back, also where the two are on networks that
// never meet (a machine that moves to another VLAN), and only a person
// could end that.
//
// What there is to know it by, besides the word:
//
//   - apart: the look before the start (addrcheck.go) found nobody with
//     the source's addresses on the new VM's network, while the source was
//     on its own: the two networks are not one (Job.NetApart). Nothing is
//     held back then; the word is waited for as long as a machine takes to
//     go off, no longer, and a person is told when it did not come;
//   - gone: the source's address, which answered the manager before the
//     cutover, does not any more (offWatch). That is as good as the word,
//     and the new VM is started at once. It counts only when the silence
//     is the source's own: it had taken the order, or another machine on
//     its network still reports to this manager;
//   - there: its address still accepts connections, or the hcimig on it
//     still reports. The new VM waits for it, AgentWordWait at most, also
//     when the source has said that it goes off: a Windows with many
//     services needs minutes for that, and a new VM that comes up
//     meanwhile finds its address taken and gives it up;
//   - same: the source's own card was seen on the new VM's network before
//     the switch (Job.AddrSrcSeen), and nothing says that it is off;
//   - untaken: the order still waits for the source to fetch it, or went out
//     with an answer that nothing says it got (offOrderLost). As far as is
//     known it was not told, so nothing has switched it off.
//
// With one of the last three at the end of the wait the new VM is not started
// (Job.SourceHold). That is no lock (owner, 2026-12-24): its source is
// looked at all the time (the manager asks its address every offLookHeld,
// and the platform of a source that is a VM about once a minute,
// srclook.go), and the new VM starts by itself when the source is off. A
// person can start it at any moment; or, where the destination can do it,
// start it with its network cards disconnected (Job.VMCardsOff): they are
// connected by themselves when the source is off, or on the person's word.
// That one is not done unasked: what needs the network while a system
// starts (a service under a domain account, a mounted share) fails at such
// a start and stays failed when the cards are connected.
//
// One thing ends the "by itself": the new VM holds the source as it was at
// the final copy. A source that went on working for longer than heldAutoFor
// after it has done work that the new VM does not have, and whether that
// may be lost is a person's decision.

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/netshut"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

var (
	// How often the source's address is asked: offLookEvery while the
	// cutover waits for it to go off, offLookQuick from the moment on at
	// which the source said it is off, offLookHeld while the cutover waits
	// for a person. Seldom enough for the common guards of an SSH port not
	// to shut this manager out, whose silence would look like a machine
	// that is off: "4 connections in 60 seconds" and "6 in 30" (iptables
	// recent, ufw limit), 5 in 10 minutes (fail2ban) for a wait that can
	// last a night.
	offLookEvery = 25 * time.Second
	offLookQuick = 2 * time.Second
	offLookHeld  = 150 * time.Second
	// An address that answered none of offGoneLooks looks for offGoneAfter
	// is taken as gone, right after the order; offGoneLooksHeld and
	// offGoneHeld while the cutover waits for a person: a machine that
	// somebody restarts is silent for minutes too.
	offGoneLooks     = 2
	offGoneAfter     = 10 * time.Second
	offGoneLooksHeld = 3
	offGoneHeld      = 5 * time.Minute
	// offLookNobody: a port no machine listens on. Where a connection to
	// it is accepted, something on the way (a firewall that answers for
	// the machines behind it) accepts them all, and an answer says nothing
	// about the source.
	offLookNobody = 47
	// offOrderTime: an agent that still reports this long after the order
	// has not gone off with it (it goes off ten seconds after it took it).
	offOrderTime = 20 * time.Second
	// srcHeardWait: after a restart of this manager a source that is on may be silent for so
	// long more: after a longer time without a manager it tries once a minute, and a try can
	// take 20 seconds.
	srcHeardWait = 75 * time.Second
	// heldAutoFor: a cutover that waited for its source goes on by itself
	// only when the source worked on for no longer than this after the
	// final copy.
	heldAutoFor = 30 * time.Minute
	// The start of a new VM that waited, once its source is off: tried
	// again every heldStartAgain, heldStartTries times, and for as long as
	// heldStartFor while a platform call for the machine is under way.
	heldStartFor   = 10 * time.Minute
	heldStartAgain = 20 * time.Second
	heldStartTries = 10
	// cardsAgain: the pause before the platform is asked a second time to
	// connect the cards of a new VM that runs.
	cardsAgain = 3 * time.Second
)

// VMCardsOff: hcimig disconnected the network cards of the new VM for its
// start (Job.VMCardsOff), until they are connected again.
type VMCardsOff struct {
	At time.Time `json:"at"`
	// Cards: the cards hcimig disconnected, as the platform names them
	// (none named: every card). One that was not connected before is not
	// among them.
	Cards []string `json:"cards,omitempty"`
	// Runs: the platform took the start.
	Runs bool `json:"runs,omitempty"`
	// Error: what the platform said when it was last asked to connect them
	// and did not.
	Error string `json:"error,omitempty"`
}

// offWatch is what the looks at the source's address have found since it
// was told to go off: one connect after another to the port that accepted
// or refused before the cutover (Job.AnswerBefore). In memory.
type offWatch struct {
	told time.Time
	addr string
	port int
	// open: the port accepted before the cutover. Where it refused, a
	// refusal that goes on may be a firewall's, and says nothing.
	open bool
	// ans: the last look that was answered. quiet, misses: the looks since
	// then that nobody answered, the start of the first and how many.
	ans    *AnswerLook
	quiet  time.Time
	misses int
	last   time.Time // the start of the last look
	blind  bool      // something on the way answers for every port (offLookNobody)
}

// useful: the looks can say something.
func (w *offWatch) useful() bool { return w != nil && w.port != 0 && !w.blind }

// took records a look that began at at. how: "accepted", "refused" (the
// machine is on the network and has nothing listening there), "" (nobody
// answered).
func (w *offWatch) took(at time.Time, how string) {
	if how != "" {
		w.ans = &AnswerLook{Addr: w.addr, Port: w.port, How: how, At: at.UTC()}
		w.quiet, w.misses = time.Time{}, 0
		return
	}
	if w.misses == 0 {
		w.quiet = at
	}
	w.misses++
}

// offLook makes one connect. known is false when this computer could not
// ask (no way to that network, no free port): nothing is learned then.
func offLook(addr string, port int, timeout time.Duration) (how string, known bool) {
	err := answerDial(addr, port, timeout)
	var ne net.Error
	switch {
	case err == nil:
		return "accepted", true
	case errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET):
		return "refused", true
	case errors.As(err, &ne) && ne.Timeout(), errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return "", true
	}
	return "", false
}

// heldForSource: j's new VM waits because its source is not known to be
// off.
func heldForSource(j *Job) bool {
	return j.SourceHold != nil && !heldBeforeSwitch(j) && j.SourceHold.Why != "ran" && j.SourceHold.Why != holdServices
}

// agentInside: the node is the hcimig inside the machine itself, so that
// its reports say that the machine is on. (Not the boot image: that is not
// the machine's own system.)
func agentInside(n *Node) bool {
	return n != nil && n.Machine != nil && !n.Machine.BootImage && !platform.IsAgentless(n.Machine.Platform) && n.Machine.Platform != "image"
}

// networksApart: what the look before the start says about the networks of
// the source and of the new VM: "look" (the source was on its network with
// the addresses that were looked for, and nobody answered for them on the
// new VM's), "tenant" (the new VM gets an address of a tenant's subnet that
// does not contain the source's), "address" (a person gave the new VM others, on
// every card), "" (not known, or the same). m.mu held.
func (m *Manager) networksApart(j *Job, r addrlook.Result, src *Node) string {
	// (A source that named no address: whether it holds the ones in its settings is not known.)
	return m.apartFor(j, r, src, m.cutIPs(j))
}

// apartFor is networksApart for these addresses of the source. m.mu held.
func (m *Manager) apartFor(j *Job, r addrlook.Result, src *Node, of []string) string {
	ips := usableIPs(of)
	if len(ips) == 0 {
		return ""
	}
	away, renewed := true, true
	for _, a := range ips {
		away = away && m.tenantAway(j, a)
		n := m.newFor(j, a)
		renewed = renewed && n != "" && n != a
	}
	switch {
	case away:
		return "tenant"
	case renewed:
		return "address"
	case r.Verdict != addrlook.Clear, j.Target != nil && j.Target.Pool != "":
		return "" // a VM that is handed to SCP leaves the network the look was made on
	case j.SrcOffFirst, j.SrcNetOffFirst, j.SrcWasOff && j.SrcStarted == nil, m.srcKnownOff(j), src == nil, src.Machine == nil, src.Machine.BootImage:
		return "" // the source was not on its network for this look
	}
	looked := map[string]bool{}
	for _, f := range r.Found {
		looked[f.IP] = true
	}
	for _, a := range ips {
		if !looked[a] {
			return ""
		}
	}
	return "look"
}

// watchSourceOff starts the looks at a source that was told to go off at
// told. Without an address that answered before the cutover there is
// nothing to look at. m.mu held.
func (m *Manager) watchSourceOff(j *Job, told time.Time) {
	j.offWatch = nil
	b, src := j.AnswerBefore, m.Nodes[j.SourceNode]
	if b == nil || b.Port == 0 || b.How == "none" || srcMeantOff(j) || src == nil || src.Machine == nil || src.Machine.BootImage || src.Machine.Platform == "image" {
		return
	}
	w := &offWatch{told: told, addr: b.Addr}
	w.port, w.open = lookPort(j, b)
	j.offWatch = w
	m.offWG.Add(2)
	go func() {
		defer m.offWG.Done()
		if how, _ := offLook(w.addr, offLookNobody, answerTimeout); how == "accepted" {
			m.locked(func() { w.blind = true })
		}
	}()
	go m.offWatchRun(j.ID, w)
}

// lookPort is the port of those looks, and whether it accepted before the
// cutover: the one that b names, or, where the source's network is shut, one
// that lets this manager in (netshut.LookPorts). m.mu held.
func lookPort(j *Job, b *AnswerLook) (port int, open bool) {
	if j.SrcNetShut != nil {
		for _, p := range netshut.LookPorts {
			for _, o := range b.Open {
				if o.Port == p {
					return p, true
				}
			}
		}
	}
	return b.Port, b.How == "accepted"
}

// lookDue: when the source's address is looked at next. m.mu held.
func (w *offWatch) lookDue(j *Job, held bool) time.Time {
	switch {
	case w.last.IsZero():
		return w.last
	case held && j.SourceHold.Why != "answers":
		return w.last.Add(offLookHeld)
	case !held && !j.srcOffAt.IsZero() && j.srcOffOK:
		off := j.srcOffAt.Add(j.srcOffIn) // when it is off, as it said
		if w.last.Before(off) {
			return off
		}
		return w.last.Add(offLookQuick)
	case w.misses > 0:
		return w.last.Add(offGoneAfter)
	}
	return w.last.Add(offLookEvery)
}

// offWatchRun makes the looks of w until the cutover has gone on.
func (m *Manager) offWatchRun(id string, w *offWatch) {
	defer m.offWG.Done()
	quick := answerTimeout
	for !m.closedNow() {
		m.mu.Lock()
		j := m.Jobs[id]
		held := j != nil && j.State == "failed" && heldForSource(j)
		if j == nil || j.offWatch != w || w.blind || j.State != "cutover" && !held {
			m.mu.Unlock()
			return
		}
		due, said := w.lookDue(j, held), !held && !j.srcOffAt.IsZero()
		m.mu.Unlock()
		if d := time.Until(due); d > 0 {
			if d > sourceOffPoll {
				d = sourceOffPoll // the source's word may come meanwhile
			}
			time.Sleep(d)
			continue
		}
		at, timeout := time.Now(), answerTimeout
		if said {
			timeout = quick
		}
		how, known := offLook(w.addr, w.port, timeout)
		if how != "" {
			// An answer takes about one round trip: with it a silence is
			// known in a second on a local network once the source has
			// said that it is off, and not mistaken on a slow line.
			if quick = 300*time.Millisecond + 5*time.Since(at); quick < time.Second {
				quick = time.Second
			} else if quick > answerTimeout {
				quick = answerTimeout
			}
		}
		m.mu.Lock()
		w.last = at
		if known {
			w.took(at, how)
		}
		if j := m.Jobs[id]; j != nil && j.offWatch == w && j.State == "failed" && heldForSource(j) {
			m.heldLooked(j, w)
		}
		m.mu.Unlock()
	}
}

// offWatchTick takes the looks up again for the cutovers that waited for
// their source when the manager was restarted. m.mu held.
func (m *Manager) offWatchTick() {
	for _, j := range m.Jobs {
		if m.tellLost(j) {
			continue
		}
		if j.offWatch == nil && j.State == "failed" && heldForSource(j) && j.busy == "" {
			m.watchSourceOff(j, j.SourceHold.At)
			if j.offWatch == nil {
				j.offWatch = &offWatch{} // nothing to look at: not asked again
			}
		}
	}
}

// tellLost: a cutover that waited for its source when the manager was started again, and whose
// source still reports (toldLost), tells it again by itself: that is what the person who
// ordered the cutover chose for it. Not one that has worked on for longer than a cutover goes
// on by itself after: people may be back on it. Nor one that is in use again (usedAgain), nor
// one that had answered already. A new VM that runs without its network also waits for a person:
// their order to tell the source again leaves out how old the final copy is (offAgain). m.mu held.
func (m *Manager) tellLost(j *Job) bool {
	h, now := j.SourceHold, time.Now()
	if j.State != "failed" || !heldForSource(j) || h.Why != "silent" || h.going || h.retold || j.busy != "" || j.VMCardsOff != nil || !m.toldLost(j, now) ||
		h.Final == nil || now.Sub(*h.Final) > heldAutoFor || m.usedAgain(j, h.Final) || m.starterFor(j) == nil {
		return false
	}
	h.retold, h.Again = true, true // it reports, so it can be told
	j.logStep(trace.Info, "power.source-off", trace.PhStart, "the manager was started again while it waited for the source to go off, and the hcimig that was told still reports: it is told again", nil)
	go func(id string) {
		if err := m.Action(id, "source-off", ""); err != nil {
			m.logf("job %s: the source was not told again: %v", id, err)
			m.mu.Lock()
			defer m.mu.Unlock()
			if j := m.Jobs[id]; j != nil {
				j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source was not told again: "+err.Error(), nil)
			}
		}
	}(j.ID)
	return true
}

// srcSigns is what can be seen of a source that was told to go off.
type srcSigns struct {
	apart   bool
	same    bool
	untaken bool      // the order still waits for it
	asking  bool      // its address is being asked for the first time
	quiet   bool      // its address stopped answering, not for long enough yet
	gone    time.Time // since when its address does not answer, when that is its own silence
	there   string    // what says that it is still on, in words
}

// srcSignsOf reads the signs for j's source. m.mu held.
func (m *Manager) srcSignsOf(j *Job, now time.Time) srcSigns {
	src, w := m.Nodes[j.SourceNode], j.offWatch
	s := srcSigns{apart: j.NetApart != "", same: j.AddrSrcSeen && j.NetApart == "", untaken: !offOrderTaken(j, src)}
	var heard time.Time // the last report of the hcimig on it
	if agentInside(src) {
		heard = src.LastSeen
	}
	if !w.useful() {
		w = nil
	}
	s.asking = w != nil && w.last.IsZero()
	if w != nil && j.SrcNetShut != nil && w.ans == nil {
		// Its network is shut: it answers this manager's looks only where
		// they come from an address it was told of (Command.LetIn), not from
		// behind an address translation. A silence that no answer went
		// before says nothing then.
		w = nil
	}
	if w != nil && w.misses > 0 && !heard.After(w.quiet) {
		looks, after := offGoneLooks, offGoneAfter
		if j.State == "failed" && (j.SourceHold == nil || j.SourceHold.Why != "answers") {
			looks, after = offGoneLooksHeld, offGoneHeld
		}
		if m.ownSilence(j, src, w) {
			if s.quiet = true; w.misses >= looks && now.Sub(w.quiet) >= after {
				s.quiet, s.gone = false, w.quiet
			}
		}
		return s
	}
	switch {
	case w != nil && w.open && w.ans != nil && w.misses == 0:
		s.there = w.ans.words() + " at " + clockAt(w.ans.At)
	case !j.srcToldAt.IsZero() && heard.After(j.srcToldAt.Add(offOrderTime)) && now.Sub(heard) < PollWait+10*time.Second,
		agentInside(src) && m.toldLost(j, now):
		s.there = "the hcimig on it still reported at " + clockAt(heard)
	}
	return s
}

// toldLost: j's source was told to go off before this manager was started again, nothing is
// known of an answer, and the hcimig that was told still reports. The order may have been lost
// with this manager's memory: a source that carried it out is silent by now. m.mu held.
func (m *Manager) toldLost(j *Job, now time.Time) bool {
	src := m.Nodes[j.SourceNode]
	return src != nil && (j.CutSrc == "off" || j.CutSrc == "net-off") && j.srcToldAt.IsZero() && j.srcOffAt.IsZero() &&
		src.LastSeen.After(m.upSince.Add(offOrderTime)) && now.Sub(src.LastSeen) < PollWait+10*time.Second
}

// usedAgain: j's source, whose final copy ended at final, is the machine in use again: the
// services that were stopped for that copy ran again, or it had gone off and somebody started
// it. An order to go off that may have been lost is not given again by itself then. m.mu held.
func (m *Manager) usedAgain(j *Job, final *time.Time) bool {
	src := m.Nodes[j.SourceNode]
	return m.servicesRanBy(j, m.now()) != "" || src != nil && final != nil && src.startedSince(*final)
}

// ownSilence: that nobody answers at the source's address any more is the
// source's own doing, not a way there that broke: it had taken the order,
// or another machine on its network was heard since. m.mu held.
func (m *Manager) ownSilence(j *Job, src *Node, w *offWatch) bool {
	if h := j.SourceHold; h == nil || h.Why != "failed" { // that one took it, and said that it stays on
		if src == nil || src.tookAt.After(w.told) && offOrderTaken(j, src) || h != nil && h.Taken {
			return true // a node that is forgotten had removed itself: it took the order
		}
		if up := m.upSince; agentInside(src) && w.told.Before(up) && !src.LastSeen.After(up) && time.Since(up) > srcBackGrace && offOrderTaken(j, src) {
			return true // it never came back to a manager that was restarted: it had taken the order
		}
	}
	if src == nil || src.Machine == nil {
		return false
	}
	var nets []*net.IPNet
	for _, c := range src.Machine.NICs {
		for _, a := range c.Addrs {
			if ip, n, err := net.ParseCIDR(a); err == nil && ip.IsGlobalUnicast() {
				nets = append(nets, n)
			}
		}
	}
	for _, o := range m.Nodes {
		if o == src || !agentInside(o) || !o.LastSeen.After(w.quiet) || wanSite(o) != wanSite(src) {
			continue // (another site can have the same addresses)
		}
		for _, a := range nodeIPs(o) {
			ip := net.ParseIP(a)
			for _, n := range nets {
				if ip != nil && n.Contains(ip) {
					return true
				}
			}
		}
	}
	return false
}

// waitAgentOff waits until the agent on j's source has said that its
// machine goes off and the machine is off, or until what can be seen
// decides it. wait: how long a machine takes to go off whose agent says
// nothing. Called inside a platform call (m.mu not held).
func (m *Manager) waitAgentOff(j *Job, t0 time.Time, wait time.Duration) {
	most := AgentWordWait
	if most < wait {
		most = wait
	}
	for {
		now := time.Now()
		m.mu.Lock()
		at, ok, in, kept := j.srcOffAt, j.srcOffOK, j.srcOffIn, j.CutSrc == ""
		n := m.Nodes[j.SourceNode]
		removing := n != nil && n.Removal != nil && n.Removal.State == "removing"
		s := m.srcSignsOf(j, now)
		m.mu.Unlock()
		until := t0.Add(wait)
		switch {
		case !at.IsZero() && !ok, kept:
			return // it said that it could not; or its order was taken back (keptAtWork)
		case !at.IsZero():
			// It says in how long its computer goes off (ten seconds). One
			// that answers without a time is an older build, whose delay
			// was wait. What still answers then is still going down.
			if in > 0 {
				until = at.Add(in)
			}
			if (s.there != "" || s.asking) && !s.apart && !now.Before(until) {
				until = at.Add(most)
			}
		case !s.gone.IsZero():
			return
		case !s.apart && (removing || s.untaken || s.quiet || s.there != ""):
			until = t0.Add(most) // it still removes hcimig, has not fetched the order, is on, or stopped answering just now
		}
		if !now.Before(until) {
			return
		}
		time.Sleep(sourceOffPoll)
	}
}

// waitReaderOff waits for the word of the reader through the source's
// platform, or until the source's address is gone. Called inside a platform
// call (m.mu not held).
func (m *Manager) waitReaderOff(j *Job, wait time.Duration) {
	for deadline := time.Now().Add(wait); time.Now().Before(deadline); time.Sleep(sourceOffPoll) {
		m.mu.Lock()
		over := !j.srcOffAt.IsZero() || !m.srcSignsOf(j, time.Now()).gone.IsZero()
		m.mu.Unlock()
		if over {
			return
		}
	}
}

// offHold says whether the new VM of a source that was told to go off is
// started ("") or waits (SourceHold.Why). mode: who says that the source is
// off ("agent" or "reader"). after: what was ordered.
func offHold(mode, after string, said, ok bool, s srcSigns) string {
	switch {
	case s.apart:
		return ""
	case said && ok:
		if mode == "agent" && s.same && s.there != "" {
			return "answers"
		}
		return ""
	case said:
		return "failed"
	case !s.gone.IsZero():
		return ""
	case mode == "reader" || after == "disconnect" || s.same || s.untaken || s.there != "":
		return "silent"
	}
	return "" // it took the order, and nothing says more: started, and a person is told (startUnsure)
}

// offWaits is offHold for j, and more for a source on which services were
// stopped for the final copy: one that has neither fetched the order to go off
// nor said that they stay stopped is at work somewhere, and starts them again
// when it does not hear this manager. Beside it the new VM is not started either
// where the two networks do not meet. m.mu held.
func (m *Manager) offWaits(j *Job, mode string, said, ok bool, s srcSigns) string {
	why := offHold(mode, j.after(), said, ok, s)
	if why != "" && m.offAlready(j) {
		return "" // switched off since before the cutover: the two cannot meet (startUnsure)
	}
	if why == "" && !said && s.untaken && s.gone.IsZero() && m.svcUnconfirmed(j) {
		return "silent"
	}
	return why
}

// startUnsure records a start that the word had not confirmed: the address
// of the source had gone quiet, the two are on networks that do not meet,
// or nothing could tell. said, ok: the word, when there was one. m.mu held.
func (m *Manager) startUnsure(j *Job, said, ok bool, s srcSigns) {
	_, state, failed, byHand := j.offWords()
	w := j.offWatch
	if m.offAlready(j) {
		what := "were not disconnected (see the line above)"
		if !said {
			what = "are not known to be disconnected: its platform did not say"
		} else {
			j.CutSrc = "was-off" // nothing was done to it
		}
		j.srcOffLate = true
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source's network cards "+what+". It is switched off, so the new VM was started all the same. Disconnect them before anybody starts the source again", nil)
		return
	}
	if !said && !s.gone.IsZero() && w != nil {
		m.recordRanOn(j, s.gone.UTC(), j.srcOffHeld)
		j.srcOffLate = true
		before := "answered"
		if w.ans != nil {
			before = "still " + w.ans.How + " a connection on port " + fmt.Sprint(w.port) + " at " + clockAt(w.ans.At)
		}
		j.logStep(trace.Info, "power.source-off", trace.PhOK, fmt.Sprintf("the source is off the network: it did not say so itself, but its address %s, which %s, has not answered since %s (%d looks). The new VM was started then",
			w.addr, before, clockAt(s.gone), w.misses), trace.F{"addr": w.addr, "port": w.port, "since": s.gone.UTC(), "looks": w.misses})
		return
	}
	what := "the source did not say that it is " + state
	switch {
	case said && ok:
		what = "the source said that it goes " + state + ", and was still on"
	case said:
		what = failed
	}
	why := "it had taken the order, and nothing hcimig can see says that it is still on"
	switch {
	case s.apart && j.NetApart == "tenant":
		why = "the new VM goes to a tenant's network that does not contain the source's addresses, so the two cannot meet on one address"
	case s.apart && j.NetApart == "address":
		why = "the new VM has another address than the source, so the two cannot meet on one"
	case s.apart:
		why = "nobody answered for the source's addresses on the new VM's network while the source was on its own, so the two networks do not meet"
	case said && ok:
		why = "nothing says that the two are on one network"
	}
	if s.there != "" {
		why += "; " + s.there
	}
	j.srcOffLate = true
	j.SrcUnsure = &SrcUnsure{At: time.Now().UTC(), Text: what, On: said || s.there != ""}
	j.logStep(trace.Warn, "power.source-off", trace.PhFail, what+". The new VM was started all the same: "+why+". Look whether the source still runs ("+byHand+" if it does): what is written to it now is not on the new VM", trace.F{"apart": j.NetApart})
}

// srcStillOn: j's source says that it could not go off. Where the cutover is
// done, both machines are at work: a person has to look (a row of the check).
// One that waits for something else waits for its source from now on. Where the
// source had said before that it goes off, that time is not true (RanOn). m.mu
// held.
func (m *Manager) srcStillOn(j *Job) {
	j.RanOn = nil
	if cutoverHeld(j) && j.SourceHold == nil && j.busy == "" {
		// Its hook did not agree, or the platform did not start the new VM. Held as
		// when this comes before that (startDestination): a person who goes on was
		// not asked about the source. The hook is asked again before the start.
		mode, signs := "reader", m.srcSignsOf(j, time.Now())
		if agentInside(m.Nodes[j.SourceNode]) {
			mode = "agent"
		}
		if why := m.offWaits(j, mode, true, false, signs); why != "" {
			m.holdForSource(j, mode, why, signs, 0)
			j.HookHold, j.Detail = nil, m.heldDetail(j)
			j.addLog(j.Detail)
			j.failStep("power.source-off")
			m.save()
		}
		return
	}
	if j.State != "done" || j.Check == nil {
		return
	}
	_, _, failed, _ := j.offWords()
	u := &SrcUnsure{At: time.Now().UTC(), Text: failed, On: true}
	if j.SrcUnsure != nil {
		u.Person = j.SrcUnsure.Person
	}
	j.SrcUnsure = u
	m.srcUnsureRow(j, time.Now())
	m.checkJudge(j, time.Now())
	m.save()
}

// SrcUnsure: the new VM was started although nothing had confirmed that its
// source is off (Job.SrcUnsure). It is a row of the check after the cutover
// until the source's word, or its platform, says that it is off.
type SrcUnsure struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// On: something said that the source was still on.
	On bool `json:"on,omitempty"`
	// Person: started on a person's word.
	Person bool `json:"person,omitempty"`
	// Off: when it was heard that the source is off.
	Off *time.Time `json:"off,omitempty"`
	// Found: what was found of it after the cutover, "on-again" or "not-shut-down"
	// (oldback.go). "": nothing had confirmed that it was off when the new VM started.
	Found string `json:"found,omitempty"`
}

// rowSource: the check's row for a source that was not known to be off when
// the new VM was started.
const rowSource = "source-off"

// srcUnsureRow puts that row into the check. m.mu held.
func (m *Manager) srcUnsureRow(j *Job, now time.Time) {
	u := j.SrcUnsure
	if u == nil || j.Check == nil {
		return
	}
	_, state, _, _ := j.offWords()
	switch {
	case j.sourceGone() && !u.On:
		j.Check.set(rowSource, rowUnknown, u.Text, now)
	case j.sourceGone():
		j.Check.set(rowSource, rowLook, u.Text, now)
	case u.Off != nil && u.later():
		was := ""
		if u.Found == foundOnAgain {
			was = ", and had been on again after the cutover"
		}
		j.Check.set(rowSource, rowChecked, "the source is off: known since "+u.Off.Format(checkTime)+was, now)
	case u.Found == foundOnAgain:
		j.Check.set(rowSource, rowLook, u.Text+". What is written on it is not on the new VM: shut it down, or go back to it", now)
	case u.Found == foundNotShut:
		j.Check.set(rowSource, rowLook, u.Text+". What is written on it is not on the new VM: try again, or shut it down on its own platform", now)
	case u.Off != nil:
		j.Check.set(rowSource, rowChecked, "the source is "+state+": known since "+u.Off.Format(checkTime)+", after the new VM was started", now)
	case u.On:
		j.Check.set(rowSource, rowLook, u.Text+". Look whether it still runs: what is written to it now is not on the new VM", now)
	default:
		j.Check.set(rowSource, rowUnknown, u.Text+", and nothing else says so. Look whether it still runs", now)
	}
}

// srcUnsureOver: the source of a new VM that was started without its word
// is off now, as who said. m.mu held.
func (m *Manager) srcUnsureOver(j *Job, who string, at time.Time) {
	u := j.SrcUnsure
	if u == nil || u.Off != nil {
		return
	}
	at = at.UTC()
	u.Off = &at
	_, state, _, _ := j.offWords()
	j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is "+state+" now: "+who+" said so after the new VM was started", nil)
	if j.Check != nil {
		m.srcUnsureRow(j, time.Now())
		m.checkJudge(j, time.Now())
	}
	m.save()
}

// ---------------------------------------------------------------------------
// The cutover that waits

// holdForSource records that the new VM waits because its source is not
// known to be off (why: SourceHold.Why). wait: how long the word was waited
// for. m.mu held.
func (m *Manager) holdForSource(j *Job, mode, why string, s srcSigns, wait time.Duration) {
	_, state, failed, byHand := j.offWords()
	src, w := m.Nodes[j.SourceNode], j.offWatch
	now := time.Now()
	h := &SourceHold{At: now.UTC(), Why: why, After: j.after(), SameNet: s.same, Final: finalFrom(j), CardsOff: m.canStartCardsOff(j)}
	if !j.srcToldAt.IsZero() {
		h.Lost = offOrderLost(j, src)
		h.Taken = src == nil || src.tookAt.After(j.srcToldAt) && !h.Lost
	}
	if h.Watched = w.useful(); h.Watched {
		h.Answers = w.ans
	}
	// The source can be told again: a reader always; an agent while it
	// still reports and was not told to remove itself.
	h.Again = mode == "reader" || agentInside(src) && now.Sub(src.LastSeen) < PollWait+10*time.Second && !agentRemovedBy(src, j) || h.Lost
	// An order the source never fetched is taken back: carried out in an
	// hour, it would take a source off that people went back to. It is
	// given again when the new VM is started (startByHand).
	untaken := j.srcOffAt.IsZero() && m.offOrderBack(j, src)
	if untaken {
		h.Again, h.Untaken = true, true
		j.CutSrc = "" // nothing was done to it
	}
	j.SourceHold = h
	m.holdServicesToo(j)
	seen := ""
	switch {
	case s.there != "":
		seen = ": " + s.there
	case s.same:
		seen = ", and before the switch its own card was on the new VM's network"
	}
	not := ". The new VM was not started, so that the two are not on the network with one address: "
	if s.apart && h.Services != nil {
		not = ". The new VM was not started, so that the two do not serve at once" + h.servicesBack() + ". So "
	}
	switch {
	case untaken:
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the order never reached the source: the hcimig on it did not fetch it (last heard "+clockAt(src.LastSeen)+"). The order is taken back, so that it is not carried out later"+not+"tell the source again when it reports, or "+byHand+"; it starts by itself when the source is off", nil)
	case why == "failed":
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, failed+" (see the line above)"+not+byHand+"; it starts by itself when the source is off, or start it here", nil)
	case why == "answers":
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source said that it goes off, but it is still on"+seen+not+"it starts by itself when the source stops answering; or "+byHand+", then start it here", nil)
	case h.Lost:
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the order went out to the source, and nothing says that it got there (last heard "+clockAt(src.LastSeen)+"): the way to it may have broken at that moment, and it works on"+not+"check the source ("+byHand+" if it is still on), then start the new VM", nil)
	case mode == "agent" && j.after() == "disconnect":
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source did not say that it disabled its network cards (the hcimig on it may be older than this choice)"+seen+not+"check that the source is off the network ("+byHand+" if not), then start the new VM", nil)
	case mode == "agent":
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, "the source did not say that it is off"+seen+not+"check the source ("+byHand+" if it is still on), then start the new VM", nil)
	default:
		j.logStep(trace.Warn, "power.source-off", trace.PhFail, fmt.Sprintf("the source's platform did not say within %s that the source is %s%s%sit starts by itself when the word comes; or check the source and start the new VM", wait.Round(time.Second), state, seen, not), nil)
	}
}

// finalFrom: from when on what the source writes is not on the new VM: its
// writes were let go again after the final copy, or its state was taken
// for it, or (not said) that copy ended. m.mu held.
func finalFrom(j *Job) *time.Time {
	if j.FinalLetGo != nil {
		return j.FinalLetGo
	}
	if j.FinalMoment != nil {
		return j.FinalMoment
	}
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && !j.Passes[n-1].Start.IsZero() {
		p := j.Passes[n-1]
		t := p.Start.Add(time.Duration(p.Seconds * float64(time.Second))).UTC()
		return &t
	}
	return nil
}

// offOrder: c tells j's source to go off.
func offOrder(j *Job, c *Command) bool {
	return c.Job == j.ID && (c.Cmd == "shutdown-source" || c.Cmd == "disconnect-source" || c.Cmd == "uninstall" && (c.Shutdown || c.Disconnect))
}

// offOrderWaits: the order to go off still waits for j's source to fetch
// it. m.mu held.
func offOrderWaits(j *Job, src *Node) bool {
	if src != nil && !src.tookAt.After(j.srcToldAt) {
		for i := range src.queue {
			if offOrder(j, &src.queue[i]) {
				return true
			}
		}
	}
	return false
}

// offOrderLost: the order to go off went out to j's source, and nothing says that it
// got there. An agent polls again as soon as it has an answer, and says which order it
// took last (orders.go): the way to it broke while its poll waited here. m.mu held.
func offOrderLost(j *Job, src *Node) bool {
	if src != nil {
		for i := range src.given {
			if offOrder(j, &src.given[i]) {
				return true
			}
		}
	}
	return false
}

// offOrderTaken: nothing says that j's source did not get the order to go off. m.mu
// held.
func offOrderTaken(j *Job, src *Node) bool {
	h := j.SourceHold
	return !offOrderWaits(j, src) && !offOrderLost(j, src) && (h == nil || !h.Untaken && !h.Lost)
}

// offOrderBack takes that order back, and reports whether there was one. One
// that was given to the source and may not have arrived is not given again;
// it may be carried out all the same, so it does not count as taken back.
// m.mu held.
func (m *Manager) offOrderBack(j *Job, src *Node) bool {
	without := func(q []Command) (left []Command) {
		for i := range q {
			if !offOrder(j, &q[i]) {
				left = append(left, q[i])
			}
		}
		return left
	}
	if src != nil {
		src.given = without(src.given)
	}
	if !offOrderWaits(j, src) {
		return false
	}
	src.queue = without(src.queue)
	if r := src.Removal; r != nil && r.Job == j.ID && (r.State == "removing" || r.State == "unreachable") {
		src.Removal = nil // it was not asked to remove itself after all
	}
	return true
}

// heldDetail: what the machine's line says while its new VM waits for its
// source. m.mu held.
func (m *Manager) heldDetail(j *Job) string {
	h := j.SourceHold
	if h.Why == holdServices {
		return m.servicesHoldText(j)
	}
	_, state, _, byHand := j.offWords()
	n := j.VMCardsOff
	runs := n != nil && n.Runs
	if h.TooLate != nil {
		what := "the source is " + state + " now, but it worked on for " + durWords(h.TooLate.Seconds, nil) + " after the final copy. What was written to it in that time is not on the new VM, so the new VM is not started by itself from that copy. "
		do := "Start the new VM if that is no loss"
		if runs {
			what = strings.Replace(what, "so the new VM is not started by itself from that copy", "so the new VM, which runs without its network, is not connected by itself", 1)
			do = "Connect its network if that is no loss"
		}
		return what + do + "; or start the source again and cut over again"
	}
	seen := ""
	if a := h.Answers; a != nil && h.QuietSince == nil {
		seen = " (" + a.words() + " at " + clockAt(a.At) + ")"
	}
	var when []string
	if h.Again {
		when = append(when, "the source's platform says that it is "+state)
	} else if h.Why != "answers" {
		when = append(when, "the agent on the source says that it is "+state)
	}
	if h.Watched {
		quiet := offGoneHeld
		if h.Why == "answers" {
			quiet = offGoneAfter
		}
		when = append(when, "its address has not answered for "+minutesWords(quiet))
	}
	auto := strings.Join(when, ", or when ")
	switch {
	case runs && n.Error != "":
		return "the new VM runs without its network: " + platformWord(m.driverName(j)) + " did not connect its network cards (" + clip(n.Error, 300) + "). Connect them here once more, or on the platform and then here"
	case runs:
		d := "the new VM runs without its network: the source is not confirmed " + state + seen + ", and the two must not be on the network together. Check the source (" + byHand + " if it is still on), then connect the network"
		if auto != "" {
			d += ". It is connected by itself when " + auto
		}
		return d
	}
	meet := ", and the two must not be on the network together"
	if j.NetApart != "" {
		meet = ", and the two must not be in use at once"
	}
	d := "the new VM is ready but was not started: the source is not confirmed " + state + seen + meet + h.servicesBack() + ". Check the source (" + byHand + " if it is still on), then start the new VM"
	if auto != "" {
		d += ". It starts by itself when " + auto
	}
	return d
}

// holdServicesToo notes on j's hold which services its source starts again, and
// when, unless it hears this manager before. m.mu held.
func (m *Manager) holdServicesToo(j *Job) {
	if m.svcUnconfirmed(j) {
		back := m.svcAloneAt(j)
		j.SourceHold.Services, j.SourceHold.ServicesBack = j.SrcSvcStopped, &back
	}
}

// servicesBack: what the agent of a source that is waited for does with the
// services it stopped, as the end of a sentence ("": it has confirmed that they
// stay stopped, or none are).
func (h *SourceHold) servicesBack() string {
	if h.ServicesBack == nil {
		return ""
	}
	return ": it starts the services again that were stopped for the final copy (" + strings.Join(h.Services, ", ") + ") at " + clockAt(*h.ServicesBack) + " unless it reaches this manager before"
}

func minutesWords(d time.Duration) string {
	if d < time.Minute {
		return d.String()
	}
	return fmt.Sprintf("%d minutes", int(d.Round(time.Minute)/time.Minute))
}

// heldLooked takes a look at the address of the source of a cutover that
// waits for it. m.mu held.
func (m *Manager) heldLooked(j *Job, w *offWatch) {
	h := j.SourceHold
	h.Answers = w.ans
	if w.misses == 0 {
		if w.ans != nil && h.TooLate != nil {
			h.TooLate, h.QuietSince = nil, nil
			j.logStep(trace.Info, "power.source-off", trace.PhSkip, "the source is on again: "+w.ans.words(), nil)
			j.Detail = m.heldDetail(j)
			m.save()
		} else if h.QuietSince != nil {
			h.QuietSince, h.StartsAt = nil, nil
			j.logStep(trace.Info, "power.source-off", trace.PhSkip, "the source's address answers again: "+w.ans.words()+". The cutover keeps waiting", nil)
			j.Detail = m.heldDetail(j)
			m.save()
		}
		return
	}
	if h.QuietSince == nil {
		q := w.quiet.UTC()
		h.QuietSince = &q
		msg := "the source's address " + w.addr + " has not answered since " + clockAt(q)
		if m.ownSilence(j, m.Nodes[j.SourceNode], w) {
			at := q.Add(offGoneHeld)
			if h.Why == "answers" {
				at = q.Add(offGoneAfter)
			}
			h.StartsAt = &at
			msg += ". When it stays so until " + clockAt(at) + ", the source is taken as off"
		} else {
			msg += ". The cutover keeps waiting: nothing else on that network reports to this manager, so it may be the way there that broke"
		}
		j.logStep(trace.Info, "power.source-off", trace.PhSkip, msg, trace.F{"addr": w.addr, "port": w.port})
		m.save()
	}
	gone := m.srcSignsOf(j, time.Now()).gone
	if gone.IsZero() || h.going || h.TooLate != nil || j.busy != "" {
		return
	}
	m.heldSourceGone(j, h.lastOn(), gone, fmt.Sprintf("its address %s has not answered since %s (%d looks)", w.addr, clockAt(gone), w.misses), 0)
}

// lastOn: when the source of a cutover that waits for it was last seen at
// work, as far as anything said so.
func (h *SourceHold) lastOn() time.Time {
	on := h.At
	if h.Answers != nil && h.Answers.At.After(on) {
		on = h.Answers.At
	}
	if h.SeenOn != nil && h.SeenOn.After(on) {
		on = *h.SeenOn
	}
	return on
}

// heldSourceGone: the source of a cutover that waited for it is off since
// off, as how says; on is when it was last seen at work. The cutover goes
// on by itself, unless the source worked on for too long after the final
// copy, or the services stopped for that copy ran again and the person who
// had the new VM started did not know it. in: it is off in that long. m.mu
// held.
func (m *Manager) heldSourceGone(j *Job, on, off time.Time, how string, in time.Duration) {
	h := j.SourceHold
	if h.going || h.TooLate != nil {
		return
	}
	_, state, _, _ := j.offWords()
	m.recordRanOn(j, off.UTC(), j.srcOffHeld)
	if h.Final != nil && !srcMeantOff(j) && (on.Sub(*h.Final) > heldAutoFor || !j.srcSvcTold && m.servicesRanBy(j, on) != "") {
		h.TooLate = &SrcTooLate{Off: off.UTC(), Seconds: on.Sub(*h.Final).Seconds()}
		j.Detail = m.heldDetail(j)
		j.logStep(trace.Warn, "power.source-off", trace.PhSkip, "the source is "+state+" now: "+how+". The cutover does not go on by itself: the source worked on for "+durWords(h.TooLate.Seconds, nil)+" after the final copy ("+clockAt(*h.Final)+"), and what was written to it in that time is not on the new VM. A person decides: start the new VM as it is, or start the source again and cut over again", trace.F{"final": h.Final, "seen_on": on.UTC(), "off": off.UTC()})
		m.save()
		return
	}
	h.going = true
	then := "is started"
	if n := j.VMCardsOff; n != nil && n.Runs {
		then = "gets its network"
	}
	when := ""
	if in > 0 {
		when = " then"
	}
	j.logStep(trace.Info, "power.source-off", trace.PhOK, "the source is "+state+": "+how+". The new VM that waited for this "+then+when, trace.F{"seen_on": on.UTC(), "off": off.UTC()})
	go m.startHeld(j.ID, in)
}

// SrcTooLate: the source of a cutover that waited for it went off, but had
// worked on for too long after the final copy (SourceHold.TooLate).
type SrcTooLate struct {
	Off     time.Time `json:"off"`
	Seconds float64   `json:"seconds"` // from the final copy to when it was last seen at work
}

// startHeld lets a cutover go on that waited for its source
// (Job.SourceHold), now that the source is off: the new VM is started, or
// its network cards are connected. A platform that does not answer just then
// is asked again. Not under m.mu.
func (m *Manager) startHeld(id string, after time.Duration) {
	time.Sleep(after)
	give, tries := time.Now().Add(heldStartFor), 0
	for !m.closedNow() {
		err := m.Action(id, "boot", "source-confirmed")
		if err == nil {
			return
		}
		if isBusy(err) && time.Now().Before(give) {
			time.Sleep(sourceOffPoll)
			continue
		}
		tries++
		m.mu.Lock()
		j := m.Jobs[id]
		if j == nil || j.State != "failed" || !heldForSource(j) && (j.SourceHold == nil || j.SourceHold.Why != holdServices) || !j.SourceHold.going {
			// It waits for something else now, and says so itself.
			m.mu.Unlock()
			m.logf("job %s: the new VM that waited for its source was not started: %v", id, err)
			return
		}
		last := tries >= heldStartTries
		if svc := j.SourceHold.Why == holdServices; svc && last {
			// It waits for a person now, and not for the source.
			j.SourceHold = nil
			m.startRefused(j, err)
			m.save()
		} else if !svc && (last || tries == 1) {
			again := fmt.Sprintf("It is tried again every %s, %d times", heldStartAgain, heldStartTries-1)
			if last {
				again = "Not tried again by itself: start it here, or on the platform"
				j.SourceHold.going = false
				j.Detail = "the source is off, but the new VM that waited for it could not be started: " + clip(trace.Redact(err.Error()), 400) + ". Start it here, or on the platform"
			}
			j.logStep(trace.Warn, "power.dest-on", trace.PhFail, "the source is off, but the new VM that waited for it could not be started: "+trace.Redact(err.Error())+". "+again, trace.F{"try": tries})
			m.save()
		}
		m.mu.Unlock()
		if last {
			return
		}
		time.Sleep(heldStartAgain)
	}
}

// heldAfterRestart: the manager was stopped while a cutover waited for its
// source to go off, the new VM switched to its own disk and not started: it
// goes on waiting, and the new VM starts when the source is off. Called
// while the state is loaded.
func (m *Manager) heldAfterRestart(j *Job) bool {
	if j.SrcWaitSince == nil || startUnknown(j) || j.State != "failed" {
		return false
	}
	// Told again is offered to an agent too: the order may have been lost
	// with this manager's memory (one that removed itself does not report).
	j.SourceHold = &SourceHold{At: *j.SrcWaitSince, Why: "silent", After: j.after(), Again: true, SameNet: j.AddrSrcSeen && j.NetApart == "", Final: finalFrom(j), Watched: j.AnswerBefore != nil && j.AnswerBefore.Port != 0}
	j.SrcWaitSince = nil
	m.holdServicesToo(j)
	j.Detail, j.FailedStep = m.heldDetail(j), "power.source-off"
	j.logf("the manager restarted while the cutover waited for its source to go off: it goes on waiting, and the new VM starts by itself when the source is off")
	return true
}

// ---------------------------------------------------------------------------
// The new VM with its network cards disconnected

// cardSwitcher is j's destination when hcimig can disconnect the network
// cards of the new VM and connect them again. Not for a VM made on HCI and
// handed to SCP: its cards are SCP's from then on. m.mu held.
func (m *Manager) cardSwitcher(j *Job) dest.CardSwitcher {
	if j.Target != nil && j.Target.Pool != "" && m.driverName(j) != "scp" {
		return nil
	}
	drv, err := m.driverFor(j)
	if err != nil || drv.Manual() {
		return nil
	}
	sw, _ := drv.(dest.CardSwitcher)
	return sw
}

// canStartCardsOff: a person may start the new VM of a cutover that waits
// for its source with its network cards disconnected. Not a domain
// controller, whose directory would go on by itself beside the one that
// still works; and not where the customer's own hook decides about the
// start. m.mu held.
func (m *Manager) canStartCardsOff(j *Job) bool {
	if h, _, _ := m.hookFor(j, hookStart); h != nil {
		return false
	}
	return j.VMCardsOff == nil && m.cardSwitcher(j) != nil && m.starterFor(j) != nil && !hasRole(j, m.Nodes[j.SourceNode], inventory.RoleDC)
}

// startCardsOff starts the new VM of a cutover that waits for its source
// with its network cards disconnected: its system comes up and reaches
// nobody, and the cards are connected when the source is off. m.mu held;
// released during the platform calls.
func (m *Manager) startCardsOff(j *Job) error {
	if !m.canStartCardsOff(j) {
		return errors.New("hcimig cannot start this new VM without its network: start it when the source is off")
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	m.traceDriver(drv, j)
	sw, st := drv.(dest.CardSwitcher), drv.(dest.Starter)
	j.VMCardsOff = &VMCardsOff{At: time.Now().UTC()}
	m.save()
	err = m.platform(j, "starting the new VM with its network cards disconnected", func() error {
		// On disk before the cards go: a manager that is stopped in
		// between still knows that they are to be connected again.
		if err := m.orderCardsOff(); err != nil {
			m.locked(func() { j.VMCardsOff = nil })
			return err
		}
		cards, err := sw.SetCards(j.VM, false, nil)
		if err == nil {
			m.locked(func() { j.VMCardsOff.Cards = cards })
			if err = m.orderStart(j); err == nil {
				err = st.Start(j.VM)
			}
		}
		if err == nil {
			return nil
		}
		if _, berr := sw.SetCards(j.VM, true, cards); berr != nil {
			return fmt.Errorf("%v; its network cards stayed disconnected (%v) and are connected when it is started", err, berr)
		}
		m.locked(func() { j.VMCardsOff = nil })
		return err
	})
	j.StartOrdered = nil
	if err != nil {
		j.logStep(trace.Warn, "power.dest-on", trace.PhFail, "the new VM could not be started with its network cards disconnected: "+err.Error()+". It stays off; the cutover keeps waiting for its source", nil)
		m.save()
		return fmt.Errorf("the new VM could not be started without its network: %v", err)
	}
	n := j.VMCardsOff
	n.Runs = true
	if h := j.SourceHold; h != nil {
		h.CardsOff = false
	}
	j.Detail = m.heldDetail(j)
	j.logStep(trace.Info, "power.dest-on", trace.PhOK, "a person started the new VM with its network cards disconnected ("+orText(strings.Join(n.Cards, ", "), "none was connected")+"): its system comes up and reaches nobody. The cards are connected when the source is off. What needs the network while a system starts (a service under a domain account, a mounted share) may have to be started again then", trace.F{"cards": n.Cards})
	m.save()
	return nil
}

// cardsBack connects the network cards that hcimig had disconnected before
// the new VM is restarted from the boot image, which reports to the manager
// over the network. It is switched off first: its own system is not to
// appear on the network. Called inside a platform call (m.mu not held).
func (m *Manager) cardsBack(j *Job, drv dest.Driver) error {
	n := j.VMCardsOff
	sw, ok := drv.(dest.CardSwitcher)
	stop, can := drv.(dest.Stopper)
	if n == nil || !ok || !can {
		return nil
	}
	if err := stop.Stop(j.VM); err != nil {
		return fmt.Errorf("powering off: %v", err)
	}
	if _, err := sw.SetCards(j.VM, true, n.Cards); err != nil {
		return fmt.Errorf("connecting its network cards again: %v (the VM is powered off: try again)", err)
	}
	return nil
}

// startedNoNet begins Job.StartedAnyway for a new VM that a person started
// without its network while its cutover waited, and that got it so much
// later.
const startedNoNet = "no-net:"

// orderCardsOff waits until what was decided is on disk. Not under m.mu.
func (m *Manager) orderCardsOff() error {
	return m.Flush()
}

// offAgain tells the source again to go off while the new VM runs with its
// network cards disconnected: the cutover keeps waiting, and the cards are
// connected when the source is off. A person's order: they know how old the
// final copy is by now (heldAutoFor does not ask again). m.mu held.
func (m *Manager) offAgain(j *Job, src *Node) error {
	h := j.SourceHold
	told := m.sourceOff(j, src)
	h.Why, h.Taken, h.Untaken, h.Lost, h.TooLate, h.QuietSince, h.StartsAt, h.Final = "silent", false, false, false, nil, nil, nil, nil
	j.Detail = m.heldDetail(j)
	m.save()
	if !told {
		return errors.New("the source could not be told again: check it yourself, then connect the new VM's network")
	}
	return nil
}

// connectNew connects the network cards of the new VM that hcimig had
// disconnected, and ends its cutover when that still waited (the new VM is
// then also started, if it does not run). A platform that refuses it on a
// VM that runs is asked once more; hcimig does not switch a system off for
// it. m.mu held; released during the platform calls.
func (m *Manager) connectNew(j *Job) error {
	n := j.VMCardsOff
	if n == nil || j.VM == nil {
		return errors.New("hcimig did not disconnect the network cards of this new VM")
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return err
	}
	sw, ok := drv.(dest.CardSwitcher)
	st := m.starterFor(j)
	if !ok || st == nil {
		return errors.New("hcimig cannot connect network cards on this destination: connect them on the platform")
	}
	m.traceDriver(drv, j)
	waited := j.State != "done"
	err = m.platform(j, "connecting the new VM's network cards", func() error {
		m.strangerLook(j, true)
		_, err := sw.SetCards(j.VM, true, n.Cards)
		if err != nil {
			time.Sleep(cardsAgain)
			_, err = sw.SetCards(j.VM, true, n.Cards)
		}
		if err != nil || !waited {
			return err
		}
		if err := m.orderStart(j); err != nil {
			return err
		}
		return st.Start(j.VM) // nothing to do for one that runs
	})
	if err != nil {
		j.StartOrdered = nil
		n.Error = clip(trace.Redact(err.Error()), 500)
		j.logStep(trace.Warn, "power.dest-net", trace.PhFail, "the network cards of the new VM could not be connected: "+err.Error()+". If the platform refuses it while the VM runs, shut the new VM down and choose this again: hcimig then connects them and starts it", nil)
		if j.SourceHold != nil {
			j.Detail = m.heldDetail(j)
		}
		m.save()
		return fmt.Errorf("the network cards of the new VM could not be connected: %v", err)
	}
	j.VMCardsOff = nil
	without := time.Since(n.At).Round(time.Second)
	if n.Runs {
		j.logStep(trace.Info, "power.dest-net", trace.PhOK, fmt.Sprintf("the network cards of the new VM are connected (%s), %s after it was started without them", orText(strings.Join(n.Cards, ", "), "all"), without), trace.F{"cards": n.Cards})
	}
	if waited && n.Runs {
		j.StartedAnyway = startedNoNet + without.String()
	}
	if !waited {
		m.looksAnew(j)
		if c := j.Check; c != nil && c.Waits == "" {
			if c.Waits = m.unseenWaits(j); c.Waits != "" { // from now on it can be seen
				m.checkReopen(j)
			}
		}
		m.checkRow(j, rowAddr, rowDone, "its network cards, left disconnected at the start, were connected at "+time.Now().UTC().Format(checkTime))
		m.save()
		return nil
	}
	m.cutoverDone(j, drv, true)
	return nil
}
