package manager

import (
	"os"
	"strings"
	"testing"
	"time"

	"hcimig/internal/trace"
)

// K3 (L4 of the lab re-test of release 142): stored text keeps UTC; every
// view writes it in its viewer's zone, whichever form the code wrote.
func TestLocalTimesEveryForm(t *testing.T) {
	bkk := time.FixedZone("ICT", 7*3600)
	ref := time.Date(2026, 12, 11, 7, 30, 0, 0, bkk)
	at := time.Date(2026, 12, 11, 0, 4, 5, 0, time.UTC)
	cases := map[string]string{
		// clockAt, clockAtMS, "15:04:05 MST"
		"trying again at " + clockAt(at) + " (1 of 5)":         "trying again at 07:04 ICT (UTC+07:00) (1 of 5)",
		"moment at " + clockAtMS(at.Add(700*time.Millisecond)): "moment at 07:04:05.7 ICT (UTC+07:00)",
		"went back at " + at.Format("15:04:05 MST"):            "went back at 07:04:05 ICT (UTC+07:00)",
		// "2006-01-02 15:04 MST", checkTime, with seconds
		"start the new VM at " + at.Format(checkTime):         "start the new VM at 2026-12-11 07:04 ICT (UTC+07:00)",
		"planned for " + at.Format("2006-01-02 15:04 MST"):    "planned for 2026-12-11 07:04 ICT (UTC+07:00)",
		"reported at " + at.Format("2006-01-02 15:04:05 MST"): "reported at 2026-12-11 07:04:05 ICT (UTC+07:00)",
		// decisions, the pause-hold chooser, RFC 3339
		at.Format("2006-01-02 15:04:05Z") + " an admin: give up":       "2026-12-11 07:04:05 ICT (UTC+07:00) an admin: give up",
		"chosen by admin on " + at.Format("2006-01-02 15:04Z"):         "chosen by admin on 2026-12-11 07:04 ICT (UTC+07:00)",
		"the copy of " + at.Format(time.RFC3339) + " read":             "the copy of 2026-12-11 07:04:05 ICT (UTC+07:00) read",
		"at " + at.In(time.FixedZone("", 7*3600)).Format(time.RFC3339): "at 2026-12-11 07:04:05 ICT (UTC+07:00)",
		// "... MST" of a time not in UTC: Go writes the offset
		"planned for " + at.In(time.FixedZone("", 5*3600+1800)).Format("2006-01-02 15:04 MST"): "planned for 2026-12-11 07:04 ICT (UTC+07:00)",
		"planned for " + at.In(time.FixedZone("", -3*3600)).Format("2006-01-02 15:04 MST"):     "planned for 2026-12-11 07:04 ICT (UTC+07:00)",
		// already an offset from UTC
		"retrying since 07:04 UTC+07:00": "retrying since 07:04 ICT (UTC+07:00)",
		// left as they are: quoted words of a guest or a platform, a time
		// with milliseconds, a zone by its name, no zone, a range
		`the platform said "task failed at 2026-12-11T00:04:05Z" and stopped`: `the platform said "task failed at 2026-12-11T00:04:05Z" and stopped`,
		"the guest said “clock 00:04 UTC” then":                               "the guest said “clock 00:04 UTC” then",
		"event 2026-12-11T00:04:05.123Z":                                      "event 2026-12-11T00:04:05.123Z",
		"since 07:04 Asia/Bangkok (UTC+07:00)":                                "since 07:04 Asia/Bangkok (UTC+07:00)",
		"from 21:19:31 to 21:20:28":                                           "from 21:19:31 to 21:20:28",
		"window 12:00-13:00 daily":                                            "window 12:00-13:00 daily",
	}
	for in, want := range cases {
		if got := LocalTimes(in, bkk, ref); got != want {
			t.Errorf("%q:\n got %q\nwant %q", in, got, want)
		}
	}
	// Outside a quote it is rewritten, inside it is not, in one line.
	in := `paused from 00:03 UTC; the guest said "it is 00:03 UTC"`
	if got := LocalTimes(in, bkk, ref); got != `paused from 07:03 ICT (UTC+07:00); the guest said "it is 00:03 UTC"` {
		t.Errorf("mixed: %q", got)
	}
}

// The trail as ctl trail shows it: the message in the viewer's zone, the
// error as it was written.
func TestTrailLineLocalTimes(t *testing.T) {
	bkk := time.FixedZone("ICT", 7*3600)
	e := &trace.Event{T: time.Date(2026, 12, 11, 0, 0, 30, 0, time.UTC), Role: "manager", Step: "pass.retry", Level: "warn",
		Msg: "connection lost — trying again at 00:01 UTC (1 of 5)", Err: "read tcp: i/o timeout at 00:00 UTC"}
	l := TrailLineIn(e, bkk)
	if !strings.Contains(l, "trying again at 07:01 ICT (UTC+07:00)") || !strings.Contains(l, "ERROR: read tcp: i/o timeout at 00:00 UTC") {
		t.Fatalf("trail line: %s", l)
	}
	// A time in a field (as Go writes one, or RFC 3339) is in the line's zone
	// too; other values stay (the lab, release 143: last_seen "+0000 UTC").
	e.F = trace.F{"last_seen": "2026-12-11 03:21:02.09 +0000 UTC", "at": "2026-12-11T03:21:02Z", "name": "2026-12-11 is a date in a name", "n": 3}
	l = TrailLineIn(e, bkk)
	for _, want := range []string{`last_seen="2026-12-11 10:21:02.09 +07:00"`, `at="2026-12-11 10:21:02 +07:00"`, `name="2026-12-11 is a date in a name"`, `n=3`} {
		if !strings.Contains(l, want) {
			t.Fatalf("trail line fields: want %s in: %s", want, l)
		}
	}
	if strings.Contains(l, "+0000 UTC") {
		t.Fatalf("a field still in Go's UTC form: %s", l)
	}
}

