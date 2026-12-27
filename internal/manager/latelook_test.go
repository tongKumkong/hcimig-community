package manager

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// What a report would ask a person about closes by itself when the platform sees the
// new VM's guest tools: also of a machine that a version without a check cut over, and
// long after the cutover. Nobody is told anything, bad news changes nothing, and one that
// is no longer on the platform is said to be so.
func TestLateLook(t *testing.T) {
	var mu sync.Mutex
	says := map[string]string{} // by VM id: "" no tools seen, "up", "gone", "busy"
	asked := map[string]int{}
	dest.Register("late-test", func(map[string]string) (dest.Driver, error) {
		return lateDriver{ask: func(vm *dest.VM) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			asked[vm.ID]++
			switch says[vm.ID] {
			case "gone":
				return false, fmt.Errorf("%w (VM %s does not exist)", dest.ErrVMGone, vm.ID)
			case "busy":
				return false, errors.New("the platform is busy")
			}
			return says[vm.ID] == "up", nil
		}}, nil
	})
	m, _ := collectorManager(t, t.TempDir())
	m.ntf.mu.Lock()
	m.ntf.running = true // as if somebody were to be told: the queue shows it
	m.ntf.mu.Unlock()
	m.mu.Lock()
	m.Dests["late"] = &Destination{Name: "late", Driver: "late-test"}
	long := time.Now().Add(-60 * 24 * time.Hour)
	add := func(id string, check bool) *Job {
		j := &Job{ID: id, Name: id, Destination: "late", State: "done", Created: long, StartDest: true, VM: &dest.VM{ID: "vm-" + id, Name: id},
			Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, Start: long}}}
		if check {
			j.Check = &AfterCheck{State: checkPending, Since: long, At: long, Looks: len(answerAt), Closed: true, Told: checkPending,
				Rows: []CheckRow{{Key: rowStarted, State: rowDone, Text: "started", At: long}, {Key: rowUp, State: rowUnknown, Text: "nothing has said yet that its system is up", At: long}}}
		}
		m.Jobs[id] = j
		return j
	}
	came, old, silent, gone, left := add("came", true), add("old", false), add("silent", true), add("gone", true), add("left", true)
	left.Check.State, left.Marks = checkOK, []PointMark{{Key: "tools.install", By: "admin", At: long}}
	waited := add("waited", true) // its install was set up, and the platform was asked for two weeks
	since := long
	waited.Tools, waited.ToolsSince = "waiting", &since
	m.mu.Unlock()
	mu.Lock()
	says["vm-came"], says["vm-old"], says["vm-gone"], says["vm-waited"] = "up", "up", "gone", "up"
	mu.Unlock()
	round := func() {
		t.Helper()
		m.mu.Lock()
		m.toolsTick()
		m.mu.Unlock()
		for i := 0; ; i++ {
			m.mu.Lock()
			busy := len(m.lateBusy) > 0
			m.mu.Unlock()
			if !busy {
				return
			}
			if i > 400 {
				t.Fatal("the round does not end")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	round()
	round() // a day has not passed
	mu.Lock()
	if s := fmt.Sprint(asked); s != "map[vm-came:1 vm-gone:1 vm-old:1 vm-silent:1 vm-waited:1]" {
		t.Errorf("asked: %s", s)
	}
	mu.Unlock()
	m.mu.Lock()
	for _, j := range []*Job{came, old, waited} {
		if j.Tools != "running" || j.ToolsSeen == nil || j.Check == nil || j.Check.State != checkOK || j.Check.row(rowUp) == nil || !strings.Contains(j.Check.row(rowUp).Text, "guest tools from inside the VM") {
			t.Errorf("%s is up: %q %+v", j.ID, j.Tools, j.Check)
		}
	}
	if silent.Tools != "" || silent.Check.State != checkPending || gone.Tools != "vm-gone" || gone.Check.State != checkPending {
		t.Errorf("silent %q %s, gone %q %s", silent.Tools, silent.Check.State, gone.Tools, gone.Check.State)
	}
	m.mu.Unlock()
	m.ntf.mu.Lock()
	for _, ev := range m.ntf.queue {
		if ev.ID != "waited" {
			t.Errorf("somebody is told of a machine that was cut over long ago: %+v", ev)
		}
	}
	m.ntf.mu.Unlock()

	// The report: nothing is asked for on the three, one look at the silent one, and of
	// the one that is gone it says that.
	o := openOfPage(t, m, "lang=en")
	if o.point("up").names() != "silent" || o.point("up.gone").names() != "gone" || o.point("tools.install").names() != "silent left*" || o.Checked != 4 {
		t.Errorf("open: up %q, gone %q, tools %q: %+v", o.point("up").names(), o.point("up.gone").names(), o.point("tools.install").names(), o)
	}
	if p := o.point("up.gone"); p.Text != "The new VM is no longer on the platform: make sure that this is intended" || p.Machines[0].Why != "It was deleted or moved there after the cutover." {
		t.Errorf("%+v", p)
	}
	if h := reportPageOf(t, m, "tz=0"); strings.Count(h, "The new VM is no longer on the platform") < 1 || strings.Contains(h, "%!") {
		t.Error("the report does not say that a new VM is gone")
	}
	if code, res, body := marksOf(t, m, "", MarksReq{Points: []string{"up.gone"}, IDs: []string{"gone"}, Note: "was a trial"}); code != 200 || res.Points != 1 {
		t.Fatalf("%d %s", code, body)
	}
	if o = openOfPage(t, m, ""); o.point("up.gone").names() != "gone*" || o.Checked != 5 {
		t.Errorf("marked: %+v", o)
	}
	if code, _, body := marksOf(t, m, "", MarksReq{Points: []string{"up.gone"}, IDs: []string{"gone"}, Undo: true}); code != 200 || openOfPage(t, m, "").point("up.gone").names() != "gone" {
		t.Errorf("taken back: %d %s", code, body)
	}

	// Somebody opens the report: what is still open is asked about at once, and not again
	// with every look at the page.
	mu.Lock()
	says["vm-silent"] = "busy"
	mu.Unlock()
	round()
	m.mu.Lock()
	if silent.toolsAsked.IsZero() {
		t.Error("asked again with every look at the page")
	}
	silent.toolsAsked = time.Now().Add(-3 * time.Minute)
	m.mu.Unlock()
	w := httptest.NewRecorder()
	m.hReportOpen(w, httptest.NewRequest("GET", "/api/migration-report/open", nil))
	round()
	m.mu.Lock()
	if silent.Tools != "" || silent.Check.State != checkPending || m.toolsBack["late"] == nil {
		t.Errorf("a platform that is busy says nothing of the machine: %q %+v", silent.Tools, silent.Check)
	}
	m.toolsBack = nil
	silent.toolsAsked = time.Time{}
	m.mu.Unlock()
	mu.Lock()
	says["vm-silent"] = "up"
	n := asked["vm-silent"]
	mu.Unlock()
	if n != 2 {
		t.Errorf("asked %d times", n)
	}
	round()
	if o = openOfPage(t, m, ""); o.point("up").Open+o.point("tools.install").Open != 0 {
		t.Errorf("the system is up by now: %+v", o)
	}
	// The next cutover of a machine begins anew: nothing of this stays in its way.
	m.mu.Lock()
	defer m.mu.Unlock()
	old.State = "synced"
	if old.toolsAsked = (time.Time{}); m.lateDue(old, time.Now()) {
		t.Error("a machine that is not cut over is asked about")
	}
}

type lateDriver struct {
	checkDriver
	ask func(*dest.VM) (bool, error)
}

func (d lateDriver) ToolsRunning(vm *dest.VM) (bool, error) { return d.ask(vm) }

// Thousands of machines are asked about a few at a time, one round after the other.
func TestLateLookGently(t *testing.T) {
	var mu sync.Mutex
	at, most, n := 0, 0, 0
	hold := make(chan struct{})
	dest.Register("late-many", func(map[string]string) (dest.Driver, error) {
		return lateDriver{ask: func(*dest.VM) (bool, error) {
			mu.Lock()
			if at++; at > most {
				most = at
			}
			n++
			mu.Unlock()
			<-hold
			mu.Lock()
			at--
			mu.Unlock()
			return false, nil
		}}, nil
	})
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["many"] = &Destination{Name: "many", Driver: "late-many"}
	var ids []string // a report that shows them all was opened
	for i := 0; i < 3*lateMost; i++ {
		id := fmt.Sprintf("m%03d", i)
		ids = append(ids, id)
		m.Jobs[id] = &Job{ID: id, Name: id, Destination: "many", State: "done", VM: &dest.VM{ID: id, Name: id}, Spec: &dest.VMSpec{Name: id}}
	}
	at0 := time.Now()
	m.now = func() time.Time { return at0 }
	m.mu.Unlock()
	m.lateAsk(ids)
	m.mu.Lock()
	for i := 0; i < 5; i++ {
		m.toolsTick()
	}
	asking := 0
	for _, j := range m.Jobs {
		if j.toolsAsking {
			asking++
		}
	}
	m.mu.Unlock()
	close(hold)
	if asking != lateMost {
		t.Errorf("%d machines in the first round", asking)
	}
	for i := 0; i < 600; i++ {
		mu.Lock()
		done := n == 3*lateMost && at == 0
		mu.Unlock()
		if done {
			break
		}
		m.mu.Lock()
		at0 = at0.Add(15 * time.Second) // the others one after the other
		m.restTick()
		m.toolsTick()
		m.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if n != 3*lateMost || most != 1 {
		t.Errorf("%d questions, %d at once", n, most)
	}
}
