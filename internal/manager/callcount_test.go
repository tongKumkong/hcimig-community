package manager

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// madeThroughSCP is a manager with one machine whose new VM was made on Pool-A through SCP
// alone, and runs the boot image.
func madeThroughSCP(t *testing.T, target *Target) (*Manager, *scptest.Fake, *Job) {
	t.Helper()
	f := scptest.New(t)
	f.AddSwitch("dvs-prod", "prod-net", scptest.AdminID, scptest.PoolA)
	m := scpManager(t, t.TempDir(), f)
	// The VM itself is looked at beside a task that stands still for some of these: on a busy
	// test machine that would be another look, which no SCP that answers is asked for.
	tune := m.scpTune
	m.scpTune = func(c *scp.Config) { tune(c); c.PollEvery = 100 * time.Millisecond }
	m.mu.Lock()
	m.Conns["scp"] = &Connection{Name: "scp", Kind: "scp", URL: f.URL(), User: scptest.AccessKey, password: scptest.SecretKey, Thumbprint: f.Fingerprint(), Auth: "keys"}
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	if code, out := scpRouteCall(t, m, "POST", scptest.PoolA, `{"network":"copy-net"}`); code != 200 {
		t.Fatalf("the destination: %d %v", code, out)
	}
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: target})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	drv, err := m.driverFor(j)
	m.mu.Unlock()
	image := []byte("boot image")
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-test.iso", Size: int64(len(image)), Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(image)), nil }}, nil
	})
	if err == nil {
		j.VM, err = drv.Create(j.Spec)
	}
	if err == nil {
		err = drv.BootImage(j.VM, j.Spec)
	}
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Nodes["r1"] = &Node{ID: "r1", Kind: "receiver", Name: "r1", JobID: j.ID, LastSeen: time.Now(), wake: make(chan struct{}, 1), Machine: &inventory.Machine{Hostname: "r1"}}
	j.Receiver = "r1"
	m.mu.Unlock()
	return m, f, j
}

// Two SCPs are connected. A target that names an SCP destination says with it which of them is
// meant; one that names neither is asked.
func TestAnSCPDestinationSaysWhichSCPIsMeant(t *testing.T) {
	m, _, j := madeThroughSCP(t, &Target{Pool: "Pool-A"})
	m.mu.Lock()
	two := *m.Conns["scp"]
	two.Name = "scp-two"
	m.Conns["scp-two"] = &two
	scpNode(m, "s2", "00:50:56:00:00:02")
	scpNode(m, "s3", "00:50:56:00:00:03")
	named, none := &Target{Destination: j.Destination, Pool: "Pool-A", Tenant: "tenant-one", Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)"}}}, &Target{Pool: "Pool-A"}
	if d := m.Dests[j.Destination]; d == nil || d.Driver != "scp" {
		t.Fatalf("the case: destination %q is %+v", j.Destination, d)
	}
	m.mu.Unlock()
	if n, err := m.CreateJob(&Job{SourceNode: "s2", Destination: j.Destination, Target: named}); err != nil || n.Target == nil || n.Target.SCP != "scp" {
		t.Errorf("with the destination: %v, %+v", err, n)
	}
	if _, err := m.CreateJob(&Job{SourceNode: "s3", Target: none}); err == nil || !strings.Contains(err.Error(), "there are 2 SCP connections (scp, scp-two): say which one") {
		t.Errorf("without one: %v", err)
	}
}

// asks is what was asked and ordered at the stand-in for SCP: the orders and the looks at the
// VM's own record as they came, and the lists, sorted. The looks at a task are left out.
func asks(calls []string) (steps, lists string) {
	var one, many []string
	for _, c := range calls {
		method, path, _ := strings.Cut(strings.SplitN(c, "?", 2)[0], " ")
		parts := strings.Split(path, "/") // "", "janus", version, "servers", id, what
		last := parts[len(parts)-1]
		switch {
		case strings.Contains(path, "/tasks/"):
		case method == "GET" && len(parts) == 5 && parts[3] == "servers" && last != "groups":
			one = append(one, "record")
		case method == "GET":
			many = append(many, last)
		case method == "PUT" && len(parts) == 5:
			one = append(one, "edit")
		default:
			one = append(one, last)
		}
	}
	sort.Strings(many)
	return strings.Join(one, " "), strings.Join(many, " ")
}

