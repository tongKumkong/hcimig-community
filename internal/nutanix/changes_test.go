package nutanix

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

const crtOwner = "aaaa1111"

// passAt opens the legacy VM for one pass with changed regions tracked.
func passAt(t *testing.T, c *Client, at time.Time, last bool) *Session {
	t.Helper()
	s, err := c.Open(legacyUUID, Options{Owner: crtOwner, TrackChanges: true, LastPass: last, Now: func() time.Time { return at }})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func diskByKey(t *testing.T, s *Session, key string) *Disk {
	t.Helper()
	for _, d := range s.Disks {
		if dd := d.(*Disk); dd.key == key {
			return dd
		}
	}
	t.Fatalf("no disk %s", key)
	return nil
}

// tokens returns the change token of each disk by bus.index.
func tokens(t *testing.T, s *Session) map[string]string {
	t.Helper()
	m := map[string]string{}
	for _, d := range s.Disks {
		dd := d.(*Disk)
		tok := dd.ChangeToken()
		if tok == "" {
			t.Fatalf("disk %s gives no change token", dd.key)
		}
		m[dd.key] = tok
	}
	return m
}

func (f *fake) snapNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var l []string
	for _, sn := range f.snaps {
		l = append(l, sn.name)
	}
	return l
}

// writeDisk changes the live VM disk (bus.index of legacyVM) at off.
func (f *fake) writeDisk(idx int, off int, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copy(f.vms[legacyUUID].disks[idx].data[off:], b)
}

var t0 = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// The whole chain: pass 1 keeps its snapshot, pass 2 asks what changed
// since (only the written regions, none for an untouched disk) and
// replaces the kept snapshot with its own, the last pass leaves nothing.
func TestChangedRegionsChain(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)

	s1 := passAt(t, c, t0, false)
	if s1.KeptSnapshot() != "" {
		t.Fatalf("first pass compares with %q", s1.KeptSnapshot())
	}
	tok1 := tokens(t, s1)
	if !strings.Contains(tok1["scsi.0"], "snap="+s1.SnapshotUUID()) || !strings.Contains(tok1["scsi.0"], "disk=scsi.0") ||
		!strings.Contains(tok1["scsi.0"], "vmdisk=vd-scsi-0") || !strings.Contains(tok1["scsi.0"], "size=12587008") {
		t.Fatalf("token %q", tok1["scsi.0"])
	}
	name1 := s1.SnapshotName()
	if err := s1.Close(); err != nil {
		t.Fatal(err)
	}
	if n := f.snapNames(); len(n) != 1 || n[0] != name1 || f.imageCount() != 0 {
		t.Fatalf("after pass 1: snapshots %v, %d images; want only %s", n, f.imageCount(), name1)
	}

	// Written: 100 bytes at 1 MiB + 10, 64 KiB of zeros at 5 MiB, and the
	// last bytes of the disk (a short last block).
	f.writeDisk(1, 1<<20+10, []byte(strings.Repeat("x", 100)))
	f.writeDisk(1, 5<<20, make([]byte, 64<<10))
	f.writeDisk(1, 12<<20+4000, []byte("tail"))

	s2 := passAt(t, c, t0.Add(time.Hour), false)
	if s2.KeptSnapshot() != name1 {
		t.Fatalf("pass 2 compares with %q, want %q", s2.KeptSnapshot(), name1)
	}
	ext, err := diskByKey(t, s2, "scsi.0").ChangedSince(tok1["scsi.0"])
	if err != nil {
		t.Fatal(err)
	}
	want := []transfer.Extent{{Offset: 1 << 20, Length: 64 << 10}, {Offset: 5 << 20, Length: 64 << 10}, {Offset: 12 << 20, Length: 4096}}
	if !reflect.DeepEqual(ext, want) {
		t.Fatalf("changed %v, want %v", ext, want)
	}
	ext, err = diskByKey(t, s2, "sata.0").ChangedSince(tok1["sata.0"])
	if err != nil || len(ext) != 0 {
		t.Fatalf("untouched disk: %v, %v", ext, err)
	}
	// A token of another disk is refused.
	if _, err := diskByKey(t, s2, "sata.0").ChangedSince(tok1["scsi.0"]); err == nil || !strings.Contains(err.Error(), "not for this disk") {
		t.Fatalf("wrong disk: %v", err)
	}
	tok2 := tokens(t, s2)
	name2 := s2.SnapshotName()
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
	// Pass 2 may have failed (the next pass is then told pass 1's token) or
	// ended well (pass 2's): both stay.
	if n := f.snapNames(); len(n) != 2 || !hasAll(n, name1, name2) || f.imageCount() != 0 {
		t.Fatalf("after pass 2: snapshots %v, %d images; want %s and %s", n, f.imageCount(), name1, name2)
	}
	s3 := passAt(t, c, t0.Add(2*time.Hour), true)
	if got := s3.KeptSnapshots(); len(got) != 2 || got[0] != name2 || got[1] != name1 {
		t.Fatalf("pass 3 can compare with %v", got)
	}
	// A token naming a snapshot that was never kept does not pair.
	bogus := strings.Replace(tok2["scsi.0"], "snap="+tok2snap(t, tok2["scsi.0"]), "snap=00000000-0000-4000-8000-000000000000", 1)
	if _, err := diskByKey(t, s3, "scsi.0").ChangedSince(bogus); err == nil || !strings.Contains(err.Error(), "not on the cluster any more") {
		t.Fatalf("unknown snapshot: %v", err)
	}
	ext, err = diskByKey(t, s3, "scsi.0").ChangedSince(tok2["scsi.0"])
	if err != nil || len(ext) != 0 {
		t.Fatalf("nothing written: %v, %v", ext, err)
	}
	if tok := diskByKey(t, s3, "scsi.0").ChangeToken(); tok != "" {
		t.Fatalf("the last pass keeps nothing, yet gives token %q", tok)
	}
	if err := s3.Close(); err != nil {
		t.Fatal(err)
	}
	// The last pass keeps only the snapshot it asked about (it may be run
	// again); the end of the job removes it.
	if n := f.snapNames(); len(n) != 1 || n[0] != name2 || f.imageCount() != 0 {
		t.Fatalf("after the last pass: snapshots %v, %d images; want only %s", n, f.imageCount(), name2)
	}
	if err := c.RemoveKept(context.Background(), legacyUUID, crtOwner); err != nil {
		t.Fatal(err)
	}
	if f.snapCount() != 0 {
		t.Fatalf("after RemoveKept: %v", f.snapNames())
	}
}

