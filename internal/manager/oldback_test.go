package manager

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// oldVMRig has machines that were cut over two hours ago, and a platform that lists
// their sources.
type oldVMRig struct {
	*checkRig
	t     *testing.T
	rows  []vmRow
	calls int32
	asks  []func()
}

func newOldVMRig(t *testing.T) *oldVMRig {
	t.Helper()
	r := &oldVMRig{checkRig: newCheckRig(t), t: t}
	connKinds["old-test"] = listKind{rows: &r.rows, calls: &r.calls}
	was := oldLists
	oldLists = func(f func()) { r.asks = append(r.asks, f) } // run by look, one after another
	t.Cleanup(func() { delete(connKinds, "old-test"); oldLists = was })
	m := r.m
	r.listen()
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "old-test", URL: "https://192.0.2.10", User: "u", password: "p"}
	m.mu.Unlock()
	return r
}

// done: machine id was cut over ago, and cut says what became of its source then
// ("off", "was-off", "net-off", "" for one that was left running).
func (r *oldVMRig) done(id, cut string, ago time.Duration) (*Job, *Node) {
	r.t.Helper()
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	src := r.source("src-"+id, "", true, "")
	src.Name, src.Conn, src.JobID, src.wake = id, "vc", id, make(chan struct{}, 1)
	src.LastSeen = time.Now().Add(-ago)
	j := r.cut(r.t, id, "", func(j *Job) { j.StartDest = false })
	at := time.Now().Add(-ago).UTC()
	j.Passes[0].Start, j.Passes[0].Seconds, j.Check.Since, j.Check.At = at, 0, at, at
	j.CutSrc, j.CutAfter = cut, map[string]string{"": "keep", "off": "shutdown", "was-off": "shutdown", "net-off": "disconnect"}[cut]
	j.SrcWasOff = cut == "was-off"
	j.Origin = &Origin{Connection: "vc"}
	return j, src
}

// look: the platform is asked, and shows the sources so.
func (r *oldVMRig) look(power map[string]string) {
	r.t.Helper()
	m := r.m
	m.mu.Lock()
	r.rows = nil
	for id, p := range power {
		r.rows = append(r.rows, vmRow{Ref: "vm-src-" + id, Name: id, Power: p})
	}
	m.oldAt = time.Time{}
	for _, a := range m.oldAsks {
		a.at = time.Time{}
	}
	m.lists.mu.Lock()
	for _, l := range m.lists.m {
		l.At = l.At.Add(-48 * time.Hour)
	}
	m.lists.mu.Unlock()
	m.oldTick()
	asks := r.asks
	r.asks = nil
	m.mu.Unlock()
	if len(asks) != 1 {
		r.t.Fatalf("%d connections were asked, want 1", len(asks))
	}
	for _, f := range asks {
		f()
	}
}

// state: what the console shows of the old machine of j.
func (r *oldVMRig) state(j *Job) string {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	return r.m.oldState(j)
}

func (r *oldVMRig) row(j *Job, state, part string) {
	r.t.Helper()
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	rowIs(r.t, j, rowSource, state, part)
}

func (r *oldVMRig) logged(j *Job, s string) int {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	return logCount(j, s)
}

