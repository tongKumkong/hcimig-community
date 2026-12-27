package manager

// How far a source's record of what changed is trusted: the one rule.
//
// A copy after the first reads only what the source's record says was
// written since the copy before (or nothing, when it says nothing was). A
// wrong record means blocks that are never copied: a new VM that boots and
// is silently different. So a record that has not been run on real
// systems (platform.RecordProven: Hyper-V RCT, Nutanix changed regions,
// Windows ETW, the running-VMware CBT path, the Linux block trace, the
// boot image's write counters) is not trusted blindly. Each kind of source
// has a mode, in Settings and per job:
//
//   - off:     every copy compares everything, as if there were no record.
//     On a Linux with a kernel before 3.10 (platform.LinuxOld) the agent then
//     keeps none: that is the default there until it is proven.
//   - checked: (default for a record not proven) copies use the record, and
//     each also compares a random sample of blocks outside what it reported
//     (fresh places every pass, scaled with the disk, bounded in time).
//     Before a cutover the manager runs a compare-everything copy by
//     itself, while the source keeps serving: when Cut over is chosen, or
//     ahead of a planned cutover so that it ends before the planned time.
//     The final copy then relies on the record only for the minutes since.
//   - trusted: (default for a proven record) the record is used with the
//     fixed check blocks only.
//
// A record caught wrong (a sampled block, or the compare-everything copy,
// finds a difference it did not report) is distrusted for good for that
// job: every later copy compares everything, the job keeps what was found
// (Job.RecordWrong, also in the diagnostics bundle), the machine page and
// Today say so, and /api/summary counts it per kind.

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Record modes.
const (
	RecordOff     = "off"
	RecordChecked = "checked"
	RecordTrusted = "trusted"
)

// recordKinds are the kinds of source a mode can be set for.
var recordKinds = []string{"vmware", "hyperv", "nutanix", "scp", "linux", platform.LinuxOld, "windows", "image"}

func validRecordMode(s string) bool {
	return s == RecordOff || s == RecordChecked || s == RecordTrusted
}

// RecordMiss is what was found when a source's record was caught wrong.
type RecordMiss struct {
	At    time.Time `json:"at"`
	Pass  int       `json:"pass"`
	Kind  string    `json:"kind"` // vmware, hyperv, ...
	Mech  string    `json:"mech"` // platform.RecordWrites | RecordUnchanged
	How   string    `json:"how,omitempty"`
	Mode  string    `json:"mode"`
	Audit bool      `json:"audit"` // found by a compare-everything copy (else by the sample)
	// Repaired: a copy has ended well since (the one that found the blocks
	// or a later one, which compares everything): the new VM holds them.
	Repaired bool `json:"repaired"`
	// Missed: blocks that differed although the record did not report them.
	Missed int64 `json:"missed"`
	// Writers: the source is a Windows agent that read its copies from
	// shadow copy sets with the applications' writers. Such writers write
	// into the shadow copy itself, which the record cannot see: the likely
	// cause, said with the miss (internal/source/writerareas.go).
	Writers bool `json:"writers,omitempty"`
	// What the source and its platform are (for learning from it).
	Platform string           `json:"platform,omitempty"`
	Agent    string           `json:"agent,omitempty"`
	Version  string           `json:"version,omitempty"` // of the reader
	Disks    []RecordMissDisk `json:"disks"`
}

// RecordMissDisk is one disk of a RecordMiss.
type RecordMissDisk struct {
	Disk     int     `json:"disk"`
	Size     int64   `json:"size"`
	Missed   int64   `json:"missed"`
	MissedAt []int64 `json:"missed_at,omitempty"` // byte offsets, the first ones
	// Areas: how many areas the record reported written (-1: it said
	// nothing changed); Sampled: blocks outside them that were compared.
	Areas   int   `json:"areas"`
	Sampled int64 `json:"sampled,omitempty"`
	// Zeros: those of Missed that read as zeros on the source.
	Zeros int64 `json:"zeros,omitempty"`
	// Where: for each missed block whose old content the receiver read
	// before the repair (release 143), the 4 KiB pieces that differed and
	// what holds each on the source, in words (transfer.DiskStats.MissedWhere).
	Where []string `json:"where,omitempty"`
}