func hasAll(l []string, want ...string) bool {
	in := map[string]bool{}
	for _, s := range l {
		in[s] = true
	}
	for _, w := range want {
		if !in[w] {
			return false
		}
	}
	return true
}

// tok2snap: the snapshot uuid a token names.
func tok2snap(t *testing.T, tok string) string {
	t.Helper()
	ct, err := parseChangeToken(tok)
	if err != nil {
		t.Fatal(err)
	}
	return ct.snap
}

// atMost fails when the fake cluster holds more than n snapshots.
func atMost(t *testing.T, f *fake, n int, when string) {
	t.Helper()
	if l := f.snapNames(); len(l) > n {
		t.Fatalf("%s: %d snapshots on the cluster (%v), want at most %d", when, len(l), l, n)
	}
}

// Pass 1 ends well, pass 2 opens and fails (Close, the manager keeps pass
// 1's memo), pass 3 asks with pass 1's token and fails after asking, pass 4
// asks with it again: each gets the regions written since pass 1.
func TestChangedRegionsFailedPassKeepsMemoSnapshot(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok1 := tokens(t, s1)["scsi.0"]
	name1 := s1.SnapshotName()
	s1.Close()
	atMost(t, f, 1, "after pass 1")

	f.writeDisk(1, 1<<20, []byte("pass2"))
	s2 := passAt(t, c, t0.Add(time.Hour), false)
	atMost(t, f, 2, "during pass 2")
	s2.Close() // failed before asking: no word on the outcome
	atMost(t, f, 2, "after pass 2")

	f.writeDisk(1, 3<<20, []byte("pass3"))
	want := []transfer.Extent{{Offset: 1 << 20, Length: 64 << 10}, {Offset: 3 << 20, Length: 64 << 10}}
	s3 := passAt(t, c, t0.Add(2*time.Hour), false)
	atMost(t, f, 3, "during pass 3")
	ext, err := diskByKey(t, s3, "scsi.0").ChangedSince(tok1)
	if err != nil || !reflect.DeepEqual(ext, want) {
		t.Fatalf("pass 3 since pass 1: %v, %v; want %v", ext, err, want)
	}
	name3 := s3.SnapshotName()
	s3.Close() // failed after asking
	if n := f.snapNames(); len(n) != 2 || !hasAll(n, name1, name3) {
		t.Fatalf("after pass 3: %v; want %s (named by the memo) and %s (its own)", n, name1, name3)
	}

	s4 := passAt(t, c, t0.Add(3*time.Hour), false)
	ext, err = diskByKey(t, s4, "scsi.0").ChangedSince(tok1)
	if err != nil || !reflect.DeepEqual(ext, want) {
		t.Fatalf("pass 4 since pass 1: %v, %v; want %v", ext, err, want)
	}
	tok4 := tokens(t, s4)["scsi.0"]
	s4.Close() // ends well: the memo now names pass 4
	atMost(t, f, 2, "after pass 4")

	s5 := passAt(t, c, t0.Add(4*time.Hour), false)
	if ext, err := diskByKey(t, s5, "scsi.0").ChangedSince(tok4); err != nil || len(ext) != 0 {
		t.Fatalf("pass 5 since pass 4: %v, %v", ext, err)
	}
	s5.Close()
	atMost(t, f, 2, "after pass 5")
	// Pass 1's snapshot is gone now: its token compares everything.
	s6 := passAt(t, c, t0.Add(5*time.Hour), false)
	if _, err := diskByKey(t, s6, "scsi.0").ChangedSince(tok1); err == nil || !strings.Contains(err.Error(), "not on the cluster any more") {
		t.Fatalf("removed snapshot: %v", err)
	}
	s6.Close()
	atMost(t, f, 2, "after pass 6")
	if err := c.RemoveKept(context.Background(), legacyUUID, crtOwner); err != nil {
		t.Fatal(err)
	}
	if f.snapCount() != 0 {
		t.Fatalf("after RemoveKept: %v", f.snapNames())
	}
}

