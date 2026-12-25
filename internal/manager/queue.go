package manager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// Copies take turns.
//
// On the lab, two copies reading from one ESXi host at once were each a
// small fraction as fast as one alone (1-10 MB/s against 32-54 MB/s); a
// host elsewhere may take several. What else is shared between copies
// gets the same treatment: a copy passes through gates, and waits when one
// of them is full.
//
//   - the platform host it reads from (an ESXi host), when the reader says
//     which (inventory.Machine.Host): starts at 1 at once;
//   - the cluster it reads from, where the hosts share one storage (a Nutanix
//     cluster: inventory.Machine.StorageCluster): every number of a host,
//     once for each node of the cluster;
//   - the datastore the new VM writes to (an HCI destination's storage;
//     destinations on the same datastore share it): starts at 4;
//   - the site, when the source is read through a collector or reaches the
//     manager from another site: the link between the sites; starts at 4;
//   - all copies of this manager together: a ceiling only.
//
// How many at once a host, datastore or site takes is found by the manager
// while copies run (pace.go): one more is tried when the running ones have
// been measured, and kept when the total grows clearly and the platform
// does not answer slower; taken back otherwise, and lowered when it gets
// slower later. The numbers in Settings are ceilings (and, for hosts, a
// fixed number instead). A machine that waits says what it waits for and
// its place in that line.
//
// A cutover never waits for another machine's copy: neither its final copy, nor
// the copies before it (its own or its application group's: forCutover), nor
// the one made ahead of its planned time (aheadDue). The machines of one group
// take turns among themselves: forty that are cut over together do not read one
// host at once while they all still serve.

// turnKey is what the turns of a host go by: the platform and the host of a
// source, or "" when the source does not say.
func turnKey(n *Node) string {
	if n == nil || n.Machine == nil || n.Machine.Host == "" {
		return ""
	}
	return n.Machine.Platform + "/" + n.Machine.Host
}

const (
	gateHost = iota
	gateCluster
	gateStore
	gateSite
	gateTotal
)

// clusterKey: the cluster a source is read from, "" for any other source. A
// gate of its own and not turnKey: a cutover's final copy has the host it
// reads for itself (cutoverfirst.go), and a cluster is too much for that. A
// first copy of days would be stopped by every cutover of another machine.
func clusterKey(n *Node) string {
	if n == nil || n.Machine == nil || n.Machine.StorageCluster == "" {
		return ""
	}
	return "@cluster:" + n.Machine.Platform + "/" + n.Machine.StorageCluster
}

// perHost: the gate goes by the numbers for one host.
func perHost(key string) bool {
	k := gateKind(key)
	return k == gateHost || k == gateCluster
}

const totalKey = "@total"

func gateKind(key string) int {
	switch {
	case key == totalKey:
		return gateTotal
	case strings.HasPrefix(key, "@cluster:"):
		return gateCluster
	case strings.HasPrefix(key, "@ds:"):
		return gateStore
	case strings.HasPrefix(key, "@site:"):
		return gateSite
	}
	return gateHost
}

// Where the manager starts before it has measured anything, and the most it
// goes to by itself when Settings say nothing.
const (
	storeStart, storeCeil = 4, 16
	siteStart, siteCeil   = 4, 16
	totalCeil             = 100
)

// gateStart: m.mu held.
func (m *Manager) gateStart(key string) int {
	switch gateKind(key) {
	case gateStore:
		return storeStart
	case gateSite:
		return siteStart
	}
	return m.gateNodes(key)
}

// gateNodes: how many hosts stand behind a gate that goes by the numbers for
// one. m.mu held.
func (m *Manager) gateNodes(key string) int {
	if hp := m.pace[key]; hp != nil && hp.nodes > 1 {
		return hp.nodes
	}
	return 1
}

// gateCeil is the most a gate goes to by itself. m.mu held.
func (m *Manager) gateCeil(key string) int {
	switch gateKind(key) {
	case gateStore:
		return orDefault(m.Options.CopiesPerDatastoreMax, storeCeil)
	case gateSite:
		return orDefault(m.Options.CopiesPerSiteMax, siteCeil)
	case gateTotal:
		return orDefault(m.Options.CopiesTotalMax, totalCeil)
	}
	return m.paceCeil() * m.gateNodes(key)
}

func orDefault(v, def int) int {
	if v > 0 {
		return v
	}
	return def
}

