package manager

import (
	"testing"
	"time"
)

// Who is signed in on a source, as its agent last said it.
func TestSignedInOnASource(t *testing.T) {
	m, _ := testManager(t)
	n := agentOf(t, m, "pc01", "00:11:22:33:44:21", "windows", false)
	m.noteSignedIn(n.ID, "wrong", &SignedIn{People: 1})
	if n.SignedIn != nil {
		t.Fatal("taken from somebody else")
	}
	m.noteSignedIn(n.ID, n.Secret, &SignedIn{People: 2, IdleS: 120})
	if p := n.SignedIn; p == nil || p.People != 2 || p.ActiveAt == nil || time.Since(*p.ActiveAt).Round(10*time.Second) != 2*time.Minute {
		t.Fatalf("%+v", p)
	}
	m.noteSignedIn(n.ID, n.Secret, &SignedIn{People: 1, IdleS: -1})
	if p := n.SignedIn; p == nil || p.People != 1 || p.ActiveAt != nil {
		t.Fatalf("no time known: %+v", p)
	}
	m.noteSignedIn(n.ID, n.Secret, &SignedIn{IdleS: 5})
	if n.SignedIn != nil {
		t.Fatalf("everybody signed out: %+v", n.SignedIn)
	}
}