// A cutover pass that fails after asking is run again with the same token,
// and that still works; nothing is left of either attempt but the snapshot
// they asked about, which RemoveKept takes.
func TestChangedRegionsRetriedLastPass(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok1 := tokens(t, s1)["sata.0"]
	s1.Close()
	s2 := passAt(t, c, t0.Add(time.Hour), false)
	if _, err := diskByKey(t, s2, "sata.0").ChangedSince(tok1); err != nil {
		t.Fatal(err)
	}
	tok2 := tokens(t, s2)["sata.0"]
	name2 := s2.SnapshotName()
	s2.Close()
	atMost(t, f, 2, "after pass 2")

	f.writeDisk(2, 0, []byte("cutover"))
	for i, at := range []time.Time{t0.Add(2 * time.Hour), t0.Add(3 * time.Hour)} {
		s := passAt(t, c, at, true)
		atMost(t, f, 3, "during the last pass")
		ext, err := diskByKey(t, s, "sata.0").ChangedSince(tok2)
		if err != nil || len(ext) != 1 || ext[0].Offset != 0 {
			t.Fatalf("attempt %d: %v, %v", i+1, ext, err)
		}
		s.Close()
		if n := f.snapNames(); len(n) != 1 || n[0] != name2 {
			t.Fatalf("after attempt %d: %v; want only %s", i+1, n, name2)
		}
	}
	if err := c.RemoveKept(context.Background(), legacyUUID, crtOwner); err != nil {
		t.Fatal(err)
	}
	if f.snapCount() != 0 {
		t.Fatalf("after RemoveKept: %v", f.snapNames())
	}
}

// Passes that never ask (no memo, or the destination changed) still keep
// no more than two snapshots between passes.
func TestChangedRegionsBoundWithoutQuestions(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	var last string
	for i := 0; i < 5; i++ {
		s := passAt(t, c, t0.Add(time.Duration(i)*time.Hour), false)
		if i > 0 && s.KeptSnapshot() != last {
			t.Fatalf("pass %d: newest kept %q, want %q", i+1, s.KeptSnapshot(), last)
		}
		atMost(t, f, 3, "during a pass")
		last = s.SnapshotName()
		s.Close()
		atMost(t, f, 2, "after a pass")
	}
}

// Paged answers give the same regions as one answer.
func TestChangedRegionsPaging(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["scsi.0"]
	s1.Close()
	for _, off := range []int{0, 2<<20 - 10, 7 << 20, 12 << 20} {
		f.writeDisk(1, off, []byte("0123456789abcdefghij"))
	}
	f.crtPage = 1 << 20
	s2 := passAt(t, c, t0.Add(time.Hour), true)
	defer s2.Close()
	ext, err := diskByKey(t, s2, "scsi.0").ChangedSince(tok)
	if err != nil {
		t.Fatal(err)
	}
	// The write across 2 MiB comes as two regions on two pages, joined.
	want := []transfer.Extent{{Offset: 0, Length: 64 << 10}, {Offset: 2<<20 - 64<<10, Length: 128 << 10}, {Offset: 7 << 20, Length: 64 << 10}, {Offset: 12 << 20, Length: 4096}}
	if !reflect.DeepEqual(ext, want) {
		t.Fatalf("changed %v, want %v", ext, want)
	}
	f.mu.Lock()
	calls := f.crtCalls
	f.mu.Unlock()
	if calls != 13 {
		t.Fatalf("%d calls for a 12 MiB + 4 KiB disk in 1 MiB pages", calls)
	}
}

