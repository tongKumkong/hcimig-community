package source

import (
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// A server with one LUN over two paths, a second LUN of the same target and
// another target it does not sign in to by itself.
func TestISCSITargetsOfThisMachine(t *testing.T) {
	p := procTree{t, t.TempDir()}
	const a, b = "iqn.2001-05.com.example:vol1", "iqn.2001-05.com.example:scratch"
	disk := func(name, session, wwid string) {
		dev := "sys/devices/platform/host2/" + session + "/target2:0:0/2:0:0:1/block/" + name
		p.file(dev+"/size", "2048")
		p.link("sys/block/"+name, strings.Replace(dev, "sys/", "../", 1))
		if wwid != "" {
			p.file(dev+"/device/wwid", wwid+"\n")
		}
	}
	p.file("sys/devices/pci0/block/sda/size", "2048")
	p.link("sys/block/sda", "../devices/pci0/block/sda")
	disk("sdb", "session1", "naa.60001")
	disk("sdc", "session2", "naa.60001")
	disk("sdd", "session1", "naa.60002")
	disk("sde", "session3", "")
	for s, target := range map[string]string{"session1": a, "session2": a, "session3": b} {
		p.file("sys/class/iscsi_session/"+s+"/targetname", target+"\n")
	}
	p.file("etc/iscsi/nodes/"+a+"/192.0.2.50,3260,1/default", "# BEGIN RECORD\nnode.name = "+a+"\nnode.startup = automatic\nnode.conn[0].startup = manual\n")
	p.file("var/lib/iscsi/nodes/"+b+"/192.0.2.50,3260,1", "node.startup = manual\n#node.startup = automatic\n")
	var disks []inventory.Disk
	for _, n := range []string{"sda", "sdb", "sdc", "sdd", "sde"} {
		disks = append(disks, inventory.Disk{Name: n})
	}
	got := iscsiTargets(p.root, disks)
	want := []inventory.ISCSI{{Target: a, LUNs: [][]string{{"sdb", "sdc"}, {"sdd"}}, Auto: true}, {Target: b, LUNs: [][]string{{"sde"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	in, out := got[0].Split(func(d string) bool { return d == "sdc" })
	if !reflect.DeepEqual(in, []string{"sdc"}) || !reflect.DeepEqual(out, []string{"sdd"}) {
		t.Fatalf("in %v out %v", in, out)
	}
}

// The system's multipath service has put the paths together: the disk is
// mapper/mpatha, and every target one of its paths leads to has it. (The new
// VM signed in to the storage again when only plain names were looked for.)
func TestISCSITargetsOfADiskWithSeveralPaths(t *testing.T) {
	p := procTree{t, t.TempDir()}
	const a, b = "iqn.2001-05.com.example:left", "iqn.2001-05.com.example:right"
	p.file("sys/devices/virtual/block/dm-3/dm/name", "mpatha\n")
	p.link("sys/block/dm-3", "../devices/virtual/block/dm-3")
	for name, session := range map[string]string{"sdb": "session1", "sdc": "session2", "sdd": "session3"} {
		dev := "sys/devices/platform/host2/" + session + "/target2:0:0/2:0:0:1/block/" + name
		p.file(dev+"/device/wwid", "naa.60001\n")
		p.link("sys/block/"+name, strings.Replace(dev, "sys/", "../", 1))
		p.link("sys/devices/virtual/block/dm-3/slaves/"+name, "../../../../platform/host2/"+session+"/target2:0:0/2:0:0:1/block/"+name)
	}
	for s, target := range map[string]string{"session1": a, "session2": a, "session3": b} {
		p.file("sys/class/iscsi_session/"+s+"/targetname", target+"\n")
	}
	got := iscsiTargets(p.root, []inventory.Disk{{Name: "mapper/mpatha"}, {Name: "mapper/gone"}})
	want := []inventory.ISCSI{{Target: a, LUNs: [][]string{{"mapper/mpatha"}}}, {Target: b, LUNs: [][]string{{"mapper/mpatha"}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// A Windows whose initiator does not answer says of a disk that it comes over iSCSI, not
// from which target, and its service starts by itself only where somebody set up such storage.
func TestISCSIDisksOfAWindows(t *testing.T) {
	disks := []inventory.Disk{{Name: "PhysicalDrive0", Bus: "sas"}, {Name: "PhysicalDrive1", Bus: "iscsi"}, {Name: "PhysicalDrive2", Bus: "iscsi"}}
	got := iscsiOfWindows(disks, nil, nil, true)
	if len(got) != 1 || !got[0].Auto || got[0].Target != "" || len(got[0].LUNs) != 2 || got[0].LUNs[1][0] != "PhysicalDrive2" {
		t.Fatalf("%+v", got)
	}
	if got := iscsiOfWindows(disks, nil, nil, false); len(got) != 1 || got[0].Auto {
		t.Fatalf("a service somebody starts by hand: %+v", got)
	}
	if got := iscsiOfWindows(disks[:1], nil, nil, true); got != nil {
		t.Fatalf("no such disk: %+v", got)
	}
	// Else by its targets. One that is no favourite was signed in to for that time only.
	from := map[string]string{"PhysicalDrive1": "iqn.2020-01.test:Files", "PhysicalDrive2": "iqn.2020-01.test:other"}
	want := []inventory.ISCSI{{Target: "iqn.2020-01.test:files", LUNs: [][]string{{"PhysicalDrive1"}}, Auto: true}, {Target: "iqn.2020-01.test:other", LUNs: [][]string{{"PhysicalDrive2"}}}}
	if got := iscsiOfWindows(disks, from, []string{"iqn.2020-01.test:files", "iqn.2020-01.test:gone"}, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("by target: %+v", got)
	}
	want[0].Auto = false
	if got := iscsiOfWindows(disks, from, []string{"iqn.2020-01.test:files"}, false); !reflect.DeepEqual(got, want) {
		t.Fatalf("a service somebody starts by hand: %+v", got)
	}
}
