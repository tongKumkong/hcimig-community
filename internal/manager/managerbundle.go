package manager

// GET /api/bundle: the manager's own diagnostics, for problems that happen
// before any machine exists (a sign-in to HCI or vSphere, a destination, a
// node that never appears, the public listener). Same redaction as the job
// bundle.

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

const managerBundleReadme = `hcimig manager diagnostics
==========================

One file with everything of the last 24 hours, to send to whoever helps you:
the manager's own log and the copy log of every machine.

  manager.jsonl      the manager's events of the last 24 hours (at most 20 000),
                     one JSON line each: sign-ins to HCI / vSphere / Nutanix,
                     destination checks, nodes enrolling or refused, the public
                     listener (machines at other sites), the relay, the scheduler
  node-<id>.jsonl    the same for each node's events not tied to a machine
                     (the 200 nodes that wrote last, at most 2 000 events each;
                     nodes-omitted.txt names the others)
  machines/<name>-<id>/
                     one folder per machine that wrote in the last 24 hours
                     (the 50 that wrote last, about 300 MB of text at most;
                     machines-omitted.txt names the others):
                       steps.txt   every step of the migration: how often, how
                                   long, the last result (the whole migration)
                       trail.txt   every event of the last 24 hours, one line
                                   each: the manager, the source, the new VM
                       job.json    the machine's settings and state
  system.log         the system log of the manager's own machine (network,
                     disks, start and stop of services), kept across restarts
                     on its data disk; only when the manager runs from the
                     hcimig boot image with a data disk
  state.json         nodes, a summary of each job, destinations, connections
                     (without logins), the settings for other sites (without
                     join codes) and the room on the manager's data disk
  checks.txt         the last check of each connection and HCI destination: what
                     was tried, what failed, what it blocks and what to do
  versions.txt       hcimig, Go and platform versions of the manager and nodes
  os-results.jsonl   one flat line per machine that was cut over (and per agent
                     install): source platform and route, the system, what the
                     adaptation did, the guest tools install in the new VM. No
                     names or addresses: files from many sites can be put side
                     by side (fields: docs/operations.md section 12)
  README.txt         this file

It contains host names, IP and MAC addresses, VM names and the like. It does
not contain passwords, admin tokens, enrollment secrets, join codes, node
secrets, job tokens, proxy passwords, session tickets or cookies: they are
masked (***) before anything is logged, and again when this file is built.
For one machine only (its whole history, also as JSON lines), download its
own diagnostics from its page.
`

// Tail limits of the manager bundle.
const (
	mbundleMaxAge    = 24 * time.Hour
	mbundleMaxEvents = 20000
	// With thousands of nodes the bundle stays a file one can send: the
	// nodes that wrote last, and fewer events of each.
	mbundleMaxNodes     = 200
	mbundleMaxNodeEvent = 2000
)

// The machines' copy logs in the manager bundle: those that wrote last, and
// no more text than one can still send (it compresses about tenfold).
var (
	mbundleMaxJobs        = 50
	mbundleJobBytes int64 = 300 << 20
)

