//go:build !linux && !windows

package main

import "syscall"

const prioWhat = "nice 10"

func setLowPriority(low bool) error {
	nice := 0
	if low {
		nice = 10
	}
	return syscall.Setpriority(syscall.PRIO_PROCESS, 0, nice)
}
