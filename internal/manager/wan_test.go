package manager

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Test listeners only on 127.0.0.1:28000-28999.
var nextPort int32 = 28000 + int32(os.Getpid()%16*30) // processes side by side have neighbouring numbers

func localListen(t *testing.T) net.Listener {
	t.Helper()
	for i := 0; i < 1000; i++ {
		p := atomic.AddInt32(&nextPort, 1)
		if p > 28999 {
			atomic.StoreInt32(&nextPort, 28000)
			continue
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			return ln
		}
	}
	t.Fatal("no free port in 28000-28999")
	return nil
}

func freeAddr(t *testing.T) string {
	ln := localListen(t)
	a := ln.Addr().String()
	ln.Close()
	return a
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// wanRig is a manager with its admin listener and public listener on
// 127.0.0.1 and a fake clock.
type wanRig struct {
	m      *Manager
	admin  string // https://127.0.0.1:p
	pub    string // 127.0.0.1:q
	clock  *fakeClock
	client *http.Client
	dist   string
}

func newWANRig(t *testing.T) *wanRig {
	t.Helper()
	dir := t.TempDir()
	dist := filepath.Join(dir, "dist")
	os.MkdirAll(dist, 0o700)
	for _, f := range []string{"hcimig-linux-amd64", "hcimig-linux-amd64-legacy", "hcimig-windows-amd64-legacy.exe", "hcimig-boot.iso"} {
		os.WriteFile(filepath.Join(dist, f), []byte("binary "+f), 0o600)
	}
	m, err := New(Config{DataDir: filepath.Join(dir, "data"), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: dist, LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)}
	m.Tune(Tuning{Now: clk.now, AuthTimeout: 400 * time.Millisecond, HeaderTimeout: 400 * time.Millisecond})
	ln := localListen(t)
	srv := &http.Server{Handler: m.Handler(), TLSConfig: proto.ServerTLS(*m.cert)}
	go srv.Serve(tls.NewListener(ln, srv.TLSConfig))
	t.Cleanup(func() { srv.Close(); m.StopPublic() })
	pub := freeAddr(t)
	if err := m.SetWAN(WANSettings{Enabled: true, PublicAddress: "mgr.example.com:443", Listen: pub}); err != nil {
		t.Fatal(err)
	}
	if m.PublicAddr() == "" {
		t.Fatalf("public listener not running: %v", m.WANView()["error"])
	}
	return &wanRig{m: m, admin: "https://" + ln.Addr().String(), pub: pub, clock: clk, dist: dist,
		client: &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(m.fp), DisableKeepAlives: true}}}
}

func (w *wanRig) do(t *testing.T, base, method, path string, hdr map[string]string, body []byte) (int, http.Header, string) {
	t.Helper()
	req, _ := http.NewRequest(method, base+path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func (w *wanRig) adminDo(t *testing.T, method, path string, body interface{}) (int, map[string]interface{}) {
	t.Helper()
	b, _ := json.Marshal(body)
	if body == nil {
		b = nil
	}
	code, _, s := w.do(t, w.admin, method, path, map[string]string{"Authorization": "Bearer " + w.m.Admin, "X-Hcimig": "1"}, b)
	var out map[string]interface{}
	json.Unmarshal([]byte(s), &out)
	return code, out
}

func regBody(name, mac string) []byte {
	b, _ := json.Marshal(RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{Hostname: name,
		NICs: []inventory.NIC{{Name: "eth0", MAC: mac}}, Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}})
	return b
}

func (w *wanRig) enrolPublic(t *testing.T, cred, name, mac string) (int, map[string]string, http.Header) {
	t.Helper()
	code, h, s := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": cred}, regBody(name, mac))
	var out map[string]string
	json.Unmarshal([]byte(s), &out)
	return code, out, h
}

func TestPublicListenerServesOnlyNodePaths(t *testing.T) {
	w := newWANRig(t)
	base := "https://" + w.pub
	adminHdr := map[string]string{"Authorization": "Bearer " + w.m.Admin, "X-Hcimig": "1", "Cookie": "hcimig_admin=" + w.m.Admin}
	for _, p := range []string{"/", "/index.html", "/app.js", "/api/login", "/api/state", "/api/events", "/api/jobs", "/api/jobs/x/sync", "/api/destinations",
		"/api/nodes/x", "/api/enroll", "/api/connections", "/api/connections/x", "/api/wan", "/api/wan/codes", "/api/bundle", "/dl/site.iso",
		"/dl/hcimig-boot.iso", "/dl/", "/dl/../state.json", "/api/jobs/x/bundle", "/api/jobs/x/trail"} {
		for _, meth := range []string{"GET", "POST"} {
			if code, _, _ := w.do(t, base, meth, p, adminHdr, []byte(`{"token":"`+w.m.Admin+`"}`)); code != 404 {
				t.Errorf("public %s %s: %d, want 404", meth, p, code)
			}
		}
	}
	// The admin listener still has everything.
	if code, _ := w.adminDo(t, "GET", "/api/state", nil); code != 200 {
		t.Fatalf("admin /api/state: %d", code)
	}
	// Downloads a remote install needs.
	if code, h, body := w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel=5.10.0", nil, nil); code != 200 || h.Get("X-Hcimig-File") != "hcimig-linux-amd64" || body != "binary hcimig-linux-amd64" {
		t.Fatalf("public auto download: %d %q %q", code, h.Get("X-Hcimig-File"), body)
	}
	// With the program's checksum, which a self-update checks.
	if code, h, _ := w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel=5.10.0", nil, nil); code != 200 || h.Get(BuildSumHeader) != fmt.Sprintf("%x", sha256.Sum256([]byte("binary hcimig-linux-amd64"))) {
		t.Fatalf("the checksum: %q", h.Get(BuildSumHeader))
	}
	if code, _, _ := w.do(t, base, "GET", "/dl/hcimig-linux-amd64", nil, nil); code != 200 {
		t.Fatalf("public binary download: %d", code)
	}
	// Node paths: the long-lived enrollment secret is refused here ...
	if code, _, _ := w.enrolPublic(t, w.m.Enroll, "web01", "00:11:22:33:44:55"); code != 401 {
		t.Fatalf("enrollment secret on the public listener: %d", code)
	}
	// ... a join code works, and the node API answers.
	jc, _, err := w.m.NewJoinCode("linux", "", 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ := w.enrolPublic(t, jc, "web01", "00:11:22:33:44:55")
	if code != 200 || out["id"] == "" {
		t.Fatalf("enrol with a join code: %d %v", code, out)
	}
	PollWait = 10 * time.Millisecond
	defer func() { PollWait = 20 * time.Second }()
	if code, _, body := w.do(t, base, "POST", "/api/node/poll", map[string]string{"X-Hcimig-Node": out["id"] + ":" + out["secret"]}, []byte(`{}`)); code != 200 {
		t.Fatalf("poll: %d %s", code, body)
	}
	w.m.mu.Lock()
	n := w.m.Nodes[out["id"]]
	wan, jcid := n.WAN, n.JoinCode
	w.m.mu.Unlock()
	if !wan || jcid == "" {
		t.Fatalf("node not marked as remote: wan=%v code=%q", wan, jcid)
	}
	// The serve/sync commands of a remote node carry the public relay.
	w.m.mu.Lock()
	relay := w.m.relayFor(n)
	w.m.mu.Unlock()
	if relay != "https://mgr.example.com:443/api/node/relay#sha256="+w.m.fp {
		t.Fatalf("relay for a remote node: %s", relay)
	}
	// The firewall rule in plain words.
	v := w.m.WANView()
	rule := v["rule"].(map[string]interface{})
	_, port, _ := net.SplitHostPort(w.pub)
	if rule["text"] != "Forward TCP port 443 of mgr.example.com to 127.0.0.1 port "+port || v["connected"] != true {
		t.Fatalf("rule %v connected %v", rule["text"], v["connected"])
	}
}

