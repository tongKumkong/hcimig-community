package hci

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// hostList is index/host_list of a 4-node HCI 6.12 with the shapes seen on
// the lab: figures as numbers, loads and rates as text; node 4 is down.
func hostList() []map[string]interface{} {
	var hs []map[string]interface{}
	for i := 1; i <= 4; i++ {
		status := 1
		if i == 4 {
			status = 0
		}
		hs = append(hs, map[string]interface{}{
			"id": fmt.Sprintf("host-%d", i), "name": fmt.Sprintf("node%d", i), "ip": fmt.Sprintf("10.0.0.%d", i), "status": status, "type": "h",
			"master": i == 1, "subhealth": 0, "deleting": 0, "alert": 0,
			"conf_cpu": map[string]interface{}{"enable": 1, "cpu_over_percent": 400, "conf_total_vcore": 128, "conf_used_vcore": 40,
				"conf_base_vcore": 32, "total_cpu_vcore": 32, "conf_used_rate": "31.25"},
			"conf_mem": map[string]interface{}{"conf_total_byte": int64(256) << 30, "conf_used_byte": int64(100) << 30,
				"base_total_byte": int64(256) << 30, "base_used_byte": int64(90) << 30, "conf_used_rate": "39.06", "base_used_rate": "35.1"},
			"cpu_status": map[string]interface{}{"cores": 16, "sockets": 2, "cpu_threads": 32, "mhz": 2400, "usage": "12.5"},
			"cpu_usage":  "0.44", "cpu_load": "0.40", "mem_load": "0.39", "comprehensive_load": "0.41",
		})
	}
	return hs
}

func TestClusterRoomFromTheNodeList(t *testing.T) {
	f, u := newProbeFake(t)
	f.hosts = hostList()
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1"}, c: c}
	cl, err := d.Cluster()
	if err != nil {
		t.Fatal(err)
	}
	want := dest.Cluster{Nodes: 4, Healthy: 3, VCPUTotal: 3 * 128, VCPUUsed: 3 * 40, MemTotal: 3 * 256 << 30, MemUsed: 3 * 100 << 30, NodeCPU: dest.NodeCPU{Sockets: 2, Cores: 8}}
	if *cl != want {
		t.Fatalf("got %+v, want %+v", *cl, want)
	}
	name, free, err := d.FreeSpace()
	if err != nil || name != "DS1" || free != 500<<30 {
		t.Fatalf("free space: %s %d %v", name, free, err)
	}
	// Another version without the call: an error, so the room is unknown.
	f.hosts = nil
	if _, err := d.Cluster(); err == nil {
		t.Fatal("an HCI without the node list must say the room is unknown")
	}
	// Shaped differently: no configured figures.
	f.hosts = []map[string]interface{}{{"id": "host-1", "status": "1"}}
	if _, err := d.Cluster(); err == nil {
		t.Fatal("a node list without figures must say the room is unknown")
	}
}

