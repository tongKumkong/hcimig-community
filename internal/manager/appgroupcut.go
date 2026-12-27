package manager

// The cutover of an application group: together, in order, or not at all.
//
// One order for the whole group (a click, a planned time, or its wave's
// plan). What happens, in order:
//
//  1. Nothing is changed unless every machine is ready: a good earlier
//     copy, and the checks a single cutover makes (groupNotReady).
//  2. The copies before the cutover (what a single cutover runs first: the
//     catch-up of what was written since the last copy, or the compare of
//     a record that is not proven) run for all machines while every source
//     keeps working. They take their turn at the gates like any copy.
//  3. The final copies start tier by tier in REVERSE start order (web
//     first, the database last). What matters is the order of their
//     moments: the tier in front has its writes paused (or its shadow copy
//     or snapshot made, or its source shut down or taken off the network
//     before its final copy, shutfirst.go) before the tier behind it, the
//     database last, so that nothing in front still talks to what is
//     behind it after the moment of that one's copy. The next tier's final
//     copies are ordered when every source of the tier in front has
//     reported its moment (moments.go), not when its copies are done; a
//     word that does not come within groupMomentWait is not waited for
//     longer, and the record says so. The moments are in each machine's
//     record and the group's. Final copies of one source host start
//     groupStagger apart. A running Linux machine takes its moment at the
//     end of its final copy: that copy is started at once, whatever its
//     tier, and waits with its moment for its turn (groupahead.go).
//  4. Each machine's final copy, adaptation and switch to its own disk end
//     with its new VM NOT started (Job.GroupWait). No new VM of the group
//     is started until every machine is that far.
//  5. If one fails for good, or the rest is not ready in time, nothing is
//     started: the group is held for a person, with three choices: try
//     the failed ones again, start the ones that are good (a recorded
//     decision), or give the cutover up (the sources that were shut down
//     or disconnected come back in start order, the new VMs go back to
//     the boot image).
//  6. When all are ready the sources that are still on are told what was
//     chosen for them, again in reverse start order, and the new VMs are
//     started tier by tier: a tier, then the next when the tier before is
//     up (memberUp), with a time limit after which the group is held and
//     says which machine it waits for.
//
// The cutover can be given up until the last tier is up. From step 6 on that
// also powers off the new VMs that were started (groupback.go).
//
// The state is on the manager's disk (AppGroup.Cut, Job.GroupWait): after
// a restart the group goes on where it was, or is held; it never starts a
// machine out of order.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// First values, to be checked on real services. The two that
// depend on the service can be set per group.
var (
	// groupStagger: between the starts of two final copies read from one
	// source host. Final copies do not wait at the gates (a cutover never
	// does), and several snapshots of one host at the same moment are a
	// known cause of stuns.
	groupStagger = 15 * time.Second
	// groupHoldAfter: how long machines that are ready wait for the rest
	// of their group before the cutover is held (AppGroup.HoldAfterMin).
	groupHoldAfter = 30 * time.Minute
	// groupCopiesBeforeMax: how long the copies before the cutover may take
	// (step 2); later than that the cutover is not started.
	groupCopiesBeforeMax = 3 * time.Hour
	// groupTierWait: how long a tier is given to come up where nothing
	// can say that a system has started (AppGroup.TierWaitSec).
	groupTierWait = 2 * time.Minute
	// groupTierLimit: how long a tier is waited for before the group is
	// held and names the machine.
	groupTierLimit = 20 * time.Minute
	// groupMomentWait: how long the final copies of a tier wait for the
	// moments of the tier in front of them (step 3) before they start all
	// the same (the record says so).
	groupMomentWait = 2 * time.Minute
	// groupBackWait: between two tiers when sources are brought back.
	groupBackWait = 90 * time.Second
	// groupReask: a copy before the cutover that neither runs nor waits its
	// turn is asked for again after this long.
	groupReask = 20 * time.Second
	// groupPowerEvery: between two questions to the platform about one VM.
	groupPowerEvery = 30 * time.Second
	// groupPlanPerRound: how many planned group cutovers one round of the
	// scheduler starts. Starting one writes several lines into each
	// machine's record under the manager's lock (about 20 ms for ten
	// machines on the build machine): 200 groups planned for one minute
	// start over eight rounds (two minutes), not in one hold of the lock.
	groupPlanPerRound = 25
)

// GroupWait: a machine's part of its group's cutover is ready and its new
// VM waits for the rest (Job.GroupWait).
type GroupWait struct {
	Since time.Time `json:"since"`
	Run   string    `json:"run"` // GroupCut.ID
	// Switched: the new VM was switched to its own disk (hcimig operates
	// the destination); false: it still runs the boot image.
	Switched bool `json:"switched,omitempty"`
	// SCPNote: the new VM could not be put into its SCP group (harmless:
	// said again when it is started); SCPSec: what the hand-over took.
	SCPNote string  `json:"scp_note,omitempty"`
	SCPSec  float64 `json:"scp_seconds,omitempty"`
	// ToldSet: the source was told what was chosen for it (step 6); Told:
	// that was an order to shut down or to go off the network.
	ToldSet bool `json:"told_set,omitempty"`
	Told    bool `json:"told,omitempty"`
	// Off: the source said that it goes off.
	Off bool `json:"off,omitempty"`
	// Starting: the start of the new VM is under way.
	Starting bool `json:"starting,omitempty"`
}

// GroupCut is one cutover of an application group.
type GroupCut struct {
	ID    string    `json:"id"`
	Asked time.Time `json:"asked"`
	By    string    `json:"by,omitempty"`
	// Phase: copies-before | final-copies | waiting | sources-off |
	// starting | giving-up, and when it is over: done | given-up |
	// not-started. After that a person can send the group back: going-back,
	// then went-back. Tier: the tier being worked on in that phase.
	Phase     string     `json:"phase"`
	Tier      int        `json:"tier,omitempty"`
	Tiers     int        `json:"tiers"`
	TierSince *time.Time `json:"tier_since,omitempty"`
	// Members: the machines that take part, by job id.
	Members map[string]*GroupMember `json:"members"`
	// Later: the names of the machines that follow in a cutover of their own when
	// these are checked, because some of the two stand in for each other
	// (groupParts). Of such a next part, Before: the machines of the parts before
	// it; First: when the first one began.
	Later  []string                `json:"later,omitempty"`
	Before map[string]*GroupMember `json:"before,omitempty"`
	First  *time.Time              `json:"first,omitempty"`
	// Hold: the cutover waits for a person (nil: it goes on by itself).
	Hold *GroupHold `json:"hold,omitempty"`
	// FirstReady: when the first machine was ready and began to wait.
	FirstReady *time.Time `json:"first_ready,omitempty"`
	Ended      *time.Time `json:"ended,omitempty"`
	// Why: why it ended without the cutover (not-started, given-up).
	Why string `json:"why,omitempty"`
	// BackAsked, BackBy: when it was sent back to its sources after this
	// cutover, and by whom (groupGoBack).
	BackAsked *time.Time `json:"back_asked,omitempty"`
	BackBy    string     `json:"back_by,omitempty"`
	// Decisions: what people chose while it was held, for the report.
	Decisions []string `json:"decisions,omitempty"`
	// Holds: every time it was held, and until when (the report).
	Holds    []GroupHoldSpan `json:"holds,omitempty"`
	stepping bool
}

// GroupHoldSpan: one time a group's cutover was held.
type GroupHoldSpan struct {
	At    time.Time  `json:"at"`
	Until *time.Time `json:"until,omitempty"`
	Why   string     `json:"why"`
	Name  string     `json:"name,omitempty"`
	Text  string     `json:"text"`
}

// unhold: the cutover is not held any more; its hold's span ends now.
func (c *GroupCut) unhold() {
	c.Hold = nil
	if n := len(c.Holds); n > 0 && c.Holds[n-1].Until == nil {
		now := time.Now().UTC()
		c.Holds[n-1].Until = &now
	}
}

func (c *GroupCut) active() bool { return c != nil && c.Ended == nil }

// begun: when the cutover began, with its first part.
func (c *GroupCut) begun() time.Time {
	if c.First != nil {
		return *c.First
	}
	return c.Asked
}

// member: what is known of a machine in the cutover, nil when it had no part in it.
func (c *GroupCut) member(id string) *GroupMember {
	if mem := c.Members[id]; mem != nil {
		return mem
	}
	return c.Before[id]
}

// GroupMember is one machine's part in a group's cutover.
type GroupMember struct {
	Name string `json:"name"`
	Tier int    `json:"tier"`
	// Covered: a machine that stands in for it does the work while it is off.
	Covered bool `json:"covered,omitempty"`
	// Out: why it no longer takes part ("" = it does).
	Out string `json:"left_out,omitempty"`
	// Err: its cutover could not be started (in words).
	Err       string     `json:"error,omitempty"`
	CopyAsked *time.Time `json:"copy_asked,omitempty"` // step 2
	CaughtUp  bool       `json:"caught_up,omitempty"`
	// CopyFailed: when its copy before the cutover was first seen failed
	// (the hold after the group's set time counts from it).
	CopyFailed *time.Time `json:"copy_failed,omitempty"`
	// TroubleSaid: the group's record named its copy before the cutover as
	// one that cannot reach its new VM (the trouble that began then);
	// WaitFrom: a person chose to try again while that copy still tried by
	// itself: the hold time counts from then (linktrouble.go).
	TroubleSaid *time.Time `json:"copy_trouble_said,omitempty"`
	WaitFrom    *time.Time `json:"copy_wait_from,omitempty"`
	FinalAsked  *time.Time `json:"final_asked,omitempty"` // step 3
	// Moment: when its final copy's view of its source was taken (its
	// writes paused, its shadow copy or snapshot made), on the source's
	// word (moments.go); MomentHow: which. MomentLate: the tier behind it
	// was not held back longer for that word (groupMomentWait).
	Moment     *time.Time `json:"moment,omitempty"`
	MomentHow  string     `json:"moment_how,omitempty"`
	MomentLate bool       `json:"moment_late,omitempty"`
	// MomentAtEnd: it comes at the end of its final copy (a running Linux
	// machine, or volumes of a Windows one without a shadow copy, onemoment.go).
	MomentAtEnd bool `json:"moment_at_end,omitempty"`
	// Ahead: its final copy was started before its tier's turn; Turn: when
	// that came; TurnWaits, TurnHeard: the number of the copy whose agent said
	// that it has sent the disks and waits, and that it heard so (groupahead.go).
	Ahead      bool       `json:"ahead,omitempty"`
	Turn       *time.Time `json:"turn,omitempty"`
	TurnWaits  int        `json:"turn_waits_pass,omitempty"`
	TurnHeard  int        `json:"turn_heard_pass,omitempty"`
	turnSent   time.Time
	OffAsked   *time.Time `json:"off_asked,omitempty"` // step 6: the source was told
	StartAsked *time.Time `json:"start_asked,omitempty"`
	Started    *time.Time `json:"started,omitempty"`
	Up         *time.Time `json:"up,omitempty"`
	UpHow      string     `json:"up_how,omitempty"`
	// Skip: a person chose to go on without waiting for this machine.
	Skip bool `json:"skip,omitempty"`
	// Giving up or going back: GaveUp: its own part is undone; Released: its source may
	// be brought back; BackAsked, BackAt: when that was ordered and when
	// its reader answered.
	GaveUp   bool `json:"gave_up,omitempty"`
	Released bool `json:"released,omitempty"`
	// VMOff: its new VM had been started and was powered off (groupback.go);
	// the tries at that, not kept: how many and the last one, why it failed,
	// whether its platform can be told nothing, and that a person has seen to it.
	VMOff     *WentBack `json:"vm_off,omitempty"`
	offTries  int
	offAsked  time.Time
	offWhy    string
	offAway   bool
	offSaid   bool
	BackAsked *time.Time `json:"back_asked,omitempty"`
	BackAt    *time.Time `json:"back_at,omitempty"`
	// Held: another program is at work on its source (its reader's words):
	// the first source of the group does not go off before that has ended.
	Held string `json:"held,omitempty"`
	// The platform's word on whether the new VM runs (not kept).
	power      string
	powerAsked time.Time
	// The question to its reader whether a final copy could begin
	// (groupready.go; not kept): its id, when it was asked and answered.
	readyID               string
	readyAsked, readySaid time.Time
	svcAsked              time.Time // its source, whether its services are stopped still (groupServicesFresh)
	heldCopies            int       // refused for another program (groupCopyHeld)
}

// GroupHold: why a group's cutover waits for a person, and what can be
// chosen.
type GroupHold struct {
	At time.Time `json:"at"`
	// Why: member-failed | too-long | source-held | start-failed | not-up |
	// went-back (a person took a started machine back to its source) |
	// not-off (given up, and a new VM could not be powered off) |
	// copy-failed (a copy before the cutover failed: step 2) | copy-stuck
	// (one cannot reach its new VM and made no progress for the hold time) |
	// sign-in (the platform of a new VM needs a sign-in, or its certificate looked at).
	Why  string `json:"why"`
	Job  string `json:"job"`
	Name string `json:"name"`
	Text string `json:"text"`
	// Card: with why sign-in, the connection on whose card a person settles it.
	Card string `json:"card,omitempty"`
	// Choices: of retry, start-good, give-up.
	Choices []string `json:"choices"`
}

// groupCutView is a cutover as the API shows it: with counts and the
// machine it waits for.
type groupCutView struct {
	ID        string     `json:"id"`
	Asked     time.Time  `json:"asked"`
	By        string     `json:"by"`
	Phase     string     `json:"phase"`
	Active    bool       `json:"active"`
	Tier      int        `json:"tier"`
	Tiers     int        `json:"tiers"`
	Hold      *GroupHold `json:"hold"`
	Ended     *time.Time `json:"ended"`
	Why       string     `json:"why"`
	Decisions []string   `json:"decisions"`
	BackAsked *time.Time `json:"back_asked,omitempty"`
	BackBy    string     `json:"back_by,omitempty"`
	// Later: the machines that follow in the next part (GroupCut.Later).
	Later []string `json:"later,omitempty"`
	// Holds: every time it was held, and until when.
	Holds []GroupHoldSpan `json:"holds,omitempty"`
	// Machines that take part, are ready (wait, not started), are started,
	// are up, failed, and were left out.
	Machines int `json:"machines"`
	Ready    int `json:"ready"`
	Started  int `json:"started"`
	Up       int `json:"up"`
	Failed   int `json:"failed"`
	LeftOut  int `json:"left_out"`
	// WentBack: machines a person went back from after this cutover (not
	// counted as started or up any more).
	WentBack int `json:"went_back"`
	// Notes: what a person should know now, machine by machine: a copy
	// that failed and why, a source whose writes are paused since when
	// (groupCutNotes).
	Notes []string `json:"notes"`
	// GiveUp: what giving up would take back now, from the moment when the
	// sources are told to go off (null before that: nothing was started).
	GiveUp *groupUndo `json:"give_up"`
	// LeaveOut: while it is held before any new VM is started: what "start the
	// ones that are good" leaves out.
	LeaveOut *groupLeave `json:"leave_out,omitempty"`
}

