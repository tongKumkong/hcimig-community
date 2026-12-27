package manager

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/dest/hci"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

const copyCardMAC = "fe:fc:fe:00:00:09"

// A destination is refused with settings for the copies that cannot be right, and with any
// where hcimig does not operate the HCI itself.
func TestTheNetworkForTheCopiesIsChecked(t *testing.T) {
	m, srv := testManager(t)
	m.cfg.Advertise = "192.0.2.5"
	for _, c := range []struct {
		driver, params, refused string
	}{
		{"hci", `"copy_network":"Edge/copies"`, ""},
		{"hci", `"copy_network":"Edge/copies","copy_range":"198.51.100.200-198.51.100.220/24","copy_gateway":"198.51.100.1"`, ""},
		{"hci", `"copy_range":"198.51.100.200-198.51.100.220/24"`, "choose that network too"},
		{"hci", `"copy_network":"Edge/copies","copy_range":"198.51.100.200"`, "enter the addresses as"},
		{"hci", `"copy_network":"Edge/copies","copy_range":"198.51.100.200-220/24","copy_gateway":"192.0.2.1"`, "is not in the network of"},
		{"hci", `"copy_network":"Edge/copies","copy_range":"198.51.100.200-220/24"`, "this manager (192.0.2.5) is not in that network: enter the gateway of that network too"},
		{"hci", `"copy_network":"Edge/copies","copy_range":"192.0.2.200-220/24"`, ""},
		{"hci", `"iso":"own.iso","copy_network":"Edge/copies","copy_range":"192.0.2.200-220/24"`, "take iso out of its settings, or leave the addresses empty"},
		{"hci", `"iso":"own.iso","copy_network":"Edge/copies"`, ""},
		{"scp", `"copy_network":"Edge/copies"`, "Through SCP, new VMs copy on the network in the setting network"},
		{"manual", `"copy_range":"198.51.100.200-220/24"`, "choose that network too"},
	} {
		code, out := api(t, m, srv, "POST", "/api/destinations", json.RawMessage(`{"name":"x","driver":"`+c.driver+`","params":{"network":"Edge/lan",`+c.params+`}}`))
		m.mu.Lock()
		saved := m.Dests["x"] != nil
		delete(m.Dests, "x")
		m.mu.Unlock()
		text, _ := out["error"].(string)
		if c.refused == "" && (code != http.StatusOK || !saved) || c.refused != "" && (code != http.StatusBadRequest || saved || out["code"] != "copy_network" || !strings.Contains(text, c.refused)) {
			t.Errorf("%s %s: %d %v, saved %v", c.driver, c.params, code, out, saved)
		}
	}
}

// Where the network for the copies has no DHCP, the destination's boot image names the
// addresses there: it is an image of its own, with a name of its own, and counts as current.
func TestTheImageForANetworkWithoutDHCP(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	with := func(k string, p map[string]string) {
		p["network"] = "Edge/lan"
		m.Dests[k] = &Destination{Name: k, Driver: "hci", Params: p}
	}
	m.mu.Lock()
	with("plain", map[string]string{})
	with("dhcp", map[string]string{"copy_network": "Edge/copies"})
	with("range", map[string]string{"copy_network": "Edge/copies", "copy_range": "198.51.100.200-220/24", "copy_gateway": "198.51.100.1"})
	with("other", map[string]string{"copy_network": "Edge/copies", "copy_range": "198.51.100.100-120/24", "copy_gateway": "198.51.100.1"})
	m.mu.Unlock()
	img, err := m.siteImage()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, k := range []string{"plain", "dhcp", "range", "other"} {
		i := img.For(m.Dests[k].Params)
		names[i.Name] = true
		r, err := i.Open()
		if err != nil {
			t.Fatal(err)
		}
		iso, _ := io.ReadAll(r)
		r.Close()
		if int64(len(iso)) != i.Size || !bytes.Contains(iso, []byte(rkey(m))) {
			t.Errorf("%s: %d bytes of %d, or not with the new VMs' key", k, len(iso), i.Size)
		}
		if want := map[string]string{"range": "198.51.100.200-198.51.100.220/24", "other": "198.51.100.100-198.51.100.120/24"}[k]; (want != "") != bytes.Contains(iso, []byte("net_range")) || !bytes.Contains(iso, []byte(want)) {
			t.Errorf("%s: the image does not say %q, or says a range", k, want)
		}
	}
	if len(names) != 3 {
		t.Errorf("%d names, want one for both with DHCP and one for each range: %v", len(names), names)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for n := range names {
		m.Images = append(m.Images, UploadedImage{Name: n, Datastore: "DS1", Destination: "range", At: time.Now()})
	}
	b, _ := json.Marshal(m.managerView()["images"])
	if s := string(b); strings.Count(s, `"current":true`) != 3 {
		t.Errorf("not each is current: %s", s)
	}
	m.mu.Unlock()
	_, res := m.RenewReceiverKey(false) // with a new key each gets an image of its own again
	img, err = m.siteImage()
	m.mu.Lock()
	if err != nil || len(res) != len(m.Dests) {
		t.Fatalf("%v, %+v", err, res)
	}
	for _, r := range res {
		if want := img.For(m.Dests[r.Destination].Params).Name; r.Image != want || names[r.Image] {
			t.Errorf("%s: with the new key %s, want %s", r.Destination, r.Image, want)
		}
	}
}

// What a new VM was made with is noted, so that it is not started again for nothing, and the
// image named is the one that knows the addresses.
func TestANewVMNotesTheNetworkForTheCopies(t *testing.T) {
	created := 0
	dest.Register("hci", func(map[string]string) (dest.Driver, error) { return autoDriver{created: &created}, nil })
	t.Cleanup(func() { dest.Register("hci", hci.New) })
	m, _ := collectorManager(t, t.TempDir())
	d := &Destination{Name: "a", Driver: "hci", Params: map[string]string{"network": "Edge/lan", "copy_network": "Edge/copies", "copy_range": "198.51.100.200-220/24", "copy_gateway": "198.51.100.1"}}
	m.mu.Lock()
	m.Dests["a"] = d
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "s1", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "s1", Platform: "vmware", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "a"})
	if err != nil {
		t.Fatal(err)
	}
	img, err := m.siteImage()
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.provision(j); err != nil || created != 1 {
		t.Fatalf("%v, %d made", err, created)
	}
	if want := img.For(d.Params).Name; j.CopyNet != "Edge/copies 198.51.100.200-198.51.100.220/24 198.51.100.1" || j.BootImage != want || want == img.Name {
		t.Errorf("noted: %q, image %s, want %s", j.CopyNet, j.BootImage, want)
	}
}

