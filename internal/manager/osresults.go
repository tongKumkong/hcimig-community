package manager

// os-results.jsonl: one flat line per cut-over machine (and, kind
// agent-install, per agent install), made to be put side by side across
// sites: which operating systems go through end to end, and where the
// others stop. No names, no addresses, no ids of a customer's machine
// beyond the job id. Fields: docs/operations.md §12.

import (
	"bytes"
	"encoding/json"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type osResult struct {
	Kind  string     `json:"kind"` // migration | agent-install
	Job   string     `json:"job,omitempty"`
	At    *time.Time `json:"at,omitempty"`
	State string     `json:"state,omitempty"`
	// Source: platform (what the reader is: linux, windows, vmware, ...),
	// route (vsphere, hyperv, nutanix, hci, agent), path (direct, relay),
	// destination (hci, scp, manual).
	Source map[string]string `json:"source,omitempty"`
	// OS: the source as its reader saw it (name, kernel, arch, firmware).
	OS      map[string]string      `json:"os,omitempty"`
	Adapt   *osAdapt               `json:"adapt,omitempty"`
	NewVM   map[string]interface{} `json:"new_vm,omitempty"`
	Tools   *osTools               `json:"tools,omitempty"`
	Install *osInstall             `json:"install,omitempty"`
	// OldTools: the old platform's guest tools in the copied system and
	// what became of each; OldToolsNone: the adaptation looked and found
	// none (neither: it did not say).
	OldTools     []osOldTool `json:"old_tools,omitempty"`
	OldToolsNone bool        `json:"old_tools_none,omitempty"`
}

// osOldTool: one product of the old platform (oldtools.go).
type osOldTool struct {
	Name       string `json:"name"`
	Version    string `json:"version,omitempty"`
	State      string `json:"state"`
	Why        string `json:"why,omitempty"` // addresses masked
	Method     string `json:"method,omitempty"`
	Exit       *int   `json:"exit,omitempty"`
	Seconds    *int   `json:"seconds,omitempty"`
	Restart    bool   `json:"restart,omitempty"`
	NetChanged bool   `json:"net_changed,omitempty"`
	PS         string `json:"ps,omitempty"`
}

// osAdapt: what the cutover's adaptation found and did (its RESULT lines).
type osAdapt struct {
	Done       bool     `json:"done"`
	Seconds    int      `json:"seconds,omitempty"`
	System     string   `json:"system,omitempty"` // linux | windows | none
	OSID       string   `json:"os_id,omitempty"`
	OSVersion  string   `json:"os_version,omitempty"`
	OSName     string   `json:"os_name,omitempty"`
	Edition    string   `json:"edition,omitempty"`
	Initramfs  string   `json:"initramfs,omitempty"` // "<tool> ok|failed"
	Virtio     *bool    `json:"virtio,omitempty"`
	VirtioNet  *bool    `json:"virtio_net,omitempty"`
	Network    string   `json:"network,omitempty"` // scheduled | dhcp | platform | not-restored | off
	ToolsSched bool     `json:"tools_scheduled"`
	NotAdapted string   `json:"not_adapted,omitempty"`
	Warnings   int      `json:"warnings"`
	Warn       []string `json:"warn,omitempty"` // at most 10, addresses masked
}

// osTools: the guest tools install in the new VM.
type osTools struct {
	Platform         string            `json:"platform,omitempty"` // the job's tools field
	PlatformAfter    *int              `json:"platform_seen_after_seconds,omitempty"`
	Result           string            `json:"result,omitempty"` // the last report's event; "no-report"
	Reports          int               `json:"reports,omitempty"`
	FirstReportAfter *int              `json:"first_report_after_seconds,omitempty"`
	Tries            int               `json:"tries,omitempty"`
	FailedTries      int               `json:"failed_tries,omitempty"`
	Exit             *int              `json:"exit,omitempty"`
	Stage            string            `json:"stage,omitempty"`
	Seconds          *int              `json:"seconds,omitempty"`
	TLS              string            `json:"tls,omitempty"`
	Installer        string            `json:"installer,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
}

var (
	reIPv4 = regexp.MustCompile(`\b\d{1,3}(\.\d{1,3}){3}\b`)
	reMAC  = regexp.MustCompile(`(?i)\b[0-9a-f]{2}([:-][0-9a-f]{2}){5}\b`)
)

// maskLine takes out what could name a customer's machine.
func maskLine(s string, names ...string) string {
	for _, n := range names {
		if len(n) >= 3 {
			s = strings.ReplaceAll(s, n, "<name>")
		}
	}
	s = reIPv4.ReplaceAllString(s, "<ip>")
	s = reMAC.ReplaceAllString(s, "<mac>")
	return clean(s, 200, false)
}

// adaptOf reads the adaptation's log (RESULT lines, WARN lines).
func adaptOf(p *Pass, names ...string) *osAdapt {
	a := &osAdapt{Done: p.Finalized, Seconds: int(p.Seconds), ToolsSched: p.Tools}
	for _, l := range strings.Split(p.Finalize, "\n") {
		l = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(l), "[finalize]"))
		switch {
		case strings.HasPrefix(l, "RESULT os="):
			f := strings.SplitN(strings.TrimPrefix(l, "RESULT os="), "|", 4)
			for len(f) < 4 {
				f = append(f, "")
			}
			a.System = clean(f[0], 20, false)
			if a.System == "windows" {
				a.OSName, a.OSVersion, a.Edition = clean(f[1], 120, false), clean(f[2], 40, false), clean(f[3], 60, false)
			} else {
				a.OSID, a.OSVersion, a.OSName = clean(f[1], 40, false), clean(f[2], 40, false), clean(f[3], 120, false)
			}
		case strings.HasPrefix(l, "RESULT initramfs="):
			a.Initramfs = clean(strings.TrimPrefix(l, "RESULT initramfs="), 60, false)
		case strings.HasPrefix(l, "RESULT virtio="):
			v := strings.HasPrefix(strings.TrimPrefix(l, "RESULT virtio="), "yes")
			a.Virtio = &v
		case strings.HasPrefix(l, "RESULT virtio_net="):
			v := strings.HasPrefix(strings.TrimPrefix(l, "RESULT virtio_net="), "yes")
			a.VirtioNet = &v
		case strings.HasPrefix(l, "RESULT network="):
			a.Network = strings.Fields(strings.TrimPrefix(l, "RESULT network=") + " ")[0]
		case strings.HasPrefix(l, "RESULT adapted=none"):
			a.System = "none"
		case strings.HasPrefix(l, "RESULT warnings="):
			a.Warnings, _ = strconv.Atoi(strings.TrimPrefix(l, "RESULT warnings="))
		case strings.HasPrefix(l, "WARN: "):
			if len(a.Warn) < 10 {
				a.Warn = append(a.Warn, maskLine(strings.TrimPrefix(l, "WARN: "), names...))
			}
			if !strings.Contains(p.Finalize, "RESULT warnings=") {
				a.Warnings++
			}
		}
	}
	return a
}

// osResultOf is the line of a job that had a cutover (nil: none yet).
// m.mu held.
func (m *Manager) osResultOf(j *Job) *osResult {
	var fp *Pass
	for i := len(j.Passes) - 1; i >= 0; i-- {
		if j.Passes[i].Final {
			fp = &j.Passes[i]
			break
		}
	}
	if fp == nil {
		return nil
	}
	at := fp.Start
	r := &osResult{Kind: "migration", Job: j.ID, At: &at, State: j.State, Source: map[string]string{"path": j.Path}}
	names := []string{j.Name}
	if j.VM != nil {
		names = append(names, j.VM.Name)
	}
	if d := m.Dests[j.Destination]; d != nil {
		r.Source["destination"] = d.Driver
	}
	if j.Origin != nil {
		r.Source["route"] = j.Origin.Platform
	}
	if n := m.Nodes[j.SourceNode]; n != nil {
		names = append(names, n.Name)
		if n.Origin != nil && r.Source["route"] == "" {
			r.Source["route"] = n.Origin.Platform
		}
		if mc := n.Machine; mc != nil {
			names = append(names, mc.Hostname)
			r.Source["platform"] = mc.Platform
			r.OS = map[string]string{"name": mc.OS, "kernel": mc.Kernel, "arch": mc.Arch, "firmware": mc.Firmware}
			for k, v := range r.OS {
				if v == "" {
					delete(r.OS, k)
				}
			}
		}
	}
	r.Adapt = adaptOf(fp, names...)
	r.Adapt.NotAdapted = j.NotAdapted
	r.Adapt.Seconds = int(j.AdaptSec)
	if j.ToolsSince != nil {
		r.NewVM = map[string]interface{}{"started": true}
	}
	if j.NICAfter != "" {
		// The cards the system met at its first start, and why.
		if r.NewVM == nil {
			r.NewVM = map[string]interface{}{}
		}
		r.NewVM["nic_model"], r.NewVM["nic_why"] = j.NICAfter, j.NICWhy
	}
	r.OldToolsNone = fp.OldTools == "none"
	for i := range j.OldTools {
		o := &j.OldTools[i]
		r.OldTools = append(r.OldTools, osOldTool{Name: o.Name, Version: o.Version, State: o.State, Why: maskLine(o.Why, names...),
			Method: o.Method, Exit: o.Exit, Seconds: o.Seconds, Restart: o.Restart, NetChanged: o.NetChanged, PS: o.PS})
	}
	if fp.Tools || j.Tools != "" || j.ToolsReport != nil {
		t := &osTools{Platform: j.Tools, Result: "no-report"}
		if j.ToolsSince != nil && j.ToolsSeen != nil {
			s := int(j.ToolsSeen.Sub(*j.ToolsSince).Seconds())
			t.PlatformAfter = &s
		}
		if rp := j.ToolsReport; rp != nil {
			t.Result, t.Reports, t.FirstReportAfter, t.Tries, t.FailedTries = rp.Event, rp.Reports, rp.AfterStart, rp.Tries, rp.Fails
			t.Exit, t.Stage, t.Seconds, t.TLS, t.Installer, t.Env = rp.Exit, rp.Stage, rp.Seconds, rp.TLS, rp.Installer, rp.Env
			if r.NewVM != nil && rp.AfterStart != nil {
				r.NewVM["first_report_after_seconds"] = *rp.AfterStart
			}
		}
		r.Tools = t
	}
	return r
}

// osResultsJSONL: the lines of the given jobs (all when ids is nil), then
// the agent installs, oldest first. m.mu held.
func (m *Manager) osResultsJSONL(ids map[string]bool) []byte {
	var rs []*osResult
	for _, j := range m.Jobs {
		if ids != nil && !ids[j.ID] {
			continue
		}
		if r := m.osResultOf(j); r != nil {
			rs = append(rs, r)
		}
	}
	if ids == nil {
		rs = append(rs, m.installResults()...)
	}
	sort.SliceStable(rs, func(a, b int) bool {
		ta, tb := time.Time{}, time.Time{}
		if rs[a].At != nil {
			ta = *rs[a].At
		}
		if rs[b].At != nil {
			tb = *rs[b].At
		}
		return ta.Before(tb)
	})
	var b bytes.Buffer
	for _, r := range rs {
		l, _ := json.Marshal(r)
		b.Write(l)
		b.WriteByte('\n')
	}
	return b.Bytes()
}

// osInstall: an agent install on a source machine (kind agent-install).
type osInstall struct {
	How      string            `json:"how,omitempty"` // systemd | rc.local | windows-task | ...
	OK       bool              `json:"ok"`
	Seen     *int              `json:"seen_after_seconds,omitempty"`
	Replaced bool              `json:"replaced,omitempty"`
	Reason   string            `json:"reason,omitempty"`
	Version  string            `json:"version,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}
