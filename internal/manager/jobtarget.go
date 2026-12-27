package manager

// Changing where a job goes after it was created (docs/api-reference.md, "A job's
// target"): until its cutover starts, with the checks of creation.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// SetTarget changes the target of job id. a: the account asking (nil:
// admin). SCP figures it lacks are read without the lock, then it checks
// again.
func (m *Manager) SetTarget(id string, given *Target, a *Account) (*Job, error) {
	return m.setTargetRemake(id, given, a, false)
}

// SetTargetRemake is SetTarget for a machine whose new VM exists and must
// be elsewhere: the target is checked as for a machine without a VM, then
// the new VM hcimig made is deleted with its disks (the copy so far is
// lost) and the machine is as before its VM was made, with the new target.
// A person's choice, never implied by a changed target.
func (m *Manager) SetTargetRemake(id string, given *Target, a *Account) (*Job, error) {
	return m.setTargetRemake(id, given, a, true)
}

func (m *Manager) setTargetRemake(id string, given *Target, a *Account, remake bool) (*Job, error) {
	for i := 0; ; i++ {
		j, err := m.setTarget(id, given, a, remake)
		var ns *needSCP
		if i < 3 && errors.As(err, &ns) {
			if ferr := m.scpFetch(ns); ferr != nil {
				return nil, fmt.Errorf("reading SCP %s: %v", ns.conn, ferr)
			}
			continue
		}
		return j, err
	}
}

func (m *Manager) setTarget(id string, given *Target, a *Account, remake bool) (*Job, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || (a != nil && !m.seesJob(a, j)) {
		return nil, errNoSuchJob
	}
	if given.empty() {
		return nil, errors.New("give the target: a destination (with datastore and networks), or an SCP pool with tenant, group and networks")
	}
	switch {
	case j.State == "cutover" || j.State == "done" || j.ThenCutover:
		return nil, errors.New("the cutover has started or is over: the target cannot change any more")
	case j.busy != "":
		return nil, errBusy(j.busy)
	}
	n := m.Nodes[j.SourceNode]
	name := j.Name
	if n != nil {
		name = n.Name
	}
	var nics []dest.NICSpec
	if j.Spec != nil {
		nics = j.Spec.NICs
	}
	var waveT *Target
	if w := m.Waves[j.Wave]; w != nil {
		waveT = w.Target
	}
	t, d, err := m.resolveTarget(m.Mappings, given, "", cardNets(j, n, j.Origin), name, nics, waveT, a)
	if err != nil {
		return nil, err
	}
	if m.Dests[d] == nil {
		return nil, fmt.Errorf("destination %q is not configured", d)
	}
	if j.Test != nil && d != j.Destination {
		return nil, j.testHolds() // it can be ended only on the destination it was made on
	}
	if remake && j.VM != nil {
		// Checked before anything is deleted: the VM must be one hcimig
		// can delete, and no copy may be running.
		switch {
		case j.State == "syncing":
			return nil, errors.New("a copy is running: stop it or wait for it, then make the new VM again")
		case m.Dests[j.Destination] == nil || m.Dests[j.Destination].Driver == "manual":
			return nil, errors.New("hcimig does not operate this machine's destination: delete the VM you made on the platform, remove the machine and set it up again")
		}
	}
	if j.VM != nil && !remake {
		// The new VM exists: where it is and what it is plugged into stay;
		// what the hand-over to SCP does may change.
		old := j.Target
		if old == nil {
			old = &Target{}
		}
		// A datastore that was not given stays the VM's own: a rule or a
		// wave that changed since must not make this a move.
		if given.Datastore == "" {
			t.Datastore = old.Datastore
		}
		switch {
		case d != j.Destination:
			return nil, fmt.Errorf("the new VM already exists on %s: another destination needs a new VM. Make the new VM again with these settings (Change where it goes), which copies everything again", j.Destination)
		case t.Datastore != old.Datastore:
			// Also from or to "as the destination": the VM is where it was
			// made, and a changed setting would move nothing.
			on := "datastore " + old.Datastore
			if j.Made != nil && j.Made.Storage != "" {
				on = "datastore " + j.Made.Storage
			} else if old.Datastore == "" {
				on = "the datastore its destination chose"
			}
			return nil, fmt.Errorf("the new VM already exists on %s, and hcimig does not move it: move it on the platform (storage migration), or make the new VM again with these settings (Change where it goes), which copies everything again", on)
		case t.Pool == "" && !reflect.DeepEqual(t.Cards, old.Cards):
			return nil, errors.New("the new VM already exists with its networks: change them on the destination, or make the new VM again with these settings (Change where it goes), which copies everything again")
		}
	}
	if err := m.gateDestination(d); err != nil {
		return nil, err
	}
	tmp := *j
	tmp.Target, tmp.Destination, tmp.SCP = t, d, nil
	if err := m.mayUse(a, &tmp, n); err != nil {
		return nil, err
	}
	if err := m.scpJobCheck(&tmp); err != nil {
		return nil, err
	}
	if remake && j.VM != nil {
		// The new target holds: now the VM it no longer fits is deleted.
		// If the platform refuses, nothing is changed.
		was := j.VM.Name
		kept, err := m.removeNewVM(j, true)
		if err != nil {
			return nil, err
		}
		if m.Jobs[id] != j {
			return nil, errNoSuchJob // removed while the platform was asked
		}
		copies := len(j.Passes)
		j.Passes, j.State, j.Detail, j.FailedStep = nil, "new", "", ""
		if j.CutoverPlan != nil {
			j.CutoverPlan, j.PlanWait = nil, ""
			j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, "the planned cutover was dropped: the new VM is made again and nothing is copied yet. Plan it again after the first copy", nil)
		}
		j.logStep(trace.Warn, "job.target", trace.PhOK, fmt.Sprintf("the new VM %q was deleted with its disks, as chosen, to be made again with the new target: %d copy(ies) so far are lost and the first copy runs again. The source was not touched%s", was, copies, kept), trace.F{"vm": was, "copies_lost": copies})
	}
	j.Target, j.Destination, j.SCP = t, d, tmp.SCP
	j.logStep(trace.Info, "job.target", trace.PhOK, "the target was changed: "+orUnknown(t.Words()), trace.F{"destination": d, "target": t})
	m.sayNets(j)
	m.save()
	return j, nil
}

