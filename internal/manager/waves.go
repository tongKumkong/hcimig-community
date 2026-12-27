package manager

// Waves (docs/api.md, "Waves"): named groups of machines that copy and cut over
// together, with their own copy interval, cutover window, limits within the
// global ones and an optional target default.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// Wave is one wave. Its state is derived from its machines (waveState).
type Wave struct {
	Name        string     `json:"name"`
	Note        string     `json:"note,omitempty"`
	IntervalMin int        `json:"interval_min,omitempty"` // copy interval of its machines (0: theirs)
	WindowStart *time.Time `json:"window_start,omitempty"` // the cutover window
	WindowEnd   *time.Time `json:"window_end,omitempty"`
	// Limits within the global ones: copies at a time (0: no own limit),
	// and Mbit/s per copy (0: the machine's own).
	MaxCopies int `json:"max_copies,omitempty"`
	LimitMbps int `json:"limit_mbps,omitempty"`
	// Times: how fast its copies go, and when, where LimitMbps does not say it
	// all (timesfor.go). Read through times().
	Times *Times `json:"times,omitempty"`
	// Target: where its machines go unless a mapping rule says otherwise.
	Target *Target `json:"target,omitempty"`
	// SourceAfter: what is done to the sources at cutover; "keep" (leave
	// them as they are) unless a person chose otherwise.
	SourceAfter string `json:"source_after,omitempty"`
	// NoCheckHold: the wave's planned cutovers do NOT wait when one of its
	// machines needs a look after its cutover (they do unless this is
	// set). Hold: they wait now, and why (goback.go). HoldReleased: when a
	// person let them go on last; what needed a look until then holds the
	// wave no more. Both are set by the manager only.
	NoCheckHold  bool       `json:"no_check_hold,omitempty"`
	Hold         *WaveHold  `json:"hold,omitempty"`
	HoldReleased *time.Time `json:"hold_released,omitempty"`
	Created      time.Time  `json:"created"`
}

// waveExists: m.mu held.
func (m *Manager) waveExists(name string) error {
	if m.Waves[name] == nil {
		return fmt.Errorf("there is no wave called %q", name)
	}
	return nil
}

// waveCounts: how many of a wave's machines are where.
type waveCounts struct {
	Machines    int `json:"machines"`
	New         int `json:"new"`
	Copying     int `json:"copying"`
	Ready       int `json:"ready"`
	CuttingOver int `json:"cutting_over"`
	Done        int `json:"done"`
	Problems    int `json:"problems"`
	Paused      int `json:"paused"`
	// ToStart: the machines "start the copies" starts (waveStarts).
	ToStart int `json:"to_start"`
	// Planned: the machines whose cutover has a time, their own or their
	// application group's; PlannedAt: the first of these times.
	Planned   int        `json:"planned"`
	PlannedAt *time.Time `json:"planned_at,omitempty"`
	// Planned cutovers that would be refused as the machine is now
	// (planheld.go), that wait past their time, and that did not start.
	PlanHeld    int `json:"plan_held"`
	PlanWaiting int `json:"plan_waiting"`
	PlanMissed  int `json:"plan_missed"`
	// LeaveOff: machines not cut over yet whose new VM is to be left off, because they are
	// switched off themselves (foundoff.go).
	LeaveOff int `json:"leave_off"`
	// OtherNet: machines whose new VM is on another network than the source, and that
	// have no new address yet (newaddr.go).
	OtherNet int `json:"other_network"`
	// AddrTaken: machines whose cutover waits because another machine has an address that
	// the new VM is to get (addrahead.go).
	AddrTaken int `json:"address_taken"`
	// ToDecide: machines that are copied, have no cutover planned, and whose cutover would
	// be refused until a person has decided something (Manager.decides).
	ToDecide int `json:"to_decide"`
	// OldOn: machines that are cut over and whose old machine still runs (oldback.go).
	OldOn int `json:"old_on"`
}

// toPlan: the machines a cutover can still be planned for.
func (c waveCounts) toPlan() int { return c.Machines - c.Done - c.CuttingOver }

// waveState: planned / copying / ready / cutting-over / done. m.mu held.
func (m *Manager) waveState(name string) (string, waveCounts) {
	return m.waveStateFor(name, nil)
}

