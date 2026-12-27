package transfer

// One moment for the final copy of a machine that is read while it runs.
//
// A final copy reads the disks block after block while programs go on
// writing. Every block then shows a moment of its own, and a file system or a
// database put together from them never existed like that: with a final copy
// of 40 s under load, none of nine ext4 and none of five Btrfs file systems
// arrived whole, and 35 of 38 SQLite databases were damaged and opened
// without a word (measured 2026-12-24 with this program's own reader).
// Writing out what the system holds in memory, before the copy, does not
// change that. A pause of all writes does, but for as long as the copy takes,
// which nobody wants.
//
// So a final copy does not end with the last disk. The source's record of
// writes (Settler) says what was written since the copy began. That is read
// again and sent, then what was written meanwhile, and so on, until the rest
// fits into memory. The last rounds are read there, some milliseconds each,
// until one has gone by in which nothing it read was written to again: where
// that round began, the disks held exactly what the new VM gets. It is what a
// power failure at that moment would have left, and file systems and
// databases are made to come back from that.
//
// A pause that a person asked for falls into the last rounds: it lasts as
// long as the rest takes to read, not as long as the copy. So do services
// that a person wants stopped for it: they serve until little is left.

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Settler is a source that is read while it runs, as the end of a final copy
// needs it (SendOptions.Settle). The disks are those of the pass, in its
// order.
type Settler interface {
	// Flush has the system write out what its programs have written so far
	// and it still holds in memory; it returns after limit at the latest.
	// False: not all of it is on the disks yet, or another flush still runs,
	// which may have begun before some of it was written.
	Flush(limit time.Duration) bool
	// FlushDisks writes out all that the system holds in memory for the file
	// systems on its disks when it is called, however long that takes.
	FlushDisks() error
	// Step ends a stretch of the record on all disks at one moment and says
	// what was written in it: since the step before, or, with first, since
	// this pass's own cut. An error: that is not known (NoRecordError: it
	// never was).
	Step(first bool) (at time.Time, disks []StepAreas, err error)
	// Still: nothing has been written to any disk since the pass opened
	// them, by the system's own count.
	Still() bool
	// Room: how many bytes of the disks may be kept in memory.
	Room() int64
	// Wait: the copy may not come to its moment yet, because another
	// machine's has to be before it (an application group). It returns
	// after limit, or as soon as the copy may.
	Wait(limit time.Duration) (more bool, err error)
	// WillPause: a person wants the writes paused for this copy, and they
	// have not been yet. Pause does it. Resume lets them go on; read: the
	// source has been read to the end, and a pause that is to be kept for
	// longer than that is kept.
	WillPause() bool
	Pause() error
	Resume(read bool)
	// WillStop: services of the machine have to be stopped for this copy, and
	// have not been yet. Stop does it and returns when the last one has
	// ended. That can take minutes, and the copy goes on beside it. An
	// error: one could not be stopped, and this copy is not made.
	WillStop() bool
	Stop() error
	// Stopped: they have been, by Stop or before the copy began.
	Stopped() bool
}

// StepAreas is what Step says of one disk. Written: what must be read again.
// Begun: of that, what was written to since the step before; the rest was
// written earlier and only reached the disk since, or may have. What was given
// up since the step before (a discard) is in Begun alone: it need not be read
// again, but where it was read since that step it is not what it was then.
// Unseen: why something may be missing in Begun ("": nothing is). Late and
// Soon: what was written while places were read around the step's moment (Looker).
type StepAreas struct {
	Written, Begun []Extent
	Unseen         string
	Late, Soon     [][]Extent
}

// NoRecordError: Settler.Step on a source whose writes are not recorded, or
// not on every disk.
type NoRecordError struct {
	Why string
	// Lost: they were until now. The copy is one of different moments then, for
	// a person to decide on, and is not made again by itself (RecordLostError):
	// without the record the next one compares whole disks, which takes hours on
	// a large Windows server.
	Lost bool
}

func (e *NoRecordError) Error() string { return e.Why }

// Moment says which moment of the source a final copy shows.
type Moment struct {
	At time.Time `json:"at"`
	// Of: the volumes this is about, where it is not all that was read: those of
	// a Windows machine that were read while it ran. The others are of an earlier
	// moment, that of their shadow copies.
	Of string `json:"of,omitempty"`
	// Exact: every block is as it was at At. Else parts of the disks are up
	// to SpanMS later than others, and Why says why.
	Exact  bool   `json:"exact"`
	SpanMS int64  `json:"span_ms,omitempty"`
	Why    string `json:"why,omitempty"`
	// Rounds: how often what had been written meanwhile was read again;
	// Again: how many bytes that were.
	Rounds   int   `json:"rounds,omitempty"`
	Again    int64 `json:"again_bytes,omitempty"`
	PausedMS int64 `json:"paused_ms,omitempty"`
	// Unwritten: at At the system had not yet written out all that services
	// stopped for this copy had left in its memory.
	Unwritten bool `json:"unwritten,omitempty"`
}

