package nutanix

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// otherVM: a second VM in the customer's protection domain (made up).
func otherVM() *fVM {
	return &fVM{uuid: "8c3d4e5f-2222-4333-8444-555566667777", name: "app02", power: "on", vcpus: 1, cores: 1, mem: 2048, guest: "Linux",
		disks: []*fDisk{{bus: "scsi", index: 0, vmdisk: "vd-app02-0", data: randData(2<<20, 9)}}}
}

// existingFake: the legacy VM and app02 in the customer's domain
// "pd-finance", which already holds a snapshot of its own (40004).
func existingFake(t *testing.T) (*fake, *Client, func(context.Context, string) (net.Conn, error), *fPD) {
	f, c, dial := pdFake(t)
	f.addVM(otherVM())
	f.mu.Lock()
	d := &fPD{name: "pd-finance", vms: []string{legacyUUID, otherVM().uuid}}
	d.snaps = append(d.snaps, &fPDSnap{id: "40004", sched: "40000", created: time.Now().Add(-time.Hour), vms: d.vms, data: map[string][]byte{}})
	f.pdst().doms[d.name] = d
	f.mu.Unlock()
	return f, c, dial, d
}

func existingPass(t *testing.T, c *Client, dial func(context.Context, string) (net.Conn, error), last bool) *Session {
	t.Helper()
	s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDExisting, LastPass: last, ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// changesDomain: a call that would change the customer's domain itself.
func changesDomain(f *fake) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var bad []string
	for _, cl := range f.calls {
		switch {
		case cl == "POST "+v2Base+"/protection_domains",
			strings.HasSuffix(cl, "/protect_vms"), strings.HasSuffix(cl, "/unprotect_vms"),
			cl == "DELETE "+v2Base+"/protection_domains/pd-finance",
			strings.Contains(cl, "/cron_schedules"),
			cl == "DELETE "+v2Base+"/protection_domains/pd-finance/dr_snapshots/40004":
			bad = append(bad, cl)
		}
	}
	return bad
}

