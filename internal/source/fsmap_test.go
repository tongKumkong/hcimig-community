//go:build !windows

package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// workingFS is a file system at work on a disk, for the rule in fsmap.go. Its
// blocks are a quarter of a copy's block, and it begins half a block into the
// disk, on a volume in two pieces of which the first lies behind the second. What a
// machine would find after a power cut (safe) runs behind what the
// file system holds in memory (now). With late, as Btrfs, a block shows in the map
// only after the next commit, though data is written there before; without, as XFS
// and ext4, the map follows the memory, and what was deleted a moment ago is
// free in it while the disk still has the file.
type workingFS struct {
	r         *rand.Rand
	late      bool
	first     int   // blocks of it on the volume's first piece
	disk      []int // what each block of the disk holds: the number of the write
	n         int
	now, safe map[int]bool
	shown     map[int]bool // the map
	freed     map[int]bool // given up since the last commit: not used again before it
	written   map[int]bool // the record of writes since the last cut
	readOnly  bool
}

const (
	fsBlock  = transfer.DefaultBlockSize / 4
	fsBegins = 2  // blocks of the disk before the file system
	fsBlocks = 90 // of the file system
	diskSize = (fsBegins + fsBlocks + 4) * fsBlock
)

func newWorkingFS(r *rand.Rand, late bool) *workingFS {
	fs := &workingFS{r: r, late: late, first: r.Intn(fsBlocks), disk: make([]int, diskSize/fsBlock), now: map[int]bool{}, safe: map[int]bool{}, shown: map[int]bool{}, freed: map[int]bool{}, written: map[int]bool{}}
	for i := range fs.disk {
		fs.n++
		fs.disk[i] = fs.n // what an earlier life of the disk left there
	}
	for i := 0; i < 60; i++ {
		fs.work()
	}
	fs.flush()
	return fs
}

// at is the block of the disk that block b of the file system lies on.
func (fs *workingFS) at(b int) int {
	if b < fs.first {
		return fsBegins + fsBlocks - fs.first + b
	}
	return fsBegins + b - fs.first
}

func (fs *workingFS) pieces() []piece {
	first := int64(fs.first) * fsBlock
	return []piece{{"sda", 0, int64(fs.at(0)) * fsBlock, first}, {"sda", first, fsBegins * fsBlock, fsBlocks*fsBlock - first}}
}

func (fs *workingFS) write(b int) {
	fs.n++
	fs.disk[fs.at(b)] = fs.n
	fs.written[fs.at(b)] = true
}

// work is one thing that a program does.
func (fs *workingFS) work() {
	from := fs.r.Intn(fsBlocks)
	n := 1 + fs.r.Intn(12)
	switch fs.r.Intn(5) {
	case 0, 1: // a file is written
		for b := from; b < from+n && b < fsBlocks; b++ {
			if !fs.freed[b] {
				fs.write(b)
				fs.now[b] = true
				if !fs.late {
					fs.shown[b] = true
				}
			}
		}
	case 2, 3: // files are deleted
		for b := from; b < from+n && b < fsBlocks; b++ {
			if fs.now[b] {
				delete(fs.now, b)
				fs.freed[b] = true
				if !fs.late {
					delete(fs.shown, b)
				}
			}
		}
	case 4:
		if fs.r.Intn(3) == 0 {
			fs.flush()
		}
	}
}

func (fs *workingFS) flush() error {
	fs.safe, fs.freed = map[int]bool{}, map[int]bool{}
	for b := range fs.now {
		fs.safe[b] = true
	}
	if fs.late {
		fs.shown = map[int]bool{}
		for b := range fs.now {
			fs.shown[b] = true
		}
	}
	return nil
}

func (fs *workingFS) free() (*fsFree, error) {
	for i := fs.r.Intn(4); i > 0; i-- { // the programs do not wait for the question
		fs.work()
	}
	var l []transfer.Extent
	for b := 0; b < fsBlocks; b++ {
		if !fs.shown[b] {
			l = append(l, transfer.Extent{Offset: int64(b) * fsBlock, Length: fsBlock})
		}
	}
	for i := fs.r.Intn(4); i > 0; i-- {
		fs.work()
	}
	return &fsFree{free: map[string][]transfer.Extent{"sda1": mergeExtents(l)}}, nil
}

func (fs *workingFS) sound() error {
	if fs.readOnly {
		return errors.New("it takes no writes any more")
	}
	return nil
}

