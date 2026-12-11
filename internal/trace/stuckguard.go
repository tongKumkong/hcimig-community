package trace

import (
	"fmt"
	"io"
	"sync"
	"time"
)

// stuckGuard keeps the stderr mirror from holding up whoever logs.
//
// The human mirror is the one write in Log that is not queued: a line on
// the process's standard error. A source agent runs as a service, and its
// standard error goes to the system's journal. When the journal itself
// writes to a file system that is frozen (the final copy pauses every write
// on a Linux source), it stops reading, and a write to it waits until the
// thaw. The agent logs while the writes are paused (its reconnects, the
// release of the pause after a lost connection: cmd/hcimig/pausewin.go): a
// log call must not be what keeps the pause going.
//
// So a write that has not returned within stuckAfter is left to finish by
// itself; until it has, further lines are not written to standard error
// (they are in the buffer, the spool and the trail as always), and the
// first line after it says how many are missing here. A write that returns
// at once, as on a terminal or in a test, is unchanged.
type stuckGuard struct {
	w    io.Writer
	mu   sync.Mutex
	busy bool   // a write has not returned yet
	lost uint64 // lines not written while it had not
}

// stuckAfter: how long one line on standard error may take.
var stuckAfter = time.Second

func (g *stuckGuard) Write(p []byte) (int, error) {
	n := len(p)
	g.mu.Lock()
	if g.busy {
		g.lost++
		g.mu.Unlock()
		return n, nil
	}
	g.busy = true
	lost := g.lost
	g.lost = 0
	g.mu.Unlock()
	p = append([]byte(nil), p...) // the caller's buffer is reused when Write returns (fmt)
	if lost > 0 {
		p = append([]byte(fmt.Sprintf("%s %d line(s) are missing here: standard error did not take them for a while (they are in the log)\n", time.Now().Format("15:04:05"), lost)), p...)
	}
	done := make(chan struct{})
	go func() {
		g.w.Write(p)
		g.mu.Lock()
		g.busy = false
		g.mu.Unlock()
		close(done)
	}()
	t := time.NewTimer(stuckAfter)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
	}
	return n, nil
}
