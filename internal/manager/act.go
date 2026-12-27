package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// actActions: what POST /api/machines/act does, as the job action it uses.
var actActions = map[string]string{
	"start":        "start",        // create the VM (when hcimig creates it) and start copying
	"plan-cutover": "cutover-at",   // arg: RFC 3339 time, or "off"
	"source-after": "source-after", // arg: keep | disconnect | shutdown | ""
	"pause":        "pause",
	"resume":       "resume",
	"stop":         "stop", // the copy that runs, and all that would start by itself (takeback.go)
	"remove":       "delete",
	"set-wave":     "set-wave", // arg: the wave, or "" to take the machine out
	// arg: "<application group>" or "<group>:<tier>"; "" takes the machine out (appgroup.go)
	"set-app-group": "set-app-group",
	"handover":      "handover",     // SCP: hand over again (scpjob.go)
	"start-anyway":  "start-anyway", // SCP: start a VM whose hand-over failed where it is
	"set-target":    "set-target",   // arg: the target as JSON (jobtarget.go)
	"verify":        "verify",       // the copy that compares everything (re-reads the new VM's disks)
	"settings":      "settings",     // arg: what changes as JSON (jobsettings.go)
	"apply-rules":   "apply-rules",  // place it again by the mapping rules as they are now (jobtarget.go)
	"accept-clock":  "accept-clock", // copy although the clock of the VM's host is wrong (hostclock.go)
	"mark-checked":  "mark-checked", // arg: a note; a person looked at the new VM, and it is in order (checkword.go)
	// arg: yes | mixed; their sources are gone for good (fromcopy.go)
	"start-from-copy": "start-from-copy",
	CmdOldOff:         CmdOldOff, // their sources are not needed any more: shut down (oldoff.go)
}

// ActReq is the body of POST /api/machines/act.
type ActReq struct {
	Action string   `json:"action"`
	Arg    actArg   `json:"arg,omitempty"`
	IDs    []string `json:"ids,omitempty"`
	// Filter: the parameters of GET /api/machines (q, group, site, ...;
	// a list for several values). With a filter, Expect must be the number
	// of machines it matches, as the caller saw it: if the list changed in
	// between, nothing is done.
	Filter map[string][]string `json:"filter,omitempty"`
	Expect *int                `json:"expect,omitempty"`
}

// actArg is a string, or for set-target the target as a JSON object
// (kept as its JSON text; a JSON string holding it works too).
type actArg string

func (a *actArg) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*a = actArg(s)
		return nil
	}
	if len(b) > 0 && b[0] == '{' {
		*a = actArg(b)
		return nil
	}
	if string(b) == "null" {
		*a = ""
		return nil
	}
	return errors.New("arg: a string, or for set-target and settings a JSON object")
}

type actItem struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Reason string `json:"reason,omitempty"`
	// Note: "unchanged" when the rules (apply-rules) place the machine where
	// it is already, or nothing of it was there to stop; else what a stop or
	// a pause took back, in words.
	Note string `json:"note,omitempty"`
	// TookBack, PlanStays: as in the answer of the action stop of one machine.
	TookBack  []string   `json:"took_back,omitempty"`
	PlanStays *time.Time `json:"plan_stays,omitempty"`
}

// ActResult says what was done and what was refused, machine by machine.
type ActResult struct {
	Action  string    `json:"action"`
	Matched int       `json:"matched"`
	Done    []actItem `json:"done"`
	Refused []actItem `json:"refused"`
	op      *ActOp    // a slow action runs as an operation (actops.go)
}

func (m *Manager) hMachinesAct(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	var req ActReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
		fail(w, 400, err)
		return
	}
	res, code, err := m.act(r, req)
	if err != nil {
		fail(w, code, err)
		return
	}
	if res.op != nil {
		writeJSON(w, 202, res.op)
		return
	}
	writeJSON(w, 200, res)
}

