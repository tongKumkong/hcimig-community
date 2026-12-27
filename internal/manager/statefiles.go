package manager

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/trace"
)

// The state on disk, one file per job and per node (round 7).
//
// state.json used to hold everything and was written whole at every save:
// 76 MiB and 179 ms under the lock at 20,000 jobs, once a second while
// copies ran. Now the data directory holds
//
//	state/index.json        everything but the jobs and nodes, and the list
//	                        of jobs (id and name) and nodes that are kept
//	state/jobs/<id>.json    one job (without its log: joblogs/<id>.jsonl)
//	state/nodes/<id>.json   one node
//	state/talks/<id>.json   with whom a source is connected (talks.go), kept
//	                        apart from its record; it goes with it
//	state.json              a sentence for an older release (see below)
//
// A save goes over the jobs and nodes a few hundred at a time (the lock is
// held for one such chunk only) and writes the files of those that
// changed; the index last, and only when it changed. Every file is
// replaced whole (written aside, synced, renamed), so a crash leaves each
// file either as it was or as it is now: a job loses at most its last
// change, the index is never half written. A job file written but not yet
// in the index (a crash in between) is not read: the job had not been
// confirmed to anybody (an order's answer waits for the whole save). A job
// file that cannot be read is put aside and named in the manager's log;
// the manager starts with the others.
//
// What only says that something is alive (a node's last_seen and status,
// a running copy's progress) is written at most every volatileEvery when
// nothing else of the record changed: a restart needs it only roughly.
//
// The single-file layout is read at start and converted once; the old
// file stays as state.json.before-split until the next start that reads
// the new layout. An older release that finds the new layout reads
// state.json, finds a sentence instead of a state and refuses to start
// (it would otherwise start empty and lose every job).

const (
	stateDir      = "state"
	stateFormat   = 2
	splitBackup   = "state.json.before-split"
	volatileEvery = time.Minute
	// stateChunk: records encoded per hold of the lock.
	stateChunk = 256
)

// stateStub is state.json in the new layout.
const stateStub = `"This data directory was written by hcimig with one file per job (state/index.json, state/jobs, state/nodes). This release cannot read it: start the release that wrote it, or a newer one. Nothing here was changed."` + "\n"

// recMark is what the saver knows of a record's file on disk.
type recMark struct {
	stable  uint64 // hash of the record without its volatile fields
	vol     uint64 // hash of the volatile fields
	written time.Time
}

// stateFiles is the saver's memory of the files (only the saver and New
// touch it).
type stateFiles struct {
	jobs  map[string]recMark
	nodes map[string]recMark
	index uint64 // hash of the index on disk
	// last: what the last save did (tests, the scale run).
	last saveStats
}

type saveStats struct {
	Files   int           // job and node files written
	Bytes   int64         // bytes written, index included
	Index   bool          // the index was written
	MaxHold time.Duration // the longest hold of m.mu
	IdxHold time.Duration // the hold that encodes the index
	Took    time.Duration
}

func hashOf(b ...[]byte) uint64 {
	h := fnv.New64a()
	for _, x := range b {
		h.Write(x)
		h.Write([]byte{0})
	}
	return h.Sum64()
}

// jobStable / nodeStable: the record without what only says it is alive.
// m.mu held.
func jobStable(j *Job) ([]byte, uint64) {
	c := *j
	c.Progress = nil
	b, _ := json.Marshal(persistJob{Job: &c})
	var v []byte
	if j.Progress != nil {
		v, _ = json.Marshal(j.Progress)
	}
	return b, hashOf(v)
}

func nodeStable(n *Node) ([]byte, uint64) {
	c := *n
	c.LastSeen, c.Status = time.Time{}, nil
	b, _ := json.Marshal(&c)
	ts, _ := n.LastSeen.MarshalBinary()
	return b, hashOf(ts, n.Status)
}

// pendingFile is one file to write.
type pendingFile struct {
	path string
	b    []byte
}

