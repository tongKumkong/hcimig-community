package manager

import (
	"strings"
	"testing"
	"time"
)

// silentAfterAll: a machine whose new VM was silent to all six looks: the finding stands, and it is
// asked again for a day. Nothing is held when it returns.
func silentAfterAll(t *testing.T, r *checkRig, how map[string]string, mod func(j *Job)) *Job {
	t.Helper()
	m := r.m
	r.source("src-web", "192.0.2.50", false, "Ubuntu 22.04")
	setDial(t, how)
	m.mu.Lock()
	j := r.cut(t, "web", "", func(j *Job) {
		j.SourceAfter = "shutdown"
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", Port: 22, How: "accepted", At: time.Now().UTC(), Open: []AnswerPort{{Port: 22}, {Port: 80, By: "apache2"}}}
		if mod != nil {
			mod(j)
		}
	})
	j.Check.Since, j.checkNext = time.Now().Add(-answerAt[len(answerAt)-1]-time.Second), time.Time{}
	m.mu.Unlock()
	tickUntil(t, m, "the last look", func() bool {
		if j.Check.answerOpen() {
			j.checkNext = time.Time{} // the next of the six, as if its time had come
		}
		return !j.Check.answerOpen() && !j.checkLooking
	})
	return j
}

// looksLater: the next of the later looks, as if a minute had passed, with all that follows it.
func looksLater(t *testing.T, m *Manager, j *Job) {
	t.Helper()
	m.mu.Lock()
	j.Check.Since, j.checkNext = j.Check.Since.Add(-time.Minute), time.Time{}
	m.mu.Unlock()
	tickUntil(t, m, "a later look", func() bool { return !j.checkLooking && !j.checkAsking && !j.checkNext.IsZero() })
}

// Half an hour after a cutover the new VM is silent. A person switches it off and starts the old
// machine again, on its platform and without a word to hcimig. It answers at its address, as ever:
// that was taken for the new VM's answer, "Migrated, checked" stood at a machine that was off, and
// the wave went on.
func TestALaterAnswerCountsOnlyWhileTheNewVMRuns(t *testing.T) {
	all := map[string]string{"192.0.2.50:22": "accepted", "192.0.2.50:80": "accepted"}
	r := newCheckRig(t)
	m := r.m
	j := silentAfterAll(t, r, nil, nil)
	stays := func(why string) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if a := j.Check.row(rowAnswers); a.State != rowLook || !strings.Contains(a.Text, "does not answer at 192.0.2.50, as the source did") || j.Check.State != checkLook {
			t.Errorf("%s: %s, %s: %s", why, j.Check.State, a.State, a.Text)
		}
	}
	stays("after the last look")
	under(m, func() { r.power = "stopped" })
	setDial(t, all)
	looksLater(t, m, j)
	stays("the new VM is off, and somebody answers")

	// It was found out that the source runs: nobody is asked at all, also when the new VM runs.
	under(m, func() {
		r.power = "running"
		m.oldOnAgain(j, time.Now(), "the source is on again: its platform showed it running at 10:00 UTC")
	})
	setDial(t, all)
	looksLater(t, m, j)
	stays("the source is on again")
	dialMu.Lock()
	n := dialCount
	dialMu.Unlock()
	if n != 0 {
		t.Errorf("asked %d times at the address of a source that is on", n)
	}
	under(m, func() {
		if _, why := m.answerTarget(j); why != "the source is on again, with the IP address 192.0.2.50: an answer would not say which of the two machines gave it" {
			t.Errorf("%q", why)
		}
		m.oldOver(j, "", time.Now()) // it was switched off again
	})
	looksLater(t, m, j)
	under(m, func() {
		if a := j.Check.row(rowAnswers); a.State != rowChecked || j.Check.State != checkOK {
			t.Errorf("the source is off, the new VM runs and answers: %s, %s: %s", j.Check.State, a.State, a.Text)
		}
	})

	// Where nobody can be asked whether it runs, the answer counts, as those of the first looks do.
	r = newCheckRig(t)
	j = silentAfterAll(t, r, nil, func(j *Job) { j.Destination = "hand" })
	setDial(t, all)
	looksLater(t, r.m, j)
	under(r.m, func() {
		if a := j.Check.row(rowAnswers); a.State != rowChecked {
			t.Errorf("a VM that a person runs: %s: %s", a.State, a.Text)
		}
	})
}

