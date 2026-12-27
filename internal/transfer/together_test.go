package transfer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Everything the engine does to copy less, together. The other tests of this
// package switch one thing on: disks called empty, a record of writes, a copy
// that broke off, a write-back that failed, reading back, places that cannot
// be read, the rounds at the end of a final copy. Here random jobs have all of
// them at once, against an exact model of the source and of the new VM's
// storage behind its cache. After every copy that says it went well, the
// storage holds the source as it was at the moment the copy names.

const (
	togPage = 4 << 10
	togBS   = 64 << 10
)

var errStorage = errors.New("input/output error")

// togDisk is a disk of the new VM: a write reaches the system's cache, page
// by page, and the storage at the next Sync or before.
type togDisk struct {
	mu     sync.Mutex
	name   string
	stable []byte
	cache  map[int64][]byte
	dirty  map[int64]bool
	fail   map[int64]bool // the next write-back of the page fails
	sick   map[int64]bool // the page cannot be read until it was written
	owed   error          // a write-back that failed: the next Sync says so
	refuse int            // > 0: so many more writes, then one is refused
	slow   time.Duration
	synced func() // called by Sync
	rint   func(int64) int64
}

func (d *togDisk) Name() string { return d.name }
func (d *togDisk) Size() int64  { return int64(len(d.stable)) }

// pages calls f for the parts of [off, off+n), one in each page.
func pages(off, n int64, f func(page, from, to int64)) {
	inBlocks([]Extent{{off, n}}, togPage, func(o, k int64) { f(o/togPage, o, o+k) })
}

func (d *togDisk) end(page int64) int64 {
	if e := (page + 1) * togPage; e < d.Size() {
		return e
	}
	return d.Size()
}

func (d *togDisk) load(page int64) ([]byte, error) {
	if p := d.cache[page]; p != nil {
		return p, nil
	}
	if d.sick[page] {
		return nil, errStorage
	}
	d.cache[page] = append([]byte(nil), d.stable[page*togPage:d.end(page)]...)
	return d.cache[page], nil
}

func (d *togDisk) ReadAt(p []byte, off int64) (n int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	pages(off, int64(len(p)), func(page, from, to int64) {
		if err != nil {
			return
		}
		var c []byte
		if c, err = d.load(page); err == nil {
			n += copy(p[from-off:to-off], c[from-page*togPage:])
		}
	})
	return n, err
}

func (d *togDisk) refused() bool {
	if d.refuse > 0 {
		d.refuse--
		return d.refuse == 0
	}
	return false
}

func (d *togDisk) WriteAt(p []byte, off int64) (n int, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused() {
		return 0, errStorage
	}
	pages(off, int64(len(p)), func(page, from, to int64) {
		c := make([]byte, d.end(page)-page*togPage)
		if to-from < int64(len(c)) && err == nil {
			var was []byte
			if was, err = d.load(page); err == nil {
				copy(c, was)
			}
		}
		if err == nil {
			n += copy(c[from-page*togPage:], p[from-off:to-off])
			d.cache[page], d.dirty[page] = c, true
		}
	})
	if d.rint(8) == 0 { // the system writes some of it back by itself
		for page := range d.dirty {
			d.back(page)
			if d.rint(4) == 0 {
				break
			}
		}
	}
	return n, err
}

// back writes a page to the storage.
func (d *togDisk) back(page int64) {
	delete(d.dirty, page)
	if d.fail[page] {
		delete(d.fail, page)
		d.owed = errStorage
		return
	}
	copy(d.stable[page*togPage:], d.cache[page])
	delete(d.sick, page)
}

// Zero of whole pages goes to the storage at once.
func (d *togDisk) Zero(off, n int64) (err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.refused() {
		return errStorage
	}
	pages(off, n, func(page, from, to int64) {
		if to-from == d.end(page)-page*togPage {
			copy(d.stable[from:to], zeroBlock)
			delete(d.cache, page)
			delete(d.dirty, page)
			delete(d.sick, page)
			return
		}
		var was []byte
		if was, err = d.load(page); err == nil {
			c := append([]byte(nil), was...)
			copy(c[from-page*togPage:to-page*togPage], zeroBlock)
			d.cache[page], d.dirty[page] = c, true
		}
	})
	return err
}

func (d *togDisk) Sync() error {
	d.synced()
	time.Sleep(time.Duration(d.rint(4)) * d.slow)
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sync()
}

