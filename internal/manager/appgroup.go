package manager

// Application groups (docs/api-reference.md, "Application groups"): the machines of
// one business service (a database, its application servers, its web
// servers) that are cut over together, in an order, or not at all.
//
// A group has a name and its machines; each machine has a tier, its place
// in the start order (1 starts first). A machine is in one group at most.
// A group is not a wave: a wave says when machines copy and in which window
// they cut over, a group says which machines must change sides together.
// The machines of a group may be in a wave, or in none.
//
// Called "application group" everywhere (app_group in JSON): "group"
// already means the status group of the machine list and the VM group of
// an SCP target.
//
// The cutover of a group is in appgroupcut.go.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// AppGroup is one application group.
type AppGroup struct {
	Name string `json:"name"`
	Note string `json:"note"`
	// Account: the named account that made it ("" = an admin). It sees the
	// group while it is empty.
	Account string `json:"account,omitempty"`
	// TierWaitSec: how long a tier is given to come up where nothing can
	// say that a system has started (0: groupTierWait). HoldAfterMin: how
	// long machines that are ready wait for the rest of the group before
	// the cutover is held for a person (0: groupHoldAfter).
	TierWaitSec  int `json:"tier_wait_seconds"`
	HoldAfterMin int `json:"hold_after_minutes"`
	// Plan: a time chosen for the group's cutover; PlanWait why it could
	// not start yet; PlanMissed a planned cutover that was not started.
	Plan       *time.Time `json:"cutover_plan"`
	PlanWait   string     `json:"plan_wait"`
	PlanMissed *PlanMiss  `json:"plan_missed"`
	// PlanBy: who ordered it, where it is a cutover for now that waits, or the next
	// part of one (GroupCut.Later); PlanUntil: until when that may start by itself;
	// PlanWaitFor: the machine that it waits for, where PlanWait is about one (pairs.go).
	PlanBy      string     `json:"plan_by,omitempty"`
	PlanUntil   *time.Time `json:"plan_until,omitempty"`
	PlanWaitFor *PairWait  `json:"plan_wait_for,omitempty"`
	// CutoverBy: who ordered the group's cutover or set its time, in the words of its
	// machines' records (Job.CutoverBy).
	CutoverBy string `json:"cutover_by,omitempty"`
	// Cut: the group's cutover that runs, or the last one (appgroupcut.go).
	Cut     *GroupCut `json:"cutover,omitempty"`
	Created time.Time `json:"created"`
}

// planFor gives the cutover of g another time, or none.
func (g *AppGroup) planFor(at *time.Time) {
	g.Plan, g.PlanWait, g.PlanBy, g.PlanUntil, g.PlanWaitFor = at, "", "", nil, nil
}

// groupCutoverBy: the cutover of g has begun, and who ordered it, or set its time, is noted
// for its machines and for its next part. m.mu held.
func (m *Manager) groupCutoverBy(g *AppGroup, who string) {
	g.CutoverBy = who
	for id := range g.Cut.Members {
		m.Jobs[id].CutoverBy = who
	}
}

// appGroupMaxTier: more tiers than this is a typing mistake, not a service.
const appGroupMaxTier = 20

var appGroupName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// splitGroupArg reads "<group>" or "<group>:<tier>" (the argument of the
// job action set-app-group); "" is "no group".
func splitGroupArg(arg string) (name string, tier int, err error) {
	name = strings.TrimSpace(arg)
	if i := strings.LastIndex(name, ":"); i >= 0 {
		t, e := strconv.Atoi(strings.TrimSpace(name[i+1:]))
		if e != nil {
			return "", 0, errors.New(`give the application group as "name" or "name:tier", the tier a number from 1`)
		}
		name, tier = strings.TrimSpace(name[:i]), t
	}
	return name, tier, nil
}

// tierOf: a machine's place in its group's start order (1 when none said).
func tierOf(j *Job) int {
	if j.AppTier < 1 {
		return 1
	}
	return j.AppTier
}

// AssignAppGroup puts a machine into an application group with a tier,
// making the group when there is none by that name (the list import and
// the batch add call it); tier 0 keeps the machine's tier, or 1. An empty
// name takes the machine out of its group.
func (m *Manager) AssignAppGroup(jobID, group string, tier int) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[jobID]
	if j == nil {
		return errNoSuchJob
	}
	if err := m.assignAppGroup(j, group, tier, true); err != nil {
		return err
	}
	m.save()
	return nil
}

