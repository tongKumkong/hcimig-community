package manager

// Contract server: the manager's real HTTP handler on 127.0.0.1, with the
// fakes of the Go tests and a filled state, for the console's contract run
// (internal/manager/webtest/contract.js). Skipped unless HCIMIG_CONTRACT=1.
//
// contract.js builds it for this machine and starts it:
//
//	GOOS=darwin GOARCH=arm64 scripts/go.sh test -c -o build/contract/manager.test ./internal/manager/
//	HCIMIG_CONTRACT=1 HCIMIG_CONTRACT_N=3000 build/contract/manager.test -test.run '^TestContractServer$' -test.v
//
// It prints one line "CONTRACT-READY <url> <admin token>" and serves until
// its standard input closes. Nothing leaves 127.0.0.1: every platform
// connection points at a closed port there, and SCP is the fake of
// internal/scp/scptest (also on 127.0.0.1). Only this file was added for
// it; it reuses scpSetup (scp_test.go) and scaleFill (scale_test.go).

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/scp/scptest"
)

func TestContractServer(t *testing.T) {
	if os.Getenv("HCIMIG_CONTRACT") != "1" {
		t.Skip("contract server: set HCIMIG_CONTRACT=1 (internal/manager/webtest/contract.js does)")
	}
	n := 20
	if v, err := strconv.Atoi(os.Getenv("HCIMIG_CONTRACT_N")); err == nil && v > 0 {
		n = v
	}
	m, f := scpSetup(t, t.TempDir())
	// HCIMIG_CONTRACT_EMPTY=1 (the walk-through, webtest/walk.js): a new
	// manager. The HCI connection and its destination stay (signing in to
	// HCI reaches the platform, which no fake here answers); the SCP
	// connection is left for the person to add (the fake answers it).
	empty := os.Getenv("HCIMIG_CONTRACT_EMPTY") == "1"
	if empty {
		m.mu.Lock()
		delete(m.Conns, "scp")
		m.mu.Unlock()
		fmt.Printf("CONTRACT-SCP %s %s\n", f.URL(), f.Fingerprint())
	} else {
		scaleFill(m, n)
		contractFixtures(m)
	}
	vms := 240
	if v, err := strconv.Atoi(os.Getenv("HCIMIG_CONTRACT_VMS")); err == nil && v > 0 {
		vms = v
	}
	// vCenter: the VM list and tree come from the Go tests' listKind, the
	// same 240 VMs on every vSphere connection; no agent is attached.
	var rows []vmRow
	for i := 0; i < vms; i++ {
		rows = append(rows, vmRow{Ref: fmt.Sprintf("vm-%d", 5000+i), Name: fmt.Sprintf("inv-%04d", i), Power: "poweredOn",
			Origin: &Origin{Datacenter: "DC1", Cluster: fmt.Sprintf("cl-%d", i%6), Host: fmt.Sprintf("esx-%02d.dc1.example.local", i%24),
				Folder: []string{"Apps", "Finance/Web", "Ops"}[i%3], Networks: []string{"VM Network"}, Datastores: []string{"ds-1"}}})
	}
	var calls int32
	old := connKinds["vsphere"]
	connKinds["vsphere"] = listKind{rows: &rows, calls: &calls}
	t.Cleanup(func() { connKinds["vsphere"] = old })
	m.attachFn = func(c *Connection, ref, name string) error {
		if empty {
			return nil // the walk-through: the machine waits for its reader
		}
		return errors.New("the contract run attaches no agent to " + name)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: m.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	fmt.Printf("CONTRACT-READY http://%s %s\n", ln.Addr(), m.Admin)
	io.Copy(io.Discard, os.Stdin)
	srv.Close()
}

// contractFixtures: no address outside 127.0.0.1, and the states a page
// must show that scaleFill does not make (a hand-over to SCP that failed,
// one that is done, a machine in a wave of the contract run).
func contractFixtures(m *Manager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Notifications and cutover hooks: one of each kind, so that every
	// field the console reads of them is in an answer. Nothing is sent:
	// the notifier is not started and no cutover runs here.
	sent := time.Now().Add(-time.Hour)
	m.Notify = &NotifySettings{Destinations: []*NotifyDest{
		{ID: "nd-chat", Name: "ops chat", Kind: "webhook", Where: outWhere("https://chat.example.invalid/hook/contract"), Created: sent, By: "admin"},
		{ID: "nd-mail", Name: "ops mail", Kind: "email", Events: []string{"problem"}, Host: "relay.example.invalid", Port: 587, TLS: "starttls", From: "hcimig@example.invalid", To: []string{"ops@example.invalid"}, Created: sent, By: "admin"},
	}}
	m.secrets = map[string]string{"notify/nd-chat/url": "https://chat.example.invalid/hook/contract", "notify/nd-chat/secret": "contract",
		hookSecretName("global", hookStart, "url"): "https://automation.example.invalid/hook/contract"}
	m.ntf.dest = map[string]*notifyDestState{"nd-chat": {last: &NotifyResult{At: sent, OK: true, Kind: "cutover.done"}, sent: []time.Time{sent.Add(30 * time.Minute)}},
		"nd-mail": {last: &NotifyResult{At: sent, Kind: "machine.failed", Error: "the relay did not answer within 15s"}, held: 2}}
	m.Hooks = &HookSettings{Global: HookSet{hookStart: {Where: outWhere("https://automation.example.invalid/hook/contract"), Set: sent, By: "admin"}}}
	for name, c := range m.Conns {
		if name == "scp" || name == "hci-a" {
			continue
		}
		c.URL = "https://127.0.0.1:9"
		// Their certificates were accepted, as on a site in use: a
		// connection without one (hci-a here) also says so on its card.
		c.Thumbprint = strings.Repeat("ab", 32)
	}
	var done []*Job
	for _, j := range m.Jobs {
		if j.State == "done" {
			done = append(done, j)
		}
	}
	at := time.Now().Add(-20 * time.Minute)
	for i, j := range done {
		if i >= 2 {
			break
		}
		j.Target = &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, PoolName: "Pool-A", TenantName: "tenant-one"}
		j.SCP = &Handover{Connection: "scp", State: "done", ServerID: "srv-contract-" + strconv.Itoa(i), Allocated: true, Placed: true, Started: true, Seconds: 41, At: &at}
		if i == 0 {
			j.SCP = &Handover{Connection: "scp", State: "failed", Error: "SCP refused the allocation: the quota of tenant-one in Pool-A is used up", At: &at, Pending: true}
		}
	}
	// Times and speed: something of each kind that the pages show. A wave gets its own through
	// the API. No time without copies: every machine is to do what the walk asks of it.
	set := time.Now().Add(-time.Hour)
	m.Options.Times = &Times{Rest: doAuto, Rows: []TimeRow{{Days: []string{"mon", "tue", "wed", "thu", "fri"}, From: "08:00", To: "18:00", Do: doLimit, Mbps: 2000}}, Zone: "UTC", Set: set}
	m.Conns["vc-000"].Times = &Times{Rest: doLimit, Mbps: 800, Set: set}
	m.Dests["dest-hci-001"].Times = &Times{Rest: doFull, Set: set}
	// Compare every block: one machine with such a copy due, one with its
	// result (the second and third in sync, by id order).
	var synced []*Job
	for _, j := range m.Jobs {
		if j.State == "synced" {
			synced = append(synced, j)
		}
	}
	sort.Slice(synced, func(a, b int) bool { return synced[a].ID < synced[b].ID })
	if len(synced) > 2 {
		synced[1].RehashNext = true
		synced[2].Passes = append(synced[2].Passes, Pass{Start: at, Seconds: 600, Rehash: true, OK: true, Compared: 64 << 30, Changed: 12 << 20, Wire: 4 << 20, Finalized: false})
	}
	// A VMware VM read through a collector, not set up yet: its set-up page
	// shows its system, size and disks (the lean console lists it short).
	m.Nodes["contract-free-vm"] = &Node{ID: "contract-free-vm", Kind: "agent", Name: "contract-free-vm", Via: "collector-contract", Remote: "192.0.2.80", LastSeen: time.Now(),
		Machine: &inventory.Machine{Platform: "vmware", OS: "Ubuntu 22.04", Firmware: "bios", CPUs: 4, MemoryMB: 8192,
			Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30, Boot: true}, {Name: "Hard disk 2", Size: 1 << 30}}}, wake: make(chan struct{}, 1)}
	m.gen++
}
