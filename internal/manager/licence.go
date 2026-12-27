package manager

// Licences that know the machine by its hardware (inventory/licence.go), and the MAC
// addresses that they, or the ports of a router, ask for.
//
// Where a licence file says what the licence is bound to, each case has a sentence of
// its own. Two have one button: for the address of a network card the new VM gets the
// MAC addresses of its source (keep_mac), for the machine's own number its hardware id
// (keep_uuid, hwid.go). Of every other licence service a person is told to ask its
// maker.

import (
	"strings"

	"hcimig/internal/inventory"
)

// The values of licenceBound.To, beside inventory.LicenceKey and LicenceStays.
const (
	boundCard  = "card"  // to the MAC address of a card that is copied
	boundMAC   = "mac"   // to one that no copied card has
	boundID    = "id"    // to the hardware id of this machine
	boundPlace = "place" // to this machine itself, or to the platform it is on
	// boundSelf: of a Windows that activates others, to its hardware: Windows itself can
	// activate it again there (activation.go).
	boundSelf = "activation"
)

// licenceBound is what the licence of a licence service is bound to, as far as its
// licence file says it (To "": not known).
type licenceBound struct {
	To, Card, MAC string
}

// boundOrder: of several things that a licence is bound to, the first of these is told.
var boundOrder = []string{boundSelf, boundCard, boundID, boundPlace, boundMAC, inventory.LicenceKey, "", inventory.LicenceStays}

// boundOf: mc is the machine as the job reads it (jobMachine), nil when it is no longer
// known.
func boundOf(r inventory.Role, mc *inventory.Machine) licenceBound {
	all := map[string]licenceBound{}
	for _, h := range r.Hosts {
		b := licenceBound{}
		switch h.Kind {
		case inventory.LicenceMAC:
			b = macBound(h.Value, mc)
		case inventory.LicenceVM, inventory.LicencePhysical:
			if b.To = boundPlace; mc != nil && mc.HasUUID(h.Value) {
				b.To = boundID
			}
		case inventory.LicenceKey, inventory.LicenceStays:
			b.To = h.Kind
		case inventory.LicenceActivation:
			b.To = boundSelf
		}
		if _, had := all[b.To]; !had {
			all[b.To] = b
		}
	}
	for _, to := range boundOrder {
		if b, ok := all[to]; ok {
			return b
		}
	}
	return licenceBound{}
}

// macBound: whose card a MAC address is.
func macBound(mac string, mc *inventory.Machine) licenceBound {
	b := licenceBound{To: boundMAC, MAC: mac}
	if mc == nil {
		return b
	}
	for _, n := range mc.NICs {
		if strings.EqualFold(n.MAC, mac) {
			return licenceBound{To: boundCard, Card: n.Name, MAC: mac}
		}
		if strings.EqualFold(n.UsedMAC, mac) {
			b = licenceBound{To: inventory.LicenceStays} // the system gives the card this address itself, also on the new VM
		}
	}
	return b
}

// licenceMoves: what is to be done about a licence of which no file says what it is
// bound to.
const licenceMoves = "its licences are usually bound to this machine. Ask their maker before the cutover how they move to the new VM, and whether they have to be released here first"

