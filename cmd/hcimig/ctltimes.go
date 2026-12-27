package main

// hcimig ctl times: how fast copies go, and when (/api/times). The words for it are those of
// --times too, for a machine that is set up (create, batch, list apply) or changed (act
// settings).

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/manager"
)

var (
	timesDays  = regexp.MustCompile(`^(mon|tue|wed|thu|fri|sat|sun)([-,](mon|tue|wed|thu|fri|sat|sun))*$`)
	timesClock = regexp.MustCompile(`^(\d{1,2}:\d{2})-(\d{1,2}:\d{2})$`)
)

const timesForm = `give auto, full, limit <Mbit/s>, none or off, or rows such as "mon-fri 08:00-18:00 limit 50" and "sat,sun full", and "rest none" for the time that no row names (hcimig ctl help times)`

// timesSaid reads a setting from its words: rows of days, times or both with what holds then,
// and what holds in the rest of the time. nil: "off".
func timesSaid(said string) (*manager.Times, error) {
	words := strings.FieldsFunc(strings.ToLower(said), func(r rune) bool { return r == ' ' || r == ';' })
	if len(words) == 1 && words[0] == "off" {
		return nil, nil
	}
	t, whole := &manager.Times{}, manager.TimeRow{From: "00:00", To: "24:00"}
	row, named, rest := whole, false, false // named: the row has days or times
	for i := 0; i < len(words); i++ {
		w := words[i]
		clock := timesClock.FindStringSubmatch(w)
		switch {
		case w == "rest" && !named:
			continue
		case timesDays.MatchString(w):
			row.Days, named = daysSaid(w), true
			continue
		case clock != nil:
			row.From, row.To, named = clock[1], clock[2], true
			continue
		case w == "limit" && i+1 < len(words):
			i++
			n, err := strconv.Atoi(words[i])
			if err != nil {
				return nil, fmt.Errorf("limit: %q is no number of Mbit/s", words[i])
			}
			row.Do, row.Mbps = w, n
		case w == "auto" || w == "full" || w == "none":
			row.Do = w
		default:
			return nil, fmt.Errorf("%q: %s", w, timesForm)
		}
		switch {
		case named:
			t.Rows = append(t.Rows, row)
		case rest:
			return nil, fmt.Errorf("%q: what holds in the rest of the time is said twice", w)
		default:
			rest, t.Rest, t.Mbps = true, row.Do, row.Mbps
		}
		row, named = whole, false
	}
	if named || len(t.Rows) == 0 && !rest {
		return nil, fmt.Errorf("%s", timesForm)
	}
	return t, nil
}

// daysSaid: the days of "mon-fri" or "mon-wed,sat".
func daysSaid(s string) (days []string) {
	week := []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	at := func(day string) int {
		for i, d := range week {
			if d == day {
				return i
			}
		}
		return 0
	}
	for _, p := range splitList(s) {
		ends := strings.Split(p, "-")
		for i := at(ends[0]); ; i = (i + 1) % 7 {
			days = append(days, week[i])
			if week[i] == ends[len(ends)-1] {
				break
			}
		}
	}
	return days
}

// addTimes puts --times and --start-at into a machine's set-up or settings. A machine that is set up
// with a start time is started: else nothing would make its new VM, and the time would pass.
func addTimes(to map[string]interface{}, times, startAt string) {
	if times != "" {
		t, err := timesSaid(times)
		if err != nil {
			fatal("--times: %v", err)
		}
		to["times"] = t
	}
	switch startAt {
	case "":
	case "now":
		to["first_copy_at"] = nil
	default:
		at, err := timeSaid(startAt)
		if err != nil {
			fatal("--start-at: %v, or now", err)
		}
		to["first_copy_at"] = at
		if _, new := to["auto_start"]; new {
			to["auto_start"] = true
		}
	}
}

// timeSaid reads a time that a person gives, by this computer's clock.
func timeSaid(s string) (at time.Time, err error) {
	for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", time.RFC3339} {
		if at, err = time.ParseInLocation(layout, s, time.Local); err == nil {
			return at, nil
		}
	}
	return at, fmt.Errorf("give the time as \"2006-01-02 15:04\" (local time)")
}

