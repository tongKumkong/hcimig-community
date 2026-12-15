package vmware

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"hcimig/internal/compat"
	"hcimig/internal/spaceguard"
)

const gib = int64(1) << 30

// setSpace gives a datastore of the fake its numbers. stamp: when vCenter
// last refreshed them ("" = it does not say).
func (f *fakeVC) setSpace(ds string, capGiB, freeGiB int64, stamp time.Time) {
	if f.extra[ds] == nil {
		f.extra[ds] = map[string]string{}
	}
	f.extra[ds]["summary.capacity"] = val("xsd:long", fmt.Sprint(capGiB*gib))
	f.extra[ds]["summary.freeSpace"] = val("xsd:long", fmt.Sprint(freeGiB*gib))
	f.extra[ds]["summary.accessible"] = val("xsd:boolean", "true")
	delete(f.extra[ds], "info.timestamp")
	if !stamp.IsZero() {
		f.extra[ds]["info.timestamp"] = val("xsd:dateTime", stamp.UTC().Format(time.RFC3339Nano))
	}
}

func asLow(err error) *spaceguard.LowError {
	var low *spaceguard.LowError
	errors.As(err, &low)
	return low
}

// No snapshot is taken of a running VM whose datastore is under the floor,
// and nothing on the VM is touched.
func TestNoSnapshotOnAFullDatastore(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	f.setSpace("datastore-11", 1000, 30, time.Now())
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	low := asLow(err)
	if s != nil || low == nil {
		t.Fatalf("Open on a datastore with 30 of 1000 GiB free must be refused: %v", err)
	}
	if low.When != spaceguard.Before || low.Store.Name != "datastore 1" || low.Store.Free != 30*gib || low.Floor != 50*gib || low.VM != "web01" || low.Final {
		t.Fatalf("refusal: %+v", low)
	}
	if n := f.count("CreateSnapshot_Task"); n != 0 || len(f.created) != 0 || len(vm.snaps) != 0 {
		t.Fatalf("a snapshot was asked for all the same: %d %v", n, f.created)
	}
	if f.count("ReconfigVM_Task") != 0 {
		t.Fatal("the VM was changed although its copy was refused")
	}
	msg := err.Error()
	for _, want := range []string{`datastore "datastore 1" has 30.0 GiB free of 1000.0 GiB`, "keeps 50.0 GiB free", `No snapshot of "web01" was taken`} {
		if !strings.Contains(msg, want) {
			t.Errorf("the reason must say %q:\n%s", want, msg)
		}
	}
	if !spaceguard.IsShort(msg) {
		t.Errorf("the manager must know the reason by its text: %s", msg)
	}

	// A person's own floor: 2 %, at least 1 GiB = 20 GiB: there is room.
	s, err = c.Open("vm-1", Options{Space: &spaceguard.Config{SharePct: 2, AmountGiB: 1}})
	if err != nil {
		t.Fatalf("a lower floor from Settings lets the copy run: %v", err)
	}
	if b := s.SpaceBefore(); len(b) != 1 || b[0].Free != 30*gib || b[0].Capacity != 1000*gib {
		t.Fatalf("what the look before the snapshot found: %+v", b)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The final copy of a cutover says so.
	_, err = c.Open("vm-1", Options{Space: &spaceguard.Config{}, Final: true})
	if low := asLow(err); low == nil || !low.Final || !strings.Contains(err.Error(), "The cutover did not happen") {
		t.Fatalf("a final copy's refusal: %v", err)
	}

	// What the VM is expected to write is room that must be there too.
	f.mu.Lock()
	f.setSpace("datastore-11", 1000, 80, time.Now())
	f.mu.Unlock()
	if _, err := c.Open("vm-1", Options{Space: &spaceguard.Config{Need: 40 * gib}}); asLow(err) == nil || asLow(err).Floor != 90*gib {
		t.Fatalf("80 GiB free, floor 50 GiB plus 40 GiB expected growth: %v", err)
	}
	if len(f.created) != 1 {
		t.Fatalf("only the copy with the lower floor took a snapshot: %v", f.created)
	}
}

// A VM that is off is read without a snapshot: nothing of hcimig's grows
// on its datastore, so a full one does not stop it.
func TestPoweredOffVMIsNotConcerned(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOff")
	f.setSpace("datastore-11", 1000, 1, time.Now())
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("a VM that is off is copied whatever its datastore's free space: %v", err)
	}
	defer s.Close()
	if st, err := s.Space(); st != nil || err != nil {
		t.Fatalf("no snapshot, nothing to watch: %v %v", st, err)
	}
	if s.SpaceBefore() != nil || f.count("RefreshDatastore") != 0 {
		t.Fatal("the datastore was looked at for a VM that is off")
	}
	if err := c.CheckSpace("vm-1", spaceguard.Config{}, true); err != nil {
		t.Fatalf("the look before a final copy does not refuse a VM that is off: %v", err)
	}
}

