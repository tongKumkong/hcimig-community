package manager

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/platform"
)

// clearRig: a machine of a Nutanix cluster, read by a collector.
func clearRig(t *testing.T) (*Manager, *Job, *Node) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	n := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now(), Conn: "prism-1", Knows: []string{KnowsEncryptedOnly}, Machine: &inventory.Machine{Platform: "nutanix", Hostname: "web01"}}
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Nodes["s"], m.Nodes["r"], m.Jobs["j1"] = n, &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}, j
	m.Conns["prism-1"] = &Connection{Name: "prism-1", Kind: "nutanix", URL: "https://192.0.2.20:9440", User: "u"}
	return m, j, n
}

func encryptedOnlyOf(t *testing.T, m *Manager, name, body string) (int, string) {
	t.Helper()
	w := httptest.NewRecorder()
	m.hConnection(w, httptest.NewRequest("POST", "/api/connections/"+name+"/encrypted-only", strings.NewReader(body)))
	return w.Code, w.Body.String()
}

// Who must not have customers' data cross the network in the clear chooses it once, for the
// connection. A reader of an older release would not know of it and read over iSCSI.
func TestEncryptedOnlyIsObeyedOrRefused(t *testing.T) {
	m, j, n := clearRig(t)
	pass := func() (*Command, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		n.queue = nil
		j.State, j.Params = "ready", map[string]string{"nutanix_pd": "existing"}
		if err := m.startPass(j, false); err != nil {
			return nil, err
		}
		for i := range n.queue {
			if n.queue[i].Cmd == "sync" {
				return &n.queue[i], nil
			}
		}
		return nil, nil
	}
	c, err := pass()
	if err != nil || c == nil || c.EncryptedOnly || c.ProtectionDomain != "existing" {
		t.Fatalf("nothing chosen: %+v %v", c, err)
	}
	if code, s := encryptedOnlyOf(t, m, "prism-1", `{"on": true}`); code != 200 || !strings.Contains(s, `"encrypted_only":true`) {
		t.Fatalf("%d %s", code, s)
	}
	if c, err = pass(); err != nil || c == nil || !c.EncryptedOnly || c.ProtectionDomain != "off" {
		t.Fatalf("encrypted only: %+v %v", c, err)
	}
	m.mu.Lock()
	if s := m.shortCutover(n, j); s == nil || s.Short || !strings.Contains(s.Why, "compares the whole disks") {
		t.Errorf("the cost is not said: %+v", s)
	}
	n.Knows = nil
	m.mu.Unlock()
	if c, err = pass(); err == nil || !strings.Contains(err.Error(), "too old") {
		t.Errorf("a reader that does not know it was sent off: %+v %v", c, err)
	}

	// Signing in again keeps the choice, and the list shows it.
	m.addConnection(&Connection{Name: "prism-1", Kind: "nutanix", URL: "https://192.0.2.20:9440", User: "u2"})
	m.mu.Lock()
	v := m.connViewOf(m.Conns["prism-1"])
	m.Conns["vc"] = &Connection{Name: "vc", Kind: "vsphere"}
	vc := m.connViewOf(m.Conns["vc"])
	m.mu.Unlock()
	if v["encrypted_only"] != true || vc["encrypted_only"] != nil {
		t.Errorf("shown: %v and %v", v["encrypted_only"], vc["encrypted_only"])
	}
	for _, x := range [][2]string{{"vc", `{"on": true}`}, {"prism-1", `{}`}, {"prism-1", `x`}} {
		if code, s := encryptedOnlyOf(t, m, x[0], x[1]); code != 400 {
			t.Errorf("%v: %d %s", x, code, s)
		}
	}
	if !strings.Contains(auditText(t, m), "connection.encrypted-only") {
		t.Error("the choice is not in the audit log")
	}
}