// groupLeave: machines by name; Runs: of these, whose own cutover still runs and
// goes on by itself.
type groupLeave struct {
	Names []string `json:"names"`
	Runs  []string `json:"runs"`
}

// groupCutOf: g's cutover as the API shows it. m.mu held.
func (m *Manager) groupCutOf(g *AppGroup) *groupCutView {
	v := g.Cut.view(m)
	v.GiveUp = m.groupUndoes(g)
	if ids := m.groupLeaves(g.Cut); len(ids) > 0 {
		v.LeaveOut = &groupLeave{Names: []string{}, Runs: []string{}}
		for _, id := range ids {
			j := m.Jobs[id]
			v.LeaveOut.Names = append(v.LeaveOut.Names, j.Name)
			if g.Cut.Phase != "copies-before" && !memberFailed(g.Cut.Members[id], j) {
				v.LeaveOut.Runs = append(v.LeaveOut.Runs, j.Name)
			}
		}
	}
	return v
}

// view: m.mu held.
func (c *GroupCut) view(m *Manager) *groupCutView {
	v := &groupCutView{ID: c.ID, Asked: c.Asked, By: c.By, Phase: c.Phase, Active: c.active(), Tier: c.Tier, Tiers: c.Tiers, Hold: c.Hold, Ended: c.Ended, Why: c.Why, Later: c.Later, BackAsked: c.BackAsked, BackBy: c.BackBy,
		Decisions: append([]string{}, c.Decisions...), Holds: c.Holds, Notes: m.groupCutNotes(c)}
	for id, mem := range c.Members {
		if mem.Out != "" {
			v.LeftOut++
			continue
		}
		v.Machines++
		j := m.Jobs[id]
		if j == nil {
			continue
		}
		switch memberStatus(c, mem, j) {
		case "went-back":
			v.WentBack++
		case "ready", "source-told":
			v.Ready++
		case "started":
			v.Started++
		case "up":
			v.Started++
			v.Up++
		case "failed":
			v.Failed++
		}
	}
	return v
}

// groupCutNotes: what a person should know now about a running cutover,
// machine by machine, in start order. m.mu held.
func (m *Manager) groupCutNotes(c *GroupCut) []string {
	out := []string{}
	if !c.active() {
		return out
	}
	for _, id := range m.groupActive(c) {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.Held != "" {
			out = append(out, j.Name+": "+groupHeldText+": "+truncRunes(mem.Held, 300))
		}
		if mem.MomentLate && mem.Moment == nil && mem.Tier > 1 {
			out = append(out, momentLateText(j, mem))
		}
		if c.Phase == "final-copies" && !c.turnsBegan() && m.stillSends(j, mem, time.Now()) {
			out = append(out, j.Name+": its final copy still sends what was written since the last one. No source of the group is paused or shut down before that is done")
		}
		if j.WritesPaused != nil {
			out = append(out, j.Name+": "+pausedSinceText(*j.WritesPaused))
		} else if j.SrcPaused {
			out = append(out, j.Name+": writes on the source stay paused until it is off the network")
		} else if j.SrcNetShut != nil {
			out = append(out, j.Name+": "+netShutText(*j.SrcNetShut))
		}
		if j.LinkTrouble != nil && (j.State == "syncing" || j.State == "cutover") && !mem.GaveUp {
			out = append(out, j.Name+": "+m.linkTroubleText(j, mem.FinalAsked != nil))
		}
		if j.State != "failed" || mem.GaveUp {
			continue
		}
		what := "its final copy failed"
		if mem.FinalAsked == nil {
			what = "its copy before the cutover failed"
		}
		note := fmt.Sprintf("%s: %s: %s", j.Name, what, truncRunes(j.Detail, 200))
		if j.RetryAt != nil && !strings.Contains(j.Detail, clockAt(*j.RetryAt)) {
			note += "; hcimig tries again at " + clockAt(*j.RetryAt)
		}
		out = append(out, note)
	}
	return out
}

// memberStatus: where a machine stands in its group's cutover: left-out |
// waiting | copy-before | final-copy | ready | source-told | starting |
// started | up | failed | given-up | went-back (a person went back after
// its cutover, or gave the group's up after its new VM was started).
func memberStatus(c *GroupCut, mem *GroupMember, j *Job) string {
	switch {
	case mem.Out != "":
		return "left-out"
	case mem.VMOff != nil && j.State == "done" || j.Back != nil && !j.Back.At.Before(c.begun()) && j.State != "done":
		return "went-back"
	case mem.GaveUp || c.Phase == "given-up" || c.Phase == "not-started":
		if c.Phase == "not-started" {
			return "waiting"
		}
		return "given-up"
	case mem.Up != nil:
		return "up"
	case j.State == "done":
		return "started"
	case mem.Err != "" || memberFailed(mem, j):
		return "failed"
	case j.GroupWait != nil && j.GroupWait.Starting:
		return "starting"
	case j.GroupWait != nil && j.GroupWait.ToldSet && (j.GroupWait.Told || j.SrcOffFinal != "" && j.SrcStarted == nil):
		return "source-told" // not one that is left running: nothing was said to it
	case j.GroupWait != nil:
		return "ready"
	case mem.StartAsked != nil:
		return "starting"
	case mem.FinalAsked != nil:
		return "final-copy"
	case mem.CopyAsked != nil && !mem.CaughtUp:
		return "copy-before"
	}
	return "waiting"
}

// memberWaits: what the machine waits for before the group's final copies, said
// beside its part ("": for nothing, or only for the others). What failed is
// among the notes (groupCutNotes). m.mu held.
func (m *Manager) memberWaits(c *GroupCut, mem *GroupMember, j *Job) string {
	switch {
	case c.Phase != "copies-before" || mem.Out != "" || j.State == "syncing" || j.State == "failed":
		return ""
	case mem.CopyAsked != nil && !mem.CaughtUp:
		return truncRunes(j.Detail, 300) // startPass: why the copy has not begun
	}
	if m.platLocked(j) != "" {
		return "" // the group is held for it, and that says so
	}
	return m.destWaits(j)
}

// destWaits: why j's source should not go off yet for the sake of its destination: the new
// VM still reads its new disks through (newdisks.go), or the platform begins no orders
// (notbegun.go) or gives no answer (platanswer.go). m.mu held.
func (m *Manager) destWaits(j *Job) string {
	why, _ := m.disksWait(j)
	if why == "" {
		why = m.ordersWait(j)
	}
	return why
}

// memberFailed: its part of the cutover ended without being ready, and
// nothing tries it again by itself.
func memberFailed(mem *GroupMember, j *Job) bool {
	if mem.Err != "" || handOverOpen(j) {
		return true // also: its new VM could not be handed to its SCP tenant
	}
	if j.GroupWait != nil || j.busy != "" || j.State == "done" {
		return false
	}
	if j.State == "failed" {
		return j.RetryAt == nil
	}
	// Its cutover was asked for and is not on its way any more (the copy
	// before it found something a person must decide, or the final copy
	// could not be started): see the machine's record.
	return mem.FinalAsked != nil && mem.StartAsked == nil && (j.State == "synced" || j.State == "ready") && !j.ThenCutover && j.CutoverPlan == nil && (j.QueuedAt == nil || j.QueuedAt.IsZero())
}

// ---------------------------------------------------------------------------
// What the rest of the manager asks.

// groupHolding: is j's final copy part of a running group cutover, so that
// its new VM is not started when the copy ends? m.mu held.
func (m *Manager) groupHolding(j *Job) *AppGroup {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return nil
	}
	mem := g.Cut.Members[j.ID]
	if mem == nil || mem.Out != "" || mem.FinalAsked == nil || mem.StartAsked != nil {
		return nil
	}
	switch g.Cut.Phase {
	case "final-copies", "waiting", "giving-up":
		return g
	}
	return nil
}

// groupWait: the machine's final copy and adaptation are good and its new
// VM is switched to its own disk (where hcimig operates the destination):
// it waits, not started, for the rest of its group. m.mu held.
func (m *Manager) groupWait(g *AppGroup, j *Job, scpErr error, scpTook time.Duration) {
	now := time.Now()
	w := &GroupWait{Since: now, Run: g.Cut.ID, Switched: m.starterFor(j) != nil, SCPSec: scpTook.Seconds()}
	if scpErr != nil {
		w.SCPNote = scpText(scpErr)
	}
	j.GroupWait = w
	where := "its new VM is ready but not started"
	if !w.Switched {
		where = "its new VM is not switched to its own disk yet"
	}
	j.Detail = "ready: its new VM is ready but not started; it waits for the other machines of application group " + g.Name
	if !w.Switched {
		j.Detail = "ready: its new VM is not switched to its own disk yet; it waits for the other machines of application group " + g.Name
	}
	src := servicesOut(j)
	switch {
	case j.SrcOnForFinal: // it works on until the group's sources are told
	case j.SrcOffFirst:
		src = "the source, " + j.switchedOff() + " before the final copy, stays off"
	case j.SrcNetOffFirst:
		src = "the source, taken off the network before the final copy, stays so"
	}
	if src != "" { // and a group can wait for hours, or for a person
		j.Detail += ". Meanwhile " + src
	} else {
		src = "nothing was done to the source yet"
	}
	j.logStep(trace.Info, "group.wait", trace.PhStart, fmt.Sprintf("this machine's part of the cutover of application group %s is ready (final copy and adaptation are good): %s, and %s. "+
		"The new VMs of the group are started together, in their order, when every machine is this far", g.Name, where, src), trace.F{"app_group": g.Name, "tier": tierOf(j), "switched": w.Switched})
	if g.Cut.FirstReady == nil {
		g.Cut.FirstReady = &now
	}
}

// groupRestarted: at the manager's start, a machine that waited for its
// group goes on waiting; one whose new VM was being started is not started
// again blindly. Reports whether j was such a machine. Called while the
// state is loaded.
func (m *Manager) groupRestarted(j *Job) bool {
	w := j.GroupWait
	if w == nil {
		return false
	}
	if !w.Starting {
		return true
	}
	j.GroupWait = nil
	j.State = "failed"
	j.Detail = "the manager restarted while this new VM was being started with its application group " + j.AppGroup + ": look on the platform whether it runs. If it does not, choose Start the new VM"
	if w.Told {
		j.Detail += ". The source was already told what was chosen for it"
	}
	if startUnknown(j) {
		j.Detail = startUnknownText // hcimig looks itself (startlook.go)
	}
	if m.heldAfterRestart(j) {
		return true // it was still waiting for its source
	}
	if j.FailedStep == "" {
		j.FailedStep = "power.dest-on"
	}
	j.logf("%s", j.Detail)
	return true
}

// groupRefuses: an order for one machine while its group cuts over. The
// group keeps the order; a machine that is stopped, copied or started on
// its own would break it. Allowed: anything on a machine that is through,
// and starting a new VM that its own start left held or failed. m.mu held.
func (m *Manager) groupRefuses(j *Job, action, arg string) error {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return nil
	}
	mem := g.Cut.Members[j.ID]
	if mem == nil || mem.Out != "" || j.State == "done" && !handOverOpen(j) {
		return nil
	}
	switch action {
	case "rename", "test-end", "cut-power":
		return nil
	case "boot", "source-off", "connect-cards":
		if j.GroupWait == nil && mem.StartAsked != nil && (j.SourceHold != nil || j.State == "failed") {
			return nil
		}
	}
	if g.Cut.undoing() {
		return fmt.Errorf("application group %s goes back to its sources, and this machine with it: wait until that is over (the group's page says how far it is)", g.Name)
	}
	return fmt.Errorf("the cutover of application group %s is running, and this machine is part of it. Use the group's page: try again, start the ones that are good, or give up", g.Name)
}

// groupKeepsCopies: the group of j is cutting over and j takes part: the
// group orders its copies. One started by j's own interval while it waits
// for its tier made its final copy be refused. m.mu held.
func (m *Manager) groupKeepsCopies(j *Job) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return false
	}
	mem := g.Cut.Members[j.ID]
	return mem != nil && mem.Out == ""
}

// groupKeepsSourceOff: a source that was shut down or disconnected for a
// group cutover that is not decided yet stays so (srcBackDue); not that of a
// machine that a person went back from. m.mu held.
func (m *Manager) groupKeepsSourceOff(j *Job) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() || wentBackNow(j) && !g.Cut.undoing() {
		return false
	}
	mem := g.Cut.Members[j.ID]
	return mem != nil && mem.Out == "" && !mem.Released
}

// groupSourceBack takes the word of a source's reader that it started the
// source again or connected its cards (step power.source-on), while a
// group that gave up brings its sources back in order. m.mu held.
func (m *Manager) groupSourceBack(j *Job, e *trace.Event) {
	if e.Step != "power.source-on" || e.Role != "source" || (e.Ph != trace.PhOK && e.Ph != trace.PhFail) {
		return
	}
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return
	}
	if mem := g.Cut.Members[j.ID]; mem != nil && mem.BackAsked != nil && mem.BackAt == nil {
		now := time.Now()
		mem.BackAt = &now
		m.groupStep(g)
	}
}

// ---------------------------------------------------------------------------
// Starting a group cutover.

// toDecide: what no final copy of j is made for before a person has decided
// about it ("" = nothing). m.mu held.
func (m *Manager) toDecide(j *Job) string {
	if m.srcPutBack(j) {
		return putBackSaid(m.Nodes[j.SourceNode])
	}
	if j.Unreadable != nil && !j.Unreadable.Accepted {
		return "parts of its source could not be read: decide that on the machine's page first"
	}
	return m.cutoverHold(j)
}

