//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"hcimig/internal/statedir"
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
	script, x, err := writeRemoveFiles(p, root)
	if err != nil {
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
// that it cannot delete the program of the install that follows, with its
// script (and one an earlier build left in %SystemRoot%\Temp).
func dropRemoveTask() {
	if exec.Command("schtasks", "/Query", "/TN", removeTaskName).Run() == nil {
		exec.Command("schtasks", "/Delete", "/TN", removeTaskName, "/F").Run()
	}
	if f := removeScriptPath(); f != "" {
		os.Remove(f)
	}
	os.Remove(legacyRemoveScriptPath(os.Getenv("SystemRoot")))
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
	exe, args := windowsDeleteHelper(os.Getpid(), p, os.Getenv("SystemRoot"), statedir.Path())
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
	// The state folder too: it held this process's single-instance lock.
	for _, dir := range []string{windowsDir(p), statedir.Path()} {
		if hcimigName(windowsBase(dir)) {
			if dn, derr := syscall.UTF16PtrFromString(dir); derr == nil {
				procMoveFileExW.Call(uintptr(unsafe.Pointer(dn)), 0, movefileDelayUntilReboot)
			}
		}
	}
	return "at-restart", nil
}

var (
	procFinalPathName = syscall.NewLazyDLL("kernel32.dll").NewProc("GetFinalPathNameByHandleW")
	procSetFileInfo   = syscall.NewLazyDLL("kernel32.dll").NewProc("SetFileInformationByHandle")
)

const (
	flagFolderToo  = 0x02000000 // FILE_FLAG_BACKUP_SEMANTICS
	flagLinkItself = 0x00200000 // FILE_FLAG_OPEN_REPARSE_POINT
	readAttributes = 0x80       // FILE_READ_ATTRIBUTES
)

// pathOf is where the opened file or folder really lies, with a drive letter; ""
// when Windows does not say.
func pathOf(h syscall.Handle) string {
	buf := make([]uint16, 1<<15)
	n, _, _ := procFinalPathName.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0)
	if n == 0 || int(n) >= len(buf) {
		return ""
	}
	return strings.TrimPrefix(syscall.UTF16ToString(buf[:n]), `\\?\`)
}

// profilesRoot is the folder with the profiles of this Windows' people, where it
// really lies (an administrator may have moved it, with a link at C:\Users). It is
// the folder of "Public", which every account is told, the system account too.
func profilesRoot() string {
	public := os.Getenv("PUBLIC")
	if public == "" {
		return ""
	}
	return realFolder(filepath.Dir(public))
}

// realFolder is where folder p really lies, by its long name; "" when it cannot be
// opened.
func realFolder(p string) string {
	n, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return ""
	}
	h, err := syscall.CreateFile(n, readAttributes, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, flagFolderToo, 0)
	if err != nil {
		return ""
	}
	defer syscall.CloseHandle(h)
	return pathOf(h)
}

// removeExactly deletes the file or the empty folder p, when that is what lies at
// this path. It is opened first, a link as the link; then its real path is looked
// at, and it is deleted through the same handle: a link that somebody puts there
// in between, or on the way there, leads nowhere.
func removeExactly(p string) error {
	n, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return err
	}
	h, err := syscall.CreateFile(n, accessDelete|readAttributes, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, flagFolderToo|flagLinkItself, 0)
	if err != nil {
		return err
	}
	defer syscall.CloseHandle(h)
	var fi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &fi); err != nil {
		return err
	}
	if at := pathOf(h); fi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 || !strings.EqualFold(at, p) {
		return errors.New("a link leads there; not touched")
	}
	yes := byte(1) // FILE_DISPOSITION_INFO.DeleteFile
	if r, _, e := procSetFileInfo.Call(uintptr(h), 4, uintptr(unsafe.Pointer(&yes)), 1); r == 0 {
		return e
	}
	return nil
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

var procOpenMutexW = syscall.NewLazyDLL("kernel32.dll").NewProc("OpenMutexW")
var procGetSecurityInfo = syscall.NewLazyDLL("advapi32.dll").NewProc("GetSecurityInfo")

const (
	errSharingViolation = syscall.Errno(32) // ERROR_SHARING_VIOLATION
	accessDelete        = 0x00010000
	flagDeleteOnClose   = 0x04000000 // FILE_FLAG_DELETE_ON_CLOSE
	accessReadControl   = 0x00020000
	seKernelObject      = 6 // SE_OBJECT_TYPE
	ownerSecurityInfo   = 0x00000001
)

// lockHandles are the lock files this process holds: open until it ends.
var lockHandles []syscall.Handle

// serviceLock: this process is the one agent the startup task runs on this
// machine (false: another one holds the lock and this one must end). The
// task allows one instance at a time by itself; this holds also where the
// Task Scheduler has lost count (a task made anew while its agent ran).
func serviceLock() (bool, error) { return serviceLockNamed(agentTask) }

// serviceLockNamed is serviceLock for the service of task t (the agent's,
// or the Hyper-V host agent's: hosttask.go). The lock is t's file in the
// state folder, opened shared with nobody and deleted by Windows when the
// process that holds it ends; only SYSTEM and Administrators can make it.
// An error: the state folder could not be made safe.
func serviceLockNamed(t winTask) (bool, error) {
	return takeServiceLock(t, func(p string) (bool, error) {
		h, err := openLockFile(p, true)
		if err != nil {
			if lockFileHeld(err) {
				return false, nil
			}
			// Cannot tell: the service is not kept from running.
			logf("the single-instance lock of this %s (%s) could not be made (%v): it runs without it", t.what, p, err)
			return true, nil
		}
		if err := statedir.Own(p); err != nil {
			logf("the single-instance lock of this %s (%s) could not be given the owner Administrators: %v", t.what, p, err)
		}
		if earlierBuildRuns(t.mutex, true) {
			syscall.CloseHandle(h)
			return false, nil
		}
		lockHandles = append(lockHandles, h)
		return true, nil
	})
}

// serviceLockHeld: another process holds the lock of task t now (the
// service it guards runs). Asked without keeping the lock: a removal by
// hand waits with it for the service to end.
func serviceLockHeld(t winTask) bool {
	held, err := takeServiceLock(t, func(p string) (bool, error) {
		h, err := openLockFile(p, false)
		if err == nil {
			syscall.CloseHandle(h)
			return false, nil
		}
		return lockFileHeld(err), nil
	})
	if err == nil && held {
		return true
	}
	return earlierBuildRuns(t.mutex, false)
}

// openLockFile opens lock file p: to hold it (made when it is not there,
// shared with nobody, deleted when this process ends), or to look whether
// someone holds it (it must be there; shared with everyone).
func openLockFile(p string, hold bool) (syscall.Handle, error) {
	n, err := syscall.UTF16PtrFromString(p)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	if hold {
		return syscall.CreateFile(n, syscall.GENERIC_READ|syscall.GENERIC_WRITE|accessDelete, 0, nil,
			syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL|flagDeleteOnClose, 0)
	}
	return syscall.CreateFile(n, syscall.GENERIC_READ, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil,
		syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL, 0)
}

// lockFileHeld: what an error opening a lock file means. Shared with
// nobody: another process holds it. Access denied: the process that held
// it is ending and Windows is deleting the file (no other account can
// have made it: the state folder was made safe first).
func lockFileHeld(err error) bool {
	return err == errSharingViolation || err == syscall.ERROR_ACCESS_DENIED
}

// earlierBuildRuns: a service of a build before 2026-12-14, which held the
// named lock name of Windows instead of the lock file, runs now. The lock
// counts only when SYSTEM or Administrators own it: any account may create
// a named object, and one another account made is not hcimig's. The
// service itself (asService) reads every lock SYSTEM made; an
// administrator who may not even read it (an earlier build's lock lets
// Administrators read it, so this is not expected) counts it only while
// another hcimig program runs on this machine.
func earlierBuildRuns(name string, asService bool) bool {
	if name == "" {
		return false
	}
	n, err := syscall.UTF16PtrFromString(name)
	if err != nil {
		return false
	}
	// HANDLE OpenMutexW(DWORD dwDesiredAccess, BOOL bInheritHandle, LPCWSTR lpName); NULL on failure (GetLastError).
	h, _, e := procOpenMutexW.Call(accessReadControl, 0, uintptr(unsafe.Pointer(n)))
	if h == 0 {
		return !asService && e == syscall.ERROR_ACCESS_DENIED && otherRuns(filepath.Base(servicePaths().program))
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	var owner *syscall.SID
	var sd uintptr
	// DWORD GetSecurityInfo(HANDLE, SE_OBJECT_TYPE, SECURITY_INFORMATION, PSID *ppsidOwner, PSID *ppsidGroup,
	// PACL *ppDacl, PACL *ppSacl, PSECURITY_DESCRIPTOR *ppSecurityDescriptor): returns the error code itself.
	if r, _, _ := procGetSecurityInfo.Call(h, seKernelObject, ownerSecurityInfo, uintptr(unsafe.Pointer(&owner)), 0, 0, 0, uintptr(unsafe.Pointer(&sd))); r != 0 {
		return false
	}
	defer syscall.LocalFree(syscall.Handle(sd))
	if owner == nil {
		return false
	}
	s, err := owner.String()
	return err == nil && (s == "S-1-5-18" || s == "S-1-5-32-544")
}