func (d *togDisk) sync() error {
	for page := range d.dirty {
		d.back(page)
	}
	err := d.owed
	d.owed = nil
	return err
}

func (d *togDisk) DropCache() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.sync(); err != nil {
		return &FlushError{err}
	}
	d.cache = map[int64][]byte{}
	return nil
}

// powerCut: what was only in the cache is gone.
func (d *togDisk) powerCut() {
	d.mu.Lock()
	d.cache, d.dirty, d.owed = map[int64][]byte{}, map[int64]bool{}, nil
	d.mu.Unlock()
}

func (d *togDisk) stored() []byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]byte(nil), d.stable...)
}

// togMachine is the source: it runs, its programs write while it is read, and
// its record of writes is right.
type togMachine struct {
	mu     sync.Mutex
	data   [][]byte
	bad    []map[int64]bool // pages that cannot be read
	writes []togWrite
	run    int        // the record was started anew so many times
	left   int        // how often the programs write in this copy
	hot    [][2]int64 // places they come back to
	paused bool
	rint   func(int64) int64

	// one copy
	off     bool // the machine is powered off
	cut     int  // number of writes before the copy opened it
	at      int
	steps   []togStep
	room    int64
	wait    int
	pause   bool
	stop    bool // services are to be stopped for it
	stopped bool // they are, and wrote something at their end ...
	ended   int  // ... which these writes hold
	reads   int
	breakAt int // the connection breaks at this read ...
	breakIn int // ... or at this step of the last rounds ...
	syncs   int
	breakUp int // ... or when the new VM flushes a disk for this time
	cutConn func()
	losing  bool // the record fails in the rounds

	liar  int              // the disk whose record leaves out writes; -1: every record is right
	lied  bool             // it did, and not all was compared since
	stale []map[int64]bool // the pages it did not name, until a copy has compared the whole disk

	slow []time.Duration // what a read of each disk takes
}

type togWrite struct {
	disk   int
	off    int64
	was    []byte
	hidden bool // the record does not name it
}

type togStep struct {
	at time.Time
	n  int
}

type togView struct {
	m    *togMachine
	disk int
}

// togOwn is a disk that the copying program reads itself (SharedDisk): the
// disks of a final copy are open side by side then.
type togOwn struct{ *togView }

// togPort is one that a platform hands out: several are read at once where that pays.
type togPort struct{ *togView }

func (togPort) SharedStorage() {}
func (togPort) ComesAs(int)    {}
func (togPort) Rests(bool)     {}

func (v togPort) Ready(ask bool) (now, soon bool) { return portView{rint: v.m.rint}.Ready(ask) }

func (v togOwn) ProbeRead(int64) (time.Duration, error) { return 100 * time.Microsecond, nil }
func (v togOwn) DiskLoad() (DiskLoad, bool)             { return DiskLoad{}, false }

func (m *togMachine) write(disk int, off int64, p []byte) {
	d := m.data[disk]
	if off+int64(len(p)) > int64(len(d)) {
		p = p[:int64(len(d))-off]
	}
	m.writes = append(m.writes, togWrite{disk: disk, off: off, was: append([]byte(nil), d[off:off+int64(len(p))]...)})
	copy(d[off:], p)
}

// some writes something somewhere. m.mu held.
func (m *togMachine) some() {
	disk := int(m.rint(int64(len(m.data))))
	n := int64(len(m.data[disk]))
	off := m.rint(n)
	switch m.rint(4) {
	case 0: // where a check block is
		c := checkBlocks((n + togBS - 1) / togBS)
		off = c[m.rint(int64(len(c)))]*togBS + m.rint(togBS)
	case 1:
		h := m.hot[m.rint(int64(len(m.hot)))]
		disk, off = int(h[0]), h[1]
	}
	if n = int64(len(m.data[disk])); off >= n {
		off = n - 1
	}
	p := make([]byte, 512*(1+m.rint(20)))
	if m.rint(4) > 0 {
		for i := 0; i < len(p); i += 8 {
			p[i] = byte(1 + m.rint(255))
		}
	}
	m.write(disk, off&^511, p)
}

func (m *togMachine) programs() {
	if m.off || m.paused || m.left == 0 || m.rint(6) > 0 {
		return
	}
	m.left--
	m.some()
}