// licenceLine: what the check before starting says of a licence service, "" when
// nothing has to be done. mc: the machine as the job reads it. l: what hangs on it.
func licenceLine(r inventory.Role, mc *inventory.Machine, l []inventory.Attached) string {
	key := hasAttached(l, inventory.AttachedKey)
	b := boundOf(r, mc)
	the := "the licence of the " + r.Name
	switch b.To {
	case inventory.LicenceStays:
		return ""
	case boundSelf:
		return "this machine activates Windows and Office on other PCs (" + r.Name + ", " + r.Evidence + "). Its own activation is bound to the old hardware, and without it the new VM activates nobody. After the cutover, run \"slmgr /ato\" on the new VM"
	case boundCard:
		return the + " server on this machine is bound to the MAC address of its network card " + b.Card + " (" + b.MAC + "). The new VM needs the same address, or this server gives out no licence" + keepMACHow(mc)
	case boundMAC:
		return the + " server on this machine is bound to the MAC address " + b.MAC + ", which none of its copied network cards has. Ask the maker for a licence file for the new VM before the cutover"
	case boundID:
		return the + " server on this machine is bound to its hardware id (BIOS UUID). The new VM needs the same one, or this server gives out no licence. When hcimig makes the new VM, the setting \"Keep the same hardware id\" of this machine does that. Otherwise ask the maker for a licence file for the new VM"
	case boundPlace:
		return the + " server on this machine is bound to the machine itself or to its platform, so the new VM cannot use it. Ask the maker for a licence file for the new VM before the cutover"
	case inventory.LicenceKey:
		if key {
			return "" // the key has a line of its own
		}
		return the + " server on this machine is bound to a licence key that has to be plugged in (FLEXID). At the cutover, plug the key into a node of the new platform and map it to the new VM (HCI: USB Mapping), or ask the maker before that for a licence without a key"
	}
	if key && inventory.KeyLicence(r.Name) {
		return ""
	}
	s := "this machine has a " + inventory.RoleLabel(r) + " (" + r.Evidence + "): " + licenceMoves + ". Those that are bound to the MAC addresses alone go on when the new VM gets the same ones"
	if mc != nil && mc.BootImage && onSangfor(mc) { // hciKeepsMAC
		return s
	}
	return s + " (this machine's setting \"Keep the same MAC addresses\")"
}

// licenceMoment: when that is done at the cutover of j, by what is chosen for its
// source; "" for a source that is off already. m.mu held.
func (m *Manager) licenceMoment(j *Job, src *Node) string {
	if src == nil || src.Machine == nil || src.Machine.BootImage || src.Machine.Platform == "image" || m.srcOffNow(j) {
		return ""
	}
	if after := j.after(); after == "shutdown" || after == "disconnect" {
		return ". If so, do that before the cutover, or leave this machine running"
	}
	return ". If so, do that after the final copy, before you take this machine off the network"
}

// licenceAhead: what a licence service asks a person for at the cutover, "" for nothing.
// l: what hangs on the machine. k: what the new VM gets of the source.
func licenceAhead(r inventory.Role, mc *inventory.Machine, l []inventory.Attached, k kept) (licenceBound, string) {
	b := boundOf(r, mc)
	if b.To == boundCard && k.mac || b.To == boundID && k.id {
		return b, ""
	}
	return b, licenceLine(r, mc, l)
}

// licenceRole fills in c, the row of a licence service in the Cut over dialog of j.
// Whether there is anything to say. m.mu held.
func (m *Manager) licenceRole(j *Job, c *cutoverRole, r inventory.Role, src *Node) bool {
	var mc *inventory.Machine
	if src != nil {
		mc = jobMachine(j, src.Machine)
	}
	b, line := licenceAhead(r, mc, j.Attached, m.keptBy(j))
	c.Bound, c.Card, c.MAC, c.Note = b.To, b.Card, b.MAC, line
	if b.To == "" && line != "" {
		c.Note = c.Label + ": " + licenceMoves + m.licenceMoment(j, src)
	}
	return line != ""
}

// licenceLeft puts into r what the licence service ro leaves to a person after the
// cutover of j. m.mu held.
func (m *Manager) licenceLeft(j *Job, ro inventory.Role, r *reportMachine) {
	var mc *inventory.Machine
	if src := m.Nodes[j.SourceNode]; src != nil {
		mc = jobMachine(j, src.Machine)
	}
	key := hasAttached(j.Attached, inventory.AttachedKey)
	switch b := boundOf(ro, mc); b.To {
	case inventory.LicenceStays:
	case boundCard, boundMAC:
		if !newHas(j, b) {
			r.LicenceMACs = append(r.LicenceMACs, [2]string{ro.Name, b.MAC})
		}
	case boundSelf:
		if j.Activation == nil { // else its check says what there is to do
			r.LicenceNeed = append(r.LicenceNeed, [2]string{"activation", ro.Name})
		}
	case boundID, boundPlace:
		if b.To == boundPlace || !m.keptBy(j).id {
			r.LicenceNeed = append(r.LicenceNeed, [2]string{"new", ro.Name})
		}
	case inventory.LicenceKey:
		if !key {
			r.LicenceNeed = append(r.LicenceNeed, [2]string{"key", ro.Name})
		}
	default:
		if !key || !inventory.KeyLicence(ro.Name) {
			r.Licence = inventory.RoleLabel(ro)
		}
	}
}

