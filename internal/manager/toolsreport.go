package manager

// Reports from the guest tools install inside a new VM (POST
// /api/tools-report).
//
// At a cutover that may schedule the platform's guest tools, the manager
// gives the adaptation a tools report code for this one job (options
// tools_report_*). The first-start script in the new VM sends with it, at
// the start of the install, after each try and at the end, what happened
// and what the system is. Each report becomes an event of the job's trail
// (tools.install, tools.install-failed, tools.gave-up) and the last one is
// the job's tools_report. The platform's own word (tools: running) stays
// the truth for "installed"; a report says why not, or how it went.
//
// The code grants nothing but these reports: it is not a node secret, not
// an enrolment code, and reads nothing. It is random, kept only as its
// SHA-256, expires (7 days after the cutover, extended to 7 days after the
// new VM's start), is good for at most toolsReportMax reports, and goes
// with the job. A new VM that cannot reach the manager is normal: then no
// report comes, and the job says where the install's own log is in the
// guest.

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/sockets"
	"hcimig/internal/trace"
)

var (
	toolsReportTTL   = 7 * 24 * time.Hour
	toolsReportMax   = 40
	toolsLooksMax    = 6000 // of what the new system has open, and who is connected (newlook.go): five parts every five minutes, for four days
	toolsReportBytes = int64(16 << 10)
)

const failToolsReport = "tools-report"

// The install's own log in the guest, for when no report came.
const (
	toolsLogLinux   = "/var/log/hcimig-vmtools.log"
	toolsLogWindows = `%SystemRoot%\Temp\hcimig-vmtools.log`
)

// ToolsKey is a job's tools report code, as the manager keeps it (never the
// code itself). Not part of the API.
type ToolsKey struct {
	Hash    string    `json:"hash"`
	Issued  time.Time `json:"issued"`
	Expires time.Time `json:"expires"`
	Used    int       `json:"used,omitempty"`
	// Looks: how often the new system said which ports it has open.
	Looks int `json:"looks,omitempty"`
}

// ToolsReport is the last report from the new VM's guest tools install,
// plus a few counts over all of them (the API's tools_report).
type ToolsReport struct {
	At        time.Time `json:"at"`
	Event     string    `json:"event"` // start | try | ok | failed | gave-up
	Try       int       `json:"try,omitempty"`
	Exit      *int      `json:"exit,omitempty"` // the vendor installer's own status
	Seconds   *int      `json:"seconds,omitempty"`
	Stage     string    `json:"stage,omitempty"`
	Wrapper   string    `json:"wrapper,omitempty"` // what hcimig's script does next
	OS        string    `json:"os,omitempty"`
	Kernel    string    `json:"kernel,omitempty"`
	Installer string    `json:"installer,omitempty"`
	TLS       string    `json:"tls,omitempty"` // pinned | unchecked | ...
	Text      string    `json:"text,omitempty"`
	// Env: what the system is, as the guest read it (see api.md).
	Env map[string]string `json:"env,omitempty"`
	// Reports: how many came; First: when the first came; AfterStart:
	// seconds from the new VM's start to the first report.
	Reports    int        `json:"reports"`
	First      *time.Time `json:"first_at,omitempty"`
	AfterStart *int       `json:"after_start_seconds,omitempty"`
	// Tries: the highest try reported; Fails: failed tries reported.
	Tries int `json:"tries,omitempty"`
	Fails int `json:"failed_tries,omitempty"`
}

