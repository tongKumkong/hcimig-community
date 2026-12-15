package manager

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// GET /api/jobs/<id>/bundle: everything needed to diagnose a job in one
// .tar.gz, streamed. See bundleReadme for the contents.

const bundleReadme = `hcimig diagnostics bundle
==========================

Start with steps.txt: every step of the migration, when it started, how
long it took, whether it worked, and the first error of each failed step.

  steps.txt          one line per step (per pass, per disk): start, duration, result, first error
  trail.txt          every event of this job, human-readable, one line each:
                     time (on the manager's clock, with its zone), pass (p0:
                     before the first copy), role/node, step, level, message,
                     duration
  trail.jsonl        the same events as JSON lines (all levels, including debug):
                     t (node clock), rt (manager clock), seq, node, nid, role,
                     job, pass, step, ph (start|ok|fail|skip|progress), level,
                     msg, dur_ms, err, f (fields)
  job.json           the job: settings, VM specification, passes, short log,
                     the destination, the connections and the manager's
                     settings (pace, retries, time zone)
  nodes.json         the source and destination VM records: inventories (disks,
                     NICs, firmware), versions, addresses, last status
  manager-tail.jsonl the manager's own events from 10 minutes before the job
                     was created until 10 minutes after it failed or finished
                     (or now): the newest 30 MB when there are more
  nodes-tail.jsonl   the same window of the events of the job's source, new
                     VM and collector or Hyper-V host that belong to no job
                     (enrolling, reporting in, connection tests)
  versions.txt       hcimig, Go and platform versions of the manager and nodes
  os-results.jsonl   one flat line for this machine: source platform and route,
                     the system, what the adaptation did, the guest tools
                     install in the new VM (its reports) - made to be put side
                     by side with the same file from other sites
  README.txt         this file

Source platforms marked "untested" in versions.txt (Hyper-V and Nutanix AHV
agentless) were built from the vendor's documentation and have not yet been
run against a real system: this bundle is exactly what is needed to fix them.

What it contains: host names, IP and MAC addresses, disk layouts and sizes,
operating system names, user names of platform logins, VM names and ids.
What it does not contain: passwords, admin tokens, enrollment secrets, job
tokens, session tickets or cookies. They are masked (***) before anything is
written to a log, and masked again when this bundle is built.
`

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, s)
	s = strings.Trim(s, "-.")
	if s == "" {
		s = "job"
	}
	if len(s) > 60 {
		s = s[:60]
	}
	return s
}

type bundleSnap struct {
	job      []byte
	nodes    []byte
	osline   []byte // its os-results.jsonl line (osresults.go)
	versions string
	name     string
	created  time.Time
	state    string
	detail   string
	failed   string
	// limited: the bundle is for a named account that is not an admin:
	// only this job's own events, and only connections in its scope.
	limited bool
	nodes2  map[string]bool // the job's nodes (limited)
	// nodeIDs: the job's source, new VM and the collector or Hyper-V host
	// that reads the source: their own log files go into nodes-tail.jsonl.
	nodeIDs []string
	over    bool // the job failed or finished: its last event ends the window
}

func (m *Manager) snapshot(id string) (*bundleSnap, error) {
	return m.snapshotFor(id, nil)
}

