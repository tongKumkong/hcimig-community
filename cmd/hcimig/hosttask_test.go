package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/collector"
	"hcimig/internal/inventory"
	"hcimig/internal/manager"
)

// What "hcimig hyperv-host" does: the service when the task gave it its
// node file; in the window with --foreground, off Windows and in a
// rehearsal; in the window with a word when the shell is not elevated;
// else it installs the service. Elevation is asked only when it matters.
func TestHostRunMode(t *testing.T) {
	for _, c := range []struct {
		goos       string
		foreground bool
		nodeFile   string
		replay     bool
		admin      bool
		want       string
		asked      bool
	}{
		{"windows", false, "", false, true, "install", true},
		{"windows", false, "", false, false, "not-admin", true},
		{"windows", true, "", false, true, "window", false},
		{"windows", true, `C:\ProgramData\hcimig\hyperv-host.json`, false, true, "service", false},
		{"windows", false, `C:\ProgramData\hcimig\hyperv-host.json`, false, false, "service", false},
		{"windows", false, "", true, true, "window", false},
		{"linux", false, "", false, true, "window", false},
	} {
		asked := false
		got := hostRunMode(c.goos, c.foreground, c.nodeFile, c.replay, func() bool { asked = true; return c.admin })
		if got != c.want || asked != c.asked {
			t.Errorf("%+v: %s (elevation asked: %v)", c, got, asked)
		}
	}
}

// The task runs the host agent in the foreground with its node file, under
// its own name, with the agent's task's triggers and settings; the agent's
// task is what it was.
func TestHostTaskCommandAndXML(t *testing.T) {
	nf := `C:\ProgramData\hcimig\hyperv-host.json`
	args := hostServiceArgs("https://192.0.2.5:8443#sha256=ab", nf, "")
	if strings.Join(args, " ") != "hyperv-host --manager https://192.0.2.5:8443#sha256=ab --foreground --node-file "+nf {
		t.Fatalf("args %q", args)
	}
	if a := hostServiceArgs("https://m", nf, "HV 01"); a[len(a)-2] != "--name" || a[len(a)-1] != "HV 01" {
		t.Fatalf("args with a name %q", a)
	}
	prog := `C:\Program Files\hcimig\hcimig.exe`
	hx, ax := hostTask.xml(prog, args), agentTask.xml(prog, args)
	// The description's command runs as it stands (the program is on no path
	// that Windows searches, and its folder has a space in its name).
	about := func(what, verb string) string {
		return "<Description>" + what + ". To remove it, in PowerShell as Administrator: &amp; 'C:\\Program Files\\hcimig\\hcimig.exe' " + verb + " --uninstall</Description>"
	}
	agent, host := about("hcimig migration agent", "agent"), about("hcimig Hyper-V host agent", "hyperv-host")
	if !strings.Contains(ax, agent) {
		t.Fatalf("the agent's task changed:\n%s", ax)
	}
	if !strings.Contains(hx, host) ||
		!strings.Contains(hx, `<Arguments>&quot;hyperv-host&quot; &quot;--manager&quot; &quot;https://192.0.2.5:8443#sha256=ab&quot; &quot;--foreground&quot; &quot;--node-file&quot; &quot;`+nf+`&quot;</Arguments>`) {
		t.Fatalf("host task:\n%s", hx)
	}
	if strings.Replace(hx, host, agent, 1) != ax {
		t.Fatal("the host task differs from the agent's task in more than its description")
	}
	if hostTask.name == agentTask.name || hostTask.lock == agentTask.lock || hostTask.name != manager.HostAgentTask {
		t.Fatalf("names %+v %+v", hostTask, agentTask)
	}
}

// The host service's node file is its own, in the agent's folder.
func TestHostNodeFile(t *testing.T) {
	nf, agent := hostNodeFile(), servicePaths().nodeFile
	if nf == agent || filepath.Dir(nf) != filepath.Dir(agent) || filepath.Base(nf) != "hyperv-host.json" {
		t.Fatalf("%s beside %s", nf, agent)
	}
	s := &hostSvc{nodeFile: nf}
	if filepath.Dir(s.requestFile()) != filepath.Dir(nf) || s.requestFile() == nf {
		t.Fatalf("request file %s", s.requestFile())
	}
}

// The spool of the service: per manager (without its fingerprint) and
// host, named like every spool the uninstaller removes.
func TestHostSpoolDir(t *testing.T) {
	a := hostSpoolDirIn("/base", "https://192.0.2.5:8443#sha256=ab", "HV01")
	if a != hostSpoolDirIn("/base", "https://192.0.2.5:8443", "HV01") || a == hostSpoolDirIn("/base", "https://192.0.2.5:8443", "HV02") {
		t.Fatal("spool not per manager and host")
	}
	if filepath.Dir(a) != filepath.Join("/base", "hcimig") || !strings.HasPrefix(filepath.Base(a), "log-spool-") {
		t.Fatal(a)
	}
	probe := agentFlags{manager: "https://192.0.2.5:8443#sha256=ab", name: "HV01", hyperv: true}
	if filepath.Base(a) == filepath.Base(probe.spoolDir()) {
		t.Fatal("the service's spool is a reader's")
	}
}

