package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// leftRig: a machine on a destination whose platform keeps a deleted VM for a time, and
// what that platform says to the order to delete one.
func leftRig(t *testing.T) (*Manager, *Job, *[]string, *error) {
	t.Helper()
	removed, says := new([]string), new(error)
	dest.Register("left-test", func(map[string]string) (dest.Driver, error) {
		return binDriver{removeDriver{removed: removed, err: says}}, nil
	})
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "left-test", Params: map[string]string{"storage": "ds-1"}}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "left-test", Params: map[string]string{"storage": "ds-1"}}
	mapNode(m, "s1", "erp-01", &Origin{})
	j := &Job{ID: "a", Name: "erp-01", SourceNode: "s1", Destination: "hci-a", State: "synced", Spec: &dest.VMSpec{Name: "erp-01"},
		VM: &dest.VM{ID: "7", Name: "erp-01"}, Made: &MadeWith{Storage: "ds-1"}, Passes: []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 60}}}
	m.Jobs["a"] = j
	return m, j, removed, says
}

func testOn(m *Manager, j *Job, id, name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j.Test = &TestRun{State: "running", Started: time.Now().Add(-time.Hour), VM: &dest.VM{ID: id, Name: name}}
}

// A test start and a new VM that was made again leave whole copies in the platform's
// recycle bin, and nobody heard of them again: the machine's report and its hand-off
// record name them, and the test VM that nobody ended.
func TestTheHandOffSaysWhereCopiesOfTheMachineStillLie(t *testing.T) {
	m, j, _, _ := leftRig(t)
	testOn(m, j, "77", "erp-01-test")
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetTargetRemake(j.ID, &Target{Destination: "hci-b", Datastore: "ds-2"}, nil); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	first := len(j.LeftCopies)
	m.mu.Unlock()
	if first != 2 {
		t.Fatalf("two VMs with a copy were deleted, the record has %d", first)
	}
	testOn(m, j, "78", "erp-01-test2")

	m.mu.Lock()
	defer m.mu.Unlock()
	j.VM, j.State = &dest.VM{ID: "8", Name: "erp-01"}, "done"
	b, _ := json.Marshal(m.handoffOf(j).Copies)
	var got []map[string]interface{}
	json.Unmarshal(b, &got)
	var short []string
	for _, c := range got {
		when := "exists"
		if c["deleted_at"] != nil {
			when = "deleted"
		}
		short = append(short, fmt.Sprintf("%v %v %v %v %s", c["kind"], c["vm"], c["vm_id"], c["destination"], when))
	}
	if s := strings.Join(short, "; "); s != "test erp-01-test2 78 hci-b exists; earlier erp-01 7 hci-a deleted; test erp-01-test 77 hci-a deleted" {
		t.Fatalf("the hand-off record: %s", s)
	}

	points, notes := openKeys(m, j)
	if !contains(points, "testvm") || contains(notes, "testvm") || !contains(notes, "bin") || contains(points, "bin") {
		t.Fatalf("to do: %v, good to know: %v", points, notes)
	}
	r := m.reportOf(j)
	for lang, want := range map[string][]string{
		"en": {"The test VM erp-01-test2 is still on hci-b", `Press "End test"`, "may still be in the platform's recycle bin: earlier new VM erp-01 on hci-a, deleted 20", "; test VM erp-01-test on hci-a, deleted 20"},
		"th": {"VM ทดสอบ erp-01-test2 ยังอยู่บน hci-b", `"จบการทดสอบ"`, "VM ใหม่ตัวก่อน erp-01 บน hci-a ลบเมื่อ 20", "VM ทดสอบ erp-01-test บน hci-a ลบเมื่อ 20"},
	} {
		all := strings.Join(r.todo(reportWords[lang]), "\n")
		for _, w := range want {
			if !strings.Contains(all, w) {
				t.Errorf("%s: %q is missing in\n%s", lang, w, all)
			}
		}
	}

	// The list of many machines: a column at the end, found by its name.
	csv, err := renderReportCSV([]*reportMachine{r})
	if err != nil {
		t.Fatal(err)
	}
	rows := csvRows(t, csv)
	at := colIndex(rows[0], "left_copies")
	if at < 0 || !strings.HasPrefix(rows[1][at], "erp-01-test2 (test, hci-b, exists); erp-01 (earlier, hci-a, deleted 20") {
		t.Fatalf("the CSV: column %d of %v", at, rows)
	}

	// The test ended: hcimig closes that point by itself.
	j.Test = nil
	if points, _ := openKeys(m, j); contains(points, "testvm") {
		t.Fatalf("the test has ended, and it is still to do: %v", points)
	}

	// The report of many machines has one line for all of them.
	m.mu.Unlock()
	page := reportPageOf(t, m, "tz=0")
	m.mu.Lock()
	if !strings.Contains(page, "may still be in the recycle bin: 2.") || strings.Contains(page, "Physical machines among the old ones") {
		t.Fatalf("the report of many machines: %s", page[strings.Index(page, "Good to know"):])
	}
}

