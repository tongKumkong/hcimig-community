package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// ---------------------------------------------------------------------------
// The relay: who may join a job

// relayEnds parks receivers and sends frames through m.relayConn over
// in-memory pipes, as the new VM and the source do over TLS.
type relayEnds struct {
	t  *testing.T
	m  *Manager
	fp string
}

func newRelayEnds(t *testing.T, m *Manager) *relayEnds {
	m.mu.Lock()
	if m.fp == "" {
		m.fp = "relay-test-fp"
	}
	fp := m.fp
	m.mu.Unlock()
	return &relayEnds{t: t, m: m, fp: fp}
}

// join opens a relay connection with role and token; nil, err when the
// manager refuses it.
func (r *relayEnds) join(role, job, tok string) (*proto.Conn, net.Conn, error) {
	a, b := net.Pipe()
	go r.m.relayConn(b, "raw", 3*time.Second)
	pc := proto.NewConn(a)
	if err := proto.ClientHandshake(pc, role, job, tok, r.fp); err != nil {
		a.Close()
		return nil, nil, err
	}
	time.Sleep(50 * time.Millisecond) // the receiver is parked
	return pc, a, nil
}

func (r *relayEnds) send(job, tok, val string) error {
	pc, _, err := r.join(proto.RoleSender, job, tok)
	if err != nil {
		return err
	}
	go pc.WriteJSON(map[string]string{"block": val})
	return nil
}

func readBlock(pc *proto.Conn, c net.Conn) string {
	c.SetDeadline(time.Now().Add(3 * time.Second))
	var got map[string]string
	if err := pc.ReadJSON(&got); err != nil {
		return "ERR(" + err.Error() + ")"
	}
	return got["block"]
}

func servedToken(t *testing.T, n *Node) string {
	t.Helper()
	for i := len(n.queue) - 1; i >= 0; i-- {
		if n.queue[i].Cmd == "serve" {
			return n.queue[i].Token
		}
	}
	t.Fatalf("%s was not served", n.ID)
	return ""
}

// A job's token ends with the new VM it was given to: after the new VM is
// made again on another destination, a holder of the earlier token can
// neither park as the receiver nor send, a connection parked with it is
// closed, and the new VM bound on the other destination takes the copy
// end to end with the token it was served.
func TestRelayTokenEndsWithTheNewVMItWasFor(t *testing.T) {
	var removed []string
	var drvErr error
	dest.Register("b2-remake", func(map[string]string) (dest.Driver, error) {
		return removeDriver{removed: &removed, err: &drvErr}, nil
	})
	m, _ := testManager(t)
	r := newRelayEnds(t, m)
	m.mu.Lock()
	m.Dests["destA"] = &Destination{Name: "destA", Driver: "b2-remake", Params: map[string]string{"storage": "ds-1"}}
	m.Dests["destB"] = &Destination{Name: "destB", Driver: "b2-remake", Params: map[string]string{"storage": "ds-9"}}
	mapNode(m, "s1", "erp-01", &Origin{})
	ra := &Node{ID: "rcv-a", Name: "vm-on-destA", Kind: "receiver", JobID: "a", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[ra.ID] = ra
	j := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "destA", State: "synced", Receiver: "rcv-a",
		Spec: &dest.VMSpec{Name: "a", NICs: []dest.NICSpec{{}}}, VM: &dest.VM{ID: "7", Name: "a"}, Made: &MadeWith{Storage: "ds-1"},
		Passes: []Pass{{OK: true, Start: time.Now()}}, PassNo: 1, Token: proto.NewToken()}
	m.Jobs["a"] = j
	m.serve(j, ra)
	tokA := servedToken(t, ra)
	m.mu.Unlock()

	// The new VM on destA waits for a copy.
	parkedA, ca, err := r.join(proto.RoleReceiver, "a", tokA)
	if err != nil {
		t.Fatalf("the bound new VM was refused: %v", err)
	}
	if _, err := m.SetTargetRemake("a", &Target{Destination: "destB"}, nil); err != nil {
		t.Fatalf("remake: %v", err)
	}
	if got := readBlock(parkedA, ca); !strings.HasPrefix(got, "ERR(") {
		t.Fatalf("the deleted VM's parked connection is still open: %q", got)
	}
	m.mu.Lock()
	if j.Token == tokA || j.Token == "" {
		m.mu.Unlock()
		t.Fatal("the token was not renewed when the new VM was made again")
	}
	m.mu.Unlock()
	// No receiver is bound yet: nobody parks, not even with the new token.
	m.mu.Lock()
	cur := j.Token
	m.mu.Unlock()
	if _, _, err := r.join(proto.RoleReceiver, "a", cur); err == nil {
		t.Fatal("a receiver parked while the job has no new VM")
	}

	// The new VM on destB reports in and is bound.
	m.mu.Lock()
	rb := &Node{ID: "rcv-b", Name: "vm-on-destB", Kind: "receiver", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rb.ID] = rb
	j.State, j.VM = "provisioned", &dest.VM{ID: "8", Name: "a"}
	m.bind(j, rb)
	tokB := servedToken(t, rb)
	srcTok := j.Token // what the source's next copy order carries (startPass)
	m.mu.Unlock()
	if tokB != srcTok || tokB == tokA {
		t.Fatalf("served %q, source gets %q, earlier %q", tokB, srcTok, tokA)
	}

	// The holder of the earlier token: refused in either role, before and
	// after the new VM parks.
	if _, _, err := r.join(proto.RoleReceiver, "a", tokA); err == nil {
		t.Fatal("the earlier token parked as the receiver")
	}
	legit, lc, err := r.join(proto.RoleReceiver, "a", tokB)
	if err != nil {
		t.Fatalf("the new VM on destB was refused: %v", err)
	}
	if _, _, err := r.join(proto.RoleReceiver, "a", tokA); err == nil {
		t.Fatal("the earlier token displaced the new VM")
	}
	if err := r.send("a", tokA, "stale"); err == nil {
		t.Fatal("the earlier token was let in as the sender")
	}
	if err := r.send("a", srcTok, "source-disk-bytes"); err != nil {
		t.Fatalf("the source was refused: %v", err)
	}
	if got := readBlock(legit, lc); got != "source-disk-bytes" {
		t.Fatalf("the new VM on destB got %q", got)
	}
}

