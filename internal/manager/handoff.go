package manager

// The hand-off record: what the people who keep the CMDB, the firewall
// rules, the backup and the monitoring need of a migrated machine, so that
// nobody has to collect it by hand after a wave.
//
// Per machine: what the source platform calls it (its own ids, so that the
// record of the old VM can be found and closed), where it was, every card
// of the source with its MAC address, network and addresses, the new VM
// with its id, every card with its MAC address and network and whether the
// address was kept, the addresses the new system reported, the disks, who
// started the cutover and when, what was done to the source, and what
// people had written about the VM on the source platform (notes, custom
// attributes, tags).
//
// It is made from what the manager recorded; nothing in it is guessed. An
// address of the new VM is in it only when the new system itself (its
// first-start report) or its platform said it; until then that cell is
// empty and the source's addresses stand beside it.
//
//	GET /api/jobs/<id>?handoff=1                    "handoff": the record, whole
//	GET /api/migration-report?format=csv            one line per machine: the columns of before, then these
//	GET /api/migration-report?format=csv&rows=cards one line per network card
//
// Kept with the migration report of an archived machine (housekeeping.go).

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

// notesMax: how much of a VM's notes is kept, in characters (as
// vmware.NotesMax).
const notesMax = 2000

// clipRunes keeps at most n characters of s; a cut text ends with "…".
func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	return string(r[:n-1]) + "…"
}

// VMAddr is the addresses one card of the new VM has, as its own system or
// its platform reported them.
type VMAddr struct {
	MAC   string   `json:"mac"`
	Addrs []string `json:"addrs"` // "192.0.2.10/24"
	// From: who said it: "guest" (the first-start report from inside the
	// new VM) or "platform".
	From string    `json:"from"`
	At   time.Time `json:"at"`
}

// HandoffCard is one network card, of the source or of the new VM.
type HandoffCard struct {
	Card    int      `json:"card"` // 1 = the first card
	Name    string   `json:"name,omitempty"`
	MAC     string   `json:"mac,omitempty"`
	Network string   `json:"network,omitempty"`
	Addrs   []string `json:"addrs,omitempty"`
	// New VM only. MACKept: the card has the MAC address of the source's
	// card of the same number. Model: virtio | e1000 | "" (not cut over).
	// AddrsFrom: who reported Addrs (guest | platform); "" = nobody yet.
	MACKept   bool   `json:"mac_kept,omitempty"`
	Model     string `json:"model,omitempty"`
	AddrsFrom string `json:"addrs_from,omitempty"`
	// New VM only: the address (with the length of its network) and the gateway a
	// person chose for this card instead of the source's.
	Chosen   string `json:"chosen,omitempty"`
	ChosenGW string `json:"chosen_gateway,omitempty"`
}

// HandoffDisk is one disk of the migration.
type HandoffDisk struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
	// Bus: what the disk is on after the cutover (virtio | ide); "" before.
	Bus string `json:"bus,omitempty"`
	// Empty: the new VM gets it new and empty, as chosen: what was on it is not copied
	// (emptydisks.go).
	Empty bool `json:"new_empty,omitempty"`
	// Later (a disk left out): it was added to the source after this
	// migration was set up, not left out by a person's choice.
	Later bool `json:"added_later,omitempty"`
	// USB (a disk left out): it is on USB, and nobody chose it. Shares (of such
	// a disk, and of one that is new and empty): the shared folders on it, by name.
	USB    bool     `json:"usb,omitempty"`
	Shares []string `json:"shares,omitempty"`
}

// HandoffSource is the machine as its source platform knows it.
type HandoffSource struct {
	Name     string `json:"name,omitempty"`
	Platform string `json:"platform,omitempty"` // vsphere | hyperv | nutanix | scp | hci | agent
	// Ref: the platform's own reference of the VM (a vCenter's managed
	// object id such as vm-42, a Hyper-V or Nutanix VM id, an SCP id);
	// empty for a machine read by an agent inside it.
	Ref string `json:"ref,omitempty"`
	// ServerID: the platform's own id (a vCenter's instance UUID). VMUUID:
	// VMware's instance UUID. BIOSUUID: the id the guest system sees.
	ServerID   string        `json:"server_id,omitempty"`
	VMUUID     string        `json:"vm_uuid,omitempty"`
	BIOSUUID   string        `json:"bios_uuid,omitempty"`
	Site       string        `json:"site,omitempty"`
	Connection string        `json:"connection,omitempty"`
	Datacenter string        `json:"datacenter,omitempty"`
	Cluster    string        `json:"cluster,omitempty"`
	Host       string        `json:"host,omitempty"`
	Folder     string        `json:"folder,omitempty"`
	Cards      []HandoffCard `json:"cards,omitempty"`
	// Maker, Model, Serial: a physical machine, as its firmware names it. Asset: the
	// asset number in the firmware, or the one of a VM in a custom attribute (assetIn).
	Maker  string `json:"maker,omitempty"`
	Model  string `json:"model,omitempty"`
	Serial string `json:"serial_number,omitempty"`
	Asset  string `json:"asset_number,omitempty"`
	// Limits: what somebody set for it there and the new VM does not have (limits.go).
	Limits []inventory.Limit `json:"limits,omitempty"`
	// Addrs: addresses set in its system whose card is not known (a machine
	// with several cards, read from the hcimig image).
	Addrs []string `json:"addrs,omitempty"`
	// What people wrote about it on the source platform.
	Notes string            `json:"notes,omitempty"`
	Attrs map[string]string `json:"attributes,omitempty"`
	Tags  []string          `json:"tags,omitempty"`
	// After: what the cutover does (did) to the source: keep | disconnect
	// | shutdown. BeforeFinal: it was shut down ("off") or taken off the
	// network ("net-off") before the final copy; "" = not.
	After       string `json:"after,omitempty"`
	BeforeFinal string `json:"before_final,omitempty"`
}