// sweep encodes what changed since the last save, a chunk per hold of
// m.mu. all: every record (a conversion). It returns the files to write,
// the index (nil if unchanged), the logs to write and the ids of the files
// to remove. The last chunk's hold is kept (m.mu held on return) so that
// the caller takes logMu before letting it go.
func (m *Manager) sweep(all bool) (files []pendingFile, index []byte, newMarks map[string]recMark, removed []string, st saveStats) {
	sf := &m.sf
	m.mu.Lock()
	h0 := time.Now()
	jobIDs := make([]string, 0, len(m.Jobs))
	for id := range m.Jobs {
		jobIDs = append(jobIDs, id)
	}
	nodeIDs := make([]string, 0, len(m.Nodes))
	for id := range m.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	st.MaxHold = time.Since(h0)
	m.mu.Unlock()
	sort.Strings(jobIDs)
	sort.Strings(nodeIDs)
	now := time.Now()
	newMarks = map[string]recMark{} // "j/<id>" or "n/<id>"
	names := map[string]string{}    // of the jobs swept, for the index
	keys := make([]string, 0, len(jobIDs)+len(nodeIDs))
	for _, id := range jobIDs {
		keys = append(keys, "j/"+id)
	}
	for _, id := range nodeIDs {
		keys = append(keys, "n/"+id)
	}
	dir := filepath.Join(m.cfg.DataDir, stateDir)
	var mu sync.Mutex
	for i := 0; i < len(keys); i += stateChunk {
		end := i + stateChunk
		if end > len(keys) {
			end = len(keys)
		}
		m.mu.Lock()
		h := time.Now()
		parallel(end-i, func(k int) {
			key := keys[i+k]
			id := key[2:]
			var stable []byte
			var vol uint64
			var mark recMark
			var had bool
			var full func() []byte
			var path string
			if key[0] == 'j' {
				j := m.Jobs[id]
				if j == nil {
					return
				}
				stable, vol = jobStable(j)
				mark, had = sf.jobs[id]
				full = func() []byte { b, _ := json.Marshal(persistJob{Job: j}); return b }
				path = filepath.Join(dir, "jobs", id+".json")
			} else {
				n := m.Nodes[id]
				if n == nil {
					return
				}
				stable, vol = nodeStable(n)
				mark, had = sf.nodes[id]
				full = func() []byte { b, _ := json.Marshal(n); return b }
				path = filepath.Join(dir, "nodes", id+".json")
			}
			sh := hashOf(stable)
			write := all || !had || sh != mark.stable || vol != mark.vol && now.Sub(mark.written) >= volatileEvery
			nm := mark
			if write {
				nm = recMark{stable: sh, vol: vol, written: now}
			}
			var b []byte
			if write {
				b = full()
			}
			var name string
			if key[0] == 'j' {
				name = m.Jobs[id].Name
			}
			mu.Lock()
			newMarks[key] = nm
			if key[0] == 'j' {
				names[id] = name
			}
			if write {
				files = append(files, pendingFile{path, b})
			}
			mu.Unlock()
		})
		if d := time.Since(h); d > st.MaxHold {
			st.MaxHold = d
		}
		m.mu.Unlock()
	}
	// The index: what was swept (a record removed since goes at the next
	// save, which its removal asked for), without the lock.
	type jobRef struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	}
	refs := []jobRef{}
	for _, id := range jobIDs {
		if _, ok := newMarks["j/"+id]; ok {
			refs = append(refs, jobRef{id, names[id]})
		}
	}
	nids := []string{}
	for _, id := range nodeIDs {
		if _, ok := newMarks["n/"+id]; ok {
			nids = append(nids, id)
		}
	}
	head, _ := json.Marshal(struct {
		Format int      `json:"state_format"`
		Jobs   []jobRef `json:"jobs_index"`
		Nodes  []string `json:"node_ids"`
	}{stateFormat, refs, nids})
	for id := range sf.jobs {
		if _, ok := newMarks["j/"+id]; !ok {
			removed = append(removed, "jobs/"+id)
		}
	}
	for id := range sf.nodes {
		if _, ok := newMarks["n/"+id]; !ok {
			removed = append(removed, "nodes/"+id)
		}
	}
	// The rest of the state, under the lock.
	m.mu.Lock()
	h := time.Now()
	rest, err := json.Marshal(struct {
		*managerFields
		Nodes *struct{} `json:"nodes,omitempty"`
		Jobs  *struct{} `json:"jobs,omitempty"`
	}{managerFields: (*managerFields)(m)})
	if err != nil || len(rest) < 2 || rest[0] != '{' {
		rest = []byte("{}")
	}
	st.IdxHold = time.Since(h)
	var buf bytes.Buffer
	buf.Grow(len(head) + len(rest))
	buf.Write(head[:len(head)-1])
	if len(rest) > 2 {
		buf.WriteByte(',')
		buf.Write(rest[1:])
	} else {
		buf.WriteByte('}')
	}
	ih := hashOf(buf.Bytes())
	if all || ih != sf.index {
		index = buf.Bytes()
	}
	if d := time.Since(h); d > st.MaxHold {
		st.MaxHold = d
	}
	// m.mu stays held: the caller takes the logs and logMu.
	return files, index, newMarks, removed, st
}

