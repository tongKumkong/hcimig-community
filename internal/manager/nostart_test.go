package manager

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// lookPlatform is a destination with one VM, whose own system hangs at its start. It keeps
// what dest.Looker asks of a driver, and fails the test when hcimig does what must never
// happen: a VM whose system is up is powered off, or one is touched before the manager has
// on its disk what the VM had.
type lookPlatform struct {
	recDriver
	t      *testing.T
	onDisk func() string

	mu           sync.Mutex
	on           bool
	image, first bool   // the boot image is in its CD drive; the CD drive comes first
	runs         string // "own", "image", ""
	works        bool   // its own system comes up when it is started
	dud          bool   // the image does not start, and the VM goes on to its disk
	tools, gone  bool
	unsure       bool             // it does not tell what the disks are on
	back         dest.LookWas     // what the VM is given back
	fail         map[string]error // ready, start, start-off (after the power-off), end, stop
	stuck        error            // the image cannot be taken out while its own system runs
	calls        []string
	hold         chan struct{} // LookReady waits for it
}

func (p *lookPlatform) boot() {
	p.on, p.runs = true, "own"
	if p.image && p.first && !p.dud {
		p.runs = "image"
	}
}

func (p *lookPlatform) cut(what string) {
	if p.runs == "own" && p.works {
		p.t.Errorf("%s powered off a new VM whose own system is up", what)
	}
	p.on, p.runs = false, ""
}

func (p *lookPlatform) call(what string) error {
	p.calls = append(p.calls, what)
	if p.gone {
		return fmt.Errorf("%w (deleted)", dest.ErrVMGone)
	}
	return p.fail[what]
}

func (p *lookPlatform) LookReady(_ *dest.VM, was dest.LookWas) (dest.LookWas, error) {
	p.mu.Lock()
	hold := p.hold
	p.mu.Unlock()
	if hold != nil {
		<-hold
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	was.Unsure = p.unsure
	was.On, was.Drive, was.CD, was.Boot, was.MACs = p.on, "ide2", "none,media=cdrom", "cd", []string{"fe:fc:fe:00:00:01"}
	return was, p.call("ready")
}

func (p *lookPlatform) LookStart(*dest.VM, dest.LookWas) error {
	if s := p.onDisk(); !strings.Contains(s, `"drive":"ide2"`) || !strings.Contains(s, `"state":"off"`) {
		p.t.Errorf("the new VM is touched before the manager's disk says what it had: %s", s)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.call("start"); err != nil {
		return err
	}
	p.cut("the start of the look")
	if err := p.fail["start-off"]; err != nil {
		return err
	}
	p.image, p.first = true, true
	p.boot()
	return nil
}

func (p *lookPlatform) LookEnd(_ *dest.VM, was dest.LookWas, end dest.LookBack) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if was.Drive == "" {
		p.t.Error("the VM is to get back what nobody wrote down")
	}
	p.back = was
	if err := p.call("end"); err != nil {
		return false, err
	}
	if p.on && !end.Image && (!p.image || !p.first || end.Runs || p.tools) {
		if p.stuck != nil {
			return true, p.stuck
		}
		p.image = false
		return true, nil
	}
	p.cut("the end of the look")
	p.image, p.first = false, false
	if end.Start {
		p.boot()
	}
	return false, nil
}

func (p *lookPlatform) Stop(*dest.VM) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.call("stop"); err != nil {
		return err
	}
	p.on, p.runs = false, ""
	return nil
}

func (p *lookPlatform) Start(*dest.VM) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boot()
	return p.call("on")
}

func (p *lookPlatform) Power(*dest.VM) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[bool]string{true: "running", false: "stopped"}[p.on], nil
}

func (p *lookPlatform) ToolsRunning(*dest.VM) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tools, nil
}

func (p *lookPlatform) did() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.calls, " ")
}

// state: "own" (it runs from its own disk, and the image is not in it), "own+image", "image"
// or "off", with "+image" when it would start from that.
func (p *lookPlatform) state() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := p.runs
	if s == "" {
		s = "off"
	}
	if p.image && s != "image" {
		s += "+image"
	}
	return s
}

// whyRig is a machine that is cut over and whose new VM says nothing.
type whyRig struct {
	t     *testing.T
	m     *Manager
	srv   *httptest.Server
	p     *lookPlatform
	clock *fakeClock
	dir   string
}

