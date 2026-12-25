//go:build !windows

package source

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/transfer"
)

// What a running Linux says is free.
//
// XFS and ext4 name the free areas of a mounted file system (FS_IOC_GETFSMAP,
// kernel 4.12 and later), Btrfs the areas of its devices that it has given out
// (its device tree). Both questions only read. A copy that reads whole disks
// leaves out what is free, and the new VM has zeros there. Until 2026-12-24 it
// read all of it: terabytes of nothing on a file server, and every file that was
// ever deleted.
//
// The rule that keeps it exact. A system at work takes free areas into use while
// it is copied, and the copy has zeros in them. The record of writes makes that
// good, because a file system writes an area before anything depends on it:
//
//  1. the record is cut;
//  2. the file system writes out what it holds in memory. Btrfs notes an area as
//     given out some time after it began to write there, by its next commit: from
//     here on the map has every area that was written to before the cut;
//  3. the map is asked for;
//  4. the file system writes out what it holds once more: what was deleted
//     right before 3 is free in the map, and would be a file again after a power
//     cut for as long as the deletion is not on the disk. The moment that a final
//     copy shows is a later one;
//  5. the disk is read. What was free and is in use now was written to since the
//     cut, so the next copy reads it, or the end of this one, if it is the final
//     one (transfer/settle.go).
//
// So the map is not used where nothing follows that reads what was written
// meanwhile: in a final copy of a disk whose writes are not recorded. A copy that
// goes by the record reads what that names, whatever the map would say, and one
// whose record was found wrong reads everything.
//
// Read whole, as before: a file system that is mounted read-only or has found
// errors in itself (what it holds in memory may never reach the disk), one that
// lies on something else than partitions, plain LVM volumes and RAID 1
// (blockMap), and whatever the kernel has no such answer for.

// liveFS is a mounted file system, as the question for its free space needs it.
type liveFS interface {
	// flush writes out what it holds in memory.
	flush() error
	// free is what it calls free.
	free() (*fsFree, error)
	// sound: it takes writes, and has found no errors in itself.
	sound() error
}

// fsFree is a file system's answer.
type fsFree struct {
	name       string // where it is mounted
	size, used int64
	free       map[string][]transfer.Extent // by the device's name in /sys/class/block
}

// askFree is steps 2 to 4 of the rule.
func askFree(fs liveFS) (*fsFree, error) {
	if err := fs.flush(); err != nil {
		return nil, err
	}
	a, err := fs.free()
	if err != nil {
		return nil, err
	}
	if err := fs.flush(); err != nil {
		return nil, err
	}
	if err := fs.sound(); err != nil {
		return nil, err
	}
	return a, nil
}

// asking: the file systems that have not answered yet, by their mount.
var asking struct {
	sync.Mutex
	of map[string]bool
}

// inTime waits for the answer no longer than limit. A file system whose disk
// hangs, or that somebody has paused, gives none; it is not asked again before
// it has answered.
func inTime(id string, limit time.Duration, ask func() (*fsFree, error)) (*fsFree, error) {
	asking.Lock()
	busy := asking.of[id]
	if asking.of == nil {
		asking.of = map[string]bool{}
	}
	asking.of[id] = true
	asking.Unlock()
	if busy {
		return nil, errors.New("it has not answered an earlier copy yet")
	}
	type answer struct {
		a   *fsFree
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		a, err := ask()
		asking.Lock()
		delete(asking.of, id)
		asking.Unlock()
		ch <- answer{a, err}
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.a, r.err
	case <-t.C:
		return nil, fmt.Errorf("it did not say within %s what is free", limit)
	}
}

// freeList takes in free areas in order. Those that are too short to hold a
// block of a copy are dropped, and longer ones when there are too many.
type freeList struct {
	l     []transfer.Extent
	least int64
	// only: the answer names free places and nothing else (XFS, asNobody).
	only bool
}

