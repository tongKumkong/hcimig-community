package manager

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

func pauseRig(t *testing.T, after string) (*Manager, *Job, *Node) {
	m, j, src, _ := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Machine = &inventory.Machine{Platform: "linux", Disks: src.Machine.Disks, NICs: src.Machine.NICs}
	j.Freeze = true
	j.Params = map[string]string{"pause_hold": "on"}
	if err := j.setAfter(after); err != nil {
		t.Fatal(err)
	}
	return m, j, src
}

func loggedIn(j *Job, text string) bool {
	for _, l := range j.Log {
		if strings.Contains(l, text) {
			return true
		}
	}
	return false
}

// Only a Linux machine read by its own agent, with the pause and with
// "shut down" or "disconnect", is ordered to keep its pause.
func TestHoldPauseOnlyWhereItFits(t *testing.T) {
	linux := &Node{Machine: &inventory.Machine{Platform: "linux"}}
	job := func(after string, freeze bool, hold string) *Job {
		j := &Job{Freeze: freeze, SourceAfter: after}
		if hold != "" {
			j.Params = map[string]string{"pause_hold": hold}
		}
		return j
	}
	for _, c := range []struct {
		name string
		j    *Job
		src  *Node
		want bool
	}{
		{"shut down, paused, chosen", job("shutdown", true, "on"), linux, true},
		{"disconnect, paused, chosen", job("disconnect", true, "on"), linux, true},
		{"not chosen", job("shutdown", true, ""), linux, false},
		{"chosen off", job("shutdown", true, "off"), linux, false},
		{"no pause", job("shutdown", false, "on"), linux, false},
		{"the source stays in use", job("keep", true, "on"), linux, false},
		{"a machine on the hcimig image", job("shutdown", true, "on"), &Node{Machine: &inventory.Machine{Platform: "linux", BootImage: true}}, false},
		{"a Windows agent", job("shutdown", true, "on"), &Node{Machine: &inventory.Machine{Platform: "windows"}}, false},
		{"a VMware VM", job("shutdown", true, "on"), &Node{Machine: &inventory.Machine{Platform: "vmware"}}, false},
		{"no machine known", job("shutdown", true, "on"), &Node{}, false},
	} {
		if got := holdPause(c.j, c.src); got != c.want {
			t.Errorf("%s: hold %v, want %v", c.name, got, c.want)
		}
	}
}

// The final copy's order carries the choice; a copy that is not the final
// one never does. The source's word is kept; the order that ends the
// cutover says what the source does with its pause, and takes the word
// once.
func TestHeldPauseThroughTheCutover(t *testing.T) {
	for _, after := range []string{"shutdown", "disconnect"} {
		m, j, src := pauseRig(t, after)
		m.mu.Lock()
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		if lastCmdLocked(src).HoldPause {
			t.Fatal("a copy that is not the final one is ordered to keep a pause")
		}
		m.passDone(j, nil, "")
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		c := lastCmdLocked(src)
		if !c.Final || !c.Freeze || !c.HoldPause || !j.pauseAsked {
			t.Fatalf("%s: final order: final %v, freeze %v, hold %v, asked %v", after, c.Final, c.Freeze, c.HoldPause, j.pauseAsked)
		}
		m.sourcePaused(j)
		if !j.SrcPaused || !loggedIn(j, "stay paused") {
			t.Fatalf("%s: the source's word was not kept: %v", after, j.SrcPaused)
		}
		// While the cutover goes on nothing releases it.
		m.srcPauseTick()
		if !j.SrcPaused || lastCmdLocked(src).Cmd == "release-source" {
			t.Fatalf("%s: released during the cutover", after)
		}
		told := m.sourceOff(j, src)
		c = lastCmdLocked(src)
		if !told || j.SrcPaused || j.pauseAsked || c.Cmd == "release-source" || !loggedIn(j, "while its writes are still paused") {
			t.Fatalf("%s: at the end: told %v, still marked %v, last command %q", after, told, j.SrcPaused, c.Cmd)
		}
		if c.Cmd != "uninstall" && c.Cmd != after+"-source" {
			t.Fatalf("%s: last command %q", after, c.Cmd)
		}
		if !c.Paused || !j.srcOffHeld {
			t.Fatalf("%s: the order does not say that the manager takes the source to be paused (order %v, job %v)", after, c.Paused, j.srcOffHeld)
		}
		if loggedIn(j, "was not kept") {
			t.Fatalf("%s: a pause that was kept is called not kept", after)
		}
		m.mu.Unlock()
	}
}

