package source

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// A file system gives places to a file long before anything is written there, or without
// anything ever being written (fallocate, room ahead of a file that grows). The record of
// writes does not name such places. When they were free at the last copy, the new VM has
// something else there, and a copy that sends only the written places of a block
// (transfer/parts.go) leaves it so. Nothing may ever read it: the file system knows by
// itself what was not written.
//
// So here it is rubbish. The file systems are worked on in every way that gives places
// out, shares them or moves them, before, while and after their free space is asked for:
// files written in parts, holes, clones, defragmentation, a file system that grows. Then
// they are copied at one moment: what was called free is rubbish, but for the places that
// the record names since. Every file and the file system's own check have to be right.
// Needs root and loop devices: scripts/test-live-linux.sh runs it.
func TestRealKernelNothingReadsWhatWasNotWritten(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const size, bs = 448 << 20, transfer.DefaultBlockSize
	mb := func(n int) string { return fmt.Sprint(n, "M") }
	for _, k := range []struct {
		name, fs string
		mkfs     []string
		from     int // MiB: its size at first
		resize   func(dev, mnt string, mib int) []string
		move     func(mnt, file string)
		check    []string
	}{
		{"ext4", "ext4", []string{"mkfs.ext4", "-q", "-F", "-b", "4096", "DEV", mb(300)}, 300,
			func(dev, mnt string, mib int) []string { return []string{"resize2fs", dev, mb(mib)} },
			func(mnt, file string) { moveExt4(file) }, []string{"e2fsck", "-fn"}},
		{"ext4, blocks of 1K", "ext4", []string{"mkfs.ext4", "-q", "-F", "-b", "1024", "DEV", mb(300)}, 300,
			func(dev, mnt string, mib int) []string { return []string{"resize2fs", dev, mb(mib)} },
			func(mnt, file string) { moveExt4(file) }, []string{"e2fsck", "-fn"}},
		{"xfs", "xfs", []string{"mkfs.xfs", "-q", "-f", "-m", "metadir=0,rmapbt=1,reflink=1", "-i", "exchange=0,nrext64=0", "-n", "parent=0", "-d", "size=320m", "DEV"}, 320,
			func(dev, mnt string, mib int) []string {
				return []string{"xfs_growfs", "-D", fmt.Sprint(mib * 256), mnt}
			},
			func(mnt, file string) { run("xfs_fsr", file) }, []string{"xfs_repair", "-n"}},
		{"xfs without rmapbt", "xfs", []string{"mkfs.xfs", "-q", "-f", "-m", "metadir=0,rmapbt=0,reflink=0", "-i", "exchange=0,nrext64=0", "-n", "parent=0", "-d", "size=320m", "DEV"}, 320,
			func(dev, mnt string, mib int) []string {
				return []string{"xfs_growfs", "-D", fmt.Sprint(mib * 256), mnt}
			},
			func(mnt, file string) { run("xfs_fsr", file) }, []string{"xfs_repair", "-n"}},
		{"btrfs", "btrfs", []string{"mkfs.btrfs", "-q", "-f", "-O", "^block-group-tree", "DEV"}, 380,
			func(dev, mnt string, mib int) []string {
				return []string{"btrfs", "filesystem", "resize", mb(mib), mnt}
			},
			func(mnt, file string) {
				if rand.Intn(20) == 0 {
					run("btrfs", "balance", "start", "--full-balance", mnt)
				}
				run("btrfs", "filesystem", "defragment", "-f", file)
			}, []string{"btrfs", "check", "--readonly"}},
	} {
		t.Run(k.name, func(t *testing.T) {
			seed := time.Now().UnixNano()
			must := func(out string, err error) string {
				t.Helper()
				if err != nil {
					t.Fatalf("seed %d: %v: %s", seed, err, out)
				}
				return out
			}
			dir := t.TempDir()
			mnt, disk, dup := filepath.Join(dir, "mnt"), filepath.Join(dir, "disk"), filepath.Join(dir, "copy")
			os.Mkdir(mnt, 0o700)
			for _, p := range []string{disk, dup} {
				must("", os.WriteFile(p, nil, 0o600))
				must("", os.Truncate(p, size))
			}
			dev := must(run("losetup", "-f", "--show", disk))
			defer func() { run("umount", mnt); run("losetup", "-d", dev) }()
			mk := append([]string(nil), k.mkfs...)
			for i := range mk {
				mk[i] = strings.Replace(mk[i], "DEV", dev, 1)
			}
			must(run(mk[0], mk[1:]...))
			must(run("mount", "-t", k.fs, dev, mnt))
			// What was deleted lies in the free space.
			old := make([]byte, 150<<20)
			rand.New(rand.NewSource(seed)).Read(old)
			must("", os.WriteFile(mnt+"/old", old, 0o600))
			run("sync")
			os.Remove(mnt + "/old")
			run("sync")
			files := 60
			if k.fs == "btrfs" {
				// What it has given out once it hardly takes back; something has to be free.
				files = 20
				run("btrfs", "balance", "start", "-dusage=0", mnt)
			}

			stop, moved, grown := make(chan bool), 0, 0
			var wg sync.WaitGroup
			at := func(seed int64, wait time.Duration, one func(r *rand.Rand)) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for r := rand.New(rand.NewSource(seed)); ; time.Sleep(wait) {
						select {
						case <-stop:
							return
						default:
							one(r)
						}
					}
				}()
			}
			at(seed, time.Millisecond, func(r *rand.Rand) { workOn(mnt, files, r) })
			at(seed+1, 20*time.Millisecond, func(r *rand.Rand) {
				p := filepath.Join(mnt, fmt.Sprint("moved", r.Intn(12)))
				was := inPieces(p, r)
				if k.move(mnt, p); len(was) > 0 && !reflect.DeepEqual(was, liesAt(p)) {
					moved++
				}
			})
			at(seed+2, 150*time.Millisecond, func(r *rand.Rand) {
				if mib := k.from + 4 + 4*grown; mib <= size>>20 {
					c := k.resize(dev, mnt, mib)
					if _, err := run(c[0], c[1:]...); err == nil {
						grown++
					}
				}
			})
			halted := false
			halt := func() {
				if !halted {
					halted = true
					close(stop)
					wg.Wait()
				}
			}
			defer halt()
			time.Sleep(time.Duration(500+rand.Intn(500)) * time.Millisecond)

			tr, err := track.Start(track.Config{Instance: liveTrace("-given"), Mounted: mountedNow})
			must("", err)
			defer tr.Close()
			name := []string{filepath.Base(dev)}
			must("", tr.Add(name[0]))
			from, errs := tr.CutDisks(name)
			must("", errs[0])
			var lines []string
			free := freeOn(name[0], func(f string, a ...interface{}) { lines = append(lines, fmt.Sprintf(f, a...)) })
			time.Sleep(time.Duration(2000+rand.Intn(1500)) * time.Millisecond)
			halt()

			// The copy, at one moment.
			var written []transfer.Extent
			var junked, mixed int64
			func() {
				must(run("fsfreeze", "-f", mnt)) // its own, on its own image
				defer run("fsfreeze", "-u", mnt)
				_, errs := tr.CutDisks(name)
				must("", errs[0])
				written, err = tr.Since(name[0], from[0])
				must("", err)
				in, err := os.Open(disk)
				must("", err)
				defer in.Close()
				out, err := os.OpenFile(dup, os.O_RDWR, 0)
				must("", err)
				defer out.Close()
				junk := bytes.Repeat([]byte("nobody's data   "), bs/16)
				bring := func(e transfer.Extent) {
					b := make([]byte, e.Length)
					_, err := in.ReadAt(b, e.Offset)
					must("", err)
					_, err = out.WriteAt(b, e.Offset)
					must("", err)
				}
				for at := int64(0); at < size; at += bs {
					e := []transfer.Extent{{Offset: at, Length: bs}}
					if len(subtractExtents(e, free)) > 0 {
						bring(e[0])
						continue
					}
					_, err := out.WriteAt(junk, at)
					must("", err)
					junked += bs
					if left := extentBytes(subtractExtents(e, mergeExtents(append([]transfer.Extent(nil), written...)))); left > 0 && left < bs {
						mixed++
					}
				}
				for _, e := range written {
					bring(e)
				}
			}()
			want, places := filesIn(t, mnt)
			// Of what was free: given to a file now, and not named by the record.
			given := int64(-1) // Btrfs says where a file lies in addresses of its own
			if k.fs != "btrfs" {
				inFree := subtractExtents(free, subtractExtents(free, mergeExtents(places)))
				given = extentBytes(subtractExtents(inFree, mergeExtents(append([]transfer.Extent(nil), written...))))
			}
			t.Logf("seed %d: %d files; files moved %d times, the file system grown %d times; %s was free, %d blocks of it written in parts; %d bytes of it given to files and never written\n%s",
				seed, len(want), moved, grown, transfer.Human(junked), mixed, given, strings.Join(lines, "\n"))
			if junked == 0 || mixed == 0 || given == 0 || moved == 0 || grown == 0 {
				t.Error("not everything was tested")
			}
			must(run("umount", mnt))
			run("btrfs", "device", "scan", "--forget", dev)
			run("losetup", "-d", dev)
			dev = must(run("losetup", "-f", "--show", dup))
			must(run("mount", "-t", k.fs, dev, mnt))
			got, _ := filesIn(t, mnt)
			for p, h := range want {
				if got[p] != h {
					t.Errorf("seed %d: %s is %s on the copy, want %s", seed, p, got[p], h)
				}
			}
			if len(got) != len(want) {
				t.Errorf("seed %d: %d files on the copy, want %d", seed, len(got), len(want))
			}
			if k.fs == "btrfs" {
				if out, err := run("btrfs", "scrub", "start", "-B", "-r", mnt); err != nil || !strings.Contains(out, "no errors found") {
					t.Errorf("seed %d: scrub: %v: %s", seed, err, out)
				}
			}
			must(run("umount", mnt))
			if out, err := run(k.check[0], append(k.check[1:], dev)...); err != nil {
				t.Errorf("seed %d: its own check: %v: %s", seed, err, out)
			}
		})
	}
}

