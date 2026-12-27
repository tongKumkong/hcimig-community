package source

import (
	"fmt"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// said: the disks in words, those that stay aside behind a bar.
func saidDisks(disks, usb []inventory.Disk) string {
	var a, b []string
	for i, d := range disks {
		if d.Index != i {
			return fmt.Sprintf("%s has the index %d in place %d", d.Name, d.Index, i)
		}
		a = append(a, d.Name)
	}
	for _, d := range usb {
		b = append(b, fmt.Sprintf("%s@%d", d.Name, d.Index))
	}
	return strings.Join(a, " ") + " | " + strings.Join(b, " ")
}

// A disk in a USB case does not call itself removable: a Linux with the backup disk
// plugged in was copied with it, and an agent in Windows left it out without a word.
// It is told apart, except where the machine itself lies on it.
func TestDisksOnUSBAreToldApart(t *testing.T) {
	disk := func(name, bus, marks string) inventory.Disk {
		return inventory.Disk{Name: name, Bus: bus, Removable: strings.Contains(marks, "stick"), Bootable: strings.Contains(marks, "boots"), Boot: strings.Contains(marks, "BOOT")}
	}
	runs := func(names ...string) map[string]bool {
		out := map[string]bool{}
		for _, n := range names {
			out[n] = true
		}
		return out
	}
	own, usb, stick := "sata", "usb", "stick"
	for _, c := range []struct {
		what   string
		disks  []inventory.Disk
		starts map[string]bool
		joined [][]string
		o      Options
		want   string
	}{
		{"a backup disk and a stick", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", usb, stick)}, runs("sda"), nil, Options{}, "sda | sdb@1 sdc@1"},
		{"between the machine's own disks", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", own, "")}, runs("sda"), nil, Options{}, "sda sdc | sdb@1"},
		{"before them, with a copy of the whole machine on it", []inventory.Disk{disk("sda", usb, "boots"), disk("sdb", own, "boots BOOT"), disk("sdc", own, "")}, runs("sdb"), nil, Options{}, "sdb sdc | sda@1"},
		{"the system starts from USB", []inventory.Disk{disk("sda", own, "boots"), disk("sdb", usb, "boots BOOT"), disk("sdc", usb, "")}, runs("sdb"), nil, Options{}, "sdb sda | sdc@2"},
		{"nothing says that the system's disk can start, and one on USB can", []inventory.Disk{disk("sda", own, "BOOT"), disk("sdb", usb, "boots")}, runs("sda"), nil, Options{}, "sda | sdb@1"},
		{"it starts from a stick", []inventory.Disk{disk("sda", usb, "stick boots BOOT"), disk("sdb", own, "")}, runs("sda"), nil, Options{}, "sda sdb | "},
		{"it starts from a disk that calls itself removable", []inventory.Disk{disk("sda", own, "stick boots BOOT"), disk("sdb", own, stick)}, runs("sda"), nil, Options{}, "sda | "},
		{"a volume group over both", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", usb, "")}, runs("sda"), [][]string{{"sda", "sdb"}}, Options{}, "sda sdb | sdc@2"},
		{"by way of a RAID set of two on USB", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", usb, "")}, runs("sda"), [][]string{{"sdb", "sdc"}, {"sda", "sdb"}}, Options{}, "sda sdb sdc | "},
		{"a RAID set on USB alone", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", usb, "")}, runs("sda"), [][]string{{"sdb", "sdc"}}, Options{}, "sda | sdb@1 sdc@1"},
		{"started from the boot image", []inventory.Disk{disk("sda", usb, "boots"), disk("nvme0n1", own, "boots")}, nil, nil, Options{}, "nvme0n1 | sda@1"},
		{"started from the boot image, and only the disk on USB can start", []inventory.Disk{disk("sda", own, ""), disk("sdb", usb, "stick boots"), disk("sdc", usb, "boots"), disk("sdd", usb, "boots")}, nil, nil, Options{}, "sdc sda | sdb@2 sdd@2"},
		{"no disk but on USB", []inventory.Disk{disk("sda", usb, ""), disk("sdb", usb, ""), disk("sdc", usb, stick)}, nil, nil, Options{}, "sda sdb | sdc@2"},
		{"no disk but a stick", []inventory.Disk{disk("sda", usb, stick)}, nil, nil, Options{}, " | sda@0"},
		{"somebody named it", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", own, "")}, runs("sda"), nil, Options{Disks: []string{"sda", "/dev/sdb"}}, "sda sdb | "},
		{"this migration has read it before", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, ""), disk("sdc", own, "")}, runs("sda"), nil, Options{ReadBefore: []string{"sda", "sdb", "sdc"}}, "sda sdb sdc | "},
		{"left out by name", []inventory.Disk{disk("sda", own, "boots BOOT"), disk("sdb", usb, "")}, runs("sda"), nil, Options{Exclude: []string{"sdb"}}, "sda | "},
	} {
		asideUSB(c.disks, c.starts, c.joined, &c.o)
		if got := saidDisks(apart(selectDisks(c.disks, c.o), &c.o)); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
}

// The manager puts a disk on USB that somebody chose among the machine's others by
// the place that came with it, the reader by its own list. A disk reaches its place
// on the new VM by its place in the copy: both have to come to the same. Also with
// disks that the reader does not list (Disk.View), and those that it was told to
// leave out.
func TestAChosenDiskOnUSBHasOnePlace(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	names := func(disks []inventory.Disk) (out []string) {
		for _, d := range disks {
			out = append(out, d.Name)
		}
		return out
	}
	for i := 0; i < 5000; i++ {
		var all []inventory.Disk
		var starts map[string]bool // not known, as in the boot image
		n := 1 + r.Intn(6)
		for k := 0; k < n; k++ {
			d := inventory.Disk{Name: string(rune('a' + k)), Bus: "sata", Bootable: r.Intn(3) == 0}
			if r.Intn(2) == 0 {
				d.Bus, d.Removable = "usb", r.Intn(3) == 0
			}
			if r.Intn(5) == 0 {
				d.View = "lies on another"
			}
			all = append(all, d)
		}
		if r.Intn(2) == 0 {
			d := &all[r.Intn(n)]
			d.Boot, d.Bootable, d.View, starts = true, true, "", map[string]bool{d.Name: true}
		}
		o := Options{}
		if r.Intn(4) == 0 {
			o.Exclude = []string{all[r.Intn(n)].Name}
		}
		asideUSB(all, starts, nil, &o)
		m := &inventory.Machine{}
		m.Disks, m.USBDisks = apart(selectDisks(all, o), &o)
		var pick []string
		for _, d := range append(append([]inventory.Disk(nil), m.Disks...), m.USBDisks...) {
			if r.Intn(2) == 0 {
				pick = append(pick, d.Name)
			}
		}
		if len(pick) == 0 {
			continue
		}
		var keep []inventory.Disk
		for k, d := range m.WithUSB(pick).Disks {
			if d.Index != k {
				t.Fatalf("machine %d, chosen %v: %s has the index %d in place %d", i, pick, d.Name, d.Index, k)
			}
			if diskIn(pick, d) {
				keep = append(keep, d)
			}
		}
		there := names(inventory.OrderBootFirst(keep)) // the new VM's disks
		o.Disks = pick
		disks, _ := apart(selectDisks(all, o), &o)
		if here := names(disks); !reflect.DeepEqual(there, here) {
			t.Fatalf("machine %d, disks %s, chosen %v: the manager has %v, the copy %v", i, saidDisks(m.Disks, m.USBDisks), pick, there, here)
		}
	}
}

// What lies on such a disk is said by the names of the shared folders on it, and so of
// one that can be new and empty on the new VM.
func TestSharedFoldersOnUSB(t *testing.T) {
	disks := []inventory.Disk{{Name: "sda", Boot: true}, {Name: "sdb", Bus: "usb", Aside: true}, {Name: "sdc", Bus: "usb"}}
	folders := []sharedFolder{{"Data", "/srv/data"}, {"Scan", "/mnt/usb/scan"}, {"Gone", "/mnt/old"}, {"Old", "/mnt/usb/old"}, {"Own", "/mnt/own"}}
	on := map[string][]string{"/srv/data": {"sda"}, "/mnt/usb/scan": {"sdb"}, "/mnt/usb/old": {"sdb"}, "/mnt/own": {"sdc"}}
	nameShares(disks, func() []sharedFolder { return folders }, func(p string) []string { return on[p] })
	if got := fmt.Sprint(disks[0].Shares, disks[1].Shares, disks[2].Shares); got != "[] [Scan Old] [Own]" {
		t.Errorf("the folders of each disk: %s", got)
	}
	asked := 0
	many := make([]sharedFolder, 5000)
	nameShares([]inventory.Disk{{Name: "sda", Boot: true}, {Name: "sdb"}}, func() []sharedFolder { return many }, func(string) []string { asked++; return nil })
	if asked != sharesMost {
		t.Errorf("a file server's %d shared folders: %d of them were opened", len(many), asked)
	}
	nameShares(disks[:1], func() []sharedFolder { t.Error("a machine without such a disk was asked for its shares"); return nil }, nil)
}
