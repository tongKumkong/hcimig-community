package manager

// The check after a cutover: what fills Job.Check (aftercheck.go).
//
// "Done" used to mean only that the platform took the order to start the
// new VM. From the start of the new VM on, the manager gathers what it
// can know about it and says honestly which of that was looked at:
//
//	started  the platform took the order (done); a platform that says the
//	         VM runs makes it checked, one that says it does not: look
//	up       the platform's guest tools answer from inside the VM, or the
//	         new system itself reported at its first start, or it accepts
//	         a connection on its address
//	answers  a few TCP connects from the manager to the machine's main
//	         address, compared with one look before the cutover: what
//	         accepted then has to accept again (answerports.go)
//	websites the front page of each web site, asked for by its name before
//	         and after, where the source's agent knows them (websites.go)
//	cards    what the adaptation scheduled, what the first start said of
//	         it, the addresses the new system reports
//	disks    what the adaptation set; nothing looks inside afterwards
//
// The machine's state is the worst of its rows: "look" when a row found
// something wrong, "checked" when something said the system is up and no
// row is wrong, "pending" until then. Pending is not a failure and never
// turns into one by time alone: after a wait (adaptive, Settings can fix
// it) a person is told once that nothing has said the system is up.
//
// hcimig NEVER disconnects, stops or changes the new VM because of this
// check, and never touches the source because of it. It tells a person
// (the machine's page, Today, a notification), and holds the planned
// cutovers that are left in the machine's wave. Going back is a person's
// action (goback.go). It is the same for one machine alone as for one in
// a wave or an application group.
//
// At thousands of machines: only machines whose check is open are visited
// by the tick (checkOpen), a look is a handful of connects, at most
// answerParallel looks run at once, and a machine is looked at
// len(answerAt) times at most.

import (
	"fmt"
	"math/rand"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// First guesses, none measured at a real site yet. checkTellFirst is used
// until this manager has seen three new VMs of a destination come up;
// Settings (check_tell_minutes) fixes the wait instead.
var (
	checkTellFirst = 20 * time.Minute // as long as the guest tools are waited for before the job says what to look at
	checkTellMin   = 10 * time.Minute
	checkTellMax   = 2 * time.Hour
	checkStopAfter = 24 * time.Hour  // then the tick no longer visits the machine; its state stays
	checkOffAgain  = 5 * time.Minute // between two questions to a platform that said that the new VM is off
	// answerAt: how long after the new VM's start each look at its address
	// is made. The last one decides when none was answered.
	answerAt       = []time.Duration{90 * time.Second, 3 * time.Minute, 6 * time.Minute, 10 * time.Minute, 15 * time.Minute, 25 * time.Minute}
	answerTimeout  = 3 * time.Second
	answerParallel = 8
	answerSem      = make(chan struct{}, answerParallel)
	// answerDial makes one connect. Tests replace it.
	answerDial = func(addr string, port int, timeout time.Duration) error {
		c, err := net.DialTimeout("tcp", net.JoinHostPort(addr, strconv.Itoa(port)), timeout)
		if err == nil {
			c.Close()
		}
		return err
	}
)

const checkTime = "2006-01-02 15:04 UTC"

// The ports of a look: what such a system usually listens on. A handful,
// never a range.
var (
	answerPortsWindows = []int{3389, 445, 135, 5985, 443, 80}
	answerPortsOther   = []int{22, 443, 80, 3389, 445}
)

// AnswerLook is one look at an address: Job.AnswerBefore is the one made
// when the cutover started, while the source still had the address.
type AnswerLook struct {
	Addr string    `json:"addr"`
	Port int       `json:"port,omitempty"` // the port that accepted or refused
	How  string    `json:"how"`            // accepted | refused | none
	At   time.Time `json:"at"`
	// Open: every port that accepted, where all were asked.
	Open []AnswerPort `json:"open,omitempty"`
	// Any: a port that nothing uses accepted too. Refused: one or more
	// refused. (Job.AnswerBetween.)
	Any     bool `json:"any,omitempty"`
	Refused bool `json:"refused,omitempty"`
}

func (a *AnswerLook) words() string {
	switch {
	case a.How == "accepted" && len(a.Open) > 0:
		if len(a.Open) == 1 {
			return fmt.Sprintf("%s accepted a connection on %s", a.Addr, portWords(a.Open))
		}
		return fmt.Sprintf("%s accepted connections on %s", a.Addr, portWords(a.Open))
	case a.How == "accepted":
		return fmt.Sprintf("%s accepted a connection on port %d", a.Addr, a.Port)
	case a.How == "refused":
		return fmt.Sprintf("%s refused a connection on port %d", a.Addr, a.Port)
	}
	return a.Addr + " did not answer"
}

// mainAddr: the address a look goes to. The first IPv4 address that is
// not loopback or link-local, else the first such IPv6 address.
func mainAddr(addrs []string) string {
	v6 := ""
	for _, a := range addrs {
		if i := strings.IndexByte(a, '/'); i > 0 {
			a = a[:i]
		}
		ip := net.ParseIP(strings.TrimSpace(a))
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			continue
		}
		if ip.To4() != nil {
			return ip.String()
		}
		if v6 == "" {
			v6 = ip.String()
		}
	}
	return v6
}

// lookAddrs: where the look before the cutover asks, until one answers: the source's main address, and the one from which its agent speaks with this
// manager. That one is in use and in reach. The others of a server may be neither: a card
// for backups, one without a cable. (No IPv6 address: Windows speaks from one that it
// changes every day.) One that it shares with another server may be that one's later.
func lookAddrs(j *Job, n *Node) (out []string) {
	ips := notShared(j, nodeIPs(n))
	if a := mainAddr(ips); a != "" {
		out = append(out, a)
		if r := mainAddr([]string{hostOf(n.Remote)}); r != a && strings.Contains(r, ".") && contains(ips, r) {
			out = append(out, r)
		}
	}
	return out
}

// lookAddr: the one of the source's addresses ips that the later looks go to: where it
// answered before the cutover, else the main one.
func (j *Job) lookAddr(ips []string) string {
	if b := j.AnswerBefore; b != nil && b.How != "none" && contains(ips, b.Addr) {
		return b.Addr
	}
	return mainAddr(ips)
}

// newAddrOf: of the addresses rep that the new system reported, the one that took the place
// of the source's: one that the source did not have, where there is one. A second address of
// the same card may have come along, one that nobody here reaches (the lab, 2026-12-26: a fixed
// one beside that from DHCP; the look went there for an hour, while the new VM answered at the other).
func newAddrOf(rep, was []string) string {
	had := map[netip.Addr]bool{}
	for _, a := range addrsOf(was) {
		had[a] = true
	}
	var fresh []string
	for _, a := range addrsOf(rep) {
		if !had[a] {
			fresh = append(fresh, a.String())
		}
	}
	if a := mainAddr(fresh); a != "" {
		return a
	}
	return mainAddr(rep)
}

// otherAddrs: what else the new system itself named beside addr and the source did not have.
// A machine can have cards in networks that this manager does not reach, and the address
// that was chosen for it, or that comes first, may be in one of them (the lab, 2026-12-27:
// "no answer" for an hour, while the new VM answered at its other card). m.mu held.
func (m *Manager) otherAddrs(j *Job, addr string) (out []string) {
	rep := guestAddrs(j)
	if !contains(rep, addr) {
		return nil // it is not on the machine: that is what there is to say
	}
	had := map[netip.Addr]bool{}
	for _, a := range addrsOf(append(m.cutIPs(j), addr)) {
		had[a] = true
	}
	for _, a := range addrsOf(rep) {
		if s := a.String(); !had[a] && a.Is4() && mainAddr([]string{s}) == s && len(out) < 3 {
			had[a] = true
			out = append(out, s)
		}
	}
	return out
}

// guestAddrs: the addresses the new system itself reported.
func guestAddrs(j *Job) []string {
	var out []string
	for _, a := range j.VMAddrs {
		if a.From != "guest" {
			continue
		}
		for _, s := range a.Addrs {
			if i := strings.IndexByte(s, '/'); i > 0 {
				s = s[:i]
			}
			out = append(out, s)
		}
	}
	return out
}

// answerMode: "on" or "off", with the words for where it was switched
// off. A machine's own setting (answer_look) wins. m.mu held.
func (m *Manager) answerMode(j *Job) (mode, where string) {
	switch j.Params["answer_look"] {
	case "off":
		return "off", "this look is switched off for this machine"
	case "on":
		return "on", ""
	}
	if m.Options.NoAnswerLook {
		return "off", "this look is switched off in Settings"
	}
	return "on", ""
}

func (m *Manager) answerPorts(j *Job) []int {
	s := ""
	if n := m.Nodes[j.SourceNode]; n != nil && n.Machine != nil {
		s = strings.ToLower(n.Machine.Platform + " " + n.Machine.OS)
	}
	if j.Spec != nil {
		s += " " + strings.ToLower(j.Spec.OS)
	}
	if strings.Contains(s, "win") {
		return answerPortsWindows
	}
	return answerPortsOther
}