// state is a disk as it was after so many writes.
func (m *togMachine) state(disk, n int) []byte {
	d := append([]byte(nil), m.data[disk]...)
	for i := len(m.writes) - 1; i >= n; i-- {
		if w := m.writes[i]; w.disk == disk {
			copy(d[w.off:], w.was)
		}
	}
	return d
}

// hide: the record does not name the writes from this one on, some of them.
func (m *togMachine) hide(from int) {
	for i := from; i < len(m.writes); i++ {
		if w := &m.writes[i]; w.disk == m.liar && m.rint(3) == 0 {
			w.hidden, m.lied = true, true
			pages(w.off, int64(len(w.was)), func(page, _, _ int64) { m.stale[w.disk][page] = true })
		}
	}
}

// named is what the record says of these writes.
func (m *togMachine) named(disk, from, to int) (out []Extent) {
	for _, w := range m.writes[from:to] {
		if w.disk == disk && !w.hidden {
			out = append(out, Extent{w.off, int64(len(w.was))})
		}
	}
	return out
}

func (m *togMachine) written(disk, from, to int) (out []Extent) {
	for _, w := range m.writes[from:to] {
		if w.disk == disk {
			out = append(out, Extent{w.off, int64(len(w.was))})
		}
	}
	return out
}

func (v *togView) Info() inventory.Disk {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return inventory.Disk{Index: v.disk, Name: fmt.Sprintf("sd%c", 'a'+v.disk), Size: int64(len(v.m.data[v.disk])), SectorSize: 512}
}

func (v *togView) ReadsLive() bool       { return !v.m.off }
func (v *togView) ReadErrorsFatal() bool { return false }
func (v *togView) StateToken() string {
	if !v.m.off {
		return ""
	}
	return fmt.Sprintf("state/%d", v.m.cut)
}
func (v *togView) ChangeToken() string { return fmt.Sprintf("cut/%d/%d", v.m.run, v.m.cut) }

func (v *togView) ReadAt(p []byte, off int64) (int, error) {
	m := v.m
	time.Sleep(m.slow[v.disk])
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(p) > togPage {
		if m.reads++; m.reads == m.breakAt {
			m.cutConn()
		}
	}
	m.programs()
	bad := false
	pages(off, int64(len(p)), func(page, from, to int64) { bad = bad || m.bad[v.disk][page] })
	if bad {
		return 0, errMedium
	}
	d := m.data[v.disk]
	half := len(p) / 2 &^ (togPage - 1)
	n := copy(p[:half], d[off:])
	m.programs() // a read of several pages does not show one moment
	return n + copy(p[half:], d[off+int64(half):]), nil
}

func (v *togView) since(token string, to int) ([]Extent, error) {
	var run, from int
	if _, err := fmt.Sscanf(token, "cut/%d/%d", &run, &from); err != nil || run != v.m.run {
		return nil, errors.New("the record was started anew since")
	}
	return v.m.named(v.disk, from, to), nil
}

func (v *togView) ChangedSince(token string) ([]Extent, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return v.since(token, v.m.cut)
}

func (v *togView) WrittenSinceCut() ([]Extent, error) {
	v.m.mu.Lock()
	defer v.m.mu.Unlock()
	return v.since(v.ChangeToken(), len(v.m.writes))
}

// The Settler.
func (m *togMachine) Flush(time.Duration) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.programs()
	return m.rint(3) > 0
}
func (m *togMachine) WillStop() bool    { m.mu.Lock(); defer m.mu.Unlock(); return m.stop && !m.stopped }
func (m *togMachine) Stopped() bool     { m.mu.Lock(); defer m.mu.Unlock(); return m.stopped }
func (m *togMachine) FlushDisks() error { m.mu.Lock(); defer m.mu.Unlock(); m.programs(); return nil }
func (m *togMachine) Stop() error {
	for i := m.rint(6); i >= 0; i-- {
		m.mu.Lock()
		m.some()
		m.mu.Unlock()
	}
	m.mu.Lock()
	m.stopped, m.ended = true, len(m.writes)
	m.mu.Unlock()
	return nil
}
func (m *togMachine) Still() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.writes) == m.cut
}
func (m *togMachine) Room() int64 { return m.room }
func (m *togMachine) Wait(time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.programs()
	m.wait--
	return m.wait >= 0, nil
}
func (m *togMachine) WillPause() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.pause && !m.paused }
func (m *togMachine) Pause() error    { m.mu.Lock(); m.paused = true; m.mu.Unlock(); return nil }
func (m *togMachine) Resume(bool)     { m.mu.Lock(); m.paused, m.pause = false, false; m.mu.Unlock() }
func (m *togMachine) Step(first bool) (time.Time, []StepAreas, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.steps)+1 == m.breakIn {
		m.cutConn()
	}
	if m.losing && m.rint(3) == 0 {
		m.run++
		return time.Time{}, nil, errors.New("the tracker stopped")
	}
	m.programs()
	if first {
		m.at = m.cut
	}
	out := make([]StepAreas, len(m.data))
	for i := range out {
		out[i].Written = m.written(i, m.at, len(m.writes))
		out[i].Begun = append([]Extent(nil), out[i].Written...)
	}
	m.at = len(m.writes)
	m.steps = append(m.steps, togStep{time.Now(), m.at})
	return m.steps[len(m.steps)-1].at, out, nil
}