// recordKind: the kind of source a node is, for the record rule.
func recordKind(n *Node) string {
	if n == nil || n.Machine == nil {
		return ""
	}
	switch {
	case n.Machine.BootImage:
		return "image"
	case n.Machine.Platform == "linux" && platform.OldLinux(n.Machine.Kernel):
		return platform.LinuxOld
	}
	return n.Machine.Platform
}

// memoMech: which record the last good copy left for the next one.
func memoMech(mm *transfer.PassMemo) string {
	if mm == nil {
		return ""
	}
	for _, c := range mm.Changes {
		if c != "" {
			return platform.RecordWrites
		}
	}
	for _, t := range mm.Tokens {
		if t != "" {
			return platform.RecordUnchanged
		}
	}
	return ""
}

// recordTrust is the rule applied to one job now.
type recordTrust struct {
	Kind, Mech, Mode string
	Proven           bool
	From             string // default | settings | job
	Note             string // the platform table's sentence: what it was tested with
}

// recordTrust works it out. m.mu held.
func (m *Manager) recordTrust(j *Job) recordTrust {
	t := m.recordTrustOf(recordKind(m.Nodes[j.SourceNode]), memoMech(j.Memo), j.Params)
	if t.Kind == "nutanix" && t.Proven && nutanixPDMode(j) == "existing" {
		// Tested is hcimig's own protection domain. Snapshots inside a
		// domain somebody else made have not run on a real cluster.
		t.Proven = false
		t.Note = "Tested only with a protection domain that hcimig made. Not yet with snapshots in the protection domain this VM is in already."
		if t.From == "default" {
			t.Mode = RecordChecked
		}
	}
	return t
}

// recordTrustOf: the rule for a kind of source, the record its last copy
// left ("" none yet) and a job's params (nil: no job yet). m.mu held.
func (m *Manager) recordTrustOf(kind, mech string, params map[string]string) recordTrust {
	if mech == "" {
		mech = platform.RecordWrites
	}
	t := recordTrust{Kind: kind, Mech: mech, Proven: platform.RecordProven(kind, mech)}
	if f, ok := platform.GetFeature(kind, mech); ok {
		t.Note = f.Note
	}
	switch {
	case validRecordMode(params["change_record"]):
		t.Mode, t.From = params["change_record"], "job"
	case validRecordMode(m.Options.ChangeRecord[kind]):
		t.Mode, t.From = m.Options.ChangeRecord[kind], "settings"
	default:
		t.Mode, t.From = recordDefault(kind, t.Proven), "default"
	}
	return t
}

// recordDefault: the mode of a kind of source for which none was chosen. A Linux with
// a kernel before 3.10 has the record only where a person wants it, until it has run
// on real systems (platform.Features).
func recordDefault(kind string, proven bool) string {
	switch {
	case proven:
		return RecordTrusted
	case kind == platform.LinuxOld:
		return RecordOff
	}
	return RecordChecked
}

// checkedNow: copies of this job are checked and a compare comes before
// its cutover.
func (t recordTrust) checkedNow() bool {
	return t.Mode == RecordChecked
}

// trustedAdminOnly: only an admin may tell the manager to take a source's
// record of what changed on its word ("trusted": no compare before the
// cutover), per job or in Settings (round 10). Lowering trust (checked,
// off) is open to an operator.
func trustedAdminOnly(a *Account, mode string) error {
	if a != nil && a.Role != RoleAdmin && mode == RecordTrusted {
		return fmt.Errorf("your account %s may not set the change record to trusted: only an admin may", a.Name)
	}
	return nil
}

// setJobRecordMode is the job action change-record. m.mu held.
func (m *Manager) setJobRecordMode(j *Job, mode string) error {
	switch {
	case mode == "default" || mode == "":
		delete(j.Params, "change_record")
	case validRecordMode(mode):
		if j.Params == nil {
			j.Params = map[string]string{}
		}
		j.Params["change_record"] = mode
	default:
		return errors.New("change-record: say off, checked, trusted or default")
	}
	if src := m.Nodes[j.SourceNode]; src != nil {
		m.recordModeSet(src)
	}
	t := m.recordTrust(j)
	j.logStep(trace.Info, "job.option", trace.PhOK, "the source's record of what changed: "+recordModeWords(t), trace.F{"change_record": t.Mode, "from": t.From})
	return nil
}

