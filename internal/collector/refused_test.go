package collector

import (
	"strings"
	"testing"
	"time"
)

func (f *fakeStarter) setLast(l string) {
	f.mu.Lock()
	f.last = l
	f.mu.Unlock()
}

const refusedLine = "hcimig: " + RefusedMark + ": vSphere https://vc: InvalidLogin: Cannot complete login due to an incorrect user name or password."

// A sign-in the platform refuses is not tried again and again: after a
// password rotation every reader of the connection used to restart by itself
// (5 s doubling to 5 min), each start one more failed sign-in on the account.
// Now one reader finds out, all of the connection's readers wait, and one of
// them tries once when the hold is over.
func TestRefusedSignInIsNotTriedAgainAndAgain(t *testing.T) {
	fs := &fakeStarter{last: refusedLine}
	s, _, _ := newSup(t, fs)
	s.RefusedHold = 250 * time.Millisecond
	for _, vm := range []string{"vm-1", "vm-2", "vm-3", "vm-4", "vm-5"} {
		if err := s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: vm}); err != nil {
			t.Fatal(err)
		}
	}
	defer s.Detach("", "")
	// Well inside the hold (with the restart pauses of this test, 10 to 40
	// ms, the old loop made dozens of starts by now): one start in all.
	time.Sleep(150 * time.Millisecond)
	if n := fs.n(); n != 1 {
		t.Fatalf("inside the hold: %d sign-ins tried, want 1 (one reader finds out, the others never start)", n)
	}
	st := s.Status()
	refused := 0
	for _, v := range st.VMs {
		if v.Running {
			t.Fatalf("%s runs", v.VM)
		}
		if v.SignInRefused {
			refused++
			if !strings.Contains(v.Error, "refused the sign-in of connection vc") || !strings.Contains(v.Error, "Sign in again") || strings.Contains(v.Error, pw) {
				t.Fatalf("%s: what the manager is told: %q", v.VM, v.Error)
			}
		}
	}
	if refused != 5 {
		t.Fatalf("every reader of the connection says its sign-in was refused: %d of 5\n%+v", refused, st.VMs)
	}
	// After the hold: one more try, by one reader, and the hold is renewed.
	waitFor(t, "the one try after the hold", func() bool { return fs.n() >= 2 })
	time.Sleep(100 * time.Millisecond)
	if n := fs.n(); n != 2 {
		t.Fatalf("after the hold: %d sign-ins tried in all, want 2", n)
	}
}

// A person signs in again: the readers get the new sign-in with a new
// attach, and it is tried at once, first by one reader; when that one stays
// up the others follow.
func TestANewSignInIsTriedAtOnce(t *testing.T) {
	fs := &fakeStarter{last: refusedLine}
	s, mirror, _ := newSup(t, fs)
	s.RefusedHold = time.Hour
	vms := []string{"vm-1", "vm-2", "vm-3"}
	for _, vm := range vms {
		s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: vm})
	}
	defer s.Detach("", "")
	waitFor(t, "the refusal", func() bool { return s.Status().VMs[0].SignInRefused && s.Status().VMs[2].SignInRefused })
	if fs.n() != 1 {
		t.Fatalf("%d starts", fs.n())
	}
	fs.setLast("") // the platform takes the next sign-in: readers stay up
	for _, vm := range vms {
		s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: "the-new-password-1!", VM: vm})
	}
	waitFor(t, "all three reading with the new sign-in", func() bool { return s.Running() == 3 })
	if n := fs.n(); n != 4 {
		t.Fatalf("%d starts in all, want 4 (1 refused, 3 with the new sign-in)", n)
	}
	for _, v := range s.Status().VMs {
		if v.SignInRefused || v.Error != "" {
			t.Fatalf("%s still says refused: %+v", v.VM, v)
		}
	}
	fs.mu.Lock()
	in := string(fs.specs[1].Stdin)
	fs.mu.Unlock()
	if !strings.Contains(in, "the-new-password-1!") {
		t.Fatal("the reader after the new attach must get the new sign-in")
	}
	if strings.Contains(mirror.String(), pw) || strings.Contains(mirror.String(), "the-new-password-1!") {
		t.Fatal("a password is in the collector's log")
	}
}

