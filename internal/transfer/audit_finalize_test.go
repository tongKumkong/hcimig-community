package transfer

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// Audit (data path): the guest adaptation writes to the destination disks
// behind the receiver's block table. When it fails, the manager says "data
// is complete but adapting the guest failed; ... run cutover again", and the
// next pass reaches the same receiver (same run, same table). The table still
// holds the hashes of what the copy wrote, not of what the adaptation left,
// so the blocks the failed adaptation changed are taken as equal to the
// source and never sent again: the next pass (non-final, or the final one
// before the second adaptation) says "nothing changed" over a destination
// that differs from the source.
func TestAuditFailedFinalizeLeavesItsWritesBehindTheTable(t *testing.T) {
	for _, final := range []bool{false, true} {
		name := "then-sync"
		if final {
			name = "then-final"
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			const bs = 64 << 10
			const size = 8 << 20
			src := mkImage(t, dir, "s.img", size, 31)
			dst := filepath.Join(dir, "t.img")
			td, err := OpenImageTarget(dst, size)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { td.Close() })
			adapted := []byte("registry hive adapted for the new hardware, then the adaptation failed")
			calls := 0
			var before []byte // what the destination held when the second adaptation started
			r := &Receiver{Disks: []TargetDisk{td}}
			r.Finalize = func(m *inventory.Machine, targets []TargetInfo, opts map[string]string) (string, error) {
				calls++
				if calls == 1 {
					// Writes through the file system (another handle), then fails.
					f, _ := os.OpenFile(dst, os.O_RDWR, 0)
					f.WriteAt(adapted, 3*bs+100)
					f.Close()
					return "partly adapted", errors.New("driver injection failed")
				}
				before, _ = os.ReadFile(dst)
				return "adapted", nil
			}
			o := SendOptions{BlockSize: bs, Workers: 4}
			passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o)
			o.Final = true
			res, fin := passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o)
			if fin || res.FinalizeOK {
				t.Fatal("the first adaptation must fail")
			}
			// The operator runs the cutover again (or the copies go on first).
			o.Final = final
			res, _ = passDisks(t, r, []SourceDisk{mustOpen(t, src)}, o)
			a, _ := os.ReadFile(src)
			b := before
			if !final {
				b, _ = os.ReadFile(dst)
			}
			if !bytes.Equal(a, b[:size]) {
				t.Fatalf("after a pass that ended well (sent %d blocks), the destination still holds what the failed adaptation wrote; the source does not",
					res.Disks[0].SentBlocks)
			}
		})
	}
}

func mustOpen(t *testing.T, p string) SourceDisk {
	t.Helper()
	d, err := OpenImage(p, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}
