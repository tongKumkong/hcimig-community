package manager

// What hangs on a source and does not come along with the copy of its disks
// (inventory/attached.go), and where a person sees that and its licences (licence.go).
//
// A person is told while it can still be arranged, once and where they look
// anyway: with what to do in the machine's check before starting, by name in the
// Cut over and Plan dialogs, with a quiet word in the machine's row of the list,
// with one line on the page of its wave and of its application group. After the
// cutover it is what the migration report leaves to do on that machine. No cutover
// waits for it, and nobody is asked to tick anything before one.
//
// A job goes by what its source said last (Job.Attached): an agent looks again
// every few minutes, so a key that was pulled out is gone from it. Of a machine that
// is read through its platform the copied disks know more than the platform does, and of
// every Windows they tell which programs are set to one of its network cards
// (Node.SeenAttached). From the start of the cutover on the list stands as it is.

import (
	"fmt"
	"reflect"
	"strings"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// attachedSays: what it means that such a thing hangs on the source, and what to do
// about it. %s: which ones.
var attachedSays = map[string]string{
	inventory.AttachedKey: "this machine has a licence key on USB: %s. Its program looks for it on the new VM too. " +
		"At the cutover, plug the key into a node of the new platform and map it to the new VM (HCI: USB Mapping), or ask the maker before that for a licence without a key",
	inventory.AttachedProgram: "PCs work with a program that lies in a shared folder of this machine: %s. Its registration may be bound to this machine, " +
		"and the new VM has another board, another processor and other disk serial numbers. " +
		"Ask its maker before the cutover whether it may run on a virtual machine, and how it is registered there",
	inventory.AttachedUSB: "this is connected to the machine by USB, and the new VM does not get it: %s. " +
		"If a program here needs it, plug it into a node of the new platform at the cutover and map it to the new VM (HCI: USB Mapping), or use a box that brings USB over the network",
	inventory.AttachedPort: "the new VM does not get these ports of this machine: %s. " +
		"For a device on one of them, map a USB adapter with such a port to the new VM (HCI: USB Mapping), or use a box that brings serial lines over the network. Try it before the cutover",
	inventory.AttachedCard: "this machine has a card that the new VM does not get: %s. " +
		"If a program here needs it, put the card into a node of the new platform and map it to the new VM (HCI: PCIe Mapping), or leave this machine where it is and move only its database or its files",
	inventory.AttachedTape: "this machine has a tape drive that the new VM does not get: %s. " +
		"Before the cutover, move the backup job that writes to it to a machine that keeps the drive",
	inventory.AttachedPrinter: "others print through this machine on a printer that is connected to it by cable: %s. The new VM does not reach it. " +
		"Before the cutover, connect the printer to the network or to a PC, and share it there",
	inventory.AttachedUPS: "a UPS reports to this machine by cable: %s. The new VM does not see it. " +
		"If this machine tells others to shut down at a power cut, another machine has to do that after the cutover",
	inventory.AttachedChoice: "a program here works with a chosen network card of this machine: %s. The new VM has other cards. " +
		"After the cutover, open the program's settings on the new VM and choose the new card. In brackets: the connection that is chosen now",
	inventory.AttachedCrypt: "a program here can encrypt files: %s. The new VM is another machine to it and may get no key, and then such files cannot be opened there. " +
		"Before the cutover, ask the person who looks after that program how the new VM gets the key",
	// AttachedControl: said only where something fails (whyRefused).
}

// attachedCut: the same in the Cut over dialog and before a cutover on the command line, where a
// sentence or two have to be enough. %s: which ones. Every kind of attachedAhead has one.
var attachedCut = map[string]string{
	inventory.AttachedKey: "programs and data come along. The USB licence key %s does not: after the cutover, plug it into a node of the new platform " +
		"and map it to the new VM (HCI: USB Mapping), then check the program's licence",
	inventory.AttachedUSB: "the USB device %s does not come along. If a program needs it, plug it into a node of the new platform after the cutover " +
		"and map it to the new VM (HCI: USB Mapping)",
	inventory.AttachedPort: "the new VM does not have the port %s. If a device is connected to it, map a USB adapter with such a port to the new VM " +
		"(HCI: USB Mapping). Try it before the cutover",
	inventory.AttachedCard: "the new VM does not have the card %s. If a program needs it, put it into a node of the new platform " +
		"and map it to the new VM (HCI: PCIe Mapping)",
	inventory.AttachedTape:    "the tape drive %s does not come along. Before the cutover, move its backup job to a machine that keeps the drive",
	inventory.AttachedPrinter: "the printer %s is connected to the old machine by cable. Before the cutover, connect it to the network or to a PC, and share it there",
}

// attachedWord: what such a thing is, in front of its name: "Sentinel HL" alone says it to
// nobody who has not bought one. The page has the same words (i18n.js, see.k.*) and knows
// them again in see_to.
var attachedWord = map[string]string{
	inventory.AttachedKey: "USB licence key", inventory.AttachedUSB: "USB device", inventory.AttachedPort: "serial or parallel port",
	inventory.AttachedCard: "add-in card", inventory.AttachedTape: "tape drive", inventory.AttachedPrinter: "shared printer",
}

// byKind calls do for each kind in l with its names. l is sorted by kind.
func byKind(l []inventory.Attached, do func(kind, names string)) {
	for i := 0; i < len(l); {
		k := i
		for k < len(l) && l[k].Kind == l[i].Kind {
			k++
		}
		do(l[i].Kind, inventory.AttachedNames(l[i:k]))
		i = k
	}
}

// attachedLines: the lines of the check before starting, one for each kind.
func attachedLines(l []inventory.Attached) []string {
	var out []string
	byKind(l, func(kind, names string) {
		if s := attachedSays[kind]; s != "" {
			out = append(out, fmt.Sprintf(s, names))
		}
	})
	return out
}

// attachedRoles: what of l the dialog of a cutover says, one line for each kind.
func attachedRoles(l []inventory.Attached) []cutoverRole {
	var out []cutoverRole
	byKind(attachedAhead(l), func(kind, names string) {
		s := attachedCut[kind]
		if s == "" {
			s = attachedCut[inventory.AttachedUSB]
		}
		out = append(out, cutoverRole{Kind: "attached", Name: kind, Label: names, Note: fmt.Sprintf(s, names)})
	})
	return out
}

func hasAttached(l []inventory.Attached, kind string) bool {
	for _, a := range l {
		if a.Kind == kind {
			return true
		}
	}
	return false
}

// keyRemote: some keys for one person refuse a session from elsewhere, and a PC that
// has become a VM is reached in no other way.
const keyRemote = "Some licence keys do not allow that. Try it on this PC before the cutover: sign in by Remote Desktop and start the program that needs the key. If it refuses, ask its maker for a key for servers"

// desktopLine: how the person who works at a PC reaches it once it is a VM, "" when
// nothing has to be done for that. desktop: Machine.Desktop.
func desktopLine(desktop string, l []inventory.Attached) string {
	key := hasAttached(l, inventory.AttachedKey)
	s := ""
	switch desktop {
	case inventory.DesktopRemote:
		if key {
			s = "whoever works at this PC comes in by Remote Desktop after the cutover"
		}
	case inventory.DesktopOff:
		s = "Remote Desktop is switched off on this PC, and after the cutover nobody reaches its desktop without it. Switch it on before the cutover, or on the new VM's console after it"
	case inventory.DesktopNone:
		s = "this edition of Windows lets nobody in by Remote Desktop, and after the cutover nobody reaches the desktop of this PC without it. Upgrade it to Windows Pro before the cutover, or install another program for remote control"
	}
	if s != "" && key {
		s += ". " + keyRemote
	}
	return s
}

// hangsOn: what hangs on a source, by its own word and by that of its copied disks.
func hangsOn(src *Node) []inventory.Attached {
	return inventory.MoreAttached(src.Machine.Attached, src.SeenAttached)
}

// takeAttached takes over what hangs on the source of j and says what is new, once
// each, as lines of the check before starting. quiet: they are written already (job
// creation: Preflight has them). Whether anything changed. m.mu held.
func (m *Manager) takeAttached(j *Job, src *Node, quiet bool) bool {
	if j == nil || src == nil || src.Machine == nil || j.State == "cutover" || j.State == "done" {
		return false
	}
	was, now := j.Attached, hangsOn(src)
	if reflect.DeepEqual(was, now) {
		return false
	}
	j.Attached = now
	key := func(a inventory.Attached) string { return a.Kind + ":" + a.Name }
	var fresh, gone []inventory.Attached
	has := map[string]bool{}
	for _, a := range now {
		k := key(a)
		if has[k] = true; !contains(j.AttachedSaid, k) {
			j.AttachedSaid, fresh = append(j.AttachedSaid, k), append(fresh, a)
		}
	}
	for _, a := range was {
		if !has[key(a)] {
			gone = append(gone, a)
		}
	}
	if quiet {
		return true
	}
	say := attachedLines(fresh)
	if l := desktopLine(src.Machine.Desktop, fresh); l != "" && !logHolds(j, "preflight: "+l) {
		say = append(say, l)
	}
	for _, l := range say {
		m.logEvent(j, "preflight: "+l, trace.Event{Level: trace.Warn, Step: "preflight", Msg: "preflight: " + l, F: trace.F{"attached": fresh}})
	}
	if len(gone) > 0 {
		m.jt(j).Event(trace.Info, "guest.attached", "no longer on this machine: "+inventory.AttachedNames(gone), trace.F{"gone": gone})
	}
	return true
}

// attachedFromLook takes from a look at the copied disks what hung on the source when it
// last ran. A look that recognised no system says nothing. speaks: something of hcimig
// runs in the source and says that itself, all but which programs are set to one network
// card: nobody searches the settings of a system that is at work for that. m.mu held.
func (m *Manager) attachedFromLook(j *Job, src *Node, g *inventory.GuestLook, speaks bool) {
	if src == nil || src.Machine == nil || g.Platform == "" || g.Facts == nil {
		return
	}
	src.SeenAttached = g.Facts.Attached
	if speaks {
		src.SeenAttached = attachedOf(g.Facts.Attached, inventory.AttachedChoice)
	}
	m.takeAttached(j, src, false)
}

// attachedAhead: what of l does not come along and asks a person for something at the
// cutover. Of a UPS and of a driver that can encrypt files the line in the check before
// starting is enough, and for a program that is set to one network card there is something to
// do on the new VM only.
func attachedAhead(l []inventory.Attached) []inventory.Attached {
	var out []inventory.Attached
	for _, a := range l {
		switch a.Kind {
		case inventory.AttachedUPS, inventory.AttachedProgram, inventory.AttachedChoice, inventory.AttachedCrypt, inventory.AttachedControl:
		default:
			out = append(out, a)
		}
	}
	return out
}

// attachedOf: those of one kind.
func attachedOf(l []inventory.Attached, kind string) []inventory.Attached {
	var out []inventory.Attached
	for _, a := range l {
		if a.Kind == kind {
			out = append(out, a)
		}
	}
	return out
}

// programsOf: the programs in shared folders. They come along; their licence may not.
func programsOf(l []inventory.Attached) []inventory.Attached {
	return attachedOf(l, inventory.AttachedProgram)
}

// programsKept: mc with the programs that old names. Whether PCs work with one shows only
// while they do: an agent that was started on a Saturday has seen nobody yet.
func programsKept(old, mc *inventory.Machine) *inventory.Machine {
	if old == nil || mc == nil {
		return mc
	}
	all := append([]inventory.Attached{}, mc.Attached...)
	for _, p := range programsOf(old.Attached) {
		has := false
		for _, a := range all {
			has = has || a.Kind == p.Kind && a.Name == p.Name
		}
		if !has {
			all = append(all, p)
		}
	}
	if len(all) == len(mc.Attached) {
		return mc
	}
	c := *mc
	c.Attached = inventory.CleanAttached(all)
	return &c
}

// whyLocked: a service of the new VM that does not answer may be unable to read its files.
// "" where nothing on the machine encrypts any. m.mu held.
func whyLocked(j *Job) string {
	l := attachedOf(j.Attached, inventory.AttachedCrypt)
	if len(l) == 0 {
		return ""
	}
	return "A program on it can encrypt files (" + inventory.AttachedNames(l) + ") and may have got no key"
}

// whyRefused: the new VM has no address, and nothing was heard of its first start, which was
// to set it: a program that lets others do only what they may can have refused that. The
// script stays where it is until it has run, and Windows tries it again at every start.
// "" where that is not so. m.mu held.
func whyRefused(j *Job) string {
	l := attachedOf(j.Attached, inventory.AttachedControl)
	if what, _ := lastNetwork(j); len(l) == 0 || what != "scheduled" || j.Check.HeardAt != nil {
		return ""
	}
	return " A program on it can refuse what it does not know (" + inventory.AttachedNames(l) + "), and hcimig's first start sets the IP addresses" +
		". Allow %SystemRoot%\\Temp\\hcimig-firstboot in it for one start and restart the new VM."
}

// ---------------------------------------------------------------------------
// Many machines

// attachedKinds: what of a machine a person has to see to before its cutover, for its
// row in the list: kinds of inventory.Attached, "licence", and "mac" (jobKinds).
func attachedKinds(l []inventory.Attached, roles []inventory.Role, mc *inventory.Machine, k kept) []string {
	var out []string
	for _, a := range attachedAhead(l) {
		if !contains(out, a.Kind) {
			out = append(out, a.Kind)
		}
	}
	licence := len(programsOf(l)) > 0
	for _, r := range roles {
		if r.Kind == inventory.RoleLicence && !licence {
			b, line := licenceAhead(r, mc, l, k)
			licence = line != "" && b.To != boundSelf // that one is for after the cutover
		}
	}
	if licence {
		out = append(out, "licence")
	}
	return out
}

// jobKinds: the same for the machine of a job, with "mac" for a router that needs the
// same MAC addresses and is not to get them; nil from the start of the cutover on. m.mu
// held.
func (m *Manager) jobKinds(j *Job) []string {
	if j.State == "cutover" || j.State == "done" {
		return nil
	}
	out := attachedKinds(j.Attached, rolesOf(j), m.licensed(j), m.keptBy(j))
	if !j.KeepMAC && m.portsBound(j).To == boundCard {
		out = append(out, "mac")
	}
	return out
}

// seeTo names for the machine's page what attachedKinds only counts. all: also a licence
// that needs the source's MAC addresses or its hardware id, which the page of a job has
// a note for (keepMACOf, keepUUIDOf).
func seeTo(l []inventory.Attached, roles []inventory.Role, mc *inventory.Machine, k kept, all bool) string {
	var out []string
	byKind(attachedAhead(l), func(kind, names string) { out = append(out, strings.TrimSpace(attachedWord[kind]+" "+names)) })
	for _, r := range roles {
		if r.Kind != inventory.RoleLicence {
			continue
		}
		if b, line := licenceAhead(r, mc, l, k); line != "" && b.To != boundSelf && (all || b.To != boundCard && b.To != boundID) {
			out = append(out, "licence ("+r.Name+")") // the service comes along
		}
	}
	for _, p := range programsOf(l) {
		out = append(out, "licence ("+p.Name+")")
	}
	return strings.Join(out, "; ")
}

// seeToOf: the same of a source that has no migration yet. m.mu held.
func (m *Manager) seeToOf(n *Node) string {
	if n.Machine == nil || m.Jobs[n.JobID] != nil {
		return ""
	}
	return seeTo(hangsOn(n), n.Machine.Roles, n.Machine, kept{}, true)
}

// aheadView: what a person sees to on the source of a job before its cutover, as every
// answer about the job has it.
type aheadView struct {
	// KeepMACFor: why the new VM needs the source's MAC addresses.
	KeepMACFor *keepMACFor `json:"keep_mac_for,omitempty"`
	// KeepUUIDFor: a licence is bound to the source's hardware id. GetsUUID: the new VM
	// gets that id (hwid.go).
	KeepUUIDFor *keepUUIDFor `json:"keep_uuid_for,omitempty"`
	GetsUUID    *uuidView    `json:"gets_uuid,omitempty"`
	// SeeTo names what does not come along: devices, ports, cards, licences.
	SeeTo string `json:"see_to,omitempty"`
	// LicenceEnds: the licence of the host of its source ends soon, or has ended.
	LicenceEnds *licenceEndView `json:"licence_ends,omitempty"`
	// EmptyHold: as cutover-check says it.
	EmptyHold *emptyHoldView `json:"empty_hold,omitempty"`
	// SameName: another machine in the network of its new VM has its computer name
	// (samename.go).
	SameName *sameName `json:"same_name,omitempty"`
	// SourceWentOn: why a start from its final copy is refused at first (cutagain.go).
	SourceWentOn string `json:"source_went_on,omitempty"`
	// PlanNeeds: its planned cutover waits for its source or its new VM to report in (planneeds.go).
	PlanNeeds *planNeeds `json:"plan_needs,omitempty"`
}

// aheadViewOf: m.mu held.
func (m *Manager) aheadViewOf(j *Job) aheadView {
	v := aheadView{KeepMACFor: m.keepMACOf(j), KeepUUIDFor: m.keepUUIDOf(j), GetsUUID: m.uuidViewOf(j), LicenceEnds: m.licenceView(j), PlanNeeds: m.planNeedsOf(j)}
	if j.State != "cutover" && j.State != "done" {
		v.SeeTo = seeTo(j.Attached, rolesOf(j), m.licensed(j), m.keptBy(j), false)
		v.EmptyHold = j.emptyHoldOf()
		v.SameName = m.sameNameOf(j, false)
		if n := len(j.Passes); n > 0 && j.Passes[n-1].Finalized { // else what kept the system from being prepared comes first
			v.SourceWentOn = m.wentOnSince(j)
		}
	}
	return v
}
