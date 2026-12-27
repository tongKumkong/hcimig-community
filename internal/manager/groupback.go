package manager

// A group's cutover that is given up after its sources were told to go off, or after new
// VMs were started: a tier that does not come up keeps every machine of the group off, and
// a machine that waits for its group takes no order of its own.
//
// First the new VMs that run are powered off through their platforms, all at the same time.
// They are not deleted, and what was written on them stays on their disks. Then every
// machine is taken back as one whose cutover did not happen, and the sources come back tier
// by tier in start order (groupGivingUp). No source is told to come back while a new VM of
// the group may run: one that cannot be powered off holds the group (hold "not-off"). It is
// tried again by itself, and a person can go on without that machine, which then stays on
// its new VM.
//
// A person can order the same for a group whose cutover is over (go-back, groupGoBack), for
// all of its machines at once: twenty old machines that come back by twenty orders come back
// in no order, and in the middle of it one half of the service writes where the other half
// does not look.

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

var (
	// groupOffAgain: between two tries to power off a new VM of a group that is given
	// up; groupOffTries: after so many a person is asked, and it is tried again every
	// groupOffHeld.
	groupOffAgain = 20 * time.Second
	groupOffTries = 3
	groupOffHeld  = time.Minute
)

// groupUndo is what giving up takes back once the sources were told to go off or new VMs
// were started (GET /api/app-groups/{name}, cutover.give_up), and what going back takes back
// when the cutover is over (go_back there).
type groupUndo struct {
	// Confirm: what a person types for it ("": no new VM was started).
	Confirm string `json:"confirm"`
	// Started: machines whose new VM is powered off. StopFirst: those on a destination
	// that hcimig does not operate: a person shuts them down before.
	Started   []string `json:"started"`
	StopFirst []string `json:"stop_first"`
	// ByHand: machines whose source a person starts, or puts back on the network.
	ByHand []string `json:"by_hand"`
	// DomainControllers: started ones, whose old machine must not come back beside others.
	DomainControllers []string `json:"domain_controllers"`
	// Stays: machines that stay on their new VM: their source is gone.
	Stays []string `json:"stays"`
	// Unlicensed: machines whose source hcimig starts on a host whose VMware licence has
	// ended: it may not start, and then both of its machines are off.
	Unlicensed []string `json:"unlicensed"`
}

// groupMayRun: the new VM of j runs, or may: it was started, or its start was ordered and
// the manager stopped before the platform had answered.
func groupMayRun(j *Job) bool { return j.State == "done" && !handOverOpen(j) || startUnknown(j) }

// groupUndoes: what giving up g's cutover would take back now, nil when it is not that far
// or cannot be given up. m.mu held.
func (m *Manager) groupUndoes(g *AppGroup) *groupUndo {
	c := g.Cut
	if !c.active() || c.Phase != "sources-off" && c.Phase != "starting" {
		return nil
	}
	var js []*Job
	for _, id := range m.groupActive(c) {
		js = append(js, m.Jobs[id])
	}
	return m.undoOf(g, js)
}

// groupWayBack: what going back with the whole of g, whose machines are js, would take back
// now; nil while a cutover of it runs, and when none of its machines is on its new VM. m.mu
// held.
func (m *Manager) groupWayBack(g *AppGroup, js []*Job) *groupUndo {
	if g.Cut.active() {
		return nil
	}
	var over []*Job
	for _, j := range js {
		if groupMayRun(j) {
			over = append(over, j)
		}
	}
	if len(over) == 0 {
		return nil
	}
	return m.undoOf(g, over)
}

