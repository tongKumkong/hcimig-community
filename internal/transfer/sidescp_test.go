package transfer_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/nbd"
	"hcimig/internal/scp"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// platform is an SCP that holds every disk to a rate of its own.
type platform struct {
	t     *testing.T
	f     *scptest.Fake
	c     *scp.Client
	vm    string
	disks map[string][]byte
	each  float64 // bytes a second
	left  *transfer.Unfinished

	mu    sync.Mutex
	free  map[string]time.Time // the disk has done what was asked for by then
	known map[string]bool      // the source has looked at the disk
	now   map[string]int       // reads of the copy under way
	most  int                  // so many disks were read at the same time
	drops int                  // so many connections break, each after some reads
}

const mib = 1 << 20

func newPlatform(t *testing.T, each float64, mb ...int64) *platform {
	p := &platform{t: t, f: scptest.New(t), each: each, disks: map[string][]byte{}, free: map[string]time.Time{}, now: map[string]int{}}
	p.vm = p.f.AddServer("files01", scptest.PoolA, "fe:fc:fe:00:00:07", 4, 8192, mb[0])
	for _, n := range mb[1:] {
		p.f.AddDisk(p.vm, int(n))
	}
	for i, n := range mb {
		d := make([]byte, n*mib)
		for off := i * 4096; off < len(d); off += 300 << 10 { // zeros between them: quick to compare
			copy(d[off:], fmt.Sprintf("disk %d at %d", i, off))
		}
		p.disks[fmt.Sprint("ide", i)] = d
	}
	boot := p.disks["ide0"] // as the disk of a system: one active partition
	copy(boot, []byte{0xEB, 0x63, 0x90})
	boot[446], boot[450], boot[454], boot[458], boot[459] = 0x80, 0x83, 128, 0, 4
	copy(boot[510:], []byte{0x55, 0xAA})
	p.f.Start("files01")
	p.f.SetTracking(p.vm, true)
	for id, d := range p.disks {
		p.f.SetAllocated(p.vm, id, [2]int64{0, int64(len(d))})
	}
	c, err := scp.New(scp.Config{URL: p.f.URL(), AccessKey: scptest.AccessKey, SecretKey: scptest.SecretKey, Fingerprint: p.f.Fingerprint(),
		PollEvery: time.Millisecond, ReadsPerMinute: 600000, WritesPerMinute: 600000})
	if err != nil {
		t.Fatal(err)
	}
	p.c = c
	return p
}

// port is a connection to a disk.
type port struct {
	p     *platform
	disk  string
	drop  int // the connection breaks at this read from now; 0: at none
	mu    sync.Mutex
	broke bool
}

func (c *port) Size() int64  { return int64(len(c.p.disks[c.disk])) }
func (c *port) Close() error { c.mu.Lock(); c.broke = true; c.mu.Unlock(); return nil }

func (c *port) gone() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.drop > 0 {
		c.drop--
		c.broke = c.broke || c.drop == 0
	}
	return c.broke
}

func (c *port) ReadAt(b []byte, off int64) (int, error) {
	p, n := c.p, 0
	p.mu.Lock()
	// A disk that has its port is looked at while others are copied: that is no copy of it.
	if len(b) == 64<<10 && p.known[c.disk] {
		n = 1
	}
	if p.now[c.disk] += n; p.now[c.disk] == 0 {
		delete(p.now, c.disk)
	}
	if len(p.now) > p.most {
		p.most = len(p.now)
	}
	t := p.free[c.disk]
	if t.Before(time.Now()) {
		t = time.Now()
	}
	t = t.Add(time.Duration(float64(len(b)) / p.each * 1e9))
	p.free[c.disk] = t
	p.mu.Unlock()
	time.Sleep(time.Until(t))
	p.mu.Lock()
	if p.now[c.disk] -= n; p.now[c.disk] == 0 {
		delete(p.now, c.disk)
	}
	p.mu.Unlock()
	if c.gone() {
		return 0, errors.New("the connection broke")
	}
	return copy(b, p.disks[c.disk][off:]), nil
}

