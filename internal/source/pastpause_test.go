package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// sysDisks is a /sys/block and /proc with what pastPause reads.
type sysDisks struct {
	t         *testing.T
	sys, proc string
}

func (s sysDisks) put(p, text string) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		s.t.Fatal(err)
	}
}

// dev is a device with so many sectors written; "sda/sda1" a partition.
func (s sysDisks) dev(name string, sectors int, holders ...string) {
	s.put(filepath.Join(s.sys, name, "stat"), fmt.Sprintf("1 0 8 0 9 0 %d 0 0 0 0\n", sectors))
	if strings.Contains(name, "/") {
		s.put(filepath.Join(s.sys, name, "partition"), "1\n")
	}
	for _, h := range holders {
		s.put(filepath.Join(s.sys, name, "holders", h), "")
	}
}

// Writes are paused for the whole copy because a disk is not recorded: what
// has no file system goes on writing, and that is seen. What RAID sets, volume
// managers and swapping write is not taken for it.
func TestWritesPastAPauseOfTheWholeCopy(t *testing.T) {
	set := func(t *testing.T) (sysDisks, *settler) {
		s := sysDisks{t, t.TempDir(), t.TempDir()}
		s.dev("sda", 900)
		s.dev("sda/sda1", 500, "md0")
		s.dev("sda/sda2", 300, "dm-1")
		s.dev("sda/sda3", 100)
		s.dev("md0", 400, "dm-0")
		s.dev("dm-0", 390)
		s.dev("dm-1", 290)
		s.dev("sdb", 70)
		s.put(filepath.Join(s.proc, "swaps"), "Filename Type Size Used Priority\n/dev/sda3 partition 4194300 0 -2\n")
		s.put(filepath.Join(s.proc, "vmstat"), "pswpin 1\npswpout 10\n")
		ds := []settleDisk{{name: "sda", as: "sda", why: "its writes cannot be recorded", opened: "w=5"}, {name: "sdb", as: "sdb", why: "its writes cannot be recorded", opened: "w=5"}}
		return s, &settler{allHeld: true, state: func(int) string { return "w=90000" }, disks: ds, past: pastPause(s.sys, s.proc, ds)}
	}
	for what, c := range map[string]struct {
		do   func(s sysDisks)
		past string // of which disk
	}{
		"nothing": {func(s sysDisks) {}, ""},
		"a RAID set marks itself clean, a volume manager writes its own table": {func(s sysDisks) {
			s.dev("sda", 980)
			s.dev("sda/sda1", 540, "md0")
			s.dev("sda/sda2", 340, "dm-1")
			s.dev("md0", 432, "dm-0")
		}, ""},
		"swapping to a partition": {func(s sysDisks) { s.dev("sda", 1700); s.dev("sda/sda3", 900) }, ""},
		"swapping to a file": {func(s sysDisks) {
			s.dev("dm-0", 390+8*20)
			s.put(filepath.Join(s.proc, "vmstat"), fmt.Sprintf("pswpout %d\n", 10+20*4096/os.Getpagesize()))
		}, ""},
		"a database on a logical volume": {func(s sysDisks) { s.dev("dm-1", 298) }, "sda"},
		"a database on a whole disk":     {func(s sysDisks) { s.dev("sdb", 78) }, "sdb"},
	} {
		s, z := set(t)
		if what == "swapping to a file" {
			s.put(filepath.Join(s.proc, "swaps"), "Filename Type Size Used Priority\n/swapfile file 4194300 0 -2\n")
			z.past = pastPause(s.sys, s.proc, z.disks)
		}
		c.do(s)
		_, _, err := z.Step(true)
		if c.past == "" {
			if err != nil || !z.Still() {
				t.Errorf("%s: %v, still %v", what, err, z.Still())
			}
			continue
		}
		none, ok := err.(*transfer.NoRecordError)
		if !ok || !strings.Contains(none.Why, "the writes to "+c.past+" are not recorded") || !strings.Contains(none.Why, "past the pause") || z.Still() {
			t.Errorf("%s: %v, still %v", what, err, z.Still())
		}
	}
}
