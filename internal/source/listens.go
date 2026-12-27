package source

import (
	"sync"
	"time"

	"hcimig/internal/sockets"
)

// steadyFor: how long a UDP port has been open before it counts as one that this
// machine serves.
const steadyFor = time.Hour

// steady knows since when each UDP port is open. TCP says which sockets wait for
// others. UDP does not: a telephone call, or a question that a name server asks in its
// turn, looks like a service that waits, and is over soon. What was open at the first
// look counts at once: a cutover may come before an hour is over.
type steady struct {
	sync.Mutex
	first time.Time
	since map[int]time.Time
}

var steadyUDP steady

// keep leaves out the UDP ports that are not open for long enough.
func (s *steady) keep(ports []sockets.Port, now time.Time) (out []sockets.Port) {
	s.Lock()
	defer s.Unlock()
	if s.first.IsZero() {
		s.first = now
	}
	since := map[int]time.Time{}
	for _, p := range ports {
		if p.UDP {
			at, was := s.since[p.Port]
			if !was {
				at = now
			}
			since[p.Port] = at
			if !at.Equal(s.first) && now.Sub(at) < steadyFor {
				continue
			}
		}
		out = append(out, p)
	}
	s.since = since
	return out
}
