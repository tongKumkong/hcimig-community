package manager

// A cutover's final copy comes first.
//
// The final copy runs while the source is shut down, off the network or
// paused: every minute it takes is a minute the machine is not there.
// Other copies that share something with it slow it down: on the lab
// (2026-12-11) a final copy read 2-7 MB/s for ten minutes beside another
// machine's first copy at 55 MB/s from the same ESXi host, and the cutover
// took 30 minutes. A cutover never waited for its turn, but nothing gave
// way to it either.
//
// While a final copy reads its source (until the new VM adapts the copied
// system), the other copies that share the source's host or its site (the
// collector, the link between the sites) with it give way:
//
//   - one that runs is paused, at a block boundary (the source ends the pass
//     and releases its snapshot or checkpoint, the new VM keeps what was
//     written), and goes back in the line at the place it had;
//   - one that is due waits, by the same rule: the same host, the same
//     site;
//   - when the final copy is over they go on by themselves: the next pass
//     reads what was written since the last good copy (or compares
//     everything where the source keeps no record) and sends only what the
//     new VM does not have yet;
//   - they go on as well while the final copy waits for a source that takes
//     long to shut down: it reads nothing until that is off (offwait.go).
//
// Each machine's record says it: "gives way to the cutover of <name>", and
// when it goes on. The copies before a cutover (they run with the source on),
// its own or its application group's, and other final copies never give way.
//
// Not the destination's datastore (until release 143 a copy that was due
// waited while any final copy wrote to the same datastore). One HCI usually
// has one datastore for all its machines: on the lab every due copy of the
// VMware lane waited 45 s to 4.5 min for the cutovers of unrelated Linux and
// Windows machines while its ESXi host was idle, and in a cutover wave at a
// large site no scheduled copy would have started at all. Nothing measured
// says the datastore is where a final copy is slowed: the lab's final copy
// starved on its source host's reads, and the datastore's own pace
// (pace.go: what it compares against how long it takes to answer) already
// limits how many copies write there at once, for final copies too.

import (
	"fmt"
	"sort"
	"strings"

	"hcimig/internal/trace"
)

// cutoverFirst: j's final copy runs and reads its source now. m.mu held.
func (m *Manager) cutoverFirst(j *Job) bool {
	return j != nil && running(j) && j.State == "cutover" && j.final && j.Stopping == nil && !m.adapting(j) && !m.finalHasRead(j)
}

// finalHasRead: j's final copy has read its source: the new VM has
// adapted the copy (or is adapting it), or the pass has ended. The job
// stays "cutover" after that (the switch to its own disk, the hand-over
// to SCP, the wait for its application group, the start), and until
// release 146 cutoverFirst was true again then: a copy that had been told
// "the cutover of X is over" was told 15 s later "gives way to the
// cutover of X", and 30 s later again that it was over. m.mu held.
func (m *Manager) finalHasRead(j *Job) bool {
	if n := len(j.Passes); n > 0 {
		if p := j.Passes[n-1]; p.Final && (p.OK || p.Error != "" || p.Seconds > 0 || p.Finalized) {
			return true
		}
	}
	if st, ok := m.receiverStatus(j); ok && st.Phase == "finalized" {
		return true
	}
	return false
}

// forCutover: a copy that j makes now, with its source on, belongs to a cutover
// that is under way: the copies before its final one (ThenCutover; cutoverNow
// while the first of them is ordered), or those that the cutover of its
// application group makes before the group's final copies (groupCopiesBefore).
// It goes by where the cutover is and not by a mark on one order: the same
// holds when that copy is tried again, when it waited for its collector or its
// source, and after the manager was restarted. The lab, 2026-12-25: a group's
// cutover stood behind five copies of other machines. With first copies of
// terabytes in the line it would not have started at all
// (groupCopiesBeforeMax). m.mu held.
func (m *Manager) forCutover(j *Job) bool {
	return j.ThenCutover || j.cutoverNow || m.groupKeepsCopies(j)
}

// givesWay: a copy that gives way to a final copy (not a cutover's own
// copy). m.mu held.
func (m *Manager) givesWay(j *Job) bool {
	return !j.final && j.State != "cutover" && !m.forCutover(j)
}

// cutoverAhead: the final copy that j gives way to and the gate they share
// ("" and nil when none): the same source host, or the same site (the
// collector, the link between the sites). Never the datastore (above).
// m.mu held.
func (m *Manager) cutoverAhead(j *Job, src *Node) (*Job, string) {
	idx := m.runIdxNow()
	var best *Job
	key := ""
	for _, k := range m.gatesOf(j, src) {
		if gk := gateKind(k); gk != gateHost && gk != gateSite {
			continue
		}
		for _, o := range idx[k] {
			if o != j && m.cutoverFirst(o) && (best == nil || o.Name < best.Name) {
				best, key = o, k
			}
		}
		if best != nil {
			return best, key
		}
	}
	return nil, ""
}

