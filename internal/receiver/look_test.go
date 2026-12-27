package receiver

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func lookScript(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The look hands the destination disks to the program, reads its one line
// of JSON, and runs the release afterwards whatever happened.
func TestLookCommandRunsTheProbeAndAlwaysReleases(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "calls")
	cmd := lookScript(t, `echo "$1|$HCIMIG_PROBE_DISKS" >> `+rec+`
[ "$1" = --release ] && exit 0
echo '{"hostname":"dc01","os":"Windows Server 2019 Standard","platform":"windows","look":{"product_type":"LanmanNT","services":["NTDS","MSSQL$ERP","Spooler","bad name"]}}'
`)
	look := LookCommand(cmd, nil)
	var tl *trace.Logger // a nil logger records nothing
	g, err := look(tl, []transfer.TargetInfo{{Disk: 0, Device: "/dev/sda"}, {Disk: 1, Device: "/dev/sdb"}, {Disk: 2, Device: "/tmp/file.img"}})
	if err != nil {
		t.Fatal(err)
	}
	if g.Hostname != "dc01" || g.Platform != "windows" || g.Facts == nil || g.Facts.ProductType != "LanmanNT" {
		t.Fatalf("look %+v %+v", g, g.Facts)
	}
	// Only names of the kind asked for are kept: what is read off a disk
	// is not trusted further.
	if want := []string{"NTDS", "MSSQL$ERP"}; !reflect.DeepEqual(g.Facts.Services, want) {
		t.Fatalf("services %v, want %v", g.Facts.Services, want)
	}
	b, _ := os.ReadFile(rec)
	if got, want := strings.TrimSpace(string(b)), "|/dev/sda /dev/sdb\n--release|/dev/sda /dev/sdb"; got != want {
		t.Fatalf("calls:\n%s\nwant:\n%s", got, want)
	}

	// No destination disk that is a device (image files): no look at all.
	os.Remove(rec)
	if _, err := look(tl, []transfer.TargetInfo{{Device: "/tmp/a.img"}}); err == nil {
		t.Fatal("no device, no look")
	}
	if _, err := os.Stat(rec); err == nil {
		t.Fatal("the program must not run without a device")
	}

	// A look that fails, or prints nothing usable: an error, and the
	// release still runs.
	bad := lookScript(t, `echo "$1" >> `+rec+`
[ "$1" = --release ] && exit 0
exit 3
`)
	if _, err := LookCommand(bad, nil)(tl, []transfer.TargetInfo{{Device: "/dev/sda"}}); err == nil {
		t.Fatal("a failed look is an error")
	}
	b, _ = os.ReadFile(rec)
	if !strings.Contains(string(b), "--release") {
		t.Fatalf("release after a failed look: %q", b)
	}

	// A look that hangs is ended, and the release still runs.
	os.Remove(rec)
	old := LookLimit
	LookLimit = 200 * time.Millisecond
	defer func() { LookLimit = old }()
	hang := lookScript(t, `echo "$1" >> `+rec+`
[ "$1" = --release ] && exit 0
exec sleep 30
`)
	t0 := time.Now()
	if _, err := LookCommand(hang, nil)(tl, []transfer.TargetInfo{{Device: "/dev/sda"}}); err == nil || !strings.Contains(err.Error(), "longer than") {
		t.Fatalf("a look that hangs: %v", err)
	}
	if time.Since(t0) > 10*time.Second {
		t.Fatalf("the look was not ended in time: %s", time.Since(t0))
	}
	b, _ = os.ReadFile(rec)
	if !strings.Contains(string(b), "--release") {
		t.Fatalf("release after a look that hung: %q", b)
	}
}

// A look that takes too long is asked to end first, with all that it started: it lets go of the
// disks by itself. One that does not is ended. Nothing of it reads on when the release runs.
func TestALookThatIsEndedLeavesNothingRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the look runs in the boot image")
	}
	limit, grace := LookLimit, lookGrace
	LookLimit, lookGrace = 300*time.Millisecond, 500*time.Millisecond
	defer func() { LookLimit, lookGrace = limit, grace }()
	for name, c := range map[string][2]string{
		"one that hears":    {"trap 'echo let go >> REC; exit 143' TERM", "let go\nreleased"},
		"one that does not": {"trap '' TERM", "released"},
	} {
		dir := t.TempDir()
		rec, pid := filepath.Join(dir, "rec"), filepath.Join(dir, "pid")
		cmd := lookScript(t, strings.NewReplacer("REC", rec, "PID", pid).Replace(`if [ "$1" = --release ]; then
  kill -0 $(cat PID) 2>/dev/null && [ "$(ps -o stat= -p $(cat PID) | cut -c1)" != Z ] && echo "still reading" >> REC
  echo released >> REC; exit 0
fi
`+c[0]+`
sleep 30 & echo $! > PID
wait
sleep 30
`))
		t0 := time.Now()
		_, err := LookCommand(cmd, nil)(nil, []transfer.TargetInfo{{Device: "/dev/sda"}})
		if err == nil || !strings.Contains(err.Error(), "longer than") {
			t.Errorf("%s: %v", name, err)
		}
		if d := time.Since(t0); d > 5*time.Second {
			t.Errorf("%s: it took %s", name, d)
		}
		b, _ := os.ReadFile(rec)
		if got := strings.TrimSpace(string(b)); got != c[1] {
			t.Errorf("%s: %q, want %q", name, got, c[1])
		}
	}
}

