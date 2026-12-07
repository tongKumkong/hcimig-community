package trace

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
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
	got, err := s.Send(ctx, EncodeBatch(s.L.Stream(), acked+1, lines))
	if err != nil {
		return false, err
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
	closed   int32      // atomic: Close was called, the directory is no longer written
	cmu      sync.Mutex // write against Close (never held during state writes)
}

type spoolState struct {
	Stream string `json:"stream"`
	Acked  uint64 `json:"acked"`
}

// OpenSpool opens or creates a spool. maxBytes <= 0 means the default.
func OpenSpool(dir string, maxBytes int64) (*Spool, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultSpoolBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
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
		f, err := os.Open(seg)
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
	sp.file = &RotFile{Path: path, MaxBytes: maxBytes / 4, Keep: 3}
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
	dirty := sp.acked != sp.saved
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
func (sp *Spool) saveAck(stream string, seq uint64) {
	sp.amu.Lock()
	sp.acked = seq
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
			st := spoolState{Stream: stream, Acked: sp.acked}
			sp.lastSave = time.Now()
			sp.amu.Unlock()
			sp.writeState(st)
			sp.amu.Lock()
			if sp.acked == st.Acked || atomic.LoadInt32(&sp.closed) != 0 {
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
	if os.WriteFile(tmp, b, 0o600) == nil && os.Rename(tmp, filepath.Join(sp.dir, "state.json")) == nil {
		sp.amu.Lock()
		if st.Acked > sp.saved {
			sp.saved = st.Acked
		}
		sp.amu.Unlock()
	}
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
