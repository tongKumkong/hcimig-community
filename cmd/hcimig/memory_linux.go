package main

import (
	"os"

	"hcimig/internal/trace"
)

// endFirst asks the kernel to end this program, before any other, when the
// machine runs out of memory: on a production machine the database is the
// largest program and would be chosen; on a collector or the manager's
// machine a reader goes before the service that starts it again. Paused
// writes are let go by a process of its own (source.ThawGuard), and the
// service starts the agent again.
func endFirst() { oomScore("1000") }

func oomScore(v string) {
	if err := os.WriteFile("/proc/self/oom_score_adj", []byte(v), 0); err != nil {
		tl().Event(trace.Debug, "priority", "could not ask the kernel to end this program first when memory runs out: "+err.Error(), nil)
	}
}
