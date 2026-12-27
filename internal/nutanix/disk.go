package nutanix

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Disk is one VM disk, read from its temporary image through v3 GET
// /images/{uuid}/file. It implements transfer.SourceDisk. Reads use HTTP
// Range requests with read-ahead; a server that ignores Range is detected
// on the first request and read as one forward stream instead.
type Disk struct {
	c         *Client
	s         *Session
	info      inventory.Disk
	imageUUID string
	imageName string
	url       string
	size      int64

	// For changed regions (changes.go): the snapshot this pass reads, the
	// disk's file path in it, bus.index and the VM's own vmdisk uuid.
	snapUUID   string
	snapPath   string
	key        string
	liveVMDisk string

	// Protection-domain route (pd.go): delta is set once ChangedSince gave
	// the regions of this pass, so the regions that hold data are not asked
	// too; alloc is that answer (Allocated).
	delta     atomic.Bool
	allocOnce sync.Once
	alloc     []transfer.Extent
	allocOK   bool

	// blk: the disk is read over iSCSI (vg.go) instead of the image.
	blk interface {
		ReadAt(p []byte, off int64) (int, error)
	}

	mode  int32           // 0 ranged, 1 streaming
	_     [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	reads int64

	raMu sync.Mutex
	ra   map[int64]*raChunk

	stMu sync.Mutex
	st   *stream
}

var _ transfer.SourceDisk = (*Disk)(nil)
var _ transfer.StrictReader = (*Disk)(nil)
var _ transfer.Ranger = (*Disk)(nil)

// ReadErrorsFatal: this disk is read over a network; a read that fails is
// not a damaged sector, so the pass stops instead of sending zeros.
func (d *Disk) ReadErrorsFatal() bool { return true }

// readAhead can be turned off (tests that count requests do so).
var readAhead = true

const (
	raSize  = 8 << 20 // bytes fetched by one ranged request
	raAhead = 3       // chunks fetched ahead of the reader
	raKeep  = 10      // chunks kept in memory (80 MiB per disk)

	stChunk  = 1 << 20 // unit of the streaming window
	stWindow = 64      // chunks kept behind the stream position (64 MiB)
	stPiece  = 4 << 20 // largest piece of one ReadAt served from the stream
)

// tunable in tests
var streamWindow = stWindow

type raChunk struct {
	buf  []byte
	err  error
	done chan struct{}
}

// ErrClosed is returned by reads after the session was closed.
var ErrClosed = errors.New("nutanix: session is closed (the temporary images were removed)")

// errRangeIgnored: the server answered a ranged request with 200 and the
// whole image. The reader switches to streaming; it never returns those
// bytes as the range.
var errRangeIgnored = errors.New("the server ignored the HTTP Range header (200 with the whole image instead of 206)")

// Info describes the disk.
func (d *Disk) Info() inventory.Disk { return d.info }

// ImageUUID is the uuid of the temporary image being read.
func (d *Disk) ImageUUID() string { return d.imageUUID }

// ImageName is the name of the temporary image being read.
func (d *Disk) ImageName() string { return d.imageName }

// Ranged reports whether the server honours HTTP Range for this image.
func (d *Disk) Ranged() bool { return !d.streaming() }

func (d *Disk) streaming() bool { return atomic.LoadInt32(&d.mode) == 1 }

func (d *Disk) closed() bool { return d.s != nil && atomic.LoadInt32(&d.s.closed) != 0 }

func (d *Disk) sessionCtx() context.Context {
	if d.s != nil && d.s.ctx != nil {
		return d.s.ctx
	}
	return context.Background()
}

func (d *Disk) shownPath() string { return "v3/images/" + d.imageUUID + "/file" }

func (d *Disk) get(ctx context.Context, rng string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", d.url, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(d.c.cfg.User, d.c.cfg.Password)
	req.Header.Set("Accept", "application/octet-stream")
	req.Header.Set("Accept-Encoding", "identity") // ranges are of the image itself; lists travel packed
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	return d.c.hc.Do(req)
}

func (d *Disk) httpErr(resp *http.Response, rng string) *APIError {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	p := d.shownPath()
	if rng != "" {
		p += " (" + rng + ")"
	}
	return &APIError{Method: "GET", Path: p, Status: resp.StatusCode, Message: errorMessage(b)}
}

// probe makes the first read of the image: it proves the download works,
// that the sizes agree, and whether Range is honoured.
func (d *Disk) probe(ctx context.Context) error {
	n := int64(raSize)
	if n > d.size {
		n = d.size
	}
	rng := fmt.Sprintf("bytes=0-%d", n-1)
	start := time.Now()
	var last error
	for attempt := 0; ; attempt++ {
		if attempt > 0 {
			if attempt > d.c.retries || !sleepCtx(ctx, d.c.backoff<<uint(attempt-1)) {
				break
			}
		}
		rctx, cancel := context.WithCancel(ctx)
		resp, err := d.get(rctx, rng)
		if err != nil {
			cancel()
			last = &APIError{Method: "GET", Path: d.shownPath(), Err: err}
			d.c.traceCall("GET", d.shownPath(), nil, 0, start, last.Error())
			if !transient(last) {
				return last
			}
			continue
		}
		d.c.traceCall("GET", d.shownPath(), nil, resp.StatusCode, start, "")
		switch resp.StatusCode {
		case 206:
			buf := make([]byte, n)
			err := d.readRangeBody(resp, 0, buf)
			resp.Body.Close()
			cancel()
			if err != nil {
				var ae *APIError
				if errors.As(err, &ae) && transient(err) {
					last = err
					continue
				}
				return err
			}
			c := &raChunk{buf: buf, done: make(chan struct{})}
			close(c.done)
			d.raMu.Lock()
			d.ra = map[int64]*raChunk{0: c}
			d.raMu.Unlock()
			atomic.AddInt64(&d.reads, 1)
			d.c.noteRead(d.imageName, 0, int(n), time.Since(start), nil, false)
			return nil
		case 200:
			if resp.ContentLength >= 0 && resp.ContentLength != d.size {
				resp.Body.Close()
				cancel()
				return fmt.Errorf("the image download is %d bytes (Content-Length) but the disk is %d bytes in the VM configuration", resp.ContentLength, d.size)
			}
			d.c.logf("nutanix: image %q: %v; reading it as one forward stream", d.imageName, errRangeIgnored)
			if tl := d.c.cfg.Trace; tl != nil {
				tl.Event(trace.Warn, "nutanix.read", fmt.Sprintf("image %s: %v; reading it as one forward stream", d.imageName, errRangeIgnored),
					trace.F{"image": d.imageName, "path": d.shownPath()})
			}
			st := d.newStream()
			st.body, st.cancel, st.knownLen = resp.Body, cancel, resp.ContentLength >= 0
			d.stMu.Lock()
			d.st = st
			d.stMu.Unlock()
			atomic.StoreInt32(&d.mode, 1)
			return nil
		default:
			e := d.httpErr(resp, rng)
			resp.Body.Close()
			cancel()
			if resp.StatusCode == 404 {
				e.Message = strings.TrimSpace(e.Message + " (the image is not visible through the v3 API at this address)")
			}
			if resp.StatusCode == 416 {
				e.Message = strings.TrimSpace(e.Message + fmt.Sprintf(" (the image is smaller than the %d-byte disk?)", d.size))
			}
			last = e
			if !transientStatus(resp.StatusCode) {
				return e
			}
		}
	}
	if ctx.Err() != nil {
		return fmt.Errorf("interrupted while checking the image download: %w", ctx.Err())
	}
	if last == nil {
		last = ctxErr(ctx)
	}
	return fmt.Errorf("giving up after %d attempts: %w", d.c.retries+1, last)
}

// readRangeBody checks a 206 answer for [off, off+len(buf)) and reads it.
func (d *Disk) readRangeBody(resp *http.Response, off int64, buf []byte) error {
	end := off + int64(len(buf)) - 1
	a, b, t, err := parseContentRange(resp.Header.Get("Content-Range"))
	if err != nil {
		return err
	}
	if a != off || b != end {
		return fmt.Errorf("the server returned bytes %d-%d for a request of %d-%d; refusing to read the wrong data", a, b, off, end)
	}
	if t >= 0 && t != d.size {
		return fmt.Errorf("the image is %d bytes (Content-Range) but the disk is %d bytes in the VM configuration", t, d.size)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != int64(len(buf)) {
		return fmt.Errorf("the server sent Content-Length %d for a %d-byte range", resp.ContentLength, len(buf))
	}
	if _, err := io.ReadFull(resp.Body, buf); err != nil {
		return &APIError{Method: "GET", Path: d.shownPath(), Status: 206, Err: fmt.Errorf("reading the response body: %w", err)}
	}
	return nil
}

// getRange reads exactly len(buf) bytes at off with one ranged request,
// retrying transient failures.
func (d *Disk) getRange(off int64, buf []byte) error {
	ctx := d.sessionCtx()
	end := off + int64(len(buf)) - 1
	rng := fmt.Sprintf("bytes=%d-%d", off, end)
	start := time.Now()
	var err error
	for attempt := 0; ; attempt++ {
		var retry bool
		retry, err = d.rangeOnce(ctx, rng, off, buf)
		if err == nil || !retry || attempt >= d.c.retries || ctx.Err() != nil {
			if err != nil && retry && attempt > 0 {
				err = fmt.Errorf("giving up after %d attempts: %w", attempt+1, err)
			}
			break
		}
		d.c.logf("nutanix: image %q: reading bytes %d-%d: %v (retry %d)", d.imageName, off, end, err, attempt+1)
		if !sleepCtx(ctx, d.c.backoff<<uint(attempt)) {
			break
		}
	}
	if ctx.Err() != nil && d.closed() {
		err = ErrClosed
	}
	if !errors.Is(err, errRangeIgnored) && !errors.Is(err, ErrClosed) {
		d.c.noteRead(d.imageName, off, len(buf), time.Since(start), err, false)
	}
	return err
}

func (d *Disk) rangeOnce(ctx context.Context, rng string, off int64, buf []byte) (retry bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, d.c.readTimeout)
	defer cancel()
	resp, err := d.get(ctx, rng)
	if err != nil {
		e := &APIError{Method: "GET", Path: d.shownPath() + " (" + rng + ")", Err: err}
		return transient(e), e
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 206:
		err := d.readRangeBody(resp, off, buf)
		var ae *APIError
		return err != nil && errors.As(err, &ae) && transient(err), err
	case 200:
		return false, errRangeIgnored
	default:
		e := d.httpErr(resp, rng)
		return transientStatus(resp.StatusCode), e
	}
}

// parseContentRange reads "bytes a-b/total" (total may be "*" -> -1).
func parseContentRange(s string) (a, b, total int64, err error) {
	bad := fmt.Errorf("206 response with an unusable Content-Range %q", s)
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "bytes ") {
		return 0, 0, 0, bad
	}
	s = strings.TrimSpace(s[6:])
	slash := strings.IndexByte(s, '/')
	dash := strings.IndexByte(s, '-')
	if slash < 0 || dash < 0 || dash > slash {
		return 0, 0, 0, bad
	}
	if a, err = strconv.ParseInt(s[:dash], 10, 64); err != nil {
		return 0, 0, 0, bad
	}
	if b, err = strconv.ParseInt(s[dash+1:slash], 10, 64); err != nil {
		return 0, 0, 0, bad
	}
	if s[slash+1:] == "*" {
		return a, b, -1, nil
	}
	if total, err = strconv.ParseInt(s[slash+1:], 10, 64); err != nil {
		return 0, 0, 0, bad
	}
	return a, b, total, nil
}