// Between two networks of one organisation the firewall often changes no addresses: the
// public address is then the manager's own. Nobody forwards a port to it there, so "443
// when none is given" led nowhere, and the page asked to forward a port of the manager to
// the manager.
func TestThePublicAddressIsItsOwn(t *testing.T) {
	m, _ := testManager(t)
	own := ""
	for _, a := range m.lookAddrs() {
		if own == "" && strings.Contains(a, ".") {
			own = a
		}
	}
	if own == "" {
		t.Skip("this machine has no address")
	}
	for in, want := range map[string]struct {
		addr, text string
		own        bool
	}{
		own:                   {own + ":8444", "Let TCP port 8444 through, from those machines to " + own, true},
		own + ":8444":         {own + ":8444", "Let TCP port 8444 through, from those machines to " + own, true},
		own + ":443":          {own + ":443", own + " is this manager itself, and it listens there on port 8444, not on 443: give " + own + ":8444 as the public address", true},
		"203.0.113.7":         {"203.0.113.7:443", "Forward TCP port 443 of 203.0.113.7 to ", false},
		"mgr.example.com":     {"mgr.example.com:443", "Forward TCP port 443 of mgr.example.com to ", false},
		"mgr.example.com:444": {"mgr.example.com:444", "Forward TCP port 444 of mgr.example.com to ", false},
	} {
		if err := m.SetWAN(WANSettings{PublicAddress: in, Listen: ":8444"}); err != nil {
			t.Fatal(err)
		}
		v := m.WANView()
		rule := v["rule"].(map[string]interface{})
		if text, _ := rule["text"].(string); v["public_address"] != want.addr || !strings.HasPrefix(text, want.text) || (rule["own"] == true) != want.own {
			t.Errorf("%s: %v, %v", in, v["public_address"], rule)
		}
		if a, _ := v["own_address"].(string); !strings.HasSuffix(a, ":8444") {
			t.Errorf("its own address: %q", a)
		}
	}
}

func TestJoinCodeOnceExpiredRevoked(t *testing.T) {
	w := newWANRig(t)
	jc, c, _ := w.m.NewJoinCode("linux", "web", 0, 0, false)
	if !c.Expires.Equal(w.clock.now().Add(24*time.Hour)) || c.MaxUses != 1 {
		t.Fatalf("defaults: expires %v uses %d", c.Expires, c.MaxUses)
	}
	if code, _, _ := w.enrolPublic(t, jc, "a1", "00:00:00:00:00:01"); code != 200 {
		t.Fatal("first use refused")
	}
	if code, out, _ := w.enrolPublic(t, jc, "a2", "00:00:00:00:00:02"); code != 401 || !strings.Contains(fmt.Sprint(out), "") {
		t.Fatalf("reuse by another machine: %d", code)
	}
	// Typed by a person: case and dashes do not matter.
	jc2, _, _ := w.m.NewJoinCode("windows", "", 0, 0, false)
	if code, _, _ := w.enrolPublic(t, strings.ToUpper(strings.Replace(jc2, "-", " ", 2)), "b1", "00:00:00:00:00:03"); code != 200 {
		t.Fatalf("normalised code refused: %d", code)
	}
	// Expired.
	jc3, _, _ := w.m.NewJoinCode("linux", "", 1, 0, false)
	w.clock.add(61 * time.Minute)
	if code, _, _ := w.enrolPublic(t, jc3, "c1", "00:00:00:00:00:04"); code != 401 {
		t.Fatalf("expired code: %d", code)
	}
	// Revoked.
	jc4, c4, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	if code, _ := w.adminDo(t, "DELETE", "/api/wan/codes/"+c4.ID, nil); code != 200 {
		t.Fatalf("revoke: %d", code)
	}
	if code, _, _ := w.enrolPublic(t, jc4, "d1", "00:00:00:00:00:05"); code != 401 {
		t.Fatalf("revoked code: %d", code)
	}
	// A collector code lets the same collector rejoin after a restart (it
	// forgot its secret), also after expiry; a different machine never.
	cc, _, _ := w.m.NewJoinCode("collector", "", 1, 1, true)
	col := func(name string) int {
		b, _ := json.Marshal(RegisterReq{Kind: "collector", Name: name, Version: "t"})
		code, _, _ := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": cc}, b)
		return code
	}
	if col("hcimig-collector-ab12") != 200 {
		t.Fatal("collector first enrolment")
	}
	w.clock.add(48 * time.Hour)
	nodeSilentNamed(w.m, "collector", "hcimig-collector-ab12") // it restarted
	if col("hcimig-collector-ab12") != 200 {
		t.Fatal("collector rejoin after restart refused")
	}
	if col("hcimig-collector-evil") != 401 {
		t.Fatal("collector code admitted a second machine")
	}
	// A code may not take over a node enrolled by other means.
	if _, err := w.m.register(&RegisterReq{Kind: "agent", Name: "lan01", Machine: &inventory.Machine{NICs: []inventory.NIC{{MAC: "aa:aa:aa:aa:aa:aa"}}}}, "10.0.0.9"); err != nil {
		t.Fatal(err)
	}
	jc5, _, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	_, out, _ := w.enrolPublic(t, jc5, "lan01", "aa:aa:aa:aa:aa:aa")
	w.m.mu.Lock()
	lan := 0
	for _, n := range w.m.Nodes {
		if n.Name == "lan01" {
			lan++
		}
	}
	w.m.mu.Unlock()
	if lan != 2 || out["id"] == "" {
		t.Fatalf("a join code took over an existing node (%d nodes named lan01)", lan)
	}
	// The console list shows who used what.
	v := w.m.WANView()
	if len(v["codes"].([]map[string]interface{})) < 5 {
		t.Fatalf("codes view: %v", v["codes"])
	}
}

