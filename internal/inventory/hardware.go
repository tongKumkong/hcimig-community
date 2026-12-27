package inventory

import (
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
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
	// Serial, Asset: of a physical machine, the serial number that its maker gave it, and
	// the asset number that its owner wrote into the firmware; empty where the firmware
	// has none. (That of a VM names no equipment.)
	Serial string `json:"serial,omitempty"`
	Asset  string `json:"asset,omitempty"`
	// CPULevel: the x86-64 level its processor has (cpuLevel): on a new VM,
	// what the CPU model the platform gave it really offers.
	CPULevel int `json:"cpu_level,omitempty"`
	// Firmware: what it was started with, "bios" or "uefi". A new VM of the one kind
	// never starts a system that is set up for the other.
	Firmware string `json:"firmware,omitempty"`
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

// Name is what its maker calls the machine: "Dell Inc. PowerEdge R740". Some write
// their own name before the model as well ("HP", "HP ProLiant DL380 G7").
func (h *Hardware) Name() string {
	if f := strings.Fields(h.Vendor); len(f) > 0 && strings.HasPrefix(strings.ToLower(h.Model), strings.ToLower(f[0])+" ") {
		return h.Model
	}
	return strings.TrimSpace(h.Vendor + " " + h.Model)
}

// Text is the machine in a few words: "Dell Inc. PowerEdge R740",
// "a VM (KVM)".
func (h *Hardware) Text() string {
	if h == nil {
		return ""
	}
	name := h.Name()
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
		return firmwareText(string(v))
	}
	h := &Hardware{Physical: !strings.Contains(flags, " hypervisor "), Vendor: dmi("sys_vendor"), Model: dmi("product_name"), CPULevel: cpuLevel(flags), Firmware: "bios"}
	if _, err := os.Stat(filepath.Join(root, "/sys/firmware/efi")); err == nil {
		h.Firmware = "uefi"
	}
	if t, _ := os.ReadFile(filepath.Join(root, "/sys/hypervisor/type")); strings.TrimSpace(string(t)) == "xen" {
		h.Physical, h.Hypervisor = false, "Xen"
		return h
	}
	if v := VirtualPlatform(h.Vendor + " " + h.Model); v != "" {
		h.Physical, h.Hypervisor = false, v
	}
	if h.Physical {
		h.Serial, h.Asset = dmi("product_serial"), dmi("chassis_asset_tag")
	}
	return h
}

// WindowsHardware is the same of a Windows system: vendor and model as its registry has
// them from the firmware, tables as SMBIOSUUID takes them. nil: the firmware does not say
// what the machine is. The processor's word is no sign there: it says "hypervisor" on a
// PC whose Windows protects itself with one, too.
func WindowsHardware(vendor, model string, tables []byte) *Hardware {
	name := strings.TrimSpace(vendor + " " + model)
	if name == "" {
		return nil
	}
	h := &Hardware{Vendor: firmwareText(vendor), Model: firmwareText(model), Hypervisor: VirtualPlatform(name)}
	if h.Physical = h.Hypervisor == ""; h.Physical {
		eachSMBIOS(tables, func(kind byte, _ []byte, text func(int) string) bool {
			switch {
			case kind == 1 && h.Serial == "":
				h.Serial = firmwareText(text(7))
			case kind == 3 && h.Asset == "":
				h.Asset = firmwareText(text(8))
			}
			return true
		})
	}
	return h
}

// firmwareText: a word of the firmware about the machine it is in; "" for what stands
// there because the maker filled nothing in.
func firmwareText(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f || r == utf8.RuneError }), " ")
	low := strings.TrimRight(strings.ToLower(s), ".")
	switch low {
	case "", "to be filled by o.e.m", "default string", "not specified", "not available", "not applicable", "none", "n/a", "unknown", "invalid", "empty", "oem", "o.e.m",
		"system manufacturer", "system product name", "system serial number", "serial number", "chassis serial number", "asset tag", "chassis asset tag", "no asset tag", "no asset information":
		return ""
	}
	// "00000000", "xxxxxxxx", "0123456789", "123456789".
	if strings.Trim(low, low[:1]) == "" || len(low) > 5 && strings.Contains("01234567890123456789", low) {
		return ""
	}
	if len(s) > 60 {
		s = strings.ToValidUTF8(s[:60], "")
	}
	return s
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
// one machine from another. Firmware that has none to give says one byte
// sixteen times (all zeros, all F, all FE) or a placeholder that boards ship
// with by the thousand.
func UsableUUID(u string) bool {
	h := strings.Replace(u, "-", "", -1)
	return len(u) == 36 && len(h) == 32 && h != strings.Repeat(h[:2], 16) && !placeholderUUID[u]
}

// placeholderUUID: known ones, as they are read from firmware with SMBIOS 2.6 or
// later, and from an older one (the first three fields the other way round). The last
// two pairs are on many boards of one maker (the block list of the inventory system GLPI,
// https://github.com/glpi-project/glpi/blob/main/src/Blacklist.php).
var placeholderUUID = map[string]bool{
	"03000200-0400-0500-0006-000700080009": true, "00020003-0004-0005-0006-000700080009": true,
	"03020100-0504-0706-0809-0a0b0c0d0e0f": true, "00010203-0405-0607-0809-0a0b0c0d0e0f": true,
	"10000000-0000-8000-0040-000000000000": true, "00000010-0000-0080-0040-000000000000": true,
	"6ab5b300-538d-1014-9fb5-b0684d007b53": true, "00b3b56a-8d53-1410-9fb5-b0684d007b53": true,
}

