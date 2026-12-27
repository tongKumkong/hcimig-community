package manager

import (
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
)

// pageFixture: a wave with a machine in every state the page has to tell
// apart. Invented names and addresses only.
//
//	sql   cut over, the check after it found a card without its address   needs a look
//	app   cut over and checked                                            checked
//	rpt   cut over into an SCP tenant, no check on record                 not checked yet
//	win   Windows agent, services stopped, check pending                  not checked yet
//	dc    domain controller cut over on a person's word                   needs a look
//	gw    held: an address of the source answered                         waits for a person
//	etl   held by a hook                                                  waits for a person
//	web   waits for its application group                                 not finished
//	file  failed in a copy                                                failed
//	test  copied, not cut over                                            not cut over
//	arch  archived after its cutover, before the check existed            not checked yet
func pageFixture(t *testing.T) *Manager {
	t.Helper()
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	t0 := time.Date(2026, 12, 12, 6, 0, 0, 0, time.UTC)
	cut := time.Date(2026, 12, 12, 14, 0, 5, 0, time.UTC) // 21:00:05 at UTC+7
	m.Dests["hci-bkk-01"] = &Destination{Name: "hci-bkk-01", Driver: "hci", Params: map[string]string{"network": "fin-120", "storage": "vs-ssd-01"}}
	m.Dests["scp-bkk"] = &Destination{Name: "scp-bkk", Driver: "scp", Params: map[string]string{}}
	fin := func(probe string) string {
		return "[finalize] source: x\n[finalize] RESULT virtio=yes (Windows carries the VirtIO disk driver)\n[finalize] RESULT tools=scheduled\n" +
			"[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.21/25 gw 192.0.2.1)\n[finalize] RESULT addr-probe=" + probe + "\n"
	}
	n := 0
	mk := func(id, name, os string, mod func(j *Job, src *Node)) *Job {
		n++
		mac := fmt.Sprintf("00:50:56:8a:10:%02x", n)
		src := &Node{ID: "n-" + id, Kind: "agent", Name: name, LastSeen: time.Now(), Machine: &inventory.Machine{
			Hostname: name, Platform: "vmware", OS: os, Firmware: "uefi", CPUs: 8, MemoryMB: 32768,
			Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 80 << 30}, {Name: "Hard disk 2", Size: 100 << 30}},
			NICs:  []inventory.NIC{{Name: "Ethernet0", MAC: mac, Addrs: []string{fmt.Sprintf("192.0.2.%d/25", 20+n)}}}}}
		j := &Job{ID: id, Name: name, SourceNode: src.ID, State: "done", Destination: "hci-bkk-01", Path: "auto", Token: "SECRET-" + id, Created: t0.Add(time.Duration(n) * time.Minute),
			Wave: "W07 Finance", StartDest: true, PassNo: 2, Tools: "running", SourceAfter: "shutdown", ShutdownSrc: true, CutoverBy: "somchai",
			VM:        &dest.VM{ID: "77162539044" + fmt.Sprint(n), Name: name, MACs: []string{fmt.Sprintf("fe:fc:fe:3a:10:%02x", n)}},
			Spec:      &dest.VMSpec{Name: name, CPUs: 8, MemoryMB: 32768, DiskMB: []int64{81920, 102400}, OS: os},
			Origin:    &Origin{Site: "vc-bkk", Connection: "vc-bkk.example.internal", Platform: "vsphere", Datacenter: "DC1", Cluster: "PROD-A", Host: "esx-07", Tags: []string{"env=prod"}},
			SourceRef: fmt.Sprintf("vm-%d", 1040+n),
			Passes: []Pass{
				{Start: t0, Seconds: 5400, OK: true, Compared: 180 << 30, Changed: 150 << 30, Wire: 60 << 30},
				{Start: cut.Add(time.Duration(n) * 10 * time.Minute), Seconds: 455, OK: true, Final: true, Cutover: 506, Compared: 180 << 30, Changed: 2 << 30, Wire: 1 << 30,
					Virtio: true, VirtioNet: true, Tools: true, Finalized: true, Finalize: fin("clear 192.0.2.21#0=-")},
			},
			Log: []string{"12-12 13:00:00 job created", "12-12 21:08:31 CUTOVER complete"}}
		if mod != nil {
			mod(j, src)
		}
		m.Nodes[src.ID], m.Jobs[id] = src, j
		return j
	}
	row := func(key, state, text string) CheckRow {
		return CheckRow{Key: key, State: state, Text: text, At: cut.Add(10 * time.Minute)}
	}
	allChecked := []CheckRow{row(rowStarted, rowChecked, "the platform says the VM runs"), row(rowUp, rowChecked, "the system reported from inside the new VM"),
		row(rowAnswers, rowChecked, "192.0.2.22 answered the manager"), row(rowCards, rowChecked, "1 of 1 card has its address"), row(rowDisks, rowChecked, "2 of 2 disks are online")}

	mk("sql", "fin-sql01", "Microsoft Windows Server 2019 (64-bit)", func(j *Job, src *Node) {
		src.Machine.NICs = append(src.Machine.NICs, inventory.NIC{Name: "Ethernet1", MAC: "00:50:56:8a:10:99", Addrs: []string{"192.0.2.149/25"}})
		j.VM.MACs = append(j.VM.MACs, "fe:fc:fe:3a:10:99")
		j.VMAddrs = []VMAddr{{MAC: j.VM.MACs[0], Addrs: []string{"192.0.2.21/25"}, From: "guest", At: cut}}
		j.AppGroup, j.AppTier = "finance-erp", 1
		j.Plan = &JobPlan{List: "wave7.csv", Key: "row 212", Owner: "finance"}
		j.GuestRoles = &GuestRoles{At: t0, From: "look", Roles: []inventory.Role{{Kind: "sql-server", Name: "MSSQLSERVER", Evidence: "service MSSQLSERVER", Stop: []string{"MSSQLSERVER"}}}}
		j.Check = &AfterCheck{State: checkLook, Since: cut.Add(8 * time.Minute), At: cut.Add(10 * time.Minute), Why: "1 of 2 cards has its address",
			Rows: []CheckRow{row(rowStarted, rowDone, "HCI took the start order"), row(rowUp, rowChecked, "the system reported from inside the new VM"),
				row(rowAnswers, rowChecked, "192.0.2.21 answered the manager"), row(rowCards, rowLook, "the system reported 1 of 2 cards set"), row(rowDisks, rowDone, "set to come online at the first start")}}
	})
	mk("app", "fin-app01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.AppGroup, j.AppTier = "finance-erp", 2
		j.Check = &AfterCheck{State: checkOK, Since: cut, At: cut.Add(10 * time.Minute), Rows: allChecked}
	})
	mk("rpt", "fin-rpt02", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.Destination = "scp-bkk"
		j.Target = &Target{Pool: "p1", PoolName: "Pool-A", Tenant: "t1", TenantName: "finance", Group: "g1", GroupName: "erp"}
		at := cut.Add(time.Hour)
		j.SCP = &Handover{State: "done", At: &at}
	})
	mk("win", "fin-old01", "Microsoft Windows Server 2012 R2 (64-bit)", func(j *Job, src *Node) {
		src.Machine.Platform = "windows"
		j.SourceAfter, j.ShutdownSrc, j.KeepAgent = "disconnect", false, true
		j.Params = map[string]string{"stop_services": "MSSQLSERVER,SQLSERVERAGENT"}
		j.SrcSvcStopped, j.SrcSvcHeard, j.SvcLeftStopped = []string{"SQLSERVERAGENT", "MSSQLSERVER"}, true, []string{"SQLSERVERAGENT", "MSSQLSERVER"}
		j.Shadow = &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:"}, Writers: []string{"SqlServerWriter", "System Writer"}}
		j.Check = &AfterCheck{State: checkPending, Since: cut, At: cut.Add(2 * time.Minute), Why: "the new system has not reported yet",
			Rows: []CheckRow{row(rowStarted, rowDone, "HCI took the start order")}}
	})
	mk("dc", "fin-ad01", "Microsoft Windows Server 2019 (64-bit)", func(j *Job, src *Node) {
		j.SourceAfter, j.ShutdownSrc = "keep", false
		j.GuestRoles = &GuestRoles{At: t0, From: "look", Roles: []inventory.Role{{Kind: inventory.RoleDC, Evidence: "NTDS service and SYSVOL share"}}}
		j.RoleAck = &RoleAck{Kind: inventory.RoleDC, At: cut}
		j.Check = &AfterCheck{State: checkOK, Since: cut, At: cut.Add(10 * time.Minute), Rows: allChecked}
	})
	mk("gw", "fin-gw01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.State, j.FailedStep = "failed", "address.look"
		j.Detail = "the final copy is complete and the system is adapted, but the new VM was NOT switched to its own disk and NOT started: 192.0.2.26 is answered by 00:50:56:8a:10:06 on the new VM's network"
		j.Passes[1].Finalize = fin("answered 192.0.2.26#0=00:50:56:8a:10:06@eth0")
		j.Passes[1].Cutover = 0
		j.SourceHold = &SourceHold{At: cut, Why: "address", After: "shutdown"}
	})
	mk("etl", "fin-etl01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.State, j.FailedStep = "failed", "hook.before-start"
		j.Detail = "the hook before the start said no: change window not open"
		j.Passes[1].Cutover = 0
		j.HookHold = &HookHold{At: cut, Point: "before-start", Why: "refused", Status: 409, Answer: "change window not open"}
	})
	mk("web", "fin-web01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.State, j.Detail = "cutover", "ready; waits for the other machines of its group"
		j.AppGroup, j.AppTier = "finance-erp", 3
		j.Passes[1].Cutover = 0
		j.GroupWait = &GroupWait{Since: cut, Run: "g1"}
	})
	mk("file", "fin-file01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.State, j.FailedStep, j.Detail = "failed", "disk.send", "the copy failed: the connection to the new VM was lost"
		j.Passes = []Pass{j.Passes[0], {Start: cut, Seconds: 30, OK: false, Error: "connection lost"}}
	})
	mk("test", "fin-test01", "Ubuntu 22.04", func(j *Job, src *Node) {
		j.State, j.PassNo = "synced", 1
		j.Passes = j.Passes[:1]
	})
	arch := mk("arch", "fin-arch01", "Ubuntu 22.04", nil)
	a := &ArchivedJob{ID: arch.ID, Name: arch.Name, Wave: arch.Wave, State: "done", Created: arch.Created, DoneAt: cut, ArchivedAt: cut.Add(24 * time.Hour)}
	a.Report = m.reportOf(arch)
	m.archive = append(m.archive, a)
	delete(m.Jobs, "arch")

	// The stored steps of sql's cutover: the source went off first, the look
	// found nobody, the hooks answered.
	sec := 0
	ev := func(role, step, ph, level, msg string) *trace.Event {
		sec += 20
		at := cut.Add(time.Duration(sec) * time.Second)
		return &trace.Event{T: at, RT: at, Seq: uint64(1000 + sec), Role: role, Job: "sql", Pass: 2, Step: step, Ph: ph, Level: level, Msg: msg, DurMS: 4000}
	}
	m.store.append(
		ev("manager", "hook.before-cutover", trace.PhOK, "info", "the hook at automation.example.internal answered 200: go on"),
		ev("manager", "pass.start", "", "info", "final copy"),
		ev("source", "source.space", "", "info", "the source's storage kept its free space: lowest seen 412 GiB free on DS-SSD-02, the floor is 150 GiB"),
		ev("source", "disk.send", trace.PhOK, "info", "disk 1 compared"),
		ev("manager", "finalize", trace.PhOK, "info", "adapted"),
		ev("manager", "address.look", trace.PhOK, "info", "looked for 192.0.2.21, 192.0.2.149 on the new VM's network before the start: nobody answered"),
		ev("manager", "boot.switch-to-disk", trace.PhOK, "info", "VM boots from disk 1"),
		ev("manager", "power.source-off", trace.PhOK, "info", "the source is off: it was shut down before the final copy, as chosen, so nothing was written on it after what the new VM holds"),
		ev("manager", "power.dest-on", trace.PhOK, "info", "the new VM is started"),
		ev("manager", "hook.after-cutover", trace.PhFail, "warn", "automation.example.internal could not be told (3 tries): connection refused. The cutover is finished all the same: do yourself what that hook does"),
	)
	return m
}

