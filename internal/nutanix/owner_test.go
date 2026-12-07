package nutanix

import (
	"errors"
	"strings"
	"testing"
)

// Another manager's snapshot of the VM stops the pass and is not removed;
// told to take over, the reader removes it; names without an id stay
// leftovers anyone removes.
func TestSnapshotsOfAnotherManager(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	theirs := NamePrefix(legacyUUID) + "maaaa1111-20250101T000000Z"
	f.mu.Lock()
	f.snaps["s-a"] = &fSnap{uuid: "s-a", name: theirs, vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.mu.Unlock()
	c := connectT(t, f, nil)
	_, err := c.Open(legacyUUID, Options{Owner: "bbbb2222"})
	var om *OtherManagerError
	if !errors.As(err, &om) || om.Owner != "aaaa1111" || !strings.Contains(err.Error(), "manager aaaa1111 is copying this VM") {
		t.Fatalf("%v", err)
	}
	f.mu.Lock()
	if f.snaps["s-a"] == nil {
		t.Fatal("the other manager's snapshot was removed")
	}
	f.mu.Unlock()
	s, err := c.Open(legacyUUID, Options{Owner: "bbbb2222", Adopt: []string{"aaaa1111"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s.SnapshotName(), "-mbbbb2222-") {
		t.Fatalf("name %q", s.SnapshotName())
	}
	f.mu.Lock()
	gone := f.snaps["s-a"] == nil
	f.mu.Unlock()
	if !gone {
		t.Fatal("taken over: the other manager's snapshot must go")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
}
