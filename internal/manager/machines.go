package manager

import (
	"fmt"
	"math"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Lists by the manager, not the browser: GET /api/machines (one page of
// slim rows with facet counts) and GET /api/summary (the Today counts).
//
// The rows are built under m.mu as small structs (no JSON) and kept for a
// moment: filtering, sorting, counting and encoding happen outside the
// lock, so a page costs a pass over the rows, never an encode of the state.

// machineRow is one machine: a job, or a source without a job yet.
type machineRow struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"` // job | source
	Name     string `json:"name"`
	Source   string `json:"source,omitempty"`    // the source node's name
	SourceID string `json:"source_id,omitempty"` // node id
	State    string `json:"state,omitempty"`     // the job's state
	Status   string `json:"status"`              // as the console names it (see docs/api.md)
	Group    string `json:"group"`               // problem | ready | to-start | moving | done
	Turn     string `json:"turn"`                // you | auto | done
	Cause    string `json:"cause,omitempty"`     // problem cause key
	// Note: a quiet remark on a done machine ("started without the
	// hand-over to SCP: not in tenant X").
	Note string `json:"note,omitempty"`
	// Actions: what fixes this machine's problem, as /api/machines/act
	// actions (a hand-over that failed: handover, start-anyway; a first copy
	// that waits for a word on its host's clock: accept-clock).
	Actions     []string `json:"actions,omitempty"`
	Detail      string   `json:"detail,omitempty"` // at most 300 characters
	Why         string   `json:"why,omitempty"`    // what stopped it, in one line (reason.go)
	Site        string   `json:"site"`
	Platform    string   `json:"platform,omitempty"`
	Connection  string   `json:"connection,omitempty"`
	Datacenter  string   `json:"datacenter,omitempty"`
	Cluster     string   `json:"cluster,omitempty"`
	Host        string   `json:"host,omitempty"`
	Folder      string   `json:"folder,omitempty"`
	Destination string   `json:"destination,omitempty"`
	// Into: the SCP pool and tenant a machine goes into, in names ("Pool-A ·
	// finance"); its destination is then only the HCI behind the pool.
	Into string `json:"into,omitempty"`
	// Pool, Tenant: the SCP resource pool and tenant the machine goes
	// into, by name ("" = not through SCP, or no tenant): filters, facets
	// and group-by.
	Pool   string `json:"pool,omitempty"`
	Tenant string `json:"tenant,omitempty"`
	// InSCP: cut over and handed over: the new VM is in its tenant (or its
	// SCP group), so the list says "In SCP" and not "On HCI".
	InSCP bool `json:"in_scp,omitempty"`
	// NotAdapted: cut over, and nothing in the copied system was adapted
	// (Job.NotAdapted), or it was left as it is by choice ("asked"): the
	// lists say it as the machine's page does.
	NotAdapted string `json:"not_adapted,omitempty"`
	// Rule: the mapping rule (or default, or "the wave's target") that
	// placed the machine; "" when a person chose its place.
	Rule        string     `json:"rule,omitempty"`
	Wave        string     `json:"wave,omitempty"`
	OS          string     `json:"os,omitempty"`
	IPs         []string   `json:"ips,omitempty"`
	DiskBytes   int64      `json:"disk_bytes,omitempty"`
	Percent     int        `json:"percent,omitempty"` // of the copy under way
	LeftS       int64      `json:"left_s,omitempty"`  // the seconds it still takes; none while that is not known (timeleft.go)
	Online      bool       `json:"source_online"`
	Created     time.Time  `json:"created,omitempty"`
	CutoverPlan *time.Time `json:"cutover_plan,omitempty"`
	// Plan: where its cutover to come stands: planned | waiting (it was
	// ordered, or its time has come, and it could not start yet: CutoverWaits)
	// | missed (it did not start; until it is planned again, cut over or the
	// note is cleared).
	Plan string `json:"plan,omitempty"`
	orderView
	RetryAt  *time.Time `json:"retry_at,omitempty"`
	LastPass *time.Time `json:"last_pass,omitempty"`
	// OriginGone: the source VM is no longer listed by its connection.
	OriginGone bool `json:"origin_gone,omitempty"`
	// The source platform's own reference of the VM (ref, below) is sent
	// only when the call asks for it (?ref=1, machineRowRef): the console's
	// lists do not need it, and every row would carry it.
	// ShortCutover: whether the source can say what was written between
	// copies, so that the cutover stays short whatever the size; and why.
	ShortCutover *ShortCutover `json:"short_cutover,omitempty"`
	// What the Pipeline view shows (docs/api-reference.md, "The machine row").
	IntervalMin int        `json:"interval_min,omitempty"`
	NextSync    *time.Time `json:"next_sync,omitempty"`
	Step        string     `json:"step,omitempty"`  // the latest step logged (a stepname.* key)
	Doing       string     `json:"doing,omitempty"` // a slow platform call under way, in words
	Phase       string     `json:"phase,omitempty"` // of the copy under way: hashing | syncing | finalizing
	Paused      bool       `json:"paused,omitempty"`
	// Test: the state of the machine's test VM (teststart.go); "" = none.
	// Filter and facet "test" (yes / no): test VMs take room until ended.
	Test string `json:"test,omitempty"`
	// Unseen: cut over and started, and the platform has not seen its
	// system start for longer than toolsWait (tools.go). Not a failure by
	// itself; somebody should look at its console. Filter and facet
	// "unseen" (yes / no).
	Unseen bool `json:"unseen,omitempty"`
	// Check: the state of the check after the cutover of a machine that is
	// cut over (checked | pending | look | off; aftercheck.go). "look" makes the
	// row the person's turn, with the cause check-look. Filter: unchecked
	// (yes: cut over and not checked yet).
	Check string `json:"check,omitempty"`
	// LeftOff: its new VM is left off, or was, because its source is switched off
	// (foundoff.go). Filter and facet "left_off" (yes / no).
	LeftOff bool `json:"left_off,omitempty"`
	// OtherNet: its new VM is on another network than the source, and nobody chose an
	// address yet (newaddr.go). Filter and facet "other_network" (yes / no).
	OtherNet bool `json:"other_network,omitempty"`
	// AddrTaken: another machine has an address that its new VM is to get, and a cutover
	// waits for that (addrahead.go). Filter and facet "address_taken" (yes / no).
	AddrTaken bool `json:"address_taken,omitempty"`
	// ToDecide: copied, and a cutover ordered now would be refused until a person has
	// decided something on its page (Manager.decides). Filter and facet "to_decide"
	// (yes / no).
	ToDecide bool `json:"to_decide,omitempty"`
	// Old: what is known of the old machine of one that is cut over: on | net-off |
	// going | off (OldNow.State, oldback.go); "" = not known, or not cut over.
	// OldOff: it can be shut down from here (action old-off). Filter and facet "old".
	Old    string `json:"old,omitempty"`
	OldOff bool   `json:"old_off,omitempty"`
	// Attached: what of it a person has to see to before its cutover, because it does
	// not come along: kinds of inventory.Attached, "licence" and "mac" (attached.go).
	// Filter "attached" (yes / no).
	Attached     []string `json:"attached,omitempty"`
	QueueFor     string   `json:"queue_for,omitempty"`
	QueuePos     int      `json:"queue_pos,omitempty"`
	QueueLen     int      `json:"queue_len,omitempty"`
	QueuedBehind string   `json:"queued_behind,omitempty"`
	// QueueUntil: as on the job, and SpeedNow, while its copy runs.
	QueueUntil *time.Time `json:"queue_until,omitempty"`
	SpeedNow   *SpeedNow  `json:"speed_now,omitempty"`
	queued     bool
	heard      time.Time // the last word of the reader or new VM whose silence is its trouble
	missed     PlanMiss  // Job.PlanMissed: why its cutover did not start (of a group's: the group's own reason)
	atStart    bool      // Job.cutAtStart, of a manager started within the last minute
	wrongs     int       // Job.wrongs
	search     string    // lower case: name, source, IPs, connection, destination, ref
	owner      string    // the account that created the job
	whose      whose     // the customer behind it, for a message (whose.go)
	scpTenant  string    // "<scp>/<tenant id>/<tenant name>" of an SCP target
	nameKey    string    // lower-case name
	ref        string
}

// The dimensions that filter and have facets.
var machineDims = []string{"group", "site", "platform", "connection", "cluster", "host", "destination", "pool", "tenant", "wave", "rule", "plan", "cause", "queued", "paused", "test", "unseen", "unchecked", "left_off", "other_network", "address_taken", "to_decide", "old", "attached", "yours"}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func (r *machineRow) dim(d string) string {
	switch d {
	case "group":
		return r.Group
	case "site":
		return r.Site
	case "platform":
		return r.Platform
	case "connection":
		return r.Connection
	case "cluster":
		return r.Cluster
	case "host":
		return r.Host
	case "destination":
		return r.Destination
	case "pool":
		return r.Pool
	case "tenant":
		return r.Tenant
	case "wave":
		return r.Wave
	case "rule":
		return r.Rule
	case "plan":
		return r.Plan
	case "cause":
		return r.Cause
	case "queued":
		return yesNo(r.queued)
	case "paused":
		return yesNo(r.Paused)
	case "test":
		return yesNo(r.Test != "")
	case "unseen":
		return yesNo(r.Unseen)
	case "unchecked":
		return yesNo(r.Check == checkPending)
	case "left_off":
		return yesNo(r.LeftOff)
	case "other_network":
		return yesNo(r.OtherNet)
	case "address_taken":
		return yesNo(r.AddrTaken)
	case "to_decide":
		return yesNo(r.ToDecide)
	case "old":
		return r.Old
	case "attached":
		return yesNo(len(r.Attached) > 0)
	case "yours": // a person has the next step
		return yesNo(r.Turn == "you")
	}
	return ""
}

type machineSet struct {
	rows  []*machineRow
	gen   uint64
	at    time.Time
	build time.Duration
}

type machineCache struct {
	mu  sync.Mutex
	set *machineSet
	// stale: a change made through the API since the rows were built; the
	// next request builds them again at once.
	stale int32
}

// Rows are built again when the state changed, but not more often than
// machineSetMinAge (copies in progress change the state all the time)
// unless a change was made through the API; and after machineSetMaxAge
// even when nothing was saved (whether a source is online changes with
// time alone).
const (
	machineSetMinAge = time.Second
	machineSetMaxAge = 5 * time.Second
	// machineChunk: rows built per hold of m.mu.
	machineChunk = 1000
)

// machines returns the rows.
func (m *Manager) machines() *machineSet {
	m.mc.mu.Lock()
	defer m.mc.mu.Unlock()
	m.mu.Lock()
	gen := m.gen
	m.mu.Unlock()
	if s := m.mc.set; s != nil {
		age := time.Since(s.at)
		stale := atomic.LoadInt32(&m.mc.stale) != 0
		if age < machineSetMaxAge && (s.gen == gen || age < machineSetMinAge && !stale) {
			return s
		}
	}
	atomic.StoreInt32(&m.mc.stale, 0)
	s := m.buildMachines()
	// Search text and the default order (by name), outside the lock.
	for _, r := range s.rows {
		r.index()
	}
	sort.Slice(s.rows, func(i, j int) bool {
		a, b := s.rows[i], s.rows[j]
		return a.nameKey < b.nameKey || a.nameKey == b.nameKey && a.ID < b.ID
	})
	m.mc.set = s
	return s
}

// rowCtx is what every row needs, worked out once per build.
type rowCtx struct {
	now        time.Time
	colOff     map[string]bool    // collectors / Hyper-V hosts that are offline, by name
	away       func(*Node) string // the common cause of a silent machine at this end (awayCause)
	nodes      map[string]*Node
	destCause  map[string]string // destination -> "destination-blocked:..." or ""
	lockedConn map[string]bool
	// lateAfter: a new VM that has not reported in this long after it was
	// started is late (vmLateAfter).
	lateAfter time.Duration
	reads     map[string]bool // connection -> a reader of one of its VMs can be started now
}

var otherManagerRe = regexp.MustCompile(`manager .*\(([0-9a-f]{8})\) is copying this VM`)

// buildMachines builds every row, a chunk per hold of m.mu so that no hold
// grows with the number of machines.
func (m *Manager) buildMachines() *machineSet {
	t0 := time.Now()
	m.mu.Lock()
	h0 := time.Now()
	s := &machineSet{gen: m.gen, at: t0}
	cx := m.rowContext()
	jobs := make([]string, 0, len(m.Jobs))
	for id := range m.Jobs {
		jobs = append(jobs, id)
	}
	var nodes []string
	for id, n := range m.Nodes {
		if n.Kind == "agent" && (n.JobID == "" || m.Jobs[n.JobID] == nil) {
			nodes = append(nodes, id)
		}
	}
	held := time.Since(h0)
	m.mu.Unlock()
	s.rows = make([]*machineRow, 0, len(jobs)+len(nodes))
	for i := 0; i < len(jobs); i += machineChunk {
		end := i + machineChunk
		if end > len(jobs) {
			end = len(jobs)
		}
		m.mu.Lock()
		h := time.Now()
		for _, id := range jobs[i:end] {
			if j := m.Jobs[id]; j != nil {
				s.rows = append(s.rows, m.jobRow(j, cx))
			}
		}
		if d := time.Since(h); d > held {
			held = d
		}
		m.mu.Unlock()
	}
	m.mu.Lock()
	used := make(map[string]bool, len(m.Jobs))
	for _, j := range m.Jobs {
		used[j.SourceNode] = true
	}
	for _, id := range nodes {
		if n := m.Nodes[id]; n != nil && !used[id] && (n.Removal == nil || n.Removal.State != "removed") {
			s.rows = append(s.rows, m.sourceRow(n, cx))
		}
	}
	m.mu.Unlock()
	s.build = held // the longest hold of m.mu
	return s
}

// rowContext: m.mu held.
func (m *Manager) rowContext() *rowCtx {
	cx := &rowCtx{now: time.Now(), colOff: map[string]bool{}, destCause: map[string]string{}, lockedConn: map[string]bool{}, lateAfter: m.vmLateAfter()}
	for _, n := range m.Nodes {
		if (n.Kind == "collector" || n.Kind == "hyperv-host") && !n.online() {
			cx.colOff[n.Name] = true
		}
	}
	hosts := map[string]*Node{}
	for _, n := range m.Nodes {
		if cx.colOff[n.Name] && (n.Kind == "collector" || n.Kind == "hyperv-host") {
			hosts[n.Name] = n
		}
	}
	cx.nodes = m.Nodes
	cx.away = func(n *Node) string {
		if n == nil {
			return ""
		}
		if h := hosts[n.Via]; n.Via != "" && h != nil {
			n = h // it is read there
		}
		return m.awayCause(n)
	}
	for name := range m.Dests {
		if m.gateDestination(name) != nil {
			cx.destCause[name] = "destination-blocked:" + name
		}
	}
	for _, c := range m.Conns {
		if c.needsSignIn() {
			cx.lockedConn[c.Name] = true
		}
	}
	return cx
}

// oldRow: the row's words on the old machine of one that is cut over. m.mu held.
func (m *Manager) oldRow(j *Job, src *Node, cx *rowCtx) (state string, can bool) {
	if !tookOver(j) || src == nil || src.JobID != j.ID || leftAloneFor(src) == leftAloneFiles || j.Origin != nil && j.Origin.Gone {
		return "", false
	}
	state = m.oldState(j)
	if state == "off" || state == "going" {
		return state, false
	}
	if src.online() || !readThrough(src) {
		return state, src.online()
	}
	can, known := cx.reads[src.Conn]
	if !known {
		c := m.Conns[src.Conn]
		can = c != nil && c.Kind != "hci" && m.noNewReader(c) == ""
		if cx.reads == nil {
			cx.reads = map[string]bool{}
		}
		cx.reads[src.Conn] = can
	}
	return state, can
}

func (r *machineRow) setOrigin(o *Origin) {
	if o == nil {
		return
	}
	r.Site, r.Connection, r.Datacenter, r.Cluster, r.Host, r.Folder = o.Site, o.Connection, o.Datacenter, o.Cluster, o.Host, o.Folder
	r.OriginGone = o.Gone
	if r.Platform == "" || o.Platform != "" && o.Platform != "agent" {
		r.Platform = o.Platform
	}
}

func nodeIPs(n *Node) []string {
	if n == nil || n.Machine == nil {
		return nil
	}
	var out []string
	for _, nic := range n.Machine.NICs {
		for _, a := range nic.Addrs {
			if i := strings.IndexByte(a, '/'); i > 0 {
				a = a[:i]
			}
			out = append(out, a)
		}
	}
	return out
}

func (r *machineRow) index() {
	r.search = strings.ToLower(strings.Join(append([]string{r.Name, r.Source, r.Connection, r.Destination, r.Into, r.ref, r.ID, r.whose.Owner}, r.IPs...), "\x00"))
	r.nameKey = strings.ToLower(r.Name)
}

// machineRowRef is a list row with the source platform's own reference of
// the VM (GET /api/machines?ref=1). The rest of the hand-off record is in
// the migration report and GET /api/jobs/<id> (handoff.go).
type machineRowRef struct {
	*machineRow
	SourceRef string `json:"source_ref,omitempty"`
}

// slimRow is a row for a list that is read again at every change, as the
// console's is (GET /api/machines?slim=1): without what the row says twice
// and what such a list does not show.
type slimRow struct {
	machineRowRef
	Detail       string     `json:"detail,omitempty"`        // not when Why says all of it
	ShortCutover *slimShort `json:"short_cutover,omitempty"` // only of a cutover that is not short
}

type slimShort struct {
	Short  bool   `json:"short"`
	Why    string `json:"why"`
	Missed int64  `json:"missed,omitempty"`
}

func slimOf(r *machineRow) slimRow {
	s := slimRow{machineRowRef: machineRowRef{machineRow: r}, Detail: r.Detail}
	if r.Why != "" && strings.TrimSuffix(strings.TrimSpace(r.Detail), ".") == r.Why {
		s.Detail = ""
	}
	if c := r.ShortCutover; c != nil && !c.Short {
		s.ShortCutover = &slimShort{Why: c.Why, Missed: c.Missed}
	}
	return s
}

func (m *Manager) sourceRow(n *Node, cx *rowCtx) *machineRow {
	r := &machineRow{ID: n.ID, Kind: "source", Name: n.Name, Source: n.Name, SourceID: n.ID, Status: "setup", Group: "to-start", Turn: "you",
		Site: nodeSite(n), Online: n.online(), IPs: nodeIPs(n), ref: n.VMRef, owner: n.Account}
	if n.Machine != nil {
		r.Platform, r.OS = n.Machine.Platform, n.Machine.OS
		for _, d := range n.Machine.Disks {
			r.DiskBytes += d.Size
		}
		r.Attached = attachedKinds(hangsOn(n), n.Machine.Roles, n.Machine, kept{})
	}
	r.setOrigin(n.Origin)
	if r.ShortCutover = m.shortCutover(n, nil); r.ShortCutover != nil && r.ShortCutover.Record == RecordOff {
		r.ShortCutover.off()
	}
	if !r.Online {
		r.Status, r.Group, r.heard = "src-offline-idle", "problem", n.LastSeen
		r.Cause = offlineCause(n, cx)
		if r.Cause == causeSetBack {
			r.Why = firstSentence(n.SetBack.words(), reasonLen)
		}
	}
	if p := installProblem(n, cx.now); p != "" {
		// The install command enrolled it, and its service never came.
		r.Group, r.Turn, r.Cause, r.Detail = "problem", "you", "agent-service", truncRunes(p, 300)
	}
	return r
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

const causeSetBack = "source-set-back"

// offlineCause: the source's collector (or Hyper-V host) is offline, or
// the source itself is. m.mu held.
func offlineCause(n *Node, cx *rowCtx) string {
	if n.SetBack != nil {
		return causeSetBack
	}
	if c := cx.away(n); c != "" {
		return c
	}
	if n.Via != "" && cx.colOff[n.Via] {
		return "collector-offline:" + n.Via
	}
	return "source-offline:" + nodeSite(n)
}

// silentSide: the side of j that does not report in, as a row's status says
// it, and when it was last heard; "" while both do. A new VM that a copy
// is written to is not asked: the copy says how it is. m.mu held.
func (m *Manager) silentSide(j *Job) (string, time.Time) {
	if src := m.Nodes[j.SourceNode]; src != nil && !src.online() {
		return "src-offline", src.LastSeen
	}
	if rcv := m.Nodes[j.Receiver]; rcv != nil && !rcv.online() && j.State != "syncing" && j.State != "cutover" {
		return "rcv-offline", rcv.LastSeen
	}
	return "", time.Time{}
}

// jobRow describes a job the way the console does (web/core.js
// describeJob): status, whose turn it is, and the group. m.mu held.
func (m *Manager) jobRow(j *Job, cx *rowCtx) *machineRow {
	src := m.Nodes[j.SourceNode]
	d := m.Dests[j.Destination]
	manual := d == nil || d.Driver == "manual"
	r := &machineRow{ID: j.ID, Kind: "job", Name: j.Name, SourceID: j.SourceNode, State: j.State, Destination: j.Destination,
		Wave: j.Wave, Created: j.Created, CutoverPlan: j.CutoverPlan, RetryAt: j.RetryAt, ref: j.SourceRef, owner: j.Account, whose: whoseJob(j)}
	if t := j.Target; t != nil && t.Rule != "given" {
		r.Rule = ruleName(t.Rule)
	}
	if t := j.Target; t != nil && t.Pool != "" {
		r.scpTenant = t.SCP + "/" + t.Tenant + "/" + t.TenantName
		r.Pool, r.Tenant = orText(t.PoolName, t.Pool), orText(t.TenantName, t.Tenant)
		r.Into = r.Pool
		if r.Tenant != "" {
			r.Into += " · " + r.Tenant
		}
	}
	if len(j.Detail) > 300 {
		r.Detail = j.Detail[:300]
	} else {
		r.Detail = j.Detail
	}
	if src != nil {
		r.Source, r.Online, r.IPs, r.Site = src.Name, src.online(), nodeIPs(src), nodeSite(src)
		if src.Machine != nil {
			r.Platform, r.OS = src.Machine.Platform, src.Machine.OS
			for _, dk := range src.Machine.WithUSB(j.Disks).Disks {
				r.DiskBytes += dk.Size
			}
		}
	}
	if o := j.Origin; o != nil {
		r.setOrigin(o)
	} else if src != nil {
		r.setOrigin(src.Origin)
	}
	if r.Site == "" {
		r.Site = "local"
	}
	// What the cutover will read is about a cutover to come: a finished
	// machine does not carry it.
	if j.State != "done" {
		r.ShortCutover = m.shortCutover(src, j)
	}
	r.atStart, r.wrongs = j.cutAtStart && time.Since(m.upSince) < time.Minute, j.wrongs
	if j.PlanMissed != nil {
		r.missed = *j.PlanMissed
		if g := m.AppGroups[r.missed.Group]; g != nil && g.PlanMissed != nil {
			r.missed.Why = g.PlanMissed.Why
		}
	}
	if n := len(j.Passes); n > 0 {
		t := j.Passes[n-1].Start
		r.LastPass = &t
	}
	r.IntervalMin, r.Step, r.Doing, r.Paused = j.IntervalMin, j.lastStep, j.busy, j.Paused
	if j.Test != nil {
		r.Test = j.Test.State
	}
	r.Unseen = j.Tools == "waiting" && j.ToolsSince != nil && time.Since(*j.ToolsSince) >= toolsWait
	if j.State == "done" && j.Check != nil {
		r.Check = j.Check.State
	}
	r.LeftOff = j.FoundOff != nil && j.State != "done" || j.newOff()
	r.OtherNet, r.AddrTaken, r.ToDecide = j.needsAddress(), m.addressTaken(j), m.decides(j)
	r.Old, r.OldOff = m.oldRow(j, src, cx)
	r.Attached = m.jobKinds(j)
	if j.IntervalMin > 0 {
		r.NextSync = m.nextSyncOf(j)
	}
	if j.QueuedAt != nil && !j.QueuedAt.IsZero() {
		r.queued, r.QueueUntil = true, m.queueUntil(j)
		r.QueueFor, r.QueuePos, r.QueueLen, r.QueuedBehind = j.QueueFor, j.QueuePos, j.QueueLen, j.QueuedBehind
	}
	busy := j.State == "syncing" || j.State == "cutover"
	if p := j.Progress; p != nil && busy && p.TotalSize > 0 {
		r.Percent = int(p.TotalDone * 100 / p.TotalSize)
		r.LeftS = m.leftFor(j, m.now())
	}
	if j.State == "syncing" {
		r.SpeedNow = m.speedNow(j)
	}
	if p := j.Progress; p != nil && busy {
		r.Phase = p.Phase
	}
	okPass := false
	for i := range j.Passes {
		if j.Passes[i].OK {
			okPass = true
		}
	}
	status := "unknown"
	switch j.State {
	case "done", "failed", "synced":
		status = j.State
		if copyWaits(j) {
			status = "queued"
		}
	case "new":
		status = "create-vm"
		if j.ordered() && !manual {
			status = "vm-starting"
		}
	case "provisioned":
		status = "vm-starting"
		if manual {
			status = "waiting-vm"
		}
	case "ready":
		switch {
		case j.QueuedAt != nil && !j.QueuedAt.IsZero():
			status = "queued"
		case waveStarted(j, manual):
			// Saved with "start": its first copy starts by itself (the
			// same rule as the wave's counts).
			status = "scheduled-first"
		case j.IntervalMin > 0 && !j.NextSync.IsZero():
			status = "scheduled-first"
		default:
			status = "ready"
		}
	case "syncing":
		status = "copying-first"
		if okPass {
			status = "copying"
		}
	case "cutover":
		status = "cutting-over"
	}
	if j.Paused && status != "done" && status != "cutting-over" && status != "copying" && status != "copying-first" {
		status = "paused"
	}
	// Held at the last step of a cutover (the source not confirmed off, the
	// cutover hook did not agree, the platform did not start the new VM): a
	// source that is silent, or a new VM that left the boot image, is then no
	// news, the hold is what needs a person.
	// A person went back after the cutover (goback.go): the new VM is off
	// on purpose, so its silence is no news either.
	// Nor is it for a copy that waits for its PC (away.go).
	held := cutoverHeld(j) || j.State == "failed" && (j.Back != nil && j.FailedStep == stepGoBack || j.RetryAt != nil && j.RetryWhy == retryWhyAway)
	if status != "done" && !held {
		if m.srcPutBack(j) {
			status = "src-put-back"
		} else if s, heard := m.silentSide(j); s != "" {
			status, r.heard = s, heard
		}
	}
	// A cutover whose hand-over to SCP failed: the VM is cut over but not in
	// its tenant (and not started): a problem for somebody, until a
	// hand-over works or "start anyway" is chosen (then done, with a note).
	if status == "done" && j.SCP != nil && j.SCP.State == "failed" {
		if j.SCP.Pending {
			status = "handover-failed"
			r.Actions = []string{"handover", "start-anyway"}
		} else {
			r.Note = "started without the hand-over to SCP: " + handoverWhere(j)
			r.Actions = []string{"handover"}
		}
	}
	if status == "failed" && clockWaits(j) {
		r.Actions = []string{"accept-clock"}
	}
	r.InSCP = status == "done" && j.SCP != nil && j.SCP.State == "done"
	if status == "done" {
		r.NotAdapted = j.NotAdapted
	}
	r.Status = status
	switch status {
	case "done":
		r.Turn = "done"
	case "vm-starting", "scheduled-first", "queued", "copying", "copying-first", "cutting-over":
		r.Turn = "auto"
	default:
		r.Turn = "you"
	}
	r.Plan, r.orderView = m.planState(j), m.orderViewOf(j)
	r.CutoverWaits = truncRunes(r.CutoverWaits, 300)
	if r.CutoverPlan == nil && j.State != "done" && j.State != "cutover" {
		r.CutoverPlan = m.plannedAt(j) // with its application group
	}
	planned := status == "synced" && r.CutoverPlan != nil && !r.CutoverPlan.IsZero() || (status == "synced" || status == "ready") && r.Plan == "waiting"
	retrying := status == "failed" && j.RetryAt != nil && !j.RetryAt.IsZero()
	if planned || retrying {
		r.Turn = "auto"
	}
	bad := !retrying && (status == "failed" || status == "src-offline" || status == "rcv-offline" || status == "handover-failed")
	switch {
	case status == "done":
		r.Group = "done"
	case bad:
		r.Group = "problem"
	case r.Turn == "auto":
		r.Group = "moving"
	case status == "synced":
		r.Group = "ready"
	default:
		r.Group = "to-start"
	}
	if status == "done" && r.Check == checkLook {
		// Cut over, and the check after it found something: a person
		// looks. The machine stays "done" (nothing is undone by itself).
		r.Turn, r.Cause = "you", "check-look"
		if r.Note == "" {
			r.Note = truncRunes(j.Check.Why, 200)
		}
	}
	if status != "done" {
		r.Cause = jobCause(j, src, d, status, cx)
		if strings.HasPrefix(r.Cause, "vm-late:") {
			// Nothing moves by itself any more: somebody looks at its console.
			r.Group, r.Turn = "problem", "you"
		}
		if j.Heard != nil && j.Heard.SessionOver {
			// The new VM's session ended while the manager thinks the copy
			// runs: it is ended and tried again by itself (passwatch.go).
			r.Group, r.Cause = "problem", "pass-session-ended"
		}
		if j.Heard != nil && j.Heard.LineDown != nil {
			if r.Detail = j.Heard.Text; r.Cause == "" {
				r.Cause = "retrying:connect"
			}
		}
		if j.lineOut() && (r.Cause == "" && (busy || status == "queued") || strings.HasPrefix(r.Cause, "retrying:")) {
			// Also while the next try waits its turn or runs, until data gets
			// through: it is one stretch of trouble, and told once (notify.go).
			r.Group, r.Turn, r.Cause = "problem", "auto", causeNotThrough
		}
		if j.SrcDown != nil && !busy && r.Cause != "went-back" {
			// Nothing serves: more pressing than what the cutover failed
			// at (srcback.go).
			r.Group, r.Turn, r.Cause = "problem", "you", "source-off"
		}
		if j.Claimed != nil {
			// Another machine claimed to be its new VM (nodeidentity.go), or
			// it is that VM with another address (newvmback.go).
			r.Group, r.Turn, r.Cause = "problem", "you", "vm-claimed:"+j.Claimed.From
			if m.newVMSilent(j) {
				r.Cause = "vm-new-address:" + j.Claimed.From
			}
		}
		if m.elsewhereAsked(j) {
			// It is silent because it is not let in before a person says that
			// it is the source (elsewhere.go).
			r.Group, r.Turn, r.Cause = "problem", "you", "source-elsewhere:"+j.SrcElsewhere.From
		}
		r.Why = reasonOf(r.Cause, j.Detail)
		if r.Cause == causeSetBack {
			r.Why = firstSentence(src.SetBack.words(), reasonLen)
		}
		if j.PlanHeld != "" && r.Group != "problem" {
			r.planHeld(j.PlanHeld)
			if cx.lockedConn[j.PlanHeldCard] {
				r.Cause = "connection-locked:" + j.PlanHeldCard // one cause for all of them, and one thing to do
			}
		}
	}
	return r
}

// planState: where the planned cutover of j stands, its own or that of its application
// group ("" = none). m.mu held.
func (m *Manager) planState(j *Job) string {
	switch {
	case j.State == "done" || j.State == "cutover" || j.ThenCutover && (j.State == "syncing" || !copyStands(j)):
		return ""
	case j.ThenCutover:
		return "waiting"
	case j.PlanHeld != "":
		return "held"
	}
	at, wait := m.plannedAt(j), j.PlanWait
	if at != nil && j.CutoverPlan == nil {
		wait = m.AppGroups[j.AppGroup].PlanWait
	}
	switch {
	case at != nil && !at.IsZero() && wait != "":
		return "waiting"
	case at != nil && !at.IsZero():
		return "planned"
	case j.PlanMissed != nil:
		return "missed"
	}
	return ""
}

// handoverWhere: "not yet in tenant X" / "not yet in its SCP group and
// networks". m.mu held.
func handoverWhere(j *Job) string {
	if j.Target == nil || j.Target.Tenant == "" && j.Target.TenantName == "" {
		return "not yet in its SCP group and networks"
	}
	return "not yet in tenant " + orText(j.Target.TenantName, j.Target.Tenant)
}

// jobCause is the stable grouping key of what holds a machine up, "" when
// nothing does. m.mu held.
func jobCause(j *Job, src *Node, d *Destination, status string, cx *rowCtx) string {
	if strings.Contains(j.Detail, "is copying this VM") {
		if mm := otherManagerRe.FindStringSubmatch(j.Detail); mm != nil {
			return "other-manager:" + mm[1]
		}
	}
	if j.SCP != nil && j.SCP.State == "failed" && j.SCP.Pending && j.Target != nil {
		return "handover:" + orText(j.Target.TenantName, "admin")
	}
	switch status {
	case "src-put-back":
		return "source-put-back"
	case "src-offline":
		return offlineCause(src, cx)
	case "rcv-offline":
		if c := cx.away(cx.nodes[j.Receiver]); c != "" {
			return c
		}
		return "receiver-offline:" + j.Destination
	}
	if j.Origin != nil && cx.lockedConn[j.Origin.Connection] {
		return "connection-locked:" + j.Origin.Connection
	}
	if d != nil && (d.Driver == "hci" || d.Driver == "scp") {
		if cn := d.Params["connection"]; cx.lockedConn[cn] {
			return "connection-locked:" + cn
		}
	}
	if j.State == "new" || j.State == "provisioned" {
		if c := cx.destCause[j.Destination]; c != "" {
			return c
		}
		if j.capHeldUntil.After(cx.now) {
			return "destination-full:" + j.Destination
		}
	}
	if vmLate(j, cx.now, cx.lateAfter) {
		return "vm-late:" + j.Destination
	}
	if j.Back != nil && status == "failed" && j.FailedStep == stepGoBack {
		return "went-back"
	}
	step := j.FailedStep
	if step == "" {
		step = "unknown"
	}
	switch {
	case status == "failed" && j.RetryAt != nil && !j.RetryAt.IsZero():
		return "retrying:" + step
	case status == "failed":
		return "failed:" + step
	}
	return ""
}

// heldWhy: the steps at which a cutover waits for a person, before its
// new VM is started (Job.SourceHold, Job.HookHold), or a first copy before it
// touches the source (Job.HostClock), by what it waits for.
func heldWhy(step string) string {
	return map[string]string{"address.look": "address", "finalize.starts": "adapt", "hook.before-start": "hook", "power.source-off": "source", stepSvcStay: "services", stepClock: "clock"}[step]
}

// causeText says a cause key in words.
// causeWords is a cause for a page to word in its own language: a text
// key (cause.*) and its parameters. causeText is the English for the CLI.
type causeWords struct {
	Key  string            `json:"key"`
	Args map[string]string `json:"args,omitempty"`
}

// causeNotThrough: a copy broke off in all of its tries, or for an hour, and is tried on (lineOut). It
// starts by itself, and all the same somebody has to know: a line can be down for good.
const causeNotThrough = "not-through"

func causeParts(key string) causeWords {
	k, v := key, ""
	if i := strings.IndexByte(key, ':'); i >= 0 {
		k, v = key[:i], key[i+1:]
	}
	arg := map[string]string{
		"other-manager": "manager", "collector-offline": "collector", "source-offline": "where", "receiver-offline": "destination",
		"manager-moved": "was", "sites-offline": "n",
		"connection-locked": "connection", "destination-blocked": "destination", "destination-full": "destination",
		"handover": "tenant", "retrying": "step", "failed": "step", "vm-late": "destination", "vm-claimed": "from", "vm-new-address": "from", "source-elsewhere": "from",
	}[k]
	switch {
	case k == "failed" && heldWhy(v) != "":
		// What waits for a person is not worded as a failure
		// (lab, 2026-12-10: "Failed at address.look"). The key stays
		// failed:<step>: notifications and filters go by it.
		return causeWords{Key: "cause.held." + heldWhy(v)}
	case k == "retrying" && waitStep(v) != "":
		// It waits for something, and nothing failed.
		return causeWords{Key: "cause.wait." + waitStep(v)}
	case (k == "failed" || k == "retrying") && v == "pass.done":
		// No step of its own is known: the copy stopped, and why says more.
		return causeWords{Key: "cause." + k + ".copy"}
	case arg == "":
		return causeWords{Key: "cause." + k}
	case k == "source-offline" && v == "local":
		return causeWords{Key: "cause.source-offline.local"}
	case k == "handover" && v == "admin":
		return causeWords{Key: "cause.handover.admin"}
	}
	return causeWords{Key: "cause." + k, Args: map[string]string{arg: v}}
}

func causeText(key string) string {
	k, v := key, ""
	if i := strings.IndexByte(key, ':'); i >= 0 {
		k, v = key[:i], key[i+1:]
	}
	switch k {
	case "other-manager":
		return fmt.Sprintf("Another manager (%s) is copying these VMs", v)
	case "collector-offline":
		return fmt.Sprintf("The collector or Hyper-V host %s is not reporting in", v)
	case "source-offline":
		if v == "local" {
			return "The source is not reporting in"
		}
		return fmt.Sprintf("The source at %s is not reporting in", v)
	case "manager-moved":
		return fmt.Sprintf("No contact since this manager's IP changed (before: %s). With the agent: run the install command there once more. Started from the hcimig image: press 3 on its screen and type the new address. New VMs that hcimig operates are restarted by it", v)
	case "sites-offline":
		return fmt.Sprintf("%s other sites fell silent together. Check this end first: the internet line, the public address, the firewall rule", v)
	case causeSetBack:
		return "The source was set back to an earlier state, or a copy of it was started: install the agent again on the source"
	case "receiver-offline":
		if v == "manual" { // a VM that a person made: that destination has no name of its own
			return "The new VM is not reporting in"
		}
		return fmt.Sprintf("The new VM on %s is not reporting in", v)
	case "connection-locked":
		return fmt.Sprintf("The connection %s needs its sign-in", v)
	case "destination-blocked":
		return fmt.Sprintf("The destination %s cannot create VMs (see its check)", v)
	case "destination-full":
		return fmt.Sprintf("The destination %s has no room now", v)
	case "vm-late":
		return fmt.Sprintf("The new VM on %s was started but has not reported in: open its console on the platform", v)
	case "handover":
		if v == "admin" {
			return "Cut over, not yet in its SCP group and networks"
		}
		return fmt.Sprintf("Cut over, not yet in tenant %s", v)
	case causeNotThrough:
		return "The copy breaks off in every try; tried again by itself"
	case "pass-session-ended":
		return "The new VM no longer takes this copy; it is ended and tried again by itself"
	case "retrying":
		switch waitStep(v) {
		case retryWhySpace:
			return "Waits for free space on the source datastore; tried again by itself"
		case retryWhyHeld:
			return "Waits for another program to finish with the source; tried again by itself"
		case retryWhyGone:
			return "The source could not be read any further; tried again by itself"
		case retryWhySilent:
			return "Waits for SCP, which does not answer; tried again by itself"
		case retryWhyRecord:
			return "Makes the final copy again: the source's record of its writes failed; tried again by itself"
		case retryWhyMoved:
			return "Its VM is on another Hyper-V host now; tried again there by itself"
		case retryWhyAway:
			return "Waits for the PC, which may be asleep or switched off; goes on by itself when it is back"
		}
		if v == "pass.done" {
			return "The copy stopped; tried again by itself"
		}
		return fmt.Sprintf("Stopped at the step %q; tried again by itself", stepWords(v))
	case "failed":
		switch heldWhy(v) {
		case "address":
			return "The cutover waits for a person: an address of the source answered on the new VM's network"
		case "adapt":
			return "The cutover waits for a person: the copied system may not start on the new VM"
		case "hook":
			return "The cutover waits for a person: the hook before the start did not agree"
		case "source":
			return "The cutover waits for a person: the source is not confirmed off"
		case "services":
			return "The cutover waits: the source has not confirmed that its services stay stopped"
		case "clock":
			return "The first copy waits for a person: the clock of the VM's host differs from hcimig's, and a snapshot can set the VM's clock to it"
		}
		if v == "pass.done" {
			return "The copy stopped"
		}
		return fmt.Sprintf("Stopped at the step %q", stepWords(v))
	case "vm-claimed":
		return fmt.Sprintf("Two machines say that they are the new VM (the second from %s): choose which one to keep", v)
	case "vm-new-address":
		return fmt.Sprintf("The new VM seems to have another IP address now (%s): say whether it is the same VM", v)
	case "source-elsewhere":
		return fmt.Sprintf("The source seems to have another address now (%s): say whether it is the same machine", v)
	case "agent-service":
		return "Installed, but its service has not reached the manager"
	case "check-look":
		return "Migrated, needs a look"
	case "source-off":
		return "The source is still off after a cutover that did not happen"
	case "source-put-back":
		return "Its source VM was put back: add it again to go on"
	case "went-back":
		return "A person went back after the cutover: decide what is next"
	case causePlanHeld:
		return "The planned cutover will not start as the machine is now"
	}
	return key
}

// machineQuery is a parsed /api/machines request.
type machineQuery struct {
	q      string
	filter map[string]map[string]bool // dimension -> accepted values
	ids    map[string]bool
	sort   string
	desc   bool
}

func machineQueryOf(r *http.Request) machineQuery {
	v := r.URL.Query()
	mq := machineQuery{q: strings.ToLower(strings.TrimSpace(v.Get("q"))), filter: map[string]map[string]bool{}}
	var none machineRow
	for _, d := range machineDims {
		for _, x := range v[d] {
			if mq.filter[d] == nil {
				mq.filter[d] = map[string]bool{}
			}
			if none.dim(d) == "no" { // a filter of yes and no
				switch strings.ToLower(x) {
				case "1", "true", "yes":
					x = "yes"
				default:
					x = "no"
				}
			}
			mq.filter[d][x] = true
		}
	}
	mq.sort = v.Get("sort")
	if strings.HasPrefix(mq.sort, "-") {
		mq.sort, mq.desc = mq.sort[1:], true
	}
	return mq
}

// fails is the dimensions r does not pass (at most 2 are counted: facets
// need only 0 or 1). q counts as a dimension of its own, "q".
func (mq *machineQuery) fails(r *machineRow) (n int, which string) {
	if mq.q != "" && !strings.Contains(r.search, mq.q) {
		n, which = 1, "q"
	}
	if mq.ids != nil && !mq.ids[r.ID] {
		n, which = n+1, "ids"
	}
	for d, ok := range mq.filter {
		if !ok[r.dim(d)] {
			n++
			which = d
			if n > 1 {
				return n, ""
			}
		}
	}
	return n, which
}

type facetCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// sortRows orders rows (already in name order) by key, name order among
// equals. Keys are worked out once per row, not per comparison.
func sortRows(rows []*machineRow, key string, desc bool) {
	if key == "" || key == "name" {
		if desc {
			for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
				rows[i], rows[j] = rows[j], rows[i]
			}
		}
		return
	}
	type keyed struct {
		s string
		n int64
		r *machineRow
	}
	ks := make([]keyed, len(rows))
	for i, r := range rows {
		k := keyed{r: r}
		switch key {
		case "activity":
			// What the person looks for first: what needs them, what runs
			// now, what is ready, what waits to start, and the finished
			// ones last; in each, the latest first.
			rank, ok := map[string]string{"problem": "0", "moving": "1", "ready": "2", "to-start": "3", "done": "5"}[r.Group]
			if !ok {
				rank = "4"
			}
			at := r.Created
			if r.LastPass != nil && r.LastPass.After(at) {
				at = *r.LastPass
			}
			k.s, k.n = rank, -at.UnixNano()
		case "created":
			k.n = r.Created.UnixNano()
		case "percent":
			k.n = int64(r.Percent)
		case "left": // those whose time is not known last
			if k.n = r.LeftS; k.n == 0 {
				k.n = math.MaxInt64
			}
		case "size":
			k.n = r.DiskBytes
		case "last_pass":
			if r.LastPass != nil {
				k.n = r.LastPass.UnixNano()
			}
		case "status":
			k.s = r.Status
		default:
			k.s = strings.ToLower(r.dim(key))
		}
		ks[i] = k
	}
	sort.SliceStable(ks, func(i, j int) bool {
		a, b := ks[i], ks[j]
		if desc {
			a, b = b, a
		}
		return a.s < b.s || a.s == b.s && a.n < b.n
	})
	for i := range ks {
		rows[i] = ks[i].r
	}
}

// selectMachines applies the query to the rows: the matches in order and
// the facet counts.
func selectMachines(set *machineSet, mq machineQuery, facets bool) ([]*machineRow, map[string][]facetCount) {
	var counts map[string]map[string]int
	if facets {
		counts = map[string]map[string]int{}
		for _, d := range machineDims {
			counts[d] = map[string]int{}
		}
	}
	var out []*machineRow
	for _, r := range set.rows {
		n, which := mq.fails(r)
		if n == 0 {
			out = append(out, r)
		}
		if !facets || n > 1 {
			continue
		}
		// A facet counts the rows that pass every other filter.
		for _, d := range machineDims {
			if n == 0 || which == d {
				counts[d][r.dim(d)]++
			}
		}
	}
	sortRows(out, mq.sort, mq.desc)
	if !facets {
		return out, nil
	}
	fs := map[string][]facetCount{}
	for d, c := range counts {
		l := make([]facetCount, 0, len(c))
		for v, n := range c {
			l = append(l, facetCount{v, n})
		}
		sort.Slice(l, func(i, j int) bool {
			return l[i].Count > l[j].Count || l[i].Count == l[j].Count && l[i].Value < l[j].Value
		})
		fs[d] = l
	}
	return out, fs
}

// hMachines is GET /api/machines.
func (m *Manager) hMachines(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	page, size, err := pageOf(r, 1000)
	if err != nil {
		fail(w, 400, err)
		return
	}
	if size == 0 {
		size = 100
	}
	mq := machineQueryOf(r)
	if mq.sort != "" && !knownSort(mq.sort) {
		fail(w, 400, fmt.Errorf("sort by one of: %s", strings.Join(sortKeys(), ", ")))
		return
	}
	t0 := time.Now()
	set := m.scopedSet(m.machines(), acctOf(r))
	rows, facets := selectMachines(set, mq, r.URL.Query().Get("facets") != "0")
	from, to := (page-1)*size, page*size
	if from > len(rows) {
		from = len(rows)
	}
	if to > len(rows) {
		to = len(rows)
	}
	page0 := rows[from:to]
	if page0 == nil {
		page0 = []*machineRow{}
	}
	causes := map[string]string{}
	words := map[string]causeWords{}
	for _, f := range facets["cause"] {
		if f.Value != "" {
			causes[f.Value] = causeText(f.Value)
			words[f.Value] = causeParts(f.Value)
		}
	}
	for _, r := range page0 {
		if r.Cause != "" && words[r.Cause].Key == "" {
			causes[r.Cause], words[r.Cause] = causeText(r.Cause), causeParts(r.Cause)
		}
	}
	var out interface{} = page0
	// ref: with what the source platform calls each VM (vm-42, a VM id):
	// for the CSV of the CLI, for a CMDB or a script to find it by.
	ref := r.URL.Query().Get("ref") == "1"
	if r.URL.Query().Get("slim") == "1" {
		slim := make([]slimRow, len(page0))
		for i, row := range page0 {
			slim[i] = slimOf(row)
			if ref {
				slim[i].SourceRef = row.ref
			}
		}
		out = slim
	} else if ref {
		with := make([]machineRowRef, len(page0))
		for i, row := range page0 {
			with[i] = machineRowRef{machineRow: row, SourceRef: row.ref}
		}
		out = with
	}
	writeJSON(w, 200, map[string]interface{}{"total": len(rows), "all": len(set.rows), "page": page, "page_size": size,
		"machines": out, "facets": facets, "cause_text": causes, "cause_words": words, "built_at": set.at.UTC(), "took_ms": float64(time.Since(t0).Microseconds()) / 1000})
}

func sortKeys() []string {
	return append([]string{"name", "activity", "created", "percent", "left", "size", "status", "last_pass"}, machineDims...)
}

func knownSort(s string) bool {
	for _, k := range sortKeys() {
		if k == s {
			return true
		}
	}
	return false
}

// problemGroup is one cause with its machines.
type problemGroup struct {
	Cause  string     `json:"cause"`
	Text   string     `json:"text"`
	Words  causeWords `json:"words"` // for the page's language
	Count  int        `json:"count"`
	Sample []string   `json:"sample"`        // up to 5 machine names
	Why    string     `json:"why,omitempty"` // the reason they all share (reason.go)
	IDs    []string   `json:"-"`

	shared sharedReason
}

// hSummary is GET /api/summary: what Today shows. Every page that shows it asks at the same
// moment, when something has changed, and it takes 70 ms at 20,000 machines: those that come
// while it is worked out share the next one. An account with a scope gets its own.
func (m *Manager) hSummary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	a := acctOf(r)
	if a != nil && a.Role != RoleAdmin {
		writeJSON(w, 200, m.summaryFor(a))
		return
	}
	s, err := m.summaries.Get(r.Context(), "", askonce.Anew, 0, func() (map[string]interface{}, error) { return m.summaryFor(nil), nil })
	if err == nil { // else the page has gone
		writeJSON(w, 200, s)
	}
}

