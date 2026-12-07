package source

import "testing"

func TestInstalledOr(t *testing.T) {
	for _, c := range []struct{ installed, usable, want int64 }{
		{4096, 3660, 4096},    // the usual case
		{0, 3660, 3660},       // not known
		{2048, 3660, 3660},    // less than what is usable: not believable
		{65536, 3660, 3660},   // far more: memory blocks of a host, a balloon
		{65536, 64205, 65536}, // large machine
	} {
		if got := installedOr(c.installed, c.usable); got != c.want {
			t.Errorf("installed %d, usable %d: got %d, want %d", c.installed, c.usable, got, c.want)
		}
	}
}
