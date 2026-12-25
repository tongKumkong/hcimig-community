package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func linuxFiles() *inventory.AgentFiles {
	return &inventory.AgentFiles{OS: "linux", Program: "/root/hcimig", Spool: "/root/.cache/hcimig/log-spool-0123456789ab", Dirs: []string{"/root/.cache/hcimig"}, InGuest: true}
}

func agentWithFiles(t *testing.T, m *Manager, name, mac string, af *inventory.AgentFiles) *Node {
	t.Helper()
	n, err := m.register(&RegisterReq{Kind: "agent", Name: name, Version: "test", AgentFiles: af, Machine: &inventory.Machine{
		Hostname: name, OS: "Debian 12", Platform: "linux", Firmware: "bios", CPUs: 2, MemoryMB: 2048,
		Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}},
		NICs:  []inventory.NIC{{Name: "eth0", MAC: mac}}}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// readyJob makes a job with a bound destination VM (manual destination),
// ready for a pass.
func readyJob(t *testing.T, m *Manager, src *Node, j *Job) (*Job, *Node) {
	t.Helper()
	j.SourceNode = src.ID
	j, err := m.CreateJob(j)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "provision", ""); err != nil {
		t.Fatal(err)
	}
	rcv, err := m.register(&RegisterReq{Kind: "receiver", Name: "vm-" + src.Name, MACs: []string{"fe:fc:fe:00:00:" + src.Name[len(src.Name)-2:]}, DiskMB: []int64{2048}, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Action(j.ID, "bind", rcv.ID); err != nil {
		t.Fatal(err)
	}
	pollCmds(t, m, rcv, nil)
	return j, rcv
}

const finalizeLogWithCleanup = `[finalize] Linux root on /dev/sda1: Debian GNU/Linux 12
[finalize] agent cleanup: removed /root/hcimig
[finalize] agent cleanup: removed /root/.cache/hcimig/log-spool-0123456789ab
[finalize] agent cleanup: not found /root/.cache/hcimig
[finalize] RESULT agent-cleanup removed=2 not-found=1 refused=0 skipped=0
[finalize] RESULT virtio=no (the disk stays on IDE)
[finalize] finished: guest adapted, no warnings
`

// atOnce: a cutover of j makes its final copy at once, also where j was never
// copied (its first copy would come before that: rounds_test.go).
func atOnce(m *Manager, j *Job) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := map[string]string{"catch_up": "off"}
	for k, v := range j.Params {
		p[k] = v
	}
	j.Params = p
}

func cutover(t *testing.T, m *Manager, src *Node, j *Job, finalizeLog string) Command {
	t.Helper()
	atOnce(m, j)
	if err := m.Action(j.ID, "cutover", ""); err != nil {
		t.Fatal(err)
	}
	cmds := pollCmds(t, m, src, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "sync" || !cmds[0].Final {
		t.Fatalf("final pass command %+v", cmds)
	}
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Done: true, Pass: cmds[0].Pass,
		Result: &transfer.SendResult{FinalizeOK: true, FinalizeLog: finalizeLog}}); err != nil {
		t.Fatal(err)
	}
	return cmds[0]
}

func hasEvent(m *Manager, step, ph string) bool {
	for _, e := range m.tr.Recent(3000) {
		if e.Step == step && (ph == "" || e.Ph == ph) {
			return true
		}
	}
	return false
}

func TestCutoverRemovesAgentBeforeShutdown(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "web01", "00:50:56:00:00:01", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{ShutdownSrc: true})
	final := cutover(t, m, src, j, finalizeLogWithCleanup)

	// The guest adaptation was told exactly which files to remove.
	o := final.Options
	if o["agent_cleanup"] != "1" || o["agent_os"] != "linux" ||
		o["agent_paths"] != "program\t/root/hcimig\nspool\t/root/.cache/hcimig/log-spool-0123456789ab\ndir\t/root/.cache/hcimig" {
		t.Fatalf("finalize options %q", o)
	}
	if j.State != "done" {
		t.Fatalf("job %s: %s", j.State, j.Detail)
	}
	// What finalize.sh said it removed inside the new VM.
	if g := j.Guest; g == nil || g.State != "removed" || len(g.Removed) != 2 || len(g.NotFound) != 1 {
		t.Fatalf("guest cleanup %+v", g)
	}
	// One uninstall that also shuts down: removal first, shutdown second,
	// and no separate shutdown command that could overtake it.
	cmds := pollCmds(t, m, src, nil)
	if len(cmds) != 1 || cmds[0].Cmd != "uninstall" || !cmds[0].Shutdown || cmds[0].Job != j.ID {
		t.Fatalf("after cutover %+v", cmds)
	}
	if r := m.Nodes[src.ID].Removal; r == nil || r.State != "removing" || r.Job != j.ID || !strings.Contains(r.Command, "--uninstall") {
		t.Fatalf("removal %+v", r)
	}
	// The agent reports and exits: recorded, node kept for the machine page.
	if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Uninstall: &UninstallResult{State: "removed", Program: "removed",
		Removed: []string{"/root/hcimig", "/root/.cache/hcimig/log-spool-0123456789ab", "/root/.cache/hcimig"}, Shutdown: "requested"}}); err != nil {
		t.Fatal(err)
	}
	n := m.Nodes[src.ID]
	if n == nil || n.Removal.State != "removed" || n.Removal.Result.Shutdown != "requested" {
		t.Fatalf("after report %+v", n)
	}
	if !hasEvent(m, "cleanup.agent", "start") || !hasEvent(m, "cleanup.agent", "ok") {
		t.Fatal("cleanup.agent not traced")
	}
	if !strings.Contains(strings.Join(j.Log, "\n"), "hcimig removed from web01") {
		t.Fatalf("job log %v", j.Log)
	}
}