// From the end of the final copy on, a cutover waits for SCP alone, often with its source off:
// an order takes SCP 12 to 14 s, a VM's record 1 to 13 s and a list 1 to 2 s (6.12, the lab,
// 2026-12-26). Each of them here has a reason; the test counts them so that no other comes.
func TestWhatACutoverThroughSCPAsks(t *testing.T) {
	for _, c := range []struct {
		what         string
		target       *Target
		steps, lists string
		alone        bool // SCP does not take the group and the network with the switch
	}{
		{"it stays where it was made", &Target{Pool: "Pool-A"}, "stop record edit record start record", "", false},
		{"another group and network of SCP's own project", &Target{Pool: "Pool-A", Group: "migrated", Cards: []CardTarget{{Network: "prod-net (classic)"}}},
			"stop record edit record start record", "", false},
		{"the same, and SCP does not take them with the switch", &Target{Pool: "Pool-A", Group: "migrated", Cards: []CardTarget{{Network: "prod-net (classic)"}}},
			"stop record edit edit record edit start record", "", true},
		{"a tenant", &Target{Pool: "Pool-A", Tenant: "tenant-one", Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)"}}},
			"stop record edit record allocation record edit start record", "", false},
	} {
		m, f, j := madeThroughSCP(t, c.target)
		f.PlaceAlone = c.alone
		before := len(f.Calls(""))
		m.mu.Lock()
		j.State, j.StartDest = "cutover", true
		j.Passes = []Pass{{Final: true, Start: time.Now()}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
		m.mu.Unlock()
		steps, lists := asks(f.Calls("")[before:])
		if j.State != "done" || j.SCP.State != "done" || !j.SCP.Started {
			t.Errorf("%s: %s %q %+v\n%s", c.what, j.State, j.Detail, j.SCP, jobLog(m, j))
		}
		on := map[bool]string{true: "classic:dvs-prod grp-admin-mig", false: ""}[c.target.Group != ""]
		if s := f.Server(j.VM.Name); on != "" && s.CardNetwork+" "+s.Group != on {
			t.Errorf("%s: the new VM is on %s in %s", c.what, s.CardNetwork, s.Group)
		}
		if steps != c.steps || lists != c.lists {
			t.Errorf("%s: SCP was asked and ordered\n%s\nand the lists %q; want\n%s\nand %q", c.what, steps, lists, c.steps, c.lists)
		}
	}
}

// waveToTenant: machines whose new VMs were made on an HCI and go to a tenant of SCP, into a
// group that does not exist yet.
func waveToTenant(t *testing.T, ids ...string) (m *Manager, f *scptest.Fake, vms map[string]*Job) {
	t.Helper()
	m, f = scpSetup(t, t.TempDir())
	vms = map[string]*Job{}
	for _, id := range ids {
		m.mu.Lock()
		scpNode(m, id, "00:50:56:00:00:0"+id[1:])
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: id, Target: &Target{Pool: "Pool-A", Tenant: "tenant-one", Group: "finance", CreateGroup: true,
			Cards: []CardTarget{{Network: "one-vpc / one-subnet (192.168.77.0/24)"}}}})
		if err != nil {
			t.Fatal(err)
		}
		name, mac := "vm-"+j.ID, "fe:fc:fe:aa:00:0"+id[1:]
		f.AddServer(name, scptest.PoolA, mac, 2, 2048, 10240)
		m.mu.Lock()
		j.VM = &dest.VM{ID: id, Name: name, MACs: []string{mac}}
		m.mu.Unlock()
		vms[id] = j
	}
	return m, f, vms
}

// lastCopyEnds: the final copy of j has ended, and what follows it is done when this returns.
func lastCopyEnds(m *Manager, j *Job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	j.State, j.StartDest = "cutover", true
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
}