// Mixed: the parts are of different moments. However near these are, a later
// write can be there and one missing that had to be on the disk before it: a
// page of a database without the log entry that goes ahead of it. No power
// failure leaves that, and nothing that recovers from one looks for it. (With
// parts 17 ms apart, 4 of 16 programs that flushed every write were found in a
// state their disk never had: measured 2026-12-24.)
func (m *Moment) Mixed() bool { return !m.Exact }

// MixedError: a final copy of a running machine did not come to one moment.
// Its file systems and databases may be damaged and nothing says so before
// they are used, so no cutover is made on it unless a person chose that
// (SendOptions.RefuseMixed).
type MixedError struct{ Moment }

const (
	mixedText  = "the final copy does not show this machine as it was at one moment"
	mixedMeans = ". A file system or a database can be damaged by that and not say so"
)

func (e *MixedError) Error() string {
	why := e.Why
	if e.Of != "" {
		why = e.Of + " (read without a shadow copy): " + why
	}
	return mixedText + ": " + why + mixedMeans + ". Nothing was switched, and the source goes on as before. " +
		"Stop the programs that write, or on Linux have its writes paused for the end of the final copy, and cut over again; or choose to go on as it is"
}

// IsMixed reports whether err is (or carries the text of) a MixedError.
func IsMixed(err error) bool { return err != nil && IsMixedText(err.Error()) }

// IsMixedText is IsMixed for an error that crossed a report.
func IsMixedText(s string) bool { return strings.Contains(s, mixedText) }

// MixedWhy is why, out of such a text ("": it is none).
func MixedWhy(s string) string {
	i := strings.Index(s, mixedText+": ")
	if i < 0 {
		return ""
	}
	s = s[i+len(mixedText)+2:]
	if i = strings.Index(s, mixedMeans); i >= 0 {
		s = s[:i]
	}
	return s
}

// RecordLostError: the source's record of writes failed while a final copy
// was using it. The next one starts the record anew.
type RecordLostError struct{ Err error }

const recordLostText = "the source's record of writes failed during the final copy"

func (e *RecordLostError) Error() string {
	return fmt.Sprintf("%s (%v), so what was written meanwhile is not known. Nothing was switched, and the source goes on as before; the next final copy starts the record anew", recordLostText, e.Err)
}
func (e *RecordLostError) Unwrap() error { return e.Err }

// IsRecordLost reports whether err is (or carries the text of) a
// RecordLostError.
func IsRecordLost(err error) bool { return err != nil && IsRecordLostText(err.Error()) }

// IsRecordLostText is IsRecordLost for an error that crossed a report.
func IsRecordLostText(s string) bool { return strings.Contains(s, recordLostText) }

// First values, to be checked on real machines.
var (
	// settleFlush: how long a flush is waited for. One that is older than
	// settleFlushed is made again before the last rounds, a few times.
	settleFlush   = 20 * time.Second
	settleFlushed = 5 * time.Second
	settleFlushes = 4
	// settleFor: how long the last rounds go on, looking for one in which
	// nothing they read was written to again, and settleLook: how much longer
	// while a round takes no more than settleShort. One that does ends that
	// only with the next ones, settleSlow in a row: every busy disk has some.
	// The source goes on meanwhile, so that costs nobody anything.
	// settlePaused: the same while the writes are paused (something that no
	// pause holds goes on).
	settleFor    = 10 * time.Second
	settleLook   = 50 * time.Second
	settleShort  = 500 * time.Millisecond
	settleSlow   = 3
	settlePaused = 3 * time.Second
	// settleFollow: how often a copy that waits for its turn sends what was
	// written meanwhile, so that little is left when it comes;
	// settleStopping: the same while services are being stopped.
	settleFollow   = 5 * time.Second
	settleStopping = time.Second
	// settleClosed: how long the flush is waited for that brings to the disks
	// what services had written when they ended; settleAgain: how often it is
	// looked at meanwhile whether the copy still has its connection.
	settleClosed = 10 * time.Minute
)

