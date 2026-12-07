//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"unsafe"
)

const (
	detachedProcess          = 0x00000008
	createNewProcessGroup    = 0x00000200
	movefileDelayUntilReboot = 0x00000004
)

var procMoveFileExW = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

// startRemoveTask registers the one-time removal task for program p and
// starts it (see removeTaskName). Needs Administrator, which the installed
// agent has.
func startRemoveTask(p string) error {
	root := os.Getenv("SystemRoot")
	script := windowsRemoveScriptPath(root)
	if err := os.WriteFile(script, append([]byte{0xef, 0xbb, 0xbf}, windowsRemoveScript(p)...), 0o600); err != nil {
		return err
	}
	x := script + ".task.xml"
	if err := os.WriteFile(x, utf16File(windowsRemoveTaskXML(root)), 0o600); err != nil {
		os.Remove(script)
		return err
	}
	defer os.Remove(x)
	if out, err := exec.Command("schtasks", "/Create", "/TN", removeTaskName, "/XML", x, "/F").CombinedOutput(); err != nil {
		os.Remove(script)
		return fmt.Errorf("schtasks /Create: %v: %s", err, strings.TrimSpace(string(out)))
	}
	// Not started now: it still runs at the next start of Windows.
	exec.Command("schtasks", "/Run", "/TN", removeTaskName).Run()
	return nil
}

// dropRemoveTask takes away a removal task an earlier removal left, so
// that it cannot delete the program of the install that follows.
func dropRemoveTask() {
	if exec.Command("schtasks", "/Query", "/TN", removeTaskName).Run() == nil {
		exec.Command("schtasks", "/Delete", "/TN", removeTaskName, "/F").Run()
	}
	os.Remove(windowsRemoveScriptPath(os.Getenv("SystemRoot")))
}

// windowsSelfDelete hands the deletion of the running program to a one-time
// task that runs now and at every start of Windows until the file is gone
// ("after-exit"). Where the task cannot be made (no Administrator: a
// program run by hand), a detached helper waits for this process to exit;
// when that cannot be started either, the file is marked for deletion at
// the next restart ("at-restart", MoveFileEx).
func windowsSelfDelete(p string) (string, error) {
	if err := startRemoveTask(p); err == nil {
		return "after-exit", nil
	}
	exe, args := windowsDeleteHelper(os.Getpid(), p, os.Getenv("SystemRoot"))
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	herr := cmd.Start()
	if herr == nil {
		cmd.Process.Release()
		return "after-exit", nil
	}
	name, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return "left", err
	}
	if r, _, e := procMoveFileExW.Call(uintptr(unsafe.Pointer(name)), 0, movefileDelayUntilReboot); r == 0 {
		return "left", fmt.Errorf("could not start the helper that deletes it (%v) nor mark it for deletion at restart (%v); delete it after this window has closed", herr, e)
	}
	// Its own folder after it, in the same list: Windows deletes a folder
	// at restart only when it is empty by then.
	if dir := windowsDir(p); hcimigName(windowsBase(dir)) {
		if dn, derr := syscall.UTF16PtrFromString(dir); derr == nil {
			procMoveFileExW.Call(uintptr(unsafe.Pointer(dn)), 0, movefileDelayUntilReboot)
		}
	}
	return "at-restart", nil
}

// startDetached starts a program that goes on after this one has exited
// (and after the agent's service is removed).
func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: detachedProcess | createNewProcessGroup}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// otherRuns: a process other than this one runs a program file of this
// name (the name without its folder, as Windows lists it). The installer
// uses it to see whether the startup task really started the agent: the
// task's own state is shown in the system's language, a process is not.
func otherRuns(name string) bool {
	snap, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(snap)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	self := uint32(os.Getpid())
	for err = syscall.Process32First(snap, &e); err == nil; err = syscall.Process32Next(snap, &e) {
		if e.ProcessID != self && strings.EqualFold(syscall.UTF16ToString(e.ExeFile[:]), name) {
			return true
		}
	}
	return false
}

var procCreateMutexW = syscall.NewLazyDLL("kernel32.dll").NewProc("CreateMutexW")

// serviceLock: this process is the one agent the startup task runs on this
// machine (false: another one holds the lock and this one must end). A
// named lock of Windows, gone with the process that holds it. The task
// allows one instance at a time by itself; this holds also where the
// Task Scheduler has lost count (a task made anew while its agent ran).
func serviceLock() bool { return serviceLockNamed(agentTask.lock) }

// serviceLockNamed is serviceLock for the lock called name (the agent's,
// or the Hyper-V host agent's: hosttask.go).
func serviceLockNamed(name string) bool {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return true
	}
	h, _, e := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(n)))
	return serviceLockFree(h, e) // the handle stays open for the life of the process
}

// serviceLockHeld: another process holds the lock called name now (the
// service it guards runs). Asked without keeping the lock: a removal by
// hand waits with it for the service to end.
func serviceLockHeld(name string) bool {
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	h, _, e := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(n)))
	held := !serviceLockFree(h, e)
	if h != 0 {
		syscall.CloseHandle(syscall.Handle(h))
	}
	return held
}

// serviceLockFree: what CreateMutexW's answer means. The lock exists and
// this account may not open it (ERROR_ACCESS_DENIED): it is held, by the
// agent the startup task runs as the system account. Seen on the lab,
// 2026-12-05: an administrator started a second agent by hand with the
// task's own arguments, the answer was "access denied", that was taken for
// "cannot tell", and two agents ran on one source.
func serviceLockFree(h uintptr, e error) bool {
	if h == 0 {
		if e == syscall.ERROR_ACCESS_DENIED {
			return false
		}
		return true // cannot tell: do not keep the agent from running
	}
	return e != syscall.ERROR_ALREADY_EXISTS
}
