package source

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// system writes the files of a system below a folder of its own; "-> x" is a link to x.
func system(t *testing.T, files map[string]string) string {
	root := t.TempDir()
	for p, text := range files {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if to := strings.TrimPrefix(text, "-> "); to != text {
			err = os.Symlink(to, p)
		} else {
			err = os.WriteFile(p, []byte(text), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// jobsOf: what starts on Tuesday, 8 December 2026, each with its times.
func jobsOf(s *inventory.Scheduled, l *time.Location) (out []string) {
	if s == nil {
		return []string{"nothing is known"}
	}
	from := time.Date(2026, 12, 8, 0, 0, 0, 0, l)
	for _, j := range s.Jobs {
		one := j.Name
		for _, at := range j.Between(from, from.AddDate(0, 0, 1), l) {
			one += " " + at.In(l).Format("15:04")
		}
		for _, ts := range j.Times {
			if ts.Often {
				one += " often"
			}
		}
		if j.TookS > 0 {
			one += fmt.Sprintf(" (%d s)", j.TookS)
		}
		if j.CatchesUp {
			one += " later"
		}
		if j.Elsewhere {
			one += " elsewhere"
		}
		out = append(out, one)
	}
	return out
}

func wantJobs(t *testing.T, s *inventory.Scheduled, l *time.Location, want ...string) {
	t.Helper()
	if got := jobsOf(s, l); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

var ict = time.FixedZone("ICT", 7*3600)

func TestWhatALinuxStartsByItself(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, ict)
	const timer = "[Timer]\nOnCalendar=*-*-* "
	debian := system(t, map[string]string{
		"etc/localtime": "-> /usr/share/zoneinfo/Asia/Bangkok",
		"etc/crontab": "SHELL=/bin/sh\n17 *\t* * *\troot\tcd / && run-parts --report /etc/cron.hourly\n" +
			"25 6\t* * *\troot\ttest -x /usr/sbin/anacron || { cd / && run-parts --report /etc/cron.daily; }\n30 2 * * *\troot\t/srv/erp/dayend.sh --password geheim\n",
		"etc/cron.d/e2scrub_all":                                  "30 3 * * 0 root test -e /run/systemd/system || SERVICE_MODE=1 /usr/libexec/e2fsprogs/e2scrub_all_cron\n",
		"etc/cron.d/certbot":                                      "0 */12 * * * root test -x /usr/bin/certbot && certbot -q renew\n",
		"etc/cron.d/own":                                          "15 4 * * * app /usr/bin/php /srv/shop/cron.php token=geheim\n",
		"etc/cron.d/old.dpkg-old":                                 "15 5 * * * app /srv/no\n",
		"etc/cron.d/old.rpmsave":                                  "15 5 * * * app /srv/no\n",
		"etc/cron.d/.placeholder":                                 "15 5 * * * app /srv/no\n",
		"var/lib/dpkg/info/certbot.conffiles":                     "/etc/cron.d/certbot\n/etc/letsencrypt/cli.ini\n",
		"var/spool/cron/crontabs/postgres":                        "# m h\n0 22 * * * pg_dump erp > /backup/erp.sql\n0 12 * * 2 pg_dump erp > /backup/noon.sql\n",
		"var/spool/cron/crontabs/root":                            "*/5 * * * * /srv/sync.sh\n@reboot /srv/boot.sh\n0 4 * * * run-parts /srv/daily\n",
		"etc/systemd/system/multi.wants/cron.service":             "-> /lib/systemd/system/cron.service",
		"lib/systemd/system/apt-daily.timer":                      timer + "6,18:00\nPersistent=true\n",
		"etc/systemd/system/timers.target.wants/apt-daily.timer":  "-> /lib/systemd/system/apt-daily.timer",
		"usr/lib/systemd/system/fstrim.timer":                     timer + "02:00\n",
		"etc/systemd/system/timers.target.wants/fstrim.timer":     "-> /usr/lib/systemd/system/fstrim.timer",
		"etc/systemd/system/other-name.timer":                     "-> /usr/lib/systemd/system/fstrim.timer",
		"etc/systemd/system/timers.target.wants/other-name.timer": "-> ../other-name.timer",
		"etc/systemd/system/send-gl.timer":                        timer + "22:30\nPersistent=true\n",
		"etc/systemd/system/timers.target.wants/send-gl.timer":    "-> /etc/systemd/system/send-gl.timer",
		"etc/systemd/system/moved.timer":                          timer + "01:00\n[Timer]\nUnit=other.service\n",
		"etc/systemd/system/moved.timer.d/10.conf":                "[Timer]\nOnCalendar=\nOnCalendar=03:00\n",
		"etc/systemd/system/timers.target.wants/moved.timer":      "-> ../moved.timer",
		"etc/systemd/system/back@.timer":                          timer + "05:00\n",
		"etc/systemd/system/timers.target.wants/back@db.timer":    "-> /etc/systemd/system/back@.timer",
		"etc/systemd/system/off.timer":                            timer + "07:00\n", // not started with the system
		"etc/systemd/system/masked.timer":                         "-> /dev/null",
		"etc/systemd/system/timers.target.wants/masked.timer":     "-> /etc/systemd/system/masked.timer",
	})
	var asked []string
	show := func(args ...string) string {
		asked = args
		return "Id=other.service\nInactiveExitTimestampMonotonic=5000000\nInactiveEnterTimestampMonotonic=1805000000\n\n" +
			"Id=send-gl.service\nInactiveExitTimestampMonotonic=9000000\nInactiveEnterTimestampMonotonic=5000000\n\nId=back@db.service\nInactiveExitTimestampMonotonic=0\nInactiveEnterTimestampMonotonic=0\n"
	}
	s := LinuxScheduled(debian, show, now)
	wantJobs(t, s, ict, "back@db 05:00", "cron.php 04:15", "dayend.sh 02:30", "moved 03:00 (1800 s)", "pg_dump 12:00 22:00", "send-gl 22:30 later", "sync.sh often")
	if s.Zone != "Asia/Bangkok" || !strings.HasPrefix(strings.Join(asked, " "), "show -p Id ") || len(asked) != 11 {
		t.Errorf("zone %q, asked %v", s.Zone, asked)
	}
	if out := fmt.Sprintf("%+v", s); strings.Contains(out, "geheim") {
		t.Errorf("a word of a command is told: %s", out)
	}

	redhat := system(t, map[string]string{
		"etc/localtime":           "no zone",
		"etc/crontab":             "SHELL=/bin/bash\n# nothing\n",
		"etc/cron.d/0hourly":      "01 * * * * root run-parts /etc/cron.hourly\n",
		"etc/cron.d/sysstat":      "*/10 * * * * root /usr/lib64/sa/sa1 1 1\n53 23 * * * root /usr/lib64/sa/sa2 -A\n",
		"var/spool/cron/oracle":   "0 1 * * * . /home/oracle/.bash_profile; /u01/scripts/rman_full.sh\n",
		"etc/rc.d/rc3.d/S90crond": "-> ../init.d/crond",
	})
	if s := LinuxScheduled(redhat, nil, now); s != nil {
		t.Errorf("a clock that cannot be read: %+v", s)
	}
	// One that is a copy of a zone's file says only how far it is from UTC.
	zone := "TZif\x00" + strings.Repeat("\x00", 15+4*4) + "\x00\x00\x00\x01\x00\x00\x00\x04" + "\x00\x00\x62\x70\x00\x00" + "+07\x00"
	if err := os.WriteFile(filepath.Join(redhat, "etc/localtime"), []byte(zone), 0o644); err != nil {
		t.Fatal(err)
	}
	if s := LinuxScheduled(redhat, nil, now); s == nil || s.Zone != "+07:00" {
		t.Errorf("a clock without a name: %+v", s)
	}
	os.Remove(filepath.Join(redhat, "etc/localtime"))
	wantJobs(t, LinuxScheduled(redhat, nil, now), time.UTC, "rman_full.sh 01:00")
	os.RemoveAll(filepath.Join(redhat, "etc/rc.d"))
	wantJobs(t, LinuxScheduled(redhat, nil, now), time.UTC) // its cron does not start
}

// taskRegistry is the registry of a Windows, by key and value.
type taskRegistry map[string]map[string][]byte

func (r taskRegistry) Keys(key string) (out []string) {
	seen := map[string]bool{}
	for k := range r {
		if in := strings.TrimPrefix(k, key+`\`); in != k {
			if in, _, _ = strings.Cut(in, `\`); !seen[in] {
				seen[in] = true
				out = append(out, in)
			}
		}
	}
	return out
}
func (r taskRegistry) Names(string) []string         { return nil }
func (r taskRegistry) Value(key, name string) []byte { return r[key][name] }

// circle is a damaged one: each of its keys holds itself.
type circle struct{ taskRegistry }

func (circle) Keys(string) []string { return []string{"x"} }

func dword(n int32) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(n)) }

func TestWhatAWindowsStartsByItself(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, ict)
	const daily = "<ScheduleByDay><DaysInterval>1</DaysInterval></ScheduleByDay>"
	task := func(at, settings, command string) string {
		return "<Task><Triggers><CalendarTrigger><StartBoundary>2026-01-01T" + at + ":00</StartBoundary>" + daily + "</CalendarTrigger></Triggers><Settings>" + settings +
			"</Settings><Actions><Exec><Command>" + command + "</Command><Arguments>/p geheim</Arguments></Exec></Actions></Task>"
	}
	const catchUp = "<StartWhenAvailable>true</StartWhenAvailable>"
	dir := system(t, map[string]string{
		"Day end":                                  task("22:00", "", `D:\erp\dayend.bat`),
		"shop/Nightly/Prices update":               task("03:00", "", `D:\shop\prices.exe`),
		"BrowserUpdateTaskMachineCore":             task("04:00", catchUp, `C:\x\BrowserUpdate.exe`),
		"Microsoft/Windows/Defrag/ScheduledDefrag": task("01:00", "", "defrag.exe"),
		"hcimig agent":                             task("05:00", "", "hcimig.exe"),
		"Left behind":                              task("06:00", "", "x.exe"),
		"Off":                                      task("07:00", "<Enabled>false</Enabled>", "x.exe"),
		"Backup":                                   task("23:30", catchUp, "wbadmin.exe"),
	})
	const tree, services = taskCache + `\Tree`, `SYSTEM\CurrentControlSet\Services\`
	id := func(s string) map[string][]byte {
		return map[string][]byte{"Id": []byte(strings.Join(strings.Split(s, ""), "\x00") + "\x00")}
	}
	ran := make([]byte, 36)
	binary.LittleEndian.PutUint64(ran[12:], 134000000000000000)
	binary.LittleEndian.PutUint64(ran[28:], 134000000000000000+2390*1e7)
	r := taskRegistry{
		`SYSTEM\CurrentControlSet\Control\TimeZoneInformation`: {"ActiveTimeBias": dword(-420)},
		tree + `\Day end`: id("{1}"), tree + `\shop\Nightly\Prices update`: id("{2}"), tree + `\BrowserUpdateTaskMachineCore`: id("{3}"),
		tree + `\Microsoft\Windows\Defrag\ScheduledDefrag`: id("{4}"), tree + `\hcimig agent`: id("{5}"), tree + `\Off`: id("{6}"), tree + `\backup`: id("{7}"),
		taskCache + `\Tasks\{1}`: {"DynamicInfo": ran}, taskCache + `\Tasks\{7}`: {"DynamicInfo": ran[:28]},
		services + "SQLSERVERAGENT": {"Start": dword(2)}, services + "SQLAgent$SHOP": {"Start": dword(3)}, services + "SQLBrowser": {"Start": dword(2)},
	}
	s := WindowsScheduled(dir, r, nil, now)
	wantJobs(t, s, ict, "Day end 22:00 (2400 s)", "Prices update 03:00", "SQL Server Agent elsewhere", "backup 23:30 later")
	if s.Zone != "+07:00" || strings.Contains(fmt.Sprintf("%+v", s), "geheim") {
		t.Errorf("%+v", s)
	}
	s = WindowsScheduled(filepath.Join(dir, "none"), r, func(n string) bool { return n == "SQLAgent$SHOP" }, now)
	wantJobs(t, s, ict, "SQL Server Agent (SHOP) elsewhere")
	if s := WindowsScheduled(dir, circle{r}, nil, now); s == nil || len(s.Jobs) > 0 {
		t.Errorf("a registry that leads in a circle: %+v", s)
	}
	delete(r, `SYSTEM\CurrentControlSet\Control\TimeZoneInformation`)
	if s := WindowsScheduled(dir, r, nil, now); s != nil {
		t.Errorf("a clock that is not known: %+v", s)
	}
}
