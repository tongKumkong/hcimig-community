package manager

import (
	"strings"
	"sync"

	"hcimig/internal/trace"
)

// The manager's own warnings and failures of a job (a platform task that
// failed, a check that found a problem) reach the job's short log the way
// those of its nodes do (trail.go, ingest). The trace
// sink cannot take m.mu (it runs inside code that holds it, and inside
// platform calls that do not), so it queues them; applyJobNotes takes them
// over whenever m.mu is held at a point that shows or saves a job.

type jobNote struct {
	job, step, line string
}

type jobNotes struct {
	mu sync.Mutex
	q  []jobNote
}

// jobNotesMax bounds the queue (a flood of warnings while nothing drains).
const jobNotesMax = 1000

// noteEvent queues a manager event of a job for its short log, unless the
// code that recorded it has put it there itself (logStep, logEvent).
func (n *jobNotes) noteEvent(e *trace.Event) {
	if e.Job == "" || e.InJobLog || e.Ph == trace.PhProgress || (e.Ph != trace.PhFail && trace.LevelRank(e.Level) < 2) {
		return
	}
	line := e.Msg
	if e.Err != "" && !strings.Contains(line, e.Err) {
		line += ": " + e.Err
	}
	n.mu.Lock()
	if len(n.q) < jobNotesMax {
		n.q = append(n.q, jobNote{job: e.Job, step: e.Step, line: line})
	}
	n.mu.Unlock()
}

// logEvent puts one thing into j's short log, as line, and into its trail,
// as e. The event says so: a warning would else come into the log a second
// time from the trail, below what followed it and in the trail's wording (the
// lab, 2026-12-25). m.mu held.
func (m *Manager) logEvent(j *Job, line string, e trace.Event) {
	j.addLog(line)
	e.InJobLog = true
	m.jt(j).Log(e)
}

// applyJobNotes adds the queued lines to their jobs' logs (a line that the
// job logged by itself just before is not repeated). The failed step is not
// taken from them: a manager step can fail without stopping the job (the tools
// image, a power-on retried); where one stops it, the code says so
// (provisionFailed, failStep). m.mu held.
func (m *Manager) applyJobNotes() {
	m.notes.mu.Lock()
	q := m.notes.q
	m.notes.q = nil
	m.notes.mu.Unlock()
	for _, n := range q {
		j := m.Jobs[n.job]
		if j == nil {
			continue
		}
		red := trace.Redact(n.line)
		seen := false
		for k := len(j.Log) - 1; k >= 0 && k >= len(j.Log)-5; k-- {
			if strings.HasSuffix(j.Log[k], red) {
				seen = true
				break
			}
		}
		if !seen {
			j.addLog(red)
		}
	}
}
