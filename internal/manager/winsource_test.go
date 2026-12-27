package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

func agentOf(t *testing.T, m *Manager, name, mac, platform string, bootImage bool) *Node {
	t.Helper()
	n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{
		Platform: platform, BootImage: bootImage, Hostname: name, OS: "test", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{{Name: "disk0", Size: 1 << 30, Boot: true, Bootable: true}},
		NICs:  []inventory.NIC{{Name: "nic0", MAC: mac}}}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// winRig: a Windows machine read by its own agent, ready for a copy.
func winRig(t *testing.T) (*Manager, *Job, *Node) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine = &inventory.Machine{Platform: "windows", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	return m, j, src
}

func ordersOf(n *Node, cmd string) (out []Command) {
	for _, c := range n.queue {
		if c.Cmd == cmd {
			out = append(out, c)
		}
	}
	return out
}

// V-G03. "Pause writes for the final copy" is asked for by default by the
// command line, the API and a batch. It is kept only where hcimig pauses
// anything: for every other source the job, the order of the final copy,
// the record and the report say that nothing is paused.
func TestPauseIsNeverClaimedWhereThereIsNone(t *testing.T) {
	m, _ := testManager(t)
	for i, c := range []struct {
		name, platform string
		boot, paused   bool
	}{
		{"a Linux agent", "linux", false, true},
		{"a VMware VM", "vmware", false, true},
		{"a Windows agent", "windows", false, false},
		{"a Hyper-V VM", "hyperv", false, false},
		{"a Nutanix VM", "nutanix", false, false},
		{"an SCP VM", "scp", false, false},
		{"a machine on the hcimig image", "linux", true, false},
		{"an image file", "image", false, false},
	} {
		n := agentOf(t, m, "src"+string(rune('a'+i)), "00:11:22:33:44:"+string(rune('a'+i))+"0", c.platform, c.boot)
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Freeze: true})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		m.mu.Lock()
		if j.Freeze != c.paused {
			t.Errorf("%s: the job says pause %v, want %v", c.name, j.Freeze, c.paused)
		}
		if said := loggedIn(j, "hcimig cannot pause the writes of this kind of source"); said == c.paused {
			t.Errorf("%s: said that it is not set: %v", c.name, said)
		}
		r := m.reportOf(j)
		if r.Freeze != c.paused || r.FreezeNA == c.paused {
			t.Errorf("%s: the report says pause %v, not available %v", c.name, r.Freeze, r.FreezeNA)
		}
		// Asked for again in the machine's settings: not set either, and said.
		if !c.paused {
			if err := m.setSettings(j, `{"freeze":true,"limit_mbps":50}`); err != nil {
				t.Fatalf("%s: settings: %v", c.name, err)
			}
			if j.Freeze || j.LimitMbps != 50 || !loggedIn(j, "writes are not paused during the final copy, although that was asked") {
				t.Errorf("%s: after the settings: pause %v, limit %d, log %v", c.name, j.Freeze, j.LimitMbps, j.Log)
			}
		}
		m.mu.Unlock()
	}
}

// The order of the final copy of a Windows agent says no pause, and so does
// the line that starts the cutover; a record written before this was kept
// true (freeze set, by an older manager) is put right when it is loaded or
// at the next copy, and that is said once.
func TestWindowsFinalCopyOrderSaysNoPause(t *testing.T) {
	m, j, src := winRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.Freeze = true // as an older manager kept it
	m.freezeFixAll()
	if j.Freeze || !loggedIn(j, "was set for this machine and is not set") {
		t.Fatalf("after the load: pause %v, log %v", j.Freeze, j.Log)
	}
	n := len(j.Log)
	m.freezeFixAll()
	if len(j.Log) != n {
		t.Fatal("said twice")
	}
	j.Freeze = true
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	c := lastCmdLocked(src)
	if !c.Final || c.Freeze || c.HoldPause || j.Freeze {
		t.Fatalf("final order: final %v, freeze %v, hold %v; job %v", c.Final, c.Freeze, c.HoldPause, j.Freeze)
	}
	if !loggedIn(j, "the final copy, while the source writes on") || loggedIn(j, "with the source's writes paused") {
		t.Fatalf("the cutover's first line: %v", j.Log)
	}
}

