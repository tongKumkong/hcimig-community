package manager

import (
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

func vmWithDisks(t *testing.T, m *Manager, names ...string) *Node {
	t.Helper()
	var disks []inventory.Disk
	for i, n := range names {
		disks = append(disks, inventory.Disk{Index: i, Name: n, Size: int64(i+1) << 30, Boot: i == 0, Bootable: i == 0})
	}
	n, err := m.register(&RegisterReq{Kind: "agent", Name: "vc-ubuntu-G5", Machine: &inventory.Machine{Hostname: "g5", Platform: "vmware", OS: "Ubuntu 22.04", Firmware: "bios",
		CPUs: 2, MemoryMB: 2048, Disks: disks, NICs: []inventory.NIC{{Name: "Network adapter 1", MAC: "00:50:56:00:00:05"}}}}, "192.0.2.30")
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// "Disks to copy" set, and a disk added to the source later: the copy goes
// on with the chosen disks, the job's record says once that the new disk
// exists and is not copied, and the job keeps every disk it leaves out
// (the lab, 2026-12-10: Hard disk 3 was ignored without a word).
func TestDiskAddedAfterTheChoiceIsSaidOnce(t *testing.T) {
	m, _ := testManager(t)
	n := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2")
	j, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: []string{"Hard disk 1"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(j.DisksLeft) != 1 || j.DisksLeft[0].Name != "Hard disk 2" {
		t.Fatalf("left out at the set-up: %+v", j.DisksLeft)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	said := func() int {
		c := 0
		for _, l := range j.Log {
			if strings.Contains(l, "it is not copied") {
				c++
			}
		}
		return c
	}
	// The disk the person left out at the set-up is not news.
	res := &transfer.SendResult{Sent: []transfer.DiskRef{{Name: "Hard disk 1", Size: 1 << 30}}, Left: []transfer.DiskRef{{Name: "Hard disk 2", Size: 2 << 30}}}
	m.noteDisksLeft(j, res)
	if said() != 0 {
		t.Fatalf("a disk left out at the set-up was said as new: %q", j.Log)
	}
	// Hard disk 3 is added: said once, named with its size and the choice.
	res.Left = append(res.Left, transfer.DiskRef{Name: "Hard disk 3", Size: 2 << 30})
	m.noteDisksLeft(j, res)
	m.noteDisksLeft(j, res)
	if said() != 1 {
		t.Fatalf("said %d times: %q", said(), j.Log)
	}
	if l := j.Log[len(j.Log)-1]; !strings.Contains(l, "Hard disk 3 (2.0 GiB)") || !strings.Contains(l, "(Hard disk 1)") || strings.Contains(l, "Hard disk 2 (") {
		t.Fatalf("the line: %s", l)
	}
	if len(j.DisksLeft) != 2 {
		t.Fatalf("disks left: %+v", j.DisksLeft)
	}
	// An older reader that does not say what it left out changes nothing.
	m.noteDisksLeft(j, &transfer.SendResult{Sent: res.Sent})
	if len(j.DisksLeft) != 2 {
		t.Fatalf("an older reader's silence emptied the list: %+v", j.DisksLeft)
	}
}

// A chosen disk that does not exist is refused with the names asked for and
// those the source has (lab r139: `--disks "Hard disk 9"` named neither),
// also when another chosen disk does exist (it used to be dropped silently).
func TestChosenDiskThatDoesNotExistIsNamed(t *testing.T) {
	m, _ := testManager(t)
	n := vmWithDisks(t, m, "Hard disk 1", "Hard disk 2")
	for _, want := range [][]string{{"Hard disk 9"}, {"Hard disk 1", "Hard disk 9"}} {
		_, err := m.CreateJob(&Job{SourceNode: n.ID, Disks: want})
		if err == nil {
			t.Fatalf("%q: a job was made", want)
		}
		e := err.Error()
		if !strings.Contains(e, `asked for "Hard disk 9"`) || !strings.Contains(e, `"Hard disk 1" (1.0 GiB), "Hard disk 2" (2.0 GiB)`) || strings.Contains(e, `asked for "Hard disk 1"`) {
			t.Fatalf("%q: %v", want, err)
		}
	}
}
