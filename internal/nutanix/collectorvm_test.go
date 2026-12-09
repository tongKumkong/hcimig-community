package nutanix

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
)

func isoBytes() []byte { return bytes.Repeat([]byte("hcimig-iso-"), 5000) }

// progress counts what was read from the body, per attempt.
type progress struct {
	reads  int64
	opened int
}

func (p *progress) body(b []byte) func() io.Reader {
	return func() io.Reader {
		p.opened++
		return &countReader{r: bytes.NewReader(b), n: &p.reads}
	}
}

type countReader struct {
	r io.Reader
	n *int64
}

func (c *countReader) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	*c.n += int64(n)
	return n, err
}

func TestCollectorPlaces(t *testing.T) {
	f := newFake(t)
	f.networks["net-a"] = "Management"
	f.networks["net-b"] = "Production"
	vm := legacyVM()
	vm.nics = []fNIC{{mac: "50:6b:8d:00:00:01", net: "net-b"}}
	f.addVM(vm)
	c := connectT(t, f, nil)
	p, err := c.CollectorPlaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Cluster != "fake-cluster" || len(p.Containers) != 2 || p.Containers[0].Name != "images" || p.Containers[0].UUID != "ctr-2" || p.Containers[0].FreeBytes != 5000000000 {
		t.Fatalf("containers %+v (the management share is not offered; most free first)", p)
	}
	if len(p.Networks) != 2 || p.Networks[0].Name != "Production" || p.Networks[0].VMs != 1 || p.Networks[0].VLAN != 10 {
		t.Fatalf("networks %+v (the one most VMs use first)", p.Networks)
	}
}

