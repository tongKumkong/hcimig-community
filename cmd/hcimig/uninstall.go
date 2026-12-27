package main

// Removing hcimig from the machine it runs on: "hcimig agent --uninstall"
// by hand, or the manager's "uninstall" command to a managed agent or a
// Hyper-V host agent.
//
// Only what this program created is removed, each path checked:
//   - its own executable (the file it was started from, named hcimig*);
//   - its log spool directory (named log-spool-* or hcimig*), and in it only
//     the files a spool consists of (events.jsonl[.N], state.json[.tmp]);
//   - the directories it made for itself (named hcimig*), only when empty.
//
// Nothing is found by pattern, nothing above those paths is touched, and a
// symbolic link is never followed or removed.

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/source"
	"hcimig/internal/statedir"
	"hcimig/internal/trace"
	"hcimig/internal/track"
	"hcimig/internal/wintrack"
)

// bootImage reports whether this process runs from the hcimig boot image
// (SOURCE or COLLECTOR mode): nothing is installed on the machine then.
func bootImage() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat("/run/hcimig/mode")
	return err == nil
}

// selfPath is the file this process was started from, links resolved.
func selfPath() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	return exe
}

// agentFiles is what this agent created on its machine, reported when it
// enrols. nil when the machine being migrated has nothing of hcimig on it:
// agentless readers (VMware, Hyper-V and Nutanix VMs are read from outside),
// readers started by a collector or the manager (they run the program of
// their parent), an agent sending image files (it runs on some other
// computer, often from the build directory in rehearsals), and the boot
// image.
func (a *agentFlags) agentFiles(spool string) *inventory.AgentFiles {
	if a.vsphere != "" || a.hyperv || a.nutanix != "" || a.via != "" || len(a.images) > 0 || bootImage() {
		return nil
	}
	af := &inventory.AgentFiles{OS: runtime.GOOS, Program: selfPath(), Spool: spool, InGuest: true}
	if af.Program == "" {
		return nil
	}
	if spool != "" && strings.EqualFold(filepath.Base(filepath.Dir(spool)), "hcimig") {
		af.Dirs = append(af.Dirs, filepath.Dir(spool))
	}
	if runtime.GOOS == "windows" {
		af.SystemDrive = strings.ToUpper(os.Getenv("SystemDrive"))
		if d := statedir.Path(); d != "" {
			af.Dirs = append(af.Dirs, d) // shadow copy bookkeeping (internal/source)
		}
	}
	af.Dirs = append(af.Dirs, serviceDirs()...)
	if p := servicePaths(); p.unit != "" {
		for _, u := range []string{p.unit, "/etc/systemd/system/multi-user.target.wants/" + serviceName + ".service"} {
			if _, err := os.Lstat(u); err == nil {
				af.Units = append(af.Units, u)
			}
		}
		for _, f := range p.rcFiles() {
			b, err := os.ReadFile(f)
			if err != nil || !strings.Contains(string(b), "# "+serviceName) {
				continue
			}
			af.RCLocal = f
			// Red Hat 5 and 6: /etc/rc.local is a link to rc.d/rc.local.
			// The file itself is named, because the clean-up on the new VM
			// follows no links (seen on CentOS 6.6: the line stayed there).
			if rp, err := filepath.EvalSymlinks(f); err == nil && filepath.Base(rp) == "rc.local" {
				af.RCLocal = rp
			}
			break
		}
	}
	if runtime.GOOS == "windows" {
		// The startup task (service.go): its file in System32\Tasks says it
		// is registered, without asking schtasks at every registration.
		if sr := os.Getenv("SystemRoot"); sr != "" && fileExists(filepath.Join(sr, "System32", "Tasks", serviceName)) {
			af.Tasks = append(af.Tasks, serviceName)
		}
	}
	af.Dirs = uniqDirs(af.Dirs)
	return af
}

// ownFiles: files hcimig itself leaves in its folders that go with them
// (the write-tracking test file and the marker of internal/wintrack).
// Also the record of services stopped before a final copy (services.go)
// and the record of tries to make a shadow copy set (source/shadowset.go).
// Also the services' single-instance locks and the startup tasks'
// definitions, should one be left (service.go).
var ownFiles = map[string]bool{"write-tracking-test.bin": true, "kernel-logger-started": true, "loop.pid": true, "agent.pid": true,
	"stopped-services.json": true, "shadowset-try.txt": true, "shadows.txt": true,
	"agent.lock": true, "hyperv-host.lock": true, "task.xml": true, serviceName + ".xml": true, manager.HostAgentTask + ".xml": true,
	removeTaskFileName: true}

