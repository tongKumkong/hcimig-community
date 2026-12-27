package transfer

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

const overDisk = 4 << 20

// overVM is a new VM with one disk, and the state of a source that is copied
// to it as copy number pass.
type overVM struct {
	t *testing.T
	r *Receiver
	d *memTarget
}

func newOverVM(t *testing.T) *overVM {
	d := &memTarget{name: "/dev/vda", data: make([]byte, overDisk)}
	return &overVM{t, &Receiver{Disks: []TargetDisk{d}}, d}
}

func (v *overVM) copy(pass int, state string, o SendOptions) error {
	src := &memSource{data: make([]byte, overDisk)}
	src.write(0, bytes.Repeat([]byte(state), overDisk/len(state)))
	o.Pass, o.BlockSize, o.Workers = pass, 256<<10, 2
	_, err := memPass(v.t, v.r, []SourceDisk{src.open("sda", 0, nil, "s"+state)}, o)
	return err
}

func (v *overVM) holds(state string) {
	v.t.Helper()
	if got := v.d.snapshot(); !bytes.Equal(got, bytes.Repeat([]byte(state), overDisk/len(state))) {
		v.t.Fatalf("the new VM does not hold %q: %q...", state, got[:8])
	}
}

// hello begins a session of copy number pass and says no more; answer is what
// the new VM said, over is closed when its side has ended.
func (v *overVM) hello(pass int) (snd *proto.Conn, answer chan Msg, over chan struct{}) {
	v.t.Helper()
	snd, rcv, err := pair(v.t, "secret", "secret")
	if err != nil {
		v.t.Fatal(err)
	}
	v.t.Cleanup(func() { snd.Close() }) // held until then: a connection nobody holds is closed by the garbage collector, in the middle of a test
	over, answer = make(chan struct{}), make(chan Msg, 1)
	go func() { defer close(over); defer rcv.Close(); v.r.Serve(rcv) }()
	m := &inventory.Machine{Hostname: "t", OS: "test", Firmware: "bios", Disks: []inventory.Disk{{Name: "sda", Size: overDisk}}}
	if err := snd.WriteJSON(Msg{Op: "hello", Version: proto.Version, Machine: m, BlockSize: 256 << 10, Pass: pass}); err != nil {
		v.t.Fatal(err)
	}
	go func() {
		var a Msg
		snd.ReadJSON(&a)
		answer <- a
		if a.Op == "error" {
			snd.Close() // as a sender does that was refused
		}
	}()
	return snd, answer, over
}