// groupNotReady: what a cutover of the group chosen now would be refused
// for, machine by machine; empty when it can start. m.mu held.
func (m *Manager) groupNotReady(g *AppGroup, js []*Job) []groupRefusal {
	out := []groupRefusal{}
	open := 0
	for _, j := range js {
		if j.State == "done" {
			continue
		}
		open++
		why, decide := "", m.toDecide(j)
		good := false
		for i := range j.Passes {
			good = good || j.Passes[i].OK && !j.Passes[i].Final
		}
		switch {
		case j.Paused:
			why = "it is paused: resume it, or take it out of the group"
		case j.Claimed != nil:
			why = m.claimText(j)
		case j.Stopping != nil:
			why = "a copy is being stopped"
		case wentBackNow(j) && j.Back.Reimaged != nil:
			why = "a person went back from its cutover: run a copy first"
		case wentBackNow(j): // its line is a story of its own, on its page
			why = "a person went back from its cutover: start its new VM from the boot image again on its page, then copy"
		case !good:
			why = "it has no good copy yet"
		case j.State == "failed" && j.FailedStep == "group.give-up": // its line says that and what became of its source, on its page
			why = "the group's last cutover was given up: run a copy first"
		case j.State == "failed":
			why = "its last copy or cutover failed (" + truncRunes(j.Detail, 160) + "): run a copy first"
		case decide != "":
			why = decide
		case j.Test != nil:
			why = "it has a test VM: end the test first"
		default:
			if why, _, _ = m.cutoverNotNow(j); why == "" {
				why, _ = m.waitsBefore(j)
			}
		}
		if why != "" {
			out = append(out, groupRefusal{ID: j.ID, Name: j.Name, Reason: why})
		}
	}
	if open == 0 && len(js) > 0 {
		out = append(out, groupRefusal{Reason: "every machine of the group is cut over already"})
	}
	if len(js) == 0 {
		out = append(out, groupRefusal{Reason: "the group has no machines"})
	}
	return out
}

// startGroupCutover starts the cutover of a group, or refuses it with the
// list of what is missing: nothing is changed unless every machine is
// ready. Where machines of it stand in for each other it is the first part
// that starts (groupParts). planned: nobody is there. m.mu held.
func (m *Manager) startGroupCutover(g *AppGroup, by string, planned bool) ([]groupRefusal, error) {
	if g.Cut.active() {
		return nil, g.Cut.busy()
	}
	js := m.groupJobs(g.Name)
	if miss := m.groupNotReady(g, js); len(miss) > 0 {
		if len(miss) == 1 && miss[0].ID == "" {
			return nil, errors.New(miss[0].Reason)
		}
		return miss, fmt.Errorf("the cutover of application group %s was not started: %d of its machines %s not ready. Nothing was changed", g.Name, len(miss), map[bool]string{true: "is", false: "are"}[len(miss) == 1])
	}
	defer m.keepPairs()()
	first, later := m.groupParts(js, false)
	for _, j := range first {
		if w := m.pairWaits(j, planned); w != nil {
			return nil, errPairWait{w}
		}
	}
	now := time.Now()
	c := &GroupCut{ID: fmt.Sprintf("%s-%d", g.Name, now.UnixNano()), Asked: now.UTC(), By: by, Phase: "copies-before", Members: map[string]*GroupMember{}, Later: jobNames(later)}
	if last := g.Cut; last != nil && (len(last.Later) > 0 || last.Phase != "done") {
		m.groupGoesOn(c, last)
	}
	for _, j := range first {
		t := tierOf(j)
		c.Members[j.ID] = &GroupMember{Name: j.Name, Tier: t, Covered: m.covered(j, first)}
		if t > c.Tiers {
			c.Tiers = t
		}
	}
	g.Cut = c
	m.groupMissedOver(g)
	m.groupDropOwnPlans(g, js, "the cutover of its application group "+g.Name+" starts")
	sources := map[string]int{}
	for id := range c.Members {
		sources[m.Jobs[id].after()]++
	}
	for id, mem := range c.Members {
		j := m.Jobs[id]
		j.Paused = false
		j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("the cutover of application group %s starts (asked by %s): %d machines in %d tier(s), this one in tier %d. "+
			"The final copies start in reverse order (tier %d first), no new VM is started until every machine is ready, and the new VMs then start tier by tier from tier 1",
			g.Name, by, len(c.Members), c.Tiers, mem.Tier, c.Tiers), trace.F{"app_group": g.Name, "run": c.ID, "tier": mem.Tier, "tiers": c.Tiers, "machines": len(c.Members)})
	}
	m.tr.Event(trace.Info, "group.cutover", fmt.Sprintf("application group %s: cutover started by %s (%d machines, %d tiers; sources: %d left as they are, %d disconnected, %d shut down)",
		g.Name, by, len(c.Members), c.Tiers, sources["keep"], sources["disconnect"], sources["shutdown"]), trace.F{"app_group": g.Name, "run": c.ID})
	if len(later) > 0 {
		m.groupLog(g, trace.Info, trace.PhStart, "some of its machines stand in for each other: this is the first part of the cutover. "+andList(c.Later)+" follow by themselves when these are checked: "+andList(jobNames(first)), nil)
	}
	m.groupStep(g)
	return nil, nil
}

// groupGoesOn: c is the next part of a cutover whose first part is done: it keeps what is
// known of that one. m.mu held.
func (m *Manager) groupGoesOn(c, last *GroupCut) {
	before := map[string]*GroupMember{}
	for _, part := range []map[string]*GroupMember{last.Before, last.Members} {
		for id, mem := range part {
			if j := m.Jobs[id]; j != nil && j.State == "done" {
				before[id] = mem
			}
		}
	}
	if len(before) > 0 {
		at := last.begun()
		c.First, c.Before = &at, before
		c.Decisions, c.Holds = append([]string(nil), last.Decisions...), append([]GroupHoldSpan(nil), last.Holds...)
	}
}

// rest: what is planned for g is the rest of its last cutover, whose first part is done:
// it is due since that one began (groupWaits).
func (g *AppGroup) rest() bool {
	return g.Plan != nil && g.Cut != nil && len(g.Cut.Later) > 0 && g.Plan.Equal(g.Cut.begun())
}

// ---------------------------------------------------------------------------
// The steps. appGroupTick runs once a scheduler round and looks only at
// the groups that are cutting over or have a planned time. m.mu held.

func (m *Manager) appGroupTick() {
	if len(m.AppGroups) == 0 {
		return
	}
	now := time.Now()
	var due []*AppGroup
	for _, g := range m.AppGroups {
		switch {
		case g.Cut.active():
			m.groupStep(g)
		case g.Plan != nil && !now.Before(*g.Plan):
			due = append(due, g)
		}
	}
	// The planned ones: the earliest first, so many a round.
	sort.Slice(due, func(a, b int) bool {
		if !due[a].Plan.Equal(*due[b].Plan) {
			return due[a].Plan.Before(*due[b].Plan)
		}
		return due[a].Name < due[b].Name
	})
	started := 0
	for _, g := range due {
		if started >= groupPlanPerRound {
			break
		}
		if m.groupPlanDue(g, now) {
			started++
		}
	}
}

// groupPlanDue starts a group cutover whose planned time has come, waits
// while it is refused, and drops it after cutoverPlanGrace. Reports
// whether it started. m.mu held.
func (m *Manager) groupPlanDue(g *AppGroup, now time.Time) bool {
	at := *g.Plan
	// A machine of the wave needs a look after its cutover: the planned
	// cutovers that are left in it wait, a group's as a machine's own
	// (cutoverPlanTick). A person can still cut the group over now.
	why := m.groupWaveHeld(g)
	g.PlanWaitFor = nil
	var miss []groupRefusal
	if why == "" {
		var err error
		if miss, err = m.startGroupCutover(g, orText(g.PlanBy, "its planned time"), true); err == nil {
			g.planFor(nil)
			m.groupCutoverBy(g, orText(g.CutoverBy, "planned"))
			m.save()
			return true
		}
		w := errPairWait{}
		if errors.As(err, &w) && g.PlanUntil == nil {
			g.PlanUntil = m.groupUntil(g, at)
		}
		why, g.PlanWaitFor = err.Error(), w.PairWait
	}
	if len(miss) > 0 {
		names := []string{}
		for i, r := range miss {
			if i == 3 {
				names = append(names, fmt.Sprintf("and %d more", len(miss)-3))
				break
			}
			names = append(names, r.Name+": "+r.Reason)
		}
		why = notReadyWords(len(miss)) + " (" + strings.Join(names, "; ") + ")"
	}
	for _, j := range m.groupJobs(g.Name) {
		m.trySooner(j)
		m.readOnceMore(j, at)
	}
	until := at.Add(cutoverPlanGrace)
	if g.PlanUntil != nil && g.PlanUntil.After(until) {
		until = *g.PlanUntil
	}
	if over := m.groupWindowOver(g, at, now); over != "" || now.After(until) {
		if over != "" {
			why += "; " + over
		}
		what := "the cutover planned for " + at.Format("2006-01-02 15:04 MST")
		if g.PlanBy != "" {
			what = "the cutover ordered at " + clockAt(at)
		}
		if g.rest() {
			what = "the rest of its cutover (" + andList(g.Cut.Later) + ")"
		}
		g.planFor(nil)
		g.PlanMissed = &PlanMiss{At: at, Why: why, When: now.UTC()}
		m.groupMissed(g, miss)
		m.tr.Event(trace.Warn, "group.cutover", fmt.Sprintf("application group %s: %s was not started in time: %s. Nothing was changed on these machines. Plan it again, or cut the group over now",
			g.Name, what, why), trace.F{"app_group": g.Name, "at": at, "why": why})
		m.save()
		return false
	}
	if why != g.PlanWait {
		g.PlanWait = why
		m.tr.Event(trace.Warn, "group.cutover", fmt.Sprintf("application group %s: its planned cutover waits: %s. It starts by itself as soon as that is over, until %s",
			g.Name, why, until.Format("15:04 MST")), trace.F{"app_group": g.Name, "at": at, "why": why})
		m.save()
	}
	return false
}

// groupPlanOf: when the application group of j is to cut over, and j with it (nil: no time
// is set, j has one of its own, or its cutover runs or is over). m.mu held.
func (m *Manager) groupPlanOf(j *Job) *time.Time {
	if j.CutoverPlan != nil || j.State == "done" || j.State == "cutover" || j.ThenCutover {
		return nil
	}
	return m.plannedAt(j)
}

func notReadyWords(n int) string {
	return fmt.Sprintf("%d of its machines %s not ready", n, map[bool]string{true: "is", false: "are"}[n == 1])
}

// groupMissed: the planned cutover of g did not start (g.PlanMissed), and so it did not for
// each of its machines that are still to cut over: the lists, the counts of Today and of a
// wave and the messages take it from there, as for a machine with a time of its own. Each says
// what is so of itself (miss: those that were not ready): an account that sees one machine of
// a group need not see the others. m.mu held.
func (m *Manager) groupMissed(g *AppGroup, miss []groupRefusal) {
	pm, own := *g.PlanMissed, map[string]string{}
	pm.Group, pm.Why = g.Name, "the group's page says why"
	if len(miss) > 0 {
		pm.Why = notReadyWords(len(miss))
	}
	for _, r := range miss {
		own[r.ID] = r.Reason
	}
	for _, j := range m.groupOpen(g) {
		mine := pm
		mine.Why = orText(own[j.ID], pm.Why)
		j.PlanMissed = &mine
		j.logStep(trace.Warn, "cutover.plan", trace.PhFail, fmt.Sprintf("the cutover of %s with its application group %s was not started: %s. Nothing was changed. Plan the group again, or cut it over now",
			pm.At.Format("2006-01-02 15:04 MST"), g.Name, mine.Why), trace.F{"at": pm.At, "why": mine.Why, "app_group": g.Name})
	}
}

// groupMissedOver: the group is planned again, its cutover starts, or a person has seen
// that it did not. m.mu held.
func (m *Manager) groupMissedOver(g *AppGroup) {
	if g.PlanMissed == nil {
		return
	}
	g.PlanMissed = nil
	for _, j := range m.groupJobs(g.Name) {
		if j.PlanMissed != nil && j.PlanMissed.Group != "" {
			j.PlanMissed = nil
		}
	}
}

// groupWindowOver: the window that from lies in, of the wave of one of the machines of g
// that are still to cut over, is over: in words, "" when none is. m.mu held.
func (m *Manager) groupWindowOver(g *AppGroup, from, now time.Time) string {
	for _, j := range m.groupJobs(g.Name) {
		if j.State != "done" && m.windowPassed(j, from, now) {
			return "the cutover window of wave " + j.Wave + " is over"
		}
	}
	return ""
}

// groupWaveHeld: why the planned cutover of a group waits for the wave of
// one of its machines that are still to cut over ("" = it does not).
// m.mu held.
func (m *Manager) groupWaveHeld(g *AppGroup) string {
	for _, j := range m.groupJobs(g.Name) {
		if j.State == "done" || j.Wave == "" {
			continue
		}
		if why := m.waveHeld(j); why != "" {
			return why
		}
	}
	return ""
}

