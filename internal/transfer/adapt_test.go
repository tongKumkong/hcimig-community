package transfer

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// Adapt runs the guest adaptation on the disks as they are (a test copy
// of a new VM): no copy, the machine and options as given, the result in
// the status as after a final pass.
func TestAdaptWithoutACopy(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, size int64) *FileDisk {
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(size); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return &FileDisk{F: f, DiskInfo: inventory.Disk{Name: name, Size: size}}
	}
	big, small := mk("vdb", 8<<20), mk("vda", 4<<20)
	mach := &inventory.Machine{Hostname: "erp-01", OS: "Debian GNU/Linux 12", Firmware: "uefi",
		Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 4 << 20}, {Index: 1, Name: "sdb", Size: 8 << 20}}}
	var gotM *inventory.Machine
	var gotT []TargetInfo
	var gotO map[string]string
	fail := false
	r := &Receiver{Disks: []TargetDisk{small, big}, FinalizeT: func(_ *trace.Logger, m *inventory.Machine, tg []TargetInfo, o map[string]string) (string, error) {
		gotM, gotT, gotO = m, tg, o
		if fail {
			return "[finalize] no system found\n", errors.New("exit status 1")
		}
		return "[finalize] RESULT virtio=yes\n", nil
	}}
	flushed := 0
	r.BeforeDone = func(*trace.Logger) { flushed++ }
	tl := trace.New(trace.Options{Node: "t", Role: "receiver"})

	ok, log, err := r.Adapt(tl, mach, map[string]string{"restore_ip": "0"})
	if err != nil || !ok || !strings.Contains(log, "virtio=yes") {
		t.Fatalf("adapt: ok %v, log %q, err %v", ok, log, err)
	}
	if gotM != mach || gotO["restore_ip"] != "0" || len(gotT) != 2 || gotT[0].Size != 4<<20 || gotT[1].Size != 8<<20 {
		t.Fatalf("the adaptation got machine %v, targets %+v, options %v", gotM, gotT, gotO)
	}
	if st := r.Status(); st.Phase != "finalized" || !st.Finalized || !strings.Contains(st.Log, "virtio=yes") || st.Machine != mach || flushed != 1 {
		t.Fatalf("status %+v (flushed %d)", st, flushed)
	}

	// It pairs the source's cards with the new VM's by their order: a card
	// the new VM has none for is not among them.
	two := *mach
	two.NICs = []inventory.NIC{{Name: "eno1", MAC: "02:00:00:00:00:01"}, {Name: "eno2", MAC: "02:00:00:00:00:02"}}
	if ok, _, err := r.Adapt(tl, &two, map[string]string{OptCardsLeft: `["02:00:00:00:00:01 eno1"]`}); err != nil || !ok || len(gotM.NICs) != 1 || gotM.NICs[0].Name != "eno2" || len(two.NICs) != 2 {
		t.Fatalf("a card left out: ok %v, err %v, cards %+v of %+v", ok, err, gotM.NICs, two.NICs)
	}

	// A failed adaptation is the status' failure, with its log.
	fail = true
	ok, log, err = r.Adapt(tl, mach, nil)
	if err != nil || ok || !strings.Contains(log, "FINALIZE FAILED: exit status 1") {
		t.Fatalf("failed adapt: ok %v, log %q, err %v", ok, log, err)
	}
	if st := r.Status(); st.Phase != "failed" || st.Finalized || !strings.Contains(st.Log, "no system found") {
		t.Fatalf("status after a failure: %+v", st)
	}

	// Disks that cannot be the copied machine's: refused, nothing run.
	gotM = nil
	huge := &inventory.Machine{Disks: []inventory.Disk{{Index: 0, Name: "sda", Size: 64 << 20}}}
	if _, _, err := r.Adapt(tl, huge, nil); err == nil || gotM != nil {
		t.Fatalf("disks too small: err %v, adaptation run %v", err, gotM != nil)
	}
	if _, _, err := r.Adapt(tl, nil, nil); err == nil {
		t.Fatal("no machine was accepted")
	}
}
