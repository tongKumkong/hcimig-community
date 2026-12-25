//go:build windows

package vhdx

import (
	"io"
	"os"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	fileFlagNoBuffering = 0x20000000
	// directReads: reads of one file at once. More than most storage pays
	// for; how many the copy asks for is its own matter.
	directReads = 16
)

func openHandle(path string, flags uint32) (syscall.Handle, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil, syscall.OPEN_EXISTING, syscall.FILE_ATTRIBUTE_NORMAL|flags, 0)
	if err != nil {
		return h, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return h, nil
}

// OpenShared opens a file read-only and lets every other process keep
// reading, writing and even deleting it (FILE_SHARE_READ | FILE_SHARE_WRITE
// | FILE_SHARE_DELETE), so a file that a running VM or Hyper-V holds open
// can still be read. os.Open would ask for read/write sharing only.
//
// Its data is read past the file cache, several reads at once (direct.go).
func OpenShared(path string) (File, error) {
	h, err := openHandle(path, 0)
	if err != nil {
		return nil, err
	}
	f := osFile{os.NewFile(uintptr(h), path)}
	// All handles now: a file in the middle of a chain can be merged away and
	// deleted while the copy reads, and only what is open can be read on.
	w := &winHandles{free: make(chan syscall.Handle, directReads)}
	for i := 0; i <= directReads; i++ {
		h, err := openHandle(path, fileFlagNoBuffering)
		if err != nil {
			w.close()
			return f, nil // through the cache, then
		}
		if i == directReads {
			w.small = h
			break
		}
		w.free <- h
	}
	return &directFile{File: f, h: w}, nil
}

// winHandles are the handles of one file past the cache.
type winHandles struct {
	mu     sync.Mutex
	closed bool
	free   chan syscall.Handle
	small  syscall.Handle // the probe's
}

func readHandle(h syscall.Handle, p []byte, off int64) (int, error) {
	var n uint32
	o := syscall.Overlapped{Offset: uint32(off), OffsetHigh: uint32(off >> 32)}
	err := syscall.ReadFile(h, p, &n, &o)
	if err == syscall.ERROR_HANDLE_EOF {
		err = io.EOF
	}
	return int(n), err
}

func (w *winHandles) read(p []byte, off int64) (int, error) {
	h, ok := <-w.free
	if !ok {
		return 0, os.ErrClosed
	}
	n, err := readHandle(h, p, off)
	w.mu.Lock()
	if w.closed {
		syscall.CloseHandle(h)
	} else {
		w.free <- h
	}
	w.mu.Unlock()
	return n, err
}

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procCounter      = kernel32.NewProc("QueryPerformanceCounter")
	procCounterSpeed = kernel32.NewProc("QueryPerformanceFrequency") // ticks a second
)

func askCounter(p *syscall.LazyProc) (v int64) {
	p.Call(uintptr(unsafe.Pointer(&v)))
	return v
}

// probe asks Windows' performance counter for the time. Go's clock goes on with
// the clock interrupt there, every 15.6 ms on Server 2019 and later: a small
// read would take nothing, or that long.
func (w *winHandles) probe(p []byte, off int64) (time.Duration, error) {
	speed := askCounter(procCounterSpeed)
	if speed <= 0 {
		return 0, errNoProbe
	}
	t0 := askCounter(procCounter)
	_, err := readHandle(w.small, p, off)
	return time.Duration(float64(askCounter(procCounter)-t0) / float64(speed) * float64(time.Second)), err
}

// close closes what nobody reads with now; a read that is under way closes its
// handle itself.
func (w *winHandles) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	if w.small != 0 {
		syscall.CloseHandle(w.small)
	}
	for {
		select {
		case h := <-w.free:
			syscall.CloseHandle(h)
			continue
		default:
		}
		break
	}
	close(w.free)
}