// answerBeforeStart makes the one look before the cutover, while the
// source still has its address: what the look after the start is compared
// with. Called when a cutover starts. What ends the source's service waits for
// it (lookfirst.go); when no slot gets free in time there is no look before,
// and the look after can then only say "answers" or "not known". m.mu held.
func (m *Manager) answerBeforeStart(j *Job) {
	m.lookBefore(j)
	j.lookFirst = nil
	if mode, _ := m.answerMode(j); mode == "off" {
		j.AnswerBefore, j.WebLook = nil, nil
		return
	}
	addrs := lookAddrs(j, m.Nodes[j.SourceNode])
	if len(addrs) == 0 || m.onImage(j) || wanSite(m.Nodes[j.SourceNode]) != "" {
		// The hcimig image answers there, not the machine's own system; or it is an
		// address of another site, which another machine can have here.
		j.AnswerBefore, j.WebLook = nil, nil
		return
	}
	if b := j.AnswerBefore; b != nil && contains(addrs, b.Addr) && (j.SrcOffFirst || j.SrcNetOffFirst || time.Since(b.At) < 10*time.Minute) {
		return // a second try of the same cutover, or the source is off since the try before
	}
	j.AnswerBefore, j.WebLook = nil, nil
	ports, usual := m.portsBefore(j)
	id, udp, others := j.ID, j.ServesUDP, m.takers(m.Nodes[j.SourceNode])
	sites, stops := webSitesOf(m.Nodes[j.SourceNode]), len(stopServices(j)) > 0
	first := &lookFirst{}
	j.lookFirst = first
	go func() {
		defer m.lookedFirst(id, first)
		most := time.NewTimer(lookFirstMost)
		defer most.Stop()
		select {
		case beforeSem <- struct{}{}:
		case <-most.C:
			return
		}
		// In the same moment: once it is off, those that stand in for it have what it alone
		// has now.
		theirs := make(chan []taker, 1)
		go func() { theirs <- openBefore(others, ports, usual) }()
		res, said := lookBoth(addrs, ports)
		var answered []AnswerPort
		if udp != nil {
			answered = askUDP(res.Addr, askable(udp.Before))
		}
		select {
		case l := <-theirs:
			alone(res.Open, l)
		case <-time.After(answerTimeout):
		}
		<-beforeSem
		if m.lookedBefore(id, first, &res, said, udp, answered) {
			asked := make(chan struct{})
			go func() {
				defer close(asked)
				m.webBefore(id, &res, sites, stops)
			}()
			select {
			case <-asked:
			case <-most.C: // slow sites: what is not known by now is asked as long as it lasts
			}
		}
	}()
}

// lookedBefore keeps the look before the cutover of a job, with the UDP ports that
// answered at it; false when it comes too late, or its cutover was refused.
func (m *Manager) lookedBefore(id string, first *lookFirst, res *AnswerLook, said string, udp *ServesUDP, answered []AnswerPort) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || j.State == "done" || j.AnswerBefore != nil || j.lookFirst != first {
		return false
	}
	j.AnswerBefore = res
	if udp != nil {
		udp.Answered = answered
	}
	j.logStep(trace.Info, "check.before", trace.PhOK, "before the cutover, from the manager: "+said+". The same look is made after the new VM is started, and the two are compared",
		trace.F{"addr": res.Addr, "port": res.Port, "how": res.How})
	m.save()
	return true
}

// answerTarget: where the look after the start goes, or why there is
// none. m.mu held.
func (m *Manager) answerTarget(j *Job) (addr, why string) {
	addr, why, _ = m.answerTargetFrom(j)
	return addr, why
}

// copiedAddrs: the IPv4 addresses the adaptation of the final copy found
// set in the copied system's own network settings ("RESULT addrs=", the
// same the address look before the start looked for). A source read
// through its platform reports none of its own (lab, 2026-12-11, Hyper-V:
// "hcimig knows no address" although the copy named 192.168.77.20 and
// 10.0.5.245).
func copiedAddrs(j *Job) (out []string) {
	for _, it := range addrlook.ItemsOf(nil, finalLog(j)) {
		out = append(out, it.IP)
	}
	return out
}

// finalLog: what the adaptation of j's last final copy said.
func finalLog(j *Job) string {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.Final && p.Finalize != "" {
			return p.Finalize
		}
	}
	return ""
}

// onImage: j's machine was started from the hcimig image and is read there.
// The addresses it reports are the image's (from DHCP, or typed at its
// console), not the machine's: its own are in the settings of the copied
// system (copiedAddrs). m.mu held.
func (m *Manager) onImage(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return src != nil && src.Machine != nil && src.Machine.BootImage
}

// srcCardAddrs: the addresses of the source's cards as its own system has them,
// card by card, for the report and the hand-off: as when the cutover started,
// else now. Of a machine started from the hcimig image those set in the copied
// system: its card's when it has one; with more cards they are rest, because
// which card has which is not known. m.mu held.
func (m *Manager) srcCardAddrs(j *Job, mc *inventory.Machine) (cards [][]string, rest []string) {
	for i, c := range mc.NICs {
		as := c.Addrs
		if i < len(j.SrcAddrsCut) {
			as = j.SrcAddrsCut[i]
		}
		cards = append(cards, append([]string(nil), as...))
	}
	if !m.onImage(j) {
		return cards, nil
	}
	rest = copiedAddrs(j)
	for i := range cards {
		cards[i] = nil
	}
	if len(cards) == 1 {
		return [][]string{rest}, nil
	}
	return cards, rest
}

// imageAddr: addr is the hcimig image's on the old machine and not one of the
// copied system's: the adaptation has read that system's settings, and it is
// not among them. m.mu held.
func (m *Manager) imageAddr(j *Job, addr string) bool {
	return m.onImage(j) && strings.Contains(finalLog(j), "RESULT os=") && !contains(copiedAddrs(j), addr)
}

// givenIP: the platform hands the new VM this address itself (a fixed IP
// chosen for one of its cards, SCP).
func givenIP(j *Job, addr string) bool {
	if j.Target == nil {
		return false
	}
	for _, c := range j.Target.Cards {
		if c.IP == addr {
			return true
		}
	}
	return false
}

// leaseWord: how the DHCP server that gave the source addr will know the new
// VM (addrlook.LeaseCard, LeaseSame, LeaseID). "": addr is not known to be from
// DHCP, or the new VM holds it whatever the server thinks. m.mu held.
func (m *Manager) leaseWord(j *Job, addr string) string {
	if j.KeepMAC || givenIP(j, addr) {
		return ""
	}
	return addrlook.LeaseOf(finalLog(j), addr)
}

// leaseEnds: the source has addr from DHCP (the adaptation read the copied
// system's settings: a Windows without a fixed address on this card, or this
// address of a Linux), or addr is only the hcimig image's; the new VM's card has a
// MAC address of its own, and the platform does not hand it addr: the new VM will
// not hold the address the source reported. m.mu held.
func (m *Manager) leaseEnds(j *Job, addr string) bool {
	return (onlyDHCP(j) || m.leasedCard(j, addr) || m.imageAddr(j, addr)) && !j.KeepMAC && !givenIP(j, addr) || m.leaseWord(j, addr) == addrlook.LeaseCard
}

// leasedCard: the copied Windows has fixed addresses, and addr is none of them: another
// card of the source has it from DHCP. The adaptation names the fixed ones only, and the
// new VM of such a server was held for the address of its second card, which it would not
// have been given (the lab, 27 December). m.mu held.
func (m *Manager) leasedCard(j *Job, addr string) bool {
	what, rest := lastNetwork(j)
	src := m.Nodes[j.SourceNode]
	if what != "scheduled" || addr == "" || contains(scheduledAddrs(rest), addr) || src == nil || src.Machine == nil {
		return false
	}
	for _, c := range jobMachine(j, src.Machine).NICs {
		if c.DHCP == addr {
			return true
		}
	}
	return false
}

// answerTargetFrom is answerTarget, and says whether the address is one
// set in the copied system's settings (the source reported none).
func (m *Manager) answerTargetFrom(j *Job) (addr, why string, fromCopy bool) {
	addr, why, fromCopy = m.answerAddr(j)
	if addr == "" {
		return addr, why, fromCopy
	}
	if j.VMCardsOff != nil {
		return "", "the network cards of the new VM are disconnected: an answer would come from another machine", false
	}
	if why = j.othersAnswer(addr); why != "" {
		return "", why, false
	}
	if u := j.SrcUnsure; u != nil && u.Found == foundOnAgain && u.Off == nil && contains(m.cutIPs(j), addr) {
		return "", "the source is on again, with the IP address " + addr + ": an answer would not say which of the two machines gave it", false
	}
	return addr, "", fromCopy
}

// whileOn hands on to f what a look says that comes after the six. It speaks for the new VM only
// while that runs: its source may have been started again by then, on its own platform and without
// a word to hcimig, and answers at the same address. Of one that is not known to run nothing is
// taken, and the next look asks again. m.mu held, by f too.
func (m *Manager) whileOn(j *Job, f func(j *Job)) {
	if j.checkAsking {
		return
	}
	if !m.askPower(j, "", func(j *Job, said string, err error) {
		if err == nil && said == "running" {
			f(j)
		}
	}) {
		f(j) // nobody can say it
	}
}

// wanSite: the other site a node reports from, by its public address; "" for one
// that is in reach of this manager. Private addresses there can be another
// machine's here.
func wanSite(n *Node) string {
	if n == nil || !n.WAN {
		return ""
	}
	return hostOf(n.Remote)
}

// answerAddr: the address at which the new VM should answer, or why hcimig does
// not know one. Whether an answer there would be its own is answerTargetFrom's
// question. m.mu held.
func (m *Manager) answerAddr(j *Job) (addr, why string, fromCopy bool) {
	if mode, where := m.answerMode(j); mode == "off" {
		return "", where, false
	}
	src := m.Nodes[j.SourceNode]
	// The address the source had when the cutover started: a person may
	// have given the source another one while the cutover waited (lab,
	// 2026-12-10: moved to .242 during the hold; the look then went there).
	srcAddr := j.lookAddr(m.cutIPs(j))
	rep := guestAddrs(j)
	if n := m.newFor(j, srcAddr); n != "" && (len(rep) == 0 || contains(rep, n)) {
		return n, "", false // the one that was chosen for the new VM
	}
	if a := m.tenantAddr(j); a != "" && (len(rep) == 0 || contains(rep, a)) {
		return a, "", false
	}
	if len(rep) > 0 && (srcAddr == "" || !contains(rep, srcAddr)) {
		if a := newAddrOf(rep, m.cutIPs(j)); a != "" {
			return a, "", false
		}
	}
	if srcAddr == "" {
		srcAddr = mainAddr(copiedAddrs(j))
		fromCopy = srcAddr != ""
	}
	if srcAddr == "" {
		return "", "hcimig knows no IP address of this machine: neither the source nor the copied system's settings name one, and the new system has not reported yet", false
	}
	if len(rep) == 0 && m.leaseEnds(j, srcAddr) {
		// New card, new lease: the source's old address may already be
		// another machine's (the lab, 2026-12-15: it was, and its answer
		// was taken for the new VM's).
		return "", "the source had " + srcAddr + " from DHCP, and the new VM's card, which has a MAC address of its own, gets another one: hcimig knows it when the new system reports it", false
	}
	// (A reader that was ended with its migration, or an agent that was
	// removed, says nothing of the source any more: it was left on the network,
	// and the new VM can be started long after its cutover.)
	if (len(rep) == 0 || contains(rep, srcAddr)) && j.after() == "keep" && src != nil && src.Machine != nil && !src.Machine.BootImage && (src.online() || src.Rest != nil || src.removed()) {
		return "", "the source was left on the network with the IP address " + srcAddr + ": an answer would not say which of the two machines gave it", false
	}
	return srcAddr, "", fromCopy
}