// What the boot image is told: which card is not the system's.
func TestTheCardForTheCopyIsNamed(t *testing.T) {
	m, _ := testManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	j, src, rcv := moving(m, "a", nil)
	told := func(test bool) string {
		o := map[string]string{}
		m.adaptOptions(j, src, rcv, o, test)
		return o["copy_mac"]
	}
	if s := told(false) + told(true); s != "" {
		t.Errorf("a new VM without one: %q", s)
	}
	j.VM.CopyMAC = copyCardMAC
	j.Test = &TestRun{VM: &dest.VM{ID: "9", MACs: []string{"fe:fc:fe:00:00:07"}, CopyMAC: "fe:fc:fe:00:00:08"}}
	if a, b := told(false), told(true); a != copyCardMAC || b != "fe:fc:fe:00:00:08" {
		t.Errorf("the new VM's %q, the test VM's %q", a, b)
	}
	// What a call of the driver did is said of the VM that it was made for, not of one that
	// took its place meanwhile.
	now := *j.VM
	now.CopyMAC, now.CopyNote = "", "left in"
	if j.copyCard(&now); j.VM.CopyMAC != "" || j.VM.CopyNote != "left in" {
		t.Errorf("not taken over: %+v", j.VM)
	}
	if j.copyCard(&dest.VM{ID: "another", CopyMAC: copyCardMAC}); j.VM.CopyMAC != "" {
		t.Errorf("another VM's: %+v", j.VM)
	}
}

// The network the new VM copies in is not its system's: what is judged by the new VM's
// addresses goes by its other cards.
func TestTheNetworkForTheCopiesIsNotTheSystems(t *testing.T) {
	const ip = "192.0.2.10"
	nic := inventory.NIC{Name: "eth0", MAC: srcMAC, Addrs: []string{ip + "/24"}, DHCP: ip}
	for name, c := range map[string]struct {
		nets  []CardNet
		other bool
	}{
		"only the card for the copy has an address": {[]CardNet{{MAC: copyCardMAC, Addr: "198.51.100.200/24"}}, false},
		"its own card is in the source's network":   {[]CardNet{{MAC: newVMMAC, Addr: "192.0.2.77/24"}, {MAC: copyCardMAC, Addr: "198.51.100.200/24"}}, false},
		"its own card is in another network":        {[]CardNet{{MAC: newVMMAC, Addr: "203.0.113.9/24"}, {MAC: copyCardMAC, Addr: "192.0.2.200/24"}}, true},
	} {
		m, _ := testManager(t)
		m.mu.Lock()
		j, _, rcv := moving(m, "a", nil)
		j.VM.CopyMAC = strings.ToUpper(copyCardMAC)
		rcv.Nets, rcv.IPs = c.nets, nil
		for _, n := range c.nets {
			rcv.IPs = append(rcv.IPs, ipOf(n.Addr))
		}
		if got := m.otherNet(j, 0, nic, ip); got != c.other {
			t.Errorf("%s: in another network %v", name, got)
		}
		m.netsLook(rcv)
		if c := told(rcv, "addr-probe"); c != nil && c.Options["copy_mac"] == "" {
			t.Errorf("%s: asked to look, and not told of the card for the copy: %v", name, c.Options)
		}
		m.mu.Unlock()
	}
}