func recordModeWords(t recordTrust) string {
	switch t.Mode {
	case RecordOff:
		return "not used: every copy compares everything"
	case RecordTrusted:
		return "trusted (only the fixed check blocks test it)"
	}
	return "checked: each copy also compares a random sample outside it, and a compare-everything copy runs before the cutover"
}

// recordSampleMin/Max bound the random sample per disk; recordSampleSecs
// bounds the time it may take at the source's measured reading speed.
const (
	recordSampleMin  = 256
	recordSampleMax  = 8192
	recordSampleSecs = 60
)

// recordSample is how many random blocks per disk a checked copy compares
// outside the record: 0.1 % of the largest disk's blocks, at least 256,
// at most what the source reads in about a minute (a random read is taken
// as four times slower than a sequential one), at most 8192.
func recordSample(j *Job, src *Node) int {
	var biggest int64
	if src != nil && src.Machine != nil {
		for _, d := range src.Machine.WithUSB(j.Disks).Disks {
			if d.Size > biggest && !containsFold(j.EmptyDisks, d.Name) {
				biggest = d.Size
			}
		}
	}
	n := int(biggest / transfer.DefaultBlockSize / 1000)
	if n < recordSampleMin {
		n = recordSampleMin
	}
	if p := fullCopy(j); p != nil && p.Seconds > 0 && p.Compared > 0 {
		rate := float64(p.Compared) / p.Seconds / 4 // bytes per second, random
		if lim := int(rate * recordSampleSecs / transfer.DefaultBlockSize); lim < n {
			n = lim
		}
	}
	if n < recordSampleMin {
		n = recordSampleMin
	}
	if n > recordSampleMax {
		n = recordSampleMax
	}
	return n
}

// fullCopy is the latest good copy that read and compared everything.
func fullCopy(j *Job) *Pass {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.OK && !p.Final && !p.Unchanged && p.NotRead == 0 && p.Compared > 0 {
			return p
		}
	}
	return nil
}

// compareFresh: a compare-everything copy younger than this still counts
// for a cutover.
const compareFresh = 3 * time.Hour

// compareMargin: a compare before a planned cutover is to end this long
// before the planned time.
const compareMargin = 15 * time.Minute

// lastCompare is when the last good compare-everything copy ended, of a job
// whose record is checked.
func lastCompare(j *Job) (time.Time, bool) {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.OK && p.Audit && !p.Unchanged && p.NotRead == 0 {
			return p.Start.Add(time.Duration(p.Seconds * float64(time.Second))), true
		}
	}
	return time.Time{}, false
}

// compareFirst says whether a cutover of j started now has to begin with a
// compare-everything copy, and about how long it takes (0: unknown). m.mu
// held.
func (m *Manager) compareFirst(j *Job) (bool, time.Duration) {
	if j.NoMemo {
		return false, 0 // every copy compares everything already
	}
	if j.RecordLost != nil {
		// The new VM was restarted (from the boot image, as after going
		// back) and knows nothing of its disks, or the source's agent lost
		// its record of what was written: without a compare first the
		// final copy compares everything with the source off (the lab,
		// 2026-12-11: 60 GiB, the compare the manager had queued waited
		// behind another copy and the cutover went ahead of it).
		return true, m.compareNow(j)
	}
	if m.attemptLeftNoRecord(j) || m.lastLeftNoRecord(j) {
		// The same for a cutover that did not happen after its final copy,
		// and after a copy that left no record (norecord.go): the compare
		// runs first, while the source keeps running.
		return true, m.compareNow(j)
	}
	if m.runsAgain(j) && m.keepsRecord(j) {
		// And for a machine that was off at its last copy and was started since:
		// its final copy went over the whole disks with the source off again, for
		// hours on a large one.
		return true, m.compareNow(j)
	}
	t := m.recordTrust(j)
	if !t.checkedNow() {
		return false, 0
	}
	f := forecast(j)
	if f == nil || f.Reads == "all" {
		return false, 0
	}
	if at, ok := lastCompare(j); ok && m.now().Sub(at) < compareFresh {
		return false, 0
	}
	return true, m.compareNow(j)
}

