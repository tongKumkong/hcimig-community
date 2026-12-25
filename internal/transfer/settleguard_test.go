package transfer

import (
	"bytes"
	"errors"
	"math/rand"
	"strings"
	"sync"
	"testing"
	"time"
)

// atStep does something before each step is taken (n: the first is 1).
type atStep struct {
	*busyMachine
	f func(n int)
	n int
}

func (s *atStep) Step(first bool) (time.Time, []StepAreas, error) {
	s.n++
	s.f(s.n)
	return s.busyMachine.Step(first)
}

// What is read between two places that lie near each other goes to the new VM
// as well, so the round is judged by it too: a program that writes there while
// it is read, after a write elsewhere, makes it no moment.
func TestPlaceBetweenTwoReadPlacesIsJudged(t *testing.T) {
	m := newBusyMachine(4 << 20)
	tg, r := m.targets()
	disks := m.opened()
	s := &atStep{busyMachine: m, f: func(n int) {
		if n == 1 {
			m.write(0, 10, 0)
			m.write(0, 12, 0)
		}
	}}
	var once sync.Once
	m.disks[0].fail = func(off, n int64) error {
		if s.n == 1 && off <= 11*busySlot && off+n > 11*busySlot {
			once.Do(func() {
				m.write(0, 200, 0) // this round does not read it ...
				m.write(0, 11, 0)  // ... and does read this one, which came later
			})
		}
		return nil
	}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: s, RefuseMixed: true})
	if err != nil || !res.Moment.Exact || res.Moment.Rounds < 2 {
		t.Fatalf("%v, %+v", err, res.Moment)
	}
	if bad := m.torn(tg); bad != "" {
		t.Fatal(bad)
	}
}

// A place that is in memory and was written again is read anew when a round is
// too much for the memory: what was kept of it does not go over that.
func TestKeptPlaceThatWasWrittenAgain(t *testing.T) {
	m := newBusyMachine(4 << 20)
	m.room = 64 << 10
	tg, r := m.targets()
	disks := m.opened()
	s := &atStep{busyMachine: m, f: func(n int) {
		switch n {
		case 1:
			m.write(0, 10, 0)
			m.write(0, 90, 0) // stays as it is, and is only in memory
		case 2:
			m.write(0, 10, 0)
			for i := 0; i < 60; i++ {
				m.write(0, 200+8*i, 0)
			}
		}
	}}
	res, err := memPass(t, r, disks, SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: s, RefuseMixed: true})
	if err != nil || !res.Moment.Exact {
		t.Fatalf("%v, %+v", err, res.Moment)
	}
	if !bytes.Equal(tg[0].data, m.disks[0].data) {
		t.Fatalf("the copy differs: %s", m.torn(tg))
	}
}

// A place that fails only when it is read again counts like one that the first
// pass over the disk could not read: no cutover on zeros unless it was chosen.
func TestPlaceUnreadableInTheRounds(t *testing.T) {
	for _, accept := range []bool{false, true} {
		m := newBusyMachine(4 << 20)
		_, r := m.targets()
		disks := m.opened()
		s := &atStep{busyMachine: m, f: func(n int) {
			if n == 1 {
				m.write(0, 10, 0)
			}
		}}
		m.disks[0].fail = func(off, n int64) error {
			if s.n > 0 && off <= 10*busySlot && off+n > 10*busySlot {
				return errors.New("input/output error")
			}
			return nil
		}
		res, err := memPass(t, r, disks, SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: s, RefuseMixed: true, AcceptUnreadable: accept})
		if IsUnreadable(err) == accept || accept && err != nil {
			t.Fatalf("accepted %v: %v", accept, err)
		}
		if res.Disks[0].ReadErrors != 1 || !accept && !strings.Contains(err.Error(), "disk 0 at 40960") {
			t.Fatalf("accepted %v: %d place(s) counted, %v", accept, res.Disks[0].ReadErrors, err)
		}
	}
}

// A disk that ends with less than 4 KiB: its last piece is read again too.
func TestRoundsReachTheEndOfAnOddDisk(t *testing.T) {
	const size = 1<<20 + 1536
	for _, room := range []int64{8 << 20, 1} { // kept in memory, and sent at once
		m := newBusyMachine(size)
		m.room = room
		tg, r := m.targets()
		disks := m.opened()
		s := &atStep{busyMachine: m, f: func(n int) {
			if n == 1 {
				m.write(0, size/busySlot, 0)
			}
		}}
		if _, err := memPass(t, r, disks, SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: s, RefuseMixed: true}); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(tg[0].data, m.disks[0].data) {
			t.Fatalf("room %d: the last bytes are not there", room)
		}
	}
}

// cachedDisk is a disk of the new VM behind the system's cache: a page whose
// writing out fails is told by one Sync, counts as clean from then on and reads
// as what was written, while the disk keeps what it held.
type cachedDisk struct {
	mu          sync.Mutex
	mem, stable []byte
	dirty, fail map[int64]bool
}

func (d *cachedDisk) Name() string { return "/dev/vda" }
func (d *cachedDisk) Size() int64  { return int64(len(d.mem)) }
func (d *cachedDisk) ReadAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return copy(p, d.mem[off:]), nil
}
func (d *cachedDisk) WriteAt(p []byte, off int64) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	copy(d.mem[off:], p)
	for g := off / busySlot; g*busySlot < off+int64(len(p)); g++ {
		d.dirty[g] = true
	}
	return len(p), nil
}
func (d *cachedDisk) Zero(off, n int64) error { _, err := d.WriteAt(make([]byte, n), off); return err }
func (d *cachedDisk) Sync() (err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for g := range d.dirty {
		if d.fail[g] {
			delete(d.fail, g)
			err = errors.New("input/output error")
		} else {
			copy(d.stable[g*busySlot:(g+1)*busySlot], d.mem[g*busySlot:])
		}
		delete(d.dirty, g)
	}
	return err
}
func (d *cachedDisk) DropCache() error {
	if err := d.Sync(); err != nil {
		return &FlushError{Err: err}
	}
	return errors.New("operation not permitted")
}

// A piece of a block that the last rounds sent and the new VM's storage lost:
// the next copy does not take the cache's word that it is there.
func TestLostPieceOfABlockIsSentAgain(t *testing.T) {
	const size = 4 << 20
	m := newBusyMachine(size)
	rand.New(rand.NewSource(3)).Read(m.disks[0].data)
	tg := &cachedDisk{mem: make([]byte, size), stable: make([]byte, size), dirty: map[int64]bool{}, fail: map[int64]bool{}}
	r := &Receiver{Disks: []TargetDisk{tg}}
	disks := m.opened()
	s := &atStep{busyMachine: m, f: func(n int) {
		if n == 1 {
			m.write(0, 100, 0)
			tg.mu.Lock()
			tg.fail[100] = true
			tg.mu.Unlock()
		}
	}}
	o := SendOptions{BlockSize: 64 << 10, Workers: 2, Final: true, Settle: s, RefuseMixed: true}
	if _, err := memPass(t, r, disks, o); err == nil {
		t.Fatal("a copy whose last flush failed ended well")
	}
	o.Settle = m
	if _, err := memPass(t, r, m.opened(), o); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(tg.stable, m.disks[0].data) {
		t.Fatal("the next copy ended well, and the disk still lacks the piece")
	}
}
