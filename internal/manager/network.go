package manager

import (
	"net"
	"strings"

	"hcimig/internal/trace"
)

// A migrated Windows sees its new network card as new hardware and would
// start with DHCP. The guest adaptation (finalize.sh, block winnet) reads
// the fixed IP settings from the copied system and schedules them for the
// first start when it can tell which card they belong to; it says what it
// did in one line:
//
//	[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)
//	[finalize] RESULT network=dhcp (nothing to restore)
//	[finalize] RESULT network=not-restored (<why>)
//	[finalize] RESULT network=off (switched off in Settings)
//	[finalize] RESULT network=off (switched off for this machine)
//	[finalize] RESULT network=off (a test VM is not given the source's addresses)
//	[finalize] RESULT network=platform (the source's fixed address is not in the new network, ...)
//
// The machine's page shows it next to the result of the cutover.

// networkResult is the text after "RESULT network=" in the adaptation's
// log, or "" when there is none (Linux, or an image older than this).
func networkResult(log string) string {
	const key = "RESULT network="
	for _, l := range strings.Split(log, "\n") {
		if i := strings.Index(l, key); i >= 0 {
			return strings.TrimSpace(l[i+len(key):])
		}
	}
	return ""
}

// networkNote adds what happened to the fixed IP settings to the job's
// detail after the cutover, and a line in its log when the engineer has
// to type them. m.mu held.
func (m *Manager) networkNote(j *Job) {
	if len(j.Passes) == 0 {
		return
	}
	r := j.Passes[len(j.Passes)-1].Network
	what, rest := r, ""
	if i := strings.Index(r, " ("); i >= 0 {
		what, rest = r[:i], strings.TrimSuffix(r[i+2:], ")")
	}
	switch what {
	case "scheduled":
		j.Detail += "; " + netScheduled + rest + "), result in %SystemRoot%\\Temp\\hcimig-net.log"
		if j.ToolsKey == nil {
			j.Detail += "; this system does not report it: " + netLookYourself
		}
	case "dhcp":
		j.Detail += "; IP settings: DHCP, as on the source"
	case "platform":
		j.Detail += "; IP settings: " + rest
	case "not-restored":
		j.Detail += "; fixed IP settings: not given back (" + rest + "). Set them on the new VM's console, the log lists them"
		j.addLog("set the fixed IP settings yourself on the new VM's console: " + rest + ". The lines \"network: not given back\" above list them")
	case "off":
		if rest == "" {
			rest = "switched off in Settings"
		}
		j.Detail += "; fixed IP settings: not given back (" + rest + ")"
	}
}

// What the job's line says of scheduled settings before and after the new
// system has spoken.
const (
	netScheduled = "fixed IP settings: the new system sets them at its first start ("
	netSetSaid   = "fixed IP settings: in place, as the new system reports ("
	netBadSaid   = "fixed IP settings: not all in place, as the new system reports ("
)

// netSaidBefore: how releases before 2026-12-26 began it, in a line that is
// still there.
var netSaidBefore = []string{"fixed IP settings: given back by themselves at the first start (", "fixed IP settings: set at the first start, as the new system itself reports (",
	"fixed IP settings: NOT all set at the first start, as the new system itself reports ("}

// netLookYourself: what to do where the new system does not report.
const netLookYourself = "look at its network cards on the VM's console (ipconfig /all)"

