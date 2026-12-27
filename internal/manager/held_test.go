package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const heldBy = "vmware: " + transfer.HeldText + `: VM "web01" has a snapshot that is not hcimig's ("BACKUP", taken 2026-12-24 01:10 UTC), as a backup makes one while it runs`

// tryNow lets time pass until the pending try is due and starts it. m.mu held.
func tryNow(m *Manager, j *Job, src *Node, clk *fakeClock) {
	clk.add(9 * time.Hour)
	src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
	m.runRetry(j)
}

// A backup at work on the source: the copy waits for it by itself. Before
// 2026-12-24 it ended with an error ("snapshot" is a word of errors that no
// second try helps) and a person had to start it again.
func TestCopyWaitsForAnotherProgramOnTheSource(t *testing.T) {
	m, j, src, clk := retryRig(t)
	vmwareSource(m, src)
	if err := m.Action(j.ID, "sync", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.passDone(j, nil, heldBy)
	if j.State != "failed" || j.RetryWhy != retryWhyHeld || j.RetryNo != 1 || j.RetryMax != len(heldBackoff) || j.RetryFinal || !j.RetryAt.Equal(clk.now().Add(heldBackoff[0])) {
		t.Fatalf("%s why %q no %d of %d final %v at %v", j.State, j.RetryWhy, j.RetryNo, j.RetryMax, j.RetryFinal, j.RetryAt)
	}
	if !strings.HasPrefix(j.Detail, "waits: another program is at work on the source — trying again at ") || !strings.Contains(j.Detail, `"BACKUP"`) || !waitLine(j.Detail) {
		t.Fatalf("the machine's line: %q", j.Detail)
	}
	if row := m.jobRow(j, m.rowContext()); row.Turn != "auto" || row.Group != "moving" || row.Cause != "retrying:source.held" {
		t.Fatalf("shown as needing a person: %+v", row)
	}
	var all time.Duration
	for i, wait := range heldBackoff[1:] {
		tryNow(m, j, src, clk)
		if j.State != "syncing" {
			t.Fatalf("try %d did not start: %s %s", i+1, j.State, j.Detail)
		}
		m.passDone(j, nil, heldBy)
		if j.RetryNo != i+2 || !j.RetryAt.Equal(clk.now().Add(wait)) {
			t.Fatalf("after try %d: no %d at %v", i+1, j.RetryNo, j.RetryAt)
		}
		all += wait
	}
	if all < 10*time.Hour || all > 14*time.Hour {
		t.Fatalf("waits %v in all: a night's backup window is meant", all)
	}
	// The reader does not report when a try is due: the wait goes on with
	// its own words.
	clk.add(9 * time.Hour)
	src.LastSeen = time.Time{}
	n := j.RetryNo
	j.RetryNo = 1
	m.runRetry(j)
	if j.RetryWhy != retryWhyHeld || j.RetryNo != 2 || !strings.HasPrefix(j.Detail, heldWaits) {
		t.Fatalf("a try that could not start: why %q no %d %q", j.RetryWhy, j.RetryNo, j.Detail)
	}
	j.RetryNo = n
	// The last try finds it still there: now a person looks.
	tryNow(m, j, src, clk)
	m.passDone(j, nil, heldBy)
	if j.RetryAt != nil || j.RetryWhy != "" || !strings.Contains(j.Detail, "gave up after 9 automatic tries; try again when it has finished") {
		t.Fatalf("after the last try: %v %q %q", j.RetryAt, j.RetryWhy, j.Detail)
	}
	if row := m.jobRow(j, m.rowContext()); row.Turn != "you" || row.Group != "problem" || row.Cause != "failed:source.held" {
		t.Fatalf("a wait that ended for nothing needs a person: %+v", row)
	}
	// Waits of different kinds do not share their count.
	m.passDone(j, nil, heldBy)
	m.passDone(j, nil, heldBy)
	m.passDone(j, nil, spaceRefusal(false))
	if j.RetryWhy != retryWhySpace || j.RetryNo != 1 {
		t.Fatalf("space after held: %q %d", j.RetryWhy, j.RetryNo)
	}
	m.passDone(j, nil, heldBy)
	if j.RetryWhy != retryWhyHeld || j.RetryNo != 1 {
		t.Fatalf("held after space: %q %d", j.RetryWhy, j.RetryNo)
	}
	// It finished: the next try copies, and says why it could.
	tryNow(m, j, src, clk)
	m.passDone(j, nil, "")
	if j.State != "synced" || j.RetryNo != 0 || j.RetryWhy != "" {
		t.Fatalf("after the try that worked: %s %d %q", j.State, j.RetryNo, j.RetryWhy)
	}
	said := false
	for _, e := range m.tr.Recent(5000) {
		said = said || e.Step == "pass.retry" && strings.HasPrefix(e.Msg, "the source is free again: automatic try ")
	}
	if !said {
		t.Fatal("the record does not say that the wait is over")
	}
}

// What is at work can be Hyper-V itself, which merges the files of a removed
// checkpoint: after a long copy, for hours. "Another program" sends people to
// look for a backup that is not there, so the machine's line and its row name
// the merge. All else is as for any wait of this kind, its count too: a backup
// and the merge after it are not two waits with nine tries each.
func TestAWaitForAMergeIsCalledThat(t *testing.T) {
	const (
		by      = "hyperv: " + transfer.HeldText + `: VM "web01": `
		merging = by + "Hyper-V is merging the files of a removed checkpoint (waited for 5m0s). No checkpoint was taken and nothing was read"
		backup  = by + "it is being backed up"
		says    = "Hyper-V is still merging a checkpoint of this VM"
	)
	m, j, src, clk := retryRig(t)
	platformSource(m, src, "hyperv")
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cut := range []bool{false, true} {
		if err := m.startPass(j, cut); err != nil {
			t.Fatal(err)
		}
		for i, one := range []struct{ err, line, why string }{
			{merging, "waits: " + says, says},
			{backup, heldWaits, ""},
			{merging, "waits: " + says, says},
		} {
			if i > 0 {
				tryNow(m, j, src, clk)
			}
			m.passDone(j, nil, one.err)
			if j.RetryWhy != retryWhyHeld || j.RetryNo != i+1 || j.RetryAt == nil || j.RetryFinal != cut || j.FailedStep != "source.held" {
				t.Fatalf("cutover %v, after try %d: why %q no %d at %v final %v step %q", cut, i, j.RetryWhy, j.RetryNo, j.RetryAt, j.RetryFinal, j.FailedStep)
			}
			if !strings.HasPrefix(j.Detail, one.line+" — trying again at ") || !strings.HasSuffix(j.Detail, one.err) || !waitLine(j.Detail) {
				t.Fatalf("cutover %v, after try %d: %q", cut, i, j.Detail)
			}
			if row := m.jobRow(j, m.rowContext()); row.Turn != "auto" || row.Group != "moving" || row.Cause != "retrying:source.held" || row.Why != one.why {
				t.Fatalf("cutover %v, after try %d: its row: turn %q group %q cause %q why %q", cut, i, row.Turn, row.Group, row.Cause, row.Why)
			}
		}
		if cut {
			break
		}
		// It is over: nothing of the wait stays.
		from := m.tr.Recent(1)[0].Seq
		tryNow(m, j, src, clk)
		m.passDone(j, nil, "")
		for _, e := range m.tr.Recent(5000) {
			if e.Seq > from && e.Step == "pass.retry" && strings.Contains(e.Msg, "program") {
				t.Fatalf("no program had been at work: %s", e.Msg)
			}
		}
		if row := m.jobRow(j, m.rowContext()); j.State != "synced" || j.RetryWhy != "" || waitLine(j.Detail) || row.Why != "" {
			t.Fatalf("after the wait: %s %q %q %q", j.State, j.RetryWhy, j.Detail, row.Why)
		}
	}
}

// A cutover waits too, for an hour, while the source serves: its reader looks
// before it does anything to the source. Once the source went off, nothing
// waits: it is put back.
func TestCutoverWaitsForAnotherProgramOnlyWhileTheSourceServes(t *testing.T) {
	m, j, src, clk := retryRig(t)
	vmwareSource(m, src)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := j.setAfter("shutdown"); err != nil {
		t.Fatal(err)
	}
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, "")
	src.Power = "on"
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	if c := lastCmdLocked(src); !c.Final || !c.ShutdownFirst || j.SrcOffOrder == nil {
		t.Fatalf("the order: %+v", c)
	}
	refused := func(done string) {
		t.Helper()
		m.sourceOffSaid(j, &Report{Job: j.ID, Pass: j.PassNo, Done: true, SourceDone: done})
		m.passDone(j, nil, heldBy)
	}
	refused("nothing")
	if j.RetryWhy != retryWhyHeld || !j.RetryFinal || j.RetryMax != len(heldFinalBackoff) || !j.RetryAt.Equal(clk.now().Add(time.Minute)) || j.SrcOffFirst || j.SrcOffOrder != nil {
		t.Fatalf("the cutover waits: why %q final %v of %d at %v; source off %v, order %+v", j.RetryWhy, j.RetryFinal, j.RetryMax, j.RetryAt, j.SrcOffFirst, j.SrcOffOrder)
	}
	n := len(src.queue)
	m.srcBackOnTick()
	if len(src.queue) != n || j.SrcDown != nil {
		t.Fatalf("a source that never went off is put back: %+v", lastCmdLocked(src))
	}
	var all time.Duration
	for range heldFinalBackoff[1:] {
		all += j.RetryAt.Sub(clk.now())
		tryNow(m, j, src, clk)
		if c := lastCmdLocked(src); j.State != "cutover" || !c.Final || !c.ShutdownFirst {
			t.Fatalf("the cutover is tried again whole: %s %+v", j.State, c)
		}
		refused("nothing")
	}
	if all += j.RetryAt.Sub(clk.now()); all != time.Hour {
		t.Fatalf("a cutover waits %v in all", all)
	}
	// Found in the seconds after the source went off: it goes back on, and
	// a person starts the cutover again.
	tryNow(m, j, src, clk)
	m.sourceOffSaid(j, &Report{Job: j.ID, Pass: j.PassNo, SourceOff: true})
	refused("off")
	if j.RetryAt != nil || j.RetryWhy != "" || !j.SrcOffFirst || j.FailedStep != "source.held" {
		t.Fatalf("the source is off and the cutover waits: %v %q off %v step %q", j.RetryAt, j.RetryWhy, j.SrcOffFirst, j.FailedStep)
	}
	m.srcBackOnTick()
	if c := lastCmdLocked(src); c.Cmd != "start-source" {
		t.Fatalf("the source is not started again: %+v", c)
	}
}

