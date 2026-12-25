package vhdx

// The data of a disk file is read past the system's file cache, several reads
// at once.
//
// The host's memory belongs to its VMs and to its own work: a disk of some TiB
// that goes through the file cache pushes out what is kept there, and hosts get
// slow of it. And Go reads at an offset under a lock on Windows, so of eight
// workers that share one handle seven stand in line: one read of 1 MiB at a
// time, 93 MB/s on storage that answers in 10 ms, however much it could give.
//
// So there is one handle past the cache for each read at once. Such a read has
// rules: its offset, its length and the address of its buffer are multiples of
// the device's sector (4096 does for every device). What does not fit is read a
// little wider into a buffer of its own. The file's tables and other small
// pieces take the ordinary handle and the cache as before, and so does whatever
// the system refuses: the ordinary handle has the last word.

import (
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

const (
	directAlign   = 4096
	directMin     = 64 << 10 // smaller reads go through the cache
	directRefusal = 3        // so many reads that only the ordinary way could do: no more tries
)

// directHandles is the system's side of it (open_windows.go).
type directHandles interface {
	// read reads past the cache in one call; several run at once. Offset,
	// length and address are multiples of directAlign. A short count without
	// an error is the end of the file.
	read(p []byte, off int64) (int, error)
	// probe is one small read of the same kind on a handle of its own, and
	// the time it took.
	probe(p []byte, off int64) (time.Duration, error)
	close()
}

// directFile is a File with such handles beside the ordinary one.
type directFile struct {
	File
	h       directHandles
	refused int32
	wide    sync.Pool // *[]byte for reads that do not fit
	small   []byte    // for ProbeRead, which one goroutine calls
}

func (d *directFile) ReadAt(p []byte, off int64) (int, error) {
	if len(p) < directMin || off < 0 || atomic.LoadInt32(&d.refused) >= directRefusal {
		return d.File.ReadAt(p, off)
	}
	lo, end := off&^(directAlign-1), off+int64(len(p))
	hi := (end + directAlign - 1) &^ (directAlign - 1)
	n, err := 0, error(nil)
	if lo == off && hi == end && uintptr(unsafe.Pointer(&p[0]))%directAlign == 0 {
		n, err = d.h.read(p, off)
	} else {
		b := d.wideBuf(int(hi - lo))
		n, err = d.h.read(*b, lo)
		if n -= int(off - lo); n < 0 {
			n = 0
		}
		if n > len(p) {
			n = len(p)
		}
		copy(p[:n], (*b)[off-lo:])
		d.wide.Put(b)
	}
	if n == len(p) {
		return n, nil
	}
	if err != nil && err != io.EOF {
		n = 0
	}
	// The end of the file, or a read that the system did not do.
	m, ferr := d.File.ReadAt(p[n:], off+int64(n))
	if err != nil && err != io.EOF && m > 0 {
		atomic.AddInt32(&d.refused, 1)
	}
	return n + m, ferr
}

func (d *directFile) wideBuf(n int) *[]byte {
	if b, _ := d.wide.Get().(*[]byte); b != nil && cap(*b) >= n {
		*b = (*b)[:n]
		return b
	}
	b := transfer.AlignedBuf(n)
	return &b
}

func (d *directFile) Close() error {
	d.h.close()
	return d.File.Close()
}

// errNoProbe: this system, or this file, has no read past the cache.
var errNoProbe = errors.New("vhdx: no read past the file cache here")

// ProbeRead reads 4 KiB of the chain's oldest file, where most of the data
// lies, past every cache, and says how long that took: what a VM on the same
// storage waits for one small read right now. off picks the place. One
// goroutine calls it at a time.
func (d *Disk) ProbeRead(off int64) (time.Duration, error) {
	if len(d.files) == 0 {
		return 0, errNoProbe
	}
	f, ok := d.files[len(d.files)-1].(*directFile)
	if !ok {
		return 0, errNoProbe
	}
	size, err := f.Size()
	if err != nil {
		return 0, err
	}
	if size < directAlign || off < 0 {
		return 0, errNoProbe
	}
	if f.small == nil {
		f.small = transfer.AlignedBuf(directAlign)
	}
	return f.h.probe(f.small, off%(size-directAlign+1)&^(directAlign-1))
}