func TestPublicRateLimitAndLockout(t *testing.T) {
	w := newWANRig(t)
	bad := proto.NewJoinCode()
	for i := 1; i <= 5; i++ {
		if code, _, _ := w.enrolPublic(t, bad, "x", "00:00:00:00:00:09"); code != 401 {
			t.Fatalf("failure %d: %d", i, code)
		}
	}
	code, _, h := w.enrolPublic(t, bad, "x", "00:00:00:00:00:09")
	if code != 429 || h.Get("Retry-After") != "2" {
		t.Fatalf("6th failure: %d Retry-After %q", code, h.Get("Retry-After"))
	}
	// Locked: even a good code waits.
	good, _, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	if code, _, _ := w.enrolPublic(t, good, "y", "00:00:00:00:00:0a"); code != 429 {
		t.Fatalf("good code during lockout: %d", code)
	}
	// Exponential: the next failure after the lockout doubles it.
	w.clock.add(3 * time.Second)
	if code, _, h := w.enrolPublic(t, bad, "x", "00:00:00:00:00:09"); code != 429 || h.Get("Retry-After") != "4" {
		t.Fatalf("7th failure: %d %q", code, h.Get("Retry-After"))
	}
	w.clock.add(5 * time.Second)
	if code, _, _ := w.enrolPublic(t, good, "y", "00:00:00:00:00:0a"); code != 200 {
		t.Fatalf("after the lockout: %d", code)
	}
	// Node authentication failures on the node API.
	for i := 0; i < 5; i++ {
		w.do(t, "https://"+w.pub, "POST", "/api/node/poll", map[string]string{"X-Hcimig-Node": "deadbeef00:wrong"}, []byte(`{}`))
	}
	if code, h, _ := w.do(t, "https://"+w.pub, "POST", "/api/node/report", map[string]string{"X-Hcimig-Node": "deadbeef00:wrong"}, []byte(`{}`)); code != 429 || h.Get("Retry-After") == "" {
		t.Fatalf("node-auth lockout: %d", code)
	}
	// Sign-in on the admin listener.
	for i := 0; i < 5; i++ {
		if code, _, _ := w.do(t, w.admin, "POST", "/api/login", nil, []byte(`{"token":"nope-nope-nope"}`)); code != 401 {
			t.Fatalf("login failure %d: %d", i, code)
		}
	}
	if code, _, _ := w.do(t, w.admin, "POST", "/api/login", nil, []byte(`{"token":"nope-nope-nope"}`)); code != 429 {
		t.Fatalf("6th login failure: %d", code)
	}
	if code, h, _ := w.do(t, w.admin, "POST", "/api/login", nil, []byte(`{"token":"`+w.m.Admin+`"}`)); code != 429 || h.Get("Retry-After") == "" {
		t.Fatalf("login lockout: %d", code)
	}
	w.clock.add(time.Minute)
	if code, _, _ := w.do(t, w.admin, "POST", "/api/login", nil, []byte(`{"token":"`+w.m.Admin+`"}`)); code != 200 {
		t.Fatalf("login after lockout: %d", code)
	}
	// Every refusal is an event with the address and reason, never the code.
	evs := w.m.tr.Recent(5000)
	refusals := 0
	for _, e := range evs {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), bad) || strings.Contains(string(b), proto.NormJoinCode(bad)) {
			t.Fatalf("tried code in event: %s", b)
		}
		if e.Step == "wan.refuse" && e.F["remote"] != nil && e.F["reason"] != nil {
			refusals++
		}
	}
	if refusals == 0 {
		t.Fatal("no refusal events")
	}
}

func TestPublicAllowList(t *testing.T) {
	w := newWANRig(t)
	if err := w.m.SetWAN(WANSettings{Enabled: true, PublicAddress: "mgr.example.com", Listen: w.pub, Allow: []string{"192.0.2.0/24"}}); err != nil {
		t.Fatal(err)
	}
	c, err := net.DialTimeout("tcp", w.pub, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(2 * time.Second))
	n, err := c.Read(make([]byte, 1))
	c.Close()
	if n != 0 || err == nil {
		t.Fatal("a connection from outside the allow-list stayed open")
	}
	found := false
	for i := 0; i < 50 && !found; i++ {
		time.Sleep(20 * time.Millisecond)
		for _, e := range w.m.tr.Recent(500) {
			found = found || e.Step == "wan.refuse" && e.F["reason"] == "not-allowed"
		}
	}
	if !found {
		t.Fatal("no not-allowed event")
	}
	if err := w.m.SetWAN(WANSettings{Enabled: true, PublicAddress: "mgr.example.com", Listen: w.pub, Allow: []string{"127.0.0.1"}}); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := w.do(t, "https://"+w.pub, "GET", "/dl/hcimig-linux-amd64", nil, nil); code != 200 {
		t.Fatalf("allowed address: %d", code)
	}
	if err := w.m.SetWAN(WANSettings{Enabled: true, PublicAddress: "mgr.example.com", Listen: w.pub, Allow: []string{"not-a-net"}}); err == nil {
		t.Fatal("bad allow-list accepted")
	}
	// Switching off stops the listener at run time.
	w.m.SetWAN(WANSettings{Enabled: false, PublicAddress: "mgr.example.com", Listen: w.pub})
	if w.m.PublicAddr() != "" {
		t.Fatal("still listening when switched off")
	}
	if _, err := net.DialTimeout("tcp", w.pub, time.Second); err == nil {
		t.Fatal("port still open")
	}
}

func TestRelayUpgradeAndTimeouts(t *testing.T) {
	w := newWANRig(t)
	// A TLS connection that never sends a request is closed after the
	// header timeout (400 ms here; 10 s in production).
	c, err := tls.Dial("tcp", w.pub, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("idle unauthenticated connection: err %v after %s", err, time.Since(start))
	}
	c.Close()
	// A raw TCP connection that never starts TLS: same.
	rc, _ := net.Dial("tcp", w.pub)
	start = time.Now()
	rc.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := rc.Read(make([]byte, 1)); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("silent TCP connection: err %v after %s", err, time.Since(start))
	}
	rc.Close()
	// Upgrade without a node credential: 401, nothing hijacked.
	d := &proto.Dialer{Node: func() string { return "nobody:nothing" }}
	if _, _, err := d.Dial("https://"+w.pub+"/api/node/relay#sha256="+w.m.fp, 2*time.Second); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("unauthenticated upgrade: %v", err)
	}
	// Wrong pin: refused before anything is sent.
	if _, _, err := d.Dial("https://"+w.pub+"/api/node/relay#sha256="+strings.Repeat("ab", 32), 2*time.Second); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("wrong fingerprint: %v", err)
	}
	// An authenticated node that upgrades but never does the relay handshake
	// is dropped after the auth timeout.
	n, err := w.m.register(&RegisterReq{Kind: "receiver", Name: "vm1", MACs: []string{"52:54:00:00:00:01"}}, "x")
	if err != nil {
		t.Fatal(err)
	}
	d = &proto.Dialer{Node: func() string { return n.ID + ":" + n.Secret }}
	uc, fp, err := d.Dial("https://"+w.pub+"/api/node/relay#sha256="+w.m.fp, 2*time.Second)
	if err != nil || fp != w.m.fp {
		t.Fatalf("upgrade: %v", err)
	}
	start = time.Now()
	uc.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := uc.Read(make([]byte, 1)); err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("silent upgraded connection: err %v after %s", err, time.Since(start))
	}
	uc.Close()
}

func TestPublicBodyLimits(t *testing.T) {
	w := newWANRig(t)
	jc, _, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	big := []byte(`{"kind":"agent","name":"` + strings.Repeat("x", 2<<20) + `"}`)
	// Refused: 400, or the connection is cut before the rest is read.
	req, _ := http.NewRequest("POST", "https://"+w.pub+"/api/node/register", bytes.NewReader(big))
	req.Header.Set("X-Hcimig-Enroll", jc)
	if resp, err := w.client.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("2 MiB registration: %d", resp.StatusCode)
		}
	}
	// The code was not consumed by the refused request.
	if code, _, _ := w.enrolPublic(t, jc, "ok1", "00:00:00:00:01:01"); code != 200 {
		t.Fatalf("code consumed by a refused request: %d", code)
	}
	n, _ := w.m.register(&RegisterReq{Kind: "agent", Name: "z", Machine: &inventory.Machine{}}, "x")
	huge := bytes.Repeat([]byte("a"), 9<<20)
	req, _ = http.NewRequest("POST", "https://"+w.pub+"/api/node/logs", bytes.NewReader(huge))
	req.Header.Set("X-Hcimig-Node", n.ID+":"+n.Secret)
	if resp, err := w.client.Do(req); err == nil {
		resp.Body.Close()
		if resp.StatusCode != 413 && resp.StatusCode != 400 {
			t.Fatalf("9 MiB log batch: %d", resp.StatusCode)
		}
	}
	// Header size limit.
	code, _, _ := w.do(t, "https://"+w.pub, "GET", "/dl/hcimig-linux-amd64", map[string]string{"X-Big": strings.Repeat("y", 64<<10)}, nil)
	if code != 431 {
		t.Fatalf("64 KiB header: %d", code)
	}
}

