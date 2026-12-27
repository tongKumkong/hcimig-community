package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/hyperv"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/platform"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// A final copy is over when everything is on the new VM and the source was looked
// at for what makes the copy worthless. The platform's removal of the snapshot, which
// took ten minutes once, goes on beside the start of the new VM; it was waited for.
func TestAFinalCopyDoesNotWaitForTheSnapshotsRemoval(t *testing.T) {
	what := []inventory.Left{{Kind: "snapshot", Name: "hcimig-1", ID: "s1"}}
	stays := &inventory.LeftError{Left: what, Err: errors.New("another task is in progress")}
	for name, c := range map[string]struct {
		notAsked, copy, silent bool
		bad, end               error
		waits                  bool
		fails                  error
		left                   *manager.LeftWord
	}{
		"goes on":                         {left: &manager.LeftWord{Over: true}},
		"goes on, and the snapshot stays": {end: stays, left: &manager.LeftWord{Over: true, Left: what, Why: "another task is in progress"}},
		"the snapshot was deleted":        {bad: vmware.ErrSnapshotDeleted, end: vmware.ErrSnapshotDeleted, waits: true, fails: vmware.ErrSnapshotDeleted},
		"a source that does not say":      {silent: true, waits: true},
		"the manager does not ask":        {notAsked: true, waits: true},
		"not the final copy":              {copy: true, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			img := randImage(t, dir, 1<<20)
			const tok = "tok-later-0123456789a"
			addr := e2eReceiverThat(t, filepath.Join(dir, "out.img"), 1<<20, "job1", tok, func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
				return "adapted", nil
			})
			closing, removed := make(chan struct{}), make(chan struct{})
			src := &passSource{name: "db1", platform: "scp", freeLater: !c.notAsked}
			src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
				d, err := transfer.OpenImage(img, 0)
				if err != nil {
					return nil, nil, nil, err
				}
				looked := src.looked
				return &inventory.Machine{Hostname: "db1", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{d}, func() error {
					if !c.silent {
						looked.tell(c.bad, what)
					}
					close(closing)
					<-removed
					src.stood.Store(&platform.Stood{Gone: 1})
					d.Close()
					return c.end
				}, nil
			}
			hooks := func() int {
				exitHooks.Lock()
				defer exitHooks.Unlock()
				return len(exitHooks.fs)
			}
			before := hooks()
			a := agentFlags{blockKB: 256, workers: 2}
			o := a.sendOptions(nil)
			o.Final = !c.copy
			ended := make(chan error, 1)
			go func() {
				_, err := runPassCtl(tl().With("job1", 1), src, addr, "job1", tok, false, nil, o, 1, nil, newPassCtl("job1", 1))
				ended <- err
			}()
			<-closing
			st := &agentBusy{}
			if c.waits {
				select {
				case err := <-ended:
					t.Fatalf("the copy ended (%v) before the snapshot was removed", err)
				case <-time.After(500 * time.Millisecond):
				}
				close(removed)
				if err := <-ended; !errors.Is(err, c.fails) || src.removal.Load() != nil || st.notNow(src) != "" {
					t.Fatalf("the copy ends with %v, want %v; still going on: %+v", err, c.fails, src.removal.Load())
				}
				return
			}
			select {
			case err := <-ended:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the copy waits for the end of the snapshot's removal")
			}
			r := src.removing()
			if r == nil {
				t.Fatal("nothing is known of the removal that goes on")
			}
			if w, going := r.word(); !going || !reflect.DeepEqual(w, &manager.LeftWord{Again: what, Going: true}) {
				t.Errorf("the report of the copy says %+v", w)
			}
			if why := st.notNow(src); !strings.HasPrefix(why, manager.SourceBusy) || !strings.Contains(why, "releasing the previous copy's snapshot") {
				t.Errorf("a copy ordered now is answered %q", why)
			}
			if n := hooks(); n != before+1 {
				t.Errorf("a stop of this program does not wait for the removal: %d hooks, %d before", n, before)
			}
			close(removed)
			<-r.over
			if w, going := r.word(); going || !reflect.DeepEqual(w, c.left) {
				t.Errorf("its end: %+v, want %+v", w, c.left)
			}
			if src.removing() != nil || st.notNow(src) != "" || src.left.Load() != nil || src.stood.Load() != nil || hooks() != before {
				t.Errorf("something of it is left for the next copy: %q, %+v, %d hooks", st.notNow(src), src.left.Load(), hooks())
			}
		})
	}
}

