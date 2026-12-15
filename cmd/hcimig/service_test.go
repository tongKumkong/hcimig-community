package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The node file: the node's own id and secret, readable by its owner only;
// the install code is never in it.
func TestNodeFileIsPrivateAndHoldsNoCode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hcimig", "node.json")
	if err := writeNodeState(p, &nodeState{Manager: "https://192.0.2.5:8443", ID: "n1", Secret: "s1", Name: "web01"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(p)
		di, _ := os.Stat(filepath.Dir(p))
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Fatalf("modes %v %v", fi.Mode(), di.Mode())
		}
	}
	s, err := readNodeState(p)
	if err != nil || s.ID != "n1" || s.Secret != "s1" {
		t.Fatalf("%v %+v", err, s)
	}
	b, _ := os.ReadFile(p)
	if strings.Contains(string(b), "enroll") || strings.Contains(string(b), "code") {
		t.Fatalf("the node file names a credential to enrol with: %s", b)
	}
}

// rc.local (a Linux without systemd): the start line goes before "exit 0",
// once, and goes again without touching the rest.
func TestRCLocalLine(t *testing.T) {
	p := filepath.Join(t.TempDir(), "rc.local")
	os.WriteFile(p, []byte("#!/bin/sh\necho mine\nexit 0\n"), 0o755)
	line := "(while :; do 'x'; done) & # " + serviceName
	for i := 0; i < 2; i++ {
		if err := addRCLocal(p, line); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(p)
	if strings.Count(string(b), serviceName) != 1 || !strings.HasSuffix(string(b), line+"\nexit 0\n") {
		t.Fatalf("%q", b)
	}
	if ok, err := dropRCLocal(p); !ok || err != nil {
		t.Fatal(ok, err)
	}
	b, _ = os.ReadFile(p)
	if string(b) != "#!/bin/sh\necho mine\nexit 0\n" {
		t.Fatalf("%q", b)
	}
	if ok, _ := dropRCLocal(p); ok {
		t.Fatal("dropped a line that is not there")
	}
}

// SUSE 11 and before run after.local, never rc.local.
func TestRCFileOfASystem(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "etc/init.d"), 0o755)
	if f := rcFile(root); f != filepath.Join(root, "etc/rc.local") {
		t.Fatal(f)
	}
	os.WriteFile(filepath.Join(root, "etc/SuSE-release"), nil, 0o644)
	f := rcFile(root)
	if f != filepath.Join(root, "etc/init.d/after.local") {
		t.Fatal(f)
	}
	if l := (svcPaths{rcLocal: f}).rcFiles(); len(l) != 2 || l[1] != "/etc/rc.local" {
		t.Fatalf("a line of an earlier build is not found: %v", l)
	}
	if l := (svcPaths{rcLocal: "/etc/rc.local"}).rcFiles(); len(l) != 1 {
		t.Fatal(l)
	}
}

// What leaves a service: a managed agent on the machine it reads, by
// default. Not --foreground, not a reader of VMs or images, not the boot
// image, not the service itself.
func TestWhenAServiceIsLeft(t *testing.T) {
	for _, c := range []struct {
		a    agentFlags
		want bool
	}{
		{agentFlags{manager: "https://m"}, true},
		{agentFlags{manager: "https://m", foreground: true}, false},
		{agentFlags{manager: "https://m", nodeFile: "/var/lib/hcimig/node.json"}, false},
		{agentFlags{manager: "https://m", vsphere: "https://vc"}, false},
		{agentFlags{manager: "https://m", images: multi{"a.img"}}, false},
		{agentFlags{manager: "https://m", via: "col-1"}, false},
		{agentFlags{}, false},
	} {
		if got := c.a.wantService(); got != c.want && !bootImage() {
			t.Errorf("%+v: %v", c.a, got)
		}
	}
}

// The words of the service's command line survive the shell.
func TestShellJoin(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh")
	}
	words := []string{"/usr/local/sbin/hcimig", "agent", "--manager", "https://192.0.2.5:8443#sha256=ab", "--name", "it's db"}
	out, err := exec.Command("sh", "-c", "printf '%s\\n' "+shellJoin(words)).Output()
	if err != nil || strings.TrimSpace(string(out)) != strings.Join(words, "\n") {
		t.Fatalf("%v %q", err, out)
	}
}

func TestTaskXMLIsUTF16(t *testing.T) {
	b := utf16File("<a>ü</a>")
	if b[0] != 0xff || b[1] != 0xfe || len(b) != 2+2*8 || b[2] != '<' || b[3] != 0 {
		t.Fatalf("% x", b)
	}
}

// M: the new program takes the old one's place; the old one is gone.
func TestReplaceProgram(t *testing.T) {
	d := t.TempDir()
	prog, tmp := filepath.Join(d, "hcimig"), filepath.Join(d, "hcimig.new")
	os.WriteFile(prog, []byte("old"), 0o755)
	os.WriteFile(tmp, []byte("new"), 0o755)
	if err := replaceProgram(prog, tmp); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(prog); string(b) != "new" {
		t.Fatalf("program %q", b)
	}
	if _, err := os.Stat(tmp); err == nil {
		t.Fatal("the downloaded file is left")
	}
	if !sameFile(prog, prog) || sameFile(prog, filepath.Join(d, "other")) {
		t.Fatal("sameFile")
	}
}

// The service file's ExecStart: the program's path bare (systemd before 218
// drops a line whose path is quoted), and no character systemd would replace.
func TestUnitExecForOldSystemd(t *testing.T) {
	got := unitExec([]string{"/usr/local/sbin/hcimig", "agent", "--manager", "https://192.0.2.1:8443#sha256=ab", "--name", "db 1; 50% of \"$A\" \\"})
	want := `/usr/local/sbin/hcimig agent --manager https://192.0.2.1:8443#sha256=ab --name "db 1; 50%% of \"$$A\" \\"`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