// cutoverWaitWords: the record's words for a copy that gives way.
func cutoverWaitWords(c *Job, key string) string {
	where := gateLabel(key)
	if gateKind(key) == gateHost {
		where = "the same host (" + paceHost(key) + ")"
	}
	return fmt.Sprintf("gives way to the cutover of %s: its final copy reads %s and comes first", c.Name, where)
}

// yieldTurn makes a copy that is due wait while a final copy it shares a
// host or a site with runs. It reports whether j waits; when the final copy
// it gave way to is over, yieldOver says so. m.mu held.
func (m *Manager) yieldTurn(j *Job, src *Node) bool {
	c, key := m.cutoverAhead(j, src)
	if c == nil {
		return false
	}
	if j.QueuedAt == nil {
		j.intoLine(m.now())
	}
	j.QueuedBehind, j.queueKey, j.QueueFor = c.Name, key, "the cutover of "+c.Name
	if j.yieldTo != c.Name {
		j.yieldTo = c.Name
		j.Detail = cutoverWaitWords(c, key) + ". This copy starts by itself when that final copy is over"
		j.logStep(trace.Info, "copy.wait-turn", trace.PhStart, "this copy "+j.Detail, trace.F{"cutover": c.Name, "waits_for": gateLabel(key)})
		m.save()
	}
	return true
}

// yieldOver says, once, that the final copy j gave way to is over, or that it
// reads nothing for a while: "goes on" only when it does; when the copy still
// waits for its turn at a gate (queueIfBusy: waits), that it takes its place in
// the line again and for what. The lab, release 143: "this copy goes on" was
// followed by 18 minutes in the host's one-at-a-time line, with no word of it.
// m.mu held.
func (m *Manager) yieldOver(j *Job, waits bool) {
	if j.yieldTo == "" {
		return
	}
	over := "the cutover of " + j.yieldTo + " is over (its final copy has read its source): "
	for _, c := range m.Jobs {
		if c.Name == j.yieldTo && c.offTakesLong() {
			over = "the source of " + c.Name + " takes long to shut down, and its final copy reads nothing until it is off: "
		}
	}
	f := trace.F{"cutover": j.yieldTo}
	if waits {
		what := j.QueueFor
		if j.queueKey != "" {
			what = fmt.Sprintf("%s, which takes %d at once", gateLabel(j.queueKey), m.gateLimit(j.queueKey))
		}
		if j.QueuedBehind != "" {
			what += fmt.Sprintf("; behind %q", j.QueuedBehind)
		}
		f["waits_for"] = j.QueueFor
		j.logStep(trace.Info, "copy.wait-turn", trace.PhStart, over+"this copy takes its place in the line again (waits for "+what+"). It starts by itself", f)
		if strings.HasPrefix(j.Detail, "gives way to the cutover") {
			j.Detail = "waits its turn: " + what
		}
	} else {
		j.logStep(trace.Info, "copy.wait-turn", trace.PhOK, over+"this copy goes on", f)
		if strings.HasPrefix(j.Detail, "gives way to the cutover") {
			j.Detail = ""
		}
	}
	j.yieldTo = ""
}

// cutoverFirstTick pauses the copies that share a host or a site with a
// final copy that runs. m.mu held.
func (m *Manager) cutoverFirstTick() {
	idx := m.runIdxNow()
	var finals []*Job
	for _, js := range idx {
		for _, j := range js {
			if m.cutoverFirst(j) {
				finals = append(finals, j)
			}
		}
	}
	if len(finals) == 0 {
		return
	}
	seen := map[string]bool{}
	var cand []*Job
	for _, c := range finals {
		for _, k := range m.gatesOf(c, m.Nodes[c.SourceNode]) {
			if gk := gateKind(k); gk != gateHost && gk != gateSite {
				continue
			}
			for _, o := range idx[k] {
				if !seen[o.ID] && o.State == "syncing" && running(o) && o.Stopping == nil && m.givesWay(o) && !m.standsStill(o) {
					seen[o.ID] = true
					cand = append(cand, o)
				}
			}
		}
	}
	sort.Slice(cand, func(a, b int) bool { return cand[a].ID < cand[b].ID })
	for _, o := range cand {
		c, key := m.cutoverAhead(o, m.Nodes[o.SourceNode])
		if c == nil {
			continue
		}
		m.yieldPause(o, c, key)
	}
}

// yieldPause pauses a running copy for the final copy c (gate key).
// m.mu held.
func (m *Manager) yieldPause(j, c *Job, key string) bool {
	if j.State != "syncing" || !m.givesWay(j) || j.Stopping != nil {
		return false
	}
	if len(j.Passes) > 0 {
		j.paceQueued = j.Passes[len(j.Passes)-1].Start // its place in the line: when this copy started
	}
	j.pacePaused, j.yieldTo, j.yieldKey = cutoverWaitWords(c, key), c.Name, key
	if err := m.stopPass(j); err != nil {
		j.pacePaused, j.yieldTo, j.yieldKey = "", "", ""
		return false
	}
	m.save()
	return true
}
