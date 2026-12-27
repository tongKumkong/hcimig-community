package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A source that had a second copy elsewhere: one thing left to do, for each machine
// once and for many of them in one line.
func TestSecondCopyIsLeftToDo(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	var l []*reportMachine
	for _, c := range [][2]string{{"web-01", "Hyper-V Replica"}, {"web-02", "vSphere Replication"}, {"web-03", ""}} {
		n := &Node{ID: "n-" + c[0], Kind: "agent", Name: c[0], LastSeen: time.Now(), Machine: &inventory.Machine{Hostname: c[0], OS: "Windows Server 2019 Standard", SecondCopy: c[1]}}
		j := &Job{ID: c[0], Name: c[0], SourceNode: n.ID, State: "done", Created: time.Now()}
		m.Nodes[n.ID], m.Jobs[j.ID] = n, j
		if p, _ := openKeys(m, j); contains(p, "second") != (c[1] != "") {
			t.Errorf("%s: %v", c[0], p)
		}
		l = append(l, m.reportOf(j))
	}
	for lang, want := range map[string]string{"en": "was set up elsewhere, with Hyper-V Replica. The new VM has none yet", "th": "ไว้ที่อื่น ด้วย Hyper-V Replica แต่ VM ใหม่ยังไม่มี"} {
		if got := strings.Join(l[0].todo(reportWords[lang]), "\n"); strings.Count(got, want) != 1 {
			t.Errorf("%s: %s", lang, got)
		}
	}
	c := reportCtx{w: reportWords["en"], z: time.UTC}
	n := 0
	for _, x := range c.summary(l, reportOptions{Brief: true}).Todo {
		if strings.Contains(string(x.T), "second copy") {
			n++
			if !strings.Contains(string(x.Sub), "2 machines") || strings.Contains(string(x.T), "Hyper-V") {
				t.Errorf("%+v", x)
			}
		}
	}
	if n != 1 {
		t.Errorf("said %d times", n)
	}
}
