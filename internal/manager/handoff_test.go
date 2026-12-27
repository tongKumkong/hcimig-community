package manager

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/scp/scptest"
)

// The columns the report's CSV had before the hand-off record: a sheet or
// an import built on them must keep working, so they stay where they are.
var csvColsBefore = []string{"machine", "source", "platform", "system", "state", "new_vm", "vm_id", "destination", "disk_bytes", "copies", "copy_seconds",
	"changed_bytes", "sent_bytes", "first_copy", "cutover_at", "cutover_seconds", "disk_after_cutover", "hci_tools", "warnings",
	"verified_at", "verify_compared_bytes", "verify_repaired_bytes", "unreadable_bytes", "unreadable_accepted",
	"scp_pool", "scp_tenant", "scp_group", "scp_handover", "scp_handover_at", "network", "datastore", "nic_after_cutover",
	"roles", "role_accepted", "app_group", "app_tier"}

func csvRows(t *testing.T, b []byte) [][]string {
	t.Helper()
	rows, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(b), "\xef\xbb\xbf"))).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// handoffManager: the report's two machines, the first with everything a
// vCenter says about its VM and a new VM that reported its addresses.
func handoffManager(t *testing.T) *Manager {
	m := reportManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.Nodes["s"]
	n.Conn, n.VMRef = "vc-one", "vm-42"
	n.Machine.Host = "esx1.example"
	n.Machine.NICs[0].Network = "VM Network"
	n.Origin = &Origin{Site: "local", Platform: "vsphere", Connection: "vc-one", ServerID: "0d5b7a2c-1111-4222-8333-444455556666",
		VMUUID: "5031aaaa-bbbb-cccc-dddd-eeeeffff0001", BIOSUUID: "4231aaaa-bbbb-cccc-dddd-eeeeffff0001",
		Datacenter: "DC1", Cluster: "Prod", Host: "esx1.example", Folder: "Finance/Payroll", Networks: []string{"VM Network"},
		Notes: "=HYPERLINK(\"https://192.0.2.1/x\",\"owner: finance\")", Attrs: map[string]string{"owner": "+66 finance", "backup": "daily"},
		Tags: []string{"env=prod", "tier=db"}}
	j := m.Jobs["j1"]
	j.SourceRef, j.Origin, j.Wave = "vm-42", n.Origin.clone(), "wave-one"
	j.Made = &MadeWith{Storage: "DS1", Networks: []string{"Edge/vlan30"}}
	j.NICAfter, j.CutoverBy = "virtio", "somchai"
	j.VMAddrs = parseGuestAddrs("FE-FC-FE-00-00-01=192.0.2.10/255.255.255.0;fe:fc:fe:00:00:01=2001:db8::10/64;02:42:ac:11:00:01=198.51.100.1/24", time.Now())
	return m
}

