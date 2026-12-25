package hyperv

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// kvp is what Hyper-V has of a guest: each item an object of its class,
// written as XML ("name=value").
func kvp(items ...string) []string {
	var out []string
	for _, it := range items {
		k, v, _ := strings.Cut(it, "=")
		out = append(out, `<INSTANCE CLASSNAME="Msvm_KvpExchangeDataItem"><PROPERTY NAME="Caption" PROPAGATED="true" TYPE="string"></PROPERTY>`+
			`<PROPERTY NAME="Data" TYPE="string"><VALUE>`+v+`</VALUE></PROPERTY><PROPERTY NAME="Description" PROPAGATED="true" TYPE="string"></PROPERTY>`+
			`<PROPERTY NAME="Name" TYPE="string"><VALUE>`+k+`</VALUE></PROPERTY><PROPERTY NAME="Source" TYPE="uint16"><VALUE>2</VALUE></PROPERTY></INSTANCE>`)
	}
	return out
}

// says: what the guest of vm says, as the scripts send it.
func says(vm string, items ...string) map[string]interface{} {
	return map[string]interface{}{"vm": vm, "items": kvp(items...)}
}

var server2022 = []string{"OSName=Windows Server 2022 Standard", "OSVersion=10.0.20348", "OSBuildNumber=20348", "OSMajorVersion=10", "CSDVersion=", "ProductType=3"}

func TestAGuestNamesItsSystem(t *testing.T) {
	for _, c := range []struct {
		items        []string
		name, kernel string
	}{
		{server2022, "Windows Server 2022 Standard", "10.0.20348"},
		{[]string{"OSName=Windows Server 2012 R2 Datacenter", "OSVersion=6.3.9600", "OSBuildNumber=9600", "ProductType=2"}, "Windows Server 2012 R2 Datacenter", "6.3.9600"},
		// The registry's name has the wrong year; the build decides, as for
		// an agent inside the machine.
		{[]string{"OSName=Windows Server 2022 Datacenter", "OSVersion=10.0.26100", "OSBuildNumber=26100", "ProductType=3"}, "Windows Server 2025 Datacenter", "10.0.26100"},
		{[]string{"OSName=Windows 10 Pro", "OSVersion=10.0.22631", "OSBuildNumber=22631", "ProductType=1"}, "Windows 11 Pro", "10.0.22631"},
		{[]string{"OSName=Windows Server 2008 R2 Enterprise", "OSVersion=6.1.7601", "OSBuildNumber=7601", "CSDVersion=Service Pack 1", "ProductType=3"}, "Windows Server 2008 R2 Enterprise Service Pack 1", "6.1.7601"},
		// A Linux: the version of os-release in one piece, and its kernel.
		{[]string{"OSName=AlmaLinux", "OSMajorVersion=9.4", "OSVersion=5.14.0", "OSBuildNumber=5.14.0-427.13.1.el9_4.x86_64"}, "AlmaLinux 9.4", "5.14.0-427.13.1.el9_4.x86_64"},
		{[]string{"OSName=Ubuntu", "OSMajorVersion=22.04", "OSVersion=5.15.0", "OSBuildNumber=5.15.0-105-generic"}, "Ubuntu 22.04", "5.15.0-105-generic"},
		{[]string{"OSName=Kylin Linux Advanced Server", "OSMajorVersion=V10", "OSVersion=4.19.90"}, "Kylin Linux Advanced Server V10", "4.19.90"},
		// Before os-release the parts are whole lines of the release file.
		{[]string{"OSName=SUSE Linux Enterprise Server 11 (x86_64)", "OSMajorVersion=VERSION = 11", "OSBuildNumber=3.0.101-63-default"}, "SUSE Linux Enterprise Server 11 (x86_64)", "3.0.101-63-default"},
		{[]string{"OSName=CentOS release 6.10 (Final)", "OSMajorVersion=", "OSBuildNumber=2.6.32-754.el6.x86_64"}, "CentOS release 6.10 (Final)", "2.6.32-754.el6.x86_64"},
		{[]string{"OSName=R&amp;D Linux", "OSMajorVersion=3"}, "R&D Linux 3", ""},
		{[]string{"OSVersion=10.0.20348"}, "", ""},
		{nil, "", ""},
	} {
		g := psGuest{Items: append(kvp(c.items...), "<INSTANCE", "")}
		if s := g.system(); s.Name != c.name || s.Kernel != c.kernel {
			t.Errorf("%v: %+v", c.items, s)
		}
	}
}

// The list of a host: one question for the names of all its VMs, and a VM whose
// guest says nothing is listed all the same.
func TestTheListHasTheGuestsNames(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.guests = []interface{}{says(strings.ToUpper(vmID), server2022...)}
	c, _ := client(f, &opener{})
	names := func() string {
		t.Helper()
		_, vms, err := c.ListVMs(context.Background())
		if err != nil || len(vms) != 2 {
			t.Fatalf("%+v %v", vms, err)
		}
		b := ""
		for _, v := range vms {
			b += v.Name + "=" + v.System + ";"
		}
		return b
	}
	const want = "erp-hv=Windows Server 2022 Standard;other=;"
	if got := names(); got != want || f.opList() != "list" {
		t.Fatalf("%s (%s)", got, f.opList())
	}
	// Shut down for its final copy, it is the same system.
	f.guests, f.state = nil, "Off"
	if got := names(); got != want {
		t.Fatalf("after the shutdown: %s", got)
	}
	s := scriptList()
	if q, loop := strings.Index(s, "(Get-Guests '')"), strings.Index(s, "foreach($vm in"); strings.Count(s, "Get-Guests") != 2 || q < strings.LastIndex(s, "$out +=") || loop < 0 {
		t.Fatalf("the names must be asked for once, not for every VM:\n%s", s)
	}
}

// A machine is called what its guest says. Where it says nothing, that is a note
// and no failure; once named, it keeps the name while it is off.
func TestAMachineIsNamedByItsGuest(t *testing.T) {
	f := newFake(t, 2, "Off")
	c, _ := client(f, &opener{})
	look := func() (*inventory.Machine, bool) {
		t.Helper()
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		return m, strings.Contains(strings.Join(m.Notes, "\n"), inventory.NotNamed)
	}
	if m, said := look(); inventory.SystemNamed(m.OS) || m.OS != "Hyper-V generation 2 VM" || m.Kernel != "" || !said {
		t.Fatalf("%q %q %v", m.OS, m.Kernel, m.Notes)
	}
	f.guests, f.state = []interface{}{says(vmID, server2022...)}, "Running"
	m, said := look()
	if m.OS != "Windows Server 2022 Standard" || m.Kernel != "10.0.20348" || said {
		t.Fatalf("%q %q %v", m.OS, m.Kernel, m.Notes)
	}
	f.guests, f.state = nil, "Off"
	off, _ := look()
	if a, b := mustJSON(t, m), mustJSON(t, off); a != b {
		t.Fatalf("the shutdown changed the machine:\n%s\n%s", a, b)
	}
	if s := scriptInventory(vmID); strings.Count(s, "WHERE SystemName='"+strings.ToUpper(vmID)+"'") != 1 {
		t.Fatalf("only this VM's guest is asked for:\n%s", s)
	}
}

func mustJSON(t *testing.T, v interface{}) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
