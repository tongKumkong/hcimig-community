package nutanix

// How Prism is asked which regions of a disk changed (or hold data): POST
// v3/data/changed_regions, in parts of the disk, several at a time.
//
//   - An answer about very many regions may be wrong. Users of Nutanix quote
//     an article of its support: above 4,000 changed regions the answer
//     "could be incorrect" on some versions. So an answer with more than half
//     of that is not believed: the part is cut in two and both are asked. It
//     needs no list of versions.
//   - A question about a large disk takes minutes, and one page of it that
//     failed took the whole answer with it: the final copy of a cutover read
//     the whole disk. Now the part that failed is asked again, a smaller one
//     when it took too long, and only a part that stays without an answer is
//     read and compared.
//   - How many questions run at once and how large a part is follow the
//     answers: more and larger while they come quickly, fewer and smaller
//     when Prism refuses or stays silent.
//
// A part without a usable answer counts as changed. That is always safe:
// what is named too much is only read and compared, what is not named is
// never looked at.
//
// Proven on a real Prism Element (AOS 7.3.0.6): one question from the start
// of the disk to its end. That a question may end before the disk does is in
// the documentation and is how other programs ask; a cluster that refuses it,
// or answers for all that follows, is asked in one question, as before.

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/transfer"
)

// crtTune: how the disk is cut and how long an answer is waited for. First
// values, moved by the answers.
type crtTune struct {
	part     int64         // the first parts of a disk
	partMax  int64         // parts do not grow beyond this
	partMin  int64         // nor are they cut below this for their many regions
	partSlow int64         // ... or below this for being slow: reading so little takes no longer than asking again
	regions  int           // the most regions of an answer that is believed
	quick    time.Duration // an answer within this lets more and larger questions follow
	wait     time.Duration // how long the first answers are waited for
	waitMax  time.Duration
	patience time.Duration // how long Prism may answer nothing at all before the rest of the disk is compared
}

func crtDefaults() crtTune {
	return crtTune{part: 16 << 30, partMax: 256 << 30, partMin: 64 << 20, partSlow: 1 << 30, regions: 2000,
		quick: 5 * time.Second, wait: 30 * time.Second, waitMax: 2 * time.Minute, patience: 2 * time.Minute}
}

const (
	crtAtOnce    = 4  // questions at once to begin with
	crtAtOnceMax = 16 // and at the most
	// crtTries: a part that failed so often while others were answered is
	// compared.
	crtTries    = 4
	crtPauseMax = 10 * time.Second // the longest pause after a refusal
)

// crtRegion and crtAnswer: the documented answer of POST
// v3/data/changed_regions.
type crtRegion struct {
	Offset *num   `json:"offset"`
	Length *num   `json:"length"`
	Type   string `json:"region_type"`
}

type crtAnswer struct {
	Regions    []crtRegion `json:"region_list"`
	NextOffset *num        `json:"next_offset"`
	FileSize   *num        `json:"file_size"`
}

// crtMaxPages bounds the pages of one question; a server that keeps
// answering with tiny pages is not followed for ever.
var crtMaxPages = 100000

// ErrNoChangedRegions: the cluster has no changed-regions call.
var ErrNoChangedRegions = errors.New("this Prism version has no changed-regions call (POST v3/data/changed_regions)")

// crtManyError: the answer names more regions than are believed.
type crtManyError struct{ n int }

func (e *crtManyError) Error() string {
	return fmt.Sprintf("changed regions: the answer names %d regions or more, too many to be trusted", e.n)
}

// crtOddError: an answer that cannot be right.
type crtOddError struct{ msg string }

func (e *crtOddError) Error() string { return "changed regions: " + e.msg }

// errCrtNoEnd: the answer goes on behind the end that was asked for. Asked in
// parts, such a cluster would name all that follows with every part.
var errCrtNoEnd = errors.New("the cluster answers for the rest of the disk, whatever end is asked for")

func crtOdd(format string, args ...interface{}) error {
	return &crtOddError{fmt.Sprintf(format, args...)}
}

// crtSaid is how the asking went, for the log.
type crtSaid struct {
	parts   int           // questions that were answered
	most    int           // the most regions in one answer
	slowest time.Duration // the answer that took longest
	failed  int           // questions that failed
	open    int64         // bytes without a usable answer: they are compared
	why     error         // why the last of them has none
}

