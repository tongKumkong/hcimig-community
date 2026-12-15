package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/statedir"
)

// stateFolder points hcimig's state folder at a temporary one and lets the
// test stand for Windows' securing step (secure says what it found; nil:
// the folder is made as on any system).
func stateFolder(t *testing.T, secure func(dir string) (*statedir.Report, error)) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "hcimig")
	op, os0, ol, ow := statedir.Path, statedir.Secure, statedir.Logf, statedir.Own
	statedir.Path = func() string { return d }
	statedir.Secure = func(dir string) (*statedir.Report, error) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, err
		}
		if secure == nil {
			return &statedir.Report{}, nil
		}
		return secure(dir)
	}
	statedir.Logf = func(string, ...interface{}) {}
	t.Cleanup(func() { statedir.Path, statedir.Secure, statedir.Logf, statedir.Own = op, os0, ol, ow })
	return d
}

// dropUntrusted stands for the repair of a folder in which these files
// were made by another account: they are removed and reported.
func dropUntrusted(names ...string) func(string) (*statedir.Report, error) {
	return func(dir string) (*statedir.Report, error) {
		r := &statedir.Report{Repaired: true}
		for _, n := range names {
			p := filepath.Join(dir, n)
			if fileExists(p) {
				os.Remove(p)
				r.Untrusted = append(r.Untrusted, p)
			}
		}
		return r, nil
	}
}

// The node secret is written only once the state folder is safe: the
// folder is secured before the temporary file exists, and a folder that
// cannot be secured gets no file at all.
func TestNodeFileOnlyInSafeFolder(t *testing.T) {
	var calls int
	var sawFile bool
	d := ""
	d = stateFolder(t, func(dir string) (*statedir.Report, error) {
		calls++
		if fileExists(filepath.Join(d, "node.json.tmp")) || fileExists(filepath.Join(d, "node.json")) {
			sawFile = true
		}
		return &statedir.Report{}, nil
	})
	p := filepath.Join(d, "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://m:8443#sha256=ab", ID: "n1", Secret: "s1"}); err != nil {
		t.Fatal(err)
	}
	if calls == 0 || sawFile {
		t.Fatalf("the folder was secured %d time(s); a node file existed before: %v", calls, sawFile)
	}
	if ns, err := readNodeState(p); err != nil || ns.ID != "n1" {
		t.Fatalf("read back: %+v %v", ns, err)
	}
	os.Remove(p)
	statedir.Secure = func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") }
	if err := writeNodeState(p, &nodeState{ID: "n2", Secret: "s2"}); err == nil || !strings.Contains(err.Error(), "could not be made safe") {
		t.Fatalf("written into a folder that is not safe: %v", err)
	}
	if fileExists(p) || fileExists(p+".tmp") {
		t.Fatal("a node file was left in a folder that is not safe")
	}
}

// A node file another account put into the folder is not believed; one
// that an earlier build left in a folder that only needed its rights set
// again keeps working (the agent keeps its identity after an update).
func TestNodeFileFromAnotherAccountNotBelieved(t *testing.T) {
	d := stateFolder(t, dropUntrusted("node.json"))
	p := filepath.Join(d, "node.json")
	os.MkdirAll(d, 0o700)
	os.WriteFile(p, []byte(`{"manager":"https://evil:8443","id":"x","secret":"y"}`), 0o600)
	if ns, err := readNodeState(p); err == nil {
		t.Fatalf("a planted node file was believed: %+v", ns)
	}

	d = stateFolder(t, func(string) (*statedir.Report, error) { return &statedir.Report{Repaired: true}, nil })
	p = filepath.Join(d, "node.json")
	os.MkdirAll(d, 0o700)
	os.WriteFile(p, []byte(`{"manager":"https://m:8443#sha256=ab","id":"n1","secret":"s1","name":"app01"}`), 0o600)
	if ns, err := readNodeState(p); err != nil || ns.ID != "n1" || ns.Name != "app01" {
		t.Fatalf("an earlier build's node file in a repaired folder: %+v %v", ns, err)
	}
}