// On Hyper-V the checkpoint of a final copy becomes a reference point, or is removed:
// neither is waited for once the machine that was shut down is seen to be off still.
func TestAFinalCopyFromHyperVDoesNotWaitForItsCheckpoint(t *testing.T) {
	const cp = "aaaaaaaa-0000-0000-0000-000000000001"
	for name, started := range map[string]bool{"it stayed off": false, "somebody started it": true} {
		t.Run(name, func(t *testing.T) {
			h := newHvReplay(t)
			state, at := "Off", map[string]interface{}{"state": "Off", "status": "Operating normally", "drives": []interface{}{h.drive(h.disk, "")}}
			h.answers["inventory"].(map[string]interface{})["state"] = "Off"
			h.answers["remove-checkpoint"] = map[string]interface{}{"removed": true, "missing": false}
			if started {
				state = "Running"
			}
			h.answers["status"] = []interface{}{at, map[string]interface{}{"state": state, "status": "Operating normally", "drives": at["drives"]}}
			over, seen := make(chan struct{}), make(chan struct{}, 4)
			h.before = func(op, script string) error {
				if op == "rct-convert" || op == "remove-checkpoint" {
					seen <- struct{}{}
					<-over
				}
				return nil
			}
			src, _ := h.source(t)
			src.freeLater = true
			job, tok := "job-hv-later-"+state, "tok-hv-later-0123456789"
			defer passMemos.Delete(job)
			addr := e2eReceiverThat(t, filepath.Join(h.dir, "out.img"), e2eRawSize, job, tok, func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
				return "adapted", nil
			})
			a := agentFlags{blockKB: 1024, workers: 1, noComp: true}
			o := a.sendOptions(nil)
			o.Final = true
			ended := make(chan error, 1)
			go func() {
				_, err := runPassCtl(h.tl.With(job, 1), src, addr, job, tok, false, nil, o, 0, nil, newPassCtl(job, 1))
				ended <- err
			}()
			<-seen
			if started {
				select {
				case err := <-ended:
					t.Fatalf("the copy ended (%v) before that was said", err)
				case <-time.After(200 * time.Millisecond):
				}
				close(over)
				if err := <-ended; !errors.Is(err, hyperv.ErrStartedDuringRead) || src.removing() != nil {
					t.Fatalf("a copy of a machine that somebody started: %v", err)
				}
				return
			}
			select {
			case err := <-ended:
				if err != nil {
					t.Fatalf("%v\n%s", err, h.said.String())
				}
			case <-time.After(20 * time.Second):
				t.Fatal("the copy waits until its checkpoint is a reference point")
			}
			r := src.removing()
			if r == nil || len(r.what) != 1 || r.what[0].Kind != "checkpoint" || r.what[0].ID != cp || r.what[0].Name == "" {
				t.Fatalf("what goes on is not known: %+v", r)
			}
			close(over)
			<-r.over
			if w, _ := r.word(); len(w.Left) != 0 || !w.Over {
				t.Errorf("its end: %+v", w)
			}
		})
	}
}

// The whole way, with a manager: the new VM is on its own disk while the snapshot of the
// final copy is still being removed, the machine's record says that, and it is over when
// the source's reader says so.
func TestACutoverIsDoneBeforeTheSnapshotIsRemoved(t *testing.T) {
	if testing.Short() {
		t.Skip("rehearsal")
	}
	r := newRehearsal(t)
	removed := make(chan struct{})
	r.source = func(src *passSource) {
		open := src.open
		src.open = func(lt *trace.Logger, quiesce bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
			looked := src.looked
			m, sd, free, err := open(lt, quiesce, disks)
			if err != nil || !src.final {
				return m, sd, free, err
			}
			return m, sd, func() error {
				looked.tell(nil, []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}})
				<-removed
				return free()
			}, nil
		}
	}
	r.startNodes(t)
	r.setupJob(t, 0)
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/source-after", map[string]interface{}{"arg": "keep"})
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "the first copy", 60*time.Second, func() bool { return r.job(t)["state"] == "synced" })
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/cutover", nil)
	r.waitFor(t, "the cutover to finish beside the removal", 30*time.Second, func() bool { return r.job(t)["state"] == "done" })
	if a, _ := r.job(t)["left_again"].(map[string]interface{}); a == nil || a["going"] != true {
		t.Errorf("the machine's record does not say that the snapshot is still being removed: %v", a)
	}
	close(removed)
	r.waitFor(t, "the end of the removal", 20*time.Second, func() bool { return r.job(t)["left_again"] == nil })
	if l := r.job(t)["source_left"]; l != nil {
		t.Errorf("something counts as left on the source: %v", l)
	}
}