const (
	// settleGrain: the pieces in which written areas are read again, the
	// finest a record tells apart. Two of them with no more than settleGap
	// between them are read in one go.
	settleGrain = 4 << 10
	settleGap   = 16 << 10
	// settleSmall: a rest that is read in a moment on any disk. A pause that
	// was asked for begins with it.
	settleSmall = 4 << 20
	// settleReaders read at the same time in the last rounds: many small
	// places, and each round has to be short.
	settleReaders = 16
	settleAgain   = 20 * time.Millisecond
)

// settling is one run of settle.
type settling struct {
	s     *sender
	st    Settler
	sp    *trace.Span
	disks []SourceDisk
	whole bool               // the new VM takes whole blocks only (an older boot image)
	mem   []map[int64][]byte // per disk: the pieces kept in memory, by number
	held  int64              // bytes in mem
	bufs  [settleReaders][]byte
	look  looks
	room  int64
	m     Moment
	stats []DiskStats // what the rounds sent, per disk
	bad   []string    // first unreadable places
	done  *int64      // bytes the pass has compared (progress)
	waits time.Duration
	// notStopped: the copy ends because a service could not be stopped, which
	// the step of that says.
	notStopped bool
}

// settle brings the disks that a final pass has just sent to one moment.
func (s *sender) settle(disks []SourceDisk, res *SendResult, done *int64) (bad []string, err error) {
	z := &settling{s: s, st: s.o.Settle, disks: disks, whole: !s.again, done: done, room: s.o.Settle.Room(),
		mem: make([]map[int64][]byte, len(disks)), stats: make([]DiskStats, len(disks)), m: Moment{Of: s.o.SettleOf}}
	z.look.hot = make([]map[int64]hotPlace, len(disks))
	for i := range z.mem {
		z.mem[i], z.look.hot[i] = map[int64][]byte{}, map[int64]hotPlace{}
	}
	if l, ok := z.st.(Looker); ok && l.Looks() && !z.whole {
		z.look.st = l
	}
	began := time.Now()
	z.sp = s.o.Trace.Step("source.moment", trace.F{"disks": len(disks), "room": z.room, "pause": z.st.WillPause(), "stop_services": z.st.WillStop()})
	if err = z.run(); err == errUnknown {
		err = nil
	}
	if err == nil && z.m.Mixed() && s.o.RefuseMixed {
		err = Final(&MixedError{z.m})
	}
	m := z.m
	res.Moment = &m
	z.sp.Set("moment", m)
	if z.look.n > 0 {
		z.sp.Set("looks", z.look.n)
	}
	if z.notStopped {
		z.sp.Skip("not every chosen service was stopped: this copy is not made")
		return nil, err
	}
	if err != nil {
		return nil, z.sp.End(err)
	}
	z.sp.EndMsg(nil, m.words(time.Since(began)-z.waits))
	// The source is done with: what is left is in memory.
	if _, err = z.toWire(make([]StepAreas, len(disks))); err != nil {
		return nil, err
	}
	for i := range z.stats {
		a, b := &res.Disks[i], &z.stats[i]
		a.SentBytes += b.SentBytes
		a.WireBytes += b.WireBytes
		a.ReadErrors += b.ReadErrors
		a.WrittenBytes += b.WrittenBytes
		a.WriteMS += b.WriteMS
	}
	return z.bad, nil
}

// words: the outcome in one line; took: how long it was looked for.
func (m *Moment) words(took time.Duration) string {
	what := "nothing was written while the copy ran"
	if m.Again > 0 {
		what = fmt.Sprintf("what was written while the copy ran was read again (%s, %d round(s), %s)", human(m.Again), m.Rounds, took.Round(time.Millisecond))
	}
	if m.PausedMS > 0 {
		what += fmt.Sprintf("; the writes were paused for %d ms", m.PausedMS)
	}
	one, mixed := "every disk as it was at", "the disks as they were at"
	if m.Of != "" {
		one, mixed = m.Of+" as of", m.Of+" as of"
	}
	at := m.At.UTC().Format("15:04:05.000")
	if m.Exact {
		return fmt.Sprintf("the final copy shows %s one moment, %s UTC: %s", one, at, what)
	}
	return fmt.Sprintf("the final copy shows %s %s UTC, some places up to %s later: %s; %s", mixed, at, time.Duration(m.SpanMS)*time.Millisecond, m.Why, what)
}

