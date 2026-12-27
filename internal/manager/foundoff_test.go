package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// offWorld: a connection with VMs of which some are switched off, and what adds them.
func offWorld(t *testing.T) (*Manager, string, *[]vmRow) {
	t.Helper()
	m, srv := testManager(t)
	var calls int32
	rows := &[]vmRow{
		{Ref: "vm-1", Name: "web01", Power: "poweredOn", CPUs: 2, MemoryMB: 4096},
		{Ref: "vm-2", Name: "acc2009", Power: "poweredOff", CPUs: 2, MemoryMB: 4096},
		{Ref: "vm-3", Name: "till-spare", Power: "suspended", CPUs: 1, MemoryMB: 1024},
		{Ref: "vm-4", Name: "erp01", Power: "poweredOn", CPUs: 8, MemoryMB: 32768},
		{Ref: "vm-5", Name: "odd01", CPUs: 1, MemoryMB: 1024}, // its platform did not say
	}
	connKinds["off-test"] = listKind{rows: rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "off-test") })
	m.mu.Lock()
	m.Conns["lab"] = &Connection{Name: "lab", Kind: "off-test", URL: "https://vc.example.test/sdk", password: "x"}
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.mu.Unlock()
	m.attachFn = func(c *Connection, ref, name string) error {
		_, err := m.register(&RegisterReq{Kind: "agent", Name: name, SourceURL: c.URL, VMRef: ref, Machine: &inventory.Machine{Platform: "vmware", OS: "Debian",
			Firmware: "bios", CPUs: 1, MemoryMB: 512, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}},
			NICs: []inventory.NIC{{Name: "eth0", Network: "VM Network"}}}}, "127.0.0.1")
		return err
	}
	return m, srv.URL, rows
}

// jobOf: the migration of the machine of that name.
func jobOf(t *testing.T, m *Manager, name string) *Job {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.Jobs {
		if n := m.Nodes[j.SourceNode]; n != nil && n.Name == name {
			return j
		}
	}
	t.Fatalf("no migration of %s", name)
	return nil
}

// stays: whether the new VM of j is left off at the cutover, and whether that is because
// its source was found off.
func stays(t *testing.T, m *Manager, j *Job, off, found bool) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.StartDest == off || (j.FoundOff != nil) != found || j.OffStaysOff {
		t.Errorf("%s: started %v, found off %v (asked %v); want started %v, found off %v", j.Name, j.StartDest, j.FoundOff, j.OffStaysOff, !off, found)
	}
}

