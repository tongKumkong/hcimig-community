package manager

// The hardware id (BIOS UUID) of the source on its new VM: this machine's setting
// keep_uuid, off unless a person asks for it. A licence can be bound to that id, and
// with it one that hcimig found (licence.go). inventory/hwid.go says what a platform
// is given so that the system shows the same id there.
//
// Two running machines never have one id by hcimig's doing. HCI changes the id of a VM
// that is off: the new VM gets it at the switch to its own disk, when its source is off
// or this cutover shuts it down, and has its own again on the boot image. SCP gives one
// only to a VM that it makes: that VM has it while it copies, on the boot image, and
// the Cut over dialog says that the source has to go off. A test copy has an id of its
// own.
//
// On HCI the disks get the serial numbers of the source's disks with it.
//
// A platform that refuses stops no migration: the page and the record say that the new
// VM has another id.

import (
	"errors"
	"fmt"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// uuidWay: how the new VM of j can get the hardware id of its source: "switch" (until
// the cutover), "create" (only a VM that is being made), or "" where a person makes the
// VM or works on it. m.mu held.
func (m *Manager) uuidWay(j *Job) string {
	drv, err := m.driverFor(j)
	if err != nil || m.vmByHand(j) {
		return ""
	}
	switch g, ok := drv.(dest.HardwareIDGiver); {
	case !ok:
		return ""
	case g.GivesHardwareID():
		return "switch"
	}
	return "create"
}

// sourceUUID: what the new VM of j is given for it, and the id as the source's own
// system shows it; "" while no reader said it. m.mu held.
func (m *Manager) sourceUUID(j *Job) (give, shown string) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return "", ""
	}
	return src.Machine.GiveUUID(), src.Machine.ShownUUID()
}

const (
	uuidByHand  = "hcimig gives a new VM the hardware id of its source only where it makes that VM itself, on Sangfor HCI or through SCP"
	uuidTooLate = "the new VM exists already, and SCP gives a hardware id only to a VM that it is making. Remove this migration together with its new VM, then set the machine up again"
	uuidUnknown = "the hardware id of this machine is not known"
	uuidUpdate  = uuidUnknown + ": hcimig on it is of an earlier version, which does not report it. Update hcimig on that machine first"
)

// uuidCannot: why the new VM of j cannot get another hardware id than it is set up for;
// nil when it can. m.mu held.
func (m *Manager) uuidCannot(j *Job) error {
	switch way := m.uuidWay(j); {
	case way == "":
		return errors.New(uuidByHand)
	case way == "create" && j.VM != nil:
		return errors.New(uuidTooLate)
	}
	if give, _ := m.sourceUUID(j); give == "" {
		return errors.New(m.uuidUnknownWhy(j))
	}
	return nil
}

// uuidUnknownWhy: m.mu held.
func (m *Manager) uuidUnknownWhy(j *Job) string {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil && src.VMRef == "" && src.Machine.Platform == "windows" && versionOlder(src.Version, m.cfg.Version) {
		return uuidUpdate
	}
	return uuidUnknown
}

// staysOff: the source of j does not run beside its new VM: it is off, this cutover
// shuts it down, or it is gone. One on the boot image does not run its own system. m.mu
// held.
func (m *Manager) staysOff(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return j.after() == "shutdown" || j.sourceGone() || m.srcOffNow(j) || finalOff(j) || src == nil || src.Machine == nil || src.Machine.BootImage
}

// uuidToMake is the hardware id that the new VM of j is made with, "" for none. m.mu
// held.
func (m *Manager) uuidToMake(j *Job) string {
	if !j.KeepUUID || m.uuidWay(j) != "create" {
		return ""
	}
	give, _ := m.sourceUUID(j)
	return give
}

// uuidAtSwitch is the hardware id that the new VM of j gets at the switch to its own
// disk, "" for its own. m.mu held.
func (m *Manager) uuidAtSwitch(j *Job) string {
	if !j.KeepUUID || m.uuidWay(j) != "switch" || !m.staysOff(j) {
		return ""
	}
	give, _ := m.sourceUUID(j)
	return give
}

// serialsAtSwitch are the serial numbers that the disks of the new VM of j get at the
// switch to its own disk; nil for the platform's. They go with the hardware id: a licence
// can hang on either. Unlike that id two running machines may have the same ones: nothing
// outside of a machine sees them. HCI takes one for a disk, SCP has no word for it. m.mu
// held.
func (m *Manager) serialsAtSwitch(j *Job) []string {
	if !j.KeepUUID || j.Spec == nil || m.uuidWay(j) != "switch" {
		return nil
	}
	return j.Spec.DiskSerials
}

