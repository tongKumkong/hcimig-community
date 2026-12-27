package source

import (
	"path/filepath"
	"sync"
	"time"

	"hcimig/internal/transfer"
)

// countLimit: how long a file system has for its count. One that hangs is not asked again
// before it has answered.
const countLimit = 5 * time.Second

// localFree is about what freeOn finds on each of the disks.
func localFree(disks []string) map[string]int64 {
	free, m := map[string]int64{}, readMap(disks)
	for _, p := range mountedPlaces(m) {
		p := p
		a, err := inTime("count "+p.id, countLimit, func() (*fsFree, error) {
			fs, err := openFS(p)
			if err != nil {
				return nil, err
			}
			defer fs.f.Close()
			return fs.count()
		})
		if err != nil {
			continue
		}
		for name, l := range p.devs {
			device := sectors(sysText(filepath.Join(m.sys, "class/block", name, "size")))
			for _, on := range l {
				if a.free != nil {
					free[on.disk] += extentBytes(onDisk([]piece{on}, on.disk, a.free[name]))
				} else {
					free[on.disk] += share(a.size-a.used, on.n, device)
				}
			}
		}
	}
	for _, dev := range swapAreas(readTrim("/proc/swaps")) {
		for _, on := range m.pieces(blockName(dev), 0) {
			free[on.disk] += extentBytes(onDisk([]piece{on}, on.disk, []transfer.Extent{{Offset: 64 << 10, Length: 1 << 60}}))
		}
	}
	return free
}

// count is how much is free. Btrfs says at once where that is (free): its own count takes
// in what a copy reads all the same.
func (fs *mountedFS) count() (*fsFree, error) {
	if fs.kind == "btrfs" {
		return fs.free()
	}
	if err := fs.sound(); err != nil {
		return nil, err
	}
	if err := fs.namesFree(); err != nil {
		return nil, err
	}
	return fs.size()
}

// namesFree: nil when the kernel can say of this file system what is free in it. Where it
// cannot, a copy reads the free space too. It is asked for the first place alone, and
// once for each time the file system is mounted.
func (fs *mountedFS) namesFree() error {
	freeNamed.Lock()
	defer freeNamed.Unlock()
	err, asked := freeNamed.by[fs.id]
	if !asked {
		err = fs.ioctl(fsGetMap, fsmapAsk(1))
		if freeNamed.by == nil {
			freeNamed.by = map[string]error{}
		}
		freeNamed.by[fs.id] = err
	}
	return err
}

var freeNamed struct {
	sync.Mutex
	by map[string]error
}
