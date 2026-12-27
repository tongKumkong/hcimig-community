package inventory

import (
	"os"
	"path/filepath"
	"testing"
)

const (
	idWritten = "4219a07a-feee-d509-5fb8-4b7e5c2d92c5" // its bytes in their order
	idTurned  = "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5" // the first three groups as numbers
)

// What a new VM on Sangfor HCI or SCP is given is what makes the machine's own system
// show there what it shows here, for every way in which systems and platforms write it.
func TestTheNewVMsSystemShowsTheHardwareIDOfTheSource(t *testing.T) {
	const win, linux = "Microsoft Windows Server 2019 (64-bit)", "Ubuntu 22.04.4 LTS"
	hv := func(gen int) *HardwareID { return NewHardwareID("{"+idTurned+"}", gen == 1) }
	for name, c := range map[string]struct {
		m           Machine
		shown, give string
	}{
		// VMware's config.uuid has the bytes in their order at every hardware version.
		"VMware 11, Windows":        {Machine{OS: win, HardwareID: VMwareHardwareID(idWritten, 11)}, idTurned, idTurned},
		"VMware 19, Windows":        {Machine{OS: win, HardwareID: VMwareHardwareID(idWritten, 19)}, idTurned, idTurned},
		"VMware 11, Linux":          {Machine{OS: linux, HardwareID: VMwareHardwareID(idWritten, 11)}, idWritten, idWritten},
		"VMware 13, Linux":          {Machine{OS: linux, HardwareID: VMwareHardwareID(idWritten, 13)}, idTurned, idTurned},
		"VMware 11, old Linux":      {Machine{OS: "CentOS 6 (64-bit)", HardwareID: VMwareHardwareID(idWritten, 11)}, idWritten, idTurned},
		"VMware 19, old Linux":      {Machine{OS: "CentOS 6 (64-bit)", HardwareID: VMwareHardwareID(idWritten, 19)}, idWritten, idTurned},
		"Hyper-V 1, Windows":        {Machine{OS: win, HardwareID: hv(1)}, idTurned, idTurned},
		"Hyper-V 2, Linux":          {Machine{OS: linux, HardwareID: hv(2)}, idTurned, idTurned},
		"Hyper-V 1, Linux":          {Machine{OS: linux, HardwareID: hv(1)}, idWritten, idWritten},
		"Hyper-V 1, kernel 2.6":     {Machine{OS: "Linux", Kernel: "2.6.32-754.el6", HardwareID: hv(1)}, idWritten, idTurned},
		"a Linux agent":             {Machine{OS: linux, Platform: "linux", Kernel: "5.15.0-91-generic", MachineID: "dmi=" + idTurned + ";mid=1"}, idTurned, idTurned},
		"an old Linux agent":        {Machine{OS: "CentOS release 6.10 (Final)", Platform: "linux", Kernel: "2.6.32-754.el6", MachineID: "dmi=" + idWritten + ";mid=1"}, idWritten, idTurned},
		"kernel 3.7":                {Machine{Platform: "linux", Kernel: "3.7.10", MachineID: "dmi=" + idWritten}, idWritten, idTurned},
		"kernel 3.8":                {Machine{Platform: "linux", Kernel: "3.8.0", MachineID: "dmi=" + idWritten}, idWritten, idWritten},
		"no id":                     {Machine{Platform: "linux", Kernel: "5.4.0", MachineID: "mid=1"}, "", ""},
		"a Windows agent before it": {Machine{OS: win, Platform: "windows", MachineID: "dmi=" + idWritten + ";guid=1"}, "", ""}, // which form that is depends on the table
		"the boot image before it":  {Machine{OS: linux, Platform: "linux", BootImage: true, MachineID: "dmi=" + idWritten}, "", ""},
	} {
		if got := c.m.ShownUUID(); got != c.shown {
			t.Errorf("%s: its system shows %q, want %q", name, got, c.shown)
		}
		if got := c.m.GiveUUID(); got != c.give {
			t.Errorf("%s: the new VM is given %q, want %q", name, got, c.give)
		}
	}
}

