// Package ownthread runs work that must not wait behind the rest of this
// program on a thread of the operating system of its own.
//
// The agent on a running machine lowers itself below the machine's own
// programs (cmd/hcimig/prio.go). Two small pieces of it must not be lowered
// with it: the reader of the kernel's block trace, whose buffer runs over when
// it has to wait for a CPU (internal/track), and the small reads that tell how
// long the machine's programs wait for the disk (transfer.ReadPace), which
// have to stand in the same line as those.
package ownthread

import (
	"runtime"
	"sync"
)

var procs sync.Mutex

// more gives Go's scheduler a processor more for each thread of its own, and
// takes it back. A goroutine needs one whenever it comes back from a system call.
// While the agent copies, its workers hold them all, on threads that are lowered:
// where all CPUs are busy those wait for their turn, and the thread that is not
// lowered waited for them. The system decides now who comes first.
func more(n int) {
	procs.Lock()
	defer procs.Unlock()
	runtime.GOMAXPROCS(runtime.GOMAXPROCS(0) + n)
}