// networkFirstStart: the new Windows said what its first-start script found
// after it gave the cards their fixed settings (the RESULT line of
// hcimig-net.log, sent along with the tools report): "set: 2 of 2 ..." or
// "not all set: 1 of 2 ...". Until then the job's line only says what was
// scheduled (seen on the lab, 2026-12-06: the line went on saying "given
// back by themselves" beside a log that said FAILED). said: untrusted
// text, cleaned by the caller. m.mu held.
func (m *Manager) networkFirstStart(j *Job, said string) {
	ok := strings.HasPrefix(said, "set:")
	to := netBadSaid
	if ok {
		to = netSetSaid
	}
	for _, from := range append([]string{netScheduled, netSetSaid, netBadSaid}, netSaidBefore...) {
		if from != to && strings.Contains(j.Detail, from) {
			j.Detail = strings.Replace(j.Detail, from, to, 1)
			break
		}
	}
	m.checkCardsSaid(j, said) // the row "cards" of the check after the cutover
	if ok {
		j.logStep(trace.Info, "network.first-start", trace.PhOK, "fixed IP settings: the new system reports from its first start: "+said, trace.F{"said": said})
		return
	}
	j.logStep(trace.Warn, "network.first-start", trace.PhFail, "look at the fixed IP settings on the new VM: its first start reports \""+said+
		"\". Look at its cards (ipconfig /all) and at %SystemRoot%\\Temp\\hcimig-net.log there, which names the card and has netsh's answers. Set what is missing yourself; the lines \"network:\" above list the settings", trace.F{"said": said})
}

// cardAddr is what the adaptation is told of one card of the new VM: the
// address chosen for it and the subnet it goes to (finalize.sh, block
// cardaddrs). Empty where nothing is known.
type cardAddr struct {
	IP   string `json:"ip,omitempty"`
	CIDR string `json:"cidr,omitempty"`
	GW   string `json:"gw,omitempty"`
	DHCP bool   `json:"dhcp,omitempty"`
	// Set: a person chose IP: it is written into the copied system, with DNS where
	// some were given. Was: the addresses the source's card has. Tenant: the
	// platform's tools set the address of the card's subnet as well (newaddr.go).
	Set    bool   `json:"set,omitempty"`
	DNS    string `json:"dns,omitempty"`
	Was    string `json:"was,omitempty"`
	Tenant bool   `json:"tenant,omitempty"`
}

// cardAddrList: one entry per card of a job that goes to an SCP tenant;
// known is false when nothing is known of any of them. Without it a Windows got
// the source's fixed address back on a subnet that had given its card another
// one, and nothing reached it until the platform's tools were installed (the
// lab, 2026-12-14). m.mu held.
func (m *Manager) cardAddrList(j *Job) ([]cardAddr, bool) {
	t := j.Target
	if t == nil || t.SCP == "" {
		return nil, false
	}
	pl := m.scpc.place(t.SCP, t.Tenant, t.Pool)
	out, known := make([]cardAddr, len(t.Cards)), false
	for i, cd := range t.Cards {
		out[i].IP = cd.IP
		if pl != nil && cd.Network != "" {
			if n, ok := findNetwork(pl.Networks, cd.Network); ok && n.Kind == "vpc" {
				out[i].CIDR, out[i].GW, out[i].DHCP = n.CIDR, n.Gateway, n.DHCP
			}
		}
		known = known || out[i].IP != "" || out[i].CIDR != ""
	}
	return out, known
}

// onlyTenant: every card of the new VM goes to a subnet of an SCP tenant,
// into which the manager has a way only where somebody made one. m.mu held.
func (m *Manager) onlyTenant(j *Job) bool {
	cards, _ := m.cardAddrList(j)
	for _, c := range cards {
		if c.CIDR == "" {
			return false
		}
	}
	return len(cards) > 0
}

// tenantGives: addr was chosen for a card that goes to a subnet of an SCP tenant.
func tenantGives(j *Job, addr string) bool {
	for i := 0; j.Target != nil && i < len(j.Target.Cards); i++ {
		if j.inTenant(i) && j.Target.Cards[i].IP == addr {
			return true
		}
	}
	return false
}

// tenantAway: every card of the new VM goes to a subnet of an SCP tenant
// and addr lies in none of them. The address look is made from the network
// the copy runs on, which is another one: a machine that answers for addr
// there cannot meet the new VM. An address inside a subnet still counts,
// and so does every card whose network is not known. m.mu held.
func (m *Manager) tenantAway(j *Job, addr string) bool {
	cards, _ := m.cardAddrList(j)
	ip := net.ParseIP(addr)
	if len(cards) == 0 || ip == nil {
		return false
	}
	for _, c := range cards {
		_, n, err := net.ParseCIDR(c.CIDR)
		if err != nil || n.Contains(ip) {
			return false
		}
	}
	return true
}
