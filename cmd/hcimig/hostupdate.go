package main

// The Hyper-V host service updates itself when the manager asks
// (internal/manager/hostupdate.go has the whole picture): it downloads the
// manager's build first, asks whether it may stop its readers now, stops
// them as a service stop does (each removes its checkpoint), puts the new
// program in place, has its task started again and ends. A failure on the
// way leaves the old service running with its readers, and the manager is
// told why once.
//
// Run on a real Hyper-V host (Windows Server 2022) several times on
// 2026-12-11: the restart through "schtasks /Run" of the host task after
// this process ends and the rename of hcimig.exe worked, and the readers
// came back on the new build by themselves about a minute after the
// manager was updated. Other Windows versions are unproven.

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/manager"
	"hcimig/internal/source"
)

// hostUpdater carries out "update" on the host service. Its steps are
// functions so that the order and what a failure leaves can be tested.
type hostUpdater struct {
	fetch   func(want string) (string, error)       // the new program, checked
	ask     func(want string) (bool, string, error) // may the readers stop now?
	stop    func() int                              // stop the readers; how many did not
	resume  func()                                  // readers may be started again
	replace func(tmp string) error                  // put the new program in place
	restart func()                                  // the task starts again after this process
	failed  func(want string, err error)            // tell the manager, once
	exit    func()                                  // end this process
	busy    atomic.Bool
}

// run is one update to want.
func (u *hostUpdater) run(want string) {
	if !u.busy.CompareAndSwap(false, true) {
		logf("an update is already under way: the request for %s is not run twice", want)
		return
	}
	defer u.busy.Store(false)
	logf("updating this host's service from %s to %s (asked by the manager): downloading the new program first; the readers go on meanwhile", Version, want)
	tmp, err := u.fetch(want)
	if err != nil {
		u.fail(want, err)
		return
	}
	ok, why, err := u.ask(want)
	if err != nil || !ok {
		os.Remove(tmp)
		if err != nil {
			u.fail(want, fmt.Errorf("could not ask the manager whether the readers may stop now: %v", err))
			return
		}
		logf("the update to %s waits: %s. The old service goes on; the manager asks again later", want, why)
		return
	}
	logf("stopping the readers for the update to %s (each removes its checkpoint first); they come back on the new program", want)
	if left := u.stop(); left > 0 {
		os.Remove(tmp)
		u.resume()
		u.fail(want, fmt.Errorf("%d reader(s) did not stop within %s (a checkpoint merge may still run); the old service goes on and its readers are started again", left, hostStopWait))
		return
	}
	if err := u.replace(tmp); err != nil {
		os.Remove(tmp)
		u.resume()
		u.fail(want, fmt.Errorf("the new program could not be put in place: %v; the old service goes on and its readers are started again", err))
		return
	}
	logf("updated to %s: the service starts again in a few seconds", want)
	u.restart()
	u.exit()
}

func (u *hostUpdater) fail(want string, err error) {
	tl().Errorf("the update to %s failed: %v", want, err)
	u.failed(want, err)
}

// newHostUpdater: the steps on a real host service.
func newHostUpdater(c *mgrClient, sup *collector.Supervisor) *hostUpdater {
	prog := servicePaths().program
	return &hostUpdater{
		fetch: func(want string) (string, error) {
			if prog == "" || !sameFile(prog, selfPath()) {
				return "", fmt.Errorf("this service does not run from its program (%s): %s", prog, "run the install command again on the host")
			}
			return fetchBuild(c, prog, want, source.LocalKernel())
		},
		ask: func(want string) (bool, string, error) {
			var out struct {
				Go  bool   `json:"go"`
				Why string `json:"why"`
			}
			if err := c.post("/api/node/install", &manager.InstallReport{Phase: "update-ready", Version: want}, &out, false); err != nil {
				return false, "", err
			}
			return out.Go, out.Why, nil
		},
		stop: func() int {
			atomic.StoreInt32(&hostEnding, 1)
			sup.Detach("", "")
			deadline := time.Now().Add(hostStopWait)
			for sup.Running() > 0 && time.Now().Before(deadline) {
				time.Sleep(time.Second)
			}
			return sup.Running()
		},
		// The manager sends the readers again (reconcileCollector).
		resume:  func() { atomic.StoreInt32(&hostEnding, 0) },
		replace: func(tmp string) error { return replaceProgram(prog, tmp) },
		restart: func() {
			c.flushLogs(5 * time.Second)
			tl().SyncFiles(3 * time.Second)
			if err := startDetached("cmd", "/c", "ping -n 6 127.0.0.1 >nul & schtasks /Run /TN "+hostTask.name); err != nil {
				logf("could not have the task started again: %v (Windows starts it at the next boot, or run: schtasks /Run /TN %s)", err, hostTask.name)
			}
		},
		failed: func(want string, err error) { reportUpdateFailed(c, want, err) },
		exit:   func() { os.Exit(exitUpdated) },
	}
}

// errHostWindow: a host agent run in a window does not update itself.
var errHostWindow = errors.New("this host agent runs in a window, not as the service: run the install command again on the host to update it")
