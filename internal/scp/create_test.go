package scp

import (
	"bytes"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// isoFile is a file-like ReadSeeker that records the largest single read,
// to show the upload streams instead of loading the file.
type isoFile struct {
	*bytes.Reader
	maxRead int
	seeks   int
}

func (f *isoFile) Read(p []byte) (int, error) {
	n, err := f.Reader.Read(p)
	if n > f.maxRead {
		f.maxRead = n
	}
	return n, err
}

func (f *isoFile) Seek(off int64, whence int) (int64, error) {
	f.seeks++
	return f.Reader.Seek(off, whence)
}

func newISO(size int) *isoFile {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(i*7 + i/251)
	}
	return &isoFile{Reader: bytes.NewReader(b)}
}

func TestUploadImageStreamsSignedBody(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	id, task, err := c.CreateImage(cx, ImageSpec{Name: "hcimig-boot-m1-v31", PoolIDs: []string{poolA}, TenantID: tenant1})
	if err != nil || id == "" || task == "" {
		t.Fatalf("create %q %q %v", id, task, err)
	}
	var sent map[string]interface{}
	json.Unmarshal(f.bodies["POST /janus/20180725/images"], &sent)
	if sent["image_type"] != "private" || sent["disk_format"] != "ISO" || sent["os_type"] != "l2664" || sent["owner_id"] != tenant1 {
		t.Fatalf("create body %v", sent)
	}
	iso := newISO(3 << 20)
	if _, err := c.UploadImage(cx, id, iso, 3<<20+1); err == nil || !strings.Contains(err.Error(), "not the") {
		t.Fatalf("a wrong size was accepted: %v", err)
	}
	if len(f.callsMatching("PUT ")) != 0 {
		t.Fatal("sent despite the wrong size")
	}
	var said []int
	if _, err := c.UploadImage(cx, id, Sent(iso, 3<<20, func(p int) { said = append(said, p) }), 3<<20); err != nil {
		t.Fatal(err)
	}
	// Of the reading for the hash nothing is said: nobody waits for a line then.
	if len(said) < 2 || said[len(said)-1] != 100 || !sort.IntsAreSorted(said) {
		t.Fatalf("how much is sent: %v", said)
	}
	iso.Seek(0, io.SeekStart)
	whole, _ := io.ReadAll(iso.Reader)
	if !bytes.Equal(f.uploads[id], whole) {
		t.Fatal("the fake got another file")
	}
	if iso.maxRead >= 3<<20 {
		t.Fatalf("read %d bytes at once: the file was loaded whole", iso.maxRead)
	}
	if desc, err := c.Wait(cx, task); err != nil || desc != "Distribution successful: Pool-A" {
		t.Fatalf("distribution %q %v", desc, err)
	}
	// An os_type outside SCP's list: SCP's message, verbatim.
	if _, _, err := c.CreateImage(cx, ImageSpec{Name: "x", PoolIDs: []string{poolA}, OSType: "linux-other"}); err == nil || !strings.Contains(err.Error(), "os_type is not supported") {
		t.Fatalf("bad os type: %v", err)
	}
	if _, _, err := c.CreateImage(cx, ImageSpec{Name: "x", PoolIDs: []string{poolA}, TenantID: tenant1, Public: true}); err == nil {
		t.Fatal("public tenant image accepted")
	}
}

// SCP's list of images is behind its own tasks (the lab, 2026-12-07: both
// tasks finished, the list asked at once did not show the image; the new
// VM was not made). The list is asked again; an image that never shows is
// still an error, one that says to try again.
func TestEnsureImageWaitsForSCPsList(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	defer func(d time.Duration) { imageListedWait = d }(imageListedWait)
	imageListedWait = 5 * time.Second
	f.mu.Lock()
	f.imageLag = 3
	f.mu.Unlock()
	im, err := c.EnsureImage(cx, ImageSpec{Name: "hcimig-boot-late", PoolIDs: []string{poolA}, TenantID: tenant1}, newISO(1<<20), 1<<20)
	if err != nil || im.Status != "active" || !im.InPool(poolA) {
		t.Fatalf("an image the list shows late: %+v %v", im, err)
	}
	if n := len(f.callsMatching("PUT /janus/files/20180725/images/")); n != 1 {
		t.Fatalf("%d uploads", n)
	}
	imageListedWait = 50 * time.Millisecond
	f.mu.Lock()
	f.imageLag = 1 << 20
	f.mu.Unlock()
	_, err = c.EnsureImage(cx, ImageSpec{Name: "hcimig-boot-never", PoolIDs: []string{poolA}, TenantID: tenant1}, newISO(1<<20), 1<<20)
	if err == nil || !strings.Contains(err.Error(), "does not list it") || !strings.Contains(err.Error(), "try again") {
		t.Fatalf("an image the list never shows: %v", err)
	}
}

