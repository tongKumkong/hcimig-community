package nutanix

import (
	"context"
	"strings"
	"testing"
)

func (f *fake) set(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
}

// Prism refuses a sign-in that it took a moment ago (its directory did not
// answer in time). While a copy is open it is tried again, twice; outside a
// copy it is said at once, so that the manager can hold the others back.
func TestSignInRefusedOnce(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	look := func(refused int) error {
		f.set(func() { f.refuses = func(string) bool { refused--; return refused >= 0 } })
		_, err := c.InventoryContext(context.Background(), legacyUUID)
		return err
	}
	if err := look(1); !IsStatus(err, 401) {
		t.Fatalf("outside a copy: %v", err)
	}
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		refused int
		works   bool
	}{{1, true}, {2, true}, {3, false}} {
		if err := look(tc.refused); (err == nil) != tc.works || err != nil && !IsStatus(err, 401) {
			t.Fatalf("inside a copy, refused %d time(s): %v", tc.refused, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := look(1); !IsStatus(err, 401) {
		t.Fatalf("after the copy: %v", err)
	}
}

// Refused questions about changed regions cost seconds, not a compare of the
// whole disk; a sign-in that stays refused ends the question, and all its
// parts together try it no more than twice again.
func TestChangedRegionsSignInRefused(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	c.crt.part = 1 << 20
	d, tok := twoPasses(t, f, c, func() { f.writeDisk(1, 9<<20, []byte("written")) })
	asked := func(path string) bool { return strings.HasSuffix(path, "/changed_regions") }
	left := 3
	f.set(func() {
		f.refuses = func(path string) bool {
			if !asked(path) {
				return false
			}
			left--
			return left >= 0
		}
	})
	ext, err := d.ChangedSince(tok)
	if err != nil || len(ext) != 1 || ext[0].Offset != 9<<20 {
		t.Fatalf("named %v, %v", ext, err)
	}
	n := 0
	f.set(func() {
		if left > 0 {
			t.Errorf("%d refusal(s) less than planned", left)
		}
		f.refuses = func(path string) bool { // from the first question on, everything
			if n > 0 || asked(path) {
				n++
			}
			return n > 0
		}
	})
	if _, err := d.ChangedSince(tok); !IsStatus(err, 401) {
		t.Fatalf("%v", err)
	}
	f.set(func() { f.refuses = nil })
	if n > 3*crtAtOnce { // each of the disk's parts alone would make three times their number
		t.Fatalf("a refused sign-in was tried %d times", n)
	}
}

// The session Prism gives is used, and one that ended costs a call, not an
// error.
func TestPrismSessionIsKept(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.session = "one"
	c := connectT(t, f, nil)
	look := func() {
		t.Helper()
		if _, err := c.InventoryContext(context.Background(), legacyUUID); err != nil {
			t.Fatal(err)
		}
	}
	look()
	look()
	if f.signIns != 1 {
		t.Fatalf("%d sign-ins, want one", f.signIns)
	}
	f.set(func() { f.session = "two" })
	look()
	look()
	if f.signIns != 2 {
		t.Fatalf("%d sign-ins after the first session ended, want two", f.signIns)
	}
}