// parallel runs f(0..n-1) on a few goroutines.
func parallel(n int, f func(int)) {
	workers := runtime.GOMAXPROCS(0)
	if workers > n/32+1 {
		workers = n/32 + 1
	}
	var next int64 = -1
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(atomic.AddInt64(&next, 1))
				if i >= n {
					return
				}
				f(i)
			}
		}()
	}
	wg.Wait()
}

// writeFiles writes the record files as one group (round 10): each written
// aside and its data handed to the drive (in parallel), then one barrier
// that makes them all stable (macOS: one F_FULLFSYNC for the group, not one
// per file), then each renamed over the old one, the directories synced,
// then the index, then the files no longer listed removed. After a crash
// every file is still the old or the new whole file (a rename happens only
// once its data is stable), and the index, written last with its own full
// sync, never names a state its files do not have. Not under m.mu.
func (m *Manager) writeFiles(files []pendingFile, index []byte, newMarks map[string]recMark, removed []string, st *saveStats) error {
	sf := &m.sf
	dir := filepath.Join(m.cfg.DataDir, stateDir)
	for _, d := range []string{"jobs", "nodes"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return err
		}
	}
	var first error
	var mu sync.Mutex
	keep := func(err error) {
		if err != nil {
			mu.Lock()
			if first == nil {
				first = err
			}
			mu.Unlock()
		}
	}
	parallel(len(files), func(i int) { keep(writeAside(files[i].path, files[i].b)) })
	if first == nil && groupBarrier && len(files) > 0 {
		keep(barrier(files[0].path + ".tmp"))
	}
	if first == nil {
		parallel(len(files), func(i int) { keep(os.Rename(files[i].path+".tmp", files[i].path)) })
	}
	if first != nil {
		// The index is not written: it keeps naming the files as they were
		// (a file renamed already is a whole new one; it is read only as
		// the index names it).
		return first
	}
	syncDir(filepath.Join(dir, "jobs"))
	syncDir(filepath.Join(dir, "nodes"))
	for _, f := range files {
		st.Bytes += int64(len(f.b))
	}
	st.Files = len(files)
	if index != nil {
		if err := writeSynced(filepath.Join(dir, "index.json"), index); err != nil {
			return err
		}
		st.Index = true
		st.Bytes += int64(len(index))
		sf.index = hashOf(index)
	}
	for _, r := range removed {
		os.Remove(filepath.Join(dir, r+".json"))
		os.Remove(filepath.Join(dir, talksDir, filepath.Base(r)+".json"))
	}
	jobs, nodes := make(map[string]recMark, len(sf.jobs)), make(map[string]recMark, len(sf.nodes))
	for k, v := range newMarks {
		if k[0] == 'j' {
			jobs[k[2:]] = v
		} else {
			nodes[k[2:]] = v
		}
	}
	sf.jobs, sf.nodes = jobs, nodes
	return nil
}

