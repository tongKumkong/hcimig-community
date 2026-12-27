package manager

// The address look long before the cutover.
//
// The look at the end of the final copy (addrcheck.go) finds another machine that has an
// address of the source on the new VM's network. Where the source goes off before that copy
// it is off by then, for a cutover that does not happen: 13 minutes and a half once on the
// lab. The new VM waits on that network, in the boot image, from its creation on. So it
// looks there when a copy has ended well, every six hours after that, and once more before a
// planned cutover. What it finds stands on the machine's page and in the Cut over dialog, and
// a cutover waits for it before its first step. The new VM looks every five minutes then, and
// the cutover goes on by itself.
//
// It goes by the same rules as the look at the end (addrSort), but for two: the source is
// expected to answer, it is on; and an address from DHCP, or one that two servers share, is
// not asked for, because who may have it now says nothing of later.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	aheadEvery = 6 * time.Hour
	aheadPlan  = 15 * time.Minute // so long before a planned cutover it is looked once more
	aheadAgain = 5 * time.Minute  // while somebody has one of the addresses
)

// addrAllTheSame is said where a person let the new VM start all the same.
const addrAllTheSame = "A person chose to cut over all the same: unless that machine goes off the network, two machines have one IP address"

// AddrAhead is what the new VM saw then.
type AddrAhead struct {
	At time.Time `json:"at"`
	// Of: what it was asked for, and where. Something else is looked for at once.
	Of    string       `json:"of"`
	Taken []AddrAnswer `json:"taken,omitempty"`
	// AcceptedAt: a person lets the new VM start beside these machines.
	AcceptedAt *time.Time `json:"accepted_at,omitempty"`
	AcceptedBy string     `json:"accepted_by,omitempty"`
}

// aheadLook is a look that was asked for.
type aheadLook struct {
	id, of string
	at     time.Time
}

// aheadItems: the addresses that the new VM will have as soon as it starts, as far as they
// are known: those that a person chose, and of the source's the fixed ones that stay. cards:
// how many the source has. m.mu held.
func (m *Manager) aheadItems(j *Job) (items []addrlook.Item, cards int) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return nil, 0
	}
	mc, all, shared := jobMachine(j, src.Machine), m.chosenAddrs(j), inventory.SharedAddrs(j.StandIns)
	said := false // one that names no router does not say either what is from DHCP
	for _, n := range mc.NICs {
		said = said || n.Gateway != ""
	}
	for _, it := range addrlook.ItemsOf(mc, "") {
		i := it.Card
		if said && i >= 0 && i < len(mc.NICs) && (i >= len(all) || all[i] == nil) && it.IP != mc.NICs[i].DHCP && !contains(shared, it.IP) {
			items = append(items, it)
		}
	}
	for i, c := range all {
		if c != nil && !c.tenant {
			items = append(items, addrlook.Item{IP: c.ip, Card: i})
		}
	}
	return items, len(mc.NICs)
}

// aheadTick asks the new VM n to look, where the time has come, and takes its answer. It
// comes with every status of n. m.mu held.
func (m *Manager) aheadTick(n *Node) {
	j := m.Jobs[n.JobID]
	if j == nil || j.Receiver != n.ID {
		return
	}
	now := m.now()
	if j.aheadLook != nil {
		m.aheadSaid(j, n, now)
		return
	}
	if !j.aheadSoon && now.Before(j.aheadNext) {
		return
	}
	j.aheadNext = now.Add(time.Minute)
	switch j.State {
	case "ready", "synced", "failed": // from these a cutover can be ordered
	default:
		return
	}
	if j.busy != "" || j.netLook != nil || j.SourceHold != nil || j.Test != nil || !j.StartDest || m.addrMode(j) != "hold" || m.starterFor(j) == nil {
		return
	}
	items, cards := m.aheadItems(j)
	if len(items) == 0 {
		j.AddrAhead, j.aheadSoon = nil, false
		return
	}
	of := addrlook.FormatItems(items)
	for i := 0; i < m.newCards(j); i++ {
		if own := m.ownNet(j, i); own != nil {
			of += " in " + subnet(own.Addr)
		}
	}
	if a := j.AddrAhead; a != nil && a.Of == of && !j.aheadSoon {
		every, at := aheadEvery, m.plannedAt(j)
		if len(a.Taken) > 0 {
			every = aheadAgain
		} else if at != nil && at.Sub(now) < aheadPlan {
			every = aheadPlan
		}
		if now.Sub(a.At) < every {
			return
		}
	}
	j.aheadSoon = false
	j.aheadLook = &aheadLook{id: proto.NewToken()[:12], of: of, at: now}
	m.enqueue(n, Command{Cmd: "addr-probe", Job: j.ID, Pass: j.PassNo, Options: copyMAC(j.VM, map[string]string{"id": j.aheadLook.id, "addrs": addrlook.FormatItems(items), "cards": fmt.Sprint(cards), "for": "network"})})
}

