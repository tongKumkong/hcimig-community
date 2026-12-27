package dest

import "testing"

// A VM is shown as several processors only when its cores do not fit into one
// of the smallest node's, and only as many as the node has and its system
// uses.
func TestSocketsForAVM(t *testing.T) {
	const srv, deb = "Microsoft Windows Server 2022 Standard", "Debian GNU/Linux 12"
	two8, two32, one16 := NodeCPU{2, 8}, NodeCPU{2, 32}, NodeCPU{1, 16}
	for _, c := range []struct {
		node  NodeCPU
		cores int
		os    string
		want  int
	}{
		{two8, 1, deb, 1}, {two8, 8, deb, 1}, {two8, 12, deb, 2}, {two8, 16, srv, 2},
		{two8, 9, deb, 1}, // cannot be divided evenly
		// Neither: a processor of a VM has 1 core or an even number on HCI and SCP.
		{two8, 10, deb, 1}, {two8, 14, srv, 1}, {NodeCPU{4, 4}, 6, deb, 3}, {NodeCPU{4, 8}, 34, srv, 1}, {NodeCPU{4, 4}, 12, deb, 3},
		{two8, 24, deb, 2}, {NodeCPU{4, 8}, 48, srv, 4}, // more than the node has: spread over all of it
		{NodeCPU{4, 8}, 24, srv, 3}, {NodeCPU{4, 8}, 32, srv, 4},
		{two32, 12, deb, 1}, {two32, 48, deb, 2},
		{one16, 12, deb, 1}, {one16, 24, deb, 1},
		{two8.Least(two32), 12, deb, 2}, {two32.Least(one16), 24, deb, 1}, {NodeCPU{}.Least(two8), 12, deb, 2},
		{NodeCPU{}, 12, deb, 1},
		{two8, 12, "Microsoft Windows 11 Pro", 2}, {NodeCPU{4, 8}, 32, "Microsoft Windows 11 Pro", 2},
		{two8, 12, "Microsoft Windows 10 Home", 1}, {two8, 12, "Windows Server 2012 R2 Foundation", 1}, {two8, 12, "Windows Server 2016 Essentials", 2},
	} {
		if got := c.node.SocketsFor(c.cores, c.os); got != c.want {
			t.Errorf("%d cores of %q on %+v: %d processors, want %d", c.cores, c.os, c.node, got, c.want)
		}
	}
}

// HCI and SCP take 1 core or an even number: a system with an odd one gets one more.
func TestAnEvenNumberOfCores(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 1, 2: 2, 3: 4, 4: 4, 5: 6, 7: 8, 12: 12, 15: 16} {
		s := &VMSpec{Name: "a", CPUs: n}
		if got := WithEvenCores(s); got.CPUs != want || got.Name != "a" || s.CPUs != n || EvenCores(n) != want {
			t.Errorf("%d cores: %+v of %+v, want %d", n, got, s, want)
		}
	}
	if WithEvenCores(nil) != nil {
		t.Error("something came of nothing")
	}
}

// More cores for the copy: up to four, never cards times cores above the
// memory in GB, never an odd number, and never less than without.
func TestCoresWhileItCopies(t *testing.T) {
	for _, c := range []struct {
		cpus, cards int
		memMB       int64
		fw          string
		want        int
	}{
		{1, 1, 4096, "bios", 4}, {2, 1, 8192, "uefi", 4}, {8, 1, 8192, "bios", 8},
		{1, 1, 2048, "bios", 2}, {1, 1, 1024, "bios", 1}, {1, 1, 1024, "uefi", 2}, {1, 0, 512, "bios", 1},
		{2, 2, 8192, "bios", 4}, {2, 4, 8192, "bios", 2}, {4, 4, 8192, "bios", 4},
		{1, 1, 3072, "bios", 2}, {2, 1, 3072, "uefi", 2}, {1, 1, 3584, "bios", 2},
	} {
		s := &VMSpec{CPUs: c.cpus, MemoryMB: c.memMB, Firmware: c.fw, NICs: make([]NICSpec, c.cards)}
		if got := MoreCopyCores(s); got != c.want {
			t.Errorf("%+v: %d, want %d", c, got, c.want)
		}
	}
}
