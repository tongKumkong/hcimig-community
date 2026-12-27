package manager

import (
	"runtime"
	"strings"
	"time"
)

// quiet waits until none of these functions runs any more: threads that an earlier step started read, without the
// manager's lock, what a test is about to set (a wait, the function that connects).
func quiet(names ...string) {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		b := make([]byte, 4<<20)
		all, busy := string(b[:runtime.Stack(b, true)]), false
		for _, n := range names {
			busy = busy || strings.Contains(all, "."+n+"(")
		}
		if !busy {
			return
		}
	}
}

// under: what a test changes while the manager may be writing its state beside it.
func under(m *Manager, f func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f()
}