// undoOf: what is to be taken back of js, machines of g. m.mu held.
func (m *Manager) undoOf(g *AppGroup, js []*Job) *groupUndo {
	u := &groupUndo{Started: []string{}, StopFirst: []string{}, ByHand: []string{}, DomainControllers: []string{}, Stays: []string{}, Unlicensed: []string{}}
	for _, j := range js {
		src, runs := m.Nodes[j.SourceNode], groupMayRun(j) || j.GroupWait != nil && j.GroupWait.Starting
		if j.State == "done" && m.goBackRefused(j) != nil {
			u.Stays = append(u.Stays, j.Name)
			continue
		}
		if runs {
			u.Started = append(u.Started, j.Name)
			if drv, err := m.driverFor(j); err == nil && drv.Manual() {
				u.StopFirst = append(u.StopFirst, j.Name)
			}
			if inventory.HasRole(rolesOf(j), inventory.RoleDC) && (j.RoleAck == nil || j.RoleAck.Kind != inventory.RoleDC) {
				u.DomainControllers = append(u.DomainControllers, j.Name)
			}
		}
		switch off := j.srcIsOff(); {
		case (off || j.CutSrc == "net-off" && !j.srcFoundOn()) && agentInside(src), runs && src != nil && (src.Machine != nil && src.Machine.BootImage || j.sourceGone() && !src.online()):
			u.ByHand = append(u.ByHand, j.Name)
		case off && m.licenceEnds(j, 0) != nil:
			u.Unlicensed = append(u.Unlicensed, j.Name)
		}
	}
	if len(u.Started) > 0 {
		u.Confirm = g.Name
		if len(u.DomainControllers) > 0 {
			u.Confirm += " " + inventory.RoleDC
		}
	}
	return u
}

// srcFoundOn: the source of j runs, although its cutover took it off, or was to.
func (j *Job) srcFoundOn() bool { u := j.SrcUnsure; return u != nil && u.On && u.Off == nil }

// srcIsOff: hcimig, or somebody since, shut the source of j down, and nothing says that it
// runs. Not one that was off before its cutover: going back leaves it so.
func (j *Job) srcIsOff() bool {
	return j.CutSrc == "off" && !j.srcFoundOn() || j.CutSrc != "was-off" && !j.oldOff().IsZero()
}

// refuses: why it is not done on these words. doing: what the order does to them.
func (u *groupUndo) refuses(typed, doing string) error {
	if u == nil || u.Confirm == "" || strings.TrimSpace(typed) == u.Confirm {
		return nil
	}
	s := "new VMs of this group were started: " + strings.Join(u.Started, ", ") + ". " + doing + ", and what was written on them since stays on their disks only"
	if l := u.DomainControllers; len(l) > 0 {
		s += ". Domain controllers among them: " + strings.Join(l, ", ") + ". Once the new VM of one has replicated with the others, starting the old one again damages the directory (USN rollback)"
	}
	return errors.New(s + ". To confirm, type: " + u.Confirm)
}

// undoing: the cutover is taken back: it was given up, or the group goes back after it.
func (c *GroupCut) undoing() bool { return c.Phase == "giving-up" || c.Phase == "going-back" }

// busyWith: what a group whose cutover, or way back after it, runs is at.
func (c *GroupCut) busyWith() string {
	if c.Phase == "going-back" {
		return "goes back to its sources"
	}
	return "is cutting over"
}

// busy: why no cutover of it is ordered now.
func (c *GroupCut) busy() error {
	if c.Phase == "going-back" {
		return errors.New("this group goes back to its sources now: order its next cutover when that is over")
	}
	return errors.New("this group is cutting over already")
}

// groupReturns: j's group is given up or goes back and brings its sources back tier by tier,
// and the turn of this one has not come. m.mu held.
func (m *Manager) groupReturns(j *Job) bool {
	g := m.AppGroups[j.AppGroup]
	return g != nil && g.Cut.active() && g.Cut.undoing() && m.groupKeepsSourceOff(j)
}

// groupTookOff: j's new VM was powered off, because its group is given up or goes back. m.mu
// held.
func (m *Manager) groupTookOff(j *Job) bool {
	g := m.AppGroups[j.AppGroup]
	if g == nil || !g.Cut.active() {
		return false
	}
	mem := g.Cut.Members[j.ID]
	return mem != nil && mem.VMOff != nil
}

// undoneBy: who gave the cutover up (groupGiveUp), or ordered the way back after it.
func (c *GroupCut) undoneBy() string {
	if c.Phase == "going-back" {
		return c.BackBy
	}
	return strings.TrimPrefix(c.Why, "given up by ")
}

// groupWordAwaited: j's source was told to go off when its group's turn came, and has not
// said that it did, nor gone silent; not waited for longer than a cutover of its own waits.
// m.mu held.
func (m *Manager) groupWordAwaited(j *Job, mem *GroupMember, now time.Time) bool {
	w := j.GroupWait
	return w != nil && w.Told && j.CutSrc != "" && j.srcOffAt.IsZero() && mem.OffAsked != nil && now.Sub(*mem.OffAsked) < m.offWaitFor(j) && m.srcSignsOf(j, now).gone.IsZero()
}

