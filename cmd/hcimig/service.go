package main

// The agent as a service (round 11, item G).
//
// The install command runs "hcimig agent --manager URL" with a short-lived
// install code. Unless --foreground is given, that run:
//  1. enrols with the code (in memory only) and gets the node's own id and
//     secret, which it writes to the node file, readable by root (Linux) or
//     SYSTEM and Administrators (Windows) only. The code is never written.
//  2. copies itself to the program folder and leaves a service behind that
//     starts at boot, restarts after a failure and runs the agent with
//     --foreground --node-file: it proves itself with the node file.
//       Linux: a systemd unit (hcimig-agent.service). Without systemd: a
//         line in /etc/rc.local (SUSE: /etc/init.d/after.local) that
//         starts a small restart loop, started now as well.
//       Windows: a scheduled task "hcimig-agent" that runs at startup as
//         SYSTEM, and every minute after that: with one instance at a
//         time (IgnoreNew) the minute trigger does nothing while the
//         agent runs and starts it again within a minute when it was
//         ended or crashed. "Restart on failure" alone covers only a task
//         that could not be started (seen on the lab, Windows Server
//         2022, 2026-12-05: an agent ended from outside never came back).
//         The service never ends by itself for a reason a restart
//         cannot change: it proves itself with its node file, and a
//         manager that no longer knows it is asked again with growing
//         pauses inside the one process. Not a Windows
//         service: a real one must answer the service control manager
//         (StartServiceCtrlDispatcher and a handler callback), which the
//         standard library has no support for; doing it by hand with
//         syscall callbacks is code nobody here can test on every Windows
//         version. The task gives the same three things (start at boot,
//         restart on failure, SYSTEM) with Windows' own scheduler.
//  3. exits. "hcimig agent --uninstall" (and the manager's removal after
//     the cutover) removes the service, the node file and the program.
//
// --foreground keeps the old behaviour: the agent runs in the terminal
// until it is stopped and installs nothing (tests, one-off runs, machines
// where the operator does not want a service).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/statedir"
)

const serviceName = "hcimig-agent"

// nodeFileEnroll stands where an enrolment credential is asked for when a
// service proves itself with its node file only: it enrols nothing (the
// manager knows the node by its id and secret), and a supervisor does not
// hand it to its readers (readerCodes).
const nodeFileEnroll = "node-file"

// exitExpired: the install code was refused as expired or revoked; a
// service does not restart on it (systemd RestartPreventExitStatus).
const exitExpired = 3

// exitStopped: the program was stopped by a signal, after it has cleaned up.
const exitStopped = 130

// svcPaths: where the service's files go on this machine.
type svcPaths struct {
	program, nodeFile, unit, rcLocal string
}

func servicePaths() svcPaths {
	if runtime.GOOS == "windows" {
		pf, pd := os.Getenv("ProgramFiles"), os.Getenv("ProgramData")
		if pf == "" {
			pf = `C:\Program Files`
		}
		if pd == "" {
			pd = `C:\ProgramData`
		}
		// The node file is in hcimig's state folder (statedir.Path, the
		// same folder), which is made safe before anything in it is written
		// or read (internal/statedir).
		return svcPaths{program: filepath.Join(pf, "hcimig", "hcimig.exe"), nodeFile: filepath.Join(pd, "hcimig", "node.json")}
	}
	// The program sits among the system's own programs: on a system with
	// SELinux enforcing (Red Hat family) a service whose program lies under
	// /usr/local/lib runs confined and may not open a network connection
	// ("connect: permission denied" on a Rocky Linux 9.6, the lab,
	// 2026-12-03). A file created in /usr/local/sbin is labelled as an
	// ordinary program by the folder it is in.
	p := svcPaths{program: "/usr/local/sbin/hcimig", nodeFile: "/var/lib/hcimig/node.json",
		unit: "/etc/systemd/system/" + serviceName + ".service", rcLocal: "/etc/rc.local"}
	p.rcLocal = rcFile("/")
	return p
}

// rcFile is the file a Linux without systemd runs at the end of a start.
// SUSE (11 and before) never runs /etc/rc.local: its /etc/init.d/rc runs
// /etc/init.d/after.local (the lab, 2026-12-15: after a restart of a
// SUSE 11 the agent would not have come back).
func rcFile(root string) string {
	if fileExists(filepath.Join(root, "etc/SuSE-release")) && dirExists(filepath.Join(root, "etc/init.d")) {
		return filepath.Join(root, suseRC)
	}
	return filepath.Join(root, "etc/rc.local")
}

