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
//	         address, compared with one look before the cutover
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
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// First guesses, none measured at a real site yet. checkTellFirst is used
// until this manager has seen three new VMs of a destination come up;
// Settings (check_tell_minutes) fixes the wait instead.
var (
	checkTellFirst = 20 * time.Minute // as long as the guest tools are waited for before the job says what to look at
	checkTellMin   = 10 * time.Minute
	checkTellMax   = 2 * time.Hour
	checkStopAfter = 24 * time.Hour // then the tick no longer visits the machine; its state stays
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
}

func (a *AnswerLook) words() string {
	switch a.How {
	case "accepted":
		return fmt.Sprintf("%s accepted a connection on port %d", a.Addr, a.Port)
	case "refused":
		return fmt.Sprintf("%s refused a connection on port %d (a machine that is on the network and has nothing listening there does that)", a.Addr, a.Port)
	}
	return a.Addr + " did not answer"
}

// answerLook connects to each port in turn. An accepted connection ends
// the look; a refused one is remembered.
func answerLook(addr string, ports []int) AnswerLook {
	res := AnswerLook{Addr: addr, How: "none", At: time.Now().UTC()}
	for _, p := range ports {
		err := answerDial(addr, p, answerTimeout)
		if err == nil {
			res.Port, res.How = p, "accepted"
			return res
		}
		if errors.Is(err, syscall.ECONNREFUSED) && res.How == "none" {
			res.Port, res.How = p, "refused"
		}
	}
	return res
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
		return "off", "switched off for this machine"
	case "on":
		return "on", ""
	}
	if m.Options.NoAnswerLook {
		return "off", "switched off in Settings"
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
// with. Called when a cutover starts. Never waits: when every slot is
// busy there is no look before, and the look after can then only say
// "answers" or "not known". m.mu held.
func (m *Manager) answerBeforeStart(j *Job) {
	if mode, _ := m.answerMode(j); mode == "off" {
		j.AnswerBefore = nil
		return
	}
	addr := mainAddr(nodeIPs(m.Nodes[j.SourceNode]))
	if addr == "" {
		j.AnswerBefore = nil
		return
	}
	if b := j.AnswerBefore; b != nil && b.Addr == addr && time.Since(b.At) < 10*time.Minute {
		return // a second try of the same cutover
	}
	j.AnswerBefore = nil
	select {
	case answerSem <- struct{}{}:
	default:
		return
	}
	id, ports := j.ID, m.answerPorts(j)
	go func() {
		res := answerLook(addr, ports)
		<-answerSem
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if j == nil || j.State == "done" {
			return // too late to be a look "before"
		}
		j.AnswerBefore = &res
		j.logStep(trace.Info, "check.before", trace.PhOK, "before the cutover, from the manager: "+res.words()+". The same look is made after the new VM is started, and the two are compared",
			trace.F{"addr": res.Addr, "port": res.Port, "how": res.How})
		m.save()
	}()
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
func copiedAddrs(j *Job) []string {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.Final && p.Finalize != "" {
			var out []string
			for _, it := range addrlook.ItemsOf(nil, p.Finalize) {
				out = append(out, it.IP)
			}
			return out
		}
	}
	return nil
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

// leaseEnds: the copied system has no fixed IPv4 address (the adaptation
// read its settings), its new card has a MAC address of its own, and the
// platform does not hand it addr: the new VM will not hold the address the
// source had from DHCP.
func leaseEnds(j *Job, addr string) bool {
	what, _ := lastNetwork(j)
	return what == "dhcp" && !j.KeepMAC && !givenIP(j, addr)
}

// answerTargetFrom is answerTarget, and says whether the address is one
// set in the copied system's settings (the source reported none).
func (m *Manager) answerTargetFrom(j *Job) (addr, why string, fromCopy bool) {
	if mode, where := m.answerMode(j); mode == "off" {
		return "", "the look at its address is " + where, false
	}
	src := m.Nodes[j.SourceNode]
	// The address the source had when the cutover started: a person may
	// have given the source another one while the cutover waited (lab,
	// 2026-12-10: moved to .242 during the hold; the look then went there).
	srcAddr := mainAddr(m.cutIPs(j))
	rep := guestAddrs(j)
	if len(rep) > 0 && (srcAddr == "" || !contains(rep, srcAddr)) {
		if a := mainAddr(rep); a != "" {
			return a, "", false
		}
	}
	if srcAddr == "" {
		srcAddr = mainAddr(copiedAddrs(j))
		fromCopy = srcAddr != ""
	}
	if srcAddr == "" {
		return "", "hcimig knows no address of this machine to look at: the source reported none, the copied system's settings fix none (an address from DHCP cannot be known before the new system reports), and the new system has not reported its own", false
	}
	if len(rep) == 0 && leaseEnds(j, srcAddr) {
		// New card, new lease: the source's old address may already be
		// another machine's (the lab, 2026-12-15: it was, and its answer
		// was taken for the new VM's).
		return "", "the source had " + srcAddr + " from DHCP, and the new VM's card, which has a MAC address of its own, gets another one: hcimig knows it when the new system reports it", false
	}
	if len(rep) == 0 && j.after() == "keep" && src != nil && src.Machine != nil && !src.Machine.BootImage && src.online() {
		return "", "the source was left on the network with the address " + srcAddr + ": an answer would not say which of the two machines gave it", false
	}
	return srcAddr, "", fromCopy
}

// worst: the machine's state from its rows, and the sentence that goes
// with it.
func (c *AfterCheck) worst() (state, why string) {
	for i := range c.Rows {
		if c.Rows[i].State == rowLook {
			return checkLook, c.Rows[i].Text
		}
	}
	up := c.row(rowUp)
	if up != nil && up.State == rowChecked {
		return checkOK, ""
	}
	if up != nil {
		return checkPending, up.Text
	}
	return checkPending, "nothing has said yet that its system is up"
}

var checkRowOrder = map[string]int{rowStarted: 0, rowUp: 1, rowAnswers: 2, rowCards: 3, rowDisks: 4, rowAddr: 5, rowHook: 6, rowLive: 7, rowReport: 8}

// set puts a row in its place and reports whether anything changed.
func (c *AfterCheck) set(key, state, text string, now time.Time) bool {
	if r := c.row(key); r != nil {
		if r.State == state && r.Text == text {
			return false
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
	c.Why = why
	if st == was && (st != checkLook || why == wasWhy) {
		m.save()
		return
	}
	c.State, c.At = st, now
	vm := "the new VM"
	if j.VM != nil && j.VM.Name != "" {
		vm = fmt.Sprintf("the new VM %q", j.VM.Name)
	}
	switch st {
	case checkLook:
		j.logStep(trace.Warn, "check.state", trace.PhFail, "LOOK AT THE NEW VM"+vm[len("the new VM"):]+": the check after the cutover found: "+why+
			". hcimig changes nothing by itself: the new VM is left as it is and the source is left as it is. Look at the new VM's console; if the migration must be undone, choose Go back on the machine's page",
			trace.F{"state": st, "was": was})
		if c.Told != checkLook {
			c.Told = checkLook
			m.notify("problem", "check.look", j, "migrated, needs a look: "+why)
		}
		m.waveHoldBy(j, why)
	case checkOK:
		how := ""
		if up := c.row(rowUp); up != nil {
			how = up.Text
		}
		took := now.Sub(c.Since)
		j.logStep(trace.Info, "check.state", trace.PhOK, fmt.Sprintf("checked after the cutover, %s after the start of %s: %s", took.Round(time.Second), vm, how),
			trace.F{"state": st, "was": was, "after_s": int64(took.Seconds())})
		m.upTookAdd(j.Destination, took)
		m.waveHoldFixed(j, "its check after the cutover now says: checked")
	default:
		j.logStep(trace.Info, "check.state", "", "the check after the cutover: not checked yet: "+why, trace.F{"state": st, "was": was})
		if was == checkLook {
			m.waveHoldFixed(j, "what its check after the cutover had found is no longer so")
		}
	}
	m.save()
}

// checkUp: something said that the system of the new VM is up. The first
// word stands. m.mu held.
func (m *Manager) checkUp(j *Job, text string) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	if r := c.row(rowUp); r != nil && r.State == rowChecked {
		return
	}
	m.checkRow(j, rowUp, rowChecked, text)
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
	j.Check, j.Back = c, nil
	j.checkNext, j.checkLooking, j.checkAsking = time.Time{}, false, false
	manual := drv == nil || drv.Manual()
	ts := now.UTC().Format(checkTime)
	leftOff := false
	switch {
	case started:
		c.set(rowStarted, rowDone, "the platform took hcimig's order to start the new VM at "+ts+"; nothing has asked the platform since whether it runs", now)
	case manual:
		c.set(rowStarted, rowUnknown, "hcimig does not operate this destination: a person starts the new VM there, and hcimig does not know when", now)
	default:
		leftOff = true
		c.set(rowStarted, rowUnknown, "hcimig did NOT start the new VM, as set for this machine: nothing can be checked until it is started", now)
	}
	if leftOff {
		c.set(rowUp, rowUnknown, "the new VM is not started", now)
		c.Looks, c.Closed = len(answerAt), true
	} else {
		// Seen on the lab (2026-12-10): a scheduled task of the source ran
		// on the new VM from its first start. One line, for whoever checks.
		note := "what ran by itself on the source (scheduled tasks, timers, cron jobs) runs on the new VM too, from its first start"
		if a := cutAfter(j); (a == "keep" || a == "disconnect") && !m.srcKnownOff(j) {
			note += "; the source keeps running, so both run it now: what such a job writes elsewhere is written twice until one of them is stopped"
		}
		j.logStep(trace.Info, "check.note", "", note, nil)
		c.set(rowUp, rowUnknown, m.upAwaits(j), now)
		m.answerRowBegin(j, now)
	}
	m.cardsRowBegin(j, now)
	m.disksRowBegin(j, now)
	m.startedAnywayRow(j, now)
	m.liveRowBegin(j, now)
	m.verdictWanted(j)
	c.State = "" // so that the first judgement is recorded when it is "look"
	st, why := c.worst()
	if st == checkLook {
		m.checkJudge(j, now)
	} else {
		c.State, c.Why = st, why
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
		j.Check.set(rowAddr, rowLook, "a person started the new VM with its network cards DISCONNECTED, because an address of the source answered on its network: connect them on the platform when that machine is off the network", now)
	case strings.HasPrefix(v, "start:"):
		j.Check.set(rowAddr, rowLook, "a person started the new VM although "+strings.TrimPrefix(v, "start:")+" on its network: make sure that machine is off the network now, or two machines hold one address", now)
	}
}

// checkStarted: a person started, through hcimig, a new VM that the
// cutover had left off. The check starts from here. m.mu held.
func (m *Manager) checkStarted(j *Job, how string) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	now := time.Now()
	if r := c.row(rowStarted); r != nil && r.State != rowUnknown {
		return // it was started before: this start is only in the record
	}
	c.Since, c.Looks, c.Closed, c.Told = now, 0, false, ""
	c.set(rowStarted, rowDone, how+" at "+now.UTC().Format(checkTime)+"; nothing has asked the platform since whether it runs", now)
	c.set(rowUp, rowUnknown, m.upAwaits(j), now)
	m.answerRowBegin(j, now)
	j.checkNext = time.Time{}
	if m.checkOpen == nil {
		m.checkOpenFill()
	}
	m.checkOpen[j.ID] = true
	m.checkJudge(j, now)
}

// upAwaits: what could say that the system is up, for the "not checked
// yet" sentence. m.mu held.
func (m *Manager) upAwaits(j *Job) string {
	var by []string
	if j.Tools == "waiting" {
		by = append(by, "the platform's guest tools, once they are installed and answer from inside the VM")
	}
	if j.ToolsKey != nil {
		by = append(by, "the new system's own report at its first start, when it can reach the manager")
	}
	if a, _ := m.answerTarget(j); a != "" {
		by = append(by, "an answer on its address "+a)
	}
	if len(by) == 0 {
		return "nothing in hcimig can tell for this machine whether its system is up: open the VM's console on the platform"
	}
	return "nothing has said yet that its system is up. It would be said by: " + strings.Join(by, "; ")
}

func (m *Manager) answerRowBegin(j *Job, now time.Time) {
	c := j.Check
	addr, why, fromCopy := m.answerTargetFrom(j)
	if addr == "" {
		c.set(rowAnswers, rowUnknown, "not looked at: "+why, now)
		c.Looks = len(answerAt)
		return
	}
	c.Looks = 0
	from := ""
	if fromCopy {
		from = " (set in the copied system's own network settings; the source, read through its platform, reported no address)"
	}
	c.set(rowAnswers, rowUnknown, fmt.Sprintf("not looked at yet: the manager looks at %s%s from %s after the start", addr, from, answerAt[0]), now)
	j.checkNext = c.Since.Add(answerAt[0])
}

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

func (m *Manager) cardsRowBegin(j *Job, now time.Time) {
	c := j.Check
	what, rest := lastNetwork(j)
	switch what {
	case "scheduled":
		c.set(rowCards, rowDone, "the adaptation scheduled the fixed IP settings for the first start ("+rest+"); the new system has not said yet what it set", now)
	case "dhcp":
		c.set(rowCards, rowDone, "the source had no fixed IP settings (DHCP): there was nothing to give back", now)
	case "platform":
		c.set(rowCards, rowUnknown, rest+"; what its cards have is known when the new system reports its addresses", now)
	case "not-restored":
		c.set(rowCards, rowLook, "its fixed IP settings were NOT given back ("+rest+"): type them on the new VM's console, the record lists them", now)
	case "off":
		if rest == "" {
			rest = "switched off in Settings"
		}
		c.set(rowCards, rowUnknown, "its fixed IP settings were not given back, as chosen ("+rest+"): hcimig does not know what its cards have", now)
	default:
		c.set(rowCards, rowUnknown, "the adaptation changed no IP settings in this system (it keeps its own network configuration); hcimig knows what its cards have only when the new system reports its addresses", now)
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
	sched := ""
	if rest != "" {
		sched = "; scheduled were: " + rest
	}
	switch {
	case strings.HasPrefix(said, "set:") && len(missing) == 0:
		text := "the new system reports from its first start (" + at + "): " + said + sched
		if len(have) > 0 {
			text += "; it now has: " + strings.Join(have, ", ")
		}
		m.checkRow(j, rowCards, rowChecked, text)
	case len(have) > 0 && len(missing) == 0 && strings.Contains(said, "other setting(s) FAILED"):
		// The addresses are there; a setting given back besides them (IPv6
		// DNS, WINS, the connection's suffix ...) is not: the log names it.
		m.checkRow(j, rowCards, rowLook, "its first start reports \""+said+"\" ("+at+"): the new system has every fixed address ("+strings.Join(have, ", ")+
			"), and a setting given back besides them is not in place"+sched+". %SystemRoot%\\Temp\\hcimig-net.log in the new system names it (\"FAILED: ... has not got ...\") with netsh's answer; set it by hand")
	case len(missing) > 0:
		m.checkRow(j, rowCards, rowLook, "its first start reports \""+said+"\" ("+at+"), and the new system does not have "+strings.Join(missing, ", ")+
			" (it has: "+strings.Join(have, ", ")+")"+sched+". Look at its cards and at %SystemRoot%\\Temp\\hcimig-net.log there; type what is missing by hand")
	default:
		m.checkRow(j, rowCards, rowLook, "its first start reports \""+said+"\" ("+at+"): only the count is known here, not which card"+sched+
			". %SystemRoot%\\Temp\\hcimig-net.log in the new system names the card; type what is missing by hand")
	}
}

// checkAddrsSaid: the new system reported its addresses, and nothing was
// scheduled for its cards (a Linux system, or settings not given back).
// Every address the source had is there: checked. One is missing: said,
// not judged, because hcimig does not know whether the source's address
// was a fixed one. m.mu held.
func (m *Manager) checkAddrsSaid(j *Job) {
	c := j.Check
	if c == nil {
		return
	}
	r := c.row(rowCards)
	if what, _ := lastNetwork(j); what == "scheduled" || what == "not-restored" || r == nil || r.State == rowLook {
		return // the first start's own word decides there
	}
	have := guestAddrs(j)
	if len(have) == 0 {
		return
	}
	var want, missing []string
	srcIPs, whose := m.cutIPs(j), "the source had"
	if len(srcIPs) == 0 {
		// A source read through its platform: the addresses the copied
		// system's own settings fix.
		srcIPs, whose = copiedAddrs(j), "the copied system's settings fix"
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
	at := time.Now().UTC().Format(checkTime)
	switch {
	case len(want) == 0:
		m.checkRow(j, rowCards, rowUnknown, "the new system reports ("+at+") the addresses "+strings.Join(have, ", ")+"; hcimig knows no address of the source to compare them with")
	case len(missing) == 0:
		m.checkRow(j, rowCards, rowChecked, "the new system reports ("+at+") every address "+whose+": "+strings.Join(want, ", "))
	default:
		m.checkRow(j, rowCards, rowUnknown, "the new system reports ("+at+") the addresses "+strings.Join(have, ", ")+"; of the source's, it does not have "+strings.Join(missing, ", ")+
			". hcimig does not know whether that was a fixed address (one given by DHCP may change): look if this machine is reached by it")
	}
}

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
		c.set(rowDisks, rowLook, fmt.Sprintf("%d of its %d disks are NOT visible to its system: the new VM runs on IDE, which shows only %d", j.IDEHidden, n, n-j.IDEHidden), now)
	case strings.Contains(log, "For the first start the policy is \"online\""):
		c.set(rowDisks, rowDone, fmt.Sprintf("the adaptation set this Windows to bring its %d data disk(s) online at the first start; nothing has looked inside the system since (its list of disks is in %%SystemRoot%%\\Temp\\hcimig-disks.log there)", n-1), now)
	case strings.Contains(log, "fix_disks_online=0"):
		c.set(rowDisks, rowUnknown, fmt.Sprintf("the new-disk policy of this Windows was left as it is, as chosen: its %d data disk(s) may come up offline; bring them online in Disk Management", n-1), now)
	default:
		c.set(rowDisks, rowUnknown, fmt.Sprintf("the adaptation had nothing to change for its %d data disk(s), and nothing has looked inside the system", n-1), now)
	}
}

// checkOpenFill builds the set of machines the tick visits, once after a
// start of the manager. m.mu held.
func (m *Manager) checkOpenFill() {
	m.checkOpen = map[string]bool{}
	for id, j := range m.Jobs {
		if j.State == "done" && j.Check != nil && !j.Check.Closed {
			m.checkOpen[id] = true
		}
	}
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
		c := j.Check
		after := now.Sub(c.Since)
		if c.answerOpen() && !j.checkLooking && !now.Before(j.checkNext) {
			m.answerLookStart(j, now)
		}
		if c.State == checkPending && c.Told == "" && !j.checkAsking {
			if w, how := m.checkTellAfter(j.Destination); after >= w {
				m.checkPendingLong(j, w, how)
			}
		}
		if after > checkStopAfter || !c.answerOpen() && !j.checkLooking && !j.checkAsking && (c.State != checkPending || c.Told != "") {
			c.Closed = true
			delete(m.checkOpen, id)
			m.save()
		}
	}
}

// answerLookStart makes the next look at the machine's address, outside
// the lock. m.mu held.
func (m *Manager) answerLookStart(j *Job, now time.Time) {
	c := j.Check
	addr, why := m.answerTarget(j)
	if addr == "" {
		c.Looks = len(answerAt)
		m.checkRow(j, rowAnswers, rowUnknown, "not looked at: "+why)
		return
	}
	select {
	case answerSem <- struct{}{}:
	default:
		j.checkNext = now.Add(15 * time.Second) // every slot is busy: a little later
		return
	}
	j.checkLooking = true
	c.Looks++
	n, id, since, ports := c.Looks, j.ID, c.Since, m.answerPorts(j)
	go func() {
		res := answerLook(addr, ports)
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
		m.answerSaid(j, res, n)
		m.applyJobNotes()
	}()
}

// answerSaid takes the result of look n. m.mu held.
func (m *Manager) answerSaid(j *Job, res AnswerLook, n int) {
	c := j.Check
	after := res.At.Sub(c.Since).Round(time.Second)
	at := res.At.Format(checkTime)
	before := j.AnswerBefore
	if before != nil && before.Addr != res.Addr {
		before = nil // another address than the one looked at before
	}
	ports := fmt.Sprint(m.answerPorts(j))
	f := trace.F{"addr": res.Addr, "port": res.Port, "how": res.How, "look": n, "after_s": int64(after.Seconds())}
	last := n >= len(answerAt)
	switch {
	case res.How == "accepted":
		c.Looks = len(answerAt)
		text := fmt.Sprintf("%s, from the manager, at %s (%s after the start)", res.words(), at, after)
		if before != nil && before.How == "accepted" {
			text += "; before the cutover the source accepted there too"
		}
		j.logStep(trace.Info, "check.answers", trace.PhOK, "the new VM answers on its address: "+text, f)
		c.set(rowAnswers, rowChecked, text, time.Now())
		if r := c.row(rowUp); r == nil || r.State != rowChecked {
			c.set(rowUp, rowChecked, fmt.Sprintf("it answers on the network (%s port %d, %s), which a system that did not start does not", res.Addr, res.Port, at), time.Now())
		}
		m.checkJudge(j, time.Now())
	case res.How == "refused" && (before == nil || before.How != "accepted"):
		c.Looks = len(answerAt)
		j.logStep(trace.Info, "check.answers", trace.PhOK, "the new VM's address answers: "+res.words()+" at "+at, f)
		m.checkRow(j, rowAnswers, rowChecked, fmt.Sprintf("%s, from the manager, at %s (%s after the start): the address is on the network. That alone does not say that its system is up", res.words(), at, after))
	case !last:
		j.checkNext = c.Since.Add(answerAt[n])
		m.checkRow(j, rowAnswers, rowUnknown, fmt.Sprintf("no answer yet: %s at %s (look %d of %d, %s after the start); the next look is %s after the start", res.words(), at, n, len(answerAt), after, answerAt[n]))
	case before != nil && before.How == "accepted" && res.How == "refused":
		text := fmt.Sprintf("before the cutover %s accepted connections on port %d (%s); since the new VM was started it has not accepted one in %d looks over %s (the last at %s: refused on port %d). The machine is on the network, and what answered there before does not: look at its services and its firewall",
			res.Addr, before.Port, before.At.Format(checkTime), n, after, at, res.Port)
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, rowLook, text)
	case before != nil && (before.How == "accepted" || before.How == "refused"):
		text := fmt.Sprintf("before the cutover the manager reached %s (port %d %s, %s); since the new VM was started it has not answered in %d looks over %s (the last at %s, ports %s). Open the new VM's console: its card may have no address, or its firewall may refuse now",
			res.Addr, before.Port, before.How, before.At.Format(checkTime), n, after, at, ports)
		j.logStep(trace.Warn, "check.answers", trace.PhFail, text, f)
		m.checkRow(j, rowAnswers, rowLook, text)
	case before != nil:
		text := fmt.Sprintf("the manager gets no answer from %s (%d looks over %s, ports %s), and it got none before the cutover either: it probably cannot reach that network, so this says nothing about the machine", res.Addr, n, after, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	default:
		text := fmt.Sprintf("the manager gets no answer from %s (%d looks over %s, ports %s), and there is no look from before the cutover to compare with: this says nothing about the machine by itself", res.Addr, n, after, ports)
		j.logStep(trace.Info, "check.answers", trace.PhSkip, text, f)
		m.checkRow(j, rowAnswers, rowUnknown, text)
	}
	m.save()
}

// checkPendingLong: a machine has been "not checked yet" for longer than
// new VMs of its destination take. Where the platform can say whether the
// VM runs it is asked once (a VM that is off is a finding, one that runs
// is said so), and a person is told once. Never a failure by itself.
// m.mu held; the platform is asked outside it.
func (m *Manager) checkPendingLong(j *Job, waited time.Duration, how string) {
	c := j.Check
	drv, err := m.driverFor(j)
	if err == nil && !drv.Manual() && j.VM != nil {
		if pr, ok := drv.(dest.PowerReporter); ok {
			if r := c.row(rowStarted); r != nil && r.State == rowDone {
				j.checkAsking = true
				vm, id, since := *j.VM, j.ID, c.Since
				go func() {
					p, err := pr.Power(&vm)
					m.mu.Lock()
					defer m.mu.Unlock()
					j := m.Jobs[id]
					if j == nil {
						return
					}
					j.checkAsking = false
					if j.Check == nil || j.State != "done" || !j.Check.Since.Equal(since) {
						return
					}
					at := time.Now().UTC().Format(checkTime)
					switch {
					case err != nil:
						j.logStep(trace.Info, "check.state", trace.PhSkip, "the platform could not be asked whether the new VM runs: "+err.Error(), nil)
					case p == "running":
						m.checkRow(j, rowStarted, rowChecked, "the platform says the new VM runs (asked "+at+")")
					case p == "stopped":
						m.checkRow(j, rowStarted, rowLook, fmt.Sprintf("the platform says the new VM is NOT running (stopped; asked %s, %s after hcimig started it)", at, time.Since(since).Round(time.Minute)))
					default:
						m.checkRow(j, rowStarted, rowDone, fmt.Sprintf("the platform took hcimig's order to start the new VM; asked %s whether it runs, it says %q", at, p))
					}
					if j.Check.State == checkPending {
						m.checkTellPending(j, waited, how)
					}
					m.applyJobNotes()
				}()
				return
			}
		}
	}
	m.checkTellPending(j, waited, how)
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
	text := fmt.Sprintf("not checked yet, %s after its new VM was started: %s.%s That is not a failure by itself: open the VM's console on the platform to see whether its system started",
		time.Since(c.Since).Round(time.Minute), c.Why, runs)
	j.logStep(trace.Info, "check.state", trace.PhSkip, fmt.Sprintf("%s (told after %s: %s). hcimig changes nothing by itself", text, waited.Round(time.Minute), how),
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
	}
	return "Migrated, not checked yet: " + c.Why
}
