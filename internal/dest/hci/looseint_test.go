package hci

import (
	"encoding/json"
	"testing"
)

// HCI 6.12 answers the progress of an image upload as text ("100") and that
// of a VM task as a number; both must be read.
func TestLooseInt(t *testing.T) {
	for in, want := range map[string]int{`100`: 100, `"100"`: 100, `"37.5"`: 37, `12.9`: 12, `"-1"`: -1, `-2`: -2, `""`: 0, `null`: 0, `" 55 "`: 55, `"80%"`: 80} {
		var v struct {
			P looseInt `json:"process"`
		}
		if err := json.Unmarshal([]byte(`{"process":`+in+`}`), &v); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if int(v.P) != want {
			t.Fatalf("%s: got %d, want %d", in, v.P, want)
		}
	}
	var v struct {
		P looseInt `json:"process"`
	}
	if err := json.Unmarshal([]byte(`{"process":"soon"}`), &v); err == nil {
		t.Fatal("text that is not a number must be an error")
	}
}

// Without a policy named in the destination, new VMs get two copies where
// the datastore offers that; a named policy wins; an unknown name falls
// back to the datastore's first.
func TestPickPolicy(t *testing.T) {
	ps := []storagePolicy{{ID: "a1", Name: "3_replica"}, {ID: "b2", Name: "2_replica"}, {ID: "c3", Name: "2_replica_high_performance"}}
	for want, id := range map[string]string{"": "b2", "3_replica": "a1", "2_REPLICA_high_performance": "c3", "c3": "c3", "no-such": "a1"} {
		if got := pickPolicy(ps, want); got != id {
			t.Errorf("want %q: got %s, expected %s", want, got, id)
		}
	}
	if got := pickPolicy([]storagePolicy{{ID: "x", Name: "3_replica"}}, ""); got != "x" {
		t.Errorf("no 2-copy policy on the datastore: got %s", got)
	}
	if pickPolicy(nil, "") != "" {
		t.Error("no policies must give none")
	}
}