// New VMs that were made on an HCI and go to a tenant of SCP: found in SCP while their sources
// serve, with one list for all of them, so that the hand-over does not read the whole pool
// again for each. The group that the first one makes and the networks are not listed anew.
func TestWhatTheHandOverOfAWaveAsks(t *testing.T) {
	m, f, vms := waveToTenant(t, "s1", "s2", "s3")
	f.HideFor("vm-"+vms["s3"].ID, 1) // SCP does not have this one yet
	found := func() (n int) {
		m.mu.Lock()
		defer m.mu.Unlock()
		for _, j := range vms {
			if j.SCP.ServerID != "" {
				n++
			}
		}
		return n
	}
	look := func(at time.Time, want int) string {
		t.Helper()
		before := len(f.Calls(""))
		m.mu.Lock()
		m.scpFindAhead(at)
		m.mu.Unlock()
		for end := time.Now().Add(5 * time.Second); found() < want && time.Now().Before(end); time.Sleep(time.Millisecond) {
		}
		if n := found(); n != want {
			t.Fatalf("%d of the new VMs were found, want %d", n, want)
		}
		_, lists := asks(f.Calls("")[before:])
		return lists
	}
	now := time.Now()
	if got := look(now, 2); got != "servers" {
		t.Errorf("two of three were found with the lists %q, want one of the VMs", got)
	}
	if got := look(now, 2); got != "" {
		t.Errorf("listed again at once: %q", got)
	}
	if got := look(now.Add(2*time.Hour), 3); got != "servers" {
		t.Errorf("the third was found with the lists %q", got)
	}
	if got := look(now.Add(4*time.Hour), 3); got != "" {
		t.Errorf("all are found, and it was listed again: %q", got)
	}
	for i, id := range []string{"s1", "s2", "s3"} {
		j, before := vms[id], len(f.Calls(""))
		lastCopyEnds(m, j)
		if j.State != "done" || j.SCP.State != "done" || !j.SCP.Allocated || !j.SCP.Started || f.Server(j.VM.Name).CardNetwork != "vpc:sub-1" {
			t.Errorf("%s: %s %q %+v\n%s", id, j.State, j.Detail, j.SCP, jobLog(m, j))
		}
		wantSteps, wantLists := "record allocation record edit record", ""
		if i == 0 {
			wantSteps, wantLists = "record allocation record groups edit record", "server-groups"
		}
		if steps, lists := asks(f.Calls("")[before:]); steps != wantSteps || lists != wantLists {
			t.Errorf("%s: SCP was asked and ordered\n%s\nand the lists %q; want\n%s\nand %q", id, steps, lists, wantSteps, wantLists)
		}
	}
	if a, b := f.Server(vms["s1"].VM.Name).Group, f.Server(vms["s3"].VM.Name).Group; a != b || a == "grp-one-default" {
		t.Errorf("the group that was made: %q and %q", a, b)
	}
}

// The group of a wave was there when the groups were read, minutes ago, and somebody has deleted
// it since. SCP refuses it. With the source off nobody has to try that again: the hand-over
// reads the groups anew and makes it, as it did when it read them each time. Once: what SCP
// refuses then is refused.
func TestAGroupThatWasDeletedMeanwhileIsMadeAgain(t *testing.T) {
	m, f, vms := waveToTenant(t, "s1", "s2", "s3")
	lastCopyEnds(m, vms["s1"])
	made := f.Server(vms["s1"].VM.Name).Group
	f.RemoveGroup(made)
	j := vms["s2"]
	lastCopyEnds(m, j)
	if g := f.Server(j.VM.Name).Group; j.State != "done" || j.SCP.State != "done" || !j.SCP.Started || g == made || g == "grp-one-default" {
		t.Errorf("%s in group %s: %+v\n%s", j.State, g, j.SCP, jobLog(m, j))
	}
	j, before := vms["s3"], len(f.Calls(""))
	f.RefuseGroups = true
	m.scpc.change(j.SCP.Connection, j.Target.Tenant, j.Target.Pool, func(pl *scpPlace) { pl.At = time.Now() }) // read again for its check
	lastCopyEnds(m, j)
	if steps, _ := asks(f.Calls("")[before:]); j.SCP.State != "failed" || strings.Count(steps, "edit") != 2 {
		t.Errorf("a place that SCP refuses: %+v after %s", j.SCP, steps)
	}
}

// No group that is gone holds up a machine whose source is off: not by the id that an older version
// kept with a machine that had failed on it (seen on SCP 6.12, 2026-12-27: "The group does not exist",
// at every try), and not where a person had chosen it. That one is not made again.
func TestAGroupThatIsGoneHoldsUpNoMachine(t *testing.T) {
	m, f, vms := waveToTenant(t, "s1", "s2", "s3")
	lastCopyEnds(m, vms["s1"])
	gone := f.Server(vms["s1"].VM.Name).Group
	f.RemoveGroup(gone)
	j := vms["s2"]
	j.Target.Group = gone
	lastCopyEnds(m, j)
	if g := f.Server(j.VM.Name).Group; j.SCP.State != "done" || !j.SCP.Started || g == gone || g == "grp-one-default" {
		t.Errorf("by the id of a group that is gone: %s, %+v\n%s", g, j.SCP, jobLog(m, j))
	}
	j = vms["s3"]
	j.Target.Group, j.Target.GroupName, j.Target.CreateGroup = gone, "web servers", false
	lastCopyEnds(m, j)
	if g := f.Server(j.VM.Name).Group; j.SCP.State != "done" || !j.SCP.Started || g != "grp-one-default" || !strings.Contains(jobLog(m, j), "SCP has no group web servers any more") {
		t.Errorf("a chosen group that is gone: %s, %+v\n%s", g, j.SCP, jobLog(m, j))
	}
}

