package manager

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// Job logs live outside state.json (round 6). They were 70 % of it (42 of
// 61 MiB at 5,000 jobs, written whole at every save, and as much again in
// the heap). Now:
//
//   - each job's log is a file, joblogs/<id>.jsonl (one JSON string per
//     line, the last logKeep lines), appended by the state writer with the
//     lines added since the last save, outside the manager's lock;
//   - the job keeps the last logTail lines in memory (j.Log: the event
//     stream, the full /api/state and the CLI's short views use them);
//   - the whole log is read from the file where it is shown whole: GET
//     /api/jobs/{id}, the report and the archive, the backup.
//
// A state.json of an older build (logs inside it) is read as before; its
// logs move to the files at the first save. Restore reads both layouts.

const (
	logTail = 20  // lines of a job's log kept in memory
	logKeep = 200 // lines of a job's log kept on disk
	// logTrimAt: a log file larger than this is cut back to logKeep lines.
	logTrimAt = 96 << 10
)

func (m *Manager) jobLogDir() string { return filepath.Join(m.cfg.DataDir, "joblogs") }

func (m *Manager) jobLogPath(id string) string { return filepath.Join(m.jobLogDir(), id+".jsonl") }

// takeLogs collects the lines added since the last save and the logs of
// jobs that are gone. m.mu held.
func (m *Manager) takeLogs() (map[string][]string, []string) {
	var add map[string][]string
	for id, j := range m.Jobs {
		if len(j.logNew) > 0 {
			if add == nil {
				add = map[string][]string{}
			}
			add[id], j.logNew = j.logNew, nil
		}
	}
	gone := m.logGone
	m.logGone = nil
	return add, gone
}

// writeLogs appends the lines to the files and removes the logs of jobs
// that are gone. m.logMu held (not m.mu).
func (m *Manager) writeLogs(add map[string][]string, gone []string) {
	if len(add) == 0 && len(gone) == 0 {
		return
	}
	os.MkdirAll(m.jobLogDir(), 0o700)
	var buf bytes.Buffer
	for id, lines := range add {
		buf.Reset()
		for _, l := range lines {
			b, _ := json.Marshal(l)
			buf.Write(b)
			buf.WriteByte('\n')
		}
		p := m.jobLogPath(id)
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			continue
		}
		f.Write(buf.Bytes())
		st, _ := f.Stat()
		f.Close()
		if st != nil && st.Size() > logTrimAt {
			buf.Reset()
			for _, l := range lastLines(readLogFile(p)) {
				b, _ := json.Marshal(l)
				buf.Write(b)
				buf.WriteByte('\n')
			}
			writeSynced(p, buf.Bytes())
		}
	}
	for _, id := range gone {
		os.Remove(m.jobLogPath(id))
	}
}

func readLogFile(p string) []string {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var s string
		if json.Unmarshal(sc.Bytes(), &s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// fullLog is the job's whole log: the file, then what is not written yet.
// m.mu held.
func (m *Manager) fullLog(j *Job) []string {
	m.logMu.Lock()
	ls := readLogFile(m.jobLogPath(j.ID))
	m.logMu.Unlock()
	if ls == nil && len(j.logNew) == 0 {
		return append([]string(nil), j.Log...)
	}
	return lastLines(append(ls, j.logNew...))
}

// lastLines: the last logKeep lines of a log, after what the check before starting said: the
// machine's page shows that until the cutover, and the copies of a few days write as many lines.
func lastLines(ls []string) []string {
	n := len(ls) - logKeep
	if n <= 0 {
		return ls
	}
	var out []string
	had := map[string]bool{}
	for _, l := range ls[:n] {
		if _, said, ok := strings.Cut(l, " preflight: "); ok && !had[said] {
			had[said] = true
			out = append(out, l)
		}
	}
	return append(out, ls[n:]...)
}

// forgetLog: the job is gone (deleted or archived): its file goes at the
// next save. m.mu held.
func (m *Manager) forgetLog(id string) { m.logGone = append(m.logGone, id) }

// loadLogs, after state.json was read (New): a state of an older build
// carries the logs (they go to the files at the first save); a new one
// does not (the last lines are read from the files).
func (m *Manager) loadLogs() {
	moved := false
	for id, j := range m.Jobs {
		if len(j.Log) > 0 {
			j.logNew, moved = j.Log, true
			j.logN = len(j.Log)
			if len(j.Log) > logTail {
				j.Log = append([]string(nil), j.Log[len(j.Log)-logTail:]...)
			}
			continue
		}
		ls := readLogFile(m.jobLogPath(id))
		j.logN = len(ls)
		if len(ls) > logTail {
			ls = ls[len(ls)-logTail:]
		}
		j.Log = ls
	}
	if moved {
		m.gen++ // written at the first save
	}
}

// allLogs reads every job's log file, for the backup. m.mu NOT held.
func (m *Manager) allLogs(ids []string) map[string][]string {
	out := map[string][]string{}
	m.logMu.Lock()
	defer m.logMu.Unlock()
	for _, id := range ids {
		if ls := readLogFile(m.jobLogPath(id)); len(ls) > 0 {
			out[id] = ls
		}
	}
	return out
}

// validJobID: a name that is safe as a file name (a restored backup is
// read from outside).
func validJobID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

// persistJob is a job as state.json holds it: without its log.
type persistJob struct {
	*Job
	Log []string `json:"log,omitempty"`
}
