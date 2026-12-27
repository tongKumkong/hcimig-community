package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func trackJob(t *testing.T, platform string, size int64) (*paceWorld, *Job) {
	w := newPaceWorld(t)
	w.m.mu.Lock()
	j := w.job("g1", "esx01")
	w.m.Nodes[j.SourceNode].Machine = &inventory.Machine{Platform: platform, Host: "esx01", Disks: []inventory.Disk{{Size: size}}}
	j.State = "synced"
	j.Passes = []Pass{{Start: time.Now().Add(-time.Hour), Seconds: 2269, OK: true, Compared: size}, {Start: time.Now().Add(-20 * time.Minute), Seconds: 1745, OK: true, Compared: size}}
	j.Memo = &transfer.PassMemo{Seal: "s", BlockSize: 1 << 20, Tokens: []string{""}, Sizes: []int64{size}, Changes: []string{"52 aa/9"}}
	return w, j
}

// A site, 2026-12-23: VMware answered FileFault at every copy; the cutover
// was forecast short and compared 114 GiB. Now it is said before.
func TestCutoverOfATrackingThatDoesNotAnswer(t *testing.T) {
	w, j := trackJob(t, "vmware", 114<<30)
	m := w.m
	defer m.mu.Unlock()
	if f := m.forecastFor(j); f.Reads != "written" {
		t.Fatalf("before: %+v", f)
	}
	// Refused once, but the copy's own point answers: a reset by a backup.
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{RecordUnanswered: "FileFault"}}})
	if j.trackingDead() || m.forecastFor(j).Reads != "written" {
		t.Fatalf("one refusal: %+v", j.TrackingFail)
	}
	// Not even that point answers.
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{RecordUnanswered: "FileFault", RecordDead: "FileFault"}}})
	f := m.forecastFor(j)
	if !j.trackingDead() || f.Reads != "all" || f.CompareFirst || f.Seconds < 1745 || !f.OverTarget || !strings.Contains(f.Why, "does not answer") {
		t.Fatalf("dead: %+v %+v", j.TrackingFail, f)
	}
	if sc := m.shortCutover(m.Nodes[j.SourceNode], j); sc.Short {
		t.Fatalf("short: %+v", sc)
	}
	// The order: a copy that resets it, without the old record.
	if err := m.orderTrackingReset(j); err != nil {
		t.Fatal(err)
	}
	var c *Command
	for i := range m.Nodes[j.SourceNode].queue {
		if q := &m.Nodes[j.SourceNode].queue[i]; q.Cmd == "sync" {
			c = q
		}
	}
	if c == nil || !c.ResetTracking || c.Last != nil || c.Final {
		t.Fatalf("the order: %+v", c)
	}
	m.noteTracking(j, &transfer.SendResult{TrackingReset: "done", Disks: []transfer.DiskStats{{}}})
	if j.TrackingFail != nil || j.ResetTracking {
		t.Fatalf("after the reset: %+v %v", j.TrackingFail, j.ResetTracking)
	}
	// The copy fails after the reset: it is not ordered a second time, and
	// nothing asks from the old record's point.
	j.State, j.ResetTracking = "synced", false
	if err := m.orderTrackingReset(j); err != nil {
		t.Fatal(err)
	}
	src := m.Nodes[j.SourceNode]
	src.Secret = "s"
	r := &Report{Job: j.ID, Pass: j.PassNo, Done: true, Error: "vmware: no such place", TrackingReset: "done"}
	m.mu.Unlock()
	err := m.report(src.ID, "s", r)
	m.mu.Lock()
	if err != nil || j.State != "failed" || j.ResetTracking || j.Memo != nil || !strings.Contains(logOf(j), "is not reset once more") {
		t.Fatalf("a copy that failed after the reset: %v, state %s, ordered again %v, record %+v\n%s", err, j.State, j.ResetTracking, j.Memo, logOf(j))
	}
	j.State = "synced"
	// A reader that does not know the order.
	j.ResetTracking = true
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}}})
	if j.ResetTracking || !strings.Contains(logOf(j), "did not say that it reset") {
		t.Fatalf("an older reader: %v\n%s", j.ResetTracking, logOf(j))
	}
}

// The agent on a machine begins its record anew with the copy that found writes
// missing in it, and compares a mirror set in two copies for one loss: that is no
// record that does not answer. A platform's is one after two copies.
func TestALossIsNoRecordThatDoesNotAnswer(t *testing.T) {
	lost := &transfer.SendResult{Disks: []transfer.DiskStats{{}, {RecordUnanswered: "the kernel did not show every write during it"}}}
	for platform, most := range map[string]int{"linux": 3, "hyperv": 2} {
		func() {
			w, j := trackJob(t, platform, 114<<30)
			m := w.m
			defer m.mu.Unlock()
			for n := 1; n <= most; n++ {
				m.noteTracking(j, lost)
				if dead := n == most; j.trackingDead() != dead || (m.forecastFor(j).Reads == "all") != dead || strings.Contains(logOf(j), "does not answer") != dead {
					t.Fatalf("%s, %d copies: %+v\n%s", platform, n, j.TrackingFail, logOf(j))
				}
			}
			if m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}, {}}}); j.TrackingFail != nil {
				t.Fatalf("%s, answered again: %+v", platform, j.TrackingFail)
			}
		}()
	}
}

