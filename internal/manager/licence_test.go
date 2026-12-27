package manager

import (
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// Of a licence that a file tells of, each case has a sentence of its own, and there is
// one button in the most common one. After the cutover the report asks only for what is
// still wrong then.
func TestALicenceIsToldByWhatItIsBoundTo(t *testing.T) {
	flex := func(h ...inventory.LicenceHost) []inventory.Role {
		return inventory.GuestFacts{ProductType: "ServerNT", Procs: []string{"lmgrd"}, LicenceHosts: h}.Roles()
	}
	mac := func(v string) inventory.LicenceHost {
		return inventory.LicenceHost{Kind: inventory.LicenceMAC, Value: v}
	}
	for name, c := range map[string]struct {
		hosts []inventory.LicenceHost
		keep  bool
		line  string // of the check before starting ("": nothing is said)
		bound string // its row in the dialog ("-": none)
		why   bool   // the MAC addresses are proposed
		point string
	}{
		"a card's address":        {[]inventory.LicenceHost{mac("00:50:56:00:00:02")}, false, "is bound to the MAC address of its network card Ethernet1 (00:50:56:00:00:02)", "card", true, "licence.mac:FlexNet"},
		"the same, kept":          {[]inventory.LicenceHost{mac("00:50:56:00:00:02")}, true, "is bound to the MAC address of its network card Ethernet1", "-", true, ""},
		"another address":         {[]inventory.LicenceHost{mac("00:50:56:00:00:09")}, true, "bound to the MAC address 00:50:56:00:00:09, which none of its copied network cards has", "mac", false, "licence.mac:FlexNet"},
		"one of three servers":    {[]inventory.LicenceHost{mac("00:50:56:00:00:09"), mac("00:50:56:00:00:01")}, false, "network card Ethernet0", "card", true, "licence.mac:FlexNet"},
		"the old platform":        {[]inventory.LicenceHost{{Kind: inventory.LicenceVM}}, false, "is bound to the machine itself or to its platform, so the new VM cannot use it", "place", false, "licence.new:FlexNet"},
		"its name":                {[]inventory.LicenceHost{{Kind: inventory.LicenceStays}}, false, "", "-", false, ""},
		"a key":                   {[]inventory.LicenceHost{{Kind: inventory.LicenceKey}}, false, "is bound to a licence key that has to be plugged in (FLEXID)", "key", false, "licence.key:FlexNet"},
		"something else":          {[]inventory.LicenceHost{{Kind: inventory.LicenceOther}}, false, "(program lmgrd): its licences are usually bound to this machine", "", false, "licence.service:licence service (FlexNet)"},
		"a file nobody could see": {nil, false, "Those that are bound to the MAC addresses alone go on when the new VM gets the same ones", "", false, "licence.service:licence service (FlexNet)"},
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := testManager(t)
			j, src := agentRig(t, m, inventory.Machine{Roles: flex(c.hosts...)}, Job{KeepMAC: c.keep, SourceAfter: "shutdown"})
			m.mu.Lock()
			defer m.mu.Unlock()
			if n := preflightLines(j, "licence"); (n != 0) != (c.line != "") || n > 1 || c.line != "" && preflightLines(j, c.line) != 1 {
				t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
			}
			k := m.cutoverCheckOf(j)
			r := dialogRow(k.Roles, inventory.RoleLicence)
			if (r == nil) != (c.bound == "-") || r != nil && r.Bound != c.bound {
				t.Errorf("the dialog: %+v", k.Roles)
			}
			if r != nil && c.bound == "" && !strings.Contains(r.Note, "whether they have to be released here first. If so, do that before the cutover, or leave this machine running") {
				t.Errorf("the moment: %s", r.Note)
			}
			if f := k.KeepMACFor; (f != nil) != c.why || f != nil && (f.On != c.keep || f.Why != "licence" || f.What != "FlexNet" || f.By != "settings" || f.MAC == "") {
				t.Errorf("the same MAC addresses: %+v", f)
			}
			see := "licence (FlexNet)"
			if c.bound == "-" || c.bound == "card" { // nothing to see to; a note with a button
				see = ""
			}
			if got := m.aheadViewOf(j).SeeTo; got != see {
				t.Errorf("its page: %q, want %q", got, see)
			}
			points, notes := openKeys(m, j)
			got := ""
			for _, p := range points {
				if strings.HasPrefix(p, "licence") {
					got += p
				}
			}
			if got != c.point || contains(notes, "licence") != (c.point == "") {
				t.Errorf("left to do: %q, want %q; notes %v", got, c.point, notes)
			}
			if c.point == "licence.mac:FlexNet" { // somebody set the address on the platform
				for _, h := range c.hosts {
					j.VM = &dest.VM{ID: "1", MACs: append([]string{"FE-FC-FE-00-00-01"}, strings.ToUpper(h.Value))}
				}
				if points, _ := openKeys(m, j); contains(points, c.point) {
					t.Error("the new VM has the address, and it is still asked for")
				}
			}
			// Before it is set up its page names the licence whatever it is bound to: no
			// note there says that the MAC addresses are needed.
			if see == "" && c.line != "" {
				see = "licence (FlexNet)"
			}
			if got := m.seeToOf(src); got != "" {
				t.Errorf("a source with a migration: %q", got)
			}
			delete(m.Jobs, j.ID)
			if got := m.seeToOf(src); got != see {
				t.Errorf("the page of a machine that is not set up: %q, want %q", got, see)
			}
		})
	}
}

