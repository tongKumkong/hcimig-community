package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// liveRig: a Windows machine read by its own agent, and copies of it.
func liveRig(t *testing.T) (m *Manager, j *Job, src *Node, copyWith func(final bool, r *Report) Command) {
	m, j, src = winRig(t)
	return m, j, src, func(final bool, r *Report) Command {
		t.Helper()
		m.mu.Lock()
		j.State = "synced"
		if err := m.startPass(j, final); err != nil {
			m.mu.Unlock()
			t.Fatal(err)
		}
		c := lastOrder(src)
		r.Job, r.Pass, r.Done = j.ID, j.PassNo, true
		m.mu.Unlock()
		if err := m.report(src.ID, src.Secret, r); err != nil {
			t.Fatal(err)
		}
		return c
	}
}

const (
	liveD = "D: (no shadow copy: no room)"
	liveF = "F: (it is FAT32)"
)

func readLive(settles ...string) *ShadowNote {
	return &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Writers: []string{"Registry Writer"}, Live: []string{liveD, liveF}, Settles: settles}
}

func needs(c Command) string { return c.Moment + " " + strings.Join(c.NeedMoment, ",") }

// The end of the final copy brings a volume that is read while Windows runs to
// one moment, and the copies say for which it can. For those no person has to
// accept anything; the final copy is ordered to keep that word.
func TestNoHoldWhereTheEndOfTheFinalCopyMakesItGood(t *testing.T) {
	m, j, _, copyWith := liveRig(t)
	held := func() string { m.mu.Lock(); defer m.mu.Unlock(); return m.cutoverHold(j) }

	if c := copyWith(false, &Report{Shadow: readLive()}); !c.LiveRounds || c.NeedMoment != nil {
		t.Fatalf("an ordinary copy: %+v", c)
	}
	if h := held(); !strings.Contains(h, liveD) || !strings.Contains(h, liveF) {
		t.Fatalf("neither can: %q", h)
	}
	copyWith(false, &Report{Shadow: readLive("D:")})
	if h := held(); strings.Contains(h, "D:") || !strings.Contains(h, liveF) {
		t.Fatalf("D: can: %q", h)
	}
	copyWith(false, &Report{Shadow: readLive("D:", "F:")})
	if h := held(); h != "" || j.ShadowLive != nil || m.liveHoldOf(j) != nil {
		t.Fatalf("both can: %q", h)
	}
	if !loggedIn(j, "a cutover is no longer held") || loggedIn(j, "this copy read every volume from a shadow copy") {
		t.Fatalf("what the record says of it: %v", j.Log)
	}
	if c := copyWith(true, &Report{Error: "x"}); !c.LiveRounds || needs(c) != "one D:,F:" || strings.Join(c.NeedShadow, ",") != "C:" {
		t.Fatalf("the final copy: %q, shadow copies %v", needs(c), c.NeedShadow)
	}
	if loggedIn(j, "The cutover goes on") {
		t.Fatal("said of a final copy that failed")
	}
	// One that needs nothing said nothing: an agent from before this, or a
	// machine whose volumes all had their shadow copies.
	for _, n := range []*ShadowNote{{Mode: "writers", Volumes: []string{"C:", "D:"}}, {Mode: "writers", Volumes: []string{"C:"}, Live: []string{liveD}}} {
		copyWith(false, &Report{Shadow: n})
		if j.ShadowLive != nil {
			if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
				t.Fatal(err)
			}
		}
		if c := copyWith(true, &Report{Error: "x"}); c.NeedMoment != nil {
			t.Fatalf("%+v: %v", n, c.NeedMoment)
		}
	}
}

// What to do about a volume that no shadow copy can be made of is something else than
// for one whose shadow copy failed.
func TestWhatToDoAboutAVolumeReadLive(t *testing.T) {
	const fat = "F: (no shadow copy is made of it: it is exFAT, and hcimig takes only NTFS and ReFS volumes into a shadow copy set; its disk was too busy)"
	for _, c := range []struct {
		live      []string
		has, none string
		never     bool
	}{
		{[]string{fat}, "Stop the programs that write to F: and make another copy", "from a shadow copy", true},
		{[]string{liveD}, "make another copy that reads it from a shadow copy", "top the programs", false},
		{[]string{liveD, fat}, "make another copy that reads D: from a shadow copy", "", false},
	} {
		m, j, _, copyWith := liveRig(t)
		copyWith(false, &Report{Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"C:"}, Live: c.live}})
		m.mu.Lock()
		h, v := m.cutoverHold(j), m.liveHoldOf(j)
		m.mu.Unlock()
		if i := strings.Index(h, "read them the same way. "); i < 0 || !strings.Contains(h[i:], c.has) || c.none != "" && strings.Contains(h[i:], c.none) || v.NoShadow != c.never {
			t.Errorf("%v: %v, %q", c.live, v.NoShadow, h)
		}
	}
}