func TestHandoffRecord(t *testing.T) {
	m := handoffManager(t)
	m.mu.Lock()
	ms := m.reportData("")
	m.mu.Unlock()
	h := ms[0].Handoff
	if h == nil || ms[1].Handoff == nil {
		t.Fatal("no hand-off record")
	}
	s := h.Source
	if s.Platform != "vsphere" || s.Ref != "vm-42" || s.ServerID != "0d5b7a2c-1111-4222-8333-444455556666" || s.VMUUID != "5031aaaa-bbbb-cccc-dddd-eeeeffff0001" ||
		s.BIOSUUID != "4231aaaa-bbbb-cccc-dddd-eeeeffff0001" || s.Cluster != "Prod" || s.Host != "esx1.example" || s.Folder != "Finance/Payroll" || s.Connection != "vc-one" {
		t.Fatalf("source: %+v", s)
	}
	if len(s.Cards) != 1 || s.Cards[0].MAC != "00:50:56:00:00:01" || s.Cards[0].Network != "VM Network" || !reflect.DeepEqual(s.Cards[0].Addrs, []string{"192.0.2.10"}) {
		t.Fatalf("source cards: %+v", s.Cards)
	}
	if s.After != "keep" || len(s.Tags) != 2 || s.Attrs["backup"] != "daily" {
		t.Fatalf("source after/tags: %+v", s)
	}
	n := h.New
	if n.ID != "6095326346864" || n.Datastore != "DS1" || len(n.Cards) != 1 || n.Cards[0].MAC != "fe:fc:fe:00:00:01" || n.Cards[0].Network != "Edge/vlan30" ||
		n.Cards[0].MACKept || n.Cards[0].Model != "virtio" || n.Cards[0].AddrsFrom != "guest" ||
		!reflect.DeepEqual(n.Cards[0].Addrs, []string{"192.0.2.10/24", "2001:db8::10/64"}) || !reflect.DeepEqual(n.OtherAddrs, []string{"198.51.100.1/24"}) {
		t.Fatalf("new VM: %+v", n)
	}
	if h.CutoverAt == nil || !h.CutoverAt.Equal(ms[0].CutoverAt) || h.CutoverBy != "somchai" || h.Firmware != "bios" ||
		len(h.Disks) != 1 || h.Disks[0].Bytes != 60<<30 || h.Disks[0].Bus != "virtio" || h.Disks[0].Bus != ms[0].Bus {
		t.Fatalf("cutover and disks: %+v", h)
	}
	// The machine that is not cut over and whose source is gone: what is
	// known, nothing invented.
	h2 := ms[1].Handoff
	if h2.CutoverAt != nil || h2.New.ID != "" || len(h2.New.Cards) != 0 || len(h2.Disks) != 1 || h2.Disks[0].Bus != "" || h2.Disks[0].Bytes != 20480<<20 {
		t.Fatalf("not cut over: %+v", h2)
	}

	// The CSV: the columns of before, in place; the record's after them.
	c, err := renderReportCSV(ms)
	if err != nil {
		t.Fatal(err)
	}
	rows := csvRows(t, c)
	if len(rows) != 3 || !reflect.DeepEqual(rows[0][:len(csvColsBefore)], csvColsBefore) || !reflect.DeepEqual(rows[0][len(csvColsBefore):], append(append([]string(nil), handoffCols...), "result", "old_tools", "checked_by", "checked_at", "checked_note", "from_copy_of", "windows_licence",
		"source_maker", "source_model", "source_serial_number", "source_asset_number", "planned_at", "expected_seconds", "disk_data_encrypted", "left_copies", "source_limits", "owner")) {
		t.Fatalf("header: %q", rows[0])
	}
	cell := func(row []string, col string) string {
		for i, k := range rows[0] {
			if k == col {
				return row[i]
			}
		}
		t.Fatalf("no column %s", col)
		return ""
	}
	for col, want := range map[string]string{"job_id": "j1", "wave": "wave-one", "source_connection": "vc-one", "source_ref": "vm-42",
		"source_server_id": "0d5b7a2c-1111-4222-8333-444455556666", "source_vm_uuid": "5031aaaa-bbbb-cccc-dddd-eeeeffff0001",
		"source_bios_uuid": "4231aaaa-bbbb-cccc-dddd-eeeeffff0001", "source_cluster": "Prod", "source_folder": "Finance/Payroll",
		"source_macs": "00:50:56:00:00:01", "source_networks": "VM Network", "source_ips": "192.0.2.10",
		"new_macs": "fe:fc:fe:00:00:01", "new_networks": "Edge/vlan30", "new_ips": "192.0.2.10/24; 2001:db8::10/64; 198.51.100.1/24", "new_ips_from": "guest",
		"mac_kept": "no", "firmware": "bios", "disks": "Hard disk 1 64424509440 virtio", "cutover_by": "somchai", "source_after": "keep",
		"source_tags": "env=prod; tier=db", "source_attributes": "backup=daily; owner=+66 finance", "vm_id": "6095326346864", "disk_after_cutover": "virtio",
		// A cell that a spreadsheet would run as a formula is made text.
		"source_notes": "'=HYPERLINK(\"https://192.0.2.1/x\",\"owner: finance\")"} {
		if got := cell(rows[1], col); got != want {
			t.Errorf("%s: %q, want %q", col, got, want)
		}
	}
	if cell(rows[2], "source_ref") != "" || cell(rows[2], "new_macs") != "" || cell(rows[2], "job_id") != "j2" {
		t.Errorf("the second machine: %q", rows[2])
	}
	// A machine archived before the record existed: empty cells, same width.
	old, _ := renderReportCSV([]*reportMachine{{Name: "old"}})
	if r := csvRows(t, old); len(r[1]) != len(r[0]) {
		t.Fatalf("a machine without the record: %d cells under %d columns", len(r[1]), len(r[0]))
	}
}

// Every value that reaches a CSV from a platform or a guest is made safe
// when it starts with = + - @.
func TestHandoffCSVEscaping(t *testing.T) {
	h := &Handoff{Job: "j", Machine: "=m", Wave: "@w", CutoverBy: "-x",
		Source: HandoffSource{Ref: "+ref", Folder: "=f", Tags: []string{"=cmd|x", "b"}, Attrs: map[string]string{"@a": "1"},
			Cards: []HandoffCard{{Card: 1, Name: "=nic", MAC: "00:50:56:00:00:01", Network: "+net", Addrs: []string{"192.0.2.1"}}}},
		New: HandoffVM{Name: "@vm", ID: "-1", Destination: "=d", Cards: []HandoffCard{{Card: 1, MAC: "00:50:56:00:00:01", Network: "-net", MACKept: true}}}}
	ms := []*reportMachine{{Name: "=m", Handoff: h}}
	for what, render := range map[string]func([]*reportMachine) ([]byte, error){"machines": renderReportCSV, "cards": renderCardsCSV} {
		b, err := render(ms)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range csvRows(t, b)[1:] {
			for i, v := range row {
				if v != "" && strings.ContainsAny(v[:1], "=+-@") {
					t.Errorf("%s CSV: cell %d is %q", what, i, v)
				}
			}
		}
	}
	b, _ := renderCardsCSV(ms)
	rows := csvRows(t, b)
	if !reflect.DeepEqual(rows[0], cardCols) || len(rows) != 2 || rows[1][6] != "00:50:56:00:00:01" || rows[1][7] != "'+net" || rows[1][16] != "yes" {
		t.Fatalf("cards CSV: %q", rows)
	}
}

