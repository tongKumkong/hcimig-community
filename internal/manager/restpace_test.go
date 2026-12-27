package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp/scptest"
)

// lookPaces: what the answer to a poll of each of these nodes says of its looks (-1: nothing).
func lookPaces(t *testing.T, m *Manager, ids ...string) string {
	t.Helper()
	quickPolls(t)
	h, out := m.Handler(), []string(nil)
	for _, id := range ids {
		r := httptest.NewRequest("POST", "/api/node/poll", strings.NewReader("{}"))
		r.Header.Set("X-Hcimig-Node", id+":s")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var a struct {
			Every *int `json:"look_every"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
		if a.Every == nil {
			out = append(out, "-")
		} else {
			out = append(out, fmt.Sprint(*a.Every))
		}
	}
	return strings.Join(out, " ")
}

// The readers of one connection look at their VMs once in ten seconds together, wherever
// they run, and none sooner than five minutes after its last look.
func TestTheReadersOfAConnectionShareItsPace(t *testing.T) {
	m, _ := testManager(t)
	add := func(id, conn, via, ref string, seen time.Duration) *Node {
		n := &Node{ID: id, Kind: "agent", Name: id, Secret: "s", Conn: conn, Via: via, VMRef: ref, LastSeen: time.Now().Add(-seen),
			Machine: &inventory.Machine{Hostname: id, Platform: "scp"}}
		m.Nodes[id] = n
		return n
	}
	m.mu.Lock()
	for i := 0; i < 1000; i++ {
		via := ""
		if i%2 == 0 {
			via = "col-1" // read by the connection's collector
		}
		add(fmt.Sprintf("a%04d", i), "scp-a", via, fmt.Sprintf("vm-%d", i), 0)
	}
	add("gone", "scp-a", "", "vm-gone", time.Hour)
	add("b1", "vc-b", "", "vm-1", 0)
	for i := 0; i < 40; i++ {
		add(fmt.Sprintf("c%02d", i), "host-c", "host-c", fmt.Sprintf("vm-%d", i), 0)
	}
	m.Conns["vc-e"] = &Connection{Name: "vc-e", Kind: "vsphere"}
	for i := 0; i < 200; i++ {
		add(fmt.Sprintf("e%03d", i), "vc-e", "", fmt.Sprintf("vm-%d", i), 0)
	}
	add("inside", "", "", "", 0)
	add("booted", "hci-d", "", "7", 0).Machine.BootImage = true
	m.mu.Unlock()
	if got := lookPaces(t, m, "a0000", "b1", "inside", "booted"); got != "300 300 - -" {
		t.Errorf("before they were counted: %s", got)
	}
	m.schedulerTick()
	if got := lookPaces(t, m, "a0000", "a0001", "b1", "c00", "e000", "inside", "booted"); got != "10000 10000 300 400 4000 - -" {
		t.Errorf("a thousand readers, one, forty, and 200 that sign in for each look: %s", got)
	}
}

// rowDriver: a platform that counts what it is asked. Nothing ever changes there.
type rowDriver struct {
	cloneDriver
	mu    sync.Mutex
	asked map[string]int // by kind and VM
	n     int
	hold  chan struct{} // set: no answer until it is closed
}

func (d *rowDriver) ask(what string, vm *dest.VM) {
	d.mu.Lock()
	d.asked[what+" "+vm.ID]++
	d.n++
	hold := d.hold
	d.mu.Unlock()
	if hold != nil {
		<-hold
	}
}

func (d *rowDriver) LoadTools(vm *dest.VM) error {
	d.ask("image", vm)
	return errors.New("the tools image is not in the VM's CD drives")
}
func (d *rowDriver) ToolsRunning(vm *dest.VM) (bool, error) { d.ask("tools", vm); return false, nil }
func (d *rowDriver) Power(vm *dest.VM) (string, error)      { d.ask("power", vm); return "stopped", nil }
func (d *rowDriver) RunningNode(vm *dest.VM) (string, error) {
	d.ask("node", vm)
	return "node-1", nil
}
func (d *rowDriver) Cluster() (*dest.Cluster, error) {
	d.ask("cluster", &dest.VM{})
	return &dest.Cluster{Nodes: 3}, nil
}

// rowRig: a manager with a clock of its own and new VMs on one platform, over two of its
// storages.
type rowRig struct {
	*testing.T
	m   *Manager
	d   *rowDriver
	at  time.Time
	off []*Job
}

func newRowRig(t *testing.T) *rowRig {
	r := &rowRig{T: t, d: &rowDriver{asked: map[string]int{}}, at: time.Now()}
	kind := "rest-" + t.Name()
	dest.Register(kind, func(map[string]string) (dest.Driver, error) { return r.d, nil })
	r.m, _ = testManager(t)
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.now = func() time.Time { return r.at }
	for _, name := range []string{"fast", "slow"} {
		r.m.Dests[name] = &Destination{Name: name, Driver: kind, Params: map[string]string{"url": "https://192.0.2.11"}}
	}
	return r
}

// add makes n machines, whose names begin with kind.
func (r *rowRig) add(kind string, n int, f func(j *Job)) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("%s%04d", kind, i)
		j := &Job{ID: id, Name: id, Destination: []string{"fast", "slow"}[i%2], State: "synced", VM: &dest.VM{ID: id, Name: id}, Spec: &dest.VMSpec{Name: id}}
		f(j)
		r.m.Jobs[id] = j
	}
}

func (r *rowRig) noImage(j *Job) { j.VM.NoTools = true }

// cutOver: j was cut over so long ago.
func (r *rowRig) cutOver(j *Job, ago time.Duration) {
	at := r.at.Add(-ago)
	j.State, j.Check = "done", &AfterCheck{State: checkOK, Since: at, At: at, Rows: []CheckRow{{Key: rowStarted, State: rowDone, At: at}}}
}

func (r *rowRig) foundOff(j *Job) {
	r.cutOver(j, time.Minute)
	j.Check.Rows[0].State, j.Tools = rowLook, "running"
	r.off = append(r.off, j)
}

func (r *rowRig) toolsOpen(j *Job) {
	r.cutOver(j, 3*time.Hour)
	j.Tools, j.ToolsSince = "waiting", &j.Check.Since
}

// rounds of the scheduler, and how many questions they were. Each waits for the answers.
func (r *rowRig) rounds(n int, each func()) int {
	r.Helper()
	r.d.mu.Lock()
	was := r.d.n
	r.d.mu.Unlock()
	for i := 0; i < n; i++ {
		if each != nil {
			each()
		}
		r.m.mu.Lock()
		r.at = r.at.Add(15 * time.Second)
		r.m.restTick()
		r.m.toolsTick()
		for _, j := range r.off {
			r.m.offTick(j, r.at)
		}
		r.m.noToolsTick()
		r.m.sameNodeTick()
		r.m.mu.Unlock()
		for k := 0; r.d.hold == nil && r.asking(); k++ {
			if k > 5000 {
				r.Fatal("a question has no answer")
			}
			time.Sleep(200 * time.Microsecond)
		}
	}
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	return r.d.n - was
}

func (r *rowRig) asking() bool {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	for _, j := range r.m.Jobs {
		if j.toolsAsking || j.noToolsAsking || j.checkAsking {
			return true
		}
	}
	return r.m.nodesAsked || len(r.m.lateBusy) > 0
}

// fewest and most questions about one VM, of so many VMs.
func (r *rowRig) each(what string) (few, most, vms int) {
	r.d.mu.Lock()
	defer r.d.mu.Unlock()
	for k, n := range r.d.asked {
		if strings.HasPrefix(k, what+" ") {
			if vms++; vms == 1 || n < few {
				few = n
			}
			if n > most {
				most = n
			}
		}
	}
	return few, most, vms
}

const restHour = 240 // rounds

// A thousand new VMs on one platform: hcimig asks it one thing in ten seconds, whatever
// they wait for and right after a restart too. Everything gets its turn, and first what
// somebody may be waiting for.
func TestWhatNobodyWaitsForIsAskedInTurn(t *testing.T) {
	r := newRowRig(t)
	r.add("image", 1000, r.noImage)
	r.add("tools", 20, r.toolsOpen)
	r.add("off", 3, r.foundOff)
	r.add("pair", 10, func(j *Job) {
		r.cutOver(j, time.Hour)
		j.Tools, j.PairJobs = "running", []string{"off0000"}
	})
	for h := 1; h <= 5; h++ {
		if n := r.rounds(restHour, nil); n > 360+restAtOnce || n < 340 {
			t.Errorf("hour %d: %d questions", h, n)
		}
	}
	if few, most, vms := r.each("image"); vms != 1000 || few < 1 || most > 2 {
		t.Errorf("tools image: %d VMs, asked %d to %d times", vms, few, most)
	}
	if few, most, vms := r.each("tools"); vms != 20 || few < 5 || most > 30 {
		t.Errorf("guest tools: %d VMs, asked %d to %d times", vms, few, most)
	}
	if few, _, vms := r.each("power"); vms != 3 || few < 25 {
		t.Errorf("found off: %d VMs, asked %d times and more", vms, few)
	}
}

// A few machines do not notice the row.
func TestAFewNewVMsAreAskedAboutAsOften(t *testing.T) {
	r := newRowRig(t)
	r.add("image", 4, r.noImage)
	r.add("tools", 2, r.toolsOpen)
	r.add("off", 1, r.foundOff)
	r.rounds(2*restHour, nil)
	for what, want := range map[string]int{"image": 60, "tools": 12, "power": 24} {
		if few, most, _ := r.each(what); few < want*8/10 || most > want+1 {
			t.Errorf("%s: asked %d to %d times in two hours, not %d", what, few, most, want)
		}
	}
}

// Sources that are read and new VMs that wait on one platform share its pace.
func TestReadersAndNewVMsOfOnePlatformShareIt(t *testing.T) {
	r := newRowRig(t)
	const conn = "https://192.0.2.11"
	r.m.mu.Lock()
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("a%03d", i)
		r.m.Nodes[id] = &Node{ID: id, Kind: "agent", Name: id, Conn: conn, VMRef: id, LastSeen: time.Now().Add(time.Hour), Machine: &inventory.Machine{Hostname: id}}
	}
	r.m.mu.Unlock()
	r.rounds(1, nil)
	if n := r.m.lookEvery("a000"); n != 1000 {
		t.Errorf("a hundred readers alone look every %d s", n)
	}
	r.add("image", 1000, r.noImage)
	if n := r.rounds(restHour, nil); n > 180+restAtOnce || n < 170 {
		t.Errorf("%d questions beside the readers", n)
	}
	if n := r.m.lookEvery("a000"); n != 2000 {
		t.Errorf("a hundred readers beside new VMs that wait look every %d s", n)
	}
}

// A platform that does not answer is not asked more and more.
func TestASlowPlatformIsNotAskedMeanwhile(t *testing.T) {
	r := newRowRig(t)
	hold := make(chan struct{})
	r.d.hold = hold
	r.add("image", 100, r.noImage)
	r.add("off", 1, r.foundOff)
	n := r.rounds(restHour, nil)
	r.d.mu.Lock()
	r.d.hold = nil
	r.d.mu.Unlock()
	close(hold)
	if n > restAtOnce {
		t.Errorf("%d questions while the first had no answer", n)
	}
	for k := 0; r.asking(); k++ {
		if k > 5000 {
			t.Fatal("a question has no answer")
		}
		time.Sleep(time.Millisecond)
	}
	if n := r.rounds(restHour, nil); n < 340 {
		t.Errorf("%d questions in the hour after it answered", n)
	}
}

// The report of a thousand machines is open on a screen on the wall, and is read again each
// time that something changes.
func TestAReportLeftOpenAsksInTurn(t *testing.T) {
	r := newRowRig(t)
	var ids []string
	r.add("late", 1000, func(j *Job) {
		r.cutOver(j, 30*24*time.Hour)
		ids = append(ids, j.ID)
	})
	r.m.mu.Lock()
	for _, j := range r.m.Jobs {
		j.toolsAsked = r.at.Add(-20 * time.Hour)
	}
	r.m.mu.Unlock()
	open := func() { r.m.lateAsk(ids) }
	if n := r.rounds(4, open); n < lateMost || n > lateMost+2*restAtOnce {
		t.Errorf("the first minute: %d questions", n)
	}
	for h := 1; h <= 3; h++ {
		if n := r.rounds(restHour, open); n > 360+lateMost+restAtOnce {
			t.Errorf("hour %d: %d questions", h, n)
		}
	}
	if few, _, vms := r.each("tools"); vms != 1000 || few < 1 {
		t.Errorf("%d VMs were asked about", vms)
	}
}

// The figures that the check before a cutover needs: an SCP's places are read one after the
// other, again once they are old, and one that cannot be read is left alone for a while.
func TestThePlacesOfAnSCPAreReadInTurn(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	at := time.Now()
	places := [][2]string{{scptest.Tenant1, scptest.PoolA}, {scptest.Tenant1, scptest.PoolB}, {"", scptest.PoolA}, {"", scptest.PoolB}}
	var jobs []*Job
	m.mu.Lock()
	m.now = func() time.Time { return at }
	for i, p := range places {
		id := fmt.Sprintf("j%d", i)
		jobs = append(jobs, &Job{ID: id, Name: id, State: "synced", Destination: "hci-itg", Spec: &dest.VMSpec{Name: id, CPUs: 1, MemoryMB: 1024},
			Target: &Target{SCP: "scp", Tenant: p[0], Pool: p[1]}, SCP: &Handover{State: "waiting"}})
		m.Jobs[id] = jobs[i]
	}
	m.mu.Unlock()
	settle := func(what string, ok func() bool) {
		t.Helper()
		for k := 0; ; k++ {
			m.mu.Lock()
			done := ok()
			m.mu.Unlock()
			if done {
				return
			}
			if k > 10000 {
				t.Fatal(what)
			}
			time.Sleep(time.Millisecond)
		}
	}
	tries := 0
	rounds := func(n int) (calls int) {
		t.Helper()
		was := len(f.Calls(""))
		for i := 0; i < n; i++ {
			m.mu.Lock()
			at = at.Add(15 * time.Second)
			m.restTick()
			m.scpWarmTick()
			for _, when := range m.scpWarmAt {
				if when.Equal(at) {
					tries++
				}
			}
			m.mu.Unlock()
			settle("the figures were not read", func() bool { return m.rest["scp"] == nil || m.rest["scp"].asking == 0 })
		}
		return len(f.Calls("")) - was
	}
	read := func() (n int) {
		for _, p := range places {
			if pl := m.scpc.place("scp", p[0], p[1]); pl != nil && pl.Err == "" && time.Since(pl.At) < scpMaxAge {
				n++
			}
		}
		return n
	}
	age := func() {
		m.scpc.mu.Lock()
		defer m.scpc.mu.Unlock()
		e := m.scpc.entry("scp")
		e.inv.At = e.inv.At.Add(-scpMaxAge)
		for _, pl := range e.places {
			pl.At = pl.At.Add(-scpMaxAge)
		}
	}
	if rounds(1); read() != 1 {
		t.Errorf("%d places in the first round", read())
	}
	if rounds(16); read() != len(places) {
		t.Errorf("%d places after four minutes", read())
	}
	if n := rounds(restHour); n != 0 {
		t.Errorf("%d calls while the figures are new", n)
	}
	age()
	was := len(f.Calls(""))
	if n := rounds(16); read() != len(places) || n != 2*scpPlaceLists+2*(scpPlaceLists-1)+4 { // (SCP's own tenant has no quota)
		t.Errorf("%d places read again, with %d calls: %v", read(), n, f.Calls("")[was:])
	}

	// Somebody orders a cutover, and the figures are old: they are read again at once, once,
	// but not for a report.
	age()
	was = len(f.Calls(""))
	m.mu.Lock()
	m.scpCheckBeforeCutover(jobs[1], false)
	for i := 0; i < 3; i++ {
		m.scpCheckBeforeCutover(jobs[0], true) // no network was chosen: a no from old figures counts too
	}
	m.mu.Unlock()
	settle("the old figures were not read again", func() bool { return read() == 1 })
	if n := len(f.Calls("")) - was; n != scpPlaceLists+4 {
		t.Errorf("%d calls for one place: %v", n, f.Calls("")[was:])
	}

	age()
	f.Lose = func(string, string) string { return "403" }
	tries = 0
	if rounds(40); read() != 0 || tries > 3*len(places) || tries < len(places) {
		t.Errorf("an SCP that refuses for ten minutes: %d places read, %d tries", read(), tries)
	}
}
