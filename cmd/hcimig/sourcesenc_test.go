package main

import (
	"testing"

	"hcimig/internal/inventory"
)

// What a copy's open found encrypted, as the copy's first progress carries
// it to the manager (Report.SourceEncrypted): only the disks found
// encrypted, and nothing for a reader that does not keep it.
func TestEncFoundForTheFirstProgress(t *testing.T) {
	ps := &passSource{checkFirst: true}
	if ps.encFound() != nil {
		t.Fatal("something before any open")
	}
	ps.sawDisks(&inventory.Machine{Disks: []inventory.Disk{{Name: "Hard disk 0:0", Encrypted: "BitLocker, partition 2"}, {Name: "Hard disk 0:1"}}})
	e := ps.encFound()
	if len(e) != 1 || e["Hard disk 0:0"] != "BitLocker, partition 2" {
		t.Fatalf("%v", e)
	}
	own := &passSource{}
	own.sawDisks(&inventory.Machine{Disks: []inventory.Disk{{Name: "sda", Encrypted: "LUKS, partition 1"}}})
	if own.encFound() != nil {
		t.Fatal("a reader of its own disks sends its inventory, not this")
	}
}
