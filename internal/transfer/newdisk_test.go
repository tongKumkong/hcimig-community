package transfer

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
)

// A disk that the new VM gets new and empty has its place among the new VM's disks. The
// copy neither reads nor writes it, and the adaptation, which makes it, gets it with the
// others. Copied after all, it alone is read in full: what is known of the others holds.
func TestNewDisksAreNotCopied(t *testing.T) {
	dir := t.TempDir()
	const bs = 64 << 10
	const small, big = 24 << 20, 32 << 20 // more blocks than are read to check that a disk is as it was
	names := []string{"Hard disk 1", "Hard disk 2", "Hard disk 3"}
	src := []string{mkImage(t, dir, "s0.img", small, 7), mkImage(t, dir, "s1.img", big, 8), mkImage(t, dir, "s2.img", small, 9)}
	dst := []string{filepath.Join(dir, "t0.img"), filepath.Join(dir, "t1.img"), filepath.Join(dir, "t2.img")}
	var targets []TargetDisk
	for i, size := range []int64{small, big, small} {
		td, err := OpenImageTarget(dst[i], size)
		if err != nil {
			t.Fatal(err)
		}
		defer td.Close()
		targets = append(targets, td)
	}
	mark := bytes.Repeat([]byte("made before"), 1000)
	if f, err := os.OpenFile(dst[1], os.O_WRONLY, 0); err != nil {
		t.Fatal(err)
	} else {
		f.WriteAt(mark, 0)
		f.Close()
	}
	disk := func(i, index int) *stateDisk {
		fd, err := OpenImage(src[i], index)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { fd.Close() })
		fd.DiskInfo.Name = names[i]
		return &stateDisk{FileDisk: fd, token: "as it was"}
	}
	var got *inventory.Machine
	var at []TargetInfo
	looked := 0
	r := &Receiver{Disks: targets,
		Look: func(_ *trace.Logger, l []TargetInfo) (*inventory.GuestLook, error) {
			looked = len(l)
			return &inventory.GuestLook{Needs: []inventory.Need{{Why: inventory.NeedPaging, On: "/srv/rec", Dev: "LABEL=rec"}, {Why: inventory.NeedSystem, On: "/", Dev: "UUID=1"}}}, nil
		},
		FinalizeT: func(_ *trace.Logger, m *inventory.Machine, l []TargetInfo, _ map[string]string) (string, error) {
			got, at = m, l
			return "ok", nil
		}}
	send := func(m *inventory.Machine, o SendOptions, disks ...*stateDisk) *SendResult {
		t.Helper()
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
		var l []SourceDisk
		for _, d := range disks {
			l = append(l, d)
			m.Disks = append(m.Disks, d.Info())
		}
		o.BlockSize, o.Workers, o.FinalizeOptions = bs, 4, map[string]string{LookOption: "1"}
		res, err := Send(snd, m, l, o)
		snd.Close()
		wg.Wait()
		if err != nil || rerr != nil {
			t.Fatalf("send: %v, receive: %v", err, rerr)
		}
		return res
	}
	machine := func() *inventory.Machine {
		return &inventory.Machine{Hostname: "nvr", OS: "test", Firmware: "bios", EmptyDisks: []inventory.Disk{
			{Name: names[1], Index: 1, Size: big, New: &inventory.NewDisk{FS: []inventory.NewFS{{Kind: "ext4", Label: "rec"}}}}}}
	}

	first := send(machine(), SendOptions{}, disk(0, 0), disk(2, 1))
	same(t, src[0], dst[0], small)
	same(t, src[2], dst[2], small)
	if b, _ := os.ReadFile(dst[1]); !bytes.HasPrefix(b, mark) || len(bytes.Trim(b[len(mark):], "\x00")) > 0 {
		t.Fatal("the copy wrote to the disk that is to be new and empty")
	}
	if len(first.Sent) != 2 || first.Sent[1].Name != names[2] || len(first.Targets) != 2 || len(first.Empty) != 1 || first.Empty[0].Name != names[1] {
		t.Fatalf("what the copy says of the disks: %+v, new: %+v", first.Sent, first.Empty)
	}
	if g := r.Status().Guest; looked != 2 || g == nil || len(g.Needed) != 1 || g.Needed[0].Disk != names[1] || g.Needed[0].Why != inventory.NeedPaging {
		t.Fatalf("the look at the copied system, on %d disks: %+v", looked, g)
	}

	// It is copied after all. Then it is new again.
	d := []*stateDisk{disk(0, 0), disk(1, 1), disk(2, 2)}
	all := send(&inventory.Machine{Hostname: "nvr", OS: "test", Firmware: "bios"}, SendOptions{Last: first.Memo}, d...)
	same(t, src[1], dst[1], big)
	if d[0].reads != unchangedCheck || d[2].reads != unchangedCheck || d[1].reads != big/bs {
		t.Errorf("read of the disks, in blocks: %d, %d, %d", d[0].reads, d[1].reads, d[2].reads)
	}
	d = []*stateDisk{disk(0, 0), disk(2, 1)}
	again := send(machine(), SendOptions{Last: all.Memo}, d...)
	if d[0].reads != unchangedCheck || d[1].reads != unchangedCheck {
		t.Errorf("read of the disks that are still copied, in blocks: %d, %d", d[0].reads, d[1].reads)
	}

	// The final copy: the adaptation sees the new VM as it is.
	send(machine(), SendOptions{Final: true, Last: again.Memo}, disk(0, 0), disk(2, 1))
	if got == nil || len(got.Disks) != 3 || len(at) != 3 {
		t.Fatalf("the adaptation got %+v, %+v", got, at)
	}
	for i := range at {
		if got.Disks[i].Name != names[i] || got.Disks[i].Index != i || (got.Disks[i].New != nil) != (i == 1) || at[i].Disk != i || at[i].Device != targets[i].Name() {
			t.Errorf("disk %d: %+v on %+v", i, got.Disks[i], at[i])
		}
	}
}

