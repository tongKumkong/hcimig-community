package main

import (
	"path/filepath"
	"testing"
)

func TestInstalledAgainKeepsItsIdentity(t *testing.T) {
	p := filepath.Join(t.TempDir(), "node.json")
	if id, _ := keptIdentity(p, "https://m:8443", "app01"); id != "" {
		t.Fatalf("no file, yet id %q", id)
	}
	if err := writeNodeState(p, &nodeState{Manager: "https://M:8443#sha256=ab", ID: "n1", Secret: "s1", Name: "app01"}); err != nil {
		t.Skip(err)
	}
	for _, c := range []struct{ mgr, name, want string }{
		{"https://m:8443#sha256=ab", "APP01", "n1"},
		{"https://m:8443/", "app01", "n1"},
		{"https://other:8443", "app01", ""}, // its secret is not another manager's to see
		{"https://other:8443#sha256=cd", "app01", ""},
		{"https://site.example.com:443#sha256=ab", "app01", "n1"}, // the same manager, by its key
		{"https://m:8443", "app01-clone", ""},
	} {
		if id, _ := keptIdentity(p, c.mgr, c.name); id != c.want {
			t.Errorf("%+v: %q", c, id)
		}
	}
}