func TestCutoverKeepAgentAndAgentless(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "db02", "00:50:56:00:00:02", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{ShutdownSrc: true, KeepAgent: true})
	final := cutover(t, m, src, j, "[finalize] finished\n")
	if final.Options["agent_cleanup"] != "0" || final.Options["agent_paths"] != "" {
		t.Fatalf("options %q", final.Options)
	}
	if cmds := pollCmds(t, m, src, nil); len(cmds) != 1 || cmds[0].Cmd != "shutdown-source" {
		t.Fatalf("keep agent: %+v", cmds)
	}
	if j.Guest == nil || j.Guest.State != "kept" || m.Nodes[src.ID].Removal != nil {
		t.Fatalf("keep: guest %+v removal %+v", j.Guest, m.Nodes[src.ID].Removal)
	}

	// An agentless source (nothing installed): no removal at all.
	vm := agentWithFiles(t, m, "vm03", "00:50:56:00:00:03", nil)
	j2, _ := readyJob(t, m, vm, &Job{})
	final = cutover(t, m, vm, j2, "[finalize] finished\n")
	if final.Options["agent_cleanup"] != "0" || j2.Guest != nil {
		t.Fatalf("agentless: %q %+v", final.Options, j2.Guest)
	}
	if cmds := pollCmds(t, m, vm, nil); len(cmds) != 0 {
		t.Fatalf("agentless got %+v", cmds)
	}
	if _, err := m.UninstallNode(vm.ID, false); err == nil || !strings.Contains(err.Error(), "nothing was installed") {
		t.Fatalf("agentless uninstall: %v", err)
	}
	// Finalize that never reached the step: not claimed as removed.
	src4 := agentWithFiles(t, m, "app04", "00:50:56:00:00:04", linuxFiles())
	j4, _ := readyJob(t, m, src4, &Job{})
	cutover(t, m, src4, j4, "[finalize] no Linux or Windows installation recognized\n")
	if j4.Guest == nil || j4.Guest.State != "not-run" {
		t.Fatalf("not run: %+v", j4.Guest)
	}
	// Refused or skipped paths make it partial.
	if g := guestCleanup(&Job{}, src4, "[finalize] WARN: agent cleanup: refused /etc/passwd: not named hcimig*\n[finalize] agent cleanup: skipped D:\\hcimig.exe: on drive D:\n[finalize] RESULT agent-cleanup removed=0 not-found=0 refused=1 skipped=1\n"); g.State != "partial" || len(g.Refused) != 1 || len(g.Skipped) != 1 {
		t.Fatalf("partial %+v", g)
	}
}

