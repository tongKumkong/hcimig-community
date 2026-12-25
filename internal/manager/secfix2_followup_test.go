package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
)

// A wave held by a machine that an operator does not see: the operator's
// own machine waits with a reason that names neither the holder nor its
// job id, in its record, its log, its trail, its bundle, the machine list
// and the wave. An admin finds the holder on the wave. When every account
// that sees the waiting machine also sees the holder, the reason names it.
func TestWaveHoldReasonFollowsTheScope(t *testing.T) {
	w := newAuditWorld(t)
	m := w.m
	if code, b := apiPost(t, m, w.url+"/api/jobs/"+w.jB+"/set-wave?arg=wave-alpha", ""); code != 200 {
		t.Fatalf("set-wave: %d %s", code, b)
	}
	m.mu.Lock()
	hb := m.Jobs[w.jB]
	hb.Name = "bravo-db-vm"
	hb.State, hb.Check = "done", &AfterCheck{State: checkLook, Why: "bravo cutover check"}
	ja := m.Jobs[w.jA]
	at := time.Now().Add(-time.Second)
	ja.State, ja.CutoverPlan = "synced", &at
	m.Nodes[ja.SourceNode].LastSeen = time.Now()
	m.waveHoldBy(hb, "bravo cutover check")
	if m.Waves["wave-alpha"].Hold == nil {
		m.mu.Unlock()
		t.Fatal("the wave was not held")
	}
	m.cutoverPlanTick()
	wait := ja.PlanWait
	m.mu.Unlock()
	if !strings.Contains(wait, "the planned cutovers of wave wave-alpha wait") {
		t.Fatalf("the planned cutover does not wait for the wave: %q", wait)
	}
	leaks := func(s string) bool {
		return strings.Contains(s, w.jB) || strings.Contains(s, "bravo-db-vm") || strings.Contains(s, "bravo cutover check")
	}
	for _, p := range []string{"/api/jobs/" + w.jA, "/api/jobs/" + w.jA + "/trail", "/api/jobs/" + w.jA + "/bundle", "/api/machines", "/api/waves/wave-alpha", "/api/waves"} {
		code, b := w.call("GET", p, w.opA, "")
		if code != 200 || leaks(b) {
			t.Errorf("operator reads %s: %d, names the holder: %v\n%.600s", p, code, leaks(b), b)
		}
	}
	if code, b := w.call("GET", "/api/jobs/"+w.jA, w.opA, ""); code != 200 || !strings.Contains(b, "the planned cutovers of wave wave-alpha wait") {
		t.Errorf("the operator's machine does not say why it waits: %d %.400s", code, b)
	}
	if code, b := w.call("GET", "/api/waves/wave-alpha", m.Admin, ""); code != 200 || !strings.Contains(b, w.jB) || !strings.Contains(b, "bravo-db-vm") {
		t.Errorf("the admin does not find the holder on the wave: %d %.400s", code, b)
	}

	// No account sees alpha's machine without seeing bravo's: the reason
	// names the holder again, for the admin as for the others.
	m.mu.Lock()
	for _, a := range m.Accounts {
		if a.Role != RoleAdmin {
			a.Scope.Connections = append(a.Scope.Connections, "vc-bravo")
			a.Scope.Destinations = append(a.Scope.Destinations, "dest-bravo")
		}
	}
	m.cutoverPlanTick()
	wait = ja.PlanWait
	m.mu.Unlock()
	if !strings.Contains(wait, "bravo-db-vm needs a look") {
		t.Fatalf("every reader sees the holder, the reason should name it: %q", wait)
	}
	if code, b := w.call("GET", "/api/jobs/"+w.jA, m.Admin, ""); code != 200 || !strings.Contains(b, "bravo-db-vm needs a look") {
		t.Errorf("the admin's read of the waiting machine: %d %.400s", code, b)
	}
}

// gateDriver deletes a VM only when the test lets it: the operation is
// caught with two deletions under way.
type gateDriver struct {
	removeDriver
	mu      *sync.Mutex
	entered chan string
	release chan struct{}
}

func (d gateDriver) Remove(vm *dest.VM) error {
	d.entered <- vm.Name
	<-d.release
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.removeDriver.Remove(vm)
}