// BoardUUID is the hardware UUID in a machine's identity (Machine.MachineID): "" where
// the firmware gives none that tells machines apart.
func BoardUUID(machineID string) string {
	for _, f := range strings.Split(machineID, ";") {
		if u := strings.TrimPrefix(f, "dmi="); u != f {
			return strings.ToLower(u)
		}
	}
	return ""
}

// OwnID is what the disk says of itself and no copy of its content says: its World Wide
// Name or serial number. "" where it says nothing of the kind: neither the place it sits
// at nor the id in its partition table counts, and the numbers by which QEMU counts the
// disks of each of its VMs (QM00001, drive-scsi0) and those that makers leave in place
// of one are no ids.
func (d Disk) OwnID() string {
	id := d.Serial
	for _, p := range []string{"naa.", "eui.", "t10.", "uuid.", "nvme.", "serial "} {
		if strings.HasPrefix(d.Place, p) {
			id = d.Place // what an earlier version said of the disk as well
		}
	}
	w := strings.Fields(strings.ToLower(id))
	if len(w) == 0 {
		return ""
	}
	last := w[len(w)-1]
	if i := strings.LastIndexByte(last, '.'); i >= 0 && len(w) == 1 {
		last = last[i+1:]
	}
	if len(last) < 6 || strings.HasPrefix(last, "qm0") || strings.HasPrefix(last, "drive-") || strings.Trim(last, last[:1]) == "" || last == strings.Repeat(last[:2], len(last)/2) ||
		strings.HasPrefix("0123456789abcdef", last) || strings.HasPrefix("1234567890abcdef", last) {
		return ""
	}
	return strings.Join(w, " ")
}

// GiveSerial is what a platform is given so that the disk of a new VM has this disk's
// serial number, "" where that cannot be: the disk gives none, or it has more than the 20
// characters that a VirtIO or an IDE disk can show, or others than a disk's line takes.
func (d Disk) GiveSerial() string {
	s := strings.TrimSpace(d.Serial)
	if len(s) > 20 || strings.IndexFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || strings.ContainsRune("-_.", r))
	}) >= 0 {
		return ""
	}
	return s
}

// SMBIOSUUID is the system's hardware UUID from the firmware's SMBIOS
// tables as Windows hands them out (GetSystemFirmwareTable 'RSMB': an
// 8-byte header with the SMBIOS version, then the structures). It is
// written as Linux writes product_uuid: from SMBIOS 2.6 on, the first three
// fields are little-endian. "" when there is no usable one.
func SMBIOSUUID(raw []byte) string {
	u, old := smbiosUUID(raw)
	if old {
		u = OtherUUID(u)
	}
	return u
}

// SMBIOSHardwareID is the same id as Windows itself shows it.
func SMBIOSHardwareID(raw []byte) *HardwareID {
	u, old := smbiosUUID(raw)
	return NewHardwareID(u, old)
}

// eachSMBIOS calls f for each structure of the tables: its type, its formatted part, and
// the text whose number stands at a place of that part ("": none). f returns false to stop.
func eachSMBIOS(raw []byte, f func(kind byte, b []byte, text func(at int) string) bool) {
	if len(raw) < 8 {
		return
	}
	n := int(uint32(raw[4]) | uint32(raw[5])<<8 | uint32(raw[6])<<16 | uint32(raw[7])<<24)
	t := raw[8:]
	if n >= 0 && n < len(t) { // (as an int of 32 bits it can be less)
		t = t[:n]
	}
	for len(t) >= 4 && t[0] != 127 { // that one ends the table
		l := int(t[1])
		if l < 4 || l > len(t) {
			return
		}
		// The strings after the formatted part end with two zero bytes.
		i := l
		for i+1 < len(t) && !(t[i] == 0 && t[i+1] == 0) {
			i++
		}
		b, texts := t[:l], strings.Split(string(t[l:i]), "\x00")
		if !f(t[0], b, func(at int) string {
			if at >= len(b) || b[at] == 0 || int(b[at]) > len(texts) {
				return ""
			}
			return texts[b[at]-1]
		}) || i+2 > len(t) {
			return
		}
		t = t[i+2:]
	}
}

// smbiosUUID: the id with its first three fields taken as little-endian ("": no usable
// one), and whether the tables are older than SMBIOS 2.6.
func smbiosUUID(raw []byte) (uuid string, old bool) {
	if len(raw) < 8 {
		return "", false
	}
	old = raw[1] < 2 || raw[1] == 2 && raw[2] < 6
	eachSMBIOS(raw, func(kind byte, b []byte, _ func(int) string) bool {
		if kind != 1 || len(b) < 0x19 {
			return true
		}
		b = b[8:24]
		b = []byte{b[3], b[2], b[1], b[0], b[5], b[4], b[7], b[6], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]}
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
			uuid = u
		}
		return false
	})
	return uuid, old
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
