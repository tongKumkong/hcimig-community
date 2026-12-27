package main

import (
	"reflect"
	"testing"
	"time"
)

// "ctl create" says what the manager said at creation, without the time
// stamps and without the lines that say nothing.
func TestCreateNotes(t *testing.T) {
	if _, here := inZone(t, 7); !here {
		return
	}
	local := time.Local
	time.Local = time.FixedZone("", 7*3600)
	defer func() { time.Local = local }()
	got := createNotes([]interface{}{
		"2026-12-05 22:28:33 +07:00 job created for source \"a\": 1 disk(s), firmware bios",
		"2026-12-05 22:28:33 +07:00 this source was migrated before: x was cut over on 2026-12-05 15:28 UTC",
		"2026-12-05 22:28:33 +07:00 preflight: no problems found",
		"2026-12-05 22:28:33 -05:30 preflight: volume E: is read while Windows runs",
		7,
	})
	want := []string{"this source was migrated before: x was cut over on 2026-12-05 22:28 UTC+07:00", "preflight: volume E: is read while Windows runs"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%q", got)
	}
	if n := createNotes(nil); len(n) != 0 {
		t.Fatalf("no log: %q", n)
	}
}