// toolsReportIn is what the guest sends. Every field is untrusted text.
type toolsReportIn struct {
	Job       string            `json:"job"`
	Event     string            `json:"event"`
	Try       *int              `json:"try"`
	Exit      *int              `json:"exit"`
	Seconds   *int              `json:"seconds"`
	Wrapper   string            `json:"wrapper"`
	Stage     string            `json:"stage"`
	TLS       string            `json:"tls"`
	Tool      string            `json:"tool"`
	Installer string            `json:"installer"`
	Env       map[string]string `json:"env"`
	Text      string            `json:"text"`
	// Open, Talks: with the event "look", what the new system has open to other
	// machines, and who has connected since its last word.
	Open  *inventory.OpenPorts `json:"open"`
	Talks *sockets.Talks       `json:"talks"`
	// Services: with the same event, which services of the source do not run
	// (ownservices.go).
	Services *inventory.OwnServices `json:"services"`
	// Desk: with the same event, which of the programs that it was asked for run
	// (deskprograms.go).
	Desk *deskSaidIn `json:"desk"`
	// Firewall: with the same event, which of the ports that it was asked for its
	// firewall keeps closed (publicnet.go).
	Firewall *fireSaidIn `json:"firewall"`
	// Drives: with the same event, which disks and volumes it has (newdrives.go).
	Drives *inventory.Drives `json:"drives"`
	// Activation: with the same event, what a Windows says of its licence (activation.go).
	Activation *inventory.Activation `json:"activation"`
	// Name: with the same event, the computer name that the new system has (samename.go).
	Name string `json:"name"`
	// clock: what the system's clock showed as it sent this (newclock.go).
	clock time.Time
}

// The env keys kept (others are dropped).
var toolsEnvKeys = []string{"system", "os_id", "os_version", "os_name", "kernel", "arch", "init", "packages", "selinux", "apparmor",
	"firmware", "root_bus", "initramfs", "caption", "edition", "build", "ps_version", "network", "addrs"}

// envMax: how long a kept env value may be. "addrs" (the addresses of
// every card, handoff.go) may be longer than the others.
func envMax(k string) int {
	if k == "addrs" {
		return 600
	}
	return 200
}

func hashToolsCode(code string) string {
	s := sha256.Sum256([]byte(code))
	return hex.EncodeToString(s[:])
}

// endToolsKey ends the report code of j once nothing more is to come with
// it: the platform sees its tools, their install has said its last word,
// no uninstall of the old platform's tools is still to report, and the new
// system need not say any more which ports it has open. Those uninstalls
// run after the install, so ending the code at the install refused their
// reports (seen on the lab: Windows 7, VMware Tools removed, the record
// left at "scheduled"). m.mu held.
func (j *Job) endToolsKey() {
	if j.ToolsKey == nil || j.Tools != "running" || j.ToolsReport == nil || j.oldToolsOpen() || j.lookOpen() {
		return
	}
	if ev := j.ToolsReport.Event; ev == "ok" || ev == "gave-up" {
		j.ToolsKey = nil
	}
}

// toolsReportOptions issues a new tools report code for the final pass of
// j and puts what the adaptation needs into o. A code issued before for
// this job is no longer good. m.mu held.
func (m *Manager) toolsReportOptions(j *Job, o map[string]string) {
	// Also when no tools install is asked for (guest_tools=0): where the
	// adaptation places a first-start script at all, that script says "I
	// am up" with this code (the check after the cutover).
	code := proto.NewToken()
	trace.Secret(code)
	now := time.Now()
	j.ToolsKey = &ToolsKey{Hash: hashToolsCode(code), Issued: now, Expires: now.Add(toolsReportTTL)}
	urls := []string{fmt.Sprintf("https://%s:%d", m.advertise(), m.cfg.HTTPPort)}
	if u, _, _ := strings.Cut(m.ipURL(), "#"); u != "" {
		urls = append(urls, u) // where the new system finds no DNS server
	}
	if m.publicReady() {
		urls = append(urls, m.publicBase())
	}
	pins, fps := []string{}, []string{}
	if m.spki != "" {
		pins = append(pins, "sha256//"+m.spki)
	}
	if m.fp != "" {
		fps = append(fps, strings.ToLower(m.fp))
	}
	// A console certificate is what the admin port shows to a client that
	// offers ALPN (curl does): it is accepted too.
	m.ccMu.Lock()
	if c := m.console; c != nil && c.cert != nil && len(c.cert.Certificate) > 0 {
		if s := spkiOf(c.cert.Certificate[0]); s != "" {
			pins = append(pins, "sha256//"+s)
		}
		sum := sha256.Sum256(c.cert.Certificate[0])
		fps = append(fps, hex.EncodeToString(sum[:]))
	}
	m.ccMu.Unlock()
	o["tools_report_token"] = code
	o["tools_report_job"] = j.ID
	o["tools_report_url"] = strings.Join(urls, " ")
	o["tools_report_pin"] = strings.Join(pins, ";")
	o["tools_report_fp"] = strings.Join(fps, " ")
	o["tools_report_ramdisks"] = "1" // its event is known here (otherkernels.go)
	if j.NewLook != nil {
		o["tools_report_look"] = "1"
	}
}

