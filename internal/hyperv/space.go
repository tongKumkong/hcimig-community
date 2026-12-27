package hyperv

// The free space of the volumes a checkpoint grows on (internal/spaceguard).
//
// A running VM is read from a checkpoint: from that moment every write of
// the guest goes into a new .avhdx file next to the disk's own file, and
// it grows for as long as the copy runs. A volume that fills up pauses
// every VM with a disk on it. The reader runs on the host, so the look is
// a call of Windows about the folder of each disk file, not PowerShell: it
// costs nothing, and it is right for a drive letter, a mounted folder, a
// cluster shared volume and a share alike.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"

	"hcimig/internal/spaceguard"
)

// Volume is the answer about the volume a folder lies on.
type Volume struct {
	// Root: where the volume is mounted ("D:\", "C:\ClusterStorage\Volume1\",
	// "\\fs01\vms\"); "" when Windows does not say.
	Root           string
	Capacity, Free int64
}

// dirOf: the folder of a disk file, whatever the system this code runs on
// (the tests run elsewhere than on Windows).
func dirOf(file string) string {
	if i := strings.LastIndexAny(file, `\/`); i > 0 {
		return file[:i+1]
	}
	return filepath.Dir(file)
}

// volumeOf reads the volume a disk file lies on.
func (c *Client) volumeOf(file string) (spaceguard.Store, error) {
	look := c.cfg.VolumeSpace
	if look == nil {
		look = volumeSpace
	}
	d := dirOf(file)
	v, err := look(d)
	if err != nil {
		return spaceguard.Store{}, fmt.Errorf("hyperv: the free space of the volume of %s could not be read: %w", d, err)
	}
	name := v.Root
	if name == "" {
		name = d
	}
	return spaceguard.Store{Name: name, Kind: "volume", Capacity: v.Capacity, Free: v.Free}, nil
}