// copy is one copy of the VM. One that does not end leaves p.left.
func (p *platform) copy(r *transfer.Receiver, o transfer.SendOptions) (*transfer.SendResult, error) {
	p.known = map[string]bool{}
	s, err := p.c.OpenSource(context.Background(), p.vm, scp.SourceOptions{EnableTracking: true, PortEvery: time.Millisecond, PortWait: 200 * time.Millisecond,
		Logf: func(string, ...interface{}) {},
		Found: func(d inventory.Disk) {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.known[d.Name] = true
		},
		DialDisk: func(_ context.Context, _ string, o nbd.Options) (scp.DiskConn, error) {
			c := &port{p: p, disk: strings.SplitN(strings.TrimPrefix(o.Token, "tok/"+p.vm+"/"), "@", 2)[0]}
			p.mu.Lock()
			defer p.mu.Unlock()
			if p.drops > 0 {
				p.drops, c.drop = p.drops-1, 40
			}
			return c, nil
		}})
	if err != nil {
		return nil, err
	}
	began := time.Now()
	p.most, o.BlockSize, o.Seen, o.Before = 0, 64<<10, transfer.NewSeen(), p.left
	res, err := transfer.MemPass(p.t, r, s.Disks, o)
	if p.left = nil; err != nil {
		p.left = transfer.Unfinish(o.Seen, s.Disks, began)
	}
	if cerr := s.Close(); err == nil {
		err = cerr
	}
	if st := p.f.Backup(p.vm); st.Ports != 0 || st.PortsMost > 4 {
		p.t.Errorf("%d ports are left, there were %d at one time", st.Ports, st.PortsMost)
	}
	return res, err
}

func (p *platform) target() (*transfer.Receiver, func(what string)) {
	r := &transfer.Receiver{Workers: 2}
	var holds []func() []byte
	for i := 0; i < len(p.disks); i++ {
		d, h := transfer.MemDisk(fmt.Sprint("/dev/vd", i), int64(len(p.disks[fmt.Sprint("ide", i)])))
		r.Disks, holds = append(r.Disks, d), append(holds, h)
	}
	return r, func(what string) {
		p.t.Helper()
		for i, h := range holds {
			if !bytes.Equal(h(), p.disks[fmt.Sprint("ide", i)]) {
				p.t.Fatalf("%s: disk %d of the new VM is not what the source is", what, i)
			}
		}
	}
}

// The first copy of a VM on SCP reads several disks at once, each through a port of its
// own: SCP holds every disk to a rate of its own.
func TestAFirstCopyFromSCPReadsDisksAtOnce(t *testing.T) {
	transfer.QuickSide(t)
	transfer.InTime(t, func() (slow string) {
		var one time.Duration
		for _, c := range []struct {
			name        string
			ports       int // that the platform has
			drops       int
			most        func() int
			least, upTo int     // disks at once
			part        float64 // of the time that one after another takes, at the most
		}{
			{name: "the manager allows one", most: func() int { return 1 }, least: 1, upTo: 1, part: 1},
			{name: "as many as pay", least: 2, upTo: 4, part: 0.9},
			{name: "the platform has two ports", ports: 2, least: 2, upTo: 2, part: 0.95},
			{name: "connections break", drops: 5, least: 2, upTo: 4, part: 1},
		} {
			p := newPlatform(t, 120*mib, 2, 20, 8, 20, 12)
			p.f.PortLimit(c.ports)
			p.drops = c.drops
			r, same := p.target()
			began := time.Now()
			if _, err := p.copy(r, transfer.SendOptions{DisksAtOnce: c.most}); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			took := time.Since(began)
			if same(c.name); one == 0 {
				one = took
			}
			if p.most > c.upTo {
				t.Errorf("%s: %d disks at once", c.name, p.most)
			}
			if p.most < c.least || took > time.Duration(float64(one)*c.part) {
				slow += fmt.Sprintf("%s: %d disks at once, %v; one after another takes %v\n", c.name, p.most, took, one)
			}
		}
		return slow
	})
}

// A disk that gets no port ends the copy with its name, whatever was read beside the
// others, and what was copied until then is not copied again.
func TestACopyFromSCPWithADiskThatIsRefused(t *testing.T) {
	transfer.QuickSide(t)
	p := newPlatform(t, 600e6, 2, 40, 8, 40)
	p.f.RefusePort(p.vm, "ide2", -1)
	r, same := p.target()
	_, err := p.copy(r, transfer.SendOptions{})
	if err == nil || !strings.Contains(err.Error(), "disk ide2") || !strings.Contains(err.Error(), "it is this disk") || p.left == nil {
		t.Fatalf("a disk that is refused: %v", err)
	}
	p.f.RefusePort(p.vm, "ide2", 0)
	res, err := p.copy(r, transfer.SendOptions{})
	if err != nil {
		t.Fatal(err)
	}
	same("after a disk was refused")
	for _, d := range res.Disks {
		// Its check blocks are read again in every copy.
		if d.Disk != 2 && (d.SentBlocks > 0 || d.Disk > 0 && d.Resumed < d.Blocks/2) {
			t.Errorf("disk %d was copied, and then %d of its %d blocks were sent again, and %d not read", d.Disk, d.SentBlocks, d.Blocks, d.Resumed)
		}
	}
}
