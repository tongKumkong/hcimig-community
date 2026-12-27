package manager

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
	"unsafe"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// again: one VM read through its platform, whose source is shut down for a
// cutover, and which is copied or cut over once more afterwards.
type again struct {
	*groupFix
	j        *Job
	src, rcv *Node
}

func newAgain(t *testing.T, platform string) *again {
	t.Helper()
	f := newGroupFix(t)
	a := &again{f, f.add("db", "", 0, "shutdown", platform, "esx-1"), f.m.Nodes["s-db"], f.m.Nodes["r-db"]}
	f.with(func(m *Manager) {
		a.src.VMRef, a.src.Knows = "vm-7", []string{KnowsSourceLook}
		m.notePower(a.src, false, time.Now())
		m.upSince = time.Now().Add(-time.Hour)
	})
	return a
}

func (a *again) do(action, arg string) {
	a.t.Helper()
	if err := a.m.Action("db", action, arg); err != nil {
		a.t.Fatalf("%s: %v", action, err)
	}
}

// says: a report of the reader about the copy that runs, whose order it has
// fetched.
func (a *again) says(r Report) {
	a.t.Helper()
	a.with(func(*Manager) {
		r.Job, r.Pass = "db", a.j.PassNo
		for i, c := range a.src.queue {
			if c.Cmd == "sync" {
				a.src.queue = append(a.src.queue[:i:i], a.src.queue[i+1:]...)
				break
			}
		}
	})
	if err := a.m.report("s-db", "ss-db", &r); err != nil {
		a.t.Fatal(err)
	}
}

func goodFinal() *transfer.SendResult {
	return &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}
}

// takes: the orders the source finds, which it takes.
func (a *again) takes() (cmds string) {
	a.with(func(m *Manager) {
		a.src.LastSeen, a.src.tookAt = time.Now(), time.Now()
		m.srcBackOnTick()
		for _, c := range a.src.queue {
			if cmds += " " + c.Cmd; c.Final {
				cmds += "-final"
			}
		}
		a.src.queue = nil
	})
	return strings.TrimSpace(cmds)
}

func (a *again) state() (state, detail string) {
	a.with(func(*Manager) { state, detail = a.j.State, a.j.Detail })
	return state, detail
}

// A cutover waits for a person: for its source, or for the customer's hook.
// The person restarts the new VM from the boot image and copies again. From
// then on its disks hold a copy that may be half written: nothing starts it,
// not the source that is found off, and not an order to start it.
func TestACopyEndsTheWaitOfTheCutoverBeforeIt(t *testing.T) {
	for _, hook := range []bool{false, true} {
		a := newAgain(t, "nutanix")
		a.do("cutover", "")
		a.finish("db", "") // told to shut down after the copy, and says nothing
		a.with(func(m *Manager) {
			if !heldForSource(a.j) {
				t.Fatalf("the cutover does not wait for its source: %s %q", a.j.State, a.j.Detail)
			}
			if hook {
				a.j.SourceHold, a.j.HookHold = nil, &HookHold{At: time.Now(), Point: hookStart, Why: "refused"}
				m.hookHeldState(a.j)
			}
		})
		a.do("reimage", "")
		a.with(func(*Manager) { a.rcv.LastSeen = time.Now() })
		a.do("sync", "")
		a.says(Report{Done: true, Error: adaptFailed})
		a.takes()
		var look string
		a.with(func(m *Manager) {
			a.j.srcWatchAt, a.j.srcLookID = time.Time{}, ""
			m.srcWatchTick()
			for _, c := range a.src.queue {
				if c.Cmd == CmdSourceLook {
					look = c.Options["id"]
				}
			}
			a.src.queue = nil
		})
		if look != "" {
			a.says(Report{SourceLook: &SourceLook{ID: look, State: "off", At: time.Now()}})
		}
		for i := 0; i < 50 && len(a.drv.did("start")) == 0; i++ {
			time.Sleep(2 * time.Millisecond)
		}
		if l := a.drv.did("start"); len(l) != 0 {
			t.Fatalf("hook %v: the new VM was started from a copy that failed", hook)
		}
		for _, arg := range []string{"", "source-confirmed", "without-hook"} {
			if err := a.m.Action("db", "boot", arg); err == nil || len(a.drv.did("start")) != 0 {
				t.Fatalf("hook %v: %q starts the new VM from a copy that failed: %v", hook, arg, err)
			}
		}
		a.with(func(*Manager) {
			if cutoverHeld(a.j) || a.j.SourceHold != nil || a.j.HookHold != nil {
				t.Fatalf("hook %v: still held: %+v %+v", hook, a.j.SourceHold, a.j.HookHold)
			}
		})
	}
}

