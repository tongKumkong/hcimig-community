package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/receiver"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// Test listeners only on 127.0.0.1:28000-28999. The number plus 10000 is the test's
// mark until it ends: many tests let their port go and open it again, and a test of
// another process must not come in between.
var e2ePort int32 = 28500 + int32(os.Getpid()%16*30) // processes side by side have neighbouring numbers

func e2eListen(t *testing.T) net.Listener {
	t.Helper()
	for i := 0; i < 1000; i++ {
		p := atomic.AddInt32(&e2ePort, 1)
		if p > 28999 {
			atomic.StoreInt32(&e2ePort, 28000)
			continue
		}
		mark, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p+10000))
		if err != nil {
			continue
		}
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			t.Cleanup(func() { mark.Close() })
			return ln
		}
		mark.Close()
	}
	t.Fatal("no free port in 28000-28999")
	return nil
}

// forwarder stands in for a NAT port-forward: it listens on its own
// (external) port and connects each client to the manager's public
// listener. kill drops it and every connection through it, as a broken
// WAN link would; start brings it back on the same port.
type forwarder struct {
	addr, to string
	mu       sync.Mutex
	ln       net.Listener
	conns    map[net.Conn]bool
	tunnels  int32
}

func newForwarder(t *testing.T, to string) *forwarder {
	ln := e2eListen(t)
	f := &forwarder{addr: ln.Addr().String(), to: to, conns: map[net.Conn]bool{}}
	f.serve(ln)
	t.Cleanup(f.kill)
	return f
}

func (f *forwarder) start(t *testing.T) {
	var ln net.Listener
	var err error
	for i := 0; i < 50; i++ {
		if ln, err = net.Listen("tcp", f.addr); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("forwarder restart: %v", err)
	}
	f.serve(ln)
}

func (f *forwarder) serve(ln net.Listener) {
	f.mu.Lock()
	f.ln = ln
	f.mu.Unlock()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			d, err := net.Dial("tcp", f.to)
			if err != nil {
				c.Close()
				continue
			}
			atomic.AddInt32(&f.tunnels, 1)
			f.mu.Lock()
			f.conns[c], f.conns[d] = true, true
			f.mu.Unlock()
			go func() { io.Copy(d, c); d.Close(); c.Close() }()
			go func() { io.Copy(c, d); c.Close(); d.Close() }()
		}
	}()
}

func (f *forwarder) kill() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ln != nil {
		f.ln.Close()
	}
	for c := range f.conns {
		c.Close()
	}
	f.conns = map[net.Conn]bool{}
}

// connectProxy is a minimal HTTP CONNECT proxy; with user set it demands
// basic authentication.
type connectProxy struct {
	addr, user, pass string
	tunnels          int32
	refused          int32
}

func newProxy(t *testing.T, user, pass string) *connectProxy {
	ln := e2eListen(t)
	p := &connectProxy{addr: ln.Addr().String(), user: user, pass: pass}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go p.handle(c)
		}
	}()
	return p
}

func (p *connectProxy) handle(c net.Conn) {
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil || req.Method != "CONNECT" {
		c.Close()
		return
	}
	if p.user != "" {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(p.user+":"+p.pass))
		if req.Header.Get("Proxy-Authorization") != want {
			atomic.AddInt32(&p.refused, 1)
			io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\nProxy-Authenticate: Basic realm=\"t\"\r\nContent-Length: 0\r\n\r\n")
			c.Close()
			return
		}
	}
	d, err := net.Dial("tcp", req.Host)
	if err != nil {
		io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
		c.Close()
		return
	}
	atomic.AddInt32(&p.tunnels, 1)
	io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() { io.Copy(d, br); d.Close(); c.Close() }()
	go func() { io.Copy(c, d); c.Close(); d.Close() }()
}

