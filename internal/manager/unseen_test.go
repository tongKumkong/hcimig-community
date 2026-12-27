package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/addrlook"
)

// rowText is the text of a row of j's check ("" without it).
func rowText(j *Job, key string) string {
	if r := j.Check.row(key); r != nil {
		return r.Text
	}
	return ""
}

// A new VM on another network than its source, which has the source's address there, is
// not "checked" because the platform's guest tools answer: they need no network. A shop's
// server was moved into the head office, reached nobody, and was called checked, while the
// old one went on working (found by reading, 2026-12-25).
func TestANewVMNobodyHasSeen(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	lock := func(f func()) { m.mu.Lock(); defer m.mu.Unlock(); f() }
	const clear = "clear 192.0.2.10=-"
	const reports = "[finalize] RESULT tools=scheduled (the first start installs them)\n" // and it reports to the manager
	coded := func(j *Job, _ *Node) { j.ToolsKey = &ToolsKey{} }

	far, _, _ := c.jobLog("far", "agent", addrLog(clear)+reports, func(j *Job, _ *Node) { j.Wave, j.ToolsKey = "shops", &ToolsKey{} })
	lock(func() {
		m.Waves = map[string]*Wave{"shops": {Name: "shops"}}
		at := time.Now().Add(time.Hour)
		m.Jobs["next"] = &Job{ID: "next", Name: "next", Wave: "shops", State: "synced", CutoverPlan: &at}
		if far.State != "done" || far.NetApart != "look" || far.after() != "keep" {
			t.Fatalf("the case: %s, %q, %s", far.State, far.NetApart, far.after())
		}
		m.checkUp(far, "the platform reports its guest tools")
		up := far.Check.row(rowUp).At
		if far.Check.State != checkPending || far.Check.Why != unseenWait || far.Check.Closed {
			t.Fatalf("its tools answer, nobody has seen it: %+v", far.Check)
		}
		m.checkTick()
		m.unseenTick(far, up.Add(unseenAfter-time.Second))
		if far.Check.State != checkPending || !m.checkOpen["far"] {
			t.Fatalf("too early: %+v", far.Check)
		}
		m.unseenTick(far, up.Add(unseenAfter))
		rowIs(t, far, rowAnswers, rowLook, "It has the source's IP address 192.0.2.10, and its card is on another network than the source: before the start nobody answered for that address there, although the source was on. Connect the card to the right network")
		if far.Check.State != checkLook || far.State != "done" || m.Waves["shops"].Hold == nil || logCount(far, "but hcimig has not seen it on the network") == 0 {
			t.Fatalf("nobody has seen it: %+v, hold %+v", far.Check, m.Waves["shops"].Hold)
		}
		m.checkTick()
		if m.checkOpen["far"] {
			t.Error("said, and still visited")
		}
		// The card was connected to the right network: its report comes by itself.
		m.toolsReportIn(far, &toolsReportIn{Event: "start"}, time.Now())
		rowIs(t, far, rowAnswers, rowUnknown, notLookedAt+"the source was left on the network with the IP address 192.0.2.10")
		if far.Check.State != checkOK || far.Check.HeardAt == nil || m.Waves["shops"].Hold != nil {
			t.Fatalf("it reported: %+v, hold %+v", far.Check, m.Waves["shops"].Hold)
		}
	})

	// It reports before its tools are asked: there is nothing to wait for, and the tools do not begin it again.
	soon, _, _ := c.jobLog("soon", "agent", addrLog(clear)+reports, coded)
	lock(func() {
		m.firstStartUp(soon, &toolsReportIn{Event: "up"}, time.Now())
		m.checkUp(soon, "the platform reports its guest tools")
		if soon.Check.State != checkOK || soon.Check.Waits != "" {
			t.Errorf("it reported by itself: %+v", soon.Check)
		}
	})

	// Nothing in the system reports (one that was left as it is): it is not waited for.
	mute, _, _ := c.job("mute", "agent", clear, coded)
	lock(func() {
		if mute.ToolsKey != nil {
			t.Fatal("a code is kept for a system that reports nothing")
		}
		m.checkUp(mute, "the platform reports its guest tools")
		m.unseenTick(mute, time.Now())
		rowIs(t, mute, rowAnswers, rowLook, unseenText)
	})

	// A source read through its platform that named no address: the one in the copied system's settings.
	noAddr := func(j *Job, src *Node) { src.Machine.NICs[0].Addrs = nil }
	quiet, _, _ := c.jobLog("quiet", "vmware", addrLog(clear)+"[finalize] "+addrlook.ResultAddrs+"192.0.2.10\n", noAddr)
	lock(func() {
		m.checkUp(quiet, "the platform reports its guest tools")
		if quiet.Check.State != checkPending || quiet.Check.Why != unseenWait || m.elsewhere(quiet) != "192.0.2.10" {
			t.Errorf("a source that named no address: %+v, %q", quiet.Check, m.elsewhere(quiet))
		}
	})

	// Where nothing says that it is elsewhere, or that it has that address, the tools' word is enough.
	for name, tc := range map[string]struct {
		log string
		set func(*Job, *Node)
	}{
		"no look was made":                   {addrLog(""), nil},
		"the network could not be looked at": {addrLog("unclear 192.0.2.10=?"), nil},
		"its address is from DHCP":           {addrLog(clear) + "[finalize] RESULT dhcp-addrs=192.0.2.10=card\n", nil},
		"no address known":                   {addrLog(clear), noAddr},
		"the source was off for the look":    {addrLog(clear), func(j *Job, _ *Node) { j.SrcOffFirst = true }},
	} {
		j, _, _ := c.jobLog(strings.ReplaceAll(name, " ", "-"), "agent", tc.log, tc.set)
		lock(func() {
			if j.State != "done" {
				t.Fatalf("%s: %s (%s)", name, j.State, j.Detail)
			}
			if m.checkUp(j, "the platform reports its guest tools"); j.Check.State != checkOK || j.Check.Waits != "" {
				t.Errorf("%s: %+v (%q)", name, j.Check, m.elsewhere(j))
			}
		})
	}
}

