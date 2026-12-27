package source

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// What the kernel calls free is free: file systems of several makes, with files
// written and deleted a moment before, are asked, and everything they name is then
// filled with rubbish in a copy of their disk. The copy has to be whole, by the
// file system's own check and by every byte of every file.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelFreeSpace(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const size = 600 << 20
	seed := int64(os.Getpid())
	for name, k := range map[string]struct {
		fs     string
		make   []string
		check  []string
		linear bool // on two pieces of the disk, the later one first
		least  int64
	}{
		"ext4":                 {"ext4", []string{"mkfs.ext4", "-q", "-F"}, []string{"e2fsck", "-fn"}, false, size / 4},
		"ext4, blocks of 1K":   {"ext4", []string{"mkfs.ext4", "-q", "-F", "-b", "1024", "-O", "^orphan_file"}, []string{"e2fsck", "-fn"}, false, size / 4},
		"ext4 with clusters":   {"ext4", []string{"mkfs.ext4", "-q", "-F", "-O", "bigalloc", "-C", "65536"}, []string{"e2fsck", "-fn"}, false, size / 4},
		"ext4 without a log":   {"ext4", []string{"mkfs.ext4", "-q", "-F", "-O", "^has_journal"}, []string{"e2fsck", "-fn"}, false, size / 4},
		"XFS":                  {"xfs", []string{"mkfs.xfs", "-q", "-f", "-m", "metadir=0,rmapbt=0", "-i", "exchange=0,nrext64=0", "-n", "parent=0"}, []string{"xfs_repair", "-n"}, false, size / 4},
		"XFS with owners":      {"xfs", []string{"mkfs.xfs", "-q", "-f", "-m", "metadir=0,rmapbt=1", "-i", "exchange=0,nrext64=0", "-n", "parent=0"}, []string{"xfs_repair", "-n"}, false, size / 4},
		"Btrfs":                {"btrfs", []string{"mkfs.btrfs", "-q", "-f", "-O", "^block-group-tree"}, []string{"btrfs", "check", "--readonly"}, false, 1 << 20},
		"Btrfs, metadata once": {"btrfs", []string{"mkfs.btrfs", "-q", "-f", "-O", "^block-group-tree", "-m", "single", "-n", "4096"}, []string{"btrfs", "check", "--readonly"}, false, 1 << 20},
		"XFS on a volume":      {"xfs", []string{"mkfs.xfs", "-q", "-f", "-m", "metadir=0", "-i", "exchange=0,nrext64=0", "-n", "parent=0"}, []string{"xfs_repair", "-n"}, true, size / 4},
	} {
		t.Run(name, func(t *testing.T) {
			dir, r := t.TempDir(), rand.New(rand.NewSource(seed))
			must := func(out string, err error) string {
				t.Helper()
				if err != nil {
					said, _ := run("sh", "-c", "dmesg | tail -4")
					t.Fatalf("%v: %s\n%s", err, out, said)
				}
				return out
			}
			img, dup := filepath.Join(dir, "img"), filepath.Join(dir, "dup")
			mbr := make([]byte, 512)
			mbr[446+4], mbr[510], mbr[511] = 0x83, 0x55, 0xAA
			for i, n := range []uint32{2100, size/512 - 2100} { // not at a whole MiB
				for b := 0; b < 4; b++ {
					mbr[446+8+4*i+b] = byte(n >> (8 * b))
				}
			}
			if err := os.WriteFile(img, mbr, 0o600); err != nil {
				t.Fatal(err)
			}
			os.Truncate(img, size)
			// on is the device of the file system in an image.
			on := func(img string) (loop, dev string, off func()) {
				loop, part, err := liveDisk(img)
				must(part, err)
				if !k.linear {
					return loop, part, func() { os.Remove(part); run("losetup", "-d", loop) }
				}
				dm := "hcimig-test-" + filepath.Base(loop)
				half := int64(size/512-2100) / 2 / 8 * 8
				table := fmt.Sprintf("0 %d linear %s %d\n%d %d linear %s 0\n", half, part, half, half, half, part)
				if out, err := run("dmsetup", "create", dm, "--table", table); err != nil {
					run("losetup", "-d", loop)
					t.Skipf("no device mapper here: %s", out)
				}
				return loop, "/dev/mapper/" + dm, func() { run("dmsetup", "remove", "--retry", dm); os.Remove(part); run("losetup", "-d", loop) }
			}
			mnt := filepath.Join(dir, "mnt")
			os.Mkdir(mnt, 0o700)
			loop, dev, off := on(img)
			must(run(k.make[0], append(k.make[1:], dev)...))
			must(run("mount", "-t", k.fs, dev, mnt))
			files := map[string][]byte{}
			write := func(n int) {
				for i := 0; i < n; i++ {
					p := fmt.Sprintf("d%d/f%d", r.Intn(9), r.Intn(1<<30))
					b := make([]byte, 1+r.Intn(1<<uint(8+r.Intn(15))))
					r.Read(b)
					os.MkdirAll(filepath.Dir(filepath.Join(mnt, p)), 0o700)
					if err := os.WriteFile(filepath.Join(mnt, p), b, 0o600); err != nil {
						t.Fatal(err)
					}
					files[p] = b
				}
			}
			remove := func(n int) {
				for p := range files {
					if n--; n < 0 {
						break
					}
					os.Remove(filepath.Join(mnt, p))
					delete(files, p)
				}
			}
			write(300)
			run("sync")
			remove(150)
			write(60)
			remove(30)
			var lines []string
			if recs := fsmapRecs[k.fs]; recs > 0 {
				defer func() { fsmapRecs[k.fs] = recs }()
				fsmapRecs[k.fs] = 1 + r.Intn(9) // each answer goes on where the last one ended
			}
			disk := filepath.Base(loop)
			free := freeOn(disk, func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) })
			t.Log(strings.Join(lines, "\n"))
			n := extentBytes(free)
			if n < k.least {
				t.Errorf("only %s named as free", transfer.Human(n))
			}
			// What a person is told before the first copy is about that (freecount.go): XFS
			// counts what it keeps for itself as used, and all of them count gaps that are
			// shorter than a block of a copy: with the small files here up to a tenth of the disk.
			if told := localFree([]string{disk, "sdnone"}); len(told) != 1 || told[disk] < n-size/8 || told[disk] > n+size/8 {
				t.Errorf("told before the copy: %s free; the copy leaves out %s", transfer.Human(told[disk]), transfer.Human(n))
			}
			// As a power cut would leave it.
			must(run("cp", img, dup))
			must(run("umount", mnt))
			if k.fs == "btrfs" {
				run("btrfs", "device", "scan", "--forget", dev)
			}
			off()
			f, err := os.OpenFile(dup, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			junk := bytes.Repeat([]byte("nobody's data   "), transfer.DefaultBlockSize/16)
			for _, e := range free {
				for at := e.Offset; at < e.Offset+e.Length; at += int64(len(junk)) {
					if _, err := f.WriteAt(junk, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.Close()
			_, dev, off = on(dup)
			defer off()
			if k.fs == "ext4" {
				run("e2fsck", "-p", dev)
			}
			must(run("mount", "-t", k.fs, dev, mnt))
			found := 0
			filepath.Walk(mnt, func(p string, fi os.FileInfo, err error) error {
				if err != nil {
					t.Error(err)
				} else if fi.Mode().IsRegular() {
					found++
					rel, _ := filepath.Rel(mnt, p)
					if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, files[rel]) {
						t.Errorf("%s: %v, %d bytes, not what was written", rel, err, len(b))
					}
				}
				return nil
			})
			if found != len(files) {
				t.Errorf("%d files of %d", found, len(files))
			}
			must(run("umount", mnt))
			if out, err := run(k.check[0], append(k.check[1:], dev)...); err != nil {
				t.Errorf("its own check: %v: %s", err, out)
			}
		})
	}
}
