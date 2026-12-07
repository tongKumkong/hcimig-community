package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTailLines(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent.log")
	var b strings.Builder
	for i := 0; i < 100; i++ {
		b.WriteString("line " + string(rune('A'+i%26)) + "\n")
	}
	os.WriteFile(p, []byte(b.String()), 0o600)
	tail, total, err := tailLines(p, 3)
	if err != nil || total != 100 || len(tail) != 3 || tail[2] != "line V" {
		t.Fatalf("%v %d %v", tail, total, err)
	}
	all, _, _ := tailLines(p, 0)
	if len(all) != 100 {
		t.Fatalf("all: %d", len(all))
	}
}
