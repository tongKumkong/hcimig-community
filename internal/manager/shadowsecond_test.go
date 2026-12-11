package manager

import (
	"strings"
	"testing"
)

// P3 of the lab on release 142: sqlwriter.exe was ended during the first
// set, which was given up; the second set was taken without SqlServerWriter.
// From release 143 the agent names it failed in that copy's set; the
// manager's rules for a set that is less than every writer then apply: the
// job's shadow note (ctl job), the report's row, and for a final copy the
// source.vss warning.
func TestSecondSetWithoutAWriterIsWeak(t *testing.T) {
	m, j, src := winRig(t)
	failed := "SqlServerWriter (failed at the first try: its program ended during the copy: its data was not closed for it; this copy's set was taken without it: SQL Server's databases are as after a power cut; SQL Server recovers them at its start)"
	n := &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}, Writers: []string{"NTDS", "System Writer"}, Failed: []string{failed},
		Why: "second try; the first: these writers failed: SqlServerWriter (its program ended during the copy: its data was not closed for it)"}
	if !shadowWeak(n) {
		t.Fatal("a set without a writer that failed at the first try is weak")
	}
	m.mu.Lock()
	j.State = "synced"
	if err := m.startPass(j, true); err != nil {
		m.mu.Unlock()
		t.Fatal(err)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: n}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Shadow == nil || len(j.Shadow.Failed) != 1 || !strings.HasPrefix(j.Shadow.Failed[0], "SqlServerWriter (failed at the first try") {
		t.Fatalf("the job's shadow note: %+v", j.Shadow)
	}
	log := strings.Join(j.Log, "\n")
	if !strings.Contains(log, "the FINAL copy of this Windows machine was read from one shadow copy set") ||
		!strings.Contains(log, "did NOT do their part: SqlServerWriter (failed at the first try") {
		t.Fatalf("no final-copy warning:\n%s", log)
	}
	if w := shadowWords(j.Shadow); !strings.Contains(w, "SQL Server recovers them at its start") {
		t.Fatalf("words: %s", w)
	}
}
