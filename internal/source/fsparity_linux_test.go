package source

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// A Btrfs with RAID 5 reckons the parity of a row from all that lies in it, also from
// what nobody has written there. Space that was not given out at the copy, and is part
// of a row at its end, is not named by the record of writes: the new VM had something
// else there, and could not make good what a lost disk held in that row. So the copy is
// read here with each of its disks missing.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelFreeSpaceOfBtrfsWithParity(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const size, bs, disks = 200 << 20, transfer.DefaultBlockSize, 3
	dir, r := t.TempDir(), rand.New(rand.NewSource(time.Now().UnixNano()))
	must := func(out string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	mnt := filepath.Join(dir, "mnt")
	os.Mkdir(mnt, 0o700)
	img := func(kind string, i int) string { return filepath.Join(dir, fmt.Sprint(kind, i)) }
	attach := func(kind string, but int) (dev []string, off func()) {
		for i := 0; i < disks; i++ {
			if i != but {
				dev = append(dev, must(run("losetup", "-f", "--show", img(kind, i))))
			}
		}
		return dev, func() {
			run("umount", mnt)
			for _, d := range dev {
				run("btrfs", "device", "scan", "--forget", d)
				run("losetup", "-d", d)
			}
		}
	}
	for i := 0; i < disks; i++ {
		must("", os.WriteFile(img("disk", i), nil, 0o600))
		must("", os.Truncate(img("disk", i), size))
	}
	dev, off := attach("disk", -1)
	defer func() { off() }()
	must(run("mkfs.btrfs", append([]string{"-q", "-f", "-O", "^block-group-tree", "-d", "raid5", "-m", "raid1"}, dev...)...))
	must(run("mount", "-t", "btrfs", "-o", "nodiscard", dev[0], mnt))
	// What was deleted lies in what is not given out.
	old := make([]byte, 48<<20)
	r.Read(old)
	for i := 0; i < 4; i++ {
		os.WriteFile(filepath.Join(mnt, fmt.Sprint("old", i)), old, 0o600)
	}
	must(run("btrfs", "filesystem", "sync", mnt))
	for i := 0; i < 4; i++ {
		os.Remove(filepath.Join(mnt, fmt.Sprint("old", i)))
	}
	must(run("btrfs", "filesystem", "sync", mnt))
	run("btrfs", "balance", "start", "-dusage=0", mnt) // takes back what is empty by now
	must(run("btrfs", "filesystem", "sync", mnt))

	tr, err := track.Start(track.Config{Instance: liveTrace("-parity"), Mounted: mountedNow})
	must("", err)
	defer tr.Close()
	var names []string
	for _, d := range dev {
		names = append(names, filepath.Base(d))
		must("", tr.Add(filepath.Base(d)))
	}
	from, errs := tr.CutDisks(names)
	var free [disks][]transfer.Extent
	var lines []string
	for i := range names {
		must("", errs[i])
		free[i] = freeOn(names[i], func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) })
	}
	files := map[string][]byte{}
	for sum := 0; sum < 80<<20; {
		b := make([]byte, 1+r.Intn(3<<20))
		r.Read(b)
		p := fmt.Sprint("f", len(files))
		must("", os.WriteFile(filepath.Join(mnt, p), b, 0o600))
		files[p], sum = b, sum+len(b)
	}
	must(run("btrfs", "filesystem", "sync", mnt))
	junk, left := bytes.Repeat([]byte("nobody's data   "), bs/16), int64(0)
	func() {
		must(run("fsfreeze", "-f", mnt)) // its own, on its own images
		defer run("fsfreeze", "-u", mnt)
		_, errs := tr.CutDisks(names)
		for i := range free {
			must("", errs[i])
			written, err := tr.Since(names[i], from[i])
			must("", err)
			b, err := os.ReadFile(img("disk", i))
			must("", err)
			dup := append([]byte(nil), b...)
			for _, e := range free[i] {
				for at := e.Offset; at < e.Offset+e.Length; at += bs {
					left += int64(copy(dup[at:e.Offset+e.Length], junk))
				}
			}
			for _, e := range written {
				copy(dup[e.Offset:e.Offset+e.Length], b[e.Offset:])
			}
			must("", os.WriteFile(img("copy", i), dup, 0o600))
		}
	}()
	t.Logf("%s left out\n%s", transfer.Human(left), strings.Join(lines, "\n"))
	off()
	for lost := 0; lost < disks; lost++ {
		dev, off = attach("copy", lost)
		for _, d := range dev {
			run("btrfs", "device", "scan", d)
		}
		must(run("mount", "-t", "btrfs", "-o", "ro,degraded", dev[0], mnt))
		bad := 0
		for p, want := range files {
			if b, err := os.ReadFile(filepath.Join(mnt, p)); err != nil || !bytes.Equal(b, want) {
				if bad++; bad == 1 {
					t.Errorf("without disk %d: %s: %v, %d bytes of %d", lost, p, err, len(b), len(want))
				}
			}
		}
		t.Logf("without disk %d: %d of %d files are not what was written", lost, bad, len(files))
		off()
	}
}