// addMachineTrails writes machines/<name>-<id>/{steps.txt,trail.txt,job.json}
// for the jobs that wrote since `since`, newest first, and returns the
// files in bundle order.
func (m *Manager) addMachineTrails(tmp string, since time.Time) ([]string, error) {
	type ref struct {
		id, name string
		mod      time.Time
	}
	var refs []ref
	m.mu.Lock()
	for id, j := range m.Jobs {
		refs = append(refs, ref{id: id, name: j.Name})
	}
	m.mu.Unlock()
	live := refs[:0]
	for _, r := range refs {
		for _, p := range m.store.jobFiles(r.id) {
			if fi, err := os.Stat(p); err == nil && fi.ModTime().After(r.mod) {
				r.mod = fi.ModTime()
			}
		}
		if !r.mod.IsZero() && !r.mod.Before(since) {
			live = append(live, r)
		}
	}
	sort.Slice(live, func(a, b int) bool {
		if !live[a].mod.Equal(live[b].mod) {
			return live[a].mod.After(live[b].mod)
		}
		return live[a].id < live[b].id
	})
	var order, omitted []string
	var total int64
	for i, r := range live {
		if i >= mbundleMaxJobs || total >= mbundleJobBytes {
			omitted = append(omitted, r.name+" ("+r.id+")")
			continue
		}
		snap, _ := m.snapshot(r.id)
		dir := "machines/" + safeName(r.name) + "-" + safeID(r.id)
		if err := os.MkdirAll(filepath.Join(tmp, dir), 0o700); err != nil {
			return nil, err
		}
		if _, err := m.writeTrail(filepath.Join(tmp, dir), r.id, snap, false, since); err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(tmp, dir, "job.json"), append(trace.RedactJSON(snap.job), '\n'), 0o600); err != nil {
			return nil, err
		}
		for _, n := range []string{"steps.txt", "trail.txt", "job.json"} {
			if fi, err := os.Stat(filepath.Join(tmp, dir, n)); err == nil {
				total += fi.Size()
			}
			order = append(order, dir+"/"+n)
		}
	}
	if len(omitted) > 0 {
		txt := fmt.Sprintf("%d machines that wrote in the last 24 hours are not in this file (they wrote longest ago, and the file is kept small enough to send). Each has its own diagnostics on its page:\n%s\n", len(omitted), strings.Join(omitted, "\n"))
		if err := os.WriteFile(filepath.Join(tmp, "machines-omitted.txt"), []byte(trace.Redact(txt)), 0o600); err != nil {
			return nil, err
		}
		order = append(order, "machines-omitted.txt")
	}
	return order, nil
}

func (m *Manager) hManagerBundle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		wrongMethod(w, "GET")
		return
	}
	tmp, err := os.MkdirTemp(m.store.dir, ".mbundle-")
	if err != nil {
		fail(w, 500, err)
		return
	}
	defer os.RemoveAll(tmp)
	order, err := m.prepareManagerBundle(tmp)
	if err != nil {
		fail(w, 500, err)
		return
	}
	fn := "hcimig-manager-" + time.Now().Format("2006-01-02-1504") + ".tar.gz"
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+fn+`"`)
	w.Header().Set("Cache-Control", "no-store")
	m.tr.Event(trace.Info, "api", "manager diagnostics downloaded by "+r.RemoteAddr, trace.F{"remote": r.RemoteAddr, "files": order})
	if err := writeBundleFiles(w, tmp, strings.TrimSuffix(fn, ".tar.gz"), order); err != nil {
		m.tr.Event(trace.Warn, "api", "sending the manager diagnostics failed", trace.F{"error": err.Error()})
	}
}

// tailFile writes the last events of a log (age and count limited), redacted.
func tailFile(paths []string, out string, since time.Time) error {
	return tailFileN(paths, out, since, mbundleMaxEvents)
}

