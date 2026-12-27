package source

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The same on volumes where so many descriptors were set that their index has blocks below
// blocks and their list lies in several pieces: mkntfs, and ntfs-3g with a folder for each.
// Every number has to lead to the descriptor that its folder got.
// Needs root, loop devices and FUSE: scripts/test-live-linux.sh runs it.
func TestForeignNTFSRights(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const many = 3000
	for _, cluster := range []string{"512", "4096", "65536"} {
		dir := t.TempDir()
		img, mnt := filepath.Join(dir, "img"), filepath.Join(dir, "mnt")
		must := func(out string, err error) {
			t.Helper()
			if err != nil {
				t.Fatalf("clusters of %s: %v: %s", cluster, err, out)
			}
		}
		must("", os.WriteFile(img, nil, 0o600))
		must("", os.Truncate(img, 400<<20))
		must("", os.Mkdir(mnt, 0o700))
		must(run("mkntfs", "-Q", "-F", "-c", cluster, img))
		loop, err := run("losetup", "-f", "--show", img)
		must(loop, err)
		must(run("ntfs-3g", loop, mnt))
		for n := 0; n < many; n++ {
			p := filepath.Join(mnt, fmt.Sprint(n))
			must("", os.Mkdir(p, 0o700))
			must("", syscall.Setxattr(p, "system.ntfs_acl", testRights(n), 0))
			if n%30 == 0 { // something between the pieces of the list
				must("", os.WriteFile(filepath.Join(p, "file"), make([]byte, 5000), 0o600))
			}
		}
		must("", syscall.Setxattr(mnt, "system.ntfs_acl", testRights(many/2), 0))
		must(run("umount", mnt))
		must(run("losetup", "-d", loop))
		f, err := os.Open(img)
		must("", err)
		defer f.Close()
		v, err := openNTFS(f, 0, 400<<20)
		must("", err)
		if got, err := v.rootRights(); err != nil || !bytes.Equal(got, testRights(many/2)) {
			t.Errorf("clusters of %s, the first folder: %v %x", cluster, err, got)
		}
		wrong := 0
		for n := 0; n < many; n++ {
			if got, err := v.sharedRights(uint32(0x102 + n)); err != nil || !bytes.Equal(got, testRights(n)) {
				if wrong++; wrong < 4 {
					t.Errorf("clusters of %s, number %d: %v %x", cluster, n, err, got)
				}
			}
		}
		list, size, _, _ := v.data(recSecure, "$SDS", true)
		_, index, _, _ := v.stream(recSecure, attrIndexAlloc, "$SII", false)
		t.Logf("clusters of %s: %d descriptors, %d wrong; a list of %d KB in %d pieces, an index of %d blocks", cluster, many, wrong, size>>10, len(list), index/4096)
		if len(list) < 2 || index < 20*4096 {
			t.Errorf("clusters of %s: this is not what the test is about", cluster)
		}
	}
}
