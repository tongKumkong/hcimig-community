package manager

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestReachText(t *testing.T) {
	for _, c := range []struct{ err, url, want string }{
		{"dial tcp: lookup scp.example.test on [::1]:53: read udp [::1]:40000->[::1]:53: read: connection refused", "https://scp.example.test", "cannot look up names"},
		{"dial tcp: lookup vc.example.test on 192.0.2.53:53: i/o timeout", "https://vc.example.test", "cannot look up names"},
		{"dial tcp: lookup nope.example.test on 192.0.2.53:53: no such host", "https://nope.example.test", "does not know the name nope.example.test"},
		{"could not reach 198.51.100.7:443: EOF", "https://198.51.100.7", "closed the connection as soon as"},
		{"read tcp 192.0.2.1:5000->198.51.100.7:443: read: connection reset by peer", "https://198.51.100.7", "use the name"},
	} {
		got, ok := reachText(errors.New(c.err), c.url)
		if !ok || !strings.Contains(got, c.want) || strings.Contains(got, "[::1]") {
			t.Errorf("%s: %q", c.err, got)
		}
	}
	if got, ok := reachText(errors.New("could not reach scp.example.test:443: EOF"), "https://scp.example.test"); !ok || strings.Contains(got, "use the name") || !strings.Contains(got, "older TLS") {
		t.Errorf("EOF on a name: the TLS sentence without the proxy advice: %q", got)
	}
}

// Signing in by an address whose front closes the connection: the plain
// sentence, not "EOF".
func TestSignInEOFOnAddress(t *testing.T) {
	m, srv := testManager(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	code, b := apiPost(t, m, srv.URL+"/api/connections", `{"name":"scp-x","kind":"scp","url":"https://`+ln.Addr().String()+`","access_key":"ak-test","secret_key":"sk-test"}`)
	if code != 400 || !strings.Contains(string(b), "closed the connection as soon as") || strings.Contains(string(b), "EOF") {
		t.Fatalf("%d %s", code, b)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/connections", `{"name":"scp-y","kind":"scp","url":"https://192.0.2.9","server_name":"https://x","access_key":"a","secret_key":"b"}`); code != 400 || !strings.Contains(string(b), "server_name") {
		t.Fatalf("server_name check: %d %s", code, b)
	}
}

func TestManagerNetwork(t *testing.T) {
	defer func(d time.Duration) { netAnswer = d }(netAnswer)
	netAnswer = 100 * time.Millisecond
	m, srv := testManager(t)
	dir := t.TempDir()
	var mu sync.Mutex
	applied := 0
	env := &netEnv{modeFile: filepath.Join(dir, "mode.manager"), static: filepath.Join(dir, "net", "10-hcimig-static.network"),
		resolv: filepath.Join(dir, "resolv.conf"), route: filepath.Join(dir, "route"), wait: 300 * time.Millisecond,
		apply: func(string) error { mu.Lock(); applied++; mu.Unlock(); return nil }}
	m.netst.env = env
	if code, _ := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":"192.0.2.53"}`); code != 409 {
		t.Fatalf("not on the boot image: %d", code)
	}
	os.WriteFile(env.modeFile, nil, 0o644)
	os.MkdirAll(filepath.Dir(env.static), 0o755)
	before := "[Match]\nName=eth0\n[Network]\nAddress=192.0.2.50/24\nGateway=192.0.2.1\n"
	os.WriteFile(env.static, []byte(before), 0o644)
	os.WriteFile(env.route, []byte("Iface\tDestination\tGateway\neth0\t00000000\t010200C0\n"), 0o644)
	_, b := apiDo(t, m, "GET", srv.URL+"/api/manager/network", "")
	if !strings.Contains(string(b), `"gateway":"192.0.2.1"`) || !strings.Contains(string(b), `"ip":"192.0.2.50/24"`) {
		t.Fatalf("get: %s", b)
	}
	for _, bad := range []string{`{"ip":"192.0.2.60"}`, `{"dns":"dns.example"}`, `{"net":"dhcp","dns":"192.0.2.53"}`} {
		if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", bad); code != 400 {
			t.Fatalf("%s: %d %s", bad, code, b)
		}
	}
	// Not confirmed: rolled back.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":"192.0.2.53"}`); code != 200 || !strings.Contains(string(b), "rolls_back_at") {
		t.Fatalf("set: %d %s", code, b)
	}
	if got, _ := os.ReadFile(env.static); !strings.Contains(string(got), "DNS=192.0.2.53") || !strings.Contains(string(got), "Address=192.0.2.50/24") {
		t.Fatalf("written: %s", got)
	}
	if code, _ := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":"192.0.2.54"}`); code != 409 {
		t.Fatal("one change at a time")
	}
	time.Sleep(600 * time.Millisecond)
	if got, _ := os.ReadFile(env.static); string(got) != before {
		t.Fatalf("rolled back: %s", got)
	}
	if _, err := os.Stat(env.resolv); err == nil {
		t.Fatal("resolv.conf did not exist before")
	}
	// Confirmed: kept, and saved for the next start. Not before it is made.
	apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":"192.0.2.53 192.0.2.54"}`)
	if code, b := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 409 || !strings.Contains(string(b), "only now being changed") {
		t.Fatalf("confirm before it is made: %d %s", code, b)
	}
	time.Sleep(2 * netAnswer)
	if code, b := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 200 || !strings.Contains(string(b), `"kept":true`) {
		t.Fatalf("confirm: %d %s", code, b)
	}
	time.Sleep(400 * time.Millisecond)
	saved, _ := os.ReadFile(filepath.Join(m.cfg.DataDir, "console-settings.json"))
	rc, _ := os.ReadFile(env.resolv)
	if !strings.Contains(string(saved), `"dns":"192.0.2.53 192.0.2.54"`) || !strings.Contains(string(saved), `"net":"static"`) || strings.Count(string(rc), "nameserver") != 2 {
		t.Fatalf("saved %s resolv %s", saved, rc)
	}
	mu.Lock()
	defer mu.Unlock()
	if applied != 3 {
		t.Fatalf("applied %d times", applied)
	}
}