// An old VM that a cutover had shut down is powered on: with a folder of VMs, by its
// host, or by a branch that has its electricity again. That is found, said once and
// not again until it was off in between.
func TestOldVMThatIsOnAgainIsSaid(t *testing.T) {
	for _, cut := range []string{"off", "was-off"} {
		t.Run(cut, func(t *testing.T) {
			r := newOldVMRig(t)
			j, _ := r.done("web01", cut, 2*time.Hour)
			r.look(map[string]string{"web01": "poweredOff"})
			if r.state(j) != "off" || r.told("web01") != "" || j.SrcUnsure != nil {
				t.Fatalf("an old VM that is off: %s, told %q, %+v", r.state(j), r.told("web01"), j.SrcUnsure)
			}
			// A person had said of an earlier finding that it is in order.
			r.m.mu.Lock()
			j.Check.Person = &CheckWord{By: "admin", At: time.Now(), Rows: []string{rowSource, rowUp}}
			j.Check.Settled = []PointMark{{Key: rowSource, By: "ann", At: time.Now()}, {Key: rowUp, By: "ann", At: time.Now()}}
			r.m.mu.Unlock()

			r.look(map[string]string{"web01": "poweredOn"})
			if r.state(j) != "on" || r.told("web01") != oldBackKind {
				t.Fatalf("on again: %s, told %q", r.state(j), r.told("web01"))
			}
			r.row(j, rowLook, "the source is on again: its platform showed it running at ")
			if j.Check.State != checkLook || r.logged(j, "hcimig did not start it") != 1 || r.logged(j, "look at the new VM") != 0 || j.State != "done" {
				t.Fatalf("on again: %+v\n%s", j.Check, strings.Join(j.Log, "\n"))
			}
			if s := fmt.Sprint(j.Check.Person.Rows); s != "["+rowUp+"]" {
				t.Errorf("the word on an earlier finding covers %s", s)
			}
			if l := j.Check.Settled; markOf(l, rowSource) != nil || markOf(l, rowUp) == nil {
				t.Errorf("the ticks on earlier findings are %+v", l)
			}
			r.look(map[string]string{"web01": "poweredOn"})
			if r.told("web01") != oldBackKind || r.logged(j, "is on again") != 1 {
				t.Fatalf("said twice: %q\n%s", r.told("web01"), strings.Join(j.Log, "\n"))
			}

			r.look(map[string]string{"web01": "poweredOff"})
			r.row(j, rowChecked, "and had been on again after the cutover")
			if r.state(j) != "off" || r.logged(j, "the source is off now: its platform shows it so") != 1 {
				t.Fatalf("off again: %s\n%s", r.state(j), strings.Join(j.Log, "\n"))
			}
			// It was found off only now: a list that says otherwise is behind.
			r.look(map[string]string{"web01": "poweredOn"})
			if r.state(j) != "off" {
				t.Fatal("a list that began just after the source went off counted")
			}
			r.m.mu.Lock()
			at := j.SrcUnsure.Off.Add(-time.Hour)
			j.SrcUnsure.Off = &at
			r.m.mu.Unlock()
			r.look(map[string]string{"web01": "poweredOn"})
			if r.told("web01") != oldBackKind+" "+oldBackKind {
				t.Fatalf("a second time: told %q", r.told("web01"))
			}
		})
	}
}

// A list is behind, SCP's by half an hour: what it says right after a cutover is no
// news.
func TestALateListIsNoOldVMThatIsOnAgain(t *testing.T) {
	r := newOldVMRig(t)
	fresh, _ := r.done("web01", "off", 5*time.Minute)
	old, _ := r.done("db01", "off", 15*time.Minute)
	r.look(map[string]string{"web01": "poweredOn", "db01": "poweredOn"})
	if r.state(fresh) != "off" || r.state(old) != "on" {
		t.Fatalf("cut over 5 minutes ago: %s, 15 minutes ago: %s", r.state(fresh), r.state(old))
	}
	if oldSettled("scp") <= 30*time.Minute || oldSettled("vsphere") != oldSettles {
		t.Fatalf("SCP %s, vSphere %s", oldSettled("scp"), oldSettled("vsphere"))
	}
}