func TestCutoverSourceUnreachable(t *testing.T) {
	m, srv := testManager(t)
	src := agentWithFiles(t, m, "app05", "00:50:56:00:00:05", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{})
	cutover(t, m, src, j, finalizeLogWithCleanup)
	if r := m.Nodes[src.ID].Removal; r == nil || r.State != "removing" {
		t.Fatalf("%+v", r)
	}
	// It goes silent without answering.
	removalWait = 0
	defer func() { removalWait = 3 * time.Minute }()
	m.mu.Lock()
	src.LastSeen = time.Now().Add(-time.Hour)
	m.checkRemovals()
	m.mu.Unlock()
	r := m.Nodes[src.ID].Removal
	if r.State != "unreachable" || r.Command != "sudo '/root/hcimig' agent --uninstall --log-spool '/root/.cache/hcimig/log-spool-0123456789ab'" {
		t.Fatalf("unreachable %+v", r)
	}
	if !hasEvent(m, "cleanup.agent", "fail") || !strings.Contains(strings.Join(j.Log, "\n"), "--uninstall") {
		t.Fatal("not said in the trail and the job log")
	}
	// The console gets the command for every node that has agent files.
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	found := false
	for _, x := range st["nodes"].([]interface{}) {
		if nm := x.(map[string]interface{}); nm["id"] == src.ID {
			found = nm["uninstall_command"] == r.Command && nm["removal"].(map[string]interface{})["state"] == "unreachable" && nm["secret"] == nil
		}
	}
	if !found {
		t.Fatal("state view lacks uninstall_command / removal")
	}
	// Asked on demand while it is silent: refused with the command to run.
	if cmd, err := m.UninstallNode(src.ID, false); err == nil || cmd == "" || !strings.Contains(err.Error(), "not reporting") {
		t.Fatalf("offline on demand: %q %v", cmd, err)
	}
	// Silent already at cutover time: said at once.
	src6 := agentWithFiles(t, m, "app06", "00:50:56:00:00:06", linuxFiles())
	j6, _ := readyJob(t, m, src6, &Job{})
	m.mu.Lock()
	m.startUninstall(src6, j6, "", false)
	m.mu.Unlock()
	if r := m.Nodes[src6.ID].Removal; r.State != "removing" {
		t.Fatalf("%+v", r)
	}
	m.mu.Lock()
	src6.LastSeen = time.Now().Add(-time.Hour)
	m.startUninstall(src6, j6, "", false)
	m.mu.Unlock()
	if r := m.Nodes[src6.ID].Removal; r.State != "unreachable" || r.Command == "" {
		t.Fatalf("offline at cutover %+v", r)
	}
}

func TestOnDemandRemovalForgetAndRemoveAndForget(t *testing.T) {
	m, srv := testManager(t)
	// A finished migration whose source still runs.
	src := agentWithFiles(t, m, "web07", "00:50:56:00:00:07", linuxFiles())
	j, _ := readyJob(t, m, src, &Job{KeepAgent: true})
	cutover(t, m, src, j, "")
	pollCmds(t, m, src, nil)
	if code, out := api(t, m, srv, "POST", "/api/nodes/"+src.ID+"/uninstall?forget=1", nil); code != 400 || !strings.Contains(out["error"].(string), "belongs to a migration") {
		t.Fatalf("forget a job's source: %d %v", code, out)
	}
	if code, out := api(t, m, srv, "POST", "/api/nodes/"+src.ID+"/uninstall", nil); code != 200 {
		t.Fatalf("remove agent: %d %v", code, out)
	}
	if cmds := pollCmds(t, m, src, nil); len(cmds) != 1 || cmds[0].Cmd != "uninstall" || cmds[0].Shutdown {
		t.Fatalf("%+v", cmds)
	}
	if code, out := api(t, m, srv, "POST", "/api/nodes/"+src.ID+"/uninstall", nil); code != 400 || !strings.Contains(out["error"].(string), "already") {
		t.Fatalf("twice: %d %v", code, out)
	}
	m.report(src.ID, src.Secret, &Report{Uninstall: &UninstallResult{State: "partial", Program: "removed", Left: []string{"/root/.cache/hcimig: not empty, kept (other)"}}})
	if r := m.Nodes[src.ID].Removal; r == nil || r.State != "partial" || m.Nodes[src.ID] == nil {
		t.Fatalf("partial %+v", r)
	}

	// Not during a copy.
	busy := agentWithFiles(t, m, "db08", "00:50:56:00:00:08", linuxFiles())
	jb, _ := readyJob(t, m, busy, &Job{})
	m.Action(jb.ID, "sync", "")
	if _, err := m.UninstallNode(busy.ID, false); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("during a copy: %v", err)
	}

	// A connected source that was never set up: Remove agent and forget.
	idle := agentWithFiles(t, m, "idle09", "00:50:56:00:00:09", linuxFiles())
	if code, out := api(t, m, srv, "POST", "/api/nodes/"+idle.ID+"/uninstall?forget=1", nil); code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	if cmds := pollCmds(t, m, idle, nil); len(cmds) != 1 || cmds[0].Cmd != "uninstall" {
		t.Fatalf("%+v", cmds)
	}
	if m.Nodes[idle.ID] == nil {
		t.Fatal("forgotten before it answered")
	}
	m.report(idle.ID, idle.Secret, &Report{Uninstall: &UninstallResult{State: "removed", Program: "removed"}})
	if m.Nodes[idle.ID] != nil {
		t.Fatal("not forgotten after removing itself")
	}
	// It refuses (a pass of its own is running): kept, and it says so.
	idle2 := agentWithFiles(t, m, "idle10", "00:50:56:00:00:10", linuxFiles())
	m.UninstallNode(idle2.ID, true)
	m.report(idle2.ID, idle2.Secret, &Report{Uninstall: &UninstallResult{State: "refused", Detail: "a copy is running"}})
	if n := m.Nodes[idle2.ID]; n == nil || n.Removal.State != "refused" {
		t.Fatalf("refused %+v", n)
	}
	// Plain Forget: the node goes at once, nothing is sent to it.
	idle3 := agentWithFiles(t, m, "idle11", "00:50:56:00:00:11", linuxFiles())
	if code, _ := api(t, m, srv, "DELETE", "/api/nodes/"+idle3.ID, nil); code != 200 || m.Nodes[idle3.ID] != nil {
		t.Fatalf("forget %d", code)
	}
	// A re-enrolled agent (started again after removal) is no longer "removed".
	agentWithFiles(t, m, "web07", "00:50:56:00:00:07", linuxFiles())
	if m.Nodes[src.ID].Removal != nil {
		t.Fatal("removal state kept after the agent came back")
	}
	if !hasEvent(m, "cleanup.agent", "ok") {
		t.Fatal("no cleanup.agent event")
	}
}