// A record that answers and is known to leave writes out (the VM was set back
// to a snapshot): the same before a cutover, in other words, and said when the
// record is good again.
func TestCutoverOfATrackingInDoubt(t *testing.T) {
	w, j := trackJob(t, "vmware", 114<<30)
	m := w.m
	defer m.mu.Unlock()
	why := "the VM was set back to a snapshot since the last copy"
	// No copy goes by the record, by choice: nothing to tell.
	j.Params = map[string]string{"change_record": RecordOff}
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}, {RecordDead: why, RecordDoubt: "reverted"}}})
	if delete(j.Params, "change_record"); j.TrackingFail != nil {
		t.Fatalf("%+v", j.TrackingFail)
	}
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}, {RecordDead: why, RecordDoubt: "reverted"}}})
	f := m.forecastFor(j)
	if !j.trackingDead() || j.TrackingFail.Doubt != "reverted" || f.Reads != "all" || f.Seconds < 1745 || !strings.Contains(f.Why, "not trusted") || !strings.Contains(f.Why, why) || strings.Contains(f.Why, "does not answer") {
		t.Fatalf("%+v %+v", j.TrackingFail, f)
	}
	// Off and unchanged, the VM is copied without the record: that says
	// nothing for it, and the next final copy compares everything all the same.
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}, {RecordDoubt: "reverted"}}})
	if !j.trackingDead() || m.forecastFor(j).Reads != "all" || strings.Contains(logOf(j), "is trusted again") {
		t.Fatalf("after a copy that did not need the record: %+v", j.TrackingFail)
	}
	if err := m.orderTrackingReset(j); err != nil {
		t.Fatal(err)
	}
	m.noteTracking(j, &transfer.SendResult{TrackingReset: "done", Disks: []transfer.DiskStats{{}, {}}})
	if j.TrackingFail != nil || !strings.Contains(logOf(j), "is trusted again") {
		t.Fatalf("after the reset: %+v\n%s", j.TrackingFail, logOf(j))
	}
}

func TestTrackingResetIsForVMwareOnly(t *testing.T) {
	w, j := trackJob(t, "windows", 114<<30)
	defer w.m.mu.Unlock()
	if err := w.m.orderTrackingReset(j); err == nil || j.ResetTracking {
		t.Fatalf("a Windows agent: %v", err)
	}
}

// The owner, 2026-12-23, of a Windows file server with 16 TiB: "we cannot do
// full 16tb check", "change windows to trusted". No compare of the whole
// disks before its cutover, unless a person chooses "checked".
func TestWindowsAgentRecordIsTrustedByDefault(t *testing.T) {
	w, j := trackJob(t, "windows", 16<<40)
	m := w.m
	defer m.mu.Unlock()
	if need, _ := m.compareFirst(j); need || m.recordTrust(j).Mode != RecordTrusted {
		t.Fatalf("16 TiB compared before the cutover: %+v", m.recordTrust(j))
	}
	j.Params = map[string]string{"change_record": RecordChecked}
	if need, _ := m.compareFirst(j); !need {
		t.Fatal("chosen by a person: it runs")
	}
}

// What the reader knows against the platform's record is about the source. It
// is handed to every copy, also after a final copy (a cutover that was taken
// back), after the new VM was started again, and to the source's next
// migration: none of them has a memo.
func TestTheDoubtAboutARecordStaysWithTheSource(t *testing.T) {
	w, j := trackJob(t, "vmware", 114<<30)
	m := w.m
	defer m.mu.Unlock()
	src := m.Nodes[j.SourceNode]
	order := func(j *Job) *Command {
		t.Helper()
		j.State = "synced"
		src.queue = nil
		if err := m.startPass(j, false); err != nil {
			t.Fatal(err)
		}
		for i := range src.queue {
			if src.queue[i].Cmd == "sync" {
				return &src.queue[i]
			}
		}
		t.Fatal("no copy was ordered")
		return nil
	}
	j.State = "syncing"
	m.passDone(j, &transfer.SendResult{Records: map[string]string{"52 aa": "resized"}, Disks: []transfer.DiskStats{{}}}, "")
	j.Memo = nil // the new VM was started again
	if c := order(j); c.Last != nil || c.Records["52 aa"] != "resized" {
		t.Fatalf("%+v %q", c.Last, c.Records)
	}
	m.passDone(j, &transfer.SendResult{}, "") // an older reader says nothing
	if c := order(j); c.Records["52 aa"] != "resized" {
		t.Fatalf("%q", c.Records)
	}
}
