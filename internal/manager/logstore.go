package manager

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// logStore keeps every event the manager sees, in arrival order:
//
//	<data>/logs/job-<id>.jsonl   everything about one job, from every component
//	<data>/logs/manager.jsonl    the manager's own events that belong to no job
//	<data>/logs/node-<id>.jsonl  node events that belong to no job
//
// Files rotate at 20 MB (job files keep all their segments; manager and node
// files keep 3). The total is capped (default 500 MB, less on a small disk and
// on one that is short of room, see limit): the oldest logs of
// finished or removed jobs go first, then old manager/node segments, and
// only then the oldest rotated segments of jobs still running (their current
// file is never deleted). Directory 0700, files 0600. At most maxOpenLogs
// files are kept open; the one written longest ago is closed first and
// opened again at its next event.
// Writes go straight to the operating system; they are synced to disk at
// most once a second.
type logStore struct {
	dir    string
	cap    int64
	isLive func(job string) bool // nil: every job is live
	// warn: says that the logs stay over the cap (nil: nobody to tell).
	warn     func(msg string, f trace.F)
	warnedAt time.Time
	// room: the free room of the disk of a folder and its size (freeRoomOf).
	room func(dir string) (free, size int64, err error)
	tidy sync.Mutex // one enforce at a time

	mu     sync.Mutex
	files  map[string]*trace.RotFile
	lastRT time.Time
	high   map[string]streamEnd // node and stream -> what is stored of it
	rates  map[string]*bucket
	kick   chan struct{}
	// maxOpen: files kept open at once (maxOpenLogs).
	maxOpen int
}

// Defaults; HCIMIG_LOG_CAP_MB overrides the cap.
const defaultLogCap = 500 << 20

// logSegmentSize is where log files rotate (a variable for tests).
var logSegmentSize int64 = 20 << 20

// maxOpenLogs: files kept open at once (logStore.maxOpen; tests set less).
const maxOpenLogs = 256

func newLogStore(dataDir string, cap int64) (*logStore, error) {
	dir := filepath.Join(dataDir, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	os.Chmod(dir, 0o700)
	if cap <= 0 {
		cap = defaultLogCap
	}
	return &logStore{dir: dir, cap: cap, files: map[string]*trace.RotFile{}, high: map[string]streamEnd{}, rates: map[string]*bucket{}, kick: make(chan struct{}, 1), maxOpen: maxOpenLogs, room: freeRoomOf}, nil
}

// run syncs dirty files once a second, closes idle ones and enforces the cap.
func (s *logStore) run() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-t.C:
		case <-s.kick:
			s.enforce()
			continue
		}
		n++
		s.mu.Lock()
		files := make(map[string]*trace.RotFile, len(s.files))
		for k, f := range s.files {
			files[k] = f
		}
		s.mu.Unlock()
		for k, f := range files {
			f.Sync()
			if lw := f.LastWrite(); !lw.IsZero() && time.Since(lw) > 5*time.Minute {
				s.mu.Lock()
				if s.files[k] == f {
					f.Close()
					delete(s.files, k)
				}
				s.mu.Unlock()
			}
		}
		s.closeOldest()
		if n%60 == 0 {
			s.enforce()
		}
	}
}

func safeID(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, id)
}

func (s *logStore) jobPath(id string) string { return filepath.Join(s.dir, "job-"+safeID(id)+".jsonl") }

func (s *logStore) fileFor(e *trace.Event) *trace.RotFile {
	var key, path string
	keep := 3
	switch {
	case e.Job != "":
		key, path, keep = "job-"+e.Job, s.jobPath(e.Job), -1
	case e.NodeID == "" || e.NodeID == "manager":
		key, path = "manager", filepath.Join(s.dir, "manager.jsonl")
	default:
		key, path = "node-"+e.NodeID, filepath.Join(s.dir, "node-"+safeID(e.NodeID)+".jsonl")
	}
	f := s.files[key]
	if f == nil {
		f = &trace.RotFile{Path: path, MaxBytes: logSegmentSize, Keep: keep, OnRotate: s.poke}
		s.files[key] = f
	}
	return f
}