// A machine that has not said what it is keeps the setting as it came.
func TestPauseKeptForAMachineOfUnknownKind(t *testing.T) {
	m, _ := testManager(t)
	n := agentOf(t, m, "old", "00:11:22:33:44:99", "", false)
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Freeze: true})
	if err != nil || !j.Freeze {
		t.Fatalf("pause %v, %v", j.Freeze, err)
	}
}

// A Windows service's name can hold blanks and signs ("Zabbix Agent",
// MSSQL$MICROSOFT##WID, which the cutover dialog itself says to name). An agent that
// takes no such name gets none, and a blank between two names parts them as before.
func TestAServiceNameWithBlanks(t *testing.T) {
	m, _ := testManager(t)
	win := agentOf(t, m, "win", "00:11:22:33:44:02", "windows", false)
	take := func(text string) (string, error) {
		j, err := m.CreateJob(&Job{SourceNode: win.ID, Params: map[string]string{"stop_services": text}})
		if err != nil {
			return "", err
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.Jobs, j.ID)
		win.JobID = ""
		return j.Params["stop_services"], nil
	}
	const wid = "MSSQL$MICROSOFT##WID"
	if _, err := take(wid); err == nil || !strings.Contains(err.Error(), "update it first") {
		t.Fatalf("an agent that does not take the name: %v", err)
	}
	if got, err := take("Zabbix Agent"); got != "Zabbix,Agent" || err != nil {
		t.Fatalf("for an older agent: %q, %v", got, err)
	}
	m.locked(func() {
		win.Knows = []string{KnowsServiceNames}
		win.Machine.StopCandidates = []string{"MSSQLSERVER", "Zabbix Agent"}
		win.Machine.Roles = []inventory.Role{{Kind: inventory.RoleSQL, Name: "MICROSOFT##WID", Stop: []string{wid}}}
	})
	for text, want := range map[string]string{
		wid + "; Zabbix Agent":                            wid + ",Zabbix Agent",
		"Lotus Domino Server (DDominoData), W3SVC\nw3svc": "Lotus Domino Server (DDominoData),W3SVC",
		"MSSQLSERVER W3SVC":                               "MSSQLSERVER,W3SVC", // one of them is known here
		"zabbix agent":                                    "zabbix agent",
		"SvcA SvcB":                                       "SvcA SvcB", // the agent looks whether it is one or two
	} {
		if got, err := take(text); got != want || err != nil {
			t.Errorf("%q: kept as %q (%v), want %q", text, got, err, want)
		}
	}
	for _, bad := range []string{"a'b c", "a|b c", "Start & Go", "x*", strings.Repeat("a b", 80)} {
		if got, err := take(bad); err == nil {
			t.Errorf("took %q as %q", bad, got)
		}
	}
	if got := StopServiceCandidates(win); len(got) != 2 || got[1] != "Zabbix Agent" {
		t.Errorf("offered: %q", got)
	}
	// A list by the API: each is one name.
	j, err := m.CreateJob(&Job{SourceNode: win.ID})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.setSettings(j, `{"stop_services":["Lotus Domino Server (DDominoData)","MSSQL$MICROSOFT##WID"]}`); err != nil || j.Params["stop_services"] != "Lotus Domino Server (DDominoData),"+wid {
		t.Fatalf("%q, %v", j.Params, err)
	}
}