// togWorld is one job.
type togWorld struct {
	t    *testing.T
	m    *togMachine
	r    *Receiver
	tgt  []*togDisk
	bs   int
	memo *PassMemo
	old  *Unfinished
	did  []string
	rint func(int64) int64
	// short: nothing happened since the last good copy that a whole compare
	// would be needed for.
	short   bool
	dirtied bool     // the adaptation wrote to the disks
	adapted [][]byte // the storage when the adaptation began
	inFinal func()   // called by it
	badEnd  bool     // it fails
	own     bool     // togOwn
	port    bool     // togPort
	begun   []int    // the disks in the order in which the last try began to copy them
}

func (w *togWorld) say(f string, a ...interface{}) { w.did = append(w.did, fmt.Sprintf(f, a...)) }
func (w *togWorld) fatal(f string, a ...interface{}) {
	w.t.Helper()
	w.t.Fatalf("%s\n  %s", fmt.Sprintf(f, a...), strings.Join(w.did, "\n  "))
}

func newTogWorld(t *testing.T, seed int64) *togWorld {
	var mu sync.Mutex
	rnd := rand.New(rand.NewSource(seed))
	w := &togWorld{t: t, bs: togBS, rint: func(n int64) int64 { mu.Lock(); defer mu.Unlock(); return rnd.Int63n(n) }}
	w.m = &togMachine{rint: w.rint, liar: -1}
	sizes := []int64{270 + w.rint(40), 3 + w.rint(40)}
	w.own, w.port = w.rint(3) > 0, w.rint(2) == 0
	if w.own || w.port {
		for k := w.rint(5); k > 0; k-- { // up to more than are open at once
			sizes = append(sizes, []int64{1 + w.rint(20), 262 + w.rint(80)}[w.rint(2)])
		}
	}
	if w.rint(4) == 0 {
		w.m.liar = int(w.rint(int64(len(sizes))))
	}
	for i, n := range sizes {
		size := n*togBS - w.rint(16)*512*w.rint(2)
		data := make([]byte, size)
		for b := int64(0); b < n; b++ {
			if w.rint(2) == 0 { // half of it is empty
				k := b * togBS
				rnd.Read(data[k:min64(k+togBS, size)])
			}
		}
		w.m.slow = append(w.m.slow, []time.Duration{0, 50 * time.Microsecond, 200 * time.Microsecond, 400 * time.Microsecond}[w.rint(4)])
		w.m.data, w.m.bad, w.m.stale = append(w.m.data, data), append(w.m.bad, map[int64]bool{}), append(w.m.stale, map[int64]bool{})
		d := &togDisk{name: fmt.Sprintf("/dev/vd%c", 'a'+i), slow: time.Duration(w.rint(2)) * time.Millisecond, stable: make([]byte, n*togBS+togBS*30), rint: w.rint,
			cache: map[int64][]byte{}, dirty: map[int64]bool{}, fail: map[int64]bool{}, sick: map[int64]bool{}}
		for k := w.rint(12); k > 0; k-- { // what the platform left there
			copy(d.stable[w.rint(size-8):], "leftover")
		}
		d.synced = func() {
			w.m.mu.Lock()
			if w.m.syncs++; w.m.syncs == w.m.breakUp {
				w.m.cutConn()
			}
			w.m.mu.Unlock()
		}
		w.tgt = append(w.tgt, d)
	}
	for i := 0; i < 4; i++ {
		disk := w.rint(int64(len(sizes)))
		w.m.hot = append(w.m.hot, [2]int64{disk, w.rint(int64(len(w.m.data[disk])))})
	}
	w.start(w.rint(3) > 0)
	return w
}