func TestChildCodesForCollectorReaders(t *testing.T) {
	w := newWANRig(t)
	cc, _, _ := w.m.NewJoinCode("collector", "", 0, 0, true)
	b, _ := json.Marshal(RegisterReq{Kind: "collector", Name: "hcimig-collector-x1", Version: "t"})
	_, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": cc}, b)
	var col map[string]string
	json.Unmarshal([]byte(s), &col)
	auth := map[string]string{"X-Hcimig-Node": col["id"] + ":" + col["secret"]}
	code, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/child-code", auth, []byte(`{"vm":"vm-42"}`))
	var cr map[string]string
	json.Unmarshal([]byte(s), &cr)
	if code != 200 || !proto.IsJoinCode(cr["code"]) {
		t.Fatalf("child code: %d %s", code, s)
	}
	child := func(code, via, name, mac string) int {
		rb, _ := json.Marshal(RegisterReq{Kind: "agent", Name: name, Via: via, Machine: &inventory.Machine{NICs: []inventory.NIC{{MAC: mac}}}})
		c, _, _ := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": code}, rb)
		return c
	}
	if child(cr["code"], "someone-else", "web01", "00:50:56:00:00:01") != 401 {
		t.Fatal("child code accepted for another collector's reader")
	}
	if child(cr["code"], "hcimig-collector-x1", "web01", "00:50:56:00:00:01") != 200 {
		t.Fatal("child code refused")
	}
	if child(cr["code"], "hcimig-collector-x1", "web02", "00:50:56:00:00:02") != 401 {
		t.Fatal("child code used twice")
	}
	// Bounded for one VM: a reader that ends at every try. The others go on.
	n := 0
	for i := 0; i < childPerVM+5; i++ {
		if c, _, _ := w.do(t, "https://"+w.pub, "POST", "/api/node/child-code", auth, []byte(`{"vm":"v"}`)); c == 200 {
			n++
		}
	}
	if n != childPerVM {
		t.Fatalf("%d child codes issued for one VM, want %d", n, childPerVM)
	}
	if c, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/child-code", auth, []byte(`{"vm":"vm-43"}`)); c != 200 {
		t.Fatalf("a VM whose reader never ran is refused because of another one: %d %s", c, s)
	}
	// An agent cannot ask.
	jc, _, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	_, out, _ := w.enrolPublic(t, jc, "plain", "00:00:00:00:02:02")
	if c, _, _ := w.do(t, "https://"+w.pub, "POST", "/api/node/child-code", map[string]string{"X-Hcimig-Node": out["id"] + ":" + out["secret"]}, nil); c == 200 {
		t.Fatal("an agent got a child code")
	}
	// Child codes are not in the console list.
	for _, c := range w.m.WANView()["codes"].([]map[string]interface{}) {
		if c["for"] == "child" {
			t.Fatal("child code listed")
		}
	}
}

// A Hyper-V host starts again after its own update: every reader needs a code at
// once, twice within the hour when it is updated again, and the readers of VMs that
// were deleted on the host ask for one at every try.
func TestEveryReaderOfAHostComesBackAfterItsUpdate(t *testing.T) {
	m, _ := testManager(t)
	now := time.Date(2026, 12, 25, 9, 24, 0, 0, time.UTC)
	m.now = func() time.Time { return now }
	hv := &Node{ID: "hv", Name: "hv01", Kind: "hyperv-host", LastSeen: now}
	m.Nodes["hv"] = hv
	for restart := 0; restart < 2; restart++ {
		for gone := 0; gone < 12; gone++ {
			for try := 0; try < 7; try++ { // the first ten minutes: 5, 10, 20, 40, 80, 160, 300 s
				m.childCode(hv, fmt.Sprint("deleted-", gone))
			}
		}
		for k := 0; k < 300; k++ {
			if _, _, err := m.childCode(hv, fmt.Sprint("vm-", k)); err != nil {
				t.Fatalf("restart %d, reader %d of 300: %v", restart, k, err)
			}
		}
		now = now.Add(20 * time.Minute)
	}
	// Bounded all the same, whatever names a host makes up, and for an hour only.
	n := 0
	for k := 0; k < 2*childPerHour; k++ {
		if _, _, err := m.childCode(hv, fmt.Sprint("made-up-", k)); err != nil {
			break
		}
		n++
	}
	if n == 0 || n >= childPerHour {
		t.Fatalf("%d more codes in the same hour", n)
	}
	now = now.Add(time.Hour)
	if _, _, err := m.childCode(hv, "deleted-0"); err != nil {
		t.Fatalf("an hour later: %v", err)
	}
}

// The Hyper-V host agent as a service (cmd/hcimig/hosttask.go) proves
// itself with its node file only: it registers again with its own id and
// secret and no code ("node-file" stands where a code would be), and asks
// for a one-time code for each reader as a host that enrolled with its
// join code does. A wrong secret enrols nothing. The command to remove it
// by hand is its own.
func TestHypervHostServiceWithItsNodeFileOnly(t *testing.T) {
	w := newWANRig(t)
	hc, _, _ := w.m.NewJoinCode("hyperv", "", 0, 0, true)
	b, _ := json.Marshal(RegisterReq{Kind: "hyperv-host", Name: "HV-S", Version: "t"})
	code, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": hc}, b)
	var inst map[string]string
	json.Unmarshal([]byte(s), &inst)
	if code != 200 || inst["id"] == "" {
		t.Fatalf("installer: %d %s", code, s)
	}
	files := &inventory.AgentFiles{OS: "windows", Program: `C:\Program Files\hcimig\hcimig.exe`, Tasks: []string{HostAgentTask},
		Files: []string{`C:\ProgramData\hcimig\hyperv-host.json`}, Spool: `C:\Windows\System32\config\systemprofile\AppData\Local\hcimig\log-spool-1`}
	svc := func(secret string) (int, map[string]string) {
		b, _ := json.Marshal(RegisterReq{Kind: "hyperv-host", Name: "HV-S", Version: "t", ID: inst["id"], Secret: secret, Service: true, AgentFiles: files})
		// As the program sends it (mgrClient.post): the id and secret in
		// the header as well.
		code, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": "node-file", "X-Hcimig-Node": inst["id"] + ":" + secret}, b)
		var out map[string]string
		json.Unmarshal([]byte(s), &out)
		return code, out
	}
	if code, out := svc("wrong"); code == 200 {
		t.Fatalf("a wrong secret registered the host service: %v", out)
	}
	code, out := svc(inst["secret"])
	if code != 200 || out["id"] != inst["id"] || out["secret"] != inst["secret"] {
		t.Fatalf("service: %d %v", code, out)
	}
	w.m.mu.Lock()
	n := w.m.Nodes[inst["id"]]
	seen := n != nil && n.Service && n.AgentFiles != nil && len(n.AgentFiles.Files) == 1
	w.m.mu.Unlock()
	if !seen {
		t.Fatalf("the host service is not recorded as the service with its files: %+v", n)
	}
	auth := map[string]string{"X-Hcimig-Node": inst["id"] + ":" + inst["secret"]}
	code, _, s = w.do(t, "https://"+w.pub, "POST", "/api/node/child-code", auth, []byte(`{"vm":"6f1c2a1e-0d6b-4d1e-9a51-1f2e3d4c5b6a"}`))
	var cr map[string]string
	json.Unmarshal([]byte(s), &cr)
	if code != 200 || !proto.IsJoinCode(cr["code"]) {
		t.Fatalf("reader code: %d %s", code, s)
	}
	rb, _ := json.Marshal(RegisterReq{Kind: "agent", Name: "erp-hv", Via: "HV-S", Machine: &inventory.Machine{NICs: []inventory.NIC{{MAC: "00:15:5d:00:00:09"}}}})
	if c, _, s := w.do(t, "https://"+w.pub, "POST", "/api/node/register", map[string]string{"X-Hcimig-Enroll": cr["code"]}, rb); c != 200 {
		t.Fatalf("the reader did not enrol with its code: %d %s", c, s)
	}
	if got := ManualCommand(files); got != `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` {
		t.Fatalf("manual command %q", got)
	}
}

