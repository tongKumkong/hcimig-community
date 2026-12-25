package transfer

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"hcimig/internal/inventory"
)

// stateDisk is a source that names the state of its content (Stater) and
// counts how many blocks are read from it.
type stateDisk struct {
	*FileDisk
	token string
	_     [0]atomic.Int64 // align32
	reads int64
}

func (d *stateDisk) StateToken() string { return d.token }
func (d *stateDisk) ReadAt(p []byte, off int64) (int, error) {
	atomic.AddInt64(&d.reads, 1)
	return d.FileDisk.ReadAt(p, off)
}

func passDisks(t *testing.T, r *Receiver, disks []SourceDisk, o SendOptions) (*SendResult, bool) {
	t.Helper()
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var fin bool
	var rerr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rcv.Close()
		fin, rerr = r.Serve(rcv)
	}()
	res, err := Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, disks, o)
	snd.Close()
	wg.Wait()
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if rerr != nil {
		t.Fatalf("receive: %v", rerr)
	}
	return res, fin
}

// A source that cannot have changed is not read a second time: the cutover
// of a powered-off machine used to read all of it again and send nothing.
// Reading is skipped only when the source proves it (same state token) AND
// the destination still holds the last pass untouched (its seal); and even
// then a few hundred blocks are compared, which catches a proof that lies.
func TestUnchangedSourceIsNotReadAgain(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const size = 64 << 20 // 1024 blocks: more than the check reads
	const blocks = size / bs
	src := mkImage(t, dir, "s.img", size, 7)
	dstPath := filepath.Join(dir, "t.img")
	open := func(token string) *stateDisk {
		fd, err := OpenImage(src, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		return &stateDisk{FileDisk: fd, token: token}
	}
	target := func() TargetDisk {
		td, err := OpenImageTarget(dstPath, size)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { td.Close() })
		return td
	}
	poke := func(off int64, b byte) {
		f, err := os.OpenFile(src, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteAt([]byte{b, b ^ 0x5a, 1, 2, 3}, off); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	finalized := 0
	r := &Receiver{Disks: []TargetDisk{target()}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		finalized++
		return "adapted", nil
	}}
	o := SendOptions{BlockSize: bs, Workers: 4}

	// 1. First copy: everything is read; the pass leaves a memo.
	d := open("state-A")
	res, _ := passDisks(t, r, []SourceDisk{d}, o)
	same(t, src, dstPath, size)
	if d.reads != blocks || res.SourceUnchanged {
		t.Fatalf("first pass: %d reads (want %d), unchanged=%v", d.reads, blocks, res.SourceUnchanged)
	}
	memo := res.Memo
	if memo == nil || memo.Seal == "" || memo.Tokens[0] != "state-A" {
		t.Fatalf("first pass left no usable memo: %+v", memo)
	}

	// 2. Same state, destination untouched: only the check blocks are read.
	stale, before := memo, memo
	for i := 0; i < 2; i++ {
		before = memo
		d = open("state-A")
		o.Last = memo
		res, _ = passDisks(t, r, []SourceDisk{d}, o)
		if !res.SourceUnchanged || d.reads != unchangedCheck {
			t.Fatalf("unchanged source: %d reads (want %d), unchanged=%v", d.reads, unchangedCheck, res.SourceUnchanged)
		}
		if st := res.Disks[0]; st.NotRead != blocks-unchangedCheck || st.SentBlocks != 0 || st.Unchanged != unchangedCheck {
			t.Fatalf("unchanged source, stats: %+v", st)
		}
		if res.Memo == nil || res.Memo.Seal == memo.Seal {
			t.Fatalf("the skipped pass must leave a new memo, got %+v (old seal %s)", res.Memo, memo.Seal)
		}
		memo = res.Memo
	}

	// 3. The memo of the copy before the last one, as a source has it that never
	//    got the last one's answer: the destination still knows what it wrote
	//    since then (nothing), and no more than the check blocks are read. One
	//    that is older than that says nothing to it any more: full compare.
	d = open("state-A")
	o.Last = before
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if d.reads != unchangedCheck {
		t.Fatalf("the last answer was lost: %d reads (want %d)", d.reads, unchangedCheck)
	}
	d = open("state-A")
	o.Last = stale
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if res.SourceUnchanged || d.reads != blocks {
		t.Fatalf("stale seal: %d reads (want all %d), unchanged=%v", d.reads, blocks, res.SourceUnchanged)
	}
	memo = res.Memo

	// 4. The source says it changed (another token): full compare, and the
	//    change arrives.
	poke(300*bs+17, 0x11)
	d = open("state-B")
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if res.SourceUnchanged || d.reads != blocks || res.Disks[0].SentBlocks != 1 {
		t.Fatalf("changed source: %d reads, unchanged=%v, stats %+v", d.reads, res.SourceUnchanged, res.Disks[0])
	}
	same(t, src, dstPath, size)
	// That pass wrote to the destination, so the memo from before it is
	// worth nothing now, and its own memo is.
	memo = res.Memo
	if memo == nil || memo.Tokens[0] != "state-B" {
		t.Fatalf("memo after a changed pass: %+v", memo)
	}

	// 5. A proof that lies: the token is the same but the content is not
	//    (one change in a checked block, one elsewhere). The check finds
	//    it and the whole disk is compared: nothing is lost.
	poke(0*bs+100, 0x22)   // block 0 is always checked
	poke(301*bs+100, 0x33) // not a checked block
	d = open("state-B")
	o.Last = memo
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if res.SourceUnchanged {
		t.Fatal("a wrong proof was believed")
	}
	if st := res.Disks[0]; st.SentBlocks != 2 || st.NotRead != 0 {
		t.Fatalf("wrong proof: stats %+v, want both changed blocks sent and nothing skipped", st)
	}
	same(t, src, dstPath, size)
	memo = res.Memo

	// 6. "Verify" (rehash) never skips.
	d = open("state-B")
	o.Last, o.Rehash = memo, true
	res, _ = passDisks(t, r, []SourceDisk{d}, o)
	if res.SourceUnchanged || d.reads != blocks {
		t.Fatalf("rehash: %d reads, unchanged=%v", d.reads, res.SourceUnchanged)
	}
	o.Rehash = false
	memo = res.Memo

	// 7. A destination that restarted has no seal: full compare.
	r2 := &Receiver{Disks: []TargetDisk{target()}}
	d = open("state-B")
	o.Last = memo
	res, _ = passDisks(t, r2, []SourceDisk{d}, o)
	if res.SourceUnchanged || d.reads != blocks {
		t.Fatalf("restarted destination: %d reads, unchanged=%v", d.reads, res.SourceUnchanged)
	}

	// 8. A source without a proof ("" token) is always read.
	d = open("")
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4})
	d2 := open("")
	o.Last = res.Memo
	res, _ = passDisks(t, r, []SourceDisk{d2}, o)
	if res.SourceUnchanged || d2.reads != blocks {
		t.Fatalf("no proof: %d reads, unchanged=%v", d2.reads, res.SourceUnchanged)
	}

	// 9. The cutover of an unchanged source: checked, not read again, the
	//    guest is adapted, and no memo is left (the adaptation changed the
	//    destination).
	d = open("state-C")
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4})
	d = open("state-C")
	fo := SendOptions{BlockSize: bs, Workers: 4, Final: true, Last: res.Memo}
	prev := res.Memo
	res, fin := passDisks(t, r, []SourceDisk{d}, fo)
	if !fin || finalized != 1 || !res.FinalizeOK {
		t.Fatalf("final pass: finalized=%v (%d), ok=%v", fin, finalized, res.FinalizeOK)
	}
	if !res.SourceUnchanged || d.reads != unchangedCheck || res.Memo != nil {
		t.Fatalf("final pass of an unchanged source: %d reads, unchanged=%v, memo=%+v", d.reads, res.SourceUnchanged, res.Memo)
	}
	// ... and after the adaptation the old seal opens nothing.
	d = open("state-C")
	res, _ = passDisks(t, r, []SourceDisk{d}, SendOptions{BlockSize: bs, Workers: 4, Last: prev})
	if res.SourceUnchanged || d.reads != blocks {
		t.Fatalf("after the adaptation: %d reads, unchanged=%v", d.reads, res.SourceUnchanged)
	}
}

func TestCheckBlocksCoverTheDisk(t *testing.T) {
	for _, n := range []int64{1, 2, 255, 256, 257, 1000, 61440} {
		b := checkBlocks(n)
		want := int64(unchangedCheck)
		if n < want {
			want = n
		}
		if int64(len(b)) != want || b[0] != 0 || b[len(b)-1] != n-1 {
			t.Fatalf("n=%d: %d blocks, first %d, last %d", n, len(b), b[0], b[len(b)-1])
		}
		for i := 1; i < len(b); i++ {
			if b[i] <= b[i-1] {
				t.Fatalf("n=%d: not strictly increasing at %d", n, i)
			}
		}
	}
}