// rehearsal: a manager (admin + public listener), a forwarder with another
// external port, a remote source and a destination VM that both reach the
// manager only through the forwarder.
type rehearsal struct {
	m          *manager.Manager
	admin      string
	hc         *http.Client
	fwd        *forwarder
	srcImg     string
	dstImg     string
	rc         *transfer.Receiver
	finalRuns  int32
	gate       chan chan struct{} // when set, the final adaptation waits for a release
	dir        string
	jobID      string
	srcNode    string
	publicURL  string
	logsCap    *bytes.Buffer
	agentFlags agentFlags
	source     func(*passSource) // changes the source before its agent starts; nil: nothing
}

const e2eSize = 12 << 20

var rehearsalTune sync.Once

func newRehearsal(t *testing.T) *rehearsal {
	t.Helper()
	dir := t.TempDir()
	r := &rehearsal{dir: dir, gate: make(chan chan struct{}, 1)}
	tl := trace.New(trace.Options{Node: "e2e", Role: "source", Stderr: io.Discard})
	trace.SetDefault(tl)
	// Package settings, set once: an earlier rehearsal's servers may still
	// be finishing a request that reads them.
	rehearsalTune.Do(func() {
		transfer.PingEvery, transfer.PingIdle = 200*time.Millisecond, 3*time.Second
		manager.PollWait = 2 * time.Second
	})

	m, err := manager.New(manager.Config{DataDir: filepath.Join(dir, "data"), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443,
		DistDir: filepath.Join(dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	m.Tune(manager.Tuning{Tick: 100 * time.Millisecond, RetryBackoff: []time.Duration{300 * time.Millisecond, 300 * time.Millisecond, time.Second, time.Second, time.Second}})
	cert, fp, _ := proto.LoadOrCreateCert(filepath.Join(dir, "data"))
	ln := e2eListen(t)
	srv := &http.Server{Handler: m.Handler(), TLSConfig: proto.ServerTLS(cert)}
	go srv.Serve(tls.NewListener(ln, srv.TLSConfig))
	t.Cleanup(func() { srv.Close(); m.StopPublic(); m.Close() }) // Close: nothing is written into dir while it is removed
	go m.Scheduler()
	r.m, r.admin = m, "https://"+ln.Addr().String()
	r.hc = &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(fp)}}

	// The public listener on one port, the "internet" on another.
	pl := e2eListen(t)
	pubAddr := pl.Addr().String()
	pl.Close()
	r.fwd = newForwarder(t, pubAddr)
	if err := m.SetWAN(manager.WANSettings{Enabled: true, PublicAddress: r.fwd.addr, Listen: pubAddr}); err != nil {
		t.Fatal(err)
	}
	if m.PublicAddr() == "" {
		t.Fatal("public listener did not start")
	}
	r.publicURL = "https://" + r.fwd.addr + "#sha256=" + fp

	// Source: an image of random data (nothing compresses, nothing is zero).
	buf := make([]byte, e2eSize)
	rand.Read(buf)
	buf[510], buf[511] = 0x55, 0xaa
	r.srcImg = filepath.Join(dir, "src.img")
	os.WriteFile(r.srcImg, buf, 0o600)
	r.dstImg = filepath.Join(dir, "dst.img")
	tgt, err := transfer.OpenImageTarget(r.dstImg, e2eSize)
	if err != nil {
		t.Fatal(err)
	}
	r.rc = &transfer.Receiver{Disks: []transfer.TargetDisk{tgt}, Finalize: func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		atomic.AddInt32(&r.finalRuns, 1)
		select {
		case release := <-r.gate:
			release <- struct{}{} // tell the test we are inside
			<-release
		default:
		}
		return "adapted", nil
	}}
	return r
}

func (r *rehearsal) api(t *testing.T, method, path string, body interface{}) map[string]interface{} {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, r.admin+path, rd)
	req.Header.Set("Authorization", "Bearer "+r.m.AdminToken())
	req.Header.Set("X-Hcimig", "1")
	resp, err := r.hc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var out map[string]interface{}
	json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 {
		t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, out)
	}
	return out
}

