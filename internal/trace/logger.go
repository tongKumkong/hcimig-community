package trace

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// F is a set of event fields.
type F = map[string]interface{}

// Defaults of the in-memory buffer. Override with HCIMIG_LOG_BUFFER_EVENTS
// and HCIMIG_LOG_BUFFER_MB (see the README).
const (
	DefaultMaxEvents = 5000
	DefaultMaxBytes  = 16 << 20
	// ProgressEvery is the interval of progress events of long steps.
	ProgressEvery = 30 * time.Second
)

// Options configure a Logger.
type Options struct {
	Node string // host or node name
	Role string // manager | source | receiver
	// Stderr receives the human mirror ("HH:MM:SS message", info and
	// above). nil means os.Stderr; use io.Discard for none.
	Stderr io.Writer
	// File, if set, also receives every event as JSONL (rotated 20 MB x 3,
	// mode 0600).
	File string
	// Text, if set, receives the human lines (info and above, as on
	// stderr) with the date and the zone: a log a person can read on the
	// machine itself, also when it never reached the manager. Rotated at
	// TextMaxBytes (default 4 MB) keeping 2 older files: at most 3 times
	// that. Mode 0600; redacted like everything else.
	Text         string
	TextMaxBytes int64
	// MaxEvents and MaxBytes bound the in-memory buffer (0 = defaults).
	MaxEvents int
	MaxBytes  int64
	// Spool keeps events on local disk until the manager acknowledged them
	// (source agents only; never in the boot image).
	Spool *Spool
	// Sink is called synchronously for every event (the manager's store).
	Sink func(*Event)
}

type entry struct {
	seq     uint64
	keep    int
	level   string
	line    []byte
	dropped bool
}

type core struct {
	o      Options
	stderr io.Writer
	emu    sync.Mutex // stderr and text
	text   *RotFile
	// The readable log is written by its own goroutine: a caller must never
	// wait on this computer's disk. An agent that freezes the source's file
	// systems for the final copy logs while they are frozen, and a write to
	// a frozen file system waits until the thaw; written in the caller, the
	// first log line after the freeze stopped the agent that was to thaw
	// them (a Rocky Linux 9.6 on the lab, 2026-12-03: frozen until thawed
	// by hand). Lines wait in textq; when it is full they are counted and
	// the log says how many are missing.
	textq    chan []byte
	_        [0]atomic.Int64 // the 64-bit counters below on an 8-byte boundary, also in a 32-bit program (align32)
	textIn   uint64          // atomic: lines put into textq
	textOut  uint64          // atomic: lines the writer has finished with
	textLost uint64          // atomic: lines dropped because textq was full

	mu       sync.Mutex
	seq      uint64
	stream   string
	buf      []entry // ascending seq
	nlive    int
	nbytes   int64
	ndropped int // dropped entries still in buf (compaction trigger)
	q        [3][]uint64
	acked    uint64
	shipping bool // a shipper consumes the buffer: keep events until acked

	dropCount   map[string]int
	dropTotal   int
	lastDropMsg time.Time

	urgent chan struct{} // warn/error: ship now
	wake   chan struct{} // new event for the file/spool writer
	file   *RotFile
	wrote  uint64 // highest seq written to file/spool
	wmu    sync.Mutex
	wcond  *sync.Cond
}

// Logger records events. A nil *Logger is valid and does nothing, so
// packages can take an optional logger.
type Logger struct {
	c    *core
	job  string
	pass int
}

