package trace

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// With tens of thousands of secrets registered, every one is still found,
// one that contains another is masked whole, and a line costs about the
// same as with a few.
func TestRedactManySecrets(t *testing.T) {
	line := strings.Repeat("an ordinary log line about a copy ", 4)
	// The cost with the few secrets registered so far, measured on this
	// machine now: a fixed limit failed when the machine was busy.
	t0 := time.Now()
	for i := 0; i < 10000; i++ {
		Redact(line)
	}
	few := time.Since(t0)
	for i := 0; i < 20000; i++ {
		Secret(fmt.Sprintf("many-secret-%06d-x", i))
	}
	Secret("inner-0123456", "outer-inner-0123456-tail")
	s := Redact("a many-secret-000017-x b many-secret-019999-x c outer-inner-0123456-tail d inner-0123456 e")
	if strings.Contains(s, "secret-0") || strings.Contains(s, "inner") || strings.Count(s, Mask) != 4 {
		t.Fatalf("%q", s)
	}
	t0 = time.Now()
	for i := 0; i < 10000; i++ {
		Redact(line)
	}
	if d := time.Since(t0); d > 2*time.Second*raceSlowdown && d > 8*few {
		t.Fatalf("10,000 lines took %s with 20,000 secrets, %s with a few", d, few)
	}
}
