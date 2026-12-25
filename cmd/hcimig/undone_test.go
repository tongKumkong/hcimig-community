package main

import (
	"testing"

	"hcimig/internal/transfer"
)

// The manager gives the memo of the last good copy with every order. This
// process does not go by one that is of its own making and that it knows nothing
// of: the machine was set back to a snapshot with its memory since.
func TestACopyThatWasUndoneIsNotAskedFrom(t *testing.T) {
	const linux, windows = "linux-trace v1|boot=b|sess=5e55|dev=8:0|cut=2", "windows-etw v1|sess=5e55|disk=1 DR1|cut=4"
	for _, tc := range []struct {
		name, token, session string
		want                 bool
	}{
		{"Linux", linux, "5e55", true},
		{"Windows", windows, "5e55", true},
		{"a volume read as a plain disk", "windows-etw plain v1 ; 1:0:512:0:0:0," + windows, "5e55", true},
		{"a copy made before the agent started again", linux, "aaaa", false},
		{"no record kept in this process", linux, "", false},
		{"a copy without a record", "", "5e55", false},
	} {
		if got := undone(&transfer.PassMemo{Changes: []string{"", tc.token}}, tc.session); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
	if undone(nil, "5e55") {
		t.Error("the first copy")
	}
}