// waveStateFor: waveState over the machines sees keeps (nil: all). m.mu held.
func (m *Manager) waveStateFor(name string, sees func(*Job) bool) (string, waveCounts) {
	var c waveCounts
	for _, j := range m.Jobs {
		if j.Wave == name && (sees == nil || sees(j)) {
			m.countIn(&c, j)
		}
	}
	return waveStateOf(c), c
}

// countIn adds j to the counts of its wave, with what the manager knows of
// it beside the job itself. m.mu held.
func (m *Manager) countIn(c *waveCounts, j *Job) {
	c.add(j, m.manualDest(j), m.plannedAt(j), m.planState(j))
	if m.silentReady(j) {
		c.Ready--
		c.Problems++
	}
	c.old(m.oldState(j))
	if m.addressTaken(j) {
		c.AddrTaken++
	}
	if m.decides(j) {
		c.ToDecide++
	}
}

// silentReady: j is in sync, and its source or its new VM does not report in: a
// problem in the list of machines, and so it is not counted with the ready ones of its wave. m.mu held.
func (m *Manager) silentReady(j *Job) bool {
	s, _ := m.silentSide(j)
	return s != "" && waveStage(j, m.manualDest(j)) == "ready"
}

// waveCountsAll: the counts of every wave in one walk over the jobs (the
// summary shows 50 waves: not 50 walks). sees: only the machines it keeps
// (one argument at most; none or nil: all). m.mu held.
func (m *Manager) waveCountsAll(sees ...func(*Job) bool) map[string]waveCounts {
	var keep func(*Job) bool
	if len(sees) > 0 {
		keep = sees[0]
	}
	out := map[string]waveCounts{}
	for _, j := range m.Jobs {
		if j.Wave != "" && (keep == nil || keep(j)) {
			c := out[j.Wave]
			m.countIn(&c, j)
			out[j.Wave] = c
		}
	}
	return out
}

// waveSees: the machines of a wave an account is told about: those in its
// scope (a wave in its scope only narrows, it never grants). nil for an
// admin: all of them. m.mu held when the result is called.
func (m *Manager) waveSees(a *Account) func(*Job) bool {
	if a == nil || a.Role == RoleAdmin {
		return nil
	}
	return func(j *Job) bool { return m.seesJob(a, j) }
}

// waveFor: the wave as an account is shown it, with its times also where only
// its limit is kept. A hold raised by a machine
// outside its scope says only that the wave is held, and since when; not
// which machine or why. The stored wave is not changed. m.mu held.
func (m *Manager) waveFor(w *Wave, sees func(*Job) bool) *Wave {
	c := *w
	c.Times = w.times()
	if sees == nil || w.Hold == nil {
		return &c
	}
	if h := m.Jobs[w.Hold.Job]; h == nil || !sees(h) {
		c.Hold = &WaveHold{At: w.Hold.At}
	}
	return &c
}

// old counts the old machine of one that is cut over (OldNow.State).
func (c *waveCounts) old(state string) {
	if state == "on" {
		c.OldOn++
	}
}

// add counts j; manual: its destination is one that a person makes the VM on; planned, plan:
// when its cutover is planned for, and where that stands (planState).
func (c *waveCounts) add(j *Job, manual bool, planned *time.Time, plan string) {
	c.Machines++
	stage := waveStage(j, manual)
	if j.FoundOff != nil && stage != "done" {
		c.LeaveOff++
	}
	if j.needsAddress() {
		c.OtherNet++
	}
	if planned != nil && stage != "done" && stage != "cutover" {
		c.Planned++
		if c.PlannedAt == nil || planned.Before(*c.PlannedAt) {
			c.PlannedAt = planned
		}
	}
	switch stage {
	case "done":
		c.Done++
	case "cutover":
		c.CuttingOver++
	case "ready":
		c.Ready++
	case "problem":
		c.Problems++
	case "copying":
		c.Copying++
	default:
		c.New++
	}
	if waveHandoverOpen(j) {
		c.Problems++
	}
	if j.Paused {
		c.Paused++
	}
	if waveStarts(j, manual) {
		c.ToStart++
	}
	switch plan {
	case "held":
		c.PlanHeld++
	case "waiting":
		c.PlanWaiting++
	case "missed":
		c.PlanMissed++
	}
}

