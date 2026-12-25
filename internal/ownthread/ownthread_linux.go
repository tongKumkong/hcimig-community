package ownthread

import (
	"os"
	"runtime"
	"strconv"
	"sync"
	"syscall"
)

var (
	mu  sync.Mutex
	own = map[int]bool{} // threads that Go started
	// What the program was started with, before anybody lowered it.
	nice   = niceNow()
	ioprio = ioprioNow()
)

func niceNow() int {
	v, err := syscall.Getpriority(syscall.PRIO_PROCESS, 0)
	if err != nil {
		return 0
	}
	return 20 - v // the system call's own way of putting it
}

func ioprioNow() uintptr {
	v, _, e := syscall.Syscall(syscall.SYS_IOPRIO_GET, 1, 0, 0)
	if e != 0 || v>>13 == 0 {
		return 0 // no class of its own: it follows nice
	}
	return v
}

// Go runs f on a thread of its own, at the priority that the program was
// started with, until f returns. The thread ends with it; the program's first
// one cannot, and Go has it stand still from then on.
func Go(f func()) {
	more(1)
	go func() {
		defer more(-1)
		// Never unlocked: the thread then ends with this goroutine and its
		// priority does not come back into the pool.
		runtime.LockOSThread()
		tid := syscall.Gettid()
		mu.Lock()
		own[tid] = true
		// A new thread has the priority of the one that made it. Where the
		// program may not raise itself it stays as low as the others.
		syscall.Setpriority(syscall.PRIO_PROCESS, tid, nice)
		syscall.Syscall(syscall.SYS_IOPRIO_SET, 1, uintptr(tid), ioprio)
		mu.Unlock()
		defer func() {
			mu.Lock()
			delete(own, tid)
			mu.Unlock()
		}()
		f()
	}()
}

// Others calls f for every thread of this program but those that Go started.
// None is started meanwhile, so none is taken for one of the others.
func Others(f func(tid int)) error {
	mu.Lock()
	defer mu.Unlock()
	ents, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return err
	}
	for _, e := range ents {
		if tid, err := strconv.Atoi(e.Name()); err == nil && !own[tid] {
			f(tid)
		}
	}
	return nil
}
