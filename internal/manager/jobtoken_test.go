package manager

import (
	"strings"
	"testing"
)

// A job's token goes to its nodes only: not in the job, the state or the
// bundle a person downloads.
func TestJobTokenNotShown(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	mapNode(m, "k1", "app-k1", &Origin{Site: "local"})
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "k1", Destination: "hci-a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/api/jobs/" + j.ID, "/api/state", "/api/state?slim=1", "/api/machines"} {
		_, b := apiDo(t, m, "GET", srv.URL+p, "")
		if strings.Contains(string(b), j.Token) {
			t.Fatalf("%s shows the job's token", p)
		}
	}
}
