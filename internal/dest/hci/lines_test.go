package hci

import (
	"bytes"
	"errors"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/trace"
)

// The line of a disk and of a card as a real HCI 6.12 reported them before
// an edit of hcimig's and after it (2026-12-25; ids and names are invented).
// SCP had edited the VM before: the async I/O mode is its.
const (
	diskFile = "store-1:/disks/c2/d2/01a2-6cfa/external_0001_01a2-6cfa.qcow2"
	diskWas  = diskFile + ",format=qcow2,cache=real_directsync,aio=native,preallocate=metadata,forecast=disable,cache_size=256,unmap=off," +
		"id=01a2-6cfa,type=KvmImage,permanent=yes,path=/disks/c2/d2/01a2-6cfa/external_0001_01a2-6cfa.qcow2,storage_id=store-1,name=web01-disk-0," +
		"storage_policy_id=pol-2,ownership=1527364430175,application_type=normal,size=42949672960,storagename=DS1"
	diskIs = diskFile + ",format=qcow2,cache=real_directsync,preallocate=metadata,forecast=disable,cache_size=256,unmap=off," +
		"id=01a2-6cfa,type=KvmImage,permanent=yes,path=/disks/c2/d2/01a2-6cfa/external_0001_01a2-6cfa.qcow2,storage_id=store-1,name=web01-disk-0," +
		"storage_policy_id=pol-2,state=normal,ownership=1527364430175,application_type=normal,create_time=1797297369,size=42949672960,storagename=DS1"
	cardWas = "e1000=FE:FC:FE:01:02:03,peer_device_type=dvs,peer_device_id=60b9-f5b9,iface_id=7f3e-d01c,bridgename=office__c1f3," +
		"connect=on,qos_enable=0,ingress_kbps=0,egress_kbps=0,host_tso=on,nic_num_queues=-1"
	cardIs = "e1000=FE:FC:FE:01:02:03,peer_device_type=dvs,peer_device_id=60b9-f5b9,iface_id=7f3e-d01c,bridgename=office__c1f3," +
		"dhcp_reply_flag=0,dhcp6_reply_flag=0,connect=on,qos_enable=0,ingress_kbps=0,egress_kbps=0,host_tso=on,nic_num_queues=-1"
)

// changed is line with old replaced by new, pair by pair.
func changed(line string, oldNew ...string) string {
	return strings.NewReplacer(oldNew...).Replace(line)
}

