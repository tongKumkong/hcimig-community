//go:build windows

package source

import (
	"testing"
	"time"
)

// On a real Windows, as the account the agent runs as (SYSTEM): every hive
// Windows names is written, and how long that takes.
func TestFlushTheRealRegistry(t *testing.T) {
	names := loadedHives()
	if len(names) < 4 {
		t.Fatalf("hives: %v", names)
	}
	for _, n := range hivesFirst(names) {
		if _, _, ok := hiveRoot(n); !ok {
			t.Logf("%s: not to be opened by name", n)
			continue
		}
		t0 := time.Now()
		err := flushHive(n)
		t.Logf("%s: %v in %s", n, err, time.Since(t0).Round(time.Microsecond))
	}
	line, warn := flushHives(names, flushHive, hiveFlushMost, hivesBeforeSet)
	t.Logf("warn=%v: %s", warn, line)
}
