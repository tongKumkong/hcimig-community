package collector

import (
	"fmt"
	"strings"
	"testing"
)

// R3, the lab, release 144: a reader of the Hyper-V host service ended
// with a Go panic, and the host kept only its last line ("exit status 2:
// hcimig/cmd/hcimig/managed.go:621 +0x9a5"). Now the last lines it wrote
// (bounded, secrets redacted) are in the host's trail line "reader for VM
// ... stopped".
func TestReaderPanicTailIsKept(t *testing.T) {
	// The writer keeps a bounded tail, redacted as every line is.
	lw := &lineWriter{out: &strings.Builder{}}
	for i := 0; i < 100; i++ {
		fmt.Fprintf(lw, "line %d\n", i)
	}
	fmt.Fprintf(lw, "panic: runtime error: invalid memory address or nil pointer dereference\n")
	fmt.Fprintf(lw, "password=%s\n", pw)
	fmt.Fprintf(lw, "hcimig/cmd/hcimig/managed.go:621 +0x9a5\n")
	got := lw.lastLines()
	all := strings.Join(got, "\n")
	if len(got) != tailLines || !strings.Contains(all, "panic: runtime error") || strings.Contains(all, pw) || strings.Contains(all, "line 10\n") {
		t.Fatalf("tail of %d lines:\n%s", len(got), all)
	}
	big := &lineWriter{out: &strings.Builder{}}
	for i := 0; i < 30; i++ {
		fmt.Fprintf(big, "%s\n", strings.Repeat("x", 1000))
	}
	if n := len(strings.Join(big.lastLines(), "\n")); n > tailBytes {
		t.Fatalf("tail of %d bytes", n)
	}

	// The supervisor writes it into its trail line.
	fs := &fakeStarter{last: "hcimig/cmd/hcimig/managed.go:621 +0x9a5",
		tail: []string{"panic: runtime error: invalid memory address or nil pointer dereference", "goroutine 1 [running]:", "hcimig/cmd/hcimig/managed.go:621 +0x9a5"}}
	s, mirror, _ := newSup(t, fs)
	s.Attach(Attach{Kind: "hyperv", Connection: "HV-BKK-01", VM: "vm-1", Name: "web01"})
	defer s.Detach("", "")
	waitFor(t, "the stopped line", func() bool { return strings.Contains(mirror.String(), "reader for VM") })
	out := mirror.String()
	if !strings.Contains(out, "Its last 3 lines of output:") || !strings.Contains(out, "panic: runtime error: invalid memory address") || !strings.Contains(out, "goroutine 1 [running]") {
		t.Fatalf("trail:\n%s", out)
	}
}