// Services to stop for the final copy: taken for a Windows agent only,
// names only, and put into one spelling.
func TestStopServicesSetting(t *testing.T) {
	m, _ := testManager(t)
	lin := agentOf(t, m, "lin", "00:11:22:33:44:01", "linux", false)
	if _, err := m.CreateJob(&Job{SourceNode: lin.ID, Params: map[string]string{"stop_services": "mysqld"}}); err == nil || !strings.Contains(err.Error(), "update it first") {
		t.Fatalf("a Linux agent from before the setting took it: %v", err)
	}
	vm := agentOf(t, m, "vm", "00:11:22:33:44:03", "vmware", false)
	if _, err := m.CreateJob(&Job{SourceNode: vm.ID, Params: map[string]string{"stop_services": "mysqld"}}); err == nil || !strings.Contains(err.Error(), "only for a machine with the hcimig agent on its own system") {
		t.Fatalf("a VM read through its platform took it: %v", err)
	}
	m.locked(func() { lin.Knows = []string{KnowsServices} })
	for _, bad := range []string{"MSSQL$PAYROLL", "-x", "a'b", "a|b"} {
		if _, err := m.CreateJob(&Job{SourceNode: lin.ID, Params: map[string]string{"stop_services": bad}}); err == nil {
			t.Fatalf("a Linux source took %q", bad)
		}
	}
	lj, err := m.CreateJob(&Job{SourceNode: lin.ID, Params: map[string]string{"stop_services": `postgresql@14-main, tomcat.service sap\x2dhost`}})
	if err != nil {
		t.Fatal(err)
	}
	if got := lj.Params["stop_services"]; got != `postgresql@14-main,tomcat.service,sap\x2dhost` {
		t.Fatalf("kept as %q", got)
	}
	win := agentOf(t, m, "win", "00:11:22:33:44:02", "windows", false)
	for _, bad := range []string{"SQL Server (MSSQLSERVER)x'y", "a|b", "x`y", "$(calc)", strings.Repeat("a", 81)} {
		if _, err := m.CreateJob(&Job{SourceNode: win.ID, Params: map[string]string{"stop_services": bad}}); err == nil {
			t.Fatalf("took %q", bad)
		}
	}
	j, err := m.CreateJob(&Job{SourceNode: win.ID, Params: map[string]string{"stop_services": " MSSQLSERVER; SQLSERVERAGENT mssqlserver,MSSQL$PAYROLL "}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := j.Params["stop_services"]; got != "MSSQLSERVER,SQLSERVERAGENT,MSSQL$PAYROLL" {
		t.Fatalf("kept as %q", got)
	}
	if c := ordersOf(win, "check-services"); len(c) != 1 || len(c[0].Services) != 3 {
		t.Fatalf("the source was not asked whether it has them: %v", win.queue)
	}
	// Changed in the machine's settings: a list, or none.
	if err := m.setSettings(j, `{"stop_services":["W3SVC"]}`); err != nil {
		t.Fatal(err)
	}
	if j.Params["stop_services"] != "W3SVC" || len(ordersOf(win, "check-services")) != 2 || !loggedIn(j, "these services are stopped on the source right before the final copy") {
		t.Fatalf("after the change: %q, log %v", j.Params["stop_services"], j.Log)
	}
	if err := m.setSettings(j, `{"stop_services":["no good"]}`); err != nil {
		// two names, both fine: a blank separates
		t.Fatal(err)
	}
	if err := m.setSettings(j, `{"stop_services":["a'b"]}`); err == nil {
		t.Fatal("a name with a quote was taken")
	}
	if err := m.setSettings(j, `{"stop_services":[]}`); err != nil {
		t.Fatal(err)
	}
	if _, has := j.Params["stop_services"]; has || !loggedIn(j, "no service is stopped on the source before the final copy") {
		t.Fatalf("not cleared: %v", j.Params)
	}
	// The set of all volumes can be turned off for one machine.
	if err := m.setSettings(j, `{"shadow_set":false}`); err != nil || j.Params["shadow_set"] != "off" {
		t.Fatalf("shadow_set: %v, %v", j.Params, err)
	}
	if err := m.setSettings(j, `{"shadow_set":true}`); err != nil || j.Params["shadow_set"] != "" {
		t.Fatalf("shadow_set back: %v, %v", j.Params, err)
	}
	if err := checkJobParams(map[string]string{"shadow_set": "maybe"}); err == nil {
		t.Fatal("shadow_set=maybe was taken")
	}
}

// What a job says of the set reaches the order of its copies.
func TestShadowSetInTheOrder(t *testing.T) {
	for v, want := range map[string]Command{"": {}, "on": {}, "off": {NoShadowSet: true}, "read-only": {ReadOnlySet: true}} {
		m, j, src := winRig(t)
		if err := checkJobParams(map[string]string{"shadow_set": v}); v != "" && err != nil {
			t.Fatal(err)
		}
		m.mu.Lock()
		j.Params = map[string]string{"shadow_set": v}
		err := m.startPass(j, false)
		m.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if c := lastCmd(m, src); c.Cmd != "sync" || c.NoShadowSet != want.NoShadowSet || c.ReadOnlySet != want.ReadOnlySet {
			t.Fatalf("shadow_set=%q: %q, no set %v, read-only %v", v, c.Cmd, c.NoShadowSet, c.ReadOnlySet)
		}
	}
}

func stopRig(t *testing.T) (*Manager, *Job, *Node) {
	m, j, src := winRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.Params = map[string]string{"stop_services": "MSSQLSERVER,SQLSERVERAGENT"}
	return m, j, src
}

// W2 of the lab (2026-12-10): on a machine read from writer sets the miss
// says the real reason, not only that the record was wrong.
func TestRecordMissOfWriterSetsSaysWhy(t *testing.T) {
	j := &Job{Passes: []Pass{{Shadow: "writers"}, {Shadow: "set"}}}
	if !usedWriterSets(j) || usedWriterSets(&Job{Passes: []Pass{{Shadow: "volumes"}}}) || !usedWriterSets(&Job{Shadow: &ShadowNote{Mode: "writers"}}) {
		t.Fatal("which jobs used writer sets")
	}
	w := writersMissWords(&RecordMiss{Writers: true})
	if !strings.Contains(w, "a shadow copy with application writers changes blocks hcimig's change record cannot see") || !strings.Contains(w, "Active Directory") {
		t.Fatal(w)
	}
	if writersMissWords(&RecordMiss{}) != "" || writersMissWords(nil) != "" {
		t.Fatal("said of a machine without writer sets")
	}
	// P1c (release 143): where exactly, when the copy found it; nothing
	// from an older receiver or source.
	if missWhereWords(&RecordMiss{Disks: []RecordMissDisk{{Disk: 0}}}) != "" {
		t.Fatal("words without a place")
	}
	ww := missWhereWords(&RecordMiss{Disks: []RecordMissDisk{{Disk: 0, Where: []string{`byte 6684672000: 1 of its 4 KiB pieces differed (the new VM held other data there): at 6684672000 (cluster 0x17d292 of C: \Windows\softwaredistribution\DataStore\Logs)`}}}})
	if !strings.HasPrefix(ww, ". Where exactly: disk 0 byte 6684672000") || !strings.Contains(ww, "DataStore\\Logs") {
		t.Fatal(ww)
	}
}

// W8 of the lab (2026-12-11): "about 3 min with the source paused" was said
// of a Windows machine, which hcimig never pauses. Each kind of source is
// said as it is held.
func TestFinalCopyHoldWords(t *testing.T) {
	win := &Node{Machine: &inventory.Machine{Platform: "windows"}, AgentFiles: &inventory.AgentFiles{}}
	j := &Job{Params: map[string]string{}, Freeze: true}
	if s := finalCopyHold(j, win); s != "while the source keeps running" {
		t.Fatalf("windows: %q", s)
	}
	j.Params["stop_services"] = "MSSQLSERVER"
	if s := finalCopyHold(j, win); !strings.Contains(s, "chosen services stopped") || strings.Contains(s, "paused") {
		t.Fatalf("windows with services: %q", s)
	}
	lin := &Node{Machine: &inventory.Machine{Platform: "linux"}, AgentFiles: &inventory.AgentFiles{}}
	if s := finalCopyHold(&Job{Freeze: true, Params: map[string]string{}}, lin); s != "with the source paused" {
		t.Fatalf("linux: %q", s)
	}
	vm := &Node{Machine: &inventory.Machine{Platform: "vmware"}}
	if s := finalCopyHold(&Job{Params: map[string]string{}, SourceAfter: "shutdown"}, vm); s != "with the source shut down" {
		t.Fatalf("vmware shut down first: %q", s)
	}
	if s := finalCopyHold(&Job{Params: map[string]string{}, Freeze: true}, vm); s != "with the source paused" {
		t.Fatalf("vmware quiesced: %q", s)
	}
	if s := finalCopyHold(&Job{Params: map[string]string{}}, &Node{Machine: &inventory.Machine{Platform: "linux", BootImage: true}}); !strings.Contains(s, "not running") {
		t.Fatalf("boot image: %q", s)
	}
}

// A VM that is off is not said to keep running while its final copy is made, or
// while it is copied at all.
func TestAVMThatIsOffIsNotSaidToKeepRunning(t *testing.T) {
	m, j, src := winRig(t)
	platformSource(m, src, "hyperv")
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for _, c := range []struct {
		off   bool
		after string
		want  string
	}{
		{false, "keep", "while the source keeps running"},
		{true, "keep", "with the source off"},
		{true, "shutdown", "with the source shut down"},
	} {
		now = now.Add(time.Second)
		m.notePower(src, c.off, now)
		j.SourceAfter = c.after
		if s := m.finalHeld(j); s != c.want {
			t.Errorf("off %v, %s: %q, want %q", c.off, c.after, s, c.want)
		}
	}
	for _, p := range []string{"hyperv", "nutanix", "scp"} {
		if s := freezeInstead(j, &Node{Machine: &inventory.Machine{Platform: p}}); strings.Contains(s, "The VM keeps running") || !strings.Contains(s, "VM that runs") {
			t.Errorf("%s: %s", p, s)
		}
	}
}

// Only the final copy's order names the services; the source's word on what
// it stopped is kept.
func TestStopServicesGoWithTheFinalCopyOnly(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	if c := lastCmdLocked(src); len(c.StopServices) != 0 || len(j.SrcServices) != 0 {
		t.Fatalf("an ordinary copy is ordered to stop services: %v", c.StopServices)
	}
	m.passDone(j, nil, "")
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	c := lastCmdLocked(src)
	if !c.Final || len(c.StopServices) != 2 || c.StopServices[0] != "MSSQLSERVER" || len(j.SrcServices) != 2 {
		t.Fatalf("final order: %+v", c.StopServices)
	}
	if j.srcShutUntil.Before(time.Now().Add(10 * time.Minute)) {
		t.Fatal("the copy is not given time for the services to stop")
	}
	// While the cutover goes on nothing is started.
	m.srcServicesTick()
	if len(ordersOf(src, "start-services")) != 0 {
		t.Fatal("started during the cutover")
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Services: &ServicesReport{Stopped: []string{"SQLSERVERAGENT", "MSSQLSERVER", "bad'name"}}}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(j.SrcSvcStopped) != 2 || !j.srcShutUntil.IsZero() {
		t.Fatalf("the source's word: %v, allowance until %v", j.SrcSvcStopped, j.srcShutUntil)
	}
}

// The cutover does not happen (the final copy fails, it is stopped, it
// fails later): the source is told once to start the services again.
func TestServicesStartedAgainWhenTheCutoverDoesNotHappen(t *testing.T) {
	for _, state := range []string{"failed", "synced", "provisioned"} {
		m, j, src := stopRig(t)
		m.mu.Lock()
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		m.servicesSaid(j, &ServicesReport{Stopped: []string{"SQLSERVERAGENT", "MSSQLSERVER"}})
		j.State = state
		m.srcServicesTick()
		got := ordersOf(src, "start-services")
		if len(got) != 1 || len(got[0].Services) != 2 || got[0].Job != j.ID || len(j.SrcServices) != 0 || len(j.SrcSvcStopped) != 0 || !loggedIn(j, "the cutover did not happen: the source is told to start again the services") {
			t.Fatalf("%s: %d order(s), job %v / %v, log %v", state, len(got), j.SrcServices, j.SrcSvcStopped, j.Log)
		}
		m.srcServicesTick()
		if len(ordersOf(src, "start-services")) != 1 || len(j.SvcLeftStopped) != 0 {
			t.Fatalf("%s: told twice", state)
		}
		m.mu.Unlock()
	}
}

// A final copy that failed with a service that would not stop is not tried
// again by itself, whatever the service is called.
func TestServiceFailureIsNotANetworkFailure(t *testing.T) {
	if networkFailure("the service WinHttpAutoProxySvc could not be stopped: Time out has expired and the operation has not been completed. The final copy is not made, and nothing was switched. Started again: RelayAgent") {
		t.Fatal("taken for a network failure")
	}
}

// A final copy that will be tried again by itself, a copy being stopped, and
// a new VM held back for a person's decision: the services stay as they are.
func TestServicesStayStoppedWhileTheCutoverIsUndecided(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"MSSQLSERVER"}})
	j.State = "failed"
	at := time.Now().Add(time.Minute)
	j.RetryAt = &at
	m.srcServicesTick()
	j.RetryAt = nil
	j.SourceHold = &SourceHold{At: time.Now(), Why: "silent", After: "shutdown"}
	m.srcServicesTick()
	if len(ordersOf(src, "start-services")) != 0 || len(j.SrcServices) == 0 {
		t.Fatalf("started while undecided: %v", src.queue)
	}
	j.SourceHold = nil
	m.srcServicesTick()
	if len(ordersOf(src, "start-services")) != 1 {
		t.Fatal("not started once it was decided")
	}
}

