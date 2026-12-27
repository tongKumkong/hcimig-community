package main

// The Hyper-V host agent as a service (2026-12-07).
//
// "hcimig hyperv-host --manager URL" used to run in the Administrator
// PowerShell window it was started in: closing the window, signing out or
// restarting the host stopped it and every copy from that host. Now, run
// elevated on Windows and without --foreground, it does what the agent's
// install command does (service.go, installreport.go), with names of its
// own so that the two never meet:
//  1. it enrols with the join code of the console's command (in memory
//     only) and keeps the node's own id and secret in its own node file,
//     hyperv-host.json beside the agent's node.json (SYSTEM and
//     Administrators only);
//  2. it puts the program in place (%ProgramFiles%\hcimig\hcimig.exe, the
//     agent's place: one program on a machine) and registers the task
//     hcimig-hyperv-host, with the agent's task's triggers and settings,
//     running "hcimig.exe hyperv-host --manager URL --foreground
//     --node-file FILE";
//  3. it starts the task, waits until the manager has seen the service
//     (installFlow), says how it went and exits: the window can be closed.
//
// The service proves itself with its node file only, never with a code
// (see managedAgent for why), so it keeps nothing its readers could enrol
// with: each reader gets a one-time code from the manager (readerCodes).
// One host service runs on a machine at a time (its own named lock).
//
// Stopping it cleanly: Windows ends a task's program without a word to it,
// and its readers then may not remove the checkpoints of the copies they
// were making. So whoever wants the service gone (a new install on the
// host, "hyperv-host --uninstall") leaves a request in the node file's
// folder (only SYSTEM and Administrators can write there) and waits for the
// service's lock to go: the service reads the request within seconds,
// stops its readers (each removes its checkpoint first) and ends, or
// removes hcimig as the console's Remove does.
//
// Built and tested with unit tests only; it has NOT run on a Hyper-V host
// yet.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/statedir"
)

// hostTask is the Hyper-V host agent's startup task.
var hostTask = winTask{name: manager.HostAgentTask, desc: "hcimig Hyper-V host agent", what: "host agent", verb: "hyperv-host",
	lock: "hyperv-host.lock", mutex: `Global\hcimig-hyperv-host-service`}

// hostNodeFile is where the host service keeps its identity: beside the
// agent's node file, under another name.
func hostNodeFile() string {
	return filepath.Join(filepath.Dir(servicePaths().nodeFile), "hyperv-host.json")
}

// How the host service reads requests, and how long a new install waits
// for an earlier service to stop its readers before it ends it.
var (
	hostRequestPoll = 3 * time.Second
	hostStopForNew  = 5 * time.Minute
)

// hostRunMode is what "hcimig hyperv-host" does here:
//
//	service    it is the service (--node-file, set by the task)
//	window     it runs in this window and installs nothing (--foreground,
//	           not Windows, or a rehearsal answered from a replay file)
//	not-admin  as window, and it says that nothing was installed because
//	           the shell is not elevated
//	install    it installs the service and exits
func hostRunMode(goos string, foreground bool, nodeFile string, replay bool, admin func() bool) string {
	switch {
	case nodeFile != "":
		return "service"
	case foreground || goos != "windows" || replay:
		return "window"
	case !admin():
		return "not-admin"
	}
	return "install"
}

// hostServiceArgs is the task's command line after the program.
func hostServiceArgs(mgr, nodeFile, name string) []string {
	args := []string{"hyperv-host", "--manager", mgr, "--foreground", "--node-file", nodeFile}
	if name != "" {
		args = append(args, "--name", name)
	}
	return args
}

// hostSvc is the host service's own files (nil: the host agent runs in a
// window and has none of these).
type hostSvc struct {
	nodeFile string // its identity
	spool    string // its own log spool ("" when not known)
}

// requestFile is where a request to the service is left (see the top).
func (s *hostSvc) requestFile() string {
	return filepath.Join(filepath.Dir(s.nodeFile), "hyperv-host.request")
}

// addTo completes the record of what hcimig put on this host: the task,
// the node file, the service's own spool and the folders, which go only
// when they are empty (the agent may use the same ones).
func (s *hostSvc) addTo(af *inventory.AgentFiles) {
	if s.spool != "" {
		af.Spool = s.spool
		af.Dirs = append(af.Dirs, filepath.Dir(s.spool))
	}
	af.Tasks = append(af.Tasks, hostTask.name)
	af.Files = append(af.Files, s.nodeFile)
	af.Dirs = append(af.Dirs, filepath.Dir(s.nodeFile))
	if d := filepath.Dir(af.Program); strings.EqualFold(filepath.Base(d), "hcimig") {
		af.Dirs = append(af.Dirs, d)
	}
	af.Dirs = uniqDirs(af.Dirs)
}