// inPieces writes a file so that it lies in many pieces, and says where.
func inPieces(p string, r *rand.Rand) []transfer.Extent {
	os.Remove(p)
	f, err := os.Create(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, n := make([]byte, 32<<10), 20+r.Intn(40)
	for _, odd := range []int{1, 0} { // what lies between is written later, and lies elsewhere
		for i := n - 1; i >= 0; i-- {
			if i%2 == odd {
				r.Read(b)
				f.WriteAt(b, int64(i*len(b)))
			}
		}
		f.Sync()
	}
	return liesAt(p)
}

// moveExt4 moves a file as e4defrag does, which leaves alone what lies well: into the
// room that another file was given (EXT4_IOC_MOVE_EXT).
func moveExt4(p string) {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return
	}
	room, err := os.Create(p + ".room")
	if err != nil {
		return
	}
	defer os.Remove(room.Name())
	defer room.Close()
	var st syscall.Statfs_t
	if syscall.Fstatfs(int(f.Fd()), &st) != nil || syscall.Fallocate(int(room.Fd()), 0, 0, fi.Size()) != nil {
		return
	}
	arg := struct {
		_, donor                int32
		from, to, blocks, moved uint64
	}{donor: int32(room.Fd()), blocks: uint64(fi.Size() / int64(st.Bsize))}
	syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0xC028660F, uintptr(unsafe.Pointer(&arg)))
}

