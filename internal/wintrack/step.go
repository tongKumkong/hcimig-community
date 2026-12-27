package wintrack

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"hcimig/internal/transfer"
)

// Steps: cuts that follow each other within milliseconds, at the end of a final
// copy that reads volumes while Windows writes to them. It reads again what was
// written meanwhile until a round goes by in which nothing it read was written to
// again (transfer.Settler). A step is a cut that says at once what was written
// since an earlier one, with three differences:
//
//   - It writes nothing. The mark of a cut is a write to the test file, and that
//     file lies on the system volume: when that one is read while Windows runs, the
//     mark, the file's entry and NTFS's log of it would be written to again in
//     every round, and none would ever be the last. The mark of a step is a read of
//     the disk itself, which the trace shows in the same way.
//   - The trace shows a write when it has ended. One that was handed to the disk
//     before the step's moment and ended after it may have changed what the round
//     read, and belongs to a later moment than what that round began with. So
//     every step waits until all that was on its way to the disk has ended
//     (ended), and what was written up to then is named as begun, too. When that
//     is not seen in time, it is open whether something is missing (Unseen).
//   - Steps in a row are kept as one generation, so the cuts of earlier copies
//     still answer after hundreds of them.

// Stepped is what Step says of one disk.
type Stepped struct {
	Token string    // names this step ("" = the disk is no longer tracked)
	At    time.Time // the step's moment, the same for every disk
	// Written: what was written from the earlier cut to At. Begun: what was
	// written from the step before on, with what had begun by At and has ended.
	Written, Begun []transfer.Extent
	Unseen         string // why something can be missing in Begun ("": nothing is)
	Err            error  // what was written is not known
	// Late: for each look before the moment what was written since it began, up to At. Soon:
	// for each one after it what was written since At and had begun when that look was over
	// (nil: not known).
	Late, Soon [][]transfer.Extent
}

// Step cuts the disks at one moment and says what was written to each since an
// earlier cut: since[i] is the token of one of nums[i]. before and after are called, one
// after the other, right before and right after the moment, to read places that are
// written to all the time. What one of them read and is not in its Late or Soon was read
// as it was at the moment: every write there that had ended by then had ended before the
// look began, and none that ended after it had begun before the look was over.
func (t *Tracker) Step(nums []uint32, since []string, before, after []func()) []Stepped {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	out := make([]Stepped, len(nums))
	if t.s.strict() {
		for i := range out {
			out[i].Err = errOrdinary
		}
		return out
	}
	toks, errs, at, begun := t.cut(nums, true, before, after)
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, n := range nums {
		r, d := &out[i], t.disks[n]
		if d != nil {
			for _, l := range d.late {
				r.Late = append(r.Late, l.own.named(d.size))
			}
			for _, l := range d.soon {
				if begun[i].unseen == "" {
					r.Soon = append(r.Soon, l.own.named(d.size))
				}
			}
			d.late, d.soon, d.moment = nil, nil, 0
		}
		if r.Token, r.At, r.Err = toks[i], at, errs[i]; r.Err != nil {
			continue
		}
		if r.Written, r.Err = t.since(n, since[i]); r.Err == nil {
			r.Begun, r.Unseen = begun[i].own.named(d.size), begun[i].unseen
		}
		for k := len(d.hist) - 1; k > 0 && d.hist[k-1].step && d.hist[k].step; k-- {
			d.hist[k-1] = d.hist[k-1].join(d.hist[k], t.most)
			d.hist = d.hist[:k]
		}
	}
	return out
}

// errOrdinary: what an ordinary session shows is believed only between moments
// at which nothing is written (session.strict).
var errOrdinary = errors.New("another program holds this Windows' trace of disk writes, and the one used in its place says what was written only for a disk that comes to rest")

// CanStep says why steps of these disks would not say anything (nil: they do).
// It makes no cut: one that fails leaves what was written before it unknown.
func (t *Tracker) CanStep(nums []uint32) error {
	t.cutMu.Lock()
	defer t.cutMu.Unlock()
	if t.s.strict() {
		return errOrdinary
	}
	ds := make([]*disk, len(nums))
	t.mu.Lock()
	err := t.readerErr
	for i, n := range nums {
		if ds[i] = t.disks[n]; err != nil {
		} else if ds[i] == nil {
			err = fmt.Errorf("PhysicalDrive%d is not tracked", n)
		} else if ds[i].broken != "" {
			err = fmt.Errorf("PhysicalDrive%d: %s", n, ds[i].broken)
		}
	}
	t.mu.Unlock()
	if err != nil {
		return err
	}
	// (The read first: with it the trace shows whether its times are right.)
	if why := t.readTrip(ds); why != "" {
		return errors.New(why)
	}
	for _, why := range t.ended(ds) {
		if why != "" {
			return errors.New(why)
		}
	}
	return nil
}

