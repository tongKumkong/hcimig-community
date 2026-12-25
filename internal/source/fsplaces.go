//go:build !windows

package source

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// Where the file systems that are mounted on a running Linux lie on the disks
// that are read. The record of writes needs it to know a file system's own
// discards (track/discard.go).

// piece is a stretch of a block device: its bytes [at, at+n) are the bytes
// [on, on+n) of a disk that is read.
type piece struct {
	disk      string // its name, "sda" or "cciss/c0d0"
	at, on, n int64
}

// blockMap finds the pieces of a device. It goes down through what keeps bytes
// in a row together: partitions, the device mapper's "linear" (LVM, the
// partitions of a disk with several paths) and RAID 1, which has every byte once
// on each member. What lies on anything else (striped, thin, encrypted, a
// snapshot, another RAID, DRBD) is left out: it is not known where it is.
type blockMap struct {
	sys   string          // "/sys"
	disks map[string]bool // those that are read, by their names
	table func(major, minor uint32) ([]dmTarget, error)
}

// dmTarget is a line of a device mapper's table, in bytes.
type dmTarget struct {
	at, n  int64
	kind   string // "linear"
	params string // "8:2 2048"
}

func sysText(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}

// sectors reads a number of 512-byte sectors, as bytes; -1: there is none.
func sectors(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/512 {
		return -1
	}
	return n * 512
}

func (m *blockMap) pieces(name string, depth int) (out []piece) {
	dir := filepath.Join(m.sys, "class/block", name)
	size := sectors(sysText(dir + "/size"))
	if size <= 0 || depth > 8 {
		return nil
	}
	if disk := strings.ReplaceAll(name, "!", "/"); m.disks[disk] {
		return []piece{{disk, 0, 0, size}}
	}
	if _, err := os.Stat(dir + "/partition"); err == nil {
		start := sectors(sysText(dir + "/start"))
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || start < 0 {
			return nil
		}
		return part(m.pieces(filepath.Base(filepath.Dir(real)), depth+1), start, size, 0)
	}
	if strings.HasPrefix(name, "dm-") {
		var major, minor uint32
		if n, _ := fmt.Sscanf(sysText(dir+"/dev"), "%d:%d", &major, &minor); n != 2 {
			return nil
		}
		l, err := m.table(major, minor)
		if err != nil {
			return nil
		}
		for _, t := range l {
			f := strings.Fields(t.params)
			if t.kind != "linear" || len(f) != 2 {
				continue
			}
			from := sectors(f[1])
			under, err := filepath.EvalSymlinks(filepath.Join(m.sys, "dev/block", f[0]))
			if err != nil || from < 0 {
				continue
			}
			out = append(out, part(m.pieces(filepath.Base(under), depth+1), from, t.n, t.at)...)
		}
		return out
	}
	if sysText(dir+"/md/level") == "raid1" {
		l, _ := filepath.Glob(dir + "/md/dev-*")
		for _, d := range l {
			from := sectors(sysText(d + "/offset"))
			under, err := filepath.EvalSymlinks(d + "/block")
			if err != nil || from < 0 {
				continue
			}
			out = append(out, part(m.pieces(filepath.Base(under), depth+1), from, size, 0)...)
		}
	}
	return out
}

// part is what lies on the bytes [from, from+n) of a device with these pieces,
// for something that has them from its byte at on.
func part(l []piece, from, n, at int64) (out []piece) {
	for _, p := range l {
		lo, hi := p.at, p.at+p.n
		if lo < from {
			lo = from
		}
		if hi > from+n {
			hi = from + n
		}
		if lo < hi {
			out = append(out, piece{p.disk, at + lo - from, p.on + lo - p.at, hi - lo})
		}
	}
	return out
}

// fsPlace is a file system that is mounted.
type fsPlace struct {
	kind string // the driver's name; ext4 mounts ext2 and ext3 too
	dir  string // its folder in /sys/fs
	id   string // this mount of it (mountID)
	devs map[string][]piece
}