func newWhyRig(t *testing.T) *whyRig {
	t.Helper()
	c := newCheckRig(t)
	r := &whyRig{t: t, m: c.m, clock: &fakeClock{t: time.Now()}, dir: filepath.Dir(c.m.cfg.DataDir)}
	r.p = &lookPlatform{t: t, recDriver: recDriver{new(dest.BootOptions)}, fail: map[string]error{}, on: true, runs: "own", onDisk: r.onDisk}
	dest.Register("check-test", func(map[string]string) (dest.Driver, error) { return r.p, nil })
	r.srv = httptest.NewServer(c.m.Handler())
	t.Cleanup(r.srv.Close)
	r.with(func(m *Manager) {
		m.now = r.clock.now
		c.source("src-db", "", true, "Windows Server 2019").JobID = "db"
		c.cut(t, "db", "RESULT virtio=yes", func(j *Job) { j.VM.MACs = []string{"fe:fc:fe:00:00:01"} })
		m.save()
	})
	r.p.calls = nil // the start of the cutover
	return r
}

func (r *whyRig) with(f func(m *Manager)) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	f(r.m)
}

func (r *whyRig) onDisk() string {
	b, _ := os.ReadFile(filepath.Join(r.m.cfg.DataDir, "state", "jobs", "db.json"))
	return strings.ReplaceAll(string(b), `": `, `":`)
}

func (r *whyRig) job() *Job { r.m.mu.Lock(); defer r.m.mu.Unlock(); return r.m.Jobs["db"] }

// look: the state of the look, once no goroutine is at it any more.
func (r *whyRig) look() (state, end string) {
	r.t.Helper()
	for i := 0; i < 1000; i++ {
		r.m.mu.Lock()
		j := r.m.Jobs["db"]
		if j == nil || j.NoStart == nil {
			r.m.mu.Unlock()
			return "none", ""
		}
		going := j.NoStart.going || j.busy != ""
		state, end = j.NoStart.State, j.NoStart.End
		r.m.mu.Unlock()
		if !going {
			return state, end
		}
		time.Sleep(2 * time.Millisecond)
	}
	r.t.Fatal("the look does not get on")
	return
}

func (r *whyRig) tick(later time.Duration) (state, end string) {
	r.t.Helper()
	r.clock.add(later)
	r.with(func(m *Manager) { m.nsTick() })
	return r.look()
}

// to brings a look to a state.
func (r *whyRig) to(state string) {
	r.t.Helper()
	if state == "" {
		return
	}
	if err := r.m.Action("db", "see-why", ""); err != nil {
		r.t.Fatal(err)
	}
	if st, end := r.look(); st != nsWaits {
		r.t.Fatalf("after the order: %s %s", st, end)
	}
	if r.p.state() != "image" {
		r.t.Fatalf("the new VM is %s", r.p.state())
	}
	switch state {
	case nsWaits:
	case nsLooks:
		r.asks("look")
	case nsBack:
		r.p.fail["end"] = errors.New("HCI is busy")
		if err := r.m.Action("db", "see-why-end", ""); err != nil {
			r.t.Fatal(err)
		}
		if st, _ := r.tick(0); st != nsBack {
			r.t.Fatalf("a platform that refuses: %s", st)
		}
	}
}

// asks: the machine in the new VM asks what it is.
func (r *whyRig) asks(knows ...string) RoleAnswer {
	r.t.Helper()
	return r.asksAs("fe:fc:fe:00:00:01", knows...)
}

func (r *whyRig) asksAs(mac string, knows ...string) RoleAnswer {
	r.t.Helper()
	code, a := askRoleKnowing(r.t, r.srv, rkey(r.m), knows, mac)
	if code != 200 {
		r.t.Fatalf("the question what it is: %d", code)
	}
	return a
}

