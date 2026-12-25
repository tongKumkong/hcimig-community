//go:build linux

package source

// What ends a pause of the writes when the agent cannot: the thaw guard, a
// process of its own, and after that the agent's next start.
//
// Until 2026-12-24 there was only the guard, and it stood in the agent's
// service: when the agent died, systemd ended what was left of the service a
// moment later, the guard among it, with the first of the file systems
// thawed and the others paused for good (10 of 10 tries with 8 file
// systems). Two things changed: the guard stays until all go on again, and
// what is paused stands in a list that the agent looks at when it starts.

import (
	"bufio"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
)

var (
	// fsCall freezes or thaws, pausable names the file systems: the tests
	// touch no real one.
	fsCall   = ioctlFS
	pausable = frozenMounts

	// guardStart: how long the guard may take to be there; nothing is paused
	// before it is. Minutes: on a machine whose storage is loaded the start of
	// any program can take that long, and a wait costs less than the final copy.
	// guardLate: after this long the wait is said.
	guardStart = 2 * time.Minute
	guardLate  = 5 * time.Second
	// guardStop: told to end, the guard leaves it to the agent to let the
	// writes go on for this long (systemd kills both after 90 s as a rule).
	guardStop = 20 * time.Second

	pausedList = func() string {
		if st, err := os.Stat("/run"); err == nil && st.IsDir() {
			return "/run/hcimig-paused"
		}
		return "/var/run/hcimig-paused"
	}
)

// guardReady takes the guard's word that it is there.
type guardReady chan struct{}

func (g guardReady) Write(p []byte) (int, error) {
	select {
	case g <- struct{}{}:
	default:
	}
	return len(p), nil
}

// ThawGuard is the body of the internal "thaw-guard" command: wait until the
// parent closes the pipe (or dies) or the limit passes, then thaw.
func ThawGuard(args []string) {
	if len(args) < 2 {
		return
	}
	end := make(chan os.Signal, 1)
	signal.Notify(end, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	// The agent goes first when memory runs out, and this process, its
	// child, last: somebody has to let the writes go on.
	os.WriteFile("/proc/self/oom_score_adj", []byte("-1000"), 0)
	mins, _ := strconv.Atoi(args[0])
	mounts := args[1:]
	gone := make(chan struct{})
	go func() {
		buf := make([]byte, 16)
		for {
			if _, err := os.Stdin.Read(buf); err != nil {
				close(gone)
				return
			}
		}
	}()
	fmt.Println("ready")
	limit := time.NewTimer(time.Duration(mins) * time.Minute)
	for wait := true; wait; {
		select {
		case <-gone:
			wait = false
		case <-limit.C:
			wait = false
		case <-end:
			signal.Ignore(syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
			limit.Reset(guardStop)
		}
	}
	for i := len(mounts) - 1; i >= 0; i-- {
		fsCall(mounts[i], fiThaw)
	}
	os.Remove(pausedList())
}

// notePaused writes down what is about to be paused, for ThawLeft. The guard
// gets the open file and with it the lock, which is free when it is gone.
// nil: it could not be written, or another agent has paused this machine.
func notePaused(mounts []string) *os.File {
	f, err := os.OpenFile(pausedList(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil
	}
	f.Truncate(0)
	for _, m := range mounts {
		fmt.Fprintf(f, "%q\n", m)
	}
	return f
}

// ThawLeft lets the writes go on that are still paused because an agent and
// its guard were both killed, and names those file systems. The agent calls
// it when it starts, before it writes anything itself.
func ThawLeft() (mounts []string) {
	f, err := os.OpenFile(pausedList(), os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return nil // paused by an agent that runs: its guard is there
	}
	var all []string
	for sc := bufio.NewScanner(f); sc.Scan(); {
		if m, err := strconv.Unquote(sc.Text()); err == nil {
			all = append(all, m)
		}
	}
	for i := len(all) - 1; i >= 0; i-- {
		if fsCall(all[i], fiThaw) == nil {
			mounts = append(mounts, all[i])
		}
	}
	os.Remove(pausedList())
	return mounts
}