// waveHandoverOpen: cut over, not yet in its tenant. m.mu held.
func waveHandoverOpen(j *Job) bool { return j.SCP != nil && j.SCP.State == "failed" && j.SCP.Pending }

// waveStage: where a machine of a wave is; it is in one of them. m.mu held.
func waveStage(j *Job, manual bool) string {
	switch {
	case waveHandoverOpen(j):
		return "cutover"
	case j.State == "done":
		return "done"
	case j.State == "cutover" || j.ThenCutover:
		return "cutover"
	case j.State == "synced":
		return "ready"
	case j.State == "failed" && (j.RetryAt == nil && !copyWaits(j) || j.notThrough()):
		return "problem" // somebody has to look; one that tries again within minutes is copying
	case j.State == "syncing" || j.State == "failed" || !j.Paused && waveStarted(j, manual):
		return "copying"
	}
	return "new" // also one stopped or paused in its first copy: to start, not ready
}

// waveStarts: "start the copies" of a wave is for this machine: one not
// copied yet, one with a problem, one paused. One in sync, one whose copy
// runs, waits its turn or is tried again by itself, and one cut over have
// nothing to start: a copy of them would read production again for
// nothing. m.mu held.
func waveStarts(j *Job, manual bool) bool {
	switch waveStage(j, manual) {
	case "new", "problem":
		return true
	case "ready", "copying":
		return j.Paused
	}
	return false
}

// copyWaits: a copy of a machine whose last one failed was asked for again
// and waits its turn: nothing is asked of a person now. m.mu held.
func copyWaits(j *Job) bool {
	return j.State == "failed" && j.QueuedAt != nil && !j.QueuedAt.IsZero() && j.SourceHold == nil && j.HookHold == nil &&
		!(j.Back != nil && j.FailedStep == stepGoBack)
}

// waveStarted: its copy was asked for and has not begun yet: its new VM is
// created first, in line (AutoStart), or the copy waits its turn. A wave
// whose copies were started is no longer "planned" (it stayed so until
// the first copy ran, which at 600 machines in line was a long time).
//
// The one rule for "starts by itself", shared with the machine list's
// status (machines.go): a job saved with "start" whose new VM a person
// still has to create (manual destination) waits for that person, so it
// is "to start" in both.
func waveStarted(j *Job, manual bool) bool {
	if j.autoRunning && j.AutoStart || j.QueuedAt != nil && !j.QueuedAt.IsZero() {
		return true
	}
	return j.AutoStart && !(manual && (j.State == "new" || j.State == "provisioned"))
}

// manualDest: the job's new VM is made by a person. m.mu held.
func (m *Manager) manualDest(j *Job) bool {
	d := m.Dests[j.Destination]
	return d == nil || d.Driver == "manual"
}

func waveStateOf(c waveCounts) string {
	switch {
	case c.Machines == 0 || c.New == c.Machines && c.Paused == 0:
		return "planned"
	case c.Done == c.Machines:
		return "done"
	case c.CuttingOver > 0:
		return "cutting-over"
	case c.Copying == 0 && (c.Problems > 0 || c.Paused > 0):
		return "stopped" // nothing moves by itself: a person goes on
	case c.Ready+c.Done == c.Machines:
		return "ready"
	}
	return "copying"
}

type waveView struct {
	*Wave
	State  string     `json:"state"`
	Counts waveCounts `json:"counts"`
}

// groupLate: the first machine of an application group that is still to cut
// over and not ready, and what it is; nil when there is none. m.mu held.
func (m *Manager) groupLate(js []*Job) (*Job, string) {
	for _, j := range js {
		if j.State != "done" && j.State != "synced" {
			return j, "is not in sync yet"
		}
		if m.silentReady(j) {
			return j, "has a source or a new VM that is not reporting in"
		}
	}
	return nil, ""
}

