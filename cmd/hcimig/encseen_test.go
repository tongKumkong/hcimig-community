package main

import (
	"testing"

	"hcimig/internal/inventory"
)

// A reader through the platform looks at its VM without opening a disk, so
// its inventory never said that a disk holds a BitLocker volume: the lab
// (2026-12-11, Hyper-V) saw the first word of it at the cutover. What a
// copy found is now put into every later inventory, and the copy asks for
// it to be sent.
func TestReaderInventoryCarriesWhatACopyFoundEncrypted(t *testing.T) {
	ps := &passSource{checkFirst: true}
	look := func() *inventory.Machine {
		return &inventory.Machine{Platform: "hyperv", Disks: []inventory.Disk{{Name: "Hard disk 0:0"}, {Name: "Hard disk 0:1"}}}
	}
	if m := ps.withSeen(look()); m.Disks[0].Encrypted != "" {
		t.Fatalf("before any copy: %+v", m.Disks)
	}
	opened := &inventory.Machine{Platform: "hyperv", Disks: []inventory.Disk{
		{Name: "Hard disk 0:0", Encrypted: "BitLocker, partition 3"}, {Name: "Hard disk 0:1", Encrypted: "BitLocker suspended, partition 2"}}}
	ps.sawDisks(opened)
	if !ps.encNews.Swap(false) {
		t.Fatal("a copy that found encrypted volumes does not ask for the inventory to be sent")
	}
	m := ps.withSeen(look())
	if m.Disks[0].Encrypted != "BitLocker, partition 3" || m.Disks[1].Encrypted != "BitLocker suspended, partition 2" {
		t.Fatalf("the inventory after the copy: %+v", m.Disks)
	}
	// The next copy finds the same: nothing new to send.
	ps.sawDisks(opened)
	if ps.encNews.Load() {
		t.Fatal("the same finding again is news")
	}
	// Decrypted on the source since: said too.
	ps.sawDisks(&inventory.Machine{Disks: []inventory.Disk{{Name: "Hard disk 0:0"}, {Name: "Hard disk 0:1", Encrypted: "BitLocker suspended, partition 2"}}})
	if !ps.encNews.Load() || ps.withSeen(look()).Disks[0].Encrypted != "" {
		t.Fatal("a volume no longer encrypted is not said")
	}
	// A machine's own agent reads its disks itself: nothing is kept.
	own := &passSource{}
	own.sawDisks(opened)
	if own.encNews.Load() || own.withSeen(look()).Disks[0].Encrypted != "" {
		t.Fatal("an agent's own disks went through the reader's memory")
	}
}
