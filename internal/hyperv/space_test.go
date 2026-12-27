package hyperv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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

// A volume can lie in a virtual disk file that is mounted on the host. On such a
// volume a request got lost in Windows' own driver twice while a copy read the
// disk (a real host, 2026-12-26), and the VM stood still until the host was
// restarted. Said where the machine is added, not when it has happened.
func TestAVolumeInsideAVirtualDiskFileIsSaid(t *testing.T) {
	f := newFake(t, 3, "Running")
	f.drives = []map[string]interface{}{
		f.drive("SCSI", 0, 0, `D:\VMs\erp-hv\data-boot.vhdx`, 2<<20),
		f.drive("SCSI", 0, 1, `T:\vms\erp-hv\data.vhdx`, 3<<20),
		f.drive("SCSI", 0, 2, `T:\vms\erp-hv\log.vhdx`, 3<<20),
	}
	c := spaceClient(f, &opener{}, &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB, `T:\`: 400 * hvGiB}, total: 1000 * hvGiB})
	var asked []string
	c.cfg.VolumeInFile = func(root string) bool { asked = append(asked, root); return root == `T:\` }
	said := func() (out []string) {
		m, err := c.Inventory(context.Background(), vmID)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range m.Notes {
			if strings.Contains(n, "virtual disk file") {
				out = append(out, n)
			}
		}
		return out
	}
	want := `The volume "T:\" is a virtual disk file itself, mounted on this host. A running VM on it can stand still while it is copied, until the host is restarted. Move the VM's files to an ordinary volume first, or use the agent inside the VM`
	if got := said(); len(got) != 1 || got[0] != want {
		t.Fatalf("notes: %q", got)
	}
	if len(asked) != 2 {
		t.Errorf("each volume is asked once: %q", asked)
	}
	// The page knows the sentence, so that it is there in Thai too.
	page, err := os.ReadFile(filepath.Join("..", "manager", "web", "i18n.js"))
	if err != nil {
		t.Fatal(err)
	}
	row := "'ms.hvInFile': '" + strings.NewReplacer(`T:\`, "{vol}", "'", `\'`).Replace(want) + "',"
	if !strings.Contains(string(page), row) || strings.Count(string(page), "'ms.hvInFile': '") != 2 {
		t.Errorf("i18n.js does not hold it in both languages: %s", row)
	}
	// Nothing stands still when the VM is off.
	f.state = "Off"
	if got := said(); len(got) != 0 {
		t.Fatalf("a VM that is off: %q", got)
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

// What the removal of the checkpoint can need: a disk file that grows on demand
// gets larger by up to the size of the checkpoint's file, as far as it is not at
// its full size yet. Only where the next copy can go on from here: elsewhere
// it would begin at the first block, and a final copy is not ended for it.
func TestSpaceSaysWhatTheMergeCanNeed(t *testing.T) {
	const boot = `D:\VMs\erp-hv\data-boot.vhdx`
	size := func(files map[string]int64) func(string) (int64, error) {
		return func(p string) (int64, error) {
			if n, ok := files[p]; ok {
				return n, nil
			}
			if strings.HasSuffix(p, ".avhdx") {
				p = p[:strings.LastIndex(p, "_")] + ".avhdx"
			}
			if n, ok := files[p]; ok {
				return n, nil
			}
			return 0, errors.New("not found")
		}
	}
	const data, dataCP, bootCP = `D:\VMs\erp-hv\data.vhdx`, `D:\VMs\erp-hv\data.avhdx`, `D:\VMs\erp-hv\data-boot.avhdx`
	for _, c := range []struct {
		what    string
		version string
		final   bool
		files   map[string]int64 // KiB
		want    int64
	}{
		{"both files grow on demand", "9.0", false, map[string]int64{data: 1000, dataCP: 700, boot: 500, bootCP: 300}, 1000},
		{"one has little left to grow, one is at its full size", "9.0", false, map[string]int64{data: 3<<10 - 100, dataCP: 700, boot: 2<<10 + 4, bootCP: 300}, 100},
		{"the size of one is not known", "9.0", false, map[string]int64{data: 1000, dataCP: 700, bootCP: 300}, 700},
		{"no change tracking: the next copy would begin at the first block", "5.0", false, map[string]int64{data: 1000, dataCP: 700, boot: 500, bootCP: 300}, 0},
		{"a final copy", "9.0", true, map[string]int64{data: 1000, dataCP: 700, boot: 500, bootCP: 300}, 0},
	} {
		r := newRCTFake(t, "Running")
		r.vm["version"] = c.version
		cl := rctClient(r, t.TempDir())
		v := &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB}, total: 1000 * hvGiB}
		for f := range c.files {
			c.files[f] <<= 10
		}
		cl.cfg.VolumeSpace, cl.cfg.FileSize = v.look, size(c.files)
		s, err := cl.Open(context.Background(), vmID, Options{Job: "job-a", Final: c.final, Space: &spaceguard.Config{}})
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		st, err := s.Space()
		s.Close()
		if err != nil || len(st) != 1 || st[0].Free != 400*hvGiB || st[0].Merge != c.want<<10 {
			t.Errorf("%s: %+v %v, want %d KiB", c.what, st, err, c.want)
		}
		if b := s.SpaceBefore(); len(b) != 1 || b[0].Merge != 0 {
			t.Errorf("%s: before there is a checkpoint: %+v", c.what, b)
		}
	}
}

// What the last merge did not make the disk's file grow by, the VM had written
// over older data. It is taken to do so again, and only what goes beyond that
// can need room.
func TestWhatAMergeNeededIsKnownToTheNextCopy(t *testing.T) {
	type copied struct{ holds, wants, grew int64 } // KiB: its checkpoint; what the merge can need; what it needed
	for _, c := range []struct {
		what   string
		copies []copied
	}{
		{"a database writes the same blocks again, also after a copy that broke off at once", []copied{{700, 700, 0}, {100, 0, 0}, {700, 0, 0}}},
		{"a little of it was new, and then more", []copied{{700, 700, 100}, {900, 300, 0}}},
		{"all of it is new each time", []copied{{700, 700, 700}, {700, 700, 700}}},
		{"it writes over what it has, and then only new data", []copied{{700, 700, 0}, {700, 0, 700}, {700, 700, 0}}},
		{"the merge of another program came between", []copied{{700, 700, 1100}, {600, 600, 0}}},
		{"the file was made smaller since: nothing can be told", []copied{{700, 700, -200}, {700, 700, 0}}},
	} {
		cl := rctClient(newRCTFake(t, "Running"), t.TempDir())
		v := &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB}, total: 1000 * hvGiB}
		own, holds := int64(1000), int64(0)
		cl.cfg.VolumeSpace = v.look
		cl.cfg.FileSize = func(p string) (int64, error) {
			switch {
			case strings.Contains(p, "boot"):
				return 0, errors.New("not looked at here")
			case strings.HasSuffix(p, ".avhdx"):
				return holds << 10, nil
			}
			return own << 10, nil
		}
		for i, n := range c.copies {
			holds = n.holds
			s, err := cl.Open(context.Background(), vmID, Options{Job: "job-a", Space: &spaceguard.Config{}})
			if err != nil {
				t.Fatalf("%s: copy %d: %v", c.what, i+1, err)
			}
			st, err := s.Space()
			if err != nil || len(st) != 1 || st[0].Merge != n.wants<<10 {
				t.Errorf("%s: copy %d: %+v %v, want %d KiB", c.what, i+1, st, err, n.wants)
			}
			s.Close()
			own += n.grew
		}
	}
}
