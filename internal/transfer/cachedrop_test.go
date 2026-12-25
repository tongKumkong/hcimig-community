package transfer

import (
	"bytes"
	"errors"
	"sync"
	"testing"

	"hcimig/internal/inventory"
)

// cachedTarget models a whole-disk device read through a page cache that
// the guest adaptation bypasses (it writes through partition devices):
// reads come from the cache until DropCache.
type cachedTarget struct {
	*memTarget
	mu    sync.Mutex
	cache map[int64][]byte // block offset -> what the cache holds
	drops int
}

func (c *cachedTarget) ReadAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	if b, ok := c.cache[off]; ok && len(b) == len(p) {
		copy(p, b)
		c.mu.Unlock()
		return len(p), nil
	}
	c.mu.Unlock()
	n, err := c.memTarget.ReadAt(p, off)
	c.mu.Lock()
	c.cache[off] = append([]byte(nil), p[:n]...)
	c.mu.Unlock()
	return n, err
}

func (c *cachedTarget) WriteAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	delete(c.cache, off) // its own writes go through the cache
	c.mu.Unlock()
	return c.memTarget.WriteAt(p, off)
}

func (c *cachedTarget) DropCache() error {
	c.mu.Lock()
	c.cache, c.drops = map[int64][]byte{}, c.drops+1
	c.mu.Unlock()
	return nil
}

// After a failed adaptation (that wrote through another device) the next
// session reads the disk, not stale cached pages: the copy repairs what the
// adaptation wrote.
func TestReceiverDropsTheCacheAfterAnAdaptation(t *testing.T) {
	const bs = 64 << 10
	s := &memSource{data: make([]byte, 2<<20)}
	s.write(0, []byte("boot sector"))
	s.write(5*bs, []byte("file system"))
	tg := &cachedTarget{memTarget: &memTarget{name: "/dev/vda", data: make([]byte, len(s.data))}, cache: map[int64][]byte{}}
	runs := 0
	r := &Receiver{Disks: []TargetDisk{tg}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		runs++
		if runs > 1 {
			return "adapted", nil
		}
		// The first adaptation writes behind the device's cache, then fails.
		tg.memTarget.mu.Lock()
		copy(tg.memTarget.data[5*bs:], "half adapted")
		tg.memTarget.mu.Unlock()
		return "", errors.New("adaptation failed")
	}}
	r.blank.back.on = true // what reads back between the copies drops the cache too, and is not what is looked at
	// A pass that reads every block of the target (fills the cache).
	if _, err := memPass(t, r, []SourceDisk{s.open("disk0", 0, nil, "cd")}, SendOptions{BlockSize: bs, Workers: 1}); err != nil {
		t.Fatal(err)
	}
	before := tg.drops
	memPass(t, r, []SourceDisk{s.open("disk0", 0, nil, "cd")}, SendOptions{BlockSize: bs, Workers: 1, Final: true, FinalID: "c1"})
	if tg.drops == before {
		t.Fatal("the cache was not dropped after the adaptation")
	}
	// The cutover again: the disk is read again, the adaptation's writes
	// seen and repaired.
	tg.mu.Lock()
	tg.cache[5*bs] = append([]byte(nil), s.data[5*bs:6*bs]...) // a stale page, as before the adaptation
	tg.mu.Unlock()
	if _, err := memPass(t, r, []SourceDisk{s.open("disk0", 0, nil, "cd")}, SendOptions{BlockSize: bs, Workers: 1, Final: true, FinalID: "c2"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tg.memTarget.data, s.data) {
		t.Fatal("the destination keeps what the failed adaptation wrote: hashes came from stale cached pages")
	}
}
