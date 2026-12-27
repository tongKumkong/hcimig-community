package main

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"hcimig/internal/transfer"
)

// timeNotes: what the manager knows of a time for a cutover (GET .../cutover-time), for whoever
// plans one: when a group is finished, whether it is among the busiest hours, which jobs of the machine
// are due then, in which hours around it least changes, and the command for a better time. path: of the
// machine or the application group; again: the command that plans another time, without that time. at:
// zero is none yet. A manager of before does not say anything.
func (c *ctl) timeNotes(path string, at time.Time, again string) (out map[string]interface{}, notes []string) {
	q, chosen := "", !at.IsZero()
	if chosen {
		q = "?at=" + url.QueryEscape(at.Format(time.RFC3339))
	}
	out, err := c.call("GET", path+"/cutover-time"+q, nil)
	if n := clockNote(c.mgrClock); n != "" {
		notes = append(notes, n)
	}
	if err != nil {
		return out, notes
	}
	if f := finishNote(obj(out, "finish")); f != "" {
		notes = append(notes, f)
	}
	ch, busy := obj(out, "changes"), false
	many, seen := num(ch, "machines") > 1, fmt.Sprintf("seen by the copies of %d day(s)", num(ch, "days"))
	if n := str(ch, "unseen"); n != "" {
		seen += ", no " + map[string]string{"weekend": "weekend", "workday": "working day"}[n] + " among them"
	}
	if n := num(ch, "busy"); n > 0 && chosen {
		which := fmt.Sprintf("about %s an hour changes on it, close to its most", transfer.Human(num(ch, "bytes")))
		if many {
			which = fmt.Sprintf("%d of the %d machines are close to their busiest: %s", n, num(ch, "machines"), someOf(strs(ch, "names"), n))
		}
		line := "around that time " + which + " (" + seen + "). The last copy takes longer then"
		if obj(out, "due") == nil {
			line += ", and a backup or other work that runs ends half way on the new VM"
		}
		notes, busy = append(notes, line), true
	}
	due := out
	if !chosen {
		due = map[string]interface{}{"own_times": out["own_times"]}
	}
	notes = append(notes, dueNotes(due, "then", "take another time")...)
	l, m := obj(ch, "least"), obj(ch, "most")
	from, to := momentOf(str(l, "from")), momentOf(str(l, "to"))
	if l != nil && (at.Before(from) || !at.Before(to)) { // not one of the quiet hours already
		hours := func(from, to time.Time) string {
			return from.Format("Mon 2006-01-02 15:04") + " to " + to.Format("15:04")
		}
		line := fmt.Sprintf("least changes on it %s, about %s an hour", hours(from, to), transfer.Human(num(l, "bytes")))
		if many {
			line = fmt.Sprintf("these machines are quietest %s, when about %s an hour changes on them", hours(from, to), transfer.Human(num(l, "bytes")))
		}
		if names := strs(l, "busy"); len(names) > 0 {
			line += " (busy then all the same: " + strings.Join(names, ", ") + ")"
		}
		if !busy {
			line += fmt.Sprintf("; most changes %s, about %s an hour (%s)", hours(momentOf(str(m, "from")), momentOf(str(m, "to"))), transfer.Human(num(m, "bytes")), seen)
		}
		notes = append(notes, line)
	}
	if t := str(out, "take"); t != "" && (chosen || l != nil) {
		notes = append(notes, "a better time: "+again+" \""+momentOf(t).Format("2006-01-02 15:04")+"\"")
	}
	return out, notes
}

// finishNote: when the cutovers of several machines are finished, against the end of their window, by the
// manager's answer about them; "": it does not say.
func finishNote(f map[string]interface{}) string {
	if f == nil {
		return ""
	}
	line, late := "expected to be finished at about "+localWhen(str(f, "at")), num(f, "late_s")
	window := "the window of wave " + str(f, "wave") + " ends"
	if late > 0 {
		line += ", " + minutes(time.Duration(late)*time.Second) + " after " + window
		if by := str(f, "begin_by"); by != "" {
			line += ". To be finished in time, begin at " + localWhen(by) + " at the latest"
		} else if f["begun"] == true {
			line += ". A cutover that has begun goes on after the end of the window"
		} else {
			line += ". That window is too short for them: make it longer"
		}
		var l []string
		for _, x := range list(f, "longest") {
			l = append(l, str(x, "name")+" ("+minutes(time.Duration(num(x, "seconds"))*time.Second)+")")
		}
		if len(l) > 0 {
			line += ". The longest: " + strings.Join(l, ", ")
		}
	} else if end := str(f, "window_end"); end != "" {
		line += "; " + window + " at " + localWhen(end)
	}
	if u := obj(f, "unknown"); u != nil {
		line += ". Not counted, because how long it takes is not known yet: " + someOf(strs(u, "names"), num(u, "n"))
	}
	return line
}