// notTrustedWhy: why a compare of everything comes before j's cutover, for
// the record and the forecast: the record is not proven, or it is and a
// person chose to have it checked all the same. m.mu held.
func (m *Manager) notTrustedWhy(j *Job) string {
	if w := recordLostWords(j); w != "" {
		return w
	}
	if m.attemptLeftNoRecord(j) {
		return attemptNoRecordWords
	}
	if m.lastLeftNoRecord(j) {
		return lastNoRecordWords
	}
	if m.runsAgain(j) {
		return runsAgainWords
	}
	if t := m.recordTrust(j); t.Proven {
		if t.From == "job" {
			return "this source's record of what changed is checked, as chosen for this machine"
		}
		return "this source's record of what changed is checked, as chosen in the settings"
	}
	return "this source's record of what changed is not yet proven on real systems"
}

// compareTime: what a compare-everything copy of j takes, from its latest
// one that read everything; 0 when there is none.
func compareTime(j *Job) time.Duration {
	p := fullCopy(j)
	if p == nil {
		return 0
	}
	took := time.Duration(p.Seconds * float64(time.Second))
	if len(j.DisksToCome) > 0 {
		took += toComeTime(j) // it was without them
	}
	return took
}

// compareStarts works out when the copies ahead of planned cutovers start (a
// compare of everything, or a copy of what was written since the last one:
// catchUpAhead): each to end compareMargin before its planned time, with half
// again its expected time to spare, and the copies of one platform host one
// after the other (the host gives each one its turn; the manager may find it
// can run more at once, so this is the late end). First copies that are not
// through yet are among them, in a line of their own at the host, and as many
// at once as it takes now: nobody starts one at that time, but from then on no
// time without copies holds it (aheadAt). m.mu held.
func (m *Manager) compareStarts() map[string]time.Time {
	if m.cmpStarts != nil && m.now().Sub(m.cmpStartsAt) < 5*time.Second {
		return m.cmpStarts
	}
	m.cmpStarts, m.cmpStartsAt, m.cmpFor = m.compareStartsNow(), m.now(), map[string]time.Time{}
	for id := range m.cmpStarts {
		m.cmpFor[id] = *m.plannedAt(m.Jobs[id])
	}
	return m.cmpStarts
}

func (m *Manager) compareStartsNow() map[string]time.Time {
	type item struct {
		j    *Job
		at   time.Time
		dur  time.Duration
		last *Pass // the copy that this one brings up to date
	}
	type line struct {
		host  string
		first bool
	}
	groups := map[line][]item{}
	var sites *farSites
	far := func(n *Node) *FarSource {
		if sites == nil {
			s := m.farSites()
			sites = &s
		}
		return sites.of(n)
	}
	for _, j := range m.Jobs {
		plan := m.plannedAt(j)
		if plan == nil || j.State == "done" || j.State == "cutover" {
			continue
		}
		last, first := fullCopy(j), lastCopy(j) == nil
		var need bool
		var dur time.Duration
		if first {
			dur = m.firstTime(j, far)
		} else if j.notAhead(*plan) {
			continue
		} else if need, dur = m.compareFirst(j); !need {
			if need, dur = m.catchUpAhead(j); !need {
				continue
			}
			last = lastCopy(j)
			if m.onceInHours(j, *plan, dur) {
				continue
			}
		}
		if dur <= 0 {
			dur = time.Hour
		}
		key := turnKey(m.Nodes[j.SourceNode])
		if key == "" {
			key = "job/" + j.ID
		}
		k := line{key, first}
		groups[k] = append(groups[k], item{j, *plan, dur * 3 / 2, last})
	}
	out := map[string]time.Time{}
	for k, g := range groups {
		places := 1
		if k.first && len(g) > 1 {
			places = m.gateLimit(k.host)
		}
		// From the last one back: of those with one time, the one that was copied last.
		sort.Slice(g, func(a, b int) bool {
			if !g[a].at.Equal(g[b].at) {
				return g[a].at.After(g[b].at)
			}
			if la, lb := startOf(g[a].last), startOf(g[b].last); !la.Equal(lb) {
				return la.After(lb)
			}
			return g[a].j.ID > g[b].j.ID
		})
		var cursor time.Time
		for i, it := range g {
			end := it.at.Add(-compareMargin)
			if i > 0 && cursor.Before(end) {
				end = cursor
			}
			start := end.Add(-it.dur)
			cursor = end.Add(-it.dur / time.Duration(places))
			if t := notAgain(it.last, it.at, it.dur); start.Before(t) {
				start = t
			}
			out[it.j.ID] = start.Truncate(startsEvery)
		}
	}
	return out
}

