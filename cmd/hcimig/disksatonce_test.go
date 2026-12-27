package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"hcimig/internal/manager"
	"hcimig/internal/transfer"
)

// A copy reads one disk after another until its manager says how many it may read at
// once. An older manager never does, and one that cannot be reached changes nothing.
func TestTheManagerSaysHowManyDisksAreReadAtOnce(t *testing.T) {
	answer, code := "", 200
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(code)
		fmt.Fprint(w, answer)
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	disks := int32(1)
	for _, x := range []struct {
		answer string
		code   int
		want   int32
	}{
		{`{"ok":true}`, 200, 1},
		{`{"ok":true,"disks_at_once":3}`, 200, 3},
		{`{"ok":true}`, 200, 3},
		{`{"error":"busy","disks_at_once":4}`, 503, 3},
		{`no answer of a manager`, 200, 3},
		{`{"ok":true,"disks_at_once":1}`, 200, 1},
	} {
		answer, code = x.answer, x.code
		tellProgress(c, manager.Report{Job: "j", Progress: &transfer.Progress{}}, &disks, nil)
		if disks != x.want {
			t.Errorf("after %q (%d): %d disks at once, want %d", x.answer, x.code, disks, x.want)
		}
	}
}
