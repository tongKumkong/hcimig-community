package svc

import "testing"

// A service that nobody has started since Windows was started is not one that failed: one
// that starts with Windows is still to come, and another one nobody wanted.
func TestHowAWindowsServiceEnded(t *testing.T) {
	for _, c := range []struct {
		code, own uint32
		auto      bool
		failed    string
		waits     bool
	}{{0, 0, true, "", false}, {1077, 0, true, "", true}, {1077, 0, false, "", false}, {1067, 0, true, "error 1067", false}, {1066, 5, false, "error 1066, 5", false}} {
		if failed, waits := winEnded(c.code, c.own, c.auto); failed != c.failed || waits != c.waits {
			t.Errorf("%d, %d, automatic %v: %q, waits %v", c.code, c.own, c.auto, failed, waits)
		}
	}
}
