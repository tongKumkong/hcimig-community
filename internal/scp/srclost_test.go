package scp_test

// What becomes of a copy when SCP does what it was asked to and its answer is
// lost, or when it does not answer for a while.

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/scp"
	"hcimig/internal/transfer"
)

// SCP takes the snapshot, and nobody hears it: the copy goes on with another
// one, and at its end neither is on the VM.
func TestSourceSnapshotThatSCPDidNotTellOf(t *testing.T) {
	for _, how := range []string{"done-cut", "done-502"} {
		r, n := newRig(t), 0
		r.f.Lose = func(method, path string) string {
			if method == "POST" && strings.HasSuffix(path, "/snapshots") {
				if n++; n == 1 {
					return how
				}
			}
			return ""
		}
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Close(); err != nil {
			t.Errorf("%s: %v", how, err)
		}
		if st := r.f.Backup(r.vm); len(st.Snapshots) != 0 {
			t.Errorf("%s: on the VM after the copy: %v", how, st.Snapshots)
		}
	}
}

// SCP goes away when it was asked for the snapshot, or right after: the copy
// ends, and its error names what may be on the VM. The manager has that removed
// later.
func TestSourceNamesTheSnapshotOfACopyThatDidNotBegin(t *testing.T) {
	for at, is := range map[string]func(method, path string) bool{
		"asked for the snapshot": func(m, p string) bool { return m == "POST" && strings.HasSuffix(p, "/snapshots") },
		"asked what is in it":    func(m, p string) bool { return m == "GET" && strings.Contains(p, "/snapshots/") },
	} {
		r, away, went := newRig(t), int32(0), false
		r.f.Lose = func(method, path string) string {
			if atomic.LoadInt32(&away) == 1 {
				return "cut"
			}
			if !went && is(method, path) { // once: the removal asks for the snapshot too
				went = true
				atomic.StoreInt32(&away, 1)
				return "done-cut"
			}
			return ""
		}
		_, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
		var le *inventory.LeftError
		if !scp.Unanswered(err) || !errors.As(err, &le) || len(le.Left) != 1 || !snapNameRe.MatchString(le.Left[0].Name) {
			t.Errorf("%s: %v names %+v", at, err, le)
			continue
		}
		atomic.StoreInt32(&away, 0)
		r.f.EndLock(r.vm) // its time is over
		if stay, err := r.c.RemoveLeft(context.Background(), r.vm, le.Left); err != nil || len(stay) != 0 {
			t.Errorf("%s: %v %v", at, stay, err)
		}
		if st := r.f.Backup(r.vm); len(st.Snapshots) != 0 {
			t.Errorf("%s: still on the VM: %v", at, st.Snapshots)
		}
	}
}

// SCP locks the VM, and nobody hears it: the VM is "Backing up" for this very
// copy. A final copy gives a backup only a minute, but this lock its whole time.
func TestSourceWaitsForALockOfItsOwn(t *testing.T) {
	r, locks, looks := newRig(t), 0, 0
	r.f.Lose = func(method, path string) string {
		switch {
		case method == "POST" && strings.HasSuffix(path, "/backup-resources"):
			if locks++; locks == 1 {
				return "done-cut"
			}
		case method == "GET" && strings.HasSuffix(path, "/servers/"+r.vm) && locks > 0:
			if looks++; looks == 4 {
				go r.f.EndLock(r.vm) // its time is over
			}
		}
		return ""
	}
	o := r.opts(scp.SourceOptions{LockSeconds: 30, BusyWait: time.Millisecond})
	s, err := r.c.OpenSource(context.Background(), r.vm, o)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 0 {
		t.Errorf("after the copy: %+v", st)
	}
}

// The manager was restarted while it read a VM. The reader of that copy is gone, its snapshot
// is on the VM, and its lock lasts until its time is over. The next copy waits for that, says
// so, and removes the snapshot; it does not give up (the lab, 2026-12-27: three VMs that were
// off, whose record says nothing of the lock). The same for a backup of the platform's own.
func TestSourceAfterACopyThatWasBrokenOff(t *testing.T) {
	for _, c := range []struct{ off, own bool }{{true, true}, {false, true}, {true, false}, {false, false}} {
		r, ctx := newRig(t), context.Background()
		if c.off {
			r.f.TurnOff("web01")
		}
		var mu sync.Mutex
		refused, waits := 0, []string{}
		if c.own {
			if _, err := r.c.CreateSnapshot(ctx, r.vm, "hcimig-m0a1b2c3d-20261227-011328", false); err != nil {
				t.Fatal(err)
			}
			if _, err := r.c.LockForBackup(ctx, r.vm, 300); err != nil {
				t.Fatal(err)
			}
			r.f.Lose = func(method, path string) string {
				if method == "DELETE" && strings.Contains(path, "/snapshots/") {
					if refused++; refused == 3 {
						go r.f.EndLock(r.vm) // its time is over
					}
				}
				return ""
			}
		} else {
			r.f.PlatformBacksUp(r.vm, 4)
		}
		o := r.opts(scp.SourceOptions{LockSeconds: 30, Owner: "0a1b2c3d", BusyWait: 10 * time.Second, Waits: func(what string) {
			mu.Lock()
			waits = append(waits, what)
			mu.Unlock()
		}})
		s, err := r.c.OpenSource(ctx, r.vm, o)
		if err != nil {
			t.Errorf("%+v: %v", c, err)
			continue
		}
		if err := s.Close(); err != nil {
			t.Errorf("%+v: %v", c, err)
		}
		if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 0 {
			t.Errorf("%+v: after the copy: %+v", c, st)
		}
		said := strings.Join(waits, "; ")
		if strings.Contains(said, "SCP to end the copy that was broken off") != c.own || strings.Contains(said, "own backup of the VM") == c.own {
			t.Errorf("%+v: it said %q", c, said)
		}
	}
}