// HandoffVM is the new VM.
type HandoffVM struct {
	ID          string        `json:"id,omitempty"`
	Name        string        `json:"name,omitempty"`
	Destination string        `json:"destination,omitempty"`
	Platform    string        `json:"platform,omitempty"` // hci | scp | manual
	Datastore   string        `json:"datastore,omitempty"`
	Pool        string        `json:"pool,omitempty"`
	Tenant      string        `json:"tenant,omitempty"`
	Group       string        `json:"group,omitempty"`
	Cards       []HandoffCard `json:"cards,omitempty"`
	// OtherAddrs: addresses the new system reported on cards that are not
	// the VM's own (a bond or bridge with an address of its own).
	OtherAddrs []string `json:"other_addrs,omitempty"`
	// OtherFrom: who said them (guest | platform), or "adaptation": nothing
	// reported, these were set and it is not known on which card ("" in a
	// record of an earlier release).
	OtherFrom string `json:"other_addrs_from,omitempty"`
	// Carried: what of the source's notes, attributes and tags was written
	// to the new VM, in words ("tags: env=prod, tier=db"); empty = nothing
	// (it is all in this record whatever the destination can hold).
	Carried []string `json:"carried,omitempty"`
}

// Handoff is the record of one machine.
type Handoff struct {
	Job     string        `json:"job"`
	Machine string        `json:"machine"`
	State   string        `json:"state"`
	Wave    string        `json:"wave,omitempty"`
	Source  HandoffSource `json:"source"`
	New     HandoffVM     `json:"new_vm"`
	Disks   []HandoffDisk `json:"disks,omitempty"`
	// LeftOut: the source's disks this migration does not copy, as chosen
	// (Disks to copy): named, so that nobody takes the new VM for whole.
	LeftOut []HandoffDisk `json:"disks_left_out,omitempty"`
	// Copies: other VMs with a copy of this machine: its test VM, while it exists, and
	// deleted ones that may still lie in the platform's recycle bin.
	Copies   []LeftCopy `json:"copies,omitempty"`
	Firmware string     `json:"firmware,omitempty"`
	// CutoverAt: when the new VM was switched to its own disk. CutoverBy:
	// who ordered the cutover (an account's name, "admin" for the
	// administrator's token, with "(planned)" when it started by itself at
	// the time that person had set).
	CutoverAt *time.Time `json:"cutover_at,omitempty"`
	CutoverBy string     `json:"cutover_by,omitempty"`
}

var macRE = regexp.MustCompile(`^[0-9a-f]{2}(:[0-9a-f]{2}){5}$`)

// normMAC is a MAC address as hcimig compares them: lower case, colons.
func normMAC(s string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "-", ":"))
}

// cardMACs: the MAC address of each card of the new VM, as its system has it from the
// cutover on. A machine that keeps the source's addresses gets them at the switch to its
// own disk; VM.MACs goes on holding the ones the platform gave it for the copies, which it
// gets back with "Go back". A card that reported with one of those has kept it: the
// platform did not take the source's.
func (j *Job) cardMACs() []string {
	if j.VM == nil {
		return nil
	}
	reported := map[string]bool{}
	for _, a := range j.VMAddrs {
		reported[a.MAC] = true
	}
	out := make([]string, len(j.VM.MACs))
	for i, mac := range j.VM.MACs {
		out[i] = normMAC(mac)
		if j.KeepMAC && j.Spec != nil && i < len(j.Spec.NICs) && j.Spec.NICs[i].MAC != "" && !reported[out[i]] {
			out[i] = normMAC(j.Spec.NICs[i].MAC)
		}
	}
	return out
}

var vmCardsRE = regexp.MustCompile(`NICs: this VM has (\d+) network card`)

// vmCards: how many network cards the new VM had when its system was adapted, as the adaptation
// says; 0: it does not. They stand in the order of the source's.
func vmCards(j *Job) int {
	n := 0
	if x := vmCardsRE.FindStringSubmatch(finalLog(j)); x != nil {
		n, _ = strconv.Atoi(x[1])
	}
	return n
}

