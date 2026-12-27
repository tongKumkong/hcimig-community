package transfer

import (
	"runtime"
	"testing"
)

// probed calls at in the reads that pass these places of the disk.
type probed struct {
	hollow
	at map[int64]func()
}

func (d *probed) ReadAt(p []byte, off int64) (int, error) {
	if f := d.at[off]; f != nil {
		f()
	}
	return d.hollow.ReadAt(p, off)
}

// A disk that is read whole does not take more memory on the source the further
// the copy gets: what the new VM told of a place goes when the place was compared.
// (Its memory of what it has read is there from the first block on: 8 bytes per
// block, 128 MiB for 16 TiB.)
func TestMemoryOfALargeDisk(t *testing.T) {
	const bs, blocks = 64 << 10, 1 << 18
	held := func(n *uint64) func() {
		return func() {
			var m runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m)
			*n = m.HeapAlloc
		}
	}
	var early, late uint64
	src := &probed{hollow: hollow{size: bs * blocks}}
	src.at = map[int64]func(){bs * (blocks / 16): held(&early), bs * (blocks * 15 / 16): held(&late)}
	r := &Receiver{Disks: []TargetDisk{&hollow{size: bs * blocks}}}
	seen := NewSeen()
	res, err := memPass(t, r, []SourceDisk{src}, SendOptions{BlockSize: bs, Workers: 4, Seen: seen})
	if err != nil || res.Disks[0].Unchanged != blocks {
		t.Fatalf("%v, %+v", err, res)
	}
	if grew := (int64(late) - int64(early)) / (blocks * 7 / 8); early == 0 || late == 0 || grew > 4 {
		t.Fatalf("%d bytes more for each block that was compared (%d KiB, then %d KiB)", grew, early>>10, late>>10)
	}
	if n := len(seen.disks[0].h) * seenLen; n > 8*blocks {
		t.Fatalf("%d bytes to remember %d blocks", n, blocks)
	}
}
