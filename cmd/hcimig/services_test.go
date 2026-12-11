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
	calls    []string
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
	if f.lookFail[name] {
		return svcState{}, errors.New("no answer from Windows within 1m0s")
	}
	k, ok := f.key(name)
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
	if st.rec == nil || !reflect.DeepEqual(st.rec.Stopped, want) || st.rec.Job != "job1" || st.saves != 3 {
		t.Fatalf("record %+v after %d saves", st.rec, st.saves)
	}
	// The cutover did not happen: started again, last stopped first, and the
	// record is gone. A service that was not running before stays so.
	f.calls = nil
	if !startServicesBack(svcLog(), f, st, "job1", "the cutover did not happen") {
		t.Fatal("nothing started")
	}
	if !reflect.DeepEqual(f.calls, []string{"start W3SVC", "start MSSQLSERVER", "start SQLSERVERAGENT"}) {
		t.Fatalf("calls %v", f.calls)
	}
	if st.rec != nil || f.running["ReportServer"] {
		t.Fatalf("record %+v, ReportServer running %v", st.rec, f.running["ReportServer"])
	}
	// Asked again: nothing to do.
	if startServicesBack(svcLog(), f, st, "job1", "again") {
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

// What was stopped cannot be written down: nothing more is stopped, the
// final copy is not made and the service runs again.
func TestServiceStoppedButNotRecorded(t *testing.T) {
	f := newFakeSvc("A", "B")
	st := &memStore{failAt: 1}
	_, err := stopServicesFor(svcLog(), f, st, "job1", []string{"A", "B"}, time.Minute, nil)
	if err == nil || !strings.Contains(err.Error(), "could not be written down") {
		t.Fatalf("error %v", err)
	}
	if !f.running["A"] || !f.running["B"] || reflect.DeepEqual(f.calls, []string{"stop A", "stop B"}) {
		t.Fatalf("running %v, calls %v", f.running, f.calls)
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
	if startServicesBack(svcLog(), f, st, "job1", "another copy was ordered") || f.running["A"] {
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
	if !startServicesBack(svcLog(), f, again, "job1", "after a restart") || !f.running["A"] || !f.running["B"] {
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
	for _, bad := range []string{"", "a b", "a'b", "a;b", "a`b", "$(x)", strings.Repeat("a", 81)} {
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

// Asked whether the names are services here: said, nothing changed.
func TestServicesChecked(t *testing.T) {
	f := newFakeSvc("MSSQLSERVER", "SQLSERVERAGENT")
	f.deps["MSSQLSERVER"] = []string{"SQLSERVERAGENT"}
	checkServices(svcLog(), f, []string{"MSSQLSERVER", "Nope"})
	if len(f.calls) != 0 {
		t.Fatalf("a check changed something: %v", f.calls)
	}
}