func TestEnsureImageIsIdempotent(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	spec := ImageSpec{Name: "hcimig-boot-m1-v31", PoolIDs: []string{poolA}, TenantID: tenant1}
	im, err := c.EnsureImage(cx, spec, newISO(1<<20), 1<<20)
	if err != nil || im.Status != "active" || im.OwnerID != tenant1 || !im.InPool(poolA) {
		t.Fatalf("first %+v %v", im, err)
	}
	again, err := c.EnsureImage(cx, spec, newISO(1<<20), 1<<20)
	if err != nil || again.ID != im.ID {
		t.Fatalf("second %+v %v", again, err)
	}
	if n := len(f.callsMatching("POST /janus/20180725/images")); n != 1 {
		t.Fatalf("%d creations", n)
	}
	if n := len(f.callsMatching("PUT /janus/files/20180725/images/")); n != 1 {
		t.Fatalf("%d uploads", n)
	}
	// The same name for the admin project is another image.
	adm, err := c.EnsureImage(cx, ImageSpec{Name: spec.Name, PoolIDs: []string{poolA}}, newISO(1<<20), 1<<20)
	if err != nil || adm.ID == im.ID || adm.OwnerID != adminID {
		t.Fatalf("admin image %+v %v", adm, err)
	}
	// A half-made image is reported, not reused or replaced.
	_, err = c.EnsureImage(cx, ImageSpec{Name: "hcimig-boot-stale", PoolIDs: []string{poolA}, TenantID: tenant1}, newISO(1<<20), 1<<20)
	if err == nil || !strings.Contains(err.Error(), `state "queued"`) || !strings.Contains(err.Error(), "DeleteImage") {
		t.Fatalf("stale: %v", err)
	}
	if err := c.DeleteImage(cx, "img-stale"); err != nil {
		t.Fatal(err)
	}
	list, _ := c.Images(cx, tenant1)
	if len(list) != 1 || list[0].ID != im.ID {
		t.Fatalf("tenant images after delete %+v", list)
	}
}

