package main

import (
	"fmt"
	"io"
	"strings"
)

const (
	statusRows   = 50 // with no more machines than this, ctl status lists them under its numbers
	statusCauses = 20 // of the causes that need a person, those with the most machines
)

// status is ctl status: how many machines stand where and what waits for a person, as the
// manager counts it for Today.
func (c *ctl) status(w io.Writer) {
	s, err := c.call("GET", "/api/summary", nil)
	if err != nil {
		fatal("%v", err)
	}
	total := num(s, "total")
	fmt.Fprintf(w, "Machines: %d", total)
	if g := obj(s, "groups"); total > 0 {
		fmt.Fprintf(w, " (%d problem, %d ready, %d to-start, %d moving, %d done)", num(g, "problem"), num(g, "ready"), num(g, "to-start"), num(g, "moving"), num(g, "done"))
	}
	fmt.Fprintln(w)
	plans := obj(s, "plans")
	for _, l := range []struct {
		n    int64
		what string
	}{
		{num(s, "copying"), "copying now"},
		{num(plans, "planned"), "cutover planned (--plan planned)"},
		{num(plans, "waiting"), "cutover due, not started yet (--plan waiting)"},
		{num(plans, "missed"), "cutover did not start (--plan missed)"},
		{num(s, "unseen_vms"), "new VM started, its system not seen to start"},
		{num(obj(s, "checks"), "off"), "new VM left off with its source (--left-off)"},
		{num(s, "test_vms"), "with a test VM"},
	} {
		if l.n > 0 {
			fmt.Fprintf(w, "%6d  %s\n", l.n, l.what)
		}
	}
	var you []string
	see, more := "--group ready (or --plan planned)", 0
	for _, p := range list(s, "problems") {
		key := str(p, "cause")
		switch {
		case strings.HasPrefix(key, "retrying:"):
			continue // hcimig tries these again by itself
		case len(you) == statusCauses:
			more++
			continue
		case len(you) == 0:
			see = fmt.Sprintf("--cause %q (or --group ready, --plan planned)", key)
		}
		what := str(p, "text")
		if why := str(p, "why"); why != "" {
			what += ": " + localTimes(why)
		}
		you = append(you, fmt.Sprintf("%6d  %s (%s) [%s]", num(p, "count"), what, someOf(strs(p, "sample"), num(p, "count")), key))
	}
	if more > 0 {
		you = append(you, fmt.Sprintf("The other causes (%d) are on the page Today.", more))
	}
	if names := strs(obj(s, "connections_signin"), "names"); len(names) > 0 {
		you = append(you, "Sign in again on the console, the manager has no password for: "+firstNames(names))
	}
	for _, h := range list(s, "app_groups_held") {
		you = append(you, fmt.Sprintf("The cutover of the group %s is held: %s (hcimig ctl app-group show %s)", str(h, "name"), localTimes(str(h, "text")), str(h, "name")))
	}
	var full []string
	for _, d := range list(s, "capacity") {
		full = append(full, fmt.Sprintf("%s (%d of %d fit)", str(d, "destination"), num(d, "fits"), num(d, "waiting")))
	}
	if len(full) > 0 {
		you = append(you, "No room for all new VMs that wait: "+firstNames(full))
	}
	for _, n := range list(s, "notices") {
		you = append(you, localTimes(str(n, "text")))
	}
	if len(you) > 0 {
		fmt.Fprintf(w, "\nWhat waits for you:\n%s\n", strings.Join(you, "\n"))
	}
	switch {
	case total > statusRows:
		fmt.Fprintf(w, "\nTo see which: hcimig ctl machines %s\n", see)
	case total > 0:
		fmt.Fprintln(w)
		rows, _ := c.machines(machineFilter{})
		printMachines(rows, c.causes, false, w)
	}
}