// hToolsReport: POST /api/tools-report, on the admin and the public
// listener. No admin sign-in: the code is in "Authorization: HcimigTools
// <code>".
func (m *Manager) hToolsReport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		wrongMethod(w, "POST")
		return
	}
	ip := hostOf(r.RemoteAddr)
	if d := m.guard.blocked(failToolsReport, ip); d > 0 {
		m.toolsRefused(ip, "locked-out", "", nil)
		tooMany(w, d)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, toolsReportBytes+1))
	if err != nil {
		fail(w, 400, errors.New("could not read the report"))
		return
	}
	if int64(len(body)) > toolsReportBytes {
		m.toolsRefused(ip, "too-large", "", nil)
		fail(w, http.StatusRequestEntityTooLarge, fmt.Errorf("a report is at most %d bytes", toolsReportBytes))
		return
	}
	var in toolsReportIn
	if err := json.Unmarshal(body, &in); err != nil {
		fail(w, 400, errors.New("the report is not JSON"))
		return
	}
	code := ""
	if a := r.Header.Get("Authorization"); strings.HasPrefix(a, "HcimigTools ") {
		code = strings.TrimSpace(strings.TrimPrefix(a, "HcimigTools "))
	}
	m.mu.Lock()
	j := m.Jobs[in.Job]
	var k *ToolsKey
	if j != nil {
		k = j.ToolsKey
	}
	good := k != nil && code != "" && subtle.ConstantTimeCompare([]byte(hashToolsCode(code)), []byte(k.Hash)) == 1
	if !good {
		m.mu.Unlock()
		m.guard.fail(failToolsReport, ip)
		m.toolsRefused(ip, "unknown", "", nil)
		fail(w, http.StatusUnauthorized, errors.New("not a valid report code for this job"))
		return
	}
	now := time.Now()
	in.clock = guestTime(r.Header)
	look := in.Event == "look"
	if spent := k.Used >= toolsReportMax && !look || k.Looks >= toolsLooksMax && look; spent || now.After(k.Expires) {
		why := "expired"
		if spent {
			why = "used-up"
		}
		m.mu.Unlock()
		m.toolsRefused(ip, why, j.ID, trace.F{"used": k.Used})
		fail(w, http.StatusGone, errors.New("this report code is no longer good ("+why+")"))
		return
	}
	m.guard.ok(failToolsReport, ip)
	ans := map[string]interface{}{"ok": true}
	if look {
		k.Looks++
		id := j.ID
		m.mu.Unlock()
		if again, talks := m.lookSaid(id, &in, now); again > 0 {
			look := map[string]interface{}{"again_s": int(again.Seconds()), "talks": talks}
			m.mu.Lock()
			if l := m.deskWanted(m.Jobs[id]); l != nil {
				look["desk"] = l
			}
			if l := m.fireAsk(m.Jobs[id]); l != nil {
				look["firewall"] = l
			}
			m.mu.Unlock()
			ans["look"] = look
		}
	} else {
		k.Used++
		m.toolsReportIn(j, &in, now)
		m.clockSaid(j, in.clock, now)
		m.mu.Unlock()
	}
	writeJSON(w, 200, ans)
}

