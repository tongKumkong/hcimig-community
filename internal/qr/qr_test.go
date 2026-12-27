package qr

import (
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
)

// The largest text of each version, and one byte more. The codes with this sum were read
// back to these texts by a reader that is not ours (macOS), all of them.
func TestCodesThatAReaderRead(t *testing.T) {
	sum := sha256.New()
	for i, most := range []int{14, 26, 42, 62, 84, 106, 122, 152, 180, 213, 251, 287, 331, 362, 412} {
		text := strings.Repeat("otpauth://totp/", 28)[:most]
		c, err := Encode(text)
		if err != nil || len(c) != 21+4*i {
			t.Fatalf("%d bytes: %d modules, %v", most, len(c), err)
		}
		if n, _ := Encode(text + "x"); i < 14 && len(n) != 25+4*i || i == 14 && n != nil {
			t.Errorf("%d bytes: %d modules", most+1, len(n))
		}
		for _, row := range c {
			l := ""
			for _, dark := range row {
				l += map[bool]string{true: "#", false: "."}[dark]
			}
			fmt.Fprintln(sum, l)
		}
	}
	if got := fmt.Sprintf("%x", sum.Sum(nil)); got != "ac8242a275c6e9df86bf62b0db5fe598dcc4c0d46b063095249f24440a3c25da" {
		t.Errorf("other codes than those that were read: %s", got)
	}
}