func TestHypervHostRemoval(t *testing.T) {
	m, srv := collectorManager(t, t.TempDir())
	files := &inventory.AgentFiles{OS: "windows", Program: `C:\Users\Administrator\hcimig.exe`, Dirs: []string{`C:\Users\Administrator\AppData\Local\hcimig`}, SystemDrive: "C:"}
	host, _ := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV01", Version: "test", AgentFiles: files}, "10.1.1.5")
	pollCmds(t, m, host, hostStatus(time.Now()))
	if host.AgentFiles == nil {
		t.Fatal("host agent files not recorded")
	}
	// A copy runs through it: refused, and the machine is named.
	vm := agentWithFiles(t, m, "erp-hv", "00:15:5d:00:00:01", nil)
	m.mu.Lock()
	vm.Via = "HV01"
	m.mu.Unlock()
	j, _ := readyJob(t, m, vm, &Job{})
	m.Action(j.ID, "sync", "")
	if code, out := api(t, m, srv, "DELETE", "/api/connections/HV01", nil); code != 400 || !strings.Contains(out["error"].(string), "erp-hv") {
		t.Fatalf("during a copy: %d %v", code, out)
	}
	if m.Conns["HV01"] == nil || m.Nodes[host.ID] == nil {
		t.Fatal("removed during a copy")
	}
	m.report(vm.ID, vm.Secret, &Report{Job: j.ID, Done: true, Pass: j.PassNo, Result: &transfer.SendResult{}})

	// Now: readers are stopped first, then the host agent removes itself.
	code, out := api(t, m, srv, "DELETE", "/api/connections/HV01", nil)
	if code != 200 || out["removing"] != true {
		t.Fatalf("remove %d %v", code, out)
	}
	cmds := pollCmds(t, m, host, hostStatus(time.Now()))
	if len(cmds) != 2 || cmds[0].Cmd != "detach" || cmds[1].Cmd != "uninstall" {
		t.Fatalf("commands %+v", cmds)
	}
	_, st := api(t, m, srv, "GET", "/api/state", nil)
	for _, c := range st["connections"].([]interface{}) {
		if cm := c.(map[string]interface{}); cm["name"] == "HV01" && cm["removing"] != true {
			t.Fatalf("console does not show removing: %v", cm)
		}
	}
	m.report(host.ID, host.Secret, &Report{Uninstall: &UninstallResult{State: "removed", Program: "after-exit"}})
	if m.Conns["HV01"] != nil || m.Nodes[host.ID] != nil {
		t.Fatal("host not forgotten after it removed itself")
	}
	if !hasEvent(m, "cleanup.host-agent", "start") || !hasEvent(m, "cleanup.host-agent", "ok") {
		t.Fatal("cleanup.host-agent not traced")
	}

	// A host that is not reporting is forgotten at once, with the command.
	h2, _ := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV02", Version: "test", AgentFiles: files}, "10.1.1.6")
	m.mu.Lock()
	h2.LastSeen = time.Now().Add(-time.Hour)
	m.mu.Unlock()
	code, out = api(t, m, srv, "DELETE", "/api/connections/HV02", nil)
	if code != 200 || out["removing"] != false || out["command"] != `& 'C:\Users\Administrator\hcimig.exe' agent --uninstall` {
		t.Fatalf("offline host %d %v", code, out)
	}
	if m.Conns["HV02"] != nil || m.Nodes[h2.ID] != nil {
		t.Fatal("offline host not forgotten")
	}
	// The host agent itself is not a source: Remove agent is refused there.
	h3, _ := m.register(&RegisterReq{Kind: "hyperv-host", Name: "HV03", Version: "test", AgentFiles: files}, "10.1.1.7")
	if _, err := m.UninstallNode(h3.ID, false); err == nil || !strings.Contains(err.Error(), "Hyper-V") {
		t.Fatalf("%v", err)
	}
}

