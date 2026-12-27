package main

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// nodeClock measures how far this machine's clock is from the manager's,
// on calls that come back quickly (the round trip halved), and says it in
// the poll. On hcimig's own appliances (the boot image: new VMs, cold-boot
// sources, collectors) it also sets the system clock from the manager's
// when it is off by more than clockStepOver: customers' networks often have
// no NTP these can reach. It never writes the hardware clock (the system
// of a new VM owns it after cutover), and in a running source it only
// measures: that clock is the customer's.
type nodeClock struct {
	mu      sync.Mutex
	off     time.Duration // positive: this clock is behind the manager's
	have    bool
	step    bool
	stepped time.Time
	// set changes the system clock (setSystemClock; tests replace it).
	set func(time.Time) error
	now func() time.Time
}

const (
	clockSampleMax = 2 * time.Second // a slower answer says too little
	clockStepOver  = 5 * time.Second
)

func newNodeClock(step bool) *nodeClock {
	return &nodeClock{step: step, set: setSystemClock, now: time.Now}
}

// sample takes the manager's time from an answer that took t1-t0.
func (k *nodeClock) sample(t0, t1 time.Time, h http.Header) {
	if k == nil || h == nil {
		return
	}
	v := h.Get(manager.NowHeader)
	if v == "" {
		return
	}
	mgr, err := time.Parse(time.RFC3339Nano, v)
	rtt := t1.Sub(t0)
	if err != nil || rtt < 0 || rtt > clockSampleMax {
		return
	}
	off := mgr.Add(rtt / 2).Sub(t1.Round(0))
	k.mu.Lock()
	defer k.mu.Unlock()
	k.off, k.have = off, true
	abs := off
	if abs < 0 {
		abs = -abs
	}
	if !k.step || abs <= clockStepOver || (!k.stepped.IsZero() && time.Since(k.stepped) < time.Minute) || ntpInCharge() {
		return
	}
	from := k.now()
	to := from.Add(off)
	k.stepped = time.Now()
	before := tl().LastSeq()
	if err := k.set(to); err != nil {
		tl().Event(trace.Warn, "node.clock", fmt.Sprintf("this appliance's clock is %s off the manager's and could not be set: %v", abs.Round(time.Second), err), trace.F{"clock_off_ms": off.Milliseconds()})
		return
	}
	k.off = 0
	tl().ClockSet(before, off)
	tl().Event(trace.Info, "node.clock", fmt.Sprintf("set this appliance's clock from the manager's: %s -> %s (it was %s %s)",
		from.UTC().Format("2006-01-02 15:04:05 UTC"), to.UTC().Format("2006-01-02 15:04:05 UTC"), abs.Round(time.Second), map[bool]string{true: "behind", false: "ahead"}[off > 0]),
		trace.F{"from": from.UTC(), "to": to.UTC(), "clock_off_ms": off.Milliseconds()})
}

// report: the offset for the poll (nil before the first measurement).
func (k *nodeClock) report() *int64 {
	if k == nil {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if !k.have {
		return nil
	}
	ms := k.off.Milliseconds()
	return &ms
}

// hwClockFile: what the hardware clock of this machine shows, in seconds since 1970,
// read as UTC. Tests replace it.
var hwClockFile = "/sys/class/rtc/rtc0/since_epoch"

// hardware: how far the hardware clock is behind the manager's, for the poll; nil when it
// is not known, and on a source. For a VM that clock is its host's (in local time when its
// guest type is a Windows), and the system of a new VM begins with it: this appliance sets
// only its own (sample).
func (k *nodeClock) hardware() *int64 {
	off := k.report()
	if off == nil || !k.step {
		return nil
	}
	b, err := os.ReadFile(hwClockFile)
	if err != nil {
		return nil
	}
	s, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return nil
	}
	ms := *off + k.now().Sub(time.Unix(s, 0)).Milliseconds()
	return &ms
}

// ntpInCharge: systemd-timesyncd (or another NTP client that marks it)
// keeps this clock: hcimig does not fight it.
func ntpInCharge() bool {
	_, err := os.Stat("/run/systemd/timesync/synchronized")
	return err == nil
}
