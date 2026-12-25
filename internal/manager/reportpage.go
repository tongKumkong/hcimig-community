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
	"sort"
	"strings"
	"time"

	"hcimig/internal/addrlook"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

const (
	rsOK   = "ok"
	rsWarn = "warn"
	rsBad  = "bad"
	rsNone = "none"

	// The results of a machine that is cut over (the CSV's "result"); one
	// that is not has its state there, as before.
	resChecked = "checked"
	resPending = "not-checked-yet"
	resLook    = "needs-a-look"
	resBack    = "went-back" // a person took the machine back to its source after the cutover
)

// reportRow is one statement of "What was checked".
type reportRow struct {
	Key string // which statement (copy, source, adapt, addr, started, ...)
	K   string // ok | warn | bad | none
	Q   string // the statement
	Ev  string // what it rests on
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
	return t.In(c.z).Format("2006-01-02 15:04")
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
	if step == "power.source-off" && r.after() == "disconnect" {
		step += ".net"
	}
	return w["s."+step]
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
	if r.step("power.source-wasoff") != nil {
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
	if r.HoldLate {
		return "p.need.hold.source.late"
	}
	return "p.need.hold." + r.Hold
}

func (r *reportMachine) finalCopy() *reportCopy {
	for i := len(r.Copies) - 1; i >= 0; i-- {
		if r.Copies[i].Final && r.Copies[i].Result == "ok" {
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
	switch fc := r.finalCopy(); {
	case r.Unreadable != nil:
		ev := c.f("p.copy.unread", unreadableAmount(r.Unreadable.Bytes))
		if r.Unreadable.Accepted {
			ev += " " + w["p.copy.unread.ok"]
		}
		cp = append(cp, row("copy", rsBad, ev))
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
			if r.Verified.IsZero() {
				// It rests on the source's record of what was written, and
				// nothing compared the rest after the first copy.
				k, ev = rsWarn, ev+" "+w["p.copy.onrecord"]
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
	off := r.offFirst()
	ran := r.ranAgain()
	switch {
	case !ran.IsZero() && (r.Back == nil || r.BackCutAt.IsZero()):
		cp = append(cp, row("source", rsBad, c.f("p.src.ranagain", c.clock(ran))))
	case r.RanOutside != nil && r.Done:
		cp = append(cp, row("source", rsBad, c.ranOutsideWords(r)))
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
		ev := c.f("p.src.back", w["after."+r.after()]) + " " + c.fromRecord(r.Back.Source)
		switch {
		case !ran.IsZero():
			k, ev = rsBad, c.f("p.src.ranagain", c.clock(ran))+" "+ev
		case r.RanOutside != nil:
			k, ev = rsBad, c.ranOutsideWords(r)+" "+ev
		}
		cp = append(cp, row("source", k, ev))
	case (off == "off" || off == "net-off") && r.unlookedAfterHold():
		cp = append(cp, row("source", rsWarn, w["p.src.offheld"]))
	case off == "off" && r.step("power.source-wasoff") != nil:
		cp = append(cp, row("source", rsOK, w["p.src.wasoff"]))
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
	case r.Unsure != nil && r.Unsure.Off == nil:
		k, t := rsWarn, "p.src.unsure"
		if r.Unsure.On {
			k, t = rsBad, "p.src.unsure.on"
		}
		cp = append(cp, row("source", k, c.f(t, w["after."+r.after()], c.short(r.Unsure.At))))
	case r.after() == "keep":
		since := r.FinalStart
		if r.RanOn != nil && !r.RanOn.From.IsZero() {
			since = r.RanOn.From // the end of the final copy's hold on it, measured
		}
		cp = append(cp, row("source", rsNone, c.f("p.src.keep", c.short(since))))
	case r.Done && !r.TrailRead:
		cp = append(cp, row("source", rsNone, c.f("p.src.notknown", w["after."+r.after()])))
	default:
		ev, k := c.f("p.src.after", w["after."+r.after()]), rsWarn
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
			ev = w["p.src.paused"] + " " + c.f("p.src.then", w["after."+r.after()])
		}
		cp = append(cp, row("source", k, ev))
	}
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
		if mm.Mixed() {
			k, ev = rsBad, c.f("p.moment.mixed", c.dur(float64(mm.SpanMS)/1000))
			if a := r.MomentWord; a != nil {
				ev += " " + c.f("p.moment.accepted", orText(a.AcceptedBy, "—"), c.short(*a.AcceptedAt))
			}
		}
		if mm.Again > 0 {
			ev += " " + c.f("p.moment.again", transfer.Human(mm.Again))
		}
		cp = append(cp, row(rowMoment, k, ev))
	}
	if len(r.StopSvc) > 0 {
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
			rw.K, rw.Ev = rsBad, c.f("p.role.ranagain", c.clock(ran))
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
			up = append(up, row("check", rsBad, c.f("p.up.backlook", orText(LocalTimes(r.Back.Why, c.z, time.Now()), w["p.up.look"]))))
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
		for _, k := range []string{rowStarted, rowUp, rowAnswers, rowCards, rowDisks} {
			if cr := r.Check.row(k); cr != nil {
				add(cr)
			} else {
				up = append(up, row(k, rsNone, w["p.up.norow"]))
				seen[k] = true
			}
		}
		for i := range r.Check.Rows {
			if k := r.Check.Rows[i].Key; !seen[k] && !(k == rowAddr && hasKey(safe, "addr")) && !(k == rowHook && hasKey(safe, "hook.after-cutover")) && !(k == rowLive && hasKey(cp, "live")) && !(k == rowMoment && hasKey(cp, rowMoment)) {
				add(&r.Check.Rows[i])
			}
		}
		if r.Check.State == checkLook && !hasState(up, rsBad) {
			up = append(up, row("check", rsBad, orText(c.fromRecord(r.Check.Why), w["p.up.look"])))
		}
	}
	if r.Done {
		up = append(up, row("app", rsNone, w["p.app"]))
	}
	return []reportRowGroup{{w["p.g.copy"], cp}, {w["p.g.safe"], safe}, {w["p.g.up"], up}}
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
// will start, the old platform's guest tools, the number of warnings), or that
// are no change to the copied system (display).
var adaptElsewhere = []string{"addr-probe=", "addrs=", "dhcp-addrs=", "os=", "starts=", "oldtools=", "warnings=", "display="}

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
	}
	return resPending
}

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
	}
	return resPending
}

