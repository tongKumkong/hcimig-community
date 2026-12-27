package manager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// How many copies read from one platform host at the same time.
//
// On the lab, two copies from one ESXi host were each a small fraction as
// fast as one alone. Another site's host may take four without noticing.
// Nobody should have to know which it is, so the manager finds out:
//
//   - Every copy says how much it read from its source and how long the
//     source took (transfer.Progress.ReadBytes, ReadMS). For each host the
//     manager adds that up over the copies that run from it: megabytes per
//     second in total, and milliseconds the host took per MiB.
//   - A host starts with one copy at a time. When another machine of that
//     host waits and the running copies have been measured, the manager
//     lets the one that waited longest start as a try.
//   - The try stays when the host delivers clearly more in total AND does
//     not answer much slower per MiB. A host that answers slower is slower
//     for the customer's own machines too: that is the sign that the copies
//     would get in the way of production, and it ends the try whatever the
//     total says.
//   - A try that does not stay is taken back at once: that one copy is
//     paused (it ran for about two minutes; what it wrote is kept) and
//     waits its turn again. The next try on that host comes later, and
//     later still after each one that failed.
//   - At a number that stayed, the host is watched on: when it answers
//     twice as slow as when the number was taken, several measurements in a
//     row (production got busy), new copies wait at one fewer. Copies that
//     run are not paused then: a long copy that is stopped has to read the
//     source again from the start, which costs the host more, not less.
//
// A cutover never waits and is never part of a try; while its final copy
// reads its source, the other copies from that host give way to it
// (cutoverfirst.go). A try that ends without a result (another copy ended
// or started meanwhile, too little was read) does not stay as one copy
// more than the number at once: it is paused like a try that did not stay.
// A fixed number can be set in Settings instead (Options.CopiesPerHost);
// then nothing is tried.
//
// A datastore and a site are looked at in another way too (paceflow.go): copies
// that hardly wait for it are not held back by it, whatever their total says.

var (
	paceSettle     = 30 * time.Second // after the copies on a host changed, before measuring
	paceWindow     = 60 * time.Second // one measurement
	paceMinBytes   = int64(64 << 20)  // read in one measurement, or it says nothing
	paceGain       = 0.5              // one more copy must add this share of one copy's speed
	paceCostRise   = 1.5              // and the host may take at most this much longer per MiB
	paceGuard      = 2.0              // at a number that stayed: this much slower than when it was taken ...
	paceGuardN     = 3                // ... this many measurements in a row: one fewer
	paceAgain      = 2 * time.Minute  // after a step up, before the next try
	paceBackoff    = 30 * time.Minute // after a try that was taken back; doubles each time ...
	paceBackoffMax = 6 * time.Hour    // ... up to this
	paceFresh      = 5 * time.Minute  // a measurement older than this is no base for a try
	paceCeiling    = 4                // the most the manager goes to by itself (Options.CopiesPerHostMax)
)

// paceMeasure is what the copies of one host did together in one window.
type paceMeasure struct {
	N    int       // copies running
	Rate float64   // MB/s read from the host, all copies together
	Cost float64   // ms the host took per MiB (request time added up over the copies)
	Idle bool      // a datastore or site for which the copies hardly waited (paceflow.go)
	At   time.Time // end of the window
}

// paceProbe: one more copy at once is being tried.
type paceProbe struct {
	from   int // copies before the try
	job    string
	before paceMeasure
	at     time.Time
}

// paceNote is the last thing the manager decided about a host, for the
// console: "kept", "back" (a try taken back), "guard" (one fewer because
// the host got slower).
type paceNote struct {
	Kind   string    `json:"kind"`
	N      int       `json:"n"`                // copies after the decision
	Tried  int       `json:"tried,omitempty"`  // copies during the try
	Rate   float64   `json:"mb_s"`             // MB/s in total at the tried number
	Before float64   `json:"before_mb_s"`      // MB/s in total before
	Slower float64   `json:"slower,omitempty"` // how much longer the host took per MiB (1 = the same)
	At     time.Time `json:"at"`
}