// What the manager is told is on the host: in a window, the program and
// the readers' folder only (as before); as the service also its task, node
// file, own spool and folders, and the removal command is the host's own.
func TestHostAgentFilesRecord(t *testing.T) {
	win := hostAgentFiles("https://m", nil)
	if win == nil || len(win.Tasks) != 0 || len(win.Files) != 0 || win.Spool != "" || len(win.Dirs) != 1 {
		t.Fatalf("window: %+v", win)
	}
	svc := &hostSvc{nodeFile: "/var/lib/hcimig/hyperv-host.json", spool: "/sys-cache/hcimig/log-spool-abc"}
	af := hostAgentFiles("https://m", svc)
	if len(af.Tasks) != 1 || af.Tasks[0] != "hcimig-hyperv-host" || len(af.Files) != 1 || af.Files[0] != svc.nodeFile || af.Spool != svc.spool {
		t.Fatalf("service: %+v", af)
	}
	has := func(d string) bool {
		for _, x := range af.Dirs {
			if x == d {
				return true
			}
		}
		return false
	}
	if !has("/var/lib/hcimig") || !has("/sys-cache/hcimig") {
		t.Fatalf("folders %v", af.Dirs)
	}
	plan := &inventory.AgentFiles{OS: "windows", Program: `C:\Program Files\hcimig\hcimig.exe`}
	(&hostSvc{nodeFile: `C:\ProgramData\hcimig\hyperv-host.json`}).addTo(plan)
	if c := manager.ManualCommand(plan); c != `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` {
		t.Fatalf("manual command %q", c)
	}
}

// A request to the service is read once and taken away; anything else is
// no request. The removal takes the node file and a request left over,
// before the folders, so that its folder can go.
func TestHostRequestAndRemoval(t *testing.T) {
	d := filepath.Join(t.TempDir(), "hcimig")
	svc := &hostSvc{nodeFile: filepath.Join(d, "hyperv-host.json")}
	if err := writeNodeState(svc.nodeFile, &nodeState{Manager: "https://192.0.2.5:8443", ID: "h1", Secret: "s1", Name: "HV01"}); err != nil {
		t.Fatal(err)
	}
	if svc.takeRequest() != "" {
		t.Fatal("a request without a file")
	}
	for _, c := range []struct{ in, want string }{{"stop\n", "stop"}, {"remove", "remove"}, {"format c:", ""}} {
		os.WriteFile(svc.requestFile(), []byte(c.in), 0o600)
		if got := svc.takeRequest(); got != c.want || fileExists(svc.requestFile()) {
			t.Fatalf("%q: %q, file left %v", c.in, got, fileExists(svc.requestFile()))
		}
	}
	os.WriteFile(svc.requestFile(), []byte("remove"), 0o600)
	prog := filepath.Join(t.TempDir(), "hcimig")
	os.WriteFile(prog, []byte("x"), 0o755)
	af := &inventory.AgentFiles{OS: "linux", Program: prog}
	svc.addTo(af)
	res := (&uninstaller{files: af, removeProgram: removeRunningProgram, lt: quietTrace(), step: "cleanup.host-agent", service: svc.remove}).run()
	if res.State != "removed" || fileExists(svc.nodeFile) || fileExists(svc.requestFile()) || dirExists(d) || fileExists(prog) {
		t.Fatalf("result %+v", res)
	}
	found := false
	for _, r := range res.Removed {
		found = found || r == svc.nodeFile
	}
	if !found {
		t.Fatalf("the node file is not said to be removed: %v", res.Removed)
	}
}

// The agent's service and the host agent's service run from one program
// file: a removal leaves it where the other one's task is still there,
// says why, and its result is "partial".
func TestRemovalKeepsAProgramTheOtherServiceUses(t *testing.T) {
	old := programSharedWith
	defer func() { programSharedWith = old }()
	var asked []string
	programSharedWith = func(step, program string) string {
		asked = append(asked, step)
		return "the migration agent installed on this machine runs from it; kept"
	}
	prog := filepath.Join(t.TempDir(), "hcimig")
	os.WriteFile(prog, []byte("x"), 0o755)
	res := (&uninstaller{files: &inventory.AgentFiles{OS: "linux", Program: prog}, removeProgram: removeRunningProgram, lt: quietTrace(), step: "cleanup.host-agent"}).run()
	if res.State != "partial" || res.Program != "left" || !fileExists(prog) || len(res.Left) != 1 || !strings.Contains(res.Left[0], "runs from it; kept") {
		t.Fatalf("result %+v", res)
	}
	if len(asked) != 1 || asked[0] != "cleanup.host-agent" {
		t.Fatalf("asked %v", asked)
	}
	// Off Windows, and for a program in another place, nobody shares it.
	if w := old("cleanup.agent", prog); w != "" {
		t.Fatalf("shared: %q", w)
	}
}