func TestParseLook(t *testing.T) {
	// Nothing found on the disks.
	g, err := ParseLook([]byte("{}\n"))
	if err != nil || g.Facts != nil || g.OS != "" {
		t.Fatalf("empty look: %+v %v", g, err)
	}
	// A look with nothing in it counts as none.
	g, err = ParseLook([]byte(`{"platform":"linux","os":"Debian GNU/Linux 12","look":{"units":["sshd.service"]}}`))
	if err != nil || g.Facts != nil || g.Platform != "linux" {
		t.Fatalf("no database unit: %+v %v", g, err)
	}
	g, err = ParseLook([]byte(`{"platform":"linux","look":{"units":["postgresql.service"],"oratab":true,"procs":["postgres"]}}`))
	if err != nil || g.Facts == nil || len(g.Facts.Units) != 1 || !g.Facts.Oratab || g.Facts.Procs != nil {
		t.Fatalf("linux look: %+v %v", g.Facts, err)
	}
	if g, err = ParseLook([]byte(`{"platform":"linux","look":{"no_password":true}}`)); err != nil || g.Facts == nil || !g.Facts.NoPassword {
		t.Fatalf("no password: %+v %v", g, err)
	}
	for _, bad := range []string{"", "not json", strings.Repeat("x", 70<<10)} {
		if _, err := ParseLook([]byte(bad)); err == nil {
			t.Fatalf("%.20q must not be read", bad)
		}
	}
	// What may keep a Windows from its next start goes on, in plain
	// characters; so does little free room alone.
	g, err = ParseLook([]byte(`{"platform":"windows","look":{"dead_filters":["disks: xyzflt","disks: a b","x","volumes: \u0007nofile"],"free_mb":-3}}`))
	if err != nil || g.Facts == nil || strings.Join(g.Facts.DeadFilters, "|") != "disks: xyzflt|volumes: nofile" || g.Facts.FreeMB != nil {
		t.Fatalf("dead filters: %+v %v", g.Facts, err)
	}
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"free_mb":0}}`)); g.Facts == nil || g.Facts.FreeMB == nil {
		t.Fatalf("a full volume: %+v", g.Facts)
	}
	// What hung on the source, and its licences: only what is known, in names that fit
	// into a sentence. How a PC is reached is no question about a new VM.
	g, err = ParseLook([]byte(`{"platform":"windows","look":{"licences":{"Acme (x)":"FlexNet"},"licence_hosts":[{"kind":"mac","value":"001122AABBCC"},{"kind":"x"}],"attached":[{"kind":"usb","name":"Reader; v2. (Acme)"},{"kind":"bomb","name":"y"}],"desktop":"off"}}`))
	if err != nil || g.Facts == nil || g.Facts.Licences["Acme x"] != "FlexNet" || len(g.Facts.LicenceHosts) != 1 || g.Facts.LicenceHosts[0].Value != "00:11:22:aa:bb:cc" || len(g.Facts.Attached) != 1 || g.Facts.Attached[0].Name != "Reader, v2 (Acme)" || g.Facts.Desktop != "" {
		t.Errorf("devices and licences: %+v, %v", g, err)
	}
	if g, _ = ParseLook([]byte(`{"platform":"linux","look":{"attached":[{"kind":"bomb","name":"y"}],"desktop":"off"}}`)); g.Facts != nil {
		t.Errorf("nothing that is known: %+v", g.Facts)
	}
	// Who takes over from the source, in what can be read; the services of a running
	// system are none of a copy's.
	g, err = ParseLook([]byte(`{"platform":"windows","look":{"stand_ins":[{"kind":"cluster","name":"SQLCL","with":["DB2","DB2",""],"addrs":["192.0.2.50","x"]},{"kind":"bomb","name":"y"}],"mirrored":["db2","a b"],"mirror_stop":"drbd","with":{"mysql":["192.0.2.9"]}}}`))
	if err != nil || g.Facts == nil || !reflect.DeepEqual(g.Facts.StandIns, []inventory.StandIn{{Kind: "cluster", Name: "SQLCL", With: []string{"DB2"}, Addrs: []string{"192.0.2.50"}}}) || !reflect.DeepEqual(g.Facts.Mirrored, []string{"db2"}) || g.Facts.MirrorStop != "" || g.Facts.With != nil {
		t.Errorf("who takes over: %+v, %v", g.Facts, err)
	}
	// What it starts by itself at certain times goes on alone, within bounds; without a clock it says nothing.
	g, err = ParseLook([]byte(`{"platform":"linux","look":{"scheduled":{"zone":"Asia/Bangkok","jobs":[{"name":"day-end\u0007","times":[{"at":[1320,9999]}],"took_s":2390},{"name":"never","times":[{"at":[-1]}]}]}}}`))
	if err != nil || g.Facts == nil || !reflect.DeepEqual(g.Facts.Scheduled, &inventory.Scheduled{Zone: "Asia/Bangkok", Jobs: []inventory.ScheduledJob{{Name: "day-end", Times: []inventory.JobTimes{{At: []int{1320}}}, TookS: 2400}}}) {
		t.Errorf("what it starts by itself: %+v, %v", g.Facts, err)
	}
	if g, _ = ParseLook([]byte(`{"platform":"linux","look":{"scheduled":{"jobs":[{"name":"day-end","times":[{"at":[1320]}]}]}}}`)); g.Facts != nil {
		t.Errorf("jobs without a clock: %+v", g.Facts)
	}
	// Of a system that nobody recognised: the addresses that its settings name.
	g, err = ParseLook([]byte(`{"look":{"named_macs":[{"mac":"001122AABBCC","file":"config.boot"},{"mac":"00:11:22:aa:bb:cc","file":"config.boot.1"},{"mac":"router","file":"x"}]}}`))
	if err != nil || g.Platform != "" || g.Facts == nil || !reflect.DeepEqual(g.Facts.NamedMACs, []inventory.NamedMAC{{MAC: "00:11:22:aa:bb:cc", File: "config.boot"}}) {
		t.Errorf("the addresses in its settings: %+v, %v", g, err)
	}
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"vbs_must":true}}`)); g.Facts == nil || !g.Facts.VBSMust {
		t.Fatalf("its hypervisor: %+v", g.Facts)
	}
	// That it waits for a restart is no fact about its roles, and goes on alone.
	if g, _ = ParseLook([]byte(`{"platform":"windows","restart_wait_since":"2026-12-22T07:05:10Z"}`)); g.RestartWaitSince == nil || g.RestartWaitSince.Unix() != 1797923110 || g.Facts != nil {
		t.Fatalf("waits for a restart: %+v", g)
	}
	// How an old Windows was sold goes on alone too, and so does its write filter.
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"sold_as":"OEM\u0007x"}}`)); g.Facts == nil || g.Facts.SoldAs != "OEM" {
		t.Fatalf("sold as: %+v", g.Facts)
	}
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"write_filter":"uwf\u0007"}}`)); g.Facts == nil || g.Facts.WriteFilter != "uwf" {
		t.Fatalf("write filter: %+v", g.Facts)
	}
	// A database server that a service of Windows starts goes on alone too; a program
	// that is none, or that no service starts, does not.
	g, _ = ParseLook([]byte(`{"platform":"windows","look":{"engines":[{"service":"MySQL\u0007 HIS","program":"mysqld"},{"service":"Spooler","program":"spoolsv"},{"program":"mongod"}],"old_tables":-1,"old_tables_size":9,"links":{"mysql":"node"}}}`))
	if f := g.Facts; f == nil || len(f.Engines) != 1 || f.Engines[0] != (inventory.Engine{Service: "MySQL HIS", Program: "mysqld"}) || f.OldTables != 0 || f.OldTablesSize != 0 || f.Links != nil {
		t.Fatalf("database servers: %+v", f)
	}
	// So does a CPU model that is too old for a Linux.
	g, err = ParseLook([]byte(`{"platform":"linux","look":{"cpu_short":"Fatal glibc error: CPU does not support x86-64-v3\u0007 ` + strings.Repeat("x", 90) + `"}}`))
	if err != nil || g.Facts == nil || !strings.HasPrefix(g.Facts.CPUShort, "Fatal glibc error: CPU does not support x86-64-v3 x") || len(g.Facts.CPUShort) != 80 {
		t.Fatalf("the CPU: %+v %v", g.Facts, err)
	}
	// What the system needs of its disks is no fact for a person: it is held against the
	// disks that the new VM gets new and empty, and only the receiver says what comes of it.
	g, err = ParseLook([]byte(`{"platform":"windows","needed":[{"disk":"Hard disk 1","why":"paging"}],"look":{"needs":[{"why":"paging","on":"E:\u0007","dev":"part 1"}]}}`))
	if err != nil || g.Facts != nil || g.Needed != nil || !reflect.DeepEqual(g.Needs, []inventory.Need{{Why: inventory.NeedPaging, On: "E:", Dev: "part 1"}}) {
		t.Errorf("what it needs: %+v, %v", g, err)
	}
	// Control characters and over-long text from a disk do not go on.
	g, _ = ParseLook([]byte(`{"hostname":"a\u0007b","os":"` + strings.Repeat("W", 200) + `"}`))
	if g.Hostname != "ab" || len(g.OS) != 80 {
		t.Fatalf("cleaned: %q %d", g.Hostname, len(g.OS))
	}
}