// The copy right before a cutover meets the backup: the cutover that was
// asked for is kept, and follows when the copy got through.
func TestTheCopyBeforeACutoverWaitsWithIt(t *testing.T) {
	m, j, src, clk := retryRig(t)
	vmwareSource(m, src)
	m.mu.Lock()
	defer m.mu.Unlock()
	j.ThenCutover = true
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, heldBy)
	if !j.ThenCutover || j.RetryMax != len(heldFinalBackoff) || j.RetryFinal || j.RetryAt == nil {
		t.Fatalf("then cutover %v, %d tries, final %v, at %v", j.ThenCutover, j.RetryMax, j.RetryFinal, j.RetryAt)
	}
	tryNow(m, j, src, clk)
	m.passDone(j, nil, "")
	if c := lastCmdLocked(src); !c.Final || j.State != "cutover" {
		t.Fatalf("the cutover did not follow: %s %+v", j.State, c)
	}
}

// A cutover waited half an hour for a backup: what the source wrote meanwhile is
// copied first, while it serves. The final copy that was tried again as it was
// brought all of that over with the source off.
func TestACutoverThatWaitedForABackupCopiesFirst(t *testing.T) {
	m, j, src, clk := retryRig(t)
	vmwareSource(m, src)
	m.mu.Lock()
	defer m.mu.Unlock()
	good := func() *transfer.SendResult {
		return &transfer.SendResult{Memo: &transfer.PassMemo{Seal: "x", BlockSize: 1 << 20, Tokens: []string{""}, Sizes: []int64{1 << 30}, Changes: []string{"52 aa/7"}},
			Disks: []transfer.DiskStats{{Size: 1 << 30, Blocks: 1024, Written: 10, NotRead: 1014, SentBytes: 10 << 20}}}
	}
	j.Params = map[string]string{"change_record": RecordTrusted}
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, good(), "")
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, heldBy)
	try := func(d time.Duration) Command {
		clk.add(d)
		src.LastSeen, m.Nodes[j.Receiver].LastSeen = time.Now(), time.Now()
		m.runRetry(j)
		return lastCmdLocked(src)
	}
	if c := try(time.Minute); !c.Final {
		t.Fatalf("a minute later: %+v", c)
	}
	m.passDone(j, nil, heldBy)
	if c := try(30 * time.Minute); c.Final || j.State != "syncing" || !j.ThenCutover || j.AuditNext || c.Last == nil {
		t.Fatalf("half an hour later: %s, then the cutover %v, compare %v, %+v", j.State, j.ThenCutover, j.AuditNext, c)
	}
	// Still at work: the hour goes on, it does not begin anew.
	m.passDone(j, nil, heldBy)
	if j.RetryNo != 3 || j.RetryMax != len(heldFinalBackoff) || !j.ThenCutover {
		t.Fatalf("try %d of %d, then the cutover %v", j.RetryNo, j.RetryMax, j.ThenCutover)
	}
	try(10 * time.Minute)
	m.passDone(j, good(), "")
	if c := lastCmdLocked(src); !c.Final || j.State != "cutover" {
		t.Fatalf("the final copy did not follow: %s %+v", j.State, c)
	}
	// Not where the time of this cutover would be over before that copy is.
	m.passDone(j, nil, heldBy)
	at := clk.now().Add(-cutoverPlanGrace)
	j.CutoverFor = &at
	if c := try(30 * time.Minute); !c.Final {
		t.Fatalf("no time for a copy: %+v", c)
	}
}

