package main

import (
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// fakeSvc is a machine's services: which run, which depend on which, and
// which refuse to stop or start.
type fakeSvc struct {
	running  map[string]bool
	deps     map[string][]string // service -> the services that depend on it
	noStop   map[string]bool
	noStart  map[string]bool
	lookFail map[string]bool
	shown    map[string]string // what the Services window displays -> the service
	calls    []string
	looks    int
	atRuns   func()
}

// stopServicesFor stops them before a copy reads.
func stopServicesFor(lt *trace.Logger, ctl svcControl, st svcStore, job string, names []string, budget time.Duration, halt func() bool) ([]string, error) {
	return stopServices(lt, ctl, st, job, names, budget, halt, true)
}

func newFakeSvc(running ...string) *fakeSvc {
	f := &fakeSvc{running: map[string]bool{}, deps: map[string][]string{}, noStop: map[string]bool{}, noStart: map[string]bool{}, lookFail: map[string]bool{}}
	for _, n := range running {
		f.running[n] = true
	}
	return f
}

func (f *fakeSvc) key(name string) (string, bool) {
	for k := range f.running {
		if strings.EqualFold(k, name) {
			return k, true
		}
	}
	return "", false
}

func (f *fakeSvc) Look(name string) (svcState, error) {
	f.looks++
	if f.lookFail[name] {
		return svcState{}, errors.New("no answer from Windows within 1m0s")
	}
	k, ok := f.key(name)
	if !ok {
		k, ok = f.shown[name]
	}
	if !ok {
		return svcState{}, nil
	}
	s := svcState{Found: true, Name: k, State: "Stopped"}
	if f.running[k] {
		s.State, s.Running = "Running", true
	}
	for _, d := range f.deps[k] {
		if f.running[d] {
			s.Deps = append(s.Deps, d)
		}
	}
	return s, nil
}

func (f *fakeSvc) Runs(name string) (bool, error) {
	if f.atRuns != nil {
		f.atRuns()
	}
	if f.lookFail[name] {
		return false, errors.New("no answer from Windows within 1m0s")
	}
	k, ok := f.key(name)
	return ok && f.running[k], nil
}

func (f *fakeSvc) Stop(name string, wait time.Duration) error {
	f.calls = append(f.calls, "stop "+name)
	if f.noStop[name] {
		return errors.New("Time out has expired and the operation has not been completed.")
	}
	f.running[name] = false
	return nil
}

func (f *fakeSvc) Start(name string, wait time.Duration) error {
	f.calls = append(f.calls, "start "+name)
	if f.noStart[name] {
		return errors.New("the service did not start")
	}
	f.running[name] = true
	return nil
}

type memStore struct {
	rec     *svcRecord
	saves   int
	failAt  int // the save of this number fails (0: none)
	cleared int
}

func (s *memStore) load() (*svcRecord, error) {
	if s.rec == nil {
		return nil, nil
	}
	c := *s.rec
	c.Stopped = append([]string(nil), s.rec.Stopped...)
	return &c, nil
}

func (s *memStore) save(r *svcRecord) error {
	s.saves++
	if s.failAt == s.saves {
		return errors.New("disk full")
	}
	c := *r
	c.Stopped = append([]string(nil), r.Stopped...)
	s.rec = &c
	return nil
}

func (s *memStore) clear() error { s.rec = nil; s.cleared++; return nil }

func svcLog() *trace.Logger {
	return trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard}).With("job1", 3)
}

