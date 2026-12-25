package vmware

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// A VM whose virtual hardware is older than version 7 has no changed-block
// tracking: said up front, and the setting is not tried on it.
func TestOldHardwareVersionIsSaidUpFront(t *testing.T) {
	if hwVersion("vmx-04") != 4 || hwVersion("vmx-13") != 13 || hwVersion("") != 0 || hwVersion("vmx-x") != 0 {
		t.Fatal("hwVersion")
	}
	for _, c := range []struct {
		hwv   string
		asked int
		note  string
	}{
		{"vmx-04", 0, "virtual hardware is version 4"},
		{"vmx-07", 1, "changed-block tracking was enabled"},
		{"", 1, "changed-block tracking was enabled"},
	} {
		f := newFake(t)
		vm, _ := f.webVM("vm-1", "poweredOff")
		vm.hwv, vm.cbt = c.hwv, false
		s, err := connect(t, f).Open("vm-1", Options{EnableCBT: true})
		if err != nil {
			t.Fatal(c.hwv, err)
		}
		notes := strings.Join(s.Machine.Notes, "\n")
		s.Close()
		if vm.cbtAsked != c.asked || !strings.Contains(notes, c.note) || strings.Contains(notes, "could not enable") {
			t.Fatalf("%q: asked %d times, notes:\n%s", c.hwv, vm.cbtAsked, notes)
		}
	}
}

// The cutover that shuts the source down first: the last copy of the
// running VM left a change id, the VM is then powered off and read without
// a snapshot. Its own configuration has no change id (as on a real ESXi
// 6.5), and VMware is still asked what was written since the copy before:
// only that is read. The lab, release 143, compared 60 GiB with the source
// off. A second copy of the VM still off asks from the same point.
func TestPoweredOffVMIsAskedWhatWasWrittenSinceTheLastCopy(t *testing.T) {
	f := newFake(t)
	vm, data := f.webVM("vm-1", "poweredOn")
	vm.noOwnChangeID = true
	for _, d := range vm.disks {
		f.cbtAreas[d.key] = []transfer.Extent{{Offset: 0, Length: d.capacity}}
	}
	const key1 = 2000
	const bs = 64 << 10
	f.cbtSince = map[string]map[int][]transfer.Extent{}
	c := connect(t, f)
	dir := t.TempDir()
	var targets []transfer.TargetDisk
	var paths []string
	r := &transfer.Receiver{}
	var memo *transfer.PassMemo
	pass := func() *transfer.SendResult {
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
		return res
	}
	identical := func() {
		t.Helper()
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
	// Written: the blocks the platform named as written (0 when the whole
	// disk is compared instead).
	sums := func(res *transfer.SendResult) (written, sent int64) {
		for _, d := range res.Disks {
			written, sent = written+d.Written, sent+d.SentBlocks
		}
		return
	}

	// 1. The running VM, through a snapshot: everything read, a change id kept.
	pass()
	identical()
	if memo == nil || len(memo.Changes) == 0 || memo.Changes[0] == "" {
		t.Fatalf("the copy of the running VM kept no change id: %+v", memo)
	}
	first := memo.Changes[0]

	// 2. The guest writes, then the VM is shut down. No snapshot now.
	copy(data[0][7*bs+10:], "written before the shutdown")
	f.cbtSince[first] = map[int][]transfer.Extent{key1: {{Offset: 7 * bs, Length: bs}}}
	vm.power = "poweredOff"
	snaps := len(vm.snaps)
	res := pass()
	identical()
	if w, sent := sums(res); w != 1 || sent != 1 {
		t.Fatalf("the powered-off VM: %d block(s) named as written, %d sent; want 1 and 1 (the whole disk was compared?): %+v", w, sent, res.Disks)
	}
	if len(vm.snaps) != snaps {
		t.Fatal("a snapshot was taken of the powered-off VM")
	}
	if memo.Changes[0] != first {
		t.Fatalf("the point to ask from was not kept: %q, want %q", memo.Changes[0], first)
	}

	// 3. VMware cannot answer (tracking reset): the whole disk is compared,
	// and what nobody reported still arrives.
	delete(f.cbtSince, first)
	copy(data[0][30*bs:], "unreported")
	res = pass()
	identical()
	if w, sent := sums(res); w != 0 || sent != 1 {
		t.Fatalf("no answer from VMware: %d block(s) named as written, %d sent; want 0 and 1: %+v", w, sent, res.Disks)
	}
}

// The lab, release 144 (lane vmware, 2026-12-11 12:20): a pass that went on
// from a stopped one asked what was written since (2 MiB), and that answer
// became the plan of a pass comparing the whole disk: every read outside it
// was fetched alone, 8.5 MB/s instead of 60 to 100. The bare question leaves
// the plan alone; the pass's own question still sets it.
func TestAskingWhatWasWrittenDoesNotChangeHowThePassReads(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	for _, d := range vm.disks {
		f.cbtAreas[d.key] = []transfer.Extent{{Offset: 0, Length: d.capacity}}
	}
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{EnableCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	d := s.Disks[0].(*Disk)
	id, key := d.ChangeToken(), int(d.dev.Key)
	s.Close()
	if id == "" {
		t.Fatal("no change id after the first pass")
	}
	f.cbtSince = map[string]map[int][]transfer.Extent{id: {key: {{Offset: 0, Length: 1 << 20}}}}

	s, err = c.Open("vm-1", Options{EnableCBT: true})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d = s.Disks[0].(*Disk)
	ext, err := d.ChangedSince(id)
	if err != nil || len(ext) != 1 {
		t.Fatalf("asked: %v %v", ext, err)
	}
	// Reads one after another are served from chunks read ahead, not each
	// with a request of its own.
	readAhead = true
	defer func() { readAhead = false }()
	buf := make([]byte, 64<<10)
	for off := int64(0); off+int64(len(buf)) <= d.size; off += int64(len(buf)) {
		if _, err := d.ReadAt(buf, off); err != nil {
			t.Fatal(err)
		}
	}
	if n, blocks := atomic.LoadInt64(&d.reads), d.size/int64(len(buf)); n > 3 {
		t.Fatalf("%d requests for %d blocks: the question changed how the pass reads", n, blocks)
	}
}
