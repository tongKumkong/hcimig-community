//go:build !windows

package source

import (
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/transfer"
)

// sysTree is a /sys of a machine with two disks: sda with /boot on a partition
// and a volume group on another, sdb with a volume group of its own and one half
// of a RAID 1, sdc with the other half.
func sysTree(t *testing.T) *blockMap {
	root := t.TempDir()
	put := func(p, v string) {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(v+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(p, to string) {
		p = filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(root, to), p); err != nil {
			t.Fatal(err)
		}
	}
	dev := func(dir, no, sectors string) {
		put(dir+"/dev", no)
		put(dir+"/size", sectors)
		link("class/block/"+filepath.Base(dir), dir)
		link("dev/block/"+no, dir)
	}
	slice := func(dir, no, start, sectors string) {
		dev(dir, no, sectors)
		put(dir+"/partition", "1")
		put(dir+"/start", start)
	}
	dev("devices/a/sda", "8:0", "1000000")
	slice("devices/a/sda/sda1", "8:1", "2048", "20000")
	slice("devices/a/sda/sda2", "8:2", "30000", "900000")
	dev("devices/b/sdb", "8:16", "1000000")
	slice("devices/b/sdb/sdb1", "8:17", "2048", "500000")
	slice("devices/b/sdb/sdb2", "8:18", "600000", "102048")
	dev("devices/c/sdc", "8:32", "1000000")
	slice("devices/c/sdc/sdc2", "8:34", "700000", "102048")
	dev("devices/v/dm-0", "254:0", "30000") // a volume in two parts, on sda2 and sdb1
	dev("devices/v/dm-1", "254:1", "1000")  // striped
	dev("devices/v/dm-2", "254:2", "1000")  // encrypted
	dev("devices/v/md0", "9:0", "100000")
	put("devices/v/md0/md/level", "raid1")
	put("devices/v/md0/md/dev-sdb2/offset", "2048")
	put("devices/v/md0/md/dev-sdc2/offset", "2048")
	link("devices/v/md0/md/dev-sdb2/block", "devices/b/sdb/sdb2")
	link("devices/v/md0/md/dev-sdc2/block", "devices/c/sdc/sdc2")
	dev("devices/v/loop0", "7:0", "5000")
	put("fs/ext4/features/batched_discard", "supported")
	put("fs/ext4/sda1/session_write_kbytes", "1")
	put("fs/xfs/stats/stats", "")
	put("fs/xfs/dm-0/log/head", "")
	put("fs/xfs/dm-1/log/head", "")
	put("fs/xfs/dm-2/log/head", "")
	put("fs/ext4/md0/session_write_kbytes", "1")
	put("fs/ext4/loop0/session_write_kbytes", "1")
	put("fs/btrfs/features/raid1c34", "0")
	return &blockMap{sys: root, disks: map[string]bool{"sda": true, "sdb": true, "sdc": true}, table: func(major, minor uint32) ([]dmTarget, error) {
		switch [2]uint32{major, minor} {
		case [2]uint32{254, 0}:
			return []dmTarget{{0, 10000 * 512, "linear", "8:2 2048"}, {10000 * 512, 20000 * 512, "linear", "8:17 4096"}}, nil
		case [2]uint32{254, 1}:
			return []dmTarget{{0, 1000 * 512, "striped", "2 128 8:2 100000 8:17 100000"}}, nil
		}
		return nil, errors.New("not asked for")
	}}
}

func TestWhereMountedFileSystemsLie(t *testing.T) {
	m := sysTree(t)
	sectors := func(off, n int64) transfer.Extent { return transfer.Extent{Offset: off * 512, Length: n * 512} }
	names := map[string]map[string][]transfer.Extent{}
	for _, f := range mountedOn(m) {
		names[strings.SplitN(filepath.Base(f.ID), "#", 2)[0]] = f.On
	}
	want := map[string]map[string][]transfer.Extent{
		"sda1": {"sda": {sectors(2048, 20000)}},
		"dm-0": {"sda": {sectors(30000+2048, 10000)}, "sdb": {sectors(2048+4096, 20000)}},
		"md0":  {"sdb": {sectors(600000+2048, 100000)}, "sdc": {sectors(700000+2048, 100000)}},
	}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("got  %v\nwant %v", names, want)
	}
	// With the set itself read as one plain disk, its own place counts.
	m.disks = map[string]bool{"md0": true}
	l := mountedOn(m)
	if len(l) != 1 || !reflect.DeepEqual(l[0].On, map[string][]transfer.Extent{"md0": {sectors(0, 100000)}}) {
		t.Fatalf("the set as a disk: %v", l)
	}
}

// A file system that was unmounted and mounted again is another one, also when
// the kernel gives its folder the old number again, and it stays the same one
// for as long as it is mounted.
func TestAMountIsToldFromTheNext(t *testing.T) {
	m := sysTree(t)
	id := func() string {
		for _, f := range mountedPlaces(m) {
			if _, ok := f.devs["sda1"]; ok {
				return f.id
			}
		}
		return ""
	}
	dir := filepath.Join(m.sys, "fs/ext4/sda1")
	first := id()
	if first == "" || id() != first {
		t.Fatalf("one mount: %q, then %q", first, id())
	}
	for i := 0; i < 20; i++ {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if i%2 == 0 {
			if got := id(); got != "" {
				t.Fatalf("not mounted: %q", got)
			}
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if got := id(); got == "" || got == first {
			t.Fatalf("mounted again: %q, was %q", got, first)
		} else {
			first = got
		}
	}
	// A question for another disk alone leaves them as they are.
	other := *m
	other.disks = map[string]bool{"sdc": true}
	mountedPlaces(&other)
	if got := id(); got != first {
		t.Errorf("after a question for another disk: %q, was %q", got, first)
	}
}

// The answer of the device mapper: a head, then records that each say where
// the next one is.
func TestDeviceMapperTable(t *testing.T) {
	le := binary.LittleEndian
	b := make([]byte, 1024)
	le.PutUint32(b[16:], 312)
	le.PutUint32(b[20:], 2)
	spec := func(at int, start, n uint64, next uint32, kind, params string) {
		le.PutUint64(b[at:], start)
		le.PutUint64(b[at+8:], n)
		le.PutUint32(b[at+20:], next)
		copy(b[at+24:], kind)
		copy(b[at+40:], params)
	}
	spec(312, 0, 2048, 56, "linear", "8:2 2048")
	spec(368, 2048, 4096, 120, "linear", "8:17 384")
	want := []dmTarget{{0, 2048 * 512, "linear", "8:2 2048"}, {2048 * 512, 4096 * 512, "linear", "8:17 384"}}
	if got, err := dmParse(b); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("%v %v", got, err)
	}
	for name, spoil := range map[string]func([]byte){
		"cut off":        func(b []byte) { le.PutUint32(b[28:], 1<<8) },
		"backwards":      func(b []byte) { le.PutUint32(b[368+20:], 8) },
		"behind the end": func(b []byte) { le.PutUint32(b[368+20:], 5000) },
	} {
		c := append([]byte(nil), b...)
		spoil(c)
		if got, err := dmParse(c); err == nil {
			t.Errorf("%s: %v", name, got)
		}
	}
}
