package source

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

var (
	otherShadow = hrError("starting a shadow copy set", vssAnotherInProgress)
	diskTooBusy = hrError("making the shadow copy set", vssFlushTimeout)
)

func plansOf(n int, p fakeSession) []fakeSession {
	out := make([]fakeSession, n)
	for i := range out {
		out[i] = p
	}
	return out
}

// A backup is making its shadow copy when a copy asks for one: until
// 2026-12-24 the copy asked again 10 s later, once more without the writers,
// and then read every volume while Windows wrote. Now it waits until the other
// program is done, and makes the set it wanted from the start.
func TestAnotherProgramsShadowCopyIsWaitedFor(t *testing.T) {
	good := fakeSession{before: prepWriters, after: okWriters}
	for name, first := range map[string]fakeSession{
		"at the start":           {startErr: otherShadow},
		"when a volume is added": {addErr: map[string]error{threeVols[1].name: otherShadow}},
	} {
		f := &fakeVSS{t: t, plans: []fakeSession{first, {startErr: otherShadow}, {startErr: otherShadow}, {}, good}}
		w := newFakeWait(false)
		set := makeShadowSet(f.opener, threeVols, "", w.shadowWait)
		if set.note.Mode != ShadowWriters || set.note.Why != "" || len(set.note.Volumes) != 3 || len(set.note.Apart) != 0 || set.warn {
			t.Fatalf("%s: %+v, lines %v", name, set.note, set.lines)
		}
		if w.waited() != 3*shadowAskEvery || w.rests != 3 || w.resting || w.gaveUp {
			t.Fatalf("%s: waited %s in %d rests", name, w.waited(), w.rests)
		}
		// Asked with an empty set, without the writers, given up at once.
		if !strings.Contains(calls(f), "2:open writers=false | 2:start | 2:close | 3:open writers=false | 3:start | 3:close | 4:open writers=false | 4:start | 4:close | 5:open writers=true") {
			t.Fatalf("%s: %s", name, calls(f))
		}
		if len(w.said) != 2 || !strings.Contains(w.said[0], "waiting for another program's shadow copy (a backup?)") || !strings.Contains(w.said[1], "waited 45s") {
			t.Fatalf("%s: %v", name, w.said)
		}
	}
	// The same for the set without the writers.
	noWriters := errors.New("no writers")
	f := &fakeVSS{t: t, plans: []fakeSession{{gatherErr: noWriters}, {gatherErr: noWriters}, {startErr: otherShadow}, {}, {}}}
	if set := makeShadowSet(f.opener, threeVols, "", quick()); set.note.Mode != ShadowSet || len(set.note.Volumes) != 3 {
		t.Fatalf("%+v", set.note)
	}
}

// The wait has an end, one for all that a copy asks for; the copies after one
// that waited in vain do not wait as long, until a set is made again. A final
// copy waits less: the manager tries it again.
func TestTheWaitForAnotherProgramEnds(t *testing.T) {
	w := newFakeWait(false)
	f := &fakeVSS{t: t, plans: plansOf(200, fakeSession{startErr: otherShadow})}
	set := makeShadowSet(f.opener, threeVols, "", w.shadowWait)
	if set.session != nil || set.note.Mode != ShadowVolumes || !strings.Contains(set.note.Why, "0x80042316") || w.waited() != shadowBusyMost || !w.gaveUp || !w.vain.Load() {
		t.Fatalf("%+v after %s", set.note, w.waited())
	}
	// The volumes' own shadow copies, after the set: nothing is left to wait.
	if err := w.free(wmiError("9"), func() error { t.Fatal("asked again"); return nil }); !shadowBusy(err) || w.waited() != shadowBusyMost {
		t.Fatalf("%v after %s", err, w.waited())
	}
	next := newFakeWait(false)
	next.vain = w.vain
	f = &fakeVSS{t: t, plans: plansOf(200, fakeSession{startErr: otherShadow})}
	if makeShadowSet(f.opener, threeVols, "", next.shadowWait); next.waited() != shadowBusyVain {
		t.Fatalf("the next copy waited %s", next.waited())
	}
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters}}}
	if makeShadowSet(f.opener, threeVols, "", next.shadowWait); next.vain.Load() {
		t.Fatal("a set was made, and the next wait is still short")
	}
	w = newFakeWait(true)
	f = &fakeVSS{t: t, plans: plansOf(200, fakeSession{startErr: otherShadow})}
	if makeShadowSet(f.opener, threeVols, "", w.shadowWait); w.waited() != shadowBusyFinal {
		t.Fatalf("a final copy waited %s", w.waited())
	}
	// Stopped by a person: at once.
	w = newFakeWait(false)
	w.stopAfter = 5 * time.Second
	f = &fakeVSS{t: t, plans: plansOf(200, fakeSession{startErr: otherShadow})}
	if makeShadowSet(f.opener, threeVols, "", w.shadowWait); w.waited() != 5*time.Second || w.gaveUp || w.vain.Load() || w.resting {
		t.Fatalf("a stopped copy waited %s", w.waited())
	}
}

