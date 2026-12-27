package manager

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
)

// Five machines are on a port group of one host that has no way out of it: a web server and
// its reports in this wave, the database in the next one, the files in none, and one that
// nobody has added. After the night the web server does not find its database. The wave's
// page says it before, for each such network once, and says nothing of any other.
func TestAWavePartsTheNetworkOfOneHost(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	rows, calls, asks := []vmRow{}, int32(0), []func(){}
	connKinds["list-test"] = listKind{rows: &rows, calls: &calls}
	was := oldLists
	oldLists = func(f func()) { asks = append(asks, f) }
	t.Cleanup(func() { delete(connKinds, "list-test"); oldLists = was })
	inside, vlan := &inventory.Carries{Inside: true}, &inventory.Carries{VLAN: 10}
	vm := func(name, host, power string, nets ...string) {
		o := &Origin{Host: host}
		for _, n := range nets {
			has := vlan
			if strings.HasSuffix(n, "-inside") {
				has = inside
			} else if n == "unknown" {
				has = nil
			}
			o.Networks, o.Carries = append(o.Networks, n), append(o.Carries, has)
		}
		rows = append(rows, vmRow{Ref: "vm-" + name, Name: name, Power: power, Origin: o})
	}
	vm("web07", "esx-04", "poweredOn", "LAN", "org7-inside")
	vm("rep07", "esx-04", "poweredOn", "org7-inside", "org7-inside")
	vm("db07", "esx-04", "poweredOn", "org7-inside", "unknown")
	vm("fs07", "esx-04", "poweredOn", "org7-inside")
	vm("dc07", "esx-04", "poweredOn", "org7-inside")
	vm("old07", "esx-04", "poweredOff", "org7-inside")  // off: misses nothing
	vm("gone07", "esx-04", "poweredOff", "org7-inside") // is at the destination already
	vm("other", "esx-05", "poweredOn", "org7-inside")   // another host's, of the same name
	vm("lan1", "esx-04", "poweredOn", "LAN", "unknown") // no such network
	vm("pair1", "esx-06", "poweredOn", "hb-inside", "st-inside")
	vm("pair2", "esx-06", "poweredOn", "st-inside", "hb-inside")
	add := func(name, wave, state string) *Job {
		id := "j-" + name
		m.Nodes["n-"+name] = &Node{ID: "n-" + name, Name: name, Kind: "agent", Conn: "vc", VMRef: "vm-" + name, JobID: id, LastSeen: time.Now(),
			Machine: &inventory.Machine{Platform: "vmware", NICs: []inventory.NIC{{Name: "nic1", MAC: "00:50:56:00:00:01"}, {Name: "nic2", MAC: "00:50:56:00:00:02"}}}}
		m.Jobs[id] = &Job{ID: id, Name: name, SourceNode: "n-" + name, Wave: wave, State: state, Origin: &Origin{Connection: "vc"}}
		return m.Jobs[id]
	}
	m.mu.Lock()
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "list-test", URL: "https://192.0.2.10", User: "u", password: "p"}
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}, "w2": {Name: "w2"}, "w3": {Name: "w3"}}
	web := add("web07", "w1", "synced")
	add("rep07", "w1", "new")
	db := add("db07", "w2", "synced")
	fs := add("fs07", "", "synced")
	add("gone07", "w2", "done")
	add("lan1", "w1", "synced")
	add("pair1", "w3", "synced")
	m.mu.Unlock()

	says := func(l []*splitNet) string {
		var all []string
		for _, s := range l {
			var away []string
			for _, a := range s.Away {
				away = append(away, strings.TrimSuffix(fmt.Sprintf("%s:%s:%s", a.Name, a.ID, a.Wave), "::"))
			}
			all = append(all, s.Host+" "+strings.Join(s.Networks, "+")+": "+strings.Join(s.Here, ",")+" | "+strings.Join(away, ","))
		}
		return strings.Join(all, "\n")
	}
	is := func(what, wave string, sees func(*Job) bool, want string) {
		t.Helper()
		m.mu.Lock()
		got := says(m.splitNets(wave, sees))
		m.mu.Unlock()
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", what, got, want)
		}
	}
	// There is no list yet, after a start of the manager: it is asked for once, beside this.
	is("without a list", "w1", nil, "")
	is("without a list, again", "w1", nil, "")
	if len(asks) != 1 || calls != 0 {
		t.Fatalf("asked %d times, and waited for %d", len(asks), calls)
	}
	asks[0]()
	const whole = "esx-04 org7-inside: rep07,web07 | db07:j-db07:w2,dc07,fs07:j-fs07:"
	is("the wave", "w1", nil, whole)
	is("the next wave", "w2", nil, "esx-04 org7-inside: db07,gone07 | dc07,fs07:j-fs07:,rep07:j-rep07:w1,web07:j-web07:w1")
	is("two networks of the same machines", "w3", nil, "esx-06 hb-inside+st-inside: pair1 | pair2")
	is("an account that sees three of them", "w1", func(j *Job) bool { return j == web || j == db }, "esx-04 org7-inside: web07 | db07:j-db07:w2")
	is("a wave without machines", "w9", nil, "")
	if len(asks) != 1 {
		t.Errorf("asked again with the list at hand: %d", len(asks))
	}

	// The call of the page, null where there is nothing to say.
	split := func(wave string) interface{} {
		t.Helper()
		code, out := api(t, m, srv, "GET", "/api/waves/"+wave, nil)
		v, has := out["split_networks"]
		if code != 200 || !has {
			t.Fatalf("%d %v", code, out)
		}
		return v
	}
	b, _ := json.Marshal(split("w1"))
	if want := `[{"away":[{"id":"j-db07","name":"db07","wave":"w2"},{"name":"dc07"},{"id":"j-fs07","name":"fs07"}],"here":["rep07","web07"],"host":"esx-04","networks":["org7-inside"]}]`; string(b) != want {
		t.Errorf("\n got %s\nwant %s", b, want)
	}

	// The new VM of the web server has no card for that network: that was decided.
	m.mu.Lock()
	web.CardsLeft = []string{"00:50:56:00:00:02 nic2"}
	m.mu.Unlock()
	is("a card that is left out", "w1", nil, strings.Replace(whole, "rep07,web07", "rep07", 1))
	m.mu.Lock()
	web.CardsLeft = nil
	// All in one wave, and the one that nobody had added is off: nothing is parted.
	db.Wave, fs.Wave = "w1", "w1"
	for i := range m.lists.m["vc"].Rows {
		if v := &m.lists.m["vc"].Rows[i]; v.Name == "dc07" {
			v.Power = "poweredOff"
		}
	}
	m.mu.Unlock()
	is("all of them in it", "w1", nil, "")
	if v := split("w1"); v != nil {
		t.Errorf("nothing to say, and said: %v", v)
	}
}