// tenantAddr: the address that the first card of the new VM has from its subnet in an SCP
// tenant, chosen or given out by SCP; "" for none. The platform's tools set it inside the
// new system, also where the adaptation could not write it into the copy (the lab, 27
// December: a Linux with two cards tied into one). m.mu held.
func (m *Manager) tenantAddr(j *Job) string {
	for _, c := range m.chosenAddrs(j) {
		if c != nil && c.tenant && c.ip != "" {
			return c.ip
		}
	}
	for i, a := range j.VMAddrs {
		if a.From == "platform" && j.inTenant(i) && len(a.Addrs) > 0 {
			return inventory.PlainAddr(a.Addrs[0])
		}
	}
	return ""
}

// worst: the machine's state from its rows, and the sentence that goes
// with it. What the other machines wait for comes before what they do not
// wait for (wayRows), and of each the old machine comes first: while it runs, the
// new VM does not get an address that both have, and what it takes is missing on
// the new VM.
func (c *AfterCheck) worst() (state, why string) {
	var first, way *CheckRow
	for i := range c.Rows {
		switch r := &c.Rows[i]; {
		case r.State != rowLook || c.settled(r.Key):
		case !wayRows[r.Key]:
			if first == nil || r.Key == rowSource {
				first = r
			}
		case way == nil || r.Key == rowOldWorks:
			way = r
		}
	}
	if first != nil {
		return checkLook, first.Text
	}
	if way != nil {
		return checkLook, way.Text
	}
	if c.Person != nil {
		return checkOK, ""
	}
	up := c.row(rowUp)
	if up != nil && up.State == rowChecked {
		if w := c.waits(); w != "" {
			return checkPending, w
		}
		return checkOK, ""
	}
	if c.LeftOff {
		return checkOff, leftOffToo
	}
	if up != nil {
		return checkPending, up.Text
	}
	return checkPending, "nothing has said yet that its system is up"
}

// notAsked ends what the row on the start says until the platform, or the new system itself,
// has said that the VM runs.
const notAsked = ". It was not asked yet whether the VM runs"

var checkRowOrder = map[string]int{rowStarted: 0, rowUp: 1, rowAnswers: 2, rowWebsites: 2, rowServes: 2, rowUsers: 2, rowCalls: 2, rowCards: 3, rowDisks: 4, rowAdded: 4, rowClock: 5, rowDesk: 5, rowActivation: 5, rowKernels: 5, rowOwn: 5, rowAddr: 5, rowSource: 6, rowOldWorks: 6, rowServices: 6, rowHook: 7, rowLive: 8, rowFromCopy: 8, rowMoment: 9, rowUnwritten: 10, rowReport: 11}

// itRuns: the row on the start of a new VM that was found off, was not found, or was left to
// somebody to start, and whose system is up now, whoever started it.
const itRuns = "the new VM runs: its system is up"

// set puts a row in its place and reports whether anything changed.
func (c *AfterCheck) set(key, state, text string, now time.Time) bool {
	changed := false
	if r := c.row(rowStarted); key == rowUp && state == rowChecked && r != nil { // it would not be up
		r.Text = strings.TrimSuffix(r.Text, notAsked)
		if r.State == rowLook || r.State == rowUnknown {
			changed = c.set(rowStarted, rowChecked, itRuns, now)
		}
	}
	if r := c.row(key); r != nil {
		if r.State == state && r.Text == text {
			return changed
		}
		if r.State == rowLook && state != rowLook {
			c.Settled = withoutMark(c.Settled, key)
		}
		r.State, r.Text, r.At = state, text, now
		return true
	}
	c.Rows = append(c.Rows, CheckRow{Key: key, State: state, Text: text, At: now})
	sort.SliceStable(c.Rows, func(a, b int) bool { return checkRowOrder[c.Rows[a].Key] < checkRowOrder[c.Rows[b].Key] })
	return true
}

// answerOpen: looks at the machine's address are still to be made.
func (c *AfterCheck) answerOpen() bool {
	return c.row(rowAnswers) != nil && c.Looks < len(answerAt)
}

// checkRow records what one row is now, and judges the machine again.
// m.mu held.
func (m *Manager) checkRow(j *Job, key, state, text string) {
	c := j.Check
	if c == nil {
		return
	}
	now := time.Now()
	if !c.set(key, state, text, now) {
		return
	}
	m.checkJudge(j, now)
}

// checkJudge sets the machine's state from its rows and does what a
// change of it calls for: the record, the telling, the wave's hold.
// m.mu held.
func (m *Manager) checkJudge(j *Job, now time.Time) {
	c := j.Check
	m.verdictWanted(j) // the report's statements may say more (verdict.go)
	st, why := c.worst()
	was, wasWhy := c.State, c.Why
	c.setWhy(why)
	if st == was && (st != checkLook || why == wasWhy) {
		if st == checkLook {
			m.waveHoldBy(j) // another row may be new, or in order by now
		}
		m.save()
		return
	}
	c.State, c.At = st, now
	c.tellAgain()
	vm := "the new VM"
	if j.VM != nil && j.VM.Name != "" {
		vm = fmt.Sprintf("the new VM %q", j.VM.Name)
	}
	switch st {
	case checkLook:
		r := c.row(rowSource)
		old := j.SrcUnsure.later() && r != nil && r.Text == why // the old machine, long after: the new VM is not in question
		if !old {
			j.logStep(trace.Warn, "check.state", trace.PhFail, "look at "+vm+": the check after the cutover found: "+strings.TrimSuffix(why, ".")+
				". hcimig changes nothing by itself, neither on the new VM nor on the source. Look at the new VM's console; if the migration must be undone, choose Go back on the machine's page",
				trace.F{"state": st, "was": was})
		}
		if c.ByWord {
			break // cut over long ago: nobody is woken for it, and no wave waits
		}
		told, way := checkLook, c.wayOnly()
		off := c.row(rowStarted)
		switch {
		case way:
			told = toldWay
		case c.Told == toldOff || off != nil && off.State == rowLook && off.Text == why:
			told = toldOff
		}
		tell := c.Told != told && (told == toldOff || c.Told != checkLook && c.Told != toldOff)
		if c.Told = told; tell {
			m.notify("problem", "check.look", j, "migrated, needs a look: "+why)
		}
		if !way {
			c.UpAt = nil
		}
		m.waveHoldBy(j)
	case checkOK:
		how := ""
		if up := c.row(rowUp); up != nil {
			how = up.Text
		}
		byPerson := c.Person != nil || len(c.Settled) > 0 // what a person's word settles says nothing of when it came up
		if c.Person != nil {
			how = "a person looked at it and says that it is in order"
		} else if byPerson {
			how += "; what needed a look was marked as done"
		}
		took, away := now.Sub(c.Since), ""
		f := trace.F{"state": st, "was": was, "after_s": int64(took.Seconds())}
		up, again := now, was == checkLook && c.UpAt != nil // of one that needed a look: when that was over
		if again {
			up = *c.UpAt
		} else if was != checkLook {
			up = c.upAt(now)
		}
		c.UpAt = &up
		if n := len(j.Passes); n > 0 && j.Passes[n-1].Final && j.Passes[n-1].Away == 0 && !byPerson {
			if since := awaySince(j, &j.Passes[n-1]); !since.IsZero() && up.After(since) {
				j.Passes[n-1].Away = up.Sub(since).Seconds()
				away = fmt.Sprintf(". Its users were without it for %s, from %s on", up.Sub(since).Round(time.Second), clockAt(since))
				f["away_s"] = int64(j.Passes[n-1].Away)
			}
		}
		j.logStep(trace.Info, "check.state", trace.PhOK, fmt.Sprintf("checked after the cutover, %s after the start of %s: %s%s", took.Round(time.Second), vm, how, away), f)
		if !byPerson && c.Told != toldOver && j.looksFrom.IsZero() { // how long new VMs take to come up: only those say it for which nobody had to do anything
			m.upTookAdd(j.Destination, up.Sub(c.Since))
		}
		m.waveHoldFixed(j, "its check after the cutover now says: checked")
	default:
		what := "not checked yet"
		if st == checkOff {
			what = "left off"
		}
		j.logStep(trace.Info, "check.state", "", "the check after the cutover: "+what+": "+why, trace.F{"state": st, "was": was})
		if was == checkLook {
			m.waveHoldFixed(j, "what its check after the cutover had found is no longer so")
		}
	}
	m.save()
}

// tellAgain: once nothing needs a look any more, what is found after that is told again.
// "Not checked yet" is not: somebody has just been at the machine.
func (c *AfterCheck) tellAgain() {
	if c.State != checkLook && (c.Told == checkLook || c.Told == toldWay || c.Told == toldOff) {
		c.Told = toldOver
	}
}

// upAt: when the first sign came that the system is up or, where ports of the source are
// waited for and answer, when they did. Not when the looks end: at the source's address they
// go on for minutes beside a new VM that has another one from DHCP (the lab, 2026-12-25: its
// users were said to be without it for 7 min 18 s; it was 1 min 44 s).
func (c *AfterCheck) upAt(now time.Time) time.Time {
	up := c.row(rowUp)
	if up == nil || up.State != rowChecked {
		return now
	}
	at := up.At
	for _, k := range []string{rowAnswers, rowWebsites, rowServes} {
		if r := c.row(k); r != nil && r.State == rowChecked && r.At.After(at) {
			at = r.At
		}
	}
	return at
}

// checkUp: something said that the system of the new VM is up. The first
// word stands, unless the VM was found off since. m.mu held.
func (m *Manager) checkUp(j *Job, text string) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	if r := c.row(rowStarted); r != nil && r.State == rowLook {
		m.runsSince(j)
	} else if r := c.row(rowUp); r != nil && r.State == rowChecked {
		return
	}
	m.checkRow(j, rowUp, rowChecked, text)
	m.startedByHand(j)
	if c.Waits != "" && c.answerOpen() {
		j.checkNext = time.Now() // its ports are asked at once
	}
	if c.Waits == unseenWait && c.Closed { // it came up after a day
		m.checkReopen(j)
	}
}