func startOf(p *Pass) (t time.Time) {
	if p != nil {
		t = p.Start
	}
	return t
}

// onceInHours: the last copy of j ended in the time without copies that lasts now, and what was
// written since it began, which takes dur, is not copied in it as well: that comes after it, or
// with the cutover planned for plan. Unless the cutover would wait for it for longer than
// compareMargin. m.mu held.
func (m *Manager) onceInHours(j *Job, plan time.Time, dur time.Duration) bool {
	now := m.now()
	end, _ := lastCopyEnd(j)
	if c := m.timesAt(j, now); len(c.none) == 0 || end.Before(c.noneFrom) {
		return false
	}
	wait := dur
	if again, _ := m.copiesAgain(j, now); !again.IsZero() && again.Before(plan) {
		wait -= plan.Sub(again)
	}
	return wait <= compareMargin
}

// startsEvery: so round are these starts. They are said (noCopyWait), and what a copy is expected
// to take is a little different at every look.
const startsEvery = 5 * time.Minute

// notAgain: for the turns of other machines of its host, no copy ahead of the cutover planned for
// plan begins before half of the time since the last one has gone by, unless it needs that time
// itself. A machine that had made its copy first was due again at once, and again, back to back
// until the cutover: a wave of 40 from one host made thousands of snapshots in seven hours.
func notAgain(last *Pass, plan time.Time, dur time.Duration) time.Time {
	if last == nil {
		return time.Time{}
	}
	own, half := plan.Add(-compareMargin-dur), last.Start.Add(plan.Sub(last.Start)/2)
	if half.Before(own) {
		return half
	}
	return own
}

// compareTick starts the copies ahead of planned cutovers (compareStarts)
// when their time has come. Called with the plan tick. m.mu held.
func (m *Manager) compareTick() {
	now := m.now()
	var starts map[string]time.Time
	for _, j := range m.Jobs {
		plan := m.plannedAt(j)
		late := j.State == "failed" && j.notThrough() && j.RetryAt != nil // its next try can be an hour away
		if plan == nil || j.State != "synced" && !late || j.busy != "" || j.Paused || j.ThenCutover || j.AuditNext {
			continue
		}
		if starts == nil {
			m.cmpStarts = nil // those of a moment ago may be from before the end of such a copy
			starts = m.compareStarts()
		}
		at, ok := starts[j.ID]
		if ok && late && now.Before(at) && j.RetryAt.After(at) {
			j.nextTryAt(at) // said now: its line named a try that comes after the cutover
		}
		if !ok || now.Before(at) || !now.Before(*plan) {
			continue
		}
		if src := m.Nodes[j.SourceNode]; src == nil || !src.online() {
			continue
		}
		if need, _ := m.compareFirst(j); late || !need {
			m.copyAhead(j, *plan)
			continue
		}
		j.AuditNext = true
		if err := m.startPass(j, false); err != nil {
			j.AuditNext = false
			continue
		}
		dur := m.compareNow(j)
		j.logStep(trace.Info, "cutover.compare-first", trace.PhStart, fmt.Sprintf("the cutover planned for %s needs a compare-everything copy first: "+m.notTrustedWhy(j)+". It runs %s (about %s), %s; the cutover then relies on the record only for the minutes since",
			plan.Format("2006-01-02 15:04 MST"), nowOrInTurn(j), roundMin(dur), m.srcMeanwhile(j)), trace.F{"planned": *plan, "expected_s": int64(dur.Seconds())})
		m.save()
	}
}