func (s *logStore) poke() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// append stores events in arrival order, stamping the manager's receive time
// (strictly increasing, so it can serve as a cursor).
func (s *logStore) append(evs ...*trace.Event) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range evs {
		rt := time.Now().UTC()
		if !rt.After(s.lastRT) {
			rt = s.lastRT.Add(time.Microsecond)
		}
		s.lastRT, e.RT = rt, rt
		s.fileFor(e).Write(trace.MarshalLine(e))
	}
}

// ---------------------------------------------------------------------------
// Node batches

// bucket is a token bucket for one node: events and bytes per second.
type bucket struct {
	ev, by float64
	last   time.Time
}

const (
	nodeEventsPerSec = 2000
	nodeEventsBurst  = 20000
	nodeBytesPerSec  = 2 << 20
	nodeBytesBurst   = 32 << 20
)

var errSlowDown = errors.New("too many log events from this node; slow down")

func (s *logStore) allow(node string, events, bytes int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.rates[node]
	now := time.Now()
	if b == nil {
		b = &bucket{ev: nodeEventsBurst, by: nodeBytesBurst, last: now}
		s.rates[node] = b
	}
	dt := now.Sub(b.last).Seconds()
	b.last = now
	b.ev += dt * nodeEventsPerSec
	b.by += dt * nodeBytesPerSec
	if b.ev > nodeEventsBurst {
		b.ev = nodeEventsBurst
	}
	if b.by > nodeBytesBurst {
		b.by = nodeBytesBurst
	}
	if b.ev < float64(events) || b.by < float64(bytes) {
		return false
	}
	b.ev -= float64(events)
	b.by -= float64(bytes)
	return true
}

// dedupe filters a node's batch: lines it sent before are dropped. It returns
// the events to store and the new acknowledged seq.
//
// A line with a number that is known was sent before, unless it was written later
// than every line there is: then the machine was set back to a snapshot, or
// restored, and its numbers with it (its stream's name is on its disk). By the
// node too: a clone of a machine with the agent has the same name of the stream.
func (s *logStore) dedupe(node, stream string, evs []*trace.Event) ([]*trace.Event, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := node + "\x00" + stream
	hi := s.high[k]
	var out []*trace.Event
	for _, e := range evs {
		if e.Seq <= hi.seq && !e.T.After(hi.t) {
			continue
		}
		hi.seq = e.Seq
		if e.T.After(hi.t) {
			hi.t = e.T
		}
		out = append(out, e)
	}
	s.high[k] = hi
	return out, hi.seq
}

// streamEnd is what is known of a stream: the highest number of a line, and the
// latest time any line of it was written.
type streamEnd struct {
	seq uint64
	t   time.Time
}

// ---------------------------------------------------------------------------
// Reading

type trailQuery struct {
	Level string
	Since time.Time
	Limit int
	Step  string
}

func (q *trailQuery) match(e *trace.Event) bool {
	if trace.LevelRank(e.Level) < trace.LevelRank(q.Level) {
		return false
	}
	if q.Step != "" && e.Step != q.Step && !strings.HasPrefix(e.Step, q.Step+".") {
		return false
	}
	return q.Since.IsZero() || e.RT.After(q.Since)
}

// scan calls f for every event of the given files, in order, until f
// returns false.
func scanFiles(paths []string, f func(e *trace.Event, raw []byte) bool) error {
	for _, p := range paths {
		fh, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 64<<10), 16<<20)
		for sc.Scan() {
			var e trace.Event
			if json.Unmarshal(sc.Bytes(), &e) != nil {
				continue
			}
			if !f(&e, sc.Bytes()) {
				fh.Close()
				return nil
			}
		}
		fh.Close()
	}
	return nil
}

