package manager

// The migration report's page since 2026-12-10: a hand-over sheet. First
// the verdict, then what needs a person, then the proof.
//
// Every statement has one of four states, and says what it rests on:
//
//	ok    "Checked"            hcimig looked, and it was so
//	warn  "Done, not checked"  ordered, nothing looked afterwards
//	bad   "Needs a look"       a check found a problem
//	none  "Not checked"        hcimig cannot tell
//
// Nothing is "Checked" without a record that says so: a machine without the
// check after the cutover (Job.Check, aftercheck.go) has those lines as "not
// checked", and a line that rests on the stored steps says "not known" when
// they are no longer kept. The machine's result (reportResult) is made from
// the same lines everywhere: the page, the list of a wave and the CSV.

import (
	"fmt"
	"html/template"
	"math"
	"sort"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	rsOK   = "ok"
	rsWarn = "warn"
	rsBad  = "bad"
	rsNone = "none"
	rsSeen = "seen" // it needed a look; a person looked and says that it is in order (checkword.go)

	// The results of a machine that is cut over (the CSV's "result"); one
	// that is not has its state there, as before.
	resChecked = "checked"
	resPending = "not-checked-yet"
	resLook    = "needs-a-look"
	resOff     = "left-off"  // the new VM was left off with its source: nothing to check, nothing to do
	resBack    = "went-back" // a person took the machine back to its source after the cutover
)

// reportRow is one statement of "What was checked".
type reportRow struct {
	Key string // which statement (copy, source, adapt, addr, started, ...)
	K   string // ok | warn | bad | none | seen
	Q   string // the statement
	Ev  string // what it rests on
	// Mark: of a statement a person settled (seen); Said: the same in words, where
	// Ev does not say it.
	Mark *PointMark
	Said string
	// At: when it was found, of something that can happen long after the cutover (the
	// source runs again): a person's word from before does not cover it.
	At time.Time
}

type reportRowGroup struct {
	Title string
	Rows  []reportRow
}

// reportCtx: the words and the zone a page is written in.
type reportCtx struct {
	w map[string]string
	z *time.Location
	// rec: the words go into the record (the check's row of the verdict,
	// verdict.go), not onto a page that names its zone once: each time
	// says "UTC", so that every view shows it in its own zone (LocalTimes).
	// The lab, release 146: one moment on one report page as "17:04:45"
	// and, quoted from that row, "10:04:45" with no zone.
	rec bool
}

func (c reportCtx) f(key string, a ...interface{}) string {
	return plainCount(fmt.Sprintf(c.w[key], a...))
}
func (c reportCtx) clock(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	if c.rec {
		return t.UTC().Format("15:04:05") + " UTC"
	}
	return t.In(c.z).Format("15:04:05")
}
func (c reportCtx) short(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	if c.rec {
		return t.UTC().Format("2006-01-02 15:04") + " UTC"
	}
	t = t.In(c.z)
	return c.day(t) + t.Format(" 15:04")
}

// fromRecord: a line of the record, as the manager wrote it (English).
func (c reportCtx) fromRecord(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	return c.w["p.fromrec"] + sentenceStart(LocalTimes(msg, c.z, time.Now()))
}

// sentenceStart: the line with a capital first letter, except where it
// begins with a name that is written small: the program's own, or one that
// has a dot, a digit or the like in it (automation.example.internal, web-01).
func sentenceStart(msg string) string {
	first := msg
	if i := strings.IndexByte(msg, ' '); i >= 0 {
		first = msg[:i]
	}
	if msg == "" || msg[0] < 'a' || msg[0] > 'z' || strings.HasPrefix(msg, "hcimig") || strings.ContainsAny(strings.TrimRight(first, ".,:;"), "./_:0123456789") {
		return msg
	}
	return strings.ToUpper(msg[:1]) + msg[1:]
}

func (r *reportMachine) lastFact(step string) *reportFact {
	for i := len(r.Trail) - 1; i >= 0; i-- {
		if r.Trail[i].Step == step {
			return &r.Trail[i]
		}
	}
	return nil
}

func (r *reportMachine) step(name string) *reportStep {
	for i := len(r.Steps) - 1; i >= 0; i-- {
		if r.Steps[i].Step == name && r.Steps[i].Result == "ok" {
			return &r.Steps[i]
		}
	}
	return nil
}

func (r *reportMachine) after() string {
	if r.SourceAfter != "" {
		return r.SourceAfter
	}
	if r.Shutdown {
		return "shutdown" // a machine archived before SourceAfter existed
	}
	return "keep"
}

// stepName: a step of the cutover in the report's words ("": none). What was
// done to the source in the end is said as it was: "Source shut down" stood
// there for one that ran on without its network (the lab, 25 December 2026).
func (r *reportMachine) stepName(w map[string]string, step string) string {
	if step == "power.source-wasoff" && !r.wasOff() {
		step = "power.source-off"
	}
	switch net := r.after() == "disconnect"; {
	case net && strings.HasPrefix(step, "power.source-on"): // it never stopped
		step = strings.Replace(step, "source-on", "source-on.net", 1)
	case step != "power.source-off":
	case net:
		step += ".net"
	case r.SrcCut != nil:
		step += ".cut"
	}
	return w["s."+step]
}

// cutWords: that the power of the source was cut, when and why ("": it was not).
func (c reportCtx) cutWords(r *reportMachine) string {
	if r.SrcCut == nil {
		return ""
	}
	after := float64(r.SrcCut.After)
	if after >= 60 {
		after = math.Round(after/60) * 60
	}
	switch r.SrcCut.Why {
	case platform.CutUnasked:
		return c.w["p.cut.unasked"]
	case platform.CutOrdered:
		return c.f("p.cut.ordered", c.dur(after))
	}
	return c.f("p.cut.late", c.dur(after))
}

// copyAfterPowerCut: the final copy read disks whose system had lost its power.
func (r *reportMachine) copyAfterPowerCut() bool {
	return r.SrcCut != nil && r.offFirst() == "off"
}

// wasOff: the source was off before its cutover, and that was not hcimig's doing. A
// final copy that is tried again finds a source off, too, that hcimig switched off for
// the try before. Its reader need not know why (it was started again since): the job
// does.
func (r *reportMachine) wasOff() bool {
	return (r.FinalOff || r.step("power.source-wasoff") != nil) && (r.Handoff == nil || r.Handoff.Source.BeforeFinal != "off")
}

// sourceWas: what became of the source at the cutover, behind "it was".
func (c reportCtx) sourceWas(r *reportMachine) string {
	switch {
	case r.SrcCut != nil:
		return c.w["was.shutdown"]
	case r.wasOff():
		return c.w["was.off"]
	}
	return c.w["after."+r.after()]
}

// offFirst: the source was shut down ("off") or taken off the network
// ("net-off") before its final copy; "" = it was not, or nothing says so.
func (r *reportMachine) offFirst() string {
	if h := r.Handoff; h != nil && h.Source.BeforeFinal != "" {
		return h.Source.BeforeFinal
	}
	if s := r.step("power.source-off"); s != nil && strings.Contains(s.Msg, offFirstMark) {
		if r.after() == "disconnect" {
			return "net-off"
		}
		return "off"
	}
	if r.FinalOff || r.step("power.source-wasoff") != nil {
		return "off" // off already for the final copy
	}
	return ""
}

// ranOutsideWords: when the source ran after the final copy, started
// outside hcimig ("" when the record does not say so).
func (c reportCtx) ranOutsideWords(r *reportMachine) string {
	s := r.RanOutside
	if s == nil {
		return ""
	}
	says, when := "p.src.ranoutside", c.f("p.src.ranoutside.seen", c.clock(s.Seen))
	if r.RanOffAfter {
		says = "p.src.ranoutside.after"
	}
	if s.Since != nil {
		when = c.f("p.src.ranoutside.since", c.clock(*s.Since))
	}
	return c.f(says, when)
}

// unlookedAfterHold: the cutover was held by its before-start hook after
// the line that took the source as off, and no look at the source is on
// record after that hold (srcLookedAtRelease writes one at the release).
// The lab, release 145: the report said the source did not change after
// the final copy on the strength of the line written before the hold.
func (r *reportMachine) unlookedAfterHold() bool {
	var held time.Time
	for i := range r.Trail {
		if f := &r.Trail[i]; f.Step == "hook.before-start" && f.Ph == trace.PhFail && f.At.After(held) {
			held = f.At
		}
	}
	if held.IsZero() {
		return false
	}
	for _, s := range r.Steps {
		if (s.Step == "power.source-wasoff" || s.Step == "power.source-off" && strings.Contains(s.Msg, offFirstMark)) && s.Result == "ok" && !s.At.Before(held) {
			return false
		}
	}
	return true
}

// again: the words for a source that ranAgain found, also of one that was only off its
// network, and so ran on all the time.
func (r *reportMachine) again(key string) string {
	if r.after() == "disconnect" {
		return key + ".net"
	}
	return key
}

// ranAgain: the source, shut down or taken off the network before the
// final copy, was put back (started, its cards connected) after that copy
// and before the new VM was started from it: what it did since is not on
// the new VM. Zero when the record does not say so. The lab, 2026-12-11
// (release 140): a domain controller started again 2 s after its cutover
// was held, then cut over from the old copy; the page said "the source
// stayed on during the final copy" and "the record does not say" it was
// shut down. Since G7 such a release makes a new final copy or is refused;
// the page still reads a record written before.
func (r *reportMachine) ranAgain() time.Time {
	if !r.Done && (r.Back == nil || r.BackCutAt.IsZero()) {
		return time.Time{}
	}
	var started time.Time
	for _, n := range []string{"boot.switch-to-disk", "power.dest-on"} {
		if s := r.step(n); s != nil && (started.IsZero() || s.At.Before(started)) {
			started = s.At
		}
	}
	for i := range r.Trail {
		f := &r.Trail[i]
		if f.Step != "power.source-on" || f.Ph == trace.PhFail {
			continue // the facts are those of the final copy and after it (trailFacts)
		}
		if !started.IsZero() && !f.At.Before(started) {
			continue // going back after the cutover is another matter (WentBack)
		}
		if started.IsZero() && strings.HasPrefix(f.Msg, "going back") {
			continue
		}
		return f.At
	}
	return time.Time{}
}

// holdNeed: the word for what a cutover that waits needs a person for.
func (r *reportMachine) holdNeed() string {
	switch {
	case r.HoldLate:
		return "p.need.hold.source.late"
	case r.HoldTaken:
		return "p.need.hold.taken"
	}
	return "p.need.hold." + r.Hold
}

// copiesMade: how many copies were made. A start from the last copy stands among
// them (reportCopy.FromCopy) and is none.
func (r *reportMachine) copiesMade() int {
	n := 0
	for i := range r.Copies {
		if !r.Copies[i].FromCopy {
			n++
		}
	}
	return n
}

func (r *reportMachine) finalCopy() *reportCopy {
	for i := len(r.Copies) - 1; i >= 0; i-- {
		if r.Copies[i].Final && !r.Copies[i].FromCopy && r.Copies[i].Result == "ok" {
			return &r.Copies[i]
		}
	}
	return nil
}

func factState(f *reportFact) string {
	switch {
	case f.Ph == "fail" || f.Warn:
		return rsBad
	case f.Ph == "skip":
		return rsNone
	}
	return rsOK
}

