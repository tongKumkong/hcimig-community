package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

func hwTree(t *testing.T, flags, vendor, model, xen string) string {
	t.Helper()
	root := t.TempDir()
	w := func(p, s string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if flags != "-" {
		w("proc/cpuinfo", "processor\t: 0\nmodel name\t: x\nflags\t\t: "+flags+"\n\nprocessor\t: 1\nflags\t\t: "+flags+"\n")
	}
	if vendor != "" {
		w("sys/class/dmi/id/sys_vendor", vendor+"\n")
	}
	if model != "" {
		w("sys/class/dmi/id/product_name", model+"\n")
	}
	if xen != "" {
		w("sys/hypervisor/type", xen+"\n")
	}
	return root
}

// A physical server is told from a VM by the processor's hypervisor flag,
// never by a name alone; the names are for the text.
func TestReadHardware(t *testing.T) {
	for _, c := range []struct {
		name, flags, vendor, model, xen string
		physical                        bool
		hyp, text                       string
	}{
		{"a Dell server", "fpu vme sse2 vmx", "Dell Inc.", "PowerEdge R740", "", true, "", "a physical machine (Dell Inc. PowerEdge R740)"},
		{"a white box with placeholder names", "fpu sse2", "To Be Filled By O.E.M.", "System Product Name", "", true, "", "a physical machine"},
		{"a KVM guest (Sangfor HCI shows itself so)", "fpu sse2 hypervisor lahf_lm", "Sangfor", "HCI", "", false, "Sangfor HCI", "a VM (Sangfor HCI)"},
		{"a VMware guest", "fpu hypervisor", "VMware, Inc.", "VMware Virtual Platform", "", false, "VMware", "a VM (VMware)"},
		{"a Hyper-V guest", "fpu hypervisor", "Microsoft Corporation", "Virtual Machine", "", false, "Hyper-V", "a VM (Hyper-V)"},
		{"a Xen guest", "fpu hypervisor", "Xen", "HVM domU", "xen", false, "Xen", "a VM (Xen)"},
		{"a VM that names itself like a server", "fpu hypervisor", "Dell Inc.", "PowerEdge R740", "", false, "", "a VM (Dell Inc. PowerEdge R740)"},
		{"a VM whose hypervisor hides the flag", "fpu sse2 vmx", "VMware, Inc.", "VMware Virtual Platform", "", false, "VMware", "a VM (VMware)"},
		{"a KVM guest with the flag hidden", "fpu sse2", "QEMU", "Standard PC (Q35 + ICH9, 2009)", "", false, "KVM", "a VM (KVM)"},
		{"a word that only contains the flag's name", "fpu nohypervisorx", "HPE", "ProLiant DL380 Gen10", "", true, "", "a physical machine (HPE ProLiant DL380 Gen10)"},
	} {
		h := ReadHardware(hwTree(t, c.flags, c.vendor, c.model, c.xen))
		if h == nil || h.Physical != c.physical || h.Hypervisor != c.hyp || h.Text() != c.text {
			t.Errorf("%s: %+v, text %q; want physical=%v hypervisor=%q text %q", c.name, h, h.Text(), c.physical, c.hyp, c.text)
		}
	}
	if h := ReadHardware(hwTree(t, "-", "Dell Inc.", "PowerEdge", "")); h != nil {
		t.Errorf("without the processor's flags nothing may be claimed: %+v", h)
	}
	var none *Hardware
	if none.Text() != "" {
		t.Error("no hardware record must give no text")
	}
}
