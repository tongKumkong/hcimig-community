package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// groupDriver is a destination hcimig operates: it records what a cutover
// asks of it, in order, and answers the question whether a VM runs.
type groupDriver struct {
	mu       sync.Mutex
	calls    []string
	startErr map[string]error
	stopErr  map[string]error
	power    map[string]string
}

func (d *groupDriver) Check(*dest.VMSpec) error { return nil }
func (d *groupDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	return &dest.VM{ID: s.Name, Name: s.Name}, nil
}
func (d *groupDriver) BootImage(*dest.VM, *dest.VMSpec) error { return nil }
func (d *groupDriver) Manual() bool                           { return false }
func (d *groupDriver) note(s string) {
	d.mu.Lock()
	d.calls = append(d.calls, s)
	d.mu.Unlock()
}
func (d *groupDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	d.note("switch " + vm.Name)
	if o.Start {
		return d.Start(vm)
	}
	return nil
}
func (d *groupDriver) Start(vm *dest.VM) error {
	d.mu.Lock()
	err := d.startErr[vm.Name]
	d.mu.Unlock()
	if err != nil {
		d.note("start-refused " + vm.Name)
		return err
	}
	d.note("start " + vm.Name)
	return nil
}
func (d *groupDriver) Stop(vm *dest.VM) error {
	d.mu.Lock()
	err := d.stopErr[vm.Name]
	d.mu.Unlock()
	if err != nil {
		d.note("stop-refused " + vm.Name)
		return err
	}
	d.note("stop " + vm.Name)
	return nil
}
func (d *groupDriver) Power(vm *dest.VM) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if s := d.power[vm.Name]; s != "" {
		return s, nil
	}
	// A new VM is off once it was switched to its own disk, until it is started or
	// restarted from the image.
	for i := len(d.calls) - 1; i >= 0; i-- {
		switch d.calls[i] {
		case "switch " + vm.Name, "start-refused " + vm.Name, "stop " + vm.Name:
			return "stopped", nil
		case "start " + vm.Name, "reimage " + vm.Name:
			return "running", nil
		}
	}
	return "running", nil
}
func (d *groupDriver) Reimage(vm *dest.VM) error { d.note("reimage " + vm.Name); return nil }

// did: the calls that begin with a word, in order.
func (d *groupDriver) did(word string) (out []string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.calls {
		if strings.HasPrefix(c, word+" ") {
			out = append(out, strings.TrimPrefix(c, word+" "))
		}
	}
	return out
}

type groupFix struct {
	t   *testing.T
	m   *Manager
	srv *httptest.Server
	drv *groupDriver
	dir string
	// kind: the name its driver is registered under, one for each: what the manager
	// of an earlier test still does in the background must not reach this one's VMs.
	kind string
}

var groupKinds int32

// newGroupFix: a manager with one destination it operates, and the times
// of a group cutover cut down to what a test can wait for.
func newGroupFix(t *testing.T) *groupFix {
	t.Helper()
	o1, o2, o3, o4, o5, o6 := groupStagger, groupTierWait, groupTierLimit, groupBackWait, groupHoldAfter, groupPowerEvery
	o7, o8, o9, o10 := SourceOffWait, sourceOffPoll, AgentHeadStart, AgentWordWait
	o11 := groupMomentWait
	// The fake sources do not say when their final copy's moment is
	// taken: not waited for here (TestAppGroupTierWaitsForMoment does).
	groupMomentWait = 0
	groupStagger, groupTierWait, groupTierLimit, groupBackWait, groupPowerEvery = 0, 10*time.Millisecond, 10*time.Second, 40*time.Millisecond, time.Millisecond
	SourceOffWait, sourceOffPoll, AgentWordWait = 300*time.Millisecond, 2*time.Millisecond, 300*time.Millisecond
	AgentHeadStart = map[string]time.Duration{"linux": 5 * time.Millisecond, "windows": 5 * time.Millisecond}
	f := &groupFix{t: t, drv: &groupDriver{startErr: map[string]error{}, power: map[string]string{}}, dir: t.TempDir(), kind: fmt.Sprintf("group-test-%d", atomic.AddInt32(&groupKinds, 1))}
	t.Cleanup(func() {
		quiet("waitReaderOff")
		if f.m != nil { // the starts of a group read these under the manager's lock
			f.m.mu.Lock()
			defer f.m.mu.Unlock()
		}
		groupStagger, groupTierWait, groupTierLimit, groupBackWait, groupHoldAfter, groupPowerEvery = o1, o2, o3, o4, o5, o6
		SourceOffWait, sourceOffPoll, AgentHeadStart, AgentWordWait = o7, o8, o9, o10
		groupMomentWait = o11
	})
	drv := f.drv
	dest.Register(f.kind, func(map[string]string) (dest.Driver, error) { return drv, nil })
	f.m, f.srv = collectorManager(t, f.dir)
	f.m.mu.Lock()
	f.m.Dests["g"] = &Destination{Name: "g", Driver: f.kind}
	f.m.mu.Unlock()
	return f
}

// add makes a machine that is copied and ready, in a group. platform:
// "linux" (an agent on the machine) or "vmware" (read through its
// platform, on the named host).
func (f *groupFix) add(name, group string, tier int, after, platform, host string) *Job {
	f.t.Helper()
	m := f.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "s-" + name, Kind: "agent", Name: name, LastSeen: time.Now(), Secret: "ss-" + name, Machine: &inventory.Machine{Platform: platform, Host: host}, wake: make(chan struct{}, 1)}
	rcv := &Node{ID: "r-" + name, Kind: "receiver", Name: "vm-" + name, LastSeen: time.Now(), Secret: "rs-" + name, JobID: name, IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: name, Name: name, SourceNode: src.ID, Receiver: rcv.ID, State: "synced", Destination: "g", Path: "auto", Token: "tok-" + name, StartDest: true, SourceAfter: after,
		VM: &dest.VM{ID: name, Name: name}, Spec: &dest.VMSpec{Name: name}, PassNo: 1, Passes: []Pass{{OK: true, Start: time.Now().Add(-200 * time.Second), Seconds: 100}}}
	m.Jobs[name] = j
	m.track(j)
	if group != "" {
		if err := m.assignAppGroup(j, group, tier, true); err != nil {
			f.t.Fatalf("%s into %s: %v", name, group, err)
		}
	}
	return j
}

func (f *groupFix) post(path, body string) (int, map[string]interface{}) {
	f.t.Helper()
	code, b := apiPost(f.t, f.m, f.srv.URL+path, body)
	out := map[string]interface{}{}
	json.Unmarshal(b, &out)
	out["_raw"] = string(b)
	return code, out
}

// cmds: the orders of one kind that wait for a machine's source.
func (f *groupFix) cmds(name, cmd string) (out []Command) {
	for _, c := range f.m.Nodes["s-"+name].queue {
		if c.Cmd == cmd {
			out = append(out, c)
		}
	}
	return out
}

// finals: how many final copies were ordered from a machine's source.
func (f *groupFix) finals(name string) (n int) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	for _, c := range f.cmds(name, "sync") {
		if c.Final {
			n++
		}
	}
	return n
}

// runs waits until a machine's final copy runs: its turn may come a moment after what a test
// did before, and a word about a copy that was not asked for yet is about the one before it.
func (f *groupFix) runs(name string) {
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		runs := false
		if f.with(func(m *Manager) { runs = m.Jobs[name].State == "cutover" }); runs {
			return
		}
		f.tick()
	}
}

// finish ends a machine's running final copy: well, or with an error.
func (f *groupFix) finish(name, errText string) {
	f.t.Helper()
	m := f.m
	f.runs(name)
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.Jobs[name]
	if j.State != "cutover" {
		f.t.Fatalf("%s is %s (%s), no final copy runs", name, j.State, j.Detail)
	}
	if errText != "" {
		m.passDone(j, nil, errText)
	} else {
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
	}
	m.save() // as the report of the copy's end does
	m.groupPoke(j)
}

// offSaid: the reader says that it shut the machine's source down before the
// final copy it was told to make, or disconnected these cards of it.
func (f *groupFix) offSaid(name string, cards ...NetCard) {
	f.t.Helper()
	f.runs(name)
	r := &Report{Job: name, SourceOff: true}
	if len(cards) > 0 {
		r.SourceOff, r.SourceNetOff = false, &NetOff{Cards: cards}
	}
	f.with(func(m *Manager) { r.Pass = m.Jobs[name].PassNo })
	if err := f.m.report("s-"+name, "ss-"+name, r); err != nil {
		f.t.Fatal(err)
	}
}