// startedByHand: a new VM that a person starts runs: its line does not ask for that any more. m.mu held.
func (m *Manager) startedByHand(j *Job) {
	if strings.HasPrefix(j.Detail, "The new VM ") && strings.Contains(j.Detail, dest.GoesOff) {
		j.Detail = "the new VM boots from its own disk"
		m.networkNote(j)
	}
}

// upTookAdd keeps how long the last new VMs of a destination took from
// their start until something said their system is up. In memory: after
// a restart of the manager the first guess is used again. m.mu held.
func (m *Manager) upTookAdd(destName string, took time.Duration) {
	if took <= 0 || took > checkStopAfter {
		return
	}
	if m.upTook == nil {
		m.upTook = map[string][]time.Duration{}
	}
	t := append(m.upTook[destName], took)
	if len(t) > 20 {
		t = t[len(t)-20:]
	}
	m.upTook[destName] = t
}

// upTookUsual: the middle one of those times; 0 until three are known. m.mu
// held.
func (m *Manager) upTookUsual(destName string) time.Duration {
	t := append([]time.Duration(nil), m.upTook[destName]...)
	if len(t) < 3 {
		return 0
	}
	sort.Slice(t, func(a, b int) bool { return t[a] < t[b] })
	return t[len(t)/2]
}

// awaySince: since when the users of j's machine were without it at its
// cutover: from the start of the final copy when the machine was stopped for
// that, from the first stop of its services when those were, from the pause of
// its writes when that was kept, else from when the source went off after it.
// Zero: it was left running, or was off before the cutover.
func awaySince(j *Job, final *Pass) time.Time {
	switch r := j.RanOn; {
	case j.OffBeforeFinal != "":
		return final.Start
	case len(j.SrcSvcStopped)+len(j.SvcLeftStopped) > 0:
		if j.SvcDownAt != nil {
			return svcAwaySince(j)
		}
		return final.Start // its agent's record of it did not come
	case r != nil && r.Kept:
		return r.From
	case r != nil:
		return r.To
	}
	return time.Time{}
}

// svcAwaySince: from when nobody was served by a source whose services were
// stopped: from SvcDownAt, or from when its network was shut or its writes were
// paused until it was off, when that came first (a domain controller's
// directory service is stopped only after the copy).
func svcAwaySince(j *Job) time.Time {
	if r := j.RanOn; r != nil && r.Kept && r.From.Before(*j.SvcDownAt) {
		return r.From
	}
	return *j.SvcDownAt
}

// checkTellAfter: how long a new VM of this destination may stay "not
// checked yet" before a person is told once, and what that rests on.
// m.mu held.
func (m *Manager) checkTellAfter(destName string) (time.Duration, string) {
	if v := m.Options.CheckTellMinutes; v > 0 {
		return time.Duration(v) * time.Minute, "as set in Settings"
	}
	t := m.upTook[destName]
	if len(t) < 3 {
		return checkTellFirst, "a first guess, until three new VMs of this destination have come up"
	}
	longest := time.Duration(0)
	for _, d := range t {
		if d > longest {
			longest = d
		}
	}
	w := 2 * longest
	if w < checkTellMin {
		w = checkTellMin
	}
	if w > checkTellMax {
		w = checkTellMax
	}
	return w, fmt.Sprintf("twice the longest of the last %d new VMs of this destination, which took %s", len(t), longest.Round(time.Second))
}

// checkBegin starts the record when a cutover is done (cutoverDone, after
// the tools watch was set up). m.mu held.
func (m *Manager) checkBegin(j *Job, drv dest.Driver, started bool) {
	now := time.Now()
	c := &AfterCheck{State: checkPending, Since: now, At: now}
	j.Check, j.Back, j.Marks = c, nil, nil
	j.NoStart = nil // what kept the new VM of an earlier cutover from starting
	j.checkNext, j.checkLooking, j.checkAsking, j.looksFrom = time.Time{}, false, false, time.Time{}
	manual := drv == nil || drv.Manual()
	ts := now.UTC().Format(checkTime)
	leftOff := false
	switch {
	case started:
		c.set(rowStarted, rowDone, "the platform took the order to start the new VM at "+ts+notAsked, now)
	case manual:
		c.set(rowStarted, rowUnknown, "hcimig does not operate this destination: a person starts the new VM there, and hcimig does not know when", now)
	default:
		leftOff = true
		c.set(rowStarted, rowUnknown, "hcimig did not start the new VM, as set for this machine: nothing can be checked until it is started", now)
		if j.FoundOff != nil {
			c.LeftOff = true
			c.set(rowStarted, rowUnknown, "hcimig did not start the new VM, because the source was switched off: there is nothing to check until somebody starts it", now)
		}
	}
	if leftOff {
		c.set(rowUp, rowUnknown, "the new VM is not started", now)
		c.Looks, c.Closed = len(answerAt), true
	} else {
		// Seen on the lab (2026-12-10): a scheduled task of the source ran
		// on the new VM from its first start. One line, for whoever checks.
		known := m.scheduledOf(j)
		note := "what ran by itself on the source (scheduled tasks, timers, cron jobs) runs on the new VM too, from its first start"
		l := startNames(known)
		if l != nil {
			note = "what the source starts by itself (" + strings.Join(l.Names, ", ")
			if l.N > len(l.Names) {
				note += fmt.Sprintf(" and %d more", l.N-len(l.Names))
			}
			note += ") starts on the new VM too, from its first start"
		}
		if a := cutAfter(j); (a == "keep" || a == "disconnect") && m.srcServes(j) {
			note += "; the source keeps running, so both run it now: what such a job writes elsewhere is written twice until one of them is stopped"
		}
		if known == nil || l != nil {
			j.logStep(trace.Info, "check.note", "", note, nil)
		}
		c.set(rowUp, rowUnknown, m.upAwaits(j), now)
		m.answerRowBegin(j, now)
		m.lookBegin(j, now)
	}
	m.cardsRowBegin(j, now)
	m.disksRowBegin(j, now)
	m.kernelsRowBegin(j, now)
	m.addedRowBegin(j, now)
	m.startedAnywayRow(j, now)
	m.srcUnsureRow(j, now)
	m.svcUnsureRow(j, now)
	m.liveRowBegin(j, now)
	m.momentRowBegin(j, now)
	m.fromCopyRow(j, now)
	m.verdictWanted(j)
	c.State = "" // so that the first judgement is recorded when it is "look"
	st, why := c.worst()
	if st == checkLook {
		m.checkJudge(j, now)
	} else {
		c.State = st
		c.setWhy(why)
	}
	if !c.Closed {
		if m.checkOpen == nil {
			m.checkOpenFill()
		}
		m.checkOpen[j.ID] = true
	}
}

// rowAddr: the check's row for a new VM a person started although the
// source's address answered on its network. It stays "look": the console,
// the command line and the report give the same verdict (lab, 2026-12-10:
// the job said "Migrated, checked", the report "One thing needs a look").
const rowAddr = "addr"

func (m *Manager) startedAnywayRow(j *Job, now time.Time) {
	switch v := j.StartedAnyway; {
	case v == "cards-off":
		j.Check.set(rowAddr, rowLook, "a person started the new VM without its network, because an IP address of the source answered there. When that machine is off the network, choose Connect the network (or connect the cards on the platform)", now)
	case strings.HasPrefix(v, startedNoNet):
		j.Check.set(rowAddr, rowUnknown, "a person started the new VM without its network, and it was connected "+strings.TrimPrefix(v, startedNoNet)+" later. A service that needs the network when it starts (a domain account, a mounted share) may not run: look at it, or restart the new VM once", now)
	case strings.HasPrefix(v, startedUnfit):
		if !j.Check.Closed { // it was started; stands until something says that its system is up (checkUp)
			j.Check.set(rowUp, rowLook, "a person let the cutover go on although "+strings.TrimPrefix(v, startedUnfit)+". Open the VM's console on the platform and look whether its system starts", now)
		}
	case strings.HasPrefix(v, "start:"):
		j.Check.set(rowAddr, rowLook, "a person started the new VM although "+strings.TrimPrefix(v, "start:")+" on its network. Make sure that machine is off the network now, or two machines have one IP address", now)
	}
}

// checkStarted: a person started, through hcimig, a new VM that the
// cutover had left off, or that was found off since. The check starts from
// here. m.mu held.
func (m *Manager) checkStarted(j *Job, how string) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	now := time.Now()
	if r := c.row(rowStarted); r != nil && r.State != rowUnknown && r.State != rowLook {
		return // it was started before: this start is only in the record
	}
	c.Since, c.Looks, c.Closed, c.Told, c.HeardAt, c.Person, c.Settled, c.LeftOff = now, 0, false, "", nil, nil, nil, false
	j.looksFrom = time.Time{}
	c.set(rowStarted, rowDone, how+" "+now.UTC().Format(checkTime)+notAsked, now)
	c.set(rowUp, rowUnknown, m.upAwaits(j), now)
	m.answerRowBegin(j, now)
	m.lookBegin(j, now)
	j.checkNext = time.Time{}
	if m.checkOpen == nil {
		m.checkOpenFill()
	}
	m.checkOpen[j.ID] = true
	m.checkJudge(j, now)
}

// runsSince: a new VM that was found off runs, and hcimig did not start it. Nobody
// answered while it was off: its ports and its web sites are asked again. m.mu held.
func (m *Manager) runsSince(j *Job) {
	m.webRowBegin(j, time.Now())
	m.looksAnew(j)
}

// offOpen: the platform said that the new VM is off, or not that it runs. Somebody starts it
// there, and where nothing in it reports, only the platform can say so: it is asked again for
// a day.
func (j *Job) offOpen(now time.Time) bool {
	r := j.Check.row(rowStarted)
	return r != nil && r.State == rowLook && !j.Check.settled(rowStarted) && j.Tools != "vm-gone" && now.Sub(r.At) <= checkStopAfter
}