// An accounting server that was switched off years ago was started on the new platform
// without a word, and sent its mails once more. The new VM of a machine that is off when
// it is added is left off too; who starts what is off asks for it.
func TestTheNewVMOfAMachineThatIsOffStaysOff(t *testing.T) {
	add := func(t *testing.T, m *Manager, url, setup string) Batch {
		t.Helper()
		code, body := apiPost(t, m, url+"/api/jobs/batch", `{"connection":"lab","refs":["vm-1","vm-2","vm-3","vm-4","vm-5"],"setup":{"destination":"hci-a",`+setup+`}}`)
		var b Batch
		json.Unmarshal(body, &b)
		if code != 202 {
			t.Fatalf("%d %s", code, body)
		}
		if b = waitBatch(t, m, url, b.ID); b.Added != 5 {
			t.Fatalf("%+v", b)
		}
		return b
	}
	t.Run("asked so", func(t *testing.T) {
		m, url, _ := offWorld(t)
		if b := add(t, m, url, `"start_destination":true,"off_stays_off":true`); b.LeftOff != 2 {
			t.Errorf("the batch counts %d machines that are off, want 2", b.LeftOff)
		}
		for name, off := range map[string]bool{"web01": false, "acc2009": true, "till-spare": true, "erp01": false, "odd01": false} {
			stays(t, m, jobOf(t, m, name), off, off)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[jobID(m, "acc2009")]
		if l := strings.Join(j.Log, "\n"); !strings.Contains(l, "the source is switched off, so the new VM is left off too at the end of the cutover") {
			t.Errorf("the record does not say why:\n%s", l)
		}
		if l := strings.Join(m.Jobs[jobID(m, "web01")].Log, "\n"); strings.Contains(l, "left off") {
			t.Errorf("said of one that runs:\n%s", l)
		}
	})
	t.Run("a script from before", func(t *testing.T) {
		m, url, _ := offWorld(t)
		if b := add(t, m, url, `"start_destination":true`); b.LeftOff != 0 {
			t.Errorf("%d", b.LeftOff)
		}
		stays(t, m, jobOf(t, m, "acc2009"), false, false)
	})
	t.Run("never started, as chosen", func(t *testing.T) {
		m, url, _ := offWorld(t)
		add(t, m, url, `"off_stays_off":true`)
		stays(t, m, jobOf(t, m, "acc2009"), true, false)
		stays(t, m, jobOf(t, m, "web01"), true, false)
	})
}

func jobID(m *Manager, name string) string {
	for id, j := range m.Jobs {
		if n := m.Nodes[j.SourceNode]; n != nil && n.Name == name {
			return id
		}
	}
	return ""
}

// One machine, added on its own: the page is told that it is off, and the request says
// what happens then.
func TestOneMachineThatIsOffIsAdded(t *testing.T) {
	m, url, _ := offWorld(t)
	c := m.Conns["lab"]
	if err := m.attachFn(c, "vm-2", "acc2009"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.listConn(c, 0); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	var n *Node
	for _, x := range m.Nodes {
		if x.Name == "acc2009" {
			n = x
		}
	}
	m.mu.Unlock()
	hdr := map[string]string{"Authorization": "Bearer " + m.Admin}
	for _, path := range []string{"/api/nodes?free=1", "/api/nodes/" + n.ID, "/api/state"} {
		if _, s := get(t, url+path, hdr); !strings.Contains(s, `"off":true`) {
			t.Errorf("%s does not say that this source is off: %.300s", path, s)
		}
	}
	code, body := apiPost(t, m, url+"/api/jobs", `{"source_node":"`+n.ID+`","destination":"hci-a","start_destination":true,"off_stays_off":true}`)
	if code != 200 || !strings.Contains(string(body), "the new VM is left off too") {
		t.Fatalf("%d %s", code, body)
	}
	j := jobOf(t, m, "acc2009")
	stays(t, m, j, true, true)
	_, s := get(t, url+"/api/jobs/"+j.ID, hdr)
	if !strings.Contains(s, `"source_off":true`) || !strings.Contains(s, `"source_found_off":{"at":`) || strings.Contains(s, "off_stays_off") {
		t.Errorf("its page is told: %.400s", s)
	}
	if _, s := get(t, url+"/api/state?ids="+j.ID, hdr); !strings.Contains(s, `"source_off":true`) {
		t.Errorf("the state: %.400s", s)
	}
}

// Off says nothing of a machine that has to be off to be read, of a disk image file, and
// of a source that no platform speaks for; and where a person operates the destination
// hcimig starts nothing anyway.
func TestSourcesWhosePowerSaysNothing(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "", true, "")
	src.Power, src.PowerAt = "off", time.Now()
	m.Dests["by-hand"] = &Destination{Name: "by-hand", Driver: "manual"}
	try := func(what string, want bool, mod func(j *Job)) {
		t.Helper()
		was := *src
		mc := *src.Machine
		src.Machine = &mc
		j := &Job{ID: "j", Name: "j", SourceNode: "src", Destination: "d", StartDest: true, OffStaysOff: true}
		mod(j)
		m.offToo(j, src)
		if (j.FoundOff != nil) != want || j.StartDest == want {
			t.Errorf("%s: left off %v, started %v", what, j.FoundOff != nil, j.StartDest)
		}
		*src = was
	}
	try("a VM read through its platform", true, func(*Job) {})
	try("one that runs", false, func(*Job) { src.Power = "on" })
	try("nobody knows", false, func(*Job) { src.Power = "" })
	try("on the boot image", false, func(*Job) { src.Machine.BootImage = true })
	try("a disk image file", false, func(*Job) { src.Machine.Platform = "image" })
	try("an agent in it", false, func(*Job) { src.VMRef = "" })
	try("a destination a person operates", false, func(j *Job) { j.Destination = "by-hand" })
	try("not asked for", false, func(j *Job) { j.OffStaysOff = false })
}

// It goes by the machine, not by the day it was added: seen running before its cutover,
// its new VM is started like every other; one that goes off for the move was at work.
func TestAMachineThatIsSeenRunningIsStarted(t *testing.T) {
	m, url, rows := offWorld(t)
	code, body := apiPost(t, m, url+"/api/jobs/batch", `{"connection":"lab","refs":["vm-1","vm-2","vm-3"],"setup":{"destination":"hci-a","start_destination":true,"off_stays_off":true}}`)
	var b Batch
	json.Unmarshal(body, &b)
	if code != 202 || waitBatch(t, m, url, b.ID).LeftOff != 2 {
		t.Fatalf("%d %s", code, body)
	}
	acc, till, web := jobOf(t, m, "acc2009"), jobOf(t, m, "till-spare"), jobOf(t, m, "web01")
	list := func() {
		t.Helper()
		time.Sleep(2 * time.Millisecond) // a list that began after the machine was added
		if _, err := m.listConn(m.Conns["lab"], 0); err != nil {
			t.Fatal(err)
		}
	}
	list() // nothing changed
	stays(t, m, acc, true, true)
	(*rows)[1].Power, (*rows)[0].Power = "poweredOn", "poweredOff"
	list()
	stays(t, m, acc, false, false)
	stays(t, m, web, false, false) // off for the move
	stays(t, m, till, true, true)
	m.mu.Lock()
	if n := logCount(acc, "the source was seen running"); n != 1 {
		t.Errorf("the record says so %d times:\n%s", n, strings.Join(acc.Log, "\n"))
	}
	// The reader of a copy opens the VM and finds it running.
	src := m.Nodes[till.SourceNode]
	till.PassNo, till.State = 1, "syncing"
	sec := src.Secret
	m.mu.Unlock()
	if err := m.report(src.ID, sec, &Report{Job: till.ID, Pass: 1, SourcePower: "on", SourcePowerAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stays(t, m, till, false, false)
	// Off again: it was in use.
	if err := m.report(src.ID, sec, &Report{Job: till.ID, Pass: 1, SourcePower: "off", SourcePowerAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	stays(t, m, till, false, false)
}

// An older word, or one that comes when the final copy is over, changes nothing.
func TestWhatIsSeenTooEarlyOrTooLate(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.source("src-a", "", true, "")
	at := time.Now().Add(-time.Hour)
	for what, c := range map[string]struct {
		mod  func(j *Job)
		off  bool
		seen time.Time
		want bool
	}{
		"before a cutover":            {func(*Job) {}, false, time.Now(), false},
		"still off":                   {func(*Job) {}, true, time.Now(), true},
		"an older word":               {func(*Job) {}, false, at.Add(-time.Minute), true},
		"cut over":                    {func(j *Job) { j.State = "done" }, false, time.Now(), true},
		"its final copy was made":     {func(j *Job) { j.State, j.StartRefused = "failed", "x" }, false, time.Now(), true},
		"a copy failed":               {func(j *Job) { j.State = "failed" }, false, time.Now(), false},
		"its final copy begins":       {func(j *Job) { j.State = "cutover" }, false, time.Now(), false},
		"a machine that is another's": {func(j *Job) { j.SourceNode = "other" }, false, time.Now(), true},
	} {
		j := &Job{ID: "a", Name: "a", SourceNode: "src-a", Destination: "d", State: "synced", FoundOff: &FoundOff{At: at}}
		c.mod(j)
		m.Jobs["a"] = j
		src := m.Nodes["src-a"]
		src.JobID, src.Power, src.PowerAt = "a", "", time.Time{}
		m.notePower(src, c.off, c.seen)
		if (j.FoundOff != nil) != c.want || j.StartDest == c.want {
			t.Errorf("%s: stays off %v, started %v; want stays off %v", what, j.FoundOff != nil, j.StartDest, c.want)
		}
	}
}

// Which list of VMs says that a machine runs: one of its own connection that began after
// the machine was found off. In its cutover its reader's word counts, not a list.
func TestWhichListSaysThatAMachineRuns(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "", true, "")
	src.Conn, src.VMRef, src.JobID = "lab", "vm-2", "a"
	at := time.Now().Add(-time.Hour)
	for what, x := range map[string]struct {
		conn, state, power string
		ended              time.Duration // after it was found off; the list took a minute
		off                bool
	}{
		"its own":                {"lab", "synced", "poweredOn", 20 * time.Minute, false},
		"still off":              {"lab", "synced", "poweredOff", 20 * time.Minute, true},
		"another connection's":   {"other", "synced", "poweredOn", 20 * time.Minute, true},
		"begun before":           {"lab", "synced", "poweredOn", 30 * time.Second, true},
		"while its cutover runs": {"lab", "cutover", "poweredOn", 20 * time.Minute, true},
	} {
		j := &Job{ID: "a", Name: "a", SourceNode: "src", Destination: "d", State: x.state, FoundOff: &FoundOff{At: at}}
		m.Jobs["a"] = j
		m.offListed(&Connection{Name: x.conn}, &listing{At: at.Add(x.ended), Took: time.Minute, Rows: []vmRow{{Ref: "vm-2", Power: x.power}}, byRef: map[string]int{"vm-2": 0}})
		if (j.FoundOff != nil) != x.off || j.StartDest == x.off {
			t.Errorf("%s: stays off %v, started %v", what, j.FoundOff != nil, j.StartDest)
		}
	}
}

// What a person says in the machine's settings stands, whatever the source does then.
func TestAPersonsWordOnTheStartStands(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src-a", "", true, "")
	src.JobID = "a"
	job := func() *Job {
		j := &Job{ID: "a", Name: "a", SourceNode: "src-a", Destination: "d", State: "synced", FoundOff: &FoundOff{At: time.Now().Add(-time.Hour)}}
		m.Jobs["a"] = j
		return j
	}
	j := job()
	if err := m.setSettings(j, `{"start_destination":false}`); err != nil {
		t.Fatal(err)
	}
	if j.FoundOff != nil || j.StartDest || logCount(j, "left off at the end of the cutover, also when the source runs by then") != 1 {
		t.Fatalf("left off by a person: %+v %v\n%s", j.FoundOff, j.StartDest, strings.Join(j.Log, "\n"))
	}
	m.notePower(src, false, time.Now())
	if j.StartDest {
		t.Fatal("started although a person said that it stays off")
	}
	j = job()
	if err := m.setSettings(j, `{"start_destination":true}`); err != nil {
		t.Fatal(err)
	}
	if j.FoundOff != nil || !j.StartDest || logCount(j, "the new VM is started at the end of the cutover") != 1 {
		t.Fatalf("started by a person's word: %+v %v\n%s", j.FoundOff, j.StartDest, strings.Join(j.Log, "\n"))
	}
	j = job()
	if err := m.setSettings(j, `{"limit_mbps":100}`); err != nil {
		t.Fatal(err)
	}
	if j.FoundOff == nil {
		t.Fatal("another setting is no word on the start")
	}
}

// offDriver is checkDriver with the order to start a VM.
type offDriver struct {
	checkDriver
	started *int
}

func (d offDriver) Start(*dest.VM) error { *d.started++; *d.power = "running"; return nil }

// A machine that was left off is done: nothing is to be checked, nobody is told, and it is
// not counted among those that nothing has confirmed yet.
func TestAMachineThatWasLeftOffIsDone(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	r.power = "stopped"
	started, got := 0, dest.BootOptions{}
	dest.Register("check-test-start", func(map[string]string) (dest.Driver, error) {
		return offDriver{checkDriver{recDriver{&got}, &r.power, &r.stopErr, &r.stopped}, &started}, nil
	})
	m.mu.Lock()
	m.Dests["d"].Driver = "check-test-start"
	src := r.source("src-old", "192.0.2.10", true, "Windows Server 2008 R2")
	src.JobID, src.Power, src.PowerAt = "old", "off", time.Now()
	j := r.cut(t, "old", "[finalize] RESULT tools=scheduled\n[finalize] RESULT oldtools=scheduled|VMware Tools|12.1|", func(j *Job) {
		j.StartDest, j.FoundOff = false, &FoundOff{At: time.Now().Add(-time.Hour)}
		j.Passes[0].Tools = true
	})
	if j.Check.State != checkOff || !j.Check.Closed || m.checkOpen["old"] || j.Check.Told != "" || !j.newOff() {
		t.Fatalf("%+v", j.Check)
	}
	rowIs(t, j, rowStarted, rowUnknown, "because the source was switched off")
	if s := checkWords(j.Check); s != "Migrated, left off: the source was switched off, so the new VM was left off too" {
		t.Fatal(s)
	}
	if logCount(j, "not started, as chosen") != 0 || logCount(j, "The new VM is left off too, because the source was switched off when this machine was added") != 1 {
		t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
	}
	if j.Tools != "" || j.OldToolsSince != nil {
		t.Fatalf("the platform is asked about a VM that is off: %q", j.Tools)
	}
	// One that a person chose to leave off is still theirs to look at.
	r.source("src-kept", "", true, "").JobID = "kept"
	kept := r.cut(t, "kept", "", func(j *Job) { j.StartDest = false })
	if kept.Check.State != checkPending || kept.newOff() {
		t.Fatalf("%+v", kept.Check)
	}
	m.mc.mu.Lock()
	m.mc.set = nil
	m.mc.mu.Unlock()
	m.mu.Unlock()
	count := func(q string) int {
		n := 0
		for _, row := range m.machines().rows {
			if row.dim(q) == "yes" {
				n++
			}
		}
		return n
	}
	if count("left_off") != 1 || count("unchecked") != 1 {
		t.Fatalf("left off %d, unchecked %d", count("left_off"), count("unchecked"))
	}
	// Started later: watched from there like every new VM.
	m.mu.Lock()
	defer m.mu.Unlock()
	if started != 0 {
		t.Fatal("started at the cutover")
	}
	if err := j.start(m); err != nil {
		t.Fatal(err)
	}
	if started != 1 || j.Check.State != checkPending || j.Check.LeftOff || j.newOff() || !m.checkOpen["old"] {
		t.Fatalf("after the start: started %d times, %+v", started, j.Check)
	}
	if j.Tools == "" || j.OldToolsSince == nil {
		t.Fatalf("nobody asks whether its guest tools run (%q), or waits for the old ones to go (%v)", j.Tools, j.OldToolsSince)
	}
	m.checkUp(j, "the platform reports its guest tools")
	if j.Check.State != checkOK {
		t.Fatalf("up: %+v", j.Check)
	}
}

// start gives the order start-vm, as its page does. m.mu held.
func (j *Job) start(m *Manager) error {
	m.mu.Unlock()
	defer m.mu.Lock()
	return m.Action(j.ID, "start-vm", "")
}

// Somebody starts it on the platform itself: what the platform says closes the check.
func TestAMachineLeftOffThatIsStartedOnThePlatform(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.source("src-old", "", true, "")
	j := r.cut(t, "old", "", func(j *Job) { j.StartDest, j.FoundOff = false, &FoundOff{At: time.Now()} })
	if !m.lateDue(j, time.Now()) {
		t.Fatal("the platform is asked once a day")
	}
	m.lateAnswer(j, true, nil)
	if j.Check.State != checkOK || j.newOff() {
		t.Fatalf("%+v", j.Check)
	}
	// A person's word does the same, and taken back it is off again.
	j = r.cut(t, "old2", "", func(j *Job) { j.SourceNode, j.StartDest, j.FoundOff = "src-old", false, &FoundOff{At: time.Now()} })
	if err := m.checkedByPerson(j, "runs"); err != nil {
		t.Fatal(err)
	}
	if j.Check.State != checkOK || j.newOff() {
		t.Fatalf("%+v", j.Check)
	}
}

// A finding stays a finding on a machine that is off.
func TestAFindingOnAMachineThatWasLeftOff(t *testing.T) {
	r := newOldVMRig(t)
	j, _ := r.done("acc", "was-off", 3*time.Hour)
	r.m.mu.Lock()
	j.FoundOff, j.Check.LeftOff = &FoundOff{At: time.Now().Add(-9 * time.Hour)}, true
	r.m.checkJudge(j, time.Now())
	if j.Check.State != checkOff {
		t.Fatalf("%+v", j.Check)
	}
	r.m.mu.Unlock()
	// The old machine is started to look something up: what is written there is lost.
	r.look(map[string]string{"acc": "poweredOn"})
	r.row(j, rowLook, "is on again")
	if j.Check.State != checkLook || r.told("acc") != oldBackKind {
		t.Fatalf("%+v, told %q", j.Check, r.told("acc"))
	}
	if r.logged(j, "The new VM was left off, and what is written on the source now is not on it") != 1 || r.logged(j, "The new VM has taken over") != 0 {
		t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
	}
	r.m.ntf.mu.Lock()
	text := r.m.ntf.queue[0].Text
	r.m.ntf.mu.Unlock()
	if !strings.Contains(text, "is not on its new VM, which was left off") || strings.Contains(text, "has taken over") {
		t.Fatal(text)
	}
	r.look(map[string]string{"acc": "poweredOff"})
	if j.Check.State != checkOff || j.StartDest {
		t.Fatalf("off again: %+v", j.Check)
	}
	if r.logged(j, "the check after the cutover: left off: the source was switched off") != 2 || r.logged(j, "not checked yet") != 0 {
		t.Fatalf("the record:\n%s", strings.Join(j.Log, "\n"))
	}
}

// The dry run and the preview of a list say how many are off before anything is added.
func TestHowManyAreOffIsSaidBefore(t *testing.T) {
	m, url, _ := offWorld(t)
	code, body := apiPost(t, m, url+"/api/mappings/resolve", `{"connection":"lab","refs":["vm-1","vm-2","vm-3","vm-5"],"target":{"destination":"hci-a"}}`)
	var res struct {
		Off   int           `json:"off"`
		Items []resolveItem `json:"items"`
	}
	json.Unmarshal(body, &res)
	if code != 200 || res.Off != 2 || len(res.Items) != 4 {
		t.Fatalf("%d %s", code, body)
	}
	for _, it := range res.Items {
		if it.Off != (it.Ref == "vm-2" || it.Ref == "vm-3") {
			t.Errorf("%+v", it)
		}
	}
	// Nothing is said of what cannot be added, nor of the VMs of an HCI, which have to be
	// off to be read.
	was := connKinds["hci"]
	connKinds["hci"] = listKind{rows: &[]vmRow{{Ref: "vm-2", Name: "acc2009", Power: "stopped", CPUs: 1, MemoryMB: 1024}}, calls: new(int32)}
	t.Cleanup(func() { connKinds["hci"] = was })
	m.mu.Lock()
	m.Conns["old-hci"] = &Connection{Name: "old-hci", Kind: "hci", URL: "https://192.0.2.7", password: "x"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	m.mu.Unlock()
	for _, x := range []struct {
		body string
		off  int
		item bool
	}{
		{`{"connection":"lab","refs":["vm-2"]}`, 0, true}, // which of the two destinations?
		{`{"connection":"old-hci","refs":["vm-2"],"target":{"destination":"hci-a"}}`, 0, false},
		{`{"connection":"lab","refs":["vm-2"],"target":{"destination":"hci-a"}}`, 1, true},
	} {
		res.Off, res.Items = -1, nil
		if code, body := apiPost(t, m, url+"/api/mappings/resolve", x.body); code != 200 || json.Unmarshal(body, &res) != nil || res.Off != x.off || len(res.Items) != 1 || res.Items[0].Off != x.item {
			t.Errorf("%s: %d %s", x.body, code, body)
		}
	}
	// A list.
	st, b := planUpload(t, url+"/api/plans?name=plan.csv", m.Admin, planCSV("web01,,,,,,,,W1,,,hci-a,,,,,,", "acc2009,,,,,,,,W1,,,hci-a,,,,,,", "erp01,,,,,,,,,,,,,,,,,"))
	var p PlanList
	json.Unmarshal(b, &p)
	if st != 200 && st != 201 || p.ID == "" {
		t.Fatalf("%d %s", st, b)
	}
	o := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"lab","page_size":500}`)
	if o.Off != 1 || !itemNamed(t, o, "acc2009", "add").Off || itemNamed(t, o, "web01", "add").Off {
		t.Fatalf("%+v", o)
	}
	if h := planPreview(t, m, url, m.Admin, p.ID, `{"connection":"old-hci","page_size":500}`); h.Off != 0 || itemNamed(t, h, "acc2009", "add").Off {
		t.Fatalf("%+v", h)
	}
	code, body = apiPost(t, m, url+"/api/plans/"+p.ID+"/apply", `{"connection":"lab","key":"k"}`)
	json.Unmarshal(body, &o)
	if code != 200 && code != 202 || o.Batch == "" {
		t.Fatalf("%d %s", code, body)
	}
	if ba := waitBatch(t, m, url, o.Batch); ba.LeftOff != 1 {
		t.Fatalf("%+v", ba)
	}
	stays(t, m, jobOf(t, m, "acc2009"), true, true)
	stays(t, m, jobOf(t, m, "web01"), false, false)
	m.mu.Lock()
	defer m.mu.Unlock()
	if w := m.waveCountsAll()["W1"]; w.LeaveOff != 1 || w.Machines != 2 {
		t.Fatalf("the wave: %+v", w)
	}
	listed := func() int {
		m.mc.mu.Lock()
		m.mc.set = nil
		m.mc.mu.Unlock()
		m.mu.Unlock()
		defer m.mu.Lock()
		var ms struct {
			Total int `json:"total"`
		}
		_, body := apiGet(t, m, url+"/api/machines?left_off=yes")
		json.Unmarshal(body, &ms)
		return ms.Total
	}
	if n := listed(); n != 1 {
		t.Fatalf("the list shows %d whose new VM stays off", n)
	}
	// Cut over: nothing is left to say of it before a cutover, and the list still shows it.
	j := m.Jobs[jobID(m, "acc2009")]
	j.State, j.Check = "done", &AfterCheck{State: checkOff, LeftOff: true}
	if w := m.waveCountsAll()["W1"]; w.LeaveOff != 0 || listed() != 1 {
		t.Fatalf("the wave: %+v, the list %d", w, listed())
	}
}

// What the pages are told of a source that is switched off: that it is, or nothing where
// its platform does not say. Nobody is asked to start it for a restart or for its tools,
// and it is counted apart from those that keep running beside their new VMs.
func TestWhatIsSaidOfASourceThatIsOff(t *testing.T) {
	m, url, _ := offWorld(t)
	code, body := apiPost(t, m, url+"/api/jobs/batch", `{"connection":"lab","refs":["vm-1","vm-2","vm-3","vm-4","vm-5"],"setup":{"destination":"hci-a","start_destination":true,"off_stays_off":true}}`)
	var b Batch
	json.Unmarshal(body, &b)
	if code != 202 {
		t.Fatalf("%d %s", code, body)
	}
	waitBatch(t, m, url, b.ID)
	since := time.Date(2026, 12, 22, 7, 5, 10, 0, time.UTC)
	ids := map[string]string{}
	m.mu.Lock()
	m.Waves, m.AppGroups = map[string]*Wave{"w1": {Name: "w1"}}, map[string]*AppGroup{"shop": {Name: "shop"}}
	for _, name := range []string{"web01", "acc2009", "till-spare", "erp01", "odd01"} {
		id := jobID(m, name)
		j := m.Jobs[id]
		ids[name], j.Wave, j.AppGroup = id, "w1", "shop"
		mc := m.Nodes[j.SourceNode].Machine
		mc.RestartWaitSince, mc.ShutdownNeeds = &since, "VMware Tools"
	}
	m.Jobs[ids["till-spare"]].SourceAfter = "shutdown"
	m.Jobs[ids["erp01"]].SourceAfter = "shutdown"
	m.mu.Unlock()
	const nothing = "nothing"
	for name, want := range map[string]string{"web01": "false", "acc2009": "true", "till-spare": "true", "erp01": "false", "odd01": nothing} {
		var j struct {
			Off    *bool `json:"source_off"`
			Checks struct {
				Restart *time.Time `json:"restart_wait_since"`
				Needs   string     `json:"shutdown_needs"`
			}
		}
		if code, body := apiGet(t, m, url+"/api/jobs/"+ids[name]); code != 200 || json.Unmarshal(body, &j) != nil {
			t.Fatalf("%d %s", code, body)
		}
		got := nothing
		if j.Off != nil {
			got = fmt.Sprint(*j.Off)
		}
		if got != want {
			t.Errorf("%s: source_off is %s, want %s", name, got, want)
		}
		m.mu.Lock()
		o := m.cutoverCheckOf(m.Jobs[ids[name]])
		m.mu.Unlock()
		if off := want == "true"; (o.RestartWaitSince == nil) != off || (o.ShutdownNeeds != "") != (name == "erp01") {
			t.Errorf("%s: before its cutover a restart %v, for the shutdown %q", name, o.RestartWaitSince, o.ShutdownNeeds)
		}
	}
	// The list of machines and a job in it say the same.
	var st struct {
		Jobs []struct {
			ID  string `json:"id"`
			Off *bool  `json:"source_off"`
		} `json:"jobs"`
	}
	if code, body := apiGet(t, m, url+"/api/state"); code != 200 || json.Unmarshal(body, &st) != nil || len(st.Jobs) != 5 {
		t.Fatalf("%d %s", code, body)
	}
	for _, j := range st.Jobs {
		if off := j.ID == ids["acc2009"] || j.ID == ids["till-spare"]; (j.Off == nil) != (j.ID == ids["odd01"]) || j.Off != nil && *j.Off != off {
			t.Errorf("%+v", j)
		}
	}
	for _, path := range []string{"/api/waves/w1", "/api/app-groups/shop"} {
		var w struct {
			Sources map[string]int `json:"sources"`
			Waits   *someJobs      `json:"restart_waits"`
			Needs   *someJobs      `json:"shutdown_needs"`
		}
		if code, body := apiGet(t, m, url+path); code != 200 || json.Unmarshal(body, &w) != nil {
			t.Fatalf("%s: %d %s", path, code, body)
		}
		// Three are left as they are, one of them off; till-spare is off too, but it is
		// told to shut down, and is counted there.
		if w.Sources["keep"] != 3 || w.Sources["off"] != 1 || w.Sources["shutdown"] != 2 {
			t.Errorf("%s: %v", path, w.Sources)
		}
		if w.Waits == nil || w.Waits.Count != 3 || w.Needs == nil || w.Needs.Count != 1 || !strings.Contains(w.Needs.Names[0], "erp01") {
			t.Errorf("%s: restart %+v, tools %+v", path, w.Waits, w.Needs)
		}
	}
	// One that is gone is on no network either.
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Jobs[ids["odd01"]].FromCopy = &FromCopy{Gone: true}
	if s := m.waveSources(m.Waves["w1"], nil); s["keep"] != 3 || s["off"] != 2 {
		t.Errorf("%v", s)
	}
	// A plan is not for one whose cutover has begun: its source is not among those that stay.
	m.Jobs[ids["odd01"]].State = "cutover"
	if s := m.waveSources(m.Waves["w1"], nil); s["keep"] != 2 || s["off"] != 1 {
		t.Errorf("one that is cutting over is counted: %v", s)
	}
}

// When to release a licence is not said of a machine that is switched off: it is taken
// off the network already.
func TestALicenceOfAMachineThatIsOff(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "", true, "Windows Server 2012 R2")
	src.Machine.Platform = "vmware"
	j := &Job{ID: "j", Name: "j", SourceNode: "src", Destination: "d", State: "synced", SourceAfter: "shutdown", ShutdownSrc: true}
	src.JobID, m.Jobs["j"] = "j", j
	for _, x := range []struct{ power, after, want string }{
		{"on", "shutdown", ". If so, do that before the cutover, or leave this machine running"},
		{"on", "keep", ". If so, do that after the final copy, before you take this machine off the network"},
		{"", "keep", ". If so, do that after the final copy, before you take this machine off the network"},
		{"off", "shutdown", ""},
		{"off", "keep", ""},
	} {
		src.Power, src.PowerAt = x.power, time.Now()
		j.SourceAfter, j.ShutdownSrc = x.after, x.after == "shutdown"
		if got := m.licenceMoment(j, src); got != x.want {
			t.Errorf("%q, %s: %q", x.power, x.after, got)
		}
	}
}

// A machine that went back to its source: the next cutover does as this one did, unless
// the source runs by then.
func TestAMachineLeftOffThatWentBack(t *testing.T) {
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("runs ", on), func(t *testing.T) {
			r := newCheckRig(t)
			m := r.m
			m.mu.Lock()
			defer m.mu.Unlock()
			src := r.source("src-old", "", true, "")
			src.JobID = "old"
			j := r.cut(t, "old", "", func(j *Job) {
				j.StartDest, j.FoundOff, j.SrcWasOff, j.CutSrc = false, &FoundOff{At: time.Now().Add(-time.Hour)}, true, "was-off"
			})
			if err := m.goBack(j, "old"); err != nil {
				t.Fatal(err)
			}
			if j.Back == nil || j.Back.Check != checkOff {
				t.Fatalf("%+v", j.Back)
			}
			if on {
				m.notePower(src, false, time.Now().Add(time.Second))
			}
			if j.StartDest != on || (j.FoundOff == nil) != on {
				t.Fatalf("started %v, %+v", j.StartDest, j.FoundOff)
			}
			m.mu.Unlock()
			page := reportPageOf(t, m, "job=old&tz=0&lang=en")
			m.mu.Lock()
			if !strings.Contains(page, "the check after the cutover said: Left off.") {
				t.Error("its report does not say how it was before a person went back")
			}
		})
	}
}

// The report of a machine that was left off: it is finished, with nothing to look at in a
// system that does not run, and it is counted apart.
func TestReportOfAMachineThatWasLeftOff(t *testing.T) {
	r := newOldVMRig(t)
	m := r.m
	off, _ := r.done("acc", "was-off", 2*time.Hour)
	web, _ := r.done("web", "off", 2*time.Hour)
	m.mu.Lock()
	for _, j := range []*Job{off, web} {
		j.GuestRoles = &GuestRoles{Roles: []inventory.Role{{Kind: "sql-server", Name: "MSSQLSERVER", Evidence: "service MSSQLSERVER"}}}
	}
	off.FoundOff, off.Check.LeftOff, off.Passes[0].SourceOff = &FoundOff{At: time.Now().Add(-9 * time.Hour)}, true, true
	m.checkJudge(off, time.Now())
	web.StartDest = true
	web.Check.set(rowStarted, rowChecked, "the platform says the VM runs", time.Now())
	m.checkUp(web, "the platform reports its guest tools")
	if off.Check.State != checkOff || web.Check.State != checkOK {
		t.Fatalf("%+v\n%+v", off.Check, web.Check)
	}
	m.mu.Unlock()
	r.reads("acc", "en", "It was switched off, so its new VM was left off too", "There is nothing to check until somebody starts the new VM", "because the source was switched off", "When this VM is needed one day",
		"It was off already before the final copy", "!ot checked yet", "!try it: SQL Server", "!Make sure that the system comes up", "!New VM started")
	r.reads("acc", "th", "เครื่องเดิมปิดอยู่ จึงปิด VM ใหม่ไว้เช่นกัน", "เพราะต้นทางปิดอยู่", "เมื่อต้องใช้ VM นี้ในวันหลัง", "!"+reportWords["th"]["p.v.notstarted"], "!"+reportWords["th"]["p.v.pending"])
	r.reads("web", "en", "SQL Server", "New VM started", "!left off", "!When this VM is needed one day")
	all := reportPageOf(t, m, "tz=0&lang=en")
	for _, s := range []string{"All 2 machines are migrated: 1 run on the new platform and were checked, 1 were left off, as they were before.", "switched off before the move, and their new VMs are off too"} {
		if !strings.Contains(all, s) {
			t.Errorf("the first page of both lacks %q", s)
		}
	}
	if o := openOfPage(t, m, ""); o.LeftOff != 1 || o.Checked != 1 || o.Pending != 0 || o.Look != 0 {
		t.Errorf("%+v", o)
	}
	if o := openOfPage(t, m, "job=acc"); o.LeftOff != 1 || len(o.Points) != 0 {
		t.Errorf("%+v", o)
	}
	if s := reportPageOf(t, m, "format=csv&tz=0"); !strings.Contains(s, "left-off") {
		t.Error(s)
	}
}

// In an application group a machine that is off waits for nobody and keeps nobody waiting.
func TestAMachineThatIsOffInAGroup(t *testing.T) {
	m := &Manager{Dests: map[string]*Destination{}}
	mem := &GroupMember{}
	up, wait := m.memberUp(&AppGroup{Name: "erp"}, &Job{State: "done", FoundOff: &FoundOff{}, Check: &AfterCheck{State: checkOff, LeftOff: true}, VM: &dest.VM{}}, mem, time.Now())
	if !up || wait != "" || mem.UpHow != "left off, as its source is" {
		t.Fatalf("%v %q %q", up, wait, mem.UpHow)
	}
	if reportWords["th"]["gup."+mem.UpHow] == "" {
		t.Fatal("no Thai word for it")
	}
}