// serialsSaid writes down what became of them. m.mu held.
func (j *Job) serialsSaid(want []string) {
	var has, not []string
	for i, w := range want {
		if w == "" {
			continue
		}
		s := fmt.Sprintf("disk %d: %s", i+1, w)
		if i < len(j.VM.DiskSerials) && j.VM.DiskSerials[i] == w {
			has = append(has, s)
		} else {
			not = append(not, s)
		}
	}
	if len(has) > 0 {
		j.logStep(trace.Info, "boot.switch-to-disk", trace.PhOK, "the disks of the new VM have the serial numbers of the source's disks ("+strings.Join(has, "; ")+")", trace.F{"serials": j.VM.DiskSerials})
	}
	if len(not) > 0 {
		j.logStep(trace.Warn, "boot.switch-to-disk", "", "WARNING: HCI did not give the disks of the new VM the serial numbers of the source's disks ("+strings.Join(not, "; ")+"). A licence that is bound to one of them has to be renewed by its maker", trace.F{"missing": not})
	}
}

// The values of Job.UUIDLeft: why the new VM has another hardware id although the
// machine's setting asks for the source's.
const (
	uuidLeftRefused = "refused" // the platform's words are in VM.UUIDNote
	uuidLeftRuns    = "source-runs"
	uuidLeftUnknown = "unknown"
)

// uuidSaid writes down what became of the hardware id once the new VM of j was made, or
// switched to its own disk. m.mu held.
func (m *Manager) uuidSaid(j *Job, step string) {
	was := j.UUIDLeft
	j.UUIDLeft = ""
	if !j.KeepUUID || j.VM == nil || m.uuidWay(j) == "switch" && step == "provision.create" {
		return
	}
	_, shown := m.sourceUUID(j)
	if j.VM.GivenUUID != "" {
		if step == "provision.create" || m.uuidWay(j) == "switch" {
			j.logStep(trace.Info, step, trace.PhOK, "the new VM has the hardware id of its source ("+shown+"): leave the source off once the new VM runs its own system", trace.F{"uuid": j.VM.GivenUUID, "shown": shown})
		}
		return
	}
	why := ""
	switch {
	case j.VM.UUIDNote != "":
		j.UUIDLeft, why = uuidLeftRefused, j.VM.UUIDNote
	case shown == "":
		j.UUIDLeft, why = uuidLeftUnknown, "the new VM has a hardware id of its own, not that of its source: "+m.uuidUnknownWhy(j)
	case !m.staysOff(j):
		j.UUIDLeft, why = uuidLeftRuns, "the new VM has a hardware id of its own, because its source is not shut down: two running machines must not have the same one"
	default:
		j.UUIDLeft, why = uuidLeftRefused, "the new VM has a hardware id of its own: the platform does not show that of its source"
	}
	if j.UUIDLeft != was {
		j.logStep(trace.Warn, step, "", "WARNING: "+why+". A licence that is bound to the old one has to be renewed by its maker", trace.F{"shown": shown, "left": j.UUIDLeft})
	}
}

// ---------------------------------------------------------------------------
// What a person is told and offered

// kept: what the new VM of a job has of its source, as a licence asks for it.
type kept struct{ mac, id bool }

// keptBy: as j is set up now, or as it was done. m.mu held.
func (m *Manager) keptBy(j *Job) kept {
	k := kept{mac: j.KeepMAC, id: j.VM != nil && j.VM.GivenUUID != ""}
	if !k.id && j.KeepUUID && j.State != "cutover" && j.State != "done" {
		k.id = m.uuidCannot(j) == nil
	}
	return k
}

// keepUUIDFor: a licence on the source is bound to its hardware id.
type keepUUIDFor struct {
	What string `json:"what"` // the licence service ("FlexNet")
	On   bool   `json:"on"`   // the new VM gets it, as set up now, or has it
	// By: "settings" where one click does it (keep_uuid), "late" for a new VM that SCP
	// made without it, "platform" where hcimig does not make the VM.
	By string `json:"by"`
}

// keepUUIDOf: nil when nothing asks for it, or from the start of the cutover on. m.mu
// held.
func (m *Manager) keepUUIDOf(j *Job) *keepUUIDFor {
	src := m.Nodes[j.SourceNode]
	if j.State == "cutover" || j.State == "done" || src == nil || src.Machine == nil {
		return nil
	}
	for _, r := range rolesOf(j) {
		if r.Kind != inventory.RoleLicence || boundOf(r, jobMachine(j, src.Machine)).To != boundID {
			continue
		}
		k := &keepUUIDFor{What: r.Name, On: m.keptBy(j).id, By: "settings"}
		if way := m.uuidWay(j); way == "" {
			k.By = "platform"
		} else if way == "create" && j.VM != nil {
			k.By = "late"
		}
		return k
	}
	return nil
}