func min64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}

// start: the receiving program starts (again).
func (w *togWorld) start(newDisks bool) {
	if w.r != nil {
		w.r.session.Lock()
		w.r.dropTables() // its background reading ends
		w.r.session.Unlock()
	}
	w.r = &Receiver{Workers: 1 + int(w.rint(4)), older: w.rint(6) == 0, whole: w.rint(5) == 0}
	for _, d := range w.tgt {
		w.r.Disks = append(w.r.Disks, d)
	}
	w.r.blank.on = w.rint(2) == 0 // stepped by hand
	w.r.blank.back.on = true
	w.r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		w.adapted = nil
		for _, d := range w.tgt {
			w.adapted = append(w.adapted, d.stored())
		}
		for i := 0; i < 5; i++ {
			d := w.tgt[w.rint(int64(len(w.tgt)))]
			d.WriteAt([]byte("adapted "), w.rint(d.Size()-8))
		}
		w.dirtied = true
		if w.inFinal != nil {
			w.inFinal()
		}
		if w.badEnd {
			return "", errors.New("the adaptation failed")
		}
		return "adapted", nil
	}
	if newDisks {
		w.r.NewDisks()
	}
}

// send is one try of a copy.
func (w *togWorld) send(o SendOptions, final bool) (*SendResult, error) {
	snd, rcv, err := pair(w.t, "secret", "secret")
	if err != nil {
		w.t.Fatal(err)
	}
	m := w.m
	m.mu.Lock()
	if !o.SourceReleased { // that one only fetches the answer: the moment is of the try before it
		m.steps = nil
	}
	m.reads, m.breakAt, m.breakIn, m.cutConn, m.at, m.paused = 0, 0, 0, func() { snd.Close() }, 0, false
	m.syncs, m.breakUp = 0, 0
	how := "to the end"
	switch w.rint(9) {
	case 0, 1:
		m.breakAt = 1 + int(w.rint(400))
		how = fmt.Sprintf("breaks at read %d", m.breakAt)
	case 2:
		if final {
			m.breakIn = 1 + int(w.rint(4))
			how = fmt.Sprintf("breaks at step %d", m.breakIn)
		}
	case 3:
		m.breakUp = 1 + int(w.rint(int64(len(m.data))+2))
		how = fmt.Sprintf("breaks at flush %d", m.breakUp)
	}
	m.mu.Unlock()
	w.inFinal = nil
	if final && w.rint(8) == 0 {
		w.inFinal, how = func() { snd.Close() }, how+", and during the adaptation"
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); w.r.Serve(rcv) }()
	var disks []SourceDisk
	for i := range m.data {
		switch v := (&togView{m, i}); {
		case w.own:
			disks = append(disks, togOwn{v})
		case w.port:
			disks = append(disks, togPort{v})
		default:
			disks = append(disks, v)
		}
	}
	var mu sync.Mutex
	w.begun = nil
	o.Trace = trace.New(trace.Options{Stderr: &togLog{w: w}, Sink: func(e *trace.Event) {
		if n, ok := e.F["disk"].(int); ok && e.Step == "disk.send" && e.Ph == trace.PhStart {
			mu.Lock()
			w.begun = append(w.begun, n)
			mu.Unlock()
		}
	}})
	res, err := Send(snd, &inventory.Machine{Hostname: "together", OS: "test", Firmware: "bios"}, disks, o)
	snd.Close()
	<-done
	w.say("  a try (%s): %v", how, err)
	return res, err
}