// gateLimit is how many copies may pass a gate at once now. m.mu held.
func (m *Manager) gateLimit(key string) int {
	switch gateKind(key) {
	case gateHost, gateCluster:
		return m.hostLimit(key)
	case gateTotal:
		return m.gateCeil(key)
	}
	n := m.paceLimit(key)
	if hp := m.pace[key]; hp != nil {
		n += hp.extra
	}
	if c := m.gateCeil(key); n > c {
		n = c
	}
	return n
}

// gateLabel says a gate in words.
func gateLabel(key string) string {
	switch gateKind(key) {
	case gateCluster:
		return "cluster " + paceHost(key)
	case gateStore:
		return "datastore " + strings.TrimPrefix(key, "@ds:")
	case gateSite:
		return "the site of " + strings.TrimPrefix(key, "@site:")
	case gateTotal:
		return "this manager (all copies together)"
	}
	return "host " + paceHost(key)
}

// storeOf: the name (or id) of the datastore j's new VM is on, or goes to:
// where it was made, else what the machine itself says (its settings, its
// target), else its destination's. "" = the platform chooses. The same
// order as driverFor. A machine sent to a datastore of its own was counted
// on its destination's (a site, 2026-12-23: a file server on one array held
// back the VMs of another). m.mu held.
func (m *Manager) storeOf(j *Job) string {
	if (j.VM != nil || j.roomTaken) && j.Store != "" {
		return j.Store
	}
	if j.VM != nil && j.Made != nil && j.Made.Storage != "" {
		return j.Made.Storage
	}
	if s := j.Params["storage"]; s != "" {
		return s
	}
	if j.Target != nil && j.Target.Datastore != "" {
		return j.Target.Datastore
	}
	if d := m.Dests[j.Destination]; d != nil {
		return d.Params["storage"]
	}
	return ""
}

// storeKey: the datastore the job's new VM writes to. m.mu held.
func (m *Manager) storeKey(j *Job) string {
	d := m.Dests[j.Destination]
	if d == nil {
		return "@ds:" + j.Destination
	}
	if d.Driver == "scp" {
		st := m.storeOf(j)
		if st == "" {
			st = "(default)"
		}
		return "@ds:" + st + " of scp " + d.Params["connection"] + "/" + d.Params["pool"]
	}
	if d.Driver == "hci" {
		where := d.Params["connection"]
		if where == "" {
			where = d.Params["url"]
		}
		st := m.storeOf(j)
		if st == "" {
			st = "(default)"
		}
		return "@ds:" + st + " of " + where
	}
	return "@ds:" + d.Name
}

// siteKey: the other site a source is read at (its collector or Hyper-V
// host, or the address it reaches the manager from), "" for this site.
func siteKey(n *Node) string {
	switch {
	case n == nil:
		return ""
	case n.Via != "":
		return "@site:" + n.Via
	case n.WAN:
		return "@site:" + hostOf(n.Remote)
	}
	return ""
}

// gatesOf: the gates a copy of j passes, the host first. m.mu held.
func (m *Manager) gatesOf(j *Job, src *Node) []string {
	g := make([]string, 0, 4)
	if k := turnKey(src); k != "" {
		g = append(g, k)
	}
	if k := clusterKey(src); k != "" {
		m.paceOf(k).nodes = src.Machine.StorageNodes
		g = append(g, k)
	}
	g = append(g, m.storeKey(j))
	if k := siteKey(src); k != "" {
		g = append(g, k)
	}
	return append(g, totalKey)
}

// runIdx: the copies running, by gate. Entries may be stale (a copy that
// ended meanwhile): readers look at the state.
type runIdx map[string][]*Job

// A machine whose copy is over and whose new VM waits for its application
// group (Job.GroupWait) reads nothing any more: it holds no turn.
func running(j *Job) bool {
	return (j.State == "syncing" || j.State == "cutover") && j.GroupWait == nil
}

func (m *Manager) buildRunIdx() runIdx {
	idx := runIdx{}
	m.waveRun = map[string]int{}
	for _, j := range m.Jobs {
		if j.Wave != "" && j.State == "syncing" {
			m.waveRun[j.Wave]++
		}
		if running(j) {
			for _, k := range m.gatesOf(j, m.Nodes[j.SourceNode]) {
				idx[k] = append(idx[k], j)
			}
		}
	}
	return idx
}

// runIdxAdd notes a copy that started during a scheduler round. m.mu held.
func (m *Manager) runIdxAdd(j *Job, src *Node) {
	if m.idx == nil {
		return
	}
	if m.waveRun != nil && j.Wave != "" {
		m.waveRun[j.Wave]++
	}
	for _, k := range m.gatesOf(j, src) {
		m.idx[k] = append(m.idx[k], j)
	}
}