// remove takes the service's task and files away (the uninstaller's
// service step). The service removing itself is the program of that task:
// the task is deleted while it runs, which Windows allows, and the process
// then ends by itself, as the agent's does.
func (s *hostSvc) remove() (removed, left []string) {
	removed, left = hostTask.remove(filepath.Base(servicePaths().program), false)
	for _, f := range []string{s.nodeFile, s.requestFile()} {
		if !fileExists(f) {
			continue
		}
		if err := os.Remove(f); err != nil {
			left = append(left, f+": "+err.Error())
		} else if f == s.nodeFile {
			removed = append(removed, f)
		}
	}
	return removed, left
}

// takeRequest reads and deletes a request left for the service: "stop",
// "remove" or "" (none, or not readable).
// The state folder is made safe before a request is read: one that another
// account put there is removed then, and none is read from a folder that
// cannot be made safe.
func (s *hostSvc) takeRequest() string {
	f := s.requestFile()
	if !fileExists(f) {
		return ""
	}
	if err := statedir.Guard(f); err != nil {
		os.Remove(f)
		logf("a request left for this service is not carried out: %v", err)
		return ""
	}
	b, err := os.ReadFile(f)
	if err != nil {
		return ""
	}
	os.Remove(f)
	switch w := strings.TrimSpace(string(b)); w {
	case "stop", "remove":
		return w
	}
	return ""
}

// writeRequest leaves request what in file f, in the safe state folder.
func writeRequest(f, what string) error {
	if statedir.Holds(f) {
		return statedir.CreateNew(f, []byte(what))
	}
	return os.WriteFile(f, []byte(what), 0o600)
}

// userCacheBase is where this account keeps hcimig's spools and records.
func userCacheBase() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return base
}

// systemCacheBase is the system account's cache folder: where the host
// service (and its readers) keep spools and records, seen from a removal
// by hand that runs as an administrator.
func systemCacheBase() string {
	sr := os.Getenv("SystemRoot")
	if sr == "" {
		sr = `C:\Windows`
	}
	return filepath.Join(sr, "System32", "config", "systemprofile", "AppData", "Local")
}

// hostSpoolDirIn is the host service's own log spool under base.
func hostSpoolDirIn(base, mgr, name string) string {
	if i := strings.Index(mgr, "#"); i >= 0 {
		mgr = mgr[:i]
	}
	h := sha256.Sum256([]byte("hyperv-host|" + mgr + "|" + name))
	return filepath.Join(base, "hcimig", "log-spool-"+hex.EncodeToString(h[:6]))
}

// hostPlannedFiles is what the service will have put on this host, for the
// installer's own registration: the manager then has the removal command
// even if the service never reports.
func hostPlannedFiles(mgr, host string) *inventory.AgentFiles {
	af := &inventory.AgentFiles{OS: runtime.GOOS, Program: servicePaths().program}
	if runtime.GOOS == "windows" {
		af.SystemDrive = strings.ToUpper(os.Getenv("SystemDrive"))
	}
	(&hostSvc{nodeFile: hostNodeFile(), spool: hostSpoolDirIn(systemCacheBase(), mgr, host)}).addTo(af)
	return af
}

// installHostService stops an earlier host service, puts the program in
// place, registers the task and starts it (the install step of
// installFlow; the node file was written by the enrolment).
func installHostService(mgr, name string) error {
	if runtime.GOOS != "windows" {
		return errors.New("the Hyper-V host service is made on Windows only")
	}
	p := servicePaths()
	self := selfPath()
	if self == "" {
		return errors.New("cannot tell which file this program was started from")
	}
	if err := nodeFileKept(hostNodeFile()); err != nil {
		return err
	}
	if stopHostService("stop", hostStopForNew, os.Stdout) {
		fmt.Printf("the earlier host service did not stop within %s: it is ended now. A reader ended with it may leave the checkpoint of the copy it was making on its VM (named hcimig-...); the next copy of that migration removes it\n", hostStopForNew)
		hostTask.end(filepath.Base(p.program))
	}
	// A removal that has not finished (its task waits for the next start
	// of Windows) must not delete what is installed now.
	dropRemoveTask()
	if !strings.EqualFold(self, p.program) {
		if err := putProgram(self, p.program); err != nil {
			hostTask.on()
			return fmt.Errorf("copying the program to %s: %v", p.program, err)
		}
	}
	return hostTask.install(p.program, hostServiceArgs(mgr, hostNodeFile(), name))
}