func TestWANSecretsNowhere(t *testing.T) {
	w := newWANRig(t)
	code, out := w.adminDo(t, "POST", "/api/wan/codes", map[string]interface{}{"for": "linux"})
	if code != 200 {
		t.Fatalf("create code: %d %v", code, out)
	}
	jc := out["code"].(string)
	if lin := out["linux"].(string); !strings.Contains(lin, jc) || !strings.Contains(lin, "k='sha256//") || strings.Count(lin, `--pinnedpubkey "$k"`) != 2 || !strings.Contains(lin, "https://mgr.example.com:443/dl/auto?os=linux") {
		t.Fatalf("remote linux command: %s", lin)
	}
	if lin := out["linux_old"].(string); !strings.Contains(lin, jc) || !strings.Contains(lin, "--pinnedpubkey && p='sha256//") ||
		!strings.Contains(lin, "wget -q --no-check-certificate") || !strings.Contains(lin, "sha256sum hcimig | grep -Eq") ||
		!strings.Contains(lin, "https://mgr.example.com:443/dl/auto?os=linux") {
		t.Fatalf("remote linux command for older systems: %s", lin)
	}
	if !strings.Contains(out["hyperv"].(string), strings.ToUpper(w.m.fp)) {
		t.Fatalf("hyperv command does not pin the certificate: %v", out["hyperv"])
	}
	_, nd, _ := w.enrolPublic(t, jc, "s1", "00:00:00:00:03:03")
	w.m.tr.Infof("something with %s in it", jc) // even if logged by mistake
	w.m.mu.Lock()
	w.m.save()
	w.m.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	secrets := []string{jc, proto.NormJoinCode(jc), nd["secret"]}
	w.m.Flush()
	st := stateBytes(t, w.m.cfg.DataDir)
	if strings.Contains(string(st), jc) || strings.Contains(string(st), proto.NormJoinCode(jc)) {
		t.Fatal("join code in state.json")
	}
	if !strings.Contains(string(st), proto.HashJoinCode(jc)) {
		t.Fatal("hash not stored")
	}
	filepath.Walk(filepath.Join(w.m.cfg.DataDir, "logs"), func(p string, fi os.FileInfo, err error) error {
		if fi == nil || fi.IsDir() {
			return nil
		}
		b, _ := os.ReadFile(p)
		for _, s := range secrets {
			if s != "" && bytes.Contains(b, []byte(s)) {
				t.Errorf("secret in %s", p)
			}
		}
		return nil
	})
	for _, e := range w.m.tr.Recent(5000) {
		b, _ := json.Marshal(e)
		for _, s := range secrets {
			if s != "" && bytes.Contains(b, []byte(s)) {
				t.Errorf("secret in event %s", b)
			}
		}
	}
	// The manager bundle.
	files := w.managerBundle(t)
	for name, b := range files {
		for _, s := range append(secrets, w.m.Admin, w.m.Enroll) {
			if s != "" && bytes.Contains(b, []byte(s)) {
				t.Errorf("secret in bundle file %s", name)
			}
		}
	}
}

func (w *wanRig) managerBundle(t *testing.T) map[string][]byte {
	t.Helper()
	req, _ := http.NewRequest("GET", w.admin+"/api/bundle", nil)
	req.Header.Set("Authorization", "Bearer "+w.m.Admin)
	resp, err := w.client.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("bundle: %v %v", err, resp)
	}
	defer resp.Body.Close()
	if cd := resp.Header.Get("Content-Disposition"); !strings.Contains(cd, "hcimig-manager-") {
		t.Fatalf("file name: %s", cd)
	}
	zr, err := gzip.NewReader(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		b, _ := io.ReadAll(tr)
		out[filepath.Base(h.Name)] = b
	}
	return out
}

func TestManagerBundle(t *testing.T) {
	w := newWANRig(t)
	// Refused without admin, on both listeners.
	if code, _, _ := w.do(t, w.admin, "GET", "/api/bundle", nil, nil); code != 401 {
		t.Fatalf("without admin: %d", code)
	}
	// Seeded secrets: a node secret, a platform password, a proxy URL with a
	// password, a join code.
	n, _ := w.m.register(&RegisterReq{Kind: "agent", Name: "src1", Machine: &inventory.Machine{}}, "10.1.1.1")
	pw := "Pl4tform-pw-123456"
	trace.Secret(pw)
	w.m.tr.Event(trace.Warn, "api.hci", "sign-in failed with password="+pw, nil)
	w.m.tr.Infof("proxy http://user:ProxyPw-9876543@proxy:3128 refused")
	jc, _, _ := w.m.NewJoinCode("linux", "", 0, 0, false)
	w.m.tr.Infof("node %s logged %s", n.ID, n.Secret)
	w.m.store.append(&trace.Event{NodeID: n.ID, Node: "src1", Role: "source", Level: trace.Info, Msg: "node event " + n.Secret, RT: time.Now(), T: time.Now(), Seq: 1})
	time.Sleep(500 * time.Millisecond)
	files := w.managerBundle(t)
	for _, f := range []string{"README.txt", "manager.jsonl", "state.json", "versions.txt"} {
		if len(files[f]) == 0 {
			t.Errorf("bundle lacks %s", f)
		}
	}
	nodeFile := false
	for name := range files {
		nodeFile = nodeFile || strings.HasPrefix(name, "node-")
	}
	if !nodeFile {
		t.Errorf("no node-*.jsonl in %v", keys(files))
	}
	if !strings.Contains(string(files["README.txt"]), "no passwords") && !strings.Contains(string(files["README.txt"]), "not\ncontain passwords") && !strings.Contains(string(files["README.txt"]), "does\nnot contain passwords") {
		t.Errorf("README: %s", files["README.txt"])
	}
	var st map[string]interface{}
	if err := json.Unmarshal(files["state.json"], &st); err != nil {
		t.Fatalf("state.json: %v", err)
	}
	for _, k := range []string{"nodes", "jobs", "destinations", "connections", "wan"} {
		if _, ok := st[k]; !ok {
			t.Errorf("state.json lacks %s", k)
		}
	}
	for name, b := range files {
		for _, s := range []string{pw, "ProxyPw-9876543", jc, proto.NormJoinCode(jc), n.Secret, w.m.Admin, w.m.Enroll} {
			if bytes.Contains(b, []byte(s)) {
				t.Errorf("secret %q... in %s", s[:4], name)
			}
		}
	}
}