// The host service acts on a request only from a safe folder: a request
// another account left is not carried out, and none is read from a folder
// that cannot be made safe.
func TestHostRequestFromAnotherAccountNotActedOn(t *testing.T) {
	d := stateFolder(t, dropUntrusted("hyperv-host.request"))
	svc := &hostSvc{nodeFile: filepath.Join(d, "hyperv-host.json")}
	os.MkdirAll(d, 0o700)
	os.WriteFile(svc.requestFile(), []byte("remove"), 0o600)
	if got := svc.takeRequest(); got != "" {
		t.Fatalf("a planted request was carried out: %q", got)
	}
	statedir.Secure = func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") }
	os.WriteFile(svc.requestFile(), []byte("stop"), 0o600)
	if got := svc.takeRequest(); got != "" {
		t.Fatalf("a request was read from a folder that is not safe: %q", got)
	}
	// The real flow: a request written by hcimig into the safe folder.
	stateFolder(t, nil)
	svc = &hostSvc{nodeFile: filepath.Join(statedir.Path(), "hyperv-host.json")}
	os.MkdirAll(statedir.Path(), 0o700)
	os.WriteFile(svc.requestFile(), []byte("stop"), 0o600)
	if got := svc.takeRequest(); got != "stop" {
		t.Fatalf("hcimig's own request: %q", got)
	}
}

