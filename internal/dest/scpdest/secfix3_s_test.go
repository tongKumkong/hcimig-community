package scpdest

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/trace"
)

func ownSpec() *dest.VMSpec {
	return &dest.VMSpec{Name: "hcimig-mig-own", CPUs: 2, MemoryMB: 2048, DiskMB: []int64{20480}, DiskBus: "virtio",
		NICs: []dest.NICSpec{{Model: "e1000", Connect: true}}}
}

func inCD(f *scptest.Fake, vmID, imageID string) bool {
	for _, c := range f.Record(vmID)["cdroms"].([]interface{}) {
		if c.(map[string]interface{})["image_id"] == imageID {
			return true
		}
	}
	return false
}

func siteSizeMB(t *testing.T) float64 {
	img, err := dest.SiteImage()()
	if err != nil {
		t.Fatal(err)
	}
	return float64(img.Size) / (1 << 20)
}

// An image with the boot image's name that another project owns is never
// put into a new VM: the manager uploads its own, says that the other was
// left alone, and the check and "upload now" do not call it the manager's.
func TestBootImageOfAnotherOwnerIsNotUsed(t *testing.T) {
	d, f := newDriver(t, map[string]string{"_manager": "m1"})
	tr := trace.New(trace.Options{Node: "test", Role: "manager"})
	d.SetTrace(tr)
	planted := f.AddImage("hcimig-site-abc123", scptest.PoolA)
	f.SetImage(planted, "tenant-x-dummy", 1.0, "")

	for _, x := range d.Checkup() {
		if x.ID == "scp-image" && (x.Err != nil || strings.Contains(x.Detail, "is in SCP for this pool") || !strings.Contains(x.Detail, "another owner")) {
			t.Fatalf("check line: %+v", x)
		}
	}
	vm, err := d.Create(ownSpec())
	if err != nil {
		t.Fatal(err)
	}
	if inCD(f, vm.ID, planted) {
		t.Fatal("the other owner's image is in the new VM's CD drive")
	}
	if len(f.Calls("POST /janus/20180725/images")) != 1 {
		t.Fatalf("the manager did not make its own image: %v", f.Calls("POST /janus/20180725/images"))
	}
	said := false
	for _, e := range tr.Recent(200) {
		said = said || strings.Contains(e.Msg, "of another owner") && strings.Contains(e.Msg, "left alone")
	}
	if !said {
		t.Fatal("not said that the other owner's image was left alone")
	}
	if ims := f.Images(); ims["hcimig-site-abc123"] == "" {
		t.Fatal("an image was deleted")
	}

	// "Upload now" on a fresh SCP with only the other owner's image.
	d2, f2 := newDriver(t, nil)
	p2 := f2.AddImage("hcimig-site-abc123", scptest.PoolA)
	f2.SetImage(p2, "tenant-x-dummy", 1.0, "")
	if _, _, state, err := d2.PrepareBootImage(); err != nil || state != "uploaded" {
		t.Fatalf("upload now: %s %v", state, err)
	}
}

// Only an image that is the manager's own is used again: in the admin
// project, with the manager's description and the boot image's size. One
// in the admin project with another description or size is not.
func TestBootImageReusedOnlyWhenItIsTheManagers(t *testing.T) {
	for _, c := range []struct {
		name   string
		desc   string
		sizeMB float64
		reused bool
	}{
		{"own", imageDesc("m1"), -1, true},
		{"other description", "uploaded by hand", -1, false},
		{"other manager", imageDesc("m2"), -1, false},
		{"other size", imageDesc("m1"), 600, false},
	} {
		d, f := newDriver(t, map[string]string{"_manager": "m1"})
		id := f.AddImage("hcimig-site-abc123", scptest.PoolA)
		size := c.sizeMB
		if size < 0 {
			size = siteSizeMB(t)
		}
		f.SetImage(id, scptest.AdminID, size, c.desc)
		vm, err := d.Create(ownSpec())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if got := inCD(f, vm.ID, id); got != c.reused {
			t.Fatalf("%s: image used=%v, want %v", c.name, got, c.reused)
		}
		if made := len(f.Calls("POST /janus/20180725/images")); (made == 0) != c.reused {
			t.Fatalf("%s: %d images made", c.name, made)
		}
	}
}

// EnsureImage, asked directly, finds only an image it would have made:
// the admin project's, with the spec's description and the file's size.
func TestEnsureImageFindsOnlyItsOwn(t *testing.T) {
	d, f := newDriver(t, nil)
	other := f.AddImage("hcimig-site-abc123", scptest.PoolA)
	f.SetImage(other, scptest.AdminID, 1, "something else")
	foreign := f.AddImage("hcimig-site-abc123", scptest.PoolA)
	f.SetImage(foreign, "tenant-x-dummy", 1, "mine")
	im, err := d.c.EnsureImage(context.Background(), scp.ImageSpec{Name: "hcimig-site-abc123", Description: "mine", PoolIDs: []string{scptest.PoolA}}, bytes.NewReader([]byte("y")), 1)
	if err != nil || im.ID == other || im.ID == foreign || im.OwnerID != scptest.AdminID {
		t.Fatalf("EnsureImage: %+v %v", im, err)
	}
	again, err := d.c.EnsureImage(context.Background(), scp.ImageSpec{Name: "hcimig-site-abc123", Description: "mine", PoolIDs: []string{scptest.PoolA}}, bytes.NewReader([]byte("y")), 1)
	if err != nil || again.ID != im.ID {
		t.Fatalf("EnsureImage again: %+v %v", again, err)
	}
}

// Older boot images are deleted only when they are the manager's own:
// one of another owner with the manager's description stays.
func TestOldImagesOfAnotherOwnerKept(t *testing.T) {
	d, f := newDriver(t, map[string]string{"_manager": "m1"})
	planted := f.AddImage("hcimig-site-old", scptest.PoolA)
	f.SetImage(planted, "tenant-x-dummy", 1, imageDesc("m1"))
	if _, err := d.Create(ownSpec()); err != nil {
		t.Fatal(err)
	}
	if ims := f.Images(); ims["hcimig-site-old"] == "" {
		t.Fatal("another owner's image was deleted")
	}
}