// toolsRefused: one debug event per address and reason a minute; never the
// body or the code.
func (m *Manager) toolsRefused(ip, why, job string, f trace.F) {
	if log, _ := m.guard.shouldLog("tools-report-"+why, ip); !log {
		return
	}
	if f == nil {
		f = trace.F{}
	}
	f["remote"], f["reason"] = ip, why
	if job != "" {
		f["job"] = job
	}
	m.tr.Event(trace.Debug, "tools.report-refused", "a guest tools report was refused ("+why+") from "+ip, f)
}

// clean makes untrusted text safe to keep and show: valid UTF-8, no
// control characters except line ends (when lines), at most n bytes,
// secrets masked.
func clean(s string, n int, lines bool) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "?")
	}
	s = strings.Map(func(r rune) rune {
		if r == '\n' && lines {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return -1
		}
		return r
	}, s)
	if len(s) > n {
		s = s[:n]
		for !utf8.ValidString(s) && len(s) > 0 {
			s = s[:len(s)-1]
		}
	}
	return trace.Redact(s)
}

// toolsReportIn records one accepted report. m.mu held.
func (m *Manager) toolsReportIn(j *Job, in *toolsReportIn, now time.Time) {
	ev := clean(in.Event, 16, false)
	switch ev {
	case "start", "try", "ok", "failed", "gave-up":
	case "old-start", "old-ok", "old-left", "old-failed":
		// The uninstall of the old platform's tools (oldtools.go): its
		// own line and the trail, nothing of the tools install's.
		m.oldToolsIn(j, ev, in, now)
		return
	case "up":
		// The first-start script of a system without a tools install: one
		// word that it is up, with its cards and addresses.
		m.firstStartUp(j, in, now)
		return
	case "ramdisks":
		m.ramdisksIn(j, in, now)
		return
	default:
		ev = "other"
	}
	prev := j.ToolsReport
	rep := &ToolsReport{At: now, Event: ev, Exit: in.Exit, Seconds: in.Seconds, Stage: clean(in.Stage, 40, false),
		Wrapper: clean(in.Wrapper, 60, false), Installer: clean(in.Installer, 120, false), TLS: clean(in.TLS, 40, false),
		Text: clean(in.Text, 12<<10, true)}
	if in.Try != nil && *in.Try >= 0 && *in.Try < 1000 {
		rep.Try = *in.Try
	}
	env := map[string]string{}
	for _, k := range toolsEnvKeys {
		if v := clean(in.Env[k], envMax(k), false); v != "" {
			env[k] = v
		}
	}
	// The addresses the new system has, for the hand-off record. Checked
	// one by one (parseGuestAddrs); not kept a second time in the report.
	if as := env["addrs"]; as != "" {
		m.vmAddrsIn(j, parseGuestAddrs(as, now))
		delete(env, "addrs")
	}
	if len(env) > 0 {
		rep.Env = env
	} else if prev != nil {
		rep.Env = prev.Env
	}
	if nw := env["network"]; nw != "" && (prev == nil || prev.Env["network"] != nw) {
		m.networkFirstStart(j, nw)
	}
	rep.OS = firstOf(env["os_name"], env["caption"], env["os_id"])
	rep.Kernel = firstOf(env["kernel"], env["build"])
	if prev != nil {
		rep.Reports, rep.First, rep.AfterStart, rep.Tries, rep.Fails = prev.Reports, prev.First, prev.AfterStart, prev.Tries, prev.Fails
		if rep.OS == "" {
			rep.OS, rep.Kernel = prev.OS, prev.Kernel
		}
	}
	rep.Reports++
	if rep.First == nil {
		t := now
		rep.First = &t
		if j.ToolsSince != nil {
			s := int(now.Sub(*j.ToolsSince).Seconds())
			rep.AfterStart = &s
		}
	}
	if rep.Try > rep.Tries {
		rep.Tries = rep.Try
	}
	if ev == "failed" || ev == "gave-up" && rep.Exit != nil && *rep.Exit != 0 {
		rep.Fails++
	}
	// Reports are sent one by one from a shell script that tries curl and
	// then wget: a "start" can arrive after the "ok" of the same try (seen
	// on CentOS 6, release 72: both in one second, and the job then said
	// "install running" for good). A start or try that comes after its try
	// has ended is written to the trail and changes nothing else.
	late := prev != nil && (ev == "start" || ev == "try") && rep.Try <= prev.Try &&
		(prev.Event == "ok" || prev.Event == "gave-up" || prev.Event == "failed")
	if late {
		kept := *prev
		kept.Reports = rep.Reports
		j.ToolsReport = &kept
	} else {
		j.ToolsReport = rep
	}

	step, lvl := "tools.install", trace.Info
	var msg string
	vm := "the new VM"
	if j.VM != nil && j.VM.Name != "" {
		vm = fmt.Sprintf("the new VM %q", j.VM.Name)
	}
	what := rep.OS
	if rep.Kernel != "" {
		what += " (" + rep.Kernel + ")"
	}
	switch ev {
	case "start", "try":
		msg = fmt.Sprintf("guest tools: %s reports the install starting (try %d)", vm, rep.Try)
		if ev == "start" && rep.Try == 0 {
			msg = fmt.Sprintf("guest tools: %s reports its first-start script running (%s)", vm, strings.TrimPrefix(rep.Wrapper, " "))
		}
	case "ok":
		msg = fmt.Sprintf("guest tools: %s reports the install ended well (try %d%s)", vm, rep.Try, secsText(rep.Seconds))
	case "failed":
		step, lvl = "tools.install-failed", trace.Warn
		msg = fmt.Sprintf("guest tools: %s reports try %d failed%s%s%s; it is tried again", vm, rep.Try, exitText(rep.Exit), stageText(rep.Stage), secsText(rep.Seconds))
	case "gave-up":
		step, lvl = "tools.gave-up", trace.Warn
		msg = fmt.Sprintf("guest tools: %s reports that the install failed and is not tried again%s%s (%s). Install the tools yourself; the installer's output is in this event and in %s",
			vm, exitText(rep.Exit), stageText(rep.Stage), firstOf(rep.Wrapper, "after "+fmt.Sprint(rep.Try)+" tries"), m.toolsLogIn(j, env["system"]))
	default:
		msg = fmt.Sprintf("guest tools: %s sent a report of an unknown kind", vm)
	}
	if what != "" && ev != "start" && ev != "try" {
		msg += "; system: " + what
	}
	f := trace.F{"event": ev, "try": rep.Try, "stage": rep.Stage, "wrapper": rep.Wrapper, "tls": rep.TLS, "tool": clean(in.Tool, 20, false),
		"installer": rep.Installer, "report_no": rep.Reports}
	if late {
		msg += fmt.Sprintf("; this report arrived after the one that says try %d ended (%s): the later state is kept", prev.Try, prev.Event)
		f["late"] = true
	}
	if rep.Exit != nil {
		f["exit"] = *rep.Exit
	}
	if rep.Seconds != nil {
		f["seconds"] = *rep.Seconds
	}
	if rep.AfterStart != nil && rep.Reports == 1 {
		f["after_start_s"] = *rep.AfterStart
	}
	for k, v := range env {
		f["env_"+k] = v
	}
	if rep.Text != "" {
		f["output"] = rep.Text
	}
	m.jt(j).Event(lvl, step, msg, f)
	if ev != "start" && ev != "try" {
		j.addLog(msg)
	}
	// Whatever it says of the tools: a system that reports is up.
	m.checkUp(j, fmt.Sprintf("the new system itself reported to the manager at %s (its first-start script)", now.UTC().Format(checkTime)))
	m.checkAddrsSaid(j)
	m.heard(j)
	m.answersKnown(j)
	// The job's line: the platform's word wins for "installed".
	if late {
		m.save()
		return
	}
	if j.Tools == "waiting" || j.Tools == "not-known" {
		if i := strings.Index(j.Detail, "; guest tools:"); i >= 0 {
			j.Detail = j.Detail[:i]
		}
		switch ev {
		case "ok":
			j.Detail += "; guest tools: the new VM reports the install ended well"
			if j.Tools == "waiting" {
				j.Detail += " (waiting for the platform to see them)"
			}
		case "failed":
			j.Detail += fmt.Sprintf("; guest tools: try %d failed in the new VM; it is tried again", rep.Try)
		case "gave-up":
			j.Detail += "; guest tools: their install failed in the new VM. Install them yourself; the log says why"
		default:
			j.Detail += "; guest tools: the new VM reports the install running"
		}
	}
	m.save()
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

func secsText(s *int) string {
	if s == nil {
		return ""
	}
	return fmt.Sprintf(", %d s", *s)
}

func exitText(e *int) string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf(", installer status %d", *e)
}

