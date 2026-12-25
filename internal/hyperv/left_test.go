package hyperv

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A checkpoint that could not be removed is named with the error, and taken
// away later by its id; no other checkpoint is.
func TestWhatIsLeftIsRemovedByID(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.checkpoints = []map[string]interface{}{
		{"id": "cccccccc-0000-0000-0000-000000000001", "name": "hcimig-job7-20261130T010203Z"},
		{"id": "cccccccc-0000-0000-0000-000000000002", "name": "hcimig-job8-20261130T010203Z"},
		{"id": "cccccccc-0000-0000-0000-000000000004", "name": "nightly backup"},
	}
	c, tl := client(f, &opener{})
	s := &Session{c: c, tl: tl, vm: vmID, CheckpointName: "hcimig-job7-20261130T010203Z"}
	var le *inventory.LeftError
	if err := s.leftOn("cccccccc-0000-0000-0000-000000000001", errors.New("in use")); !errors.As(err, &le) || err.Error() != "in use" {
		t.Fatalf("%v", err)
	}
	left := append(le.Left, inventory.Left{Kind: "checkpoint", Name: "nightly backup", ID: "cccccccc-0000-0000-0000-000000000004"})
	for i := 0; i < 2; i++ {
		stay, err := c.RemoveLeft(context.Background(), tl, vmID, left)
		if err != nil || len(stay) != 0 || len(f.removed) != 1 || f.removed[0] != left[0].ID || len(f.checkpoints) != 2 {
			t.Fatalf("try %d: %v stays, %v; removed %v, there %v", i+1, stay, err, f.removed, f.checkpoints)
		}
	}
	// Its id was never learned: by its name.
	if _, err := c.RemoveLeft(context.Background(), tl, vmID, []inventory.Left{{Kind: "checkpoint", Name: "hcimig-job8-20261130T010203Z"}}); err != nil || len(f.checkpoints) != 1 {
		t.Errorf("by name: %v, there %v", err, f.checkpoints)
	}
	// Nor did it get hcimig's name: one that may be it is a person's to remove,
	// and it counts as left until they have.
	unnamed := inventory.Left{Kind: "checkpoint", Name: "hcimig-job9-20261130T010203Z"}
	c.askedSave(askedCheckpoint{VM: vmID, VMName: "erp-hv", Job: "job9", Name: unnamed.Name, Asked: time.Now()})
	try := func() ([]inventory.Left, error) {
		return c.RemoveLeft(context.Background(), tl, vmID, []inventory.Left{unnamed})
	}
	f.busy = []string{"CreatingSnapshot"}
	if stay, err := try(); len(stay) != 1 || err == nil || !strings.Contains(err.Error(), "still at work") {
		t.Errorf("while Hyper-V makes it: %v stays, %v", stay, err)
	}
	f.busy, f.checkpoints = nil, append(f.checkpoints, map[string]interface{}{"id": "cccccccc-0000-0000-0000-000000000005", "name": "erp-hv - (30/11/2026 - 01:02:03)", "type": "Recovery"})
	if stay, err := try(); len(stay) != 1 || err == nil || !strings.Contains(err.Error(), "probably hcimig's") || len(f.checkpoints) != 2 {
		t.Errorf("without a name: %v stays, %v; there %v", stay, err, f.checkpoints)
	}
	f.checkpoints = f.checkpoints[:1]
	if stay, err := try(); len(stay) != 0 || err != nil {
		t.Errorf("removed by hand: %v stays, %v", stay, err)
	}
}
