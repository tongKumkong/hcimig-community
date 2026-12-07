package transfer

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/inventory"
)

// A final pass that cannot read part of the source refuses the cutover:
// no adaptation, a plain sentence with the amount and where. With the
// operator's choice (AcceptUnreadable) it goes on with zeros there.
func TestFinalPassWithUnreadableRangesIsRefused(t *testing.T) {
	dir := t.TempDir()
	const size = 4 << 20
	src := mkImage(t, dir, "s.img", size, 5)
	td, err := OpenImageTarget(filepath.Join(dir, "t.img"), size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	adapted := 0
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		adapted++
		return "adapted", nil
	}}
	bad := func() SourceDisk { return &badDisk{FileDisk: mustOpen(t, src).(*FileDisk), badAt: 3<<20 + 100} }
	send := func(o SendOptions) (*SendResult, error) {
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer rcv.Close()
			r.Serve(rcv) // ends with an error when the sender refuses
		}()
		res, err := Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, []SourceDisk{bad()}, o)
		snd.Close()
		wg.Wait()
		return res, err
	}
	res, err := send(SendOptions{BlockSize: 1 << 20, Final: true, FinalID: "u1"})
	if !IsUnreadable(err) || adapted != 0 || res == nil || res.FinalizeOK {
		t.Fatalf("refusal: err=%v adapted=%d", err, adapted)
	}
	if !strings.Contains(err.Error(), "4 KiB of the source could not be read (disk 0 at") {
		t.Fatalf("sentence: %v", err)
	}
	res, err = send(SendOptions{BlockSize: 1 << 20, Final: true, FinalID: "u2", AcceptUnreadable: true})
	if err != nil || adapted != 1 || !res.FinalizeOK {
		t.Fatalf("accepted: err=%v adapted=%d", err, adapted)
	}
}