// Asked for and not there (an agent older than the option, or one that
// could not keep it): said, once, as a warning.
func TestHeldPauseAskedButNotKept(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.sourceOff(j, src)
	if !loggedIn(j, "was not kept") || loggedIn(j, "while its writes are still paused") {
		t.Fatalf("not said: %v", j.Log)
	}
}

// A cutover that is over without having taken the source off the network:
// the source is told to let its writes go on, once.
func TestHeldPauseReleasedWhenTheCutoverDoesNotHappen(t *testing.T) {
	for _, state := range []string{"failed", "synced", "done"} {
		m, j, src := pauseRig(t, "shutdown")
		m.mu.Lock()
		if err := m.startPass(j, true); err != nil {
			t.Fatal(err)
		}
		m.sourcePaused(j)
		j.State = state
		n := len(src.queue)
		m.srcPauseTick()
		if j.SrcPaused || len(src.queue) != n+1 || lastCmdLocked(src).Cmd != "release-source" || !loggedIn(j, "let them go on") {
			t.Fatalf("%s: marked %v, %d new command(s), last %q", state, j.SrcPaused, len(src.queue)-n, lastCmdLocked(src).Cmd)
		}
		m.srcPauseTick()
		if len(src.queue) != n+1 {
			t.Fatalf("%s: told twice", state)
		}
		m.mu.Unlock()
	}
}

// The agent's word comes with the end of its final copy, and only with a
// copy that ended well.
func TestHeldPauseWordComesWithTheReport(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Paused: true, Error: "the guest could not be adapted"})
	m.mu.Lock()
	if j.SrcPaused {
		t.Fatal("a failed copy's report marked the source as paused")
	}
	m.mu.Unlock()
	m, j, src = pauseRig(t, "shutdown")
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.mu.Unlock()
	m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: j.PassNo, Done: true, Paused: true})
	m.mu.Lock()
	defer m.mu.Unlock()
	if !loggedIn(j, "stay paused") {
		t.Fatalf("the word was not taken: %v", j.Log)
	}
	// Whatever became of this cutover without a destination to switch:
	// the source is not left paused.
	m.srcPauseTick()
	off := false
	for _, c := range src.queue {
		off = off || c.Cmd == "release-source" || c.Cmd == "uninstall" || c.Cmd == "shutdown-source"
	}
	if j.SrcPaused || !off {
		t.Fatalf("left paused: state %s, marked %v", j.State, j.SrcPaused)
	}
}

// hcimig removes itself where it cannot report: recorded as that, with the
// command for doing it by hand, and the cutover has the source's word.
func TestRemovalAfterTheMachineIsOffTheNetwork(t *testing.T) {
	m, j, src := pauseRig(t, "disconnect")
	m.mu.Lock()
	defer m.mu.Unlock()
	src.AgentFiles = &inventory.AgentFiles{Program: "/usr/local/sbin/hcimig"}
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.sourcePaused(j)
	m.sourceOff(j, src)
	if c := lastCmdLocked(src); c.Cmd != "uninstall" || !c.Disconnect {
		t.Fatalf("last command %q (disconnect %v)", c.Cmd, c.Disconnect)
	}
	m.uninstalled(src, &UninstallResult{State: "after-off", Then: "disconnect", Shutdown: "requested", ShutdownIn: 3})
	if src.Removal == nil || src.Removal.State != "after-off" || !j.srcOffOK || j.srcOffIn != 3*time.Second {
		t.Fatalf("removal %+v, source word %v in %v", src.Removal, j.srcOffOK, j.srcOffIn)
	}
	if !loggedIn(j, "cannot report any more") {
		t.Fatalf("not recorded: %v", j.Log)
	}
	m.checkRemovals()
	if src.Removal.State != "after-off" {
		t.Fatalf("called %q afterwards", src.Removal.State)
	}
}