// SCP has other work on the VM and puts the lock off: "Virtual machine (...) is creating
// snapshot. Please try again later." The snapshot stays, and only the lock is asked for again.
// So it is with an order for the snapshot, and with the error inside SCP that has no words. (The
// lab, 2026-12-27, nine copies at once: two copies failed for good.) What is put off for longer
// than a lock can last ends the copy in the words by which the manager tries it again.
func TestSourceWaitsWhenSCPPutsAnOrderOff(t *testing.T) {
	const creating = "400:Virtual machine (web01) is creating snapshot. Please try again later."
	for name, c := range map[string]struct {
		path, how    string
		times, snaps int // refused so often; snapshots asked for in all
		held         bool
	}{
		"the lock":                    {"/backup-resources", creating, 4, 1, false},
		"the snapshot":                {"/snapshots", "later", 3, 4, false},
		"an error without words":      {"/backup-resources", "400:<attribute 'message' of 'exceptions.BaseException' objects>", 1, 2, false},
		"the lock, for far too long":  {"/backup-resources", creating, 1 << 30, 1, true},
		"the snapshot, for ever, too": {"/snapshots", "later", 1 << 30, 0, true},
	} {
		r := newRig(t)
		var mu sync.Mutex
		refused, snaps, waits, clock := 0, 0, []string{}, time.Now()
		r.f.Lose = func(method, path string) string {
			if method == "POST" && strings.HasSuffix(path, "/snapshots") {
				snaps++
			}
			if method == "POST" && strings.HasSuffix(path, c.path) && refused < c.times {
				refused++
				return c.how
			}
			return ""
		}
		o := scp.SourceOptions{LockSeconds: 300, BusyWait: time.Minute, Final: true, Waits: func(what string) { waits = append(waits, what) },
			Now: func() time.Time { mu.Lock(); defer mu.Unlock(); clock = clock.Add(5 * time.Second); return clock }}
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(o))
		if c.held {
			if err == nil || !transfer.IsHeld(err.Error()) {
				t.Errorf("%s: %v", name, err)
			}
		} else if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		} else if err := s.Close(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if st := r.f.Backup(r.vm); st.Locked || len(st.Snapshots) != 0 {
			t.Errorf("%s: after the copy: %+v", name, st)
		}
		if c.snaps > 0 && snaps != c.snaps {
			t.Errorf("%s: %d snapshots were asked for, want %d", name, snaps, c.snaps)
		}
		if said := strings.Join(waits, "; "); strings.Contains(said, "SCP to be done with something else on this VM") != strings.Contains(c.how, "ater") {
			t.Errorf("%s: it said %q", name, said)
		}
	}
}