// snapshotFor: the bundle as account a may have it (nil, admin: all).
func (m *Manager) snapshotFor(id string, a *Account) (*bundleSnap, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[id]
	s := &bundleSnap{name: id, limited: a != nil && a.Role != RoleAdmin, nodes2: map[string]bool{}}
	conns := m.connView()
	if s.limited {
		// Only the connections in the account's scope (round 10).
		var keep []map[string]interface{}
		for _, c := range conns {
			if n, _ := c["name"].(string); m.connIn(a, n) {
				keep = append(keep, c)
			}
		}
		conns = keep
	}
	type nodeView struct {
		*Node
		Secret     string `json:"secret,omitempty"`
		NextSecret string `json:"next_secret,omitempty"`
		Online     bool   `json:"online"`
	}
	var nodes []nodeView
	var vb strings.Builder
	fmt.Fprintf(&vb, "manager   hcimig %s, %s, %s/%s\n", m.cfg.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	if j != nil {
		jc := *j
		jc.Token, jc.ToolsKey = "", nil
		js := map[string]interface{}{"job": jc}
		if d := m.Dests[j.Destination]; d != nil {
			js["destination"] = d
		}
		js["connections"] = conns
		// The settings that change how a job runs (pace, retries, zone).
		js["manager_settings"] = m.optionsView()
		s.job, _ = json.MarshalIndent(js, "", "  ")
		s.osline = m.osResultsJSONL(map[string]bool{j.ID: true})
		s.name, s.created, s.state, s.detail = j.Name, j.Created, j.State, j.Detail
		if j.State == "failed" {
			s.failed = j.FailedStep
		}
		s.over = j.State == "failed" || j.State == "done"
		ids := []string{j.SourceNode, j.Receiver}
		if src := m.Nodes[j.SourceNode]; src != nil && src.Via != "" {
			for _, n := range m.Nodes {
				if n.Name == src.Via && (n.Kind == "collector" || n.Kind == "hyperv-host") {
					ids = append(ids, n.ID)
				}
			}
		}
		for _, nid := range ids {
			if nid != "" {
				s.nodeIDs = append(s.nodeIDs, nid)
			}
		}
		for _, nid := range []string{j.SourceNode, j.Receiver} {
			if nid != "" {
				s.nodes2[nid] = true
			}
			if n := m.Nodes[nid]; n != nil {
				nodes = append(nodes, nodeView{Node: n, Online: n.online()})
				about := ""
				if n.Machine != nil {
					about = fmt.Sprintf(", %s %s, %s/%s", n.Machine.OS, n.Machine.Kernel, n.Machine.Platform, n.Machine.Arch)
				}
				fmt.Fprintf(&vb, "%-9s %q (%s): hcimig %s%s\n", roleOf(n.Kind), n.Name, n.ID, n.Version, about)
				if n.Machine != nil && platform.IsUntested(n.Machine.Platform) {
					fmt.Fprintf(&vb, "support   %s source: %s. %s\n", n.Machine.Platform, platform.Untested, platform.UntestedNote)
				}
			}
		}
		for _, c := range conns {
			fmt.Fprintf(&vb, "platform  %v %q: %v\n", c["kind"], c["name"], c["about"])
		}
	} else {
		s.job = []byte(`{"job":null,"note":"the job was removed; only its log is left"}`)
		s.state = "removed"
	}
	s.nodes, _ = json.MarshalIndent(nodes, "", "  ")
	s.versions = vb.String()
	return s, nil
}

// hBundle streams the diagnostics bundle of a job.
func (m *Manager) hBundle(w http.ResponseWriter, r *http.Request, id string) {
	snap, _ := m.snapshotFor(id, acctOf(r))
	if snap.state == "removed" && len(m.store.jobFiles(id)) == 0 {
		fail(w, 404, errors.New("no such job"))
		return
	}
	tmp, err := os.MkdirTemp(m.store.dir, ".bundle-")
	if err != nil {
		fail(w, 500, err)
		return
	}
	defer os.RemoveAll(tmp)
	if err := m.prepareBundle(tmp, id, snap); err != nil {
		fail(w, 500, err)
		return
	}
	fn := fmt.Sprintf("hcimig-%s-%s.tar.gz", safeName(snap.name), time.Now().Format("2006-01-02-1504"))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fn+`"`)
	w.Header().Set("Cache-Control", "no-store")
	if err := writeBundle(w, tmp, strings.TrimSuffix(fn, ".tar.gz")); err != nil {
		m.tr.Event(trace.Warn, "api", "sending the diagnostics bundle failed", trace.F{"job": id, "error": err.Error()})
	}
}

var bundleOrder = []string{"README.txt", "steps.txt", "trail.txt", "trail.jsonl", "job.json", "nodes.json", "manager-tail.jsonl", "nodes-tail.jsonl", "versions.txt", "os-results.jsonl"}

// Bounds of a bundle (before compression): the job's trail (debug and
// progress lines past it are left out), and each tail file (its newest
// part is kept).
var (
	bundleTrailCap = 200 << 20
	bundleTailCap  = 30 << 20
)