func reportPageOf(t *testing.T, m *Manager, query string) string {
	t.Helper()
	w := httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?"+query, nil))
	if w.Code != 200 {
		t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
	}
	return wholeName.ReplaceAllString(w.Body.String(), "$1")
}

// wholeName: a name that is kept on one line (namesHTML); the tests read the words.
var wholeName = regexp.MustCompile(`<span class="nm">([^<]*)</span>`)

// What one machine's page says, state by state: the verdict, what needs a
// person, and what each statement rests on.
func TestReportPageSaysWhatEachStateIs(t *testing.T) {
	m := pageFixture(t)
	type want struct {
		result  string
		verdict string // the class of the verdict band
		has     []string
		never   []string
	}
	for id, x := range map[string]want{
		"sql": {resLook, "bad", []string{"Needs a look", "Set the IP addresses of the new VM&#39;s network cards", "192.0.2.149/25", "MAC fe:fc:fe:3a:10:99",
			"The system reported 1 of 2 cards set", "ordered by somchai", "Downtime", "nobody answered", "SQL Server", "finance-erp · Tier 1", "wave7.csv",
			"lowest seen 412 GiB free", "It was shut down before the final copy", "Do yourself what the hook after the cutover does", "could not be told (3 tries)",
			"Let the people who use this one try it: SQL Server", "PROD-A", "vm-1041", "vc-bkk.example.internal", "Same IP address", "Not reported",
			"hcimig does not test applications", "Looked through by", "community-supported tool, not a Sangfor product", "a record, not a guarantee"},
			[]string{`class="verdict ok"`, "SECRET-sql", "addr-probe="}},
		"app": {resChecked, "ok", []string{"the check after the cutover found its system up", "192.0.2.22 answered the manager", "2 of 2 disks are online", "Nothing needs you now"},
			[]string{`class="need bad"`, `class="need warn"`, `class="check bad"`}},
		"rpt": {resPending, "warn", []string{"Not checked yet", "Nothing has confirmed yet that its new system is up", "The record has no check after the cutover for this machine", "Check that the new system is up",
			"Pool-A · finance · erp", "done: the VM is in its tenant"}, []string{`class="verdict ok"`, `class="need bad"`}},
		"win": {resPending, "warn", []string{"The new system has not reported yet", "The source said it stopped: SQLSERVERAGENT, MSSQLSERVER", "Still stopped on the source, as chosen: SQLSERVERAGENT, MSSQLSERVER. The new VM starts them by itself",
			"2 writer(s) took part", "Taken off the network (its cards), as chosen", "The check after the cutover did not look at this"},
			[]string{`class="verdict ok"`}},
		"dc": {resLook, "bad", []string{"It is a domain controller: the source was off before the final copy", "a person chose to cut over that way", "Check what this machine&#39;s role needs on the new VM",
			"The source was left running, as chosen", "Found to be", "domain controller: NTDS service and SYSVOL share"}, []string{`class="verdict ok"`}},
		"gw": {"failed", "bad", []string{"Waits for a person", "An IP address of the source answers on the new VM&#39;s network", "answered by 00:50:56:8a:10:06", "This cutover has not started the new VM"},
			[]string{`class="verdict ok"`, `class="verdict warn"`, "Downtime"}},
		"etl": {"failed", "bad", []string{"Waits for a person", "A hook stopped the cutover", "change window not open"}, []string{`class="verdict ok"`}},
		"web": {"cutover", "none", []string{"This machine is not cut over yet", "It waits for the other machines of its application group"}, []string{`class="verdict ok"`, `class="need bad"`}},
		"file": {"failed", "bad", []string{"Not finished: failed", "Find why it failed and start it again", "the connection to the new VM was lost", "disk.send", "connection lost"},
			[]string{`class="verdict ok"`, "What was checked"}},
		"test": {"synced", "none", []string{"This machine is not cut over yet", "copied; waiting for the next copy or the cutover", "not cut over yet"},
			[]string{`class="verdict ok"`, "What was checked", `class="need bad"`, "Then, when you are satisfied"}},
	} {
		h := reportPageOf(t, m, "job="+id+"&tz=420")
		if !strings.Contains(h, `class="verdict `+x.verdict+`"`) {
			t.Errorf("%s: the verdict band is not %q", id, x.verdict)
		}
		for _, s := range x.has {
			if !strings.Contains(h, s) {
				t.Errorf("%s: the page lacks %q", id, s)
			}
		}
		for _, s := range x.never {
			if strings.Contains(h, s) {
				t.Errorf("%s: the page has %q", id, s)
			}
		}
		// What to do is the title of a point: the line below it says why, and not that again.
		if _, need, ok := strings.Cut(h, "What needs you"); ok {
			need, _, _ = strings.Cut(need, "From and to")
			for _, s := range []string{"do yourself what that hook does", "before-start: refused", "what this role needs"} {
				if strings.Contains(need, s) {
					t.Errorf("%s: a point says twice what to do: %q", id, s)
				}
			}
		}
		m.mu.Lock()
		r := m.reportData(id)[0]
		m.mu.Unlock()
		m.reportTrails([]*reportMachine{r})
		if got := reportResult(r); got != x.result {
			t.Errorf("%s: result %q, want %q", id, got, x.result)
		}
	}
	// The time without the machine: from the start of the final copy (the
	// source went off first) to the start of the new VM, from the steps.
	// A cutover that waits for a person has one thing to do first, said once,
	// and its page does not speak of a source that was shut down.
	for _, id := range []string{"gw", "etl"} {
		h := reportPageOf(t, m, "job="+id)
		if n := strings.Count(h, `class="need bad"`); n != 1 || strings.Contains(h, "no longer kept") || !strings.Contains(h, "The cutover has not come to the source yet") {
			t.Errorf("%s: %d things to do on the page of a held cutover, or it says what is not so", id, n)
		}
	}
	m.mu.Lock()
	r := m.reportData("sql")[0]
	m.mu.Unlock()
	m.reportTrails([]*reportMachine{r})
	if s := r.step("pass.start"); s == nil || !r.sourceOffAt().Equal(s.At) || r.offFirst() != "off" {
		t.Errorf("sql: the source went off first, at the start of the final copy: %v %q", r.sourceOffAt(), r.offFirst())
	}
	m.mu.Lock()
	r = m.reportData("app")[0]
	m.mu.Unlock()
	m.reportTrails([]*reportMachine{r})
	if !r.sourceOffAt().IsZero() || strings.Contains(reportPageOf(t, m, "job=app"), "Downtime") {
		t.Error("app: a time without the machine is given although nothing says the source went off first")
	}
}