func TestCardsCSV(t *testing.T) {
	m := handoffManager(t)
	w := httptest.NewRecorder()
	m.hMigrationReport(w, httptest.NewRequest("GET", "/api/migration-report?format=csv&rows=cards", nil))
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Disposition"), "hcimig-cards-") || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("%d %v", w.Code, w.Header())
	}
	rows := csvRows(t, w.Body.Bytes())
	// j1: its card, and the addresses on something that is not a card of
	// the VM. j2: the card of the specification is not known (no cards).
	if len(rows) != 3 {
		t.Fatalf("rows: %q", rows)
	}
	want := []string{"mig_web01_20261202-0900", "j1", "wave-one", "done", "1", "Network adapter 1", "00:50:56:00:00:01", "VM Network", "192.0.2.10",
		"mig_web01_20261202-0900", "6095326346864", "manual", "fe:fc:fe:00:00:01", "Edge/vlan30", "192.0.2.10/24; 2001:db8::10/64", "guest", "no", "virtio", "2026-12-02T12:01:04Z"}
	if !reflect.DeepEqual(rows[1], want) {
		t.Fatalf("card line:\n%q\nwant\n%q", rows[1], want)
	}
	if rows[2][4] != "other" || rows[2][14] != "198.51.100.1/24" || rows[2][6] != "" {
		t.Fatalf("other addresses: %q", rows[2])
	}
}

// What each source platform calls the VM is in the record: the reference
// the manager reads it by is the platform's own id.
func TestHandoffPlatformIDs(t *testing.T) {
	m := reportManager(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range []struct{ platform, ref string }{
		{"hyperv", "7f1c1b9e-2a54-4d0f-9b1a-0c7d3e5f6a71"},  // the VM id of Hyper-V
		{"nutanix", "c0ffee00-1111-2222-3333-444455556666"}, // the VM uuid of Prism
		{"scp", "9a8b7c6d-0000-4000-8000-123456789abc"},     // SCP's id of the VM
		{"hci", "6095326346864"},
	} {
		j := m.Jobs["j2"]
		j.SourceRef, j.Origin = c.ref, &Origin{Platform: c.platform, Connection: "conn-" + c.platform, Site: "local", Host: "host-1", Notes: "a note"}
		h := m.handoffOf(j)
		if h.Source.Platform != c.platform || h.Source.Ref != c.ref || h.Source.Connection != "conn-"+c.platform || h.Source.Host != "host-1" || h.Source.Notes != "a note" {
			t.Errorf("%s: %+v", c.platform, h.Source)
		}
		cells := handoffCells(h)
		if cells[5] != c.ref || handoffCols[5] != "source_ref" {
			t.Errorf("%s: source_ref cell %q", c.platform, cells[5])
		}
	}
	// A machine read by an agent inside it has no platform reference.
	j := m.Jobs["j1"]
	if h := m.handoffOf(j); h.Source.Platform != "vmware" || h.Source.Ref != "" {
		t.Errorf("no origin: %+v", h.Source)
	}
}

func TestParseGuestAddrs(t *testing.T) {
	now := time.Now()
	got := parseGuestAddrs("00:50:56:AA:00:01=192.0.2.5/24;00-50-56-aa-00-01=192.0.2.6/255.255.254.0;00:50:56:aa:00:01=192.0.2.5/24;"+
		"00:50:56:aa:00:02=fe80::1/64;00:50:56:aa:00:02=127.0.0.1/8;00:50:56:aa:00:02=2001:db8::2/64;"+
		"zz:zz=192.0.2.9/24;00:50:56:aa:00:03==cmd;00:50:56:aa:00:03=192.0.2.300/24;00:50:56:aa:00:04=192.0.2.7;;=;x", now)
	want := []VMAddr{{MAC: "00:50:56:aa:00:01", Addrs: []string{"192.0.2.5/24", "192.0.2.6/23"}, From: "guest", At: now},
		{MAC: "00:50:56:aa:00:02", Addrs: []string{"2001:db8::2/64"}, From: "guest", At: now},
		{MAC: "00:50:56:aa:00:04", Addrs: []string{"192.0.2.7"}, From: "guest", At: now}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
	if parseGuestAddrs("", now) != nil || parseGuestAddrs("garbage", now) != nil {
		t.Fatal("nothing in: something out")
	}
	// No more than 32 cards and 16 addresses a card, whatever is sent.
	var b strings.Builder
	for i := 0; i < 60; i++ {
		b.WriteString("00:50:56:aa:01:" + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16]) + "=192.0.2.1/24;")
	}
	for i := 0; i < 40; i++ {
		b.WriteString("00:50:56:aa:01:00=198.51.100." + itoa(i) + "/24;")
	}
	got = parseGuestAddrs(b.String(), now)
	if len(got) != 32 || len(got[0].Addrs) != 16 {
		t.Fatalf("%d cards, %d addresses on the first", len(got), len(got[0].Addrs))
	}
}