// After a finished cutover they stay stopped, and the record says so with
// the command that starts them.
func TestServicesStayStoppedAfterTheCutover(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"SQLSERVERAGENT", "MSSQLSERVER"}})
	j.State = "done"
	m.srcServicesTick()
	if len(ordersOf(src, "start-services")) != 0 {
		t.Fatal("started after a finished cutover")
	}
	if len(j.SvcLeftStopped) != 2 || len(j.SrcServices) != 0 || !loggedIn(j, `net start "SQLSERVERAGENT" & net start "MSSQLSERVER"`) || !loggedIn(j, "stay stopped") {
		t.Fatalf("left stopped %v, log %v", j.SvcLeftStopped, j.Log)
	}
	r := m.reportOf(j)
	if len(r.StopSvc) != 2 || len(r.SvcLeftStop) != 2 {
		t.Fatalf("the report: %v, %v", r.StopSvc, r.SvcLeftStop)
	}
	// The new VM starts them: said first, the old machine second.
	if !loggedIn(j, "the new VM starts the services that were stopped for the final copy (SQLSERVERAGENT, MSSQLSERVER) by itself") {
		t.Fatalf("the log does not say that the new VM starts them: %v", j.Log)
	}
	// A source that was shut down: nothing stays stopped on it (stopping
	// does not change how a service starts); the report says nothing left.
	ro := j.RanOn
	j.RanOn = &RanOn{How: "shutdown", To: time.Now()}
	if l := svcLeftOnSource(j); len(l) != 0 || len(m.reportOf(j).SvcLeftStop) != 0 {
		t.Fatalf("left stopped on a source that was shut down: %v", l)
	}
	j.RanOn = &RanOn{How: "shutdown"} // asked, not done: still running
	if len(svcLeftOnSource(j)) != 2 {
		t.Fatal("a source whose shutdown did not happen has them still stopped")
	}
	j.RanOn = ro
	// W4 of the lab (2026-12-11): the finished report said "The source did
	// not say what it stopped" although it had: the word is kept past done.
	if !r.SvcHeard || strings.Join(r.SvcStopped, ",") != "SQLSERVERAGENT,MSSQLSERVER" || !j.SvcFinalHeard {
		t.Fatalf("the report after the cutover: heard %v, stopped %v", r.SvcHeard, r.SvcStopped)
	}
	// The adaptation placed their start at the first start: said so.
	j.SrcServices, j.SrcSvcStopped = []string{"MSSQLSERVER"}, []string{"MSSQLSERVER"}
	j.Passes = append(j.Passes, Pass{Final: true, OK: true, Finalize: "[finalize] Windows: the first start starts the services that hcimig stopped before the final copy, as soon as the network is set: MSSQLSERVER"})
	m.srcServicesTick()
	if !loggedIn(j, "(MSSQLSERVER) at its first start, as soon as its network is set") {
		t.Fatalf("not said that the first start starts them: %v", j.Log)
	}
	n := len(j.Log)
	m.srcServicesTick()
	if len(j.Log) != n {
		t.Fatal("said twice")
	}
	// The source said none was running: still heard after done.
	m2, j2, _ := stopRig(t)
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if err := m2.startPass(j2, true); err != nil {
		t.Fatal(err)
	}
	m2.servicesSaid(j2, &ServicesReport{})
	j2.State = "done"
	m2.srcServicesTick()
	if r := m2.reportOf(j2); !r.SvcHeard || len(r.SvcStopped) != 0 {
		t.Fatalf("none stopped, after done: %+v %v", r.SvcHeard, r.SvcStopped)
	}
}