// says sends the image's report with a code.
func (r *whyRig) says(code, body string) (int, string) {
	r.t.Helper()
	req, _ := http.NewRequest("POST", r.srv.URL+"/api/node/look", strings.NewReader(body))
	req.Header.Set("Authorization", "HcimigLook "+code)
	resp, err := auditClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// restart stops the manager and starts another one on the same disk.
func (r *whyRig) restart() {
	r.t.Helper()
	r.m, r.srv = collectorManager(r.t, r.dir)
	r.with(func(m *Manager) { m.now = r.clock.now })
}

// The whole way: the VM is asked about, started from the image, which is told that it only
// looks and says what it found; it gets its own disk back and is started, and the machine
// needs a look until its system is up.
func TestSeeWhyANewVMDoesNotStart(t *testing.T) {
	r := newWhyRig(t)
	if a := r.asks(KnowsLook); a.Role != "hold" || a.Look != nil {
		t.Fatalf("before anybody ordered it: %+v", a)
	}
	r.to(nsWaits)
	if got := r.p.did(); got != "ready start" {
		t.Fatalf("what was asked of the platform: %s", got)
	}
	r.with(func(m *Manager) { m.Jobs["db"].VM.CopyMAC = "fe:fc:fe:00:00:01" })
	a := r.asks(KnowsLook)
	if a.Role != "look" || a.CopyMAC == "" || a.Enroll != "" || a.Look == nil || a.Look.Job != "db" || a.Look.Code == "" || !a.Look.Virtio || a.Look.Disks != 1 || a.Look.Since.IsZero() {
		t.Fatalf("what the image is told: %+v %+v", a, a.Look)
	}
	if strings.Contains(r.onDisk(), a.Look.Code) {
		t.Fatal("the code is in the manager's state as it is")
	}
	if code, b := r.says("wrong", `{"job":"db"}`); code != 401 {
		t.Fatalf("a wrong code: %d %s", code, b)
	}
	if st, _ := r.look(); st != nsLooks {
		t.Fatalf("while the disks are read: %s", st)
	}
	if code, b := r.says(a.Look.Code, `{"job":"db","log":"line 1\nline 2","log_from":"System.evtx","found":[{"code":"ran-windows","args":{"to":"2026-12-26 07:02 UTC"}},{"code":"nobody knows this"},{"code":"stop","args":{"code":"0x7B","at":"2026-12-26 07:02 UTC"}},{"code":"stop","args":{"code":"<b>"}}]}`); code != 200 {
		t.Fatalf("the report: %d %s", code, b)
	}
	if code, _ := r.says(a.Look.Code, `{"job":"db"}`); code != 401 {
		t.Fatal("the code is good for one report")
	}
	if st, end := r.tick(0); st != nsOver || end != nsLooked || r.p.state() != "own" || r.p.did() != "ready start end" {
		t.Fatalf("after the report: %s %s, the VM %s, the platform was asked %s", st, end, r.p.state(), r.p.did())
	}
	r.with(func(m *Manager) {
		j := m.Jobs["db"]
		l := j.NoStart
		if len(l.Found) != 2 || l.Found[0].Text != "Windows stopped at 2026-12-26 07:02 UTC with the stop code 0x7B INACCESSIBLE_BOOT_DEVICE" || !strings.Contains(l.Found[0].Do, "disk to IDE") ||
			l.Found[1].Code != "ran-windows" || l.Log != "line 1\nline 2" || l.Detail != "the new VM has its own disk back and was started" || j.NoStartKey != nil {
			t.Fatalf("what is kept: %+v key %v", l, j.NoStartKey)
		}
		rowIs(t, j, rowStarted, rowDone, "started the new VM again at")
		rowIs(t, j, rowUp, rowLook, "it did not start: Windows stopped at")
		if j.State != "done" || j.Check.State != checkLook || !m.checkOpen["db"] || logCount(j, "0x7B") == 0 {
			t.Fatalf("the machine: %s, its check %+v, the record %v", j.State, j.Check, j.Log)
		}
		m.checkUp(j, "the platform reports its guest tools") // a person has cured it
		rowIs(t, j, rowUp, rowChecked, "guest tools")
	})
	if a := r.asks(KnowsLook); a.Role == "look" {
		t.Fatalf("after it is over: %+v", a)
	}
}

// Every way out ends with a VM that starts from its own disk, and that runs when it ran
// before (the table at the head of nostart.go).
func TestSeeWhyEveryWayOut(t *testing.T) {
	act := func(what string) func(*whyRig) {
		return func(r *whyRig) {
			if err := r.m.Action("db", what, map[string]string{"go-back": "db"}[what]); err != nil {
				r.t.Errorf("%s: %v", what, err)
			}
		}
	}
	again := func(r *whyRig) { r.p.fail["end"] = nil; r.clock.add(10 * time.Minute) }
	for _, c := range []struct {
		name string
		at   string // the state it happens in; "": before the order
		do   func(r *whyRig)
		vm   string // what the VM is in the end
		end  string
		says string // in the record
	}{
		{"its tools run after all", "", func(r *whyRig) { r.p.tools, r.p.works = true, true; act("see-why")(r) }, "own", nsUp, "so it was not switched off"},
		{"the platform has no image", "", func(r *whyRig) { r.p.fail["ready"] = errors.New("the datastore is full"); act("see-why")(r) }, "own", nsRefused, "the datastore is full. Nothing was changed"},
		{"the platform does not power it off", "", func(r *whyRig) { r.p.fail["start"] = errors.New("locked by a backup"); act("see-why")(r) }, "own", nsRefused, "locked by a backup"},
		{"it is off, and the platform takes no image", "", func(r *whyRig) { r.p.fail["start-off"] = errors.New("HTTP 500"); act("see-why")(r) }, "own", nsRefused, "HTTP 500"},
		{"it was off before", "", func(r *whyRig) {
			r.p.Stop(nil)
			r.to(nsLooks)
			act("see-why-end")(r)
		}, "off", nsEnded, "is off, as before"},
		{"the VM is gone", "", func(r *whyRig) { r.p.gone = true; act("see-why")(r) }, "own", nsGone, "no longer on the platform"},
		{"the VM is deleted meanwhile", nsLooks, func(r *whyRig) { r.p.gone = true; act("see-why-end")(r) }, "image", nsEnded, "no longer on its platform"},
		{"the image never asks", nsWaits, func(r *whyRig) { r.clock.add(nsReportIn) }, "own", nsSilent, "did not report from the boot image within 15 min"},
		{"the image is too old", nsWaits, func(r *whyRig) {
			if a := r.asks(); a.Role != "hold" || a.Look != nil {
				r.t.Errorf("an image that cannot look is told: %+v", a)
			}
		}, "own", nsOldImage, "older than this manager"},
		{"the image cannot read the disks", nsWaits, func(r *whyRig) {
			if code, b := r.says(r.asks(KnowsLook).Look.Code, `{"job":"db","error":"no disk was found"}`); code != 200 {
				r.t.Errorf("the report: %d %s", code, b)
			}
		}, "own", nsFailed, "no disk was found"},
		{"the image says nothing more", nsLooks, func(r *whyRig) { r.clock.add(nsTakes) }, "own", nsLate, "did not say within 10 min"},
		{"a person ends the wait", nsWaits, act("see-why-end"), "own", nsEnded, "a person ended it"},
		{"a person ends the look", nsLooks, act("see-why-end"), "own", nsEnded, "a person ended it"},
		{"the platform refuses for a while", nsBack, again, "own", nsEnded, "HCI is busy"},
		{"somebody took the image out", nsWaits, func(r *whyRig) {
			r.p.mu.Lock()
			r.p.image, r.p.works = false, true
			r.p.boot()
			r.p.mu.Unlock()
			act("see-why-end")(r)
		}, "own", nsEnded, "was not switched off"},
		{"somebody empties the drive while the image reads", nsLooks, func(r *whyRig) { r.p.image = false; act("see-why-end")(r) }, "own", nsEnded, "has its own disk back"},
		{"the image did not start, and its system came up", nsWaits, func(r *whyRig) {
			r.p.mu.Lock()
			r.p.runs, r.p.works = "own", true
			r.p.mu.Unlock()
			r.with(func(m *Manager) { m.checkUp(m.Jobs["db"], "the new system reported by itself") })
		}, "own", nsUp, "was not switched off"},
		{"a person goes back while it waits", nsWaits, act("go-back"), "off", nsEnded, "gets its own disk back"},
		{"a person goes back while it is read", nsLooks, act("go-back"), "off", nsEnded, "went back to the source"},
		{"a person goes back while the platform refuses", nsBack, func(r *whyRig) { act("go-back")(r); again(r) }, "off", nsEnded, "is off, as before"},
		{"the manager is started again while it waits", nsWaits, func(r *whyRig) { r.restart(); r.clock.add(nsReportIn) }, "own", nsSilent, "did not report"},
		{"the manager is started again while it is read", nsLooks, func(r *whyRig) { r.restart(); r.clock.add(nsTakes) }, "own", nsLate, "did not say"},
		{"the manager is started again while it gets its disk back", nsBack, func(r *whyRig) { r.restart(); again(r) }, "own", nsEnded, "has its own disk back"},
		{"the manager is stopped while the VM is off", nsWaits, func(r *whyRig) {
			r.p.Stop(nil)
			r.p.image, r.p.first = false, false // it had come no further
			r.with(func(m *Manager) { m.Jobs["db"].NoStart.set(nsOff, "", r.clock.now()); m.save() })
			r.restart()
		}, "own", nsStopped, "was being started from the boot image"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newWhyRig(t)
			r.to(c.at)
			c.do(r)
			r.look()
			state, end := "", ""
			for i := 0; i < 3 && state != nsOver; i++ {
				state, end = r.tick(0)
			}
			if state != nsOver || end != c.end || r.p.state() != c.vm {
				t.Fatalf("%s: the look is %s (%s, want %s), the VM %s (want %s); the platform was asked: %s", c.name, state, end, c.end, r.p.state(), c.vm, r.p.did())
			}
			r.with(func(m *Manager) {
				j := m.Jobs["db"]
				if logCount(j, c.says) == 0 {
					t.Fatalf("%s: the record does not say %q: %v", c.name, c.says, j.Log)
				}
				if want := map[bool]string{true: "failed", false: "done"}[strings.Contains(c.name, "goes back")]; j.State != want || j.NoStartKey != nil {
					t.Fatalf("%s: the machine is %s, the key %v", c.name, j.State, j.NoStartKey)
				}
				up := j.Check.row(rowUp)
				if c.end == nsUp && up.State != rowChecked {
					t.Fatalf("%s: a new VM that is up: %+v", c.name, up)
				}
				if c.vm == "own" && c.end != nsUp && c.end != nsGone && r.p.did() != "ready" && up.State == rowUnknown {
					t.Fatalf("%s: a new VM that was started again needs a look: %+v", c.name, up)
				}
			})
			if a := r.asks(KnowsLook); a.Role == "look" {
				t.Fatalf("the VM is told to look again: %+v", a)
			}
		})
	}
}