func TestCreateServerBody(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	f.mu.Lock()
	f.setQuota(tenant1, "cores", poolA, 16, 0, "")
	f.mu.Unlock()
	nets, _ := c.Networks(cx, tenant1, poolA)
	var vpc Network
	for _, n := range nets {
		if n.Kind == "vpc" {
			vpc = n
		}
	}
	spec := ServerSpec{Name: "hcimig-mig-web", Description: "made by hcimig", TenantID: tenant1, PoolID: poolA, GroupID: "grp-one-default",
		StorageTagID: tagFast, Cores: 2, MemoryMB: 2048, Disks: []DiskSpec{{SizeMB: 20480}, {SizeMB: 10240}, {SizeMB: 4096}},
		Cards: []Card{vpc.Apply(Card{VIFID: "net0", Connected: true, Model: "virtio"})}, ImageID: "img-public", PowerOn: true}
	s, err := c.CreateServer(cx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if s.TenantID != tenant1 || s.Status != "running" || s.GroupID != "grp-one-default" || s.Cards[0].SubnetID != "sub-1" || s.Cards[0].MAC == "" {
		t.Fatalf("created %+v", s)
	}
	var b map[string]interface{}
	json.Unmarshal(f.bodies["POST /janus/20210725/servers"], &b)
	adv := b["advance_param"].(map[string]interface{})
	disks := b["disks"].([]interface{})
	ids := []string{}
	for _, d := range disks {
		dm := d.(map[string]interface{})
		ids = append(ids, dm["id"].(string))
		if dm["type"] != "new_disk" || dm["preallocate"] != 0.0 || dm["use_virtio"] != nil {
			t.Errorf("disk %v", dm)
		}
	}
	n := b["networks"].([]interface{})[0].(map[string]interface{})
	if b["project_id"] != tenant1 || b["az_id"] != poolA || b["storage_tag_id"] != tagFast || b["sockets"] != 1.0 || b["power_on"] != 1.0 ||
		b["image_id"] != "img-public" || b["cdroms"].([]interface{})[0].(map[string]interface{})["id"] != "ide2" ||
		adv["boot_order"] != "cd" || adv["boot_disk"] != "ide0" || adv["bios"] != nil ||
		b["location"].(map[string]interface{})["id"] != "cluster" || strings.Join(ids, ",") != "ide0,ide1,ide3" ||
		n["vpc_id"] != "vpc-1" || n["subnet_id"] != "sub-1" || n["mac_address"] != nil {
		t.Fatalf("create body %v", b)
	}
	if q, _ := c.Quotas(cx, tenant1); q.Pool(poolA).Cores.InUse != 2 {
		t.Fatalf("quota in use %+v", q.Pool(poolA).Cores)
	}

	// No tenant: no project_id; UEFI and a VirtIO disk as the document asks.
	spec2 := ServerSpec{Name: "admin-vm", PoolID: poolA, StorageTagID: tagFast, Cores: 4, Sockets: 2, MemoryMB: 1024,
		Disks: []DiskSpec{{SizeMB: 2048, VirtIO: true}}, Cards: []Card{{VIFID: "net0", Connected: true, SwitchID: "dvs-admin", SwitchName: "copy-net"}},
		ImageID: "img-public", UEFI: true}
	s2, err := c.CreateServer(cx, spec2)
	if err != nil || s2.TenantID != adminID || s2.Status != "stopped" {
		t.Fatalf("admin VM %+v %v", s2, err)
	}
	b = nil
	json.Unmarshal(f.bodies["POST /janus/20210725/servers"], &b)
	adv = b["advance_param"].(map[string]interface{})
	if _, has := b["project_id"]; has || adv["bios"].(map[string]interface{})["bios_type"] != "UEFI" ||
		b["disks"].([]interface{})[0].(map[string]interface{})["use_virtio"] != 1.0 || b["power_on"] != 0.0 {
		t.Fatalf("admin body %v", b)
	}

	// Quota short: SCP's task text.
	big := spec
	big.Name, big.Cores = "too-big", 64
	if _, err := c.CreateServer(cx, big); err == nil || !strings.Contains(err.Error(), "insufficient quota for CPU") {
		t.Fatalf("over quota: %v", err)
	}
	// Checked before sending.
	for _, bad := range []ServerSpec{
		{PoolID: poolA, StorageTagID: tagFast, Cores: 1, MemoryMB: 1, Disks: spec.Disks, ImageID: "i"},
		{Name: "x", PoolID: poolA, StorageTagID: tagFast, Cores: 3, Sockets: 2, MemoryMB: 1, Disks: spec.Disks, ImageID: "i"},
		{Name: "x", PoolID: poolA, StorageTagID: tagFast, Cores: 1, MemoryMB: 1, Disks: []DiskSpec{{ID: "ide2", SizeMB: 2048}}, ImageID: "i"},
		{Name: "x", PoolID: poolA, StorageTagID: tagFast, Cores: 1, MemoryMB: 1, Disks: spec.Disks},
	} {
		if _, err := c.CreateServer(cx, bad); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func TestDeleteServerNeedsTheName(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	if err := c.DeleteServer(cx, "srv-same", "mig-web", true); err == nil || !strings.Contains(err.Error(), `SCP calls it "same-name"`) {
		t.Fatalf("wrong name: %v", err)
	}
	if len(f.callsMatching("DELETE ")) != 0 {
		t.Fatal("deleted despite the wrong name")
	}
	if err := c.DeleteServer(cx, "srv-same", "same-name", false); err != nil {
		t.Fatal(err)
	}
	if b := string(f.bodies["DELETE /janus/20180725/servers/srv-same"]); b != `{"force":0}` {
		t.Fatalf("delete body %s", b)
	}
	if _, err := c.Server(cx, "srv-same"); !IsNotFound(err) {
		t.Fatalf("still there: %v", err)
	}
}

func TestNetworks(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	nets, err := c.Networks(cx, tenant1, poolA)
	if err != nil || len(nets) != 2 {
		t.Fatalf("%+v %v", nets, err)
	}
	v, sw := nets[0], nets[1]
	if v.Kind != "vpc" || v.SubnetID != "sub-1" || v.VPCName != "one-vpc" || !v.DHCP || v.CIDR != "192.168.77.0/24" ||
		len(v.Ranges) != 1 || v.Ranges[0].End != "192.168.77.254" || v.Label() != "one-vpc / one-subnet (192.168.77.0/24)" {
		t.Fatalf("vpc network %+v", v)
	}
	if sw.Kind != "classic" || sw.SwitchID != "dvs-one" {
		t.Fatalf("classic %+v", sw)
	}
	cd := sw.Apply(v.Apply(Card{VIFID: "net0", MAC: migMAC}))
	if cd.VPCID != "" || cd.SwitchID != "dvs-one" || cd.MAC != migMAC {
		t.Fatalf("apply %+v", cd)
	}
	// A VPC with no visible subnet and no switch: nothing, and no error.
	if nets, err := c.Networks(cx, tenant2, poolA); err != nil || len(nets) != 0 {
		t.Fatalf("tenant two %+v %v", nets, err)
	}
	if s := NoNetworkText("tenant-two", "Pool-A"); !strings.HasPrefix(s, "tenant tenant-two has no network in pool Pool-A: create one in SCP first") {
		t.Fatal(s)
	}
	adm, err := c.Networks(cx, "", poolA)
	if err != nil || len(adm) != 1 || adm[0].SwitchName != "copy-net" {
		t.Fatalf("admin %+v %v", adm, err)
	}
	if n := len(f.callsMatching("POST ")); n != 0 {
		t.Fatal("Networks wrote something")
	}
}

// Edges (2026-12-04, shape of the lab SCP 6.12's classic-bvswitches): the
// admin's edges are offered per VLAN port group, SCP's own "acmp-" groups
// last, a disabled edge not at all, and none to a tenant that owns none.
// A card put on one carries the edge as device_id and the group as port_id.
func TestNetworksEdges(t *testing.T) {
	f := newFakeSCP(t)
	// As SCP 6.12 answers: vlan_id empty, an access group's VLAN in vlan_range.
	grp := func(id, name, typ, vlan string) map[string]interface{} {
		rng := "all"
		if vlan != "" {
			rng = vlan
		}
		return map[string]interface{}{"id": id, "name": name, "type": typ, "vlan_id": "", "vlan_range": rng, "count": 0, "pvid": 1}
	}
	f.edges = []map[string]interface{}{
		{"id": "edge-1", "name": "Edge1", "project_id": adminID, "az_id": poolA, "enable": 1, "description": "",
			"vlan_group": []interface{}{grp("pg-acmp", "acmp-pub-trunk-1", "trunk", ""), grp("pg-40", "VLAN40", "access", "40"), grp("pg-all", "Trunk_All", "trunk", "")}},
		{"id": "edge-off", "name": "Off", "project_id": adminID, "az_id": poolA, "enable": 0, "vlan_group": []interface{}{grp("pg-x", "x", "access", "9")}},
		{"id": "edge-b", "name": "EdgeB", "project_id": adminID, "az_id": poolB, "enable": 1, "vlan_group": []interface{}{grp("pg-b", "b", "access", "5")}},
	}
	c := f.client(t)
	cx := ctx(t)
	adm, err := c.Networks(cx, "", poolA)
	if err != nil || len(adm) != 4 {
		t.Fatalf("admin %+v %v", adm, err)
	}
	var labels []string
	for _, n := range adm {
		labels = append(labels, n.Label())
	}
	want := "copy-net (classic)|Edge1 / VLAN40 (edge, VLAN 40)|Edge1 / Trunk_All (edge, trunk)|Edge1 / acmp-pub-trunk-1 (edge, trunk)"
	if got := strings.Join(labels, "|"); got != want {
		t.Fatalf("labels\n got %s\nwant %s", got, want)
	}
	// What each hands to a card. Of a classic switch SCP does not say it.
	if a, b, c := adm[0].Carries, adm[1].Carries, adm[2].Carries; a != nil || b == nil || *b != (inventory.Carries{VLAN: 40}) ||
		c == nil || *c != (inventory.Carries{VLAN: 1, Tagged: inventory.AllVLANs}) {
		t.Fatalf("carries %+v %+v %+v", a, b, c)
	}
	cd := adm[1].Apply(Card{VIFID: "net0", MAC: migMAC, Connected: true, Extra: map[string]interface{}{"port_id": "old", "mtu": 9000}})
	n, err := cardBody(cd, true)
	if err != nil || n["device_id"] != "edge-1" || n["port_id"] != "pg-40" || n["name"] != "Edge1" || n["mtu"] != 9000 || n["vpc_id"] != nil {
		t.Fatalf("card %v %v", n, err)
	}
	// Back onto a switch: no port group left behind.
	if n, _ := cardBody(adm[0].Apply(cd), true); n["device_id"] != "dvs-admin" || n["port_id"] != "12345678" {
		t.Fatalf("switch card %v", n)
	}
	if nets, err := c.Networks(cx, tenant1, poolA); err != nil || len(nets) != 2 {
		t.Fatalf("a tenant gets no admin edge: %+v %v", nets, err)
	} else if k := nets[0].Carries; nets[0].Kind != "vpc" || k == nil || *k != (inventory.Carries{}) {
		t.Fatalf("a subnet hands on nothing with a tag: %+v", k)
	}
	if n := len(f.callsMatching("POST ")); n != 0 {
		t.Fatal("Networks wrote something")
	}
}

// Field report 2026-12-04: SCP refused "Hostname (nutanix_to_sangfor) can
// contain only letters, digits, and hyphens (-)". The create sends no host
// name (optional; the migrated system keeps its own); the VM keeps its name.
func TestConfigNoHostName(t *testing.T) {
	s := ConfigSpec{Name: "mig_app-server-01_20261204-1800", PoolID: "pool", DatastoreID: "ds", Cores: 2, MemoryMB: 4096, DiskMB: []int64{1024},
		Cards: []ConfigCard{{SwitchID: "edge-1", PortID: "pg-40"}}}
	b, err := s.configBody()
	if err != nil {
		t.Fatal(err)
	}
	g := b["advanced_option"].(map[string]interface{})["guest"].(map[string]interface{})
	if _, has := g["hostname"]; has || b["name"] != s.Name {
		t.Fatalf("name %v guest %v", b["name"], g)
	}
	card := b["hardware_option"].(map[string]interface{})["network_adapters"].([]map[string]interface{})[0]
	if card["device_id"] != "edge-1" || card["port_id"] != "pg-40" {
		t.Fatalf("edge card %v", card)
	}
}

// SCP's gateway holds a file in memory to check its signature (600 MB for the boot image; the
// lab's SCP lost its gateway to that twice on one day). The image goes by the path on which it
// does not, unless this SCP has none; and after an upload that broke off by the other way.
func TestAnImageIsNotHeldInTheGatewaysMemory(t *testing.T) {
	f := newFakeSCP(t)
	c := f.client(t)
	cx := ctx(t)
	up := func(name string) []string {
		t.Helper()
		id, _, err := c.CreateImage(cx, ImageSpec{Name: name, PoolIDs: []string{poolA}, TenantID: tenant1})
		if err != nil {
			t.Fatal(err)
		}
		before, iso := len(f.callsMatching("PUT ")), newISO(3<<20)
		var said []int
		if _, err := c.UploadImage(cx, id, Sent(iso, 3<<20, func(p int) { said = append(said, p) }), 3<<20); err != nil {
			t.Fatal(err)
		}
		if len(f.uploads[id]) != 3<<20 || iso.maxRead >= 3<<20 || len(said) < 2 || said[len(said)-1] != 100 || !sort.IntsAreSorted(said) {
			t.Fatalf("%s: %d bytes arrived, %d read at once, said %v", name, len(f.uploads[id]), iso.maxRead, said)
		}
		var ways []string
		for _, call := range f.callsMatching("PUT ")[before:] {
			if strings.Contains(call, "/janus/files/20180725/images/"+id+"/upload") {
				ways = append(ways, "stream")
			} else if strings.Contains(call, "/janus/20180725/images/"+id+"/upload") {
				ways = append(ways, "whole")
			}
		}
		return ways
	}
	is := func(got []string, want string) {
		t.Helper()
		if strings.Join(got, " ") != want {
			t.Fatalf("sent %v, want %s", got, want)
		}
	}
	is(up("a"), "stream")
	is(up("b"), "stream")
	f.noFiles = true
	is(up("c"), "stream whole")
	is(up("d"), "whole") // known by now
	// One that breaks off: the next one goes the other way, and one that works stays.
	f.noFiles = false
	c.wholeUpload.Store(false)
	id, _, err := c.CreateImage(cx, ImageSpec{Name: "e", PoolIDs: []string{poolA}, TenantID: tenant1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.UploadImage(cx, id, &cutISO{isoFile: newISO(3 << 20), left: 1 << 20}, 3<<20); !Unanswered(err) {
		t.Fatalf("an upload that broke off: %v", err)
	}
	is(up("f"), "whole")
	is(up("g"), "whole")
}

// cutISO breaks off after so many bytes.
type cutISO struct {
	*isoFile
	left int
}

func (c *cutISO) Read(b []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if len(b) > c.left {
		b = b[:c.left]
	}
	n, err := c.isoFile.Read(b)
	c.left -= n
	return n, err
}
