package source

import "testing"

func TestAWindowsOnARMIsNotAnOrdinaryPC(t *testing.T) {
	for _, c := range []struct {
		self   string
		native uint16
		want   string
	}{
		{"amd64", 0xAA64, "arm64"}, // Windows 11 on ARM runs the x64 program
		{"386", 0xAA64, "arm64"},
		{"amd64", 0x8664, "amd64"},
		{"386", 0x8664, "386"}, // the 32-bit program on a 64-bit Windows
		{"amd64", 0, "amd64"},  // Windows did not say
	} {
		if got := archOf(c.self, peArch(c.native)); got != c.want {
			t.Errorf("a program for %s on %#x: %s, want %s", c.self, c.native, got, c.want)
		}
	}
}