// cut begins a new stretch of the record and returns the one that ends.
func (fs *workingFS) cut() (l []transfer.Extent) {
	for b := range fs.written {
		l = append(l, transfer.Extent{Offset: int64(b) * fsBlock, Length: fsBlock})
	}
	fs.written = map[int]bool{}
	return mergeExtents(l)
}

// copyOf copies the disk as the engine does: whole, or what the record names.
func copyOf(fs *workingFS, onNew []int, areas, leftOut []transfer.Extent) (notRead int) {
	const per = transfer.DefaultBlockSize / fsBlock
	for b := 0; b < len(fs.disk); b += per {
		off := int64(b) * fsBlock
		end := off + transfer.DefaultBlockSize
		wanted, out := areas == nil, false
		for _, e := range areas {
			wanted = wanted || e.Offset < end && off < e.Offset+e.Length
		}
		for _, e := range leftOut {
			out = out || e.Offset <= off && end <= e.Offset+e.Length
		}
		if !wanted {
			continue
		}
		for i := b; i < b+per; i++ {
			if onNew[i] = fs.disk[i]; out {
				onNew[i] = 0
			}
		}
		if out {
			notRead++
		}
		for i := fs.r.Intn(3); i > 0; i-- {
			fs.work()
		}
	}
	return notRead
}

// A machine at work is copied several times, the last time up to one moment. The
// new one starts as if the power had gone at that moment, and has to find every
// block of every file.
func TestWhatIsFreeOnAMachineAtWork(t *testing.T) {
	seed := time.Now().UnixNano()
	left := 0
	for run := 0; run < 400; run++ {
		fs := newWorkingFS(rand.New(rand.NewSource(seed+int64(run))), run%2 == 0)
		onNew := make([]int, len(fs.disk))
		copies := 1 + fs.r.Intn(4)
		for k := 1; k <= copies; k++ {
			named := fs.cut()
			if k == 1 || fs.r.Intn(3) == 0 { // the first one, or no record of the time before
				named = nil
			}
			a, err := askFree(fs)
			if err != nil {
				t.Fatal(err)
			}
			out := leftOutFree(onDisk(fs.pieces(), "sda", a.free["sda1"]), named)
			left += copyOf(fs, onNew, named, out)
			if k == copies {
				for { // the end of the final copy
					again := fs.cut()
					if len(again) == 0 {
						break
					}
					for _, e := range again {
						for b := e.Offset / fsBlock; b < (e.Offset+e.Length)/fsBlock; b++ {
							onNew[b] = fs.disk[b]
						}
					}
					if fs.r.Intn(2) == 0 {
						fs.work()
					}
				}
			}
		}
		for b := range fs.safe {
			if at := fs.at(b); onNew[at] != fs.disk[at] {
				t.Fatalf("seed %d, run %d, %d copies: block %d of a file arrived as %d, and is %d", seed, run, copies, b, onNew[at], fs.disk[at])
			}
		}
		for b := range fs.disk {
			if (b < fsBegins || b >= fsBegins+fsBlocks) && onNew[b] != fs.disk[b] {
				t.Fatalf("seed %d, run %d: block %d of the disk is no part of the file system, and did not arrive", seed, run, b)
			}
		}
	}
	if left < 400 {
		t.Errorf("only %d blocks were left out in all runs", left)
	}
	// What the record names is read, whatever the map says of it.
	const bs = transfer.DefaultBlockSize
	free, named := []transfer.Extent{{Offset: 0, Length: 9 * bs}}, []transfer.Extent{{Offset: 3*bs + 7, Length: 1}, {Offset: 6 * bs, Length: bs}}
	if got, want := leftOutFree(free, named), []transfer.Extent{{Offset: 0, Length: 3 * bs}, {Offset: 4 * bs, Length: 2 * bs}, {Offset: 7 * bs, Length: 2 * bs}}; !reflect.DeepEqual(got, want) {
		t.Errorf("left out: %v, want %v", got, want)
	}
}

