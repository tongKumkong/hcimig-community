package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// dns makes lookups answer from a list for a test.
func dns(t *testing.T, names map[string][]string) {
	was, wait := lookupHost, leadsWait
	lookupHost = func(_ context.Context, h string) ([]string, error) {
		if a := names[h]; a != nil {
			return a, nil
		}
		return nil, errors.New("no such host")
	}
	leadsWait = 2 * time.Second
	t.Cleanup(func() { lookupHost, leadsWait = was, wait })
}

// A person gives this manager a name, without anything about other sites: commands, images
// and scripts carry it from then on, with the IP beside it where a network has no DNS, and
// the machines that are there already hear of it.
func TestTheManagersName(t *testing.T) {
	w := addrWorld(t)
	m := w.m
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(w.admin, "https://"))
	m.cfg.Advertise = "auto"
	m.cfg.HTTPPort, _ = strconv.Atoi(port)
	ip := m.liveIP()
	if ip == "" {
		t.Skip("this machine has no network card with an address")
	}
	if err := m.SetWAN(WANSettings{}); err != nil {
		t.Fatal(err)
	}
	dns(t, map[string][]string{"hcimig.example.com": {"::1", "127.0.0.1"}, // the first does not answer
		"old.example.com": {"127.0.0.2"}})
	n := w.node(t, "app01", "")
	byIP := Addresses{Own: "https://" + ip + ":" + port}
	pollAt(t, m.Handler(), n, "mgr", "192.0.2.20:5000", &byIP)

	post := func(name string, anyway bool) (int, map[string]interface{}) {
		return w.adminDo(t, "POST", "/api/manager/address", map[string]interface{}{"name": name, "anyway": anyway})
	}
	if _, v := w.adminDo(t, "GET", "/api/manager/address", nil); v["name"] != "" || v["ip"] != ip || v["called"] != ip+":"+port || v["know"] != 1.0 || v["of"] != 1.0 || v["moved"] != nil {
		t.Fatalf("at first: %v", v)
	}
	// A name that does not lead here is not taken, and it is said why.
	for _, c := range []struct{ name, check, says string }{
		{"hcimig.corp.example", "lookup", "does not know hcimig.corp.example"},
		{"old.example.com", "elsewhere", "old.example.com leads to 127.0.0.2, and this manager does not answer there"},
	} {
		if code, v := post(c.name, false); code != 409 || v["check"] != c.check || !strings.Contains(fmt.Sprint(v["error"]), c.says) || !strings.Contains(fmt.Sprint(v["error"]), ip) || m.named() != "" {
			t.Errorf("%s: %d %v", c.name, code, v)
		}
	}
	for _, bad := range []string{"192.0.2.9", "a b", "hcimig.example.com:443", "-x.example.com", "10.0.0", "x$(id)"} {
		if code, v := post(bad, true); code != 400 || m.named() != "" {
			t.Errorf("%q was taken: %d %v", bad, code, v)
		}
	}
	// The node polls on meanwhile and hears of it at once.
	PollWait = 5 * time.Second
	heard := make(chan *Addresses, 1)
	go func() {
		a := pollAt(t, m.Handler(), n, "mgr", "192.0.2.20:5000", &byIP)
		heard <- a
		if a != nil {
			pollAt(t, m.Handler(), n, "mgr", "192.0.2.20:5000", a) // and says so with its next poll
		}
	}()
	time.Sleep(50 * time.Millisecond)
	code, v := post("https://HCIMIG.example.com:"+port+"/", false)
	want := Addresses{Own: "https://hcimig.example.com:" + port, IP: byIP.Own}
	if a := <-heard; code != 200 || v["name"] != "hcimig.example.com" || v["called"] != "hcimig.example.com:"+port || v["know"] != 1.0 || a == nil || *a != want {
		t.Fatalf("%d %v; the node was told %+v", code, v, a)
	}
	PollWait = 20 * time.Millisecond

	m.mu.Lock()
	cmd, js := m.enrollCommands(false, "code")["linux"], func() map[string]string {
		b, _ := m.slotJSON(map[string]string{"enroll": "k"})
		c := map[string]string{}
		json.Unmarshal([]byte(strings.TrimSpace(string(b))), &c)
		return c
	}()
	o := map[string]string{}
	m.toolsReportOptions(&Job{ID: "j1"}, o)
	m.mu.Unlock()
	pin := "#sha256=" + m.fp
	if !strings.Contains(cmd, "https://hcimig.example.com:"+port) || strings.Contains(cmd, ip+":") {
		t.Errorf("the install command: %s", cmd)
	}
	if js["manager"] != want.Own+pin || js["manager_ip"] != want.IP+pin {
		t.Errorf("an image holds %v", js)
	}
	if o["tools_report_url"] != want.Own+" "+want.IP {
		t.Errorf("the first start reports to %q", o["tools_report_url"])
	}
	// The readers on this machine itself need no DNS server.
	args, _, err := vsphereKind{}.agentArgs(m, &Connection{Name: "vc", URL: "https://192.0.2.30"}, "vm-1", "app01")
	if err != nil || !strings.Contains(strings.Join(args, " "), "--manager "+want.IP+pin) {
		t.Errorf("a reader of this manager: %v %v", args, err)
	}

	// After a restart of the manager it is still there; back to the IP takes it away.
	m2 := &Manager{cfg: m.cfg}
	b, _ := json.Marshal(m.Options)
	json.Unmarshal(b, &m2.Options)
	if m2.setOwn(); m2.named() != "hcimig.example.com" {
		t.Errorf("after a restart: %q", m2.named())
	}
	if code, v := post("", false); code != 200 || v["name"] != "" || v["called"] != ip+":"+port || m.Options.Own != nil || m.ipURL() != "" {
		t.Fatalf("by its IP again: %d %v", code, v)
	}
	if a := pollAt(t, m.Handler(), n, "mgr", "192.0.2.20:5000", &want); a == nil || *a != byIP {
		t.Fatalf("the node was told %+v", a)
	}
	// Its own IP chooses the card that has it, and is followed when it changes.
	if code, v := post(ip, false); code != 200 || v["name"] != "" || v["called"] != ip+":"+port || m.Options.Own == nil || m.Options.Own.Card == "" {
		t.Fatalf("a card: %d %v", code, v)
	}
	live := []addrView{{NIC: "a", MAC: "02:00:00:00:00:01", Addr: "192.0.2.1/24"}, {NIC: "b", MAC: strings.ToUpper(m.Options.Own.Card), Addr: "192.0.2.77/24"}}
	if got := m.pickIP(live); got != "192.0.2.77" {
		t.Errorf("of two cards: %s", got)
	}
	if got := m.pickIP(live[:1]); got != "192.0.2.1" {
		t.Errorf("without that card: %s", got)
	}
	// A name that only leads here from elsewhere: a person's word is enough.
	if code, v := post("hcimig.corp.example", true); code != 200 || v["name"] != "hcimig.corp.example" {
		t.Errorf("anyway: %d %v", code, v)
	}
	// --advertise is as before, until a person sets a name.
	m.mu.Lock()
	m.Options.Own, m.cfg.Advertise = nil, "given.example.com"
	m.setOwn()
	fixed := m.addressView()["fixed"]
	m.mu.Unlock()
	if m.advertise() != "given.example.com" || fixed != "given.example.com" {
		t.Errorf("--advertise: %s, %v", m.advertise(), fixed)
	}
}