// liesAt: where a file lies.
func liesAt(p string) []transfer.Extent {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	l, _ := extentsOf(f)
	return l
}

// workOn does one thing to one of so many files. What the file system cannot do, or has no room
// for, is left.
func workOn(mnt string, files int, r *rand.Rand) {
	const page = 4096
	p := filepath.Join(mnt, fmt.Sprint("f", r.Intn(files)))
	some := func(most int) []byte {
		b := make([]byte, 1+r.Intn(most))
		r.Read(b)
		return b
	}
	what := r.Intn(13)
	if what < 2 { // written all over
		os.WriteFile(p, some(3<<20), 0o600)
		return
	}
	if what == 2 {
		os.Remove(p)
		return
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	n := int64(1+r.Intn(8)) << 20
	switch what {
	case 3, 4, 5, 6: // room for a file, of which some pages are written
		f.Truncate(0)
		syscall.Fallocate(int(f.Fd()), uint32(r.Intn(2)), 0, n)
		for i := r.Intn(6); i >= 0; i-- {
			f.WriteAt(some(9000), r.Int63n(n))
		}
	case 7: // a hole, zeros, a piece cut out, a piece put in
		syscall.Fallocate(int(f.Fd()), []uint32{3, 0x10, 8, 0x20}[r.Intn(4)], r.Int63n(200)*page, int64(1+r.Intn(100))*page)
	case 8: // another file on the same places, and a page of it written
		if from, err := os.Open(filepath.Join(mnt, fmt.Sprint("f", r.Intn(files)))); err == nil {
			syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 0x40049409, from.Fd()) // FICLONE
			from.Close()
			f.WriteAt(some(9000), r.Int63n(1<<20))
		}
	case 9: // longer or shorter
		f.Truncate(r.Int63n(6 << 20))
	default: // written in place, or at its end
		if fi, err := f.Stat(); err == nil {
			f.WriteAt(some(20000), r.Int63n(fi.Size()+1))
		}
	}
	if r.Intn(4) == 0 {
		f.Sync()
	}
}

// filesIn: what every file holds, and where the files lie.
func filesIn(t *testing.T, mnt string) (sums map[string]string, places []transfer.Extent) {
	t.Helper()
	sums = map[string]string{}
	names, _ := filepath.Glob(mnt + "/[fm]*")
	for _, p := range names {
		b, err := os.ReadFile(p)
		sums[filepath.Base(p)] = fmt.Sprintf("%d bytes %x %v", len(b), sha256.Sum256(b), err)
		places = append(places, liesAt(p)...)
	}
	return sums, places
}
