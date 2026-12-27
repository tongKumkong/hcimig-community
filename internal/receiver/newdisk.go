package receiver

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/source"
	"hcimig/internal/transfer"
)

// The disks that the new VM gets new and empty (inventory/newdisk.go) are made at
// every adaptation, before it looks at any disk: `hcimig new-disks JOB`, called by
// finalize.sh. What an earlier start of the new VM left on them is gone then.

// mkfsLimit: how long the making of one file system may take. The source is off.
const mkfsLimit = 10 * time.Minute

// NewDisks makes those of a job file (FinalizeJob) and prints a line for each:
// "made N DEVICE what" or "failed N DEVICE why", N as the job counts its disks. For a
// volume on one that is made whose first folder could not get the rights that it had:
// "rights N DEVICE which and why".
func NewDisks(job string, out io.Writer) error {
	b, err := os.ReadFile(job)
	if err != nil {
		return err
	}
	var j FinalizeJob
	if err := json.Unmarshal(b, &j); err != nil {
		return err
	}
	if j.Machine == nil {
		return errors.New("the job names no machine")
	}
	for _, t := range j.Targets {
		if t.Disk < 0 || t.Disk >= len(j.Machine.Disks) || j.Machine.Disks[t.Disk].New == nil {
			continue
		}
		open, err := makeNew(t.Device, t.Size, j.Machine.Disks[t.Disk].New)
		if err != nil {
			fmt.Fprintf(out, "failed %d %s %s\n", t.Disk, t.Device, strings.Join(strings.Fields(err.Error()), " "))
			continue
		}
		var what []string
		for _, f := range j.Machine.Disks[t.Disk].New.FS {
			l := f.Kind
			if f.Label != "" {
				l += fmt.Sprintf(" %q", f.Label)
			}
			what = append(what, l+" "+f.ID)
		}
		fmt.Fprintf(out, "made %d %s %s\n", t.Disk, t.Device, strings.Join(what, ", "))
		for _, l := range open {
			fmt.Fprintf(out, "rights %d %s %s\n", t.Disk, t.Device, strings.Join(strings.Fields(l), " "))
		}
	}
	return nil
}

// makeNew writes the partition table as it stood on the source, and each file
// system through a loop device that begins where its partition does: the kernel
// need not have seen the new table for that. open: the volumes whose first folder has the
// rights of a new one, and why.
func makeNew(dev string, size int64, d *inventory.NewDisk) (open []string, err error) {
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// What marks a disk, a volume or a file system lies at either end of it.
	const edge = 1 << 20
	clear := func(at, n int64) error {
		for _, from := range []int64{at, at + n - edge} {
			if from < at {
				from = at
			}
			b := make([]byte, edge)
			if most := at + n - from; most < edge {
				b = b[:most]
			}
			if _, err := f.WriteAt(b, from); err != nil {
				return err
			}
		}
		return nil
	}
	if err := clear(0, size); err != nil {
		return nil, err
	}
	for _, p := range d.FS {
		if p.At < 0 || p.Size <= 0 || p.At > size-p.Size {
			return nil, errors.New("this disk is smaller than the one it stands for")
		}
		if err := clear(p.At, p.Size); err != nil {
			return nil, err
		}
	}
	for _, p := range d.Table {
		if p.N < int64(len(p.Data)) || p.N > edge || p.At < 0 || p.At > size-p.N {
			return nil, errors.New("this disk is smaller than the one it stands for")
		}
		if _, err := f.WriteAt(append(p.Data, make([]byte, p.N-int64(len(p.Data)))...), p.At); err != nil {
			return nil, err
		}
	}
	if err := f.Sync(); err != nil {
		return nil, err
	}
	for _, p := range d.FS {
		why, err := makeFS(dev, p)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", p.Kind, err)
		}
		if why != "" {
			which := fmt.Sprintf("the volume of %s", transfer.Human(p.Size))
			if p.Label != "" {
				which = fmt.Sprintf("the volume %q (%s)", p.Label, transfer.Human(p.Size))
			}
			open = append(open, which+": "+why)
		}
	}
	return open, f.Sync()
}