// The lock ran out while SCP did not answer. The platform opens a port only for
// a VM that is locked: it is locked again, and the copy comes to its other disk.
func TestSourceLocksTheVMAgain(t *testing.T) {
	r := newDisks(t, 2)
	s, err := r.open(scp.SourceOptions{LockSeconds: 3, PortWait: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r.f.EndLock(r.vm)
	for _, d := range s.Disks {
		if err := readDisk(d); err != nil {
			t.Error(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if st := r.f.Backup(r.vm); st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
		t.Errorf("after the copy: %+v", st)
	}
}

// An answer that does not say how far it reaches ends the list of areas. What is
// behind it is not known to be unwritten: it is read.
func TestChangedAreasThatEndEarly(t *testing.T) {
	r := newRig(t)
	r.f.SetTracking(r.vm, true)
	snap := r.f.AddSnapshot(r.vm, "a state")
	r.f.AreaWindow(1 << 20)
	for _, c := range []struct {
		stop int64
		want []scp.Area
	}{
		{0, []scp.Area{{Start: 0, Length: diskBytes}}},
		{1 << 20, []scp.Area{{Start: 0, Length: 65536}, {Start: 1 << 20, Length: 63 << 20}}},
		{2 << 20, []scp.Area{{Start: 0, Length: 65536}, {Start: 1 << 20, Length: 63 << 20}}},
		{5 << 20, []scp.Area{{Start: 0, Length: 65536}, {Start: 1 << 20, Length: 1 << 20}, {Start: 5 << 20, Length: 59 << 20}}},
		{diskBytes, []scp.Area{{Start: 0, Length: 65536}, {Start: 1 << 20, Length: 1 << 20}}},
	} {
		r.f.AreaStop(c.stop)
		got, err := r.c.ChangedAreas(context.Background(), r.vm, "ide0", snap, "", diskBytes)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("answers that say nothing from %d on: %v, %v", c.stop, got, err)
		}
	}
}

// SCP's answer to the order to shut the source down is lost, or an error of its
// own: whether the VM goes off says what became of the order, and one that did
// not reach SCP is given again.
func TestShutDownThatSCPDidNotTellOf(t *testing.T) {
	for _, how := range []string{"done-cut", "done-502", "cut", "500"} {
		r, orders := newRig(t), 0
		if how == "500" {
			r.f.FailStops = 1
		}
		r.f.Lose = func(method, path string) string {
			if method == "POST" && strings.HasSuffix(path, "/stop") {
				if orders++; orders <= 2 && how != "500" {
					return how
				}
			}
			return ""
		}
		err := r.c.ShutDown(context.Background(), r.vm, 5*time.Second) // asked again after a fifth, after a refusal after a fifth of that
		s, _ := r.c.Server(context.Background(), r.vm)
		if err != nil || !s.Off() {
			t.Errorf("%s: %v, off %v, after %d orders", how, err, s.Off(), orders)
		}
	}
	// SCP's own no is one at once.
	r := newRig(t)
	r.f.Lose = func(method, path string) string {
		if method == "POST" {
			return "403"
		}
		return ""
	}
	if err := r.c.ShutDown(context.Background(), r.vm, time.Hour); err == nil || scp.Unsure(err) || !errors.As(err, new(platform.NotAsked)) {
		t.Errorf("refused: %v", err)
	}
}

// What a VM does stands in its record, where SCP measures it at all.
func TestLoadOfAVM(t *testing.T) {
	r := newRig(t)
	if l, err := r.c.Load(context.Background(), r.vm); err != nil || l != (platform.Load{CPUs: -1, Of: 2, Writes: -1}) {
		t.Errorf("%+v, %v", l, err)
	}
	r.f.SetLoad("web01", 0.25, 42)
	if l, err := r.c.Load(context.Background(), r.vm); err != nil || l != (platform.Load{CPUs: 0.5, Of: 2, Writes: 42}) {
		t.Errorf("%+v, %v", l, err)
	}
}

// The answers to the edit that takes a VM's cards off the network are lost: the
// VM's record says whether it was made. While SCP does not say that either, the
// cards count as off.
func TestCardsThatSCPDidNotTellOf(t *testing.T) {
	defer scp.TaskUnread(50 * time.Millisecond)()
	for _, c := range []struct {
		how   string
		away  bool // SCP does not answer after that
		cards int
		fails bool
	}{
		{"done-cut", false, 1, false},
		{"done-502", false, 1, false},
		{"cut", false, 0, true},
		{"done-cut", true, 1, true},
	} {
		r, away := newRig(t), int32(0)
		r.f.Lose = func(method, path string) string {
			if method == "PUT" {
				if c.away {
					atomic.StoreInt32(&away, 1)
				}
				return c.how
			}
			if atomic.LoadInt32(&away) == 1 {
				return "cut"
			}
			return ""
		}
		was, _, err := r.c.SetCardsConnected(context.Background(), r.vm, false, nil)
		if len(was) != c.cards || (err != nil) != c.fails {
			t.Errorf("%+v: %v, %v", c, was, err)
		}
	}
}

// SCP does not start a VM whose CD drive holds an image that is gone, and says nothing of it:
// the error names the drive and what to do. Of a VM without one it says what SCP said.
func TestStartOfAVMWhoseDiscIsGone(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if err := r.c.Stop(ctx, r.vm, true); err != nil {
		t.Fatal(err)
	}
	r.f.PutISO(r.vm, "ds1:iso/setup-2019.iso")
	if err := r.c.Start(ctx, r.vm); err != nil {
		t.Errorf("an image that is there: %v", err)
	}
	if err := r.c.Stop(ctx, r.vm, true); err != nil {
		t.Fatal(err)
	}
	r.f.GoneISO = "setup-2019"
	err := r.c.Start(ctx, r.vm)
	if err == nil || !strings.Contains(err.Error(), "its CD drive holds the image setup-2019.iso") || !strings.Contains(err.Error(), "Take it out of the drive") {
		t.Errorf("an image that is gone: %v", err)
	}
	r.f.PutISO(r.vm, "")
	if err := r.c.Start(ctx, r.vm); err != nil {
		t.Errorf("an empty drive: %v", err)
	}
}