// The lab, release 184: a source was set back to a snapshot with its memory
// after two copies. Its agent went on with the first one, and the older state
// was written over what the second had brought; the migration still counted as
// copied.
func TestACopyThatIsOverWritesNothing(t *testing.T) {
	v := newOverVM(t)
	for pass, state := range []string{1: "old.", 2: "new."} {
		if pass == 0 {
			continue
		}
		if err := v.copy(pass, state, SendOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	was := v.r.Status()
	seal := v.r.currentSeal()
	for _, pass := range []int{1, 2} { // the first one, and the last one after its end
		err := v.copy(pass, "old.", SendOptions{})
		if err == nil || !IsNotOrdered(err.Error()) || !IsFinal(err) {
			t.Fatalf("copy %d, which was over: %v", pass, err)
		}
		v.holds("new.")
	}
	if s := v.r.Status(); s.Passes != was.Passes || s.Written != was.Written || s.Phase != "idle" || s.LastError != "" || v.r.currentSeal() != seal {
		t.Fatalf("a refused session left a trace: %+v, before it %+v", s, was)
	}
	// The next one that the manager orders is taken, also before the manager
	// said so here; and so is a sender that says no number.
	if err := v.copy(3, "next", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	v.holds("next")
	if err := v.copy(0, "none", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	v.holds("none")
}

// A copy goes on after its connection broke, whatever was lost with it: also
// the answer to its last word.
func TestACopyWhoseAnswerWasLostGoesOn(t *testing.T) {
	v := newOverVM(t)
	v.d.cutIn = 3
	if err := v.copy(4, "one.", SendOptions{}); err == nil {
		t.Fatal("the connection was not cut")
	}
	snd, answer, over := v.hello(4)
	if a := <-answer; a.Op != "hello_ok" {
		t.Fatalf("%+v", a)
	}
	snd.WriteJSON(Msg{Op: "finish"})
	var done Msg
	if err := snd.ReadJSON(&done); err != nil || done.Op != "done" {
		t.Fatalf("%v %+v", err, done)
	}
	snd.Close() // it did not say that it has read this (an older sender, or it was lost)
	<-over
	if err := v.copy(4, "one.", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	v.holds("one.")
}

// The manager's word counts more than what the new VM saw: after a restart it
// knows nothing itself, and a number is used again after a source refused the
// order that had it.
func TestTheManagersWordOnCopiesThatAreOver(t *testing.T) {
	v := newOverVM(t)
	v.r.SetOver("j", 7)
	if err := v.copy(7, "old.", SendOptions{}); err == nil || !IsNotOrdered(err.Error()) {
		t.Fatalf("copy 7: %v", err)
	}
	v.holds("\x00")
	v.r.SetOver("j", 5) // a manager put back from an older copy of its data
	v.r.ForJob("j")
	if err := v.copy(6, "new.", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	v.r.SetOver("j", 5) // it has not heard yet that this one ended
	if err := v.copy(6, "old.", SendOptions{}); err == nil {
		t.Fatal("copy 6 was taken after its end")
	}
	v.holds("new.")
	v.r.ForJob("another")
	if err := v.copy(1, "its.", SendOptions{}); err != nil {
		t.Fatalf("the first copy of another migration: %v", err)
	}
	v.holds("its.")
}

// A session that runs is ended when its copy is over: by a later copy, which
// does not wait for it, or by the manager. One of the same copy that waits for
// it (a clone of the source, made while it was copied) is not taken after it.
func TestTheSessionOfACopyThatIsOverEnds(t *testing.T) {
	defer func(d time.Duration) { deadAfter = d }(deadAfter)
	deadAfter = time.Minute // not because it is silent
	ends := func(what string, over chan struct{}) {
		t.Helper()
		select {
		case <-over:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the session goes on", what)
		}
	}
	v := newOverVM(t)
	_, answer, over := v.hello(1)
	if a := <-answer; a.Op != "hello_ok" {
		t.Fatalf("%+v", a)
	}
	if err := v.copy(2, "new.", SendOptions{}); err != nil {
		t.Fatal(err)
	}
	ends("a later copy began", over)

	_, answer, over = v.hello(3)
	if a := <-answer; a.Op != "hello_ok" {
		t.Fatalf("%+v", a)
	}
	_, clone, cloneOver := v.hello(3)
	time.Sleep(50 * time.Millisecond) // it waits for its turn
	v.r.setStatus(func(s *Status) { s.Phase = "finalizing" })
	v.r.SetOver("j", 3)
	select {
	case <-over:
		t.Fatal("ended while the guest was adapted")
	case <-time.After(50 * time.Millisecond):
	}
	v.r.setStatus(func(s *Status) { s.Phase = "syncing" })
	v.r.SetOver("j", 3)
	ends("the manager said that it is over", over)
	if a := <-clone; a.Op != "error" || !IsNotOrdered(a.Error) {
		t.Fatalf("the clone: %+v", a)
	}
	ends("the clone was refused", cloneOver)
	v.holds("new.")
}

// A final copy whose answer was lost gets it again, under the number of the
// next try too; and an older source, which tries twenty times, makes one
// warning.
func TestRefusalsAndTheAnswerOfAFinalCopy(t *testing.T) {
	v := newOverVM(t)
	runs := 0
	v.r.Finalize = func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { runs++; return "", nil }
	final := SendOptions{Final: true, FinalID: "f1"}
	if err := v.copy(5, "new.", final); err != nil {
		t.Fatal(err)
	}
	final.ResumeFinal = true
	if err := v.copy(6, "new.", final); err != nil || runs != 1 {
		t.Fatalf("%v, adapted %d times", err, runs)
	}
	warns := 0
	tl := trace.New(trace.Options{Stderr: io.Discard}).With("j", 0)
	for i := 0; i < 3; i++ {
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		snd.WriteJSON(Msg{Op: "hello", Version: proto.Version, Pass: 5})
		go func() { var a Msg; snd.ReadJSON(&a); snd.Close() }()
		if _, err := v.r.ServeLogged(rcv, tl); err == nil || !IsNotOrdered(err.Error()) {
			t.Fatal(err)
		}
	}
	for _, e := range tl.Recent(1000) {
		if e.Level == trace.Warn && strings.Contains(e.Msg, "did not order") {
			warns++
			if e.Pass != 5 {
				t.Errorf("said of copy %d", e.Pass)
			}
		}
	}
	if warns != 1 {
		t.Errorf("%d warnings", warns)
	}
}
