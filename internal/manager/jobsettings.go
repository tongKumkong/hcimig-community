package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"hcimig/internal/trace"
)

// A machine's settings after its set-up (action "settings", arg a JSON
// object with only what changes):
//
//	limit_mbps         the speed limit of its copies, 0 = none
//	path               auto | direct | relay
//	freeze             pause writes on the source for the final copy
//	start_destination  start the new VM at the end of the cutover
//	keep_agent         leave the agent on the source and the new VM
//	keep_mac           the new VM gets the source's MAC addresses
//	virtio             the new VM starts from a VirtIO disk when its system
//	                   has the driver (false: it stays on an IDE disk)
//	cpus, memory_mb    the size the new VM is made with (until it is made)
//	nutanix_pd         a Nutanix VM: auto | existing | off, how changes are
//	                   tracked through a protection domain (job param
//	                   nutanix_pd, absent = auto)
//
// All of them are read when a copy or the cutover starts, so a change
// holds from the next copy. None can change once the cutover has started.
// Nothing here touches the source or the new VM now: it is what hcimig will
// do (nutanix_pd decides whether the next copy adds a protection domain on
// the source cluster, or snapshots in the VM's own, or removes hcimig's).

// setSettings applies arg to the job. m.mu held.
func (m *Manager) setSettings(j *Job, arg string) error {
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(arg), &in); err != nil || len(in) == 0 {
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
	if raw, ok := in["limit_mbps"]; ok {
		var v int
		if err := json.Unmarshal(raw, &v); err != nil || v < 0 || v > 100000 {
			return errors.New("limit_mbps: a whole number of Mbit/s, 0 for no limit")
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
	if raw, ok := in["path"]; ok {
		var v string
		json.Unmarshal(raw, &v)
		if v != "auto" && v != "direct" && v != "relay" {
			return errors.New("path: auto, direct or relay")
		}
		if v != nj.Path {
			nj.Path = v
			f["path"] = v
			said = append(said, "data path "+v)
		}
	}
	if err := flag("freeze", &nj.Freeze, "writes are paused on the source during the final copy", "writes are not paused during the final copy"); err != nil {
		return err
	}
	if err := flag("start_destination", &nj.StartDest, "the new VM is started at the end of the cutover", "the new VM is left off at the end of the cutover"); err != nil {
		return err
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
		// The addresses are in the new VM's description. A VM a person made
		// by hand has the cards it was made with.
		if d := m.Dests[j.Destination]; j.VM != nil && (d == nil || d.Driver == "manual") {
			return errors.New("keep_mac: the new VM was made by hand with its cards: set their MAC addresses on the platform")
		}
		if j.Spec == nil {
			return errors.New("keep_mac: this machine has no description of its new VM")
		}
		nicMACs = make([]string, len(j.Spec.NICs))
		if macs {
			n := m.Nodes[j.SourceNode]
			if n == nil || n.Machine == nil || len(n.Machine.NICs) < len(j.Spec.NICs) {
				return errors.New("keep_mac: the source's network cards are not known now (it has not reported in): try again when it is online")
			}
			for i := range nicMACs {
				if nicMACs[i] = n.Machine.NICs[i].MAC; nicMACs[i] == "" {
					return fmt.Errorf("keep_mac: the source did not report the MAC address of its card %d", i+1)
				}
			}
		}
		nj.KeepMAC = macs
	}
	// The disk type after the cutover (the same choice as action "virtio").
	virtio := j.Params["virtio"] != "off"
	wasVirtio := virtio
	if err := flag("virtio", &virtio, "the new VM starts from a VirtIO disk when its system has the driver", "the new VM stays on an IDE disk after the cutover"); err != nil {
		return err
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
	nm, err := size("memory_mb", 512, 16<<20, memMB, fmt.Sprintf("%d MB of memory", memMB))
	if err != nil {
		return err
	}
	if nm != memMB {
		nm = (nm + 511) / 512 * 512 // as the new VM's description is made: HCI takes multiples of 512 MB
	}
	if int(nc) != cpus {
		f["cpus"] = nc
		said = append(said, fmt.Sprintf("the new VM is made with %d CPU (the source has %d)", nc, cpus))
	}
	if nm != memMB {
		f["memory_mb"] = nm
		said = append(said, fmt.Sprintf("the new VM is made with %d MB of memory (was %d)", nm, memMB))
	}
	for k := range in {
		switch k {
		case "limit_mbps", "path", "freeze", "start_destination", "keep_agent", "keep_mac", "virtio", "cpus", "memory_mb", "nutanix_pd":
		default:
			keys := []string{"limit_mbps", "path", "freeze", "start_destination", "keep_agent", "keep_mac", "virtio", "cpus", "memory_mb", "nutanix_pd"}
			sort.Strings(keys)
			return fmt.Errorf("settings: %q cannot be changed here (these can: %s)", k, strings.Join(keys, ", "))
		}
	}
	if len(said) == 0 {
		return nil // as it was
	}
	j.LimitMbps, j.Path, j.Freeze, j.StartDest, j.KeepAgent, j.KeepMAC = nj.LimitMbps, nj.Path, nj.Freeze, nj.StartDest, nj.KeepAgent, nj.KeepMAC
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
	if j.Spec != nil && j.VM == nil {
		j.Spec.CPUs, j.Spec.MemoryMB = int(nc), nm
	}
	when := "from the next copy"
	if j.State == "syncing" {
		when = "from the next copy (the one running goes on as it started)"
	}
	j.logStep(trace.Info, "job.option", trace.PhOK, "settings changed, "+when+": "+strings.Join(said, "; "), f)
	m.save()
	return nil
}
