package nutanix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const pdOwner = "bbbb2222"

// pdPass opens the legacy VM for one pass on the protection-domain route.
func pdPass(t *testing.T, c *Client, dial func(context.Context, string) (net.Conn, error), last bool) *Session {
	t.Helper()
	s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, LastPass: last, ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func pdFake(t *testing.T) (*fake, *Client, func(context.Context, string) (net.Conn, error)) {
	f := newFake(t)
	f.snapShape = "real"
	f.addVM(legacyVM())
	dial, _ := iscsiFake(t, f)
	return f, connectT(t, f, nil), dial
}

// The snapshot file rule seen on the real cluster.
func TestPDSnapFile(t *testing.T) {
	for _, tc := range []struct{ live, id, abs, rel string }{
		{"/ctr-a/.acropolis/vmdisk/0e1f2a3b-0000-4000-8000-000000000001", "50007",
			"/ctr-a/.snapshot/07/1234-1700000000000001-50007/.acropolis/vmdisk/0e1f2a3b-0000-4000-8000-000000000001",
			".snapshot/07/1234-1700000000000001-50007/.acropolis/vmdisk/0e1f2a3b-0000-4000-8000-000000000001"},
		{"/ctr-b/.acropolis/vmdisk/x", "49995", "/ctr-b/.snapshot/95/1234-1700000000000001-49995/.acropolis/vmdisk/x", ".snapshot/95/1234-1700000000000001-49995/.acropolis/vmdisk/x"},
	} {
		abs, rel, err := pdSnapFile(tc.live, tc.id, "1234-1700000000000001")
		if err != nil || abs != tc.abs || rel != tc.rel || pdRelative(abs) != rel {
			t.Fatalf("%s: %q %q %v", tc.id, abs, rel, err)
		}
	}
	for _, bad := range [][3]string{
		{"/ctr/.acropolis/vmdisk/x", "7", "1-2"},                    // one digit: never seen
		{"/ctr/.acropolis/vmdisk/x", "49a95", "1-2"},                // not a number
		{"ctr/.acropolis/vmdisk/x", "49995", "1-2"},                 // not absolute
		{"/ctr/.snapshot/95/x/.acropolis/vmdisk/x", "49995", "1-2"}, // a snapshot path
		{"/ctr/.acropolis/vmdisk/x", "49995", ""},                   // no cluster id
	} {
		if _, _, err := pdSnapFile(bad[0], bad[1], bad[2]); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
	if d := pdDirName("0005abcd-1111-2222-0000-00000000abcd::98765", json.Number("1.700000000000001e15")); d != "98765-1700000000000001" {
		t.Fatalf("dir %q", d)
	}
	if d := pdDirName("x::98765", json.Number("")); d != "" {
		t.Fatalf("dir without incarnation %q", d)
	}
	if !isPDName("hcimig-6a1b2c3d-mbbbb2222-pd", legacyUUID) || !isPDName("hcimig-6a1b2c3d-pd", legacyUUID) ||
		isPDName("hcimig-6a1b2c3d-mbbbb2222-20260101T000000Z", legacyUUID) || isPDName("gold-pd", legacyUUID) {
		t.Fatal("isPDName")
	}
}

// Three passes: the first makes the protection domain and reads only the
// regions that hold data; the second and the last read only what changed;
// the last keeps only what it compared with; RemoveKept leaves nothing.
func TestPDThreePasses(t *testing.T) {
	f, c, dial := pdFake(t)
	// A part of scsi.0 that was never written.
	f.mu.Lock()
	zero := f.vms[legacyUUID].disks[1].data[4<<20 : 8<<20]
	for i := range zero {
		zero[i] = 0
	}
	// Each snapshot shows up only after a few lists, then pending once
	// (seen: 25-35 s after the request).
	f.pdst().hidden, f.pdst().pending = 3, 1
	f.mu.Unlock()

	s1 := pdPass(t, c, dial, false)
	name := pdName(legacyUUID, pdOwner)
	if got := f.pdInfo(); len(got) != 1 || len(got[name]) != 1 {
		t.Fatalf("protection domains after the first open: %v", got)
	}
	notes := strings.Join(s1.Machine.Notes, "\n")
	if !strings.Contains(notes, "read from a snapshot of its own protection domain "+name+", which hcimig made") || !strings.Contains(notes, "snapshot 49864 of protection domain") {
		t.Fatalf("route not said: %v", s1.Machine.Notes)
	}
	if s1.Machine.Tracking == nil || !s1.Machine.Tracking.Short || s1.Machine.Tracking.How != PDTrackingHow {
		t.Fatalf("tracking %+v", s1.Machine.Tracking)
	}
	if f.count("POST "+v2Base+"/snapshots") != 0 || f.count("POST "+v2Base+"/images") != 0 {
		t.Fatalf("a plain snapshot or image was made: %v", f.calls)
	}
	tok1 := map[string]string{}
	for _, sd := range s1.Disks {
		d := sd.(*Disk)
		if d.blk == nil {
			t.Fatalf("disk %s not read over iSCSI", d.key)
		}
		if !bytes.Equal(readAll(t, d), diskData(f.vms[legacyUUID], d.info.Name)) {
			t.Fatalf("disk %s differs from the snapshot", d.key)
		}
		tok := d.ChangeToken()
		if !strings.HasPrefix(tok, tokenPrefixPD+" snap=49864 ") {
			t.Fatalf("token %q", tok)
		}
		tok1[d.key] = tok
		ext, ok := d.Allocated()
		if !ok {
			t.Fatalf("disk %s: no allocated regions", d.key)
		}
		var sum int64
		for _, e := range ext {
			sum += e.Length
		}
		want := d.size
		if d.key == "scsi.0" {
			want -= 4 << 20
		}
		if sum != want {
			t.Fatalf("disk %s: %d bytes allocated, want %d (%v)", d.key, sum, want, ext)
		}
	}
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	if got := f.pdInfo()[name]; len(got) != 1 {
		t.Fatalf("pass 1's snapshot not kept: %v", got)
	}

	// Pass 2: 64 KiB written on scsi.0 only.
	f.writeDisk(1, 1<<20, bytes.Repeat([]byte{0xab}, 64<<10))
	s2 := pdPass(t, c, dial, false)
	if s2.KeptSnapshot() == "" {
		t.Fatal("no kept snapshot in pass 2")
	}
	tok2 := map[string]string{}
	for _, sd := range s2.Disks {
		d := sd.(*Disk)
		ext, err := d.ChangedSince(tok1[d.key])
		if err != nil {
			t.Fatalf("disk %s: %v", d.key, err)
		}
		want := []transfer.Extent{}
		if d.key == "scsi.0" {
			want = []transfer.Extent{{Offset: 1 << 20, Length: 64 << 10}}
		}
		if len(ext) != len(want) || (len(ext) > 0 && ext[0] != want[0]) {
			t.Fatalf("disk %s changed %v, want %v", d.key, ext, want)
		}
		if _, ok := d.Allocated(); ok {
			t.Fatalf("disk %s: allocated regions asked although the changes are known", d.key)
		}
		// A pass that reads the whole disk all the same (the compare before
		// a cutover) gets them when it asks.
		if ext, ok := d.AllocatedForFull(); !ok || len(ext) == 0 {
			t.Fatalf("disk %s: no allocated regions for a pass that reads everything: %v %v", d.key, ext, ok)
		}
		if !bytes.Equal(readAll(t, d), diskData(f.vms[legacyUUID], d.info.Name)) {
			t.Fatalf("disk %s differs", d.key)
		}
		tok2[d.key] = d.ChangeToken()
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	if got := f.pdInfo()[name]; len(got) != 2 {
		t.Fatalf("after pass 2 the domain holds %v, want pass 1's and pass 2's", got)
	}

	// The last pass: 4 KiB on sata.0.
	f.writeDisk(2, 512<<10, bytes.Repeat([]byte{0xcd}, 4096))
	// The source was shut down for the cutover: the record serves a VM that is
	// off as well.
	f.mu.Lock()
	f.vms[legacyUUID].power = "off"
	f.mu.Unlock()
	s3 := pdPass(t, c, dial, true)
	for _, sd := range s3.Disks {
		d := sd.(*Disk)
		if d.ChangeToken() != "" {
			t.Fatalf("the last pass gives a token")
		}
		ext, err := d.ChangedSince(tok2[d.key])
		if err != nil {
			t.Fatalf("disk %s: %v", d.key, err)
		}
		if (d.key == "sata.0") != (len(ext) == 1) {
			t.Fatalf("disk %s changed %v", d.key, ext)
		}
	}
	if err := s3.Close(); err != nil {
		t.Fatal(err)
	}
	if got := f.pdInfo()[name]; len(got) != 1 || got[0] != "49884" {
		t.Fatalf("after the last pass the domain holds %v, want only pass 2's (49884)", got)
	}
	if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil {
		t.Fatal(err)
	}
	if got := f.pdInfo(); len(got) != 0 {
		t.Fatalf("left after RemoveKept: %v", got)
	}
	checkClean(t, f)
}

// A backup product keeps its snapshot of the VM in the domain that the VM is in,
// so in hcimig's. It is not hcimig's to delete, and Prism does not delete a domain
// that holds one: the VM leaves the domain at once, and the domain goes when the
// other snapshot has.
func TestPDDomainWithSomebodyElsesSnapshot(t *testing.T) {
	f, c, dial := pdFake(t)
	name := pdName(legacyUUID, pdOwner)
	tok := map[string]string{}
	pass := func(c *Client, changed bool) {
		t.Helper()
		s := pdPass(t, c, dial, false)
		for _, sd := range s.Disks {
			d := sd.(*Disk)
			if changed {
				if _, err := d.ChangedSince(tok[d.key]); err != nil {
					t.Fatalf("disk %s: %v", d.key, err)
				}
			}
			tok[d.key] = d.ChangeToken()
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	pass(c, false)
	f.mu.Lock()
	dom := f.pdst().doms[name]
	// The hcimig before this one asked for seven days exactly.
	dom.snaps[0].life = 7 * 24 * time.Hour
	dom.snaps = append(dom.snaps, &fPDSnap{id: "70001", created: time.Now(), life: 30 * 24 * time.Hour, vms: []string{legacyUUID}})
	f.mu.Unlock()
	// Two copies by a reader that was started again: the older snapshot is
	// known by the change token, and goes when it is not needed any more.
	c = connectT(t, f, nil)
	pass(c, true)
	pass(c, true)
	pass(c, true)
	if got := strings.Join(f.pdInfo()[name], " "); !strings.Contains(got, "70001") || strings.Contains(got, "49864") || strings.Count(got, " ") != 2 {
		t.Fatalf("the domain holds %s", got)
	}

	// The end, by the manager: another process.
	c = connectT(t, f, nil)
	err := c.RemoveKept(context.Background(), legacyUUID, pdOwner)
	if err == nil || !strings.Contains(err.Error(), HeldText) || !strings.Contains(err.Error(), "until "+time.Now().Add(30*24*time.Hour).Format("2006-01-02")) {
		t.Fatalf("said: %v", err)
	}
	f.mu.Lock()
	vms := len(dom.vms)
	f.mu.Unlock()
	if got := f.pdInfo()[name]; vms != 0 || len(got) != 1 || got[0] != "70001" {
		t.Fatalf("%d VMs in the domain, snapshots %v", vms, got)
	}
	// The backup product took its snapshot away.
	f.mu.Lock()
	dom.snaps = nil
	f.mu.Unlock()
	if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil || len(f.pdInfo()) != 0 {
		t.Fatalf("%v, left: %v", err, f.pdInfo())
	}
}

// A token of another route is refused: the whole disk is compared.
func TestPDTokenOfOtherRoute(t *testing.T) {
	f, c, dial := pdFake(t)
	s := pdPass(t, c, dial, false)
	defer s.Close()
	d := s.Disks[0].(*Disk)
	for _, tok := range []string{
		changeToken{snap: "aaaa", disk: d.key, vmdisk: d.liveVMDisk, size: d.size}.String(),
		"nutanix-crt2 rp=r vmrp=v drp=d disk=" + d.key + " vmdisk=" + d.liveVMDisk + " size=1",         // the dropped Prism Central route's
		changeToken{pd: true, snap: "99999", disk: d.key, vmdisk: d.liveVMDisk, size: d.size}.String(), // not kept
		d.ChangeToken(), // its own
	} {
		if _, err := d.ChangedSince(tok); err == nil {
			t.Fatalf("token %q accepted", tok)
		}
	}
	_ = f
}

// Option off: no protection-domain call besides the list every open made
// already.
func TestPDOffAsToday(t *testing.T) {
	f, c, dial := pdFake(t)
	s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, cl := range f.calls {
		if strings.Contains(cl, "/protection_domains") && cl != "GET "+v2Base+"/protection_domains" {
			t.Fatalf("protection-domain call with the option off: %s", cl)
		}
	}
	if f.count("GET "+v2Base+"/protection_domains") != 1 {
		t.Fatalf("%d lists", f.count("GET "+v2Base+"/protection_domains"))
	}
	for _, sd := range s.Disks {
		if _, ok := sd.(*Disk).Allocated(); ok {
			t.Fatal("allocated regions off the protection-domain route")
		}
	}
}

// Each failure on the way makes the pass read as without the option, says
// why, and leaves no snapshot of its own in the domain.
func TestPDFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		set       func(f *fake)
		noDomain  bool // no domain is made at all
	}{
		{"already in a domain", `already in protection domain "pd-gold"`, func(f *fake) {
			f.pds = []map[string]interface{}{{"name": "pd-gold", "active": true, "vms": []map[string]interface{}{{"vm_id": legacyUUID, "vm_name": "web01"}}}}
		}, true},
		{"create refused", "making protection domain", func(f *fake) { f.pdst().refuse = "create" }, true},
		{"protect refused", "adding the VM to protection domain", func(f *fake) { f.pdst().refuse = "protect" }, false},
		{"snapshot refused", "asking protection domain", func(f *fake) { f.pdst().refuse = "oob" }, false},
		{"snapshot never shows", "was not available after", func(f *fake) { f.pdst().never = true }, false},
		{"no alerts either", "was not available after", func(f *fake) { f.pdst().never, f.pdst().noAlerts = true, true }, false},
		{"snapshot stays pending", "state PENDING", func(f *fake) { f.pdst().pending = 1000 }, false},
		{"no cluster id", "did not report its id", func(f *fake) { f.noID = true }, false},
		{"volume group refused", "reading the snapshot over iSCSI", func(f *fake) { f.vgFail = "kPermissionDenied" }, false},
		{"no data services ip", "no iSCSI Data Services IP", func(f *fake) { f.dsip = "" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.snapShape = "real"
			f.addVM(legacyVM())
			dial, _ := iscsiFake(t, f)
			f.mu.Lock()
			tc.set(f)
			f.mu.Unlock()
			c := connectT(t, f, nil)
			s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, ISCSIDial: dial, TaskTimeout: 50 * time.Millisecond})
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(s.Machine.Notes, "\n")
			if !strings.Contains(notes, "changes were not tracked through a protection domain for this copy") || !strings.Contains(notes, tc.why) {
				t.Fatalf("fallback not said with %q: %v", tc.why, s.Machine.Notes)
			}
			if s.pdRoute || f.count("POST "+v2Base+"/snapshots") != 1 {
				t.Fatalf("not read through a plain snapshot: %v", f.calls)
			}
			for _, sd := range s.Disks {
				if sd.(*Disk).ChangeToken() != "" {
					t.Fatal("a token on the fallback (without tracking)")
				}
				if !bytes.Equal(readAll(t, sd), diskData(f.vms[legacyUUID], sd.Info().Name)) {
					t.Fatalf("disk %s differs", sd.Info().Name)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			got := f.pdInfo()
			for n, l := range got {
				if len(l) != 0 {
					t.Fatalf("domain %s keeps snapshots %v after a fallback", n, l)
				}
			}
			if tc.noDomain && len(got) != 0 {
				t.Fatalf("a domain was made: %v", got)
			}
			checkClean(t, f)
			if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil {
				t.Fatal(err)
			}
			if len(f.pdInfo()) != 0 {
				t.Fatalf("left after RemoveKept: %v", f.pdInfo())
			}
		})
	}
}

// A cluster that cannot snapshot a VM through a protection domain says so in an
// alert of the domain: that ends the waiting at once, an alert from before does
// not, and the final copy does not ask again. A copy that got through ends that.
func TestPDSnapshotCannotBeMade(t *testing.T) {
	f, c, dial := pdFake(t)
	st := f.pdst()
	open := func(final bool) *Session {
		t.Helper()
		s, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, ISCSIDial: dial, LastPass: final, TaskTimeout: time.Minute})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	asked := func() int {
		return f.count("POST " + v2Base + "/protection_domains/" + pdName(legacyUUID, pdOwner) + "/oob_schedules")
	}
	f.set(func() {
		st.raise("an old one about {vm_name}", "web01")
		st.never, st.alert = true, "{vm_name} has a virtual TPM"
	})
	c.alertGrace = 50 * time.Millisecond
	t0 := time.Now()
	s := open(false)
	if n := strings.Join(s.Machine.Notes, "\n"); s.pdRoute || !strings.Contains(n, "raised an alert: Snapshot failed: web01 has a virtual TPM") || strings.Contains(n, "an old one") {
		t.Fatalf("notes: %s", n)
	}
	if d := time.Since(t0); d > 20*time.Second {
		t.Fatalf("waited %s", d)
	}
	if n := asked(); n != 1 {
		t.Fatalf("asked for %d snapshots", n)
	}
	s = open(true)
	if n := strings.Join(s.Machine.Notes, "\n"); asked() != 1 || !strings.Contains(n, "a final copy does not try again") {
		t.Fatalf("the final copy asked again (%d); notes: %s", asked(), n)
	}
	f.set(func() { st.never, st.alert = false, "" })
	if s = open(false); !s.pdRoute {
		t.Fatalf("not tried again: %v", s.Machine.Notes)
	}
	if s = open(true); !s.pdRoute {
		t.Fatalf("the final copy still skips it: %v", s.Machine.Notes)
	}
}

// An alert about something else, in the moment in which the snapshot is made (that
// the domain has no schedule, for one), does not end the wait for it.
func TestPDSnapshotComesInSpiteOfAnAlert(t *testing.T) {
	f, c, dial := pdFake(t)
	f.set(func() { f.pdst().alert, f.pdst().hidden = "{vm_name} is in a domain without a schedule", 6 })
	s := pdPass(t, c, dial, false)
	if !s.pdRoute {
		t.Fatalf("notes: %v", s.Machine.Notes)
	}
	s.Close()
}

// A changed-regions failure: that disk is compared whole, the pass goes on.
func TestPDRegionsFail(t *testing.T) {
	f, c, dial := pdFake(t)
	s1 := pdPass(t, c, dial, false)
	tok := s1.Disks[0].(*Disk).ChangeToken()
	s1.Close()
	s2 := pdPass(t, c, dial, false)
	defer s2.Close()
	f.failNext("POST", v3Base+"/data/changed_regions", 400, 1, `{"message_list":[{"message":"kInvalidValue"}]}`)
	if _, err := s2.Disks[0].(*Disk).ChangedSince(tok); err == nil {
		t.Fatal("a refused answer accepted")
	}
	// Live file paths are refused by the cluster, as seen.
	if _, _, err := c.changedRegions(context.Background(), "/default-container/.acropolis/vmdisk/vd-scsi-0", "", 1<<20); err == nil || !IsStatus(err, 400) {
		t.Fatalf("a live path: %v", err)
	}
}

// Leftovers: with the option off, this manager's domain of an earlier run
// goes (snapshots, VM, domain, even when the delete answers as seen);
// another manager's stops the pass; a domain with this VM's prefix that
// holds another VM is left alone.
func TestPDLeftovers(t *testing.T) {
	f, c, dial := pdFake(t)
	s := pdPass(t, c, dial, false)
	s.Close()
	f.mu.Lock()
	f.pdst().quirk = true
	f.mu.Unlock()
	s2, err := c.Open(legacyUUID, Options{Owner: pdOwner, ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	s2.Close()
	if got := f.pdInfo(); len(got) != 0 {
		t.Fatalf("an earlier run's domain stayed: %v", got)
	}

	// Another manager's.
	f.mu.Lock()
	f.pdst().doms["hcimig-6a1b2c3d-mcccc3333-pd"] = &fPD{name: "hcimig-6a1b2c3d-mcccc3333-pd", vms: []string{legacyUUID}}
	f.mu.Unlock()
	_, err = c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, ISCSIDial: dial})
	var om *OtherManagerError
	if !errors.As(err, &om) || om.Owner != "cccc3333" {
		t.Fatalf("another manager's domain: %v", err)
	}
	if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); !errors.As(err, &om) {
		t.Fatalf("RemoveKept with another manager's domain: %v", err)
	}
	if len(f.pdInfo()) != 1 {
		t.Fatal("another manager's domain was touched")
	}

	// A domain of our name that holds another VM: never used or removed.
	f.mu.Lock()
	delete(f.pdst().doms, "hcimig-6a1b2c3d-mcccc3333-pd")
	other := legacyVM()
	other.uuid, other.name = "6a1b2c3d-9999-4000-8000-000000000009", "web02"
	f.vms[other.uuid] = other
	f.pdst().doms[pdName(legacyUUID, pdOwner)] = &fPD{name: pdName(legacyUUID, pdOwner), vms: []string{other.uuid}}
	f.mu.Unlock()
	s3, err := c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(s3.Machine.Notes, "\n"), "also holds web02") {
		t.Fatalf("not said: %v", s3.Machine.Notes)
	}
	s3.Close()
	if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil {
		t.Fatal(err)
	}
	if got := f.pdInfo(); len(got) != 1 {
		t.Fatalf("the domain holding another VM was touched: %v", got)
	}
}