// run reads again until the new VM and what is in memory show one moment.
func (z *settling) run() (err error) {
	began := time.Now()
	ahead, err := z.st.Wait(0)
	if err != nil {
		return err
	}
	if z.st.Stopped() {
		z.m.Unwritten = !z.closed()
	} else {
		z.st.Flush(settleFlush)
	}
	flushed, flushes := time.Now(), 1
	at, areas, err := z.st.Step(true)
	if err != nil {
		return z.unknown(began, err)
	}
	var paused, until time.Time
	defer func() {
		if !paused.IsZero() {
			z.st.Resume(err == nil)
			z.m.PausedMS = time.Since(paused).Milliseconds()
		}
	}()
	// more takes in what was written up to now, before anything is read.
	more := func() error {
		t, l, err := z.st.Step(false)
		if err != nil {
			return z.lost(err, areas)
		}
		at = t
		for i := range areas {
			areas[i].Written = append(append([]Extent(nil), areas[i].Written...), l[i].Written...)
		}
		return nil
	}
	// follow sends what is written for as long as wait says that something
	// else has to be over first. The moment must not lie before that: the last
	// step in here may have been taken while it was still going on, so there
	// is one more after it, which names all that had been written by then.
	// Every moment from there on is that of this step or of a later one.
	follow := func(wait func() (more bool, err error)) error {
		for goOn := true; goOn; {
			err := z.s.over()
			if err != nil {
				return err
			}
			if _, err = z.toWire(areas); err != nil {
				return err
			}
			if at, areas, err = z.st.Step(false); err != nil {
				return z.lost(err, nil)
			}
			z.m.Rounds++
			if goOn, err = wait(); err != nil {
				return err
			}
		}
		z.st.Flush(settleFlush)
		flushed = time.Now()
		return more()
	}
	if ahead {
		if err := follow(func() (bool, error) {
			ahead, err := z.st.Wait(settleFollow)
			z.waits = time.Since(began)
			return ahead, err
		}); err != nil {
			return err
		}
	}
	// Of the rounds that are more than fits into memory: what the one before
	// had to read, the least so far, and how many since then had no less than
	// the one before them.
	last, least, stuck := int64(0), int64(0), 0
	left := int64(0) // what the round before had to read, once all fits into memory
	best, told := time.Duration(0), false
	slow := 0 // rounds in a row that were long, or of which the record hid a write
	for {
		if err := z.s.over(); err != nil {
			return err
		}
		need := z.need(areas)
		// All goes to the new VM: it is more than fits into memory, or more
		// than still fits beside what is there.
		big, before := z.held+need > z.room, last
		if need <= z.room {
			stuck = 0
		} else {
			switch {
			case least == 0 || need <= least*85/100:
				least, stuck = need, 0
			case need > last*85/100:
				stuck++ // it does not get less: programs write as fast as it is copied
			}
			last = need
		}
		if paused.IsZero() && (!big || stuck > 1) {
			if time.Since(flushed) > settleFlushed && flushes < settleFlushes {
				z.st.Flush(settleFlush)
				flushed, flushes = time.Now(), flushes+1
				if err := more(); err != nil {
					return err
				}
				continue
			}
			// Services are stopped and the pause begins when that can be
			// short: when little is left, or the rest does not get less
			// without it. The services first: a pause would hold what they
			// write to the end.
			short := stuck > 1 || need <= settleSmall || (left > 0 && need > left*85/100) || (!until.IsZero() && time.Now().After(until))
			if z.st.WillStop() && short {
				if err := z.stop(big, func() int64 { return z.need(areas) }, follow); err != nil {
					return err
				}
				until, last, least, stuck, best, left, flushes = time.Time{}, 0, 0, 0, 0, 0, 1
				continue
			}
			if z.st.WillPause() && short {
				began := time.Now()
				if err := z.st.Pause(); err != nil {
					return err
				}
				paused, until, last, least, stuck, best = began, time.Time{}, 0, 0, 0, 0
				if err := more(); err != nil {
					return err
				}
				continue
			}
		}
		if big && stuck > 1 {
			z.m.At, z.m.Why = at, fmt.Sprintf("its programs write as fast as this copy can read and send (%s were written while the %s before them went over)", human(need), human(before))
			if z.whole {
				z.m.Why += fmt.Sprintf(". The new VM still runs an older boot image, which takes whole blocks of %s only: started again from the current one, it takes the written places alone", human(int64(z.s.bs)))
			}
			if z.m.SpanMS = best.Milliseconds(); !z.s.o.RefuseMixed {
				// A person chose to go on as it is: the rest, once.
				if _, err := z.toWire(areas); err != nil {
					return err
				}
				z.m.SpanMS = time.Since(at).Milliseconds()
			}
			z.m.SpanMS++
			return nil
		}
		if !big && until.IsZero() {
			if until = time.Now().Add(settleFor); !paused.IsZero() {
				until = time.Now().Add(settlePaused)
			}
		}
		var read [][]Extent
		if big {
			read, err = z.toWire(areas)
			best = 0
		} else {
			read, err = z.toMemory(areas)
			left = need
		}
		if err != nil {
			return err
		}
		next, l, err := z.step(big)
		if err != nil {
			return err
		}
		z.m.Rounds++
		exact, span, unseen := true, next.Sub(at), ""
		for i := range l {
			exact = exact && !meet(read[i], l[i].Begun)
			if l[i].Unseen != "" && paused.IsZero() {
				exact, unseen = false, l[i].Unseen
			}
		}
		// No moment counts while something ordered for it is still to come.
		early := z.st.WillStop() || paused.IsZero() && z.st.WillPause()
		if z.m.At = at; exact && !early {
			z.m.Exact = true
			return nil
		}
		if !big {
			z.again(read, l)
		}
		if best == 0 || span < best {
			best = span
		}
		if slow++; span <= settleShort && unseen == "" {
			slow = 0
		}
		if now := time.Now(); !big && !early && now.After(until) {
			// Not yet while the next round has much less to read, nor, with
			// the machine running, while the rounds are short.
			less, long := z.toRead(l) < z.toRead(areas)*85/100, until
			if paused.IsZero() && slow < settleSlow {
				if long = until.Add(settleLook); !told && !less {
					told = true
					z.sp.Infof("no moment yet in which nothing was written to what had just been read (%d round(s), the last one of %d ms): looked for up to %s longer. The source goes on as before", z.m.Rounds, span.Milliseconds()+1, settleLook)
				}
			}
			if !less && now.After(long) && (span <= 2*best || now.After(long.Add(settleFor/2))) {
				z.m.SpanMS, z.m.Why = span.Milliseconds()+1, fmt.Sprintf("its programs wrote to the same places without a break (%d rounds, the last one of %d ms)", z.m.Rounds, span.Milliseconds()+1)
				if unseen != "" {
					z.m.Why = unseen
				}
				return nil
			}
		}
		at, areas = next, l
	}
}

