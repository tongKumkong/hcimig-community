package statedir

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The folder's protection with the real Windows calls: run on a throw-away
// Windows as an administrator (or the system account), by hand:
//
//	HCIMIG_REAL_WINDOWS=<a standard user's name> statedir.test.exe -test.v -test.run Real
//
// It works in a folder of its own, never in %ProgramData%\hcimig.
func TestRealStateFolder(t *testing.T) {
	user := os.Getenv("HCIMIG_REAL_WINDOWS")
	if user == "" {
		t.Skip("set HCIMIG_REAL_WINDOWS to a standard user's name on a throw-away Windows")
	}
	old := Path
	defer func() { Path = old }()
	base := filepath.Join(os.Getenv("ProgramData"), "hcimig-realtest")
	os.RemoveAll(base)
	if err := os.Mkdir(base, 0o755); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	dir := filepath.Join(base, "state")
	Path = func() string { return dir }
	run := func(a ...string) {
		t.Helper()
		if out, err := exec.Command(a[0], a[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %v: %s", a, err, out)
		}
	}
	safe := func(what string) {
		t.Helper()
		c := Check()
		t.Logf("%s: %s", what, c)
		if !strings.Contains(c, "as it must be yes") {
			t.Fatalf("%s: not safe: %s", what, c)
		}
		out, _ := exec.Command("icacls", dir, "/T").CombinedOutput()
		if low := strings.ToLower(string(out)); strings.Contains(low, strings.ToLower(user)) || strings.Contains(low, "everyone") || strings.Contains(low, `builtin\users`) {
			t.Fatalf("%s: somebody else still has rights:\n%s", what, out)
		}
	}

	// 1. Made new.
	if _, err := Ensure(); err != nil {
		t.Fatal(err)
	}
	safe("made new")
	secret := filepath.Join(dir, "node.json")
	if err := CreateNew(secret, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := CreateNew(secret, []byte(`{"a":1}`)); err != nil { // again, over its own
		t.Fatal(err)
	}
	safe("with a file")

	// 2. A lock file held open: the folder is still found safe.
	lock, err := os.OpenFile(filepath.Join(dir, "agent.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := Own(lock.Name()); err != nil {
		t.Fatal(err)
	}
	safe("with a file of ours held open")
	lock.Close()

	// 3. Made beforehand by the user, with rights, files and a link of theirs.
	os.RemoveAll(dir)
	target := filepath.Join(base, "target")
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.MkdirAll(target, 0o755)
	os.WriteFile(filepath.Join(target, "mine.txt"), []byte("keep"), 0o644)
	for _, n := range []string{"shadows.txt", "hyperv-host.request", `sub\deep.txt`} {
		os.WriteFile(filepath.Join(dir, n), []byte("planted"), 0o644)
	}
	run("cmd", "/c", "mklink", "/J", filepath.Join(dir, "link"), target)
	run("icacls", dir, "/grant", user+":(OI)(CI)F", "*S-1-1-0:(OI)(CI)F", "/Q")
	run("icacls", dir, "/setowner", user, "/T", "/L", "/Q")
	var said []string
	ol := Logf
	Logf = func(f string, a ...interface{}) { said = append(said, f) }
	_, err = Ensure()
	Logf = ol
	if err != nil {
		t.Fatal(err)
	}
	safe("after the user's folder was taken over")
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Errorf("%d planted entries are still there: %v", len(ents), ents)
	}
	if b, err := os.ReadFile(filepath.Join(target, "mine.txt")); err != nil || string(b) != "keep" {
		t.Errorf("the link was followed: %v", err)
	}
	if len(said) < 4 {
		t.Errorf("%d line(s) said about the planted entries, want one each", len(said))
	}

	// 4. A link in the place of the folder itself.
	os.RemoveAll(dir)
	run("cmd", "/c", "mklink", "/J", dir, target)
	if _, err := Ensure(); err != nil {
		t.Fatal(err)
	}
	safe("after a link in its place")
	if _, err := os.Stat(filepath.Join(target, "mine.txt")); err != nil {
		t.Errorf("what the link led to was changed: %v", err)
	}
	t.Logf("run on %s/%s", runtime.GOOS, runtime.GOARCH)
}