// startUnasked: the platform took the order to start the new VM and was not asked since whether
// it runs, nothing says that its system is up, and what waits for its first sign has had its
// turn (checkPendingLong) or does not come to it: something else needs a look already, a
// warning of the adaptation or an address that two machines have. A new VM that was off for
// half an hour was said to need a look for its address only (the lab, 27 December).
func (j *Job) startUnasked(now time.Time) bool {
	c := j.Check
	r, up := c.row(rowStarted), c.row(rowUp)
	return r != nil && r.State == rowDone && strings.HasSuffix(r.Text, notAsked) && (up == nil || up.State != rowChecked) &&
		(c.State == checkLook || c.State == checkPending && c.Told != "") && j.Tools != "vm-gone" && now.Sub(c.Since) <= checkStopAfter
}

// offTick asks it, where the time has come. The first time is anywhere in the next minutes:
// hundreds may have been found off, and after a restart of the manager all of them would be
// asked about at once. One whose start it was not asked about yet is asked about like that
// when a new VM of this destination should have come up. m.mu held.
func (m *Manager) offTick(j *Job, now time.Time) {
	open := j.offOpen(now)
	if !open && j.startUnasked(now) {
		w, _ := m.checkTellAfter(j.Destination)
		open = now.Sub(j.Check.Since) >= w
	}
	switch {
	case !open:
		j.offNext = time.Time{}
		return
	case j.offNext.IsZero():
		j.offNext = now.Add(time.Duration(rand.Int63n(int64(checkOffAgain))))
		return
	case j.checkAsking || now.Before(j.offNext):
		return
	}
	row := m.restPlat(j)
	if !m.restTurn(row, "power "+j.ID, time.Minute, 1) { // before others: somebody may just have started it
		return
	}
	j.offNext = now.Add(checkOffAgain)
	m.askPower(j, row, func(j *Job, said string, err error) {
		switch at := time.Now(); {
		case err != nil: // it is asked again
		case j.startUnasked(at):
			m.startAnswered(j, said, at)
		case said == "running" && j.offOpen(at):
			m.runsSince(j)
			m.checkRow(j, rowStarted, rowChecked, platformRuns(at))
		}
	})
}

// startAnswered: what the platform said when it was first asked whether the new VM runs.
// m.mu held.
func (m *Manager) startAnswered(j *Job, said string, at time.Time) {
	ts := at.UTC().Format(checkTime)
	switch said {
	case "running":
		m.checkRow(j, rowStarted, rowChecked, platformRuns(at))
	case "stopped":
		m.checkRow(j, rowStarted, rowLook, fmt.Sprintf("the new VM is off, %s after hcimig started it: its platform says so (asked %s). Look there why, and start it", durWords(at.Sub(j.Check.Since).Round(time.Minute).Seconds(), nil), ts))
	default:
		m.checkRow(j, rowStarted, rowDone, fmt.Sprintf("the platform took the order to start the new VM. Asked at %s whether it runs, it said %q", ts, said))
	}
}

// platformRuns: the row on the start once the platform says that the new VM runs.
func platformRuns(at time.Time) string {
	return "the platform says the new VM runs (asked " + at.UTC().Format(checkTime) + ")"
}

// askPower asks the platform whether the new VM of j runs, outside the lock, and gives f its
// word, unless the check began anew meanwhile. row: where the question stood until its turn
// came (restTurn), "" for one that did not. False: there is nobody to ask. m.mu held, by f
// too.
func (m *Manager) askPower(j *Job, row string, f func(j *Job, said string, err error)) bool {
	drv, err := m.driverFor(j)
	pr, ok := drv.(dest.PowerReporter)
	if err != nil || !ok || drv.Manual() || j.VM == nil {
		m.restOver(row)
		return false
	}
	j.checkAsking = true
	vm, id, since := *j.VM, j.ID, j.Check.Since
	go func() {
		said, err := pr.Power(&vm)
		m.mu.Lock()
		defer m.mu.Unlock()
		m.restOver(row)
		j := m.Jobs[id]
		if j == nil {
			return
		}
		j.checkAsking = false
		if j.Check == nil || j.State != "done" || !j.Check.Since.Equal(since) {
			return
		}
		f(j, said, err)
		m.applyJobNotes()
	}()
	return true
}

// checkAgain: hcimig looked why the new VM does not start (nostart.go), and it starts from
// its own disk again. What says that its system is up is waited for from here; until then
// it needs a look. m.mu held.
func (m *Manager) checkAgain(j *Job, started, up string) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	now := time.Now()
	c.Since, c.Looks, c.Closed, c.HeardAt = now, 0, false, nil
	j.looksFrom, j.checkNext = time.Time{}, time.Time{}
	if j.Tools == "waiting" {
		j.ToolsSince = &now
	}
	c.set(rowStarted, rowDone, started+notAsked, now)
	if r := c.row(rowUp); r == nil || r.State != rowChecked {
		c.set(rowUp, rowLook, up, now)
	}
	m.answerRowBegin(j, now)
	m.lookBegin(j, now)
	m.checkReopen(j)
	m.checkJudge(j, now)
}

// upAwaits: what could say that the system is up, for the "not checked
// yet" sentence. m.mu held.
func (m *Manager) upAwaits(j *Job) string {
	tools, self := j.Tools == "waiting", j.ToolsKey != nil
	a, _ := m.answerTarget(j)
	by := ""
	switch { // whole sentences: the console has each in Thai (core.js, SAID)
	case tools && self && a != "":
		by = "hcimig waits for the platform's guest tools or the new system's own report or an answer at " + a
	case tools && self:
		by = "hcimig waits for the platform's guest tools or the new system's own report"
	case tools && a != "":
		by = "hcimig waits for the platform's guest tools or an answer at " + a
	case self && a != "":
		by = "hcimig waits for the new system's own report or an answer at " + a
	case tools:
		by = "hcimig waits for the platform's guest tools"
	case self:
		by = "hcimig waits for the new system's own report"
	case a != "":
		by = "hcimig waits for an answer at " + a
	default:
		return "hcimig cannot tell for this machine whether its system is up: open the VM's console on the platform"
	}
	return "nothing has said yet that its system is up. " + by
}

func (m *Manager) answerRowBegin(j *Job, now time.Time) {
	c := j.Check
	j.portsBack, j.answersAt = nil, ""
	addr, why, fromCopy := m.answerTargetFrom(j)
	c.Waits = m.unseenWaits(j)
	if addr == "" {
		c.set(rowAnswers, rowUnknown, notLookedAt+why, now)
		c.Looks = len(answerAt)
		return
	}
	if b := j.lookBefore(); b != nil && len(b.Open) > 0 && !m.onlyTenant(j) {
		c.Waits = "its system is up. hcimig looks whether it accepts connections as before the cutover, on " + portWords(b.Open)
	}
	c.Looks = 0
	from := ""
	if fromCopy {
		from = " (from the copied system's network settings: the source reported no IP address)"
	}
	j.checkNext = j.looksSince().Add(answerAt[0])
	c.set(rowAnswers, rowUnknown, fmt.Sprintf(notLookedAtYet+"the manager looks at %s%s from %s after the start", addr, from, durWords(j.checkNext.Sub(c.Since).Seconds(), nil)), now)
}

// notLookedAtYet begins the row of an address that is looked at later.
const notLookedAtYet = "not looked at yet: "

// lastNetwork: what the adaptation said of the fixed IP settings (the
// text after "RESULT network="), split into the word and the rest.
func lastNetwork(j *Job) (what, rest string) {
	if len(j.Passes) == 0 {
		return "", ""
	}
	r := j.Passes[len(j.Passes)-1].Network
	what = r
	if i := strings.Index(r, " ("); i >= 0 {
		what, rest = r[:i], strings.TrimSuffix(r[i+2:], ")")
	}
	return what, rest
}

// onlyDHCP: the adaptation found no fixed address in the copied Windows: there
// was nothing to give back, or only other settings of cards that take their
// address from DHCP ("scheduled (Office: DHCP dns 192.0.2.53)").
func onlyDHCP(j *Job) bool {
	what, rest := lastNetwork(j)
	return what == "dhcp" || what == "scheduled" && len(scheduledAddrs(rest)) == 0
}

func (m *Manager) cardsRowBegin(j *Job, now time.Time) {
	c := j.Check
	what, rest := lastNetwork(j)
	set, _ := addrsSet(j)
	if ips, why := m.addrNotSet(j); len(ips) > 0 {
		c.set(rowCards, rowLook, addrNotSetText(ips, why), now)
		return
	}
	switch what {
	case "scheduled":
		if j.ToolsKey == nil { // nothing in the new system will report
			c.set(rowCards, rowUnknown, "its fixed IP settings are set at its first start ("+rest+"). This system does not report what it set: "+netLookYourself, now)
			return
		}
		c.set(rowCards, rowDone, "its fixed IP settings are set at its first start ("+rest+"). It has not reported yet what it set", now)
	case "dhcp":
		c.set(rowCards, rowDone, "the source had no fixed IP settings (DHCP): there was nothing to set", now)
	case "platform":
		c.set(rowCards, rowUnknown, rest+". What its cards have is known when the new system reports its IP addresses", now)
	case "not-restored":
		c.set(rowCards, rowLook, "its fixed IP settings were not given back ("+rest+"): set them on the new VM's console. The log lists them", now)
	case "off":
		if rest == "" {
			rest = "switched off in Settings"
		}
		c.set(rowCards, rowUnknown, "its fixed IP settings were not given back, as chosen ("+rest+"): hcimig does not know what its cards have", now)
	default:
		if len(set) > 0 {
			c.set(rowCards, rowDone, "its network settings have the new address "+strings.Join(newOnes(set), ", ")+". It has not reported yet what its cards have", now)
			return
		}
		c.set(rowCards, rowUnknown, "this system keeps its own network settings. hcimig knows what its cards have only when the new system reports its IP addresses", now)
	}
}

// scheduledAddrs: the addresses in the adaptation's "scheduled (...)" text
// ("Ethernet0: 192.0.2.10/24 gw 192.0.2.1; ..."): the words with a mask.
func scheduledAddrs(rest string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(rest, func(r rune) bool { return r == ' ' || r == ';' || r == ',' }) {
		i := strings.IndexByte(f, '/')
		if i <= 0 {
			continue
		}
		if ip := net.ParseIP(f[:i]); ip != nil {
			out = append(out, ip.String())
		}
	}
	return out
}