// busyAt: the copies running through gate k now, other than j.
func busyAt(idx runIdx, k string, j *Job) []*Job {
	var out []*Job
	for _, o := range idx[k] {
		if o != j && running(o) {
			out = append(out, o)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Name < out[b].Name })
	return out
}

// hostBusy: the jobs copying from the host of src right now, other than j.
// m.mu held.
func (m *Manager) hostBusy(j *Job, src *Node) []*Job {
	h := turnKey(src)
	if h == "" {
		return nil
	}
	idx := m.idx
	if idx == nil {
		idx = m.buildRunIdx()
	}
	return busyAt(idx, h, j)
}

// blockedBy: the first gate of j that is full, and the copies in it ("" when
// none is). m.mu held.
func (m *Manager) blockedBy(j *Job, src *Node) (string, []*Job) {
	full, busy := m.fullGates(j, src)
	if len(full) == 0 {
		return "", nil
	}
	return full[0], busy[full[0]]
}

// fullGates: the gates of j that are full, and the copies in them that it takes
// turns with. m.mu held.
func (m *Manager) fullGates(j *Job, src *Node) ([]string, map[string][]*Job) {
	idx := m.idx
	if idx == nil {
		idx = m.buildRunIdx()
	}
	var full []string
	busy := map[string][]*Job{}
	first := m.goesFirst(j)
	for _, k := range m.gatesOf(j, src) {
		b := busyAt(idx, k, j)
		if first {
			b = m.ofItsGroup(j, b)
		}
		if len(b) >= m.gateLimit(k) || !m.flowTakes(j, k, len(b)) {
			full = append(full, k)
			busy[k] = b
		}
	}
	return full, busy
}

// goesFirst: the copy that j makes now does not stand in the line behind other
// machines' copies. m.mu held.
func (m *Manager) goesFirst(j *Job) bool { return j.AheadOfLine || m.forCutover(j) || m.aheadDue(j) }

// ofItsGroup: those of js that a copy of j takes turns with all the same: the
// others that the cutover of its application group makes before the final
// copies. Not the copy right before j's own final one: the application may be
// down by then. m.mu held.
func (m *Manager) ofItsGroup(j *Job, js []*Job) (out []*Job) {
	if j.AheadOfLine || j.ThenCutover || j.cutoverNow || !m.groupKeepsCopies(j) {
		return nil
	}
	for _, o := range js {
		if o.AppGroup == j.AppGroup && m.groupKeepsCopies(o) {
			out = append(out, o)
		}
	}
	return out
}

// queueIfBusy makes j wait when a gate it passes is full, and reports
// whether it waits. m.mu held.
func (m *Manager) queueIfBusy(j *Job, src *Node) bool {
	full, busy := m.fullGates(j, src)
	if len(full) == 0 {
		return false
	}
	// It is time to try one more at every gate that is full: the copy starts
	// as that try. Gates that let as many copies through are full together,
	// for ever if each waited to be the only one.
	if m.paceTry(j, full, busy) {
		return false
	}
	key := full[0]
	behind := ""
	if b := busy[key]; len(b) > 0 {
		behind = b[0].Name
	}
	limit := m.gateLimit(key)
	if n := len(busy[key]); n < limit && n > 0 {
		limit = n // one more only after a look at those (flowTakes)
	}
	if j.QueuedAt == nil {
		now := time.Now()
		j.QueuedAt, j.WaitFrom = &now, nil
		if j.State != "failed" {
			j.Detail = "" // of something before this copy; queueTick says the place in the line
		}
		auto := gateKind(key) == gateStore || gateKind(key) == gateSite || perHost(key) && m.paceAuto()
		how := map[bool]string{true: "as far as the manager has found (it tries one more from time to time)", false: "(the number set in Settings)"}[auto]
		var msg string
		f := trace.F{"waits_for": gateLabel(key), "behind": behind, "at_once": limit, "automatic": auto}
		if gateKind(key) == gateHost {
			msg = fmt.Sprintf("this copy waits its turn: %q is being copied from the same host (%s), which takes %d at once %s. It starts by itself", behind, src.Machine.Host, limit, how)
			f["host"] = src.Machine.Host
		} else {
			msg = fmt.Sprintf("this copy waits its turn: %s takes %d copies at once %s, and %d run there now. It starts by itself", gateLabel(key), limit, how, len(busy[key]))
		}
		j.logStep(trace.Info, "copy.wait-turn", trace.PhStart, msg, f)
		m.save()
	}
	j.QueuedBehind, j.queueKey, j.QueueFor = behind, key, gateLabel(key)
	return true
}

