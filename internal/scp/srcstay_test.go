package scp_test

// The source side of an SCP that is overloaded (6.12, 2026-12-25): it carries out
// a copy's orders and does not end their tasks, answers an order with an error of
// its own, or begins one minutes later.

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
)

const (
	putTracking = "PUT /janus/20180725/servers/"
	postSnap    = "POST /janus/20210725/servers/"
	delSnap     = "DELETE /janus/20180725/servers/"
	backupRes   = "/janus/20180725/backup-resources"
)

// orders are the calls that change something, in the order SCP got them.
func orders(f *scptest.Fake) (out []string) {
	for _, c := range f.Calls("") {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

// What SCP shows of the VM ends each order of a copy, whatever its task says, and
// each is given once: the removal of what an earlier copy left, the tracking, the
// snapshot, the lock, the port, and the way back.
func TestSourceWhoseTasksStay(t *testing.T) {
	for _, k := range [][2]string{{"waiting", ""}, {"500", ""}, {"failure", scptest.LogLost}, {"failure", ""}} {
		k := k
		t.Run(k[0]+k[1], func(t *testing.T) {
			r := newRig(t)
			r.f.AddSnapshot(r.vm, "hcimig-m0a0a0a0a-20261224-220000")
			r.f.TaskSays = func() (string, string) { return k[0], k[1] }
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // far less than a task is followed for
			defer cancel()
			s, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{EnableTracking: true, Owner: "0a0a0a0a"}))
			if err != nil {
				t.Fatal(err)
			}
			if st := r.f.Backup(r.vm); !st.Tracking || !st.Locked || st.Ports != 1 || len(st.Snapshots) != 1 || st.Snapshots[0] != s.SnapshotName() {
				t.Errorf("while open: %+v", st)
			}
			if !s.Enabled || s.Machine.Tracking == nil || !s.Machine.Tracking.Short {
				t.Errorf("tracking: %v, %+v", s.Enabled, s.Machine.Tracking)
			}
			p := make([]byte, 8)
			if _, err := s.Disks[0].ReadAt(p, 1<<20); err != nil || string(p) != "datadata" {
				t.Errorf("read: %q %v", p, err)
			}
			if err := s.Close(); err != nil {
				t.Error(err)
			}
			if st := r.f.Backup(r.vm); st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
				t.Errorf("at the end: %+v", st)
			}
			want := []string{delSnap, putTracking, postSnap, "POST " + backupRes, "POST " + backupRes + "/disk-resources", "DELETE " + backupRes + "/disk-resources/", "DELETE " + backupRes + "/", delSnap}
			got := orders(r.f)
			for i, w := range want {
				if len(got) != len(want) || !strings.HasPrefix(got[i], w) {
					t.Fatalf("ordered:\n%s", strings.Join(got, "\n"))
				}
			}
		})
	}
}

// The tracking counts as on when it is so for every disk the copy reads, not when
// SCP says so of the VM alone.
func TestTrackingIsOnForEveryDiskThatIsRead(t *testing.T) {
	r := newRig(t)
	r.f.AddDisk(r.vm, 64)
	r.f.NotTracked = "ide1"
	r.f.TaskSays = func() (string, string) { return "waiting", "" }
	ctx := scp.Optional(context.Background(), 100*time.Millisecond)
	if err := r.c.EnableTracking(ctx, r.vm, "ide0", "ide1"); err == nil {
		t.Error("taken as on although one of the disks is not recorded")
	}
	if err := r.c.EnableTracking(ctx, r.vm, "ide0"); err != nil {
		t.Errorf("the other disk is not read: %v", err)
	}
}