// The removal task's script and definition are not in %SystemRoot%\Temp,
// where any user may create files: they are in the state folder.
func TestRemoveTaskNotInWindowsTemp(t *testing.T) {
	op := statedir.Path
	statedir.Path = func() string { return `C:\ProgramData\hcimig` }
	defer func() { statedir.Path = op }()
	x := windowsRemoveTaskXML(`C:\Windows`)
	if strings.Contains(x, `\Temp\`) || !strings.Contains(x, `-File &quot;C:\ProgramData\hcimig\hcimig-remove.ps1&quot;`) {
		t.Fatalf("task:\n%s", x)
	}
}

// The record of stopped services is written only into a safe folder.
func TestServicesRecordOnlyInSafeFolder(t *testing.T) {
	d := stateFolder(t, func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") })
	f := svcFile{filepath.Join(d, "stopped-services.json")}
	if err := f.save(&svcRecord{Job: "j1", Stopped: []string{"MSSQLSERVER"}}); err == nil || fileExists(f.path) {
		t.Fatalf("written into a folder that is not safe: %v", err)
	}
}

// The removal of a service that removes itself: what goes only once the
// process has ended (its own lock, the removal task's script) does not
// count as left; the script removes the folder at its end.
func TestRemovalLeavesStateFolderToTask(t *testing.T) {
	d := filepath.Join(t.TempDir(), "hcimig")
	os.MkdirAll(d, 0o700)
	for _, n := range []string{"agent.lock", "hcimig-remove.ps1"} {
		os.WriteFile(filepath.Join(d, n), nil, 0o600)
	}
	u := &uninstaller{files: &inventory.AgentFiles{OS: "windows", Program: filepath.Join(t.TempDir(), "hcimig.exe")}}
	res := &manager.UninstallResult{Program: "after-exit"}
	var left []string
	u.removeEmptyDir(d, res, func(p, why string) { left = append(left, p+": "+why) })
	if len(left) > 0 {
		t.Fatalf("left: %v", left)
	}
	// Anything else in it is still said.
	os.WriteFile(filepath.Join(d, "notes.txt"), nil, 0o600)
	u.removeEmptyDir(d, res, func(p, why string) { left = append(left, p+": "+why) })
	if len(left) != 1 || !strings.Contains(left[0], "notes.txt") {
		t.Fatalf("left: %v", left)
	}
}

// The removal task's files are made new in the safe state folder: a name
// another account took (here a link to a file elsewhere) is not written
// through, and a folder that cannot be made safe gets nothing. The script
// still deletes itself, and then the state folder when it is empty.
func TestRemoveTaskFilesMadeNewInSafeFolder(t *testing.T) {
	d := stateFolder(t, nil)
	os.MkdirAll(d, 0o700)
	elsewhere := filepath.Join(t.TempDir(), "victim.txt")
	os.WriteFile(elsewhere, []byte("keep"), 0o600)
	os.Symlink(elsewhere, filepath.Join(d, removeScriptName))
	script, def, err := writeRemoveFiles(`C:\Program Files\hcimig\hcimig.exe`, `C:\Windows`)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(script) != d || filepath.Dir(def) != d {
		t.Fatalf("files outside the state folder: %s %s", script, def)
	}
	if b, _ := os.ReadFile(elsewhere); string(b) != "keep" {
		t.Fatal("the script was written through a link")
	}
	if st, err := os.Lstat(script); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("script: %v", err)
	}
	b, _ := os.ReadFile(script)
	if !strings.Contains(string(b), "Remove-Item -LiteralPath $MyInvocation.MyCommand.Path -Force") ||
		!strings.Contains(string(b), "$state = '"+strings.ReplaceAll(d, "'", "''")+"'") ||
		!strings.Contains(string(b), "[System.IO.Directory]::Delete($state)") {
		t.Fatalf("script:\n%s", b)
	}
	os.Remove(script)
	os.Remove(def)
	statedir.Secure = func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") }
	if _, _, err := writeRemoveFiles(`C:\Program Files\hcimig\hcimig.exe`, `C:\Windows`); err == nil || fileExists(script) || fileExists(def) {
		t.Fatalf("written into a folder that is not safe: %v", err)
	}
}

// The single-instance lock is a file in the safe state folder, never a
// named object any account can create first; a folder that cannot be made
// safe gives an error, and no lock is looked at.
func TestServiceLockIsFileInSafeFolder(t *testing.T) {
	for _, task := range []winTask{agentTask, hostTask} {
		if strings.Contains(task.lock, `\`) || strings.Contains(task.lock, "/") || task.lock == "" {
			t.Fatalf("%s: lock %q", task.name, task.lock)
		}
	}
	if agentTask.lock == hostTask.lock {
		t.Fatal("the agent and the host service share one lock")
	}
	var secured bool
	d := stateFolder(t, func(string) (*statedir.Report, error) { secured = true; return &statedir.Report{}, nil })
	var asked string
	ok, err := takeServiceLock(agentTask, func(p string) (bool, error) {
		if !secured {
			t.Fatal("the lock was taken before the folder was made safe")
		}
		asked = p
		return true, nil
	})
	if err != nil || !ok || asked != filepath.Join(d, agentTask.lock) {
		t.Fatalf("ok %v err %v path %s", ok, err, asked)
	}
	statedir.Secure = func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") }
	called := false
	if _, err := takeServiceLock(hostTask, func(string) (bool, error) { called = true; return true, nil }); err == nil || called {
		t.Fatalf("a lock in a folder that is not safe: err %v, looked at %v", err, called)
	}
}

// The install refuses to register a service whose node file is not in a
// safe folder, with words an operator can act on.
func TestInstallNeedsNodeFileInSafeFolder(t *testing.T) {
	d := stateFolder(t, func(string) (*statedir.Report, error) { return &statedir.Report{}, errors.New("access is denied") })
	os.MkdirAll(d, 0o700) // made by an earlier try, or by another account
	err := nodeFileKept(filepath.Join(d, "node.json"))
	if err == nil || !strings.Contains(err.Error(), "identity could not be kept") || !strings.Contains(err.Error(), "could not be made safe") {
		t.Fatalf("%v", err)
	}
	d = stateFolder(t, nil)
	p := filepath.Join(d, "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://m:8443#sha256=ab", ID: "n1", Secret: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := nodeFileKept(p); err != nil {
		t.Fatal(err)
	}
}

// What hcimig makes in the state folder is given the owner Administrators
// before anything is written into it: on client editions of Windows the
// owner would otherwise be the administrator's own account, and the
// folder's check would not believe the file at the next start.
func TestStateFilesOwnedByAdministrators(t *testing.T) {
	d := stateFolder(t, nil)
	var owned []string
	statedir.Own = func(p string) error {
		if b, _ := os.ReadFile(p); len(b) > 0 {
			t.Errorf("%s had content before its owner was set", p)
		}
		owned = append(owned, filepath.Base(p))
		return nil
	}
	if err := writeNodeState(filepath.Join(d, "node.json"), &nodeState{ID: "n1", Secret: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := (svcFile{filepath.Join(d, "stopped-services.json")}).save(&svcRecord{Job: "j1"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := writeRemoveFiles(`C:\Program Files\hcimig\hcimig.exe`, `C:\Windows`); err != nil {
		t.Fatal(err)
	}
	if err := writeRequest(filepath.Join(d, "hyperv-host.request"), "stop"); err != nil {
		t.Fatal(err)
	}
	want := "node.json.tmp stopped-services.json.new " + removeScriptName + " " + removeTaskFileName + " hyperv-host.request"
	if got := strings.Join(owned, " "); got != want {
		t.Fatalf("owned %q, want %q", got, want)
	}
	// A file whose owner cannot be set is not kept: no node file is left.
	statedir.Own = func(string) error { return errors.New("access is denied") }
	os.Remove(filepath.Join(d, "node.json"))
	if err := writeNodeState(filepath.Join(d, "node.json"), &nodeState{ID: "n1", Secret: "s1"}); err == nil || fileExists(filepath.Join(d, "node.json")) || fileExists(filepath.Join(d, "node.json.tmp")) {
		t.Fatalf("%v", err)
	}
}
