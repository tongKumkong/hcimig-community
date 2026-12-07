package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
)

// Accounts and sessions: slow-down per address, no account enumeration,
// idle expiry, own password change, revoke, sign-ins audited; take-over
// and backup for admins only; what a backup says about itself.
func TestHardeningAccountsAndSessions(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	defer func() { pbkdf2Iter = old }()
	m, srv := testManager(t)
	m.mu.Lock()
	m.Dests["hci-a"] = &Destination{Name: "hci-a", Driver: "auto-test"}
	m.Conns["vc-a"] = &Connection{Name: "vc-a", Kind: "vsphere", URL: "https://vc-a.example"}
	mapNode(m, "n1", "app-1", &Origin{Site: "local", Connection: "vc-a"})
	m.mu.Unlock()
	j, _ := m.CreateJob(&Job{SourceNode: "n1", Destination: "hci-a"})
	pw := "a long enough secret"
	if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"noi","role":"operator","password":"`+pw+`","scope":{"connections":["vc-a"]}}`); code != 200 {
		t.Fatalf("create: %d %s", code, b)
	}
	// An unknown name and a wrong password answer the same.
	c1, b1 := asTok(t, "POST", srv.URL+"/api/login", "", `{"name":"nobody","password":"wrong wrong wrong"}`)
	c2, b2 := asTok(t, "POST", srv.URL+"/api/login", "", `{"name":"noi","password":"wrong wrong wrong"}`)
	if c1 != 401 || c1 != c2 || b1 != b2 {
		t.Fatalf("enumeration: %d %s / %d %s", c1, b1, c2, b2)
	}
	tok := login(t, srv.URL, "noi", pw)
	// Own password: wrong current refused; changed; other sessions end.
	other := login(t, srv.URL, "noi", pw)
	if code, _ := asTok(t, "POST", srv.URL+"/api/me/password", tok, `{"current":"nope nope nope","new":"another long secret"}`); code != 400 {
		t.Fatalf("wrong current: %d", code)
	}
	if code, b := asTok(t, "POST", srv.URL+"/api/me/password", tok, `{"current":"`+pw+`","new":"another long secret"}`); code != 200 || !strings.Contains(b, `"signed_out":1`) {
		t.Fatalf("change: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", other, ""); code != 401 {
		t.Fatalf("the other session still works: %d", code)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok, ""); code != 200 {
		t.Fatalf("this session ended: %d", code)
	}
	// Take-over is for admins.
	if code, b := asTok(t, "POST", srv.URL+"/api/jobs/"+j.ID+"/takeover?arg=aaaa1111", tok, ""); code != 403 {
		t.Fatalf("operator take-over: %d %s", code, b)
	}
	// Backup is for admins; it says what it holds.
	if code, _ := asTok(t, "GET", srv.URL+"/api/backup", tok, ""); code != 403 {
		t.Fatalf("operator backup: %d", code)
	}
	_, bk := apiDo(t, m, "GET", srv.URL+"/api/backup", "")
	var b Backup
	json.Unmarshal(bk, &b)
	if !strings.Contains(b.Notice, "token") || !strings.Contains(b.Notice, "only an admin") {
		t.Fatalf("notice: %q", b.Notice)
	}
	// An admin ends an account's sessions.
	if code, b := apiPost(t, m, srv.URL+"/api/accounts/noi/signout", ""); code != 200 || !strings.Contains(string(b), `"signed_out":1`) {
		t.Fatalf("signout: %d %s", code, b)
	}
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok, ""); code != 401 {
		t.Fatalf("signed out session works: %d", code)
	}
	// Idle sessions end.
	oldIdle := accountIdle
	accountIdle = 50 * time.Millisecond
	defer func() { accountIdle = oldIdle }()
	tok = login(t, srv.URL, "noi", "another long secret")
	time.Sleep(120 * time.Millisecond)
	if code, _ := asTok(t, "GET", srv.URL+"/api/me", tok, ""); code != 401 {
		t.Fatalf("idle session works: %d", code)
	}
	// Many names from one address slow down (5 free, then 429).
	last := 0
	for i := 0; i < 7; i++ {
		last, _ = asTok(t, "POST", srv.URL+"/api/login", "", `{"name":"user`+string(rune('a'+i))+`","password":"wrong wrong wrong"}`)
	}
	if last != 429 {
		t.Fatalf("spray from one address: %d", last)
	}
	// Sign-ins are in the audit.
	_, a := apiDo(t, m, "GET", srv.URL+"/api/audit?action=account.login", "")
	if !strings.Contains(string(a), "wrong name or password") || !strings.Contains(string(a), `"noi"`) {
		t.Fatalf("audit: %s", a)
	}
}

// The SCP secret key is in no answer, no state and no backup without kept
// sign-ins.
func TestHardeningSCPSecret(t *testing.T) {
	m, srv := testManagerSCP(t)
	for _, p := range []string{"/api/connections", "/api/state", "/api/backup", "/api/connections/scp"} {
		_, b := apiDo(t, m, "GET", srv.URL+p, "")
		if strings.Contains(string(b), scptest.SecretKey) {
			t.Fatalf("%s carries the secret key", p)
		}
	}
}

func TestHardeningNetworkNIC(t *testing.T) {
	for _, bad := range []string{"eth0\n[Match]", "a b", "../x", "eth0;x", strings.Repeat("e", 16)} {
		if err := checkNet(NetSettings{Net: "dhcp", NIC: bad}); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	old := nicMustExist
	nicMustExist = false
	defer func() { nicMustExist = old }()
	if err := checkNet(NetSettings{Net: "dhcp", NIC: "ens18"}); err != nil {
		t.Fatal(err)
	}
}