// checkCardsSaid: the new system said what its first start found after it
// gave the cards their fixed settings ("set: 2 of 2 ..." or "not all set:
// 1 of 2 ..."). With the addresses it reports, the missing ones are named.
// m.mu held.
func (m *Manager) checkCardsSaid(j *Job, said string) {
	if j.Check == nil {
		return
	}
	j.Check.Net = said
	_, rest := lastNetwork(j)
	at := time.Now().UTC().Format(checkTime)
	have := guestAddrs(j)
	var missing []string
	if len(have) > 0 {
		for _, a := range scheduledAddrs(rest) {
			if !contains(have, a) {
				missing = append(missing, a)
			}
		}
	}
	sched, state := "", rowChecked
	if rest != "" {
		sched = "; to be set were: " + rest
	}
	gone := ""
	if g := m.goneAddrs(j, have); len(g) > 0 {
		state, gone = rowUnknown, ". It does not have "+strings.Join(g, ", ")+notHad
	}
	switch {
	case strings.HasPrefix(said, "set:") && len(missing) == 0:
		text := "the new system reports from its first start (" + at + "): " + said + sched
		if len(have) > 0 {
			text += "; it now has: " + strings.Join(have, ", ")
		}
		m.checkRow(j, rowCards, state, text+gone)
	case len(have) > 0 && len(missing) == 0 && strings.Contains(said, "other setting(s) FAILED"):
		// The addresses are there; a setting given back besides them (IPv6
		// DNS, WINS, the connection's suffix ...) is not: the log names it.
		m.checkRow(j, rowCards, rowLook, "the new system has its fixed IP addresses ("+strings.Join(scheduledAddrs(rest), ", ")+"), but another network setting is missing. %SystemRoot%\\Temp\\hcimig-net.log in it names the setting: set it there yourself. Its first start said at "+at+": \""+said+"\""+sched+gone)
	case len(missing) > 0:
		m.checkRow(j, rowCards, rowLook, "the new system does not have "+strings.Join(missing, ", ")+" (it has: "+strings.Join(have, ", ")+"). Set what is missing on the new VM's console; %SystemRoot%\\Temp\\hcimig-net.log there says why it failed. Its first start said at "+at+": \""+said+"\""+sched)
	default:
		m.checkRow(j, rowCards, rowLook, "not every fixed IP setting is in place on the new VM. %SystemRoot%\\Temp\\hcimig-net.log in it names the card: set what is missing on its console. Its first start said at "+at+": \""+said+"\""+sched)
	}
}

// notHad follows the source's addresses that the new system does not have.
const notHad = ", which the source had. If this machine is reached by that one, set it on the new VM (one given by DHCP may change)"

// goneAddrs: the source's IPv4 addresses that the new system, which reported its own, does
// not have, but for one from DHCP that stays with the source's card, and one of a card
// that a person gave another. m.mu held.
func (m *Manager) goneAddrs(j *Job, have []string) (gone []string) {
	if len(have) == 0 {
		return nil
	}
	if j.Target != nil {
		for _, c := range j.Target.Cards {
			if c.IP != "" {
				return nil
			}
		}
	}
	for _, a := range m.cutIPs(j) {
		if ip := net.ParseIP(a); ip.To4() != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !contains(have, ip.String()) && !m.leaseEnds(j, a) && m.newFor(j, a) == "" {
			gone = append(gone, ip.String())
		}
	}
	return gone
}

// checkAddrsSaid: the new system reported its addresses, and none was
// scheduled for its cards (a Linux system, one with DHCP, or settings not given
// back).
// Every address the source had is there: checked. One is missing: said,
// not judged, because hcimig does not know whether the source's address
// was a fixed one. m.mu held.
func (m *Manager) checkAddrsSaid(j *Job) {
	c := j.Check
	if c == nil {
		return
	}
	r := c.row(rowCards)
	what, rest := lastNetwork(j)
	at := time.Now().UTC().Format(checkTime)
	if ips, _ := m.addrNotSet(j); len(ips) > 0 && r != nil && len(missingOf(guestAddrs(j), ips)) == 0 {
		m.checkRow(j, rowCards, rowChecked, "the new system reports ("+at+") its new address "+strings.Join(ips, ", ")+", which a person set there")
		return
	}
	if what == "scheduled" && !onlyDHCP(j) || what == "not-restored" || r == nil || r.State == rowLook {
		return // the first start's own word decides there
	}
	if what == "scheduled" { // cards with DHCP on which something else was set by hand
		if rest = "; to be set were: " + rest; c.Net != "" {
			rest = "; its first start says of the other settings: " + c.Net + rest
		}
	} else {
		rest = ""
	}
	have := guestAddrs(j)
	if len(have) == 0 {
		return
	}
	var want, missing []string
	srcIPs, every := m.cutIPs(j), "every IP address the source had"
	if len(srcIPs) == 0 {
		// A source read through its platform or from the hcimig image: the
		// addresses the copied system's own settings fix.
		srcIPs, every = copiedAddrs(j), "every IP address the copied system's settings fix"
	}
	if set, _ := addrsSet(j); len(set) > 0 {
		srcIPs, every = m.renewed(j, srcIPs), "every IP address it was to have"
		if no := missingOf(have, newOnes(set)); len(no) > 0 {
			m.checkRow(j, rowCards, rowLook, "the new system reports ("+at+") the IP addresses "+strings.Join(have, ", ")+", and not its new address "+strings.Join(no, ", ")+". Set it on the new VM's console"+rest)
			return
		}
	}
	for _, a := range srcIPs {
		ip := net.ParseIP(a)
		if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		want = append(want, ip.String())
		if !contains(have, ip.String()) {
			missing = append(missing, ip.String())
		}
	}
	m.sameLeaseRow(j, have)
	ended := len(missing) > 0
	for _, a := range missing {
		ended = ended && m.leaseEnds(j, a)
	}
	switch {
	case ended:
		m.checkRow(j, rowCards, rowChecked, "the new system reports ("+at+") the IP addresses "+strings.Join(have, ", ")+"; the source had "+strings.Join(missing, ", ")+leaseEnded+rest)
	case len(want) == 0:
		m.checkRow(j, rowCards, rowUnknown, "the new system reports ("+at+") the IP addresses "+strings.Join(have, ", ")+"; hcimig knows no IP address of the source to compare them with"+rest)
	case len(missing) == 0:
		m.checkRow(j, rowCards, rowChecked, "the new system reports ("+at+") "+every+": "+strings.Join(want, ", ")+rest)
	default:
		m.checkRow(j, rowCards, rowUnknown, "the new system reports ("+at+") the IP addresses "+strings.Join(have, ", ")+". It does not have "+strings.Join(missing, ", ")+notHad+rest)
	}
}

// sameLeaseRow: the source was left on the network with an address from DHCP,
// the cutover did not wait because of it (addrlook.LeaseID), and the new system
// reports that it was given the same one. m.mu held.
func (m *Manager) sameLeaseRow(j *Job, have []string) {
	r, _ := addrlook.LastResult(finalLog(j))
	for _, a := range addrAnswers(r, m.Nodes[j.SourceNode]) {
		if j.after() == "keep" && m.leaseWord(j, a.IP) == addrlook.LeaseID && contains(have, a.IP) && j.Check.row(rowAddr) == nil {
			m.checkRow(j, rowAddr, rowLook, "two machines have one IP address, "+a.IP+": the DHCP server gave it to the new VM, and the source still answered with it before the start. Take the source off the network, unless it is off by now. "+
				"Or let the new VM tell the DHCP server its card's MAC address (netplan: dhcp-identifier: mac, systemd-networkd: ClientIdentifier=mac) and start its network again: it gets another one")
		}
	}
}

// leaseEnded: what the row of the cards says of a source's address that came from DHCP.
const leaseEnded = " from DHCP, and the new VM's card, which has a MAC address of its own, gets another one"

func (m *Manager) disksRowBegin(j *Job, now time.Time) {
	c := j.Check
	n := 0
	if j.Spec != nil {
		n = len(j.Spec.DiskMB)
	}
	if n <= 1 {
		return // one disk: the system started from it or it did not
	}
	log := ""
	if len(j.Passes) > 0 {
		log = j.Passes[len(j.Passes)-1].Finalize
	}
	switch {
	case j.IDEHidden > 0:
		c.set(rowDisks, rowLook, fmt.Sprintf("%d of its %d disks are not visible to its system: the new VM runs on IDE, which shows only %d. They were copied, and appear when its disks are VirtIO (on HCI: \"Support VirtIO\"), which needs the VirtIO disk driver in the system", j.IDEHidden, n, n-j.IDEHidden), now)
	case strings.Contains(log, "For the first start the policy is \"online\""):
		c.set(rowDisks, rowDone, fmt.Sprintf("this Windows brings its %d data disk(s) online at its first start. hcimig has not looked since; its list of disks is in %%SystemRoot%%\\Temp\\hcimig-disks.log there", n-1), now)
	case strings.Contains(log, "fix_disks_online=0"):
		c.set(rowDisks, rowUnknown, fmt.Sprintf("the %d data disk(s) of this Windows may be offline, because its policy for new disks was left as it is, as chosen. Bring them online in Disk Management", n-1), now)
	default:
		c.set(rowDisks, rowUnknown, fmt.Sprintf("nothing had to be changed for its %d data disk(s), and hcimig has not looked inside the system", n-1), now)
	}
}

// checkOpenFill builds the set of machines the tick visits, once after a
// start of the manager. m.mu held.
func (m *Manager) checkOpenFill() {
	m.checkOpen = map[string]bool{}
	for id, j := range m.Jobs {
		if j.State != "done" || j.Check == nil {
			continue
		}
		j.Check.tellAgain() // an earlier version did not
		if j.lateOpen(time.Now()) {
			j.Check.Closed = false // nor did it ask again for a port that was silent
		}
		if !j.Check.Closed {
			m.checkOpen[id] = true
		}
	}
}

// checkReopen: the tick visits the check of j again. m.mu held.
func (m *Manager) checkReopen(j *Job) {
	j.Check.Closed = false
	if m.checkOpen == nil {
		m.checkOpenFill()
	}
	m.checkOpen[j.ID] = true
}