// A machine whose next try starts by itself (here: its source's storage was
// short of free space) waits in the list of machines and needs nobody. Its
// report said that it had failed, and asked a person to start it again.
func TestReportOfAMachineThatTriesAgainByItself(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["file"]
	at := time.Now().Add(15 * time.Minute)
	j.RetryAt, j.RetryNo, j.RetryMax, j.RetryWhy = &at, 1, 6, retryWhySpace
	j.FailedStep, j.Detail = "source.space", spaceWaits+" (1 of 6)"
	m.mu.Unlock()
	for _, lang := range []string{"en", "th"} {
		w := reportWords[lang]
		one, all := reportPageOf(t, m, "job=file&lang="+lang), reportPageOf(t, m, "lang="+lang)
		if !strings.Contains(one, `class="verdict none"`) || !strings.Contains(one, w["p.v.open"]) || strings.Contains(one, `class="need bad"`) || strings.Contains(one, w["p.v.failed"]) {
			t.Errorf("%s: its page does not say that it is only not cut over yet", lang)
		}
		for name, h := range map[string]string{"its page": one, "the report of all": all} {
			if w["st.waits"] == "" || !strings.Contains(h, w["st.waits"]) || strings.Contains(h, w["p.need.failed"]) || strings.Contains(h, w["p.res.failed"]) {
				t.Errorf("%s: %s does not say that it goes on by itself, or asks a person to start it again", lang, name)
			}
		}
	}
	// Its source does not report: that is for a person, as in the list.
	m.mu.Lock()
	m.Nodes[j.SourceNode].LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if h := reportPageOf(t, m, "job=file"); !strings.Contains(h, `class="need bad"`) || !strings.Contains(h, reportWords["en"]["p.need.problem"]) {
		t.Error("the source does not report, and the page says nothing of it")
	}
	// The last try is over.
	m.mu.Lock()
	m.Nodes[j.SourceNode].LastSeen, j.RetryAt = time.Now(), nil
	m.mu.Unlock()
	if h := reportPageOf(t, m, "job=file"); !strings.Contains(h, "Not finished: failed") || !strings.Contains(h, "Find why it failed and start it again") {
		t.Error("given up, and the page does not say so")
	}
}

var reportCheckRE = regexp.MustCompile(`<div class="check( bad)?"><svg class="ico (ok|warn|bad|none)">`)

// Nothing is good without a record that says so: a machine that was cut
// over with no check after it, no stored steps and a final copy that read
// only what the source's record named has not one "Checked" line about the
// new system, is not "checked", and its page has no green verdict.
func TestReportNothingGoodWithoutEvidence(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["rpt"]
	j.Passes[1].NotRead, j.Passes[1].Written = 178<<30, 2<<30
	j.Passes[1].Finalize = "[finalize] source: x\n"
	r := m.reportOf(j)
	m.mu.Unlock()
	c := reportCtx{w: reportWords["en"], z: time.UTC}
	gs := c.checks(r)
	if len(gs) != 3 {
		t.Fatalf("groups: %d", len(gs))
	}
	for _, g := range gs {
		for _, row := range g.Rows {
			if row.K == rsOK {
				t.Errorf("%q is Checked with nothing behind it: %s", row.Q, row.Ev)
			}
			if row.Ev == "" || row.Q == "" {
				t.Errorf("a statement without its words or what it rests on: %+v", row)
			}
		}
	}
	if got := resultOf(r, gs); got != resPending {
		t.Errorf("result %q", got)
	}
	// Every state of every page is one of the four, with its word beside the shape.
	for _, id := range []string{"sql", "app", "rpt", "win", "dc", "gw"} {
		for _, lang := range []string{"en", "th"} {
			h := reportPageOf(t, m, "job="+id+"&lang="+lang)
			if n := len(reportCheckRE.FindAllString(h, -1)); n < 5 {
				t.Errorf("%s %s: %d statements", id, lang, n)
			}
			if strings.Count(h, `<span class="st `) < len(reportCheckRE.FindAllString(h, -1)) {
				t.Errorf("%s %s: a statement without its word", id, lang)
			}
		}
	}
	// A machine is "checked" only by the check after the cutover.
	m.mu.Lock()
	m.Jobs["app"].Check.State = checkPending
	r = m.reportOf(m.Jobs["app"])
	m.Jobs["app"].Check = nil
	r2 := m.reportOf(m.Jobs["app"])
	m.mu.Unlock()
	if reportResult(r) != resPending || reportResult(r2) != resPending {
		t.Errorf("without a finished check: %q, %q", reportResult(r), reportResult(r2))
	}
}

var reportURLRE = regexp.MustCompile(`(?i)(https?:|ftp:|//[a-z0-9]|<script|<link|<iframe|@import|url\(|\bon[a-z]+=")`)

