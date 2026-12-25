package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// recordRig: a file server of 16 TiB that its own agent copies. The first
// copy took 62 hours; the last one two minutes, by the record session ab12
// of the agent's program holds in its memory.
func recordRig(t *testing.T) (*Manager, *Job, *Node) {
	t.Helper()
	m, _ := testManager(t)
	m.cfg.Version = "2026.12.24.0900"
	n := enrolRecord(t, m, "2026.12.23.1541", nil)
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Nodes["r"] = &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: now, Secret: "b", JobID: "j1", IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	tok := "windows-etw v1|sess=ab12|disk=0|cut=7"
	m.Jobs["j1"] = &Job{ID: "j1", Name: "files01", SourceNode: n.ID, Receiver: "r", State: "synced", Destination: "manual", Path: "auto", Token: "t",
		Spec: &dest.VMSpec{Name: "files01"}, PassNo: 2, Params: map[string]string{},
		Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{tok}, Sizes: []int64{16 << 40}, Changes: []string{tok}},
		Passes: []Pass{{OK: true, Start: now.Add(-90 * time.Hour), Seconds: 62 * 3600, Compared: 16 << 40},
			{OK: true, Start: now.Add(-3 * time.Minute), Seconds: 120, NotRead: 15 << 40, Compared: 1 << 40}}}
	n.JobID = "j1"
	return m, m.Jobs["j1"], n
}

func enrolRecord(t *testing.T, m *Manager, version string, record *string) *Node {
	t.Helper()
	n, err := m.registerWith(&RegisterReq{Kind: "agent", Name: "files01", Version: version, Service: true, Record: record,
		Machine: &inventory.Machine{Hostname: "files01", Platform: "windows", OS: "Windows Server 2012 R2",
			Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 16 << 40}}, NICs: []inventory.NIC{{Name: "e0", MAC: "00:50:56:00:00:31"}}}},
		"192.0.2.31", m.AgentKey, false)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// The update of an agent ends its program, and with it the record its
// machine's copies go by: it waits, and says what it would cost. It is made
// for a copy that reads everything anyway, and after the cutover.
func TestAnUpdateWaitsForTheRecordInTheAgent(t *testing.T) {
	m, j, n := recordRig(t)
	for i := 0; i < 3; i++ {
		if q := pollAs(t, m, n, "", nil); len(q) != 0 {
			t.Fatalf("poll %d: the agent was ordered %q, and its record of 16 TiB is gone", i, kinds(q))
		}
	}
	m.mu.Lock()
	u := n.Updating
	if u == nil || u.PutOff == "" || u.CostS != 62*3600 || u.Tries != 0 {
		t.Fatalf("the agent's page does not say that the update waits, and what it would cost: %+v", u)
	}
	if why, _ := m.agentUpdateGate(n); why != "" {
		t.Errorf("copies wait for an update that is not made: %s", why)
	}
	// A verify reads everything in any case: the update goes first.
	j.RehashNext = true
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	if j.State == "syncing" || j.SourceWait == nil {
		t.Errorf("the verify did not wait for the update: %s", j.State)
	}
	m.mu.Unlock()
	if q := pollAs(t, m, n, "", nil); kinds(q) != "update " {
		t.Errorf("before a copy that reads everything the agent was ordered %q", kinds(q))
	}
}

func TestAnUpdateThatWaitedIsMadeAfterTheCutover(t *testing.T) {
	m, j, n := recordRig(t)
	pollAs(t, m, n, "", nil)
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	if q := pollAs(t, m, n, "", nil); kinds(q) != "update " {
		t.Errorf("after the cutover the agent was ordered %q", kinds(q))
	}
}

// A machine whose record is not used loses nothing by an update.
func TestAnUpdateWithoutARecordDoesNotWait(t *testing.T) {
	for name, change := range map[string]func(*Job){
		"no copy yet":         func(j *Job) { j.Memo = nil },
		"record switched off": func(j *Job) { j.Params["change_record"] = RecordOff },
		"record proven wrong": func(j *Job) { j.NoMemo = true },
		"a platform's record": func(j *Job) { j.Memo.Changes[0], j.Memo.Tokens[0] = "52 aa/7", "cid" },
	} {
		m, j, n := recordRig(t)
		m.mu.Lock()
		change(j)
		m.mu.Unlock()
		if q := pollAs(t, m, n, "", nil); kinds(q) != "update " {
			t.Errorf("%s: the agent was ordered %q", name, kinds(q))
		}
	}
}

