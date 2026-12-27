package main

// hcimig ctl app-group: the application groups of the manager (the machines
// of one service that are cut over together, in an order, or not at all)
// and their cutover. The calls are those of the console: /api/app-groups.

import (
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// appGroup runs "hcimig ctl app-group [<verb> <group> ...]".
// turn: "at once", "in turn" or "": whether machines of a group that stand in for each other
// are cut over together. word: what is typed (--arg) to give up a cutover whose new VMs were
// started, or to go back after it.
func (c *ctl) appGroup(pos []string, tier int, note, turn, word string, yes bool) {
	verb := ""
	if len(pos) > 0 {
		verb = pos[0]
	}
	need := func(i int, what string) string {
		if len(pos) <= i {
			fatal("app-group %s: missing %s (hcimig ctl help app-group)", verb, what)
		}
		return pos[i]
	}
	path := func(name string, more ...string) string {
		p := "/api/app-groups/" + url.PathEscape(name)
		for _, m := range more {
			p += "/" + m
		}
		return p
	}
	post := func(name, action string, body interface{}) map[string]interface{} {
		out, err := c.call("POST", path(name, action), body)
		if err != nil {
			if why, typed, ok := strings.Cut(err.Error(), "To confirm, type: "); ok {
				fatal("%sTo confirm, repeat with --arg %q", why, typed)
			}
			fatal("%v", err)
		}
		return out
	}
	ids := func(from int) []string {
		var l []string
		for _, ref := range pos[from:] {
			l = append(l, str(c.jobByRef(ref), "id"))
		}
		if len(l) == 0 {
			fatal("app-group %s: name at least one machine", verb)
		}
		return l
	}
	order := map[string]interface{}{} // of a cutover, now or planned
	if turn != "" {
		order["at_once"] = turn == "at once"
	}
	refused := func(out map[string]interface{}) int {
		l, _ := out["refused"].([]interface{})
		for _, x := range l {
			if r, ok := x.(map[string]interface{}); ok {
				fmt.Fprintf(os.Stderr, "  refused: %s: %s\n", orDash(str(r, "name"), str(r, "id")), localTimes(str(r, "reason")))
			}
		}
		return len(l)
	}
	switch verb {
	case "", "list":
		out, err := c.call("GET", "/api/app-groups", nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			l, _ := out["groups"].([]interface{})
			if len(l) == 0 {
				fmt.Println("no application groups yet (hcimig ctl app-group create <name>)")
				return
			}
			fmt.Printf("%-28s %-13s %8s %5s  %s\n", "GROUP", "STATE", "MACHINES", "TIERS", "CUTOVER")
			for _, x := range l {
				g, _ := x.(map[string]interface{})
				cn, _ := g["counts"].(map[string]interface{})
				fmt.Printf("%-28s %-13s %8d %5d  %s\n", str(g, "name"), str(g, "state"), num(cn, "machines"), num(cn, "tiers"), localTimes(groupCutLine(g)))
			}
		})
	case "show":
		name := need(1, "<group>")
		out, err := c.call("GET", path(name), nil)
		if err != nil {
			fatal("%v", err)
		}
		// Who is connected to its machines and in no group (a manager of before does not say).
		if t, err := c.call("GET", path(name, "together"), nil); err == nil {
			out["together"] = t["machines"]
		}
		c.emit(out, func() { printGroup(out) })
	case "create":
		name := need(1, "<group>")
		out, err := c.call("POST", "/api/app-groups", map[string]interface{}{"name": name, "note": note})
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			fmt.Println("application group", name, "made: put machines in with: hcimig ctl app-group add", name, "<job>... --tier N")
		})
	case "delete":
		name := need(1, "<group>")
		out, err := c.call("DELETE", path(name), nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			fmt.Printf("application group %s removed; its %d machine(s) stay, without a group\n", name, num(out, "machines"))
		})
	case "add", "remove", "tier":
		name := need(1, "<group>")
		action := verb
		if verb == "tier" {
			action = "set-tier"
			if tier < 1 {
				fatal("app-group tier: give --tier N (1 starts first)")
			}
		}
		out := post(name, action, map[string]interface{}{"ids": ids(2), "tier": tier})
		done, _ := out["done"].([]interface{})
		c.emit(out, func() {
			switch verb {
			case "add":
				fmt.Printf("%d machine(s) put into application group %s\n", len(done), name)
			case "remove":
				fmt.Printf("%d machine(s) taken out of application group %s\n", len(done), name)
			default:
				fmt.Printf("%d machine(s) of application group %s are in tier %d now\n", len(done), name, tier)
			}
		})
		if refused(out) > 0 {
			os.Exit(5)
		}
	case "cutover":
		name := need(1, "<group>")
		g, err := c.call("GET", path(name), nil)
		if err != nil {
			fatal("%v", err)
		}
		if t, err := c.call("GET", path(name)+"/cutover-time", nil); err == nil { // also without --yes: there is time for it yet
			notes := dueNotes(t, "now", "wait until it is through")
			if f := finishNote(obj(t, "finish")); f != "" {
				notes = append([]string{f}, notes...)
			}
			for _, n := range notes {
				fmt.Fprintln(os.Stderr, "note:", n)
			}
		}
		if !yes {
			printGroup(g)
			fatal("app-group cutover %s changes production for every machine of the group: repeat with --yes to confirm", name)
		}
		out, err := c.call("POST", path(name, "cutover"), order)
		if err != nil {
			// Refused: which machines are not ready, as the manager says it.
			fmt.Fprintln(os.Stderr, "hcimig:", err)
			if g2, e := c.call("GET", path(name), nil); e == nil {
				l, _ := g2["not_ready"].([]interface{})
				for _, x := range l {
					if r, ok := x.(map[string]interface{}); ok {
						fmt.Fprintf(os.Stderr, "  not ready: %s: %s\n", orDash(str(r, "name"), str(r, "id")), localTimes(str(r, "reason")))
					}
				}
			}
			os.Exit(1)
		}
		c.emit(out, func() {
			if w := str(out, "cutover_waits"); w != "" {
				fmt.Printf("ordered: the cutover of application group %s has not begun. It waits: %s. It starts by itself as soon as that is over%s\n   hcimig ctl app-group plan %s off takes it back; app-group cutover %s --at-once --yes does not wait: both can be off at the same time\n",
					name, localTimes(w), untilWords(out), name, name)
				return
			}
			fmt.Println("the cutover of application group", name, "started: final copies in reverse start order, no new VM is started until every machine is ready, then the new VMs tier by tier from tier 1")
			if l := strs(obj(out, "cutover"), "later"); len(l) > 0 {
				fmt.Printf("some of its machines stand in for each other and are not off together: %s follow by themselves when the others are checked\n", strings.Join(l, ", "))
			}
			fmt.Println("follow it with: hcimig ctl app-group show", name)
		})
	case "plan":
		name := need(1, "<group>")
		v := need(2, "<YYYY-MM-DD HH:MM>|off")
		body := order
		if v != "off" {
			var at time.Time
			var err error
			for _, layout := range []string{"2006-01-02 15:04", "2006-01-02T15:04", time.RFC3339} {
				if at, err = time.ParseInLocation(layout, v, time.Local); err == nil {
					break
				}
			}
			if err != nil {
				fatal("give the time as \"2006-01-02 15:04\" (local time), or off")
			}
			c.noteTime(path(name), at, "hcimig ctl app-group plan "+name)
			body["at"] = at.Format(time.RFC3339)
		}
		out := post(name, "plan", body)
		c.emit(out, func() {
			if v == "off" {
				fmt.Println("the planned cutover of application group", name, "was cancelled")
				return
			}
			fmt.Printf("the cutover of application group %s is planned for %s: it starts by itself when every machine of the group is ready then, or gets ready within an hour of it\n", name, localWhen(body["at"]))
		})
		if n := refused(out); n > 0 && !c.json {
			fmt.Fprintf(os.Stderr, "  (%d machine(s) would refuse the cutover if its time were now)\n", n)
		}
	case "retry", "start-good", "give-up", "go-back":
		name := need(1, "<group>")
		if verb != "retry" && !yes {
			what := "goes on without the machines that are not good"
			switch verb {
			case "give-up":
				what = "takes the cutover back: new VMs that were started are powered off, sources that were shut down or disconnected come back in start order, the other new VMs go back to the boot image"
			case "go-back":
				what = "takes the whole group back after its cutover: its new VMs are powered off (not deleted), then the sources come back in start order"
			}
			fatal("app-group %s %s %s: repeat with --yes to confirm", verb, name, what)
		}
		var body interface{}
		if (verb == "give-up" || verb == "go-back") && word != "" {
			body = map[string]string{"confirm": word}
		}
		out := post(name, verb, body)
		c.emit(out, func() {
			said := map[string]string{"retry": "trying again; the group goes on by itself when what failed is good",
				"start-good": "decided and recorded: the machines that are good are started in their order, without the others",
				"give-up":    "the cutover is being taken back; no new VM was started",
				"go-back":    "the group goes back: its new VMs are powered off, then the sources come back in start order"}[verb]
			cut := obj(out, "cutover")
			switch back := str(cut, "phase") == "giving-up"; {
			case back && verb == "start-good":
				said = "decided and recorded: the other machines are taken back without it"
			case back && num(cut, "started")+num(cut, "went_back") > 0:
				said = "the cutover is being taken back: the new VMs that were started are powered off, then the sources come back in start order"
			}
			fmt.Println(said)
		})
	default:
		fatal("app-group: unknown %q (list, show, create, add, remove, tier, cutover, plan, retry, start-good, give-up, go-back, delete)", verb)
	}
}