// The page asks nothing of the network, in any kind and either language,
// and both languages say the same things.
func TestReportHoldsNoExternalResource(t *testing.T) {
	m := pageFixture(t)
	for _, q := range []string{"job=sql", "job=gw", "wave=W07+Finance", "wave=W07+Finance&full=1", "app_group=finance-erp", ""} {
		for _, lang := range []string{"en", "th"} {
			h := reportPageOf(t, m, q+"&lang="+lang+"&view=1")
			if x := reportURLRE.FindString(h); x != "" {
				t.Errorf("%s (%s): the page holds %q", q, lang, x)
			}
			for _, s := range []string{"@page{size:A4", "print-color-adjust:exact", `<html lang="` + lang + `">`, "%!", "ZgotmplZ", "<no value>"} {
				if strings.Contains(h, s) != (s[0] == '@' || s[0] == 'p' || s[0] == '<' && s[1] == 'h') {
					t.Errorf("%s (%s): %q", q, lang, s)
				}
			}
			if strings.Contains(h, "SECRET-") {
				t.Errorf("%s (%s): a job's token is on the page", q, lang)
			}
		}
	}
	th := reportPageOf(t, m, "job=sql&lang=th")
	if why := reportWords["th"]["p.rec.lang"]; why == "" || !strings.Contains(th, why) || strings.Contains(reportPageOf(t, m, "job=sql&lang=en"), `<p class="sub"></p>`) {
		t.Error("a Thai reader is not told why the record is in English, or an English one gets an empty line")
	}
	for _, s := range []string{"ตรวจแล้ว", "ต้องให้คนตรวจ", "ไม่ใช่ผลิตภัณฑ์ของ Sangfor", "สิ่งที่ต้องทำ", "ตั้ง IP ของการ์ดเครือข่ายบน VM ใหม่", "line-height:1.75", "ถามหา IP บนเครือข่ายของ VM ใหม่ก่อนเปิด: ไม่มีเครื่องใดตอบ"} {
		if !strings.Contains(th, s) {
			t.Errorf("the Thai page lacks %q", s)
		}
	}
	for _, s := range []string{"Needs a look", "Checked:", "What needs you"} {
		if strings.Contains(th, s) {
			t.Errorf("the Thai page has the English %q", s)
		}
	}
}

// What holds up a machine is said in the report's language: every cause that the list of
// machines knows, with the names that belong to it. English is causeText itself.
func TestReportCausesInBothLanguages(t *testing.T) {
	causes := []string{"other-manager:mgr-b", "collector-offline:col-1", "manager-moved:192.0.2.5", "sites-offline:4", "source-offline:local", "source-offline:host-9", causeSetBack, "receiver-offline:manual", "receiver-offline:hci-1",
		"connection-locked:vc-1", "destination-blocked:hci-1", "destination-full:hci-1", "vm-late:hci-1", "handover:admin", "handover:finance",
		"retrying:source.snapshot", "retrying:pass.done", "failed:power.dest-on", "failed:pass.done", "vm-claimed:192.0.2.7", "vm-new-address:192.0.2.7", "source-elsewhere:192.0.2.7",
		"agent-service", "check-look", "source-off", "source-put-back", "went-back", causePlanHeld, causeNotThrough, "pass-session-ended"}
	for _, w := range []*retryWait{spaceWait, heldWait, goneWait, silentWait, recordWait, movedWait, awayWait} {
		causes = append(causes, "retrying:"+w.step)
	}
	for _, s := range []string{"address.look", "finalize.starts", "hook.before-start", "power.source-off", stepSvcStay, stepClock} {
		causes = append(causes, "failed:"+s)
	}
	// A sentence more in causeText needs its line above and its Thai.
	src, err := os.ReadFile("machines.go")
	if err != nil {
		t.Fatal(err)
	}
	f := string(src[bytes.Index(src, []byte("\nfunc causeText(")):])
	if n := strings.Count(f[:strings.Index(f, "\n}\n")], "return ") - 1; n != len(causes) {
		t.Errorf("causeText has %d sentences, this test knows %d", n, len(causes))
	}
	thai := regexp.MustCompile(`[\x{0E00}-\x{0E7F}]`)
	for _, k := range causes {
		en, th := reportCtx{w: reportWords["en"]}.causeSaid(k), reportCtx{w: reportWords["th"]}.causeSaid(k)
		if en != causeText(k) || en == k {
			t.Errorf("%s in English: %q", k, en)
		}
		if th == en || !thai.MatchString(th) || strings.ContainsAny(th, "{}") {
			t.Errorf("%s in Thai: %q", k, th)
		}
		for _, v := range causeParts(k).Args {
			if v != "manual" && !strings.Contains(v, ".") && !strings.Contains(th, v) {
				t.Errorf("%s in Thai lacks %q: %q", k, v, th)
			}
		}
		if strings.Contains(th, "manual") {
			t.Errorf("%s in Thai: %q", k, th)
		}
	}
}

// A report of several machines: the first page is the sign-off, then one
// line per machine with those that need a person first, then a page for
// each machine that is not closed; full=1 gives every machine its page.
func TestReportOfAWave(t *testing.T) {
	m := pageFixture(t)
	h := reportPageOf(t, m, "wave=W07+Finance&tz=420")
	plain := func(h string) string { return strings.Join(strings.Fields(tagsOf.ReplaceAllString(h, " ")), " ") }
	for _, s := range []string{"1 Migrated and checked", "3 Not checked yet", "2 Needs a look", "5 Not finished", "Cutovers ran 21:10 to 22:58 2026-12-12 Cutover per machine"} {
		if n := strings.Count(plain(h), s); n != 1 {
			t.Errorf("the numbers of the wave's report: %q %d times", s, n)
		}
	}
	if s := plain(reportPageOf(t, m, "wave=W07+Finance&tz=540")); !strings.Contains(s, "Cutovers ran 2026-12-12 to 2026-12-13 2026-12-12 23:10 to 2026-12-13 00:58 Cutover") {
		t.Errorf("cutovers that ran past midnight: %.900s", s)
	}
	for _, s := range []string{"W07 Finance", "10 of 11 still open", "6 of 11 machines are cut over.",
		"What needs a person", "Set the IP addresses of the new VM&#39;s network cards", "Check that the new system is up", "fin-rpt02 · fin-old01 · fin-arch01",
		"Looked through by", "For the owner of the machines", "All 11 machines", "Application groups", "<b>finance-erp</b>", "SCP · finance",
		"Cutover per machine", "8<small> min </small>26<small> s</small>", "SQL Server", "domain controller (1)", "community-supported tool, not a Sangfor product"} {
		if !strings.Contains(h, s) {
			t.Errorf("the wave's report lacks %q", s)
		}
	}
	// The counts on the four cards, in their order.
	if got := regexp.MustCompile(`<div class="count"><b>(\d+)</b>`).FindAllStringSubmatch(h, -1); len(got) != 4 || got[0][1] != "1" || got[1][1] != "3" || got[2][1] != "2" || got[3][1] != "5" {
		t.Errorf("counts: %v", got)
	}
	// The list: what needs a person first.
	list := h[strings.Index(h, "All 11 machines"):]
	pos := func(name string) int { return strings.Index(list, ">"+name+"<") }
	if !(pos("fin-sql01") < pos("fin-rpt02") && pos("fin-ad01") < pos("fin-rpt02") && pos("fin-rpt02") < pos("fin-gw01") && pos("fin-gw01") < pos("fin-app01") && pos("fin-app01") < pos("fin-test01")) ||
		pos("fin-sql01") < 0 || pos("fin-test01") < 0 {
		t.Errorf("order of the list: sql %d dc %d rpt %d gw %d app %d test %d", pos("fin-sql01"), pos("fin-ad01"), pos("fin-rpt02"), pos("fin-gw01"), pos("fin-app01"), pos("fin-test01"))
	}
	// Pages: not for the machine that is closed, nor for those that simply are not cut over yet.
	// Nor for one that is only not checked yet: that is said once, with the machines.
	for id, wantPage := range map[string]bool{"sql": true, "dc": true, "gw": true, "etl": true, "file": true, "rpt": false, "win": false, "arch": false, "app": false, "test": false, "web": false} {
		if got := strings.Contains(h, `id="m-`+id+`"`); got != wantPage {
			t.Errorf("page of %s in the brief report: %v, want %v", id, got, wantPage)
		}
	}
	full := reportPageOf(t, m, "wave=W07+Finance&full=1")
	for _, id := range []string{"sql", "app", "test", "web", "arch"} {
		if !strings.Contains(full, `id="m-`+id+`"`) {
			t.Errorf("full=1: no page of %s", id)
		}
	}
	// One machine: no list, no first page of a wave.
	if one := reportPageOf(t, m, "job=app"); strings.Contains(one, "machines are cut over") || strings.Contains(one, `class="count"`) || !strings.Contains(one, "For the owner of the machine (name") {
		t.Error("the report of one machine has a wave's first page, or no sign lines")
	}
	// An application group: its machines only.
	if g := reportPageOf(t, m, "app_group=finance-erp"); !strings.Contains(g, "All 3 machines") || !strings.Contains(g, "application group") || strings.Contains(g, "fin-rpt02") {
		t.Error("the group's report is not of its three machines")
	}
	// The archived machine: in the report from its own record, which a report does not write to.
	m.mu.Lock()
	a := m.archive[0].Report
	m.mu.Unlock()
	if a.TrailRead || a.Steps != nil || !strings.Contains(h, "fin-arch01") {
		t.Error("the archived machine: missing, or its stored record was written to")
	}
}

