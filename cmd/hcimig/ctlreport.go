package main

// hcimig ctl report: the migration report as a page, one Excel file or CSV, what is
// still open in it, and a person's word that a point is done.

import (
	"fmt"
	"io"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// wholeWords is a flag that may be given several times. Its values are not split at
// commas: the id of a point can hold a service's name.
type wholeWords []string

func (w *wholeWords) String() string { return strings.Join(*w, ",") }
func (w *wholeWords) Set(s string) error {
	if s = strings.TrimSpace(s); s != "" {
		*w = append(*w, s)
	}
	return nil
}

// reportWhich: the machines a report is of, as the manager takes them. Until
// 2026-12-26 the filters other than the wave were taken and dropped without a word:
// the report was of all machines.
func reportWhich(id string, f machineFilter, cutOver bool) url.Values {
	q := url.Values{}
	if id != "" {
		q.Set("job", id)
		return q
	}
	group := f.group
	f.group = "" // of the report it is the application group
	q = f.values()
	if group != "" {
		q.Set("app_group", group)
	}
	if cutOver {
		q.Set("done", "1")
	}
	return q
}

// report downloads the migration report: as a page (HTML, prints well), as one Excel
// file, or as CSV with one line per machine or per network card; or the plan of what is
// still to be cut over.
func (c *ctl) report(q url.Values, out string, asXLSX, asCSV, cards, plan bool, lang string, full bool) {
	c.hc.Timeout = 30 * time.Minute // as bundle: made whole before it is sent
	if plan && (asXLSX || asCSV || cards) {
		fatal("report: the plan is a page to print. Its times are in the Excel file and in --csv as well: ask for them without --as-plan")
	}
	asXLSX = asXLSX || !asCSV && !cards && !plan && strings.EqualFold(filepath.Ext(out), ".xlsx")
	switch {
	case cards:
		// One line per network card (the hand-off record).
		q.Set("format", "csv")
		q.Set("rows", "cards")
	case asCSV:
		q.Set("format", "csv")
	default:
		q.Set("lang", lang)
		if asXLSX {
			q.Set("format", "xlsx")
		} else if plan {
			q.Set("format", "plan")
		} else if full {
			// Every machine with its own page, not only those that are not closed.
			q.Set("full", "1")
		}
		// Times as on this computer's clock, not the manager's.
		_, off := time.Now().Zone()
		q.Set("tz", strconv.Itoa(off/60))
	}
	resp, err := c.get("/api/migration-report?" + q.Encode())
	if err != nil {
		fatal("%v", err)
	}
	defer resp.Body.Close()
	if asXLSX && !strings.Contains(resp.Header.Get("Content-Type"), "spreadsheetml") {
		fatal("this manager (release %s) is older than this CLI (release %s) and makes no Excel file: update the manager, or take --csv", c.managerVersion(), Version)
	}
	name := "hcimig-report.html"
	if _, p, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && p["filename"] != "" {
		name = filepath.Base(p["filename"])
	}
	if plan && !strings.HasPrefix(name, "hcimig-plan-") {
		fatal("this manager (release %s) is older than this CLI (release %s) and makes no plan: update the manager", c.managerVersion(), Version)
	}
	if out == "" {
		out = name
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		fatal("%v", err)
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fatal("writing %s: %v", out, err)
	}
	c.emit(map[string]interface{}{"file": out, "bytes": n}, func() {
		if asXLSX || asCSV || cards {
			fmt.Printf("wrote %s (%d KiB).\n", out, (n+1023)/1024)
			return
		}
		fmt.Printf("wrote %s (%d KiB). Open it in a browser; print it to keep it as a PDF.\n", out, (n+1023)/1024)
	})
}

// reportPoints asks what is open and what is marked as done in the report of these
// machines.
func (c *ctl) reportPoints(which url.Values, lang string) map[string]interface{} {
	q := url.Values{}
	for k, v := range which {
		q[k] = v
	}
	_, off := time.Now().Zone()
	q.Set("lang", lang)
	q.Set("tz", strconv.Itoa(off/60))
	res, err := c.call("GET", "/api/migration-report/open?"+q.Encode(), nil)
	if err != nil {
		fatal("%v", err)
	}
	return res
}

func countOf(n int64, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return strconv.FormatInt(n, 10) + " " + many
}

// reportOpen is ctl report --open.
func (c *ctl) reportOpen(which url.Values, lang string) {
	res := c.reportPoints(which, lang)
	c.emit(res, func() {
		off := ""
		if n := num(res, "left_off"); n > 0 {
			off = fmt.Sprintf(", %d left off as before", n)
		}
		fmt.Printf("%s: %d checked, %d need a look, %d not checked yet, %d not finished%s\n", countOf(num(res, "machines"), "machine", "machines"),
			num(res, "checked"), num(res, "look"), num(res, "pending"), num(res, "not_finished"), off)
		open, done := num(res, "open"), num(res, "done")
		switch {
		case open > 0:
			fmt.Printf("%s open, %d marked as done\n", countOf(open, "point", "points"), done)
		case num(res, "cut_over") == 0:
			fmt.Println("none of them is cut over: nothing is open yet")
		case done > 0:
			fmt.Printf("nothing is open, %s marked as done: the report is ready to hand over\n", countOf(done, "point", "points"))
		default:
			fmt.Println("nothing is open: the report is ready to hand over")
		}
		for _, p := range list(res, "points") {
			id, sub := str(p, "id"), str(p, "sub")
			fmt.Printf("\n%s  [%s]\n", str(p, "text"), id)
			if sub != "" {
				fmt.Println("  " + localTimes(sub))
			}
			for _, m := range list(p, "machines") {
				what := localTimes(str(m, "why"))
				if at, err := time.Parse(time.RFC3339, str(m, "done")); err == nil {
					what = "done " + at.Local().Format("2006-01-02 15:04") + ", " + orDash(str(m, "by"), "somebody")
					if n := str(m, "note"); n != "" {
						what += ": " + n
					}
				}
				fmt.Printf("  %-28s %s\n", str(m, "name"), what)
			}
			if more := num(p, "more"); more > 0 {
				fmt.Printf("  and %d more\n", more)
			}
		}
		if open > 0 {
			fmt.Println("\nTo say that a point is done: hcimig ctl report --mark POINT (or all) with the same machines, and --note TEXT if you like")
		}
	})
}

// reportMarks is ctl report --mark and --unmark. How many points it is about is asked
// first and sent along: when that is no longer so, the manager does nothing.
func (c *ctl) reportMarks(which url.Values, id string, points []string, note string, undo, yes bool) {
	flag, count, word := "--mark", "open", "marked as done"
	if undo {
		flag, count, word = "--unmark", "done", "open again"
	}
	res := c.reportPoints(which, "en")
	known, n := map[string]int64{}, int64(0)
	for _, p := range list(res, "points") {
		known[str(p, "id")] = num(p, count)
	}
	send, seen := []string{}, map[string]bool{}
	for _, p := range points {
		if strings.EqualFold(p, "all") || p == "*" {
			send, n = []string{"*"}, num(res, count)
			break
		}
		k, ok := known[p]
		if !ok {
			fatal("report %s %s: these machines have no such point (hcimig ctl report --open shows the ids)", flag, p)
		}
		if !seen[p] {
			seen[p] = true
			send, n = append(send, p), n+k
		}
	}
	if n == 0 {
		c.emit(map[string]interface{}{"points": 0, "machines": 0, "refused": []string{}}, func() {
			if undo {
				fmt.Println("nothing is marked as done there: nothing to take back")
			} else {
				fmt.Println("nothing is open there: nothing to mark")
			}
		})
		return
	}
	if id == "" && !yes {
		fatal("report %s: %s of the machines you named would be %s: repeat with --yes to confirm", flag, countOf(n, "point", "points"), word)
	}
	body := map[string]interface{}{"points": send, "note": note, "undo": undo, "expect": n}
	out, err := c.call("POST", "/api/migration-report/marks?"+which.Encode(), body)
	if err != nil {
		fatal("%v", err)
	}
	refused := list(out, "refused")
	c.emit(out, func() {
		fmt.Printf("%s: %s on %s\n", word, countOf(num(out, "points"), "point", "points"), countOf(num(out, "machines"), "machine", "machines"))
		for _, r := range refused {
			fmt.Printf("  %-28s %s\n", str(r, "name")+" "+str(r, "id"), localTimes(str(r, "reason")))
		}
	})
	if len(refused) > 0 {
		os.Exit(5)
	}
}