const suseRC = "etc/init.d/after.local"

// rcFiles: rcLocal, and where builds before 2026-12-15 put the line on a
// SUSE.
func (p svcPaths) rcFiles() []string {
	if filepath.Base(p.rcLocal) == filepath.Base(suseRC) {
		return []string{p.rcLocal, "/etc/rc.local"}
	}
	return []string{p.rcLocal}
}

// nodeState is the node file: who this agent is to its manager.
type nodeState struct {
	Manager string  `json:"manager"`
	ID      string  `json:"id"`
	Secret  string  `json:"secret"`
	Name    string  `json:"name,omitempty"`
	On      *madeOn `json:"on,omitempty"` // the machine it was given on
	// Manager is the address in use. Given: the one this program was started
	// with, GivenIs which of the manager's that was; Own, OwnIP, Public: what
	// the manager last said they are (mgraddr.go). At: the address that the
	// name in Manager had at the last connection (lastaddr.go).
	Given   string `json:"given,omitempty"`
	GivenIs string `json:"given_is,omitempty"`
	Own     string `json:"own,omitempty"`
	OwnIP   string `json:"own_ip,omitempty"`
	Public  string `json:"public,omitempty"`
	At      string `json:"at,omitempty"`
}

// readNodeState reads the node file. In hcimig's state folder (Windows)
// the folder is made safe first: a node file another account put there is
// removed then, and not read.
func readNodeState(p string) (*nodeState, error) {
	if err := statedir.Guard(p); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var s nodeState
	if err := json.Unmarshal(b, &s); err != nil || s.ID == "" || s.Secret == "" {
		return nil, errors.New("the node file is not readable: " + p)
	}
	return &s, nil
}

