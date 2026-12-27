package source

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// TestLiveDatabase says of one running database server what linuxFacts would, for
// scripts/live-databases.sh: HCIMIG_FACTS_PID is its first process.
func TestLiveDatabase(t *testing.T) {
	pid := os.Getenv("HCIMIG_FACTS_PID")
	if pid == "" {
		t.Skip("only with scripts/live-databases.sh")
	}
	proc := filepath.Join("/proc", pid)
	link, why := mysqlLink(proc)
	with := map[string]bool{} // the other servers, by address
	if why != "" || strings.TrimSpace(readSmall(filepath.Join(proc, "comm"))) == "mongod" {
		for _, a := range dialledTo(proc, "") {
			with[a] = true
		}
	}
	children, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, c := range children {
		// "pid (name) state ppid": a process of this PostgreSQL.
		_, rest, _ := strings.Cut(readSmall(c), ") ")
		if f := strings.Fields(rest); len(f) < 2 || f[1] != pid {
			continue
		}
		line, _ := os.ReadFile(filepath.Join(filepath.Dir(c), "cmdline"))
		if l, w := inventory.PartnerProc(string(line)); w != "" {
			if why == "" || link != "" {
				link, why = l, w
			}
			to := []string{inventory.SenderTo(string(line))}
			if l != "" {
				to = dialledTo(filepath.Dir(c), "")
			}
			for _, a := range to {
				with[a] = true
			}
		}
	}
	what := link
	if what == "" {
		what = "alone"
		if why != "" {
			what = "sends"
		} else if len(with) > 0 {
			what = "member"
		}
	}
	others := []string{}
	for a := range with {
		others = append(others, a)
	}
	sort.Strings(others)
	n, size := oldTables(filepath.Join(proc, "cwd")+"/", time.Now())
	fmt.Printf("FACTS %s with=%s (%s), program %s, unit %q, %d MyISAM tables, %d bytes\n", what, strings.Join(others, ","), why, strings.TrimSpace(readSmall(filepath.Join(proc, "comm"))), cgroupUnit(readSmall(filepath.Join(proc, "cgroup"))), n, size)
}