// A finished migration takes no copy through the relay: its new VM and its
// source are refused with the token they had.
func TestRelayRefusesAFinishedJob(t *testing.T) {
	m, _ := testManager(t)
	r := newRelayEnds(t, m)
	m.mu.Lock()
	mapNode(m, "s1", "erp-01", &Origin{})
	rcv := &Node{ID: "rcv", Kind: "receiver", JobID: "a", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "manual", State: "synced", Receiver: "rcv", Token: proto.NewToken()}
	m.Jobs["a"] = j
	tok := j.Token
	m.mu.Unlock()
	if _, _, err := r.join(proto.RoleReceiver, "a", tok); err != nil {
		t.Fatalf("before the end: %v", err)
	}
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	if _, _, err := r.join(proto.RoleReceiver, "a", tok); err == nil {
		t.Fatal("a receiver parked for a finished migration")
	}
	if err := r.send("a", tok, "x"); err == nil {
		t.Fatal("a sender joined a finished migration")
	}
}

// Restarting the new VM from the current boot image gives the job a new
// token: the earlier boot image's holder is refused, and the new VM, when
// it reports in again, is served the new one. Its reporting in again
// without a restart (a reboot) keeps the token, and a copy that is already
// joined is not cut off when the token is renewed.
func TestReimageRenewsTheTokenAndAReportKeepsIt(t *testing.T) {
	var n int32
	dest.Register("b2-reimage", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &n}, nil })
	m, _ := testManager(t)
	r := newRelayEnds(t, m)
	m.mu.Lock()
	m.Dests["d"] = &Destination{Name: "d", Driver: "b2-reimage"}
	mapNode(m, "s1", "erp-01", &Origin{})
	rcv := &Node{ID: "rcv", Kind: "receiver", Name: "vm-a", JobID: "a", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[rcv.ID] = rcv
	j := &Job{ID: "a", Name: "a", SourceNode: "s1", Destination: "d", State: "synced", Receiver: "rcv", VM: &dest.VM{ID: "1", Name: "a"},
		Spec: &dest.VMSpec{Name: "a"}, Passes: []Pass{{OK: true, Start: time.Now()}}, PassNo: 1, Token: proto.NewToken()}
	m.Jobs["a"] = j
	m.matchReceiver(rcv) // reports in again (a reboot): same token
	tok := servedToken(t, rcv)
	m.mu.Unlock()
	if tok != j.Token {
		t.Fatal("reporting in again changed the token")
	}

	// A copy that is joined (receiver parked, sender spliced onto it).
	legit, lc, err := r.join(proto.RoleReceiver, "a", tok)
	if err != nil {
		t.Fatal(err)
	}
	spc, _, err := r.join(proto.RoleSender, "a", tok)
	if err != nil {
		t.Fatal(err)
	}
	go spc.WriteJSON(map[string]string{"block": "first"})
	if got := readBlock(legit, lc); got != "first" {
		t.Fatalf("the copy was not joined: %q", got)
	}
	m.mu.Lock()
	m.newJobToken(j, "a test")
	m.mu.Unlock()
	go spc.WriteJSON(map[string]string{"block": "still-flowing"})
	if got := readBlock(legit, lc); got != "still-flowing" {
		t.Fatalf("a joined copy was cut off when the token was renewed: %q", got)
	}

	m.mu.Lock()
	j.Token = tok
	m.mu.Unlock()
	if err := m.Action("a", "reimage", ""); err != nil {
		t.Fatalf("reimage: %v", err)
	}
	m.mu.Lock()
	renewed := j.Token
	rcv.queue = nil
	rcv.LastSeen = time.Now()
	m.matchReceiver(rcv) // the restarted VM reports in
	served := servedToken(t, rcv)
	m.mu.Unlock()
	if renewed == tok || served != renewed {
		t.Fatalf("after the restart: token %q (was %q), served %q", renewed, tok, served)
	}
	if _, _, err := r.join(proto.RoleReceiver, "a", tok); err == nil {
		t.Fatal("the earlier boot image's token still parks")
	}
	if _, _, err := r.join(proto.RoleReceiver, "a", served); err != nil {
		t.Fatalf("the restarted new VM was refused: %v", err)
	}
}