// A cutover that is refused leaves what the one before it left: the source
// that is off for it is still put back.
func TestARefusedCutoverKeepsWhatTheSourceNeedsBack(t *testing.T) {
	// Held with its source off; its new VM is on its own disk, so that a
	// copy cannot start.
	c := newGiveUpCase(t)
	shut := time.Now().UTC()
	_, src, _ := c.held("db", "shutdown", func(j *Job) {
		j.SrcOffFirst, j.SrcOffFinal = true, "off"
		j.SrcNetShut, j.SrcNetKeep = &shut, true
	})
	if err := c.m.Action("db", "cutover", ""); err == nil {
		t.Fatal("a cutover started whose new VM does not report")
	}
	c.m.mu.Lock()
	if j := c.m.Jobs["db"]; j.SrcNetShut == nil || !j.SrcNetKeep {
		t.Error("a refused cutover forgot since when the source's network is shut")
	}
	c.m.mu.Unlock()
	j := c.stop("db")
	c.m.mu.Lock()
	line, told := j.Detail, told(src, "start-source") != nil
	c.m.mu.Unlock()
	if !told || !strings.Contains(line, "The source VM is started again through its platform") {
		t.Fatalf("given up after a refused cutover: told to start %v, %q", told, line)
	}
	// Told to start again, and not heard yet.
	r := newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("the cutover did not happen", []string{"start-source"}, "is started again through its platform")
	r.m.mu.Lock()
	r.m.Nodes[r.j.Receiver].LastSeen = time.Now().Add(-time.Hour)
	r.m.mu.Unlock()
	if err := r.m.Action(r.j.ID, "cutover", ""); err == nil {
		t.Fatal("a cutover started whose new VM does not report")
	}
	r.clk.add(srcBackAgain)
	r.want("not answered", []string{"start-source"}, "is started again through its platform")
}

// What the start of a cutover clears of the record is all put back when that cutover is
// refused: every field of a job is set, and none may be missing afterwards.
func TestARefusedCutoverPutsBackAllThatItCleared(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src", "192.0.2.10", false, "Ubuntu 22.04")
	src.Machine.MachineID = "dmi=1"
	j := &Job{}
	v := reflect.ValueOf(j).Elem()
	fillAll(v, 3)
	// "answer_look" "off" clears what is known of the source's ports and users, and asks nobody.
	j.ID, j.Destination, j.SourceNode, j.State, j.Params = "erp", "d", src.ID, "synced", map[string]string{"answer_look": "off"}
	before := map[string]interface{}{}
	each := func(f func(name string, now interface{})) {
		for i := 0; i < v.NumField(); i++ {
			if v.Field(i).Kind() != reflect.Func {
				f(v.Type().Field(i).Name, fieldOf(v, i).Interface())
			}
		}
	}
	each(func(name string, now interface{}) { before[name] = now })
	changed := func() (l []string) {
		each(func(name string, now interface{}) {
			if !reflect.DeepEqual(before[name], now) {
				l = append(l, name)
			}
		})
		sort.Strings(l)
		return l
	}
	back := j.asItWas()
	j.cutoverAsked(time.Now())
	m.cutoverBegins(j)
	m.answerBeforeStart(j)
	if n := len(changed()); n < 40 {
		t.Fatalf("the case: the start of a cutover changed %d fields only: %v", n, changed())
	}
	back()
	// A cutover no longer follows a copy, and the looks at the source's address begin anew
	// by themselves.
	if got := strings.Join(changed(), " "); got != "ThenCutover between offWatch" {
		t.Errorf("not as it was after a refused cutover: %s", got)
	}
}

// fieldOf: a field of a struct, to read and to set, also one that is not exported.
func fieldOf(v reflect.Value, i int) reflect.Value {
	f := v.Field(i)
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
}

// fillAll sets everything in v to something else than nothing.
func fillAll(v reflect.Value, deep int) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Ptr:
		if v.Set(reflect.New(v.Type().Elem())); deep > 0 {
			fillAll(v.Elem(), deep-1)
		}
	case reflect.Slice:
		if v.Set(reflect.MakeSlice(v.Type(), 1, 1)); deep > 0 {
			fillAll(v.Index(0), deep-1)
		}
	case reflect.Map:
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillAll(k, 0)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(k, e)
	case reflect.Struct:
		if v.Type() == reflect.TypeOf(time.Time{}) {
			v.Set(reflect.ValueOf(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)))
			return
		}
		for i := 0; i < v.NumField(); i++ {
			fillAll(fieldOf(v, i), deep)
		}
	}
}

// cutAgain: a person cuts the machine over again, and the copy before the
// final one ends well, when there is one.
func (r *backRig) cutAgain() {
	r.t.Helper()
	r.m.mu.Lock()
	r.src.LastSeen, r.m.Nodes[r.j.Receiver].LastSeen = time.Now(), time.Now()
	r.m.mu.Unlock()
	if err := r.m.Action(r.j.ID, "cutover", ""); err != nil {
		r.t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		r.m.mu.Lock()
		st := r.j.State
		r.m.mu.Unlock()
		if st != "syncing" {
			break
		}
		r.says(Report{Done: true, Result: &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 1 << 30, Blocks: 1 << 10, Unchanged: 1 << 10}}}})
	}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.src.queue = nil
	if r.j.State != "cutover" {
		r.t.Fatalf("no final copy: %s %q", r.j.State, r.j.Detail)
	}
}