// A disk is known again by what tells disks apart, not by a name that a restart changed.
func TestTheMemoOfOtherDisksOfTheMachine(t *testing.T) {
	was := &PassMemo{Tokens: []string{"t1", "t2", "t3"}, Sizes: []int64{1, 2, 3}, Disks: []DiskRef{{Name: "sda", Place: "p1"}, {Name: "sdb", Place: "p2"}, {Name: "sdc", Place: "p3"}},
		Changes: []string{"c1", "c2", "c3"}, Pending: [][]int64{{1}, {2}, {3}}, Unread: [][]Extent{nil, nil, {{Offset: 3}}}}
	m := was.ForDisks([]DiskRef{{Name: "sdb", Place: "p1"}, {Name: "sda", Place: "p3"}})
	if strings.Join(m.Tokens, " ") != "t1 t3" || strings.Join(m.Changes, " ") != "c1 c3" || m.Sizes[1] != 3 || m.Pending[1][0] != 3 || m.Unread[1][0].Offset != 3 {
		t.Errorf("one fewer, under other names: %+v", m)
	}
	m = m.ForDisks([]DiskRef{{Name: "sda", Place: "p1"}, {Name: "sdb", Size: 2, Place: "p2"}, {Name: "sdc", Place: "p3"}})
	if strings.Join(m.Tokens, " ") != "t1  t3" || m.Sizes[1] != 2 || m.Disks[1].Place != "p2" || len(m.Pending[1]) != 0 {
		t.Errorf("one more: %+v", m)
	}
	two := &PassMemo{Tokens: []string{"t1", "t2"}, Sizes: []int64{1, 1}, Disks: []DiskRef{{Name: "sda"}, {Name: "sda"}}}
	if m := two.ForDisks([]DiskRef{{Name: "sda"}}); m != two {
		t.Errorf("two that cannot be told apart: %+v", m)
	}
	if m := was.ForDisks([]DiskRef{{Name: "x", Place: "p9"}, {}, {}}); m != was {
		t.Errorf("of the same number the pass itself looks at each place: %+v", m)
	}
}