// writeNodeState writes the node file so that only root / SYSTEM and
// Administrators can read it. On Windows the state folder is made safe
// (owner and rights SYSTEM and Administrators only) before the secret is
// written, and the temporary file is created new inside it, so that it has
// the folder's rights from its birth. A folder that cannot be made safe
// gets no file, and the error says why.
func writeNodeState(p string, s *nodeState) error {
	dir := filepath.Dir(p)
	inState := statedir.Holds(p)
	if inState {
		if _, err := statedir.Ensure(); err != nil {
			return err
		}
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(s)
	tmp := p + ".tmp"
	if err := os.Remove(tmp); err != nil && !os.IsNotExist(err) { // left by a write that did not end
		return err
	}
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	fail := func(err error) error {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if inState {
		if err := statedir.Own(tmp); err != nil {
			return fail(err)
		}
	}
	if runtime.GOOS == "windows" && !inState {
		// A node file given by hand outside the state folder: the folder
		// and the still empty file get SYSTEM and Administrators only
		// before the secret goes in. SIDs, not names: the names are
		// translated on non-English Windows. The folder hands its rights
		// down to what is in it, (OI)(CI): without that, taking the
		// inherited rights off the folder left the files already in it
		// with no rights at all (a Windows Server 2019 on the lab,
		// 2026-12-03).
		for _, x := range []string{dir, tmp} {
			who := []string{"*S-1-5-18:F", "*S-1-5-32-544:F"}
			if x != tmp {
				who = []string{"*S-1-5-18:(OI)(CI)F", "*S-1-5-32-544:(OI)(CI)F"}
			}
			// /reset first: the line after it takes off only inherited
			// rights, and an entry of the folder's own for somebody else
			// stayed (Windows 7 on the lab, 2026-12-14).
			if out, err := exec.Command("icacls", x, "/reset").CombinedOutput(); err != nil {
				return fail(fmt.Errorf("limiting who can read %s: %v: %s", x, err, strings.TrimSpace(string(out))))
			}
			if out, err := exec.Command("icacls", append([]string{x, "/inheritance:r", "/grant:r"}, who...)...).CombinedOutput(); err != nil {
				return fail(fmt.Errorf("limiting who can read %s: %v: %s", x, err, strings.TrimSpace(string(out))))
			}
		}
	}
	if _, err := f.Write(b); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, p)
}

// nodeFileKept: the enrolment's node file is in place, in the safe state
// folder (Windows), before a service that proves itself with it is
// registered; the install then also says the folder's check line.
func nodeFileKept(p string) error {
	if _, err := readNodeState(p); err != nil {
		return fmt.Errorf("this machine's identity could not be kept in %s, so the service could not prove itself to the manager: %v", p, err)
	}
	logStateCheck()
	return nil
}

// logStateCheck says in one line the owner and rights of the state folder
// as Windows reads them back (Windows; nothing elsewhere).
func logStateCheck() {
	if line := statedir.Check(); line != "" {
		logf("%s", line)
	}
}

// wantService: this run should leave a service behind.
func (a *agentFlags) wantService() bool {
	return a.manager != "" && !a.foreground && a.nodeFile == "" && a.vsphere == "" && !a.hyperv && a.nutanix == "" &&
		a.via == "" && len(a.images) == 0 && !bootImage() && !a.list && !a.listVMs && !a.uninstall
}

// isAdmin: root, or an elevated Windows shell (only such may install).
func isAdmin() bool {
	if runtime.GOOS == "windows" {
		return exec.Command("net", "session").Run() == nil
	}
	return os.Geteuid() == 0
}

// What --freeze-max, --block-kb and --retries are where nothing else is said.
const (
	freezeMinutes  = 60
	blockKBDefault = 1024
	retriesDefault = 20
)

// serviceArgs: what the service runs this program with. The two flags on
// how a Windows machine's volumes are read go with it: until 2026-12-24
// they were dropped without a word, and a service installed with
// --no-snapshot made shadow copies all the same. So was --freeze-max until
// 2026-12-25: on a machine whose writes are not recorded they are paused as long as
// all disks are read, which on large ones takes longer than that limit. And
// --disk and --exclude: a disk that was left out in the command was copied.
// What else can be given is chosen in hcimig, per migration (notKept).
func serviceArgs(a *agentFlags, nodeFile string) []string {
	args := []string{"agent", "--manager", a.manager, "--foreground", "--node-file", nodeFile}
	if a.name != "" {
		args = append(args, "--name", a.name)
	}
	for _, d := range a.disks {
		args = append(args, "--disk", d)
	}
	for _, d := range a.exclude {
		args = append(args, "--exclude", d)
	}
	if a.noSnapshot {
		args = append(args, "--no-snapshot")
	}
	if a.noShadowSet {
		args = append(args, "--no-shadow-set")
	}
	if a.freezeMax != 0 && a.freezeMax != freezeMinutes {
		args = append(args, "--freeze-max", strconv.Itoa(a.freezeMax))
	}
	return args
}

// notKept: the options of a, given with the install command, that the service
// does not go by, because a migration's settings in hcimig decide them.
func notKept(a *agentFlags) []string {
	var out []string
	for _, o := range []struct {
		given bool
		name  string
	}{
		{a.limitMbps != 0, "--limit-mbps"}, {a.noComp, "--no-compress"}, {a.rehash, "--rehash"}, {a.final, "--final"},
		{a.freeze, "--freeze"}, {len(a.fixOpts) > 0, "--fix"}, {a.workers != 0, "--workers"},
		{a.blockKB != 0 && a.blockKB != blockKBDefault, "--block-kb"}, {a.retries != 0 && a.retries != retriesDefault, "--retries"},
	} {
		if o.given {
			out = append(out, o.name)
		}
	}
	return out
}

// installService copies this program, writes the service and starts it.
// st: the node file just written by the enrolment.
func installService(a *agentFlags) error {
	p := servicePaths()
	self := selfPath()
	if self == "" {
		return errors.New("cannot tell which file this program was started from")
	}
	if runtime.GOOS == "windows" {
		endTask(filepath.Base(p.program))
		// A removal that has not finished (its task waits for the next
		// start of Windows) must not delete what is installed now.
		dropRemoveTask()
	}
	if !strings.EqualFold(self, p.program) {
		if err := copyFile(self, p.program); err != nil {
			taskOn()
			return fmt.Errorf("copying the program to %s: %v", p.program, err)
		}
	}
	args := serviceArgs(a, p.nodeFile)
	if runtime.GOOS == "windows" {
		if err := nodeFileKept(p.nodeFile); err != nil {
			return err
		}
		return installTask(p.program, args)
	}
	if err := runsHere("/", p.program); err != nil {
		return err
	}
	if _, err := exec.LookPath("systemctl"); err == nil && dirExists("/run/systemd/system") {
		unit := "[Unit]\nDescription=hcimig migration agent (remove: " + p.program + " agent --uninstall)\nAfter=network-online.target\nWants=network-online.target\n\n" +
			"[Service]\nExecStart=" + unitExec(append([]string{p.program}, args...)) + "\nRestart=on-failure\nRestartSec=10\nRestartPreventExitStatus=" + fmt.Sprint(exitExpired) + "\n" +
			// Stopped by a signal the agent ends with this status: that is no failure of the
			// service, but it comes back when nobody stopped the service itself.
			"SuccessExitStatus=" + fmt.Sprint(exitStopped) + "\nRestartForceExitStatus=" + fmt.Sprint(exitStopped) + "\n\n" +
			"[Install]\nWantedBy=multi-user.target\n"
		if err := os.WriteFile(p.unit, []byte(unit), 0o644); err != nil {
			return err
		}
		for _, c := range [][]string{{"daemon-reload"}, {"enable", serviceName}, {"restart", serviceName}} {
			if out, err := exec.Command("systemctl", c...).CombinedOutput(); err != nil {
				return fmt.Errorf("systemctl %s: %v: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
			}
		}
		return nil
	}
	// No systemd: rc.local starts a loop that restarts the agent after a
	// failure (not after exit status 3: the node is no longer known).
	loop := rcLoop(p, args)
	if err := addRCLocal(p.rcLocal, loop); err != nil {
		return err
	}
	for _, f := range p.rcFiles()[1:] {
		dropRCLocal(f)
	}
	c := exec.Command("/bin/sh", "-c", loop)
	// The install code stays with the install command: the service that
	// runs for days does not carry it in its environment.
	for _, e := range os.Environ() {
		if !strings.HasPrefix(e, "HCIMIG_ENROLL=") {
			c.Env = append(c.Env, e)
		}
	}
	return c.Start()
}

// rcLoop is the line a system without systemd starts the agent with, from
// rc.local at every start and once by the installer. Learned on a real
// CentOS 6.6 (the lab, 2026-12-05):
//   - started from a terminal, loop and agent died with the terminal: the
//     loop ignores the hang-up signal (and the agent inherits that), and
//     nothing of it reads from or writes to the terminal;
//   - the loop restarted the agent for ever, also after hcimig had removed
//     itself (every 10 s, a program that was gone): it ends when the agent
//     ends with status 0 (removed, or stopped on purpose) or 3 (the node is
//     no longer known), and when the program is no longer there;
//   - a second install started a second loop and a second agent on the
//     same identity: a new loop takes over (it writes its number into
//     loop.pid and ends the agent the loop before started, agent.pid); the
//     loop before sees that it is no longer the one and ends;
//   - started by rc.local there is no HOME, and the agent's log went to
//     /tmp: HOME is root's when it is not set.
func rcLoop(p svcPaths, args []string) string {
	dir := filepath.Dir(p.nodeFile)
	q := func(w string) string { return shellJoin([]string{w}) }
	script := `trap "" HUP; HOME=${HOME:-/root}; export HOME; L=` + q(filepath.Join(dir, "loop.pid")) + `; A=` + q(filepath.Join(dir, "agent.pid")) + `; ` +
		`echo $$ > "$L"; o=$(cat "$A" 2>/dev/null); ` +
		`case "$o" in ""|*[!0-9]*) ;; *) if grep -qs hcimig "/proc/$o/cmdline"; then kill "$o" 2>/dev/null; n=0; while kill -0 "$o" 2>/dev/null && [ $n -lt 30 ]; do sleep 1; n=$((n+1)); done; fi ;; esac; ` +
		`while [ -x ` + q(p.program) + ` ] && [ "$(cat "$L" 2>/dev/null)" = $$ ]; do ` +
		shellJoin(append([]string{p.program}, args...)) + ` >/dev/null 2>&1 </dev/null & echo $! > "$A"; wait $!; s=$?; ` +
		`[ $s -eq 0 ] && break; [ $s -eq ` + fmt.Sprint(exitExpired) + ` ] && break; [ "$(cat "$L" 2>/dev/null)" = $$ ] || break; sleep 10; done; ` +
		`if [ "$(cat "$L" 2>/dev/null)" = $$ ]; then rm -f "$L" "$A"; fi`
	return "/bin/sh -c " + q(script) + " hcimig-agent-loop >/dev/null 2>&1 </dev/null & # " + serviceName
}

// stopRCLoop ends the loop of a system without systemd and the agent it
// started, for a removal by hand (the agent that removes itself is this
// process: it is not signalled, it ends by itself with status 0, which
// ends the loop). Reports what it stopped.
func stopRCLoop(p svcPaths) (stopped []string) {
	dir := filepath.Dir(p.nodeFile)
	lp, ap := filepath.Join(dir, "loop.pid"), filepath.Join(dir, "agent.pid")
	// Without loop.pid the loop no longer counts itself as the one: it
	// ends as soon as its agent has ended.
	if os.Remove(lp) == nil {
		stopped = append(stopped, lp)
	}
	// The loop of a build before 2026-12-05 knows nothing of loop.pid and
	// would start a program that is gone every 10 s until the next start
	// of the machine. When this process is the agent such a loop runs (it
	// is the loop's child), the loop is ended.
	if pp := os.Getppid(); pp > 1 {
		if cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pp)); err == nil && oldRCLoop(string(cl)) {
			if pr, err := os.FindProcess(pp); err == nil && pr.Signal(syscall.SIGTERM) == nil {
				stopped = append(stopped, fmt.Sprintf("the restart loop of an earlier build (process %d)", pp))
			}
		}
	}
	if b, err := os.ReadFile(ap); err == nil {
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(b))); pid > 1 && pid != os.Getpid() && pid != os.Getppid() {
			if cl, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); err == nil && strings.Contains(string(cl), "hcimig") {
				if pr, err := os.FindProcess(pid); err == nil && pr.Signal(syscall.SIGTERM) == nil {
					stopped = append(stopped, fmt.Sprintf("the running agent (process %d)", pid))
				}
			}
		}
		if os.Remove(ap) == nil {
			stopped = append(stopped, ap)
		}
	}
	return stopped
}