// The same with the source off after the final copy: the manager has no way to the source's
// network, so an address that does not answer says nothing, and the tools' word was enough.
func TestANewVMNobodyHasSeenWithItsSourceOff(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	mk := func(id string, before *AnswerLook) *Job {
		r.source("src-"+id, "192.0.2.40", true, "Windows Server 2019")
		j := r.cut(t, id, "", func(j *Job) { j.SourceAfter = "shutdown"; j.AnswerBefore = before; j.NetApart = "look" })
		j.NetApart = "look"
		m.answerRowBegin(j, time.Now())
		j.ToolsKey = &ToolsKey{}
		m.checkUp(j, "the platform reports its guest tools")
		return j
	}
	none := func(j *Job, n int) {
		j.Check.Looks = n
		m.answerSaid(j, AnswerLook{Addr: "192.0.2.40", How: "none", At: time.Now()}, n)
	}
	last := len(answerAt)
	before := func(how string, port int) *AnswerLook {
		return &AnswerLook{Addr: "192.0.2.40", Port: port, How: how, At: time.Now().Add(-10 * time.Minute)}
	}

	j := mk("mute", before("none", 0))
	if j.Check.State != checkPending || j.Check.Why != unseenWait {
		t.Fatalf("up, looked for: %+v", j.Check)
	}
	for n := 1; n < last; n++ {
		none(j, n)
		m.unseenTick(j, time.Now().Add(time.Hour))
		if j.Check.State != checkPending {
			t.Fatalf("look %d of %d: %+v", n, last, j.Check)
		}
	}
	none(j, last)
	m.unseenTick(j, time.Now().Add(time.Hour))
	rowIs(t, j, rowAnswers, rowLook, unseenText)
	// It answers after all, while it was still looked for.
	j = mk("late", before("none", 0))
	m.answerSaid(j, AnswerLook{Addr: "192.0.2.40", Port: 3389, How: "accepted", At: time.Now(), Open: []AnswerPort{{Port: 3389}}}, 4)
	if j.Check.State != checkOK || j.Check.Waits != "" {
		t.Fatalf("it answers: %+v", j.Check)
	}
	// It answered before: its silence is a finding by itself, and keeps its own words.
	j = mk("knew", before("accepted", 3389))
	none(j, last)
	m.unseenTick(j, time.Now().Add(time.Hour))
	rowIs(t, j, rowAnswers, rowLook, "does not answer at 192.0.2.40, as the source did before the cutover")
}

