package main

import (
	"syscall"
	"time"
)

// setSystemClock steps the system clock (not the hardware clock).
func setSystemClock(t time.Time) error {
	tv := syscall.NsecToTimeval(t.UnixNano())
	return syscall.Settimeofday(&tv)
}