// A backup ended hours before a planned cutover, but the copy that met it has
// its next try hours later: it is tried at the planned time and then every five
// minutes, or the cutover, of the machine or of its group, would be dropped an
// hour later.
func TestAPlannedCutoverThatComesAfterABackupIsMade(t *testing.T) {
	for _, group := range []bool{false, true} {
		m, j, src, clk := retryRig(t)
		vmwareSource(m, src)
		func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, end := range []string{"", heldBy} {
				if err := m.startPass(j, false); err != nil {
					t.Fatal(err)
				}
				j.RetryNo, j.RetryWhy = 6, retryWhyHeld
				m.passDone(j, nil, end)
			}
			own := func() bool { return j.RetryNo == 7 && j.RetryAt != nil && j.RetryAt.Equal(clk.now().Add(2*time.Hour)) }
			if !own() {
				t.Fatalf("not the case that is meant: try %d at %v", j.RetryNo, j.RetryAt)
			}
			at := time.Now().Add(-time.Second)
			due := m.cutoverPlanTick
			if group {
				g := &AppGroup{Name: "erp", Plan: &at}
				j.AppGroup, m.AppGroups = g.Name, map[string]*AppGroup{g.Name: g}
				due = func() { m.groupPlanDue(g, time.Now()) }
			} else {
				j.CutoverPlan = &at
			}
			tick := func(d time.Duration) string {
				clk.add(d)
				due()
				m.runRetry(j)
				return j.State
			}
			if s := tick(0); s != "syncing" {
				t.Fatalf("group %v: its time has come, and the copy waits on: %s %s", group, s, j.Detail)
			}
			for i := 0; i < 12; i++ {
				if m.passDone(j, nil, heldBy); !own() {
					t.Fatalf("group %v: the copy's own wait changed: try %d at %v", group, j.RetryNo, j.RetryAt)
				}
				if s := tick(time.Minute); s != "failed" || !strings.Contains(j.Detail, "trying again at "+clockAt(*j.RetryAt)) {
					t.Fatalf("group %v: a minute after that try: %s, %v, %q", group, s, j.RetryAt, j.Detail)
				}
				if s := tick(4 * time.Minute); s != "syncing" {
					t.Fatalf("group %v: five minutes after that try: %s, %v, %q", group, s, j.RetryAt, j.Detail)
				}
			}
			if m.passDone(j, nil, ""); group {
				return
			}
			if m.cutoverPlanTick(); j.State != "cutover" && !j.ThenCutover || j.CutoverPlan != nil {
				t.Fatalf("the planned cutover did not start: %s %q", j.State, j.PlanWait)
			}
		}()
	}
}