// An operation of an operator (removing machines with their new VMs) starts
// no further machine once the account is disabled, made read-only or
// removed: those under way finish, the rest are refused with the reason,
// and the stop is in the audit. While the account is active the operation
// goes through to its end.
func TestOperationOfAStoppedAccountStops(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	for _, how := range []string{"active", "disabled", "made read-only", "removed"} {
		t.Run(strings.ReplaceAll(how, " ", "-"), func(t *testing.T) {
			var removed []string
			var drvErr error
			var mu sync.Mutex
			drv := gateDriver{removeDriver: removeDriver{removed: &removed, err: &drvErr}, mu: &mu, entered: make(chan string, 8), release: make(chan struct{})}
			dest.Register("remove-gate-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
			m, srv := testManager(t)
			m.mu.Lock()
			m.Dests["r"] = &Destination{Name: "r", Driver: "remove-gate-test"}
			m.Conns["vc-x"] = &Connection{Name: "vc-x", Kind: "vsphere", URL: "https://127.0.0.1:1/vc-x", User: "u", password: "p"}
			ids := []string{}
			for i := 0; i < 5; i++ {
				id := fmt.Sprintf("m%d", i)
				m.Jobs[id] = &Job{ID: id, Name: id, Destination: "r", State: "synced", Origin: &Origin{Connection: "vc-x"},
					VM: &dest.VM{ID: id, Name: "hcimig-" + id}, Spec: &dest.VMSpec{Name: id}}
				ids = append(ids, `"`+id+`"`)
			}
			m.mu.Unlock()
			if code, b := apiPost(t, m, srv.URL+"/api/accounts", `{"name":"opx","role":"operator","password":"`+auditPW+`","scope":{"connections":["vc-x"],"destinations":["r"]}}`); code != 200 {
				t.Fatalf("create account: %d %s", code, b)
			}
			w := &auditWorld{m: m, url: srv.URL}
			tok := login(t, srv.URL, "opx", auditPW)
			code, body := w.call("POST", "/api/machines/act", tok, `{"action":"remove","arg":"with-vm","ids":[`+strings.Join(ids, ",")+`]}`)
			var op ActOp
			json.Unmarshal([]byte(body), &op)
			if code != 202 || op.ID == "" {
				t.Fatalf("start: %d %s", code, body)
			}
			<-drv.entered
			<-drv.entered // two under way (an operation starts with two at once)
			switch how {
			case "disabled":
				w.call("PUT", "/api/accounts/opx", m.Admin, `{"disabled":true}`)
			case "made read-only":
				w.call("PUT", "/api/accounts/opx", m.Admin, `{"role":"read-only"}`)
			case "removed":
				w.call("DELETE", "/api/accounts/opx", m.Admin, "")
			}
			close(drv.release)
			for deadline := time.Now().Add(20 * time.Second); op.State != "done" && time.Now().Before(deadline); {
				time.Sleep(30 * time.Millisecond)
				_, s := w.call("GET", "/api/machines/act/"+op.ID, m.Admin, "")
				json.Unmarshal([]byte(s), &op)
			}
			mu.Lock()
			n := len(removed)
			mu.Unlock()
			if how == "active" {
				if op.State != "done" || len(op.Done) != 5 || n != 5 || op.Stopped != "" {
					t.Fatalf("an active account's operation: %+v, %d deleted", op, n)
				}
				return
			}
			if op.State != "done" || len(op.Done) != 2 || len(op.Refused) != 3 || n != 2 || !strings.Contains(op.Stopped, "was "+how) || !strings.Contains(op.Progress, "stopped") {
				t.Fatalf("after the account was %s: %+v, %d deleted", how, op, n)
			}
			for _, it := range op.Refused {
				if !strings.Contains(it.Reason, "the account opx that started the operation was "+how) {
					t.Errorf("reason: %+v", it)
				}
			}
			m.mu.Lock()
			left := len(m.Jobs)
			m.mu.Unlock()
			if left != 3 {
				t.Errorf("machines left: %d, want 3", left)
			}
			_, a := w.call("GET", "/api/audit?action=machines.remove.stop", m.Admin, "")
			if !strings.Contains(a, op.ID) || !strings.Contains(a, "was "+how) {
				t.Errorf("the stop is not in the audit: %s", a)
			}
		})
	}
}

// withCookie: one call with a browser session cookie; the cookie a sign-in
// sets is returned.
func withCookie(t *testing.T, method, url, cookie, body string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: cookieName, Value: cookie})
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	set := ""
	for _, c := range resp.Cookies() {
		if c.Name == cookieName {
			set = c.Value
		}
	}
	return resp.StatusCode, string(b), set
}