func (r *rehearsal) code(t *testing.T, kind string) string {
	return r.api(t, "POST", "/api/wan/codes", map[string]interface{}{"for": kind})["code"].(string)
}

// startNodes starts the remote source (managedAgent, as "hcimig agent
// --manager <public URL> --image src.img" would) and the destination VM.
func (r *rehearsal) startNodes(t *testing.T) {
	srcCode, rcvCode := r.code(t, "linux"), r.code(t, "other")
	a := agentFlags{blockKB: 256, workers: 2, retries: 0, manager: r.publicURL, enroll: srcCode, name: "remote-src"}
	a.images = multi{r.srcImg}
	a.log.noSpool = true
	src := localSource(source.Options{Images: a.images})
	if r.source != nil {
		r.source(src)
	}
	go managedAgent(&a, src)

	c := newMgrClient(r.publicURL, rcvCode)
	srv := &receiver.Server{R: r.rc, Trace: tl(), Dial: c.dialer().Dial}
	go srv.Relay("")
	go c.loop(func() *manager.RegisterReq {
		return &manager.RegisterReq{Kind: "receiver", Name: "vm-remote", Version: "e2e", MACs: []string{"52:54:00:aa:bb:cc"}, DiskMB: []int64{e2eSize >> 20}, DiskData: []bool{false}}
	}, func() interface{} { return r.rc.Status() }, func(cmd manager.Command) {
		if cmd.Cmd == "serve" {
			srv.SetPass(cmd.Pass)
			srv.SetJob(cmd.Job, cmd.Token, cmd.Relay)
		}
	})
	r.waitFor(t, "both remote nodes enrolled", 20*time.Second, func() bool {
		n := 0
		for _, x := range r.m.WANView()["remote_nodes"].([]map[string]interface{}) {
			if x["online"] == true {
				n++
			}
		}
		return n == 2
	})
}

func (r *rehearsal) waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (r *rehearsal) job(t *testing.T) map[string]interface{} {
	st := r.api(t, "GET", "/api/state", nil)
	for _, x := range st["jobs"].([]interface{}) {
		j := x.(map[string]interface{})
		if j["id"] == r.jobID {
			return j
		}
	}
	t.Fatal("job gone")
	return nil
}

func (r *rehearsal) setupJob(t *testing.T, limitMbps int) {
	st := r.api(t, "GET", "/api/state", nil)
	for _, x := range st["nodes"].([]interface{}) {
		n := x.(map[string]interface{})
		if n["kind"] == "agent" && n["name"] == "remote-src" {
			r.srcNode = n["id"].(string)
			if n["wan"] != true {
				t.Fatal("source not marked remote")
			}
		}
	}
	out := r.api(t, "POST", "/api/jobs", map[string]interface{}{"source_node": r.srcNode, "path": "relay", "limit_mbps": limitMbps, "destination": "manual"})
	r.jobID = out["id"].(string)
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/provision", nil)
	r.waitFor(t, "destination VM bound", 10*time.Second, func() bool { return r.job(t)["state"] == "ready" })
}

func passesOf(j map[string]interface{}) []map[string]interface{} {
	var out []map[string]interface{}
	ps, _ := j["passes"].([]interface{})
	for _, p := range ps {
		out = append(out, p.(map[string]interface{}))
	}
	return out
}