func orDash(a, b string) string {
	if a != "" {
		return a
	}
	if b != "" {
		return b
	}
	return "-"
}

// groupCutLine: a group's cutover in one line (the list, and the head of show).
func groupCutLine(g map[string]interface{}) string {
	cut, _ := g["cutover"].(map[string]interface{})
	own, planned := g, ""
	if gg := obj(g, "group"); gg != nil {
		own = gg
	}
	if p := str(own, "cutover_plan"); p != "" {
		planned = "planned for " + localWhen(p)
		if str(own, "plan_by") != "" { // for now, and it waits
			planned = "ordered at " + localWhen(p) + ", starts by itself"
		}
		if w := str(own, "plan_wait"); w != "" {
			planned += " (waits: " + w + ")"
		}
	}
	if cut == nil {
		return orDash(planned, "")
	}
	s := fmt.Sprintf("%s: %d of %d ready, %d started, %d up", str(cut, "phase"), num(cut, "ready"), num(cut, "machines"), num(cut, "started"), num(cut, "up"))
	if n := num(cut, "went_back"); n > 0 {
		s += fmt.Sprintf(", %d went back after it", n)
	}
	if t := num(cut, "tier"); t > 0 {
		s += fmt.Sprintf(" (tier %d of %d)", t, num(cut, "tiers"))
	}
	if h, ok := cut["hold"].(map[string]interface{}); ok {
		who := str(h, "name")
		if who != "" {
			who += ": "
		}
		s += " - HELD: " + who + str(h, "text")
	}
	if w := str(cut, "why"); w != "" {
		s += " (" + w + ")"
	}
	if l := strings.Join(strs(cut, "later"), ", "); l != "" {
		switch {
		case cut["active"] == true:
			s += "; " + l + " follow by themselves when these are checked"
		case planned != "":
			s += "; the rest, " + l + ": " + planned
		default:
			s += "; not cut over: " + l
		}
	} else if planned != "" && cut["active"] != true {
		s += "; " + planned
	}
	return s
}