// A volume's own shadow copy meets the other program too: Windows' WMI says it
// with a number of its own (9).
func TestAShadowCopyOfItsOwnWaitsToo(t *testing.T) {
	w := newFakeWait(false)
	if err := w.free(nil, func() error { t.Fatal("asked"); return nil }); err != nil || !w.until.IsZero() {
		t.Fatalf("a volume that got its shadow copy began a wait: %v", err)
	}
	n := 0
	err := w.free(wmiError("9"), func() error {
		if n++; n < 4 {
			return wmiError("9")
		}
		return nil
	})
	if err != nil || n != 4 || w.waited() != 4*shadowAskEvery {
		t.Fatalf("%v, asked %d times in %s", err, n, w.waited())
	}
	for code, want := range map[string]uint32{"4": 0x8004230C, "6": vssNoRoom, "9": vssAnotherInProgress, "11": vssProviderNotRegistered, "13": 0, "": 0} {
		if got := shadowCode(fmt.Errorf("volume C: %w", wmiError(code))); got != want {
			t.Errorf("code %q: %X, want %X", code, got, want)
		}
	}
}

// A machine too busy to make a shadow copy: Microsoft's advice is to try again
// after some minutes, up to three times. The writers are asked each time.
func TestAMachineTooBusyForAShadowCopyIsTriedThreeTimes(t *testing.T) {
	slow := fakeSession{before: prepWriters, doErr: diskTooBusy}
	good := fakeSession{before: prepWriters, after: okWriters}
	for _, c := range []struct {
		final bool
		wait  time.Duration
	}{{false, 7 * time.Minute}, {true, 30 * time.Second}} {
		w := newFakeWait(c.final)
		f := &fakeVSS{t: t, plans: []fakeSession{slow, slow, good}}
		set := makeShadowSet(f.opener, threeVols, "", w.shadowWait)
		if set.note.Mode != ShadowWriters || w.waited() != c.wait || !strings.HasPrefix(set.note.Why, "third try; before: ") || len(set.note.Failed) != 0 {
			t.Fatalf("final %v: %+v after %s", c.final, set.note, w.waited())
		}
	}
	// Still too busy: a set without the writers, then none; and the next copy
	// does not spend those minutes again.
	w := newFakeWait(false)
	f := &fakeVSS{t: t, plans: plansOf(4, slow)}
	set := makeShadowSet(f.opener, threeVols, "", w.shadowWait)
	if set.note.Mode != ShadowVolumes || f.open != 4 || !w.vain.Load() || w.waited() != 7*time.Minute || !strings.Contains(set.note.Why, "(3 times)") {
		t.Fatalf("%+v, %d sessions, %s", set.note, f.open, w.waited())
	}
	next := newFakeWait(false)
	next.vain = w.vain
	f = &fakeVSS{t: t, plans: plansOf(3, slow)}
	if makeShadowSet(f.opener, threeVols, "", next.shadowWait); f.open != 3 || next.waited() != shadowRetryWait {
		t.Fatalf("the next copy: %d sessions, %s", f.open, next.waited())
	}
}

// Before anything is done to the machine for a final copy.
func TestBusyIsSaidBeforeAnythingIsDone(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{{startErr: otherShadow}, {}, {openErr: errors.New("not now")}}}
	if err := busyError(askShadow(f.opener)); err == nil || !transfer.IsHeld(err.Error()) {
		t.Fatalf("%v", err)
	}
	for i := 0; i < 2; i++ { // nothing in the way; nothing known: the copy itself finds out
		if err := busyError(askShadow(f.opener)); err != nil {
			t.Fatal(err)
		}
	}
	if want := "1:open writers=false | 1:start | 1:close | 2:open writers=false | 2:start | 2:close | 3:open writers=false"; calls(f) != want {
		t.Fatal(calls(f))
	}
}

// The final copy reads no volume while Windows writes to it that the copy
// before read from a shadow copy: until 2026-12-24 the cutover went on with a
// warning.
func TestAFinalCopyDoesNotReadLiveWhatHadAShadowCopy(t *testing.T) {
	n := &ShadowNote{Mode: ShadowVolumes, Volumes: []string{"C:"}}
	n.readLive("D:", "no shadow copy: "+otherShadow.Error())
	n.readLive("F:", "FAT32 has no shadow copies")
	if err := n.missed([]string{"C:", "D:"}, true); err == nil || !transfer.IsHeld(err.Error()) {
		t.Fatalf("%v", err)
	}
	err := n.missed([]string{"C:", "D:"}, false)
	if err == nil || transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "D: (no shadow copy") || strings.Contains(err.Error(), "F:") {
		t.Fatalf("%v", err)
	}
	// Read so before as well (accepted by a person), or not known: as before.
	for _, need := range [][]string{nil, {"C:"}} {
		if err := n.missed(need, false); err != nil {
			t.Fatal(err)
		}
	}
}
