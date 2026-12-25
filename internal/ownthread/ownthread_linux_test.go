package ownthread

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A thread that Go started keeps the priority that the program was started
// with while everything else is lowered, until its work is done.
func TestKeepsItsPriority(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("raising a thread needs root, as the agent's service has")
	}
	of := func(tid int) int {
		v, err := syscall.Getpriority(syscall.PRIO_PROCESS, tid)
		if err != nil {
			t.Fatal(err)
		}
		return 20 - v
	}
	was := nice // the program's; this thread may still be low from the run before (-count)
	defer Others(func(tid int) { syscall.Setpriority(syscall.PRIO_PROCESS, tid, was) })
	lower := func() {
		if err := Others(func(tid int) { syscall.Setpriority(syscall.PRIO_PROCESS, tid, 10) }); err != nil {
			t.Fatal(err)
		}
	}
	lower() // before it is started
	tid, end, ended := make(chan int), make(chan struct{}), make(chan struct{})
	Go(func() {
		tid <- syscall.Gettid()
		<-end
		close(ended)
	})
	id := <-tid
	lower() // and after
	if n := of(id); n != was {
		if err := syscall.Setpriority(syscall.PRIO_PROCESS, id, was); err != nil {
			close(end)
			t.Skipf("raising a thread is not allowed here (%v): it stays as low as the others", err)
		}
		t.Errorf("its thread has nice %d, want %d", n, was)
	}
	seen := 0
	if err := Others(func(o int) {
		if o == id {
			t.Errorf("thread %d is taken for one of the others", o)
		}
		if n := of(o); n != 10 {
			t.Errorf("thread %d has nice %d, want 10", o, n)
		}
		seen++
	}); err != nil || seen == 0 {
		t.Errorf("%d other threads (%v)", seen, err)
	}
	close(end)
	<-ended
	for i := 0; ; i++ {
		mu.Lock()
		n := len(own)
		mu.Unlock()
		if n == 0 {
			break
		}
		if i > 1000 {
			t.Fatal("the thread is still listed after its work")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestReadAt(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	want := bytes.Repeat([]byte("0123456789abcdef"), 1024)
	copy(want[8192:], "here")
	if err := os.WriteFile(p, want, 0600); err != nil {
		t.Fatal(err)
	}
	// Beyond 4 GiB as well: the place is given in two halves.
	const far = 5<<30 + 4096
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("far"), far); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		off  int64
		want string
	}{{8192, "here"}, {far, "far"}} {
		b := make([]byte, len(c.want))
		n, took, err := ReadAt(f, b, c.off)
		if n != len(b) || err != nil || string(b) != c.want || took <= 0 || took > time.Minute {
			t.Errorf("at %d: %d bytes %q in %v (%v), want %q", c.off, n, b, took, err, c.want)
		}
	}
	if n, _, err := ReadAt(f, make([]byte, 10), 6<<30); n != 0 || err != nil {
		t.Errorf("after the end: %d bytes, %v", n, err)
	}
	r, w, _ := os.Pipe()
	defer r.Close()
	defer w.Close()
	if _, _, err := ReadAt(r, make([]byte, 10), 0); err != syscall.ESPIPE {
		t.Errorf("from a pipe: %v, want %v", err, syscall.ESPIPE)
	}
}
