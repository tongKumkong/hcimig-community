package hci

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"hcimig/internal/dest"
)

// Room on the HCI for new VMs.
//
// hcimig does not choose the node a new VM runs on: HCI's own placement
// ("Run Location: <Auto>", stored as host=cluster) does, the owner's
// decision. What hcimig checks before creating is that the cluster has
// room: the configured vCPUs and memory its healthy nodes still offer
// (index/host_list, seen on HCI 6.12) and the free space of the datastore.

// looseInt64 is a number HCI sends as a number or as text ("0.44").
type looseInt64 int64

func (n *looseInt64) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(strings.Trim(strings.TrimSpace(string(b)), `"`))
	s = strings.TrimSuffix(s, "%")
	if s == "" || s == "null" {
		*n = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("HCI sent %s where a number was expected", string(b))
	}
	*n = looseInt64(f)
	return nil
}

// hostEntry is one node of index/host_list (only what is used).
type hostEntry struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	IP       string     `json:"ip"`
	Status   looseInt64 `json:"status"`
	Deleting looseInt64 `json:"deleting"`
	ConfCPU  *struct {
		Total looseInt64 `json:"conf_total_vcore"`
		Used  looseInt64 `json:"conf_used_vcore"`
	} `json:"conf_cpu"`
	ConfMem *struct {
		Total looseInt64 `json:"conf_total_byte"`
		Used  looseInt64 `json:"conf_used_byte"`
	} `json:"conf_mem"`
}

// Cluster reads the nodes and what they still offer. An HCI that does not
// answer this call, or answers it differently, gives an error: the caller
// then treats the room as unknown.
func (d *driver) Cluster() (*dest.Cluster, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	var hosts []hostEntry
	if err := c.call("GET", "/vapi/extjs/index/host_list", url.Values{"sort_key": {"name"}, "sort_direct": {"DESC"}}, &hosts); err != nil {
		return nil, fmt.Errorf("listing the HCI nodes: %v", err)
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("HCI listed no nodes")
	}
	cl := &dest.Cluster{Nodes: len(hosts)}
	for _, h := range hosts {
		if h.Status != 1 || h.Deleting != 0 {
			continue // only healthy nodes offer room
		}
		if h.ConfCPU == nil || h.ConfMem == nil {
			return nil, fmt.Errorf("HCI's node list has no configured CPU or memory figures (another HCI version?)")
		}
		cl.Healthy++
		cl.VCPUTotal += int64(h.ConfCPU.Total)
		cl.VCPUUsed += int64(h.ConfCPU.Used)
		cl.MemTotal += int64(h.ConfMem.Total)
		cl.MemUsed += int64(h.ConfMem.Used)
	}
	return cl, nil
}

// FreeSpace is the free space of the datastore new VMs are created on.
func (d *driver) FreeSpace() (string, int64, error) {
	c, err := d.client()
	if err != nil {
		return "", 0, err
	}
	st, err := c.pickStorage(d.p["storage"])
	if err != nil {
		return "", 0, err
	}
	return st.Name, int64(st.Free), nil
}

// RunningNode says which node HCI started the VM on ("" if not running).
func (d *driver) RunningNode(vm *dest.VM) (string, error) {
	c, err := d.client()
	if err != nil {
		return "", err
	}
	var st struct {
		Node string `json:"running_node"`
	}
	if err := c.call("GET", "/vapi/json/cluster/vm/"+vm.ID+"/vm_status", nil, &st); err != nil {
		return "", err
	}
	return st.Node, nil
}
