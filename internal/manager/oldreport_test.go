package manager

import (
	"html"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// reads looks into the report of one machine, for what it has to say and, behind a "!",
// for what it must not.
func (r *oldVMRig) reads(id, lang string, want ...string) string {
	r.t.Helper()
	page := html.UnescapeString(reportPageOf(r.t, r.m, "job="+id+"&tz=0&lang="+lang))
	for _, s := range want {
		if no := strings.TrimPrefix(s, "!"); no != s {
			if strings.Contains(page, no) {
				r.t.Errorf("%s (%s): the report still says %q", id, lang, no)
			}
		} else if !strings.Contains(page, s) {
			r.t.Errorf("%s (%s): the report does not say %q", id, lang, s)
		}
	}
	if strings.Contains(page, "%!") {
		r.t.Errorf("%s (%s): a word of the report lacks a value", id, lang)
	}
	return page
}

// now: how the report's lists say that the source of id stands.
func (r *oldVMRig) now(id, lang, want string) {
	r.t.Helper()
	r.m.mu.Lock()
	ms := r.m.reportData(id)
	r.m.mu.Unlock()
	if got := (reportCtx{w: reportWords[lang], z: time.UTC}).sourceNow(ms[0]); !strings.Contains(got, want) {
		r.t.Errorf("%s: the source now: %q, want %q", id, got, want)
	}
}

func (r *oldVMRig) open(id, point string) *openPoint {
	r.t.Helper()
	return openOfPage(r.t, r.m, "job="+id+"&lang=en").point(point)
}

// The report was made once at the cutover and said "switched off at the cutover" for
// good. A machine that came back stands in it as what it is: the one thing to do.
func TestReportOfAnOldMachineThatCameBack(t *testing.T) {
	r := newOldVMRig(t)
	j, _ := r.done("web01", "off", 3*time.Hour)
	r.reads("web01", "en", "switched off at the cutover, not deleted", "!runs again")
	r.look(map[string]string{"web01": "poweredOn"})
	r.reads("web01", "en", "The old machine runs again: shut it down, or go back to it", "The source runs again: seen on", "hcimig did not start it",
		"!nothing was written on it after what the new VM holds", "!switched off at the cutover, not deleted", "!Check that it is off", "!Yes, it is off")
	r.now("web01", "en", "runs again: shut it down, or go back to it")
	r.reads("web01", "th", "เครื่องเดิมกลับมาทำงานอีก: ให้ปิด หรือย้อนกลับไปใช้เครื่องนั้น", "ต้นทางกลับมาทำงานอีก: พบเมื่อ", "กลับมาทำงานอีก: ให้ปิด หรือย้อนกลับไปใช้")
	p := r.open("web01", "look.source.on-again")
	if p.Open != 1 {
		t.Fatalf("the open point: %+v", p)
	}
	if x := r.open("web01", "look.source"); x.ID != "" {
		t.Fatalf("a second point about the same: %+v", x)
	}
	// A person ticks it off, for example because they want it so.
	if code, res, body := marksOf(t, r.m, "job=web01", MarksReq{Points: []string{"look.source.on-again"}, IDs: []string{"web01"}, Note: "used for the archive"}); code != 200 || res.Points != 1 {
		t.Fatalf("%d %s", code, body)
	}
	if p := r.open("web01", "look.source.on-again"); p.Open != 0 || p.Done != 1 {
		t.Fatalf("ticked: %+v", p)
	}
	r.row(j, rowLook, "is on again")
	// It is shut down: nothing is left to do, and the record keeps that it ran.
	r.look(map[string]string{"web01": "poweredOff"})
	r.reads("web01", "en", "After the cutover the source ran again for a time: seen on", "off since")
	r.now("web01", "en", "off since ")
	if o := openOfPage(t, r.m, "job=web01"); o.point("look.source.on-again").ID != "" {
		t.Fatalf("still a point: %+v", o.Points)
	}
	// It comes back a second time: the tick of the first time does not cover it.
	r.m.mu.Lock()
	early := time.Now().Add(-time.Hour)
	j.SrcUnsure.Off = &early
	r.m.mu.Unlock()
	r.look(map[string]string{"web01": "poweredOn"})
	if p := r.open("web01", "look.source.on-again"); p.Open != 1 {
		t.Fatalf("the second time: %+v", p)
	}
}

// What was missing on the new VM before stays said.
func TestReportKeepsWhatIsMissingBesideTheOldMachineThatCameBack(t *testing.T) {
	r := newOldVMRig(t)
	j, _ := r.done("web01", "off", 3*time.Hour)
	r.m.mu.Lock()
	since := time.Now().Add(-4 * time.Hour)
	j.SrcStarted = &SrcStarted{Seen: since, Since: &since}
	r.m.mu.Unlock()
	r.reads("web01", "en", "it ran again before the new VM was started")
	r.m.mu.Lock()
	r.m.oldOnAgain(j, time.Now(), "the source is on again: its platform showed it running")
	r.m.mu.Unlock()
	r.reads("web01", "en", "The source runs again: seen on", "it ran again before the new VM was started")
}

// A source that was left running and is shut down later is no longer "left running".
func TestReportOfAnOldMachineThatWasShutDownLater(t *testing.T) {
	r := newOffRig(t, 3)
	m := r.m
	j, src := r.at(0)
	r.now(j.ID, "en", "left running, on the network")
	r.now(j.ID, "th", "ปล่อยให้ทำงานต่อบนเครือข่าย") // what was done, not "still runs": nothing looks at it any more
	r.reads(j.ID, "en", "\"Shut the source down\" on the machine's page does it", "!Shut down after the cutover")
	sum := func(want string) {
		t.Helper()
		if s := html.UnescapeString(reportPageOf(t, m, "tz=0&lang=en")); !strings.Contains(s, want) {
			t.Errorf("the summary does not say %q", want)
		}
	}
	sum("0 off the network · 3 left running")
	m.mu.Lock()
	src.Rest, src.LastSeen, src.startedAt = nil, time.Now(), time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if err := r.order(0); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.oldOffBy(j, "somchai")
	m.mu.Unlock()
	r.tick()
	r.reads(j.ID, "en", "The source is being shut down, as a person ordered")
	r.now(j.ID, "en", "is being shut down")
	sum("0 off the network · 3 left running")
	r.now(j.ID, "th", "กำลังปิดเครื่อง")
	r.says(0, "", nil)
	r.reads(j.ID, "en", "After the cutover somchai had it shut down: it is off since", "Shut down after the cutover, as a person ordered (", ", somchai)", "Yes, it is off",
		"The source is off. Delete the source when", "!may start by itself")
	r.now(j.ID, "en", "shut down after the cutover (")
	r.now(j.ID, "en", ", somchai), not deleted")
	r.reads(j.ID, "th", "หลัง Cutover somchai สั่งปิดต้นทาง: ปิดตั้งแต่", "ปิดเครื่องหลัง Cutover ตามที่มีคนสั่ง (")
	sum("0 off the network · 2 left running")

	// One that would not: a thing to do, with the reason.
	k, ksrc := r.at(1)
	m.mu.Lock()
	ksrc.Rest, ksrc.LastSeen, ksrc.startedAt = nil, time.Now(), time.Now().Add(-time.Hour)
	m.mu.Unlock()
	if err := r.order(1); err != nil {
		t.Fatal(err)
	}
	r.tick()
	r.says(1, "its guest tools do not answer", nil)
	r.reads(k.ID, "en", "Shut the old machine down", "and that did not work", "The source could not be shut down: its guest tools do not answer",
		"The source was left running, as chosen. Whatever is written to it")
	r.now(k.ID, "en", "still runs: it could not be shut down")
	if p := r.open(k.ID, "look.source.not-shut-down"); p.Open != 1 {
		t.Fatalf("no point for it: %+v", openOfPage(t, m, "job="+k.ID).Points)
	}

	// One that went off without an order from here.
	l, _ := r.at(2)
	m.mu.Lock()
	at := time.Now().Add(-time.Hour)
	m.oldSeenOff(l, at.Add(-20*time.Minute))
	m.oldSeenOff(l, at)
	m.mu.Unlock()
	r.reads(l.ID, "en", "It is off since", "hcimig did not shut it down", "!Shut down after the cutover")
	r.now(l.ID, "en", "off since ")
	sum("0 off the network · 1 left running")
}

// A physical machine that was shut down starts again when the electricity comes back.
// That is advice, said once: nobody ticks it off.
func TestReportNamesPhysicalMachinesThatAreOff(t *testing.T) {
	r := newOldVMRig(t)
	for _, id := range []string{"till01", "till02", "vm01"} {
		_, src := r.done(id, "off", 3*time.Hour)
		r.m.mu.Lock()
		src.Machine.Hardware = &inventory.Hardware{Physical: id != "vm01"}
		r.m.mu.Unlock()
	}
	r.reads("till01", "en", "The source is a physical machine and may start by itself when the electricity comes back. Pull its network cable")
	r.reads("vm01", "en", "!may start by itself")
	all := html.UnescapeString(reportPageOf(t, r.m, "tz=0&lang=en"))
	if n := strings.Count(all, "Physical machines that are off now: 2."); n != 1 {
		t.Errorf("said %d times, want once", n)
	}
	if n := strings.Count(all, "Power on at node startup"); n != 1 {
		t.Errorf("the start with the node: said %d times, want once", n)
	}
	for _, p := range openOfPage(t, r.m, "").Points {
		if strings.HasPrefix(p.ID, "source") {
			t.Errorf("advice became work: %+v", p)
		}
	}
}

// The host starts the old VM by itself, also when it was off, and hcimig could not
// change that: somebody has to, once.
func TestReportNamesAnOldMachineThatStartsWithItsHost(t *testing.T) {
	r := newOldVMRig(t)
	m := r.m
	j, _ := r.done("web01", "off", 3*time.Hour)
	word := func(step string, f trace.F) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.startsWithHost(j, &trace.Event{Step: step, Role: "source", Level: "warn", F: f})
	}
	word("power.source-on", trace.F{"starts_with_host": "esx-07"})
	word("power.source-off", trace.F{"host": "esx-07"})
	if p := r.open("web01", "old.starts"); p.ID != "" {
		t.Fatalf("%+v", p)
	}
	word("power.source-off", trace.F{"starts_with_host": "esx-07"})
	p := r.open("web01", "old.starts")
	if p.Open != 1 || p.Text != "Switch off that the old VM starts with its host" {
		t.Fatalf("%+v", p)
	}
	r.reads("web01", "en", "The source starts with its host esx-07, also when it was shut down")
	r.reads("web01", "th", "ต้นทางเปิดเองพร้อม host esx-07")
	// A cutover that is ordered again finds the source off already, and the reader says
	// nothing more about it.
	m.mu.Lock()
	j.SrcOffFirst = true
	m.cutoverBegins(j)
	if j.Old == nil || j.Old.StartsWith != "esx-07" {
		t.Errorf("forgotten at the next try: %+v", j.Old)
	}
	j.SrcOffFirst = false
	m.cutoverBegins(j)
	if j.Old != nil {
		t.Errorf("kept, although it ran in between: %+v", j.Old)
	}
	j.CutSrc = "off"
	m.mu.Unlock()
	word("power.source-off", trace.F{"starts_with_host": "esx-07"})
	word("power.source-off", trace.F{"automatic_start": "nothing"}) // a later order could change it
	if p := r.open("web01", "old.starts"); p.ID != "" {
		t.Fatalf("it does not start with its host any more: %+v", p)
	}
	word("power.source-off", trace.F{"starts_with_host": "esx-07"})
	m.mu.Lock()
	j.Origin.Gone = true
	m.mu.Unlock()
	if p := r.open("web01", "old.starts"); p.ID != "" {
		t.Fatalf("that VM was deleted: %+v", p)
	}
}
