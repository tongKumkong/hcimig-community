package main

// The install command says "installed" only when the service it left has
// reached the manager, and it tells the manager how the install went
// (POST /api/node/install with this node's own credentials).
//
// On the lab (release 42, 2026-12-03) the service was written and started
// twice without ever reaching the manager (SELinux confined it; on Windows
// "schtasks /Run" started nothing), and the installer said "installed".
// Now it asks the manager whether a registration from the service came
// (the service registers with Service set; the installer does not):
//
//   - no fixed deadline that turns a slow start into a failure: it waits,
//     prints one line when it takes longer than usual, and gives up only
//     after a generous bound (installWaitMax);
//   - never seen while the manager answers: it does not say "installed",
//     sends what it can see of the service (status, its log, a SELinux
//     denial) and ends with status 1. It never runs a second agent with
//     the same identity: the service may still start;
//   - the manager cannot be asked (unreachable): the result is
//     "unconfirmed", said as such; the exit status stays 0 as before,
//     because reporting is not the install;
//   - reporting itself never changes the result: every report is bounded
//     and its failure only logged.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"hcimig/internal/manager"
)

// How the installer waits for its service (variables for the tests).
var (
	installWaitPoll = 3 * time.Second
	installWaitSlow = 45 * time.Second // "still waiting" after this
	installWaitMax  = 10 * time.Minute // generous: a slow machine's inventory
	installReportTO = 20 * time.Second // one report; affects reporting only
)

// installFlow is one run of the install (fields replaceable in tests).
type installFlow struct {
	c        *mgrClient
	how      string
	program  string
	replaced bool
	install  func() error
	evidence func(how string) string
	env      func() map[string]string
	out      io.Writer
}

// installOutcome is how the install ended.
type installOutcome struct {
	State   string // installed | not-seen | unconfirmed | failed
	Seconds int
	Reason  string
	Err     error // the install's own error (failed, or errNotStarted)
}

func newInstallFlow(c *mgrClient, a *agentFlags) *installFlow {
	p := servicePaths()
	f := &installFlow{c: c, how: installHow(), program: p.program, out: os.Stdout,
		install: func() error { return installService(a) }, evidence: installEvidence, env: installEnvRecord}
	f.replaced = fileExists(p.program) || (p.unit != "" && fileExists(p.unit)) || taskFileExists()
	return f
}

// installHow: what kind of service this machine gets (as service.go does).
func installHow() string {
	if runtime.GOOS == "windows" {
		return "windows-task"
	}
	if _, err := exec.LookPath("systemctl"); err == nil && dirExists("/run/systemd/system") {
		return "systemd"
	}
	return "rc.local"
}

func taskFileExists() bool { return agentTask.registered() }

// report sends one report, bounded; its failure changes nothing.
func (f *installFlow) report(in *manager.InstallReport, out interface{}) error {
	done := make(chan error, 1)
	go func() { done <- f.c.post("/api/node/install", in, out, false) }()
	select {
	case err := <-done:
		return err
	case <-time.After(installReportTO):
		return errors.New("the manager did not answer in time")
	}
}

