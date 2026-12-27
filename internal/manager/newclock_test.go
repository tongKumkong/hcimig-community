package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// sysClockRig: a machine that is cut over, read through its platform, with the program that
// says what its new system's clock shows.
func sysClockRig(t *testing.T, id string) (*checkRig, *Job) {
	t.Helper()
	r := newCheckRig(t)
	r.m.mu.Lock()
	t.Cleanup(r.m.mu.Unlock)
	r.source("src-"+id, "192.0.2.60", true, "Debian GNU/Linux 12")
	return r, r.cut(t, id, lookPlaced, func(j *Job) {
		j.SourceAfter, j.Tools, j.ToolsKey = "shutdown", "waiting", &ToolsKey{Expires: time.Now().Add(time.Hour)}
		r.m.lookBefore(j)
	})
}

// hearClock: a report of the new system comes at now, and its clock is off by so much
// (positive: behind). m.mu held.
func hearClock(m *Manager, j *Job, off time.Duration, now time.Time) time.Duration {
	m.mu.Unlock()
	defer m.mu.Lock()
	again, _ := m.lookSaid(j.ID, &toolsReportIn{clock: now.Add(-off)}, now)
	return again
}

// A new VM starts with the clock of its host. Nobody was told that this was four minutes
// ahead, and that nothing in the new system had set it right.
func TestTheClockOfANewSystemIsLookedAt(t *testing.T) {
	const ahead = -4 * time.Minute
	t.Run("right", func(t *testing.T) {
		r, j := sysClockRig(t, "a")
		if again := hearClock(r.m, j, 20*time.Second, time.Now()); again != 0 || j.lookOpen() {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowClock, rowChecked, "its clock and the manager's agree within a minute")
		if j.Check.State != checkOK || logHas(j, "clock") {
			t.Fatalf("%s %q", j.Check.State, j.Log)
		}
	})
	t.Run("set right by a time service", func(t *testing.T) {
		r, j := sysClockRig(t, "a")
		now := time.Now()
		if again := hearClock(r.m, j, ahead, now); again != openAgain {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowClock, rowUnknown, "its clock is 4 min ahead of the manager's. A time service in the new system may still set it right")
		if j.Check.State != checkOK {
			t.Fatal("the machine waits for its clock: ", j.Check.Why)
		}
		if again := hearClock(r.m, j, 0, now.Add(time.Minute)); again != 0 {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowClock, rowChecked, "its clock was 4 min ahead of the right time at first, and has been set right since")
	})
	t.Run("stays wrong", func(t *testing.T) {
		r, j := sysClockRig(t, "a")
		now := time.Now()
		for i := 0; i < 10; i++ {
			hearClock(r.m, j, ahead, now.Add(time.Duration(i)*time.Minute))
		}
		rowIs(t, j, rowClock, rowUnknown, "hcimig looks again")
		if again := hearClock(r.m, j, ahead, now.Add(10*time.Minute)); again != openAgainLate {
			t.Fatalf("again after %s", again)
		}
		rowIs(t, j, rowClock, rowLook, "its clock is 4 min ahead of the manager's, and no time service has set it right. Look at the time on the new VM. If it is wrong, set it, and a time server for it. If it is right, the manager's clock is wrong: set a time server where the manager runs, then restart it")
		if j.Check.State != checkLook || !j.Check.wayOnly() || j.Check.Told != toldWay {
			t.Fatalf("%s, holds others: %v, told %q", j.Check.State, !j.Check.wayOnly(), j.Check.Told)
		}
		n := len(j.Log)
		hearClock(r.m, j, ahead-time.Minute, now.Add(20*time.Minute)) // it drifts: said once
		if len(j.Log) != n {
			t.Fatalf("%q", j.Log[n:])
		}
		if again := hearClock(r.m, j, 0, now.Add(time.Hour)); again != 0 || j.Check.State != checkOK {
			t.Fatalf("somebody set it: again after %s, %s", again, j.Check.State)
		}
		if again := hearClock(r.m, j, ahead, now.Add(25*time.Hour)); again != 0 {
			t.Fatalf("a day later: again after %s", again)
		}
	})
	t.Run("silent after the first word", func(t *testing.T) {
		r, j := sysClockRig(t, "a")
		now := time.Now()
		hearClock(r.m, j, 7*time.Hour, now)
		r.m.clockTick(j, now.Add(clockSettles))
		if !j.clockOpen() {
			t.Fatal("judged before the next word was due")
		}
		r.m.clockTick(j, now.Add(clockSettles+3*openAgain))
		rowIs(t, j, rowClock, rowLook, "its clock was 7 h behind the manager's when it reported last. Look at the time on the new VM, and set a time server for it")
	})
}