func (w *togWorld) copyOnce(final bool) (ok bool) {
	m := w.m
	m.mu.Lock()
	m.off, m.left, m.cut = w.rint(6) == 0, int(w.rint(40)), len(m.writes)
	m.room, m.wait, m.pause = []int64{32 << 10, 256 << 10, 8 << 20}[w.rint(3)], int(w.rint(3)), w.rint(4) == 0
	m.losing = final && w.rint(12) == 0
	m.stop, m.stopped, m.ended = final && !m.off && w.rint(3) == 0, false, 0
	off, from, run := m.off, m.cut, m.run
	m.mu.Unlock()
	o := SendOptions{BlockSize: w.bs, Workers: int(w.rint(7)), FixedCompression: true, Compress: w.rint(2) == 0, Last: w.memo, Seen: NewSeen(), Before: w.old, older: w.rint(6) == 0}
	o.Yield = !off && w.rint(4) == 0
	if w.rint(2) == 0 {
		o.DisksAtOnce = someDisks(w.rint)
	}
	if w.old != nil {
		o.Earlier = &EarlierPass{At: time.Now(), How: "broke off"}
	}
	w.old = nil
	if final {
		o.Final, o.FinalID, o.AcceptUnreadable, o.RefuseMixed = true, fmt.Sprint("final", w.rint(1<<40)), true, w.rint(2) == 0
		if !off {
			o.Settle = m
		}
		w.badEnd = w.rint(4) == 0
	} else {
		switch w.rint(12) {
		case 0:
			o.Audit, o.Rehash = true, true
		case 1:
			o.Rehash = true
		case 2:
			o.Sample = 1 + int(w.rint(30))
		}
	}
	// An older source goes by the last good copy only when nothing came after
	// it, and does not say which blocks it sends beside its record.
	short := w.short && w.memo != nil && !o.Rehash && !o.Audit && !o.older
	w.say("copy: final %v, machine off %v, audit %v, rehash %v, sample %d, older new VM %v, older source %v, memo %v, no whole compare needed %v", final, off, o.Audit, o.Rehash, o.Sample, w.r.older, o.older, w.memo != nil, short)
	stored := false
	if final {
		o.Stored = func() { stored = true }
	}
	var res *SendResult
	var err error
	var disks []SourceDisk
	for i := range m.data {
		disks = append(disks, &togView{m, i})
	}
	w.dirtied = false
	var sent []DiskStats // by a try whose answer was lost (as the agent keeps it)
	for try := 0; try < 3; try++ {
		o.SourceReleased = stored
		if res, err = w.send(o, final); err == nil {
			if len(res.Disks) == 0 {
				res.Disks = sent
			}
			break
		}
		if res != nil && len(res.Disks) == len(disks) {
			sent = res.Disks
		}
		if o.ResumeFinal = final; IsRecordLost(err) || IsReleased(err) {
			break
		}
		if o.Rehash || o.Audit || w.dirtied {
			w.short, short = false, false // the new VM keeps nothing of a verify that broke
		}
	}
	m.mu.Lock()
	if w.dirtied || m.run != run || o.older && err != nil { // or its record failed under way
		w.short = false
	}
	m.mu.Unlock()
	if err != nil {
		w.old = Unfinish(o.Seen, disks, time.Now())
		return false
	}
	// whole: the copy compared all of the disk.
	whole := func(i int) bool { return res.Disks[i].NotRead == 0 && res.Disks[i].Written == 0 }
	at := map[int]int{} // when each disk was begun: from the one that was proven wrong on the record was not relied on
	for i, d := range w.begun {
		at[d] = i
	}
	wrong := len(m.data)
	if res.ReportWrong {
		if m.liar < 0 || !m.lied {
			w.fatal("a right record was called wrong")
		}
		for i := range res.Disks {
			if res.Disks[i].RecordMissed > 0 && at[i] < wrong {
				wrong = at[i]
			}
		}
		if wrong == len(m.data) {
			wrong = 0
		}
		for i := range res.Disks {
			if at[i] >= wrong && !whole(i) {
				w.fatal("the record was proven wrong on the disk that was begun as number %d of %v, and disk %d was not compared whole: %+v", wrong, w.begun, i, res.Disks)
			}
		}
		w.say("the record is proven wrong from number %d of %v on", wrong, w.begun)
		short = false
	}
	if res.Disks != nil {
		all := true
		for i := range res.Disks {
			// One that goes on from a copy that did not end asks the record what
			// was written since that one had read a block.
			if whole(i) && (o.Before == nil || at[i] >= wrong) {
				m.stale[i] = map[int64]bool{}
			} else {
				all = false
			}
		}
		if all {
			m.lied = false
		}
	}
	if final && !res.FinalizeOK {
		w.memo = nil
		return false
	}
	w.memo = nil
	if res.Memo != nil {
		b, _ := json.Marshal(res.Memo)
		if err := json.Unmarshal(b, &w.memo); err != nil {
			w.t.Fatal(err)
		}
	}
	if short && res.Disks != nil && res.Disks[0].NotRead+res.Disks[0].Sampled == 0 {
		w.fatal("the whole disk was compared without a reason: %+v", res.Disks[0])
	}
	if !final {
		w.short = true
	}
	w.check(res, final, from)
	return true
}

