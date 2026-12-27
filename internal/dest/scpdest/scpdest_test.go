package scpdest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/trace"
)

func newDriver(t *testing.T, params map[string]string) (*Driver, *scptest.Fake) {
	t.Helper()
	return driverAsking(t, params, 2*time.Millisecond)
}

// driverAsking is newDriver with another beat of its questions. hcimig takes an SCP for silent
// after five of them and then looks once more: a test that counts the questions needs a beat
// that is longer than a pause of the test machine.
func driverAsking(t *testing.T, params map[string]string, every time.Duration) (*Driver, *scptest.Fake) {
	t.Helper()
	f := scptest.New(t)
	c, err := scp.New(scp.Config{URL: f.URL(), Fingerprint: f.Fingerprint(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey,
		PollEvery: every, ReadsPerMinute: 6000000, WritesPerMinute: 6000000, BlockWait: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	p := map[string]string{"pool": scptest.PoolA, "network": "copy-net"}
	for k, v := range params {
		p[k] = v
	}
	d, err := New(c, f.URL(), p)
	if err != nil {
		t.Fatal(err)
	}
	oldPoll, oldShown, oldBeside := pollEvery, shownWait, beside
	pollEvery, shownWait, beside = 2*time.Millisecond, 10*time.Millisecond, func(f func()) { f() }
	t.Cleanup(func() {
		pollEvery, shownWait, beside = oldPoll, oldShown, oldBeside
		plainSCPs.Delete(d.key + "|" + d.pool()) // the port may come again
		lateTypes.Delete(d.key + "|" + d.pool())
	})
	content := []byte("hcimig boot image " + strings.Repeat("x", 4096))
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-abc123.iso", Size: int64(len(content)), Open: func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(content)), nil
		}}, nil
	})
	t.Cleanup(func() { dest.SetSiteImage(nil) })
	return d, f
}

func cdsOf(rec map[string]interface{}) map[string]string {
	out := map[string]string{}
	for _, c := range rec["cdroms"].([]interface{}) {
		cm := c.(map[string]interface{})
		out[cm["id"].(string)] = cm["location"].(string)
	}
	return out
}

// onVirtIO: every disk of the VM says that it is a VirtIO disk.
func onVirtIO(rec map[string]interface{}) bool {
	for _, d := range rec["disks"].([]interface{}) {
		if fmt.Sprint(d.(map[string]interface{})["use_virtio"]) != "1" {
			return false
		}
	}
	return true
}

// SCP takes a CD drive on ide2 and ide3 only. While the second one came after the disks, no
// machine with three disks or more got its new VM (the lab, 2026-12-26).
func TestBothCDDrivesHaveTheirPlaceBesideManyDisks(t *testing.T) {
	for _, c := range []struct {
		disks       int
		bus         string
		onIDE       bool
		want, tools string
		seen        int
	}{
		{1, "virtio", false, "ide0", scptest.ToolsISO, 0},
		{2, "virtio", false, "ide0 ide1", scptest.ToolsISO, 0},
		{3, "virtio", false, "ide0 ide1 ide4", scptest.ToolsISO, 2},
		{4, "virtio", false, "ide0 ide1 ide4 ide5", scptest.ToolsISO, 2},
		{9, "virtio", false, "ide0 ide1 ide4 ide5 ide6 ide7 ide8 ide9 ide10", scptest.ToolsISO, 2},
		{2, "ide", true, "ide0 ide1", scptest.ToolsISO, 0},
		// On IDE a system sees ide0 to ide3: the third disk comes before the tools.
		{3, "ide", true, "ide0 ide1 ide3", "", 0},
		{3, "virtio", true, "ide0 ide1 ide3", "", 0},
	} {
		d, f := newDriver(t, nil)
		spec := &dest.VMSpec{Name: "hcimig-mig-disks", CPUs: 1, MemoryMB: 1024, Firmware: "bios", DiskBus: c.bus, OnIDE: c.onIDE, OS: "Ubuntu 22.04",
			NICs: []dest.NICSpec{{Model: "virtio", Connect: true}}}
		for i := 0; i < c.disks; i++ {
			spec.DiskMB = append(spec.DiskMB, int64(1024*(i+1)))
		}
		vm, err := d.Create(spec)
		if err != nil {
			t.Errorf("%d disks, %s: %v", c.disks, c.bus, err)
			continue
		}
		rec := f.Record(vm.ID)
		var ids []string
		for _, x := range rec["disks"].([]interface{}) {
			ids = append(ids, x.(map[string]interface{})["id"].(string))
		}
		cds := cdsOf(rec)
		if got := strings.Join(ids, " "); got != c.want || cds["ide3"] != c.tools || !strings.Contains(cds["ide2"], "hcimig-site-") {
			t.Errorf("%d disks, %s: disks %s, want %s; CD drives %v", c.disks, c.bus, got, c.want, cds)
		}
		if vm.NoTools != (c.tools == "") || vm.IDESeen != c.seen {
			t.Errorf("%d disks, %s: no tools %v, seen on IDE %d, want %d", c.disks, c.bus, vm.NoTools, vm.IDESeen, c.seen)
		}
	}
}

