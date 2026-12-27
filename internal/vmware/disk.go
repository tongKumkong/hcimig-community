package vmware

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// parseDSPath splits "[datastore1] dir/name.vmdk".
func parseDSPath(p string) (ds, rel string, err error) {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "[") {
		return "", "", fmt.Errorf("not a datastore path: %q", p)
	}
	i := strings.IndexByte(p, ']')
	if i < 0 {
		return "", "", fmt.Errorf("not a datastore path: %q", p)
	}
	ds = p[1:i]
	rel = strings.TrimLeft(strings.TrimSpace(p[i+1:]), "/")
	if ds == "" || rel == "" {
		return "", "", fmt.Errorf("not a datastore path: %q", p)
	}
	return ds, rel, nil
}

// escapeSegment percent-encodes everything except RFC 3986 unreserved
// characters, so spaces, '+', '&', '#', '%' and non-ASCII names survive
// any server-side decoding.
func escapeSegment(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-' || ch == '.' || ch == '_' || ch == '~' {
			b.WriteByte(ch)
		} else {
			fmt.Fprintf(&b, "%%%02X", ch)
		}
	}
	return b.String()
}

// folderURL is the /folder URL of a file on a datastore.
func (c *Client) folderURL(dcPath, ds, rel string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		segs[i] = escapeSegment(s)
	}
	q := "dcPath=" + escapeSegment(dcPath) + "&dsName=" + escapeSegment(ds)
	return c.base + "/folder/" + strings.Join(segs, "/") + "?" + q
}

type class int

const (
	clsOK class = iota
	clsAuth
	clsTransient
	clsFatal
)

// withRetry runs one HTTP attempt function, logging in again on 401/403
// and retrying transient failures with exponential backoff.
func (c *Client) withRetry(what string, f func(ctx context.Context) (class, error)) error {
	return c.withRetryStop(what, nil, f)
}

// withRetryStop is withRetry for the reads of a pass: when stop is closed
// (the pass was stopped or paused and its session closed, the snapshot
// going away) the attempt in flight is cancelled and no retry follows; it
// ends at once and quietly with ErrClosed. The lab, release 145: reads
// kept retrying against the removed snapshot for 20 s after the pause
// ("HTTP 500 (retry 1..5)", then warnings that they gave up).
func (c *Client) withRetryStop(what string, stop <-chan struct{}, f func(ctx context.Context) (class, error)) error {
	reauthed := false
	for attempt := 0; ; attempt++ {
		gen := c.generation()
		base, bcancel := ctxTimeout(c.readTimeout)
		ctx, cancel := stopCtx(base, stop)
		cls, err := f(ctx)
		cancel()
		bcancel()
		if cls != clsOK && stopped(stop) {
			return ErrClosed
		}
		switch cls {
		case clsOK:
			return nil
		case clsAuth:
			if !reauthed {
				reauthed = true
				lctx, lcancel := ctxTimeout(c.readTimeout)
				lerr := c.relogin(lctx, gen)
				lcancel()
				if lerr != nil {
					return fmt.Errorf("%s: %v; logging in again failed: %w", what, err, lerr)
				}
				attempt--
				continue
			}
			return fmt.Errorf("%s: %w (still refused after logging in again: %s)", what, err, folderRights)
		case clsTransient:
			if attempt < c.retries {
				c.logf("vmware: %s: %v (retry %d)", what, err, attempt+1)
				sctx, scancel := stopCtx(context.Background(), stop)
				slept := sleepCtx(sctx, c.backoff<<uint(attempt))
				scancel()
				if slept {
					continue
				}
				if stopped(stop) {
					return ErrClosed
				}
			}
			return fmt.Errorf("%s: giving up after %d attempts: %w", what, attempt+1, err)
		default:
			return fmt.Errorf("%s: %w", what, err)
		}
	}
}

// stopCtx: parent, also cancelled when stop is closed (nil: never).
func stopCtx(parent context.Context, stop <-chan struct{}) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	if stop != nil {
		go func() {
			select {
			case <-stop:
				cancel()
			case <-ctx.Done():
			}
		}()
	}
	return ctx, cancel
}

// stopped: stop is closed.
func stopped(stop <-chan struct{}) bool {
	if stop == nil {
		return false
	}
	select {
	case <-stop:
		return true
	default:
		return false
	}
}

func classifyStatus(code int) class {
	switch {
	case code == 401 || code == 403:
		return clsAuth
	case code >= 500 || code == 429 || code == 408:
		return clsTransient
	}
	return clsFatal
}

func (c *Client) get(ctx context.Context, u, rng string) (*http.Response, class, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, clsFatal, err
	}
	if rng != "" {
		req.Header.Set("Range", rng)
	}
	// No transparent gzip: byte ranges must be of the file itself.
	req.Header.Set("Accept-Encoding", "identity")
	if ck := c.getCookie(); ck != "" {
		req.Header.Set("Cookie", "vmware_soap_session="+ck)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		var tp *ErrThumbprint
		if errors.As(err, &tp) {
			return nil, clsFatal, err
		}
		return nil, clsTransient, err
	}
	return resp, clsOK, nil
}

func httpErr(resp *http.Response) error {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	msg := strings.TrimSpace(string(b))
	if len(msg) > 200 {
		msg = msg[:200] + "..."
	}
	if msg != "" {
		return fmt.Errorf("HTTP %s: %s", resp.Status, msg)
	}
	return fmt.Errorf("HTTP %s", resp.Status)
}

// ErrRangeIgnored means the server answered a ranged request with the whole
// file; reading on would return the wrong bytes.
var ErrRangeIgnored = errors.New("the server ignored the HTTP Range header (answered 200 with the whole file instead of 206 Partial Content); refusing to read disk data from it")

