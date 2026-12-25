package nutanix

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
)

func (f *fake) vmSnapCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.pdst().vmSnaps)
}

// A VM in the customer's domain with other VMs, and one that the cluster does
// not put into hcimig's domain (a policy protects it): each copy takes a
// snapshot of this VM alone, reads only what changed since the last one also
// after the reader was started anew, and asks nothing of the domain. The final
// copy and RemoveKept leave none.
func TestVMAloneSnapshots(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy bool
	}{{"in a domain with others", false}, {"under a policy", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var (
				f    *fake
				c    *Client
				dial func(context.Context, string) (net.Conn, error)
				pass = existingPass
			)
			if tc.policy {
				f, c, dial = pdFake(t)
				f.set(func() { f.pdst().refuse = "protect" })
				pass = pdPass
			} else {
				f, c, dial, _ = existingFake(t)
			}
			f.set(func() { f.pdst().vmSnapOn = true })
			tok := map[string]string{}
			copyOnce := func(final bool, changed int) {
				t.Helper()
				s := pass(t, c, dial, final)
				if !s.pdRoute || !s.vmAlone || !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "read from a snapshot of this VM alone") {
					t.Fatalf("notes: %v", s.Machine.Notes)
				}
				n := 0
				for _, sd := range s.Disks {
					d := sd.(*Disk)
					if tok[d.key] == "" {
						if !bytes.Equal(readAll(t, d), diskData(f.vms[legacyUUID], d.info.Name)) {
							t.Fatalf("disk %s differs", d.key)
						}
					} else {
						ext, err := d.ChangedSince(tok[d.key])
						if err != nil {
							t.Fatalf("disk %s: %v", d.key, err)
						}
						n += len(ext)
					}
					tok[d.key] = d.ChangeToken()
				}
				if n != changed {
					t.Fatalf("%d regions named, want %d", n, changed)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			copyOnce(false, 0)
			f.writeDisk(1, 1<<20, []byte("written"))
			c = connectT(t, f, nil) // a new process
			copyOnce(false, 1)
			for i := 0; i < 3; i++ {
				copyOnce(false, 0)
			}
			if n := f.vmSnapCount(); n > maxKept {
				t.Fatalf("%d snapshots kept, want at most %d", n, maxKept)
			}
			f.writeDisk(1, 3<<20, []byte("the last"))
			copyOnce(true, 1)
			if err := c.RemoveKept(context.Background(), legacyUUID, pdOwner); err != nil {
				t.Fatal(err)
			}
			if n := f.vmSnapCount(); n != 0 {
				t.Fatalf("%d snapshots left behind", n)
			}
			f.mu.Lock()
			calls := strings.Join(f.calls, "\n")
			f.mu.Unlock()
			if strings.Contains(calls, "/oob_schedules") {
				t.Fatalf("a snapshot of a whole domain was taken:\n%s", calls)
			}
			if bad := changesDomain(f); !tc.policy && len(bad) > 0 {
				t.Fatalf("calls that change the customer's domain: %v", bad)
			}
			if d := f.pdInfo(); tc.policy && len(d) != 0 {
				t.Fatalf("domains left behind: %v", d)
			}
			checkClean(t, f)
		})
	}
}

// An answer that names files of two snapshots for a disk (the one before it as
// well, say) does not tell which is this one's: neither is taken for it.
func TestVMAloneTwoFilesForOneDisk(t *testing.T) {
	raw := `{"metadata": {"uuid": "s2"}, "status": {"state": "COMPLETE", "resources": {"snapshot_file_list": [
		{"file_path": "/c/.acropolis/vmdisk/d1", "snapshot_file_path": "/c/.snapshot/20/2/.acropolis/vmdisk/d1", "before": "/c/.snapshot/10/1/.acropolis/vmdisk/d1"},
		{"file_path": "/c/.acropolis/vmdisk/d2", "snapshot_file_path": "/c/.snapshot/20/2/.acropolis/vmdisk/d2"}]}}}`
	sn, err := parseVMSnap(json.RawMessage(raw))
	if err != nil || sn.files["d1"] != "" || sn.files["d2"] != "/c/.snapshot/20/2/.acropolis/vmdisk/d2" {
		t.Fatalf("%v %v", sn, err)
	}
}

// A cluster whose answer does not name the disks' files is asked once; its
// snapshot goes and the domain's is used, as on a cluster without the call.
func TestVMAloneAnswerWithoutFiles(t *testing.T) {
	f, c, dial, _ := existingFake(t)
	f.set(func() { f.pdst().vmSnapOn, f.pdst().vmSnapOdd = true, true })
	for i := 0; i < 2; i++ {
		s := existingPass(t, c, dial, false)
		if !s.pdRoute || s.vmAlone {
			t.Fatalf("not read through the domain: %v", s.Machine.Notes)
		}
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.count(http.MethodPost + " " + v3Base + "/vm_snapshots"); n != 1 || f.vmSnapCount() != 0 {
		t.Fatalf("asked %d times, %d snapshots left", n, f.vmSnapCount())
	}
}
