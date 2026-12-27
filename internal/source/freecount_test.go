package source

import (
	"testing"

	"hcimig/internal/inventory"
)

func TestFreeSpaceInSteps(t *testing.T) {
	const g = int64(1) << 30
	for _, c := range []struct{ free, size, want int64 }{
		{0, 64 * g, 0}, {g - 1, 64 * g, 0}, {g, 64 * g, g}, {40*g + g/2, 64 * g, 40 * g}, {40*g + g/3, 64 * g, 40 * g},
		{70 * g, 64 * g, 64 * g}, {-5, 64 * g, 0}, {g, 0, 0}, {30, 40, 0},
	} {
		if got := inSteps(c.free, c.size); got != c.want {
			t.Errorf("%d of %d: %d, want %d", c.free, c.size, got, c.want)
		}
	}
	// A volume on two disks: each has its share, and never more than there is.
	if a, b := share(90*g, 25*g, 100*g), share(90*g, 75*g, 100*g); a+b > 90*g || a+b < 90*g-2 || a > b {
		t.Errorf("%d and %d", a, b)
	}
	if n := share(90*g, 100*g, 100*g); n != 90*g {
		t.Errorf("a volume on one disk: %d", n)
	}
	d := []inventory.Disk{{Name: "no such disk", Size: 64 * g, Free: 7}}
	if countFree(d); d[0].Free != 0 {
		t.Errorf("a disk of which nothing is known: %d", d[0].Free)
	}
}