// While its new VM is off or runs the image, a machine takes no order that touches it, and
// the image is never told that it is the new VM of a copy.
func TestSeeWhyNothingElseTouchesTheVM(t *testing.T) {
	for _, at := range []string{nsWaits, nsLooks, nsBack} {
		r := newWhyRig(t)
		r.to(at)
		for _, a := range jobActions {
			switch a {
			case "see-why-end", "go-back", "delete", "rename", "set-wave", "set-app-group", "cut-power", "old-off":
				continue
			}
			if err := r.m.Action("db", a, ""); err == nil {
				t.Fatalf("%s: %q was taken", at, a)
			}
		}
		for i := 0; i < 2; i++ { // it was restarted on the platform
			want := map[string]string{nsWaits: "look", nsLooks: "look", nsBack: "hold"}[at]
			if a := r.asks(KnowsLook); a.Role != want {
				t.Fatalf("%s: a machine that asks what it is: %+v", at, a)
			}
		}
		if a := r.asksAs("fe:fc:fe:00:00:99", KnowsLook); a.Role != "receiver" {
			t.Fatalf("another new VM: %+v", a)
		}
		r.with(func(m *Manager) {
			j := m.Jobs["db"]
			j.Passes[len(j.Passes)-1].Start = r.clock.now().Add(-400 * 24 * time.Hour)
			m.archiveTick(r.clock.now().Add(24 * time.Hour))
			if m.Jobs["db"] == nil {
				t.Fatal("the machine was archived while its new VM runs the boot image")
			}
			key, gen := m.receiverKey(), m.receiverKey().Gen
			m.renewReceiverKey("test")
			if !m.isReceiverKey(key.Key) || m.receiverKey().Gen == gen {
				t.Fatal("the key in the image that runs was dropped")
			}
			n := dialCount
			m.checkTick()
			if dialCount != n {
				t.Fatal("the address was asked while the image may have it")
			}
		})
	}
}

