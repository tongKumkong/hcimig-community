package inventory

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"strings"
)

// New and empty disks.
//
// What is on a disk need not always move: the recordings of a camera server,
// the target of a backup, a store of packages. Copied, such a disk takes nights
// and comes again with every further copy; left out, the new VM has no such
// drive, and the program that fills it finds nowhere to write. So a migration
// can give the new VM this disk new and empty, when a person chooses that for
// it: in its place and with its size, with the same partition table, and in the
// partitions new file systems with the kind, the ids and the names of the old
// ones. Windows gives such a volume the letter it had, which it knows by the
// partition, and the lines of a Linux' /etc/fstab fit.
//
// The reader says what stands around the content (source.DescribeNew). It reads
// a few sectors of the disk and nothing else. The boot image makes it on the
// new VM, before it adapts the system there (receiver.NewDisks).

// NewDisk is what stands around the content of such a disk.
type NewDisk struct {
	// Table: the partition table, as it stands on the disk. None: a file
	// system lies on the whole disk.
	Table []DiskBytes `json:"table,omitempty"`
	FS    []NewFS     `json:"fs"`
}

// DiskBytes are N bytes of a disk from At on: Data, and zeros behind it.
type DiskBytes struct {
	At   int64  `json:"at"`
	N    int64  `json:"n"`
	Data []byte `json:"data"`
}

// NewFS is a file system that is made again, with nothing in it. An older system
// cannot open a file system that has what came later, so it gets exactly what
// the old one has.
type NewFS struct {
	At   int64  `json:"at"`
	Size int64  `json:"size"`
	Kind string `json:"kind"` // ext2, ext3, ext4, xfs, ntfs or swap
	// Part: the partition it lies in, as WindowsPart names it ("": the whole disk).
	Part  string `json:"part,omitempty"`
	ID    string `json:"id,omitempty"` // its UUID; of NTFS the serial number
	Label string `json:"label,omitempty"`
	Block int    `json:"block,omitempty"` // of NTFS: a cluster
	// Inode: the size of an inode; Inodes: how many there are (ext).
	Inode  int   `json:"inode,omitempty"`
	Inodes int64 `json:"inodes,omitempty"`
	// Blocks: how many it has (ext). Kept: how many of them are root's alone.
	// Journal: its length in bytes. Cluster: the size of one (bigalloc).
	Blocks  int64 `json:"blocks,omitempty"`
	Kept    int64 `json:"kept,omitempty"`
	Journal int64 `json:"journal,omitempty"`
	Cluster int   `json:"cluster,omitempty"`
	// Has: what it can do, by the names that the program that makes it knows.
	Has []string `json:"has,omitempty"`
	// Mode, UID, GID: of its first folder (Linux). A recorder that does not
	// run as root makes its own folders in there.
	Mode uint32 `json:"mode,omitempty"`
	UID  uint32 `json:"uid,omitempty"`
	GID  uint32 `json:"gid,omitempty"`
	// Rights: the same of NTFS, a security descriptor with its owner, its group and the
	// list of who may do what. Without them NoRights says why they could not be read.
	Rights   []byte `json:"rights,omitempty"`
	NoRights string `json:"no_rights,omitempty"`
}

// Need says why a disk cannot be new and empty: what on it is needed.
type Need struct {
	Why string `json:"why"`           // one of the Need constants
	On  string `json:"on,omitempty"`  // the volume: "D:", "/var"
	Who string `json:"who,omitempty"` // the service, the kind of volume
	// Dev: the device of that volume in /etc/fstab, or the partition by which
	// Windows knows it (WindowsPart), where a look at the copied disks says it.
	Dev string `json:"dev,omitempty"`
}

// Need.Why.
const (
	NeedStart     = "start"     // the machine starts from it
	NeedSystem    = "system"    // a part of the system lies on it
	NeedPaging    = "paging"    // Windows' page file, a swap file of Linux
	NeedPrograms  = "programs"  // Who: the service, or the program that is installed there
	NeedData      = "data"      // Who: the database whose files are there
	NeedHomes     = "homes"     // the folders of accounts
	NeedJoined    = "joined"    // it is one part of something larger: LVM, RAID, a dynamic disk
	NeedEncrypted = "encrypted" // Who: BitLocker, LUKS
	NeedKind      = "kind"      // Who: a file system that cannot be made again ("" one that is not known)
	NeedOld       = "old"       // its reader is too old to say anything
)

// Text says it in a sentence that follows the name of the disk.
func (n Need) Text() string {
	on := ""
	if n.On != "" {
		on = " (" + n.On + ")"
	}
	switch n.Why {
	case NeedStart:
		return "the machine starts from it"
	case NeedSystem:
		return "a part of the system lies on it" + on
	case NeedPaging:
		return "the page file or swap file of the system lies on it" + on
	case NeedPrograms:
		return "programs lie on it: " + n.Who + on
	case NeedData:
		return "data of a database lies on it: " + n.Who + on
	case NeedHomes:
		return "folders of accounts lie on it" + on
	case NeedJoined:
		return "it is a part of something larger: " + n.Who
	case NeedEncrypted:
		return "it is encrypted: " + n.Who
	case NeedKind:
		if n.Who == "" {
			return "what is on it is not known, so nothing of the kind can be made again"
		}
		return "hcimig cannot make this kind of volume again: " + n.Who
	}
	return "the program that reads this machine is too old for that"
}