func (s *logStore) jobFiles(id string) []string { return trace.Segments(s.jobPath(id)) }

// trail returns the matching events of a job: the last Limit ones, or with
// Since the first Limit after it. more reports that there were more.
func (s *logStore) trail(job string, q trailQuery) (out []trace.Event, more bool) {
	if q.Limit <= 0 {
		q.Limit = 2000
	}
	scanFiles(s.jobFiles(job), func(e *trace.Event, _ []byte) bool {
		if !q.match(e) {
			return true
		}
		if !q.Since.IsZero() && len(out) >= q.Limit {
			more = true
			return false
		}
		out = append(out, *e)
		if q.Since.IsZero() && len(out) > q.Limit*2 {
			out = append([]trace.Event(nil), out[len(out)-q.Limit:]...)
			more = true
		}
		return true
	})
	if len(out) > q.Limit {
		out = append([]trace.Event(nil), out[len(out)-q.Limit:]...)
		more = true
	}
	return out, more
}

// ---------------------------------------------------------------------------
// Size cap

type logFile struct {
	path string
	size int64
	mod  time.Time
	job  string // for job files
}

func (s *logStore) usage() (total int64, files []logFile) {
	ents, _ := os.ReadDir(s.dir)
	for _, de := range ents {
		fi, err := de.Info()
		if err != nil || fi.IsDir() {
			continue
		}
		if strings.HasPrefix(de.Name(), auditFileName) {
			// The audit record is not a log to be tidied away: who did what
			// is kept for its own ten files (audit.go), whatever the
			// machines' logs need. Neither counted here nor deleted.
			continue
		}
		lf := logFile{path: filepath.Join(s.dir, de.Name()), size: fi.Size(), mod: fi.ModTime()}
		if n := de.Name(); strings.HasPrefix(n, "job-") {
			if i := strings.Index(n, ".jsonl"); i > 4 {
				lf.job = n[4:i]
			}
		}
		total += lf.size
		files = append(files, lf)
	}
	return total, files
}

// logsLeast: what the logs may always take, however short of room the disk is
// (a tenth of a very small one).
const logsLeast = 64 << 20

// limit: how much the logs, which take total now, may take in all. That is
// their cap; where nobody set one, at most two fifths of a small disk; and less
// as soon as the disk is short of room (roomWanted): the state of the machines
// goes before their old logs.
func (s *logStore) limit(total int64) int64 {
	n := s.cap
	free, size, err := s.room(s.dir)
	if err != nil || size <= 0 {
		return n
	}
	if n == defaultLogCap && n > size/5*2 {
		n = size / 5 * 2
	}
	if want := roomWanted(size); free < want && n > total-(want*3/2-free) {
		n = total - (want*3/2 - free)
	}
	least := int64(logsLeast)
	if least > size/10 {
		least = size / 10
	}
	if least > s.cap {
		least = s.cap
	}
	if n < least {
		n = least
	}
	return n
}