// hostPace is what the manager knows about one host. In memory: after a
// restart of the manager it is found again within minutes.
type hostPace struct {
	Limit int // copies at once (0 = not found out yet: one)
	nodes int // a cluster's (queue.go)

	set    string         // ids of the copies running, to notice a change
	own    map[string]int // the Mbit/s of each by a limit of its own (speedChanged)
	since  time.Time
	base   map[string][2]int64 // per copy: bytes read and ms taken at the start of the window
	baseAt time.Time
	last   *paceMeasure // the newest measurement with the present copies
	kept   *paceMeasure // the measurement at the number in Limit, to watch against
	slow   int

	probe   *paceProbe
	next    time.Time // no try before
	backoff time.Duration
	note    *paceNote

	paceFlow // a datastore or site (paceflow.go)
}

// paceLimit: copies at once through a gate as found so far (its start
// before anything was found). m.mu held.
func (m *Manager) paceLimit(key string) int {
	if hp := m.pace[key]; hp != nil && hp.Limit >= 1 {
		return hp.Limit
	}
	return m.gateStart(key)
}

// paceAuto: the manager finds the number by itself. m.mu held.
func (m *Manager) paceAuto() bool { return m.Options.CopiesPerHost <= 0 }

// paceCeil is the most copies at once the manager goes to by itself.
func (m *Manager) paceCeil() int {
	if n := m.Options.CopiesPerHostMax; n > 0 {
		return n
	}
	return paceCeiling
}

func (m *Manager) paceOf(key string) *hostPace {
	if m.pace == nil {
		m.pace = map[string]*hostPace{}
	}
	hp := m.pace[key]
	if hp == nil {
		hp = &hostPace{}
		m.pace[key] = hp
	}
	return hp
}

// hostLimit is how many copies may read from the host at once. m.mu held.
func (m *Manager) hostLimit(key string) int {
	if !m.paceAuto() {
		return m.Options.CopiesPerHost * m.gateNodes(key)
	}
	n := m.paceLimit(key)
	if c := m.gateCeil(key); n > c {
		n = c
	}
	return n
}

// paceFeed adds what a copy says to the job's running totals: what it read
// and how long the source took (hosts), what it compared and how long the
// destination and the way to it took (datastores, sites). The sender counts
// since the disk it names is that one, and what it compared (TotalDone) per
// pass; the totals only ever grow.
func (j *Job) paceFeed(p *transfer.Progress) {
	if p == nil {
		return
	}
	if p.Disk != j.paceDisk {
		j.paceDisk, j.paceLastB, j.paceLastMS, j.paceLastWait, j.paceLastSend, j.paceLastWork = p.Disk, 0, 0, 0, 0, 0
	}
	if p.ReadBytes > 0 { // an older reader says nothing of its reads
		if p.ReadBytes < j.paceLastB || p.ReadMS < j.paceLastMS {
			j.paceLastB, j.paceLastMS = 0, 0 // the next pass
		}
		j.paceBytes += p.ReadBytes - j.paceLastB
		j.paceMS += p.ReadMS - j.paceLastMS
		j.paceLastB, j.paceLastMS = p.ReadBytes, p.ReadMS
	}
	if p.TotalDone > 0 {
		if p.WaitMS < j.paceLastWait || p.SendMS < j.paceLastSend || p.WorkMS() < j.paceLastWork {
			j.paceLastWait, j.paceLastSend, j.paceLastWork = 0, 0, 0
		}
		j.paceWorkMS += p.WorkMS() - j.paceLastWork
		j.paceLastWork = p.WorkMS()
		j.paceDestMS += (p.WaitMS - j.paceLastWait) + (p.SendMS - j.paceLastSend)
		j.paceSiteMS += p.SendMS - j.paceLastSend
		if p.TotalDone > j.paceLastScan { // else it began again, or some of it is compared once more
			j.paceScan += p.TotalDone - j.paceLastScan
		}
		j.paceLastScan, j.paceLastWait, j.paceLastSend = p.TotalDone, p.WaitMS, p.SendMS
	}
}

