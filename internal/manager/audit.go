package manager

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/trace"
)

// The audit record: who did what. Every order from the console or the CLI
// that creates, changes, cuts over or removes something is one line of
// <data>/logs/audit.jsonl (rotated at 20 MB, 10 kept). The actor is
// the named account (accounts.go), or "admin" for the admin token and the
// console password (the break-glass account).

// AuditEntry is one line of the audit record.
type AuditEntry struct {
	At     time.Time `json:"at"`
	Actor  string    `json:"actor"`
	Action string    `json:"action"`
	Target string    `json:"target,omitempty"`
	Remote string    `json:"remote,omitempty"`
	Result string    `json:"result,omitempty"` // "" = done; else why it was refused
	F      trace.F   `json:"f,omitempty"`
	// Name: what the machine of Target is called now. Looked up for the
	// answer (hAudit): the record has the id, which no rename changes.
	Name string `json:"name,omitempty"`
}

// called: the name of the machine an entry is about, "" when it is about
// none. names: by id, of the machines that are here (auditNames); of one
// that is gone, the entry of its removal and those of an order for many
// machines have the name.
func (e *AuditEntry) called(names map[string]string) string {
	if n := names[e.Target]; n != "" || !strings.HasPrefix(e.Action, "job.") && !strings.HasPrefix(e.Action, "machines.") {
		return n
	}
	n, _ := e.F["name"].(string)
	return n
}

// auditNames: what the machines are called, by id: those that are here and
// those in the archive.
func (m *Manager) auditNames() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make(map[string]string, len(m.archive)+len(m.Nodes)+len(m.Jobs))
	for _, a := range m.archive {
		names[a.ID] = a.Name
	}
	for id, n := range m.Nodes {
		names[id] = n.Name
	}
	for id, j := range m.Jobs {
		names[id] = j.Name
	}
	return names
}

type auditLog struct {
	mu sync.Mutex
	f  *trace.RotFile
}

// auditFileName: the audit record, its older files audit.jsonl.1 to .10
// beside it. The size cap of the logs leaves them alone (logstore.go).
const auditFileName = "audit.jsonl"

func (m *Manager) auditFile() *trace.RotFile {
	m.aud.mu.Lock()
	defer m.aud.mu.Unlock()
	if m.aud.f == nil {
		m.aud.f = &trace.RotFile{Path: filepath.Join(m.cfg.DataDir, "logs", auditFileName), MaxBytes: 20 << 20, Keep: 10}
	}
	return m.aud.f
}

// audit records an order. r may be nil (an order the manager gives itself
// on a person's behalf, e.g. a batch). Not under m.mu.
func (m *Manager) audit(r *http.Request, action, target string, f trace.F) {
	m.auditResult(r, action, target, "", f)
}

func (m *Manager) auditResult(r *http.Request, action, target, result string, f trace.F) {
	m.auditWrite(r, action, target, result, f, true)
}

// auditMany writes an entry without waiting for the disk; the caller
// calls auditSync once after many (an act on 1,000 machines would
// otherwise wait for 1,000 fsyncs).
func (m *Manager) auditMany(r *http.Request, action, target, result string, f trace.F) {
	m.auditWrite(r, action, target, result, f, false)
}

func (m *Manager) auditSync() {
	f2 := m.auditFile()
	m.aud.mu.Lock()
	f2.Sync()
	m.aud.mu.Unlock()
}

// auditTextMax: how much of a target or a result one entry keeps. A path or
// a refusal is as long as the caller made it (headers up to 64 KiB); a few
// thousand such calls pushed every older entry out of the record.
const auditTextMax = 500

func auditCut(s string) string {
	if r := []rune(s); len(r) > auditTextMax {
		return string(r[:auditTextMax]) + fmt.Sprintf(" … (%d characters more)", len(r)-auditTextMax)
	}
	return s
}

func (m *Manager) auditWrite(r *http.Request, action, target, result string, f trace.F, sync bool) {
	e := AuditEntry{At: time.Now().UTC(), Actor: "admin", Action: action, Target: auditCut(target), Result: auditCut(trace.Redact(result)), F: trace.RedactFields(f)}
	if r != nil {
		e.Remote = r.RemoteAddr
	}
	if ri := reqOf(r); ri != nil && ri.actor != "" {
		e.Actor = ri.actor
		ri.audited = true
	}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	f2 := m.auditFile()
	m.aud.mu.Lock()
	f2.Write(append(b, '\n'))
	if sync {
		f2.Sync()
	}
	m.aud.mu.Unlock()
}

