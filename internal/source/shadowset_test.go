package source

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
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
	openErr, gatherErr, startErr, prepareErr, doErr, endErr, deleteErr error
	addErr                                                             map[string]error
	before, after                                                      []VSSWriter // writer states before and after the snapshot
	statusErrAfter                                                     error
	noDevice                                                           string // a volume whose device Windows does not name
	// now: the runs that answer in a session of their own (WritersNow);
	// nil and no nowErr: every run of after.
	now    []string
	nowErr error
	// atEnd: what the writers say after End.
	atEnd []VSSWriter
}

type fakeSess struct {
	f       *fakeVSS
	n       int
	p       fakeSession
	writers bool
	did     bool
	ids     map[string]string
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
	return &fakeSess{f: f, n: n, p: p, writers: writers, ids: map[string]string{}}, nil
}

func (f *fakeVSS) say(n int, what string) { f.calls = append(f.calls, fmt.Sprintf("%d:%s", n+1, what)) }

func (s *fakeSess) GatherWriters() error {
	if !s.writers {
		s.f.t.Errorf("writers gathered in a session without writers")
	}
	s.f.say(s.n, "gather")
	return s.p.gatherErr
}
func (s *fakeSess) Start() error { s.f.say(s.n, "start"); return s.p.startErr }
func (s *fakeSess) Add(v string) (string, error) {
	s.f.say(s.n, "add "+v)
	if err := s.p.addErr[v]; err != nil {
		return "", err
	}
	id := fmt.Sprintf("{ID-%d-%s}", s.n+1, v)
	s.ids[id] = v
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
		s.did = true
	}
	return s.p.doErr
}
func (s *fakeSess) Device(id string) (string, error) {
	v := s.ids[id]
	if v == "" {
		return "", errors.New("no such shadow copy")
	}
	if v == s.p.noDevice {
		return "", nil
	}
	return `\\?\GLOBALROOT\Device\HarddiskVolumeShadowCopy-` + v, nil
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
	threeVols   = []shadowVol{{`\\?\Volume{c}\`, "C:"}, {`\\?\Volume{d}\`, "D:"}, {`\\?\Volume{e}\`, "E:"}}
)

func noWait(t *testing.T) {
	old := shadowRetryWait
	shadowRetryWait = 0
	t.Cleanup(func() { shadowRetryWait = old })
}

func calls(f *fakeVSS) string { return strings.Join(f.calls, " | ") }

// (a) One set of all volumes, with the writers, in the order a backup
// program follows: gather, start, add each volume, prepare, ask the
// writers, make the set, ask them again.
func TestShadowSetWithWriters(t *testing.T) {
	noWait(t)
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters}}}
	set := makeShadowSet(f.opener, threeVols, "")
	want := `1:open writers=true | 1:gather | 1:start | 1:add \\?\Volume{c}\ | 1:add \\?\Volume{d}\ | 1:add \\?\Volume{e}\ | 1:prepare | 1:status | 1:do | 1:status`
	if calls(f) != want {
		t.Fatalf("calls:\n got %s\nwant %s", calls(f), want)
	}
	n := set.note
	if n.Mode != ShadowWriters || !reflect.DeepEqual(n.Volumes, []string{"C:", "D:", "E:"}) || len(n.Failed) != 0 || len(n.Apart) != 0 ||
		!reflect.DeepEqual(n.Writers, []string{"SqlServerWriter", "System Writer"}) || n.Why != "" {
		t.Fatalf("note: %+v", n)
	}
	if set.warn || len(set.lines) != 1 || !strings.Contains(set.lines[0], "one shadow copy set of 3 volumes (C:, D:, E:), taken at one moment with the applications' writers: 2 writer(s) took part") ||
		!strings.Contains(set.lines[0], "backup type: copy") || !strings.Contains(set.lines[0], "no backup of theirs was made") {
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
func TestShadowSetSecondTry(t *testing.T) {
	noWait(t)
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: prepWriters, after: sqlFailed},
		{before: prepWriters, after: okWriters},
	}}
	set := makeShadowSet(f.opener, threeVols, "")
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
	noWait(t)
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: prepWriters, after: sqlFailed},
		{before: prepWriters, after: sqlFailed},
	}}
	set := makeShadowSet(f.opener, threeVols, "")
	n := set.note
	if n.Mode != ShadowWriters || len(n.Failed) != 1 || !strings.Contains(n.Failed[0], "SqlServerWriter (failed at the freeze: the writer did not finish between freeze and thaw in time") ||
		!reflect.DeepEqual(n.Writers, []string{"System Writer"}) || len(n.Volumes) != 3 {
		t.Fatalf("note: %+v", n)
	}
	if !set.warn || !strings.HasPrefix(set.lines[0], "WARNING: one shadow copy set of 3 volumes") || !strings.Contains(set.lines[0], "NOT all of them did their part") ||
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
	noWait(t)
	bad := []VSSWriter{{Name: "SqlServerWriter", State: 7}}
	f := &fakeVSS{t: t, plans: []fakeSession{
		{before: bad},
		{before: prepWriters, after: okWriters},
	}}
	set := makeShadowSet(f.opener, threeVols, "")
	if set.note.Mode != ShadowWriters || strings.Contains(calls(f), "1:do") || !strings.Contains(calls(f), "1:status | 1:close") {
		t.Fatalf("%+v\n%s", set.note, calls(f))
	}
}

// (b) The writers cannot be gathered, twice: one set of all volumes without
// writers, still one moment, and the record says what that is.
func TestShadowSetWithoutWriters(t *testing.T) {
	noWait(t)
	gone := errors.New("the writers' infrastructure does not work")
	f := &fakeVSS{t: t, plans: []fakeSession{{gatherErr: gone}, {gatherErr: gone}, {}}}
	set := makeShadowSet(f.opener, threeVols, "")
	n := set.note
	if n.Mode != ShadowSet || len(n.Volumes) != 3 || len(n.Writers) != 0 || !strings.Contains(n.Why, "could not be gathered") || !strings.Contains(n.Why, "(twice)") {
		t.Fatalf("note: %+v", n)
	}
	want := `1:open writers=true | 1:gather | 1:close | 2:open writers=true | 2:gather | 2:close | 3:open writers=false | 3:start | 3:add \\?\Volume{c}\ | 3:add \\?\Volume{d}\ | 3:add \\?\Volume{e}\ | 3:do`
	if calls(f) != want {
		t.Fatalf("calls:\n got %s\nwant %s", calls(f), want)
	}
	if !set.warn || !strings.Contains(set.lines[0], "WITHOUT the applications' writers") || !strings.Contains(set.lines[0], "as it was at that one moment, as after a power cut") ||
		!strings.Contains(set.lines[0], "Services to stop before the final copy") {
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
	noWait(t)
	late := errors.New("the writes could not be held in time")
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, doErr: late}, {before: prepWriters, doErr: late}, {}}}
	set := makeShadowSet(f.opener, threeVols, "")
	if set.note.Mode != ShadowSet || !strings.Contains(set.note.Why, "the shadow copy set was not made: the writes could not be held in time (twice)") {
		t.Fatalf("note: %+v", set.note)
	}
}

// (c) No set at all (here: Windows refuses the session, as for a 32-bit
// program on a 64-bit Windows): no session is kept, the caller makes a
// shadow copy per volume, and the record says the volumes are seconds apart
// and what that means.
func TestShadowSetNone(t *testing.T) {
	noWait(t)
	var no error = &errNoSession{errors.New("this is the 32-bit hcimig on a 64-bit Windows")}
	f := &fakeVSS{t: t, plans: []fakeSession{{openErr: no}, {openErr: no}, {openErr: no}}}
	set := makeShadowSet(f.opener, threeVols, "")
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
	if !set.warn || !strings.Contains(set.lines[0], "each of the 3 volumes gets a shadow copy of its own, one after the other") || !strings.Contains(set.lines[0], "SECONDS APART") ||
		!strings.Contains(set.lines[0], "a database with its log on another drive") {
		t.Fatalf("lines: %v", set.lines)
	}
	if set.release() != "" {
		t.Fatal("nothing to release")
	}
	// One volume: nothing can be apart; only the writers are missing.
	f = &fakeVSS{t: t, plans: []fakeSession{{openErr: no}, {openErr: no}, {openErr: no}}}
	set = makeShadowSet(f.opener, threeVols[:1], "")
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
	old := shadowRetryWait
	shadowRetryWait = 20 * time.Millisecond
	defer func() { shadowRetryWait = old }()
	busy := errors.New("the shadow copy service did not start a backup session: the shadow copy service was not in the state for this step (0x80042301)")
	f := &fakeVSS{t: t, plans: []fakeSession{{openErr: busy}, {before: prepWriters, after: okWriters}}}
	t0 := time.Now()
	set := makeShadowSet(f.opener, threeVols, "")
	if f.open != 2 || set.note.Mode != ShadowWriters || !strings.Contains(set.note.Why, "second try") || !strings.Contains(set.note.Why, "0x80042301") {
		t.Fatalf("%d sessions, note %+v", f.open, set.note)
	}
	if time.Since(t0) < 20*time.Millisecond {
		t.Fatal("the second try did not wait")
	}
	// Refused twice: the set without writers is still tried.
	f = &fakeVSS{t: t, plans: []fakeSession{{openErr: busy}, {openErr: busy}, {}}}
	set = makeShadowSet(f.opener, threeVols, "")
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
	noWait(t)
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
		set := makeShadowSet(f.opener, threeVols, "")
		n := set.note
		if n.Mode != ShadowWriters || len(n.Failed) != 1 || !strings.Contains(n.Failed[0], c.words) || !reflect.DeepEqual(n.Writers, []string{"System Writer"}) {
			t.Fatalf("%s: note %+v", c.name, n)
		}
		if !strings.Contains(calls(f), "1:do | 1:status | 1:delete | 1:close") {
			t.Fatalf("%s: the first try must be given up: %s", c.name, calls(f))
		}
		if !set.warn || !strings.Contains(set.lines[0], "NOT all of them did their part") || !strings.Contains(set.lines[0], "as after a power cut") ||
			strings.Contains(set.lines[0], "closed as for a backup") {
			t.Fatalf("%s: lines %v", c.name, set.lines)
		}
	}
	// The same run, waiting for the end of the backup or stable: took part.
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: []VSSWriter{{Name: "System Writer", Instance: "{a}", State: 5}, {Name: "SqlServerWriter", Instance: "{S1}", State: 1}}}}}
	set := makeShadowSet(f.opener, threeVols, "")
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
	noWait(t)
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
	set := makeShadowSet(f.opener, threeVols, "")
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
	if !set.warn || !strings.HasPrefix(set.lines[0], "WARNING: ") || !strings.Contains(set.lines[0], "NOT all of them did their part: SqlServerWriter (failed at the first try") ||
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
	set = makeShadowSet(f.opener, threeVols, "")
	n = set.note
	if len(n.Failed) != 1 || n.Failed[0] != "SqlServerWriter"+writerGoneWords || !reflect.DeepEqual(n.Writers, []string{"System Writer"}) ||
		!set.warn || !strings.Contains(set.lines[0], "NOT all of them did their part") || strings.Contains(calls(f), "2:delete") {
		t.Fatalf("note %+v lines %v calls %s", n, set.lines, calls(f))
	}
	// The question fails: said, not a failure of the copy.
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: cached, nowErr: errors.New("the writers identifying themselves: not finished after 1m0s; given up")}}}
	set = makeShadowSet(f.opener, threeVols, "")
	if f.open != 1 || len(set.note.Failed) != 0 || len(set.note.Writers) != 2 || len(set.lines) != 2 ||
		!strings.Contains(set.lines[1], "could not be confirmed (the writers identifying themselves: not finished after 1m0s; given up)") {
		t.Fatalf("note %+v lines %v", set.note, set.lines)
	}
	// An empty answer is no answer.
	f = &fakeVSS{t: t, plans: []fakeSession{{before: prep, after: cached, now: []string{}}}}
	if set = makeShadowSet(f.opener, threeVols, ""); len(set.note.Failed) != 0 || len(set.lines) != 2 || !strings.Contains(set.lines[1], "named no writer") {
		t.Fatalf("note %+v lines %v", set.note, set.lines)
	}
}

// I4 of release 141: after the abort 9 of 12 writers stayed "[5] Waiting
// for completion". They are asked once more at the end and the record says
// what they said, and why they stay so.
func TestShadowSetEndSaysTheWriters(t *testing.T) {
	noWait(t)
	end := []VSSWriter{{Name: "NTDS", State: 5}, {Name: "System Writer", State: 5}, {Name: "Task Scheduler Writer", State: 1}}
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, atEnd: end}}}
	set := makeShadowSet(f.opener, threeVols, "")
	said := set.release()
	if !strings.HasPrefix(said, "shadow copy set released. The writers at the end of the copy: 1 stable (Task Scheduler Writer); 2 waiting for the end of the backup (NTDS, System Writer)") ||
		!strings.Contains(said, `"[5] Waiting for completion") stay so until the next backup session`) {
		t.Fatal(said)
	}
	if line := endWritersLine(nil); line != "" {
		t.Fatal(line)
	}
}

// Switched off (the machine's setting, or tries that never ended): nothing
// is asked of Windows at all.
func TestShadowSetOff(t *testing.T) {
	f := &fakeVSS{t: t}
	set := makeShadowSet(f.opener, threeVols, "switched off for this machine (shadow_set=off)")
	if set.note.Mode != ShadowVolumes || f.open != 0 || !strings.Contains(set.lines[0], "switched off for this machine") {
		t.Fatalf("%+v %v", set.note, set.lines)
	}
	// No volume to read from a shadow copy: nothing asked, nothing said.
	set = makeShadowSet(f.opener, nil, "")
	if f.open != 0 || len(set.lines) != 0 || set.session != nil {
		t.Fatalf("no volumes: %+v", set)
	}
	// A build without a requester.
	set = makeShadowSet(nil, threeVols, "")
	if set.note.Mode != ShadowVolumes {
		t.Fatalf("%+v", set.note)
	}
}

// A volume Windows does not take into the set stays out of it, is named,
// and gets a shadow copy of its own from the caller; the others are one set.
func TestShadowSetVolumeLeftOut(t *testing.T) {
	noWait(t)
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters,
		addErr: map[string]error{threeVols[1].name: errors.New("shadow copies are not supported for this volume")}}}}
	set := makeShadowSet(f.opener, threeVols, "")
	n := set.note
	if n.Mode != ShadowWriters || !reflect.DeepEqual(n.Volumes, []string{"C:", "E:"}) || !reflect.DeepEqual(n.Apart, []string{"D:"}) {
		t.Fatalf("note: %+v", n)
	}
	if _, ok := set.of(threeVols[1].name); ok {
		t.Fatal("D: is not in the set")
	}
	if len(set.lines) != 2 || !strings.Contains(set.lines[0], "one shadow copy set of 2 volumes (C:, E:)") || !strings.Contains(set.lines[1], "volume D: is not taken into the shadow copy set") ||
		!strings.Contains(set.lines[1], "a moment of its own") {
		t.Fatalf("lines: %v", set.lines)
	}
	// None taken: no set.
	all := map[string]error{}
	for _, v := range threeVols {
		all[v.name] = errors.New("no")
	}
	f = &fakeVSS{t: t, plans: []fakeSession{{addErr: all}, {addErr: all}, {addErr: all}}}
	if set = makeShadowSet(f.opener, threeVols, ""); set.note.Mode != ShadowVolumes || set.session != nil {
		t.Fatalf("%+v", set.note)
	}
}

// A set whose shadow copy has no device is of no use: it is deleted and the
// next step down is taken.
func TestShadowSetNoDevice(t *testing.T) {
	noWait(t)
	p := fakeSession{before: prepWriters, after: okWriters, noDevice: threeVols[2].name}
	f := &fakeVSS{t: t, plans: []fakeSession{p, p, {noDevice: threeVols[2].name}}}
	set := makeShadowSet(f.opener, threeVols, "")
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
	noWait(t)
	f := &fakeVSS{t: t, plans: []fakeSession{{before: prepWriters, after: okWriters, endErr: errors.New("a writer did not answer"), deleteErr: errors.New("busy")}}}
	set := makeShadowSet(f.opener, threeVols, "")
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
	old := shadowRetryWait
	shadowRetryWait = 30 * time.Millisecond
	defer func() { shadowRetryWait = old }()
	f := &fakeVSS{t: t, plans: []fakeSession{{gatherErr: errors.New("busy")}, {before: prepWriters, after: okWriters}}}
	t0 := time.Now()
	set := makeShadowSet(f.opener, threeVols[:1], "")
	if time.Since(t0) < 30*time.Millisecond || set.note.Mode != ShadowWriters {
		t.Fatalf("%s %+v", time.Since(t0), set.note)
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