// stop has the services stopped while the copy goes on: what they write out at
// their end, minutes of it with a large database, is mostly sent by the time
// the last one has ended.
//
// Before the first is stopped all there is goes to the new VM, also what is in
// memory, again for as long as the rest gets less. The services serve while a
// slow line takes that, and a connection that is gone shows before they are
// touched. (atOnce: this was so just now, and the rest does not get less.)
//
// It returns only when the last one has ended, whatever became of the copy:
// nobody starts them again, or tries the copy anew, beside a stop that still
// runs.
func (z *settling) stop(atOnce bool, rest func() int64, follow func(func() (bool, error)) error) error {
	var ended chan error
	written := true // for whoever has heard from ended
	begin := func() {
		ended = make(chan error, 1)
		go func() {
			err := z.st.Stop()
			if err == nil {
				written = z.closed()
			}
			ended <- err
		}()
	}
	if atOnce {
		begin()
	}
	over, last := false, int64(0)
	err := follow(func() (bool, error) {
		if ended == nil {
			if n := rest(); n > settleSmall && (last == 0 || n <= last*85/100) {
				last = n
				return true, nil
			}
			begin()
		}
		t := time.NewTimer(settleStopping)
		defer t.Stop()
		select {
		case err := <-ended:
			over, z.notStopped = true, err != nil
			return false, err
		case <-t.C:
			return true, nil
		}
	})
	if ended != nil && !over {
		if e := <-ended; e != nil {
			err, z.notStopped = e, true
		}
	}
	z.m.Unwritten = !written
	return err
}

// closed waits until what stopped services wrote last is on the disks, which it
// is only after a flush that began when they had ended: slow storage gets the
// time it needs, up to settleClosed. false: not all of it is there. An attempt
// that lost its connection leaves that to the next one.
func (z *settling) closed() bool {
	limit, done := settleClosed, make(chan error, 1)
	go func() { done <- z.st.FlushDisks() }()
	t := time.NewTicker(settleAgain)
	defer t.Stop()
	told := false
	for began := time.Now(); z.s.over() == nil; {
		select {
		case err := <-done:
			if err != nil {
				z.sp.Warnf("the system could not write out all that the stopped services had left in its memory (%v): the last of what they wrote may be missing on the new VM. The check after the cutover asks for a look", err)
			}
			return err == nil
		case <-t.C:
		}
		took := time.Since(began)
		if took > limit {
			z.sp.Warnf("the system did not write out within %d minutes what the stopped services had left in its memory (slow storage). What they had written to their disks themselves is on the new VM, as a database does; the last of the rest may be missing there. The check after the cutover asks for a look", limit/time.Minute)
			return false
		}
		if took > settleFlush && !told {
			told = true
			z.sp.Infof("the system still writes out what the stopped services left in its memory: that is waited for, up to %d minutes in all", limit/time.Minute)
		}
	}
	return true
}