// tailInto writes the redacted events of files that pass keep into path:
// the newest bundleTailCap bytes of them. Only that much is held at a time.
func tailInto(path string, files []string, keep func(*trace.Event) bool) error {
	var lines [][]byte
	size, first := 0, 0
	scanFiles(files, func(e *trace.Event, _ []byte) bool {
		if !keep(e) {
			return true
		}
		r := e.Redacted()
		ln := trace.MarshalLine(&r)
		lines = append(lines, ln)
		size += len(ln)
		for size > bundleTailCap && first < len(lines) {
			size -= len(lines[first])
			lines[first] = nil
			first++
		}
		if first > 4096 && first > len(lines)/2 {
			lines, first = append([][]byte(nil), lines[first:]...), 0
		}
		return true
	})
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 256<<10)
	for _, ln := range lines[first:] {
		w.Write(ln)
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeBundle streams the prepared files as a .tar.gz under dir prefix/.
func writeBundle(w io.Writer, tmp, prefix string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, name := range bundleOrder {
		p := filepath.Join(tmp, name)
		st, err := os.Stat(p)
		if err != nil {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: prefix + "/" + name, Mode: 0o600, Size: st.Size(), ModTime: time.Now(), Typeflag: tar.TypeReg}
		if err := tw.WriteHeader(h); err != nil {
			f.Close()
			return err
		}
		_, err = io.CopyN(tw, f, st.Size())
		f.Close()
		if err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// stepRow is one line of steps.txt.
type stepRow struct {
	pass       int
	step       string
	disk       string
	where      string
	start      time.Time
	durMS      int64
	result     string
	firstError string
	seen       int
}

func fieldStr(f map[string]interface{}, k string) string {
	if v, ok := f[k]; ok && v != nil {
		switch x := v.(type) {
		case float64:
			return fmt.Sprintf("%d", int64(x))
		}
		return fmt.Sprint(v)
	}
	return ""
}

// steps folds a job's events into one row per (pass, step, disk).
type stepTable struct {
	rows  map[string]*stepRow
	order []string
	n     int
}

func (t *stepTable) add(e *trace.Event) {
	if e.Step == "" || e.Ph == "" || e.Ph == trace.PhProgress {
		return
	}
	disk := ""
	if e.F != nil {
		if d := fieldStr(e.F, "disk"); d != "" {
			disk = d
			if dn := fieldStr(e.F, "disk_name"); dn != "" {
				disk += " (" + filepath.Base(dn) + ")"
			}
		}
	}
	key := fmt.Sprintf("%d|%s|%s|%s", e.Pass, e.Step, disk, e.NodeID)
	r := t.rows[key]
	if r == nil {
		t.n++
		r = &stepRow{pass: e.Pass, step: e.Step, disk: disk, where: e.Role + "/" + e.Node, start: e.When(), result: "running/unfinished"}
		if t.rows == nil {
			t.rows = map[string]*stepRow{}
		}
		t.rows[key] = r
		t.order = append(t.order, key)
	}
	r.seen++
	switch e.Ph {
	case trace.PhOK:
		if r.result != "FAILED" {
			r.result = "ok"
		}
		r.durMS = e.DurMS
	case trace.PhSkip:
		r.result, r.durMS = "skipped", e.DurMS
		if r.firstError == "" {
			r.firstError = "(" + e.Msg + ")"
		}
	case trace.PhFail:
		r.result, r.durMS = "FAILED", e.DurMS
		if r.firstError == "" || strings.HasPrefix(r.firstError, "(") {
			r.firstError = e.Err
			if r.firstError == "" {
				r.firstError = e.Msg
			}
		}
	}
	if e.Ph == trace.PhStart && e.When().Before(r.start) {
		r.start = e.When()
	}
}

func dur(ms int64) string {
	if ms <= 0 {
		return "-"
	}
	d := time.Duration(ms) * time.Millisecond
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return d.Round(time.Second).String()
}

func (t *stepTable) write(w io.Writer, snap *bundleSnap, id string) {
	// Rows by pass, then in the order they were first seen.
	sort.SliceStable(t.order, func(a, b int) bool { return t.rows[t.order[a]].pass < t.rows[t.order[b]].pass })
	fmt.Fprintf(w, "hcimig diagnostics: job %q (%s)\nstate: %s\n", snap.name, id, snap.state)
	if snap.detail != "" {
		fmt.Fprintf(w, "detail: %s\n", trace.Redact(snap.detail))
	}
	var failed []*stepRow
	for _, k := range t.order {
		if r := t.rows[k]; r.result == "FAILED" {
			failed = append(failed, r)
		}
	}
	if snap.failed != "" {
		fmt.Fprintf(w, "stopped at: %s\n", snap.failed)
	}
	if len(failed) > 0 {
		fmt.Fprintf(w, "\nFAILED STEPS (%d):\n", len(failed))
		for _, r := range failed {
			fmt.Fprintf(w, "  pass %d  %s%s on %s: %s\n", r.pass, r.step, map[bool]string{true: " disk " + r.disk, false: ""}[r.disk != ""], r.where, oneLine(r.firstError))
		}
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "PASS\tSTEP\tDISK\tWHERE\tSTART (manager clock, %s)\tDURATION\tRESULT\tFIRST ERROR\n", ZoneLabel(showZone(), time.Now()))
	for _, k := range t.order {
		r := t.rows[k]
		fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.pass, r.step, dash(r.disk), r.where, r.start.In(showZone()).Format("2006-01-02 15:04:05.000"), dur(r.durMS), r.result, oneLine(r.firstError))
	}
	tw.Flush()
	if len(t.order) == 0 {
		fmt.Fprintln(w, "(no steps recorded for this job)")
	}
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

// fieldTime: a field value that is a time as Go writes one
// ("2026-12-11 03:21:02.09 +0000 UTC") or in RFC 3339. A trail line shows
// it in the zone of the line (the lab, release 143: last_seen, from, to,
// paused_since in "+0000 UTC" on lines whose time was local).
func fieldTime(s string) (time.Time, bool) {
	if len(s) < 20 || len(s) > 64 || s[4] != '-' || s[7] != '-' {
		return time.Time{}, false
	}
	if i := strings.Index(s, " m="); i > 0 {
		s = s[:i] // Go's monotonic reading
	}
	for _, layout := range []string{"2006-01-02 15:04:05.999999999 -0700 MST", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// TrailLine formats one event for trail.txt in the zone of Settings.
func TrailLine(e *trace.Event) string { return TrailLineIn(e, showZone()) }

// TrailLineIn formats one event: its time on the manager's clock (a node's
// own time corrected by how far its clock is off) in zone l with the
// offset, the pass ("p0": before the first copy), who, the step, the level,
// the message, the duration, the error and the fields.
func TrailLineIn(e *trace.Event, l *time.Location) string {
	who := e.Role
	if e.Node != "" {
		who += "/" + e.Node
	}
	if off := time.Duration(e.Skew) * time.Millisecond; off >= clockWarnAfter || off <= -clockWarnAfter {
		// Only when it matters; the node.clock warning says the rest.
		who += fmt.Sprintf(" (clock %+.0fm)", -off.Minutes())
	}
	step := e.Step
	if e.Ph != "" {
		step += ":" + e.Ph
	}
	var b strings.Builder
	// The message in the zone of the line's own time (the lab, release
	// 142: "trying again at 00:01 UTC" under a header that said local
	// time); the error, a guest's or a platform's words, stays as it is.
	fmt.Fprintf(&b, "%s  p%-2d %-26.26s  %-28s %-5s  %s", e.When().In(l).Format("2006-01-02 15:04:05.000 -07:00"), e.Pass, who, dash(step), e.Level, LocalTimes(e.Msg, l, e.When()))
	if e.DurMS > 0 {
		fmt.Fprintf(&b, "  (%s)", dur(e.DurMS))
	}
	if e.Err != "" && !strings.Contains(e.Msg, e.Err) {
		fmt.Fprintf(&b, "  ERROR: %s", e.Err)
	}
	if len(e.F) > 0 {
		keys := make([]string, 0, len(e.F))
		for k := range e.F {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			v, _ := json.Marshal(e.F[k])
			if s, ok := e.F[k].(string); ok {
				if t, ok := fieldTime(s); ok {
					v, _ = json.Marshal(t.In(l).Format("2006-01-02 15:04:05.999 -07:00"))
				}
			}
			parts = append(parts, k+"="+string(v))
		}
		b.WriteString("  {" + strings.Join(parts, " ") + "}")
	}
	return strings.ReplaceAll(b.String(), "\n", " ⏎ ")
}

// writeTrail writes a job's trail.txt and steps.txt into dir, and
// trail.jsonl when jsonl is set: the events from since on (zero: all of
// them). steps.txt counts every event either way. Every event is decoded
// and redacted again on the way (defence in depth). last is the receive
// time of the job's newest event.
func (m *Manager) writeTrail(dir, id string, snap *bundleSnap, jsonl bool, since time.Time) (last time.Time, err error) {
	create := func(name string) (*os.File, *bufio.Writer, error) {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, nil, err
		}
		return f, bufio.NewWriterSize(f, 256<<10), nil
	}
	var jf *os.File
	var jw *bufio.Writer
	if jsonl {
		if jf, jw, err = create("trail.jsonl"); err != nil {
			return last, err
		}
	}
	tf, tw, err := create("trail.txt")
	if err != nil {
		if jf != nil {
			jf.Close()
		}
		return last, err
	}
	var steps stepTable
	written, skipped, before := 0, 0, 0
	scanFiles(m.store.jobFiles(id), func(e *trace.Event, _ []byte) bool {
		if e.RT.After(last) {
			last = e.RT
		}
		r := e.Redacted()
		steps.add(&r)
		if !since.IsZero() && e.RT.Before(since) {
			before++
			return true
		}
		// Past the cap only what a person reads: info and above, no
		// progress ticks. Warnings and failures are always in.
		if written > bundleTrailCap && (trace.LevelRank(r.Level) < 1 || r.Ph == trace.PhProgress) {
			skipped++
			return true
		}
		line := trace.MarshalLine(&r)
		written += len(line)
		if jsonl {
			jw.Write(line)
		}
		tw.WriteString(TrailLine(&r) + "\n")
		return true
	})
	if before > 0 {
		fmt.Fprintf(tw, "(%d earlier events of this machine are not in this file: it holds the events since %s; steps.txt counts them all, and the machine's own diagnostics has every one)\n", before, since.In(showZone()).Format("2006-01-02 15:04 -07:00"))
	}
	if skipped > 0 {
		fmt.Fprintf(tw, "(%d debug and progress events after the first %d MB are not in this bundle: the bundle is kept small enough to send)\n", skipped, bundleTrailCap>>20)
	}
	for _, c := range []struct {
		f *os.File
		w *bufio.Writer
	}{{jf, jw}, {tf, tw}} {
		if c.f == nil {
			continue
		}
		c.w.Flush()
		c.f.Close()
	}
	sf, sw, err := create("steps.txt")
	if err != nil {
		return last, err
	}
	steps.write(sw, snap, id)
	sw.Flush()
	return last, sf.Close()
}

// prepareBundle writes the bundle's files into tmp. Every event is decoded
// and redacted again on the way (defence in depth).
func (m *Manager) prepareBundle(tmp, id string, snap *bundleSnap) error {
	last, err := m.writeTrail(tmp, id, snap, true, time.Time{})
	if err != nil {
		return err
	}
	// The manager's own events, and the job's nodes' events that belong to
	// no job, from 10 minutes before the job was created until it ended
	// (plus 10 minutes) or now: the newest part when there is more than the
	// cap, so the failure is always in it.
	from := snap.created.Add(-10 * time.Minute)
	to := time.Time{}
	if snap.over && !last.IsZero() {
		to = last.Add(10 * time.Minute)
	}
	keep := func(e *trace.Event) bool {
		return !e.RT.Before(from) && (to.IsZero() || !e.RT.After(to))
	}
	if err := tailInto(filepath.Join(tmp, "manager-tail.jsonl"), trace.Segments(filepath.Join(m.store.dir, "manager.jsonl")), func(e *trace.Event) bool {
		if !keep(e) {
			return false
		}
		// Another job's or the manager's own: not for a limited account.
		return !snap.limited || e.Job == id || snap.nodes2[e.NodeID]
	}); err != nil {
		return err
	}
	var nodeFiles []string
	for _, nid := range snap.nodeIDs {
		nodeFiles = append(nodeFiles, trace.Segments(filepath.Join(m.store.dir, "node-"+safeID(nid)+".jsonl"))...)
	}
	if err := tailInto(filepath.Join(tmp, "nodes-tail.jsonl"), nodeFiles, keep); err != nil {
		return err
	}

	files := map[string][]byte{
		"README.txt":   []byte(bundleReadme),
		"job.json":     trace.RedactJSON(snap.job),
		"nodes.json":   trace.RedactJSON(snap.nodes),
		"versions.txt": []byte(trace.Redact(snap.versions)),
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(tmp, name), append(b, '\n'), 0o600); err != nil {
			return err
		}
	}
	// One line once the machine was cut over; empty before.
	return os.WriteFile(filepath.Join(tmp, "os-results.jsonl"), []byte(trace.Redact(string(snap.osline))), 0o600)
}