// cardsHeard: the MAC addresses of the cards of a new VM that a person made, of which the manager
// knows none, by what its system reported of them: each in the place of the source's card that had
// one of its IP addresses, and one that had none where only one card on each side is left. "": not
// known. A bond or a bridge reports too, after the cards.
func cardsHeard(j *Job, src []HandoffCard) []string {
	heard, n := j.VMAddrs, vmCards(j)
	if n == 0 || len(heard) == 0 || heard[0].From != "guest" {
		return nil
	}
	if len(heard) > n {
		heard = heard[:n]
	}
	if n > len(src) {
		n = len(src)
	}
	shared := func(a, b []string) bool {
		for _, x := range a {
			if sameAddrs([]string{x}, b) {
				return true
			}
		}
		return false
	}
	out, left := make([]string, n), []string(nil)
	for _, a := range heard {
		at := -1
		for i := range out {
			if out[i] == "" && at < 0 && shared(src[i].Addrs, a.Addrs) {
				at = i
			}
		}
		if at < 0 {
			left = append(left, a.MAC)
			continue
		}
		out[at] = a.MAC
	}
	free := -1
	for i, mac := range out {
		if mac != "" {
			continue
		}
		if free >= 0 {
			return out
		}
		free = i
	}
	if free >= 0 && len(left) == 1 {
		out[free] = left[0]
	}
	return out
}

// newMACOf: the MAC address the source's card with this IP address has, and the one of the
// new VM's card in its place; "" when they are the same or not known. m.mu held.
func (m *Manager) newMACOf(j *Job, addr string) (was, now string) {
	h := m.handoffOf(j)
	for i, c := range h.Source.Cards {
		if i >= len(h.New.Cards) || c.MAC == "" || c.MAC == h.New.Cards[i].MAC {
			continue
		}
		for _, a := range c.Addrs {
			if ipOf(a) == addr {
				return c.MAC, h.New.Cards[i].MAC
			}
		}
	}
	return "", ""
}

// maskBits turns "255.255.255.0" into 24; -1 when it is not a mask.
func maskBits(s string) int {
	ip := net.ParseIP(s).To4()
	if ip == nil {
		return -1
	}
	ones, bits := net.IPMask(ip).Size()
	if bits == 0 {
		return -1
	}
	return ones
}

// guestAddr checks one "address/prefix" or "address/mask" of a guest's
// report and returns it as "address/prefix" ("" when it is not an address
// worth keeping: not one at all, the loopback, IPv6 link-local).
func guestAddr(s string) string {
	a, rest := s, ""
	if i := strings.IndexByte(s, '/'); i >= 0 {
		a, rest = s[:i], s[i+1:]
	}
	ip := net.ParseIP(strings.TrimSpace(a))
	if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || (ip.To4() == nil && ip.IsLinkLocalUnicast()) {
		return ""
	}
	bits, max := -1, 128
	if ip.To4() != nil {
		max = 32
	}
	rest = strings.TrimSpace(rest)
	if n, err := fmt.Sscanf(rest, "%d", &bits); n != 1 || err != nil || strings.Contains(rest, ".") {
		bits = maskBits(rest)
	}
	if bits < 0 || bits > max {
		return ip.String()
	}
	return fmt.Sprintf("%s/%d", ip.String(), bits)
}

// parseGuestAddrs reads the "addrs" of a first-start report,
// "mac=address/prefix;mac=address/mask;…". Everything in it is untrusted:
// what does not look like a MAC address and an address is dropped, and at
// most 32 cards with 16 addresses each are kept.
func parseGuestAddrs(s string, now time.Time) []VMAddr {
	var order []string
	by := map[string]*VMAddr{}
	for _, part := range strings.Split(s, ";") {
		i := strings.IndexByte(part, '=')
		if i < 0 {
			continue
		}
		mac, a := normMAC(part[:i]), guestAddr(part[i+1:])
		if !macRE.MatchString(mac) || a == "" {
			continue
		}
		v := by[mac]
		if v == nil {
			if len(order) >= 32 {
				continue
			}
			v = &VMAddr{MAC: mac, From: "guest", At: now}
			by[mac] = v
			order = append(order, mac)
		}
		if len(v.Addrs) < 16 && !contains(v.Addrs, a) {
			v.Addrs = append(v.Addrs, a)
		}
	}
	var out []VMAddr
	for _, m := range order {
		out = append(out, *by[m])
	}
	return out
}

// vmAddrsIn records the addresses a report gave for the job's new VM and
// says so once in the record (again when they change). m.mu held.
func (m *Manager) vmAddrsIn(j *Job, in []VMAddr) {
	if len(in) == 0 || j.VM == nil {
		return
	}
	if in[0].From != "guest" {
		// What the platform says stands only until the system itself
		// reported: that is what it really has.
		for _, a := range j.VMAddrs {
			if a.From == "guest" {
				return
			}
		}
	}
	if addrsText(in) == addrsText(j.VMAddrs) {
		return
	}
	j.VMAddrs = in
	if in[0].From == "guest" {
		j.logf("the new VM reports its addresses: %s", addrsText(in))
	} else {
		j.logf("the platform has these addresses for the new VM's cards: %s", addrsText(in))
	}
}