// Lab r139 (ops 9): 74 machines made 355 A4 pages, the figure said "09:11 to
// 13:28" for cutovers 8 days apart, and the page to sign ran on. In a report
// not asked for in full, a machine that needs a look or stopped has a few lines:
// what needs a person and why; the figure names the days when they differ;
// the page to sign has each thing left to do once.
func TestReportOfSeveralStaysShort(t *testing.T) {
	m := pageFixture(t)
	brief := reportPageOf(t, m, "wave=W07+Finance&tz=420")
	full := reportPageOf(t, m, "wave=W07+Finance&full=1&tz=420")
	page := func(h, id string) string {
		i := strings.Index(h, `id="m-`+id+`"`)
		if i < 0 {
			t.Fatalf("no page of %s", id)
		}
		p := h[i:]
		for _, next := range []string{`class="mpage"`, `class="mblock"`, `<p class="foot">`} {
			if j := strings.Index(p[1:], next); j >= 0 {
				p = p[:j]
			}
		}
		return p
	}
	b, f := page(brief, "sql"), page(full, "sql")
	for _, s := range []string{"Set the IP addresses", "The system reported 1 of 2 cards set", "Needs a look", "192.0.2.149/25"} {
		if !strings.Contains(b, s) {
			t.Errorf("brief page of a machine lacks %q", s)
		}
	}
	for _, s := range []string{"From and to", "Options chosen", "The record, first and last lines", "What hcimig changed", `class="tiles"`, "What was checked"} {
		if strings.Contains(b, s) {
			t.Errorf("brief page of a machine still has %q", s)
		}
		if !strings.Contains(f, s) {
			t.Errorf("full page of a machine lacks %q", s)
		}
	}
	if len(b)*5 > len(f) {
		t.Errorf("brief page %d bytes, full %d", len(b), len(f))
	}
	if one := reportPageOf(t, m, "job=sql"); !strings.Contains(one, "From and to") || strings.Contains(one, `class="mblock"`) {
		t.Error("the report of one machine is not whole")
	}
	// The figure: clock times within a day, days across days.
	ms := func() []*reportMachine {
		m.mu.Lock()
		defer m.mu.Unlock()
		var l []*reportMachine
		for _, id := range []string{"sql", "app"} {
			l = append(l, m.reportOf(m.Jobs[id]))
		}
		return l
	}
	l := ms()
	c := reportCtx{w: reportWords["en"], z: time.FixedZone("", 7*3600)}
	day := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC) // 09:00 at UTC+7
	l[0].CutoverAt, l[0].CutoverSecs, l[1].CutoverAt, l[1].CutoverSecs = day, 60, day.Add(3*time.Hour), 60
	l[0].Done, l[1].Done = true, true
	l[0].CutoverEnd, l[1].CutoverEnd = time.Time{}, time.Time{}
	if v := string(c.summary(l, reportOptions{Brief: true}).Tiles[0].V); !strings.Contains(v, "08:59") || !strings.Contains(v, "12:00") || strings.Contains(v, "2026-") {
		t.Errorf("one day: %s", v)
	}
	l[1].CutoverAt = day.Add(8 * 24 * time.Hour)
	if v := string(c.summary(l, reportOptions{Brief: true}).Tiles[0].V); !strings.Contains(v, "2026-12-12") || !strings.Contains(v, "2026-12-20") {
		t.Errorf("eight days: %s", v)
	}
	// The middle of an even number of cutovers lies between two of them.
	l[0].CutoverSecs, l[1].CutoverSecs = 9, 19
	for _, x := range c.summary(l, reportOptions{Brief: true}).Tiles {
		if x.K == c.w["p.s.per"] && (!strings.HasPrefix(string(x.V), "14<") || !strings.Contains(x.D, "19 s")) {
			t.Errorf("the median of 9 s and 19 s: %s, %s", x.V, x.D)
		}
	}
	// Things left to do: each once, with the machines, however many there are.
	seen := map[string]bool{}
	for _, x := range c.summary(l, reportOptions{Brief: true}).Todo {
		if seen[x.T] || !strings.Contains(x.Sub, "machine") {
			t.Errorf("left to do: %+v", x)
		}
		seen[x.T] = true
	}
}

// The CSV keeps its columns and says at the end what stands behind each state.
func TestReportCSVResult(t *testing.T) {
	m := pageFixture(t)
	w := httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?format=csv", nil))
	rows := csvRows(t, w.Body.Bytes())
	// "result" stays where it was: what came later ("old_tools", the old
	// platform's guest tools, a person's word, a start without a final copy) was
	// added behind it.
	at := 0
	for i, k := range rows[0] {
		if k == "result" {
			at = i
		}
	}
	if len(rows) != 12 || strings.Join(rows[0][at:], " ") != "result old_tools checked_by checked_at checked_note from_copy_of windows_licence source_maker source_model source_serial_number source_asset_number planned_at expected_seconds disk_data_encrypted left_copies source_limits owner" || rows[0][4] != "state" {
		t.Fatalf("%d rows, header ends %q", len(rows), rows[0][at:])
	}
	got := map[string]string{}
	for _, r := range rows[1:] {
		got[r[0]] = r[4] + "/" + r[at]
	}
	for name, want := range map[string]string{"fin-sql01": "done/needs-a-look", "fin-app01": "done/checked", "fin-rpt02": "done/not-checked-yet", "fin-old01": "done/not-checked-yet",
		"fin-ad01": "done/needs-a-look", "fin-gw01": "failed/failed", "fin-web01": "cutover/cutover", "fin-test01": "synced/synced", "fin-arch01": "done/not-checked-yet"} {
		if got[name] != want {
			t.Errorf("%s: state/result %q, want %q", name, got[name], want)
		}
	}
}