// Every way the answer can be unusable is an error (the whole disk is
// compared), never a short list.
func TestChangedRegionsFallbacks(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["scsi.0"]
	s1.Close()
	f.writeDisk(1, 3<<20, []byte("changed"))
	s2 := passAt(t, c, t0.Add(time.Hour), false)
	defer s2.Close()
	c.crt.patience = 50 * time.Millisecond
	d := diskByKey(t, s2, "scsi.0")
	path := v3Base + "/data/changed_regions"

	check := func(name, want string, setup func(), undo func()) {
		t.Helper()
		setup()
		ext, err := d.ChangedSince(tok)
		undo()
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, %v; want an error with %q", name, ext, err, want)
		}
	}
	none := func() {}
	check("server error", "HTTP 500", func() { f.failNext("POST", path, 500, 100, `{"message":"boom"}`) },
		func() { f.failNext("POST", path, 500, 0, "") })
	check("no such call", "no changed-regions call", func() { f.failNext("POST", path, 404, 1, `{"message":"not found"}`) }, none)
	set := func(e func(map[string]interface{})) func() {
		return func() { f.mu.Lock(); f.crtEdit = e; f.mu.Unlock() }
	}
	clear := set(nil)
	check("wrong file size", "file_size", set(func(a map[string]interface{}) { a["file_size"] = 1 << 30 }), clear)
	check("no progress", "do not add up", set(func(a map[string]interface{}) { a["next_offset"] = 0 }), clear)
	check("overlap", "does not fit", set(func(a map[string]interface{}) {
		a["region_list"] = []map[string]interface{}{{"offset": 0, "length": 4096, "region_type": "REGULAR"}, {"offset": 0, "length": 4096, "region_type": "REGULAR"}}
	}), clear)
	check("beyond the end", "does not fit", set(func(a map[string]interface{}) {
		a["region_list"] = []map[string]interface{}{{"offset": 12 << 20, "length": 1 << 20, "region_type": "REGULAR"}}
	}), clear)
	check("unknown type", "unknown region type", set(func(a map[string]interface{}) {
		a["region_list"] = []map[string]interface{}{{"offset": 0, "length": 4096, "region_type": "SPARSE"}}
	}), clear)
	if _, err := d.ChangedSince("garbage"); err == nil || !strings.Contains(err.Error(), "not one of this reader's") {
		t.Fatalf("garbage token: %v", err)
	}
	// Still usable after all that.
	if ext, err := d.ChangedSince(tok); err != nil || len(ext) != 1 {
		t.Fatalf("after the failures: %v, %v", ext, err)
	}
	bad := strings.Replace(tok, "size=12587008", "size=12582912", 1)
	if _, err := d.ChangedSince(bad); err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("size: %v", err)
	}
	// The kept snapshot removed by hand meanwhile.
	f.mu.Lock()
	for id, sn := range f.snaps {
		if sn.name == s2.KeptSnapshot() {
			delete(f.snaps, id)
		}
	}
	f.mu.Unlock()
	if _, err := d.ChangedSince(tok); err == nil || !strings.Contains(err.Error(), "gone from the cluster") {
		t.Fatalf("removed snapshot: %v", err)
	}
}

// The 404 of an older Prism is recognisable.
func TestChangedRegionsUnsupported(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["sata.0"]
	s1.Close()
	s2 := passAt(t, c, t0.Add(time.Hour), true)
	defer s2.Close()
	f.failNext("POST", v3Base+"/data/changed_regions", 404, 1, `{"state":"ERROR","code":404,"message_list":[{"message":"no such call"}]}`)
	if _, err := diskByKey(t, s2, "sata.0").ChangedSince(tok); !errors.Is(err, ErrNoChangedRegions) {
		t.Fatalf("%v", err)
	}
}

