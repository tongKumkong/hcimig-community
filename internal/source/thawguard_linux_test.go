package source

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain: started as the thaw guard (freezeAll starts this program), it is
// one that notes what it would do and touches no real file system.
func TestMain(mt *testing.M) {
	if dir := os.Getenv("HCIMIG_TEST_PAUSE"); dir != "" && len(os.Args) > 1 && os.Args[1] == "thaw-guard" {
		fakePause(dir)
		if d, err := time.ParseDuration(os.Getenv("HCIMIG_TEST_GUARD_SLOW")); err == nil {
			time.Sleep(d) // its start takes long
		}
		ThawGuard(os.Args[2:])
		return
	}
	os.Exit(mt.Run())
}

func fakePause(dir string) {
	pausedList = func() string { return filepath.Join(dir, "paused") }
	guardStop = 700 * time.Millisecond
	fsCall = func(m string, req uintptr) error {
		f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(f, "%s %s\n", map[uintptr]string{fiFreeze: "freeze", fiThaw: "thaw"}[req], m)
		return nil
	}
}

type pauseRig struct {
	t   *testing.T
	dir string
}

func newPauseRig(t *testing.T) *pauseRig {
	dir := t.TempDir()
	t.Setenv("HCIMIG_TEST_PAUSE", dir)
	list, call, names, stop := pausedList, fsCall, pausable, guardStop
	fakePause(dir)
	pausable = func() []string { return []string{"/srv/a b", "/var", "/"} }
	t.Cleanup(func() { pausedList, fsCall, pausable, guardStop = list, call, names, stop })
	return &pauseRig{t, dir}
}

// calls: what was frozen and thawed since the last look.
func (r *pauseRig) calls() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "calls"))
	os.Remove(filepath.Join(r.dir, "calls"))
	return strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", ", ")
}

func (r *pauseRig) listed() bool {
	_, err := os.Stat(filepath.Join(r.dir, "paused"))
	return err == nil
}

// guard starts one as the agent does, with the list of what is paused.
func (r *pauseRig) guard() (g *exec.Cmd, pipe io.Closer, done chan struct{}) {
	r.t.Helper()
	list := notePaused(pausable())
	if list == nil {
		r.t.Fatal("the list of what is paused was not written")
	}
	defer list.Close()
	g = exec.Command(os.Args[0], append([]string{"thaw-guard", "60"}, pausable()...)...)
	in, err := g.StdinPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	ready := make(guardReady, 1)
	g.Stdout, g.ExtraFiles = ready, []*os.File{list}
	if err := g.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { g.Process.Kill() })
	<-ready
	done = make(chan struct{})
	go func() { g.Wait(); close(done) }()
	return g, in, done
}

func ended(done chan struct{}, within time.Duration) bool {
	select {
	case <-done:
		return true
	case <-time.After(within):
		return false
	}
}

const allGoOn = "thaw /, thaw /var, thaw /srv/a b"

// The agent dies and systemd ends the rest of its service: every file system
// goes on all the same. Until 2026-12-24 the guard ended with the service.
func TestTheGuardOutlivesTheEndOfItsService(t *testing.T) {
	r := newPauseRig(t)
	g, pipe, done := r.guard()
	g.Process.Signal(syscall.SIGTERM)
	if ended(done, 200*time.Millisecond) {
		t.Fatalf("ended by the end of its service, having done: %q", r.calls())
	}
	if got := r.calls(); got != "" {
		t.Fatalf("the writes went on while the agent still held them: %s", got)
	}
	pipe.Close() // the agent lets go, or is dead
	g.Process.Signal(syscall.SIGTERM)
	if !ended(done, 5*time.Second) {
		t.Fatal("the guard stays though the agent is gone")
	}
	if got := r.calls(); got != allGoOn || r.listed() {
		t.Fatalf("done: %q (want %q), list left: %v", got, allGoOn, r.listed())
	}
	// Told to end while the agent hangs: not longer than guardStop.
	g, _, done = r.guard()
	g.Process.Signal(syscall.SIGTERM)
	if !ended(done, 5*time.Second) || r.calls() != allGoOn {
		t.Fatal("the writes stay paused after the service was told to stop")
	}
}

// The agent and its guard were killed together: the agent's next start lets
// the writes go on. Not while the guard of an agent that runs is there.
func TestTheNextStartLetsPausedWritesGoOn(t *testing.T) {
	r := newPauseRig(t)
	if got := ThawLeft(); got != nil || r.calls() != "" {
		t.Fatalf("nothing was paused, and something was thawed: %v", got)
	}
	g, _, done := r.guard()
	if got := ThawLeft(); got != nil || r.calls() != "" || !r.listed() {
		t.Fatalf("a pause that holds was ended by another start of the program: %v", got)
	}
	if f := notePaused([]string{"/"}); f != nil {
		t.Fatal("a second agent wrote over the list of the first")
	}
	g.Process.Kill()
	<-done
	if got := strings.Join(ThawLeft(), "|"); got != "/|/var|/srv/a b" || r.calls() != allGoOn || r.listed() {
		t.Fatalf("thawed %q, list left: %v", got, r.listed())
	}
}

// A pause from its beginning to its end, and one whose guard does not come.
func TestNothingIsPausedBeforeTheGuardIsThere(t *testing.T) {
	r := newPauseRig(t)
	o := &Options{}
	thaw, held, err := freezeAll(o)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.calls(); got != "freeze /srv/a b, freeze /var, freeze /" || held() != nil || !r.listed() {
		t.Fatalf("paused: %q, held %v, listed %v", got, held(), r.listed())
	}
	thaw()
	if got := r.calls(); !strings.HasPrefix(got, allGoOn) || r.listed() {
		t.Fatalf("let go: %q, list left: %v", got, r.listed())
	}
}

// On a machine whose storage is loaded the start of the guard takes long. It is
// waited for, and nothing is paused before it is there.
func TestThePauseWaitsForItsGuard(t *testing.T) {
	r := newPauseRig(t)
	t.Setenv("HCIMIG_TEST_GUARD_SLOW", "600ms")
	defer func(a, b time.Duration) { guardStart, guardLate = a, b }(guardStart, guardLate)
	guardStart, guardLate = 20*time.Second, 100*time.Millisecond
	said := ""
	o := &Options{Logf: func(f string, a ...interface{}) { said += fmt.Sprintf(f, a...) + "\n" }}
	thaw, held, err := freezeAll(o)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.calls(); got != "freeze /srv/a b, freeze /var, freeze /" || held() != nil || !strings.Contains(said, "the thaw guard is not there yet") {
		t.Errorf("paused: %q, held %v, said:\n%s", got, held(), said)
	}
	thaw()
	r.calls()
	for what, stop := range map[string]func(){
		"it does not come":                func() { guardStart = 300 * time.Millisecond },
		"the copy is stopped by a person": func() { o.Stopped = func() bool { return true } },
	} {
		guardStart, o.Stopped = 20*time.Second, nil
		stop()
		if _, _, err := freezeAll(o); err == nil || !strings.Contains(err.Error(), "nothing was paused") {
			t.Errorf("%s: %v", what, err)
		}
		if got := r.calls(); strings.Contains(got, "freeze") {
			t.Errorf("%s, and it was paused: %s", what, got)
		}
	}
}