// The source was shut down for a cutover that did not happen, and nothing
// said yet that it was started again, when the next cutover begins. Its
// reader, started anew since, finds it off and cannot know why. hcimig does:
// when this one does not happen either, the source is put back.
func TestTheNextCutoverKnowsWhoShutTheSourceDown(t *testing.T) {
	r := newBackRig(t, "shutdown")
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("the cutover did not happen", []string{"start-source"}, "is started again through its platform")
	r.cutAgain()
	r.says(Report{SourceWasOff: true})
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "was-off", SourceWasOff: true})
	r.want("nor did the next one", []string{"start-source"}, "is started again through its platform", "hcimig did not shut it down")
	// The same for its network cards: the reader finds them disconnected and
	// names none.
	r = newBackRig(t, "disconnect")
	r.says(Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}})
	r.says(Report{Done: true, Error: adaptFailed})
	r.want("the cutover did not happen", []string{"reconnect-source"}, "has its network cards connected again")
	r.cutAgain()
	r.says(Report{SourceNetOff: &NetOff{}})
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "net-off", SourceNetOff: &NetOff{}})
	r.want("nor did the next one", []string{"reconnect-source"}, "has its network cards connected again")
	if a := r.j.SrcBackAsk; a == nil || len(a.Cards) != 1 {
		t.Fatalf("the cards to connect: %+v", a)
	}
	// And the one after that shuts it down, its cards still off: it is
	// started, and then connected.
	r.j.setAfter("shutdown")
	r.cutAgain()
	r.says(Report{SourceOff: true})
	r.says(Report{Done: true, Error: adaptFailed, SourceDone: "off", SourceOff: true})
	r.want("nor did the third", []string{"start-source"}, "is started again through its platform")
	r.want("not answered yet", nil, "is started again through its platform")
	r.answers(trace.PhOK, "", nil)
	r.want("it runs", []string{"reconnect-source"}, "has its network cards connected again")
	if a := r.j.SrcBackAsk; a == nil || len(a.Cards) != 1 {
		t.Fatalf("the cards to connect after the start: %+v", a)
	}
}

// The final copy broke off and is about to be tried again, the source off
// for it, when a person asks for the cutover: nothing is copied first "while
// the source keeps running".
func TestNoCopyComesFirstWithTheSourceOffForTheCutover(t *testing.T) {
	a := newAgain(t, "vmware")
	a.with(func(*Manager) { // a machine with a record, copied well an hour ago
		a.j.Memo = &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{"cid"}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}}
		a.j.Params = map[string]string{"change_record": RecordTrusted}
		a.j.Passes = []Pass{{OK: true, Start: time.Now().Add(-10 * time.Minute), Seconds: 100, Changed: 95000 << 20, Compared: 2 << 40}}
	})
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	a.says(Report{Done: true, Error: "connection reset by peer"})
	a.with(func(m *Manager) {
		now := time.Now()
		if n := m.nextRound(a.j, now, time.Time{}, now); a.j.RetryAt == nil || !a.j.SrcOffFirst || n.what != "catch-up" {
			t.Fatalf("not the case this test is about: %v %v %+v", a.j.RetryAt, a.j.SrcOffFirst, n)
		}
	})
	a.do("cutover", "")
	if st, d := a.state(); st != "cutover" {
		t.Fatalf("a copy comes first with the source off: %s %q\n%s", st, d, strings.Join(a.j.Log, "\n"))
	}
}

// The final copy is tried again; meanwhile somebody started the source, and
// this time it could not be shut down: the copy read a source that runs. It
// is told to go off after the copy, and the new VM waits for that.
func TestARetryThatFoundTheSourceAtWork(t *testing.T) {
	for _, first := range []Report{{SourceOff: true}, {SourceWasOff: true}} {
		retryFindsTheSourceAtWork(t, first)
	}
}

func retryFindsTheSourceAtWork(t *testing.T, first Report) {
	t.Helper()
	a := newAgain(t, "vmware")
	off := a.newVMOnlyAfterSource()
	a.do("cutover", "")
	a.says(first)
	a.says(Report{Done: true, Error: "connection reset by peer"})
	a.with(func(m *Manager) {
		if a.j.RetryAt == nil {
			t.Fatalf("not tried again: %s %q", a.j.State, a.j.Detail)
		}
		past := time.Now().Add(-time.Second)
		a.j.RetryAt = &past
		m.runRetry(a.j)
	})
	if got := a.takes(); !strings.HasSuffix(got, "sync-final") {
		t.Fatalf("orders: %s", got)
	}
	go a.goesOffWhenTold(off)
	a.says(Report{Done: true, Result: goodFinal(), SourceDone: "nothing", SourcePower: "on", SourcePowerAt: time.Now()})
	if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
		t.Fatalf("%s %q; the source was told to go off: %v", st, d, *off)
	}
}

// newVMOnlyAfterSource: from now on the start of the new VM is a fault while
// the source is not off (under the manager's lock).
func (a *again) newVMOnlyAfterSource() (off *bool) {
	off = new(bool)
	drv := &lookDriver{groupDriver: a.drv, power: func() (string, error) { return "stopped", nil }}
	drv.onStart = func() {
		a.with(func(*Manager) {
			if !*off {
				a.t.Error("the new VM was started beside its source")
			}
		})
	}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	SourceOffWait = 10 * time.Second // (newGroupFix puts it back)
	return off
}