// oldRCLoop: cmdline (as /proc gives it, words divided by NUL) is the
// restart loop older builds started: a shell running the loop's text
// (started by the installer), or a shell running rc.local (started at
// boot; the loop is a part of that shell). Not the loop of this build.
func oldRCLoop(cmdline string) bool {
	w := strings.Split(strings.TrimRight(cmdline, "\x00"), "\x00")
	if len(w) < 2 || strings.Contains(cmdline, "hcimig-agent-loop") {
		return false
	}
	switch filepath.Base(strings.TrimPrefix(w[0], "-")) {
	case "sh", "bash", "dash", "ash", "ksh":
	default:
		return false
	}
	if w[1] == "-c" && len(w) >= 3 {
		return strings.HasPrefix(w[2], "(while :; do ") && strings.Contains(w[2], "hcimig") && strings.Contains(w[2], "# "+serviceName)
	}
	return filepath.Base(w[len(w)-1]) == "rc.local"
}

// inOwnUnit: this process is part of the systemd service itself (the agent
// removing itself): stopping the service would end the removal half-way.
func inOwnUnit() bool {
	b, err := os.ReadFile("/proc/self/cgroup")
	return err == nil && strings.Contains(string(b), serviceName+".service")
}

// winTask is one startup task hcimig registers on Windows: the agent's
// (serviceName) and the Hyper-V host agent's (hosttask.go). Both have the
// same triggers and settings; what differs is said here. The values are
// fixed: nothing changes them while the program runs.
type winTask struct {
	name string // the task's name in Task Scheduler
	desc string // what it runs, for its description
	what string // the same in the removal's lines ("agent")
	verb string // the command of the program that is behind it: "agent", "hyperv-host"
	// lock is the file in the state folder that the one instance keeps
	// open, shared with nobody, while it runs (serviceLock). Only SYSTEM
	// and Administrators can make files there, so no other account can
	// hold it first.
	lock string
	// mutex is the named lock of Windows that builds before 2026-12-14
	// held instead: a service of such a build that still runs (an update
	// in progress) counts as running when SYSTEM or Administrators made
	// it. One made by another account is not hcimig's and keeps nothing
	// from starting.
	mutex string
}