// times runs "hcimig ctl times [WHAT]": kind and name say for whom (all: ""), job for which
// machine.
func (c *ctl) times(pos []string, kind, name string, job map[string]interface{}) {
	defer func() {
		if n := clockNote(c.mgrClock); n != "" {
			fmt.Fprintln(os.Stderr, "note:", n)
		}
	}()
	set, body := len(pos) > 0, map[string]interface{}{"for": kind, "name": name}
	if set {
		t, err := timesSaid(strings.Join(pos, " "))
		if err != nil {
			fatal("times: %v", err)
		}
		body["times"] = t
	}
	call := func(method, path string, body interface{}) map[string]interface{} {
		out, err := c.call(method, path, body)
		if err != nil {
			fatal("%v", err)
		}
		return out
	}
	if job != nil {
		id := str(job, "id")
		if set {
			arg, _ := json.Marshal(map[string]interface{}{"times": body["times"]})
			call("POST", "/api/jobs/"+id+"/settings?arg="+queryEscape(string(arg)), nil)
			job = call("GET", "/api/jobs/"+id, nil)
		}
		holds := call("POST", "/api/times/ask", map[string]interface{}{"job": id, "times": job["times"], "first_copy_at": job["first_copy_at"]})
		c.emit(map[string]interface{}{"times": job["times"], "speed_now": job["speed_now"], "first_copy": holds["first_copy"], "holds": holds["holds"]}, func() {
			for _, l := range append(timesOfJob(job), timesHeld(holds)...) {
				fmt.Println(l)
			}
		})
		return
	}
	var out map[string]interface{}
	if set {
		out = call("POST", "/api/times", body)
	} else {
		out = call("GET", "/api/times", nil)
	}
	c.emit(out, func() {
		for _, l := range timesLines(out) {
			fmt.Println(l)
		}
	})
}

// timesOf: a setting in an answer.
func timesOf(v interface{}) *manager.Times {
	var t *manager.Times
	b, _ := json.Marshal(v)
	json.Unmarshal(b, &t)
	return t
}

// timesWhose names those that a setting is for.
func timesWhose(o map[string]interface{}) string {
	switch n := str(o, "name"); str(o, "for") {
	case "machine":
		return "this machine"
	case "source":
		return "source " + n
	case "site":
		return "the machines with an agent at " + n
	case "destination":
		return "destination " + n
	case "wave":
		return "wave " + n
	}
	return "all copies"
}

// timesNow says what holds at the moment, and until when.
func timesNow(do string, mbps int64, until string) string {
	s := map[string]string{"auto": "automatic", "full": "full speed", "none": "no copies", "limit": fmt.Sprintf("at most %d Mbit/s", mbps)}[do]
	if t := localTime(until); t != "" {
		s += " until " + t
	}
	return s
}

// timesLines: what is set, and the times without copies that would do.
func timesLines(out map[string]interface{}) (lines []string) {
	all := list(out, "times")
	for _, o := range all {
		l := timesWhose(o) + ": " + timesOf(o["times"]).Words() + ". Now: " + timesNow(str(o, "now"), num(o, "now_mbps"), str(o, "until"))
		if n := num(o, "copies"); n == 1 {
			l += fmt.Sprintf("; one copy runs, at %v Mbit/s", o["uses_mbps"])
		} else if n > 1 {
			l += fmt.Sprintf("; %d copies run, together %v Mbit/s", n, o["uses_mbps"])
		}
		lines = append(lines, l)
	}
	own := num(out, "machines")
	if len(all) == 0 && own == 0 {
		lines = append(lines, "nothing is set: copies run at any time, and give way by themselves to the programs of their source, to its storage and to what else goes over a line to another site")
	}
	if own > 0 {
		lines = append(lines, fmt.Sprintf("%d machine(s) with a setting of their own: hcimig ctl times --job <job> shows it", own))
	}
	for _, p := range list(out, "places") {
		lines = append(lines, fmt.Sprintf("%d machine(s) with an agent report from another site: for them alone add --site %s", num(p, "machines"), str(p, "name")))
	}
	for _, s := range list(out, "seen") {
		where, flag := "", ""
		if n := str(s, "connection"); n != "" {
			where, flag = " of "+n, " --connection "+n
		}
		lines = append(lines, fmt.Sprintf("On %d machine(s)%s another program, such as a backup, was at work between %s and %s, on %d different days. To keep copies out of these hours: hcimig ctl times %s-%s none%s",
			num(s, "machines"), where, str(s, "from"), str(s, "to"), num(s, "days"), str(s, "from"), str(s, "to"), flag))
	}
	return lines
}