// The code of an earlier question is no longer good once the image asked again, and what an
// image says too late counts while the VM is on its way back.
func TestSeeWhyTheReportOfAnImageThatAskedTwice(t *testing.T) {
	r := newWhyRig(t)
	r.to(nsWaits)
	first := r.asks(KnowsLook).Look.Code
	second := r.asks(KnowsLook).Look.Code
	if code, _ := r.says(first, `{"job":"db"}`); code != 401 {
		t.Fatalf("the code of the first question: %d", code)
	}
	r.p.fail["end"] = errors.New("HCI is busy")
	if st, end := r.tick(nsTakes); st != nsBack || end != nsLate {
		t.Fatalf("after its time: %s %s", st, end)
	}
	if code, b := r.says(second, `{"job":"db","found":[{"code":"relabel"}]}`); code != 200 {
		t.Fatalf("a late report: %d %s", code, b)
	}
	r.p.fail["end"] = nil
	if st, end := r.tick(time.Hour); st != nsOver || end != nsLooked {
		t.Fatalf("in the end: %s %s", st, end)
	}
}

// The machine is removed only when its new VM has its own disk back, or when a person has
// read that it does not and asks again.
func TestSeeWhyAndTheMachineIsRemoved(t *testing.T) {
	r := newWhyRig(t)
	r.to(nsLooks)
	if err := r.m.Action("db", "delete", ""); err != nil {
		t.Fatal(err)
	}
	if r.job() != nil || r.p.state() != "own" {
		t.Fatalf("removed: %v, the VM %s", r.job() == nil, r.p.state())
	}
	r = newWhyRig(t)
	r.to(nsBack)
	err := r.m.Action("db", "delete", "")
	if err == nil || !strings.Contains(err.Error(), "does not have its own disk back yet: HCI is busy") || !strings.Contains(err.Error(), "take the hcimig image out of its CD drive") {
		t.Fatalf("the first time: %v", err)
	}
	if r.job() == nil {
		t.Fatal("removed although nobody gives the VM its disk back")
	}
	if err := r.m.Action("db", "delete", ""); err != nil {
		t.Fatalf("the second time: %v", err)
	}
	if r.job() != nil {
		t.Fatal("not removed on a person's word")
	}
}

// A platform that goes on refusing is asked with growing pauses, and people are told once.
func TestSeeWhyThePlatformGoesOnRefusing(t *testing.T) {
	r := newWhyRig(t)
	r.to(nsBack)
	for i := 0; i < 6; i++ {
		r.tick(5 * time.Minute)
	}
	n := strings.Count(r.p.did(), "end")
	r.tick(time.Minute)
	if got := strings.Count(r.p.did(), "end"); n != 7 || got != n {
		t.Fatalf("asked %d times, and %d a minute later", n, got)
	}
	r.with(func(m *Manager) {
		if l := m.Jobs["db"].NoStart; l.Tries != 7 || !strings.Contains(l.Detail, "HCI is busy") {
			t.Fatalf("what the page says: %+v", l)
		}
	})
}

