package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// ---------------------------------------------------------------------------
// POST /api/node/logs: a node ships its events (same authentication as the
// other node endpoints). Body: trace.Batch {stream, from_seq, events[]} with
// at most 500 events / 256 KiB. Answer: {"acked": <highest seq of the stream
// stored>}. Duplicates (same stream and seq) are dropped, so a node simply
// re-sends whatever was not acknowledged.

var errNodeAuth = errors.New("unknown node: enroll again")

// clockWarnAfter: a node's clock this far off the manager's is said once.
const clockWarnAfter = 2 * time.Minute

func roleOf(kind string) string {
	if kind == "agent" {
		return "source"
	}
	return kind
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n] + "...(cut)"
	}
	return s
}

func (m *Manager) hNodeLogs(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	id, secret := nodeAuth(r)
	body, err := io.ReadAll(io.LimitReader(r.Body, trace.BatchMaxBytes+1))
	if err != nil {
		fail(w, 400, err)
		return
	}
	if len(body) > trace.BatchMaxBytes {
		fail(w, http.StatusRequestEntityTooLarge, fmt.Errorf("batch larger than %d bytes", trace.BatchMaxBytes))
		return
	}
	var b trace.Batch
	if err := json.Unmarshal(body, &b); err != nil || b.Stream == "" || len(b.Stream) > 64 {
		fail(w, 400, errors.New("bad log batch"))
		return
	}
	if len(b.Events) > trace.BatchMaxEvents {
		fail(w, http.StatusRequestEntityTooLarge, fmt.Errorf("more than %d events in one batch", trace.BatchMaxEvents))
		return
	}
	acked, err := m.ingest(id, secret, &b, len(body))
	switch {
	case err == errNodeAuth:
		fail(w, http.StatusUnauthorized, err)
	case err == errSlowDown:
		w.Header().Set("Retry-After", "5")
		fail(w, http.StatusTooManyRequests, err)
	case err != nil:
		fail(w, 400, err)
	default:
		writeJSON(w, 200, trace.BatchReply{Acked: acked})
	}
}

