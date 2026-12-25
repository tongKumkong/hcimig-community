package receiver

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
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
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"vbs_must":true}}`)); g.Facts == nil || !g.Facts.VBSMust {
		t.Fatalf("its hypervisor: %+v", g.Facts)
	}
	// How an old Windows was sold goes on alone too, and so does its write filter.
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"sold_as":"OEM\u0007x"}}`)); g.Facts == nil || g.Facts.SoldAs != "OEM" {
		t.Fatalf("sold as: %+v", g.Facts)
	}
	if g, _ = ParseLook([]byte(`{"platform":"windows","look":{"write_filter":"uwf\u0007"}}`)); g.Facts == nil || g.Facts.WriteFilter != "uwf" {
		t.Fatalf("write filter: %+v", g.Facts)
	}
	// So does a CPU model that is too old for a Linux.
	g, err = ParseLook([]byte(`{"platform":"linux","look":{"cpu_short":"Fatal glibc error: CPU does not support x86-64-v3\u0007 ` + strings.Repeat("x", 90) + `"}}`))
	if err != nil || g.Facts == nil || !strings.HasPrefix(g.Facts.CPUShort, "Fatal glibc error: CPU does not support x86-64-v3 x") || len(g.Facts.CPUShort) != 80 {
		t.Fatalf("the CPU: %+v %v", g.Facts, err)
	}
	// Control characters and over-long text from a disk do not go on.
	g, _ = ParseLook([]byte(`{"hostname":"a\u0007b","os":"` + strings.Repeat("W", 200) + `"}`))
	if g.Hostname != "ab" || len(g.OS) != 80 {
		t.Fatalf("cleaned: %q %d", g.Hostname, len(g.OS))
	}
}