// The source's agent is not reporting when the cutover is over without
// having happened: a warning, once, with the command; the order goes out
// when the agent is back.
func TestServicesWhenTheSourceIsSilent(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"MSSQLSERVER"}})
	j.State = "failed"
	seen := src.LastSeen
	src.LastSeen = time.Now().Add(-10 * time.Minute)
	m.srcServicesTick()
	m.srcServicesTick()
	warned := 0
	for _, l := range j.Log {
		if strings.Contains(l, "services may still be stopped on the source") && strings.Contains(l, `net start "MSSQLSERVER"`) {
			warned++
		}
	}
	if warned != 1 || len(ordersOf(src, "start-services")) != 0 || len(j.SrcServices) == 0 {
		t.Fatalf("warned %d time(s), orders %d", warned, len(ordersOf(src, "start-services")))
	}
	src.LastSeen = seen
	if !src.online() {
		src.LastSeen = time.Now()
	}
	m.srcServicesTick()
	if len(ordersOf(src, "start-services")) != 1 {
		t.Fatal("not ordered when the agent was back")
	}
}

// A source whose agent does not know the order (older than the setting)
// ends its final copy without a word on the services: nobody is left to
// believe that they were stopped.
func TestServicesNeverSaidStopped(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if !loggedIn(j, "the chosen services were not stopped, as far as hcimig knows") {
		t.Fatalf("not said: %v", j.Log)
	}
	m.mu.Unlock()

	m, j, src = stopRig(t)
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Services: &ServicesReport{}})
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true})
	m.mu.Lock()
	defer m.mu.Unlock()
	if loggedIn(j, "were not stopped") {
		t.Fatalf("a source that said \"none was running\" is warned about: %v", j.Log)
	}
}