// putProgram copies the program to its place. A program file that is
// still running (a reader of the earlier service that is still removing
// its checkpoint, or the agent of this machine) cannot be overwritten on
// Windows, but it can be renamed (replaceProgram).
func putProgram(from, to string) error {
	if !fileExists(to) {
		return copyFile(from, to)
	}
	tmp := to + ".new"
	if err := copyFile(from, tmp); err != nil {
		return err
	}
	return replaceProgram(to, tmp)
}

// stopHostService asks a running host service to stop ("stop") or to
// remove hcimig ("remove"), and waits up to wait for it to end. Its task
// is switched off first, so that its every-minute trigger does not start
// it again. Reports whether it still runs.
func stopHostService(what string, wait time.Duration, out io.Writer) bool {
	hostTask.off()
	if !serviceLockHeld(hostTask) {
		return false
	}
	s := &hostSvc{nodeFile: hostNodeFile()}
	if err := writeRequest(s.requestFile(), what); err != nil {
		fmt.Fprintf(out, "the running host service could not be asked to %s (%v)\n", what, err)
		return true
	}
	fmt.Fprintln(out, "the host service runs: it is asked to "+map[string]string{"stop": "stop", "remove": "remove hcimig"}[what]+
		". Its readers stop first; each removes the checkpoint of the copy it was making (a merge can take a while)...")
	t0 := time.Now()
	said := t0
	for serviceLockHeld(hostTask) {
		if time.Since(t0) >= wait {
			return true
		}
		if time.Since(said) >= time.Minute {
			said = time.Now()
			fmt.Fprintf(out, "still waiting for the host service to end (%s)...\n", time.Since(t0).Round(time.Second))
		}
		time.Sleep(time.Second)
	}
	return false
}

// newHostInstallFlow is the agent's install flow with the host service's
// install, names and evidence.
func newHostInstallFlow(c *mgrClient, mgr, name string) *installFlow {
	p := servicePaths()
	return &installFlow{c: c, how: "windows-task", program: p.program, out: os.Stdout,
		replaced: fileExists(p.program) || hostTask.registered(),
		install:  func() error { return installHostService(mgr, name) },
		evidence: func(how string) string { return serviceEvidence(how, hostTask.name) },
		env:      installEnvRecord}
}

// hostInstallText is what the installer says at its end, and its exit
// status; -1: the install failed, and the host agent goes on in this
// window (no service exists, so nothing runs twice).
func hostInstallText(o installOutcome, program string) (string, int) {
	rm := "To remove it, " + hostTask.removal(program) + "\n"
	switch o.State {
	case "failed":
		return o.Reason + ": hcimig goes on in this window; it stops when the window is closed", -1
	case "installed":
		return fmt.Sprintf("hcimig is installed as a service on this Hyper-V host (task %s), and the service has reached the manager (%d s). It starts when Windows starts. This window can be closed.\n", hostTask.name, o.Seconds) + rm, 0
	case "unconfirmed":
		return fmt.Sprintf("hcimig is enrolled and its service (task %s) is in place, but whether the service reached the manager could not be checked: %s. Look at this host in the console. This window can be closed.\n", hostTask.name, o.Reason) + rm, 0
	}
	return fmt.Sprintf("hcimig is enrolled, but its service (task %s) has not reached the manager: %s.\nWhat was seen of it is sent to the manager (the host's events). Look at the task %s in Task Scheduler, then run the command again.\n", hostTask.name, o.Reason, hostTask.name) + rm, 1
}

// finishHostInstall prints the outcome and ends the installer (afterEnrol),
// except after a failed install.
func finishHostInstall(o installOutcome) {
	text, code := hostInstallText(o, servicePaths().program)
	if code < 0 {
		logf("%s", text)
		return
	}
	fmt.Print(text)
	tl().SyncFiles(3 * time.Second)
	os.Exit(code)
}

// hostEnding is 1 from the moment this host's service stops its readers to
// end (a new install, or a removal): a reader the manager sends again in
// that time is not started. The lab, release 144's deploy: the manager saw
// the service report no VM, sent all four again 12 s later ("it did not
// report it"), the stopping service started them, and it then waited five
// minutes for readers that were never going to end; the installer ended it.
// The service that starts next is sent the VMs as usual.
var hostEnding int32