// groupTierJobs: the machines of one tier that take part, by name. m.mu held.
func (m *Manager) groupTierJobs(c *GroupCut, tier int) (ids []string) {
	for id, mem := range c.Members {
		if mem.Out == "" && mem.Tier == tier {
			if m.Jobs[id] == nil {
				mem.Out = "the machine was removed from hcimig"
				continue
			}
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(a, b int) bool { return c.Members[ids[a]].Name+ids[a] < c.Members[ids[b]].Name+ids[b] })
	return ids
}

// tookOff: the machines whose new VMs had been started and were powered off again when
// the cutover was given up.
func (c *GroupCut) tookOff() (names []string) {
	for _, mem := range c.Members {
		if mem.VMOff != nil {
			names = append(names, mem.Name)
		}
	}
	sort.Strings(names)
	return names
}

// skipped: the machines whose new VMs were started and which a person chose not to wait for.
func (c *GroupCut) skipped() (names []string) {
	for _, mem := range c.Members {
		if mem.Skip && mem.Out == "" {
			names = append(names, mem.Name)
		}
	}
	sort.Strings(names)
	return names
}

// groupActive: the machines that take part, by tier and name. m.mu held.
func (m *Manager) groupActive(c *GroupCut) (ids []string) {
	for t := 1; t <= c.Tiers; t++ {
		ids = append(ids, m.groupTierJobs(c, t)...)
	}
	return ids
}

func (m *Manager) groupLog(g *AppGroup, level, ph, msg string, f trace.F) {
	if f == nil {
		f = trace.F{}
	}
	f["app_group"] = g.Name
	if g.Cut != nil {
		f["run"] = g.Cut.ID
	}
	_ = ph // the manager's own log has no phases; kept for the callers' words
	m.tr.Event(level, "group.cutover", "application group "+g.Name+": "+msg, f)
}

// groupPoke moves j's group on when something it may wait for happened to
// j (a final copy ended, a source said its word): the scheduler's round
// would do the same some seconds later. m.mu held.
func (m *Manager) groupPoke(j *Job) {
	if g := m.AppGroups[j.AppGroup]; g != nil && g.Cut.active() && g.Cut.Members[j.ID] != nil {
		m.groupStep(g)
	}
}

// groupStep moves a group's cutover on as far as it can go now. m.mu held.
func (m *Manager) groupStep(g *AppGroup) {
	c := g.Cut
	if c.stepping {
		return // a step of this group led here (a word that came while it told a source)
	}
	c.stepping = true
	defer func() { c.stepping = false }()
	was, _ := json.Marshal(c)
	defer func() {
		if now, _ := json.Marshal(c); !bytes.Equal(was, now) {
			m.save()
		}
	}()
	before := c.Phase + fmt.Sprint(c.Tier, c.Hold != nil)
	for i := 0; i < 2*appGroupMaxTier+8 && c.active(); i++ {
		was := c.Phase + fmt.Sprint(c.Tier, c.Hold != nil)
		if c.Hold != nil {
			m.groupHeld(g)
		} else {
			switch c.Phase {
			case "copies-before":
				m.groupCopiesBefore(g)
			case "final-copies":
				m.groupFinalCopies(g)
			case "waiting":
				m.groupWaiting(g)
			case "sources-off", "starting":
				if m.groupTellLost(g) {
					break // it is not known yet whether a source has its order
				}
				if c.Phase == "starting" {
					m.groupStarting(g)
				} else {
					m.groupSourcesOff(g)
				}
			case "giving-up", "going-back":
				m.groupGivingUp(g)
			}
		}
		if c.Phase+fmt.Sprint(c.Tier, c.Hold != nil) == was {
			break // nothing more can be done in this round
		}
	}
	_ = before
}

func (m *Manager) groupSetTier(c *GroupCut, phase string, tier int) {
	now := time.Now()
	c.Phase, c.Tier, c.TierSince = phase, tier, &now
}

// groupEnd closes a cutover. m.mu held.
func (m *Manager) groupEnd(g *AppGroup, phase, why string) {
	c := g.Cut
	c.unhold()
	now := time.Now().UTC()
	c.Phase, c.Why, c.Ended, c.Tier = phase, why, &now, 0
	m.save()
}

// groupNotStarted ends a cutover before anything was changed. m.mu held.
func (m *Manager) groupNotStarted(g *AppGroup, why string) {
	for _, id := range m.groupActive(g.Cut) {
		m.Jobs[id].logStep(trace.Warn, "group.cutover", trace.PhFail, fmt.Sprintf("the cutover of application group %s did not start: %s. Nothing was changed: no source was shut down or disconnected, no new VM was switched or started. "+
			"Start the group's cutover again when the cause is removed", g.Name, why), trace.F{"app_group": g.Name})
	}
	m.groupLog(g, trace.Warn, trace.PhFail, "the cutover did not start: "+why+". Nothing was changed", nil)
	m.groupEnd(g, "not-started", why)
}

// lastGoodCopySince: the job's last pass is an ordinary copy that started
// at or after t and ended well.
func lastGoodCopySince(j *Job, t time.Time) *Pass {
	if n := len(j.Passes); n > 0 {
		if p := &j.Passes[n-1]; p.OK && !p.Final && !p.Start.Before(t.Add(-time.Second)) {
			return p
		}
	}
	return nil
}

// groupCopiesBefore (step 2): the copies a single cutover would run first, for
// every machine, while all sources keep working. The machines have them at
// the same time: one that was through early and waited for the slowest is
// copied once more with the others, before the first source goes off, and not
// after that (groupFreshAgain). m.mu held.
func (m *Manager) groupCopiesBefore(g *AppGroup) {
	c := g.Cut
	now := m.now()
	all := true
	for _, id := range m.groupActive(c) {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.CaughtUp {
			continue
		}
		if m.groupCopyHeld(g, j, mem, now) {
			all = false
			continue
		}
		if mem.CopyAsked == nil {
			if mem.Held != "" && m.groupReaderWaits(g, j, mem, now) {
				if !c.active() {
					return
				}
				all = false
				continue
			}
			n := m.nextRound(j, c.Asked, m.groupFinalUntil(c, j), now)
			// A copy asked for before that has not begun is made now. Left in
			// the line it would begin while another tier's sources are off,
			// and this machine's final copy would be refused for it.
			if n.what == "" && !copyStands(j) {
				mem.CaughtUp, mem.CopyAsked = true, &now
				continue
			}
			if !m.groupCopyFirst(g, j, mem, n, now) {
				return
			}
			all = false
			continue
		}
		p := lastGoodCopySince(j, *mem.CopyAsked)
		if j.State == "failed" && mem.CopyFailed == nil {
			// Said at once on the group's page (groupCutDetail), and the
			// group is held for a person when it does not pass by itself.
			mem.CopyFailed = &now
			m.groupLog(g, trace.Warn, trace.PhFail, fmt.Sprintf("the copy before the cutover failed on %s: %s", j.Name, truncRunes(j.Detail, 200)), trace.F{"job": j.ID})
		} else if j.State != "failed" {
			mem.CopyFailed = nil
		}
		if m.groupCopyStuck(g, j, mem, now) {
			return
		}
		switch {
		case j.State == "failed" && (j.RetryAt == nil || now.Sub(*mem.CopyFailed) >= holdAfter(g) || now.Sub(stuckFrom(c, j, mem)) >= holdAfter(g)):
			// The hold time counts the time without progress, not only
			// the time since this failure: an automatic try in between
			// does not start it again.
			// Not tried again by itself, or not within the group's set
			// time: a person decides (try again, without it, or give up).
			text := "its copy before the cutover failed: " + truncRunes(j.Detail, 300)
			if j.RetryAt != nil {
				text += fmt.Sprintf(" (failing for %s; hcimig tries again at %s by itself)", durWords(now.Sub(*mem.CopyFailed).Seconds(), nil), clockAt(*j.RetryAt))
			}
			m.groupHold(g, "copy-failed", j, text, []string{"retry", "start-good", "give-up"})
			return
		case j.State == "syncing" || copyStands(j) || j.State == "failed" && j.RetryAt != nil:
			all = false // (one that waits is started by what it waits for)
		case j.State == "synced" && p != nil && p.RecordMissed > 0:
			m.groupNotStarted(g, fmt.Sprintf("the copy before it repaired blocks of %s that the source's record of changes had missed, so its final copy would now compare the whole disks %s. To go ahead that way, start the group's cutover again", j.Name, m.finalHeld(j)))
			return
		case j.State == "synced" && p != nil && m.lastLeftNoRecord(j):
			mem.CopyAsked = nil // one more copy, which mostly leaves a record (norecord.go)
			all = false
		case j.State == "synced" && p != nil:
			mem.CaughtUp = true
		default:
			// Asked for, and neither running nor in line (the collector
			// or the agent was being updated): asked again.
			if now.Sub(*mem.CopyAsked) > groupReask {
				mem.CopyAsked = nil
			}
			all = false
		}
	}
	if len(m.groupActive(c)) == 0 {
		m.groupNotStarted(g, "none of its machines is left in hcimig")
		return
	}
	if m.groupSignIn(g) { // known before a final copy: nobody may be looking at the group's page
		return
	}
	waits := ""
	for _, id := range m.groupActive(c) {
		// The others' sources would stand still meanwhile.
		if why := m.destWaits(m.Jobs[id]); why != "" {
			all, waits = false, fmt.Sprintf(" (%s: %s)", m.Jobs[id].Name, why)
		} else if !m.platAnswered(m.Jobs[id]) {
			all = false // its platform is being asked (platanswer.go)
		}
	}
	if !all {
		if now.Sub(c.Asked) > groupCopiesBeforeMax {
			m.groupNotStarted(g, fmt.Sprintf("the copies before it did not finish within %s%s", durWords(groupCopiesBeforeMax.Seconds(), nil), waits))
		}
		return
	}
	for _, id := range m.groupActive(c) {
		if j := m.Jobs[id]; m.windowPassed(j, c.Asked, now) {
			m.groupNotStarted(g, "the copies before it were not finished in time: the cutover window of wave "+j.Wave+" is over")
			return
		} else if why := m.longFinal(j); why != "" {
			m.groupNotStarted(g, "on "+j.Name+": "+why+". To go ahead that way, start the group's cutover again")
			return
		}
	}
	if !m.groupHeldBy(c) && m.groupFreshAgain(g, now) || !c.active() {
		return
	}
	for _, id := range m.groupActive(c) {
		// One of these copies has found it out. Until 2026-12-24 the machine
		// was refused when its turn came, with the tiers before it off.
		if j := m.Jobs[id]; m.toDecide(j) != "" {
			m.groupNotStarted(g, "on "+j.Name+": "+truncRunes(m.toDecide(j), 400))
			return
		}
	}
	if m.groupReadersWait(g, now) || !c.active() {
		return
	}
	m.groupSetTier(c, "final-copies", c.Tiers)
	m.groupLog(g, trace.Info, trace.PhOK, fmt.Sprintf("every machine has a fresh copy: the final copies start now, tier %d first (reverse start order)", c.Tiers), nil)
}

// groupFinalUntil: until when the final copies of a group's cutover may start,
// as far as j says. m.mu held.
func (m *Manager) groupFinalUntil(c *GroupCut, j *Job) time.Time {
	until := c.Asked.Add(groupCopiesBeforeMax)
	if w := m.Waves[j.Wave]; w != nil && w.WindowEnd != nil && w.WindowEnd.Before(until) && !c.Asked.After(*w.WindowEnd) && (w.WindowStart == nil || !c.Asked.Before(*w.WindowStart)) {
		until = *w.WindowEnd
	}
	return until
}

// groupCopyFirst orders the copy n of a machine before the group's final
// copies. Reports whether the group's cutover goes on. m.mu held.
func (m *Manager) groupCopyFirst(g *AppGroup, j *Job, mem *GroupMember, n roundNext, now time.Time) bool {
	compare := n.what == "compare"
	if compare {
		j.AuditNext = true
	}
	if err := m.startPass(j, false); err != nil {
		if compare {
			j.AuditNext = false
		}
		m.groupNotStarted(g, fmt.Sprintf("the copy before the cutover could not be started on %s (%v)", j.Name, err))
		return false
	}
	mem.CopyAsked, mem.CaughtUp = &now, false
	what := "what the source wrote since its last copy is copied first"
	switch {
	case compare:
		what = m.notTrustedWhy(j) + ": the whole disk is compared first"
	case n.disks:
		what = "no copy has " + strings.Join(j.DisksToCome, ", ") + " yet: it is copied first"
	case n.no > 1:
		what = fmt.Sprintf("what the source wrote in the %s since its last copy began%s is copied as well (round %d)", roundMin(n.since), leftWords(n.left), n.no)
	}
	j.logStep(trace.Info, "group.copy-before", trace.PhStart, fmt.Sprintf("before the cutover of application group %s: %s, while the source keeps running. The final copies of the group start when every machine is this far", g.Name, what), trace.F{"app_group": g.Name, "compare": compare, "round": n.no, "left_s": int64(n.left.Seconds())})
	return true
}

// groupFreshAgain: every machine has had its copies. Those whose last one is
// not fresh any more, because the others took longer, are copied again now,
// all together and with every source still serving: once the first source is
// off, the application is down, and a copy of what another machine wrote
// meanwhile would be time added to that. Until 2026-12-24 a machine was
// looked at once, and the database got its second copy with the web servers
// off already. Reports whether it ordered copies. m.mu held.
func (m *Manager) groupFreshAgain(g *AppGroup, now time.Time) bool {
	c, again := g.Cut, []string{}
	for _, id := range m.groupActive(c) {
		j, mem := m.Jobs[id], c.Members[id]
		n := m.nextRound(j, c.Asked, m.groupFinalUntil(c, j), now)
		if n.what == "" {
			continue
		}
		if !m.groupCopyFirst(g, j, mem, n, now) {
			return true
		}
		again = append(again, j.Name)
	}
	if len(again) == 0 {
		return false
	}
	m.groupLog(g, trace.Info, trace.PhStart, "every machine has had its copy, and some had it long before the last one: "+strings.Join(again, ", ")+" copied again, while every source keeps working", trace.F{"again": again})
	return true
}

// groupStartFinal starts one machine's cutover inside the group: as the
// machine's own Cut over would, and its end waits for the group
// (groupHolding). m.mu held.
func (m *Manager) groupStartFinal(g *AppGroup, j *Job, mem *GroupMember) {
	now, c := time.Now(), g.Cut
	mem.Ahead = c.Phase == "final-copies" && (mem.Tier < c.Tier || !c.turnsBegan() && len(m.groupActive(c)) > 1 && m.canRunAhead(j))
	mem.FinalAsked, mem.Err = &now, ""
	mem.Moment, mem.MomentHow, mem.MomentLate, mem.MomentAtEnd = nil, "", false, false
	mem.Turn, mem.TurnWaits, mem.TurnHeard, mem.turnSent = nil, 0, 0, time.Time{}
	m.cancelRetry(j, "the cutover of its application group")
	err := cutoverCanStart(j)
	if err == nil {
		err = m.startCutover(j)
	}
	if err != nil {
		mem.Err = "its cutover could not be started: " + err.Error()
		j.logStep(trace.Warn, "group.cutover", trace.PhFail, fmt.Sprintf("this machine's cutover in application group %s could not be started: %v", g.Name, err), trace.F{"app_group": g.Name})
	}
}

// sourceSettled: nothing more is awaited from this machine's source before
// the next tier's final copies may start: it is confirmed off (or off the
// network) where that is done before the final copy, and elsewhere its
// final copy was asked for. One that an earlier cutover had taken off may run
// again (stillOurs): the word on this final copy counts. m.mu held.
func (m *Manager) sourceSettled(j *Job, mem *GroupMember) bool {
	if mem.FinalAsked == nil {
		return false
	}
	if memberFailed(mem, j) || j.GroupWait != nil {
		return true
	}
	src := m.Nodes[j.SourceNode]
	switch {
	case shutdownFirst(j, src):
		return j.SrcOffFirst && j.SrcOffFinal != ""
	case disconnectFirst(j, src):
		return j.SrcNetOffFirst && j.SrcOffFinal != ""
	}
	return true
}

// momentTaken: the moment of mem's final copy is taken (or not waited for
// any more), so that the tier behind it may have its final copies. m.mu
// held.
func (m *Manager) momentTaken(g *AppGroup, j *Job, mem *GroupMember, now time.Time) bool {
	if mem.FinalAsked == nil {
		return false
	}
	// Waited for from the start of its final copy, or from its turn where
	// that came later (groupahead.go).
	from, wait := finalBegan(j), momentWaitOf(mem)
	if mem.Turn != nil && mem.Turn.After(from) {
		from = *mem.Turn
	}
	switch {
	case mem.Moment != nil || mem.MomentLate || memberFailed(mem, j) || j.GroupWait != nil:
		return true
	case shutdownFirst(j, m.Nodes[j.SourceNode]) || disconnectFirst(j, m.Nodes[j.SourceNode]):
		return true // its going off is the moment (sourceSettled)
	case j.State != "cutover":
		// Its final copy does not run: it waits for its next try (a backup
		// was at work on it), or for its source or collector. Nothing of
		// it is copied yet, so what is behind it waits as well; the group
		// is held when it takes too long.
		return false
	case wait <= 0 || now.Sub(from) >= wait:
		mem.MomentLate = true
		if mem.Tier > 1 { // no tier is behind the first
			j.logStep(trace.Warn, "group.moment", trace.PhSkip, fmt.Sprintf("its source did not report the point in time of its final copy within %s (its writes paused, its shadow copy or snapshot made): the final copies of tier %d of application group %s start without it",
				durWords(wait.Seconds(), nil), mem.Tier-1, g.Name), trace.F{"app_group": g.Name, "tier": mem.Tier})
			m.groupLog(g, trace.Warn, trace.PhSkip, momentLateText(j, mem), trace.F{"job": j.ID, "tier": mem.Tier})
		}
		return true
	}
	return false
}

// momentWaitOf: how long the word of mem's moment is waited for: as long as a
// final copy may take where it comes at the end of one, or after its turn.
func momentWaitOf(mem *GroupMember) time.Duration {
	if mem.MomentAtEnd || mem.Ahead {
		return groupHoldAfter
	}
	return groupMomentWait
}

// finalBegan: when the final copy of j that runs was started.
func finalBegan(j *Job) time.Time {
	if n := len(j.Passes); n > 0 && j.Passes[n-1].Final {
		return j.Passes[n-1].Start
	}
	return time.Time{}
}

// momentLateText: what the group says of a machine whose moment is not known.
func momentLateText(j *Job, mem *GroupMember) string {
	return fmt.Sprintf("%s: its source did not report the point in time of its final copy within %s, so the final copies of tier %d and below were started without it. Its data can be newer than theirs: check whether it has records that they do not", j.Name, durWords(momentWaitOf(mem).Seconds(), nil), mem.Tier-1)
}

// groupMoment takes the moment of a member's final copy (moments.go). m.mu
// held.
func (m *Manager) groupMoment(j *Job, at time.Time, how string) {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return
	}
	mem := g.Cut.Members[j.ID]
	if mem == nil || mem.Out != "" || mem.FinalAsked == nil || mem.Moment != nil {
		return
	}
	mem.Moment, mem.MomentHow = &at, how
	j.logStep(trace.Info, "group.moment", trace.PhOK, fmt.Sprintf("tier %d of application group %s: this machine's final copy holds its data as of %s (%s)", mem.Tier, g.Name, clockAtMS(at), how),
		trace.F{"app_group": g.Name, "tier": mem.Tier, "at": at, "how": how})
	m.groupPoke(j)
}