// "I looked, and it is in order": a person's word ends "needs a look" and "not checked yet",
// with who, when and a note. What is found later counts again.
func TestMarkAsChecked(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	mark := func(j *Job, note, who string) error {
		err := m.Action(j.ID, "mark-checked", note)
		if err == nil {
			m.noteCutoverBy(j.ID, "mark-checked", note, who)
		}
		return err
	}
	const notSet = "[finalize] RESULT network=not-restored (no card found)"
	var j, plain, ok, open *Job
	m.locked(func() {
		m.Waves = map[string]*Wave{"w": {Name: "w"}}
		at := time.Now().Add(time.Hour)
		m.Jobs["next"] = &Job{ID: "next", Name: "next", Wave: "w", State: "synced", CutoverPlan: &at}
		j = r.cut(t, "typed", notSet, func(j *Job) {
			j.Wave, j.OffBeforeFinal = "w", "off"
			j.Passes[0].Start = time.Now().Add(-7 * time.Minute)
		})
		plain = r.cut(t, "plain", "", nil)
		ok = r.cut(t, "ok", "", nil)
		m.checkUp(ok, "its tools answer")
		open = &Job{ID: "open", Name: "open", State: "synced"}
		m.Jobs["open"] = open
		if j.Check.State != checkLook || m.Waves["w"].Hold == nil || plain.Check.State != checkPending || ok.Check.State != checkOK {
			t.Fatalf("the cases: %+v %+v %+v", j.Check, plain.Check, ok.Check)
		}
	})

	for _, c := range []struct {
		j          *Job
		note, want string
	}{
		{open, "", "only a machine that is cut over can be marked as checked; this one is "},
		{ok, "", "this machine is checked: there is nothing to mark"},
		{j, strings.Repeat("ก", checkNoteMax+1), "the note has 501 characters: at most 500"},
	} {
		if err := mark(c.j, c.note, "ann"); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", c.j.ID, err, c.want)
		}
	}

	if err := mark(j, " typed the settings \n on the console ", "ann"); err != nil {
		t.Fatal(err)
	}
	m.locked(func() {
		p := j.Check.Person
		if j.Check.State != checkOK || j.Check.Why != "" || p == nil || p.By != "ann" || p.Note != "typed the settings on the console" || p.Was != checkLook || !strings.Contains(p.Why, "were not given back") || strings.Join(p.Rows, " ") != rowCards {
			t.Fatalf("a person's word: %+v, %+v", j.Check, p)
		}
		rowIs(t, j, rowCards, rowLook, "were not given back") // what was found stays in the record
		if m.Waves["w"].Hold != nil {
			t.Error("its wave is still held")
		}
		if j.Passes[0].Away != 0 || len(m.upTook[j.Destination]) != 1 {
			t.Errorf("a person's word is no measure of time: away %v, %v", j.Passes[0].Away, m.upTook)
		}
		if logCount(j, "ann looked at the new VM and says that it is in order: typed the settings on the console. Until then: its fixed IP settings were not given back") != 1 || logCount(j, "a person looked at it and says that it is in order") != 1 {
			t.Errorf("the record:\n%s", strings.Join(j.Log, "\n"))
		}
		// The same finding again is known. Another one is not.
		m.checkRow(j, rowCards, rowLook, "still not all of its cards have their settings")
		if j.Check.State != checkOK {
			t.Errorf("what was known then: %+v", j.Check)
		}
		m.checkRow(j, rowDisks, rowLook, "one of its disks is offline")
		if j.Check.State != checkLook || !strings.Contains(j.Check.Why, "offline") || m.Waves["w"].Hold == nil {
			t.Errorf("found later: %+v", j.Check)
		}
	})
	if err := mark(j, "", "bob"); err != nil {
		t.Fatal(err)
	}
	if err := mark(j, "", "bob"); err == nil || err.Error() != "this machine is marked as checked already" {
		t.Errorf("twice: %v", err)
	}
	m.locked(func() {
		if p := j.Check.Person; j.Check.State != checkOK || p.By != "bob" || strings.Join(p.Rows, " ") != rowCards+" "+rowDisks {
			t.Errorf("the second word covers both: %+v", p)
		}
		// A new start of the new VM is looked at anew.
		j.Check.row(rowStarted).State = rowUnknown
		m.checkStarted(j, "started again at")
		if j.Check.Person != nil || j.Check.State == checkOK {
			t.Errorf("started again: %+v", j.Check)
		}
	})

	// One that nothing has confirmed: the word is enough, whoever asks no longer waits.
	if err := mark(plain, "", ""); err != nil {
		t.Fatal(err)
	}
	m.locked(func() {
		if plain.Check.State != checkOK || !plain.Check.Closed || m.checkOpen["plain"] || plain.Check.Person.Was != checkPending {
			t.Errorf("not checked before: %+v", plain.Check)
		}
	})
}

