package manager

import "testing"

// Copies started on a wave whose machines first get their new VMs (in
// line) or wait their turn: the wave is no longer "planned" (found by the
// console's walk-through: "Planned, not started 600" after Start copies).
func TestWaveStartedIsNotPlanned(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	for _, id := range []string{"s1", "s2", "s3"} {
		mapNode(m, id, "app-"+id, &Origin{Site: "local"})
	}
	m.mu.Unlock()
	if code, b := apiPost(t, m, srv.URL+"/api/waves", `{"name":"wave-one"}`); code != 200 {
		t.Fatalf("create: %s", b)
	}
	for _, s := range []string{"s1", "s2", "s3"} {
		if _, err := m.CreateJob(&Job{SourceNode: s, Destination: "hci-a", Wave: "wave-one"}); err != nil {
			t.Fatal(err)
		}
	}
	m.mu.Lock()
	st, c := m.waveState("wave-one")
	m.mu.Unlock()
	if st != "planned" || c.New != 3 {
		t.Fatalf("before: %s %+v", st, c)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/waves/wave-one/start-copies", `{}`); code != 200 {
		t.Fatalf("start: %d %s", code, b)
	}
	m.mu.Lock()
	st, c = m.waveState("wave-one")
	m.mu.Unlock()
	// (Where the test's destination has already refused the new VMs they are
	// problems, and the wave says that it stopped.)
	if st == "planned" || c.New != 0 || c.Copying+c.Problems != 3 {
		t.Fatalf("after Start copies: %s %+v", st, c)
	}
}
