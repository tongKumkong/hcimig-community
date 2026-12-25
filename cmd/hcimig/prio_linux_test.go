package main

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"hcimig/internal/ownthread"
)

// The agent lowers itself, a final pass raises it back and lowers it again
// afterwards; on Linux every thread of the process follows, the ones the
// runtime makes later too.
func TestPriorityLowAndFinal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("threads are checked on Linux")
	}
	if os.Geteuid() != 0 {
		t.Skip("going back to normal priority needs root, as the agent's service has")
	}
	defer func() { setLowPriority(false); prioOn, prioLow, prioRaised = false, false, 0 }()
	prioLowAtStart()
	if !prioOn {
		t.Fatal("not lowered")
	}
	allNice(t, 10)
	done := make(chan struct{})
	go func() { runtime.LockOSThread(); <-done }() // a thread made after
	defer close(done)
	prioRefresh() // as the agent does every 15 s
	allNice(t, 10)
	// But not a thread that must not wait behind the copy.
	own, end := make(chan int), make(chan struct{})
	ownthread.Go(func() { own <- syscall.Gettid(); <-end })
	id := <-own
	prioRefresh()
	if v, err := syscall.Getpriority(syscall.PRIO_PROCESS, id); err != nil || (v != 20 && syscall.Setpriority(syscall.PRIO_PROCESS, id, 0) == nil) {
		t.Errorf("a thread of its own has nice %d (%v), want 0", 20-v, err)
	}
	close(end)
	for i := 0; keptOut(id); i++ {
		if i > 1000 {
			t.Fatal("the thread is kept out of the others after its work")
		}
		time.Sleep(time.Millisecond)
	}
	if err := syscall.Setpriority(syscall.PRIO_PROCESS, 0, 5); err != nil {
		t.Logf("raising priority is not allowed here (%v): the final pass stays low, with a warning", err)
		return
	}
	syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10)
	back := prioNormal("the final pass")
	allNice(t, 0)
	// A second pass at normal priority: the agent stays up until both are over.
	back2 := prioNormal("this copy")
	back()
	prioRefresh()
	allNice(t, 0)
	back2()
	allNice(t, 10)
}

func keptOut(tid int) bool {
	_, err := os.Stat("/proc/self/task/" + strconv.Itoa(tid))
	out := err == nil
	ownthread.Others(func(o int) { out = out && o != tid })
	return out
}

func allNice(t *testing.T, want int) {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		tid, _ := strconv.Atoi(e.Name())
		b, err := os.ReadFile("/proc/self/task/" + e.Name() + "/stat")
		if err != nil {
			continue
		}
		f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+2:]))
		if n, _ := strconv.Atoi(f[16]); n != want { // field 19, nice
			t.Errorf("thread %d nice %d, want %d", tid, n, want)
		}
		io, _, en := syscall.Syscall(syscall.SYS_IOPRIO_GET, 1, uintptr(tid), 0)
		wantIO := uintptr(0)
		if want == 10 {
			wantIO = 2<<13 | 7
		}
		if en == 0 && io != wantIO && !(want == 0 && io == 4) { // 4: "none" reads back as best effort 4 on some kernels
			t.Errorf("thread %d disk priority %#x, want %#x", tid, io, wantIO)
		}
	}
}