// unknown: the source cannot say what was written while the copy ran.
func (z *settling) unknown(began time.Time, err error) error {
	z.m.At = z.s.began
	if z.st.WillStop() {
		// They were left running because it could: the next copy stops them
		// before it reads.
		return &RecordLostError{err}
	}
	if z.st.Still() {
		z.m.Exact = true
		return nil
	}
	var none *NoRecordError
	if !errors.As(err, &none) {
		return &RecordLostError{err}
	}
	z.unrecorded(began, none)
	return nil
}

// unrecorded: every place read up to the time to is of a moment of its own.
func (z *settling) unrecorded(to time.Time, none *NoRecordError) {
	z.m.At, z.m.SpanMS = z.s.began, to.Sub(z.s.began).Milliseconds()+1
	z.m.Why = "programs went on writing while its disks were read, and what they wrote is not known: " + none.Why
}

// errUnknown ends run without a moment (lost).
var errUnknown = errors.New("what was written is not known")

// lost: a step after the first does not know what was written. rest: what is
// still to be read again of what is known.
func (z *settling) lost(err error, rest []StepAreas) error {
	var none *NoRecordError
	if !errors.As(err, &none) || !none.Lost {
		return &RecordLostError{err}
	}
	if rest != nil && !z.s.o.RefuseMixed {
		if _, err := z.toWire(rest); err != nil {
			return err
		}
	}
	z.unrecorded(time.Now(), none)
	return errUnknown
}

// over: why the pass has ended meanwhile (the connection lost, a stop).
func (s *sender) over() error {
	e, _ := s.rerr.Load().(errBox)
	return e.error
}

// wide is what is read of areas of disk i: whole pieces, in order and merged;
// for a new VM that takes only whole blocks those, but for the blocks that are
// in memory already (inMem).
func (z *settling) wide(i int, ext []Extent, inMem bool) []Extent {
	size, bs := z.disks[i].Info().Size, int64(z.s.bs)
	l := normExtents(ext, size)
	if z.whole {
		var w []Extent
		inBlocks(l, bs, func(off, n int64) {
			if b := off / bs * bs; !inMem || z.mem[i][b/settleGrain] == nil {
				off, n = b, bs
			}
			w = append(w, Extent{off, n})
		})
		l = normExtents(w, size)
	}
	n := 0
	for _, e := range l {
		from, end := e.Offset/settleGrain*settleGrain, (e.Offset+e.Length+settleGrain-1)/settleGrain*settleGrain
		if end > size {
			end = size
		}
		if n > 0 && from <= l[n-1].Offset+l[n-1].Length+settleGap {
			l[n-1].Length = end - l[n-1].Offset
			continue
		}
		l[n] = Extent{from, end - from}
		n++
	}
	return l[:n]
}

// need: how many bytes of areas are not in memory yet (of more than the room
// there is: all of them).
func (z *settling) need(areas []StepAreas) (n int64) {
	for i := range areas {
		ext, all := z.wide(i, areas[i].Written, true), int64(0)
		for _, e := range ext {
			all += e.Length
		}
		if n += all; all <= z.room {
			inBlocks(ext, settleGrain, func(off, ln int64) {
				if z.mem[i][off/settleGrain] != nil {
					n -= ln
				}
			})
		}
	}
	return n
}

// toRead: how many bytes a round in memory reads for areas.
func (z *settling) toRead(areas []StepAreas) (n int64) {
	for i := range areas {
		for _, e := range z.wide(i, areas[i].Written, true) {
			n += e.Length
		}
	}
	return n
}

// inBlocks calls f for the parts of ext, none across the border of a block.
func inBlocks(ext []Extent, bs int64, f func(off, n int64)) {
	for _, e := range ext {
		for off, end := e.Offset, e.Offset+e.Length; off < end; {
			stop := (off/bs + 1) * bs
			if stop > end {
				stop = end
			}
			f(off, stop-off)
			off = stop
		}
	}
}

// meet: a (in order, merged) and b have a byte in common.
func meet(a, b []Extent) bool {
	for _, e := range b {
		if e.Length > 0 && overlaps(a, e.Offset, e.Length) {
			return true
		}
	}
	return false
}

