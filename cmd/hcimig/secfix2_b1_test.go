package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A source agent handed a new node secret keeps it in its node file before
// it uses it, so that it still proves itself after a restart; one that
// cannot write the file goes on with its present secret (the manager
// accepts that one until the new one is used).
func TestSecfix2RekeyKeptInNodeFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://m:8443#sha256=ab", ID: "id1", Secret: "old", Name: "app01"}); err != nil {
		t.Fatal(err)
	}
	c := &mgrClient{base: "https://m:8443", id: "id1", secret: "old", nodeFile: p}
	c.rekey("new")
	ns, err := readNodeState(p)
	if err != nil || ns.Secret != "new" || ns.ID != "id1" || ns.Name != "app01" || ns.Manager != "https://m:8443#sha256=ab" || c.secret != "new" {
		t.Fatalf("node file %+v (%v), secret in use %q", ns, err, c.secret)
	}
	// A node file that cannot be written: the present secret stays.
	bad := &mgrClient{base: "https://m:8443", id: "id1", secret: "old", nodeFile: filepath.Join(p, "not-a-dir", "node.json")}
	bad.rekey("new")
	if bad.secret != "old" {
		t.Fatal("a secret that could not be kept was put in use")
	}
	// No node file (run in a terminal): kept in memory.
	mem := &mgrClient{base: "https://m:8443", id: "id1", secret: "old"}
	mem.rekey("new")
	if mem.secret != "new" {
		t.Fatal("the new secret was not taken")
	}
	if _, err := os.Stat(p + ".tmp"); err == nil {
		t.Fatal("a temporary file was left")
	}
}