func (s crtSaid) String() string {
	t := fmt.Sprintf("asked in %d part(s), at most %d region(s) in one answer, the slowest took %s", s.parts, s.most, s.slowest.Round(time.Millisecond))
	if s.failed > 0 {
		t += fmt.Sprintf(", %d question(s) failed", s.failed)
	}
	if s.open > 0 {
		t += fmt.Sprintf("; for %d bytes there is no usable answer (%v): they count as changed", s.open, s.why)
	}
	return t
}

// crtPart is a part of the disk that is asked about.
type crtPart struct {
	start, end int64
	fails      int       // failed so often while others were answered
	failedAt   time.Time // the last time
}

// crtAsk is one question about a disk, in parts.
type crtAsk struct {
	c        *Client
	ctx      context.Context
	cur, ref string
	size     int64
	t        crtTune

	mu        sync.Mutex
	cond      *sync.Cond
	todo      []crtPart     // parts to ask about again
	pos       int64         // from here on the disk was not asked about yet
	part      int64         // how much of it the next question takes
	wait      time.Duration // how long an answer is waited for
	limit     int           // questions at once
	busy      int
	good      int       // answers in a row since limit moved
	pauses    int       // pauses in a row without an answer
	notBefore time.Time // Prism refused: nobody asks before this
	lastOK    time.Time // when Prism last answered
	out       []transfer.Extent
	said      crtSaid
	err       error // ends the whole question
}

// changedRegions asks which regions of the snapshot file cur differ from
// the snapshot file ref, or hold data when ref is "". Both regular regions
// (data written) and zeroed ones (data removed or written as zeros) are
// returned: both have to be read and compared. An error: Prism gave no
// answer for any part, or says that it will not.
func (c *Client) changedRegions(ctx context.Context, cur, ref string, size int64) ([]transfer.Extent, crtSaid, error) {
	t := c.crt
	if c.crtDead.Load() {
		t.patience /= 8 // it answered nothing just now: another disk does not wait as long again
	}
	a := &crtAsk{c: c, cur: cur, ref: ref, size: size, t: t, part: t.part, wait: t.wait, limit: crtAtOnce, lastOK: time.Now()}
	a.cond = sync.NewCond(&a.mu)
	err := errCrtNoEnd
	if !c.crtWhole.Load() {
		err = a.run(ctx)
	}
	if err == errCrtNoEnd || IsStatus(err, 400, 422) && a.said.parts == 0 && size > t.part {
		// Refused for a part of the disk: ask the way that was proven.
		if err == errCrtNoEnd {
			c.crtWhole.Store(true)
		}
		c.logf("nutanix: no changed regions for a part of a disk (%v); asking about the whole disk in one question", err)
		t0 := time.Now()
		a.ctx = ctx
		ext, n, werr := a.ask(crtPart{end: size}, c.callTimeout)
		if werr == nil {
			return joinExtents(ext), crtSaid{parts: 1, most: n, slowest: time.Since(t0)}, nil
		}
		err = werr
	}
	if err != nil {
		if IsStatus(err, 404, 405, 501) {
			return nil, a.said, fmt.Errorf("%w: %v", ErrNoChangedRegions, err)
		}
		var odd *crtOddError
		var many *crtManyError
		if errors.As(err, &odd) || errors.As(err, &many) {
			return nil, a.said, err
		}
		return nil, a.said, fmt.Errorf("changed regions: %w", err)
	}
	return joinExtents(a.out), a.said, nil
}

// run asks about the whole disk; it returns when every part has its answer
// or is given up.
func (a *crtAsk) run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	a.ctx = ctx
	go func() {
		<-ctx.Done()
		a.wake()
	}()
	var wg sync.WaitGroup
	for i := 0; i < crtAtOnceMax; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				p, wait, ok := a.take()
				if !ok {
					return
				}
				t0 := time.Now()
				ext, n, err := a.ask(p, wait)
				for i := 0; i < signInTries && IsStatus(err, 401) && a.c.signInAgain(ctx, t0); i++ {
					t0 = time.Now()
					ext, n, err = a.ask(p, wait)
				}
				a.done(p, ext, n, time.Since(t0), err)
			}
		}()
	}
	wg.Wait()
	if a.err != nil {
		return a.err
	}
	if a.said.parts == 0 {
		return a.said.why
	}
	return nil
}

// wake has those that wait look again. With the lock: one that has just
// looked and does not wait yet would not hear it, and would wait for ever.
func (a *crtAsk) wake() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cond.Broadcast()
}