// disk is disk i for the reads and the sending of one round.
func (z *settling) disk(i int) *sendDisk {
	size, bs := z.disks[i].Info().Size, int64(z.s.bs)
	sd := &sendDisk{idx: i, src: z.disks[i], size: size, bs: bs, n: (size + bs - 1) / bs, live: true, span: z.sp}
	if sr, ok := sd.src.(StrictReader); ok {
		sd.strict = sr.ReadErrorsFatal()
	}
	sd.cond = sync.NewCond(&sd.mu)
	return sd
}

// read fills p from the source.
func (z *settling) read(sd *sendDisk, p []byte, off int64) error {
	t0 := time.Now()
	bad, err := readFull(sd.src, p, off, sd.size, sd.strict)
	if err == nil && len(bad) > 0 {
		bad, err = z.s.readAgain(sd, p, off, bad)
	}
	add(&sd.tRead, int64(time.Since(t0)))
	add(&sd.readBytes, int64(len(p)))
	if len(bad) > 0 && err == nil {
		add(&sd.stats.ReadErrors, int64(len(bad)))
		sd.badMu.Lock()
		if len(sd.bad) < 5 {
			sd.bad = append(sd.bad, bad[0])
		}
		sd.badMu.Unlock()
	}
	return err
}

// ended adds what a round did with a disk to the pass.
func (z *settling) ended(sd *sendDisk) {
	z.m.Again += get(&sd.readBytes)
	a, st := &z.stats[sd.idx], &sd.stats
	a.SentBytes += st.SentBytes
	a.WireBytes += st.WireBytes
	a.ReadErrors += st.ReadErrors
	a.WrittenBytes += st.WrittenBytes
	a.WriteMS += st.WriteMS
	for _, off := range sd.bad {
		if len(z.bad) < 5 {
			z.bad = append(z.bad, fmt.Sprintf("%s at %d", diskSaid(sd.idx, sd.src.Info().Name), off))
		}
	}
}

// toMemory reads areas into memory; read: what was read, per disk.
func (z *settling) toMemory(areas []StepAreas) (read [][]Extent, err error) {
	read = make([][]Extent, len(areas))
	for i := range areas {
		read[i] = z.wide(i, areas[i].Written, true)
		if z.look.held != nil {
			// What lies between two places and holds the moment already is not read again.
			read[i] = SubtractExtents(read[i], SubtractExtents(z.look.held[i], normExtents(areas[i].Written, z.disks[i].Info().Size)))
		}
	}
	fresh, err := z.readTo(z.mem, read)
	if z.held += fresh; err != nil {
		return nil, err
	}
	return read, nil
}

// readTo reads ext (whole pieces, per disk) into mem, which holds fresh bytes more
// afterwards.
func (z *settling) readTo(mem []map[int64][]byte, ext [][]Extent) (fresh int64, err error) {
	type part struct {
		sd     *sendDisk
		off, n int64
	}
	var l []part
	var sds []*sendDisk
	for i := range ext {
		if len(ext[i]) == 0 {
			continue
		}
		sd := z.disk(i)
		sds = append(sds, sd)
		inBlocks(ext[i], int64(z.s.bs), func(off, n int64) {
			l = append(l, part{sd, off, n})
			var room []byte
			for o := off; o < off+n; o += settleGrain {
				if mem[i][o/settleGrain] != nil {
					continue
				}
				k := off + n - o
				if k > settleGrain {
					k = settleGrain
				}
				if len(room) == 0 {
					room = make([]byte, off+n-o)
				}
				mem[i][o/settleGrain], room = room[:k:k], room[k:]
				fresh += k
			}
		})
	}
	var next int64 = -1
	var failed atomic.Value
	var wg sync.WaitGroup
	for w := 0; w < settleReaders && w < len(l); w++ {
		if z.bufs[w] == nil {
			z.bufs[w] = AlignedBuf(z.s.bs)
		}
		wg.Add(1)
		go func(buf []byte) {
			defer wg.Done()
			for k := atomic.AddInt64(&next, 1); k < int64(len(l)) && failed.Load() == nil; k = atomic.AddInt64(&next, 1) {
				q := l[k]
				if err := z.read(q.sd, buf[:q.n], q.off); err != nil {
					failed.Store(errBox{err})
					return
				}
				for o := int64(0); o < q.n; o += settleGrain {
					copy(mem[q.sd.idx][(q.off+o)/settleGrain], buf[o:q.n])
				}
			}
		}(z.bufs[w])
	}
	wg.Wait()
	for _, sd := range sds {
		z.ended(sd)
	}
	if e, ok := failed.Load().(errBox); ok {
		return fresh, e.error
	}
	return fresh, nil
}

