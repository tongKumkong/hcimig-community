package main

import (
	"sync"
	"time"

	"hcimig/internal/trace"
)

// The agent on a running source machine reads and compresses with several
// workers. It runs below the machine's own programs (owner 2026-12-21), so
// the applications always come first and the copy goes slower when the
// machine is busy:
//
//	Linux    nice 10 and the lowest best-effort disk priority (not "idle",
//	         which a busy disk could starve for good)
//	Windows  below-normal CPU priority; its reads at normal disk priority
//	         (winPriority)
//
// Most schedulers of today's Linux do not know a disk priority, and none looks
// past the machine into the storage. How much the copy asks of the disk is
// therefore found while it runs (transfer.ReadPace, SendOptions.Yield), and
// the priority only helps where it counts.
//
// A final (cutover) pass runs at normal priority: the applications are
// paused or stopped then and wait for it. So does a copy at full speed, for as
// long as Times and speed say that of it (copyspeed.go).
// Not on a machine started from the
// hcimig boot image (nothing else runs there), and not for readers that
// run on a collector (vSphere, Nutanix, SCP).

// winPriority: the CPU priority class and the disk priority of the agent's
// process on Windows.
//
// The disk priority is always normal. "Low" there is not a little below
// normal: Windows' disk driver has two queues, and low is the one of the idle
// (classpnp: ioPriority <= IoPriorityLow). It keeps one request of that queue
// in the disk at a time, however many wait, and while the machine's own
// requests come less than 50 ms apart it lets one through every half second
// or so, whatever its size. Read in blocks of 1 MiB a busy file server gave
// 1.75 MiB/s, and 15 TiB of it would have taken 100 days (2026-12-23).
func winPriority(low bool) (class, io uint32) {
	const belowNormalClass, normalClass, ioNormal = 0x4000, 0x20, 2
	if low {
		return belowNormalClass, ioNormal
	}
	return normalClass, ioNormal
}

var prioMu sync.Mutex
var prioOn bool    // the agent lowered itself; a pass at normal priority raises it for its time
var prioLow bool   // lowered now (false during such a pass)
var prioRaised int // passes at normal priority under way

// lowPriority asks the system for it: a test has none that lets it.
var lowPriority = setLowPriority

// prioRefresh sets the low priority again on threads made since: on Linux
// a new thread takes nice from the thread that makes it, but not always the
// disk priority (seen on a 6.x kernel).
func prioRefresh() {
	prioMu.Lock()
	defer prioMu.Unlock()
	if prioLow {
		lowPriority(true)
	}
}

// prioLowAtStart lowers the agent, once, when it starts on a source.
func prioLowAtStart() {
	prioMu.Lock()
	defer prioMu.Unlock()
	if err := lowPriority(true); err != nil {
		tl().Event(trace.Warn, "priority", "could not run below the machine's own programs: "+err.Error()+"; the copy runs at normal priority", nil)
		return
	}
	prioOn, prioLow = true, true
	go func() {
		for range time.Tick(15 * time.Second) {
			prioRefresh()
		}
	}()
	tl().Event(trace.Info, "priority", "running below the machine's own programs ("+prioWhat+"); a final pass runs at normal priority", nil)
}

// prioNormal raises the agent to normal priority for one pass and returns
// what lowers it again afterwards. why says which pass, for the log. Passes
// may overlap: it goes down again when the last of them is over.
func prioNormal(why string) func() {
	prioMu.Lock()
	defer prioMu.Unlock()
	if !prioOn {
		return func() {}
	}
	if prioRaised == 0 {
		if err := lowPriority(false); err != nil {
			tl().Event(trace.Warn, "priority", "could not go back to normal priority for "+why+": "+err.Error()+"; it runs below the machine's own programs", nil)
			return func() {}
		}
		prioLow = false
	}
	prioRaised++
	return func() {
		prioMu.Lock()
		defer prioMu.Unlock()
		if prioRaised--; prioRaised > 0 {
			return
		}
		prioLow = true
		if err := lowPriority(true); err != nil {
			tl().Event(trace.Warn, "priority", "could not go back below the machine's own programs after "+why+": "+err.Error(), nil)
		}
	}
}