func TestWANRehearsal(t *testing.T) {
	if testing.Short() {
		t.Skip("rehearsal")
	}
	r := newRehearsal(t)
	r.startNodes(t)
	r.setupJob(t, 24) // 12 MiB at 24 Mbit/s: about 4 s, long enough to cut it

	// Pass 1 through the forwarder and the upgraded relay; the link breaks
	// in the middle.
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "data to flow", 20*time.Second, func() bool { return r.rc.Status().Phase == "syncing" })
	time.Sleep(1500 * time.Millisecond)
	if st := r.job(t)["state"]; st != "syncing" {
		t.Fatalf("pass 1 is %s before the cut", st)
	}
	r.fwd.kill()
	time.Sleep(1500 * time.Millisecond)
	r.fwd.start(t)

	// The failure reaches the manager when the link is back, is classified
	// as network, and the automatic try copies the rest.
	r.waitFor(t, "the automatic retry to finish", 60*time.Second, func() bool {
		j := r.job(t)
		return j["state"] == "synced"
	})
	j := r.job(t)
	ps := passesOf(j)
	if len(ps) < 2 {
		t.Fatalf("passes: %v", ps)
	}
	first, last := ps[0], ps[len(ps)-1]
	t.Logf("first pass: %v", first)
	if first["ok"] == true || !networkLike(fmt.Sprint(first["error"])) {
		t.Fatalf("first pass: ok=%v error=%v", first["ok"], first["error"])
	}
	if last["ok"] != true || last["retry"] == nil {
		t.Fatalf("last pass: %v", last)
	}
	changed := int64(last["changed"].(float64))
	if changed <= 0 || changed >= e2eSize {
		t.Fatalf("the retry sent %d of %d bytes: not only the missing blocks", changed, e2eSize)
	}
	t.Logf("pass 1 cut, %d passes; the automatic try %v sent %d of %d bytes", len(ps), last["retry"], changed, e2eSize)
	a, _ := os.ReadFile(r.srcImg)
	b, _ := os.ReadFile(r.dstImg)
	if !bytes.Equal(a, b) {
		t.Fatal("the copy differs from the source")
	}
	retryEvents := 0
	for _, e := range r.m.Trace().Recent(20000) {
		if e.Step == "pass.retry" {
			retryEvents++
		}
	}
	if retryEvents < 2 {
		t.Fatalf("retry not in the trail (%d events)", retryEvents)
	}

	// The next copy would take a minute and a half. A person lifts its limit: it hears of that with the
	// answer to a report, and goes on at once.
	set := func(times string) {
		r.api(t, "POST", "/api/jobs/"+r.jobID+"/settings?arg="+url.QueryEscape(`{"times":`+times+`}`), nil)
	}
	for i := 1 << 20; i < len(a); i++ {
		a[i] ^= 0x5a
	}
	if err := os.WriteFile(r.srcImg, a, 0o600); err != nil {
		t.Fatal(err)
	}
	set(`{"rest":"limit","mbps":1}`)
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "a report of the copy", 20*time.Second, func() bool {
		s, _ := r.job(t)["speed_now"].(map[string]interface{})
		return s["do"] == "limit" && s["mbps"] == 1.0 && s["later"] == nil && r.rc.Status().Phase == "syncing"
	})
	set(`null`)
	r.waitFor(t, "the copy without its limit", 30*time.Second, func() bool { return r.job(t)["state"] == "synced" })
	if !bytes.Equal(a, mustRead(r.dstImg)) {
		t.Fatal("the copy whose limit was lifted differs from the source")
	}

	// Cutover; the link breaks while the guest is being adapted. The
	// automatic try gets the result of that adaptation and the VM is
	// switched once.
	release := make(chan struct{})
	r.gate <- release
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/cutover", nil)
	select {
	case <-release:
	case <-time.After(30 * time.Second):
		t.Fatal("the final pass never reached the adaptation")
	}
	r.fwd.kill()
	time.Sleep(300 * time.Millisecond)
	release <- struct{}{}
	time.Sleep(700 * time.Millisecond)
	r.fwd.start(t)
	r.waitFor(t, "the cutover to finish", 60*time.Second, func() bool { return r.job(t)["state"] == "done" })
	if n := atomic.LoadInt32(&r.finalRuns); n != 1 {
		t.Fatalf("the guest was adapted %d times", n)
	}
	switches := 0
	for _, e := range r.m.Trace().Recent(20000) {
		if e.Step == "boot.switch-to-disk" && e.Job == r.jobID {
			switches++
		}
	}
	if switches != 1 {
		t.Fatalf("switched %d times", switches)
	}
	if !bytes.Equal(a, mustRead(r.dstImg)) {
		t.Fatal("the copy differs after cutover")
	}
}

