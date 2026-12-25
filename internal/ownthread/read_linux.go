package ownthread

import (
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// The two calls that tell Go's scheduler that a thread is in the kernel and
// back again, as package syscall makes them around every system call. The
// runtime keeps them open to other packages (go.dev/issue/67401).

//go:linkname entersyscall runtime.entersyscall
func entersyscall()

//go:linkname exitsyscall runtime.exitsyscall
func exitsyscall()

// ReadAt reads into p at off, once, and says how long the kernel took.
//
// A caller that looks at the clock before and after a read measures something
// else as well: when the kernel is done, the goroutine first waits until one
// of the program's CPUs is free for it. With a copy's workers on all of them
// that was 3.5 ms in the middle and 10 ms in one read of ten (two CPUs, eight
// workers), as long as a busy disk takes. So the clock is read before that
// wait begins.
func ReadAt(f *os.File, p []byte, off int64) (n int, took time.Duration, err error) {
	c := &timedRead{fd: f.Fd(), off: uint64(off)}
	c.iov.Base = &p[0]
	c.iov.SetLen(len(p))
	c.do()
	runtime.KeepAlive(f)
	if c.errno != 0 {
		return 0, 0, c.errno
	}
	return int(c.n), time.Duration(c.to.Nano() - c.from.Nano()), nil
}

type timedRead struct {
	fd       uintptr
	off      uint64
	iov      syscall.Iovec
	from, to syscall.Timespec
	n        uintptr
	errno    syscall.Errno
}

// do may not grow its stack or be interrupted between the two calls: raw
// system calls only. preadv takes the place in two halves on every machine.
//
//go:nosplit
//go:norace
func (c *timedRead) do() {
	const monotonic = 1
	entersyscall()
	syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, monotonic, uintptr(unsafe.Pointer(&c.from)), 0)
	c.n, _, c.errno = syscall.RawSyscall6(syscall.SYS_PREADV, c.fd, uintptr(unsafe.Pointer(&c.iov)), 1, uintptr(c.off), uintptr(c.off>>32), 0)
	syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, monotonic, uintptr(unsafe.Pointer(&c.to)), 0)
	exitsyscall()
}