// togLog keeps the lines that say why something was done.
type togLog struct {
	w  *togWorld
	mu sync.Mutex
	n  int
}

func (l *togLog) Write(p []byte) (int, error) { return len(p), nil }

// check compares the storage with the source, and with what the receiver says
// it holds.
func (w *togWorld) check(res *SendResult, final bool, from int) {
	w.t.Helper()
	m := w.m
	m.mu.Lock()
	defer m.mu.Unlock()
	at, exact := len(m.writes), false
	if final && res.Moment != nil && res.Moment.Exact {
		exact = true
		if at = from; len(m.steps) > 0 {
			at = -1
			for _, s := range m.steps {
				if s.at.Equal(res.Moment.At) {
					at = s.n
				}
			}
		}
		if at < 0 {
			w.fatal("the copy names a moment that was none: %+v of %+v", res.Moment, m.steps)
		}
		if m.stop && (!m.stopped || at < m.ended) {
			w.fatal("the services were stopped (%v) after %d writes, and the copy is from %d: %+v", m.stopped, m.ended, at, res.Moment)
		}
	}
	for i := range m.data {
		got := w.tgt[i].stored()
		if final {
			got = w.adapted[i]
		}
		want := m.state(i, at)
		loose := map[int64]bool{}
		if !exact {
			for _, e := range m.written(i, from, len(m.writes)) {
				pages(e.Offset, e.Length, func(page, _, _ int64) { loose[page] = true })
			}
		}
		pages(0, int64(len(want)), func(page, a, b int64) {
			if loose[page] || m.stale[i][page] || bytes.Equal(got[a:b], want[a:b]) {
				return
			}
			if m.bad[i][page] && res.Disks != nil && res.Disks[i].ReadErrors > 0 {
				return
			}
			if !final && IsZero(want[a:b]) && w.toRead(i, a) {
				return // what the platform left there is found when the block is read
			}
			w.fatal("disk %d, page %d (block %d): not on the new VM's storage after a copy that ended well (moment %+v, unreadable now %v): %+v", i, page, a/int64(w.bs), res.Moment, m.bad[i][page], res.Disks)
		})
	}
	for i, d := range w.tgt {
		d.mu.Lock()
		for page := range d.sick {
			if page*togPage < int64(len(m.data[i])) {
				d.mu.Unlock()
				w.fatal("page %d of the new VM's disk %d cannot be read, and the copy ended well", page, i)
			}
		}
		d.mu.Unlock()
	}
	if final {
		return
	}
	for i, d := range w.tgt {
		t := w.r.tableOf(d)
		got, zh := d.stored(), newZeroHashes(t.blockSize)
		t.mu.Lock()
		for b := range t.hashes {
			if !t.known[b] || t.hashes[b] == (proto.Hash{}) || t.blank != nil && t.blank.assumed.has(int64(b)) {
				continue
			}
			p := got[b*t.blockSize : min64(int64(b+1)*int64(t.blockSize), t.size)]
			h := proto.HashBlock(p)
			if IsZero(p) {
				h = zh.of(len(p))
			}
			if h != t.hashes[b] {
				t.mu.Unlock()
				w.fatal("disk %d, block %d: the receiver's table does not say what the storage holds", i, b)
			}
		}
		t.mu.Unlock()
	}
}

// toRead: the place is in a block of a new disk that was called empty and that
// nobody has read yet. Only a final copy waits for that.
func (w *togWorld) toRead(disk int, off int64) bool {
	t := w.r.tableOf(w.tgt[disk])
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.blank != nil && t.blank.assumed.has(off/int64(t.blockSize))
}

// unread reads on in the new disks, so many steps, and says whether there is
// something left.
func (w *togWorld) unread(steps int) bool {
	k := &w.r.blank
	for ; ; steps-- {
		k.mu.Lock()
		_, tabs := w.r.blankTables()
		k.notTil = time.Time{}
		k.mu.Unlock()
		if len(tabs) == 0 || steps <= 0 {
			return len(tabs) > 0
		}
		w.r.blankStep()
	}
}