// checks: the statements of one machine under the three questions. A
// machine whose final copy has not ended well has none yet.
func (c reportCtx) checks(r *reportMachine) []reportRowGroup {
	if !r.Done && !r.FinalOK {
		return nil
	}
	w := c.w
	row := func(key, k, ev string) reportRow { return reportRow{Key: key, K: k, Q: w["p.q."+key], Ev: ev} }
	var cp, safe, up []reportRow

	// 1. Is the copy complete?
	if r.FromCopy != nil {
		k, ev := c.fromCopyWords(r.FromCopy)
		cp = append(cp, row("fromcopy", k, ev))
	}
	switch fc := r.finalCopy(); {
	case r.Unreadable != nil:
		ev := c.f("p.copy.unread", unreadableAmount(r.Unreadable.Bytes))
		if r.Unreadable.Accepted {
			ev += " " + w["p.copy.unread.ok"]
		}
		cp = append(cp, row("copy", rsBad, ev))
	case r.FromCopy != nil: // said above
	case fc == nil:
		cp = append(cp, row("copy", rsNone, w["p.copy.norec"]))
	default:
		k, ev := rsOK, c.f("p.copy.all", transfer.Human(fc.Compared))
		if fc.Free > 0 {
			ev += " " + c.f("p.copy.free", transfer.Human(fc.Free))
		}
		wr := transfer.Human(fc.Written)
		if fc.Named > 0 && fc.Named != fc.Written {
			// What the record named and what was read for it.
			wr = c.f("p.copy.named", transfer.Human(fc.Named), transfer.Human(fc.Written))
		}
		switch {
		case fc.NotRead > 0 && fc.Checked > 0:
			ev = c.f("p.copy.written", wr, transfer.Human(fc.NotRead)) + " " + c.f("p.copy.sample", transfer.Human(fc.Checked))
		case fc.NotRead > 0:
			ev = c.f("p.copy.written", wr, transfer.Human(fc.NotRead))
			if r.ReadAll.IsZero() {
				// It rests on the source's record of what was written, and
				// nothing compared the rest after the first copy.
				k, ev = rsWarn, ev+" "+w["p.copy.onrecord"]
			} else if r.Verified.IsZero() {
				ev += " " + c.f("p.copy.readall", c.short(r.ReadAll))
			}
		case fc.Note == "unchanged":
			ev = w["p.copy.unchanged"]
		}
		if r.ListWrong {
			// Cured, and nothing to do: said beside the copy it is about,
			// not among the things left to do.
			ev += " " + w["p.copy.list"]
		}
		if !r.Verified.IsZero() {
			ev += " " + c.f("p.copy.verify", c.short(r.Verified), transfer.Human(r.VerifyCompared), w["verifycompared"], w["verifyrepaired"], transfer.Human(r.VerifyRepaired))
		}
		cp = append(cp, row("copy", k, ev))
	}
	if h := r.Handoff; h != nil {
		if len(h.LeftOut) > 0 && len(cp) > 0 && cp[len(cp)-1].Key == "copy" {
			cp[len(cp)-1].Q = w["p.q.copy.part"]
		}
		if l := disksAdded(h.LeftOut); len(l) > 0 {
			k := rsBad
			if r.Check != nil && r.Check.row(rowAdded) == nil {
				k = rsWarn // cut over before the check looked at this: its result stays
			}
			cp = append(cp, row(rowAdded, k, c.f("p.copy.added", disksSaid(l))))
		}
	}
	off := r.offFirst()
	ran := r.ranAgain()
	switch {
	case r.FromCopy != nil && r.Back == nil:
		if sr := c.fromCopySource(r); r.Done {
			cp = append(cp, sr)
		}
	case !ran.IsZero() && (r.Back == nil || r.BackCutAt.IsZero()):
		cp = append(cp, foundAt(row("source", rsBad, c.f(r.again("p.src.ranagain"), c.clock(ran))), ran))
	case r.RanOutside != nil && r.Done:
		cp = append(cp, foundAt(row("source", rsBad, c.ranOutsideWords(r)), r.RanOutside.Seen))
	case r.Back != nil && !r.BackCutAt.IsZero():
		// It was cut over and taken back: what the cutover did to the
		// source, then what going back did (lab, 2026-12-10: "the cutover
		// has not come to the source yet" for a source whose cards it had
		// disabled). A source that ran after the final copy is still said
		// (the lab, release 145: the row hid it).
		k := rsWarn
		if r.Back.ByHand {
			k = rsBad
		}
		ev := c.f("p.src.back", c.sourceWas(r)) + " " + c.fromRecord(r.Back.Source)
		switch {
		case !ran.IsZero():
			k, ev = rsBad, c.f(r.again("p.src.ranagain"), c.clock(ran))+" "+ev
		case r.RanOutside != nil:
			k, ev = rsBad, c.ranOutsideWords(r)+" "+ev
		}
		cp = append(cp, row("source", k, ev))
	case (off == "off" || off == "net-off") && r.unlookedAfterHold():
		ev := w["p.src.offheld"]
		if r.copyAfterPowerCut() {
			ev += " " + c.cutWords(r) + " " + w["p.cut.disks"]
		}
		cp = append(cp, row("source", rsWarn, ev))
	case r.wasOff():
		cp = append(cp, row("source", rsOK, w["p.src.wasoff"]))
	case r.copyAfterPowerCut():
		cp = append(cp, row("source", rsWarn, w["p.src.told"]+" "+c.cutWords(r)+" "+w["p.cut.disks"]))
	case off == "off":
		cp = append(cp, row("source", rsOK, w["p.src.off"]))
	case off == "net-off":
		cp = append(cp, row("source", rsWarn, w["p.src.netoff"]))
	case r.SrcIdle == "boot":
		cp = append(cp, row("source", rsOK, w["p.src.boot"]))
	case r.SrcIdle == "file":
		cp = append(cp, row("source", rsNone, c.f("p.src.file", c.short(r.FinalStart))))
	case !r.Done:
		cp = append(cp, row("source", rsNone, w["p.src.notyet"]))
	case r.Unsure != nil && r.Unsure.Off == nil && !r.Unsure.later():
		k, t := rsWarn, "p.src.unsure"
		if r.Unsure.On {
			k, t = rsBad, "p.src.unsure.on"
		}
		cp = append(cp, foundAt(row("source", k, c.f(t, w["after."+r.after()], c.short(r.Unsure.At))), r.Unsure.At))
	case r.after() == "keep":
		since := r.FinalStart
		if r.RanOn != nil && !r.RanOn.From.IsZero() {
			since = r.RanOn.From // the end of the final copy's hold on it, measured
		}
		cp = append(cp, row("source", rsNone, c.f("p.src.keep", c.short(since))))
	case r.Done && !r.TrailRead:
		cp = append(cp, row("source", rsNone, c.f("p.src.notknown", c.sourceWas(r))))
	default:
		ev, k := c.f("p.src.after", c.sourceWas(r)), rsWarn
		switch ro := r.RanOn; {
		case ro != nil && ro.Kept:
			// The pause was kept until it was off (pausehold.go).
			said := "p.src.kept"
			if ro.Net {
				said = "p.src.netshut"
			}
			k, ev = rsOK, c.f(said, c.clock(ro.From), orText(w["was."+ro.How], w["after."+ro.How]), c.clock(ro.To))
		case ro != nil && !ro.To.IsZero():
			// It ran on, measured (moments.go): with a database on it, a
			// loss of confirmed work, not a line to tick.
			ev = c.f("p.src.ranon", c.dur(ro.Seconds), c.clock(ro.From), c.clock(notBefore(ro.To)), orText(w["was."+ro.How], w["after."+ro.How]))
			if ro.Said {
				ev = c.f("p.src.ranon.said", c.dur(ro.Seconds), c.clock(ro.From), c.clock(ro.To))
			}
			if ro.DB != "" {
				k, ev = rsBad, ev+" "+c.f("p.src.ranon.db", ro.DB)
				if a := w["p.src.ranon.adv."+ro.Advice]; ro.Advice != "" && a != "" {
					ev += " " + a
				}
			}
		case r.Freeze:
			// Whether the pause lasted until the source was off is not in
			// the record: said as far as it is known, and not as checked.
			ev = w["p.src.paused"] + " " + c.f("p.src.then", c.sourceWas(r))
		}
		cp = append(cp, row("source", k, strings.TrimSpace(ev+" "+c.cutWords(r))))
	}
	c.sourceLater(r, cp)
	if n := r.Shadow; n != nil && off != "off" {
		v := reportView{M: r, w: w}
		switch {
		case n.Mode == "writers" && len(n.Failed) > 0:
			cp = append(cp, row("shadow", rsBad, v.ShadowText()))
		case n.Mode == "writers":
			cp = append(cp, row("shadow", rsOK, v.ShadowText()))
		case v.ShadowText() != "":
			cp = append(cp, row("shadow", rsNone, v.ShadowText()))
		}
	}
	if len(r.FinalLive) > 0 && off != "off" {
		ev := c.f("p.live.final", strings.Join(r.FinalLive, "; "))
		if l := r.Live; l != nil && l.AcceptedAt != nil {
			ev += " " + c.f("p.live.accepted", orText(l.AcceptedBy, "—"), c.short(*l.AcceptedAt))
		}
		cp = append(cp, row("live", rsBad, ev))
	}
	if mm := r.Moment; mm != nil {
		k, ev := rsOK, c.f("p.moment.exact", c.clock(mm.At))
		switch {
		case laterThanRest(mm):
			k, ev = rsNone, c.f("p.moment.of", mm.Of, c.clock(mm.At))
		case !mm.Mixed() && mm.Of != "":
			ev = c.f("p.moment.still", mm.Of)
		}
		if mm.Mixed() {
			k, ev = rsBad, c.f("p.moment.mixed", c.dur(float64(mm.SpanMS)/1000))
			if mm.Of != "" {
				ev = c.f("p.moment.mixed.of", mm.Of, c.dur(float64(mm.SpanMS)/1000))
			}
			if a := r.MomentWord; a != nil {
				ev += " " + c.f("p.moment.accepted", orText(a.AcceptedBy, "—"), c.short(*a.AcceptedAt))
			} else if l := r.Live; l != nil && l.AcceptedAt != nil {
				ev += " " + c.f("p.moment.accepted", orText(l.AcceptedBy, "—"), c.short(*l.AcceptedAt))
			}
		}
		if mm.Again > 0 {
			ev += " " + c.f("p.moment.again", transfer.Human(mm.Again))
		}
		cp = append(cp, row(rowMoment, k, ev))
	}
	if len(r.StopSvc) > 0 && r.FromCopy == nil {
		switch {
		case r.SvcHeard && len(r.SvcStopped) > 0:
			cp = append(cp, row("svc", rsOK, c.f("p.svc.stopped", strings.Join(r.SvcStopped, ", "))))
		case r.SvcHeard:
			cp = append(cp, row("svc", rsOK, c.f("p.svc.none", strings.Join(r.StopSvc, ", "))))
		default:
			cp = append(cp, row("svc", rsWarn, c.f("p.svc.silent", strings.Join(r.StopSvc, ", "))))
		}
	}
	if f := r.lastFact("source.space"); f != nil {
		cp = append(cp, row("space", factState(f), c.fromRecord(f.Msg)))
	}

	// 2. Was it safe to start?
	switch {
	case r.NotAdapted == "asked":
		safe = append(safe, row("adapt", rsNone, w["do.asis"]))
	case r.NotAdapted == "unknown":
		safe = append(safe, row("adapt", rsBad, w["do.notadapted"]))
	case r.NotAdapted != "":
		safe = append(safe, row("adapt", rsBad, w["do.encrypted"]))
	case len(r.AdaptWarn) > 0:
		l := r.AdaptWarn
		more := ""
		if len(l) > 3 {
			l, more = l[:3], " "+c.f("p.more", len(r.AdaptWarn)-3)
		}
		safe = append(safe, row("adapt", rsBad, c.f("p.adapt.warn", len(r.AdaptWarn))+" "+strings.Join(l, " · ")+more))
	case len(r.Adaptation) > 0:
		var l []string
		for _, a := range adaptLines(r) {
			if len(l) < 4 {
				l = append(l, adaptText(a, w))
			}
		}
		safe = append(safe, row("adapt", rsOK, strings.Join(l, " ")+" "+w["p.adapt.nowarn"]))
	default:
		safe = append(safe, row("adapt", rsNone, w["p.adapt.none"]))
	}
	if r.IDEHidden > 0 {
		safe = append(safe, row("idedisks", rsBad, fmt.Sprintf(w["do.idehidden"], r.IDEHidden, r.DiskCount)))
	}
	switch f := r.lastFact("address.look"); {
	case f != nil && f.Ph == "skip" && strings.Contains(f.Msg, addrOnWord):
		// The look found the source itself, and nothing looked again after
		// it went off: done, not checked (lab, 2026-12-10: "Checked").
		safe = append(safe, row("addr", rsWarn, c.f("p.addr.onword", addrFoundText(r.AddrFound))))
	case f != nil && f.Ph == "ok" && strings.Contains(f.Msg, addrAgainWord):
		safe = append(safe, row("addr", rsOK, c.f("p.addr.again", addrFoundText(r.AddrFound))))
	case f != nil && strings.Contains(f.Msg, addrNotOurs) && strings.Contains(f.Msg, "address of the source is in use"):
		// "Do not start it while ..." is over once it runs (lab, 2026-12-27).
		safe = append(safe, row("addr", factState(f), c.f("p.addr.notours", addrFoundText(r.AddrFound))))
	case f != nil && w["p.fromrec"] != "":
		// A page in another language: the look in its words, with the
		// state the record gives.
		k, ev := factState(f), c.fromRecord(f.Msg)
		switch {
		case k == rsOK && r.AddrLook == addrlook.Clear:
			ev = c.f("p.addr.clear", addrFoundText(r.AddrFound))
		case k == rsOK && r.AddrLook == addrlook.Answered && (strings.Contains(f.Msg, addrNoConflict) || strings.Contains(f.Msg, addrMayBeSame)):
			ev = c.f("p.addr.nostop", addrFoundText(r.AddrFound))
		case k == rsOK && r.AddrLook == addrlook.Answered:
			ev = c.f("p.addr.expected", addrFoundText(r.AddrFound))
		case k == rsBad && r.Hold == "address":
			ev = c.f("p.addr.held", addrFoundText(r.AddrFound))
		case k == rsBad && (r.Done || r.Back != nil):
			ev = c.f("p.addr.anyway", addrFoundText(r.AddrFound))
		case k == rsNone && r.AddrLook == addrlook.None:
			ev = w["p.addr.none"]
		case k == rsNone && r.AddrLook != "":
			ev = c.f("p.addr.notknown", addrFoundText(r.AddrFound))
		}
		safe = append(safe, row("addr", k, ev))
	case f != nil:
		safe = append(safe, row("addr", factState(f), c.fromRecord(f.Msg)))
	case r.AddrMode == "off":
		safe = append(safe, row("addr", rsNone, w["p.addr.off"]))
	case r.AddrLook == addrlook.Clear:
		safe = append(safe, row("addr", rsOK, c.f("p.addr.clear", addrFoundText(r.AddrFound))))
	case r.AddrLook == addrlook.Answered && r.Hold == "address":
		safe = append(safe, row("addr", rsBad, c.f("p.addr.held", addrFoundText(r.AddrFound))))
	case r.AddrLook == addrlook.Answered:
		safe = append(safe, row("addr", rsBad, c.f("p.addr.answered", addrFoundText(r.AddrFound))))
	case r.AddrLook == addrlook.None:
		safe = append(safe, row("addr", rsNone, w["p.addr.none"]))
	case r.AddrLook != "":
		safe = append(safe, row("addr", rsNone, c.f("p.addr.notknown", addrFoundText(r.AddrFound))))
	default:
		safe = append(safe, row("addr", rsNone, w["p.addr.nolook"]))
	}
	for _, role := range r.RoleOff {
		rw := reportRow{Key: "role", Q: c.f("p.q.role", role)}
		switch {
		case r.RoleAccepted:
			rw.K, rw.Ev = rsBad, w["p.role.accepted"]
		case !ran.IsZero():
			rw.K, rw.Ev, rw.At = rsBad, c.f(r.again("p.role.ranagain"), c.clock(ran)), ran
		case off == "off":
			rw.K, rw.Ev = rsOK, w["p.role.off"]
		case r.SrcIdle == "boot":
			rw.K, rw.Ev = rsOK, w["p.src.boot"]
		default:
			rw.K, rw.Ev = rsNone, w["p.role.notsaid"]
		}
		safe = append(safe, rw)
	}
	for _, pt := range []string{"before-cutover", "before-start", "after-cutover"} {
		if f := r.lastFact("hook." + pt); f != nil {
			k := factState(f)
			if f.Ph == "skip" {
				k = rsWarn // no answer, and the hook is set to go on
			}
			safe = append(safe, row("hook."+pt, k, c.fromRecord(f.Msg)))
		} else if r.Hold == "hook" && strings.HasPrefix(r.HoldText, pt) {
			safe = append(safe, row("hook."+pt, rsBad, r.HoldText))
		}
	}

	// 3. Did the new system come up? Only the check after the cutover
	// answers that; without it nothing here is good.
	switch {
	case !r.Done && r.Back != nil && !r.BackCutAt.IsZero():
		// Started by the cutover, then powered off by going back.
		up = append(up, row("started", rsNone, c.f("p.up.back", c.short(r.BackCutAt), c.short(r.Back.At))+" "+c.fromRecord(r.Back.VM)))
		if r.Back.Check == checkLook {
			up = append(up, row("check", rsBad, c.f("p.up.backlook", orText(c.days(LocalTimes(r.Back.Why, c.z, time.Now())), w["p.up.look"]))))
		} else if r.Back.Check != "" {
			up = append(up, row("check", rsNone, c.f("p.up.backcheck", w["p.res."+checkResult(r.Back.Check)])))
		}
	case !r.Done:
		up = append(up, row("started", rsNone, w["p.up.notstarted"]))
	case r.Check == nil:
		for _, k := range []string{rowStarted, rowUp, rowAnswers, rowCards, rowDisks} {
			up = append(up, row(k, rsNone, w["p.up.nocheck"]))
		}
	default:
		seen := map[string]bool{}
		add := func(cr *CheckRow) {
			k := rsNone
			switch cr.State {
			case rowChecked:
				k = rsOK
			case rowDone:
				k = rsWarn
			case rowLook:
				k = rsBad
			}
			rw := row(cr.Key, k, c.fromRecord(cr.Text))
			if rw.Q == "" {
				rw.Q = cr.Key
			}
			if !cr.At.IsZero() {
				rw.Ev = strings.TrimSpace(rw.Ev + " (" + c.clock(cr.At) + ")")
			}
			up = append(up, rw)
			seen[cr.Key] = true
		}
		for _, k := range []string{rowStarted, rowUp, rowAnswers, rowWebsites, rowServes, rowUsers, rowCalls, rowCards, rowDisks} {
			cr, sys := r.Check.row(k), r.Check.row(rowUp)
			switch {
			case (k == rowWebsites || k == rowServes || k == rowUsers || k == rowCalls || k == rowDisks && r.DiskCount == 1) && cr == nil: // it had no web site and served nothing by UDP; nobody was seen to use it, or to be used by it; it starts from its one disk
			case k == rowStarted && cr != nil && (cr.State == rowDone || cr.Text == itRuns) && sys != nil && sys.State == rowChecked:
				up = append(up, row(k, rsOK, w["p.up.started"]+" ("+c.clock(cr.At)+")")) // else it would not be up
				seen[k] = true
			case cr != nil:
				add(cr)
			case r.Check.ByWord:
				up = append(up, row(k, rsNone, w["p.up.nocheck"]))
				seen[k] = true
			default:
				up = append(up, row(k, rsNone, w["p.up.norow"]))
				seen[k] = true
			}
		}
		elsewhere := false // a finding of the check that a statement above says already
		for i := range r.Check.Rows {
			if k := r.Check.Rows[i].Key; seen[k] {
				continue
			} else if !(k == rowAddr && hasKey(safe, "addr")) && !(k == rowHook && hasKey(safe, "hook.after-cutover")) && !(k == rowLive && hasKey(cp, "live")) && !(k == rowMoment && hasKey(cp, rowMoment)) && !(k == rowAdded && hasKey(cp, rowAdded)) && !(k == rowFromCopy && hasKey(cp, "fromcopy")) && !(k == rowSource && hasKey(cp, "source")) {
				add(&r.Check.Rows[i])
			} else if r.Check.Rows[i].State == rowLook {
				elsewhere = true
			}
		}
		if r.Check.State == checkLook && !elsewhere && !hasState(up, rsBad) {
			up = append(up, row("check", rsBad, orText(c.fromRecord(r.Check.Why), w["p.up.look"])))
		}
	}
	if r.Done {
		// Whether the services and the application work hcimig cannot tell.
		up = append(up, row("app", rsNone, w["p.app"]))
	}
	gs := []reportRowGroup{{w["p.g.copy"], cp}, {w["p.g.safe"], safe}, {w["p.g.up"], up}}
	if r.Done && r.Check != nil {
		c.personSaid(r.Check, gs)
	}
	return gs
}