// afterExitFiles go only once this process has ended: the single-instance
// lock it holds (Windows deletes it when its holder ends) and the removal
// task's script, which deletes itself and then the state folder.
var afterExitFiles = map[string]bool{"agent.lock": true, "hyperv-host.lock": true, removeScriptName: true}

// uniqDirs: each folder once (Windows: in any case).
func uniqDirs(ds []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range ds {
		k := filepath.Clean(d)
		if runtime.GOOS == "windows" {
			k = strings.ToLower(k)
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, d)
		}
	}
	return out
}

// serviceDirs: the folders of the service (service.go), removed when empty.
func serviceDirs() []string {
	p := servicePaths()
	var out []string
	for _, d := range []string{filepath.Dir(p.nodeFile), filepath.Dir(p.program)} {
		// Only a folder of hcimig's own: on Linux the program lies in a
		// folder of the system (the program itself is reported as such).
		if strings.EqualFold(filepath.Base(d), "hcimig") && dirExists(d) {
			out = append(out, d)
		}
	}
	return out
}

// hostAgentFiles is what the Hyper-V host agent created: its program and the
// folder its readers keep their log spools in; as a service (svc) also its
// startup task, its node file, its own log spool and its folders
// (hosttask.go).
func hostAgentFiles(mgr string, svc *hostSvc) *inventory.AgentFiles {
	af := &inventory.AgentFiles{OS: runtime.GOOS, Program: selfPath()}
	if af.Program == "" {
		return nil
	}
	if runtime.GOOS == "windows" {
		af.SystemDrive = strings.ToUpper(os.Getenv("SystemDrive"))
	}
	probe := agentFlags{manager: mgr, hyperv: true, vm: "x"}
	af.Dirs = []string{filepath.Dir(probe.spoolDir())}
	if svc != nil {
		svc.addTo(af)
	}
	return af
}

// uninstaller removes what one hcimig program created.
type uninstaller struct {
	files *inventory.AgentFiles
	// extraSpools: spools of children it started (a Hyper-V host's readers).
	extraSpools []string
	// sweep: hcimig's folders on this machine wherever an agent or its
	// installer may have kept spools (hcimigFoldersHere): their log spools
	// go as well, and the folders when empty. Set by the agent's removals.
	sweep []string
	// closeSpool stops this process writing to its own spool first.
	closeSpool func()
	// removeProgram deletes the running executable (platform specific).
	removeProgram func(path string) (string, error)
	lt            *trace.Logger
	step          string
	// byHand: a person runs "agent --uninstall"; the agent the service
	// started is another process and has to be stopped as well.
	byHand bool
	// goesOff: the machine is shut down, or taken off the network, right
	// after the removal: the end of a cutover.
	goesOff bool
	// service, when set, takes away a service that is not the agent's
	// (the Hyper-V host agent's task and node file, hosttask.go) and says
	// what it removed and left. It runs before the program and the
	// folders go, so that the folders can be empty by then.
	service func() (removed, left []string)
}

// programSharedWith says who else on this machine runs from the program
// file a removal is about to delete ("" nobody). The agent's service and
// the Hyper-V host agent's service are one file in one place
// (%ProgramFiles%\hcimig\hcimig.exe): removing one of them must not take
// the other's program away. step is the removal's (cleanup.host-agent: the
// host agent is going). Replaceable in tests.
var programSharedWith = func(step, program string) string {
	if runtime.GOOS != "windows" || !strings.EqualFold(program, servicePaths().program) {
		return ""
	}
	if step == "cleanup.host-agent" {
		if agentTask.registered() {
			return "the migration agent installed on this machine (task " + agentTask.name + ") runs from it; kept. It goes when that agent is removed, " + agentTask.removal(program)
		}
		return ""
	}
	if hostTask.registered() {
		return "the Hyper-V host agent's service on this machine (task " + hostTask.name + ") runs from it; kept. It goes when that service is removed, " + hostTask.removal(program)
	}
	return ""
}

var spoolFile = regexp.MustCompile(`^(events\.jsonl(\.[0-9]+)?|state\.json(\.tmp)?|agent\.log(\.[0-9]+)?|` + readerMark + `)$`)

// readerMark is a file a reader puts into its log spool when a host
// service started it (a Hyper-V host's reader of one VM). The host's
// removal takes every spool that carries it, also those of readers the
// running service never saw: of a migration that was finished before the
// service last started, of an earlier installation for another manager,
// or left by a removal that did not finish. Without it such a spool stayed
// in the folder for ever and every later removal ended "partial" over it
// (the lab, 2026-12-07).
const readerMark = "reader-of-host"

// markReaderSpool: this process is a reader a host service started.
func markReaderSpool(spool, host string) {
	if spool == "" {
		return
	}
	os.WriteFile(filepath.Join(spool, readerMark), []byte(host+"\n"), 0o600)
}