// Readers of one connection are not all started with a sign-in nobody has
// seen work: one goes first, the others follow when it stayed up.
func TestOneReaderTriesASignInFirst(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.RefusedProbe = 150 * time.Millisecond
	for _, vm := range []string{"vm-1", "vm-2", "vm-3"} {
		s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: vm})
	}
	// Another connection is not held up by this one.
	s.Attach(Attach{Connection: "other", URL: "https://vc2", User: "svc", Password: pw, VM: "vm-9"})
	defer s.Detach("", "")
	time.Sleep(60 * time.Millisecond)
	if n := fs.n(); n != 2 {
		t.Fatalf("before the first reader proved the sign-in: %d readers started, want 2 (one per connection)", n)
	}
	waitFor(t, "the others, once the first stayed up", func() bool { return s.Running() == 4 })
}

// A reader that ends for another reason than a refused sign-in (the server
// does not answer, the VM is gone) is started again as before.
func TestOtherFailuresStillRestart(t *testing.T) {
	fs := &fakeStarter{last: "vSphere https://vc: dial tcp 192.0.2.10:443: i/o timeout"}
	s, _, _ := newSup(t, fs)
	s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: "vm-1"})
	defer s.Detach("", "")
	waitFor(t, "restarts", func() bool { return fs.n() >= 4 })
	if v := s.Status().VMs[0]; v.SignInRefused {
		t.Fatalf("not a refusal: %+v", v)
	}
}

// The account was locked and an admin unlocked it: a person signs in again
// with the same password. The hold ends at once, for all readers.
func TestSignedInAgainWithTheSamePassword(t *testing.T) {
	fs := &fakeStarter{last: refusedLine}
	s, _, _ := newSup(t, fs)
	s.RefusedHold = time.Hour
	vms := []string{"vm-1", "vm-2", "vm-3"}
	for _, vm := range vms {
		s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: vm})
	}
	defer s.Detach("", "")
	waitFor(t, "the refusal", func() bool { return s.Status().VMs[0].SignInRefused && s.Status().VMs[2].SignInRefused })
	fs.setLast("")
	for i, vm := range vms {
		s.Attach(Attach{Connection: "vc", URL: "https://vc", User: "svc", Password: pw, VM: vm, SignedIn: i == 0})
	}
	for _, v := range s.Status().VMs {
		if v.SignInRefused && !v.Running {
			t.Fatalf("%s still says refused right after the new sign-in", v.VM)
		}
	}
	waitFor(t, "all three reading again", func() bool { return s.Running() == 3 })
}

// Prism refuses a sign-in that a reader is at work with: the directory behind
// it did not answer in time. One reader tries it again shortly and nobody is
// asked; refused to the end, it is held as any other.
func TestPrismSignInRefusedOnce(t *testing.T) {
	fs := &fakeStarter{}
	s, _, _ := newSup(t, fs)
	s.RefusedHold, s.RefusedSoon = time.Hour, []time.Duration{60 * time.Millisecond, 60 * time.Millisecond}
	attach := func(vm string) {
		s.Attach(Attach{Kind: "nutanix", Connection: "pe", URL: "https://pe", User: "svc", Password: pw, VM: vm})
	}
	proven := func() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.signIns["pe"] != nil && s.signIns["pe"].proven }
	attach("vm-1")
	defer s.Detach("", "")
	waitFor(t, "a sign-in that works", proven)
	fs.setLast(refusedLine)
	attach("vm-2")
	waitFor(t, "the refusal", func() bool { return strings.Contains(s.Status().VMs[1].Error, "tried again at") })
	if s.Status().VMs[1].SignInRefused {
		t.Fatal("a person is asked at the first refusal")
	}
	fs.setLast("")
	waitFor(t, "both reading", func() bool { return s.Running() == 2 && proven() })
	if n := fs.n(); n != 3 {
		t.Fatalf("%d starts, want 3", n)
	}
	fs.setLast(refusedLine)
	attach("vm-3")
	waitFor(t, "a person is asked", func() bool { return s.Status().VMs[2].SignInRefused })
	if n := fs.n(); n != 6 {
		t.Fatalf("%d starts in all, want 6: a refused sign-in is tried three times", n)
	}
}