// A machine removed from hcimig while services are stopped for a cutover
// that did not happen: the source is told to start them.
func TestServicesStartedWhenTheMachineIsRemoved(t *testing.T) {
	m, j, src := stopRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.servicesSaid(j, &ServicesReport{Stopped: []string{"MSSQLSERVER"}})
	j.State = "failed"
	m.servicesBackAtRemoval(j)
	if len(ordersOf(src, "start-services")) != 1 {
		t.Fatal("not ordered at the removal")
	}
	j.State = "done"
	m.servicesBackAtRemoval(j)
	if len(ordersOf(src, "start-services")) != 1 {
		t.Fatal("ordered after a finished cutover")
	}
}

// What a Windows agent says of a copy's shadow copies is kept for the copy;
// a final copy read from less than a set with every writer is a warning.
// The earlier states of its files that a Windows keeps for its users stay on the source:
// kept with the machine as the last copy found them, and said in its report.
func TestEarlierVersionsStayOnTheSource(t *testing.T) {
	m, j, src := winRig(t)
	since := time.Date(2026, 10, 3, 7, 0, 0, 0, time.UTC)
	copyWith := func(final bool, v *inventory.Versions) {
		t.Helper()
		m.mu.Lock()
		err := m.startPass(j, final)
		m.mu.Unlock()
		if err == nil {
			err = m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"D:"}}, Versions: v})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	has := func(want int) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if v := j.Versions; (v == nil) != (want == 0) || v != nil && (v.States != want || !v.Since.Equal(since)) {
			t.Fatalf("%+v, want %d", v, want)
		}
	}
	copyWith(false, &inventory.Versions{States: 41, Since: since})
	has(41)
	copyWith(false, nil) // an agent that did not look this time
	has(41)
	copyWith(false, &inventory.Versions{})
	has(0)
	// Windows says it in its own time zone, and to the fraction of a second.
	copyWith(false, &inventory.Versions{States: 2, Since: since.In(time.FixedZone("", 7*3600)).Add(318355600)})
	if v := j.Versions; v == nil || v.Since != since.UTC() {
		t.Errorf("kept as %v", v)
	}
	copyWith(true, nil)
	has(2)

	r := &reportMachine{Done: true, Versions: &inventory.Versions{States: 2, Since: since}, OldLater: oldFacts{State: "off"}}
	for lang, want := range map[string]string{
		"en": `Earlier versions of its files ("Previous Versions", back to 2026-10-03 14:00 UTC+07:00) are only there: fetch what is still needed before that.`,
		"th": `ไฟล์รุ่นก่อนหน้า ("Previous Versions" ย้อนถึง 3 ต.ค. 2569 14:00 UTC+07:00) มีอยู่บนต้นทางเท่านั้น`,
	} {
		c := reportCtx{w: reportWords[lang], z: time.FixedZone("", 7*3600)}
		if got := strings.Join(c.notes(r), "\n"); !strings.Contains(got, want) {
			t.Errorf("%s: %q does not say %q", lang, got, want)
		}
	}
	r.Versions = nil
	if got := strings.Join(reportCtx{w: reportWords["en"], z: time.UTC}.notes(r), "\n"); strings.Contains(got, "Previous Versions") {
		t.Errorf("without any: %q", got)
	}
}