// SCP takes minutes to list a VM that was just made on an HCI. Until then it may list another
// one of that name with an address of the source: the VM of a trial, or the source itself. That
// one is not taken for the new VM, which gets the address of the source at its switch only.
func TestAVMOfTheSameNameIsNotTakenForTheNewOne(t *testing.T) {
	const source = "00:50:56:00:00:01"
	for what, own := range map[string][]string{"with its own address": {"fe:fc:fe:aa:00:01"}, "without a network card": nil} {
		m, f := scpSetup(t, t.TempDir())
		m.mu.Lock()
		scpNode(m, "s1", source)
		m.mu.Unlock()
		j, err := m.CreateJob(&Job{SourceNode: "s1", KeepMAC: true, Target: &Target{Pool: "Pool-A"}})
		if err != nil {
			t.Fatal(err)
		}
		name := "vm-" + j.ID
		other := f.AddServer(name, scptest.PoolA, source, 2, 2048, 10240)
		m.mu.Lock()
		j.VM = &dest.VM{ID: "301", Name: name, MACs: own}
		m.mu.Unlock()
		look := func(at time.Time) (found string) {
			m.mu.Lock()
			m.scpFindAhead(at)
			m.mu.Unlock()
			waitFor(t, "the look in SCP", func() bool {
				m.scpc.mu.Lock()
				defer m.scpc.mu.Unlock()
				return m.scpc.entry("scp").next[scptest.PoolA].Before(at.Add(time.Hour))
			})
			m.mu.Lock()
			defer m.mu.Unlock()
			return j.SCP.ServerID
		}
		now := time.Now()
		if got := look(now); got != "" {
			t.Errorf("%s: SCP does not list the new VM yet, and %s was taken for it (the other one is %s)", what, got, other)
		}
		if own == nil {
			continue
		}
		is := f.AddServer(name, scptest.PoolA, own[0], 2, 2048, 10240)
		if got := look(now.Add(2 * time.Hour)); got != is {
			t.Errorf("%s: the new VM is %s, and %q was found (the other one is %s)", what, is, got, other)
		}
	}
}

// SCP's list of VMs can be minutes old while a VM's own record is right (6.12, the lab,
// 2026-12-25). A new VM made on an HCI got the address of its source there a moment ago, and the
// list still shows its first one: the hand-over does not send that back with the network.
func TestTheHandOverGoesByTheVMsOwnRecord(t *testing.T) {
	const source, own = "00:50:56:00:00:01", "fe:fc:fe:aa:00:01"
	m, f := scpSetup(t, t.TempDir())
	f.AddSwitch("dvs-lan", "lan", scptest.AdminID, scptest.PoolA)
	m.mu.Lock()
	scpNode(m, "s1", source)
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", KeepMAC: true, Target: &Target{Pool: "Pool-A", Cards: []CardTarget{{Network: "lan"}}}})
	if err != nil {
		t.Fatal(err)
	}
	name := "vm-" + j.ID
	id := f.AddServer(name, scptest.PoolA, source, 2, 2048, 10240)
	is := f.Record(id)["networks"]
	was := map[string]interface{}{}
	for k, v := range is.([]interface{})[0].(map[string]interface{}) {
		was[k] = v
	}
	was["mac_address"] = own
	f.Under = func(m, p string) {
		if m == "GET" && strings.HasSuffix(p, "/servers") {
			f.SetField(id, "networks", []interface{}{was})
		} else {
			f.SetField(id, "networks", is)
		}
	}
	m.mu.Lock()
	j.VM = &dest.VM{ID: "301", Name: name, MACs: []string{own}}
	j.State = "cutover"
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
	m.mu.Unlock()
	f.Under("", "")
	card := f.Record(id)["networks"].([]interface{})[0].(map[string]interface{})
	if j.State != "done" || j.SCP.State != "done" || card["device_id"] != "dvs-lan" || card["mac_address"] != source {
		t.Errorf("%s %q %+v; the card is %v\n%s", j.State, j.Detail, j.SCP, card, jobLog(m, j))
	}
}

