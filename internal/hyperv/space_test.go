package hyperv

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/spaceguard"
)

// fakeVolumes answers for the host's volumes: D:\ holds the VMs.
type fakeVolumes struct {
	mu    sync.Mutex
	free  map[string]int64 // root -> free bytes
	total int64
	asked []string
	fail  error
}

func (v *fakeVolumes) look(dir string) (Volume, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.asked = append(v.asked, dir)
	if v.fail != nil {
		return Volume{}, v.fail
	}
	root := dir[:3]
	if strings.HasPrefix(dir, `C:\ClusterStorage\Volume1\`) {
		root = `C:\ClusterStorage\Volume1\`
	}
	return Volume{Root: root, Capacity: v.total, Free: v.free[root]}, nil
}

func (v *fakeVolumes) set(root string, free int64) {
	v.mu.Lock()
	v.free[root] = free
	v.mu.Unlock()
}

const hvGiB = int64(1) << 30

func spaceClient(f *fakeHV, o *opener, v *fakeVolumes) *Client {
	c, _ := client(f, o)
	c.cfg.VolumeSpace = v.look
	return c
}

// No checkpoint is taken of a running VM whose volume is under the floor.
func TestNoCheckpointOnAFullVolume(t *testing.T) {
	f := newFake(t, 2, "Running")
	v := &fakeVolumes{free: map[string]int64{`D:\`: 30 * hvGiB}, total: 1000 * hvGiB}
	c := spaceClient(f, &opener{}, v)
	s, err := c.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}})
	var low *spaceguard.LowError
	if s != nil || !errors.As(err, &low) {
		t.Fatalf("Open on a volume with 30 of 1000 GiB free must be refused: %v", err)
	}
	if low.Store.Name != `D:\` || low.Store.Kind != "volume" || low.Store.Free != 30*hvGiB || low.Floor != 50*hvGiB || low.VM != "erp-hv" {
		t.Fatalf("refusal: %+v", low)
	}
	msg := err.Error()
	for _, want := range []string{`volume "D:\" has 30.0 GiB free of 1000.0 GiB`, `No checkpoint of "erp-hv" was taken`} {
		if !strings.Contains(msg, want) {
			t.Errorf("the reason must say %q:\n%s", want, msg)
		}
	}
	if !spaceguard.IsShort(msg) || strings.Contains(msg, "snapshot was taken") {
		t.Errorf("text: %s", msg)
	}
	if strings.Contains(f.opList(), "checkpoint") {
		t.Fatalf("a checkpoint was asked for all the same: %s", f.opList())
	}
	// Both disks lie in one folder: the volume is asked about once.
	if len(v.asked) != 1 {
		t.Fatalf("asked %v", v.asked)
	}
	// The final copy of a cutover says so.
	_, err = c.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}, Final: true})
	if !errors.As(err, &low) || !low.Final || !strings.Contains(err.Error(), "The cutover did not happen") {
		t.Fatalf("a final copy's refusal: %v", err)
	}
	if err := c.CheckSpace(context.Background(), vmID, spaceguard.Config{}, true); !errors.As(err, &low) || !low.Final {
		t.Fatalf("the look before a final copy: %v", err)
	}
}

