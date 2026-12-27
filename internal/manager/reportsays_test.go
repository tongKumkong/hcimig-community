package manager

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// What the report says of a machine agrees with the machine's record, and one line of a
// page with the next.

var (
	pageStyle = regexp.MustCompile(`(?s)<style>.*?</style>|<svg.*?</svg>`)
	pageBlock = regexp.MustCompile(`</(div|p|li|tr|h1|h2|h3|h4|summary|section|pre|dd|title)>|<br>`)
	pageCell  = regexp.MustCompile(`</(td|th|dt|span)>`)
	pageTag   = regexp.MustCompile(`<[^>]*>`)
	pageSpace = regexp.MustCompile(`[ \t]+`)
)

// pageLines: the words of a report's page as a person reads them, a line for each
// paragraph and each row of a table (its cells between bars); only those with one of parts
// in them, all of them without parts.
func pageLines(t *testing.T, m *Manager, query string, parts ...string) string {
	t.Helper()
	m.Flush()
	h := strings.ReplaceAll(pageStyle.ReplaceAllString(reportPageOf(t, m, query), ""), "\n", " ")
	h = pageCell.ReplaceAllString(pageBlock.ReplaceAllString(h, "\n"), " | ")
	var out []string
	for _, l := range strings.Split(html.UnescapeString(pageTag.ReplaceAllString(h, "")), "\n") {
		l = strings.Trim(strings.TrimSpace(pageSpace.ReplaceAllString(l, " ")), "| ")
		take := l != "" && len(parts) == 0
		for _, p := range parts {
			take = take || strings.Contains(l, p)
		}
		if take {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// onlyThese: a report of these machines alone, by a wave of their own.
func onlyThese(m *Manager, ids ...string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range ids {
		m.Jobs[id].Wave = "W-only"
	}
	return "tz=0&wave=W-only"
}

// The platform kept the disks on IDE though the system in them has the VirtIO driver: the
// page, the table and the hand-off record name one disk type, and the switch is open.
func TestReportNamesTheDiskTypeThatThePlatformTook(t *testing.T) {
	m := pageFixture(t)
	for _, kept := range []bool{false, true} {
		m.mu.Lock()
		j := m.Jobs["app"]
		j.VM.IDEKept = kept
		m.mu.Unlock()
		bus, other, csv := "VirtIO", "IDE", "virtio"
		if kept {
			bus, other, csv = other, bus, "ide"
		}
		l := pageLines(t, m, "job=app&tz=0", "Disk after the cutover", "Hard disk 1")
		if strings.Count(l, "| "+bus) != 2 || strings.Contains(l, "| "+other) {
			t.Errorf("kept on IDE %v: %s", kept, l)
		}
		if got := csvOfReport(t, m, "format=csv&job=app")[0]["disk_after_cutover"]; got != csv {
			t.Errorf("kept on IDE %v: the table says %q", kept, got)
		}
		if open := openOfPage(t, m, "job=app").point("ide").Open; (open == 1) != kept {
			t.Errorf("kept on IDE %v: the switch to VirtIO is open %d times", kept, open)
		}
	}
	m.mu.Lock()
	j := m.Jobs["app"] // the same cutover, taken back by a person
	at := j.Passes[1].Start.Add(3 * time.Hour)
	j.State, j.FailedStep, j.Passes[1].GivenUp = "failed", stepGoBack, true
	j.Back = &WentBack{At: at, VM: "powered off", Source: "started"}
	r := m.reportFacts(j)
	m.mu.Unlock()
	if r.BackBus != "ide" {
		t.Errorf("the cutover that was taken back: %q", r.BackBus)
	}
}

// The final copy went by the source's record of what was written. Whether the rest was ever
// compared again depends on the copies between it and the first one.
func TestReportNamesTheCopyThatComparedEverything(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	first, final := j.Passes[0], j.Passes[1]
	final.NotRead, final.Written = 178<<30, 2<<30
	m.mu.Unlock()
	between := Pass{Start: first.Start.Add(2 * time.Hour), Seconds: 900, OK: true, Compared: 180 << 30, Changed: 1 << 30, CompareAll: true}
	record := between
	record.CompareAll, record.NotRead, record.Written = false, 179<<30, 1<<30
	failed := between
	failed.OK, failed.Error = false, "connection lost"
	audit := between
	audit.Audit = true
	verify := between
	verify.Rehash = true
	const never, copyOf = "nothing has compared the rest since the first copy", "The copy of 2026-12-12 08:00 compared every block."
	for _, x := range []struct {
		what  string
		p     Pass
		has   string
		state string
	}{
		{"one by the record", record, never, "Done, not checked"},
		{"one that failed", failed, never, "Done, not checked"},
		{"one that compared all", between, copyOf, "Checked"},
		{"one that tested the record", audit, copyOf, "Checked"},
		{"a verify", verify, "Every block was compared on 2026-12-12 08:00", "Checked"},
	} {
		m.mu.Lock()
		j.Passes, j.PassNo = []Pass{first, x.p, final}, 3
		m.mu.Unlock()
		_, l, _ := strings.Cut(pageLines(t, m, "job=app&tz=0", ""), "Everything on the disks was copied\n")
		l, _, _ = strings.Cut(l, "The source did not change after the final copy") // (the row: what was copied, and its state)
		if !strings.Contains(l, x.has) || !strings.Contains(l, x.state) || x.has != never && strings.Contains(l, never) {
			t.Errorf("%s: %q", x.what, l)
		}
	}
}

// Chosen disks are copied, and then the source gets one more. No copy has it and nobody chose
// that: said before the cutover, by the check after it and by the report until a person has
// looked. No other machine of a wave waits for it.
func TestAddedDiskIsNamedAfterTheCutover(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	src := m.Nodes[j.SourceNode]
	j.Disks = []string{"Hard disk 1", "Hard disk 2"}
	if l := m.cutoverCheckOf(j).DisksAdded; len(l) != 0 {
		t.Errorf("nothing was added: %+v", l)
	}
	src.Machine.Disks = append(src.Machine.Disks, inventory.Disk{Name: "Hard disk 3", Size: 500 << 30})
	m.noteDisksLeft(j, &transfer.SendResult{Left: []transfer.DiskRef{{Name: "Hard disk 3", Size: 500 << 30}}})
	if l := m.cutoverCheckOf(j).DisksAdded; len(l) != 1 || l[0].Name != "Hard disk 3" || l[0].Bytes != 500<<30 {
		t.Errorf("before the cutover: %+v", l)
	}
	j.State = "synced"
	if a := m.aheadOf(j, true); len(a.Risks) == 0 || a.Risks[0] != (reportRisk{"added", "Hard disk 3 (500.0 GiB)"}) {
		t.Errorf("the plan: %+v", a.Risks)
	}
	j.State = "done"
	old := *j.Check
	m.checkBegin(j, checkDriver{}, true)
	if r := j.Check.row(rowAdded); r == nil || r.State != rowLook || !strings.HasPrefix(r.Text, "not on the new VM: Hard disk 3 (500.0 GiB), added to the source after") {
		t.Errorf("the check: %+v", r)
	}
	for i := range j.Check.Rows {
		if r := &j.Check.Rows[i]; r.Key != rowAdded {
			r.State = rowChecked
		}
	}
	if j.Check.State, j.Check.Why = j.Check.worst(); j.Check.State != checkLook || !j.Check.wayOnly() {
		t.Errorf("a wave would wait for it: %+v", j.Check)
	}
	m.mu.Unlock()
	l := pageLines(t, m, "job=app&tz=0", "copied", "Hard disk 3")
	if !strings.Contains(l, "Added after this machine was set up, and not copied: Hard disk 3 (500.0 GiB).") || strings.Contains(l, "Everything on the disks was copied") || !strings.Contains(l, "Everything on the copied disks is on the new VM") {
		t.Errorf("the page: %s", l)
	}
	o := openOfPage(t, m, "job=app")
	if p := o.point(ptLook + rowAdded); p.Open != 1 || !strings.HasPrefix(p.Text, "Copy what is needed from the disk that was added") || o.Look != 1 {
		t.Errorf("open: %+v", o)
	}
	m.mu.Lock()
	j.Check = &old // cut over before the check looked at this: what was "Checked" stays so
	m.mu.Unlock()
	if o = openOfPage(t, m, "job=app"); o.Checked != 1 || o.Look != 0 || !strings.Contains(pageLines(t, m, "job=app&tz=0", "Hard disk 3"), "and not copied: Hard disk 3") {
		t.Errorf("an earlier cutover: %+v", o)
	}
}

// While a cutover waits for a person, its source is off, or off the network, by hcimig's own
// order. The report said "runs; not cut over" for it.
func TestReportSourceOfACutoverThatWaits(t *testing.T) {
	for off, now := range map[string]string{"off": "shut down by hcimig; the cutover is not finished", "net-off": "taken off the network by hcimig; the cutover is not finished", "": "runs; not cut over"} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["gw"]
		j.SrcOffFinal, j.OffBeforeFinal = off, off
		m.mu.Unlock()
		for _, q := range []string{"job=gw&tz=0", onlyThese(m, "gw")} {
			if l := pageLines(t, m, q, "runs; not cut over", "by hcimig; the cutover"); !strings.Contains(l, now) || off != "" && strings.Contains(l, "runs;") {
				t.Errorf("%q, %s: %s", off, q, l)
			}
		}
		m.mu.Lock()
		j.SrcStarted = &SrcStarted{Seen: time.Now()} // somebody started it since
		m.mu.Unlock()
		if l := pageLines(t, m, "job=gw&tz=0", "by hcimig; the cutover"); l != "" {
			t.Errorf("%q, started since: %s", off, l)
		}
	}
}

// Every machine is checked: the first page says that nobody is needed only where nothing is
// left to do either.
func TestReportFirstPageNamesWhatIsLeft(t *testing.T) {
	m := pageFixture(t)
	const nobody, left = "No machine in this report needs a person.", "What is left to do on them is listed below."
	one := onlyThese(m, "app")
	if l := pageLines(t, m, one, nobody, left); l != nobody {
		t.Errorf("nothing is left: %q", l)
	}
	withBitLocker(m, "app")
	l := pageLines(t, m, one, nobody, left, "Left to do on the migrated machines")
	if strings.Contains(l, nobody) || !strings.Contains(l, left) || !strings.Contains(l, "Left to do on") {
		t.Errorf("BitLocker is to be turned on again: %q", l)
	}
}

// A person took the machine back to its source. Nothing failed: the plan for the next night and
// the table of its group say what it is, and what has to be done before its next cutover.
func TestPlanAndGroupOfAMachineThatWentBack(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	at := j.Passes[1].Start.Add(3 * time.Hour)
	j.State, j.FailedStep, j.Check, j.Passes[1].GivenUp = "failed", stepGoBack, nil, true
	j.Back = &WentBack{At: at, VM: "it was powered off", Source: "it was started"}
	m.mu.Unlock()
	l := pageLines(t, m, "format=plan&"+onlyThese(m, "app"))
	if !strings.Contains(l, "Went back to its source after a cutover") || !strings.Contains(l, "has to start from the boot image and copy again") || strings.Contains(l, "Not finished: failed") || strings.Contains(l, "Does not move on by itself") {
		t.Errorf("the plan:\n%s", l)
	}
	if l = pageLines(t, m, "app_group=finance-erp&tz=0", "fin-app01 |"); !strings.Contains(l, "| went back to the source |") || strings.Contains(l, "| failed |") {
		t.Errorf("the group: %s", l)
	}
}

// hcimig did not start these new VMs. The list said "Their new VMs were started … Open each
// console", which cannot be done with a VM that is off.
func TestReportOfNewVMsThatNobodyStarted(t *testing.T) {
	m := pageFixture(t)
	begin := func(id, destination string) {
		m.mu.Lock()
		defer m.mu.Unlock()
		j := m.Jobs[id]
		if destination != "" {
			m.Dests[destination] = &Destination{Name: destination, Driver: "manual"}
			j.Destination, j.Detail = destination, `The new VM "x" switches itself off. Set it to boot from disk 1, then start it.`
			m.checkBegin(j, nil, false)
			return
		}
		j.StartDest = false
		m.checkBegin(j, checkDriver{}, false)
	}
	begin("app", "")
	begin("dc", "by-hand")
	list := pageLines(t, m, onlyThese(m, "app", "dc"))
	for _, s := range []string{"Start the new VM when it is wanted", "hcimig did not start them, as set for these machines.", "Start the new VM, and check that its system is up", "hcimig does not operate their destination."} {
		if !strings.Contains(list, s) {
			t.Errorf("the list lacks %q", s)
		}
	}
	if strings.Contains(list, "Their new VMs were started") {
		t.Error("nobody started them")
	}
	if l := pageLines(t, m, "tz=0&job=app", "Start the new VM", "did not start it"); !strings.Contains(l, "Start the new VM when it is wanted") || !strings.Contains(l, "hcimig did not start it, as set for this machine.") {
		t.Errorf("its page: %s", l)
	}
	if l := pageLines(t, m, "tz=0&job=dc", "boot from disk 1"); l == "" {
		t.Error("the page of a machine at such a destination does not say what to do before the start")
	}
	// The tick is the word on the whole machine, as with any new VM that nothing has confirmed.
	if code, _, body := marksOf(t, m, "", MarksReq{Points: []string{ptOff}, IDs: []string{"app"}}); code != 200 || openOfPage(t, m, "job=app").Checked != 1 {
		t.Errorf("the tick: %d %s", code, body)
	}
}

// In the Excel file a machine that only waits for its turn needs nobody. What the others need
// is counted as the sheet of what is left to do lists it, and a failed one says why.
func TestExcelNamesWhoNeedsAPerson(t *testing.T) {
	_, b := bookOf(t, pageFixture(t), "lang=en&tz=0")
	lines := map[string]int{}
	for _, r := range b["Left to do"] {
		if r["Open or done"] == "Open" {
			lines[r["Machine"]]++
		}
	}
	needs := map[string]string{}
	for _, r := range b["Machines"][1:] {
		want := ""
		if n := lines[r["Machine"]]; n > 0 {
			want = fmt.Sprint(n)
		}
		if needs[r["Machine"]] = r["What needs a person"]; r["Points open"] != want {
			t.Errorf("%s: %q points open, %d lines left to do", r["Machine"], r["Points open"], lines[r["Machine"]])
		}
	}
	for _, name := range []string{"fin-test01", "fin-web01"} {
		if needs[name] != "" {
			t.Errorf("%s waits for its turn, and needs %q", name, needs[name])
		}
	}
	for _, name := range []string{"fin-gw01", "fin-etl01", "fin-file01"} {
		if needs[name] == "" || lines[name] == 0 {
			t.Errorf("%s waits for a person: %q, %d lines", name, needs[name], lines[name])
		}
	}
	if s := needs["fin-file01"]; !strings.HasPrefix(s, "Find why it failed and start it again: the copy failed:") {
		t.Errorf("why it failed: %q", s)
	}
}

// Tier 1 of a group was started and does not come up: the others wait, one of them with a source
// that is left running, to which nothing was said. A person goes on without tier 1: then not
// every tier is up.
func TestReportOfAGroupThatWentOnWithoutAMachine(t *testing.T) {
	f, _, _, _ := startedShop(t)
	l := pageLines(t, f.m, "app_group=shop&tz=0", "app | ", "web | ")
	if !strings.Contains(l, "ready, its source was told to go off") || !strings.Contains(l, "ready, not started") {
		t.Errorf("the sources of app and web: %s", l)
	}
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("go on: %d %v", code, out["_raw"])
	}
	f.until("the group is cut over", func(m *Manager) bool { return !m.AppGroups["shop"].Cut.active() })
	if l = pageLines(t, f.m, "app_group=shop&tz=0", "finished:"); !strings.Contains(l, "finished: every tier started; not waited for, as a person chose: db") {
		t.Errorf("the result: %s", l)
	}
	f.with(func(m *Manager) {
		if j := m.Jobs["app"]; !logHas(j, "is finished: every tier is started; not waited for, as a person chose: db") || logHas(j, "started and up") {
			t.Errorf("app's record: %q", j.Log)
		}
	})
}

// What hcimig did to a source stands in the table for the system team also where the machine is
// not on its new VM: its cutover waits, or a person took it back. It said that nothing was done.
func TestReportListsWhatWasDoneToTheSourceOfAMachineNotCutOver(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	j.State, j.FailedStep, j.Check, j.Passes[1].GivenUp = "failed", stepGoBack, nil, true
	j.Back = &WentBack{At: j.Passes[1].Start.Add(3 * time.Hour), VM: "it was powered off", Source: "it was started"}
	m.store.append(&trace.Event{T: j.Passes[1].Start, RT: j.Passes[1].Start, Seq: 9001, Role: "manager", Job: "app", Pass: 2, Step: "power.source-off", Ph: trace.PhOK, Level: trace.Info, Msg: "the source is off: it was shut down before the final copy, as chosen"})
	m.Jobs["gw"].SrcOffFinal, m.Jobs["gw"].OffBeforeFinal = "off", "off"
	m.mu.Unlock()
	for id, still := range map[string]string{"app": "brought back after the cutover was undone", "gw": "shut down by hcimig; the cutover is not finished"} {
		if l := pageLines(t, m, "job="+id+"&tz=0", "Shut down, as chosen", "Nothing in this machine's record"); !strings.Contains(l, "Shut down, as chosen | "+still) {
			t.Errorf("%s: %q", id, l)
		}
	}
}

// Who planned a cutover is not always known: "ordered by planned" named nobody.
func TestReportOfACutoverWhosePlannerIsNotKnown(t *testing.T) {
	m := pageFixture(t)
	for by, says := range map[string][3]string{
		"planned":           {"ordered by its planned time", "สั่งโดย เวลาที่ตั้งไว้", "its planned time"},
		"somchai (planned)": {"ordered by somchai (planned)", "สั่งโดย somchai (ตามเวลาที่ตั้งไว้)", "somchai (planned)"},
	} {
		m.mu.Lock()
		m.Jobs["app"].CutoverBy = by
		m.mu.Unlock()
		if l := pageLines(t, m, "job=app&tz=0", "ordered by"); strings.Count(l, says[0]) != 2 {
			t.Errorf("%s: %s", by, l)
		}
		if l := pageLines(t, m, "job=app&tz=0&lang=th", "สั่งโดย"); strings.Count(l, says[1]) != 2 {
			t.Errorf("%s: %s", by, l)
		}
		if _, b := bookOf(t, m, "lang=en&job=app"); len(b["Machines"]) != 2 || b["Machines"][1]["Ordered by"] != says[2] {
			t.Errorf("%s: the Excel file has %q", by, b["Machines"])
		}
	}
}

// The platform answered later that it no longer has the new VM: the page said that the machine
// runs there, and further down that it does not.
func TestReportOfACheckedVMThatIsGone(t *testing.T) {
	m := pageFixture(t)
	const runs, gone = "The machine runs on the new platform", "Its new VM is no longer on the platform"
	if l := pageLines(t, m, "job=app&tz=0", runs, gone); !strings.Contains(l, runs) || strings.Contains(l, gone) {
		t.Errorf("there: %s", l)
	}
	m.mu.Lock()
	m.Jobs["app"].Tools = "vm-gone"
	m.mu.Unlock()
	if l := pageLines(t, m, "job=app&tz=0", runs, gone); strings.Contains(l, runs) || !strings.Contains(l, gone) {
		t.Errorf("gone: %s", l)
	}
}

// A source that was only taken off its network never stopped. The course of the cutover said
// "Source started again", for the order and for the answer, and that it was off for the copy.
func TestReportOfASourceConnectedAgain(t *testing.T) {
	for _, back := range []bool{false, true} {
		m := pageFixture(t)
		m.mu.Lock()
		j := m.Jobs["dc"]
		j.SourceAfter, j.ShutdownSrc, j.RoleAck = "disconnect", false, nil
		start, sec := j.Passes[1].Start, 0
		m.mu.Unlock()
		ev := func(role, step, ph, msg string) *trace.Event {
			sec += 20
			at := start.Add(time.Duration(sec) * time.Second)
			return &trace.Event{T: at, RT: at, Seq: uint64(5000 + sec), Role: role, Job: "dc", Pass: 2, Step: step, Ph: ph, Level: trace.Info, Msg: msg}
		}
		again := func(why string) []*trace.Event {
			return []*trace.Event{ev("manager", "power.source-on", trace.PhStart, why+": the source's 1 network card(s) are asked to be connected again by its reader"),
				ev("source", "power.source-on", trace.PhOK, "the source is on the network again: 1 card connected")}
		}
		evs := []*trace.Event{ev("source", "power.source-off", trace.PhOK, "the source is off the network: 1 card disconnected")}
		if !back {
			evs = append(evs, again("the cutover did not happen")...)
		}
		evs = append(evs, ev("manager", "boot.switch-to-disk", trace.PhOK, "VM boots from disk 1"), ev("manager", "power.dest-on", trace.PhOK, "the new VM is started"))
		if back {
			evs = append(evs, again("going back")...)
		}
		m.store.append(evs...)
		l := pageLines(t, m, "job=dc&tz=0", "started again", "connected to its network again", "Connecting the source", "off for the final copy", "was connected again at")
		if strings.Contains(l, "started again") || strings.Contains(l, "off for the final copy") || strings.Contains(l, "Connecting") || strings.Count(l, "Source connected to its network again") != 1 {
			t.Errorf("back %v: %s", back, l)
		}
		if strings.Contains(l, "It was off its network for the final copy, but was connected again at") == back {
			t.Errorf("back %v, what the new VM lacks: %s", back, l)
		}
	}
}

// It was not looked whether the source's address answers: the steps do not say that it was.
func TestReportListsNoLookThatWasNotMade(t *testing.T) {
	looks := func(ph string) int {
		m := pageFixture(t)
		if ph != "" {
			m.mu.Lock()
			at := m.Jobs["app"].Passes[1].Start.Add(time.Minute)
			m.mu.Unlock()
			m.store.append(&trace.Event{T: at, RT: at, Seq: 9001, Role: "manager", Job: "app", Pass: 2, Step: "address.look", Ph: ph, Level: trace.Info, Msg: "said"})
		}
		const looked = "Looked for the source's IP address"
		return strings.Count(pageLines(t, m, "job=app&tz=0", looked), looked)
	}
	if was, not, made := looks(""), looks(trace.PhSkip), looks(trace.PhOK); not != was || made != was+1 {
		t.Errorf("the steps name %d looks, %d with one that was not made, %d with one that was", was, not, made)
	}
}

// A server with two cards of its own, whose new system has not reported: the addresses set for
// its first start stand on their cards, and nobody has said that it has them.
func TestAddressesSetForTwoCardsStandOnTheirCards(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["sql"]
	j.VMAddrs = nil
	j.Passes[len(j.Passes)-1].Network = "scheduled (Ethernet0: 192.0.2.21/25 gw 192.0.2.1; Ethernet1: 192.0.2.149/25)"
	j.Check = &AfterCheck{State: checkPending, Since: time.Now(), At: time.Now(), Why: "nothing has said yet that its system is up"}
	m.mu.Unlock()
	_, b := bookOf(t, m, "lang=en&tz=0&job=sql")
	if n := len(b["Network cards"]); n != 3 {
		t.Fatalf("%d rows: %v", n, b["Network cards"])
	}
	for i, ip := range []string{"192.0.2.21", "192.0.2.149"} {
		if r := b["Network cards"][i+1]; r["New IP address"] != ip || r["IP address"] != "Set for the first start, not confirmed" {
			t.Errorf("card %d: %v", i+1, r)
		}
	}
	if s := b["Machines"][1]["New IP address"]; s != "192.0.2.21 (not confirmed)\n192.0.2.149 (not confirmed)" {
		t.Errorf("the machine: %q", s)
	}
	if r := csvOfReport(t, m, "job=sql")[0]; r["new_ips_from"] != "adaptation" {
		t.Errorf("the report's CSV: %v", r)
	}
	for _, r := range csvOfReport(t, m, "rows=cards&job=sql") {
		if r["new_ips_from"] != "adaptation" || r["card"] == "other" {
			t.Errorf("the CSV of the cards: %v", r)
		}
	}

	src := []HandoffCard{{Name: "Network adapter 1", Addrs: []string{"192.0.2.21/25"}}, {Name: "Network adapter 2", Addrs: []string{"192.0.2.149/25"}}}
	cards := make([]HandoffCard, 2)
	other := setOnCards("LAN: 192.0.2.149/25; Backup: 192.0.2.201/25; Office: DHCP dns 192.0.2.53", src, cards)
	if strings.Join(other, " ") != "192.0.2.201" || cards[0].Addrs != nil || strings.Join(cards[1].Addrs, " ") != "192.0.2.149" || cards[1].AddrsFrom != "adaptation" {
		t.Errorf("by the address: %v, the rest %v", cards, other)
	}
}