// The copy goes over the card that the new VM has for it: the boot image is told which one it
// is, and the source tries its address before those of the others.
func TestTheCopyGoesOverItsOwnCard(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	j, src, rcv := moving(m, "a", nil)
	rcv.Nets, rcv.IPs = []CardNet{{MAC: newVMMAC, Addr: "192.0.2.77/24"}, {MAC: copyCardMAC, Addr: "198.51.100.200/24"}}, []string{"192.0.2.77", "198.51.100.200"}
	targets := func() string {
		src.queue, j.State = nil, "ready"
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		return strings.Join(told(src, "sync").Targets, " ")
	}
	if got := targets(); got != "192.0.2.77:7443 198.51.100.200:7443" {
		t.Errorf("without a card for the copy: %s", got)
	}
	j.VM.CopyMAC = strings.ToUpper(copyCardMAC)
	if got := targets(); got != "198.51.100.200:7443 192.0.2.77:7443" {
		t.Errorf("the source is sent to %s", got)
	}
	m.mu.Unlock()
	for name, c := range map[string]struct {
		macs []string
		want string
	}{
		"the new VM":              {[]string{newVMMAC, copyCardMAC}, strings.ToUpper(copyCardMAC)},
		"without that card":       {[]string{newVMMAC}, ""},
		"a machine nobody knows":  {[]string{newVMMAC2}, ""},
		"one without any of them": {nil, ""},
	} {
		if code, a := askRole(t, srv, rkey(m), c.macs...); code != 200 || a.Role != "receiver" || a.CopyMAC != c.want {
			t.Errorf("%s: %d %+v", name, code, a)
		}
	}
	m.mu.Lock()
	j.State, m.Dests["a"] = "done", &Destination{Name: "a", Driver: "hci"}
	m.mu.Unlock()
	if _, a := askRole(t, srv, rkey(m), newVMMAC, copyCardMAC); a.Role != "hold" || a.CopyMAC != "" {
		t.Errorf("finished: %+v", a)
	}
}

// keptDriver is a platform that leaves the card for the copy in the new VM.
type keptDriver struct{ recDriver }

func (d keptDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	*d.got = o
	vm.CopyNote = "the network card it copied over (FE:FC:FE:00:00:09) is still in it, disconnected: remove it on HCI while the new VM is off"
	return nil
}

// Where the platform left the card for the copy in the new VM, a person has to take it out:
// the record, the machine's line and the report say so, once each.
func TestACardForTheCopyThatStayed(t *testing.T) {
	for name, driver := range map[string]dest.Driver{"it went": recDriver{&dest.BootOptions{}}, "it stayed": keptDriver{recDriver{&dest.BootOptions{}}}} {
		dest.Register("kept-card", func(map[string]string) (dest.Driver, error) { return driver, nil })
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		m.Dests["n"] = &Destination{Name: "n", Driver: "kept-card"}
		j := &Job{ID: "j", Name: "vm", Destination: "n", State: "cutover", StartDest: true, VM: &dest.VM{ID: "1", Name: "vm", CopyMAC: copyCardMAC},
			Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Final: true}}}
		m.Jobs[j.ID] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes (x)"}, "")
		want := map[bool]int{true: 1}[name == "it stayed"]
		if n := strings.Count(strings.Join(j.Log, "\n"), "WARNING: the network card it copied over"); n != want {
			t.Errorf("%s: %d warnings in the record: %v", name, n, j.Log)
		}
		if n := strings.Count(j.Detail, "; the network card it copied over (FE:FC:FE:00:00:09) is still in it"); n != want {
			t.Errorf("%s: its line: %s", name, j.Detail)
		}
		for _, lang := range []string{"en", "th"} {
			w, n := reportWords[lang], 0
			for _, p := range m.reportFacts(j).follow(w) {
				if p.Key == "copycard" {
					n++
					if title, _ := p.title(w); !strings.Contains(p.T, "FE:FC:FE:00:00:09") || p.note || p.Many == "" || title == "" || strings.Contains(p.T+p.Many+title, "%") {
						t.Errorf("%s, %s: %+v, title %q", name, lang, p, title)
					}
				}
			}
			if n != want {
				t.Errorf("%s, %s: %d open points", name, lang, n)
			}
		}
		m.mu.Unlock()
	}
}

