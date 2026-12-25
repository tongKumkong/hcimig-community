package manager

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// momentRig: a running Linux machine read by its own agent, no pause chosen.
func momentRig(t *testing.T) (m *Manager, j *Job, src *Node, copyWith func(final bool, r *Report)) {
	m, j, src = pauseRig(t, "keep")
	m.mu.Lock()
	j.Freeze, j.Params = false, nil
	m.mu.Unlock()
	return m, j, src, func(final bool, r *Report) {
		t.Helper()
		m.mu.Lock()
		j.State = "synced"
		if err := m.startPass(j, final); err != nil {
			m.mu.Unlock()
			t.Fatal(err)
		}
		r.Job, r.Pass, r.Done = j.ID, j.PassNo, true
		m.mu.Unlock()
		if err := m.report(src.ID, src.Secret, r); err != nil {
			t.Fatal(err)
		}
	}
}

func lastOrder(n *Node) Command {
	for i := len(n.queue) - 1; i >= 0; i-- {
		if n.queue[i].Cmd == "sync" {
			return n.queue[i]
		}
	}
	return Command{}
}

// A running Linux machine whose writes the kernel does not record: known from
// its copies, so its cutover is refused before it starts, not after a final
// copy of the whole disks. The pause, or a person's word, lets it go on.
func TestMachineWithoutARecordOfItsWrites(t *testing.T) {
	m, j, src, copyWith := momentRig(t)
	unrec := func(l ...string) *Report { return &Report{Moment: &SourceMoment{Unrecorded: l}} }
	hold := func() string { m.mu.Lock(); defer m.mu.Unlock(); return m.cutoverHold(j) }
	copyWith(false, unrec())
	if j.OneMoment != nil || hold() != "" {
		t.Fatalf("every write is recorded: %+v", j.OneMoment)
	}
	copyWith(false, &Report{}) // an agent that says nothing of it
	if j.OneMoment != nil || hold() != "" {
		t.Fatalf("an older agent: %+v", j.OneMoment)
	}
	copyWith(false, unrec("sda (tracefs is not there)"))
	if why := hold(); !strings.Contains(why, "sda (tracefs is not there)") || !strings.Contains(why, "writes paused for the final copy") || !strings.Contains(why, "accept-live yes") {
		t.Fatalf("hold: %q", why)
	}
	if err := m.Action(j.ID, "cutover", ""); err == nil || !strings.Contains(err.Error(), "are not recorded") {
		t.Fatalf("cutover not refused: %v", err)
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil {
		t.Fatal("a planned cutover is not refused")
	}
	m.mu.Lock()
	if v := m.cutoverCheckOf(j).MomentHold; v == nil || !v.Holds || v.Tried || v.Accepted {
		t.Fatalf("cutover-check: %+v", v)
	}
	// With its writes paused there is nothing to ask.
	j.Freeze = true
	if v := m.cutoverCheckOf(j).MomentHold; v != nil || m.cutoverHold(j) != "" {
		t.Fatalf("with the pause: %+v, %q", v, m.cutoverHold(j))
	}
	j.Freeze = false
	m.mu.Unlock()

	if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy(j.ID, "accept-live", "yes", "alice")
	if hold() != "" || j.OneMoment.AcceptedBy != "alice" {
		t.Fatalf("accepted: %+v", j.OneMoment)
	}
	copyWith(false, unrec("sda (tracefs is not there)"))
	if hold() != "" {
		t.Fatal("the word for the same disks does not stand")
	}
	copyWith(true, &Report{Error: "x"})
	if c := lastOrder(src); !c.Final || c.Moment != MomentAny {
		t.Fatalf("the order: %+v", c)
	}
	if err := m.Action(j.ID, "accept-live", "no"); err != nil || hold() == "" {
		t.Fatalf("taken back: %v", err)
	}
	copyWith(false, unrec())
	if j.OneMoment != nil || !loggedIn(j, "can be of one point in time") {
		t.Fatalf("recorded again: %+v", j.OneMoment)
	}
	if err := m.Action(j.ID, "accept-live", "yes"); err == nil {
		t.Fatal("nothing to confirm")
	}
}

// Where the writes are not recorded they are paused for as long as the final
// copy reads whole disks, and the agent ends every pause after its limit. A
// pause that no copy of this machine would have fitted into is not begun: its
// programs would stand still for an hour and the copy be thrown away.
func TestPauseThatEndsBeforeTheFinalCopy(t *testing.T) {
	m, j, src, copyWith := momentRig(t)
	const sda = "sda (tracefs is not there)"
	hold := func() string { m.mu.Lock(); defer m.mu.Unlock(); return m.cutoverHold(j) }
	view := func() *momentHoldView { m.mu.Lock(); defer m.mu.Unlock(); return m.cutoverCheckOf(j).MomentHold }
	pause := func(on bool) { m.mu.Lock(); j.Freeze = on; m.mu.Unlock() }
	took := func(d time.Duration, max int) {
		t.Helper()
		copyWith(false, &Report{Result: &transfer.SendResult{}, Moment: &SourceMoment{Unrecorded: []string{sda}, PauseMax: max}})
		m.mu.Lock()
		j.Passes[len(j.Passes)-1].Seconds = d.Seconds()
		m.mu.Unlock()
	}
	word := func(arg string, ok bool) {
		t.Helper()
		if err := m.Action(j.ID, "accept-live", arg); (err == nil) != ok {
			t.Fatalf("accept-live %s: %v", arg, err)
		}
		m.noteCutoverBy(j.ID, "accept-live", arg, "alice")
	}
	m.mu.Lock()
	j.Passes = nil
	m.mu.Unlock()
	pause(true)
	took(5*time.Hour, 60)
	if why := hold(); why != "" || view() != nil {
		t.Fatalf("the first copy, which sends everything, does not say how long the final one takes: %q", why)
	}
	word("pause", false) // nothing to confirm yet
	took(3*time.Hour, 60)
	for _, w := range []string{"3 h", "after 60 minutes", "--freeze-max 270", "accept-live pause"} {
		if why := hold(); !strings.Contains(why, w) {
			t.Fatalf("%q is not said: %q", w, why)
		}
	}
	if err := m.Action(j.ID, "cutover", ""); err == nil || lastOrder(src).Final {
		t.Fatalf("cutover not refused: %v", err)
	}
	if err := m.Action(j.ID, "cutover-at", time.Now().Add(time.Hour).UTC().Format(time.RFC3339)); err == nil {
		t.Fatal("a planned cutover is not refused")
	}
	if v := view(); v == nil || !v.Holds || v.PauseNeeds != 3*3600 || v.PauseMax != 60 || v.PauseAccepted {
		t.Fatalf("cutover-check: %+v", v)
	}
	// Without the pause it is the other question, and the dialog knows
	// beforehand what choosing the pause would come to.
	pause(false)
	if v := view(); !strings.Contains(hold(), "are not recorded: "+sda) || v == nil || !v.Holds || v.PauseNeeds != 3*3600 {
		t.Fatalf("without the pause: %q, %+v", hold(), v)
	}
	// Neither word stands for the other.
	word("yes", true)
	if hold() != "" {
		t.Fatal("the word to go on without a pause does not stand")
	}
	pause(true)
	if hold() == "" {
		t.Fatal("the word to go on without a pause began a pause that is too short")
	}
	word("no", true)
	word("pause", true)
	if v := view(); hold() != "" || v == nil || v.Holds || !v.PauseAccepted || j.OneMoment.PauseBy != "alice" {
		t.Fatalf("tried all the same: %q, %+v, %+v", hold(), v, j.OneMoment)
	}
	pause(false)
	if hold() == "" {
		t.Fatal("the word for a pause lets a copy of different moments through")
	}
	pause(true)
	took(4*time.Hour, 60)
	if hold() != "" {
		t.Fatal("the word does not stand after another copy")
	}
	// It served for one final copy, whose order is still for one moment.
	copyWith(true, &Report{Error: "the source's file systems were released by the freeze time limit (60 min) before the copy had read everything"})
	if c := lastOrder(src); !c.Final || !c.Freeze || c.Moment != MomentOne {
		t.Fatalf("the order: %+v", c)
	}
	if hold() == "" || j.RetryAt != nil {
		t.Fatalf("after the pause ran out the word still stands (retry %v)", j.RetryAt)
	}
	word("pause", true)
	word("no", true)
	if hold() == "" {
		t.Fatal("not taken back")
	}

	// The agent was installed again with a longer limit; or it is an older
	// one, which does not say its limit; or one copy was through in time.
	took(3*time.Hour, 270)
	if why := hold(); why != "" || view() != nil {
		t.Fatalf("a limit that is long enough: %q", why)
	}
	took(3*time.Hour, 0)
	if why := hold(); why != "" {
		t.Fatalf("an older agent: %q", why)
	}
	took(50*time.Minute, 60)
	took(3*time.Hour, 60)
	if why := hold(); why != "" {
		t.Fatalf("a copy of it was through within the limit: %q", why)
	}
}

// A final copy that did not come to one moment: nothing is switched, why is
// kept, and the next cutover is not refused for it: it may do better.
func TestFinalCopyWithoutOneMoment(t *testing.T) {
	m, j, src, copyWith := momentRig(t)
	mixed := &transfer.MixedError{Moment: transfer.Moment{SpanMS: 9000, Why: "its programs write as fast as this copy can read and send (1.0 GiB were written)"}}
	copyWith(true, &Report{Error: mixed.Error()})
	m.mu.Lock()
	if c := lastOrder(src); c.Moment != MomentOne {
		t.Errorf("the order: %+v", c)
	}
	if j.State != "failed" || j.RetryAt != nil || j.FailedStep != "source.moment" || j.OneMoment == nil || j.OneMoment.Why != mixed.Why {
		t.Fatalf("%s, retry %v, step %s, note %+v", j.State, j.RetryAt, j.FailedStep, j.OneMoment)
	}
	if v := m.cutoverCheckOf(j).MomentHold; m.cutoverHold(j) != "" || v == nil || v.Holds || !v.Tried {
		t.Fatalf("held: %q, %+v", m.cutoverHold(j), v)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
		t.Fatal(err)
	}
	m.noteCutoverBy(j.ID, "accept-live", "yes", "alice")
	copyWith(true, &Report{Result: &transfer.SendResult{FinalizeOK: true, Moment: &mixed.Moment}})
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := lastOrder(src); c.Moment != MomentAny {
		t.Errorf("the order after the word: %+v", c)
	}
	if !loggedIn(j, "is not of one point in time (parts of it are up to 9 s later") {
		t.Fatalf("record: %v", j.Log)
	}
	j.State = "done"
	m.checkBegin(j, nil, true)
	if r := j.Check.row(rowMoment); r == nil || r.State != rowLook || !strings.Contains(r.Text, "file systems and databases") {
		t.Fatalf("check: %+v", j.Check)
	}
	if raw, _ := json.Marshal(j); !strings.Contains(string(raw), `"moment":{"at"`) {
		t.Error("the copy's moment is not kept")
	}

	// The report: its own row, by what the final copy came to.
	said := func(lang string) (string, string) {
		r := m.reportOf(j)
		r.Done, r.TrailRead = true, true
		for _, g := range (reportCtx{w: reportWords[lang], z: time.UTC}).checks(r) {
			for _, row := range g.Rows {
				if row.Key == rowMoment {
					if row.Q == "" || reportWords[lang]["p.need."+rowMoment] == "" {
						t.Errorf("%s: the row has no words", lang)
					}
					return row.K, row.Ev
				}
			}
		}
		return "", ""
	}
	if k, ev := said("en"); k != rsBad || !strings.Contains(ev, "up to 9 s later") || !strings.Contains(ev, "alice chose to cut over as it is") {
		t.Errorf("a mixed copy in the report: %s %q", k, ev)
	}
	at := time.Date(2026, 12, 24, 20, 15, 30, 0, time.UTC)
	fin := &j.Passes[len(j.Passes)-1]
	fin.Moment = &transfer.Moment{At: at, Exact: true, Rounds: 3, Again: 5 << 20}
	for _, lang := range []string{"en", "th"} {
		if k, ev := said(lang); k != rsOK || !strings.Contains(ev, "20:15:30") || !strings.Contains(ev, "5.0 MiB") {
			t.Errorf("%s: %s %q", lang, k, ev)
		}
	}
	// Of one moment, but before the end of what stopped services had left in memory.
	fin.Moment = &transfer.Moment{At: at, Exact: true, Unwritten: true}
	j.Check = nil
	m.checkBegin(j, nil, true)
	if r := j.Check.row(rowUnwritten); r == nil || r.State != rowLook || !strings.Contains(r.Text, "the last files of the stopped services") || j.Check.row(rowMoment) != nil {
		t.Errorf("check: %+v", j.Check)
	}
	for lang, w := range reportWords {
		if w["p.q."+rowUnwritten] == "" || w["p.need."+rowUnwritten] == "" {
			t.Errorf("%s: the row of what was not written out has no words", lang)
		}
	}
	fin.Moment = &transfer.Moment{At: at, SpanMS: 300, Why: "x"}
	if k, ev := said("en"); k != rsBad {
		t.Errorf("parts less than half a second apart: %s %q", k, ev)
	}
}

// A person's word after a final copy that did not come to one moment: it is for
// the next one alone, and not for one that has the writes paused.
func TestWordForACopyWithoutOneMomentIsForOneCutover(t *testing.T) {
	m, j, src, copyWith := momentRig(t)
	mixed := &transfer.MixedError{Moment: transfer.Moment{SpanMS: 9000, Why: "its programs wrote to the same places without a break"}}
	give := func() {
		t.Helper()
		if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
			t.Fatal(err)
		}
		m.noteCutoverBy(j.ID, "accept-live", "yes", "alice")
	}
	asked := func() string { m.mu.Lock(); defer m.mu.Unlock(); return lastOrder(src).Moment }
	view := func() *momentHoldView { m.mu.Lock(); defer m.mu.Unlock(); return m.cutoverCheckOf(j).MomentHold }
	copyWith(true, &Report{Error: mixed.Error()})
	give()

	// The person then chose to pause the writes: that copy has to be exact.
	m.mu.Lock()
	j.Freeze = true
	m.mu.Unlock()
	copyWith(true, &Report{Error: "x"})
	if a := asked(); a != MomentOne {
		t.Fatalf("with the pause: %q", a)
	}
	// And did not get there either: the way on is offered, the pause is not.
	copyWith(true, &Report{Error: mixed.Error()})
	if v := view(); v == nil || !v.Paused || !v.Tried || v.Accepted {
		t.Fatalf("paused, and still not one moment: %+v", v)
	}
	give()
	copyWith(true, &Report{Error: "x"})
	if a := asked(); a != MomentAny {
		t.Fatalf("the word after a paused copy: %q", a)
	}

	// It is used up by the copy it was given for.
	copyWith(true, &Report{Result: &transfer.SendResult{FinalizeOK: true, Moment: &mixed.Moment}})
	copyWith(true, &Report{Error: "x"})
	if a := asked(); a != MomentOne || view() != nil {
		t.Fatalf("a later cutover: %q, %+v", a, view())
	}
	// Nor does it come back when the writes are found not to be recorded.
	copyWith(false, &Report{Moment: &SourceMoment{Unrecorded: []string{"sda (tracefs is not there)"}}})
	copyWith(true, &Report{Error: "x"})
	if a := asked(); a != MomentOne {
		t.Fatalf("the used word counts again: %q", a)
	}

	// A copy that came to one moment leaves nothing behind.
	copyWith(true, &Report{Error: mixed.Error()})
	give()
	copyWith(true, &Report{Result: &transfer.SendResult{FinalizeOK: true, Moment: &transfer.Moment{Exact: true}}})
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.OneMoment != nil {
		t.Fatalf("left: %+v", j.OneMoment)
	}
}