// planGroup puts a machine into the application group that the list it
// was planned from names for it (JobPlan.Group; JobPlan.Order is its tier,
// 1 first). A list never takes a machine out of a group, and a group it
// cannot join (a name that is not a group's name, an order that is not a
// tier, a group that is cutting over) does not refuse the machine: the
// reason is one line in its record and the returned note. a: the account
// whose list it is (nil: an admin); it joins only a group it may use
// (groupMayJoin). m.mu held.
func (m *Manager) planGroup(j *Job, a *Account) string {
	if j.Plan == nil {
		return ""
	}
	name, tier := strings.TrimSpace(j.Plan.Group), j.Plan.Order
	if name == "" {
		return ""
	}
	orderNote := ""
	if tier < 0 || tier > appGroupMaxTier {
		orderNote = fmt.Sprintf(" (the list's order %d is not a tier from 1 to %d: its tier was left as it is)", tier, appGroupMaxTier)
		tier = 0
	}
	if j.AppGroup == name && (tier == 0 || tier == j.AppTier) {
		return ""
	}
	err := m.groupMayJoin(a, name)
	if err == nil {
		err = m.assignAppGroup(j, name, tier, true)
	}
	if err != nil {
		note := fmt.Sprintf("not put into application group %q as the list says: %v", name, err)
		j.logStep(trace.Warn, "job.option", trace.PhFail, note, trace.F{"app_group": name, "list": j.Plan.List})
		return note
	}
	j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("its application group %s (tier %d) is what the imported list says%s", j.AppGroup, j.AppTier, orderNote),
		trace.F{"app_group": j.AppGroup, "app_tier": j.AppTier, "list": j.Plan.List})
	return strings.TrimSpace(orderNote)
}

// assignAppGroup: see AssignAppGroup. create: make the group when it does
// not exist (otherwise that is refused). m.mu held.
func (m *Manager) assignAppGroup(j *Job, name string, tier int, create bool) error {
	name = strings.TrimSpace(name)
	if tier < 0 || tier > appGroupMaxTier {
		return fmt.Errorf("a tier is a number from 1 to %d (1 starts first)", appGroupMaxTier)
	}
	if old := m.AppGroups[j.AppGroup]; old != nil && old.Cut.active() && old.Cut.Members[j.ID] != nil {
		return fmt.Errorf("application group %s %s: its machines stay as they are until that is over", old.Name, old.Cut.busyWith())
	}
	if name == "" {
		if j.AppGroup != "" {
			j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("taken out of application group %s: it is cut over on its own from here on", j.AppGroup), trace.F{"app_group": "", "was": j.AppGroup})
		}
		j.AppGroup, j.AppTier = "", 0
		return nil
	}
	g := m.AppGroups[name]
	if g == nil {
		if !create {
			return fmt.Errorf("there is no application group called %q", name)
		}
		if !appGroupName.MatchString(name) {
			return errors.New("an application group needs a name of letters, digits, . _ - (at most 64, no spaces)")
		}
		g = &AppGroup{Name: name, Account: j.Account, Created: time.Now().UTC()}
		if m.AppGroups == nil {
			m.AppGroups = map[string]*AppGroup{}
		}
		m.AppGroups[name] = g
	}
	if g.Cut.active() {
		return fmt.Errorf("application group %s %s: nothing is added to it until that is over", g.Name, g.Cut.busyWith())
	}
	if j.State == "done" && j.AppGroup != name {
		return errors.New("this machine is cut over already: a group orders cutovers that are still to come")
	}
	if j.State == "cutover" {
		return errors.New("this machine is cutting over: put it into a group before or after")
	}
	if j.AppGroup != "" && j.AppGroup != name {
		return fmt.Errorf("already in application group %s: a machine is in one group at most (take it out there first)", j.AppGroup)
	}
	was, wasTier := j.AppGroup, j.AppTier
	if tier == 0 {
		tier = tierOf(j)
	}
	j.AppGroup, j.AppTier = name, tier
	if was != name || wasTier != tier {
		j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("in application group %s, tier %d: the group's cutover starts it in that place of its order", name, tier), trace.F{"app_group": name, "tier": tier})
	}
	return nil
}

// appGroupCheck: may a machine be put into this group now (the group need
// not exist yet)? Asked before a job or a batch is made. m.mu held.
func (m *Manager) appGroupCheck(name string, tier int) error {
	if !appGroupName.MatchString(name) {
		return errors.New("an application group needs a name of letters, digits, . _ - (at most 64, no spaces)")
	}
	if tier < 0 || tier > appGroupMaxTier {
		return fmt.Errorf("a tier is a number from 1 to %d (1 starts first)", appGroupMaxTier)
	}
	if g := m.AppGroups[name]; g != nil && g.Cut.active() {
		return fmt.Errorf("application group %s %s: nothing is added to it until that is over", name, g.Cut.busyWith())
	}
	return nil
}

// groupJobs: the machines of a group, by tier and then name. One walk over
// the jobs: for a request or the start of a cutover, never for a tick.
// m.mu held.
func (m *Manager) groupJobs(name string) []*Job {
	var out []*Job
	for _, j := range m.Jobs {
		if j.AppGroup == name {
			out = append(out, j)
		}
	}
	sortGroupJobs(out)
	return out
}