// writeAside writes b to path+".tmp" and hands its data to the drive
// (dataSync); the group's barrier and the rename follow in writeFiles.
func writeAside(path string, b []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := dataSync(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// loadState reads the state into m (New). It reports whether the data
// directory was in the single-file layout (to be converted).
func (m *Manager) loadState() (old bool, err error) {
	dataDir := m.cfg.DataDir
	idxPath := filepath.Join(dataDir, stateDir, "index.json")
	ib, ierr := os.ReadFile(idxPath)
	sb, serr := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if ierr != nil {
		if serr != nil {
			return false, nil // a new manager
		}
		if bytes.HasPrefix(bytes.TrimSpace(sb), []byte(`"`)) {
			return false, fmt.Errorf("state.json says the state is in %s, which cannot be read (%v); restore a backup", filepath.Join(stateDir, "index.json"), ierr)
		}
		if err := json.Unmarshal(sb, m); err != nil {
			return false, fmt.Errorf("state.json: %v", err)
		}
		m.dropUnusableIDs()
		return true, nil
	}
	var head struct {
		Format int `json:"state_format"`
		Jobs   []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"jobs_index"`
		Nodes []string `json:"node_ids"`
	}
	if err := json.Unmarshal(ib, &head); err != nil {
		return false, fmt.Errorf("%s: %v", idxPath, err)
	}
	if head.Format > stateFormat {
		return false, fmt.Errorf("%s was written by a newer release (state format %d, this one reads %d): start that release or a newer one", idxPath, head.Format, stateFormat)
	}
	if err := json.Unmarshal(ib, m); err != nil {
		return false, fmt.Errorf("%s: %v", idxPath, err)
	}
	m.Jobs = make(map[string]*Job, len(head.Jobs))
	m.Nodes = make(map[string]*Node, len(head.Nodes))
	jobs := make([]*Job, len(head.Jobs))
	nodes := make([]*Node, len(head.Nodes))
	errs := make([]error, len(head.Jobs)+len(head.Nodes))
	parallel(len(head.Jobs)+len(head.Nodes), func(i int) {
		if i < len(head.Jobs) {
			id := head.Jobs[i].ID
			if !validJobID(id) {
				errs[i] = errors.New("not a job id")
				return
			}
			b, err := os.ReadFile(filepath.Join(dataDir, stateDir, "jobs", id+".json"))
			if err == nil {
				var j Job
				if err = json.Unmarshal(b, &j); err == nil && j.ID != id {
					err = fmt.Errorf("the file holds job %q", j.ID)
				}
				jobs[i] = &j
			}
			errs[i] = err
			return
		}
		k := i - len(head.Jobs)
		id := head.Nodes[k]
		if !validJobID(id) {
			errs[i] = errors.New("not a node id")
			return
		}
		b, err := os.ReadFile(filepath.Join(dataDir, stateDir, "nodes", id+".json"))
		if err == nil {
			var n Node
			if err = json.Unmarshal(b, &n); err == nil && n.ID != id {
				err = fmt.Errorf("the file holds node %q", n.ID)
			}
			nodes[k] = &n
		}
		errs[i] = err
	})
	// Files the index does not name: a save that stopped before its index
	// (a job created then was never confirmed), or a temporary file.
	listed := map[string]bool{}
	for _, r := range head.Jobs {
		listed["jobs/"+r.ID+".json"] = true
	}
	for _, id := range head.Nodes {
		listed["nodes/"+id+".json"] = true
	}
	for _, d := range []string{"jobs", "nodes"} {
		ents, _ := os.ReadDir(filepath.Join(dataDir, stateDir, d))
		for _, e := range ents {
			n := e.Name()
			if strings.Contains(n, ".unreadable-") || listed[d+"/"+n] {
				continue
			}
			os.Remove(filepath.Join(dataDir, stateDir, d, n))
		}
	}
	stamp := time.Now().UTC().Format("20060102-150405")
	for i, e := range errs {
		if i < len(head.Jobs) {
			ref := head.Jobs[i]
			if e == nil {
				m.Jobs[ref.ID] = jobs[i]
				continue
			}
			kept := m.putAside(filepath.Join("jobs", ref.ID+".json"), stamp)
			m.unreadable = append(m.unreadable, fmt.Sprintf("job %s (%s)", ref.Name, ref.ID))
			m.tr.Event(trace.Error, "state.unreadable", fmt.Sprintf("job %s (%s) could not be read from %s: %v. The manager started without it; the other jobs are as they were.%s Restore it from a backup, or add the machine again.",
				ref.Name, ref.ID, filepath.Join(stateDir, "jobs", ref.ID+".json"), e, kept), trace.F{"job": ref.ID, "name": ref.Name})
			continue
		}
		id := head.Nodes[i-len(head.Jobs)]
		if e == nil {
			m.Nodes[id] = nodes[i-len(head.Jobs)]
			continue
		}
		kept := m.putAside(filepath.Join("nodes", id+".json"), stamp)
		m.unreadable = append(m.unreadable, "node "+id)
		m.tr.Event(trace.Error, "state.unreadable", fmt.Sprintf("node %s could not be read from %s: %v. The manager started without it; it is added again when that machine reports in.%s",
			id, filepath.Join(stateDir, "nodes", id+".json"), e, kept), trace.F{"node": id})
	}
	return false, nil
}

// dropUnusableIDs, after a single-file state.json is read (a restore, an
// older release, or a hand edit): a job or node whose id is not a plain
// file name (validJobID), or is not the id its record holds, is left out,
// as an unreadable record of the split layout is: its id would become a
// file name under the data directory.
func (m *Manager) dropUnusableIDs() {
	for id, j := range m.Jobs {
		if validJobID(id) && j != nil && j.ID == id {
			continue
		}
		delete(m.Jobs, id)
		m.unreadable = append(m.unreadable, fmt.Sprintf("job %q", clip(id, 80)))
		m.tr.Event(trace.Error, "state.unreadable", fmt.Sprintf("state.json names a job %q whose id is not usable (only letters, digits, - and _, as hcimig makes them). The manager started without it; the other jobs are as they were. The file as it was is kept as %s until the next start.", clip(id, 80), splitBackup), trace.F{"job": clip(id, 80)})
	}
	for id, n := range m.Nodes {
		if validJobID(id) && n != nil && n.ID == id {
			continue
		}
		delete(m.Nodes, id)
		m.unreadable = append(m.unreadable, fmt.Sprintf("node %q", clip(id, 80)))
		m.tr.Event(trace.Error, "state.unreadable", fmt.Sprintf("state.json names a machine record %q whose id is not usable (only letters, digits, - and _, as hcimig makes them). The manager started without it; it is added again when that machine reports in. The file as it was is kept as %s until the next start.", clip(id, 80), splitBackup), trace.F{"node": clip(id, 80)})
	}
}

// putAside keeps an unreadable file under another name; it returns a
// sentence that says where ("" if it could not).
func (m *Manager) putAside(rel, stamp string) string {
	p := filepath.Join(m.cfg.DataDir, stateDir, rel)
	to := p + ".unreadable-" + stamp
	if os.Rename(p, to) != nil {
		return ""
	}
	return " The file was kept as " + filepath.Join(stateDir, rel+".unreadable-"+stamp) + "."
}

// markLoaded sets the saver's memory to what was just read, so that the
// first save writes only what changed since (New, m.mu not shared yet).
func (m *Manager) markLoaded() {
	sf := &m.sf
	sf.jobs, sf.nodes = map[string]recMark{}, map[string]recMark{}
	now := time.Now()
	jobIDs := make([]string, 0, len(m.Jobs))
	for id := range m.Jobs {
		jobIDs = append(jobIDs, id)
	}
	nodeIDs := make([]string, 0, len(m.Nodes))
	for id := range m.Nodes {
		nodeIDs = append(nodeIDs, id)
	}
	jm := make([]recMark, len(jobIDs))
	nm := make([]recMark, len(nodeIDs))
	parallel(len(jobIDs)+len(nodeIDs), func(i int) {
		if i < len(jobIDs) {
			s, v := jobStable(m.Jobs[jobIDs[i]])
			jm[i] = recMark{stable: hashOf(s), vol: v, written: now}
			return
		}
		s, v := nodeStable(m.Nodes[nodeIDs[i-len(jobIDs)]])
		nm[i-len(jobIDs)] = recMark{stable: hashOf(s), vol: v, written: now}
	})
	for i, id := range jobIDs {
		sf.jobs[id] = jm[i]
	}
	for i, id := range nodeIDs {
		sf.nodes[id] = nm[i]
	}
}

// finishSplit, after the first save at start: a single-file state.json
// becomes state.json.before-split and state.json the sentence for older
// releases; a backup of an earlier conversion goes at the next start.
func (m *Manager) finishSplit(converted bool) error {
	p := filepath.Join(m.cfg.DataDir, "state.json")
	if converted {
		if err := os.Rename(p, filepath.Join(m.cfg.DataDir, splitBackup)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		m.tr.Event(trace.Info, "state.split", fmt.Sprintf("the state was converted to one file per job (%s); the old file is kept as %s until the next start", stateDir, splitBackup), nil)
	} else {
		os.Remove(filepath.Join(m.cfg.DataDir, splitBackup))
	}
	if b, err := os.ReadFile(p); err == nil && string(b) == stateStub {
		return nil
	}
	return writeSynced(p, []byte(stateStub))
}

// stateAdmin reads the admin token kept in a data directory (either
// layout), for a restore that keeps it.
func stateAdmin(dataDir string) json.RawMessage {
	for _, p := range []string{filepath.Join(dataDir, stateDir, "index.json"), filepath.Join(dataDir, "state.json")} {
		var cur map[string]json.RawMessage
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &cur) == nil && cur["admin"] != nil {
			return cur["admin"]
		}
	}
	return nil
}

// unreadableNote: what the start could not read, for /api/manager.
func (m *Manager) unreadableNote() string {
	if len(m.unreadable) == 0 {
		return ""
	}
	return "Not read at the last start (see the manager's log): " + strings.Join(m.unreadable, ", ")
}