func TestShadowNoteOfACopy(t *testing.T) {
	m, j, src := winRig(t)
	m.mu.Lock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	note := &ShadowNote{Mode: "volumes", Volumes: []string{"C:", "D:", "E:"}, Why: "the set could not be made"}
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: note}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if j.Shadow == nil || j.Shadow.Mode != "volumes" || len(j.Passes) == 0 || j.Passes[len(j.Passes)-1].Shadow != "volumes" {
		t.Fatalf("not kept: %+v, passes %+v", j.Shadow, j.Passes)
	}
	if loggedIn(j, "the final copy of this Windows machine") {
		t.Fatal("an ordinary copy is warned about as a final one")
	}
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: note}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if !loggedIn(j, "the final copy of this Windows machine was read from a shadow copy per volume") || !loggedIn(j, "seconds apart") {
		t.Fatalf("no warning: %v", j.Log)
	}
	m.mu.Unlock()

	m, j, src = winRig(t)
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	good := &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}, Writers: []string{"SqlServerWriter", "Registry Writer"}}
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Shadow: good}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Shadow == nil || j.Shadow.Mode != "writers" || loggedIn(j, "the final copy of this Windows machine") {
		t.Fatalf("a set with its writers is warned about: %+v, %v", j.Shadow, j.Log)
	}
	if w := shadowWords(&ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Writers: []string{"a"}, Failed: []string{"SqlServerWriter: failed while freezing"}}); !strings.Contains(w, "did not do their part: SqlServerWriter") {
		t.Fatalf("words: %s", w)
	}
	if !shadowWeak(&ShadowNote{Mode: "set"}) || shadowWeak(good) || !shadowWeak(&ShadowNote{Mode: "writers", Apart: []string{"F:"}}) {
		t.Fatal("weak or not")
	}
}