// groupMemberOff powers off a new VM of a group that is given up or goes back. That runs on
// its own: its platform is waited for. m.mu held.
func (m *Manager) groupMemberOff(g *AppGroup, j *Job, mem *GroupMember, every time.Duration) {
	now := time.Now()
	if now.Sub(mem.offAsked) < every {
		return
	}
	mem.offAsked = now
	group, run, id := g.Name, g.Cut.ID, j.ID
	go func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		g, j := m.AppGroups[group], m.Jobs[id]
		if g == nil || j == nil || g.Cut == nil || g.Cut.ID != run || !g.Cut.undoing() || j.busy != "" || !groupMayRun(j) {
			return
		}
		c, mem := g.Cut, g.Cut.Members[id]
		if mem.VMOff != nil {
			return // by the try before this one, which had to wait for its turn
		}
		said, why := "the cutover of application group "+g.Name+" was given up", c.undoneBy()+" gave up the cutover of application group "+g.Name
		if c.Phase == "going-back" {
			said, why = "application group "+g.Name+" goes back to its sources", c.undoneBy()+" chose to go back with the whole application group "+g.Name
		}
		if err := m.goBackRefused(j); err != nil && j.State == "done" {
			mem.Out = "it stays on its new VM: " + err.Error()
			j.logStep(trace.Warn, "group.give-up", trace.PhSkip, fmt.Sprintf("%s, and this machine stays on its new VM: %v", said, err), trace.F{"app_group": g.Name})
			m.groupStep(g)
			return
		}
		var b *WentBack
		var err error
		if j.State == "done" {
			b, err = m.goBackVM(j, why, "It is tried again by itself", mem.offSaid)
		} else {
			// Its start was ordered: whatever the platform made of that, it is off after this.
			b = &WentBack{At: now.UTC()}
			drv, derr := m.driverFor(j)
			if err = derr; err != nil && mem.offSaid {
				err = nil
			} else if err != nil {
				err = errAway{err}
			} else {
				err = m.newVMOff(j, drv)
			}
		}
		mem.offAsked = time.Now()
		if err != nil {
			mem.offTries++
			if mem.offAway = errors.As(err, &errAway{}); errors.Unwrap(err) != nil {
				err = errors.Unwrap(err) // the hold has its own words for what failed
			}
			mem.offWhy = clip(trace.Redact(err.Error()), 300)
			return
		}
		mem.VMOff = b
		m.save()
		if g := m.AppGroups[group]; g != nil && g.Cut == c {
			m.groupStep(g)
		}
	}()
}

// groupOffHold holds the group for a new VM that could not be powered off, when that was
// tried often enough. Reports whether it did. m.mu held.
func (m *Manager) groupOffHold(g *AppGroup, j *Job, mem *GroupMember) bool {
	if !mem.offAway && mem.offTries < groupOffTries {
		return false
	}
	m.groupHold(g, "not-off", j, "its new VM could not be powered off: "+strings.TrimSuffix(mem.offWhy, ".")+". No source is brought back before it is off. hcimig tries again every minute; or shut it down on its platform, then choose Try again", []string{"retry", "start-good"})
	return true
}

// groupTakesBack: the new VM of j is off, and j is taken back as a machine whose cutover did
// not happen; its source comes back at its tier's turn (groupReturns). m.mu held.
func (m *Manager) groupTakesBack(g *AppGroup, j *Job, mem *GroupMember) {
	switch {
	case j.State == "done":
		m.goBackRest(j, mem.VMOff)
		m.goBackBy(j, g.Cut.undoneBy())
	case startUnknown(j):
		m.giveUpStart(j, trace.Warn, "group.give-up", trace.PhSkip, "the cutover of its application group "+g.Name+" was given up, and the new VM was ordered off")
	}
	mem.GaveUp = true
}