// A source that was left running, or only taken off its network, may run. Whether it
// is off is taken from the list, and one list may have caught it in a restart.
func TestOldVMThatWasLeftRunning(t *testing.T) {
	r := newOldVMRig(t)
	left, _ := r.done("web01", "", 2*time.Hour)
	net, _ := r.done("db01", "net-off", 2*time.Hour)
	look := func(power, wantLeft, wantNet string) {
		t.Helper()
		r.look(map[string]string{"web01": power, "db01": power})
		if a, b := r.state(left), r.state(net); a != wantLeft || b != wantNet {
			t.Fatalf("%s: left running %q, off the network %q; want %q, %q", power, a, b, wantLeft, wantNet)
		}
	}
	look("poweredOn", "on", "net-off")
	look("poweredOff", "off", "off")
	look("poweredOn", "on", "net-off") // it was a restart
	if r.told("web01")+r.told("db01") != "" || r.logged(left, "its platform")+r.logged(net, "its platform") != 0 || left.SrcUnsure != nil || net.SrcUnsure != nil {
		t.Fatalf("a restart: told %q %q\n%s\n%s", r.told("web01"), r.told("db01"), strings.Join(left.Log, "\n"), strings.Join(net.Log, "\n"))
	}
	look("poweredOff", "off", "off")
	look("suspended", "off", "off")
	if r.logged(left, "hcimig did not shut it down") != 1 || r.logged(net, "hcimig did not shut it down") != 1 {
		t.Fatalf("shut down by somebody:\n%s", strings.Join(left.Log, "\n"))
	}
	r.m.mu.Lock()
	for _, j := range []*Job{left, net} {
		at := j.Old.SeenOff.Add(-time.Hour)
		j.Old.SeenOff = &at
	}
	r.m.mu.Unlock()
	look("poweredOn", "on", "net-off") // one is back beside its new VM, the other has no network
	if r.told("web01") != oldBackKind || r.told("db01") != "" {
		t.Fatalf("told %q and %q", r.told("web01"), r.told("db01"))
	}
	look("???", "on", "net-off")
}

// Somebody had started the source again while the cutover still waited, and the new VM
// was started all the same: nobody knows how the source stands, until a list says it.
func TestOldVMThatSomebodyHadStartedBefore(t *testing.T) {
	r := newOldVMRig(t)
	on, _ := r.done("web01", "off", 2*time.Hour)
	off, _ := r.done("web02", "off", 2*time.Hour)
	net, _ := r.done("db01", "net-off", 2*time.Hour)
	r.m.mu.Lock()
	for _, j := range []*Job{on, off, net} {
		j.SrcStarted = &SrcStarted{Seen: time.Now().Add(-3 * time.Hour), Net: j == net}
	}
	r.m.mu.Unlock()
	if a, b, c := r.state(on), r.state(off), r.state(net); a+b+c != "" {
		t.Fatalf("before a list: %q, %q, %q", a, b, c)
	}
	r.look(map[string]string{"web01": "poweredOn", "web02": "poweredOff", "db01": "poweredOn"})
	if a, b, c := r.state(on), r.state(off), r.state(net); a != "on" || b != "off" || c != "" {
		t.Fatalf("after it: %q, %q, %q", a, b, c)
	}
	if r.told("web01") != oldBackKind || r.told("web02")+r.told("db01") != "" {
		t.Fatalf("told %q, %q, %q", r.told("web01"), r.told("web02"), r.told("db01"))
	}
}

// A new VM was started although nothing had confirmed that its source is off: the
// platform's list says it now, one way or the other.
func TestListSettlesASourceThatNothingConfirmed(t *testing.T) {
	r := newOldVMRig(t)
	off, _ := r.done("web01", "", 2*time.Hour)
	on, _ := r.done("db01", "", 2*time.Hour)
	late, _ := r.done("app01", "", 2*time.Hour)
	r.m.mu.Lock()
	for _, j := range []*Job{off, on, late} {
		j.SrcUnsure = &SrcUnsure{At: time.Now().Add(-2 * time.Hour), Text: "nothing has said that the source is off"}
		r.m.srcUnsureRow(j, time.Now())
	}
	late.SrcUnsure.At = time.Now().Add(time.Minute) // its new VM starts after the list began
	r.m.mu.Unlock()
	if r.state(off) != "" {
		t.Fatalf("before: %q", r.state(off))
	}
	r.look(map[string]string{"web01": "poweredOff", "db01": "poweredOn", "app01": "poweredOn"})
	r.row(off, rowChecked, "after the new VM was started")
	r.row(on, rowLook, "the source is still on: its platform showed it running at ")
	if r.state(off) != "off" || r.state(on) != "on" || r.told("db01") != "check.look" {
		t.Fatalf("%q, %q, told %q", r.state(off), r.state(on), r.told("db01"))
	}
	if r.state(late) != "" || late.SrcUnsure.On || r.told("app01") != "" {
		t.Fatalf("a list from before the start of the new VM counted: %q %+v", r.state(late), late.SrcUnsure)
	}
}

