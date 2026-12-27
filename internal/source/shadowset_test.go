package source

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// fakeVSS is a shadow copy service for the decisions of shadowset.go: each
// session is scripted, and every call is written down.
type fakeVSS struct {
	t     *testing.T
	calls []string
	// per session, in the order they are opened
	plans []fakeSession
	open  int
}

type fakeSession struct {
	leftOut                                                            []string
	openErr, gatherErr, startErr, prepareErr, doErr, endErr, deleteErr error
	addErr                                                             map[string]error
	before, after                                                      []VSSWriter // writer states before and after the snapshot
	statusErrAfter                                                     error
	noDevice                                                           string              // a volume whose device Windows does not name
	readOnly                                                           func(v string) bool // what Windows says of a volume's shadow copy
	msErr                                                              map[string]error    // Microsoft's own provider refuses this volume
	other                                                              string              // the provider Windows chooses when none is named
	// now: the runs that answer in a session of their own (WritersNow);
	// nil and no nowErr: every run of after.
	now    []string
	nowErr error
	// atEnd: what the writers say after End.
	atEnd []VSSWriter
	// recovers: the writers that write into the shadow copy, as they say.
	recovers   []recovering
	recoverErr error
	// kept: all shadow copies that Windows holds.
	kept    []keptShadow
	keptErr error
}

type fakeSess struct {
	f       *fakeVSS
	n       int
	p       fakeSession
	writers bool
	did     bool
	at      time.Time // when it did
	ids     map[string]string
	by      map[string]string // provider, by id
}

func (f *fakeVSS) opener(writers bool) (vssSession, error) {
	n := f.open
	f.open++
	if n >= len(f.plans) {
		f.t.Fatalf("session %d opened, only %d planned (calls: %v)", n+1, len(f.plans), f.calls)
	}
	p := f.plans[n]
	f.say(n, fmt.Sprintf("open writers=%v", writers))
	if p.openErr != nil {
		return nil, p.openErr
	}
	return &fakeSess{f: f, n: n, p: p, writers: writers, ids: map[string]string{}, by: map[string]string{}}, nil
}

func (f *fakeVSS) say(n int, what string) { f.calls = append(f.calls, fmt.Sprintf("%d:%s", n+1, what)) }

func (s *fakeSess) GatherWriters() ([]string, error) {
	if !s.writers {
		s.f.t.Errorf("writers gathered in a session without writers")
	}
	s.f.say(s.n, "gather")
	return s.p.leftOut, s.p.gatherErr
}
func (s *fakeSess) Recovering() ([]recovering, error) { return s.p.recovers, s.p.recoverErr }
func (s *fakeSess) Start() error                      { s.f.say(s.n, "start"); return s.p.startErr }
func (s *fakeSess) Add(v, provider string) (string, error) {
	if provider == "" {
		s.f.say(s.n, "add with any provider "+v)
		provider = s.p.other
	} else {
		s.f.say(s.n, "add "+v)
		if provider != msProvider {
			s.f.t.Errorf("provider %s", provider)
		}
		if err := s.p.msErr[v]; err != nil {
			return "", err
		}
	}
	if err := s.p.addErr[v]; err != nil {
		return "", err
	}
	id := fmt.Sprintf("{ID-%d-%s}", s.n+1, v)
	s.ids[id], s.by[id] = v, provider
	return id, nil
}
func (s *fakeSess) Prepare() error {
	if !s.writers {
		s.f.t.Errorf("writers prepared in a session without writers")
	}
	s.f.say(s.n, "prepare")
	return s.p.prepareErr
}
func (s *fakeSess) WriterStatus() ([]VSSWriter, error) {
	s.f.say(s.n, "status")
	if s.did {
		return s.p.after, s.p.statusErrAfter
	}
	return s.p.before, nil
}
func (s *fakeSess) Do() error {
	s.f.say(s.n, "do")
	if s.p.doErr == nil {
		s.did, s.at = true, time.Now()
	}
	return s.p.doErr
}
func (s *fakeSess) Device(id string) (shadowProps, error) {
	v := s.ids[id]
	if v == "" {
		return shadowProps{}, errors.New("no such shadow copy")
	}
	if v == s.p.noDevice {
		return shadowProps{}, nil
	}
	return shadowProps{dev: `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy-` + v, provider: strings.ToLower(s.by[id]), readOnly: s.p.readOnly != nil && s.p.readOnly(v), at: s.at}, nil
}
func (s *fakeSess) Kept() ([]keptShadow, error) {
	s.f.say(s.n, "kept")
	return s.p.kept, s.p.keptErr
}
func (s *fakeSess) WritersNow() ([]string, error) {
	s.f.say(s.n, "fresh")
	if s.p.now != nil || s.p.nowErr != nil {
		return s.p.now, s.p.nowErr
	}
	var ids []string
	for i, w := range s.p.after {
		if w.Instance == "" {
			ids = append(ids, fmt.Sprintf("{other-%d}", i))
		} else {
			ids = append(ids, w.Instance)
		}
	}
	return ids, nil
}
func (s *fakeSess) End() ([]VSSWriter, error) { s.f.say(s.n, "end"); return s.p.atEnd, s.p.endErr }
func (s *fakeSess) Delete() error             { s.f.say(s.n, "delete"); return s.p.deleteErr }
func (s *fakeSess) Close()                    { s.f.say(s.n, "close") }