// A machine that a person took back to its source is not "migrated" and not
// "failed, start it again": the page says what was done to the new VM and
// what the source still needs.
func TestReportOfAMachineThatWentBack(t *testing.T) {
	m := pageFixture(t)
	j := m.Jobs["app"]
	j.State, j.FailedStep, j.Check = "failed", stepGoBack, nil
	j.Detail = "went back after the cutover: the new VM was powered off. THE SOURCE IS STILL OFF"
	j.Passes[len(j.Passes)-1].GivenUp = true // what going back does to the cutover's pass
	j.Back = &WentBack{At: j.Passes[len(j.Passes)-1].Start.Add(time.Hour), By: "somchai", ByHand: true,
		VM:     `the new VM "fin-app01" was powered off through its platform (not deleted; its disks are as they were at that moment)`,
		Source: "THE SOURCE IS STILL OFF: its reader is not reporting, so hcimig cannot start it. Start it on its own platform"}
	for lang, want := range map[string][]string{
		"en": {"Went back to the source", "Bring the source back yourself: hcimig could not", "was powered off through its platform", "THE SOURCE IS STILL OFF", "a person has to bring it back", "cut over 2026-", "taken back 2026-"},
		"th": {"ย้อนกลับไปใช้ต้นทาง", "นำต้นทางกลับมาด้วยตนเอง", "THE SOURCE IS STILL OFF", "ย้อนกลับ " + reportCtx{w: reportWords["th"], z: reportZone("420")}.short(j.Back.At)},
	} {
		h := reportPageOf(t, m, "job=app&tz=420&lang="+lang)
		for _, s := range want {
			if !strings.Contains(h, s) {
				t.Errorf("%s: the page of a machine that went back lacks %q", lang, s)
			}
		}
		for _, s := range []string{`class="verdict ok"`, "Find why it failed and start it again", "runs; not cut over", "หาสาเหตุที่ล้มเหลว", ">failed<", "Not cut over", "not cut over yet", "ล้มเหลว", "ยังไม่ได้ Cutover"} {
			if strings.Contains(h, s) {
				t.Errorf("%s: the page of a machine that went back says %q", lang, s)
			}
		}
	}
	// The source was brought back by its reader: a person checks it, and has nothing to bring back.
	j.Back.ByHand, j.Back.Source = false, "The source VM is started again through its platform"+goBackAsked
	if h := reportPageOf(t, m, "job=app&tz=420"); !strings.Contains(h, "Check that the source works again, then decide what is next") || strings.Contains(h, "Bring the source back yourself") {
		t.Error("a source that its reader brought back is not said so")
	}
	if h := reportPageOf(t, m, "wave=W07+Finance&tz=420"); !strings.Contains(h, "Went back to the source") {
		t.Error("the wave's list does not say that the machine went back")
	}
	for _, r := range csvOfReport(t, m, "") {
		if r["machine"] == "fin-app01" && r["result"] != "went-back" {
			t.Errorf("CSV result of a machine that went back: %q", r["result"])
		}
	}
}

// The line of the record that the page reads "the source went off before
// the final copy" from is still written with those words.
func TestReportOffFirstMarkIsInTheRecord(t *testing.T) {
	b, err := os.ReadFile("manager.go")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, l := range strings.Split(string(b), "\n") {
		if strings.Contains(l, `"power.source-off", trace.PhOK, m.srcOffWord(j, `) {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d lines of power.source-off are srcOffWord's, want 2 (shut down, disconnected)", n)
	}
	// Every wording of srcOffWord (srclook.go) carries the mark.
	m := &Manager{}
	at := time.Now()
	for _, j := range []*Job{{}, {SrcOffSaid: &at}, {srcLooked: &SourceLook{At: at}}, {srcLookUnsure: "no answer"}, {GroupWait: &GroupWait{}}} {
		for _, net := range []bool{false, true} {
			if w := m.srcOffWord(j, net); !strings.Contains(w, offFirstMark) {
				t.Errorf("%q lacks %q", w, offFirstMark)
			}
		}
	}
}

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }

// Thousands of machines: the brief report stays a first page, a list and a
// bounded number of pages; the full one is written page by page.
func TestReportAtThousandsOfMachines(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	base := map[string]*reportMachine{}
	for _, id := range []string{"sql", "app", "rpt", "gw", "test"} {
		base[id] = m.reportOf(m.Jobs[id])
	}
	m.mu.Unlock()
	const N = 6000
	ms := make([]*reportMachine, 0, N)
	for i := 0; i < N; i++ {
		id := []string{"app", "app", "app", "app", "app", "app", "rpt", "sql", "gw", "test"}[i%10]
		cp := *base[id]
		cp.ID, cp.Name = fmt.Sprintf("j%05d", i), fmt.Sprintf("srv-%05d", i)
		ms = append(ms, &cp)
	}
	t0 := time.Now()
	b, err := renderReport(ms, "en", "v", time.Now(), reportOptions{Brief: true, Kind: "all"})
	if err != nil {
		t.Fatal(err)
	}
	brief := time.Since(t0)
	h := string(b)
	if n := strings.Count(h, `class="mblock"`); n != reportFullMax || strings.Contains(h, `class="mpage"`) {
		t.Errorf("%d machines with what they need in the brief report, want %d", n, reportFullMax)
	}
	if n := strings.Count(h, `class="need `); n < reportFullMax || strings.Count(h[:strings.Index(h, "All 6000 machines")], `class="need `) > 8 {
		t.Errorf("the first page lists more than 8 things that need a person")
	}
	if !strings.Contains(h, "4800 of 6000 machines are cut over.") || !strings.Contains(h, "Need a look or are not finished, and are not below: 1000 more machines.") || !strings.Contains(h, ">srv-05999<") {
		t.Error("the first page or the list of 6000 machines is not whole")
	}
	if len(b) > 12<<20 {
		t.Errorf("the brief report of %d machines is %d MiB", N, len(b)>>20)
	}
	t0 = time.Now()
	var cw countWriter
	if err := renderReportTo(&cw, ms, "th", "v", time.Now(), reportOptions{Kind: "all"}); err != nil {
		t.Fatal(err)
	}
	full := time.Since(t0)
	t.Logf("%d machines: brief %d KiB in %v, full %d MiB in %v", N, len(b)>>10, brief.Round(time.Millisecond), cw.n>>20, full.Round(time.Millisecond))
	if brief > 20*time.Second || full > 120*time.Second {
		t.Errorf("too slow: brief %v, full %v", brief, full)
	}
	t0 = time.Now()
	c, err := renderReportCSV(ms)
	if err != nil || strings.Count(string(c), "\n") != N+1 || time.Since(t0) > 20*time.Second {
		t.Errorf("CSV of %d machines: %v, %d lines, %v", N, err, strings.Count(string(c), "\n"), time.Since(t0))
	}
	_ = io.Discard
}