// ingest validates and stores a node's batch. The node's own claims about
// who it is and which job an event belongs to are not trusted: the node
// name, id and role come from the manager's records, and an event may only
// belong to the node's own job (a claim of another job is removed and kept
// as the field claimed_job). Events without a job are attributed to the
// node's current job, if it has one.
func (m *Manager) ingest(id, secret string, b *trace.Batch, size int) (uint64, error) {
	m.mu.Lock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		m.mu.Unlock()
		return 0, errNodeAuth
	}
	n.LastSeen = time.Now()
	name, role, jobID := n.Name, roleOf(n.Kind), n.JobID
	// The node's clock: how far it is off. Its events are put on the
	// manager's clock by the time the node says it sent this batch (exact
	// for this batch, also right after an appliance set its clock); an
	// older node that does not say: by what it measured (round trip
	// halved, clock.go), which is also what the node record shows.
	var skew time.Duration
	measured := n.ClockAt != nil && time.Since(*n.ClockAt) < 15*time.Minute
	switch {
	case !b.Now.IsZero():
		skew = time.Since(b.Now)
		if !measured {
			m.clockSeen(n, skew)
		}
	case measured:
		skew = time.Duration(n.ClockOffMS) * time.Millisecond
	}
	if jobID != "" && m.Jobs[jobID] == nil {
		jobID = ""
	}
	// Lines a node wrote without a pass number (older nodes, plain lines)
	// belong to the pass its job runs now.
	runPass := 0
	if j := m.Jobs[jobID]; j != nil && (j.State == "syncing" || j.State == "cutover") {
		runPass = j.PassNo
	}
	m.mu.Unlock()

	if !m.store.allow(id, len(b.Events), size) {
		m.tr.Event(trace.Warn, "node.logs", fmt.Sprintf("%s %q sends logs faster than allowed; asked it to slow down", role, name), trace.F{"node_id": id})
		return 0, errSlowDown
	}
	evs := make([]*trace.Event, 0, len(b.Events))
	claimed := map[string]int{}
	// A collector or Hyper-V host agent has no job of its own and works
	// for many: a line it files under a job is taken when that job's
	// source is read through the connection this node serves (asked once
	// per batch, and only when a line makes such a claim).
	var served map[string]bool
	serves := func(job string) bool {
		if served == nil {
			served = m.jobsServedBy(id)
		}
		return served[job]
	}
	for _, raw := range b.Events {
		var e trace.Event
		if json.Unmarshal(raw, &e) != nil || e.Seq == 0 {
			continue
		}
		if e.Job != "" && e.Job != jobID && !serves(e.Job) {
			claimed[e.Job]++
			if e.F == nil {
				e.F = trace.F{}
			}
			e.F["claimed_job"] = e.Job
			e.Job = ""
		}
		if e.Job == "" {
			e.Job = jobID
		}
		if e.Pass == 0 && e.Job != "" && e.Job == jobID {
			e.Pass = runPass
		}
		if e.T.IsZero() {
			e.T = time.Now().UTC()
		}
		e.Node, e.NodeID, e.Role = name, id, role
		if skew >= 2*time.Second || skew <= -2*time.Second {
			e.Skew = skew.Milliseconds()
		} else {
			e.Skew = 0
		}
		e.Level = trace.NormLevel(e.Level)
		e.Msg, e.Err, e.Step, e.Ph = clip(e.Msg, 8192), clip(e.Err, 8192), clip(e.Step, 64), clip(e.Ph, 16)
		if fb, _ := json.Marshal(e.F); len(fb) > 32<<10 {
			e.F = trace.F{"fields_cut": len(fb)}
		}
		e = e.Redacted()
		evs = append(evs, &e)
	}
	stored, acked := m.store.dedupe(id, b.Stream, evs)
	if len(stored) == 0 && acked < b.FromSeq-1 && b.FromSeq > 0 {
		// The node offers nothing new and the manager knows less than the
		// node thinks (manager restarted): acknowledge what was offered.
		acked = b.FromSeq - 1
	}
	m.store.append(stored...)
	for job, cnt := range claimed {
		m.tr.Event(trace.Warn, "node.logs", fmt.Sprintf("%s %q sent %d event(s) claiming job %s, which is not its job; kept in its own log", role, name, cnt, job),
			trace.F{"node_id": id, "claimed_job": job})
	}

	// Feed the short job log (console) with warnings and failures, and
	// remember which step stopped the job.
	m.mu.Lock()
	m.applyJobNotes()
	changed := false
	for _, e := range stored {
		j := m.Jobs[e.Job]
		if j == nil {
			continue
		}
		if e.Ph == trace.PhFail || trace.LevelRank(e.Level) >= 2 && e.Ph != trace.PhProgress {
			line := e.Msg
			if e.Err != "" && !strings.Contains(line, e.Err) {
				line += ": " + e.Err
			}
			// With the time the node wrote it: after an outage its lines
			// arrive together, and three retries with pauses of 25 to 35 s
			// must not read as three in one second (lab, 2026-12-07).
			j.addLogAt(e.When(), role+": "+line)
			changed = true
		}
		if m.sourceOffEvent(j, e) {
			changed = true
		}
		if m.startsWithHost(j, e) {
			changed = true
		}
		m.groupSourceBack(j, e)
		if m.sourceMoment(j, e) {
			changed = true
		}
		if m.netOpenEvent(j, e) {
			changed = true
		}
		if m.backSourceEvent(j, e) {
			changed = true
		}
		if m.linkTroubleEvent(j, e) {
			changed = true
		}
		// The source let its writes go on by itself, although its pause
		// was to be kept until it is off the network (pausehold.go).
		if e.Step == "source.thaw" && e.Role == "source" && j.SrcPaused {
			j.SrcPaused, j.pauseAsked = false, true
			changed = true
		}
		// The same after the order to go off was given, before the source
		// took it: a source that keeps its pause lets go only when it is off
		// the network, after its word (lab, 2026-12-22: "its writes stayed
		// paused" was recorded for a source that had just said the opposite).
		if e.Step == "source.thaw" && e.Ph != trace.PhStart && e.Role == "source" && e.Pass == j.PassNo && j.srcOffHeld && j.srcOffAt.IsZero() {
			j.srcOffHeld = false
			j.logStep(trace.Warn, "source.freeze", trace.PhSkip, "the pause of the source's writes was not kept until it is off the network, although that was chosen: it ended before the source took the order to go off. "+
				"What reached the source since then is not on the new VM. The line of its agent above says when and why", nil)
			changed = true
		}
		// How long the new VM took to adapt the copied system: what the
		// console says while the next one runs ("the last ones took ...").
		if e.Step == "finalize" && e.Ph == trace.PhOK && e.Role == "receiver" && e.Pass == j.PassNo && e.DurMS > 0 {
			j.AdaptSec = float64(e.DurMS) / 1000
			changed = true
		}
		if e.Ph == trace.PhFail && e.Pass == j.PassNo {
			step := e.Step
			if step == "power.source-off" && fieldTrue(e.F, "before_final") {
				step = stepOffWait // no cutover that waits for a person (heldWhy)
			}
			if cutShort(step, e.Err) {
				step = "pass.done"
			}
			j.failStep(step)
			changed = true
		}
	}
	m.mu.Unlock()
	if changed {
		m.nudge()
	}
	return acked, nil
}