func TestAFileSystemThatCannotBeRelied(t *testing.T) {
	fs := newWorkingFS(rand.New(rand.NewSource(1)), false)
	fs.readOnly = true
	if a, err := askFree(fs); a != nil || err == nil {
		t.Errorf("a file system that stopped writing: %v %v", a, err)
	}
	// One that does not answer is waited for only so long, and not asked again.
	go1, ended := make(chan bool), make(chan bool)
	ask := func() (*fsFree, error) { <-go1; defer close(ended); return &fsFree{}, nil }
	if a, err := inTime("a", 5*time.Millisecond, ask); a != nil || err == nil || !strings.Contains(err.Error(), "did not answer within 5ms") {
		t.Errorf("one that hangs: %v %v", a, err)
	}
	quick := func() (*fsFree, error) { return &fsFree{name: "/b"}, nil }
	if a, err := inTime("a", time.Second, quick); a != nil || err == nil || !strings.Contains(err.Error(), "not answered") {
		t.Errorf("one that still hangs: %v %v", a, err)
	}
	if a, err := inTime("b", time.Second, quick); err != nil || a.name != "/b" {
		t.Errorf("another one: %v %v", a, err)
	}
	close(go1)
	<-ended
	for i := 0; ; i++ {
		if a, err := inTime("a", time.Second, quick); err == nil && a.name == "/b" {
			break
		} else if i > 200 {
			t.Fatalf("after it has answered: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// fsmapSays builds an answer: device, flags, place, owner and length of each record.
func fsmapSays(b []byte, recs ...[5]uint64) {
	le := binary.LittleEndian
	le.PutUint32(b[4:], fsmapDevT)
	le.PutUint32(b[12:], uint32(len(recs)))
	for i, r := range recs {
		p := b[fsmapHead+i*fsmapRec:]
		le.PutUint32(p, uint32(r[0]))
		le.PutUint32(p[4:], uint32(r[1]))
		le.PutUint64(p[8:], r[2])
		le.PutUint64(p[16:], r[3])
		le.PutUint64(p[32:], r[4])
	}
}

func TestTheKernelsMapOfFreeSpace(t *testing.T) {
	const mib, dev = 1 << 20, 0x801
	b := fsmapAsk(4)
	if len(b) != fsmapHead+4*fsmapRec || binary.LittleEndian.Uint32(b[8:]) != 4 || b[63] != 0 || b[64] != 0 || b[128] != 0xff || b[159] != 0xff || b[160] != 0 {
		t.Fatalf("the question: % x", b[:fsmapHead])
	}
	l := &freeList{least: mib}
	fsmapSays(b,
		[5]uint64{dev, 0, 0, 7, 10 * mib},                              // a file
		[5]uint64{dev, fsmapSpecial, 10 * mib, fsmapFree, 3 * mib},     // free
		[5]uint64{dev, fsmapSpecial, 13 * mib, fsmapFree, 2 * mib},     // and on
		[5]uint64{dev, fsmapSpecial, 15 * mib, 0x58460000002, 5 * mib}) // the file system's own
	if done, err := fsmapRead(b, dev, l); done || err != nil {
		t.Fatalf("the first answer: %v %v", done, err)
	}
	if at := binary.LittleEndian.Uint64(b[72:]); at != 15*mib || binary.LittleEndian.Uint64(b[96:]) != 5*mib {
		t.Fatalf("it goes on from %d", at)
	}
	fsmapSays(b,
		[5]uint64{dev, 0, 20 * mib, fsmapFree, mib},                                  // a file whose number is that of the free areas
		[5]uint64{dev, fsmapSpecial, 21 * mib, fsmapFree, mib / 2},                   // too short
		[5]uint64{dev, fsmapSpecial, 30 * mib, fsmapFree, 9 * mib},                   // free
		[5]uint64{dev + 1, fsmapSpecial | fsmapLast, 50 * mib, fsmapFree, 100 * mib}) // on another device
	if done, err := fsmapRead(b, dev, l); !done || err != nil {
		t.Fatalf("the last answer: %v %v", done, err)
	}
	if want := []transfer.Extent{{Offset: 10 * mib, Length: 5 * mib}, {Offset: 30 * mib, Length: 9 * mib}}; !reflect.DeepEqual(l.l, want) {
		t.Fatalf("free: %v", l.l)
	}
	for name, change := range map[string]func([]byte){
		"no records":            func(b []byte) { binary.LittleEndian.PutUint32(b[12:], 0) },
		"more than there are":   func(b []byte) { binary.LittleEndian.PutUint32(b[12:], 5) },
		"devices without names": func(b []byte) { binary.LittleEndian.PutUint32(b[4:], 0) },
		"the same once more":    func(b []byte) { copy(b[64:128], b[fsmapHead:]) },
		"behind any disk":       func(b []byte) { binary.LittleEndian.PutUint64(b[fsmapHead+32:], 1<<63) },
	} {
		b := fsmapAsk(4)
		fsmapSays(b, [5]uint64{dev, fsmapSpecial, 10 * mib, fsmapFree, 3 * mib})
		change(b)
		if _, err := fsmapRead(b, dev, &freeList{}); err == nil {
			t.Errorf("%s: believed", name)
		}
	}
	// XFS: an answer made from the owners of all places is not believed, for what
	// has no owner may be on its way from one file to another.
	for name, r := range map[string][5]uint64{"a file": {dev, 0, 0, 131, 10 * mib}, "staged for a shared file": {dev, fsmapSpecial, 0, 0x58460000008, mib}} {
		b := fsmapAsk(4)
		fsmapSays(b, [5]uint64{dev, fsmapSpecial, 20 * mib, fsmapFree, 3 * mib}, r)
		if _, err := fsmapRead(b, dev, &freeList{only: true}); err == nil {
			t.Errorf("owners of places (%s): believed", name)
		}
	}
	l = &freeList{only: true}
	fsmapSays(b, [5]uint64{dev, fsmapSpecial, 0, fsmapUnknown, 10 * mib}, [5]uint64{dev, fsmapSpecial, 10 * mib, fsmapFree, 3 * mib}, [5]uint64{dev + 1, fsmapSpecial | fsmapLast, 0, 0x58460000002, mib})
	if done, err := fsmapRead(b, dev, l); !done || err != nil || len(l.l) != 1 {
		t.Errorf("the list of free places: %v %v %v", done, err, l.l)
	}
	// Millions of areas: the longer ones are kept.
	old := freeMaxExtents
	freeMaxExtents = 100
	defer func() { freeMaxExtents = old }()
	l = &freeList{least: mib}
	for i := int64(0); i < 1000; i++ {
		l.add(transfer.Extent{Offset: i * 1000 * mib, Length: (1 + i%50) * mib})
	}
	if len(l.l) > 100 || len(l.l) < 20 || l.l[0].Length < 4*mib {
		t.Errorf("%d areas kept, the first of %d", len(l.l), l.l[0].Length)
	}
	for i := 1; i < len(l.l); i++ {
		if e := l.l[i]; e.Length != (1+e.Offset/(1000*mib)%50)*mib || e.Offset <= l.l[i-1].Offset {
			t.Fatalf("area %d: %v", i, e)
		}
	}
}

func TestWhatBtrfsHasGivenOut(t *testing.T) {
	const mib, gib = 1 << 20, 1 << 30
	le := binary.LittleEndian
	answer := func(items ...[4]uint64) []byte { // device, type, offset, length
		b := btrfsAsk(1, 0, 4096)
		at := btrfsKey
		le.PutUint32(b[64:], uint32(len(items)))
		for _, it := range items {
			le.PutUint64(b[at+8:], it[0])
			le.PutUint64(b[at+16:], it[2])
			le.PutUint32(b[at+24:], uint32(it[1]))
			le.PutUint32(b[at+28:], 48)
			le.PutUint64(b[at+btrfsItem+24:], it[3])
			at += btrfsItem + 48
		}
		return b
	}
	used, none, err := btrfsRead(answer([4]uint64{1, btrfsDevExtent, mib, 8 * mib}, [4]uint64{1, btrfsDevExtent, 100 * mib, gib}), 1, nil)
	if err != nil || none || extentBytes(used) != 8*mib+gib {
		t.Fatalf("%v %v %v", used, none, err)
	}
	if _, none, err := btrfsRead(answer(), 1, used); !none || err != nil {
		t.Fatalf("the end: %v %v", none, err)
	}
	for name, it := range map[string][4]uint64{"another device": {2, btrfsDevExtent, mib, mib}, "another kind": {1, 216, mib, mib}, "no length": {1, btrfsDevExtent, mib, 0}, "too long": {1, btrfsDevExtent, mib, 1 << 63}} {
		if _, _, err := btrfsRead(answer(it), 1, nil); err == nil {
			t.Errorf("%s: believed", name)
		}
	}
	got := btrfsFree(used, 300*gib)
	want := []transfer.Extent{{Offset: 9 * mib, Length: 55 * mib}, {Offset: 64*mib + 64<<10, Length: 36*mib - 64<<10}, {Offset: 100*mib + gib, Length: 255*gib - 100*mib},
		{Offset: 256*gib + 64<<10, Length: 44*gib - 64<<10}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("free: %v\nwant  %v", got, want)
	}
}

// What services wrote last is written out by the file systems on disks. One of the
// network is not asked, because its server can be gone. Everything is written out
// for what cannot be asked by itself. One that fails does not keep the others.
func TestFlushOfTheDisks(t *testing.T) {
	const disks = "31 1 8:1 / / rw - ext4 /dev/sda1 rw\n" +
		"32 31 8:1 /srv /mnt/srv rw - ext4 /dev/sda1 rw\n" +
		"33 31 253:4 / /data rw - xfs /dev/mapper/vg-data rw\n" +
		"34 31 7:3 / /snap/x/1 ro - squashfs /dev/loop3 ro\n" +
		"35 31 0:50 / /home rw - nfs4 files.example.com:/home rw\n" +
		"36 31 0:21 / /run rw - tmpfs tmpfs rw\n"
	for _, x := range []struct {
		name, more string
		covered    string // the place where another one is seen
		fails      string
		asked      string
		all        int
	}{
		{"disks and a share", "", "", "", "/ /data", 0},
		{"covered in one place", "", "/", "", "/ /data /mnt/srv", 0},
		{"covered in the only one", "", "/data", "", "/ /data", 1},
		{"Btrfs", "37 31 0:33 /@ /opt rw - btrfs /dev/sdb1 rw", "/opt", "", "/ /data /opt", 1},
		{"one fails", "", "", "/", "/ /data", 0},
		{"one on a disk that is not copied", "37 31 8:17 / /backup rw - ext4 /dev/sdb1 rw", "", "", "/ /data", 0},
	} {
		var asked []string
		all := 0
		err := flushDisks(disks+x.more, nil, func(dev string) bool { return dev == "8:17" }, func(l mountLine) (bool, error) {
			if asked = append(asked, l.point); l.point == x.fails {
				return true, errors.New("input/output error")
			}
			return l.point != x.covered, nil
		}, func() { all++ })
		if got := strings.Join(asked, " "); got != x.asked || all != x.all || (err != nil) != (x.fails != "") {
			t.Errorf("%s: asked %s, everything %d times, %v", x.name, got, all, err)
		}
	}
}

func TestMountsAndSwap(t *testing.T) {
	l := mountLines(strings.Join([]string{
		"30 1 8:1 /etc/hosts /etc/hosts rw,relatime - ext4 /dev/sda1 rw",
		"31 1 8:1 / /srv/my\\040files rw,relatime shared:1 master:2 - ext4 /dev/sda1 rw,errors=remount-ro",
		"32 1 8:2 / /old ro,relatime - xfs /dev/sda2 ro,attr2",
		"33 1 8:3 / /new ro,relatime - xfs /dev/sda3 rw,attr2",
		"garbage", ""}, "\n"))
	want := []mountLine{{"8:1", "/srv/my files", "ext4", false}, {"8:2", "/old", "xfs", true}, {"8:3", "/new", "xfs", false}, {"8:1", "/etc/hosts", "ext4", false}}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("mounts: %v", l)
	}
	if got := swapAreas("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n/dev/dm-1  partition\t2097148\t0\t-2\n/swapfile file\t100\t0\t-3\n/dev/shm/sda1 file\t100\t0\t-4\n"); !reflect.DeepEqual(got, []string{"/dev/dm-1"}) {
		t.Errorf("swap: %q", got)
	}
	// XFS keeps some back from its count; much more than that is a mistake.
	const gib = 1 << 30
	for free, bad := range map[int64]bool{40 * gib: false, 43 * gib: false, 50 * gib: true} {
		if got := tooMuchFree([]transfer.Extent{{Offset: 0, Length: free}}, 40*gib, 100*gib); got != bad {
			t.Errorf("%s of 100 GiB, counted 40: %v", transfer.Human(free), got)
		}
	}
	line := (&fsFree{name: "/data", size: 100 * gib, used: 40 * gib}).line("xfs", "sdb", 59*gib)
	if !strings.Contains(line, fmt.Sprintf("%s in use; %s of free space is not read on sdb", transfer.Human(40*gib), transfer.Human(59*gib))) {
		t.Error(line)
	}
}
