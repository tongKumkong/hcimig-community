package source

import (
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
	m = &inventory.Machine{Hostname: "hcimig", Platform: "linux"}
	guestIdentity(m, env(map[string]string{"HCIMIG_GUEST_LOOK": `not json`}))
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