// run installs, waits for the service and reports.
func (f *installFlow) run() installOutcome {
	t0 := time.Now()
	begin := &manager.InstallReport{Phase: "begin", How: f.how, Program: f.program, Replaced: f.replaced}
	begun := f.report(begin, nil) == nil
	ierr := f.install()
	if ierr != nil && !taskNotStarted(ierr) {
		o := installOutcome{State: "failed", Reason: "installing the service failed: " + ierr.Error(), Err: ierr, Seconds: int(time.Since(t0).Seconds())}
		f.done(o)
		return o
	}
	// Wait for the service's registration.
	slowSaid := false
	var lastErr error
	answered := false
	refused := 0
	for {
		if !begun {
			begun = f.report(begin, nil) == nil
		}
		var w struct {
			Seen         bool `json:"seen"`
			AfterSeconds int  `json:"after_seconds"`
		}
		err := f.report(&manager.InstallReport{Phase: "wait"}, &w)
		if err == nil {
			answered, lastErr = true, nil
			if w.Seen {
				o := installOutcome{State: "installed", Seconds: w.AfterSeconds, Err: ierr}
				f.done(o)
				return o
			}
		} else {
			answered, lastErr = false, err
			// The manager no longer accepts this install's identity:
			// another enrolment of this machine replaced it. Asking for
			// ten minutes cannot change that (the lab, 2026-12-05).
			var ua errUnauthorized
			if errors.As(err, &ua) {
				if refused++; refused >= 3 {
					o := installOutcome{State: "unconfirmed", Seconds: int(time.Since(t0).Seconds()), Err: ierr,
						Reason: "the manager no longer accepts this install's identity (another enrolment of this machine replaced it), so it cannot be asked whether the service arrived; look at the machine in the manager"}
					f.done(o)
					return o
				}
			} else {
				refused = 0
			}
		}
		el := time.Since(t0)
		if el >= installWaitMax {
			o := installOutcome{Seconds: int(el.Seconds()), Err: ierr}
			if answered {
				o.State = "not-seen"
				o.Reason = fmt.Sprintf("its service did not register with the manager within %s", installWaitMax.Round(time.Second))
				if ierr != nil {
					o.Reason = ierr.Error()
				}
			} else {
				o.State = "unconfirmed"
				o.Reason = fmt.Sprintf("the manager could not be asked whether the service arrived (%v)", lastErr)
			}
			f.done(o)
			return o
		}
		if !slowSaid && el >= installWaitSlow {
			slowSaid = true
			fmt.Fprintln(f.out, "still waiting for the service to reach the manager (longer than usual; it is not restarted, and nothing runs twice)...")
		}
		time.Sleep(installWaitPoll)
	}
}

// done sends the outcome with the evidence (failure) and the system's
// record; a failure to send is logged only.
func (f *installFlow) done(o installOutcome) {
	r := &manager.InstallReport{Phase: "done", How: f.how, Program: f.program, Replaced: f.replaced, Outcome: o.State, Reason: o.Reason}
	s := o.Seconds
	r.Seconds = &s
	if f.env != nil {
		r.Env = f.env()
	}
	if o.State != "installed" && f.evidence != nil {
		r.Evidence = capText(f.evidence(f.how), 12<<10)
	}
	if err := f.report(r, nil); err != nil {
		logf("telling the manager how the install ended: %v (the install itself is not affected)", err)
	}
}

// capText keeps the end of s (the newest lines matter most).
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[len(s)-n:]
	if i := strings.IndexByte(s, '\n'); i >= 0 && i < 200 {
		s = s[i+1:]
	}
	return "...\n" + s
}

// runCmd: a command's output for the evidence, bounded (reporting only).
func runCmd(name string, args ...string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	s := strings.TrimSpace(string(out))
	if err != nil && s == "" {
		s = err.Error()
	}
	return "$ " + name + " " + strings.Join(args, " ") + "\n" + s + "\n"
}

// installEvidence: what can be seen of the service that did not arrive.
// Windows text (schtasks) is in the system's language and sent as it is.
func installEvidence(how string) string { return serviceEvidence(how, serviceName) }

// serviceEvidence is installEvidence for the service or task called name
// (the agent's, or the Hyper-V host agent's task).
func serviceEvidence(how, name string) string {
	var b strings.Builder
	switch how {
	case "systemd":
		b.WriteString(runCmd("systemctl", "status", name, "--no-pager", "-l"))
		b.WriteString(runCmd("journalctl", "-u", name, "-n", "40", "--no-pager"))
	case "windows-task":
		b.WriteString(runCmd("schtasks", "/Query", "/TN", name, "/V", "/FO", "LIST"))
	case "rc.local":
		if bs, err := os.ReadFile(servicePaths().rcLocal); err == nil {
			for _, l := range strings.Split(string(bs), "\n") {
				if strings.Contains(l, "# "+name) {
					b.WriteString("rc.local: " + l + "\n")
				}
			}
		}
		b.WriteString(runCmd("ps", "-eo", "pid,args"))
	}
	if t := serviceLogTail(30); t != "" {
		b.WriteString("the service's log (last lines):\n" + t)
	}
	if a := lastAVC(); a != "" {
		b.WriteString("SELinux is enforcing; the last denial for hcimig:\n" + a + "\n")
	}
	return b.String()
}