// take waits for a part to ask about; false: there is none left.
func (a *crtAsk) take() (crtPart, time.Duration, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		if a.err == nil && a.ctx.Err() != nil {
			a.err = a.ctx.Err()
		}
		none := len(a.todo) == 0 && a.pos >= a.size
		if a.err != nil || none && a.busy == 0 {
			return crtPart{}, 0, false
		}
		if !none && a.busy < a.limit && !time.Now().Before(a.notBefore) {
			break
		}
		a.cond.Wait()
	}
	a.busy++
	if n := len(a.todo); n > 0 {
		p := a.todo[n-1]
		a.todo = a.todo[:n-1]
		return p, a.wait, true
	}
	p := crtPart{start: a.pos, end: a.pos + a.part}
	if p.end > a.size {
		p.end = a.size
	}
	a.pos = p.end
	return p, a.wait, true
}

// ask asks about one part, page by page: its regions, and how many the
// answer named.
func (a *crtAsk) ask(p crtPart, wait time.Duration) ([]transfer.Extent, int, error) {
	var ext []transfer.Extent
	n, start := 0, p.start
	for page := 0; start < p.end; page++ {
		if page >= crtMaxPages {
			return nil, 0, crtOdd("still not at %d after %d pages (at offset %d)", p.end, page, start)
		}
		body := mustJSON(map[string]interface{}{
			"snapshot_file_path":           a.cur,
			"reference_snapshot_file_path": a.ref,
			"start_offset":                 start,
			"end_offset":                   p.end,
		})
		var ans crtAnswer
		ctx, cancel := context.WithTimeout(a.ctx, wait)
		_, err := a.c.callOnce(ctx, "POST", v3Base, "/data/changed_regions", nil, body, &ans)
		cancel()
		if err != nil {
			return nil, 0, err
		}
		if ans.FileSize != nil && int64(*ans.FileSize) != a.size {
			return nil, 0, fmt.Errorf("the snapshot file is %d bytes (file_size) but the disk is %d bytes", int64(*ans.FileSize), a.size)
		}
		if ans.Regions == nil && ans.NextOffset == nil && ans.FileSize == nil {
			return nil, 0, crtOdd("the answer for %d-%d has no region_list, no next_offset and no file_size", start, p.end)
		}
		if l := len(ans.Regions); l > 0 && ans.Regions[l-1].Offset != nil && int64(*ans.Regions[l-1].Offset) > p.end+a.t.partMin {
			return nil, 0, errCrtNoEnd // not one that only rounds the end up
		}
		if n += len(ans.Regions); n > a.t.regions {
			// Counted over the pages: the first was a question about all.
			return nil, 0, &crtManyError{n}
		}
		pos := int64(0) // where the regions of this page end so far
		for i, r := range ans.Regions {
			if r.Offset == nil || r.Length == nil {
				return nil, 0, crtOdd("region %d of the page at %d has no offset or length", i, start)
			}
			off, end := int64(*r.Offset), int64(*r.Offset)+int64(*r.Length)
			switch strings.ToUpper(strings.TrimSpace(r.Type)) {
			case "REGULAR", "ZEROED", "ZERO", "ZEROES", "ZEROS", "":
			default:
				return nil, 0, crtOdd("unknown region type %q at offset %d", r.Type, off)
			}
			if end <= off || off < pos || end <= start || end > a.size {
				return nil, 0, crtOdd("region %d-%d of the page at %d does not fit (the regions so far end at %d, the disk at %d)", off, end, start, pos, a.size)
			}
			pos = end
			// Kept whole, also where it reaches out of the part: that the
			// answer about the neighbour names the rest again is nowhere
			// said. What both name counts once (joinExtents).
			ext = append(ext, transfer.Extent{Offset: off, Length: end - off})
		}
		if ans.NextOffset == nil || int64(*ans.NextOffset) >= p.end {
			break // the answer covers the rest of the part
		}
		next := int64(*ans.NextOffset)
		if next <= start || next < pos {
			return nil, 0, crtOdd("the page at %d gives next_offset %d (regions up to %d); the pages do not add up", start, next, pos)
		}
		start = next
	}
	return ext, n, nil
}