// summaryFor: a is the account it is for, nil for one that sees everything.
func (m *Manager) summaryFor(a *Account) map[string]interface{} {
	t0 := time.Now()
	set := m.scopedSet(m.machines(), a)
	groups := map[string]int{"problem": 0, "ready": 0, "to-start": 0, "moving": 0, "done": 0}
	turns := map[string]int{"you": 0, "auto": 0, "done": 0}
	pg := map[string]*problemGroup{}
	// Planned cutovers: how many are planned, wait past their time, or did
	// not start (the list filters by plan=).
	plans := map[string]int{"planned": 0, "held": 0, "waiting": 0, "missed": 0}
	tests := 0  // machines with a test VM on the platform
	unseen := 0 // cut over, system not seen started by the platform
	copying := 0
	// The check after the cutover, over the machines that are cut over.
	checks := map[string]int{checkOK: 0, checkPending: 0, checkLook: 0, checkOff: 0}
	for _, row := range set.rows {
		if row.Test != "" {
			tests++
		}
		if row.Unseen {
			unseen++
		}
		if row.Check != "" {
			checks[row.Check]++
		}
		groups[row.Group]++
		turns[row.Turn]++
		switch row.Status {
		case "copying", "copying-first", "cutting-over":
			copying++
		}
		if row.Plan != "" {
			plans[row.Plan]++
		}
		if row.Cause == "" {
			continue
		}
		g := pg[row.Cause]
		if g == nil {
			g = &problemGroup{Cause: row.Cause, Text: causeText(row.Cause), Words: causeParts(row.Cause), Sample: []string{}}
			pg[row.Cause] = g
		}
		g.Count++
		g.shared.add(row.Why, row.Name, row.Source)
		if len(g.Sample) < 5 {
			g.Sample = append(g.Sample, row.Name)
		}
	}
	problems := make([]*problemGroup, 0, len(pg))
	for _, g := range pg {
		g.Why = g.shared.say()
		problems = append(problems, g)
	}
	sort.Slice(problems, func(i, j int) bool {
		return problems[i].Count > problems[j].Count || problems[i].Count == problems[j].Count && problems[i].Cause < problems[j].Cause
	})
	m.mu.Lock()
	var signin []string
	for _, c := range m.Conns {
		// Without a password only: one the platform refused has its own
		// notice, with other words (signin.go).
		if c.password == "" && c.Kind != "hyperv" {
			signin = append(signin, c.Name)
		}
	}
	capacity := m.capacityWarnings()
	waves := m.waveWindows(a)
	held := m.groupsHeld(a)
	misses := m.recordMisses(a)
	licences := m.licenceWarnings(func(j *Job) bool { return m.seesJob(a, j) })
	if a != nil && a.Role != RoleAdmin {
		// Only what the account may see.
		var s []string
		for _, n := range signin {
			if m.connIn(a, n) {
				s = append(s, n)
			}
		}
		signin = s
		cw := []capacityWarning{}
		for _, c := range capacity {
			if listHas(a.Scope.Destinations, c.Destination) {
				cw = append(cw, c)
			}
		}
		capacity = cw
	}
	m.mu.Unlock()
	notes := m.notices()
	if a != nil && a.Role != RoleAdmin {
		all := notes
		notes = []Notice{}
		for _, n := range all {
			if n.dest == "" || listHas(a.Scope.Destinations, n.dest) {
				notes = append(notes, n)
			}
		}
	}
	sort.Strings(signin)
	if signin == nil {
		signin = []string{}
	}
	return map[string]interface{}{"total": len(set.rows), "groups": groups, "turns": turns, "copying": copying, "problems": problems,
		"connections_signin": map[string]interface{}{"count": len(signin), "names": signin},
		"capacity":           capacity, "licences": licences, "plans": plans, "test_vms": tests, "unseen_vms": unseen, "checks": checks, "waves": waves, "app_groups_held": held, "record_missed": misses, "notices": notes, "version": m.cfg.Version, "built_at": set.at.UTC(), "took_ms": float64(time.Since(t0).Microseconds()) / 1000}
}

