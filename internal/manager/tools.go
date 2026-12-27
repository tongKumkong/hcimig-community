package manager

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// After a cutover that scheduled the platform's guest tools for the first
// start, the manager asks the platform what IT sees of them in the new VM
// (HCI: vtool_installed in info_brief) and puts that on the job. Tools that
// report from inside mean the new VM started its system; a VM that sits in
// its firmware (a UEFI system started as BIOS, seen on the lab) never gets
// there.
//
// There is no deadline that turns the wait into a failure (round 11
// addendum 2, J): how long a system takes to start and install the tools
// depends on the system and on what starts with it. The job says "not
// reported yet" and what to look at, for as long as it is so, and flips
// when the platform reports. The questions get rarer as time passes and
// stop after toolsStopAfter.

var (
	toolsEvery     = 30 * time.Second    // between two questions about one VM, at first
	toolsWait      = 20 * time.Minute    // after the VM's start: the job says what to look at
	toolsStopAfter = 14 * 24 * time.Hour // then the platform is no longer asked
)

// toolsGap: how long after the VM's start the next question waits. Gentle
// at thousands of VMs: most answer in the first minutes, the rest are
// asked more and more rarely, and from toolsWait on one after the other
// (restTurn).
func toolsGap(after time.Duration) time.Duration {
	switch {
	case after < toolsWait:
		return toolsEvery
	case after < 2*time.Hour:
		return 2 * time.Minute
	case after < 24*time.Hour:
		return 10 * time.Minute
	}
	return 30 * time.Minute
}

// toolsBackoff: a destination that could not be asked waits before the
// next round (doubling from 1 to 30 minutes). Under m.mu.
type toolsBackoff struct {
	until time.Time
	gap   time.Duration
}

// toolsScheduled reports whether the adaptation's log says the tools will
// install themselves at the first start.
func toolsScheduled(log string) bool {
	return strings.Contains(log, "RESULT tools=scheduled") ||
		strings.Contains(log, "tools will be installed by themselves at the first start")
}

// toolsExpect starts the watch after the new VM was switched to its disk.
// m.mu held.
func (m *Manager) toolsExpect(j *Job, drv dest.Driver) {
	j.Tools, j.ToolsSince, j.ToolsSeen, j.toolsErr, j.toolsHinted = "", nil, nil, "", false
	if j.StartDest {
		m.toolsFromNow(j, drv)
	}
}

// toolsFromNow: the new VM starts now for the first time, at the end of its cutover or
// later when a person has one started that was left off, or found off. m.mu held.
func (m *Manager) toolsFromNow(j *Job, drv dest.Driver) {
	now := time.Now()
	if j.ToolsKey != nil && j.ToolsKey.Expires.Before(now.Add(toolsReportTTL)) {
		// 7 days from the new VM's start. Also without a tools install: the
		// first start reports "I am up" with the same code (aftercheckrun.go).
		j.ToolsKey.Expires = now.Add(toolsReportTTL)
	}
	if len(j.Passes) == 0 || !j.Passes[len(j.Passes)-1].Tools {
		return
	}
	if i := strings.Index(j.Detail, "; guest tools:"); i >= 0 {
		j.Detail = j.Detail[:i] // of an earlier start
	}
	j.ToolsSince = &now
	j.ToolsLog = m.toolsLogOf(j)
	if _, ok := drv.(dest.ToolsReporter); !ok {
		// SCP and other platforms: hcimig does not know a call that says
		// what the platform sees of its tools in a VM.
		j.Tools = "not-known"
		j.Detail += "; guest tools: this platform does not say whether they run. Open the VM's console to see whether its system started"
		return
	}
	j.Tools, j.toolsAsked = "waiting", now
	j.Detail += "; guest tools: not reported yet"
}