func sortGroupJobs(js []*Job) {
	sort.Slice(js, func(a, b int) bool {
		if ta, tb := tierOf(js[a]), tierOf(js[b]); ta != tb {
			return ta < tb
		}
		if js[a].Name != js[b].Name {
			return js[a].Name < js[b].Name
		}
		return js[a].ID < js[b].ID
	})
}

// groupJobsAll: the machines of every group in one walk. m.mu held.
func (m *Manager) groupJobsAll() map[string][]*Job {
	out := map[string][]*Job{}
	for _, j := range m.Jobs {
		if j.AppGroup != "" {
			out[j.AppGroup] = append(out[j.AppGroup], j)
		}
	}
	return out
}

// groupSees: may this account see (and, as an operator, act on) the group?
// An admin: yes. Otherwise every machine of the group must be in the
// account's scope; an empty group is seen by the account that made it.
// m.mu held.
func (m *Manager) groupSees(a *Account, g *AppGroup, js []*Job) bool {
	if a == nil || a.Role == RoleAdmin {
		return true
	}
	if len(js) == 0 {
		return g.Account == a.Name
	}
	for _, j := range js {
		if !m.seesJob(a, j) {
			return false
		}
	}
	return true
}

// groupArgAllowed: may this account put machines into the group an action
// names ("<group>" or "<group>:<tier>")? Only into a group it sees: one
// whose machines are all in its scope, or an empty one it made.
func (m *Manager) groupArgAllowed(a *Account, arg string) error {
	if a == nil || a.Role == RoleAdmin {
		return nil
	}
	name, _, err := splitGroupArg(arg)
	if err != nil || name == "" {
		return nil // the action itself says what is wrong; "" takes out
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if g := m.AppGroups[name]; g == nil || !m.groupSees(a, g, m.groupJobs(name)) {
		return fmt.Errorf("your account %s may not use application group %s", a.Name, name)
	}
	return nil
}

// groupMayJoin: may a machine of this account be put into the group called
// name, where the group is not named by the account in a request of its
// own (an imported list, a mapping rule)? An admin: any group. Otherwise a
// group it sees, or one that does not exist yet (it is made as the
// account's own). A group with machines outside the account's scope would
// be hidden from its own operator by one more machine. m.mu held.
func (m *Manager) groupMayJoin(a *Account, name string) error {
	if a == nil || a.Role == RoleAdmin {
		return nil
	}
	if g := m.AppGroups[strings.TrimSpace(name)]; g != nil && !m.groupSees(a, g, m.groupJobs(g.Name)) {
		return fmt.Errorf("your account %s may not use application group %s", a.Name, g.Name)
	}
	return nil
}

// wavePlansGroup: a wave's "plan the cutover" reached a machine of an
// application group: the group's cutover is planned for that time, when
// all of its machines that are still to cut over are in that wave.
// m.mu held.
func (m *Manager) wavePlansGroup(wave string, g *AppGroup, at time.Time) error {
	if g.Plan != nil && g.Plan.Equal(at) {
		return nil // planned a moment ago, by another machine of the group
	}
	if g.Cut.active() {
		return fmt.Errorf("its application group %s %s", g.Name, g.Cut.busyWith())
	}
	if !at.After(time.Now()) {
		return errors.New("that time is in the past")
	}
	js := m.groupJobs(g.Name)
	for _, j := range js {
		if j.State != "done" && j.Wave != wave {
			return fmt.Errorf("it is in application group %s, and %s of that group is not in this wave: plan the group's cutover on the group's page", g.Name, j.Name)
		}
	}
	for _, j := range js {
		if j.State == "done" {
			continue
		}
		// As a machine's own plan: refused now, while a person is there to
		// choose, and not at night, when the group would not be started.
		if why := m.cutoverHold(j); why != "" {
			return fmt.Errorf("it is in application group %s, whose machines cut over together, and %s waits for a person: %s", g.Name, j.Name, firstSentence(why, 300))
		}
	}
	p := at
	g.planFor(&p)
	m.groupMissedOver(g)
	m.groupSaid(js)
	m.groupDropOwnPlans(g, js, "the cutover of its application group "+g.Name+" was planned with wave "+wave)
	for _, j := range js {
		if j.State != "done" {
			j.logStep(trace.Info, "cutover.plan", trace.PhOK, fmt.Sprintf("cutover planned for %s with its application group %s (by wave %s): the group cuts over together then, if every machine of it is ready. If it cannot start within %s of that time, it is not started",
				at.Format("2006-01-02 15:04 MST"), g.Name, wave, cutoverPlanGrace), trace.F{"at": at, "app_group": g.Name, "wave": wave})
		}
	}
	m.save()
	return nil
}

// waveUnplansGroup takes back the cutover planned for g, when every machine
// of it that is still to cut over is in the wave. m.mu held.
func (m *Manager) waveUnplansGroup(wave string, g *AppGroup) error {
	if g.Plan == nil {
		return nil // taken back a moment ago, with another machine of the group
	}
	js := m.groupJobs(g.Name)
	for _, j := range js {
		if j.State != "done" && j.Wave != wave {
			return fmt.Errorf("it is in application group %s, and %s of that group is not in this wave: take the planned cutover back on the group's page", g.Name, j.Name)
		}
	}
	g.planFor(nil)
	for _, j := range js {
		if j.State != "done" {
			j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "the cutover planned with its application group "+g.Name+" was cancelled with wave "+wave, nil)
		}
	}
	m.save()
	return nil
}

