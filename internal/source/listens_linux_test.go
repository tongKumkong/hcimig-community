package source

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The ports a Linux serves, with the programs and units behind them, from a /proc
// made for the test; a second look does not read the processes again.
func TestLinuxListens(t *testing.T) {
	proc := t.TempDir()
	put := func(name, text string) {
		t.Helper()
		p := filepath.Join(proc, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	line := func(port, inode int) string {
		return fmt.Sprintf("   0: 00000000:%04X 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 %d 1 0 100 0 0 10 0\n", port, inode)
	}
	put("net/tcp", "  sl  local_address rem_address   st\n"+line(5432, 901)+line(2049, 902)+line(41000, 903))
	put("sys/net/ipv4/ip_local_port_range", "32768\t60999\n")
	put("77/comm", "postgres\n")
	put("77/cgroup", "0::/system.slice/system-postgresql.slice/postgresql@15-main.service\n")
	if err := os.MkdirAll(filepath.Join(proc, "77/fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[901]", filepath.Join(proc, "77/fd/5")); err != nil {
		t.Fatal(err)
	}
	udp := func(port, inode int) string {
		return fmt.Sprintf("  271: 00000000:%04X 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 %d 2 0000000000000000 0\n", port, inode)
	}
	put("net/udp", "   sl  local_address rem_address   st\n"+udp(514, 911))
	put("88/comm", "syslog-ng\n")
	put("88/cgroup", "0::/system.slice/syslog-ng.service\n")
	if err := os.MkdirAll(filepath.Join(proc, "88/fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[911]", filepath.Join(proc, "88/fd/7")); err != nil {
		t.Fatal(err)
	}
	var s steady
	now := time.Now()
	look := func(what string, udp ...inventory.Listen) {
		t.Helper()
		tcp, got := linuxListens(proc, &s, now)
		if want := []inventory.Listen{{Port: 2049}, {Port: 5432, By: "postgres", Unit: "postgresql@15-main.service"}}; !reflect.DeepEqual(tcp, want) {
			t.Fatalf("%s: %+v, want %+v", what, tcp, want)
		}
		if !reflect.DeepEqual(got, udp) {
			t.Fatalf("%s: UDP %+v, want %+v", what, got, udp)
		}
	}
	log := inventory.Listen{Port: 514, UDP: true, By: "syslog-ng", Unit: "syslog-ng.service"}
	look("the first look", log)
	put("77/comm", "not read again\n")
	look("the second look", log)

	// What opens a UDP port for a call is not named after it; a service that
	// somebody installs is, an hour later.
	put("net/udp", "   sl  local_address rem_address   st\n"+udp(514, 911)+udp(10010, 912))
	now = now.Add(5 * time.Minute)
	look("a call", log)
	put("net/udp", "   sl  local_address rem_address   st\n"+udp(514, 911)+udp(162, 913))
	now = now.Add(5 * time.Minute)
	look("a new service", log)
	now = now.Add(time.Hour)
	look("an hour later", inventory.Listen{Port: 162, UDP: true}, log)
}