var (
	okWriters   = []VSSWriter{{Name: "System Writer", State: 5}, {Name: "SqlServerWriter", State: 5}}
	prepWriters = []VSSWriter{{Name: "System Writer", State: 1}, {Name: "SqlServerWriter", State: 1}}
	sqlFailed   = []VSSWriter{{Name: "System Writer", State: 5}, {Name: "SqlServerWriter", State: 9, Failed: "the writer did not finish between freeze and thaw in time, 0x800423F2"}}
	threeVols   = []shadowVol{{name: `\\?\Volume{c}\`, label: "C:"}, {name: `\\?\Volume{d}\`, label: "D:"}, {name: `\\?\Volume{e}\`, label: "E:"}}
)

// fakeWait is a copy's patience on a clock of its own: nothing sleeps.
type fakeWait struct {
	*shadowWait
	start, at time.Time
	said      []string
	resting   bool
	rests     int
	stopAfter time.Duration // the copy is stopped then (0: never)
}

func newFakeWait(final bool) *fakeWait {
	f := &fakeWait{start: time.Date(2026, 1, 2, 22, 0, 0, 0, time.UTC)}
	f.at = f.start
	f.shadowWait = newShadowWait(final, func(l string) { f.said = append(f.said, l) },
		func() bool { return f.stopAfter > 0 && f.waited() >= f.stopAfter })
	f.rest = func(resting bool) {
		f.resting = resting
		if resting {
			f.rests++
		}
	}
	f.now, f.sleep, f.vain = func() time.Time { return f.at }, func(d time.Duration) { f.at = f.at.Add(d) }, new(atomic.Bool)
	return f
}

func (f *fakeWait) waited() time.Duration { return f.at.Sub(f.start) }

func quick() *shadowWait { return newFakeWait(false).shadowWait }

func calls(f *fakeVSS) string { return strings.Join(f.calls, " | ") }

// (a) One set of all volumes, with the writers, in the order a backup
// program follows: gather, start, add each volume, prepare, ask the
// writers, make the set, ask them again.
func TestShadowSetWithWriters(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	want := `1:open writers=true | 1:gather | 1:start | 1:add \\?\Volume{c}\ | 1:add \\?\Volume{d}\ | 1:add \\?\Volume{e}\ | 1:prepare | 1:status | 1:do | 1:status`
	if calls(f) != want {
		t.Fatalf("calls:\n got %s\nwant %s", calls(f), want)
	}
	n := set.note
	if n.Mode != ShadowWriters || !reflect.DeepEqual(n.Volumes, []string{"C:", "D:", "E:"}) || len(n.Failed) != 0 || len(n.Apart) != 0 ||
		!reflect.DeepEqual(n.Writers, []string{"SqlServerWriter", "System Writer"}) || n.Why != "" {
		t.Fatalf("note: %+v", n)
	}
	if set.warn || len(set.lines) != 1 || !strings.Contains(set.lines[0], "one shadow copy set of 3 volumes (C:, D:, E:), of one point in time, with the applications' writers: 2 writer(s) took part") ||
		!strings.Contains(set.lines[0], "backup type: copy") || !strings.Contains(set.lines[0], "not their backup") {
		t.Fatalf("lines: %v", set.lines)
	}
	for _, v := range threeVols {
		m, ok := set.of(strings.ToUpper(v.name))
		if !ok || !strings.HasSuffix(m.dev, v.name) || m.id == "" {
			t.Fatalf("%s: %+v %v", v.label, m, ok)
		}
	}
	if len(set.ids()) != 3 {
		t.Fatalf("ids: %v", set.ids())
	}
	// After the pass: the writers are told that the copy is over and was no
	// backup of theirs (End: an abort, never "backup complete", which made a
	// domain controller take every copy for its backup: the lab, 2026-12-10),
	// the set deleted, the session closed; a second release does nothing.
	f.calls = nil
	if said := set.release(); said != "shadow copy set released" || calls(f) != "1:end | 1:delete | 1:close" {
		t.Fatalf("release: %q, %s", said, calls(f))
	}
	f.calls = nil
	if said := set.release(); said != "" || len(f.calls) != 0 {
		t.Fatalf("second release: %q %v", said, f.calls)
	}
}

// (a) again: a writer that fails at the first try is given a second one.
// Oracle's writer would leave the data files on the copy in backup mode: it is
// kept out, by its class or its name, and the record says what that means.
// The other writers take part as always.
func TestOraclesWriterIsLeftOutAndSaid(t *testing.T) {
	const sql = "{A65FAA63-5EA8-4EBC-9DBD-A0C4DB26912A}"
	for _, c := range []struct {
		name, class string
		want        bool
	}{{"Oracle VSS Writer - ORCL", oracleWriter, true}, {"Oracle VSS Writer - ERP", "", true}, {"another name", strings.ToLower(oracleWriter), true}, {"SqlServerWriter", sql, false}, {"", "", false}} {
		if leaveOut(c.name, c.class) != c.want {
			t.Errorf("%q %s: left out %v", c.name, c.class, !c.want)
		}
	}
	f := &fakeVSS{t: t, plans: []fakeSession{{leftOut: []string{"Oracle VSS Writer - ORCL"}, before: prepWriters, after: okWriters}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if set.note.Mode != ShadowWriters || !reflect.DeepEqual(set.note.LeftOut, []string{"Oracle VSS Writer - ORCL"}) || len(set.note.Writers) != 2 || set.warn {
		t.Fatalf("note: %+v, warning %v", set.note, set.warn)
	}
	if s := strings.Join(set.lines, "\n"); strings.Count(s, "left out of the shadow copy set on purpose: Oracle VSS Writer - ORCL") != 1 || !strings.Contains(s, "recovers by itself") {
		t.Fatalf("lines: %v", set.lines)
	}
}

// Windows' own writer that deletes files inside the shadow copy (Outlook's
// .ost among them) is kept out of every session. The folders those files were
// in are looked at only when it took part all the same.
func TestFilesAreDeletedOnlyInASetWithWindowsOwnWriter(t *testing.T) {
	asked := append([]VSSWriter{{Name: optimizationWriter, State: 1}}, prepWriters...)
	with := append([]VSSWriter{{Name: optimizationWriter, State: 5}}, okWriters...)
	for _, c := range []struct {
		name string
		plan fakeSession
		want bool
	}{
		{"left out", fakeSession{before: prepWriters, after: okWriters}, false},
		{"it took part", fakeSession{before: asked, after: with}, true},
	} {
		set := makeShadowSet((&fakeVSS{t: t, plans: []fakeSession{c.plan}}).opener, threeVols, "", quick())
		if !set.writtenInto() || set.emptied() != c.want {
			t.Errorf("%s: written into %v, files deleted in it %v, writers %v", c.name, set.writtenInto(), set.emptied(), set.note.Writers)
		}
	}
	if (&shadowSet{note: ShadowNote{Mode: ShadowSet, Writers: []string{optimizationWriter}}}).emptied() {
		t.Error("a set without writers: nothing is deleted in it")
	}
}

func TestShadowSetSecondTry(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: prepWriters, after: sqlFailed},
		{before: prepWriters, after: okWriters},
	}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if set.note.Mode != ShadowWriters || len(set.note.Failed) != 0 || !strings.Contains(set.note.Why, "second try") || !strings.Contains(set.note.Why, "SqlServerWriter (failed at the freeze") {
		t.Fatalf("note: %+v", set.note)
	}
	// The first set was made and is deleted, not left behind.
	if !strings.Contains(calls(f), "1:do | 1:status | 1:delete | 1:close | 2:open writers=true") {
		t.Fatalf("the failed try must delete its set and close: %s", calls(f))
	}
	if set.warn {
		t.Fatalf("a second try that went well is not a warning: %v", set.lines)
	}
}

// A writer that fails both times: the set of the second try is kept (the
// other writers did their part) and the failed one is named in a warning.
func TestShadowSetWriterFailsTwice(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: prepWriters, after: sqlFailed},
		{before: prepWriters, after: sqlFailed},
	}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	n := set.note
	if n.Mode != ShadowWriters || len(n.Failed) != 1 || !strings.Contains(n.Failed[0], "SqlServerWriter (failed at the freeze: the writer did not finish between freeze and thaw in time") ||
		!reflect.DeepEqual(n.Writers, []string{"System Writer"}) || len(n.Volumes) != 3 {
		t.Fatalf("note: %+v", n)
	}
	if !set.warn || !strings.HasPrefix(set.lines[0], "WARNING: one shadow copy set of 3 volumes") || !strings.Contains(set.lines[0], "not all of them did their part") ||
		!strings.Contains(set.lines[0], "as after a power cut") {
		t.Fatalf("lines: %v", set.lines)
	}
	if f.open != 2 || strings.Contains(calls(f), "2:delete") {
		t.Fatalf("the second set is kept: %s", calls(f))
	}
}

// A writer that is failed already when asked before the snapshot: the first
// try is given up before anything is frozen.
func TestShadowSetWriterFailedBeforeSnapshot(t *testing.T) {
	bad := []VSSWriter{{Name: "SqlServerWriter", State: 7}}
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: bad},
		{before: prepWriters, after: okWriters},
	}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if set.note.Mode != ShadowWriters || strings.Contains(calls(f), "1:do") || !strings.Contains(calls(f), "1:status | 1:close") {
		t.Fatalf("%+v\n%s", set.note, calls(f))
	}
}

// (b) The writers cannot be gathered, twice: one set of all volumes without
// writers, still one moment, and the record says what that is.
func TestShadowSetWithoutWriters(t *testing.T) {
	gone := errors.New("the writers' infrastructure does not work")
	f := &fakeVSS{t: t, plans: []fakeSession{{gatherErr: gone}, {gatherErr: gone}, {}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	n := set.note
	if n.Mode != ShadowSet || len(n.Volumes) != 3 || len(n.Writers) != 0 || !strings.Contains(n.Why, "could not be gathered") || !strings.Contains(n.Why, "(twice)") {
		t.Fatalf("note: %+v", n)
	}
	want := `1:open writers=true | 1:gather | 1:close | 2:open writers=true | 2:gather | 2:close | 3:open writers=false | 3:start | 3:add \\?\Volume{c}\ | 3:add \\?\Volume{d}\ | 3:add \\?\Volume{e}\ | 3:do`
	if calls(f) != want {
		t.Fatalf("calls:\n got %s\nwant %s", calls(f), want)
	}
	if !set.warn || !strings.Contains(set.lines[0], "but without the applications' writers") || !strings.Contains(set.lines[0], "as after a power cut: an application repairs it") ||
		!strings.Contains(set.lines[0], "Services to stop for the final copy") {
		t.Fatalf("lines: %v", set.lines)
	}
	// No writer is told anything at the end of a set made without them.
	f.calls = nil
	set.release()
	if calls(f) != "3:delete | 3:close" {
		t.Fatalf("release: %s", calls(f))
	}
}

// (b) also when the set itself cannot be made with the writers.
func TestShadowSetDoFailsWithWriters(t *testing.T) {
	late := errors.New("the writes could not be held in time")
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, doErr: late}, {before: prepWriters, doErr: late}, {}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if set.note.Mode != ShadowSet || !strings.Contains(set.note.Why, "the shadow copy set was not made: the writes could not be held in time (twice)") {
		t.Fatalf("note: %+v", set.note)
	}
}

// (c) No set at all (here: Windows refuses the session, as for a 32-bit
// program on a 64-bit Windows): no session is kept, the caller makes a
// shadow copy per volume, and the record says the volumes are seconds apart
// and what that means.
func TestShadowSetNone(t *testing.T) {
	var no error = &errNoSession{errors.New("this is the 32-bit hcimig on a 64-bit Windows")}
	f := &fakeVSS{t: t, plans: []fakeSession{{openErr: no}, {openErr: no}, {openErr: no}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	n := set.note
	if n.Mode != ShadowVolumes || set.session != nil || len(set.by) != 0 || !reflect.DeepEqual(n.Volumes, []string{"C:", "D:", "E:"}) || !strings.Contains(n.Why, "32-bit hcimig") {
		t.Fatalf("note: %+v", n)
	}
	// The same reason with the writers and without is said once (seen on a
	// real 64-bit Windows with the 32-bit program, 2026-12-10: it stood
	// there twice).
	if strings.Count(n.Why, "32-bit hcimig") != 1 || strings.Count(set.lines[0], "32-bit hcimig") != 1 {
		t.Fatalf("the reason is not said once: %q / %q", n.Why, set.lines[0])
	}
	if _, ok := set.of(threeVols[0].name); ok {
		t.Fatal("no volume has a shadow copy of a set that was not made")
	}
	// A session that cannot even be opened is not a matter of a moment: once
	// with writers, once without, no second try and no wait.
	if f.open != 2 {
		t.Fatalf("%d sessions were asked for, want 2", f.open)
	}
	if !set.warn || !strings.Contains(set.lines[0], "each of the 3 volumes gets a shadow copy of its own, one after the other") || !strings.Contains(set.lines[0], "seconds apart") ||
		!strings.Contains(set.lines[0], "a database with its log on another drive") {
		t.Fatalf("lines: %v", set.lines)
	}
	if set.release() != "" {
		t.Fatal("nothing to release")
	}
	// One volume: nothing can be apart; only the writers are missing.
	f = &fakeVSS{t: t, plans: []fakeSession{{openErr: no}, {openErr: no}, {openErr: no}}}
	set = makeShadowSet(f.opener, threeVols[:1], "", quick())
	if strings.Contains(set.lines[0], "APART") || !strings.Contains(set.lines[0], "without the writers") {
		t.Fatalf("one volume: %v", set.lines)
	}
}

// A session that Windows does not open for now (the lab, 2026-12-11: the
// final copy, 36 ms after the services were stopped, InitializeForBackup
// answered 0x80042301) is a matter of a moment like any other step: a
// second try after the wait, then the set without writers. Before, it was
// taken for "never possible" and the final copy went straight to one
// shadow copy per volume.
func TestShadowSetOpenRefusedForNowIsTriedAgain(t *testing.T) {
	busy := errors.New("the shadow copy service did not start a backup session: the shadow copy service was not in the state for this step (0x80042301)")
	f := &fakeVSS{t: t, plans: []fakeSession{{openErr: busy}, {before: prepWriters, after: okWriters}}}
	w := newFakeWait(false)
	set := makeShadowSet(f.opener, threeVols, "", w.shadowWait)
	if f.open != 2 || set.note.Mode != ShadowWriters || !strings.Contains(set.note.Why, "second try") || !strings.Contains(set.note.Why, "0x80042301") {
		t.Fatalf("%d sessions, note %+v", f.open, set.note)
	}
	if w.waited() != shadowRetryWait {
		t.Fatalf("the second try waited %s", w.waited())
	}
	// Refused twice: the set without writers is still tried.
	f = &fakeVSS{t: t, plans: []fakeSession{{openErr: busy}, {openErr: busy}, {}}}
	set = makeShadowSet(f.opener, threeVols, "", quick())
	if f.open != 3 || set.note.Mode != ShadowSet || !strings.Contains(set.note.Why, "(twice)") {
		t.Fatalf("%d sessions, note %+v", f.open, set.note)
	}
}

// W1 of the lab (2026-12-10): a writer counts as having taken part only
// when the run of it that prepared is still there after the snapshot, in a
// good state. Each case: the set is given up at the first try and kept at
// the second, with the writer named as failed, never among those that
// took part, and the record's line falls back to "as after a power cut".
func TestShadowSetWriterThatDidNotFinish(t *testing.T) {
	prep := []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 1}, {Name: "SqlServerWriter", Instance: "{S1}", State: 1}}
	cases := []struct {
		name  string
		after []VSSWriter
		words string
	}{
		{"gone after the snapshot (its program ended)", []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}},
			"SqlServerWriter (no longer answered after the snapshot"},
		{"started again during the copy (a new run, stable)", []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}, {Name: "SqlServerWriter", Instance: "{S2}", State: 1}},
			"SqlServerWriter (not the run of it that prepared for the copy"},
		{"still waiting for the freeze after the set was made", []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}, {Name: "SqlServerWriter", Instance: "{S1}", State: 2}},
			"SqlServerWriter (waiting for the freeze) after the snapshot was made: it did not finish its part"},
		{"a state Windows does not name", []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}, {Name: "SqlServerWriter", Instance: "{S1}", State: 0}},
			"SqlServerWriter (unknown) after the snapshot was made"},
	}
	for _, c := range cases {
		f := &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: c.after}, {before: prep, after: c.after}}}
		set := makeShadowSet(f.opener, threeVols, "", quick())
		n := set.note
		if n.Mode != ShadowWriters || len(n.Failed) != 1 || !strings.Contains(n.Failed[0], c.words) || !reflect.DeepEqual(n.Writers, []string{"System Writer"}) {
			t.Fatalf("%s: note %+v", c.name, n)
		}
		if !strings.Contains(calls(f), "1:do | 1:status | 1:delete | 1:close") {
			t.Fatalf("%s: the first try must be given up: %s", c.name, calls(f))
		}
		if !set.warn || !strings.Contains(set.lines[0], "not all of them did their part") || !strings.Contains(set.lines[0], "as after a power cut") ||
			strings.Contains(set.lines[0], "closed as for a backup") {
			t.Fatalf("%s: lines %v", c.name, set.lines)
		}
	}
	// The same run, waiting for the end of the backup or stable: took part.
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: []VSSWriter{{Name: "System Writer", Instance: "{a}", State: 5}, {Name: "SqlServerWriter", Instance: "{S1}", State: 1}}}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if len(set.note.Failed) != 0 || len(set.note.Writers) != 2 || f.open != 1 {
		t.Fatalf("%+v", set.note)
	}
	// Two runs of a writer of the same name (no instance known): matched by
	// count, the one missing after is named.
	ok, failed := judgeWriters([]VSSWriter{{Name: "X", State: 1}, {Name: "X", State: 1}}, []VSSWriter{{Name: "X", State: 5}})
	if !reflect.DeepEqual(ok, []string{"X"}) || len(failed) != 1 || !strings.Contains(failed[0], "no longer answered") {
		t.Fatalf("%v %v", ok, failed)
	}
	// Nothing known from before: the state after alone decides.
	if ok, failed := judgeWriters(nil, []VSSWriter{{Name: "X", State: 5}, {Name: "Y", State: 3}}); len(ok) != 1 || len(failed) != 1 {
		t.Fatalf("%v %v", ok, failed)
	}
}

// I3 of release 141 (2026-12-11): sqlwriter.exe was ended 156 ms into the
// set; SQL Server logged "BACKUP failed" and never froze, but the set's own
// session still reported the writer as it last was (waiting for the end of
// the backup, the same run), and the record listed it among those that
// took part. Asked again in a session of its own, its run is not there.
func TestShadowSetWriterWhoseProgramEnded(t *testing.T) {
	prep := []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 1}, {Name: "SqlServerWriter", Instance: "{S1}", State: 1}}
	cached := []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}, {Name: "SqlServerWriter", Instance: "{S1}", State: 5}}
	if ok, failed := judgeWriters(prep, cached); len(ok) != 2 || len(failed) != 0 {
		t.Fatalf("the set's session alone cannot tell: %v %v", ok, failed) // what release 141 went by
	}
	// First try: found, the set given up; second try: the writer's service
	// is not running, so it is not in the set at all, and the set is kept.
	alone := []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 1}}
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: prep, after: cached, now: []string{"{a}", "{B}"}},
		{before: alone, after: []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}}},
	}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	n := set.note
	// Release 143 (P3 of the lab on 142): the writer that failed at the
	// first try and is not in the second set is named failed in THIS
	// copy's set, with what it means for SQL Server; until 142 Failed was
	// empty here, the line said the data was closed as for a backup, and
	// only the debug field shadow.why named it.
	if n.Mode != ShadowWriters || len(n.Failed) != 1 || !reflect.DeepEqual(n.Writers, []string{"System Writer"}) ||
		!strings.Contains(n.Why, "SqlServerWriter (its program ended during the copy: its data was not closed for it)") ||
		!strings.HasPrefix(n.Failed[0], "SqlServerWriter (failed at the first try: its program ended during the copy: its data was not closed for it; this copy's set was taken without it: SQL Server's databases are as after a power cut") {
		t.Fatalf("note %+v", n)
	}
	if !set.warn || !strings.HasPrefix(set.lines[0], "WARNING: ") || !strings.Contains(set.lines[0], "not all of them did their part: SqlServerWriter (failed at the first try") ||
		strings.Contains(set.lines[0], "closed as for a backup") {
		t.Fatalf("lines %v", set.lines)
	}
	if tm := set.times.String(); !strings.Contains(tm, "try 1: gather") || !strings.Contains(tm, "try 1: writers asked again") || !strings.Contains(tm, "try 2: snapshot") {
		t.Fatalf("times %q", tm)
	}
	if !strings.Contains(calls(f), "1:do | 1:status | 1:fresh | 1:delete | 1:close | 2:open") {
		t.Fatalf("calls: %s", calls(f))
	}
	// Both tries: the second set is kept and the writer named as failed.
	p := fakeSession{before: prep, after: cached, now: []string{"{A}"}}
	f = &fakeVSS{t: t, plans: []fakeSession{p, p}}
	set = makeShadowSet(f.opener, threeVols, "", quick())
	n = set.note
	if len(n.Failed) != 1 || n.Failed[0] != "SqlServerWriter"+writerGoneWords || !reflect.DeepEqual(n.Writers, []string{"System Writer"}) ||
		!set.warn || !strings.Contains(set.lines[0], "not all of them did their part") || strings.Contains(calls(f), "2:delete") {
		t.Fatalf("note %+v lines %v calls %s", n, set.lines, calls(f))
	}
	// The question fails: said, not a failure of the copy.
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: cached, nowErr: errors.New("the writers identifying themselves: not finished after 1m0s; given up")}}}
	set = makeShadowSet(f.opener, threeVols, "", quick())
	if f.open != 1 || len(set.note.Failed) != 0 || len(set.note.Writers) != 2 || len(set.lines) != 2 ||
		!strings.Contains(set.lines[1], "could not be confirmed (the writers identifying themselves: not finished after 1m0s; given up)") {
		t.Fatalf("note %+v lines %v", set.note, set.lines)
	}
	// An empty answer is no answer.
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: cached, now: []string{}}}}
	if set = makeShadowSet(f.opener, threeVols, "", quick()); len(set.note.Failed) != 0 || len(set.lines) != 2 || !strings.Contains(set.lines[1], "named no writer") {
		t.Fatalf("note %+v lines %v", set.note, set.lines)
	}
}

// I4 of release 141: after the abort 9 of 12 writers stayed "[5] Waiting
// for completion". They are asked once more at the end and the record says
// what they said, and why they stay so.
func TestShadowSetEndSaysTheWriters(t *testing.T) {
	end := []VSSWriter{{Name: "NTDS", State: 5}, {Name: "System Writer", State: 5}, {Name: "Task Scheduler Writer", State: 1}}
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, atEnd: end}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	said := set.release()
	if !strings.HasPrefix(said, "shadow copy set released. The writers at the end of the copy: 1 stable (Task Scheduler Writer); 2 waiting for the end of the backup (NTDS, System Writer)") ||
		!strings.Contains(said, `"[5] Waiting for completion") stay so until the next backup session`) {
		t.Fatal(said)
	}
	if line := endWritersLine(nil); line != "" {
		t.Fatal(line)
	}
}

// Windows removes a set itself when the writers are told that the copy is over (lab,
// 2026-12-26, Windows Server 2008 R2 and 2025: at every copy). That it is gone then says
// nothing about the copy, and nobody is told. A set without writers has to be there still.
func TestShadowSetGoneWithItsEnd(t *testing.T) {
	const gone = "Windows had removed it"
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, deleteErr: errShadowsGone}}}
	if said := makeShadowSet(f.opener, threeVols, "", quick()).release(); said != "shadow copy set released" {
		t.Errorf("with writers: %q", said)
	}
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, endErr: errors.New("no answer"), deleteErr: errShadowsGone}}}
	if said := makeShadowSet(f.opener, threeVols, "", quick()).release(); !strings.Contains(said, gone) || !strings.Contains(said, "no answer") {
		t.Errorf("the writers could not be told: %q", said)
	}
	no := errors.New("no writers here")
	f = &fakeVSS{t: t, plans: []fakeSession{{gatherErr: no}, {gatherErr: no}, {deleteErr: errShadowsGone}}}
	if set := makeShadowSet(f.opener, threeVols, "", quick()); set.writers {
		t.Fatal("this set was to be one without writers")
	} else if said := set.release(); !strings.Contains(said, gone) {
		t.Errorf("without writers: %q", said)
	}
}

// Switched off (the machine's setting, or tries that never ended): nothing
// is asked of Windows at all.
func TestShadowSetOff(t *testing.T) {
	f := &fakeVSS{t: t}
	set := makeShadowSet(f.opener, threeVols, "switched off for this machine (shadow_set=off)", quick())
	if set.note.Mode != ShadowVolumes || f.open != 0 || !strings.Contains(set.lines[0], "switched off for this machine") {
		t.Fatalf("%+v %v", set.note, set.lines)
	}
	// No volume to read from a shadow copy: nothing asked, nothing said.
	set = makeShadowSet(f.opener, nil, "", quick())
	if f.open != 0 || len(set.lines) != 0 || set.session != nil {
		t.Fatalf("no volumes: %+v", set)
	}
	// A build without a requester.
	set = makeShadowSet(nil, threeVols, "", quick())
	if set.note.Mode != ShadowVolumes {
		t.Fatalf("%+v", set.note)
	}
}

// A volume Windows does not take into the set stays out of it, is named,
// and gets a shadow copy of its own from the caller; the others are one set.
func TestShadowSetVolumeLeftOut(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters,
		addErr: map[string]error{threeVols[1].name: errors.New("shadow copies are not supported for this volume")}}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	n := set.note
	if n.Mode != ShadowWriters || !reflect.DeepEqual(n.Volumes, []string{"C:", "E:"}) || !reflect.DeepEqual(n.Apart, []string{"D:"}) {
		t.Fatalf("note: %+v", n)
	}
	if _, ok := set.of(threeVols[1].name); ok {
		t.Fatal("D: is not in the set")
	}
	if len(set.lines) != 2 || !strings.Contains(set.lines[0], "one shadow copy set of 2 volumes (C:, E:)") || !strings.Contains(set.lines[1], "volume D: is not taken into the shadow copy set") ||
		!strings.Contains(set.lines[1], "made at another time") {
		t.Fatalf("lines: %v", set.lines)
	}
	// None taken: no set.
	all := map[string]error{}
	for _, v := range threeVols {
		all[v.name] = errors.New("no")
	}
	f = &fakeVSS{t: t, plans: []fakeSession{{addErr: all}, {addErr: all}, {addErr: all}}}
	if set = makeShadowSet(f.opener, threeVols, "", quick()); set.note.Mode != ShadowVolumes || set.session != nil {
		t.Fatalf("%+v", set.note)
	}
}

// A set whose shadow copy has no device is of no use: it is deleted and the
// next step down is taken.
func TestShadowSetNoDevice(t *testing.T) {
	p := fakeSession{before: prepWriters, after: okWriters, noDevice: threeVols[2].name}
	f := &fakeVSS{t: t, plans: []fakeSession{p, p, {noDevice: threeVols[2].name}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	if set.note.Mode != ShadowVolumes || !strings.Contains(set.note.Why, "did not name the device of the shadow copy of E:") {
		t.Fatalf("%+v", set.note)
	}
	if strings.Count(calls(f), "delete") != 3 || strings.Count(calls(f), "close") != 3 {
		t.Fatalf("every set that was made is deleted and closed: %s", calls(f))
	}
}

// What release says when Windows refuses a part of it: the pass is over, so
// nothing fails, and the record has the reason.
func TestShadowSetReleaseErrors(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, endErr: errors.New("a writer did not answer"), deleteErr: errors.New("busy")}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	said := set.release()
	if !strings.Contains(said, "telling the writers that the copy is over: a writer did not answer") || !strings.Contains(said, "deleting the set: busy") || !strings.Contains(said, "Windows removes it when this program ends") {
		t.Fatal(said)
	}
	if !strings.HasSuffix(calls(f), "1:end | 1:delete | 1:close") {
		t.Fatal(calls(f))
	}
}

// The second try waits a moment: a writer busy with another backup is
// usually free then.
func TestShadowSetRetryWaits(t *testing.T) {
	f := &fakeVSS{t: t, plans: []fakeSession{{gatherErr: errors.New("busy")}, {before: prepWriters, after: okWriters}}}
	w := newFakeWait(false)
	set := makeShadowSet(f.opener, threeVols[:1], "", w.shadowWait)
	if w.waited() != shadowRetryWait || set.note.Mode != ShadowWriters {
		t.Fatalf("%s %+v", w.waited(), set.note)
	}
}

// The record of tries that never ended: two in a row by the same build
// stop the tries; another build starts from nothing; a try that ended
// leaves no record.
func TestShadowTryRecord(t *testing.T) {
	w, off := shadowTryBegin("", "hcimig 140")
	if w != "hcimig_140 1" || off != "" {
		t.Fatalf("%q %q", w, off)
	}
	w, off = shadowTryBegin(w, "hcimig 140")
	if w != "hcimig_140 2" || off != "" {
		t.Fatalf("%q %q", w, off)
	}
	w2, off := shadowTryBegin(w, "hcimig 140")
	if w2 != "" || !strings.Contains(off, "the last 2 tries") || !strings.Contains(off, "until hcimig is updated") {
		t.Fatalf("%q %q", w2, off)
	}
	// An update tries again.
	if w, off = shadowTryBegin(w, "hcimig 141"); w != "hcimig_141 1" || off != "" {
		t.Fatalf("%q %q", w, off)
	}
	// Rubbish in the file is no record.
	if w, off = shadowTryBegin("x y z", "b"); w != "b 1" || off != "" {
		t.Fatalf("%q %q", w, off)
	}
	if w, _ = shadowTryBegin("", ""); w != "unknown 1" {
		t.Fatalf("%q", w)
	}
}

func TestWriterWords(t *testing.T) {
	if s := writerWords(VSSWriter{Name: "X", State: 99}); s != "X (state 99)" {
		t.Fatal(s)
	}
	if writerFailed(VSSWriter{State: 5}) || !writerFailed(VSSWriter{State: 6}) || !writerFailed(VSSWriter{State: 1, Failed: "0x800423F4"}) || writerFailed(VSSWriter{State: 16}) {
		t.Fatal("which states count as failed")
	}
}

// Windows' own shadow copy provider is asked for by name: with none named, an
// array's or a leftover backup product's comes first. Only a volume that its
// own does not take goes to whichever Windows chooses, and that is said.
func TestShadowSetAsksForWindowsOwnProvider(t *testing.T) {
	const array = "{11111111-2222-3333-4444-555555555555}"
	for _, refusal := range []uint32{vssNotByThisProvider, vssProviderNotRegistered} {
		f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, other: array,
			msErr: map[string]error{threeVols[1].name: hrError("adding the volume to the set", refusal)}}}}
		set := makeShadowSet(f.opener, threeVols, "", quick())
		if set.note.Mode != ShadowWriters || len(set.note.Volumes) != 3 || len(set.note.Apart) != 0 || strings.Count(calls(f), "any provider") != 1 {
			t.Fatalf("%+v, calls %s", set.note, calls(f))
		}
		if l := strings.Join(set.lines, "\n"); strings.Count(l, "another provider") != 1 || !strings.Contains(l, "the shadow copy of D: was made by another provider") || !strings.Contains(l, array) {
			t.Fatal(l)
		}
	}
	// Any other refusal of a volume is not a matter of the provider.
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters,
		msErr: map[string]error{threeVols[1].name: hrError("adding the volume to the set", 0x80042317)}}}}
	if set := makeShadowSet(f.opener, threeVols, "", quick()); len(set.note.Apart) != 1 || strings.Contains(calls(f), "any provider") {
		t.Fatalf("%+v, calls %s", set.note, calls(f))
	}
}

// SQL Server 2008 R2 fails after the snapshot at every backup that names no
// components, with its data closed as it should be (Microsoft KB 4504103).
// Until 2026-12-24 the good set was deleted, every application was frozen a
// second time and the record warned of data as after a power cut.
func TestAWriterThatFailedOnlyAfterTheSnapshotDidItsPart(t *testing.T) {
	ws := func(state int, failed string) []VSSWriter {
		return []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 5}, {Name: "SqlServerWriter", Instance: "{B}", State: state, Failed: failed}}
	}
	prep := []VSSWriter{{Name: "System Writer", Instance: "{A}", State: 1}, {Name: "SqlServerWriter", Instance: "{B}", State: 1}}
	late := ws(11, "the writer failed for good, 0x800423F4")
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: late}}}
	set := makeShadowSet(f.opener, threeVols, "", quick())
	l := strings.Join(set.lines, "\n")
	if set.warn || set.note.Mode != ShadowWriters || len(set.note.Failed) != 0 || !reflect.DeepEqual(set.note.Writers, []string{"SqlServerWriter", "System Writer"}) {
		t.Fatalf("%+v", set.note)
	}
	if strings.Contains(l, "WARNING") || strings.Count(l, "It had closed its data for that moment") != 1 {
		t.Error(l)
	}
	for _, x := range []struct {
		what string
		p    fakeSession
	}{
		{"frozen, but not in time", fakeSession{before: prep, after: ws(9, "")}},
		{"failed at the thaw", fakeSession{before: prep, after: ws(10, "")}},
		{"another run than the one that prepared", fakeSession{before: []VSSWriter{prep[0], {Name: "SqlServerWriter", Instance: "{C}", State: 1}}, after: late}},
		{"its program is gone", fakeSession{before: prep, after: late, now: []string{"{A}"}}},
		{"it recovers inside the shadow copy", fakeSession{before: prep, after: late, recovers: []recovering{{Writer: "SqlServerWriter", Instance: "{b}", Files: []writerFile{{Path: `C:\x`, Spec: "*"}}}}}},
		{"whether it does is not known", fakeSession{before: prep, after: late, recoverErr: errors.New("no answer")}},
	} {
		f := &fakeVSS{t: t, plans: []fakeSession{x.p, x.p}}
		set := makeShadowSet(f.opener, threeVols, "", quick())
		if f.open != 2 || !set.warn || !strings.Contains(strings.Join(set.note.Failed, ";"), "SqlServerWriter") || strings.Contains(strings.Join(set.lines, ";"), "closed its data for that moment") {
			t.Errorf("%s: %d tries, %+v %q", x.what, f.open, set.note, set.lines)
		}
	}
}

// When the shadow copies were made is what decides which of a source's writes
// the new VM has: the first of them counts, and what Windows says of it only
// where it can be true.
func TestShadowCopiesSayWhenTheyWereMade(t *testing.T) {
	t0 := time.Now()
	at := func(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }
	for _, c := range []struct {
		what                string
		given, began, ended time.Time
		before, want        time.Time
	}{
		{"as Windows says", at(4), at(1), at(9), time.Time{}, at(4)},
		{"Windows does not say", time.Time{}, at(1), at(9), time.Time{}, at(1)},
		{"a clock of the provider's own", at(-3600), at(1), at(9), time.Time{}, at(1)},
		{"after the call ended", at(10), at(1), at(9), time.Time{}, at(1)},
		{"another one was first", at(4), at(1), at(9), at(2), at(2)},
		{"this one was first", at(4), at(1), at(9), at(6), at(4)},
	} {
		n := &ShadowNote{At: c.before}
		if n.madeAt(c.given, c.began, c.ended); !n.At.Equal(c.want) {
			t.Errorf("%s: %s after the beginning", c.what, n.At.Sub(t0))
		}
	}
}

// What must not write while volumes are read from different moments is stopped
// when one with a path is not in the set, and once. A shadow copy from before
// that is of no use then. A start-up volume without a letter has no room for one
// on many a machine, and holds nothing of the kind.
func TestVolumesReadApartFromTheSet(t *testing.T) {
	c, d, boot := shadowVol{name: `\\?\Volume{c}\`, label: "C:", path: true}, shadowVol{name: `\\?\Volume{d}\`, label: "D:", path: true}, shadowVol{name: `\\?\Volume{b}\`, label: `\\?\Volume{b}\`}
	set := &shadowSet{by: map[string]madeShadow{`\\?\volume{c}\`: {id: "1"}}}
	if !set.holds([]shadowVol{c, boot}) || !set.holds(nil) {
		t.Error("all that has a letter is in the set")
	}
	if set.holds([]shadowVol{c, d}) || (&shadowSet{}).holds([]shadowVol{c}) || (*shadowSet)(nil).holds([]shadowVol{c}) {
		t.Error("D: is not in the set, or there is none")
	}
	for _, x := range []struct {
		set        *shadowSet
		says, want error
	}{{&shadowSet{}, nil, nil}, {set, nil, errOpenAgain}, {set, errOpenStopped, errOpenStopped}} {
		n := 0
		o := &Options{Apart: func() error { n++; return x.says }}
		if err := o.notOneMoment(x.set); err != x.want || o.notOneMoment(x.set) != nil || n != 1 {
			t.Errorf("%v, want %v; called %d times", err, x.want, n)
		}
	}
}

// While a domain controller's directory service is stopped, Windows makes no set
// at all. Trying cost 10 s, with every service named for the final copy down.
func TestNoSetIsTriedWhileTheDirectoryIsStopped(t *testing.T) {
	refused := hrError("the shadow copy service did not start a backup session", 0x80042301)
	for _, c := range []struct {
		name, product string
		directory     int
		off, tried    bool
	}{
		{"a controller with its directory stopped", "LanmanNT", 0, false, false},
		{"a controller with its directory running", "LanmanNT", 1, false, true},
		{"a controller whose service manager says nothing", "LanmanNT", -1, false, true},
		{"a plain server with a stopped service of that name", "ServerNT", 0, false, true},
		{"switched off for the machine", "ServerNT", -1, true, false},
	} {
		f, w := &fakeVSS{t: t, plans: plansOf(3, fakeSession{openErr: refused})}, newFakeWait(true)
		set := makeShadowSet(f.opener, threeVols, noSetWhy(c.off, c.product, c.directory), w.shadowWait)
		if (f.open > 0) != c.tried || (w.waited() > 0) != c.tried || set.note.Mode != ShadowVolumes {
			t.Errorf("%s: %d sessions, waited %s, %+v", c.name, f.open, w.waited(), set.note)
		}
		if said := strings.Contains(set.note.Why, "directory service (NTDS) is stopped"); said != (c.name == "a controller with its directory stopped") {
			t.Errorf("%s: %q", c.name, set.note.Why)
		}
	}
}