func mustRead(p string) []byte { b, _ := os.ReadFile(p); return b }

func networkLike(s string) bool {
	l := strings.ToLower(s)
	for _, w := range []string{"eof", "reset", "closed", "broken pipe", "timeout", "giving up"} {
		if strings.Contains(l, w) {
			return true
		}
	}
	return false
}

func TestWANThroughProxy(t *testing.T) {
	if testing.Short() {
		t.Skip("rehearsal")
	}
	const proxyPW = "Prx-Pa55word-778899"
	r := newRehearsal(t)
	p := newProxy(t, "mig", proxyPW)
	setProxy("http://mig:" + proxyPW + "@" + p.addr)
	defer func() { proxySet(""); os.Unsetenv("HCIMIG_PROXY") }()
	r.startNodes(t)
	r.setupJob(t, 0)
	r.api(t, "POST", "/api/jobs/"+r.jobID+"/sync", nil)
	r.waitFor(t, "the pass through the proxy", 60*time.Second, func() bool { return r.job(t)["state"] == "synced" })
	if !bytes.Equal(mustRead(r.srcImg), mustRead(r.dstImg)) {
		t.Fatal("copy differs")
	}
	if atomic.LoadInt32(&p.tunnels) < 3 {
		t.Fatalf("only %d tunnels through the proxy", p.tunnels)
	}

	// Without proxy authentication: refused by the proxy; a proxy without
	// authentication works; a wrong fingerprint through the proxy is refused.
	pub := strings.TrimPrefix(strings.SplitN(r.publicURL, "#", 2)[0], "https://")
	relay := "https://" + pub + "/api/node/relay#sha256="
	fp := strings.SplitN(r.publicURL, "#sha256=", 2)[1]
	noAuth, _ := url.Parse("http://" + p.addr)
	d := &proto.Dialer{Proxy: func(string) (*url.URL, error) { return noAuth, nil }, Node: func() string { return "x:y" }}
	if _, _, err := d.Dial(relay+fp, 5*time.Second); err == nil || !strings.Contains(err.Error(), "407") {
		t.Fatalf("missing proxy auth: %v", err)
	}
	open := newProxy(t, "", "")
	ou, _ := url.Parse("http://" + open.addr)
	d = &proto.Dialer{Proxy: func(string) (*url.URL, error) { return ou, nil }, Node: func() string { return "x:y" }}
	if _, _, err := d.Dial(relay+fp, 5*time.Second); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("proxy without auth, unknown node: want the manager's 401, got %v", err)
	}
	if _, _, err := d.Dial(relay+strings.Repeat("0", 64), 5*time.Second); err == nil || !strings.Contains(err.Error(), "fingerprint") {
		t.Fatalf("wrong fingerprint through the proxy: %v", err)
	}

	// The proxy password is in no event, log or state file.
	for _, e := range append(tl().Recent(50000), r.m.Trace().Recent(50000)...) {
		bb, _ := json.Marshal(e)
		if bytes.Contains(bb, []byte(proxyPW)) {
			t.Fatalf("proxy password in an event: %s", bb)
		}
	}
	time.Sleep(300 * time.Millisecond)
	filepath.Walk(filepath.Join(r.dir, "data"), func(path string, fi os.FileInfo, err error) error {
		if fi != nil && !fi.IsDir() && bytes.Contains(mustRead(path), []byte(proxyPW)) {
			t.Errorf("proxy password in %s", path)
		}
		return nil
	})
	if s := trace.Redact("proxy http://mig:" + proxyPW + "@host:3128 failed"); strings.Contains(s, proxyPW) {
		t.Fatalf("redaction: %s", s)
	}
}
