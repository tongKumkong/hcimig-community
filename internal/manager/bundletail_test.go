package manager

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// A tail file larger than its cap keeps its newest events: the failure at
// the end is in the bundle, the start of a long day is what is left out.
func TestBundleTailKeepsTheNewest(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "manager.jsonl")
	var b strings.Builder
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 3000; i++ {
		msg := "routine"
		if i == 2999 {
			msg = "the failure"
		}
		b.Write(trace.MarshalLine(&trace.Event{RT: base.Add(time.Duration(i) * time.Second), Seq: uint64(i + 1), Level: "info", Msg: msg + " password=hunter2"}))
	}
	os.WriteFile(src, []byte(b.String()), 0o600)
	old := bundleTailCap
	bundleTailCap = 20 << 10
	defer func() { bundleTailCap = old }()
	out := filepath.Join(dir, "tail.jsonl")
	if err := tailInto(out, []string{src}, func(e *trace.Event) bool { return true }); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(out)
	if len(got) > 20<<10 || !strings.Contains(string(got), "the failure") || strings.Contains(string(got), "hunter2") {
		t.Fatalf("%d bytes, failure in: %v, secret in: %v", len(got), strings.Contains(string(got), "the failure"), strings.Contains(string(got), "hunter2"))
	}
}