// markedReaderSpools lists the log spools in dirs (the folders hcimig keeps
// its spools in) that carry a reader's mark.
func markedReaderSpools(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		ms, _ := filepath.Glob(filepath.Join(d, "log-spool-*", readerMark))
		for _, m := range ms {
			if st, err := os.Lstat(m); err == nil && st.Mode().IsRegular() {
				out = append(out, filepath.Dir(m))
			}
		}
	}
	return out
}

func hcimigName(base string) bool { return strings.HasPrefix(strings.ToLower(base), "hcimig") }

// run removes everything and says what happened.
func (u *uninstaller) run() *manager.UninstallResult {
	res := &manager.UninstallResult{}
	af := u.files
	if af == nil || af.Program == "" {
		res.State, res.Detail = "refused", "this hcimig did not install anything on this machine (it reads a VM from outside, or runs from the boot image)"
		return res
	}
	sp := u.lt.Step(u.step, trace.F{"program": af.Program, "spool": af.Spool, "dirs": af.Dirs, "spools": u.extraSpools})
	if u.step == "cleanup.agent" {
		servicesBeforeRemoval(u.lt, u.goesOff)
	}
	if u.closeSpool != nil {
		u.closeSpool()
	}
	left := func(p, why string) { res.Left = append(res.Left, p+": "+why) }
	if u.step == "cleanup.agent" {
		// The service the install command left (service.go): only what
		// has its exact name. First: a removal by hand stops the agent the
		// service runs, and that agent writes its last lines ("interrupted,
		// cleaning up") into its spool as it ends. Stopped after its spool
		// was removed, it made the folder again (the lab, release 141:
		// /tmp/hcimig/log-spool-* left after "result: removed").
		rm, l := serviceRemover(u.byHand)
		res.Removed = append(res.Removed, rm...)
		res.Left = append(res.Left, l...)
	}
	spools := append([]string{}, u.extraSpools...)
	if af.Spool != "" {
		spools = append([]string{af.Spool}, spools...)
	}
	if u.step == "cleanup.host-agent" {
		spools = append(spools, markedReaderSpools(af.Dirs)...) // its readers' spools, whoever started them
	}
	dirs := af.Dirs
	if len(u.sweep) > 0 {
		spools = append(spools, sweptSpools(u.sweep)...)
		dirs = append(append([]string{}, dirs...), u.sweep...)
	}
	seen := map[string]bool{}
	for _, d := range spools {
		if k := filepath.Clean(d); !seen[k] {
			seen[k] = true
			u.removeSpool(d, res, left)
		}
	}
	if len(u.sweep) > 0 {
		takeInstallLogs(res, left)
	}
	if u.step == "cleanup.agent" {
		// Write tracking ends here: this process's own, and what an agent that
		// was ended by force, or started anew by its update, has left running in
		// the kernel. Its test file and marker (Windows) are closed and
		// deleted with it. Seen on the lab (Windows 7): the agent removed
		// itself with its tracker still open, and the two files kept
		// %ProgramData%\hcimig on the source.
		source.StopTracking()
		wintrack.StopLeftover()
		if _, err := track.StopLeftover(track.Config{}); err != nil {
			left("the kernel's record of this machine's writes", err.Error())
		}
	}
	if u.service != nil {
		rm, l := u.service()
		res.Removed = append(res.Removed, rm...)
		res.Left = append(res.Left, l...)
	}
	// The program a self-update replaced (selfupdate.go, Windows): seen on
	// the lab left next to the program, and its folder kept for it.
	if old := af.Program + ".old"; hcimigName(filepath.Base(old)) {
		if st, err := os.Lstat(old); err == nil && st.Mode().IsRegular() {
			if err := os.Remove(old); err == nil {
				res.Removed = append(res.Removed, old)
			}
		}
	}
	if why := programSharedWith(u.step, af.Program); why != "" {
		res.Program = "left"
		left(af.Program, why)
	} else {
		u.removeProgramFile(af.Program, res, left)
	}
	for _, d := range uniqDirs(dirs) {
		u.removeEmptyDir(d, res, left)
	}
	res.State = "removed"
	if len(res.Left) > 0 {
		res.State = "partial"
	}
	sp.Set("removed", res.Removed)
	sp.Set("not_found", res.NotFound)
	sp.Set("left", res.Left)
	sp.Set("program_state", res.Program)
	switch {
	case res.State == "partial":
		sp.Event(trace.Warn, "not everything could be removed: "+strings.Join(res.Left, "; "), nil)
		sp.EndMsg(nil, "hcimig removed from this machine, except what is listed")
	case res.Program == "after-exit":
		sp.EndMsg(nil, "hcimig removed from this machine; its program file (and its own folder, when nothing else is in it) is deleted as soon as this process has exited, or when this machine next starts")
	case res.Program == "at-restart":
		sp.EndMsg(nil, "hcimig removed from this machine; its program file (and its own folder, when nothing else is in it) is deleted at the next restart")
	default:
		sp.EndMsg(nil, "hcimig removed from this machine")
	}
	return res
}

