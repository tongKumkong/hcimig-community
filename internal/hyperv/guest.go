package hyperv

import (
	"encoding/xml"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// The name of the system in a VM.
//
// A running guest tells Hyper-V its name and version through the integration
// service "Data Exchange" (a Linux with hv_kvp_daemon). Hyper-V has the answers
// of all VMs in one class. A VM that is off has none, nor has a guest without
// the service: that is no failure, and its copied disks name the system later.

// guestPS: Get-Guests gives the items that name the system of each VM, as
// Hyper-V has them (XML, one object per item). $where is empty for all VMs of
// the host: one question, however many they are. It goes on with the answers
// that came once 20 seconds are over, or when the next one takes that long.
const guestPS = `function Get-Guests($where){
  $r = @(); $t = [Diagnostics.Stopwatch]::StartNew()
  try {
    $q = New-Object System.Management.ManagementObjectSearcher('root\virtualization\v2', ('SELECT SystemName, GuestIntrinsicExchangeItems FROM Msvm_KvpExchangeComponent' + $where))
    $q.Options.Timeout = [TimeSpan]::FromSeconds(20) # for each answer
    foreach($k in $q.Get()){
      $i = @($k.GuestIntrinsicExchangeItems | Where-Object { $_ -match '>(OSName|OSVersion|OSMajorVersion|OSBuildNumber|CSDVersion|ProductType|OSPlatformId)</VALUE>' })
      if($i.Count -gt 0){ $r += @{ vm=[string]$k.SystemName; items=$i } }
      if($t.Elapsed.TotalSeconds -gt 20){ break }
    }
  } catch {}
  $r
}
`

type psGuest struct {
	VM    string       `json:"vm"`
	Items list[string] `json:"items"`
}

// guestOS is what a guest says of its system: its name, and the version of
// its kernel as an agent inside it says it.
type guestOS struct{ Name, Kernel string }

// aVersion: a version number as os-release has it ("9.4", "12", "V10").
var aVersion = regexp.MustCompile(`^[vV]?[0-9][0-9.]*$`)

// items: what Hyper-V has of one VM's guest, by name.
func (g psGuest) items() map[string]string {
	it := map[string]string{}
	for _, s := range g.Items {
		var x struct {
			Properties []struct {
				Name  string `xml:"NAME,attr"`
				Value string `xml:"VALUE"`
			} `xml:"PROPERTY"`
		}
		if xml.Unmarshal([]byte(s), &x) != nil {
			continue
		}
		key, value := "", ""
		for _, p := range x.Properties {
			switch p.Name {
			case "Name":
				key = p.Value
			case "Data":
				value = strings.TrimSpace(p.Value)
			}
		}
		it[key] = value
	}
	return it
}

// silentLinux: the guest is a Linux, which Hyper-V knows without its help
// (OSPlatformId 129), and tells nothing of itself: Hyper-V's daemons (the package
// hyperv-daemons) do not run in it. Seen on Windows Server 2022: the state of the
// backup service is no such sign, it is "OK" as soon as the kernel's driver is loaded.
func (g psGuest) silentLinux() bool {
	it := g.items()
	return it["OSPlatformId"] == "129" && it["OSName"] == ""
}

// system reads the items of one VM. They are named the same for every system
// and do not hold the same: Windows says its registry's ProductName and its
// build, a Linux the NAME and VERSION_ID of os-release (as OSMajorVersion, in
// one piece) and its kernel (as OSBuildNumber).
func (g psGuest) system() guestOS {
	it := g.items()
	name := it["OSName"]
	if name == "" {
		return guestOS{}
	}
	if kind := it["ProductType"]; kind != "" || strings.Contains(strings.ToLower(name), "windows") {
		// 1: a client, 2: a domain controller, 3: any other server.
		install := "Client"
		if kind == "2" || kind == "3" || kind == "" && strings.Contains(name, "Server") {
			install = "Server"
		}
		name = inventory.WindowsName(name, it["OSBuildNumber"], install)
		if sp := it["CSDVersion"]; sp != "" {
			name += " " + sp
		}
		return guestOS{Name: name, Kernel: it["OSVersion"]}
	}
	if v := it["OSMajorVersion"]; aVersion.MatchString(v) && !strings.Contains(name, v) {
		name += " " + v
	}
	kernel := it["OSBuildNumber"]
	if kernel == "" {
		kernel = it["OSVersion"]
	}
	return guestOS{Name: name, Kernel: kernel}
}

// systems: what the guests of one answer say, kept by their VMs' ids in lower
// case. A VM that says nothing now keeps what it said since this program was
// started: it has the same system when it was shut down for its final copy.
func (c *Client) systems(gs []psGuest) func(id string) guestOS {
	c.sysMu.Lock()
	defer c.sysMu.Unlock()
	for _, g := range gs {
		if s := g.system(); s.Name != "" {
			if c.sys == nil {
				c.sys = map[string]guestOS{}
			}
			c.sys[strings.ToLower(g.VM)] = s
		}
	}
	return func(id string) guestOS {
		c.sysMu.Lock()
		defer c.sysMu.Unlock()
		return c.sys[strings.ToLower(id)]
	}
}
