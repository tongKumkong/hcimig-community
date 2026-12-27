package transfer

import (
	"strings"
	"testing"
	"time"
)

// F2 and F5c, the lab, release 145: after its reader was started again, a
// copy that followed a paused one compared every disk in full and no line
// said that the paused copy's part was dropped; and a copy that went on
// from a paused one said "the copy stopped at".
func TestFirstLinesSayWhatBecameOfTheUnfinishedCopy(t *testing.T) {
	at := time.Date(2026, 12, 11, 7, 53, 42, 0, time.UTC)
	// The reader keeps nothing of it (started again since).
	o := SendOptions{Seen: NewSeen(), Earlier: &EarlierPass{At: at, How: "paused"}}
	line, kept := goOn(o, 64<<10, nil, nil, nil, nil)
	if kept != 0 || !strings.Contains(line, "this reader keeps nothing of what the copy paused at 07:53:42 UTC had compared (that is kept only in the memory of the program that read it: it was started again since then, or another one reads now)") {
		t.Errorf("nothing kept: %q", line)
	}
	// Nothing unfinished before this pass: no line.
	if line, _ := goOn(SendOptions{Seen: NewSeen()}, 64<<10, nil, nil, nil, nil); line != "" {
		t.Errorf("nothing before: %q", line)
	}
	// Kept: the line says paused, stopped or broke off, as the manager said.
	for how, want := range map[string]string{"paused": "the copy paused at 07:53:42 UTC had read", "stopped": "the copy stopped at 07:53:42 UTC had read",
		"broke off": "the copy that broke off at 07:53:42 UTC had read"} {
		o := SendOptions{Seen: NewSeen(), Earlier: &EarlierPass{At: at, How: how}, Before: &Unfinished{seen: NewSeen(), at: at}}
		if line, _ := goOn(o, 64<<10, nil, nil, nil, nil); !strings.Contains(line, want) {
			t.Errorf("%s: %q", how, line)
		}
	}
}