// What a licence is bound to can become known after its service was told (an agent that
// was updated): it is told once more, exactly.
func TestALicenceIsToldAgainOnceItsFileIsRead(t *testing.T) {
	m, _ := testManager(t)
	facts := inventory.GuestFacts{Procs: []string{"lmgrd"}}
	j, n := agentRig(t, m, inventory.Machine{Roles: facts.Roles()}, Job{})
	facts.LicenceHosts = []inventory.LicenceHost{{Kind: inventory.LicenceMAC, Value: "00:50:56:00:00:01"}}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := *n.Machine
	c.Roles = facts.Roles()
	n.Machine = &c
	for i := 0; i < 2; i++ {
		m.rolesFromSource(j, n, false)
	}
	if preflightLines(j, "usually bound to this machine") != 1 || preflightLines(j, "network card Ethernet0") != 1 {
		t.Errorf("the check before starting:\n%s", strings.Join(j.Log, "\n"))
	}
}

// A licence whose key is seen, beside a service that is no key's: the service is told.
func TestAKeyHidesOnlyItsOwnService(t *testing.T) {
	l := []inventory.Attached{aKey}
	for names, want := range map[string]bool{"Sentinel": false, "CodeMeter": false, "SolidWorks Licensing Service": true, "Sentinel, SolidWorks Licensing Service": true} {
		r := inventory.Role{Kind: inventory.RoleLicence, Name: names, Evidence: "service x"}
		if got := licenceLine(r, nil, l) != ""; got != want {
			t.Errorf("%s with a key: said %v", names, got)
		}
		if licenceLine(r, nil, nil) == "" {
			t.Errorf("%s without a key: nothing is said", names)
		}
	}
	// A key that a licence file tells of: as a licence only where no key is seen.
	m, _ := testManager(t)
	r := inventory.Role{Kind: inventory.RoleLicence, Name: "FlexNet", Hosts: []inventory.LicenceHost{{Kind: inventory.LicenceKey}}}
	for _, seen := range [][]inventory.Attached{nil, l} {
		var left reportMachine
		m.licenceLeft(&Job{Attached: seen}, r, &left)
		if said := licenceLine(r, nil, seen) != ""; said != (seen == nil) || len(left.LicenceNeed) != 0 != said || left.Licence != "" {
			t.Errorf("a key in the licence file, seen %v: said %v, left to do %v %q", seen, said, left.LicenceNeed, left.Licence)
		}
	}
	// A bond: the address of the bond is that of one of its cards; one that the system
	// gives a card itself is on the new VM too.
	mc := &inventory.Machine{NICs: []inventory.NIC{{Name: "eth1", MAC: "00:50:56:00:00:02", UsedMAC: "00:50:56:00:00:01"}, {Name: "eth0", MAC: "00:50:56:00:00:01", UsedMAC: "00:50:56:00:00:01"}, {Name: "eth2", MAC: "00:50:56:00:00:03", UsedMAC: "02:00:00:00:00:03"}}}
	if b := macBound("00:50:56:00:00:01", mc); b.To != boundCard || b.Card != "eth0" {
		t.Errorf("a bond: %+v", b)
	}
	if b := macBound("02:00:00:00:00:03", mc); b.To != inventory.LicenceStays {
		t.Errorf("an address of the system's own: %+v", b)
	}
	// A VM on HCI gets no addresses from hcimig.
	hci := &inventory.Machine{BootImage: true, Disks: []inventory.Disk{{Model: "SANGFOR VDISK"}}, NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:01"}}}
	r.Hosts = []inventory.LicenceHost{{Kind: inventory.LicenceMAC, Value: "00:50:56:00:00:01"}}
	if s := licenceLine(r, hci, nil); !strings.HasSuffix(s, ". Set it on the platform after the cutover, while this machine is off") {
		t.Error(s)
	}
	if s := licenceLine(inventory.Role{Kind: inventory.RoleLicence, Name: "CodeMeter"}, hci, nil); !strings.HasSuffix(s, "when the new VM gets the same ones") {
		t.Error(s)
	}
}

// Where hcimig cannot give the addresses, a person is told to do it on the platform.
func TestTheSameMACAddressesWhereHcimigCannotGiveThem(t *testing.T) {
	m, _ := testManager(t)
	h := inventory.LicenceHost{Kind: inventory.LicenceMAC, Value: "00:50:56:00:00:01"}
	j, _ := agentRig(t, m, inventory.Machine{Roles: inventory.GuestFacts{Procs: []string{"lmgrd"}, LicenceHosts: []inventory.LicenceHost{h}}.Roles()}, Job{})
	m.mu.Lock()
	m.HCISources = map[string]*HCISource{"h1": {ID: "h1", Name: "app1", MACs: []string{"00:50:56:00:00:01"}, State: hsRestored}}
	if by := m.keepMACOf(j).By; by != "platform" {
		t.Errorf("a source on HCI: by %s", by)
	}
	m.HCISources = nil
	m.Dests["d"].Driver, j.VM = "manual", &dest.VM{ID: "1"}
	if by := m.keepMACOf(j).By; by != "platform" {
		t.Errorf("a VM made by hand: by %s", by)
	}
	m.Dests["d"].Driver, j.VM = "auto-test", nil
	m.mu.Unlock()
	if err := m.Action(j.ID, "settings", `{"keep_mac": true}`); err != nil || !m.keepMACOf(j).On {
		t.Errorf("the button: %v", err)
	}
}