// The finding is about the old machine: the new VM is not in question, and its wave
// goes on.
func TestOldVMThatIsOnAgainHoldsNoWave(t *testing.T) {
	r := newOldVMRig(t)
	j, _ := r.done("web01", "off", 2*time.Hour)
	r.m.mu.Lock()
	r.m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	j.Wave = "w1"
	r.m.Jobs["db01"] = &Job{ID: "db01", Name: "db01", State: "synced", Wave: "w1"}
	r.m.mu.Unlock()
	r.look(map[string]string{"web01": "poweredOn"})
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if j.Check.State != checkLook || r.m.Waves["w1"].Hold != nil {
		t.Fatalf("%s, the wave: %+v", j.Check.State, r.m.Waves["w1"].Hold)
	}
	// Something on the new VM does hold it.
	j.Check.set(rowUp, rowLook, "it does not start", time.Now())
	r.m.checkJudge(j, time.Now())
	if r.m.Waves["w1"].Hold == nil {
		t.Fatal("a new VM that does not start does not hold its wave any more")
	}
}

// The source did not shut down and works on beside the new VM. A person is told, and its
// wave waits, also where the new Windows was said to be no longer activated before that.
func TestSourceNotShutIsToldBesideALicence(t *testing.T) {
	r := newOldVMRig(t)
	j, src := r.done("web01", "off", 2*time.Hour)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	m.Jobs["db01"] = &Job{ID: "db01", Name: "db01", State: "synced", Wave: "w1"}
	src.VMRef, src.Conn, src.AgentFiles, src.Machine = "", "", linuxFiles(), &inventory.Machine{Platform: "windows", OS: "Windows Server 2019"}
	j.Origin, j.StartDest, j.Check.LeftOff, j.Wave = nil, true, false, "w1"
	m.checkUp(j, "the new system itself reported to the manager at its first start")
	m.wayRow(j, rowActivation, rowLook, "its Windows is no longer activated", false, nil)
	if got := r.told("web01"); got != "check.look" || m.Waves["w1"].Hold != nil {
		t.Fatalf("the licence alone: told %q, the wave: %+v", got, m.Waves["w1"].Hold)
	}
	src.LastSeen, src.startedAt = time.Now(), time.Now().Add(-50*time.Hour)
	m.oldAt = time.Time{}
	m.oldTick()
	row := j.Check.row(rowSource)
	if row == nil || row.State != rowLook || j.Check.Why != row.Text {
		t.Fatalf("the source is at work: row %+v, the machine's line %q", row, j.Check.Why)
	}
	if got := r.told("web01"); strings.Count(got, "check.look") != 2 {
		t.Errorf("nobody is told of it: %q", got)
	}
}

