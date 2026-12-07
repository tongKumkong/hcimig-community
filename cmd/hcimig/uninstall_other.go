//go:build !windows

package main

import (
	"errors"
	"os/exec"
	"syscall"
)

// dropRemoveTask is only used on Windows.
func dropRemoveTask() {}

// windowsSelfDelete is only used on Windows.
func windowsSelfDelete(string) (string, error) {
	return "left", errors.New("not Windows")
}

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

func serviceLock() bool { return true }

func serviceLockNamed(string) bool { return true }

// serviceLockHeld is only asked on Windows.
func serviceLockHeld(string) bool { return false }
