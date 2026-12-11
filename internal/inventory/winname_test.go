package inventory

import "testing"

func TestWindowsName(t *testing.T) {
	for _, c := range []struct{ product, build, it, want string }{
		{"Windows Server 2016 Datacenter", "20348", "Server", "Windows Server 2022 Datacenter"}, // the name lies, the build does not
		{"Windows Server 2022 Datacenter", "26100", "Server", "Windows Server 2025 Datacenter"},
		{"Windows Server 2022 Standard Evaluation", "20348", "Server Core", "Windows Server 2022 Standard Evaluation"},
		{"Windows Server 2019 Standard", "17763", "Server", "Windows Server 2019 Standard"},
		{"Windows Server 2016 Standard", "14393", "Server", "Windows Server 2016 Standard"},
		{"Windows Server Datacenter", "19042", "Server Core", "Windows Server Datacenter"}, // a semi-annual release: as it says
		{"Windows Server 2012 R2 Standard", "9600", "Server", "Windows Server 2012 R2 Standard"},
		{"Windows Server 2008 R2 Enterprise", "7601", "", "Windows Server 2008 R2 Enterprise"},
		{"Windows 10 Pro", "22631", "Client", "Windows 11 Pro"},
		{"Windows 10 Enterprise", "19045", "Client", "Windows 10 Enterprise"},
		{"Windows 10 Pro", "26100", "Client", "Windows 11 Pro"}, // a client build is never a server
		{"", "20348", "Server", "Windows Server 2022"},
	} {
		if got := WindowsName(c.product, c.build, c.it); got != c.want {
			t.Errorf("%q %s %q: %q, want %q", c.product, c.build, c.it, got, c.want)
		}
	}
}