// The fake refuses an absolute path to clone, as the real one does.
func TestPDFakeRefusesAbsolutePath(t *testing.T) {
	f, c, _ := pdFake(t)
	body := map[string]interface{}{"name": "x", "disk_list": []map[string]interface{}{{"index": 0, "clone_config": map[string]interface{}{
		"disk_address": map[string]interface{}{"ndfs_filepath": "/default-container/.snapshot/64/" + fakePDDir + "-49864/.acropolis/vmdisk/vd-scsi-0"}, "storage_container_uuid": "ctr-1"}}}}
	if _, err := c.startTask(context.Background(), "POST", "/volume_groups", body); err == nil || !strings.Contains(err.Error(), "expected relative path") {
		t.Fatalf("absolute path: %v", err)
	}
	_ = f
}

// Seen at a site (AOS 7.3.0.6, 2026-12-09): the delete of hcimig's domain
// answered 204 and the domain was still listed right after, so the manager
// warned that it "could not be removed" although Prism removed it. A deleted
// domain is asked for again for a while, a domain Prism marks as being
// removed counts as gone, and one that stays listed is still an error.
func TestPDDeleteStaysListedForAWhile(t *testing.T) {
	oldWait, oldEvery := pdGoneWait, pdGoneEvery
	pdGoneWait, pdGoneEvery = 2*time.Second, 5*time.Millisecond
	defer func() { pdGoneWait, pdGoneEvery = oldWait, oldEvery }()
	for _, tc := range []struct {
		name   string
		linger int
		marked bool
		ok     bool
	}{
		{"listed three more times, then gone", 3, false, true},
		{"marked for removal", 1000, true, true},
		{"stays listed", 100000, false, false},
	} {
		f, c, dial := pdFake(t)
		s := pdPass(t, c, dial, false)
		s.Close()
		f.mu.Lock()
		st := f.pdst()
		st.linger, st.marked = tc.linger, tc.marked
		var p *fPD
		for _, d := range st.doms {
			p = d
		}
		f.mu.Unlock()
		if p == nil {
			t.Fatalf("%s: the pass left no domain to remove", tc.name)
		}
		if tc.ok {
			pdGoneWait = 2 * time.Second
		} else {
			pdGoneWait = 50 * time.Millisecond
		}
		q, err := c.getPD(context.Background(), p.name)
		if err != nil {
			t.Fatal(err)
		}
		err = c.dropPD(context.Background(), *q, legacyUUID, func(string, ...interface{}) {})
		if tc.ok && err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !tc.ok && (err == nil || !strings.Contains(err.Error(), "still listed")) {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}