func foundAt(rw reportRow, at time.Time) reportRow {
	rw.At = at
	return rw
}

// markWords: who ticked a point off, when, and the note.
func (c reportCtx) markWords(mk *PointMark) string {
	s := c.f("p.done.by", orText(mk.By, c.w["p.person.nobody"]), c.short(mk.At))
	if mk.Note != "" {
		s += " · " + mk.Note
	}
	return s
}

// needTitle: what a statement that found something asks a person to do.
func needTitle(w map[string]string, r *reportMachine, x reportRow) string {
	if x.Key == "source" && r.OldLater.Found != "" && !r.cameBack() {
		return w["p.need.source."+r.OldLater.Found]
	}
	if x.Key == rowAnswers && r.Check != nil && unseenRow(r.Check.row(rowAnswers)) {
		return w["p.need.unseen"]
	}
	if x.Key == "source" && r.cameBack() {
		return w["p.need.goneback"]
	}
	if x.Key == rowStarted && r.Tools == "vm-gone" {
		return w["p.need.gone"]
	}
	return orText(w["p.need."+x.Key], x.Q)
}

// fromCopyWords: the statement about a new VM that was started from the last copy
// that ended well. A person ordered it and knew what is lost; its data needs a look
// where that copy was not of one point in time.
func (c reportCtx) fromCopyWords(f *FromCopy) (k, ev string) {
	at := c.f("p.copy.fromcopy.at", c.short(f.DataAt))
	if f.DataTo != nil {
		at = c.f("p.copy.fromcopy.between", c.short(f.DataAt), c.short(*f.DataTo))
	}
	k, ev = rsWarn, c.f("p.copy.fromcopy", orText(f.By, c.w["p.person.nobody"]), at)
	if f.DataTo != nil {
		k, ev = rsBad, ev+" "+c.w["p.copy.fromcopy.live"]
	}
	if f.Mixed != nil {
		k, ev = rsBad, ev+" "+c.f("p.copy.fromcopy.mixed", c.short(*f.Mixed))
	}
	return k, ev
}

// fromCopySource: what is known of the old machine of such a new VM.
func (c reportCtx) fromCopySource(r *reportMachine) reportRow {
	rw := reportRow{Key: "source", K: rsNone, Q: c.w["p.q.source.gone"], Ev: c.w["p.src.gone"]}
	switch {
	case r.cameBack():
		rw.K, rw.Ev, rw.At = rsBad, c.f("p.src.goneback", c.short(*r.FromCopy.Back)), *r.FromCopy.Back
	case r.after() != afterGone:
		rw.K, rw.Ev = rsWarn, c.f("p.src.nofinal", c.w["after."+r.after()])
	}
	return rw
}

// cameBack: the old machine, given up as gone at the start from the last copy,
// reports again.
func (r *reportMachine) cameBack() bool {
	return r.FromCopy != nil && r.FromCopy.Gone && r.FromCopy.Back != nil && r.Done
}