// The phrases the Thai group report knows are the ones the group's record is
// written with today; what earlier releases wrote follows them.
func TestGroupPhrasesAreTheGroupsWords(t *testing.T) {
	var b []byte
	for _, f := range []string{"appgroupcut.go", "groupback.go"} {
		x, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, x...)
	}
	n := 0
	for _, p := range groupPhrases {
		if strings.Contains(p, "NOT started") {
			break // from here on also what earlier releases wrote
		}
		if n++; !strings.Contains(string(b), strings.TrimPrefix(p, "^")) {
			t.Errorf("no sentence of a group says %q any more", p)
		}
	}
	if n < 18 {
		t.Errorf("only %d phrases looked at", n)
	}
}

// The Thai group report says why a member was left out and why the group
// was held in Thai; what a copy wrote itself stays.
func TestThaiGroupHoldWords(t *testing.T) {
	w := reportWords["th"]
	for _, s := range []string{
		"left out by an admin: its copy before the cutover could not reach the new VM",
		"left out by account noi: its copy before the cutover failed",
		"left out by an admin: it was not ready (copy-stuck)",
		"the machine was removed from hcimig",
		"its copy before the cutover cannot reach the new VM, retrying since 07:07 UTC, attempt 3 of 20 (dial tcp 10.0.5.128:7443: i/o timeout); no progress for 3m0s (the group's hold time is 3m0s)",
		"its copy before the cutover failed: connection lost (failing for 2m0s; hcimig tries again at 07:12 UTC by itself)",
		"2 machine(s) are not ready 30m0s after the first one was: a, b",
		"started 10m0s ago and not counted as up: its first start. The tiers after it were not started",
		"its new VM was NOT started: its source is not confirmed off (see the machine's page). It starts by itself when the source's word comes; the tiers after it wait",
		"its new VM could not be started: the platform said no",
		"its cutover did not go on: see the machine's record",
		// As this release writes them.
		"not ready 30 min after the first machine was: a, b",
		"its new VM was started 10 min ago and is not ready yet: its first start. The machines after it were not started",
		"its new VM was started 10 min ago and is not up yet: its first start. The machines after it were not started", // until 2026-12-27
		"its new VM was not started: its source is not confirmed off (see the machine's page). It starts by itself when the source is off. The machines after it wait",
		"its new VM runs without its network: its source is not confirmed off (see the machine's page). It is connected by itself when the source is off. The machines after it wait",
		"its new VM was not started: its source has not confirmed that the services stopped on it stay stopped (see the machine's page). It starts by itself when the source has. The machines after it wait",
		"its source worked on for too long after the final copy, so its new VM does not go on by itself: decide on the machine's page. The machines after it wait",
		"its new VM was not started: its source was started after the final copy, not by hcimig (seen at 07:12 UTC; see the machine's page). The machines after it wait",
		"somebody went back from its cutover: its new VM is off and its source works again. The machines after it were not started",
		"its new VM was not started: the services stopped for its final copy run again on its source (MSSQLSERVER), and what they write is not on the new VM. Go on without it, and cut it over again when the group is through; or start it from that copy anyway, on the machine's page",
		"its new VM was not started: the services stopped for its final copy run again on its source (NTDS), and what they write is not on the new VM. Go on without it, and cut it over again when the group is through. It is a domain controller: its new VM cannot be started from that copy",
		"its cutover did not go on: the machine's log says why",
		"its new VM could not be powered off: the platform is busy. No source is brought back before it is off. hcimig tries again every minute; or shut it down on its platform, then choose Try again",
		"left out by an admin: its new VM could not be powered off",
		"it stays on its new VM: gone",
	} {
		got := groupWords(s, w)
		for _, en := range []string{"left out by", "an admin", "its copy before", "cannot reach", "could not reach", "retrying since", "attempt 3 of 20", "no progress for", "hold time", "failing for", "tries again", "machine(s) are not ready", "not counted as up", "tiers after it", "NOT started", "could not be started", "did not go on", "removed from hcimig", "was not ready",
			"not ready", "its new VM", "its source", "No source", "platform, then", "machine's page", "machines after it", "by itself", "went back", "when the", "that copy"} {
			if strings.Contains(got, en) {
				t.Errorf("%q still says %q:\n%s", s, en, got)
			}
		}
		if groupWords(s, reportWords["en"]) != s {
			t.Errorf("English changed: %q", groupWords(s, reportWords["en"]))
		}
	}
	if got := groupWords("its copy before the cutover cannot reach the new VM, retrying since 07:07 UTC, attempt 3 of 20 (dial tcp 10.0.5.128:7443: i/o timeout)", w); !strings.Contains(got, "ครั้งที่ 3 จาก 20") || !strings.Contains(got, "dial tcp 10.0.5.128:7443: i/o timeout") {
		t.Errorf("attempt or the copy's own error: %q", got)
	}
	d := decisionText("2026-12-10 21:08:00Z an admin: try again: b (its copy still tries by itself: waited for another 3m0s)", w, time.UTC)
	if strings.Contains(d, "its copy still tries") || strings.Contains(d, "an admin") {
		t.Errorf("decision: %q", d)
	}
}
