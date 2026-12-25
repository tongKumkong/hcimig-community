package manager

// The agent's install command reports to the manager (POST
// /api/node/install, with the node's own credentials: no new
// unauthenticated surface).
//
// The install command enrols, leaves a service behind and used to say
// "installed" as soon as the service was written. On the lab (release 42,
// 2026-12-03) that was twice untrue: under SELinux the service ran confined
// and could not connect, and on Windows "schtasks /Run" succeeded while
// nothing started. The manager only saw the node go offline. Now:
//
//	begin   the installer is about to write the service (the manager notes
//	        the time)
//	wait    has a registration from the service come since? (the service
//	        registers with Service set; the installer itself does not)
//	done    how it ended: how the service was installed, whether it was
//	        seen and after how long, and on failure the evidence
//	uninstall       what "hcimig agent --uninstall" removed and left: the
//	                machine counts as silent from then on
//	update-failed   why a self-update did not end on the new version
//
// Every text is untrusted, capped and masked like any log.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// NodeInstall is what the manager knows of an agent's install (API: the
// node's install).
type NodeInstall struct {
	At       time.Time         `json:"at"`                // the installer began
	How      string            `json:"how,omitempty"`     // systemd | rc.local | windows-task
	State    string            `json:"state"`             // waiting | installed | not-seen | failed | unconfirmed | installed-late
	OK       *bool             `json:"ok,omitempty"`      // nil while waiting
	Seconds  *int              `json:"seconds,omitempty"` // until the service was seen
	Text     string            `json:"text,omitempty"`    // reason and evidence (failure)
	Program  string            `json:"program,omitempty"`
	Replaced bool              `json:"replaced,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	// ServiceSeen: the first registration from the service since At.
	ServiceSeen *time.Time `json:"service_seen,omitempty"`
	// Done: when the installer reported its end.
	Done *time.Time `json:"done,omitempty"`
}

// InstallReport is what the agent sends.
type InstallReport struct {
	Phase    string            `json:"phase"`
	How      string            `json:"how,omitempty"`
	Program  string            `json:"program,omitempty"`
	Replaced bool              `json:"replaced,omitempty"`
	Outcome  string            `json:"outcome,omitempty"` // installed | not-seen | failed | unconfirmed
	Seconds  *int              `json:"seconds,omitempty"`
	Reason   string            `json:"reason,omitempty"`
	Evidence string            `json:"evidence,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Removed  []string          `json:"removed,omitempty"`
	Left     []string          `json:"left,omitempty"`
	NotFound []string          `json:"not_found,omitempty"`
	Version  string            `json:"version,omitempty"`
}

// installNotSeenAfter: an install that began and never said how it ended,
// with no registration from its service, is a problem after this long.
var installNotSeenAfter = 15 * time.Minute

var installEnvKeys = []string{"os_name", "os_id", "os_version", "kernel", "arch", "init", "selinux", "apparmor", "firmware", "edition", "build", "ps_version"}