// The snapshot or shadow copy a copy reads from goes away under it: the copy
// is tried again by itself, with the source opened anew. Until 2026-12-24 it
// waited for a person ("snapshot" is a word of errors that no second try
// helps), although the manual said that it is tried again.
func TestCopyGoesOnAfterItsSnapshotWentAway(t *testing.T) {
	gone := "disk 0 (PhysicalDrive1): " + (&transfer.SourceGoneError{Offset: 7 << 20, PartAnswer: transfer.PartAnswer{What: "the shadow copy of D:", Why: "Windows drops a volume's shadow copies by itself when their storage area is full", Gone: true, Err: errors.New("The system cannot find the file specified.")}}).Error()
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	m.passDone(j, nil, gone)
	if j.State != "failed" || j.RetryWhy != retryWhyGone || j.RetryNo != 1 || !j.RetryAt.Equal(clk.now().Add(time.Minute)) || !waitLine(j.Detail) || !strings.Contains(j.Detail, "the shadow copy of D:") {
		t.Fatalf("%s why %q no %d at %v: %s", j.State, j.RetryWhy, j.RetryNo, j.RetryAt, j.Detail)
	}
	if row := m.jobRow(j, m.rowContext()); row.Turn != "auto" || row.Cause != "retrying:source.gone" {
		t.Fatalf("shown as needing a person: %+v", row)
	}
	tryNow(m, j, src, clk)
	if j.State != "syncing" {
		t.Fatalf("not tried again: %s %s", j.State, j.Detail)
	}
	m.passDone(j, nil, "")
	if j.State != "synced" || j.RetryWhy != "" {
		t.Fatalf("after the try that worked: %s %q", j.State, j.RetryWhy)
	}
	// In a cutover whose source is off already nobody is served meanwhile:
	// two quick tries, then the source is put back.
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	j.SrcOffFirst = true
	for i, wait := range goneWait.off {
		m.passDone(j, nil, gone)
		if j.RetryWhy != retryWhyGone || !j.RetryFinal || j.RetryNo != i+1 || !j.RetryAt.Equal(clk.now().Add(wait)) {
			t.Fatalf("try %d of the cutover: why %q final %v no %d at %v", i+1, j.RetryWhy, j.RetryFinal, j.RetryNo, j.RetryAt)
		}
		tryNow(m, j, src, clk)
	}
	m.passDone(j, nil, gone)
	if j.RetryAt != nil || j.State != "failed" || !strings.Contains(j.Detail, "a storage area that is full") {
		t.Fatalf("after the last try: %v %s %s", j.RetryAt, j.State, j.Detail)
	}
}