// goesOffWhenTold: the reader fetches the order to take the source off while
// the manager waits for its word, and does it.
func (a *again) goesOffWhenTold(off *bool) {
	for i, told := 0, false; i < 5000 && !told; i++ {
		a.with(func(m *Manager) {
			for _, c := range a.src.queue {
				if told = c.Cmd == "shutdown-source" || c.Cmd == "disconnect-source"; told {
					*off, a.src.queue, a.src.tookAt = true, nil, time.Now()
					m.sourceOffEvent(a.j, &trace.Event{T: time.Now(), Step: "power.source-off", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo})
					break
				}
			}
		})
		time.Sleep(time.Millisecond)
	}
}

// A cutover did not happen and its source is told to come back; a person cuts
// over again at once. The source runs by then, and is just starting, so it
// cannot be shut down (or taken off the network) before this final copy, which
// reads it at work. Whatever its reader has to say on that (one that reads
// through a platform that is not asked for the VM's power says none; one of the
// release before says nothing of a shutdown that failed), the source goes off
// before the new VM starts.
func TestACutoverThatFindsItsSourceBackAtWork(t *testing.T) {
	on := Report{SourcePower: "on", SourcePowerAt: time.Now().Add(time.Hour)}
	for _, c := range []struct {
		name, platform, after string
		off, end              Report
	}{
		{"shut down, VMware", "vmware", "shutdown", Report{SourceOff: true}, Report{SourceDone: "unsure", SourcePower: on.SourcePower, SourcePowerAt: on.SourcePowerAt}},
		{"shut down, SCP", "scp", "shutdown", Report{SourceOff: true}, Report{SourceDone: "unsure"}},
		{"shut down, VMware, the release before", "vmware", "shutdown", Report{SourceOff: true}, on},
		{"shut down, SCP, the release before", "scp", "shutdown", Report{SourceOff: true}, Report{}},
		{"off the network", "vmware", "disconnect", Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}}, Report{SourceDone: "nothing"}},
		{"off the network, the release before", "vmware", "disconnect", Report{SourceNetOff: &NetOff{Cards: []NetCard{{ID: "4000"}}}}, on},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newAgain(t, c.platform)
			a.with(func(*Manager) { a.j.setAfter(c.after) })
			off := a.newVMOnlyAfterSource()
			a.do("cutover", "")
			a.says(c.off)
			c.off.Done, c.off.Error = true, adaptFailed
			a.says(c.off)
			if got := a.takes(); got != "start-source" && got != "reconnect-source" {
				t.Fatalf("orders to the source: %q", got)
			}
			a.do("cutover", "")
			if st, _ := a.state(); st == "syncing" { // the copy before the final one
				a.says(Report{Done: true, Result: &transfer.SendResult{Disks: []transfer.DiskStats{{Size: 1 << 30, Blocks: 1 << 10, Unchanged: 1 << 10}}}})
			}
			if got := a.takes(); !strings.HasSuffix(got, "sync-final") {
				st, d := a.state()
				t.Fatalf("orders: %q, %s %q", got, st, d)
			}
			go a.goesOffWhenTold(off)
			c.end.Done, c.end.Result = true, goodFinal()
			a.says(c.end)
			if st, d := a.state(); st != "done" || !*off || len(a.drv.did("start")) != 1 {
				t.Fatalf("%s %q; the source was told to go off: %v", st, d, *off)
			}
		})
	}
}

// The manager stops while the new VM of a cutover starts whose source was
// shut down before the final copy, and the platform says later that the new
// VM is off; or a person looks, and says so. The source is put back, and the
// new VM is not started from that copy any more.
func TestTheSourceIsPutBackAfterAStartThatDidNotHappen(t *testing.T) {
	old, takes := startLookEvery, startTakes
	startLookEvery, startTakes = time.Millisecond, 0
	defer func() { startLookEvery, startTakes = old, takes }()
	for _, person := range []bool{false, true} {
		a := newAgain(t, "vmware")
		stopped := filepath.Join(t.TempDir(), "data")
		drv := &lookDriver{groupDriver: a.drv, power: func() (string, error) {
			if person {
				return "", errors.New("no route to host")
			}
			return "stopped", nil
		}}
		drv.onStart = func() { copyTree(t, filepath.Join(a.dir, "data"), stopped) }
		dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
		a.do("cutover", "")
		a.says(Report{SourceOff: true})
		a.says(Report{Done: true, Result: goodFinal(), SourceDone: "off", SourceOff: true})
		if st, d := a.state(); st != "done" {
			t.Fatalf("%s %q", st, d)
		}
		if _, err := os.Stat(stopped); err != nil {
			t.Fatal(err)
		}
		m, err := New(Config{DataDir: stopped, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(a.dir, "dist"), LogOut: io.Discard})
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		under := func(fn func()) { m.mu.Lock(); defer m.mu.Unlock(); fn() }
		if person {
			if err := m.Action("db", "stop", ""); err != nil {
				t.Fatal(err)
			}
		}
		asked, line := 0, ""
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && asked == 0; time.Sleep(2 * time.Millisecond) {
			under(func() {
				m.Nodes["s-db"].LastSeen = time.Now()
				m.startLookTick()
				m.srcBackOnTick()
				for _, c := range m.Nodes["s-db"].queue {
					if c.Cmd == "start-source" {
						asked++
					}
				}
				line = m.Jobs["db"].Detail
			})
			if line != "" && !strings.Contains(line, "the platform is asked") && asked == 0 && person {
				break
			}
		}
		if asked != 1 {
			t.Fatalf("person %v: the source is told %d times to start again: %q", person, asked, line)
		}
		n := len(a.drv.did("start"))
		if err := m.Action("db", "boot", ""); err == nil || len(a.drv.did("start")) != n {
			t.Fatalf("person %v: the new VM is started from the old copy beside its source: %v", person, err)
		}
	}
}