func keys(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestPickBuildTable(t *testing.T) {
	cases := []struct{ os, arch, ver, want string }{
		{"linux", "x86_64", "5.15.0-91-generic", "hcimig-linux-amd64"},
		{"linux", "x86_64", "3.2.0", "hcimig-linux-amd64"},
		{"linux", "x86_64", "3.10.0-1160.el7.x86_64", "hcimig-linux-amd64"},
		{"linux", "x86_64", "2.6.32-754.el6.x86_64", "hcimig-linux-amd64-legacy"},
		{"linux", "x86_64", "3.1.10", "hcimig-linux-amd64-legacy"},
		{"linux", "x86_64", "", "hcimig-linux-amd64-legacy"},
		{"linux", "x86_64", "garbage", "hcimig-linux-amd64-legacy"},
		{"Linux", "AMD64", "6.1", "hcimig-linux-amd64"},
		{"linux", "i686", "2.6.32-71.el6.i686", "hcimig-linux-386-legacy"},
		{"linux", "i386", "5.0", "hcimig-linux-386-legacy"},
		{"linux", "i486", "", "hcimig-linux-386-legacy"},
		{"linux", "i586", "", "hcimig-linux-386-legacy"},
		{"linux", "aarch64", "5.4", "hcimig-linux-arm64"},
		{"linux", "arm64", "", "hcimig-linux-arm64"},
		{"windows", "AMD64", "10.0.17763", "hcimig-windows-amd64.exe"},
		{"windows", "AMD64", "10.0.20348.0", "hcimig-windows-amd64.exe"},
		{"windows", "AMD64", "6.3.9600", "hcimig-windows-amd64-legacy.exe"},
		{"windows", "AMD64", "6.1.7601", "hcimig-windows-amd64-legacy.exe"},
		{"windows", "AMD64", "", "hcimig-windows-amd64-legacy.exe"},
		{"windows", "x86", "6.1.7601", "hcimig-windows-386-legacy.exe"},
		{"windows", "x86", "10.0.19045", "hcimig-windows-386-legacy.exe"},
	}
	for _, c := range cases {
		got, _, err := pickBuild(c.os, c.arch, c.ver)
		if err != nil || got != c.want {
			t.Errorf("%s/%s/%s: %q %v, want %q", c.os, c.arch, c.ver, got, err, c.want)
		}
	}
	// Older than the agent can run on (the legacy build stops at start on
	// 2.6.18: lab, CentOS 5.4): no build, and words that say what to do.
	for _, c := range [][2]string{{"i686", "2.6.18"}, {"x86_64", "2.6.18-164.el5"}, {"i686", "2.4.21-50.EL"}, {"x86_64", "2.6.31.14"}} {
		if f, _, err := pickBuild("linux", c[0], c[1]); err == nil || !strings.Contains(err.Error(), "boot image") {
			t.Errorf("linux/%s/%s: %q %v, want no build and the way of the boot image", c[0], c[1], f, err)
		}
	}
	for _, c := range [][2]string{{"linux", "mips"}, {"freebsd", "x86_64"}, {"", ""}, {"windows", "ARM64"}, {"linux", "x86_64; rm -rf /"}, {"<script>", "x"}} {
		if f, _, err := pickBuild(c[0], c[1], "5.0"); err == nil {
			t.Errorf("%q/%q accepted: %s", c[0], c[1], f)
		} else if !strings.Contains(err.Error(), "builds exist for linux/amd64") {
			t.Errorf("error does not say what exists: %v", err)
		}
	}
	// Every row is covered above.
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.want] = true
	}
	for _, r := range buildTable {
		if !seen[r.File] || (r.Legacy != "" && !seen[r.Legacy]) {
			t.Errorf("row %s/%s not covered", r.OS, r.Arch)
		}
	}
}

func TestAutoDownloadBothListeners(t *testing.T) {
	w := newWANRig(t)
	for _, base := range []string{w.admin, "https://" + w.pub} {
		code, h, body := w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel=2.6.32-754.el6.x86_64", nil, nil)
		if code != 200 || h.Get("X-Hcimig-File") != "hcimig-linux-amd64-legacy" || body != "binary hcimig-linux-amd64-legacy" {
			t.Fatalf("%s legacy kernel: %d %q", base, code, h.Get("X-Hcimig-File"))
		}
		// windows-amd64.exe is missing in this dist: the legacy build is served.
		code, h, _ = w.do(t, base, "GET", "/dl/auto?os=windows&arch=AMD64&ver=10.0.17763", nil, nil)
		if code != 200 || h.Get("X-Hcimig-File") != "hcimig-windows-amd64-legacy.exe" {
			t.Fatalf("%s fallback: %d %q", base, code, h.Get("X-Hcimig-File"))
		}
		code, h, body = w.do(t, base, "GET", "/dl/auto?os=linux&arch=sparc64", nil, nil)
		if code != 404 || strings.Count(strings.TrimSpace(body), "\n") != 0 || !strings.Contains(body, "sparc64") || !strings.HasPrefix(h.Get("Content-Type"), "text/plain") {
			t.Fatalf("%s unsupported: %d %q", base, code, body)
		}
		code, _, body = w.do(t, base, "GET", "/dl/auto?os=linux&arch=aarch64&kernel=5.4", nil, nil)
		if code != 404 || !strings.Contains(body, "not in the manager's dist folder") {
			t.Fatalf("%s missing file: %d %q", base, code, body)
		}
		// A kernel the agent cannot run on gets words, not a program that
		// stops at start (seen on CentOS 5.4 with the legacy build).
		for _, k := range []string{"2.6.18-164.el5", "2.4.21-50.EL", "2.6.31"} {
			code, _, body = w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel="+k, nil, nil)
			if code != 404 || !strings.Contains(body, "older than the agent can run on") || !strings.Contains(body, "boot image") || strings.Count(strings.TrimSpace(body), "\n") != 0 {
				t.Fatalf("%s kernel %s: %d %q", base, k, code, body)
			}
		}
	}
	fallback := false
	for _, e := range w.m.tr.Recent(500) {
		fallback = fallback || e.Step == "download" && e.F["fallback"] == true
	}
	if !fallback {
		t.Fatal("fallback not in the trail")
	}
	// The commands need no editing.
	code, out := w.adminDo(t, "GET", "/api/enroll", nil)
	if code != 200 {
		t.Fatal(code)
	}
	for _, k := range []string{"linux", "windows", "hyperv", "linux_old", "windows_old", "hyperv_old"} {
		c := out[k].(string)
		if strings.Contains(c, "legacy") || strings.Contains(c, "\n") || !strings.Contains(c, "/dl/auto?os=") {
			t.Errorf("%s command: %s", k, c)
		}
	}
	if !strings.HasSuffix(out["linux"].(string), " || rm -f hcimig-agent; (exit $r)") || out["windows"] != out["windows_old"] || // no current Windows build in this dist
		!strings.HasSuffix(out["linux_old"].(string), "|| rm -f hcimig; (exit $r)") || !strings.Contains(out["windows_old"].(string), `Remove-Item .\hcimig.exe`) ||
		strings.Contains(fmt.Sprint(out["run_linux"]), "rm -f") || strings.Contains(fmt.Sprint(out["run_windows"]), "Remove-Item") {
		t.Errorf("the downloaded file is removed after an install, and only by the whole command: %v / %v", out["linux"], out["windows"])
	}
	if !strings.Contains(out["linux"].(string), "$(uname -m)") || !strings.Contains(out["windows"].(string), "SecurityProtocol=3072") {
		t.Errorf("commands: %v / %v", out["linux"], out["windows"])
	}
	// The everyday ones stay short (the owner, 2026-12-15).
	if n := len(out["linux"].(string)); n > 860 {
		t.Errorf("linux: %d characters: %s", n, out["linux"])
	}
	if dl, _ := out["downloads"].([]interface{}); len(dl) != 7 {
		t.Errorf("downloads: %v", out["downloads"])
	}
}

