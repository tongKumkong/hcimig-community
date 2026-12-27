package manager

import (
	"strings"
	"testing"
	"time"
)

// How long the users were without the machine is said with the first word
// that the new VM is up, and kept for the report: from the start of the final
// copy where that stopped its services or the machine, from the pause of its
// writes where that was kept, else from when the source went off; nothing
// where it was left running. Until
// 2026-12-24 only the time to the start of the new VM was said (3 min 30 s of
// 7 min 12 s, the lab).
func TestTimeWithoutTheMachineIsCounted(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range []struct {
		id   string
		mod  func(j *Job)
		want time.Duration
	}{
		{"services", func(j *Job) { j.SvcLeftStopped = []string{"MSSQLSERVER"} }, 7 * time.Minute},
		{"off-first", func(j *Job) { j.OffBeforeFinal = "off" }, 7 * time.Minute},
		{"pause-kept", func(j *Job) {
			j.RanOn = &RanOn{Kept: true, From: time.Now().Add(-4 * time.Minute), To: time.Now()} // paused for the end of its final copy
		}, 4 * time.Minute},
		{"off-after", func(j *Job) { j.RanOn = &RanOn{How: "shutdown", To: time.Now().Add(-3 * time.Minute)} }, 3 * time.Minute},
		{"left-running", func(j *Job) { j.RanOn = &RanOn{How: "keep"} }, 0},
		{"was-off", nil, 0},
	} {
		j := r.cut(t, c.id, "", func(j *Job) { j.Passes[0].Start = time.Now().Add(-7 * time.Minute) })
		j.RanOn = nil
		if c.mod != nil {
			c.mod(j)
		}
		m.checkUp(j, "it answers")
		if got := time.Duration(j.Passes[0].Away * float64(time.Second)).Round(time.Second); got != c.want {
			t.Errorf("%s: %s, want %s", c.id, got, c.want)
		}
		if said := logCount(j, "users were without it for "+c.want.String()) == 1; said != (c.want > 0) {
			t.Errorf("%s: said %v: %q", c.id, said, j.Log)
		}
	}
}

// It ends with the sign that the machine works, not with the last look for one: a new VM with
// another address from DHCP is looked for at the source's for minutes (G1, the lab, 2026-12-25).
func TestTimeWithoutTheMachineEndsWithItsSign(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	const addr = "192.0.2.40"
	for _, c := range []struct {
		id    string
		look  string // what the looks at its port end with
		first string // what the check called it before that
		want  time.Duration
	}{
		{"other-address", "none", "", 2 * time.Minute},
		{"port-answers", "accepted", "", 7 * time.Minute},
		{"needed-a-look", "accepted", checkLook, 7 * time.Minute},
	} {
		src := r.source("src-"+c.id, addr, false, "linux")
		j := r.cut(t, c.id, "", func(j *Job) {
			j.OffBeforeFinal = "off"
			j.Passes[0].Start = time.Now().Add(-7 * time.Minute)
			j.AnswerBefore = &AnswerLook{Addr: addr, Port: 1433, How: "accepted", At: time.Now().Add(-time.Hour), Open: []AnswerPort{{Port: 1433}}}
		})
		src.LastSeen = time.Now().Add(-time.Hour)
		j.Check.Waits = "its system is up; its port is looked at"
		m.checkUp(j, "the platform reports its guest tools")
		up := time.Now().Add(-5 * time.Minute)
		j.Check.row(rowUp).At, j.Check.Since = up, up.Add(-40*time.Second)
		if j.Check.State != checkPending || j.Passes[0].Away != 0 {
			t.Fatalf("%s: before its port was looked at: %+v, %v", c.id, j.Check, j.Passes[0].Away)
		}
		if c.first != "" {
			j.Check.State = c.first
		}
		res := AnswerLook{Addr: addr, How: c.look, At: time.Now()}
		if c.look == "accepted" {
			res.Port, res.Open = 1433, []AnswerPort{{Port: 1433}}
		} else {
			j.AnswerBefore = nil // (its lease is what a DHCP machine is known by)
		}
		took := len(m.upTook[j.Destination])
		m.answerSaid(j, res, answerMute)
		if got := time.Duration(j.Passes[0].Away * float64(time.Second)).Round(time.Second); got != c.want || logCount(j, "users were without it for "+c.want.String()) != 1 {
			t.Errorf("%s: %s, want %s\n%s", c.id, got, c.want, strings.Join(j.Log, "\n"))
		}
		if t2 := m.upTook[j.Destination]; len(t2) != took+1 || (t2[took] < time.Minute) != (c.want < 3*time.Minute) {
			t.Errorf("%s: the next forecast goes by %v", c.id, t2)
		}
	}
}

