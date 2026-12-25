//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// dropRemoveTask is only used on Windows.
func dropRemoveTask() {}

// windowsSelfDelete is only used on Windows.
func windowsSelfDelete(string) (string, error) {
	return "left", errors.New("not Windows")
}

// profilesRoot, realFolder and removeExactly are only used on Windows
// (takeInstallLogs).
func profilesRoot() string { return "" }

func realFolder(p string) string { return p }

func removeExactly(p string) error { return os.Remove(p) }

// startDetached starts a program in a session of its own, so that it goes
// on after this one has exited.
func startDetached(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

// otherRuns is only asked on Windows.
func otherRuns(string) bool { return false }

// serviceLock and serviceLockNamed: one service per machine is kept by
// systemd or the restart loop elsewhere.
func serviceLock() (bool, error) { return true, nil }

func serviceLockNamed(winTask) (bool, error) { return true, nil }

// serviceLockHeld is only asked on Windows.
func serviceLockHeld(winTask) bool { return false }