// The whole life of a VM made through SCP alone, as a Windows migration
// uses it: made as Linux with VirtIO disks and the tools ISO, started,
// tools confirmed, switched to its disk, given its Windows type and the
// source's MAC, started; then removed.
func TestSCPRouteWholeVM(t *testing.T) {
	d, f := newDriver(t, nil)
	spec := &dest.VMSpec{Name: "hcimig-mig-win", CPUs: 2, MemoryMB: 2560, Firmware: "uefi", DiskMB: []int64{40960, 10240}, DiskBus: "virtio",
		OS: "Microsoft Windows Server 2019 Standard", NICs: []dest.NICSpec{{Model: "e1000", Connect: true, MAC: "00:50:56:aa:bb:cc"}}}
	if err := d.Check(spec); err != nil {
		t.Fatal(err)
	}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if f.Images()["hcimig-site-abc123"] == "" {
		t.Fatalf("boot image not uploaded: %v", f.Images())
	}
	rec := f.Record(vm.ID)
	cds := cdsOf(rec)
	if !strings.HasPrefix(cds["ide2"], scptest.DatastoreA+":iso/hcimig-site-abc123_acmp_") || cds["ide3"] != scptest.ToolsISO {
		t.Fatalf("CD drives %v (disks ide0, ide1; tools after them)", cds)
	}
	if rec["_kernel"] != "linux" || rec["memory_mb"] != 3072.0 || rec["advance_param"].(map[string]interface{})["bios"].(map[string]interface{})["bios_type"] != "UEFI" {
		t.Fatalf("made as %v, %v MB, %v", rec["_kernel"], rec["memory_mb"], rec["advance_param"])
	}
	if len(vm.MACs) != 1 || strings.EqualFold(vm.MACs[0], "00:50:56:aa:bb:cc") {
		t.Fatalf("while it copies the VM must have an address of its own: %v", vm.MACs)
	}
	if err := d.BootImage(vm, spec); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.Power(vm); st != "running" {
		t.Fatalf("power %q", st)
	}
	if err := d.LoadTools(vm); err != nil {
		t.Fatal(err)
	}
	if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: spec.OS, MACs: []string{"00:50:56:aa:bb:cc"}, Start: true}); err != nil {
		t.Fatal(err)
	}
	rec = f.Record(vm.ID)
	for id, loc := range cdsOf(rec) {
		if loc != "" {
			t.Fatalf("CD drive %s still holds %s", id, loc)
		}
	}
	ap := rec["advance_param"].(map[string]interface{})
	if rec["_kernel"] != "windows" || ap["boot_order"] != "dc" || !onVirtIO(rec) || ap["bios"].(map[string]interface{})["bios_type"] != "UEFI" {
		t.Fatalf("after the switch: %v %v", rec["_kernel"], ap)
	}
	if got := f.Server("hcimig-mig-win"); !strings.EqualFold(got.MAC, "00:50:56:aa:bb:cc") || got.Status != "running" {
		t.Fatalf("after the switch: %+v", got)
	}
	if ok, err := d.ToolsRunning(vm); err != nil || ok {
		t.Fatalf("tools %v %v", ok, err)
	}
	f.SetTools(vm.ID, 1)
	if ok, _ := d.ToolsRunning(vm); !ok {
		t.Fatal("tools not seen")
	}
	if err := d.Remove(vm); err != nil {
		t.Fatal(err)
	}
	if f.Record(vm.ID) != nil {
		t.Fatal("not removed")
	}
	// Asked about its tools SCP says 404: the VM is gone, and SCP is there.
	if ok, err := d.ToolsRunning(vm); ok || !errors.Is(err, dest.ErrVMGone) {
		t.Fatalf("a VM that was deleted: %v %v", ok, err)
	}
	if err := d.Remove(vm); !errors.Is(err, dest.ErrVMGone) {
		t.Fatalf("deleting a VM that was deleted: %v", err)
	}
}

// One disk: the tools CD may not take ide1 (SCP keeps ide0 and ide1 for
// disks), as the real SCP refused.
func TestSCPRouteOneDiskCDs(t *testing.T) {
	d, f := newDriver(t, nil)
	spec := &dest.VMSpec{Name: "one", CPUs: 1, MemoryMB: 2048, DiskMB: []int64{2048}, DiskBus: "virtio", NICs: []dest.NICSpec{{Connect: true}}}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if cds := cdsOf(f.Record(vm.ID)); cds["ide3"] != scptest.ToolsISO || !strings.Contains(cds["ide2"], "hcimig-site-") {
		t.Fatalf("CD drives %v", cds)
	}
}

// A second VM finds the image already there: no second upload.
func TestSCPRouteImageOnce(t *testing.T) {
	d, f := newDriver(t, nil)
	var said []int
	spec := &dest.VMSpec{Name: "a", CPUs: 1, MemoryMB: 2048, DiskMB: []int64{2048}, DiskBus: "virtio", NICs: []dest.NICSpec{{Connect: true}},
		ImageUp: func(percent int) { said = append(said, percent) }}
	if _, err := d.Create(spec); err != nil {
		t.Fatal(err)
	}
	// The first VM waits for it, and hears so.
	if n := len(said); n < 3 || said[0] != 0 || said[n-2] != 100 || said[n-1] != -1 {
		t.Fatalf("said while the image went up: %v", said)
	}
	spec.Name, said = "b", nil
	if _, err := d.Create(spec); err != nil {
		t.Fatal(err)
	}
	if n := len(f.Calls("PUT /janus/20180725/images/")); n != 1 || len(said) != 0 {
		t.Fatalf("%d uploads, said %v", n, said)
	}
}

// Without a datastore named, the virtual one (aSAN), not the larger iSCSI
// one; the iSCSI one when named.
func TestSCPRouteVirtualDatastoreByDefault(t *testing.T) {
	d, _ := newDriver(t, nil)
	ds, _, err := d.datastore(context.Background())
	if err != nil || ds.ID != scptest.DatastoreA {
		t.Fatalf("automatic took %+v (%v)", ds, err)
	}
	d, _ = newDriver(t, map[string]string{"storage": "SAN-LUN"})
	if ds, _, err := d.datastore(context.Background()); err != nil || ds.ID != "san-lun-a" {
		t.Fatalf("named: %+v (%v)", ds, err)
	}
}

// What is wrong is said before anything is made.
func TestSCPRouteCheck(t *testing.T) {
	d, _ := newDriver(t, map[string]string{"network": "nope"})
	spec := &dest.VMSpec{Name: "a", CPUs: 1, MemoryMB: 2048, DiskMB: []int64{2048}, NICs: []dest.NICSpec{{Connect: true}}}
	if err := d.Check(spec); err == nil || !strings.Contains(err.Error(), `no classic network or edge port group "nope"`) || !strings.Contains(err.Error(), "copy-net") {
		t.Fatalf("got %v", err)
	}
	d, _ = newDriver(t, map[string]string{"storage": "other"})
	if err := d.Check(spec); err == nil || !strings.Contains(err.Error(), `no datastore "other"`) {
		t.Fatalf("got %v", err)
	}
	spec.DiskMB = []int64{9000000}
	d, _ = newDriver(t, nil)
	if err := d.Check(spec); err == nil || !strings.Contains(err.Error(), "GB free") {
		t.Fatalf("got %v", err)
	}
}