// When hcimig does not look: nothing is asked of the platform then.
func TestSeeWhyIsRefused(t *testing.T) {
	for _, c := range []struct {
		name string
		mod  func(m *Manager, j *Job)
		says string
	}{
		{"not cut over", func(_ *Manager, j *Job) { j.State = "synced" }, "copied and waiting for its cutover"},
		{"its system is up", func(m *Manager, j *Job) { m.checkUp(j, "its tools answer") }, "is up: its tools answer"},
		{"a person looked", func(m *Manager, j *Job) { m.checkedByPerson(j, "") }, "says that it is in order"},
		{"its cards are off", func(_ *Manager, j *Job) { j.VMCardsOff = &VMCardsOff{} }, "connect them first"},
		{"the source is on with the same addresses", func(_ *Manager, j *Job) { j.KeepMAC, j.SrcUnsure = true, &SrcUnsure{On: true} }, "Shut the source down first"},
		{"from before the check", func(_ *Manager, j *Job) { j.Check = nil }, "no record"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newWhyRig(t)
			r.with(func(m *Manager) { c.mod(m, m.Jobs["db"]) })
			err := r.m.Action("db", "see-why", "")
			if err == nil || !strings.Contains(err.Error(), c.says) {
				t.Fatalf("%v", err)
			}
			if st, _ := r.look(); st != "none" || r.p.did() != "" {
				t.Fatalf("a refused order did something: %s %s", st, r.p.did())
			}
		})
	}
	r := newWhyRig(t)
	if err := r.m.Action("db", "see-why-end", ""); err == nil {
		t.Fatal("nothing is under way, and it was ended")
	}
}

// Its tools run after all: the check after the cutover says so in words that the page has in both languages.
func TestSeeWhyToolsInTheCheck(t *testing.T) {
	r := newWhyRig(t)
	r.p.tools, r.p.works = true, true
	if err := r.m.Action("db", "see-why", ""); err != nil {
		t.Fatal(err)
	}
	if st, end := r.look(); st != nsOver || end != nsUp {
		t.Fatalf("%s %s", st, end)
	}
	r.with(func(m *Manager) {
		want := "the platform reports its guest tools from inside the VM (seen " + m.now().UTC().Format(checkTime) + ")"
		if row := m.Jobs["db"].Check.row(rowUp); row == nil || row.Text != want {
			t.Fatalf("%+v, not %q", row, want)
		}
	})
}

// Its address answers although nothing had said that its system is up: it stays on.
func TestSeeWhyAnAddressThatAnswers(t *testing.T) {
	for how, end := range map[string]string{"accepted": nsUp, "refused": nsUp, "": nsLooks, "refused by a Linux": nsLooks, "accepted by a Linux": nsUp} {
		r := newWhyRig(t)
		how, linux, _ := strings.Cut(how, " by ")
		r.with(func(m *Manager) {
			m.Jobs["db"].SourceAfter = "shutdown"
			m.Nodes["src-db"].Machine.NICs = []inventory.NIC{{Addrs: []string{"192.0.2.44/24"}}}
			if linux != "" { // in its repair shell it can have its network
				m.Nodes["src-db"].Machine.OS = "Ubuntu 22.04.5 LTS"
			}
		})
		setDial(t, map[string]string{"192.0.2.44:3389": how, "192.0.2.44:22": how})
		if err := r.m.Action("db", "see-why", ""); err != nil {
			t.Fatal(err)
		}
		st, got := r.look()
		if end == nsUp && (st != nsOver || got != nsUp || r.p.did() != "ready") || end != nsUp && st != nsWaits {
			t.Fatalf("%q %s: %s %s, the platform was asked %s", how, linux, st, got, r.p.did())
		}
	}
}

// Its own system runs, and the platform does not take the image out of its CD drive: its next
// start would be from the image. That is said, and tried again.
func TestSeeWhyTheImageStaysInARunningVM(t *testing.T) {
	r := newWhyRig(t)
	r.to(nsWaits)
	r.p.runs, r.p.works, r.p.stuck = "own", true, errors.New("the VM is locked")
	r.with(func(m *Manager) { m.checkUp(m.Jobs["db"], "the new system reported by itself") })
	r.tick(0)
	if st, end := r.tick(0); st != nsBack || end != nsUp {
		t.Fatalf("%s %s", st, end)
	}
	r.with(func(m *Manager) {
		if j := m.Jobs["db"]; !strings.Contains(j.NoStart.Detail, "runs its own system, and the boot image is still in its CD drive: the VM is locked") || logCount(j, nsHandBack) != 0 {
			t.Fatalf("%s %v", j.NoStart.Detail, j.Log)
		}
	})
	if _, err := r.m.removeDestination("d"); err == nil || !strings.Contains(err.Error(), "does not start") {
		t.Fatalf("its destination can be removed: %v", err)
	}
	r.p.stuck = nil
	if st, _ := r.tick(time.Minute); st != nsOver || r.p.state() != "own" {
		t.Fatalf("%s, the VM %s", st, r.p.state())
	}
}