// checkTick: the looks that are due, the one telling of a machine that
// stays "not checked yet", and the end of the watch. Only machines whose
// check is open are visited. m.mu held.
func (m *Manager) checkTick() {
	if m.checkOpen == nil {
		m.checkOpenFill()
	}
	now := time.Now()
	for id := range m.checkOpen {
		j := m.Jobs[id]
		if j == nil || j.Check == nil || j.State != "done" || j.Check.Closed {
			delete(m.checkOpen, id)
			continue
		}
		if j.nsKept() || m.groupTookOff(j) {
			continue // it is off or runs the boot image, which could answer in its place
		}
		c := j.Check
		after := now.Sub(c.Since)
		if (c.answerOpen() || j.lateOpen(now)) && !j.checkLooking && !now.Before(j.checkNext) {
			m.answerLookStart(j, now)
		}
		if c.State == checkPending && c.Told == "" && !j.checkAsking {
			if w, how := m.checkTellAfter(j.Destination); after >= w {
				m.checkPendingLong(j, w, how)
			}
		}
		m.offTick(j, now)
		m.unseenTick(j, now)
		m.servesTick(j, now)
		m.webTick(j, now)
		m.clockTick(j, now)
		m.newSvcTick(j, now)
		m.drivesTick(j, now)
		if !j.lateOpen(now) && !j.offOpen(now) && !j.startUnasked(now) && !c.unseenOpen(now) && !j.servesOpen() && !j.webOpen() && !j.clockOpen() && !j.newSvcOpen() && !j.drivesOpen() && (after > checkStopAfter || !c.answerOpen() && !j.checkLooking && !j.checkAsking && (c.State != checkPending || c.Told != "")) {
			c.Closed = true
			delete(m.checkOpen, id)
			m.save()
		}
	}
}

// answersPartly begins the row of a new VM that answers while a port is
// missing.
const answersPartly = "it answers, but not with everything yet: "

// answerLookStart makes the next look at the machine's address, outside
// the lock. m.mu held.
func (m *Manager) answerLookStart(j *Job, now time.Time) {
	c := j.Check
	late := !c.answerOpen() // after the last of them (lateOpen)
	addr, why := m.answerTarget(j)
	if addr == "" && late {
		j.checkNext = now.Add(latePause(j, now)) // what was found stays
		return
	}
	if addr == "" {
		c.Looks, c.Waits = len(answerAt), m.unseenWaits(j)
		c.set(rowAnswers, rowUnknown, notLookedAt+why, now)
		m.checkJudge(j, now)
		return
	}
	free := !late || len(answerSem) < answerParallel/2 // of many silent ones: machines cut over just now come first
	if free {
		select {
		case answerSem <- struct{}{}:
		default:
			free = false
		}
	}
	if !free {
		j.checkNext = now.Add(15 * time.Second) // every slot is busy: a little later
		return
	}
	j.checkLooking = true
	if !late && !now.Before(j.looksSince().Add(answerAt[c.Looks])) {
		c.Looks++ // else one between two of the times (nextLook)
	}
	n, id, since := c.Looks, j.ID, c.Since
	ports, all := m.portsAfter(j)
	// Between the first look that was answered and the last one only what is still
	// missing is asked. A program that talks to one caller at a time (a gateway of a
	// control system) may end the talk with its partner for a new caller, and hcimig
	// called it every 15 seconds for as long as another port was missing.
	back := j.portsBack
	if len(back) > 0 && (late || n < len(answerAt)) {
		if left := j.lookBefore().missing(AnswerLook{How: "accepted", Open: back}); len(left) > 0 {
			ports = left
		} else {
			back = nil
		}
	} else {
		back = nil
	}
	// Another address of the same machine is asked where this one does not answer; the one
	// that answered last comes first.
	at := append([]string{addr}, m.otherAddrs(j, addr)...)
	for i, a := range at {
		if a == j.answersAt {
			at[0], at[i] = at[i], at[0]
		}
	}
	// Whether something on the way accepts all was not asked at this address yet.
	knock, between := len(j.portsBack) == 0, ""
	if j.AnswerBetween != nil {
		between = j.AnswerBetween.Addr
	}
	mine := j.lookBefore().alone()
	var others []taker
	if len(mine) > 0 {
		others = m.takers(m.Nodes[j.SourceNode])
	}
	go func() {
		res := answerLook(at[0], ports, all)
		for i := 1; i < len(at) && res.How == "none"; i++ {
			if r := answerLook(at[i], ports, all); r.How != "none" {
				res = r
			}
		}
		if len(back) > 0 {
			res.Open = append(back[:len(back):len(back)], res.Open...)
			res.How, res.Port = "accepted", back[0].Port
		}
		if res.How == "accepted" && knock && res.Addr != between {
			how, _ := offLook(res.Addr, offLookNobody, answerTimeout)
			res.Any = how == "accepted"
		}
		var moved map[int]string
		if left := portsLess(mine, res.Open); len(left) > 0 && res.How != "none" {
			moved = openThere(others, left)
		}
		<-answerSem
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil {
			return
		}
		j.checkLooking = false
		if j.Check == nil || j.State != "done" || !j.Check.Since.Equal(since) {
			return
		}
		j.AnswerBefore.runsAt(moved)
		say := func(j *Job) {
			m.answerSaid(j, res, n)
			if at := time.Now(); j.lateOpen(at) && !at.Before(j.checkNext) {
				j.checkNext = at.Add(latePause(j, at)) // it was the last of them
			}
		}
		if !late {
			say(j)
		} else if j.checkNext = time.Now().Add(latePause(j, time.Now())); j.lateNews(res) {
			m.whileOn(j, func(j *Job) {
				if j.lateOpen(time.Now()) { // a person may have ticked it off meanwhile
					say(j)
				}
			})
		}
		m.applyJobNotes()
	}()
}

// lateOpen: the last look found that the new VM does not answer as the source did. Somebody
// puts that right, and the finding has to go by itself then, as the others do, with what
// waits for it: the web server of a new VM was started five minutes after the last look, its
// web site was checked, and its page and its wave went on saying that port 80 is silent (the
// lab, 27 December). It is asked again for a day, unless a person has ticked it off.
func (j *Job) lateOpen(now time.Time) bool {
	c := j.Check
	r := c.row(rowAnswers)
	return r != nil && r.State == rowLook && !c.answerOpen() && !c.settled(rowAnswers) && !strings.HasPrefix(r.Text, unseenText) &&
		now.Sub(c.Since) <= checkStopAfter
}

// latePause: until the next of these looks: a minute in the first hour after the finding.
func latePause(j *Job, now time.Time) time.Duration {
	if r := j.Check.row(rowAnswers); r != nil && now.Sub(r.At) > time.Hour {
		return openAgainLate
	}
	return openAgain
}

// lateNews: such a look found more than the finding says: every port accepts again, or some
// of those that it names. All else is known. m.mu held.
func (j *Job) lateNews(res AnswerLook) bool {
	asked := j.lookBefore()
	switch {
	case res.Any:
		return false // something on the way accepts for it
	case res.How == "accepted":
		left := asked.missing(res)
		return len(left) == 0 || !strings.HasPrefix(j.Check.row(rowAnswers).Text, notAccepted+portWords(left)+",")
	case res.How == "refused": // the source did no more than that
		return (asked == nil || asked.How != "accepted") && !j.refusedByOthers(res.Addr)
	}
	return false
}

// notAccepted begins the finding on ports that were silent to the last look.
const notAccepted = "the new VM does not accept connections on "

