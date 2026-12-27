package vmware

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/spaceguard"
	"hcimig/internal/transfer"
)

// windowVM: a running, tracked VM whose datastore is looked at before the
// snapshot; between runs in that look, which lies between hcimig's look at
// the VM and its snapshot.
func windowVM(t *testing.T, between func(f *fakeVC, vm *fakeVM)) (*fakeVC, *fakeVM, *Client) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.cbt = true
	f.extra["datastore-11"] = map[string]string{"summary.capacity": val("xsd:long", "1099511627776"), "summary.freeSpace": val("xsd:long", "549755813888")}
	once := false
	f.onRefresh = func(string) {
		if !once {
			once = true
			between(f, vm)
		}
	}
	c := connect(t, f)
	c.backoff = time.Microsecond
	return f, vm, c
}

// Found 2026-12-24: a backup's snapshot that is finished in the seconds
// between hcimig's look at the VM and hcimig's own snapshot. The VM writes to
// a new file from then on, hcimig read the old one and kept the change ids of
// its own snapshot: what was written in between was in no copy, for good and
// without a word.
func TestAnotherSnapshotJustBeforeOurs(t *testing.T) {
	f, vm, c := windowVM(t, func(f *fakeVC, vm *fakeVM) {
		vm.changeGen++
		vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-b", name: "BACKUP TEMPORARY SNAPSHOT", changeID: "52 aa/1"})
		vm.unmerged = true // it runs on a delta file now, and so does hcimig's snapshot
	})
	_, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "-000001.vmdk") {
		t.Fatalf("a state older than hcimig's own snapshot would have been read: %v", err)
	}
	if len(f.created) != 1 || len(f.removed) != 1 || len(vm.snaps) != 1 || vm.snaps[0].id != "snapshot-b" {
		t.Fatalf("hcimig's snapshot goes and the other one stays: created %v, removed %v, left %+v", f.created, f.removed, vm.snaps)
	}

	// A disk taken off the VM in the same seconds.
	_, vm, c = windowVM(t, func(f *fakeVC, vm *fakeVM) { vm.disks = vm.disks[:1] })
	if _, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}}); err == nil || !strings.Contains(err.Error(), "is not in hcimig's snapshot") || len(vm.snaps) != 0 {
		t.Fatalf("a disk that is not in the snapshot: %v, left %+v", err, vm.snaps)
	}
}

// What the snapshot froze is asked again when the question fails, and nothing
// is read when it stays unanswered (it was only written to the log before).
func TestWhatTheSnapshotFrozeIsKnown(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.cbt = true
	c := connect(t, f)
	c.backoff = time.Microsecond
	vm.snapBlind = 2
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatalf("answered at the third try: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	vm.snapBlind = 1000
	if _, err := c.Open("vm-1", Options{}); err == nil || !strings.Contains(err.Error(), "nothing is copied from them") {
		t.Fatalf("read although nobody knows what: %v", err)
	}
	if len(vm.snaps) != 0 {
		t.Fatalf("hcimig's snapshot stayed: %+v", vm.snaps)
	}
}

// Somebody deletes hcimig's snapshot while it is read ("Delete All" in
// vSphere): VMware merges what the VM wrote since into the files being read.
func TestOurSnapshotDeletedByAnother(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	c.backoff = time.Microsecond
	open := func() *Session {
		t.Helper()
		s, err := c.Open("vm-1", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, s.Disks[0]); !bytes.Equal(got, data[0]) && !bytes.Equal(got, data[1]) {
			t.Fatal("read something else")
		}
		return s
	}
	s := open()
	f.mu.Lock()
	vm.snaps = nil
	f.mu.Unlock()
	if err := s.Close(); !errors.Is(err, ErrSnapshotDeleted) {
		t.Fatalf("deleted by another: %v", err)
	}
	// Another program's snapshot beside hcimig's is no reason to doubt it.
	s = open()
	f.mu.Lock()
	vm.snaps = append(vm.snaps, fakeSnap{id: "snapshot-b", name: "BACKUP"})
	f.mu.Unlock()
	if err := s.Close(); err != nil || len(vm.snaps) != 1 {
		t.Fatalf("a second snapshot: %v, left %+v", err, vm.snaps)
	}
	vm.snaps = nil
	// A copy that could not begin is not told as this one.
	vm.snapBlind = 1000
	if _, err := c.Open("vm-1", Options{}); err == nil || errors.Is(err, ErrSnapshotDeleted) {
		t.Fatalf("a copy that did not begin: %v", err)
	}
}

// The same for a copy whose quiesced snapshot failed, so that it took a second one without
// quiescing: its end stops what reads or looks at the VM, and tells of the snapshot that is gone.
func TestACopyThatWasNotQuiescedEndsAsAnyOther(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	vm.toolsMissing, vm.tools = true, "guestToolsRunning"
	c := connect(t, f)
	c.backoff = time.Microsecond
	s, err := c.Open("vm-1", Options{Quiesce: true})
	if err != nil {
		t.Fatal(err)
	}
	readAll(t, s.Disks[0])
	f.mu.Lock()
	vm.snaps = nil
	f.mu.Unlock()
	if err := s.Sound(); !errors.Is(err, ErrSnapshotDeleted) {
		t.Errorf("its snapshot was deleted by another: %v", err)
	}
	if !stopped(s.done) {
		t.Error("what reads and watches the VM goes on after the copy")
	}
	if n, err := s.Disks[0].ReadAt(make([]byte, 512), 0); err == nil {
		t.Errorf("%d bytes were read after the end", n)
	}
	if err := s.Close(); !errors.Is(err, ErrSnapshotDeleted) {
		t.Errorf("closed: %v", err)
	}
}

// A snapshot of another program: a young one is a backup at work, and the
// copy waits for it; an old one was made to stay, and a person decides.
func TestAnotherProgramsSnapshot(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	at := time.Now().Add(-20 * time.Minute).UTC()
	vm.snaps = []fakeSnap{{id: "snapshot-b", name: "BACKUP", created: at.Format(time.RFC3339)}}
	_, err := c.Open("vm-1", Options{})
	if err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), at.Format("2006-01-02 15:04")) || !strings.Contains(err.Error(), "BACKUP") {
		t.Fatalf("a backup at work: %v", err)
	}
	if werr := c.WouldRefuse("vm-1", Options{}, true); werr == nil || werr.Error() != err.Error() {
		t.Fatalf("asked before a cutover: %v", werr)
	}
	// One that stands since last week, with the backup's on top: the
	// backup's is waited for.
	vm.snaps = []fakeSnap{{id: "snapshot-a", name: "before patching", created: at.Add(-7 * 24 * time.Hour).Format(time.RFC3339)}, vm.snaps[0]}
	_, err = c.Open("vm-1", Options{})
	if err == nil || !transfer.IsHeld(err.Error()) || !strings.Contains(err.Error(), "BACKUP") {
		t.Fatalf("on top of a snapshot made to stay: %v", err)
	}
	if len(f.created) != 0 || len(f.removed) != 0 {
		t.Fatalf("created %v, removed %v", f.created, f.removed)
	}
}