// switchToStream is called when a ranged request came back as 200 after
// the first read had worked: from now on the image is streamed.
func (d *Disk) switchToStream() *stream {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	if d.st == nil {
		d.st = d.newStream()
		d.c.logf("nutanix: image %q: %v on a later request; switching to one forward stream", d.imageName, errRangeIgnored)
		if tl := d.c.cfg.Trace; tl != nil {
			tl.Event(trace.Warn, "nutanix.read", fmt.Sprintf("image %s: %v on a later request; switching to one forward stream", d.imageName, errRangeIgnored),
				trace.F{"image": d.imageName, "path": d.shownPath()})
		}
	}
	atomic.StoreInt32(&d.mode, 1)
	return d.st
}

func (d *Disk) stream() *stream {
	d.stMu.Lock()
	defer d.stMu.Unlock()
	return d.st
}

// chunk returns read-ahead chunk idx, starting its download if needed.
func (d *Disk) chunk(idx int64) *raChunk {
	d.raMu.Lock()
	defer d.raMu.Unlock()
	if d.ra == nil {
		d.ra = map[int64]*raChunk{}
	}
	if c := d.ra[idx]; c != nil {
		return c
	}
	if len(d.ra) >= raKeep {
		for k, c := range d.ra {
			select {
			case <-c.done:
				if k < idx-1 || k > idx+raAhead+1 {
					delete(d.ra, k)
				}
			default:
			}
		}
	}
	start := idx * raSize
	n := int64(raSize)
	if start+n > d.size {
		n = d.size - start
	}
	c := &raChunk{done: make(chan struct{})}
	d.ra[idx] = c
	go func() {
		defer close(c.done)
		buf := make([]byte, n)
		atomic.AddInt64(&d.reads, 1)
		err := d.getRange(start, buf)
		if errors.Is(err, errRangeIgnored) {
			err = d.switchToStream().readAt(buf, start)
		}
		if err != nil {
			c.err = err
			return
		}
		c.buf = buf
	}()
	return c
}