// A Hyper-V host sends its list by itself. The networks are in it since 2026-12-26: of a
// host with an older agent nothing is said.
func TestAWavePartsAPrivateSwitch(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	n, err := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test"}, "192.0.2.5")
	if err != nil {
		t.Fatal(err)
	}
	lists := func(named bool) {
		h := &collector.HostInfo{Name: "HV01", ListedAt: time.Now()}
		for i, name := range []string{"app", "db"} {
			v := collector.HostVM{ID: fmt.Sprintf("11111111-2222-3333-4444-00000000000%d", i), Name: name, State: "Running"}
			if named {
				v.Networks, v.Carries = []string{"LAN (VLAN 20)", "Inside"}, []*inventory.Carries{{VLAN: 20}, {Inside: true}}
			}
			h.VMs = append(h.VMs, v)
		}
		b, _ := json.Marshal(collector.Status{Collector: true, Host: h})
		pollCmds(t, m, n, b)
	}
	lists(false)
	m.mu.Lock()
	m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	m.Nodes["n-app"] = &Node{ID: "n-app", Name: "app", Kind: "agent", Conn: "HV01", VMRef: "11111111-2222-3333-4444-000000000000", JobID: "j-app"}
	m.Jobs["j-app"] = &Job{ID: "j-app", Name: "app", SourceNode: "n-app", Wave: "w1", State: "synced", Origin: &Origin{Connection: "HV01"}}
	old := m.splitNets("w1", nil)
	m.mu.Unlock()
	lists(true)
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.splitNets("w1", nil)
	if len(old) != 0 || len(l) != 1 || l[0].Host != "HV01" || strings.Join(l[0].Networks, "+") != "Inside" || l[0].Here[0] != "app" || l[0].Away[0] != (stayOff{Name: "db"}) {
		t.Errorf("%+v, then %+v", old, l)
	}
}
