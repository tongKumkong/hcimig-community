package manager

import (
	"html/template"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// nicDriver is recDriver whose platform says what it did with the cards.
type nicDriver struct {
	recDriver
	model, note string
}

func (d nicDriver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	*d.got = o
	vm.NICModel, vm.NICNote = o.NICModel, d.note
	if d.model != "" {
		vm.NICModel = d.model
	}
	return nil
}

// The network cards of the migrated system: VirtIO when the adaptation
// found the driver, e1000 otherwise; the job's nic_model wins; virtio=off
// is about the disk only. The job keeps what the cards became and why.
func TestNICModelAtCutover(t *testing.T) {
	var got dest.BootOptions
	dest.Register("nic-test", func(map[string]string) (dest.Driver, error) { return nicDriver{recDriver: recDriver{&got}}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "nic-test"}
	const yes = "[finalize] RESULT virtio=yes (x)\n[finalize] RESULT virtio_net=yes (all 2 kernel(s) carry virtio_net)"
	const no = "[finalize] RESULT virtio=yes (x)\n[finalize] RESULT virtio_net=no (a kernel lacks the VirtIO network driver; the network cards stay e1000)"
	cases := []struct {
		name, log    string
		params       map[string]string
		model, why   string
		disk, netYes bool
	}{
		{"driver found", yes, nil, "virtio", "driver", true, true},
		{"no driver", no, nil, "e1000", "no-driver", true, false},
		{"older image: no line", "[finalize] RESULT virtio=yes", nil, "e1000", "no-driver", true, false},
		{"an old Windows that knows only the RTL8139", no + "\n[finalize] RESULT nic_model=rtl8139 (x)", nil, "rtl8139", "own-driver", true, false},
		{"job asks for e1000", yes, map[string]string{"nic_model": "e1000"}, "e1000", "job", true, true},
		{"job asks for virtio", no, map[string]string{"nic_model": "virtio"}, "virtio", "job", true, false},
		{"disk kept on IDE: the cards still follow the driver", yes, map[string]string{"virtio": "off"}, "virtio", "driver", false, true},
	}
	for _, c := range cases {
		j := &Job{ID: "j", Name: "vm", Destination: "n", State: "cutover", StartDest: true, Params: c.params,
			VM: &dest.VM{ID: "1", Name: "vm"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Final: true}}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: c.log}, "")
		if j.Passes[0].VirtioNet != c.netYes {
			t.Errorf("%s: pass.VirtioNet = %v", c.name, j.Passes[0].VirtioNet)
		}
		if got.NICModel != c.model || got.Virtio != c.disk {
			t.Errorf("%s: BootDisk got nic %q virtio %v, want %q %v", c.name, got.NICModel, got.Virtio, c.model, c.disk)
		}
		if j.NICAfter != c.model || j.NICWhy != c.why {
			t.Errorf("%s: job says %q (%s), want %q (%s)", c.name, j.NICAfter, j.NICWhy, c.model, c.why)
		}
		if !strings.Contains(strings.Join(j.Log, "\n"), "network cards: "+c.model) {
			t.Errorf("%s: the record does not say the cards' model:\n%s", c.name, strings.Join(j.Log, "\n"))
		}
	}
}

// The platform did not take the model: the job says what it has and why,
// and the record carries the driver's sentence as a warning.
func TestNICModelPlatformRefusal(t *testing.T) {
	var got dest.BootOptions
	dest.Register("nic-refuse-test", func(map[string]string) (dest.Driver, error) {
		return nicDriver{recDriver: recDriver{&got}, model: "virtio", note: "HCI did not change the network cards to e1000 (no): they stay virtio"}, nil
	})
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "nic-refuse-test"}
	j := &Job{ID: "j", Name: "vm", Destination: "n", State: "cutover", StartDest: true,
		VM: &dest.VM{ID: "1", Name: "vm"}, Spec: &dest.VMSpec{Name: "vm"}, Passes: []Pass{{Final: true}}}
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio_net=no (x)"}, "")
	if got.NICModel != "e1000" || j.NICAfter != "virtio" || j.NICWhy != "platform" || !strings.Contains(strings.Join(j.Log, "\n"), "WARNING: HCI did not change the network cards") ||
		strings.Count(strings.Join(j.Log, "\n"), "HCI did not change the network cards") != 1 {
		t.Fatalf("asked %q; job %q (%s); log:\n%s", got.NICModel, j.NICAfter, j.NICWhy, strings.Join(j.Log, "\n"))
	}
	if r := m.osResultOf(j); r == nil || r.NewVM["nic_model"] != "virtio" || r.Adapt.VirtioNet == nil || *r.Adapt.VirtioNet {
		t.Fatalf("OS record: %+v", r)
	}
}