// The new system says which addresses it has with its first-start report:
// they reach the job and the per-job answer, not the stored report.
func TestToolsReportCarriesAddresses(t *testing.T) {
	w := newToolsWorld(t)
	w.m.mu.Lock()
	w.j1.VM.MACs = []string{"fe:fc:fe:00:00:09"}
	w.m.mu.Unlock()
	body := strings.Replace(report(w.j1.ID, "ok", 1, "0", "done"), `"bogus":"dropped"`, `"addrs":"fe:fc:fe:00:00:09=192.0.2.44/24;fe:fc:fe:00:00:09=<script>/24","bogus":"dropped"`, 1)
	if code, b := w.post(w.code1, body); code != 200 {
		t.Fatalf("report: %d %s", code, b)
	}
	w.m.mu.Lock()
	as, env := w.j1.VMAddrs, w.j1.ToolsReport.Env
	log := strings.Join(w.j1.Log, "\n")
	w.m.mu.Unlock()
	if len(as) != 1 || as[0].MAC != "fe:fc:fe:00:00:09" || !reflect.DeepEqual(as[0].Addrs, []string{"192.0.2.44/24"}) || as[0].From != "guest" {
		t.Fatalf("addresses: %+v", as)
	}
	if _, kept := env["addrs"]; kept || !strings.Contains(log, "the new VM reports its addresses: fe:fc:fe:00:00:09 192.0.2.44/24") {
		t.Fatalf("env %v\n%s", env, log)
	}
	// Only when asked: the calls the console makes for a job stay as small
	// as they were.
	if _, b := apiDo(t, w.m, "GET", w.url+"/api/jobs/"+w.j1.ID, ""); strings.Contains(string(b), `"handoff"`) {
		t.Fatal("the per-job answer carries the hand-off record unasked")
	}
	code, b := apiDo(t, w.m, "GET", w.url+"/api/jobs/"+w.j1.ID+"?handoff=1", "")
	var out struct {
		Handoff *Handoff `json:"handoff"`
	}
	if json.Unmarshal(b, &out); code != 200 || out.Handoff == nil || len(out.Handoff.New.Cards) != 1 ||
		!reflect.DeepEqual(out.Handoff.New.Cards[0].Addrs, []string{"192.0.2.44/24"}) || out.Handoff.Source.Platform != "vsphere" {
		t.Fatalf("per-job answer: %d %+v", code, out.Handoff)
	}
	// What the platform says later does not replace what the system said.
	w.m.mu.Lock()
	w.m.vmAddrsIn(w.j1, []VMAddr{{MAC: "fe:fc:fe:00:00:09", Addrs: []string{"198.51.100.9"}, From: "platform"}})
	as = w.j1.VMAddrs
	w.m.mu.Unlock()
	if as[0].From != "guest" {
		t.Fatalf("the platform's word replaced the guest's: %+v", as)
	}
	// The slim state and the lists do not carry the record.
	for _, u := range []string{"/api/state?jobs=0", "/api/machines"} {
		if _, b := apiDo(t, w.m, "GET", w.url+u, ""); strings.Contains(string(b), "192.0.2.44") || strings.Contains(string(b), `"handoff"`) {
			t.Errorf("%s carries the hand-off record", u)
		}
	}
}

