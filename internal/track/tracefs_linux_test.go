package track

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// The reader gets what comes while it waits, and ends when the trace is closed.
func TestTracePipeWaits(t *testing.T) {
	var fd [2]int
	if err := syscall.Pipe2(fd[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(fd[1])
	f := os.NewFile(uintptr(fd[0]), "trace")
	if err := syscall.SetNonblock(fd[0], true); err != nil {
		t.Fatal(err)
	}
	got := make(chan string)
	go func() {
		b := make([]byte, 100)
		for {
			n, err := tracePipe{f}.Read(b)
			if err != nil {
				got <- "end"
				return
			}
			got <- string(b[:n])
		}
	}()
	next := func(want string) {
		t.Helper()
		select {
		case s := <-got:
			if s != want {
				t.Fatalf("read %q, want %q", s, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("nothing came, want %q", want)
		}
	}
	for _, s := range []string{"one", "two"} {
		time.Sleep(20 * time.Millisecond)
		syscall.Write(fd[1], []byte(s))
		next(s)
	}
	f.Close()
	next("end")
}

func TestTheBufferAtTheStart(t *testing.T) {
	const gb = 1 << 20 // in KiB
	for _, c := range []struct{ cpus, total, free, want int }{
		{2, 4 * gb, 2 * gb, 8 << 10},
		{16, 64 * gb, 32 * gb, 8 << 10},
		{64, 256 * gb, 128 * gb, 8 << 10},
		{64, 64 * gb, 32 * gb, 4 << 10},
		{64, 256 * gb, 4 * gb, 2 << 10}, // hardly anything free
		{128, 16 * gb, 1 * gb, 1 << 10},
		{16, 0, 0, 4 << 10}, // the memory is not known
	} {
		if kb := startKB(c.cpus, c.total, c.free); kb != c.want {
			t.Errorf("%d CPUs, %d GiB, %d free: %d KiB, want %d", c.cpus, c.total/gb, c.free/gb, kb, c.want)
		}
	}
}

// A larger buffer after a loss, but the machine's memory is its programs'.
func TestTheBufferGrowsWithinLimits(t *testing.T) {
	const mb = 1 << 10 // in KiB
	for _, c := range []struct {
		name              string
		cpus, kb          int
		total, free, want int // KiB; want 0: it stays as it is
		old               bool
		low               int // of a 32-bit kernel, half of it free
	}{
		{"four times as large", 16, 4 * mb, 256 << 20, 128 << 20, 16 * mb, false, 0},
		{"32 MiB for each CPU at the most", 8, 8 * mb, 256 << 20, 128 << 20, 32 * mb, false, 0},
		{"as large as it gets", 8, 32 * mb, 256 << 20, 128 << 20, 0, false, 0},
		{"a sixty-fourth of the memory", 2, 8 * mb, 2 << 20, 1 << 20, 16 * mb, false, 0},
		{"less than twice as large is not worth it", 2, 8 * mb, 3 << 19, 1 << 20, 0, false, 0},
		{"an eighth of what is free", 4, 8 * mb, 16 << 20, 400 * mb, 8*mb + 12800, false, 0},
		{"hardly anything free", 4, 8 * mb, 16 << 20, 100 * mb, 0, false, 0},
		{"a kernel that says only what is free", 4, 8 * mb, 16 << 20, 4 << 20, 32 * mb, true, 0},
		{"32 bit: a sixty-fourth of the low part", 1, 4 * mb, 16 << 20, 12 << 20, 12800, false, 800 * mb},
		{"32 bit: no room for more", 4, 8 * mb, 16 << 20, 12 << 20, 0, false, 800 * mb},
	} {
		dir := t.TempDir()
		k := &tracefsInstance{dir: dir, proc: dir, kb: c.kb}
		for i := 0; i < c.cpus; i++ {
			d := filepath.Join(dir, "per_cpu", fmt.Sprintf("cpu%d", i))
			if err := os.MkdirAll(d, 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(d, "stats"), []byte("entries: 0\noverrun: 0\ncommit overrun: 0\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		mem := fmt.Sprintf("MemTotal: %d kB\nMemFree: 1 kB\nMemAvailable: %d kB\n", c.total, c.free)
		if c.old {
			mem = fmt.Sprintf("MemTotal: %d kB\nMemFree: %d kB\n", c.total, c.free)
		}
		if c.low > 0 {
			mem += fmt.Sprintf("HighTotal: %d kB\nLowTotal: %d kB\nLowFree: %d kB\n", c.total-c.low, c.low, c.low/2)
		}
		size := filepath.Join(dir, "buffer_size_kb")
		for f, v := range map[string]string{filepath.Join(dir, "meminfo"): mem, size: "as it was"} {
			if err := os.WriteFile(f, []byte(v), 0644); err != nil {
				t.Fatal(err)
			}
		}
		kb, tried := k.grow()
		wrote, now := "as it was", c.kb
		if c.want > 0 {
			wrote, now = fmt.Sprint(c.want), c.want
		}
		if kb != c.want || tried != (c.want > 0) || readTrim(size) != wrote || k.kb != now {
			t.Errorf("%s: %d KiB (asked the kernel: %v, wrote %q), want %d", c.name, kb, tried, readTrim(size), c.want)
		}
		// No memory for it, as the kernel says when the file is written.
		if c.want > 0 {
			os.Remove(size)
			os.Mkdir(size, 0755)
			k.kb = c.kb
			if kb, tried := k.grow(); kb != 0 || !tried || k.kb != c.kb {
				t.Errorf("%s: refused by the kernel: %d KiB, asked: %v", c.name, kb, tried)
			}
		}
	}
}

// Lab, 2026-12-25: an agent that had updated itself after its last copy was
// removed from a Linux in production, "nothing of hcimig's left", and the
// kernel went on recording every write into the instance of the process before.
func TestATraceLeftByAnEarlierProcessEnds(t *testing.T) {
	cfg := Config{Tracing: t.TempDir()}
	if was, err := StopLeftover(cfg); was || err != nil {
		t.Fatalf("nothing is there: %v, %v", was, err)
	}
	dir := filepath.Join(cfg.Tracing, "instances", "hcimig")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if was, err := StopLeftover(cfg); !was || err != nil {
		t.Fatalf("one that nobody reads: %v, %v", was, err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("it is still there: %v", err)
	}
	// The kernel refuses one that is read; here a file in it does.
	if err := os.MkdirAll(filepath.Join(dir, "read"), 0o700); err != nil {
		t.Fatal(err)
	}
	if was, err := StopLeftover(cfg); !was || err == nil {
		t.Fatalf("one that another process reads: %v, %v", was, err)
	}
}