// Renewing the admin token ends the browser sessions opened with the old
// token and keeps those opened with the console password. The answer says
// whether the caller's own sign-in ended, and never carries the new token.
func TestAdminTokenRenewalKeepsPasswordSessions(t *testing.T) {
	old := pbkdf2Iter
	pbkdf2Iter = 1000
	t.Cleanup(func() { pbkdf2Iter = old })
	m, srv := testManager(t)
	h, err := hashPassword("the console password here")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Password = h
	m.mu.Unlock()
	signIn := func(body string) string {
		code, b, c := withCookie(t, "POST", srv.URL+"/api/login", "", body)
		if code != 200 || c == "" {
			t.Fatalf("sign-in %s: %d %s", body, code, b)
		}
		return c
	}
	pwA, pwB := signIn(`{"password":"the console password here"}`), signIn(`{"password":"the console password here"}`)
	tokA, tokB := signIn(`{"token":"`+m.Admin+`"}`), signIn(`{"token":"`+m.Admin+`"}`)

	// From a password session: it goes on, the token sessions end.
	code, b, _ := withCookie(t, "POST", srv.URL+"/api/manager", pwA, `{"rotate_admin_token":true}`)
	if code != 200 || !strings.Contains(b, `"signed_out":false`) || strings.Contains(b, m.adminToken()) {
		t.Fatalf("renewal from a password session: %d %s", code, b)
	}
	for name, c := range map[string]string{"password A": pwA, "password B": pwB} {
		if code, _, _ := withCookie(t, "GET", srv.URL+"/api/accounts", c, ""); code != 200 {
			t.Errorf("%s session ended: %d", name, code)
		}
	}
	for name, c := range map[string]string{"token A": tokA, "token B": tokB} {
		if code, _, _ := withCookie(t, "GET", srv.URL+"/api/accounts", c, ""); code != 401 {
			t.Errorf("%s session still works: %d", name, code)
		}
	}

	// From a session opened with the token: the answer says it ended.
	tokC := signIn(`{"token":"` + m.adminToken() + `"}`)
	code, b, _ = withCookie(t, "POST", srv.URL+"/api/manager", tokC, `{"rotate_admin_token":true}`)
	if code != 200 || !strings.Contains(b, `"signed_out":true`) {
		t.Fatalf("renewal from a token session: %d %s", code, b)
	}
	if code, _, _ := withCookie(t, "GET", srv.URL+"/api/accounts", tokC, ""); code != 401 {
		t.Errorf("the session opened with the old token still works: %d", code)
	}
	// With the token itself (hcimig ctl): it ended too.
	cur := m.adminToken()
	if code, b := asTok(t, "POST", srv.URL+"/api/manager", cur, `{"rotate_admin_token":true}`); code != 200 || !strings.Contains(b, `"signed_out":true`) {
		t.Fatalf("renewal with the token: %d %s", code, b)
	}
	if code, _, _ := withCookie(t, "GET", srv.URL+"/api/accounts", pwB, ""); code != 200 {
		t.Errorf("a password session ended after three renewals: %d", code)
	}
}

// A report code belongs to the new VM it was written into. When that VM is
// gone (here: its job gets a new token because the VM was deleted), a
// report with the old code is refused like any unknown code, and it counts
// against the address it came from. Before, the code stayed good until it
// ran out by time or by count.
func TestReportCodeEndsWithTheNewVM(t *testing.T) {
	w := newToolsWorld(t)
	if st, body := w.post(w.code1, report(w.j1.ID, "start", 0, "0", "")); st != 200 {
		t.Fatalf("a report with the VM's own code while the VM is there: %d %s", st, body)
	}
	w.m.mu.Lock()
	w.m.newJobToken(w.j1, "its new VM was deleted")
	gone := w.j1.ToolsKey == nil
	w.m.mu.Unlock()
	if !gone {
		t.Fatal("the report code is still kept after the new VM it was written into is gone")
	}
	if st, body := w.post(w.code1, report(w.j1.ID, "ok", 1, "0", "done")); st != 401 {
		t.Fatalf("a report with the code of a VM that is gone: %d %s, want 401", st, body)
	}
	// The other job's code is not touched.
	if st, body := w.post(w.code2, report(w.j2.ID, "start", 0, "0", "")); st != 200 {
		t.Fatalf("another job's report after that: %d %s", st, body)
	}
}
