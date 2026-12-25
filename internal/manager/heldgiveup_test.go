package manager

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// giveUpDriver is a destination hcimig operates that can restart a new VM
// from the boot image (or fails to, err).
type giveUpDriver struct {
	addrDriver
	mu  *sync.Mutex
	n   *int
	err error
}

func (d giveUpDriver) Reimage(*dest.VM) error {
	if d.err != nil {
		return d.err
	}
	d.mu.Lock()
	*d.n++
	d.mu.Unlock()
	return nil
}

type giveUpCase struct {
	t     *testing.T
	m     *Manager
	mu    sync.Mutex
	n     int
	err   error
	calls []string
}

func newGiveUpCase(t *testing.T) *giveUpCase {
	c := &giveUpCase{t: t}
	name := "giveup-test-" + strings.ReplaceAll(t.Name(), "/", "-")
	dest.Register(name, func(map[string]string) (dest.Driver, error) {
		return giveUpDriver{addrDriver: addrDriver{calls: &c.calls}, mu: &c.mu, n: &c.n, err: c.err}, nil
	})
	c.m, _ = collectorManager(t, t.TempDir())
	c.m.mu.Lock()
	c.m.Dests["g"] = &Destination{Name: "g", Driver: name}
	c.m.mu.Unlock()
	return c
}

func (c *giveUpCase) reimaged() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// held makes a machine whose cutover gave its order to the source (as
// after is set; set changes the job first) and was then held by its
// before-start hook. A reader source (VMware). Without the lock.
func (c *giveUpCase) held(id, after string, set func(j *Job)) (*Job, *Node, *Node) {
	m := c.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := &Node{ID: "src-" + id, Name: id, Kind: "agent", LastSeen: time.Now(), tookAt: takesOrders, wake: make(chan struct{}, 1), VMRef: "vm-" + id,
		Machine: &inventory.Machine{Platform: "vmware"}}
	// The new VM is off, switched to its own disk: it does not report.
	rcv := &Node{ID: "rcv-" + id, Name: "vm-" + id, Kind: "receiver", JobID: id, LastSeen: time.Now().Add(-time.Hour), wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: id, Name: id, Destination: "g", State: "cutover", StartDest: true, KeepAgent: true, SourceAfter: after, SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true, OK: true, Finalized: true, Start: time.Now().Add(-time.Minute)}}}
	m.Jobs[id] = j
	m.track(j)
	m.cutoverBegins(j)
	if set != nil {
		set(j)
	}
	m.sourceOff(j, src)
	j.HookHold = &HookHold{At: time.Now(), Point: hookStart, Why: "refused", Status: 503, Where: "dns", Source: j.CutSrc}
	m.hookHeldState(j)
	return j, src, rcv
}

func (c *giveUpCase) stop(id string) *Job {
	if err := c.m.Action(id, "stop", ""); err != nil {
		c.t.Fatal(err)
	}
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	return c.m.Jobs[id]
}

// F6, the lab, release 145 (Hyper-V lane): a cutover held by its
// before-start hook after the source was shut down for it was given up
// with "Nothing was done to the source", and the source stayed off. Given
// up now, the source is put back as it was before the cutover, whichever
// way it went off; one that was off already stays off; the hold's line
// says what state the source is in while it waits (F7).
func TestHookHeldGiveUpPutsTheSourceBack(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	type want struct {
		cmd, detail, held string
	}
	cases := []struct {
		name, after string
		set         func(j *Job)
		want        want
	}{
		{"shutdown", "shutdown", nil, want{"start-source", "The source VM is started again through its platform", "the source was shut down for this cutover and stays off while the cutover waits"}},
		{"disconnect", "disconnect", nil, want{"", stillOffNet + ": hcimig has no record of which of its network cards were disconnected", "the source was taken off the network for this cutover and stays off it"}},
		{"net-first", "disconnect", func(j *Job) {
			j.SrcNetOffFirst, j.SrcOffFinal, j.SrcNetCards = true, "net-off", []NetCard{{ID: "4000", Name: "Network adapter 1"}}
		}, want{"reconnect-source", "The source's network cards that were disconnected (1) are connected again through its platform", "stays off it while the cutover waits"}},
		{"shut-first", "shutdown", func(j *Job) { j.SrcOffFirst, j.SrcOffFinal = true, "off" }, want{"start-source", "The source VM is started again through its platform", "hcimig asks its platform about once a minute"}},
		{"was-off", "shutdown", func(j *Job) { j.SrcWasOff, j.SrcOffFinal = true, "off" }, want{"", "was off before the cutover and was left off", "the source was off before the final copy already: hcimig leaves it off"}},
	}
	for _, k := range cases {
		j, src, _ := c.held(k.name, k.after, k.set)
		m.mu.Lock()
		held := j.Detail
		m.mu.Unlock()
		if !strings.Contains(strings.ToLower(held), strings.ToLower(k.want.held)) || strings.Contains(held, "What the cutover does to the source is done") {
			t.Fatalf("%s: the hold's line: %q", k.name, held)
		}
		j = c.stop(k.name)
		m.mu.Lock()
		m.srcBackOnTick()
		d, q := j.Detail, append([]Command(nil), src.queue...)
		m.mu.Unlock()
		if strings.Contains(d, "Nothing was done to the source") || !strings.Contains(d, k.want.detail) {
			t.Fatalf("%s: given up: %q", k.name, d)
		}
		n := 0
		for _, cmd := range q {
			if cmd.Cmd == "start-source" || cmd.Cmd == "reconnect-source" {
				n++
				if cmd.Cmd != k.want.cmd {
					t.Fatalf("%s: told %s", k.name, cmd.Cmd)
				}
			}
		}
		if want := 0; k.want.cmd != "" {
			want = 1
			if n != want {
				t.Fatalf("%s: put back %d times: %+v", k.name, n, q)
			}
		} else if n != 0 {
			t.Fatalf("%s: put back although it should not be: %+v", k.name, q)
		}
	}
}