// toolsTick asks about every VM that is being waited for. m.mu held; the
// question itself is asked without the lock.
//
// The VMs of one destination are asked one after the other by one worker
// with one driver (one HCI session): a destination with 3,000 VMs waiting
// is one stream of calls, not 3,000 at once, and a destination that does
// not answer holds up only its own VMs (and backs off).
func (m *Manager) toolsTick() {
	type ask struct {
		id, row string // row: restPlat, of one that stood there
		vm      dest.VM
	}
	now := m.now()
	batch, late := map[string][]ask{}, map[string]int{}
	drivers := map[string]dest.ToolsReporter{}
	for _, j := range m.Jobs {
		if j.Tools == "missing" || j.Tools == "unknown" {
			j.Tools = "waiting" // a job from before: no deadline any more
		}
		again, soon, gap := m.lateDue(j, now), j.toolsNow, lateEvery
		if j.toolsAsked.Before(j.toolsWant) {
			gap = lateWanted
		}
		if again {
			if m.lateBusy[j.Destination] || late[j.Destination] >= lateMost {
				continue // one round after the other
			}
		} else if j.Tools != "waiting" || j.VM == nil || j.ToolsSince == nil || j.toolsAsking || j.nsOpen() {
			continue // (nsOpen: it runs the boot image, which looks why it does not start)
		} else if after := now.Sub(*j.ToolsSince); after > toolsStopAfter || now.Sub(j.toolsAsked) < toolsGap(after) {
			continue
		} else {
			soon, gap = soon || after < toolsWait, toolsGap(after)
		}
		if m.toolsBack == nil {
			m.toolsBack = map[string]*toolsBackoff{}
		}
		if b := m.toolsBack[j.Destination]; b != nil && now.Before(b.until) {
			continue
		}
		tr := drivers[j.Destination]
		if tr == nil {
			drv, err := m.driverFor(j)
			if err != nil {
				continue
			}
			var ok bool
			if tr, ok = drv.(dest.ToolsReporter); !ok {
				if j.toolsAsked = now; j.Tools == "waiting" {
					j.Tools = "not-known"
				}
				continue
			}
			drivers[j.Destination] = tr
		}
		row := ""
		if !soon {
			if row = m.restPlat(j); !m.restTurn(row, "tools "+j.ID, gap, 1) {
				continue
			}
		}
		if again {
			late[j.Destination]++
		}
		j.toolsAsking, j.toolsAsked, j.toolsNow = true, now, false
		batch[j.Destination] = append(batch[j.Destination], ask{j.ID, row, *j.VM})
	}
	for d, asks := range batch {
		if late[d] > 0 {
			if m.lateBusy == nil {
				m.lateBusy = map[string]bool{}
			}
			m.lateBusy[d] = true
		}
		go func(d string, tr dest.ToolsReporter, asks []ask, late bool) {
			if late {
				defer func() {
					m.mu.Lock()
					delete(m.lateBusy, d)
					m.mu.Unlock()
				}()
			}
			for i, a := range asks {
				vm := a.vm
				running, err := tr.ToolsRunning(&vm)
				m.mu.Lock()
				m.restOver(a.row)
				if j := m.Jobs[a.id]; j != nil {
					j.toolsAsking = false
					m.toolsAnswer(j, running, err)
				}
				if err != nil && !vmGone(err) {
					// The destination does not answer: the rest of this
					// round waits for the next one, later.
					b := m.toolsBack[d]
					if b == nil {
						b = &toolsBackoff{gap: time.Minute}
						m.toolsBack[d] = b
					} else if b.gap < 30*time.Minute {
						b.gap *= 2
					}
					b.until = time.Now().Add(b.gap)
					for _, r := range asks[i+1:] {
						m.restOver(r.row)
						if j := m.Jobs[r.id]; j != nil {
							j.toolsAsking = false
						}
					}
					m.mu.Unlock()
					return
				}
				delete(m.toolsBack, d)
				m.mu.Unlock()
			}
		}(d, drivers[d], asks, late[d] > 0)
	}
}

// vmGone: the platform has no VM with this id any more. That is its answer: the
// destination is there, and the others of the round are asked about. (Of a VM deleted
// on an HCI the round ended there, and the next one came a minute later, then two …
// up to thirty: the tools of the others were seen that much later.)
func vmGone(err error) bool {
	return err != nil && (errors.Is(err, dest.ErrVMGone) || strings.Contains(strings.ToLower(err.Error()), "not found"))
}