// plannedWithItsGroup: a time given to many machines at once does not plan
// a machine of an application group alone, as a wave's plan does not: it
// would cut over before its group, out of the group's order. On its own
// page a person can still plan one machine alone, where the group is named.
func (m *Manager) plannedWithItsGroup(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || j.State == "done" || m.AppGroups[j.AppGroup] == nil {
		return nil
	}
	return fmt.Errorf("it is in application group %s, whose machines cut over together: plan the group's cutover on the group's page (or this machine alone on its own page)", j.AppGroup)
}

// groupHeld is an application group whose cutover waits for a person, as
// the summary (the Today page) names it.
type groupHeld struct {
	Name    string    `json:"name"`
	Since   time.Time `json:"since"`
	Why     string    `json:"why"`
	Machine string    `json:"machine"`
	Text    string    `json:"text"`
}

// groupsHeldMax: how many held groups the summary names (the rest is on
// the list of groups).
const groupsHeldMax = 20

// groupsHeld: the groups this account sees whose cutover is held. The only
// thing about groups that the summary carries. m.mu held.
func (m *Manager) groupsHeld(a *Account) []groupHeld {
	out := []groupHeld{}
	var all map[string][]*Job
	for _, g := range m.AppGroups {
		if !g.Cut.active() || g.Cut.Hold == nil {
			continue
		}
		if a != nil && a.Role != RoleAdmin {
			if all == nil {
				all = m.groupJobsAll()
			}
			if !m.groupSees(a, g, all[g.Name]) {
				continue
			}
		}
		h := g.Cut.Hold
		out = append(out, groupHeld{Name: g.Name, Since: h.At, Why: h.Why, Machine: h.Name, Text: truncRunes(h.Text, 300)})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Since.Equal(out[j].Since) {
			return out[i].Since.Before(out[j].Since)
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > groupsHeldMax {
		out = out[:groupsHeldMax]
	}
	return out
}

// groupCounts: where a group's machines are.
type groupCounts struct {
	Machines int `json:"machines"`
	Tiers    int `json:"tiers"`
	Ready    int `json:"ready"` // copied, with a good last copy: can cut over
	Copying  int `json:"copying"`
	Done     int `json:"done"`
	Problems int `json:"problems"`
	// WentBack: of the problems, the machines a person went back from
	// after their cutover, and that are not cut over again.
	WentBack int `json:"went_back"`
}

func groupCountsOf(js []*Job) groupCounts {
	var c groupCounts
	for _, j := range js {
		c.Machines++
		if t := tierOf(j); t > c.Tiers {
			c.Tiers = t
		}
		switch j.State {
		case "done":
			c.Done++
		case "synced":
			c.Ready++
		case "failed":
			c.Problems++
			if j.Back != nil && j.FailedStep == stepGoBack {
				c.WentBack++
			}
		default:
			c.Copying++
		}
	}
	return c
}

// groupStateOf: empty | copying | ready | cutting-over | held | going-back | done |
// partly-done (some of its machines are cut over, the others not) |
// stopped (machines failed, and none copies) |
// went-back (a person went back from the cutover of some of its machines,
// and none of them copies now).
func groupStateOf(g *AppGroup, c groupCounts) string {
	switch {
	case g.Cut.active() && g.Cut.Hold != nil:
		return "held"
	case g.Cut.active() && g.Cut.Phase == "going-back":
		return "going-back"
	case g.Cut.active():
		return "cutting-over"
	case c.Machines == 0:
		return "empty"
	case c.WentBack > 0 && c.Copying == 0:
		return "went-back"
	case c.Done == c.Machines:
		return "done"
	case c.Ready+c.Done == c.Machines && c.Done == 0:
		return "ready"
	case c.Ready+c.Done == c.Machines:
		return "partly-done"
	case c.Copying == 0 && c.Problems > 0:
		return "stopped" // the rest failed: nothing goes on by itself
	}
	return "copying"
}

type groupView struct {
	*AppGroup
	State  string      `json:"state"`
	Counts groupCounts `json:"counts"`
	// Cutover: the running or last cutover, in counts (each machine's part
	// is in the members of GET /api/app-groups/{name}).
	Cutover *groupCutView `json:"cutover"`
}

// groupMemberView: one machine of a group, for the group's page.
type groupMemberView struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Tier  int    `json:"tier"`
	State string `json:"state"`
	// WentBack: its state is "failed" because a person went back from its cutover.
	WentBack bool `json:"went_back,omitempty"`
	// Status: where it stands in the group's cutover that runs or ran
	// last ("" when it has no part in one): see memberStatus.
	Status string `json:"status"`
	Note   string `json:"note"`
	// Started, Up: when its new VM was started by the group's cutover and
	// when it counted as up; UpHow: what that was decided from; Skipped: a
	// person chose not to wait for it.
	Started *time.Time `json:"started,omitempty"`
	Up      *time.Time `json:"up,omitempty"`
	UpHow   string     `json:"up_how"`
	Skipped bool       `json:"skipped"`
	// SourceAfter: what is done to its source (keep, disconnect,
	// shutdown); SourceFirst: that is done before its final copy.
	SourceAfter string `json:"source_after"`
	SourceFirst bool   `json:"source_first"`
	Wave        string `json:"wave"`
	Detail      string `json:"detail,omitempty"`
	// PauseHold: for a Linux machine with the agent on its own system,
	// whether its writes are kept paused until it is off the network, and
	// who decided (pausehold.go); nil elsewhere.
	PauseHold *PauseHoldView `json:"pause_hold,omitempty"`
	// WritesPaused: since when its writes are paused, while they are.
	WritesPaused *time.Time `json:"writes_paused_since,omitempty"`
	// Moment, MomentHow: when its final copy's view of the source was
	// taken in the group's cutover, and how (moments.go).
	Moment    *time.Time `json:"moment,omitempty"`
	MomentHow string     `json:"moment_how,omitempty"`
}

// groupPartsView: a cutover of the group ordered now is made in parts, because machines
// of it stand in for each other (pairs.go).
type groupPartsView struct {
	First  []string `json:"first"`
	Later  []string `json:"later"`
	AtOnce bool     `json:"at_once"` // a person switched that off: it is made in one
}

// groupDetail is GET /api/app-groups/{name}. m.mu held.
func (m *Manager) groupDetail(g *AppGroup, js []*Job) map[string]interface{} {
	defer m.pairsForPage()()
	c := groupCountsOf(js)
	members := make([]groupMemberView, 0, len(js))
	sources := map[string]int{"keep": 0, "disconnect": 0, "shutdown": 0}
	for _, j := range js {
		src := m.Nodes[j.SourceNode]
		v := groupMemberView{ID: j.ID, Name: j.Name, Tier: tierOf(j), State: j.State, WentBack: wentBackNow(j), SourceAfter: j.after(), SourceFirst: shutdownFirst(j, src) || disconnectFirst(j, src),
			Wave: j.Wave, Detail: truncRunes(j.Detail, 300), WritesPaused: j.WritesPaused}
		if pauseHoldMachine(src) {
			v.PauseHold = pauseHoldViewOf(j, src)
		}
		if g.Cut != nil {
			if mem := g.Cut.member(j.ID); mem != nil {
				v.Status, v.Note = memberStatus(g.Cut, mem, j), mem.Out+m.memberWaits(g.Cut, mem, j)
				if mem.Err != "" {
					v.Note = mem.Err
				}
				v.Started, v.Up, v.UpHow, v.Skipped = mem.Started, mem.Up, mem.UpHow, mem.Skip
				v.Moment, v.MomentHow = mem.Moment, mem.MomentHow
			}
		}
		if j.State != "done" {
			m.countSource(sources, j)
		}
		members = append(members, v)
	}
	// The group without the record of its cutover (the view below has
	// what a page needs of it).
	cp := *g
	cp.Cut = nil
	out := map[string]interface{}{"group": &cp, "state": groupStateOf(g, c), "counts": c, "members": members, "sources": sources,
		"not_ready": []groupRefusal{}, "cutover": nil, "go_back": m.groupWayBack(g, js), "bring_back": m.groupBringBack(js)}
	m.putRight(out, js)
	if !g.Cut.active() {
		// What a cutover chosen now would be refused for, machine by
		// machine (empty: it can start, or one runs).
		if nr := m.groupNotReady(g, js); nr != nil {
			out["not_ready"] = nr
		}
		if first, later := m.groupParts(js, true); len(later) > 0 {
			_, waits := m.groupParts(js, false)
			out["parts"] = groupPartsView{First: jobNames(first), Later: jobNames(later), AtOnce: len(waits) == 0}
		}
	}
	if g.Cut != nil {
		out["cutover"] = m.groupCutOf(g)
	}
	if f := m.finishOf(js, time.Time{}); f != nil {
		out["finish"] = f
	}
	return out
}

// renameAppGroup gives a group another name; its machines follow. m.mu held.
func (m *Manager) renameAppGroup(old, to string) (int, error) {
	to = strings.TrimSpace(to)
	g := m.AppGroups[old]
	switch {
	case g == nil:
		return 0, fmt.Errorf("there is no application group called %q", old)
	case !appGroupName.MatchString(to):
		return 0, errors.New("an application group needs a name of letters, digits, . _ - (at most 64, no spaces)")
	case to == old:
		return 0, nil
	case m.AppGroups[to] != nil:
		return 0, existsErr{fmt.Errorf("there is already an application group called %q", to)}
	case g.Cut.active():
		return 0, fmt.Errorf("application group %s %s: rename it when that is over", old, g.Cut.busyWith())
	}
	delete(m.AppGroups, old)
	g.Name = to
	m.AppGroups[to] = g
	n := 0
	for _, j := range m.Jobs {
		if j.AppGroup == old {
			j.AppGroup = to
			j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("its application group %s is called %s now", old, to), trace.F{"app_group": to, "was": old})
			n++
		}
	}
	return n, nil
}