// What differs between two readings of a VM is said setting by setting, in
// words. What HCI writes into a line by itself is no difference: nobody
// changed it, and nobody can do anything about it.
func TestDifferencesInWords(t *testing.T) {
	kept := changed(diskIs, "cache=real_directsync,", "cache=real_directsync,aio=native,")
	for _, c := range []struct{ name, key, was, is, want string }{
		{"a setting that the edit lost, among HCI's own", "ide0", diskWas, diskIs, "disk ide0: async I/O mode native -> not set"},
		{"HCI's own in a disk's line", "ide0", diskWas, kept, ""},
		{"HCI's own in a card's line", "net0", cardWas, cardIs, ""},
		{"a snapshot made in HCI: the same disk goes on in another file", "ide0", diskWas, changed(kept, "external_0001", "external_0002"), ""},
		{"the disk moved to another datastore", "ide0", diskWas, changed(kept, "store-1", "store-7", "DS1", "DS7"), ""},
		{"another disk", "ide0", diskWas, changed(kept, "01a2-6cfa", "01b7-11aa"), "disk ide0: " + diskFile + " -> " + changed(diskFile, "01a2-6cfa", "01b7-11aa")},
		{"another disk, where HCI gives no ids", "scsi1", "store-1:101/vm-disk-1.qcow2,size=40G", "store-1:101/vm-disk-2.qcow2,size=40G",
			"disk scsi1: store-1:101/vm-disk-1.qcow2 -> store-1:101/vm-disk-2.qcow2"},
		{"one size, written in two ways", "ide0", "store-1:101/vm-disk-1.qcow2,size=40G", "store-1:101/vm-disk-1.qcow2,size=42949672960", ""},
		{"several at once", "ide0", diskWas, changed(kept, "size=42949672960", "size=64424509440", "pol-2", "pol-3"), "disk ide0: storage policy pol-2 -> pol-3, size 40 GB -> 60 GB"},
		{"a setting this version does not know", "ide0", changed(diskWas, "unmap=off", "unmap=off,iops_max=500"), kept, "disk ide0: iops max 500 -> not set"},
		{"a disk that is gone", "ide1", diskWas, "", "disk ide1: " + diskFile + " -> not there"},
		{"a disk that was added", "ide1", "", diskWas, "disk ide1: not there -> " + diskFile},
		{"another CD drive", "ide3", "store-1:iso/tools.iso,media=cdrom,volume_type=cdrom,storagename=DS1", "none,media=cdrom", "CD drive ide3: store-1:iso/tools.iso -> none"},
		{"a card on another network, with another model and limit", "net0", cardWas, changed(cardIs, "e1000=", "virtio=", "office__c1f3", "guests__77aa", "ingress_kbps=0", "ingress_kbps=800"),
			"network card net0: model e1000 -> virtio, network office__c1f3 -> guests__77aa, ingress kbps 0 -> 800"},
		{"a card with another address", "net0", cardWas, changed(cardIs, "01:02:03", "01:02:09"), "network card net0: MAC address FE:FC:FE:01:02:03 -> FE:FC:FE:01:02:09"},
		{"a setting of the VM", "keyboard", "en-us", "global", "keyboard: en-us -> global"},
		{"a setting of the VM, by its name in HCI", "use_vblk", "yes", "no", "Support VirtIO: yes -> no"},
		{"a setting of the VM that is gone", "keyboard", "en-us", "", "keyboard: en-us -> not set"},
		{"a setting that HCI writes out where it was not there", "keyboard", "", "global", ""},
	} {
		same := map[string]string{"name": "web01", "boot": "cd"}
		was, is := map[string]string{c.key: c.was, "name": "web01", "boot": "cd"}, map[string]string{c.key: c.is, "name": "web01", "boot": "dc"}
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		if got := Differences(was, is, "boot"); !reflect.DeepEqual(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", c.name, got, want)
		}
		if got := Differences(was, is, "boot", c.key); got != nil {
			t.Errorf("%s: left out, and told all the same: %q", c.name, got)
		}
		if got := Differences(same, same); got != nil {
			t.Errorf("nothing differs: %q", got)
		}
	}
}

func lineSite(t *testing.T) (*fakeHCI, *Client, *bytes.Buffer) {
	t.Helper()
	f, u := newProbeFake(t)
	rec := &bytes.Buffer{}
	c, err := LoginTraced(u, "admin", probePass, "", trace.New(trace.Options{Stderr: rec}))
	if err != nil {
		t.Fatal(err)
	}
	f.vms["101"] = map[string]interface{}{"name": "web01", "ostype": "ws1964", "digest": "d1", "version": "1", "boot": "cd", "bootdisk": "ide0",
		"storage_policy": map[string]interface{}{"id": "pol-1"}, "ide0": diskWas, "net0": cardWas,
		"ide1": changed(diskIs, "01a2-6cfa", "01c3-90ef", ",storage_policy_id=pol-2", "", "unmap=off", "unmap=off,iothread=1"),
		"ide2": "none,media=cdrom",
		"ide3": "store-1:iso/tools.iso,media=cdrom,volume_type=cdrom,storagename=DS1",
		"ide4": "store-1:101/vm-disk-4.qcow2,cache=directsync,aio=threads,format=qcow2,size=40G,hci_detail=x"}
	return f, c, rec
}