// staysOff: from now on the readers of these machines answer that their source is
// off, whenever they are asked for it.
func (f *groupFix) staysOff(names ...string) {
	over := make(chan struct{})
	f.t.Cleanup(func() { close(over) })
	f.with(func(m *Manager) {
		for _, n := range names {
			m.Nodes["s-"+n].Knows = append(m.Nodes["s-"+n].Knows, KnowsSourceLook)
		}
	})
	go func() {
		for {
			select {
			case <-over:
				return
			case <-time.After(time.Millisecond):
			}
			for _, n := range names {
				id := ""
				f.with(func(m *Manager) {
					src := m.Nodes["s-"+n]
					for i, c := range src.queue {
						if c.Cmd == CmdSourceLook {
							id, src.queue = c.Options["id"], append(src.queue[:i:i], src.queue[i+1:]...)
							break
						}
					}
				})
				if id != "" {
					f.m.report("s-"+n, "ss-"+n, &Report{Job: n, SourceLook: &SourceLook{ID: id}})
				}
			}
		}
	}()
}

// with runs fn under the manager's lock.
func (f *groupFix) with(fn func(m *Manager)) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	fn(f.m)
}

func (f *groupFix) tick() { f.with(func(m *Manager) { m.appGroupTick() }) }

// until lets the group go on (as the scheduler would) until cond holds.
func (f *groupFix) until(what string, cond func(m *Manager) bool) {
	f.t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		ok := false
		f.with(func(m *Manager) { m.appGroupTick(); ok = cond(m) })
		if ok {
			return
		}
	}
	f.with(func(m *Manager) {
		for _, g := range m.AppGroups {
			b, _ := json.Marshal(g.Cut)
			f.t.Logf("group %s: %s", g.Name, b)
		}
		for _, j := range m.Jobs {
			f.t.Logf("job %s: %s %q wait=%v", j.ID, j.State, j.Detail, j.GroupWait != nil)
		}
	})
	f.t.Fatalf("never happened: %s (destination calls: %v)", what, f.drv.calls)
}

func (f *groupFix) phase(group string) (s string) {
	f.with(func(m *Manager) {
		c := m.AppGroups[group].Cut
		if c == nil {
			s = "none"
			return
		}
		s = c.Phase
		if c.Hold != nil {
			s += " held:" + c.Hold.Why
		}
	})
	return s
}

func indexOf(l []string, s string) int {
	for i, v := range l {
		if v == s {
			return i
		}
	}
	return -1
}

// A machine is in one group at most, a tier is a place in the start order,
// and the cutover of a group is refused, with the list of what is missing,
// unless every machine of it is ready: nothing is changed by a refusal.
func TestAppGroupMembershipAndRefusal(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	web := f.add("web", "shop", 3, "keep", "linux", "")
	f.add("ledger", "pay", 1, "keep", "linux", "")
	m := f.m

	if err := m.AssignAppGroup("web", "pay", 1); err == nil || !strings.Contains(err.Error(), "one group at most") {
		t.Fatalf("a machine went into a second group: %v", err)
	}
	if err := m.AssignAppGroup("web", "shop", 21); err == nil {
		t.Fatal("tier 21 accepted")
	}
	if err := m.AssignAppGroup("web", "a b", 1); err == nil {
		t.Fatal("moved into a group with a bad name")
	}
	if err := m.AssignAppGroup("nobody", "shop", 1); err == nil {
		t.Fatal("a machine that does not exist")
	}
	// The job action: "name:tier", "name" (keeps the tier), "" (out).
	if err := m.Action("web", "set-app-group", "shop:2"); err != nil || web.AppTier != 2 {
		t.Fatalf("set tier: %v tier %d", err, web.AppTier)
	}
	if err := m.Action("web", "set-app-group", ""); err != nil || web.AppGroup != "" || web.AppTier != 0 {
		t.Fatalf("taken out: %v %q", err, web.AppGroup)
	}
	if err := m.Action("web", "set-app-group", "nosuch"); err == nil {
		t.Fatal("the job action made a group by a typing mistake")
	}
	if err := m.Action("web", "set-app-group", "shop:3"); err != nil || web.AppGroup != "shop" || web.AppTier != 3 {
		t.Fatalf("back in: %v", err)
	}
	// The import's hook makes the group it names.
	lone := f.add("lone", "", 0, "keep", "linux", "")
	if err := m.AssignAppGroup("lone", "crm", 0); err != nil || lone.AppGroup != "crm" || lone.AppTier != 1 || m.AppGroups["crm"] == nil {
		t.Fatalf("the import's hook: %v %+v", err, lone)
	}

	// One machine still copies: refused, with its name and why.
	f.with(func(*Manager) { app.State = "syncing" })
	code, out := f.post("/api/app-groups/shop/cutover", "")
	raw := out["_raw"].(string)
	if code != 409 || !strings.Contains(raw, `"name":"app"`) || !strings.Contains(raw, "a copy is running") || !strings.Contains(raw, "Nothing was changed") {
		t.Fatalf("not refused with the list: %d %s", code, raw)
	}
	if strings.Contains(raw, `"name":"db"`) {
		t.Fatalf("a ready machine is in the list: %s", raw)
	}
	f.with(func(m *Manager) {
		if m.AppGroups["shop"].Cut != nil {
			t.Fatal("a refused cutover left a cutover behind")
		}
	})
	for _, n := range []string{"db", "app", "web"} {
		if f.finals(n) != 0 {
			t.Fatalf("a refused group cutover started the final copy of %s", n)
		}
	}
	if len(f.drv.calls) != 0 {
		t.Fatalf("a refused group cutover touched the destination: %v", f.drv.calls)
	}

	// The group's page: its machines by tier, and what a cutover is refused for.
	code, b := apiGet(t, m, f.srv.URL+"/api/app-groups/shop")
	var d struct {
		State   string
		Counts  groupCounts
		Members []groupMemberView
		Refused []groupRefusal `json:"not_ready"`
	}
	json.Unmarshal(b, &d)
	if code != 200 || d.State != "copying" || d.Counts.Machines != 3 || d.Counts.Tiers != 3 || len(d.Members) != 3 || d.Members[0].Name != "db" || d.Members[2].Tier != 3 || len(d.Refused) != 1 || d.Refused[0].Name != "app" {
		t.Fatalf("group page: %d %s", code, b)
	}
	code, b = apiGet(t, m, f.srv.URL+"/api/app-groups")
	if code != 200 || strings.Count(string(b), `"name":`) != 3 || strings.Contains(string(b), `"members"`) {
		t.Fatalf("list of groups: %d %s", code, b)
	}
	// Removing a group leaves its machines, without a group.
	req, _ := http.NewRequest("DELETE", f.srv.URL+"/api/app-groups/crm", nil)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 200 {
		t.Fatalf("remove: %v %v", err, r)
	}
	f.with(func(m *Manager) {
		if m.AppGroups["crm"] != nil || lone.AppGroup != "" || m.Jobs["lone"] == nil {
			t.Fatalf("after the removal: %+v", lone)
		}
	})
}

func apiGet(t *testing.T, m *Manager, url string) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+m.Admin)
	req.Header.Set("X-Hcimig", "1")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, b
}