// capacityWarning: a destination whose last capacity check says the
// machines still to be created there do not all fit.
type capacityWarning struct {
	Destination string    `json:"destination"`
	Waiting     int       `json:"waiting"` // machines whose VM is not created yet
	Fits        int       `json:"fits"`
	Note        string    `json:"note,omitempty"`
	Checked     time.Time `json:"checked"`
}

// capacityWarnings: m.mu held.
func (m *Manager) capacityWarnings() []capacityWarning {
	waiting := map[string]int{}
	for _, j := range m.Jobs {
		if j.State == "new" {
			waiting[j.Destination]++
		}
	}
	out := []capacityWarning{}
	for name, d := range m.Dests {
		c := d.Capacity
		if c == nil || !c.Known || waiting[name] == 0 || c.Fits >= waiting[name] {
			continue
		}
		out = append(out, capacityWarning{Destination: name, Waiting: waiting[name], Fits: c.Fits, Note: c.Note, Checked: c.Checked})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Destination < out[j].Destination })
	return out
}

// nodeRow is one node in GET /api/nodes.
type nodeRow struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	Online     bool      `json:"online"`
	Remote     string    `json:"remote"`
	Version    string    `json:"version"`
	LastSeen   time.Time `json:"last_seen"`
	JobID      string    `json:"job_id,omitempty"`
	Via        string    `json:"via,omitempty"`
	Connection string    `json:"connection,omitempty"`
	VMRef      string    `json:"vm_ref,omitempty"`
	Platform   string    `json:"platform,omitempty"`
	OS         string    `json:"os,omitempty"`
	DiskMB     []int64   `json:"disk_mb,omitempty"`
	Origin     *Origin   `json:"origin,omitempty"`
	// Hardware: what the machine says it is ("a physical machine (Dell
	// Inc. PowerEdge R740)", "a VM (KVM)"); empty when it does not say.
	Hardware string `json:"hardware,omitempty"`
	Physical bool   `json:"physical,omitempty"`
	// IPs, DiskData: of a new VM that is free to be picked: where it reports
	// from, and which of its disks hold something.
	IPs      []string           `json:"ips,omitempty"`
	DiskData []bool             `json:"disk_data,omitempty"`
	USBDisks []transfer.DiskRef `json:"usb_disks,omitempty"` // Node.USBDisks
	// Off: a source that is switched off, and whose new VM is left off too when it is
	// added with off_stays_off (foundoff.go).
	Off bool `json:"off,omitempty"`
	// MACs, Migrated: of a source, its network cards, and whether it was cut over: what
	// tells two machines of one name from two entries of one machine.
	MACs     []string `json:"macs,omitempty"`
	Migrated bool     `json:"migrated,omitempty"`
}

