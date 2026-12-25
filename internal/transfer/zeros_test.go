package transfer

import (
	"os"
	"testing"
	"time"
)

// zerosView: its record can leave out blocks that read as zeros (ZerosHinter).
type zerosView struct{ ownWatched }

func (zerosView) LeavesOutZeros() bool { return true }

// A check block that the record does not name differs and reads as zeros. On a
// source whose record can leave such blocks out, that disk is compared whole.
// If zeros are all that was left out, the copy says so and the next one goes by
// the record again. Anything else that is found makes the record wrong, for the
// other disks of this copy too, also when they were through by then.
func TestZerosThatARecordLeavesOut(t *testing.T) {
	const at, other = 2, 3 // disks, copied side by side in a final copy
	checks := checkBlocks(sideN)
	var zeroed []int64 // blocks of disk at that hold something: a check block, and one that is not
	beside, seen := int64(-1), int64(-1)
	for b := int64(100); b < 199; b++ {
		if b%31 < sideDisksN {
			continue // named
		}
		is := hasBlock(checks, b)
		switch {
		case b%7 == at && (is && len(zeroed) == 0 || !is && len(zeroed) == 1):
			zeroed = append(zeroed, b)
		case !is:
			beside = b
		default:
			seen = b
		}
	}
	if len(zeroed) != 2 || beside < 0 || seen < 0 {
		t.Fatal("no such blocks", zeroed, beside, seen)
	}
	for _, c := range []struct {
		name                          string
		data                          int64 // a block of both disks that was written and is not named; -1: none
		apart                         bool  // only of the other disk
		hint, audit, final, wrong, by bool  // by: the other disks went by the record
	}{
		{name: "zeros only", data: -1, hint: true, by: true},
		{name: "zeros only, compared whole anyway", data: -1, hint: true, audit: true},
		{name: "a write that no check block meets", data: beside, hint: true, final: true, wrong: true},
		{name: "a write that no check block meets, compared whole anyway", data: beside, hint: true, audit: true, wrong: true},
		{name: "a write in a check block", data: seen, hint: true, final: true, wrong: true},
		{name: "a source whose record names such blocks", data: beside, apart: true, final: true, wrong: true},
	} {
		g := copied(t)
		hide := func(disk int, b int64, p []byte) {
			g.srcs[disk].write(b*sideBS, p)
			g.hidden[disk][b*sideBS] = true
		}
		for _, b := range zeroed {
			hide(at, b, make([]byte, sideBS))
		}
		missed := int64(len(zeroed))
		if c.data >= 0 {
			hide(other, c.data, []byte("not named"))
		}
		if c.data >= 0 && !c.apart {
			hide(at, c.data, []byte("not named"))
			missed++
		}
		open := func() []SourceDisk {
			disks := g.open(true, func(disk int, off int64) {
				if disk == at && off == beside*sideBS && c.final {
					time.Sleep(150 * time.Millisecond) // it is compared whole: the other one could end
				}
			})
			for i, d := range disks {
				if c.hint {
					disks[i] = zerosView{d.(ownWatched)}
				}
			}
			return disks
		}
		res, err := g.pass(open(), SendOptions{Audit: c.audit, Final: c.final})
		if err != nil || g.wrong != nil {
			t.Fatalf("%s: %v, %v", c.name, err, g.wrong)
		}
		st := res.Disks[at]
		if res.ReportWrong != c.wrong || st.NotRead != 0 {
			t.Fatalf("%s: the record called wrong: %v; %+v", c.name, res.ReportWrong, st)
		}
		if !c.wrong {
			if st.UnnamedZeros != 2 || st.RecordMissed != 0 || st.MissedZeros != 0 || st.MissedAt != nil || res.Memo == nil {
				t.Errorf("%s: %+v, memo %v", c.name, st, res.Memo != nil)
			}
			if st := res.Disks[other]; (st.NotRead > 0) != c.by || st.UnnamedZeros != 0 {
				t.Errorf("%s: another disk: %+v", c.name, st)
			}
			g.memo = res.Memo
			res, err = g.pass(open(), SendOptions{})
			if err != nil || res.ReportWrong {
				t.Fatalf("%s: the copy after it: %v, %+v", c.name, err, res)
			}
			for _, st := range res.Disks {
				if st.NotRead == 0 || st.SentBlocks+st.ZeroBlocks+st.UnnamedZeros != 0 {
					t.Errorf("%s: the copy after it: %+v", c.name, st)
				}
			}
			continue
		}
		if st.UnnamedZeros != 0 || st.RecordMissed != missed || st.MissedZeros != 2 || len(st.MissedAt) != int(missed) {
			t.Errorf("%s: %+v", c.name, st)
		}
	}
}

