package source

import (
	"errors"
	"fmt"
	"sync"
	"time"
)

// asking: the disks and file systems that have not answered yet, by what was asked.
var asking struct {
	sync.Mutex
	of map[string]bool
}

// inTime waits for the answer no longer than limit. A disk that hangs, or a file system
// that somebody has paused, gives none; it is not asked again before it has answered.
func inTime[T any](id string, limit time.Duration, ask func() (T, error)) (T, error) {
	var none T
	asking.Lock()
	busy := asking.of[id]
	if asking.of == nil {
		asking.of = map[string]bool{}
	}
	asking.of[id] = true
	asking.Unlock()
	if busy {
		return none, errors.New("it has not answered an earlier copy yet")
	}
	type answer struct {
		a   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		a, err := ask()
		asking.Lock()
		delete(asking.of, id)
		asking.Unlock()
		ch <- answer{a, err}
	}()
	t := time.NewTimer(limit)
	defer t.Stop()
	select {
	case r := <-ch:
		return r.a, r.err
	case <-t.C:
		return none, fmt.Errorf("it did not answer within %s", limit)
	}
}