func (f *freeList) add(e transfer.Extent) {
	if n := len(f.l); n > 0 {
		last := &f.l[n-1]
		if last.Offset+last.Length == e.Offset {
			last.Length += e.Length
			return
		}
		if last.Length < f.least {
			f.l = f.l[:n-1]
		}
	}
	if len(f.l) >= freeMaxExtents { // the longer half stays
		ln := make([]int64, len(f.l))
		for i, x := range f.l {
			ln[i] = x.Length
		}
		sort.Slice(ln, func(i, j int) bool { return ln[i] < ln[j] })
		f.least = ln[len(ln)/2]
		k := 0
		for _, x := range f.l {
			if x.Length > f.least {
				f.l[k] = x
				k++
			}
		}
		f.l = f.l[:k]
	}
	f.l = append(f.l, e)
}

// The answer of FS_IOC_GETFSMAP (<linux/fsmap.h>): a head with two keys, the
// first and the last place asked for, then records of the same shape as a key.
const (
	fsmapHead    = 192
	fsmapRec     = 64
	fsmapDevT    = 1    // FMH_OF_DEV_T: the records name devices by their numbers
	fsmapSpecial = 0x10 // FMR_OF_SPECIAL_OWNER
	fsmapLast    = 0x20 // FMR_OF_LAST
	fsmapFree    = 1    // FMR_OWN_FREE
	fsmapUnknown = 2    // FMR_OWN_UNKNOWN: in use
)

// fsmapAsk prepares the question for a whole file system with room for n
// records.
func fsmapAsk(n int) []byte {
	b := make([]byte, fsmapHead+n*fsmapRec)
	binary.LittleEndian.PutUint32(b[8:], uint32(n))
	for i := 128; i < 160; i++ { // the last key: device, flags, place, owner, offset
		b[i] = 0xff
	}
	return b
}

// fsmapRead takes the free areas of the device dev out of an answer, and
// prepares b for the next question, which goes on after the last record.
// done: there is nothing after it.
func fsmapRead(b []byte, dev uint32, free *freeList) (done bool, err error) {
	le := binary.LittleEndian
	key := func(r []byte) [2]uint64 { return [2]uint64{uint64(le.Uint32(r)), le.Uint64(r[8:])} }
	n, was := int(le.Uint32(b[12:])), key(b[64:])
	if n == 0 || n > (len(b)-fsmapHead)/fsmapRec {
		return false, fmt.Errorf("the kernel's map of it breaks off (%d records)", n)
	}
	if le.Uint32(b[4:])&fsmapDevT == 0 {
		return false, errors.New("the kernel's map of it does not name its devices")
	}
	for i := 0; i < n; i++ {
		r := b[fsmapHead+i*fsmapRec:]
		flags, at, ln := le.Uint32(r[4:]), le.Uint64(r[8:]), le.Uint64(r[32:])
		if own := le.Uint64(r[16:]); free.only && le.Uint32(r) == dev && (flags&fsmapSpecial == 0 || own != fsmapFree && own != fsmapUnknown) {
			return false, errors.New("the kernel's map of it is made from the owners of its places, and one that moves has none")
		}
		if le.Uint32(r) == dev && flags&fsmapSpecial != 0 && le.Uint64(r[16:]) == fsmapFree {
			if at > math.MaxInt64 || ln > math.MaxInt64-at {
				return false, errors.New("the kernel's map of it has an area behind any disk's end")
			}
			free.add(transfer.Extent{Offset: int64(at), Length: int64(ln)})
		}
		done = flags&fsmapLast != 0
	}
	copy(b[64:128], b[fsmapHead+(n-1)*fsmapRec:])
	if now := key(b[64:]); !done && (now[0] < was[0] || now[0] == was[0] && now[1] <= was[1]) {
		return false, errors.New("the kernel's map of it does not get on")
	}
	return done, nil
}

// The device tree of Btrfs (<linux/btrfs_tree.h>, BTRFS_IOC_TREE_SEARCH_V2).
const (
	btrfsKey       = 112 // sizeof(struct btrfs_ioctl_search_args_v2)
	btrfsItem      = 32  // sizeof(struct btrfs_ioctl_search_header)
	btrfsDevTree   = 4
	btrfsDevExtent = 204
)

