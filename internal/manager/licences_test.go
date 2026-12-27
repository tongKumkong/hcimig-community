package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/vmware"
)

// licenceVC is a vCenter with one host, whose licence ends at the time in end (Unix, 0: never).
func licenceVC(t *testing.T, end, asked *int64) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asks := reMethod.FindStringSubmatch(string(b))
		if asks == nil { // no question of the API: its versions are looked up
			http.NotFound(w, r)
			return
		}
		method, out := asks[1], ""
		switch method {
		case "RetrieveServiceContent":
			out = `<returnval><rootFolder type="Folder">group-d1</rootFolder><propertyCollector type="PropertyCollector">pc</propertyCollector><viewManager type="ViewManager">vm</viewManager>` +
				`<about><fullName>VMware vCenter Server 8.0.3</fullName><version>8.0.3</version><apiType>VirtualCenter</apiType><apiVersion>8.0</apiVersion><instanceUuid>vc-1</instanceUuid></about>` +
				`<sessionManager type="SessionManager">sm</sessionManager><licenseManager type="LicenseManager">lm</licenseManager></returnval>`
		case "Login":
			w.Header().Add("Set-Cookie", `vmware_soap_session="s1"; Path=/; HttpOnly; Secure;`)
			out = `<returnval><key>k</key></returnval>`
		case "Logout":
		case "RetrievePropertiesEx", "RetrieveProperties":
			out = `<returnval><objects><obj type="LicenseManager">lm</obj><propSet><name>licenseAssignmentManager</name><val xsi:type="ManagedObjectReference" type="LicenseAssignmentManager">lam</val></propSet></objects></returnval>`
		case "QueryAssignedLicenses":
			atomic.AddInt64(asked, 1)
			date := ""
			if e := atomic.LoadInt64(end); e != 0 {
				date = `<properties><key>expirationDate</key><value xsi:type="xsd:dateTime">` + time.Unix(e, 0).UTC().Format(time.RFC3339) + `</value></properties>`
			}
			out = `<returnval><entityId>host-9</entityId><scope>vc-1</scope><entityDisplayName>esx-1</entityDisplayName><assignedLicense><licenseKey>k</licenseKey><editionKey>e</editionKey><name>vSphere 8</name><total>0</total>` + date + `</assignedLicense></returnval>`
		default:
			http.Error(w, "not in the fake: "+method, 500)
			return
		}
		w.Header().Set("Content-Type", "text/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><soapenv:Envelope xmlns:soapenv="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema"><soapenv:Body><%sResponse xmlns="urn:vim25">%s</%sResponse></soapenv:Body></soapenv:Envelope>`, method, out, method)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The manager asks by itself, and again: once a day while an end is near, so that a
// licence that was renewed ends what is said of it.
func TestLicenceEndIsAskedAgain(t *testing.T) {
	m, _ := testManager(t)
	now := time.Now()
	m.now = func() time.Time { return now }
	end, asked := now.Add(20*24*time.Hour).Unix(), int64(0)
	vc := licenceVC(t, &end, &asked)
	c := &Connection{Name: "vc", Kind: "vsphere", URL: vc.URL, User: "u", Thumbprint: certOf(vc)}
	m.mu.Lock()
	m.Conns["vc"] = c
	m.mu.Unlock()
	tick := func(later time.Duration, want int64) *Licences {
		t.Helper()
		m.mu.Lock()
		now = now.Add(later)
		m.licenceTick()
		m.mu.Unlock()
		for i := 0; i < 200; i++ {
			m.mu.Lock()
			l := c.Licences
			m.mu.Unlock()
			if atomic.LoadInt64(&asked) == want && (want == 0 || l != nil && l.At.Equal(now.UTC())) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := atomic.LoadInt64(&asked); got != want {
			t.Fatalf("asked %d times, want %d", got, want)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return c.Licences
	}
	if tick(0, 0) != nil {
		t.Fatal("asked without a password")
	}
	m.mu.Lock()
	c.password = "pw"
	m.mu.Unlock()
	if l := tick(0, 1); len(l.Ends) != 1 || l.Ends[0].At.Unix() != end || l.Ends[0].Name != "vSphere 8" {
		t.Fatalf("%+v", l)
	}
	atomic.StoreInt64(&end, now.Add(400*24*time.Hour).Unix()) // renewed
	if l := tick(25*time.Hour, 2); l.Ends[0].At.Unix() != end {
		t.Fatalf("the new end was not taken: %+v", l)
	}
	m.mu.Lock()
	now = now.Add(48 * time.Hour)
	m.licenceTick() // far away: once a week is enough
	asks := c.licenceAsk
	m.mu.Unlock()
	if asks.Equal(now) {
		t.Error("asked every day about an end that is a year away")
	}
}

// What is said, and of which machine: of the host it is on, from 60 days before, on Today
// from the machines of the reader's own, and where a source is about to be shut down from
// 30 days before.
func TestLicenceEndIsSaidWhereItMatters(t *testing.T) {
	m, srv := testManager(t)
	now := time.Now()
	day := func(n int) time.Time { return now.Add(time.Duration(n) * 24 * time.Hour).UTC().Truncate(time.Second) }
	machine := func(id, host, state string) *Job {
		n := &Node{ID: "n-" + id, Kind: "agent", Name: id, LastSeen: now, Conn: "vc", JobID: id, Machine: &inventory.Machine{Hostname: id}}
		j := &Job{ID: id, Name: id, SourceNode: n.ID, State: state, SourceAfter: "shutdown", Created: now, Origin: &Origin{Host: host}}
		if state == "done" {
			j.CutSrc = "off"
		}
		m.Nodes[n.ID], m.Jobs[id] = n, j
		return j
	}
	m.mu.Lock()
	c := &Connection{Name: "vc", Kind: "vsphere", URL: "https://192.0.2.10", User: "u"}
	m.Conns["vc"] = c
	near, far, other := machine("near", "esx-1", "synced"), machine("far", "esx-2", "synced"), machine("other", "esx-3", "synced")
	gone := machine("moved", "esx-1", "done")
	all := func(*Job) bool { return true }
	if m.licenceView(near) != nil || len(m.licenceWarnings(all)) != 0 {
		t.Error("said without having read anything")
	}
	c.Licences = &Licences{At: now, Ends: []vmware.LicenceEnd{{Name: "Evaluation Mode", At: day(20), Hosts: []string{"esx-1"}}, {Name: "vSphere 8", At: day(45), Hosts: []string{"esx-2"}}}}
	if v := m.licenceView(near); v == nil || !v.At.Equal(day(20)) || v.Name != "Evaluation Mode" {
		t.Errorf("the machine on that host: %+v", v)
	}
	if m.licenceView(far) != nil || m.licenceView(other) != nil {
		t.Error("said before its cutovers are near, or of a host whose licence has no end")
	}
	w := m.licenceWarnings(all)
	if len(w) != 1 || w[0].Connection != "vc" || !w[0].At.Equal(day(20)) || w[0].Left != 1 || w[0].Back != 1 || strings.Join(w[0].Hosts, ",") != "esx-1" {
		t.Errorf("%+v", w)
	}
	if w := m.licenceWarnings(func(j *Job) bool { return j == far }); len(w) != 1 || !w[0].At.Equal(day(45)) || w[0].Left != 1 {
		t.Errorf("an account that sees the other host's machine only: %+v", w)
	}
	if w := m.licenceWarnings(func(j *Job) bool { return j == other }); len(w) != 0 {
		t.Errorf("an account whose machines it does not meet: %+v", w)
	}
	// A source that no longer exists, or that nobody would start any more, needs no licence.
	delete(m.Jobs, "near")
	delete(m.Jobs, "far")
	if w := m.licenceWarnings(all); len(w) != 1 || w[0].Back != 1 {
		t.Errorf("only a source that is off is left there: %+v", w)
	}
	gone.Origin.Gone = true
	if w := m.licenceWarnings(all); len(w) != 0 {
		t.Errorf("its VM was deleted: %+v", w)
	}
	gone.Origin.Gone, gone.Created = false, day(-40)
	if w := m.licenceWarnings(all); len(w) != 0 {
		t.Errorf("cut over 40 days ago: %+v", w)
	}
	gone.Created = now
	m.Jobs["near"] = near

	// The report: one sentence more about a source that is off.
	note := func(lang string) string {
		return strings.Join(reportCtx{w: reportWords[lang], z: time.UTC}.notes(m.reportOf(gone)), "\n")
	}
	if got := note("en"); !strings.Contains(got, "The VMware licence of its host ends on "+day(20).Format("2006-01-02 15:04")) {
		t.Errorf("the report: %s", got)
	}
	c.Licences.Ends[0].At = day(-1)
	if got := note("en"); !strings.Contains(got, "The VMware licence of its host ended on "+day(-1).Format("2006-01-02 15:04")) {
		t.Errorf("the report after that day: %s", got)
	}
	if got := note("th"); !strings.Contains(got, "ไลเซนส์ VMware ของ host หมดอายุแล้วเมื่อ") {
		t.Errorf("the Thai report: %s", got)
	}
	gone.CutSrc, gone.SourceAfter = "", "keep"
	if got := note("en"); strings.Contains(got, "licence") {
		t.Errorf("a source that runs: %s", got)
	}
	m.mu.Unlock()

	get := func(path string, v interface{}) {
		t.Helper()
		r, _ := http.NewRequest("GET", srv.URL+path, nil)
		r.Header.Set("Authorization", "Bearer "+m.Admin)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	var sum struct{ Licences []licenceWarning }
	var conns struct {
		Connections []struct {
			Ends []vmware.LicenceEnd `json:"licence_ends"`
		}
	}
	var job struct {
		Ends *licenceEndView `json:"licence_ends"`
	}
	get("/api/summary", &sum)
	get("/api/connections", &conns)
	get("/api/jobs/near", &job)
	if len(sum.Licences) != 1 || sum.Licences[0].Left != 1 || len(conns.Connections) != 1 || len(conns.Connections[0].Ends) != 2 || job.Ends == nil || !job.Ends.At.Equal(day(-1)) {
		t.Errorf("the answers: %+v %+v %+v", sum, conns, job.Ends)
	}
}
