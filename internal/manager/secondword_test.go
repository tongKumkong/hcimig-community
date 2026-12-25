package manager

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// A Windows agent says "off the network in ten seconds", disables its cards, looks
// for some seconds whether they are off, and says so when they are not. The new VM
// is started ten seconds after the first word: the second comes while the platform
// is asked to start it, or later. The manager cannot reach this source's address.
func secondWordRig(t *testing.T, set func(r *goneRig)) *goneRig {
	r := newGoneRig(t, "windows", func(j *Job, src *Node) {
		j.SourceAfter, j.ShutdownSrc, j.AnswerBefore, src.Secret = "disconnect", false, nil, "s"
	})
	set(r)
	r.cut("")
	r.fetches()
	r.removes("requested")
	return r
}

// removes: the agent's report that it removed itself, with its word on its machine.
func (r *goneRig) removes(shutdown string) {
	if err := r.m.report("src", "s", &Report{Job: "j", Uninstall: &UninstallResult{State: "removed", Then: "disconnect", Shutdown: shutdown}}); err != nil {
		r.t.Error(err)
	}
}

func (r *goneRig) stillOn() {
	r.removes("failed: 1 network card(s) of this machine are still enabled after they were told to be disabled")
}

// hookSilent: the hook before the start gives no answer.
func (r *goneRig) hookSilent() {
	r.m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: "hook.example", Set: time.Now()}}}
}

// bothTold: both machines are at work, and a person hears of it.
func (r *goneRig) bothTold() {
	r.t.Helper()
	r.want("done", "switch; start", "the source could not be taken off the network", "take it off the network yourself")
	x := r.row(rowSource)
	r.see(func() {
		if c := r.j.Check; x.State != rowLook || !strings.Contains(x.Text, "could not") || c.State != checkLook {
			r.t.Fatalf("the machine counts as %q, its source: %+v\n%s", c.State, x, strings.Join(r.j.Log, "\n"))
		}
	})
}

func TestCardsStillEnabledWhileTheNewVMIsStarted(t *testing.T) {
	r := secondWordRig(t, func(r *goneRig) { r.d.onStart = r.stillOn })
	r.ended()
	r.bothTold()
}

func TestCardsStillEnabledAfterTheNewVMWasStarted(t *testing.T) {
	r := secondWordRig(t, func(*goneRig) {})
	r.ended()
	if x := r.row(rowSource); x.Text != "" {
		t.Fatalf("before the second word: %+v", x)
	}
	r.stillOn()
	r.bothTold()
}

// While the customer's hook is asked, the new VM is not started yet.
func TestCardsStillEnabledBeforeTheNewVMIsStarted(t *testing.T) {
	h := newHookSrv(t)
	h.set(200, "", 100*time.Millisecond)
	r := secondWordRig(t, func(r *goneRig) {
		r.see(func() {
			r.m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: "hook.example", Fingerprint: h.fp(), Set: time.Now()}}}
			r.m.secretSet(hookSecretName("global", hookStart, "url"), h.URL)
		})
	})
	r.wait("the hook is asked", func() bool { return len(h.calls()) == 1 })
	r.stillOn()
	r.held("failed", "the source could not be taken off the network")
}

// The platform refuses the start, and is not asked again once the source has said that
// it stays on. The new VM may run all the same: a person who gives up has the
// platform asked first.
func TestCardsStillEnabledWhileThePlatformRefusesTheStart(t *testing.T) {
	r := secondWordRig(t, func(r *goneRig) {
		r.d.startErr = []error{errors.New("not enough memory on any node")}
		r.d.onStart = r.stillOn
	})
	r.ended()
	r.want("failed", "switch; start", "the source could not be taken off the network", "not enough memory")
	r.see(func() {
		if h := r.j.SourceHold; h == nil || h.Why != "failed" || r.j.StartRefused == "" {
			t.Fatalf("%+v, refused %q", h, r.j.StartRefused)
		}
	})
	r.d.onStart = nil
	if err := r.m.Action("j", "boot", "anyway"); err != nil {
		t.Fatal(err)
	}
	r.want("done", "switch; start; switch; start")
}

// The cutover waits for something else by then, its hook or a platform that did not
// start the new VM. A person who goes on from there was asked about that alone: it
// waits for its source first, and says so.
func TestCardsStillEnabledWhileTheCutoverWaits(t *testing.T) {
	for _, step := range []string{"hook.before-start", "power.dest-on"} {
		t.Run(step, func(t *testing.T) {
			r := secondWordRig(t, func(r *goneRig) {
				if step == "power.dest-on" {
					no := errors.New("not enough memory on any node")
					r.d.startErr = []error{no, no, no, no, no, no}
				} else {
					r.hookSilent()
				}
			})
			r.ended()
			r.see(func() {
				if !cutoverHeld(r.j) || r.j.SourceHold != nil || r.j.FailedStep != step {
					t.Fatalf("not the case that is meant: %s at %s, %+v", r.j.State, r.j.FailedStep, r.j.SourceHold)
				}
			})
			n := r.started()
			r.stillOn()
			r.see(func() {
				if h := r.j.SourceHold; h == nil || h.Why != "failed" || r.j.FailedStep != "power.source-off" || strings.Contains(r.j.Detail, "stays off") {
					t.Fatalf("it does not wait for its source: %+v at %s: %s", h, r.j.FailedStep, r.j.Detail)
				}
			})
			if step == "power.dest-on" {
				return
			}
			// From a page that is out of date: a word on the hook, not on the source.
			if err := r.m.Action("j", "boot", "without-hook"); err == nil || r.started() != n || r.j.SourceHold == nil {
				t.Fatalf("it counts as a word on the source: %v, started %d times, %+v", err, r.started()-n, r.j.SourceHold)
			}
		})
	}
}

// A person has the new VM started without the hook, and the word comes while the
// platform does that.
func TestCardsStillEnabledWhileAPersonStartsTheNewVM(t *testing.T) {
	r := secondWordRig(t, (*goneRig).hookSilent)
	r.ended()
	r.d.onStart = r.stillOn
	if err := r.m.Action("j", "boot", "without-hook"); err != nil {
		t.Fatal(err)
	}
	if x := r.row(rowSource); r.j.State != "done" || x.State != rowLook || !strings.Contains(x.Text, "could not") {
		t.Fatalf("%s, its source: %+v", r.j.State, x)
	}
}

// An agent whose first word comes only while the new VM is started.
func TestTheFirstWordComesWhileTheNewVMIsStarted(t *testing.T) {
	r := newGoneRig(t, "linux", func(j *Job, _ *Node) { j.AnswerBefore = nil })
	r.d.onStart = func() { r.says(true, 0) }
	r.cut("")
	r.fetches()
	r.ended()
	r.want("done", "switch; start", "said so after the new VM was started")
	if x := r.row(rowSource); x.State != rowChecked {
		t.Fatalf("the check's row on the source: %+v", x)
	}
}
