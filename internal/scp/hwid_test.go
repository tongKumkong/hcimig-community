package scp

import (
	"encoding/json"
	"testing"
)

// The record of a VM names its hardware id only when it was made with a given one (seen
// on SCP 6.12). For every other VM it is not known, and nothing is made up.
func TestHardwareIDFromTheRecord(t *testing.T) {
	const id = "42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77"
	for rec, want := range map[string]string{
		`{"id":"a","advance_param":{"use_uuid":1,"uuid":"42302F7D-0B13-49A5-B3C1-AA5E1F3B0A77"}}`:    id,
		`{"id":"a","advance_param":{"use_uuid":"1","uuid":"42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77"}}`:  id,
		`{"id":"a","advance_param":{"use_uuid":true,"uuid":"42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77"}}`: id,
		`{"id":"a","advance_param":{"use_uuid":0,"uuid":"42302f7d-0b13-49a5-b3c1-aa5e1f3b0a77"}}`:    "",
		`{"id":"a","advance_param":{"use_uuid":0}}`:                                                  "",
		`{"id":"a","advance_param":{"uuid":null,"use_uuid":1}}`:                                      "",
		`{"id":"a"}`: "",
	} {
		var r serverRow
		if err := json.Unmarshal([]byte(rec), &r); err != nil {
			t.Fatalf("%s: %v", rec, err)
		}
		if got := r.server().UUID; got != want {
			t.Errorf("%s: %q, want %q", rec, got, want)
		}
	}
}