func TestWhichLinuxIsOlderThan38ByItsName(t *testing.T) {
	for name, want := range map[string]bool{
		"CentOS 6 (64-bit)": true, "CentOS release 5.11 (Final)": true, "Red Hat Enterprise Linux Server release 6.10 (Santiago)": true,
		"SUSE Linux Enterprise 11 (64-bit)": true, "SUSE Linux Enterprise Server 11 SP4": true, "Debian GNU/Linux 7 (64-bit)": true,
		"Ubuntu 12.04.5 LTS": true, "Ubuntu 8.04": true, "Other 2.6.x Linux (64-bit)": true,
		"Red Hat Enterprise Linux 8.4": false, "CentOS Linux release 7.6.1810 (Core)": false, "CentOS 4/5 or later (64-bit)": false,
		"Red Hat Enterprise Linux 9 (64-bit)": false, "SUSE Linux Enterprise Server 12 SP5": false, "Debian GNU/Linux 11 (bullseye)": false,
		"Debian GNU/Linux 8 (64-bit)": false, "Ubuntu 14.04.6 LTS": false, "Ubuntu 20.04": false, "Ubuntu Linux (64-bit)": false,
		"Other 3.x Linux (64-bit)": false, "Oracle Linux Server 8.6": false, "": false,
	} {
		if got := (&Machine{OS: name}).turnsUUID(); got != want {
			t.Errorf("%q: %v, want %v", name, got, want)
		}
	}
}

// Nothing that is no id is ever handed to a platform.
func TestOnlyARealHardwareIDIsTaken(t *testing.T) {
	for _, u := range []string{"", "not a uuid", "00000000-0000-0000-0000-000000000000", "FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF",
		"03000200-0400-0500-0006-000700080009", "4219a07a-feee-d509-5fb8-4b7e5c2d92cz", "4219a07afeee-d509--5fb8-4b7e5c2d92c5", idWritten + "0"} {
		if h := NewHardwareID(u, false); h != nil {
			t.Errorf("%q was taken: %+v", u, h)
		}
		if h := VMwareHardwareID(u, 13); h != nil {
			t.Errorf("%q of VMware was taken: %+v", u, h)
		}
	}
	if got := OtherUUID(OtherUUID("4219A07A-FEEE-D509-5FB8-4B7E5C2D92C5")); got != idWritten {
		t.Errorf("turned twice: %q", got)
	}
}

// On the boot image: its own Linux says the id by the table's version, Windows on the
// disks would always turn it.
func TestTheBootImageReadsTheHardwareIDOfTheMachineItRunsOn(t *testing.T) {
	for name, c := range map[string]struct {
		entry string
		want  HardwareID
	}{
		"SMBIOS 2.4":     {"_SM_\x00\x1f\x02\x04\x00", HardwareID{idTurned, true}},
		"SMBIOS 2.8":     {"_SM_\x00\x1f\x02\x08\x00", HardwareID{idWritten, false}},
		"SMBIOS 3.3":     {"_SM3_\x00\x18\x03\x03\x00", HardwareID{idWritten, false}},
		"no entry point": {"", HardwareID{idWritten, false}},
	} {
		root := t.TempDir()
		for f, v := range map[string]string{"sys/class/dmi/id/product_uuid": idWritten + "\n", "sys/firmware/dmi/tables/smbios_entry_point": c.entry} {
			if v != "" {
				os.MkdirAll(filepath.Join(root, filepath.Dir(f)), 0o755)
				os.WriteFile(filepath.Join(root, f), []byte(v), 0o644)
			}
		}
		if got := FirmwareHardwareID(root); got == nil || *got != c.want {
			t.Errorf("%s: %+v, want %+v", name, got, c.want)
		}
	}
	if got := FirmwareHardwareID(t.TempDir()); got != nil {
		t.Errorf("no firmware table: %+v", got)
	}
}

// As Windows hands the tables out: it takes the id for little-endian whatever their
// version is; the machine's identity (SMBIOSUUID) stays what it was.
func TestWindowsShowsTheHardwareIDLittleEndian(t *testing.T) {
	raw := []byte{0x42, 0x19, 0xa0, 0x7a, 0xfe, 0xee, 0xd5, 0x09, 0x5f, 0xb8, 0x4b, 0x7e, 0x5c, 0x2d, 0x92, 0xc5}
	for minor, id := range map[byte]string{4: idWritten, 8: idTurned} {
		b := smbios(2, minor, raw)
		if got := SMBIOSHardwareID(b); got == nil || got.UUID != idTurned || got.Old != (minor == 4) {
			t.Errorf("SMBIOS 2.%d: %+v", minor, got)
		}
		if got := SMBIOSUUID(b); got != id {
			t.Errorf("SMBIOS 2.%d: its identity became %q, was %q", minor, got, id)
		}
	}
	if got := SMBIOSHardwareID(nil); got != nil {
		t.Errorf("no tables: %+v", got)
	}
}
