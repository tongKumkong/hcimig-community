package manager

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Slow actions on many machines run as an operation: a hand-over to SCP
// takes seconds per machine, so "handover" on 1,000 machines is answered
// at once (202) and the machines are handed over a few at a time, the
// results streamed into the operation like a batch
// (GET /api/machines/act/{id}). How many at once adapts: it starts at 2,
// grows while hand-overs come back quickly and halves when one fails or
// is slow, never above Options.HandoverParallelMax (default 8).

const (
	opStart        = 2
	opParallelMax  = 8
	opQuick        = 10 * time.Second // a hand-over this quick lets one more run at once
	opSlow         = 60 * time.Second // one this slow halves them
	keepOperations = 50
)

// asyncActions: actions run as an operation.
var asyncActions = map[string]bool{"handover": true}

// ActOp is one operation: the ActResult so far, and its progress.
type ActOp struct {
	ID       string     `json:"id"`
	Action   string     `json:"action"`
	Account  string     `json:"account,omitempty"`
	State    string     `json:"state"` // running | done
	Created  time.Time  `json:"created"`
	Finished *time.Time `json:"finished,omitempty"`
	Matched  int        `json:"matched"`
	Parallel int        `json:"parallel"`
	Running  []actItem  `json:"running"`
	Waiting  int        `json:"waiting"`
	Done     []actItem  `json:"done"`
	Refused  []actItem  `json:"refused"`
	Progress string     `json:"progress"`
	// Stopped: why the operation started no more machines before its end
	// (its account was disabled, made read-only or removed).
	Stopped string `json:"stopped,omitempty"`
	// DoneCount, RefusedCount: the lengths of the whole lists; Cursor
	// ("<done>.<refused>"): with GET ...?since=<cursor>, done and refused
	// carry only what was added after it (ChangedOnly). Running is whole.
	DoneCount    int    `json:"done_count"`
	RefusedCount int    `json:"refused_count"`
	Cursor       string `json:"cursor"`
	ChangedOnly  bool   `json:"changed_only,omitempty"`
}

type actOps struct {
	mu    sync.Mutex
	byID  map[string]*ActOp
	order []string
}

func (o *ActOp) progress() {
	o.Progress = fmt.Sprintf("%d of %d done, %d refused, %d under way (%d at once)", len(o.Done), o.Matched, len(o.Refused), len(o.Running), o.Parallel)
	if o.State == "done" {
		o.Progress = fmt.Sprintf("%d of %d done, %d refused", len(o.Done), o.Matched, len(o.Refused))
	}
	if o.Stopped != "" {
		o.Progress += " (stopped: " + o.Stopped + ")"
	}
}

// opAccountStopped: why an operation started by a named account may start
// no more machines, or "" when it may (the break-glass admin's always may).
// The same rule as for a batch: the account was disabled, made read-only,
// or removed (a new account of the same name is another account).
func (m *Manager) opAccountStopped(ar *http.Request) string {
	a := acctOf(ar)
	if a == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.Accounts[a.Name] != a:
		return "the account " + a.Name + " that started the operation was removed"
	case a.Disabled:
		return "the account " + a.Name + " that started the operation was disabled"
	case a.Role == RoleReadOnly:
		return "the account " + a.Name + " that started the operation was made read-only"
	}
	return ""
}

func (o *ActOp) view() ActOp {
	return o.viewSince("")
}

// viewSince: the operation, with only the done and refused items added
// after the cursor (all of them for ""). m.ops.mu held.
func (o *ActOp) viewSince(since string) ActOp {
	v := *o
	d, rf := 0, 0
	if since != "" {
		fmt.Sscanf(since, "%d.%d", &d, &rf)
		v.ChangedOnly = true
	}
	if d < 0 || d > len(o.Done) {
		d = 0
	}
	if rf < 0 || rf > len(o.Refused) {
		rf = 0
	}
	v.Running = append([]actItem{}, o.Running...)
	v.Done = append([]actItem{}, o.Done[d:]...)
	v.Refused = append([]actItem{}, o.Refused[rf:]...)
	v.DoneCount, v.RefusedCount = len(o.Done), len(o.Refused)
	v.Cursor = fmt.Sprintf("%d.%d", len(o.Done), len(o.Refused))
	return v
}

func (m *Manager) handoverParallelMax() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Options.HandoverParallelMax; n > 0 {
		return n
	}
	return opParallelMax
}