func (m *Manager) act(r *http.Request, req ActReq) (*ActResult, int, error) {
	action, ok := actActions[req.Action]
	if !ok {
		var names []string
		for k := range actActions {
			names = append(names, k)
		}
		sort.Strings(names)
		return nil, 400, fmt.Errorf("action is one of: %s", strings.Join(names, ", "))
	}
	if (len(req.IDs) == 0) == (req.Filter == nil) {
		return nil, 400, errors.New("give either ids or a filter")
	}
	var rows []*machineRow
	a := acctOf(r)
	if req.Action == "change-record" {
		if err := trustedAdminOnly(a, string(req.Arg)); err != nil {
			return nil, 403, err
		}
	}
	if a != nil && a.Role != RoleAdmin && req.Action == "set-wave" && req.Arg != "" && !listHas(a.Scope.Waves, string(req.Arg)) {
		return nil, 403, fmt.Errorf("your account %s may not use wave %s", a.Name, req.Arg)
	}
	if req.Action == "set-app-group" {
		if err := m.groupArgAllowed(a, string(req.Arg)); err != nil {
			return nil, 403, err
		}
	}
	set := m.scopedSet(m.machines(), a)
	if req.Filter != nil {
		if req.Expect == nil {
			return nil, 400, errors.New("with a filter, say how many machines you expect it to match (expect)")
		}
		u := &http.Request{URL: &url.URL{RawQuery: url.Values(req.Filter).Encode()}}
		rows, _ = selectMachines(set, machineQueryOf(u), false)
		if len(rows) != *req.Expect {
			return nil, 409, fmt.Errorf("the filter matches %d machines now, not %d: nothing was done; look at the list again", len(rows), *req.Expect)
		}
	} else {
		byID := make(map[string]*machineRow, len(set.rows))
		for _, row := range set.rows {
			byID[row.ID] = row
		}
		for _, id := range req.IDs {
			if row := byID[id]; row != nil {
				rows = append(rows, row)
			} else {
				rows = append(rows, &machineRow{ID: id, Kind: "missing"})
			}
		}
	}
	var target *Target
	if req.Action == "set-target" {
		if err := json.Unmarshal([]byte(req.Arg), &target); err != nil || target.empty() {
			return nil, 400, errors.New(`set-target: arg is the target as JSON, e.g. {"pool": "...", "tenant": "...", "cards": [{"network": "vpc:..."}]}`)
		}
	}
	res := &ActResult{Action: req.Action, Matched: len(rows), Done: []actItem{}, Refused: []actItem{}}
	// Removing machines with their new VMs deletes VMs on the platform, one
	// call each: an operation, like the hand-over, not one long request.
	if asyncActions[req.Action] || (req.Action == "remove" && req.Arg == "with-vm") {
		var todo []*machineRow
		for _, row := range rows {
			switch row.Kind {
			case "missing":
				res.Refused = append(res.Refused, actItem{ID: row.ID, Reason: "no such machine"})
			case "source":
				res.Refused = append(res.Refused, actItem{ID: row.ID, Name: row.Name, Reason: "this source has no migration set up yet"})
			default:
				if req.Action == "remove" && m.wentBack(row.ID) {
					res.Refused = append(res.Refused, actItem{ID: row.ID, Name: row.Name, Reason: onlyThere})
					break
				}
				todo = append(todo, row)
			}
		}
		res.op = m.startOp(r, req.Action, string(req.Arg), len(rows), todo, res.Refused)
		return res, 202, nil
	}
	if len(rows) > 1 {
		defer m.manyBegins()()
	}
	for _, row := range rows {
		it := actItem{ID: row.ID, Name: row.Name}
		var err error
		switch row.Kind {
		case "missing":
			err = errors.New("no such machine")
		case "source":
			err = errors.New("this source has no migration set up yet")
		case "job":
			if target != nil {
				_, err = m.SetTarget(row.ID, target.clone(), a)
				break
			}
			if req.Action == "apply-rules" {
				var changed bool
				if changed, err = m.ApplyRules(row.ID, a); err == nil && !changed {
					it.Note = "unchanged" // the rules place it where it is
				}
				break
			}
			arg := string(req.Arg)
			if action == "settings" {
				arg = settingsBy(arg, whoOf(r), reqZone(r))
			}
			if action == "cutover-at" && arg != "" && arg != "off" {
				if err = m.plannedWithItsGroup(row.ID); err != nil {
					break
				}
			}
			err = m.Action(row.ID, action, arg)
			if action == "stop" || action == "pause" {
				it.stopSaid(m.tookBackOf(row.ID))
			}
			if errors.As(err, new(nothingToStop)) {
				it.Note, err = "unchanged", nil // of many chosen ones, not each has something to stop
			}
		default:
			err = m.Action(row.ID, action, string(req.Arg))
		}
		if err == nil {
			m.noteCutoverBy(row.ID, action, string(req.Arg), whoOf(r)) // for the hand-off record
		}
		why := ""
		if err != nil {
			why = err.Error()
		}
		m.auditMany(r, "machines."+req.Action, row.ID, why, trace.F{"arg": req.Arg, "name": row.Name})
		if err != nil {
			it.Reason = why
			res.Refused = append(res.Refused, it)
		} else {
			res.Done = append(res.Done, it)
		}
	}
	m.auditSync()
	return res, 200, nil
}