// groupGoBack: a person sends the whole of g back to its sources after its cutover is over: a
// cutover of the group, or of its machines one by one. Each new VM of it that runs goes off,
// then the sources come back tier by tier, as when a cutover is given up. Nothing more of the
// group is cut over by itself after that. typed: their confirmation (groupUndo.Confirm). m.mu
// held.
func (m *Manager) groupGoBack(g *AppGroup, by, typed string) error {
	c, js := g.Cut, m.groupJobs(g.Name)
	if c.active() && c.Phase == "going-back" {
		return nil
	}
	if c.active() {
		return errors.New("the cutover of this group is still running: to return to the sources, give it up")
	}
	u := m.groupWayBack(g, js)
	if u == nil {
		return errors.New("no machine of this group runs on its new VM: there is nothing to go back from")
	}
	if len(u.Started) == 0 {
		return errors.New("there is nothing to go back to: the sources of " + strings.Join(u.Stays, ", ") + " are gone")
	}
	for _, j := range js {
		if j.State == "cutover" || j.ThenCutover {
			return fmt.Errorf("%s is being cut over on its own now: wait until that is through, or stop it on its page, then go back with the group", j.Name)
		}
	}
	if err := u.refuses(typed, "Going back powers them off"); err != nil {
		return err
	}
	now := time.Now().UTC()
	if c == nil { // its machines were cut over one by one, and it keeps no time of a cutover
		c = &GroupCut{ID: fmt.Sprintf("%s-%d", g.Name, now.UnixNano())}
		g.Cut = c
	}
	// The record of its cutover stays, for the report. Only the machines that go back take
	// part from here on: another one may be copying again, or have been left out.
	was := map[string]*GroupMember{}
	for _, part := range []map[string]*GroupMember{c.Before, c.Members} {
		for id, mem := range part {
			was[id] = mem
		}
	}
	c.Members, c.Before, c.Tiers = map[string]*GroupMember{}, was, 0
	for _, j := range js {
		if !contains(u.Started, j.Name) || !groupMayRun(j) || j.State == "done" && m.goBackRefused(j) != nil {
			continue
		}
		mem := &GroupMember{}
		if old := was[j.ID]; old != nil {
			*mem = *old
			mem.Out, mem.Err, mem.GaveUp, mem.Released, mem.VMOff, mem.BackAsked, mem.BackAt = "", "", false, false, nil, nil, nil
			mem.offTries, mem.offAsked, mem.offWhy, mem.offAway, mem.offSaid = 0, time.Time{}, "", false, false
			delete(was, j.ID)
		}
		mem.Name, mem.Tier = j.Name, tierOf(j)
		if c.Members[j.ID] = mem; mem.Tier > c.Tiers {
			c.Tiers = mem.Tier
		}
	}
	c.Ended, c.Why, c.Later, c.BackAsked, c.BackBy = nil, "", nil, &now, by
	c.decided(by, "go back with the whole group")
	if at := g.Plan; at != nil {
		m.groupLog(g, trace.Info, trace.PhSkip, "its planned cutover ("+at.Format("2006-01-02 15:04 MST")+") is taken back: the group goes back to its sources", trace.F{"at": *at, "by": by})
		g.planFor(nil)
	}
	m.groupSetTier(c, "going-back", 1)
	for id := range c.Members {
		m.Jobs[id].logStep(trace.Warn, "group.go-back", trace.PhStart, fmt.Sprintf("%s chose to go back with the whole application group %s: its new VMs are powered off, then the sources come back in start order", by, g.Name), trace.F{"app_group": g.Name, "by": by})
	}
	m.groupLog(g, trace.Warn, trace.PhStart, fmt.Sprintf("%s chose to go back with the whole group after its cutover: the new VMs of %s are powered off (they are not deleted), then the sources come back in start order", by, strings.Join(u.Started, ", ")), trace.F{"by": by})
	m.groupStep(g)
	return nil
}

// groupWentBack ends that: every source was told to come back, or a person has to see to it.
// m.mu held.
func (m *Manager) groupWentBack(g *AppGroup) {
	c := g.Cut
	msg := "it went back to its sources. The new VMs are off: " + strings.Join(c.tookOff(), ", ")
	if l := m.groupBringBack(m.groupJobs(g.Name)); l != nil {
		msg += ". A person still has to bring back sources (each machine's page says how): " + strings.Join(l.Names, ", ")
		if more := l.Count - len(l.Names); more > 0 {
			msg += fmt.Sprintf(" and %d more", more)
		}
	}
	m.groupLog(g, trace.Warn, trace.PhOK, msg, nil)
	m.groupEnd(g, "went-back", "")
}

// groupBringBack: those of js whose source did not come back by itself after a cutover that
// was taken back, and waits for a person. hcimig does not see it when they start a machine
// that it removed itself from: after a day that is no news any more. m.mu held.
func (m *Manager) groupBringBack(js []*Job) *someJobs {
	return someOf(js, func(j *Job) bool {
		return j.SrcDown != nil || wentBackNow(j) && j.Back.ByHand && m.now().Sub(j.Back.At) < 24*time.Hour
	})
}