// folderRights: what an account may lack that /folder refuses. vCenter 7.0.3
// answers 401 without the first and 404 without the second; no release
// promises which is which, so both answers name both.
const folderRights = `the account may lack "Low level file operations" (Datastore.FileManagement) or "Browse datastore" (Datastore.Browse) on the datastore`

// getRange reads exactly len(buf) bytes at off of the file at u, whose total
// size must be total (if total > 0).
// stop: the reads end at once when it is closed (the session's, nil: none).
func (c *Client) getRange(u string, off int64, buf []byte, total int64, stop <-chan struct{}) error {
	end := off + int64(len(buf)) - 1
	what := fmt.Sprintf("reading bytes %d-%d", off, end)
	start := time.Now()
	err := c.withRetryStop(what, stop, func(ctx context.Context) (class, error) {
		resp, cls, err := c.get(ctx, u, fmt.Sprintf("bytes=%d-%d", off, end))
		if err != nil {
			return cls, err
		}
		defer resp.Body.Close()
		switch {
		case resp.StatusCode == 206:
		case resp.StatusCode == 200:
			return clsFatal, ErrRangeIgnored
		case resp.StatusCode == 404:
			return clsFatal, fmt.Errorf("%v (the file is not on the datastore, or %s)", httpErr(resp), folderRights)
		default:
			return classifyStatus(resp.StatusCode), httpErr(resp)
		}
		a, b, t, err := parseContentRange(resp.Header.Get("Content-Range"))
		if err != nil {
			return clsFatal, err
		}
		if a != off || b != end {
			return clsFatal, fmt.Errorf("server returned bytes %d-%d for a request of %d-%d; refusing to read the wrong data", a, b, off, end)
		}
		if total > 0 && t >= 0 && t != total {
			return clsFatal, fmt.Errorf("file is %d bytes but the disk capacity is %d bytes", t, total)
		}
		if resp.ContentLength >= 0 && resp.ContentLength != int64(len(buf)) {
			return clsFatal, fmt.Errorf("server sent Content-Length %d for a %d-byte range", resp.ContentLength, len(buf))
		}
		if _, err := io.ReadFull(resp.Body, buf); err != nil {
			return clsTransient, fmt.Errorf("reading response body: %w", err)
		}
		return clsOK, nil
	})
	c.noteRead(u, off, len(buf), time.Since(start), err)
	return err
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

// descriptorExtent reads a VMDK descriptor and returns the file name of its
// single flat extent, relative to the descriptor's directory.
// fetched is false when the descriptor could not be downloaded (as opposed
// to downloaded and rejected). once: it is not needed, so a server that does
// not give it is not asked again.
func (c *Client) descriptorExtent(u string, capacity int64, once bool) (ext, cid string, fetched bool, err error) {
	var data []byte
	err = c.withRetry("reading the disk descriptor", func(ctx context.Context) (class, error) {
		resp, cls, err := c.get(ctx, u, "")
		if err != nil {
			return cls, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			if resp.StatusCode == 404 {
				return clsFatal, fmt.Errorf("%v (the descriptor is not there, or %s)", httpErr(resp), folderRights)
			}
			cls := classifyStatus(resp.StatusCode)
			if once && cls == clsTransient {
				cls = clsFatal
			}
			return cls, httpErr(resp)
		}
		if resp.ContentLength > 64<<10 {
			fetched = true
			return clsFatal, fmt.Errorf("the descriptor is %d bytes: this is not a small text descriptor of a flat disk (monolithic or sparse VMDK?)", resp.ContentLength)
		}
		data, err = io.ReadAll(io.LimitReader(resp.Body, 64<<10+1))
		if err != nil {
			return clsTransient, err
		}
		return clsOK, nil
	})
	if err != nil {
		return "", "", fetched, err
	}
	ext, err = parseDescriptor(data, capacity)
	return ext, descriptorCID(data), true, err
}

// descriptorCID returns the content id of a disk descriptor ("CID=..."),
// or "". VMware gives a disk a new random content id the first time its
// content is modified after the disk is opened (Virtual Disk Format 1.1),
// so an unchanged id on a powered-off VM's disk means nobody wrote to it.
func descriptorCID(data []byte) string {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if k, v, ok := strings.Cut(strings.TrimSpace(sc.Text()), "="); ok && strings.TrimSpace(k) == "CID" {
			v = strings.ToLower(strings.Trim(strings.TrimSpace(v), `"`))
			if len(v) >= 1 && len(v) <= 16 && strings.Trim(v, "0123456789abcdef") == "" {
				return v
			}
			return ""
		}
	}
	return ""
}

func parseDescriptor(data []byte, capacity int64) (string, error) {
	if len(data) > 64<<10 || bytes.HasPrefix(data, []byte("KDMV")) || bytes.HasPrefix(data, []byte("COWD")) {
		return "", errors.New("the .vmdk is a binary sparse disk, not a descriptor of a flat disk")
	}
	var extents []string
	var sectors int64
	createType, parentCID := "", ""
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		l := strings.TrimSpace(sc.Text())
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		f := strings.Fields(l)
		if len(f) >= 4 && (f[0] == "RW" || f[0] == "RDONLY" || f[0] == "NOACCESS") {
			q1 := strings.IndexByte(l, '"')
			q2 := strings.LastIndexByte(l, '"')
			if q1 < 0 || q2 <= q1 {
				return "", fmt.Errorf("unreadable extent line %q", l)
			}
			typ := strings.ToUpper(f[2])
			if typ != "VMFS" && typ != "FLAT" {
				return "", fmt.Errorf("disk extent type %s is not a flat extent (createType %q)", f[2], createType)
			}
			if tail := strings.TrimSpace(l[q2+1:]); tail != "" && tail != "0" {
				return "", fmt.Errorf("extent with a non-zero offset is not supported: %q", l)
			}
			n, _ := strconv.ParseInt(f[1], 10, 64)
			sectors += n
			extents = append(extents, l[q1+1:q2])
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"`)
			switch k {
			case "createType":
				createType = v
			case "parentCID":
				parentCID = v
			}
		}
	}
	if parentCID != "" && !strings.EqualFold(parentCID, "ffffffff") {
		return "", errors.New("the descriptor has a parent (it is a snapshot delta or linked clone)")
	}
	switch {
	case len(extents) == 0:
		return "", fmt.Errorf("no extent in the descriptor (createType %q)", createType)
	case len(extents) > 1:
		return "", fmt.Errorf("the disk has %d extents (split VMDK); only single-extent flat disks are supported", len(extents))
	}
	if capacity > 0 && sectors*512 != capacity {
		return "", fmt.Errorf("the descriptor extent is %d bytes but the disk capacity is %d bytes", sectors*512, capacity)
	}
	return extents[0], nil
}