// lookAhead lets the new VM look now, unless it has just done so: a person is about to order
// the cutover. m.mu held.
func (m *Manager) lookAhead(j *Job) {
	if a := j.AddrAhead; a == nil || m.now().Sub(a.At) > time.Minute {
		j.aheadSoon = true
	}
}

// aheadSaid takes the answer from n's status. m.mu held.
func (m *Manager) aheadSaid(j *Job, n *Node, now time.Time) {
	l := j.aheadLook
	var st transfer.Status
	if json.Unmarshal(n.Status, &st) != nil || st.AddrLook == nil || st.AddrLook.ID != l.id {
		if now.Sub(l.at) > 2*AddrLookWait { // a boot image from before this order: nothing is known
			j.aheadLook, j.aheadNext = nil, now.Add(time.Hour)
		}
		return
	}
	j.aheadLook = nil
	if j.State == "cutover" || j.State == "done" { // its own look follows
		return
	}
	r, ok := addrlook.ParseResult(st.AddrLook.Result)
	if !ok {
		j.aheadNext = now.Add(time.Hour)
		return
	}
	was, is := j.AddrAhead, &AddrAhead{At: now.UTC(), Of: l.of}
	for _, f := range r.Found {
		if f.NotLooked != "" { // a card without a link, or the like: what was known of it stays
			if was != nil {
				for _, a := range was.Taken {
					if a.IP == f.IP {
						is.Taken = append(is.Taken, a)
					}
				}
			}
			continue
		}
		for i := range j.NewAddrs {
			if ip, _, _ := strings.Cut(j.NewAddrs[i].Address, "/"); ip == f.IP {
				j.NewAddrs[i].TakenBy = f.MAC
			}
		}
	}
	own, _, _ := m.addrSort(j, r, m.Nodes[j.SourceNode])
	for _, a := range own {
		if !a.Source && a.Lease != addrlook.LeaseID {
			is.Taken = append(is.Taken, a)
		}
	}
	j.AddrAhead = is
	switch {
	case was.takenBy(is.Taken) && len(is.Taken) > 0:
		is.AcceptedAt, is.AcceptedBy = was.AcceptedAt, was.AcceptedBy
	case len(is.Taken) > 0:
		j.logStep(trace.Warn, "address.ahead", trace.PhFail, m.aheadText(j)+". A cutover waits until that machine is off the network", trace.F{"result": st.AddrLook.Result})
		if m.plannedAt(j) != nil {
			m.notify("problem", "address.taken", j, m.aheadText(j)+". A cutover waits until that machine is off the network")
		}
	case was != nil && len(was.Taken) > 0:
		j.logStep(trace.Info, "address.ahead", trace.PhOK, "no other machine has "+addrLooked(r)+" on the new VM's network any more", trace.F{"result": st.AddrLook.Result})
	}
	m.save()
}

