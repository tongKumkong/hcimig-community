//go:build linux

package source

import (
	"errors"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/track"
	"hcimig/internal/transfer"
)

// A local disk without write tracking (not asked for, not possible here, or
// given up) names no cut and answers every question with "not known", so
// the copy engine compares the whole disk as before.
func TestLocalDiskWithoutTracking(t *testing.T) {
	d := &localDisk{FileDisk: &transfer.FileDisk{DiskInfo: inventory.Disk{Name: "sda"}}}
	var ct transfer.ChangeTracker = d
	if tok := ct.ChangeToken(); tok != "" {
		t.Fatalf("token without tracking: %q", tok)
	}
	if ext, err := ct.ChangedSince("linux-trace v1|boot=x|sess=y|dev=8:0|cut=1"); err == nil {
		t.Fatalf("an answer without tracking: %v", ext)
	}
}

// A copy that goes on from one that did not end asks the record about the time
// since that one. What it leaves out as free hangs on what the record said
// about the last good copy: a final copy that has none reads no free space, also
// when it goes on.
func TestAQuestionToTheRecordOnlyAsks(t *testing.T) {
	free := []transfer.Extent{{Offset: 1 << 20, Length: 8 << 20}}
	d := &localDisk{FileDisk: &transfer.FileDisk{DiskInfo: inventory.Disk{Name: "sda"}}, tracker: &track.Tracker{}, trackAs: "sda",
		free: func() []transfer.Extent { return free }, onlyWhole: true}
	ask := func() {
		q := d.ChangedSince
		if a, ok := interface{}(d).(transfer.ChangeAsker); ok {
			q = a.AskChangedSince
		}
		if _, err := q("no token of this program"); err == nil {
			t.Fatal("an answer")
		}
	}
	if ask(); len(d.FreeAreas()) != 1 {
		t.Error("the free space is read")
	}
	d.answered, d.named = true, []transfer.Extent{{Offset: 0, Length: 4096}}
	if ask(); len(d.FreeAreas()) != 0 || len(d.named) != 1 {
		t.Errorf("a copy that goes by the record leaves out free space: %v, %v", d.FreeAreas(), d.named)
	}
}

// The tracker speaks while it is being started, with its own lock held: a line
// of the trace that it cannot read is enough. That must not wait for whoever
// starts it, who waits for the tracker. And a start that failed is tried again
// at the next copy.
func TestARecordOfWritesThatDoesNotStart(t *testing.T) {
	was, ended := tracking.t, tracking.ended // (by a test before this one)
	tracking.t, tracking.ended = nil, false
	defer func() { startTrack, tracking.t, tracking.ended, tracking.whyNot = track.Start, was, ended, "" }()
	starts := 0
	startTrack = func(cfg track.Config) (*track.Tracker, error) {
		starts++
		said := make(chan struct{})
		go func() {
			cfg.Logf("a block trace line could not be read")
			close(said)
		}()
		select {
		case <-said:
		case <-time.After(5 * time.Second):
			t.Error("what the tracker says waits for the end of its start")
		}
		return nil, errors.New("no memory for the trace buffer")
	}
	for copies := 1; copies <= 2; copies++ {
		if tr := localTracker(&Options{TrackWrites: true, Logf: func(string, ...interface{}) {}}); tr != nil || starts != copies {
			t.Errorf("copy %d: %v, started %d times", copies, tr, starts)
		}
	}
	if why := trackingWhyNot(); why != "no memory for the trace buffer" {
		t.Errorf("why not: %s", why)
	}
}

// The record of a kernel before 3.10 is kept only as long as the manager allows it: a copy
// without its word ends the one that runs, and so does an order between two copies. That of
// a newer kernel, where nobody allows anything, runs on.
func TestTheRecordOfAnOldKernelEndsWithThePermission(t *testing.T) {
	was, ended := tracking.t, tracking.ended // (by a test before this one)
	defer func() {
		startTrack, closeTrack = track.Start, (*track.Tracker).Close
		tracking.t, tracking.old, tracking.ended, tracking.whyNot = was, false, ended, ""
		trackerNow.Store(was)
	}()
	tracking.ended = false
	var asked []bool
	startTrack = func(cfg track.Config) (*track.Tracker, error) {
		asked = append(asked, cfg.PerfEvents)
		return nil, errors.New("switched off")
	}
	ends := 0
	closeTrack = func(*track.Tracker) error { ends++; return nil }
	runs := func(old bool) *track.Tracker {
		tr := &track.Tracker{}
		tracking.t, tracking.old, ends = tr, old, 0
		trackerNow.Store(tr)
		return tr
	}
	copied := func(allowed bool) *track.Tracker {
		return localTracker(&Options{TrackWrites: true, PerfEvents: allowed, Logf: t.Logf})
	}
	if tr := runs(false); copied(false) != tr || ends != 0 {
		t.Error("the record of a newer kernel ended")
	}
	if tr := runs(true); copied(true) != tr || ends != 0 {
		t.Error("it ended although it is allowed")
	}
	if runs(true); copied(false) != nil || ends != 1 || trackerNow.Load() != nil || trackingWhyNot() != "switched off" {
		t.Errorf("a copy without the permission: ended %d times, %q", ends, trackingWhyNot())
	}
	if copied(true); len(asked) != 2 || asked[0] || !asked[1] {
		t.Errorf("the tracker heard %v", asked)
	}
	for _, old := range []bool{true, false} {
		runs(old)
		if EndRecord(); ends != 1 || tracking.t != nil || trackerNow.Load() != nil {
			t.Errorf("ordered to end: %d times", ends)
		}
		if EndRecord(); ends != 1 {
			t.Error("ended twice")
		}
	}
}
