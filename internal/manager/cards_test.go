package manager

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// The new VM has one card for each card the source works with, everything that
// pairs the two sees the same list, and what is left out is said.
func TestCardsOfTheNewVM(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	machine := func(name string) *inventory.Machine {
		return &inventory.Machine{Hostname: name, Platform: "linux", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 2, MemoryMB: 4096,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
			NICs: []inventory.NIC{{Name: "eno1", MAC: "02:00:00:00:00:01", Left: "no cable in it and no address"}, {Name: "eno2", MAC: "02:00:00:00:00:02", Addrs: []string{"192.0.2.10/24"}},
				{Name: "eno3", MAC: "02:00:00:00:00:02", Left: "another port of bond0"}, {Name: "eno4", MAC: "02:00:00:00:00:04"}}}
	}
	job := func(name string, in Job) (*Job, *Node, error) {
		n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Machine: machine(name)}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		in.SourceNode, in.KeepMAC = n.ID, true
		j, err := m.CreateJob(&in)
		return j, n, err
	}
	macs := func(j *Job) (out []string) {
		for _, n := range j.Spec.NICs {
			out = append(out, n.MAC)
		}
		return
	}
	j, n, err := job("srv1", Job{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(macs(j), ","); got != "02:00:00:00:00:02,02:00:00:00:00:04" {
		t.Errorf("cards of the new VM: %s", got)
	}
	if log := strings.Join(j.Log, "\n"); !strings.Contains(log, "gets 2 network card(s), for those of the source's 4 that it works with: eno2, eno4. None for: eno1 (no cable in it and no address), eno3 (another port of bond0).") {
		t.Errorf("not said:\n%s", log)
	}
	m.mu.Lock()
	o := map[string]string{}
	m.adaptOptions(j, n, nil, o, false)
	m.cutoverBegins(j)
	addrs, _ := m.srcCardAddrs(j, jobMachine(j, n.Machine))
	m.mu.Unlock()
	if o[transfer.OptCardsLeft] != `["02:00:00:00:00:01 eno1","02:00:00:00:00:02 eno3"]` {
		t.Errorf("the adaptation is told %q", o[transfer.OptCardsLeft])
	}
	if len(addrs) != 2 || len(addrs[0]) != 1 || addrs[0][0] != "192.0.2.10/24" || len(addrs[1]) != 0 {
		t.Errorf("addresses card by card: %v", addrs)
	}
	// By the cutover a card that was left out has another name, a VPN's adapter
	// has come, first in the list, and a cable is out: the others are paired as
	// before, here and in the adaptation.
	later := machine("srv1")
	later.NICs[0].Name = "lan1"
	came := append([]inventory.NIC{{Name: "vpn0", MAC: "02:00:00:00:00:09", Left: "not a card of the machine"}}, later.NICs...)
	unplugged := machine("srv1").NICs
	unplugged[3].Left = "no cable in it and no address"
	for what, nics := range map[string][]inventory.NIC{"renamed": later.NICs, "renamed, and one more": came, "a cable is out": unplugged} {
		mc := *later
		mc.NICs = nics
		var left []string
		m.mu.Lock()
		n.Machine, o = &mc, map[string]string{}
		m.adaptOptions(j, n, nil, o, false)
		here := jobMachine(j, &mc).NICs
		m.mu.Unlock()
		if err := json.Unmarshal([]byte(o[transfer.OptCardsLeft]), &left); err != nil {
			t.Fatal(err)
		}
		for where, l := range map[string][]inventory.NIC{"manager": here, "adaptation": mc.WithoutCards(left).NICs} {
			if len(l) != 2 || l[0].Name != "eno2" || l[1].Name != "eno4" {
				t.Errorf("%s, %s: the new VM's cards are paired with %+v", what, where, l)
			} else if first := map[bool]int{true: 3, false: 2}[len(nics) == 5]; l[0].Place != first || l[1].Place != first+2 {
				t.Errorf("%s, %s: they were card %d and %d of the source, not %+v", what, where, first, first+2, l)
			}
		}
	}
	n.Machine = machine("srv1")
	// A person's choice, for any source: a card added, another left out.
	if j, _, err = job("srv2", Job{Cards: []string{"eno1", "02:00:00:00:00:02 eno2"}}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(macs(j), ","); got != "02:00:00:00:00:01,02:00:00:00:00:02" || !strings.Contains(strings.Join(j.Log, "\n"), "as chosen, the new VM gets 2 network card(s) for the source's 4: eno1, eno2. None for: eno3, eno4") {
		t.Errorf("chosen: %s\n%s", got, strings.Join(j.Log, "\n"))
	}
	if _, _, err = job("srv3", Job{Cards: []string{"eth9"}}); err == nil || !strings.Contains(err.Error(), `no network card "eth9" (it has: eno1, eno2, eno3, eno4)`) {
		t.Errorf("a card the source does not have: %v", err)
	}
	// Networks are paired with cards by their place.
	n.Origin = &Origin{Networks: []string{"A", "B", "C", "D"}}
	if got := cardNets(&Job{CardsLeft: []string{"02:00:00:00:00:01 eno1", "02:00:00:00:00:02 eno3"}}, n, n.Origin).Networks; strings.Join(got, ",") != "B,D" {
		t.Errorf("networks of the cards: %v", got)
	}
	// A reader that says nothing of its cards: every one, and nothing said.
	mc := machine("srv4")
	for i := range mc.NICs {
		mc.NICs[i].Left = ""
	}
	old, _ := m.register(&RegisterReq{Kind: "agent", Name: "srv4", Machine: mc}, "192.0.2.10")
	if j, err = m.CreateJob(&Job{SourceNode: old.ID}); err != nil || len(j.Spec.NICs) != 4 || j.CardsLeft != nil || strings.Contains(strings.Join(j.Log, "\n"), "network card(s)") {
		t.Errorf("an older agent: %v %+v", err, j)
	}
}

// The source of an agent names no networks: the subnets of its cards stand for them,
// so that each can get one of its own. Cards of different networks that would all get
// the same one are named before starting, until that is changed.
func TestCardsOfDifferentNetworks(t *testing.T) {
	m, _ := testManager(t)
	m.Dests["h"] = &Destination{Name: "h", Driver: "manual-test-none", Params: map[string]string{"network": "Edge1"}}
	job := func(name string, nets map[string]string, addrs ...string) *Job {
		mc := &inventory.Machine{Hostname: name, Platform: "linux", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 2, MemoryMB: 4096,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
			NICs:  []inventory.NIC{{Name: "docker0", MAC: "02:00:00:00:00:09", Addrs: []string{"203.0.113.1/24"}, Left: "not a card of the machine"}}}
		for i, a := range addrs {
			mc.NICs = append(mc.NICs, inventory.NIC{Name: fmt.Sprintf("eth%d", i), MAC: fmt.Sprintf("02:00:00:00:00:0%d", i), Addrs: strings.Fields(a)})
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Machine: mc}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Target: &Target{Destination: "h", Networks: nets}})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	said := func(j *Job) string { // what the page shows of it; each was written into the log
		if j.NetSaid == nil {
			return ""
		}
		for _, l := range *j.NetSaid {
			if !logHolds(j, "preflight: "+l) {
				t.Errorf("not in the log: %s", l)
			}
		}
		return strings.Join(*j.NetSaid, "\n")
	}
	two := []string{"192.0.2.10/24", "fe80::1/64 2001:db8::5/64 198.51.100.1/24"}
	j := job("srv1", nil, two...)
	if got := strings.Join(j.Origin.Networks, " "); got != "203.0.113.0/24 192.0.2.0/24 198.51.100.0/24" {
		t.Errorf("the networks of the source: %s", got)
	}
	if want := `on the source these network cards are in different networks: eth0: 192.0.2.0/24, eth1: 198.51.100.0/24. On the new VM all of them get the network "Edge1". If that one does not reach them all, choose a network for each card under "Change where it goes"`; said(j) != want {
		t.Errorf("said: %s", said(j))
	}
	set := func(nets map[string]string) {
		t.Helper()
		if _, err := m.SetTarget(j.ID, &Target{Destination: "h", Networks: nets}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if set(map[string]string{"198.51.100.0/24": "Edge2"}); len(j.Target.Cards) != 2 || j.Target.Cards[0].Network != "" || j.Target.Cards[1].Network != "Edge2" {
		t.Errorf("one network of its own: %+v", j.Target.Cards)
	}
	if said(j) != "" {
		t.Errorf("still said: %s", said(j))
	}
	if set(map[string]string{"*": "Edge3"}); strings.Count(said(j), togetherSaid) != 1 || !strings.Contains(said(j), `"Edge3"`) {
		t.Errorf("both in one again: %s", said(j))
	}
	if j = job("srv2", map[string]string{"192.0.2.0/24": "Edge2"}, two...); said(j) != "" || j.Target.Cards[0].Network != "Edge2" {
		t.Errorf("chosen at the set-up: %+v %s", j.Target.Cards, said(j))
	}
	for name, addrs := range map[string][]string{"one network": {"192.0.2.10/24", "192.0.2.11/24"}, "no address": {"192.0.2.10/24", ""}, "one card": {"192.0.2.10/24"}} {
		if j = job(strings.ReplaceAll(name, " ", "-"), nil, addrs...); said(j) != "" {
			t.Errorf("%s: %s", name, said(j))
		}
	}
}

// Sangfor's rule for Windows after a migration: cards times cores not above
// the memory in GB. Said before the copy, with the numbers; it stops nothing.
func TestCardsTimesCoresOfWindows(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	dest.Register("rule-test", func(map[string]string) (dest.Driver, error) { return dest.New("manual", nil) })
	m.mu.Lock()
	m.Dests["site-a"] = &Destination{Name: "site-a", Driver: "rule-test"}
	m.mu.Unlock()
	for i, c := range []struct {
		os, to    string
		cards, gb int
		said      bool
	}{
		{"Windows Server 2019 Standard", "site-a", 4, 24, true}, {"Windows Server 2019 Standard", "site-a", 3, 24, false},
		{"Debian GNU/Linux 12", "site-a", 4, 24, false}, {"Windows Server 2019 Standard", "manual", 4, 24, false},
	} {
		mc := &inventory.Machine{Hostname: fmt.Sprint("srv", i), Platform: "vmware", OS: c.os, Firmware: "bios", CPUs: 8, MemoryMB: int64(c.gb) << 10,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}}}
		for k := 0; k < c.cards; k++ {
			mc.NICs = append(mc.NICs, inventory.NIC{Name: fmt.Sprint("nic", k), MAC: fmt.Sprintf("02:00:00:00:%02x:%02x", i, k)})
		}
		n, err := m.register(&RegisterReq{Kind: "agent", Name: mc.Hostname, Machine: mc}, "192.0.2.10")
		if err != nil {
			t.Fatal(err)
		}
		j, err := m.CreateJob(&Job{SourceNode: n.ID, Destination: c.to})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(j.Log, "\n"), "preflight: Sangfor's rule for Windows is not more network cards times cores than GB of memory (4 x 8 is more than 24)"); got != c.said {
			t.Errorf("%+v: said %v\n%s", c, got, strings.Join(j.Log, "\n"))
		}
	}
}

