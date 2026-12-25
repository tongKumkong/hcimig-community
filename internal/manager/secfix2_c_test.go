package manager

import (
	"bufio"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"hcimig/internal/proto"
)

// shortStrangerLimits shortens the public listener's limits for a
// stranger's connection for one test.
func shortStrangerLimits(t *testing.T, body, life time.Duration) {
	t.Helper()
	ob, or, ol := pubBodyTime, pubReplyTime, pubUnauthLife
	pubBodyTime, pubReplyTime, pubUnauthLife = body, 3*body, life
	t.Cleanup(func() { pubBodyTime, pubReplyTime, pubUnauthLife = ob, or, ol })
}

func dialPublicFrom(t *testing.T, w *wanRig, src string) (*tls.Conn, error) {
	t.Helper()
	d := &net.Dialer{Timeout: 2 * time.Second, LocalAddr: &net.TCPAddr{IP: net.ParseIP(src)}}
	c, err := tls.DialWithDialer(d, "tcp", w.pub, proto.PinnedTLS(w.m.fp))
	if err != nil && strings.Contains(err.Error(), "assign requested address") {
		t.Skip("this computer has only one address of its own (macOS): " + err.Error())
	}
	return c, err
}

// closedWithin reports whether the server closed c within d (a read ends
// with something other than a timeout).
func closedWithin(c net.Conn, d time.Duration) bool {
	c.SetReadDeadline(time.Now().Add(d))
	b := make([]byte, 4096)
	for {
		_, err := c.Read(b)
		if err == nil {
			continue
		}
		var ne net.Error
		return !(errors.As(err, &ne) && ne.Timeout())
	}
}