// A new VM that waits in silence is started again, once, when the network for the copies is
// chosen after it was started: nothing was copied yet. Not one that has reported in, that
// may be about to, or that was started with it.
func TestSilentNewVMsGetTheNetworkForTheCopies(t *testing.T) {
	var n int32
	dest.Register("hci-again", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &n}, nil })
	m, _ := collectorManager(t, t.TempDir())
	restarted := func(set func(j *Job)) (bool, *Job) {
		m.mu.Lock()
		at := m.now().Add(-time.Hour)
		m.Jobs = map[string]*Job{}
		m.Dests["d"] = &Destination{Name: "d", Driver: "hci", Params: map[string]string{"network": "Edge/lan", "copy_network": "Edge/copies"}}
		j := &Job{ID: "j", Name: "j", Destination: "d", State: "provisioned", ProvisionedAt: &at, VM: &dest.VM{ID: "1", Name: "j", MACs: []string{newVMMAC}}, Spec: &dest.VMSpec{Name: "j"}}
		m.Jobs["j"] = j
		set(j)
		before := j.CopyNet
		m.copyNetTick()
		again := j.CopyNet != before
		m.copyNetTick()
		m.mu.Unlock()
		return again, j
	}
	for name, c := range map[string]struct {
		set  func(j *Job)
		want bool
	}{
		"made before it was chosen":  {func(*Job) {}, true},
		"made with another":          {func(j *Job) { j.CopyNet = "Edge/old" }, true},
		"made with it":               {func(j *Job) { j.CopyNet = "Edge/copies" }, false},
		"none is chosen":             {func(j *Job) { delete(m.Dests["d"].Params, "copy_network") }, false},
		"taken back":                 {func(j *Job) { j.CopyNet = "Edge/old"; delete(m.Dests["d"].Params, "copy_network") }, false},
		"it has reported in":         {func(j *Job) { j.Receiver = "r" }, false},
		"it is ready":                {func(j *Job) { j.State = "ready" }, false},
		"it was started just now":    {func(j *Job) { at := m.now().Add(-time.Minute); j.ProvisionedAt = &at }, false},
		"something is done with it":  {func(j *Job) { j.busy = "x" }, false},
		"it has no new VM":           {func(j *Job) { j.VM = nil }, false},
		"through SCP":                {func(j *Job) { m.Dests["d"].Driver = "scp" }, false},
		"its addresses were changed": {func(j *Job) { j.CopyNet = "Edge/copies"; m.Dests["d"].Params["copy_range"] = "198.51.100.200-220/24" }, true},
	} {
		if got, _ := restarted(c.set); got != c.want {
			t.Errorf("%s: started again %v", name, got)
		}
	}
	// It is the restart from the boot image that a person can order, and its way is noted.
	m.mu.Lock()
	at := m.now().Add(-time.Hour)
	m.Dests["e"] = &Destination{Name: "e", Driver: "hci-again"}
	j := &Job{ID: "k", Name: "k", Destination: "e", State: "provisioned", ProvisionedAt: &at, CopyNet: "Edge/old", VM: &dest.VM{ID: "2", Name: "k", MACs: []string{newVMMAC2}}, Spec: &dest.VMSpec{Name: "k"}}
	m.Jobs["k"] = j
	err := m.reimage(j, "x")
	if err != nil || n != 1 || j.CopyNet != "" || !j.ProvisionedAt.After(at) {
		t.Errorf("restarted: %v, %d times, with %q, waited for since %v", err, n, j.CopyNet, j.ProvisionedAt)
	}
	m.mu.Unlock()
}

// Where to choose one is said with a new VM that stays silent, only where there is such a
// setting and none is chosen.
func TestASilentNewVMIsToldWhereToChoose(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	at := time.Now().Add(-time.Hour)
	for name, c := range map[string]struct {
		driver string
		params map[string]string
		want   bool
	}{
		"none is chosen": {"hci", nil, true},
		"one is chosen":  {"hci", map[string]string{"copy_network": "Edge/copies"}, false},
		"through SCP":    {"scp", nil, false},
	} {
		m.Dests["d"] = &Destination{Name: "d", Driver: c.driver, Params: c.params}
		j := &Job{ID: "j", Name: "web07", State: "provisioned", Destination: "d", ProvisionedAt: &at, VM: &dest.VM{ID: "88"}}
		m.Jobs = map[string]*Job{"j": j}
		m.track(j)
		m.warnLateVMs()
		m.applyJobNotes()
		log := strings.Join(j.Log, "\n")
		if !strings.Contains(log, "has not reported in") || strings.Contains(log, "Destinations, d, Change settings, Copy over another network") != c.want {
			t.Errorf("%s: %s", name, log)
		}
	}
}