// ReadAt reads [off, off+len(p)) of the image. It is safe for concurrent
// use.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	if d.closed() {
		return 0, ErrClosed
	}
	if off < 0 {
		return 0, fmt.Errorf("nutanix: negative offset %d", off)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= d.size {
		return 0, io.EOF
	}
	if d.blk != nil {
		return d.readBlock(p, off)
	}
	n := int64(len(p))
	var eof error
	if off+n > d.size {
		n = d.size - off
		eof = io.EOF
	}
	wrap := func(done int64, err error) (int, error) {
		if d.closed() {
			return int(done), ErrClosed
		}
		return int(done), fmt.Errorf("nutanix: disk %s (image %q): %w", d.info.Name, d.imageName, err)
	}
	if d.streaming() {
		st := d.stream()
		// A piece must fit in the window kept behind the stream position.
		piece := int64(stPiece)
		if w := int64(streamWindow-1) * stChunk; w < piece {
			piece = w
		}
		if piece < stChunk {
			piece = stChunk
		}
		for done := int64(0); done < n; {
			k := n - done
			if k > piece {
				k = piece
			}
			if err := st.readAt(p[done:done+k], off+done); err != nil {
				return wrap(done, err)
			}
			done += k
		}
		return int(n), eof
	}
	if !readAhead {
		atomic.AddInt64(&d.reads, 1)
		err := d.getRange(off, p[:n])
		if errors.Is(err, errRangeIgnored) {
			return d.ReadAt(p, off) // now streaming
		}
		if err != nil {
			return wrap(0, err)
		}
		return int(n), eof
	}
	done := int64(0)
	for done < n {
		pos := off + done
		idx := pos / raSize
		c := d.chunk(idx)
		for a := int64(1); a <= raAhead && (idx+a)*raSize < d.size; a++ {
			d.chunk(idx + a)
		}
		<-c.done
		if c.err != nil {
			d.raMu.Lock()
			if d.ra[idx] == c {
				delete(d.ra, idx)
			}
			d.raMu.Unlock()
			return wrap(done, c.err)
		}
		if d.closed() {
			return int(done), ErrClosed
		}
		done += int64(copy(p[done:n], c.buf[pos-idx*raSize:]))
	}
	return int(n), eof
}