// A disk that grew between passes: the token does not fit.
func TestChangedRegionsSizeChange(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["sata.0"]
	s1.Close()
	f.mu.Lock()
	d := f.vms[legacyUUID].disks[2]
	d.data = append(d.data, make([]byte, 1<<20)...)
	f.mu.Unlock()
	s2 := passAt(t, c, t0.Add(time.Hour), true)
	defer s2.Close()
	if _, err := diskByKey(t, s2, "sata.0").ChangedSince(tok); err == nil || !strings.Contains(err.Error(), "size changed") {
		t.Fatalf("%v", err)
	}
}

// The kept snapshot removed between passes: nothing to compare with.
func TestChangedRegionsKeptSnapshotMissing(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["sata.0"]
	s1.Close()
	f.mu.Lock()
	f.snaps = map[string]*fSnap{}
	f.mu.Unlock()
	s2 := passAt(t, c, t0.Add(time.Hour), false)
	if _, err := diskByKey(t, s2, "sata.0").ChangedSince(tok); err == nil || !strings.Contains(err.Error(), "not on the cluster any more") {
		t.Fatalf("%v", err)
	}
	s2.Close()
	if f.snapCount() != 1 {
		t.Fatalf("%v", f.snapNames())
	}
}

// A pass whose Open fails keeps the snapshots of earlier passes (still the
// ones the next pass may compare with) and leaves nothing of its own;
// snapshots of the same manager beyond two are removed at Open.
func TestChangedRegionsFailedOpenKeepsPrevious(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s1 := passAt(t, c, t0, false)
	tok := tokens(t, s1)["sata.0"]
	name1 := s1.SnapshotName()
	s1.Close()
	// Two older leftovers of the same manager: the oldest goes at the next
	// Open, the newer one stays with pass 1's (two kept).
	old := NamePrefix(legacyUUID) + "m" + crtOwner + "-20250101T000000Z"
	older := NamePrefix(legacyUUID) + "m" + crtOwner + "-20240101T000000Z"
	f.mu.Lock()
	f.snaps["s-old"] = &fSnap{uuid: "s-old", name: old, vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.snaps["s-older"] = &fSnap{uuid: "s-older", name: older, vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.imageTaskFail = "no space"
	f.mu.Unlock()
	if _, err := c.Open(legacyUUID, Options{Owner: crtOwner, TrackChanges: true, Now: func() time.Time { return t0.Add(time.Hour) }}); err == nil {
		t.Fatal("open should fail")
	}
	if n := f.snapNames(); len(n) != 2 || !hasAll(n, name1, old) || f.imageCount() != 0 {
		t.Fatalf("after a failed open: %v, %d images; want %s and %s", n, f.imageCount(), name1, old)
	}
	f.mu.Lock()
	f.imageTaskFail = ""
	f.mu.Unlock()
	s3 := passAt(t, c, t0.Add(2*time.Hour), true)
	if _, err := diskByKey(t, s3, "sata.0").ChangedSince(tok); err != nil {
		t.Fatal(err)
	}
	s3.Close()
	if n := f.snapNames(); len(n) != 1 || n[0] != name1 {
		t.Fatalf("after the last pass: %v; want only %s", n, name1)
	}
}

// Without TrackChanges nothing is kept and no token is given; RemoveKept
// removes what a tracked pass kept.
func TestChangedRegionsOffAndRemoveKept(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{Owner: crtOwner})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range s.Disks {
		if tok := d.(*Disk).ChangeToken(); tok != "" {
			t.Fatalf("token %q without tracking", tok)
		}
		if _, err := d.(*Disk).ChangedSince("nutanix-crt1 snap=x disk=scsi.0 size=1"); err == nil {
			t.Fatal("changed regions answered without tracking")
		}
	}
	s.Close()
	if f.snapCount() != 0 {
		t.Fatalf("%v", f.snapNames())
	}
	s1 := passAt(t, c, t0, false)
	s1.Close()
	if f.snapCount() != 1 {
		t.Fatalf("%v", f.snapNames())
	}
	// Another manager's kept snapshot is not this one's to remove.
	f.mu.Lock()
	f.snaps["s-b"] = &fSnap{uuid: "s-b", name: NamePrefix(legacyUUID) + "mbbbb2222-20250101T000000Z", vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.mu.Unlock()
	var om *OtherManagerError
	if err := c.RemoveKept(context.Background(), legacyUUID, crtOwner); !errors.As(err, &om) {
		t.Fatalf("%v", err)
	}
	f.mu.Lock()
	delete(f.snaps, "s-b")
	f.mu.Unlock()
	if err := c.RemoveKept(context.Background(), legacyUUID, crtOwner); err != nil {
		t.Fatal(err)
	}
	if f.snapCount() != 0 {
		t.Fatalf("%v", f.snapNames())
	}
}