// The address hold comes before anything is ordered of the source: given
// up, a source shut down before its final copy is started again by
// srcBackOnTick, as before, and nothing else is told to it.
func TestAddressHeldGiveUpUnchanged(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	m.mu.Lock()
	src := &Node{ID: "src-a", Name: "a", Kind: "agent", LastSeen: time.Now(), wake: make(chan struct{}, 1), VMRef: "vm-a", Machine: &inventory.Machine{Platform: "vmware"}}
	m.Nodes[src.ID] = src
	j := &Job{ID: "a", Name: "a", Destination: "g", State: "failed", FailedStep: "address.look", StartDest: true, KeepAgent: true, SourceAfter: "shutdown", SourceNode: src.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: "a"}, Passes: []Pass{{Final: true, OK: true}}}
	m.Jobs["a"] = j
	m.cutoverBegins(j)
	j.SrcOffFirst, j.SrcOffFinal = true, "off"
	j.SourceHold = &SourceHold{At: time.Now(), Why: "address", After: "shutdown"}
	m.mu.Unlock()
	j = c.stop("a")
	m.mu.Lock()
	m.srcBackOnTick()
	d, n := j.Detail, 0
	for _, cmd := range src.queue {
		if cmd.Cmd == "start-source" {
			n++
		}
	}
	sw := j.GivenUpSwitched
	m.mu.Unlock()
	if n != 1 || !strings.Contains(d, "The source, which was shut down before the final copy, is started again") || sw || c.reimaged() != 0 {
		t.Fatalf("address hold given up: started %d, switched %v, reimaged %d: %q", n, sw, c.reimaged(), d)
	}
}

// F4: Stop on a cutover held after its new VM was switched to its own disk
// gave the cutover up, and the next cutover was refused with "is it still
// booted from the hcimig ISO?". Now the new VM is restarted from the
// hcimig image, as for a group that gave up; where that cannot be done,
// the record and the refusals say to do it first.
func TestHookHeldGiveUpRestartsTheNewVMFromTheImage(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	j, _, _ := c.held("vm", "keep", nil)
	j = c.stop("vm")
	deadline := time.Now().Add(5 * time.Second)
	for c.reimaged() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	m.mu.Lock()
	d, sw := j.Detail, j.GivenUpSwitched
	m.mu.Unlock()
	if c.reimaged() != 1 || sw || !strings.Contains(d, "The new VM is started from the boot image again") || !strings.Contains(d, "Nothing was done to the source") {
		t.Fatalf("given up: reimaged %d, still switched %v: %q", c.reimaged(), sw, d)
	}

	// The platform refuses the restart: the record says what to do, and
	// so do the refusals of a copy and of the start.
	c.err = errors.New("the platform is busy")
	j, _, _ = c.held("vm2", "keep", nil)
	j = c.stop("vm2")
	deadline = time.Now().Add(5 * time.Second)
	for !logHasLocked(m, j, "could not be restarted from the hcimig image") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !logHasLocked(m, j, restartFirst) {
		m.mu.Lock()
		l := strings.Join(j.Log, "\n")
		m.mu.Unlock()
		t.Fatalf("the failed restart:\n%s", l)
	}
	err := m.Action("vm2", "cutover", "")
	if err == nil || !strings.Contains(err.Error(), restartFirst) {
		t.Fatalf("a cutover after the failed restart: %v", err)
	}
	if err := m.Action("vm2", "boot", ""); err == nil || !strings.Contains(err.Error(), restartFirst) {
		t.Fatalf("the start after the failed restart: %v", err)
	}
}

func logHasLocked(m *Manager, j *Job, s string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return logHas(j, s)
}