// The SCP that a source is read through is overloaded: that is nothing about the
// machine, so its copies are tried until SCP answers, also past a try that could
// not start. A lost connection after that counts from its first try again, and a
// cutover keeps its five.
func TestSilentSCPNeverGivesAMachineUp(t *testing.T) {
	const silent = "taking the snapshot hcimig-m0a1b2c3d-20261225-010000: SCP did not answer POST /janus/20210725/servers/4f1c/snapshots: HTTP 500 Service is unavailable, possibly because system is busy. Please reload the page and try again. (code -1)"
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	waits := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 15 * time.Minute, 30 * time.Minute}
	for i := 0; i < 200; i++ {
		wait := time.Hour
		if i < len(waits) {
			wait = waits[i]
		}
		m.passDone(j, nil, silent)
		if j.State != "failed" || j.RetryWhy != retryWhySilent || j.RetryNo != i+1 || j.RetryMax != 0 || j.RetryAt == nil || !j.RetryAt.Equal(clk.now().Add(wait)) {
			t.Fatalf("try %d: %s why %q no %d of %d at %v: %s", i+1, j.State, j.RetryWhy, j.RetryNo, j.RetryMax, j.RetryAt, j.Detail)
		}
		if !waitLine(j.Detail) || !strings.Contains(j.Detail, "it is not given up") || !strings.Contains(j.Detail, "Service is unavailable") {
			t.Fatalf("the line: %s", j.Detail)
		}
		if row := m.jobRow(j, m.rowContext()); row.Turn != "auto" || row.Cause != "retrying:source.silent" {
			t.Fatalf("shown as needing a person: %+v", row)
		}
		if i == 9 { // its reader is away when that try is due
			src.LastSeen, clk.t = time.Time{}, j.RetryAt.Add(time.Second)
			if m.runRetry(j); j.RetryWhy != retryWhySilent || j.RetryNo != 11 || j.RetryAt == nil {
				t.Fatalf("a try that could not start: why %q no %d at %v: %s", j.RetryWhy, j.RetryNo, j.RetryAt, j.Detail)
			}
			i++
		}
		if tryNow(m, j, src, clk); j.State != "syncing" {
			t.Fatalf("try %d did not start: %s %s", i+1, j.State, j.Detail)
		}
	}
	m.passDone(j, nil, "disk 0 (ide0): connection reset by peer")
	if j.RetryWhy != "" || j.RetryNo != 1 || j.RetryMax != 5 || !strings.HasPrefix(j.Detail, "connection lost") {
		t.Fatalf("a lost connection after that: why %q no %d of %d: %s", j.RetryWhy, j.RetryNo, j.RetryMax, j.Detail)
	}
	tryNow(m, j, src, clk)
	if m.passDone(j, nil, ""); j.State != "synced" {
		t.Fatalf("%s %s", j.State, j.Detail)
	}
	if err := m.startPass(j, true); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if m.passDone(j, nil, silent); j.RetryWhy != retryWhySilent || !j.RetryFinal || j.RetryNo != i || j.RetryMax != 5 {
			t.Fatalf("try %d of the cutover: why %q final %v no %d of %d: %s", i, j.RetryWhy, j.RetryFinal, j.RetryNo, j.RetryMax, j.Detail)
		}
		tryNow(m, j, src, clk)
	}
	if m.passDone(j, nil, silent); j.RetryAt != nil || j.State != "failed" || !strings.Contains(j.Detail, "cut over again when its console answers") {
		t.Fatalf("after the last try of the cutover: %v %s %s", j.RetryAt, j.State, j.Detail)
	}
	// A refusal is not silence.
	if w := waitAsked("taking the snapshot x: SCP refused POST /janus/20210725/servers/4f1c/snapshots: The snapshot quota of the VM is insufficient. (HTTP 500, code -1)"); w != nil {
		t.Errorf("a refusal is waited for: %q", w.why)
	}
}