func (u *uninstaller) removeSpool(dir string, res *manager.UninstallResult, left func(string, string)) {
	if dir == "" {
		return
	}
	base := filepath.Base(dir)
	if !strings.HasPrefix(strings.ToLower(base), "log-spool-") && !hcimigName(base) {
		left(dir, "not named like an hcimig log spool; not touched")
		return
	}
	st, err := os.Lstat(dir)
	if os.IsNotExist(err) {
		res.NotFound = append(res.NotFound, dir)
		return
	}
	if err != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		left(dir, "not a directory; not touched")
		return
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		left(dir, err.Error())
		return
	}
	others := 0
	for _, e := range ents {
		if !spoolFile.MatchString(e.Name()) || !e.Type().IsRegular() {
			others++
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !os.IsNotExist(err) {
			others++
		}
	}
	if others > 0 {
		left(dir, fmt.Sprintf("%d file(s) in it that hcimig did not write; kept", others))
		return
	}
	if err := os.Remove(dir); err != nil {
		left(dir, err.Error())
		return
	}
	res.Removed = append(res.Removed, dir)
}

func (u *uninstaller) removeProgramFile(p string, res *manager.UninstallResult, left func(string, string)) {
	if !hcimigName(filepath.Base(p)) {
		res.Program = "left"
		left(p, "the program is not named hcimig*; not deleted (delete it yourself if it is hcimig)")
		return
	}
	st, err := os.Lstat(p)
	if os.IsNotExist(err) {
		res.Program = "not-found"
		res.NotFound = append(res.NotFound, p)
		return
	}
	if err != nil || !st.Mode().IsRegular() {
		res.Program = "left"
		left(p, "not a regular file; not deleted")
		return
	}
	how, err := u.removeProgram(p)
	res.Program = how
	if err != nil {
		left(p, err.Error())
		return
	}
	if how == "removed" {
		res.Removed = append(res.Removed, p)
	}
}

func (u *uninstaller) removeEmptyDir(d string, res *manager.UninstallResult, left func(string, string)) {
	if !hcimigName(filepath.Base(d)) {
		left(d, "not named hcimig*; not touched")
		return
	}
	st, err := os.Lstat(d)
	if os.IsNotExist(err) {
		return // never made on this machine: nothing to report
	}
	if err != nil || !st.IsDir() {
		left(d, "not a directory; not touched")
		return
	}
	ents, _ := os.ReadDir(d)
	var rest []os.DirEntry
	for _, e := range ents {
		// hcimig's own leftovers go with the folder: regular files only.
		if ownFiles[strings.ToLower(e.Name())] && e.Type().IsRegular() {
			if err := os.Remove(filepath.Join(d, e.Name())); err == nil {
				res.Removed = append(res.Removed, filepath.Join(d, e.Name()))
				continue
			}
		}
		rest = append(rest, e)
	}
	ents = rest
	// The folder of the program that is still running (the installed
	// agent's own, "C:\Program Files\hcimig"): the program goes once this
	// process has ended, and what deletes it takes the folder with it when
	// nothing else is in it. Seen on the lab: it was reported as "not
	// empty, kept (hcimig.exe)" and the whole removal as incomplete.
	// So is the state folder that holds only what goes after this process
	// (afterExitFiles).
	if len(ents) > 0 && (res.Program == "after-exit" || res.Program == "at-restart") && u.files != nil {
		later := 0
		for _, e := range ents {
			if strings.EqualFold(filepath.Clean(filepath.Join(d, e.Name())), filepath.Clean(u.files.Program)) ||
				(afterExitFiles[strings.ToLower(e.Name())] && e.Type().IsRegular()) {
				later++
			}
		}
		if later == len(ents) {
			return
		}
	}
	if len(ents) > 0 {
		var names []string
		for i, e := range ents {
			if i == 5 {
				names = append(names, "...")
				break
			}
			names = append(names, e.Name())
		}
		left(d, "not empty, kept ("+strings.Join(names, ", ")+")")
		return
	}
	if err := os.Remove(d); err != nil {
		left(d, err.Error())
		return
	}
	res.Removed = append(res.Removed, d)
}

