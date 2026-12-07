package vmware

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hcimig/internal/compat"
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
	for _, id := range []string{"reach", "signin", "version", "licence", "list-vms", "priv-read", "priv-snapshot", "priv-cbt", "priv-shutdown", "priv-netoff", "priv-collector", "datastores", "disk-path"} {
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
	// Privileges were asked about a VM and the top of the inventory.
	if strings.Join(f.privAsked, ",") != "vm-2,vm-2,vm-2,vm-2,vm-2,ha-folder-root" {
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

func TestProbeDeepSnapshot(t *testing.T) {
	f := probeFake(t, "HostAgent")
	r, c := probe(f, "pw", ProbeOptions{Deep: true, VM: "web01"})
	s := c["snapshot"]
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