// With "existing", a VM already in a protection domain is read through
// hcimig's own local snapshots in it: nothing else of the domain changes,
// only hcimig's snapshot ids are ever deleted (the domain's own 40004
// never), a restarted reader still finds the snapshot its token names, and
// RemoveKept leaves the domain as it found it.
func TestPDExistingDomain(t *testing.T) {
	f, c, dial, dom := existingFake(t)

	if m, err := c.Inventory(legacyUUID); err != nil || m.ProtectionDomain == nil || m.ProtectionDomain.Name != "pd-finance" ||
		m.ProtectionDomain.VMs != 2 || !m.ProtectionDomain.Usable {
		t.Fatalf("inventory: %+v %v", m.ProtectionDomain, err)
	}
	s1 := existingPass(t, c, dial, false)
	notes := strings.Join(s1.Machine.Notes, "\n")
	if !strings.Contains(notes, ExistingPDWords("pd-finance", 2)) || !strings.Contains(notes, "cover all 2 VMs of it") {
		t.Fatalf("notes do not say which domain: %v", s1.Machine.Notes)
	}
	if s1.Machine.Tracking == nil || !s1.Machine.Tracking.Short || s1.Machine.Tracking.How != PDTrackingHow {
		t.Fatalf("tracking %+v", s1.Machine.Tracking)
	}
	tok1 := map[string]string{}
	for _, sd := range s1.Disks {
		d := sd.(*Disk)
		if !bytes.Equal(readAll(t, d), diskData(f.vms[legacyUUID], d.info.Name)) {
			t.Fatalf("disk %s differs from the snapshot", d.key)
		}
		tok1[d.key] = d.ChangeToken()
		if !strings.HasPrefix(tok1[d.key], tokenPrefixPD+" snap=49864 ") {
			t.Fatalf("token %q", tok1[d.key])
		}
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}

	// Pass 2 in a new reader process (its memory of what it made is
	// gone): the token names hcimig's snapshot, which is found in the
	// domain.
	f.writeDisk(1, 1<<20, bytes.Repeat([]byte{0xab}, 64<<10))
	c2 := connectT(t, f, nil)
	s2 := existingPass(t, c2, dial, false)
	tok2 := map[string]string{}
	for _, sd := range s2.Disks {
		d := sd.(*Disk)
		ext, err := d.ChangedSince(tok1[d.key])
		if err != nil {
			t.Fatalf("disk %s: %v", d.key, err)
		}
		if (d.key == "scsi.0") != (len(ext) == 1) {
			t.Fatalf("disk %s changed %v", d.key, ext)
		}
		tok2[d.key] = d.ChangeToken()
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	// Passes 3 and 4: hcimig's older snapshots go as the keep rules say;
	// 40004 stays.
	for i := 0; i < 2; i++ {
		s := existingPass(t, c2, dial, false)
		for _, sd := range s.Disks {
			d := sd.(*Disk)
			if _, err := d.ChangedSince(tok2[d.key]); err != nil {
				t.Fatalf("pass %d disk %s: %v", i+3, d.key, err)
			}
			tok2[d.key] = d.ChangeToken()
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	got := f.pdInfo()["pd-finance"]
	if len(got) != 1+maxKept || got[0] != "40004" {
		t.Fatalf("the domain holds %v, want 40004 and hcimig's %d newest", got, maxKept)
	}
	if bad := changesDomain(f); len(bad) > 0 {
		t.Fatalf("calls that change the customer's domain: %v", bad)
	}
	if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	vms := len(dom.vms)
	_, there := f.pdst().doms["pd-finance"]
	f.mu.Unlock()
	if !there || vms != 2 || f.pdInfo()["pd-finance"][0] != "40004" {
		t.Fatalf("RemoveKept changed the customer's domain: %v %d", f.pdInfo(), vms)
	}
	if bad := changesDomain(f); len(bad) > 0 {
		t.Fatalf("calls that change the customer's domain: %v", bad)
	}
	checkClean(t, f)
}

// A domain can keep its VMs at another site, too: the new VM has no such copy until
// somebody sets one up.
func TestADomainThatKeepsTheVMAtAnotherSite(t *testing.T) {
	const to = `the Nutanix protection domain "pd-finance" (to site-b)`
	type obj = map[string]interface{}
	for _, tc := range []struct {
		name, want string
		set        func(d *fPD)
	}{
		{"snapshots on this cluster", "", func(d *fPD) {
			d.keeps = obj{"local_max_snapshots": 3, "remote_max_snapshots": obj{}, "remote_retention_period": obj{}}
		}},
		{"none kept there", "", func(d *fPD) { d.keeps = obj{"local_max_snapshots": 3, "remote_max_snapshots": obj{"site-b": 0}} }},
		{"so many snapshots there", to, func(d *fPD) { d.keeps = obj{"remote_max_snapshots": obj{"site-b": 5}} }},
		{"snapshots of so long there", to, func(d *fPD) { d.keeps = obj{"remote_max_snapshots": nil, "remote_retention_period": obj{"site-b": 7}} }},
		{"a form nobody knows", "", func(d *fPD) { d.keeps = obj{"remote_max_snapshots": []string{"site-b"}} }},
		{"metro", to, func(d *fPD) { d.metro = true }},
		{"synchronous", to, func(d *fPD) { d.sync = true }},
		{"another VM's domain", "", func(d *fPD) { d.metro, d.vms = true, nil }},
	} {
		f, c, _, d := existingFake(t)
		f.mu.Lock()
		tc.set(d)
		f.mu.Unlock()
		if m, err := c.Inventory(legacyUUID); err != nil || m.SecondCopy != tc.want {
			t.Errorf("%s: %+v %v", tc.name, m, err)
		}
	}
}

// The VM in a domain hcimig did not make: auto reads a plain snapshot and
// names "existing"; a Metro Availability, synchronous or inactive domain
// is not used with "existing" either. No snapshot is asked of it.
func TestPDExistingRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode PDMode
		set  func(d *fPD)
		why  string
		inv  string
	}{
		{"auto", PDAuto, func(*fPD) {}, `choose "existing"`, ""},
		{"metro", PDExisting, func(d *fPD) { d.metro = true }, "Metro Availability", "Metro Availability"},
		{"sync", PDExisting, func(d *fPD) { d.sync = true }, "replicates synchronously", "replicates synchronously"},
		{"inactive", PDExisting, func(d *fPD) { d.inactive = true }, "not active", "not active"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c, dial, d := existingFake(t)
			f.mu.Lock()
			tc.set(d)
			f.mu.Unlock()
			if tc.inv != "" {
				m, err := c.Inventory(legacyUUID)
				if err != nil || m.ProtectionDomain == nil || m.ProtectionDomain.Usable || !strings.Contains(m.ProtectionDomain.Why, tc.inv) {
					t.Fatalf("inventory: %+v %v", m.ProtectionDomain, err)
				}
			}
			s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: tc.mode, ISCSIDial: dial})
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(s.Machine.Notes, "\n")
			if !strings.Contains(notes, "pd-finance") || !strings.Contains(notes, tc.why) || !strings.Contains(notes, "a plain snapshot was read") {
				t.Fatalf("notes: %v", s.Machine.Notes)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if n := f.count("POST " + v2Base + "/protection_domains/pd-finance/oob_schedules"); n != 0 {
				t.Fatalf("%d snapshots asked of the domain", n)
			}
			if bad := changesDomain(f); len(bad) > 0 {
				t.Fatalf("calls that change the customer's domain: %v", bad)
			}
			if got := f.pdInfo(); len(got) != 1 || len(got["pd-finance"]) != 1 {
				t.Fatalf("domains %v", got)
			}
			checkClean(t, f)
		})
	}
}

// A volume group that is gone answers a GET with 422 and error code 2900
// (seen on AOS 7.3): deleting it counts as done.
func TestVGGoneAs422(t *testing.T) {
	_, c, _ := pdFake(t)
	_, err := c.getVG(context.Background(), "0b1c2d3e-0000-4000-8000-00000000dead")
	if err == nil || !IsStatus(err, 422) || !vgGone(err) {
		t.Fatalf("GET of a missing volume group: %v", err)
	}
	if err := c.deleteVG(context.Background(), "0b1c2d3e-0000-4000-8000-00000000dead", "hcimig-gone", time.Minute); err != nil {
		t.Fatalf("deleting a volume group that is gone: %v", err)
	}
	if vgGone(&APIError{Status: 422, Message: "some other validation error"}) {
		t.Fatal("any 422 taken for gone")
	}
}
