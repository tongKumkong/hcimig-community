package trace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

func jsonUnmarshal(b []byte, v interface{}) error { return json.Unmarshal(b, v) }

// Batch limits of one shipping call (the manager refuses larger batches).
const (
	BatchMaxEvents = 500
	BatchMaxBytes  = 256 << 10
)

// Batch is the body of POST /api/node/logs.
type Batch struct {
	Stream  string            `json:"stream"`
	FromSeq uint64            `json:"from_seq"`
	Events  []json.RawMessage `json:"events"`
	// Now: the node's clock when it sent the batch: the manager learns how
	// far the node's clock is off from it.
	Now time.Time `json:"now,omitempty"`
}

// BatchReply is the manager's answer: the highest sequence number of the
// stream it has stored.
type BatchReply struct {
	Acked uint64 `json:"acked"`
}

// SendFunc delivers one encoded Batch and returns the acknowledged sequence
// number. It must honour ctx.
type SendFunc func(ctx context.Context, body []byte) (acked uint64, err error)

// Shipper sends buffered events to the manager in its own goroutine: every
// 2 s when there is something new, at once on warn/error. Events stay in the
// buffer (and the spool) until the manager acknowledged them, so a broken
// connection only delays them.
type Shipper struct {
	L        *Logger
	Send     SendFunc
	Interval time.Duration
	Timeout  time.Duration // of one send in the background (default 60 s)

	mu       sync.Mutex
	failures int
	lastErr  error
}

// NewShipper attaches a shipper to l. Call Run in a goroutine.
func NewShipper(l *Logger, send SendFunc) *Shipper {
	l.setShipping()
	return &Shipper{L: l, Send: send, Interval: 2 * time.Second, Timeout: 60 * time.Second}
}

// Run ships until stop is closed.
func (s *Shipper) Run(stop <-chan struct{}) {
	t := time.NewTicker(s.Interval)
	defer t.Stop()
	backoff := time.Duration(0)
	for {
		if backoff > 0 {
			select {
			case <-stop:
				return
			case <-time.After(backoff):
			}
		} else {
			select {
			case <-stop:
				return
			case <-t.C:
			case <-s.L.c.urgent:
			}
		}
		backoff = 0
		for i := 0; i < 1000; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), s.Timeout)
			sent, err := s.shipOnce(ctx)
			cancel()
			if err != nil {
				s.mu.Lock()
				s.failures++
				s.lastErr = err
				n := s.failures
				s.mu.Unlock()
				backoff = time.Duration(n) * 2 * time.Second
				if backoff > 30*time.Second {
					backoff = 30 * time.Second
				}
				break
			}
			s.mu.Lock()
			s.failures, s.lastErr = 0, nil
			s.mu.Unlock()
			if !sent {
				break
			}
		}
	}
}

// LastError is the error of the last failed send (nil after a success).
func (s *Shipper) LastError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastErr
}

// EncodeBatch builds the body of one shipping call from encoded event lines.
func EncodeBatch(stream string, from uint64, lines [][]byte) []byte {
	var b bytes.Buffer
	b.WriteString(`{"stream":`)
	sj, _ := json.Marshal(stream)
	b.Write(sj)
	b.WriteString(`,"from_seq":`)
	b.WriteString(strconv.FormatUint(from, 10))
	b.WriteString(`,"now":"` + time.Now().UTC().Format(time.RFC3339Nano) + `"`)
	b.WriteString(`,"events":[`)
	for i, ln := range lines {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(bytes.TrimRight(ln, "\n"))
	}
	b.WriteString("]}")
	return b.Bytes()
}

// shipOnce sends one batch. sent is false when there was nothing to send.
func (s *Shipper) shipOnce(ctx context.Context) (sent bool, err error) {
	s.L.DropNote()
	acked := s.L.AckedSeq()
	lines, _ := s.L.Pending(acked, BatchMaxEvents, BatchMaxBytes-1024)
	if len(lines) == 0 {
		return false, nil
	}
	stream := s.L.Stream()
	got, err := s.Send(ctx, EncodeBatch(stream, acked+1, lines))
	if err != nil {
		return false, err
	}
	if s.L.renew(stream, got) {
		return true, nil // the same lines again, under the new name
	}
	if got <= acked {
		return false, fmt.Errorf("the manager acknowledged %d, expected more than %d", got, acked)
	}
	s.L.Acked(got)
	return true, nil
}