// hostStop carries out a "stop" request: the readers stop (each removes its
// checkpoint first) and the service ends. The task was switched off by
// whoever asked, so it is not started again until that one has finished.
func hostStop(c *mgrClient, sup *collector.Supervisor) {
	logf("asked to stop on this host (a new install of hcimig): stopping the readers first")
	atomic.StoreInt32(&hostEnding, 1)
	sup.Detach("", "")
	deadline := time.Now().Add(hostStopWait)
	for sup.Running() > 0 && time.Now().Before(deadline) {
		time.Sleep(time.Second)
	}
	c.flushLogs(5 * time.Second)
	tl().SyncFiles(3 * time.Second)
	os.Exit(0)
}

// hostCheckpointNote says what becomes of the readers' checkpoints.
const hostCheckpointNote = "Checkpoints: a reader that is stopped removes the checkpoint of the copy it was making before it ends. A reader that was ended by force (Task Manager, or Windows ending it with the service) leaves it on its VM, named hcimig-<job>-...: the next copy of the same migration removes it, and so does this removal when it is on this host's record. To look for one yourself, in PowerShell on the host: Get-VM | Get-VMSnapshot | Where-Object Name -like 'hcimig-*' and to remove it: add | Remove-VMSnapshot (Hyper-V Manager has no Delete for a recovery checkpoint)."

// hostUninstallByHand is "hcimig hyperv-host --uninstall": the removal on a
// host whose manager is gone. A running service is asked to remove hcimig
// itself, as the console's Remove does (it knows its readers and their
// spools); what is left after that, or everything when no service runs,
// is removed here.
func hostUninstallByHand() {
	if runtime.GOOS != "windows" {
		fatal("--uninstall removes the Hyper-V host service from a Windows host; there is none here")
	}
	if !isAdmin() {
		fatal("hyperv-host --uninstall must run in PowerShell as Administrator")
	}
	p := servicePaths()
	svc := &hostSvc{nodeFile: hostNodeFile()}
	ns, _ := readNodeState(svc.nodeFile) // read before the removal takes it away
	byService := serviceLockHeld(hostTask)
	if byService {
		if stopHostService("remove", hostStopWait+2*time.Minute, os.Stdout) {
			fmt.Println("the host service has not finished removing hcimig yet (a reader is still stopping). It goes on by itself: this window can be closed. Run this command again later to see what is left.")
			os.Exit(1)
		}
		fmt.Println("the host service removed hcimig and ended. What is still there:")
	} else {
		hostTask.off()
		fmt.Println("no host service runs here. If hcimig hyperv-host runs in a PowerShell window, close that window first.")
	}
	if ns != nil {
		svc.spool = hostSpoolDirIn(systemCacheBase(), firstNonEmpty(ns.Given, ns.Manager), ns.Name)
	}
	af := &inventory.AgentFiles{OS: runtime.GOOS, Program: p.program, SystemDrive: strings.ToUpper(os.Getenv("SystemDrive")),
		Dirs: []string{filepath.Join(systemCacheBase(), "hcimig")}}
	svc.addTo(af)
	u := &uninstaller{files: af, removeProgram: removeRunningProgram, lt: tl(), step: "cleanup.host-agent", service: svc.remove}
	// The reference points kept for short cutovers: in the system
	// account's record (the service) and in this account's (an earlier
	// run in a window).
	leftRP := 0
	var leftCP []string
	for _, d := range uniqDirs([]string{hypervLedgerDirIn(systemCacheBase()), hypervLedgerDir()}) {
		if dirExists(d) {
			leftCP = dropCheckpoints(hypervClientIn(d)) // each time the whole host is looked at
			n := hypervClientIn(d).DropAll(context.Background())
			leftRP += n
			if n == 0 {
				dropEmptyLedger(d)
			}
		}
	}
	res := u.run()
	if leftRP > 0 {
		res.Left = append(res.Left, fmt.Sprintf("%d reference point(s) could not be removed; they are listed in %s", leftRP, hypervLedgerDirIn(systemCacheBase())))
		res.State = "partial"
	}
	if len(leftCP) > 0 {
		res.Left, res.State = append(res.Left, leftCP...), "partial"
	}
	printUninstall(res)
	fmt.Println(hostCheckpointNote)
	if !byService && ns != nil && strings.Contains(ns.Manager, "#sha256=") {
		reportUninstall(ns, res)
	}
	tl().SyncFiles(3 * time.Second)
	if res.State != "removed" {
		os.Exit(1)
	}
}

// hostInstallReg is the installer's own registration (not the service's:
// Service is not set, so the manager can tell the two apart).
func hostInstallReg(mgr, host string) *manager.RegisterReq {
	return &manager.RegisterReq{Kind: "hyperv-host", Name: host, Version: Version, IPs: localIPs(), AgentFiles: hostPlannedFiles(mgr, host)}
}