// The record of writes failed under way: the final copy is made again by
// itself; when that does not help, a person is offered the pause.
func TestRecordLostMakesTheFinalCopyAgain(t *testing.T) {
	m, j, _, copyWith := momentRig(t)
	lost := (&transfer.RecordLostError{Err: errors.New("the kernel dropped 12 events")}).Error()
	copyWith(true, &Report{Error: lost})
	if j.RetryAt == nil || !j.RetryFinal || j.RetryWhy != retryWhyRecord || !strings.HasPrefix(j.Detail, recordWaits) || j.OneMoment != nil {
		t.Fatalf("not tried again: %+v, %q, %+v", j.RetryAt, j.Detail, j.OneMoment)
	}
	for i := 0; i < 5 && j.RetryAt != nil; i++ {
		m.mu.Lock()
		j.State = "failed"
		at := time.Now().Add(-time.Second)
		j.RetryAt = &at
		m.runRetry(j)
		m.mu.Unlock()
		if j.State != "cutover" {
			t.Fatalf("try %d: %s %q", i, j.State, j.Detail)
		}
		if err := m.report(j.SourceNode, m.Nodes[j.SourceNode].Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: lost}); err != nil {
			t.Fatal(err)
		}
	}
	if j.RetryAt != nil || j.OneMoment == nil || len(j.OneMoment.Disks) != 0 || !strings.Contains(j.Detail, "gave up after 2 automatic tries") {
		t.Fatalf("after the tries: %v, %+v, %q", j.RetryAt, j.OneMoment, j.Detail)
	}
}