// While its source is opened, the machine's line says what that waits for, instead
// of "no progress". Reports overtake each other: one of the opening that comes
// after the copy has begun says nothing.
func TestLineOfACopyWhoseSourceIsBeingOpened(t *testing.T) {
	m, j, src, clk := retryRig(t)
	m.mu.Lock()
	if err := m.startPass(j, false); err != nil {
		t.Fatal(err)
	}
	pass := j.PassNo
	m.mu.Unlock()
	say := func(p transfer.Progress) {
		t.Helper()
		if err := m.report(src.ID, src.Secret, &Report{Job: j.ID, Pass: pass, Progress: &p}); err != nil {
			t.Fatal(err)
		}
	}
	const what = "waiting for SCP to take the snapshot (1m30s so far)"
	say(transfer.Progress{Phase: "opening", Opening: what})
	m.mu.Lock()
	clk.t = clk.t.Add(90 * time.Second)
	m.passHeard(j, clk.now())
	if j.Progress == nil || j.Progress.Opening != what || j.Heard != nil {
		t.Errorf("while it is opened: %+v, heard %+v", j.Progress, j.Heard)
	}
	if row := m.jobRow(j, m.rowContext()); row.Phase != "opening" || row.Percent != 0 {
		t.Errorf("the row: %+v", row)
	}
	m.mu.Unlock()
	say(transfer.Progress{Phase: "opening"}) // open; the new VM has not answered yet
	m.mu.Lock()
	if m.passHeard(j, clk.now()); j.Heard == nil {
		t.Error("nothing is said although nothing moves and nothing explains it")
	}
	// It was told to all but stand still for a time without copies: that explains it.
	was := j.speed
	j.speed = &copySpeed{pass: j.PassNo, takes: true, saidAt: clk.now(), said: CopySpeed{SpeedWay: SpeedWay{Kbps: speedLeast, Reads: true, Stands: true}}}
	if m.passHeard(j, clk.now()); j.Heard != nil {
		t.Errorf("in a time without copies: %+v", j.Heard)
	}
	j.speed = was
	m.mu.Unlock()
	say(transfer.Progress{Phase: "syncing", Disks: 1, TotalSize: 1 << 30, TotalDone: 1 << 20})
	say(transfer.Progress{Phase: "opening", Opening: what})
	m.mu.Lock()
	defer m.mu.Unlock()
	if j.Progress.Phase != "syncing" {
		t.Errorf("a report that came late: %+v", j.Progress)
	}
}