func TestNetworkFailureClassification(t *testing.T) {
	network := []string{
		"giving up after 21 attempts: read tcp 10.0.0.5:5000->1.2.3.4:443: read: connection reset by peer",
		"disk 0 (sda): connection closed by the receiver",
		"cannot reach the destination VM at 10.0.0.9:7443 and the relay: dial tcp: i/o timeout",
		"the source stopped reporting during the copy: check that it is on and that hcimig still runs on it (what was copied is kept)",
		"the reader of this VM stopped reporting during the copy (what was copied is kept)",
		"giving up after 1 attempts: the manager refused the relay at mgr:443: 502 Bad Gateway",
		"giving up after 3 attempts: proxy http://proxy:3128: dial tcp: connection refused",
		"waiting for the destination to accept the disks: unexpected EOF",
		"the source or the new VM is not reporting in (connection lost): the source is not reporting in: check that it is on and that hcimig runs on it, then try again",
		// The new VM was restarted and is not taken back yet (the lab, 2026-12-15).
		"handshake with 10.0.0.4:7443: handshake refused: unknown job",
		// The platform that a VM is read from restarts its services, or cannot
		// be reached, right when the copy wants its snapshot.
		"vmware: creating snapshot \"hcimig-20261224-220000\": CreateSnapshot_Task: Post \"https://192.0.2.7/sdk\": dial tcp 192.0.2.7:443: connect: connection refused",
		"nutanix: creating snapshot \"hcimig-20261224-220000\" of VM \"db01\": giving up after 4 attempts: dial tcp 192.0.2.8:9440: i/o timeout",
		"taking the snapshot hcimig-m0a1b2c3d-20261224-220000: SCP did not answer POST /janus/20180725/servers/4f1c/snapshots: dial tcp 192.0.2.5:4430: connect: connection refused",
		"the final copy did not begin: not known whether the source went off when it was told to shut down (SCP did not answer POST /janus/20180725/servers/4f1c/stop: HTTP 502), and its platform does not say (SCP did not answer GET /janus/20220725/servers/4f1c: HTTP 502)",
		"VM db01, disk ide1: SCP did not answer POST /janus/20180725/backup-resources/disk-resources: HTTP 502 an answer that is not SCP's JSON (<html><h1>502 Bad Gateway</h1></html>): is the address that of SCP's console?",
	}
	hard := []string{
		"handshake with mgr:443: handshake: the other end does not know the token (wrong token, wrong job, or the connection is being intercepted)",
		"disk 0 (sda): the receiver reported 3 write errors: input/output error",
		"waiting for the destination to accept the disks: receiver: no destination disk is large enough for source disk 0 (sda, 100 bytes)",
		"source disk 0 is 107374182400 bytes, destination /dev/sda is only 1073741824",
		"giving up after 1 attempts: waiting for the destination to accept the disks: receiver: " + transfer.OtherSectors + ": source disk PhysicalDrive1 has sectors of 4096 bytes",
		"vSphere: creating the snapshot failed: InvalidPowerState",
		"taking the snapshot hcimig-m0a1b2c3d-20261224-220000: SCP refused POST /janus/20180725/servers/4f1c/snapshots: the operation timed out (HTTP 500, code 1)",
		// The lab, 2026-12-10: a refused disk set, wrapped by an older
		// reader's 21 attempts, was scheduled as "connection lost (1 of 5)".
		"giving up after 21 attempts in a row that brought nothing new: " + transfer.DiskSetChanged + " (new: Hard disk 2). Earlier: Hard disk 1 (60.0 GiB). Now: Hard disk 1 (60.0 GiB), Hard disk 2 (1.0 GiB). Nothing was copied this time",
		"giving up after 3 attempts: receiver: sender speaks protocol 9, receiver speaks protocol 10",
		"",
	}
	for _, s := range network {
		if !networkFailure(s) {
			t.Errorf("not network: %s", s)
		}
	}
	for _, s := range hard {
		if networkFailure(s) {
			t.Errorf("network: %s", s)
		}
	}
}

// retryRig: a job with an online source and receiver, the fake clock.
func retryRig(t *testing.T) (*Manager, *Job, *Node, *fakeClock) {
	m, _ := testManager(t)
	clk := &fakeClock{t: time.Now()}
	m.Tune(Tuning{Now: clk.now})
	src := addAgent(t, m, "web01", "00:11:22:33:44:55")
	j := addJob(t, m, src)
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm1", MACs: []string{"52:54:00:00:00:01"}, DiskMB: []int64{1 << 20}}, "10.0.0.9")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.State, j.VM = "provisioned", nil
	m.bind(j, rcv)
	m.mu.Unlock()
	return m, j, src, clk
}

func lastCmd(m *Manager, n *Node) Command {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(n.queue) == 0 {
		return Command{}
	}
	return n.queue[len(n.queue)-1]
}

// "Stop retrying": whatever the copy stopped for, nothing is tried again, and the machine's
// line no longer names a time for it.
func TestStopRetryingChangesTheLine(t *testing.T) {
	for what, errText := range map[string]string{
		"the connection was lost":  "connection reset by peer",
		"its reader was ended":     collector.KilledWords + " (connection lost)",
		"its reader was starting":  notBegunWords,
		"at an earlier copy still": transfer.NotOrdered(1).Error(),
		"another program at work":  transfer.HeldText + ": \"BACKUP\"",
	} {
		t.Run(what, func(t *testing.T) {
			m, j, _, _ := retryRig(t)
			if err := m.Action(j.ID, "sync", ""); err != nil {
				t.Fatal(err)
			}
			m.mu.Lock()
			m.passDone(j, nil, errText)
			was, at := j.Detail, j.RetryAt
			m.mu.Unlock()
			if at == nil || !strings.Contains(was, "trying again at "+clockAt(*at)) {
				t.Fatalf("the case: it is tried again: %v, %q", at, was)
			}
			if err := m.Action(j.ID, "stop-retry", ""); err != nil {
				t.Fatal(err)
			}
			if j.RetryAt != nil || j.Detail != retryEnded {
				t.Errorf("before %q, after %q, next try at %v", was, j.Detail, j.RetryAt)
			}
		})
	}
}

// The same for a copy the manager's restart had broken off: whatever ends that try, the
// line does not name its time any more (the lab, 2026-12-27: "it goes on by itself at 01:17"
// long after a person had chosen "stop").
func TestStopEndsTheTryAfterARestart(t *testing.T) {
	for _, action := range []string{"stop", "stop-retry"} {
		m, j, _, _ := retryRig(t)
		m.mu.Lock()
		j.State, j.PassNo, j.FailedStep = "syncing", 1, ""
		m.save()
		m.mu.Unlock()
		m.Flush()
		m, err := New(m.cfg)
		if err != nil {
			t.Fatal(err)
		}
		j = m.Jobs[j.ID]
		if j.RetryAt == nil || !strings.HasPrefix(j.Detail, restartedOn) {
			t.Fatalf("the case: it goes on by itself: %v, %q", j.RetryAt, j.Detail)
		}
		if err := m.Action(j.ID, action, ""); err != nil {
			t.Fatal(err)
		}
		if j.RetryAt != nil || j.Detail != retryEnded {
			t.Errorf("%s: %q, next try at %v", action, j.Detail, j.RetryAt)
		}
		m.Flush() // before its folder is removed
	}
}

