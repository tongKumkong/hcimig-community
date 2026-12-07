package hci

import (
	"fmt"
	"strings"
	"sync"
	"time"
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
	From      string   // "destination" | "cluster" | "nodes" | "fallback"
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
	cc.at = time.Now()
	return cc.def, cc.all, cc.supported, cc.err
}

// cpuFor chooses the CPU model of a new VM: the destination's own setting
// when it has one (an operator's decision), else the cluster's setting,
// else the newest model every node runs, else the fallback.
func (c *Client) cpuFor(set string) cpuChoice {
	def, all, supported, err := c.clusterCPUs()
	cc := cpuChoice{Cluster: def, Supported: supported, Err: err}
	switch {
	case strings.TrimSpace(set) != "":
		cc.Model, cc.From = strings.TrimSpace(set), "destination"
	case def != "":
		cc.Model, cc.From = def, "cluster"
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