func addrsText(as []VMAddr) string {
	var p []string
	for _, a := range as {
		p = append(p, a.MAC+" "+strings.Join(a.Addrs, ", "))
	}
	return strings.Join(p, "; ")
}

// handoffOf builds the record of one job. m.mu held.
func (m *Manager) handoffOf(j *Job) *Handoff {
	h := &Handoff{Job: j.ID, Machine: j.Name, State: j.State, Wave: j.Wave, CutoverBy: j.CutoverBy, Copies: j.copiesLeft()}
	src := m.Nodes[j.SourceNode]
	s := &h.Source
	s.Ref, s.After = j.SourceRef, j.after()
	if j.sourceGone() {
		s.After = afterGone
	}
	switch {
	case j.SrcOffFirst:
		s.BeforeFinal = "off"
	case j.SrcNetOffFirst:
		s.BeforeFinal = "net-off"
	default:
		// The flags end with the cutover; what it did is kept apart.
		s.BeforeFinal = j.OffBeforeFinal
	}
	o := j.Origin
	if o == nil && src != nil {
		o = src.Origin
	}
	if o != nil {
		s.Platform, s.Site, s.Connection = o.Platform, o.Site, o.Connection
		s.ServerID, s.VMUUID, s.BIOSUUID = o.ServerID, o.VMUUID, o.BIOSUUID
		s.Datacenter, s.Cluster, s.Host, s.Folder = o.Datacenter, o.Cluster, o.Host, o.Folder
		s.Notes, s.Tags = o.Notes, append([]string(nil), o.Tags...)
		if len(o.Attrs) > 0 {
			s.Attrs = map[string]string{}
			for k, v := range o.Attrs {
				s.Attrs[k] = v
			}
			s.Asset = assetIn(s.Attrs)
		}
	}
	var srcMACs []string
	if src != nil {
		s.Name = src.Name
		if s.Ref == "" {
			s.Ref = src.VMRef
		}
		if mc := jobMachine(j, src.Machine); mc != nil {
			h.Firmware, s.Limits = mc.Firmware, mc.Limits
			if s.Platform == "" || s.Platform == "agent" {
				switch mc.Platform {
				case "linux", "windows":
					s.Platform = "agent"
				default:
					s.Platform = mc.Platform
				}
			}
			if s.Host == "" {
				s.Host = mc.Host
			}
			if hw := mc.Hardware; hw != nil && hw.Physical {
				s.Maker, s.Model, s.Serial, s.Asset = hw.Vendor, hw.Model, hw.Serial, orText(s.Asset, hw.Asset)
			}
			nets := cardNets(j, src, o)
			addrs, rest := m.srcCardAddrs(j, mc) // what it had when the cutover started, not what it has now
			s.Addrs = rest
			for i, c := range mc.NICs {
				nw := c.Network
				if nw == "" {
					nw = originNet(nets, i)
				}
				s.Cards = append(s.Cards, HandoffCard{Card: i + 1, Name: c.Name, MAC: normMAC(c.MAC), Network: nw, Addrs: addrs[i]})
				srcMACs = append(srcMACs, normMAC(c.MAC))
			}
			h.Disks, h.LeftOut = diskSplit(j, mc)
		}
	}
	if len(h.Disks) == 0 && j.DisksCut != nil {
		h.Disks, h.LeftOut = diskSplit(j, nil) // the source is gone: as at the cutover
	}
	if sp := j.Spec; sp != nil {
		if s.Name == "" {
			s.Name = sp.Name
		}
		if h.Firmware == "" {
			h.Firmware = sp.Firmware
		}
		if len(s.Cards) == 0 {
			// The source is gone from the manager: the cards as the new VM
			// was specified from them (their addresses are not known then).
			for i, c := range sp.NICs {
				s.Cards = append(s.Cards, HandoffCard{Card: i + 1, MAC: normMAC(c.MAC), Network: originNet(o, i)})
				srcMACs = append(srcMACs, normMAC(c.MAC))
			}
		}
		if len(h.Disks) == 0 {
			for i, mb := range sp.DiskMB {
				h.Disks = append(h.Disks, HandoffDisk{Name: fmt.Sprintf("disk %d", i+1), Bytes: mb << 20})
			}
		}
	}
	// The cutover: when, and what the disks and cards ended on.
	bus := ""
	if j.State == "done" {
		for i := len(j.Passes) - 1; i >= 0; i-- {
			p := j.Passes[i]
			if !p.Final || !p.OK {
				continue
			}
			at := p.Start.Add(time.Duration(p.Cutover * float64(time.Second)))
			if j.CutoverAsked != nil && p.Cutover == 0 {
				at = p.Start.Add(time.Duration(p.Seconds * float64(time.Second)))
			}
			h.CutoverAt = &at
			bus = "ide"
			if j.onVirtio(&p) {
				bus = "virtio"
			}
			break
		}
	}
	for i := range h.Disks {
		h.Disks[i].Bus = bus
	}
	n := &h.New
	n.Destination = j.Destination
	if d := m.Dests[j.Destination]; d != nil {
		n.Platform = d.Driver
		n.Datastore = d.Params["storage"]
	}
	if sp := j.Spec; sp != nil && sp.Storage != "" {
		n.Datastore = sp.Storage
	}
	var nets []string
	if mw := j.Made; mw != nil {
		if mw.Storage != "" {
			n.Datastore = mw.Storage
		}
		for _, id := range mw.Networks {
			nets = append(nets, m.netName(j, id))
		}
	}
	if t := j.Target; t != nil && t.Pool != "" {
		n.Platform = "scp"
		n.Pool, n.Tenant, n.Group = orText(t.PoolName, t.Pool), orText(t.TenantName, t.Tenant), orText(t.GroupName, t.Group)
	}
	n.Carried = append([]string(nil), j.Carried...)
	if j.VM != nil {
		n.ID, n.Name = j.VM.ID, j.VM.Name
		used, macs := map[string]bool{}, j.cardMACs()
		if len(macs) == 0 {
			macs = cardsHeard(j, h.Source.Cards)
		}
		for i, mac := range macs {
			c := HandoffCard{Card: i + 1, MAC: mac, Model: j.NICAfter}
			if i < len(nets) {
				c.Network = nets[i]
			}
			c.MACKept = i < len(srcMACs) && c.MAC != "" && c.MAC == srcMACs[i]
			for _, a := range j.VMAddrs {
				if a.MAC == c.MAC {
					c.Addrs, c.AddrsFrom = append([]string(nil), a.Addrs...), a.From
					used[a.MAC] = true
				}
			}
			n.Cards = append(n.Cards, c)
		}
		for _, a := range j.VMAddrs {
			if !used[a.MAC] {
				n.OtherAddrs, n.OtherFrom = append(n.OtherAddrs, a.Addrs...), a.From
			}
		}
		all := m.chosenAddrs(j)
		at := m.gatewayCards(j, all)
		for i, v := range all {
			if v == nil || i >= len(n.Cards) {
				continue
			}
			c := &n.Cards[i]
			if c.Chosen = v.text(); at[i] == 0 {
				c.ChosenGW = v.gw
			}
			if len(c.Addrs) == 0 && j.State == "done" && isNew(j, v.ip) {
				c.Addrs, c.AddrsFrom = []string{v.ip}, "adaptation"
			}
		}
		if len(j.VMAddrs) == 0 && j.State == "done" {
			// Nothing reported (a machine cut over before the reports
			// existed, or a system that never reported): what the
			// adaptation gave its cards, as it said (lab, 2026-12-10:
			// new_ips empty on every older row).
			if what, rest := lastNetwork(j); what == "scheduled" {
				if as := scheduledAddrs(rest); len(as) > 0 {
					if len(n.Cards) == 1 {
						n.Cards[0].Addrs, n.Cards[0].AddrsFrom = as, "adaptation"
					} else if n.OtherAddrs = setOnCards(rest, h.Source.Cards, n.Cards); len(n.OtherAddrs) > 0 {
						n.OtherFrom = "adaptation"
					}
				}
			}
		}
	}
	return h
}