// The setting: for a Linux agent only.
func TestPauseHoldSetting(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(j.Params, "pause_hold")
	if err := m.setSettings(j, `{"pause_hold": true}`); err != nil || j.Params["pause_hold"] != "on" {
		t.Fatalf("on: %v, %v", err, j.Params)
	}
	// Turned off by a person: kept as "off", so a preselection does not
	// turn it on again (pausehold.go).
	if err := m.setSettings(j, `{"pause_hold": false}`); err != nil || j.Params["pause_hold"] != "off" {
		t.Fatalf("off: %v, %v", err, j.Params)
	}
	src.Machine.Platform = "vmware"
	if err := m.setSettings(j, `{"pause_hold": true}`); err == nil || j.Params["pause_hold"] != "off" {
		t.Fatalf("a VMware VM: %v, %v", err, j.Params)
	}
	if err := checkJobParams(map[string]string{"pause_hold": "yes"}); err == nil {
		t.Fatal("pause_hold=yes accepted")
	}
}

// The source lets its writes go on by itself (its manager was out of
// reach): its own line clears the mark, and the order that follows says
// that the pause was not kept.
func TestHeldPauseEndedByTheSourceItself(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.sourcePaused(j)
	pass := j.PassNo
	m.mu.Unlock()
	line, _ := json.Marshal(trace.Event{Seq: 1, Level: trace.Warn, Step: "source.thaw", Job: j.ID, Pass: pass, Msg: "this machine's writes go on: the manager was not reached for 2m0s"})
	if _, err := m.ingest(src.ID, src.Secret, &trace.Batch{Stream: "hold1", FromSeq: 1, Events: []json.RawMessage{line}}, 300); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.SrcPaused {
		t.Fatal("still marked as paused after the source's own word")
	}
	m.sourceOff(j, src)
	if c := lastCmdLocked(src); c.Paused || !loggedIn(j, "was not kept") || loggedIn(j, "while its writes are still paused") {
		t.Fatalf("order paused %v, log %v", c.Paused, j.Log)
	}
}

// The source let its writes go after it was ordered off and before it took
// the order: the record must not say that they stayed paused.
func TestHeldPauseEndedAfterTheOrder(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	pass := j.PassNo
	at := time.Now().UTC().Add(-3 * time.Minute)
	j.FinalMoment = &at
	m.sourcePaused(j)
	m.sourceOff(j, src)
	if !j.srcOffHeld {
		t.Fatal("not ordered off as paused")
	}
	m.mu.Unlock()
	line, _ := json.Marshal(trace.Event{T: time.Now().UTC().Add(-20 * time.Second), Seq: 1, Level: trace.Warn, Step: "source.thaw", Job: j.ID, Pass: pass, Msg: "this machine's writes go on: the manager was not reached for 2m0s"})
	if _, err := m.ingest(src.ID, src.Secret, &trace.Batch{Stream: "hold2", FromSeq: 1, Events: []json.RawMessage{line}}, 300); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sourceSaid(j, true, 10*time.Second)
	if j.RanOn == nil || j.RanOn.Kept || j.RanOn.Seconds < 20 || loggedIn(j, "did not run on") || !loggedIn(j, "was not kept until it is off") {
		t.Fatalf("ran on %+v, log %v", j.RanOn, j.Log)
	}
}

// A source that went off with its pause: the group and the job do not go on
// saying that its writes are paused.
func TestHeldPauseIsOverWhenTheSourceIsOff(t *testing.T) {
	m, j, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute)
	j.FinalMoment, j.WritesPaused = &at, &at
	m.sourcePaused(j)
	m.sourceOff(j, src)
	if j.WritesPaused == nil {
		t.Fatal("still paused until its word")
	}
	m.sourceSaid(j, true, 3*time.Second)
	if j.WritesPaused != nil || j.RanOn == nil || !j.RanOn.Kept {
		t.Fatalf("paused since %v, ran on %+v", j.WritesPaused, j.RanOn)
	}
}

// An agent that was removed before it could take its new secret: the one on
// the copied disks is ended with the cutover.
func TestCopiedSecretEndsWithTheRemovedAgent(t *testing.T) {
	m, _, src := pauseRig(t, "shutdown")
	m.mu.Lock()
	defer m.mu.Unlock()
	src.Secret, src.NextSecret = "old", "new"
	m.copiedSecretEnds(src)
	if !m.secretOK(src, "old") {
		t.Fatal("the secret of an agent that is still there was ended")
	}
	src.Removal = &Removal{State: "after-off"}
	m.copiedSecretEnds(src)
	if m.secretOK(src, "old") || src.NextSecret != "" {
		t.Fatal("the copied secret is still accepted")
	}
}
