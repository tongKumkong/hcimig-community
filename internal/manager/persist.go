package manager

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// Saving the state.
//
// (Round 7: the state is one file per job and node, statefiles.go; what
// follows still holds for when and how a save happens.)
//
// state.json used to be written whole, indented, under the manager's lock,
// at every change: 262 ms at 5,000 jobs, and a scheduler round that started
// a few hundred copies held the lock for a minute and a half (measured,
// scale_test.go). Now a change only marks the state dirty (save). One
// writer turns that into at most one write per saveEvery: it takes the lock
// only to encode the state (the jobs and nodes in parallel), and writes,
// syncs and renames the file without it.
//
// Some changes must be on disk before the manager acts on them, because
// what follows cannot be taken back or reaches outside:
//
//   - a person's order through the API (a job created or deleted, a
//     cutover, a VM created): the answer waits for the file (handlers call
//     flushWait);
//   - a VM created on a destination: written before the next step (durable),
//     so a restart never creates it a second time;
//   - an order to a machine that changes it for good (the cutover's final
//     pass, shutting down or disconnecting a source, removing hcimig, powering
//     off or dropping a destination VM): the node's poll hands it over only
//     once the state that ordered it is on disk (poll).
//
// Concurrent callers share one write.
//
// A write can fail: the data disk is full, or gone. What was not written does
// not count as written: whoever waits is told, the orders above stay where
// they are, the pages say why, and the write is tried again by itself
// (statefault.go).

// saveEvery is the longest a change waits to be written.
var saveEvery = time.Second

// saveCount counts the changes marked, writeCount the files written (the
// scale tests read them).
var saveCount, writeCount int64

type saver struct {
	start  sync.Once
	kick   chan struct{}
	mu     sync.Mutex
	cond   *sync.Cond
	saved  uint64 // the generation on disk
	urgent bool   // someone waits: do not wait for saveEvery
	last   time.Time
	// fails: writes that failed so far; err: why the last one did (nil: it
	// did not); since: when they began to fail.
	fails  uint64
	err    error
	since  time.Time
	closed bool // Close: nothing more is written
	// writing: a write is under way that began before Close; Close waits for its end.
	writing bool
	every   time.Duration // saveEvery when the manager started (tests change the global)
}

// liveManagers: the managers of this process by data directory. A manager
// started again on the same directory in the same process (tests, an update
// in place) first takes over everything the older one has not written yet.
var liveManagers sync.Map

// Close writes what is not written yet; nothing is written after it.
func (m *Manager) Close() {
	m.Flush()
	m.sv.mu.Lock()
	m.sv.closed = true
	m.sv.cond.Broadcast()
	for m.sv.writing {
		m.sv.cond.Wait()
	}
	m.sv.mu.Unlock()
	liveManagers.CompareAndDelete(m.cfg.DataDir, m)
}

// save marks the state changed. m.mu held (or before the manager is shared).
func (m *Manager) save() {
	atomic.AddInt64(&saveCount, 1)
	m.gen++
	select {
	case m.sv.kick <- struct{}{}:
	default:
	}
}

// startSaver starts the writer (New).
func (m *Manager) startSaver() {
	m.sv.start.Do(func() {
		m.sv.cond = sync.NewCond(&m.sv.mu)
		m.sv.every = saveEvery
		go m.saveLoop()
	})
}

func (m *Manager) saveLoop() {
	for range m.sv.kick {
		m.sv.mu.Lock()
		wait := m.sv.every - time.Since(m.sv.last)
		urgent := m.sv.urgent
		m.sv.mu.Unlock()
		if !urgent && wait > 0 {
			t := time.NewTimer(wait)
		sleep:
			for {
				select {
				case <-t.C:
					break sleep
				case <-m.sv.kick:
					m.sv.mu.Lock()
					u := m.sv.urgent
					m.sv.mu.Unlock()
					if u {
						t.Stop()
						break sleep
					}
				}
			}
		}
		m.writeState()
	}
}