// hNodes is GET /api/nodes[?kind=agent|receiver|collector|hyperv-host]:
// the nodes without their inventories and statuses.
// nodeRowOf: a node as GET /api/nodes lists it. m.mu held.
func (m *Manager) nodeRowOf(n *Node) nodeRow {
	row := nodeRow{ID: n.ID, Kind: n.Kind, Name: n.Name, Online: n.online(), Remote: n.Remote, Version: n.Version, LastSeen: n.LastSeen,
		JobID: n.JobID, Via: n.Via, Connection: n.Conn, VMRef: n.VMRef, DiskMB: append([]int64(nil), n.DiskMB...), Origin: n.Origin.clone(), Off: m.offNow(n)}
	if hw := n.hardware(); hw != nil {
		row.Hardware, row.Physical = hw.Text(), hw.Physical
	}
	if n.Machine != nil {
		row.Platform, row.OS = n.Machine.Platform, n.Machine.OS
		for _, c := range n.Machine.NICs {
			if n.Kind == "agent" && c.MAC != "" {
				row.MACs = append(row.MACs, c.MAC)
			}
		}
	}
	if j := m.jobAt(n); j != nil {
		row.Migrated = j.State == "done"
	}
	if n.Kind == "receiver" {
		row.IPs, row.DiskData, row.USBDisks = n.IPs, n.DiskData, n.USBDisks
	}
	return row
}