// The image was never heard, and the machine's address answers: this time its own system
// came up, and it stays on.
func TestSeeWhyItsOwnSystemCameUpWithoutAWord(t *testing.T) {
	for _, port := range []string{"192.0.2.44:3389", "192.0.2.44:1"} {
		setDial(t, nil)
		r := newWhyRig(t)
		r.with(func(m *Manager) {
			m.Jobs["db"].SourceAfter = "shutdown"
			m.Nodes["src-db"].Machine.NICs = []inventory.NIC{{Addrs: []string{"192.0.2.44/24"}}}
		})
		r.to(nsWaits)
		answers := strings.HasSuffix(port, ":3389")
		r.p.mu.Lock()
		r.p.runs, r.p.works = "own", answers
		r.p.mu.Unlock()
		setDial(t, map[string]string{port: "accepted"})
		r.tick(nsReportIn)
		if st, end := r.tick(0); st != nsOver || end != nsSilent || r.p.state() != "own" {
			t.Fatalf("%s: %s %s, the VM %s", port, st, end, r.p.state())
		}
		r.with(func(m *Manager) {
			j := m.Jobs["db"]
			if up := j.nsSaidUp(); (up != "") != answers || (logCount(j, "was not switched off") > 0) != answers {
				t.Fatalf("%s: up %q, the record %v", port, up, j.Log)
			}
		})
	}
}

// Ended, or gone back, before the VM was touched: it stays as it is.
func TestSeeWhyEndedBeforeAnythingWasDone(t *testing.T) {
	for _, what := range []string{"see-why-end", "go-back", "delete"} {
		r := newWhyRig(t)
		hold := make(chan struct{})
		r.p.hold = hold
		if err := r.m.Action("db", "see-why", ""); err != nil {
			t.Fatal(err)
		}
		if err := r.m.Action("db", what, map[string]string{"go-back": "db"}[what]); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		close(hold)
		r.look()
		for i := 0; i < 100 && !strings.Contains(r.p.did(), "ready"); i++ {
			time.Sleep(2 * time.Millisecond)
		}
		r.with(func(*Manager) {})
		if strings.Contains(r.p.did(), "start") {
			t.Fatalf("%s: the VM was started from the image all the same: %s", what, r.p.did())
		}
	}
	// The manager is stopped then: nothing has to be put back.
	r := newWhyRig(t)
	r.with(func(m *Manager) {
		l := &NoStart{}
		l.set(nsAsks, "", r.clock.now())
		m.Jobs["db"].NoStart = l
		m.save()
	})
	r.restart()
	if st, end := r.tick(0); st != nsOver || end != nsStopped || r.p.did() != "" {
		t.Fatalf("%s %s %s", st, end, r.p.did())
	}
}

// The platform does not tell what the disks of a Windows without its tools are on: the VM
// gets back what its Windows ran on last, where its disks say that, and else what the
// cutover gave it. What the platform tells counts.
func TestSeeWhyTheDiskTypeThatNobodyShows(t *testing.T) {
	for _, c := range []struct {
		unsure bool
		bus    string
		virtio bool
	}{{true, "ide", false}, {true, "virtio", true}, {true, "", true}, {true, "scsi", true}, {false, "ide", true}} {
		r := newWhyRig(t)
		r.p.unsure = c.unsure
		r.to(nsWaits)
		if a := r.asks(KnowsLook); a.Look == nil || !a.Look.Virtio {
			t.Fatalf("%+v: the image is told %+v", c, a.Look)
		} else if code, b := r.says(a.Look.Code, `{"job":"db","bus":"`+c.bus+`"}`); code != 200 {
			t.Fatalf("%+v: %d %s", c, code, b)
		}
		if st, end := r.tick(0); st != nsOver || end != nsLooked || r.p.back.Virtio != c.virtio {
			t.Errorf("%+v: %s %s, the VM is given back %+v", c, st, end, r.p.back)
		}
	}
}

// A person goes back, and the platform does not take the image out: the VM would start from
// it, and the machine's record says that.
func TestSeeWhyGoneBackAndTheImageStays(t *testing.T) {
	r := newWhyRig(t)
	r.to(nsBack)
	if err := r.m.Action("db", "go-back", "db"); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.tick(0); st != nsOver || r.p.state() != "off+image" {
		t.Fatalf("%s, the VM is %s", st, r.p.state())
	}
	if j := r.job(); j.VM.OwnDisk || logCount(j, "take the image out of its CD drive") == 0 {
		t.Fatalf("own disk %v, the record %v", j.VM.OwnDisk, j.Log)
	}
}

