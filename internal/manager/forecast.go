package manager

import "time"

// CutoverForecast says, before a cutover is started, what its final copy
// will have to read and how long the cutover is expected to take. It is
// worked out from what the last copy left behind (Job.Memo) and from the
// times of the copies so far, so that nobody learns in the maintenance
// window that this machine's cutover runs for an hour.
type CutoverForecast struct {
	// Reads: what the final copy reads on the source.
	//   "written"   the source's platform names what was written since the
	//               last copy; only that is read (VMware change tracking).
	//   "unchanged" nothing is read again as long as the source was not
	//               written to since the last copy (a powered-off VM, a
	//               machine started from the hcimig image); a source that
	//               was written to is read and compared in full.
	//   "all"       every disk is read and compared in full.
	Reads string `json:"reads"`
	// Seconds: the expected time from Cut over to the new VM being on its
	// own disk; 0 when no copy so far allows an estimate.
	Seconds float64 `json:"seconds,omitempty"`
	// OverTarget: the estimate is above CutoverTarget.
	OverTarget bool `json:"over_target,omitempty"`
	// Why, How: what the source's change tracking says (ShortCutover).
	Why string `json:"why,omitempty"`
	How string `json:"how,omitempty"`
	// LastCopyAt, LastCopyAgeS: when the last good copy ended and how long
	// ago that is. What the source wrote since is what the final copy (or
	// the catch-up copy before it) has to bring over.
	LastCopyAt   *time.Time `json:"last_copy_at,omitempty"`
	LastCopyAgeS int64      `json:"last_copy_age_s,omitempty"`
	// Record: how far the source's record of what changed is trusted
	// (trust.go): off | checked | trusted, and whether it is proven on real
	// systems.
	Record       string `json:"record,omitempty"`
	RecordProven bool   `json:"record_proven,omitempty"`
	// CompareFirst: a cutover started now begins with a compare-everything
	// copy while the source keeps running (record checked, not proven),
	// taking about CompareSeconds (0: unknown); Seconds is then the cutover
	// itself, after it. CompareAt: for a planned cutover, when that copy is
	// to start.
	CompareFirst   bool       `json:"compare_first,omitempty"`
	CompareSeconds float64    `json:"compare_seconds,omitempty"`
	CompareAt      *time.Time `json:"compare_at,omitempty"`
}

// cutoverOverhead is what a cutover takes besides its final copy: adapting
// the guest to the new hardware and switching the new VM to its own disk.
// Lab, HCI 6.12: 10 to 40 s of adaptation and 17 s for the switch.
const cutoverOverhead = 60 * time.Second

// forecast works out the CutoverForecast of a job; nil while there is
// nothing to say (no finished copy, or the job is past its cutover).
func forecast(j *Job) *CutoverForecast {
	if j.State != "synced" && j.State != "ready" && j.State != "failed" {
		return nil
	}
	var last *Pass
	copies := 0
	for i := range j.Passes {
		if p := &j.Passes[i]; p.OK && !p.Final {
			last = p
			copies++
		}
	}
	if last == nil {
		return nil
	}
	f := &CutoverForecast{Reads: "all"}
	if m := j.Memo; m != nil && !j.NoMemo && len(m.Tokens) > 0 {
		f.Reads = "written"
		for i, tok := range m.Tokens {
			switch {
			case i < len(m.Changes) && m.Changes[i] != "":
			case tok != "":
				if f.Reads == "written" {
					f.Reads = "unchanged"
				}
			default:
				f.Reads = "all"
			}
		}
	}
	if j.trackingDead() && f.Reads == "written" {
		f.Reads = "all" // the platform will not say what was written
		f.Seconds = compareTime(j).Seconds()
	}
	// The time of the final copy is taken from a copy of the same kind:
	// a short one for a source that is not read again, a repeat copy (not
	// the first, which also sent everything) for one that is.
	// A short final copy takes as long as the last short copy, also when a
	// compare of everything ran after it (the compare before a cutover).
	short := last.Unchanged || last.NotRead > 0
	switch {
	case f.Reads == "all" && copies >= 2 && !short:
		f.Seconds = last.Seconds
	case f.Reads != "all":
		f.Seconds = lastShortSeconds(j)
	}
	setOverhead(f)
	if at, ok := lastCopyEnd(j); ok {
		f.LastCopyAt = &at
		if age := time.Since(at); age > 0 {
			f.LastCopyAgeS = int64(age.Seconds())
		}
	}
	return f
}