// personSaid puts what a person said into the statements: one that needed a look
// and was ticked off, or was there when the person gave a word on the whole machine,
// is marked as looked at; that word is a statement of its own.
func (c reportCtx) personSaid(ck *AfterCheck, gs []reportRowGroup) {
	p := ck.Person
	for i := range gs {
		for k := range gs[i].Rows {
			x := &gs[i].Rows[k]
			if x.K != rsBad {
				continue
			}
			if mk := markOf(ck.Settled, x.Key); mk != nil && !x.At.After(mk.At) {
				x.K, x.Mark, x.Said = rsSeen, mk, c.markWords(mk)
				continue
			}
			if own := ck.row(x.Key); own != nil && own.State == rowLook {
				if !p.settles(x.Key) {
					continue
				}
			} else if !p.settlesReport(x.Key) || x.At.After(p.At) {
				continue
			}
			x.K, x.Mark = rsSeen, p.mark(x.Key)
		}
	}
	if p == nil {
		return
	}
	last := &gs[len(gs)-1]
	last.Rows = append(last.Rows, reportRow{Key: "person", K: rsOK, Q: c.w["p.q.person"], Ev: c.personWords(p)})
}

// personWords: who looked at the machine, when, and the note.
func (c reportCtx) personWords(p *CheckWord) string {
	by, said := orText(p.By, c.w["p.person.nobody"]), "p.person"
	if len(p.Left) > 0 {
		said = "p.person.start"
	}
	return strings.TrimSpace(c.f(said, by, c.short(p.At)) + " " + p.Note)
}

// addrFoundText: what a look for the source's addresses found, for people:
// the addresses, and the MAC address of each that answered. The record has
// it as the boot image wrote it ("answered 192.0.2.10#0=00:50:56:aa:bb:01@eth0
// 192.0.2.11=-"), and a report printed that.
func addrFoundText(s string) string {
	res, ok := addrlook.ParseResult(s)
	if !ok || len(res.Found) == 0 {
		return s
	}
	var l []string
	for _, f := range res.Found {
		switch {
		case f.MAC != "":
			l = append(l, f.IP+", MAC "+f.MAC)
		case res.Verdict != addrlook.Answered:
			l = append(l, f.IP)
		}
	}
	t := strings.Join(l, "; ")
	switch {
	case res.Why == "":
	case strings.Contains(res.Why, res.Found[0].IP):
		t = res.Why // it names the addresses itself
	default:
		t += ": " + res.Why
	}
	return t
}

// adaptElsewhere: results of the adaptation that the report says in another
// place, in words (the look for the source's address, the system, whether it
// will start, the old platform's guest tools, the number of warnings, the model
// of the network cards, a kernel without a ramdisk), or that are no change to
// the copied system (display, the disks it needs to start, what it will report
// itself).
var adaptElsewhere = []string{"addr-probe=", "addrs=", "dhcp-addrs=", "new-addrs=", "old-addr-in=", "os=", "starts=", "oldtools=", "warnings=", "display=", "nic_model=", "needed=", "look=", "services=", "ramdisks_left="}

// adaptLines: the adaptation's results that say what it did in the copied
// system. Without the filter a report listed "os=linux|ubuntu|22.04|..." and
// "warnings=0" among what hcimig changed.
func adaptLines(r *reportMachine) []string {
	var out []string
next:
	for _, a := range r.Adaptation {
		for _, p := range adaptElsewhere {
			if strings.HasPrefix(a, p) {
				continue next
			}
		}
		out = append(out, a)
	}
	return out
}

func hasKey(rows []reportRow, key string) bool {
	for _, r := range rows {
		if r.Key == key {
			return true
		}
	}
	return false
}

// checkResult: the result word of a check's state (checked, look, pending).
func checkResult(st string) string {
	switch st {
	case checkOK:
		return resChecked
	case checkLook:
		return resLook
	case checkOff:
		return resOff
	}
	return resPending
}

// newOff: its new VM was left off with its source, and was not started since.
func (r *reportMachine) newOff() bool { return r.Done && r.Check.newOff() }

func hasState(rows []reportRow, k string) bool {
	for _, r := range rows {
		if r.K == k {
			return true
		}
	}
	return false
}

// resultOf: what stands behind a machine's state, from its statements.
func resultOf(r *reportMachine, gs []reportRowGroup) string {
	if r.Back != nil {
		return resBack
	}
	if !r.Done {
		return r.State
	}
	for _, g := range gs {
		if hasState(g.Rows, rsBad) {
			return resLook
		}
	}
	switch {
	case r.Check != nil && r.Check.State == checkLook:
		return resLook
	case r.Check != nil && r.Check.State == checkOK:
		return resChecked
	case r.newOff():
		return resOff
	}
	return resPending
}

// reportResult is the CSV's "result": checked | not-checked-yet |
// needs-a-look | left-off for a machine that is cut over, its state for one that is not.
func reportResult(r *reportMachine) string {
	return resultOf(r, reportCtx{w: reportWords["en"], z: time.UTC}.checks(r))
}

// resultKind: the state mark of a result. A machine that is not cut over is
// "none" unless it stopped on something.
func resultKind(r *reportMachine, res string) string {
	switch {
	case res == resChecked:
		return rsOK
	case res == resPending:
		return rsWarn
	case res == resLook, r.failed(), r.Hold != "" && r.Hold != "group", r.Problem != "":
		return rsBad
	}
	return rsNone
}

// backNeed: the word key of what a machine that went back needs from a
// person: its source by hand first, where hcimig could not bring it back.
func backNeed(r *reportMachine) string {
	if r.Back.ByHand {
		return "p.need.back.hand"
	}
	if r.Back.LeftOff {
		return "p.need.back.leftoff"
	}
	return "p.need.back"
}

// reportNeed is one thing a person has to do, with the exact values.
type reportNeed struct {
	K     string
	T     string
	Chips []reportKV
	Why   string
}

type reportKV struct{ K, V string }

// reportTodoLine is one line with a box to tick. Done: a person ticked it in hcimig;
// By: who, when, and the note.
type reportTodoLine struct {
	T, Sub string
	Done   bool
	By     string
}

type reportCard struct {
	No                               int
	SrcName, SrcMAC, SrcNet          string
	NewNet, NewMAC, NewModel         string
	SrcAddrs, NewAddrs, NewAddrsFrom string
	Given                            bool // NewAddrs: what the first start was to set; nobody reported it
	K, Word                          string
}

type reportDiskRow struct {
	Name, Size, Bus, K, Word string
	Bytes                    int64 // 0: its size stands in Name or Size only
}
type reportIDRow struct{ Label, Src, New string }
type reportLineItem struct {
	T, Name, Sub string
	Bad          bool
}
type reportChange struct {
	Where, What, Still string
	Bold               bool
}
type reportOptRow struct{ Opt, Chosen, What string }
type reportTile struct {
	K string
	V template.HTML
	D string
}

// reportPage is one machine, ready for the template.
type reportPage struct {
	reportView
	W        map[string]string
	Solo     bool // the report of this machine alone
	Result   string
	K        string // the verdict's state
	Pill     string
	H, P     string
	Tiles    []reportTile
	Needs    []reportNeed
	Todo2    []reportTodoLine // follow-ups that are open
	Ticked   []reportTodoLine // what a person marked as done, of both
	Notes    []string         // advice, and what was chosen so
	Src, Dst []reportKV
	Tags     []reportKV
	Cards    []reportCard
	MACNote  string
	DiskRows []reportDiskRow
	IDs      []reportIDRow
	Groups   []reportRowGroup
	Legend   []reportKV
	Line     []reportLineItem
	NoSteps  string
	Changes  []reportChange
	Opts     []reportOptRow
	MoreCopy int // copies before the ones listed
	RecHead  []string
	RecTail  []string
	RecSkip  int
	Sign     []string     // the signature lines, of a report of one machine
	Tests    []reportTest // the sheet for the owner's test
}

func (c reportCtx) durHTML(s float64) template.HTML {
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	u := func(n int, unit string) string {
		return fmt.Sprintf("%d<small> %s </small>", n, template.HTMLEscapeString(c.w[unit]))
	}
	switch {
	case d < time.Minute:
		return template.HTML(strings.TrimSuffix(u(int(d.Seconds()), "p.u.s"), " </small>") + "</small>")
	case d < time.Hour:
		return template.HTML(u(int(d.Minutes()), "p.u.min") + strings.TrimSuffix(u(int(d.Seconds())%60, "p.u.s"), " </small>") + "</small>")
	}
	return template.HTML(u(int(d.Hours()), "p.u.h") + strings.TrimSuffix(u(int(d.Minutes())%60, "p.u.min"), " </small>") + "</small>")
}

// dur: a duration in the page's language.
func (c reportCtx) dur(s float64) string { return durWords(s, c.w) }

func numHTML(n, unit string) template.HTML {
	return template.HTML(template.HTMLEscapeString(n) + "<small> " + template.HTMLEscapeString(unit) + "</small>")
}

func sizeHTML(n int64) template.HTML {
	p := strings.SplitN(transfer.Human(n), " ", 2)
	if len(p) != 2 {
		return template.HTML(template.HTMLEscapeString(transfer.Human(n)))
	}
	return numHTML(p[0], p[1])
}

func countRows(gs []reportRowGroup) (n int, by map[string]int) {
	by = map[string]int{}
	for _, g := range gs {
		for _, r := range g.Rows {
			by[r.K]++
			n++
		}
	}
	return n, by
}

// ipOf: the address alone ("192.0.2.10/24" and "192.0.2.10" are one).
func ipOf(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '/'); i > 0 {
		s = s[:i]
	}
	return strings.ToLower(s)
}

func sameAddrs(a, b []string) bool {
	if len(a) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, x := range b {
		have[ipOf(x)] = true
	}
	for _, x := range a {
		if !have[ipOf(x)] {
			return false
		}
	}
	return true
}

// needsBefore: what a machine that is not cut over needs from a person, the first thing
// first; nothing where it only waits for its next copy, its time or its group.
func (c reportCtx) needsBefore(r *reportMachine) (l []reportNeed) {
	w := c.w
	switch {
	case r.Done:
		return nil
	case r.Back != nil:
		l = append(l, reportNeed{K: rsBad, T: w[backNeed(r)], Why: c.fromRecord(r.Back.VM + ". " + sentenceStart(r.Back.Source))})
	case r.Hold != "" && r.Hold != "group":
		l = append(l, reportNeed{K: rsBad, T: w[r.holdNeed()], Why: orText(r.Detail, r.HoldText)})
	case r.failed():
		n := reportNeed{K: rsBad, T: w["p.need.failed"], Why: r.Detail}
		if r.FailedStep != "" {
			n.Chips = []reportKV{{w["step"], r.FailedStep}}
		}
		if fc := r.lastCopyError(); fc != "" && !strings.Contains(r.Detail, fc) {
			n.Why = strings.TrimSpace(n.Why + " " + fc)
		}
		l = append(l, n)
	case r.Problem != "":
		l = append(l, reportNeed{K: rsBad, T: w["p.need.problem"], Why: c.problem(r)})
	}
	if r.RolesBlindNeed {
		// The system could not be looked at (encrypted), and the rule for a
		// domain controller would have changed this cutover: the person
		// decides. Said only then.
		l = append(l, reportNeed{K: rsWarn, T: w["p.need.rolesblind"], Why: c.f("p.need.rolesblind.why", r.RolesBlind)})
	}
	return l
}

