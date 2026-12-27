package source

// The registry of a final copy.
//
// Windows keeps changes of its registry in memory and writes them into the
// logs of its hives when it suits it: about once a minute (measured on a
// Windows Server 2025, 2026-12-25). A shadow copy does not make it write, also
// one made with the registry's own writer. What was set in the last minute
// before a final copy, an application's setting or the last run of a scheduled
// task, was then not on the new VM, and nothing said so.
//
// So the final copy asks Windows to write each of its hives to the disk
// (RegFlushKey), right before its shadow copies are made. That changes nothing:
// it is what Windows does by itself a little later. All hives together get
// hiveFlushMost, because clients wait while a final copy is made; what is not
// written by then is said in the record.
//
// The local accounts (SAM) are left out: Windows takes that call for them only
// from a program that opened them for writing, which no copy of ours does, and
// it writes a new account or a new password at once by itself (measured there:
// on the disk within 0.1 s). What can lag in it is the time somebody last
// signed in.

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// What the registry is written to the disk ahead of.
const (
	hivesBeforeSet = "the shadow copies"
	hivesBeforeEnd = "the end of this copy" // of the system volume, read while Windows runs (livesettle.go)
)

const (
	hiveFlushMost   = 5 * time.Second
	hiveFlushAtOnce = 8 // a session host has two hives for each person signed in
)

// hiveRoot splits the registry's own name of a loaded hive
// (\REGISTRY\MACHINE\SYSTEM) into the root a program opens it by ("HKLM",
// "HKU") and the key under it. ok is false for a hive that is not to be written
// by us: one that no program can open by name (an app's own, a container's),
// and the local accounts (see above).
func hiveRoot(name string) (root, key string, ok bool) {
	for _, r := range [][2]string{{`\registry\machine\`, "HKLM"}, {`\registry\user\`, "HKU"}} {
		if len(name) > len(r[0]) && strings.EqualFold(name[:len(r[0])], r[0]) {
			return r[1], name[len(r[0]):], !strings.EqualFold(name[len(r[0]):], "SAM")
		}
	}
	return "", "", false
}

// hivesFirst puts the hives of the system itself before those of its users: when
// the time is up, those have been written.
func hivesFirst(names []string) []string {
	rank := func(n string) int {
		_, key, _ := hiveRoot(n)
		for i, k := range []string{"SYSTEM", "SOFTWARE", "SECURITY"} {
			if strings.EqualFold(key, k) {
				return i
			}
		}
		return 9
	}
	out := append([]string{}, names...)
	sort.SliceStable(out, func(a, b int) bool { return rank(out[a]) < rank(out[b]) })
	return out
}

// flushHives has every hive written to the disk (flush), and says how that
// went: one line for the record, and whether it is a warning. before: what it is
// done ahead of.
func flushHives(names []string, flush func(name string) error, most time.Duration, before string) (line string, warn bool) {
	var hives []string
	for _, n := range hivesFirst(names) {
		if _, _, ok := hiveRoot(n); ok {
			hives = append(hives, n)
		}
	}
	if len(hives) == 0 {
		return "the registry could not be written to the disk before " + before + " (Windows does not name its parts): a setting changed in the last minute may be missing on the new VM", true
	}
	t0 := time.Now()
	var mu sync.Mutex
	done, failed := map[string]bool{}, map[string]error{}
	todo := make(chan string, len(hives))
	for _, h := range hives {
		todo <- h
	}
	close(todo)
	over := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < hiveFlushAtOnce && i < len(hives); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for h := range todo {
				select {
				case <-over:
					return
				default:
				}
				err := flush(h)
				mu.Lock()
				if done[h] = err == nil; err != nil {
					failed[h] = err
				}
				mu.Unlock()
			}
		}()
	}
	all := make(chan struct{})
	go func() { wg.Wait(); close(all) }()
	limit := time.NewTimer(most)
	defer limit.Stop()
	select {
	case <-all:
	case <-limit.C:
		close(over)
	}
	mu.Lock()
	defer mu.Unlock()
	var not []string
	n := 0
	for _, h := range hives {
		_, key, _ := hiveRoot(h)
		switch {
		case done[h]:
			n++
		case failed[h] != nil:
			not = append(not, fmt.Sprintf("%s (%v)", key, failed[h]))
		default:
			not = append(not, key+" (no answer in time)")
		}
	}
	took := time.Since(t0).Round(time.Millisecond)
	if len(not) == 0 {
		return fmt.Sprintf("registry written to the disk before %s: %d part(s) in %s", before, n, took), false
	}
	more := ""
	if len(not) > 6 {
		more = fmt.Sprintf(" and %d more", len(not)-6)
		not = not[:6]
	}
	return fmt.Sprintf("registry written to the disk before %s: %d of %d part(s) in %s, not %s%s: a setting changed there in the last minute may be missing on the new VM", before, n, len(hives), took, strings.Join(not, ", "), more), true
}

// flushingSession is a session whose set is made right after flush: nothing
// lies between the two but the call.
type flushingSession struct {
	vssSession
	flush func()
}

func (s flushingSession) Do() error {
	s.flush()
	return s.vssSession.Do()
}

// flushedBefore: open, with flush called before each set that is made.
func flushedBefore(open vssOpener, flush func()) vssOpener {
	return func(writers bool) (vssSession, error) {
		sess, err := open(writers)
		if err != nil {
			return nil, err
		}
		return flushingSession{sess, flush}, nil
	}
}
