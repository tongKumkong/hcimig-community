package hci

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// oddCores: what HCI refuses in an order with cores in it, 3 cores as well as two
// processors with 5 each (the lab, 2026-12-27).
func oddCores(form url.Values) bool {
	n, _ := strconv.Atoi(form.Get("cores"))
	return dest.EvenCores(n) != n
}

// The new VM copies with more cores where the cluster has them to spare and
// has its system's own number at the switch, in the edit that is made anyway;
// cores that do not fit into one processor of a node are shown as two.
func TestCoresOfTheNewVM(t *testing.T) {
	quick(t)
	const deb = "Debian GNU/Linux 12"
	for _, c := range []struct {
		name, os, fw  string
		cpus          int
		memMB         int64
		full          bool   // the cluster has given out half of its vCPUs
		refuse        string // HCI refuses this number of cores
		byHand        string // cores a person sets on HCI while it copies
		copies, final string // sockets x cores
	}{
		{"a small VM", deb, "bios", 1, 4096, false, "", "", "1x4", "1x1"},
		{"little memory", deb, "uefi", 1, 2048, false, "", "", "1x2", "1x1"},
		{"a cluster without spare", deb, "bios", 2, 8192, true, "", "", "1x2", "1x2"},
		{"HCI refuses more cores", deb, "bios", 2, 8192, false, "4", "", "1x2", "1x2"},
		{"changed by hand", deb, "bios", 2, 8192, false, "", "6", "1x4", "1x6"},
		{"as large as a processor", deb, "bios", 8, 8192, false, "", "", "1x8", "1x8"},
		{"larger than a processor", deb, "bios", 12, 65536, false, "", "", "2x6", "2x6"},
		{"larger, and Windows that uses one", "Microsoft Windows 10 Home", "bios", 12, 65536, false, "", "", "1x12", "1x12"},
		{"larger than the node", deb, "bios", 24, 65536, false, "", "", "2x12", "2x12"},
		// Three nodes with two processors of 10 cores and one with two of 8 (the lab,
		// 2026-12-25).
		{"mixed nodes, 12", deb, "bios", 12, 65536, false, "", "", "2x6", "2x6"},
		{"mixed nodes, 10", deb, "bios", 10, 65536, false, "", "", "1x10", "1x10"},
		{"an odd number", deb, "bios", 3, 8192, false, "", "", "1x4", "1x4"},
		{"an odd number and little memory", deb, "bios", 1, 3072, false, "", "", "1x2", "1x1"},
		{"an odd number, no spare", deb, "uefi", 5, 8192, true, "", "", "1x6", "1x6"},
		{"mixed nodes, 8", deb, "bios", 8, 65536, false, "", "", "1x8", "1x8"},
	} {
		s := newLostSite(t, "")
		s.f.hosts, s.f.refuseCores = hostList(), c.refuse
		for i, h := range s.f.hosts {
			if strings.HasPrefix(c.name, "mixed") {
				h["status"] = 1
				if i > 0 {
					h["cpu_status"] = map[string]interface{}{"cores": 10, "sockets": 2, "cpu_threads": 40}
				}
			}
			if c.full {
				h["conf_cpu"].(map[string]interface{})["conf_used_vcore"] = 64
			}
		}
		spec := lostSpec(c.os)
		spec.CPUs, spec.MemoryMB, spec.Firmware = c.cpus, c.memMB, c.fw
		st, _ := s.c.pickStorage("DS1")
		nw, _ := s.c.pickNetwork("DefaultEdge")
		vm, err := s.d.createVM(s.c, &plan{st: st, net: nw, iso: "none,media=cdrom"}, spec)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		shape := func() string {
			cores, sockets := coresOf(Config(s.f.vms[vm.ID]))
			return fmt.Sprintf("%dx%d", sockets, cores)
		}
		if got := shape(); got != c.copies || len(s.f.vms) != 1 || fmt.Sprintf("%dx%d", vm.Sockets, vm.Cores) != c.copies {
			t.Errorf("%s: copies with %s, want %s (%+v, %d VMs)", c.name, got, c.copies, vm, len(s.f.vms))
		}
		if c.byHand != "" {
			s.f.vms[vm.ID]["cores"] = c.byHand
		}
		o := dest.BootOptions{OS: c.os, Virtio: true}
		if dest.OtherCores(vm, spec) {
			o.CPUs = spec.CPUs // as the manager does
		}
		s.f.edits = nil
		for i := 0; i < 2; i++ { // a second switch, as after a cutover that was given up, changes nothing
			if err := s.d.BootDisk(vm, o); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if got := shape(); got != c.final {
				t.Errorf("%s: %s after the switch, want %s", c.name, got, c.final)
			}
		}
		if len(s.f.edits) != 2 {
			t.Errorf("%s: %d edits for two switches", c.name, len(s.f.edits))
		}
	}
}