// answerSaid takes the result of a look, the nth of those at their times or
// one after it. m.mu held.
func (m *Manager) answerSaid(j *Job, res AnswerLook, n int) {
	c := j.Check
	if res.Any {
		// The same as when it is found right before the start (stranger.go).
		m.strangerSaid(j, AnswerLook{Addr: res.Addr, Port: res.Port, How: res.How, At: res.At, Any: true}, "")
		return
	}
	if res.How == "refused" && j.refusedByOthers(res.Addr) {
		res.How, res.Port = "none", 0
	}
	if len(res.Open) > 0 {
		j.portsBack = res.Open
	}
	elsewhere := "" // the address that was meant does not answer, another one of the machine does
	if res.How != "none" {
		j.answersAt = res.Addr
		if a, _ := m.answerTarget(j); a != "" && contains(m.otherAddrs(j, a), res.Addr) {
			elsewhere = ". " + a + ", which it has too, did not answer: the manager may have no way to that network"
		}
	}
	after := res.At.Sub(c.Since).Round(time.Second)
	took := durWords(after.Seconds(), nil)
	at := res.At.Format(checkTime)
	asked := j.lookBefore()
	before := asked
	missing := before.missing(res)
	moved := ""
	if asked != nil {
		moved = movedWords(portsLess(asked.Open, res.Open))
	}
	if before != nil && (before.Addr != res.Addr || moved != "" && res.How == "refused" && len(before.missing(AnswerLook{How: "accepted"})) == 0) {
		before = nil // another address than the one looked at before, or all of it runs on another server now
	}
	ports := strings.Trim(strings.ReplaceAll(fmt.Sprint(m.answerPorts(j)), " ", ", "), "[]")
	f := trace.F{"addr": res.Addr, "port": res.Port, "how": res.How, "look": n, "after_s": int64(after.Seconds())}
	silent := asked.missing(AnswerLook{How: "accepted", Open: res.Open})
	public, all := j.whyPublic(silent)
	// What a setting of the new Windows does is said as soon as it is sure: it does not
	// pass by itself.
	last := n >= len(answerAt) || n >= answerMute && all
	if last {
		c.Looks = len(answerAt)
	}
	if last || res.How == "none" && n >= answerMute {
		c.Waits = ""
		if res.How == "none" {
			c.Waits = m.unseenWaits(j)
		}
	}
	switch {
	case res.How == "accepted":
		text := fmt.Sprintf("%s (asked by the manager at %s, %s after the start)", res.words(), at, took) + elsewhere
		if r := c.row(rowUp); r == nil || r.State != rowChecked {
			c.set(rowUp, rowChecked, fmt.Sprintf("it answers on the network (%s port %d, %s), which a system that did not start does not", res.Addr, res.Port, at), time.Now())
		}
		switch {
		case len(missing) > 0 && last:
			why := j.deskWhy(missing)
			if why == "" {
				why = public
			}
			if why == "" {
				if why = whyLocked(j); why != "" {
					why += ". See whether its files open there, then look at that service and at the firewall"
				}
			}
			if why == "" {
				why = "Its system is up: look at that service on the new VM, and at its firewall"
			}
			text = fmt.Sprintf(notAccepted+"%s, as the source did before the cutover. %s. hcimig looked %d times in %s (%s at %s; the source: %s at %s)",
				portWords(missing), why, n, took, res.words(), at, asked.Addr, asked.At.Format(checkTime))
			f["missing"] = portWords(missing)
			j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
			c.set(rowAnswers, rowLook, text, time.Now())
		case len(missing) > 0:
			if c.State != checkOK { // checked already by what else said so: only the last look changes that
				c.Waits = "its system is up, but " + portWords(missing) + ", which accepted connections before the cutover, does not yet"
				if len(missing) > 1 {
					c.Waits = "its system is up, but " + portWords(missing) + ", which accepted connections before the cutover, do not yet"
				}
			}
			if r := c.row(rowAnswers); r == nil || !strings.HasPrefix(r.Text, answersPartly) {
				j.logStep(trace.Info, "check.answers", "", "the new VM answers, not yet with everything: "+text+"; not yet on "+portWords(missing)+", which accepted before the cutover. It is looked at again until "+durWords(answerAt[len(answerAt)-1].Seconds(), nil)+" after the start", f)
			}
			m.nextLook(j, n, time.Now())
			c.set(rowAnswers, rowUnknown, answersPartly+text+". Not yet on "+portWords(missing)+", which accepted before the cutover. hcimig looks again", time.Now())
		default:
			c.Looks, c.Waits = len(answerAt), ""
			if moved != "" {
				text += ". " + moved
			}
			if asked != nil && len(asked.Open) > 0 {
				text += ". That is every port on which the source accepted before the cutover"
			} else if before != nil && before.How == "accepted" {
				text += ". The source accepted there too before the cutover"
			}
			text += m.vlansUnseen(j, res.Addr)
			j.logStep(trace.Info, "check.answers", trace.PhOK, "the new VM answers on its address: "+text, f)
			c.set(rowAnswers, rowChecked, text, time.Now())
		}
		m.checkJudge(j, time.Now())
	case res.How == "refused" && (before == nil || before.How != "accepted"):
		c.Looks, c.Waits = len(answerAt), ""
		j.logStep(trace.Info, "check.answers", trace.PhOK, "the new VM's address answers: "+res.words()+" at "+at, f)
		text := fmt.Sprintf("%s (asked by the manager at %s, %s after the start)%s. The machine is on the network, but that alone does not say that its system is up", res.words(), at, took, elsewhere)
		if moved != "" {
			text += ". " + moved
		}
		m.checkRow(j, rowAnswers, rowChecked, text+m.vlansUnseen(j, res.Addr))
	case !last:
		m.nextLook(j, n, time.Now())
		c.set(rowAnswers, rowUnknown, fmt.Sprintf("no answer yet: %s (asked by the manager at %s, %s after the start). The next look is %s after the start", res.words(), at, took, durWords(j.checkNext.Sub(c.Since).Seconds(), nil)), time.Now())
		m.checkJudge(j, time.Now())
	case public != "":
		text := fmt.Sprintf(notAccepted+"%s, as the source did before the cutover. %s. hcimig looked %d times in %s (the last at %s, ports %s)", portWords(silent), public, n, took, at, ports)
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, rowLook, text)
	case before != nil && before.How == "accepted" && res.How == "refused":
		why := whyLocked(j)
		if why != "" {
			why = " " + why + "."
		}
		text := fmt.Sprintf("the new VM does not accept connections on port %d, as the source did before the cutover. It is on the network: open its console and see whether it started, then look at its services and its firewall.%s hcimig looked %d times in %s at %s (the last at %s: refused on port %d; the source accepted at %s)",
			before.Port, why, n, took, res.Addr, at, res.Port, before.At.Format(checkTime))
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, rowLook, text)
	case m.leaseWord(j, res.Addr) == addrlook.LeaseID:
		text := fmt.Sprintf("nobody answers at %s (%d looks in %s, ports %s). The source had it from DHCP, which may have given the new VM another one: hcimig knows it when the new system reports it", res.Addr, n, took, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	case before != nil && before.How == "refused" && j.refusedByOthers(res.Addr):
		text := fmt.Sprintf("connections to %s were refused before the cutover, and also while the new VM was off: something on the way refuses them, such as a firewall. hcimig cannot tell from here whether the new VM answers (%d looks in %s, ports %s): look from a machine in its network", res.Addr, n, took, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	case before != nil && (before.How == "accepted" || before.How == "refused"):
		mac := ""
		if was, now := m.newMACOf(j, res.Addr); now != "" {
			mac = fmt.Sprintf(" If both are in order, ask whoever runs the network whether it admits only registered MAC addresses: the new VM has %s, the source had %s.", now, was)
		}
		text := fmt.Sprintf("the new VM does not answer at %s, as the source did before the cutover. Open its console: its network card may have no IP address, or its firewall blocks.%s hcimig looked %d times in %s (the last at %s, ports %s; the source: port %d %s at %s)",
			res.Addr, mac+whyRefused(j), n, took, at, ports, before.Port, before.How, before.At.Format(checkTime))
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, rowLook, text)
	case isNew(j, res.Addr):
		// The source accepted from here before, and the new VM talked with this
		// manager from the network of its new address: the way is there.
		text, state := fmt.Sprintf("the new VM does not answer at its new address %s. hcimig looked %d times in %s (the last at %s, ports %s)", res.Addr, n, took, at, ports), rowUnknown
		if asked != nil && asked.How != "none" && m.fromNet(j, res.Addr) {
			state = rowLook
			text += strings.TrimSuffix(". Open its console: look whether its network card has this address, and whether its firewall lets others in."+whyRefused(j), ".")
		} else {
			text += ". The manager may have no way to that network: look from a machine there"
		}
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, state, text)
	case before != nil:
		text := fmt.Sprintf("the manager gets no answer from %s (%d looks in %s, ports %s), and got none before the cutover either. It probably cannot reach that network, so this says nothing about the machine", res.Addr, n, took, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	default:
		text := fmt.Sprintf("the manager gets no answer from %s (%d looks in %s, ports %s), and did not look before the cutover. By itself this says nothing about the machine", res.Addr, n, took, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	}
	m.save()
}

// vlansUnseen: an answer at addr says nothing of the other VLANs that the system has on its
// cards, behind which others may be all that it is there for. m.mu held.
func (m *Manager) vlansUnseen(j *Job, addr string) string {
	n := m.Nodes[j.SourceNode]
	if n == nil || n.Machine == nil {
		return ""
	}
	said, l := map[string]bool{}, []string(nil)
	for _, c := range jobMachine(j, n.Machine).NICs {
		if c.Within == nil {
			continue
		}
		at, _ := c.VLANOf(addr)
		if v := inventory.VLANsBut(c.Within.Tagged, at); v != "" && !said[v] { // the cards of a bond have the same
			said[v] = true
			l = append(l, c.Name+vlansOf(v))
		}
	}
	if len(l) == 0 {
		return ""
	}
	return ". This says nothing of its tagged VLANs: " + strings.Join(l, ", ") + ". Try one of them from a machine there"
}

// checkPendingLong: a machine has been "not checked yet" for longer than
// new VMs of its destination take. Where the platform can say whether the
// VM runs it is asked once (a VM that is off is a finding, one that runs
// is said so), and a person is told once. Never a failure by itself.
// m.mu held; the platform is asked outside it.
func (m *Manager) checkPendingLong(j *Job, waited time.Duration, how string) {
	r := j.Check.row(rowStarted)
	asked := r != nil && r.State == rowDone && m.askPower(j, "", func(j *Job, p string, err error) {
		if err != nil {
			j.logStep(trace.Info, "check.state", trace.PhSkip, "the platform could not be asked whether the new VM runs: "+err.Error(), nil)
		} else {
			m.startAnswered(j, p, time.Now())
		}
		if j.Check.State == checkPending {
			m.checkTellPending(j, waited, how)
		}
	})
	if !asked {
		m.checkTellPending(j, waited, how)
	}
}

// checkTellPending: the one telling of "not checked yet". m.mu held.
func (m *Manager) checkTellPending(j *Job, waited time.Duration, how string) {
	c := j.Check
	if c.Told != "" {
		return
	}
	c.Told = checkPending
	runs := ""
	if r := c.row(rowStarted); r != nil && r.State == rowChecked {
		runs = " The platform says the VM runs."
	}
	text := fmt.Sprintf("not checked yet, %s after its new VM was started: %s.%s That is not a failure by itself: ", durWords(time.Since(c.Since).Round(time.Minute).Seconds(), nil), c.Why, runs)
	if r := c.row(rowUp); c.waits() != "" && r != nil && r.State == rowChecked {
		if c.Waits == unseenWait {
			text += "look on the platform which network its card is connected to"
		} else {
			text += "look at that service on the new VM"
		}
	} else {
		text += "open the VM's console on the platform to see whether its system started. If it did not, choose See why it does not start: hcimig reads the VM's disks for the reason"
		if l := m.cardsRule(j); l != "" {
			text += ". If its screen stays black: " + l + ". Turn the VM off there, give it more memory or take out a card it does not need, and start it"
		}
	}
	j.logStep(trace.Info, "check.state", trace.PhSkip, fmt.Sprintf("%s (told after %s: %s). hcimig changes nothing by itself", text, durWords(waited.Round(time.Minute).Seconds(), nil), how),
		trace.F{"state": c.State, "waited_s": int64(waited.Seconds())})
	m.notify("problem", "check.pending", j, "migrated, "+text)
	m.save()
}

// checkWords: the one line for a person (the CLI; the console words it in
// its own language).
func checkWords(c *AfterCheck) string {
	if c == nil {
		return ""
	}
	switch c.State {
	case checkOK:
		return "Migrated, checked"
	case checkLook:
		return "Migrated, needs a look: " + c.Why
	case checkOff:
		return "Migrated, left off: " + c.Why
	}
	return "Migrated, not checked yet: " + c.Why
}