// Only a source of which nothing is ordered after the copy is given free after it: one
// that could not be shut down first is shut down then, and its platform may refuse
// that while it removes a snapshot.
func TestWhatWasOrderedBeforeTheFinalCopyIsDone(t *testing.T) {
	off, net, keep := manager.Command{Job: "j1", Pass: 4, ShutdownFirst: true}, manager.Command{Job: "j1", Pass: 4, DisconnectFirst: true}, manager.Command{Job: "j1", Pass: 4}
	for _, c := range []struct {
		what           string
		pass           int
		off, net, keep bool
	}{{"off", 4, true, false, true}, {"was-off", 4, true, false, true}, {"net-off", 4, false, true, true}, {"unsure", 4, false, false, true}, {"off", 3, false, false, true}, {"", 0, false, false, true}} {
		w := &offWord{}
		w.done("j1", c.pass, c.what, nil, nil)
		if a, b, k := w.didFirst(off), w.didFirst(net), w.didFirst(keep); a != c.off || b != c.net || k != c.keep {
			t.Errorf("%q at copy %d: shut down %v, disconnected %v, as it is %v", c.what, c.pass, a, b, k)
		}
	}
}

// The cutover does not happen after all, and the source is to run again while its
// snapshot is still being removed: a refusal of the platform is not the last word.
func TestASourceIsStartedWhileItsSnapshotIsRemoved(t *testing.T) {
	defer func(d time.Duration) { removalAgain = d }(removalAgain)
	removalAgain = 5 * time.Millisecond
	busy := errors.New("the VM is busy")
	src := &passSource{name: "db1", platform: "scp"}
	r := &removal{what: []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}}, over: make(chan struct{})}
	src.removal.Store(r)
	tries := 0
	src.start = func() error {
		switch tries++; tries {
		case 1, 2:
			return busy
		case 3:
			close(r.over) // it ends during this try, which is refused all the same
			return busy
		}
		return nil
	}
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 1}); err != nil || tries != 4 {
		t.Fatalf("%d tries: %v", tries, err)
	}
	// Nothing goes on: the first refusal counts.
	tries = 0
	if err := startSourceAgain(&agentBusy{}, src, manager.Command{Job: "j1", Pass: 1}); err == nil || tries != 1 {
		t.Fatalf("%d tries: %v", tries, err)
	}
	// An order that another one overtook is not given again.
	src.removal.Store(&removal{over: make(chan struct{})})
	n := 0
	if err := src.beside(tl().Step("x", nil), func() bool { return n == 2 }, func() error { n++; return busy }); err != busy || n != 2 {
		t.Fatalf("%d tries: %v", n, err)
	}
}

// The end of the removal is told by itself, and what waited for it goes on.
func TestTheEndOfTheRemovalIsTold(t *testing.T) {
	reports := make(chan manager.Report, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep manager.Report
		json.NewDecoder(r.Body).Decode(&rep)
		reports <- rep
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	defer func(f func(int)) { readerExit = f }(readerExit)
	ended := 0
	readerExit = func(int) { ended++ }
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false)}
	c.shipOnce.Do(func() {})
	what := []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}}
	tidied := false
	src := &passSource{name: "db1", platform: "vmware", tidy: func(*trace.Span, []inventory.Left) ([]inventory.Left, error) {
		tidied = true
		return nil, nil
	}}
	r := &removal{what: what, over: make(chan struct{})}
	src.removal.Store(r)
	st := &agentBusy{renew: true}
	if renewIfIdle(c, st, src); ended != 0 {
		t.Fatal("this program was ended while it removes a snapshot")
	}
	told, looked := make(chan struct{}), make(chan struct{})
	go func() {
		c.tellRemoved(st, src, manager.Command{Job: "j1", Pass: 4}, r)
		close(told)
	}()
	select {
	case rep := <-reports:
		t.Fatalf("told before the end: %+v", rep.SourceLeft)
	case <-time.After(100 * time.Millisecond):
	}
	r.left = &manager.LeftWord{Left: what, Why: "locked"}
	close(r.over)
	<-told
	if rep := <-reports; rep.Job != "j1" || rep.Pass != 4 || rep.Done || !reflect.DeepEqual(rep.SourceLeft, &manager.LeftWord{Over: true, Left: what, Why: "locked"}) {
		t.Errorf("the end: %+v", rep.SourceLeft)
	}
	if ended != 1 {
		t.Error("the new sign-in is not used after it")
	}
	// The manager's look for the same snapshot waits for the end too.
	r = &removal{what: what, over: make(chan struct{})}
	src.removal.Store(r)
	go func() {
		c.tidySource(st, src, manager.Command{Cmd: manager.CmdTidySource, Job: "j1", Left: what})
		close(looked)
	}()
	select {
	case <-looked:
		t.Fatal("looked for while it is being removed")
	case <-time.After(100 * time.Millisecond):
	}
	close(r.over)
	if <-looked; !tidied {
		t.Error("not looked for after it")
	}
}