// A machine that keeps its MAC addresses: the record names those from the start, not the
// ones the platform gave the new VM for the copies, and pairs what its system reports with
// its cards. A script that is called (a hook) gets the same.
func TestCardsThatKeepTheirMAC(t *testing.T) {
	const own, srcs = "fe:fc:fe:00:00:01", "00:50:56:00:00:01"
	for _, c := range []struct {
		name, state, reported string
		keep                  bool
		mac, addr             string
	}{
		{"cut over, its system reported", "done", srcs, true, srcs, "192.0.2.77/24"},
		{"cut over, nothing reported", "done", "", true, srcs, ""},
		{"cut over, and the platform did not take them", "done", own, true, own, "192.0.2.77/24"},
		{"before the cutover", "synced", "", true, srcs, ""},
		{"addresses of its own", "done", own, false, own, "192.0.2.77/24"},
		{"addresses of its own, before the cutover", "synced", "", false, own, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := handoffManager(t)
			m.mu.Lock()
			defer m.mu.Unlock()
			j := m.Jobs["j1"]
			j.State, j.KeepMAC, j.VMAddrs = c.state, c.keep, nil
			j.Spec = dest.SpecFor(m.Nodes["s"].Machine, "web01", c.keep)
			if c.reported != "" {
				j.VMAddrs = parseGuestAddrs(c.reported+"=192.0.2.77/24", time.Now())
			}
			n := m.handoffOf(j).New
			if len(n.Cards) != 1 || n.Cards[0].MAC != c.mac || n.Cards[0].MACKept != (c.mac == srcs) || strings.Join(n.Cards[0].Addrs, " ") != c.addr || n.OtherAddrs != nil {
				t.Errorf("the record: %+v, others %v", n.Cards, n.OtherAddrs)
			}
			if j.VM.MACs[0] != own {
				t.Errorf("the VM's own address is gone from the job: %v", j.VM.MACs)
			}
			var b HookBody
			if err := json.Unmarshal(m.hookBody(j, hookAfter, nil, false), &b); err != nil || len(b.NewVM.MACs) != 1 || b.NewVM.MACs[0] != c.mac {
				t.Errorf("the hook: %v %v", b.NewVM.MACs, err)
			}
			if c.addr == "" {
				return
			}
			// The address it has now, for the firewall's list.
			if got := m.readdressed(j)[netip.MustParseAddr("192.0.2.10")]; len(got) != 1 || got[0].String() != "192.0.2.77" {
				t.Errorf("the new address for the firewall: %v", got)
			}
		})
	}
}