// hurt has the storage lose or change some of what was written to it and not
// been read back yet.
func (w *togWorld) hurt() (did bool) {
	for i, d := range w.tgt {
		t := w.r.tableOf(d)
		if t == nil {
			continue
		}
		t.mu.Lock()
		var in []int64
		t.back.each(func(b int64) {
			if t.known[b] && (b+1)*int64(t.blockSize) <= t.size {
				in = append(in, b)
			}
		})
		t.mu.Unlock()
		for k := w.rint(4); k > 0 && len(in) > 0; k-- {
			b := in[w.rint(int64(len(in)))]
			page := (b*int64(t.blockSize) + w.rint(int64(t.blockSize))) / togPage
			d.mu.Lock()
			if !d.dirty[page] {
				if did = true; w.rint(2) == 0 {
					d.sick[page] = true
					w.say("the new VM's disk %d cannot read page %d (block %d)", i, page, b)
				} else {
					d.stable[page*togPage+w.rint(512)] ^= 1
					w.say("the new VM's disk %d changed page %d (block %d)", i, page, b)
				}
			}
			d.mu.Unlock()
		}
	}
	return did
}

// between is what happens between two copies.
func (w *togWorld) between() {
	m := w.m
	m.mu.Lock()
	was := len(m.writes)
	for k := w.rint(30); k > 0; k-- {
		m.some()
	}
	m.hide(was)
	for k := w.rint(3); k > 0; k-- {
		disk := w.rint(int64(len(m.data)))
		page := w.rint(int64(len(m.data[disk])) / togPage)
		m.bad[disk][page] = true
		w.say("disk %d page %d (block %d) cannot be read any more", disk, page, page*togPage/int64(w.bs))
	}
	for _, bad := range m.bad {
		for page := range bad {
			if w.rint(3) == 0 {
				delete(bad, page)
				w.say("page %d can be read again", page)
			}
		}
	}
	if w.rint(12) == 0 {
		m.run++
		w.short = false
		w.say("the source's record starts anew")
	}
	if w.rint(12) == 0 {
		n := 1 + w.rint(5*togBS)&^511
		m.data[1] = append(m.data[1], make([]byte, n)...)
		if int64(len(m.data[1])) > w.tgt[1].Size() {
			m.data[1] = m.data[1][:w.tgt[1].Size()]
		}
		// Grown while the record ran: a copy of today compares all of it.
		w.short = false
		w.say("disk 1 grows to %d", len(m.data[1]))
	}
	m.mu.Unlock()

	// The storage loses or changes what it had taken; the reading back is
	// there to find it, and runs to its end after that. (While blocks of new
	// disks are still to be read it waits for those.)
	if w.unread(int(w.rint(40))) {
		w.say("the new disks are not read through yet")
	} else {
		hurt := w.rint(3) == 0 && w.hurt()
		if hurt || w.rint(2) == 0 {
			for i := 0; ; i++ {
				if _, over := w.r.backStep(); over {
					w.say("read back")
					break
				}
				if i > 20000 {
					w.fatal("reading back does not end")
				}
				if i > 1000 { // the new VM reads back by itself too, and may be at it now
					time.Sleep(time.Millisecond)
				}
			}
		}
	}
	for _, d := range w.tgt {
		d.mu.Lock()
		for k := w.rint(8) - 5; k > 0; k-- {
			d.fail[w.rint(d.Size()/togPage)] = true
		}
		if d.refuse = 0; w.rint(10) == 0 {
			d.refuse = 1 + int(w.rint(60))
		}
		d.mu.Unlock()
	}
	switch w.rint(14) {
	case 0:
		for _, d := range w.tgt {
			d.powerCut()
		}
		w.start(false)
		w.short = false
		w.say("the new VM loses its power and starts again")
	case 1:
		w.start(false)
		w.short = false
		w.say("the receiving program starts again")
	case 2:
		w.bs = 3*togBS - w.bs
		w.short = false
		w.say("blocks of %d", w.bs)
	}
}

func TestEverythingTogetherRandomJobs(t *testing.T) {
	hastySide(t)
	n := (*auditSeeds + 3) / 4
	for seed := *auditFirst; seed < *auditFirst+int64(n); seed++ {
		seed := seed
		t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
			t.Parallel()
			w := newTogWorld(t, seed)
			defer w.start(false)
			var finals int32
			for i := 0; finals < 2; i++ {
				if i > 60 {
					w.fatal("no two final copies in %d", i)
				}
				w.between()
				if w.copyOnce(i > 3 && w.rint(3) == 0) && w.adapted != nil {
					atomic.AddInt32(&finals, 1)
					w.adapted = nil
				}
			}
		})
	}
}
