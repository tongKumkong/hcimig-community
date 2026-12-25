package manager

import (
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The lab, 2026-12-25: a powered-off Windows 10, started from a source image that
// was downloaded again after an update of the manager, became a second source: each
// download carries a code of its own. Its migration waited for the first one ("the
// source agent is not reporting in"), and no action gives a migration another source.
func TestStartedFromAnImageDownloadedAgain(t *testing.T) {
	disk := func(place string, size int64) inventory.Disk {
		return inventory.Disk{Name: "sda", Path: "/dev/sda", Place: place, Size: size}
	}
	const card = "fe:fc:fe:00:00:21"
	own := []inventory.Disk{disk("t10.ATA_VIRTUAL_1527364430175-0", 40<<30)}
	for _, c := range []struct {
		what  string
		was   []inventory.Disk // what the first image reported
		mac   string
		disks []inventory.Disk
		boot  bool
		from  string
		same  bool
	}{
		{"the machine", own, card, own, true, "192.0.2.91", true},
		{"its disk enlarged, another added", own, card, []inventory.Disk{disk("t10.ATA_VIRTUAL_1527364430175-1", 10<<30), disk(own[0].Place, 60<<30)}, true, "192.0.2.91", true},
		{"an older image, which says nothing of the disks", []inventory.Disk{disk("", 40<<30), disk("", 10<<30)}, card, []inventory.Disk{disk("a", 10<<30), disk("b", 40<<30)}, true, "192.0.2.91", true},
		{"the same, with a disk of another size", []inventory.Disk{disk("", 40<<30), disk("", 10<<30)}, card, []inventory.Disk{disk("a", 11<<30), disk("b", 40<<30)}, true, "192.0.2.91", false},
		{"a copy of the machine: its card, disks of its own", own, card, []inventory.Disk{disk("t10.ATA_VIRTUAL_990000000001-0", 40<<30)}, true, "192.0.2.91", false},
		{"another card", own, "fe:fc:fe:00:00:22", own, true, "192.0.2.91", false},
		{"no disk seen", nil, card, nil, true, "192.0.2.91", false},
		{"an agent installed in it", own, card, own, false, "192.0.2.91", false},
	} {
		t.Run(c.what, func(t *testing.T) {
			w := newAgainWorld(t)
			req := func(mac string, disks []inventory.Disk, boot bool) *RegisterReq {
				return &RegisterReq{Kind: "agent", Name: "WIN10", Version: "test", MACs: []string{mac}, Machine: &inventory.Machine{Hostname: "WIN10", Platform: "windows",
					BootImage: boot, Disks: disks, NICs: []inventory.NIC{{Name: "eth0", MAC: mac}}}}
			}
			first, err := w.m.registerWith(req(card, c.was, true), "192.0.2.90", w.command(""), false)
			if err != nil {
				t.Fatal(err)
			}
			j := &Job{ID: "w10", Name: "win10", State: "synced", SourceNode: first.ID, PassNo: 1}
			w.m.locked(func() {
				first.JobID, w.m.Jobs["w10"] = "w10", j
				w.m.track(j)
			})
			second := w.command("")
			if c.same {
				// The one before may still run: it is not replaced at once.
				if _, err := w.m.registerWith(req(c.mac, c.disks, c.boot), c.from, second, false); !errors.As(err, new(errEarlier)) {
					t.Fatalf("while the first reports: %v", err)
				}
			}
			w.m.locked(func() { first.LastSeen = time.Now().Add(-4 * time.Minute) })
			n, err := w.m.registerWith(req(c.mac, c.disks, c.boot), c.from, second, false)
			if err != nil {
				t.Fatal(err)
			}
			w.m.locked(func() {
				if (n == first) != c.same {
					t.Fatalf("taken for the source of the migration: %v, want %v", n == first, c.same)
				}
				if log := strings.Join(j.Log, "\n"); strings.Contains(log, "the same network card and disks") != c.same {
					t.Errorf("the migration's record: %s", log)
				}
			})
			if !c.same {
				return
			}
			// Started once more from the same download: the entry it has.
			if again, err := w.m.registerWith(req(c.mac, c.disks, c.boot), c.from, second, false); err != nil || again != first {
				t.Fatalf("the same image again: %v %v", again, err)
			}
		})
	}
}

// A machine that became a second source before the cure: started once more, it is the
// source its migration waits for.
func TestASecondEntryOfABootedSourceGivesWay(t *testing.T) {
	w := newAgainWorld(t)
	mc := &inventory.Machine{Hostname: "WIN10", Platform: "windows", BootImage: true, Disks: []inventory.Disk{{Name: "sda", Place: "p1", Size: 40 << 30}}, NICs: []inventory.NIC{{Name: "eth0", MAC: "fe:fc:fe:00:00:21"}}}
	req := func() *RegisterReq { return &RegisterReq{Kind: "agent", Name: "WIN10", Version: "test", Machine: mc} }
	old := &Node{ID: "waits", Kind: "agent", Name: "WIN10", JobID: "w10", Machine: mc, Remote: "192.0.2.90:1", LastSeen: time.Now().Add(-time.Hour), wake: make(chan struct{}, 1)}
	second := w.command("")
	n, err := w.m.registerWith(req(), "192.0.2.91", second, false)
	if err != nil {
		t.Fatal(err)
	}
	w.m.locked(func() {
		w.m.Nodes["waits"], w.m.Jobs["w10"] = old, &Job{ID: "w10", Name: "win10", State: "synced", SourceNode: "waits"}
	})
	got, err := w.m.registerWith(req(), "192.0.2.91", second, false)
	if err != nil || got != old || n == old {
		t.Fatalf("taken for %+v (%v)", got, err)
	}
}