// The one place that offers service names to the setting: a Windows agent's
// candidates, names only.
func TestStopServiceCandidates(t *testing.T) {
	win := &Node{Machine: &inventory.Machine{Platform: "windows", StopCandidates: []string{"MSSQLSERVER", "bad name", "W3SVC"}}}
	if got := StopServiceCandidates(win); len(got) != 2 || got[0] != "MSSQLSERVER" || got[1] != "W3SVC" {
		t.Fatalf("%v", got)
	}
	lin := &Node{Machine: &inventory.Machine{Platform: "linux", StopCandidates: []string{"postgresql@14-main.service"}}}
	if got := StopServiceCandidates(lin); got != nil {
		t.Fatalf("offered for a Linux agent that stops nothing: %v", got)
	}
	lin.Knows = []string{KnowsServices}
	if got := StopServiceCandidates(lin); len(got) != 1 {
		t.Fatalf("not offered for Linux: %v", got)
	}
}

// The services of the roles found on a Windows agent source are offered
// for "Services to stop for the final copy" when nothing else named
// any, in the order to stop them; never for another kind of source.
func TestStopCandidatesComeFromTheRolesFound(t *testing.T) {
	roles := []inventory.Role{{Kind: inventory.RoleSQL, Name: "MSSQLSERVER", Evidence: "service MSSQLSERVER", Stop: []string{"SQLSERVERAGENT", "MSSQLSERVER"}}}
	win := &Node{Machine: &inventory.Machine{Platform: "windows", Roles: roles}}
	got := StopServiceCandidates(win)
	if len(got) != 2 || got[0] != "SQLSERVERAGENT" || got[1] != "MSSQLSERVER" {
		t.Fatalf("candidates of a Windows agent with SQL Server: %v", got)
	}
	win.Machine.StopCandidates = []string{"MyApp"}
	if got := StopServiceCandidates(win); len(got) != 1 || got[0] != "MyApp" {
		t.Fatalf("named candidates must win over the roles: %v", got)
	}
	vm := &Node{Machine: &inventory.Machine{Platform: "vmware", Roles: roles}}
	if got := StopServiceCandidates(vm); len(got) != 0 {
		t.Fatalf("a VM read through its platform is offered no services: %v", got)
	}
}