// How often a platform is asked: seldom, less the longer the cutover is over, sooner
// while an old VM runs that should not, and never one that cannot answer.
func TestHowOftenThePlatformsAreAsked(t *testing.T) {
	for _, x := range []struct {
		name string
		ago  time.Duration
		age  time.Duration // of the list that is there
		took time.Duration
		set  func(r *oldVMRig, j *Job)
		want bool
	}{
		{"the first day, a list of 20 minutes", 2 * time.Hour, 20 * time.Minute, 0, nil, false},
		{"the first day, a list of 40 minutes", 2 * time.Hour, 40 * time.Minute, 0, nil, true},
		{"the first month, 40 minutes", 5 * 24 * time.Hour, 40 * time.Minute, 0, nil, false},
		{"the first month, 70 minutes", 5 * 24 * time.Hour, 70 * time.Minute, 0, nil, true},
		{"later, 5 hours", 60 * 24 * time.Hour, 5 * time.Hour, 0, nil, false},
		{"later, 25 hours", 60 * 24 * time.Hour, 25 * time.Hour, 0, nil, true},
		{"a list that takes a minute", 2 * time.Hour, 80 * time.Minute, time.Minute, nil, false},
		{"on again", 5 * 24 * time.Hour, 6 * time.Minute, 0, func(r *oldVMRig, j *Job) {
			j.SrcUnsure = &SrcUnsure{At: time.Now(), On: true, Found: foundOnAgain}
		}, true},
		{"off in one list", 60 * 24 * time.Hour, 11 * time.Minute, 0, func(r *oldVMRig, j *Job) {
			at := time.Now()
			j.CutSrc, j.Old = "", &OldMachine{SeenOff: &at}
		}, true},
		{"the source VM is deleted", 2 * time.Hour, 3 * time.Hour, 0, func(r *oldVMRig, j *Job) { j.Origin.Gone = true }, false},
		{"no password", 2 * time.Hour, 3 * time.Hour, 0, func(r *oldVMRig, j *Job) { r.m.Conns["vc"].password = "" }, false},
		{"the platform refused the sign-in", 2 * time.Hour, 3 * time.Hour, 0, func(r *oldVMRig, j *Job) { r.m.Conns["vc"].Refused = &SignInRefused{At: time.Now()} }, false},
		{"it did not answer the last time", 2 * time.Hour, 3 * time.Hour, 0, func(r *oldVMRig, j *Job) {
			r.m.oldAsks = map[string]*oldAsk{"vc": {failed: true, at: time.Now().Add(-time.Hour)}}
		}, false},
		{"it did not answer hours ago", 2 * time.Hour, 5 * time.Hour, 0, func(r *oldVMRig, j *Job) {
			r.m.oldAsks = map[string]*oldAsk{"vc": {failed: true, at: time.Now().Add(-3 * time.Hour)}}
		}, true},
		{"it is being asked", 2 * time.Hour, 5 * time.Hour, 0, func(r *oldVMRig, j *Job) {
			r.m.oldAsks = map[string]*oldAsk{"vc": {busy: true}}
		}, false},
		{"not cut over", 2 * time.Hour, 5 * time.Hour, 0, func(r *oldVMRig, j *Job) { j.State = "synced" }, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			r := newOldVMRig(t)
			j, _ := r.done("web01", "off", x.ago)
			r.m.mu.Lock()
			defer r.m.mu.Unlock()
			r.m.lists.m["vc"] = &listing{At: time.Now().Add(-x.age), Took: x.took, byRef: map[string]int{}}
			if x.set != nil {
				x.set(r, j)
			}
			r.m.oldTick()
			if got := len(r.asks) == 1; got != x.want {
				t.Fatalf("%s: asked: %v", x.name, got)
			}
			r.m.oldTick()
			if len(r.asks) > 1 {
				t.Fatal("asked twice")
			}
		})
	}
}

// A few platforms at a time, and the others after them.
func TestAFewPlatformsAtATime(t *testing.T) {
	r := newOldVMRig(t)
	for i := 0; i < 10; i++ {
		_, src := r.done(fmt.Sprintf("web%02d", i), "off", 2*time.Hour)
		r.m.mu.Lock()
		src.Conn = fmt.Sprintf("vc%d", i)
		r.m.Conns[src.Conn] = &Connection{Name: src.Conn, Kind: "old-test", password: "p"}
		r.m.mu.Unlock()
	}
	for round, want := range []int{4, 4, 2, 0} {
		r.m.mu.Lock()
		r.m.oldAt = time.Time{}
		r.m.oldTick()
		asks := r.asks
		r.asks = nil
		r.m.mu.Unlock()
		if len(asks) != want {
			t.Fatalf("round %d: %d were asked, want %d", round+1, len(asks), want)
		}
		for _, f := range asks {
			f()
		}
	}
}