// lastShortSeconds: how long the last good copy that read only what was
// written (or nothing, the source unchanged) took; 0: none did.
func lastShortSeconds(j *Job) float64 {
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if p := &j.Passes[i]; p.OK && !p.Final && (p.Unchanged || p.NotRead > 0) {
			return p.Seconds
		}
	}
	return 0
}

// setOverhead adds what a cutover takes besides its final copy to an
// estimate of that copy (Seconds 0: no estimate).
func setOverhead(f *CutoverForecast) {
	if f.Seconds > 0 {
		f.Seconds += cutoverOverhead.Seconds()
		f.OverTarget = f.Seconds > CutoverTarget.Seconds()
	}
}

// catchUpAfter: a cutover of a source that names what it wrote starts with
// a catch-up copy when the last copy is older than this.
const catchUpAfter = 10 * time.Minute

// catchUpFirst says whether a cutover asked for now should begin with an
// ordinary copy, and how old the last copy is. The final pass runs with
// the source paused or shut down, so what it has to bring over is outage.
// A source whose platform names what was written since the last copy can
// be brought up to date first while it keeps running; the final pass then
// has only what was written during that catch-up. That keeps the outage
// short however long ago the last scheduled copy ran.
//
// Not for other sources: one that was not written to is already short,
// and one that cannot say what changed would only be read and compared in
// full twice. Switched off for a job with the parameter catch_up=off.
func (m *Manager) catchUpFirst(j *Job) (time.Duration, bool) {
	if j.Params["catch_up"] == "off" {
		return 0, false
	}
	f := forecast(j)
	if f == nil || f.Reads != "written" {
		return 0, false
	}
	var last *Pass
	for i := range j.Passes {
		if p := &j.Passes[i]; p.OK && !p.Final {
			last = p
		}
	}
	if last == nil {
		return 0, false
	}
	age := time.Since(last.Start.Add(time.Duration(last.Seconds * float64(time.Second))))
	return age, age > catchUpAfter || attemptSince(j)
}

// attemptSince: a cutover was tried after the last good ordinary copy and
// did not happen (it failed or was stopped). Its final copy, and the
// adaptation if it got that far, changed the new VM's disks, so the next
// copy cannot go by the source's record alone and compares everything.
// Seen on the lab, 2026-12-06: a cutover with "shut the source down first"
// was tried again two minutes after one that had failed at the platform,
// and its final copy compared the whole 60 GiB with the source off: 13
// minutes down instead of one. With this the compare is done by a copy
// before the source is shut down. m.mu held.
func attemptSince(j *Job) bool {
	seen := false
	for i := range j.Passes {
		switch p := &j.Passes[i]; {
		case p.OK && !p.Final:
			seen = false
		case p.Final:
			seen = true
		}
	}
	return seen
}

// attemptNoRecordWords: why the new VM has no record after a cutover that
// did not happen (attemptLeftNoRecord).
const attemptNoRecordWords = "a cutover tried since the last good copy wrote to the new VM's disks (its final copy, and the adaptation if it got that far) and left no record of what is on them"

// attemptLeftNoRecord: a cutover tried since the last good copy got through
// its final copy, which leaves the new VM no record of its disks (a final
// copy leaves none: the adaptation changes them; FinalLeftNoRecord says
// that there was one before it), so the next copy compares
// everything, also for a source whose tracking names what was written. The
// lab, release 144: a group's final copy (adapted) was given up, and a
// single cutover three seconds later went straight to the final copy: it
// compared 24 GiB with the Linux source's writes paused for 1 min 46 s,
// because the catch-up copy is only for a forecast that reads "written".
// Not for a source that keeps no record at all (every copy compares
// everything there, and a compare first would only read it twice). m.mu
// held.
func (m *Manager) attemptLeftNoRecord(j *Job) bool {
	if !j.FinalLeftNoRecord || j.Memo != nil || j.NoMemo || !attemptSince(j) || !hadGoodCopy(j) {
		return false
	}
	if m.recordTrust(j).Mode == RecordOff {
		return false
	}
	s := m.shortCutover(m.Nodes[j.SourceNode], nil)
	return s != nil && s.Short
}