// boundToID names the licence service of n that is bound to its hardware id, for the
// form in which it is set up ("" none).
func boundToID(n *Node) string {
	if n.Machine == nil {
		return ""
	}
	for _, r := range n.Machine.Roles {
		if r.Kind == inventory.RoleLicence && boundOf(r, n.Machine).To == boundID {
			return r.Name
		}
	}
	return ""
}

// uuidView: the new VM gets the hardware id of its source, which has to be off then. nil:
// it does not.
type uuidView struct {
	Shown string `json:"shown"` // as the source's own system shows it
	Has   bool   `json:"has"`   // the new VM has it already
	// NeedsOff: as this machine is set up now, its source is not shut down at the cutover.
	NeedsOff bool `json:"needs_off"`
}

// uuidViewOf: m.mu held.
func (m *Manager) uuidViewOf(j *Job) *uuidView {
	if !j.KeepUUID || j.State == "cutover" || j.State == "done" || !m.keptBy(j).id {
		return nil
	}
	_, shown := m.sourceUUID(j)
	return &uuidView{Shown: shown, Has: j.VM != nil && j.VM.GivenUUID != "", NeedsOff: !m.staysOff(j)}
}

// uuidLine is the pre-check's line when j is set up with the setting. m.mu held.
func (m *Manager) uuidLine(j *Job) string {
	if !j.KeepUUID {
		return ""
	}
	if err := m.uuidCannot(j); err != nil {
		return "the new VM gets a hardware id of its own, although this machine's setting asks for that of the source: " + err.Error()
	}
	_, shown := m.sourceUUID(j)
	return "the new VM gets the hardware id of the source (" + shown + "). It is for a source that is shut down at the cutover and stays off: two running machines must not have the same one"
}

// ---------------------------------------------------------------------------
// Which of two machines with one hardware id

// notItsNewVM: r, which shows the machine identity of the source n, is n itself, and not
// the new VM that was given its hardware id: that one has the source's disks, and so the
// system's own id as well. Where nothing tells the two apart it is not taken for the
// source: an order to shut that one down would reach the new VM. m.mu held.
func (m *Manager) notItsNewVM(n *Node, r *RegisterReq) bool {
	for _, j := range m.Jobs {
		if j.SourceNode == n.ID && (j.State == "done" || j.State == "cutover") && j.VM != nil && j.VM.GivenUUID != "" && whichAsks(n, j, r) != theSource {
			return false
		}
	}
	return true
}

// idTells: a machine with the hardware id of j's new VM is that VM. Not where that one has
// the id and the network addresses of its source: the source may have been started from
// this boot image, and a copy would overwrite its disks. m.mu held.
func (m *Manager) idTells(j *Job) bool {
	src := m.Nodes[j.SourceNode]
	return j.VM == nil || j.VM.GivenUUID == "" || src == nil || src.Machine == nil || !overlap(lowerAll(j.VM.MACs), lowerAll(nicMACs(src.Machine)))
}

// byHardware: which of the two b is that have one hardware id: the machine a, or its new
// VM, which runs on Sangfor HCI. By what the disks say of themselves, else by the makers
// that the machine and its disks name.
func byHardware(a, b *inventory.Machine) askedBy {
	if same, told := ownDisks(a, b); same {
		return theSource
	} else if told {
		return theNewVM
	}
	machine := func(m *inventory.Machine) []string {
		if m.Hardware == nil {
			return nil
		}
		return []string{strings.TrimSpace(m.Hardware.Vendor + " " + m.Hardware.Model)}
	}
	disks := func(m *inventory.Machine) (out []string) {
		for _, d := range m.Disks {
			out = append(out, d.Model)
		}
		return out
	}
	for _, names := range []func(*inventory.Machine) []string{machine, disks} {
		was, told, same := map[string]bool{}, false, false
		for _, s := range names(a) {
			was[s] = s != ""
		}
		for _, s := range names(b) {
			if p := inventory.VirtualPlatform(s); was[s] && p != "Sangfor HCI" && p != "KVM" {
				return theSource
			}
			told, same = told || s != "", same || was[s]
		}
		delete(was, "")
		if told && len(was) > 0 && !same {
			return theNewVM
		}
	}
	return cannotTell
}
