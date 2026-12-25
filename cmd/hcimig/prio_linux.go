package main

import (
	"fmt"
	"syscall"

	"hcimig/internal/ownthread"
)

const prioWhat = "nice 10, lowest best-effort disk priority"

// setLowPriority sets every thread of this process: on Linux nice and the
// disk priority belong to a thread, and a new thread takes them from the
// one that makes it, so once all are set the runtime's later threads follow.
// Twice, for a thread made while the first round ran. Threads that keep their
// own priority (ownthread) are left out.
func setLowPriority(low bool) error {
	nice, io := 0, 0 // io 0: the class that follows nice
	if low {
		nice, io = 10, 2<<13|7 // best effort, level 7
	}
	var first error
	for round := 0; round < 2; round++ {
		err := ownthread.Others(func(tid int) {
			// ESRCH: the thread ended since the list was read.
			if err := syscall.Setpriority(syscall.PRIO_PROCESS, tid, nice); err != nil && err != syscall.ESRCH && first == nil {
				first = fmt.Errorf("nice %d: %v", nice, err)
			}
			if _, _, en := syscall.Syscall(syscall.SYS_IOPRIO_SET, 1, uintptr(tid), uintptr(io)); en != 0 && en != syscall.ESRCH && first == nil {
				first = fmt.Errorf("disk priority: %v", en)
			}
		})
		if err != nil {
			return err
		}
	}
	return first
}