// An auditor asks between which addresses the data were not encrypted. One copy in the clear
// is enough; and of a copy that does not say, nothing is claimed.
func TestTheWayOfTheDisksIsKeptWithEachCopy(t *testing.T) {
	m, j, n := clearRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	j.Passes = []Pass{{Start: now, OK: true, Compared: 1 << 30}}
	j.PassNo = 1
	if w, known := m.diskWay(j); w != nil || known {
		t.Errorf("a copy that does not say how it was read: %+v %v", w, known)
	}
	iscsi := &platform.Way{How: "iSCSI", Clear: true, From: "192.0.2.19", To: "192.0.2.40"}
	noteWay(j, &Report{Pass: 1, SourceWay: &platform.Way{How: "HTTPS"}})
	if w, known := m.diskWay(j); w != nil || !known {
		t.Errorf("read over HTTPS: %+v %v", w, known)
	}
	j.Passes, j.PassNo = append(j.Passes, Pass{Start: now, OK: true, Compared: 1 << 30}), 2
	noteWay(j, &Report{Pass: 1, SourceWay: iscsi}) // of an earlier copy, late
	if j.Passes[1].Way != nil {
		t.Error("the word on another copy was taken")
	}
	noteWay(j, &Report{Pass: 2, SourceWay: iscsi})
	if w, known := m.diskWay(j); w == nil || *w != *iscsi || !known {
		t.Errorf("one copy over iSCSI: %+v %v", w, known)
	}
	n.Machine.Platform = "vmware"
	if w, known := m.diskWay(j); w != nil || !known {
		t.Errorf("a VMware VM: %+v %v", w, known)
	}
	n.Machine.Platform = "image"
	if _, known := m.diskWay(j); known {
		t.Error("a file, wherever it lies, is called encrypted")
	}
}

// The report says of each machine how its disks crossed the network, and of all of them how
// many came in the clear. What the record does not say is left out, not called encrypted.
func TestTheReportSaysHowTheDisksCrossedTheNetwork(t *testing.T) {
	m := pageFixture(t)
	m.mu.Lock()
	n := m.Nodes[m.Jobs["sql"].SourceNode]
	n.Machine.Platform = "nutanix"
	for i := range m.Jobs["sql"].Passes {
		m.Jobs["sql"].Passes[i].Way = &platform.Way{How: "iSCSI", Clear: true, From: "192.0.2.19", To: "192.0.2.40"}
	}
	all := m.reportData("")
	m.mu.Unlock()
	say := map[string][3]string{
		"en": {"not encrypted from 192.0.2.19 to hcimig (192.0.2.40) (iSCSI), encrypted (TLS) from there to the new VM", "encrypted (TLS)", "The disks of 1 machine came from their platform to hcimig without encryption"},
		"th": {"ไม่เข้ารหัสจาก 192.0.2.19 ถึง hcimig (192.0.2.40) (iSCSI) จากนั้นเข้ารหัส (TLS) จนถึง VM ใหม่", "เข้ารหัส (TLS)", "ดิสก์ของ 1 เครื่องส่งจากแพลตฟอร์มเดิมมาถึง hcimig โดยไม่เข้ารหัส"},
	}
	way := map[string]string{"en": "Disk data on the network", "th": "ข้อมูลดิสก์บนเครือข่าย"}
	for lang, w := range say {
		page := func(id string) string { return reportPageOf(t, m, "job="+id+"&tz=420&lang="+lang) }
		if h := page("sql"); !strings.Contains(h, w[0]) || !strings.Contains(h, way[lang]) {
			t.Errorf("%s: a copy over iSCSI is not said", lang)
		}
		if h := page("web"); !strings.Contains(h, way[lang]) || !strings.Contains(h, w[1]) || strings.Contains(h, "192.0.2.19") {
			t.Errorf("%s: a VMware machine is not called encrypted", lang)
		}
		b, err := renderReport(all, lang, "v", time.Now(), reportOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), w[2]) {
			t.Errorf("%s: the summary does not say how many", lang)
		}
	}
	_, book := bookOf(t, m, "lang=en&tz=420")
	seen := 0
	for _, r := range book["Machines"] {
		if want := map[string]string{"fin-sql01": say["en"][0], "fin-web01": "encrypted (TLS)"}[r["Machine"]]; want == "" {
			continue
		} else if seen++; r["Disk data on the network"] != want {
			t.Errorf("Excel: %q", r["Disk data on the network"])
		}
	}
	if seen != 2 {
		t.Errorf("%d of the two machines in Excel", seen)
	}
	c, _ := renderReportCSV(all)
	got := map[string]string{}
	rows := csvRows(t, c)
	for _, r := range rows[1:] {
		got[r[0]] = r[colIndex(rows[0], "disk_data_encrypted")]
	}
	if got["fin-sql01"] != "no" || got["fin-web01"] != "yes" {
		t.Errorf("CSV: %v", got)
	}
}
