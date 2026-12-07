package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The start loop of a system without systemd (rcLoop), run for real with a
// stand-in program. The faults it guards against were seen on a CentOS 6.6:
// a loop that never ended, and two agents after a second install.
func TestRCLoop(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the loop reads /proc")
	}
	dir := t.TempDir()
	p := svcPaths{program: filepath.Join(dir, "hcimig"), nodeFile: filepath.Join(dir, "state", "node.json"), rcLocal: filepath.Join(dir, "rc.local")}
	os.MkdirAll(filepath.Dir(p.nodeFile), 0o700)
	// The stand-in: notes its start (with HOME), then does what the file
	// "mode" says: run (until it is told to stop), or end with a status.
	prog := "#!/bin/sh\necho \"$$ $HOME\" >> " + dir + "/starts\ntrap 'exit 9' TERM INT\nm=$(cat " + dir + "/mode 2>/dev/null)\ncase \"$m\" in run|'') while :; do sleep 0.2; done ;; *) exit \"$m\" ;; esac\n"
	if err := os.WriteFile(p.program, []byte(prog), 0o755); err != nil {
		t.Fatal(err)
	}
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		return strings.TrimSpace(string(b))
	}
	pidOf := func(name string) int { n, _ := strconv.Atoi(read(name)); return n }
	alive := func(pid int) bool {
		if pid <= 1 {
			return false
		}
		b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		return err == nil && !strings.Contains(string(b), ") Z ")
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for i := 0; i < 100; i++ {
			if ok() {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("%s: not within 10 s (starts: %q, loop.pid %q, agent.pid %q)", what, read("starts"), read("state/loop.pid"), read("state/agent.pid"))
	}
	start := func() {
		t.Helper()
		c := exec.Command("/bin/sh", "-c", rcLoop(p, []string{"agent", "--foreground"}))
		c.Env = []string{"PATH=" + os.Getenv("PATH")} // no HOME, as from rc.local
		if err := c.Run(); err != nil {
			t.Fatal(err)
		}
	}
	line := rcLoop(p, []string{"agent"})
	if strings.Contains(line, "\n") || !strings.HasSuffix(line, "# "+serviceName) {
		t.Fatalf("not one line for rc.local: %q", line)
	}

	// 1. The loop starts the program, with a HOME.
	os.WriteFile(filepath.Join(dir, "mode"), []byte("run"), 0o644)
	start()
	wait("first agent", func() bool { return alive(pidOf("state/agent.pid")) && read("starts") != "" })
	loop1, agent1 := pidOf("state/loop.pid"), pidOf("state/agent.pid")
	if !strings.HasSuffix(strings.Split(read("starts"), "\n")[0], " /root") {
		t.Errorf("no HOME for the program: %q", read("starts"))
	}

	// 2. A second install: its loop takes over; the first agent and the
	// first loop end; one agent runs.
	start()
	wait("take-over", func() bool {
		// The stand-in program writes its pid, then its line in "starts":
		// on a loaded machine the count below was read between the two.
		return !alive(agent1) && !alive(loop1) && pidOf("state/loop.pid") != loop1 && alive(pidOf("state/agent.pid")) && pidOf("state/agent.pid") != agent1 &&
			len(strings.Split(read("starts"), "\n")) >= 2
	})
	loop2, agent2 := pidOf("state/loop.pid"), pidOf("state/agent.pid")
	if n := len(strings.Split(read("starts"), "\n")); n != 2 {
		t.Errorf("%d starts of the program after two installs, want 2: %q", n, read("starts"))
	}

	// 3. The program ends with a failure: started again after the pause.
	// (Not waited for here: the pause is 10 s.) It ends with status 0
	// (hcimig removed itself): the loop ends and takes its files with it.
	os.WriteFile(filepath.Join(dir, "mode"), []byte("0"), 0o644)
	// The running one is told to stop (status 9: a failure, so the loop
	// would start it again after its pause); to keep the test short the
	// loop is made to see "status 0" by letting the stand-in end itself.
	stopped := stopRCLoop(p)
	wait("removal by hand", func() bool { return !alive(agent2) && !alive(loop2) })
	if len(stopped) == 0 || fileExists(filepath.Join(dir, "state", "loop.pid")) || fileExists(filepath.Join(dir, "state", "agent.pid")) {
		t.Errorf("removal by hand: stopped %q, files left: loop.pid=%v agent.pid=%v", stopped, fileExists(filepath.Join(dir, "state", "loop.pid")), fileExists(filepath.Join(dir, "state", "agent.pid")))
	}

	// 4. Status 0 ends the loop at once and removes its two files.
	os.Remove(filepath.Join(dir, "starts"))
	start()
	wait("status 0", func() bool { return read("starts") != "" && !fileExists(filepath.Join(dir, "state", "loop.pid")) })
	time.Sleep(300 * time.Millisecond)
	if n := len(strings.Split(read("starts"), "\n")); n != 1 {
		t.Errorf("after status 0 the program was started %d times", n)
	}

	// 5. Status 3 (the node is no longer known) ends it too.
	os.WriteFile(filepath.Join(dir, "mode"), []byte("3"), 0o644)
	os.Remove(filepath.Join(dir, "starts"))
	start()
	wait("status 3", func() bool { return read("starts") != "" && !fileExists(filepath.Join(dir, "state", "loop.pid")) })

	// 6. No program (hcimig was removed): the loop ends without starting anything.
	os.Remove(p.program)
	os.Remove(filepath.Join(dir, "starts"))
	start()
	wait("no program", func() bool { return !fileExists(filepath.Join(dir, "state", "loop.pid")) })
	if read("starts") != "" {
		t.Errorf("something was started without a program: %q", read("starts"))
	}
}

// A second install replaces the start line in rc.local instead of leaving
// the old one (it may name another manager).
func TestAddRCLocalReplaces(t *testing.T) {
	f := filepath.Join(t.TempDir(), "rc.local")
	os.WriteFile(f, []byte("#!/bin/sh\ntouch /var/lock/subsys/local\n(old loop) & # "+serviceName+"\nexit 0\n"), 0o755)
	if err := addRCLocal(f, "NEW LINE # "+serviceName); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(f)
	s := string(b)
	if strings.Contains(s, "old loop") || strings.Count(s, "# "+serviceName) != 1 || !strings.Contains(s, "NEW LINE") || !strings.Contains(s, "touch /var/lock/subsys/local") || !strings.HasSuffix(strings.TrimSpace(s), "exit 0") {
		t.Fatalf("rc.local after a second install:\n%s", s)
	}
}

// The loop of an earlier build is told apart from other parents of an
// agent: only that one is ended at a removal.
func TestOldRCLoop(t *testing.T) {
	z := func(w ...string) string { return strings.Join(w, "\x00") + "\x00" }
	old := "(while :; do '/usr/local/sbin/hcimig' 'agent' '--manager' 'https://m' >/dev/null 2>&1; [ $? -eq 3 ] && break; sleep 10; done) & # " + serviceName
	for cl, want := range map[string]bool{
		z("/bin/sh", "-c", old):                                       true,  // started by the installer
		z("/bin/sh", "/etc/rc.d/rc.local"):                            true,  // started at boot (Red Hat)
		z("/bin/sh", "-e", "/etc/rc.local"):                           true,  // Debian
		z("/bin/sh", "-c", "trap \"\" HUP; ...", "hcimig-agent-loop"): false, // this build's loop
		z("-bash"):                                   false, // a person's shell
		z("/bin/bash", "/root/run-hcimig.sh"):        false,
		z("/usr/sbin/sshd", "-D"):                    false,
		z("/bin/sh", "-c", "while true; do x; done"): false,
		"": false,
	} {
		if got := oldRCLoop(cl); got != want {
			t.Errorf("oldRCLoop(%q) = %v, want %v", strings.ReplaceAll(cl, "\x00", " "), got, want)
		}
	}
}
