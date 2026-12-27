//go:build !windows

package receiver

import (
	"os/exec"
	"syscall"
)

// ownGroup: what cmd starts can be ended together with it (endGroup).
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// endGroup ends cmd and all that it started. They are asked to end, or, at once, just ended.
func endGroup(cmd *exec.Cmd, atOnce bool) error {
	s := syscall.SIGTERM
	if atOnce {
		s = syscall.SIGKILL
	}
	return syscall.Kill(-cmd.Process.Pid, s)
}