// The order of a group cutover. Final copies start in reverse start order,
// and a tier whose sources are shut down before the final copy is confirmed
// off before the tier behind it is touched; final copies from one source
// host start apart. No new VM is started until every machine's final copy
// and adaptation are good. The sources that are still on are then told,
// again in reverse order, and the new VMs start from tier 1, a tier when
// the one before is up.
func TestAppGroupCutoverOrder(t *testing.T) {
	f := newGroupFix(t)
	groupStagger = 300 * time.Millisecond
	db := f.add("db", "shop", 1, "shutdown", "vmware", "esx-b") // shut down before its final copy
	app := f.add("app", "shop", 2, "shutdown", "linux", "")     // an agent: told after the final copy
	web1 := f.add("web1", "shop", 3, "shutdown", "vmware", "esx-a")
	web2 := f.add("web2", "shop", 3, "shutdown", "vmware", "esx-a")
	m := f.m
	f.staysOff("web1", "web2", "db")

	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	// Tier 3 first, and of two final copies from one host only one at once.
	for end := time.Now().Add(8 * time.Second); f.finals("web1")+f.finals("web2") == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if n := f.finals("web1") + f.finals("web2"); n != 1 {
		t.Fatalf("final copies of tier 3 from one host at the first moment: %d, want 1 (the second follows %s later)", n, groupStagger)
	}
	if f.finals("app")+f.finals("db") != 0 {
		t.Fatal("a tier before tier 3 got its final copy at once")
	}
	time.Sleep(groupStagger + 10*time.Millisecond)
	f.tick()
	if f.finals("web1") != 1 || f.finals("web2") != 1 {
		t.Fatalf("after the stagger: web1 %d web2 %d", f.finals("web1"), f.finals("web2"))
	}
	f.with(func(m *Manager) {
		if c := f.cmds("web1", "sync"); !c[len(c)-1].ShutdownFirst {
			t.Fatal("web1's final copy does not shut its source down first")
		}
	})
	// Tier 2 waits until BOTH web sources are confirmed off.
	f.offSaid("web1")
	f.tick()
	if f.finals("app")+f.finals("db") != 0 {
		t.Fatal("tier 2 started while a web source was not confirmed off")
	}
	f.offSaid("web2")
	if f.finals("app") != 1 || f.finals("db") != 1 {
		t.Fatalf("with tier 3 off, tier 2 (settled at once: its source is told later) and tier 1 follow: app %d db %d", f.finals("app"), f.finals("db"))
	}
	f.with(func(m *Manager) {
		if c := f.cmds("app", "sync"); c[len(c)-1].ShutdownFirst {
			t.Fatal("an agent's source cannot be shut down before its final copy")
		}
	})
	f.offSaid("db")

	// Three are ready: switched, NOT started, and they wait.
	f.finish("web1", "")
	f.finish("web2", "")
	f.finish("app", "")
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("a new VM was started before every machine was ready: %v", got)
	}
	f.with(func(m *Manager) {
		for _, j := range []*Job{web1, web2, app} {
			if j.State != "cutover" || j.GroupWait == nil || !j.GroupWait.Switched || running(j) || !logHas(j, "is ready but not started") {
				t.Fatalf("%s does not wait: %s wait=%+v", j.ID, j.State, j.GroupWait)
			}
		}
		if len(f.cmds("app", "shutdown-source")) != 0 {
			t.Fatal("app's source was told to shut down before every machine was ready")
		}
		g := m.AppGroups["shop"]
		if v := g.Cut.view(m); v.Ready != 3 || v.Machines != 4 || v.Started != 0 || groupStateOf(g, groupCountsOf(m.groupJobs("shop"))) != "cutting-over" {
			t.Fatalf("the group's line: %+v", v)
		}
	})
	// While the group cuts over, a machine of it takes no order of its own.
	for _, a := range []string{"boot", "sync", "cutover", "stop", "delete"} {
		if err := m.Action("web1", a, ""); err == nil || !strings.Contains(err.Error(), "application group shop") {
			t.Fatalf("%s on a machine of a group that cuts over: %v", a, err)
		}
	}
	if err := m.AssignAppGroup("web1", "", 0); err == nil {
		t.Fatal("a machine left its group in the middle of the cutover")
	}

	// The last one is ready: the sources that are still on are told, tier
	// 2's (tier 3's are off already), and its word is waited for.
	f.finish("db", "")
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if c.Phase != "sources-off" || c.Tier != 2 || len(f.cmds("app", "shutdown-source")) != 1 {
			t.Fatalf("after the last final copy: %s tier %d, app told %d", c.Phase, c.Tier, len(f.cmds("app", "shutdown-source")))
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started before the sources were told: %v", got)
	}
	f.with(func(m *Manager) { m.sourceSaid(app, true, 0) })
	f.until("the group is through", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })

	started := f.drv.did("start")
	i := func(n string) int { return indexOf(started, n) }
	if len(started) != 4 || i("db") != 0 || i("app") != 1 || i("web1") < 2 || i("web2") < 2 {
		t.Fatalf("start order: %v, want db, app, then the web servers", started)
	}
	sw := f.drv.calls
	if indexOf(sw, "start db") < indexOf(sw, "switch db") || indexOf(sw, "start db") < indexOf(sw, "switch web1") {
		t.Fatalf("a start before the last switch: %v", sw)
	}
	f.with(func(m *Manager) {
		for _, j := range []*Job{db, app, web1, web2} {
			if j.State != "done" || j.GroupWait != nil || !logHas(j, "CUTOVER complete") || !logHas(j, "counts as up") {
				t.Fatalf("%s: %s %q", j.ID, j.State, j.Detail)
			}
		}
		if !logHas(web1, "waited") || !logHas(web1, "for the other machines of its application group") {
			t.Fatalf("the wait for the group is not in the cutover's time line: %q", web1.Log)
		}
		g := m.AppGroups["shop"]
		if st := groupStateOf(g, groupCountsOf(m.groupJobs("shop"))); st != "done" {
			t.Fatalf("group state: %s", st)
		}
		if v := g.Cut.view(m); v.Up != 4 || v.Active {
			t.Fatalf("the finished cutover: %+v", v)
		}
	})
	// Through: its machines take their own orders again.
	f.with(func(m *Manager) {
		if err := m.groupRefuses(web1, "sync", ""); err != nil {
			t.Fatal(err)
		}
	})
}

// One machine fails for good: nothing is started, the group is held with
// one reason, and a person chooses. "Start the ones that are good" starts
// the others in their order and leaves the failed one as it is.
func TestAppGroupHeldThenStartGood(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	web := f.add("web", "shop", 3, "keep", "linux", "")
	m := f.m
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	// Sources that are left as they are hold nothing up: all three copy.
	if f.finals("db") != 1 || f.finals("app") != 1 || f.finals("web") != 1 {
		t.Fatal("not every final copy was started")
	}
	f.finish("db", "")
	f.finish("web", "")
	f.finish("app", "the destination disk is full")
	if got := f.phase("shop"); got != "waiting held:member-failed" {
		t.Fatalf("after one failure: %s", got)
	}
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started although one machine failed: %v", got)
	}
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		h := g.Cut.Hold
		if h.Job != "app" || h.Name != "app" || !strings.Contains(h.Text, "the destination disk is full") || strings.Join(h.Choices, ",") != "retry,start-good,give-up" {
			t.Fatalf("the hold: %+v", h)
		}
		if groupStateOf(g, groupCountsOf(m.groupJobs("shop"))) != "held" {
			t.Fatal("the group does not say that it is held")
		}
		if !logHas(db, "waits for a person: ") || db.GroupWait == nil || db.State != "cutover" {
			t.Fatalf("a ready machine while the group is held: %s %q", db.State, db.Log)
		}
		// However long it is held, nothing starts by itself.
		for i := 0; i < 5; i++ {
			m.appGroupTick()
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("a held group started something: %v", got)
	}
	code, b := apiGet(t, m, f.srv.URL+"/api/app-groups/shop")
	if code != 200 || !strings.Contains(string(b), `"why":"member-failed"`) || !strings.Contains(string(b), `"status":"failed"`) || !strings.Contains(string(b), `"status":"ready"`) {
		t.Fatalf("the held group's page: %s", b)
	}

	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("start-good: %d %v", code, out["_raw"])
	}
	f.until("the good ones are through", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,web" {
		t.Fatalf("started: %s, want db then web", got)
	}
	f.with(func(m *Manager) {
		c := m.AppGroups["shop"].Cut
		if app.State != "failed" || app.GroupWait != nil || c.Members["app"].Out == "" || len(c.Decisions) != 1 || !strings.Contains(c.Decisions[0], "an admin") || !strings.Contains(c.Decisions[0], "without app") {
			t.Fatalf("the one left out: %s out=%q decisions=%v", app.State, c.Members["app"].Out, c.Decisions)
		}
		if !logHas(app, "without this one") || web.State != "done" {
			t.Fatalf("records: %q", app.Log)
		}
		if st := groupStateOf(m.AppGroups["shop"], groupCountsOf(m.groupJobs("shop"))); st != "stopped" {
			t.Fatalf("a group with one machine left: %s", st)
		}
	})
	// The one left out is cut over on its own afterwards.
	if err := m.Action("app", "cutover", ""); err != nil {
		t.Fatalf("the machine left out cannot be cut over alone: %v", err)
	}
	f.finish("app", "")
	f.until("app alone", func(m *Manager) bool { return app.State == "done" })
}

// A held group names whom "start the ones that are good" leaves out: the machine that
// failed, not one that is still on its way; when they take too long, those behind, and that
// their own cutovers go on.
func TestAHeldGroupNamesWhomItWouldLeaveOut(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.add("web", "shop", 3, "keep", "linux", "")
	leaves := func() string {
		t.Helper()
		_, out := api(t, f.m, f.srv, "GET", "/api/app-groups/shop", nil)
		b, _ := json.Marshal(out["cutover"].(map[string]interface{})["leave_out"])
		return string(b)
	}
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	if got := leaves(); got != "null" {
		t.Fatalf("not held: %s", got)
	}
	f.finish("db", "")
	f.with(func(m *Manager) {
		m.groupHold(m.AppGroups["shop"], "too-long", nil, "not ready 30 min after the first machine was: app, web", []string{"retry", "start-good", "give-up"})
	})
	if got := leaves(); got != `{"names":["app","web"],"runs":["app","web"]}` {
		t.Fatalf("both are behind: %s", got)
	}
	f.with(func(m *Manager) { m.AppGroups["shop"].Cut.unhold() })
	f.finish("app", "the destination disk is full")
	if got := f.phase("shop"); !strings.HasSuffix(got, " held:member-failed") {
		t.Fatalf("after one failure: %s", got)
	}
	if got := leaves(); got != `{"names":["app"],"runs":[]}` {
		t.Fatalf("one failed, the other still copies: %s", got)
	}
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("start-good: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		if c := m.AppGroups["shop"].Cut; c.Members["app"].Out == "" || c.Members["web"].Out != "" {
			t.Fatalf("left out: app %q, web %q", c.Members["app"].Out, c.Members["web"].Out)
		}
	})
}