// The answer to an order that takes the address away leaves before the address
// goes: on the lab it never came, and with it the page's new address and the
// command's confirmation were lost. A change that cannot be made is taken back
// at once. One that leaves the address where it is, is made before the answer.
func TestTheAnswerLeavesBeforeTheAddressGoes(t *testing.T) {
	defer func(d time.Duration) { netAnswer = d }(netAnswer)
	netAnswer = 100 * time.Millisecond
	defer func(v bool) { nicMustExist = v }(nicMustExist)
	nicMustExist = false
	m, srv := testManager(t)
	dir := t.TempDir()
	var mu sync.Mutex
	var said []string
	say := func(s string) { mu.Lock(); said = append(said, s); mu.Unlock() }
	told := func() string { mu.Lock(); defer mu.Unlock(); return strings.Join(said, ", ") }
	refuse := false
	env := &netEnv{modeFile: filepath.Join(dir, "mode.manager"), static: filepath.Join(dir, "net", "10-hcimig-static.network"),
		resolv: filepath.Join(dir, "resolv.conf"), route: filepath.Join(dir, "route"), wait: time.Second,
		apply: func(string) error {
			b, _ := os.ReadFile(filepath.Join(dir, "net", "10-hcimig-static.network"))
			say("changed to " + strings.SplitN(strings.SplitN(string(b)+"Address=none/", "Address=", 2)[1], "/", 2)[0])
			if refuse {
				refuse = false
				return errors.New("no such card")
			}
			return nil
		}}
	m.netst.env = env
	os.WriteFile(env.modeFile, nil, 0o644)
	os.MkdirAll(filepath.Dir(env.static), 0o755)
	put := func(body string) {
		t.Helper()
		if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", body); code != 200 {
			t.Fatalf("%d %s", code, b)
		}
		say("answered")
		time.Sleep(3 * netAnswer)
	}
	put(`{"ip":"192.0.2.60/24","gw":"192.0.2.1","nic":"eth0"}`)
	if got := told(); got != "answered, changed to 192.0.2.60" {
		t.Fatal(got)
	}
	if code, b := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	said, refuse = nil, true
	put(`{"ip":"192.0.2.61/24"}`)
	if got := told(); got != "answered, changed to 192.0.2.61, changed to 192.0.2.60" {
		t.Fatal(got)
	}
	if code, _ := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 409 {
		t.Fatal("a change that could not be made waits for nothing")
	}
	// The address stays: only its name server changes.
	live := liveAddrs()
	if len(live) == 0 {
		t.Skip("no address here")
	}
	put(fmt.Sprintf(`{"net":"static","ip":%q,"gw":"%s","nic":%q}`, live[0].Addr, strings.SplitN(live[0].Addr, "/", 2)[0], live[0].NIC))
	said = nil
	if code, _ := apiPost(t, m, srv.URL+"/api/manager/network/confirm", `{}`); code != 200 {
		t.Fatal("not confirmed")
	}
	put(`{"dns":"192.0.2.53"}`)
	if got := told(); !strings.HasPrefix(got, "changed to ") || !strings.HasSuffix(got, ", answered") {
		t.Fatal(got)
	}
}

// A manager that has its address by DHCP is given an address, a gateway
// and a DNS server without the word "static" (hcimig ctl network --ip
// --gw --dns sends just those): an address given is a static address. It
// was refused with "with DHCP the DNS server comes from DHCP" (the lab,
// 2026-12-07: a DHCP network that names no DNS server).
func TestAnAddressGivenToADHCPManagerIsStatic(t *testing.T) {
	m, srv := testManager(t)
	dir := t.TempDir()
	env := &netEnv{modeFile: filepath.Join(dir, "mode.manager"), static: filepath.Join(dir, "net", "10-hcimig-static.network"),
		resolv: filepath.Join(dir, "resolv.conf"), route: filepath.Join(dir, "route"), wait: 300 * time.Millisecond,
		apply: func(string) error { return nil }}
	m.netst.env = env
	os.WriteFile(env.modeFile, nil, 0o644)
	os.MkdirAll(filepath.Dir(env.static), 0o755)
	defer func(v bool) { nicMustExist = v }(nicMustExist)
	nicMustExist = false
	// A DNS server alone still needs the address: said as before.
	if code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"dns":"192.0.2.53"}`); code != 400 || !strings.Contains(string(b), "set a static address") {
		t.Fatalf("dns alone on DHCP: %d %s", code, b)
	}
	code, b := apiDo(t, m, "PUT", srv.URL+"/api/manager/network", `{"ip":"192.0.2.60/24","gw":"192.0.2.1","dns":"192.0.2.53","nic":"eth0"}`)
	if code != 200 || !strings.Contains(string(b), `"net":"static"`) {
		t.Fatalf("address, gateway and DNS on a DHCP manager: %d %s", code, b)
	}
	got, _ := os.ReadFile(env.static)
	for _, want := range []string{"Address=192.0.2.60/24", "Gateway=192.0.2.1", "DNS=192.0.2.53"} {
		if !strings.Contains(string(got), want) {
			t.Fatalf("written file lacks %s:\n%s", want, got)
		}
	}
}