// Disk is one VM disk read over HTTPS. It implements transfer.SourceDisk
// and transfer.AllocHinter.
type Disk struct {
	c        *Client
	s        *Session
	info     inventory.Disk
	dev      vdisk
	url      string
	size     int64
	snapshot moRef // zero for a cold (powered-off) read
	// nfc: the disk is read over the host's NFC service (nfcread.go); nil:
	// through url. noURL: it has to be, url does not serve it.
	nfc      atomic.Pointer[nfcDisk]
	noURL    bool
	changeID string
	useCBT   bool
	// skipUnused: Options.SkipUnused, and tracking is in use. doubted: that
	// tracking is not trusted (JudgeRecord).
	skipUnused bool
	doubted    atomic.Bool
	// state names the content of the disk of a powered-off VM (StateToken).
	state string
	// descCID is the content id from the disk's descriptor file ("" when
	// the descriptor could not be read).
	descCID string

	allocOnce sync.Once
	alloc     []transfer.Extent
	allocOK   bool
	_         [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	reads     int64

	// Read-ahead: the copy engine asks for one block (1 MiB) at a time, and
	// one HTTPS request per block makes the round trip the bottleneck (about
	// 7 MiB/s in the first lab run). Blocks are served from larger chunks
	// instead, and the next chunks are fetched while the current one is used.
	raMu sync.Mutex
	ra   map[int64]*raChunk
	tune raTune
	// raPos is the chunk the reader was last seen at, plus one (0 = no read
	// yet). A read near it is part of a run; a read elsewhere (the check
	// blocks of an unchanged disk, the sample of unused areas, the first
	// block after a gap) is fetched alone, as exactly the bytes asked for.
	_     [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	raPos int64
	// fetched counts the bytes asked of the server (tests and the trail).
	fetched int64
	// run: the blocks the copy said it reads (Prefetch); nil: it reads the
	// whole disk. pre: those of them being fetched, or fetched and not read
	// yet, by their offset. preInflight: requests out; preBuffered: buffers
	// in memory for them. Under raMu.
	run                      *preRun
	pre                      map[int64]*raChunk
	preInflight, preBuffered int64
	// leftOut: what the copy most likely does not read (SkipAhead), in order.
	// Replaced under raMu, never changed.
	leftOut []transfer.Extent
}

// preRun is one announcement (Prefetch). left, own: under raMu.
type preRun struct {
	left  []transfer.Extent  // not looked at by the fetcher yet, in the order they are read
	own   map[int64]struct{} // read by a reader itself before their turn came
	climb *preClimb
	wake  chan struct{} // a place may be free, or the run is over
}

func (r *preRun) look() {
	if r != nil {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// Prefetch: the pass reads these areas, each with one read and in this order,
// and no others of this disk (transfer.Prefetcher). They are fetched ahead
// of the readers, as many at once as pays (preClimb), and never more than
// that and raKeepExtra fetched but not read yet. One request delivers ~9 MB/s
// on the lab and many at once deliver many times that: 256 check blocks one
// per worker were seconds of every pass. What is around a block is not read
// ahead then: on a small pass of a running VM that was 881 MiB asked of the
// server for 23 MiB written and the check blocks (round 11).
//
// No areas: the pass reads the whole disk after all, and reading ahead
// goes on as in a first copy.
//
// An area gets its buffer when its fetch starts. Until 2026-12-24 all of
// them got theirs at the announcement, so a pass needed as much memory as
// it read: 3 GiB named, a reader killed on a collector with 4 GB, in a
// cutover with the source off already.
func (d *Disk) Prefetch(areas []transfer.Extent) {
	if len(areas) == 0 {
		d.chooseWay()
	}
	d.raMu.Lock()
	defer d.raMu.Unlock()
	d.run.look() // the one before is over
	d.run = nil
	if len(d.pre) > 0 {
		// Left by a try that ended with its connection: what this one
		// reads too stays, and is not fetched again.
		again, others := map[int64]*raChunk{}, make([]transfer.Extent, 0, len(areas))
		for _, e := range areas {
			if c := d.pre[e.Offset]; c != nil && int64(len(c.buf)) >= e.Length {
				again[e.Offset] = c
			} else {
				others = append(others, e)
			}
		}
		d.preBuffered -= int64(len(d.pre) - len(again))
		d.pre, areas = again, others
	}
	if !readAhead || len(areas) == 0 && len(d.pre) == 0 {
		return
	}
	if d.pre == nil {
		d.pre = map[int64]*raChunk{}
	}
	// The number at once climbs by itself while a step makes the blocks
	// arrive faster (measured over each level's own requests: a pass of a
	// few hundred blocks is over before the read-ahead's 10-second window
	// would decide), and stops at the first step that does not pay.
	d.run = &preRun{left: areas, own: map[int64]struct{}{}, climb: &preClimb{limit: d.tune.get() + 1}, wake: make(chan struct{}, 1)}
	go d.prefetch(d.run)
}

// SkipAhead: a copy of the whole disk that goes on from an earlier one most
// likely does not read these areas (transfer.AheadSkipper). The lab, 2026-12-25:
// between the few blocks written since, all that the paused part had read was
// fetched ahead once more: 2.2 GiB of a VM of 6.
func (d *Disk) SkipAhead(areas []transfer.Extent) {
	d.raMu.Lock()
	d.leftOut = areas
	d.raMu.Unlock()
}

// passedOver: the copy most likely reads less than half of chunk idx. It is not
// fetched ahead, and what is read of it is fetched by itself.
func (d *Disk) passedOver(idx int64) bool {
	d.raMu.Lock()
	l := d.leftOut
	d.raMu.Unlock()
	from, to, out := idx*raSize, (idx+1)*raSize, int64(0)
	if to > d.size {
		to = d.size
	}
	for i := sort.Search(len(l), func(i int) bool { return l[i].Offset+l[i].Length > from }); i < len(l) && l[i].Offset < to; i++ {
		a, b := l[i].Offset, l[i].Offset+l[i].Length
		if a < from {
			a = from
		}
		if b > to {
			b = to
		}
		out += b - a
	}
	return 2*out > to-from
}

// prefetch fetches the blocks of r until all are fetched or it is over.
func (d *Disk) prefetch(r *preRun) {
	var stop <-chan struct{}
	if d.s != nil {
		stop = d.s.done
	}
	for {
		limit := r.climb.get()
		d.raMu.Lock()
		if d.run != r || len(r.left) == 0 || d.s != nil && atomic.LoadInt32(&d.s.closed) != 0 {
			d.raMu.Unlock()
			return
		}
		off, l := r.left[0].Offset, r.left[0].Length
		if _, own := r.own[off]; own || d.pre[off] != nil || off < 0 || off >= d.size {
			delete(r.own, off)
			r.left = r.left[1:]
			d.raMu.Unlock()
			continue
		}
		if d.preInflight >= limit || d.preBuffered >= limit+raKeepExtra {
			d.raMu.Unlock()
			select {
			case <-r.wake:
			case <-stop:
				return
			}
			continue
		}
		if off+l > d.size {
			l = d.size - off
		}
		c := &raChunk{lo: off, buf: make([]byte, l), done: make(chan struct{})}
		d.pre[off] = c
		r.left = r.left[1:]
		d.preInflight++
		d.preBuffered++
		d.raMu.Unlock()
		go func() {
			atomic.AddInt64(&d.reads, 1)
			atomic.AddInt64(&d.fetched, l)
			t0 := time.Now()
			c.err = d.fetch(off, c.buf)
			if c.err == nil {
				d.took(l, time.Since(t0))
				r.climb.done(l, time.Now())
			}
			close(c.done)
			d.raMu.Lock()
			d.preInflight--
			d.run.look()
			d.raMu.Unlock()
		}()
	}
}

// preClimb: how many prefetch requests at once. A level is measured over
// as many requests as it allows, twice; a step up of 2 stays when the bytes
// arrived at least 10% faster than at the level before, else it is taken
// back and the climb ends.
type preClimb struct {
	mu       sync.Mutex
	limit    int64
	since    time.Time
	bytes, n int64
	base     float64
	stopped  bool
}

func (p *preClimb) get() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.limit
}

func (p *preClimb) done(b int64, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	if p.since.IsZero() {
		p.since = now
		return // the first answer starts the clock
	}
	p.bytes += b
	p.n++
	if p.n < 2*p.limit {
		return
	}
	rate := float64(p.bytes) / now.Sub(p.since).Seconds()
	switch {
	case p.base == 0 || rate >= p.base*1.10:
		p.base = rate
		if p.limit+2 > raAheadMax+1 {
			p.stopped = true
		} else {
			p.limit += 2
		}
	default:
		p.limit -= 2
		p.stopped = true
	}
	p.since, p.bytes, p.n = now, 0, 0
}

// takePre: the prefetched block at off for a read of n bytes; nil: the
// reader fetches it itself. announced: the pass reads single blocks only
// (Prefetch), so nothing around this one is read ahead.
func (d *Disk) takePre(off, n int64) (c *raChunk, announced bool) {
	d.raMu.Lock()
	defer d.raMu.Unlock()
	if d.run == nil {
		return nil, false
	}
	c = d.pre[off]
	if c == nil {
		if len(d.run.left) > 0 {
			d.run.own[off] = struct{}{} // not to be fetched twice
		}
		return nil, true
	}
	delete(d.pre, off)
	if int64(len(c.buf)) < n {
		d.preBuffered-- // fetched for nothing
		d.run.look()
		return nil, true
	}
	return c, true
}

// readAhead can be turned off (tests that assert exactly one request per
// read do so).
var readAhead = true

// raSize is the number of bytes fetched by one request (a variable for the
// tests, which use small disks).
var raSize = int64(8 << 20)

const (
	raAheadMin = 3  // chunks fetched ahead of the reader, at least
	raAheadMax = 15 // and at most (16 requests at once, 128 MiB in flight)
	raNear     = 2  // a read this many chunks from the last one continues its run
	raWindow   = 10 * time.Second
	raHold     = 6 // windows without a new trial after one that did not pay
)

// Measured on the lab (vCenter 6.7, 2026-12-02): one request delivers about
// 9 MB/s whatever else is going on, and four at once deliver four times
// that. The number of requests kept in flight therefore tunes itself: while
// they are all busy (reading is what holds the copy back) and one more step
// made the reads faster, another step is added; when a step did not help,
// it is taken back. When the copy asks for less than the requests could
// deliver, nothing changes.
type raTune struct {
	mu    sync.Mutex
	key   string // remembers the level across passes (see raStart)
	ahead int64  // the level: chunks fetched ahead right now
	// sessions: the level is the number of NFC sessions a disk is read with
	// instead, 1, 2 or 4, this many at most (nfcread.go). The chunks fetched
	// ahead stay at raAheadMin then, which keeps four sessions busy.
	sessions int64
	since    time.Time     // start of the current window
	bytes    int64         // fetched in the window
	busy     time.Duration // time spent inside requests in the window
	base     float64       // bytes/s at the level before the step being tried
	try      bool          // the last change was a step up that is on trial
	hold     int           // saturated windows to sit still before the next try
}

// raStart remembers, for each disk of this process, the number of requests
// that worked: the next pass (a cutover after a first copy) starts there
// instead of climbing again from the bottom.
var raStart sync.Map // key -> int64

func (t *raTune) init() {
	if t.ahead != 0 {
		return
	}
	lo, hi := t.reach()
	t.ahead = lo
	if v, ok := raStart.Load(t.key); ok && t.key != "" {
		if t.ahead = v.(int64); t.ahead < lo {
			t.ahead = lo
		} else if t.ahead > hi {
			t.ahead = hi
		}
	}
}

// reach: the lowest and the highest level.
func (t *raTune) reach() (lo, hi int64) {
	if t.sessions > 0 {
		return 1, t.sessions
	}
	return raAheadMin, raAheadMax
}

// back: the host gave no more than level sessions. most: and will not in this
// copy (0: tried again after a while).
func (t *raTune) back(level, most int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	if most > 0 {
		t.sessions = most
	}
	if t.ahead > level {
		t.ahead = level
	}
	t.try, t.hold, t.base = false, raHold, 0
	t.since, t.bytes, t.busy = time.Time{}, 0, 0
	raStart.Store(t.key, t.ahead)
}

// fresh begins a new window: the level that was asked for is reached now.
func (t *raTune) fresh() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.since, t.bytes, t.busy = time.Time{}, 0, 0
}

func (t *raTune) get() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	return t.ahead
}

// done records one finished request and, once per window, decides. A step
// up is a trial: it stays when it made reading at least 5% faster, and then
// the next step is tried at once; when it did not, it is taken back and
// nothing is tried for a while (measurements wobble by more than a step is
// worth, and the first version of this went up and down every few seconds).
// Without a trial running, a level is only left downwards when reading has
// become much slower than it was when the level was chosen.
func (t *raTune) done(n int64, took time.Duration, now time.Time) (changed bool, ahead int64, rate float64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.init()
	if t.since.IsZero() {
		t.since = now
	}
	t.bytes += n
	t.busy += took
	w := now.Sub(t.since)
	if w < raWindow {
		return false, t.ahead, 0
	}
	rate = float64(t.bytes) / w.Seconds()
	lo, hi := t.reach()
	reqs, gain := t.ahead+1, 1.05
	if t.sessions > 0 {
		reqs, gain = raAheadMin+1, nfcGain
	}
	// All requests busy most of the time: reading is the slow part.
	saturated := t.busy.Seconds() >= 0.7*w.Seconds()*float64(reqs)
	t.since, t.bytes, t.busy = now, 0, 0
	if !saturated {
		return false, t.ahead, rate
	}
	old := t.ahead
	step := func(up bool) {
		switch {
		case t.sessions > 0 && up:
			t.ahead *= 2
		case t.sessions > 0:
			t.ahead /= 2
		case up:
			t.ahead += 2
		default:
			t.ahead -= 2
		}
		if t.ahead > hi {
			t.ahead = hi
		}
		if t.ahead < lo {
			t.ahead = lo
		}
	}
	switch {
	case t.try && rate >= t.base*gain:
		// The step paid off: keep it and try the next one.
		t.base = rate
		if t.ahead < hi {
			step(true)
		} else {
			t.try = false
		}
	case t.try:
		// It bought nothing: back, and leave it alone for a while.
		step(false)
		t.try, t.hold = false, raHold
	case t.hold > 0:
		t.hold--
		if t.base > 0 && rate < t.base*0.6 {
			step(false) // much slower than when this level was chosen
			t.base = rate
		}
	case t.ahead < hi:
		t.base, t.try = rate, true
		step(true)
	default:
		t.hold = raHold
	}
	if t.ahead != old && t.key != "" && !t.try {
		raStart.Store(t.key, t.ahead)
	}
	if t.try && t.key != "" && t.ahead > old {
		// A level reached by steps that all paid off is worth remembering
		// even while the next one is on trial.
		raStart.Store(t.key, old)
	}
	return t.ahead != old, t.ahead, rate
}

type raChunk struct {
	lo   int64 // the disk offset of buf[0]
	buf  []byte
	err  error
	done chan struct{}
	// used: bytes of the chunk handed to readers. A chunk is dropped once
	// all of it was used; before that only when it was clearly skipped or
	// memory runs short (chunk).
	used int64
	// spent: used up; its memory is let go and it stays as a mark (under
	// raMu) so that a reader behind the others does not fetch it again
	// ahead of itself.
	spent bool
}

// spentChunk marks a chunk that was used up (Disk.ra).
var spentChunk = func() *raChunk {
	c := &raChunk{done: make(chan struct{}), spent: true}
	close(c.done)
	return c
}()

// raKeepExtra: chunks kept beyond the read-ahead window, for readers that
// are behind the others (several readers take blocks in turn and are not
// scheduled evenly).
const raKeepExtra = 12

// chunk returns chunk idx, starting its download if needed. at is the chunk
// the reader is at: what is kept is measured from there. (It used to be
// measured from idx, which for a chunk fetched ahead is the far end: every
// chunk that had arrived but was not read yet was thrown away and fetched
// again. On the lab the server delivered 88 MB/s and the copy advanced at
// 31.)
func (d *Disk) chunk(idx, at int64) *raChunk { return d.chunkFor(idx, at, false) }

// chunkFor is chunk; need: the caller reads it (a spent chunk is fetched
// again), not only keeps it coming (a spent one is left alone).
func (d *Disk) chunkFor(idx, at int64, need bool) *raChunk {
	d.raMu.Lock()
	defer d.raMu.Unlock()
	if d.ra == nil {
		d.ra = map[int64]*raChunk{}
	}
	if c := d.ra[idx]; c != nil && (!c.spent || !need) {
		return c
	}
	// Fetched chunks are kept until they are used up (ReadAt drops them).
	// Here, when more than the window and a margin are kept, what is
	// clearly skipped goes first (far behind every reader: a run that
	// jumped), then, to bound memory, the finished chunks farthest behind.
	// Chunks ahead of the reader and chunks still downloading are never
	// dropped: dropping them is what made a run fetch up to a third of
	// the disk twice (four readers scheduled unevenly: one reader's
	// "behind" or "far ahead" was another's next chunk).
	ahead := d.tune.get()
	live := int64(0)
	for _, c := range d.ra {
		if !c.spent {
			live++
		}
	}
	if keep := ahead + raKeepExtra; live >= keep || int64(len(d.ra)) > 4*keep {
		var behind []int64
		for k, c := range d.ra {
			select {
			case <-c.done:
				if k < at-2*(ahead+raKeepExtra) {
					if !c.spent {
						live--
					}
					delete(d.ra, k) // skipped, or a mark far behind
				} else if k < at && !c.spent {
					behind = append(behind, k)
				}
			default:
			}
		}
		if over := live - keep; over > 0 {
			sort.Slice(behind, func(i, j int) bool { return behind[i] < behind[j] })
			for _, k := range behind {
				if over <= 0 {
					break
				}
				delete(d.ra, k)
				over--
			}
		}
	}
	start := idx * raSize
	n := raSize
	if start+n > d.size {
		n = d.size - start
	}
	c := &raChunk{lo: start, done: make(chan struct{})}
	d.ra[idx] = c
	go func() {
		defer close(c.done)
		// A chunk in which nothing is allocated is not worth a request.
		if ext, ok := d.Allocated(); ok && !overlapsAny(ext, start, n) {
			c.buf = make([]byte, n)
			return
		}
		buf := make([]byte, n)
		atomic.AddInt64(&d.reads, 1)
		atomic.AddInt64(&d.fetched, n)
		t0 := time.Now()
		if err := d.fetch(start, buf); err != nil {
			c.err = err
			return
		}
		c.buf = buf
		d.took(n, time.Since(t0))
	}()
	return c
}

// took notes a request of n bytes that was answered. Over NFC the sessions
// are what is tuned, not the requests at once (nfcDisk.read).
func (d *Disk) took(n int64, took time.Duration) {
	if d.nfc.Load() != nil || d.s != nil && d.s.easesBy() != 0 {
		return // a copy that holds back measures itself (vmwait.go)
	}
	if changed, now, rate := d.tune.done(n, took, time.Now()); changed {
		d.c.logf("vmware: disk %q: %d read requests at once now (%s MB/s with the number before)", d.info.Name, now+1, trace.Num(rate/1e6, 0))
	}
}

// cached reports whether chunk idx is already there or on its way.
func (d *Disk) cached(idx int64) bool {
	d.raMu.Lock()
	defer d.raMu.Unlock()
	c := d.ra[idx]
	return c != nil && !c.spent
}

func overlapsAny(ext []transfer.Extent, off, n int64) bool {
	for _, e := range ext {
		if e.Offset < off+n && e.Offset+e.Length > off {
			return true
		}
	}
	return false
}

var _ transfer.SourceDisk = (*Disk)(nil)
var _ transfer.AllocHinter = (*Disk)(nil)
var _ transfer.Stater = (*Disk)(nil)
var _ transfer.ChangeTracker = (*Disk)(nil)
var _ transfer.LateChangeTracker = (*Disk)(nil)
var _ transfer.Prefetcher = (*Disk)(nil)
var _ transfer.AheadSkipper = (*Disk)(nil)
var _ transfer.StrictReader = (*Disk)(nil)

// StateToken names the state of this disk's content when that can be
// proven from outside: the VM is powered off (nothing runs that could
// write), the disk is its own file without a parent, and the descriptor's
// content id is known. A later pass that gets the same token read the same
// bytes, so the copy engine does not read them again (transfer.PassMemo).
// "" for a running VM: its content is frozen by a new snapshot each pass.
func (d *Disk) StateToken() string { return d.state }

// Info describes the disk.
func (d *Disk) Info() inventory.Disk { return d.info }

// URL is the HTTPS location of the flat file.
func (d *Disk) URL() string { return d.url }

// DeviceKey is the VirtualDisk device key.
func (d *Disk) DeviceKey() int32 { return d.dev.Key }

// ChangeToken names the state this pass reads, for the next pass to ask what
// was written since (transfer.ChangeTracker): the change id of changed-block
// tracking, "" when tracking is off or not to be used.
func (d *Disk) ChangeToken() string {
	if !d.useCBT {
		return ""
	}
	return d.changeID
}

// AnswersWithoutToken (transfer.LateChangeTracker): a powered-off VM is read
// without a snapshot, and its own configuration carries no change id for
// its disks (read on a real ESXi 6.5, 2026-12-11: absent on every VM, on or
// off; only a snapshot's configuration has one). VMware still answers
// QueryChangedDiskAreas without a snapshot for a powered-off VM: what was
// written since an earlier change id, up to the disk as it stands.
func (d *Disk) AnswersWithoutToken() bool {
	return d.useCBT && d.changeID == "" && d.snapshot.Value == ""
}

// ReadErrorsFatal: this disk is read over HTTPS. A request that fails after
// its retries is a broken connection or a busy server, never a damaged
// sector, so the pass stops instead of sending zeros (transfer.StrictReader).
func (d *Disk) ReadErrorsFatal() bool { return true }

// ChangeID is the CBT change id of the frozen disk state ("" when CBT is
// off). Keep it to ask later what changed since this pass.
func (d *Disk) ChangeID() string { return d.changeID }

// ErrClosed is returned by reads after the session was closed.
var ErrClosed = errors.New("vmware: session is closed (the snapshot was removed)")

// fetch reads len(buf) bytes at off from the server: a ranged GET of the
// flat file, or over NFC (way.go says when). What NFC fails at although the
// file is served is read from the file, and all that follows.
func (d *Disk) fetch(off int64, buf []byte) error {
	var stop <-chan struct{}
	if d.s != nil {
		stop = d.s.done
		d.s.rest()
		defer func(t0 time.Time) { d.s.took(time.Since(t0)) }(time.Now())
	}
	if n := d.nfc.Load(); n != nil {
		err := n.read(off, buf)
		if err == nil || d.noURL || stopped(stop) || errors.Is(err, ErrClosed) {
			return err
		}
		if d.nfc.CompareAndSwap(n, nil) {
			n.later()
			d.c.ways.Store(d.s.info.Host, false)
			d.c.logf("vmware: disk %s is read through %s from here on: %v", d.dev.FileName, d.c.host(), err)
		}
	}
	return d.c.getRange(d.url, off, buf, d.size, stop)
}

// lookReader is for the look at a disk's content when it is opened (the
// partition tables, the first sectors of the partitions): it asks for
// pieces of 64 KiB, each once, and for nothing ahead. Read through the disk
// itself, the second of these small reads looked like the start of a run,
// and 32 MiB were fetched ahead at every opening; only a first copy had a
// use for them (found 2026-12-24).
type lookReader struct {
	d   *Disk
	got map[int64][]byte
}

const lookPiece = 64 << 10

func (l *lookReader) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, fmt.Errorf("vmware: negative offset %d", off)
	}
	n := 0
	for n < len(p) {
		at := off + int64(n)
		if at >= l.d.size {
			return n, io.EOF
		}
		i := at / lookPiece
		b := l.got[i]
		if b == nil {
			b = make([]byte, lookPiece)
			if left := l.d.size - i*lookPiece; left < lookPiece {
				b = b[:left]
			}
			atomic.AddInt64(&l.d.reads, 1)
			atomic.AddInt64(&l.d.fetched, int64(len(b)))
			if err := l.d.fetch(i*lookPiece, b); err != nil {
				return n, fmt.Errorf("vmware: disk %q: %w", l.d.info.Name, err)
			}
			l.got[i] = b
		}
		n += copy(p[n:], b[at-i*lookPiece:])
	}
	return n, nil
}

