package dest

import (
	"testing"

	"hcimig/internal/inventory"
)

// What a source's system needs of its processor is read off what it says
// of itself, and goes into the new VM's description.
func TestCPUNeed(t *testing.T) {
	for _, c := range []struct {
		os, kernel string
		want       int
	}{
		{"Windows Server 2025 Standard", "10.0.26100", 2},
		{"Windows 11 Pro", "10.0.26100", 2},
		{"Windows 11 Pro", "10.0.22631", 0},
		{"Windows Server 2022 Datacenter", "10.0.20348", 0},
		{"Microsoft Windows Server 2025 (64-bit)", "", 2},
		{"Microsoft Windows Server 2019 (64-bit)", "", 0},
		{"Windows Server 2003 R2 Service Pack 2", "5.2.3790", 0},
		{"Rocky Linux 10.0 (Red Quartz)", "6.12.0-55.12.1.el10_0.x86_64", 3},
		{"AlmaLinux 9.4", "5.14.0-427.el9.x86_64", 2},
		{"Oracle Linux Server 9.4", "5.15.0-206.153.7.el9uek.x86_64", 2},
		{"CentOS Linux 7 (Core)", "3.10.0-1160.el7.x86_64", 0},
		{"Red Hat Enterprise Linux 10 (64-bit)", "", 3},
		{"Red Hat Enterprise Linux 6 (64-bit)", "", 0},
		{"CentOS 4/5 or later (64-bit)", "", 0},
		{"Rocky Linux (64-bit)", "", 0},
		{"Debian GNU/Linux 12 (bookworm)", "6.1.0-18-amd64", 0},
		{"Ubuntu 24.04.1 LTS", "6.8.0-45-generic", 0},
		{"", "", 0},
	} {
		m := &inventory.Machine{OS: c.os, Kernel: c.kernel}
		if got := SpecFor(m, "x", false).CPULevel; got != c.want {
			t.Errorf("%q %q: level %d, want %d", c.os, c.kernel, got, c.want)
		}
	}
	for model, want := range map[string]int{"core2duo": 1, "phenom": 1, "Nehalem": 2, "Westmere-IBRS": 2, "IvyBridge": 2, "Haswell-noTSX": 3,
		"Broadwell-noTSX-IBRS": 3, "Skylake-Client": 3, "Skylake-Server-noTSX-IBRS": 4, "EPYC": 3, "EPYC-Rome": 3, "Dhyana": 3, "host": 0, "": 0, "Something new": 0} {
		if got := CPULevel(model); got != want {
			t.Errorf("%s: level %d, want %d", model, got, want)
		}
	}
}
