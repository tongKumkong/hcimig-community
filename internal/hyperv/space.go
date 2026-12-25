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
	"fmt"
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

// volumes reads the volumes the given disk files lie on, each once.
func (c *Client) volumes(files []string) ([]spaceguard.Store, error) {
	look := c.cfg.VolumeSpace
	if look == nil {
		look = volumeSpace
	}
	seen := map[string]bool{}
	var out []spaceguard.Store
	dirs := map[string]bool{}
	for _, f := range files {
		d := dirOf(f)
		if d == "" || dirs[strings.ToLower(d)] {
			continue
		}
		dirs[strings.ToLower(d)] = true
		v, err := look(d)
		if err != nil {
			return nil, fmt.Errorf("hyperv: the free space of the volume of %s could not be read: %w", d, err)
		}
		name := v.Root
		if name == "" {
			name = d
		}
		if seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		out = append(out, spaceguard.Store{Name: name, Kind: "volume", Capacity: v.Capacity, Free: v.Free})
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
	return s.c.volumes(pathsOf(s.before))
}

// SpaceBefore is what the look before the checkpoint found (nil: no look).
func (s *Session) SpaceBefore() []spaceguard.Store { return s.spaceBefore }