// setOnCards puts the addresses that the adaptation set on the new VM's cards, which
// stand in the order of the source's: by the name of the card in its text ("Ethernet0:
// 192.0.2.10/24 gw 192.0.2.1; ..."), else by the address that a card of the source had.
// It returns those that belong to none of them.
func setOnCards(rest string, src, cards []HandoffCard) (other []string) {
	has := func(l []string, ip string) bool {
		for _, a := range l {
			if ipOf(a) == ip {
				return true
			}
		}
		return false
	}
	for _, part := range strings.Split(rest, ";") {
		as := scheduledAddrs(part)
		if len(as) == 0 {
			continue
		}
		name, _, _ := strings.Cut(part, ":")
		at := -1
		for i := 0; i < len(src) && i < len(cards) && at < 0; i++ {
			if n := src[i].Name; n != "" && n == strings.TrimSpace(name) {
				at = i
			}
		}
		for i := 0; i < len(cards) && at < 0; i++ {
			if has(cards[i].Addrs, as[0]) || i < len(src) && has(src[i].Addrs, as[0]) {
				at = i
			}
		}
		if at < 0 {
			other = append(other, as...)
			continue
		}
		c := &cards[at]
		for _, a := range as {
			if !has(c.Addrs, a) {
				c.Addrs = append(c.Addrs, a)
			}
		}
		c.AddrsFrom = "adaptation"
	}
	return other
}