// clockAtMS: a moment to the tenth of a second (the moments of a group's
// tiers are seconds apart): "21:07:22.4 UTC". (It was clockAt with ".4"
// after the zone, which lost the seconds: "21:07 UTC.4", the lab, release
// 141.)
func clockAtMS(t time.Time) string {
	l := showZone()
	lt := t.In(l)
	return lt.Format("15:04:05") + fmt.Sprintf(".%d", lt.Nanosecond()/1e8) + " " + ZoneLabel(l, t)
}

// tierMoments says the moments of one tier, for the group's record.
func (m *Manager) tierMoments(c *GroupCut, tier int) string {
	var l []string
	for _, id := range m.groupTierJobs(c, tier) {
		mem := c.Members[id]
		switch {
		case mem.Moment != nil:
			l = append(l, fmt.Sprintf("%s: %s at %s", mem.Name, momentHowText(mem.MomentHow), clockAtMS(*mem.Moment)))
		case mem.MomentLate:
			l = append(l, mem.Name+": not reported in time")
		default:
			if j := m.Jobs[id]; j != nil && (j.SrcOffFirst || j.SrcNetOffFirst) {
				l = append(l, mem.Name+": "+map[bool]string{true: j.switchedOff(), false: "off the network"}[j.SrcOffFirst]+" before its final copy")
			}
		}
	}
	return strings.Join(l, "; ")
}

// groupFinalCopies (step 3): the final copies, tier by tier in reverse
// start order. m.mu held.
func (m *Manager) groupFinalCopies(g *AppGroup) {
	c := g.Cut
	if m.groupCheckHold(g) {
		return
	}
	if c.Tier < 1 {
		m.groupSetTier(c, "waiting", 0)
		return
	}
	now := time.Now()
	if m.groupSends(g, now) {
		m.groupCheckHold(g) // one of them may not have started
		return
	}
	// When the last final copy from each source host was started.
	last := map[string]time.Time{}
	for id, mem := range c.Members {
		if j := m.Jobs[id]; j != nil && mem.FinalAsked != nil {
			if k := turnKey(m.Nodes[j.SourceNode]); k != "" && mem.FinalAsked.After(last[k]) {
				last[k] = *mem.FinalAsked
			}
		}
	}
	start := func(j *Job, mem *GroupMember) bool {
		k := turnKey(m.Nodes[j.SourceNode])
		if k != "" && !last[k].IsZero() && now.Sub(last[k]) < groupStagger {
			return false // its host's last final copy started a moment ago
		}
		m.groupStartFinal(g, j, mem)
		if k != "" {
			last[k] = now
		}
		return true
	}
	settled := true
	for _, id := range m.groupTierJobs(c, c.Tier) {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.FinalAsked == nil && !start(j, mem) {
			settled = false
			continue
		}
		m.groupTurn(j, mem, now)
		if !m.sourceSettled(j, mem) || !m.momentTaken(g, j, mem, now) {
			settled = false
		}
	}
	if m.groupCheckHold(g) {
		return
	}
	if settled {
		moments := m.tierMoments(c, c.Tier)
		if moments != "" {
			moments = " (" + moments + ")"
		}
		if c.Tier > 1 {
			m.groupLog(g, trace.Info, trace.PhOK, fmt.Sprintf("tier %d: its final copies have their point in time%s and its sources are as chosen; tier %d is next", c.Tier, moments, c.Tier-1), nil)
		} else if moments != "" {
			m.groupLog(g, trace.Info, trace.PhOK, "tier 1: its final copies have their point in time"+moments, nil)
		}
		m.groupSetTier(c, "final-copies", c.Tier-1)
	}
}

// groupWaiting (step 4): until every machine is ready. m.mu held.
func (m *Manager) groupWaiting(g *AppGroup) {
	c := g.Cut
	if m.groupCheckHold(g) {
		return
	}
	ids := m.groupActive(c)
	if len(ids) == 0 {
		m.groupEnd(g, "not-started", "no machine is left in this cutover")
		return
	}
	for _, id := range ids {
		if m.Jobs[id].GroupWait == nil {
			return
		}
	}
	if m.groupSignIn(g) {
		return
	}
	if m.groupServicesFresh(c, ids) {
		return // the answers are on their way
	}
	m.groupSetTier(c, "sources-off", c.Tiers)
	m.groupLog(g, trace.Info, trace.PhOK, fmt.Sprintf("every machine is ready (%d): the sources are told what was chosen for them, tier %d first, then the new VMs are started from tier 1", len(ids), c.Tiers), nil)
}

// groupNoSignIn: the first of ids whose platform cannot be asked to start its new VM, as
// while nobody is signed in to it (the manager was restarted, and keeps no password). The
// sources of the group would go off, and nothing would take over. m.mu held.
func (m *Manager) groupNoSignIn(ids []string) (*Job, string) {
	for _, id := range ids {
		if why := m.platLocked(m.Jobs[id]); why != "" {
			return m.Jobs[id], why
		}
		if _, err := m.starterOf(m.Jobs[id]); err != nil {
			return m.Jobs[id], err.Error()
		}
	}
	return nil, ""
}

// groupServicesFresh asks the sources whose services were stopped, all at
// once and before the first of the group is told to go off, whether they are
// stopped still (servicesFresh), and reports whether an answer is awaited.
// m.mu held.
func (m *Manager) groupServicesFresh(c *GroupCut, ids []string) (wait bool) {
	for _, id := range ids {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.svcAsked.Before(j.GroupWait.Since) || time.Since(mem.svcAsked) > groupReadyAgain {
			mem.svcAsked = time.Now()
			m.servicesAsk(j, false)
		}
		wait = m.servicesAwaited(j) || wait
	}
	return wait
}

// holdAfter: how long ready machines wait for the rest.
func holdAfter(g *AppGroup) time.Duration {
	if g.HoldAfterMin > 0 {
		return time.Duration(g.HoldAfterMin) * time.Minute
	}
	return groupHoldAfter
}

// groupCheckHold holds the cutover when a machine failed for good, or when
// machines that are ready have waited too long for the rest (step 5).
// Reports whether it is held. m.mu held.
func (m *Manager) groupCheckHold(g *AppGroup) bool {
	c := g.Cut
	if c.Hold != nil {
		return true
	}
	ids := m.groupActive(c)
	var late []string
	for _, id := range ids {
		j, mem := m.Jobs[id], c.Members[id]
		if j.GroupWait != nil {
			if why := m.servicesRanAgain(j); why != "" {
				// What they write is on no copy: this machine has its final
				// copy again before anything of the group is started.
				m.groupUnready(g, j, "the services stopped for its final copy ran again on the source")
				j.Detail, mem.Err = why, why
				j.failStep("source.services")
				j.logStep(trace.Warn, "source.services", trace.PhFail, why, trace.F{"app_group": g.Name})
			}
		}
		if memberFailed(mem, j) {
			text := mem.Err
			if text == "" {
				text = truncRunes(j.Detail, 300)
				if j.State != "failed" {
					text = "its cutover did not go on: the machine's log says why"
				}
			}
			m.groupHold(g, "member-failed", j, text, []string{"retry", "start-good", "give-up"})
			return true
		}
		if j.GroupWait == nil {
			late = append(late, j.Name)
		}
	}
	if c.FirstReady != nil && len(late) > 0 && time.Since(*c.FirstReady) > holdAfter(g) {
		text := fmt.Sprintf("not ready %s after the first machine was: %s", durWords(holdAfter(g).Seconds(), nil), strings.Join(late, ", "))
		m.groupHold(g, "too-long", nil, text, []string{"retry", "start-good", "give-up"})
		return true
	}
	return false
}

// holdWaits: what the cutover is held for still works by itself, and the hold ends with
// it: to try again is to wait longer.
func holdWaits(why string) bool { return why == "too-long" || why == "copy-stuck" || why == "not-up" }

// choiceWords: a held cutover's choices, as the buttons on the group's page are called.
func (c *GroupCut) choiceWords(why string, choices []string) string {
	var out []string
	for _, x := range choices {
		switch {
		case x == "retry" && holdWaits(why):
			x = "Wait longer"
		case x == "retry":
			x = "Try again"
		case x == "start-good" && c.Phase == "starting":
			x = "Go on without waiting for it"
		case x == "start-good" && why == "not-off":
			x = "Go on without it"
		case x == "start-good":
			x = "Start the ones that are good"
		case x == "give-up":
			x = "Give up this cutover"
		}
		out = append(out, x)
	}
	return strings.Join(out, ", ")
}

// groupSignIn holds the group when the platform of one of its new VMs needs a person first. m.mu held.
func (m *Manager) groupSignIn(g *AppGroup) bool {
	j, why := m.groupNoSignIn(m.groupActive(g.Cut))
	if j == nil {
		return false
	}
	m.groupHold(g, "sign-in", j, "its new VM cannot be started now: "+why+". No source of the group goes off before that; the cutover then goes on by itself", []string{"give-up"})
	if c := m.connOf(j); c != nil {
		g.Cut.Hold.Card = c.Name
	}
	return true
}

// groupHold holds the cutover for a person. m.mu held.
func (m *Manager) groupHold(g *AppGroup, why string, j *Job, text string, choices []string) {
	c := g.Cut
	h := &GroupHold{At: m.now().UTC(), Why: why, Text: text, Choices: choices}
	if j != nil {
		h.Job, h.Name = j.ID, j.Name
	}
	c.Hold = h
	if len(c.Holds) < 50 {
		c.Holds = append(c.Holds, GroupHoldSpan{At: h.At, Why: why, Name: h.Name, Text: truncRunes(text, 300)})
	}
	who := ""
	if j != nil {
		who = j.Name + ": "
	}
	started := 0 // not the one that is held in its start: it does not run
	for id, mem := range c.Members {
		if o := m.Jobs[id]; mem.Started != nil || o != nil && o.State == "done" {
			started++
		}
	}
	state := "No new VM of the group was started"
	if started > 0 {
		state = fmt.Sprintf("New VMs of the group started so far: %d. The others wait", started)
	}
	do := ". Choose on the group's page: " + c.choiceWords(why, choices)
	switch why {
	case "not-off": // the text says that no source comes back before
		state, do = strings.TrimPrefix(do, ". "), ""
	case "sign-in":
		do = "" // the text says it
	}
	msg := fmt.Sprintf("the cutover waits for a person: %s%s. %s%s", who, text, state, do)
	m.groupLog(g, trace.Warn, trace.PhFail, msg, trace.F{"why": why, "job": h.Job})
	switch why {
	case "too-long", "copy-stuck", "not-up", "not-off", "sign-in": // the others are told with the machine's own row
		m.notifyPush(notifyEvent{Kind: "group.held", Category: "problem", At: h.At, Group: g.Name,
			Text: fmt.Sprintf("Application group %s: its cutover waits for you: %s%s. %s%s", g.Name, who, text, state, do)})
	}
	for _, id := range m.groupActive(c) {
		if o := m.Jobs[id]; o.GroupWait != nil || o == j {
			o.logStep(trace.Warn, "group.hold", trace.PhFail, fmt.Sprintf("the cutover of application group %s waits for a person: %s%s. %s", g.Name, who, text, state), trace.F{"app_group": g.Name, "why": why})
		}
	}
	m.save()
}