// What it noted of its IP, and its name, are there after a restart: a machine that is
// silent since the change is still listed then, with what brings it back.
func TestTheAddressIsRememberedOverARestart(t *testing.T) {
	m, _ := testManager(t)
	ip := m.liveIP()
	if ip == "" {
		t.Skip("this machine has no address")
	}
	m.mu.Lock()
	n := &Node{ID: "n1", Name: "app01", Kind: "source", LastSeen: time.Now().Add(-time.Hour), Addrs: &Addresses{Own: "https://192.0.2.4:8443"}}
	m.Nodes[n.ID] = n
	m.OwnIP, m.Options.Own = "192.0.2.4", &ownSet{Name: "hcimig.example.com"}
	m.ownTick()
	c := m.OwnMoved
	m.mu.Unlock()
	if c == nil || c.Was != "192.0.2.4" {
		t.Fatalf("not noted: %+v", c)
	}
	m.Flush()
	m2, err := New(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if m2.OwnIP != ip || m2.OwnMoved == nil || m2.OwnMoved.Was != "192.0.2.4" || !m2.OwnMoved.At.Equal(c.At) || !m2.OwnMoved.Last.Equal(c.Last) {
		t.Errorf("after the restart: %q %+v, before %+v", m2.OwnIP, m2.OwnMoved, c)
	}
	if v := m2.ownMovedView(); v == nil || len(v["not"].([]NotTold)) != 1 || m2.awayCause(m2.Nodes["n1"]) != "manager-moved:192.0.2.4" {
		t.Errorf("the machine that lost it is not listed any more: %v, %q", v, m2.awayCause(m2.Nodes["n1"]))
	}
	if m2.named() != "hcimig.example.com" {
		t.Errorf("its name is %q", m2.named())
	}
	m2.ownTick() // nothing new
	if !m2.OwnMoved.At.Equal(c.At) {
		t.Error("the same change was noted once more")
	}
}

// The address is another one after a start of the manager (DHCP, a restart): the most common
// way. What it had saved of its machines is some minutes old then, and one that finds it at
// the new address may call before it has looked at its own. On the lab the other two were
// taken for silent since longer, and nobody heard of them (2026-12-26).
func TestAnotherAddressAfterAStartCutsOffTheMachinesOfBefore(t *testing.T) {
	m, _ := testManager(t)
	ip := m.liveIP()
	if ip == "" {
		t.Skip("this machine has no address")
	}
	saved := time.Now().Add(-25 * time.Minute)
	m.mu.Lock()
	m.OwnIP = "192.0.2.4"
	for name, ago := range map[string]time.Duration{"app01": 0, "db01": 20 * time.Second, "vm-new": 10 * time.Second, "old": 40 * time.Minute} {
		m.Nodes[name] = &Node{ID: name, Name: name, Kind: "agent", LastSeen: saved.Add(-ago)}
	}
	m.save()
	m.mu.Unlock()
	m.Flush()
	m2, err := New(m.cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m2.Close)
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if m2.OwnMoved != nil {
		t.Skip("it has looked already") // the ticker was faster than this test
	}
	called := m2.upSince.Add(time.Second)
	m2.Nodes["vm-new"].LastSeen = called
	m2.ownTick()
	if m2.OwnMoved == nil || m2.OwnMoved.Was != "192.0.2.4" || m2.movedAfter(called, false) {
		t.Fatalf("not noted, or as if it had changed after the start: %+v", m2.OwnMoved)
	}
	v := m2.ownMovedView()
	if v == nil || len(v["not"].([]NotTold)) != 2 || v["know"] != 1 {
		t.Fatalf("listed: %+v", v)
	}
	for name, lost := range map[string]bool{"app01": true, "db01": true, "vm-new": false, "old": false} {
		if m2.ownLost(m2.Nodes[name]) != lost {
			t.Errorf("%s: lost %v, want %v", name, !lost, lost)
		}
	}
	// A second change, while it runs, counts from that moment.
	m2.OwnIP, m2.Nodes["vm-new"].LastSeen = "192.0.2.5", time.Now()
	m2.ownTick()
	if m2.OwnMoved.Was != "192.0.2.5" || !m2.OwnMoved.At.After(called) && !m2.OwnMoved.At.After(m2.upSince) || !m2.ownLost(m2.Nodes["vm-new"]) {
		t.Errorf("changed while it runs: %+v", m2.OwnMoved)
	}
}

// A machine that only reports changes nothing that is saved. Its last sign on the disk is
// what this manager knows after a power cut, so it may not get hours old there.
func TestTheLastSignOfAMachineStaysRecentOnTheDisk(t *testing.T) {
	m, _ := testManager(t)
	now := time.Now()
	m.mu.Lock()
	m.Nodes["app01"] = &Node{ID: "app01", Name: "app01", Kind: "agent", LastSeen: now.Add(-3 * time.Hour)}
	m.save()
	m.mu.Unlock()
	m.Flush()
	for k, mark := range m.sf.nodes { // nothing is being written now
		mark.written = now.Add(-time.Hour)
		m.sf.nodes[k] = mark
	}
	// tick: the state was written so long ago, and the machine reported that long ago.
	tick := func(written, seen time.Duration) uint64 {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.sv.mu.Lock()
		m.sv.last = now.Add(-written)
		m.sv.mu.Unlock()
		m.Nodes["app01"].LastSeen = now.Add(-seen)
		before := m.gen
		m.seenTick()
		return m.gen - before
	}
	if tick(seenKept/2, 0) != 0 {
		t.Error("written again though what is on the disk is recent")
	}
	if tick(2*seenKept, 3*seenKept) != 0 {
		t.Error("written again though nobody has reported since")
	}
	if tick(2*seenKept, 0) != 1 {
		t.Fatal("not written though the machine has reported since")
	}
	m.Flush()
	if st := stateOnDisk(t, m); st.Nodes["app01"] == nil || now.Sub(st.Nodes["app01"].LastSeen) > time.Minute {
		t.Errorf("on the disk: %+v", st.Nodes["app01"])
	}
}

// A machine's question waits here when the address it called goes: its end is no word of
// the machine. On the lab it was counted as one, half a minute after the change, and then
// nobody was missed.
func TestAQuestionAtAnAddressThatIsGoneIsNoWord(t *testing.T) {
	defer func(d time.Duration) { PollWait = d }(PollWait)
	PollWait = 600 * time.Millisecond
	m, _ := testManager(t)
	if m.liveIP() == "" {
		t.Skip("this machine has no address")
	}
	h, far := m.Handler(), throughPublic(m)
	here := &Node{ID: "n1", Secret: "s1", Name: "app01", Kind: "agent", wake: make(chan struct{}, 1)}
	away := &Node{ID: "n2", Secret: "s2", Name: "branch01", Kind: "agent", WAN: true, wake: make(chan struct{}, 1)}
	m.locked(func() { m.Nodes["n1"], m.Nodes["n2"] = here, away; m.ownTick(); m.OwnIP = "192.0.2.4" })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); pollAt(t, h, here, "mgr", "192.0.2.20:5000", nil) }()
	go func() { defer wg.Done(); pollAt(t, far, away, "mgr", "198.51.100.20:5000", nil) }()
	time.Sleep(200 * time.Millisecond)
	m.locked(m.ownTick)
	wg.Wait()
	m.locked(func() {
		c := m.OwnMoved
		if c == nil || !m.ownLost(here) {
			t.Errorf("not missed: %+v, last seen %v", c, here.LastSeen)
		} else if v := m.ownMovedView(); v == nil || len(v["not"].([]NotTold)) != 1 {
			t.Errorf("not listed: %v", v)
		}
		if !away.LastSeen.After(c.At) {
			t.Error("the end of a question at the public address, which is still there, no longer counts")
		}
		m.WAN.Moved = &AddrChange{Was: "198.51.100.1:443", At: time.Now().Add(100 * time.Millisecond)}
	})
	pollAt(t, far, away, "mgr", "198.51.100.20:5000", nil)
	m.locked(func() {
		if !away.LastSeen.Before(m.WAN.Moved.At) {
			t.Error("the end of a question at a public address that is gone counts")
		}
	})
	pollAt(t, h, here, "mgr", "192.0.2.20:5000", nil)
	m.locked(func() {
		if m.ownLost(here) || m.ownMovedView() != nil {
			t.Error("it called again, and is still missed")
		}
	})
}

