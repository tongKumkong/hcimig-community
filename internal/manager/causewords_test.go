package manager

import (
	"reflect"
	"testing"
)

// Every cause the rows can carry has a key and its parameters for the
// console, and its English sentence for the CLI.
func TestCauseWords(t *testing.T) {
	for cause, want := range map[string]causeWords{
		"other-manager:0a1b2c3d":      {"cause.other-manager", map[string]string{"manager": "0a1b2c3d"}},
		"collector-offline:col-north": {"cause.collector-offline", map[string]string{"collector": "col-north"}},
		"source-offline:local":        {"cause.source-offline.local", nil},
		"source-offline:site-east":    {"cause.source-offline", map[string]string{"where": "site-east"}},
		"source-set-back":             {"cause.source-set-back", nil},
		"source-put-back":             {"cause.source-put-back", nil},
		"receiver-offline:hci-a":      {"cause.receiver-offline", map[string]string{"destination": "hci-a"}},
		"connection-locked:vc-north":  {"cause.connection-locked", map[string]string{"connection": "vc-north"}},
		"destination-blocked:hci-a":   {"cause.destination-blocked", map[string]string{"destination": "hci-a"}},
		"destination-full:hci-a":      {"cause.destination-full", map[string]string{"destination": "hci-a"}},
		"handover:admin":              {"cause.handover.admin", nil},
		"handover:tenant-one":         {"cause.handover", map[string]string{"tenant": "tenant-one"}},
		"retrying:copy.disk":          {"cause.retrying", map[string]string{"step": "copy.disk"}},
		"retrying:source.space":       {"cause.wait.space", nil},
		"retrying:source.held":        {"cause.wait.held", nil},
		"retrying:source.gone":        {"cause.wait.gone", nil},
		"retrying:source.silent":      {"cause.wait.silent", nil},
		"retrying:source.moved":       {"cause.wait.moved", nil},
		"failed:pass.done":            {"cause.failed.copy", nil},
		"retrying:pass.done":          {"cause.retrying.copy", nil},
		"retrying:source.away":        {"cause.wait.away", nil},
		"failed:source.held":          {"cause.failed", map[string]string{"step": "source.held"}},
		"failed:finalize.initramfs":   {"cause.failed", map[string]string{"step": "finalize.initramfs"}},
	} {
		if got := causeParts(cause); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", cause, got, want)
		}
		if causeText(cause) == cause {
			t.Errorf("%s has no English sentence", cause)
		}
	}
}
