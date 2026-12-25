package main

import (
	"errors"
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
	// earlier: not of the job's last pass, which compared nothing, but of
	// one before it (putBack).
	earlier bool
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

// stoppedPart is how a pass that ended part way ended (passSource): "paused"
// by the manager, "stopped" by a person or "broken off", and how far it
// compared.
type stoppedPart struct {
	how   string
	reach []transfer.DiskReach
}

// linkLostError ends a pass whose tries to reach the new VM ran out: the
// source itself could still be read.
type linkLostError struct{ error }

func (e linkLostError) Unwrap() error { return e.error }

// partEnd says whether a pass that ended with err ended part way, after it
// had compared whole blocks, for a reason that lies outside the source and
// the disks: a pause, a stop, a lost connection, or the space watch
// (tripped), which gives up a snapshot and not what was read. nil otherwise:
// it ended well, the source could not be read or was released while it still
// read, the copy was refused, or it compared nothing.
//
// Until 2026-12-24 a lost connection and the space watch counted as failures
// that keep nothing. On Hyper-V the next copy then began at the first block:
// a first copy of 10 TiB whose line was down for twenty minutes after 25
// hours read all of it again, and a VM that writes more during one whole read
// than its volume holds never got through its first copy.
func partEnd(err error, ctl *passCtl, tripped bool, job string) *stoppedPart {
	if err == nil || ctl.isDetached() {
		return nil
	}
	how := ""
	var lost linkLostError
	switch {
	case ctl.pausedStop() || ctl.personPausedStop():
		how = "paused"
	case ctl.stopped():
		how = "stopped"
	case tripped || errors.As(err, &lost):
		how = "broken off"
	default:
		return nil
	}
	r := unfinished.last(job).Reach()
	if len(r) == 0 {
		return nil
	}
	return &stoppedPart{how: how, reach: r}
}

// last returns what the job's last pass compared when it did not end well,
// and keeps it; nil when it compared nothing.
func (p *unfinishedPasses) last(job string) *transfer.Unfinished {
	if job == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	e, ok := p.m[job]
	if !ok || e.earlier || time.Since(e.at) > unfinishedKeep {
		return nil
	}
	return e.u
}

// putBack keeps what a pass before the job's last one compared: the last one
// ended before it compared anything itself (the line was still down, a
// refusal), so the next one can go on from the earlier one all the same.
func (p *unfinishedPasses) putBack(job string, u *transfer.Unfinished) {
	if job == "" || u == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.m[job] = unfinishedAt{u: u, at: time.Now(), earlier: true}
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