// Where nothing at all was changed, nothing was given back either: a block of
// zeros that differs proves the source's word wrong like any other.
func TestZerosOfASourceThatDidNotChange(t *testing.T) {
	const at, check = 2, 2 // a disk, and a check block of it that holds something
	g := newSideRig(t)
	open := func() []SourceDisk {
		disks := g.open(true, nil)
		for i, d := range disks {
			v := d.(ownWatched)
			v.state = "off"
			disks[i] = zerosView{v}
		}
		return disks
	}
	res, err := g.pass(open(), SendOptions{})
	if err != nil || res.Memo == nil {
		t.Fatalf("the first copy: %v", err)
	}
	g.memo = res.Memo
	copy(g.srcs[at].data[check*sideBS:], make([]byte, sideBS))
	res, err = g.pass(open(), SendOptions{Final: true})
	if err != nil || g.wrong != nil {
		t.Fatal(err, g.wrong)
	}
	if st := res.Disks[at]; !res.ReportWrong || st.RecordMissed != 1 || st.MissedZeros != 1 || st.UnnamedZeros != 0 {
		t.Errorf("wrong %v, %+v", res.ReportWrong, st)
	}
}

type zerosSince struct{ *sinceView }

func (zerosSince) LeavesOutZeros() bool { return true }

// The copy breaks after such a block of zeros went over and before it was
// judged, or while the disk is compared whole because of it. The new VM holds
// the zeros by then. What else the record missed is found all the same.
func TestZerosLeftOutAndTheCopyBroke(t *testing.T) {
	const check, elsewhere = 0, 701 // block 0 is a check block, 701 is not
	for _, reads := range []int{100, 500} {
		for _, again := range []bool{true, false} {
			g := newSinceRig(t)
			g.as = func(v *sinceView) SourceDisk { return zerosSince{v} }
			g.hidden[check], g.hidden[elsewhere] = true, true
			g.src.write(check*sinceBS, make([]byte, sinceBS))
			g.change(elsewhere)
			g.change(blockRange(300, 50)...)
			v, seen := g.open(nil), NewSeen()
			o := SendOptions{Last: g.memo, Seen: seen}
			g.broken(v, o, reads, again)
			if !again {
				v, o.Seen = g.open(nil), nil // another copy, not another try
			}
			res, err := g.pass(v, o)
			if err != nil {
				t.Fatal(err)
			}
			g.equal()
			if !res.ReportWrong {
				t.Errorf("broken after %d reads, same copy %v: the record's miss was not reported", reads, again)
			}
		}
	}
}

type zerosGoOn struct{ *goDisk }

func (zerosGoOn) LeavesOutZeros() bool { return true }

// A copy by the record goes on from a compare that was stopped, and a check block
// of zeros differs. Much of the disk counts as compared on the record's word, and
// the record left out a write there: it is wrong at once, and nothing counts any
// more that was taken over.
func TestZerosAndWhatAStoppedCompareRead(t *testing.T) {
	const bs, size = 64 << 10, 64 << 20
	const blocks = size / bs
	src, dst, r, open := goOnWorld(t)
	check := checkBlocks(blocks)[200] // the stopped compare does not come that far
	poke(t, src, check*bs+10)
	o := SendOptions{BlockSize: bs, Workers: 1}
	d := open()
	d.change = "cid-1"
	first, _ := passDisks(t, r, []SourceDisk{d}, o)
	o.Last = first.Memo

	d = open()
	d.change, d.written = "cid-2", map[string][]Extent{"cid-1": {}}
	d.cutAt = blocks / 2
	o.Audit = true
	o.Before = brokenPass(t, r, d, o)

	f, err := os.OpenFile(src, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(make([]byte, bs), check*bs); err != nil {
		t.Fatal(err)
	}
	f.Close()
	poke(t, src, 101*bs+5000)
	d = open()
	d.change, d.written = "cid-3", map[string][]Extent{"cid-1": {}, "cid-2": {}}
	o.Seen, o.Audit, o.Final = NewSeen(), false, true
	res, _ := passDisks(t, r, []SourceDisk{zerosGoOn{d}}, o)
	same(t, src, dst, size)
	if !res.ReportWrong {
		t.Errorf("the record left out a write and counts as right: %+v", res.Disks)
	}
}
