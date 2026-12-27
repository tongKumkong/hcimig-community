package hci

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"hcimig/internal/askonce"
	"hcimig/internal/dest"
	"hcimig/internal/trace"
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
		Real  looseInt64 `json:"total_cpu_vcore"` // before more are given out than there are
	} `json:"conf_cpu"`
	ConfMem *struct {
		Total looseInt64 `json:"conf_total_byte"`
		Used  looseInt64 `json:"conf_used_byte"`
	} `json:"conf_mem"`
	CPU struct {
		Cores   looseInt64 `json:"cores"`
		Sockets looseInt64 `json:"sockets"`
		Threads looseInt64 `json:"cpu_threads"`
	} `json:"cpu_status"`
}

// nodeCPU: the node's processors. HCI's "cores" are those of the whole node (16
// beside 2 sockets and 32 threads, HCI 6.12) or of one processor (a node with two
// of 10 cores, in the same version; the lab, 2026-12-25). A core has one or two
// threads, which tells the two apart; where both are possible it is the whole
// node. HCI says the threads in two places: when these disagree, the larger
// processor counts, which splits a VM less. Not known when nothing fits.
func (h hostEntry) nodeCPU() (n dest.NodeCPU) {
	sockets, cores := int(h.CPU.Sockets), int(h.CPU.Cores)
	threads := []looseInt64{h.CPU.Threads}
	if h.ConfCPU != nil {
		threads = append(threads, h.ConfCPU.Real)
	}
	for _, t := range threads {
		fits := func(cores int) bool { return int(t) == cores || int(t) == 2*cores }
		each := 0
		switch {
		case sockets < 1 || cores < 1:
		case fits(cores) && cores%sockets == 0:
			each = cores / sockets
		case fits(cores * sockets):
			each = cores
		}
		if each > n.Cores {
			n = dest.NodeCPU{Sockets: sockets, Cores: each}
		}
	}
	return n
}

// Cluster reads the nodes and what they still offer. An HCI that does not
// answer this call, or answers it differently, gives an error: the caller
// then treats the room as unknown.
func (d *driver) Cluster() (*dest.Cluster, error) {
	c, err := d.client()
	if err != nil {
		return nil, err
	}
	return c.sharing(askonce.Room).cluster()
}

func (c *Client) cluster() (*dest.Cluster, error) {
	cl, _, err := c.nodes()
	return cl, err
}

// nodes is cluster with HCI's own words on the processors of its nodes.
func (c *Client) nodes() (*dest.Cluster, string, error) {
	var hosts []hostEntry
	if err := c.call("GET", pathNodes, url.Values{"sort_key": {"name"}, "sort_direct": {"DESC"}}, &hosts); err != nil {
		return nil, "", fmt.Errorf("listing the HCI nodes: %v", err)
	}
	if len(hosts) == 0 {
		return nil, "", fmt.Errorf("HCI listed no nodes")
	}
	cl := &dest.Cluster{Nodes: len(hosts)}
	known := true
	var kinds []string
	many := map[string]int{}
	for _, h := range hosts {
		if h.Status != 1 || h.Deleting != 0 {
			continue // only healthy nodes offer room
		}
		if h.ConfCPU == nil || h.ConfMem == nil {
			return nil, "", fmt.Errorf("HCI's node list has no configured CPU or memory figures (another HCI version?)")
		}
		cl.Healthy++
		cl.VCPUTotal += int64(h.ConfCPU.Total)
		cl.VCPUUsed += int64(h.ConfCPU.Used)
		cl.MemTotal += int64(h.ConfMem.Total)
		cl.MemUsed += int64(h.ConfMem.Used)
		kind := fmt.Sprintf("sockets %d, cores %d, cpu_threads %d, total_cpu_vcore %d", h.CPU.Sockets, h.CPU.Cores, h.CPU.Threads, h.ConfCPU.Real)
		if many[kind]++; many[kind] == 1 {
			kinds = append(kinds, kind)
		}
		n := h.nodeCPU()
		known = known && n != dest.NodeCPU{}
		cl.NodeCPU = cl.NodeCPU.Least(n)
	}
	if !known {
		cl.NodeCPU = dest.NodeCPU{}
	}
	for i, k := range kinds {
		kinds[i] = fmt.Sprintf("%d x (%s)", many[k], k)
	}
	return cl, strings.Join(kinds, ", "), nil
}

// processors decides the cores of a new VM while it copies, and as how many
// processors they are shown. What HCI does not say about its nodes changes
// nothing: the source's number of cores, as one processor.
func (c *Client) processors(spec *dest.VMSpec) (cores, sockets int) {
	cores = dest.CopyCores(spec)
	more := dest.MoreCopyCores(spec)
	if cores == 1 && more == 1 {
		return cores, 1
	}
	cl, said, err := c.once().nodes()
	if err != nil {
		return cores, 1
	}
	means := "they do not tell the cores of one processor, so the VM gets one"
	if n := cl.NodeCPU; n.Cores > 0 {
		means = fmt.Sprintf("the smallest has %d with %d cores each", n.Sockets, n.Cores)
	}
	c.tr.Event(trace.Debug, "provision.create", fmt.Sprintf("the nodes' processors as HCI says them: %s; %s", said, means),
		trace.F{"nodes": said, "node_sockets": cl.NodeCPU.Sockets, "node_cores": cl.NodeCPU.Cores})
	// More than the source has only while the cluster has given out less
	// than half of the vCPUs it offers: they are there for its VMs.
	if more > cores && 2*(cl.VCPUUsed+int64(more)) <= cl.VCPUTotal {
		cores = more
	}
	return cores, cl.SocketsFor(cores, spec.OS)
}

// FreeSpace is the free space of the datastore new VMs are created on.
func (d *driver) FreeSpace() (string, int64, error) {
	c, err := d.client()
	if err != nil {
		return "", 0, err
	}
	st, err := c.sharing(askonce.Room).pickStorage(d.p["storage"])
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
	if _, node := c.power(vm.ID); node != "" {
		return node, nil // HCI said it with the start
	}
	var st struct {
		Node string `json:"running_node"`
	}
	if err := c.call("GET", "/vapi/json/cluster/vm/"+vm.ID+"/vm_status", nil, &st); err != nil {
		return "", err
	}
	return st.Node, nil
}
