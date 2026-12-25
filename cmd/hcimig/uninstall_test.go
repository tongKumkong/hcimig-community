package main

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/statedir"
	"hcimig/internal/trace"
)

// A temporary directory tree stands in for the machine. Nothing outside
// t.TempDir() is ever removed by these tests.

type fakeMachine struct {
	root, bin, program, other, cache, hdir, spool, otherSpool string
}

func newFakeMachine(t *testing.T) *fakeMachine {
	t.Helper()
	root := t.TempDir()
	f := &fakeMachine{root: root, bin: filepath.Join(root, "usr", "local", "bin")}
	f.program = filepath.Join(f.bin, "hcimig")
	f.other = filepath.Join(f.bin, "other-tool") // unrelated file next to the program
	f.cache = filepath.Join(root, "root", ".cache")
	f.hdir = filepath.Join(f.cache, "hcimig")
	f.spool = filepath.Join(f.hdir, "log-spool-0123456789ab")
	for _, d := range []string{f.bin, f.spool} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p string) {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(f.program)
	write(f.other)
	write(filepath.Join(f.cache, "unrelated-cache-file"))
	for _, n := range []string{"events.jsonl", "events.jsonl.1", "events.jsonl.2", "state.json"} {
		write(filepath.Join(f.spool, n))
	}
	return f
}