func tailFileN(paths []string, out string, since time.Time, max int) error {
	ring := make([][]byte, 0, 1024)
	scanFiles(paths, func(e *trace.Event, _ []byte) bool {
		if e.RT.Before(since) {
			return true
		}
		r := e.Redacted()
		ring = append(ring, trace.MarshalLine(&r))
		if len(ring) > 2*max {
			ring = append(ring[:0], ring[len(ring)-max:]...)
		}
		return true
	})
	if len(ring) > max {
		ring = ring[len(ring)-max:]
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	bw := bufio.NewWriter(f)
	for _, l := range ring {
		bw.Write(l)
	}
	bw.Flush()
	return f.Close()
}

func (m *Manager) prepareManagerBundle(tmp string) ([]string, error) {
	since := time.Now().Add(-mbundleMaxAge)
	order := []string{"README.txt", "manager.jsonl"}
	if err := tailFile(trace.Segments(filepath.Join(m.store.dir, "manager.jsonl")), filepath.Join(tmp, "manager.jsonl"), since); err != nil {
		return nil, err
	}
	nodes, _ := filepath.Glob(filepath.Join(m.store.dir, "node-*.jsonl"))
	mod := map[string]time.Time{}
	for _, p := range nodes {
		if fi, err := os.Stat(p); err == nil {
			mod[p] = fi.ModTime()
		}
	}
	sort.Slice(nodes, func(a, b int) bool {
		if !mod[nodes[a]].Equal(mod[nodes[b]]) {
			return mod[nodes[a]].After(mod[nodes[b]])
		}
		return nodes[a] < nodes[b]
	})
	var omitted []string
	if len(nodes) > mbundleMaxNodes {
		for _, p := range nodes[mbundleMaxNodes:] {
			omitted = append(omitted, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "node-"), ".jsonl"))
		}
		nodes = nodes[:mbundleMaxNodes]
	}
	sort.Strings(nodes)
	for _, p := range nodes {
		name := filepath.Base(p)
		if err := tailFileN(trace.Segments(p), filepath.Join(tmp, name), since, mbundleMaxNodeEvent); err != nil {
			return nil, err
		}
		order = append(order, name)
	}
	if len(omitted) > 0 {
		sort.Strings(omitted)
		txt := fmt.Sprintf("%d nodes whose logs are not in this file (they wrote longest ago); their events are on the manager's data disk:\n%s\n", len(omitted), strings.Join(omitted, "\n"))
		if err := os.WriteFile(filepath.Join(tmp, "nodes-omitted.txt"), []byte(txt), 0o600); err != nil {
			return nil, err
		}
		order = append(order, "nodes-omitted.txt")
	}

	mo, err := m.addMachineTrails(tmp, since)
	if err != nil {
		return nil, err
	}
	order = append(order, mo...)

	m.pubMu.Lock()
	running, perr := m.pub != nil, m.pubErr
	m.pubMu.Unlock()
	disk := map[string]interface{}{"in_memory": m.cfg.DataInMemory}
	if free, size, err := freeRoom(m.cfg.DataDir); err != nil {
		disk["error"] = err.Error()
	} else {
		disk["free_bytes"], disk["size_bytes"] = free, size
	}
	m.mu.Lock()
	var vb strings.Builder
	fmt.Fprintf(&vb, "manager  hcimig %s  %s  %s/%s\n", m.cfg.Version, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	ns := []map[string]interface{}{}
	for _, n := range m.Nodes {
		ns = append(ns, map[string]interface{}{"id": n.ID, "kind": n.Kind, "name": n.Name, "via": n.Via, "remote": n.Remote, "version": n.Version,
			"ips": n.IPs, "macs": n.MACs, "disk_mb": n.DiskMB, "last_seen": n.LastSeen, "online": n.online(), "job_id": n.JobID, "wan": n.WAN,
			"machine": n.Machine, "status": n.Status})
		fmt.Fprintf(&vb, "%-12s %-24s %s\n", n.Kind, n.Name, n.Version)
	}
	sort.Slice(ns, func(i, j int) bool { return ns[i]["name"].(string) < ns[j]["name"].(string) })
	js := []map[string]interface{}{}
	for _, j := range m.Jobs {
		js = append(js, map[string]interface{}{"id": j.ID, "name": j.Name, "state": j.State, "detail": j.Detail, "failed_step": j.FailedStep,
			"source_node": j.SourceNode, "receiver": j.Receiver, "destination": j.Destination, "path": j.Path, "pass_no": j.PassNo,
			"passes": len(j.Passes), "retry_no": j.RetryNo, "retry_at": j.RetryAt, "created": j.Created})
	}
	dests := []*Destination{}
	for _, d := range m.Dests {
		dests = append(dests, d)
	}
	conns := m.connView()
	for _, c := range conns {
		delete(c, "user")
	}
	codes := map[string]int{}
	for _, c := range m.Codes {
		codes[c.state(m.now())]++
	}
	wan := map[string]interface{}{"enabled": m.WAN.Enabled, "listen": m.WAN.Listen, "public_address": m.WAN.PublicAddress, "allow": m.WAN.Allow, "new_vms": m.WAN.NewVMs,
		"last_remote": m.WAN.LastRemote, "running": running, "error": perr, "join_codes_by_state": codes, "refused": m.wanRefused}
	st := map[string]interface{}{"nodes": ns, "jobs": js, "destinations": dests, "connections": conns, "wan": wan, "data_disk": disk,
		"advertise": m.advertise(), "http_port": m.cfg.HTTPPort, "relay_port": m.cfg.RelayPort, "certificate_sha256": m.fp, "now": time.Now()}
	stateJSON, err := json.MarshalIndent(st, "", " ")
	// Every source record caught wrong, whole: what to learn from (trust.go).
	type miss struct {
		Job  string      `json:"job"`
		Name string      `json:"name"`
		Miss *RecordMiss `json:"record_wrong"`
	}
	misses := []miss{}
	for _, j := range m.Jobs {
		if j.RecordWrong != nil {
			misses = append(misses, miss{j.ID, j.Name, j.RecordWrong})
		}
	}
	sort.Slice(misses, func(a, b int) bool { return misses[a].Miss.At.Before(misses[b].Miss.At) })
	missJSON, _ := json.MarshalIndent(map[string]interface{}{"record_missed": misses, "modes": m.recordModesView()}, "", " ")
	osLines := m.osResultsJSONL(nil)
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	checks := m.checksText()
	m.mu.Unlock()
	// The system log of the manager's own machine (the boot image keeps it
	// on the data disk, see bootimg keep-syslog): the last 4 MiB, with
	// secrets masked like everything else in a bundle.
	if sl := systemLogTail(filepath.Join(m.cfg.DataDir, "system-log"), 4<<20); len(sl) > 0 {
		if err := os.WriteFile(filepath.Join(tmp, "system.log"), sl, 0o600); err != nil {
			return nil, err
		}
		order = append(order, "system.log")
	}
	files := map[string][]byte{
		"checks.txt":   []byte(checks),
		"README.txt":   []byte(managerBundleReadme),
		"state.json":   trace.RedactJSON(stateJSON),
		"versions.txt": []byte(trace.Redact(vb.String())),
		"records.json": trace.RedactJSON(missJSON),
	}
	if len(osLines) > 0 {
		files["os-results.jsonl"] = bytes.TrimRight(trace.RedactLines(osLines), "\n")
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(tmp, name), append(b, '\n'), 0o600); err != nil {
			return nil, err
		}
	}
	order = append(order, "state.json", "checks.txt", "versions.txt", "records.json")
	if len(osLines) > 0 {
		order = append(order, "os-results.jsonl")
	}
	return order, nil
}

// writeBundleFiles streams the named files of tmp as a .tar.gz under prefix/.
func writeBundleFiles(w io.Writer, tmp, prefix string, order []string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, name := range order {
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

// systemLogTail returns the end of the kept system log in dir (system.log,
// preceded by system.log.1 when there is room), at most max bytes, cut at a
// line start and with secrets masked. Empty when there is none (a manager
// that does not run from the boot image, or has no data disk).
func systemLogTail(dir string, max int64) []byte {
	var out []byte
	for _, name := range []string{"system.log", "system.log.1"} {
		room := max - int64(len(out))
		if room <= 0 {
			break
		}
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		fi, err := f.Stat()
		if err != nil {
			f.Close()
			continue
		}
		off := int64(0)
		if fi.Size() > room {
			off = fi.Size() - room
		}
		b := make([]byte, fi.Size()-off)
		_, err = f.ReadAt(b, off)
		f.Close()
		if err != nil && err != io.EOF {
			continue
		}
		if off > 0 {
			if i := bytes.IndexByte(b, '\n'); i >= 0 {
				b = b[i+1:]
			}
		}
		out = append(b, out...) // the older file goes in front
	}
	if len(out) == 0 {
		return nil
	}
	return trace.RedactLines(out)
}
