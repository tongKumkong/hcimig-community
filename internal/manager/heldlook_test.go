package manager

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// heldAfterOff: a machine whose source went off (or off the network) after its final
// copy, as its platform's reader said, and whose new VM waits for a person: its hook
// did not agree, or its platform did not start it. look: what the reader says of the
// source from now on.
func heldAfterOff(t *testing.T, after, by string, look func() *SourceLook) *goneRig {
	t.Helper()
	old, wait := startAgain, srcLookWait
	startAgain, srcLookWait = nil, 200*time.Millisecond
	t.Cleanup(func() { startAgain, srcLookWait = old, wait })
	r := newGoneRig(t, "vmware", func(j *Job, src *Node) {
		src.Knows, src.VMRef, j.AnswerBefore = []string{KnowsSourceLook}, "vm-1", nil
		j.setAfter(after)
	})
	if by == "hook" {
		r.m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: "hook.example", Set: time.Now()}}} // its address is not known: no answer
	} else {
		r.d.startErr = []error{errors.New("not enough memory on any node")}
	}
	r.cut("")
	r.fetches()
	r.says(true, 0)
	r.ended()
	r.see(func() {
		if r.j.State != "failed" || (r.j.HookHold == nil) == (r.j.StartRefused == "") || r.j.SourceHold != nil {
			t.Fatalf("not the case that is meant: %s %q", r.j.State, r.j.Detail)
		}
		r.src.LastSeen = time.Now()
	})
	t.Cleanup(fakeLookReader(r.m, r.src, look))
	return r
}

// started: how often the new VM was started on its platform.
func (r *goneRig) started() int { return strings.Count(r.d.asked(), "start") }

// Somebody starts the source while the new VM waits. The new VM is not started
// beside it, and once the source is off again only by a person who was told that
// the source ran.
func TestASourceStartedWhileTheStartOfItsNewVMWaits(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		for _, by := range []string{"hook", "platform"} {
			t.Run(after+", held by its "+by, func(t *testing.T) {
				on := true
				r := heldAfterOff(t, after, by, func() *SourceLook {
					l := &SourceLook{On: on || after == "disconnect", State: "poweredOff", Cards: true}
					if on {
						l.State, l.CardsOn = "poweredOn", []string{"Network adapter 1"}
					}
					return l
				})
				arg, before := "", r.started()
				if by == "hook" {
					arg = "without-hook"
				}
				if err := r.m.Action("j", "boot", arg); err == nil || r.started() != before {
					t.Fatalf("started beside its source: %v, asked: %s", err, r.d.asked())
				}
				r.see(func() { on = false })
				if err := r.m.Action("j", "boot", arg); err != nil || r.started() != before+1 {
					t.Fatalf("the source is off again: %v, asked: %s", err, r.d.asked())
				}
				r.see(func() {
					if r.j.State != "done" || !r.logged("is not on the new VM") {
						t.Fatalf("%s %q\n%s", r.j.State, r.j.Detail, strings.Join(r.j.Log, "\n"))
					}
				})
			})
		}
	}
}

// It was not started: the start by hand goes on as it did, with the look on record.
// One that cannot be asked about (no answer) keeps nobody waiting.
func TestASourceStillOffWhenItsNewVMIsStartedByHand(t *testing.T) {
	for answer, says := range map[string]string{
		"off": "the source is still off, as this cutover left it after the final copy: its platform said so at",
		"":    "a person let the cutover go on although hcimig could not confirm that the source is still off, as this cutover left it",
	} {
		r := heldAfterOff(t, "shutdown", "hook", func() *SourceLook {
			if answer == "" {
				return nil
			}
			return &SourceLook{State: "poweredOff"}
		})
		if err := r.m.Action("j", "boot", "without-hook"); err != nil {
			t.Fatalf("%q: %v", answer, err)
		}
		r.want("done", "switch; switch; start", says, "!NOT on the new VM", "!before the final copy")
	}
}