func (d *Disk) close() {
	d.raMu.Lock()
	d.ra = nil
	d.raMu.Unlock()
	if st := d.stream(); st != nil {
		st.close()
	}
}

// ---------------------------------------------------------------------------
// Streaming fallback for a server that ignores Range.

// stream reads the image front to back over one GET. The copy engine reads
// mostly in increasing order with a few workers, so the last streamWindow
// MiB stay in memory and slightly out-of-order reads are served from them.
// A read behind the window restarts the download from the beginning (there
// is no other way to get at earlier bytes when Range is ignored), as does a
// broken connection.
type stream struct {
	d        *Disk
	mu       sync.Mutex
	body     io.ReadCloser
	cancel   context.CancelFunc
	knownLen bool // the response had Content-Length (= size, checked)
	pos      int64
	lo       int64 // lowest offset still in the window
	win      map[int64][]byte
	restarts int
	closed   int32
	base     context.Context // parent of every request of the stream
	stop     context.CancelFunc
}

func (d *Disk) newStream() *stream {
	st := &stream{d: d, win: map[int64][]byte{}}
	st.base, st.stop = context.WithCancel(d.sessionCtx())
	return st
}

func (st *stream) drop() {
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	if st.body != nil {
		st.body.Close()
		st.body = nil
	}
}

func (st *stream) close() {
	// Not under mu: a reader blocked in Read holds it. Cancelling the
	// stream's context makes that Read return.
	atomic.StoreInt32(&st.closed, 1)
	st.stop()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.drop()
	st.win = map[int64][]byte{}
}

func (st *stream) isClosed() bool { return atomic.LoadInt32(&st.closed) != 0 }

// restart starts the download again from byte 0.
func (st *stream) restart(why string) {
	d := st.d
	st.drop()
	st.pos, st.lo, st.win = 0, 0, map[int64][]byte{}
	st.restarts++
	d.c.noteRead(d.imageName, 0, 0, 0, nil, true)
	d.c.logf("nutanix: image %q: %s; restarting the download from the beginning (restart %d)", d.imageName, why, st.restarts)
	if tl := d.c.cfg.Trace; tl != nil {
		tl.Event(trace.Warn, "nutanix.read", fmt.Sprintf("image %s: %s; restarting the stream from the beginning", d.imageName, why),
			trace.F{"image": d.imageName, "restarts": st.restarts})
	}
}

