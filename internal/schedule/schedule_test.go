package schedule

import (
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"hcimig/internal/inventory"
)

var bangkok = time.FixedZone("+07:00", 7*3600)

// starts: when a job with these times starts in the days from a Monday, 7 December 2026, on.
func starts(ts []inventory.JobTimes, days int) string {
	j := inventory.ScheduledJob{Name: "j", Times: ts}
	from := time.Date(2026, 12, 7, 0, 0, 0, 0, bangkok)
	var out []string
	for _, t := range j.Between(from, from.AddDate(0, 0, days), bangkok) {
		out = append(out, t.In(bangkok).Format("Mon2 15:04"))
	}
	for _, t := range ts {
		if t.Often {
			out = append(out, "often")
		}
	}
	return strings.Join(out, ", ")
}

func TestACronTable(t *testing.T) {
	for _, c := range []struct{ line, want string }{
		{"0 22 * * * /opt/erp/dayend.sh", "Mon7 22:00, Tue8 22:00, Wed9 22:00"},
		{"30 1,13 * * mon-wed /x", "Mon7 01:30, Mon7 13:30, Tue8 01:30, Tue8 13:30, Wed9 01:30, Wed9 13:30"},
		{"0 0-23/6 8 DEC *\t/x", "Tue8 00:00, Tue8 06:00, Tue8 12:00, Tue8 18:00"},
		{"5 4 8 * wed /x", "Tue8 04:05, Wed9 04:05"}, // one of the two is enough
		{"5 4 */2 * wed /x", "Wed9 04:05"},           // unless one begins with a star
		{"5 4 8 11 * /x", ""},
		{"0 3 * * 7 /x", ""},
		{"10~40 3 * * 1 /x", "Mon7 03:10"},
		{"@daily /x", "Mon7 00:00, Tue8 00:00, Wed9 00:00"},
		{"@reboot /x", ""},
		{"*/5 * * * * /x", "often"},
		{"0/20 1-2 * * tue /x", "Tue8 01:00, Tue8 01:20, Tue8 01:40, Tue8 02:00, Tue8 02:20, Tue8 02:40"},
		{"-0 5 * * 2 /x", "Tue8 05:00"},
		{"CRON_TZ=UTC\n0 22 * * mon /x", "Tue8 05:00"},
		{"MAILTO = ops\n0 6 * * 1 /x", "Mon7 06:00"},
		{"60 1 * * * /x", ""}, {"1 2 3 /x", ""}, {"0 5 * * funday /x", ""}, {"0 5-3 * * * /x", ""}, {"0 */0 * * * /x", ""}, {"# 0 1 * * * /x", ""}, {"0 1 * * *", ""},
	} {
		var ts []inventory.JobTimes
		for _, l := range Table(c.line, false) {
			ts = append(ts, l.Times)
		}
		if got := starts(ts, 3); got != c.want {
			t.Errorf("%s: %s, want %s", c.line, got, c.want)
		}
	}
	l := Table("SHELL=/bin/sh\n17 *\t* * *\troot    cd / && run-parts --report /etc/cron.hourly\n0 2 * * * root /opt/a b\n", true)
	if len(l) != 2 || l[0].Command != "cd / && run-parts --report /etc/cron.hourly" || l[1].Command != "/opt/a b" {
		t.Errorf("a table with users: %+v", l)
	}
}

// A job is called by the program that does its work, and nothing else of the command is told.
func TestWhatACommandIsCalledBy(t *testing.T) {
	for command, want := range map[string]string{
		"/opt/erp/bin/dayend.sh --user x --password geheim":                         "dayend.sh",
		"cd /var/www/html && php artisan schedule:run >> /dev/null 2>&1":            "artisan",
		"mysqldump --all-databases -pgeheim > /backup/all.sql":                      "mysqldump",
		"MYSQL_PWD=geheim /usr/bin/mysqldump erp | gzip > /backup/$(date +\\%F).gz": "mysqldump",
		". /etc/profile; /u01/scripts/bk.sh full":                                   "bk.sh",
		"/usr/bin/flock -w 10 /tmp/x.lock /srv/x/run.sh":                            "run.sh",
		"flock -n /tmp/x.lock -c '/srv/x/run.sh a'":                                 "run.sh",
		"su - oracle -c \"/home/oracle/rman.sh\"":                                   "rman.sh",
		"sudo -u postgres pg_dump erp":                                              "pg_dump",
		"nice -n 19 ionice -c3 /usr/local/bin/backup":                               "backup",
		"[ -x /usr/bin/x ] && /usr/bin/x2 -a":                                       "x2",
		"/usr/bin/php /var/www/shop/cron.php":                                       "cron.php",
		"curl -s https://user:geheim@192.0.2.7/run":                                 "curl",
		"python3 -m backup.run":                                                     "backup.run",
		"python3 -c 'import geheim'":                                                "python3",
		"java -Xmx1g -cp /a:/b com.example.Batch geheim":                            "com.example.Batch",
		"java -jar /opt/x/batch.jar":                                                "batch.jar",
		"bash -c 'cd /srv && ./run.sh'":                                             "run.sh",
		"$HOME/bin/job geheim":                                                      "job",
		"/opt/x/$TASK geheim":                                                       "", // the shell puts it together
		"/bin/date >> /var/log/x; sleep 30; /opt/x/job2":                            "job2",
		"if [ $(date +\\%d) -eq 1 ]; then /opt/x/month.sh; fi":                      "month.sh",
		"timeout -k 10 1h /opt/x/long.sh":                                           "long.sh",
		"/opt/x/mail.sh%Subject: geheim":                                            "mail.sh",
		"PATH=/x":                                                                   "",
	} {
		if got := NameOf(command); got != want {
			t.Errorf("%s: %q, want %q", command, got, want)
		}
	}
}