// takeServiceLock makes the state folder safe, then lets open (the
// system's own step, uninstall_windows.go) take or look at t's lock file
// in it. A folder that cannot be made safe is an error: nothing in it is
// trusted, the lock neither.
func takeServiceLock(t winTask, open func(path string) (bool, error)) (bool, error) {
	dir, err := statedir.Ensure()
	if err != nil {
		return false, err
	}
	return open(filepath.Join(dir, t.lock))
}

// agentTask is the agent's task (service.go above).
var agentTask = winTask{name: serviceName, desc: "hcimig migration agent", what: "agent", verb: "agent",
	lock: "agent.lock", mutex: `Global\hcimig-agent-service`}

// removal says how a person takes the task, its program and its files off this
// Windows. The command runs as it stands: the program's folder has a space in
// its name and is none that Windows looks for programs in, and only PowerShell
// takes it this way.
func (t winTask) removal(program string) string {
	return "in PowerShell as Administrator: & " + proto.PSQuote(program) + " " + t.verb + " --uninstall"
}

// write registers the startup task (Windows), or replaces it.
func (t winTask) write(program string, args []string) error {
	// The definition schtasks reads is made new in the state folder, where
	// only SYSTEM and Administrators can change it before it is read.
	dir, err := statedir.Ensure()
	if err != nil {
		return err
	}
	f := filepath.Join(dir, t.name+".xml")
	if err := statedir.CreateNew(f, utf16File(t.xml(program, args))); err != nil {
		return err
	}
	defer os.Remove(f)
	if out, err := exec.Command("schtasks", "/Create", "/TN", t.name, "/XML", f, "/F").CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks /Create: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// xml is the task as schtasks reads it: at the start of Windows and every
// minute after that, as SYSTEM, one instance at a time (see the top of
// this file for why), at normal priority: a task that names none starts its
// program at 7, whose disk priority is low (winPriority says what that does
// to a copy). The agent itself steps below the machine's programs.
func (t winTask) xml(program string, args []string) string {
	q := func(s string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
	}
	var cmdArgs []string
	for _, a := range args {
		cmdArgs = append(cmdArgs, `"`+a+`"`)
	}
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>` + q(t.desc+". To remove it, "+t.removal(program)) + `</Description></RegistrationInfo>
  <Triggers>
    <BootTrigger><Enabled>true</Enabled></BootTrigger>
    <TimeTrigger><Repetition><Interval>PT1M</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition><StartBoundary>2020-01-01T00:00:00</StartBoundary><Enabled>true</Enabled></TimeTrigger>
  </Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT0S</ExecutionTimeLimit>
    <RestartOnFailure><Interval>PT1M</Interval><Count>999</Count></RestartOnFailure>
    <Priority>4</Priority>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author"><Exec><Command>` + q(program) + `</Command><Arguments>` + q(strings.Join(cmdArgs, " ")) + `</Arguments></Exec></Actions>
</Task>`
}

// refresh: the running service looks at its own task (Windows). One made by
// an earlier build that holds it back is made anew, from this process's own
// arguments, so that a service that updated itself needs no new install.
// Nothing else is changed, and a task that is as it should be is left alone.
func (t winTask) refresh() {
	if runtime.GOOS != "windows" {
		return
	}
	out, err := exec.Command("schtasks", "/Query", "/TN", t.name, "/XML").Output()
	if err != nil {
		return
	}
	why := taskOutdated(string(out))
	if why == "" {
		return
	}
	if err := t.write(servicePaths().program, os.Args[1:]); err != nil {
		logf("the startup task %s of this %s could not be given %s: %v (it starts at the start of Windows, as before)", t.name, t.what, why, err)
		return
	}
	logf("the startup task %s of this %s was made anew with %s", t.name, t.what, why)
}

// taskOutdated: what the task whose definition this is (as schtasks prints
// it) lacks, in words; "" when it lacks nothing.
func taskOutdated(def string) string {
	def = strings.ReplaceAll(def, "\x00", "") // UTF-16
	var lacks []string
	if !strings.Contains(def, "<TimeTrigger>") {
		lacks = append(lacks, "an every-minute trigger (one that is ended or crashes is started again within a minute)")
	}
	// Priorities from 7 on, the default of a task that names none, start the
	// program at Windows' low disk priority.
	prio := 7
	if _, rest, ok := strings.Cut(def, "<Priority>"); ok {
		v, _, _ := strings.Cut(rest, "</Priority>")
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			prio = n
		}
	}
	if prio >= 7 {
		lacks = append(lacks, "normal disk priority (Windows starts the program of a task without it at low, and a busy disk then hardly lets it read)")
	}
	return strings.Join(lacks, " and ")
}

// installTask makes the agent's task and starts it.
func installTask(program string, args []string) error { return agentTask.install(program, args) }

// install makes the task and starts it.
func (t winTask) install(program string, args []string) error {
	if err := t.write(program, args); err != nil {
		return err
	}
	if out, err := exec.Command("schtasks", "/Run", "/TN", t.name).CombinedOutput(); err != nil {
		return fmt.Errorf("schtasks /Run: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// "Run" also succeeds when Windows starts nothing (an instance of the
	// task still counted as running; the lab, 2026-12-03): look for the
	// process itself before saying the service is installed.
	name := filepath.Base(program)
	for i := 0; i < taskStartPolls; i++ {
		if otherRuns(name) {
			return nil
		}
		time.Sleep(taskStartPoll)
	}
	return errNotStarted{t.name}
}

// errNotStarted: the startup task is registered and hcimig was not seen
// starting from it. The installer then says so and ends: it does not go
// on in its own window, because the task may still start the agent (a
// slow computer), and two agents must not share one identity.
type errNotStarted struct{ task string }

func (e errNotStarted) Error() string {
	return "the startup task " + e.task + " is registered, but hcimig has not started from it yet. It starts when this computer restarts; to start it now, run the task " + e.task + " in Task Scheduler"
}

// errTaskNotStarted is errNotStarted for the agent's task.
var errTaskNotStarted error = errNotStarted{serviceName}

// taskNotStarted: err says that a startup task (the agent's or the host
// agent's) did not start.
func taskNotStarted(err error) bool {
	var e errNotStarted
	return errors.As(err, &e)
}

// How long the installer looks for the agent the startup task started,
// and for an earlier one to end.
var (
	taskStartPoll  = time.Second
	taskStartPolls = 30
)

// taskOn switches the task of an earlier install on again (Windows; see
// endTask). Nothing happens when there is none.
func taskOn() { agentTask.on() }

func (t winTask) on() {
	if runtime.GOOS == "windows" {
		exec.Command("schtasks", "/Change", "/TN", t.name, "/ENABLE").Run()
	}
}

// off switches the task off (Windows): its every-minute trigger then
// starts nothing. Nothing happens when there is none.
func (t winTask) off() {
	if runtime.GOOS == "windows" {
		exec.Command("schtasks", "/Change", "/TN", t.name, "/DISABLE").Run()
	}
}

// endTask stops an agent an earlier install left running from the startup
// task, so that its program file can be replaced and "Run" starts the new
// one (the task runs one instance at a time). Nothing is ended when no
// other hcimig runs: an installer started by a task of this name would
// end itself.
func endTask(name string) { agentTask.end(name) }

func (t winTask) end(name string) {
	// Switched off first: the task's every-minute trigger must not start
	// the agent again between this stop and what follows it (the program
	// replaced by an install, the task deleted by a removal). An install
	// makes the task anew, switched on; taskOn puts it back when the
	// install fails before that.
	exec.Command("schtasks", "/Change", "/TN", t.name, "/DISABLE").Run()
	if !otherRuns(name) {
		return
	}
	exec.Command("schtasks", "/End", "/TN", t.name).Run()
	for i := 0; i < taskStartPolls && otherRuns(name); i++ {
		time.Sleep(taskStartPoll)
	}
}

// remove deletes the task (Windows) and says what it removed and left;
// nothing when there is no such task. byHand: a person removes hcimig, so
// the program the task started (exe, its file name) is another process
// and is stopped first (see removeService).
func (t winTask) remove(exe string, byHand bool) (removed []string, left []string) {
	if exec.Command("schtasks", "/Query", "/TN", t.name).Run() != nil {
		return nil, nil
	}
	if byHand && otherRuns(exe) {
		t.end(exe)
		if otherRuns(exe) {
			left = append(left, "the running "+t.what+": it did not stop when its task was ended; end "+exe+" in Task Manager")
		} else {
			removed = append(removed, "the running "+t.what+" (stopped)")
		}
	}
	if out, err := exec.Command("schtasks", "/Delete", "/TN", t.name, "/F").CombinedOutput(); err != nil {
		left = append(left, "scheduled task "+t.name+": "+strings.TrimSpace(string(out)))
	} else {
		removed = append(removed, "scheduled task "+t.name)
	}
	return removed, left
}

// registered: the task's file in System32\Tasks is there (Windows), which
// says that it is registered without asking schtasks.
func (t winTask) registered() bool {
	sr := os.Getenv("SystemRoot")
	return runtime.GOOS == "windows" && sr != "" && fileExists(filepath.Join(sr, "System32", "Tasks", t.name))
}

// removeService takes the service away (the uninstaller). The agent
// removing itself exits by itself, with status 0, which no restart rule
// acts on. A removal by hand (byHand) is another process: the agent the
// service started is stopped first (seen on the lab, Windows Server 2022,
// 2026-12-05: the task was deleted and the agent kept running and
// reporting). Reports what it removed.
func removeService(byHand bool) (removed []string, left []string) {
	p := servicePaths()
	if runtime.GOOS == "windows" {
		removed, left = agentTask.remove(filepath.Base(p.program), byHand)
	} else {
		if fileExists(p.unit) {
			exec.Command("systemctl", "disable", serviceName).Run()
			// A removal by hand, from outside the service: the agent the
			// service runs is stopped too (it kept running and reporting
			// before). The agent removing itself ends by itself.
			if !inOwnUnit() {
				if exec.Command("systemctl", "stop", serviceName).Run() == nil {
					removed = append(removed, "service "+serviceName+" (stopped)")
				}
			}
			if err := os.Remove(p.unit); err != nil {
				left = append(left, p.unit+": "+err.Error())
			} else {
				removed = append(removed, p.unit)
				exec.Command("systemctl", "daemon-reload").Run()
			}
		}
		for _, f := range p.rcFiles() {
			if ok, err := dropRCLocal(f); err != nil {
				left = append(left, f+": "+err.Error())
			} else if ok {
				removed = append(removed, f+" (the "+serviceName+" line)")
			}
		}
		removed = append(removed, stopRCLoop(p)...)
	}
	if fileExists(p.nodeFile) {
		if err := os.Remove(p.nodeFile); err != nil {
			left = append(left, p.nodeFile+": "+err.Error())
		} else {
			removed = append(removed, p.nodeFile)
		}
	}
	return removed, left
}

func addRCLocal(path, line string) error {
	b, _ := os.ReadFile(path)
	s := string(b)
	if strings.Contains(s, "# "+serviceName) {
		// A line of an earlier install: it may name another manager, or be
		// the loop of an older build. The new one takes its place.
		var keep []string
		for _, l := range strings.Split(s, "\n") {
			if !strings.HasSuffix(l, "# "+serviceName) {
				keep = append(keep, l)
			}
		}
		s = strings.Join(keep, "\n")
	}
	if s == "" {
		s = "#!/bin/sh\n"
	}
	// Before a final "exit 0", if there is one.
	if i := strings.LastIndex(s, "\nexit 0"); i >= 0 {
		s = s[:i+1] + line + "\n" + s[i+1:]
	} else {
		if !strings.HasSuffix(s, "\n") {
			s += "\n"
		}
		s += line + "\n"
	}
	if err := os.WriteFile(path, []byte(s), 0o755); err != nil {
		return err
	}
	return os.Chmod(path, 0o755)
}

// dropRCLocal removes the line addRCLocal added; ok: there was one.
func dropRCLocal(path string) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, nil
	}
	var keep []string
	found := false
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasSuffix(l, "# "+serviceName) {
			found = true
			continue
		}
		keep = append(keep, l)
	}
	if !found {
		return false, nil
	}
	return true, os.WriteFile(path, []byte(strings.Join(keep, "\n")), 0o755)
}

func copyFile(from, to string) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := to + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, to)
}

// unitExec: the words of a systemd ExecStart line. Only a word that needs it
// is quoted: systemd before 218 (RHEL 7.0 and 7.1, SLES 12, Debian 8) takes no
// quotes round the program's path and drops the whole line ("lacks
// ExecStart setting", a SLES 12 on the lab, 2026-12-15). A percent sign and
// a dollar sign are doubled: systemd would fill in something else there.
func unitExec(words []string) string {
	var out []string
	for _, w := range words {
		w = strings.NewReplacer("%", "%%", "$", "$$").Replace(w)
		if w == "" || strings.ContainsAny(w, " \t\"'\\;") {
			w = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(w) + `"`
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// shellJoin quotes each word for /bin/sh.
func shellJoin(words []string) string {
	var out []string
	for _, w := range words {
		out = append(out, "'"+strings.ReplaceAll(w, "'", `'\''`)+"'")
	}
	return strings.Join(out, " ")
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func dirExists(p string) bool { fi, err := os.Stat(p); return err == nil && fi.IsDir() }

// utf16File: the task XML as schtasks wants it (UTF-16 LE with a BOM).
func utf16File(s string) []byte {
	out := []byte{0xff, 0xfe}
	for _, r := range s {
		if r >= 0x10000 {
			r -= 0x10000
			hi, lo := 0xd800+(r>>10), 0xdc00+(r&0x3ff)
			out = append(out, byte(hi), byte(hi>>8), byte(lo), byte(lo>>8))
			continue
		}
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}
