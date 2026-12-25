package transfer

import (
	"os"
	"path/filepath"
	"testing"

	"hcimig/internal/inventory"
)

// A record that is not proven is checked: a random sample of blocks
// outside what it reported, fresh for each pass; a compare-everything copy
// that still asks it and counts what it missed; and nothing of it with
// NoRecord.
func TestRecordSampleAuditAndOff(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20 // 1024 blocks
	const blocks = size / bs
	src := mkImage(t, dir, "s.img", size, 21)
	dstPath := filepath.Join(dir, "t.img")
	open := func(token string, written map[string][]Extent) *trackDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &trackDisk{FileDisk: fd, token: token, written: written}
	}
	td, err := OpenImageTarget(dstPath, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { td.Close() })
	poke := func(off int64, b byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.WriteAt([]byte{b, b ^ 0x5a, 1, 2}, off)
		f.Close()
	}
	r := &Receiver{Disks: []TargetDisk{td}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) { return "", nil }}
	o := SendOptions{BlockSize: bs, Workers: 4}
	res, _ := passDisks(t, r, []SourceDisk{open("c1", nil)}, o)
	memo := res.Memo

	// 1. Sample: 200 more blocks outside the record, at new places each pass.
	poke(10*bs, 0x11)
	d := open("c2", map[string][]Extent{"c1": {{Offset: 10 * bs, Length: 4}}})
	o.Last, o.Sample = memo, 200
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	st := res.Disks[0]
	if st.Sampled < unchangedCheck+190 || st.RecordMissed != 0 || res.ReportWrong || d.reads != st.Sampled+2 { // the written place, and its block whole
		t.Fatalf("sampled pass: %+v reads %d", st, d.reads)
	}
	first := map[int64]bool{}
	for _, off := range d.offs {
		first[off] = true
	}
	memo = res.Memo
	d = open("c3", map[string][]Extent{"c2": nil})
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	fresh := 0
	for _, off := range d.offs {
		if !first[off] {
			fresh++
		}
	}
	if fresh < 100 { // random: about 160 expected; the same places again would give 0
		t.Fatalf("the sample must move between passes: %d new places", fresh)
	}
	memo = res.Memo

	// 2. The sample catches a block the record missed (the fixed check
	// blocks would not: block 333 is not one of them).
	poke(333*bs+5, 0x22)
	caught := false
	for try := 0; try < 3 && !caught; try++ {
		// A sample of all the blocks outside the record: certain to hit it.
		d = open("c4", map[string][]Extent{"c3": nil})
		o.Last, o.Sample = memo, blocks
		res, _ = passDisks(t, r, []SourceDisk{d}, o)
		caught = res.Disks[0].RecordMissed == 1
	}
	same(t, src, dstPath, size)
	if st := res.Disks[0]; !caught || !res.ReportWrong || len(st.MissedAt) != 1 || st.MissedAt[0] != 333*bs || st.RecordAreas != -1 || res.Memo != nil {
		t.Fatalf("caught by the sample: %+v wrong=%v", st, res.ReportWrong)
	}

	// 3. Audit: everything is compared and what the record missed counted.
	res, _ = passDisks(t, r, []SourceDisk{open("c5", nil)}, SendOptions{BlockSize: bs, Workers: 4})
	memo = res.Memo
	poke(50*bs, 0x33)  // reported
	poke(600*bs, 0x34) // missed
	poke(601*bs, 0x35) // missed
	d = open("c6", map[string][]Extent{"c5": {{Offset: 50 * bs, Length: 4}}})
	o = SendOptions{BlockSize: bs, Workers: 4, Last: memo, Audit: true}
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	st = res.Disks[0]
	if d.reads != blocks || !st.Audited || st.RecordMissed != 2 || st.RecordAreas != 1 || !res.ReportWrong || len(d.asked) != 1 {
		t.Fatalf("audit: reads %d asked %v stats %+v", d.reads, d.asked, st)
	}
	// An audit that finds nothing missed: a memo for the next pass.
	res, _ = passDisks(t, r, []SourceDisk{open("c7", nil)}, SendOptions{BlockSize: bs, Workers: 4})
	poke(70*bs, 0x44)
	d = open("c8", map[string][]Extent{"c7": {{Offset: 70 * bs, Length: 4}}})
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: res.Memo, Audit: true})
	if st := res.Disks[0]; st.RecordMissed != 0 || res.ReportWrong || res.Memo == nil || st.SentBlocks != 1 {
		t.Fatalf("clean audit: %+v", st)
	}

	// 4. NoRecord: the record is not even asked.
	d = open("c9", map[string][]Extent{"c8": nil})
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: res.Memo, NoRecord: true})
	if d.reads != blocks || len(d.asked) != 0 {
		t.Fatalf("no record: %d reads, asked %v", d.reads, d.asked)
	}

	// 5. A verify (the new VM's disks re-read) that also asks the record:
	// it says which repaired blocks the record had reported.
	res, _ = passDisks(t, r, []SourceDisk{open("d1", nil)}, SendOptions{BlockSize: bs, Workers: 4})
	poke(80*bs, 0x55)  // reported
	poke(700*bs, 0x56) // not reported
	d = open("d2", map[string][]Extent{"d1": {{Offset: 80 * bs, Length: 4}}})
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: res.Memo, Audit: true, Rehash: true})
	same(t, src, dstPath, size)
	if st := res.Disks[0]; d.reads != blocks || len(d.asked) != 1 || !st.Audited || st.RecordMissed != 1 || st.SentBlocks != 2 {
		t.Fatalf("verify with the record: reads %d asked %v stats %+v", d.reads, d.asked, st)
	}
}