// timesOfJob: what a machine has of its own, and how fast its copies may go now.
func timesOfJob(j map[string]interface{}) (lines []string) {
	if t := timesOf(j["times"]); t != nil {
		lines = append(lines, "times and speed of this machine: "+t.Words())
	}
	if at := localTime(str(j, "first_copy_at")); at != "" {
		lines = append(lines, fmt.Sprintf("its first copy does not begin before %s (at once: hcimig ctl sync %s now)", at, str(j, "name")))
	}
	n, ok := j["speed_now"].(map[string]interface{})
	if !ok {
		return lines
	}
	l := "speed now: " + timesNow(str(n, "do"), num(n, "mbps"), str(n, "until"))
	if by := timesWhose(n); by != "this machine" {
		l += ", set for " + by
	}
	if with := num(n, "with"); with > 1 {
		l += fmt.Sprintf(", shared by %d copies", with)
		if part, known := n["part_mbps"]; known {
			l += fmt.Sprintf(": %v Mbit/s for this one", part)
		}
	}
	if n["later"] == true {
		l += ". The copy that runs goes on as it began, because its program is older than the manager: this holds from the next copy on"
	}
	ahead := localTime(str(n, "ahead"))
	switch {
	case n["stands"] == true && ahead != "":
		l += ". The copy all but stands still, because after a pause it would have to read too much again. It goes on at " + ahead + ", in time for the planned cutover"
	case n["stands"] == true:
		l += ". The copy all but stands still until then: after a pause it would have to read too much again"
	case ahead != "":
		l += ". The last copy before the planned cutover starts at " + ahead
	}
	return append(lines, l)
}

// timesHeld: what others say for a machine, and when its first copy would be ready.
func timesHeld(ask map[string]interface{}) (lines []string) {
	for _, o := range list(ask, "holds") {
		lines = append(lines, "also for it, "+timesWhose(o)+": "+timesOf(o["times"]).Words())
	}
	var f *manager.FirstCopy
	b, _ := json.Marshal(ask["first_copy"])
	json.Unmarshal(b, &f)
	switch {
	case f == nil:
	case f.Never:
		lines = append(lines, "these leave no time for its copies together: change one of them")
	default:
		if w := f.Words(false, time.Now()); w != "" {
			lines = append(lines, localTimes(w))
		}
	}
	return lines
}

// isThere: whether the machine j is in the state that "wait" waits for, or has failed. While its
// copy waits, for its turn or for a machine that is away, its state is still the one from before
// that copy (the lab, 2026-12-05: "sync" then "wait --state synced" returned at once; release 143:
// "FAILED: gives way to the cutover of ..." for a copy that then ran).
func isThere(j map[string]interface{}, want string) (there, failed bool) {
	for _, k := range []string{"queued_at", "source_wait", "collector_wait", "reader_wait"} {
		if _, waits := j[k]; waits {
			return false, false
		}
	}
	st := str(j, "state")
	return st == want || want == "synced" && st == "done", st == "failed"
}

// copyOrdered is what an order to copy (sync, verify) did, from the manager's answer.
func copyOrdered(out map[string]interface{}, job string) string {
	if at := localTime(str(out, "queue_until")); at != "" {
		return fmt.Sprintf("the copy starts by itself at %s: what is set for its times keeps it back until then (hcimig ctl times --job %s). To start it now: hcimig ctl sync %s now", at, job, job)
	}
	if w := str(out, "copy_waits"); w != "" {
		return fmt.Sprintf("the copy is ordered and has not begun. It waits: %s. It starts by itself when that is over\n   hcimig ctl stop %s takes it back", localTimes(w), job)
	}
	return "the copy is ordered: it starts now, or when its turn comes"
}
