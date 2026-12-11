package source

import (
	"fmt"
	"strings"
	"testing"
)

// F1: a volume read without a shadow copy is in the note, with its reason,
// and no longer counted among those with one.
func TestShadowNoteReadLive(t *testing.T) {
	n := ShadowNote{Mode: ShadowVolumes, Volumes: []string{"C:", "D:", "E:"}, Apart: []string{"E:"}}
	n.readLive("D:", "no shadow copy: Win32_ShadowCopy.Create returned 0x8004230f")
	n.readLive("D:", "said twice")
	n.readLive("E:", "its shadow copy cannot be opened:\n  access denied")
	if strings.Join(n.Volumes, ",") != "C:" || len(n.Apart) != 0 {
		t.Fatalf("volumes %v apart %v", n.Volumes, n.Apart)
	}
	if len(n.Live) != 2 || n.Live[0] != "D: (no shadow copy: Win32_ShadowCopy.Create returned 0x8004230f)" || n.Live[1] != "E: (its shadow copy cannot be opened: access denied)" {
		t.Fatalf("live: %q", n.Live)
	}
	for i := 0; i < 2*shadowLiveMax; i++ {
		n.readLive(fmt.Sprintf("V%d", i), strings.Repeat("x", 1000))
	}
	if len(n.Live) != shadowLiveMax || len(n.Live[5]) > 260 {
		t.Fatalf("bounded: %d, %d", len(n.Live), len(n.Live[5]))
	}
}