// Who ordered the cutover is in the record: the person who clicked, or
// the person who set the time of a planned one.
func TestCutoverByIsRecorded(t *testing.T) {
	m := reportManager(t)
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	at := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
	if code, b := apiDo(t, m, "POST", srv.URL+"/api/jobs/j2/cutover-at?arg="+at, ""); code != 200 {
		t.Fatalf("plan: %d %s", code, b)
	}
	m.mu.Lock()
	j := m.Jobs["j2"]
	if j.CutoverPlanBy != "admin" || j.CutoverBy != "" {
		m.mu.Unlock()
		t.Fatalf("planned by %q, by %q", j.CutoverPlanBy, j.CutoverBy)
	}
	j.plannedBy()
	by := m.handoffOf(j).CutoverBy
	m.mu.Unlock()
	if by != "admin (planned)" {
		t.Fatalf("cutover by %q", by)
	}
	// The plan taken back: nobody planned it.
	if code, b := apiDo(t, m, "POST", srv.URL+"/api/jobs/j2/cutover-at?arg=off", ""); code != 200 {
		t.Fatalf("plan off: %d %s", code, b)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.CutoverPlanBy != "" {
		t.Fatalf("still planned by %q", j.CutoverPlanBy)
	}
	// Other actions change nothing; a cutover that was ordered names the person.
	m.mu.Unlock()
	m.noteCutoverBy("j2", "pause", "", "x")
	m.noteCutoverBy("j2", "cutover", "", "niran")
	m.mu.Lock()
	if j.CutoverBy != "niran" {
		t.Fatalf("cutover by %q", j.CutoverBy)
	}
}

// Ann had planned it, Bob pressed Cut over before that time, and it had to wait: when it
// starts by itself it is still Bob's. One that starts at Ann's time is hers.
func TestACutoverThatWaitedIsWhosOrderedIt(t *testing.T) {
	for what, c := range map[string]struct {
		does func(m *Manager, j *Job)
		by   string
	}{
		"ordered":                       {func(m *Manager, j *Job) { j.waitsToCutOver(time.Now(), "something") }, "bob"},
		"ordered, with a limit":         {func(m *Manager, j *Job) { m.cutoverAfterDisks(j, time.Now(), "something", 0) }, "bob"},
		"planned, after an earlier one": {func(m *Manager, j *Job) { at := time.Now().Add(-time.Second); j.CutoverPlan = &at }, "ann (planned)"},
	} {
		s := newStuck(t)
		j := s.web[0]
		s.with(func(m *Manager) {
			m.OrdersStuck = nil
			j.CutoverPlan, j.CutoverPlanBy = nil, "ann"
			c.does(m, j)
		})
		s.m.noteCutoverBy(j.ID, "cutover", "", "bob")
		s.round(0)
		if j.State != "cutover" || j.CutoverBy != c.by {
			t.Errorf("%s: %s, cutover by %q, want %q", what, j.State, j.CutoverBy, c.by)
		}
	}
}

// A rule can take a machine by a tag or a custom attribute of its source
// VM; the dry run says which rule took it and shows the tags it went by.
func TestMappingOnTagsAndAttributes(t *testing.T) {
	prod := &Origin{Tags: []string{"Environment=Production", "tier=db", "plain"}, Attrs: map[string]string{"Owner": "Finance Team", "cost/centre": "A/42"}}
	cases := []struct {
		m    MappingMatch
		o    *Origin
		want bool
	}{
		{MappingMatch{Tag: "environment=production"}, prod, true},
		{MappingMatch{Tag: "Environment = Prod*"}, prod, true},
		{MappingMatch{Tag: "production"}, prod, true}, // a tag's name, any category
		{MappingMatch{Tag: "plain"}, prod, true},
		{MappingMatch{Tag: "*=db"}, prod, true},
		{MappingMatch{Tag: "environment"}, prod, false}, // a category alone is not a tag's name
		{MappingMatch{Tag: "environment=test"}, prod, false},
		{MappingMatch{Tag: "env=production"}, prod, false},
		{MappingMatch{Attribute: "owner=finance*"}, prod, true},
		{MappingMatch{Attribute: "owner"}, prod, true}, // has the attribute, whatever its value
		{MappingMatch{Attribute: "cost/centre=A/*"}, prod, true},
		{MappingMatch{Attribute: "owner=hr"}, prod, false},
		{MappingMatch{Attribute: "finance team"}, prod, false},
		{MappingMatch{Tag: "tier=db", Attribute: "owner=fin*", Name: "db-*"}, prod, true},
		{MappingMatch{Tag: "tier=db", Attribute: "owner=hr"}, prod, false},
		{MappingMatch{Tag: "tier=db"}, &Origin{}, false}, // a platform that gave no tags
		{MappingMatch{Attribute: "owner"}, nil, false},
	}
	for _, c := range cases {
		r := &MappingRule{Name: "r", Match: c.m}
		if got := r.matches(c.o, "db-01"); got != c.want {
			t.Errorf("%+v: %v, want %v", c.m, got, c.want)
		}
	}

	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Dests["hci-b"] = &Destination{Name: "hci-b", Driver: "auto-test"}
	mapNode(m, "s1", "db-01", &Origin{Site: "local", Notes: "a long note", Tags: []string{"env=prod"}, Attrs: map[string]string{"owner": "finance"}})
	mapNode(m, "s2", "web-01", &Origin{Site: "local", Tags: []string{"env=test"}})
	m.mu.Unlock()
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", `{"version":0,"rules":[{"name":"bad","match":{"tag":"env="},"target":{"destination":"hci-a"}}]}`); code != 400 || !strings.Contains(string(b), "empty side") {
		t.Fatalf("a tag with an empty side: %d %s", code, b)
	}
	rules := `{"version":0,"rules":[{"name":"prod","match":{"tag":"env=prod","attribute":"owner"},"target":{"destination":"hci-a"}},
	  {"name":"rest","match":{"tag":"env=*"},"target":{"destination":"hci-b"}}]}`
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/mappings", rules); code != 200 {
		t.Fatalf("put: %d %s", code, b)
	}
	code, b := apiDo(t, m, "POST", srv.URL+"/api/mappings/resolve", `{"nodes":["s1","s2"]}`)
	var out struct {
		Machines []struct {
			Name   string  `json:"name"`
			Rule   string  `json:"rule"`
			Origin *Origin `json:"origin"`
			Target *Target `json:"target"`
		} `json:"items"`
	}
	if err := json.Unmarshal(b, &out); err != nil || code != 200 || len(out.Machines) != 2 {
		t.Fatalf("dry run: %d %v %s", code, err, b)
	}
	for _, it := range out.Machines {
		want, rule := "hci-a", "rule prod (1 of 2)"
		if it.Name == "web-01" {
			want, rule = "hci-b", "rule rest (2 of 2)"
		}
		if it.Target == nil || it.Target.Destination != want || it.Rule != rule || it.Origin == nil || len(it.Origin.Tags) != 1 || it.Origin.Notes != "" {
			t.Errorf("%s: %+v by %q, origin %+v", it.Name, it.Target, it.Rule, it.Origin)
		}
	}
	// And the job goes where the dry run said.
	if j, err := m.CreateJob(&Job{SourceNode: "s1"}); err != nil || j.Destination != "hci-a" || j.Origin == nil || j.Origin.Notes != "a long note" {
		t.Fatalf("job: %v %+v", err, j)
	}
}