// A hand-made destination VM that comes up from the boot image again after
// its migration is done is told so (its console then says "migration done"
// instead of "waiting for a copy"); before the job is done it is not.
func TestFinishedVMBootsFromImageAgain(t *testing.T) {
	m, _ := testManager(t)
	src := agentWithFiles(t, m, "src-a1", "52:54:00:00:0a:01", nil)
	j, rcv := readyJob(t, m, src, &Job{Name: "a1"})
	again := func() []string {
		t.Helper()
		n, err := m.register(&RegisterReq{Kind: "receiver", Name: rcv.Name, MACs: rcv.MACs, DiskMB: rcv.DiskMB, IPs: []string{"127.0.0.1"}}, "127.0.0.1")
		if err != nil {
			t.Fatal(err)
		}
		if n.ID != rcv.ID {
			t.Fatalf("the VM was not recognised: %s, want %s", n.ID, rcv.ID)
		}
		var got []string
		for _, c := range pollCmds(t, m, n, nil) {
			got = append(got, c.Cmd)
		}
		return got
	}
	has := func(l []string, s string) bool {
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	if got := again(); has(got, "finished") || !has(got, "serve") {
		t.Fatalf("job not done yet: commands %v, want serve without finished", got)
	}
	m.mu.Lock()
	m.Jobs[j.ID].State = "done"
	m.mu.Unlock()
	if got := again(); !has(got, "finished") {
		t.Fatalf("job done: commands %v, want finished", got)
	}
}

// A powered-off machine started from the boot image keeps its record when
// the name it reports changes (found on its disks now, "hcimig" before).
func TestBootImageSourceKeepsItsRecordAcrossRename(t *testing.T) {
	m, _ := testManager(t)
	mach := func(name, mac string, img bool) *RegisterReq {
		return &RegisterReq{Kind: "agent", Name: name, Version: "test", Machine: &inventory.Machine{Hostname: name, OS: "x", Platform: "linux", Firmware: "bios",
			BootImage: img, Disks: []inventory.Disk{{Name: "vda", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{Name: "ens18", MAC: mac}}}}
	}
	old, err := m.register(mach("hcimig", "fe:fc:fe:00:00:01", false), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	again, err := m.register(mach("web01", "FE:FC:FE:00:00:01", true), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != old.ID || again.Name != "web01" {
		t.Fatalf("same machine, new name: got id %s name %q, want id %s name web01", again.ID, again.Name, old.ID)
	}
	third, _ := m.register(mach("web01-renamed", "fe:fc:fe:00:00:01", true), "127.0.0.1")
	if third.ID != old.ID {
		t.Fatal("a second rename lost the record")
	}
	other, _ := m.register(mach("db01", "fe:fc:fe:00:00:02", true), "127.0.0.1")
	if other.ID == old.ID {
		t.Fatal("another machine took over the record")
	}
	// An agent inside a running system is not merged by address alone.
	live, _ := m.register(mach("something-else", "fe:fc:fe:00:00:02", false), "127.0.0.1")
	if live.ID == other.ID {
		t.Fatal("a running system with another name took over a boot-image record")
	}
}

// Lab, release 42: the copied Windows kept the startup task. The agent
// reports it by name; finalize.sh gets it as kind "task".
func TestAgentCleanupOptionsCarryTheTask(t *testing.T) {
	o := map[string]string{}
	src := &Node{AgentFiles: &inventory.AgentFiles{OS: "windows", SystemDrive: "C:", InGuest: true,
		Program: `C:\Program Files\hcimig\hcimig.exe`, Dirs: []string{`C:\ProgramData\hcimig`}, Tasks: []string{"hcimig-agent", "bad\tname"}}}
	agentCleanupOptions(&Job{}, src, o)
	want := "program\tC:\\Program Files\\hcimig\\hcimig.exe\ndir\tC:\\ProgramData\\hcimig\ntask\thcimig-agent"
	if o["agent_cleanup"] != "1" || o["agent_paths"] != want {
		t.Fatalf("options %q", o)
	}
}