// setRecordModes sets the mode per kind (Settings): off, checked, trusted,
// or default (removed). m.mu held.
func (m *Manager) setRecordModes(in map[string]string) error {
	if err := checkRecordModes(in); err != nil {
		return err
	}
	for k, v := range in {
		if v == "default" || v == "" {
			delete(m.Options.ChangeRecord, k)
			continue
		}
		if m.Options.ChangeRecord == nil {
			m.Options.ChangeRecord = map[string]string{}
		}
		m.Options.ChangeRecord[k] = v
	}
	for _, n := range m.Nodes {
		m.recordModeSet(n)
	}
	return nil
}

// checkRecordModes: the change_record setting can be applied as it is.
func checkRecordModes(in map[string]string) error {
	for k, v := range in {
		if !listHas(recordKinds, k) {
			return fmt.Errorf("change_record: unknown kind of source %q (%s)", k, strings.Join(recordKinds, ", "))
		}
		if v != "default" && v != "" && !validRecordMode(v) {
			return fmt.Errorf("change_record %s: say off, checked, trusted or default", k)
		}
	}
	return nil
}

// recordKindView is one kind of source in Settings.
type recordKindView struct {
	Mode    string `json:"mode"`    // in use
	Default string `json:"default"` // what "default" means for it
	Set     bool   `json:"set"`     // chosen in Settings (not the default)
	// Mechs: its record mechanisms and how far each is proven.
	Mechs []recordMechView `json:"mechs"`
}

type recordMechView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Proven bool   `json:"proven"`
	Note   string `json:"note,omitempty"`
}

// recordModesView: per kind, the mode, its default and the proof of each
// mechanism (platform.Features). m.mu held.
func (m *Manager) recordModesView() map[string]recordKindView {
	out := map[string]recordKindView{}
	for _, k := range recordKinds {
		mech := platform.RecordWrites
		if _, has := platform.GetFeature(k, mech); !has {
			// A kind whose only record is "nothing was written" (a
			// machine started from the image): that one decides.
			mech = platform.RecordUnchanged
		}
		v := recordKindView{Default: recordDefault(k, platform.RecordProven(k, mech)), Mechs: []recordMechView{}}
		for _, f := range platform.RecordFeatures() {
			if f.Route == k {
				v.Mechs = append(v.Mechs, recordMechView{ID: f.ID, Name: f.Name, Proven: f.Support == platform.Tested, Note: f.Note})
			}
		}
		v.Mode = v.Default
		if s := m.Options.ChangeRecord[k]; validRecordMode(s) {
			v.Mode, v.Set = s, true
		}
		out[k] = v
	}
	return out
}

// recordMissCount is /api/summary's record_missed: per kind of source, the
// machines whose record was caught wrong and the blocks it missed, so that
// a pattern shows across thousands of machines.
type recordMissCount struct {
	Machines int   `json:"machines"`
	Blocks   int64 `json:"blocks"`
}

// recordMissOpen: the job's record was caught wrong and the copy that
// found it has not ended well yet, so nothing is repaired. Once that copy
// has ended well the blocks are repaired and every later copy compares
// everything by itself: there is nothing left for a person to do, so it is
// a line in the job's record (and the diagnostics), not a standing warning.
func (j *Job) recordMissOpen() bool {
	w := j.RecordWrong
	return w != nil && j.State != "done" && !w.Repaired
}

// recordMisses counts the ones that are not repaired yet, for the jobs the
// account sees (the diagnostics bundle lists them all). m.mu held.
func (m *Manager) recordMisses(a *Account) map[string]recordMissCount {
	out := map[string]recordMissCount{}
	for _, j := range m.Jobs {
		if !j.recordMissOpen() || (a != nil && !m.seesJob(a, j)) {
			continue
		}
		c := out[j.RecordWrong.Kind]
		c.Machines++
		c.Blocks += j.RecordWrong.Missed
		out[j.RecordWrong.Kind] = c
	}
	return out
}

// planCompares is what a wave's "plan the cutover for all" says about the
// compares before the cutover: how many, from when, and the machines whose
// compare cannot end in time (it would have had to start already).
type planCompareView struct {
	Count int        `json:"count"`
	From  *time.Time `json:"from,omitempty"`
	Late  []string   `json:"late"`
	// Unknown: machines with no copy that read everything, so the time a
	// compare takes is a guess (an hour).
	Unknown []string `json:"unknown"`
}

func (m *Manager) planCompares(ids []string) planCompareView {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.planComparesLocked(ids)
}