// The new VM of a cutover that waited for its source is started: that order
// too is on disk before it is given. A manager that is started again right
// after it asks the platform, and does not switch a new VM off that runs.
func TestStartOfAHeldVMIsOnDiskFirst(t *testing.T) {
	a := newAgain(t, "nutanix")
	onDisk := ""
	drv := &lookDriver{groupDriver: a.drv, power: func() (string, error) { return "stopped", nil }}
	drv.onStart = func() {
		b, _ := os.ReadFile(filepath.Join(a.dir, "data", "state", "jobs", "db.json"))
		onDisk = string(b)
	}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	a.do("cutover", "")
	a.finish("db", "")
	a.with(func(*Manager) {
		if !heldForSource(a.j) {
			t.Fatalf("the cutover does not wait for its source: %s %q", a.j.State, a.j.Detail)
		}
	})
	a.do("boot", "source-confirmed")
	if st, d := a.state(); st != "done" || !strings.Contains(onDisk, `"start_ordered"`) {
		t.Fatalf("%s %q; the order was not on disk when it was given:\n%s", st, d, onDisk)
	}
}

// The platform does not start the new VM at once and is asked again. Nothing serves
// meanwhile, and somebody may start the source: it is looked at before each further
// order, and the new VM is not started beside it.
func TestAStartThatIsTriedAgainLooksAtTheSource(t *testing.T) {
	defer func(w time.Duration) { srcLookWait = w }(srcLookWait)
	for _, c := range []struct {
		name       string
		answers    bool
		on, starts bool
	}{
		{"somebody started it", true, true, false},
		{"it is still off", true, false, true},
		{"its reader does not answer", false, false, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := newAgain(t, "vmware")
			drv := &lookDriver{groupDriver: a.drv, power: func() (string, error) { return "stopped", nil }}
			a.drv.startErr["db"] = errors.New("not enough memory on any node")
			drv.onStart = func() { // (the first order is refused)
				if len(a.drv.did("start-refused")) > 0 {
					a.drv.mu.Lock()
					delete(a.drv.startErr, "db")
					a.drv.mu.Unlock()
				}
			}
			dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
			a.do("cutover", "")
			a.says(Report{SourceOff: true})
			if srcLookWait = 20 * time.Millisecond; c.answers {
				srcLookWait = 5 * time.Second
				defer a.looksAre(c.on)()
			}
			a.says(Report{Done: true, Result: goodFinal(), SourceDone: "off", SourceOff: true})
			st, d := a.state()
			if n := len(a.drv.did("start")); c.starts {
				if st != "done" || n != 1 {
					t.Fatalf("%s %q, started %d times", st, d, n)
				}
				return
			} else if st != "failed" || n != 0 || a.j.SrcStarted == nil || !strings.Contains(d, "not enough memory") || !strings.Contains(d, "again after the final copy, not by hcimig") || !strings.Contains(d, "cut over again") || strings.Contains(d, "Start it here") {
				t.Fatalf("beside a source that runs: %s %q, started %d times", st, d, n)
			}
			if err := a.m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "not off now") || len(a.drv.did("start")) != 0 {
				t.Fatalf("on a person's word, beside a source that runs: %v", err)
			}
		})
	}
}

// refusedStart: the platform did not start the new VM at the end of a cutover, its
// source is off, and a person decides.
func refusedStart(t *testing.T) *again {
	t.Helper()
	a := newAgain(t, "vmware")
	a.drv.startErr["db"] = errors.New("not enough memory on any node")
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	a.says(Report{Done: true, Result: goodFinal(), SourceDone: "off", SourceOff: true})
	st, d := a.state()
	if n := len(a.drv.did("start-refused")); st != "failed" || n != len(startAgain)+1 || !strings.Contains(d, "not enough memory") || !strings.Contains(d, "The source was shut down for this cutover and stays off") {
		t.Fatalf("asked %d times, %s %q", n, st, d)
	}
	if got := a.takes(); got != "source-look" { // the question whether it is still off
		t.Fatalf("orders to the source while a person decides: %q", got)
	}
	return a
}