// waveWindows: the waves with a cutover window still to come, soonest
// first (for /api/summary). m.mu held.
func (m *Manager) waveWindows(a *Account) []interface{} {
	out := []interface{}{}
	var ws []*Wave
	for _, w := range m.Waves {
		if a != nil && a.Role != RoleAdmin && !listHas(a.Scope.Waves, w.Name) {
			continue
		}
		if w.WindowStart != nil && (w.WindowEnd == nil || w.WindowEnd.After(time.Now())) {
			ws = append(ws, w)
		}
	}
	sort.Slice(ws, func(a, b int) bool { return ws[a].WindowStart.Before(*ws[b].WindowStart) })
	all := m.waveCountsAll(m.waveSees(a))
	for _, w := range ws {
		c := all[w.Name]
		st := waveStateOf(c)
		x := map[string]interface{}{"name": w.Name, "window_start": w.WindowStart, "window_end": w.WindowEnd, "state": st, "machines": c.Machines, "to_plan": c.toPlan(), "planned": c.Planned}
		if c.PlannedAt != nil {
			x["planned_at"] = c.PlannedAt
		}
		out = append(out, x)
	}
	return out
}

// waveNightOver: j leaves the wave it is in (how: "was taken out of wave
// w-a", "was moved from wave w-a to wave w-b"). The cutover planned while
// it was in it is not started at that wave's time: the machine was taken
// away from that night. A person plans it again if it is still wanted.
// m.mu held.
func (m *Manager) waveNightOver(j *Job, how string) {
	if j.Wave == "" || j.CutoverPlan == nil || j.State == "done" || j.State == "cutover" {
		return
	}
	at := *j.CutoverPlan
	j.CutoverPlan, j.PlanWait = nil, ""
	j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, fmt.Sprintf("the cutover planned for %s was cancelled: the machine %s. Plan it again if it is still wanted", at.Format("2006-01-02 15:04 MST"), how), trace.F{"at": at, "wave": j.Wave})
}

// joinWave puts a job into a wave ("" takes it out): a machine is in one
// wave at most. The wave's interval, limit and source default apply to
// what the job did not choose. m.mu held.
func (m *Manager) joinWave(j *Job, name string) error {
	if name == "" {
		m.waveNightOver(j, "was taken out of wave "+j.Wave)
		m.waveTakeBack(j)
		j.Wave = ""
		return nil
	}
	w := m.Waves[name]
	if w == nil {
		return fmt.Errorf("there is no wave called %q", name)
	}
	if j.State == "done" || j.State == "cutover" {
		return errors.New("the cutover has started or is over")
	}
	if j.Wave != "" && j.Wave != name {
		// From one wave straight into another: it was moved away from that
		// night, so the cutover planned for it is not started then.
		m.waveNightOver(j, "was moved from wave "+j.Wave+" to wave "+name)
		m.waveTakeBack(j)
	}
	j.Wave = name
	m.waveGive(j, w)
	return nil
}

// dropPlansOutside cancels the planned cutovers of a wave's machines that
// lay in its window before a change (or the wave had none) and do not lie
// in the new one, and says so in each machine's record: a window that was
// moved must not leave cutovers behind that start by themselves on the old
// night. A time a person planned outside the old window on purpose stays.
// Returns how many were cancelled. m.mu held.
func (m *Manager) dropPlansOutside(old, now *Wave) int {
	in := func(w *Wave, at time.Time) bool {
		return w == nil || ((w.WindowStart == nil || !at.Before(*w.WindowStart)) && (w.WindowEnd == nil || !at.After(*w.WindowEnd)))
	}
	n := 0
	for _, j := range m.Jobs {
		if j.Wave != now.Name || j.CutoverPlan == nil || j.State == "done" || j.State == "cutover" || j.ThenCutover {
			continue
		}
		at := *j.CutoverPlan
		if !in(old, at) || in(now, at) {
			continue
		}
		j.CutoverPlan, j.PlanWait = nil, ""
		j.logStep(trace.Warn, "cutover.plan", trace.PhSkip, fmt.Sprintf("the cutover planned for %s was cancelled: the cutover window of wave %s was changed and that time is outside it now. Plan the wave's cutover again", at.Format("2006-01-02 15:04 MST"), now.Name), trace.F{"at": at, "wave": now.Name})
		n++
	}
	return n
}