// Hyper-V's hosts send their lists by themselves, and a VM of a cluster is where the
// one other host has it.
func TestOldVMOnAHyperVHost(t *testing.T) {
	type list map[string]string // VM id -> state; nil: the host is silent
	const id = movedVM
	r := newOldVMRig(t)
	m := r.m
	h1 := hostWith(t, m, "HV01", "192.0.2.5")
	h2 := hostWith(t, m, "HV02", "198.51.100.6")
	h3 := hostWith(t, m, "HV03", "198.51.100.7")
	j, src := r.done("web01", "off", 2*time.Hour)
	m.mu.Lock()
	src.Conn, src.VMRef, j.Origin = "HV01", id, &Origin{Connection: "HV01"}
	m.mu.Unlock()
	replica := false
	round := func(a, b, c list) {
		t.Helper()
		for _, x := range []struct {
			n *Node
			l list
		}{{h1, a}, {h2, b}, {h3, c}} {
			if x.l == nil {
				m.mu.Lock()
				x.n.LastSeen = time.Now().Add(-time.Hour)
				m.mu.Unlock()
				continue
			}
			var vms []collector.HostVM
			for k, s := range x.l {
				v := collector.HostVM{ID: strings.ToUpper(k), Name: "web01", State: s}
				if replica && x.n == h2 {
					v.ReplicaMode = "Replica"
				}
				vms = append(vms, v)
			}
			saysVMs(t, m, x.n, "", vms...)
		}
		m.mu.Lock()
		m.oldAt = time.Time{}
		for _, h := range m.oldHosts {
			h.seen = h.seen.Add(-time.Hour)
		}
		m.oldTick()
		m.mu.Unlock()
		if len(r.asks) != 0 {
			t.Fatal("a Hyper-V host was asked for a list that it sends by itself")
		}
	}
	none := list{}
	want := func(state string, gone bool, told string) {
		t.Helper()
		if r.state(j) != state || j.Origin.Gone != gone || r.told("web01") != told {
			t.Fatalf("%q, gone %v, told %q; want %q, %v, %q", r.state(j), j.Origin.Gone, r.told("web01"), state, gone, told)
		}
	}
	round(list{id: "Off"}, none, none)
	want("off", false, "")
	// Its replica on another host runs for a test of the failover: another machine.
	replica = true
	round(none, list{id: "Running"}, nil)
	want("off", false, "") // one host is silent: nobody can say that it is deleted
	round(list{id: "Off"}, list{id: "Running"}, none)
	want("off", false, "")
	replica = false
	// It moved, and runs there.
	round(none, list{id: "Off"}, none)
	want("off", false, "")
	round(none, list{id: "Running"}, none)
	want("on", false, oldBackKind)
	// Two have it: nobody knows which one it is.
	round(none, list{id: "Off"}, list{id: "Off"})
	want("on", false, oldBackKind)
	round(none, none, list{id: "Saved"})
	want("off", false, oldBackKind)
	// Deleted, and there again.
	round(none, none, none)
	want("off", true, oldBackKind)
	round(none, list{id: "Off"}, none)
	want("off", false, oldBackKind)
	// The same list a second time says nothing new.
	m.mu.Lock()
	for _, h := range m.oldHosts {
		h.seen = h.seen.Add(-time.Hour)
	}
	m.oldAt, j.Old = time.Time{}, &OldMachine{}
	at := time.Now().Add(-time.Hour)
	j.SrcUnsure, j.CutSrc = nil, ""
	j.Passes[0].Start = at
	m.oldTick()
	seen := j.Old.SeenOff
	m.mu.Unlock()
	if seen != nil {
		t.Fatal("a list that was taken already counted once more")
	}
}

