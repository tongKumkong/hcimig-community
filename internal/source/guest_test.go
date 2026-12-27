package source

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

func TestGuestIdentity(t *testing.T) {
	env := func(kv map[string]string) func(string) string { return func(k string) string { return kv[k] } }

	// Nothing found on the disks: the running system's values stay.
	m := &inventory.Machine{Hostname: "hcimig", OS: "Ubuntu 24.04 LTS", Kernel: "6.8.0", Platform: "linux"}
	guestIdentity(m, env(nil))
	if m.Hostname != "hcimig" || m.OS != "Ubuntu 24.04 LTS" || m.Kernel != "6.8.0" || m.Platform != "linux" {
		t.Fatalf("unchanged machine expected, got %+v", m)
	}

	// The VLANs of the system on the disks, not those of the image that runs. On which of two
	// cards they are is not known.
	card := func(tagged string) inventory.NIC {
		return inventory.NIC{Name: "eth0", Within: &inventory.Within{Tagged: tagged}}
	}
	for look, want := range map[string]string{`{}`: "", `{"within":{"tagged":"10,20"}}`: "10,20"} {
		one := &inventory.Machine{NICs: []inventory.NIC{card("7")}}
		two := &inventory.Machine{NICs: []inventory.NIC{card("7"), card("8")}}
		for _, m := range []*inventory.Machine{one, two} {
			guestIdentity(m, env(map[string]string{"HCIMIG_BOOT_IMAGE": "1", "HCIMIG_GUEST_LOOK": look}))
		}
		if w := one.NICs[0].Within; want == "" && w != nil || want != "" && (w == nil || w.Tagged != want) || two.NICs[0].Within != nil || two.NICs[1].Within != nil {
			t.Fatalf("%s: %+v %+v", look, w, two.NICs)
		}
	}

	// A Windows system found by the boot image.
	m = &inventory.Machine{Hostname: "hcimig", OS: "Ubuntu 24.04 LTS", Kernel: "6.8.0", Platform: "linux"}
	guestIdentity(m, env(map[string]string{
		"HCIMIG_GUEST_HOSTNAME": " FILESRV01 ", "HCIMIG_GUEST_OS": "Windows Server 2019 Standard", "HCIMIG_GUEST_PLATFORM": "windows"}))
	if m.Hostname != "FILESRV01" || m.OS != "Windows Server 2019 Standard" || m.Platform != "windows" {
		t.Fatalf("guest values expected, got %+v", m)
	}
	if m.Kernel != "" {
		t.Fatalf("the boot image's kernel must not be reported as the guest's, got %q", m.Kernel)
	}

	if m.BootImage {
		t.Fatal("boot_image must only be set when the boot image says so")
	}
	guestIdentity(m, env(map[string]string{"HCIMIG_BOOT_IMAGE": "1"}))
	if !m.BootImage {
		t.Fatal("boot_image expected")
	}

	// What the boot image read of the system's use on the disks (its
	// "look") becomes the machine's roles; text that is not such an
	// answer is ignored.
	m = &inventory.Machine{Hostname: "hcimig", Platform: "linux"}
	guestIdentity(m, env(map[string]string{"HCIMIG_BOOT_IMAGE": "1", "HCIMIG_GUEST_PLATFORM": "windows",
		"HCIMIG_GUEST_LOOK": `{"product_type":"LanmanNT","services":["NTDS","MSSQL$ERP"]}`}))
	if len(m.Roles) != 2 || m.Roles[0].Kind != inventory.RoleDC || m.Roles[1].Kind != inventory.RoleSQL || m.Roles[1].Name != "ERP" {
		t.Fatalf("roles from the look expected, got %+v", m.Roles)
	}
	for said, want := range map[string]string{"virtio": "virtio", "ide": "ide", "scsi": "", "": ""} {
		m = &inventory.Machine{Hostname: "hcimig", Platform: "linux"}
		guestIdentity(m, env(map[string]string{"HCIMIG_BOOT_IMAGE": "1", "HCIMIG_GUEST_LOOK": `{"last_disk":"` + said + `"}`}))
		if m.LastDisk != want {
			t.Errorf("the disk it last ran on, %q: %q, want %q", said, m.LastDisk, want)
		}
	}
	// What its disks say about its next start: notes, said before the copy.
	m = &inventory.Machine{Hostname: "hcimig", Platform: "linux"}
	guestIdentity(m, env(map[string]string{"HCIMIG_BOOT_IMAGE": "1", "HCIMIG_GUEST_PLATFORM": "windows",
		"HCIMIG_GUEST_LOOK": `{"product_type":"WinNT","services":["OracleVssWriterERP"],"dead_filters":["disks: xyzflt"],"hibernated":true,"free_mb":3000}`}))
	if len(m.Notes) != 2 || !strings.Contains(m.Notes[0], `"xyzflt"`) || !strings.Contains(m.Notes[1], "hibernated") {
		t.Fatalf("notes from the look: %q", m.Notes)
	}
	m = &inventory.Machine{Hostname: "hcimig", Platform: "linux"}
	guestIdentity(m, env(map[string]string{"HCIMIG_GUEST_LOOK": `not json`, "HCIMIG_GUEST_NOTES": `not json`}))
	if len(m.Notes) != 0 {
		t.Fatalf("no notes expected, got %q", m.Notes)
	}
	guestIdentity(m, env(map[string]string{"HCIMIG_GUEST_NOTES": `["the disks sda, sdb belong to a RAID set", " "]`}))
	if len(m.Notes) != 1 || m.Notes[0] != "the disks sda, sdb belong to a RAID set" {
		t.Fatalf("the image's notes on the disks expected, got %q", m.Notes)
	}
	if len(m.Roles) != 0 {
		t.Fatalf("no roles from text that is not an answer, got %+v", m.Roles)
	}

	// Only a name; an unknown platform word is ignored.
	m = &inventory.Machine{Hostname: "hcimig", OS: "Ubuntu 24.04 LTS", Kernel: "6.8.0", Platform: "linux"}
	guestIdentity(m, env(map[string]string{"HCIMIG_GUEST_HOSTNAME": "db1", "HCIMIG_GUEST_PLATFORM": "solaris"}))
	if m.Hostname != "db1" || m.OS != "Ubuntu 24.04 LTS" || m.Kernel != "6.8.0" || m.Platform != "linux" {
		t.Fatalf("only the name should change, got %+v", m)
	}
}