func (st *stream) open() error {
	d := st.d
	ctx, cancel := context.WithCancel(st.base)
	start := time.Now()
	resp, err := d.get(ctx, "")
	if err != nil {
		cancel()
		e := &APIError{Method: "GET", Path: d.shownPath(), Err: err}
		d.c.traceCall("GET", d.shownPath(), nil, 0, start, e.Error())
		return e
	}
	d.c.traceCall("GET", d.shownPath(), nil, resp.StatusCode, start, "")
	if resp.StatusCode != 200 {
		e := d.httpErr(resp, "")
		resp.Body.Close()
		cancel()
		return e
	}
	if resp.ContentLength >= 0 && resp.ContentLength != d.size {
		resp.Body.Close()
		cancel()
		return &sizeErr{fmt.Errorf("the image download is %d bytes (Content-Length) but the disk is %d bytes in the VM configuration", resp.ContentLength, d.size)}
	}
	st.body, st.cancel, st.knownLen = resp.Body, cancel, resp.ContentLength >= 0
	return nil
}

// fill reads the next window chunk from the body, with an idle timeout.
func (st *stream) fill() error {
	d := st.d
	n := int64(stChunk)
	if st.pos+n > d.size {
		n = d.size - st.pos
	}
	buf := make([]byte, n)
	cancel := st.cancel
	idle := time.AfterFunc(d.c.readTimeout, func() {
		if cancel != nil {
			cancel()
		}
	})
	t0 := time.Now()
	got, err := io.ReadFull(st.body, buf)
	stalled := !idle.Stop()
	if err != nil {
		if stalled {
			err = fmt.Errorf("no data for %v: %w", d.c.readTimeout, err)
		}
		if (err == io.ErrUnexpectedEOF || err == io.EOF) && !st.knownLen {
			return &sizeErr{fmt.Errorf("the image download ended after %d bytes but the disk is %d bytes in the VM configuration", st.pos+int64(got), d.size)}
		}
		d.c.noteRead(d.imageName, st.pos, int(n), time.Since(t0), err, false)
		return err
	}
	d.c.noteRead(d.imageName, st.pos, int(n), time.Since(t0), nil, false)
	idx := st.pos / stChunk
	st.win[idx] = buf
	st.pos += n
	if w := int64(streamWindow); idx >= w {
		delete(st.win, idx-w)
		st.lo = (idx - w + 1) * stChunk
	}
	if st.pos == d.size && !st.knownLen {
		// Without Content-Length, make sure the image is not longer.
		var one [1]byte
		if k, _ := st.body.Read(one[:]); k > 0 {
			return &sizeErr{fmt.Errorf("the image download is longer than the %d-byte disk in the VM configuration", d.size)}
		}
	}
	return nil
}

type sizeErr struct{ error }

func (e *sizeErr) Unwrap() error { return e.error }

func (st *stream) readAt(p []byte, off int64) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	d := st.d
	end := off + int64(len(p))
	if off < st.lo {
		st.restart(fmt.Sprintf("read at offset %d is behind the kept window (which starts at %d)", off, st.lo))
	}
	fails := 0
	for st.pos < end {
		if st.isClosed() || d.closed() {
			return ErrClosed
		}
		var err error
		if st.body == nil {
			err = st.open()
		}
		if err == nil {
			err = st.fill()
		}
		if err == nil {
			continue
		}
		if st.isClosed() || d.closed() {
			return ErrClosed
		}
		var se *sizeErr
		if errors.As(err, &se) || !transient(asAPI(err)) || d.sessionCtx().Err() != nil {
			st.drop()
			return err
		}
		fails++
		if fails > d.c.retries {
			st.drop()
			return fmt.Errorf("giving up after %d attempts: %w", fails, err)
		}
		at := st.pos
		st.restart(fmt.Sprintf("the download broke at offset %d (%v)", at, err))
		if !sleepCtx(d.sessionCtx(), d.c.backoff<<uint(fails-1)) {
			return ErrClosed
		}
	}
	for q := off; q < end; {
		idx := q / stChunk
		c, ok := st.win[idx]
		if !ok {
			return fmt.Errorf("internal error: chunk %d of the stream window is missing (window starts at %d, position %d)", idx, st.lo, st.pos)
		}
		k := copy(p[q-off:], c[q-idx*stChunk:])
		if k == 0 {
			return fmt.Errorf("internal error: empty copy from the stream window at offset %d", q)
		}
		q += int64(k)
	}
	return nil
}

// asAPI makes body read errors count as transient (a broken connection).
func asAPI(err error) error {
	var ae *APIError
	if errors.As(err, &ae) {
		return err
	}
	return &APIError{Method: "GET", Path: "stream", Err: err}
}