// The moment of a Linux machine's final copy comes at the end of the copy, not
// when its disks are opened; a pause in it is the moment, and each try after a
// broken one has its own.
func TestMomentAtTheEndOfTheFinalCopy(t *testing.T) {
	m, j, _, _ := momentRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	begin := func() {
		j.PassNo, j.final, j.State, j.Detail = 3, true, "cutover", finalRunning
		finalMomentsReset(j, true)
	}
	t0 := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	ev := func(step string, sec int, f trace.F) {
		e := srcEvent(j, step, trace.PhOK, t0.Add(time.Duration(sec)*time.Second))
		raw, _ := json.Marshal(f)
		e.F = nil
		json.Unmarshal(raw, &e.F)
		m.sourceMoment(j, e)
	}
	found := func(sec int) trace.F {
		return trace.F{"moment": transfer.Moment{At: t0.Add(time.Duration(sec) * time.Second), Exact: true}}
	}
	begin()
	ev("source.open", 0, trace.F{"late_moment": true})
	if j.FinalMoment != nil {
		t.Fatal("the opening was taken for the moment")
	}
	ev("source.moment", 41, found(40))
	if j.FinalMoment == nil || !j.FinalMoment.Equal(t0.Add(40*time.Second)) || j.FinalLetGo != nil {
		t.Fatalf("moment %v, let go %v", j.FinalMoment, j.FinalLetGo)
	}

	// A pause for the last round, a connection lost after it, another try.
	begin()
	ev("source.open", 0, trace.F{"late_moment": true})
	for _, sec := range []int{40, 80} {
		ev("source.freeze", sec, trace.F{"late": true})
		if j.WritesPaused == nil || !j.FinalMoment.Equal(t0.Add(time.Duration(sec)*time.Second)) || j.FinalLetGo != nil {
			t.Fatalf("paused at %d: %v %v %v", sec, j.WritesPaused, j.FinalMoment, j.FinalLetGo)
		}
		ev("source.thaw", sec+2, nil)
		ev("source.moment", sec+2, found(sec+1))
		if j.WritesPaused != nil || !j.FinalMoment.Equal(t0.Add(time.Duration(sec)*time.Second)) || !j.FinalLetGo.Equal(t0.Add(time.Duration(sec+2)*time.Second)) {
			t.Fatalf("after the pause at %d: %v, %v to %v", sec, j.WritesPaused, j.FinalMoment, j.FinalLetGo)
		}
	}
	// An older agent: its opening is all it says.
	begin()
	ev("source.open", 5, nil)
	if j.FinalMoment == nil {
		t.Fatal("an older agent's opening is its moment")
	}
}

// The tier behind waits for a moment that comes at the end of a final copy,
// for as long as that copy runs.
func TestAppGroupWaitsForAMomentAtTheEnd(t *testing.T) {
	f := newGroupFix(t)
	groupMomentWait = time.Millisecond
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) { groupMomentWait = time.Hour })
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	say := func(step string, fl trace.F) {
		f.with(func(m *Manager) {
			m.sourceMoment(app, &trace.Event{T: time.Now().UTC(), Role: "source", Pass: app.PassNo, Step: step, Ph: trace.PhOK, F: fl})
			groupMomentWait = time.Millisecond
		})
	}
	say("source.open", trace.F{"late_moment": true})
	time.Sleep(5 * time.Millisecond)
	f.tick()
	if f.finals("db") != 0 {
		t.Fatal("tier 1 started before the moment of tier 2, which comes at its end")
	}
	say("source.moment", trace.F{"moment": map[string]interface{}{"at": time.Now().UTC().Format(time.RFC3339Nano), "exact": true}})
	if f.finals("db") != 1 {
		t.Fatal("tier 2's moment is there: tier 1's final copy follows")
	}
}
