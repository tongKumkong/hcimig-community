package main

import (
	"path/filepath"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// recordedImage is a disk whose platform keeps a record of what is written: nothing was.
type recordedImage struct {
	*transfer.FileDisk
	each time.Duration
}

func (d *recordedImage) ChangeToken() string                            { return "now" }
func (d *recordedImage) ChangedSince(string) ([]transfer.Extent, error) { return nil, nil }
func (d *recordedImage) ReadAt(p []byte, off int64) (int, error) {
	time.Sleep(d.each)
	return d.FileDisk.ReadAt(p, off)
}

// The final copy of a VM that is off tests the record of its platform for two seconds,
// where the copy before had needed longer for all of the check blocks. While the VM runs
// nobody waits, and all of them are compared.
func TestAFinalCopyOfAVMThatIsOffIsShort(t *testing.T) {
	const size, blockKB, all = 32 << 20, 64, 256
	img := randImage(t, t.TempDir(), size)
	for job, off := range map[string]bool{"job-off": true, "job-on": false} {
		t.Run(job, func(t *testing.T) {
			const tok = "tok-short-0123456789a"
			addr := e2eReceiverThat(t, filepath.Join(t.TempDir(), "out.img"), size, job, tok, func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
				return "adapted", nil
			})
			isOff, each := false, time.Duration(0)
			src := &passSource{name: "db1", platform: "vmware", isOff: func() (bool, error) { return isOff, nil }}
			src.open = func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
				src.wasOff = isOff // as every reader through a platform does before it opens a disk
				d, err := transfer.OpenImage(img, 0)
				if err != nil {
					return nil, nil, nil, err
				}
				return &inventory.Machine{Hostname: "db1", Disks: []inventory.Disk{d.Info()}}, []transfer.SourceDisk{&recordedImage{d, each}}, d.Close, nil
			}
			pass := func(n int, final bool) int64 {
				a := agentFlags{blockKB: blockKB, workers: 1}
				o := a.sendOptions(nil)
				o.Final = final
				res, err := runPassCtl(tl().With(job, n), src, addr, job, tok, false, nil, o, 1, nil, newPassCtl(job, n))
				if err != nil {
					t.Fatal(err)
				}
				return res.Disks[0].Sampled
			}
			pass(1, false)
			each = 10 * time.Millisecond
			if n := pass(2, false); n != all {
				t.Fatalf("the copy before tested the record with %d blocks", n)
			}
			isOff, each = off, 0
			if n := pass(3, true); (n < all) != off || n < 16 {
				t.Errorf("the final copy compared %d of %d check blocks", n, all)
			}
		})
	}
}
