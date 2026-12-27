package main

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/proto"
)

// Lists and many machines at once, without fetching the whole state:
// ctl machines, ctl act, ctl batch, and the job lookup of the other
// commands.

// machineFilter is the filter flags of ctl machines / ctl act.
type machineFilter struct {
	q, group, site, platform, connection, cluster, host, destination, wave, cause, rule, plan, old, sort string
	leftOff, otherNet                                                                                    bool
}

func (f machineFilter) values() url.Values {
	v := url.Values{}
	for _, kv := range [][2]string{{"q", f.q}, {"group", f.group}, {"site", f.site}, {"platform", f.platform}, {"connection", f.connection},
		{"cluster", f.cluster}, {"host", f.host}, {"destination", f.destination}, {"wave", f.wave}, {"cause", f.cause}, {"rule", f.rule}, {"plan", f.plan}, {"old", f.old}} {
		for _, x := range splitList(kv[1]) {
			v.Add(kv[0], x)
		}
	}
	if f.leftOff {
		v.Set("left_off", "yes")
	}
	if f.otherNet {
		v.Set("other_network", "yes")
	}
	return v
}

func (f machineFilter) empty() bool { return len(f.values()) == 0 }

// machines fetches every matching row, page by page.
func (c *ctl) machines(f machineFilter) ([]map[string]interface{}, int) {
	v := f.values()
	if f.sort != "" {
		v.Set("sort", f.sort)
	}
	v.Set("page_size", "1000")
	v.Set("facets", "0")
	v.Set("ref", "1") // with the source platform's reference of each VM (source_ref)
	var out []map[string]interface{}
	total := 0
	for page := 1; ; page++ {
		v.Set("page", strconv.Itoa(page))
		res, err := c.call("GET", "/api/machines?"+v.Encode(), nil)
		if err != nil {
			fatal("%v", err)
		}
		rows := list(res, "machines")
		out = append(out, rows...)
		if texts, ok := res["cause_text"].(map[string]interface{}); ok {
			if c.causes == nil {
				c.causes = map[string]string{}
			}
			for k := range texts {
				c.causes[k] = str(texts, k)
			}
		}
		t, _ := res["total"].(float64)
		total = int(t)
		if len(rows) == 0 || len(out) >= total {
			return out, total
		}
	}
}

// jobByRef resolves a job name or id to the whole job (GET /api/jobs/<id>).
func (c *ctl) jobByRef(ref string) map[string]interface{} {
	if j, err := c.call("GET", "/api/jobs/"+url.PathEscape(ref), nil); err == nil {
		return j
	}
	rows, _ := c.machines(machineFilter{q: ref})
	var jobs []map[string]interface{}
	for _, r := range rows {
		if str(r, "kind") == "job" {
			jobs = append(jobs, r)
		}
	}
	if len(jobs) == 0 {
		fatal("job %q: there is none of that name or id (hcimig ctl machines lists them)", ref)
	}
	hit := find(jobs, "job", ref)
	j, err := c.call("GET", "/api/jobs/"+str(hit, "id"), nil)
	if err != nil {
		fatal("%v", err)
	}
	return j
}

// nodes is GET /api/nodes?kind=.
func (c *ctl) nodes(kind string) []map[string]interface{} {
	res, err := c.call("GET", "/api/nodes?kind="+url.QueryEscape(kind), nil)
	if err != nil {
		fatal("%v", err)
	}
	return list(res, "nodes")
}

var machineCols = []string{"id", "kind", "name", "source", "status", "group", "cause", "site", "platform", "connection", "datacenter", "cluster",
	"host", "folder", "destination", "wave", "os", "ips", "percent", "created",
	// Added at the end, so that a sheet or script built on the columns
	// before keeps working: the source platform's own reference of the VM, and
	// what the source of a machine that is cut over does.
	"source_ref", "old"}