func (m *Manager) planComparesLocked(ids []string) planCompareView {
	m.cmpStarts = nil
	starts := m.compareStarts()
	v := planCompareView{Late: []string{}, Unknown: []string{}}
	now := m.now()
	for _, id := range ids {
		at, ok := starts[id]
		if !ok {
			continue
		}
		if j := m.Jobs[id]; j != nil {
			if need, _ := m.compareFirst(j); !need {
				continue // only what was written since its last copy is copied ahead
			}
		}
		v.Count++
		if v.From == nil || at.Before(*v.From) {
			a := at
			v.From = &a
		}
		if at.Before(now) {
			v.Late = append(v.Late, id)
		}
		if j := m.Jobs[id]; j != nil && compareTime(j) == 0 {
			v.Unknown = append(v.Unknown, id)
		}
	}
	return v
}

// orWord: s, or else w.
func orWord(s, w string) string {
	if s != "" {
		return s
	}
	return w
}

func roundMin(d time.Duration) string {
	if d <= 0 {
		return "an unknown time: no copy so far read everything"
	}
	if d < time.Minute {
		return "under a minute"
	}
	if n := int(d.Round(time.Minute).Minutes()); n < 120 {
		return fmt.Sprintf("%d min", n)
	} else if n%60 == 0 {
		return fmt.Sprintf("%d h", n/60)
	} else {
		return fmt.Sprintf("%d h %d min", n/60, n%60)
	}
}

// recordMissed handles a copy whose record was caught wrong: what was found
// is kept and said loudly. NoMemo (every later copy compares everything)
// is set too. m.mu held.
func (m *Manager) recordMissed(j *Job, p *Pass, res *transfer.SendResult, audit, ended bool) {
	var total, zeros int64
	src := m.Nodes[j.SourceNode]
	t := m.recordTrust(j)
	rm := &RecordMiss{At: time.Now().UTC(), Pass: j.PassNo, Kind: t.Kind, Mech: t.Mech, Mode: t.Mode, Audit: audit}
	if s := m.shortCutover(src, nil); s != nil {
		rm.How = s.How
	}
	if src != nil {
		rm.Version = src.Version
		if src.Machine != nil {
			rm.Platform, rm.Agent = strings.TrimSpace(src.Machine.Platform+" "+src.Machine.OS), src.Machine.AgentInfo
		}
		if c := m.Conns[src.Conn]; c != nil {
			if c.Check != nil && c.Check.Version != "" {
				rm.Platform += " (" + strings.TrimSpace(c.Check.Product+" "+c.Check.Version) + ")"
			}
		}
	}
	for _, d := range res.Disks {
		if d.RecordMissed == 0 {
			continue
		}
		total, zeros = total+d.RecordMissed, zeros+d.MissedZeros
		rd := RecordMissDisk{Disk: d.Disk, Size: d.Size, Missed: d.RecordMissed, MissedAt: d.MissedAt, Areas: d.RecordAreas, Sampled: d.Sampled, Zeros: d.MissedZeros}
		for i, w := range d.MissedWhere {
			if i == 16 {
				break
			}
			rd.Where = append(rd.Where, clipWords(w, 1200))
		}
		rm.Disks = append(rm.Disks, rd)
	}
	if total == 0 {
		return
	}
	rm.Missed = total
	rm.Writers = usedWriterSets(j)
	p.RecordMissed = total
	j.RecordWrong, j.NoMemo = rm, true
	how := rm.How
	if how == "" {
		how = rm.Kind
	}
	by := "a sampled block"
	if audit {
		by = "the compare-everything copy"
	}
	if zeros > 0 {
		by += fmt.Sprintf("; %d of them read as zeros on the source", zeros)
	}
	j.logStep(trace.Error, "source.record-missed", trace.PhFail, fmt.Sprintf("the change record of %s missed %d block(s) (found by %s): %s; short cutovers are off for this machine, every later copy compares everything%s%s",
		how, total, by, missRepaired(ended), missWhereWords(rm), writersMissWords(rm)), trace.F{"kind": rm.Kind, "mech": rm.Mech, "missed": total, "audit": audit, "disks": len(rm.Disks), "writer_sets": rm.Writers, "zeros": zeros})
}