// An update of the boot image puts the new one into the CD drive.
func TestSCPRouteReimage(t *testing.T) {
	d, f := newDriver(t, nil)
	spec := &dest.VMSpec{Name: "r", CPUs: 1, MemoryMB: 2048, DiskMB: []int64{2048}, DiskBus: "virtio", NICs: []dest.NICSpec{{Connect: true}}}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte("newer image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-def456.iso", Size: int64(len(content)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil }}, nil
	})
	if err := d.Reimage(vm); err != nil {
		t.Fatal(err)
	}
	if cds := cdsOf(f.Record(vm.ID)); !strings.Contains(cds["ide2"], "hcimig-site-def456_acmp_") {
		t.Fatalf("CD drives %v", cds)
	}
	if f.Server("r").Status != "running" {
		t.Fatal("not started")
	}
}

func TestGuestOSFor(t *testing.T) {
	for in, want := range map[string]string{
		"Microsoft Windows Server 2022 Datacenter": "windows/server-2022",
		"Windows 10 Pro":             "windows/desktop-10",
		"Ubuntu 22.04.4 LTS":         "linux/ubuntu",
		"Rocky Linux 9.4":            "linux/rocky",
		"Red Hat Enterprise Linux 8": "linux/redhat",
		"AlmaLinux 9":                "linux/almaLinux",
		"Some Linux":                 "linux/kernel-5.X",
	} {
		g := scp.GuestOSFor(in)
		if g.Kernel+"/"+g.Distribution != want {
			t.Errorf("%s: %s/%s, want %s", in, g.Kernel, g.Distribution, want)
		}
	}
}

// A new boot image deletes this manager's older ones that no VM holds;
// another manager's images and one still in a CD drive are kept.
func TestSCPRouteOldImagesRemoved(t *testing.T) {
	d, f := newDriver(t, map[string]string{"_manager": "m1"})
	c := d.c
	site := func(name string) {
		b := []byte("image " + name)
		dest.SetSiteImage(func() (*dest.Image, error) {
			return &dest.Image{Name: name + ".iso", Size: int64(len(b)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }}, nil
		})
	}
	spec := func(n string) *dest.VMSpec {
		return &dest.VMSpec{Name: n, CPUs: 1, MemoryMB: 2048, DiskMB: []int64{2048}, DiskBus: "virtio", NICs: []dest.NICSpec{{Connect: true}}}
	}
	// v0 of m1: its VM gone, the image unused.
	site("hcimig-site-v0")
	vm, err := d.Create(spec("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Remove(vm); err != nil {
		t.Fatal(err)
	}
	// w0 of another manager, unused too.
	d2, err := New(c, f.URL(), map[string]string{"pool": scptest.PoolA, "network": "copy-net", "_manager": "m2"})
	if err != nil {
		t.Fatal(err)
	}
	site("hcimig-site-w0")
	vm2, err := d2.Create(spec("b"))
	if err != nil {
		t.Fatal(err)
	}
	if err := d2.Remove(vm2); err != nil {
		t.Fatal(err)
	}
	// v1 of m1: a VM that still copies holds it.
	site("hcimig-site-v1")
	if _, err := d.Create(spec("c")); err != nil {
		t.Fatal(err)
	}
	if ims := f.Images(); ims["hcimig-site-v0"] != "" || ims["hcimig-site-w0"] == "" || ims["hcimig-site-v1"] == "" {
		t.Fatalf("after v1: %v (v0 deleted, w0 and v1 kept)", ims)
	}
	// v2: v1 is still in VM c's CD drive, so it stays.
	site("hcimig-site-v2")
	if _, err := d.Create(spec("e")); err != nil {
		t.Fatal(err)
	}
	if ims := f.Images(); ims["hcimig-site-v1"] == "" || ims["hcimig-site-v2"] == "" || ims["hcimig-site-w0"] == "" {
		t.Fatalf("after v2: %v", ims)
	}
}

// For that every VM that hcimig made in the pool is read, those that were migrated long ago
// too, and SCP takes seconds for each: no new VM waits for it. One that is deleted meanwhile
// holds no image.
func TestNoNewVMWaitsForTheOlderImages(t *testing.T) {
	d, f := newDriver(t, map[string]string{"_manager": "m1"})
	create := func(name string) *dest.VM {
		t.Helper()
		spec := ownSpec()
		spec.Name = name
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		return vm
	}
	was, gone := create("hcimig-mig-was"), create("hcimig-mig-gone")
	f.SetImage(f.AddImage("hcimig-site-older", scptest.PoolA), scptest.AdminID, 1, imageDesc("m1"))
	b := []byte("a newer boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-newer.iso", Size: int64(len(b)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(b)), nil }}, nil
	})
	removed := make(chan struct{})
	beside = func(f func()) {
		go func() {
			defer close(removed)
			f()
		}()
	}
	reading, made := make(chan struct{}, 9), make(chan struct{})
	f.Under = func(method, path string) {
		if method != "GET" || !strings.HasSuffix(path, "/servers/"+was.ID) {
			return
		}
		reading <- struct{}{}
		select {
		case <-made:
		case <-time.After(time.Second):
			t.Error("the VMs from before are read first")
		}
	}
	wait := func(c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			t.Fatal("the older images are not looked after beside the creation")
		}
	}
	create("hcimig-mig-next")
	wait(reading)
	if err := d.Remove(gone); err != nil {
		t.Error(err)
	}
	close(made)
	wait(removed)
	if ims := f.Images(); ims["hcimig-site-older"] != "" || ims["hcimig-site-abc123"] == "" || ims["hcimig-site-newer"] == "" {
		t.Fatalf("images %v: only the one that no VM holds goes", ims)
	}
}

// Field report 2026-12-04 (SCP 6.11.3): "The image file
// (data2/iso/hcimig-site-..._acmp_0fdf.iso) does not exist" on every
// datastore of the pool. The VM is then made on the chosen datastore
// without the image, and the image goes into its CD drive by id.
//
// The lab SCP 6.12.0 (2026-12-05) says the same thing without the word
// "image" ("The ISO file does not exist. Please check the CD/DVD
// configuration of the VM and try again."), for an image named by hand:
// the VM must be made by id then too.
func TestCreateImageByIDWhenItsFileIsElsewhere(t *testing.T) {
	for _, as612 := range []bool{false, true} {
		for _, noTools := range []bool{false, true} {
			createByID(t, noTools, as612)
		}
	}
}

