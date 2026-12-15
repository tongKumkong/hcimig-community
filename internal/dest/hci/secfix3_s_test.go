package hci

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

func siteISO(t *testing.T) ([]byte, *int) {
	iso := bytes.Repeat([]byte("hcimig-iso-"), 5000)
	opens := 0
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-0123456789.iso", Size: int64(len(iso)),
			Open: func() (io.ReadCloser, error) { opens++; return io.NopCloser(bytes.NewReader(iso)), nil }}, nil
	})
	t.Cleanup(func() { dest.SetSiteImage(nil); uploaded = uploadSet{} })
	return iso, &opens
}

// The manager's boot image is found by its exact file name, as it is
// uploaded: an ISO whose name differs only in letter case is someone
// else's file, and the manager uploads its own.
func TestBootISOOtherCaseIsNotUsed(t *testing.T) {
	f, c := newFake(t)
	iso, opens := siteISO(t)
	f.isos = []string{"HCIMIG-SITE-0123456789.ISO"}
	d := &driver{p: map[string]string{}}
	st := &storage{ID: "store-1", Name: "DS1"}
	ref, res, err := d.ensureImage(c, st, true, nil)
	if err != nil || ref != "store-1:iso/hcimig-site-0123456789.iso,media=cdrom" || res.State != "uploaded" || *opens != 1 {
		t.Fatalf("ref=%q state=%v err=%v opens=%d", ref, res, err, *opens)
	}
	if !bytes.Equal(f.uploaded["/store-1/iso/|hcimig-site-0123456789.iso"], iso) {
		t.Fatal("the manager's image was not uploaded")
	}
}

// A listed file with the boot image's name but another size is not the
// manager's image: no new VM boots from it, and the refusal says which
// file to remove. The same name with the image's size is used as before.
func TestBootISOWithAnotherSizeIsNotUsed(t *testing.T) {
	f, c := newFake(t)
	iso, opens := siteISO(t)
	f.isos = []string{"hcimig-site-0123456789.iso"}
	f.isoSize = map[string]int64{"hcimig-site-0123456789.iso": 1 << 20}
	d := &driver{p: map[string]string{}}
	st := &storage{ID: "store-1", Name: "DS1"}
	if ref, _, err := d.ensureImage(c, st, true, nil); err == nil || ref != "" || !strings.Contains(err.Error(), "hcimig-site-0123456789.iso") || !strings.Contains(err.Error(), "not the manager's") {
		t.Fatalf("another size: ref=%q err=%v", ref, err)
	}
	f.isoSize["hcimig-site-0123456789.iso"] = int64(len(iso))
	if ref, res, err := d.ensureImage(c, st, true, nil); err != nil || res.State != "listed" || ref == "" || *opens != 0 {
		t.Fatalf("same size: ref=%q res=%v err=%v opens=%d", ref, res, err, *opens)
	}
}