// ---------------------------------------------------------------------------
// HTTP: /api/app-groups, /api/app-groups/<name>, /api/app-groups/<name>/<action>

type groupRefusal struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

func (m *Manager) hAppGroups(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/app-groups"), "/")
	parts := strings.SplitN(rest, "/", 2)
	a := acctOf(r)
	readOnly := a != nil && a.Role != RoleAdmin && a.Role != RoleOperator
	if r.Method != http.MethodGet && readOnly {
		fail(w, 403, fmt.Errorf("your account %s (%s) may look only", a.Name, a.Role))
		return
	}
	switch {
	case rest == "" && r.Method == http.MethodGet:
		m.mu.Lock()
		all := m.groupJobsAll()
		out := []groupView{}
		for _, g := range m.AppGroups {
			js := all[g.Name]
			if !m.groupSees(a, g, js) {
				continue
			}
			c := groupCountsOf(js)
			v := groupView{AppGroup: g, State: groupStateOf(g, c), Counts: c}
			if g.Cut != nil {
				v.Cutover = m.groupCutOf(g)
			}
			cp := *g
			v.AppGroup = &cp // read after the lock is released
			out = append(out, v)
		}
		m.mu.Unlock()
		sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
		rows := make([]map[string]interface{}, 0, len(out))
		for _, v := range out {
			rows = append(rows, map[string]interface{}{"name": v.Name, "note": v.Note, "account": v.Account, "tier_wait_seconds": v.TierWaitSec, "hold_after_minutes": v.HoldAfterMin,
				"cutover_plan": v.Plan, "plan_wait": v.PlanWait, "plan_by": v.PlanBy, "cutover_by": v.CutoverBy, "plan_until": v.PlanUntil, "plan_missed": v.PlanMissed, "created": v.Created, "state": v.State, "counts": v.Counts, "cutover": v.Cutover})
		}
		writeJSON(w, 200, map[string]interface{}{"groups": rows})
	case rest == "" && r.Method == http.MethodPost, len(parts) == 1 && r.Method == http.MethodPut:
		var in AppGroup
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&in); err != nil {
			fail(w, 400, err)
			return
		}
		if len(parts) == 1 && rest != "" {
			in.Name = parts[0]
		}
		in.Name = strings.TrimSpace(in.Name)
		if !appGroupName.MatchString(in.Name) {
			fail(w, 400, errors.New("an application group needs a name of letters, digits, . _ - (at most 64, no spaces)"))
			return
		}
		if in.TierWaitSec < 0 || in.TierWaitSec > 3600 || in.HoldAfterMin < 0 || in.HoldAfterMin > 24*60 {
			fail(w, 400, errors.New("tier_wait_seconds: 0 to 3600; hold_after_minutes: 0 to 1440 (0 is the usual value)"))
			return
		}
		m.mu.Lock()
		old := m.AppGroups[in.Name]
		switch {
		case r.Method == http.MethodPost && old != nil:
			m.mu.Unlock()
			fail(w, 409, fmt.Errorf("there is already an application group called %q", in.Name))
			return
		case r.Method == http.MethodPut && old == nil:
			m.mu.Unlock()
			fail(w, 404, errors.New("no such application group"))
			return
		case old != nil && !m.groupSees(a, old, m.groupJobs(old.Name)):
			m.mu.Unlock()
			fail(w, 404, errors.New("no such application group"))
			return
		}
		g := old
		if g == nil {
			g = &AppGroup{Name: in.Name, Account: accountName(a), Created: time.Now().UTC()}
			if m.AppGroups == nil {
				m.AppGroups = map[string]*AppGroup{}
			}
			m.AppGroups[g.Name] = g
		}
		g.Note, g.TierWaitSec, g.HoldAfterMin = strings.TrimSpace(in.Note), in.TierWaitSec, in.HoldAfterMin
		m.save()
		out := *g
		out.Cut = nil // the record of its cutover is in GET /api/app-groups/{name}
		m.mu.Unlock()
		act := "app-group.create"
		if old != nil {
			act = "app-group.change"
		}
		m.audit(r, act, in.Name, trace.F{"note": out.Note, "tier_wait_seconds": out.TierWaitSec, "hold_after_minutes": out.HoldAfterMin})
		writeJSON(w, 200, out)
	case len(parts) == 1 && r.Method == http.MethodGet:
		m.mu.Lock()
		g := m.AppGroups[parts[0]]
		var out interface{}
		if g != nil {
			if js := m.groupJobs(g.Name); m.groupSees(a, g, js) {
				out = m.groupDetail(g, js)
			}
		}
		m.mu.Unlock()
		if out == nil {
			fail(w, 404, errors.New("no such application group"))
			return
		}
		writeJSON(w, 200, out)
	case len(parts) == 1 && r.Method == http.MethodDelete:
		m.mu.Lock()
		g := m.AppGroups[parts[0]]
		js := []*Job(nil)
		if g != nil {
			js = m.groupJobs(g.Name)
		}
		switch {
		case g == nil || !m.groupSees(a, g, js):
			m.mu.Unlock()
			fail(w, 404, errors.New("no such application group"))
			return
		case g.Cut.active():
			m.mu.Unlock()
			fail(w, 400, errors.New("the group "+g.Cut.busyWith()+": remove it when that is over"))
			return
		}
		for _, j := range js {
			j.AppGroup, j.AppTier = "", 0
			j.logStep(trace.Info, "job.option", trace.PhOK, fmt.Sprintf("application group %s was removed: this machine is cut over on its own from here on", g.Name), trace.F{"app_group": "", "was": g.Name})
		}
		delete(m.AppGroups, g.Name)
		m.save()
		m.mu.Unlock()
		m.audit(r, "app-group.remove", parts[0], trace.F{"machines": len(js)})
		writeJSON(w, 200, map[string]interface{}{"ok": true, "machines": len(js)})
	case len(parts) == 2 && parts[1] == "together" && r.Method == http.MethodGet:
		m.mu.Lock()
		g := m.AppGroups[parts[0]]
		ok := g != nil && m.groupSees(a, g, m.groupJobs(g.Name))
		m.mu.Unlock()
		if !ok {
			fail(w, 404, errors.New("no such application group"))
			return
		}
		m.hTogether(w, r, parts[0], func(j *Job) string { return j.AppGroup })
	case len(parts) == 2 && parts[1] == "cutover-time" && r.Method == http.MethodGet:
		m.hCutoverTime(w, r, true, func() ([]*Job, *Wave, error) {
			g, js := m.AppGroups[parts[0]], m.groupJobs(parts[0])
			if g == nil || !m.groupSees(a, g, js) {
				return nil, nil, errors.New("no such application group")
			}
			return js, nil, nil
		})
	case len(parts) == 2 && r.Method == http.MethodPost:
		m.hAppGroupAction(w, r, parts[0], parts[1])
	case rest == "":
		wrongMethod(w, "GET or POST")
	case len(parts) == 1:
		wrongMethod(w, "GET, PUT or DELETE")
	case parts[1] == "together" || parts[1] == "cutover-time":
		wrongMethod(w, "GET")
	case listHas(appGroupActions, parts[1]):
		wrongMethod(w, "POST")
	default:
		noSuchCall(w, r, "an application group's actions are "+andList(appGroupActions))
	}
}

