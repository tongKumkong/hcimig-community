package inventory

import (
	"regexp"
	"strconv"
	"strings"
)

// WindowsName is the name of a Windows system from its registry
// (HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion): ProductName,
// CurrentBuildNumber and InstallationType ("Server", "Server Core",
// "Client"). ProductName is not to be believed for the year: Windows 11
// still says "Windows 10", and some builds of Windows Server 2025 say
// "Windows Server 2022". The build decides: 14393 is Server 2016, 17763
// Server 2019, 20348 and later Server 2022, 26100 and later Server 2025;
// a client of build 22000 or later is Windows 11. The edition is kept from
// ProductName ("Datacenter", "Standard Evaluation"). Any other build: as
// ProductName says. probe-guest in the boot image decides the same way
// (bootimg/rootfs/usr/lib/hcimig/probe-guest): keep the two the same.
func WindowsName(product, build, installType string) string {
	p := strings.TrimSpace(product)
	b, _ := strconv.Atoi(strings.TrimSpace(build))
	it := strings.ToLower(strings.TrimSpace(installType))
	if strings.Contains(it, "server") {
		year := ""
		switch {
		case b >= 26100:
			year = "2025"
		case b >= 20348:
			year = "2022"
		case b == 17763:
			year = "2019"
		case b == 14393:
			year = "2016"
		}
		if year == "" {
			return p
		}
		edition := ""
		if strings.Contains(p, "Windows Server") {
			edition = winServerYear.ReplaceAllString(p, "")
		}
		return "Windows Server " + year + edition
	}
	if b >= 22000 && strings.HasPrefix(p, "Windows 10") {
		return "Windows 11" + strings.TrimPrefix(p, "Windows 10")
	}
	return p
}

var winServerYear = regexp.MustCompile(`^(Microsoft )?Windows Server( [0-9]{4}( R2)?)?`)