// A test start sets the cards as a cutover would.
func TestNICModelAtTestStart(t *testing.T) {
	var got dest.BootOptions
	dest.Register("nic-tst-test", func(map[string]string) (dest.Driver, error) { return nicDriver{recDriver: recDriver{&got}}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "nic-tst-test"}
	for _, c := range []struct {
		net  bool
		want string
	}{{true, "virtio"}, {false, "e1000"}} {
		j := &Job{ID: "j", Name: "vm", Destination: "n", State: "synced", VM: &dest.VM{ID: "1", Name: "vm"}, Spec: &dest.VMSpec{Name: "vm"},
			Test: &TestRun{State: "adapted", VirtioNet: c.net, VM: &dest.VM{ID: "2", Name: "vm-test"}}}
		m.Jobs["j"] = j
		got = dest.BootOptions{}
		m.testBoot(j)
		if got.NICModel != c.want || !got.Disconnect {
			t.Errorf("driver found=%v: test start asked %+v", c.net, got)
		}
	}
}

// The new VM copies with VirtIO cards; nic_model sets both the copy's and
// the cutover's; an unknown model is refused before anything is made.
func TestNICModelSetting(t *testing.T) {
	s := dest.SpecFor(&inventory.Machine{NICs: []inventory.NIC{{MAC: "00:50:56:aa:bb:01"}, {MAC: "00:50:56:aa:bb:02"}}}, "x", false)
	for i, n := range s.NICs {
		if n.Model != "virtio" {
			t.Errorf("card %d is made %q while copying, want virtio", i+1, n.Model)
		}
	}
	for _, v := range []string{"virtio", "e1000", "rtl8139"} {
		if err := checkJobParams(map[string]string{"nic_model": v}); err != nil {
			t.Errorf("nic_model=%s refused: %v", v, err)
		}
	}
	for _, v := range []string{"vmxnet3", "virtio,connect=on", "E1000 "} {
		if err := checkJobParams(map[string]string{"nic_model": v}); err == nil || !strings.Contains(err.Error(), "virtio, e1000 or rtl8139") {
			t.Errorf("nic_model=%q: %v", v, err)
		}
	}
}

// What the adaptation is told about the card it will meet: the job's
// model, "asis" for a physical machine, nothing otherwise (it decides).
func TestNICModelAdaptOption(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range []struct {
		params map[string]string
		rcv    *Node
		want   string
	}{
		{nil, nil, ""},
		{map[string]string{"nic_model": "e1000"}, nil, "e1000"},
		{map[string]string{"nic_model": "e1000"}, &Node{Hardware: &inventory.Hardware{Physical: true}}, "asis"},
	} {
		o := map[string]string{}
		m.adaptOptions(&Job{ID: "j", Params: c.params, Spec: &dest.VMSpec{}}, nil, c.rcv, o, false)
		if o["nic_model"] != c.want {
			t.Errorf("%v %+v: nic_model=%q, want %q", c.params, c.rcv, o["nic_model"], c.want)
		}
	}
}

// The report says which card model the new VM got and why, in English and
// Thai, and turns the adaptation's virtio_net line into a sentence; the
// sheet has the model in a column of its own at the end.
func TestNICModelInTheReport(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	j := m.Jobs["j1"]
	j.NICAfter, j.NICWhy = "e1000", "no-driver"
	j.Passes[2].Finalize += "[finalize] RESULT virtio_net=no (Windows older than Vista / Server 2008 (build 3790): it installs a network driver by itself only with Microsoft's own signature, which the platform's driver does not have; the network cards stay e1000)\n"
	ms := m.reportData("")
	m.mu.Unlock()
	if ms[0].NIC != "e1000" || ms[1].NIC != "" {
		t.Fatalf("NIC: %q %q", ms[0].NIC, ms[1].NIC)
	}
	for _, lang := range []string{"en", "th"} {
		b, err := renderReport(ms, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		h := string(b)
		for _, want := range []string{reportWords[lang]["nic"], strings.Replace(reportWords[lang]["nic.no-driver"], "%s", "e1000", 1), reportWords[lang]["a.virtionet.no"]} {
			if want == "" || !strings.Contains(h, template.HTMLEscapeString(want)) {
				t.Errorf("%s report lacks %q", lang, want)
			}
		}
		if strings.Contains(h, "virtio_net=") {
			t.Errorf("%s report shows the raw line", lang)
		}
	}
	if got := adaptText("virtio_net=yes (all 2 kernel(s) carry virtio_net)", reportWords["th"]); got != reportWords["th"]["a.virtionet.yes"] {
		t.Errorf("th: %q", got)
	}
	csv, err := renderReportCSV(ms)
	if err != nil {
		t.Fatal(err)
	}
	// By the column's name: columns are added at the end of the sheet (the
	// hand-off record came after this one), never moved.
	rows := csvRows(t, csv)
	col := -1
	for i, k := range rows[0] {
		if k == "nic_after_cutover" {
			col = i
		}
	}
	if col != 31 || rows[1][col] != "e1000" {
		t.Errorf("sheet: column %d: %q / %q", col, rows[0], rows[1])
	}
}
