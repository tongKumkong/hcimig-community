package manager

import (
	"strings"
	"testing"
)

// A destination the manager set up by itself does not change which one a
// job without a named destination gets while a person's own exists.
func TestDefaultDestinationSkipsTheOnesMadeByItself(t *testing.T) {
	m := &Manager{Dests: map[string]*Destination{"manual": {Name: "manual", Driver: "manual"}}}
	pick := func() string {
		d, err := m.defaultDestination()
		if err != nil {
			return "ERR " + err.Error()
		}
		return d
	}
	if got := pick(); got != "manual" {
		t.Fatalf("no destination: %q", got)
	}
	m.Dests["scp-a"] = &Destination{Name: "scp-a", Driver: "scp", Params: map[string]string{"auto": "1"}}
	if got := pick(); got != "scp-a" {
		t.Fatalf("one made by itself and nothing else: %q", got)
	}
	m.Dests["scp-b"] = &Destination{Name: "scp-b", Driver: "scp", Params: map[string]string{"auto": "1"}}
	if got := pick(); !strings.Contains(got, "say which") {
		t.Fatalf("two made by themselves: %q", got)
	}
	m.Dests["hci-1"] = &Destination{Name: "hci-1", Driver: "hci", Params: map[string]string{}}
	if got := pick(); got != "hci-1" {
		t.Fatalf("a person's own beside two made by themselves: %q", got)
	}
	m.Dests["hci-2"] = &Destination{Name: "hci-2", Driver: "hci", Params: map[string]string{}}
	if got := pick(); !strings.Contains(got, "there are 2 destinations (hci-1, hci-2)") {
		t.Fatalf("two of a person's own: %q", got)
	}
}