// This manager gets another IP, and nobody told it before (DHCP, a start in another
// network). What reported until then and has not since has one common cause with what to do.
func TestMachinesThatLostTheManager(t *testing.T) {
	var restarted int32
	dest.Register("lost-test", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &restarted}, nil })
	m, _ := testManager(t)
	m.cfg.Advertise = "auto"
	ip := m.liveIP()
	if ip == "" {
		t.Skip("this machine has no network card with an address")
	}
	held := false // the manager's lock: a failure while it is held would hang in the manager's end
	t.Cleanup(func() {
		if held {
			m.mu.Unlock()
		}
	})
	lock := func() { m.mu.Lock(); held = true }
	unlock := func() { held = false; m.mu.Unlock() }
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	node := func(id, kind string, seen time.Duration, boot bool) *Node {
		n := &Node{ID: id, Name: id, Kind: kind, Secret: "s", LastSeen: ago(seen), wake: make(chan struct{}, 1), Machine: &inventory.Machine{Hostname: id, BootImage: boot}}
		m.Nodes[id] = n
		return n
	}
	lock()
	m.Dests["d"], m.Dests["hand"] = &Destination{Name: "d", Driver: "lost-test"}, &Destination{Name: "hand", Driver: "manual"}
	node("agent1", "agent", 20*time.Minute, false)
	node("iso1", "agent", 21*time.Minute, true)
	node("dead", "agent", 72*time.Hour, false)
	far := node("branch", "agent", 20*time.Minute, false)
	far.WAN = true
	node("vm1", "receiver", 20*time.Minute, false)
	node("vm2", "receiver", 20*time.Minute, false)
	back := node("agent2", "agent", 20*time.Minute, false)
	m.Jobs["j1"] = &Job{ID: "j1", Name: "agent1", Destination: "d", State: "ready", SourceNode: "agent1", Receiver: "vm1", VM: &dest.VM{ID: "1", Name: "new1"}, Spec: &dest.VMSpec{Name: "new1"}}
	m.Jobs["j2"] = &Job{ID: "j2", Name: "iso1", Destination: "hand", State: "ready", SourceNode: "iso1", Receiver: "vm2", VM: &dest.VM{ID: "2", Name: "new2"}, Spec: &dest.VMSpec{Name: "new2"}}
	m.ownTick()
	if m.OwnIP != ip || m.OwnMoved != nil {
		t.Fatalf("the first look: %q %+v", m.OwnIP, m.OwnMoved)
	}
	m.OwnIP = "192.0.2.5" // what it had
	m.netst.pending = &netPending{}
	if m.ownTick(); m.OwnMoved != nil {
		t.Fatal("a change that is not confirmed yet counts")
	}
	m.netst.pending = nil
	m.ownTick()
	if m.OwnIP != ip || m.OwnMoved == nil || m.OwnMoved.Was != "192.0.2.5" {
		t.Fatalf("not noticed: %q %+v", m.OwnIP, m.OwnMoved)
	}
	back.LastSeen = time.Now().Add(time.Second)
	cx := m.rowContext()
	for id, want := range map[string]string{"agent1": "manager-moved:192.0.2.5", "iso1": "manager-moved:192.0.2.5", "dead": "source-offline:local", "branch": "source-offline:"} {
		if got := offlineCause(m.Nodes[id], cx); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	if got := jobCause(m.Jobs["j2"], m.Nodes["iso1"], m.Dests["hand"], "rcv-offline", cx); got != "manager-moved:192.0.2.5" {
		t.Errorf("a new VM: %q", got)
	}
	if p := causeParts("manager-moved:192.0.2.5"); p.Key != "cause.manager-moved" || p.Args["was"] != "192.0.2.5" || !strings.Contains(causeText("manager-moved:192.0.2.5"), "before: 192.0.2.5") {
		t.Errorf("its words: %+v", p)
	}
	v := m.ownMovedView()
	b, _ := json.Marshal(v["not"])
	for _, want := range []string{`"name":"agent1","kind":"agent","why":"silent","do":"install"`, `"name":"iso1","kind":"agent","why":"silent","do":"screen"`,
		`"name":"vm1","kind":"receiver","why":"silent","do":"itself"`, `"name":"vm2","kind":"receiver","why":"silent","do":"screen"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("not listed: %s\n%s", want, b)
		}
	}
	if v["was"] != "192.0.2.5" || v["know"] != 1 || v["of"] != 5 || strings.Contains(string(b), "dead") || strings.Contains(string(b), "branch") {
		t.Errorf("the list: %v", v)
	}

	// The new VM that hcimig operates is restarted from an image with the present
	// address, once; the one of a person is not.
	wait := func(want int32) {
		t.Helper()
		unlock()
		for end := time.Now().Add(3 * time.Second); atomic.LoadInt32(&restarted) != want && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		lock()
		if n := atomic.LoadInt32(&restarted); n != want {
			t.Fatalf("%d restarts, want %d", n, want)
		}
	}
	m.Nodes["vm1"].LastSeen = ago(4 * time.Minute)
	m.OwnMoved.Last = ago(4 * time.Minute)
	m.lostVMTick() // it still asks around by itself
	wait(0)
	m.Nodes["vm1"].LastSeen = ago(6 * time.Minute)
	m.lostVMTick()
	wait(1)
	if recordHas(m.Jobs["j1"], "is silent since this manager's address 192.0.2.5 changed") != 1 {
		t.Errorf("the record: %v", m.Jobs["j1"].Log)
	}
	m.Nodes["vm1"].LastSeen = ago(6 * time.Minute)
	m.lostVMTick()
	wait(1)
	if recordHas(m.Jobs["j2"], "could not be restarted") != 0 {
		t.Errorf("a new VM of a person was tried: %v", m.Jobs["j2"].Log)
	}
	m.Jobs["j1"].movedFor, m.Jobs["j1"].State = time.Time{}, "cutover"
	m.Nodes["vm1"].LastSeen = ago(6 * time.Minute)
	m.lostVMTick() // not in the middle of a copy or a cutover
	wait(1)
	m.Jobs["j1"].State = "ready"

	// One that came through the public address: when that changed, and it knows no other.
	vm := m.Nodes["vm1"]
	m.OwnMoved, vm.WAN, vm.Calls = nil, true, "old.example.com"
	m.WAN = WANSettings{Enabled: true, PublicAddress: "198.51.100.7:443", Moved: &AddrChange{Was: "old.example.com:443", At: ago(5 * time.Minute)}}
	vm.LastSeen, vm.Addrs = ago(6*time.Minute), &Addresses{Public: "https://198.51.100.7:443"}
	m.lostVMTick() // it knows the new one: the way there does not answer yet
	wait(1)
	vm.Addrs = &Addresses{Public: "https://old.example.com:443"}
	m.lostVMTick()
	wait(2)
	m.OwnMoved, m.WAN, vm.WAN = &AddrChange{Was: "192.0.2.5", At: time.Now(), Last: time.Now()}, WANSettings{}, false
	// All have called: nothing is left of it.
	for _, n := range m.Nodes {
		n.LastSeen = time.Now().Add(time.Second)
	}
	if m.ownMovedView() != nil || offlineCause(m.Nodes["agent1"], m.rowContext()) != "source-offline:local" {
		t.Error("it does not end")
	}
	unlock()
}

// A new VM that was switched to its own disk is silent because the boot image is gone from it,
// not because of an address. Its cutover waits for a person or for the platform's word, and it
// may have been started there: people work on it then, and its source is off.
func TestNewVMWithItsOwnSystemIsNotRestartedForAnAddress(t *testing.T) {
	var restarted int32
	dest.Register("own-system-test", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &restarted}, nil })
	ago := func(d time.Duration) *time.Time { t := time.Now().Add(-d); return &t }
	for what, c := range map[string]struct {
		wan  bool
		own  bool
		set  func(*Job)
		want int32
	}{
		"its cutover failed before the switch":              {false, false, func(j *Job) {}, 1},
		"the platform did not start it":                     {false, true, func(j *Job) { j.StartRefused = "no memory left" }, 0},
		"the manager stopped while it was started":          {false, true, func(j *Job) { j.StartOrdered = ago(7 * time.Minute) }, 0},
		"the platform of another site did not start it":     {true, true, func(j *Job) { j.StartRefused = "no memory left" }, 0},
		"its cutover at another site failed before the end": {true, false, func(j *Job) {}, 1},
	} {
		atomic.StoreInt32(&restarted, 0)
		m, _ := testManager(t)
		m.mu.Lock()
		m.Dests["d"] = &Destination{Name: "d", Driver: "own-system-test"}
		rcv := &Node{ID: "vm1", Name: "vm1", Kind: "receiver", Secret: "s", LastSeen: *ago(7 * time.Minute), wake: make(chan struct{}, 1), WAN: c.wan, Calls: "old.example.com"}
		m.Nodes["vm1"] = rcv
		j := &Job{ID: "j1", Name: "app01", Destination: "d", State: "failed", Receiver: "vm1", VM: &dest.VM{ID: "1", Name: "app01", OwnDisk: c.own}, Spec: &dest.VMSpec{Name: "app01"}}
		c.set(j)
		m.Jobs["j1"] = j
		view := func() map[string]interface{} { return m.ownMovedView() }
		if c.wan {
			rcv.LastSeen = *ago(72 * time.Hour)
			m.WAN, view = WANSettings{Enabled: true, PublicAddress: "198.51.100.7:443", Moved: &AddrChange{Was: "old.example.com:443", At: *ago(6 * time.Minute)}}, m.movedView
		} else {
			m.OwnMoved = &AddrChange{Was: "192.0.2.5", At: *ago(6 * time.Minute), Last: *ago(7 * time.Minute)}
		}
		if v := view(); (v != nil) != (c.want == 1) {
			t.Errorf("%s: the list of machines that do not know the new address: %v", what, v)
		}
		m.lostVMTick()
		m.mu.Unlock()
		for end := time.Now().Add(200 * time.Millisecond); atomic.LoadInt32(&restarted) == 0 && time.Now().Before(end); {
			time.Sleep(5 * time.Millisecond)
		}
		if n := atomic.LoadInt32(&restarted); n != c.want {
			t.Errorf("%s: restarted from the boot image %d times, want %d", what, n, c.want)
		}
	}
}

// A manager with two cards, one of them gets another address: machines may call either.
func TestOneOfTwoAddressesOfTheManagerChanges(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	a, b, c := addrView{NIC: "eth0", MAC: "00:50:56:00:01:05", Addr: "192.0.2.5/24"}, addrView{NIC: "eth1", MAC: "00:50:56:00:01:06", Addr: "198.51.100.5/24"}, addrView{NIC: "eth0", MAC: "00:50:56:00:01:05", Addr: "192.0.2.9/24"}
	m.OwnIP, m.OwnMoved = "", nil
	for _, s := range []struct {
		live     []addrView
		own, was string
	}{{[]addrView{a, b}, "192.0.2.5", ""}, {[]addrView{b, a}, "192.0.2.5", ""}, {nil, "192.0.2.5", ""}, {[]addrView{c, b}, "192.0.2.9", "192.0.2.5"}, {[]addrView{a, b}, "192.0.2.5", "192.0.2.9"}} {
		m.ownSeen(s.live)
		was := ""
		if m.OwnMoved != nil {
			was = m.OwnMoved.Was
		}
		if m.OwnIP != s.own || was != s.was {
			t.Errorf("with %v: %q before %q, want %q before %q", s.live, m.OwnIP, was, s.own, s.was)
		}
	}
}

// Three other sites or more fall silent together: one cause for all of them, at this end,
// until they are back; one that stays away has its own again.
func TestAllOtherSitesFallSilentTogether(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	ago := func(d time.Duration) time.Time { return time.Now().Add(-d) }
	m.upSince = ago(time.Hour)
	m.WAN = WANSettings{Enabled: true, PublicAddress: "198.51.100.7:443"}
	site := func(i int, seen time.Duration) *Node {
		id := fmt.Sprintf("branch%d", i)
		n := &Node{ID: id, Name: id, Kind: "agent", Remote: fmt.Sprintf("203.0.113.%d:4000", i), WAN: true, LastSeen: ago(seen)}
		m.Nodes[id] = n
		return n
	}
	a, b, c := site(1, 3*time.Minute), site(2, 4*time.Minute), site(3, 5*time.Minute)
	closed := site(4, 48*time.Hour)
	host := &Node{ID: "hv", Name: "HV09", Kind: "hyperv-host", Remote: "203.0.113.9:4000", WAN: true, LastSeen: ago(3 * time.Minute)}
	reader := &Node{ID: "rd", Name: "vm-on-hv09", Kind: "agent", Via: "HV09", LastSeen: ago(3 * time.Minute)}
	m.Nodes["hv"], m.Nodes["rd"] = host, reader
	cause := func(n *Node) string { return offlineCause(n, m.rowContext()) }

	m.sitesTick()
	for _, n := range []*Node{a, b, c, host, reader} {
		if got := cause(n); got != "sites-offline:4" {
			t.Errorf("%s: %q", n.Name, got)
		}
	}
	if got := cause(closed); got != "source-offline:203.0.113.4" {
		t.Errorf("one that was silent before: %q", got)
	}
	if p := causeParts("sites-offline:4"); p.Args["n"] != "4" || !strings.HasPrefix(causeText("sites-offline:4"), "4 other sites fell silent together") {
		t.Errorf("its words: %+v", p)
	}
	// One is back: the others get some minutes to follow.
	a.LastSeen = time.Now()
	if m.sitesTick(); cause(b) != "sites-offline:4" {
		t.Errorf("the first is back: %q", cause(b))
	}
	m.sites.back = ago(11 * time.Minute)
	if m.sitesTick(); cause(b) != "source-offline:203.0.113.2" || cause(reader) != "collector-offline:HV09" {
		t.Errorf("long after: %q, %q", cause(b), cause(reader))
	}
	// While machines of one site report, the others have reasons of their own.
	a.LastSeen, b.LastSeen, c.LastSeen, host.LastSeen = ago(3*time.Minute), ago(3*time.Minute), ago(3*time.Minute), time.Now()
	for _, seen := range []time.Duration{0, 85 * time.Second} { // (it still counts as one that reports)
		if host.LastSeen = ago(seen); host.online() {
			m.sites = nil
			if m.sitesTick(); m.sites != nil {
				t.Errorf("one site reports: %+v", m.sites)
			}
		}
	}
	// Two sites, or three one after the other, are no sign of this end.
	for _, s := range []struct {
		what    string
		b, c, h time.Duration
	}{{"two", time.Hour, 2 * time.Hour, 3 * time.Minute}, {"one after the other", 9 * time.Minute, 15 * time.Minute, 20 * time.Minute}, {"just now", 100 * time.Second, 100 * time.Second, 100 * time.Second}} {
		a.LastSeen, b.LastSeen, c.LastSeen, host.LastSeen = ago(3*time.Minute), ago(s.b), ago(s.c), ago(s.h)
		if s.what == "just now" {
			a.LastSeen = ago(95 * time.Second)
		}
		if m.sites = nil; true {
			m.sitesTick()
		}
		if m.sites != nil {
			t.Errorf("%s: %+v", s.what, m.sites)
		}
	}
	a.LastSeen, b.LastSeen, c.LastSeen, host.LastSeen = ago(3*time.Minute), ago(3*time.Minute), ago(3*time.Minute), ago(3*time.Minute)
	m.upSince = ago(time.Minute)
	if m.sitesTick(); m.sites != nil {
		t.Error("right after its own start the manager cannot know")
	}
}

// The relay is where a machine reaches this manager: one whose network does not know the
// manager's name came by an IP, and finds the relay there too. On the lab such a new VM was
// told the name, and a source that could not reach it directly would have found nobody at
// the relay (2026-12-26). An address that is none of this machine's (a forward) says nothing.
func TestTheRelayIsWhereAMachineReachesTheManager(t *testing.T) {
	m, _ := testManager(t)
	ip := m.liveIP()
	if ip == "" {
		t.Skip("this machine has no address")
	}
	m.cfg.RelayPort = 7443
	m.mu.Lock()
	m.OwnIP, m.Options.Own = ip, &ownSet{Name: "hcimig.example.com"}
	m.setOwn()
	n := &Node{ID: "n1", Name: "vm-new", Kind: "receiver", Secret: "s1", JobID: "j1", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[n.ID] = n
	m.Jobs["j1"] = &Job{ID: "j1", Receiver: "n1", Token: "t1", State: "synced"}
	m.mu.Unlock()
	for i, c := range [][2]string{
		{"hcimig.example.com:8443", "hcimig.example.com:7443"},
		{ip + ":8443", ip + ":7443"},
		{"198.51.100.7:18443", "hcimig.example.com:7443"},
		{ip + ":8443", ip + ":7443"},
		{"hcimig.example.com:8443", "hcimig.example.com:7443"},
	} {
		r := httptest.NewRequest("POST", "/api/node/poll", nil)
		r.Host = c[0]
		m.calledAt(n.ID, "s1", r)
		m.mu.Lock()
		if got := m.relayFor(n); got != c[1] {
			t.Errorf("called at %s: the relay %s, want %s", c[0], got, c[1])
		}
		waits := len(n.queue) > 0
		m.mu.Unlock()
		// The new VM waits at the relay: it is told of another one, and only then.
		if !waits {
			if i > 0 {
				t.Errorf("called at %s: the waiting new VM is not told where the relay is now", c[0])
			}
			continue
		}
		q, err := m.poll(n.ID, "s1", nil, 0)
		if err != nil || len(q) != 1 || q[0].Cmd != "serve" || q[0].Relay != c[1] || i == 0 {
			t.Errorf("called at %s: %+v, %v", c[0], q, err)
		}
		m.calledAt(n.ID, "s1", r)
		m.mu.Lock()
		if len(n.queue) > 0 {
			t.Errorf("called at %s again: it is told once more", c[0])
		}
		m.mu.Unlock()
	}
	// An order that waited while its way to the manager changed names the present one.
	m.mu.Lock()
	m.serve(m.Jobs["j1"], n)
	n.calls, n.cameTo = ip+":8443", ip
	m.mu.Unlock()
	if q, err := m.poll(n.ID, "s1", nil, 0); err != nil || len(q) != 1 || q[0].Relay != ip+":7443" {
		t.Errorf("an order from before: %+v, %v", q, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if got := m.relayFor(nil); got != "hcimig.example.com:7443" {
		t.Errorf("of no machine: %s", got)
	}
}