func TestWhichCommandsAreTheSystemsOwn(t *testing.T) {
	for _, c := range []string{"cd / && run-parts --report /etc/cron.hourly", "test -x /usr/sbin/anacron || ( cd / && run-parts --report /etc/cron.daily )", "/usr/sbin/raid-check",
		"/usr/lib64/sa/sa1 1 1", "[ -x /usr/lib/php/sessionclean ] && if [ ! -d /run/systemd/system ]; then /usr/lib/php/sessionclean; fi",
		"test -e /run/systemd/system || SERVICE_MODE=1 /sbin/e2scrub_all -A -r", "/usr/libexec/pcp/bin/pmlogger_daily > /dev/null", "/usr/lib/x/count >> /srv/count.log 2>&1",
		"if [ -x /usr/share/mdadm/checkarray ] && [ $(date +\\%d) -le 7 ]; then /usr/share/mdadm/checkarray --cron --all --idle --quiet; fi"} {
		if !Housekeeping(c) {
			t.Errorf("not the system's: %s", c)
		}
	}
	for _, c := range []string{"/opt/erp/dayend.sh", "mysqldump erp > /backup/erp.sql", "/usr/bin/pg_dump -U postgres erp", "/usr/local/sbin/job", "/usr/bin/rsync -a /etc/ backup@192.0.2.9:etc/",
		"/usr/sbin/logrotate /etc/own.conf", "/usr/sbin/shutdown -r now", "/usr/lib/x/sync-all && /sbin/reboot", "/usr/sap/ABC/run"} {
		if Housekeeping(c) {
			t.Errorf("taken for the system's: %s", c)
		}
	}
}

func TestTheCalendarOfSystemd(t *testing.T) {
	for _, c := range []struct{ said, want string }{
		{"*-*-* 22:00:00", "Mon7 22:00, Tue8 22:00, Wed9 22:00"},
		{"Mon..Tue 22:30", "Mon7 22:30, Tue8 22:30"},
		{"Sat..Mon,Wed 01:00", "Mon7 01:00, Wed9 01:00"},
		{"Tuesday", "Tue8 00:00"},
		{"Mon-Tue *-*-* 5:00", "Mon7 05:00, Tue8 05:00"},
		{"daily", "Mon7 00:00, Tue8 00:00, Wed9 00:00"},
		{"weekly", "Mon7 00:00"},
		{"monthly", ""}, {"quarterly", ""},
		{"minutely", "often"},
		{"*:0/15", "often"},
		{"00/8:05", "Mon7 00:05, Mon7 08:05, Mon7 16:05, Tue8 00:05, Tue8 08:05, Tue8 16:05, Wed9 00:05, Wed9 08:05, Wed9 16:05"},
		{"2026-12-08 21:00", "Tue8 21:00"}, {"2027-12-08 21:00", ""}, {"12-08,09 06,18:00", "Tue8 06:00, Tue8 18:00, Wed9 06:00, Wed9 18:00"},
		{"*-*-8..9", "Tue8 00:00, Wed9 00:00"},
		{"Mon *-*-* 22:00 UTC", "Tue8 05:00"}, {"Mon *-*-* 22:00 Asia/Tokyo", "Mon7 20:00"},
		{"22", ""}, {"Mon Tue", ""}, {"funday", ""}, {"25:00", ""}, {"*-*-* 1:2:3:4", ""}, {"*-13-01", ""}, {"", "Mon7 00:00, Tue8 00:00, Wed9 00:00"},
	} {
		var ts []inventory.JobTimes
		if x, ok := Calendar(c.said); ok {
			ts = append(ts, x)
		}
		if got := starts(ts, 3); got != c.want {
			t.Errorf("%s: %s, want %s", c.said, got, c.want)
		}
	}
	for said, want := range map[string]string{"*-*~01 03:00": "Thu31 03:00", "*-*~02 03:00": "Wed30 03:00", "Mon *-*~07/1 04:00": "Mon28 04:00", "Sun *-*-1..7": "", "Sun *-*-8..14": "Sun13 00:00"} {
		x, ok := Calendar(said)
		if got := starts([]inventory.JobTimes{x}, 25); !ok || got != want {
			t.Errorf("%s: %s, want %s", said, got, want)
		}
	}
	ts, later, unit := Timer("[X-Note]\nUnit=x\n[Timer]\nOnCalendar=Mon 01:00\nPersistent=true\nUnit=dayend.service\n[X-Note]\nUnit=y\n[Timer]\nOnCalendar=\nOnCalendar=Tue 02:00\n#OnCalendar=Wed 03:00\n")
	if starts(ts, 3) != "Tue8 02:00" || !later || unit != "dayend.service" {
		t.Errorf("a timer that another file changes: %s %v %q", starts(ts, 3), later, unit)
	}
	ts, later, unit = Timer("[Timer]\nOnBootSec=5min\nOnUnitActiveSec=10min\n")
	if len(ts) > 0 || later || unit != "" {
		t.Errorf("one without a time of the day: %v %v %q", ts, later, unit)
	}
}