// printGroup prints GET /api/app-groups/<name> for a person.
func printGroup(out map[string]interface{}) {
	g, _ := out["group"].(map[string]interface{})
	cn, _ := out["counts"].(map[string]interface{})
	fmt.Printf("application group %s: %s, %d machine(s) in %d tier(s)\n", str(g, "name"), str(out, "state"), num(cn, "machines"), num(cn, "tiers"))
	if n := str(g, "note"); n != "" {
		fmt.Println("  note:", n)
	}
	fmt.Println("  cutover:", localTimes(groupCutLine(out)))
	if f := finishNote(obj(out, "finish")); f != "" {
		fmt.Println("  " + f)
	}
	if cut, ok := out["cutover"].(map[string]interface{}); ok {
		notes, _ := cut["notes"].([]interface{})
		for _, n := range notes {
			fmt.Println("  now:", localTimes(fmt.Sprint(n)))
		}
		if h, ok := cut["hold"].(map[string]interface{}); ok {
			var ch []string
			l, _ := h["choices"].([]interface{})
			for _, x := range l {
				ch = append(ch, fmt.Sprint(x))
			}
			fmt.Println("  choose: hcimig ctl app-group", strings.Join(ch, " | "), str(g, "name"))
		}
		l, _ := cut["decisions"].([]interface{})
		for _, d := range l {
			fmt.Println("  decided:", localTimes(fmt.Sprint(d)))
		}
	}
	ms, _ := out["members"].([]interface{})
	w := 20
	for _, x := range ms {
		if m, ok := x.(map[string]interface{}); ok && len([]rune(str(m, "name"))) > w {
			w = len([]rune(str(m, "name")))
		}
	}
	if w > 48 {
		w = 48
	}
	fmt.Printf("%4s %-*s %-10s %-22s %s\n", "TIER", w, "MACHINE", "STATE", "SOURCE AT CUTOVER", "IN THE GROUP'S CUTOVER")
	for _, x := range ms {
		m, _ := x.(map[string]interface{})
		src := str(m, "source_after")
		if m["source_first"] == true {
			src += " (before its final copy)"
		}
		part := str(m, "status")
		if n := str(m, "note"); n != "" {
			part += ": " + n
		}
		fmt.Printf("%4d %-*s %-10s %-22s %s\n", num(m, "tier"), w, str(m, "name"), str(m, "state"), src, localTimes(part))
	}
	for _, x := range ms {
		m, _ := x.(map[string]interface{})
		ph, _ := m["pause_hold"].(map[string]interface{})
		if ph == nil || ph["fits"] != true {
			continue
		}
		fmt.Println("  " + localTimes(pauseHoldWords(str(m, "name"), str(m, "id"), ph)))
	}
	if p := obj(out, "parts"); p != nil {
		how := "one after the other: " + strings.Join(strs(p, "first"), ", ") + " first, then by themselves " + strings.Join(strs(p, "later"), ", ") + " (all at once: --at-once)"
		if p["at_once"] == true {
			how = "at once, as chosen (one after the other: --in-turn)"
		}
		fmt.Println("  machines of this group stand in for each other. They are cut over", how)
	}
	some := func(key, words string) {
		if s := obj(out, key); s != nil {
			names := strings.Join(strs(s, "names"), ", ")
			if n := num(s, "count") - int64(len(strs(s, "names"))); n > 0 {
				names += fmt.Sprintf(" and %d more", n)
			}
			fmt.Printf("  %s: %s\n", words, names)
		}
	}
	some("bring_back", "their sources did not come back by themselves; hcimig ctl job <job> says what to do on each")
	some("restart_waits", "Windows waits for a restart, to finish updates or a changed feature; restart these before the cutover")
	some("shutdown_needs", "their systems cannot be asked to shut down (hcimig ctl job <job> says what is missing)")
	if d := obj(out, "dhcp"); d != nil {
		some("dhcp", "these have their addresses from DHCP. With other MAC addresses the new VMs may get other ones. To give them the same ones: hcimig ctl act settings --ids "+
			strings.Join(strs(d, "ids"), ",")+` --arg '{"keep_mac":true}' --yes`)
	}
	some("same_name", "another machine that comes into the same network has the computer name of these (hcimig ctl job <job> says which, and what to do)")
	some("attached", "a device or a licence of these does not come along to the new VM (hcimig ctl job <job> says which, and what to do before the cutover)")
	nr, _ := out["not_ready"].([]interface{})
	for _, x := range nr {
		if r, ok := x.(map[string]interface{}); ok {
			fmt.Printf("  not ready for a cutover: %s: %s\n", orDash(str(r, "name"), str(r, "id")), localTimes(str(r, "reason")))
		}
	}
	if s := str(out, "state"); s != "cutting-over" && s != "held" && s != "going-back" && s != "done" {
		if l := connectedTo(out); len(l) > 0 {
			fmt.Printf("  connected to these machines, and in no group: %s\n  add one: hcimig ctl app-group add %s <job>... --tier N\n", strings.Join(l, ", "), str(g, "name"))
		}
	}
}