func cell(r map[string]interface{}, k string) string {
	switch v := r[k].(type) {
	case nil:
		return ""
	case []interface{}:
		var s []string
		for _, x := range v {
			s = append(s, fmt.Sprint(x))
		}
		return strings.Join(s, " ")
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

// printMachines writes rows as a table, or as CSV to w.
// The table says why a machine stands still in words: what stopped it, else
// its cause (causes: the words of each key). The CSV has the key.
func printMachines(rows []map[string]interface{}, causes map[string]string, asCSV bool, w io.Writer) {
	if asCSV {
		cw := csv.NewWriter(w)
		cw.Write(machineCols)
		for _, r := range rows {
			rec := make([]string, len(machineCols))
			for i, k := range machineCols {
				rec[i] = cell(r, k)
			}
			cw.Write(proto.CSVRow(rec)) // no cell read as a formula
		}
		cw.Flush()
		return
	}
	keys := []string{"name", "status", "group", "cluster", "destination", "cause"}
	table := [][]string{{"MACHINE", "STATUS", "GROUP", "CLUSTER", "DESTINATION", "CAUSE"}}
	for _, r := range rows {
		line := make([]string, len(keys))
		for i, k := range keys {
			line[i] = cell(r, k)
		}
		if why := str(r, "why"); why != "" {
			line[5] = localTimes(why)
		} else if s := causes[line[5]]; s != "" {
			line[5] = s
		} else if line[5] == "" {
			line[5] = localTimes(orderedWords(r))
		}
		if pct := num(r, "percent"); pct > 0 {
			line[1] += fmt.Sprintf(" %d%%%s", pct, aboutLeft(r))
		}
		table = append(table, line)
	}
	writeTable(w, table, termWidth())
}

// copyUnderWay: how far the running copy of a job, or of its row in the list, is: "syncing 36 %, about
// 1 h 40 min left"; "" when none runs, or it has not said yet.
func copyUnderWay(j map[string]interface{}) string {
	phase, pct := str(j, "phase"), num(j, "percent") // the row
	if p, ok := j["progress"].(map[string]interface{}); ok && (str(j, "state") == "syncing" || str(j, "state") == "cutover") {
		if phase = str(p, "phase"); num(p, "total_size") > 0 {
			pct = num(p, "total_done") * 100 / num(p, "total_size")
		}
	}
	if phase == "" {
		return ""
	}
	return fmt.Sprintf("%s %d %%%s", phase, pct, aboutLeft(j))
}

// aboutLeft: how long the running copy of a machine or a row still takes, as
// the manager reckons it: ", about 1 h 30 min left"; "" when it does not say.
func aboutLeft(m map[string]interface{}) string {
	min := num(m, "left_s") / 60
	switch h := min / 60; {
	case min <= 0:
		return ""
	case h == 0:
		return fmt.Sprintf(", about %d min left", min)
	case min%60 == 0:
		return fmt.Sprintf(", about %d h left", h)
	default:
		return fmt.Sprintf(", about %d h %d min left", h, min%60)
	}
}

// termWidth is the width a table may take: $COLUMNS, else 160.
func termWidth() int {
	if n, err := strconv.Atoi(os.Getenv("COLUMNS")); err == nil && n >= 40 {
		return n
	}
	return 160
}

// writeTable writes rows (the first is the header) in columns sized to
// their content; when that is wider than width, the widest columns are
// narrowed (not below 10) and their long values cut in the middle with
// "…", so every line keeps its columns. --json and --csv stay complete.
func writeTable(w io.Writer, rows [][]string, width int) {
	if len(rows) == 0 {
		return
	}
	n := len(rows[0])
	wd := make([]int, n)
	for _, r := range rows {
		for i, c := range r {
			if l := len([]rune(c)); l > wd[i] {
				wd[i] = l
			}
		}
	}
	total := func() int {
		t := n - 1
		for _, x := range wd {
			t += x
		}
		return t
	}
	for total() > width {
		widest := 0
		for i := range wd {
			if wd[i] > wd[widest] {
				widest = i
			}
		}
		if wd[widest] <= 10 {
			break
		}
		wd[widest]--
	}
	for _, r := range rows {
		var b strings.Builder
		for i, c := range r {
			c = cutMiddle(c, wd[i])
			b.WriteString(c)
			if i < n-1 {
				b.WriteString(strings.Repeat(" ", wd[i]-len([]rune(c))+1))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

// cutMiddle shortens s to n characters, the middle replaced by "…".
func cutMiddle(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n < 3 {
		return string(r[:n])
	}
	head := (n - 1) / 2
	tail := n - 1 - head
	return string(r[:head]) + "…" + string(r[len(r)-tail:])
}

// readCSVColumn reads one column (the first of names found in the header)
// of a CSV file, "-" for standard input.
func readCSVColumn(file string, names ...string) []string {
	var rd io.Reader = os.Stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			fatal("%v", err)
		}
		defer f.Close()
		rd = f
	}
	cr := csv.NewReader(rd)
	cr.FieldsPerRecord = -1
	recs, err := cr.ReadAll()
	if err != nil {
		fatal("%s: %v", file, err)
	}
	if len(recs) == 0 {
		fatal("%s: empty", file)
	}
	col := -1
	for i, h := range recs[0] {
		for _, n := range names {
			if strings.EqualFold(strings.TrimSpace(h), n) && col < 0 {
				col = i
			}
		}
	}
	if col < 0 {
		fatal("%s: no column %s in the first line", file, strings.Join(names, " or "))
	}
	var out []string
	for _, r := range recs[1:] {
		if col < len(r) && strings.TrimSpace(r[col]) != "" {
			out = append(out, strings.TrimSpace(r[col]))
		}
	}
	return out
}

// act is ctl act: one action on many machines.
func (c *ctl) actMany(action, argv string, ids []string, f machineFilter, yes bool) {
	body := map[string]interface{}{"action": action, "arg": argv}
	if action == "set-target" && strings.HasPrefix(strings.TrimSpace(argv), "{") && json.Valid([]byte(argv)) {
		body["arg"] = json.RawMessage(argv) // the target as an object (docs/api.md)
	}
	what := ""
	if len(ids) > 0 {
		body["ids"] = ids
		what = fmt.Sprintf("%d machine(s)", len(ids))
	} else {
		if f.empty() {
			fatal("act: say which machines: --ids, --from FILE (an id column) or a filter (--group, --cluster, ...)")
		}
		_, total := c.machines(f)
		body["filter"], body["expect"] = f.values(), total
		what = fmt.Sprintf("the %d machine(s) the filter matches", total)
	}
	if !yes {
		fatal("act %s on %s: repeat with --yes to confirm", action, what)
	}
	res, err := c.call("POST", "/api/machines/act", body)
	if err != nil {
		fatal("%v", err)
	}
	// A slow action (handover) runs as an operation: follow it.
	last := ""
	for str(res, "state") == "running" && str(res, "id") != "" {
		if p := str(res, "progress"); p != last && !c.json {
			fmt.Println(p)
			last = p
		}
		time.Sleep(ctlPollEvery)
		if res, err = c.call("GET", "/api/machines/act/"+str(res, "id"), nil); err != nil {
			fatal("%v", err)
		}
	}
	c.emit(res, func() {
		done, refused := list(res, "done"), list(res, "refused")
		fmt.Printf("%s: done on %d, refused on %d\n", action, len(done), len(refused))
		if action == "old-off" {
			same := 0
			for _, r := range done {
				if str(r, "note") == "unchanged" {
					same++
				}
			}
			if same > 0 {
				fmt.Printf("  %d of them were off or being shut down already\n", same)
			}
		}
		if action == "stop" || action == "pause" {
			same := 0
			for _, r := range done {
				switch n := str(r, "note"); n {
				case "":
				case "unchanged":
					same++
				default:
					fmt.Printf("  %-28s %s\n", str(r, "name")+" "+str(r, "id"), localTimes(n))
				}
			}
			if same > 0 {
				fmt.Printf("  nothing to stop on %d of them\n", same)
			}
		}
		for _, r := range refused {
			fmt.Printf("  %-28s %s\n", str(r, "name")+" "+str(r, "id"), localTimes(str(r, "reason")))
		}
	})
	if len(list(res, "refused")) > 0 {
		os.Exit(5)
	}
}

// batch is ctl batch: add many VMs of a connection and wait for the result.
func (c *ctl) batch(conn string, body map[string]interface{}, wait bool) {
	res, err := c.call("POST", "/api/jobs/batch", body)
	if err != nil {
		fatal("%v", err)
	}
	id := str(res, "id")
	last := ""
	for wait && str(res, "state") == "running" {
		if p := str(res, "progress"); p != last && !c.json {
			fmt.Println("  so far:", p)
			last = p
		}
		time.Sleep(ctlPollEvery)
		if res, err = c.call("GET", "/api/jobs/batch/"+id, nil); err != nil {
			fatal("%v", err)
		}
	}
	c.emit(res, func() {
		fmt.Printf("batch %s on %s: %s (%s)\n", id, conn, str(res, "progress"), str(res, "state"))
		printLeftOff(num(res, "left_off"))
		for _, it := range list(res, "items") {
			if str(it, "state") == "refused" {
				fmt.Printf("  refused %-24s %s\n", str(it, "name")+" "+str(it, "ref"), localTimes(str(it, "reason")))
			} else if r := str(it, "reason"); str(it, "state") == "skipped" && r != "already added" && r != "" {
				// Already there, with more to say (its reader is started
				// again, or where it runs is not reporting in).
				fmt.Printf("  already %-24s %s\n", str(it, "name")+" "+str(it, "ref"), localTimes(r))
			}
		}
	})
	if n, _ := res["refused"].(float64); n > 0 && str(res, "state") != "running" {
		os.Exit(5)
	}
}