// paceMetric: the bytes and the milliseconds a gate is measured by. A host
// by what was read from it and how long it took; a datastore by what was
// compared and how long the destination took to answer and to take it; a
// site by what was compared and how long sending it took.
func paceMetric(key string, j *Job) [2]int64 {
	switch gateKind(key) {
	case gateStore:
		if j.paceVia {
			return [2]int64{j.paceScan, j.paceDestMS - j.paceSiteMS} // what it sends waits for the link first
		}
		return [2]int64{j.paceScan, j.paceDestMS}
	case gateSite:
		return [2]int64{j.paceScan, j.paceSiteMS}
	}
	return [2]int64{j.paceBytes, j.paceMS}
}

func paceSnapshot(key string, js []*Job) map[string][2]int64 {
	b := map[string][2]int64{}
	for _, j := range js {
		b[j.ID] = paceMetric(key, j)
	}
	return b
}

func paceHost(key string) string {
	if i := strings.Index(key, "/"); i >= 0 {
		return key[i+1:]
	}
	return key
}

// paceTry lets j start as one more copy at once through the gates that are
// full, when the time for a try has come at each of them. Each judges the try
// by its own measure (paceDecide). busy: the copies running through a gate.
// m.mu held.
func (m *Manager) paceTry(j *Job, full []string, busy map[string][]*Job) bool {
	for _, key := range full {
		if !m.paceDue(j, key, busy[key]) {
			return false
		}
	}
	now := m.now()
	if j.QueuedAt != nil {
		j.paceQueued = *j.QueuedAt
	} else {
		j.paceQueued = now
	}
	for _, key := range full {
		hp, n := m.paceOf(key), len(busy[key])
		hp.probe = &paceProbe{from: n, job: j.ID, before: *hp.last, at: now}
		msg := fmt.Sprintf("one more copy at once is tried on %s: its %d running %s did %s MB/s together. This copy stays when it then delivers clearly more in total and does not answer slower; "+
			"otherwise it is paused after about two minutes and waits its turn (what it wrote is kept)", gateLabel(key), n, plural(n, "copy", "copies"), trace.Num(hp.last.Rate, 0))
		j.logStep(trace.Info, "copy.pace", trace.PhStart, msg, trace.F{"host": paceHost(key), "from": n, "mb_s": round1(hp.last.Rate), "ms_per_mib": round1(hp.last.Cost)})
	}
	return true
}