// ---------------------------------------------------------------------------
// A connection without a pinned certificate

// recordingESX is the vSphere stand-in behind a server whose certificate
// is not the pinned one; it records whether the password reached it.
func recordingESX(t *testing.T) (*esxFake, *httptest.Server, func() bool) {
	f := &esxFake{vms: map[string]*esxVM{}, puts: map[string][]byte{}, fail: map[string]int{}}
	var mu sync.Mutex
	got := false
	mux := http.NewServeMux()
	mux.HandleFunc("/sdk", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte(esxPW)) {
			mu.Lock()
			got = true
			mu.Unlock()
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		f.soap(w, r)
	})
	srv := httptest.NewTLSServer(mux)
	t.Cleanup(srv.Close)
	return f, srv, func() bool { mu.Lock(); defer mu.Unlock(); return got }
}

func certOf(srv *httptest.Server) string {
	sum := sha256.Sum256(srv.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

// A stored connection without a pin (added by an older release, its
// server silent while the manager started) sends its password nowhere:
// every sign-in says how to accept the certificate, the card says it needs
// attention and shows the certificate the server shows, and once an admin
// accepts that one the connection works.
func TestUnpinnedConnectionSendsNoPassword(t *testing.T) {
	m, srv := testManager(t)
	f, plat, delivered := recordingESX(t)
	c := &Connection{Name: "old-vc", Kind: "vsphere", URL: plat.URL, User: "root", password: esxPW}
	m.mu.Lock()
	m.Conns[c.Name] = c
	m.mu.Unlock()

	if _, err := m.vsphere(c); err == nil || !strings.Contains(err.Error(), "no certificate is trusted") {
		t.Fatalf("sign-in: %v", err)
	}
	if _, err := m.checkConnection("old-vc", false, checkOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := m.attachVM(c, "vm-1", "web01"); err == nil || !strings.Contains(err.Error(), "no certificate is trusted") {
		t.Fatalf("attach: %v", err)
	}
	f.mu.Lock()
	calls := len(f.calls)
	f.mu.Unlock()
	if delivered() || calls != 0 {
		t.Fatalf("the server got %d calls; password delivered: %v", calls, delivered())
	}
	_, card := api(t, m, srv, "GET", "/api/connections/old-vc", nil)
	ch, _ := card["certificate_changed"].(map[string]interface{})
	if card["certificate_unpinned"] != true || ch == nil || ch["sha256"] != certOf(plat) {
		t.Fatalf("card: %v", card)
	}
	m.mu.Lock()
	rep := m.Conns["old-vc"].Check
	m.mu.Unlock()
	if rep == nil || len(rep.Checks) == 0 || rep.Checks[0].ID != "certificate" || !strings.Contains(rep.Checks[0].Fix, "accept") {
		t.Fatalf("check: %+v", rep)
	}

	// The other kinds: the HCI destination's sign-in, an SCP client, a
	// Nutanix reader.
	m.mu.Lock()
	m.Conns["old-hci"] = &Connection{Name: "old-hci", Kind: "hci", URL: plat.URL, User: "admin", password: "pw"}
	m.Conns["old-scp"] = &Connection{Name: "old-scp", Kind: "scp", URL: plat.URL, User: "ak", password: "sk"}
	m.Conns["old-nx"] = &Connection{Name: "old-nx", Kind: "nutanix", URL: plat.URL, User: "admin", password: "pw"}
	_, perr := m.destParams(&Destination{Name: "d", Driver: "hci", Params: map[string]string{"connection": "old-hci"}}, nil)
	nx := m.Conns["old-nx"]
	m.mu.Unlock()
	if perr == nil || !strings.Contains(perr.Error(), "no certificate is trusted") {
		t.Fatalf("HCI destination: %v", perr)
	}
	if _, err := m.scpConnSnapshot("old-scp"); err == nil || !strings.Contains(err.Error(), "no certificate is trusted") {
		t.Fatalf("SCP: %v", err)
	}
	if _, err := m.nutanixClient(nx); err == nil || !strings.Contains(err.Error(), "no certificate is trusted") {
		t.Fatalf("Nutanix: %v", err)
	}

	// An admin accepts what the server shows: the connection works.
	if code, out := api(t, m, srv, "POST", "/api/connections/old-vc/certificate", map[string]string{"accept": certOf(plat)}); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	if _, err := m.vsphere(c); err != nil || !delivered() {
		t.Fatalf("after accepting: %v", err)
	}
	_, card = api(t, m, srv, "GET", "/api/connections/old-vc", nil)
	if card["certificate_unpinned"] != nil || card["certificate_changed"] != nil {
		t.Fatalf("card after accepting: %v", card)
	}
}

// A manager whose stored connection has no pin and whose server does not
// answer at the start still starts, and lists the connection as needing
// its certificate accepted.
func TestManagerStartsWithAnUnpinnedConnection(t *testing.T) {
	was := pinStartWait
	pinStartWait = 300 * time.Millisecond
	defer func() { pinStartWait = was }()
	dir := t.TempDir()
	m, err := startOn(t, dir)
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.Conns["old-vc"] = &Connection{Name: "old-vc", Kind: "vsphere", URL: "https://127.0.0.1:1", User: "u"}
	m.save()
	m.mu.Unlock()
	m.Flush()
	m.Close()
	liveManagers.Delete(dir)
	m2, err := startOn(t, dir)
	if err != nil {
		t.Fatalf("the manager did not start: %v", err)
	}
	m2.mu.Lock()
	defer m2.mu.Unlock()
	c := m2.Conns["old-vc"]
	if c == nil || c.Thumbprint != "" {
		t.Fatalf("connection: %+v", c)
	}
	if v := m2.connViewOf(c); v["certificate_unpinned"] != true {
		t.Fatalf("view: %v", v)
	}
}

// ---------------------------------------------------------------------------
// What belongs to a connection

// A connection an admin removed while machines read through it remain:
// an operator who adds a connection of the same name is refused, so it
// gains none of those machines; an admin may add the name again.
func TestRemovedConnectionNameIsNotTakenOver(t *testing.T) {
	w := newAuditWorld(t)
	var rows []vmRow
	var calls int32
	connKinds["b2-kind"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { delete(connKinds, "b2-kind") })
	w.m.mu.Lock()
	mapNode(w.m, "nLeft", "left-behind", &Origin{Site: "local", Connection: "vc-bravo"})
	w.m.mu.Unlock()
	add := `{"name":"vc-bravo","kind":"b2-kind","url":"https://127.0.0.1:1/other","user":"u","password":"p-p-p-p","thumbprint":"` + strings.Repeat("ab", 32) + `"}`

	if code, b := w.call("DELETE", "/api/connections/vc-bravo", w.m.Admin, ""); code != 200 {
		t.Fatalf("admin delete: %d %s", code, b)
	}
	code, b := w.call("POST", "/api/connections", w.opAdd, add)
	if code != 409 || !strings.Contains(b, "machines of a removed connection") {
		t.Fatalf("operator re-add of the name: %d %s", code, b)
	}
	if _, b := w.call("GET", "/api/machines", w.opAdd, ""); strings.Contains(b, "left-behind") {
		t.Fatal("the operator sees the removed connection's machine")
	}
	if code, _ := w.call("POST", "/api/jobs", w.opAdd, `{"source_node":"nLeft","destination":"dest-alpha"}`); code == 200 {
		t.Fatal("the operator made a job of the removed connection's machine")
	}
	// A name nothing uses any more is free for anyone.
	free := strings.Replace(add, "vc-bravo", "vc-new", 1)
	if code, b := w.call("POST", "/api/connections", w.opAdd, free); code != 200 {
		t.Fatalf("operator add of an unused name: %d %s", code, b)
	}
	// An admin adds the name again: its machines are with it again.
	if code, b := w.call("POST", "/api/connections", w.m.Admin, add); code != 200 {
		t.Fatalf("admin re-add: %d %s", code, b)
	}
}

// A reader enrols with the address of the platform it reads. When two
// connections have that address, the reader belongs to the one that
// started it, else to the admin's, never to whichever comes first: an
// operator's second connection with another's address gains no machine.
func TestSameAddressConnectionCapturesNoReader(t *testing.T) {
	w := newAuditWorld(t)
	var rows []vmRow
	var calls int32
	saved := connKinds["vsphere"]
	connKinds["vsphere"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { connKinds["vsphere"] = saved })
	w.m.mu.Lock()
	bravoURL := w.m.Conns["vc-bravo"].URL
	w.m.mu.Unlock()
	code, b := w.call("POST", "/api/connections", w.opAdd,
		`{"name":"op-dup","kind":"vsphere","url":"`+strings.TrimRight(bravoURL, "/")+`/","user":"op-user","password":"op-pass-x","thumbprint":"`+strings.Repeat("cd", 32)+`"}`)
	if code != 200 {
		t.Fatalf("add: %d %s", code, b)
	}
	machine := &inventory.Machine{Platform: "vmware", OS: "Debian", Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}
	for i := 0; i < 60; i++ {
		n, err := w.m.register(&RegisterReq{Kind: "agent", Name: fmt.Sprintf("bravo-%03d", i), SourceURL: bravoURL, VMRef: fmt.Sprintf("vm-%d", 500+i), Machine: machine}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		w.m.mu.Lock()
		conn := n.Conn
		w.m.mu.Unlock()
		if conn != "vc-bravo" {
			t.Fatalf("reader %s bound to %q", n.Name, conn)
		}
		if code, _ := w.call("POST", "/api/jobs", w.opAdd, `{"source_node":"`+n.ID+`","destination":"dest-alpha"}`); code == 200 {
			t.Fatalf("the operator made a job of %s", n.Name)
		}
	}
	// A reader the operator's own connection started is its own.
	conns.mu.Lock()
	if conns.children == nil {
		conns.children = map[string]*child{}
	}
	conns.children["op-dup/vm-own"] = &child{conn: "op-dup", vm: "vm-own"}
	conns.mu.Unlock()
	t.Cleanup(func() { conns.mu.Lock(); delete(conns.children, "op-dup/vm-own"); conns.mu.Unlock() })
	n, err := w.m.register(&RegisterReq{Kind: "agent", Name: "own-1", SourceURL: bravoURL, VMRef: "vm-own", Machine: machine}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	w.m.mu.Lock()
	conn := n.Conn
	w.m.mu.Unlock()
	if conn != "op-dup" {
		t.Fatalf("the operator's own reader bound to %q", conn)
	}
}

// Connections to the relay port that have not finished their handshake are
// bounded in all and per address; one that ends frees its place.
func TestRelayPendingHandshakesAreBounded(t *testing.T) {
	g := newPendingGate(3, 2)
	if !g.enter("192.0.2.1") || !g.enter("192.0.2.1") || g.enter("192.0.2.1") {
		t.Fatal("per address")
	}
	if !g.enter("192.0.2.2") || g.enter("192.0.2.3") {
		t.Fatal("in all")
	}
	g.leave("192.0.2.1")
	if !g.enter("192.0.2.3") || g.enter("192.0.2.1") {
		t.Fatal("after one ended")
	}
}