// An edit brings every setting of a disk back that HCI reported, also those
// its console does not send (SCP's async I/O mode), and each disk's own
// storage policy. What HCI only tells about a disk is not sent.
func TestEditSendsEverySettingOfADiskBack(t *testing.T) {
	f, c, _ := lineSite(t)
	if err := c.SetCDAndBoot("101", "ide2", "store-1:iso/hcimig.iso,media=cdrom", "dc"); err != nil {
		t.Fatal(err)
	}
	if len(f.edits) != 1 {
		t.Fatalf("%d edits", len(f.edits))
	}
	tail := ",permanent=yes,application_type=normal,size=42949672960,storagename=DS1"
	for k, want := range map[string]string{
		"ide0": diskFile + ",format=qcow2,cache=real_directsync,aio=native,preallocate=metadata,forecast=disable,cache_size=256,unmap=off" + tail,
		"ide1": changed(diskFile, "01a2-6cfa", "01c3-90ef") + ",format=qcow2,cache=real_directsync,preallocate=metadata,forecast=disable,cache_size=256,unmap=off,iothread=1" + tail,
		"ide2": "store-1:iso/hcimig.iso,media=cdrom",
		"ide3": "store-1:iso/tools.iso,media=cdrom,storagename=DS1",
		// An HCI that does not tell where its settings end: those that are known.
		"ide4":          "store-1:101/vm-disk-4.qcow2,cache=directsync,aio=threads,format=qcow2,size=40G",
		"net0":          cardWas,
		"disk_policies": `{"ide0":"pol-2","ide1":"pol-1","ide4":"pol-1"}`,
	} {
		if got := f.edits[0].Get(k); got != want {
			t.Errorf("%s:\n sent %s\n want %s", k, got, want)
		}
	}
}

// An HCI that does not take such a setting back: the VM is changed all the
// same, as HCI's console would change it, and the record names what was left
// out. A refusal for another reason stays what it is.
func TestEditWithoutASettingThatHCIRefuses(t *testing.T) {
	f, c, rec := lineSite(t)
	f.failEdit = func(form url.Values) string {
		if strings.Contains(form.Get("ide0")+form.Get("ide4"), "aio=") {
			return "ide0: unable to parse drive options"
		}
		return ""
	}
	if err := c.SetCDAndBoot("101", "ide2", "store-1:iso/hcimig.iso,media=cdrom", "dc"); err != nil {
		t.Fatal(err)
	}
	if e := f.edits; len(e) != 1 || strings.Contains(e[0].Get("ide0"), "aio=") || strings.Contains(e[0].Get("ide1"), "iothread=") ||
		!strings.Contains(e[0].Get("ide0"), "cache=real_directsync") || e[0].Get("boot") != "dc" {
		t.Fatalf("the edit without them: %v", e)
	}
	if want := "HCI did not take back aio=native of disk ide0, aio=threads of disk ide4, iothread=1 of disk ide1 ("; strings.Count(rec.String(), want) != 1 {
		t.Fatalf("the record does not say once %q:\n%s", want, rec)
	}

	for _, r := range []struct {
		why   string
		asked int
	}{
		{"the VM is locked by another task", 2},
		// Made from settings that are out of date: a second try would undo
		// what somebody else has just changed.
		{"detected modified configuration", 1},
	} {
		f, c, rec = lineSite(t)
		asked := 0
		f.failEdit = func(url.Values) string {
			if asked++; r.asked == 1 {
				f.vms["101"]["digest"] = "somebody-else"
			}
			return r.why
		}
		err := c.SetCDAndBoot("101", "ide2", "store-1:iso/hcimig.iso,media=cdrom", "dc")
		if err == nil || !errors.As(err, new(*Refused)) || !strings.Contains(err.Error(), r.why) || asked != r.asked || len(f.edits) != 0 {
			t.Errorf("%s: %v, asked %d times, %d edits", r.why, err, asked, len(f.edits))
		}
		if strings.Contains(rec.String(), "did not take back") {
			t.Errorf("%s: the record blames a setting:\n%s", r.why, rec)
		}
	}
}