// The platform does not start the new VM at the end of a cutover, its source
// off: it is asked again; then a person decides, who is told that the source
// is off. Start asks the platform first whether the new VM runs by now (it is
// not switched off again), and looks at the source; Stop gives the cutover up
// and puts the source back.
func TestAStartThatThePlatformRefuses(t *testing.T) {
	defer func(w time.Duration) { srcLookWait = w }(srcLookWait)
	srcLookWait = 20 * time.Millisecond // no reader answers here
	refused := refusedStart
	t.Run("given up", func(t *testing.T) {
		a := refused(t)
		a.drv.power["db"] = "stopped"
		a.do("stop", "")
		if got := a.takes(); got != "start-source" {
			_, d := a.state()
			t.Fatalf("orders to the source: %q, %q", got, d)
		}
		for i := 0; i < 500 && len(a.drv.did("reimage")) == 0; i++ {
			time.Sleep(2 * time.Millisecond)
		}
		if n := len(a.drv.did("reimage")); n != 1 {
			t.Fatalf("the new VM was restarted from the image %d times", n)
		}
		if err := a.m.Action("db", "boot", ""); err == nil {
			t.Fatal("the new VM is started from the old copy beside its source")
		}
	})
	t.Run("given up while it runs", func(t *testing.T) {
		for _, c := range [][2]string{{"stop", ""}, {"reimage", ""}, {"delete", ""}, {"delete", "with-vm"}} {
			a := refused(t)
			a.drv.power["db"] = "running"
			if err := a.m.Action("db", c[0], c[1]); err == nil || !strings.Contains(err.Error(), "the platform started the new VM after all") {
				t.Fatalf("%v: nobody is told: %v", c, err)
			}
			if st, d := a.state(); st != "done" || a.takes() != "" || len(a.drv.did("reimage")) != 0 {
				t.Fatalf("%v: %s %q, restarted from the image %d times", c, st, d, len(a.drv.did("reimage")))
			}
		}
	})
	t.Run("given up while the platform does not answer", func(t *testing.T) {
		a := refused(t)
		dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return noPower{a.drv}, nil })
		if err := a.m.Action("db", "stop", ""); err == nil || !strings.Contains(err.Error(), "Look on the platform") || a.takes() != "" {
			t.Fatalf("the source is told without a word on the new VM: %v", err)
		}
		a.do("stop", "") // the person looked
		if got := a.takes(); got != "start-source" {
			t.Fatalf("orders to the source: %q", got)
		}
	})
	t.Run("started meanwhile", func(t *testing.T) {
		a := refused(t)
		a.drv.power["db"] = "running"
		a.do("boot", "")
		if st, d := a.state(); st != "done" || len(a.drv.did("switch")) != 1 || a.j.StartRefused != "" {
			t.Fatalf("%s %q, switched %d times", st, d, len(a.drv.did("switch")))
		}
	})
	t.Run("the manager stops while it is started once more", func(t *testing.T) {
		every := startLookEvery
		startLookEvery = 0
		defer func() { startLookEvery = every }()
		for _, hook := range []bool{false, true} {
			a := refused(t)
			a.drv.power["db"] = "stopped"
			a.with(func(*Manager) {
				old := time.Now().Add(-2 * startTakes)
				a.j.StartOrdered, a.j.Detail = &old, startUnknownText
				if hook {
					a.j.StartRefused, a.j.HookHold = "", &HookHold{At: old, Point: hookStart, Why: "refused"}
				}
			})
			line, held := startUnknownText, false
			for i := 0; i < 500 && strings.Contains(line, startUnknownText); i++ {
				a.with(func(m *Manager) {
					m.startLookTick()
					line, held = a.j.Detail, cutoverHeld(a.j)
				})
				time.Sleep(2 * time.Millisecond)
			}
			if !held || !strings.Contains(line, "stays off while the cutover waits") {
				t.Fatalf("hook %v: held %v, %q", hook, held, line)
			}
		}
	})
	t.Run("started here", func(t *testing.T) {
		a := refused(t)
		a.drv.power["db"] = "stopped"
		delete(a.drv.startErr, "db")
		a.do("boot", "")
		if st, d := a.state(); st != "done" || len(a.drv.did("start")) != 1 {
			t.Fatalf("%s %q, started %d times", st, d, len(a.drv.did("start")))
		}
	})
}

// The reader's first word on the source is heard only after the end of the
// copy, which said the same: the cutover has gone on, and waits for its hook,
// or for its application group.
func TestAWordOnTheSourceAfterTheCopysEnd(t *testing.T) {
	a := newAgain(t, "vmware")
	a.with(func(m *Manager) {
		m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: "hook.example", Set: time.Now()}}}
	})
	a.do("cutover", "")
	a.says(Report{Done: true, Result: goodFinal(), SourceDone: "off", SourceOff: true})
	a.with(func(*Manager) {
		if a.j.HookHold == nil || a.j.CutSrc != "off" || a.j.SrcOffFirst {
			t.Fatalf("before it: %s %q, source %q", a.j.State, a.j.Detail, a.j.CutSrc)
		}
	})
	a.says(Report{SourceOff: true})
	a.with(func(*Manager) {
		if a.j.SrcOffFirst {
			t.Error("the source counts as shut down for a copy that is still to come")
		}
		a.j.State, a.j.HookHold, a.j.GroupWait, a.j.Detail = "cutover", nil, &GroupWait{}, "ready"
	})
	a.says(Report{SourceOff: true})
	if _, d := a.state(); d != "ready" {
		t.Errorf("a machine that waits for its group says %q", d)
	}
}

