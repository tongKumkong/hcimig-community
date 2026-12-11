package main

import (
	"sync"
	"time"

	"hcimig/internal/transfer"
)

// unfinishedKeep: how long what a stopped pass compared is kept for the
// job's next pass. It is checked against the source's state when used; the
// limit only bounds the memory of jobs that never run again.
const unfinishedKeep = 7 * 24 * time.Hour

// unfinishedPasses keeps, per job, what its last pass that did not end
// well had compared (transfer.Unfinished), in this program's memory.
type unfinishedPasses struct {
	mu sync.Mutex
	m  map[string]unfinishedAt
}

type unfinishedAt struct {
	u  *transfer.Unfinished
	at time.Time
}

var unfinished = &unfinishedPasses{m: map[string]unfinishedAt{}}

// take returns and forgets what the job's last stopped pass compared.
func (p *unfinishedPasses) take(job string) *transfer.Unfinished {
	if job == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[job]
	delete(p.m, job)
	if !ok || time.Since(e.at) > unfinishedKeep {
		return nil
	}
	return e.u
}

// keep remembers what a pass of the job that did not end well compared
// (nil: nothing).
func (p *unfinishedPasses) keep(job string, u *transfer.Unfinished) {
	if job == "" || u == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	for k, e := range p.m {
		if now.Sub(e.at) > unfinishedKeep {
			delete(p.m, k)
		}
	}
	p.m[job] = unfinishedAt{u: u, at: now}
}