// A person's word for a volume stands for as long as it is read so, also when a
// later copy finds that no word would be needed: a cutover that was planned on it
// must not end because the disk is busy again that night.
func TestAcceptedVolumeStaysAccepted(t *testing.T) {
	m, j, _, copyWith := liveRig(t)
	accept := func() {
		t.Helper()
		if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
			t.Fatal(err)
		}
		m.noteCutoverBy(j.ID, "accept-live", "yes", "alice")
	}
	copyWith(false, &Report{Shadow: readLive("D:")})
	accept() // F:
	if c := copyWith(true, &Report{Error: "x"}); needs(c) != "one D:" {
		t.Fatalf("D: was promised, F: accepted: %q", needs(c))
	}
	copyWith(false, &Report{Shadow: readLive("D:", "F:")})
	if j.ShadowLive == nil || liveLabels(j.ShadowLive.Volumes) != "F:" || j.ShadowLive.AcceptedBy != "alice" {
		t.Fatalf("the word for F: is gone: %+v", j.ShadowLive)
	}
	if c := copyWith(true, &Report{Error: "x"}); needs(c) != "one D:" {
		t.Fatalf("F: can, and need not: %q", needs(c))
	}
	copyWith(false, &Report{Shadow: readLive()})
	if m.cutoverHold(j) == "" {
		t.Fatal("D: needs a word of its own now")
	}
	accept()
	copyWith(false, &Report{Shadow: readLive("D:", "F:")})
	if c := copyWith(true, &Report{Error: "x"}); needs(c) != "any " || !c.LiveRounds {
		t.Fatalf("both accepted: %q", needs(c))
	}
	copyWith(false, &Report{Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:", "F:"}}})
	if j.ShadowLive != nil {
		t.Fatalf("every volume has a shadow copy: %+v", j.ShadowLive)
	}
}

// The final copy did not come to one moment: it is not used, and the person hears
// why. Their word for the next one is about the volume it was asked for.
func TestWindowsFinalCopyWithoutOneMoment(t *testing.T) {
	m, j, _, copyWith := liveRig(t)
	mixed := &transfer.MixedError{Moment: transfer.Moment{Of: "D:", SpanMS: 9000, Why: "its programs wrote to the same places without a break"}}
	accept := func(who string) {
		t.Helper()
		if err := m.Action(j.ID, "accept-live", "yes"); err != nil {
			t.Fatal(err)
		}
		m.noteCutoverBy(j.ID, "accept-live", "yes", who)
	}
	copyWith(false, &Report{Shadow: readLive("D:")})
	accept("alice") // F:
	copyWith(true, &Report{Error: mixed.Error(), Shadow: readLive("D:")})
	m.mu.Lock()
	v := m.cutoverCheckOf(j).MomentHold
	if j.State != "failed" || j.RetryAt != nil || j.FailedStep != "source.moment" || v == nil || v.Holds || !v.Tried || v.Accepted || v.Why != "D: (read without a shadow copy): "+mixed.Why {
		t.Fatalf("%s, retry %v, step %s, %+v", j.State, j.RetryAt, j.FailedStep, v)
	}
	if h := m.cutoverHold(j); h != "" || loggedIn(j, "The cutover goes on") {
		t.Fatalf("held %q: %v", h, j.Log)
	}
	m.mu.Unlock()
	if c := copyWith(true, &Report{Error: "x", Shadow: readLive("D:")}); needs(c) != "one D:" {
		t.Fatalf("without a word: %q", needs(c))
	}
	// Taken back: each has to be given again, and the one that holds the cutover
	// first, which says nothing about D:.
	if err := m.Action(j.ID, "accept-live", "no"); err != nil || m.cutoverHold(j) == "" {
		t.Fatalf("taken back: %v", err)
	}
	accept("alice")
	if v := m.momentHoldOf(j); v == nil || v.Accepted || m.cutoverHold(j) != "" {
		t.Fatalf("a word for F: was taken for D: %+v", v)
	}
	accept("bob")
	if v := m.momentHoldOf(j); v == nil || !v.Accepted || v.AcceptedBy != "bob" || j.ShadowLive.AcceptedBy != "alice" {
		t.Fatalf("whose word: %+v, %+v", v, j.ShadowLive)
	}
	c := copyWith(true, &Report{Result: &transfer.SendResult{FinalizeOK: true, Moment: &mixed.Moment}, Shadow: readLive("D:")})
	if needs(c) != "any " {
		t.Fatalf("with the word: %q", needs(c))
	}
	n := 0
	for _, l := range j.Log {
		if strings.Contains(l, "The cutover goes on") {
			n++
		}
	}
	// F: in one line, D: with its outcome in another.
	if n != 2 || !loggedIn(j, "without a shadow copy: "+liveF) || loggedIn(j, "the final copy of this Windows machine was read while Windows was running, without a shadow copy: D:") {
		t.Fatalf("%d warnings: %v", n, j.Log)
	}

	// Nothing of it matters any more when the volume has its shadow copy.
	copyWith(true, &Report{Error: mixed.Error(), Shadow: readLive("D:")})
	if m.momentHoldOf(j) == nil {
		t.Fatal("tried, and not said")
	}
	copyWith(false, &Report{Shadow: readLive("D:")})
	if m.momentHoldOf(j) == nil {
		t.Fatal("D: is read so again: what happened is still worth knowing")
	}
	copyWith(false, &Report{Shadow: &ShadowNote{Mode: "writers", Volumes: []string{"C:", "D:", "F:"}}})
	if v := m.momentHoldOf(j); v != nil {
		t.Fatalf("every volume has a shadow copy: %+v", v)
	}
}

// What a person finds of it after the cutover: a volume that was brought to one
// moment is no reason for a look; one that was not is.
func TestWindowsFinalCopyOfOneMomentInTheReport(t *testing.T) {
	m, j, _, copyWith := liveRig(t)
	at := time.Date(2026, 12, 25, 20, 15, 30, 0, time.UTC)
	copyWith(false, &Report{Shadow: readLive("D:", "F:")})
	done := func(mm *transfer.Moment, n *ShadowNote) (live, moment *CheckRow, rows map[string]map[string][2]string) {
		t.Helper()
		m.mu.Lock()
		j.Check, j.Log = nil, nil
		m.mu.Unlock()
		copyWith(true, &Report{Result: &transfer.SendResult{FinalizeOK: true, Moment: mm}, Shadow: n})
		m.mu.Lock()
		defer m.mu.Unlock()
		j.State = "done"
		m.checkBegin(j, nil, true)
		rows = map[string]map[string][2]string{}
		for lang, w := range reportWords {
			rows[lang] = map[string][2]string{}
			r := m.reportOf(j)
			r.Done, r.TrailRead = true, true
			for _, g := range (reportCtx{w: w, z: time.UTC}).checks(r) {
				for _, row := range g.Rows {
					rows[lang][row.Key] = [2]string{row.K, row.Ev}
				}
			}
		}
		return j.Check.row(rowLive), j.Check.row(rowMoment), rows
	}
	live, moment, rows := done(&transfer.Moment{At: at, Exact: true, Of: "D:, F:", Rounds: 3, Again: 5 << 20}, readLive("D:", "F:"))
	if live != nil || moment != nil || loggedIn(j, "may not fit together on the new VM") || !loggedIn(j, "An application that keeps data on both may find that it does not fit together") {
		t.Errorf("a look is asked for: %+v %+v %v", live, moment, j.Log)
	}
	for lang, r := range rows {
		if _, there := r["live"]; there {
			t.Errorf("%s: %v", lang, r["live"])
		}
		if m := r[rowMoment]; m[0] != rsNone || !strings.Contains(m[1], "D:, F:") || !strings.Contains(m[1], "20:15:30") || !strings.Contains(m[1], "5.0 MiB") || m[1] == rows["en"][rowMoment][1] && lang != "en" {
			t.Errorf("%s: %q", lang, m)
		}
	}
	// Nothing was written there while the copy ran: nothing is of a later moment.
	_, _, rows = done(&transfer.Moment{At: at, Exact: true, Of: "D:, F:", Rounds: 1}, readLive("D:", "F:"))
	if loggedIn(j, "An application that keeps data on both") {
		t.Errorf("said for nothing: %v", j.Log)
	}
	for lang, r := range rows {
		if m := r[rowMoment]; m[0] != rsOK || !strings.Contains(m[1], "D:, F:") || strings.Contains(m[1], "20:15:30") {
			t.Errorf("%s: %q", lang, m)
		}
	}
	// Only one of them could be: the other is said as ever.
	live, _, rows = done(&transfer.Moment{At: at, Exact: true, Of: "D:"}, readLive("D:"))
	if live == nil || live.State != rowLook || strings.Contains(live.Text, "D:") || !strings.Contains(live.Text, liveF) {
		t.Errorf("F:: %+v", live)
	}
	if ev := rows["en"]["live"]; ev[0] != rsBad || strings.Contains(ev[1], "D:") || !strings.Contains(ev[1], liveF) {
		t.Errorf("F: in the report: %q", ev)
	}
	// It was not brought to one moment, and a person had accepted how it is read:
	// said once, with whose word that was.
	when := time.Now().UTC()
	j.ShadowLive = &ShadowLive{Volumes: []string{liveD}, AcceptedAt: &when, AcceptedBy: "alice"}
	live, moment, rows = done(&transfer.Moment{At: at, Of: "D:, F:", SpanMS: 9000, Why: "x"}, readLive("D:", "F:"))
	if live != nil || moment == nil || moment.State != rowLook || !strings.Contains(moment.Text, "parts of D:, F: are up to 9 s later") {
		t.Errorf("mixed: %+v %+v", live, moment)
	}
	for lang, r := range rows {
		if m := r[rowMoment]; m[0] != rsBad || !strings.Contains(m[1], "D:, F:") || !strings.Contains(m[1], "alice") {
			t.Errorf("%s: %q", lang, m)
		}
	}
	// The outcome never came (a new VM on an older boot image gave the answer of
	// an earlier try): nothing says that it was one moment.
	if live, _, _ = done(nil, readLive("D:", "F:")); live == nil || !strings.Contains(live.Text, liveD) || !strings.Contains(live.Text, liveF) {
		t.Errorf("no word of the outcome: %+v", live)
	}
}

// The shadow copies are of the beginning of a final copy, the volumes without
// one of its end. The source ran on from the first; what stands behind this
// machine in its application group waits for the second.
func TestTwoMomentsOfAWindowsFinalCopy(t *testing.T) {
	m, j, _, _ := liveRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	t0 := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	ev := func(step string, sec int, f trace.F) {
		e := srcEvent(j, step, trace.PhOK, t0.Add(time.Duration(sec)*time.Second))
		raw, _ := json.Marshal(f)
		e.F = nil
		json.Unmarshal(raw, &e.F)
		m.sourceMoment(j, e)
	}
	begin := func() {
		j.PassNo, j.final, j.State, j.Detail = 3, true, "cutover", finalRunning
		finalMomentsReset(j, true)
	}
	begin()
	ev("source.vss", 30, trace.F{"made_s_ago": 20, "late_moment": true, "late_of": "D:"})
	if j.FinalMoment == nil || !j.FinalMoment.Equal(t0.Add(10*time.Second)) {
		t.Fatalf("the shadow copies: %v", j.FinalMoment)
	}
	ev("source.moment", 300, trace.F{"moment": transfer.Moment{At: t0.Add(299 * time.Second), Exact: true, Of: "D:"}})
	if !j.FinalMoment.Equal(t0.Add(10 * time.Second)) {
		t.Fatalf("what C: has not of the time since then is forgotten: %v", j.FinalMoment)
	}
	// Every volume is read while Windows runs: there is only the second.
	begin()
	ev("source.open", 5, trace.F{"late_moment": true})
	if j.FinalMoment != nil {
		t.Fatal("the opening was taken for the moment")
	}
	ev("source.moment", 300, trace.F{"moment": transfer.Moment{At: t0.Add(299 * time.Second), Exact: true}})
	if j.FinalMoment == nil || !j.FinalMoment.Equal(t0.Add(299*time.Second)) {
		t.Fatalf("%v", j.FinalMoment)
	}
}

func TestAppGroupWaitsForTheLaterMomentOfAWindowsMachine(t *testing.T) {
	f := newGroupFix(t)
	groupMomentWait = time.Millisecond
	f.add("db", "shop", 1, "keep", "windows", "")
	app := f.add("app", "shop", 2, "keep", "windows", "")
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
	say("source.vss", trace.F{"made_s_ago": 1.0, "late_moment": true, "late_of": "D:"})
	time.Sleep(5 * time.Millisecond)
	f.tick()
	if f.finals("db") != 0 {
		t.Fatal("tier 1 started before D: of tier 2 had its moment")
	}
	say("source.moment", trace.F{"moment": map[string]interface{}{"at": time.Now().UTC().Format(time.RFC3339Nano), "exact": true, "of": "D:"}})
	if f.finals("db") != 1 {
		t.Fatal("tier 2's moment is there: tier 1's final copy follows")
	}
}