// Flush sends everything recorded so far and waits for the acknowledgement,
// at most timeout. It is used before the receiver reports the final pass
// (the boot image's memory is lost when the VM switches to its own disk)
// and when a node is stopped.
func (s *Shipper) Flush(timeout time.Duration) error {
	if s == nil {
		return errors.New("no manager to ship to")
	}
	target := s.L.LastSeq()
	deadline := time.Now().Add(timeout)
	for {
		if s.L.AckedSeq() >= target {
			return nil
		}
		left := time.Until(deadline)
		if left <= 0 {
			return fmt.Errorf("log flush: %d of %d events still unacknowledged after %s", target-s.L.AckedSeq(), target, timeout)
		}
		ctx, cancel := context.WithTimeout(context.Background(), left)
		_, err := s.shipOnce(ctx)
		cancel()
		if err != nil {
			select {
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Spool

// Default spool size; override with --log-spool-mb or HCIMIG_LOG_SPOOL_MB.
const DefaultSpoolBytes = 64 << 20

// Spool keeps a source agent's events on its own disk until the manager has
// them, so a long manager outage or an agent restart loses nothing. Events
// are redacted before they are written. The spool directory holds
// events.jsonl (rotated, 4 files in all, together at most MaxBytes) and
// state.json (the stream id and the last acknowledged sequence number).
type Spool struct {
	dir     string
	file    *RotFile
	stream  string
	acked   uint64
	lastSeq uint64
	pending [][]byte

	wmu      sync.Mutex
	amu      sync.Mutex
	lastSave time.Time
	saving   bool // amu: the goroutine that writes the state file runs
	saved    uint64
	renamed  bool       // amu: the stream has a new name that is not in the state file yet
	closed   int32      // atomic: Close was called, the directory is no longer written
	cmu      sync.Mutex // write against Close (never held during state writes)
}

type spoolState struct {
	Stream string `json:"stream"`
	Acked  uint64 `json:"acked"`
}

// OpenSpool opens or creates a spool. maxBytes <= 0 means the default.
// The directory must be private to the user the process runs as (on
// Windows: a folder, not a link): a spool is refused in a folder another
// user made or can write to, since files and links put there would be
// written by this process (often root).
func OpenSpool(dir string, maxBytes int64) (*Spool, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultSpoolBytes
	}
	if err := privateDir(dir); err != nil {
		return nil, err
	}
	os.Chmod(dir, 0o700)
	sp := &Spool{dir: dir}
	var st spoolState
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil {
		json.Unmarshal(b, &st)
	}
	path := filepath.Join(dir, "events.jsonl")
	segs := Segments(path)
	if st.Stream == "" {
		st.Stream, st.Acked = newStream(), 0
	}
	sp.stream, sp.acked, sp.saved = st.Stream, st.Acked, st.Acked
	for _, seg := range segs {
		f, err := os.OpenFile(seg, os.O_RDONLY|noFollow, 0)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var h struct {
				Seq uint64 `json:"seq"`
			}
			ln := sc.Bytes()
			if json.Unmarshal(ln, &h) != nil || h.Seq == 0 {
				continue
			}
			if h.Seq > sp.lastSeq {
				sp.lastSeq = h.Seq
			}
			if h.Seq > sp.acked {
				sp.pending = append(sp.pending, append(append([]byte(nil), ln...), '\n'))
			}
		}
		f.Close()
	}
	sp.file = &RotFile{Path: path, MaxBytes: maxBytes / 4, Keep: 3, NoFollow: true}
	sp.writeState(st)
	return sp, nil
}

// Dir is the spool directory.
func (sp *Spool) Dir() string { return sp.dir }

// PendingCount is the number of unacknowledged events found when the spool
// was opened (before the logger took them).
func (sp *Spool) PendingCount() int { return len(sp.pending) }

func (sp *Spool) write(line []byte) {
	sp.cmu.Lock()
	defer sp.cmu.Unlock()
	if atomic.LoadInt32(&sp.closed) == 0 {
		sp.file.Write(line)
	}
}

// Close stops the spool for good: nothing is written to its directory any
// more, so the directory can be removed (the agent is uninstalling itself).
// Events not yet acknowledged stay in the logger's memory.
func (sp *Spool) Close() {
	sp.cmu.Lock()
	first := atomic.SwapInt32(&sp.closed, 1) == 0
	sp.cmu.Unlock()
	if first {
		sp.wmu.Lock() // a state write in progress finishes first
		sp.file.Close()
		sp.wmu.Unlock()
	}
}

func (sp *Spool) sync() {
	if atomic.LoadInt32(&sp.closed) != 0 {
		return
	}
	sp.file.Sync()
	sp.amu.Lock()
	st := spoolState{Stream: sp.stream, Acked: sp.acked}
	dirty := sp.acked != sp.saved || sp.renamed
	sp.amu.Unlock()
	if dirty {
		sp.writeState(st)
	}
}

// saveAck notes what the manager has acknowledged. The state file is
// written by a goroutine of its own, at most once a second: the caller is
// the one that sends events to the manager, and it must not wait on this
// computer's disk (the source's file systems are frozen during the final
// copy, and a write to them waits until the thaw).
func (sp *Spool) saveAck(seq uint64) { sp.saveState(func() { sp.acked = seq }) }

// rename: the lines go on under another stream's name (Logger.renew).
func (sp *Spool) rename(stream string) {
	sp.saveState(func() { sp.stream, sp.renamed = stream, true })
}

func (sp *Spool) saveState(set func()) {
	sp.amu.Lock()
	set()
	if sp.saving {
		sp.amu.Unlock()
		return
	}
	sp.saving = true
	sp.amu.Unlock()
	go func() {
		for {
			sp.amu.Lock()
			wait := time.Second - time.Since(sp.lastSave)
			sp.amu.Unlock()
			if wait > 0 {
				time.Sleep(wait)
			}
			sp.amu.Lock()
			st := spoolState{Stream: sp.stream, Acked: sp.acked}
			sp.lastSave, sp.renamed = time.Now(), false
			sp.amu.Unlock()
			sp.writeState(st)
			sp.amu.Lock()
			if sp.acked == st.Acked && !sp.renamed || atomic.LoadInt32(&sp.closed) != 0 {
				sp.saving = false
				sp.amu.Unlock()
				return
			}
			sp.amu.Unlock()
		}
	}()
}

func (sp *Spool) writeState(st spoolState) {
	sp.wmu.Lock()
	defer sp.wmu.Unlock()
	if atomic.LoadInt32(&sp.closed) != 0 {
		return
	}
	b, _ := json.Marshal(st)
	tmp := filepath.Join(sp.dir, "state.json.tmp")
	if writeNew(tmp, b) == nil && os.Rename(tmp, filepath.Join(sp.dir, "state.json")) == nil {
		sp.amu.Lock()
		if st.Acked > sp.saved {
			sp.saved = st.Acked
		}
		sp.amu.Unlock()
	}
}

// writeNew writes a file that is made new: whatever is at path (a file
// left by a crash, or a link) is removed first, and the file is created
// only where nothing is (O_EXCL does not follow a link).
func writeNew(path string, b []byte) error {
	os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// spoolFiles: the files a spool directory holds that are worth keeping:
// the events (with their rotated segments), the state and the readable
// log.
func spoolFiles(dir string) []string {
	var out []string
	out = append(out, Segments(filepath.Join(dir, "events.jsonl"))...)
	out = append(out, filepath.Join(dir, "state.json"))
	out = append(out, Segments(filepath.Join(dir, "agent.log"))...)
	return out
}

// AdoptSpool moves the spool an earlier version kept in the folder from
// into the folder to, which is made private if it is not there. The folder
// from is used only when it is private to this user (checkPrivate): a
// folder another user made or can write to is left as it is and an error
// says why. Its files are opened without following links and must be
// plain files; they are copied, then removed, then from itself and its
// parent folder named hcimig when they are empty. Nothing is moved when to
// already holds events. It returns how many events moved that the manager
// has not acknowledged.
func AdoptSpool(from, to string) (int, error) {
	if err := checkPrivate(from); err != nil {
		return 0, err
	}
	if err := privateDir(to); err != nil {
		return 0, err
	}
	if len(Segments(filepath.Join(to, "events.jsonl"))) > 0 {
		return 0, fmt.Errorf("%s already holds a log spool", to)
	}
	var copied []string
	for _, src := range spoolFiles(from) {
		ok, err := copyPlain(src, filepath.Join(to, filepath.Base(src)))
		if err != nil {
			for _, c := range copied {
				os.Remove(c)
			}
			return 0, err
		}
		if ok {
			copied = append(copied, filepath.Join(to, filepath.Base(src)))
		}
	}
	for _, src := range spoolFiles(from) {
		os.Remove(src)
	}
	os.Remove(filepath.Join(from, "state.json.tmp"))
	if os.Remove(from) == nil && strings.EqualFold(filepath.Base(filepath.Dir(from)), "hcimig") {
		os.Remove(filepath.Dir(from))
	}
	n, _, _ := SpoolPending(to)
	return n, nil
}

// copyPlain copies the plain file src to the new file dst (0600). A
// missing src is not an error (false); a link or anything else that is
// not a plain file is.
func copyPlain(src, dst string) (bool, error) {
	in, err := os.OpenFile(src, os.O_RDONLY|noFollow, 0)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%s: %v", src, err)
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a plain file", src)
	}
	os.Remove(dst)
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false, err
	}
	_, err = io.Copy(out, in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err == nil, err
}

// SpoolPending reads a spool directory without changing it: the number of
// events in it that the manager has not acknowledged, and the time of the
// newest event (zero when there is none). For "hcimig logs" on the machine.
func SpoolPending(dir string) (pending int, newest time.Time, err error) {
	var st spoolState
	if b, e := os.ReadFile(filepath.Join(dir, "state.json")); e == nil {
		json.Unmarshal(b, &st)
	}
	segs := Segments(filepath.Join(dir, "events.jsonl"))
	if len(segs) == 0 {
		return 0, newest, os.ErrNotExist
	}
	for _, seg := range segs {
		f, e := os.Open(seg)
		if e != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 64<<10), 4<<20)
		for sc.Scan() {
			var h struct {
				Seq uint64    `json:"seq"`
				T   time.Time `json:"t"`
			}
			if json.Unmarshal(sc.Bytes(), &h) != nil {
				continue
			}
			if h.Seq > st.Acked {
				pending++
			}
			if h.T.After(newest) {
				newest = h.T
			}
		}
		f.Close()
	}
	return pending, newest, nil
}
