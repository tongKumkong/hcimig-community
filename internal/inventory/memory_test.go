package inventory

import (
	"strings"
	"testing"
)

func TestDynamicMemoryNeed(t *testing.T) {
	for _, c := range []struct {
		d     DynamicMemory
		need  int64
		notes []string
	}{
		{DynamicMemory{Startup: 2048, Most: 24576, Maximum: 32768}, 24576, []string{"gets 24 GB, the most this VM was seen with", "starts with 2 GB", "maximum is 32 GB"}},
		{DynamicMemory{Startup: 4096, Most: 1024, Maximum: 32768}, 4096, []string{"gets 4 GB"}},
		{DynamicMemory{Startup: 2048, Most: 24576, Maximum: 16384}, 16384, []string{"gets 16 GB"}},
		{DynamicMemory{Startup: 1536, Maximum: 1 << 20}, 1536, []string{"the VM is off", "starts with, 1.5 GB", "maximum is 1024 GB", "in Settings before it is made"}},
	} {
		if got := c.d.Need(); got != c.need {
			t.Errorf("%+v: %d MB, want %d", c.d, got, c.need)
		}
		for _, w := range c.notes {
			if n := c.d.Note(); !strings.Contains(n, w) {
				t.Errorf("%+v: %q lacks %q", c.d, n, w)
			}
		}
	}
}