// ReadAt reads from the flat file with one ranged GET. It is safe for
// concurrent use.
func (d *Disk) ReadAt(p []byte, off int64) (int, error) {
	if d.s != nil && atomic.LoadInt32(&d.s.closed) != 0 {
		return 0, ErrClosed
	}
	if off < 0 {
		return 0, fmt.Errorf("vmware: negative offset %d", off)
	}
	if len(p) == 0 {
		return 0, nil
	}
	if off >= d.size {
		return 0, io.EOF
	}
	n := int64(len(p))
	var eof error
	if off+n > d.size {
		n = d.size - off
		eof = io.EOF
	}
	c, announced := d.takePre(off, n)
	if c != nil {
		<-c.done
		if c.err == nil {
			copy(p[:n], c.buf)
		}
		d.raMu.Lock()
		d.preBuffered--
		d.run.look()
		d.raMu.Unlock()
		if c.err == nil {
			return int(n), eof
		}
		// Failed: fetched again below (with its own retries).
	}
	// A read that does not continue a run is fetched alone: reading ahead
	// from there would download chunks nobody asks for.
	first := off / raSize
	last := atomic.SwapInt64(&d.raPos, first+1) - 1
	run := last >= 0 && first >= last-raNear && first <= last+raNear
	// A read of an area the list of unused areas calls unused is a check of
	// that list, or a read of everything after it was caught wrong: it is
	// always fetched from the server, never served from a chunk that the
	// read-ahead filled with zeros on the list's word (chunkFor).
	unused := false
	if readAhead {
		ext, ok := d.Allocated()
		i := sort.Search(len(ext), func(i int) bool { return ext[i].Offset+ext[i].Length > off })
		unused = ok && (i >= len(ext) || ext[i].Offset >= off+n)
	}
	if !readAhead || unused || announced || (!run || d.passedOver(first)) && !d.cached(first) {
		atomic.AddInt64(&d.reads, 1)
		atomic.AddInt64(&d.fetched, n)
		if err := d.fetch(off, p[:n]); err != nil {
			return 0, fmt.Errorf("vmware: disk %q: %w", d.info.Name, err)
		}
		return int(n), eof
	}
	done := int64(0)
	for done < n {
		pos := off + done
		idx := pos / raSize
		c := d.chunkFor(idx, idx, true)
		// Keep the next chunks coming while this one is being used.
		for a, ahead := int64(1), d.tune.get(); a <= ahead && (idx+a)*raSize < d.size; a++ {
			if !d.passedOver(idx + a) {
				d.chunk(idx+a, idx)
			}
		}
		<-c.done
		if c.err != nil {
			// Do not keep a failed chunk: the next read tries again.
			d.raMu.Lock()
			if d.ra[idx] == c {
				delete(d.ra, idx)
			}
			d.raMu.Unlock()
			return int(done), fmt.Errorf("vmware: disk %q: %w", d.info.Name, c.err)
		}
		if d.s != nil && atomic.LoadInt32(&d.s.closed) != 0 {
			return int(done), ErrClosed
		}
		k := int64(copy(p[done:n], c.buf[pos-c.lo:]))
		done += k
		if atomic.AddInt64(&c.used, k) >= int64(len(c.buf)) {
			// Used up: its memory goes (once its readers let go), a mark
			// stays.
			d.raMu.Lock()
			if d.ra[idx] == c {
				d.ra[idx] = spentChunk
			}
			d.raMu.Unlock()
		}
	}
	return int(n), eof
}

