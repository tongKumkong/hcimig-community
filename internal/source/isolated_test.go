package source

import (
	"strings"
	"testing"
)

func TestCredentialGuardIsNamed(t *testing.T) {
	if n := isolatedNote(map[uint32]proc{4: {name: "System"}, 700: {name: "lsass"}, 720: {name: "lsaiso"}}); !strings.Contains(n, "nested virtualization") {
		t.Errorf("it runs: %q", n)
	}
	if n := isolatedNote(map[uint32]proc{4: {name: "System"}, 700: {name: "lsass"}}); n != "" {
		t.Errorf("it does not run: %q", n)
	}
}