// The same for its web sites.
func TestALaterWebAnswerCountsOnlyWhileTheNewVMRuns(t *testing.T) {
	good := map[string]string{"192.0.2.60:80": "accepted"}
	r, j := webRig(t, good, nil, site("a.example.org", 80))
	goesOver(t, r, j, map[string]string{"192.0.2.60:80": "accepted", "192.0.2.60 http://a.example.org/": "500"})
	r.m.checkUp(j, "the platform reports its guest tools from inside the VM")
	asksAt(t, r.m, j, time.Minute)
	asksAt(t, r.m, j, answerAt[len(answerAt)-1]+time.Second)
	rowIs(t, j, rowWebsites, rowLook, "the web site does not answer as before the cutover: a.example.org (error 500)")
	setDial(t, good)
	r.power = "stopped"
	asksAt(t, r.m, j, time.Hour)
	rowIs(t, j, rowWebsites, rowLook, "the web site does not answer as before the cutover: a.example.org (error 500)")
	if next := time.Until(j.webNext); next < openAgain/2 || next > openAgain {
		t.Errorf("asked again in %s", next)
	}
	r.power = "running"
	asksAt(t, r.m, j, time.Hour)
	rowIs(t, j, rowWebsites, rowChecked, "the web site answers as before the cutover: a.example.org")
}

// A firewall between the manager and the servers refuses every connection, also to a machine that is
// not there. That was a finding ("does not answer, as the source did"), each of the later looks
// wrote it anew, and a wave that a person had let go on was held again a minute later, for a day.
func TestAFirewallThatRefusesAllSaysNothing(t *testing.T) {
	how := map[string]string{}
	for _, p := range answerPortsOther {
		how["192.0.2.50:"+itoa(p)] = "refused"
	}
	refused := func(j *Job) {
		j.Wave = "w1"
		j.AnswerBefore = &AnswerLook{Addr: "192.0.2.50", Port: 22, How: "refused", At: time.Now().UTC()}
		j.AnswerBetween = &AnswerLook{Addr: "192.0.2.50", Port: 22, How: "refused", Refused: true, At: time.Now().UTC()}
	}
	r := newCheckRig(t)
	m := r.m
	under(m, func() {
		at := time.Now().Add(time.Hour)
		m.Jobs["rest"] = &Job{ID: "rest", Name: "rest", State: "synced", Wave: "w1", Destination: "d", CutoverPlan: &at}
		m.Waves = map[string]*Wave{"w1": {Name: "w1"}}
	})
	j := silentAfterAll(t, r, how, refused)
	m.mu.Lock()
	rowIs(t, j, rowAnswers, rowUnknown, "connections to 192.0.2.50 were refused before the cutover, and also while the new VM was off: something on the way refuses them, such as a firewall. hcimig cannot tell from here whether the new VM answers (")
	if m.Waves["w1"].Hold != nil || j.lateOpen(time.Now()) {
		t.Errorf("the wave waits: %+v; it is asked again: %v", m.Waves["w1"].Hold, j.lateOpen(time.Now()))
	}
	m.mu.Unlock()

	// The source had accepted: that its new VM is silent is a finding, once.
	r = newCheckRig(t)
	m = r.m
	j = silentAfterAll(t, r, how, func(j *Job) {
		j.AnswerBetween = &AnswerLook{Addr: "192.0.2.50", Port: 22, How: "refused", Refused: true, At: time.Now().UTC()}
	})
	var lines int
	under(m, func() {
		rowIs(t, j, rowAnswers, rowLook, "the new VM does not answer at 192.0.2.50, as the source did before the cutover")
		lines = j.logN
	})
	for i := 0; i < 3; i++ {
		looksLater(t, m, j)
	}
	under(m, func() {
		if j.logN != lines {
			t.Errorf("the later looks wrote %d lines: %q", j.logN-lines, j.Log[len(j.Log)-1])
		}
		// Where the source had only refused, a refusal is news, but not from somebody else.
		j.AnswerBefore.How, j.AnswerBefore.Open = "refused", nil
		res := AnswerLook{Addr: "192.0.2.50", Port: 22, How: "refused"}
		if j.lateNews(res) {
			t.Error("the firewall's refusal is taken for the new VM's")
		}
		if j.AnswerBetween = nil; !j.lateNews(res) {
			t.Error("the new VM refuses, as the source did, and that is no news")
		}
	})
}

// Many new VMs are silent, in a network that is not switched over yet. Each is asked again every minute,
// and takes a slot for some seconds: a machine that was cut over just now, for which the next tier of its
// group waits, must not wait behind them.
func TestLaterLooksLeaveRoomForTheFirstOnes(t *testing.T) {
	r := newCheckRig(t)
	m := r.m
	j := silentAfterAll(t, r, nil, nil)
	for i := 0; i < answerParallel/2; i++ {
		answerSem <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < answerParallel/2; i++ {
			<-answerSem
		}
	})
	under(m, func() {
		j.checkNext = time.Time{}
		m.checkTick()
		if wait := time.Until(j.checkNext); j.checkLooking || wait < 10*time.Second || wait > 15*time.Second {
			t.Errorf("half of the slots are taken, and a later look is made (%v), the next in %s", j.checkLooking, wait)
		}
		r.source("src-new", "192.0.2.51", false, "Ubuntu 22.04")
		n := r.cut(t, "new", "", func(j *Job) { j.SourceAfter = "shutdown" })
		n.Check.Since, n.checkNext = time.Now().Add(-answerAt[0]-time.Second), time.Time{}
		m.checkTick()
		if !n.checkLooking {
			t.Error("a machine that was cut over just now is not looked at")
		}
	})
}