// A connection that never proves a credential does not keep its place on
// the public listener: a request whose body never comes is closed after the
// body time, and the places of the strangers' addresses are given back.
// While strangers hold every place for the unauthenticated, a node that
// proved itself from its address still gets in.
func TestPublicStrangerSlotsAreBounded(t *testing.T) {
	w := newWANRig(t)
	shortStrangerLimits(t, 600*time.Millisecond, time.Minute)
	PollWait = 10 * time.Millisecond
	defer func() { PollWait = 20 * time.Second }()
	jc, _, err := w.m.NewJoinCode("linux", "", 0, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	code, out, _ := w.enrolPublic(t, jc, "web01", "00:11:22:33:44:66")
	if code != 200 || out["id"] == "" {
		t.Fatalf("enrol: %d %v", code, out)
	}
	nodeHdr := out["id"] + ":" + out["secret"]
	w.m.pubMu.Lock()
	ln := w.m.pub.ln
	w.m.pubMu.Unlock()
	ln.mu.Lock()
	ln.lim = listenLimits{PerAddr: 2, Unauth: 4}
	ln.mu.Unlock()
	poll := func() (int, error) {
		cl := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(w.m.fp), DisableKeepAlives: true}}
		req, _ := http.NewRequest("POST", "https://"+w.pub+"/api/node/poll", strings.NewReader(`{}`))
		req.Header.Set("X-Hcimig-Node", nodeHdr)
		resp, err := cl.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if c, err := poll(); err != nil || c != 200 {
		t.Fatalf("first poll: %d %v", c, err)
	}

	var att []*tls.Conn
	for _, src := range []string{"127.0.0.2", "127.0.0.2", "127.0.0.3", "127.0.0.3"} {
		c, err := dialPublicFrom(t, w, src)
		if err != nil {
			t.Fatalf("dial from %s: %v", src, err)
		}
		defer c.Close()
		att = append(att, c)
		// The headers of a report, and never its body.
		if _, err := c.Write([]byte("POST /api/tools-report HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 1000\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(100 * time.Millisecond)
	ln.mu.Lock()
	held := ln.unauth
	ln.mu.Unlock()
	if held != 4 {
		t.Fatalf("places held by the strangers: %d, want 4", held)
	}
	// Every place for the unauthenticated is taken: the enrolled node's
	// address is known, so its new connection is let in.
	if c, err := poll(); err != nil || c != 200 {
		t.Fatalf("poll while strangers hold every place: %d %v", c, err)
	}
	// A new stranger is refused while the places are held.
	if c, err := dialPublicFrom(t, w, "127.0.0.4"); err == nil {
		c.SetReadDeadline(time.Now().Add(time.Second))
		_, rerr := c.Read(make([]byte, 1))
		c.Close()
		if rerr == nil {
			t.Fatal("a fifth stranger got in")
		}
	}
	for i, c := range att {
		if !closedWithin(c, 3*time.Second) {
			t.Fatalf("stranger connection %d still open long after the body time", i)
		}
	}
	// The server closes a connection half a second after it said so.
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		ln.mu.Lock()
		held = ln.unauth
		ln.mu.Unlock()
		if held == 0 {
			break
		}
	}
	if held != 0 {
		t.Fatalf("places still held after the strangers were closed: %d", held)
	}
	// A new stranger gets a place again.
	c, err := dialPublicFrom(t, w, "127.0.0.4")
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
}

// A report whose body comes a little late is still read: the time limit is
// for a body that does not come at all.
func TestPublicSlowReportBodyStillRead(t *testing.T) {
	w := newWANRig(t)
	shortStrangerLimits(t, 2*time.Second, time.Minute)
	c, err := dialPublicFrom(t, w, "127.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	body := `{"job":"nope"}`
	c.Write([]byte("POST /api/tools-report HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: " + itoa(len(body)) + "\r\n\r\n"))
	time.Sleep(500 * time.Millisecond)
	c.Write([]byte(body))
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatalf("no answer to a slow report: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("slow report: %d, want 401 (no such job)", resp.StatusCode)
	}
}

// A stranger's connection kept open with one cheap request after another
// is closed after its lifetime; until then it is answered as before.
func TestPublicStrangerConnectionLifetime(t *testing.T) {
	w := newWANRig(t)
	shortStrangerLimits(t, 5*time.Second, 700*time.Millisecond)
	c, err := dialPublicFrom(t, w, "127.0.0.2")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	br := bufio.NewReader(c)
	get := func() *http.Response {
		t.Helper()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write([]byte("GET /dl/hcimig-linux-amd64 HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	if r := get(); r.StatusCode != 200 || r.Close {
		t.Fatalf("first download: %d close=%v", r.StatusCode, r.Close)
	}
	time.Sleep(time.Second)
	if r := get(); r.StatusCode != 200 || !r.Close {
		t.Fatalf("download after the lifetime: %d close=%v, want 200 and the connection closed", r.StatusCode, r.Close)
	}
	if !closedWithin(c, 2*time.Second) {
		t.Fatal("connection still open after its lifetime")
	}
}

// Unauthenticated /dl/auto requests write one event per address and
// outcome a minute; the next event says how many came in between. A flood
// therefore cannot push the manager's own record out of manager.jsonl.
func TestAutoDownloadEventsThrottled(t *testing.T) {
	w := newWANRig(t)
	count := func() (n int, supp interface{}) {
		for _, e := range w.m.tr.Recent(5000) {
			if e.Step == "download" && strings.Contains(e.Msg, "refused") {
				n++
				if v, ok := e.F["suppressed_before"]; ok {
					supp = v
				}
			}
		}
		return n, supp
	}
	base := "https://" + w.pub
	for i := 0; i < 50; i++ {
		if code, _, _ := w.do(t, base, "GET", "/dl/auto?os=bogus&arch=x", nil, nil); code != 404 {
			t.Fatalf("request %d: %d", i, code)
		}
	}
	if n, _ := count(); n != 1 {
		t.Fatalf("refused downloads recorded: %d, want 1", n)
	}
	// A served download from the same address is its own outcome.
	if code, h, _ := w.do(t, base, "GET", "/dl/auto?os=linux&arch=x86_64&kernel=5.4", nil, nil); code != 200 || h.Get("X-Hcimig-File") == "" {
		t.Fatalf("served download: %d", code)
	}
	served := 0
	for _, e := range w.m.tr.Recent(5000) {
		if e.Step == "download" && strings.Contains(e.Msg, "downloaded") {
			served++
		}
	}
	if served != 1 {
		t.Fatalf("served downloads recorded: %d, want 1", served)
	}
	// A minute later the next refusal is recorded with the count.
	w.clock.add(61 * time.Second)
	w.do(t, base, "GET", "/dl/auto?os=bogus&arch=x", nil, nil)
	n, supp := count()
	if n != 2 || supp == nil {
		t.Fatalf("after a minute: %d events, suppressed_before %v", n, supp)
	}
	if s, ok := supp.(int); ok && s != 49 {
		t.Fatalf("suppressed_before %d, want 49", s)
	}
}

// Plan imports are read a few at a time: a further import waits for its
// turn and is then read as usual (nothing is refused for waiting).
func TestPlanImportsTakeTurns(t *testing.T) {
	m, url, _ := planManager(t)
	for i := 0; i < cap(planImports); i++ {
		planImports <- struct{}{}
	}
	done := make(chan int, 1)
	go func() {
		code, _ := planUpload(t, url+"/api/plans?name=estate.csv", m.Admin, planCSV(planFirst...))
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("an import was read while every turn was taken: %d", code)
	case <-time.After(500 * time.Millisecond):
	}
	for i := 0; i < cap(planImports); i++ {
		<-planImports
	}
	select {
	case code := <-done:
		if code != 200 {
			t.Fatalf("the import after its turn came: %d", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the import did not go on after its turn came")
	}
}