// errBox: an atomic.Value takes values of one type only, and panics on the
// first of another.
type errBox struct{ error }

// toWire reads areas and sends them, together with what is in memory, which
// is empty then.
func (z *settling) toWire(areas []StepAreas) (read [][]Extent, err error) {
	read = make([][]Extent, len(areas))
	for i := range areas {
		read[i] = z.wide(i, areas[i].Written, false)
		var kept []Extent
		for g, p := range z.mem[i] {
			if !overlaps(read[i], g*settleGrain, 1) {
				kept = append(kept, Extent{g * settleGrain, int64(len(p))})
			}
		}
		if err := z.send(i, read[i], normExtents(kept, z.disks[i].Info().Size)); err != nil {
			return nil, fmt.Errorf("%s: %w", diskSaid(i, z.disks[i].Info().Name), err)
		}
		z.mem[i] = map[int64][]byte{}
	}
	z.held = 0
	return read, nil
}

// send sends areas of disk i: fresh are read from it, kept are in memory.
func (z *settling) send(i int, fresh, kept []Extent) error {
	s, sd, bs := z.s, z.disk(i), int64(z.s.bs)
	for _, l := range [][]Extent{fresh, kept} {
		for _, e := range l {
			sd.plan += e.Length
		}
	}
	if sd.plan == 0 {
		return nil
	}
	if !s.again {
		// An older new VM says once more what it holds.
		sd.dst = newHashList(sd.n)
	}
	s.take(sd)
	sd.runs(true)
	if err := s.over(); err != nil {
		return err
	}
	if err := s.c.WriteJSON(Msg{Op: "disk_begin", Disk: i, Size: sd.size, Again: s.again}); err != nil {
		return err
	}
	if _, err := s.answer(sd, "disk_ready"); err != nil {
		return err
	}
	atomic.AddInt64(&s.planTotal, sd.plan)
	_, stop := s.progress([]*sendDisk{sd}, len(z.disks), *z.done)
	type part struct {
		off, n int64
		mem    bool
	}
	jobs := make(chan part)
	var wg sync.WaitGroup
	for w := 0; w < s.o.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := AlignedBuf(s.bs)
			var zbuf bytes.Buffer
			zw := s.packer(&zbuf, int(atomic.LoadInt32(&s.level)))
			for q := range jobs {
				if sd.failed() != nil {
					continue
				}
				p := buf[:q.n]
				if q.mem {
					for o := int64(0); o < q.n; o += settleGrain {
						copy(p[o:], z.mem[i][(q.off+o)/settleGrain])
					}
				} else if err := z.read(sd, p, q.off); err != nil {
					sd.setFail(err)
					continue
				}
				add(&sd.scan, q.n)
				hdr := proto.DataHeader{Disk: uint16(i), Offset: uint64(q.off), RawLen: uint32(q.n)}
				zero := IsZero(p)
				if wholeBlock(q.off, q.n, bs, sd.size) {
					if hdr.Hash = proto.HashBlock(p); zero {
						hdr.Hash = s.zh.of(int(q.n))
					}
				}
				if err := s.put(sd, &hdr, p, zero, zw, &zbuf); err != nil {
					sd.setFail(err)
				}
			}
		}()
	}
	inBlocks(fresh, bs, func(off, n int64) { jobs <- part{off, n, false} })
	inBlocks(kept, bs, func(off, n int64) { jobs <- part{off, n, true} })
	close(jobs)
	wg.Wait()
	stop()
	if err := sd.failed(); err != nil {
		return err
	}
	if err := s.c.WriteJSON(Msg{Op: "disk_end", Disk: i, Stats: &sd.stats}); err != nil {
		return err
	}
	ack, err := s.answer(sd, "disk_ack")
	if err != nil {
		return err
	}
	if ack.Stats != nil {
		if ack.Stats.WriteErrors > 0 {
			return fmt.Errorf("the receiver reported %d write errors: %s", ack.Stats.WriteErrors, ack.Error)
		}
		sd.stats.WrittenBytes, sd.stats.WriteMS = ack.Stats.WrittenBytes, ack.Stats.WriteMS
	}
	z.ended(sd)
	s.sentDone += sd.stats.SentBytes
	s.wireDone += sd.stats.WireBytes
	*z.done += get(&sd.scan)
	return nil
}

// wholeBlock: the frame of ln bytes at off is a whole block of a disk of this
// size. Only such a one carries the hash of its block (Msg.Again).
func wholeBlock(off, ln, bs, size int64) bool { return off%bs == 0 && (ln == bs || off+ln == size) }