// enforce deletes logs until the total is under the limit: whole logs of
// finished or removed jobs first (least recently written first), then
// rotated manager and node segments, oldest first. Live jobs are never
// touched, nor is the audit record (usage).
func (s *logStore) enforce() {
	s.tidy.Lock()
	defer s.tidy.Unlock()
	total, files := s.usage()
	limit := s.limit(total)
	if total <= limit {
		return
	}
	type jobSet struct {
		id    string
		size  int64
		mod   time.Time
		paths []string
	}
	jobs := map[string]*jobSet{}
	var rotated []logFile
	for _, f := range files {
		switch {
		case f.job != "":
			js := jobs[f.job]
			if js == nil {
				js = &jobSet{id: f.job}
				jobs[f.job] = js
			}
			js.size += f.size
			js.paths = append(js.paths, f.path)
			if f.mod.After(js.mod) {
				js.mod = f.mod
			}
		case !strings.HasSuffix(f.path, ".jsonl"):
			rotated = append(rotated, f)
		}
	}
	var dead []*jobSet
	for id, js := range jobs {
		if s.isLive == nil || !s.isLive(id) {
			dead = append(dead, js)
		}
	}
	sort.Slice(dead, func(a, b int) bool { return dead[a].mod.Before(dead[b].mod) })
	for _, js := range dead {
		if total <= limit {
			return
		}
		s.mu.Lock()
		if f := s.files["job-"+js.id]; f != nil {
			f.Close()
			delete(s.files, "job-"+js.id)
		}
		for _, p := range js.paths {
			os.Remove(p)
		}
		s.mu.Unlock()
		total -= js.size
	}
	sort.Slice(rotated, func(a, b int) bool { return rotated[a].mod.Before(rotated[b].mod) })
	for _, f := range rotated {
		if total <= limit {
			return
		}
		os.Remove(f.path)
		total -= f.size
	}
	// Still over: rotated segments of running jobs, from the job that has
	// the most log first (one noisy job does not take the history of
	// thousands of quiet ones), each job's oldest segment first: the oldest
	// has the highest number, so no gap is left in what its trail reads.
	// Their current files stay.
	byJob := map[string][]logFile{}
	jobSize := map[string]int64{}
	for _, f := range files {
		if f.job != "" && s.isLive != nil && s.isLive(f.job) {
			jobSize[f.job] += f.size
			if !strings.HasSuffix(f.path, ".jsonl") {
				byJob[f.job] = append(byJob[f.job], f)
			}
		}
	}
	for _, segs := range byJob {
		sort.Slice(segs, func(a, b int) bool { return segNo(segs[a].path) > segNo(segs[b].path) })
	}
	s.mu.Lock() // no rotation (which renames segments) meanwhile
	for total > limit {
		big := ""
		for id, segs := range byJob {
			if len(segs) > 0 && (big == "" || jobSize[id] > jobSize[big] || jobSize[id] == jobSize[big] && id < big) {
				big = id
			}
		}
		if big == "" {
			break
		}
		f := byJob[big][0]
		byJob[big] = byJob[big][1:]
		if os.Remove(f.path) == nil {
			total -= f.size
			jobSize[big] -= f.size
		}
	}
	s.mu.Unlock()
	if total > limit && s.warn != nil && time.Since(s.warnedAt) > time.Hour {
		// Only the current files of running jobs and of the manager are
		// left: they are not deleted. Said once an hour.
		s.warnedAt = time.Now()
		s.warn(fmt.Sprintf("the logs take %d MB, more than the %d MB they may, with only the current files of %d running jobs left: nothing more is deleted. "+
			"Give the logs more room (a larger data disk, HCIMIG_LOG_CAP_MB) or run fewer jobs at once at debug level", total>>20, limit>>20, len(jobSize)),
			trace.F{"total_mb": total >> 20, "cap_mb": limit >> 20, "live_jobs": len(jobSize)})
	}
}

// segNo: the number of a rotated segment (path.N).
func segNo(path string) int {
	n := 0
	if i := strings.LastIndex(path, "."); i >= 0 {
		n, _ = strconv.Atoi(path[i+1:])
	}
	return n
}

// closeOldest closes the files written longest ago while more than
// maxOpenLogs are open.
func (s *logStore) closeOldest() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.files) <= s.maxOpen {
		return
	}
	type open struct {
		k  string
		lw time.Time
	}
	all := make([]open, 0, len(s.files))
	for k, f := range s.files {
		all = append(all, open{k, f.LastWrite()})
	}
	sort.Slice(all, func(a, b int) bool { return all[a].lw.Before(all[b].lw) })
	for _, o := range all[:len(all)-s.maxOpen] {
		s.files[o.k].Close()
		delete(s.files, o.k)
	}
}

// closeAll closes every open file (tests, shutdown).
func (s *logStore) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, f := range s.files {
		f.Close()
		delete(s.files, k)
	}
}