// done takes the answer to one part.
func (a *crtAsk) done(p crtPart, ext []transfer.Extent, n int, took time.Duration, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer a.cond.Broadcast()
	a.busy--
	if a.err != nil {
		return
	}
	now := time.Now()
	var many *crtManyError
	var odd *crtOddError
	switch {
	case err == nil:
		a.lastOK, a.pauses = now, 0
		a.c.crtDead.Store(false)
		a.out = append(a.out, ext...)
		a.said.parts++
		if n > a.said.most {
			a.said.most = n
		}
		if took > a.said.slowest {
			a.said.slowest = took
		}
		if took >= a.t.quick {
			return
		}
		if n < a.t.regions/4 && p.end-p.start >= a.part && a.part < a.t.partMax {
			a.part *= 2
		}
		if a.good++; a.good >= a.limit && a.limit < crtAtOnceMax {
			a.limit++
			a.good = 0
		}
	case errors.As(err, &many):
		a.lastOK, a.pauses = now, 0
		if p.end-p.start <= a.t.partMin {
			a.giveUp(p, err)
			return
		}
		a.cut(p)
	case a.ctx.Err() != nil:
		a.err = a.ctx.Err()
	case errors.As(err, &odd):
		a.lastOK = now
		a.said.failed++
		if p.fails++; p.fails >= 2 {
			a.giveUp(p, err)
			return
		}
		a.todo = append(a.todo, p)
	case !transient(err):
		a.err = err
	default:
		a.failed(p, now, err)
	}
}

// failed: Prism refused or stayed silent. a.mu held.
func (a *crtAsk) failed(p crtPart, now time.Time, err error) {
	if a.said.failed == 0 {
		a.c.logf("nutanix: changed regions: %v; asking again, for up to %s without any answer", err, a.t.patience)
	}
	a.said.failed++
	if a.lastOK.After(p.failedAt) {
		p.fails++
	}
	p.failedAt = now
	if a.limit /= 2; a.limit < 1 {
		a.limit = 1
	}
	a.good = 0
	if now.Sub(a.lastOK) >= a.t.patience {
		// Nothing answers: the rest is not asked about any more.
		a.c.crtDead.Store(true)
		a.giveUp(p, err)
		for _, q := range a.todo {
			a.giveUp(q, err)
		}
		a.todo = nil
		if a.pos < a.size {
			a.giveUp(crtPart{start: a.pos, end: a.size}, err)
			a.pos = a.size
		}
		return
	}
	if p.fails >= crtTries {
		a.giveUp(p, err)
		return
	}
	if errors.Is(err, context.DeadlineExceeded) || IsStatus(err, 408, 504) {
		if a.wait *= 2; a.wait > a.t.waitMax {
			a.wait = a.t.waitMax
		}
		if p.end-p.start > a.t.partSlow {
			a.cut(p)
		} else {
			a.todo = append(a.todo, p)
		}
		return
	}
	a.todo = append(a.todo, p)
	if !now.Before(a.notBefore) { // else a question of the same moment set the pause
		pause := a.c.backoff << uint(a.pauses)
		if pause > crtPauseMax {
			pause = crtPauseMax
		} else {
			a.pauses++
		}
		a.notBefore = now.Add(pause)
		time.AfterFunc(pause, a.wake)
	}
}

// cut asks about the two halves of p instead, and about no larger part of
// the rest of the disk for now. a.mu held.
func (a *crtAsk) cut(p crtPart) {
	const align = 1 << 20 // the cluster stores in extents of 1 MiB
	half := ((p.end-p.start)/2 + align - 1) / align * align
	a.todo = append(a.todo, crtPart{start: p.start + half, end: p.end}, crtPart{start: p.start, end: p.start + half})
	if half < a.part {
		a.part = half
	}
	if a.part < a.t.partMin {
		a.part = a.t.partMin
	}
}

// giveUp: no usable answer for p; all of it counts as changed. a.mu held.
func (a *crtAsk) giveUp(p crtPart, err error) {
	a.out = append(a.out, transfer.Extent{Offset: p.start, Length: p.end - p.start})
	a.said.open += p.end - p.start
	a.said.why = err
}

// joinExtents puts the regions of all parts in order and joins those that
// touch or overlap.
func joinExtents(ext []transfer.Extent) []transfer.Extent {
	sort.Slice(ext, func(i, j int) bool { return ext[i].Offset < ext[j].Offset })
	var out []transfer.Extent
	for _, e := range ext {
		if l := len(out); l > 0 && out[l-1].Offset+out[l-1].Length >= e.Offset {
			if n := e.Offset + e.Length - out[l-1].Offset; n > out[l-1].Length {
				out[l-1].Length = n
			}
			continue
		}
		out = append(out, e)
	}
	return out
}