// hcimig was left on the old machine: it says by reporting that the machine is on
// again, or that it never went off.
func TestAgentOnAnOldMachine(t *testing.T) {
	set := func(t *testing.T, cut string, started, seen time.Duration) (*oldVMRig, *Job, *Node) {
		r := newOldVMRig(t)
		j, src := r.done("web01", cut, 2*time.Hour)
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		src.VMRef, src.Conn, src.AgentFiles, src.Machine = "", "", linuxFiles(), &inventory.Machine{Platform: "linux", OS: "Ubuntu 24.04"}
		j.Origin = nil
		src.LastSeen, src.startedAt = time.Now().Add(-seen), time.Now().Add(-started)
		r.m.oldAt = time.Time{}
		r.m.oldTick()
		return r, j, src
	}
	again := func(r *oldVMRig, f func()) {
		r.m.mu.Lock()
		defer r.m.mu.Unlock()
		f()
		r.m.oldAt = time.Time{}
		r.m.oldTick()
	}

	// It went off as it had said.
	r, j, _ := set(t, "off", 50*time.Hour, 2*time.Hour)
	if r.state(j) != "off" || r.told("web01") != "" {
		t.Fatalf("silent since: %s, told %q", r.state(j), r.told("web01"))
	}
	// It is on again, and off again.
	r, j, src := set(t, "off", 10*time.Minute, 0)
	r.row(j, rowLook, "the source is on again: the hcimig on it reports since ")
	if r.state(j) != "on" || r.told("web01") != oldBackKind {
		t.Fatalf("on again: %s, told %q", r.state(j), r.told("web01"))
	}
	again(r, func() { src.LastSeen = time.Now().Add(-90 * time.Second) })
	if r.state(j) != "on" {
		t.Fatal("silent for a minute and a half counted as off")
	}
	again(r, func() {
		j.SrcUnsure.At, src.LastSeen = time.Now().Add(-time.Hour), time.Now().Add(-goneAfter-time.Minute)
	})
	r.row(j, rowChecked, "and had been on again after the cutover")
	if r.state(j) != "off" || r.logged(j, "the hcimig on it has not reported since") != 1 {
		t.Fatalf("silent again: %s\n%s", r.state(j), strings.Join(j.Log, "\n"))
	}
	// It never went off.
	r, j, _ = set(t, "off", 50*time.Hour, 0)
	r.row(j, rowLook, "the source did not shut down: the hcimig on it still reports at ")
	if r.state(j) != "on" || r.told("web01") != "check.look" || r.logged(j, "look at its screen") != 1 {
		t.Fatalf("it did not go off: %s, told %q\n%s", r.state(j), r.told("web01"), strings.Join(j.Log, "\n"))
	}
	// Its cards were disabled from inside, and it reports: they are not.
	r, j, _ = set(t, "net-off", 50*time.Hour, 0)
	r.row(j, rowLook, "the source is on the network again")
	if r.told("web01") != oldBackKind {
		t.Fatalf("on the network again: told %q", r.told("web01"))
	}
	// Left running: it may report.
	r, j, _ = set(t, "", 50*time.Hour, 0)
	if r.state(j) != "on" || r.told("web01") != "" || j.SrcUnsure != nil {
		t.Fatalf("left running: %s, told %q, %+v", r.state(j), r.told("web01"), j.SrcUnsure)
	}
}

// The list of machines says which old machines still run, and a filter finds them.
func TestMachinesByTheirOldMachine(t *testing.T) {
	r := newOldVMRig(t)
	left, _ := r.done("web01", "", 2*time.Hour)
	r.done("web02", "off", 2*time.Hour)
	r.done("web03", "net-off", 2*time.Hour)
	gone, _ := r.done("web04", "", 2*time.Hour)
	r.m.mu.Lock()
	gone.Origin.Gone = true
	r.m.mu.Unlock()
	rows := func() string {
		t.Helper()
		set := r.m.machines()
		var l []string
		for _, id := range []string{"web01", "web02", "web03", "web04"} {
			for _, row := range set.rows {
				if row.ID == id {
					l = append(l, fmt.Sprintf("%s:%s:%v", id, row.dim("old"), row.OldOff))
				}
			}
		}
		return strings.Join(l, " ")
	}
	if s := rows(); s != "web01:on:true web02:off:false web03:net-off:true web04::false" {
		t.Fatal(s)
	}
	r.m.mu.Lock()
	r.m.Conns["vc"].password = "" // no reader can be started
	r.m.mu.Unlock()
	r.m.mc.mu.Lock()
	r.m.mc.set = nil
	r.m.mc.mu.Unlock()
	if s := rows(); s != "web01:on:false web02:off:false web03:net-off:false web04::false" {
		t.Fatal(s)
	}
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if o := r.m.oldNow(left); o.State != "on" || o.CanShut || !strings.Contains(o.CannotShut, "hcimig has no sign-in that vc takes") {
		t.Fatalf("%+v", o)
	}
	if r.m.oldNow(gone) != nil {
		t.Fatal("there is no old machine any more")
	}
	left.logStep(trace.Info, "job.option", trace.PhOK, "x", nil)
}
