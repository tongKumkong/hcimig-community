package manager

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The short install line, run by a shell with programs that stand in for
// the system's: a Debian without curl got "command not found" and reported
// success, and so did an agent that refused to install.
func TestInstallLineRunsWithCurlOrWgetAndKeepsTheResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell line")
	}
	m, _ := testManager(t)
	const key = "S3BpblNwaw=="
	m.spki, m.fp = key, "AABB"
	line := m.enrollCommands(false, "hcj_code")["linux"]
	const refused = "the server refuses the program"
	agent := "#!/bin/sh\necho agent \"$HCIMIG_ENROLL\" \"$@\" >> \"$LOG\"\nexit ${AGENT_RC:-0}\n"
	fetch := func(name, out string) string { // $out: where the option for the file's name is
		return "#!/bin/sh\necho " + name + " \"$@\" >> \"$LOG\"\n[ -z \"$REFUSE\" ] || exit 60\nwhile [ $# -gt 0 ]; do [ \"$1\" = " + out + " ] && f=$2; shift; done\ncat > \"$f\" <<'X'\n" + agent + "X\n"
	}
	for _, c := range []struct {
		name  string
		tools []string
		env   []string
		rc    int
		want  []string // in the log, in this order
	}{
		{"curl", []string{"curl", "wget"}, nil, 0, []string{"curl ", "agent hcj_code agent --manager"}},
		{"no curl", []string{"wget"}, nil, 0, []string{"wget ", "agent hcj_code agent --manager"}},
		{"neither", nil, nil, 127, nil},
		{"another key", []string{"curl", "wget"}, []string{"REFUSE=1"}, 60, []string{"curl ", "wget "}},
		{"the agent does not install", []string{"curl"}, []string{"AGENT_RC=3"}, 3, []string{"curl ", "agent "}},
		{refused, []string{"curl"}, nil, 126, []string{"curl "}},
	} {
		dir, bin := t.TempDir(), t.TempDir()
		log := filepath.Join(bin, "log")
		for _, p := range []string{"sh", "env", "chmod", "rm", "uname", "cat"} {
			real, err := exec.LookPath(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(real, filepath.Join(bin, p)); err != nil {
				t.Fatal(err)
			}
		}
		for _, p := range c.tools {
			if err := os.WriteFile(filepath.Join(bin, p), []byte(fetch(p, map[string]string{"curl": "-o", "wget": "-O"}[p])), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		left := 0
		if c.name == refused { // a file without the right to run is refused the same way
			left = 1
			os.Remove(filepath.Join(bin, "chmod"))
			if err := os.WriteFile(filepath.Join(bin, "chmod"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command(filepath.Join(bin, "sh"), "-c", line)
		cmd.Dir, cmd.Env = dir, append([]string{"PATH=" + bin, "LOG=" + log}, c.env...)
		out, _ := cmd.CombinedOutput()
		if rc := cmd.ProcessState.ExitCode(); rc != c.rc {
			t.Errorf("%s: exit %d, want %d: %s", c.name, rc, c.rc, out)
		}
		b, _ := os.ReadFile(log)
		rest := string(b)
		for _, w := range c.want {
			i := strings.Index(rest, w)
			if i < 0 {
				t.Errorf("%s: %q not in %q", c.name, w, b)
				break
			}
			rest = rest[i+len(w):]
		}
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" && !strings.HasPrefix(l, "agent ") && !strings.Contains(l, "--pinnedpubkey sha256//"+key) {
				t.Errorf("%s: a download without the manager's key: %q", c.name, l)
			}
		}
		if l, _ := os.ReadDir(dir); len(l) != left {
			t.Errorf("%s: %d files left behind, want %d", c.name, len(l), left)
		}
		if strings.Contains(string(out), "programs may not run in this folder") != (left == 1) {
			t.Errorf("%s: said %s", c.name, out)
		}
		if strings.Contains(string(out), "the program did not come") != (c.rc == 127 || c.rc == 60) {
			t.Errorf("%s: said %s", c.name, out)
		}
	}
}
