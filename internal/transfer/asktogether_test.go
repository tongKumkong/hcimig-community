package transfer

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// gaugedDisk is a disk whose platform answers only when enough others are being asked beside it,
// or after a while.
type gaugedDisk struct {
	*trackDisk
	g *askGauge
}

type askGauge struct {
	mu        sync.Mutex
	in, most  int
	want      int
	reached   chan struct{}
	reachedMu sync.Once
}

func (d *gaugedDisk) ChangedSince(token string) ([]Extent, error) {
	g := d.g
	g.mu.Lock()
	if g.in++; g.in > g.most {
		g.most = g.in
	}
	if g.in == g.want {
		g.reachedMu.Do(func() { close(g.reached) })
	}
	g.mu.Unlock()
	select {
	case <-g.reached:
	case <-time.After(2 * time.Second):
	}
	defer func() { g.mu.Lock(); g.in--; g.mu.Unlock() }()
	return d.trackDisk.ChangedSince(token)
}

// A final copy asks several disks at the same time what was written: with one after the other a
// VM of eight disks on Hyper-V was off for twelve seconds of questions. Each answer goes to its
// own disk. Any other copy asks one after the other.
func TestTheDisksAreAskedTogether(t *testing.T) {
	const bs, size, n = 64 << 10, 4 << 20, 6
	for _, together := range []bool{true, false} {
		t.Run(fmt.Sprint(together), func(t *testing.T) {
			dir := t.TempDir()
			r := &Receiver{}
			var paths []string
			for i := 0; i < n; i++ {
				paths = append(paths, mkImage(t, dir, fmt.Sprintf("s%d.img", i), size, int64(i)))
				td, err := OpenImageTarget(filepath.Join(dir, fmt.Sprintf("t%d.img", i)), size)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { td.Close() })
				r.Disks = append(r.Disks, td)
			}
			g := &askGauge{want: 1, reached: make(chan struct{})}
			if together {
				g.want = askAtOnce
			}
			open := func(token string) (l []SourceDisk) {
				for i, p := range paths {
					fd, err := OpenImage(p, 0)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { fd.Close() })
					written := map[string][]Extent{fmt.Sprint("c1-", i): {{Offset: int64(i) * bs, Length: bs * int64(i+1)}}}
					l = append(l, &gaugedDisk{&trackDisk{FileDisk: fd, token: fmt.Sprint(token, "-", i), written: written}, g})
				}
				return l
			}
			o := SendOptions{BlockSize: bs, Workers: 2}
			res, _ := passDisks(t, r, open("c1"), o)
			o.Last, o.AskTogether = res.Memo, together
			disks := open("c2")
			res, _ = passDisks(t, r, disks, o)
			if g.most != g.want {
				t.Errorf("%d disks were asked at a time, want %d", g.most, g.want)
			}
			for i, d := range disks {
				td := d.(*gaugedDisk).trackDisk
				if len(td.asked) != 1 || td.asked[0] != fmt.Sprint("c1-", i) || res.Disks[i].Named != bs*int64(i+1) {
					t.Errorf("disk %d was asked %v and goes by %d named bytes", i, td.asked, res.Disks[i].Named)
				}
			}
		})
	}
}