// page builds one machine's page.
func (c reportCtx) page(v reportView, solo bool) *reportPage {
	r, w := v.M, c.w
	p := &reportPage{reportView: v, W: w, Solo: solo}
	p.Groups = c.checks(r)
	p.Result = resultOf(r, p.Groups)
	p.K = resultKind(r, p.Result)
	p.Legend = []reportKV{{rsOK, w["p.leg.ok"]}, {rsWarn, w["p.leg.warn"]}, {rsBad, w["p.leg.bad"]}, {rsNone, w["p.leg.none"]}}
	total, by := countRows(p.Groups)
	if by[rsSeen] > 0 {
		p.Legend = append(p.Legend, reportKV{rsSeen, w["p.leg.seen"]})
	}

	// What needs a person, and what is left to do; what a person ticked off comes
	// after both. (A cutover that waits or failed has one thing to do first, said
	// below.)
	for _, pt := range c.points(r, p.Groups) {
		switch {
		case pt.Mark != nil:
			p.Ticked = append(p.Ticked, reportTodoLine{T: pt.T, Done: true, By: c.markWords(pt.Mark)})
		case pt.Look:
			n := reportNeed{K: pt.K, T: pt.T, Why: pt.Why}
			if k := lookRow(pt.Key); k == rowCards || k == rowAnswers || isUp(k) {
				n.Chips = c.addrChips(r)
			}
			p.Needs = append(p.Needs, n)
		default:
			p.Todo2 = append(p.Todo2, reportTodoLine{T: pt.T, Sub: pt.Sub})
		}
	}
	p.Notes = c.notes(r)
	p.Needs = append(c.needsBefore(r), p.Needs...)

	// The verdict: the worst state, in one sentence.
	p.Pill = w["p.res."+p.Result]
	switch {
	case p.Result == resChecked && r.Check != nil && r.Check.Person != nil:
		p.H, p.P = w["p.v.person"], c.personWords(r.Check.Person)
	case p.Result == resChecked:
		p.H, p.P = w["p.v.checked"], w["p.v.checked.p"]
		if r.Tools == "vm-gone" {
			p.H = w["p.v.checked.gone"]
		}
	case p.Result == resOff:
		p.H, p.P = w["p.v.leftoff"], w["p.v.leftoff.p"]
	case p.Result == resPending:
		p.H, p.P = w["p.v.pending"], p.Needs[len(p.Needs)-1].Why
		if st := r.Check.row(rowStarted); !r.Start && (st == nil || st.State == rowUnknown) { // nobody had it started since
			p.H = w["p.v.notstarted"]
		}
	case p.Result == resLook:
		p.H = c.f("p.v.look", len(p.Needs)) // (as listed: the start of the new VM is one of them)
		if len(p.Needs) == 1 {
			p.H = w["p.v.look1"]
		}
		var l []string
		for i, n := range p.Needs {
			if i < 3 {
				l = append(l, n.T)
			}
		}
		p.P = strings.Join(l, " · ")
	case r.Back != nil:
		p.Pill, p.H, p.P = w["p.res.back"], c.f("p.v.back", c.short(r.Back.At)), w[backNeed(r)]
	case r.Hold != "" && r.Hold != "group":
		p.Pill, p.H, p.P = w["p.res.held"], w["p.v.held"], w[r.holdNeed()]
	case r.failed():
		p.Pill, p.H, p.P = w["p.res.failed"], w["p.v.failed"], clip(r.Detail, 300)
	case r.Problem != "":
		p.Pill, p.H, p.P = w["p.res.problem"], w["p.need.problem"], c.problem(r)
	default:
		p.Pill, p.H, p.P = w["p.res.open"], w["p.v.open"], v.StateText
		if r.Hold == "group" {
			p.P = w["p.v.group"]
		}
	}

	// The figures.
	t1 := reportTile{K: w["cutovertook"], V: "—", D: w["notyet"]}
	if r.Done {
		t1.D = c.short(r.CutoverAt)
		if r.CutoverSecs > 0 {
			t1.V = c.durHTML(r.CutoverSecs)
		}
		if r.StartedBy != "" {
			t1.D += " · " + c.f("p.by", whoText(r.StartedBy, w))
		}
	}
	if r.Back != nil && !r.BackCutAt.IsZero() {
		// It was cut over, and then taken back: "not cut over yet" would
		// hide the cutover that happened.
		t1.D = c.f("p.t.cut.back", c.short(r.BackCutAt), c.short(r.Back.At))
		if r.BackCutSecs > 0 {
			t1.V = c.durHTML(r.BackCutSecs)
		}
	}
	if r.HeldSecs >= 1 && (r.Done || r.Back != nil) {
		// A hold is not part of the cutover's time: said apart.
		t1.D += " · " + c.f("p.t.held", c.dur(r.HeldSecs))
	}
	t2 := reportTile{K: w["copies"], V: numHTML(fmt.Sprint(r.copiesMade()), ""), D: c.f("p.t.copytime", c.dur(r.CopySeconds))}
	if r.AwaySecs > 0 {
		t2 = reportTile{K: w["p.t.without"], V: c.durHTML(r.AwaySecs), D: w["p.t.without.up"]}
	} else if off, on := r.sourceOffAt(), r.step("power.dest-on"); r.Done && !off.IsZero() && on != nil && on.At.After(off) {
		// Only where the source went off first: otherwise both ran at once
		// and there was no time without the machine.
		t2 = reportTile{K: w["p.t.without"], V: c.durHTML(on.At.Sub(off).Seconds()), D: w["p.t.without.d"]}
	}
	t3 := reportTile{K: w["p.t.data"], V: sizeHTML(r.DiskBytes), D: c.f("p.t.data.d", len(r.Disks), transfer.Human(r.Wire))}
	if r.Unreadable != nil {
		t3.D += " · " + c.f("p.t.unread", unreadableAmount(r.Unreadable.Bytes))
	}
	t4 := reportTile{K: w["p.t.checks"], V: "—", D: w["p.t.checks.none"]}
	if total > 0 {
		t4.V = numHTML(fmt.Sprint(by[rsOK]), c.f("p.t.ofchecked", total))
		t4.D = c.f("p.t.checks.d", by[rsBad], by[rsWarn]+by[rsNone])
	}
	p.Tiles = []reportTile{t1, t2, t3, t4}

	// (Services stopped for the final copy are not a thing to do: the new VM starts
	// them by itself. That they stay stopped on the source is said in the changes
	// (p.chg.svc.left), with how to go back.)

	c.fromTo(p)
	c.timeline(p)
	c.changes(p)
	c.options(p)

	if n := len(p.Copies); n > 30 {
		p.MoreCopy, p.Copies = n-30, p.Copies[n-30:]
	}
	rec, lines := r.Record, r.RecordLines
	if lines < len(rec) {
		lines = len(rec)
	}
	if len(rec) > 2*reportRecordEnds {
		p.RecHead, p.RecTail = rec[:reportRecordEnds], rec[len(rec)-reportRecordEnds:]
	} else if lines > len(rec) && len(rec) == 2*reportRecordEnds {
		p.RecHead, p.RecTail = rec[:reportRecordEnds], rec[reportRecordEnds:]
	} else {
		p.RecHead = rec
	}
	p.RecSkip = lines - len(p.RecHead) - len(p.RecTail)
	return p
}

func (r *reportMachine) lastCopyError() string {
	if n := len(r.Copies); n > 0 && r.Copies[n-1].Result == "failed" {
		return r.Copies[n-1].Note
	}
	return ""
}

// sourceOffAt: when the source went off, where it did before the new VM was
// started: the start of the final copy for a source that was shut down or
// disconnected before it (it was going off then). Zero otherwise.
func (r *reportMachine) sourceOffAt() time.Time {
	if r.offFirst() == "" {
		return time.Time{}
	}
	if s := r.step("pass.start"); s != nil {
		return s.At
	}
	return r.FinalStart
}

// addrChips: the addresses the source had, card by card, with the new VM's
// own MAC address: what a person types on the console.
func (c reportCtx) addrChips(r *reportMachine) []reportKV {
	var out []reportKV
	h := r.Handoff
	if h == nil {
		return nil
	}
	for i, sc := range h.Source.Cards {
		if len(sc.Addrs) == 0 || len(out) >= 8 {
			continue
		}
		v := strings.Join(sc.Addrs, ", ")
		if i < len(h.New.Cards) {
			nc := h.New.Cards[i]
			if nc.Chosen != "" {
				v = nc.Chosen
				if nc.ChosenGW != "" {
					v += " · Gateway " + nc.ChosenGW
				}
			}
			if nc.MAC != "" {
				v += " · MAC " + nc.MAC
			}
		}
		out = append(out, reportKV{c.f("p.chip.card", sc.Card), v})
	}
	return out
}

// also: how many of the sources are something that few are; nothing where there is none.
func (c reportCtx) also(key string, n int) string {
	if n == 0 {
		return ""
	}
	return c.f(key, n)
}

// sourceLater puts what was found of the old machine after the cutover, or was done to
// it then (oldback.go, oldoff.go), into the statement about it.
func (c reportCtx) sourceLater(r *reportMachine, rows []reportRow) {
	o := &r.OldLater
	if !r.Done || r.cameBack() {
		return
	}
	for i := range rows {
		x := &rows[i]
		if x.Key != "source" {
			continue
		}
		if o.Found != "" {
			ev := c.f("p.src.again", c.short(o.At))
			if o.Found == foundNotShut {
				ev = c.w["p.src.notshut"] + " " + c.fromRecord(o.Text)
			}
			if x.K != rsOK { // else it says that nothing is missing, which is over
				ev += " " + x.Ev
			}
			x.K, x.Ev, x.At = rsBad, ev, o.At
			return
		}
		if !o.Again.IsZero() {
			x.Ev += " " + c.f("p.src.again.over", c.short(o.Again), c.short(o.Off))
		}
		switch {
		case o.Off.IsZero() || !o.Shut && !o.Again.IsZero():
		case o.Shut:
			x.Ev += " " + c.f("p.src.shut", orText(o.By, c.w["p.person.nobody"]), c.short(o.Off))
		default:
			x.Ev += " " + c.f("p.src.seenoff", c.short(o.Off))
		}
		return
	}
}

func (c reportCtx) sourceNow(r *reportMachine) string {
	o := &r.OldLater
	switch {
	case r.Back != nil && r.Back.ByHand:
		return c.w["p.now.back.hand"]
	case r.Back != nil && r.Back.LeftOff:
		return c.w["p.now.back.leftoff"]
	case r.Back != nil:
		return c.w["p.now.back"]
	case r.SrcHeld == "off" && !r.wasOff():
		return c.w["p.now.held.off"]
	case r.SrcHeld == "net-off":
		return c.w["p.now.held.net"]
	case !r.Done && srcOff(r.SrcPower):
		// As its platform last listed it (lab, 2026-12-10: "runs" for VMs
		// vCenter called powered off).
		return c.w["p.now.off"]
	case r.SrcIdle == "file":
		return c.w["p.now.file"]
	case r.cameBack():
		return c.w["p.now.goneback"]
	case r.Done && r.after() == afterGone:
		return c.w["p.now.gone"]
	case o.State == "going":
		return c.w["p.now.going"]
	case o.Found == foundOnAgain:
		return c.w["p.now.again"]
	case o.Found != "":
		return c.w["p.now.notshut"]
	case o.Shut:
		return c.f("p.now.shut", joinComma(c.short(o.Off), o.By))
	case !o.Off.IsZero():
		return c.f("p.now.sinceoff", c.short(o.Off))
	case r.SrcIdle == "boot" && (!r.Done || r.after() != "shutdown"):
		return c.w["p.now.boot"]
	case !r.Done:
		return c.w["p.now.running"]
	case r.wasOff():
		return c.w["p.now.wasoff"]
	case r.toldOff():
		return c.w["p.now.told"]
	case r.after() == "shutdown":
		return c.w["p.now.shutdown"]
	case r.after() == "disconnect":
		return c.w["p.now.disconnect"]
	}
	return c.w["p.now.keep"]
}

// srcOff: a platform's word for a VM that is not running.
func srcOff(power string) bool {
	switch strings.ToLower(power) {
	case "poweredoff", "stopped", "off", "suspended", "saved":
		return true
	}
	return false
}

func joinDot(l ...string) string { return joinSaid(" · ", l) }

func joinComma(l ...string) string { return joinSaid(", ", l) }

// joinSaid joins those that say something.
func joinSaid(sep string, l []string) string {
	var out []string
	for _, s := range l {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, sep)
}

// readThrough: what the source was read by, by its name ("" when the record
// does not say).
func (c reportCtx) readThrough(r *reportMachine) string {
	switch {
	case r.SrcIdle == "boot":
		return c.w["plat.boot"]
	case r.SrcIdle == "file":
		return c.w["plat.file"]
	}
	if s := c.w["plat."+r.Platform]; s != "" {
		return s
	}
	return r.Platform
}