// ApplyRules places a machine again by the mapping rules as they are now
// (its wave's target and the site defaults included): for rules that were
// corrected after machines were added. Only a machine the rules placed, and
// only until its new VM is made: a place a person chose for the machine is
// never overridden, and a VM that exists is not moved. Returns whether the
// target changed.
func (m *Manager) ApplyRules(id string, a *Account) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || (a != nil && !m.seesJob(a, j)) {
		return false, errNoSuchJob
	}
	switch {
	case j.State == "cutover" || j.State == "done" || j.ThenCutover:
		return false, errors.New("the cutover has started or is over: the target cannot change any more")
	case j.busy != "":
		return false, errBusy(j.busy)
	case j.Target == nil || j.Target.Rule == "" || j.Target.Rule == "given":
		return false, errors.New("where this machine goes was chosen for it, not by a rule: change it on the machine's page (Change where it goes)")
	case j.VM != nil:
		return false, fmt.Errorf("its new VM %s already exists: the rules are applied again only to machines whose new VM is not made yet. Change where it goes on the machine's page", j.VM.Name)
	}
	n := m.Nodes[j.SourceNode]
	name := j.Name
	if n != nil {
		name = n.Name
	}
	var nics []dest.NICSpec
	if j.Spec != nil {
		nics = j.Spec.NICs
	}
	var waveT *Target
	if w := m.Waves[j.Wave]; w != nil {
		waveT = w.Target
	}
	t, d, err := m.resolveTarget(m.Mappings, nil, "", cardNets(j, n, j.Origin), name, nics, waveT, a)
	if err != nil {
		return false, err
	}
	if t == nil {
		// No rule, wave target or default matches any more: the one
		// destination there is.
		t = &Target{Destination: d, Rule: "the only destination"}
		t.Cards = cardsFor(t, nics, j.Origin)
	}
	// The same place: only the rule's label may differ (the rules were put
	// in another order), which is kept without a line in the record.
	same := *t
	same.Rule = j.Target.Rule
	if d == j.Destination && reflect.DeepEqual(&same, j.Target) {
		if t.Rule != j.Target.Rule {
			j.Target.Rule = t.Rule
			m.save()
		}
		return false, nil
	}
	if j.Test != nil && d != j.Destination {
		return false, j.testHolds()
	}
	if err := m.gateDestination(d); err != nil {
		return false, err
	}
	tmp := *j
	tmp.Target, tmp.Destination, tmp.SCP = t, d, nil
	if err := m.mayUse(a, &tmp, n); err != nil {
		return false, err
	}
	if err := m.scpJobCheck(&tmp); err != nil {
		return false, err
	}
	was := j.Target.Rule
	j.Target, j.Destination, j.SCP = t, d, tmp.SCP
	by := func(rule string) string {
		if rule == "" {
			return "no rule"
		}
		return fmt.Sprintf("the rule %q", rule)
	}
	j.logStep(trace.Info, "job.target", trace.PhOK, fmt.Sprintf("the mapping rules were applied again: placed by %s now, before by %s. The target: %s", by(t.Rule), by(was), orUnknown(t.Words())), trace.F{"destination": d, "target": t, "rule": t.Rule, "was": was})
	m.sayNets(j)
	m.save()
	return true, nil
}

var errNoSuchJob = errors.New("no such job")

// errBusy: hcimig is at work on the machine (what), and the order can be given
// again in a moment.
type errBusy string

func (e errBusy) Error() string {
	return "hcimig is at work on this machine (" + string(e) + "): try again in a moment"
}

func isBusy(err error) bool {
	var b errBusy
	return errors.As(err, &b)
}

// hJobTarget: PUT /api/jobs/{id}/target with a target.
func (m *Manager) hJobTarget(w http.ResponseWriter, r *http.Request, id string) {
	if r.Method != http.MethodPut {
		wrongMethod(w, "PUT")
		return
	}
	var t Target
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&t); err != nil {
		fail(w, 400, err)
		return
	}
	// ?remake=1: delete the new VM hcimig made and make it again with this
	// target (a person's choice; the console asks first).
	remake := r.URL.Query().Get("remake") == "1"
	j, err := m.setTargetRemake(id, &t, acctOf(r), remake)
	if err != nil {
		m.auditResult(r, "job.target", id, err.Error(), trace.F{"target": &t, "remake": remake})
		fail(w, statusOf(err, 400), err) // 404 no such job, 403 outside the account's scope
		return
	}
	m.mu.Lock()
	out := map[string]interface{}{"id": j.ID, "destination": j.Destination, "target": j.Target}
	m.mu.Unlock()
	m.audit(r, "job.target", id, trace.F{"destination": out["destination"], "target": out["target"], "remake": remake})
	m.Flush()
	writeJSON(w, 200, out)
}