// cutoverOnHCI is a manager with one machine whose new VM runs the boot image on a stand-in
// for an HCI, and every call that HCI has had.
func cutoverOnHCI(t *testing.T) (m *Manager, f *hciVMs, j *Job, calls func() []string) {
	t.Helper()
	m, srv, base := hciManager(t)
	f = newHCIVMs(t, base)
	f.addVM("201", "hcimig-mig-s1", "FE:FC:FE:20:01:01", "running", true)
	f.mu.Lock()
	f.vms["201"]["ostype"], f.vms["201"]["use_vblk"], f.vms["201"]["boot"] = "l2664", "yes", "dc"
	f.mu.Unlock()
	calls = whatIsAsked(base.srv)
	if code, out := api(t, m, srv, "POST", "/api/destinations", map[string]interface{}{"name": "to-hci", "driver": "hci",
		"params": map[string]string{"connection": "hci1", "storage": "DS1", "network": "DefaultEdge"}}); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the check of the destination", func() bool {
		_, img := destState(m, "to-hci")
		m.mu.Lock()
		defer m.mu.Unlock()
		return !m.Dests["to-hci"].checking && img != nil && img.State != "preparing"
	})
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "to-hci"})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.VM = &dest.VM{ID: "201", Name: "hcimig-mig-s1", MACs: []string{"FE:FC:FE:20:01:01"}}
	m.Nodes["r1"] = &Node{ID: "r1", Kind: "receiver", Name: "r1", JobID: j.ID, LastSeen: time.Now(), wake: make(chan struct{}, 1), Machine: &inventory.Machine{Hostname: "r1"}}
	j.Receiver = "r1"
	m.mu.Unlock()
	return m, f, j, calls
}

// whatIsAsked gives the calls that a stand-in for a platform has had since the last time, each
// by the last word of its path.
func whatIsAsked(srv *httptest.Server) func() []string {
	var mu sync.Mutex
	var all []string
	next := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		all = append(all, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		mu.Unlock()
		next.ServeHTTP(w, r)
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := all
		all = nil
		return out
	}
}

// The same on HCI, which takes 2 s for a look and 6 to 8 s for a change (6.12, the lab,
// 2026-12-26): three orders, and what became of each.
func TestWhatACutoverOnHCIAsks(t *testing.T) {
	m, f, j, calls := cutoverOnHCI(t)
	calls()
	m.mu.Lock()
	j.State, j.StartDest = "cutover", true
	j.Passes = []Pass{{Final: true, Start: time.Now()}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
	m.mu.Unlock()
	if s := strings.Join(calls(), " "); s != "stop vm_status config edit process config start vm_status" {
		t.Errorf("HCI was asked and ordered: %s", s)
	}
	if cfg, power := f.vm("201"); j.State != "done" || power != "running" || cfg["boot"] != "cd" {
		t.Errorf("%s %q, the new VM is %s and starts from %q\n%s", j.State, j.Detail, power, cfg["boot"], jobLog(m, j))
	}
}

// A machine that is read from an HCI is off from the start, and what its HCI is asked for is
// part of that time. A sign-in is four calls: the one that the connection was added with
// serves for all.
func TestWhatASourceOnHCIAsks(t *testing.T) {
	m, srv, f := hciSourceSetup(t)
	calls := whatIsAsked(f.srv)
	asked := func(what, want string) {
		t.Helper()
		if got := strings.Join(calls(), " "); got != want {
			t.Errorf("%s: HCI was asked and ordered\n%s\nwant\n%s", what, got, want)
		}
	}
	if code, out := api(t, m, srv, "GET", "/api/connections/hci1/vms", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	asked("the list", "vms")
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=101&name=web01", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the start", func() bool { return !hsBusy(m, "101") })
	// The datastores and the images are known from the check of the connection.
	asked("adding it", "config vm_status upload_init upload process upload_finish config edit process config start vm_status")
	m.mu.Lock()
	s := m.hciSourceByMAC([]string{macWeb})
	m.mu.Unlock()
	if s.State != hsStarting {
		t.Fatalf("%+v", s)
	}
	m.hsRestore(s, nil, "the test")
	asked("putting it back", "config vm_status stop vm_status config edit process config")
	if cfg, power := f.vm("101"); s.State != hsRestored || power != "stopped" || cfg["boot"] != "cd" || len(s.Notes) != 0 {
		t.Errorf("%+v", s)
	}
	f.addVM("105", "web02", "FE:FC:FE:00:01:05", "stopped", true)
	if code, out := api(t, m, srv, "POST", "/api/connections/hci1/attach?vm=105&name=web02", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	waitFor(t, "the start of the next", func() bool { return !hsBusy(m, "105") })
	asked("adding the next one", "config vm_status config edit process config start vm_status")
}
