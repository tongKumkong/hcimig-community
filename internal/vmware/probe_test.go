package vmware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/vmware/nfc"
)

func probeFake(t *testing.T, apiType string) *fakeVC {
	f := newFake(t)
	f.apiType = apiType
	f.deny = map[string]bool{}
	f.webVM("vm-1", "poweredOn")
	f.oddVM("vm-2")
	return f
}

func probe(f *fakeVC, pw string, o ProbeOptions) (*compat.Report, map[string]compat.Check) {
	if o.Target == "" {
		o.Target = "esx"
	}
	r := Probe(Config{URL: f.srv.URL, User: "admin", Password: pw}, o)
	m := map[string]compat.Check{}
	for _, c := range r.Checks {
		m[c.ID] = c
	}
	return r, m
}

func TestProbeESXiReady(t *testing.T) {
	f := probeFake(t, "HostAgent")
	r, c := probe(f, "pw", ProbeOptions{})
	if r.Verdict != compat.Ready || !r.Tested || r.Product != "VMware ESXi" || r.Version != "6.5.0" {
		t.Fatalf("%s tested=%v %q %q: %+v", r.Verdict, r.Tested, r.Product, r.Version, r.Checks)
	}
	for _, id := range []string{"reach", "signin", "version", "licence", "list-vms", "priv-read", "priv-nfc", "priv-snapshot", "priv-cbt", "priv-shutdown", "priv-netoff", "priv-collector", "datastores", "disk-path"} {
		if c[id].Status != compat.OK {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if c["snapshot"].Status != compat.Skip || len(f.created) != 0 {
		t.Errorf("the normal check must not take a snapshot: %+v %v", c["snapshot"], f.created)
	}
	// The disk path is tried on the powered-off VM, read-only.
	if !strings.Contains(c["disk-path"].Detail, "My VM ü") || f.rangedGets != 0 {
		t.Errorf("disk-path: %+v ranged=%d", c["disk-path"], f.rangedGets)
	}
	if !strings.Contains(c["version"].Detail, "standalone ESXi host") || !strings.Contains(c["list-vms"].Detail, "2 VM(s), 1 running") {
		t.Errorf("%q / %q", c["version"].Detail, c["list-vms"].Detail)
	}
	// Privileges were asked about a datastore of a VM, the VM and the top of
	// the inventory.
	if strings.Join(f.privAsked, ",") != "datastore-11,vm-2,vm-2,vm-2,vm-2,vm-2,ha-folder-root" {
		t.Errorf("asked about %v", f.privAsked)
	}
	if f.logouts == 0 {
		t.Error("the probe must sign out")
	}
}

func TestProbeFreeLicenceIsLimited(t *testing.T) {
	f := probeFake(t, "HostAgent")
	f.licence = [2]string{"esxBasic", "VMware vSphere 6 Hypervisor"}
	r, c := probe(f, "pw", ProbeOptions{})
	if r.Verdict != compat.Limited || c["licence"].Status != compat.Fail || !strings.Contains(c["licence"].Blocks, "read-only") {
		t.Fatalf("%s %+v", r.Verdict, c["licence"])
	}
	if r.Blocking(compat.NeedLive) == nil || r.Blocking(compat.NeedCollector) == nil {
		t.Error("the free licence must block live copies and the collector")
	}
	if r.Blocking(compat.NeedRead, compat.NeedList) != nil {
		t.Error("the free licence must not block reading powered-off VMs")
	}
	if r.Checks[0].ID != "licence" {
		t.Errorf("worst first: %s", r.Checks[0].ID)
	}
	// The deep check on that host says why the snapshot failed.
	f.restrict = true
	_, c = probe(f, "pw", ProbeOptions{Deep: true, VM: "web01"})
	if c["snapshot"].Status != compat.Fail || !strings.Contains(c["snapshot"].Fix, "free ESXi licence") {
		t.Fatalf("%+v", c["snapshot"])
	}
}

func TestProbeMissingPrivileges(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	f.deny["VirtualMachine.State.CreateSnapshot"] = true
	f.deny["VirtualMachine.Config.ChangeTracking"] = true
	r, c := probe(f, "pw", ProbeOptions{})
	ps := c["priv-snapshot"]
	if r.Verdict != compat.Limited || ps.Status != compat.Fail || !strings.Contains(ps.Detail, "VirtualMachine.State.CreateSnapshot") ||
		strings.Contains(ps.Detail, "RemoveSnapshot") || !strings.Contains(ps.Blocks, "powered-off VMs still work") || !strings.Contains(ps.Fix, "Propagate") {
		t.Fatalf("%s %+v", r.Verdict, ps)
	}
	if c["priv-cbt"].Status != compat.Warn {
		t.Errorf("CBT is a warning: %+v", c["priv-cbt"])
	}
	// vCenter 6.5 has not been run for real: a warning, not a failure.
	if r.Tested || c["version"].Status != compat.Warn || !strings.Contains(c["version"].Detail, "not tested with this version") || !strings.Contains(c["version"].Detail, "vCenter") {
		t.Errorf("%+v", c["version"])
	}
}

func TestProbeOldServerWithoutPrivilegeCall(t *testing.T) {
	f := probeFake(t, "HostAgent")
	f.noPrivAPI = true
	r, c := probe(f, "pw", ProbeOptions{})
	if r.Verdict != compat.Ready {
		t.Fatalf("%s %+v", r.Verdict, r.Checks)
	}
	for _, id := range []string{"priv-read", "priv-snapshot", "priv-collector"} {
		if c[id].Status != compat.Skip || !strings.Contains(c[id].Detail, "could not be asked") {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
}

func TestProbeWrongPasswordIsBlocked(t *testing.T) {
	f := probeFake(t, "HostAgent")
	r, c := probe(f, "Wr0ng-Secret-pw", ProbeOptions{})
	if r.Verdict != compat.Blocked || c["signin"].Status != compat.Fail || !strings.Contains(c["signin"].Detail, "password is wrong") {
		t.Fatalf("%s %+v", r.Verdict, c["signin"])
	}
	for _, id := range []string{"list-vms", "licence", "disk-path", "priv-read"} {
		if c[id].Status != compat.Skip {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if b, _ := json.Marshal(r); bytes.Contains(b, []byte("Wr0ng-Secret-pw")) {
		t.Fatal("password in the report")
	}
	// An address that is not vSphere.
	web := httptest.NewTLSServer(http.NotFoundHandler())
	defer web.Close()
	r = Probe(Config{URL: web.URL, User: "admin", Password: "pw"}, ProbeOptions{Target: "x"})
	if r.Verdict != compat.Blocked || r.Checks[0].ID != "reach" || !strings.Contains(r.Checks[0].Detail, "does not answer as a vSphere server") {
		t.Fatalf("%s %+v", r.Verdict, r.Checks)
	}
}

// Rights that were never asked for: the check was green, and every copy of a
// running VM failed (no NFC ticket) or compared whole disks (no answer from
// the change tracking).
func TestProbeRightsForReading(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	for _, p := range []string{"VirtualMachine.Provisioning.GetVmFiles", "VirtualMachine.Provisioning.DiskRandomRead", "Datastore.FileManagement"} {
		f.deny[p] = true
	}
	r, c := probe(f, "pw", ProbeOptions{})
	for id, right := range map[string]string{"priv-nfc": "GetVmFiles", "priv-cbt": "DiskRandomRead", "priv-read": "Datastore.FileManagement"} {
		if c[id].Status != compat.Warn || !strings.Contains(c[id].Detail, right) || !strings.Contains(c[id].Fix, right) {
			t.Errorf("%s: %+v", id, c[id])
		}
	}
	if b := r.Blocking(compat.NeedLive, compat.NeedRead); b != nil {
		t.Errorf("a 6.5 can do without: %+v", b)
	}
	f.version, f.deny["Datastore.Browse"] = "8.0.3", true
	if r, c = probe(f, "pw", ProbeOptions{}); c["priv-nfc"].Status != compat.Fail || r.Blocking(compat.NeedLive) == nil || c["priv-read"].Status != compat.Fail {
		t.Errorf("on 8.0: %+v %+v", c["priv-nfc"], c["priv-read"])
	}
	// A vCenter 8 with a host of 6.7: its running VMs were copied without that
	// right, and still are.
	f.set("host-9", "config.product.version", val("xsd:string", "6.7.0"))
	if r, c = probe(f, "pw", ProbeOptions{}); c["priv-nfc"].Status != compat.Warn || !strings.Contains(c["priv-nfc"].Detail, "GetVmFiles") || r.Blocking(compat.NeedLive) != nil {
		t.Errorf("on 8.0 with a host of 6.7: %+v", c["priv-nfc"])
	}
	// Disks on vSAN are read over NFC, off or running: no right on the
	// datastore is needed for them.
	f.objs["datastore-11"] = fakeObj{"Datastore", "datastore 1", "group-s5", "vsan"}
	if r, c = probe(f, "pw", ProbeOptions{}); c["priv-read"].Status != compat.Warn || !strings.Contains(c["priv-read"].Detail, "port 902") || r.Blocking(compat.NeedRead) != nil {
		t.Errorf("on vSAN: %+v, stopped by %+v", c["priv-read"], r.Blocking(compat.NeedRead))
	}
}

// /folder answers 401 and 404 to an account that lacks a right, and the answer
// was read the wrong way round: both name both rights.
func TestFolderRefusalNamesBothRights(t *testing.T) {
	for _, code := range []int{401, 404} {
		f := newFake(t)
		f.webVM("vm-1", "poweredOff")
		c := connect(t, f)
		c.backoff = 1
		f.folderSays = code
		if _, err := c.Open("vm-1", Options{}); err == nil || !strings.Contains(err.Error(), "Datastore.FileManagement") || !strings.Contains(err.Error(), "Datastore.Browse") {
			t.Errorf("%d: %v", code, err)
		}
	}
}

// The deep check reads the disk its snapshot froze over NFC, as a copy does.
func TestProbeDeepReadsOverNFC(t *testing.T) {
	f := probeFake(t, "VirtualCenter")
	f.version = "8.0.3"
	nf := &fakeNFC{refuse: &Fault{Type: "NoPermission", Detail: map[string]string{"privilegeId": "VirtualMachine.Provisioning.GetVmFiles"}}}
	useFakeNFC(t, nf)
	deep := func() compat.Check {
		_, c := probe(f, "pw", ProbeOptions{Deep: true, VM: "web01"})
		if len(f.vms["vm-1"].snaps) != 0 {
			t.Fatal("snapshot left behind")
		}
		return c["snapshot"]
	}
	if s := deep(); s.Status != compat.Fail || !strings.Contains(s.Detail, "GetVmFiles") || !strings.Contains(s.Fix, "GetVmFiles") {
		t.Fatalf("%+v", s)
	}
	f.version = "6.7.0" // there the files can be read
	if s := deep(); s.Status != compat.Warn || !strings.Contains(s.Detail, "GetVmFiles") {
		t.Fatalf("%+v", s)
	}
	nf.refuse = version0
	if s := deep(); s.Status != compat.OK || !strings.Contains(s.Detail, "is read as a file") {
		t.Fatalf("%+v", s)
	}
	nf.refuse = nfc.ErrConnect // the collector may reach what this computer does not
	if s := deep(); s.Status != compat.OK || !strings.Contains(s.Detail, "does not answer from here") {
		t.Fatalf("%+v", s)
	}
}

func TestProbeDeepSnapshot(t *testing.T) {
	f := probeFake(t, "HostAgent")
	d := make([]byte, size3)
	useFakeNFC(t, &fakeNFC{disks: map[string][]byte{"[datastore 1] web01/web01.vmdk": d, "[datastore 1] web01/web01_1.vmdk": d, "[datastore 1] web01/web01_2.vmdk": d}})
	r, c := probe(f, "pw", ProbeOptions{Deep: true, VM: "web01"})
	s := c["snapshot"]
	if !strings.Contains(s.Detail, "was read over NFC") {
		t.Errorf("%q", s.Detail)
	}
	if s.Status != compat.OK || len(f.created) != 1 || !strings.HasPrefix(f.created[0], "hcimig-check-") || len(f.removed) != 1 || f.removed[0] != f.created[0] || r.Leftover != "" {
		t.Fatalf("%+v created=%v removed=%v", s, f.created, f.removed)
	}
	if len(f.vms["vm-1"].snaps) != 0 {
		t.Fatal("snapshot left behind")
	}
	// No VM picked: skipped, and said so.
	_, c = probe(f, "pw", ProbeOptions{Deep: true})
	if c["snapshot"].Status != compat.Skip || !strings.Contains(c["snapshot"].Detail, "pick a VM") {
		t.Fatalf("%+v", c["snapshot"])
	}
}