// wayWords: how the disks' data crossed the network ("" when the record does not say).
func (c reportCtx) wayWords(r *reportMachine) string {
	if w := r.Way; w != nil {
		to := "hcimig"
		if w.To != "" {
			to += " (" + w.To + ")"
		}
		return c.f("p.way.clear", orText(w.From, c.w["p.way.platform"]), to, w.How)
	} else if r.WayKnown {
		return c.w["p.way.tls"]
	}
	return ""
}

// fromTo: the two machines side by side, their cards paired, the disks and
// the ids a CMDB keeps.
func (c reportCtx) fromTo(p *reportPage) {
	r, w := p.M, c.w
	kv := func(l *[]reportKV, k, v string) {
		if strings.TrimSpace(v) != "" {
			*l = append(*l, reportKV{k, v})
		}
	}
	var hs HandoffSource
	var hn HandoffVM
	if h := r.Handoff; h != nil {
		hs, hn = h.Source, h.New
	}
	plat := joinDot(c.readThrough(r), r.Via)
	if !r.SourceKnown {
		plat = joinDot(plat, w["sourcegone"])
	}
	kv(&p.Src, w["platform"], plat)
	kv(&p.Src, w["p.way"], c.wayWords(r))
	kv(&p.Src, w["p.where"], joinDot(hs.Site, hs.Datacenter, hs.Cluster, hs.Host))
	kv(&p.Src, w["p.folder"], hs.Folder)
	kv(&p.Src, w["p.hardware"], hs.machine())
	size := fmt.Sprintf("%d CPU · %s", r.CPUs, transfer.Human(r.MemoryMB<<20))
	kv(&p.Src, w["p.size"], joinDot(size, strings.ToUpper(r.Firmware)))
	kv(&p.Src, w["p.limits"], limitWords(hs.Limits, w))
	kv(&p.Src, w["os"], joinDot(r.OS, r.Kernel))
	kv(&p.Src, w["p.now"], c.sourceNow(r))

	dest := r.Destination
	if r.Driver == "manual" {
		dest = w["manual"]
	}
	kv(&p.Dst, w["dest"], dest)
	kv(&p.Dst, w["p.where"], joinDot(r.Storage, r.Network))
	if r.Pool != "" {
		kv(&p.Dst, "SCP", joinDot(r.Pool, r.Tenant, r.VMGroup))
		kv(&p.Dst, w["handover"], w["ho_"+r.Handover])
	}
	if a := r.NewVMAddr; a != nil {
		kv(&p.Dst, w["p.newaddr"], c.f("p.newaddr.v", a.To, a.From, c.short(a.At)))
	}
	if s := r.step("power.dest-on"); s != nil {
		kv(&p.Dst, w["s.power.dest-on"], c.short(s.At))
	} else if st := r.Check.row(rowStarted); st != nil && st.State != rowUnknown && !r.Check.Since.IsZero() { // (unknown: hcimig did not start it)
		kv(&p.Dst, w["s.power.dest-on"], c.short(r.Check.Since))
	}
	kv(&p.Dst, w["bus"], p.BusText)
	kv(&p.Dst, w["nic"], p.NICText)
	kv(&p.Dst, w["tools"], p.ToolsText)
	kv(&p.Dst, w["oldtools"], p.OldToolsText)

	if !r.Done {
		kv(&p.Tags, w["state"], p.StateText) // (of one that is cut over the verdict says it)
	}
	for _, ro := range r.Roles {
		kv(&p.Tags, w["roles"], ro)
	}
	if len(r.Roles) == 0 && r.RolesBlind != "" {
		kv(&p.Tags, w["roles"], w["p.roles.blind"])
	} else if len(r.Roles) == 0 && r.RolesLooked {
		kv(&p.Tags, w["roles"], w["p.roles.none"])
	}
	kv(&p.Tags, w["p.tag.enc"], strings.Join(r.Encrypted, " · "))
	if r.AppGroup != "" {
		kv(&p.Tags, w["g.group"], r.AppGroup+" · "+w["g.tier"]+" "+tierText(r))
	}
	kv(&p.Tags, w["wave"], r.Wave)
	kv(&p.Tags, w["p.tag.carried"], strings.Join(hn.Carried, " · "))
	kv(&p.Tags, w["p.tag.srctags"], strings.Join(hs.Tags, " · "))
	if r.PlanList != "" {
		kv(&p.Tags, w["p.tag.plan"], joinDot(r.PlanList, r.PlanKey, r.PlanOwner))
	}

	n := len(hs.Cards)
	if len(hn.Cards) > n {
		n = len(hn.Cards)
	}
	kept := 0
	for i := 0; i < n && i < 64; i++ {
		row := reportCard{No: i + 1, K: rsNone, Word: w["p.card.notyet"]}
		if r.Back != nil && !r.BackCutAt.IsZero() {
			row.Word = w["p.res.back"] // it was cut over, and taken back
		}
		var sa, na []string
		chosen := ""
		if i < len(hs.Cards) {
			sc := hs.Cards[i]
			row.SrcName, row.SrcMAC, row.SrcNet, sa = sc.Name, sc.MAC, sc.Network, usedAddrs(sc.Addrs)
		}
		if i < len(hn.Cards) {
			nc := hn.Cards[i]
			row.NewNet, row.NewMAC, row.NewModel, na, row.NewAddrsFrom = nc.Network, nc.MAC, nc.Model, usedAddrs(nc.Addrs), nc.AddrsFrom
			row.Given = nc.AddrsFrom == "adaptation"
			chosen = inventory.PlainAddr(nc.Chosen)
			if nc.MACKept {
				kept++
			}
		}
		if len(sa) == 0 && sameAddrs(na, hs.Addrs) {
			sa = na // set in the source's system, only its card was not known
		}
		row.NewAddrsFrom = w["p.addr.from."+row.NewAddrsFrom]
		row.SrcAddrs, row.NewAddrs = strings.Join(sa, ", "), strings.Join(na, ", ")
		switch {
		case !r.Done:
		case len(na) == 0 && r.VMCards > 0 && i >= r.VMCards:
			row.K, row.Word = rsWarn, w["p.card.none"]
		case len(na) == 0:
			row.Word = w["p.card.noreport"]
		case row.Given && r.answered(na[0]):
			row.K, row.Word = rsOK, w["p.card.same"] // the source's address answers there
			if chosen != "" {
				row.Word = w["p.card.chosen"]
			}
		case row.Given:
			row.Word = w["p.card.given"]
		case chosen != "" && contains(na, chosen):
			row.K, row.Word = rsOK, w["p.card.chosen"]
		case chosen != "":
			row.K, row.Word = rsWarn, w["p.card.notchosen"]
		case sameAddrs(sa, na):
			row.K, row.Word = rsOK, w["p.card.same"]
		case len(sa) == 0:
			row.Word = w["p.card.nosrc"]
		default:
			row.Word = w["p.card.diff"]
		}
		p.Cards = append(p.Cards, row)
	}
	if len(hn.Cards) > 0 {
		p.MACNote = c.f("p.mac.note", kept, len(hn.Cards), p.YN(r.KeepMAC))
	}

	if h := r.Handoff; h != nil && len(h.Disks) > 0 {
		for _, d := range h.Disks {
			row := reportDiskRow{Name: d.Name, Size: transfer.Human(d.Bytes), Bytes: d.Bytes, Bus: w[d.Bus], K: rsNone, Word: w["notyet"]}
			switch {
			case d.Empty:
				row.Word = w["p.disk.empty"]
			case r.Unreadable != nil:
				row.K, row.Word = rsBad, w["p.disk.unread"]
			case r.Done || r.FinalOK:
				row.K, row.Word = rsOK, w["yes"]
			}
			p.DiskRows = append(p.DiskRows, row)
		}
		for _, d := range h.LeftOut {
			// Not copied, as chosen (Disks to copy): named, not left out
			// without a word (lab, 2026-12-10).
			row := reportDiskRow{Name: d.Name, Size: transfer.Human(d.Bytes), Bytes: d.Bytes, K: rsNone, Word: w["p.disk.left"]}
			switch {
			case len(d.Shares) > 0:
				row.K, row.Word = rsWarn, fmt.Sprintf(w["p.disk.usb.shares"], strings.Join(d.Shares, ", "))
			case d.USB:
				row.Word = w["p.disk.usb"]
			case d.Later:
				// Added to the source after the machine was set up: nobody
				// chose to leave it out (the lab, 2026-12-11).
				row.K, row.Word = rsWarn, w["p.disk.later"]
			}
			p.DiskRows = append(p.DiskRows, row)
		}
		for _, sz := range r.Unused {
			// On the new VM only: made at set-up for a source disk the
			// copies no longer read (the lab, release 144).
			p.DiskRows = append(p.DiskRows, reportDiskRow{Name: w["p.disk.unused.name"], Size: sz, K: rsWarn, Word: w["p.disk.unused"]})
		}
	} else {
		for _, d := range r.Disks {
			p.DiskRows = append(p.DiskRows, reportDiskRow{Name: d, K: rsNone, Word: w["p.disk.old"]})
		}
	}

	id := func(label, a, b string) {
		if a != "" || b != "" {
			p.IDs = append(p.IDs, reportIDRow{label, orText(a, "—"), orText(b, "—")})
		}
	}
	id(w["vmid"], hs.Ref, r.VMID)
	id("Instance UUID", hs.VMUUID, "")
	id("BIOS UUID", hs.BIOSUUID, "")
	id(w["p.id.serial"], hs.Serial, "")
	id(w["p.id.asset"], hs.Asset, "")
	id(w["p.id.platform"], joinDot(hs.Connection, hs.ServerID), r.Destination)
	id(w["p.id.name"], r.Source, r.VMName)
	id(w["p.id.job"], r.ID, "")
}

// timeline: the cutover's steps and the facts beside them, by time.
func (c reportCtx) timeline(p *reportPage) {
	r, w := p.M, c.w
	type item struct {
		at time.Time
		it reportLineItem
	}
	var l []item
	for _, s := range p.Steps {
		it := reportLineItem{T: c.clock(s.S.At), Name: s.Name, Bad: s.S.Result == "failed"}
		switch {
		case s.S.Result != "ok":
			it.Sub = strings.TrimSpace(s.Result + " " + clip(s.S.Note, 120))
		case s.S.Seconds >= 1:
			it.Sub = c.dur(s.S.Seconds)
		}
		l = append(l, item{s.S.At, it})
	}
	answered := func(i int) bool {
		for _, f := range r.Trail[i+1:] {
			if f.Ph != trace.PhStart && strings.HasPrefix(f.Step, "power.source-") {
				return true
			}
		}
		return false
	}
	for i, f := range r.Trail {
		switch {
		case f.Step == "source.space":
			continue
		case f.Step == "address.look" && f.Ph == trace.PhSkip:
			continue // nobody looked: "What was checked" says that and why
		case f.Ph == trace.PhStart && answered(i):
			continue // an order: what came of it stands in the list
		}
		step := f.Step
		if step == "power.source-on" && f.Ph != trace.PhOK {
			step += ".try"
		}
		name := r.stepName(w, step)
		if name == "" {
			name = f.Step
		}
		it := reportLineItem{T: c.clock(f.At), Name: name, Bad: factState(&f) == rsBad}
		if it.Bad {
			it.Sub = clip(f.Msg, 90) // the whole line is under "What was checked"
		}
		l = append(l, item{f.At, it})
	}
	sort.SliceStable(l, func(a, b int) bool { return l[a].at.Before(l[b].at) })
	if len(l) > 42 {
		l = l[len(l)-42:]
	}
	for _, x := range l {
		p.Line = append(p.Line, x.it)
	}
	if len(l) == 0 && r.Done {
		p.NoSteps = w["p.nosteps"]
	}
}