// The chosen services are stopped in the order given, each after the
// running services that depend on it, and the record on the machine holds
// each as soon as it is stopped.
func TestServicesStoppedWithTheirDependents(t *testing.T) {
	f := newFakeSvc("MSSQLSERVER", "SQLSERVERAGENT", "W3SVC", "Spooler")
	f.running["ReportServer"] = false
	f.deps["MSSQLSERVER"] = []string{"SQLSERVERAGENT", "ReportServer"}
	st := &memStore{}
	got, err := stopServicesFor(svcLog(), f, st, "job1", []string{"mssqlserver", "W3SVC"}, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"SQLSERVERAGENT", "MSSQLSERVER", "W3SVC"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("stopped %v, want %v", got, want)
	}
	if !reflect.DeepEqual(f.calls, []string{"stop SQLSERVERAGENT", "stop MSSQLSERVER", "stop W3SVC"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if f.running["Spooler"] != true {
		t.Fatal("a service nobody chose was stopped")
	}
	if o := strings.Join(startOrder(got), " "); o != "W3SVC MSSQLSERVER SQLSERVERAGENT" { // the new VM's first start
		t.Fatalf("start order %q", o)
	}
	if st.rec == nil || !reflect.DeepEqual(st.rec.Stopped, want) || st.rec.Job != "job1" || st.saves != 3 {
		t.Fatalf("record %+v after %d saves", st.rec, st.saves)
	}
	// The cutover did not happen: started again, last stopped first, and the
	// record is gone. A service that was not running before stays so.
	f.calls = nil
	word := startServicesBack(svcLog(), f, st, "job1", "the cutover did not happen")
	if word == nil || !word.Back || !reflect.DeepEqual(word.Started, []string{"W3SVC", "MSSQLSERVER", "SQLSERVERAGENT"}) || word.Failed != nil {
		t.Fatalf("the word for the manager: %+v", word)
	}
	if !reflect.DeepEqual(f.calls, []string{"start W3SVC", "start MSSQLSERVER", "start SQLSERVERAGENT"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if st.rec != nil || f.running["ReportServer"] {
		t.Fatalf("record %+v, ReportServer running %v", st.rec, f.running["ReportServer"])
	}
	// Asked again: nothing to do.
	if startServicesBack(svcLog(), f, st, "job1", "again") != nil {
		t.Fatal("started twice")
	}
}

// A service that was not running is left alone: not stopped, not in the
// record, and so not started later.
func TestServiceNotRunningIsLeftAlone(t *testing.T) {
	f := newFakeSvc("W3SVC")
	f.running["MSSQLSERVER"] = false
	st := &memStore{}
	got, err := stopServicesFor(svcLog(), f, st, "job1", []string{"MSSQLSERVER"}, time.Minute, nil)
	if err != nil || len(got) != 0 || len(f.calls) != 0 || st.rec != nil {
		t.Fatalf("stopped %v, err %v, calls %v, record %+v", got, err, f.calls, st.rec)
	}
}

// One of them cannot be stopped: the final copy is not made, and what was
// stopped before it runs again.
func TestServiceThatWillNotStopEndsTheFinalCopy(t *testing.T) {
	f := newFakeSvc("MSSQLSERVER", "SQLSERVERAGENT", "BigApp")
	f.deps["MSSQLSERVER"] = []string{"SQLSERVERAGENT"}
	f.noStop["BigApp"] = true
	st := &memStore{}
	_, err := stopServicesFor(svcLog(), f, st, "job1", []string{"MSSQLSERVER", "BigApp"}, time.Minute, nil)
	if err == nil || !strings.Contains(err.Error(), "BigApp could not be stopped") || !strings.Contains(err.Error(), "The final copy is not made") ||
		!strings.Contains(err.Error(), "Started again: MSSQLSERVER, SQLSERVERAGENT") {
		t.Fatalf("error %v", err)
	}
	if !f.running["MSSQLSERVER"] || !f.running["SQLSERVERAGENT"] || st.rec != nil {
		t.Fatalf("left stopped: %v, record %+v", f.running, st.rec)
	}
}

// A name this machine does not have: nothing is copied, and what was
// stopped runs again. A name that is no name: nothing is even tried.
func TestServiceUnknownEndsTheFinalCopy(t *testing.T) {
	f := newFakeSvc("W3SVC")
	st := &memStore{}
	_, err := stopServicesFor(svcLog(), f, st, "job1", []string{"W3SVC", "NoSuch"}, time.Minute, nil)
	if err == nil || !strings.Contains(err.Error(), `no service called "NoSuch"`) || !f.running["W3SVC"] || st.rec != nil {
		t.Fatalf("error %v, W3SVC running %v, record %+v", err, f.running["W3SVC"], st.rec)
	}
	f.calls = nil
	_, err = stopServicesFor(svcLog(), f, st, "job1", []string{"W3SVC", "x'; Stop-Computer; '"}, time.Minute, nil)
	if err == nil || len(f.calls) != 0 || !strings.Contains(err.Error(), "The final copy is not made") && !strings.Contains(err.Error(), "the final copy is not made") {
		t.Fatalf("error %v, calls %v", err, f.calls)
	}
}

// What is stopped cannot be written down: it is not stopped, the final copy
// is not made, and what was stopped before runs again.
func TestServiceNotStoppedWithoutTheRecord(t *testing.T) {
	f := newFakeSvc("A", "B")
	st := &memStore{failAt: 2}
	_, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil)
	if err == nil || !strings.Contains(err.Error(), "could not be written down") {
		t.Fatalf("error %v", err)
	}
	if !f.running["A"] || !f.running["B"] || !reflect.DeepEqual(f.calls, []string{"stop A", "start A"}) || st.rec != nil {
		t.Fatalf("running %v, calls %v, record %+v", f.running, f.calls, st.rec)
	}
}

// diesAt ends the program in the moment one service is being stopped: what
// the record on the disk says then is all the next start has.
type diesAt struct {
	*fakeSvc
	st   *memStore
	seen *svcRecord
}

func (d *diesAt) Stop(name string, wait time.Duration) error {
	if name == "B" {
		d.seen, _ = d.st.load()
	}
	return d.fakeSvc.Stop(name, wait)
}

// A service is on the record before it is stopped, with the word that the
// final copy has not ended: an agent killed at any moment leaves nothing
// stopped that its next start does not know.
func TestServiceIsOnTheRecordBeforeItIsStopped(t *testing.T) {
	st := &memStore{}
	d := &diesAt{fakeSvc: newFakeSvc("A", "B"), st: st}
	if _, err := stopServicesFor(svcLog(), d, st, "job1", []string{"A", "B"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if d.seen == nil || !reflect.DeepEqual(d.seen.Stopped, []string{"A", "B"}) || d.seen.Stage != svcInFinal {
		t.Fatalf("while B was being stopped the record said %+v", d.seen)
	}
}

// lateStop: the stop of one service takes longer than anybody waits; it ends
// after that.
type lateStop struct{ *fakeSvc }

func (l lateStop) Stop(name string, wait time.Duration) error {
	l.fakeSvc.Stop(name, wait)
	return errors.New("Time out has expired and the operation has not been completed.")
}

// Such a service has to be started again too.
func TestServiceLateWithItsStopComesBack(t *testing.T) {
	f := newFakeSvc("Slow")
	st := &memStore{}
	_, err := stopServicesFor(svcLog(), lateStop{f}, st, "job1", []string{"Slow"}, time.Minute, nil)
	if err == nil || !f.running["Slow"] || st.rec != nil {
		t.Fatalf("error %v, running %v, record %+v", err, f.running, st.rec)
	}
}

// Whether what is stopped comes back without an order.
func TestServicesOverdue(t *testing.T) {
	at := time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC)
	rec := func(stage string, alone int) *svcRecord {
		return &svcRecord{Job: "j", Stopped: []string{"A"}, Stage: stage, Copied: &at, AloneS: alone}
	}
	for _, c := range []struct {
		what    string
		rec     *svcRecord
		contact time.Duration // after the copy
		now     time.Duration
		want    bool
	}{
		{"the manager gone since the copy", rec(svcCopied, 900), -time.Hour, 16 * time.Minute, true},
		{"not that long yet", rec(svcCopied, 900), -time.Hour, 14 * time.Minute, false},
		{"heard five minutes ago", rec(svcCopied, 900), 3 * time.Hour, 3*time.Hour + 5*time.Minute, false},
		{"gone in a cutover that waits", rec(svcCopied, 900), 3 * time.Hour, 3*time.Hour + 16*time.Minute, true},
		{"the new VM took over", rec(svcKept, 900), -time.Hour, 24 * time.Hour, false},
		{"a manager that never tells", rec(svcCopied, 0), -time.Hour, 24 * time.Hour, false},
		{"the record of an older release", rec("", 0), -time.Hour, 24 * time.Hour, false},
		{"nothing stopped", nil, -time.Hour, 24 * time.Hour, false},
	} {
		if got := c.rec.overdue(at.Add(c.now), at.Add(c.contact)) != ""; got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

// The final copy ended well: the record says so, and a service that
// something started meanwhile is named. The word that the new VM took over
// ends every start without an order; an order still starts them.
func TestServicesAfterAGoodFinalCopy(t *testing.T) {
	f := newFakeSvc("A", "B")
	st := &memStore{}
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	f.running["B"] = true // a cluster manager
	now := time.Now()
	again, err := finalCopyWell(f, st, "job1", 15*time.Minute, now)
	if err != nil || !reflect.DeepEqual(again, []string{"B"}) || st.rec.Stage != svcCopied || st.rec.AloneS != 900 || !st.rec.Copied.Equal(now) {
		t.Fatalf("again %v, err %v, record %+v", again, err, st.rec)
	}
	if kept, err := keepServices(st, "other"); kept != nil || err != nil || st.rec.Stage != svcCopied {
		t.Fatalf("another job's word was taken: %v %v", kept, err)
	}
	if kept, err := keepServices(st, "job1"); err != nil || len(kept) != 2 || st.rec.overdue(now.Add(time.Hour), now) != "" {
		t.Fatalf("kept %v, err %v, record %+v", kept, err, st.rec)
	}
	if startServicesBack(svcLog(), f, st, "job1", "going back to the source") == nil || !f.running["A"] {
		t.Fatal("an order no longer starts them")
	}
}

// The same cutover tried again with its services still stopped: the record
// says "in the final copy" again.
func TestServicesStageOfASecondTry(t *testing.T) {
	f := newFakeSvc("A")
	st := &memStore{}
	stopServicesFor(svcLog(), f, st, "job1", []string{"A"}, time.Minute, nil)
	finalCopyWell(f, st, "job1", time.Minute, time.Now())
	f.running["B"] = true
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil); err != nil || st.rec.Stage != svcInFinal || st.rec.Copied != nil {
		t.Fatalf("err %v, record %+v", err, st.rec)
	}
}

// systemd opens a socket only while its service does not run.
func TestSocketsStartFirst(t *testing.T) {
	got := startOrder([]string{"docker.socket", "app.service", "docker.service"})
	if !reflect.DeepEqual(got, []string{"docker.socket", "docker.service", "app.service"}) {
		t.Fatal(got)
	}
}

// The time for all of them is up: the next one is not stopped any more.
func TestServiceStopBudget(t *testing.T) {
	f := newFakeSvc("A")
	st := &memStore{}
	_, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A"}, time.Second, nil)
	if err == nil || !strings.Contains(err.Error(), "took longer than") || len(f.calls) != 0 {
		t.Fatalf("error %v, calls %v", err, f.calls)
	}
}

// W8 of the lab (2026-12-11): a stop of the copy while the services were
// being stopped went on stopping the rest for 4 s. Now no service is
// stopped after the stop, and what was stopped runs again.
func TestServicesStopEndsBetweenServices(t *testing.T) {
	f := newFakeSvc("A", "B", "C")
	st := &memStore{}
	asked := false
	halt := func() bool { return asked }
	// The stop is asked once A is stopped.
	ctl := &haltAfter{fakeSvc: f, after: "A", flag: &asked}
	_, err := stopServicesFor(svcLog(), ctl, st, "job1", []string{"A", "B", "C"}, time.Minute, halt)
	if err == nil || !strings.Contains(err.Error(), "stopped by the operator before B was stopped") {
		t.Fatalf("error %v", err)
	}
	if !reflect.DeepEqual(f.calls, []string{"stop A", "start A"}) || !f.running["A"] || !f.running["B"] || !f.running["C"] || st.rec != nil {
		t.Fatalf("calls %v, running %v, record %+v", f.calls, f.running, st.rec)
	}
}

// haltAfter asks for the stop right after one service was stopped.
type haltAfter struct {
	*fakeSvc
	after string
	flag  *bool
}

func (h *haltAfter) Stop(name string, wait time.Duration) error {
	err := h.fakeSvc.Stop(name, wait)
	if name == h.after {
		*h.flag = true
	}
	return err
}

// A second try of the same cutover (the copy failed on the network and is
// tried again): what the first try stopped is still in the record and is
// started again with the rest.
func TestServicesSecondTryKeepsTheRecord(t *testing.T) {
	f := newFakeSvc("A", "B")
	st := &memStore{}
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	got, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil)
	if err != nil || !reflect.DeepEqual(got, []string{"A", "B"}) {
		t.Fatalf("stopped %v, err %v", got, err)
	}
	startServicesBack(svcLog(), f, st, "job1", "the cutover did not happen")
	if !f.running["A"] || !f.running["B"] {
		t.Fatalf("running %v", f.running)
	}
}

// What was stopped for another migration of this machine (one that was cut
// over: its services stay stopped on the old machine) is not started by an
// order of this one, and is not taken into this one's record.
func TestServicesOfAnotherMigrationAreLeftAlone(t *testing.T) {
	f := newFakeSvc("A", "B")
	st := &memStore{}
	if _, err := stopServicesFor(svcLog(), f, st, "old-job", []string{"A"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	if startServicesBack(svcLog(), f, st, "job1", "another copy was ordered") != nil || f.running["A"] {
		t.Fatal("started what another migration stopped")
	}
	got, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil)
	if err != nil || !reflect.DeepEqual(got, []string{"B"}) {
		t.Fatalf("stopped %v, err %v", got, err)
	}
	startServicesBack(svcLog(), f, st, "job1", "the cutover did not happen")
	if f.running["A"] || !f.running["B"] {
		t.Fatalf("running %v", f.running)
	}
}

// A service that does not start stays in the record, so that a later order
// tries again; one somebody started meanwhile is not started twice.
func TestServiceThatDoesNotStartStaysInTheRecord(t *testing.T) {
	f := newFakeSvc("A", "B", "C")
	st := &memStore{}
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B", "C"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	f.noStart["B"] = true
	f.running["C"] = true // by hand
	f.calls = nil
	startServicesBack(svcLog(), f, st, "job1", "the cutover did not happen")
	if !reflect.DeepEqual(f.calls, []string{"start B", "start A"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if st.rec == nil || !reflect.DeepEqual(st.rec.Stopped, []string{"B"}) {
		t.Fatalf("record %+v", st.rec)
	}
	f.noStart["B"] = false
	startServicesBack(svcLog(), f, st, "job1", "again")
	if !f.running["B"] || st.rec != nil {
		t.Fatalf("B running %v, record %+v", f.running["B"], st.rec)
	}
}

// The record is a file that outlives this program.
func TestServiceRecordFile(t *testing.T) {
	st := svcFile{filepath.Join(t.TempDir(), "hcimig", "stopped-services.json")}
	if r, err := st.load(); r != nil || err != nil {
		t.Fatalf("no file: %+v %v", r, err)
	}
	f := newFakeSvc("A", "B")
	if _, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil); err != nil {
		t.Fatal(err)
	}
	// Another run of the program, with nothing in memory.
	again := svcFile{st.path}
	r, err := again.load()
	if err != nil || r == nil || !reflect.DeepEqual(r.Stopped, []string{"A", "B"}) || r.Job != "job1" {
		t.Fatalf("record %+v, %v", r, err)
	}
	if startServicesBack(svcLog(), f, again, "job1", "after a restart") == nil || !f.running["A"] || !f.running["B"] {
		t.Fatalf("running %v", f.running)
	}
	if r, _ := again.load(); r != nil {
		t.Fatalf("record left: %+v", r)
	}
	if err := again.clear(); err != nil {
		t.Fatal(err)
	}
}

// What Windows answers, read.
func TestServiceAnswersRead(t *testing.T) {
	s, err := parseSvcLook("NAME|MSSQLSERVER\r\nSTATE|Running\r\nDEP|SQLSERVERAGENT\r\nDEP|\r\nEND|\r\n")
	if err != nil || !s.Found || s.Name != "MSSQLSERVER" || !s.Running || !reflect.DeepEqual(s.Deps, []string{"SQLSERVERAGENT"}) {
		t.Fatalf("%+v %v", s, err)
	}
	s, err = parseSvcLook("NAME|W3SVC\nSTATE|Stopped\nEND|\n")
	if err != nil || !s.Found || s.Running {
		t.Fatalf("%+v %v", s, err)
	}
	if s, err = parseSvcLook("NONE|\n"); err != nil || s.Found {
		t.Fatalf("%+v %v", s, err)
	}
	// Cut short (PowerShell died): not taken for "no dependents".
	if _, err = parseSvcLook("NAME|W3SVC\nSTATE|Running\n"); err == nil {
		t.Fatal("an answer without its end was taken")
	}
	if _, err = parseSvcLook("some error text"); err == nil {
		t.Fatal("no answer was taken")
	}
	if err := parseSvcDone("OK|\r\n", nil); err != nil {
		t.Fatal(err)
	}
	if err := parseSvcDone("ERR|Time out has expired\r\n", errors.New("exit status 3")); err == nil || err.Error() != "Time out has expired" {
		t.Fatalf("%v", err)
	}
	if err := parseSvcDone("", errors.New("exit status 1")); err == nil {
		t.Fatal("no answer was taken for done")
	}
}

// The scripts get a name only when it is one, and the name as it is.
func TestServiceScriptsTakeOnlyNames(t *testing.T) {
	var ran []string
	w := winServices{run: func(script string, limit time.Duration) (string, error) {
		ran = append(ran, script)
		return "OK|\nNAME|A\nSTATE|Running\nEND|\n", nil
	}}
	for _, bad := range []string{"", " a", "a ", "a,b", "a'b", "a;b", "a`b", "$(x)'", "a*", "a[b]", "a\nb", strings.Repeat("a", 201)} {
		if _, err := w.Look(bad); err == nil {
			t.Errorf("Look took %q", bad)
		}
		if err := w.Stop(bad, time.Second); err == nil {
			t.Errorf("Stop took %q", bad)
		}
		if err := w.Start(bad, time.Second); err == nil {
			t.Errorf("Start took %q", bad)
		}
	}
	if len(ran) != 0 {
		t.Fatalf("a script ran for a bad name: %v", ran)
	}
	if err := w.Stop("MSSQL$PAYROLL", 90*time.Second); err != nil {
		t.Fatal(err)
	}
	if len(ran) != 1 || !strings.Contains(ran[0], "Get-Service -Name 'MSSQL$PAYROLL'") || !strings.Contains(ran[0], "-Seconds 90") {
		t.Fatalf("script: %v", ran)
	}
}

// A name can hold blanks, brackets and #: Windows' internal database, which the
// dialog itself says to name, was refused, and a service of such a name that depends
// on the chosen one ended the cutover. What a person took from the Services window, or
// parted with blanks, is understood too.
func TestServicesWithBlanksInTheirNames(t *testing.T) {
	const wid, domino, erp = "MSSQL$MICROSOFT##WID", "Lotus Domino Server (DDominoData)", "ERP Server"
	f, st := newFakeSvc(wid, domino, erp, "MSSQLSERVER", "W3SVC", "NTDS"), &memStore{}
	f.deps["MSSQLSERVER"] = []string{erp}
	f.shown = map[string]string{"SQL Server (MSSQLSERVER)": "MSSQLSERVER", "Active Directory Domain Services": "NTDS"}
	stopped, err := stopServicesFor(svcLog(), f, st, "job1", []string{"Active Directory Domain Services", wid, domino, "SQL Server (MSSQLSERVER)", "W3SVC mssqlserver"}, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{wid, domino, erp, "MSSQLSERVER", "W3SVC", "NTDS"}; !reflect.DeepEqual(stopped, want) {
		t.Fatalf("stopped %q, want %q", stopped, want)
	}
	if _, err := stopServicesFor(svcLog(), f, &memStore{}, "job1", []string{"W3SVC Nope"}, time.Minute, nil); err == nil || !strings.Contains(err.Error(), `no service called "Nope"`) {
		t.Fatalf("a name that is none: %v", err)
	}
	// The new system starts them: an older boot image knows only those without a blank.
	opts := map[string]string{}
	startOnNewVM(opts, stopped)
	if opts["start_services"] != "NTDS W3SVC MSSQLSERVER "+wid || opts["start_services_named"] != "NTDS;W3SVC;MSSQLSERVER;"+erp+";"+domino+";"+wid {
		t.Fatalf("%q", opts)
	}
	opts = map[string]string{}
	startOnNewVM(opts, []string{"MSSQLSERVER", "W3SVC"})
	if len(opts) != 1 || opts["start_services"] != "W3SVC MSSQLSERVER" {
		t.Fatalf("%q", opts)
	}
}

// Asked whether the names are services here: said, nothing changed.
func TestServicesChecked(t *testing.T) {
	f := newFakeSvc("MSSQLSERVER", "SQLSERVERAGENT")
	f.deps["MSSQLSERVER"] = []string{"SQLSERVERAGENT"}
	checkServices(svcLog(), f, []string{"MSSQLSERVER", "Nope"})
	if len(f.calls) != 0 {
		t.Fatalf("a check changed something: %v", f.calls)
	}
}

// A domain controller whose directory service ran again during the final copy
// is not cut over from it. For an application's service that is only said.
func TestDirectoryServiceMustStayStopped(t *testing.T) {
	f := newFakeSvc("NTDS", "MSSQLSERVER")
	f.running["NTDS"] = false
	if err := directoryRanAgain(f, []string{"ntds", "MSSQLSERVER"}); err != nil {
		t.Fatalf("it is stopped: %v", err)
	}
	f.running["NTDS"] = true
	if err := directoryRanAgain(f, []string{"ntds"}); err == nil || !strings.Contains(err.Error(), "ran again") {
		t.Fatalf("it runs: %v", err)
	}
	if err := directoryRanAgain(f, []string{"MSSQLSERVER"}); err != nil {
		t.Fatalf("not a domain controller's: %v", err)
	}
	f.lookFail["NTDS"] = true
	if err := directoryRanAgain(f, []string{"NTDS"}); err == nil || !strings.Contains(err.Error(), "not known") {
		t.Fatalf("Windows does not say: %v", err)
	}
}

// The directory of a domain controller is stopped after the others and started
// before them: they may sign in with an account of the domain.
func TestDirectoryIsStoppedLast(t *testing.T) {
	f, st := newFakeSvc("NTDS", "MSSQLSERVER", "Kdc"), &memStore{}
	f.deps["NTDS"] = []string{"Kdc"}
	stopped, err := stopServicesFor(svcLog(), f, st, "job1", []string{"ntds", "MSSQLSERVER"}, time.Minute, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.calls, ", "); got != "stop MSSQLSERVER, stop Kdc, stop ntds" && got != "stop MSSQLSERVER, stop Kdc, stop NTDS" {
		t.Fatalf("stopped in this order: %s (%v)", got, stopped)
	}
	f.calls = nil
	startRecorded(svcLog().Step("source.services", nil), f, st, st.rec)
	if got := strings.ToUpper(strings.Join(f.calls, ", ")); !strings.HasPrefix(got, "START NTDS") || !strings.HasSuffix(got, "START MSSQLSERVER") {
		t.Fatalf("started in this order: %s", got)
	}
}

// An agent whose new program is in place ended at once, also in the middle of starting
// again what it had stopped for a cutover that did not happen.
func TestAnUpdateWaitsForTheStartOfServices(t *testing.T) {
	ended := make(chan int, 1)
	svcMu.Lock() // as whoever starts them holds it
	go endForUpdate(func(code int) { svcMu.Unlock(); ended <- code })
	select {
	case <-ended:
		t.Fatal("it ended while services were being started")
	case <-time.After(100 * time.Millisecond):
	}
	svcMu.Unlock()
	if code := <-ended; code != exitUpdated {
		t.Errorf("it ended with %d", code)
	}
}

// Nothing goes on recording the disks' writes for an agent that ends for its update; and an
// end of the record that hangs does not hold the update up.
func TestAnUpdateEndsTheRecordOfWrites(t *testing.T) {
	was, wait := stopRecord, recordEnds
	defer func() { stopRecord, recordEnds = was, wait }()
	var said []string
	exit := func(int) { svcMu.Unlock(); said = append(said, "ended") }
	stopRecord = func() { said = append(said, "record closed") }
	endForUpdate(exit)
	if got := strings.Join(said, ", "); got != "record closed, ended" {
		t.Errorf("%s", got)
	}
	hangs := make(chan struct{})
	defer close(hangs)
	said, stopRecord, recordEnds = nil, func() { <-hangs }, 20*time.Millisecond
	endForUpdate(exit)
	if len(said) != 1 {
		t.Errorf("a record that does not close: %v", said)
	}
}
