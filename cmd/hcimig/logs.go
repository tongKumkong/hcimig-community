package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"hcimig/internal/trace"
)

// hcimig logs: what a managed agent logged on this machine (agent.log in its
// log spool directory) and how many events the manager has not received
// yet. For the machine that cannot reach the manager, or before it ever
// enrolled: the manager has nothing about it then.
func logsMain(args []string) {
	fs := newFlags("logs")
	dir := fs.String("dir", "", "a log spool directory (the agent's --log-spool); default: every hcimig spool of this user")
	lines := fs.Int("lines", 40, "how many of the newest lines of each log to show (0: all)")
	fs.Parse(args)
	dirs := []string{}
	if *dir != "" {
		dirs = append(dirs, *dir)
	} else {
		dirs = spoolDirs()
	}
	if len(dirs) == 0 {
		fmt.Println("No hcimig agent log on this machine for this user.")
		fmt.Println("Run this as the user that runs the agent (on Linux usually with sudo), or give --dir with the agent's --log-spool directory.")
		return
	}
	for i, d := range dirs {
		if i > 0 {
			fmt.Println()
		}
		showSpool(d, *lines)
	}
}

// spoolDirs: the default spool directories of this user, newest first.
func spoolDirs() []string {
	var bases []string
	if b, err := os.UserCacheDir(); err == nil && b != "" {
		bases = append(bases, b)
	}
	bases = append(bases, os.TempDir())
	if runtime.GOOS != "windows" {
		// The service keeps its spool beside its node file
		// (/var/lib/hcimig); an earlier version kept it under /tmp.
		bases = append(bases, filepath.Dir(filepath.Dir(servicePaths().nodeFile)))
	}
	if r := os.Getenv("SystemRoot"); runtime.GOOS == "windows" && r != "" {
		// Installed as a service, the agent runs as SYSTEM and logs in
		// SYSTEM's profile; the person asking is an administrator (lab,
		// 2026-12-03: "hcimig logs" showed the installer's four lines and
		// nothing of the service that was copying).
		bases = append(bases, filepath.Join(r, "System32", "config", "systemprofile", "AppData", "Local"))
	}
	seen := map[string]bool{}
	var out []string
	for _, b := range bases {
		m, _ := filepath.Glob(filepath.Join(b, "hcimig", "log-spool-*"))
		for _, d := range m {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	mod := func(d string) time.Time {
		var t time.Time
		for _, f := range []string{"agent.log", "events.jsonl", "state.json"} {
			if st, err := os.Stat(filepath.Join(d, f)); err == nil && st.ModTime().After(t) {
				t = st.ModTime()
			}
		}
		return t
	}
	sort.SliceStable(out, func(a, b int) bool { return mod(out[a]).After(mod(out[b])) })
	return out
}

func showSpool(dir string, lines int) {
	fmt.Printf("== %s\n", dir)
	switch n, newest, err := trace.SpoolPending(dir); {
	case err != nil:
		fmt.Println("   no events waiting for the manager")
	case n == 0:
		fmt.Println("   the manager has received every event")
	default:
		fmt.Printf("   %d event(s) not yet received by the manager (newest %s): they are sent when the agent reaches it again\n",
			n, newest.Local().Format("2006-01-02 15:04:05 -0700"))
	}
	path := filepath.Join(dir, "agent.log")
	tail, total, err := tailLines(path, lines)
	if err != nil {
		fmt.Println("   no agent.log here (an agent older than this program, or started with --log-file off)")
		return
	}
	if lines > 0 && total > len(tail) {
		fmt.Printf("   the last %d of %d lines of %s (older lines: agent.log.1, agent.log.2):\n", len(tail), total, path)
	} else {
		fmt.Printf("   %s:\n", path)
	}
	for _, l := range tail {
		fmt.Println("   " + l)
	}
}

// tailLines returns the last n lines of a file (n <= 0: all) and how many
// it has.
func tailLines(path string, n int) ([]string, int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	var ring []string
	total := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		total++
		ring = append(ring, strings.TrimRight(sc.Text(), "\r"))
		if n > 0 && len(ring) > 2*n {
			ring = append(ring[:0], ring[len(ring)-n:]...)
		}
	}
	if n > 0 && len(ring) > n {
		ring = ring[len(ring)-n:]
	}
	return ring, total, sc.Err()
}
