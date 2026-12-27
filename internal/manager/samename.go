package manager

// Machines of one computer name whose new VMs come into one network.
//
// A firm sets up the servers of its sites by one recipe, and at each site the server is
// called SERVER. That does not matter while each of them stands alone. In one network
// Windows gives a name to one machine only: the next one is refused it, whoever opens
// \\SERVER finds one of them, and each is in order when somebody looks at it alone. hcimig
// reads the name of every machine and knows the network of every new card. So it says it
// before the cutover, on the machine's page and at its wave, while it can be put right
// before anybody works there; and after it in the report, until the new system has another
// name. hcimig changes none: people and programs know a machine by it.

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// sameName is what is said of such a machine.
type sameName struct {
	Name    string   `json:"name"`    // the computer name
	With    []string `json:"with"`    // the others that have it, by their names here
	Network string   `json:"network"` // where the new VMs are, or come
}

// SameNameText says it before the cutover; the command line has the same words.
func SameNameText(name string, with []string, network string) string {
	if len(with) > 1 {
		return fmt.Sprintf("%s have the same computer name (%s) and the same network for their new VMs (%s). Only one machine there can use the name. Rename the others on their new VMs, best before the next one starts there, and tell their users", strings.Join(with, ", "), name, network)
	}
	return fmt.Sprintf("%s has the same computer name (%s) and the same network for its new VM (%s). Only one machine there can use the name. Rename one of the two on its new VM, best before the other one starts there, and tell its users", strings.Join(with, ""), name, network)
}

// imageName: what a boot image calls itself (bootimg/Dockerfile).
const imageName = "hcimig"

// computerName: what the system of n calls itself, "" where nobody has read it. A platform
// knows only what it calls the VM, until the copied disks were looked at; the reader of an
// image file, what the file is called.
func computerName(n *Node) string {
	switch mc := n.Machine; {
	case n.SeenName != "":
		return n.SeenName
	case mc == nil, platform.IsAgentless(mc.Platform), mc.Platform == "image", mc.BootImage && mc.Hostname == imageName:
		return ""
	default:
		return mc.Hostname
	}
}

// nameIn: the name by which others find the machine of n in its network, that of the new
// system once it has said it. "" for one that claims none there: a Linux that shares no
// folders. m.mu held.
func (m *Manager) nameIn(n *Node) string {
	j := m.jobAt(n)
	if j == nil || !m.windowsThere(j) && !sharesFolders(n.Machine) {
		return ""
	}
	name := computerName(n)
	if j.State == "done" && j.NewLook != nil && j.NewLook.Name != "" {
		name = j.NewLook.Name
	}
	name, _, _ = strings.Cut(strings.TrimSpace(name), ".")
	return name
}

func sharesFolders(mc *inventory.Machine) bool {
	for _, l := range mc.Listens {
		if !l.UDP && (l.Port == 139 || l.Port == 445) {
			return true
		}
	}
	return false
}

// sameNameOf: the other machines that have the computer name of j's, and whose new VMs are
// in a network of its new VM or come into it; nil for none. there: only those that were
// there before it. m.mu held.
func (m *Manager) sameNameOf(j *Job, there bool) (s *sameName) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil || m.jobAt(src) != j {
		return nil
	}
	name := m.nameIn(src)
	if name == "" {
		return nil
	}
	defer m.pairsLately()()
	for _, id := range m.pairsNow().called[inventory.HostKey(name)] {
		n := m.Nodes[id]
		if n == nil || n == src || n.Machine == nil || !inventory.SameHost(m.nameIn(n), name) || m.strangers(src, n) || !twoMachines(src.Machine, n.Machine) || besideNow(src, n) {
			continue
		}
		o := m.jobAt(n)
		if there && (o.State != "done" || !doneAt(o).Before(doneAt(j))) {
			continue
		}
		if net := m.oneNetwork(j, o); net != "" {
			if s == nil {
				s = &sameName{Name: name, Network: net}
			}
			s.With = append(s.With, o.Name)
		}
	}
	if s != nil {
		sort.Strings(s.With)
	}
	return s
}

// twoMachines: a and b are known to be two, and not one that is listed twice: they have no
// network card, no disk and no hardware id in common.
func twoMachines(a, b *inventory.Machine) bool {
	disk, _ := ownDisks(a, b)
	id := hardwareUUID(a)
	return len(a.NICs) > 0 && len(b.NICs) > 0 && !sameMACs(a, b) && !disk && (id == "" || !strings.EqualFold(id, hardwareUUID(b)))
}

// besideNow: the two sources are in one network already: whatever comes of their names does
// so today.
func besideNow(a, b *Node) bool {
	if wanSite(a) != wanSite(b) {
		return false
	}
	for _, x := range addrsOf(nodeIPs(a)) {
		for _, y := range addrsOf(nodeIPs(b)) {
			if netOf(x) == netOf(y) {
				return true
			}
		}
	}
	return false
}

// oneNetwork: the network that a card of the new VM of a and one of b's have in common, by
// its name; "" for none, or where it is not known. m.mu held.
func (m *Manager) oneNetwork(a, b *Job) string {
	if a.Destination != b.Destination {
		return ""
	}
	for i := 0; i < m.newCards(a); i++ {
		for k := 0; k < m.newCards(b); k++ {
			if to := m.cardGoesTo(a, i); to != "" && to == m.cardGoesTo(b, k) {
				return m.netName(a, to)
			}
		}
	}
	return ""
}

// nameFromLook takes the computer name from a look at the copied disks, for a source read
// through its platform. m.mu held.
func nameFromLook(src *Node, g *inventory.GuestLook) {
	if src != nil && src.Machine != nil && g.Hostname != "" && platform.IsAgentless(src.Machine.Platform) {
		src.SeenName = g.Hostname
	}
}

// nameSaid takes the name that the new system has, and returns after how long it is to say
// it again (0: not for this): while another machine there has it too, a day at most. m.mu
// held.
func (m *Manager) nameSaid(j *Job, name string, now time.Time) time.Duration {
	src := m.Nodes[j.SourceNode]
	if name = clean(name, 63, false); name != "" && name != j.NewLook.Name {
		was := j.NewLook.Name
		if was == "" && src != nil && src.Machine != nil {
			was = computerName(src)
		}
		if j.NewLook.Name = name; was != "" && !inventory.SameHost(was, name) {
			j.logStep(trace.Info, "check.name", "", fmt.Sprintf("the new VM has another computer name now: %s (it was %s)", name, was), nil)
		}
	}
	if now.Sub(j.newFrom()) < checkStopAfter && m.sameNameOf(j, false) != nil {
		return openAgainLate
	}
	return 0
}