func tool(prog string, args ...string) (string, error) {
	c := exec.Command(prog, args...)
	c.Env = append(os.Environ(), "LC_ALL=C")
	t := time.AfterFunc(mkfsLimit, func() { c.Process.Kill() })
	defer t.Stop()
	b, err := c.CombinedOutput()
	out := strings.TrimSpace(string(b))
	if err != nil {
		if l := strings.Split(out, "\n"); out != "" {
			return out, fmt.Errorf("%s: %v: %s", prog, err, l[len(l)-1])
		}
		return out, fmt.Errorf("%s: %v", prog, err)
	}
	return out, nil
}

// makeFS makes one. open: why its first folder has the rights of a new volume (NTFS).
func makeFS(dev string, f inventory.NewFS) (open string, err error) {
	loop, err := tool("losetup", "-f", "--show", "-o", fmt.Sprint(f.At), "--sizelimit", fmt.Sprint(f.Size), dev)
	if err != nil {
		return "", err
	}
	defer func() {
		if _, e := tool("losetup", "-d", loop); err == nil {
			err = e
		}
	}()
	usage := ""
	if f.Kind == "xfs" {
		usage, _ = tool("mkfs.xfs") // without a disk it says what it knows
	}
	for _, c := range mkfsCommands(f, loop, usage) {
		if _, err := tool(c[0], c[1:]...); err != nil {
			return "", err
		}
	}
	if f.Mode != 0 && (f.Mode != 0o755 || f.UID != 0 || f.GID != 0) {
		if err := ownRoot(loop, f); err != nil {
			return "", err
		}
	}
	switch {
	case f.Kind != "ntfs":
	case len(f.Rights) > 0:
		if err := giveRights(loop, f.Rights); err != nil {
			open = err.Error()
		}
	case f.NoRights != "":
		open = "they could not be read on the source: " + f.NoRights
	default:
		open = "the program that read the source was too old to say what they were"
	}
	// Read back by the reader's own rules: a system that is older than this
	// program cannot open what has more than it knows.
	made, err := source.DescribeFS(loop, f.Size)
	if err != nil {
		return "", fmt.Errorf("what was made could not be read: %v", err)
	}
	if made != nil {
		if open == "" && !bytes.Equal(made.Rights, f.Rights) {
			open = "they were set, and read again they are others. " + made.NoRights
		}
		made.Rights, f.Rights = nil, nil // too long for the line below
	}
	if made == nil || made.Kind != f.Kind || !strings.EqualFold(made.ID, f.ID) || made.Label != f.Label || made.Block != f.Block || strings.Join(made.Has, ",") != strings.Join(f.Has, ",") {
		return "", fmt.Errorf("what was made is not what was there: %+v instead of %+v", made, f)
	}
	return open, nil
}

// ownRoot gives the first folder its owner and its rights.
func ownRoot(dev string, f inventory.NewFS) error {
	return inFirst(dev, f.Kind, func(at string) error {
		if err := os.Chown(at, int(f.UID), int(f.GID)); err != nil {
			return err
		}
		mode := os.FileMode(f.Mode & 0o777)
		for bit, m := range map[uint32]os.FileMode{0o4000: os.ModeSetuid, 0o2000: os.ModeSetgid, 0o1000: os.ModeSticky} {
			if f.Mode&bit != 0 {
				mode |= m
			}
		}
		return os.Chmod(at, mode)
	})
}

// giveRights does the same on NTFS. ntfs-3g can: it gives the folder the longer form of
// its standard information, which has room for the number of a descriptor and which mkntfs
// does not write.
func giveRights(dev string, rights []byte) error {
	return inFirst(dev, "ntfs-3g", func(at string) error {
		_, err := tool("setfattr", "-n", "system.ntfs_acl", "-v", "0x"+hex.EncodeToString(rights), at)
		return err
	})
}