// paceDue: the time has come to try j as one more copy at once through a gate
// that is full. m.mu held.
func (m *Manager) paceDue(j *Job, key string, busy []*Job) bool {
	if fixedGate(key) || perHost(key) && !m.paceAuto() {
		return false
	}
	hp, now := m.paceOf(key), m.now()
	n := len(busy)
	if hp.probe != nil || now.Before(hp.next) || n != m.paceLimit(key) || n >= m.gateCeil(key) {
		return false
	}
	if hp.last == nil || hp.last.N != n || now.Sub(hp.last.At) > paceFresh {
		return false // the running copies are not measured yet (or say too little)
	}
	for _, o := range busy {
		if o.State == "cutover" || o.final || o.Stopping != nil || m.forCutover(o) && !m.forCutover(j) {
			return false // never next to a cutover (but the machines of one group beside each other)
		}
	}
	return true
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func round1(f float64) float64 { return trace.Round(f, 1) }

// paceTick measures the gates copies run through (hosts, datastores,
// sites) and decides. m.mu held.
func (m *Manager) paceTick() {
	now := m.now()
	run := map[string][]*Job{}
	for _, j := range m.Jobs {
		if !running(j) || m.standsStill(j) {
			continue
		}
		for _, k := range m.gatesOf(j, m.Nodes[j.SourceNode]) {
			if fixedGate(k) || perHost(k) && !m.paceAuto() {
				continue
			}
			run[k] = append(run[k], j)
		}
	}
	for k, hp := range m.pace {
		if len(run[k]) == 0 && hp.set != "" {
			hp.set, hp.base, hp.last, hp.slow = "", nil, nil, 0
			if p := hp.probe; p != nil && now.Sub(p.at) > paceSettle {
				hp.probe = nil
			}
		}
	}
	for k, js := range run {
		hp := m.paceOf(k)
		if m.heldBySpeed(js) {
			// They go as fast as somebody lets them (timeshare.go), not as fast as this
			// host, datastore or link takes them. What was found before stays.
			hp.set, hp.base, hp.last, hp.slow, hp.flows = "", nil, nil, 0, nil
			if p := hp.probe; p != nil {
				m.paceUndecided(k, hp, "a speed limit holds the copies")
			}
			continue
		}
		if m.speedChanged(hp, js) {
			if hp.set = ""; hp.probe != nil {
				m.paceUndecided(k, hp, "the speed of a copy was changed meanwhile")
			}
		}
		m.flowTick(k, hp, js, now)
		sort.Slice(js, func(a, b int) bool { return js[a].ID < js[b].ID })
		ids, several := make([]string, len(js)), false
		for i, j := range js {
			ids[i] = j.ID
			if n := j.severalDisks(); n > 0 {
				ids[i], several = fmt.Sprintf("%s*%d", j.ID, n), true
			}
		}
		if set := strings.Join(ids, ","); set != hp.set {
			m.paceSetChanged(k, hp, js, now)
			hp.set, hp.since, hp.base, hp.last, hp.slow = set, now, nil, nil, 0
			continue
		}
		if several {
			// What they do together says nothing of so many copies of one disk each.
			// They read one each as soon as that is asked (diskpace.go).
			if p := hp.probe; p != nil && now.Sub(p.at) > 5*paceWindow {
				m.paceUndecided(k, hp, "a copy reads several disks at once")
			}
			continue
		}
		if hp.base == nil {
			if now.Sub(hp.since) >= paceSettle {
				hp.base, hp.baseAt = paceSnapshot(k, js), now
			}
			continue
		}
		if now.Sub(hp.baseAt) < paceWindow {
			continue
		}
		var db, dms int64
		for _, j := range js {
			b, cur := hp.base[j.ID], paceMetric(k, j)
			db += cur[0] - b[0]
			dms += cur[1] - b[1]
		}
		secs := now.Sub(hp.baseAt).Seconds()
		hp.base, hp.baseAt = paceSnapshot(k, js), now
		if db < paceMinBytes || dms <= 0 || secs <= 0 {
			// Too little was read to say anything: copies that find little
			// changed, or a reader of an older build that does not say.
			hp.last = nil
			if p := hp.probe; p != nil && now.Sub(p.at) > 5*paceWindow {
				m.paceUndecided(k, hp, "the copies read too little to tell")
			}
			continue
		}
		mm := paceMeasure{N: len(js), Rate: float64(db) / 1e6 / secs, Cost: float64(dms) / (float64(db) / (1 << 20)), At: now,
			Idle: flowGate(k) && hp.gateIdle(now)}
		hp.last = &mm
		m.paceDecide(k, hp, mm)
	}
}

// paceSetChanged: other copies run from the host than at the last round.
func (m *Manager) paceSetChanged(key string, hp *hostPace, js []*Job, now time.Time) {
	p := hp.probe
	if p == nil {
		return
	}
	in := false
	for _, j := range js {
		if j.ID == p.job {
			in = true
		}
	}
	switch {
	case in && len(js) == p.from+1:
		// The try's copy has started: measured from here.
	case !in && len(js) == p.from && now.Sub(p.at) < paceSettle:
		// Not started yet.
	default:
		m.paceUndecided(key, hp, "another copy from this host ended or started meanwhile")
	}
}

// paceUndecided ends a try without a result: nothing changes, and the next
// try may come soon.
func (m *Manager) paceUndecided(key string, hp *hostPace, why string) {
	p := hp.probe
	hp.probe = nil
	hp.next = m.now().Add(paceAgain)
	j := m.Jobs[p.job]
	if j == nil {
		return
	}
	// The try's copy is one more than the number that stays when the others
	// still run: it does not stay as an extra copy (the lab, 2026-12-11:
	// three copies read from a host that "takes 1 at once", one of them a
	// cutover's final copy). Paused like a try that did not stay.
	limit := m.gateLimit(key)
	if running(j) && len(m.runningAt(key, j)) >= limit {
		msg := fmt.Sprintf("the try with one more copy at once on %s ended without a result (%s); the number at once stays %d", gateLabel(key), why, limit)
		if m.pacePause(j, msg) {
			return // the record of the pause says the rest
		}
		j.logStep(trace.Info, "copy.pace", trace.PhSkip, msg+". This copy goes on (it is part of a cutover, or is ending)", trace.F{"host": paceHost(key), "why": why})
		return
	}
	j.logStep(trace.Info, "copy.pace", trace.PhSkip, fmt.Sprintf("the try with one more copy at once on %s ended without a result (%s): this copy goes on, and the number at once stays %d",
		gateLabel(key), why, m.paceLimit(key)), trace.F{"host": paceHost(key), "why": why})
}

// runningAt: the copies running through gate key now that take a place there from j
// (takesPlace). m.mu held.
func (m *Manager) runningAt(key string, j *Job) []*Job {
	var out []*Job
	for _, o := range m.Jobs {
		if o == j || !running(o) {
			continue
		}
		for _, k := range m.gatesOf(o, m.Nodes[o.SourceNode]) {
			if k == key {
				out = append(out, o)
				break
			}
		}
	}
	return m.takesPlace(out, key, j)
}

// paceDecide acts on a measurement.
func (m *Manager) paceDecide(key string, hp *hostPace, mm paceMeasure) {
	now, host, label := m.now(), paceHost(key), gateLabel(key)
	if p := hp.probe; p != nil {
		if mm.N != p.from+1 {
			return
		}
		hp.probe = nil
		slower := mm.Cost / p.before.Cost
		f := trace.F{"host": host, "copies": mm.N, "mb_s": round1(mm.Rate), "before_mb_s": round1(p.before.Rate), "ms_per_mib": round1(mm.Cost), "before_ms_per_mib": round1(p.before.Cost)}
		pj := m.Jobs[p.job]
		if mm.Rate >= p.before.Rate*(1+paceGain/float64(p.from)) && slower <= paceCostRise || mm.Idle {
			hp.Limit, hp.kept, hp.slow, hp.backoff, hp.next = mm.N, &mm, 0, 0, now.Add(paceAgain)
			hp.note = &paceNote{Kind: "kept", N: mm.N, Tried: mm.N, Rate: round1(mm.Rate), Before: round1(p.before.Rate), Slower: round1(slower), At: now}
			msg := fmt.Sprintf("%s takes %d copies at once: together they did %s MB/s (%s MB/s with %d), and it answers %s. That number is used from now on",
				label, mm.N, trace.Num(mm.Rate, 0), trace.Num(p.before.Rate, 0), p.from, slowerWords(slower))
			m.tr.Event(trace.Info, "copy.pace", msg, f)
			if pj != nil {
				pj.logStep(trace.Info, "copy.pace", trace.PhOK, msg, f)
			}
			return
		}
		if hp.backoff == 0 {
			hp.backoff = paceBackoff
		} else if hp.backoff *= 2; hp.backoff > paceBackoffMax {
			hp.backoff = paceBackoffMax
		}
		hp.Limit, hp.next = p.from, now.Add(hp.backoff)
		hp.note = &paceNote{Kind: "back", N: p.from, Tried: mm.N, Rate: round1(mm.Rate), Before: round1(p.before.Rate), Slower: round1(slower), At: now}
		why := fmt.Sprintf("with %d copies at once %s delivered %s MB/s in total (%s MB/s with %d) and answered %s", mm.N, label, trace.Num(mm.Rate, 0), trace.Num(p.before.Rate, 0), p.from, slowerWords(slower))
		m.tr.Event(trace.Info, "copy.pace", why+": back to "+fmt.Sprint(p.from)+" at once; the next try is in "+hp.backoff.String(), f)
		if pj != nil {
			if m.pacePause(pj, why) {
				return // the record of the pause says the rest
			}
			pj.logStep(trace.Info, "copy.pace", trace.PhSkip, why+": the number at once stays "+fmt.Sprint(p.from)+". This copy goes on (it is part of a cutover, or is ending)", f)
		}
		return
	}
	// A number that stayed is watched: the host may get busy with its own work.
	least := 1
	if flowGate(key) {
		least = m.gateStart(key) // (paceflow.go)
	}
	if hp.Limit > least && mm.N == hp.Limit && hp.kept != nil && hp.kept.N == mm.N {
		if mm.Cost > hp.kept.Cost*paceGuard && !mm.Idle {
			hp.slow++
		} else {
			hp.slow = 0
		}
		if hp.slow >= paceGuardN {
			slower := mm.Cost / hp.kept.Cost
			if hp.backoff == 0 {
				hp.backoff = paceBackoff
			}
			hp.note = &paceNote{Kind: "guard", N: hp.Limit - 1, Tried: mm.N, Rate: round1(mm.Rate), Before: round1(hp.kept.Rate), Slower: round1(slower), At: now}
			m.tr.Event(trace.Info, "copy.pace", fmt.Sprintf("%s answers %s than when %d copies at once were taken: the copies that run go on, new ones wait until %d run; the next try is in %s",
				label, slowerWords(slower), mm.N, hp.Limit-1, hp.backoff), trace.F{"host": host, "copies": mm.N, "ms_per_mib": round1(mm.Cost), "kept_ms_per_mib": round1(hp.kept.Cost)})
			hp.Limit, hp.kept, hp.slow, hp.next = hp.Limit-1, nil, 0, now.Add(hp.backoff)
		}
		return
	}
	if mm.N == m.paceLimit(key) && (hp.kept == nil || hp.kept.N != mm.N) {
		hp.kept = &mm
		if gateKind(key) == gateCluster {
			// It begins with several copies: that number is watched too,
			// before any try.
			hp.Limit = mm.N
		}
	}
}

func slowerWords(x float64) string {
	switch {
	case x < 1.1:
		return "as fast as before"
	case x < 2:
		return fmt.Sprintf("%.0f%% slower", (x-1)*100)
	default:
		return fmt.Sprintf("%.1f times slower", x)
	}
}

// pacePause stops the copy of a try that did not stay and puts it back in
// the line (one that was a try beside the copies of its application group: in
// the line of those). Not the copy right before a cutover, or its final one.
// m.mu held.
func (m *Manager) pacePause(j *Job, why string) bool {
	if j.State != "syncing" || j.final || j.ThenCutover || j.Stopping != nil {
		return false
	}
	j.pacePaused = why
	if err := m.stopPass(j); err != nil {
		j.pacePaused = ""
		return false
	}
	return true
}

// paceView is what the console shows per host. m.mu held.
func (m *Manager) paceView() []map[string]interface{} {
	out := []map[string]interface{}{}
	if !m.paceAuto() {
		return out
	}
	copies := map[string]int{}
	for _, j := range m.Jobs {
		if running(j) {
			for _, k := range []string{turnKey(m.Nodes[j.SourceNode]), clusterKey(m.Nodes[j.SourceNode])} {
				if k != "" {
					copies[k]++
				}
			}
		}
	}
	keys := make([]string, 0, len(m.pace))
	for k, hp := range m.pace {
		if !perHost(k) {
			continue // datastores and sites: shown with the machines that wait for them
		}
		if hp.Limit > 0 || hp.note != nil || hp.probe != nil || copies[k] > 0 {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		hp := m.pace[k]
		v := map[string]interface{}{"host": paceHost(k), "at_once": m.hostLimit(k), "running": copies[k], "trying": hp.probe != nil}
		if hp.note != nil {
			v["last"] = hp.note
		}
		if hp.last != nil {
			v["mb_s"] = round1(hp.last.Rate)
		}
		if hp.next.After(m.now()) && m.paceLimit(k) < m.gateCeil(k) {
			v["next_try"] = hp.next
		}
		out = append(out, v)
	}
	return out
}