// vCenter's numbers are old: the look asks for a refresh first, once for
// the datastore, and takes what comes back.
func TestOldNumbersAreRefreshed(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	// vCenter still says 400 GiB free, from 40 minutes ago; it is 20.
	f.setSpace("datastore-11", 1000, 400, time.Now().Add(-40*time.Minute))
	f.onRefresh = func(ds string) { f.setSpace(ds, 1000, 20, time.Now()) }
	c := connect(t, f)
	_, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if low := asLow(err); low == nil || low.Store.Free != 20*gib || low.Store.Stale {
		t.Fatalf("the refreshed number decides: %v", err)
	}
	if len(f.refreshed) != 1 || f.refreshed[0] != "datastore-11" || len(f.created) != 0 {
		t.Fatalf("one refresh of the VM's datastore, no snapshot: %v %v", f.refreshed, f.created)
	}
}

// While the snapshot is held: numbers that somebody else's refresh just
// renewed are not refreshed again; numbers that did not move are.
func TestLooksWhileTheSnapshotIsHeld(t *testing.T) {
	old := spaceFresh
	spaceFresh = 500 * time.Millisecond
	defer func() { spaceFresh = old }()
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	t0 := time.Now()
	f.setSpace("datastore-11", 1000, 400, t0)
	real := int64(400)
	f.onRefresh = func(ds string) { f.setSpace(ds, 1000, real, time.Now()) }
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if len(f.refreshed) != 0 {
		t.Fatalf("numbers a moment old are taken as they are: %v", f.refreshed)
	}
	// At once again: the stamp did not move, but no time has passed.
	if st, err := s.Space(); err != nil || len(st) != 1 || st[0].Free != 400*gib || len(f.refreshed) != 0 {
		t.Fatalf("second look at once: %+v %v %v", st, err, f.refreshed)
	}
	// Later, and the stamp still has not moved: the delta has grown
	// meanwhile and vCenter does not know. Refreshed, then read.
	f.mu.Lock()
	real = 60
	f.mu.Unlock()
	time.Sleep(600 * time.Millisecond)
	st, err := s.Space()
	if err != nil || len(st) != 1 || st[0].Free != 60*gib || st[0].Stale || len(f.refreshed) != 1 {
		t.Fatalf("a look at old numbers refreshes them: %+v %v %v", st, err, f.refreshed)
	}
	// Somebody else refreshed in between (the stamp moved): not again.
	time.Sleep(600 * time.Millisecond)
	f.mu.Lock()
	f.setSpace("datastore-11", 1000, 55, time.Now())
	f.mu.Unlock()
	st, err = s.Space()
	if err != nil || st[0].Free != 55*gib || len(f.refreshed) != 1 {
		t.Fatalf("a refresh somebody else caused is not repeated: %+v %v %v", st, err, f.refreshed)
	}
	// The snapshot is gone: nothing is watched any more.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Space(); st != nil || err != nil {
		t.Fatalf("after the snapshot was removed: %v %v", st, err)
	}
}

// An account that may not refresh: vCenter's numbers are used as they are,
// marked as possibly old, and the refresh is not asked for again.
func TestRefreshRefused(t *testing.T) {
	old := spaceFresh
	spaceFresh = 20 * time.Millisecond
	defer func() { spaceFresh = old }()
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.setSpace("datastore-11", 1000, 400, time.Now().Add(-time.Hour))
	f.refreshDeny = true
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("a refusal to refresh is not a refusal to copy: %v", err)
	}
	defer s.Close()
	if b := s.SpaceBefore(); len(b) != 1 || !b[0].Stale || b[0].Free != 400*gib {
		t.Fatalf("old numbers are used and marked: %+v", b)
	}
	asked := f.count("RefreshDatastore")
	time.Sleep(40 * time.Millisecond)
	if _, err := s.Space(); err != nil {
		t.Fatal(err)
	}
	if f.count("RefreshDatastore") != asked || asked != 1 {
		t.Fatalf("the refresh was asked for again after it was refused: %d then %d", asked, f.count("RefreshDatastore"))
	}
}