// licensed: the source of j as the job reads it, where that says something about a
// licence on it. m.mu held.
func (m *Manager) licensed(j *Job) *inventory.Machine {
	if src := m.Nodes[j.SourceNode]; src != nil && inventory.HasRole(rolesOf(j), inventory.RoleLicence) {
		return jobMachine(j, src.Machine)
	}
	return nil
}

// ---------------------------------------------------------------------------
// The MAC addresses of the source

// keepMACFor: why the new VM of a job needs the MAC addresses of its source, and
// whether it gets them.
type keepMACFor struct {
	// Why: "licence", What: the licence service ("FlexNet"). Or "system", one that hcimig
	// does not adapt, as a router: What is the file whose settings name the card, empty
	// when none was found (Card and MAC too). Or "dhcp": What is the address that the card
	// has from a DHCP server (lease.go).
	Why  string `json:"why"`
	What string `json:"what,omitempty"`
	Card string `json:"card,omitempty"` // the source's card
	MAC  string `json:"mac,omitempty"`
	On   bool   `json:"on"` // it gets them, as set up now
	// By: where that is chosen: "settings" (keep_mac), or "platform" where hcimig cannot
	// do it: a VM that a person made, a source on HCI.
	By string `json:"by"`
}

// keepMACOf: nil when nothing asks for it, or from the start of the cutover on. m.mu
// held.
func (m *Manager) keepMACOf(j *Job) *keepMACFor {
	src := m.Nodes[j.SourceNode]
	if j.State == "cutover" || j.State == "done" || src == nil || src.Machine == nil {
		return nil
	}
	var k *keepMACFor
	for _, r := range rolesOf(j) {
		if r.Kind != inventory.RoleLicence || len(r.Hosts) == 0 || k != nil {
			continue
		}
		if b := boundOf(r, jobMachine(j, src.Machine)); b.To == boundCard {
			k = &keepMACFor{Why: "licence", What: r.Name, Card: b.Card, MAC: b.MAC}
		}
	}
	if k == nil {
		if b := m.portsBound(j); b.To == boundCard {
			k = &keepMACFor{Why: "system", What: j.NamedMAC.File, Card: b.Card, MAC: b.MAC}
		} else if hasCards(src.Machine) && m.notAdaptedAhead(j) != "" {
			k = &keepMACFor{Why: "system"}
		} else if n := m.leaseMoves(j, src); n != nil {
			k = &keepMACFor{Why: "dhcp", What: n.DHCP, Card: n.Name, MAC: n.MAC}
		} else {
			return nil
		}
	}
	k.On, k.By = j.KeepMAC, "settings"
	if m.vmByHand(j) || m.hciReadBy(j) != nil {
		k.By = "platform"
	}
	return k
}

// newHas: the new VM of j has the address b, as it was set up or because somebody gave
// it to it on the platform.
func newHas(j *Job, b licenceBound) bool {
	has := b.To == boundCard && j.KeepMAC
	if j.VM != nil {
		for _, mac := range j.VM.MACs {
			has = has || normMAC(mac) == normMAC(b.MAC)
		}
	}
	return has
}

// keepMACHow: how the new VM gets the address of the source that it needs.
func keepMACHow(mc *inventory.Machine) string {
	if mc != nil && mc.BootImage && onSangfor(mc) { // hciKeepsMAC
		return ". Set it on the platform after the cutover, while this machine is off"
	}
	return ". The setting \"Keep the same MAC addresses\" of this machine does that"
}