func TestNoSuchImageInEveryReleasesWords(t *testing.T) {
	for _, s := range []string{
		"Create VM operation failed. Error: The image file (data2/iso/hcimig-site-1_acmp_0fdf.iso) does not exist.",
		"The ISO file does not exist. Please check the CD/DVD configuration of the VM and try again.",
		"Resource pool residing the virtual machine does not have the image mounted with the driver, possibly because the image has been deleted. Please check and try again.",
	} {
		if !noSuchImage(errors.New(s)) {
			t.Fatalf("not taken as a missing image file: %q", s)
		}
	}
	for _, s := range []string{"Allocation failed: the tenant's quota of vCPU is used up", "The storage policy does not exist or the datastore does not support it."} {
		if noSuchImage(errors.New(s)) {
			t.Fatalf("taken as a missing image file: %q", s)
		}
	}
	if noSuchImage(nil) {
		t.Fatal("no error is not a missing image")
	}
}

func createByID(t *testing.T, noTools, as612 bool) {
	d, f := newDriver(t, nil)
	f.OtherImageFiles, f.NoToolsISO, f.ISOWording612 = true, noTools, as612
	spec := &dest.VMSpec{Name: "hcimig-mig-byid", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.Record(vm.ID)
	img := f.Images()["hcimig-site-abc123"]
	var got string
	for _, c := range rec["cdroms"].([]interface{}) {
		cm := c.(map[string]interface{})
		if cm["id"] == "ide2" {
			got, _ = cm["image_id"].(string)
		}
	}
	if img == "" || got != img {
		t.Fatalf("ide2 holds %q, the boot image is %q: %v", got, img, rec["cdroms"])
	}
	if n := len(rec["cdroms"].([]interface{})); n != 1 {
		t.Fatalf("%d CD drives: SCP keeps only the drive it is given", n)
	}
}

// Checkup finds, without making anything, what the first machine would
// otherwise find: a network or a datastore the pool does not have.
func TestCheckupFindsWhatTheFirstVMWould(t *testing.T) {
	d, _ := newDriver(t, nil)
	got := map[string]Finding{}
	for _, f := range d.Checkup() {
		got[f.ID] = f
	}
	for _, id := range []string{"scp-datastore", "scp-room", "scp-network", "scp-image"} {
		if f, ok := got[id]; !ok || f.Err != nil || f.Detail == "" {
			t.Fatalf("%s: %+v", id, f)
		}
	}
	if !strings.Contains(got["scp-network"].Detail, "copy-net") || !strings.Contains(got["scp-image"].Detail, "uploaded when the first new VM is made") {
		t.Fatalf("details: %q / %q", got["scp-network"].Detail, got["scp-image"].Detail)
	}
	bad, _ := newDriver(t, map[string]string{"network": "no-such-net", "storage": "no-such-store"})
	got = map[string]Finding{}
	for _, f := range bad.Checkup() {
		got[f.ID] = f
	}
	if e := got["scp-network"].Err; e == nil || !strings.Contains(e.Error(), `"no-such-net"`) || !strings.Contains(e.Error(), "copy-net") {
		t.Fatalf("network: %v", e)
	}
	if e := got["scp-datastore"].Err; e == nil || !strings.Contains(e.Error(), `no datastore "no-such-store"`) {
		t.Fatalf("datastore: %v", e)
	}
}

// A destination that names a storage policy makes its VMs with it; one
// the datastore does not have is refused before anything is made, with
// the policies it has; with none named nothing is sent.
func TestStoragePolicyOfTheDestination(t *testing.T) {
	spec := &dest.VMSpec{Name: "hcimig-mig-pol", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	d, f := newDriver(t, map[string]string{"storage": scptest.DatastoreA, "storage_policy": "2_replica_high_performance"})
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Record(vm.ID)["storage_policy_id"]; got != scptest.PolicyFast {
		t.Fatalf("made with storage policy %v, want %s", got, scptest.PolicyFast)
	}
	if vm.NoTools {
		t.Fatal("made with both CD drives: the tools ISO is in the VM")
	}
	var line Finding
	for _, x := range d.Checkup() {
		if x.ID == "scp-policy" {
			line = x
		}
	}
	if line.Err != nil || !strings.Contains(line.Detail, "2_replica_high_performance on VirtualDatastore1") {
		t.Fatalf("check line: %+v", line)
	}

	// None named: not sent, no check line.
	d, f = newDriver(t, nil)
	if vm, err = d.Create(spec); err != nil {
		t.Fatal(err)
	}
	if got := f.Record(vm.ID)["storage_policy_id"]; got != "" {
		t.Fatalf("no policy named, yet %v was sent", got)
	}
	for _, x := range d.Checkup() {
		if x.ID == "scp-policy" {
			t.Fatalf("a check line without a policy named: %+v", x)
		}
	}

	// One the datastore does not have: refused with what it has, no VM.
	d, f = newDriver(t, map[string]string{"storage": scptest.DatastoreA, "storage_policy": "gold"})
	if _, err = d.Create(spec); err == nil || !strings.Contains(err.Error(), `no storage policy "gold"`) || !strings.Contains(err.Error(), "2_replica") {
		t.Fatalf("unknown policy: %v", err)
	}
	if len(f.Calls("POST /janus/20180725/servers/config")) != 0 {
		t.Fatal("a VM was asked for with a policy that is not there")
	}
	// An SCP that does not list policies: said so, with what to do.
	d, f = newDriver(t, map[string]string{"storage": scptest.DatastoreA, "storage_policy": scptest.PolicyFast})
	f.NoPolicyList = true
	if _, err = d.Create(spec); err == nil || !strings.Contains(err.Error(), "clear the destination's storage policy") {
		t.Fatalf("no policy list: %v", err)
	}
}

// A destination that names an image already in SCP boots its new VMs from
// it and uploads nothing; an image that is not there is refused with what
// to do.
func TestBootImageAlreadyInSCP(t *testing.T) {
	spec := &dest.VMSpec{Name: "hcimig-mig-img", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	d, f := newDriver(t, map[string]string{"image": "hcimig-by-hand"})
	if _, err := d.Create(spec); err == nil || !strings.Contains(err.Error(), `SCP has no image "hcimig-by-hand"`) {
		t.Fatalf("an image that is not in SCP: %v", err)
	}
	id := f.AddImage("hcimig-by-hand", scptest.PoolA)
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range f.Record(vm.ID)["cdroms"].([]interface{}) {
		found = found || c.(map[string]interface{})["image_id"] == id
	}
	if !found {
		t.Fatalf("the named image is not in the VM's CD drives: %v", f.Record(vm.ID)["cdroms"])
	}
	if _, own := f.Images()["hcimig-site-abc123"]; own || len(f.Calls("POST /janus/20180725/images")) != 0 {
		t.Fatal("the manager uploaded its own image although one was named")
	}
	var line Finding
	for _, x := range d.Checkup() {
		if x.ID == "scp-image-named" {
			line = x
		}
	}
	if line.Err != nil || !strings.Contains(line.Detail, "hcimig-by-hand, an image already in SCP") {
		t.Fatalf("check line: %+v", line)
	}
	// In another pool only: refused.
	d, f = newDriver(t, map[string]string{"image": "elsewhere"})
	f.AddImage("elsewhere", scptest.PoolB)
	if _, err := d.Create(spec); err == nil || !strings.Contains(err.Error(), "is not in resource pool") {
		t.Fatalf("an image of another pool: %v", err)
	}
	// The check says so under its own id: the manager blocks on it,
	// because nothing would be uploaded in its place.
	for _, x := range d.Checkup() {
		if x.ID == "scp-image" || (x.ID == "scp-image-named" && x.Err == nil) {
			t.Fatalf("a named image that is not usable: %+v", x)
		}
	}
}

// The manager installer (hcimig-manager.iso put into SCP by hand) is
// refused by name: a new VM started from it became a second manager and
// never reported in (a site, 2026-12-08). Nothing is made, the check says
// why, and the manager's own site image is the way out.
func TestManagerInstallerIsNotABootImage(t *testing.T) {
	spec := &dest.VMSpec{Name: "hcimig-mig-inst", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	for _, name := range []string{"hcimig-manager", "HCIMIG-Manager.iso", "hcimig-manager-2026.12.07"} {
		d, f := newDriver(t, map[string]string{"image": name})
		f.AddImage(name, scptest.PoolA)
		if _, err := d.Create(spec); err == nil || !strings.Contains(err.Error(), "is the hcimig-manager installer") || !strings.Contains(err.Error(), "hcimig-site-") {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.Calls("POST /janus/20180725/servers/config")) != 0 {
			t.Fatalf("%s: a VM was asked for", name)
		}
		var line Finding
		for _, x := range d.Checkup() {
			if x.ID == "scp-image-named" {
				line = x
			}
		}
		if line.Err == nil || !strings.Contains(line.Err.Error(), "installer") {
			t.Fatalf("%s: check line: %+v", name, line)
		}
	}
	for _, ok := range []string{"hcimig-site-abc123", "hcimig-by-hand", "boot-hcimig-manager"} {
		if why := dest.ManagerInstaller(ok); why != "" {
			t.Fatalf("%s refused: %s", ok, why)
		}
	}
}

// A VM whose boot image went in by id has no tools ISO: the VM says so,
// and so does every VM after a restart from a newer image.
func TestNoToolsISOIsSaidOnTheVM(t *testing.T) {
	d, f := newDriver(t, nil)
	f.OtherImageFiles = true
	spec := &dest.VMSpec{Name: "hcimig-mig-nt", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio", NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if !vm.NoTools {
		t.Fatal("made with the image by id, yet the VM does not say its tools ISO is missing")
	}
	var td dest.ToolsDropper = d
	if !td.ReimageDropsTools() {
		t.Fatal("a restart from a newer image takes the tools ISO out")
	}
}

// The deep check makes a VM as a migration does, reads it and deletes it:
// what SCP refuses only when a VM is made shows here, in SCP's words, and
// a test VM that could not be removed is named.
func TestDeepCheckMakesAndDeletesATestVM(t *testing.T) {
	d, f := newDriver(t, nil)
	detail, left, err := d.DeepCheck()
	if err != nil || left != "" {
		t.Fatalf("deep: %v leftover %q", err, left)
	}
	for _, want := range []string{"test VM hcimig-check-", "made (id ", "never started", "read back", "deleted"} {
		if !strings.Contains(detail, want) {
			t.Fatalf("detail %q lacks %q", detail, want)
		}
	}
	name := strings.Fields(strings.TrimPrefix(detail, "test VM "))[0]
	name = strings.TrimSuffix(name, ":")
	if st := f.Server(name); st.ID != "" {
		t.Fatalf("the test VM %s is still in SCP: %+v", name, st)
	}
	if n := len(f.Calls("DELETE /janus/20180725/servers/")); n != 1 {
		t.Fatalf("%d deletes", n)
	}
	// SCP refuses the VM (as the host name was on 2026-12-04): its words,
	// nothing left behind.
	f.FailCreate = "The length of hostname('s element) is 0, which is less than the minimum length (1)."
	_, left, err = d.DeepCheck()
	if err == nil || !strings.Contains(err.Error(), "making the test VM hcimig-check-") || !strings.Contains(err.Error(), "length of hostname") || left != "" {
		t.Fatalf("a refused VM: %v leftover %q", err, left)
	}
	// Made, but SCP will not delete it: named, so a person can.
	f.FailCreate, f.FailDelete = "", "The VM is locked by another task."
	_, left, err = d.DeepCheck()
	if err == nil || !strings.HasPrefix(left, "hcimig-check-") || !strings.Contains(left, "(id ") || !strings.Contains(err.Error(), "could not be removed") || !strings.Contains(err.Error(), "locked by another task") {
		t.Fatalf("a VM that stays: %v leftover %q", err, left)
	}
}

// The room line: the cluster's memory and CPU as SCP reports them; a
// cluster short of memory or busy is told with its figures.
func TestCheckupRoomOfTheCluster(t *testing.T) {
	d, f := newDriver(t, nil)
	room := func() Finding {
		for _, x := range d.Checkup() {
			if x.ID == "scp-room" {
				return x
			}
		}
		t.Fatal("no room line")
		return Finding{}
	}
	if r := room(); r.Err != nil || r.Detail != "cluster-a: 128 of 256 GB of memory free, CPU 25% busy" {
		t.Fatalf("room: %+v", r)
	}
	f.SetClusterUse(scptest.PoolA, 250000, 95000)
	r := room()
	if r.Err == nil || !strings.Contains(r.Err.Error(), "cluster cluster-a has 12 GB of memory free") || !strings.Contains(r.Err.Error(), "CPU is 95% busy") || !strings.Contains(r.Err.Error(), "may not start") {
		t.Fatalf("a short cluster: %+v", r)
	}
}

// A VM whose creation failed half way: deleted only under the name hcimig
// gave it; one SCP no longer has is left alone.
func TestRemoveHalfMade(t *testing.T) {
	d, f := newDriver(t, nil)
	vm, err := d.Create(&dest.VMSpec{Name: "erp-01-hci", OS: "linux", CPUs: 1, MemoryMB: 1024, DiskMB: []int64{1024}, Firmware: "bios", DiskBus: "virtio",
		NICs: []dest.NICSpec{{Model: "virtio", Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := d.RemoveHalfMade(vm.ID, "somebody-elses-vm"); err == nil || gone || !strings.Contains(err.Error(), `is called "erp-01-hci", not "somebody-elses-vm"`) || f.Server("erp-01-hci").ID == "" {
		t.Fatalf("another name: gone %v err %v", gone, err)
	}
	if gone, err := d.RemoveHalfMade(vm.ID, "erp-01-hci"); err != nil || gone || f.Server("erp-01-hci").ID != "" {
		t.Fatalf("its own: gone %v err %v", gone, err)
	}
	if gone, err := d.RemoveHalfMade(vm.ID, "erp-01-hci"); err != nil || !gone {
		t.Fatalf("already gone: gone %v err %v", gone, err)
	}
}

// SCP 6.12.0 refused a power-off with an error of its own (HTTP 500, no
// task) and took the same call a quarter of an hour later (lab,
// 2026-12-05): the cutover step failed on it. Now asked again.
func TestPowerOffRefusedBySCPIsAskedAgain(t *testing.T) {
	old := stopAgainWait
	stopAgainWait = 5 * time.Millisecond
	defer func() { stopAgainWait = old }()
	mk := func() (*Driver, *scptest.Fake, *dest.VM) {
		d, f := newDriver(t, nil)
		spec := &dest.VMSpec{Name: "hcimig-mig-lin", CPUs: 1, MemoryMB: 1024, DiskMB: []int64{20480}, DiskBus: "virtio", OS: "Ubuntu 22.04",
			NICs: []dest.NICSpec{{Model: "virtio", Connect: true}}}
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		if err := d.BootImage(vm, spec); err != nil {
			t.Fatal(err)
		}
		return d, f, vm
	}
	stops := func(f *scptest.Fake) int {
		n := 0
		for _, c := range f.Calls("POST ") {
			if strings.HasSuffix(strings.SplitN(c, "?", 2)[0], "/stop") {
				n++
			}
		}
		return n
	}

	// Refused twice, taken the third time.
	d, f, vm := mk()
	f.FailStops = 2
	if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04"}); err != nil {
		t.Fatalf("refused twice: %v", err)
	}
	if st, _ := d.Power(vm); st != "stopped" || stops(f) != 3 {
		t.Fatalf("power %q after %d power-offs, want stopped after 3", st, stops(f))
	}

	// Refused, but the VM went off: not asked again.
	d, f, vm = mk()
	f.FailStops, f.StopsAnyway = 1, true
	if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04"}); err != nil {
		t.Fatalf("refused but off: %v", err)
	}
	if stops(f) != 1 {
		t.Fatalf("%d power-offs, want 1", stops(f))
	}

	// Refused because SCP moves the VM to another node: asked again when it has arrived there,
	// and not before.
	poll := pollEvery
	pollEvery = time.Millisecond
	defer func() { pollEvery = poll }()
	d, f, vm = mk()
	f.Moves = 9
	if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04"}); err != nil {
		t.Fatalf("refused during a move: %v", err)
	}
	if st, _ := d.Power(vm); st != "stopped" || stops(f) != 2 {
		t.Fatalf("a move: power %q after %d power-offs, want stopped after 2", st, stops(f))
	}

	// Refused every time: an error after four tries, and nothing was switched.
	d, f, vm = mk()
	f.FailStops = 99
	err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04"})
	if err == nil || !strings.Contains(err.Error(), "powering off: SCP refused it 4 times") || !strings.Contains(err.Error(), "BaseException") {
		t.Fatalf("always refused: %v", err)
	}
	if stops(f) != 4 {
		t.Fatalf("%d power-offs, want 4", stops(f))
	}
	if st, _ := d.Power(vm); st != "running" {
		t.Fatalf("power %q", st)
	}
	for id, loc := range cdsOf(f.Record(vm.ID)) {
		if id == "ide2" && loc == "" {
			t.Fatal("the boot image was taken out of a VM that was never powered off")
		}
	}
}

// The disks are dynamic, and NUMA, the KVM clock and Pause-Loop Exiting are on,
// as for a VM made on HCI; an SCP that refuses to be told makes it as before.
func TestSettingsAsOnHCIThroughSCP(t *testing.T) {
	for _, old := range []bool{false, true} {
		d, f := newDriver(t, nil)
		f.OldDisks = old
		spec := lostSpec("Debian GNU/Linux 12")
		spec.DiskMB = []int64{40 << 10, 20 << 20}
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		r, alloc := f.Record(vm.ID), ""
		for _, x := range r["disks"].([]interface{}) {
			alloc += fmt.Sprint(x.(map[string]interface{})["preallocate"], " ")
		}
		got := fmt.Sprint(alloc, r["_numa"], " ", r["_kvmclock"], " ", r["_ple"])
		if want := map[bool]string{false: "metadata off 1 1 1", true: "off off 0 0 0"}[old]; got != want {
			t.Errorf("old %v: %s, want %s", old, got, want)
		}
		// A VM made without them gets them at the switch.
		if err := d.BootDisk(vm, dest.BootOptions{OS: "Debian GNU/Linux 12", Virtio: true}); err != nil {
			t.Fatal(err)
		}
		if r = f.Record(vm.ID); fmt.Sprint(r["_kvmclock"], r["_ple"]) != "1 1" {
			t.Errorf("old %v, after the switch: KVM clock %v, Pause-Loop Exiting %v", old, r["_kvmclock"], r["_ple"])
		}
	}
}

// An SCP that refuses these settings is asked without them after the second
// VM, and after the first when it kept the VM it refused: a person deletes
// that one and tries again, and must not get the same no for ever. One no
// that had another reason is no reason to do without them.
func TestSettingsRefused(t *testing.T) {
	quickLost(t)
	d, f := newDriver(t, nil)
	spec := lostSpec("Debian GNU/Linux 12")
	numa := ""
	for i, old := range []bool{true, false, true, true, true} {
		f.OldDisks, spec.Name = old, fmt.Sprint("app", i)
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		numa += fmt.Sprint(f.Record(vm.ID)["_numa"], " ")
	}
	if n := len(f.Calls("POST /janus/20180725/servers/config")); n != 8 || numa != "0 1 0 0 0 " {
		t.Errorf("%d VMs asked for, NUMA %s; want 8 (2, 1, 2, 2 and 1) and 0 1 0 0 0", n, numa)
	}
	d, f = newDriver(t, nil)
	f.OldDisks, f.KeepRefused = true, true
	left, err := d.Create(spec)
	if err == nil || left == nil || left.ID == "" {
		t.Fatalf("a refused VM that SCP kept: %+v %v", left, err)
	}
	if gone, err := d.RemoveHalfMade(left.ID, spec.Name); gone || err != nil {
		t.Fatal(gone, err)
	}
	for i := 0; i < 2; i++ {
		spec.Name = fmt.Sprint("web", i)
		if _, err := d.Create(spec); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(f.Calls("POST /janus/20180725/servers/config")); n != 3 {
		t.Errorf("%d VMs asked for, want 3: one refused, two made", n)
	}
	d, f = newDriver(t, nil)
	f.FailCreate = "No room."
	if left, err := d.Create(spec); err == nil || left != nil {
		t.Fatalf("no room: %+v %v", left, err)
	}
	f.FailCreate = ""
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if r := f.Record(vm.ID); fmt.Sprint(r["_numa"]) != "1" {
		t.Errorf("after a no about the room: NUMA %v", r["_numa"])
	}
}

// An SCP whose program fails on an order (HTTP 500, an exception as text) has said
// no, when it does not show what was asked for either: what may be the reason is left
// out then, as after a no in words. A VM that it never takes is a failure of that
// machine: waited for, it would hold up every new VM after it.
func TestAnErrorOfSCPsOwnThatIsItsNo(t *testing.T) {
	quickLost(t)
	d, f := newDriver(t, nil)
	f.Chokes = "format_type"
	spec := lostSpec("Microsoft Windows Server 2019 Standard")
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatalf("an SCP that fails on the disks' allocation: %v", err)
	}
	f.Chokes = "ple_enabled"
	if err := d.BootDisk(vm, dest.BootOptions{OS: spec.OS, Virtio: true}); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(f.Record(vm.ID)["_kernel"]); got != "windows" {
		t.Errorf("an SCP that fails on Pause-Loop Exiting: the VM starts as a %s VM", got)
	}
	f.Chokes, spec.Name = "hardware_option", "web02"
	if vm, err := d.Create(spec); err == nil || errors.Is(err, dest.ErrNoAnswer) || vm != nil || !strings.Contains(err.Error(), "exceptions.BaseException") {
		t.Errorf("an SCP that fails on every new VM: %+v %v", vm, err)
	}
}

// More cores than one processor of the pool's smallest running node has are
// asked for as two processors.
func TestVMLargerThanAProcessor(t *testing.T) {
	d, f := newDriver(t, nil)
	node := func(pool, status string, sockets, cores int) map[string]interface{} {
		return map[string]interface{}{"id": fmt.Sprint(pool, status, cores), "az_id": pool, "status": status,
			"cpu": map[string]interface{}{"socket_count": sockets, "cores_per_socket": cores, "core_count": sockets * cores}}
	}
	f.Hosts = []map[string]interface{}{node(scptest.PoolA, "running", 2, 32), node(scptest.PoolA, "running", 2, 8), node(scptest.PoolA, "offline", 1, 4), node(scptest.PoolB, "running", 1, 4)}
	for cpus, want := range map[int]string{1: "1x1", 8: "1x8", 12: "2x6"} {
		spec := lostSpec("Debian GNU/Linux 12")
		spec.Name, spec.CPUs, spec.Firmware = fmt.Sprint("big", cpus), cpus, "bios"
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		r := f.Record(vm.ID)
		if got := fmt.Sprintf("%vx%v", r["_sockets"], r["cores"]); got != want {
			t.Errorf("%d cores: made as %s, want %s", cpus, got, want)
		}
	}
}

// A UEFI machine with one CPU copies with two cores (a UEFI VM with one
// core does not start the boot image on HCI, which runs SCP's VMs; lab
// 2026-12-06) and gets its one core at the switch to its own disk. SCP
// refusing that edit never stops the cutover: it is said, with what to set
// by hand. The edit itself has not been run on a real SCP.
// For a system that gets its guest type at the switch both are one order; the type is
// there also when SCP refuses the cores.
func TestUEFIOneCoreCopiesWithTwo(t *testing.T) {
	const windows = "Microsoft Windows Server 2019 Standard"
	for _, c := range []struct {
		os     string
		refuse bool
	}{{"Debian GNU/Linux 12", false}, {"Debian GNU/Linux 12", true}, {windows, false}, {windows, true}} {
		refuse := c.refuse
		d, f := newDriver(t, nil)
		tr := trace.New(trace.Options{Node: "test", Role: "manager"})
		d.SetTrace(tr)
		spec := &dest.VMSpec{Name: "hcimig-mig-u1", CPUs: 1, MemoryMB: 2048, Firmware: "uefi", DiskMB: []int64{4096}, DiskBus: "virtio",
			OS: c.os, NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.Record(vm.ID)["cores"]; got != 2.0 {
			t.Fatalf("made with %v core(s), want 2 while it copies", got)
		}
		if refuse {
			f.FailCores = "CPU cannot be changed"
		}
		if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: spec.OS, CPUs: 1}); err != nil {
			t.Fatalf("refuse=%v: the switch to disk must not fail over the cores: %v", refuse, err)
		}
		want := 1.0
		if refuse {
			want = 2.0
		}
		if got := f.Record(vm.ID)["cores"]; got != want {
			t.Errorf("refuse=%v: %v core(s) after the switch, want %v", refuse, got, want)
		}
		if got := fmt.Sprint(f.Record(vm.ID)["os_type"]); vm.GuestOS != scp.GuestOSFor(c.os).String() || strings.HasPrefix(got, "l") != (c.os != windows) {
			t.Errorf("%s, refuse=%v: guest type %q, in SCP %q", c.os, refuse, vm.GuestOS, got)
		}
		warned := false
		for _, e := range tr.Recent(200) {
			if e.Level == "warn" && strings.Contains(e.Msg, "set its cores to 1 on SCP") {
				warned = true
			}
		}
		if warned != refuse {
			t.Errorf("refuse=%v: warning with the hand step said=%v", refuse, warned)
		}
	}
}

// The cards are VirtIO while the VM copies; at the switch to its disk a
// system without the VirtIO network driver gets e1000, with the source's
// MAC addresses as well; one with the driver keeps VirtIO. A refusal never
// stops the switch: the VM says what to set by hand.
func TestSCPRouteNICModelAtTheSwitch(t *testing.T) {
	d, f := newDriver(t, nil)
	spec := &dest.VMSpec{Name: "hcimig-mig-nic", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskMB: []int64{10240}, DiskBus: "virtio",
		OS: "CentOS Linux 5.11", NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true, MAC: "00:50:56:aa:bb:cc"}}}
	vm, err := d.Create(spec)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Server(spec.Name); got.Model != "virtio" {
		t.Fatalf("made with a %q card, want virtio", got.Model)
	}
	if err := d.BootDisk(vm, dest.BootOptions{Virtio: true, OS: spec.OS, NICModel: "e1000", MACs: []string{"00:50:56:aa:bb:cc"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.Server(spec.Name); got.Model != "e1000" || !strings.EqualFold(got.MAC, "00:50:56:aa:bb:cc") || vm.NICModel != "e1000" || vm.NICNote != "" {
		t.Fatalf("after the switch: %+v; VM says %q %q", got, vm.NICModel, vm.NICNote)
	}

	vm2, err := d.Create(&dest.VMSpec{Name: "hcimig-mig-nic2", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskMB: []int64{10240}, DiskBus: "virtio",
		OS: "Ubuntu 22.04", NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.BootDisk(vm2, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04", NICModel: "virtio"}); err != nil {
		t.Fatal(err)
	}
	if got := f.Server("hcimig-mig-nic2"); got.Model != "virtio" || vm2.NICModel != "virtio" {
		t.Fatalf("with the driver: %+v %q", got, vm2.NICModel)
	}

	f.RefuseModel = "e1000"
	if err := d.BootDisk(vm2, dest.BootOptions{Virtio: true, OS: "Ubuntu 22.04", NICModel: "e1000"}); err != nil {
		t.Fatalf("a refused model stopped the switch: %v", err)
	}
	if vm2.NICModel != "virtio" || !strings.Contains(vm2.NICNote, "SCP did not change the network cards to e1000") {
		t.Fatalf("refused: %q %q", vm2.NICModel, vm2.NICNote)
	}
}

// A source with a TPM: the VM made through SCP has one (tpm_enabled 1);
// any other is made as before (0).
func TestSCPRouteTPM(t *testing.T) {
	d, f := newDriver(t, nil)
	for _, tpm := range []bool{true, false} {
		spec := &dest.VMSpec{Name: map[bool]string{true: "hcimig-tpm-on", false: "hcimig-tpm-off"}[tpm], CPUs: 2, MemoryMB: 4096, Firmware: "uefi",
			DiskMB: []int64{40960}, DiskBus: "virtio", OS: "Microsoft Windows 11 Pro", NICs: []dest.NICSpec{{Model: "virtio", Connect: true}}, TPM: tpm}
		vm, err := d.Create(spec)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.Record(vm.ID)["_tpm"]; got != map[bool]float64{true: 1, false: 0}[tpm] {
			t.Errorf("TPM %v: tpm_enabled sent %v", tpm, got)
		}
	}
}

// Through SCP too the cards go off the network and come back, on a VM that
// runs: the driver names the cards it changed, and only those come back.
func TestSCPRouteSetCards(t *testing.T) {
	d, _ := newDriver(t, nil)
	vm, err := d.Create(&dest.VMSpec{Name: "hcimig-mig-cards", CPUs: 2, MemoryMB: 2048, Firmware: "bios", DiskMB: []int64{10240}, DiskBus: "virtio",
		OS: "Ubuntu 22.04", NICs: []dest.NICSpec{{Model: dest.CopyNICModel, Connect: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Start(vm); err != nil {
		t.Fatal(err)
	}
	on := func() bool {
		s, err := d.server(context.Background(), vm)
		if err != nil || len(s.Cards) == 0 {
			t.Fatalf("read back: %v %+v", err, s.Cards)
		}
		return s.Cards[0].Connected
	}
	if !on() {
		t.Fatal("made with its card off")
	}
	off, err := d.SetCards(vm, false, nil)
	if err != nil || len(off) != 1 || on() {
		t.Fatalf("off: %v %v, on the network %v", off, err, on())
	}
	if again, err := d.SetCards(vm, false, nil); err != nil || again != nil {
		t.Fatalf("asked twice: %v %v", again, err)
	}
	if back, err := d.SetCards(vm, true, off); err != nil || len(back) != 1 || !on() {
		t.Fatalf("on: %v %v, on the network %v", back, err, on())
	}
	var _ dest.CardSwitcher = d
}

// The first pause after a refusal is short, and none is longer than stopAgainWait.
func TestARefusedOrderIsGivenAgainSoonAtFirst(t *testing.T) {
	for since, want := range map[time.Duration]time.Duration{0: 2 * time.Second, 7 * time.Second: 3500 * time.Millisecond, 20 * time.Second: 10 * time.Second, time.Hour: 15 * time.Second} {
		if got := againIn(since); got != want {
			t.Errorf("after %v again in %v, want %v", since, got, want)
		}
	}
}