// toolsNeedRestart: Windows Vista and Server 2008 (6.0; not 2008 R2) need
// one restart after the platform's tools were installed (the lab,
// 2026-12-15, Server 2008 SP2, twice).
func toolsNeedRestart(osName string) bool {
	s := strings.ToLower(osName)
	return strings.Contains(s, "vista") || strings.Contains(s, "2008") && !strings.Contains(s, "r2")
}

// toolsAnswer records one answer of the platform. m.mu held.
func (m *Manager) toolsAnswer(j *Job, running bool, err error) {
	if j.Tools != "waiting" || j.ToolsSince == nil {
		m.lateAnswer(j, running, err)
		return
	}
	lt := m.jt(j)
	now := time.Now()
	after := now.Sub(*j.ToolsSince)
	set := func(detail string) {
		if i := strings.Index(j.Detail, "; guest tools:"); i >= 0 {
			j.Detail = j.Detail[:i]
		}
		j.Detail += "; guest tools: " + detail
		m.save()
	}
	if err != nil {
		j.toolsErr = err.Error()
	} else {
		j.toolsErr = ""
	}
	switch {
	case vmGone(err):
		j.Tools = "vm-gone"
		set("not asked any more: the new VM is no longer on the platform")
		msg := fmt.Sprintf("the platform no longer has VM %q (id %s): %v. Its guest tools are not asked about any more", j.VM.Name, j.VM.ID, err)
		lt.Event(trace.Info, "tools.vm-gone", msg, trace.F{"vmid": j.VM.ID})
		j.addLog(msg)
		m.checkRow(j, rowStarted, rowLook, fmt.Sprintf("the platform no longer has the new VM %q (asked %s): it was deleted or moved there", j.VM.Name, now.UTC().Format(checkTime)))
	case err == nil && running:
		j.Tools, j.ToolsSeen = "running", &now
		j.endToolsKey()
		msg := fmt.Sprintf("the new VM started its system: the platform reports its guest tools from inside VM %q (seen %s after its start)", j.VM.Name, after.Round(time.Second))
		said := "installed, seen at " + now.UTC().Format("2006-01-02 15:04") + " UTC"
		if j.ToolsRestart = toolsNeedRestart(adaptedOS(j)); j.ToolsRestart {
			said += ". Restart this Windows once: the tools' own devices start working then"
			msg += ". Restart this Windows once when it suits: on Windows Vista and Server 2008 the tools' devices (memory, serial port) and their service start working only then, and the installer may not end before"
		}
		set(said)
		lt.Event(trace.Info, "tools.running", msg, trace.F{"vmid": j.VM.ID, "after_s": int64(after.Seconds())})
		j.addLog(msg)
		m.checkUp(j, fmt.Sprintf("the platform reports its guest tools from inside the VM (seen %s, %s after its start)", now.UTC().Format(checkTime), durWords(after.Round(time.Second).Seconds(), nil)))
	case after >= toolsWait && !j.toolsHinted:
		// Once: what to look at. The state stays "not reported yet".
		j.toolsHinted = true
		msg := fmt.Sprintf("the platform has not reported its guest tools from inside VM %q yet (%d minutes after its start). That is not a failure by itself: a system may take longer to start and install them. Open the VM's console on the platform to see whether its system started (a VM that stays in its firmware or boot loader never gets there); the installer's own account is inside the system (Windows: %%SystemRoot%%\\Temp\\hcimig-vmtools.log, Linux: /var/log/hcimig-vmtools.log)",
			j.VM.Name, int(after.Minutes()))
		if j.ToolsReport == nil {
			msg += ". No report received from the new VM either (normal when it sits in a network that cannot reach the manager): its log is " + j.ToolsLog
		}
		if err != nil {
			msg += fmt.Sprintf(". The platform could not be asked at the last try (%v)", err)
		}
		if j.ToolsReport == nil {
			set("not reported yet, and no report from the new VM either. Open the VM's console (the log of the install is in the VM: " + j.ToolsLog + ")")
		} else {
			set("not reported yet by the platform (the new VM's last report: " + j.ToolsReport.Event + "). Open the VM's console")
		}
		lt.Event(trace.Info, "tools.waiting", msg, trace.F{"vmid": j.VM.ID, "after_s": int64(after.Seconds())})
		j.addLog(msg)
	}
}