// groupHeld: a held cutover goes on by itself when what held it is over
// (the machine it waited for is ready, started or up after all). m.mu held.
func (m *Manager) groupHeld(g *AppGroup) {
	c, h := g.Cut, g.Cut.Hold
	clear := false
	switch h.Why {
	case "member-failed":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		clear = j == nil || mem == nil || mem.Out != "" || !memberFailed(mem, j)
	case "too-long":
		clear = true
		for _, id := range m.groupActive(c) {
			if m.Jobs[id].GroupWait == nil {
				clear = false
			}
		}
	case "sign-in":
		j, why := m.groupNoSignIn(m.groupActive(c))
		clear = j == nil
		if c.Phase == "copies-before" && m.now().Sub(c.Asked) > groupCopiesBeforeMax {
			// Nobody expects a cutover any more that began when somebody signed in for another reason.
			if j != nil {
				why = " (" + j.Name + ": " + why + ")"
			}
			m.groupNotStarted(g, "it had to wait for a sign-in and did not begin within "+durWords(groupCopiesBeforeMax.Seconds(), nil)+why)
			return
		}
	case "copy-failed", "copy-stuck":
		// Over when a person answers (retry, start-good, give-up), when
		// the member is left out, or when its copy really goes on: it
		// moved data after the hold, or it is done. A pass that starts
		// again (the manager's automatic try, the reader's pass taken up
		// again) is not that (the lab, release 142: such a restart lifted
		// the hold 78 s after it was raised). A copy that gives up while
		// held keeps the group held, now as a failed one.
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		clear = j == nil || mem == nil || mem.Out != "" || mem.CaughtUp || j.State == "synced" || j.MovedAt != nil && j.MovedAt.After(h.At)
		if !clear && j.State == "failed" && h.Why == "copy-stuck" {
			h.Why = "copy-failed"
			h.Text = "its copy before the cutover failed: " + truncRunes(j.Detail, 300)
		}
	case "source-held", "start-failed", "went-back":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		clear = j == nil || mem == nil || mem.Skip || mem.Out != "" || j.State == "done" || j.busy != ""
		if !clear && h.Why == "source-held" && j.SourceHold == nil {
			// It waited for the word that its services stay stopped, and they
			// run again: nothing starts by itself any more.
			if why := m.groupBehind(j); why != "" {
				h.Why, h.Text = "start-failed", why
			}
		}
	case "not-up":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		if j == nil || mem == nil || mem.Skip || mem.Out != "" {
			clear = true
		} else if up, _ := m.memberUp(g, j, mem, time.Now()); up {
			clear = true
		}
	case "not-off":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		clear = j == nil || mem == nil || mem.Out != "" || mem.VMOff != nil || j.busy == "" && !groupMayRun(j)
		if !clear && j.busy == "" {
			m.groupMemberOff(g, j, mem, groupOffHeld)
		}
	}
	if clear {
		c.unhold()
		m.groupLog(g, trace.Info, trace.PhOK, "what held the cutover is over: it goes on", trace.F{"why": h.Why, "job": h.Job})
	}
}

// offWaitFor: how long a source's word is waited for after it was told.
func (m *Manager) offWaitFor(j *Job) time.Duration {
	if src := m.Nodes[j.SourceNode]; src != nil && src.Machine != nil {
		if p := src.Machine.Platform; p == "linux" || p == "windows" {
			return AgentWordWait
		}
	}
	return SourceOffWait
}

// groupSourcesOff (step 6, first half): the sources are told what was
// chosen for them, tier by tier in reverse start order; a tier's word is
// waited for before the next is told. A source that does not answer is
// not waited for longer than a single cutover waits; the start of its new
// VM then holds it back as it always does (Job.SourceHold). m.mu held.
func (m *Manager) groupSourcesOff(g *AppGroup) {
	c := g.Cut
	if c.Tier < 1 {
		m.groupSetTier(c, "starting", 1)
		m.groupLog(g, trace.Info, trace.PhOK, "the sources are told; the new VMs start now, tier 1 first", nil)
		return
	}
	now := time.Now()
	through := true
	for _, id := range m.groupTierJobs(c, c.Tier) {
		j, mem := m.Jobs[id], c.Members[id]
		w := j.GroupWait
		if w == nil {
			continue
		}
		if !w.ToldSet {
			if w.ToldSet = true; m.servicesBar(j) != "" {
				// The services stopped for its final copy were started again while the tiers
				// before it went off: it is the machine in use, and its new VM is not started
				// from that copy (servicesStop).
				continue
			}
			w.Told = m.sourceOff(j, m.Nodes[j.SourceNode])
			mem.OffAsked = &now
			if w.Told {
				through = false
			}
			continue
		}
		if m.groupWordAwaited(j, mem, now) {
			through = false
		}
	}
	if through {
		m.groupSetTier(c, "sources-off", c.Tier-1)
	} else {
		m.save()
	}
}

// groupTellLost: this manager was started again while the sources of g were told to go off or
// after that. What is known of a source that said so is in its GroupWait. Another one that
// still reports is told again by itself (toldLost): its order may have been lost with this
// manager's memory, and its new VM would come up beside it. Reports whether that is still open:
// a source that went off is silent, and for as long as one may take to find this manager
// again nothing says which of the two it is. One that is in use again (usedAgain) is left on:
// its new VM is not started beside it. m.mu held.
func (m *Manager) groupTellLost(g *AppGroup) (open bool) {
	now := time.Now()
	for _, id := range m.groupActive(g.Cut) {
		j, mem := m.Jobs[id], g.Cut.Members[id]
		w, src := j.GroupWait, m.Nodes[j.SourceNode]
		if w == nil || !w.Told || w.Off || w.Starting || mem.StartAsked != nil || src == nil || j.CutSrc == "" || !j.srcToldAt.IsZero() || !j.srcOffAt.IsZero() {
			continue
		}
		if m.toldLost(j, now) {
			if m.servicesBar(j) != "" {
				w.Told, j.CutSrc = false, "" // it did not go off, and is not told to: groupBehind says why
				m.save()
				continue
			}
			if m.usedAgain(j, finalFrom(j)) {
				continue
			}
			j.logStep(trace.Info, "power.source-off", trace.PhStart, "the manager was started again after the source was told to go off, and the hcimig that was told still reports: it is told again", trace.F{"app_group": g.Name})
			w.Told = m.sourceOff(j, src)
			mem.OffAsked = &now
		} else if now.Before(m.upSince.Add(offOrderTime + srcHeardWait)) {
			open = true
		}
	}
	return open
}

func tierWait(g *AppGroup) time.Duration {
	if g.TierWaitSec > 0 {
		return time.Duration(g.TierWaitSec) * time.Second
	}
	return groupTierWait
}

// reportsUp: the new VM of j says itself when its system is up, also where the platform's
// tools do not: the program that reports from its first start was put into it, its code
// stands, and the boot image reached this manager from the network in which the system
// comes up. While that is missing it is not up, however long its VM has been running. The
// next tier was started two minutes after a database that stood still at its start, because
// "nothing on this destination says when its system is up" (the lab, 27 December). m.mu held.
func (m *Manager) reportsUp(j *Job) bool {
	n := m.Nodes[j.Receiver]
	if j.Check == nil || j.NewLook == nil || !j.NewLook.Placed || j.ToolsKey == nil || n == nil || n.Remote == "" || j.VMCardsOff != nil || m.elsewhere(j) != "" {
		return false
	}
	ips := m.renewed(j, m.cutIPs(j))
	for _, a := range ips {
		if ip := inventory.PlainAddr(a); m.fromNet(j, ip) || m.leaseEnds(j, ip) || m.leaseWord(j, ip) != "" {
			return true // on that network, or it asks there for an address of its own
		}
	}
	return len(ips) == 0
}

// notSaidUp: what is waited for of a machine whose system has not said that it started,
// where something can say it; "" otherwise. m.mu held.
func (m *Manager) notSaidUp(j *Job) string {
	switch r := j.Check.row(rowUp); {
	case j.Tools == "running" || r != nil && r.State == rowChecked || j.Check != nil && j.Check.Person != nil:
		return ""
	case j.Tools == "waiting":
		return "its system has not said that it started (the platform's guest tools do not answer yet): look at its console"
	case m.reportsUp(j):
		return "its system has not said that it started (it reports from its first start itself): look at its console"
	}
	return ""
}

// saysOfStart: the finding that Why names is about the start of the new VM or of its system.
func (c *AfterCheck) saysOfStart() bool {
	for _, k := range []string{rowStarted, rowUp} {
		if r := c.row(k); r != nil && r.State == rowLook && r.Text == c.Why {
			return true
		}
	}
	return false
}

// memberUp is the one place that decides "this machine of a group is up",
// so that the next tier may start: the new VM was started and, where the
// platform reports its guest tools from inside the VM, they answer (the
// system has started); where they do not, its system said so itself
// (reportsUp); where nothing can say that, the tier's set wait has
// passed and the platform says the VM runs. In every case the ports that
// accepted connections before the cutover accept them again: the tools
// answer before a database does (AfterCheck.Waits). A machine whose
// new VM is left off by choice, or is started by a person (a destination
// hcimig does not operate), is not waited for beyond the set wait.
// waitFor says what is still awaited. m.mu held.
func (m *Manager) memberUp(g *AppGroup, j *Job, mem *GroupMember, now time.Time) (up bool, waitFor string) {
	if j.State != "done" {
		return false, "its new VM is not started yet"
	}
	if !j.StartDest {
		mem.UpHow = "left off, as chosen"
		if j.FoundOff != nil {
			mem.UpHow = "left off, as its source is"
		}
		return true, ""
	}
	// The check after the cutover is the first word (aftercheckrun.go): a
	// machine that needs a look is not up, one that is checked is. One that
	// needs it for what nobody waits for is up when its system is.
	if c := j.Check; c != nil {
		switch {
		case c.State == checkLook && !c.wayOnly():
			if w := m.notSaidUp(j); w != "" && !c.saysOfStart() {
				return false, w // before a finding that has nothing to do with it: a group was held for "Read the adaptation's warnings" while its machine hung in its start (lab, 2026-12-27)
			}
			return false, "its check after the cutover needs a look: " + truncRunes(c.Why, 300)
		case c.isUp():
			if j.Tools != "running" {
				mem.UpHow = "its system is up, as the check after its cutover found"
				if r := c.row(rowUp); r != nil {
					mem.UpHow += ": " + truncRunes(r.Text, 200)
				}
				return true, ""
			}
		}
		if r, w := c.row(rowUp), c.waits(); w != "" && r != nil && r.State == rowChecked {
			return false, w
		}
	}
	if j.Tools == "running" {
		mem.UpHow = "its system started (the platform's guest tools answer)"
		return true, ""
	}
	if w := m.notSaidUp(j); w != "" {
		return false, w
	}
	since := now
	if mem.Started != nil {
		since = *mem.Started
	}
	if w := tierWait(g); now.Sub(since) < w {
		return false, fmt.Sprintf("it is given %s to start (nothing on this destination says when its system is up)", durWords(w.Seconds(), nil))
	}
	drv, err := m.driverFor(j)
	if err != nil || drv.Manual() || j.VM == nil {
		mem.UpHow = "the set wait passed (a person operates this destination)"
		return true, ""
	}
	pr, ok := drv.(dest.PowerReporter)
	if !ok {
		mem.UpHow = "the set wait passed"
		return true, ""
	}
	if mem.power == "running" {
		mem.UpHow = "the set wait passed and the platform says the VM runs"
		return true, ""
	}
	if now.Sub(mem.powerAsked) >= groupPowerEvery {
		mem.powerAsked = now
		vm, name, id := *j.VM, g.Name, j.ID
		go func() {
			s, err := pr.Power(&vm)
			if err != nil {
				s = "not known (" + err.Error() + ")"
			}
			m.mu.Lock()
			if g := m.AppGroups[name]; g != nil && g.Cut != nil {
				if mem := g.Cut.Members[id]; mem != nil {
					mem.power = s
				}
			}
			m.mu.Unlock()
		}()
	}
	if mem.power == "" {
		return false, "the platform is asked whether its new VM runs"
	}
	return false, "the platform says its new VM is " + mem.power
}