// With the setting on, a hand-over to SCP puts the source's tags on the
// new VM; off (the default) nothing is asked; SCP refusing it is one line
// in the record and the hand-over is as good as without.
func TestCarryTagsToSCP(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	for i, id := range []string{"s1", "s2", "s3"} {
		scpNode(m, id, "00:50:56:00:00:0"+itoa(i+1))
		// Read through a platform: its origin is kept.
		m.Nodes[id].Conn, m.Nodes[id].VMRef = "vc", "vm-"+id
		m.Nodes[id].Origin = &Origin{Platform: "vsphere", Connection: "vc", Tags: []string{"env=prod", "tier=db"}}
	}
	m.mu.Unlock()
	target := func() *Target {
		return &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1", IP: "192.168.77.50"}}}
	}
	// Off by default.
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: target()})
	if err != nil {
		t.Fatal(err)
	}
	cutOver(t, m, f, j, 0)
	if j.State != "done" || j.SCP.State != "done" || len(f.Calls("GET /janus/20180725/servers/tags")) != 0 || len(f.TagsOf("vm-"+j.ID)) != 0 || len(j.Carried) != 0 {
		t.Fatalf("off: %s %+v tags %v\n%s", j.State, j.SCP, f.TagsOf("vm-"+j.ID), jobLog(m, j))
	}
	// The fixed address SCP gives the card is in the record, as the platform's word.
	m.mu.Lock()
	h := m.handoffOf(j)
	// The check after the cutover asks that one, not what the copied system or its source had.
	asks, why, _ := m.answerAddr(j)
	m.mu.Unlock()
	if asks != "192.168.77.50" {
		t.Errorf("the check asks %q (%s)", asks, why)
	}
	if len(h.New.Cards) != 1 || !reflect.DeepEqual(h.New.Cards[0].Addrs, []string{"192.168.77.50"}) || h.New.Cards[0].AddrsFrom != "platform" || h.New.Tenant != "tenant-one" {
		t.Fatalf("platform addresses: %+v", h.New)
	}

	m.mu.Lock()
	m.Options.CarryTags = true
	m.mu.Unlock()
	j, err = m.CreateJob(&Job{SourceNode: "s2", Target: target()})
	if err != nil {
		t.Fatal(err)
	}
	cutOver(t, m, f, j, 0)
	if got := f.TagsOf("vm-" + j.ID); j.State != "done" || j.SCP.State != "done" || !reflect.DeepEqual(got, []string{"env=prod", "tier=db"}) ||
		!reflect.DeepEqual(j.Carried, []string{"SCP tags: env=prod, tier=db"}) || !strings.Contains(jobLog(m, j), "the source's tags were put on the new VM in SCP: env=prod, tier=db") {
		t.Fatalf("on: %s %+v tags %v carried %v\n%s", j.State, j.SCP, got, j.Carried, jobLog(m, j))
	}
	m.mu.Lock()
	h = m.handoffOf(j)
	m.mu.Unlock()
	if !reflect.DeepEqual(h.New.Carried, j.Carried) || handoffCells(h)[colIndex(handoffCols, "carried_to_new_vm")] != "SCP tags: env=prod, tier=db" {
		t.Fatalf("carried in the record: %+v", h.New)
	}

	// SCP refuses: the migration and the hand-over are done all the same.
	f.RefuseTags = "标签数量超过限制"
	j, err = m.CreateJob(&Job{SourceNode: "s3", Target: target()})
	if err != nil {
		t.Fatal(err)
	}
	cutOver(t, m, f, j, 0)
	if j.State != "done" || j.SCP.State != "done" || j.SCP.Error != "" || len(j.Carried) != 0 || len(f.TagsOf("vm-"+j.ID)) != 0 ||
		!strings.Contains(jobLog(m, j), "the source's tags were not put on the new VM in SCP") || !started("vm-"+j.ID) {
		t.Fatalf("refused: %s %+v carried %v\n%s", j.State, j.SCP, j.Carried, jobLog(m, j))
	}
	// The setting over the API.
	srv := httptest.NewServer(m.Handler())
	t.Cleanup(srv.Close)
	if code, b := apiDo(t, m, "GET", srv.URL+"/api/options", ""); code != 200 || !strings.Contains(string(b), `"carry_tags":true`) {
		t.Fatalf("options: %d %s", code, b)
	}
	// Off again: the answer leaves the key out (off is the default).
	if code, b := apiDo(t, m, "POST", srv.URL+"/api/options", `{"carry_tags":false}`); code != 200 || strings.Contains(string(b), `carry_tags`) {
		t.Fatalf("options off: %d %s", code, b)
	}
	if code, b := apiDo(t, m, "POST", srv.URL+"/api/options", `{"carry_tags":true}`); code != 200 || !strings.Contains(string(b), `"carry_tags":true`) {
		t.Fatalf("options on: %d %s", code, b)
	}
}

