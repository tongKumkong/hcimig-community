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
//	Windows  below-normal CPU priority and low disk priority
//
// A final (cutover) pass runs at normal priority: the applications are
// paused or stopped then and wait for it. So does every pass of a machine
// whose setting copy_priority is normal (the manager's order says so).
// Not on a machine started from the
// hcimig boot image (nothing else runs there), and not for readers that
// run on a collector (vSphere, Nutanix, SCP).

var prioMu sync.Mutex
var prioOn bool    // the agent lowered itself; a pass at normal priority raises it for its time
var prioLow bool   // lowered now (false during such a pass)
var prioRaised int // passes at normal priority under way

// prioRefresh sets the low priority again on threads made since: on Linux
// a new thread takes nice from the thread that makes it, but not always the
// disk priority (seen on a 6.x kernel).
func prioRefresh() {
	prioMu.Lock()
	defer prioMu.Unlock()
	if prioLow {
		setLowPriority(true)
	}
}

// prioLowAtStart lowers the agent, once, when it starts on a source.
func prioLowAtStart() {
	prioMu.Lock()
	defer prioMu.Unlock()
	if err := setLowPriority(true); err != nil {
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
		if err := setLowPriority(false); err != nil {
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
		if err := setLowPriority(true); err != nil {
			tl().Event(trace.Warn, "priority", "could not go back below the machine's own programs after "+why+": "+err.Error(), nil)
		}
	}
}
