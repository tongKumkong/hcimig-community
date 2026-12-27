package source

import (
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// What the disks of this machine are to the people who use it, said before anything is
// copied: the volumes on each, and why one cannot be new and empty on the new VM
// (inventory/newdisk.go). A few sectors of each disk are read, and nothing is written.

// holdsLimit: how long one disk or one file system may take to answer. One that hangs is
// not asked again before it has.
const holdsLimit = 5 * time.Second

// holdsMost: the volumes that are named of one disk. After the cutover those are looked for
// on the new VM.
const holdsMost = 64

// seeVolumes puts both on the disks, the boot disk first among them. needs says what the
// system of this machine needs of a disk.
func seeVolumes(disks []inventory.Disk, needs func() func(inventory.Disk) *inventory.Need) {
	holds := localHolds()
	var needed func(inventory.Disk) *inventory.Need
	for i := range disks {
		d := &disks[i]
		if d.Holds = holds[d.Name]; len(d.Holds) > holdsMost {
			d.Holds = d.Holds[:holdsMost]
		}
		if i == 0 {
			continue // the machine starts from it
		}
		if needed == nil {
			needed = needs()
		}
		see := *d
		if see.New, d.NotEmpty = describeInTime(see); d.NotEmpty == nil {
			d.NotEmpty = needed(see)
		}
	}
}

// describeInTime: a disk that cannot be read, or not in time, is one that nothing is
// known of.
func describeInTime(d inventory.Disk) (*inventory.NewDisk, *inventory.Need) {
	type answer struct {
		n  *inventory.NewDisk
		no *inventory.Need
	}
	a, err := inTime("describe "+d.Name, holdsLimit, func() (answer, error) {
		n, no, err := describeLocal(d)
		return answer{n, no}, err
	})
	if err != nil {
		return nil, &inventory.Need{Why: inventory.NeedKind}
	}
	return a.n, a.no
}

// describeLocal describes a disk of this machine. It is opened for reading, by itself: no
// shadow copy is made of what lies on it, and none of its writes are held.
func describeLocal(d inventory.Disk) (*inventory.NewDisk, *inventory.Need, error) {
	if d.Plain != nil {
		return nil, &inventory.Need{Why: inventory.NeedJoined, Who: d.Plain.Level}, nil
	}
	sd, done, err := openRaw(d)
	if err != nil {
		return nil, nil, err
	}
	defer done()
	return DescribeNew(sd)
}

// CannotBeEmpty: a disk that was chosen to be new and empty, and what on it is needed.
type CannotBeEmpty struct {
	Disk string
	Need inventory.Need
}

func (e *CannotBeEmpty) Error() string {
	return fmt.Sprintf("disk %s cannot be new and empty on the new VM: %s. Choose to copy it", e.Disk, e.Need.Text())
}

// SetEmptyApart takes the disks named in empty out of those that a reader has opened, and
// describes them (inventory.Machine.EmptyDisks). Nothing else is read of them.
func SetEmptyApart(m *inventory.Machine, sd []transfer.SourceDisk, empty []string) (rest []transfer.SourceDisk, err error) {
	if len(empty) == 0 {
		return sd, nil
	}
	if len(sd) != len(m.Disks) {
		return nil, fmt.Errorf("%d disks were opened, and the source has %d", len(sd), len(m.Disks))
	}
	copied, news := inventory.PartEmpty(m.Disks, empty)
	if len(news) != len(empty) {
		return nil, fmt.Errorf("of the disks that are to be new and empty on the new VM (%s) the source has only these: %s", strings.Join(empty, ", "), names(news))
	}
	is := map[int]int{}
	for k, d := range news {
		is[d.Index] = k
	}
	for i, d := range sd {
		k, apart := is[i]
		if !apart {
			rest = append(rest, d)
			continue
		}
		if err := describeInto(&news[k], func() (*inventory.NewDisk, *inventory.Need, error) {
			n, no, err := DescribeNew(d)
			if err == nil && no == nil {
				no = lastPlace(byteReader{d}, n)
			}
			return n, no, err
		}); err != nil {
			return nil, err
		}
	}
	m.Disks, m.EmptyDisks = copied, news
	return rest, nil
}

// describeEmpty describes those of the machine that this program runs on (Open). final: at
// the final copy a program that happens to run from such a disk is no reason to stop: what
// the system needs of it was looked at before.
func describeEmpty(m *inventory.Machine, final bool) error {
	for i := range m.EmptyDisks {
		d := &m.EmptyDisks[i]
		if err := describeInto(d, func() (*inventory.NewDisk, *inventory.Need, error) {
			if d.NotEmpty != nil && !final {
				return nil, d.NotEmpty, nil
			}
			return describeLocal(*d)
		}); err != nil {
			return err
		}
	}
	return nil
}

func describeInto(d *inventory.Disk, describe func() (*inventory.NewDisk, *inventory.Need, error)) error {
	n, no, err := describe()
	if d.Index == 0 {
		no = &inventory.Need{Why: inventory.NeedStart}
	}
	if no != nil {
		return transfer.Final(&CannotBeEmpty{Disk: d.Name, Need: *no})
	}
	if err != nil {
		return fmt.Errorf("disk %s, which is to be new and empty on the new VM, cannot be read: %v", d.Name, err)
	}
	d.New = n
	return nil
}

// lastPlace: a file system of ext keeps where it was mounted last. Of a machine that is
// read from outside this is the first word on what a disk is to its system: the settings
// of that are read later, from its copy.
func lastPlace(r io.ReaderAt, d *inventory.NewDisk) *inventory.Need {
	for _, f := range d.FS {
		b := make([]byte, 64)
		if !strings.HasPrefix(f.Kind, "ext") {
			continue
		}
		if _, err := r.ReadAt(b, f.At+1024+136); err != nil {
			continue
		}
		switch at := cText(b); {
		case at == "/home":
			return &inventory.Need{Why: inventory.NeedHomes, On: at}
		case strings.HasPrefix(at, "/") && systemPlace(at):
			return &inventory.Need{Why: inventory.NeedSystem, On: at}
		}
	}
	return nil
}

// systemPlace: a folder that belongs to the system, or to what is installed in it.
func systemPlace(at string) bool {
	first, _, _ := strings.Cut(strings.TrimPrefix(at, "/"), "/")
	switch first {
	case "", "bin", "boot", "efi", "etc", "nix", "opt", "root", "sbin", "usr":
		return true
	case "var":
		return at != "/var/tmp"
	}
	return strings.HasPrefix(first, "lib")
}

// SettingsText: the text of a file with settings, a megabyte of it at most.
func SettingsText(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, 1<<20))
	return string(b)
}
