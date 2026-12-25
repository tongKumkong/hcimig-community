package source

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// hangingThread is a session's thread as vss_windows.go has it.
func hangingThread() (t *shadowThread, letGo chan string) {
	x := newShadowThread()
	t, letGo = &x, make(chan string, 1)
	go func() {
		defer close(t.done)
		t.serve()
		letGo <- "let go"
	}()
	return t, letGo
}

func settled(t *testing.T) {
	t.Helper()
	for i := 0; shadowAnswers() != nil; i++ {
		if i > 5000 {
			t.Fatal("the service still counts as not answering")
		}
		time.Sleep(time.Millisecond)
	}
}

// A call of the shadow copy service that never comes back ended no copy: the
// final copy hung at its end, with the services stopped for it still off.
func TestAShadowServiceThatDoesNotAnswerIsNotWaitedForForEver(t *testing.T) {
	th, letGo := hangingThread()
	if v, err := onThread(th, time.Minute, func() (string, error) { return "id", errors.New("both") }); v != "id" || err == nil || err.Error() != "both" {
		t.Fatalf("%q, %v", v, err)
	}
	answer := make(chan struct{})
	most := 20 * time.Millisecond
	v, err := onThread(th, most, func() (string, error) { <-answer; return "too late", nil })
	if v != "" || !noAnswer(err) || !strings.Contains(err.Error(), "did not answer within 20ms") {
		t.Fatalf("%q, %v", v, err)
	}
	// What follows is not asked, and does not wait.
	if _, err := onThread(th, time.Hour, func() (int, error) { t.Error("asked"); return 0, nil }); !noAnswer(err) {
		t.Fatal(err)
	}
	th.close(time.Hour)
	th.close(time.Hour)
	if err := shadowAnswers(); !noAnswer(err) || !strings.Contains(err.Error(), "an earlier call") {
		t.Fatalf("the next copy would ask again: %v", err)
	}
	f := &fakeVSS{t: t, plans: plansOf(3, fakeSession{openErr: shadowAnswers()})}
	if set := makeShadowSet(f.opener, threeVols, "", quick()); set.session != nil || len(set.lines) != 1 || !strings.Contains(set.lines[0], "nor any other shadow copy") {
		t.Fatalf("%q", set.lines)
	}
	select {
	case <-letGo:
		t.Fatal("let go while the call is still out")
	default:
	}
	// It comes back after all: the thread gives up what it holds, and the
	// service is asked again.
	close(answer)
	<-letGo
	settled(t)

	// The opening itself.
	th, letGo = hangingThread()
	ready := make(chan error, 1)
	if err := th.opened(ready, most); !noAnswer(err) || shadowAnswers() == nil {
		t.Fatal(err)
	}
	ready <- nil
	<-letGo
	settled(t)
	th, letGo = hangingThread()
	ready <- errors.New("refused")
	if err := th.opened(ready, time.Minute); err == nil || err.Error() != "refused" {
		t.Fatal(err)
	}

	// And letting go of it.
	th.close(time.Minute)
	<-letGo
	x := newShadowThread()
	go x.serve()
	x.close(most)
	if !noAnswer(x.lost) {
		t.Fatal(x.lost)
	}
	close(x.done)
	settled(t)
}

// Such a service refuses the final copy before the machine's services are
// stopped for it, when that copy needs a shadow copy.
func TestAFinalCopyIsNotBegunWithoutTheShadowService(t *testing.T) {
	windows := &fakeVSS{t: t, plans: []fakeSession{{startErr: &errNoAnswer{shadowCallMost}}, {startErr: otherShadow}, {}}}
	ask := func() error { return askShadow(windows.opener) }
	err := cannotBegin([]string{"C:", "D:"}, ask)
	if err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "within 3m0s. If that stays so, restart") || !strings.Contains(err.Error(), "had a shadow copy of C:; D:") {
		t.Fatalf("%v", err)
	}
	if err := cannotBegin([]string{"C:"}, ask); err == nil || !transfer.IsHeld(err.Error()) {
		t.Fatalf("%v", err)
	}
	if err := cannotBegin([]string{"C:"}, ask); err != nil {
		t.Fatal(err)
	}
	// The copies before were read while Windows ran, and that was accepted:
	// such a cutover waited for another program's shadow copy for an hour, and
	// then did not happen.
	if err := cannotBegin(nil, func() error { t.Error("asked"); return otherShadow }); err != nil {
		t.Fatal(err)
	}
}

// A group asks before its first source goes off, and goes on without an answer
// after 20 s. A service that is kept busy, or hangs, is an answer by then; it
// is asked every minute, and gets no second question beside the first.
func TestAQuestionIsAnsweredInTimeAndNotPutTwice(t *testing.T) {
	calls, answer := make(chan bool, 9), make(chan error)
	windows := func(bool) (vssSession, error) { calls <- true; return nil, <-answer }
	most := 20 * time.Millisecond
	if err := askShadowFor(windows, most); !noAnswer(err) || !strings.Contains(err.Error(), "within 20ms") {
		t.Fatal(err)
	}
	if err := askShadowFor(windows, time.Hour); !noAnswer(err) || !strings.Contains(err.Error(), "an earlier call") || len(calls) != 1 {
		t.Fatalf("%v, asked %d times", err, len(calls))
	}
	if shadowAnswers() != nil {
		t.Fatal("a copy that begins now would get no shadow copy for it")
	}
	answer <- otherShadow
	for i := 0; shadowAsked.Load(); i++ {
		if i > 5000 {
			t.Fatal("the question still counts as out")
		}
		time.Sleep(time.Millisecond)
	}
	go func() { answer <- otherShadow }()
	if err := askShadowFor(windows, time.Hour); !shadowBusy(err) || len(calls) != 2 {
		t.Fatalf("%v, asked %d times", err, len(calls))
	}
	go func() { answer <- otherShadow }()
	if err := askShadowFor(windows, 0); !shadowBusy(err) || len(calls) != 3 { // before services are stopped: as long as it takes
		t.Fatalf("%v, asked %d times", err, len(calls))
	}
}

// A shadow copy that could not be deleted was forgotten, and "shadow copies
// released" was said of it.
func TestAShadowCopyThatStaysIsKeptOnRecord(t *testing.T) {
	var said, tried []string
	logf := func(f string, a ...interface{}) { said = append(said, f) }
	del := func(answers map[string]error) func(string) error {
		return func(id string) error { tried = append(tried, id); return answers[id] }
	}
	if left := deleteShadows([]string{"a", "b", "c"}, del(nil), logf); left != nil || said != nil {
		t.Fatalf("%v, %q", left, said)
	}
	if left := deleteShadows([]string{"a", "b", "c"}, del(map[string]error{"b": errors.New("in use")}), logf); !reflect.DeepEqual(left, []string{"b"}) || len(said) != 1 || !strings.HasPrefix(said[0], "WARNING") {
		t.Fatalf("%v, %q", left, said)
	}
	tried = nil
	if left := deleteShadows([]string{"a", "b", "c"}, del(map[string]error{"b": &errNoAnswer{shadowCallMost}}), logf); !reflect.DeepEqual(left, []string{"b", "c"}) || len(tried) != 2 {
		t.Fatalf("%v after %v", left, tried)
	}
	if s, _ := shadowDeleteScript("{3F2504E0-4F89-11D3-9A0C-0305E82C3301}"); !strings.HasPrefix(s, "$ErrorActionPreference='Stop'") {
		t.Fatalf("a failure would not be heard of: %s", s)
	}
}