// takenBy: these are the machines that a found, and no others.
func (a *AddrAhead) takenBy(l []AddrAnswer) bool {
	if a == nil || len(a.Taken) != len(l) {
		return false
	}
	has := map[string]bool{}
	for _, x := range a.Taken {
		has[x.IP+" "+x.MAC] = true
	}
	for _, x := range l {
		if !has[x.IP+" "+x.MAC] {
			return false
		}
	}
	return true
}

// takenAhead: who has an address that the new VM of j is to get. m.mu held.
func (m *Manager) takenAhead(j *Job) []AddrAnswer {
	if j.AddrAhead == nil || j.State == "cutover" || j.State == "done" || m.addrMode(j) != "hold" {
		return nil
	}
	if len(j.AddrAhead.Taken) == 0 {
		return nil
	}
	// Not one that a person has replaced since. The new VM looks for the other one at once,
	// but not while a cutover waits: that one could not be run again (lab, 2026-12-27).
	items, _ := m.aheadItems(j)
	var l []AddrAnswer
	for _, a := range j.AddrAhead.Taken {
		for _, it := range items {
			if it.IP == a.IP {
				l = append(l, a)
				break
			}
		}
	}
	return l
}

// aheadText says who that is. m.mu held.
func (m *Manager) aheadText(j *Job) string {
	var l []string
	for _, a := range m.takenAhead(j) {
		l = append(l, fmt.Sprintf("%s (MAC address %s)", a.IP, a.MAC))
	}
	return "another machine on the new VM's network has an IP address that the new VM is to get: " + strings.Join(l, ", ")
}

// takenWait: why a cutover of j waits for that before its first step, or "". m.mu held.
func (m *Manager) takenWait(j *Job) string {
	if len(m.takenAhead(j)) == 0 || j.AddrAhead.AcceptedAt != nil {
		return ""
	}
	return fmt.Sprintf("%s. Take that machine off the network, or choose another address for the new VM. hcimig looks every %d minutes", m.aheadText(j), int(aheadAgain/time.Minute))
}

// addrAccepted: a person has said that the new VM starts beside these machines. m.mu held.
func (m *Manager) addrAccepted(j *Job, l []AddrAnswer) bool {
	return j.AddrAhead != nil && j.AddrAhead.AcceptedAt != nil && j.AddrAhead.takenBy(l)
}

// acceptAddress is the job action accept-address: "yes", or "no" to take that back. Who said
// it is added by the route (noteCutoverBy). m.mu held.
func (m *Manager) acceptAddress(j *Job, arg string) error {
	if j.State == "cutover" || j.State == "done" {
		return errors.New("the cutover has started or is over")
	}
	switch a := j.AddrAhead; arg {
	case "yes":
		if len(m.takenAhead(j)) == 0 {
			return errors.New("no other machine is known to have an IP address that the new VM is to get: there is nothing to accept")
		}
		now := m.now().UTC()
		a.AcceptedAt, a.AcceptedBy = &now, ""
		j.logStep(trace.Warn, "address.ahead", trace.PhOK, m.aheadText(j)+". "+addrAllTheSame, nil)
	case "no", "off":
		if a != nil && a.AcceptedAt != nil {
			a.AcceptedAt, a.AcceptedBy = nil, ""
			j.logStep(trace.Info, "address.ahead", trace.PhSkip, "the choice to cut over all the same was taken back", nil)
		}
	default:
		return errors.New("arg: \"yes\" (cut over although another machine has an IP address that the new VM is to get) or \"no\"")
	}
	m.save()
	return nil
}

// addressTaken: a cutover of j would wait for that. m.mu held.
func (m *Manager) addressTaken(j *Job) bool { return m.takenWait(j) != "" }

// waitsBefore: why a cutover of j waits before its first step, with nothing done to its
// source, and the step that says so. m.mu held.
func (m *Manager) waitsBefore(j *Job) (why, step string) {
	if why = m.ordersWait(j); why != "" {
		return why, "cutover.wait-orders"
	}
	return m.takenWait(j), "cutover.wait-address"
}