// ended waits until all that is on its way to each of the disks now has ended, for
// WayLimit at the most. It says of which disk that was not seen, and why.
//
// It is so when a disk is seen with nothing on its way. One that programs use hardly
// ever is, so the looks at the others are kept (glance): how many reads and writes
// were on their way at one, and how many of them the trace has shown since.
func (t *Tracker) ended(ds []*disk) []string {
	why := make([]string, len(ds))
	var open []int
	for i, d := range ds {
		if d != nil {
			open = append(open, i)
		}
	}
	defer t.glance(nil)
	began := time.Now()
	for next := began; ; time.Sleep(time.Millisecond) {
		now := time.Now()
		over, keep := now.Sub(began) > t.cfg.WayLimit, !now.Before(next)
		if keep {
			// Few looks and few flushes, however long it takes.
			if next = now.Add(now.Sub(began) / 8); next.Before(now.Add(wayEvery)) {
				next = now.Add(wayEvery)
			}
			if t.glancing.Load() {
				t.s.flush()
			}
		}
		var again []int
		for _, i := range open {
			num := ds[i].num
			g := &glance{disk: num, from: t.s.now()}
			n, err := t.s.underWay(num)
			g.to, g.left = t.s.now(), n
			switch {
			case err != nil:
				why[i] = fmt.Sprintf("PhysicalDrive%d keeps no count of what is on its way to it (%v)", num, err)
			case n == 0 || t.passed(num):
			case over:
				why[i] = fmt.Sprintf("PhysicalDrive%d was too busy to see within %s that every read and write on its way to it had ended", num, t.cfg.WayLimit)
			default:
				if again = append(again, i); keep {
					t.glance(g)
				}
			}
		}
		if open = again; len(open) == 0 {
			return why
		}
	}
}

// wayEvery: the least time between two looks that are kept.
const wayEvery = 5 * time.Millisecond

// glance is one look at how many reads and writes were on their way to a disk.
type glance struct {
	disk     uint32
	from, to int64  // it was taken between them
	left     uint32 // so many of them has the trace not shown yet
}

// glance keeps g; nil: none is needed any longer.
func (t *Tracker) glance(g *glance) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if g == nil {
		t.glances = nil
	} else if t.timed {
		t.glances = append(t.glances, g)
	}
	t.glancing.Store(len(t.glances) > 0)
}

// passed: all that was on its way to the disk at one of the looks has ended, or the
// trace shows nothing more.
func (t *Tracker) passed(disk uint32) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, g := range t.glances {
		if g.disk == disk && g.left == 0 {
			return true
		}
	}
	return t.readerErr != nil || t.closing
}

// glanced takes a read or write that the trace shows off the looks at which it was on
// its way (mu is held). That is certain only of one that began before a look and ended
// after it, both by a tenth of the slack: Windows times it and counts it one after the
// other. One that began or ended closer to a look may have been in its count and stays
// there. Then that look never comes to its end, but one of the next does.
func (t *Tracker) glanced(ev Event) {
	near := t.s.slack() / 10
	for _, g := range t.glances {
		if g.disk == ev.Disk && g.left > 0 && ev.Took > 0 && ev.Time-ev.Took < g.from-near && ev.Time > g.to+near {
			g.left--
		}
	}
}

// begun is what had begun by the moment of a step.
type begun struct {
	own    *bitmap
	unseen string
}

func newBegun(n int) []begun { return make([]begun, n) }

// take: what ended before the step's moment (g), and what ended after it, up to
// now (next). mu is held.
func (b *begun) take(g, next *gen) {
	b.own = newBitmap(g.own.max)
	b.own.or(g.own)
	b.own.or(next.own)
}

// markSize: what a step reads of a disk for its mark.
const markSize = 4 << 10

// mark is a read of this program that the trace has to show.
type mark struct {
	disk uint32
	off  uint64
	from int64
	seen bool // Tracker.mu
}

func (m *mark) is(ev Event) bool {
	return ev.Disk == m.disk && ev.Offset == m.off && ev.Length == markSize && ev.Time > m.from
}

// readTrip is roundTrip with a read of the first of the disks, at a place that
// nobody else reads just then.
func (t *Tracker) readTrip(ds []*disk) string {
	var d *disk
	for i := 0; i < len(ds) && d == nil; i++ {
		d = ds[i]
	}
	if d == nil {
		return "" // no disk is cut
	}
	if d.size < markSize {
		return fmt.Sprintf("PhysicalDrive%d is too small to be read for a mark", d.num)
	}
	var b [8]byte
	rand.Read(b[:])
	m := &mark{disk: d.num, off: binary.LittleEndian.Uint64(b[:]) % uint64(d.size/markSize) * markSize, from: t.s.now()}
	t.mark.Store(m)
	defer t.mark.Store(nil)
	if err := t.s.readMark(m.disk, m.off); err != nil {
		return fmt.Sprintf("PhysicalDrive%d could not be read: %v", m.disk, err)
	}
	over, why := t.await(func() bool { return m.seen }, t.cfg.DrainTimeout)
	if over {
		why = fmt.Sprintf("the trace did not show a read of PhysicalDrive%d within %s", m.disk, t.cfg.DrainTimeout)
	}
	return why
}

// join is g and the generation after it as one. A token of a cut between them is
// answered with both: too much, never too little.
func (g *gen) join(next *gen, most int) *gen {
	j := &gen{own: newBitmap(most), step: true, lostStart: g.lostStart, from: g.from, cut: next.cut, bad: g.bad}
	if j.bad == "" {
		j.bad = next.bad
	}
	j.own.or(g.own)
	j.own.or(next.own)
	return j
}