// The same give-up through the machine's application group: its source is
// put back and its switched new VM restarted from the image.
func TestHookHeldGroupGiveUpPutsTheSourceBack(t *testing.T) {
	c := newGiveUpCase(t)
	m := c.m
	j, src, _ := c.held("grp", "shutdown", func(j *Job) { j.AppGroup = "g" })
	m.mu.Lock()
	g := &AppGroup{Name: "g", Cut: &GroupCut{ID: "x", Phase: "giving-up", Tier: 1, Tiers: 1, Members: map[string]*GroupMember{"grp": {Name: "grp", Tier: 1}}}}
	if m.AppGroups == nil {
		m.AppGroups = map[string]*AppGroup{}
	}
	m.AppGroups["g"] = g
	m.groupGivingUp(g)
	m.srcBackOnTick()
	d, started := j.Detail, told(src, "start-source") != nil
	m.mu.Unlock()
	if !started || strings.Contains(d, "Nothing was done to the source") || !strings.Contains(d, "The new VM is started from the boot image again") {
		t.Fatalf("group give-up: started %v: %q", started, d)
	}
	deadline := time.Now().Add(5 * time.Second)
	for c.reimaged() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if c.reimaged() != 1 {
		t.Fatalf("the new VM was not restarted from the image: %d", c.reimaged())
	}
}

// After the final copy the reader could not shut the source down, or could not take
// every card off the network. The guest may go off yet, and the cards that came off
// are off: the source is put back when the cutover is given up, or a copy ends it.
func TestASourceThatWentOffHalfWayIsPutBack(t *testing.T) {
	for _, k := range []struct{ name, after, cards, want, line string }{
		{"shutdown", "shutdown", "", "start-source", "The source VM is started again through its platform"},
		{"one-card", "disconnect", `[{"id": "vif1", "name": "02:00:00:00:00:01"}]`, "reconnect-source vif1", "network cards that were disconnected (1) are connected again"},
		{"no-card", "disconnect", "null", "", "could not be taken off the network for this cutover: it works on"},
	} {
		for _, how := range []string{"stop", "sync"} {
			t.Run(k.name+" "+how, func(t *testing.T) {
				c := newGiveUpCase(t)
				m := c.m
				j, src, _ := c.held("db", k.after, nil)
				m.mu.Lock()
				f := trace.F{}
				if k.cards != "" {
					json.Unmarshal([]byte(`{"net_cards": `+k.cards+`}`), &f)
				}
				m.sourceOffEvent(j, &trace.Event{T: time.Now(), Step: "power.source-off", Role: "source", Ph: trace.PhFail, Pass: j.PassNo, F: f, Err: "no answer"})
				j.HookHold, j.SourceHold, src.queue = nil, &SourceHold{At: time.Now(), Why: "failed", After: k.after, Again: true}, nil
				if how == "stop" {
					m.mu.Unlock()
					c.stop("db")
					m.mu.Lock()
					if !strings.Contains(j.Detail, k.line) {
						t.Errorf("the machine's line: %q", j.Detail)
					}
				} else {
					m.heldOver(j) // a copy starts, and ends
					j.State = "synced"
				}
				for i := 0; i < 2; i++ {
					m.srcBackOnTick()
				}
				got := ""
				for _, o := range src.queue {
					if got += o.Cmd; len(o.Cards) > 0 {
						got += " " + o.Cards[0].ID
					}
				}
				m.mu.Unlock()
				if got != k.want {
					t.Errorf("orders to the reader: %q, want %q", got, k.want)
				}
			})
		}
	}
}

// The agent removed itself with the order to go off the network, and that
// failed: its source works on, but for the services that were stopped for the
// final copy, and nobody is there to start them. Whoever gives the cutover up is
// told how.
func TestGiveUpSaysWhichServicesStayStopped(t *testing.T) {
	c := newGiveUpCase(t)
	j, src, _ := c.held("db", "disconnect", nil)
	c.m.mu.Lock()
	src.VMRef, src.Machine.Platform, j.KeepAgent = "", "linux", false
	src.Removal = &Removal{Job: "db", State: "removed"}
	j.HookHold, j.SourceHold, j.CutSrc = nil, &SourceHold{At: time.Now(), Why: "failed", After: "disconnect"}, "net-off"
	j.SrcServices, j.SrcSvcStopped = []string{"db"}, []string{"db.service"}
	c.m.mu.Unlock()
	c.stop("db")
	waitUntil(t, c.m, "the new VM's restart from the image", func() bool { return j.busy == "" })
	c.m.mu.Lock()
	defer c.m.mu.Unlock()
	src.LastSeen = time.Now().Add(-time.Hour)
	for i := 0; i < 2; i++ {
		c.m.srcServicesTick()
	}
	if !strings.Contains(j.Detail, "it works on") || strings.Count(j.Detail, "systemctl start db.service") != 1 || loggedIn(j, "as soon as the agent reports") {
		t.Fatalf("the machine's line: %q, the record %q", j.Detail, j.Log)
	}
}
