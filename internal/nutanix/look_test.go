package nutanix

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"hcimig/internal/platform"
)

// One look at which Prism does not list the volume groups: their disks keep the
// names that a person said stay behind.
func TestStayBehindWithoutTheList(t *testing.T) {
	f := newFake(t)
	vm := legacyVM()
	f.addVM(vm)
	f.vgs = []map[string]interface{}{{"uuid": "vg-1", "name": "sqldata", "attachment_list": []map[string]interface{}{{"vm_uuid": vm.uuid}},
		"disk_list": []map[string]interface{}{{"index": 0, "vmdisk_size_bytes": 1 << 30}, {"index": 1, "vmdisk_size_bytes": int64(2 << 30)}}}}
	c := connectT(t, f, nil)
	stay := func() string {
		m, err := c.Inventory(vm.uuid)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(m.StayBehind)
	}
	was := stay()
	if !strings.Contains(was, "sqldata disk 1") {
		t.Fatal(was)
	}
	f.failNext("GET", v2Base+"/volume_groups", 503, 100, "")
	if got := stay(); got != was {
		t.Errorf("without the list: %s, before: %s", got, was)
	}
}

// A reader that knows its VM's id asks for this VM alone, and while it waits a
// look costs one call: the lists of the cluster are read again when the VM's own
// description has changed, or after an hour.
func TestReaderAsksForItsOwnVM(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	for i := 0; i < 5; i++ {
		f.addVM(&fVM{uuid: fmt.Sprintf("00000000-0000-4000-8000-00000000000%d", i), name: "twin", power: "on"})
	}
	c := connectT(t, f, nil)
	ctx := context.Background()
	calls := func(do func()) (got []string) {
		f.set(func() { f.calls = nil })
		do()
		f.set(func() {
			for _, l := range f.calls {
				got = append(got, l[strings.LastIndex(l, "/")+1:])
			}
		})
		return got
	}
	for _, ref := range []string{legacyUUID, strings.ToUpper(legacyUUID), "web01"} {
		n := calls(func() {
			if v, err := c.FindVM(ctx, ref); err != nil || v.UUID != legacyUUID || v.Name != "web01" || v.PowerState != "ON" {
				t.Fatalf("%s: %+v, %v", ref, v, err)
			}
		})
		if len(n) != 1 || ref != "web01" && n[0] != legacyUUID {
			t.Fatalf("%s was looked for with %v", ref, n)
		}
	}
	if _, err := c.FindVM(ctx, "twin"); err == nil || !strings.Contains(err.Error(), "5 VMs are named") {
		t.Fatalf("a name that five have: %v", err)
	}
	var gone platform.NoVM
	if _, err := c.FindVM(ctx, "nobody"); !errors.As(err, &gone) || !strings.Contains(err.Error(), "no VM named") {
		t.Fatalf("%v", err)
	}
	// One that was deleted is asked for by its id, and not looked for in the list.
	if n := calls(func() { _, err := c.FindVM(ctx, "00000000-0000-4000-8000-0000000000ff"); errors.As(err, &gone) }); len(n) != 1 || !strings.Contains(string(gone), "no VM with the UUID") {
		t.Fatalf("%v, %q", n, gone)
	}
	look := func() int {
		return len(calls(func() {
			m, err := c.Look(ctx, legacyUUID)
			if err != nil || m.Hostname != "web01" || len(m.Disks) != 2 || m.Disks[0].Encrypted != "" {
				t.Fatalf("%+v, %v", m, err)
			}
			m.Disks[0].Encrypted = "bitlocker" // whoever got it writes to it
		}))
	}
	whole := look()
	if whole < 4 || look() != 1 || look() != 1 {
		t.Fatalf("the first look made %d calls, the next ones not one", whole)
	}
	f.set(func() { f.vms[legacyUUID].mem = 8192 })
	if n := look(); n != whole+1 || look() != 1 {
		t.Fatalf("%d calls after the VM was changed", n)
	}
	c.last.at = c.last.at.Add(-lookLists)
	if n := look(); n != whole {
		t.Fatalf("%d calls after a week", n)
	}
}
