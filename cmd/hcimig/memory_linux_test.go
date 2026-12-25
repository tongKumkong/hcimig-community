package main

import (
	"os"
	"strings"
	"testing"
)

// When memory runs out, the agent goes before the machine's own programs.
func TestTheAgentGoesFirstWhenMemoryRunsOut(t *testing.T) {
	const f = "/proc/self/oom_score_adj"
	old, err := os.ReadFile(f)
	if err != nil {
		t.Skip(err)
	}
	defer os.WriteFile(f, old, 0)
	endFirst()
	if b, _ := os.ReadFile(f); strings.TrimSpace(string(b)) != "1000" {
		t.Fatalf("the kernel would not choose it first: %s", b)
	}
}