// What the new VM reported after an earlier cutover is not said of this one: the address it
// had then was looked for in vain for six minutes, and "installed" was said of its guest
// tools before anything had reported (G1, the lab, 2026-12-25, after "Go back").
func TestReportsOfAnEarlierNewVMAreNotThisOnes(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	m.mu.Lock()
	defer m.mu.Unlock()
	r.source("src-again", "192.0.2.40", false, "linux")
	j := r.cut(t, "again", "[finalize] RESULT dhcp-addrs=192.0.2.40=card", func(j *Job) {
		j.VM.MACs = []string{"fe:fc:fe:00:00:01"}
		j.VMAddrs = parseGuestAddrs("fe:fc:fe:00:00:01=192.0.2.40/24", time.Now().Add(-time.Hour))
		j.ToolsReport = &ToolsReport{Event: "ok", Reports: 3}
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.40", Port: 22, How: "accepted", At: time.Now(), Open: []AnswerPort{{Port: 22}}}
		j.Calls = &UsersBack{Of: 3}
		asItWas := j.asItWas()
		j.Calls = nil
		m.cutoverBegins(j)
		if len(j.VMAddrs) != 0 || j.ToolsReport != nil {
			t.Fatalf("kept: %+v, %+v", j.VMAddrs, j.ToolsReport)
		}
		if asItWas(); len(j.VMAddrs) != 1 || j.ToolsReport == nil || j.Calls == nil {
			t.Fatal("a cutover that is refused loses what the new VM had reported")
		}
		m.cutoverBegins(j)
	})
	rowIs(t, j, rowAnswers, rowUnknown, "gets another one")
	if m.checkUp(j, "the platform reports its guest tools"); j.Check.State != checkOK {
		t.Fatalf("its system is up, and the check waits: %+v", j.Check)
	}
}

// The forecast of a machine whose copies bring over a day of writes in 40
// minutes is not 40 minutes: rounds come before its final copy. And it says
// how long new VMs of this destination take to be up after their start.
func TestForecastCountsTheRoundsAndTheStart(t *testing.T) {
	m, j, _ := roundsRig(t, 0)
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	j.Passes = []Pass{
		{OK: true, Start: now.Add(-50 * time.Hour), Seconds: 22000, Compared: 2 << 40, Changed: 2 << 40, CompareAll: true},
		{OK: true, Start: now.Add(-26 * time.Hour), Seconds: 2400, Compared: 2 << 40, NotRead: 1 << 40, Written: 80 << 30, Changed: 80 << 30},
		{OK: true, Start: now.Add(-2 * time.Hour), Seconds: 2400, Compared: 2 << 40, NotRead: 1 << 40, Written: 80 << 30, Changed: 80 << 30},
	}
	f := m.forecastFor(j)
	if f.Reads != "written" || f.OverTarget || f.Seconds < 60 || f.Seconds > 200 || f.UpSeconds != 0 {
		t.Fatalf("with rounds: %+v", f)
	}
	for _, s := range []time.Duration{50, 70, 300} {
		m.upTookAdd(j.Destination, s*time.Second)
	}
	j.FoundOff = &FoundOff{}
	if f = m.forecastFor(j); f.UpSeconds != 0 {
		t.Errorf("a new VM that stays off: %+v", f)
	}
	j.FoundOff = nil
	if f = m.forecastFor(j); f.UpSeconds != 70 {
		t.Fatalf("the start of the new VM: %+v", f)
	}
	j.Params = map[string]string{"catch_up": "off", "change_record": RecordTrusted}
	if f = m.forecastFor(j); f.Reads != "written" || !f.OverTarget || f.Seconds < 2400 {
		t.Fatalf("no rounds: %+v", f)
	}
	j.Params = map[string]string{"change_record": RecordTrusted}
	j.Passes[2].Seconds = 80000 // writes about as fast as it is copied
	if f = m.forecastFor(j); !f.OverTarget || f.Seconds < 80000 {
		t.Fatalf("rounds that do not pay: %+v", f)
	}
}