// volumes reads the volumes the given disk files lie on, each once.
func (c *Client) volumes(files []string) ([]spaceguard.Store, error) {
	seen := map[string]bool{}
	var out []spaceguard.Store
	dirs := map[string]bool{}
	for _, f := range files {
		d := dirOf(f)
		if d == "" || dirs[strings.ToLower(d)] {
			continue
		}
		dirs[strings.ToLower(d)] = true
		v, err := c.volumeOf(f)
		if err != nil {
			return nil, err
		}
		if seen[strings.ToLower(v.Name)] {
			continue
		}
		seen[strings.ToLower(v.Name)] = true
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// checkpointVolumes reads the volumes that a checkpoint of the running VM v
// needs room on: those of its disk files, and, for a VM without change
// tracking, that of its folder for checkpoint files. Such a VM gets a standard
// checkpoint, and that writes the whole memory of the VM there at once: 64 GiB
// for a database server, on the system drive of the host unless somebody moved
// the folder. ("Production" falls back to a standard one when the guest does
// not play along; only "ProductionOnly" never does.)
func (c *Client) checkpointVolumes(v *psVMInfo, files []string) ([]spaceguard.Store, error) {
	stores, err := c.volumes(files)
	if err != nil || v.SnapshotPath == "" || rctUsable(v) || strings.EqualFold(v.CheckpointType, "ProductionOnly") {
		return stores, err
	}
	at, err := c.volumes([]string{strings.TrimRight(v.SnapshotPath, `\/`) + `\memory`})
	if err != nil || len(at) != 1 {
		return stores, nil // the disks' volumes are known: that look counts
	}
	mem := int64(v.Memory)
	if a := int64(v.Assigned); a > mem {
		mem = a // dynamic memory
	}
	for i := range stores {
		if strings.EqualFold(stores[i].Name, at[0].Name) {
			stores[i].Memory = mem
			return stores, nil
		}
	}
	at[0].Memory = mem
	return append(stores, at[0]), nil
}

func pathsOf(m map[string]string) []string {
	var out []string
	for _, p := range m {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// SetSpace gives the client the floor for the notes of Inventory (nil: no
// notes).
func (c *Client) SetSpace(cfg *spaceguard.Config) {
	if cfg == nil {
		c.space.Store((*spaceguard.Config)(nil))
		return
	}
	cp := *cfg
	c.space.Store(&cp)
}

func (c *Client) spaceConfig() *spaceguard.Config {
	cfg, _ := c.space.Load().(*spaceguard.Config)
	return cfg
}

// spaceNotes: a line for each volume under the floor that a running VM has
// a disk on (shown when a machine is added).
func (c *Client) spaceNotes(v *psVMInfo, plans []diskPlan) []string {
	cfg := c.spaceConfig()
	if cfg == nil || !isRunning(v.State) {
		return nil
	}
	var files []string
	for _, p := range plans {
		if p.skip == "" {
			files = append(files, p.d.Path)
		}
	}
	stores, err := c.checkpointVolumes(v, files)
	if err != nil {
		return nil
	}
	var notes []string
	for _, s := range stores {
		if n := spaceguard.Note(*cfg, s); n != "" {
			notes = append(notes, n)
		}
	}
	return notes
}

// inFileNotes: a line for each volume that holds a disk of a running VM and lies
// in a virtual disk file itself, mounted on this host. Each read of such a disk
// goes through Windows' driver for virtual disk files twice. Twice on a real host
// that driver never answered a request while a copy read under load: the copy and
// the VM stood still until the host was restarted (2026-12-26; not in more than 40
// other copies there, and never on an ordinary volume).
func (c *Client) inFileNotes(v *psVMInfo, plans []diskPlan) (notes []string) {
	if !isRunning(v.State) {
		return nil
	}
	in := c.cfg.VolumeInFile
	if in == nil {
		in = volumeInFile
	}
	seen := map[string]bool{}
	for _, p := range plans {
		if p.skip != "" {
			continue
		}
		vol, err := c.volumeOf(p.d.Path)
		if err != nil || seen[strings.ToLower(vol.Name)] {
			continue
		}
		seen[strings.ToLower(vol.Name)] = true
		if in(vol.Name) {
			notes = append(notes, fmt.Sprintf("The volume \"%s\" is a virtual disk file itself, mounted on this host. A running VM on it can stand still while it is copied, until the host is restarted. Move the VM's files to an ordinary volume first, or use the agent inside the VM", vol.Name))
		}
	}
	return notes
}

// CheckSpace looks at the volumes a checkpoint of the VM would grow on,
// before anything is done for a copy: a *spaceguard.LowError when one is
// under the floor and the VM runs. A look that cannot be made is not a
// refusal.
func (c *Client) CheckSpace(ctx context.Context, id string, cfg spaceguard.Config, final bool) error {
	v, err := c.info(ctx, nil, id)
	if err != nil || !isRunning(v.State) {
		return nil
	}
	_, plans := machine(v)
	var files []string
	for _, p := range plans {
		if p.skip == "" {
			files = append(files, p.d.Path)
		}
	}
	stores, err := c.checkpointVolumes(v, files)
	if err != nil {
		return nil
	}
	if low := spaceguard.CheckBefore(cfg, v.Name, stores); low != nil {
		low.Final, low.SnapWord = final, "checkpoint"
		return low
	}
	return nil
}

// Space reads the free space of the volumes this session's checkpoint grows
// on. nil when nothing grows: no checkpoint, a VM that is off (its
// checkpoint stays empty), or a session that is closed.
func (s *Session) Space() ([]spaceguard.Store, error) {
	if !s.taken || !s.Running || atomic.LoadInt32(&s.closed) == 1 {
		return nil, nil
	}
	stores, err := s.c.volumes(pathsOf(s.before))
	if err == nil && s.RCT && !s.final {
		s.mergeRoom(stores)
	}
	return stores, err
}

// lastMerge: the sizes of a disk's own file and of its checkpoint's when the
// checkpoint was given up to be merged.
type lastMerge struct{ own, diff int64 }

// sizes reads both files of a disk; ok is false when one cannot be read. file is
// its own: the first of the chain that Hyper-V has not merged away meanwhile
// (AskPart), into which the checkpoint's is merged.
func (s *Session) sizes(d *Disk) (file string, own, diff int64, ok bool) {
	size := s.c.cfg.FileSize
	if size == nil {
		size = fileSize
	}
	err := errors.New("no file")
	for _, file = range d.chain() {
		if own, err = size(file); err == nil {
			break
		}
	}
	if err != nil {
		return "", 0, 0, false
	}
	diff, err = size(s.diffs[d.slot])
	return file, own, diff, err == nil
}

// noteMerge keeps the sizes from before the merge, for the next copy's
// mergeRoom. A checkpoint that held little (a copy that broke off at once) says
// nothing about a large one: what is known of that stays.
func (s *Session) noteMerge() {
	s.c.mergeMu.Lock()
	defer s.c.mergeMu.Unlock()
	if s.c.merges == nil {
		s.c.merges = map[string]lastMerge{}
	}
	for _, d := range s.disks {
		file, own, diff, ok := s.sizes(d)
		if file = strings.ToLower(file); ok && diff >= s.c.merges[file].diff/2 {
			s.c.merges[file] = lastMerge{own, diff}
		}
	}
}

// mergeRoom adds to each volume the most that removing this session's checkpoint
// can need there. Hyper-V writes what the VM wrote since then into the disk's own
// file, and deletes the checkpoint's file when that is done. A disk file that
// grows on demand is larger by then: by no more than the checkpoint's file, and by
// no more than it lacks to its full size. With less free than that the volume can
// fill up during the merge, which pauses every VM on it, and the merge itself
// fails.
//
// How much it will be cannot be told from here: what the VM wrote over older data
// needs nothing. So the most counts, until a merge has shown it: as much as the
// last checkpoint held and the disk's file did not grow by was written over, and
// is taken to be again. Without that a database, which fills its checkpoint with
// the same blocks each time, would be ended at the same size at every part of
// its copy.
//
// Only for a VM with change tracking: its next copy goes on from where this one
// is ended. Another would begin at the first block, for a room that is most
// often not needed; there the floor stands alone.
func (s *Session) mergeRoom(stores []spaceguard.Store) {
	for _, d := range s.disks {
		file, own, need, ok := s.sizes(d)
		if !ok {
			continue
		}
		s.c.mergeMu.Lock()
		last := s.c.merges[strings.ToLower(file)]
		s.c.mergeMu.Unlock()
		if grew := own - last.own; grew >= 0 && grew < last.diff {
			need -= last.diff - grew
		}
		if grow := d.info.Size - own; need > grow {
			need = grow
		}
		if need <= 0 {
			continue
		}
		v, err := s.c.volumeOf(file)
		if err != nil {
			continue
		}
		for i := range stores {
			if strings.EqualFold(stores[i].Name, v.Name) {
				stores[i].Merge += need
			}
		}
	}
}

func fileSize(path string) (int64, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return st.Size(), nil
}

// SpaceBefore is what the look before the checkpoint found (nil: no look).
func (s *Session) SpaceBefore() []spaceguard.Store { return s.spaceBefore }