func stageText(s string) string {
	if s == "" {
		return ""
	}
	return ", stage: " + s
}

// toolsLogFor names the install's own log in the guest.
func toolsLogFor(system string, j *Job) string {
	switch {
	case system == "windows":
		return toolsLogWindows
	case system == "linux":
		return toolsLogLinux
	case j != nil && j.Spec != nil && strings.Contains(strings.ToLower(j.Spec.OS), "win"):
		return toolsLogWindows
	}
	return toolsLogLinux + " (Linux) or " + toolsLogWindows + " (Windows)"
}

// toolsLogOf names the install's own log in the guest of j, from what is
// known of its system. m.mu held.
func (m *Manager) toolsLogOf(j *Job) string {
	if n := m.Nodes[j.SourceNode]; n != nil && n.Machine != nil {
		s := strings.ToLower(n.Machine.Platform + " " + n.Machine.OS)
		if strings.Contains(s, "windows") {
			return toolsLogWindows
		}
		if strings.Contains(s, "linux") {
			return toolsLogLinux
		}
	}
	return toolsLogFor("", j)
}

// toolsLogIn: the install's log in the guest, by the system a report names.
func (m *Manager) toolsLogIn(j *Job, system string) string {
	if system == "windows" || system == "linux" {
		return toolsLogFor(system, nil)
	}
	return m.toolsLogOf(j)
}

