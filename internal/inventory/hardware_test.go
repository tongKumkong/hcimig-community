package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

// The machine's identity rests on its hardware UUID, never on a name.
func TestReadMachineID(t *testing.T) {
	tree := func(uuid, mid string) string {
		root := t.TempDir()
		if uuid != "" {
			os.MkdirAll(filepath.Join(root, "sys/class/dmi/id"), 0o755)
			os.WriteFile(filepath.Join(root, "sys/class/dmi/id/product_uuid"), []byte(uuid+"\n"), 0o600)
		}
		if mid != "" {
			os.MkdirAll(filepath.Join(root, "etc"), 0o755)
			os.WriteFile(filepath.Join(root, "etc/machine-id"), []byte(mid+"\n"), 0o644)
		}
		return root
	}
	for _, c := range []struct{ uuid, mid, want string }{
		{"4C4C4544-0042-3510-8050-B4C04F4D4A32", "0123456789abcdef0123456789abcdef", "dmi=4c4c4544-0042-3510-8050-b4c04f4d4a32;mid=0123456789abcdef0123456789abcdef"},
		{"4c4c4544-0042-3510-8050-b4c04f4d4a32", "", "dmi=4c4c4544-0042-3510-8050-b4c04f4d4a32"},
		{"", "0123456789abcdef0123456789abcdef", ""},                                     // no hardware UUID: no identity
		{"00000000-0000-0000-0000-000000000000", "0123456789abcdef0123456789abcdef", ""}, // a placeholder
		{"FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF", "", ""},
	} {
		if got := ReadMachineID(tree(c.uuid, c.mid)); got != c.want {
			t.Errorf("uuid %q mid %q: %q, want %q", c.uuid, c.mid, got, c.want)
		}
	}
}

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

// What a processor offers is read off its flags, not off its name.
func TestCPULevelOfAProcessor(t *testing.T) {
	v1 := "fpu lm sse sse2 nx cx16 ssse3 hypervisor" // core2duo
	v2 := v1 + " sse4_1 sse4_2 popcnt lahf_lm aes"
	v3 := v2 + " avx avx2 bmi1 bmi2 f16c fma abm movbe xsave"
	for flags, want := range map[string]int{"fpu sse2": 0, v1: 1, v2: 2, v2 + " avx xsave": 2, v3: 3, v3 + " avx512f avx512bw avx512cd avx512dq avx512vl": 4} {
		h := ReadHardware(hwTree(t, flags, "", "", ""))
		if h == nil || h.CPULevel != want {
			t.Errorf("%s: %+v, want level %d", flags, h, want)
		}
	}
}