// someOf: the first names of n.
func someOf(names []string, n int64) string {
	out := strings.Join(names, ", ")
	if more := int(n) - len(names); more > 0 {
		out += fmt.Sprintf(" and %d more", more)
	}
	return out
}

// dueNotes: the jobs that the machine, or several, start by themselves and that a cutover cuts into, and
// the programs whose jobs do not show, by the manager's answer about a cutover or a time for one. when:
// now or then; instead: what else can be done.
func dueNotes(r map[string]interface{}, when, instead string) (out []string) {
	if d := obj(r, "due"); d != nil {
		var l []string
		whose := "its own scheduled jobs around "
		for _, x := range list(d, "jobs") {
			one := str(x, "name")
			if on := str(x, "machine"); on != "" {
				one, whose = one+" on "+on, "scheduled jobs of these machines around "
			}
			one += " at " + momentOf(str(x, "at")).Format("15:04")
			if s := num(x, "took_s"); s > 0 {
				one += " (took " + minutes(time.Duration(s)*time.Second) + " last time)"
			}
			l = append(l, one)
		}
		out = append(out, whose+when+": "+someOf(l, int64(len(l))+num(d, "more"))+". One that the cutover cuts into is not finished on the new VM: start it there again, or "+instead)
	}
	if o := obj(r, "own_times"); o != nil {
		on := ""
		if m := obj(o, "machines"); m != nil {
			on = " on " + someOf(strs(m, "names"), num(m, "n"))
		}
		out = append(out, strings.Join(strs(o, "programs"), ", ")+on+" has jobs with times of its own. They are in its database, where hcimig does not look: check them there")
	}
	return out
}

// momentOf: a time of the manager's by this computer's clock.
func momentOf(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t.In(time.Local)
}

// planned shows what is planned for the cutover of j, and the hours in which least changes on it.
func (c *ctl) planned(j map[string]interface{}) {
	name := str(j, "name")
	out, notes := c.timeNotes("/api/jobs/"+str(j, "id"), time.Time{}, "hcimig ctl plan "+name)
	if out == nil {
		out = map[string]interface{}{}
	}
	out["planned"] = j["cutover_plan"]
	c.emit(out, func() {
		if at := str(j, "cutover_plan"); at != "" {
			fmt.Printf("the cutover of %s is planned for %s\n", name, localWhen(at))
			if v, ok := j["plan_needs"].(map[string]interface{}); ok {
				until, ends := str(v, "until"), str(v, "ends")
				switch who := map[bool]string{true: "new VM", false: "source"}[str(v, "side") == "new-vm"]; {
				case str(v, "side") == "good-copy":
					fmt.Printf("its last copy failed: it starts only after one that ends well, at the latest at %s\n", localWhen(until))
				case ends == "":
					fmt.Printf("its %s is not reporting in: it starts only when the %s does, at the latest at %s\n", who, who, localWhen(until))
				case after(ends, until):
					fmt.Printf("the copy that runs takes until about %s, and the cutover does not start by itself after %s: plan another time\n", localWhen(ends), localWhen(until))
				default:
					fmt.Printf("it starts after the copy that runs, at about %s\n", localWhen(ends))
				}
			}
		} else {
			fmt.Printf("no cutover of %s is planned: hcimig ctl plan %s \"YYYY-MM-DD HH:MM\"\n", name, name)
		}
		for _, n := range notes {
			fmt.Println(n)
		}
	})
}

// after: a is later than b, both as the manager writes times.
func after(a, b string) bool {
	x, err := time.Parse(time.RFC3339, a)
	y, err2 := time.Parse(time.RFC3339, b)
	return err == nil && err2 == nil && x.After(y)
}

// clockNote: the manager's clock is off by so much from this computer's, "" for less than five
// minutes, from which the console says it too. Which of the two is wrong ctl cannot know.
func clockNote(off time.Duration) string {
	how := "ahead of"
	if off < 0 {
		off, how = -off, "behind"
	}
	if off = off.Round(time.Minute); off < 5*time.Minute {
		return ""
	}
	return fmt.Sprintf("the manager's clock is %s %s this computer's, and one of the two is wrong. The manager goes by its own: correct it before you plan by the clock",
		strings.TrimSuffix(strings.Replace(off.String(), "h", " h ", 1), "m0s")+" min", how)
}

// noteTime says it before the order to plan a cutover for at.
func (c *ctl) noteTime(path string, at time.Time, again string) {
	_, notes := c.timeNotes(path, at, again)
	for _, n := range notes {
		fmt.Fprintln(os.Stderr, "note:", n)
	}
}