// groupStarting (step 6, second half): the new VMs, tier by tier from
// tier 1; the next tier when the one before is up. m.mu held.
func (m *Manager) groupStarting(g *AppGroup) {
	c := g.Cut
	if c.Tier > c.Tiers {
		m.groupDone(g)
		return
	}
	now := time.Now()
	allUp := true
	for _, id := range m.groupTierJobs(c, c.Tier) {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.Skip || mem.Up != nil {
			continue
		}
		if mem.StartAsked == nil {
			if j.GroupWait == nil {
				continue // not part of the start (it never was ready)
			}
			mem.StartAsked = &now
			j.GroupWait.Starting = true
			m.save()
			go m.groupStartMember(g.Name, c.ID, id)
			allUp = false
			continue
		}
		if j.GroupWait != nil || j.busy != "" || j.State == "cutover" {
			allUp = false // its start is under way
			continue
		}
		switch {
		case j.State == "done":
			if mem.Started == nil {
				mem.Started = &now
			}
			up, waitFor := m.memberUp(g, j, mem, now)
			if up {
				mem.Up = &now
				if c := j.Check; c != nil && c.State == checkOK && c.UpAt != nil {
					mem.Up = c.UpAt // not when the looks at its ports ended
				}
				j.logStep(trace.Info, "group.up", trace.PhOK, fmt.Sprintf("tier %d of application group %s: this machine counts as up (%s)", mem.Tier, g.Name, mem.UpHow), trace.F{"app_group": g.Name, "tier": mem.Tier, "how": mem.UpHow})
				continue
			}
			allUp = false
			if now.Sub(*mem.Started) > groupTierLimit {
				m.groupHold(g, "not-up", j, fmt.Sprintf("its new VM was started %s ago and is not ready yet: %s. The machines after it were not started", durWords(groupTierLimit.Seconds(), nil), waitFor), []string{"retry", "start-good", "give-up"})
				return
			}
		case j.SourceHold != nil && j.SourceHold.Why == "ran":
			m.groupHold(g, "source-held", j, "its new VM was not started: its source was started after the final copy, not by hcimig ("+ranWords(j.SrcStarted)+"; see the machine's page). The machines after it wait", []string{"start-good", "give-up"})
			return
		case j.SourceHold != nil:
			what := "its new VM was not started: its source is not confirmed off (see the machine's page). It starts by itself when the source is off"
			if n := j.VMCardsOff; n != nil && n.Runs {
				what = "its new VM runs without its network: its source is not confirmed off (see the machine's page). It is connected by itself when the source is off"
			}
			if j.SourceHold.Why == holdServices {
				what = "its new VM was not started: its source has not confirmed that the services stopped on it stay stopped (see the machine's page). It starts by itself when the source has"
			}
			if j.SourceHold.TooLate != nil {
				what = "its source worked on for too long after the final copy, so its new VM does not go on by itself: decide on the machine's page"
			}
			m.groupHold(g, "source-held", j, what+". The machines after it wait", []string{"start-good", "give-up"})
			return
		case j.Back != nil && j.FailedStep == stepGoBack:
			// Not a start that failed: a person took this machine back to
			// its source. It is never started again by the group.
			m.groupHold(g, "went-back", j, "somebody went back from its cutover: its new VM is off and its source works again. The machines after it were not started", []string{"start-good", "give-up"})
			return
		default:
			if why := m.groupBehind(j); why != "" {
				m.groupHold(g, "start-failed", j, why, []string{"start-good", "give-up"})
				return
			}
			m.groupHold(g, "start-failed", j, "its new VM could not be started: "+truncRunes(j.Detail, 300), []string{"retry", "start-good", "give-up"})
			return
		}
	}
	if allUp {
		if c.Tier < c.Tiers {
			m.groupLog(g, trace.Info, trace.PhOK, fmt.Sprintf("tier %d is up; tier %d starts", c.Tier, c.Tier+1), nil)
		}
		m.groupSetTier(c, "starting", c.Tier+1)
	}
}

// groupBehind: why the group does not try the start of j's new VM again ("": it can).
// The services stopped for its final copy ran again on its source, which is at work.
// Before the first start "Try again" makes a new final copy for that; from here on it
// would start the new VM from the copy that they have gone past. m.mu held.
func (m *Manager) groupBehind(j *Job) string {
	why := m.servicesRanBy(j, m.now())
	if why == "" || j.CutSrc != "" || heldForSource(j) {
		return ""
	}
	s := "its new VM was not started: the services stopped for its final copy run again on its source (" + truncRunes(why, 200) + "), and what they write is not on the new VM. Go on without it, and cut it over again when the group is through"
	if directoryRan(j) {
		return s + ". It is a domain controller: its new VM cannot be started from that copy"
	}
	return s + "; or start it from that copy anyway, on the machine's page"
}

// groupStartMember tells nothing new to the source (it was told in its
// tier's turn) and starts one new VM: the end of that machine's cutover as
// a single cutover runs it. Not under m.mu.
func (m *Manager) groupStartMember(group, run, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := 0; i < 100; i++ {
		j := m.Jobs[id]
		if j == nil || j.busy == "" {
			break
		}
		m.mu.Unlock()
		time.Sleep(100 * time.Millisecond)
		m.mu.Lock()
	}
	g, j := m.AppGroups[group], m.Jobs[id]
	if g == nil || j == nil || g.Cut == nil || g.Cut.ID != run || j.GroupWait == nil || len(j.Passes) == 0 {
		return
	}
	w := j.GroupWait
	if g.Cut.Phase == "giving-up" { // given up in this moment
		w.Starting = false
		m.groupStep(g)
		return
	}
	p := &j.Passes[len(j.Passes)-1]
	st := m.starterFor(j)
	scpRoute := j.Target != nil && j.Target.Pool != "" && st != nil
	var scpErr error
	if w.SCPNote != "" {
		scpErr = errors.New(w.SCPNote)
	}
	told := w.Told
	var toldBefore *bool
	if w.ToldSet {
		toldBefore = &told
	}
	waited := time.Since(w.Since)
	j.logStep(trace.Info, "group.start", trace.PhStart, fmt.Sprintf("tier %d of application group %s starts: the new VM of this machine is started now (it waited %s for the group)", tierOf(j), g.Name, waited.Round(time.Second)), trace.F{"app_group": g.Name, "tier": tierOf(j), "waited_s": int64(waited.Seconds())})
	m.cutoverFinish(j, p, st, scpRoute, scpErr, time.Duration(w.SCPSec*float64(time.Second)), time.Now(), waited, toldBefore, 0)
	j.GroupWait = nil
	m.save()
	if g := m.AppGroups[group]; g != nil && g.Cut.active() && g.Cut.ID == run {
		m.groupStep(g)
	}
	m.nudge()
}

// groupDone: every tier is up. m.mu held.
func (m *Manager) groupDone(g *AppGroup) {
	c := g.Cut
	n, how, but := 0, "every tier is started and up", ""
	if l := c.skipped(); len(l) > 0 {
		but = "; not waited for, as a person chose: " + strings.Join(l, ", ")
		how = "every tier is started" + but
	}
	for _, id := range m.groupActive(c) {
		if mem := c.Members[id]; !mem.Skip && mem.StartAsked != nil {
			n++
			m.Jobs[id].logStep(trace.Info, "group.cutover", trace.PhOK, fmt.Sprintf("the cutover of application group %s is finished: %s", g.Name, how), trace.F{"app_group": g.Name})
		}
	}
	msg := fmt.Sprintf("the cutover is finished: %d machine(s) started tier by tier and up, in %s", n, time.Since(c.Asked).Round(time.Second)) + but
	m.groupLog(g, trace.Info, trace.PhOK, msg, nil)
	m.groupEnd(g, "done", "")
	if len(c.Later) > 0 && len(m.groupOpen(g)) > 0 {
		m.groupWaits(g, c.begun(), c.By, nil)
	}
}

// ---------------------------------------------------------------------------
// The choices of a held cutover.

func (c *GroupCut) decided(by, what string) {
	c.Decisions = append(c.Decisions, fmt.Sprintf("%s %s: %s", time.Now().UTC().Format("2006-01-02 15:04:05Z"), by, what))
}

// groupLeaves: the machines that a person's word to go on leaves out of the held cutover
// before any new VM is started, in start order. m.mu held.
func (m *Manager) groupLeaves(c *GroupCut) []string {
	var out []string
	h := c.Hold
	if h == nil {
		return out
	}
	for _, id := range m.groupActive(c) {
		j, mem := m.Jobs[id], c.Members[id]
		switch c.Phase {
		case "copies-before":
			if j.State == "failed" || h.Job == id && (copyStuck(j) || heldForCopy(h)) {
				out = append(out, id)
			}
		case "final-copies", "waiting":
			if j.GroupWait != nil || mem.FinalAsked == nil || mem.Ahead && mem.Turn == nil && !memberFailed(mem, j) {
				continue // ready, or it is not its tier's turn yet
			}
			if h.Why == "member-failed" && !memberFailed(mem, j) {
				continue // still on its way: waited for
			}
			out = append(out, id)
		}
	}
	return out
}

// groupStartGood: a person's recorded word to go on without the machines
// that are not ready (before any new VM is started), or without waiting
// for the machine the start is held for. m.mu held.
func (m *Manager) groupStartGood(g *AppGroup, by string) error {
	c := g.Cut
	if !c.active() || c.Hold == nil {
		return errors.New("this cutover does not wait for a decision: it goes on by itself")
	}
	h := c.Hold
	switch c.Phase {
	case "copies-before":
		var out []string
		for _, id := range m.groupLeaves(c) {
			j, mem := m.Jobs[id], c.Members[id]
			why := "its copy before the cutover failed"
			if j.State != "failed" {
				// Its copy still tries by itself; it is no longer waited
				// for. Its copy goes on as its own (it is not stopped).
				why = "its copy before the cutover could not reach the new VM"
			}
			if j.State == "failed" {
				m.cancelRetry(j, "to go on without it in the cutover of its application group")
			}
			// else: its copy goes on as its own and keeps its count of
			// automatic tries (the lab, release 143: "1 of 5" twice, the
			// count was set back here without a line).
			mem.Out = "left out by " + by + ": " + why
			out = append(out, j.Name)
			j.logStep(trace.Warn, "group.cutover", trace.PhSkip, fmt.Sprintf("%s chose to go on with the cutover of application group %s without this machine: %s. Nothing was done to it; it is cut over on its own later", by, g.Name, why), trace.F{"app_group": g.Name, "by": by})
		}
		if len(out) == 0 {
			return errors.New("no machine's copy has failed: the cutover goes on by itself")
		}
		c.decided(by, "go on without "+strings.Join(out, ", "))
		m.groupLog(g, trace.Warn, trace.PhOK, fmt.Sprintf("%s chose to go on without %s", by, strings.Join(out, ", ")), trace.F{"by": by, "left_out": out})
	case "final-copies", "waiting":
		var out []string
		for _, id := range m.groupLeaves(c) {
			j, mem := m.Jobs[id], c.Members[id]
			mem.Out = "left out by " + by + ": it was not ready in time"
			if memberFailed(mem, j) {
				mem.Out = "left out by " + by + ": its cutover had failed"
			}
			out = append(out, j.Name)
			what := "it is not started with the group. Its own cutover goes on by itself if it is still running; otherwise it stays as it is (a source that was shut down or disconnected for it is put back), and is cut over on its own later"
			j.logStep(trace.Warn, "group.cutover", trace.PhSkip, fmt.Sprintf("%s chose to start the machines of application group %s that are good without this one: %s", by, g.Name, what), trace.F{"app_group": g.Name, "by": by})
		}
		if len(out) == 0 {
			return errors.New("no machine is behind: the cutover goes on by itself")
		}
		c.decided(by, "start the ones that are good, without "+strings.Join(out, ", "))
		m.groupLog(g, trace.Warn, trace.PhOK, fmt.Sprintf("%s chose to start the machines that are good, without %s", by, strings.Join(out, ", ")), trace.F{"by": by, "left_out": out})
	case "starting":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		if j == nil || mem == nil {
			break
		}
		mem.Skip = true
		c.decided(by, "go on without waiting for "+j.Name)
		j.logStep(trace.Warn, "group.cutover", trace.PhSkip, fmt.Sprintf("%s chose to go on with the next tiers of application group %s without waiting for this machine (%s)", by, g.Name, h.Text), trace.F{"app_group": g.Name, "by": by})
		m.groupLog(g, trace.Warn, trace.PhOK, fmt.Sprintf("%s chose to go on without waiting for %s", by, j.Name), trace.F{"by": by, "job": j.ID})
	case "giving-up", "going-back":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		if j == nil || mem == nil {
			break
		}
		mem.Out = "left out by " + by + ": its new VM could not be powered off"
		c.decided(by, "go on without "+j.Name)
		j.logStep(trace.Warn, "group.give-up", trace.PhSkip, fmt.Sprintf("%s chose to take the other machines of application group %s back without this one: its new VM could not be powered off, and it and its source are left as they are. To return to its source, use Go back on this machine's page", by, g.Name), trace.F{"app_group": g.Name, "by": by})
		m.groupLog(g, trace.Warn, trace.PhOK, fmt.Sprintf("%s chose to go on without %s", by, j.Name), trace.F{"by": by, "job": j.ID})
	default:
		return errors.New("nothing can be left out at this point of the cutover")
	}
	c.unhold()
	m.groupStep(g)
	return nil
}

// groupHandOver tries the hand-over of a member to SCP again: when SCP takes
// it, the machine is as far as the others and waits for them; its source
// and its new VM are not touched before the group's start. m.mu held;
// released for the platform.
func (m *Manager) groupHandOver(g *AppGroup, j *Job, by string) {
	run := g.Cut
	j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("%s chose to try the hand-over of this machine to SCP again, in the cutover of application group %s", by, g.Name), trace.F{"app_group": g.Name, "by": by})
	j.Detail = "the new VM is handed over to " + handOverTo(j)
	t0 := time.Now()
	if err := m.routeFor(j).place(j); err != nil {
		m.handOverFailed(j, err)
		return
	}
	j.SCP.Pending = false
	if g.Cut != run || !run.active() || j.State != "done" {
		return // the group's cutover ended while SCP worked
	}
	j.State = "cutover"
	m.groupWait(g, j, nil, time.Since(t0))
}

