package vmware

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/vmware/nfc"
)

var version0 = fmt.Errorf("NFC (esx01.example:902): %w: it answers version 0", nfc.ErrOldHost)

func (f *fakeVC) esxi(host, version, build string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.extra[host] == nil {
		f.extra[host] = map[string]string{}
	}
	f.extra[host]["summary.config.product"] = val("AboutInfo", "<name>VMware ESXi</name><version>"+version+"</version><build>"+build+"</build>")
	f.extra[host]["config.product.version"] = val("xsd:string", version)
	f.extra[host]["config.product.build"] = val("xsd:string", build)
}

// A real ESXi 6.5 answered NFC version 0. A VM there that only NFC can read was
// promised a copy, given change tracking or a snapshot, and then failed with
// the advice to open a port that was open. It is asked first now, once.
func TestAnOldHostIsToldBeforeTheVMIsTouched(t *testing.T) {
	for _, tc := range []struct{ power, snap string }{{"poweredOn", "before patching"}, {"poweredOff", "before patching"}, {"poweredOn", ""}, {"poweredOff", ""}} {
		f, vm, data, nf, c := chainVM(t, tc.power, tc.snap)
		f.esxi("host-9", "6.5.0", "17167537")
		nf.refuse = version0
		was := len(vm.snaps)
		_, err := c.Open("vm-1", Options{EnableCBT: true, ResetCBT: true})
		refused := c.WouldRefuse("vm-1", Options{}, false)
		if err == nil || refused == nil || refused.Error() != err.Error() {
			t.Fatalf("%+v: opened: %v, before a cutover: %v", tc, err, refused)
		}
		m, ierr := c.Inventory("vm-1")
		if ierr != nil {
			t.Fatal(ierr)
		}
		notes := strings.Join(m.Notes, "\n")
		for _, said := range []string{err.Error(), notes} {
			for _, want := range []string{"esx01.example (ESXi 6.5.0 build 17167537) is too old", "the agent inside it, the boot image", "ESXi 6.7 or later", "a full clone"} {
				if !strings.Contains(said, want) {
					t.Fatalf("%+v: %q is missing in: %s", tc, want, said)
				}
			}
			if strings.Contains(said, "Delete All") != (tc.snap != "") || strings.Contains(said, "902") || strings.Contains(said, "copied as it is") {
				t.Fatalf("%+v: %s", tc, said)
			}
		}
		if len(f.created) != 0 || len(vm.snaps) != was || vm.cbtAsked != 0 || vm.cbtOff != 0 || nf.looks != 1 {
			t.Fatalf("%+v: created %v, left %+v, tracking %d %d, asked %d times", tc, f.created, vm.snaps, vm.cbtAsked, vm.cbtOff, nf.looks)
		}
		// The host was updated: it is asked again.
		f.esxi("host-9", "8.0.3", "24022510")
		nf.refuse = nil
		s, err := c.Open("vm-1", Options{})
		if err != nil {
			t.Fatalf("%+v: after an update: %v", tc, err)
		}
		if d := s.Disks[0]; !bytes.Equal(readAll(t, d), data[d.Info().Name[len(d.Info().Name)-1]-'1']) {
			t.Fatalf("%+v: other bytes", tc)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// A port that is closed is told before the snapshot too, with the advice for a
// port, and is not remembered.
func TestAClosedPortIsToldBeforeTheSnapshot(t *testing.T) {
	f, _, _, nf, c := chainVM(t, "poweredOn", "before patching")
	nf.refuse = fmt.Errorf("%w: esx01.example: i/o timeout. To do: open TCP port 902 from this machine to the ESXi hosts", nfc.ErrConnect)
	_, err := c.Open("vm-1", Options{})
	if !errors.Is(err, nfc.ErrConnect) || !strings.Contains(err.Error(), "open TCP port 902") || strings.Contains(err.Error(), "too old") || len(f.created) != 0 {
		t.Fatalf("%v, created %v", err, f.created)
	}
	f.esxi("host-9", "8.0.3", "24022510")
	closed := nf.refuse
	nf.refuse = nil
	for i := 0; i < 2; i++ { // the second copy uses what is known
		s, err := c.Open("vm-1", Options{})
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
	}
	if nf.looks != 2 || len(f.created) != 2 {
		t.Fatalf("asked %d times, created %v", nf.looks, f.created)
	}
	// Closed again: found by the reading, and before the snapshot from then on.
	nf.refuse = closed
	for i := 0; i < 2; i++ {
		if _, err := c.Open("vm-1", Options{}); !errors.Is(err, nfc.ErrConnect) || len(f.created) != 3 || len(f.removed) != 3 {
			t.Fatalf("%v, created %v, removed %v", err, f.created, f.removed)
		}
	}
	// To open the port of a release without this way of reading is no advice.
	f.esxi("host-9", "6.5.0", "17167537")
	if _, err := c.Open("vm-1", Options{}); err == nil || !strings.Contains(err.Error(), "is too old for it") || strings.Contains(err.Error(), "902") || len(f.created) != 3 {
		t.Fatalf("%v, created %v", err, f.created)
	}
}

func TestReleasesWithoutThisWayOfReading(t *testing.T) {
	for version, old := range map[string]bool{"5.5.0": true, "6.0.0": true, "6.5.0": true, "6.7.0": false, "7.0.3": false, "8.0.3": false, "": false} {
		if tooOld(nfc.ErrConnect, version) != old || !tooOld(version0, version) || tooOld(nil, version) || tooOld(nfc.ErrRefused, version) {
			t.Errorf("%q", version)
		}
	}
}

// hcimig's own snapshot, left by a copy that broke off, does not make a plain
// VM one that cannot be copied.
func TestOwnSnapshotIsNoReasonOnAnOldHost(t *testing.T) {
	f, vm, _, nf, c := chainVM(t, "poweredOn", "hcimig-20260101T000000Z")
	f.esxi("host-9", "6.5.0", "17167537")
	nf.refuse = version0
	m, err := c.Inventory("vm-1")
	if notes := strings.Join(m.Notes, "\n"); err != nil || strings.Contains(notes, "cannot be copied") || strings.Contains(notes, "linked clone") {
		t.Fatalf("%v: %s", err, notes)
	}
	if l, err := c.ListVMs(); err != nil || l[0].OnlyNFC {
		t.Fatalf("%+v %v", l, err)
	}
	vm.snaps[0].name = "before patching"
	if l, err := c.ListVMs(); err != nil || !l[0].OnlyNFC {
		t.Fatalf("%+v %v", l, err)
	}
}

// An ordinary VM there is read as files. NFC is tried by the first copy, once
// and not a second time in a plainer form, and by no later one.
func TestAPlainVMOnAnOldHost(t *testing.T) {
	r := newWayRig(t, "poweredOn")
	r.nf.refuse = version0
	for i, delta := range []bool{false, false, true} {
		if folder, over := r.pass(t, Options{}, delta); folder == 0 || over != 0 {
			t.Fatalf("copy %d: %d reads as files, %d over NFC", i, folder, over)
		}
	}
	if r.nf.refused != 1 || r.nf.looks != 0 {
		t.Fatalf("NFC was tried %d times and asked %d times", r.nf.refused, r.nf.looks)
	}
}

// The connection check asks one host of every old release, names the VMs that
// cannot be read there, and does not ask for a port that is of no use.
func TestProbeNamesOldHosts(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	f.esxi("host-9", "6.5.0", "17167537")
	f.objs["host-10"] = fakeObj{"HostSystem", "esx02.example", "domain-c8", ""}
	f.esxi("host-10", "6.5.0", "17167537")
	nf := &fakeNFC{refuse: version0}
	useFakeNFC(t, nf)
	useFakeHosts(t, &fakeHosts{no: map[string]error{"esx01.example:902": noReply, "esx02.example:902": noReply}})
	var hosts []NFCHost
	r, c := probe(f, "pw", ProbeOptions{NFCHosts: &hosts})
	ck := c["nfc-old"]
	if ck.Status != compat.OK || !strings.Contains(ck.Detail, "ESXi 6.5.0 build 17167537 (esx01.example, esx02.example)") || !strings.Contains(ck.Detail, "no VM there needs NFC") ||
		c["nfc-port"].Status != compat.Skip || len(hosts) != 0 || nf.looks != 1 || r.Verdict != compat.Ready {
		t.Fatalf("%+v %+v, %d asked, %v", ck, c["nfc-port"], nf.looks, r.Verdict)
	}
	// One VM has a snapshot, and a newer host is in the cluster.
	f.vms["vm-1"].chain = true
	f.vms["vm-1"].snaps = []fakeSnap{{id: "snapshot-a", name: "before patching"}}
	f.esxi("host-10", "8.0.3", "24022510")
	_, c = probe(f, "pw", ProbeOptions{NFCHosts: &hosts})
	ck = c["nfc-old"]
	if ck.Status != compat.Warn || !strings.Contains(ck.Detail, "1 VM(s) there cannot be read so") || !strings.HasSuffix(ck.Detail, ": web01") || !strings.Contains(ck.Fix, "full clone") ||
		c["nfc-port"].Status != compat.Warn || len(hosts) != 1 || hosts[0].Name != "esx02.example" {
		t.Fatalf("%+v %+v %+v", ck, c["nfc-port"], hosts)
	}
	// All of them, when the datastore keeps disks as objects.
	f.vms["vm-1"].chain = false
	f.vms["vm-1"].snaps = nil
	f.objs["datastore-11"] = fakeObj{"Datastore", "datastore 1", "group-s5", "vsan"}
	if _, c = probe(f, "pw", ProbeOptions{}); !strings.Contains(c["nfc-old"].Detail, "2 VM(s) there cannot be read so") {
		t.Fatalf("%+v", c["nfc-old"])
	}
	// A collector may reach the port, this computer does not: the release tells.
	nf.refuse = nfc.ErrConnect
	if _, c = probe(f, "pw", ProbeOptions{}); c["nfc-old"].Status != compat.Warn {
		t.Fatalf("%+v", c["nfc-old"])
	}
	f.esxi("host-9", "6.7.0", "14320388")
	for _, says := range []error{nil, nfc.ErrConnect} {
		nf.refuse = says
		if _, c = probe(f, "pw", ProbeOptions{}); c["nfc-old"].ID != "" || c["nfc-port"].Status == compat.Skip {
			t.Fatalf("%v: %+v", says, c["nfc-old"])
		}
	}
}
