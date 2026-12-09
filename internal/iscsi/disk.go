package iscsi

import (
	"context"
	"fmt"
	"io"
	"sync"
)

// Size is the size of the LUN in bytes.
func (d *Disk) Size() int64 { return d.size }

// BlockSize is the logical block size of the LUN in bytes.
func (d *Disk) BlockSize() int { return d.bs }

// LUN is the logical unit number the disk was opened with.
func (d *Disk) LUN() uint64 { return d.lun }

// ReadAt implements io.ReaderAt. Any offset and length work: unaligned
// edges are read as whole blocks and trimmed. A read that reaches past the
// end returns the bytes up to the end and io.EOF. It is safe to call from
// many goroutines at once.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	return d.ReadAtContext(context.Background(), p, off)
}

// ReadAtContext is ReadAt with a context that can cancel the read.
func (d *Disk) ReadAtContext(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("iscsi: read at negative offset %d", off)
	}
	if off >= d.size {
		return 0, io.EOF
	}
	want, eof := int64(len(p)), false
	if want > d.size-off {
		want, eof = d.size-off, true
	}
	if want == 0 {
		return 0, nil
	}
	end := off + want
	bs := int64(d.bs)
	chunk := int64(d.s.chunkBytes()) / bs
	if chunk < 1 {
		chunk = 1
	}
	type piece struct{ lba, blocks int64 }
	var pieces []piece
	lastBlock := (end + bs - 1) / bs // exclusive
	for lba := off / bs; lba < lastBlock; {
		n := chunk
		if lastBlock-lba < n {
			n = lastBlock - lba
		}
		pieces = append(pieces, piece{lba, n})
		lba += n
	}

	errs := make([]error, len(pieces))
	read := func(ctx context.Context, i int) {
		pc := pieces[i]
		start, stop := pc.lba*bs, (pc.lba+pc.blocks)*bs
		cdb := cdbRead16(uint64(pc.lba), uint32(pc.blocks))
		if start >= off && stop <= end {
			_, errs[i] = d.s.command(ctx, d.lun, cdb, p[start-off:stop-off], false)
			return
		}
		tmp := make([]byte, stop-start)
		if _, err := d.s.command(ctx, d.lun, cdb, tmp, false); err != nil {
			errs[i] = err
			return
		}
		lo, hi := start, stop
		if lo < off {
			lo = off
		}
		if hi > end {
			hi = end
		}
		copy(p[lo-off:hi-off], tmp[lo-start:hi-start])
	}

	var first error
	if len(pieces) == 1 {
		read(ctx, 0)
		first = errs[0]
	} else {
		// Large reads go out as several commands in parallel; the session
		// limits how many are in flight in total.
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var (
			mu   sync.Mutex
			next int
			wg   sync.WaitGroup
		)
		workers := d.s.cfg.QueueDepth
		if workers > len(pieces) {
			workers = len(pieces)
		}
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					mu.Lock()
					i := next
					next++
					stop := first != nil
					mu.Unlock()
					if i >= len(pieces) || stop {
						return
					}
					read(ctx, i)
					if errs[i] != nil {
						mu.Lock()
						if first == nil {
							first = errs[i]
						}
						mu.Unlock()
						cancel()
					}
				}
			}()
		}
		wg.Wait()
	}
	if first != nil {
		// Pieces run in parallel, so no prefix of p is known to be good.
		return 0, first
	}
	if eof {
		return int(want), io.EOF
	}
	return int(want), nil
}