// waveInWindow: the cutover window of j's wave is over. m.mu held.
func (m *Manager) waveWindowOver(j *Job, now time.Time) bool {
	w := m.Waves[j.Wave]
	return w != nil && w.WindowEnd != nil && now.After(*w.WindowEnd)
}

// ---------------------------------------------------------------------------
// HTTP: /api/waves, /api/waves/<name>, /api/waves/<name>/<action>

func (m *Manager) hWaves(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/waves"), "/")
	parts := strings.SplitN(rest, "/", 2)
	if a := acctOf(r); a != nil && a.Role != RoleAdmin && r.Method != http.MethodGet &&
		!(len(parts) == 2 && r.Method == http.MethodPost && listHas(waveActions, parts[1])) {
		// Making, changing, renaming or removing a wave is an admin's,
		// whatever the route policy let through.
		fail(w, http.StatusForbidden, fmt.Errorf("your account %s (%s) may not change waves: an admin does", a.Name, a.Role))
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		m.mu.Lock()
		out := []waveView{}
		a := acctOf(r)
		sees := m.waveSees(a)
		all := m.waveCountsAll(sees)
		for _, wv := range m.Waves {
			if a != nil && a.Role != RoleAdmin && !listHas(a.Scope.Waves, wv.Name) {
				continue
			}
			c := all[wv.Name]
			out = append(out, waveView{Wave: m.waveFor(wv, sees), State: waveStateOf(c), Counts: c})
		}
		m.mu.Unlock()
		sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
		writeJSON(w, 200, map[string]interface{}{"waves": out})
	case rest == "" && r.Method == http.MethodPost, len(parts) == 1 && r.Method == http.MethodPut:
		var in Wave
		var named map[string]json.RawMessage
		b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err == nil {
			if err = json.Unmarshal(b, &named); err == nil {
				err = json.Unmarshal(b, &in)
			}
		}
		if err != nil {
			fail(w, 400, err)
			return
		}
		_, told := named["times"]
		if len(parts) == 1 && rest != "" {
			in.Name = parts[0]
		}
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" || strings.ContainsAny(in.Name, "/?#") {
			fail(w, 400, errors.New("a wave needs a name without / ? #"))
			return
		}
		if in.WindowStart != nil && in.WindowEnd != nil && !in.WindowEnd.After(*in.WindowStart) {
			fail(w, 400, errors.New("the cutover window ends before it starts"))
			return
		}
		if in.SourceAfter != "" && in.SourceAfter != "keep" && in.SourceAfter != "disconnect" && in.SourceAfter != "shutdown" {
			fail(w, 400, errors.New("source_after: keep, disconnect or shutdown"))
			return
		}
		m.mu.Lock()
		old := m.Waves[in.Name]
		if r.Method == http.MethodPost && old != nil {
			m.mu.Unlock()
			fail(w, 409, fmt.Errorf("there is already a wave called %q", in.Name))
			return
		}
		if in.Target != nil {
			tmp := &Mappings{Defaults: map[string]*Target{"*": in.Target}}
			if err := m.validateMappings(tmp); err != nil {
				m.mu.Unlock()
				fail(w, 400, errors.New(strings.Replace(err.Error(), "the default for every site", "the wave's target", 1)))
				return
			}
		}
		t, err := m.timesOfWave(old, &in, told, reqZone(r))
		if err != nil {
			m.mu.Unlock()
			fail(w, 400, err)
			return
		}
		in.setTimes(t)
		m.speedAnew()
		in.Created = time.Now().UTC()
		in.Hold, in.HoldReleased = nil, nil // the manager's own
		if old != nil {
			in.Created, in.HoldReleased = old.Created, old.HoldReleased
			if !in.NoCheckHold {
				in.Hold = old.Hold
			}
		}
		if m.Waves == nil {
			m.Waves = map[string]*Wave{}
		}
		m.Waves[in.Name] = &in
		dropped := 0
		var applied waveApplied
		if old != nil {
			dropped = m.dropPlansOutside(old, &in)
			// Its machines that have their settings from the wave follow it.
			applied = m.waveReapply(old, &in)
		}
		m.save()
		m.mu.Unlock()
		act := "wave.create"
		if old != nil {
			act = "wave.change"
		}
		m.audit(r, act, in.Name, trace.F{"wave": in, "plans_cancelled": dropped, "applied": applied})
		// plans_cancelled: planned cutovers that fell outside a changed
		// window. applied: what the change did to the wave's machines.
		writeJSON(w, 200, struct {
			Wave
			PlansCancelled int         `json:"plans_cancelled,omitempty"`
			Applied        waveApplied `json:"applied"`
		}{in, dropped, applied})
	case len(parts) == 1 && r.Method == http.MethodGet:
		m.mu.Lock()
		wv := m.Waves[parts[0]]
		var out interface{}
		if wv != nil {
			// An account is told only of the wave's machines in its scope.
			sees := m.waveSees(acctOf(r))
			st, c := m.waveStateFor(wv.Name, sees)
			var ids []string
			var js []*Job
			for _, j := range m.Jobs {
				if j.Wave == wv.Name && (sees == nil || sees(j)) {
					ids, js = append(ids, j.ID), append(js, j)
				}
			}
			sort.Strings(ids)
			// own: machines that keep a choice of their own that differs
			// from the wave's (wavegave.go).
			w := map[string]interface{}{"wave": m.waveFor(wv, sees), "state": st, "counts": c, "jobs": ids, "own": m.waveOwn(wv, sees), "sources": m.waveSources(wv, sees),
				"split_networks": m.splitNets(wv.Name, sees)}
			m.putRight(w, js)
			if f := m.finishOf(js, time.Time{}); f != nil {
				w["finish"] = f
			}
			out = w
		}
		m.mu.Unlock()
		if out == nil {
			fail(w, 404, errors.New("no such wave"))
			return
		}
		writeJSON(w, 200, out)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		m.mu.Lock()
		if m.Waves[parts[0]] == nil {
			m.mu.Unlock()
			fail(w, 404, errors.New("no such wave"))
			return
		}
		for _, j := range m.Jobs {
			if j.Wave == parts[0] && j.State != "done" {
				m.mu.Unlock()
				fail(w, 400, errors.New("the wave still has machines that are not cut over: take them out first"))
				return
			}
		}
		delete(m.Waves, parts[0])
		m.hookWaveRemoved(parts[0])
		m.save()
		m.mu.Unlock()
		m.audit(r, "wave.remove", parts[0], nil)
		writeJSON(w, 200, map[string]bool{"ok": true})
	case len(parts) == 2 && parts[1] == "rename" && r.Method == http.MethodPost:
		var in struct {
			To string `json:"to"`
		}
		json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in)
		m.mu.Lock()
		n, err := m.renameWave(parts[0], in.To)
		if err == nil {
			m.hookWaveRenamed(parts[0], strings.TrimSpace(in.To)) // its cutover hooks follow (hooks.go)
			m.save()
		}
		m.mu.Unlock()
		if err != nil {
			code := 400
			if strings.HasPrefix(err.Error(), "there is no wave") {
				code = 404
			} else if strings.HasPrefix(err.Error(), "there is already") {
				code = 409
			}
			fail(w, code, err)
			return
		}
		to := strings.TrimSpace(in.To)
		m.audit(r, "wave.rename", parts[0], trace.F{"to": to, "machines": n})
		writeJSON(w, 200, map[string]interface{}{"name": to, "was": parts[0], "machines": n})
	case len(parts) == 2 && parts[1] == "together" && r.Method == http.MethodGet:
		m.mu.Lock()
		ok := m.Waves[parts[0]] != nil
		m.mu.Unlock()
		if !ok {
			fail(w, 404, errors.New("no such wave"))
			return
		}
		m.hTogether(w, r, parts[0], func(j *Job) string { return j.Wave })
	case len(parts) == 2 && parts[1] == "cutover-time" && r.Method == http.MethodGet:
		m.hCutoverTime(w, r, false, func() (js []*Job, wv *Wave, err error) {
			if wv = m.Waves[parts[0]]; wv == nil {
				return nil, nil, errors.New("no such wave")
			}
			// only_ready=1: of a plan for those alone that are ready now, as plan-cutover takes them.
			sees, ready := m.waveSees(acctOf(r)), r.URL.Query().Get("only_ready") == "1"
			for _, j := range m.Jobs {
				if j.Wave == wv.Name && (sees == nil || sees(j)) && (!ready || waveStage(j, m.manualDest(j)) == "ready" && !m.silentReady(j)) {
					js = append(js, j)
				}
			}
			return js, wv, nil
		})
	case len(parts) == 2 && r.Method == http.MethodPost:
		m.hWaveAction(w, r, parts[0], parts[1])
	case rest == "":
		wrongMethod(w, "GET or POST")
	case len(parts) == 1:
		wrongMethod(w, "GET, PUT or DELETE")
	case parts[1] == "together" || parts[1] == "cutover-time":
		wrongMethod(w, "GET")
	case parts[1] == "rename" || listHas(waveActions, parts[1]):
		wrongMethod(w, "POST")
	default:
		noSuchCall(w, r, "a wave's actions are rename, "+andList(waveActions))
	}
}

