package hci

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"hcimig/internal/dest"
)

// The CPU model of a new VM.
//
// HCI takes any model name when a VM is created and refuses the VM when it
// starts on a node that does not have that model. Which models a cluster's
// nodes run is the cluster's own business (Intel generations, AMD, Hygon,
// ...), so the model is asked for, never assumed:
//
//	GET /vapi/extjs/cluster/get_system_config   data.vcpu_type
//	    the cluster's setting "vCPU type": what HCI's own console gives a
//	    new VM (seen on HCI 6.12.0: "Haswell-noTSX" on Broadwell nodes)
//	GET /vapi/json/cluster/vcpu_type_list       data.all_vcpu[].vcpu,
//	    data.supported_vcpu: the models every node of the cluster runs
//
// Both are what the console calls when its "new VM" form opens.

// fallbackCPU is used only when HCI answers neither call (another
// version): the model every VM got before the cluster was asked.
const fallbackCPU = "Haswell-noTSX"

type cpuChoice struct {
	Model     string   // what a new VM gets
	From      string   // "destination" | "cluster" | "newer" | "nodes" | "fallback"
	Cluster   string   // the cluster's own setting ("" = not told)
	Supported []string // models every node runs (nil = not told)
	Err       error    // why HCI did not tell (From is then "fallback", or "destination")
}

// why says in words where the model comes from.
func (cc cpuChoice) why() string {
	switch cc.From {
	case "destination":
		return "set in the destination"
	case "cluster":
		return "the cluster's own setting for new VMs"
	case "newer":
		return fmt.Sprintf("chosen instead of the cluster's own setting for new VMs, %s, which has no %s: current systems need it, and every node of the cluster runs this model", cc.Cluster, dest.CPULevelText(dest.CPULevel(cc.Cluster)+1))
	case "nodes":
		return "the newest model every node of the cluster runs (the cluster's own setting was not told)"
	}
	return "HCI did not say which models its nodes run; the model used before the cluster was asked"
}

// ok: false when the nodes are known not to run the model.
func (cc cpuChoice) ok() bool {
	if len(cc.Supported) == 0 {
		return true
	}
	for _, s := range cc.Supported {
		if strings.EqualFold(s, cc.Model) {
			return true
		}
	}
	return false
}

// lacks: the model is known not to have what a system of that level needs.
func (cc cpuChoice) lacks(level int) bool {
	l := dest.CPULevel(cc.Model)
	return l > 0 && l < level
}

type clusterCPU struct {
	mu        sync.Mutex
	at        time.Time
	def       string
	all       []string
	supported []string
	err       error
}

// clusterCPUs asks HCI for the cluster's vCPU setting and the models its
// nodes run; the answer is kept for ten minutes (a round of many VMs asks
// once). An HCI that knows neither call gives an error.
func (c *Client) clusterCPUs() (def string, all, supported []string, err error) {
	cc := c.cpus
	if cc == nil {
		cc = &clusterCPU{} // a client made by hand (tests): not kept
	}
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if !cc.at.IsZero() && time.Since(cc.at) < 10*time.Minute {
		return cc.def, cc.all, cc.supported, cc.err
	}
	var sys struct {
		VCPUType string `json:"vcpu_type"`
	}
	e1 := c.call("GET", "/vapi/extjs/cluster/get_system_config", nil, &sys)
	var list struct {
		All []struct {
			VCPU string `json:"vcpu"`
		} `json:"all_vcpu"`
		Supported []string `json:"supported_vcpu"`
	}
	e2 := c.call("GET", "/vapi/json/cluster/vcpu_type_list", nil, &list)
	cc.def, cc.all, cc.supported, cc.err = strings.TrimSpace(sys.VCPUType), nil, list.Supported, nil
	for _, a := range list.All {
		cc.all = append(cc.all, a.VCPU)
	}
	if cc.def == "" && len(cc.supported) == 0 {
		switch {
		case e1 != nil:
			cc.err = e1
		case e2 != nil:
			cc.err = e2
		default:
			cc.err = fmt.Errorf("HCI's answers name no vCPU type")
		}
	}
	if !silent(cc.err) {
		cc.at = time.Now()
	}
	return cc.def, cc.all, cc.supported, cc.err
}

// newer is a model every node runs that has at least level: HCI's own
// default of today when it is among them, else the newest. When none has it,
// the best one above the level at hand; "" when there is none either.
func newer(all, supported []string, level, above int) string {
	runs := map[string]bool{}
	for _, s := range supported {
		runs[s] = true
	}
	order := supported
	if len(all) > 0 {
		order = nil // HCI lists all models oldest first
		for _, m := range all {
			if runs[m] {
				order = append(order, m)
			}
		}
	}
	if runs[fallbackCPU] && dest.CPULevel(fallbackCPU) >= level {
		return fallbackCPU
	}
	best := ""
	for _, m := range order {
		if l := dest.CPULevel(m); l >= level {
			best, above = m, level
		} else if l > above {
			best, above = m, l
		}
	}
	return best
}

// currentLevel: the level below which a cluster's setting is not taken for
// any new VM when its nodes run a newer model. The defaults of older HCI
// versions (core2duo, phenom) are below it, stay after an upgrade, and
// current Windows and Linux systems do not start on them.
const currentLevel = 2

// cpuFor chooses the CPU model of a new VM: the destination's own setting
// when it has one (an operator's decision), else the cluster's setting,
// unless that is below what the VM's system needs (need, an x86-64 level)
// while every node runs a newer one; else the newest model every node runs,
// else the fallback. Every model it chooses runs on every node, so that the
// VM can move between them.
func (c *Client) cpuFor(set string, need int) cpuChoice {
	def, all, supported, err := c.clusterCPUs()
	cc := cpuChoice{Cluster: def, Supported: supported, Err: err}
	switch {
	case strings.TrimSpace(set) != "":
		cc.Model, cc.From = strings.TrimSpace(set), "destination"
	case def != "":
		cc.Model, cc.From = def, "cluster"
		if need < currentLevel {
			need = currentLevel
		}
		if l := dest.CPULevel(def); l > 0 && l < need {
			if m := newer(all, supported, need, l); m != "" {
				cc.Model, cc.From = m, "newer"
			}
		}
	case len(supported) > 0:
		cc.Model, cc.From = supported[len(supported)-1], "nodes"
		// HCI lists the models oldest first: the last one every node runs.
		for i := len(all) - 1; i >= 0; i-- {
			found := false
			for _, s := range supported {
				found = found || s == all[i]
			}
			if found {
				cc.Model = all[i]
				break
			}
		}
	default:
		cc.Model, cc.From = fallbackCPU, "fallback"
	}
	return cc
}