// reportResult is the CSV's "result": checked | not-checked-yet |
// needs-a-look for a machine that is cut over, its state for one that is not.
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
	case res == resLook, r.State == "failed", r.Hold != "" && r.Hold != "group", r.Problem != "":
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

// reportTodoLine is one routine follow-up.
type reportTodoLine struct{ T, Sub string }

type reportCard struct {
	No                               int
	SrcName, SrcMAC, SrcNet          string
	NewNet, NewMAC, NewModel         string
	SrcAddrs, NewAddrs, NewAddrsFrom string
	K, Word                          string
}

type reportDiskRow struct{ Name, Size, Bus, K, Word string }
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
	W    map[string]string
	Solo bool // the report of this machine alone
	// Brief: the page of a machine in a report of several that was not
	// asked for in full: its verdict, what needs a person and the check
	// table; the figures and the rest are in its own report (lab r139: 74
	// machines made 355 A4 pages, about 5 for each machine not closed).
	Brief    bool
	Result   string
	K        string // the verdict's state
	Pill     string
	H, P     string
	Tiles    []reportTile
	Needs    []reportNeed
	Todo2    []reportTodoLine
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

// page builds one machine's page.
func (c reportCtx) page(v reportView, solo bool) *reportPage {
	r, w := v.M, c.w
	p := &reportPage{reportView: v, W: w, Solo: solo}
	p.Groups = c.checks(r)
	p.Result = resultOf(r, p.Groups)
	p.K = resultKind(r, p.Result)
	p.Legend = []reportKV{{rsOK, w["p.leg.ok"]}, {rsWarn, w["p.leg.warn"]}, {rsBad, w["p.leg.bad"]}, {rsNone, w["p.leg.none"]}}
	total, by := countRows(p.Groups)

	// What needs a person.
	for _, g := range p.Groups {
		for _, row := range g.Rows {
			if row.K != rsBad || !r.Done {
				continue // a cutover that waits or failed has one thing to do first, said below
			}
			n := reportNeed{K: rsBad, T: w["p.need."+row.Key], Why: row.Ev}
			if n.T == "" {
				n.T = row.Q
			}
			if row.Key == rowCards || row.Key == rowAnswers {
				n.Chips = c.addrChips(r)
			}
			if row.Key == "adapt" && len(r.AdaptWarn) > 0 {
				n.Why = strings.Join(r.AdaptWarn, " · ")
			}
			p.Needs = append(p.Needs, n)
		}
	}
	if r.RolesBlindNeed {
		// The system could not be looked at (encrypted), and the rule for a
		// domain controller would have changed this cutover: the person
		// decides. Said only then.
		p.Needs = append(p.Needs, reportNeed{K: rsWarn, T: w["p.need.rolesblind"], Why: c.f("p.need.rolesblind.why", r.RolesBlind)})
	}
	switch {
	case p.Result == resPending:
		why := w["p.need.pending.why"]
		if r.Check != nil && r.Check.Why != "" {
			why = r.Check.Why
		} else if r.Check == nil {
			why = w["p.up.nocheck"]
		}
		p.Needs = append(p.Needs, reportNeed{K: rsWarn, T: w["p.need.pending"], Why: why, Chips: c.addrChips(r)})
	case !r.Done && r.Back != nil:
		p.Needs = append([]reportNeed{{K: rsBad, T: w[backNeed(r)], Why: c.fromRecord(r.Back.VM + ". " + sentenceStart(r.Back.Source))}}, p.Needs...)
	case !r.Done && r.Hold != "" && r.Hold != "group":
		n := reportNeed{K: rsBad, T: w[r.holdNeed()], Why: orText(r.Detail, r.HoldText)}
		if r.Hold == "hook" && r.HoldText != "" {
			n.Chips = []reportKV{{w["p.chip.hook"], clip(r.HoldText, 160)}}
		}
		p.Needs = append([]reportNeed{n}, p.Needs...)
	case !r.Done && r.Problem != "" && r.State != "failed":
		p.Needs = append([]reportNeed{{K: rsBad, T: w["p.need.problem"], Why: r.Problem}}, p.Needs...)
	case !r.Done && r.State == "failed":
		n := reportNeed{K: rsBad, T: w["p.need.failed"], Why: r.Detail}
		if r.FailedStep != "" {
			n.Chips = []reportKV{{w["step"], r.FailedStep}}
		}
		if fc := r.lastCopyError(); fc != "" && !strings.Contains(r.Detail, fc) {
			n.Why = strings.TrimSpace(n.Why + " " + fc)
		}
		p.Needs = append([]reportNeed{n}, p.Needs...)
	}

	// The verdict: the worst state, in one sentence.
	p.Pill = w["p.res."+p.Result]
	switch {
	case p.Result == resChecked:
		p.H, p.P = w["p.v.checked"], w["p.v.checked.p"]
	case p.Result == resPending:
		p.H, p.P = w["p.v.pending"], p.Needs[len(p.Needs)-1].Why
		if !r.Start {
			p.H = w["p.v.notstarted"]
		}
	case p.Result == resLook:
		p.H = c.f("p.v.look", by[rsBad])
		if by[rsBad] == 1 {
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
	case r.State == "failed":
		p.Pill, p.H, p.P = w["p.res.failed"], w["p.v.failed"], clip(r.Detail, 300)
	case r.Problem != "":
		p.Pill, p.H, p.P = w["p.res.problem"], w["p.need.problem"], r.Problem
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
			t1.D += " · " + c.f("p.by", r.StartedBy)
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
	t2 := reportTile{K: w["copies"], V: numHTML(fmt.Sprint(len(r.Copies)), ""), D: c.f("p.t.copytime", c.dur(r.CopySeconds))}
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

	// Routine follow-ups: what r.todo knows, without what is said above or
	// what the check after the cutover has settled.
	if r.Done {
		// The cards' addresses: settled by the check, or said above as
		// something that needs a person.
		cardsOK := false
		if r.Check != nil {
			if cr := r.Check.row(rowCards); cr != nil && (cr.State == rowChecked || cr.State == rowLook) {
				cardsOK = true
			}
		}
		for _, l := range v.Todo {
			if l == w["do.warn"] || (l == w["do.ip"] && cardsOK) || strings.HasPrefix(l, strings.SplitN(w["do.idehidden"], ":", 2)[0]) ||
				l == w["do.notadapted"] || l == w["do.encrypted"] {
				continue
			}
			p.Todo2 = append(p.Todo2, reportTodoLine{T: l})
		}
		for _, role := range r.RoleAsk {
			p.Todo2 = append(p.Todo2, reportTodoLine{T: c.f("p.todo.role", role), Sub: w["p.todo.role.sub"]})
		}
		// Services stopped for the final copy are not a thing to do: the new
		// VM starts them by itself. That they stay stopped on the source is
		// said in the changes (p.chg.svc.left), with how to go back.
	}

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
		if i < len(h.New.Cards) && h.New.Cards[i].MAC != "" {
			v += " · MAC " + h.New.Cards[i].MAC
		}
		out = append(out, reportKV{c.f("p.chip.card", sc.Card), v})
	}
	return out
}

func (c reportCtx) sourceNow(r *reportMachine) string {
	switch {
	case r.Back != nil && r.Back.ByHand:
		return c.w["p.now.back.hand"]
	case r.Back != nil && r.Back.LeftOff:
		return c.w["p.now.back.leftoff"]
	case r.Back != nil:
		return c.w["p.now.back"]
	case !r.Done && srcOff(r.SrcPower):
		// As its platform last listed it (lab, 2026-12-10: "runs" for VMs
		// vCenter called powered off).
		return c.w["p.now.off"]
	case r.SrcIdle == "file":
		return c.w["p.now.file"]
	case r.SrcIdle == "boot" && (!r.Done || r.after() != "shutdown"):
		return c.w["p.now.boot"]
	case !r.Done:
		return c.w["p.now.running"]
	case r.step("power.source-wasoff") != nil:
		return c.w["p.now.wasoff"]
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

func joinDot(l ...string) string {
	var out []string
	for _, s := range l {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, " · ")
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
	kv(&p.Src, w["p.where"], joinDot(hs.Site, hs.Datacenter, hs.Cluster, hs.Host))
	kv(&p.Src, w["p.folder"], hs.Folder)
	size := fmt.Sprintf("%d CPU · %s", r.CPUs, transfer.Human(r.MemoryMB<<20))
	kv(&p.Src, w["p.size"], joinDot(size, strings.ToUpper(r.Firmware)))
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
	} else if r.Check != nil && !r.Check.Since.IsZero() {
		kv(&p.Dst, w["s.power.dest-on"], c.short(r.Check.Since))
	}
	kv(&p.Dst, w["bus"], p.BusText)
	kv(&p.Dst, w["nic"], p.NICText)
	kv(&p.Dst, w["tools"], p.ToolsText)
	kv(&p.Dst, w["oldtools"], p.OldToolsText)

	kv(&p.Tags, w["state"], p.StateText)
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
		if i < len(hs.Cards) {
			sc := hs.Cards[i]
			row.SrcName, row.SrcMAC, row.SrcNet, sa = sc.Name, sc.MAC, sc.Network, sc.Addrs
		}
		if i < len(hn.Cards) {
			nc := hn.Cards[i]
			row.NewNet, row.NewMAC, row.NewModel, na, row.NewAddrsFrom = nc.Network, nc.MAC, nc.Model, nc.Addrs, nc.AddrsFrom
			if nc.MACKept {
				kept++
			}
		}
		if len(sa) == 0 && sameAddrs(na, hs.Addrs) {
			sa = na // set in the source's system, only its card was not known
		}
		row.SrcAddrs, row.NewAddrs = strings.Join(sa, ", "), strings.Join(na, ", ")
		switch {
		case !r.Done:
		case len(na) == 0:
			row.Word = w["p.card.noreport"]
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
			row := reportDiskRow{Name: d.Name, Size: transfer.Human(d.Bytes), Bus: w[d.Bus], K: rsNone, Word: w["notyet"]}
			switch {
			case r.Unreadable != nil:
				row.K, row.Word = rsBad, w["p.disk.unread"]
			case r.Done || r.FinalOK:
				row.K, row.Word = rsOK, w["yes"]
			}
			p.DiskRows = append(p.DiskRows, row)
		}
		for _, d := range r.LeftOut {
			// Not copied, as chosen (Disks to copy): named, not left out
			// without a word (lab, 2026-12-10).
			word := w["p.disk.left"]
			if r.LeftLater[d] {
				// Added to the source after the machine was set up: nobody
				// chose to leave it out (the lab, 2026-12-11).
				word = w["p.disk.later"]
			}
			p.DiskRows = append(p.DiskRows, reportDiskRow{Name: d, K: rsNone, Word: word})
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
	for _, f := range r.Trail {
		if f.Step == "source.space" {
			continue
		}
		name := r.stepName(w, f.Step)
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
		if r.step("source.snapshot-remove") != nil {
			add("p.w.src", w["p.chg.snap"], w["p.chg.gone"], false)
		} else {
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
	if r.Done && r.step("power.source-wasoff") == nil && r.SrcIdle != "file" {
		switch a := r.after(); {
		case a == "shutdown":
			add("p.w.src", w["p.chg.off"], w["p.chg.off.still"], true)
		case a == "disconnect" && r.SrcIdle == "":
			add("p.w.src", w["p.chg.netoff"], w["p.chg.netoff.still"], true)
		}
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
	add("schedule", p.ScheduleText(), c.f("p.opt.copies", len(r.Copies)))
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
	add("shutdown", w["after."+r.after()], what)
	what = ""
	if t := at("power.dest-on"); t != "" {
		what = c.f("p.opt.at", t)
	}
	add("start", p.YN(r.Start), what)
	add("keepmac", p.YN(r.KeepMAC), "")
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
		add("verified", reportTime(r.Verified.In(c.z)), fmt.Sprintf("%s %s, %s %s", transfer.Human(r.VerifyCompared), w["verifycompared"], w["verifyrepaired"], transfer.Human(r.VerifyRepaired)))
	}
	if r.Done {
		what = ""
		if r.StartedBy != "" {
			what = c.f("p.by", r.StartedBy)
		}
		add("cutoverat", reportTime(r.CutoverAt.In(c.z)), what)
	}
}

// ---------------------------------------------------------------------------
// The first page of a report of many machines

// reportSumRow is one machine in the list of a report.
type reportSumRow struct {
	ID, Name, Sub    string
	K, Word, Note    string
	From, To         string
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
	Needs      []reportNeed
	MoreNeeds  int
	Tiles      []reportTile
	Tags       []reportKV
	Todo       []reportTodoLine
	Rows       []reportSumRow
	FullCap    int // machines that are not closed and have no page of their own here
}

// reportFullMax: the pages of machines that are not closed in a report that
// was not asked for in full. The others are in the list, and each has its
// own report.
const reportFullMax = 200

// reportTodoMax: the things left to do that the page to sign lists by
// name; more are counted in one line.
const reportTodoMax = 4

// summary builds the first page and the list, and says which machines get
// a page of their own: all of them, or in a brief report those that are cut
// over and not closed, or that stopped on something.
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
	todo := map[string]int{}
	var todoOrder []string
	var took []float64
	var first, last time.Time
	var bytes, wire int64
	disks, unread, longestI := 0, 0, -1
	after := map[string]int{}
	roles := map[string]int{}
	var roleOrder []string
	groups := map[string]int{}
	var groupOrder []string
	full := 0
	for i, r := range ms {
		gs := c.checks(r)
		res := resultOf(r, gs)
		k := resultKind(r, res)
		row := reportSumRow{ID: r.ID, Name: r.Name, K: k, Word: w["p.res."+res], From: orText(c.readThrough(r), r.Source), To: r.Destination, At: "—", SrcNow: c.sourceNow(r), at: r.Created}
		if r.Pool != "" {
			row.To = joinDot("SCP", r.Tenant)
		}
		if r.AppGroup != "" {
			row.Sub = r.AppGroup + " · " + tierText(r)
			if groups[r.AppGroup] == 0 {
				groupOrder = append(groupOrder, r.AppGroup)
			}
			groups[r.AppGroup]++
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
			why := w["p.need.pending.why"]
			if r.Check == nil {
				why = w["p.up.nocheck"]
			}
			addNeed(rsWarn, w["p.need.pending"], why)
		case res == resLook:
			n[rsBad]++
			for _, g := range gs {
				for _, x := range g.Rows {
					if x.K == rsBad {
						addNeed(rsBad, orText(w["p.need."+x.Key], x.Q), "")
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
			case r.State == "failed":
				row.Word, row.Note = w["p.res.failed"], ""
				addNeed(rsBad, w["p.need.failed"], "")
				row.Note = clip(r.Detail, 140)
			case r.Problem != "":
				row.Word, row.Note = w["p.res.problem"], r.Problem
				addNeed(rsBad, w["p.need.problem"]+": "+r.Problem, "")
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
			after[r.after()]++
			for _, l := range r.todo(w) {
				if l == w["do.warn"] || l == w[r.sourceTodo()] {
					continue // said for the machines they are about
				}
				if todo[l] == 0 {
					todoOrder = append(todoOrder, l)
				}
				todo[l]++
			}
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
		row.Full = !opt.Brief || k == rsBad || k == rsWarn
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

	cut := n[rsOK] + n[rsWarn] + n[rsBad]
	open := s.N - n[rsOK]
	switch {
	case s.N == 0:
		s.K, s.Pill, s.H = rsNone, w["p.res.open"], w["none"]
	case open == 0:
		s.K, s.Pill, s.H, s.P = rsOK, w["p.res.checked"], c.f("p.s.allok", s.N), w["p.s.allok.p"]
	default:
		s.K = rsWarn
		if n[rsBad] > 0 {
			s.K = rsBad
		}
		s.Pill = c.f("p.s.open", open, s.N)
		s.H = c.f("p.s.h", cut, s.N)
		s.P = c.f("p.s.p", n[rsBad], n[rsWarn], n[rsNone])
	}
	s.Counts = []reportCount{{n[rsOK], rsOK, w["p.c.ok"], w["p.c.ok.d"]}, {n[rsWarn], rsWarn, w["p.c.warn"], w["p.c.warn.d"]},
		{n[rsBad], rsBad, w["p.c.bad"], w["p.c.bad.d"]}, {n[rsNone], rsNone, w["p.c.none"], w["p.c.none.d"]}}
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
		s.Needs = append(s.Needs, reportNeed{K: nd.k, T: strings.TrimPrefix(key, nd.k), Why: nd.why, Chips: []reportKV{{c.f("p.s.machines", nd.n), names}}})
	}
	sort.SliceStable(s.Needs, func(a, b int) bool { return s.Needs[a].K == rsBad && s.Needs[b].K != rsBad })

	ran := reportTile{K: w["p.s.ran"], V: "—", D: w["p.s.ran.none"]}
	if !first.IsZero() {
		// Clock times alone only when the cutovers ran within one day;
		// otherwise the figure names the days (the line under it has both).
		f, l := first.In(c.z), last.In(c.z)
		layout := "15:04"
		if f.Format("2006-01-02") != l.Format("2006-01-02") {
			layout = "2006-01-02"
		}
		ran = reportTile{K: w["p.s.ran"], V: template.HTML(template.HTMLEscapeString(f.Format(layout)) + "<small> " + template.HTMLEscapeString(w["p.to"]) + " </small>" +
			template.HTMLEscapeString(l.Format(layout))), D: c.short(first) + " " + w["p.to"] + " " + c.short(last)}
	}
	per := reportTile{K: w["p.s.per"], V: "—", D: w["p.s.ran.none"]}
	if len(took) > 0 {
		sort.Float64s(took)
		per = reportTile{K: w["p.s.per"], V: c.durHTML(took[len(took)/2]), D: c.f("p.s.per.d", c.dur(took[len(took)-1]), ms[longestI].Name)}
	}
	data := reportTile{K: w["p.t.data"], V: sizeHTML(bytes), D: c.f("p.s.data.d", disks, transfer.Human(wire))}
	if unread > 0 {
		data.D += " · " + c.f("p.s.unread", unread)
	}
	src := reportTile{K: w["p.s.src"], V: numHTML(fmt.Sprint(after["shutdown"]), w["p.s.src.off"]), D: c.f("p.s.src.d", after["disconnect"], after["keep"])}
	s.Tiles = []reportTile{ran, per, data, src}
	if len(roleOrder) > 0 {
		s.Tags = append(s.Tags, reportKV{w["roles"], countList(roleOrder, roles, 6, c)})
	}
	if len(groupOrder) > 0 {
		sort.Strings(groupOrder)
		s.Tags = append(s.Tags, reportKV{w["groups"], countList(groupOrder, groups, 6, c)})
	}
	// The page to sign holds the things left to do on the most machines;
	// the others are counted in one line (each is in its machines' own
	// reports).
	sort.SliceStable(todoOrder, func(a, b int) bool { return todo[todoOrder[a]] > todo[todoOrder[b]] })
	for i, l := range todoOrder {
		if i >= reportTodoMax {
			s.Todo = append(s.Todo, reportTodoLine{T: c.f("p.s.todo.more", len(todoOrder)-reportTodoMax), Sub: w["p.s.todo.more.d"]})
			break
		}
		s.Todo = append(s.Todo, reportTodoLine{T: l, Sub: c.f("p.s.machines", todo[l])})
	}
	if cut > 0 {
		s.Todo = append(s.Todo, reportTodoLine{T: w["p.s.todo.source"], Sub: c.f("p.s.src.all", after["shutdown"], after["disconnect"], after["keep"])},
			reportTodoLine{T: w["p.s.todo.app"], Sub: w["p.app"]})
	}
	return s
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
