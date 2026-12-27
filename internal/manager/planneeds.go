package manager

// A planned cutover starts by itself: so said its page, the message half an hour before
// and "hcimig ctl plan", also of a machine whose source had been switched off in the
// meantime (lab, 2026-12-27: off since 20:24, and told at 20:25 that its cutover is
// planned for 20:55). It starts only when that machine reports in again. Somebody can see
// to it while there is time, and has to be told so. The same of a copy that runs beyond that
// time, as after a restart of the source that lost the record of what was written: the
// cutover waits for it, and is dropped where that takes longer than an hour.

import (
	"strings"
	"time"
)

// planNeeds: what a planned cutover waits for if things stay as they are, and until when it
// still starts by itself.
type planNeeds struct {
	Side  string     `json:"side"` // needsSource | needsVM | needsCopy | needsGood
	Until time.Time  `json:"until"`
	Ends  *time.Time `json:"ends,omitempty"` // of needsCopy: about when the copy that runs is over
}

const (
	needsSource = "source"
	needsVM     = "new-vm"
	needsCopy   = "copy"      // it runs beyond the time
	needsGood   = "good-copy" // the last one failed
)

// late: the copy is over too late for the cutover.
func (v *planNeeds) late() bool { return v.Ends != nil && v.Ends.After(v.Until) }

// endsEvery: so round is the end of a copy said. What it still takes is a little different at every look.
const endsEvery = 5 * time.Minute

// planNeedsOf: nil where nothing of that kind is in its way, and where no time is planned. A source
// that was put back needs more than to report in, and so does a machine that is paused: their own
// words say it. m.mu held.
func (m *Manager) planNeedsOf(j *Job) *planNeeds {
	at := m.plannedAt(j)
	if at == nil || at.IsZero() || j.Paused || j.State == "done" || j.State == "cutover" || j.ThenCutover || m.srcPutBack(j) {
		return nil
	}
	v := &planNeeds{Side: needsSource}
	switch side, _ := m.silentSide(j); side {
	case "rcv-offline":
		v.Side = needsVM
	case "":
		if j.State == "failed" {
			v.Side = needsGood
			break
		}
		now := m.now()
		left := time.Duration(j.leftS(now)) * time.Second
		if left == 0 || !now.Add(left).After(*at) {
			return nil
		}
		ends := now.Add(left + endsEvery - time.Second).Truncate(endsEvery).UTC()
		v.Side, v.Ends = needsCopy, &ends
	}
	_, _, _, by := m.inTheWay(j)
	v.Until = by.UTC()
	return v
}

// startAway: the machines of a message about planned cutovers that do not begin at their time as
// things are now: whose source (src) or new VM (vm) does not report in, whose last copy failed (bad),
// and whose copy runs beyond that time, so that they begin after it (runs) or not at all (late).
type startAway struct {
	src, vm, bad, runs, late []string
	runsTo, lateTo           time.Time // about when the last of these copies is over
	until                    time.Time // the first of them does not start by itself after that
}

func (a *startAway) add(name string, v *planNeeds) {
	switch {
	case v.Side == needsSource:
		a.src = append(a.src, name)
	case v.Side == needsVM:
		a.vm = append(a.vm, name)
	case v.Side == needsGood:
		a.bad = append(a.bad, name)
	case v.late():
		if a.late = append(a.late, name); v.Ends.After(a.lateTo) {
			a.lateTo = *v.Ends
		}
	default:
		if a.runs = append(a.runs, name); v.Ends.After(a.runsTo) {
			a.runsTo = *v.Ends
		}
	}
	if a.until.IsZero() || v.Until.Before(a.until) {
		a.until = v.Until
	}
}

func (a *startAway) silent() int  { return len(a.src) + len(a.vm) }
func (a *startAway) copying() int { return len(a.runs) + len(a.late) }

// text goes on from "its cutover is planned for 22:00": of one machine, of an application group,
// which starts whole or not at all, or of some of several. more: something else was said of it
// already. clock says a time as the message does.
func (a *startAway) text(one, group, more bool, clock func(time.Time) string) string {
	it, by := "It", clock(a.until)
	if group {
		it = "The group"
	}
	var say []string
	if n := a.silent(); n > 0 {
		what := []string{}
		for _, x := range []struct {
			side string
			of   []string
		}{{"source", a.src}, {"new VM", a.vm}} {
			if one && len(x.of) > 0 {
				what = append(what, "its "+x.side)
			} else if len(x.of) > 0 {
				what = append(what, "the "+x.side+" of "+namesOf(x.of))
			}
		}
		starts := it + " starts only when " + plural(n, "that one does", "they do")
		if !one && !group {
			starts = plural(n, "That machine starts only when it does", "Each of these starts only when its own does")
		}
		say = append(say, strings.Join(what, " and ")+" "+plural(n, "is", "are")+" not reporting in. "+starts+", at the latest at "+by)
	}
	if n := len(a.bad); n > 0 {
		s := "its last copy failed. " + it + " starts"
		switch {
		case !one:
			s = "the last " + plural(n, "copy of ", "copies of ") + namesOf(a.bad) + " failed. "
			if group {
				s += it + " starts"
			} else {
				s += plural(n, "That machine starts", "Each of these starts")
			}
		}
		say = append(say, s+" only after "+map[bool]string{true: "one of each", false: "one"}[group && n > 1]+" that ends well, at the latest at "+by)
	}
	for _, x := range []struct {
		of        []string
		ends      time.Time
		one, many string
	}{{a.runs, a.runsTo, " starts after it", " starts after its own"}, {a.late, a.lateTo, " does not start by itself after " + by + ": plan another time", ""}} {
		if len(x.of) == 0 {
			continue
		}
		whose, who, then := " of "+namesOf(x.of), "That machine", x.one
		switch {
		case one:
			whose, who = "", "The cutover"
		case group:
			who = it
		case len(x.of) > 1:
			if who = "Each of these"; x.many != "" {
				then = x.many
			}
		}
		say = append(say, plural(len(x.of), "the copy"+whose+" that runs takes", "the copies"+whose+" that run take")+" until about "+clock(x.ends)+". "+who+then)
	}
	out := ""
	for i, s := range say {
		if i == 0 && !more && (one || group) {
			out += ", but " + s
		} else {
			out += ". " + sentenceStart(s)
		}
	}
	return out
}
