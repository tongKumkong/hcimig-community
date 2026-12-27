package transfer

// A place of the source could not be read. Three things can be behind it, and
// each has its own way on:
//
//   - The place is damaged and the rest of the disk answers. 4 KiB of zeros
//     stand in for it, counted and said, and a cutover is refused on it
//     (UnreadableError).
//   - Nothing answers for a moment: a path to the storage that fails over, a
//     cluster volume that changes its owner. The copy waits, reads what failed
//     again and goes on where it was. Nothing is missing.
//   - What it is read from is gone: a snapshot or shadow copy that was removed
//     under the copy, a disk that was pulled. The copy ends (SourceGoneError),
//     nothing goes over as zeros, and the next copy opens the source anew.
//
// Until 2026-12-24 one answer from anywhere on the disk, right after the
// failed read, made it the first: a second without the storage cost a copy its
// record or a cutover its final copy, and when Windows dropped the shadow copy
// of one volume, the rest of that volume went over as zeros, because the
// partition table, which is read from the disk itself, still answered.

import (
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// outageLimit: how long a source that does not answer is waited for before it
// is called gone. Windows and Linux hold a read back themselves while a path
// fails over (Windows for up to a minute per read); what reaches this program
// as an error is what is left after that. First value.
var outageLimit = time.Minute

// The waits between two questions grow from outageStep to outageStepMax.
var outageStep = 250 * time.Millisecond

const outageStepMax = 5 * time.Second

// PartAsker is optionally implemented by a SourceDisk that is put together
// from several devices: a Windows disk, whose volumes are read from their
// shadow copies and the rest from the disk itself. One of them can go while
// the others answer, so a place elsewhere on the disk says nothing about it.
type PartAsker interface {
	AskPart(off int64) PartAnswer
}

// PartAnswer is what the device that a place is read from says when it is
// asked whether it still answers.
type PartAnswer struct {
	What string // the device, for a sentence ("the shadow copy of D:"); "": the disk itself, which the caller asks
	Why  string // what takes such a device away, for a person
	Gone bool   // it does not come back: not waited for
	Err  error  // nil: it answers
}

// SourceGoneError: what the source is read from stopped answering in the
// middle of a pass: not one bad place, the disk itself, or the shadow copy of
// one of its volumes. Nothing of it is sent as zeros.
type SourceGoneError struct {
	Disk   int
	Offset int64
	PartAnswer
}

// diskSaid is a disk as a person reads it: by its name on the source, which nobody
// takes for another one. Without a name it is the number that the record has, from 0.
func diskSaid(idx int, name string) string {
	if name != "" {
		return name
	}
	return fmt.Sprintf("disk %d", idx)
}

const sourceGoneText = "the source disk stopped answering during the copy"

func (e *SourceGoneError) Error() string {
	where := "what was read moments before can no longer be read"
	why := "The disk is gone, or a program removed the snapshot or shadow copy that it was read from"
	if e.What != "" {
		where = e.What + " can no longer be read"
	}
	if e.Err != nil {
		where += ": " + strings.TrimRight(e.Err.Error(), ". ")
	}
	if e.Why != "" {
		why = e.Why
	}
	return fmt.Sprintf("%s (at %s: %s). %s. Nothing was replaced by zeros, and what was copied is kept", sourceGoneText, human(e.Offset), where, why)
}

// IsSourceGone reports whether err is (or carries the text of) a
// SourceGoneError.
func IsSourceGone(err error) bool { return err != nil && IsSourceGoneText(err.Error()) }

// IsSourceGoneText is IsSourceGone for an error that crossed a report.
func IsSourceGoneText(s string) bool { return strings.Contains(s, sourceGoneText) }

const piece = 4096 // what is given up as zeros at the least

// readFull fills p from the disk. A range that fails is read again in small
// pieces, so that one bad sector costs 4 KiB, not the whole block; failed are
// the places of those that failed too, with zeros in p. With strict (a source
// read over a network, StrictReader) nothing is replaced by zeros: the error
// comes back and the pass stops.
//
// p lies within the disk (size), so a read that ends early, also one that
// says "end" and no error, is a read that failed: a connection that was
// closed, a Linux disk that was taken away (the kernel sets its size to 0 and
// answers 0 bytes without an error). Until 2026-12-24 it was taken for the
// end of the disk, and everything after it went over as zeros, in a copy
// that said it went well.
func readFull(d SourceDisk, p []byte, off, size int64, strict bool) (failed []int64, err error) {
	n, err := d.ReadAt(p, off)
	if n == len(p) {
		return nil, nil
	}
	if (err == nil || err == io.EOF) && off+int64(n) >= size {
		for i := n; i < len(p); i++ {
			p[i] = 0
		}
		return nil, nil
	}
	if err == nil || err == io.EOF {
		err = fmt.Errorf("the disk ended after %d of %d bytes, at %d of its %d: %w", n, len(p), off+int64(n), size, io.ErrUnexpectedEOF)
	}
	if strict {
		return nil, &SourceReadError{Offset: off, Err: err}
	}
	all := make([]int64, 0, len(p)/piece+1)
	for o := 0; o < len(p); o += piece {
		all = append(all, off+int64(o))
	}
	return readPieces(d, p, off, size, all), nil
}

// readPieces reads the pieces of p that begin at the given places of the disk
// and returns those that failed, with zeros in p.
func readPieces(d SourceDisk, p []byte, off, size int64, at []int64) (failed []int64) {
	for _, a := range at {
		q := p[a-off:]
		if len(q) > piece {
			q = q[:piece]
		}
		m, _ := d.ReadAt(q, a)
		if m == len(q) {
			continue
		}
		for i := m; i < len(q); i++ {
			q[i] = 0
		}
		if a+int64(m) < size {
			failed = append(failed, a)
		}
	}
	return failed
}

// askSource: does what off is read from still answer? A disk of several
// devices is asked for the one that off lies on. Any other is asked for 4 KiB
// at the block last read in full, and at its start, middle and end: one answer
// and the disk is there.
func (sd *sendDisk) askSource(off int64) PartAnswer {
	if a, ok := sd.src.(PartAsker); ok {
		if r := a.AskPart(off); r.What != "" {
			return r
		}
	}
	spots := make([]int64, 0, 4)
	if g := atomic.LoadInt64(&sd.lastGood); g > 0 {
		spots = append(spots, g-1)
	}
	for _, o := range []int64{0, sd.size / 2 / piece * piece, (sd.size - 1) / piece * piece} {
		if o >= 0 && o < sd.size {
			spots = append(spots, o)
		}
	}
	buf := AlignedBuf(piece)
	var r PartAnswer
	for _, o := range spots {
		want := int64(piece)
		if sd.size-o < want {
			want = sd.size - o
		}
		n, err := sd.src.ReadAt(buf[:want], o)
		if int64(n) == want {
			return PartAnswer{}
		}
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		r.Err = err
	}
	return r
}

// readAgain: pieces of the block at off could not be read. It returns those
// that are bad places of a source that answers, or an error when the source is
// gone or the pass ended meanwhile.
func (s *sender) readAgain(sd *sendDisk, p []byte, off int64, failed []int64) ([]int64, error) {
	began, wait := time.Now(), outageStep
	for {
		r := sd.askSource(failed[0])
		if r.Err == nil {
			// It answers now. Read once more what failed: the outage may have
			// ended between the read and the question. What fails again, with
			// the source answering before and after, is the place itself.
			if failed = readPieces(sd.src, p, off, sd.size, failed); len(failed) == 0 {
				s.outageOver(sd, began)
				return nil, nil
			}
			if r = sd.askSource(failed[0]); r.Err == nil {
				return failed, nil
			}
		}
		if err := sd.failed(); err != nil {
			return nil, err // the pass ended: nobody waits
		}
		if left := outageLimit - time.Since(began); r.Gone || left <= 0 {
			return nil, &SourceGoneError{Disk: sd.idx, Offset: failed[0], PartAnswer: r}
		} else if wait > left {
			wait = left
		}
		s.outageSeen(sd, failed[0], r)
		if !sd.sleep(wait) {
			return nil, sd.failed()
		}
		if wait *= 2; wait > outageStepMax {
			wait = outageStepMax
		}
	}
}

// sleep waits for d, or until the pass ended (false).
func (sd *sendDisk) sleep(d time.Duration) bool {
	for end := time.Now().Add(d); ; {
		if sd.failed() != nil {
			return false
		}
		left := time.Until(end)
		if left <= 0 {
			return true
		}
		if left > 200*time.Millisecond {
			left = 200 * time.Millisecond
		}
		time.Sleep(left)
	}
}

// outageSeen and outageOver say once per outage, whatever the number of
// workers that stand in it, that the source is waited for and that it is back.
func (s *sender) outageSeen(sd *sendDisk, off int64, r PartAnswer) {
	sd.badMu.Lock()
	first := !sd.outage
	sd.outage = true
	sd.badMu.Unlock()
	if !first {
		return
	}
	what := "the source disk"
	if r.What != "" {
		what = r.What
	}
	sd.span.Event(trace.Info, fmt.Sprintf("%s does not answer (disk %d, at offset %d: %v): waiting for it, for %s at the most. Nothing is replaced by zeros", what, sd.idx, off, r.Err, outageLimit),
		map[string]interface{}{"disk": sd.idx, "offset": off, "error": fmt.Sprint(r.Err)})
}

func (s *sender) outageOver(sd *sendDisk, began time.Time) {
	sd.badMu.Lock()
	was := sd.outage
	sd.outage = false
	sd.badMu.Unlock()
	if was {
		d := time.Since(began)
		sd.span.Event(trace.Info, fmt.Sprintf("the source answers again after %s: what could not be read was read again, nothing is missing", d.Round(100*time.Millisecond)),
			map[string]interface{}{"disk": sd.idx, "outage_ms": d.Milliseconds()})
	}
}