// The report respects the word: what it found itself was known then, what it finds after
// that counts.
func TestReportAfterAPersonsWord(t *testing.T) {
	m := pageFixture(t)
	sql := func(f func(j *Job)) { m.mu.Lock(); defer m.mu.Unlock(); f(m.Jobs["sql"]) }
	if h := reportPageOf(t, m, "job=sql&tz=420"); !strings.Contains(h, "One thing needs a look") && !strings.Contains(h, "things need a look") {
		t.Fatal("the case: nothing needs a look")
	}
	sql(func(j *Job) {
		j.Passes[1].Finalize += "[finalize] WARN: SELinux: the files are labelled at the first start\n" // only the report makes a finding of it
		if err := m.checkedByPerson(j, "card 2 is for backups, not used yet"); err != nil {
			t.Fatal(err)
		}
		m.checkedByPersonBy(j, "somchai")
	})
	m.verdictNow("sql")
	sql(func(j *Job) {
		if p := j.Check.Person; j.Check.State != checkOK || !p.ReportRead || contains(p.Rows, rowReport) {
			t.Fatalf("after the report was read: %+v, %+v", j.Check, p)
		}
	})
	for lang, want := range map[string][]string{
		"en": {"The machine runs on the new platform. A person looked at it and says that it is in order.", "A person looked at the new VM", "somchai, 2026-", "card 2 is for backups, not used yet", ">Looked at<", "Looked at: a person says that it is in order", `class="verdict ok"`},
		"th": {"มีคนดูเครื่องนี้แล้วและยืนยันว่าเรียบร้อย", "มีคนดู VM ใหม่แล้ว", "somchai", "card 2 is for backups, not used yet", ">มีคนดูแล้ว<"},
	} {
		h := reportPageOf(t, m, "job=sql&tz=420&lang="+lang)
		for _, s := range want {
			if !strings.Contains(h, s) {
				t.Errorf("%s: the page lacks %q", lang, s)
			}
		}
		if strings.Contains(h, `class="check bad"`) {
			t.Errorf("%s: a statement still asks for a look", lang)
		}
	}
	for _, r := range csvOfReport(t, m, "") {
		by, at, note := r["checked_by"], r["checked_at"], r["checked_note"]
		if r["machine"] == "fin-sql01" && (r["result"] != "checked" || by != "somchai" || at == "" || note != "card 2 is for backups, not used yet") || r["machine"] == "fin-app01" && by+at+note != "" {
			t.Errorf("CSV: %s %q %q %q %q", r["machine"], r["result"], by, at, note)
		}
	}
	// The report finds something new: the machine needs a look again.
	sql(func(j *Job) {
		j.IDEHidden = 1
	})
	m.verdictNow("sql")
	sql(func(j *Job) {
		if j.Check.State != checkLook || j.Check.row(rowReport) == nil || j.Check.row(rowReport).State != rowLook {
			t.Errorf("found after the word: %+v", j.Check)
		}
	})
}
