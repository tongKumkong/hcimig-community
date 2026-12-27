package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// A machine's settings after its set-up (action "settings", arg a JSON
// object with only what changes):
//
//	times              how fast its copies go, and when (times.go), null =
//	                   nothing of its own. It says all that limit_mbps and
//	                   copy_priority say, so it is given without them
//	first_copy_at      its first copy does not begin before, null = at once
//	limit_mbps         the speed limit of its copies, 0 = none: with times,
//	                   what holds in the time that no row of them names
//	path               auto | direct | relay
//	no_compress        send the blocks as they are (false: compressed while
//	                   that gets more data through)
//	freeze             pause writes on the source for the final copy (kept
//	                   only where hcimig can: a Linux agent, a VMware VM)
//	stop_services      an agent on a running machine: the services stopped
//	                   there right before the final copy (a list of names;
//	                   job param stop_services)
//	shadow_set         a Windows agent: one shadow copy set of all volumes
//	                   with the applications' writers (false: a shadow copy
//	                   per volume; job param shadow_set=off)
//	start_destination  start the new VM at the end of the cutover
//	keep_agent         leave the agent on the source and the new VM
//	keep_mac           the new VM gets the source's MAC addresses
//	keep_uuid          the new VM gets the source's hardware id (BIOS UUID):
//	                   on HCI until the cutover, through SCP until the new VM
//	                   is made (hwid.go)
//	virtio             the new VM starts from a VirtIO disk when its system
//	                   has the driver (false: it stays on an IDE disk)
//	cpus, memory_mb    the size the new VM is made with (until it is made)
//	nutanix_pd         a Nutanix VM: auto | existing | off, how changes are
//	                   tracked through a protection domain (job param
//	                   nutanix_pd, absent = auto)
//	tpm                source | on | off: whether the new VM gets a TPM 2.0
//	                   (source: when the source has a TPM; job param tpm,
//	                   absent = source). Until the new VM is made
//	copy_priority      low | normal: whether the copies give way to the own
//	                   programs of the machine they are read on, and to what
//	                   else goes over the link to the new VM (job param
//	                   copy_priority, absent = low)
//	net_shut           a Windows agent: auto | on | off, whether the network
//	                   of a source that goes off at the cutover is shut for
//	                   the final copy (job param net_shut, absent = auto)
//	empty_disks        the disks that the new VM gets new and empty, by name,
//	                   the whole list ([]: every disk is copied). Not while
//	                   a copy runs (emptydisks.go)
//	pair_wait          its cutover waits while a machine that stands in for
//	                   it is away for its own (false: both can be off at the
//	                   same time; job param pair_wait=off)
//	start_by_hand      the new VM starts the services that run on the source
//	                   and are set to start by hand (false: it does not; job
//	                   param start_by_hand=off)
//
// All of them are read when a copy or the cutover starts, so a change
// holds from the next copy. What says how fast a copy goes reaches one that
// runs as well (timeshare.go). None can change once the cutover has started.
// Nothing here touches the source or the new VM now: it is what hcimig will
// do (nutanix_pd decides whether the next copy adds a protection domain on
// the source cluster, or snapshots in the VM's own, or removes hcimig's).

// settingsByKey, settingsZoneKey: the HTTP layer adds who asks to a settings
// order, and by which clock they live, under these keys (they are no settings).
const settingsByKey, settingsZoneKey = "_by", "_zone"

// The bounds of a machine's copy settings, for a new job and a change.
const (
	maxLimitMbps   = 100000
	maxIntervalMin = 43200 // 30 days
)

var (
	errLimitMbps   = errors.New("limit_mbps: a whole number of Mbit/s, 0 for no limit")
	errTimesAlone  = errors.New("times: it says the limit and the priority too, so give it without limit_mbps and copy_priority")
	errPath        = errors.New("path: auto, direct or relay")
	errIntervalMin = fmt.Errorf("interval_min: the minutes between scheduled copies, a whole number from 1 to %d (30 days), or 0 for no scheduled copies", maxIntervalMin)
)

// checkCopyLimits: a data path ("" is auto), a speed limit and a copy
// interval a job can work with.
func checkCopyLimits(path string, limitMbps, intervalMin int) error {
	if path != "" && path != "auto" && path != "direct" && path != "relay" {
		return errPath
	}
	if limitMbps < 0 || limitMbps > maxLimitMbps {
		return errLimitMbps
	}
	if intervalMin < 0 || intervalMin > maxIntervalMin {
		return errIntervalMin
	}
	return nil
}

