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
	// A reader that does not know the order.
	j.ResetTracking = true
	m.noteTracking(j, &transfer.SendResult{Disks: []transfer.DiskStats{{}}})
	if j.ResetTracking || !strings.Contains(logOf(j), "did not say that it reset") {
		t.Fatalf("an older reader: %v\n%s", j.ResetTracking, logOf(j))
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