// What the API reference says that a new migration can be asked for arrives, and
// nothing else of a request does.
func TestWhatIsAskedOfANewMigrationArrives(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join("..", "..", "docs", "api-reference.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, part, _ := strings.Cut(string(doc), "\n### POST /api/jobs\n")
	part, _, _ = strings.Cut(part, "\n### ")
	may := map[string]bool{}
	for _, l := range strings.Split(part, "\n") {
		if c := strings.Split(l, "|"); len(c) > 3 && strings.TrimSpace(c[2]) == "body" {
			may[strings.Trim(strings.TrimSpace(c[1]), "`")] = true
		}
	}
	if len(may) < 20 {
		t.Fatalf("the reference names %v", may)
	}
	var j Job
	v := reflect.ValueOf(&j).Elem()
	for i := 0; i < v.NumField(); i++ {
		if f := v.Field(i); f.CanSet() {
			notNothing(f)
		}
	}
	got := reflect.ValueOf(askedJob(&j)).Elem()
	for i := 0; i < v.NumField(); i++ {
		tag, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
		switch f := got.Field(i); {
		case may[tag] && (f.IsZero() || !reflect.DeepEqual(f.Interface(), v.Field(i).Interface())):
			t.Errorf("%s is asked for and does not arrive", tag)
		case !may[tag] && !f.IsZero():
			t.Errorf("%s can be sent, and the reference does not say so", v.Type().Field(i).Name)
		}
		delete(may, tag)
	}
	if len(may) > 0 {
		t.Errorf("a migration has nothing called %v", may)
	}
}

// notNothing gives f a value that is not its zero value.
func notNothing(f reflect.Value) {
	switch f.Kind() {
	case reflect.String:
		f.SetString("x")
	case reflect.Bool:
		f.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		f.SetInt(7)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		f.SetUint(7)
	case reflect.Float32, reflect.Float64:
		f.SetFloat(7)
	case reflect.Slice:
		f.Set(reflect.MakeSlice(f.Type(), 1, 1))
	case reflect.Map:
		f.Set(reflect.MakeMap(f.Type()))
	case reflect.Ptr:
		f.Set(reflect.New(f.Type().Elem()))
	case reflect.Struct:
		for i := 0; i < f.NumField(); i++ {
			if f.Field(i).CanSet() {
				notNothing(f.Field(i))
				return
			}
		}
	}
}

// The console and ctl send the choice of cards with the request for a new migration.
func TestTheChosenCardsOfARequestAreTheNewVMs(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	n := mapNode(m, "src", "app-01", &Origin{Site: "local"})
	n.Conn, n.VMRef = "", ""
	n.Machine.NICs = []inventory.NIC{{Name: "Ethernet 2", MAC: "02:00:00:00:00:01"}, {Name: "Ethernet 3", MAC: "02:00:00:00:00:02"}}
	m.mu.Unlock()
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	code, b := apiPost(t, m, srv.URL+"/api/jobs", `{"source_node":"src","destination":"d","cards":["Ethernet 3"]}`)
	if code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, j := range m.Jobs {
		if len(j.Spec.NICs) != 1 || len(j.CardsLeft) != 1 || !strings.Contains(strings.Join(j.Log, "\n"), "as chosen, the new VM gets 1 network card(s) for the source's 2: Ethernet 3. None for: Ethernet 2") {
			t.Errorf("%d card(s), left out %v\n%s", len(j.Spec.NICs), j.CardsLeft, strings.Join(j.Log, "\n"))
		}
	}
}