// netName: a destination network by its name where the record has one
// (an SCP network is otherwise its id: the hand-off showed raw ids, lab
// 2026-12-10). m.mu held.
func (m *Manager) netName(j *Job, id string) string {
	if t := j.Target; t != nil {
		if t.NetworkNames[id] != "" {
			return t.NetworkNames[id]
		}
		for _, c := range t.Cards {
			if c.Network == id && c.Label != "" {
				return c.Label // of an SCP network, whose id says nothing
			}
		}
	}
	if d := m.Dests[j.Destination]; d != nil && id != "" && d.Params["network"] == id && d.Params["network_name"] != "" {
		return d.Params["network_name"]
	}
	return id
}

func originNet(o *Origin, i int) string {
	if o != nil && i < len(o.Networks) {
		return o.Networks[i]
	}
	return ""
}

// ---------------------------------------------------------------------------
// CSV

// handoffCols: the columns the hand-off record adds to the report's CSV,
// after the columns that were there before (a sheet built on those keeps
// working). The names are stable: a CMDB import can be built on them.
// Several values in one cell are joined with "; ".
var handoffCols = []string{"job_id", "wave", "source_site", "source_connection", "source_server_id", "source_ref", "source_vm_uuid", "source_bios_uuid",
	"source_datacenter", "source_cluster", "source_host", "source_folder", "source_macs", "source_networks", "source_ips",
	"new_macs", "new_networks", "new_ips", "new_ips_from", "mac_kept", "firmware", "disks", "cutover_by", "source_after", "source_before_final",
	"source_notes", "source_attributes", "source_tags", "carried_to_new_vm", "disks_left_out"}

func joinCells(l []string) string { return strings.Join(l, "; ") }

// machine: its maker and model.
func (s HandoffSource) machine() string {
	return (&inventory.Hardware{Vendor: s.Maker, Model: s.Model}).Name()
}

// assetIn: the asset number among a VM's custom attributes, by what the attribute is called.
func assetIn(a map[string]string) string {
	names := make([]string, 0, len(a))
	for k := range a {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		low := strings.ToLower(strings.Map(func(r rune) rune {
			if strings.ContainsRune(" ._-#", r) {
				return -1
			}
			return r
		}, k))
		switch low {
		case "asset", "assetno", "assetnumber", "assetid", "assettag":
			return a[k]
		}
		if strings.Contains(low, "ครุภัณฑ์") || strings.Contains(low, "ทรัพย์สิน") {
			return a[k]
		}
	}
	return ""
}

// attrsText is custom attributes as "name=value; name=value", by name.
func attrsText(a map[string]string) string {
	keys := make([]string, 0, len(a))
	for k := range a {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		keys[i] = k + "=" + a[k]
	}
	return joinCells(keys)
}

// handoffCells is one machine's cells for handoffCols. A machine without
// the record (archived before it existed) gives empty cells.
func handoffCells(h *Handoff) []string {
	out := make([]string, len(handoffCols))
	if h == nil {
		return out
	}
	var sm, sn, si, nm, nn, ni, from, disks []string
	for _, c := range h.Source.Cards {
		sm, sn = append(sm, c.MAC), append(sn, c.Network)
		si = append(si, c.Addrs...)
	}
	kept := ""
	for _, c := range h.New.Cards {
		nm, nn = append(nm, c.MAC), append(nn, c.Network)
		ni = append(ni, c.Addrs...)
		if c.AddrsFrom != "" && !contains(from, c.AddrsFrom) {
			from = append(from, c.AddrsFrom)
		}
	}
	ni = append(ni, h.New.OtherAddrs...)
	if f := h.New.OtherFrom; f != "" && !contains(from, f) {
		from = append(from, f)
	}
	if len(h.New.Cards) > 0 {
		all, none := true, true
		for _, c := range h.New.Cards {
			all, none = all && c.MACKept, none && !c.MACKept
		}
		switch {
		case all:
			kept = "yes"
		case none:
			kept = "no"
		default:
			kept = "some"
		}
	}
	for _, d := range h.Disks {
		t := fmt.Sprintf("%s %d", d.Name, d.Bytes)
		if d.Bus != "" {
			t += " " + d.Bus
		}
		if d.Empty {
			t += " new-empty"
		}
		disks = append(disks, t)
	}
	var left []string
	for _, d := range h.LeftOut {
		t := fmt.Sprintf("%s %d", d.Name, d.Bytes)
		if d.USB {
			t += " usb"
		}
		left = append(left, t)
	}
	s := h.Source
	vals := map[string]string{"job_id": h.Job, "wave": h.Wave, "source_site": s.Site, "source_connection": s.Connection, "source_server_id": s.ServerID,
		"source_ref": s.Ref, "source_vm_uuid": s.VMUUID, "source_bios_uuid": s.BIOSUUID, "source_datacenter": s.Datacenter, "source_cluster": s.Cluster,
		"source_host": s.Host, "source_folder": s.Folder, "source_macs": joinCells(sm), "source_networks": joinCells(sn), "source_ips": joinCells(si),
		"new_macs": joinCells(nm), "new_networks": joinCells(nn), "new_ips": joinCells(ni), "new_ips_from": joinCells(from), "mac_kept": kept,
		"firmware": h.Firmware, "disks": joinCells(disks), "cutover_by": h.CutoverBy, "source_after": s.After, "source_before_final": s.BeforeFinal,
		"source_notes": s.Notes, "source_attributes": attrsText(s.Attrs), "source_tags": joinCells(s.Tags), "carried_to_new_vm": joinCells(h.New.Carried), "disks_left_out": joinCells(left)}
	for i, k := range handoffCols {
		out[i] = vals[k]
	}
	return out
}

