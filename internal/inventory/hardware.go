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
	// CPULevel: the x86-64 level its processor has (cpuLevel): on a new VM,
	// what the CPU model the platform gave it really offers.
	CPULevel int `json:"cpu_level,omitempty"`
}

// cpuLevel is the x86-64 level of a processor by its flags in
// /proc/cpuinfo: 1 every 64-bit one, 2 with SSE4.2 and POPCNT, 3 with AVX2
// and BMI, 4 with AVX-512. 0: not a 64-bit x86 processor.
func cpuLevel(flags string) int {
	has := map[string]bool{}
	for _, f := range strings.Fields(flags) {
		has[f] = true
	}
	level := 0
	for _, need := range []string{"lm sse2", "cx16 lahf_lm popcnt sse4_1 sse4_2 ssse3", "avx avx2 bmi1 bmi2 f16c fma abm movbe xsave",
		"avx512f avx512bw avx512cd avx512dq avx512vl"} {
		for _, f := range strings.Fields(need) {
			if !has[f] {
				return level
			}
		}
		level++
	}
	return level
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
	h := &Hardware{Physical: !strings.Contains(flags, " hypervisor "), Vendor: dmi("sys_vendor"), Model: dmi("product_name"), CPULevel: cpuLevel(flags)}
	if t, _ := os.ReadFile(filepath.Join(root, "/sys/hypervisor/type")); strings.TrimSpace(string(t)) == "xen" {
		h.Physical, h.Hypervisor = false, "Xen"
		return h
	}
	if v := VirtualPlatform(h.Vendor + " " + h.Model); v != "" {
		h.Physical, h.Hypervisor = false, v
	}
	return h
}

// VirtualPlatform: the platform whose VMs the firmware calls name (maker and
// model); "" for a computer.
func VirtualPlatform(name string) string {
	low := strings.ToLower(name)
	for _, k := range []struct{ in, name string }{
		{"vmware", "VMware"}, {"microsoft corporation virtual machine", "Hyper-V"}, {"nutanix", "Nutanix AHV"},
		{"sangfor", "Sangfor HCI"}, {"kvm", "KVM"}, {"qemu", "KVM"}, {"red hat", "KVM"}, {"ovirt", "KVM"}, {"openstack", "KVM"},
		{"xen", "Xen"}, {"virtualbox", "VirtualBox"}, {"innotek", "VirtualBox"}, {"amazon ec2", "Amazon EC2"}, {"google", "Google Cloud"},
	} {
		if strings.Contains(low, k.in) {
			return k.name
		}
	}
	return ""
}

// ImageID begins Machine.MachineID of a source that is an image file: which file on which
// computer, written when, with which disk in it. Readers before 2026-12-25 gave the
// identity of the computer that sent the file.
const ImageID = "img="

// ReadMachineID reads Machine.MachineID from a Linux system under root: the
// firmware's hardware UUID (/sys/class/dmi/id/product_uuid, readable by
// root only) and the system's own id (/etc/machine-id, or the older
// /var/lib/dbus/machine-id). Both are kept: a VM cloned from a template may
// share the system's id, and a system moved to other hardware keeps it, so
// the pair is what an agent installed again on the same machine has and
// nothing else has. "" when the hardware UUID cannot be read or is a
// placeholder: a name and the network cards alone never make a machine.
func ReadMachineID(root string) string {
	b, _ := os.ReadFile(filepath.Join(root, "/sys/class/dmi/id/product_uuid"))
	u := strings.ToLower(strings.TrimSpace(string(b)))
	if !UsableUUID(u) {
		return ""
	}
	id := "dmi=" + u
	for _, f := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		v, _ := os.ReadFile(filepath.Join(root, f))
		if s := strings.ToLower(strings.TrimSpace(string(v))); len(s) == 32 && strings.Trim(s, "0") != "" {
			return id + ";mid=" + s
		}
	}
	return id
}

// UsableUUID: u (lower case, 36 characters) is a hardware UUID that tells
// one machine from another. Firmware that has none to give says all zeros,
// all F, or a placeholder some boards ship with by the thousand.
func UsableUUID(u string) bool {
	if len(u) != 36 || strings.Trim(u, "0-") == "" || strings.Trim(u, "f-") == "" {
		return false
	}
	for _, bad := range []string{"03000200-0400-0500-0006-000700080009"} {
		if u == bad {
			return false
		}
	}
	return true
}

// SMBIOSUUID is the system's hardware UUID from the firmware's SMBIOS
// tables as Windows hands them out (GetSystemFirmwareTable 'RSMB': an
// 8-byte header with the SMBIOS version, then the structures). It is
// written as Linux writes product_uuid: from SMBIOS 2.6 on, the first three
// fields are little-endian. "" when there is no usable one.
func SMBIOSUUID(raw []byte) string {
	if len(raw) < 8 {
		return ""
	}
	major, minor := raw[1], raw[2]
	n := int(uint32(raw[4]) | uint32(raw[5])<<8 | uint32(raw[6])<<16 | uint32(raw[7])<<24)
	t := raw[8:]
	if n < len(t) {
		t = t[:n]
	}
	for len(t) >= 4 {
		typ, l := t[0], int(t[1])
		if l < 4 || l > len(t) {
			return ""
		}
		if typ == 1 && l >= 0x19 {
			b := t[8:24]
			if major > 2 || major == 2 && minor >= 6 {
				b = []byte{b[3], b[2], b[1], b[0], b[5], b[4], b[7], b[6], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]}
			}
			const hex = "0123456789abcdef"
			var sb strings.Builder
			for i, c := range b {
				if i == 4 || i == 6 || i == 8 || i == 10 {
					sb.WriteByte('-')
				}
				sb.WriteByte(hex[c>>4])
				sb.WriteByte(hex[c&15])
			}
			if u := sb.String(); UsableUUID(u) {
				return u
			}
			return ""
		}
		if typ == 127 {
			return "" // the end of the table
		}
		// The strings after the formatted part end with two zero bytes.
		i := l
		for i+1 < len(t) && !(t[i] == 0 && t[i+1] == 0) {
			i++
		}
		if i+2 > len(t) {
			return ""
		}
		t = t[i+2:]
	}
	return ""
}

// WindowsMachineID makes Machine.MachineID of a Windows system from its
// hardware UUID (SMBIOSUUID) and the id Windows gave itself at setup
// (HKLM\SOFTWARE\Microsoft\Cryptography MachineGuid): "dmi=<uuid>;guid=<id>",
// or "guid=<id>" alone when the firmware gives no usable UUID. "" when
// Windows has no id of its own either: a UUID alone is not taken, so that
// two systems on one board (a disk moved) are never one source.
func WindowsMachineID(uuid, guid string) string {
	g := strings.ToLower(strings.Trim(strings.TrimSpace(guid), "{}"))
	if !UsableUUID(g) {
		return ""
	}
	if u := strings.ToLower(strings.TrimSpace(uuid)); UsableUUID(u) {
		return "dmi=" + u + ";guid=" + g
	}
	return "guid=" + g
}
