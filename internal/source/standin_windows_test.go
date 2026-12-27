package source

import "testing"

// On a real Windows (go test -c, and started there as an administrator): what it says of
// the servers that share something with it, to be compared with what is set up there.
func TestWhatARealWindowsShares(t *testing.T) {
	for _, s := range localStandIns() {
		t.Logf("%+v", s)
	}
}