// HCI 6.12 says "cores" of the whole node for one node and of one processor for
// others of the same cluster; the threads tell which it is.
func TestProcessorsOfANode(t *testing.T) {
	for _, c := range []struct {
		sockets, cores, threads, vcores int
		want                            dest.NodeCPU
	}{
		{2, 16, 32, 32, dest.NodeCPU{Sockets: 2, Cores: 8}},                                                                            // two of 8: the whole node
		{2, 10, 40, 40, dest.NodeCPU{Sockets: 2, Cores: 10}},                                                                           // two of 10: one processor
		{2, 10, 20, 40, dest.NodeCPU{Sockets: 2, Cores: 10}},                                                                           // the threads of one, too
		{2, 20, 40, 40, dest.NodeCPU{Sockets: 2, Cores: 10}},                                                                           // both are possible: the smaller
		{2, 16, 16, 16, dest.NodeCPU{Sockets: 2, Cores: 8}},                                                                            // without hyper-threading
		{1, 16, 32, 32, dest.NodeCPU{Sockets: 1, Cores: 16}},                                                                           //
		{4, 24, 192, 0, dest.NodeCPU{Sockets: 4, Cores: 24}},                                                                           //
		{2, 10, 40, 160, dest.NodeCPU{Sockets: 2, Cores: 10}},                                                                          // the other figure is of something else
		{2, 16, 0, 32, dest.NodeCPU{Sockets: 2, Cores: 8}},                                                                             // only the other figure
		{2, 16, 0, 0, dest.NodeCPU{}},                                                                                                  // nothing tells which
		{2, 4, 40, 40, dest.NodeCPU{}}, {2, 64, 32, 32, dest.NodeCPU{}}, {0, 16, 32, 32, dest.NodeCPU{}}, {4, 2, 4, 4, dest.NodeCPU{}}, // no sense
	} {
		var h hostEntry
		body := fmt.Sprintf(`{"conf_cpu": {"total_cpu_vcore": %d}, "cpu_status": {"cores": %d, "sockets": "%d", "cpu_threads": "%d"}}`, c.vcores, c.cores, c.sockets, c.threads)
		if err := json.Unmarshal([]byte(body), &h); err != nil {
			t.Fatal(err)
		}
		if got := h.nodeCPU(); got != c.want {
			t.Errorf("%s: %+v, want %+v", body, got, c.want)
		}
	}
}

// The VM is created with Run Location <Auto> (host=cluster), and the node
// HCI chose is read back.
func TestCreatedWithAutoPlacement(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var form map[string]string
	f.onCreate = func(fm map[string]string) { form = fm }
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	st, _ := c.pickStorage("DS1")
	nw, err := c.pickNetwork("DefaultEdge")
	if err != nil {
		t.Fatal(err)
	}
	vm, err := d.createVM(c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, &dest.VMSpec{Name: "a", CPUs: 1, MemoryMB: 512, Firmware: "bios", DiskBus: "virtio", DiskMB: []int64{1024}})
	if err != nil {
		t.Fatal(err)
	}
	if form["host"] != "cluster" {
		t.Fatalf("host sent: %q", form["host"])
	}
	if n, err := d.RunningNode(vm); err != nil || n != "host-2" {
		t.Fatalf("running node %q %v", n, err)
	}
}

// A job's own networks: one per card, the destination's network for the
// cards that have none; without a destination network every card needs one.
func TestNetworksPerCard(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	var form map[string]string
	f.onCreate = func(fm map[string]string) { form = fm }
	dest.SetSiteImage(func() (*dest.Image, error) { return &dest.Image{Name: "hcimig-site-0.iso"}, nil })
	t.Cleanup(func() { dest.SetSiteImage(nil) })
	spec := &dest.VMSpec{Name: "a", CPUs: 1, MemoryMB: 512, Firmware: "bios", DiskBus: "virtio", DiskMB: []int64{1024},
		NICs: []dest.NICSpec{{Connect: true}, {Connect: true}}}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge", "networks": "\ncopy-net"}, c: c}
	_, p, err := d.plan(spec, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.net == nil || len(p.cards) != 2 || p.cards[0] != nil || p.cards[1] == nil || p.cards[1].kind != "dvs" {
		t.Fatalf("plan: %+v", p)
	}
	if _, err := d.createVM(c, p, spec); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(form["net0"], "peer_device_type=evs") || !strings.Contains(form["net1"], "peer_device_type=dvs") {
		t.Fatalf("cards: %q / %q", form["net0"], form["net1"])
	}
	d = &driver{p: map[string]string{"storage": "DS1", "networks": "copy-net"}, c: c}
	if _, _, err := d.plan(spec, false); err == nil || !strings.Contains(err.Error(), "virtual switch") {
		t.Fatalf("a card without a network and no destination network: %v", err)
	}
	spec.NICs = spec.NICs[:1]
	if _, p, err := d.plan(spec, false); err != nil || p.net != nil || p.cards[0] == nil {
		t.Fatalf("every card has its own: %+v %v", p, err)
	}
}