// serviceLogTail: the last lines of the service's spool (where the service
// writes it depends on the home folder it gets: root's, none, SYSTEM's).
func serviceLogTail(n int) string {
	var bases []string
	if b, err := os.UserCacheDir(); err == nil && b != "" {
		bases = append(bases, b)
	}
	bases = append(bases, os.TempDir())
	if runtime.GOOS == "windows" {
		if sr := os.Getenv("SystemRoot"); sr != "" {
			bases = append(bases, filepath.Join(sr, "System32", "config", "systemprofile", "AppData", "Local"))
		}
	} else {
		bases = append(bases, filepath.Dir(filepath.Dir(servicePaths().nodeFile)), "/root/.cache")
	}
	var newest string
	var at time.Time
	for _, b := range bases {
		ms, _ := filepath.Glob(filepath.Join(b, "hcimig", "log-spool-*", "events.jsonl"))
		for _, m := range ms {
			if st, err := os.Stat(m); err == nil && st.ModTime().After(at) {
				newest, at = m, st.ModTime()
			}
		}
	}
	if newest == "" {
		return ""
	}
	return tailFile(newest, n)
}

func tailFile(p string, n int) string {
	fh, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer fh.Close()
	if st, err := fh.Stat(); err == nil && st.Size() > 256<<10 {
		fh.Seek(st.Size()-256<<10, io.SeekStart)
	}
	var lines []string
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > n {
			lines = lines[1:]
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

var reAVC = regexp.MustCompile(`avc:\s+denied`)

// selinuxFiles: where the kernel says whether SELinux enforces. Systems
// of the Red Hat 5 and 6 age mount it at /selinux (a CentOS 6.6 that was
// Enforcing was reported as "off" on release 72).
var selinuxFiles = []string{"/sys/fs/selinux/enforce", "/selinux/enforce"}

// selinuxState: "enforcing", "permissive" or "off" (no such file).
func selinuxState(files []string) string {
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(b)) == "1" {
			return "enforcing"
		}
		return "permissive"
	}
	return "off"
}

// lastAVC: the last SELinux denial naming hcimig, when SELinux enforces
// and the audit log can be read ("" otherwise).
func lastAVC() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if selinuxState(selinuxFiles) != "enforcing" {
		return ""
	}
	t := tailFile("/var/log/audit/audit.log", 4000)
	last := ""
	for _, l := range strings.Split(t, "\n") {
		if reAVC.MatchString(l) && strings.Contains(l, "hcimig") {
			last = l
		}
	}
	return last
}

// installEnvRecord: the system, cheaply (the manager adds its inventory).
func installEnvRecord() map[string]string {
	env := map[string]string{"arch": runtime.GOARCH}
	if runtime.GOOS == "windows" {
		if m := regexp.MustCompile(`\d+\.\d+\.\d+(\.\d+)?`).FindString(runCmd("cmd", "/c", "ver")); m != "" {
			env["build"] = m
		}
		if os.Getenv("firmware_type") != "" {
			env["firmware"] = strings.ToLower(os.Getenv("firmware_type"))
		}
		return env
	}
	if b, err := os.ReadFile("/etc/os-release"); err == nil {
		for _, l := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(l, "=")
			if !ok {
				continue
			}
			v = strings.Trim(v, `"'`)
			switch k {
			case "ID":
				env["os_id"] = v
			case "VERSION_ID":
				env["os_version"] = v
			case "PRETTY_NAME":
				env["os_name"] = v
			}
		}
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		env["kernel"] = strings.TrimSpace(string(b))
	}
	env["init"] = "other"
	if dirExists("/run/systemd/system") {
		env["init"] = "systemd"
	}
	env["selinux"] = selinuxState(selinuxFiles)
	if b, err := os.ReadFile("/sys/module/apparmor/parameters/enabled"); err == nil && strings.TrimSpace(string(b)) == "Y" {
		env["apparmor"] = "enabled"
	}
	env["firmware"] = "bios"
	if dirExists("/sys/firmware/efi") {
		env["firmware"] = "uefi"
	}
	return env
}

