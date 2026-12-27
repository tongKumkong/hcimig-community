package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// Many at once: POST /api/jobs/batch adds the VMs of a connection as
// machines in the background (a reader per VM, then its job with one set-up
// for all); POST /api/machines/act does one action on many machines.

// BatchSetup is the set-up of every job of a batch: the fields of POST
// /api/jobs other than the source and the name.
type BatchSetup struct {
	Destination string            `json:"destination,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	Path        string            `json:"path,omitempty"`
	IntervalMin int               `json:"interval_min,omitempty"`
	KeepMAC     bool              `json:"keep_mac,omitempty"`
	KeepUUID    bool              `json:"keep_uuid,omitempty"`
	Freeze      bool              `json:"freeze,omitempty"`
	SourceAfter string            `json:"source_after,omitempty"`
	StartDest   bool              `json:"start_destination,omitempty"`
	OffStaysOff bool              `json:"off_stays_off,omitempty"` // with StartDest: not that of a VM that is switched off (foundoff.go)
	LimitMbps   int               `json:"limit_mbps,omitempty"`
	Times       *Times            `json:"times,omitempty"`         // in place of limit_mbps and copy_priority (times.go)
	FirstCopyAt *time.Time        `json:"first_copy_at,omitempty"` // no first copy begins before
	NoCompress  bool              `json:"no_compress,omitempty"`
	AutoStart   bool              `json:"auto_start,omitempty"`
	// DiskMayMove: the word of who asks to start the VMs of an HCI from the
	// boot image also where HCI may move their disks from VirtIO to IDE
	// (diskMayMove). Without it such a VM is refused.
	DiskMayMove bool `json:"disk_may_move,omitempty"`
	// Target: where every VM of the batch goes (mapping.go); without it and
	// without a destination the mapping rules decide per VM.
	Target *Target `json:"target,omitempty"`
}

// maxBatchSelects: scopes in one batch.
const maxBatchSelects = 500

// BatchSelect picks VMs of the connection's list like
// GET /api/connections/<name>/vms does.
type BatchSelect struct {
	Datacenter string `json:"datacenter,omitempty"`
	Cluster    string `json:"cluster,omitempty"`
	Host       string `json:"host,omitempty"`
	Folder     string `json:"folder,omitempty"`
	Q          string `json:"q,omitempty"`
	Power      string `json:"power,omitempty"`
	// All: every VM of the connection, said in so many words. A scope that
	// names nothing is refused: it is a mistake more often than a wish.
	All bool `json:"all,omitempty"`
}

// BatchReq is the body of POST /api/jobs/batch.
type BatchReq struct {
	acct *Account       // who asks (accounts.go)
	zone *time.Location // their time zone (timezone.go)
	// Key: the caller's name for this request. The same key again answers
	// with the batch it started (nothing is started twice).
	Key        string       `json:"key,omitempty"`
	Connection string       `json:"connection"`
	Refs       []string     `json:"refs,omitempty"`
	Select     *BatchSelect `json:"select,omitempty"`
	// Selects: several scopes at once (clusters, hosts, folders, a search);
	// the VMs of all of them, with refs, each VM once.
	Selects    []BatchSelect `json:"selects,omitempty"`
	Setup      *BatchSetup   `json:"setup,omitempty"`
	UseMapping bool          `json:"use_mapping,omitempty"`
	Wave       string        `json:"wave,omitempty"`
	// own: each VM's own wave, destination, target and plan, by ref, for a
	// batch started from a list of machines (plan.go). Where a VM goes is
	// then decided per VM when its job is made (the list, the rules, its
	// wave's target, the one destination), not once for the batch.
	own map[string]*batchOwn
	// AppGroup, AppTier: the application group every VM of this batch goes
	// into, and its place in the group's start order (appgroup.go).
	AppGroup string `json:"app_group,omitempty"`
	AppTier  int    `json:"app_tier,omitempty"`
}

// BatchItem is one VM of a batch.
type BatchItem struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	// State: waiting | attaching | enrolling | added | skipped | refused
	State  string `json:"state"`
	Job    string `json:"job,omitempty"`
	Node   string `json:"node,omitempty"`
	Reason string `json:"reason,omitempty"`
	since  time.Time
	// own: this VM's own wave, destination, target and plan, for a batch
	// started from a list of machines (plan.go); nil: the batch's set-up.
	own *batchOwn
}

// batchOwn is what a list says for one VM of a batch.
type batchOwn struct {
	wave, destination string
	target            *Target
	plan              *JobPlan
	addrs             []CardChoice // the new VM's addresses (newaddr.go)
}

// Batch is one POST /api/jobs/batch, running or finished.
type Batch struct {
	ID         string `json:"id"`
	Key        string `json:"key,omitempty"`
	Connection string `json:"connection"`
	Wave       string `json:"wave,omitempty"`
	AppGroup   string `json:"app_group,omitempty"`
	AppTier    int    `json:"app_tier,omitempty"`
	Account    string `json:"account,omitempty"` // the named account that started it
	acct       *Account
	zone       *time.Location
	Created    time.Time   `json:"created"`
	Finished   *time.Time  `json:"finished,omitempty"`
	State      string      `json:"state"` // running | done | cancelled
	Total      int         `json:"total"`
	Added      int         `json:"added"`
	LeftOff    int         `json:"left_off,omitempty"` // of these: switched off, so their new VMs are left off too (foundoff.go)
	Skipped    int         `json:"skipped"`
	Refused    int         `json:"refused"`
	Progress   string      `json:"progress"`
	Parallel   int         `json:"parallel"` // readers being started at once now
	Items      []BatchItem `json:"items,omitempty"`
	// Cursor: with GET ...?since=<cursor>, only the items that changed
	// after that cursor are sent (Changed: true); the counts always.
	Cursor  int64 `json:"cursor"`
	Changed bool  `json:"changed_only,omitempty"`
	setup   BatchSetup
	cancel  chan struct{}
	// seen, itemSeq: each item as last looked at, and the cursor at which
	// it last changed (found when the batch is looked at).
	seen    []BatchItem
	itemSeq []int64
}

// track notes which items changed since the batch was last looked at.
// m.bt.mu held.
func (b *Batch) track() {
	for len(b.seen) < len(b.Items) {
		b.seen = append(b.seen, BatchItem{})
		b.itemSeq = append(b.itemSeq, 0)
	}
	for i := range b.Items {
		it := b.Items[i]
		if b.itemSeq[i] == 0 || it.State != b.seen[i].State || it.Job != b.seen[i].Job || it.Node != b.seen[i].Node || it.Reason != b.seen[i].Reason || it.Name != b.seen[i].Name {
			b.Cursor++
			b.itemSeq[i], b.seen[i] = b.Cursor, it
		}
	}
}

// viewSince: the batch with only the items changed after cursor since.
// m.bt.mu held.
func (b *Batch) viewSince(since int64) Batch {
	b.track()
	c := b.view(false)
	c.Changed = true
	c.Items = []BatchItem{}
	for i := range b.Items {
		if b.itemSeq[i] > since {
			c.Items = append(c.Items, b.Items[i])
		}
	}
	return c
}

type batches struct {
	mu   sync.Mutex
	byID map[string]*Batch
	keys map[string]string // batchKey(account, key) -> id
}

// batchKey: a request's key is its account's own (the admin token's is
// account ""): the same key from another account starts that account's
// own batch and never answers with this one.
func batchKey(account, key string) string { return account + "\x00" + key }

// keepBatches: finished batches kept for their results.
const keepBatches = 50

// Readers started at once by a batch: begins at batchStart, one more each
// time a reader reports in quickly, half when one is slow or fails; never
// above Options.BatchParallelMax (default batchParallelMax).
const (
	batchStart       = 4
	batchParallelMax = 32
	batchEnrollWait  = 10 * time.Minute
	batchQuick       = time.Minute
)

func (b *Batch) progress() {
	done := b.Added + b.Skipped + b.Refused
	b.Progress = fmt.Sprintf("%d of %d added", b.Added, b.Total)
	if b.Skipped+b.Refused > 0 {
		b.Progress += fmt.Sprintf(" (%d already there, %d not added)", b.Skipped, b.Refused)
	}
	if done == b.Total && b.State == "running" {
		b.State = "done"
		now := time.Now().UTC()
		b.Finished = &now
	}
}

// view is a copy to encode; items only when asked for.
func (b *Batch) view(items bool) Batch {
	b.track()
	c := *b
	c.Items, c.seen, c.itemSeq = nil, nil, nil
	if items {
		c.Items = append([]BatchItem(nil), b.Items...)
	}
	return c
}

// startBatch checks the request, picks the VMs and starts the work.
func (m *Manager) startBatch(req BatchReq) (*Batch, bool, error) {
	if a := req.acct; a != nil && a.Role != RoleAdmin {
		m.mu.Lock()
		ok := m.connIn(a, req.Connection)
		m.mu.Unlock()
		// Refusals for the account: answered 403, as POST /api/jobs.
		switch {
		case a.Role != RoleOperator:
			return nil, false, scopeErr{fmt.Errorf("your account %s (%s) may not add machines", a.Name, a.Role)}
		case !ok:
			return nil, false, scopeErr{fmt.Errorf("your account %s may not add machines of %s", a.Name, req.Connection)}
		case req.Wave != "" && !listHas(a.Scope.Waves, req.Wave):
			return nil, false, scopeErr{fmt.Errorf("your account %s may not use wave %s", a.Name, req.Wave)}
		case req.Setup != nil && trustedAdminOnly(a, req.Setup.Params["change_record"]) != nil:
			return nil, false, scopeErr{trustedAdminOnly(a, req.Setup.Params["change_record"])}
		}
		if err := m.groupArgAllowed(a, req.AppGroup); err != nil {
			return nil, false, scopeErr{err}
		}
	}
	if req.Key != "" {
		m.bt.mu.Lock()
		if id, ok := m.bt.keys[batchKey(accountName(req.acct), req.Key)]; ok {
			b := m.bt.byID[id]
			m.bt.mu.Unlock()
			if b != nil {
				return b, true, nil
			}
		} else {
			m.bt.mu.Unlock()
		}
	}
	m.mu.Lock()
	c := m.Conns[req.Connection]
	m.mu.Unlock()
	if c == nil {
		return nil, false, fmt.Errorf("no connection called %q", req.Connection)
	}
	if connKinds[c.Kind] == nil {
		return nil, false, fmt.Errorf("a %s connection has no VMs to add", c.Kind)
	}
	sels := req.Selects
	if req.Select != nil {
		sels = append([]BatchSelect{*req.Select}, sels...)
	}
	if len(req.Refs) == 0 && len(sels) == 0 {
		return nil, false, errors.New("give refs (the VMs), select or selects (clusters, hosts, folders or q)")
	}
	if len(sels) > maxBatchSelects {
		return nil, false, fmt.Errorf("at most %d scopes in one batch (%d given)", maxBatchSelects, len(sels))
	}
	for _, s := range sels {
		if s == (BatchSelect{}) {
			return nil, false, errors.New("a scope in selects is empty: name a datacenter, cluster, host, folder, q or power, or say all")
		}
	}
	setup := BatchSetup{}
	if req.Setup != nil {
		setup = *req.Setup
	}
	if err := checkJobParams(setup.Params); err != nil {
		return nil, false, err // said once, not per VM
	}
	m.mu.Lock()
	t, err := m.newTimes(setup.Times, setup.LimitMbps, setup.Params, req.zone)
	if err != nil {
		m.mu.Unlock()
		return nil, false, err
	}
	setup.Times = t
	if req.UseMapping && (setup.Destination != "" || !setup.Target.empty()) {
		m.mu.Unlock()
		return nil, false, errors.New("use_mapping lets the rules decide: give no destination or target in setup")
	}
	// Without a destination or target the rules decide per VM (a VM no
	// rule takes is refused with the reason); without rules, the one real
	// destination, said now.
	waveHasTarget := req.Wave != "" && m.Waves[req.Wave] != nil && !m.Waves[req.Wave].Target.empty()
	if setup.Destination == "" && setup.Target.empty() && !req.UseMapping && !m.Mappings.any() && !waveHasTarget && req.own == nil {
		d, err := m.defaultDestination()
		if err != nil {
			m.mu.Unlock()
			return nil, false, err
		}
		setup.Destination = d
	}
	if req.UseMapping && !m.Mappings.any() {
		m.mu.Unlock()
		return nil, false, errors.New("there are no mapping rules yet (PUT /api/mappings)")
	}
	if setup.Destination != "" && m.Dests[setup.Destination] == nil {
		m.mu.Unlock()
		return nil, false, fmt.Errorf("destination %q is not configured", setup.Destination)
	}
	if err := m.waveCheck(req.Wave); err != nil {
		m.mu.Unlock()
		return nil, false, err
	}
	if req.AppGroup = strings.TrimSpace(req.AppGroup); req.AppGroup != "" {
		if err := m.appGroupCheck(req.AppGroup, req.AppTier); err != nil {
			m.mu.Unlock()
			return nil, false, err
		}
	}
	m.mu.Unlock()
	if err := (&Job{}).setAfter(setup.SourceAfter); err != nil {
		return nil, false, err
	}
	l, err := m.listConn(c, listMaxAge)
	if err != nil {
		return nil, false, err
	}
	b := &Batch{ID: proto.NewToken()[:10], Key: req.Key, Connection: c.Name, Wave: req.Wave, AppGroup: req.AppGroup, AppTier: req.AppTier, Created: time.Now().UTC(), State: "running", acct: req.acct, Account: accountName(req.acct), zone: req.zone,
		setup: setup, cancel: make(chan struct{})}
	seen := map[string]bool{}
	addRow := func(v *vmRow) {
		if seen[v.Ref] {
			return
		}
		seen[v.Ref] = true
		b.Items = append(b.Items, BatchItem{Ref: v.Ref, Name: v.Name, State: "waiting", own: req.own[v.Ref]})
	}
	for _, ref := range req.Refs {
		if i, ok := l.byRef[ref]; ok {
			addRow(&l.Rows[i])
		} else if !seen[ref] {
			seen[ref] = true
			b.Items = append(b.Items, BatchItem{Ref: ref, State: "refused", Reason: fmt.Sprintf("not in the list of %s: list its VMs again if the VM is new", c.Name)})
		}
	}
	if len(sels) > 0 {
		fs := make([]vmFilter, len(sels))
		for k, s := range sels {
			fs[k] = s.filter()
		}
		for i := range l.Rows {
			for k := range fs {
				if fs[k].match(&l.Rows[i], "") {
					addRow(&l.Rows[i])
					break
				}
			}
		}
	}
	if len(b.Items) == 0 {
		return nil, false, errors.New("no VM of the list matches")
	}
	// Already added, or not possible: said now.
	m.mu.Lock()
	asked := make(map[string]bool, len(b.Items))
	for i := range b.Items {
		asked[strings.ToLower(b.Items[i].Ref)] = true
	}
	later := m.followTo(c, asked)
	added := m.addedOf(c.Name)
	for i := range b.Items {
		it := &b.Items[i]
		if it.State != "waiting" {
			continue
		}
		if l := later[strings.ToLower(it.Ref)]; l.job != "" {
			it.State, it.Job, it.Reason = "skipped", l.job, "already added; "+l.text
			continue
		}
		if id := added[it.Ref]; id != "" {
			if j := m.Jobs[id]; j != nil {
				it.State, it.Job, it.Reason = "skipped", id, "already added"
				// Already there, with a reader that does not report in: it
				// is started again where it runs, or that place is named
				// (readerback.go; the lab, 2026-12-11: "1 already there"
				// and nothing else, for a VM that could not be copied).
				if src := m.Nodes[j.SourceNode]; src != nil && j.State != "done" && !src.online() {
					started, off := m.readerBack(src)
					if started != "" {
						it.Reason += "; " + started
						j.logStep(trace.Info, "source.reader", "", started+" (a batch found this VM already added, with its reader not reporting in)", trace.F{"reader": src.ID, "via": src.Via})
					} else if off != "" {
						it.Reason += "; " + off
					}
				}
			} else {
				it.Node = id // a source without its job yet: the job is made
			}
			continue
		}
		if v := &l.Rows[l.byRef[it.Ref]]; v.Blocked != "" {
			it.State, it.Reason = "refused", "cannot be read: "+orText(v.Error, v.Blocked)
		}
	}
	m.mu.Unlock()
	b.Total = len(b.Items)
	for _, it := range b.Items {
		switch it.State {
		case "skipped":
			b.Skipped++
		case "refused":
			b.Refused++
		}
	}
	b.progress()
	m.bt.mu.Lock()
	if k := batchKey(b.Account, req.Key); req.Key != "" {
		if id, ok := m.bt.keys[k]; ok && m.bt.byID[id] != nil {
			o := m.bt.byID[id]
			m.bt.mu.Unlock()
			return o, true, nil
		}
		m.bt.keys[k] = b.ID
	}
	m.bt.byID[b.ID] = b
	m.pruneBatches()
	m.bt.mu.Unlock()
	if b.State == "running" {
		go m.runBatch(b, c)
	}
	return b, false, nil
}

// pruneBatches drops the oldest finished batches past keepBatches. m.bt.mu held.
func (m *Manager) pruneBatches() {
	if len(m.bt.byID) <= keepBatches {
		return
	}
	var done []*Batch
	for _, b := range m.bt.byID {
		if b.State != "running" {
			done = append(done, b)
		}
	}
	sort.Slice(done, func(i, j int) bool { return done[i].Created.Before(done[j].Created) })
	for _, b := range done {
		if len(m.bt.byID) <= keepBatches {
			break
		}
		delete(m.bt.byID, b.ID)
		if b.Key != "" {
			delete(m.bt.keys, batchKey(b.Account, b.Key))
		}
	}
}

func (m *Manager) batchParallelMax() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := m.Options.BatchParallelMax; n > 0 {
		return n
	}
	return batchParallelMax
}

// runBatch starts a reader per VM, a few at a time, and makes each job
// once its reader reports in.
func (m *Manager) runBatch(b *Batch, c *Connection) {
	par := batchStart
	inFlight := map[int]bool{}
	next := 0
	word := ""
	if b.setup.DiskMayMove {
		if word = b.Account; word == "" {
			word = "admin"
		}
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		m.bt.mu.Lock()
		if b.State != "running" {
			m.bt.mu.Unlock()
			return
		}
		// Start more, up to par at once.
		var start []int
		for next < len(b.Items) && len(inFlight)+len(start) < par {
			it := &b.Items[next]
			if it.State == "waiting" {
				it.State, it.since = "attaching", time.Now()
				start = append(start, next)
			}
			next++
		}
		b.Parallel = par
		m.bt.mu.Unlock()
		for _, i := range start {
			inFlight[i] = true
			m.bt.mu.Lock()
			it := b.Items[i]
			m.bt.mu.Unlock()
			var err error
			if it.Node == "" {
				if m.attachFn != nil {
					err = m.attachFn(c, it.Ref, it.Name)
				} else {
					err = m.attachOnWord(c, it.Ref, it.Name, word)
				}
			}
			m.bt.mu.Lock()
			if err != nil {
				b.Items[i].State, b.Items[i].Reason = "refused", err.Error()
				b.Refused++
				delete(inFlight, i)
				par = halve(par)
			} else {
				b.Items[i].State = "enrolling"
			}
			b.progress()
			m.bt.mu.Unlock()
		}
		// Those whose reader reported in get their job.
		for i := range inFlight {
			m.bt.mu.Lock()
			it := b.Items[i]
			m.bt.mu.Unlock()
			m.mu.Lock()
			n := m.batchNode(c, it)
			var j *Job
			var err error
			leftOff, note := false, ""
			waited := time.Since(it.since)
			if n == nil && waited > batchEnrollWait {
				err = fmt.Errorf("reading this VM did not begin within %s: check that the connection's collector or host is on, then add it again", roundMin(batchEnrollWait))
				if why := m.readerSays(c, it.Ref); why != "" {
					err = fmt.Errorf("reading this VM did not begin within %s: %s", roundMin(batchEnrollWait), why)
				}
			}
			m.mu.Unlock()
			if n != nil {
				nj := &Job{Name: "", SourceNode: n.ID, Destination: b.setup.Destination, Params: copyParams(b.setup.Params),
					Path: b.setup.Path, IntervalMin: b.setup.IntervalMin, KeepMAC: b.setup.KeepMAC, KeepUUID: b.setup.KeepUUID, Freeze: b.setup.Freeze,
					SourceAfter: b.setup.SourceAfter, StartDest: b.setup.StartDest, OffStaysOff: b.setup.OffStaysOff, LimitMbps: b.setup.LimitMbps,
					Times: b.setup.Times, FirstCopyAt: b.setup.FirstCopyAt, NoCompress: b.setup.NoCompress, AutoStart: b.setup.AutoStart, Wave: b.Wave, AppGroup: b.AppGroup, AppTier: b.AppTier, Target: b.setup.Target.clone(), acct: b.acct, Account: b.Account, zone: b.zone}
				if o := it.own; o != nil {
					nj.Wave, nj.Destination, nj.Target, nj.Plan = o.wave, o.destination, o.target.clone(), o.plan.clone()
				}
				if j, err = m.CreateJob(nj); err == nil {
					m.mu.Lock()
					leftOff = j.FoundOff != nil
					m.mu.Unlock()
					if it.own != nil && len(it.own.addrs) > 0 {
						if _, aerr := m.SetAddresses(j.ID, it.own.addrs, b.acct); aerr != nil {
							note = listAddressNo + aerr.Error()
							m.mu.Lock()
							j.logStep(trace.Warn, "job.addresses", trace.PhFail, note, nil)
							m.mu.Unlock()
						}
					}
				}
			}
			if n == nil && err == nil {
				continue
			}
			most := m.batchParallelMax() // asked first: whoever has m.mu may wait for bt.mu (renameDestination)
			m.bt.mu.Lock()
			delete(inFlight, i)
			if err != nil {
				b.Items[i].State, b.Items[i].Reason = "refused", err.Error()
				b.Refused++
				par = halve(par)
			} else {
				b.Items[i].State, b.Items[i].Job, b.Items[i].Node, b.Items[i].Reason = "added", j.ID, n.ID, note
				b.Added++
				if leftOff {
					b.LeftOff++
				}
				if waited < batchQuick {
					par++
				} else if waited > 3*batchQuick {
					par = halve(par)
				}
			}
			if par > most {
				par = most
			}
			b.progress()
			m.bt.mu.Unlock()
		}
		m.bt.mu.Lock()
		done := b.State != "running"
		m.bt.mu.Unlock()
		if done {
			m.Flush()
			return
		}
		select {
		case <-tick.C:
		case <-b.cancel:
			m.bt.mu.Lock()
			if b.State == "running" {
				b.State = "cancelled"
				now := time.Now().UTC()
				b.Finished = &now
				for i := range b.Items {
					if s := b.Items[i].State; s == "waiting" || s == "attaching" || s == "enrolling" {
						b.Items[i].State, b.Items[i].Reason = "refused", "adding was stopped before this VM was added"
						b.Refused++
					}
				}
				b.Progress = fmt.Sprintf("%d of %d added (cancelled)", b.Added, b.Total)
			}
			m.bt.mu.Unlock()
			return
		}
	}
}

func halve(n int) int {
	if n /= 2; n < 1 {
		return 1
	}
	return n
}

func copyParams(p map[string]string) map[string]string {
	if p == nil {
		return nil
	}
	out := make(map[string]string, len(p))
	for k, v := range p {
		out[k] = v
	}
	return out
}

// batchNode finds the source node of a batch item once its reader has
// reported its machine. m.mu held.
func (m *Manager) batchNode(c *Connection, it BatchItem) *Node {
	if it.Node != "" {
		if n := m.Nodes[it.Node]; n != nil && n.Machine != nil {
			return n
		}
	}
	for _, n := range m.Nodes {
		if n.Kind != "agent" || n.Machine == nil || n.JobID != "" && m.Jobs[n.JobID] != nil {
			continue
		}
		if n.Conn == c.Name && n.VMRef == it.Ref {
			return n
		}
		// A reader of an older release does not say which VM it reads.
		if n.VMRef == "" && it.Name != "" && n.Name == it.Name && m.sourceConn("", n.Via) == c {
			return n
		}
	}
	return nil
}

// waveCheck: a batch or action may name a wave only if it exists. m.mu held.
func (m *Manager) waveCheck(name string) error {
	if name == "" {
		return nil
	}
	return m.waveExists(name)
}

// hBatch is POST /api/jobs/batch, GET /api/jobs/batch (the batches) and
// GET /api/jobs/batch/<id>, POST /api/jobs/batch/<id>/cancel.
func (m *Manager) hBatch(w http.ResponseWriter, r *http.Request) {
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/jobs/batch"), "/")
	switch {
	case rest == "" && r.Method == http.MethodPost:
		var req BatchReq
		if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&req); err != nil {
			fail(w, 400, err)
			return
		}
		req.acct, req.zone = acctOf(r), reqZone(r)
		b, again, err := m.startBatch(req)
		res := ""
		if err != nil {
			res = err.Error()
		}
		m.auditResult(r, "jobs.batch", req.Connection, res, trace.F{"refs": len(req.Refs), "select": req.Select, "selects": len(req.Selects), "wave": req.Wave, "key": req.Key})
		if err != nil {
			fail(w, statusOf(err, 400), err)
			return
		}
		m.bt.mu.Lock()
		v := b.view(true)
		m.bt.mu.Unlock()
		code := 202
		if again {
			code = 200
		}
		writeJSON(w, code, m.batchAnswer(r, v))
	case rest == "" && r.Method != http.MethodGet:
		wrongMethod(w, "GET or POST")
	case rest == "":
		sees := m.batchFilter(acctOf(r))
		m.bt.mu.Lock()
		out := []Batch{}
		for _, b := range m.bt.byID {
			if sees(b) {
				out = append(out, b.view(false))
			}
		}
		m.bt.mu.Unlock()
		sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
		writeJSON(w, 200, map[string]interface{}{"batches": out})
	default:
		id, action := rest, ""
		if i := strings.IndexByte(rest, '/'); i >= 0 {
			id, action = rest[:i], rest[i+1:]
		}
		sees := m.batchFilter(acctOf(r))
		m.bt.mu.Lock()
		b := m.bt.byID[id]
		if b != nil && !sees(b) {
			b = nil
		}
		if b == nil {
			m.bt.mu.Unlock()
			fail(w, 404, errors.New("no such batch"))
			return
		}
		if action == "cancel" && r.Method == http.MethodPost {
			if b.State == "running" {
				select {
				case <-b.cancel:
				default:
					close(b.cancel)
				}
			}
			m.bt.mu.Unlock()
			m.audit(r, "jobs.batch.cancel", id, nil)
			writeJSON(w, 200, map[string]bool{"ok": true})
			return
		}
		if action != "" && action != "cancel" {
			m.bt.mu.Unlock()
			noSuchCall(w, r, "a batch has GET /api/jobs/batch/{id} and POST /api/jobs/batch/{id}/cancel")
			return
		}
		if action == "cancel" {
			m.bt.mu.Unlock()
			wrongMethod(w, "POST")
			return
		}
		if r.Method != http.MethodGet {
			m.bt.mu.Unlock()
			wrongMethod(w, "GET")
			return
		}
		var v Batch
		if s := r.URL.Query().Get("since"); s != "" {
			since, _ := strconv.ParseInt(s, 10, 64)
			v = b.viewSince(since)
		} else {
			v = b.view(true)
		}
		m.bt.mu.Unlock()
		writeJSON(w, 200, m.batchAnswer(r, v))
	}
}

// batchAnswer: the batch, with ?rows=1 also the machine rows (C1's shape)
// of the jobs it added and the ids of those jobs, so that a page puts them
// in its lists without fetching the state again. Rows are built now, a
// chunk per hold of m.mu.
func (m *Manager) batchAnswer(r *http.Request, v Batch) interface{} {
	if r.URL.Query().Get("rows") != "1" {
		return v
	}
	ids := []string{}
	for _, it := range v.Items {
		if it.State == "added" && it.Job != "" {
			ids = append(ids, it.Job)
		}
	}
	rows := make([]*machineRow, 0, len(ids))
	var cx *rowCtx
	for i := 0; i < len(ids); i += machineChunk {
		end := i + machineChunk
		if end > len(ids) {
			end = len(ids)
		}
		m.mu.Lock()
		if cx == nil {
			cx = m.rowContext()
		}
		for _, id := range ids[i:end] {
			if j := m.Jobs[id]; j != nil {
				rows = append(rows, m.jobRow(j, cx))
			}
		}
		m.mu.Unlock()
	}
	// Rows the account may not see are left out (scopes, as /api/machines).
	if a := acctOf(r); a != nil {
		set := m.scopedSet(&machineSet{rows: rows}, a)
		rows = set.rows
	}
	if rows == nil {
		rows = []*machineRow{}
	}
	return struct {
		Batch
		JobIDs []string      `json:"job_ids"`
		Rows   []*machineRow `json:"rows"`
	}{v, ids, rows}
}
