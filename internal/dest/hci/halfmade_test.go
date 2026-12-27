package hci

import (
	"errors"
	"strings"
	"testing"

	"hcimig/internal/dest"
)

// A VM whose creation failed half way is deleted only when HCI still lists
// its id under the name hcimig gave it: one that is gone is left alone,
// one with another name is refused.
func TestRemoveHalfMade(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	// What a creation that failed half way leaves: a VM under its id and name.
	f.mu.Lock()
	f.vms["1001"] = map[string]interface{}{"name": "erp-01-hci"}
	f.mu.Unlock()
	vm := &dest.VM{ID: "1001"}
	if gone, err := d.RemoveHalfMade(vm.ID, "somebody-elses-vm"); err == nil || gone || !strings.Contains(err.Error(), `is called "erp-01-hci", not "somebody-elses-vm"`) || len(f.vms) != 1 {
		t.Fatalf("another name: gone %v err %v vms %d", gone, err, len(f.vms))
	}
	if gone, err := d.RemoveHalfMade(vm.ID, "erp-01-hci"); err != nil || gone || len(f.vms) != 0 {
		t.Fatalf("its own: gone %v err %v vms %d", gone, err, len(f.vms))
	}
	if gone, err := d.RemoveHalfMade(vm.ID, "erp-01-hci"); err != nil || !gone {
		t.Fatalf("already gone: gone %v err %v", gone, err)
	}
	// Nothing was ever copied into it: deleted for good, not kept in the bin.
	f.mu.Lock()
	asked := strings.Join(f.deletes, "; ")
	f.mu.Unlock()
	if asked != "1001 diskremain=0" {
		t.Fatalf("delete calls: %q", asked)
	}
}

// A new VM a person has hcimig delete may hold a copy, and the choice can
// be a mistake: it goes to HCI's Recycle Bin, as HCI's own Delete button
// sends it, and the driver says where it is for the record.
func TestRemoveGoesToTheRecycleBin(t *testing.T) {
	f, u := newProbeFake(t)
	c, err := Login(u, "admin", probePass, "")
	if err != nil {
		t.Fatal(err)
	}
	d := &driver{p: map[string]string{"storage": "DS1", "network": "DefaultEdge"}, c: c}
	f.mu.Lock()
	f.vms["1002"] = map[string]interface{}{"name": "erp-02-hci"}
	f.mu.Unlock()
	if err := d.Remove(&dest.VM{ID: "1002", Name: "erp-02-hci"}); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	asked := strings.Join(f.deletes, "; ")
	f.mu.Unlock()
	if asked != "1002 diskremain=1" {
		t.Fatalf("delete calls: %q", asked)
	}
	// Somebody deleted it on HCI: that is said, and nothing is ordered.
	if err := d.Remove(&dest.VM{ID: "1003", Name: "erp-03-hci"}); !errors.Is(err, dest.ErrVMGone) {
		t.Fatalf("a VM that is not there: %v", err)
	}
	f.mu.Lock()
	asked = strings.Join(f.deletes, "; ")
	f.mu.Unlock()
	if asked != "1002 diskremain=1" {
		t.Fatalf("delete calls after that: %q", asked)
	}
	var rn dest.RemovalNoter = d
	if n := rn.RemovedNote(); !strings.Contains(n, "Recycle Bin") || !strings.Contains(n, "restored") || !strings.Contains(n, "space") {
		t.Fatalf("note: %q", n)
	}
}