// missRepaired: whether the new VM has the missed blocks by now: only once
// the copy that found them, or a later one, has ended well.
func missRepaired(yes bool) string {
	if yes {
		return "repaired"
	}
	return "not repaired yet, the next copy sends them"
}

// missWhereWords: where exactly the missed blocks differed, as the copy found
// it (the 4 KiB pieces and what holds them on the source); "" when no disk
// says (a receiver or a source older than release 143).
func missWhereWords(rm *RecordMiss) string {
	var parts []string
	for _, d := range rm.Disks {
		for _, w := range d.Where {
			parts = append(parts, fmt.Sprintf("disk %d %s", d.Disk, w))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return ". Where exactly: " + strings.Join(parts, "; ")
}

// usedWriterSets: a copy of j was read from a shadow copy set with the
// applications' writers (a Windows agent).
func usedWriterSets(j *Job) bool {
	if j.Shadow != nil && j.Shadow.Mode == "writers" {
		return true
	}
	for _, p := range j.Passes {
		if p.Shadow == "writers" {
			return true
		}
	}
	return false
}

// writersMissWords: the likely reason of a miss on a machine read from
// writer sets ("" otherwise). The record is not blamed blindly: what the
// writers write into the shadow copy never reaches the disk, so no record
// of the disk's writes can name it.
func writersMissWords(rm *RecordMiss) string {
	if rm == nil || !rm.Writers {
		return ""
	}
	return ". The likely reason: this machine is read from shadow copy sets with the applications' writers, and a shadow copy with application writers changes blocks hcimig's change record cannot see (a database finishing its own recovery inside the shadow copy). The files hcimig knows to be rewritten so (NTFS metadata, the databases of Active Directory, DFS Replication, Certificate Services and the DHCP server) are read at every copy; the record of the copy names the files of the blocks that were missed"
}

// verifySplit says of a verify's repaired differences which were in what
// the source's record reported as written since the last copy (expected:
// the machine kept running) and which it had not reported (written after
// this copy began, or missed by the record: source.record-missed says
// which). "" when the record was not asked or nothing differed. What
// was repaired on a disk the source keeps no record for (a RAID-5 volume
// of Windows read as a plain disk, a disk whose record was lost) is said
// apart: there was nothing to judge it by, and "all of it" was said of
// such a disk too (the lab, 2026-12-07).
func verifySplit(res *transfer.SendResult, f trace.F) string {
	var inRec, notRec, noRec, zeros int64
	asked, nNo := false, 0
	for _, d := range res.Disks {
		if d.Blocks == 0 {
			continue
		}
		if !d.Audited {
			if d.SentBlocks > 0 {
				noRec += d.SentBlocks * ((d.Size + d.Blocks - 1) / d.Blocks)
				nNo++
			}
			continue
		}
		asked = true
		bs := (d.Size + d.Blocks - 1) / d.Blocks
		in := d.SentBlocks - d.RecordMissed
		if in < 0 {
			in = 0
		}
		inRec += in * bs
		notRec += d.RecordMissed * bs
		zeros += d.UnnamedZeros
	}
	if !asked || inRec+notRec == 0 {
		return ""
	}
	f["repaired_in_record"], f["repaired_not_in_record"] = inRec, notRec
	apart := ""
	if noRec > 0 {
		f["repaired_no_record"] = noRec
		apart = fmt.Sprintf("; %s more on %d disk(s) the source keeps no record of writes for: nothing to judge those by", transfer.Human(noRec), nNo)
	}
	if zeros > 0 {
		apart += fmt.Sprintf("; besides, the record had left out %d block(s) that read as zeros on the source", zeros)
	}
	if notRec == 0 {
		if apart != "" {
			return fmt.Sprintf(" (%s in what the source's record reported as written since the last copy: expected while the machine runs, nothing was missed%s)", transfer.Human(inRec), apart)
		}
		return " (all of it in what the source's record reported as written since the last copy: expected while the machine runs, nothing was missed)"
	}
	return fmt.Sprintf(" (%s in what the source's record reported as written since the last copy, expected while the machine runs; %s the record had not reported: written after this copy began, or missed by the record%s)",
		transfer.Human(inRec), transfer.Human(notRec), apart)
}