// A platform that hcimig does not operate: a person starts the machine from the image, and
// hcimig reads the disks when it asks.
func TestSeeWhyByHand(t *testing.T) {
	r := newWhyRig(t)
	r.with(func(m *Manager) { m.Jobs["db"].Destination = "hand" })
	if err := r.m.Action("db", "see-why", ""); err != nil {
		t.Fatal(err)
	}
	if st, _ := r.look(); st != nsWaits {
		t.Fatalf("after the order: %s", st)
	}
	r.with(func(m *Manager) {
		if l := m.Jobs["db"].NoStart; !l.Hand || !strings.Contains(l.Detail, "start it from its hcimig boot image") {
			t.Fatalf("%+v", l)
		}
	})
	r.tick(time.Hour)
	a := r.asks(KnowsLook)
	if a.Role != "look" || !a.Look.Hand {
		t.Fatalf("%+v", a)
	}
	if code, b := r.says(a.Look.Code, `{"job":"db","found":[{"code":"relabel"}]}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	if st, end := r.look(); st != nsOver || end != nsLooked || r.p.did() != "" {
		t.Fatalf("%s %s, the platform was asked %s", st, end, r.p.did())
	}
	r.with(func(m *Manager) {
		if l := m.Jobs["db"].NoStart; !strings.Contains(l.Detail, "take the boot image out") || len(l.Found) != 1 {
			t.Fatalf("%+v", l)
		}
	})
}

// Every sentence is whole, and every one of a stop code has a name.
func TestSeeWhySentences(t *testing.T) {
	j := &Job{NoStart: &NoStart{Was: &dest.LookWas{Virtio: true}}}
	args := map[string]string{}
	for _, k := range strings.Fields("dev have want at cause class driver what where line kernel why free to vm needs") {
		args[k] = "X" + k
	}
	args["code"] = "0x7B"
	seen := map[string]bool{}
	for _, f := range nsFinds {
		if seen[f.code] {
			t.Fatalf("%s is there twice", f.code)
		}
		seen[f.code] = true
		if f.code == "adapt" {
			continue // the manager's own, below
		}
		got := nsFound(j, []LookFound{{Code: f.code, Args: args}})
		if len(got) != 1 || strings.ContainsAny(got[0].Text+got[0].Do, "{}") {
			t.Fatalf("%s: %+v", f.code, got)
		}
		if none := nsFound(j, []LookFound{{Code: f.code}}); strings.Contains(f.text, "{") && none[0].Text != nsNothing {
			t.Fatalf("%s is said without what belongs to it: %+v", f.code, none)
		}
	}
	if got := nsFound(j, []LookFound{{Code: "stop-undated", Args: map[string]string{"code": "0xDEAD"}}}); len(got) != 1 || got[0].Text != "Windows stopped with the stop code 0xDEAD" || got[0].Do != nsDoDriver {
		t.Fatalf("a stop code without a name: %+v", got)
	}
	// Windows stops with 0x7B because of a driver that is gone: that comes first. Another code has another reason.
	for code, first := range map[string]string{"0x7B": "filter", "0xD1": "stop"} {
		got := nsFound(j, []LookFound{{Code: "stop", Args: map[string]string{"code": code, "at": "T"}}, {Code: "filter", Args: args}})
		if len(got) != 2 || got[0].Code != first {
			t.Fatalf("%s: %+v", code, got)
		}
	}
	j.NoStart.Was.Virtio = false
	if got := nsFound(j, []LookFound{{Code: "stop-undated", Args: args}}); got[0].Do != nsDoGuide {
		t.Fatalf("a disk that is on IDE already: %+v", got)
	}
	// What the image sends is another machine's text: it cannot fill in for another part.
	if got := nsFound(j, []LookFound{{Code: "stopped", Args: map[string]string{"line": "see {to} and {where}"}}}); got[0].Text != "Linux stopped at its start: see {to} and {where}" {
		t.Fatalf("a line with braces: %+v", got)
	}
	// What the adaptation said before the cutover, and a person started the VM all the same.
	j.StartedAnyway = startedUnfit + startsPlain(&SourceHold{Starts: "no", Reason: "kernel 5.4 has no driver"})
	got := nsFound(j, []LookFound{{Code: "adapt", Args: args}, {Code: "mute-linux"}})
	if len(got) != 2 || got[0].Text != "before the cutover hcimig found that the copied system does not start on the new VM (kernel 5.4 has no driver)" || got[1].Code != "mute-linux" {
		t.Fatalf("the adaptation's verdict: %+v", got)
	}
	// A system that hcimig does not know: that there is none on the disks is no news.
	j.StartedAnyway, j.NotAdapted = "", "unknown"
	if got := nsFound(j, []LookFound{{Code: "no-system"}}); got[0].Text != nsNothing || got[0].Do != nsConsole {
		t.Fatalf("a system that hcimig does not know: %+v", got)
	}
}