// btrfsAsk asks for the areas of a device from an offset on, in an answer of at
// most n bytes.
func btrfsAsk(devid, from uint64, n int) []byte {
	b, le := make([]byte, btrfsKey+n), binary.LittleEndian
	le.PutUint64(b[0:], btrfsDevTree)
	le.PutUint64(b[8:], devid)
	le.PutUint64(b[16:], devid)
	le.PutUint64(b[24:], from)
	le.PutUint64(b[32:], math.MaxUint64)
	le.PutUint64(b[48:], math.MaxUint64) // any generation
	le.PutUint32(b[56:], btrfsDevExtent)
	le.PutUint32(b[60:], btrfsDevExtent)
	le.PutUint32(b[64:], math.MaxUint32) // as many as there is room for
	le.PutUint64(b[104:], uint64(n))
	return b
}

// btrfsRead takes the areas of the device that are given out from an answer.
// none: there are no more.
func btrfsRead(b []byte, devid uint64, used []transfer.Extent) (_ []transfer.Extent, none bool, err error) {
	le := binary.LittleEndian
	n, at := le.Uint32(b[64:]), btrfsKey
	for i := uint32(0); i < n; i++ {
		if at+btrfsItem > len(b) {
			return used, false, errors.New("an answer that breaks off")
		}
		h := b[at:]
		ln := int(le.Uint32(h[28:]))
		if le.Uint64(h[8:]) != devid || le.Uint32(h[24:]) != btrfsDevExtent || ln < 32 || at+btrfsItem+ln > len(b) {
			return used, false, errors.New("an answer that was not asked for")
		}
		off, size := le.Uint64(h[16:]), le.Uint64(h[btrfsItem+24:])
		if off > math.MaxInt64 || size > math.MaxInt64-off || size == 0 {
			return used, false, errors.New("an area behind any disk's end")
		}
		used = append(used, transfer.Extent{Offset: int64(off), Length: int64(size)})
		at += btrfsItem + ln
	}
	return used, n == 0, nil
}

// btrfsKept: what Btrfs has on every device without giving it out: the first MiB,
// which it never uses for anything else, and the copies of its superblock.
var btrfsKept = []transfer.Extent{{Offset: 0, Length: 1 << 20}, {Offset: 64 << 20, Length: 64 << 10}, {Offset: 256 << 30, Length: 64 << 10}}

// btrfsParity: some of a Btrfs is kept as RAID 5 or 6, by its answer about its kinds
// of space. The parity of a row is reckoned from all that lies in it, also from what
// nobody has written there. When a disk is lost, what it held is reckoned back from
// that. So a copy may leave nothing out of what can become part of a row later: no
// write would name it.
func btrfsParity(b []byte) bool {
	le := binary.LittleEndian
	for i, at := uint64(0), 16; i < le.Uint64(b[8:]) && at+24 <= len(b); i, at = i+1, at+24 {
		if le.Uint64(b[at:])&(1<<7|1<<8) != 0 {
			return true
		}
	}
	return false
}

// btrfsFree is what of a device of size bytes is not given out.
func btrfsFree(used []transfer.Extent, size int64) []transfer.Extent {
	return subtractExtents([]transfer.Extent{{Offset: 0, Length: size}}, mergeExtents(append(append([]transfer.Extent(nil), used...), btrfsKept...)))
}

// tooMuchFree: a map calls more free than the file system itself counts (free
// of size bytes): this program or the kernel got something wrong. XFS counts
// what it keeps back as used, a few hundredths of its size.
func tooMuchFree(l []transfer.Extent, free, size int64) bool {
	return extentBytes(l) > free+size/20+64<<20
}

// leftOutFree is what a copy does not read of the free areas of a disk: whole
// blocks, and none in which there is something to read all the same.
func leftOutFree(free, read []transfer.Extent) []transfer.Extent {
	return wholeBlocks(subtractExtents(mergeExtents(free), mergeExtents(read)), transfer.DefaultBlockSize)
}