func (m *Manager) hNodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	qv := r.URL.Query()
	kind := qv.Get("kind")
	free := qv.Get("free") == "1"
	// q: words that must all be in the name, id, address, OS, platform,
	// connection or site (any case). offset/limit: a page (no limit: all);
	// count=1: only the counts.
	words := strings.Fields(strings.ToLower(qv.Get("q")))
	offset, _ := strconv.Atoi(qv.Get("offset"))
	limit, _ := strconv.Atoi(qv.Get("limit"))
	countOnly := qv.Get("count") == "1"
	// A named account: the sources of its scope that have no migration yet
	// (it sets them up); the others are in GET /api/machines.
	acct := acctOf(r)
	limited := acct != nil && acct.Role != RoleAdmin
	if limited && !free {
		fail(w, 403, fmt.Errorf("your account %s (%s) may list only the machines without a migration: add free=1", acct.Name, acct.Role))
		return
	}
	m.mu.Lock()
	out := make([]nodeRow, 0, len(m.Nodes))
	byKind := map[string]int{}
	for _, n := range m.Nodes {
		if kind != "" && n.Kind != kind {
			continue
		}
		if free && n.JobID != "" && m.Jobs[n.JobID] != nil {
			continue
		}
		if limited && !m.seesNode(acct, n) {
			continue
		}
		row := m.nodeRowOf(n)
		if len(words) > 0 {
			hay := strings.ToLower(strings.Join(append([]string{row.Name, row.ID, row.Remote, row.OS, row.Platform, row.Connection, row.Via}, n.IPs...), " "))
			if row.Origin != nil {
				hay += " " + strings.ToLower(row.Origin.Site+" "+row.Origin.Cluster+" "+row.Origin.Host)
			}
			ok := true
			for _, w := range words {
				if !strings.Contains(hay, w) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		byKind[row.Kind]++
		if !countOnly {
			out = append(out, row)
		}
	}
	m.mu.Unlock()
	total := 0
	for _, c := range byKind {
		total += c
	}
	if countOnly {
		writeJSON(w, 200, map[string]interface{}{"total": total, "kinds": byKind})
		return
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Name < out[j].Name || out[i].Name == out[j].Name && out[i].ID < out[j].ID
	})
	if offset < 0 {
		offset = 0
	}
	if offset > len(out) {
		offset = len(out)
	}
	out = out[offset:]
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	ans := map[string]interface{}{"nodes": out, "total": total, "kinds": byKind, "offset": offset}
	if free && !limited {
		// Whose download it was is not known: only an admin sees addresses.
		ans["fetched"] = m.fetches.list(m.now())
	}
	writeJSON(w, 200, ans)
}