// writeState encodes the state under the lock and writes it without it.
func (m *Manager) writeState() {
	m.mu.Lock()
	gen := m.gen
	m.sv.mu.Lock()
	done := gen <= m.sv.saved
	m.sv.mu.Unlock()
	if done {
		m.mu.Unlock()
		m.sv.mu.Lock()
		m.sv.urgent = false
		m.sv.cond.Broadcast()
		m.sv.mu.Unlock()
		return
	}
	m.mu.Unlock()
	m.sv.mu.Lock()
	closed := m.sv.closed
	m.sv.writing = !closed
	m.sv.mu.Unlock()
	err := errStateClosed
	if !closed {
		err = m.saveFiles(false)
	}
	m.sv.mu.Lock()
	m.sv.writing = false
	first, since := m.sv.err == nil, m.sv.since
	if err == nil {
		if gen > m.sv.saved {
			m.sv.saved = gen
		}
		m.sv.since = time.Time{}
	} else {
		m.sv.fails++
		if first {
			m.sv.since = time.Now()
		}
	}
	m.sv.err = err
	m.sv.last = time.Now()
	m.sv.urgent = false
	m.sv.cond.Broadcast()
	m.sv.mu.Unlock()
	switch {
	case closed:
	case err != nil:
		m.stateNotWritten(err, first)
	case !first:
		m.stateWrittenAgain(since)
	}
}

// saveFiles writes what changed (statefiles.go) and the job logs. m.mu
// not held; the saver's goroutine (or New before it starts).
func (m *Manager) saveFiles(all bool) error {
	t0 := time.Now()
	files, index, marks, removed, st := m.sweep(all) // returns with m.mu held
	logs, gone := m.takeLogs()
	// The log files are written under logMu, taken before the lock is let
	// go: a reader of a whole log (fullLog, m.mu held) never sees lines
	// that are in neither the job nor the file.
	m.logMu.Lock()
	m.mu.Unlock()
	m.writeLogs(logs, gone)
	m.logMu.Unlock()
	err := m.writeFiles(files, index, marks, removed, &st)
	st.Took = time.Since(t0)
	m.sf.last = st
	atomic.AddInt64(&writeCount, 1)
	return err
}

// flushWait returns once the state of generation gen (or later) is on
// disk, or with why it is not: the write failed, or it did not end within
// flushLimit. m.mu NOT held.
func (m *Manager) flushWait(gen uint64) error {
	m.sv.mu.Lock()
	defer m.sv.mu.Unlock()
	if m.sv.saved >= gen {
		return nil
	}
	fails, end := m.sv.fails, time.Now().Add(flushLimit)
	t := time.AfterFunc(flushLimit, func() {
		m.sv.mu.Lock()
		m.sv.cond.Broadcast()
		m.sv.mu.Unlock()
	})
	defer t.Stop()
	for m.sv.saved < gen {
		switch {
		case m.sv.closed:
			return errStateClosed
		case m.sv.fails != fails:
			return errStateWrite{m.sv.err}
		case !time.Now().Before(end):
			return errStateWrite{errStateSlow}
		}
		m.sv.urgent = true
		select {
		case m.sv.kick <- struct{}{}:
		default:
		}
		m.sv.cond.Wait()
	}
	return nil
}

// Flush writes every change made so far and returns when it is on disk, or
// with why it is not.
func (m *Manager) Flush() error {
	m.mu.Lock()
	gen := m.gen
	m.mu.Unlock()
	return m.flushWait(gen)
}

// onDisk reports whether everything up to the present generation is
// written. m.mu held.
func (m *Manager) onDisk() bool {
	m.sv.mu.Lock()
	defer m.sv.mu.Unlock()
	return m.sv.saved >= m.gen
}