// cardCols: the columns of the CSV with one line per network card. Card n
// of the source and card n of the new VM stand in one line: that is how
// hcimig makes the new VM's cards.
var cardCols = []string{"machine", "job_id", "wave", "state", "card", "source_card", "source_mac", "source_network", "source_ips",
	"new_vm", "new_vm_id", "destination", "new_mac", "new_network", "new_ips", "new_ips_from", "mac_kept", "nic_model", "cutover_at"}

// renderCardsCSV makes one line per network card, for firewall rules, DHCP
// reservations and IP address management.
func renderCardsCSV(ms []*reportMachine) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("\xef\xbb\xbf") // so that a spreadsheet reads the file as UTF-8
	cw := csv.NewWriter(&b)
	cw.Write(cardCols)
	yn := func(v bool) string {
		if v {
			return "yes"
		}
		return "no"
	}
	for _, r := range ms {
		h := r.Handoff
		if h == nil {
			continue
		}
		at := ""
		if h.CutoverAt != nil {
			at = h.CutoverAt.Format(time.RFC3339)
		}
		n := len(h.Source.Cards)
		if len(h.New.Cards) > n {
			n = len(h.New.Cards)
		}
		line := func(card string, sc, nc *HandoffCard, other []string) {
			rec := []string{h.Machine, h.Job, h.Wave, h.State, card, "", "", "", "", h.New.Name, h.New.ID, h.New.Destination, "", "", "", "", "", "", at}
			if sc != nil {
				rec[5], rec[6], rec[7], rec[8] = sc.Name, sc.MAC, sc.Network, joinCells(sc.Addrs)
			}
			if nc != nil {
				rec[12], rec[13], rec[14], rec[15], rec[16], rec[17] = nc.MAC, nc.Network, joinCells(nc.Addrs), nc.AddrsFrom, yn(nc.MACKept), nc.Model
			}
			if other != nil {
				rec[14], rec[15] = joinCells(other), orText(h.New.OtherFrom, "guest")
			}
			// Every cell made safe: names and notes come from the platforms
			// and from inside guests.
			cw.Write(proto.CSVRow(rec))
		}
		for i := 0; i < n; i++ {
			var sc, nc *HandoffCard
			if i < len(h.Source.Cards) {
				sc = &h.Source.Cards[i]
			}
			if i < len(h.New.Cards) {
				nc = &h.New.Cards[i]
			}
			line(fmt.Sprint(i+1), sc, nc, nil)
		}
		if len(h.New.OtherAddrs) > 0 {
			// Addresses the new system reported on something that is not one of
			// the VM's cards (a bond or bridge of its own), or that were set on
			// a card nobody can name.
			line("other", nil, nil, h.New.OtherAddrs)
		}
	}
	cw.Flush()
	return b.Bytes(), cw.Error()
}

// ---------------------------------------------------------------------------
// Who ordered the cutover

// whoOf is who made a request, as the audit record names them: an
// account's name, or "admin" for the administrator's token or password.
func whoOf(r *http.Request) string {
	if ri := reqOf(r); ri != nil && ri.actor != "" {
		return ri.actor
	}
	return "admin"
}