// hNodeInstall: POST /api/node/install (node credentials).
func (m *Manager) hNodeInstall(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	id, secret := nodeAuth(r)
	var in InstallReport
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil {
		fail(w, 400, errors.New("the report is not JSON (64 KiB at most)"))
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes[id]
	if n == nil || !m.secretOK(n, secret) {
		fail(w, http.StatusUnauthorized, errors.New("unknown node: enroll again"))
		return
	}
	out, err := m.installReport(n, &in, time.Now())
	if err != nil {
		fail(w, 400, err)
		return
	}
	writeJSON(w, 200, out)
}

// installReport records one report. m.mu held.
func (m *Manager) installReport(n *Node, in *InstallReport, now time.Time) (map[string]interface{}, error) {
	f := trace.F{"node": n.Name, "node_id": n.ID}
	switch in.Phase {
	case "begin":
		n.Install = &NodeInstall{At: now, State: "waiting", How: clean(in.How, 30, false), Program: clean(in.Program, 300, false), Replaced: in.Replaced, Env: m.installEnv(n, in.Env)}
		f["how"], f["program"], f["replaced"] = n.Install.How, n.Install.Program, in.Replaced
		m.tr.Event(trace.Info, "agent.install", fmt.Sprintf("the install command on %s enrolled and is installing the service (%s)", n.Name, firstOf(n.Install.How, "how not said")), f)
		if n.Service {
			// The installer registered without Service just before; a
			// registration with it since is the service (a begin that
			// could only be sent late).
			m.installServiceSeen(n, now)
		}
		m.save()
		return map[string]interface{}{"ok": true, "now": now}, nil
	case "wait":
		i := n.Install
		if i == nil {
			return nil, errors.New("no install began for this node")
		}
		out := map[string]interface{}{"seen": i.ServiceSeen != nil}
		if i.ServiceSeen != nil {
			out["seen_at"] = *i.ServiceSeen
			out["after_seconds"] = int(i.ServiceSeen.Sub(i.At).Seconds())
		}
		return out, nil
	case "done":
		i := n.Install
		if i == nil {
			i = &NodeInstall{At: now}
			n.Install = i
		}
		t := now
		i.Done = &t
		if in.How != "" {
			i.How = clean(in.How, 30, false)
		}
		if in.Program != "" {
			i.Program = clean(in.Program, 300, false)
		}
		i.Replaced = i.Replaced || in.Replaced
		if env := m.installEnv(n, in.Env); len(env) > 0 {
			i.Env = env
		}
		oc := clean(in.Outcome, 20, false)
		ok := oc == "installed" || (oc == "unconfirmed" && i.ServiceSeen != nil)
		if i.ServiceSeen != nil {
			ok, oc = true, "installed"
			s := int(i.ServiceSeen.Sub(i.At).Seconds())
			i.Seconds = &s
		} else if in.Seconds != nil {
			i.Seconds = in.Seconds
		}
		switch oc {
		case "installed", "not-seen", "failed", "unconfirmed":
		default:
			oc = "failed"
		}
		i.State, i.OK = oc, &ok
		text := clean(in.Reason, 600, false)
		if ev := clean(in.Evidence, 16<<10, true); ev != "" {
			text = strings.TrimSpace(text + "\n" + ev)
		}
		i.Text = text
		f["how"], f["outcome"], f["program"], f["replaced"] = i.How, oc, i.Program, i.Replaced
		if i.Seconds != nil {
			f["seconds"] = *i.Seconds
		}
		for k, v := range i.Env {
			f["env_"+k] = v
		}
		if text != "" {
			f["evidence"] = text
		}
		switch oc {
		case "installed":
			m.tr.Event(trace.Info, "agent.install", fmt.Sprintf("the service on %s reached the manager (%s, %s after the install began): installed", n.Name, i.How, secsOr(i.Seconds)), f)
		case "unconfirmed":
			m.tr.Event(trace.Warn, "agent.install-failed", fmt.Sprintf("the install on %s could not ask the manager whether its service arrived (%s); the service has not been seen yet", n.Name, firstOf(clean(in.Reason, 200, false), "no reason given")), f)
		default:
			m.tr.Event(trace.Warn, "agent.install-failed", fmt.Sprintf("installed on %s, but its service has not reached the manager: %s", n.Name, firstOf(clean(in.Reason, 300, false), "no reason given")), f)
		}
		m.save()
		return map[string]interface{}{"ok": true, "state": oc}, nil
	case "uninstall":
		lim := func(s []string) []string {
			var out []string
			for i, v := range s {
				if i >= 50 {
					break
				}
				out = append(out, clean(v, 300, false))
			}
			return out
		}
		res := &UninstallResult{State: "removed", Removed: lim(in.Removed), Left: lim(in.Left), NotFound: lim(in.NotFound), Detail: removedByHand}
		f["removed"], f["left"], f["not_found"] = res.Removed, res.Left, res.NotFound
		lvl, msg := trace.Info, fmt.Sprintf("hcimig agent --uninstall on %s removed %d item(s)", n.Name, len(in.Removed))
		if len(in.Left) > 0 {
			res.State = "partial"
			lvl, msg = trace.Warn, msg+fmt.Sprintf("; %d left: %s", len(in.Left), strings.Join(res.Left, "; "))
		}
		m.tr.Event(lvl, "agent.uninstall", msg, f)
		n.switchedOff() // nothing runs there now (a Hyper-V host's too)
		if n.Kind == "agent" {
			m.uninstalled(n, res)
			m.save()
		}
		n.poke() // said on a copy of its machine: the one that runs asks again at once
		return map[string]interface{}{"ok": true}, nil
	case "update-failed":
		why := clean(in.Reason, 600, false)
		f["to"], f["reason"] = clean(in.Version, 40, false), why
		if n.Kind == "hyperv-host" {
			if u := n.Updating; u != nil {
				u.Error, u.committed = "the host service says: "+why, false
			}
			m.tr.Event(trace.Warn, "hyperv-host.update-failed", fmt.Sprintf("the Hyper-V host service on %s could not update itself to %s: %s; the old service goes on, and its readers are started again", n.Name, clean(in.Version, 40, false), why), f)
			m.save()
			return map[string]interface{}{"ok": true}, nil
		}
		if strings.HasPrefix(why, SourceBusy) {
			m.updatePutOff(n, strings.TrimPrefix(strings.TrimPrefix(why, SourceBusy), ": "))
			m.save()
			return map[string]interface{}{"ok": true}, nil
		}
		if u := n.Updating; u != nil {
			u.Error = "the agent says: " + why
		}
		m.tr.Event(trace.Warn, "agent.update-failed", fmt.Sprintf("the agent %s could not update itself to %s: %s", n.Name, clean(in.Version, 40, false), why), f)
		m.save()
		return map[string]interface{}{"ok": true}, nil
	case "update-ready":
		// A Hyper-V host service has the new program and asks whether it
		// may stop its readers now (hostupdate.go).
		return m.hostUpdateReady(n, clean(in.Version, 40, false)), nil
	}
	return nil, errors.New("phase: begin | wait | done | uninstall | update-failed | update-ready")
}

func secsOr(s *int) string {
	if s == nil {
		return "time not known"
	}
	return fmt.Sprintf("%d s", *s)
}

// installEnv: what the agent says of its system, completed by its
// inventory. m.mu held.
func (m *Manager) installEnv(n *Node, in map[string]string) map[string]string {
	env := map[string]string{}
	for _, k := range installEnvKeys {
		if v := clean(in[k], 200, false); v != "" {
			env[k] = v
		}
	}
	if mc := n.Machine; mc != nil {
		for k, v := range map[string]string{"os_name": mc.OS, "kernel": mc.Kernel, "arch": mc.Arch, "firmware": mc.Firmware} {
			if env[k] == "" && v != "" {
				env[k] = v
			}
		}
	}
	return env
}

// installServiceSeen: at a registration from the service. m.mu held.
func (m *Manager) installServiceSeen(n *Node, now time.Time) {
	i := n.Install
	if i == nil || i.ServiceSeen != nil {
		return
	}
	t := now
	i.ServiceSeen = &t
	s := int(now.Sub(i.At).Seconds())
	i.Seconds = &s
	if i.State == "not-seen" || i.State == "failed" || i.State == "unconfirmed" {
		ok := true
		i.State, i.OK = "installed-late", &ok
		m.tr.Event(trace.Info, "agent.install", fmt.Sprintf("the service on %s reached the manager after all, %d s after the install began", n.Name, s),
			trace.F{"node": n.Name, "node_id": n.ID, "seconds": s})
	}
}

// installProblem: the sentence for the problem list ("" when none). m.mu held.
func installProblem(n *Node, now time.Time) string {
	i := n.Install
	if i == nil || i.ServiceSeen != nil || n.Kind != "agent" {
		return ""
	}
	reason := ""
	switch i.State {
	case "not-seen", "failed", "unconfirmed":
		reason = strings.SplitN(i.Text, "\n", 2)[0]
	case "waiting":
		if now.Sub(i.At) < installNotSeenAfter {
			return ""
		}
		reason = "the install command did not say how it ended"
	default:
		return ""
	}
	if reason == "" {
		reason = "no reason was reported"
	}
	what := "on the machine, look at the service (Linux: systemctl status hcimig-agent; Windows: the task hcimig-agent in Task Scheduler) and its log, then run the install command again"
	return fmt.Sprintf("installed on %s, but its service has not reached the manager: %s. What to do: %s", n.Name, reason, what)
}

// installResults: the agent-install lines of os-results.jsonl. m.mu held.
func (m *Manager) installResults() []*osResult {
	var out []*osResult
	for _, n := range m.Nodes {
		i := n.Install
		if i == nil || n.Kind != "agent" {
			continue
		}
		at := i.At
		r := &osResult{Kind: "agent-install", At: &at, Install: &osInstall{How: i.How, OK: i.OK != nil && *i.OK || i.ServiceSeen != nil, Seen: i.Seconds,
			Replaced: i.Replaced, Version: n.Version, Env: i.Env}}
		if i.ServiceSeen == nil {
			r.Install.Seen = nil
			r.Install.Reason = i.State
		}
		if mc := n.Machine; mc != nil {
			r.Source = map[string]string{"platform": mc.Platform}
			r.OS = map[string]string{"name": mc.OS, "kernel": mc.Kernel, "arch": mc.Arch, "firmware": mc.Firmware}
			for k, v := range r.OS {
				if v == "" {
					delete(r.OS, k)
				}
			}
		}
		out = append(out, r)
	}
	return out
}