// Only the datastores a snapshot grows on are judged: those of the disks
// and the snapshot directory's, not one that only holds an ISO.
func TestOnlyTheSnapshotsDatastoresCount(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	f.objs["datastore-20"] = fakeObj{"Datastore", "iso-store", "group-s5", "NFS"}
	f.objs["datastore-21"] = fakeObj{"Datastore", "snap-store", "group-s5", "VMFS"}
	vm.stores = []string{"datastore-11", "datastore-20", "datastore-21"}
	f.setSpace("datastore-11", 1000, 500, time.Now())
	f.setSpace("datastore-20", 100, 0, time.Now()) // full, and of no concern
	f.setSpace("datastore-21", 1000, 500, time.Now())
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("a full datastore that only holds the VM's ISO must not refuse the copy: %v", err)
	}
	if b := s.SpaceBefore(); len(b) != 1 || b[0].Name != "datastore 1" {
		t.Fatalf("judged: %+v", b)
	}
	s.Close()

	// The VM keeps its snapshots in a directory on another datastore, and
	// that one is short.
	vm.snapDir = "[snap-store] web01/"
	f.mu.Lock()
	f.setSpace("datastore-21", 1000, 10, time.Now())
	f.mu.Unlock()
	_, err = c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if low := asLow(err); low == nil || low.Store.Name != "snap-store" {
		t.Fatalf("the snapshot directory's datastore counts: %v", err)
	}
}

// The look cannot be made (the server does not give the numbers): the copy
// runs, and says that it ran without it.
func TestALookThatCannotBeMadeDoesNotRefuse(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	// No numbers at all for datastore-11: capacity 0.
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("no numbers, no verdict: %v", err)
	}
	s.Close()
}

// When a machine is added: a note for a running VM whose datastore is
// under the floor, none for one that is off, none without a floor.
func TestInventoryNote(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.oddVM("vm-2")
	f.setSpace("datastore-11", 1000, 12, time.Now().Add(-time.Hour))
	c := connect(t, f)
	m, err := c.Inventory("vm-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range m.Notes {
		if strings.Contains(n, "free of") {
			t.Fatalf("no floor was given to the client, yet: %q", n)
		}
	}
	c.SetSpace(&spaceguard.Config{})
	m, err = c.Inventory("vm-1")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range m.Notes {
		if strings.Contains(n, `datastore "datastore 1" has 12.0 GiB free of 1000.0 GiB`) && strings.Contains(n, "is not copied") {
			found = true
		}
	}
	if !found {
		t.Fatalf("a running VM on a datastore under the floor gets a note: %q", m.Notes)
	}
	if f.count("RefreshDatastore") != 0 {
		t.Fatal("a note is made from the numbers vCenter has: no refresh")
	}
	m, err = c.Inventory("vm-2")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range m.Notes {
		if strings.Contains(n, "free of") {
			t.Fatalf("a VM that is off is not concerned: %q", n)
		}
	}
}

// The connection's check names the datastores under the floor, without
// calling it a problem of the connection.
func TestProbeNamesDatastoresUnderTheFloor(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	f.setSpace("datastore-11", 1000, 12, time.Now())
	f.setSpace("datastore-12", 1000, 600, time.Now())
	r := Probe(Config{URL: f.srv.URL + "/sdk", User: "admin", Password: "pw", Logf: t.Logf}, ProbeOptions{Target: "vc"})
	var ds *compat.Check
	for i := range r.Checks {
		if r.Checks[i].ID == "datastores" {
			ds = &r.Checks[i]
		}
	}
	if ds == nil {
		t.Fatal("no datastores check")
	}
	if !strings.Contains(ds.Detail, "datastore 1 (12.0 GiB free of 1000.0 GiB)") || strings.Contains(ds.Detail, "vsanDatastore (") || ds.Status != compat.OK {
		t.Fatalf("datastores check: %s %q", ds.Status, ds.Detail)
	}
}