// "Try again" starts the failed machine's cutover again; when it is good
// the group goes on by itself.
func TestAppGroupHeldThenRetry(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.finish("db", "")
	f.finish("app", "the destination disk is full")
	if got := f.phase("shop"); got != "waiting held:member-failed" {
		t.Fatalf("after one failure: %s", got)
	}
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("retry: %d %v", code, out["_raw"])
	}
	if f.finals("app") != 2 || app.State != "cutover" {
		t.Fatalf("the failed machine's final copy was not started again: %d %s", f.finals("app"), app.State)
	}
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started before the retried machine is ready: %v", got)
	}
	f.finish("app", "")
	f.until("through after the retry", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app" {
		t.Fatalf("started: %s", got)
	}
	// Nothing to choose when the group is not held.
	if code, _ := f.post("/api/app-groups/shop/start-good", ""); code != 400 {
		t.Fatalf("start-good on a finished cutover: %d", code)
	}
}

// The services a machine stopped for its final copy run again while it waits
// for the rest of its group (its agent did not hear the manager): nothing is
// started from that copy, the group is held, and "Try again" copies again.
func TestAppGroupServicesRanAgain(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.post("/api/app-groups/shop/cutover", "")
	f.with(func(m *Manager) { m.servicesSaid(db, &ServicesReport{Stopped: []string{"db.service"}}) })
	f.finish("db", "")
	f.with(func(m *Manager) {
		if !strings.Contains(db.Detail, "are still stopped (db.service)") || loggedIn(db, "nothing was done to the source yet") {
			t.Fatalf("while it waits: %q\n%s", db.Detail, strings.Join(db.Log, "\n"))
		}
		m.servicesBackSaid(db, &ServicesReport{Back: true, Started: []string{"db.service"}, Why: "the manager was not heard for 15m0s"})
	})
	f.finish("app", "")
	f.until("held", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Hold != nil })
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; h.Why != "member-failed" || h.Name != "db" || !strings.Contains(h.Text, "not heard for 15m0s") {
			t.Fatalf("the hold: %+v", h)
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started: %v", got)
	}
	f.until("its new VM is restarted from the image", func(m *Manager) bool { return !db.GivenUpSwitched && db.busy == "" })
	f.with(func(m *Manager) { m.Nodes["r-db"].LastSeen = time.Now().Add(time.Minute) }) // and reports in
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("retry: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; h != nil || db.State != "syncing" && db.State != "cutover" {
			t.Fatalf("not copied again: %s %q, %+v", db.State, db.Detail, h)
		}
	})
}

// While a group waits for a person, somebody starts one of its new VMs on the platform.
// The cutover is not given up under it: it would be powered off, and its source started.
func TestAGroupIsNotGivenUpUnderANewVMThatRuns(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "shutdown", "vmware", "esx-b")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.post("/api/app-groups/shop/cutover", "")
	f.offSaid("db")
	f.finish("db", "")
	f.finish("app", "the destination disk is full")
	power := func(s string) {
		f.drv.mu.Lock()
		defer f.drv.mu.Unlock()
		f.drv.power["db"] = s
	}
	power("running")
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 400 || !strings.Contains(out["_raw"].(string), "these new VMs run: db. Somebody started them on the platform, not hcimig") {
		t.Errorf("given up under a new VM that runs: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		m.srcBackOnTick()
		if db.GroupWait == nil || len(f.cmds("db", "start-source")) != 0 {
			t.Errorf("db does not wait any more: %s %q, orders %+v", db.State, db.Detail, m.Nodes["s-db"].queue)
		}
	})
	if got := f.phase("shop"); got != "waiting held:member-failed" || len(f.drv.did("reimage")) != 0 {
		t.Fatalf("the group: %s, restarted from the image: %v", got, f.drv.did("reimage"))
	}
	power("stopped")
	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("it is off again: %d %v", code, out["_raw"])
	}
	f.until("it is back on the boot image", func(*Manager) bool { return len(f.drv.did("reimage")) == 1 && db.busy == "" })
}

