package source

import (
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"hcimig/internal/transfer"
)

var (
	procGetOverlappedResult       = kernel32.NewProc("GetOverlappedResult")
	procQueryPerformanceCounter   = kernel32.NewProc("QueryPerformanceCounter")
	procQueryPerformanceFrequency = kernel32.NewProc("QueryPerformanceFrequency")
	procGetCurrentThread          = kernel32.NewProc("GetCurrentThread")
	procSetThreadPriority         = kernel32.NewProc("SetThreadPriority")
)

// probeFile is a disk opened for small reads that are timed, one after the
// other. Windows writes into it after the call that began a read has returned:
// it is only used by its address, and never copied.
type probeFile struct {
	h         syscall.Handle
	ov        syscall.Overlapped
	n         uint32
	buf       []byte
	pending   bool
	ticks     int64
	perSecond int64
}

func newProbeFile(path string) (*probeFile, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	p := &probeFile{buf: transfer.AlignedBuf(transfer.ProbeBytes)}
	if r, _, err := procQueryPerformanceFrequency.Call(uintptr(unsafe.Pointer(&p.perSecond))); r == 0 || p.perSecond <= 0 {
		return nil, err
	}
	if p.h, err = syscall.CreateFile(name, syscall.GENERIC_READ, shareAll, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_OVERLAPPED, 0); err != nil {
		return nil, err
	}
	readAtNormalPriority(p.h)
	return p, nil
}

func (p *probeFile) close() { syscall.CloseHandle(p.h) }

// read reads at off, once, and says how long the disk took (timeRead).
//
// The calling thread gets the CPU priority of the machine's own programs, whose
// wait it stands for, while the rest of the agent stays below them: the highest
// one in a program of the class "below normal" is 8, which is what a thread of
// any normal program has ("Scheduling Priorities" in Windows' documentation).
// It is a thread of the pace's own and ends with it (ownthread.Go).
func (p *probeFile) read(off int64) (time.Duration, error) {
	const statusPending, threadPriorityHighest, wait = 0x103, 2, 1
	this, _, _ := procGetCurrentThread.Call()
	procSetThreadPriority.Call(this, threadPriorityHighest)
	return timeRead(p.clock, func() error {
		p.ov = syscall.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
		err := syscall.ReadFile(p.h, p.buf, &p.n, &p.ov) // Windows 7 wants the place for the count here too
		if p.pending = err == syscall.ERROR_IO_PENDING; p.pending {
			return nil
		}
		return err
	}, func() bool {
		return !p.pending || atomic.LoadUintptr(&p.ov.Internal) != statusPending // HasOverlappedIoCompleted
	}, func() error {
		// Without an event the handle itself says that the read is finished:
		// there is never a second one on it.
		if r, _, err := procGetOverlappedResult.Call(uintptr(p.h), uintptr(unsafe.Pointer(&p.ov)), uintptr(unsafe.Pointer(&p.n)), wait); r == 0 {
			return err
		}
		return nil
	})
}

func (p *probeFile) clock() time.Duration {
	procQueryPerformanceCounter.Call(uintptr(unsafe.Pointer(&p.ticks)))
	return ticksTime(p.ticks, p.perSecond)
}
