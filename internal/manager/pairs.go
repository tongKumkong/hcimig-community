package manager

// Machines that stand in for each other are cut over one after the other.
//
// A second server is there so that the work goes on while the first is away. Given one
// time for both, as a wave and an application group do, hcimig took the two off in the
// same minutes: the one outage that they were bought to avoid. Now one of them waits
// until the other works on its new VM (pairWaits), by itself:
//
//   - the one that does not do the work at that moment goes first (plansDue): nobody
//     notices that it is off, and the work moves once and not twice;
//   - an application group that holds both cuts over in parts, each part by the rules
//     of the group (groupParts, appgroupcut.go);
//   - where all of them do the work at the same time (domain controllers, Network Load
//     Balancing), up to half of them are off together.
//
// What makes a pair is what the machines say themselves: their cluster, the address that
// moves between them, the domain, who sends its changes to whom. Programs with a way of
// their own to stand in for each other (a control room's, a telephone system's) say
// nothing, but their makers ask for a network on which only the two are: with names that
// differ in one character that makes a pair too (ownLines). Names alone make none, and
// neither do machines of two customers, who can have the same private addresses.
//
// Job.Params["pair_wait"]="off", of either of the two, lets both go at once.

import (
	"errors"
	"sort"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// pairIdx: the sources by what others know them by. It holds their ids.
type pairIdx struct {
	named map[string][]string // by host name, by the name here, by address
	alike map[string][]string // by what several of them have in common
	knows map[string][]string // a source: those that name it, or that it names
	lined map[string][]string // a source: the one that it has a network of its own with
	// called: those with a migration, by the name that they have in their network, those
	// of all sites together (samename.go).
	called map[string][]string
}

// pairsNow: the index of the scheduler's round, of the order or of the report that is
// being made (keepPairs), else one for this question. m.mu held.
func (m *Manager) pairsNow() *pairIdx {
	switch {
	case m.pairs == nil:
		return m.buildPairs()
	case m.pairs.named == nil:
		*m.pairs = *m.buildPairs()
	}
	return m.pairs
}

// keepPairs has the index made once, at the first question, until the function that it
// returns is called. The machines of an order on many share theirs. m.mu held.
func (m *Manager) keepPairs() (done func()) {
	if m.pairs != nil {
		return func() {}
	}
	if m.pairs = m.many.pairsKept(m.now()); m.pairs == nil {
		m.pairs = &pairIdx{}
	}
	return func() { m.pairs = nil }
}

// buildPairs walks over all sources. m.mu held.
func (m *Manager) buildPairs() *pairIdx {
	m.pairsMade++
	x := &pairIdx{named: map[string][]string{}, alike: map[string][]string{}, knows: map[string][]string{}, called: map[string][]string{}}
	put := func(to map[string][]string, k, id string) { // one source after the other
		if l := to[k]; len(l) == 0 || l[len(l)-1] != id {
			to[k] = append(l, id)
		}
	}
	nets := map[string][]string{}
	for id, n := range m.Nodes {
		if n.Kind != "agent" || n.Machine == nil {
			continue
		}
		site := wanSite(n) + "|" // (another site can have the same names and addresses)
		for _, name := range []string{n.Name, n.Machine.Hostname} {
			if k := inventory.HostKey(name); k != "" {
				put(x.named, site+k, id)
			}
		}
		for _, a := range nodeIPs(n) {
			if a = inventory.PlainAddr(a); a != "" {
				put(x.named, site+a, id)
			}
		}
		for _, s := range m.standInsOf(n) {
			for _, k := range alikeKeys(s) {
				put(x.alike, site+k, id)
			}
		}
		for _, k := range netKeys(n) {
			put(nets, site+k, id)
		}
		if k := inventory.HostKey(m.nameIn(n)); k != "" {
			put(x.called, k, id)
		}
	}
	x.lined = m.ownLines(nets)
	know := func(a, b *Node) {
		if !contains(x.knows[a.ID], b.ID) {
			x.knows[a.ID] = append(x.knows[a.ID], b.ID)
		}
	}
	for _, n := range m.Nodes {
		if n.Kind != "agent" || n.Machine == nil {
			continue
		}
		var others []*Node
		for _, s := range m.standInsOf(n) {
			for _, w := range s.With {
				others = append(others, m.nodeCalled(x, n, w))
			}
		}
		for _, r := range m.rolesAt(n) {
			for _, w := range sameData(r) {
				others = append(others, m.nodeCalled(x, n, w))
			}
		}
		if j := m.jobAt(n); j != nil {
			for _, id := range j.PairJobs {
				if o := m.Jobs[id]; o != nil {
					others = append(others, m.Nodes[o.SourceNode])
				}
			}
		}
		for _, o := range others {
			if o != nil {
				know(n, o)
				know(o, n)
			}
		}
	}
	return x
}

// netKeys: the networks that n is on, each by what its platform calls it, else by its
// subnet.
func netKeys(n *Node) (out []string) {
	for _, c := range n.Machine.NICs {
		if c.Network != "" {
			out = append(out, n.Conn+"|"+c.Network)
		} else if s := c.Subnet(); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// ownLines: of nets, the sources by the networks they are on, the pairs that have one of
// their own. Their names differ in one character, and both are on another network as well,
// with more machines: so this manager knows what is around them. m.mu held.
func (m *Manager) ownLines(nets map[string][]string) map[string][]string {
	among := map[string]bool{}
	for _, ids := range nets {
		for _, id := range ids {
			among[id] = among[id] || len(ids) > 2
		}
	}
	out := map[string][]string{}
	for _, ids := range nets {
		if len(ids) != 2 || !among[ids[0]] || !among[ids[1]] || !namedAlike(m.Nodes[ids[0]].Name, m.Nodes[ids[1]].Name) {
			continue
		}
		out[ids[0]], out[ids[1]] = []string{ids[1]}, []string{ids[0]}
	}
	return out
}

// namedAlike: the two host names are the same but for one letter or digit.
func namedAlike(a, b string) bool {
	a, b = inventory.HostKey(a), inventory.HostKey(b)
	if len(a) != len(b) {
		return false
	}
	at := -1
	for i := range []byte(a) {
		if a[i] != b[i] {
			if at >= 0 {
				return false
			}
			at = i
		}
	}
	word := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' }
	return at >= 0 && word(a[at]) && word(b[at])
}

// alikeKeys: what the machines that do the work of s say alike.
func alikeKeys(s inventory.StandIn) (out []string) {
	if s.Kind == inventory.StandDomain && s.Name != "" {
		return []string{s.Kind + "|" + s.Name}
	}
	for _, a := range s.Addrs {
		out = append(out, s.Kind+"|"+s.Name+"|"+a)
	}
	return out
}

// sameData: the machines that hold the data of r too, as far as they are known. One that
// has only subscribed to some of it does not take over, and of an Oracle's connections
// nothing says that they go to a standby.
func sameData(r inventory.Role) []string {
	if r.State == inventory.RoleStopped || r.Link == inventory.LinkSubscribes || r.Kind == inventory.RoleOracle && r.Partners == "" {
		return nil
	}
	return r.With
}

// jobAt: the job that n is the source of, nil for none. m.mu held.
func (m *Manager) jobAt(n *Node) *Job {
	if j := m.Jobs[n.JobID]; j != nil && j.SourceNode == n.ID {
		return j
	}
	return nil
}

// standInsOf: who stands in for n. Its job keeps what it said before its cutover began:
// what was stopped for the final copy is gone from its word. m.mu held.
func (m *Manager) standInsOf(n *Node) []inventory.StandIn {
	if j := m.jobAt(n); j != nil {
		return j.StandIns
	}
	return standIns(n)
}

// rolesAt: the roles of n by its own word now, or by that of its copied disks; from the
// start of its cutover on those of that moment. m.mu held.
func (m *Manager) rolesAt(n *Node) []inventory.Role {
	j := m.jobAt(n)
	if l := rolesOf(j); l != nil && (len(n.Machine.Roles) == 0 || j.State == "cutover" || j.State == "done" || cutoverHeld(j)) {
		return l
	}
	return n.Machine.Roles
}

// nodeCalled: the source that the machine of from means by a name or an address it has
// for another one; nil when this manager knows none, or cannot tell which. Of several
// records of one name the one that is migrated counts. m.mu held.
func (m *Manager) nodeCalled(x *pairIdx, from *Node, with string) *Node {
	var jobs, rest []*Node
	for _, id := range x.named[wanSite(from)+"|"+inventory.HostKey(with)] {
		if n := m.Nodes[id]; n == nil || n == from || m.strangers(from, n) {
			continue
		} else if m.jobAt(n) != nil {
			jobs = append(jobs, n)
		} else {
			rest = append(rest, n)
		}
	}
	if len(jobs) == 0 {
		jobs = rest
	}
	if len(jobs) != 1 {
		return nil
	}
	return jobs[0]
}

// strangers: a and b belong to two accounts, and one of these does not see the other's.
// m.mu held.
func (m *Manager) strangers(a, b *Node) bool {
	return m.ownerOf(a) != m.ownerOf(b) && (m.unseen(a, b) || m.unseen(b, a))
}

// ownerOf: the account that a source belongs to, "" for an admin's. m.mu held.
func (m *Manager) ownerOf(n *Node) string {
	if j := m.jobAt(n); j != nil {
		return j.Account
	}
	return n.Account
}

// unseen: somebody sees the source a and not b: what is said at a does not name b. m.mu
// held.
func (m *Manager) unseen(a, b *Node) bool {
	for _, acc := range m.Accounts {
		if acc != nil && acc.Role != RoleAdmin && m.seesNode(acc, a) && !m.seesNode(acc, b) {
			return true
		}
	}
	return false
}

// pairSet: the machines that do the same work as another one, by their jobs, and how many
// of them all may be away at the same time.
type pairSet struct {
	of   []pairOf
	room int
}

type pairOf struct {
	*Job
	line bool // known by nothing but their own network and their names (ownLines)
}

// pairSets: those of j. m.mu held.
func (m *Manager) pairSets(j *Job) (out []pairSet) {
	src := m.Nodes[j.SourceNode]
	if src == nil || src.Machine == nil {
		return nil
	}
	x := m.pairsNow()
	add := func(ids, lined []string, all bool) {
		s, seen := pairSet{room: 1}, map[string]bool{src.ID: true}
		for i, id := range append(ids[:len(ids):len(ids)], lined...) {
			n := m.Nodes[id]
			if n == nil || seen[id] || m.strangers(src, n) {
				continue
			}
			seen[id] = true // counted also where nothing is to be done with it: it does the work
			if k := m.jobAt(n); k != nil {
				s.of = append(s.of, pairOf{k, i >= len(ids)})
			}
		}
		if half := len(seen) / 2; all && half > 1 {
			s.room = half
		}
		if len(s.of) > 0 {
			sort.Slice(s.of, func(a, b int) bool { return s.of[a].Name < s.of[b].Name })
			out = append(out, s)
		}
	}
	one := append([]string(nil), x.knows[src.ID]...)
	for _, s := range m.standInsOf(src) {
		var ids []string
		for _, k := range alikeKeys(s) {
			ids = append(ids, x.alike[wanSite(src)+"|"+k]...)
		}
		if s.Kind == inventory.StandBalance || s.Kind == inventory.StandDomain {
			add(ids, nil, true)
		} else {
			one = append(one, ids...)
		}
	}
	add(one, x.lined[src.ID], false)
	return out
}

// pairOff: a person lets j and k be off at the same time.
func pairOff(j, k *Job) bool { return j.Params["pair_wait"] == "off" || k.Params["pair_wait"] == "off" }

// pairOnAgain: the cutovers of j and of the machines that stand in for it wait for each
// other again, also where that was switched off at one of these. m.mu held.
func (m *Manager) pairOnAgain(j *Job) {
	defer m.keepPairs()()
	for _, s := range m.pairSets(j) {
		for _, k := range s.of {
			if k.Params["pair_wait"] != "off" || m.unseen(m.Nodes[j.SourceNode], m.Nodes[k.SourceNode]) {
				continue
			}
			delete(k.Params, "pair_wait")
			k.logStep(trace.Info, "job.option", trace.PhOK, "changed at "+j.Name+": the cutovers of the two wait for each other again", trace.F{"pair_wait": true})
			m.save()
		}
	}
}

// groupAtOnce: whether those of a group's machines that stand in for each other wait for
// each other. m.mu held.
func (m *Manager) groupAtOnce(js []*Job, at bool, by string) {
	defer m.keepPairs()()
	for _, j := range js {
		if j.State == "done" || j.State == "cutover" || len(m.pairSets(j)) == 0 {
			continue
		}
		if on := j.Params["pair_wait"] != "off"; on == at {
			if j.Params == nil {
				j.Params = map[string]string{}
			}
			if j.Params["pair_wait"] = "off"; !at {
				delete(j.Params, "pair_wait")
			}
			j.logStep(trace.Info, "job.option", trace.PhOK, "chosen by "+by+" for its application group: machines that stand in for each other "+
				map[bool]string{true: "are cut over at once", false: "are cut over one after the other"}[at], trace.F{"pair_wait": !at})
			m.save()
		}
		if !at {
			m.pairOnAgain(j)
		}
	}
}

// PairWait is the machine that a cutover waits for because the two stand in for each
// other.
type PairWait struct {
	Job  string `json:"job"` // "" with Name: not everybody who sees the one sees the other
	Name string `json:"name"`
	why  string // "srv2, which stands in for srv1, is being cut over"
}

// pairWaits: a machine that stands in for the source of j is away itself: the cutover of
// j waits for it. nil: none is. planned: nobody is there to see to it: one whose cutover
// failed, or was taken back, is waited for as well, for the next could go the same way.
// m.mu held.
func (m *Manager) pairWaits(j *Job, planned bool) *PairWait {
	w, _ := m.pairAway(j, planned, false)
	return w
}

// pairAway: as pairWaits. all: also one that a person said is not waited for; off: it is
// such a one. m.mu held.
func (m *Manager) pairAway(j *Job, planned, all bool) (w *PairWait, off bool) {
	if _, left := m.cutLeftOff(j); left || !m.srcServes(j) {
		return nil, false // it does no work now: nothing is taken away
	}
	for _, s := range m.pairSets(j) {
		var first *PairWait
		away := 0
		for _, k := range s.of {
			is := m.awayNow(k.Job, planned)
			if is == "" || !all && pairOff(j, k.Job) {
				continue
			}
			if away++; first == nil {
				first, off = m.pairNamed(j, k.Job), pairOff(j, k.Job)
				how := ", which stands in for "
				if k.line {
					how = ", which has a network of its own with "
				}
				first.why = orText(first.Name, "another machine") + how + j.Name + ", " + is
			}
		}
		if away >= s.room {
			return first, off
		}
	}
	return nil, false
}

// pairNamed: k as it is named at j: not where somebody sees j and not k. m.mu held.
func (m *Manager) pairNamed(j, k *Job) *PairWait {
	if m.unseen(m.Nodes[j.SourceNode], m.Nodes[k.SourceNode]) {
		return &PairWait{}
	}
	return &PairWait{Job: k.ID, Name: k.Name}
}

// pairView: what the Cut over and the Plan dialog say of the machines that stand in for
// this one.
type pairView struct {
	*PairWait            // the one that is away: a cutover chosen now would wait for it
	Waits     string     `json:"waits,omitempty"` // and why
	Off       bool       `json:"off,omitempty"`   // a person said that the two do not wait for each other
	Planned   []pairPlan `json:"planned,omitempty"`
}

// pairPlan: one whose own cutover is planned, or that of its application group.
type pairPlan struct {
	PairWait
	At   time.Time `json:"at"`
	Line bool      `json:"own_network,omitempty"` // known by nothing but their own network and their names
	Off  bool      `json:"off,omitempty"`
}

// pairViewOf: nil when there is nothing to say. m.mu held.
func (m *Manager) pairViewOf(j *Job) *pairView {
	v := pairView{PairWait: m.pairWaits(j, false)}
	if v.PairWait == nil {
		v.PairWait, v.Off = m.pairAway(j, false, true)
	}
	if v.PairWait != nil {
		v.Waits = v.why
	}
	for _, s := range m.pairSets(j) {
		for _, k := range s.of {
			if at := m.plannedAt(k.Job); at != nil && s.room == 1 && k.State != "done" {
				v.Planned = append(v.Planned, pairPlan{PairWait: *m.pairNamed(j, k.Job), At: *at, Line: k.line, Off: pairOff(j, k.Job)})
			}
		}
	}
	if v.PairWait == nil && v.Planned == nil {
		return nil
	}
	return &v
}

// awayNow: what keeps the machine of k from standing in for another one now, as the end
// of a sentence about it; "" for nothing. m.mu held.
func (m *Manager) awayNow(k *Job, planned bool) string {
	src := m.Nodes[k.SourceNode]
	_, leftOff := m.cutLeftOff(k)
	switch {
	case k.State == "done":
		switch c := k.Check; {
		case c == nil || c.isUp() || c.State == checkOff:
			return ""
		case c.State == checkLook && !c.wayOnly():
			return "needs a look after its cutover"
		case m.now().Sub(c.Since) < checkStopAfter:
			return "is not checked yet after its cutover"
		}
		return ""
	case k.State == "cutover", k.ThenCutover, k.hookAsking, k.RetryAt != nil && k.RetryFinal, m.groupKeepsCopies(k):
		return "is being cut over"
	case wentBackNow(k):
		if planned || leftOff {
			return "went back to its source after its cutover"
		}
		return ""
	case cutoverHeld(k):
		return "is in its cutover, which waits for a person"
	case k.State == "failed" && (leftOff || planned && len(k.Passes) > 0 && k.Passes[len(k.Passes)-1].Final):
		return "is not cut over: its cutover failed"
	case src != nil && src.Machine != nil && src.Machine.BootImage:
		return "is started from the hcimig boot image"
	}
	return ""
}

// pairJobs: the jobs of the machines that the source of j takes turns with, for the
// time of its cutover, in which the two no longer see each other. m.mu held.
func (m *Manager) pairJobs(j *Job) (out []string) {
	for _, s := range m.pairSets(j) {
		for _, k := range s.of {
			if s.room == 1 && !contains(out, k.ID) {
				out = append(out, k.ID)
			}
		}
	}
	return out
}

// inCharge: is the work of the machines that stand in for each other done by the source
// of j now? 2: yes, it has their address or sends its changes to the others; 0: no;
// 1: not known. m.mu held.
func (m *Manager) inCharge(j *Job) int {
	if !m.srcServes(j) {
		return 0
	}
	known := 1
	for _, s := range j.StandIns {
		if s.Kind != inventory.StandCluster && s.Kind != inventory.StandAddress || len(s.Addrs) == 0 {
			continue
		}
		if here, says := m.sharedHere(j, s.Addrs); len(here) > 0 {
			return 2
		} else if says {
			known = 0
		}
	}
	for _, r := range m.rolesAt(m.Nodes[j.SourceNode]) {
		switch {
		case len(sameData(r)) == 0 && r.Partners == "":
		case r.Link == inventory.LinkFollows:
			known = 0
		case r.Link == "" && inventory.SecondCopy(r):
			return 2
		}
	}
	return known
}

// plansDue: the jobs whose planned cutover is due and that nothing keeps from being
// looked at, in the order in which they are: of two that stand in for each other the one
// that does the work now comes last. m.mu held.
func (m *Manager) plansDue(now time.Time) (due []*Job) {
	for _, j := range m.Jobs {
		m.planHeldLook(j)
		m.platLookDue(j, now)
		if m.lateCutover(j, now) || j.CutoverPlan == nil || now.Before(*j.CutoverPlan) || j.busy != "" || j.Claimed != nil {
			continue
		}
		due = append(due, j)
	}
	m.pairOrder(due)
	return due
}

// pairOrder sorts jobs so that of two that stand in for each other the one that does the
// work now comes last. Where that is not known it is mostly the one with the first name.
// m.mu held.
func (m *Manager) pairOrder(js []*Job) {
	if len(js) < 2 {
		return
	}
	at := map[*Job]int{}
	for _, j := range js {
		at[j] = m.inCharge(j)
	}
	sort.Slice(js, func(a, b int) bool {
		if at[js[a]] != at[js[b]] {
			return at[js[a]] < at[js[b]]
		}
		return js[a].Name+"\x00"+js[a].ID > js[b].Name+"\x00"+js[b].ID
	})
}

// pairUntil: until when a cutover that is due since at may wait for another machine: that
// one's cutover takes its time. Longer than for other reasons, and to the end of the
// window that at lies in. m.mu held.
func (m *Manager) pairUntil(j *Job, at time.Time) time.Time {
	until := at.Add(copyBeforeMax)
	if w := m.Waves[j.Wave]; w != nil && w.WindowEnd != nil && w.WindowEnd.After(until) && !at.After(*w.WindowEnd) && (w.WindowStart == nil || !at.Before(*w.WindowStart)) {
		until = *w.WindowEnd
	}
	return until
}

// planWaitsForPair: the planned cutover of j, due since at, waits for a machine that
// stands in for it: why, "" when it does not. m.mu held.
func (m *Manager) planWaitsForPair(j *Job, at time.Time) string {
	w := m.pairWaits(j, true)
	if j.PairWait = w; w == nil {
		return ""
	}
	if until := m.pairUntil(j, at); j.CutoverUntil == nil || j.CutoverUntil.Before(until) {
		j.CutoverUntil = &until
	}
	return w.why
}

// cutoverAfterPair: a person orders the cutover of j while a machine that stands in for
// it is away: it waits for that one and starts by itself. Reports whether that is so.
// begins is called before the order takes the place of what was planned. m.mu held.
func (m *Manager) cutoverAfterPair(j *Job, begins func()) (waits bool, err error) {
	w := m.pairWaits(j, false)
	if w == nil {
		return false, nil
	}
	if why := m.cutoverHold(j); why != "" {
		return true, errors.New(why)
	}
	if j.State != "synced" {
		return true, errors.New("the cutover was not started, and nothing was changed: " + w.why + ". Ask for it again when that is over")
	}
	now := m.now()
	begins()
	waitOver(j)
	j.waitsToCutOver(now, w.why)
	until := m.pairUntil(j, now)
	j.PairWait, j.CutoverUntil = w, &until
	j.logStep(trace.Info, "cutover.plan", trace.PhStart, "the cutover waits: "+w.why+". The source keeps running. The cutover starts by itself when that is over, until "+clockAt(until), nil)
	m.save()
	return true, nil
}

// pairParts: of machines that are to cut over at one time, the ones that do so first, the
// ones that wait for one of these, and the ones that have none among them to stand in for
// them. all: as if nobody had switched that off. m.mu held.
func (m *Manager) pairParts(js []*Job, all bool) (first, second, alone []*Job) {
	defer m.keepPairs()()
	open := map[*Job]bool{}
	var order []*Job
	for _, j := range js {
		if j.State != "done" {
			open[j] = true
			order = append(order, j)
		}
	}
	m.pairOrder(order)
	goes := map[*Job]bool{}
	for _, j := range order {
		paired, full := false, false
		for _, s := range m.pairSets(j) {
			n := 0
			for _, k := range s.of {
				if !open[k.Job] || !all && pairOff(j, k.Job) {
					continue
				}
				if paired = true; goes[k.Job] {
					n++
				}
			}
			full = full || n >= s.room
		}
		switch {
		case !paired:
			alone = append(alone, j)
		case full:
			second = append(second, j)
		default:
			first, goes[j] = append(first, j), true
		}
	}
	return first, second, alone
}

// groupParts: which of a group's machines cut over together now, and which follow in a
// cutover of their own when these are checked, so that of two that stand in for each
// other one is at work all the time. What has none to stand in for it goes with the last
// part: until then the application runs. m.mu held.
func (m *Manager) groupParts(js []*Job, all bool) (now, later []*Job) {
	first, second, alone := m.pairParts(js, all)
	if len(second) == 0 {
		return append(first, alone...), nil
	}
	return first, append(second, alone...)
}

// planPairs: of machines whose cutover was planned for one time, those that will wait
// for another one of them.
type planPairs struct {
	Count int      `json:"count"`
	Names []string `json:"names"` // at most ten
}

func (m *Manager) planPairsOf(ids []string) planPairs {
	m.mu.Lock()
	defer m.mu.Unlock()
	var js []*Job
	for _, id := range ids {
		if j := m.Jobs[id]; j != nil {
			js = append(js, j)
		}
	}
	_, second, _ := m.pairParts(js, false)
	p := planPairs{Count: len(second), Names: append([]string{}, jobNames(second)...)}
	if len(p.Names) > 10 {
		p.Names = p.Names[:10]
	}
	return p
}

// covered: a machine that stands in for the source of j does the work while it is off
// with those of first. m.mu held.
func (m *Manager) covered(j *Job, first []*Job) bool {
	off := map[*Job]bool{}
	for _, k := range first {
		off[k] = true
	}
	for _, s := range m.pairSets(j) {
		for _, k := range s.of {
			if !k.line && !off[k.Job] && m.awayNow(k.Job, false) == "" {
				return true
			}
		}
	}
	return false
}

// jobNames: their names, in order.
func jobNames(js []*Job) (out []string) {
	for _, j := range js {
		out = append(out, j.Name)
	}
	sort.Strings(out)
	return out
}

// errPairWait: a group's cutover waits for a machine that stands in for one of its own.
type errPairWait struct{ *PairWait }

func (e errPairWait) Error() string { return e.why }

// groupWaits: the cutover of g, due since at and ordered by whom, starts by itself as soon
// as no machine is away that stands in for one of its own; w: the one it waits for now, as
// far as that is known. m.mu held.
func (m *Manager) groupWaits(g *AppGroup, at time.Time, by string, w *PairWait) {
	g.planFor(&at)
	g.PlanBy, g.PlanWaitFor = by, w
	m.groupMissedOver(g)
	if w != nil {
		g.PlanWait = w.why
	}
	g.PlanUntil = m.groupUntil(g, m.now())
}

// groupUntil: pairUntil for a group: the first of its windows that ends counts. m.mu held.
func (m *Manager) groupUntil(g *AppGroup, at time.Time) *time.Time {
	var until time.Time
	for _, j := range m.groupOpen(g) {
		if u := m.pairUntil(j, at); until.IsZero() || u.Before(until) {
			until = u
		}
	}
	return &until
}

// groupOpen: the machines of g that are still to cut over. m.mu held.
func (m *Manager) groupOpen(g *AppGroup) (out []*Job) {
	for _, j := range m.groupJobs(g.Name) {
		if j.State != "done" {
			out = append(out, j)
		}
	}
	return out
}