// The machines list of the CLI: the source platform's reference of each VM.
func TestMachineRowsCarryTheSourceRef(t *testing.T) {
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "auto-test"}
	mapNode(m, "n1", "app-one", &Origin{Site: "local", Connection: "vc", Platform: "vsphere"})
	m.mu.Unlock()
	if _, err := m.CreateJob(&Job{SourceNode: "n1", Destination: "d"}); err != nil {
		t.Fatal(err)
	}
	_, b := apiDo(t, m, "GET", srv.URL+"/api/machines?ref=1", "")
	var out struct {
		Rows []struct {
			Name      string `json:"name"`
			Status    string `json:"status"`
			SourceRef string `json:"source_ref"`
		} `json:"machines"`
	}
	json.Unmarshal(b, &out)
	if len(out.Rows) != 1 || out.Rows[0].SourceRef != "ref-n1" || out.Rows[0].Name == "" || out.Rows[0].Status == "" {
		t.Fatalf("rows: %s", b)
	}
	// Only when asked: the console's lists stay as small as they were.
	if _, b := apiDo(t, m, "GET", srv.URL+"/api/machines", ""); strings.Contains(string(b), "source_ref") {
		t.Fatalf("the list carries source_ref unasked: %s", b)
	}
	_ = dest.VM{}
}

func colIndex(cols []string, name string) int {
	for i, c := range cols {
		if c == name {
			return i
		}
	}
	return -1
}

// The manager knows none of the cards of a new VM that a person made. What its system reports of
// them stands with the source's card in whose place each is, and a card that it lacks is named.
func TestCardsOfANewVMThatAPersonMade(t *testing.T) {
	at := func(mac string, addrs ...string) VMAddr { return VMAddr{MAC: mac, Addrs: addrs, From: "guest"} }
	src := []HandoffCard{{Addrs: []string{"192.0.2.10/24"}}, {Addrs: []string{"198.51.100.10/24", "203.0.113.10/24"}}, {}}
	for name, x := range map[string]struct {
		cards int
		heard []VMAddr
		want  string
	}{
		"one card, with another address from DHCP": {1, []VMAddr{at("m1", "192.0.2.77/24")}, "m1"},
		"one card, and a bond that has none":       {1, []VMAddr{at("m1", "192.0.2.10/24"), at("bond", "198.51.100.10/24")}, "m1"},
		"two, reported the other way round":        {2, []VMAddr{at("m2", "203.0.113.10/24"), at("m1", "192.0.2.10/24")}, "m1,m2"},
		"two, one of them with a new address":      {2, []VMAddr{at("m1", "192.0.2.77/24"), at("m2", "198.51.100.10/24")}, "m1,m2"},
		"two new addresses: which is which?":       {2, []VMAddr{at("m1", "192.0.2.77/24"), at("m2", "198.51.100.77/24")}, ","},
		"how many it has is not known":             {0, []VMAddr{at("m1", "192.0.2.10/24")}, ""},
		"its platform said it, not its system":     {1, []VMAddr{{MAC: "m1", Addrs: []string{"192.0.2.10"}, From: "platform"}}, ""},
	} {
		j := &Job{VMAddrs: x.heard, Passes: []Pass{{Final: true, OK: true}}}
		if x.cards > 0 {
			j.Passes[0].Finalize = fmt.Sprintf("[finalize] NICs: this VM has %d network card(s), the source had 3; paired in order\n", x.cards)
		}
		if got := strings.Join(cardsHeard(j, src), ","); got != x.want {
			t.Errorf("%s: %q, want %q", name, got, x.want)
		}
	}

	m := pageFixture(t)
	m.mu.Lock()
	j := m.Jobs["app"]
	m.Dests["by-hand"] = &Destination{Name: "by-hand", Driver: "manual"}
	j.Destination, j.VM.MACs = "by-hand", nil
	mc := m.Nodes[j.SourceNode].Machine
	mc.NICs = append(mc.NICs, inventory.NIC{Name: "eth7", MAC: "00:50:56:00:00:77", Addrs: []string{"198.51.100.77/24"}})
	j.SrcAddrsCut = nil
	first := mc.NICs[0].Addrs[0]
	j.VMAddrs = []VMAddr{at("02:00:00:00:00:77", first)}
	for i := range j.Passes {
		if j.Passes[i].Final {
			j.Passes[i].Finalize += "\n[finalize] NICs: this VM has 1 network card(s), the source had 2; paired in order\n"
		}
	}
	m.mu.Unlock()
	l := pageLines(t, m, "tz=0&job=app", "Same IP address", "no such card", "Not reported", "02:00:00:00:00:77")
	if !strings.Contains(l, "02:00:00:00:00:77") || !strings.Contains(l, "Same IP address") || strings.Count(l, "The new VM has no such card") != 1 || strings.Contains(l, "Not reported") {
		t.Errorf("the report:\n%s", l)
	}
}