// auditSignInFailed records a sign-in by name that failed: nobody is
// signed in yet, so the actor is "anonymous" and the name tried is the
// target (the account did not act).
func (m *Manager) auditSignInFailed(r *http.Request, name, result string, f trace.F) {
	m.auditActor(actorAnonymous, r.RemoteAddr, "account.login", name, result, f)
	m.auditSync()
}

// actorAnonymous: the actor of a failed sign-in.
const actorAnonymous = "anonymous"

// auditNode records what a machine (not a person) tried: actor "node".
func (m *Manager) auditNode(remote, action, target, result string, f trace.F) {
	m.auditActor("node", remote, action, target, result, f)
}

// auditActor records what the manager itself ("manager") or a machine
// ("node") did or tried.
func (m *Manager) auditActor(actor, remote, action, target, result string, f trace.F) {
	e := AuditEntry{At: time.Now().UTC(), Actor: actor, Remote: remote, Action: action, Target: auditCut(target), Result: auditCut(trace.Redact(result)), F: trace.RedactFields(f)}
	b, err := json.Marshal(e)
	if err != nil {
		return
	}
	f2 := m.auditFile()
	m.aud.mu.Lock()
	f2.Write(append(b, '\n'))
	m.aud.mu.Unlock()
}

// hAudit: GET /api/audit?limit=N&target=X&q=words: the newest entries first.
func (m *Manager) hAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 || limit > 5000 {
		limit = 200
	}
	q := r.URL.Query()
	target, action, actor := q.Get("target"), q.Get("action"), q.Get("actor")
	prefix := q.Get("action_prefix")
	var since, until, before time.Time
	for _, x := range []struct {
		k string
		t *time.Time
	}{{"since", &since}, {"until", &until}, {"before", &before}} {
		if v := q.Get(x.k); v != "" {
			t, err := time.Parse(time.RFC3339Nano, v)
			if err != nil {
				fail(w, 400, fmt.Errorf("%s: an RFC 3339 time (not %q)", x.k, v))
				return
			}
			*x.t = t
		}
	}
	names, words := m.auditNames(), strings.ToLower(strings.TrimSpace(q.Get("q")))
	keep := func(e *AuditEntry) bool {
		return (target == "" || e.Target == target) && (action == "" || e.Action == action) && (actor == "" || e.Actor == actor) &&
			(words == "" || strings.Contains(strings.ToLower(e.Target+"\n"+e.called(names)), words)) &&
			(prefix == "" || strings.HasPrefix(e.Action, prefix)) && (since.IsZero() || !e.At.Before(since)) &&
			(until.IsZero() || !e.At.After(until)) && (before.IsZero() || e.At.Before(before))
	}
	var out []AuditEntry
	for _, p := range trace.Segments(filepath.Join(m.cfg.DataDir, "logs", auditFileName)) {
		fh, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			var e AuditEntry
			if json.Unmarshal(sc.Bytes(), &e) != nil || !keep(&e) {
				continue
			}
			out = append(out, e)
			if len(out) > 4*limit {
				out = append(out[:0], out[len(out)-2*limit:]...)
			}
		}
		fh.Close()
	}
	full := len(out) >= limit
	if len(out) > limit {
		// Entries that share the time of the oldest one given come on
		// this page too: the next page starts before that time, and would
		// otherwise skip them.
		cut := len(out) - limit
		for cut > 0 && out[cut-1].At.Equal(out[cut].At) {
			cut--
		}
		out = out[cut:]
	}
	for a, b := 0, len(out)-1; a < b; a, b = a+1, b-1 {
		out[a], out[b] = out[b], out[a]
	}
	for i := range out {
		out[i].Name = out[i].called(names)
	}
	if out == nil {
		out = []AuditEntry{}
	}
	// The next page: entries before the oldest one given (newest first).
	next := ""
	if full {
		next = out[len(out)-1].At.UTC().Format(time.RFC3339Nano)
	}
	writeJSON(w, 200, map[string]interface{}{"entries": out, "next_before": next})
}