// copyPriority: the job's setting copy_priority (low when it has none).
func copyPriority(j *Job) string {
	if j != nil && j.Params["copy_priority"] == "normal" {
		return "normal"
	}
	return "low"
}

// readBesidePrograms: hcimig reads this source from within a running
// machine that has other work: its own agent, or a Hyper-V host's. Other
// readers run on a collector or the boot image, at normal priority always.
func readBesidePrograms(src *Node) bool {
	if src == nil || src.Machine == nil || src.Machine.BootImage {
		return false
	}
	p := src.Machine.Platform
	return p == "linux" || p == "windows" || p == "hyperv"
}

// settingsBy adds who asks to a settings order's JSON object (arg as sent
// is kept when it is not one).
func settingsBy(arg, by string, zone *time.Location) string {
	var in map[string]json.RawMessage
	if json.Unmarshal([]byte(arg), &in) != nil || in == nil {
		return arg
	}
	in[settingsByKey], _ = json.Marshal(by)
	if zone != nil {
		in[settingsZoneKey], _ = json.Marshal(zoneSaid(zone))
	}
	out, _ := json.Marshal(in)
	return string(out)
}

// newTimes: how fast the copies of a machine are to go that is set up now, as somebody
// gave it. nil: they said nothing, or with a limit and a priority. m.mu held.
func (m *Manager) newTimes(t *Times, limitMbps int, params map[string]string, asked *time.Location) (*Times, error) {
	if t == nil {
		return nil, nil
	}
	if limitMbps != 0 || params["copy_priority"] != "" {
		return nil, errTimesAlone
	}
	t, err := t.check(m.nameZone(asked), m.now())
	if err != nil {
		return nil, fmt.Errorf("times: %w", err)
	}
	return t, nil
}

// vmByHand: a person made the new VM of j, with the cards it has: its MAC addresses are
// set on the platform. m.mu held.
func (m *Manager) vmByHand(j *Job) bool {
	d := m.Dests[j.Destination]
	return j.VM != nil && (d == nil || d.Driver == "manual")
}