// vmLateAfter: how long after it was started a new VM may take to report
// in before it is called late: twice the longest this manager measured,
// at least 5 minutes. m.mu held.
func (m *Manager) vmLateAfter() time.Duration {
	d := 5 * time.Minute
	if l, ok := m.reportInView()["longest_seconds"].(int); ok && time.Duration(2*l)*time.Second > d {
		d = time.Duration(2*l) * time.Second
	}
	return d
}

// vmLate: the new VM was started from the boot image by the manager and
// has not reported in for longer than after.
func vmLate(j *Job, now time.Time, after time.Duration) bool {
	return j.State == "provisioned" && j.Receiver == "" && j.ProvisionedAt != nil && now.Sub(*j.ProvisionedAt) > after
}

// tenantNets: a cutover handed j's new VM to a tenant of SCP, and it copies once more: where it
// is then, and what to do when it does not report in from there ("": it is not a tenant's).
// The page says it with story.tenant.* (app.js).
func tenantNets(j *Job) string {
	t, h := j.Target, j.SCP
	if t == nil || t.Tenant == "" || h == nil || !h.Allocated {
		return ""
	}
	var nets []string
	for _, c := range t.Cards {
		if n := firstOf(c.Label, c.Network); n != "" && !contains(nets, n) {
			nets = append(nets, n)
		}
	}
	in := "The last cutover handed it to tenant " + orText(t.TenantName, t.Tenant)
	if !h.Placed || len(nets) == 0 {
		return in + ", and its network card is on no network there. Give it one in SCP from which it reaches the manager, then start it from the boot image again"
	}
	return in + ", on " + strings.Join(nets, ", ") + ". If it does not reach the manager from there, give its network card another network in SCP, then start it from the boot image again"
}

