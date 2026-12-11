package main

import (
	"strings"
	"testing"
	"time"
)

// "ctl cutover" says before the cutover what happens to the source, for
// every kind of source; for a machine started from the hcimig image it said
// nothing (the lab, 2026-12-05).
func TestCutoverNotes(t *testing.T) {
	for _, c := range []struct {
		after          string
		start, keepMAC bool
		kind           string
		want           []string // a part of each note, in order
	}{
		{"", true, false, "runs", []string{"a source that runs keeps running"}},
		{"keep", true, false, "runs", []string{"a source that runs keeps running"}},
		{"keep", true, false, "image", []string{"started from the hcimig image, its own system off"}},
		{"", true, true, "image", []string{"started from the hcimig image", "gets the source's MAC addresses"}},
		{"disconnect", true, true, "image", []string{"gets the source's MAC addresses"}},
		{"disconnect", true, true, "runs", nil},
		{"shutdown", true, true, "runs", nil},
		{"shutdown", true, false, "image", nil},
		{"keep", true, true, "file", nil},
		{"keep", false, true, "runs", nil}, // the new VM is not started
	} {
		got := cutoverNotes("web01", c.after, c.start, c.keepMAC, c.kind, "")
		if len(got) != len(c.want) {
			t.Errorf("%+v: %d note(s), want %d: %q", c, len(got), len(c.want), got)
			continue
		}
		for i, w := range c.want {
			if !strings.HasPrefix(got[i], "note: ") || !strings.Contains(got[i], "web01") || !strings.Contains(got[i], w) {
				t.Errorf("%+v: note %d is %q, want it to say %q", c, i, got[i], w)
			}
		}
	}
}

// "ctl sources": of several entries of one name the one that reports comes
// first, the earlier ones are marked and say when they were last seen.
func TestNodeTable(t *testing.T) {
	now := time.Date(2026, 12, 6, 5, 0, 0, 0, time.UTC)
	at := func(d time.Duration) string { return now.Add(-d).Format(time.RFC3339Nano) }
	ns := []map[string]interface{}{
		{"kind": "agent", "name": "web01", "online": false, "remote": "192.0.2.7", "id": "aaa", "last_seen": at(19 * time.Hour)},
		{"kind": "agent", "name": "db02", "online": false, "remote": "192.0.2.9", "id": "ddd", "last_seen": at(3 * time.Minute)},
		{"kind": "receiver", "name": "mig_web01", "online": true, "remote": "192.0.2.50", "id": "rrr"},
		{"kind": "agent", "name": "web01", "online": true, "remote": "192.0.2.7", "id": "ccc", "last_seen": at(2 * time.Second)},
		{"kind": "agent", "name": "Web01", "online": false, "remote": "192.0.2.7", "id": "bbb", "last_seen": at(72 * time.Hour)},
	}
	got := nodeTable(ns, "agent", now)
	want := []string{"AGENT", "db02 false 192.0.2.9 ddd 3 min ago", "web01 true 192.0.2.7 ccc now", "web01 false 192.0.2.7 aaa 19 h ago earlier entry of this name",
		"Web01 false 192.0.2.7 bbb 3 d ago earlier entry of this name"}
	if len(got) != len(want) {
		t.Fatalf("%d lines: %q", len(got), got)
	}
	for i, w := range want {
		if g := strings.Join(strings.Fields(got[i]), " "); (i == 0 && !strings.HasPrefix(g, w)) || (i > 0 && g != w) {
			t.Errorf("line %d: %q, want %q", i, g, w)
		}
	}
}

// The note follows the machine's address check: with "warn" the new VM is
// started although the address answers (lab r139, ops 9: the note said it
// would not be).
func TestCutoverNoteFollowsTheAddressCheck(t *testing.T) {
	for mode, want := range map[string]string{"": "the new VM is NOT started", "hold": "the new VM is NOT started",
		"warn": "the new VM is started all the same", "off": "does not look for the source's address"} {
		got := cutoverNotes("web01", "keep", true, false, "runs", mode)
		if len(got) != 1 || !strings.Contains(got[0], want) || mode == "warn" && strings.Contains(got[0], "NOT started") {
			t.Errorf("%q: %q", mode, got)
		}
	}
}
