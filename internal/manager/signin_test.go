package manager

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest/hci"
	"hcimig/internal/nutanix"
	"hcimig/internal/vmware"
)

// A platform that refuses the sign-in the manager holds: noted on the
// connection, shown, and not tried again by the manager for a while; a
// person's new sign-in is always tried; a platform that takes the sign-in
// again clears the note.
func TestRefusedSignInIsNotedAndHeld(t *testing.T) {
	f := newHCIFake(t)
	m, _ := testManager(t)
	c := &Connection{Name: "hci-a", Kind: "hci", URL: f.srv.URL, User: "admin", password: "rotated-away", Thumbprint: certOf(f.srv)}
	m.mu.Lock()
	m.Conns["hci-a"] = c
	d := &Destination{Name: "d", Driver: "hci", Params: map[string]string{"connection": "hci-a"}}
	m.Dests["d"] = d
	m.mu.Unlock()

	// HCI's own answer is a refusal.
	_, err := m.hsClient(c)
	var ref *hci.SignInRefused
	if !errors.As(err, &ref) || !strings.Contains(err.Error(), "Incorrect user name or password") {
		t.Fatalf("want HCI's refusal, got %v", err)
	}
	m.mu.Lock()
	r := c.Refused
	view := m.connViewOf(c)
	_, perr := m.destParams(d, nil)
	needs := c.needsSignIn()
	m.mu.Unlock()
	if r == nil || r.N != 1 || !strings.Contains(r.Text, "Incorrect user name or password") || !r.Next.After(time.Now()) {
		t.Fatalf("not noted: %+v", r)
	}
	if view["sign_in_refused"] == nil || !needs {
		t.Fatalf("the connection does not say it needs its sign-in: %v", view["sign_in_refused"])
	}
	if perr == nil || !strings.Contains(perr.Error(), "does not try the old sign-in again before") {
		t.Fatalf("destination work still uses the refused sign-in: %v", perr)
	}
	// The manager does not try it again by itself.
	if _, err := m.hsClient(c); err == nil || !strings.Contains(err.Error(), "sign in again on the connection's card") || errors.As(err, &ref) {
		t.Fatalf("want the hold, got %v", err)
	}
	m.mu.Lock()
	if c.Refused.N != 1 {
		t.Fatalf("the held call reached the platform: %d", c.Refused.N)
	}
	m.mu.Unlock()
	// A person entering a sign-in now is always tried, also the same one.
	again := &Connection{Name: "hci-a", Kind: "hci", URL: f.srv.URL, User: "admin", password: "rotated-away", Thumbprint: certOf(f.srv), fresh: true}
	if _, err := m.hsClient(again); !errors.As(err, &ref) {
		t.Fatalf("a sign-in entered now was not tried: %v", err)
	}
	// The right one is kept and the note is gone.
	good := &Connection{Name: "hci-a", Kind: "hci", URL: f.srv.URL, User: "admin", password: hciPW, Thumbprint: certOf(f.srv), fresh: true}
	if _, err := m.hsClient(good); err != nil {
		t.Fatal(err)
	}
	m.addConnection(good)
	m.mu.Lock()
	if cur := m.Conns["hci-a"]; cur.Refused != nil || cur.fresh || cur.needsSignIn() {
		t.Fatalf("after signing in again: %+v", cur.Refused)
	}
	// The platform takes the held sign-in again after the hold (an identity
	// source that was away): one try clears the note.
	cur := m.Conns["hci-a"]
	cur.Refused = &SignInRefused{At: time.Now().Add(-time.Hour), Last: time.Now().Add(-20 * time.Minute), Next: time.Now().Add(-time.Minute), N: 2, Text: "x"}
	m.mu.Unlock()
	if _, err := m.hsClient(cur); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if cur.Refused != nil {
		t.Fatalf("not cleared: %+v", cur.Refused)
	}
	m.mu.Unlock()

	// Only a platform's own refusal counts.
	for _, e := range []error{errors.New("dial tcp: connection refused"), &nutanix.APIError{Status: 403}, &vmware.Fault{Type: "NoPermission"}} {
		if signInRefused(e) {
			t.Fatalf("%v counts as a refused sign-in", e)
		}
	}
	for _, e := range []error{&nutanix.APIError{Status: 401}, &vmware.Fault{Type: "InvalidLogin"}, &hci.SignInRefused{Msg: "x"}} {
		if !signInRefused(e) {
			t.Fatalf("%v does not count as a refused sign-in", e)
		}
	}
	// A server that does not answer changes nothing.
	gone := httptest.NewServer(nil)
	url := gone.URL
	gone.Close()
	m.mu.Lock()
	m.Conns["hci-b"] = &Connection{Name: "hci-b", Kind: "hci", URL: url, User: "admin", password: "p"}
	cb := m.Conns["hci-b"]
	m.mu.Unlock()
	if _, err := m.hsClient(cb); err == nil {
		t.Fatal("a closed server answered")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if cb.Refused != nil {
		t.Fatalf("a server that did not answer was taken for a refusal: %+v", cb.Refused)
	}
}

// Prism refuses a sign-in that it took a moment ago (the directory behind it
// did not answer in time): the manager tries it again by itself, its readers
// wait, and nobody is asked. Refused to the end, a person is asked.
func TestPrismRefusesASignInItTook(t *testing.T) {
	old := signInSoon
	signInSoon = []time.Duration{20 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(func() { signInSoon = old })
	f := newPrism(t)
	m, _ := testManager(t)
	c := &Connection{Name: "pe", Kind: "nutanix", URL: f.srv.URL, User: "admin", password: prismPW, Thumbprint: certOf(f.srv)}
	m.mu.Lock()
	m.Conns["pe"] = c
	m.mu.Unlock()
	sign := func() error {
		cl, err := m.nutanixClient(c)
		if err == nil {
			cl.Close()
		}
		return err
	}
	refuse := func(n int) {
		f.mu.Lock()
		f.refuse = n
		f.mu.Unlock()
	}
	state := func() (noted, asked bool) {
		m.mu.Lock()
		defer m.mu.Unlock()
		return c.Refused != nil, c.needsSignIn() || m.connViewOf(c)["sign_in_refused"] != nil
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; !ok(); i++ {
			if i == 1000 {
				t.Fatalf("not %s", what)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}
	if err := sign(); err != nil {
		t.Fatal(err)
	}
	refuse(2)
	if err := sign(); !nutanix.IsStatus(err, 401) {
		t.Fatalf("%v", err)
	}
	if noted, asked := state(); !noted || asked {
		t.Fatalf("after one refusal: noted %v, a person asked %v", noted, asked)
	}
	until("taken again by itself", func() bool { noted, _ := state(); return !noted })
	refuse(3)
	if err := sign(); err == nil {
		t.Fatal("not refused")
	}
	until("asked a person", func() bool { _, asked := state(); return asked })
	m.mu.Lock()
	n := c.Refused.N
	m.mu.Unlock()
	if n != 3 {
		t.Fatalf("a person is asked after %d refusals, want 3", n)
	}
	if err := sign(); err == nil || !strings.Contains(err.Error(), "sign in again on the connection's card") {
		t.Fatalf("not held: %v", err)
	}
}