func (f *fakeMachine) files() *inventory.AgentFiles {
	return &inventory.AgentFiles{OS: "linux", Program: f.program, Spool: f.spool, Dirs: []string{f.hdir}, InGuest: true}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func quietTrace() *trace.Logger {
	return trace.New(trace.Options{Node: "test", Role: "source", Stderr: io.Discard})
}

func osRemove(p string) (string, error) {
	if err := os.Remove(p); err != nil {
		return "left", err
	}
	return "removed", nil
}

func TestUninstallRemovesExactlyWhatWasReported(t *testing.T) {
	f := newFakeMachine(t)
	closed := false
	u := &uninstaller{files: f.files(), closeSpool: func() { closed = true }, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}
	res := u.run()
	if res.State != "removed" || res.Program != "removed" || !closed {
		t.Fatalf("result %+v (spool closed %v)", res, closed)
	}
	for _, p := range []string{f.program, f.spool, f.hdir} {
		if exists(p) {
			t.Errorf("%s still there", p)
		}
	}
	// Unrelated files in the same directories stay, and nothing above.
	for _, p := range []string{f.other, f.bin, filepath.Join(f.cache, "unrelated-cache-file"), f.cache} {
		if !exists(p) {
			t.Errorf("%s was removed", p)
		}
	}
	if len(res.Removed) != 3 || len(res.Left) != 0 {
		t.Fatalf("removed %v left %v", res.Removed, res.Left)
	}
	// Running it again finds nothing and is still fine.
	res = (&uninstaller{files: f.files(), removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "removed" || res.Program != "not-found" || len(res.NotFound) != 2 || len(res.Removed) != 0 {
		t.Fatalf("second run %+v", res)
	}
}

func TestUninstallLeavesWhatItDidNotWrite(t *testing.T) {
	f := newFakeMachine(t)
	// Another hcimig identity's spool in the same folder, and a stranger's
	// file inside our spool: both stay, and so do the folders holding them.
	other := filepath.Join(f.hdir, "log-spool-ffffffffffff")
	os.MkdirAll(other, 0o700)
	os.WriteFile(filepath.Join(other, "events.jsonl"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(f.spool, "notes.txt"), []byte("mine"), 0o600)
	res := (&uninstaller{files: f.files(), removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "partial" || exists(f.program) {
		t.Fatalf("result %+v", res)
	}
	if !exists(filepath.Join(f.spool, "notes.txt")) || exists(filepath.Join(f.spool, "events.jsonl")) || exists(filepath.Join(f.spool, "state.json")) {
		t.Fatal("the spool's own files must go, a stranger's file must stay")
	}
	if !exists(filepath.Join(other, "events.jsonl")) || !exists(f.hdir) {
		t.Fatal("another spool or its folder was removed")
	}
	left := strings.Join(res.Left, "\n")
	if !strings.Contains(left, f.spool+": 1 file(s) in it that hcimig did not write") || !strings.Contains(left, f.hdir+": not empty") {
		t.Fatalf("left %q", left)
	}
}

// Lab, release 42: "C:\ProgramData\hcimig: not empty, kept
// (write-tracking-test.bin)" twice. The folder was listed twice, and the
// write-tracking test file is hcimig's own.
func TestUninstallOwnLeftoversAndEachFolderOnce(t *testing.T) {
	f := newFakeMachine(t)
	state := filepath.Join(f.root, "ProgramData", "hcimig")
	os.MkdirAll(state, 0o700)
	os.WriteFile(filepath.Join(state, "write-tracking-test.bin"), []byte("x"), 0o600)
	af := f.files()
	af.Dirs = append(af.Dirs, state, state+string(filepath.Separator))
	res := (&uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "removed" || exists(state) || len(res.Left) != 0 {
		t.Fatalf("result %+v", res)
	}
	n := 0
	for _, p := range res.Removed {
		if p == state {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the folder is reported %d times: %v", n, res.Removed)
	}
	// A file of the same name that is not a regular file, or a stranger's
	// file next to it, keeps the folder.
	os.MkdirAll(filepath.Join(state, "write-tracking-test.bin"), 0o700)
	res = (&uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if !exists(state) || res.State != "partial" {
		t.Fatalf("a directory named like the test file was removed: %+v", res)
	}
}

func TestUninstallRefusesWhatIsNotHcimig(t *testing.T) {
	root := t.TempDir()
	prog := filepath.Join(root, "bash") // a program not named hcimig*
	etc := filepath.Join(root, "etc")   // a "spool" that is not a spool
	data := filepath.Join(root, "data") // a "folder" not named hcimig*
	os.WriteFile(prog, []byte("x"), 0o700)
	os.MkdirAll(etc, 0o700)
	os.WriteFile(filepath.Join(etc, "state.json"), []byte("x"), 0o600)
	os.MkdirAll(data, 0o700)
	called := false
	rm := func(string) (string, error) { called = true; return "removed", nil }
	res := (&uninstaller{files: &inventory.AgentFiles{OS: "linux", Program: prog, Spool: etc, Dirs: []string{data}}, removeProgram: rm, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "partial" || called || res.Program != "left" || len(res.Left) != 3 {
		t.Fatalf("result %+v", res)
	}
	for _, p := range []string{prog, filepath.Join(etc, "state.json"), data} {
		if !exists(p) {
			t.Errorf("%s removed", p)
		}
	}
	// A program path that is a symbolic link is not followed or removed.
	if runtime.GOOS != "windows" {
		target := filepath.Join(root, "precious")
		os.WriteFile(target, []byte("x"), 0o600)
		link := filepath.Join(root, "hcimig")
		os.Symlink(target, link)
		res = (&uninstaller{files: &inventory.AgentFiles{OS: "linux", Program: link}, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
		if res.Program != "left" || !exists(link) || !exists(target) {
			t.Fatalf("symlink: %+v", res)
		}
	}
	// Nothing reported: refused.
	if res := (&uninstaller{lt: quietTrace(), step: "cleanup.agent"}).run(); res.State != "refused" {
		t.Fatalf("no files: %+v", res)
	}
}

func TestAgentFilesOnlyForAgentsOnTheirOwnMachine(t *testing.T) {
	for _, a := range []agentFlags{{vsphere: "https://vc"}, {hyperv: true, vm: "x"}, {nutanix: "https://p"}, {via: "hcimig-collector-ab12"}} {
		if af := a.agentFiles("/x/hcimig/log-spool-1"); af != nil {
			t.Errorf("%+v: agentless or child readers install nothing, got %+v", a, af)
		}
	}
	a := agentFlags{}
	af := a.agentFiles(filepath.Join("cache", "hcimig", "log-spool-1"))
	if bootImage() {
		t.Skip("running inside the boot image")
	}
	if af == nil || af.Program == "" || !af.InGuest || af.Spool == "" || len(af.Dirs) == 0 || af.Dirs[0] != filepath.Join("cache", "hcimig") {
		t.Fatalf("local agent: %+v", af)
	}
	if img := (&agentFlags{images: []string{"disk.raw"}}).agentFiles(""); img != nil {
		t.Fatalf("an agent sending image files runs on another computer and is never removed: %+v", img)
	}
}

// The Windows helper cannot run here (no Windows): this checks the command
// it would start.
func TestWindowsDeleteHelperCommand(t *testing.T) {
	path := `C:\Users\O'Brien\Downloads\hcimig.exe`
	exe, args := windowsDeleteHelper(4242, path, `C:\Windows`)
	if exe != `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe` {
		t.Fatalf("exe %s", exe)
	}
	if strings.Join(args[:len(args)-1], " ") != "-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -EncodedCommand" {
		t.Fatalf("args %q", args)
	}
	raw, err := base64.StdEncoding.DecodeString(args[len(args)-1])
	if err != nil || len(raw)%2 != 0 {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	script := string(utf16.Decode(u))
	for _, want := range []string{"Wait-Process -Id 4242 -Timeout 300", `Remove-Item -LiteralPath 'C:\Users\O''Brien\Downloads\hcimig.exe' -Force`, "Test-Path -LiteralPath", "Start-Sleep"} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "Directory]::Delete") {
		t.Fatalf("a folder that is not hcimig's own would be deleted:\n%s", script)
	}
	if exe, _ := windowsDeleteHelper(1, path, ""); exe != "powershell.exe" {
		t.Fatalf("without SystemRoot: %s", exe)
	}
	// The installed agent's own folder goes with its program, when empty.
	_, args = windowsDeleteHelper(7, `C:\Program Files\hcimig\hcimig.exe`, `C:\Windows`)
	raw, _ = base64.StdEncoding.DecodeString(args[len(args)-1])
	u = make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if script = string(utf16.Decode(u)); !strings.Contains(script, `try { [System.IO.Directory]::Delete('C:\Program Files\hcimig') } catch {}`) {
		t.Fatalf("the program's own folder is not removed after it:\n%s", script)
	}
}

// Seen on the lab (Windows 7, release 62): the folder of the installed
// program was reported as "not empty, kept (hcimig.exe)" and the removal as
// incomplete, although the program was only waiting for its helper.
func TestUninstallFolderOfTheRunningProgramIsNotALeftover(t *testing.T) {
	f := newFakeMachine(t)
	af := f.files()
	pdir := filepath.Dir(af.Program)
	if !hcimigName(filepath.Base(pdir)) {
		pdir = filepath.Join(f.root, "Program Files", "hcimig")
		os.MkdirAll(pdir, 0o700)
		af.Program = filepath.Join(pdir, "hcimig.exe")
		os.WriteFile(af.Program, []byte("x"), 0o700)
	}
	af.Dirs = append(af.Dirs, pdir)
	later := func(string) (string, error) { return "after-exit", nil }
	res := (&uninstaller{files: af, removeProgram: later, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "removed" || len(res.Left) != 0 || res.Program != "after-exit" {
		t.Fatalf("result %+v", res)
	}
	// Something else in the folder: still said.
	os.WriteFile(filepath.Join(pdir, "notes.txt"), []byte("x"), 0o600)
	res = (&uninstaller{files: af, removeProgram: later, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "partial" || !strings.Contains(strings.Join(res.Left, "\n"), "not empty, kept") {
		t.Fatalf("a folder with someone else's file in it: %+v", res)
	}
}

// Seen on the lab (Windows 7, release 63): after a self-update and a run
// with write tracking, the removal kept both of hcimig's folders: one for
// the program the update had replaced (hcimig.exe.old), one for the
// tracker's test file and marker.
func TestUninstallTakesTheOldProgramAndTheTrackerFiles(t *testing.T) {
	f := newFakeMachine(t)
	af := f.files()
	pdir := filepath.Join(f.root, "Program Files", "hcimig")
	data := filepath.Join(f.root, "ProgramData", "hcimig")
	os.MkdirAll(pdir, 0o700)
	os.MkdirAll(data, 0o700)
	af.Program = filepath.Join(pdir, "hcimig.exe")
	os.WriteFile(af.Program, []byte("x"), 0o700)
	os.WriteFile(af.Program+".old", []byte("x"), 0o700)
	os.WriteFile(filepath.Join(data, "kernel-logger-started"), []byte("x"), 0o600)
	os.WriteFile(filepath.Join(data, "write-tracking-test.bin"), []byte("x"), 0o600)
	af.Dirs = append(af.Dirs, pdir, data)
	later := func(string) (string, error) { return "after-exit", nil }
	res := (&uninstaller{files: af, removeProgram: later, lt: quietTrace(), step: "cleanup.agent"}).run()
	if res.State != "removed" || len(res.Left) != 0 {
		t.Fatalf("result %+v", res)
	}
	if fileExists(af.Program+".old") || dirExists(data) {
		t.Fatalf("left behind: old program %v, data folder %v", fileExists(af.Program+".old"), dirExists(data))
	}
	if s := windowsRemoveScript(`C:\Program Files\hcimig\hcimig.exe`); !strings.Contains(s, "Remove-Item -LiteralPath ($exe + '.old') -Force") {
		t.Fatalf("the removal task does not take a leftover old program:\n%s", s)
	}
}

func TestManualCommand(t *testing.T) {
	l := manager.ManualCommand(&inventory.AgentFiles{OS: "linux", Program: "/root/hcimig", Spool: "/root/.cache/hcimig/log-spool-1"})
	if l != "sudo '/root/hcimig' agent --uninstall --log-spool '/root/.cache/hcimig/log-spool-1'" {
		t.Fatal(l)
	}
	w := manager.ManualCommand(&inventory.AgentFiles{OS: "windows", Program: `C:\Users\O'Brien\hcimig.exe`})
	if w != `& 'C:\Users\O''Brien\hcimig.exe' agent --uninstall` {
		t.Fatal(w)
	}
}

// A managed agent asked to remove itself: it waits for (and refuses during)
// a running pass, removes its files, and reports to a real manager before
// it would exit.
func TestManagedAgentUninstallReportsToManager(t *testing.T) {
	dir := t.TempDir()
	trace.SetDefault(quietTrace())
	manager.PollWait = 200 * time.Millisecond
	m, err := manager.New(manager.Config{DataDir: filepath.Join(dir, "data"), Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443,
		DistDir: filepath.Join(dir, "dist"), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Prepare(); err != nil {
		t.Fatal(err)
	}
	cert, fp, _ := proto.LoadOrCreateCert(filepath.Join(dir, "data"))
	ln := e2eListen(t)
	srv := &http.Server{Handler: m.Handler(), TLSConfig: proto.ServerTLS(cert)}
	go srv.Serve(tls.NewListener(ln, srv.TLSConfig))
	t.Cleanup(func() { srv.Close() })

	f := newFakeMachine(t)
	code, _, err := m.InstallCode("24h")
	if err != nil {
		t.Fatal(err)
	}
	c := newMgrClient("https://"+ln.Addr().String()+"#sha256="+fp, code)
	c.register(&manager.RegisterReq{Kind: "agent", Name: "web01", Version: "test", AgentFiles: f.files(),
		Machine: &inventory.Machine{Hostname: "web01", OS: "Debian 12", Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}, NICs: []inventory.NIC{{Name: "eth0", MAC: "00:50:56:00:00:01"}}}})
	c.mu.Lock()
	id := c.id
	c.mu.Unlock()
	nodeOf := func() *manager.Node {
		var st map[string]interface{}
		json.Unmarshal(m.View(), &st)
		for _, x := range reflectNodes(st) {
			if x.ID == id {
				return x
			}
		}
		return nil
	}
	if n := nodeOf(); n == nil || n.AgentFiles == nil || n.AgentFiles.Program != f.program {
		t.Fatalf("agent files not registered: %+v", n)
	}
	if _, err := m.UninstallNode(id, true); err != nil {
		t.Fatal(err)
	}

	// A pass is running and does not end: refused, nothing removed.
	st := &agentBusy{running: true}
	c.leaving.Store(true) // (loop, when the order came)
	res, exit := agentUninstall(c, st, f.files(), manager.Command{Cmd: "uninstall"}, nil, 300*time.Millisecond)
	if exit || res.State != "refused" || !exists(f.program) || !exists(f.spool) || st.uninstalling || c.leaving.Load() {
		t.Fatalf("during a pass: exit=%v %+v", exit, res)
	}
	if n := nodeOf(); n == nil || n.Removal == nil || n.Removal.State != "refused" {
		t.Fatalf("manager did not get the refusal: %+v", n)
	}

	// A pass that is just ending: it waits, then removes and reports.
	st = &agentBusy{running: true}
	go func() { time.Sleep(200 * time.Millisecond); st.mu.Lock(); st.running = false; st.mu.Unlock() }()
	if _, err := m.UninstallNode(id, true); err != nil {
		t.Fatal(err)
	}
	shut := false
	res, exit = agentUninstall(c, st, f.files(), manager.Command{Cmd: "uninstall", Shutdown: true}, func() (time.Duration, error) { shut = true; return 10 * time.Second, nil }, 5*time.Second)
	if !exit || res.State != "removed" || res.Shutdown != "requested" || !shut {
		t.Fatalf("after the pass: exit=%v shut=%v %+v", exit, shut, res)
	}
	if exists(f.program) || exists(f.spool) || !exists(f.other) {
		t.Fatal("wrong files removed")
	}
	// Forget was asked (a source without a migration): the manager has
	// forgotten the node once the report arrived.
	if n := nodeOf(); n != nil {
		t.Fatalf("node not forgotten after the report: %+v", n.Removal)
	}
}

func reflectNodes(st map[string]interface{}) []*manager.Node {
	var out []*manager.Node
	b, _ := json.Marshal(st["nodes"])
	var raw []manager.Node
	json.Unmarshal(b, &raw)
	for i := range raw {
		out = append(out, &raw[i])
	}
	return out
}

// Lab, Windows 7, 2026-12-05: with "shut the source down at cutover" the
// helper process never got to the program file, which was still there after
// the restart. The removal is a one-time task now; this checks what it runs
// (it cannot run here: no Windows).
func TestWindowsRemoveTaskScript(t *testing.T) {
	s := windowsRemoveScript(`C:\Program Files\hcimig\hcimig.exe`)
	for _, want := range []string{
		`$exe = 'C:\Program Files\hcimig\hcimig.exe'`,
		`$dir = 'C:\Program Files\hcimig'`,
		"schtasks /Query /TN hcimig-agent", // installed again meanwhile: the program stays
		"if (-not $again) {",
		"Remove-Item -LiteralPath $exe -Force",
		"[System.IO.Directory]::Delete($dir)", // refuses a folder that is not empty
		"schtasks /Delete /TN hcimig-remove /F",
		"Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("script lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "\n") && !strings.Contains(s, "\r\n") {
		t.Error("the script has Unix line ends")
	}
	// A program run from a folder that is not hcimig's own: the folder is
	// not named, and a quote in the path cannot end the string.
	s = windowsRemoveScript(`C:\Users\O'Brien\Downloads\hcimig.exe`)
	if !strings.Contains(s, `$exe = 'C:\Users\O''Brien\Downloads\hcimig.exe'`) || !strings.Contains(s, "$dir = ''\r\n") {
		t.Errorf("a program outside hcimig's own folder:\n%s", s)
	}
	op := statedir.Path
	statedir.Path = func() string { return `C:\ProgramData\hcimig` }
	defer func() { statedir.Path = op }()
	x := windowsRemoveTaskXML(`C:\Windows`)
	for _, want := range []string{
		"<BootTrigger><Enabled>true</Enabled></BootTrigger>", // again at the next start, until the file is gone
		"<UserId>S-1-5-18</UserId>",
		"<ExecutionTimeLimit>PT10M</ExecutionTimeLimit>",
		`<Command>C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe</Command>`,
		`-File &quot;C:\ProgramData\hcimig\hcimig-remove.ps1&quot;`, // in the state folder, not in %SystemRoot%\Temp
	} {
		if !strings.Contains(x, want) {
			t.Errorf("task lacks %q:\n%s", want, x)
		}
	}
}

// The removal of a Hyper-V host's service takes the log spools of its
// readers, also of readers the running service never saw (a migration that
// was finished before the service last started, an earlier installation for
// another manager, what a removal that did not finish left): each reader
// marks its spool. Such a spool used to stay, and every later removal ended
// "partial" over it (the lab, 2026-12-07). A spool without the mark (an
// agent's on the same machine) is not touched, and an agent's own removal
// does not take a reader's spool.
func TestHostRemovalTakesTheSpoolsItsReadersMarked(t *testing.T) {
	mk := func(f *fakeMachine, name string, marked bool) string {
		d := filepath.Join(f.hdir, name)
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"events.jsonl", "state.json", "agent.log"} {
			os.WriteFile(filepath.Join(d, n), []byte("x"), 0o600)
		}
		if marked {
			markReaderSpool(d, "HV01")
		}
		return d
	}
	f := newFakeMachine(t)
	old, agents := mk(f, "log-spool-aaaaaaaaaaaa", true), mk(f, "log-spool-bbbbbbbbbbbb", false)
	res := (&uninstaller{files: f.files(), removeProgram: osRemove, lt: quietTrace(), step: "cleanup.host-agent"}).run()
	if exists(old) || !exists(agents) || exists(f.spool) {
		t.Fatalf("a reader's marked spool still there=%v, a spool without the mark still there=%v, its own spool still there=%v (%+v)", exists(old), exists(agents), exists(f.spool), res)
	}
	// The folder holds another program's spool: kept and said, as before.
	if res.State == "removed" || !strings.Contains(strings.Join(res.Left, "\n"), "log-spool-bbbbbbbbbbbb") {
		t.Fatalf("a folder that still holds another spool: %+v", res)
	}
	// Only readers' spools: nothing is left.
	f = newFakeMachine(t)
	mk(f, "log-spool-aaaaaaaaaaaa", true)
	mk(f, "log-spool-cccccccccccc", true)
	res = (&uninstaller{files: f.files(), removeProgram: osRemove, lt: quietTrace(), step: "cleanup.host-agent"}).run()
	if res.State != "removed" || len(res.Left) != 0 || exists(f.hdir) {
		t.Fatalf("readers' spools only: %+v, folder still there=%v", res, exists(f.hdir))
	}
	// An agent's removal leaves a reader's spool alone.
	f = newFakeMachine(t)
	old = mk(f, "log-spool-aaaaaaaaaaaa", true)
	(&uninstaller{files: f.files(), removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}).run()
	if !exists(old) {
		t.Fatal("an agent's removal took the spool of a host's reader")
	}
}

// "agent --uninstall" without --log-spool (the lab, 2026-12-11): the
// spool the service kept in hcimig's own folder is removed with it, not
// left and reported "partial".
func TestUninstallByHandTakesTheServiceSpool(t *testing.T) {
	f := newFakeMachine(t)
	af := f.files()
	af.Spool = "" // the command does not know the service's identity
	u := &uninstaller{files: af, removeProgram: osRemove, lt: quietTrace(), step: "cleanup.agent"}
	u.extraSpools = ownSpools(af.Dirs)
	res := u.run()
	if res.State != "removed" || exists(f.spool) || exists(f.hdir) {
		t.Fatalf("result %+v, spool left %v", res, exists(f.spool))
	}
	// A folder not named hcimig is not searched.
	if got := ownSpools([]string{f.cache}); len(got) != 0 {
		t.Fatalf("searched outside hcimig's folder: %v", got)
	}
}