// The new VM could not be switched to its own disk, so the source, shut down
// for the cutover, is started again. From then on that copy is old: "start
// the new VM" is no way on any more, it would run beside its source.
func TestNoStartFromACopyWhoseSourceWorksOn(t *testing.T) {
	a := newAgain(t, "vmware")
	drv := &noSwitch{groupDriver: a.drv}
	dest.Register(a.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	a.says(Report{Done: true, Result: goodFinal(), SourceDone: "off", SourceOff: true})
	if st, d := a.state(); st != "failed" || !strings.Contains(d, "could not be switched") {
		t.Fatalf("%s %q", st, d)
	}
	if got := a.takes(); got != "start-source" {
		t.Fatalf("orders to the source: %q", got)
	}
	drv.ok = true
	if err := a.m.Action("db", "boot", ""); err == nil || len(a.drv.did("start")) != 0 {
		t.Fatalf("the new VM is started beside its source: %v", err)
	}
	for i := 0; i < 500 && len(a.drv.did("reimage")) == 0; i++ {
		time.Sleep(2 * time.Millisecond)
	}
	if len(a.drv.did("reimage")) != 1 {
		t.Fatal("the new VM was not restarted from the image")
	}
}

// noPower: a destination that does not say whether a VM runs.
type noPower struct{ *groupDriver }

func (noPower) Power(*dest.VM) (string, error) { return "", errors.New("no answer in 30s") }

// noSwitch: a destination that refuses to switch a VM to its own disk.
type noSwitch struct {
	*groupDriver
	ok bool
}

func (d *noSwitch) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	if !d.ok {
		return errors.New("the VM is locked by another task")
	}
	return d.groupDriver.BootDisk(vm, o)
}

// The hand-over to SCP failed and a person has the cutover go on hours later.
// Its source was off for it, and may have been started since: it is looked at
// first. And what stops there waits like any cutover that stops: the machine
// is not "done" with nothing at work.
func TestACutoverThatGoesOnAfterAFailedHandOver(t *testing.T) {
	pending := func(t *testing.T, set func(a *again)) *again {
		a := newAgain(t, "vmware")
		a.with(func(m *Manager) {
			a.j.Target = &Target{SCP: "scp", Pool: "p", Tenant: "t1", TenantName: "tenant-one"}
			a.j.SCP = &Handover{State: "failed", Pending: true, Error: "quota"}
			a.j.Passes = append(a.j.Passes, Pass{OK: true, Final: true, Finalized: true, Start: time.Now().Add(-3 * time.Hour), Seconds: 60})
			a.j.State, a.j.SrcOffFirst, a.j.SrcOffFinal = "done", true, "off"
			a.src.LastSeen = time.Now()
			set(a)
		})
		return a
	}
	t.Run("the source runs again", func(t *testing.T) {
		a := pending(t, func(*again) {})
		defer fakeLookReader(a.m, a.src, func() *SourceLook { return &SourceLook{On: true, State: "poweredOn", Cards: true, At: time.Now()} })()
		err := a.m.Action("db", "start-anyway", "")
		st, d := a.state()
		if err == nil || len(a.drv.did("start")) != 0 || st != "failed" || !strings.Contains(d, "the source was started after the final copy, not by hcimig") {
			t.Fatalf("started beside its source: %v, %s %q, started %v", err, st, d, a.drv.did("start"))
		}
		if !cutoverHeld(a.j) {
			t.Fatal("nobody is asked what to do")
		}
	})
	t.Run("the platform refuses the start", func(t *testing.T) {
		a := pending(t, func(a *again) {
			a.drv.startErr["db"], a.drv.power["db"] = errors.New("not enough memory on any node"), "stopped"
		})
		defer fakeLookReader(a.m, a.src, func() *SourceLook { return &SourceLook{State: "poweredOff", Cards: true, At: time.Now()} })()
		err := a.m.Action("db", "start-anyway", "")
		if st, d := a.state(); err == nil || st != "failed" || !strings.Contains(d, "not enough memory") || !strings.Contains(d, "stays off while the cutover waits") {
			t.Fatalf("%v, %s %q", err, st, d)
		}
		a.do("stop", "")
		if got := a.takes(); got != "start-source" {
			t.Fatalf("given up, and the source is told %q", got)
		}
	})
	// Given up, or taken off the list, it would be powered off under its users and its
	// source started.
	t.Run("somebody started the new VM on the platform", func(t *testing.T) {
		a := pending(t, func(a *again) { a.j.VM.OwnDisk, a.drv.power["db"] = true, "running" })
		defer fakeLookReader(a.m, a.src, func() *SourceLook { return &SourceLook{State: "poweredOff", Cards: true, At: time.Now()} })()
		for _, action := range []string{"stop", "delete"} {
			if err := a.m.Action("db", action, ""); err == nil || !strings.Contains(err.Error(), "Somebody started it on the platform") || !strings.Contains(err.Error(), "choose Start outside the tenant") {
				t.Errorf("%s: %v", action, err)
			}
		}
		if got := a.takes(); got != "" || len(a.drv.did("reimage")) != 0 {
			t.Fatalf("the source is told %q, restarted from the image: %v", got, a.drv.did("reimage"))
		}
		a.do("start-anyway", "")
		a.with(func(*Manager) {
			if a.j.State != "done" || handOverOpen(a.j) {
				t.Errorf("a person keeps the new VM: %s %q", a.j.State, a.j.Detail)
			}
		})
	})
	t.Run("all is well", func(t *testing.T) {
		a := pending(t, func(*again) {})
		defer fakeLookReader(a.m, a.src, func() *SourceLook { return &SourceLook{State: "poweredOff", Cards: true, At: time.Now()} })()
		a.do("start-anyway", "")
		if st, d := a.state(); st != "done" || len(a.drv.did("start")) != 1 || !strings.Contains(d, "cut over and started under the admin project") {
			t.Fatalf("%s %q, started %v", st, d, a.drv.did("start"))
		}
	})
}