// taskXML is the file of a task as Windows writes it.
func taskXML(triggers, settings, command string) []byte {
	s := `<?xml version="1.0" encoding="UTF-16"?>
<Task version="1.2" xmlns="http://schemas.microsoft.com/windows/2004/02/mit/task">
  <RegistrationInfo><Author>HOTEL\admin</Author></RegistrationInfo>
  <Triggers>` + triggers + `</Triggers>
  <Principals><Principal id="Author"><UserId>S-1-5-18</UserId></Principal></Principals>
  <Settings><MultipleInstancesPolicy>IgnoreNew</MultipleInstancesPolicy>` + settings + `</Settings>
  <Actions Context="Author"><Exec><Command>` + command + `</Command><Arguments>/p geheim</Arguments></Exec></Actions>
</Task>`
	out := []byte{0xFF, 0xFE}
	for _, u := range utf16.Encode([]rune(s)) {
		out = append(out, byte(u), byte(u>>8))
	}
	return out
}

func TestTheTasksOfWindows(t *testing.T) {
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, bangkok)
	const daily = `<ScheduleByDay><DaysInterval>1</DaysInterval></ScheduleByDay>`
	cal := func(in string) string {
		return `<CalendarTrigger><StartBoundary>2026-11-30T22:00:00</StartBoundary><Enabled>true</Enabled>` + in + `</CalendarTrigger>`
	}
	once := func(at, in string) string {
		return `<TimeTrigger><StartBoundary>` + at + `</StartBoundary><Enabled>true</Enabled>` + in + `</TimeTrigger>`
	}
	for _, c := range []struct{ what, triggers, want string }{
		{"every day", cal(daily), "Mon7 22:00, Tue8 22:00, Wed9 22:00"},
		{"every other day", cal(`<ScheduleByDay><DaysInterval>2</DaysInterval></ScheduleByDay>`), "Tue8 22:00"},
		{"each week", cal(`<ScheduleByWeek><WeeksInterval>1</WeeksInterval><DaysOfWeek><Tuesday /><Wednesday /></DaysOfWeek></ScheduleByWeek>`), "Tue8 22:00, Wed9 22:00"},
		{"every other week", cal(`<ScheduleByWeek><WeeksInterval>2</WeeksInterval><DaysOfWeek><Tuesday /></DaysOfWeek></ScheduleByWeek>`), ""},
		{"every third week", strings.Replace(cal(`<ScheduleByWeek><WeeksInterval>3</WeeksInterval><DaysOfWeek><Tuesday /></DaysOfWeek></ScheduleByWeek>`), "2026-11-30", "2026-11-17", 1), "Tue8 22:00"},
		{"by the date", cal(`<ScheduleByMonth><Months><December /></Months><DaysOfMonth><Day>8</Day><Day>Last</Day></DaysOfMonth></ScheduleByMonth>`), "Tue8 22:00"},
		{"in another month", cal(`<ScheduleByMonth><Months><January /></Months><DaysOfMonth><Day>8</Day></DaysOfMonth></ScheduleByMonth>`), ""},
		{"the second Tuesday", cal(`<ScheduleByMonthDayOfWeek><Weeks><Week>2</Week></Weeks><DaysOfWeek><Tuesday /></DaysOfWeek><Months><December /></Months></ScheduleByMonthDayOfWeek>`), "Tue8 22:00"},
		{"the last Tuesday", cal(`<ScheduleByMonthDayOfWeek><Weeks><Week>Last</Week></Weeks><DaysOfWeek><Tuesday /></DaysOfWeek><Months><December /></Months></ScheduleByMonthDayOfWeek>`), ""},
		{"again for some hours", cal(`<Repetition><Interval>PT1H</Interval><Duration>PT4H</Duration></Repetition>` + daily),
			"Mon7 00:00, Mon7 01:00, Mon7 22:00, Mon7 23:00, Tue8 00:00, Tue8 01:00, Tue8 22:00, Tue8 23:00, Wed9 00:00, Wed9 01:00, Wed9 22:00, Wed9 23:00"},
		{"all day long", cal(`<Repetition><Interval>PT10M</Interval><Duration>P1D</Duration></Repetition>` + daily), "often"},
		{"by the clock of the world", strings.Replace(cal(daily), "22:00:00", "22:00:00Z", 1), "Mon7 05:00, Tue8 05:00, Wed9 05:00"},
		{"not any more", cal(`<EndBoundary>2026-12-01T00:00:00</EndBoundary>` + daily), ""},
		{"for a day still", cal(`<EndBoundary>2026-12-08T12:00:00</EndBoundary>` + daily), "Mon7 22:00"},
		{"from tomorrow on", strings.Replace(cal(daily), "2026-11-30", "2026-12-08", 1), "Tue8 22:00, Wed9 22:00"},
		{"switched off", strings.Replace(cal(daily), "<Enabled>true", "<Enabled>false", 1), ""},
		{"once", once("2026-12-08T23:15:00.1234567", ""), "Tue8 23:15"},
		{"once, long ago", once("2026-10-08T23:15:00", ""), ""},
		{"every ten minutes, for ever", once("2026-10-08T23:15:00", `<Repetition><Interval>PT10M</Interval></Repetition>`), "often"},
		{"every twelve hours, for ever", once("2026-10-08T23:15:00", `<Repetition><Interval>PT12H</Interval><StopAtDurationEnd>false</StopAtDurationEnd></Repetition>`),
			"Mon7 11:15, Mon7 23:15, Tue8 11:15, Tue8 23:15, Wed9 11:15, Wed9 23:15"},
		{"every six hours, for a day", once("2026-12-08T01:00:00", `<Repetition><Interval>PT6H</Interval><Duration>P1D</Duration></Repetition>`), "Tue8 01:00, Tue8 07:00, Tue8 13:00, Tue8 19:00"},
		{"at the start alone", `<BootTrigger><Enabled>true</Enabled></BootTrigger><LogonTrigger><Enabled>true</Enabled></LogonTrigger>`, ""},
		{"every seven hours, for ever: another time each day", once("2026-10-08T23:15:00", `<Repetition><Interval>PT7H</Interval></Repetition>`), ""},
		{"two", cal(daily) + once("2026-12-08T03:00:00", ""), "Mon7 22:00, Tue8 03:00, Tue8 22:00, Wed9 22:00"},
	} {
		ts, later, updates := Task("Day end", taskXML(c.triggers, "<StartWhenAvailable>true</StartWhenAvailable>", `D:\erp\dayend.bat`), now, bangkok)
		if got := starts(ts, 3); got != c.want || !later || updates {
			t.Errorf("%s: %s (%v %v), want %s", c.what, got, later, updates, c.want)
		}
		if over := c.what == "not any more" || c.what == "once, long ago"; over && ts != nil {
			t.Errorf("%s: never again, and told all the same: %+v", c.what, ts)
		}
	}
	last, _, _ := Task("x", taskXML(cal(`<ScheduleByMonth><Months><December /></Months><DaysOfMonth><Day>Last</Day></DaysOfMonth></ScheduleByMonth>`), "", "x"), now, bangkok)
	if got := starts(last, 25); got != "Thu31 22:00" {
		t.Errorf("the last day of the month: %s", got)
	}
	for what, f := range map[string][]byte{"a task that is switched off": taskXML(cal(daily), "<Enabled>false</Enabled>", "x"), "no task": []byte("MZ\x00\x01"), "nothing": nil} {
		if ts, _, _ := Task("x", f, now, bangkok); ts != nil {
			t.Errorf("%s: %v", what, ts)
		}
	}
	if ts, later, _ := Task("x", []byte(textOf(taskXML(cal(daily), "", "x"))), now, bangkok); len(ts) != 1 || later {
		t.Errorf("written another way: %v %v", ts, later)
	}
	for name, program := range map[string]string{"BrowserUpdateTaskMachineCore": `C:\x.exe`, "Reporting Task-S-1-5-21": `"%localappdata%\Drive\DriveStandaloneUpdater.exe"`} {
		if _, _, updates := Task(name, taskXML(cal(daily), "", program), now, bangkok); !updates {
			t.Errorf("%s: not seen that it updates a program", name)
		}
	}
}