// changes: what hcimig changed, where, and whether it is still there. Only
// what this machine's record says; the whole list of what hcimig can change
// is docs/changes.md.
func (c reportCtx) changes(p *reportPage) {
	r, w := p.M, c.w
	if !r.Done && !r.FinalOK {
		return
	}
	add := func(where, what, still string, bold bool) {
		p.Changes = append(p.Changes, reportChange{w[where], what, still, bold})
	}
	if s := r.step("source.snapshot"); s != nil {
		switch {
		case r.step("source.snapshot-remove") != nil:
			add("p.w.src", w["p.chg.snap"], w["p.chg.gone"], false)
		case r.Removing:
			add("p.w.src", w["p.chg.snap"], w["p.chg.going"], false)
		default:
			add("p.w.src", w["p.chg.snap"], w["p.chg.notsaid"], true)
		}
	}
	if s := r.step("source.freeze"); s != nil {
		switch {
		case r.step("source.thaw") != nil:
			add("p.w.src", w["p.chg.freeze"], w["p.chg.released"], false)
		case r.step("power.source-off") != nil && r.after() == "disconnect":
			add("p.w.src", w["p.chg.freeze"], w["p.chg.released.net"], false)
		case r.step("power.source-off") != nil:
			// A machine that went back after its cutover: the source was
			// shut down, so nothing is held on it, though no release was
			// recorded (the lab, release 141, said "look").
			add("p.w.src", w["p.chg.freeze"], w["p.chg.released.off"], false)
		default:
			add("p.w.src", w["p.chg.freeze"], w["p.chg.notsaid"], true)
		}
	}
	if r.step("source.vss") != nil {
		add("p.w.src", w["p.chg.vss"], "—", false)
	}
	if len(r.SvcStopped) > 0 {
		if len(r.SvcLeftStop) > 0 {
			add("p.w.src", c.f("p.chg.svc", strings.Join(r.SvcStopped, ", ")), c.f("p.chg.svc.left", strings.Join(r.SvcLeftStop, ", ")), true)
		} else {
			add("p.w.src", c.f("p.chg.svc", strings.Join(r.SvcStopped, ", ")), "—", false)
		}
	}
	// A source off already was not shut down by hcimig; one that runs the
	// boot image has no cards to disable, and an image file is no machine.
	// Of a cutover that waits, was given up or was undone: what the record
	// says was done, and what became of it.
	if (r.Done || r.SrcHeld != "" || r.step("power.source-off") != nil) && !r.wasOff() && r.SrcIdle != "file" {
		still, net := w["p.chg.off.still"], w["p.chg.netoff.still"]
		switch {
		case !r.Done:
			still = c.sourceNow(r)
			net = still
		case r.OldLater.Found != "":
			still = c.sourceNow(r)
		case r.toldOff():
			still = w["p.chg.off.look"]
		}
		switch a := r.after(); {
		case a == "shutdown" && r.SrcCut != nil:
			add("p.w.src", w["p.chg.cut"], still, true)
		case a == "shutdown":
			add("p.w.src", w["p.chg.off"], still, true)
		case a == "disconnect" && r.SrcIdle == "":
			add("p.w.src", w["p.chg.netoff"], net, true)
		}
	}
	if o := &r.OldLater; r.Done && o.Shut {
		add("p.w.src", c.f("p.chg.shut", joinComma(c.short(o.Off), o.By)), w["p.chg.off.still"], true)
	}
	switch {
	case r.step("cleanup.agent") != nil:
		add("p.w.src", w["p.chg.agent.gone"], w["p.chg.gone"], false)
	case r.HasAgent && r.KeepAgent:
		add("p.w.src", w["p.chg.agent.kept"], w["p.chg.agent.still"], true)
	}
	if len(p.Changes) == 0 {
		add("p.w.src", w["p.chg.nothing"], "", false)
	}
	for _, a := range p.Adapt {
		add("p.w.copied", a, w["p.chg.innew"], false)
	}
	if r.step("tools.load") != nil {
		add("p.w.newvm", w["s.tools.load"], "—", false)
	}
	if h := r.Handoff; h != nil && len(h.New.Carried) > 0 {
		add("p.w.newvm", c.f("p.chg.carried", strings.Join(h.New.Carried, " · ")), w["yes"], false)
	}
}

// options: what was chosen, and what the record says happened.
func (c reportCtx) options(p *reportPage) {
	r, w := p.M, c.w
	add := func(o, chosen, what string) { p.Opts = append(p.Opts, reportOptRow{w[o], chosen, what}) }
	at := func(step string) string {
		if s := r.step(step); s != nil {
			return c.clock(s.At)
		}
		return ""
	}
	add("schedule", p.ScheduleText(), c.f("p.opt.copies", r.copiesMade()))
	what := ""
	if t := at("source.freeze"); t != "" {
		what = c.f("p.opt.at", t)
	}
	if r.PausedSecs > 0 {
		what = joinDot(what, c.f("p.opt.paused", durWords(r.PausedSecs, w)))
	}
	add("freeze", p.FreezeText(), what)
	if s := p.ShadowText(); s != "" {
		add("shadow", s, "")
	}
	if len(r.StopSvc) > 0 {
		what = ""
		if r.SvcHeard {
			what = c.f("p.svc.stopped", orText(strings.Join(r.SvcStopped, ", "), "—"))
		}
		add("stopsvc", strings.Join(r.StopSvc, ", "), what)
	}
	what = ""
	if off := r.offFirst(); off != "" {
		what = w["p.opt.offfirst"]
	} else if t := at("power.source-off"); t != "" {
		what = c.f("p.opt.at", t)
	}
	if r.SrcCut != nil {
		what = joinDot(what, w["p.opt.cut"])
	}
	chosen := w["after."+r.after()]
	if r.wasOff() {
		chosen, what = orText(w["after."+r.after()+".off"], chosen), w["p.opt.wasoff"]
	}
	add("shutdown", chosen, what)
	what = ""
	if t := at("power.dest-on"); t != "" {
		what = c.f("p.opt.at", t)
	}
	if r.FoundOff && !r.Start {
		what = w["p.opt.srcoff"]
	}
	add("start", p.YN(r.Start), what)
	add("keepmac", p.YN(r.KeepMAC), "")
	if r.KeepUUID {
		what = r.NewUUID
		if r.UUIDLeft != "" {
			what = w["p.opt.uuid."+r.UUIDLeft]
		}
		if len(r.NewSerials) > 0 {
			what += "; " + c.f("p.opt.serials", strings.Join(r.NewSerials, ", "))
		}
		add("keepuuid", p.YN(true), what)
	}
	if r.HasAgent {
		what = ""
		if t := at("cleanup.agent"); t != "" {
			what = c.f("p.opt.at", t)
		}
		add("agent", p.YN(!r.KeepAgent), what)
	}
	if r.AddrMode != "" {
		add("p.opt.addr", w["p.opt.addr."+r.AddrMode], "")
	}
	if !r.Verified.IsZero() {
		add("verified", c.full(r.Verified), fmt.Sprintf("%s %s, %s %s", transfer.Human(r.VerifyCompared), w["verifycompared"], w["verifyrepaired"], transfer.Human(r.VerifyRepaired)))
	}
	if r.Done {
		what = ""
		if r.StartedBy != "" {
			what = c.f("p.by", whoText(r.StartedBy, w))
		}
		add("cutoverat", c.full(r.CutoverAt), what)
	}
}

// ---------------------------------------------------------------------------
// The first page of a report of many machines

// reportSumRow is one machine in the list of a report.
// box: a physical machine as a list of equipment names it, and the asset number of any.
func (c reportCtx) box(s HandoffSource) string {
	l := []string{s.machine()}
	if s.Serial != "" {
		l = append(l, c.f("p.s.serial", s.Serial))
	}
	if s.Asset != "" {
		l = append(l, c.f("p.s.asset", s.Asset))
	}
	return joinDot(l...)
}

type reportSumRow struct {
	ID, Name, Sub    string
	K, Word, Note    string
	From, To         string
	Box              string // a physical machine by maker, model, serial and asset number
	At, Took, SrcNow string
	Full             bool // its own page follows
	rank             int
	at               time.Time
}

type reportCount struct {
	N       int
	K, Word string
	Sub     string
}

type reportSummary struct {
	Kind, Name string // wave | group | all, and the wave's or group's name
	Eyebrow    string
	K, Pill    string
	H, P       string
	N          int
	Counts     []reportCount
	Nums       string // Counts as a sentence, for the Excel file
	Needs      []reportNeed
	MoreNeeds  int
	Tiles      []reportTile
	Tags       []reportKV
	Todo       []reportTodoLine
	Ticked     []reportTodoLine
	Notes      []string // advice that holds for every machine
	Rows       []reportSumRow
	FullCap    int // machines that are not closed and have no page of their own here
}

// reportFullMax: the pages of machines that are not closed in a report that
// was not asked for in full. The others are in the list, and each has its
// own report.
const reportFullMax = 200

// reportNamed: how many machines a point on the first page names; more are counted.
const reportNamed = 6

// problem: what holds up a machine that is not cut over, in the report's language.
func (c reportCtx) problem(r *reportMachine) string {
	return orText(c.causeSaid(r.cause), r.Problem)
}

// causeSaid: a cause of the list of machines in the report's own words; English is
// causeText.
func (c reportCtx) causeSaid(key string) string {
	if key == "" {
		return ""
	}
	p := causeParts(key)
	k := "cs." + strings.TrimPrefix(p.Key, "cause.")
	if p.Args["destination"] == "manual" { // a VM that a person made: that destination has no name of its own
		k += ".manual"
	}
	s := c.w[k]
	if s == "" {
		return causeText(key)
	}
	for a, v := range p.Args {
		if a == "step" { // the report has its own words for the steps of a cutover
			v = orText(c.w["s."+v], stepWords(v))
		}
		s = strings.ReplaceAll(s, "{"+a+"}", v)
	}
	return s
}

