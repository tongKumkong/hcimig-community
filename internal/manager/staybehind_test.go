package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// Disks a machine uses and no copy has (a Nutanix volume group's): named by
// the pre-check with their size, and a cutover, also a planned one, is refused
// until a person says that they stay behind on purpose. One disk more needs a
// word of its own.
func TestDisksThatStayBehind(t *testing.T) {
	m, j, src := winRig(t)
	on := `volume group "sql-data"`
	m.mu.Lock()
	src.Machine.StayBehind = []inventory.OtherDisk{{Name: "sql-data disk 0", Size: 600 << 30, On: on}, {Name: "sql-data disk 1", Size: 424 << 30, On: on}}
	j.State = "synced"
	pf := strings.Join(Preflight(src.Machine), "\n")
	m.mu.Unlock()
	said := `2 disks, 1.0 TiB, on volume group "sql-data"`
	if !strings.Contains(pf, "not copied: "+said) || !strings.Contains(pf, "agent inside it") {
		t.Fatalf("pre-check:\n%s", pf)
	}
	refused := func(when string) {
		t.Helper()
		if err := m.Action(j.ID, "cutover", ""); err == nil || !strings.Contains(err.Error(), "would start without them") || !strings.Contains(err.Error(), "accept-stay-behind yes") {
			t.Fatalf("%s: cutover not refused: %v", when, err)
		}
	}
	refused("not asked yet")
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil || !strings.Contains(err.Error(), said) {
		t.Fatalf("planned cutover not refused: %v", err)
	}
	if err := m.Action(j.ID, "accept-stay-behind", "maybe"); err == nil {
		t.Fatal("a word it does not know")
	}
	if err := m.Action(j.ID, "accept-stay-behind", "yes"); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy(j.ID, "accept-stay-behind", "yes", "alice")
	m.mu.Lock()
	c := m.cutoverCheckOf(j).StayHold
	if m.cutoverHold(j) != "" || c == nil || c.Holds || c.AcceptedBy != "alice" || len(c.Disks) != 2 {
		t.Errorf("after the word: %q, %+v", m.cutoverHold(j), c)
	}
	m.freezeDisks(j, src)
	if _, left := diskSplit(j, src.Machine); len(left) != 2 || left[0].Bytes != 600<<30 || !strings.Contains(left[0].Name, "sql-data disk 0") {
		t.Errorf("the record's disks left out: %+v", left)
	}
	src.Machine.StayBehind = append(src.Machine.StayBehind, inventory.OtherDisk{Name: "sql-log disk 0", Size: 1 << 30, On: `volume group "sql-log"`})
	m.mu.Unlock()
	refused("one more disk")
	if err := m.Action(j.ID, "accept-stay-behind", "no"); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	src.Machine.StayBehind = nil
	if j.StayBehind != nil || m.cutoverHold(j) != "" || m.cutoverCheckOf(j).StayHold != nil {
		t.Errorf("no such disk any more: %+v", j.StayBehind)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "accept-stay-behind", "yes"); err == nil {
		t.Error("nothing to confirm, and it was taken")
	}
}
