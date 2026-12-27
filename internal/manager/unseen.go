package manager

// A new VM that nobody has seen on the network.
//
// The platform's guest tools say that a system is up over a channel of their own:
// they need no network. A shop's server that moves into the head office comes up
// there with the shop's address and reaches nobody, and was called "checked": the
// source had been left on, so its address was not asked after the start, or the
// manager had no way to that network before the cutover either. The old machine went
// on working, and nobody noticed until it was switched off (found by reading,
// 2026-12-25).
//
// What is known: before the start the new VM's network was looked at for the
// source's addresses while the source was on with them, and nobody answered. So
// the two are on networks that do not meet, and the new VM has an address of the
// other one. Such a machine is "checked" when its own system reported or its address
// answered, and needs a look when neither happened a while after its system was up.

import (
	"net"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/trace"
)

// unseenWait: what such a machine waits for (AfterCheck.Waits) from the start on.
const unseenWait = "its system is up. hcimig has not seen it on the network yet: its card is on another network than the source, whose IP address it has"

// unseenText begins the row of one that was not seen in time.
const unseenText = "its system is up, but hcimig has not seen it on the network"

// unseenAfter: how long after its system was up its report is waited for. The
// first start sets the network and reports before it installs the tools. A system
// that has nothing in it which reports is not waited for.
var unseenAfter = 10 * time.Minute

// unseenWaits: what the check of a new VM on another network than the source waits
// for until something was heard from it there; "" for every other. m.mu held.
func (m *Manager) unseenWaits(j *Job) string {
	if c := j.Check; c.HeardAt != nil || c.Person != nil || m.elsewhere(j) == "" {
		return ""
	}
	return unseenWait
}

// elsewhere: the address of the source with which the new VM comes up on
// another network than the source's; "" when that is not known. m.mu held.
func (m *Manager) elsewhere(j *Job) string {
	ips := m.cutIPs(j)
	switch {
	case j.VMCardsOff != nil:
		return "" // its cards are disconnected: said in its own row
	case j.NetApart == "look":
	case j.NetApart == "" && len(ips) == 0:
		// A source read through its platform that named no address: the ones
		// in the copied system's settings, which the look was made for.
		r, _ := addrlook.LastResult(finalLog(j))
		if ips = copiedAddrs(j); m.apartFor(j, r, m.Nodes[j.SourceNode], ips) != "look" {
			return ""
		}
	default:
		return ""
	}
	a := j.lookAddr(ips)
	if a == "" || isNew(j, a) || givenIP(j, a) || m.leaseWord(j, a) != "" || m.leaseEnds(j, a) {
		return "" // it gets an address of the network it is on
	}
	return a
}

// unseenTick: a new VM whose system is up and that nobody has seen on the network
// in time needs a look. m.mu held.
func (m *Manager) unseenTick(j *Job, now time.Time) {
	c := j.Check
	up, ans := c.row(rowUp), c.row(rowAnswers)
	if c.Waits != unseenWait || c.answerOpen() || j.checkLooking || up == nil || up.State != rowChecked {
		return
	}
	since := up.At
	if r := c.row(rowAddr); r != nil && r.State == rowDone && r.At.After(since) {
		since = r.At // its cards were connected after its start (connectNew)
	}
	if j.ToolsKey != nil && now.Sub(since) < unseenAfter {
		return
	}
	c.Waits = ""
	a := m.elsewhere(j)
	if a == "" || ans != nil && ans.State == rowLook { // its cards were disconnected; or its silence is a finding already
		m.checkJudge(j, now)
		return
	}
	text := unseenText + ". It has the source's IP address " + a + ", and its card is on another network than the source: before the start nobody answered for that address there, although the source was on. " +
		"Connect the card to the right network on the platform, or give the new VM an address of the network it is on. If it is meant to be like this, choose Mark as checked"
	j.logStep(trace.Warn, "check.unseen", trace.PhFail, text, trace.F{"addr": a, "after_s": int64(now.Sub(c.Since).Seconds())})
	m.checkRow(j, rowAnswers, rowLook, text)
}

// unseenOpen: the tick has still to decide on a new VM that nobody has seen: for as
// long as its system is waited for, and then for the time its report has. m.mu held.
func (c *AfterCheck) unseenOpen(now time.Time) bool {
	up := c.row(rowUp)
	return c.Waits == unseenWait && (now.Sub(c.Since) <= checkStopAfter || up != nil && up.State == rowChecked)
}

// heard: the new system itself reported over the network. m.mu held.
func (m *Manager) heard(j *Job) {
	c := j.Check
	if c == nil || j.State != "done" {
		return
	}
	now := time.Now()
	if c.HeardAt == nil {
		at := now.UTC()
		c.HeardAt = &at
	}
	switch r := c.row(rowAnswers); {
	case c.Waits == unseenWait:
		c.Waits = ""
		m.checkJudge(j, now)
	case unseenRow(r):
		_, why := m.answerTarget(j)
		if why == "" { // it reports another address, or its source is off by now: asked now (answersKnown)
			why = "it reported by itself"
		}
		m.checkRow(j, rowAnswers, rowUnknown, notLookedAt+why)
	}
}

// unseenRow: the row says that nobody has seen the new VM on the network.
func unseenRow(r *CheckRow) bool {
	return r != nil && r.State == rowLook && strings.HasPrefix(r.Text, unseenText)
}

// usableIPs: the IPv4 addresses of the list that a machine on a network has.
func usableIPs(l []string) (out []string) {
	for _, a := range l {
		if ip := net.ParseIP(a); ip != nil && ip.To4() != nil && ip.IsGlobalUnicast() {
			out = append(out, ip.To4().String())
		}
	}
	return out
}