// removeRunningProgram deletes this program's own file. On Linux and macOS a
// running program's file can simply be removed. On Windows it cannot: a
// helper is started that waits for this process to end, then deletes it;
// if the helper cannot be started the file is deleted at the next restart.
var removeRunningProgram = func(p string) (string, error) {
	if runtime.GOOS != "windows" {
		if err := os.Remove(p); err != nil {
			return "left", err
		}
		return "removed", nil
	}
	return windowsSelfDelete(p)
}

// removeTaskName is the one-time task that deletes the program file of an
// agent that removed itself on Windows. A program cannot delete itself
// while it runs, and a helper process started by the agent does not always
// get to it: with "shut the source down at cutover" Windows goes down a few
// seconds later (lab, Windows 7, 2026-12-05: the program file was still
// there after the restart). The task runs at once and again at every start
// of Windows until the file is gone; then it deletes itself and its script.
const removeTaskName = "hcimig-remove"

// The removal task's script and the definition schtasks registers it from
// are kept in the state folder (internal/statedir), where only SYSTEM and
// Administrators can make or change a file, and are made new there, never
// opened as they are: the task runs the script as SYSTEM. The definition
// is deleted once registered; the script deletes itself at its end, and
// then the state folder when nothing else is in it.
const (
	removeScriptName   = "hcimig-remove.ps1"
	removeTaskFileName = "hcimig-remove.xml"
)

