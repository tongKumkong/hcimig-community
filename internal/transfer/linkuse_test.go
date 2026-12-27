package transfer

import (
	"bytes"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/trace"
)

// The page and the record say that a copy gives way when it does: not for a moment, not
// when something else holds it up, and the record once.
func TestACopySaysThatItGivesWay(t *testing.T) {
	const s = time.Second
	type step struct {
		after, gave, total, turn time.Duration // since the last look
		gives                    bool
	}
	alone := step{10 * s, 0, 10 * s, 9 * s, false}
	for _, c := range []struct {
		name  string
		steps []step
		first int    // the look at which the record hears of it, 0: never
		sum   string // what it says at the end
	}{
		{"alone on the link", []step{alone, alone, alone}, 0, ""},
		{"others come and go", []step{alone, {10 * s, 9 * s, 10 * s, 9 * s, true}, {10 * s, 8 * s, 10 * s, 9 * s, true}, {3 * s, 0, 3 * s, 2 * s, true}, {10 * s, 1 * s, 10 * s, 9 * s, false}, alone},
			3, "for 18s of 53s"},
		{"for a moment now and then", []step{{10 * s, 3 * s, 10 * s, 9 * s, false}, {10 * s, 4 * s, 10 * s, 9 * s, false}, {10 * s, 4 * s, 10 * s, 9 * s, false}}, 0, ""},
		{"the source is slower than what is left to it", []step{{10 * s, 9 * s, 10 * s, 1 * s, false}, {10 * s, 9 * s, 10 * s, 1 * s, false}}, 0, ""},
	} {
		var out bytes.Buffer
		tl, told := trace.New(trace.Options{Stderr: &out}), &linkTold{}
		now, l := time.Unix(1e9, 0), proto.LineShare{Gives: true, Quiet: 17 * time.Millisecond, Now: 43 * time.Millisecond, Rate: 310e3, Best: 2.44e6}
		told.use(l, 0, 0, now, tl)
		for i, p := range c.steps {
			now, l.Gave, l.Total, l.Turn = now.Add(p.after), l.Gave+p.gave, l.Total+p.total, l.Turn+p.turn
			u := told.use(l, 5, 0, now, tl)
			if u == nil || u.HeldMS != 5 || u.Gives != p.gives || p.gives != (u.Rate == 310e3 && u.Best == 2.44e6) {
				t.Errorf("%s, look %d: %+v", c.name, i+1, u)
			}
			if said := strings.Count(out.String(), "the link to the new VM is busy"); said > 1 || (said == 1) != (c.first > 0 && i+1 >= c.first) {
				t.Errorf("%s, look %d: said %d times\n%s", c.name, i+1, said, out.String())
			}
		}
		if c.first > 0 && !strings.Contains(out.String(), "takes 43 ms, and 17 when the link is quiet): the copy gives way to what else goes over it and sends 0.31 MB/s now, 2.4 at the best so far") {
			t.Errorf("%s: said %q", c.name, out.String())
		}
		out.Reset()
		told.over(l, tl)
		if c.sum == "" && out.Len() > 0 || !strings.Contains(out.String(), c.sum) {
			t.Errorf("%s: at the end %q", c.name, out.String())
		}
	}
	if u := new(linkTold).use(proto.LineShare{}, 0, 0, time.Now(), nil); u != nil {
		t.Errorf("nothing to say, and it says %+v", u)
	}
}

// What a copy waits because of its limit is told as that, so nobody takes it for a slow
// network; without a limit nothing is told of a link inside one building.
func TestALimitedCopySaysThatItWaitsForItsTurn(t *testing.T) {
	const size = 3 << 20
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	data := make([]byte, size)
	rand.New(rand.NewSource(4)).Read(data)
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, limit := range []int64{0, 8 << 20} {
		dst := filepath.Join(dir, "dst")
		os.Remove(dst)
		tgt, err := OpenImageTarget(dst, size)
		if err != nil {
			t.Fatal(err)
		}
		var last Progress
		begun := time.Now()
		runPass(t, &Receiver{Disks: []TargetDisk{tgt}}, []string{src}, SendOptions{BlockSize: 256 << 10, Workers: 3, Line: proto.GiveWay, LimitBytesPerSec: limit, Progress: func(p Progress) {
			if p.Phase == "syncing" {
				last = p // at the end of the disk; what comes after it says nothing of the sending
			}
		}})
		took := time.Since(begun)
		tgt.Close()
		same(t, src, dst, size)
		switch {
		case limit == 0 && last.Link != nil:
			t.Errorf("no limit, and it says %+v", last.Link)
		case limit > 0 && (took < 300*time.Millisecond || last.Link == nil || last.Link.Gives || last.Link.HeldMS < 100 || last.Link.HeldMS > last.SendMS):
			t.Errorf("%d bytes a second: %v, %+v of %d ms", limit, took, last.Link, last.SendMS)
		}
	}
}