// "Give up this cutover": no new VM was started; the new VMs that were
// ready go back to the boot image, and the sources that were shut down or
// taken off the network before their final copy come back in START order
// (the database first), a tier when the one before has answered.
func TestAppGroupGiveUp(t *testing.T) {
	f := newGroupFix(t)
	groupBackWait = 10 * time.Second // the word of tier 1 is what lets tier 3 follow
	db := f.add("db", "shop", 1, "shutdown", "vmware", "esx-b")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	web := f.add("web", "shop", 3, "disconnect", "vmware", "esx-a")
	m := f.m
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.with(func(m *Manager) {
		if c := f.cmds("web", "sync"); len(c) != 1 || !c[0].DisconnectFirst {
			t.Fatalf("web's final copy: %+v", c)
		}
	})
	f.offSaid("web", NetCard{ID: "4000"})
	f.offSaid("db")
	f.finish("db", "")
	f.finish("web", "")
	f.finish("app", "the destination disk is full")
	if got := f.phase("shop"); got != "waiting held:member-failed" {
		t.Fatalf("after one failure: %s", got)
	}
	// Held: the sources that are off stay off (the cutover is not decided).
	f.with(func(m *Manager) {
		m.srcBackOnTick()
		if len(f.cmds("db", "start-source"))+len(f.cmds("web", "reconnect-source")) != 0 {
			t.Fatal("a source was brought back while the group was only held")
		}
	})

	if code, out := f.post("/api/app-groups/shop/give-up", ""); code != 200 {
		t.Fatalf("give-up: %d %v", code, out["_raw"])
	}
	// Until those calls have returned as well: a machine that is still busy with
	// one is left out of the round that gives sources back.
	f.until("the switched VMs are back on the boot image", func(m *Manager) bool {
		return len(f.drv.did("reimage")) == 2 && db.busy == "" && web.busy == ""
	})
	f.with(func(m *Manager) {
		for _, j := range []*Job{db, web} {
			if j.State != "failed" || j.GroupWait != nil || !j.Passes[len(j.Passes)-1].GivenUp || !strings.Contains(j.Detail, "given up") {
				t.Fatalf("%s after giving up: %s %q", j.ID, j.State, j.Detail)
			}
		}
		// Start order: the database's source first; the web server's
		// only when the database's reader has answered.
		m.srcBackOnTick()
		m.appGroupTick()
		m.srcBackOnTick()
		if len(f.cmds("db", "start-source")) != 1 {
			t.Fatalf("tier 1's source was not started again: %+v", m.Nodes["s-db"].queue)
		}
		if len(f.cmds("web", "reconnect-source")) != 0 {
			t.Fatal("tier 3's source came back before tier 1's had answered")
		}
		m.groupSourceBack(db, &trace.Event{Step: "power.source-on", Role: "source", Ph: trace.PhOK})
		m.appGroupTick()
		m.srcBackOnTick()
		if len(f.cmds("web", "reconnect-source")) != 1 {
			t.Fatalf("tier 3's source was not connected again after tier 1's word: %+v", m.Nodes["s-web"].queue)
		}
		m.groupSourceBack(web, &trace.Event{Step: "power.source-on", Role: "source", Ph: trace.PhOK})
		m.appGroupTick()
		c := m.AppGroups["shop"].Cut
		if c.active() || c.Phase != "given-up" || !strings.Contains(c.Why, "given up by an admin") {
			t.Fatalf("the cutover after giving up: %s %q", c.Phase, c.Why)
		}
		if r := m.groupNotReady(m.AppGroups["shop"], []*Job{web}); len(r) != 1 || r[0].Reason != "the group's last cutover was given up: run a copy first" {
			t.Fatalf("why it is not cut over again now: %+v", r)
		}
		if app.State != "failed" || len(f.cmds("app", "shutdown-source")) != 0 {
			t.Fatalf("app: %s", app.State)
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("a new VM was started by a cutover that was given up: %v", got)
	}
	// A copy that was given up is never started as if it were current.
	if err := m.Action("db", "boot", ""); err == nil || !strings.Contains(err.Error(), "given up") {
		t.Fatalf("Start the new VM after giving up: %v", err)
	}
}

// The start by tier: the next tier starts when the tier before is up. Up
// is decided in one place (memberUp). A tier that does not come up within
// the limit holds the group, which says which machine it waits for; when
// that machine is up after all, the group goes on by itself.
func TestAppGroupTierStartWaitsAndHolds(t *testing.T) {
	f := newGroupFix(t)
	groupTierLimit = 120 * time.Millisecond
	db := f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.drv.power["db"] = "stopped"
	if code, out := f.post("/api/app-groups/shop/cutover", ""); code != 200 {
		t.Fatalf("cutover: %d %v", code, out["_raw"])
	}
	f.finish("db", "")
	f.finish("app", "")
	f.until("held for the database", func(m *Manager) bool { h := m.AppGroups["shop"].Cut.Hold; return h != nil && h.Why == "not-up" })
	f.with(func(m *Manager) {
		h := m.AppGroups["shop"].Cut.Hold
		if h.Name != "db" || !strings.Contains(h.Text, "the platform says its new VM is stopped") || strings.Join(h.Choices, ",") != "retry,start-good,give-up" {
			t.Fatalf("the hold: %+v", h)
		}
		if db.State != "done" || app.State != "cutover" || app.GroupWait == nil {
			t.Fatalf("db %s app %s", db.State, app.State)
		}
	})
	if got := strings.Join(f.drv.did("start"), ","); got != "db" {
		t.Fatalf("tier 2 was started although tier 1 is not up: %s", got)
	}
	// It runs after all: the group goes on without anybody choosing.
	f.drv.mu.Lock()
	f.drv.power["db"] = "running"
	f.drv.mu.Unlock()
	f.with(func(m *Manager) { m.AppGroups["shop"].Cut.Members["db"].powerAsked = time.Time{} })
	f.until("through", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app" {
		t.Fatalf("started: %s", got)
	}

	// memberUp, the one place: the guest tools' word where the platform
	// gives it, else the set wait and the platform's word on the VM.
	f.with(func(m *Manager) {
		g := &AppGroup{Name: "x", TierWaitSec: 60}
		now := time.Now()
		j := &Job{ID: "u", State: "cutover", StartDest: true, Destination: "g", VM: &dest.VM{ID: "u", Name: "u"}}
		mem := &GroupMember{}
		if up, why := m.memberUp(g, j, mem, now); up || why == "" {
			t.Fatal("a machine that is not started is up")
		}
		j.State, j.Tools = "done", "waiting"
		if up, why := m.memberUp(g, j, mem, now); up || !strings.Contains(why, "guest tools") {
			t.Fatalf("tools not answering yet: %v %q", up, why)
		}
		j.Tools = "running"
		if up, _ := m.memberUp(g, j, mem, now); !up || !strings.Contains(mem.UpHow, "guest tools answer") {
			t.Fatalf("tools answer: %q", mem.UpHow)
		}
		j.Tools, mem.Started = "not-known", &now
		if up, why := m.memberUp(g, j, mem, now.Add(59*time.Second)); up || !strings.Contains(why, "given 1 min to start") {
			t.Fatalf("inside the group's own wait of 60 s: %v %q", up, why)
		}
		mem.power = "running"
		if up, _ := m.memberUp(g, j, mem, now.Add(61*time.Second)); !up || !strings.Contains(mem.UpHow, "the platform says the VM runs") {
			t.Fatalf("after the wait: %q", mem.UpHow)
		}
		// The program that reports from the first start was put into the new system, which
		// comes up in the network from which the boot image reached this manager: as long as
		// it has said nothing the machine is not up, however long its VM runs.
		m.Nodes["src-u"] = &Node{ID: "src-u", Kind: "agent", Machine: &inventory.Machine{Platform: "linux", NICs: []inventory.NIC{{Addrs: []string{"192.0.2.50/24"}}}}}
		m.Nodes["rcv-u"] = &Node{ID: "rcv-u", Kind: "receiver", JobID: "u", Remote: "192.0.2.90", Nets: []CardNet{{Addr: "192.0.2.90/24"}}}
		j.SourceNode, j.Receiver = "src-u", "rcv-u"
		j.NewLook, j.ToolsKey = &NewLook{Placed: true}, &ToolsKey{Expires: now.Add(time.Hour)}
		j.Check = &AfterCheck{State: checkPending, Since: now, Rows: []CheckRow{{Key: rowUp, State: rowUnknown}}}
		late := now.Add(10 * time.Minute)
		if up, why := m.memberUp(g, j, mem, late); up || !strings.Contains(why, "it reports from its first start itself") {
			t.Fatalf("its system stands still: %v %q %q", up, why, mem.UpHow)
		}
		// So it is said also where the check has a finding that has nothing to do with it
		// (lab, 2026-12-27: a group was held for "Read the adaptation's warnings").
		warn := CheckRow{Key: rowReport, State: rowLook, Text: "Read the adaptation's warnings"}
		for want, rows := range map[string][]CheckRow{
			"it reports from its first start itself":                 {{Key: rowUp, State: rowUnknown}, warn},
			"needs a look: Read the adaptation's warnings":           {{Key: rowUp, State: rowChecked, Text: "it said so"}, warn},
			"needs a look: the platform says that the new VM is off": {{Key: rowStarted, State: rowLook, Text: "the platform says that the new VM is off"}, {Key: rowUp, State: rowUnknown}, warn},
		} {
			c := &AfterCheck{Since: now, Rows: rows}
			c.State, c.Why = c.worst()
			j.Check = c
			if up, why := m.memberUp(g, j, mem, late); up || !strings.Contains(why, want) {
				t.Errorf("want %q: %v %q", want, up, why)
			}
		}
		j.Check = &AfterCheck{State: checkPending, Since: now, Rows: []CheckRow{{Key: rowUp, State: rowUnknown}}}
		for what, c := range map[string]func(){
			"it has reported": func() {
				j.Check = &AfterCheck{State: checkOK, Rows: []CheckRow{{Key: rowUp, State: rowChecked, Text: "it said so"}}}
			},
			"nothing in it reports":               func() { j.NewLook = &NewLook{} },
			"it comes up in a network of its own": func() { m.Nodes["src-u"].Machine.NICs[0].Addrs = []string{"198.51.100.50/24"} },
			"its cards are disconnected":          func() { j.VMCardsOff = &VMCardsOff{} },
		} {
			wasJ, wasSrc := *j, *m.Nodes["src-u"].Machine
			wasSrc.NICs = append([]inventory.NIC(nil), wasSrc.NICs...)
			if c(); true {
				if up, why := m.memberUp(g, j, mem, late); !up {
					t.Errorf("%s: waited for: %q", what, why)
				}
			}
			*j, *m.Nodes["src-u"].Machine = wasJ, wasSrc
		}
		j.NewLook, j.ToolsKey, j.Check = nil, nil, nil
		j.StartDest = false
		if up, _ := m.memberUp(g, j, &GroupMember{}, now); !up {
			t.Fatal("a new VM that is left off by choice is waited for")
		}
	})
}

// A new VM that cannot be started holds the group: the tiers after it are
// not started. "Try again" starts it again and the group goes on.
func TestAppGroupStartFails(t *testing.T) {
	f := newGroupFix(t)
	db := f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.drv.startErr["db"], f.drv.power["db"] = errors.New("no memory on the host"), "stopped"
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.finish("app", "")
	f.until("held for the start", func(m *Manager) bool { h := m.AppGroups["shop"].Cut.Hold; return h != nil && h.Why == "start-failed" })
	f.with(func(m *Manager) {
		if h := m.AppGroups["shop"].Cut.Hold; h.Name != "db" || !strings.Contains(h.Text, "no memory on the host") {
			t.Fatalf("the hold: %+v", h)
		}
		if db.State != "failed" || db.FailedStep != "power.dest-on" {
			t.Fatalf("db: %s %s", db.State, db.FailedStep)
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started: %v", got)
	}
	f.drv.mu.Lock()
	delete(f.drv.startErr, "db")
	f.drv.mu.Unlock()
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("retry: %d %v", code, out["_raw"])
	}
	f.drv.mu.Lock()
	delete(f.drv.power, "db") // it runs
	f.drv.mu.Unlock()
	f.until("through", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app" {
		t.Fatalf("started: %s", got)
	}
}

// Machines that are ready do not wait for ever for the rest: after the
// group's time the cutover is held and names who is behind. "Start the
// ones that are good" then leaves the late one to finish on its own.
func TestAppGroupHeldWhenTooLong(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	f.with(func(m *Manager) { m.AppGroups["shop"].HoldAfterMin = 5 })
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.tick()
	if got := f.phase("shop"); got != "waiting" {
		t.Fatalf("one ready, one copying: %s", got)
	}
	f.with(func(m *Manager) {
		old := time.Now().Add(-6 * time.Minute)
		m.AppGroups["shop"].Cut.FirstReady = &old
		m.appGroupTick()
		h := m.AppGroups["shop"].Cut.Hold
		if h == nil || h.Why != "too-long" || !strings.Contains(h.Text, "app") || !strings.Contains(h.Text, "5 min") {
			t.Fatalf("not held after the group's own 5 minutes: %+v", h)
		}
	})
	if code, out := f.post("/api/app-groups/shop/start-good", ""); code != 200 {
		t.Fatalf("start-good: %d %v", code, out["_raw"])
	}
	f.until("db alone", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	// The late one's own cutover was running: it ends as a cutover of its own.
	f.finish("app", "")
	f.until("app on its own", func(m *Manager) bool { return app.State == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app" {
		t.Fatalf("started: %s", got)
	}
	if app.GroupWait != nil {
		t.Fatal("a machine left out still waits for the group")
	}
}

// The manager restarts in the middle of a group cutover: what was ready
// still waits (not started), the machine whose final copy was cut off is
// failed as after any restart, and the group is held, never started out
// of order. After "try again" it goes through in order.
func TestAppGroupCutoverSurvivesRestart(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	f.add("web", "shop", 3, "keep", "linux", "")
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.finish("web", "")
	f.m.Flush()
	f.m.Close()
	data := filepath.Join(f.dir, "data")
	liveManagers.Delete(data)

	m2, err := New(Config{DataDir: data, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f.dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	m2.Prepare()
	f.m = m2
	srv := httptest.NewServer(m2.Handler())
	t.Cleanup(srv.Close)
	f.srv = srv
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		if g == nil || !g.Cut.active() || g.Cut.Phase != "waiting" {
			t.Fatalf("the cutover after the restart: %+v", g)
		}
		for _, id := range []string{"db", "web"} {
			if j := m.Jobs[id]; j.State != "cutover" || j.GroupWait == nil || j.GroupWait.Run != g.Cut.ID {
				t.Fatalf("%s no longer waits: %s %q", id, j.State, j.Detail)
			}
		}
		if j := m.Jobs["app"]; j.State != "failed" || j.RetryAt != nil {
			t.Fatalf("app, whose final copy was cut off: %s %q", j.State, j.Detail)
		}
		m.appGroupTick()
		if h := g.Cut.Hold; h == nil || h.Why != "member-failed" || h.Job != "app" {
			t.Fatalf("not held after the restart: %+v", h)
		}
		for _, n := range m.Nodes {
			n.LastSeen = time.Now()
		}
	})
	if got := f.drv.did("start"); len(got) != 0 {
		t.Fatalf("started after a restart with one machine not ready: %v", got)
	}
	if code, out := f.post("/api/app-groups/shop/retry", ""); code != 200 {
		t.Fatalf("retry: %d %v", code, out["_raw"])
	}
	f.finish("app", "")
	f.until("through after the restart", func(m *Manager) bool { return m.AppGroups["shop"].Cut.Phase == "done" })
	if got := strings.Join(f.drv.did("start"), ","); got != "db,app,web" {
		t.Fatalf("start order after a restart: %s", got)
	}

	// A restart while a new VM was being started: it is not started again
	// blindly, and the tiers after it are not started.
	f3 := newGroupFix(t)
	f3.add("db", "shop", 1, "keep", "linux", "")
	f3.add("app", "shop", 2, "keep", "linux", "")
	f3.post("/api/app-groups/shop/cutover", "")
	f3.with(func(m *Manager) {
		// As if the manager went down at the moment tier 1 was started.
		for _, id := range []string{"db", "app"} {
			j := m.Jobs[id]
			m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		}
		c := m.AppGroups["shop"].Cut
		now := time.Now()
		c.Phase, c.Tier, c.TierSince = "starting", 1, &now
		c.Members["db"].StartAsked = &now
		m.Jobs["db"].GroupWait.Starting, m.Jobs["db"].GroupWait.ToldSet, m.Jobs["app"].GroupWait.ToldSet = true, true, true
		m.save()
	})
	f3.m.Flush()
	f3.m.Close()
	data3 := filepath.Join(f3.dir, "data")
	liveManagers.Delete(data3)
	m3, err := New(Config{DataDir: data3, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: filepath.Join(f3.dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m3.Close)
	f3.m = m3
	f3.with(func(m *Manager) {
		j := m.Jobs["db"]
		if j.State != "failed" || j.FailedStep != "power.dest-on" || j.GroupWait != nil || !strings.Contains(j.Detail, "look on the platform") {
			t.Fatalf("db after the restart: %s %s %q", j.State, j.FailedStep, j.Detail)
		}
		for i := 0; i < 3; i++ {
			m.appGroupTick()
		}
		c := m.AppGroups["shop"].Cut
		if c.Hold == nil || c.Hold.Why != "start-failed" || c.Hold.Job != "db" {
			t.Fatalf("not held: %+v", c.Hold)
		}
		if a := m.Jobs["app"]; a.State != "cutover" || a.GroupWait == nil {
			t.Fatalf("tier 2 after the restart: %s", a.State)
		}
		// Its start was asked for, but it does not run (review, 27 December: "started so far: 1").
		if l := strings.Join(m.Jobs["db"].Log, "\n"); !strings.Contains(l, "No new VM of the group was started") || strings.Contains(l, "started so far") {
			t.Errorf("what is said to who decides: %s", l)
		}
	})
	if got := f3.drv.did("start"); len(got) != 0 {
		t.Fatalf("started after the restart: %v", got)
	}
}

// Scope: an operator sees and acts on the groups whose machines are all in
// its scope; a group with one machine outside is not there for it.
func TestAppGroupScope(t *testing.T) {
	f := newGroupFix(t)
	a := f.add("a", "mine", 1, "keep", "linux", "")
	b := f.add("b", "mine", 2, "keep", "linux", "")
	c := f.add("c", "mixed", 1, "keep", "linux", "")
	d := f.add("d", "mixed", 2, "keep", "linux", "")
	m := f.m
	ph, _ := hashPassword("group-pw-1")
	f.with(func(m *Manager) {
		a.Account, b.Account, c.Account, d.Account = "op", "op", "op", "someone-else"
		m.Accounts = map[string]*Account{
			"op":   {Name: "op", Role: RoleOperator, Scope: Scope{Destinations: []string{"g"}}, Hash: ph, Created: time.Now()},
			"look": {Name: "look", Role: "viewer", Scope: Scope{Destinations: []string{"g"}}, Hash: ph, Created: time.Now()},
		}
		op := m.Accounts["op"]
		if !m.groupSees(op, m.AppGroups["mine"], m.groupJobs("mine")) || m.groupSees(op, m.AppGroups["mixed"], m.groupJobs("mixed")) {
			t.Fatal("the scope rule of a group")
		}
		// An empty group: seen by who made it.
		e := &AppGroup{Name: "empty", Account: "op"}
		if !m.groupSees(op, e, nil) || m.groupSees(m.Accounts["look"], e, nil) || !m.groupSees(nil, e, nil) {
			t.Fatal("an empty group")
		}
	})
	if err := m.groupArgAllowed(m.Accounts["op"], "mixed:1"); err == nil {
		t.Fatal("an operator may put a machine into a group it does not see")
	}
	if err := m.groupArgAllowed(m.Accounts["op"], "mine:2"); err != nil {
		t.Fatal(err)
	}
	h := m.Handler()
	call := func(method, path, tok, body string) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+tok)
		r.Header.Set("X-Hcimig", "1")
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	login := func(name string) string {
		code, b := call("POST", "/api/login", "", `{"name":"`+name+`","password":"group-pw-1"}`)
		var lg struct{ Token string }
		json.Unmarshal([]byte(b), &lg)
		if code != 200 || lg.Token == "" {
			t.Fatalf("login %s: %d %s", name, code, b)
		}
		return lg.Token
	}
	op, look := login("op"), login("look")
	if code, b := call("GET", "/api/app-groups", op, ""); code != 200 || !strings.Contains(b, `"name":"mine"`) || strings.Contains(b, "mixed") {
		t.Fatalf("an operator's list: %d %s", code, b)
	}
	if code, _ := call("GET", "/api/app-groups/mixed", op, ""); code != 404 {
		t.Fatalf("a group outside the scope: %d", code)
	}
	if code, b := call("POST", "/api/app-groups/mixed/cutover", op, ""); code != 404 {
		t.Fatalf("cutover of a group outside the scope: %d %s", code, b)
	}
	if code, b := call("POST", "/api/app-groups/mine/add", op, `{"ids":["d"],"tier":1}`); code != 200 || !strings.Contains(b, `"refused":[{"id":"d"`) {
		t.Fatalf("adding a machine outside the scope: %d %s", code, b)
	}
	if code, b := call("POST", "/api/jobs/c/set-app-group?arg=mixed", op, ""); code != 403 {
		t.Fatalf("the job action into a group outside the scope: %d %s", code, b)
	}
	if code, b := call("POST", "/api/machines/act", op, `{"action":"set-app-group","arg":"mixed:1","ids":["a"]}`); code != 403 {
		t.Fatalf("the bulk action into a group outside the scope: %d %s", code, b)
	}
	if code, b := call("POST", "/api/app-groups/mine/set-tier", op, `{"ids":["b"],"tier":3}`); code != 200 || b == "" {
		t.Fatalf("an operator on its own group: %d %s", code, b)
	}
	if code, b := call("POST", "/api/app-groups", op, `{"name":"new-one"}`); code != 200 {
		t.Fatalf("an operator makes a group: %d %s", code, b)
	}
	// A viewer looks, and changes nothing.
	if code, b := call("GET", "/api/app-groups/mine", look, ""); code != 404 && code != 200 {
		t.Fatalf("a viewer: %d %s", code, b)
	}
	for _, p := range []string{"/api/app-groups/mine/cutover", "/api/app-groups/mine/give-up", "/api/app-groups"} {
		if code, b := call("POST", p, look, `{"name":"x"}`); code != 403 {
			t.Fatalf("a viewer may POST %s: %d %s", p, code, b)
		}
	}
	// The cutover as an operator is recorded with the account's name.
	if code, b := call("POST", "/api/app-groups/mine/cutover", op, ""); code != 200 {
		t.Fatalf("an operator's cutover: %d %s", code, b)
	}
	f.with(func(m *Manager) {
		if by := m.AppGroups["mine"].Cut.By; by != "account op" {
			t.Fatalf("who asked: %q", by)
		}
		if by := m.handoffOf(m.Jobs["a"]).CutoverBy; by != "op" {
			t.Errorf("the record of its machine: cutover by %q", by)
		}
	})
}

// A cutover planned for a group starts at its time when every machine is
// ready, waits and says why when one is not, and is dropped after the
// grace time. A wave's plan reaches the group once.
func TestAppGroupPlannedCutover(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	app := f.add("app", "shop", 2, "keep", "linux", "")
	at := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	f.with(func(m *Manager) {
		// A machine had a time of its own: one plan for one group.
		own := time.Now().Add(time.Hour)
		app.CutoverPlan = &own
	})
	code, out := f.post("/api/app-groups/shop/plan", `{"at":"`+at.Format(time.RFC3339)+`"}`)
	if code != 200 || out["own_plans_dropped"].(float64) != 1 {
		t.Fatalf("plan: %d %v", code, out["_raw"])
	}
	if code, _ := f.post("/api/app-groups/shop/plan", `{"at":"`+time.Now().Add(-time.Minute).Format(time.RFC3339)+`"}`); code != 400 {
		t.Fatalf("a time in the past: %d", code)
	}
	f.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		m.appGroupTick()
		if g.Cut != nil || app.CutoverPlan != nil || g.Plan == nil || !g.Plan.Equal(at) {
			t.Fatalf("before its time: cut=%v plan=%v", g.Cut, g.Plan)
		}
		// Its time has come, one machine is not ready: it waits, says why.
		past := time.Now().Add(-10 * time.Minute)
		g.Plan = &past
		app.State = "syncing"
		m.appGroupTick()
		if g.Cut != nil || g.Plan == nil || !strings.Contains(g.PlanWait, "app: a copy is running") {
			t.Fatalf("did not wait: %q", g.PlanWait)
		}
		// Ready within the grace time: it starts.
		app.State = "synced"
		m.appGroupTick()
		if !g.Cut.active() || g.Plan != nil || g.Cut.By != "its planned time" {
			t.Fatalf("did not start when ready: %+v", g.Cut)
		}
		if app.CutoverBy != "admin (planned)" {
			t.Errorf("the record of its machine: cutover by %q", app.CutoverBy)
		}
	})
	// Too late: dropped, nothing started.
	f2 := newGroupFix(t)
	f2.add("db", "shop", 1, "keep", "linux", "")
	late := f2.add("app", "shop", 2, "keep", "linux", "")
	f2.with(func(m *Manager) {
		g := m.AppGroups["shop"]
		old := time.Now().Add(-cutoverPlanGrace - time.Minute)
		g.Plan = &old
		late.State = "syncing"
		m.appGroupTick()
		if g.Plan != nil || g.PlanMissed == nil || g.Cut != nil {
			t.Fatalf("a plan past its grace time: %+v", g)
		}
	})
	if f2.finals("db") != 0 {
		t.Fatal("a missed plan started something")
	}

	// A wave's "plan the cutover": the group is planned once, when all of
	// its machines are in that wave; a group that reaches out of the wave
	// is refused for its machines.
	f3 := newGroupFix(t)
	x := f3.add("x", "in-wave", 1, "keep", "linux", "")
	y := f3.add("y", "in-wave", 2, "keep", "linux", "")
	p := f3.add("p", "half", 1, "keep", "linux", "")
	f3.add("q", "half", 2, "keep", "linux", "")
	z := f3.add("z", "", 0, "keep", "linux", "")
	if code, _ := f3.post("/api/waves", `{"name":"night"}`); code != 200 {
		t.Fatal("wave")
	}
	for _, id := range []string{"x", "y", "p", "z"} {
		if err := f3.m.Action(id, "set-wave", "night"); err != nil {
			t.Fatal(err)
		}
	}
	code, out = f3.post("/api/waves/night/plan-cutover", `{"at":"`+at.Format(time.RFC3339)+`"}`)
	raw := out["_raw"].(string)
	if code != 200 {
		t.Fatalf("wave plan: %d %s", code, raw)
	}
	f3.with(func(m *Manager) {
		g := m.AppGroups["in-wave"]
		if g.Plan == nil || !g.Plan.Equal(at) || x.CutoverPlan != nil || y.CutoverPlan != nil {
			t.Fatalf("the group in the wave was not planned as one: %v %v %v", g.Plan, x.CutoverPlan, y.CutoverPlan)
		}
		if m.AppGroups["half"].Plan != nil || p.CutoverPlan != nil || !strings.Contains(raw, "is not in this wave") {
			t.Fatalf("a group half outside the wave: %s", raw)
		}
		if z.CutoverPlan == nil {
			t.Fatal("a machine without a group lost its plan")
		}
		past := time.Now().Add(-time.Minute)
		g.Plan = &past
		if m.appGroupTick(); x.CutoverBy != "admin (planned)" {
			t.Errorf("the record of a machine whose group the wave planned: cutover by %q", x.CutoverBy)
		}
	})
}

// 200 groups of 10 machines, all cutting over at once: one round of the
// scheduler stays short, and so do the list and a group's page.
func TestAppGroupScale(t *testing.T) {
	if testing.Short() {
		t.Skip("2,000 jobs")
	}
	f := newGroupFix(t)
	m := f.m
	const groups, per = 200, 10
	f.with(func(m *Manager) {
		now := time.Now()
		for gi := 0; gi < groups; gi++ {
			name := fmt.Sprintf("svc-%03d", gi)
			for k := 0; k < per; k++ {
				id := fmt.Sprintf("%s-m%02d", name, k)
				src := &Node{ID: "s-" + id, Kind: "agent", Name: id, LastSeen: now, Machine: &inventory.Machine{Platform: "linux"}, wake: make(chan struct{}, 1)}
				rcv := &Node{ID: "r-" + id, Kind: "receiver", Name: "vm-" + id, LastSeen: now, JobID: id, IPs: []string{"192.0.2.9"}, wake: make(chan struct{}, 1)}
				m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
				j := &Job{ID: id, Name: id, SourceNode: src.ID, Receiver: rcv.ID, State: "synced", Destination: "g", Path: "auto", Token: "tok-" + id, StartDest: true, SourceAfter: "keep",
					VM: &dest.VM{ID: id, Name: id}, Spec: &dest.VMSpec{Name: id}, PassNo: 1, Passes: []Pass{{OK: true, Start: now.Add(-200 * time.Second), Seconds: 100}}}
				m.Jobs[id] = j
				m.track(j)
				if err := m.assignAppGroup(j, name, 1+k%3, true); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	median := func(k int, fn func()) time.Duration {
		var ds []time.Duration
		for i := 0; i < k; i++ {
			t0 := time.Now()
			fn()
			ds = append(ds, time.Since(t0))
		}
		sort.Slice(ds, func(a, b int) bool { return ds[a] < ds[b] })
		return ds[len(ds)/2]
	}
	// Idle: 200 groups, none cutting over.
	idle := median(5, func() { f.tick() })
	// Every group starts its cutover in one go (a wave of 200 services).
	// Making and starting 2,000 machines takes a busy computer under the race
	// detector minutes, and nobody reports in here as real ones do all the
	// time: they count as seen until well after the test.
	f.with(func(m *Manager) {
		for _, n := range m.Nodes {
			n.LastSeen = time.Now().Add(time.Hour)
		}
	})
	t0 := time.Now()
	f.with(func(m *Manager) {
		for _, g := range m.AppGroups {
			if miss, err := m.startGroupCutover(g, "test", false); err != nil {
				t.Fatalf("%s: %v %v", g.Name, err, miss)
			}
		}
	})
	start := time.Since(t0)
	// All 2,000 final copies run, half of them are ready and wait.
	f.with(func(m *Manager) {
		n := 0
		for _, j := range m.Jobs {
			if j.State != "cutover" {
				t.Fatalf("%s: %s", j.ID, j.State)
			}
			if n++; n%2 == 0 {
				m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
			}
		}
	})
	busy := median(5, func() { f.tick() })
	whole := median(3, func() { m.schedulerTick() })
	list := median(3, func() {
		if code, b := apiGet(t, m, f.srv.URL+"/api/app-groups"); code != 200 || len(b) > 420<<10 {
			t.Fatalf("list: %d, %d bytes", code, len(b))
		}
	})
	page := median(3, func() {
		if code, _ := apiGet(t, m, f.srv.URL+"/api/app-groups/svc-100"); code != 200 {
			t.Fatalf("page: %d", code)
		}
	})
	t.Logf("200 groups x 10 machines: group round idle %s, all 200 cutting over %s; starting all 200 cutovers %s; whole scheduler round %s; GET list %s; GET one group %s", idle, busy, start, whole, list, page)
	// A scheduler round is every 15 s; the groups' share of it must be small.
	// The race detector makes everything about ten times slower.
	slow := time.Duration(1)
	if raceOn {
		slow = 10
	}
	if idle > slow*20*time.Millisecond || busy > slow*400*time.Millisecond {
		t.Fatalf("the groups' round is too slow: idle %s, all cutting over %s", idle, busy)
	}
	if list > slow*500*time.Millisecond || page > slow*300*time.Millisecond {
		t.Fatalf("too slow: list %s, page %s", list, page)
	}
	// Slim state carries no group and no per-machine group field beyond
	// the job's own two.
	if code, b := apiGet(t, m, f.srv.URL+"/api/state?jobs=0"); code != 200 || strings.Contains(string(b), "app_groups") || strings.Contains(string(b), "group_wait") {
		t.Fatalf("slim state carries group data: %d", code)
	}
}

// A held group is the one thing about groups on the summary (the Today
// page); the migration report has a section for the groups of its
// machines; and a mapping rule can name the group of the machines it
// matches.
func TestAppGroupSummaryReportAndRule(t *testing.T) {
	f := newGroupFix(t)
	f.add("db", "shop", 1, "keep", "linux", "")
	f.add("app", "shop", 2, "keep", "linux", "")
	m := f.m
	code, b := apiGet(t, m, f.srv.URL+"/api/summary")
	if code != 200 || !strings.Contains(string(b), `"app_groups_held":[]`) {
		t.Fatalf("summary without a held group: %d %s", code, b)
	}
	f.post("/api/app-groups/shop/cutover", "")
	f.finish("db", "")
	f.finish("app", "the destination disk is full")
	code, b = apiGet(t, m, f.srv.URL+"/api/summary")
	var sum struct {
		Held []groupHeld `json:"app_groups_held"`
	}
	json.Unmarshal(b, &sum)
	if code != 200 || len(sum.Held) != 1 || sum.Held[0].Name != "shop" || sum.Held[0].Machine != "app" || sum.Held[0].Why != "member-failed" || !strings.Contains(sum.Held[0].Text, "disk is full") {
		t.Fatalf("summary with a held group: %d %+v", code, sum.Held)
	}
	code, b = apiGet(t, m, f.srv.URL+"/api/migration-report?view=1&lang=en")
	page := string(b)
	for _, want := range []string{"Application groups", "<b>shop</b>", "waits for a person", "ready, not started", "app: the destination disk is full", "an admin", "Waited for a person"} {
		if code != 200 || !strings.Contains(page, want) {
			t.Fatalf("the report lacks %q (%d)", want, code)
		}
	}
	if code, b = apiGet(t, m, f.srv.URL+"/api/migration-report?view=1&lang=th"); code != 200 || !strings.Contains(string(b), "กลุ่มแอปพลิเคชัน") {
		t.Fatalf("the Thai report: %d", code)
	}
	for k := range reportWords["en"] {
		if (strings.HasPrefix(k, "g.") || strings.HasPrefix(k, "gs.") || strings.HasPrefix(k, "gp.") || k == "groups") && reportWords["th"][k] == "" {
			t.Errorf("no Thai words for %s", k)
		}
	}
	if code, b = apiGet(t, m, f.srv.URL+"/api/migration-report?format=csv"); code != 200 || !strings.Contains(string(b), "app_group,app_tier") || !strings.Contains(string(b), ",shop,2") {
		t.Fatalf("the CSV: %d %s", code, b)
	}
	if code, b = apiGet(t, m, f.srv.URL+"/api/migration-report?view=1&app_group=nosuch"); code != 200 || strings.Contains(string(b), "<b>shop</b>") {
		t.Fatalf("the report of another group: %d", code)
	}

	// A mapping rule names the group of the machines it matches.
	m2, _ := testManager(t)
	m2.mu.Lock()
	m2.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m2, "a", "erp-db-01", &Origin{Site: "local"})
	mapNode(m2, "b", "erp-web-01", &Origin{Site: "local"})
	mapNode(m2, "c", "erp-web-02", &Origin{Site: "local"})
	mp := &Mappings{Version: 1, Rules: []*MappingRule{
		{Name: "erp db", Match: MappingMatch{Name: "erp-db-*"}, Target: Target{Destination: "d"}, AppGroup: "erp", AppTier: 1},
		{Name: "erp web", Match: MappingMatch{Name: "erp-web-*"}, Target: Target{Destination: "d"}, AppGroup: "erp", AppTier: 3}}}
	if err := m2.validateMappings(mp); err != nil {
		t.Fatal(err)
	}
	bad := &Mappings{Version: 1, Rules: []*MappingRule{{Name: "x", Target: Target{Destination: "d"}, AppGroup: "two words"}}}
	if err := m2.validateMappings(bad); err == nil {
		t.Fatal("a rule with a bad group name was accepted")
	}
	m2.Mappings = mp
	m2.mu.Unlock()
	ja, err := m2.CreateJob(&Job{SourceNode: "a"})
	if err != nil {
		t.Fatal(err)
	}
	jb, err := m2.CreateJob(&Job{SourceNode: "b"})
	if err != nil {
		t.Fatal(err)
	}
	// A group named with the machine wins over the rule's.
	jc, err := m2.CreateJob(&Job{SourceNode: "c", AppGroup: "own", AppTier: 2})
	if err != nil {
		t.Fatal(err)
	}
	m2.mu.Lock()
	defer m2.mu.Unlock()
	a, b2, c := m2.Jobs[ja.ID], m2.Jobs[jb.ID], m2.Jobs[jc.ID]
	if a.AppGroup != "erp" || a.AppTier != 1 || b2.AppGroup != "erp" || b2.AppTier != 3 || m2.AppGroups["erp"] == nil || !logHas(a, "given by mapping rule erp db") {
		t.Fatalf("by rule: %s/%d %s/%d", a.AppGroup, a.AppTier, b2.AppGroup, b2.AppTier)
	}
	if c.AppGroup != "own" || c.AppTier != 2 || m2.AppGroups["own"] == nil {
		t.Fatalf("named with the machine: %s/%d", c.AppGroup, c.AppTier)
	}
}

// A machine planned from an imported list goes into the application group
// its row names, with the row's order as its tier; a name or an order that
// does not fit leaves the machine without the group and says why, and a
// list never takes a machine out of a group.
func TestPlanGroupPutsAMachineIntoItsGroup(t *testing.T) {
	m := &Manager{Jobs: map[string]*Job{}}
	j := &Job{ID: "j1", Name: "db01", State: "synced", Plan: &JobPlan{List: "l1", Group: "erp-shop", Order: 2}}
	m.Jobs[j.ID] = j
	if note := m.planGroup(j, nil); note != "" || j.AppGroup != "erp-shop" || j.AppTier != 2 || m.AppGroups["erp-shop"] == nil {
		t.Fatalf("from the list: note %q, group %q tier %d", note, j.AppGroup, j.AppTier)
	}
	// The same list again changes nothing and says nothing.
	lines := len(j.Log)
	if note := m.planGroup(j, nil); note != "" || len(j.Log) != lines {
		t.Fatalf("applied twice: note %q, %d new lines", note, len(j.Log)-lines)
	}
	// Another group in a newer list: a machine is in one group at most, so
	// it stays where it is and the note says so.
	j.Plan.Group, j.Plan.Order = "erp-web", 1
	if note := m.planGroup(j, nil); note == "" || j.AppGroup != "erp-shop" || j.AppTier != 2 {
		t.Fatalf("another group: note %q, group %q tier %d", note, j.AppGroup, j.AppTier)
	}
	// A name that is no group's name, on a machine without a group: added
	// to none, with the reason.
	k := &Job{ID: "j2", Name: "web01", State: "synced", Plan: &JobPlan{List: "l1", Group: "ERP shop (prod)", Order: 1}}
	m.Jobs[k.ID] = k
	if note := m.planGroup(k, nil); note == "" || k.AppGroup != "" {
		t.Fatalf("a name with spaces: note %q, group %q", note, k.AppGroup)
	}
	// An order that is not a tier: the group is joined with the first tier.
	k.Plan.Group, k.Plan.Order = "erp-shop", 500
	if note := m.planGroup(k, nil); note == "" || k.AppGroup != "erp-shop" || k.AppTier < 1 || k.AppTier > appGroupMaxTier {
		t.Fatalf("an order that is no tier: note %q, group %q tier %d", note, k.AppGroup, k.AppTier)
	}
	// No group in the list: not taken out.
	j.Plan.Group = ""
	if note := m.planGroup(j, nil); note != "" || j.AppGroup != "erp-shop" {
		t.Fatalf("a list without a group took the machine out: %q", j.AppGroup)
	}
}