// setSettings applies arg to the job. m.mu held.
func (m *Manager) setSettings(j *Job, arg string) error {
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arg), &in); err != nil || len(in) == 0 {
		return errors.New(`settings: give a JSON object with what changes, e.g. {"limit_mbps": 200, "path": "relay"}`)
	}
	// Who asks: put in by the HTTP layer (settingsBy), for the choices that
	// are recorded with who made them (pause_hold).
	by := "a person"
	if raw, ok := in[settingsByKey]; ok {
		var v string
		if json.Unmarshal(raw, &v) == nil && strings.TrimSpace(v) != "" {
			by = clip(strings.TrimSpace(v), 80)
		}
		delete(in, settingsByKey)
	}
	var asked *time.Location
	if raw, ok := in[settingsZoneKey]; ok {
		var v string
		json.Unmarshal(raw, &v)
		asked = zoneOf(v)
		delete(in, settingsZoneKey)
	}
	if len(in) == 0 {
		return errors.New(`settings: give a JSON object with what changes, e.g. {"limit_mbps": 200, "path": "relay"}`)
	}
	if j.State == "cutover" || j.State == "done" || j.ThenCutover {
		return errors.New("the cutover has started or is over: these settings cannot change any more")
	}
	// Everything is checked before anything is changed.
	nj := *j
	var said []string
	f := trace.F{}
	flag := func(k string, dst *bool, yes, no string) error {
		raw, ok := in[k]
		if !ok {
			return nil
		}
		var v bool
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("%s: true or false", k)
		}
		if v != *dst {
			*dst = v
			f[k] = v
			if v {
				said = append(said, yes)
			} else {
				said = append(said, no)
			}
		}
		return nil
	}
	// How fast its copies go, and when. "Said" up to here holds for a copy that runs too.
	times, newTimes := j.times(), false
	if raw, ok := in["times"]; ok {
		var t *Times
		if err := json.Unmarshal(raw, &t); err != nil {
			return fmt.Errorf("times: %w", err)
		}
		if in["limit_mbps"] != nil || in["copy_priority"] != nil {
			return errTimesAlone
		}
		t, err := m.newTimes(t, 0, nil, asked)
		if err != nil {
			return err
		}
		if t.Words() != times.Words() {
			times, newTimes = t, true
			f["times"] = t
			said = append(said, "times and speed: "+t.Words())
		}
	}
	if raw, ok := in["limit_mbps"]; ok {
		var v int
		if err := json.Unmarshal(raw, &v); err != nil || v < 0 || v > maxLimitMbps {
			return errLimitMbps
		}
		if v != nj.LimitMbps {
			nj.LimitMbps = v
			f["limit_mbps"] = v
			if v == 0 {
				said = append(said, "no speed limit")
			} else {
				said = append(said, fmt.Sprintf("speed limit %d Mbit/s", v))
			}
		}
	}
	speeds := len(said)
	firstAt := j.FirstCopyAt
	if raw, ok := in["first_copy_at"]; ok {
		var v *time.Time
		if err := json.Unmarshal(raw, &v); err != nil {
			return errors.New("first_copy_at: a time such as 2026-01-31T20:00:00Z, or null for at once")
		}
		if v != nil && len(j.Passes) > 0 {
			return errors.New("first_copy_at: its first copy has begun already")
		}
		if (v == nil) != (firstAt == nil) || v != nil && !v.Equal(*firstAt) {
			firstAt = v
			f["first_copy_at"] = v
			if v == nil {
				said = append(said, "its first copy begins at once")
			} else {
				said = append(said, "its first copy does not begin before "+dayClock(*v, m.now()))
			}
		}
	}
	if raw, ok := in["path"]; ok {
		var v string
		json.Unmarshal(raw, &v)
		if v != "auto" && v != "direct" && v != "relay" {
			return errPath
		}
		if v != nj.Path {
			nj.Path = v
			f["path"] = v
			said = append(said, "data path "+v)
		}
	}
	if err := flag("no_compress", &nj.NoCompress, "blocks are sent without compression", "blocks are compressed while that gets more data through"); err != nil {
		return err
	}
	if err := flag("freeze", &nj.Freeze, "writes are paused on the source during the final copy", "writes are not paused during the final copy"); err != nil {
		return err
	}
	if src := m.Nodes[j.SourceNode]; nj.Freeze && !j.Freeze && freezeIdle(src) {
		// Asked for where hcimig cannot do it: not set, and said why
		// (winsource.go). The other settings of the same request are taken.
		nj.Freeze = false
		delete(f, "freeze")
		said = said[:len(said)-1]
		said = append(said, "writes are not paused during the final copy, although that was asked: hcimig cannot pause the writes of this kind of source ("+freezeInstead(j, src)+")")
		f["freeze_refused"] = true
	}
	// Services to stop on the source before the final copy, and the shadow
	// copy set of a Windows machine's volumes (winsource.go).
	stop, wasStop := j.Params["stop_services"], j.Params["stop_services"]
	if raw, ok := in["stop_services"]; ok {
		v, err := m.setStopServices(j, raw)
		if err != nil {
			return err
		}
		if stop = v; stop != wasStop {
			f["stop_services"] = stop
			if stop == "" {
				said = append(said, "no service is stopped on the source before the final copy")
			} else {
				when := "right before the final copy"
				if stopsLate(j, m.Nodes[j.SourceNode]) {
					when = "when little of the final copy is left to read"
				}
				said = append(said, "these services are stopped on the source "+when+" (with the services that depend on them), started again if the cutover does not happen, and left stopped after it: "+strings.ReplaceAll(stop, ",", ", "))
			}
		}
	}
	shadowSet, wasShadowSet := j.Params["shadow_set"] != "off", j.Params["shadow_set"] != "off"
	if err := flag("shadow_set", &shadowSet, "a Windows agent reads all volumes from one shadow copy set of one point in time, with the applications' writers", "a Windows agent makes a shadow copy per volume, one after the other, without the applications' writers"); err != nil {
		return err
	}
	pairWait, wasPairWait := j.Params["pair_wait"] != "off", j.Params["pair_wait"] != "off"
	if err := flag("pair_wait", &pairWait, "the cutover waits while a machine that stands in for this one is being cut over or not checked yet", "the cutover does not wait for a machine that stands in for this one: both can be off at the same time"); err != nil {
		return err
	}
	byHand, wasByHand := j.Params["start_by_hand"] != "off", j.Params["start_by_hand"] != "off"
	if err := flag("start_by_hand", &byHand, "the new VM starts the services that run on the source and are set to start by hand", "the new VM does not start the services that are set to start by hand on the source"); err != nil {
		return err
	}
	if err := flag("start_destination", &nj.StartDest, "the new VM is started at the end of the cutover", "the new VM is left off at the end of the cutover"); err != nil {
		return err
	}
	if _, ok := in["start_destination"]; ok && nj.FoundOff != nil {
		// A person's own word, which no longer goes by what the source does.
		if nj.FoundOff = nil; !nj.StartDest {
			f["start_destination"] = false
			said = append(said, "the new VM is left off at the end of the cutover, also when the source runs by then")
		}
	}
	if err := flag("keep_agent", &nj.KeepAgent, "the agent is left in place after the cutover", "the agent is removed after the cutover"); err != nil {
		return err
	}
	macs := nj.KeepMAC
	if err := flag("keep_mac", &macs, "the new VM gets the source's MAC addresses at the cutover", "the new VM keeps MAC addresses of its own"); err != nil {
		return err
	}
	var nicMACs []string
	if macs != nj.KeepMAC {
		// The addresses are in the new VM's description.
		if m.vmByHand(j) {
			return errors.New("keep_mac: the new VM was made by hand with its cards: set their MAC addresses on the platform")
		}
		if s := m.hciReadBy(j); macs && s != nil {
			return hciKeepsMAC(s)
		}
		if j.Spec == nil {
			return errors.New("keep_mac: this machine has no description of its new VM")
		}
		nicMACs = make([]string, len(j.Spec.NICs))
		if macs {
			n := m.Nodes[j.SourceNode]
			var cards []inventory.NIC
			if n != nil && n.Machine != nil {
				cards = jobMachine(j, n.Machine).NICs
			}
			if len(cards) < len(j.Spec.NICs) {
				return errors.New("keep_mac: the source's network cards are not known now (it has not reported in): try again when it is online")
			}
			for i := range nicMACs {
				if nicMACs[i] = cards[i].MAC; nicMACs[i] == "" {
					return fmt.Errorf("keep_mac: the source did not report the MAC address of its card %d", i+1)
				}
			}
		}
		nj.KeepMAC = macs
	}
	uuid := nj.KeepUUID
	if err := flag("keep_uuid", &uuid, "the new VM gets the source's hardware id (BIOS UUID) when the source is shut down at the cutover", "the new VM has a hardware id of its own"); err != nil {
		return err
	}
	if uuid != nj.KeepUUID {
		// Switched off again also where it cannot be had.
		if err := m.uuidCannot(j); err != nil && (uuid || j.VM != nil && j.VM.GivenUUID != "") {
			return fmt.Errorf("keep_uuid: %w", err)
		}
		nj.KeepUUID = uuid
	}
	// The disk type after the cutover (the same choice as action "virtio").
	virtio := j.Params["virtio"] != "off"
	wasVirtio := virtio
	if err := flag("virtio", &virtio, "the new VM starts from a VirtIO disk when its system has the driver", "the new VM stays on an IDE disk after the cutover"); err != nil {
		return err
	}
	// The pause kept until the source is off the network (pausehold.go).
	// What the person sees is what will be done: hcimig's preselection
	// counts as on; a person's answer, either way, is kept as their choice.
	hold := holdPause(j, m.Nodes[j.SourceNode]) || j.Params["pause_hold"] == "on"
	wasHold := hold
	_, holdAsked := in["pause_hold"]
	if err := flag("pause_hold", &hold, "an agent on a Linux system keeps the writes paused after the final copy until the machine is off the network (when it is to be shut down or disconnected)", "the pause of writes ends when the new VM has every disk stored"); err != nil {
		return err
	}
	if hold && !wasHold {
		if n := m.Nodes[j.SourceNode]; n == nil || n.Machine == nil || n.Machine.Platform != "linux" || n.Machine.BootImage {
			return errors.New("pause_hold: only for a Linux machine with the hcimig agent on its own system")
		}
	}
	// Change tracking through a protection domain: a Nutanix VM only.
	pd := nutanixPDMode(j)
	wasPD := pd
	if raw, ok := in["nutanix_pd"]; ok {
		if n := m.Nodes[j.SourceNode]; n == nil || n.Machine == nil || n.Machine.Platform != "nutanix" {
			return errors.New("nutanix_pd: only for a VM read from a Nutanix AHV cluster")
		}
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || (v != "auto" && v != "existing" && v != "off") {
			return errors.New("nutanix_pd: auto, existing or off")
		}
		if v != pd {
			pd = v
			f["nutanix_pd"] = v
			switch v {
			case "auto":
				said = append(said, "changes are tracked through a protection domain hcimig adds on the Nutanix cluster for this VM when it is in none (removed when the migration ends)")
			case "existing":
				said = append(said, "changes are tracked through a protection domain: hcimig's own for a VM in none, else hcimig's local snapshots in the VM's existing domain")
			default:
				said = append(said, "changes are not tracked through a protection domain: every copy compares the whole disk (the one hcimig added is removed by the next copy)")
			}
		}
	}
	prio := copyPriority(j)
	wasPrio := prio
	if raw, ok := in["copy_priority"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || (v != "low" && v != "normal") {
			return errors.New("copy_priority: low or normal")
		}
		if v != prio {
			prio = v
			f["copy_priority"] = v
			own := readBesidePrograms(m.Nodes[j.SourceNode])
			speeds++
			switch {
			case v == "normal" && own:
				said = append(said, "copies run at normal priority on the source, next to its own programs, and do not give way to other traffic on the link to the new VM (an agent older than this setting stays at low priority until it is updated)")
			case v == "normal":
				said = append(said, "copies do not give way to other traffic on the link to the new VM")
			case own:
				said = append(said, "copies run at low priority on the source, below its own programs (the final copy at normal priority), and give way to other traffic on the link to the new VM")
			default:
				said = append(said, "copies give way to other traffic on the link to the new VM")
			}
		}
	}
	// The network of a Windows source shut for the final copy (netshut.go).
	netShut := j.Params["net_shut"]
	if netShut == "" {
		netShut = "auto"
	}
	wasNetShut := netShut
	if raw, ok := in["net_shut"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || (v != "auto" && v != "on" && v != "off") {
			return errors.New("net_shut: auto, on or off")
		}
		src := m.Nodes[j.SourceNode]
		if v == "on" && (!agentInside(src) || src.Machine.Platform != "windows") {
			return errors.New("net_shut: only for a Windows machine with the hcimig agent on its own system")
		}
		if v != netShut {
			netShut = v
			f["net_shut"] = v
			switch v {
			case "on":
				said = append(said, "the source's network is shut for everything but hcimig from before the final copy until the source is off, when it is to be shut down or taken off the network")
			case "off":
				said = append(said, "the source's network stays open during the final copy")
			default:
				said = append(said, "whether the source's network is shut for the final copy is left to hcimig (net_shut auto)")
			}
		}
	}
	// The display adapter after the cutover: it is set at the switch to the
	// system's own disk, so it can be chosen until then.
	display := j.Params["display"]
	wasDisplay := display
	if raw, ok := in["display"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || v != "auto" && v != dest.DisplayCirrus && v != dest.DisplayStd && v != dest.DisplayQXL && v != dest.DisplayVMware {
			return errors.New("display: auto, cirrus, std, qxl or vmware")
		}
		if v == "auto" {
			v = ""
		}
		if v == dest.DisplayCirrus && j.Spec != nil && strings.EqualFold(j.Spec.Firmware, "uefi") {
			return errors.New("display: a UEFI VM does not start its system with the Cirrus adapter on this platform: choose std, qxl or vmware")
		}
		if v != display {
			display = v
			f["display"] = orText(v, "auto")
			said = append(said, "the new VM's display adapter after the cutover: "+orText(v, "chosen by hcimig from the drivers its system has"))
		}
	}
	// The new VM's TPM (tpm.go): what it is made with, so only until it is made.
	tpm := tpmMode(j)
	wasTPM := tpm
	if raw, ok := in["tpm"]; ok {
		var v string
		if err := json.Unmarshal(raw, &v); err != nil || (v != "source" && v != "on" && v != "off") {
			return errors.New("tpm: source, on or off")
		}
		if v != tpm {
			if j.Spec == nil {
				return errors.New("tpm: this machine has no description of its new VM")
			}
			if j.VM != nil {
				return errors.New("tpm: the new VM is already made: turn its TPM on or off on the platform (Sangfor HCI: Enable TPM 2.0, with the VM powered off), or make the new VM again (Change where it goes)")
			}
			if n := m.Nodes[j.SourceNode]; v == "source" && (n == nil || n.Machine == nil) {
				return errors.New("tpm: whether the source has a TPM is not known now (it has not reported in): try again when it is online")
			}
			tpm = v
			f["tpm"] = v
			switch v {
			case "on":
				said = append(said, "the new VM is made with a TPM 2.0")
			case "off":
				said = append(said, "the new VM is made without a TPM")
			default:
				said = append(said, "the new VM gets a TPM 2.0 when the source has a TPM")
			}
		}
	}
	// The size of the new VM: what it is made with, so only until it is made.
	cpus, memMB := 0, int64(0)
	if j.Spec != nil {
		cpus, memMB = j.Spec.CPUs, j.Spec.MemoryMB
	}
	size := func(k string, lo, hi int64, cur int64, what string) (int64, error) {
		raw, ok := in[k]
		if !ok {
			return cur, nil
		}
		var v int64
		if err := json.Unmarshal(raw, &v); err != nil || v < lo || v > hi {
			return 0, fmt.Errorf("%s: a whole number from %d to %d", k, lo, hi)
		}
		if v == cur {
			return cur, nil
		}
		if j.Spec == nil {
			return 0, fmt.Errorf("%s: this machine has no description of its new VM", k)
		}
		if j.VM != nil {
			return 0, fmt.Errorf("%s: the new VM is already made with %s: change it on the platform after the cutover, or make the new VM again (Change where it goes)", k, what)
		}
		return v, nil
	}
	nc, err := size("cpus", 1, 512, int64(cpus), fmt.Sprintf("%d CPU", cpus))
	if err != nil {
		return err
	}
	typed := nc
	if nc != int64(cpus) {
		nc = int64(m.takesCores(j.Destination, int(nc)))
	}
	nm, err := size("memory_mb", 512, 16<<20, memMB, fmt.Sprintf("%d MB of memory", memMB))
	if err != nil {
		return err
	}
	if nm != memMB {
		nm = (nm + 511) / 512 * 512 // as the new VM's description is made: HCI takes multiples of 512 MB
	}
	if int(nc) != cpus {
		f["cpus"] = nc
		if nc != typed {
			said = append(said, fmt.Sprintf("the new VM is made with %d CPU: %s takes only 1 or an even number", nc, platformWord(m.driverName(j))))
		} else {
			said = append(said, fmt.Sprintf("the new VM is made with %d CPU (was %d)", nc, cpus))
		}
	}
	if nm != memMB {
		f["memory_mb"] = nm
		said = append(said, fmt.Sprintf("the new VM is made with %d MB of memory (was %d)", nm, memMB))
	}
	setEmpty := func() {}
	if raw, ok := in["empty_disks"]; ok {
		var l []string
		if err := json.Unmarshal(raw, &l); err != nil {
			return errors.New("empty_disks: a list with names of this machine's disks, [] for none")
		}
		what, apply, err := m.chosenEmpty(j, l)
		if err != nil {
			return err
		}
		if len(what) > 0 {
			f["empty_disks"] = l
			said, setEmpty = append(said, what...), apply
		}
	}
	for k := range in {
		switch k {
		case "times", "first_copy_at", "limit_mbps", "path", "empty_disks", "freeze", "start_destination", "keep_agent", "keep_mac", "keep_uuid", "virtio", "cpus", "memory_mb", "nutanix_pd", "pause_hold", "stop_services", "shadow_set", "tpm", "display", "copy_priority", "net_shut", "no_compress", "pair_wait", "start_by_hand":
		default:
			keys := []string{"times", "first_copy_at", "limit_mbps", "path", "empty_disks", "freeze", "start_destination", "keep_agent", "keep_mac", "keep_uuid", "virtio", "cpus", "memory_mb", "nutanix_pd", "pause_hold", "stop_services", "shadow_set", "tpm", "display", "copy_priority", "net_shut", "no_compress", "pair_wait", "start_by_hand"}
			sort.Strings(keys)
			return fmt.Errorf("settings: %q cannot be changed here (these can: %s)", k, strings.Join(keys, ", "))
		}
	}
	if _, asked := in["pair_wait"]; asked && pairWait {
		m.pairOnAgain(j)
	}
	if len(said) == 0 {
		return nil // as it was
	}
	limited := nj.LimitMbps != j.LimitMbps
	j.LimitMbps, j.Path, j.NoCompress, j.Freeze, j.StartDest, j.KeepAgent, j.KeepMAC, j.KeepUUID = nj.LimitMbps, nj.Path, nj.NoCompress, nj.Freeze, nj.StartDest, nj.KeepAgent, nj.KeepMAC, nj.KeepUUID
	j.FoundOff, j.FirstCopyAt = nj.FoundOff, firstAt
	setEmpty()
	for i, mac := range nicMACs {
		j.Spec.NICs[i].MAC = mac
	}
	if virtio != wasVirtio {
		if virtio {
			delete(j.Params, "virtio")
		} else {
			if err := m.ideKeepRefused(j); err != nil {
				return err
			}
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["virtio"] = "off"
		}
	}
	if stop != wasStop {
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		if stop == "" {
			delete(j.Params, "stop_services")
		} else {
			j.Params["stop_services"] = stop
			m.stopServicesCheck(j) // the source says in the record whether it has services of these names
		}
	}
	for k, on := range map[string][2]bool{"shadow_set": {shadowSet, wasShadowSet}, "pair_wait": {pairWait, wasPairWait}, "start_by_hand": {byHand, wasByHand}} {
		if on[0] == on[1] {
			continue
		}
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		if j.Params[k] = "off"; on[0] {
			delete(j.Params, k)
		}
	}
	if holdAsked && (hold != wasHold || j.Params["pause_hold"] == "") {
		// A person's answer, also one that confirms the preselection: kept
		// as their choice, with who and when.
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		was := j.Params["pause_hold"]
		j.Params["pause_hold"] = map[bool]string{true: "on", false: "off"}[hold]
		if was != j.Params["pause_hold"] {
			now := time.Now().UTC()
			j.PauseHoldBy, j.PauseHoldAt = by, &now
			if hold == wasHold {
				said = append(said, map[bool]string{true: "keeping the writes paused until the source is off the network is confirmed", false: "the writes are not kept paused until the source is off the network"}[hold])
			}
			f["pause_hold_by"] = by
		}
	}
	if pd != wasPD {
		if pd == "auto" {
			delete(j.Params, "nutanix_pd")
		} else {
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["nutanix_pd"] = pd
		}
	}
	if prio != wasPrio {
		if prio == "low" {
			delete(j.Params, "copy_priority")
		} else {
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["copy_priority"] = prio
		}
	}
	if newTimes {
		j.setTimes(times)
	} else {
		j.restIs(limited, prio != wasPrio)
	}
	m.speedAnew()
	if netShut != wasNetShut {
		if netShut == "auto" {
			delete(j.Params, "net_shut")
		} else {
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["net_shut"] = netShut
		}
	}
	if display != wasDisplay {
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		if j.Params["display"] = display; display == "" {
			delete(j.Params, "display")
		}
	}
	if tpm != wasTPM {
		if tpm == "source" {
			delete(j.Params, "tpm")
		} else {
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			j.Params["tpm"] = tpm
		}
		var mach *inventory.Machine
		if n := m.Nodes[j.SourceNode]; n != nil {
			mach = n.Machine
		}
		j.Spec.TPM = tpmFor(j, mach)
	}
	if j.Spec != nil && j.VM == nil {
		j.Spec.CPUs, j.Spec.MemoryMB = int(nc), nm
	}
	when := "from the next copy"
	if j.State == "syncing" {
		switch reaches := m.takesSpeed(j) && !j.final; {
		case reaches && speeds == len(said):
			when = "also for the copy that runs"
		case reaches && speeds > 0:
			when = "from the next copy (the one running goes on as it started, but for its speed)"
		default:
			when = "from the next copy (the one running goes on as it started)"
		}
	}
	j.logStep(trace.Info, "job.option", trace.PhOK, "settings changed, "+when+": "+strings.Join(said, "; "), f)
	m.startsThen(j)
	m.save()
	return nil
}