// Allocated returns the allocated ranges reported by changed-block tracking
// (QueryChangedDiskAreas with changeId "*"), or ok=false when CBT is off or
// the query fails, in which case everything is read. So it is when the tracking
// is in doubt: the list comes from it, and after a disk was resized it left out
// areas that hold data (VMware's KB 2090639).
func (d *Disk) Allocated() ([]transfer.Extent, bool) {
	if d.doubted.Load() {
		return nil, false
	}
	d.allocOnce.Do(func() {
		if !d.useCBT || !d.skipUnused {
			return
		}
		ext, err := d.c.changedAreas(d.s.vm, d.snapshot, d.dev.Key, d.size, "*")
		if err != nil {
			d.c.logf("vmware: disk %q: changed-block tracking unavailable, reading the whole disk: %v", d.info.Name, err)
			return
		}
		// Sorted, for the search in ReadAt (CBT lists them in order).
		sort.Slice(ext, func(i, j int) bool { return ext[i].Offset < ext[j].Offset })
		d.alloc, d.allocOK = ext, true
	})
	return d.alloc, d.allocOK
}

// ChangedSince returns the areas written since changeID (from an earlier
// pass's ChangeID), up to the state frozen by this session. The answer
// changes nothing in how the pass reads: that is Prefetch's word. (The lab,
// release 144: the question a pass asks to go on from a stopped one, a few
// MiB written since, became the plan of a pass that compared the whole disk,
// and it read at 8.5 MB/s instead of 60 to 100. The same was left, until
// 2026-12-24, in every copy that knew the record and compared everything.)
func (d *Disk) ChangedSince(changeID string) ([]transfer.Extent, error) {
	if changeID == "" {
		return nil, errors.New("vmware: no change id")
	}
	if d.s != nil && atomic.LoadInt32(&d.s.closed) != 0 {
		return nil, ErrClosed
	}
	if !d.useCBT {
		return nil, errors.New("vmware: changed-block tracking is not in use for this disk")
	}
	ext, err := d.c.changedAreas(d.s.vm, d.snapshot, d.dev.Key, d.size, changeID)
	if err != nil && IsFault(err, "FileFault") {
		return nil, fmt.Errorf("%w; %s", err, changeIDWords(changeID, d.changeID))
	}
	return ext, err
}