// sayInLine adds to the answer of an order to copy that the copy waits its
// turn, for what, and its place in that line.
func (m *Manager) sayInLine(id string, out map[string]interface{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	if j == nil || j.QueuedAt == nil {
		return
	}
	pos, n := 1, 0
	for _, o := range m.Jobs {
		if o.QueuedAt == nil || o.Paused || o.queueKey != j.queueKey {
			continue
		}
		n++
		if o.QueuedAt.Before(*j.QueuedAt) || o.QueuedAt.Equal(*j.QueuedAt) && o.ID < j.ID {
			pos++
		}
	}
	out["queued"], out["queue_for"], out["queue_pos"], out["queue_len"] = true, j.QueueFor, pos, n
}

// queueTick starts the waiting copies whose gates have room, those of a cutover
// first and then the one that waited longest, and gives each one still waiting
// its place in its line. m.mu held.
func (m *Manager) queueTick() {
	var q []*Job
	for _, j := range m.Jobs {
		if j.QueuedAt != nil && !j.Paused {
			q = append(q, j)
		}
	}
	if len(q) == 0 {
		return
	}
	if m.idx == nil {
		m.idx = m.buildRunIdx()
		defer func() { m.idx = nil }()
	}
	first := map[*Job]bool{}
	for _, j := range q {
		first[j] = m.goesFirst(j)
	}
	sort.Slice(q, func(a, b int) bool {
		if first[q[a]] != first[q[b]] {
			return first[q[a]]
		}
		if !q[a].QueuedAt.Equal(*q[b].QueuedAt) {
			return q[a].QueuedAt.Before(*q[b].QueuedAt)
		}
		return q[a].ID < q[b].ID
	})
	lines, away := map[string][]*Job{}, map[*Job]bool{}
	var order []string
	for _, j := range q {
		if j.busy != "" {
			continue
		}
		switch j.State {
		case "ready", "synced", "failed":
		default:
			j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen = nil, "", "", 0, 0 // cut over, removed from the turn by something else
			continue
		}
		since := *j.QueuedAt
		if j.WaitFrom != nil {
			since = *j.WaitFrom // a paused copy: only its waiting counts
		}
		if away[j] = m.pcAway(j, false); away[j] {
			// It keeps its place, and the next one goes.
		} else if err := m.startPass(j, false); err != nil {
			// The source or the new VM is not there any more: the turn is
			// given up; a schedule tries again at its next time.
			j.QueuedAt, j.QueuedBehind, j.QueueFor, j.QueuePos, j.QueueLen = nil, "", "", 0, 0
			j.logStep(trace.Warn, "copy.wait-turn", trace.PhFail, "the copy that waited its turn could not be started: "+err.Error(), nil)
			if j.IntervalMin > 0 {
				j.NextSync = time.Now().Add(2 * time.Minute)
			}
			m.save()
			continue
		}
		if j.QueuedAt == nil {
			j.WaitFrom = nil
			j.logStep(trace.Info, "copy.wait-turn", trace.PhOK, fmt.Sprintf("its turn came after %s: the copy starts", m.now().Sub(since).Round(time.Second)), nil)
			continue
		}
		if j.queueKey == "" { // a PC away since before this manager started
			j.Detail = awayInLine
			continue
		}
		if _, ok := lines[j.queueKey]; !ok {
			order = append(order, j.queueKey)
		}
		lines[j.queueKey] = append(lines[j.queueKey], j)
	}
	for _, k := range order {
		js := lines[k]
		limit := m.gateLimit(k)
		if n := len(busyAt(m.idx, k, nil)); flowGate(k) && n < limit && n >= m.paceLimit(k) {
			limit = n // as above
		}
		for i, j := range js {
			if j.QueuePos != i+1 || j.QueueLen != len(js) || away[j] != (j.Detail == awayInLine) && j.State != "failed" {
				j.QueuePos, j.QueueLen = i+1, len(js)
				// "waits: ...": what it waited for before it came into the line.
				if j.State != "failed" && (j.Detail == "" || strings.HasPrefix(j.Detail, "waits its turn") || strings.HasPrefix(j.Detail, "waits: ") && j.SourceWait == nil && j.CollectorWait == nil && j.ReaderWait == nil) {
					j.Detail = fmt.Sprintf("waits its turn: %s takes %d at once; place %d of %d in its line", gateLabel(k), limit, i+1, len(js))
				}
				if away[j] && j.State != "failed" {
					j.Detail = awayInLine
				}
				m.save()
			}
		}
	}
}
