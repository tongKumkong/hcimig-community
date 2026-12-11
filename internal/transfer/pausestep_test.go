package transfer

import (
	"io"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// Q2, the lab, release 144: a copy the manager paused was recorded on the
// new VM as "disk.write FAILED after 20m24s". The source closed the
// connection before the new VM had its own "drop": it saw a broken
// connection. Now the source says why first (SayStop), and both ends
// record the step as paused, at info level.
func TestPausedCopyIsRecordedAsPaused(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 16<<20, 7)
	fd, err := OpenImage(s0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	slow := &slowDisk{FileDisk: fd}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 16<<20)
	defer t0.Close()
	r := &Receiver{Disks: []TargetDisk{t0}}
	snd, rcv, _ := pair(t, "secret", "secret")
	rl := trace.New(trace.Options{Role: "receiver", Stderr: io.Discard})
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.ServeLogged(rcv, rl) }()
	var stopped int32
	go func() {
		for atomic.LoadInt32(&slow.reads) < 8 {
			time.Sleep(5 * time.Millisecond)
		}
		// Only the source acts (as when the manager's pause reaches it
		// first): it tells the new VM, then closes.
		atomic.StoreInt32(&stopped, 1)
		SayStop(snd, true)
		snd.Close()
	}()
	sl := trace.New(trace.Options{Stderr: io.Discard})
	yes := func() bool { return atomic.LoadInt32(&stopped) != 0 }
	_, err = Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{slow}, SendOptions{BlockSize: 64 << 10, Workers: 1, Trace: sl, Stopped: yes, Paused: yes})
	<-done
	if err == nil {
		t.Fatal("the paused copy ended without an error to its caller")
	}
	for name, l := range map[string]*trace.Logger{"source": sl, "new VM": rl} {
		ended := false
		for _, e := range l.Recent(200) {
			if e.Ph == trace.PhFail || e.Level == trace.Error {
				t.Errorf("%s: %s recorded as %s / %s: %s %s", name, e.Step, e.Ph, e.Level, e.Msg, e.Err)
			}
			if (e.Step == "disk.send" || e.Step == "disk.write") && e.Ph == trace.PhSkip {
				ended = true
				if !strings.Contains(e.Msg+e.Err, "paused by the manager") {
					t.Errorf("%s: %s ended with %q %q, not as paused", name, e.Step, e.Msg, e.Err)
				}
			}
		}
		if !ended {
			t.Errorf("%s: its copy step did not end as paused", name)
		}
	}
}

// A person's pause of the copy: both ends say paused by the operator. A
// receiver that does not know that word takes it as a stop.
func TestPersonPausedCopyIsRecordedAsPaused(t *testing.T) {
	dir := t.TempDir()
	s0 := mkImage(t, dir, "s0.img", 16<<20, 7)
	fd, err := OpenImage(s0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	slow := &slowDisk{FileDisk: fd}
	t0, _ := OpenImageTarget(filepath.Join(dir, "t0.img"), 16<<20)
	defer t0.Close()
	r := &Receiver{Disks: []TargetDisk{t0}}
	snd, rcv, _ := pair(t, "secret", "secret")
	rl := trace.New(trace.Options{Role: "receiver", Stderr: io.Discard})
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.ServeLogged(rcv, rl) }()
	var stopped int32
	go func() {
		for atomic.LoadInt32(&slow.reads) < 8 {
			time.Sleep(5 * time.Millisecond)
		}
		atomic.StoreInt32(&stopped, 1)
		SayStopAs(snd, PersonPausedStep)
		snd.Close()
	}()
	sl := trace.New(trace.Options{Stderr: io.Discard})
	yes := func() bool { return atomic.LoadInt32(&stopped) != 0 }
	no := func() bool { return false }
	_, err = Send(snd, &inventory.Machine{Hostname: "x"}, []SourceDisk{slow}, SendOptions{BlockSize: 64 << 10, Workers: 1, Trace: sl, Stopped: yes, Paused: no, PersonPaused: yes})
	<-done
	if err == nil {
		t.Fatal("the paused copy ended without an error to its caller")
	}
	for name, l := range map[string]*trace.Logger{"source": sl, "new VM": rl} {
		ended := false
		for _, e := range l.Recent(200) {
			if e.Ph == trace.PhFail || e.Level == trace.Error {
				t.Errorf("%s: %s recorded as %s / %s: %s %s", name, e.Step, e.Ph, e.Level, e.Msg, e.Err)
			}
			if (e.Step == "disk.send" || e.Step == "disk.write") && e.Ph == trace.PhSkip {
				ended = true
				if !strings.Contains(e.Msg+e.Err, "paused by the operator") || strings.Contains(e.Msg+e.Err, "stopped") {
					t.Errorf("%s: %s ended with %q %q, not as paused by the operator", name, e.Step, e.Msg, e.Err)
				}
			}
		}
		if !ended {
			t.Errorf("%s: its copy step did not end as paused", name)
		}
	}
}
