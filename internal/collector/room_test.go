package collector

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestParseMemory(t *testing.T) {
	free, total, ok := parseMemory("MemTotal:        4015856 kB\nMemFree:          113000 kB\nMemAvailable:    2850012 kB\nHugePages_Total:       0\n")
	if !ok || total != 4015856<<10 || free != 2850012<<10 {
		t.Fatal(free, total, ok)
	}
	// An old kernel that does not say what is available: nothing is known.
	if _, _, ok := parseMemory("MemTotal: 4015856 kB\nMemFree: 113000 kB\n"); ok {
		t.Fatal("taken as known")
	}
}

// A collector was full at about 130 VMs: the kernel then ended a reader in the
// middle of a copy, or the collector. Now those without room wait, say so, and
// start as others end.
func TestReadersWaitForMemory(t *testing.T) {
	fs := &fakeStarter{}
	s, log, _ := newSup(t, fs)
	const image, each = 1100 << 20, 23 << 20
	s.Memory = func() (int64, int64, bool) { // asked with s.mu held
		used := int64(image)
		for _, e := range s.vms {
			if e.running {
				used += each
			}
		}
		return 4<<30 - used, 4 << 30, true
	}
	defer s.Detach("", "")
	for i := 0; i < 130; i++ {
		if err := s.Attach(Attach{Connection: "vc", URL: "https://192.0.2.10", User: "u", Password: pw, VM: fmt.Sprintf("vm-%d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	// Those started a moment ago count with more than what is seen of them.
	settle := func() {
		s.mu.Lock()
		for i := range s.starts {
			s.starts[i] = time.Now().Add(-RoomSettles)
		}
		s.mu.Unlock()
	}
	count := func() (running, waiting int) {
		for _, v := range s.Status().VMs {
			if v.Running {
				running++
			} else if strings.HasPrefix(v.Error, "no memory for another reader on the collector hcimig-collector-ab12: ") {
				waiting++
			}
		}
		return running, waiting
	}
	// 1100 MiB and 23 for each reader: the 85th is the last that finds 1024 MiB
	// for the copies and 32 for itself.
	const fit = 85
	waitFor(t, "the readers there is room for", func() bool {
		settle()
		r, w := count()
		return r >= fit && r+w == 130
	})
	time.Sleep(20 * time.Millisecond)
	settle()
	time.Sleep(20 * time.Millisecond)
	r, w := count()
	if r != fit || r+w != 130 {
		t.Fatalf("%d run, %d wait", r, w)
	}
	said := func() int { return strings.Count(log.String(), "VMs wait to be read") }
	waitFor(t, "the line that says so", func() bool { return said() > 0 })
	if n := said(); n != 1 {
		t.Fatalf("said %d times", n)
	}
	// One ends: another one starts.
	for _, v := range s.Status().VMs {
		if v.Running {
			s.Detach("vc", v.VM)
			break
		}
	}
	waitFor(t, "the next one", func() bool { settle(); r2, w2 := count(); return r2 == r && w2 == w-1 })
}

// The first reader always starts: there is nothing it could take from.
func TestTheFirstReaderAlwaysStarts(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.Memory = func() (int64, int64, bool) { return 200 << 20, 2 << 30, true }
	defer s.Detach("", "")
	for _, vm := range []string{"vm-1", "vm-2"} {
		if err := s.Attach(Attach{Connection: "vc", URL: "https://192.0.2.10", User: "u", Password: pw, VM: vm}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "the first one", func() bool { return fs.n() == 1 })
	time.Sleep(20 * time.Millisecond)
	if fs.n() != 1 {
		t.Fatalf("%d started", fs.n())
	}
	// One that had a reader before does not wait: its source may be off.
	if err := s.Attach(Attach{Connection: "vc", URL: "https://192.0.2.10", User: "u", Password: pw, VM: "vm-3", Ran: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the one that ran before", func() bool { return fs.n() == 2 })
	// Nor does one that ends by itself, although others wait.
	fs.proc(0).exit <- errors.New("signal: killed")
	waitFor(t, "the one that ended", func() bool { return fs.n() == 3 })
	time.Sleep(20 * time.Millisecond)
	waits := 0
	for _, v := range s.Status().VMs {
		if !v.Running {
			waits++
		}
	}
	if waits != 1 || fs.n() != 3 {
		t.Fatalf("%d wait, %d starts", waits, fs.n())
	}
}