// mountLine is a line of /proc/self/mountinfo.
type mountLine struct {
	dev   string // "8:1"
	point string
	kind  string // "ext4"
	ro    bool   // the file system itself takes no writes
}

// mountLines reads them, those of whole file systems first: another place of the
// same one can be a file.
func mountLines(info string) []mountLine {
	var l []mountLine
	root := map[int]bool{}
	for _, s := range strings.Split(info, "\n") {
		halves := strings.SplitN(s, " - ", 2)
		f := strings.Fields(halves[0])
		if len(halves) != 2 || len(f) < 6 {
			continue
		}
		g := strings.Fields(halves[1])
		if len(g) < 3 {
			continue
		}
		root[len(l)] = f[3] == "/"
		l = append(l, mountLine{dev: f[2], point: unescapeMount(f[4]), kind: g[0], ro: strings.HasPrefix(g[2]+",", "ro,")})
	}
	order := make([]int, len(l))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return root[order[a]] && !root[order[b]] })
	out := make([]mountLine, len(l))
	for i, k := range order {
		out[i] = l[k]
	}
	return out
}

// flushDisks writes out what is in memory for the file systems on disks, and what
// was written to these disks past any file system, however long that takes. Each
// file system by itself (one; false: that was not possible), because a flush of
// everything (all) does not end while the server of a network mount is gone: it is
// only for what is left then.
func flushDisks(info string, disks []transfer.SourceDisk, one func(mountLine) (bool, error), all func()) (bad error) {
	lines, left := mountLines(info), map[string]bool{} // by device
	for _, l := range lines {
		noDevice := strings.HasPrefix(l.dev, "0:") && l.kind != "btrfs" && l.kind != "zfs" && l.kind != "bcachefs"
		if !l.ro && !noDevice {
			left[l.dev] = true
		}
	}
	for _, l := range lines {
		if !left[l.dev] {
			continue
		}
		done, err := one(l)
		if err != nil && bad == nil {
			bad = fmt.Errorf("%s: %v", l.point, err)
		}
		if done {
			delete(left, l.dev)
		}
	}
	if len(left) > 0 {
		all()
	}
	for _, d := range disks {
		f, err := os.Open(d.Info().Path)
		if err == nil {
			err = f.Sync()
			f.Close()
		}
		if err != nil && bad == nil {
			bad = err
		}
	}
	return bad
}

func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// swapAreas: the devices that /proc/swaps names as swap in use, by their names in
// /dev. Nothing that starts anew reads what is swapped out, only the first page.
func swapAreas(swaps string) (out []string) {
	for _, s := range strings.Split(swaps, "\n") {
		if f := strings.Fields(s); len(f) >= 3 && f[1] == "partition" && strings.HasPrefix(f[0], "/dev/") {
			out = append(out, unescapeMount(f[0]))
		}
	}
	return out
}

// line is the record's line for a file system, in the words of freeLine; left is
// what this copy does not read of it on this disk.
func (a *fsFree) line(kind, disk string, left int64) string {
	return fmt.Sprintf("%s %s %s, %s in use; %s of free space is not read on %s", a.name, kind, transfer.Human(a.size), transfer.Human(a.used), transfer.Human(left), disk)
}

// onDisk is what of areas of a device lies on a disk, by the device's pieces.
func onDisk(pieces []piece, disk string, l []transfer.Extent) (out []transfer.Extent) {
	for _, p := range pieces {
		if p.disk != disk {
			continue
		}
		for _, e := range l {
			lo, hi := e.Offset, e.Offset+e.Length
			if lo < p.at {
				lo = p.at
			}
			if hi > p.at+p.n {
				hi = p.at + p.n
			}
			if lo < hi {
				out = append(out, transfer.Extent{Offset: p.on + lo - p.at, Length: hi - lo})
			}
		}
	}
	return out
}