// durable writes the state now, before the job goes on: the lock is let go
// meanwhile (like a platform call; the job is busy). When it cannot be
// written the job goes on all the same: what it did is done, and stopping
// here would not write it down either. m.mu held.
func (m *Manager) durable(j *Job) {
	m.save()
	gen := m.gen
	if j != nil {
		j.busy = "saving"
	}
	m.mu.Unlock()
	m.flushWait(gen)
	m.mu.Lock()
	if j != nil && j.busy == "saving" {
		j.busy = ""
	}
}

// lasting: commands that change a machine for good; poll hands them over
// only once the state that ordered them is on disk.
func lasting(c Command) bool {
	switch c.Cmd {
	case "shutdown-source", "disconnect-source", "uninstall", "poweroff", "drop", CmdRekey:
		return true
	case "sync":
		return c.Final
	}
	return c.Shutdown || c.Disconnect
}

// encodeState is the whole state in one document (the backup, the
// single-file layout of older releases): the jobs and nodes are encoded in
// parallel (only read here; m.mu held).
func (m *Manager) encodeState() []byte {
	// Everything but the nodes and the jobs, by the usual rules: the two
	// shallower fields hide the Manager's own and, nil, are left out. The
	// Manager's maps are not touched (a reader elsewhere may look at them).
	rest, err := json.Marshal(struct {
		*managerFields
		Nodes *struct{} `json:"nodes,omitempty"`
		Jobs  *struct{} `json:"jobs,omitempty"`
	}{managerFields: (*managerFields)(m)})
	if err != nil || len(rest) < 2 || rest[0] != '{' {
		b, _ := json.Marshal(m)
		return b
	}
	var buf bytes.Buffer
	buf.Grow(len(rest) + 64<<10)
	buf.WriteString(`{"nodes":`)
	writeParallel(&buf, m.Nodes, func(n *Node) ([]byte, error) { return json.Marshal(n) })
	buf.WriteString(`,"jobs":`)
	writeParallel(&buf, m.Jobs, func(j *Job) ([]byte, error) { return json.Marshal(persistJob{Job: j}) })
	if len(rest) > 2 {
		buf.WriteByte(',')
	}
	buf.Write(rest[1:])
	return buf.Bytes()
}

// managerFields is the Manager without its methods, for encodeState.
type managerFields Manager

// writeParallel writes a map of pointers as a JSON object, its values
// encoded by several goroutines at once.
func writeParallel[T any](buf *bytes.Buffer, items map[string]*T, enc1 func(*T) ([]byte, error)) {
	if items == nil {
		buf.WriteString("null")
		return
	}
	keys := make([]string, 0, len(items))
	for k := range items {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	enc := make([][]byte, len(keys))
	workers := runtime.GOMAXPROCS(0)
	if workers > len(keys)/64+1 {
		workers = len(keys)/64 + 1
	}
	var next int64 = -1
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(atomic.AddInt64(&next, 1))
				if i >= len(keys) {
					return
				}
				enc[i], _ = enc1(items[keys[i]])
			}
		}()
	}
	wg.Wait()
	buf.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(enc[i])
	}
	buf.WriteByte('}')
}

// writeSynced replaces path with b: a temporary file, synced, renamed over
// it, and the directory synced (where the system allows that).
func writeSynced(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	if d, err := os.Open(filepath.Dir(path)); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// marshalEach encodes the items of xs in parallel, each as it would be
// alone (the caller holds what they read still).
func marshalEach[T any](xs []T) []json.RawMessage {
	out := make([]json.RawMessage, len(xs))
	workers := runtime.GOMAXPROCS(0)
	if workers > len(xs)/64+1 {
		workers = len(xs)/64 + 1
	}
	var next int64 = -1
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(atomic.AddInt64(&next, 1))
				if i >= len(xs) {
					return
				}
				out[i], _ = json.Marshal(xs[i])
			}
		}()
	}
	wg.Wait()
	return out
}