// A person can have the update now, and the record says what it costs.
func TestAPersonOrdersTheUpdateThatWaits(t *testing.T) {
	m, j, n := recordRig(t)
	pollAs(t, m, n, "", nil)
	if err := m.Action(j.ID, "update-agent", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	last := j.Log[len(j.Log)-1]
	u := *n.Updating
	m.mu.Unlock()
	if !strings.Contains(last, "62 h") || u.PutOff != "" || u.Tries != 1 {
		t.Errorf("the update: %+v, the record: %s", u, last)
	}
	if q := pollAs(t, m, n, "", nil); kinds(q) != "update " {
		t.Errorf("the agent was ordered %q", kinds(q))
	}
	if err := m.Action(j.ID, "update-agent", ""); err == nil {
		t.Error("a second order while the update runs was taken")
	}
	// The new program has no record: the job knows it before any copy.
	n = enrolRecord(t, m, "2026.12.24.0900", new(string))
	m.mu.Lock()
	defer m.mu.Unlock()
	if n.Updating != nil || j.RecordLost == nil || !j.RecordLost.Source {
		t.Errorf("after the update: %+v, record lost %+v", n.Updating, j.RecordLost)
	}
}

// A new start of the agent's program: the forecast and the start of a
// planned cutover count the copy that reads everything.
func TestAnAgentStartedAnewHasNoRecord(t *testing.T) {
	other := "cd34"
	for name, record := range map[string]*string{"an agent that says so": new(string), "another session": &other, "an agent from before this": nil} {
		m, j, _ := recordRig(t)
		m.mu.Lock()
		at := time.Now().Add(200 * time.Hour)
		j.CutoverPlan = &at
		if f := m.forecastFor(j); f.CompareFirst || f.Reads != "written" {
			t.Fatalf("not the case that is meant: %+v", f)
		}
		m.mu.Unlock()
		enrolRecord(t, m, "2026.12.23.1541", record)
		m.mu.Lock()
		f := m.forecastFor(j)
		if j.RecordLost == nil || !f.CompareFirst || f.CompareSeconds != 62*3600 || f.CompareAt == nil {
			t.Errorf("%s: record lost %+v, the forecast %+v", name, j.RecordLost, f)
		} else if ahead := at.Sub(*f.CompareAt); ahead < 90*time.Hour {
			t.Errorf("%s: the copy of 62 h starts %s before the planned time", name, ahead)
		} else if !strings.Contains(f.Why, "the agent on the source") {
			t.Errorf("%s: the forecast says %q", name, f.Why)
		}
		if last := j.Log[len(j.Log)-1]; strings.Contains(last, "will not start") || !strings.Contains(last, "62 h") {
			t.Errorf("%s: the record says %s", name, last)
		}
		m.mu.Unlock()
	}
}

func TestARecordLostTooLateForThePlanIsSaid(t *testing.T) {
	m, j, _ := recordRig(t)
	at := time.Now().Add(10 * time.Hour)
	m.mu.Lock()
	j.CutoverPlan = &at
	m.mu.Unlock()
	enrolRecord(t, m, "2026.12.23.1541", new(string))
	m.mu.Lock()
	defer m.mu.Unlock()
	if last := j.Log[len(j.Log)-1]; !strings.Contains(last, "will not start in time") {
		t.Errorf("a compare of 62 h before a cutover in 10 h: %s", last)
	}
}

// The session can end while the program runs on (another program took it, the
// events were lost for good): the polls say so. One poll is not taken for
// it: it may have left before the copy that started the session.
func TestARecordThatEndedIsHeardWithThePolls(t *testing.T) {
	m, j, n := recordRig(t)
	m.mu.Lock()
	n.Version = m.cfg.Version
	m.mu.Unlock()
	say := func(sess string) *RecordLost {
		var w nodeWord
		if err := json.Unmarshal([]byte(`{"order":"","record":"`+sess+`"}`), &w); err != nil {
			t.Fatal(err)
		}
		if _, err := m.pollCtx(ctxT(t), n.ID, n.Secret, w, time.Millisecond); err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return j.RecordLost
	}
	for i := 0; i < 3; i++ {
		if say("ab12") != nil {
			t.Fatal("the record of the last copy counts as lost")
		}
	}
	if say("") != nil || say("ab12") != nil {
		t.Fatal("one poll was enough")
	}
	if say("") != nil || say("") == nil {
		t.Error("the record ended and nothing in the manager knows it")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Memo != nil {
		t.Error("the next copy is still given the token of a session that is over")
	}
	lines := 0
	for _, l := range j.Log {
		if strings.Contains(l, "no record any more") {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("%d lines in the record", lines)
	}
}
