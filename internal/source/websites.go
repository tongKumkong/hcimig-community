package source

import (
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// webSitesWait: so long the inventory waits for the settings of a web server. A part of
// them may lie in a folder of another server that does not answer.
const webSitesWait = 5 * time.Second

// webSites reads the sites that this machine's web server serves.
var webSites lastRead[[]inventory.WebSite]

// lastRead keeps what was read last while a reading does not end.
type lastRead[T any] struct {
	sync.Mutex
	busy bool
	last T
}

func (r *lastRead[T]) take(wait time.Duration, read func() T) T {
	r.Lock()
	if !r.busy {
		r.busy = true
		done := make(chan struct{})
		go func() {
			l := read()
			r.Lock()
			r.last, r.busy = l, false
			r.Unlock()
			close(done)
		}()
		r.Unlock()
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-done:
		case <-t.C:
		}
		r.Lock()
	}
	defer r.Unlock()
	return r.last
}

// openTo: the ports that this program has open to others.
func openTo(listens []inventory.Listen, program string) func(int) bool {
	ports := map[int]bool{}
	for _, l := range listens {
		if strings.EqualFold(l.By, program) {
			ports[l.Port] = true
		}
	}
	return func(p int) bool { return ports[p] }
}