// startOp runs action on the rows that passed the checks (todo) in the
// background; refused holds those refused already.
func (m *Manager) startOp(r *http.Request, action, arg string, matched int, todo []*machineRow, refused []actItem) *ActOp {
	op := &ActOp{ID: proto.NewToken()[:10], Action: action, Account: accountName(acctOf(r)), State: "running", Created: time.Now().UTC(),
		Matched: matched, Parallel: opStart, Running: []actItem{}, Waiting: len(todo), Done: []actItem{}, Refused: append([]actItem{}, refused...)}
	op.progress()
	m.ops.mu.Lock()
	if m.ops.byID == nil {
		m.ops.byID = map[string]*ActOp{}
	}
	m.ops.byID[op.ID] = op
	m.ops.order = append(m.ops.order, op.ID)
	for len(m.ops.order) > keepOperations {
		if o := m.ops.byID[m.ops.order[0]]; o != nil && o.State == "running" {
			break
		}
		delete(m.ops.byID, m.ops.order[0])
		m.ops.order = m.ops.order[1:]
	}
	m.ops.mu.Unlock()
	// Each machine's audit record is written with the request's actor,
	// after the request ended: a copy of what it needs.
	ar := &http.Request{RemoteAddr: r.RemoteAddr}
	if ri := reqOf(r); ri != nil {
		ar = withReq(ar, &reqInfo{actor: ri.actor, account: ri.account})
	}
	m.auditResult(r, "machines."+action+".start", op.ID, "", trace.F{"matched": matched, "arg": arg})
	m.ops.mu.Lock()
	v := op.view() // the answer: the operation as it starts (it changes in the background)
	m.ops.mu.Unlock()
	go m.runOp(op, action, arg, todo, ar)
	return &v
}

type opResult struct {
	it   actItem
	err  error
	took time.Duration
}

func (m *Manager) runOp(op *ActOp, action, arg string, todo []*machineRow, ar *http.Request) {
	results := make(chan opResult)
	inFlight, next := 0, 0
	par := opStart
	for next < len(todo) || inFlight > 0 {
		for next < len(todo) && inFlight < par {
			if why := m.opAccountStopped(ar); why != "" {
				// The account was disabled, made read-only or removed: no
				// machine is started any more; those under way finish.
				m.ops.mu.Lock()
				for _, row := range todo[next:] {
					op.Refused = append(op.Refused, actItem{ID: row.ID, Name: row.Name, Reason: why})
				}
				op.Waiting = 0
				op.Stopped = why
				op.progress()
				m.ops.mu.Unlock()
				m.auditResult(ar, "machines."+action+".stop", op.ID, why, trace.F{"not_started": len(todo) - next})
				next = len(todo)
				break
			}
			row := todo[next]
			next++
			inFlight++
			it := actItem{ID: row.ID, Name: row.Name}
			m.ops.mu.Lock()
			op.Running = append(op.Running, it)
			op.Waiting = len(todo) - next
			op.Parallel = par
			op.progress()
			m.ops.mu.Unlock()
			go func() {
				t0 := time.Now()
				err := m.Action(it.ID, actActions[action], arg)
				if err == nil {
					m.noteCutoverBy(it.ID, actActions[action], arg, whoOf(ar)) // for the hand-off record
				}
				results <- opResult{it, err, time.Since(t0)}
			}()
		}
		if inFlight == 0 {
			continue // stopped with nothing under way
		}
		res := <-results
		inFlight--
		why := ""
		if res.err != nil {
			why = res.err.Error()
			par = halve(par)
		} else if res.took > opSlow {
			par = halve(par)
		} else if res.took < opQuick {
			par++
		}
		if max := m.handoverParallelMax(); par > max {
			par = max
		}
		m.auditResult(ar, "machines."+action, res.it.ID, why, trace.F{"arg": arg, "name": res.it.Name, "operation": op.ID})
		m.ops.mu.Lock()
		for i, x := range op.Running {
			if x.ID == res.it.ID {
				op.Running = append(op.Running[:i], op.Running[i+1:]...)
				break
			}
		}
		if res.err != nil {
			res.it.Reason = why
			op.Refused = append(op.Refused, res.it)
		} else {
			op.Done = append(op.Done, res.it)
		}
		op.Parallel = par
		op.progress()
		m.ops.mu.Unlock()
	}
	m.ops.mu.Lock()
	now := time.Now().UTC()
	op.State, op.Finished = "done", &now
	op.progress()
	m.ops.mu.Unlock()
}

// hActOp is GET /api/machines/act/{id}: an operation's progress.
func (m *Manager) hActOp(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/api/machines/act/")
	a := acctOf(r)
	m.ops.mu.Lock()
	op := m.ops.byID[id]
	var v ActOp
	if op != nil && (a == nil || a.Role == RoleAdmin || op.Account == a.Name) {
		v = op.viewSince(r.URL.Query().Get("since"))
	} else {
		op = nil
	}
	m.ops.mu.Unlock()
	if op == nil {
		fail(w, 404, fmt.Errorf("no operation %q (the last %d are kept)", id, keepOperations))
		return
	}
	writeJSON(w, 200, v)
}