// removeScriptPath is where the removal task's script is kept ("" on a
// system without the state folder).
func removeScriptPath() string {
	d := statedir.Path()
	if d == "" {
		return ""
	}
	return strings.TrimRight(d, `\`) + `\` + removeScriptName
}

// legacyRemoveScriptPath is where builds before 2026-12-14 kept the
// script: an install deletes one an earlier removal left there.
func legacyRemoveScriptPath(systemRoot string) string {
	if systemRoot == "" {
		systemRoot = `C:\Windows`
	}
	return systemRoot + `\Temp\hcimig-remove.ps1`
}

// writeRemoveFiles makes the removal task's script (for program exe) and
// its definition, new, in the state folder made safe first.
func writeRemoveFiles(exe, systemRoot string) (script, def string, err error) {
	dir, err := statedir.Ensure()
	if err != nil {
		return "", "", err
	}
	script, def = filepath.Join(dir, removeScriptName), filepath.Join(dir, removeTaskFileName)
	if err := statedir.CreateNew(script, append([]byte{0xef, 0xbb, 0xbf}, windowsRemoveScript(exe)...)); err != nil {
		return "", "", err
	}
	if err := statedir.CreateNew(def, utf16File(windowsRemoveTaskXML(systemRoot))); err != nil {
		os.Remove(script)
		return "", "", err
	}
	return script, def, nil
}

// windowsRemoveScript is the script of the removal task (PowerShell 2.0 and
// later; saved as UTF-8 with a mark, so any path can be in it). When the
// agent has been installed again meanwhile (its startup task exists), the
// program is the new install's and stays; the task and script still go.
func windowsRemoveScript(exe string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	dir := ""
	if d := windowsDir(exe); hcimigName(windowsBase(d)) {
		dir = d
	}
	state := ""
	if d := statedir.Path(); hcimigName(windowsBase(d)) {
		state = d
	}
	return "# hcimig: deletes its program file once the agent has ended, then this script and its task (" + removeTaskName + "), and hcimig's state folder when nothing else is in it.\r\n" +
		"$ErrorActionPreference = 'SilentlyContinue'\r\n" +
		"$exe = " + quote(exe) + "\r\n" +
		"$dir = " + quote(dir) + "\r\n" +
		"$state = " + quote(state) + "\r\n" +
		"schtasks /Query /TN " + serviceName + " 2>&1 | Out-Null\r\n" +
		"$again = ($LASTEXITCODE -eq 0)\r\n" +
		"if (-not $again) {\r\n" +
		"  for ($i = 0; $i -lt 60; $i++) {\r\n" +
		"    if (-not (Test-Path -LiteralPath $exe)) { break }\r\n" +
		"    Remove-Item -LiteralPath $exe -Force\r\n" +
		"    if (-not (Test-Path -LiteralPath $exe)) { break }\r\n" +
		"    Start-Sleep -Seconds 2\r\n" +
		"  }\r\n" +
		"  if (-not (Test-Path -LiteralPath $exe)) { Remove-Item -LiteralPath ($exe + '.old') -Force }\r\n" +
		"  if ($dir -and -not (Test-Path -LiteralPath $exe)) { try { [System.IO.Directory]::Delete($dir) } catch {} }\r\n" +
		"}\r\n" +
		"if ($again -or -not (Test-Path -LiteralPath $exe)) {\r\n" +
		"  schtasks /Delete /TN " + removeTaskName + " /F 2>&1 | Out-Null\r\n" +
		"  Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force\r\n" +
		"  if ($state) { try { [System.IO.Directory]::Delete($state) } catch {} }\r\n" +
		"}\r\n"
}

// windowsRemoveTaskXML is the removal task: the system account, at once
// (schtasks /Run) and at every start of Windows, ten minutes at most.
func windowsRemoveTaskXML(systemRoot string) string {
	q := func(s string) string {
		return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
	}
	ps := "powershell.exe"
	if systemRoot != "" {
		ps = systemRoot + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	}
	args := `-NoProfile -NonInteractive -ExecutionPolicy Bypass -File "` + removeScriptPath() + `"`
	return `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Description>hcimig: deletes the program file of the agent that removed itself, then this task</Description></RegistrationInfo>
  <Triggers><BootTrigger><Enabled>true</Enabled></BootTrigger></Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId><RunLevel>HighestAvailable</RunLevel></Principal></Principals>
  <Settings>
    <MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>
    <DisallowStartIfOnBatteries>false</DisallowStartIfOnBatteries>
    <StopIfGoingOnBatteries>false</StopIfGoingOnBatteries>
    <ExecutionTimeLimit>PT10M</ExecutionTimeLimit>
    <Enabled>true</Enabled>
  </Settings>
  <Actions Context="Author"><Exec><Command>` + q(ps) + `</Command><Arguments>` + q(args) + `</Arguments></Exec></Actions>
</Task>`
}

// windowsDir and windowsBase split a Windows path at its last backslash
// (filepath does that only when built for Windows; the tests run elsewhere).
func windowsDir(p string) string {
	if i := strings.LastIndexAny(p, `\/`); i > 0 {
		return p[:i]
	}
	return ""
}

func windowsBase(p string) string {
	return p[strings.LastIndexAny(p, `\/`)+1:]
}

// windowsDeleteHelper is the command that deletes path once process pid has
// exited: PowerShell (present from Windows 7 / 2008 R2 on) waits for the
// process (at most 5 minutes), then deletes the file, trying again for 20 s
// in case something (an antivirus) holds it briefly. When the file sat in a
// folder of hcimig's own (named hcimig*), the folder goes too if nothing
// else is in it (Directory.Delete refuses a folder that is not empty). The
// script goes as -EncodedCommand so no quoting of the path can break it.
// Folders in also go after that, each only when nothing is in it (the
// state folder, which held this process's single-instance lock).
func windowsDeleteHelper(pid int, path, systemRoot string, also ...string) (string, []string) {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	q := quote(path)
	script := fmt.Sprintf("Wait-Process -Id %d -Timeout 300 -ErrorAction SilentlyContinue; "+
		"for ($i = 0; $i -lt 10; $i++) { Remove-Item -LiteralPath %s -Force -ErrorAction SilentlyContinue; "+
		"if (-not (Test-Path -LiteralPath %s)) { break }; Start-Sleep -Seconds 2 }", pid, q, q)
	if dir := windowsDir(path); hcimigName(windowsBase(dir)) {
		script += fmt.Sprintf("; if (-not (Test-Path -LiteralPath %s)) { try { [System.IO.Directory]::Delete(%s) } catch {} }", q, quote(dir))
	}
	for _, d := range also {
		if hcimigName(windowsBase(d)) {
			script += fmt.Sprintf("; try { [System.IO.Directory]::Delete(%s) } catch {}", quote(d))
		}
	}
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	exe := "powershell.exe"
	if systemRoot != "" {
		exe = systemRoot + `\System32\WindowsPowerShell\v1.0\powershell.exe`
	}
	return exe, []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-WindowStyle", "Hidden",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(b)}
}

// uninstallReport sends the result to the manager (a few tries: it is the
// last thing this process does) after shipping the events.
func uninstallReport(c *mgrClient, job string, res *manager.UninstallResult) error {
	c.flushLogs(10 * time.Second)
	var err error
	b := &backoff{min: time.Second, max: 5 * time.Second}
	for i := 0; i < 6; i++ {
		if err = c.post("/api/node/report", manager.Report{Job: job, Uninstall: res}, nil, false); err == nil {
			return nil
		}
		time.Sleep(pause(err, b))
	}
	return err
}

// uninstallStandalone is "hcimig agent --uninstall": the same removal on a
// machine whose agent the manager could not reach. The spool is the one
// given with --log-spool (the console shows the whole command).
func uninstallStandalone(a *agentFlags) {
	if a.vsphere != "" || a.hyperv || a.nutanix != "" || bootImage() {
		fatal("--uninstall removes hcimig from the machine it runs on; it cannot be combined with --vsphere, --hyperv or --nutanix")
	}
	af := &inventory.AgentFiles{OS: runtime.GOOS, Program: selfPath(), Spool: a.log.spoolDir}
	if af.Program == "" {
		fatal("cannot tell which file this program was started from")
	}
	if af.Spool != "" && strings.EqualFold(filepath.Base(filepath.Dir(af.Spool)), "hcimig") {
		af.Dirs = append(af.Dirs, filepath.Dir(af.Spool))
	} else if base, err := os.UserCacheDir(); err == nil && base != "" {
		af.Dirs = append(af.Dirs, filepath.Join(base, "hcimig"))
	}
	if runtime.GOOS == "windows" {
		if d := statedir.Path(); d != "" {
			af.Dirs = append(af.Dirs, d)
		}
	}
	af.Dirs = append(af.Dirs, serviceDirs()...)
	// The node file names the manager (pinned): it is told what was
	// removed and left. Read before the removal takes it away.
	ns, _ := readNodeState(servicePaths().nodeFile)
	u := &uninstaller{files: af, removeProgram: removeRunningProgram, lt: tl(), step: "cleanup.agent", byHand: true, sweep: hcimigFoldersHere()}
	if af.Spool == "" {
		// Without --log-spool: the spools hcimig keeps in its own folders
		// (log-spool-*, named by the agent's identity, which this command
		// does not know). The lab, 2026-12-11: the service's spool stayed in
		// /root/.cache/hcimig and the removal ended "partial" over it.
		u.extraSpools = ownSpools(af.Dirs)
	}
	res := u.run()
	printUninstall(res)
	if ns != nil && strings.Contains(ns.Manager, "#sha256=") {
		reportUninstall(ns, res)
	}
	tl().SyncFiles(3 * time.Second)
	if res.State != "removed" {
		os.Exit(1)
	}
}

func printUninstall(res *manager.UninstallResult) {
	for _, p := range res.Removed {
		fmt.Printf("removed    %s\n", p)
	}
	for _, p := range res.NotFound {
		fmt.Printf("not found  %s\n", p)
	}
	for _, p := range res.Left {
		fmt.Printf("LEFT       %s\n", p)
	}
	switch res.Program {
	case "after-exit":
		fmt.Println("the program file is deleted as soon as this process has exited, or when this machine next starts")
	case "at-restart":
		fmt.Println("the program file is deleted at the next restart of this machine")
	}
	if res.Detail != "" {
		fmt.Println(res.Detail)
	}
	fmt.Println(resultLine(res))
}

// resultLine: the last line of a removal, with what it did in numbers (the
// lines above name each path, and each one left with why).
func resultLine(res *manager.UninstallResult) string {
	s := "result: " + res.State
	if res.State == "refused" {
		return s
	}
	s += fmt.Sprintf(" (%d removed", len(res.Removed))
	if len(res.Left) == 0 {
		return s + ", nothing of hcimig's left)"
	}
	return s + fmt.Sprintf(", %d LEFT: see the LEFT lines for why)", len(res.Left))
}

// serviceRemover is removeService (replaceable in tests).
var serviceRemover = removeService

var errBusy = errors.New("a copy is running; hcimig is removed after it has finished (ask again then)")

// ownSpools lists the log spools (log-spool-*) in those of dirs that are
// hcimig's own folders (named hcimig).
func ownSpools(dirs []string) []string {
	var out []string
	for _, d := range uniqDirs(dirs) {
		if !hcimigName(filepath.Base(d)) {
			continue
		}
		ms, _ := filepath.Glob(filepath.Join(d, "log-spool-*"))
		for _, m := range ms {
			if st, err := os.Lstat(m); err == nil && st.IsDir() {
				out = append(out, m)
			}
		}
	}
	return out
}

// Where an agent and its installer keep spools (the lab, release 141): the
// spool lies under the user cache folder of whoever runs the program
// ($XDG_CACHE_HOME, else ~/.cache), and under the temporary folder ($TMPDIR,
// else /tmp) when there is none. The service on Linux keeps it beside its
// node file in /var/lib/hcimig (a service of an earlier version, which
// systemd starts without a home, wrote to /tmp/hcimig), the install run
// (root in a shell) to /root/.cache/hcimig, an install by sudo maybe to the
// user's own ~/.cache/hcimig. A removal at a cutover took only the
// service's own folders, a removal by hand only its own user's: the others
// stayed.
//
// hcimigFoldersHere lists every such hcimig folder that exists on this
// machine. Only log spools in them are removed (log-spool-*, and in those
// only the files a spool consists of: removeSpool), and the folders only
// when they are empty then: whatever else is in one is left and said.
var hcimigFoldersHere = func() []string {
	var bases []string
	add := func(b string) {
		if b != "" && filepath.IsAbs(b) {
			bases = append(bases, b)
		}
	}
	if b, err := os.UserCacheDir(); err == nil {
		add(b)
	}
	add(os.TempDir())
	if runtime.GOOS == "windows" {
		add(systemCacheBase()) // the service runs as SYSTEM
		add(os.Getenv("LOCALAPPDATA"))
	} else {
		add(os.Getenv("XDG_CACHE_HOME"))
		if h := os.Getenv("HOME"); h != "" {
			add(filepath.Join(h, ".cache"))
		}
		add("/root/.cache")
		add(filepath.Dir(filepath.Dir(servicePaths().nodeFile))) // /var/lib: the service's own
		add("/tmp")
		add("/var/tmp")
		if su := os.Getenv("SUDO_USER"); su != "" && !strings.ContainsAny(su, "/\\") {
			if u, err := user.Lookup(su); err == nil && u.HomeDir != "" {
				add(filepath.Join(u.HomeDir, ".cache"))
			}
		}
	}
	var out []string
	for _, b := range uniqDirs(bases) {
		d := filepath.Join(b, "hcimig")
		if st, err := os.Lstat(d); err == nil && st.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

// installLog is the folder of the log that this install run keeps for itself: ""
// when the service goes on with it. That is so with a folder chosen by
// --log-spool, and on Windows for an install by the system account (a
// deployment tool), whose folder is the service's too.
func installLog(o *logOptions) string {
	dir := tl().SpoolDir()
	if dir == "" || o.spoolDir != "" || runtime.GOOS == "windows" && strings.EqualFold(filepath.Clean(filepath.Dir(filepath.Dir(dir))), filepath.Clean(systemCacheBase())) {
		return ""
	}
	return dir
}

// dropInstallLog takes an install run's own log away once the service it left has
// reached the manager: how the install went is with the manager by then, and the
// service keeps its own. It lies in the folders of whoever ran the install command,
// where a removal by the service (root, or the system account) does not look: it
// stayed on the machine, and the record said that nothing was left (the lab,
// 2026-12-25).
func dropInstallLog(dir string) {
	if dir == "" {
		return
	}
	tl().CloseSpool()
	u, res, quiet := &uninstaller{}, &manager.UninstallResult{}, func(string, string) {}
	u.removeSpool(dir, res, quiet)
	u.removeEmptyDir(filepath.Dir(dir), res, quiet)
}

// Replaceable in tests. peopleFolder: where Windows keeps the profiles of its
// people ("" on other systems). takeExactly: deletes a file, or an empty folder,
// and never what a link leads to.
var (
	peopleFolder = profilesRoot
	takeExactly  = removeExactly
)

// takeInstallLogs takes away the logs that the install runs of versions before
// 2026.12.25.0708 left in people's profiles on Windows (dropInstallLog says why they
// stayed). Everybody can put links into the own profile, and this process may be
// the system account: takeExactly. A log of a reader (readerMark) is its host
// agent's.
func takeInstallLogs(res *manager.UninstallResult, left func(p, why string)) {
	root := peopleFolder()
	if root == "" {
		return
	}
	people, _ := os.ReadDir(root)
	for _, who := range people {
		if !who.IsDir() {
			continue
		}
		dir := filepath.Join(root, who.Name(), "AppData", "Local", "hcimig")
		for _, spool := range ownSpools([]string{dir}) {
			if _, err := os.Lstat(filepath.Join(spool, readerMark)); err == nil {
				continue
			}
			files, _ := os.ReadDir(spool)
			var err error
			for _, f := range files {
				if spoolFile.MatchString(f.Name()) && f.Type().IsRegular() {
					if e := takeExactly(filepath.Join(spool, f.Name())); e != nil && err == nil {
						err = e
					}
				}
			}
			if e := takeExactly(spool); e != nil && err == nil {
				err = e
			}
			if err != nil {
				left(spool, err.Error())
				continue
			}
			res.Removed = append(res.Removed, spool)
		}
		takeExactly(dir) // when nothing else is in it
	}
}

// sweptSpools: the log spools in the hcimig folders of a sweep, except
// those a Hyper-V host service's readers keep (marked; the host agent's
// own removal takes them) and, on a machine where the host service is
// installed too, every other one (its own spool lies there as well).
func sweptSpools(folders []string) []string {
	if runtime.GOOS == "windows" && hostTask.registered() {
		return nil
	}
	marked := map[string]bool{}
	for _, m := range markedReaderSpools(folders) {
		marked[filepath.Clean(m)] = true
	}
	var out []string
	for _, m := range ownSpools(folders) {
		if !marked[filepath.Clean(m)] {
			out = append(out, m)
		}
	}
	return out
}
