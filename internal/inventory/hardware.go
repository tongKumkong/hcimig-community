package inventory

import (
	"os"
	"path/filepath"
	"strings"
)

// Hardware says what kind of machine a system runs on, as far as the
// system itself can tell: a physical server, or a VM of some platform. The
// manager uses it for a destination: a physical server never gets a
// platform's tools, and the copied system is left as it is there unless
// the migration says otherwise.
type Hardware struct {
	// Physical: the processor does not say that a hypervisor runs it, and
	// the firmware does not name a virtual platform.
	Physical bool `json:"physical"`
	// Hypervisor: what runs the VM, when it has a known name ("KVM",
	// "VMware", "Hyper-V", "Xen", ...). Empty for a physical machine and
	// for a hypervisor that does not say its name.
	Hypervisor string `json:"hypervisor,omitempty"`
	// Vendor, Model: what the machine's firmware calls it (DMI).
	Vendor string `json:"vendor,omitempty"`
	Model  string `json:"model,omitempty"`
}

// Text is the machine in a few words: "Dell Inc. PowerEdge R740",
// "a VM (KVM)".
func (h *Hardware) Text() string {
	if h == nil {
		return ""
	}
	name := strings.TrimSpace(h.Vendor + " " + h.Model)
	if h.Physical {
		if name == "" {
			return "a physical machine"
		}
		return "a physical machine (" + name + ")"
	}
	if h.Hypervisor != "" {
		return "a VM (" + h.Hypervisor + ")"
	}
	if name != "" {
		return "a VM (" + name + ")"
	}
	return "a VM"
}

// ReadHardware reads it from a Linux system's /proc and /sys under root
// ("" for the running system). nil when the processor's flags cannot be
// read: nothing is claimed then.
//
// The sign is the "hypervisor" flag of the processor (CPUID leaf 1, ECX
// bit 31), which every hypervisor in use sets for its guests and no
// hardware does. The names in the firmware's tables are read for the text,
// and for one more thing: a machine without the flag whose firmware names
// a virtual platform is a VM whose hypervisor hides the flag, and is not
// called physical (the costly mistake is to leave a VM's system unadapted,
// not to adapt one on hardware, which is what happened before this existed).
func ReadHardware(root string) *Hardware {
	b, err := os.ReadFile(filepath.Join(root, "/proc/cpuinfo"))
	if err != nil {
		return nil
	}
	flags, seen := "", false
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "flags") {
			if i := strings.IndexByte(l, ':'); i >= 0 {
				flags, seen = " "+strings.TrimSpace(l[i+1:])+" ", true
				break
			}
		}
	}
	if !seen {
		return nil
	}
	dmi := func(f string) string {
		v, _ := os.ReadFile(filepath.Join(root, "/sys/class/dmi/id", f))
		s := strings.TrimSpace(string(v))
		switch strings.ToLower(s) {
		case "to be filled by o.e.m.", "system manufacturer", "system product name", "default string", "not specified", "none":
			return ""
		}
		if len(s) > 60 {
			s = s[:60]
		}
		return s
	}
	h := &Hardware{Physical: !strings.Contains(flags, " hypervisor "), Vendor: dmi("sys_vendor"), Model: dmi("product_name")}
	if t, _ := os.ReadFile(filepath.Join(root, "/sys/hypervisor/type")); strings.TrimSpace(string(t)) == "xen" {
		h.Physical, h.Hypervisor = false, "Xen"
		return h
	}
	low := strings.ToLower(h.Vendor + " " + h.Model)
	for _, k := range []struct{ in, name string }{
		{"vmware", "VMware"}, {"microsoft corporation virtual machine", "Hyper-V"}, {"nutanix", "Nutanix AHV"},
		{"sangfor", "Sangfor HCI"}, {"kvm", "KVM"}, {"qemu", "KVM"}, {"red hat", "KVM"}, {"ovirt", "KVM"}, {"openstack", "KVM"},
		{"xen", "Xen"}, {"virtualbox", "VirtualBox"}, {"innotek", "VirtualBox"}, {"amazon ec2", "Amazon EC2"}, {"google", "Google Cloud"},
	} {
		if strings.Contains(low, k.in) {
			h.Physical, h.Hypervisor = false, k.name
			break
		}
	}
	return h
}