// noteCutoverBy records, after an action on a job went through, who
// ordered its cutover ("cutover") or set the time of a planned one
// ("cutover-at"; arg "" or "off" takes the plan back), and who confirmed
// a cutover with volumes read without a shadow copy, or with a final copy that
// may not show one moment ("accept-live"), that disks no copy has stay
// behind ("accept-stay-behind"), that another machine has the same address
// ("accept-address"), or a copy under a wrong clock
// ("accept-clock"), and who said that a new VM is in order
// ("mark-checked"), who had one started from its last copy
// ("start-from-copy"), and who had its source shut down after that
// ("old-off"). Other actions: nothing.
func (m *Manager) noteCutoverBy(id, action, arg, who string) {
	if action != "cutover" && action != "cutover-at" && action != "go-back" && action != "accept-live" && action != "accept-stay-behind" && action != "accept-address" && action != "accept-clock" && action != "mark-checked" && action != "start-from-copy" && action != CmdOldOff {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil {
		return
	}
	if action == "accept-live" {
		// Who confirmed a cutover with volumes read without a shadow copy.
		l, n := j.ShadowLive, j.OneMoment
		if l != nil && l.AcceptedAt != nil && l.AcceptedBy == "" && arg == "yes" {
			l.AcceptedBy = who
		}
		if n != nil && n.AcceptedAt != nil && n.AcceptedBy == "" && arg == "yes" {
			n.AcceptedBy = who
		}
		if n != nil && n.PauseAt != nil && n.PauseBy == "" && arg == "pause" {
			n.PauseBy = who
		}
		m.save()
		return
	}
	if action == "accept-stay-behind" {
		if j.StayBehind != nil && arg == "yes" {
			j.StayBehind.AcceptedBy = who
			m.save()
		}
		return
	}
	if action == "accept-address" {
		if a := j.AddrAhead; a != nil && a.AcceptedAt != nil {
			a.AcceptedBy = who
			m.save()
		}
		return
	}
	if action == "accept-clock" {
		if j.HostClock.accepted() {
			j.HostClock.AcceptedBy = who
			m.save()
		}
		return
	}
	if action == "mark-checked" {
		m.checkedByPersonBy(j, who)
		m.save()
		return
	}
	if action == CmdOldOff {
		m.oldOffBy(j, who)
		return
	}
	if action == "start-from-copy" {
		m.fromCopyBy(j, who)
		m.save()
		return
	}
	if action == "go-back" {
		m.goBackBy(j, who)
		m.save()
		return
	}
	switch {
	case action == "cutover":
		j.CutoverBy = who
	case arg == "" || arg == "off":
		j.CutoverPlanBy = ""
	default:
		j.CutoverPlanBy = who
	}
	m.save()
}

// plannedBy: who the record names for a cutover that starts by itself at
// its planned time. m.mu held.
func (j *Job) plannedBy() {
	switch {
	case j.CutoverPlanBy != "":
		j.CutoverBy = j.CutoverPlanBy + " (planned)"
	case j.CutoverBy == "":
		j.CutoverBy = "planned"
	}
}

// ---------------------------------------------------------------------------
// Carrying the source's tags over to SCP

// How much is sent: at most carryTagsMax tags, each cut to carryTagLen
// characters. First guesses: the document does not say what SCP takes.
const (
	carryTagsMax = 20
	carryTagLen  = 64
)

// afterHandOver runs when a hand-over to SCP ended well: it notes the
// addresses SCP has for the new VM's cards, and, with the setting
// carry_tags on, puts the source VM's tags on the new VM as SCP tags
// (scp.AddTags: from the document only, never run on a real SCP; hence
// off by default). Nothing here can fail a migration: what does not work
// is one line in the record, and the tags are in the hand-off record
// whatever SCP says. m.mu held; released for the calls.
func (m *Manager) afterHandOver(j *Job, conn string, cfg scp.Config, srv scp.Server) {
	var as []VMAddr
	now := time.Now().UTC()
	for i, c := range srv.Cards {
		ip := c.IP
		if t := j.Target; t != nil && i < len(t.Cards) && t.Cards[i].IP != "" {
			ip = t.Cards[i].IP // the fixed address the hand-over gave the card
		}
		if mac := normMAC(c.MAC); ip != "" && macRE.MatchString(mac) && net.ParseIP(ip) != nil {
			as = append(as, VMAddr{MAC: mac, Addrs: []string{ip}, From: "platform", At: now})
		}
	}
	m.vmAddrsIn(j, as)
	if !m.Options.CarryTags || srv.ID == "" {
		return
	}
	o := j.Origin
	if o == nil {
		if n := m.Nodes[j.SourceNode]; n != nil {
			o = n.Origin
		}
	}
	if o == nil || len(o.Tags) == 0 {
		return
	}
	var names []string
	for _, t := range o.Tags {
		if len(names) < carryTagsMax {
			names = append(names, clipRunes(t, carryTagLen))
		}
	}
	var added []string
	var text string
	err := m.platform(j, "putting the source's tags on the new VM in SCP", func() error {
		cl, err := m.scpClient(conn, cfg)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), scpStepTimeout)
		defer cancel()
		added, text, err = cl.AddTags(ctx, srv.ID, names)
		return err
	})
	switch {
	case err != nil:
		// Not a warning: nothing of the migration depends on it.
		j.logStep(trace.Info, "scp.tags", trace.PhSkip, fmt.Sprintf("the source's tags were not put on the new VM in SCP (%s). They are in the hand-off record of the migration report", scpText(err)), trace.F{"tags": names})
	case len(added) == 0:
		j.logStep(trace.Info, "scp.tags", trace.PhSkip, "the new VM has the source's tags in SCP already: nothing to do", nil)
	default:
		j.Carried = []string{"SCP tags: " + strings.Join(added, ", ")}
		j.logStep(trace.Info, "scp.tags", trace.PhOK, fmt.Sprintf("the source's tags were put on the new VM in SCP: %s. SCP says: %s", strings.Join(added, ", "), orText(text, "done")), trace.F{"tags": added})
		if len(o.Tags) > len(names) {
			j.logf("the source has %d tags; the first %d were put on the new VM", len(o.Tags), len(names))
		}
	}
	m.save()
}
