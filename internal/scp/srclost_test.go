package scp_test

// What becomes of a copy when SCP does what it was asked to and its answer is
// lost, or when it does not answer for a while.

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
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
	if err := r.c.ShutDown(context.Background(), r.vm, time.Hour); err == nil || scp.Unsure(err) {
		t.Errorf("refused: %v", err)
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