// summary builds the first page and the list, and says which machines get
// a block of their own: all of them, or in a brief report those on which
// something was found or that stopped on something. What is open on many
// machines alike (nothing has confirmed yet that they are up, a first backup)
// is said once, with the machines.
func (c reportCtx) summary(ms []*reportMachine, opt reportOptions) *reportSummary {
	w := c.w
	s := &reportSummary{Kind: orText(opt.Kind, "all"), Name: opt.Name, N: len(ms)}
	s.Eyebrow = w["title"] + " · " + w["p.kind."+s.Kind]
	n := map[string]int{}
	type need struct {
		k        string
		machines []string
		why      string
		n        int
	}
	needs := map[string]*need{}
	var needOrder []string
	open := c.openSum(reportNamed)
	var took []float64
	var first, last time.Time
	var bytes, wire int64
	disks, unread, leftOff, longestI := 0, 0, 0, -1
	power := 0        // physical machines that are off, and may start with the electricity
	clear := 0        // machines whose disks came from their platform without encryption
	wipe, bin := 0, 0 // physical machines; deleted VMs with a copy that may be in a recycle bin
	limits := 0       // machines with limits that their new VMs do not have
	after := map[string]int{}
	roles := map[string]int{}
	var roleOrder []string
	groups := map[string]int{}
	var groupOrder []string
	owners := map[string]int{} // at a provider: whose machines these are
	var ownerOrder []string
	full := 0
	for i, r := range ms {
		if r.Way != nil {
			clear++
		}
		if r.Handoff != nil && len(r.Handoff.Source.Limits) > 0 {
			limits++
		}
		gs := c.checks(r)
		res := resultOf(r, gs)
		k := resultKind(r, res)
		open.add(r, gs, res)
		row := reportSumRow{ID: r.ID, Name: r.Name, K: k, Word: w["p.res."+res], From: orText(c.readThrough(r), r.Source), To: r.Destination, At: "—", SrcNow: c.sourceNow(r), at: r.Created}
		if r.Pool != "" {
			row.To = joinDot("SCP", r.Tenant)
		}
		if h := r.Handoff; h != nil {
			row.Box = c.box(h.Source)
		}
		if r.AppGroup != "" {
			row.Sub = r.AppGroup + " · " + tierText(r)
			if groups[r.AppGroup] == 0 {
				groupOrder = append(groupOrder, r.AppGroup)
			}
			groups[r.AppGroup]++
		}
		if o := r.PlanOwner; o != "" {
			if owners[o] == 0 {
				ownerOrder = append(ownerOrder, o)
			}
			owners[o]++
		}
		addNeed := func(kind, title, why string) {
			nd := needs[kind+title]
			if nd == nil {
				nd = &need{k: kind, why: why}
				needs[kind+title] = nd
				needOrder = append(needOrder, kind+title)
			}
			nd.n++
			if len(nd.machines) < 6 {
				nd.machines = append(nd.machines, r.Name)
			}
			if row.Note == "" {
				row.Note = title
			}
		}
		switch {
		case res == resChecked:
			n[rsOK]++
			row.rank = 3
		case res == resPending:
			n[rsWarn]++
			row.rank = 1
		case res == resOff:
			leftOff++
			row.rank = 3
		case res == resLook:
			n[rsBad]++
			for _, g := range gs {
				for _, x := range g.Rows {
					if x.K == rsBad && row.Note == "" {
						row.Note = needTitle(w, r, x)
					}
				}
			}
		default:
			n[rsNone]++
			row.rank = 2
			row.Word, row.Note = w["p.c.none"], stateText(r, w)
			if r.Hold == "group" {
				row.Note = w["p.v.group"]
			}
			switch {
			case r.Back != nil:
				row.Word, row.Note = w["p.res.back"], ""
				addNeed(rsBad, w[backNeed(r)], "")
			case r.Hold != "" && r.Hold != "group":
				row.Word, row.Note = w["p.res.held"], ""
				addNeed(rsBad, w[r.holdNeed()], "")
			case r.failed():
				row.Word, row.Note = w["p.res.failed"], ""
				addNeed(rsBad, w["p.need.failed"], "")
				row.Note = clip(r.Detail, 140)
			case r.Problem != "":
				row.Word, row.Note = w["p.res.problem"], c.problem(r)
				addNeed(rsBad, w["p.need.problem"]+": "+row.Note, "")
			default:
				row.rank = 4
			}
		}
		if r.Done {
			row.At, row.at = c.short(r.CutoverAt), r.CutoverAt
			start := r.CutoverAt.Add(-time.Duration(r.CutoverSecs * float64(time.Second)))
			if first.IsZero() || start.Before(first) {
				first = start
			}
			if r.CutoverAt.After(last) {
				last = r.CutoverAt
			}
			if r.CutoverEnd.After(last) {
				last = r.CutoverEnd // a group's new VMs start after they waited for each other
			}
			if r.CutoverSecs > 0 {
				row.Took = c.f("p.s.took", c.dur(r.CutoverSecs))
				took = append(took, r.CutoverSecs)
				if longestI < 0 || r.CutoverSecs > ms[longestI].CutoverSecs {
					longestI = i
				}
			}
			after[r.sourceIs()]++
			if r.Physical {
				wipe++
				if r.OldLater.State == "off" {
					power++
				}
			}
			bin += len(r.Handoff.inBin())
			for _, ro := range append(append([]string(nil), r.RoleOff...), r.RoleAsk...) {
				if roles[ro] == 0 {
					roleOrder = append(roleOrder, ro)
				}
				roles[ro]++
			}
		}
		bytes += r.DiskBytes
		wire += r.Wire
		disks += len(r.Disks)
		if r.Unreadable != nil {
			unread++
		}
		row.Full = !opt.Brief || k == rsBad
		if row.Full && opt.Brief {
			if full >= reportFullMax {
				row.Full = false
				s.FullCap++
			}
			full++
		}
		s.Rows = append(s.Rows, row)
	}
	sort.SliceStable(s.Rows, func(a, b int) bool {
		if s.Rows[a].rank != s.Rows[b].rank {
			return s.Rows[a].rank < s.Rows[b].rank
		}
		return s.Rows[a].at.Before(s.Rows[b].at)
	})

	cut := n[rsOK] + n[rsWarn] + n[rsBad] + leftOff
	left := s.N - n[rsOK] - leftOff
	switch {
	case s.N == 0:
		s.K, s.Pill, s.H = rsNone, w["p.res.open"], w["none"]
	case left == 0:
		s.K, s.Pill, s.H, s.P = rsOK, w["p.res.checked"], c.f("p.s.allok", s.N), w["p.s.allok.p"]
		if leftOff > 0 {
			s.H = c.f("p.s.alloff", s.N, n[rsOK], leftOff)
		}
	default:
		s.K = rsWarn
		if n[rsBad] > 0 {
			s.K = rsBad
		}
		s.Pill = c.f("p.s.open", left, s.N)
		s.H = c.f("p.s.h", cut, s.N)
		s.Nums = c.f("p.s.p", n[rsBad], n[rsWarn], n[rsNone])
	}
	s.Counts = []reportCount{{n[rsOK], rsOK, w["p.c.ok"], w["p.c.ok.d"]}, {n[rsWarn], rsWarn, w["p.c.warn"], w["p.c.warn.d"]},
		{n[rsBad], rsBad, w["p.c.bad"], w["p.c.bad.d"]}, {n[rsNone], rsNone, w["p.c.none"], w["p.c.none.d"]}}
	if leftOff > 0 {
		s.Counts = append(s.Counts, reportCount{leftOff, rsNone, w["p.c.off"], w["p.c.off.d"]})
	}
	named := func(l []openMachine, n int, done bool) string {
		if n == cut && n > reportNamed {
			return c.f("p.s.each", n)
		}
		var names []string
		for _, x := range l {
			if (x.Done != nil) == done {
				names = append(names, x.Name)
			}
		}
		t := strings.Join(names, " · ")
		if n > len(names) {
			t = strings.TrimSpace(t + " " + c.f("p.more", n-len(names)))
		}
		return c.f("p.s.machines", n) + ": " + t
	}
	for _, g := range open.end().Points {
		switch {
		case g.Open > 0 && g.Kind != "todo":
			nd := reportNeed{K: rsBad, T: g.Text, Chips: []reportKV{{"", named(g.Machines, g.Open, false)}}}
			if g.Kind == "check" {
				nd.K, nd.Why = rsWarn, w[map[string]string{ptUp: "p.need.pending.many", ptOff: "p.need.off.many", ptHand: "p.need.hand.many"}[g.ID]]
			}
			s.Needs = append(s.Needs, nd)
		case g.Open > 0:
			l := reportTodoLine{T: g.full, Sub: named(g.Machines, g.Open, false)}
			if g.Done > 0 {
				l.Sub = c.f("p.s.partly", g.Done, g.Done+g.Open) + " · " + w["p.s.left"] + " " + l.Sub
			}
			s.Todo = append(s.Todo, l)
		default:
			s.Ticked = append(s.Ticked, reportTodoLine{T: g.Text, Done: true, By: c.f("p.s.machines", g.Done) + ": " + c.whoDone(g)})
		}
	}
	for i, key := range needOrder {
		nd := needs[key]
		if i >= 8 {
			s.MoreNeeds += nd.n
			continue
		}
		names := strings.Join(nd.machines, " · ")
		if nd.n > len(nd.machines) {
			names += " " + c.f("p.more", nd.n-len(nd.machines))
		}
		s.Needs = append(s.Needs, reportNeed{K: nd.k, T: strings.TrimPrefix(key, nd.k), Why: nd.why, Chips: []reportKV{{"", c.f("p.s.machines", nd.n) + ": " + names}}})
	}
	sort.SliceStable(s.Needs, func(a, b int) bool { return s.Needs[a].K == rsBad && s.Needs[b].K != rsBad })
	if s.K == rsOK && len(s.Todo) > 0 {
		s.P = w["p.s.allok.todo"]
	}
	if cut > 0 {
		s.Notes = c.goodToKnow()
		if power > 0 {
			s.Notes = append(s.Notes, c.f("p.n.power", power))
		}
		if wipe > 0 {
			s.Notes = append(s.Notes, c.f("p.n.wipe", wipe))
		}
		if bin > 0 {
			s.Notes = append(s.Notes, c.f("p.n.bin", bin))
		}
	}
	if limits > 0 {
		s.Notes = append(s.Notes, c.f("p.n.limits", limits))
	}
	if clear > 0 {
		s.Notes = append(s.Notes, c.f("p.n.way", clear))
	}

	ran := reportTile{K: w["p.s.ran"], V: "—", D: w["p.s.ran.none"]}
	if !first.IsZero() {
		// Clock times when the cutovers ran within one day, with that day below;
		// otherwise the figure names the days (the line under it has both).
		f, l := first.In(c.z), last.In(c.z)
		from, to, under := f.Format("15:04"), l.Format("15:04"), c.day(f)
		if under != c.day(l) {
			from, to, under = under, c.day(l), c.short(first)+" "+w["p.to"]+" "+c.short(last)
		}
		ran = reportTile{K: w["p.s.ran"], V: template.HTML(template.HTMLEscapeString(from) + "<small> " + template.HTMLEscapeString(w["p.to"]) + " </small>" +
			template.HTMLEscapeString(to)), D: under}
	}
	per := reportTile{K: w["p.s.per"], V: "—", D: w["p.s.ran.none"]}
	if len(took) > 0 {
		sort.Float64s(took)
		mid := (took[(len(took)-1)/2] + took[len(took)/2]) / 2 // of two machines, 9 s and 19 s: 14, not 19
		per = reportTile{K: w["p.s.per"], V: c.durHTML(mid), D: c.f("p.s.per.d", c.dur(took[len(took)-1]), ms[longestI].Name)}
	}
	data := reportTile{K: w["p.t.data"], V: sizeHTML(bytes), D: c.f("p.s.data.d", disks, transfer.Human(wire))}
	if unread > 0 {
		data.D += " · " + c.f("p.s.unread", unread)
	}
	off, offW, told := after["shutdown"], w["p.s.src.off"], after["told"]
	if off == 0 && told > 0 {
		off, offW, told = told, w["p.s.src.told"], 0
	}
	src := reportTile{K: w["p.s.src"], V: numHTML(fmt.Sprint(off), offW), D: c.f("p.s.src.d", after["disconnect"], after["keep"]) + c.also("p.s.src.told.d", told) + c.also("p.s.src.gone", after[afterGone]) + c.also("p.s.src.notcut", n[rsNone])}
	s.Tiles = []reportTile{ran, per, data, src}
	if len(roleOrder) > 0 {
		s.Tags = append(s.Tags, reportKV{w["roles"], countList(roleOrder, roles, 6, c)})
	}
	if len(groupOrder) > 0 {
		sort.Strings(groupOrder)
		s.Tags = append(s.Tags, reportKV{w["groups"], countList(groupOrder, groups, 6, c)})
	}
	if len(ownerOrder) > 0 {
		sort.Strings(ownerOrder)
		s.Tags = append(s.Tags, reportKV{w["x.c.owner"], countList(ownerOrder, owners, 6, c)})
	}
	return s
}

// whoDone: who ticked a point off on many machines, and when: one word where it was one
// order, else the people.
func (c reportCtx) whoDone(g *openPoint) string {
	var who []string
	first, last := time.Time{}, time.Time{}
	note, same := "", true
	for i, x := range g.Machines {
		if x.Done == nil {
			continue
		}
		if by := orText(x.By, c.w["p.person.nobody"]); !contains(who, by) {
			who = append(who, by)
		}
		if first.IsZero() || x.Done.Before(first) {
			first = *x.Done
		}
		if x.Done.After(last) {
			last = *x.Done
		}
		if i == 0 {
			note = x.Note
		}
		same = same && x.Note == note
	}
	when := c.short(first)
	if l := c.short(last); l != when {
		when += " " + c.w["p.to"] + " " + l
	}
	t := c.f("p.done.by", strings.Join(who, ", "), when)
	if same && note != "" {
		t += " · " + note
	}
	return t
}

func countList(order []string, n map[string]int, max int, c reportCtx) string {
	var l []string
	for i, k := range order {
		if i >= max {
			l = append(l, c.f("p.more", len(order)-max))
			break
		}
		l = append(l, fmt.Sprintf("%s (%d)", k, n[k]))
	}
	return strings.Join(l, " · ")
}