// Room: the checkpoint is taken, and the volume can be looked at for as
// long as it is held, not after.
func TestVolumeWatchedWhileTheCheckpointIsHeld(t *testing.T) {
	f := newFake(t, 2, "Running")
	v := &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB}, total: 1000 * hvGiB}
	c := spaceClient(f, &opener{}, v)
	s, err := c.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	if b := s.SpaceBefore(); len(b) != 1 || b[0].Free != 400*hvGiB {
		t.Fatalf("before: %+v", b)
	}
	v.set(`D:\`, 45*hvGiB)
	st, err := s.Space()
	if err != nil || len(st) != 1 || st[0].Free != 45*hvGiB || st[0].Name != `D:\` {
		t.Fatalf("during: %+v %v", st, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Space(); st != nil || err != nil {
		t.Fatalf("after the checkpoint is removed: %v %v", st, err)
	}
}

// A VM that is off is read without a checkpoint that grows: a full volume
// does not stop its copy, and the volume is not even asked about.
func TestOffVMIsNotConcerned(t *testing.T) {
	f := newFake(t, 1, "Off")
	v := &fakeVolumes{free: map[string]int64{`D:\`: hvGiB}, total: 1000 * hvGiB}
	c := spaceClient(f, &opener{}, v)
	s, err := c.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("a VM that is off is copied whatever its volume's free space: %v", err)
	}
	defer s.Close()
	if st, _ := s.Space(); st != nil || s.SpaceBefore() != nil || len(v.asked) != 0 {
		t.Fatalf("the volume was looked at for a VM that is off: %v", v.asked)
	}
	if err := c.CheckSpace(context.Background(), vmID, spaceguard.Config{}, true); err != nil {
		t.Fatal(err)
	}
}

// Windows does not answer: the copy runs, and says that it ran without the
// look.
func TestVolumeLookThatFails(t *testing.T) {
	f := newFake(t, 2, "Running")
	v := &fakeVolumes{free: map[string]int64{}, total: 0, fail: errors.New("Access is denied.")}
	c := spaceClient(f, &opener{}, v)
	s, err := c.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatalf("a look that cannot be made is not a refusal: %v", err)
	}
	defer s.Close()
	said := false
	for _, n := range s.Machine.Notes {
		if strings.Contains(n, "could not be read") && strings.Contains(n, "without hcimig's look") {
			said = true
		}
	}
	if !said || s.SpaceBefore() != nil {
		t.Fatalf("notes: %q", s.Machine.Notes)
	}
}

// When a machine is added: a note for a running VM on a volume under the
// floor, with the mounted folder of a cluster shared volume as its name.
func TestInventoryNoteForAVolume(t *testing.T) {
	f := newFake(t, 2, "Running")
	f.drives = []map[string]interface{}{
		f.drive("SCSI", 0, 0, `C:\ClusterStorage\Volume1\erp-hv\data.vhdx`, 3<<20),
		f.drive("SCSI", 0, 1, `D:\VMs\erp-hv\data-boot.vhdx`, 2<<20),
	}
	v := &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB, `C:\ClusterStorage\Volume1\`: 12 * hvGiB}, total: 1000 * hvGiB}
	c := spaceClient(f, &opener{}, v)
	m, err := c.Inventory(context.Background(), vmID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range m.Notes {
		if strings.Contains(n, "free of") {
			t.Fatalf("no floor given yet: %q", n)
		}
	}
	c.SetSpace(&spaceguard.Config{})
	if m, err = c.Inventory(context.Background(), vmID); err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, n := range m.Notes {
		if strings.Contains(n, `volume "C:\ClusterStorage\Volume1\" has 12.0 GiB free of 1000.0 GiB`) {
			found++
		}
		if strings.Contains(n, `"D:\"`) {
			t.Fatalf("a volume with room is not noted: %q", n)
		}
	}
	if found != 1 {
		t.Fatalf("notes: %q", m.Notes)
	}
}

// A VM without change tracking gets a standard checkpoint, and that writes the
// VM's memory to the folder for checkpoint files at once: the system drive of
// the host, unless somebody moved it. Nobody looked at that volume.
func TestRoomForTheMemoryOfAStandardCheckpoint(t *testing.T) {
	for _, c := range []struct {
		what       string
		vm         map[string]interface{}
		freeC      int64
		refused    bool
		sharesDisk bool
	}{
		{what: "a full system drive", vm: map[string]interface{}{}, freeC: 55, refused: true},
		{what: "room for the memory", vm: map[string]interface{}{}, freeC: 60},
		{what: "dynamic memory has grown", vm: map[string]interface{}{"memory_assigned": 64 * hvGiB}, freeC: 100, refused: true},
		{what: "never a standard checkpoint", vm: map[string]interface{}{"checkpoint_type": "ProductionOnly"}, freeC: 1},
		{what: "change tracking: no memory is written", vm: map[string]interface{}{"version": "9.0"}, freeC: 1},
		{what: "beside the disks", vm: map[string]interface{}{"snapshot_path": `D:\VMs\erp-hv`}, freeC: 1, sharesDisk: true},
	} {
		f := newFake(t, 2, "Running")
		f.vm["version"], f.vm["snapshot_path"], f.vm["checkpoint_type"] = "7.0", `C:\ProgramData\Microsoft\Windows\Hyper-V`, "Production"
		for k, x := range c.vm {
			f.vm[k] = x
		}
		v := &fakeVolumes{free: map[string]int64{`D:\`: 500 * hvGiB, `C:\`: c.freeC * hvGiB}, total: 1000 * hvGiB}
		cl := spaceClient(f, &opener{}, v)
		// The look before a cutover does anything to the source, and the one
		// before the checkpoint.
		err := cl.CheckSpace(context.Background(), vmID, spaceguard.Config{}, true)
		var low *spaceguard.LowError
		if errors.As(err, &low) != c.refused {
			t.Errorf("%s: before a cutover: %v", c.what, err)
		}
		if c.vm["version"] != nil {
			continue // rct_test.go has the host for these
		}
		s, err := cl.Open(context.Background(), vmID, Options{Job: "j", Space: &spaceguard.Config{}})
		if s != nil {
			defer s.Close()
		}
		if errors.As(err, &low) != c.refused || err != nil && !c.refused {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		if c.refused {
			if low.Store.Name != `C:\` || !strings.Contains(err.Error(), "for the memory of this VM, which its checkpoint writes there") {
				t.Errorf("%s: %v", c.what, err)
			}
			if strings.Contains(f.opList(), "checkpoint") {
				t.Errorf("%s: a checkpoint was asked for all the same", c.what)
			}
		}
		if c.sharesDisk && (len(s.SpaceBefore()) != 1 || s.SpaceBefore()[0].Free != 492*hvGiB) {
			t.Errorf("%s: what the forecast starts from: %+v", c.what, s.SpaceBefore())
		}
	}
}
