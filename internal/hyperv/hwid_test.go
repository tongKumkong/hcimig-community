package hyperv

import (
	"context"
	"strings"
	"testing"
)

// The hardware id of a VM is its BIOSGUID, which its Windows shows. Generation 1 has an
// old table, where a Linux writes it the other way round.
func TestInventoryHardwareID(t *testing.T) {
	const id = "7aa01942-eefe-09d5-5fb8-4b7e5c2d92c5"
	for _, c := range []struct {
		gen  int
		says interface{}
		want string
	}{{2, "{7AA01942-EEFE-09D5-5FB8-4B7E5C2D92C5}", id}, {1, "{7AA01942-EEFE-09D5-5FB8-4B7E5C2D92C5}", id}, {2, "", ""}, {2, nil, ""}} {
		f := newFake(t, c.gen, "Off")
		if c.says != nil {
			f.vm["bios_guid"] = c.says
		}
		cl, _ := client(f, &opener{})
		m, err := cl.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		if (m.HardwareID == nil) != (c.want == "") || m.HardwareID != nil && (m.HardwareID.UUID != c.want || m.HardwareID.Old != (c.gen == 1)) {
			t.Errorf("generation %d, %v: %+v", c.gen, c.says, m.HardwareID)
		}
	}
	if s := scriptInventory(vmID); !strings.Contains(s, "SELECT BIOSGUID FROM Msvm_VirtualSystemSettingData") || !strings.Contains(s, "bios_guid=$bid") {
		t.Fatalf("the inventory script does not ask for it:\n%s", s)
	}
}