// changeIDWords says what a question VMware refused means, from the change
// id it was asked with and the one of the state being read. A change id is
// "<uuid of the tracking>/<number>": another uuid means that the tracking
// was started anew in between (a reset by a backup, for one), the same uuid
// that VMware has the record and cannot read it.
func changeIDWords(old, now string) string {
	u := func(s string) string {
		if i := strings.LastIndex(s, "/"); i > 0 {
			return s[:i]
		}
		return s
	}
	switch {
	case now == "":
		return "asked from change id " + old + "; the disk has no change id now"
	case u(old) != u(now):
		return "the tracking was started anew since then (change id " + old + ", now " + now + ")"
	}
	return "it is still the same tracking (change id " + old + ", now " + now + "), so VMware cannot read its own record"
}

// ProbeChanges asks changed-block tracking what was written since the state
// this session froze: nothing, when it works (transfer.ChangeProber). Only
// FileFault is taken as "the record cannot be read"; any other refusal says
// nothing about it.
func (d *Disk) ProbeChanges() error {
	if !d.useCBT || d.changeID == "" || d.snapshot.Value == "" || d.s == nil || atomic.LoadInt32(&d.s.closed) != 0 {
		return nil
	}
	ctx, cancel := ctxTimeout(2 * time.Minute)
	defer cancel()
	_, err := d.c.call(ctx, "QueryChangedDiskAreas", d.s.vm.xml("_this")+d.snapshot.xml("snapshot")+
		tag("deviceKey", strconv.Itoa(int(d.dev.Key)))+tag("startOffset", "0")+tag("changeId", d.changeID))
	if err != nil && IsFault(err, "FileFault") {
		d.s.holderOnce.Do(func() { d.s.holder = d.c.Holders(d.s.vm.Value) })
		if h := d.s.holder; h != "" {
			return fmt.Errorf("%w. %s: VMware cannot read the tracking of such a disk. Take the disk off that VM in vSphere, without deleting its files", err, h)
		}
		return err
	}
	return nil
}

// ChangedSince asks CBT what changed on a disk of a Session since changeID.
func ChangedSince(disk transfer.SourceDisk, changeID string) ([]transfer.Extent, error) {
	d, ok := disk.(*Disk)
	if !ok {
		return nil, errors.New("vmware: not a VMware disk")
	}
	return d.ChangedSince(changeID)
}

// SumExtents is the number of bytes covered by extents.
func SumExtents(ext []transfer.Extent) int64 {
	var n int64
	for _, e := range ext {
		n += e.Length
	}
	return n
}