// DiskNeed: a disk of a machine that cannot be new and empty.
type DiskNeed struct {
	Disk string `json:"disk"`
	Need
}

// Needed: those of the disks that are to be new and empty on which there is what the
// system needs. m: as the new VM has it (Whole).
func (m *Machine) Needed(needs []Need) (out []DiskNeed) {
	for _, d := range m.Disks {
		if n := d.NeededBy(needs); n != nil {
			out = append(out, DiskNeed{Disk: d.Name, Need: *n})
		}
	}
	return out
}

// CleanNeeds bounds what was read off a disk.
func CleanNeeds(in []Need) (out []Need) {
	for _, n := range in {
		if len(out) == 256 {
			break
		}
		out = append(out, Need{Why: plainText(n.Why, 16), On: plainText(n.On, 120), Who: plainText(n.Who, 80), Dev: plainText(n.Dev, 120)})
	}
	return out
}

func plainText(s string, most int) string {
	return clipText(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s)), most)
}

// kernelDisk: "/dev/sdb1", also vdb, xvdb and hdb.
var kernelDisk = regexp.MustCompile(`^/dev/(?:s|v|xv|h)d([a-z]+)[0-9]*$`)

// DiskVolume is a volume on a disk, as the people who use the machine know it.
type DiskVolume struct {
	At    string `json:"at"`              // "D:", "/srv/rec"
	Label string `json:"label,omitempty"` // its name
	Size  int64  `json:"size,omitempty"`
	Used  int64  `json:"used,omitempty"` // about: in steps of a 64th of its size
}

// NeededBy: the first of needs that this disk is needed for, by the ids of what
// lies on it (New), or by the name that a kernel gives a disk at its place, where a
// system goes by such a one (Need.Dev); nil when none is.
func (d Disk) NeededBy(needs []Need) *Need {
	if d.New == nil {
		return nil
	}
	for i, n := range needs {
		if m := kernelDisk.FindStringSubmatch(n.Dev); m != nil && len(m[1]) == 1 && int(m[1][0]-'a') == d.Index {
			return &needs[i]
		}
		kind, id, _ := strings.Cut(n.Dev, "=")
		if strings.HasPrefix(n.Dev, "/dev/disk/by-") {
			kind, id, _ = strings.Cut(strings.TrimPrefix(n.Dev, "/dev/disk/by-"), "/")
		}
		id = strings.Trim(id, `"`)
		for _, f := range d.New.FS {
			on := n.Dev != "" && n.Dev == f.Part
			switch strings.ToLower(kind) {
			case "uuid":
				on = f.ID != "" && strings.EqualFold(id, f.ID)
			case "label":
				on = f.Label != "" && id == f.Label
			case "partuuid":
				on = strings.EqualFold("part "+id, f.Part)
			}
			if on {
				return &needs[i]
			}
		}
	}
	return nil
}

// Whole puts the disks that are new and empty among those that are copied
// (Machine.EmptyDisks), each at its place: the machine as the new VM has it.
// m is not changed.
func (m *Machine) Whole() *Machine {
	if m == nil || len(m.EmptyDisks) == 0 {
		return m
	}
	c := *m
	c.Disks, c.EmptyDisks = nil, nil
	copied, empty := m.Disks, m.EmptyDisks
	for len(copied)+len(empty) > 0 {
		if len(empty) > 0 && (len(copied) == 0 || empty[0].Index <= len(c.Disks)) {
			c.Disks, empty = append(c.Disks, empty[0]), empty[1:]
		} else {
			c.Disks, copied = append(c.Disks, copied[0]), copied[1:]
		}
		c.Disks[len(c.Disks)-1].Index = len(c.Disks) - 1
	}
	return &c
}

// PartEmpty parts the disks of the new VM, in their order, into those that are
// copied and those named in empty, each of these with its place among all.
func PartEmpty(all []Disk, empty []string) (copied, news []Disk) {
	for i, d := range all {
		if named(empty, d.Name) {
			d.Index = i
			news = append(news, d)
			continue
		}
		d.Index = len(copied)
		copied = append(copied, d)
	}
	return copied, news
}

// Without: the names in all that are not among out.
func Without(all, out []string) (rest []string) {
	for _, n := range all {
		if !named(out, n) {
			rest = append(rest, n)
		}
	}
	return rest
}

// GUIDText writes a GUID as Windows and the partition tools do.
func GUIDText(g []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(g), binary.LittleEndian.Uint16(g[4:]), binary.LittleEndian.Uint16(g[6:]), g[8:10], g[10:16])
}

// MBRPart names a partition of an older table: by the disk's id and its place.
func MBRPart(disk uint32, at int64) string { return fmt.Sprintf("disk %08x at %d", disk, at) }
