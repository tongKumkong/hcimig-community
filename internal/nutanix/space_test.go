package nutanix

import (
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"hcimig/internal/spaceguard"
)

// room sets the numbers of the container that holds the VM's disks.
func (f *fake) room(capacity, free int64) {
	f.set(func() {
		f.containers[0]["usage_stats"] = map[string]interface{}{"storage.user_capacity_bytes": strconv.FormatInt(capacity, 10), "storage.user_free_bytes": strconv.FormatInt(free, 10)}
	})
}

// A container near the mark where the cluster takes no writes any more: no
// snapshot is taken, and those kept for the VM go, unless only the growth of
// this copy would not fit. With room, and for a VM that is off, the copy goes
// on; while it holds its snapshot the numbers are read again.
func TestContainerShortOfSpace(t *testing.T) {
	const gib = int64(1) << 30
	f, c, dial := pdFake(t)
	var cfg spaceguard.Config
	open := func() (*Session, error) {
		return c.Open(legacyUUID, Options{Owner: pdOwner, ProtectionDomain: PDAuto, ISCSIDial: dial, Space: &cfg, TaskTimeout: time.Minute})
	}
	f.room(1000*gib, 101*gib)
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	f.room(1000*gib, 90*gib)
	if l, err := s.Space(); err != nil || len(l) != 1 || l[0].Free != 90*gib || l[0].ReadOnly != 50*gib {
		t.Fatalf("while the snapshot is held: %+v, %v", l, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Space(); l != nil || err != nil {
		t.Fatalf("after the copy: %v, %v", l, err)
	}
	var low *spaceguard.LowError
	f.room(1000*gib, 101*gib)
	cfg.Need = 5 * gib
	if _, err = open(); !errors.As(err, &low) || low.Floor != 105*gib || len(f.pdInfo()) != 1 {
		t.Fatalf("no room for the growth of this copy: %v, kept %v", err, f.pdInfo())
	}
	f.room(1000*gib, 90*gib)
	cfg.Need = 0
	_, err = open()
	if !errors.As(err, &low) || low.Floor != 100*gib || !spaceguard.IsShort(err.Error()) {
		t.Fatalf("not refused: %v", err)
	}
	if d := f.pdInfo(); len(d) != 0 {
		t.Fatalf("snapshots still kept on a cluster that is short of space: %v", d)
	}
	f.set(func() { f.vms[legacyUUID].power = "off" })
	if s, err = open(); err != nil {
		t.Fatalf("a VM that is off: %v", err)
	}
	s.Close()
	checkClean(t, f)
}

// Free space and size come from one kind of number, and a container that does
// not give both is not judged: no number is not "nothing free".
func TestContainerNumbers(t *testing.T) {
	for _, tc := range []struct {
		stats          string
		free, capacity int64
	}{
		{`{"storage.user_free_bytes":"40","storage.user_capacity_bytes":"100","storage.free_bytes":"80","storage.capacity_bytes":"200"}`, 40, 100},
		{`{"storage.user_free_bytes":"40","storage.user_usage_bytes":"60"}`, 40, 100},
		{`{"storage.user_free_bytes":"40","storage.free_bytes":"80","storage.capacity_bytes":"200"}`, 80, 200},
		{`{"storage.user_free_bytes":"0","storage.user_capacity_bytes":"100"}`, 0, 100},
		{`{"storage.user_free_bytes":"-1","storage.user_capacity_bytes":"100"}`, 0, 0},
		{`{"storage.user_capacity_bytes":"100"}`, 0, 0},
		{`{"storage.user_free_bytes":"40"}`, 0, 0},
		{`{}`, 0, 0},
	} {
		var d containerDTO
		if err := json.Unmarshal([]byte(tc.stats), &d.UsageStats); err != nil {
			t.Fatal(err)
		}
		s := d.store()
		if s.Free != tc.free || s.Capacity != tc.capacity || s.ReadOnly != tc.capacity/100*5 {
			t.Errorf("%s: %+v", tc.stats, s)
		}
	}
}