// Many test starts: the report names the latest, the record keeps a limited number.
func TestOnlyTheLatestCopiesAreNamed(t *testing.T) {
	m, j, _, _ := leftRig(t)
	for i := 1; i <= leftCopiesMax+3; i++ {
		testOn(m, j, fmt.Sprint(100+i), fmt.Sprintf("erp-01-test%d", i))
		if err := m.Action(j.ID, "test-end", ""); err != nil {
			t.Fatal(err)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if n := len(j.LeftCopies); n != leftCopiesMax || j.LeftCopies[n-1].VM != fmt.Sprintf("erp-01-test%d", leftCopiesMax+3) {
		t.Fatalf("%d kept, the last %+v", n, j.LeftCopies[n-1])
	}
	s := binWords(reportWords["en"], m.handoffOf(j).inBin())
	if !strings.HasPrefix(s, fmt.Sprintf("test VM erp-01-test%d on hci-a, deleted ", leftCopiesMax+3)) || strings.Count(s, "test VM") != leftCopiesNamed || !strings.HasSuffix(s, fmt.Sprintf("and %d more", leftCopiesMax-leftCopiesNamed)) {
		t.Fatalf("named: %s", s)
	}
}

// A new VM into which nothing was copied is no copy, and a platform without a recycle bin
// keeps none.
func TestWhatHoldsNoCopyIsNotNamedAsOne(t *testing.T) {
	m, j, _, _ := leftRig(t)
	m.mu.Lock()
	j.Passes = nil
	m.mu.Unlock()
	if _, err := m.SetTargetRemake(j.ID, &Target{Destination: "hci-b", Datastore: "ds-2"}, nil); err != nil {
		t.Fatal(err)
	}
	dest.Register("left-none", func(map[string]string) (dest.Driver, error) {
		var removed []string
		var err error
		return removeDriver{removed: &removed, err: &err}, nil
	})
	m.mu.Lock()
	m.Dests["hci-b"].Driver = "left-none"
	m.mu.Unlock()
	testOn(m, j, "79", "erp-01-test3")
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.LeftCopies) != 0 {
		t.Fatalf("named as copies: %+v", j.LeftCopies)
	}
}

// Somebody deleted the test VM on the platform: "End test" failed for ever then, and with
// it the machine could not be removed from the list.
func TestATestVMDeletedOnThePlatformCanBeEnded(t *testing.T) {
	m, j, removed, says := leftRig(t)
	testOn(m, j, "77", "erp-01-test")
	*says = fmt.Errorf("%w (HCI: VM (77) does not exist.; it was deleted there or is in HCI's Recycle Bin)", dest.ErrVMGone)
	if err := m.Action(j.ID, "test-end", ""); err != nil {
		t.Fatalf("a test VM that is gone cannot be ended: %v", err)
	}
	m.mu.Lock()
	log, left := strings.Join(j.Log, "\n"), append([]LeftCopy(nil), j.LeftCopies...)
	test := j.Test
	m.mu.Unlock()
	if test != nil || len(*removed) != 0 || !strings.Contains(log, "was no longer on the platform") || strings.Contains(log, "was powered off and removed") {
		t.Fatalf("test %+v, removed %v, record:\n%s", test, *removed, log)
	}
	if len(left) != 1 || !left[0].ByHand {
		t.Fatalf("it may lie in the recycle bin: %+v", left)
	}

	// The new VM, the same: it can be made again.
	if _, err := m.SetTargetRemake(j.ID, &Target{Destination: "hci-b", Datastore: "ds-2"}, nil); err != nil {
		t.Fatalf("a new VM that is gone cannot be made again: %v", err)
	}
	// Any other refusal is still one.
	testOn(m, j, "78", "erp-01-test2")
	*says = errors.New("the task failed: the VM is being backed up")
	if err := m.Action(j.ID, "test-end", ""); err == nil {
		t.Fatal("a refusal was taken for the end of the test")
	}
}

// The test VM is found again only on the destination it was made on.
func TestAMachineWithATestVMKeepsItsDestination(t *testing.T) {
	m, j, _, _ := leftRig(t)
	testOn(m, j, "77", "erp-01-test")
	_, err := m.SetTargetRemake(j.ID, &Target{Destination: "hci-b", Datastore: "ds-1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "this machine has a test VM (erp-01-test): end the test first") {
		t.Fatalf("sent to another destination with a test VM on this one: %v", err)
	}
	m.mu.Lock()
	kept := j.VM != nil && j.Destination == "hci-a"
	m.mu.Unlock()
	if !kept {
		t.Fatal("the new VM was deleted before the refusal")
	}
	// On the same destination the test VM is no hindrance.
	if _, err := m.SetTargetRemake(j.ID, &Target{Destination: "hci-a", Datastore: "ds-2"}, nil); err != nil {
		t.Fatal(err)
	}
	// Before its new VM is made again a rule could send it elsewhere.
	m.mu.Lock()
	j.Target.Rule = "erp"
	m.Mappings = &Mappings{Version: 1, Rules: []*MappingRule{{Name: "erp", Match: MappingMatch{Name: "erp-*"}, Target: Target{Destination: "hci-b"}}}}
	m.mu.Unlock()
	if _, err := m.ApplyRules(j.ID, nil); err == nil || !strings.Contains(err.Error(), "end the test first") {
		t.Fatalf("sent elsewhere by a rule: %v", err)
	}
}

// "Delete the source" says nothing to the owner of a server: its disks
// leave the house with all the data on them.
func TestAPhysicalMachinesDisksAreToBeWiped(t *testing.T) {
	m, j, _, _ := leftRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State, j.SourceAfter = "done", "shutdown"
	words := func(lang string) string { return strings.Join(m.reportOf(j).todo(reportWords[lang]), "\n") }
	for lang, w := range map[string]string{"en": "Delete the source when you are satisfied with the new VM", "th": "ให้ลบต้นทางเมื่อมั่นใจใน VM ใหม่แล้ว"} {
		if s := words(lang); !strings.Contains(s, w) {
			t.Errorf("a VM, %s: %s", lang, s)
		}
	}
	m.Nodes["s1"].Machine.Hardware = &inventory.Hardware{Physical: true, Vendor: "Dell Inc.", Model: "PowerEdge T340"}
	for lang, w := range map[string][2]string{"en": {"wipe or destroy the disks of the old machine", "Delete the source when"}, "th": {"ทำลายดิสก์", "ให้ลบต้นทาง"}} {
		if s := words(lang); !strings.Contains(s, w[0]) || strings.Contains(s, w[1]) {
			t.Errorf("a server, %s: %s", lang, s)
		}
	}
	m.mu.Unlock()
	page := reportPageOf(t, m, "tz=0")
	m.mu.Lock()
	if !strings.Contains(page, "Physical machines among the old ones: 1.") {
		t.Fatalf("the report of many machines: %s", page[strings.Index(page, "Good to know"):])
	}
}