// groupRetry: try again what failed (before the start: the failed
// machines' cutovers; at the start: the new VM that could not be started),
// or wait longer. m.mu held.
func (m *Manager) groupRetry(g *AppGroup, by string) error {
	c := g.Cut
	if !c.active() || c.Hold == nil {
		return errors.New("this cutover does not wait for a decision: there is nothing to try again")
	}
	h := c.Hold
	now := m.now()
	switch c.Phase {
	case "copies-before":
		var names []string
		for _, id := range m.groupActive(c) {
			j, mem := m.Jobs[id], c.Members[id]
			if copyStuck(j) || h.Job == id && heldForCopy(h) && j.State != "failed" {
				// Its copy still tries by itself (its reader's attempts):
				// it is given the group's hold time again from now.
				mem.WaitFrom = &now
				names = append(names, fmt.Sprintf("%s (its copy still tries by itself: waited for another %s)", j.Name, durWords(holdAfter(g).Seconds(), nil)))
				j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("%s chose to try again: this machine's copy before the cutover of application group %s goes on trying to reach the new VM by itself and is waited for another %s", by, g.Name, durWords(holdAfter(g).Seconds(), nil)), trace.F{"app_group": g.Name, "by": by})
				continue
			}
			if j.State != "failed" {
				continue
			}
			m.cancelRetry(j, "try again, in the cutover of its application group")
			mem.CopyAsked, mem.CopyFailed = nil, nil // asked again at the next step
			names = append(names, j.Name)
			j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("%s chose to try this machine's copy before the cutover of application group %s again", by, g.Name), trace.F{"app_group": g.Name, "by": by})
		}
		if len(names) == 0 {
			c.decided(by, "wait longer")
		} else {
			c.decided(by, "try again: "+strings.Join(names, ", "))
		}
	case "final-copies", "waiting":
		var names []string
		for _, id := range m.groupActive(c) {
			j, mem := m.Jobs[id], c.Members[id]
			if handOverOpen(j) {
				// Its final copy is taken; the hand-over is tried again, and
				// it then waits for the others like every member.
				m.groupHandOver(g, j, by)
				names = append(names, j.Name)
				continue
			}
			if memberFailed(mem, j) {
				j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("%s chose to try this machine's cutover in application group %s again", by, g.Name), trace.F{"app_group": g.Name, "by": by})
				m.groupStartFinal(g, j, mem)
				names = append(names, j.Name)
			}
		}
		c.FirstReady = &now // the others are given their time again
		if len(names) == 0 {
			c.decided(by, fmt.Sprintf("wait longer (another %s for the machines that are not ready)", durWords(holdAfter(g).Seconds(), nil)))
		} else {
			c.decided(by, "try again: "+strings.Join(names, ", "))
		}
	case "starting":
		j, mem := m.Jobs[h.Job], c.Members[h.Job]
		if j == nil || mem == nil {
			break
		}
		what := "try again: " + j.Name
		switch h.Why {
		case "start-failed":
			if why := m.groupBehind(j); why != "" {
				h.Text, h.Choices = why, []string{"start-good", "give-up"}
				m.save()
				return errors.New(why)
			}
			// The machine's own "Start the new VM", with all it asks first
			// (the source looked at again, the hook before the start).
			j.logStep(trace.Info, "group.cutover", trace.PhStart, fmt.Sprintf("%s chose to try the start of this new VM again", by), trace.F{"app_group": g.Name, "by": by})
			if err := m.startByHand(j, ""); err != nil {
				return fmt.Errorf("the new VM of %s could still not be started: %v", j.Name, err)
			}
		case "went-back":
			return fmt.Errorf("somebody went back from the cutover of %s: its new VM is off and its source works again, so it is not started again here. Go on without it, or cut it over again later on its own page", j.Name)
		case "not-up":
			mem.Started, mem.power = &now, ""
			what = "wait longer"
		default:
			when := "is confirmed off"
			if j.SourceHold != nil && j.SourceHold.Why == holdServices {
				when = "has confirmed that the services stopped on it stay stopped"
			}
			return errors.New("its new VM starts by itself when its source " + when + ": check the source, or start the new VM on the machine's page")
		}
		c.decided(by, what)
	case "giving-up", "going-back":
		if j, mem := m.Jobs[h.Job], c.Members[h.Job]; j != nil && mem != nil {
			mem.offSaid = mem.offAway // they have shut it down, as the hold says
			mem.offTries, mem.offAsked, mem.offAway = 0, time.Time{}, false
			c.decided(by, "try again: "+j.Name)
		}
	default:
		return errors.New("nothing can be tried again at this point of the cutover")
	}
	said := " chose to try again"
	if holdWaits(h.Why) {
		said = " chose to wait longer"
	}
	m.groupLog(g, trace.Info, trace.PhStart, by+said, trace.F{"by": by})
	c.unhold()
	return nil
}

// groupGiveUp: a person gives the cutover up. typed: their confirmation, needed
// once new VMs were started (groupUndo.Confirm). m.mu held; released for the
// platforms.
func (m *Manager) groupGiveUp(g *AppGroup, by, typed string) error {
	if g.Cut.active() && g.Cut.Phase == "going-back" {
		return errors.New("this group's cutover is over, and the group goes back to its sources already")
	}
	if err := m.groupUndoes(g).refuses(typed, "Giving up powers them off"); err != nil {
		return err
	}
	if c := g.Cut; c.active() && c.Phase != "copies-before" && c.Phase != "giving-up" {
		if err := m.groupVMsRun(c); err != nil {
			return err
		}
	}
	c := g.Cut // as it is now: the platforms were asked
	if err := m.groupUndoes(g).refuses(typed, "Giving up powers them off"); err != nil {
		return err
	}
	if !c.active() {
		if g.Plan == nil || m.now().Before(*g.Plan) {
			return errors.New("this group has no cutover to give up")
		}
		// Its planned time has come and it waits for its machines: it would
		// begin the moment the last of them is ready.
		at := g.Plan.Format("2006-01-02 15:04 MST")
		g.planFor(nil)
		for _, j := range m.groupJobs(g.Name) {
			if j.State != "done" {
				j.logStep(trace.Info, "cutover.plan", trace.PhSkip, "the cutover of its application group "+g.Name+", planned for "+at+", had not begun and was taken back by "+by, trace.F{"app_group": g.Name, "by": by})
			}
		}
		return nil
	}
	switch c.Phase {
	case "copies-before":
		c.decided(by, "give up")
		for _, id := range m.groupActive(c) {
			// A copy that was asked for this cutover and has not begun does
			// not begin after it; one that runs ends as an ordinary one.
			j := m.Jobs[id]
			if copied, _, why := m.dropWaiting(j); copied != "" {
				j.Detail = copied + " is taken back: the cutover of its application group was given up. It waited: " + why
			}
		}
		m.groupNotStarted(g, "given up by "+by+" before the final copies")
		return nil
	case "giving-up":
		return nil
	}
	when := "before any new VM was started"
	if u := m.groupUndoes(g); u != nil && len(u.Started) > 0 {
		when = "after new VMs were started (" + strings.Join(u.Started, ", ") + "), which are powered off first"
	}
	c.decided(by, "give up")
	c.unhold()
	c.Why = "given up by " + by
	m.groupSetTier(c, "giving-up", 1)
	for _, id := range m.groupActive(c) {
		m.Jobs[id].logStep(trace.Warn, "group.give-up", trace.PhStart, fmt.Sprintf("%s gave up the cutover of application group %s %s: what was done for it is taken back, the sources first in start order", by, g.Name, when), trace.F{"app_group": g.Name, "by": by})
	}
	m.groupLog(g, trace.Warn, trace.PhStart, by+" gave the cutover up "+when+": the sources that were shut down or disconnected for it come back in start order, the new VMs go back to the boot image", trace.F{"by": by})
	m.groupStep(g)
	return nil
}

// groupVMsRun: why the cutover is not given up. Somebody has started new VMs that wait
// for the group on the platform (startedThere), or the platform started one after all that
// it had refused to start (refusedRuns). A platform that does not answer changes nothing,
// and is asked once. m.mu held; released for the platforms.
func (m *Manager) groupVMsRun(c *GroupCut) error {
	var run []string
	silent := map[string]bool{}
	for _, id := range m.groupActive(c) {
		j := m.Jobs[id]
		if j == nil || j.busy != "" || silent[j.Destination] {
			continue
		}
		if j.StartRefused != "" {
			if err := m.refusedRuns(j); err != nil && j.State == "done" {
				return fmt.Errorf("nothing was given up: the platform started the new VM of %s after all, so the cutover of the group goes on. To return to the sources, give it up again", j.Name)
			} else if err != nil {
				return err
			}
			continue
		}
		runs, err := m.startedThere(j)
		silent[j.Destination] = err != nil
		if runs {
			run = append(run, j.Name)
		}
	}
	if len(run) == 0 {
		return nil
	}
	return errors.New("nothing was given up: these new VMs run: " + strings.Join(run, ", ") + ". Somebody started them on the platform, not hcimig, and giving up would power them off and start their sources. " +
		"To keep them, let the group's cutover go on (hcimig finds that they run). To return to the sources, power them off on the platform, then give the cutover up once more")
}

// groupGivingUp undoes a cutover that was given up, or that the group goes back
// from (groupGoBack: every machine of it runs on its new VM): running final copies
// are stopped, new VMs that were started are powered off, those that were
// ready go back to the boot image, and the sources that were shut down or
// disconnected come back tier by tier in start order (srcBackDue does it
// once a machine is released). m.mu held.
func (m *Manager) groupGivingUp(g *AppGroup) {
	c := g.Cut
	now := time.Now()
	pending := false
	for _, id := range m.groupActive(c) {
		j, mem := m.Jobs[id], c.Members[id]
		if mem.GaveUp || mem.VMOff != nil {
			continue
		}
		switch {
		case j.busy != "" || j.GroupWait != nil && j.GroupWait.Starting:
			pending = true
		case groupMayRun(j):
			if m.groupOffHold(g, j, mem) {
				return
			}
			m.groupMemberOff(g, j, mem, groupOffAgain)
			pending = true
		case m.groupWordAwaited(j, mem, now) && agentInside(m.Nodes[j.SourceNode]) && !offOrderWaits(j, m.Nodes[j.SourceNode]):
			pending = true // it is at its shutdown: who starts it again depends on its word
		case j.GroupWait != nil:
			m.groupMemberBack(g, j)
			mem.GaveUp = true
		case j.State == "syncing" || j.State == "cutover":
			j.noCutoverAfter()
			if j.Stopping == nil {
				if err := m.stopPass(j); err != nil && err != errAdapting && err != errReleasing {
					j.logStep(trace.Warn, "group.give-up", trace.PhFail, "its running copy could not be stopped: "+err.Error(), nil)
				}
			}
			pending = true // stopped, or adapting: ready in a moment, then put back
		default:
			m.cancelRetry(j, "its application group's cutover was given up")
			m.lostOver(j, "stop")
			if handOverOpen(j) {
				m.handOverGiveUp(j, "the cutover of its application group "+g.Name+" was given up", "group.give-up", trace.F{"app_group": g.Name})
			} else if cutoverHeld(j) {
				// It waited for a person (an address that answered, its
				// source not confirmed off, a hook): that wait is over,
				// and its final copy is not started from.
				// The same as a person's Stop on the machine: the source
				// is put back, a switched new VM restarted from the image.
				switched, vm, usual := m.switchedBeforeHold(j), givenUpVMOf(j), m.srcNotTaken(j)
				heldGivenUp(j)
				j.Detail = "the cutover of its application group was given up while this machine waited for a person: " + vm + ". " + m.heldSourceBack(j, usual)
				if switched {
					j.Detail += ". " + givenUpVM
				}
				j.logStep(trace.Info, "cutover.held", trace.PhSkip, j.Detail, trace.F{"app_group": g.Name})
				if switched {
					m.givenUpReimage(j, "the cutover of its application group "+g.Name+" was given up", "group.give-up", trace.F{"app_group": g.Name})
				}
			}
			j.noCutoverAfter()
			if j.CutoverPlan != nil {
				j.CutoverPlan, j.PlanWait = nil, ""
			}
			mem.GaveUp = true
		}
	}
	if pending {
		return
	}
	for _, id := range m.groupActive(c) {
		if mem := c.Members[id]; mem.VMOff != nil && !mem.GaveUp {
			m.groupTakesBack(g, m.Jobs[id], mem)
		}
	}
	if c.Tier > c.Tiers && c.Phase == "going-back" {
		m.groupWentBack(g)
		return
	}
	if c.Tier > c.Tiers {
		for _, id := range m.groupActive(c) {
			m.Jobs[id].logStep(trace.Info, "group.give-up", trace.PhOK, fmt.Sprintf("the cutover of application group %s is given up and taken back. Cut the group over again when the cause is removed", g.Name), trace.F{"app_group": g.Name})
		}
		how := "no new VM was started"
		if off := c.tookOff(); len(off) > 0 {
			how = "new VMs that had been started are off again: " + strings.Join(off, ", ")
		}
		m.groupLog(g, trace.Warn, trace.PhOK, "the cutover is given up and taken back: "+how, nil)
		m.groupEnd(g, "given-up", c.Why)
		return
	}
	wait := false
	for _, id := range m.groupTierJobs(c, c.Tier) {
		j, mem := m.Jobs[id], c.Members[id]
		if !mem.Released {
			mem.Released = true
			if j.srcAway() {
				mem.BackAsked = &now
				m.srcBackDue(j)
				wait = true
			}
			continue
		}
		if mem.BackAsked != nil && mem.BackAt == nil && now.Sub(*mem.BackAsked) < groupBackWait {
			wait = true
		}
	}
	if !wait {
		m.groupSetTier(c, c.Phase, c.Tier+1)
	} else {
		m.save()
	}
}

// groupMemberBack takes back one machine that was ready: its final copy is
// marked as given up (the source works on, so that copy is never started),
// and its new VM is restarted from the boot image so that it can be copied
// to again. m.mu held; the restart runs on its own.
func (m *Manager) groupMemberBack(g *AppGroup, j *Job) {
	usual := "Nothing was done to its source: it still runs, on the network, with hcimig on it"
	told := j.GroupWait.ToldSet
	if told {
		usual = m.groupNotTaken(j)
	}
	switched := m.groupUnready(g, j, "the cutover of its application group "+g.Name+" was given up")
	j.FailedStep = "group.give-up"
	src := ""
	if told {
		src = m.heldSourceBack(j, usual)
	} else {
		src = m.srcUntouchedNow(j, usual)
	}
	if switched {
		j.Detail = fmt.Sprintf("the cutover of application group %s was given up. This machine's new VM was not started; it is started from the boot image again, so that it can be copied to. %s. Cut over again when the cause is removed (the next copy compares everything)", g.Name, src)
	} else {
		j.Detail = fmt.Sprintf("the cutover of application group %s was given up. This machine's new VM was not switched and not started. %s. Cut over again when the cause is removed (the next copy compares everything)", g.Name, src)
	}
	j.addLog(j.Detail)
}

// groupNotTaken is srcNotTaken for a machine that waits for its group: its source was told
// to go off, and what a cutover of its own would be held for is known without a hold. m.mu
// held.
func (m *Manager) groupNotTaken(j *Job) string {
	now := time.Now()
	if j.GroupWait.Told && !j.srcOffOK && m.srcSignsOf(j, now).gone.IsZero() {
		h := &SourceHold{At: now.UTC(), Why: "silent", After: j.after()}
		if !j.srcOffAt.IsZero() {
			h.Why = "failed"
		} else if w := j.offWatch; w.useful() {
			h.Answers = w.ans
		}
		j.SourceHold = h
		defer func() { j.SourceHold = nil }()
	}
	return m.srcNotTaken(j)
}

// groupUnready: that, without a word on why the machine is not ready any more.
// Reports whether its new VM had been switched to its own disk. m.mu held.
func (m *Manager) groupUnready(g *AppGroup, j *Job, why string) (switched bool) {
	switched = j.GroupWait.Switched
	j.GroupWait = nil
	if n := len(j.Passes); n > 0 {
		j.Passes[n-1].GivenUp = true
	}
	j.State = "failed"
	if switched {
		m.givenUpReimage(j, why, "group.give-up", trace.F{"app_group": g.Name})
	}
	return switched
}
