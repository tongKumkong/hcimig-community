package manager

import (
	"encoding/json"
	"strings"
	"testing"
)

// A new VM in a network that cannot reach the manager's own address (a
// tenant's network at a provider) comes through the public address with
// the new VMs' key. That door is closed until the operator opens it, says
// so in words, and does not count the VM's repeated asking as guessing.
func TestNewVMKeyOnThePublicAddressNeedsTheSetting(t *testing.T) {
	w := newWANRig(t)
	const mac = "00:50:56:00:0a:01"
	j := waitingJob(t, w.m, "s1", mac)
	key := rkey(w.m)
	pub := "https://" + w.pub
	hdr := map[string]string{"X-Hcimig-Enroll": key}
	role, _ := json.Marshal(RoleReq{MACs: []string{mac}})
	reg := func(kind, m string) []byte {
		b, _ := json.Marshal(RegisterReq{Kind: kind, Name: "new-1", MACs: []string{m}})
		return b
	}
	for i := 0; i < 12; i++ { // more often than a wrong credential may be tried
		if code, _, s := w.do(t, pub, "POST", "/api/node/role", hdr, role); code != 403 || !strings.Contains(s, "New VMs report in through the public address") {
			t.Fatalf("role, setting off, try %d: %d %s", i, code, s)
		}
		if code, _, s := w.do(t, pub, "POST", "/api/node/register", hdr, reg("receiver", mac)); code != 403 || !strings.Contains(s, "New VMs report in through the public address") {
			t.Fatalf("register, setting off, try %d: %d %s", i, code, s)
		}
	}
	// Switched on through the API as the console's form sends it: without
	// the listener's port, which must stay as it is.
	code, v := w.adminDo(t, "POST", "/api/wan", map[string]interface{}{"enabled": true, "public_address": "mgr.example.com:443", "new_vms": true})
	if code != 200 || v["new_vms"] != true || v["running"] != true || v["listen"] != w.pub {
		t.Fatalf("switching it on: %d %v", code, v)
	}
	// A save from a client that does not know the setting leaves it on.
	if code, v := w.adminDo(t, "POST", "/api/wan", map[string]interface{}{"enabled": true, "public_address": "mgr.example.com:443"}); code != 200 || v["new_vms"] != true {
		t.Fatalf("a save without the setting changed it: %d %v", code, v)
	}
	// The key admits there exactly what it admits locally.
	if code, _, s := w.do(t, pub, "POST", "/api/node/register", hdr, reg("receiver", "00:50:56:99:99:99")); code == 200 {
		t.Fatalf("the key admitted a machine nobody waits for: %s", s)
	}
	if code, _, s := w.do(t, pub, "POST", "/api/node/register", hdr, reg("agent", mac)); code == 200 {
		t.Fatalf("the key admitted a source through the public address: %s", s)
	}
	code, _, s := w.do(t, pub, "POST", "/api/node/role", hdr, role)
	var a RoleAnswer
	json.Unmarshal([]byte(s), &a)
	if code != 200 || a.Role != "receiver" {
		t.Fatalf("role, setting on: %d %s", code, s)
	}
	code, _, s = w.do(t, pub, "POST", "/api/node/register", hdr, reg("receiver", mac))
	var out map[string]string
	json.Unmarshal([]byte(s), &out)
	if code != 200 || out["id"] == "" {
		t.Fatalf("register, setting on: %d %s", code, s)
	}
	w.m.mu.Lock()
	n := w.m.Nodes[out["id"]]
	bound, remote, relay := j.Receiver == out["id"], n != nil && n.WAN, w.m.relayFor(n)
	w.m.mu.Unlock()
	if !bound || !remote {
		t.Fatalf("bound to its migration: %v; known as a machine behind the public address: %v", bound, remote)
	}
	// Its copy then goes through the relay on the same public port.
	if !strings.HasPrefix(relay, "https://mgr.example.com:443/api/node/relay#sha256=") {
		t.Fatalf("relay for the new VM: %s", relay)
	}
}

// Boot images for new VMs and for sources name the public address next to
// the manager's own while other sites are on; images of the manager's own
// parts (a collector) do not, and without other sites nothing changes.
func TestBootImagesNameThePublicAddress(t *testing.T) {
	w := newWANRig(t)
	slot := func(extra map[string]string) map[string]string {
		b, err := w.m.slotJSON(extra)
		if err != nil {
			t.Fatal(err)
		}
		var c map[string]string
		if err := json.Unmarshal([]byte(strings.TrimSpace(string(b))), &c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	want := "https://mgr.example.com:443#sha256=" + w.m.fp
	for _, extra := range []map[string]string{{"enroll": "k"}, {"mode": "receiver", "enroll": "c"}, {"mode": "source", "enroll": "c"}} {
		if c := slot(extra); c["manager_public"] != want || c["manager"] != w.m.ManagerURL() {
			t.Fatalf("%v: %v", extra, c)
		}
	}
	for _, extra := range []map[string]string{{"mode": "collector", "enroll": "c"}, {"mode": "manager"}, {"mode": "collector", "manager": want}} {
		if c := slot(extra); c["manager_public"] != "" {
			t.Fatalf("%v names a second address: %v", extra, c)
		}
	}
	on, err := w.m.siteImageWith("k")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.m.SetWAN(WANSettings{Enabled: false, PublicAddress: "mgr.example.com:443", Listen: w.pub}); err != nil {
		t.Fatal(err)
	}
	if c := slot(map[string]string{"enroll": "k"}); c["manager_public"] != "" {
		t.Fatalf("other sites off, and the image still names the public address: %v", c)
	}
	off, err := w.m.siteImageWith("k")
	if err != nil {
		t.Fatal(err)
	}
	// Another address inside means another image: a destination that holds
	// the old one is given the new one.
	if on.Name == off.Name {
		t.Fatalf("the image keeps its name (%s) when the address inside changes", on.Name)
	}
}