// The try was due, and waits for its source, which still ends an earlier copy. "Stop
// retrying" ends that too: nothing starts when the source is free.
func TestStopRetryingEndsATryThatWaits(t *testing.T) {
	m, j, src, clk := retryRig(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.passDone(j, nil, "connection reset by peer")
	clk.add(2 * time.Minute)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	src.ending = &srcEnding{job: j.ID, pass: j.PassNo, since: clk.now(), asked: clk.now()}
	m.runRetry(j)
	if j.State != "failed" || j.RetryAt == nil || !copyStands(j) || !strings.Contains(j.Detail, "this copy starts by itself") {
		t.Fatalf("the case: a due try that waits: %s, %v, %q", j.State, j.RetryAt, j.Detail)
	}
	m.mu.Unlock()
	if err := m.Action(j.ID, "stop-retry", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if copyStands(j) || j.Detail != retryEnded {
		t.Errorf("it still waits: %q", j.Detail)
	}
	src.ending = nil
	if m.sourceWaitTick(); j.State != "failed" {
		t.Errorf("a copy started after Stop retrying: %s", j.State)
	}
}

func TestAutomaticRetryRules(t *testing.T) {
	m, j, src, clk := retryRig(t)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	pass := lastCmd(m, src).Pass
	m.mu.Lock()
	m.passDone(j, nil, "giving up after 21 attempts: connection reset by peer")
	if j.RetryNo != 1 || j.RetryAt == nil || !j.RetryAt.Equal(clk.now().Add(time.Minute)) || !strings.HasPrefix(j.Detail, "connection lost — trying again at ") || !strings.HasSuffix(j.Detail, "(1 of 5)") {
		t.Fatalf("after a network failure: no=%d at=%v detail=%q", j.RetryNo, j.RetryAt, j.Detail)
	}
	// Not yet due.
	m.runRetry(j)
	if j.State != "failed" {
		t.Fatal("retry ran early")
	}
	// Due: an ordinary pass starts; failing again waits 2, 5, 10, 15 min.
	waits := []time.Duration{2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute}
	for i, wait := range waits {
		clk.add(time.Hour)
		src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
		m.runRetry(j)
		if j.State != "syncing" || j.PassNo != pass+i+1 || j.Passes[len(j.Passes)-1].Retry != i+1 {
			t.Fatalf("try %d did not start: %s pass %d", i+1, j.State, j.PassNo)
		}
		m.passDone(j, nil, "relay: i/o timeout")
		if j.RetryNo != i+2 || !j.RetryAt.Equal(clk.now().Add(wait)) {
			t.Fatalf("after try %d: no=%d wait=%v", i+1, j.RetryNo, j.RetryAt.Sub(clk.now()))
		}
	}
	// Try 5 fails too, and so do the next ones: one every hour from then on (hourly_test.go).
	for n := 5; n <= 7; n++ {
		clk.add(2 * time.Hour)
		src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
		m.runRetry(j)
		if j.State != "syncing" || j.Passes[len(j.Passes)-1].Retry != n {
			t.Fatalf("try %d did not start: %s: %s", n, j.State, j.Detail)
		}
		m.passDone(j, nil, "relay: i/o timeout")
		if j.RetryNo != n+1 || j.RetryMax != 0 || j.RetryAt == nil || j.RetryAt.Sub(clk.now()) < time.Hour {
			t.Fatalf("after try %d: %v %d of %d %q", n, j.RetryAt, j.RetryNo, j.RetryMax, j.Detail)
		}
	}
	// A real error is not retried.
	clk.add(2 * time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	m.passDone(j, nil, "disk 0 (sda): the receiver reported 3 write errors: input/output error")
	if j.RetryAt != nil || j.RetryNo != 0 {
		t.Fatal("write errors retried")
	}
	// A pending retry is ended by an order about the copy, and by no other one.
	m.passDone(j, nil, "connection reset by peer")
	m.mu.Unlock()
	if j.RetryAt == nil {
		t.Fatal("not scheduled")
	}
	if err := m.Action(j.ID, "interval", "30"); err != nil {
		t.Fatal(err)
	}
	if j.RetryAt == nil || j.RetryNo != 1 {
		t.Fatal("a change of the copy schedule ended the retry")
	}
	if err := m.Action(j.ID, "stop", ""); err != nil {
		t.Fatal(err)
	}
	if j.RetryAt != nil || j.RetryNo != 0 {
		t.Fatal("Stop did not end the retry")
	}
	m.mu.Lock()
	m.passDone(j, nil, "connection reset by peer")
	m.mu.Unlock()
	if err := m.Action(j.ID, "stop-retry", ""); err != nil || j.RetryAt != nil {
		t.Fatalf("stop-retry: %v", err)
	}
	// The trail records each try.
	tries := 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "pass.retry" && e.Ph == trace.PhOK {
			tries++
		}
	}
	if tries != 8 {
		t.Fatalf("%d automatic tries in the trail, want 8", tries)
	}
}

func TestRetriedFinalPassFinalizesOnce(t *testing.T) {
	m, j, src, clk := retryRig(t)
	m.mu.Lock() // the saver may be reading the job (race run)
	j.Destination = "manual"
	m.mu.Unlock()
	atOnce(m, j)
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	if c := lastCmd(m, src); !c.Final || c.Resume {
		t.Fatalf("first cutover command: final %v resume %v", c.Final, c.Resume)
	}
	m.mu.Lock()
	m.passDone(j, nil, "waiting for \"done\": read: connection reset by peer")
	if !j.RetryFinal {
		t.Fatal("final retry not marked")
	}
	clk.add(time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
	m.mu.Unlock()
	c := lastCmd(m, src)
	if !c.Final || !c.Resume || j.State != "cutover" {
		t.Fatalf("retried cutover: final %v resume %v state %s", c.Final, c.Resume, j.State)
	}
	// The report arrives twice (the answer to the first was lost): the job
	// is switched over once.
	rep := &Report{Job: j.ID, Done: true, Pass: c.Pass, Result: &transfer.SendResult{FinalizeOK: true, FinalizeLog: "ok"}}
	if err := m.report(src.ID, src.Secret, rep); err != nil {
		t.Fatal(err)
	}
	if j.State != "done" {
		t.Fatalf("state %s", j.State)
	}
	n := 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "boot.switch-to-disk" && e.Job == j.ID {
			n++
		}
	}
	m.report(src.ID, src.Secret, rep)
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Done: true, Pass: c.Pass - 1, Error: "connection reset"})
	n2 := 0
	for _, e := range m.tr.Recent(5000) {
		if e.Step == "boot.switch-to-disk" && e.Job == j.ID {
			n2++
		}
	}
	if j.State != "done" || n2 != n {
		t.Fatalf("a repeated report switched again (%d -> %d) or changed the state (%s)", n, n2, j.State)
	}
}

// Keep imports used by helpers in other files.
var _ = bufio.NewReader