// ---------------------------------------------------------------------------
// GET /api/jobs/<id>/trail?level=&since=&limit=&step=

// cutShort: a disk was being read or written when the connection between the two machines
// ended, and that is what stopped it, not the disk. Named as the step that failed, it sent
// people to look at the new VM's disk for a source that had been switched off (the lab, 27
// December). What a disk itself answers names the disk, also where it says "timed out".
func cutShort(step, err string) bool {
	if !strings.HasPrefix(step, "disk.") || strings.Contains(err, "/dev/") || strings.Contains(err, "PhysicalDrive") {
		return false
	}
	return networkFailure(err)
}

func (m *Manager) hTrail(w http.ResponseWriter, r *http.Request, id string) {
	m.mu.Lock()
	j := m.Jobs[id]
	m.mu.Unlock()
	files := m.store.jobFiles(id)
	if j == nil && len(files) == 0 {
		fail(w, 404, errors.New("no such job"))
		return
	}
	qv := r.URL.Query()
	q := trailQuery{Level: trace.NormLevel(qv.Get("level")), Step: qv.Get("step")}
	if s := qv.Get("since"); s != "" {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			fail(w, 400, fmt.Errorf("since: an RFC 3339 time such as 2026-12-11T09:00:00Z (not %q)", s))
			return
		}
		q.Since = t
	}
	q.Limit, _ = strconv.Atoi(qv.Get("limit"))
	if q.Limit <= 0 {
		q.Limit = 2000
	}
	if q.Limit > 20000 {
		q.Limit = 20000
	}
	evs, more := m.store.trail(id, q)
	if evs == nil {
		evs = []trace.Event{}
	}
	writeJSON(w, 200, map[string]interface{}{"job": id, "events": evs, "more": more})
}

// jobsServedBy: the jobs whose source is read through a connection that
// node id serves as its collector or Hyper-V host agent.
func (m *Manager) jobsServedBy(id string) map[string]bool {
	out := map[string]bool{}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || (n.Kind != "collector" && n.Kind != "hyperv-host") {
		return out
	}
	conns := map[string]bool{}
	for _, c := range m.Conns {
		if c.Collector != nil && c.Collector.NodeID == id {
			conns[c.Name] = true
		}
	}
	if len(conns) == 0 {
		return out
	}
	for _, j := range m.Jobs {
		if src := m.Nodes[j.SourceNode]; src != nil && conns[src.Conn] {
			out[j.ID] = true
		}
	}
	return out
}