// connectedTo names the machines that may be missing in a group, each with the connection
// that says so.
func connectedTo(out map[string]interface{}) (l []string) {
	ms, _ := out["together"].([]interface{})
	for _, x := range ms {
		b, _ := x.(map[string]interface{})
		if b["suggested"] != true {
			continue
		}
		how, port := "connects to ", ""
		if b["called"] == true {
			how = "used by "
		}
		if n := num(b, "port"); n > 0 {
			port = fmt.Sprintf(", port %d", n)
		}
		l = append(l, str(b, "name")+" ("+how+str(b, "peer")+port+")")
	}
	return l
}

// pauseHoldWords: whether a machine's writes stay paused until its source
// is off the network, who decided, and how to change it.
func pauseHoldWords(name, id string, ph map[string]interface{}) string {
	how := fmt.Sprintf(" (change: hcimig ctl act settings --ids %s --arg '{\"pause_hold\":%v}' --yes)", id, ph["on"] != true)
	switch {
	case str(ph, "chosen") != "":
		who := str(ph, "by")
		if who == "" {
			who = "a person"
		}
		if ph["on"] == true {
			return name + ": writes stay paused until the source is off the network, chosen by " + who + how
		}
		return name + ": writes are not kept paused until the source is off the network, turned off by " + who + how
	case ph["on"] == true:
		return name + ": writes stay paused until the source is off the network, preselected because " + str(ph, "preset") + how
	}
	return name + ": writes are not kept paused until the source is off the network (not chosen)" + how
}