func TestCollectorImageUploadV08(t *testing.T) {
	f := newFake(t)
	rec := newRecorder()
	c := connectT(t, f, rec)
	data := isoBytes()
	var pr progress
	id, err := c.UploadCollectorImage(context.Background(), "hcimig-collector-ab12", "images", pr.body(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	im := f.images[id]
	hdr, via := f.uploadHdr, f.uploadVia
	f.mu.Unlock()
	if im == nil || !bytes.Equal(im.data, data) || im.name != "hcimig-collector-ab12" || !strings.Contains(im.annotation, "hcimig") || im.container != "ctr-2" {
		t.Fatalf("image %+v", im)
	}
	if via != "v0.8" || hdr.Get("X-Nutanix-Destination-Container") != "ctr-2" || hdr.Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("upload via %s headers %v", via, hdr)
	}
	if pr.reads != int64(len(data)) || pr.opened != 1 {
		t.Fatalf("progress: %d of %d bytes read, body opened %d times", pr.reads, len(data), pr.opened)
	}
	if f.count("POST "+v2Base+"/images") != 1 || f.count("PUT "+v08Base+"/images/"+id+"/upload") != 1 {
		t.Fatalf("calls %v", f.calls)
	}
	rec.noSecret(t)
}

func TestCollectorImageFallbacks(t *testing.T) {
	// v2.0 refuses an image without a source: v0.8 makes it. v0.8 is not
	// there for the upload: v3 takes the bytes.
	f := newFake(t)
	f.v2ISOFail = true
	c := connectT(t, f, nil)
	data := isoBytes()
	var pr progress
	id, err := c.UploadCollectorImage(context.Background(), "hcimig-collector-cd34", "ctr-1", pr.body(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if f.count("POST "+v08Base+"/images") != 1 || f.uploadVia != "v0.8" || !bytes.Equal(f.images[id].data, data) {
		t.Fatalf("v0.8 create: %v via %s", f.calls, f.uploadVia)
	}

	f2 := newFake(t)
	f2.noV08 = true
	c2 := connectT(t, f2, nil)
	var pr2 progress
	id2, err := c2.UploadCollectorImage(context.Background(), "hcimig-collector-ef56", "default-container", pr2.body(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if f2.uploadVia != "v3" || !bytes.Equal(f2.images[id2].data, data) || pr2.opened != 2 {
		t.Fatalf("v3 fallback: via %s, body opened %d times, calls %v", f2.uploadVia, pr2.opened, f2.calls)
	}

	// Both refuse to create it: the error shows both requests.
	f3 := newFake(t)
	f3.v2ISOFail, f3.noV08 = true, true
	c3 := connectT(t, f3, nil)
	_, err = c3.UploadCollectorImage(context.Background(), "hcimig-collector-0000", "images", (&progress{}).body(data), int64(len(data)))
	if err == nil || !strings.Contains(err.Error(), `"image_type":"ISO_IMAGE"`) || !strings.Contains(err.Error(), `"imageType":"ISO_IMAGE"`) {
		t.Fatalf("both refused: %v", err)
	}
}

func TestCollectorImageUploadFailsCleansUp(t *testing.T) {
	f := newFake(t)
	c := connectT(t, f, nil)
	f.hook = func(method, path string) {
		if method == "PUT" {
			f.mu.Lock()
			f.injects[method+" "+path] = &inject{status: 507, body: `{"message":"container is full"}`, left: 1}
			f.mu.Unlock()
		}
	}
	data := isoBytes()
	_, err := c.UploadCollectorImage(context.Background(), "hcimig-collector-ab12", "images", (&progress{}).body(data), int64(len(data)))
	if err == nil || !strings.Contains(err.Error(), "507") || !strings.Contains(err.Error(), "container is full") || !strings.Contains(err.Error(), "images (ctr-2)") {
		t.Fatalf("got %v", err)
	}
	if f.imageCount() != 0 {
		t.Fatal("the half-made image was left on the cluster")
	}
	// Wrong names and containers are refused before anything is made.
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
	if _, err := c.UploadCollectorImage(context.Background(), "web01", "images", (&progress{}).body(data), 1); err == nil {
		t.Fatal("a non-collector image name was accepted")
	}
	if _, err := c.UploadCollectorImage(context.Background(), "hcimig-collector-x", "nope", (&progress{}).body(data), 1); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("unknown container: %v", err)
	}
	if f.count("POST") != 0 {
		t.Fatalf("calls %v", f.calls)
	}
}

func collectorImage(t *testing.T, f *fake, c *Client, name string) string {
	t.Helper()
	data := isoBytes()
	id, err := c.UploadCollectorImage(context.Background(), name, "images", (&progress{}).body(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCollectorVMCreatePowerRemove(t *testing.T) {
	f := newFake(t)
	f.networks["net-a"] = "Management"
	c := connectT(t, f, nil)
	img := collectorImage(t, f, c, "hcimig-collector-ab12")
	ctx := context.Background()
	id, err := c.CreateCollectorVM(ctx, CollectorVMSpec{Name: "hcimig-collector-ab12", Image: "hcimig-collector-ab12", Network: "Management"})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	vm := f.vms[id]
	f.mu.Unlock()
	if vm == nil {
		t.Fatalf("no VM %s", id)
	}
	b := vm.created
	got := fmt.Sprint(b)
	if b["num_vcpus"] != 2.0 || b["num_cores_per_vcpu"] != 1.0 || b["memory_mb"] != 4096.0 || b["description"] != CollectorNote {
		t.Fatalf("sizes: %s", got)
	}
	disks := b["vm_disks"].([]interface{})
	d := disks[0].(map[string]interface{})
	addr := d["disk_address"].(map[string]interface{})
	clone := d["vm_disk_clone"].(map[string]interface{})["disk_address"].(map[string]interface{})
	if len(disks) != 1 || d["is_cdrom"] != true || addr["device_bus"] != "ide" || addr["device_index"] != 0.0 || clone["vmdisk_uuid"] != "vd-"+img {
		t.Fatalf("CD-ROM from the image: %s", got)
	}
	nics := b["vm_nics"].([]interface{})
	if len(nics) != 1 || nics[0].(map[string]interface{})["network_uuid"] != "net-a" {
		t.Fatalf("NIC: %s", got)
	}
	if boot := b["boot"].(map[string]interface{}); boot["boot_device_type"] != "CDROM" {
		t.Fatalf("boot: %s", got)
	}
	if err := c.PowerOn(ctx, id); err != nil {
		t.Fatal(err)
	}
	if st, _ := c.powerState(ctx, id); st != "on" {
		t.Fatalf("power %s", st)
	}
	// Removal: off, deleted; the image goes by name.
	if err := c.RemoveCollectorVM(ctx, id); err != nil {
		t.Fatal(err)
	}
	if f.vms[id] != nil || strings.Join(f.powerCalls, ",") != "ON,OFF" {
		t.Fatalf("VM still there or power calls %v", f.powerCalls)
	}
	if n, err := c.DeleteCollectorImage(ctx, "hcimig-collector-ab12"); err != nil || n != 1 || f.imageCount() != 0 {
		t.Fatalf("image delete %d %v (%d left)", n, err, f.imageCount())
	}
	// Gone already: no error.
	if err := c.RemoveCollectorVM(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n, err := c.DeleteCollectorImage(ctx, "hcimig-collector-ab12"); err != nil || n != 0 {
		t.Fatalf("image gone: %d %v", n, err)
	}
	// A VM hcimig did not make, and an image that is not a collector's, are refused.
	other := legacyVM()
	f.addVM(other)
	if err := c.RemoveCollectorVM(ctx, other.uuid); err == nil || f.vms[other.uuid] == nil {
		t.Fatalf("someone else's VM: %v", err)
	}
	if _, err := c.DeleteCollectorImage(ctx, "hcimig-0011aabb-20260101"); err == nil {
		t.Fatal("a reader image was deleted as a collector image")
	}
}

func TestCollectorVMCreateErrors(t *testing.T) {
	f := newFake(t)
	f.networks["net-a"] = "Management"
	f.bootRefused = true
	c := connectT(t, f, nil)
	collectorImage(t, f, c, "hcimig-collector-ab12")
	ctx := context.Background()
	// The boot part refused: made again without it.
	id, err := c.CreateCollectorVM(ctx, CollectorVMSpec{Name: "hcimig-collector-ab12", Image: "hcimig-collector-ab12", Network: "net-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.vmCreates) != 2 || f.vms[id] == nil || f.vms[id].created["boot"] != nil {
		t.Fatalf("creates %v", f.vmCreates)
	}
	// Any other refusal: the error carries what was sent.
	f.failNext("POST", v2Base+"/vms", 400, 1, `{"message":"memory_mb too large"}`)
	_, err = c.CreateCollectorVM(ctx, CollectorVMSpec{Name: "hcimig-collector-cd34", Image: "hcimig-collector-ab12", Network: "Management"})
	if err == nil || !strings.Contains(err.Error(), "memory_mb too large") || !strings.Contains(err.Error(), `"vmdisk_uuid":"vd-`) || !strings.Contains(err.Error(), `"network_uuid":"net-a"`) {
		t.Fatalf("got %v", err)
	}
	if _, err := c.CreateCollectorVM(ctx, CollectorVMSpec{Name: "hcimig-collector-cd34", Image: "hcimig-collector-zz", Network: "Management"}); err == nil || !strings.Contains(err.Error(), "hcimig-collector-zz") {
		t.Fatalf("no image: %v", err)
	}
	if _, err := c.CreateCollectorVM(ctx, CollectorVMSpec{Name: "hcimig-collector-cd34", Image: "hcimig-collector-ab12", Network: "nope"}); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("no network: %v", err)
	}
}

func TestProbeCollectorPlaces(t *testing.T) {
	f := newFake(t)
	_, c := probeN(f, testPass)
	if c["collector-places"].Status != "warn" {
		t.Fatalf("no network: %+v", c["collector-places"])
	}
	f.networks["net-a"] = "Management"
	_, c = probeN(f, testPass)
	if c["collector-places"].Status != "ok" || !strings.Contains(c["collector-places"].Detail, "2 storage container(s), 1 network(s)") {
		t.Fatalf("%+v", c["collector-places"])
	}
}

// As on AOS 7.3: every container reports the same free space (one storage
// pool) and Nutanix's own containers are listed too. They are not offered,
// and the cluster's default container comes first.
func TestCollectorPlacesSharedPool(t *testing.T) {
	f := newFake(t)
	free := map[string]interface{}{"storage.user_free_bytes": "5593833713135"}
	f.mu.Lock()
	f.containers = nil
	for i, n := range []string{"SelfServiceContainer", "objectsl750a3ec316fb495a403596c460a63839", "NutanixMetadataContainer", "app-data", "default-container-25869", "NutanixManagementShare"} {
		f.containers = append(f.containers, map[string]interface{}{"storage_container_uuid": fmt.Sprintf("ctr-%d", i), "name": n, "usage_stats": free})
	}
	f.mu.Unlock()
	c := connectT(t, f, nil)
	p, err := c.CollectorPlaces(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, ct := range p.Containers {
		names = append(names, ct.Name)
	}
	if strings.Join(names, ",") != "default-container-25869,app-data" {
		t.Fatalf("containers offered: %v", names)
	}
}