// firstStartUp records the report "up": the new system's first-start
// script ran and reached the manager. Sent where no tools install is
// scheduled (with one, its "start" report says the same). m.mu held.
func (m *Manager) firstStartUp(j *Job, in *toolsReportIn, now time.Time) {
	env := map[string]string{}
	for _, k := range toolsEnvKeys {
		if v := clean(in.Env[k], envMax(k), false); v != "" {
			env[k] = v
		}
	}
	if as := env["addrs"]; as != "" {
		m.vmAddrsIn(j, parseGuestAddrs(as, now))
	}
	vm := "the new VM"
	if j.VM != nil && j.VM.Name != "" {
		vm = fmt.Sprintf("the new VM %q", j.VM.Name)
	}
	what := firstOf(env["os_name"], env["caption"], env["os_id"])
	msg := fmt.Sprintf("%s reports from its first start that its system is up", vm)
	if what != "" {
		msg += "; system: " + what
	}
	f := trace.F{"event": "up", "tls": clean(in.TLS, 40, false), "tool": clean(in.Tool, 20, false)}
	for k, v := range env {
		if k != "addrs" {
			f["env_"+k] = v
		}
	}
	j.logStep(trace.Info, "check.first-start", trace.PhOK, msg, f)
	m.checkUp(j, fmt.Sprintf("the new system itself reported to the manager at %s (its first-start script)", now.UTC().Format(checkTime)))
	if nw := env["network"]; nw != "" {
		m.networkFirstStart(j, nw)
	}
	m.checkAddrsSaid(j) // where no address was to be set
	m.heard(j)
	m.answersKnown(j)
	m.save()
}
