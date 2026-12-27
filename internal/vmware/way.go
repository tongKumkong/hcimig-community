package vmware

// The two ways to the bytes of a disk that /folder serves (a powered-off VM's
// on every version, a running VM's on ESXi 6.x):
//
//   - /folder on the server signed in to. With vCenter that is vCenter
//     itself: it fetches the data from the host and passes it on, for all
//     copies of a site. The lab: 9 MB/s for one request, 83 to 109 for
//     sixteen, and vCenter dropped connections under those sixteen.
//   - The NFC service of the host the VM is on (nfcread.go): straight from
//     there, when this machine reaches its port 902.
//
// Which is faster depends on the network and the storage, so it is measured,
// once for a host in this process, where a copy begins to read a whole disk:
// a few seconds of the one and then of the other. NFC is taken when it is at
// least as fast and gives the same bytes. The later copies of the VM and the
// final one use what was found and measure nothing.

import (
	"bytes"
	"sync"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

var (
	wayMin  = int64(1 << 30)  // a smaller disk is read before it was worth measuring
	wayTime = 3 * time.Second // no area is begun later than this
)

const (
	wayAreas  = 8 // areas read each way, of raSize bytes
	wayAtOnce = raAheadMin + 1
)

// overNFC: a disk on this host that /folder serves too is read over NFC,
// because that was found faster, or because the VM was read that way while it
// ran (/folder refused it) and is off now.
func (c *Client) overNFC(host string) bool {
	if v, known := c.ways.Load(host); known {
		return v.(bool)
	}
	return c.nfcFirst()
}

// wayRun is what one way delivered.
type wayRun struct {
	got       map[int64][]byte // the areas
	all, data int64            // bytes read, and those of areas that hold data
	took      time.Duration
	err       error
}

// readFor reads the areas at offs, as many at once as a copy begins with.
func readFor(read func(int64, []byte) error, offs []int64, size int64) wayRun {
	r := wayRun{got: map[int64][]byte{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < wayAtOnce; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if r.err != nil || len(offs) == 0 || time.Since(start) > wayTime {
					mu.Unlock()
					return
				}
				off := offs[0]
				offs = offs[1:]
				mu.Unlock()
				n := raSize
				if off+n > size {
					n = size - off
				}
				buf := make([]byte, n)
				err := read(off, buf)
				mu.Lock()
				if err != nil {
					r.err = err
				} else {
					r.all += n
					r.got[off] = buf
					if !transfer.IsZero(buf) {
						r.data += n
					}
				}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	r.took = time.Since(start)
	return r
}

// chooseWay is called before a copy reads the whole of this disk.
func (d *Disk) chooseWay() {
	s, c := d.s, d.c
	if !readAhead || s == nil || s.final || d.size < wayMin || d.nfc.Load() != nil {
		return
	}
	host := s.info.Host
	faster, known := c.ways.Load(host)
	if known && !faster.(bool) {
		return
	}
	// Two sets of areas, spread over the disk by turns: what one way has
	// just read the host or its storage may still hold in memory for the
	// other.
	var one, two []int64
	for i := int64(0); i < 2*wayAreas; i++ {
		off := d.size / (2 * wayAreas) * i
		off -= off % raSize
		if i%2 == 0 {
			one = append(one, off)
		} else {
			two = append(two, off)
		}
	}
	if known {
		one = one[:wayAtOnce] // for the bytes alone
	}
	folder := func(off int64, buf []byte) error { return c.getRange(d.url, off, buf, d.size, s.done) }
	n := s.nfc.disk(d.dev.FileName)
	no := func(format string, args ...interface{}) {
		n.later()
		if !stopped(s.done) {
			c.ways.Store(host, false)
			c.logf("vmware: "+format, args...)
		}
	}
	// The session is opened before the clock runs.
	if err := n.read(0, make([]byte, nfcSector)); err != nil {
		no("disks on %s are read through %s: over NFC it does not work from here: %v", host, c.host(), err)
		return
	}
	a := readFor(folder, one, d.size)
	if a.err != nil || a.data == 0 && !known {
		n.later() // nothing to compare with: read as before
		return
	}
	var b wayRun
	ra, rb := 0.0, 0.0
	if !known {
		if b = readFor(n.read, two, d.size); b.err == nil {
			if b.data == 0 {
				n.later()
				return
			}
			// NFC leaves zeros out: only areas that hold data count for it.
			ra, rb = float64(a.all)/a.took.Seconds(), float64(b.data)/b.took.Seconds()
			if rb < ra {
				no("disks on %s are read through %s: %s MB/s, over NFC %s", host, c.host(), trace.Num(ra/1e6, 0), trace.Num(rb/1e6, 0))
				return
			}
		}
	}
	if b.err == nil {
		same := make([]int64, 0, len(a.got))
		for off := range a.got {
			same = append(same, off)
		}
		b = readFor(n.read, same, d.size)
		for off, got := range b.got {
			if !bytes.Equal(got, a.got[off]) {
				no("disks on %s are read through %s: NFC gave OTHER BYTES for %s at %d", host, c.host(), d.dev.FileName, off)
				return
			}
		}
	}
	if b.err != nil {
		no("disks on %s are read through %s: over NFC it does not work from here: %v", host, c.host(), b.err)
		return
	}
	if !known {
		c.ways.Store(host, true)
		c.logf("vmware: disks on %s are read over NFC from now on (%s): %s MB/s, through %s %s, with the same bytes", host, n.at(), trace.Num(rb/1e6, 0), c.host(), trace.Num(ra/1e6, 0))
	}
	d.nfc.Store(n)
}
