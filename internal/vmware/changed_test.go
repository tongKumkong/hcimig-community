package vmware

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/transfer"
)

// A running VM with changed-block tracking: the first pass reads the disks,
// every later pass asks VMware what was written since the pass before and
// reads only that (and the check blocks). This is what keeps the cutover
// short whatever the size of the disks. When VMware cannot answer (tracking
// was reset), everything is compared as before.
func TestRunningVMIsReadOnlyWhereItWasWritten(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	for _, d := range vm.disks {
		f.cbtAreas[d.key] = []transfer.Extent{{Offset: 0, Length: d.capacity}}
	}
	const key1 = 2000 // "Hard disk 1" holds data[0]
	f.cbtSince = map[string]map[int][]transfer.Extent{}
	c := connect(t, f)
	dir := t.TempDir()
	var targets []transfer.TargetDisk
	var paths []string
	r := &transfer.Receiver{}
	var memo *transfer.PassMemo
	const bs = 64 << 10

	pass := func() (*transfer.SendResult, []string) {
		t.Helper()
		s, err := c.Open("vm-1", Options{EnableCBT: true})
		if err != nil {
			t.Fatal(err)
		}
		if targets == nil {
			for i, d := range s.Disks {
				p := filepath.Join(dir, fmt.Sprintf("t%d.img", i))
				td, err := transfer.OpenImageTarget(p, d.Info().Size)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { td.Close() })
				targets = append(targets, td)
				paths = append(paths, p)
			}
			r.Disks = targets
		}
		var ids []string
		for _, d := range s.Disks {
			ids = append(ids, d.(*Disk).ChangeToken())
		}
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var rerr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer rcv.Close()
			_, rerr = r.Serve(rcv)
		}()
		res, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: bs, Workers: 4, Last: memo})
		snd.Close()
		wg.Wait()
		if cerr := s.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if err != nil || rerr != nil {
			t.Fatalf("send: %v, receive: %v", err, rerr)
		}
		memo = res.Memo
		return res, ids
	}
	identical := func() {
		t.Helper()
		// The session orders the disks boot disk first; compare by size.
		for i, p := range paths {
			found := false
			for _, src := range data {
				if int64(len(src)) == targets[i].Size() {
					got, err := os.ReadFile(p)
					if err != nil || !bytes.Equal(got, src) {
						t.Fatalf("%s differs from its source disk (%v)", p, err)
					}
					found = true
				}
			}
			if !found {
				t.Fatalf("no source disk of the size of %s", p)
			}
		}
	}

	// 1. First pass: everything is read.
	res, ids := pass()
	identical()
	for _, d := range res.Disks {
		if d.NotRead != 0 {
			t.Fatalf("first pass skipped blocks: %+v", d)
		}
	}
	if memo == nil || len(memo.Changes) != len(ids) || memo.Changes[0] == "" || !strings.HasPrefix(memo.Changes[0], "52 aa/") {
		t.Fatalf("the first pass did not keep the change ids: %+v", memo)
	}
	first := ids[0]

	// 2. The guest writes in two places of the first disk; VMware reports
	// them. Only those blocks and the check blocks are read.
	copy(data[0][5*bs+100:], "written by the guest")
	copy(data[0][20*bs-2:], "across two blocks")
	f.cbtSince[first] = map[int][]transfer.Extent{key1: {{Offset: 5 * bs, Length: bs}, {Offset: 19 * bs, Length: 2 * bs}}}
	gets := f.count("GET")
	res, ids = pass()
	identical()
	var written, sent, notRead int64
	for _, d := range res.Disks {
		written, sent, notRead = written+d.Written, sent+d.SentBlocks, notRead+d.NotRead
	}
	if written != 3 || sent != 3 {
		t.Fatalf("second pass: %d blocks reported written, %d sent; want 3 and 3: %+v", written, sent, res.Disks)
	}
	if res.SourceUnchanged {
		t.Fatal("a pass that sent blocks is not 'unchanged'")
	}
	t.Logf("second pass: %d ranged requests, %d blocks not read", f.count("GET")-gets, notRead)
	second := ids[0]
	if second == first {
		t.Fatalf("the second pass read the same change id %q: the next question would be asked about the wrong state", second)
	}

	// 3. VMware no longer knows that change id (tracking was reset): the
	// whole VM is compared, and a write nobody reported still arrives.
	copy(data[0][40*bs:], "unreported")
	res, _ = pass()
	identical()
	for _, d := range res.Disks {
		if d.NotRead != 0 || d.Written != 0 {
			t.Fatalf("pass without an answer skipped blocks: %+v", d)
		}
	}
}