// SCP answers the order for the snapshot with an error of its own. What it did all
// the same is used; else it is asked again after a pause, a final copy at once and
// only once more. Its no is no silence.
func TestSourceSnapshotAnsweredWithAnError(t *testing.T) {
	for _, k := range []struct {
		name   string
		how    string
		times  int // how often it is answered so (-1: always)
		final  bool
		orders int
		opens  bool
		silent bool
	}{
		{"SCP made it", "done-500", 1, false, 1, true, false},
		{"SCP made it, final", "done-500", 1, true, 1, true, false},
		{"not made", "500", 1, false, 2, true, false},
		{"not made, final", "500", 1, true, 2, true, false},
		{"for a quarter of an hour", "500", 4, false, 5, true, false},
		{"for good", "500", -1, false, 6, false, true},
		{"for good, final", "500", -1, true, 2, false, true},
		{"a no", "500:The snapshot quota of the VM is insufficient.", -1, false, 2, false, false},
	} {
		k := k
		t.Run(k.name, func(t *testing.T) {
			r, asked := newRig(t), 0
			r.f.Lose = func(method, path string) string {
				if method != "POST" || !strings.HasSuffix(path, "/snapshots") {
					return ""
				}
				if asked++; k.times >= 0 && asked > k.times {
					return ""
				}
				return k.how
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			s, err := r.c.OpenSource(ctx, r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a", Final: k.final}))
			if (err == nil) != k.opens || asked != k.orders {
				t.Fatalf("%v after %d orders", err, asked)
			}
			if err != nil {
				if strings.Contains(err.Error(), "SCP did not answer") != k.silent || scp.Unanswered(err) != k.silent {
					t.Errorf("silent %v: %v", k.silent, err)
				}
			} else if err := s.Close(); err != nil {
				t.Error(err)
			}
			if st := r.f.Backup(r.vm); st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
				t.Errorf("at the end: %+v", st)
			}
		})
	}
}

// SCP takes the snapshot minutes after it answered the order with an error: that
// one is read, and no other is asked for.
func TestSourceSnapshotThatComesLate(t *testing.T) {
	r, asked := newRig(t), 0
	r.f.Lose = func(method, path string) string {
		if method == "POST" && strings.HasSuffix(path, "/snapshots") {
			asked++
			return "500"
		}
		return ""
	}
	o := r.opts(scp.SourceOptions{Owner: "0a0a0a0a", Now: func() time.Time { return time.Date(2026, 12, 25, 3, 0, 0, 0, time.UTC) }})
	const name = "hcimig-m0a0a0a0a-20261225-030000"
	o.Logf = func(f string, a ...interface{}) {
		if t.Logf(f, a...); strings.Contains(f, "it is looked for again in") {
			r.f.AddSnapshot(r.vm, name)
		}
	}
	s, err := r.c.OpenSource(context.Background(), r.vm, o)
	if err != nil || asked != 1 || s.SnapshotName() != name {
		t.Fatalf("%v after %d orders", err, asked)
	}
	if err := s.Close(); err != nil || len(r.f.Backup(r.vm).Snapshots) != 0 {
		t.Errorf("%v, on the VM: %v", err, r.f.Backup(r.vm).Snapshots)
	}
	if a := s.LookAgain(); len(a) != 0 {
		t.Errorf("SCP said that it is gone, and it is looked for again: %+v", a)
	}
}

// One that SCP was asked for and never showed may come after the copy: it is
// named for a later look, and that one removes it by its name.
func TestSourceSnapshotThatMayStillCome(t *testing.T) {
	r, asked := newRig(t), 0
	r.f.Lose = func(method, path string) string {
		if method == "POST" && strings.HasSuffix(path, "/snapshots") {
			if asked++; asked == 1 {
				return "500"
			}
		}
		return ""
	}
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a", Final: true}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	a := s.LookAgain()
	if len(a) != 1 || a[0].ID != "" || !strings.HasPrefix(a[0].Name, "hcimig-m0a0a0a0a-") {
		t.Fatalf("to be looked for once more: %+v", a)
	}
	r.f.AddSnapshot(r.vm, a[0].Name)
	r.f.AddSnapshot(r.vm, "before the update")
	if stay, err := r.c.RemoveLeft(context.Background(), r.vm, a); err != nil || len(stay) != 0 {
		t.Errorf("%v, stays: %v", err, stay)
	}
	if on := r.f.Backup(r.vm).Snapshots; len(on) != 1 || on[0] != "before the update" {
		t.Errorf("on the VM: %v", on)
	}
}

// A person stops the copy while its source is opened, after each of its orders in
// turn: nothing more is ordered of the VM, and what was ordered is taken back.
func TestSourceStoppedWhileItOpens(t *testing.T) {
	for _, says := range []string{"finish", "waiting"} {
		for at := int32(0); ; at++ {
			at := at // Stopped is still asked while the next round begins
			r, n, late := newRig(t), int32(0), ""
			r.f.TaskSays = func() (string, string) { return says, "" }
			r.f.Lose = func(method, path string) string {
				if method != "GET" {
					if method != "DELETE" && atomic.LoadInt32(&n) >= at {
						late += method + " " + path + "\n"
					}
					atomic.AddInt32(&n, 1)
				}
				return ""
			}
			o := r.opts(scp.SourceOptions{EnableTracking: true, Owner: "0a0a0a0a"})
			o.Stopped = func() bool { return atomic.LoadInt32(&n) >= at }
			s, err := r.c.OpenSource(context.Background(), r.vm, o)
			if err == nil { // stopped after its last order: the copy itself sees to that
				if s.Close(); at < 4 {
					t.Errorf("%s: opened although it was stopped after %d orders", says, at)
				}
				break
			}
			if !errors.Is(err, scp.ErrStopped) && !errors.Is(err, context.Canceled) {
				t.Errorf("%s, stopped after %d orders: %v", says, at, err)
			}
			if st := r.f.Backup(r.vm); late != "" || st.Locked || st.Ports != 0 || len(st.Snapshots) != 0 {
				t.Errorf("%s, stopped after %d orders: ordered\n%sleft: %+v", says, at, late, st)
			}
		}
	}
}

// SCP takes the removal of a snapshot, loses its task and does not carry it out,
// and its list is without the snapshot for a while: the snapshot's own record says
// that it is there, and it is removed once more. What only these looks say is
// named for a later one.
func TestSourceSnapshotThatTheListLeavesOut(t *testing.T) {
	defer scp.TaskUnread(50 * time.Millisecond)()
	r := newRig(t)
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
	if err != nil {
		t.Fatal(err)
	}
	r.f.TaskSays = func() (string, string) { return "500", "" }
	r.f.KeepSnaps, r.f.HideSnaps = 1, 1000
	if err := s.Close(); err != nil {
		t.Error(err)
	}
	if on, n := r.f.Backup(r.vm).Snapshots, len(r.f.Calls(delSnap)); len(on) != 0 || n != 2 {
		t.Errorf("on the VM: %v after %d removals", on, n)
	}
	if a := s.LookAgain(); len(a) != 1 || a[0].Name != s.SnapshotName() || a[0].ID == "" {
		t.Errorf("to be looked for once more: %+v", a)
	}
}

// A snapshot that somebody removed on the platform meanwhile is gone, although SCP
// refuses to remove it: one order, and nothing is said to be left.
func TestSourceSnapshotRemovedBySomebodyElse(t *testing.T) {
	r := newRig(t)
	s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
	if err != nil {
		t.Fatal(err)
	}
	r.f.RemoveSnapshots(r.vm)
	if err := s.Close(); err != nil || len(r.f.Calls(delSnap)) != 1 {
		t.Errorf("%v after %d removals", err, len(r.f.Calls(delSnap)))
	}
}

// Removals that SCP does not answer for: one it carried out is not asked for
// again, and beside one that may be under way there is no other.
func TestSourceRemovesOneSnapshotAtATime(t *testing.T) {
	for how, want := range map[string]int{"done-500": 3, "500": 3} { // two that were left and its own; or one of those, and its own twice
		r, asked := newRig(t), 0
		r.f.AddSnapshot(r.vm, "hcimig-m0a0a0a0a-20261224-210000")
		r.f.AddSnapshot(r.vm, "hcimig-m0a0a0a0a-20261224-220000")
		r.f.Lose = func(method, path string) string {
			if method == "DELETE" && strings.Contains(path, "/snapshots/") {
				asked++
				return how
			}
			return ""
		}
		s, err := r.c.OpenSource(context.Background(), r.vm, r.opts(scp.SourceOptions{Owner: "0a0a0a0a"}))
		if err != nil {
			t.Fatalf("%s: %v", how, err)
		}
		err = s.Close()
		var le *inventory.LeftError
		on := r.f.Backup(r.vm).Snapshots
		if how == "done-500" && (err != nil || len(on) != 0) || how == "500" && (!errors.As(err, &le) || len(le.Left) != 1 || le.Left[0].Name != s.SnapshotName() || len(on) != 3) {
			t.Errorf("%s: %v, on the VM: %v", how, err, on)
		}
		if asked != want {
			t.Errorf("%s: %d removals were asked for", how, asked)
		}
	}
}
