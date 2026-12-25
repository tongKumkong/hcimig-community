package vmware

import (
	"bytes"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// Round 11, item I: a small changed-block pass of a running VM took two
// minutes on the lab (24 MiB in 33 areas plus 256 check blocks: 122 s;
// 408 MiB in 99 areas: 116 s). The fake vSphere here answers like the lab
// did: each request costs a round trip and delivers about 9 MB/s. What a
// pass costs is the bytes it asks of the server; a small pass must ask
// for about what changed, not for read-ahead chunks around every area.
func TestSmallChangedPassAsksForWhatChanged(t *testing.T) {
	if testing.Short() || raceOn {
		t.Skip("reads a 512 MiB disk once")
	}
	readAhead = true
	defer func() { readAhead = false }()
	const size = 512 << 20
	f := newFake(t)
	data := make([]byte, size)
	for off := 0; off < size; off += 4096 {
		data[off] = byte(off >> 12) // not zero, not all equal
	}
	vm := &fakeVM{id: "vm-7", name: "db01", power: "poweredOn", guest: "Ubuntu Linux (64-bit)", firmware: "bios", cpus: 2, mem: 2048, tools: "guestToolsRunning",
		ctrls: ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, unit: 0, label: "Hard disk 1", file: "[datastore 1] db01/db01.vmdk", capacity: size}}}
	f.addVM(vm)
	f.addDiskFiles("datastore 1", "db01/db01.vmdk", data)
	f.cbtAreas[2000] = []transfer.Extent{{Offset: 0, Length: size}}
	f.cbtSince = map[string]map[int][]transfer.Extent{}
	c := connect(t, f)
	target := filepath.Join(t.TempDir(), "t.img")
	td, err := transfer.OpenImageTarget(target, size)
	if err != nil {
		t.Fatal(err)
	}
	defer td.Close()
	r := &transfer.Receiver{Disks: []transfer.TargetDisk{td}}
	var memo *transfer.PassMemo
	pass := func() (time.Duration, int64, string) {
		t.Helper()
		t0 := time.Now()
		s, err := c.Open("vm-7", Options{EnableCBT: true})
		if err != nil {
			t.Fatal(err)
		}
		id := s.Disks[0].(*Disk).ChangeToken()
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var rerr error
		wg.Add(1)
		go func() { defer wg.Done(); defer rcv.Close(); _, rerr = r.Serve(rcv) }()
		res, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: transfer.DefaultBlockSize, Workers: 4, Last: memo})
		snd.Close()
		wg.Wait()
		fetched := atomic.LoadInt64(&s.Disks[0].(*Disk).fetched)
		if cerr := s.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if err != nil || rerr != nil {
			t.Fatalf("send %v receive %v", err, rerr)
		}
		memo = res.Memo
		return time.Since(t0), fetched, id
	}
	_, _, first := pass() // the first copy, at full speed
	// What the lab saw: 33 areas, 24 MiB, spread over the disk.
	var areas []transfer.Extent
	for i := int64(0); i < 33; i++ {
		off := (i * (size / 33)) &^ (64<<10 - 1)
		l := (int64(24<<20) / 33) &^ 4095
		areas = append(areas, transfer.Extent{Offset: off, Length: l})
		for p := off; p < off+l; p += 4096 {
			data[p+1]++ // written by the guest
		}
	}
	f.cbtSince[first] = map[int][]transfer.Extent{2000: areas}
	f.mu.Lock()
	f.latency, f.perReqRate = 20*time.Millisecond, 9e6
	f.mu.Unlock()
	took, fetched, _ := pass()
	want := SumExtents(areas) + 256*transfer.DefaultBlockSize
	t.Logf("small changed pass: %s, %d MiB asked of the server for %d MiB written and 256 check blocks", took.Round(time.Millisecond), fetched>>20, SumExtents(areas)>>20)
	if fetched > want+want/2 {
		t.Errorf("asked for %d MiB, about %d MiB is needed", fetched>>20, want>>20)
	}
	got, _ := os.ReadFile(target)
	for _, e := range areas {
		if got[e.Offset+1] != data[e.Offset+1] {
			t.Fatal("a written area was not copied")
		}
	}
}

// Prefetch: the announced blocks are fetched several at once and handed to
// the readers that ask for them (in any order, from several goroutines);
// each is fetched once.
func TestPrefetchServesTheAnnouncedReads(t *testing.T) {
	readAhead = true
	defer func() { readAhead = false }()
	f := newFake(t)
	_, data := f.oddVM("vm-p")
	c := connect(t, f)
	s, err := c.Open("vm-p", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.Disks[0].(*Disk)
	const bs = 64 << 10
	var offs []int64
	for off := int64(0); off+bs <= int64(len(data)); off += 3 * bs {
		offs = append(offs, off)
	}
	before := atomic.LoadInt64(&d.fetched)
	d.Prefetch(blocksAt(offs, bs))
	var wg sync.WaitGroup
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			buf := make([]byte, bs)
			for i := w; i < len(offs); i += 4 {
				if _, err := d.ReadAt(buf, offs[i]); err != nil {
					t.Error(err)
					return
				}
				if !bytes.Equal(buf, data[offs[i]:offs[i]+bs]) {
					t.Errorf("block at %d differs", offs[i])
				}
			}
		}(w)
	}
	wg.Wait()
	// Each block once at most (a reader that came first may have read a
	// chunk around it instead).
	if got := atomic.LoadInt64(&d.fetched) - before; got > int64(len(data)) {
		t.Fatalf("fetched %d bytes for %d blocks of %d", got, len(offs), bs)
	}
}
