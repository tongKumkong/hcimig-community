package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/transfer"
)

// The adaptation's RESULT line about a Windows system's fixed IP settings
// is kept with the pass and shown on the job after the cutover; a result
// that leaves work for the engineer is also a line in the job's log.
func TestNetworkResultOnTheJob(t *testing.T) {
	if got := networkResult("[finalize] RESULT virtio=yes\n[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)\n"); got != "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)" {
		t.Fatalf("parsed %q", got)
	}
	if got := networkResult("[finalize] RESULT virtio=yes"); got != "" {
		t.Fatalf("no line: %q", got)
	}
	var got dest.BootOptions
	dest.Register("net-test", func(map[string]string) (dest.Driver, error) { return recDriver{&got}, nil })
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Dests["n"] = &Destination{Name: "n", Driver: "net-test"}
	cut := func(id, log string) *Job {
		j := &Job{ID: id, Name: id, Destination: "n", State: "cutover", StartDest: true,
			VM: &dest.VM{ID: "1", Name: id}, Spec: &dest.VMSpec{Name: id}, Passes: []Pass{{Final: true}}}
		m.Jobs[id] = j
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: log}, "")
		if j.State != "done" {
			t.Fatalf("%s: state %q (%s)", id, j.State, j.Detail)
		}
		return j
	}
	j := cut("sched", "[finalize] RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)\n[finalize] RESULT tools=scheduled")
	if p := j.Passes[len(j.Passes)-1]; p.Network != "scheduled (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)" {
		t.Fatalf("pass: %q", p.Network)
	}
	if !strings.Contains(j.Detail, "fixed IP settings: the new system sets them at its first start (Ethernet0: 192.0.2.10/24 gw 192.0.2.1)") {
		t.Fatalf("detail: %q", j.Detail)
	}
	if !strings.Contains(j.Detail, "hcimig-net.log; this system does not report it: look at its network cards on the VM's console") {
		t.Fatalf("a system that will not say what it set: %q", j.Detail)
	}
	// The tools note is rewritten as the platform answers; the network
	// note stays.
	j.Tools, j.ToolsSince = "waiting", func() *time.Time { n := time.Now(); return &n }()
	m.toolsAnswer(j, true, nil)
	if !strings.Contains(j.Detail, netScheduled) || !strings.Contains(j.Detail, "; guest tools: installed, seen at ") {
		t.Fatalf("after the tools answer: %q", j.Detail)
	}
	j = cut("blind", "[finalize] RESULT network=not-restored (this VM has 2 network cards and nothing says which fixed configuration belongs to which card)")
	if !strings.Contains(j.Detail, "fixed IP settings: not given back (this VM has 2 network cards") || !strings.Contains(strings.Join(j.Log, "\n"), "set the fixed IP settings yourself") {
		t.Fatalf("not restored: %q %v", j.Detail, j.Log)
	}
	if j = cut("dhcp", "[finalize] RESULT network=dhcp (nothing to restore)"); !strings.Contains(j.Detail, "IP settings: DHCP, as on the source") || strings.Contains(strings.Join(j.Log, "\n"), "set the fixed IP settings yourself") {
		t.Fatalf("dhcp: %q", j.Detail)
	}
	if j = cut("linux", "[finalize] RESULT virtio=yes"); strings.Contains(j.Detail, "IP settings") {
		t.Fatalf("a Linux system has no such note: %q", j.Detail)
	}
}

// The Settings switch reaches the adaptation as restore_ip=0, and only the
// final pass carries it.
func TestRestoreIPSwitch(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	if code, out := api(t, m, srv, "GET", "/api/options", nil); code != 200 || out["restore_ip"] != true {
		t.Fatalf("default: %d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/options", map[string]bool{"restore_ip": false}); code != 200 || out["restore_ip"] != false {
		t.Fatalf("switch off: %d %v", code, out)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.Options.NoRestoreIP {
		t.Fatal("not kept in the options")
	}
	src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
	rcv := &Node{ID: "r", Kind: "receiver", Name: "vm", LastSeen: time.Now(), IPs: []string{"192.0.2.9"}}
	m.Nodes["s"], m.Nodes["r"] = src, rcv
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", Receiver: "r", State: "ready", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	opts := func(final bool) map[string]string {
		t.Helper()
		src.queue = nil
		j.State = "ready"
		if err := m.startPass(j, final); err != nil {
			t.Fatal(err)
		}
		for _, c := range src.queue {
			if c.Cmd == "sync" {
				return c.Options
			}
		}
		t.Fatal("no sync command")
		return nil
	}
	if o := opts(false); o["restore_ip"] != "" {
		t.Fatalf("a copy pass carries it: %v", o)
	}
	if o := opts(true); o["restore_ip"] != "0" || o["restore_ip_why"] != "" {
		t.Fatalf("switched off in Settings, the cutover does not say so (or names another reason): %v", o)
	}
	m.Options.NoRestoreIP = false
	if o := opts(true); o["restore_ip"] != "" {
		t.Fatalf("on (the default), nothing is sent: %v", o)
	}
	j.Params = map[string]string{"restore_ip": "off"}
	if o := opts(true); o["restore_ip"] != "0" || o["restore_ip_why"] != "job" {
		t.Fatalf("off for one job, and said as that: %v", o)
	}
}