// The service keeps no enrolment credential: each reader gets its own code
// from the manager, as with a join code. A collector with the old secret
// still hands that on.
func TestReaderCodesForTheHostService(t *testing.T) {
	for _, c := range []struct {
		enroll string
		codes  bool
	}{{nodeFileEnroll, true}, {"old-enrollment-secret", false}} {
		sup := &collector.Supervisor{Enroll: c.enroll}
		readerCodes(&mgrClient{}, sup, c.enroll)
		if got := sup.EnrollFor != nil; got != c.codes || (c.codes && sup.Enroll != "") || (!c.codes && sup.Enroll != c.enroll) {
			t.Errorf("%q: codes %v, handed on %q", c.enroll, got, sup.Enroll)
		}
	}
}

// What the installer says at its end, and how it ends: the window can be
// closed once the service is there; a failed install stays in the window.
func TestHostInstallText(t *testing.T) {
	prog := `C:\Program Files\hcimig\hcimig.exe`
	rm := `To remove it, in PowerShell as Administrator: & 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall`
	for _, c := range []struct {
		o    installOutcome
		code int
		has  []string
	}{
		{installOutcome{State: "installed", Seconds: 4}, 0, []string{"installed as a service", "hcimig-hyperv-host", "(4 s)", "This window can be closed", rm}},
		{installOutcome{State: "unconfirmed", Reason: "the manager could not be asked"}, 0, []string{"could not be checked", "This window can be closed", rm}},
		{installOutcome{State: "not-seen", Reason: "its service did not register"}, 1, []string{"has not reached the manager", "Task Scheduler", rm}},
		{installOutcome{State: "failed", Reason: "installing the service failed: access denied"}, -1, []string{"goes on in this window", "stops when the window is closed"}},
	} {
		text, code := hostInstallText(c.o, prog)
		if code != c.code {
			t.Errorf("%s: exit %d", c.o.State, code)
		}
		for _, h := range c.has {
			if !strings.Contains(text, h) {
				t.Errorf("%s: %q not in %q", c.o.State, h, text)
			}
		}
		if strings.Contains(text, "—") {
			t.Errorf("%s: a dash in %q", c.o.State, text)
		}
	}
}

// docs/changes.md (both languages) names what the host service puts on a
// Hyper-V host and how it is removed (see changesdoc_test.go).
func TestChangesDocNamesTheHostService(t *testing.T) {
	items := []string{hostTask.name, filepath.Base(hostNodeFile()), filepath.Base((&hostSvc{nodeFile: hostNodeFile()}).requestFile()), "hyperv-host --uninstall"}
	for _, doc := range changesDocs {
		text := readRepoFile(t, doc)
		for _, it := range items {
			if !strings.Contains(text, it) {
				t.Errorf("%s does not name %q", doc, it)
			}
		}
	}
}

// The host task that did not start is the same case as the agent's: the
// installer waits for the manager, never fails at once.
func TestHostTaskNotStarted(t *testing.T) {
	err := errNotStarted{hostTask.name}
	if !taskNotStarted(err) || !taskNotStarted(errTaskNotStarted) || taskNotStarted(errors.New("x")) {
		t.Fatal("taskNotStarted")
	}
	if !strings.Contains(err.Error(), "hcimig-hyperv-host") || !strings.Contains(errTaskNotStarted.Error(), "startup task hcimig-agent is registered") {
		t.Fatal(err, errTaskNotStarted)
	}
	fm := &fakeInstallManager{seenAfter: -1}
	o, _, done, _ := installTest(t, fm, func() error { return err })
	if o.State != "not-seen" || !strings.Contains(done.Reason, "hcimig-hyperv-host") {
		t.Fatalf("outcome %+v", o)
	}
}

// The agent's installer ends the same way: what it prints to remove hcimig
// runs as it stands, on Windows from a folder with a space in its name.
func TestInstallText(t *testing.T) {
	for _, c := range []struct {
		goos, prog, rm, look string
	}{
		{"windows", `C:\Program Files\hcimig\hcimig.exe`, "To remove it, in PowerShell as Administrator: & 'C:\\Program Files\\hcimig\\hcimig.exe' agent --uninstall\n", "Task Scheduler, task " + serviceName},
		{"linux", "/usr/local/sbin/hcimig", "To remove it: /usr/local/sbin/hcimig agent --uninstall\n", "systemctl status " + serviceName},
	} {
		for state, want := range map[string]int{"installed": 0, "unconfirmed": 0, "not-seen": 1, "failed": -1} {
			text, code := installText(installOutcome{State: state, Seconds: 3, Reason: "a reason"}, c.prog, c.goos)
			if code != want || code >= 0 && !strings.HasSuffix(text, c.rm) || code == 0 && !strings.Contains(text, "This window can be closed.") || code == 1 && !strings.Contains(text, c.look) {
				t.Errorf("%s %s: exit %d, %q", c.goos, state, code, text)
			}
		}
	}
}