// installText is what the installer says at its end, and its exit status;
// -1: the service could not be installed, and the agent goes on in the
// terminal (no service exists, so nothing runs twice). The way back is a
// command that runs as it stands.
func installText(o installOutcome, program, goos string) (string, int) {
	look, rm := "systemctl status "+serviceName, "To remove it: "+program+" agent --uninstall\n"
	if goos == "windows" {
		look, rm = "Task Scheduler, task "+serviceName, "To remove it, "+agentTask.removal(program)+"\n"
	}
	switch o.State {
	case "failed":
		return o.Reason + ": hcimig goes on in this terminal; it stops when the terminal closes", -1
	case "installed":
		return fmt.Sprintf("hcimig is installed as a service (%s), and the service has reached the manager (%d s). It starts at boot. This window can be closed.\n", serviceName, o.Seconds) + rm, 0
	case "unconfirmed":
		return fmt.Sprintf("hcimig is enrolled and its service (%s) is in place, but whether the service reached the manager could not be checked: %s. Look at this machine in the console. This window can be closed.\n", serviceName, o.Reason) + rm, 0
	}
	return fmt.Sprintf("hcimig is enrolled, but its service (%s) has not reached the manager: %s.\nWhat was seen of it is sent to the manager (the machine's events). Look at the service on this machine (%s), then run the install command again.\n", serviceName, o.Reason, look) + rm, 1
}

// finishInstall prints the outcome and ends the installer (afterEnrol),
// except after a failed install. log: the folder of its own log (installLog),
// which goes when the service works and is named to the person when it does not.
func finishInstall(o installOutcome, log string) {
	text, code := installText(o, servicePaths().program, runtime.GOOS)
	if code < 0 {
		logf("%s", text)
		sayLog()
		return
	}
	fmt.Print(text)
	tl().SyncFiles(3 * time.Second)
	if o.State == "installed" {
		dropInstallLog(log)
	} else if f := tl().TextPath(); f != "" {
		fmt.Println("The log of this run: " + f)
	}
	os.Exit(code)
}

// reportUninstall tells the manager what "hcimig agent --uninstall"
// removed and left, when this machine's node file names one. Bounded.
func reportUninstall(ns *nodeState, res *manager.UninstallResult) {
	if ns == nil || ns.Manager == "" || res == nil {
		return
	}
	if ns.On.elsewhere() {
		fmt.Println("the manager is not told: it knows another machine by this agent, whose disks were copied to this one, and nothing changed there")
		return
	}
	c := newMgrClient(ns.Manager, nodeFileEnroll)
	c.id, c.secret = ns.ID, ns.Secret
	f := &installFlow{c: c}
	in := &manager.InstallReport{Phase: "uninstall", Removed: res.Removed, Left: res.Left, NotFound: res.NotFound}
	if err := f.report(in, nil); err != nil {
		fmt.Println("the manager was not told (" + err.Error() + "); this changes nothing here")
	}
}

// reportUpdateFailed: why a self-update did not end on the new version.
func reportUpdateFailed(c *mgrClient, version string, err error) {
	f := &installFlow{c: c}
	if e := f.report(&manager.InstallReport{Phase: "update-failed", Version: version, Reason: err.Error()}, nil); e != nil {
		logf("telling the manager why the update failed: %v", e)
	}
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
