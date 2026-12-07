package vmware

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"hcimig/internal/transfer"
)

// Audit (data path): VMware's list of unused disk areas (CBT, changeId "*")
// is wrong for one region of a disk: it calls 1 MiB that holds data unused.
// This is the situation the "skip unused" option guards against with its
// check reads, and that the agent answers by running the same pass again at
// once with SendOptions.AuditAlloc ("read the whole disk"), on the same open
// snapshot session (cmd/hcimig/agent.go sendWithRetryCtl).
//
// The read-ahead of Disk (chunkFor) fills a chunk in which the list sees
// nothing allocated with zeros, without asking the server. So with read-ahead
// on (the product default):
//   - the "read the whole disk" retry still gets zeros for that region, and
//   - the check reads of the first pass, made while a run is going, also get
//     zeros and do not catch the list.
//
// Either way the destination ends with zeros where the source holds data,
// and the pass ends without an error.
func TestAuditWrongUnusedListWithReadAhead(t *testing.T) {
	for _, audit := range []bool{false, true} {
		t.Run(fmt.Sprintf("auditAlloc=%v", audit), func(t *testing.T) {
			readAhead = true
			old := raSize
			raSize = 256 << 10
			defer func() { readAhead, raSize = false, old }()

			f := newFake(t)
			vm, data := f.webVM("vm-1", "poweredOn")
			vm.cbt = true
			f.cbtChunk = 1 << 20
			src := map[string][]byte{"Hard disk 1": data[0], "Hard disk 2": data[1], "Hard disk 3": data[2]}
			keys := map[int]string{2000: "Hard disk 1", 2001: "Hard disk 2", 16000: "Hard disk 3"}
			for k, n := range keys {
				f.cbtAreas[k] = extentsOf(src[n])
			}
			// The wrong list: Hard disk 1's second MiB is called unused.
			var wrong []transfer.Extent
			for _, e := range f.cbtAreas[2000] {
				if e.Offset >= 1<<20 && e.Offset < 2<<20 {
					continue
				}
				wrong = append(wrong, e)
			}
			f.cbtAreas[2000] = wrong
			if transfer.IsZero(data[0][1<<20 : 2<<20]) {
				t.Fatal("test data: the region must hold data")
			}

			c := connect(t, f)
			s, err := c.Open("vm-1", Options{SkipUnused: true})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			dir := t.TempDir()
			var targets []transfer.TargetDisk
			var paths []string
			for i, d := range s.Disks {
				p := filepath.Join(dir, fmt.Sprintf("t%d.img", i))
				td, err := transfer.OpenImageTarget(p, d.Info().Size)
				if err != nil {
					t.Fatal(err)
				}
				defer td.Close()
				targets = append(targets, td)
				paths = append(paths, p)
			}
			snd, rcv, err := pair(t, "secret", "secret")
			if err != nil {
				t.Fatal(err)
			}
			r := &transfer.Receiver{Disks: targets}
			var wg sync.WaitGroup
			var rerr error
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer rcv.Close()
				_, rerr = r.Serve(rcv)
			}()
			res, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: 64 << 10, Workers: 4, AuditAlloc: audit})
			snd.Close()
			wg.Wait()
			if err != nil {
				if !audit && transfer.IsAllocWrong(err) {
					return // caught: the agent then retries with AuditAlloc (the other subtest)
				}
				t.Fatalf("send: %v, receive: %v", err, rerr)
			}
			for i, d := range s.Disks {
				got, _ := os.ReadFile(paths[i])
				want := src[d.Info().Name]
				if !bytes.Equal(got[:len(want)], want) {
					first := -1
					for k := range want {
						if got[k] != want[k] {
							first = k
							break
						}
					}
					t.Errorf("disk %d (%s) differs from the source after a pass that ended well (first difference at %d; stats %+v)",
						i, d.Info().Name, first, res.Disks[i])
				}
			}
		})
	}
}
