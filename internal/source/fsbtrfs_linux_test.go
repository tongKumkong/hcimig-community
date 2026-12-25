package source

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// A Btrfs on two disks is asked for what is free on each of them while it is moved
// about, again and again: its areas are written anew elsewhere (balance), or one of its
// disks is exchanged for a third (replace) or taken out (remove). Some time later all disks are
// copied at one moment, as the end of a final copy does it: with rubbish in what was
// called free, but for the places that the record of writes names since then. The copy
// has to be whole: every file, every copy of everything (scrub), and the file system's
// own check.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelFreeSpaceOfBtrfsOnSeveralDisks(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const size, bs, disks = 320 << 20, transfer.DefaultBlockSize, 3
	seed, meanwhile, left := time.Now().UnixNano(), 0, int64(0)
	for profile, moves := range map[string][]string{"raid1": {"balance", "replace", "remove"}, "raid0": {"balance"}, "single": {"remove"}} {
		for _, move := range moves {
			t.Run(profile+", "+move, func(t *testing.T) {
				dir, r := t.TempDir(), rand.New(rand.NewSource(seed))
				must := func(out string, err error) string {
					t.Helper()
					if err != nil {
						said, _ := run("sh", "-c", "dmesg | tail -6")
						t.Fatalf("seed %d: %v: %s\n%s", seed, err, out, said)
					}
					return out
				}
				mnt := filepath.Join(dir, "mnt")
				os.Mkdir(mnt, 0o700)
				img := func(kind string, i int) string { return filepath.Join(dir, fmt.Sprint(kind, i)) }
				attach := func(kind string) (dev []string, off func()) {
					for i := 0; i < disks; i++ {
						dev = append(dev, must(run("losetup", "-f", "--show", img(kind, i))))
					}
					return dev, func() {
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
				tr, err := track.Start(track.Config{Instance: liveTrace("-btrfs"), Mounted: mountedNow})
				must("", err)
				defer tr.Close()
				dev, off := attach("disk")
				defer func() { run("umount", mnt); off() }()
				meta := profile
				if profile != "raid1" {
					meta = "raid1"
				}
				must(run("mkfs.btrfs", "-q", "-f", "-O", "^block-group-tree", "-d", profile, "-m", meta, dev[0], dev[1]))
				must(run("mount", "-t", "btrfs", dev[0], mnt))
				files := map[string][]byte{}
				write := func(n int) {
					for i := 0; i < n; i++ {
						p := fmt.Sprintf("d%d/f%d", r.Intn(9), r.Intn(1<<30))
						b := make([]byte, 1+r.Intn(1<<uint(8+r.Intn(14))))
						r.Read(b)
						os.MkdirAll(filepath.Dir(filepath.Join(mnt, p)), 0o700)
						if os.WriteFile(filepath.Join(mnt, p), b, 0o600) != nil {
							os.Remove(filepath.Join(mnt, p)) // it is full
							continue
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
				write(250)
				must(run("btrfs", "filesystem", "sync", mnt))
				remove(120)
				write(40)
				if move == "remove" {
					must(run("btrfs", "device", "add", "-f", dev[2], mnt))
				}
				var moving, stop atomic.Bool
				said, moved := "", make(chan struct{})
				halt := func() {
					if stop.Store(true); move == "balance" {
						run("btrfs", "balance", "pause", mnt)
					}
					<-moved
				}
				defer halt()
				go func() {
					defer close(moved)
					times := 0
					for err := error(nil); err == nil && !stop.Load(); times++ {
						moving.Store(true)
						switch out := ""; move {
						case "balance":
							out, err = run("btrfs", "balance", "start", "--full-balance", mnt)
							said = out
						case "replace":
							out, err = run("btrfs", "replace", "start", "-B", "-f", "1", dev[2-times%2*2], mnt)
							said = out
						case "remove":
							if out, err = run("btrfs", "device", "remove", dev[times%2], mnt); err == nil {
								out, err = run("btrfs", "device", "add", "-f", dev[times%2], mnt)
							}
							said = out
						}
						moving.Store(false)
					}
					said = fmt.Sprintf("%d times, at last: %s", times, said)
				}()
				time.Sleep(time.Duration(rand.Intn(300)) * time.Millisecond)
				var names []string
				for _, d := range dev {
					names = append(names, filepath.Base(d))
					must("", tr.Add(filepath.Base(d)))
				}
				from, errs := tr.CutDisks(names)
				for _, err := range errs {
					must("", err)
				}
				var free [disks][]transfer.Extent
				var lines []string
				for i, d := range dev {
					free[i] = freeOn(filepath.Base(d), func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) })
				}
				during := moving.Load()
				write(20)
				remove(20)
				time.Sleep(time.Duration(rand.Intn(1000)) * time.Millisecond)
				halt()
				// The copy, at one moment. Its own file system, on its own images, is paused.
				junk, junked := bytes.Repeat([]byte("nobody's data   "), bs/16), int64(0)
				func() {
					must(run("fsfreeze", "-f", mnt))
					defer run("fsfreeze", "-u", mnt)
					_, errs := tr.CutDisks(names)
					for i := range free {
						must("", errs[i])
						written, err := tr.Since(names[i], from[i])
						must("", err)
						in, err := os.Open(img("disk", i))
						must("", err)
						defer in.Close()
						out, err := os.Create(img("copy", i))
						must("", err)
						defer out.Close()
						must("", out.Truncate(size))
						put := func(e transfer.Extent) {
							b := make([]byte, e.Length)
							_, err := in.ReadAt(b, e.Offset)
							if must("", err); !transfer.IsZero(b) {
								_, err = out.WriteAt(b, e.Offset)
								must("", err)
							}
						}
						for at := int64(0); at < size; at += bs {
							if e := (transfer.Extent{Offset: at, Length: bs}); len(subtractExtents([]transfer.Extent{e}, free[i])) > 0 {
								put(e)
								continue
							}
							_, err := out.WriteAt(junk, at)
							must("", err)
							junked += bs
						}
						for _, e := range written {
							b := make([]byte, e.Length) // zeros too: there is rubbish there
							_, err := in.ReadAt(b, e.Offset)
							must("", err)
							_, err = out.WriteAt(b, e.Offset)
							must("", err)
						}
					}
				}()
				t.Logf("asked while it was moved: %v; rubbish in %s; %s\n%s", during, transfer.Human(junked), said, strings.Join(lines, "\n"))
				if left += junked; during {
					meanwhile++
				}
				must(run("umount", mnt))
				off()
				dev, off = attach("copy")
				for _, d := range dev {
					run("btrfs", "device", "scan", d)
				}
				on := ""
				for _, d := range dev {
					if _, err := run("mount", "-t", "btrfs", "-o", "skip_balance", d, mnt); err == nil {
						on = d
						break
					}
				}
				if on == "" {
					must("the copy cannot be mounted", os.ErrInvalid)
				}
				found := 0
				filepath.Walk(mnt, func(p string, fi os.FileInfo, err error) error {
					if err != nil {
						t.Error(err)
					} else if fi.Mode().IsRegular() {
						found++
						rel, _ := filepath.Rel(mnt, p)
						if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, files[rel]) {
							t.Errorf("seed %d: %s: %v, %d bytes, not what was written", seed, rel, err, len(b))
						}
					}
					return nil
				})
				if found != len(files) {
					t.Errorf("seed %d: %d files of %d", seed, found, len(files))
				}
				if out, err := run("btrfs", "scrub", "start", "-B", "-r", mnt); err != nil || !strings.Contains(out, "no errors found") {
					t.Errorf("seed %d: scrub: %v: %s", seed, err, out)
				}
				must(run("umount", mnt))
				if out, err := run("btrfs", "check", "--readonly", on); err != nil {
					t.Errorf("seed %d: its own check: %v: %s", seed, err, out)
				}
			})
		}
	}
	t.Logf("%d times asked while it was moved, %s left out", meanwhile, transfer.Human(left))
	if meanwhile == 0 || left < 100<<20 {
		t.Error("nothing was tested")
	}
}