// appGroupActions: the actions hAppGroupAction takes.
var appGroupActions = []string{"rename", "add", "remove", "set-tier", "cutover", "plan", "start-good", "retry", "give-up", "go-back"}

// hAppGroupAction: rename, add, remove, set-tier (machines); cutover, plan,
// start-good, retry, give-up (the group's cutover), go-back (after it).
func (m *Manager) hAppGroupAction(w http.ResponseWriter, r *http.Request, name, action string) {
	var in struct {
		IDs  []string   `json:"ids"`
		Tier int        `json:"tier"`
		To   string     `json:"to"`
		At   *time.Time `json:"at"`
		// AtOnce, with cutover and plan: machines that stand in for each other are cut
		// over together (true) or one after the other (false); absent: as it is set.
		AtOnce *bool `json:"at_once"`
		// Confirm, with give-up once new VMs were started: cutover.give_up.confirm;
		// with go-back: go_back.confirm.
		Confirm string `json:"confirm"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in)
	a := acctOf(r)
	who := "an admin"
	if a != nil {
		who = "account " + a.Name
	}
	m.mu.Lock()
	g := m.AppGroups[name]
	var js []*Job
	if g != nil {
		js = m.groupJobs(name)
	}
	if g == nil || !m.groupSees(a, g, js) {
		m.mu.Unlock()
		fail(w, 404, errors.New("no such application group"))
		return
	}
	done, refused := []string{}, []groupRefusal{}
	var err error
	out := map[string]interface{}{"action": action, "group": name}
	switch action {
	case "rename":
		var n int
		if n, err = m.renameAppGroup(name, in.To); err == nil {
			out["name"], out["was"], out["machines"] = strings.TrimSpace(in.To), name, n
		}
	case "add", "remove", "set-tier":
		ids := append([]string(nil), in.IDs...)
		sort.Strings(ids)
		for _, id := range ids {
			j := m.Jobs[id]
			var e error
			switch {
			case j == nil || !m.seesJob(a, j) && a != nil && a.Role != RoleAdmin:
				e = errors.New("no such job")
			case action == "remove" && j.AppGroup != name:
				e = errors.New("not in this group")
			case action == "remove":
				e = m.assignAppGroup(j, "", 0, false)
			case action == "set-tier" && j.AppGroup != name:
				e = errors.New("not in this group")
			case action == "set-tier" && in.Tier < 1:
				e = fmt.Errorf("a tier is a number from 1 to %d (1 starts first)", appGroupMaxTier)
			default:
				e = m.assignAppGroup(j, name, in.Tier, false)
			}
			if e != nil {
				nm := ""
				if j != nil {
					nm = j.Name
				}
				refused = append(refused, groupRefusal{id, nm, e.Error()})
			} else {
				done = append(done, id)
			}
		}
	case "cutover":
		// Now. A planned time is dropped: a person chose now.
		var miss []groupRefusal
		m.groupSaid(js)
		if in.AtOnce != nil {
			m.groupAtOnce(js, *in.AtOnce, who)
		}
		miss, err = m.startGroupCutover(g, who, false)
		if waits := (errPairWait{}); errors.As(err, &waits) {
			m.groupWaits(g, m.now(), who, waits.PairWait)
			g.CutoverBy = whoOf(r)
			out["cutover_waits"], out["until"], err = waits.why, g.PlanUntil, nil
		} else if err == nil {
			g.planFor(nil)
			m.groupCutoverBy(g, whoOf(r))
		}
		refused = miss
	case "plan":
		// A time for the group's cutover; no time takes the plan back.
		switch {
		case g.Cut.active():
			err = g.Cut.busy()
		case in.At == nil:
			g.planFor(nil)
			m.groupMissedOver(g)
		case !in.At.After(time.Now()):
			err = errors.New("that time is in the past")
		case in.At.After(time.Now().Add(60 * 24 * time.Hour)):
			err = errors.New("that time is more than 60 days away")
		default:
			at := *in.At
			g.planFor(&at)
			g.CutoverBy = whoOf(r) + " (planned)"
			m.groupMissedOver(g)
			if in.AtOnce != nil {
				m.groupAtOnce(js, *in.AtOnce, who)
			}
			m.groupSaid(js)
			n := m.groupDropOwnPlans(g, js, "the cutover of its application group "+g.Name+" was planned")
			out["at"], out["own_plans_dropped"] = at, n
			// Said now, so that a person can still act: what would
			// refuse the cutover if its time were now.
			refused = m.groupNotReady(g, js)
		}
	case "start-good":
		err = m.groupStartGood(g, who)
	case "retry":
		err = m.groupRetry(g, who)
	case "give-up":
		err = m.groupGiveUp(g, who, in.Confirm)
	case "go-back":
		err = m.groupGoBack(g, who, in.Confirm)
	default:
		m.mu.Unlock()
		noSuchCall(w, r, "an application group's actions are "+andList(appGroupActions))
		return
	}
	if err == nil {
		m.save()
	}
	if g2 := m.AppGroups[orText(strings.TrimSpace(in.To), name)]; g2 != nil && g2.Cut != nil {
		out["cutover"] = m.groupCutOf(g2)
	}
	m.mu.Unlock()
	m.Flush() // a person's order is on disk before the answer
	res := ""
	if err != nil {
		res = err.Error()
	}
	af := trace.F{"done": len(done), "refused": len(refused)}
	if in.Tier != 0 {
		af["tier"] = in.Tier
	}
	if in.At != nil {
		af["at"] = *in.At
	}
	m.auditResult(r, auditOnMembers("app-group", action), name, res, af)
	if refused == nil {
		refused = []groupRefusal{} // [] when none, not null
	}
	out["done"], out["refused"] = done, refused
	if err != nil {
		// A cutover that is refused says which machines are not ready; a
		// rename to a name in use is 409 too, as a create with it.
		code := statusOf(err, 400)
		if len(refused) > 0 {
			code = 409
		}
		writeJSON(w, code, map[string]interface{}{"error": err.Error(), "refused": refused, "action": action, "group": name})
		return
	}
	writeJSON(w, 200, out)
}

// groupDropOwnPlans cancels the cutovers that were planned for single
// machines of a group whose own cutover is planned or starts: one plan for
// one group. m.mu held.
func (m *Manager) groupDropOwnPlans(g *AppGroup, js []*Job, why string) int {
	n := 0
	for _, j := range js {
		if j.CutoverPlan == nil || j.State == "done" || j.State == "cutover" {
			continue
		}
		at := *j.CutoverPlan
		j.CutoverPlan, j.PlanWait = nil, ""
		j.logStep(trace.Info, "cutover.plan", trace.PhSkip, fmt.Sprintf("the cutover planned for this machine alone (%s) was dropped: %s, and the group cuts over together", at.Format("2006-01-02 15:04 MST"), why), trace.F{"at": at, "app_group": g.Name})
		n++
	}
	return n
}