// mountedPlaces lists the file systems that are mounted, in whichever name space,
// and that lie on the disks at least in part. The kernel shows them in /sys/fs, by
// their device; Btrfs, which can have several, by its own number.
func mountedPlaces(m *blockMap) (out []fsPlace) {
	fsSeen.Lock()
	defer fsSeen.Unlock()
	there := map[string]bool{}
	for _, kind := range []string{"ext4", "xfs", "f2fs", "btrfs"} {
		root := filepath.Join(m.sys, "fs", kind)
		l, _ := os.ReadDir(root)
		for _, e := range l {
			dir := filepath.Join(root, e.Name())
			there[dir] = true
			on := []string{e.Name()}
			if kind == "btrfs" {
				on = nil
				devs, _ := os.ReadDir(dir + "/devices")
				for _, d := range devs {
					on = append(on, d.Name())
				}
			}
			f := fsPlace{kind: kind, dir: dir, devs: map[string][]piece{}}
			for _, d := range on {
				if p := m.pieces(d, 0); len(p) > 0 {
					f.devs[d] = p
				}
			}
			if len(f.devs) == 0 {
				continue // not a file system (features, stats), or on no disk that is read
			}
			if f.id = mountID(dir); f.id != "" {
				out = append(out, f)
			}
		}
	}
	for dir, s := range fsSeen.by {
		if !there[dir] && strings.HasPrefix(dir, m.sys+"/") {
			s.f.Close()
			delete(fsSeen.by, dir)
		}
	}
	return out
}

// fsSeen tells one mount of a file system from the next. The kernel makes the
// folder of a file system in /sys/fs when it is mounted and takes it away with
// it; each has a number, and kernels before 4.14 give the number of one that is
// gone to the next. So the folder is held open: its number stays taken as long
// as that. It holds nothing of the file system, which can be unmounted.
var fsSeen struct {
	sync.Mutex
	by map[string]*seenFS
	n  int
}

type seenFS struct {
	f   *os.File
	ino uint64
	n   int
}

// mountID names the mount that this folder is of (fsSeen held).
func mountID(dir string) string {
	ino := func(st os.FileInfo, err error) uint64 {
		if err == nil {
			if s, ok := st.Sys().(*syscall.Stat_t); ok {
				return uint64(s.Ino)
			}
		}
		return 0
	}
	s := fsSeen.by[dir]
	if now := ino(os.Lstat(dir)); s == nil || now == 0 || now != s.ino {
		if s != nil {
			s.f.Close()
			delete(fsSeen.by, dir)
		}
		f, err := os.Open(dir)
		if err != nil {
			return ""
		}
		if fsSeen.by == nil {
			fsSeen.by = map[string]*seenFS{}
		}
		fsSeen.n++
		s = &seenFS{f: f, ino: ino(f.Stat()), n: fsSeen.n}
		fsSeen.by[dir] = s
	}
	return dir + "#" + strconv.Itoa(s.n)
}

// mountedOn is track.Config.Mounted.
func mountedOn(m *blockMap) (out []track.Mounted) {
	for _, f := range mountedPlaces(m) {
		on := map[string][]transfer.Extent{}
		for _, l := range f.devs {
			for _, p := range l {
				on[p.disk] = append(on[p.disk], transfer.Extent{Offset: p.on, Length: p.n})
			}
		}
		for k := range on {
			on[k] = mergeExtents(on[k])
		}
		out = append(out, track.Mounted{ID: f.id, On: on})
	}
	return out
}

// The device mapper's question what a device consists of (<linux/dm-ioctl.h>).
const (
	dmTableStatus = 0xC138FD0C // _IOWR(0xfd, 12, struct dm_ioctl)
	dmHead        = 312        // sizeof(struct dm_ioctl)
	dmSpec        = 40         // sizeof(struct dm_target_spec)
	dmWantTable   = 1 << 4     // DM_STATUS_TABLE_FLAG: the table, not the state
	dmNoFlush     = 1 << 11    // DM_NOFLUSH_FLAG: nothing is written out for the answer
	dmFull        = 1 << 8     // DM_BUFFER_FULL_FLAG
)

// dmParse reads the answer: one record after the other, each says where the
// next one begins, counted from the first.
func dmParse(b []byte) ([]dmTarget, error) {
	le := binary.LittleEndian
	n, first := int(le.Uint32(b[20:])), int(le.Uint32(b[16:]))
	if le.Uint32(b[28:])&dmFull != 0 || first < dmHead {
		return nil, syscall.EINVAL
	}
	text := func(p []byte) string {
		if i := bytes.IndexByte(p, 0); i >= 0 {
			p = p[:i]
		}
		return string(p)
	}
	var out []dmTarget
	for at := first; n > 0; n-- {
		if at < first || at+dmSpec > len(b) {
			return nil, syscall.EINVAL
		}
		r := b[at:]
		next := first + int(le.Uint32(r[20:]))
		if next <= at || next > len(b) {
			return nil, syscall.EINVAL
		}
		out = append(out, dmTarget{at: int64(le.Uint64(r)) * 512, n: int64(le.Uint64(r[8:])) * 512, kind: text(r[24:40]), params: text(b[at+dmSpec : next])})
		at = next
	}
	return out, nil
}