// The new system shows the time that the old one does: the migration changed nothing.
func TestAClockThatWasWrongBefore(t *testing.T) {
	r, j := sysClockRig(t, "a")
	at, src := time.Now(), r.source("agent", "192.0.2.61", false, "Debian GNU/Linux 12")
	src.ClockAt, src.ClockOffMS = &at, (9 * time.Minute).Milliseconds()
	j.SourceNode = src.ID
	if again := hearClock(r.m, j, 9*time.Minute, at); again != 0 {
		t.Fatalf("again after %s", again)
	}
	rowIs(t, j, rowClock, rowChecked, "its clock is 9 min behind the manager's, as the old machine's was")
}

// Every report of a first start says the time, also where no program stays in the system.
func TestReportsOfAFirstStartSayTheTime(t *testing.T) {
	w := newToolsWorld(t)
	m := w.m
	m.mu.Lock()
	w.j1.State, w.j1.StartDest = "done", true
	m.checkBegin(w.j1, nil, true)
	m.mu.Unlock()
	post := func(off time.Duration, event string) string {
		req, _ := http.NewRequest("POST", w.url+"/api/tools-report", strings.NewReader(report(w.j1.ID, event, 1, "0", "")))
		req.Header.Set("Authorization", "HcimigTools "+w.code1)
		if off >= 0 {
			req.Header.Set(guestTimeHeader, time.Now().Add(-off).UTC().Format(time.RFC3339Nano))
		}
		resp, err := w.httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	post(-1, "start") // the program of an older boot image
	m.mu.Lock()
	if w.j1.NewClock != nil || w.j1.Check.row(rowClock) != nil {
		t.Fatalf("nothing was said of the clock: %+v", w.j1.NewClock)
	}
	m.mu.Unlock()
	post(5*time.Minute, "try")
	m.mu.Lock()
	rowIs(t, w.j1, rowClock, rowUnknown, "its clock is 5 min behind the manager's")
	m.mu.Unlock()
	post(0, "ok")
	m.mu.Lock()
	rowIs(t, w.j1, rowClock, rowChecked, "its clock was 5 min behind the right time at first")
	b, _ := json.Marshal(w.j1)
	m.mu.Unlock()
	if !strings.Contains(string(b), `"new_clock":{"off_ms":`) {
		t.Fatal("it is not kept over a restart of the manager")
	}
}

// clockNode adds a machine that measured its clock: a source's agent, or a new VM on the
// boot image, which says with its poll what its hardware clock shows. m.mu held.
func (r *checkRig) clockNode(id, dest string, off time.Duration) *Node {
	now := time.Now()
	if dest == "" {
		n := r.source(id, "", false, "Debian GNU/Linux 12")
		n.ClockAt, n.ClockOffMS = &now, off.Milliseconds()
		return n
	}
	j := &Job{ID: "j" + id, Name: id, Destination: dest, State: "synced", Receiver: id}
	n := &Node{ID: id, Kind: "receiver", Name: id, Secret: "s" + id, JobID: j.ID, LastSeen: now, startedAt: now}
	r.m.Jobs[j.ID], r.m.Nodes[id] = j, n
	r.m.mu.Unlock()
	defer r.m.mu.Lock()
	r.m.noteHWClock(id, "wrong", 0)
	ctx, stop := context.WithCancel(context.Background())
	stop() // it need not wait for work
	q := httptest.NewRequest("POST", "https://192.0.2.1/api/node/poll", strings.NewReader(fmt.Sprintf(`{"order":"","clock_off_ms":0,"hw_clock_off_ms":%d}`, off.Milliseconds()))).WithContext(ctx)
	q.Header.Set("X-Hcimig-Node", id+":"+n.Secret)
	r.m.hPoll(httptest.NewRecorder(), q)
	return n
}

func (r *checkRig) clockNotes(now time.Time) (en []string) {
	r.m.clocksTick(now)
	r.m.mu.Unlock()
	defer r.m.mu.Lock()
	for _, n := range r.m.notices() {
		if n.TextTH == "" || strings.Contains(n.TextTH, " min") {
			en = append(en, "no Thai: "+n.TextTH)
		}
		en = append(en, n.ID+": "+n.Text)
	}
	return en
}

func sameLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The clock of a destination is told once, for all of its machines, and while they are
// still being copied: the boot image had measured it and set only its own.
func TestTheClockOfADestinationIsTold(t *testing.T) {
	r := newCheckRig(t)
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.Dests["bangkok"] = &Destination{Name: "bangkok", Driver: "hci"}
	r.m.Dests["pool"] = &Destination{Name: "pool", Driver: "scp"}
	r.m.Dests["hand"] = &Destination{Name: "hand", Driver: "manual"}
	now := time.Now()
	r.clockNode("a", "bangkok", -4*time.Minute)
	r.clockNode("b", "bangkok", -4*time.Minute)
	r.clockNode("c", "hand", time.Hour*24)
	windows := r.clockNode("d", "pool", -(7*time.Hour + 3*time.Second)) // its hardware clock shows local time
	hci := `clock-destination: The clock of HCI "bangkok" is 4 min ahead of the manager's. New VMs start with it. Set a time server in HCI.`
	sameLines(t, r.clockNotes(now), hci)
	if n := strings.Count(strings.Join(warnings(r.m, "node.clock"), "\n"), "bangkok"); n != 1 {
		t.Fatalf("%d lines in the log", n)
	}
	off := -(7*time.Hour - 3*time.Minute)
	windows.hwClock = &off
	sameLines(t, r.clockNotes(now.Add(10*time.Second)), hci) // twice a minute
	now = now.Add(time.Minute)
	sameLines(t, r.clockNotes(now), hci,
		`clock-destination: The clock of the clusters of SCP "pool" is at least 3 min off the manager's. New VMs start with it. Have a time server set on those clusters.`)
	// The clock was set. A new VM that runs since before may still show the old time.
	n := r.clockNode("e", "bangkok", time.Second)
	n.startedAt = now.Add(time.Second)
	windows.LastSeen = now.Add(-time.Hour)
	sameLines(t, r.clockNotes(now.Add(time.Minute)))

	n.hwClock, r.m.clocks.at = &off, time.Time{}
	r.m.mu.Unlock()
	r.m.schedulerTick()
	r.m.mu.Lock()
	if len(r.m.clocks.notes) != 1 {
		t.Fatalf("the manager does not look by itself: %+v", r.m.clocks.notes)
	}
}

// A manager that is itself a VM on that platform is wrong by the same amount: it saw no
// difference there, and called the clocks of the sources wrong.
func TestTheManagersOwnClockIsTold(t *testing.T) {
	r := newCheckRig(t)
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	r.m.Dests["bangkok"] = &Destination{Name: "bangkok", Driver: "hci"}
	r.clockNode("vm", "bangkok", 0)
	now := time.Now()
	for i, off := range []time.Duration{4 * time.Minute, 4*time.Minute + 2*time.Second} {
		r.clockNode(string(rune('a'+i)), "", off)
	}
	sameLines(t, r.clockNotes(now)) // two are not enough to say so
	r.clockNode("c", "", 4*time.Minute-2*time.Second)
	r.clockNode("d", "", 0)
	own := "clock-manager: The manager's clock is 4 min ahead of the clocks of the source machines, which agree with each other. Planned cutovers start by the manager's clock. "
	hci := `clock-destination: The clock of HCI "bangkok" is 4 min ahead of those of the source machines. New VMs start with it. Set a time server in HCI.`
	now = now.Add(time.Minute)
	sameLines(t, r.clockNotes(now), own+"Check the time on the manager's computer, and set a time server there.", hci)
	r.m.ownVM = true
	now = now.Add(time.Minute)
	sameLines(t, r.clockNotes(now), own+"Set a time server on the platform that the manager's VM runs on, then restart that VM.", hci)
	r.m.clockSeen(r.clockNode("e", "", 0), 4*time.Minute)
	if l := warnings(r.m, "node.clock"); !strings.Contains(l[len(l)-1], "look at the manager's own clock") {
		t.Fatalf("%q", l)
	}
	// A new system with the right time is not called wrong by a manager that is.
	r.source("src-x", "192.0.2.60", true, "Debian GNU/Linux 12")
	j := r.cut(t, "x", lookPlaced, func(j *Job) { j.ToolsKey = &ToolsKey{}; r.m.lookBefore(j) })
	hearClock(r.m, j, 4*time.Minute, time.Now())
	rowIs(t, j, rowClock, rowChecked, "its clock and those of the source machines agree within a minute")
	hearClock(r.m, j, 0, time.Now())
	rowIs(t, j, rowClock, rowUnknown, "its clock is 4 min ahead of those of the source machines")
}

func warnings(m *Manager, step string) (out []string) {
	for _, e := range m.tr.Recent(200) {
		if e.Step == step {
			out = append(out, e.Msg)
		}
	}
	return out
}

func TestLessZone(t *testing.T) {
	for _, c := range [][2]time.Duration{
		{0, 0}, {4 * time.Minute, 4 * time.Minute}, {-50 * time.Minute, -50 * time.Minute},
		{-7 * time.Hour, 0}, {-(7*time.Hour + 4*time.Minute), -4 * time.Minute}, {-(5*time.Hour + 45*time.Minute), 0},
		{5 * time.Hour, 0}, {30 * time.Hour, 30 * time.Hour}, {-15 * time.Hour, -15 * time.Hour},
	} {
		if got := lessZone(c[0]); got != c[1] {
			t.Errorf("%s: %s, want %s", c[0], got, c[1])
		}
	}
}