func newStream() string {
	b := make([]byte, 12)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func envInt(name string, def int64) int64 {
	var v int64
	if s := os.Getenv(name); s != "" {
		if _, err := fmt.Sscan(s, &v); err == nil && v > 0 {
			return v
		}
	}
	return def
}

// New creates a logger.
func New(o Options) *Logger {
	if o.MaxEvents <= 0 {
		o.MaxEvents = int(envInt("HCIMIG_LOG_BUFFER_EVENTS", DefaultMaxEvents))
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = envInt("HCIMIG_LOG_BUFFER_MB", DefaultMaxBytes>>20) << 20
	}
	c := &core{o: o, stderr: o.Stderr, urgent: make(chan struct{}, 1), wake: make(chan struct{}, 1), dropCount: map[string]int{}}
	if c.stderr == nil {
		c.stderr = &stuckGuard{w: os.Stderr}
	}
	c.wcond = sync.NewCond(&c.wmu)
	c.stream = newStream()
	if o.Spool != nil {
		c.stream, c.acked = o.Spool.stream, o.Spool.acked
		c.seq = o.Spool.lastSeq
		if c.seq < c.acked {
			c.seq = c.acked
		}
		c.wrote = c.seq
		c.shipping = true
		for _, line := range o.Spool.pending {
			var e Event
			if jsonUnmarshal(line, &e) == nil && e.Seq > c.acked {
				c.add(entry{seq: e.Seq, keep: e.keep(), level: e.Level, line: line})
			}
		}
		o.Spool.pending = nil
	}
	if o.File != "" {
		c.file = &RotFile{Path: o.File, MaxBytes: 20 << 20, Keep: 3}
	}
	if o.Text != "" {
		max := o.TextMaxBytes
		if max <= 0 {
			max = 4 << 20
		}
		c.text = &RotFile{Path: o.Text, MaxBytes: max, Keep: 2}
		// The readable log in the spool's folder: never through a link.
		c.text.NoFollow = o.Spool != nil && filepath.Clean(filepath.Dir(o.Text)) == filepath.Clean(o.Spool.Dir())
		c.textq = make(chan []byte, textQueueLen)
		go c.textWriter()
	}
	if c.file != nil || o.Spool != nil {
		go c.writer()
	}
	return &Logger{c: c}
}

// Stream identifies this event stream (a process, or a spool that survives
// restarts). Sequence numbers are unique within a stream.
func (l *Logger) Stream() string {
	if l == nil {
		return ""
	}
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.stream
}

// renew: the manager has numbers of this stream up to known. When that is more than
// were ever given here, the machine's disks were set back (a snapshot, a restore) and
// the numbers with them: what is written from now on would pass for lines the manager
// has. Then the stream gets a new name, and what is not acknowledged is sent
// again under it (the lab, 2026-12-25: 218 lines of a source, with the moment of its
// final copy among them, were acknowledged and thrown away).
func (l *Logger) renew(stream string, known uint64) bool {
	c := l.c
	c.mu.Lock()
	if c.stream != stream || known <= c.seq {
		c.mu.Unlock()
		return false
	}
	c.stream = newStream()
	stream = c.stream
	c.mu.Unlock()
	if c.o.Spool != nil {
		c.o.Spool.rename(stream)
	}
	return true
}

// ClockSet: this machine's clock was moved by d after the line seq. The lines up to that one
// which the manager does not have yet are put on the new clock: it takes the time of a line
// for that of the clock at the sending.
func (l *Logger) ClockSet(seq uint64, d time.Duration) {
	c := l.c
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.buf {
		b := &c.buf[i]
		var e Event
		if b.seq > seq || b.dropped || jsonUnmarshal(b.line, &e) != nil {
			continue
		}
		e.T = e.T.Add(d)
		line := MarshalLine(&e)
		c.nbytes += int64(len(line) - len(b.line))
		b.line = line
	}
}

// SetNode changes the node name stamped on new events (after enrollment).
func (l *Logger) SetNode(name string) {
	if l == nil {
		return
	}
	l.c.mu.Lock()
	l.c.o.Node = name
	l.c.mu.Unlock()
}

// With returns a logger whose events belong to a job and pass.
func (l *Logger) With(job string, pass int) *Logger {
	if l == nil {
		return nil
	}
	return &Logger{c: l.c, job: job, pass: pass}
}

// Job returns the job this logger is bound to.
func (l *Logger) Job() string {
	if l == nil {
		return ""
	}
	return l.job
}

// Pass returns the pass this logger is bound to.
func (l *Logger) Pass() int {
	if l == nil {
		return 0
	}
	return l.pass
}

// Log records an event. It never blocks on the network or on disk (except
// the stderr mirror and the optional synchronous Sink).
func (l *Logger) Log(e Event) {
	if l == nil {
		return
	}
	c := l.c
	if e.T.IsZero() {
		e.T = time.Now()
	}
	e.T = e.T.UTC()
	if e.Level == "" {
		e.Level = Info
	}
	if e.Job == "" {
		e.Job = l.job
	}
	if e.Pass == 0 {
		e.Pass = l.pass
	}
	e = e.Redacted()
	c.mu.Lock()
	if e.Node == "" {
		e.Node = c.o.Node
	}
	if e.Role == "" {
		e.Role = c.o.Role
	}
	c.seq++
	e.Seq = c.seq
	line := MarshalLine(&e)
	c.add(entry{seq: e.Seq, keep: e.keep(), level: e.Level, line: line})
	note := c.dropTotal > 0 && time.Since(c.lastDropMsg) > 5*time.Second && e.Step != "log.dropped"
	c.mu.Unlock()

	if c.file != nil || c.o.Spool != nil {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	if LevelRank(e.Level) >= 2 {
		select {
		case c.urgent <- struct{}{}:
		default:
		}
	}
	if c.o.Sink != nil {
		c.o.Sink(&e)
	}
	if LevelRank(e.Level) >= 1 {
		c.mirror(&e)
	}
	if note {
		l.DropNote()
	}
}

func (c *core) mirror(e *Event) {
	msg := e.Msg
	if e.Err != "" && !strings.Contains(msg, e.Err) {
		msg += ": " + e.Err
	}
	c.emu.Lock()
	fmt.Fprintf(c.stderr, "%s %s\n", e.T.Local().Format("15:04:05"), msg)
	if c.text != nil {
		where := ""
		if e.Job != "" {
			where = fmt.Sprintf(" [job %s pass %d]", e.Job, e.Pass)
		}
		ln := []byte(fmt.Sprintf("%s %-5s%s %s\n", e.T.Local().Format("2006-01-02 15:04:05 -0700"), e.Level, where, strings.ReplaceAll(msg, "\n", " | ")))
		select {
		case c.textq <- ln:
			atomic.AddUint64(&c.textIn, 1)
		default:
			atomic.AddUint64(&c.textLost, 1)
		}
	}
	c.emu.Unlock()
}

// textQueueLen: how many lines of the readable log may wait for the disk.
var textQueueLen = 8192

// textWriter writes the readable log. It alone waits when the disk does.
func (c *core) textWriter() {
	for ln := range c.textq {
		c.emu.Lock()
		t := c.text
		c.emu.Unlock()
		if t != nil {
			if n := atomic.SwapUint64(&c.textLost, 0); n > 0 {
				t.Write([]byte(fmt.Sprintf("%s warn  %d line(s) are missing here: this log could not be written for a while (the disk did not take writes)\n", time.Now().Format("2006-01-02 15:04:05 -0700"), n)))
			}
			t.Write(ln)
		}
		atomic.AddUint64(&c.textOut, 1)
	}
}

// flushText waits until the lines mirrored so far are in the readable log,
// at most until deadline.
func (c *core) flushText(deadline time.Time) {
	if c.textq == nil {
		return
	}
	target := atomic.LoadUint64(&c.textIn)
	for atomic.LoadUint64(&c.textOut) < target && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
}

// add appends to the buffer and enforces its bounds. c.mu held.
func (c *core) add(en entry) {
	c.buf = append(c.buf, en)
	c.nlive++
	c.nbytes += int64(len(en.line))
	if c.shipping {
		c.q[en.keep] = append(c.q[en.keep], en.seq)
	}
	for c.nlive > 1 && (c.nlive > c.o.MaxEvents || c.nbytes > c.o.MaxBytes) {
		if !c.dropOne() {
			break
		}
	}
	if c.ndropped > 64 && c.ndropped > len(c.buf)/2 {
		c.compact()
	}
}

func (c *core) find(seq uint64) int {
	i := sort.Search(len(c.buf), func(i int) bool { return c.buf[i].seq >= seq })
	if i < len(c.buf) && c.buf[i].seq == seq {
		return i
	}
	return -1
}

// dropOne removes the oldest event of the lowest keep class. Without a
// shipper the buffer is plain recent history: the oldest event goes and
// nothing is reported.
func (c *core) dropOne() bool {
	if !c.shipping {
		for len(c.buf) > 1 {
			e := c.buf[0]
			c.buf = c.buf[1:]
			if e.dropped {
				c.ndropped--
				continue
			}
			c.nlive--
			c.nbytes -= int64(len(e.line))
			return true
		}
		return false
	}
	for k := 0; k < 3; k++ {
		for len(c.q[k]) > 0 {
			s := c.q[k][0]
			c.q[k] = c.q[k][1:]
			i := c.find(s)
			if i < 0 || c.buf[i].dropped {
				continue
			}
			c.markDropped(i, true)
			return true
		}
	}
	return false
}

func (c *core) markDropped(i int, count bool) {
	en := &c.buf[i]
	en.dropped = true
	c.nlive--
	c.nbytes -= int64(len(en.line))
	en.line = nil
	c.ndropped++
	if count {
		c.dropTotal++
		c.dropCount[en.level]++
	}
}

func (c *core) compact() {
	out := make([]entry, 0, c.nlive+16)
	for _, e := range c.buf {
		if !e.dropped {
			out = append(out, e)
		}
	}
	c.buf, c.ndropped = out, 0
	if !c.shipping {
		c.q = [3][]uint64{}
	}
}

// DropNote records "N events dropped" if events were dropped since the last
// note, so the gap is visible in the trail.
func (l *Logger) DropNote() {
	if l == nil {
		return
	}
	c := l.c
	c.mu.Lock()
	if c.dropTotal == 0 {
		c.mu.Unlock()
		return
	}
	n, counts := c.dropTotal, c.dropCount
	c.dropTotal, c.dropCount, c.lastDropMsg = 0, map[string]int{}, time.Now()
	c.mu.Unlock()
	var parts []string
	for _, lv := range []string{Debug, Info, Warn, Error} {
		if counts[lv] > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", lv, counts[lv]))
		}
	}
	f := F{"dropped": n}
	for k, v := range counts {
		f["dropped_"+k] = v
	}
	l.Log(Event{Level: Warn, Step: "log.dropped", Msg: fmt.Sprintf("%d events dropped because the log buffer was full while the manager could not be reached (levels: %s)",
		n, strings.Join(parts, ", ")), F: f})
}

// Pending returns encoded events after seq, at most maxN events and about
// maxBytes, oldest first, and the highest sequence number issued so far.
func (l *Logger) Pending(after uint64, maxN int, maxBytes int) (lines [][]byte, last uint64) {
	c := l.c
	c.mu.Lock()
	defer c.mu.Unlock()
	i := sort.Search(len(c.buf), func(i int) bool { return c.buf[i].seq > after })
	size := 0
	for ; i < len(c.buf) && len(lines) < maxN; i++ {
		e := c.buf[i]
		if e.dropped {
			continue
		}
		if len(lines) > 0 && size+len(e.line) > maxBytes {
			break
		}
		lines = append(lines, e.line)
		size += len(e.line)
	}
	return lines, c.seq
}

// Acked tells the buffer that everything up to seq is safe at the manager.
func (l *Logger) Acked(seq uint64) {
	c := l.c
	c.mu.Lock()
	if seq > c.seq {
		seq = c.seq
	}
	if seq <= c.acked {
		c.mu.Unlock()
		return
	}
	c.acked = seq
	i := sort.Search(len(c.buf), func(i int) bool { return c.buf[i].seq > seq })
	for _, e := range c.buf[:i] {
		if !e.dropped {
			c.nlive--
			c.nbytes -= int64(len(e.line))
		} else {
			c.ndropped--
		}
	}
	c.buf = append([]entry(nil), c.buf[i:]...)
	for k := range c.q {
		j := 0
		for j < len(c.q[k]) && c.q[k][j] <= seq {
			j++
		}
		c.q[k] = append([]uint64(nil), c.q[k][j:]...)
	}
	c.mu.Unlock()
	if c.o.Spool != nil {
		c.o.Spool.saveAck(seq)
	}
}

// AckedSeq returns the highest acknowledged sequence number.
func (l *Logger) AckedSeq() uint64 {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.acked
}

// LastSeq returns the highest sequence number issued.
func (l *Logger) LastSeq() uint64 {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.seq
}

// setShipping marks the buffer as consumed by a shipper.
func (l *Logger) setShipping() {
	l.c.mu.Lock()
	l.c.shipping = true
	l.c.mu.Unlock()
}

// Recent returns up to n of the newest buffered events (decoded).
func (l *Logger) Recent(n int) []Event {
	if l == nil {
		return nil
	}
	c := l.c
	c.mu.Lock()
	var lines [][]byte
	for i := len(c.buf) - 1; i >= 0 && len(lines) < n; i-- {
		if !c.buf[i].dropped {
			lines = append(lines, c.buf[i].line)
		}
	}
	c.mu.Unlock()
	out := make([]Event, 0, len(lines))
	for i := len(lines) - 1; i >= 0; i-- {
		var e Event
		if jsonUnmarshal(lines[i], &e) == nil {
			out = append(out, e)
		}
	}
	return out
}

// BufferStats returns the number of buffered events and their size.
func (l *Logger) BufferStats() (events int, bytes int64) {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.nlive, l.c.nbytes
}

// writer copies new events to the JSONL file and the spool in the
// background, so a slow disk never delays the caller of Log.
func (c *core) writer() {
	for range c.wake {
		c.writeOut()
	}
}

func (c *core) writeOut() {
	for {
		c.mu.Lock()
		i := sort.Search(len(c.buf), func(i int) bool { return c.buf[i].seq > c.wrote })
		var lines [][]byte
		last := c.wrote
		for ; i < len(c.buf) && len(lines) < 1000; i++ {
			if !c.buf[i].dropped {
				lines = append(lines, c.buf[i].line)
			}
			last = c.buf[i].seq
		}
		if i >= len(c.buf) {
			last = c.seq // everything issued is collected (or acknowledged already)
		}
		c.mu.Unlock()
		if len(lines) == 0 && last == c.wroteSeq() {
			return
		}
		for _, ln := range lines {
			if c.file != nil {
				c.file.Write(ln)
			}
			if c.o.Spool != nil {
				c.o.Spool.write(ln)
			}
		}
		c.wmu.Lock()
		c.wrote = last
		c.wcond.Broadcast()
		c.wmu.Unlock()
		if len(lines) < 1000 {
			return
		}
	}
}

func (c *core) wroteSeq() uint64 {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	return c.wrote
}

// TextPath is the human-readable log file ("" when there is none).
func (l *Logger) TextPath() string {
	if l == nil {
		return ""
	}
	return l.c.o.Text
}

// SpoolDir is the directory of the disk spool ("" when there is none).
func (l *Logger) SpoolDir() string {
	if l == nil || l.c.o.Spool == nil {
		return ""
	}
	return l.c.o.Spool.Dir()
}

// CloseSpool stops writing events to the disk spool, for good (a source
// agent that removes itself). Events keep going to the manager from memory.
// It returns the spool's directory ("" when there is none).
func (l *Logger) CloseSpool() string {
	if l == nil {
		return ""
	}
	l.c.flushText(time.Now().Add(2 * time.Second))
	l.c.emu.Lock()
	if l.c.text != nil {
		l.c.text.Shut() // removed with the spool: no more lines in it, not even one on its way
		l.c.text = nil
	}
	l.c.emu.Unlock()
	if l.c.o.Spool == nil {
		return ""
	}
	l.c.o.Spool.Close()
	return l.c.o.Spool.Dir()
}

// SyncFiles waits (at most timeout) until every event so far is in the file
// and the spool, and flushes them to disk.
func (l *Logger) SyncFiles(timeout time.Duration) {
	if l == nil {
		return
	}
	c := l.c
	c.flushText(time.Now().Add(timeout))
	if c.file == nil && c.o.Spool == nil {
		return
	}
	target := l.LastSeq()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	deadline := time.Now().Add(timeout)
	for c.wroteSeq() < target && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if c.file != nil {
		c.file.Sync()
	}
	if c.o.Spool != nil {
		c.o.Spool.sync()
	}
}

// ---------------------------------------------------------------------------
// Convenience

func (l *Logger) logMsg(level, step, ph, msg string, f F) {
	l.Log(Event{Level: level, Step: step, Ph: ph, Msg: msg, F: f})
}

// Debugf, Infof, Warnf and Errorf record a plain line.
func (l *Logger) Debugf(format string, a ...interface{}) {
	l.logMsg(Debug, "", "", sprintf(format, a), nil)
}
func (l *Logger) Infof(format string, a ...interface{}) {
	l.logMsg(Info, "", "", sprintf(format, a), nil)
}
func (l *Logger) Warnf(format string, a ...interface{}) {
	l.logMsg(Warn, "", "", sprintf(format, a), nil)
}
func (l *Logger) Errorf(format string, a ...interface{}) {
	l.logMsg(Error, "", "", sprintf(format, a), nil)
}

// Logf records a line whose level is guessed from the text the way the
// existing messages are written ("WARNING: ...", "... FAILED ..."). It is the
// drop-in replacement for the old logf.
func (l *Logger) Logf(format string, a ...interface{}) {
	msg := sprintf(format, a)
	l.logMsg(GuessLevel(msg), "", "", msg, nil)
}

// Event records an event with a step and fields.
func (l *Logger) Event(level, step, msg string, f F) { l.logMsg(level, step, "", msg, f) }

// Done records a step that finished at once.
func (l *Logger) Done(step, msg string, f F) { l.logMsg(Info, step, PhOK, msg, f) }

// Skipped records a step that was not needed.
func (l *Logger) Skipped(step, reason string, f F) { l.logMsg(Info, step, PhSkip, reason, f) }

// Failed records a step that failed without a span.
func (l *Logger) Failed(step, msg string, err error, f F) {
	e := Event{Level: Error, Step: step, Ph: PhFail, Msg: msg, F: f}
	if err != nil {
		e.Err = err.Error()
	}
	l.Log(e)
}

func sprintf(format string, a []interface{}) string {
	if len(a) == 0 {
		return format
	}
	return fmt.Sprintf(format, a...)
}

// GuessLevel maps the wording of a free-text line to a level.
func GuessLevel(msg string) string {
	m := strings.TrimSpace(msg)
	if i := strings.IndexByte(m, '\n'); i >= 0 {
		m = m[:i] // the first line decides (multi-line dumps quote other text)
	}
	switch {
	case strings.HasPrefix(m, "ERROR"), strings.HasPrefix(m, "CLEANUP PROBLEM"), strings.Contains(m, "FAILED"):
		return Error
	case strings.HasPrefix(m, "WARNING"), strings.HasPrefix(m, "WARN"), strings.Contains(m, " WARN: "):
		return Warn
	}
	return Info
}

// ---------------------------------------------------------------------------
// Spans

// Span is one named step in progress. End records its duration and outcome
// as one event.
type Span struct {
	l        *Logger
	name     string
	start    time.Time
	mu       sync.Mutex
	f        F
	ended    int32
	lastProg time.Time
}

// Step starts a named step and records its start (debug level).
func (l *Logger) Step(name string, f F) *Span {
	s := &Span{l: l, name: name, start: time.Now(), f: F{}, lastProg: time.Now()}
	for k, v := range f {
		s.f[k] = v
	}
	if l != nil {
		l.Log(Event{Level: Debug, Step: name, Ph: PhStart, Msg: name + " started", F: copyF(f)})
	}
	return s
}

func copyF(f F) F {
	if len(f) == 0 {
		return nil
	}
	o := make(F, len(f))
	for k, v := range f {
		o[k] = v
	}
	return o
}

// Name returns the step name.
func (s *Span) Name() string { return s.name }

// Logger returns the logger of the span.
func (s *Span) Logger() *Logger { return s.l }

// Set adds a field to the end event (and to later events of the span).
func (s *Span) Set(k string, v interface{}) {
	s.mu.Lock()
	s.f[k] = v
	s.mu.Unlock()
}

// Fields returns a copy of the span's fields.
func (s *Span) Fields() F {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyF(s.f)
}

func (s *Span) ev(level, ph, msg string, f F) {
	if s.l == nil {
		return
	}
	s.l.Log(Event{Level: level, Step: s.name, Ph: ph, Msg: msg, F: f})
}

// Debugf, Infof, Warnf and Errorf record a line belonging to the step.
func (s *Span) Debugf(format string, a ...interface{}) { s.ev(Debug, "", sprintf(format, a), nil) }
func (s *Span) Infof(format string, a ...interface{})  { s.ev(Info, "", sprintf(format, a), nil) }
func (s *Span) Warnf(format string, a ...interface{})  { s.ev(Warn, "", sprintf(format, a), nil) }
func (s *Span) Errorf(format string, a ...interface{}) { s.ev(Error, "", sprintf(format, a), nil) }

// Logf records a line of the step with a level guessed from its text. Use
// it as the Logf callback of a package while the step runs.
func (s *Span) Logf(format string, a ...interface{}) {
	msg := sprintf(format, a)
	s.ev(GuessLevel(msg), "", msg, nil)
}

// Event records an event of the step with fields.
func (s *Span) Event(level, msg string, f F) { s.ev(level, "", msg, f) }

// Progress records a debug progress event, at most every ProgressEvery
// (force ignores the interval).
func (s *Span) Progress(msg string, f F, force bool) {
	s.mu.Lock()
	if !force && time.Since(s.lastProg) < ProgressEvery {
		s.mu.Unlock()
		return
	}
	s.lastProg = time.Now()
	s.mu.Unlock()
	if f == nil {
		f = F{}
	}
	f["elapsed_s"] = int64(time.Since(s.start).Seconds())
	s.ev(Debug, PhProgress, msg, f)
}

// Elapsed is the time since the step started.
func (s *Span) Elapsed() time.Duration { return time.Since(s.start) }

// End records the outcome: ok when err is nil, otherwise failed with the
// error text. It returns err so it can wrap a return statement. Only the
// first call counts.
func (s *Span) End(err error) error { return s.EndMsg(err, "") }

// EndMsg is End with a message for the end event.
func (s *Span) EndMsg(err error, msg string) error {
	if !atomic.CompareAndSwapInt32(&s.ended, 0, 1) {
		return err
	}
	d := time.Since(s.start)
	f := s.Fields()
	e := Event{Step: s.name, DurMS: d.Milliseconds(), F: f}
	if err != nil {
		e.Level, e.Ph, e.Err = Error, PhFail, err.Error()
		if msg == "" {
			msg = fmt.Sprintf("%s FAILED after %s", s.name, short(d))
		}
	} else {
		e.Level, e.Ph = Info, PhOK
		if msg == "" {
			msg = fmt.Sprintf("%s done in %s", s.name, short(d))
		}
	}
	e.Msg = msg
	if s.l != nil {
		s.l.Log(e)
	}
	return err
}

// Skip records that the step was not needed or not possible.
func (s *Span) Skip(reason string) {
	if !atomic.CompareAndSwapInt32(&s.ended, 0, 1) {
		return
	}
	if s.l != nil {
		s.l.Log(Event{Level: Info, Step: s.name, Ph: PhSkip, Msg: reason, DurMS: time.Since(s.start).Milliseconds(), F: s.Fields()})
	}
}

// Ended reports whether End or Skip was called.
func (s *Span) Ended() bool { return atomic.LoadInt32(&s.ended) != 0 }

func short(d time.Duration) string {
	switch {
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

// ErrString returns the text of err or "".
func ErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
