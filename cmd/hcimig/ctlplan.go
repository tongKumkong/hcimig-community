package main

// hcimig ctl list ...: planning from the list a customer already has (an
// RVTools export, a CSV). The manager reads the file (docs/api.md,
// "Plans from a list"); this is the same calls from a terminal.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ctlPollEvery: how often ctl asks again about something that runs in the
// manager (a batch, an operation).
var ctlPollEvery = 2 * time.Second

type listOpts struct {
	replace string   // import: the list this file is a newer export of
	waves   []string // preview, apply: only these waves of the list
	show    string   // preview: only the rows in this state
	q       string
	key     string
	out     string
	yes     bool
	wait    bool
	// setup: the set-up of the machines an apply adds (the flags of ctl
	// batch); nil: the manager's own for a list (added, not started).
	setup map[string]interface{}
}

// upload sends a file as the body of a POST, as the manager's import takes
// it. A large list takes the manager a while to read.
func (c *ctl) upload(path string, data []byte) (map[string]interface{}, error) {
	req, err := http.NewRequest("POST", c.base+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("X-Hcimig-TZ", localZone())
	req.Header.Set("Content-Type", "application/octet-stream")
	old := c.hc.Timeout
	c.hc.Timeout = 10 * time.Minute
	defer func() { c.hc.Timeout = old }()
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.noAnswer(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.httpError("POST", path, resp.StatusCode, b)
	}
	var out map[string]interface{}
	json.Unmarshal(b, &out)
	return out, nil
}

func gibMB(v interface{}) string {
	n, _ := v.(float64)
	return fmt.Sprintf("%.1f GiB", n/1024)
}

func obj(m map[string]interface{}, k string) map[string]interface{} {
	s, _ := m[k].(map[string]interface{})
	return s
}

func strs(m map[string]interface{}, k string) []string {
	var out []string
	l, _ := m[k].([]interface{})
	for _, v := range l {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// printAssessment: what the list alone says, as the console shows it.
func printAssessment(p map[string]interface{}) {
	fmt.Printf("list %s  %s  (%s, import %d, %d rows)\n", str(p, "id"), str(p, "name"), str(p, "kind"), num(p, "version"), num(p, "rows"))
	for _, n := range strs(p, "notes") {
		fmt.Println("  note:", n)
	}
	if u := strs(p, "missing_columns"); len(u) > 0 {
		fmt.Println("  not in the file:", strings.Join(u, ", "))
	}
	if u := strs(p, "unknown_columns"); len(u) > 0 {
		fmt.Printf("  %d columns hcimig does not use (not read)\n", len(u))
	}
	if ch := obj(p, "changes"); ch != nil {
		fmt.Printf("  against the list before it: %d new, %d changed, %d gone, %d the same\n", num(ch, "added"), num(ch, "changed"), num(ch, "removed"), num(ch, "same"))
		for _, k := range []struct{ key, what string }{{"added_names", "new"}, {"changed_names", "changed"}, {"removed_names", "gone"}} {
			if n := strs(ch, k.key); len(n) > 0 {
				fmt.Printf("    %s: %s\n", k.what, strings.Join(n, ", "))
			}
		}
	}
	a := obj(p, "assessment")
	if a == nil {
		return
	}
	fmt.Println()
	fmt.Println(str(a, "basis"))
	fmt.Println()
	fmt.Printf("machines %d  (on %d, off %d, suspended %d, not said %d); left out: %d templates, %d placeholders, %d with no disk\n",
		num(a, "machines"), num(a, "powered_on"), num(a, "powered_off"), num(a, "suspended"), num(a, "power_unknown"), num(a, "templates"), num(a, "placeholders"), num(a, "no_disks"))
	line := fmt.Sprintf("CPUs %d  memory %s", num(a, "cpus"), gibMB(a["memory_mb"]))
	for _, d := range []struct{ key, known, what string }{{"provisioned_mb", "provisioned_known", "disk provisioned"}, {"used_mb", "used_known", "in use on the datastore"}, {"guest_used_mb", "guest_used_known", "used inside the systems"}} {
		if n := num(a, d.known); n > 0 {
			line += fmt.Sprintf("  %s %s", d.what, gibMB(a[d.key]))
			if n < num(a, "machines") {
				line += fmt.Sprintf(" (said for %d)", n)
			}
		}
	}
	fmt.Println(line)
	count := func(title, key string) {
		m := obj(a, key)
		if len(m) == 0 {
			return
		}
		var ks []string
		for k := range m {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		var parts []string
		for _, k := range ks {
			parts = append(parts, fmt.Sprintf("%s %d", k, num(m, k)))
		}
		fmt.Printf("%s: %s\n", title, strings.Join(parts, ", "))
	}
	count("hcimig's proof for the system", "verdicts")
	count("how it would be read", "routes")
	fmt.Println()
	fmt.Printf("%-44s %-10s %8s  %s\n", "SYSTEM", "PROOF", "MACHINES", "NOTE")
	for _, s := range list(a, "systems") {
		fmt.Printf("%-44s %-10s %8d  %s\n", str(s, "system"), str(s, "verdict"), num(s, "machines"), str(s, "note"))
	}
	if fl := list(a, "flags"); len(fl) > 0 {
		fmt.Println()
		for _, f := range fl {
			fmt.Printf("%6d  %s\n", num(f, "machines"), str(f, "text"))
		}
	}
	if u := strs(a, "unknown"); len(u) > 0 {
		fmt.Println()
		fmt.Println("What a list cannot say:")
		for _, s := range u {
			fmt.Println("  -", s)
		}
	}
	if n := num(a, "planned"); n > 0 {
		fmt.Printf("\n%d rows have plan columns filled in (wave, destination, group ...)", n)
		if e := num(a, "problems"); e > 0 {
			fmt.Printf("; %d rows have a value that could not be read (ctl list csv, column problems)", e)
		}
		fmt.Println()
	}
}

// printLeftOff: how many of the machines a batch added are switched off.
func printLeftOff(n int64) {
	if n > 0 {
		fmt.Printf("  switched off: %d of them. Their new VMs are left off too at the end of the cutover (hcimig ctl machines --left-off lists them)\n", n)
	}
}

// offWords: what becomes of the new VMs of n machines that are switched off, with this
// set-up (nil: the one of a list). "" where no new VM is started anyway.
func offWords(n int64, setup map[string]interface{}) string {
	switch {
	case n == 0 || setup != nil && setup["start_destination"] == false:
		return ""
	case setup != nil && setup["off_stays_off"] == false:
		return fmt.Sprintf("  switched off now: %d of those to add. Their new VMs are started all the same at the end of the cutover (--start-if-off)\n", n)
	}
	return fmt.Sprintf("  switched off now: %d of those to add. Their new VMs are left off too (--start-if-off with apply starts them)\n", n)
}

// printOutcome: a preview, or what an apply did with this set-up.
func printOutcome(o map[string]interface{}, all bool, setup map[string]interface{}) {
	cn := obj(o, "counts")
	fmt.Printf("list %s (import %d) against %s (its VMs as listed at %s)\n", str(o, "list"), num(o, "version"), str(o, "connection"), localWhen(o["listed_at"]))
	fmt.Printf("  to add %d, to change %d, already as the list says %d, no wave or destination in the list %d, left out %d\n",
		num(cn, "add"), num(cn, "update"), num(cn, "same"), num(cn, "not-planned"), num(cn, "skip"))
	fmt.Printf("  not matched %d, could be more than one VM %d, refused %d\n", num(cn, "unmatched"), num(cn, "ambiguous"), num(cn, "refused"))
	for _, w := range list(o, "waves") {
		what := "exists"
		if b, _ := w["make"].(bool); b {
			what = "is made"
		} else if b, _ := w["exists"].(bool); !b {
			what = "does not exist"
		}
		win := ""
		if s := str(w, "window_start"); s != "" {
			win = "  window " + s + " to " + str(w, "window_end")
		}
		fmt.Printf("  wave %-20s %-14s %5d machines%s\n", str(w, "name"), what, num(w, "machines"), win)
		if n := str(w, "note"); n != "" {
			fmt.Println("      " + n)
		}
	}
	for _, d := range list(o, "destinations") {
		fmt.Printf("  to %-22s %5d machines, %d CPUs, %s memory, %s disk\n", str(d, "destination"), num(d, "machines"), num(d, "cpus"), gibMB(d["memory_mb"]), gibMB(d["disk_mb"]))
	}
	fmt.Print(offWords(num(o, "off"), setup))
	items := list(o, "items")
	if len(items) == 0 {
		return
	}
	fmt.Println()
	fmt.Printf("%-12s %-32s %-12s %s\n", "STATE", "ROW", "VM", "DETAIL")
	shown := 0
	for _, it := range items {
		st := str(it, "state")
		if !all && (st == "same" || st == "skip") {
			continue
		}
		d := str(it, "reason")
		if d == "" {
			var parts []string
			if w := str(it, "wave"); w != "" {
				parts = append(parts, "wave "+w)
			}
			if x := str(it, "destination"); x != "" {
				// A machine already added has no "decided": it goes where
				// it was set up to (lab r139: "to scp-demo-vrc ()").
				if why := str(it, "decided"); why != "" {
					x += " (" + why + ")"
				}
				parts = append(parts, "to "+x)
			}
			parts = append(parts, strs(it, "changes")...)
			d = strings.Join(parts, "; ")
		}
		for _, n := range strs(it, "notes") {
			d += " [" + n + "]"
		}
		fmt.Printf("%-12s %-32s %-12s %s\n", st, str(it, "name"), str(it, "ref"), localTimes(d))
		shown++
	}
	if t := int(num(o, "total")); t > len(items) {
		fmt.Printf("... %d of %d rows shown: --show STATE, --q TEXT, or --json for a page of them\n", len(items), t)
	}
}

func (c *ctl) lists(pos []string, o listOpts) {
	action := ""
	if len(pos) > 0 {
		action = pos[0]
	}
	need := func(i int, what string) string {
		if len(pos) <= i {
			fatal("list %s: missing %s (hcimig ctl help list)", action, what)
		}
		return pos[i]
	}
	// preview: GET /api/plans/<list>/preview, a question that changes
	// nothing.
	preview := func(id, state, q string) map[string]interface{} {
		v := url.Values{"connection": {need(2, "<connection>")}, "page_size": {"500"}}
		for _, w := range o.waves {
			v.Add("wave", w)
		}
		if state != "" {
			v.Set("state", state)
		}
		if q != "" {
			v.Set("q", q)
		}
		res, err := c.call("GET", "/api/plans/"+url.PathEscape(id)+"/preview?"+v.Encode(), nil)
		if err != nil {
			fatal("%v", err)
		}
		return res
	}
	switch action {
	case "":
		res, err := c.call("GET", "/api/plans", nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(res, func() {
			ls := list(res, "plans")
			if len(ls) == 0 {
				fmt.Println("no list imported yet: hcimig ctl list import FILE (an RVTools .xlsx, or a CSV)")
				return
			}
			fmt.Printf("%-12s %-8s %7s %-14s %-22s %s\n", "LIST", "IMPORT", "ROWS", "KIND", "IMPORTED", "FILE")
			for _, p := range ls {
				at := str(p, "updated")
				if at == "" {
					at = str(p, "created")
				}
				fmt.Printf("%-12s %-8d %7d %-14s %-22s %s\n", str(p, "id"), num(p, "version"), num(p, "rows"), str(p, "kind"), localWhen(at), str(p, "name"))
			}
		})
	case "import":
		file := need(1, "FILE")
		data, err := os.ReadFile(file)
		if err != nil {
			fatal("%v", err)
		}
		q := url.Values{"name": {filepath.Base(file)}}
		if o.replace != "" {
			q.Set("replace", o.replace)
		}
		res, err := c.upload("/api/plans?"+q.Encode(), data)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(res, func() {
			printAssessment(res)
			fmt.Printf("\nNext: hcimig ctl list csv %s -o plan.csv (fill in wave, destination ...), then\n      hcimig ctl list import plan.csv --replace %s, and hcimig ctl list preview %s <connection>\n", str(res, "id"), str(res, "id"), str(res, "id"))
		})
	case "show":
		res, err := c.call("GET", "/api/plans/"+url.PathEscape(need(1, "<list>")), nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(res, func() { printAssessment(res) })
	case "csv", "from":
		path := "/api/plans/" + url.PathEscape(need(1, "<list>")) + "/csv"
		if action == "from" {
			// The connection's VMs, as a list to fill in (lab r139, ops 8).
			path = "/api/connections/" + url.PathEscape(need(1, "<connection>")) + "/vms?format=csv"
		}
		resp, err := c.get(path)
		if err != nil {
			fatal("%v", err)
		}
		defer resp.Body.Close()
		w := io.Writer(os.Stdout)
		if o.out != "" {
			f, err := os.Create(o.out)
			if err != nil {
				fatal("%v", err)
			}
			defer f.Close()
			w = f
		}
		if _, err := io.Copy(w, resp.Body); err != nil {
			fatal("%v", err)
		}
		if o.out != "" {
			fmt.Fprintln(os.Stderr, "written to", o.out)
			if action == "from" {
				fmt.Fprintf(os.Stderr, "Next: fill in wave, destination ... in %s, then hcimig ctl list import %s and hcimig ctl list preview <list> %s\n", o.out, o.out, pos[1])
			}
		}
	case "preview":
		res := preview(need(1, "<list>"), o.show, o.q)
		c.emit(res, func() {
			printOutcome(res, o.show != "", o.setup)
			fmt.Println("\nNothing was changed. To do it: hcimig ctl list apply", pos[1], pos[2], "--yes")
		})
	case "apply":
		id := need(1, "<list>")
		b := map[string]interface{}{"connection": need(2, "<connection>"), "waves": o.waves, "key": o.key}
		if o.setup != nil {
			b["setup"] = o.setup
		}
		if !o.yes {
			res := preview(id, "", "")
			c.emit(res, func() {
				printOutcome(res, false, o.setup)
				fmt.Println("\nNothing was changed: this is the preview. Add --yes to do it.")
			})
			os.Exit(2)
		}
		res, err := c.call("POST", "/api/plans/"+url.PathEscape(id)+"/apply", b)
		if err != nil {
			fatal("%v", err)
		}
		if !c.json {
			printOutcome(res, false, o.setup)
			fmt.Println()
			if w := strs(res, "waves_made"); len(w) > 0 {
				fmt.Println("waves made:", strings.Join(w, ", "))
			}
			if n := num(res, "updated"); n > 0 {
				fmt.Printf("%d machines already added were changed\n", n)
			}
		}
		bid := str(res, "batch")
		if bid == "" {
			c.emit(res, func() {})
			return
		}
		// The machines are added by a batch in the manager, as ctl batch
		// does it.
		br, err := c.call("GET", "/api/jobs/batch/"+bid, nil)
		if err != nil {
			fatal("%v", err)
		}
		last := ""
		for o.wait && str(br, "state") == "running" {
			if p := str(br, "progress"); p != last && !c.json {
				fmt.Println("  so far:", p)
				last = p
			}
			time.Sleep(ctlPollEvery)
			if br, err = c.call("GET", "/api/jobs/batch/"+bid, nil); err != nil {
				fatal("%v", err)
			}
		}
		res["batch_result"] = br
		c.emit(res, func() {
			fmt.Printf("batch %s on %s: %s (%s)\n", bid, str(res, "connection"), str(br, "progress"), str(br, "state"))
			printLeftOff(num(br, "left_off"))
			for _, it := range list(br, "items") {
				if str(it, "state") == "refused" {
					fmt.Printf("  refused %-24s %s\n", str(it, "name")+" "+str(it, "ref"), localTimes(str(it, "reason")))
				}
			}
		})
		if n, _ := br["refused"].(float64); n > 0 && str(br, "state") != "running" {
			os.Exit(5)
		}
	case "remove":
		id := need(1, "<list>")
		if !o.yes {
			fatal("list remove: add --yes (the list is removed from the manager; machines added from it stay as they are)")
		}
		if _, err := c.call("DELETE", "/api/plans/"+url.PathEscape(id), nil); err != nil {
			fatal("%v", err)
		}
		c.emit(map[string]string{"ok": "removed", "list": id}, func() { fmt.Println("list", id, "removed; machines added from it stay as they are") })
	default:
		fatal("list: import FILE | show <list> | from <connection> | csv <list> | preview <list> <connection> | apply <list> <connection> | remove <list> (hcimig ctl help list)")
	}
}

// claimsFrom: the address to look for on the screen of a machine that asks to be a known
// one (claimed, source_elsewhere): its own, where it reports through another.
func claimsFrom(c map[string]interface{}) string {
	at := str(c, "from")
	if own := strings.Join(strs(c, "ips"), " "); own != "" && !strings.Contains(" "+own+" ", " "+at+" ") {
		return own
	}
	return at
}