// waveActions: the actions hWaveAction takes (rename is hWaves' own).
var waveActions = []string{"add", "remove", "start-copies", "plan-cutover", "pause", "resume", "release-hold"}

// hWaveAction: add, remove (machines), start-copies, plan-cutover, pause,
// resume.
func (m *Manager) hWaveAction(w http.ResponseWriter, r *http.Request, name, action string) {
	var in struct {
		IDs []string   `json:"ids"`
		At  *time.Time `json:"at"`
		// plan-cutover: only the machines that are ready now, as the wave
		// counts them; the others are left as they are.
		OnlyReady bool `json:"only_ready"`
		// plan-cutover: take the planned cutovers back instead.
		Cancel bool `json:"cancel"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in)
	m.mu.Lock()
	wv := m.Waves[name]
	if wv == nil {
		m.mu.Unlock()
		fail(w, 404, errors.New("no such wave"))
		return
	}
	if !listHas(waveActions, action) {
		// Refused also when the wave has no machine to act on.
		m.mu.Unlock()
		noSuchCall(w, r, "a wave's actions are rename, "+andList(waveActions))
		return
	}
	acct := acctOf(r)
	sees := func(j *Job) bool { return j != nil && m.seesJob(acct, j) }
	if action == "release-hold" {
		// A person lets the wave's planned cutovers go on although one of
		// its machines needs a look after its cutover (goback.go). An
		// account with a scope does so only when it sees the machine that
		// holds the wave, every other one that would hold it, and every
		// machine whose cutover the release lets go on; otherwise an admin
		// releases it.
		if acct != nil && acct.Role != RoleAdmin {
			out := wv.Hold != nil && !sees(m.Jobs[wv.Hold.Job])
			for _, j := range m.Jobs {
				if out {
					break
				}
				out = j.Wave == name && (j.State != "done" || j.holdsWave(wv.HoldReleased) != nil) && !sees(j)
			}
			if out {
				m.mu.Unlock()
				fail(w, http.StatusForbidden, fmt.Errorf("wave %s has machines outside the scope of your account %s: an admin releases its hold", name, acct.Name))
				return
			}
		}
		err := m.waveRelease(wv, whoOf(r))
		m.save()
		m.mu.Unlock()
		if err != nil {
			fail(w, 409, err)
			return
		}
		m.audit(r, "wave.release-hold", name, nil)
		writeJSON(w, 200, map[string]interface{}{"ok": true})
		return
	}
	// An account with a scope acts only on machines it sees: one named
	// outside its scope is refused as if it did not exist, and the wave's
	// own machines outside its scope are left alone (as /api/machines/act).
	var ids []string
	if action == "add" || action == "remove" {
		ids = in.IDs
	} else {
		for _, j := range m.Jobs {
			if j.Wave != name || !sees(j) {
				continue
			}
			// A machine the action has nothing to do for is left out: it is
			// neither done nor refused, as the console's question counts.
			manual := m.manualDest(j)
			switch stage := waveStage(j, manual); action {
			case "start-copies":
				if !waveStarts(j, manual) {
					continue
				}
			case "plan-cutover":
				if stage == "done" || stage == "cutover" || in.OnlyReady && (stage != "ready" || m.silentReady(j)) || in.Cancel && m.plannedAt(j) == nil {
					continue
				}
			}
			ids = append(ids, j.ID)
		}
	}
	sort.Strings(ids)
	var at time.Time
	if action == "plan-cutover" && !in.Cancel {
		switch {
		case in.At != nil:
			at = *in.At
		case wv.WindowStart != nil:
			at = *wv.WindowStart
		default:
			m.mu.Unlock()
			fail(w, 400, errors.New("the wave has no cutover window: give one, or a time (at)"))
			return
		}
		if wv.WindowEnd != nil && at.After(*wv.WindowEnd) {
			m.mu.Unlock()
			fail(w, 400, errors.New("that time is after the wave's cutover window"))
			return
		}
	}
	m.mu.Unlock()
	type refusal struct {
		ID     string `json:"id"`
		Reason string `json:"reason"`
	}
	done, refused := []string{}, []refusal{}
	for _, id := range ids {
		var err error
		switch action {
		case "add", "remove":
			m.mu.Lock()
			j := m.Jobs[id]
			switch {
			case !sees(j):
				err = errors.New("no such job")
			case action == "remove" && j.Wave != name:
				err = errors.New("not in this wave")
			case action == "remove":
				err = m.joinWave(j, "")
			case j.Wave != "" && j.Wave != name:
				err = fmt.Errorf("already in wave %s: a machine is in one wave at most (take it out there first)", j.Wave)
			default:
				err = m.joinWave(j, name)
			}
			if err == nil {
				m.save()
			}
			m.mu.Unlock()
		case "start-copies":
			err = m.Action(id, "start", "")
		case "plan-cutover":
			m.mu.Lock()
			// A machine of an application group is not planned alone: its
			// group's cutover is planned for that time (once), when all of
			// the group's machines that are still to cut over are in this
			// wave (appgroup.go). Only by an account that sees every
			// machine of the group, as the group's own plan.
			grouped := false
			if j := m.Jobs[id]; j != nil && j.AppGroup != "" && m.AppGroups[j.AppGroup] != nil {
				grouped = true
				g := m.AppGroups[j.AppGroup]
				js := m.groupJobs(g.Name)
				if !m.groupSees(acct, g, js) {
					err = fmt.Errorf("it is in application group %s, which has machines outside your scope: an admin plans that group's cutover", g.Name)
				} else if in.Cancel {
					err = m.waveUnplansGroup(name, g)
					grouped = j.CutoverPlan == nil // a plan of its own is taken back below
				} else if late, why := m.groupLate(js); in.OnlyReady && late != nil {
					err = fmt.Errorf("it is in application group %s, whose machines cut over together, and %s %s: plan the whole wave, or the group on its page", g.Name, late.Name, why)
				} else if err = m.wavePlansGroup(name, g, at); err == nil {
					g.CutoverBy = whoOf(r) + " (planned)"
				}
			}
			m.mu.Unlock()
			if grouped || err != nil {
				break
			}
			when := at.Format(time.RFC3339)
			if in.Cancel {
				when = "off"
			}
			if err = m.Action(id, "cutover-at", when); err == nil {
				m.noteCutoverBy(id, "cutover-at", when, whoOf(r)) // for the hand-off record
			}
		case "pause", "resume":
			err = m.Action(id, action, "")
		default:
			noSuchCall(w, r, "a wave's actions are rename, "+andList(waveActions)) // not reached: checked above
			return
		}
		if err != nil {
			refused = append(refused, refusal{id, err.Error()})
		} else {
			done = append(done, id)
		}
	}
	m.audit(r, auditOnMembers("wave", action), name, trace.F{"done": done, "refused": len(refused)})
	out := map[string]interface{}{"action": action, "wave": name, "done": done, "refused": refused}
	if action == "plan-cutover" && !in.Cancel {
		// Machines whose record is not proven compare everything first
		// (trust.go): when those compares start, and which cannot end
		// before the window opens (they start at once and the cutover
		// waits for them, or runs without the compare if one fails).
		out["compares"] = m.planCompares(done)
		// And those that wait for the machine that stands in for them (pairs.go).
		out["pairs"] = m.planPairsOf(done)
	}
	writeJSON(w, 200, out)
}