// inFirst mounts a new file system and lets do work on its first folder.
func inFirst(dev, driver string, do func(at string) error) error {
	at, err := os.MkdirTemp("", "hcimig-new")
	if err != nil {
		return err
	}
	defer os.Remove(at)
	if _, err := tool("mount", "-t", driver, dev, at); err != nil {
		return err
	}
	err = do(at)
	if _, e := tool("umount", at); err == nil {
		err = e
	}
	return err
}

// mkfsCommands: the programs that make the file system on dev. xfs: what this
// mkfs.xfs says of its options. An option that it does not have is left out where
// the old file system has nothing of the kind.
func mkfsCommands(f inventory.NewFS, dev, xfs string) [][]string {
	switch f.Kind {
	case "swap":
		c := []string{"mkswap", "-f", "-U", f.ID}
		if f.Label != "" {
			c = append(c, "-L", f.Label)
		}
		return [][]string{append(c, dev)}
	case "ntfs":
		// (The other numbers matter to a volume that a BIOS starts from.)
		c := []string{"mkntfs", "-Q", "-F", "-s", "512", "-c", fmt.Sprint(f.Block), "-p", fmt.Sprint(f.At / 512), "-H", "255", "-S", "63"}
		if f.Label != "" {
			c = append(c, "-L", f.Label)
		}
		return [][]string{append(c, dev), {"ntfslabel", "--new-serial=" + f.ID, dev}}
	case "xfs":
		opts := map[string][]string{"m": {"uuid=" + f.ID}, "i": {"size=" + fmt.Sprint(f.Inode)}}
		for _, h := range append([]string{"m metadir=0"}, f.Has...) {
			letter, opt, _ := strings.Cut(h, " ")
			name, v, _ := strings.Cut(opt, "=")
			if v == "0" && !strings.Contains(xfs, name+"=") {
				continue
			}
			opts[letter] = append(opts[letter], opt)
		}
		c := []string{"mkfs.xfs", "-q", "-f", "-K", "-b", fmt.Sprint("size=", f.Block)}
		for _, letter := range []string{"m", "i", "n", "l"} {
			if len(opts[letter]) > 0 {
				c = append(c, "-"+letter, strings.Join(opts[letter], ","))
			}
		}
		if f.Label != "" {
			c = append(c, "-L", f.Label)
		}
		if f.Size < 300<<20 && strings.Contains(xfs, "--unsupported") {
			c = append(c, "--unsupported") // so small a one is not made otherwise
		}
		return [][]string{append(c, dev)}
	}
	kept := strconv.FormatFloat(math.Min(100*(float64(f.Kept)+0.5)/float64(f.Blocks), 50), 'f', 9, 64) // (it takes the whole number below)
	more := "nodiscard"
	for _, h := range f.Has {
		if h == "uninit_bg" || h == "metadata_csum" {
			more += ",lazy_itable_init=1" // it knows which of its tables were never used
			break
		}
	}
	c := []string{"mke2fs", "-q", "-F", "-t", f.Kind, "-b", fmt.Sprint(f.Block), "-I", fmt.Sprint(f.Inode), "-N", fmt.Sprint(f.Inodes), "-m", kept, "-U", f.ID, "-E", more,
		"-O", strings.Join(append([]string{"none"}, f.Has...), ",")}
	if f.Journal >= 1<<20 {
		c = append(c, "-J", fmt.Sprint("size=", f.Journal>>20))
	}
	if f.Cluster != 0 {
		c = append(c, "-C", fmt.Sprint(f.Cluster))
	}
	if f.Label != "" {
		c = append(c, "-L", f.Label)
	}
	return [][]string{append(c, dev, fmt.Sprint(f.Blocks))}
}

// NewDiskTools: which of the programs that a new disk needs are not here.
func NewDiskTools(path func(string) (string, error)) (missing []string) {
	for _, p := range []string{"losetup", "mke2fs", "mkfs.xfs", "mkntfs", "ntfslabel", "mkswap"} {
		if _, err := path(p); err != nil {
			missing = append(missing, filepath.Base(p))
		}
	}
	return missing
}