// warnLateVMs says once per job, in its trail and log, that its new VM was
// started and has not reported in, and where to look. m.mu held.
func (m *Manager) warnLateVMs() {
	after, now := time.Duration(0), time.Now()
	for _, j := range m.Jobs {
		if j.lateWarned || j.State != "provisioned" || j.ProvisionedAt == nil {
			continue
		}
		if after == 0 {
			after = m.vmLateAfter()
		}
		if !vmLate(j, now, after) {
			continue
		}
		j.lateWarned = true
		vmid := ""
		if j.VM != nil {
			vmid = j.VM.ID
		}
		other := ""
		if d := m.Dests[j.Destination]; d != nil && d.Driver == "hci" && copyNetOf(d) == "" {
			other = ". If its network has no DHCP or no way to the manager, choose another one for the copy: Destinations, " + d.Name + ", Change settings, Copy over another network. hcimig then starts the new VM again by itself"
		} else if in := tenantNets(j); in != "" {
			other = ". " + in
		}
		m.jt(j).Event(trace.Warn, "provision.report-in", fmt.Sprintf("the new VM %q was started %s ago from the boot image and has not reported in (allowed: %s). "+
			"Open its console on the platform: the boot image's screen says what is missing, usually a network card on the right network, an address (DHCP) or a way to the manager at %s port %d%s",
			j.Name, now.Sub(*j.ProvisionedAt).Round(time.Second), after, m.advertise(), m.cfg.HTTPPort, other), trace.F{"vmid": vmid, "late_s": int64(now.Sub(*j.ProvisionedAt).Seconds())})
	}
}