// The three pages a person looks at before a change to the report goes
// out. Written only where build/report-look exists (it is not in the
// repository): machine EN, machine TH, wave EN.
func TestReportRenderSamples(t *testing.T) {
	dir := filepath.Join("..", "..", "build", "report-look")
	if _, err := os.Stat(dir); err != nil {
		t.Skip("no build/report-look")
	}
	m := pageFixture(t)
	m.mu.Lock()
	m.Options.ReportCustomer = "Example Co., Ltd."
	m.mu.Unlock()
	for name, q := range map[string]string{"machine-en": "job=sql&tz=420", "machine-th": "job=sql&tz=420&lang=th", "wave-en": "wave=W07+Finance&tz=420", "machine-ok-en": "job=app&tz=420",
		"machine-held-en": "job=gw&tz=420", "wave-th": "wave=W07+Finance&tz=420&lang=th"} {
		if err := os.WriteFile(filepath.Join(dir, name+".html"), []byte(reportPageOf(t, m, q)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, _ = planFixture(t)
	for _, lang := range []string{"en", "th"} {
		if err := os.WriteFile(filepath.Join(dir, "plan-"+lang+".html"), []byte(reportPageOf(t, m, "format=plan&wave=W08+Shop&tz=420&lang="+lang)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The lab, 25 December 2026: a Linux machine whose writes stayed paused until it
// was taken off its network, and which runs on there. Its report said "Source shut
// down" and "No: the source was shut down after the final copy", so somebody would have looked
// for a machine that is off; and that all of its disks had been compared, of which
// most was free space.
func TestReportOfASourceThatRunsOnWithoutItsNetwork(t *testing.T) {
	for _, after := range []string{"disconnect", "shutdown"} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["app"]
		p := &j.Passes[len(j.Passes)-1]
		p.NotRead, p.Unchanged, p.FSFree, p.FSFiles = 0, false, 70<<30, 4<<30
		j.SourceAfter, j.ShutdownSrc, j.OffBeforeFinal = after, after == "shutdown", ""
		end := p.Start.Add(time.Duration(p.Seconds) * time.Second)
		j.RanOn = &RanOn{Kept: true, From: p.Start, To: end, How: after}
		pass := j.PassNo
		m.mu.Unlock()
		ev := func(n int, role, step, msg string) *trace.Event {
			return &trace.Event{T: end, RT: end, Seq: uint64(9000 + n), Role: role, Job: "app", Pass: pass, Step: step, Ph: trace.PhOK, Level: trace.Info, Msg: msg}
		}
		m.store.append(ev(1, "source", "source.freeze", "writes paused"), ev(2, "source", "power.source-off", "the source goes off"))
		h := reportPageOf(t, m, "job=app&tz=0")
		off, on := []string{"Source shut down", "No: the source was switched off after the final copy", "until it was switched off ("},
			[]string{"Source taken off its network", "hcimig lets the writes go on once the source is off its network", "until it was taken off its network ("}
		if after == "shutdown" {
			off, on = on, off
		}
		for _, s := range append(on, "74.0 GiB of that is free space, page files and the like") {
			if !strings.Contains(h, s) {
				t.Errorf("%s: the page does not say %q", after, s)
			}
		}
		for _, s := range off {
			if strings.Contains(h, s) {
				t.Errorf("%s: the page says %q", after, s)
			}
		}
	}
}

// A source that did not shut down: its power was cut. The report says so with the
// reason, in the steps, in the statement about the source and in what was chosen, and
// nowhere that it was shut down. Where the final copy read such disks, what to check on
// the new VM is open until somebody did it.
func TestReportSaysThatThePowerOfTheSourceWasCut(t *testing.T) {
	const disks, check = "The new VM&#39;s disks are as after a power cut.", "Check its databases and services."
	for _, c := range []struct {
		cut   PowerCut
		first bool // before the final copy
		lang  string
		says  []string
	}{
		{PowerCut{platform.CutLate, 640}, true, "", []string{"Its power was cut after 11 min, because its system did not end by itself. " + disks, "It was told to shut down before the final copy.", check}},
		{PowerCut{platform.CutUnasked, 3}, true, "", []string{"Its power was cut, because its system could not be asked to shut down. " + disks, check}},
		{PowerCut{platform.CutOrdered, 2400}, true, "", []string{"Its power was cut after 40 min, as a person ordered. " + disks, check}},
		{PowerCut{platform.CutLate, 640}, false, "", []string{"Its power was cut after 11 min, because its system did not end by itself."}},
		{PowerCut{platform.CutLate, 640}, true, "&lang=th", []string{"ต้นทางถูก power off หลังสั่งปิดไป 11 นาที เพราะระบบปิดตัวเองไม่เสร็จ", "ถูก power off"}},
	} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["app"]
		p, line := j.Passes[len(j.Passes)-1], "the source goes off"
		if j.SrcCut = &c.cut; c.first {
			line = "the source is off: it " + j.offBefore()
		}
		end, pass := p.Start.Add(time.Duration(p.Seconds)*time.Second), j.PassNo
		m.mu.Unlock()
		m.store.append(&trace.Event{T: end, RT: end, Seq: 9001, Role: "manager", Job: "app", Pass: pass, Step: "power.source-off", Ph: trace.PhOK, Level: trace.Info, Msg: line})
		h := reportPageOf(t, m, "job=app&tz=0"+c.lang)
		if c.lang == "" {
			c.says = append(c.says, "Power of the source cut", "its power was cut", "Switched off: its power was cut")
		}
		for _, s := range c.says {
			if !strings.Contains(h, s) {
				t.Errorf("%+v, before the final copy %v: the page does not say %q", c.cut, c.first, s)
			}
		}
		for _, s := range []string{"was shut down", "Source shut down", "Shut down, as chosen", disks, check} {
			if strings.Contains(h, s) && (s != disks && s != check || !c.first) {
				t.Errorf("%+v, before the final copy %v: the page says %q", c.cut, c.first, s)
			}
		}
		if p := openOfPage(t, m, "job=app").point("powercut"); (p.Open == 1) != c.first || c.first && p.Text != "Check the databases and services" {
			t.Errorf("%+v, before the final copy %v: what is open: %+v", c.cut, c.first, p)
		}
	}
}

// Whether the old machine is off stood in three places of a machine's page and in a tile
// of its wave, with two answers: told to shut down, so look; and off. An agent goes off
// with its machine, so that it did is known only where something else saw it; a platform
// says so before the new VM is started.
func TestReportSaysOneThingAboutASourceThatWasShutDown(t *testing.T) {
	seen := map[string][]string{"": {"The source is off. Delete the source", "switched off at the cutover, not deleted", "Yes, it is off"}, "&lang=th": {"ต้นทางปิดอยู่", "ปิดตอน Cutover ยังไม่ถูกลบ", "ใช่ ยังปิดอยู่"}}
	told := map[string][]string{"": {"The source was told to shut down. Check that it is off.", "told to shut down at the cutover, not deleted", "Look whether it is off"}, "&lang=th": {"สั่งปิดต้นทางแล้ว", "สั่งปิดตอน Cutover ยังไม่ถูกลบ", "ให้ดูว่าปิดอยู่หรือไม่"}}
	from := time.Date(2026, 12, 12, 14, 28, 0, 0, time.UTC)
	ran := func(ro RanOn) func(j *Job) {
		ro.How, ro.From, ro.To = "shutdown", from, from.Add(9*time.Second)
		return func(j *Job) { j.RanOn = &ro }
	}
	off := from.Add(time.Hour)
	unsure := func(off *time.Time) func(j *Job) {
		return func(j *Job) { j.SrcUnsure = &SrcUnsure{At: from, Text: "nothing said so", Off: off} }
	}
	for _, c := range []struct {
		name, platform string
		off            bool
		set            func(j *Job)
	}{
		{"its platform", "vmware", true, func(*Job) {}},
		{"its platform, and it was not known at the start", "vmware", false, unsure(nil)},
		{"its platform, and it was not known until later", "vmware", true, unsure(&off)},
		{"its agent", "linux", false, func(*Job) {}},
		{"its agent said that it goes", "linux", false, ran(RanOn{Said: true})},
		{"its agent kept it paused until it went", "linux", false, ran(RanOn{Kept: true})},
		{"its agent, and its address went silent", "linux", true, ran(RanOn{})},
		{"its agent, before the final copy", "linux", true, func(j *Job) { j.OffBeforeFinal = "off" }},
	} {
		m := pageFixture(t)
		m.mu.Lock()
		m.Nodes["n-app"].Machine.Platform = c.platform
		c.set(m.Jobs["app"])
		m.mu.Unlock()
		for _, lang := range []string{"", "&lang=th"} {
			yes, no := told[lang], seen[lang]
			if c.off {
				yes, no = no, yes
			}
			h := reportPageOf(t, m, "job=app&tz=0"+lang)
			for _, s := range yes {
				if !strings.Contains(h, s) {
					t.Errorf("%s%s: it does not say %q", c.name, lang, s)
				}
				h = strings.ReplaceAll(h, s, "") // one of the Thai words holds the other
			}
			for _, s := range no {
				if strings.Contains(h, s) {
					t.Errorf("%s%s: it says %q", c.name, lang, s)
				}
			}
		}
	}

	m := pageFixture(t)
	tile := func(wave, want string) {
		h := reportPageOf(t, m, "wave="+wave+"&tz=0")
		_, h, _ = strings.Cut(h, "Sources now")
		if h = strings.Join(strings.Fields(tagsOf.ReplaceAllString(h, " ")), " "); !strings.HasPrefix(h, want) {
			t.Errorf("sources of the wave %s: %.90q, want %q", wave, h, want)
		}
	}
	tile("W07+Finance", "4 switched off 1 off the network · 1 left running · 5 not cut over Found")
	m.mu.Lock()
	m.Nodes["n-app"].Machine.Platform = "linux"
	m.mu.Unlock()
	tile("W07+Finance", "3 switched off 1 off the network · 1 left running · 1 told to shut down · 5 not cut over Found")
	m.mu.Lock()
	m.Jobs["app"].Wave = "W08"
	m.mu.Unlock()
	tile("W08", "1 told to shut down 0 off the network · 0 left running Application groups")
}

// The final copy is tried again by another reader, which finds the source off and
// does not know why: hcimig had switched it off for this cutover, and the report has
// that.
func TestReportOfASourceThatAnEarlierTrySwitchedOff(t *testing.T) {
	for _, cut := range []*PowerCut{nil, {platform.CutLate, 640}} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["app"]
		p := j.Passes[len(j.Passes)-1]
		j.SrcCut, j.OffBeforeFinal = cut, "off"
		end, pass := p.Start.Add(time.Duration(p.Seconds)*time.Second), j.PassNo
		said := "the source is off: it " + j.offBefore()
		m.mu.Unlock()
		m.store.append(&trace.Event{T: p.Start, RT: p.Start, Seq: 9001, Role: "source", Job: "app", Pass: pass, Step: "power.source-off", Ph: trace.PhOK, Level: trace.Info, Msg: "the source was off already", F: trace.F{"was_off": true}})
		m.store.append(&trace.Event{T: end, RT: end, Seq: 9002, Role: "manager", Job: "app", Pass: pass, Step: "power.source-off", Ph: trace.PhOK, Level: trace.Info, Msg: said})
		h, says := reportPageOf(t, m, "job=app&tz=0"), []string{"It was shut down before the final copy", "Source shut down", "Shut down, as chosen", "switched off at the cutover"}
		if cut != nil {
			says = []string{"Its power was cut after 11 min", "Power of the source cut", "Switched off: its power was cut", "switched off at the cutover"}
		}
		for _, s := range says {
			if !strings.Contains(h, s) {
				t.Errorf("cut %v: the page does not say %q", cut, s)
			}
		}
		for _, s := range []string{"did not shut it down", "off already"} {
			if strings.Contains(h, s) {
				t.Errorf("cut %v: the page says %q", cut, s)
			}
		}
		if n := openOfPage(t, m, "job=app").point("powercut").Open; (n == 1) != (cut != nil) {
			t.Errorf("cut %v: %d such points are open", cut, n)
		}
	}
}

// H1, the lab 2026-12-11 (release 140): a domain controller shut down
// before its final copy, its cutover held by the address look, the source
// started again 2 s later, then the cutover went on from the old copy. The
// page said "the record does not say" it was shut down, "the source stayed
// on during the final copy", and nothing about the stale copy. Now: with
// that record the three say it ran again; with G7's record (it stayed off
// while held) they say it was off.
func TestReportDCHeldThenReleased(t *testing.T) {
	for _, ranAgain := range []bool{true, false} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["dc"]
		j.SourceAfter, j.ShutdownSrc, j.RoleAck = "shutdown", true, nil
		if !ranAgain {
			j.OffBeforeFinal = "off" // G7: kept off while held, then the switch says so
		}
		start := j.Passes[1].Start
		m.mu.Unlock()
		sec := 0
		ev := func(role, step, ph, level, msg string) *trace.Event {
			sec += 20
			at := start.Add(time.Duration(sec) * time.Second)
			return &trace.Event{T: at, RT: at, Seq: uint64(5000 + sec), Role: role, Job: "dc", Pass: 2, Step: step, Ph: ph, Level: level, Msg: msg}
		}
		evs := []*trace.Event{
			ev("manager", "pass.start", "", "info", "final copy"),
			ev("source", "power.source-off", trace.PhOK, "info", "the source is off; the final copy reads its disks as they are"),
			ev("source", "disk.send", trace.PhOK, "info", "disk 1 compared"),
			ev("manager", "finalize", trace.PhOK, "info", "adapted"),
			ev("manager", "address.look", trace.PhFail, "warn", "AN ADDRESS OF THE SOURCE ANSWERS on the new VM's network: 192.0.2.25 is answered by fe:fc:fe:21:62:86"),
		}
		if ranAgain {
			evs = append(evs,
				ev("manager", "power.source-on", trace.PhStart, "info", "the cutover did not happen: the source, which was shut down before the final copy, is started again"),
				ev("source", "power.source-on", trace.PhOK, "info", "the source is running"))
		}
		evs = append(evs,
			ev("manager", "address.look", trace.PhOK, "info", "looked for 192.0.2.25 on the new VM's network before the start: nobody answers any more"),
			ev("manager", "boot.switch-to-disk", trace.PhOK, "info", "VM boots from disk 1"))
		if ranAgain {
			evs = append(evs, ev("source", "power.source-off", trace.PhOK, "info", "the source is off"))
		} else {
			evs = append(evs, ev("manager", "power.source-off", trace.PhOK, "info", "the source is off: it was shut down before the final copy, as chosen, so nothing was written on it after what the new VM holds"))
		}
		evs = append(evs, ev("manager", "power.dest-on", trace.PhOK, "info", "the new VM is started"),
			// Going back later is not "ran again".
			ev("manager", "power.source-on", trace.PhStart, "info", "going back: the source, which was shut down for the cutover, is started again by its reader"))
		m.store.append(evs...)
		h := reportPageOf(t, m, "job=dc&tz=0")
		m.mu.Lock()
		r := m.reportData("dc")[0]
		m.mu.Unlock()
		m.reportTrails([]*reportMachine{r})
		c := reportCtx{w: reportWords["en"], z: time.UTC}
		rows := map[string]reportRow{}
		for _, g := range c.checks(r) {
			for _, row := range g.Rows {
				rows[row.Key] = row
			}
		}
		role, src := rows["role"], rows["source"]
		if ranAgain {
			// The order to start it, the first word of it in the record (the
			// store keeps its own times).
			if r.ranAgain().IsZero() || r.ranAgain().After(r.step("boot.switch-to-disk").At) {
				t.Errorf("ran again at %v", r.ranAgain())
			}
			at := r.ranAgain().UTC().Format("15:04:05")
			if role.K != rsBad || !strings.Contains(role.Ev, "started again at "+at) || strings.Contains(role.Ev, "does not say") {
				t.Errorf("role row: %+v", role)
			}
			if src.K != rsBad || !strings.Contains(src.Ev, "started again at "+at) || strings.Contains(src.Ev, "stayed on during the final copy") {
				t.Errorf("source row: %+v", src)
			}
			for _, s := range []string{"The new VM is older than its source", "Check what this machine&#39;s role needs on the new VM", "Source started again"} {
				if !strings.Contains(h, s) {
					t.Errorf("the page lacks %q", s)
				}
			}
		} else {
			if !r.ranAgain().IsZero() || r.offFirst() != "off" {
				t.Errorf("kept off: ran again %v, off first %q", r.ranAgain(), r.offFirst())
			}
			if role.K != rsOK || role.Ev != reportWords["en"]["p.role.off"] {
				t.Errorf("role row: %+v", role)
			}
			if src.K != rsOK || src.Ev != reportWords["en"]["p.src.off"] {
				t.Errorf("source row: %+v", src)
			}
			if strings.Contains(h, "The new VM is older than its source") {
				t.Error("a source kept off is said to be newer than the new VM")
			}
		}
	}
}

// A source whose own system did not run while it was copied (the lab, 2026-12-25): the
// report said "The source was left running, as chosen", and to shut it down before the
// new VM is used.
func TestReportOfASourceAtRest(t *testing.T) {
	m := pageFixture(t)
	src := m.Nodes["n-dc"]
	for _, c := range []struct {
		set       func()
		row, todo string
	}{
		{func() { src.Machine.BootImage = true }, "not its own system, so nothing was written on it", "The source still runs hcimig's boot image; its own system is off"},
		{func() { src.Machine.BootImage, src.Machine.Platform = false, "image" }, "The source is a disk image file", "Keep it until you are satisfied"},
		{func() { src.Machine.Platform = "vmware" }, "The source was left running, as chosen", "The source was left running"},
	} {
		c.set()
		r := m.reportOf(m.Jobs["dc"])
		todo := strings.Join(r.todo(reportWords["en"]), "\n")
		if !strings.Contains(todo, c.todo) {
			t.Errorf("to do: want %q in\n%s", c.todo, todo)
		}
		page := reportPageOf(t, m, "job=dc&tz=420")
		if !strings.Contains(page, strings.ReplaceAll(c.row, "'", "&#39;")) {
			t.Errorf("the page does not say %q", c.row)
		}
	}
}