// A cutover waits for a person because the copied system may not start, its
// source off for it. The interval that its wave is given meanwhile starts no
// copy: that would write over the final copy, and nobody would be asked any
// more. A person who copies again has decided: the source comes back first,
// and the copy waits for that.
func TestACopyWaitsUntilTheSourceIsBack(t *testing.T) {
	a := newAgain(t, "vmware")
	a.do("cutover", "")
	a.says(Report{SourceOff: true})
	r := goodFinal()
	r.FinalizeLog += "\n[finalize] RESULT starts=no|no driver of the new VM's disk"
	a.says(Report{Done: true, Result: r, SourceDone: "off", SourceOff: true})
	a.with(func(m *Manager) {
		if !cutoverHeld(a.j) || !heldBeforeSwitch(a.j) {
			t.Fatalf("not the case this test is about: %s %q", a.j.State, a.j.Detail)
		}
		a.j.Wave = "w1"
		a.j.setGave("interval", true)
		a.j.NextSync = time.Now().Add(-time.Minute) // of the copies before
		m.waveReapply(&Wave{Name: "w1"}, &Wave{Name: "w1", IntervalMin: 60})
		a.j.NextSync = time.Now().Add(-time.Second)
	})
	a.m.schedulerTick()
	a.with(func(*Manager) {
		if !cutoverHeld(a.j) || a.j.State != "failed" {
			t.Fatalf("the schedule took the cutover away from the person: %s %q", a.j.State, a.j.Detail)
		}
	})
	a.takes()
	a.do("sync", "")
	if st, d := a.state(); st == "syncing" || !strings.HasPrefix(d, "waits: the source is being started again") {
		t.Fatalf("the copy runs with the source off: %s %q", st, d)
	}
	if got := a.takes(); got != "start-source" {
		t.Fatalf("orders to the source: %q", got)
	}
	a.with(func(m *Manager) {
		m.sourceWaitTick()
		if a.j.State == "syncing" {
			t.Fatal("the copy did not wait for the answer")
		}
		m.backSourceEvent(a.j, &trace.Event{T: time.Now(), Step: "power.source-on", Role: "source", Ph: trace.PhOK, Pass: a.j.PassNo})
		m.sourceWaitTick()
		if a.j.State != "syncing" || a.j.SrcOffFirst {
			t.Fatalf("the source is on again, and the copy: %s %q", a.j.State, a.j.Detail)
		}
	})
}

// The copy before a cutover waits for its reader, which does not come back:
// the cutover is over too. A copy a person asks for the next morning is a
// copy, and no cutover follows it.
func TestNoCutoverFollowsACopyThatNeverStarted(t *testing.T) {
	a := newAgain(t, "vmware")
	a.with(func(m *Manager) {
		now, since := time.Now(), time.Now().Add(-readerWaitMax-time.Minute)
		a.j.State, a.j.ReaderWait = "synced", &since
		a.j.copyComesFirst(now, 0)
		a.src.LastSeen = now.Add(-time.Hour)
		m.readerWaitTick()
		if a.j.ReaderWait != nil || a.j.ThenCutover || !strings.Contains(a.j.Detail, "is not started") {
			t.Errorf("waits %v, a cutover follows the next copy %v, %q", a.j.ReaderWait, a.j.ThenCutover, a.j.Detail)
		}
	})
}

// The order that takes a source off waits until what it is part of is on disk:
// the state counts as changed when it is given.
func TestAnOrderToGoOffIsWrittenDownFirst(t *testing.T) {
	a := newAgain(t, "nutanix")
	a.m.Flush()
	a.with(func(m *Manager) {
		if told := m.sourceOff(a.j, a.src); !told || !a.src.lastingWaits() || m.onDisk() {
			t.Errorf("told %v, an order that waits for the disk %v, everything on disk %v", told, a.src.lastingWaits(), m.onDisk())
		}
	})
}

// A machine that is taken off the list while its cutover waits, its source off
// for that cutover: the source is put back, as when the cutover is given up.
func TestAMachineThatIsRemovedGivesItsSourceBack(t *testing.T) {
	c := newGiveUpCase(t)
	_, src, _ := c.held("db", "shutdown", func(j *Job) { j.SrcOffFirst, j.SrcOffFinal = true, "off" })
	if err := c.m.Action("db", "delete", ""); err != nil {
		t.Fatal(err)
	}
	c.m.mu.Lock()
	told := told(src, "start-source") != nil
	c.m.mu.Unlock()
	if !told {
		t.Error("held by its hook: the source stays off, and nothing knows of it any more")
	}
	a := newAgain(t, "vmware") // cut over, and its hand-over to SCP failed
	a.with(func(*Manager) {
		a.j.State, a.j.SrcOffFirst, a.j.SCP = "done", true, &Handover{State: "failed", Pending: true}
		a.src.queue = nil
	})
	a.do("delete", "")
	if got := a.takes(); got != "start-source" {
		t.Errorf("its hand-over failed: orders to the source: %q", got)
	}
}
