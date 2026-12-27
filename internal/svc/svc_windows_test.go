package svc

import "testing"

// A real Windows: one that runs in each of them, one that is not there.
func TestServicesOfARealWindows(t *testing.T) {
	got := Look([]string{"EventLog", "hcimig-no-such-service"})
	if s := got["EventLog"]; !s.Up || !s.Auto || s.Gone || s.Error != "" {
		t.Errorf("EventLog: %+v", s)
	}
	if s, ok := got["hcimig-no-such-service"]; !ok || !s.Gone || s.Up {
		t.Errorf("one that is not there: %+v, %v", s, ok)
	}
	if err := Start("hcimig-no-such-service"); err == nil {
		t.Error("it was started")
	}
}