// The record of a source that was off for the final copy, ran while the hook held its
// new VM, and is off again: it does not say in one line that the source wrote what the
// new VM misses, and in the next that it wrote nothing.
func TestTheRecordOfASourceThatRanWhileTheHookHeldIt(t *testing.T) {
	r := heldAfterOff(t, "shutdown", "hook", func() *SourceLook { return &SourceLook{State: "poweredOff"} })
	r.see(func() {
		at := time.Now().Add(-time.Minute).UTC()
		r.j.SrcOffFinal, r.j.SrcOffSaid, r.j.SrcStarted = "off", &at, &SrcStarted{Seen: time.Now().UTC()}
	})
	if err := r.m.Action("j", "boot", "without-hook"); err != nil {
		t.Fatal(err)
	}
	r.want("done", "switch; switch; start", "is not on the new VM", "!nothing was written on it")
}

// Nobody has to press anything to hear of it: the reader is asked while the new VM
// waits, and the machine's page says so.
func TestASourceThatWentOffAfterTheCopyIsWatched(t *testing.T) {
	r := heldAfterOff(t, "shutdown", "platform", func() *SourceLook { return &SourceLook{On: true, State: "poweredOn"} })
	r.see(func() {
		if !strings.Contains(r.j.Detail, srcWatched) {
			t.Fatalf("the line: %s", r.j.Detail)
		}
		r.j.srcWatchAt = time.Time{}
		r.m.srcWatchTick()
	})
	r.wait("the warning", func() bool { return r.j.SrcStarted != nil })
	r.see(func() {
		if !strings.HasPrefix(r.j.Detail, "the source was started, not by hcimig") || !strings.Contains(r.j.Detail, "the source goes off after the new final copy, as chosen") {
			t.Fatalf("the line: %s", r.j.Detail)
		}
	})
}

// Those that are not asked about: an agent went off with its machine, a person has
// let the new VM start beside a source that was not known to be off, or the networks
// of the two do not meet. The start by hand goes on as before.
func TestWhereTheSourceMayBeAtWork(t *testing.T) {
	for name, set := range map[string]func(*Job, *Node){
		"an agent in the machine": func(j *Job, src *Node) { src.Knows = []string{KnowsFinalLook} },
		"a person's word":         func(j *Job, src *Node) { j.SrcUnsure = &SrcUnsure{At: time.Now(), Person: true} },
		"networks apart":          func(j *Job, src *Node) { j.NetApart = "look" },
	} {
		r := heldAfterOff(t, "shutdown", "hook", func() *SourceLook { return &SourceLook{On: true, State: "poweredOn"} })
		r.see(func() { set(r.j, r.src) })
		if err := r.m.Action("j", "boot", "without-hook"); err != nil || r.started() != 1 {
			t.Fatalf("%s: %v, asked: %s", name, err, r.d.asked())
		}
	}
}

// In an application group the new VM starts in its tier's turn, long after its source
// went off: the platform is asked once more. No answer is no sign that it runs.
func TestAGroupAsksAboutASourceThatWentOffLongAgo(t *testing.T) {
	for _, c := range []struct {
		name  string
		off   time.Duration // ago
		look  *SourceLook
		stops bool
	}{
		{"it runs", time.Hour, &SourceLook{On: true, State: "poweredOn"}, true},
		{"it is off", time.Hour, &SourceLook{State: "poweredOff"}, false},
		{"no answer", time.Hour, nil, false},
		{"it has just gone off", 0, &SourceLook{On: true, State: "poweredOn"}, false},
	} {
		wait := srcLookWait
		srcLookWait = 200 * time.Millisecond
		r := newGoneRig(t, "vmware", func(j *Job, src *Node) {
			src.Knows, src.VMRef, j.AnswerBefore = []string{KnowsSourceLook}, "vm-1", nil
			j.CutSrc, j.srcOffAt, j.srcOffOK, j.GroupWait = "off", time.Now().Add(-c.off), true, &GroupWait{Since: time.Now()}
		})
		stop := fakeLookReader(r.m, r.src, func() *SourceLook {
			if c.look == nil {
				return nil
			}
			l := *c.look
			return &l
		})
		r.see(func() {
			if got := r.m.srcLookBeforeStart(r.j, &r.j.Passes[0], true); got != c.stops || got && r.j.SourceHold.Why != "ran" {
				t.Errorf("%s: stopped %v, %+v", c.name, got, r.j.SourceHold)
			}
		})
		stop()
		srcLookWait = wait
	}
}
