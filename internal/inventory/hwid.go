package inventory

// The hardware id of a machine (its BIOS UUID), which programs ask the system for
// when their licence is bound to the machine itself.
//
// The firmware holds 16 bytes, and systems write them in two ways. Windows always
// takes the first three groups for little-endian numbers. Linux does so from 3.8 on,
// where the firmware's table is of SMBIOS 2.6 or later, and writes the bytes in their
// order everywhere else (drivers/firmware/dmi_scan.c). A licence knows the form that
// its own system shows.
//
// Sangfor HCI and SCP put the id they are given into a table of SMBIOS 2.8, for
// Windows' way to read it: a Windows on the new VM, and a Linux from 3.8 on, show it
// as it was given, an older Linux the other way round.

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// HardwareID is what the firmware of a machine holds.
type HardwareID struct {
	// UUID: as Windows shows it there, in lower case.
	UUID string `json:"uuid"`
	// Old: the table is older than SMBIOS 2.6. A Linux from 3.8 on shows the id
	// the other way round there, and would not on the new VM.
	Old bool `json:"old,omitempty"`
}

var uuidForm = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// OtherUUID is the same id with the bytes of its first three groups the other way
// round, in lower case; "" for what is no UUID that tells machines apart.
func OtherUUID(u string) string {
	u = strings.ToLower(u)
	if !uuidForm.MatchString(u) || !UsableUUID(u) {
		return ""
	}
	b := []byte(u)
	turn := func(at, n int) {
		for i, j := at, at+2*(n-1); i < j; i, j = i+2, j-2 {
			b[i], b[i+1], b[j], b[j+1] = b[j], b[j+1], b[i], b[i+1]
		}
	}
	turn(0, 4)
	turn(9, 2)
	turn(14, 2)
	return string(b)
}

// NewHardwareID: u as Windows shows it on a machine whose table is old or not; nil
// for an id that tells no machines apart.
func NewHardwareID(u string, old bool) *HardwareID {
	u = strings.ToLower(strings.Trim(strings.TrimSpace(u), "{}"))
	if OtherUUID(u) == "" {
		return nil
	}
	return &HardwareID{UUID: u, Old: old}
}

// VMwareHardwareID: of a VM on VMware, whose configuration has the bytes in their
// order (config.uuid), at every hardware version. Up to version 12 its table is of
// SMBIOS 2.4, from 13 on of 2.7. Red Hat's virt-who turns the id from 13 on for the
// same reason (virtwho/virt/esx/esx.py), and so do VMware's own govmomi and vSphere
// cloud provider for what a Linux shows.
func VMwareHardwareID(configUUID string, hardwareVersion int) *HardwareID {
	return NewHardwareID(OtherUUID(strings.TrimSpace(configUUID)), hardwareVersion > 0 && hardwareVersion < 13)
}

// FirmwareHardwareID reads the id of the machine that hcimig's boot image runs on.
// Its Linux is later than 3.8: what it shows depends on the table alone.
func FirmwareHardwareID(root string) *HardwareID {
	b, err := os.ReadFile(filepath.Join(root, "/sys/class/dmi/id/product_uuid"))
	if err != nil {
		return nil
	}
	u, old := strings.TrimSpace(string(b)), false
	if e, err := os.ReadFile(filepath.Join(root, "/sys/firmware/dmi/tables/smbios_entry_point")); err == nil && len(e) > 8 && string(e[:4]) == "_SM_" {
		old = e[6] < 2 || e[6] == 2 && e[7] < 6 // "_SM3_" is the anchor of SMBIOS 3
	}
	if old {
		u = OtherUUID(u)
	}
	return NewHardwareID(u, old)
}

// HWID is the hardware id of this machine as far as its reader says it. The agent on
// a running Linux has always said what that Linux shows (MachineID).
func (m *Machine) HWID() *HardwareID {
	if m.HardwareID != nil || m.Platform != "linux" || m.BootImage {
		return m.HardwareID
	}
	u := BoardUUID(m.MachineID)
	if m.turnsUUID() {
		u = OtherUUID(u)
	}
	return NewHardwareID(u, false)
}

var kernelRelease = regexp.MustCompile(`^\s*(\d+)\.(\d+)`)

// oldLinux: systems with a kernel before 3.8, by the first number in the names that
// platforms and their own files give them: for a machine whose kernel nobody saw. A
// name for several ("CentOS 4/5 or later") says nothing.
var oldLinux = regexp.MustCompile(`(?i)^\D*(((red ?hat|rhel|centos|oracle|scientific)\D*[3-6]|suse\D*(9|10|11)|debian\D*[3-7]|ubuntu\D*([4-9]|1[0-2])\.(04|10))(\.\d+)*( |\(|$)|2\.6\b)`)

func (m *Machine) onWindows() bool {
	return m.Platform == "windows" || strings.Contains(m.OS, "Windows")
}

// turnsUUID: this system writes the bytes of the id in their order whatever the
// table is, a Linux before 3.8.
func (m *Machine) turnsUUID() bool {
	if m.onWindows() {
		return false
	}
	if k := kernelRelease.FindStringSubmatch(m.Kernel); k != nil {
		a, _ := strconv.Atoi(k[1])
		b, _ := strconv.Atoi(k[2])
		return a < 3 || a == 3 && b < 8
	}
	return oldLinux.MatchString(m.OS)
}

// GiveUUID is the id a new VM on Sangfor HCI or SCP has to be given so that this
// system shows there what it shows here; "" where the id is not known.
func (m *Machine) GiveUUID() string {
	h := m.HWID()
	if h == nil {
		return ""
	}
	if h.Old && !m.onWindows() && !m.turnsUUID() {
		return OtherUUID(h.UUID)
	}
	return h.UUID
}

// HasUUID: u is the hardware id of this machine, in either form: a program can read it
// in another way than its system shows it.
func (m *Machine) HasUUID(u string) bool {
	h := m.HWID()
	u = strings.ToLower(u)
	return h != nil && u != "" && (u == h.UUID || u == OtherUUID(h.UUID))
}

// ShownUUID is the id as this system shows it, here and on a new VM that was given
// GiveUUID.
func (m *Machine) ShownUUID() string {
	if m.turnsUUID() {
		return OtherUUID(m.GiveUUID())
	}
	return m.GiveUUID()
}