// The age of a snapshot goes by the server's clock, which dated it. By the
// reader's own, wrong by some months, every old snapshot was a backup at work
// that the copy waited for in vain, or a backup at work an old snapshot. One
// dated far ahead was made while the server's clock was wrong.
func TestTheAgeOfASnapshotGoesByTheServersClock(t *testing.T) {
	const day = 24 * time.Hour
	for _, tc := range []struct {
		server, age time.Duration // the server's clock against the reader's; the snapshot's age on it
		held        bool
	}{
		{0, time.Hour, true}, {0, 2 * day, false}, {0, -3 * time.Hour, true}, {0, -90 * day, false},
		{300 * day, time.Hour, true}, {300 * day, 2 * day, false}, {-300 * day, time.Hour, true}, {-300 * day, 2 * day, false},
	} {
		f := newFake(t)
		f.ahead = tc.server
		vm, _ := f.webVM("vm-1", "poweredOn")
		vm.snaps = []fakeSnap{{id: "snapshot-b", name: "BACKUP", created: f.began.Add(tc.server - tc.age).Format(time.RFC3339)}}
		if err := connect(t, f).WouldRefuse("vm-1", Options{}, false); (err != nil) != tc.held || err != nil && !transfer.IsHeld(err.Error()) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}

// What a cutover asks before the source goes off: the same answer the final
// copy would give, for the state the VM will be in then.
func TestWouldRefuse(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	if err := c.WouldRefuse("vm-1", Options{}, false); err != nil {
		t.Fatalf("a VM that can be read: %v", err)
	}
	// An independent disk: not from a running VM, but once it is off.
	vm.disks[0].mode = "independent_persistent"
	if err := c.WouldRefuse("vm-1", Options{}, false); err == nil || !strings.Contains(err.Error(), "independent") {
		t.Fatalf("an independent disk of a VM that stays on: %v", err)
	}
	if err := c.WouldRefuse("vm-1", Options{}, true); err != nil {
		t.Fatalf("an independent disk of a VM that goes off: %v", err)
	}
	vm.disks[0].mode = ""
	// A leftover of hcimig's own is Open's to remove, disks and all.
	vm.snaps, vm.unmerged = []fakeSnap{{id: "snapshot-old", name: "hcimig-20260101T000000Z"}}, true
	if err := c.WouldRefuse("vm-1", Options{}, false); err != nil {
		t.Fatalf("a leftover of hcimig's own: %v", err)
	}
	// Another manager's stays another manager's.
	vm.snaps[0].name = "hcimig-m0a1b2c3d-20260101T000000Z"
	var other *OtherManagerError
	if err := c.WouldRefuse("vm-1", Options{Owner: "ffffffff"}, false); !errors.As(err, &other) {
		t.Fatalf("another manager's snapshot: %v", err)
	}
	if len(f.created) != 0 || len(f.removed) != 0 {
		t.Fatalf("asking changed something: created %v, removed %v", f.created, f.removed)
	}
}
