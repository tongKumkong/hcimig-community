package receiver

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/source"
	"hcimig/internal/transfer"
)

// The same script gets from here what a reader says of an image file (FILE.json).
func TestDescribeForTheScript(t *testing.T) {
	name := os.Getenv("HCIMIG_DESCRIBE")
	if name == "" {
		t.Skip("scripts/test-finalize-newdisks.sh runs it")
	}
	img, err := transfer.OpenImage(name, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer img.Close()
	d, no, err := source.DescribeNew(img)
	if err != nil || no != nil {
		t.Fatalf("%v %+v", err, no)
	}
	b, _ := json.Marshal(d)
	if err := os.WriteFile(name+".json", b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// Where the first folder of an NTFS cannot get what it had, the disk is made all the same,
// and that is said.
// Needs root and loop devices: scripts/test-finalize-newdisks.sh runs it.
func TestNewDiskWithoutTheOldRights(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-finalize-newdisks.sh runs it")
	}
	idle := t.TempDir() // a setfattr that does nothing
	if err := os.WriteFile(filepath.Join(idle, "setfattr"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	for _, c := range []struct {
		name, label string
		rights      []byte
		no, want    string
	}{
		{"could not be read", "rec 1", nil, "it is damaged", `the volume "rec 1" (64.0 MiB): they could not be read on the source: it is damaged`},
		{"an older reader", "", nil, "", "the volume of 64.0 MiB: the program that read the source was too old to say what they were"},
		{"ntfs-3g does not take it", "", []byte("rights of another kind"), "", "the volume of 64.0 MiB: setfattr: exit status 1: "},
		{"done, it says, and it is not", "", []byte("rights"), "", "the volume of 64.0 MiB: they were set, and read again they are others"},
	} {
		if t.Setenv("PATH", path); strings.HasPrefix(c.name, "done") {
			t.Setenv("PATH", idle+":"+path)
		}
		dev := filepath.Join(t.TempDir(), "disk")
		f, err := os.Create(dev)
		if err == nil {
			err = f.Truncate(64 << 20)
		}
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		open, err := makeNew(dev, 64<<20, &inventory.NewDisk{FS: []inventory.NewFS{{Size: 64 << 20, Kind: "ntfs", ID: "0123456789ABCDEF", Label: c.label, Block: 4096, Rights: c.rights, NoRights: c.no}}})
		if err != nil || len(open) != 1 || !strings.HasPrefix(open[0], c.want) {
			t.Errorf("%s: %v %q", c.name, err, open)
		}
		if made, err := source.DescribeFS(dev, 64<<20); err != nil || made == nil || made.ID != "0123456789ABCDEF" {
			t.Errorf("%s: the disk was not made: %v %+v", c.name, err, made)
		}
	}
}

// A disk as an older system made it, described by the reader's rules and made
// again by the boot image's, with the real programs: the partition table and what
// blkid says of every partition have to be the same, the file systems sound and
// empty, and their first folders the same accounts'.
// Needs root and loop devices: scripts/test-finalize-newdisks.sh runs it.
func TestNewDiskIsLikeTheOldOne(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-finalize-newdisks.sh runs it")
	}
	sh := func(format string, a ...interface{}) string {
		t.Helper()
		b, err := exec.Command("bash", "-c", "export LC_ALL=C; "+fmt.Sprintf(format, a...)).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s\n%s", err, fmt.Sprintf(format, a...), b)
		}
		return strings.TrimSpace(string(b))
	}
	// What somebody gave the first folder of an NTFS, and what goes over. In Windows' words:
	// O:NSG:NSD:PAI(A;OICI;FA;;;BA)(A;OICI;FA;;;SY)(A;OICI;0x1200a9;;;BU)(A;CI;LC;;;BU)
	// (A;OICIIO;GA;;;CO)(A;OICI;0x1301bf;;;S-1-5-21-111-222-333-1105), and in front of it
	// S:PAI(AU;OICISAFA;SD;;;WD), what is to be audited.
	const given = "010014bccc000000d80000001400000030000000" +
		"02001c000100000002c314000000010001010000000000010000000002009c000600000000031800ff011f000102000000000005200000002002000000031400ff011f0001010000000000051200000000031800a900120001020000000000052000000021020000000218000400000001020000000000052000000021020000000b14000000001001010000000000030000000000032400bf0113000105000000000005150000006f000000de0000004d01000051040000010100000000000514000000010100000000000514000000"
	const goesOver = "01000494b0000000bc0000000000000014000000" +
		"02009c000600000000031800ff011f000102000000000005200000002002000000031400ff011f0001010000000000051200000000031800a900120001020000000000052000000021020000000218000400000001020000000000052000000021020000000b14000000001001010000000000030000000000032400bf0113000105000000000005150000006f000000de0000004d01000051040000010100000000000514000000010100000000000514000000"
	oldExt4 := "^metadata_csum,^metadata_csum_seed,^orphan_file,^64bit,uninit_bg"
	for _, c := range []struct {
		name, size, table string
		mk                []string // of each partition: a command with %s for its device
		own               string   // of the first folder of the first one; of an NTFS its descriptor
	}{
		{"ext4 of today", "2G", "label: gpt\nstart=2048, type=linux, name=\"records of today\"", []string{"mkfs.ext4 -q -L rec %s"}, "1500:1600 2770"},
		{"ext4 of release 7", "2G", "label: gpt\nstart=2048", []string{"mkfs.ext4 -q -O " + oldExt4 + " -m 1 -i 65536 %s"}, "0:0 0755"},
		{"ext3 and swap in an older table", "3G", "label: dos\nlabel-id: 0x1234abcd\nstart=63, size=2000000, type=83\ntype=5\nsize=1000000, type=82\nsize=1000000, type=83", []string{"mkfs.ext3 -q -O ^64bit,^metadata_csum,^resize_inode %s", "", "mkswap -L pages %s", "mkfs.ext2 -q -b 1024 -I 128 %s"}, "7:8 1777"},
		{"XFS of release 6", "2G", "label: gpt\nstart=2048", []string{"mkfs.xfs -q -m crc=0,finobt=0 -n ftype=0 -L rec %s"}, "1500:1600 0750"},
		{"XFS of release 7", "2G", "label: gpt\nstart=2048", []string{"mkfs.xfs -q -m finobt=0,rmapbt=0,reflink=0,bigtime=0,inobtcount=0,metadir=0 -i sparse=0,nrext64=0,exchange=0 -n parent=0 %s"}, "0:0 0700"},
		{"XFS of release 10, no table", "2G", "", []string{"mkfs.xfs -q -i nrext64=1,exchange=0 -n parent=0 -m rmapbt=1,bigtime=1,metadir=0 -L whole %s"}, ""}, // (this kernel may be older)
		{"NTFS", "2G", "label: gpt\nlabel-id: 0FC63DAF-8483-4772-8E79-3D69D8477DE4\nstart=2048, size=32768, type=E3C9E316-0B5C-4DB8-817D-F92DF00215AE\nstart=34816, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7, attrs=\"GUID:63\"", []string{"", "mkntfs -q -Q -F -c 65536 -L 'Aufnahmen 1' %s"}, given},
		{"8 TB, ext4", "8T", "label: gpt\nstart=2048", []string{"mkfs.ext4 -q -T largefile4 -J size=128 -L big %s"}, "0:0 0755"},
		{"8 TB, XFS", "8T", "label: gpt\nstart=2048", []string{"mkfs.xfs -q -i nrext64=0,exchange=0 -n parent=0 -L big %s"}, "0:0 0755"},
		{"8 TB, NTFS", "8T", "label: gpt\nstart=2048, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7", []string{"mkntfs -q -Q -F -L big %s"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			old, made := filepath.Join(dir, "old"), filepath.Join(dir, "made")
			sh("truncate -s %s %s %s", c.size, old, made)
			parts := func(img string) (out [][2]int64) {
				if c.table == "" {
					st, _ := os.Stat(img)
					return [][2]int64{{0, st.Size()}}
				}
				var d struct {
					T struct{ Partitions []struct{ Start, Size int64 } } `json:"partitiontable"`
				}
				if err := json.Unmarshal([]byte(sh("sfdisk -J %s", img)), &d); err != nil {
					t.Fatal(err)
				}
				for _, p := range d.T.Partitions {
					out = append(out, [2]int64{p.Start * 512, p.Size * 512})
				}
				return out
			}
			if c.table != "" {
				sh("sfdisk -q %s <<'EOF'\n%s\nEOF", old, c.table)
			}
			with := func(img string, i int, do func(dev string)) {
				t.Helper()
				p := parts(img)[i]
				dev := sh("losetup -f --show -o %d --sizelimit %d %s", p[0], p[1], img)
				defer sh("losetup -d %s", dev)
				do(dev)
			}
			mnt := filepath.Join(dir, "mnt")
			os.Mkdir(mnt, 0o700)
			for i, mk := range c.mk {
				if mk == "" {
					continue
				}
				with(old, i, func(dev string) {
					sh(mk, dev)
					if strings.HasPrefix(mk, "mkntfs") && c.own != "" {
						sh("set -e; mount -t ntfs-3g %s %s; setfattr -n system.ntfs_acl -v 0x%s %s; umount %s", dev, mnt, c.own, mnt, mnt)
					}
					if i == 0 && c.own != "" {
						f := strings.Fields(c.own)
						sh("mount %s %s; chown %s %s; chmod %s %s; echo something > %s/file; umount %s", dev, mnt, f[0], mnt, f[1], mnt, mnt, mnt)
					}
				})
			}
			// It is made twice, over what the first start left.
			var asked *inventory.NewDisk
			for n := 0; n < 2; n++ {
				img, err := transfer.OpenImage(old, 0)
				if err != nil {
					t.Fatal(err)
				}
				d, no, err := source.DescribeNew(img)
				img.Close()
				if err != nil || no != nil {
					t.Fatalf("not described: %v %+v", err, no)
				}
				b, _ := json.Marshal(d)
				asked = &inventory.NewDisk{}
				if err := json.Unmarshal(b, asked); err != nil || !reflect.DeepEqual(d, asked) {
					t.Fatalf("it does not survive its way: %v", err)
				}
				st, _ := os.Stat(made)
				began := time.Now()
				if open, err := makeNew(made, st.Size(), asked); err != nil || len(open) > 0 {
					t.Fatalf("%v %q", err, open)
				}
				t.Logf("%s: made in %s, %d bytes of description", c.name, time.Since(began).Round(time.Millisecond), len(b))
				if n == 0 {
					for i, mk := range c.mk {
						if c.own != "" && strings.HasPrefix(mk, "mkfs.") {
							with(made, i, func(dev string) { sh("mount %s %s; echo left > %s/left; umount %s", dev, mnt, mnt, mnt) })
						}
					}
				}
			}
			if c.table != "" {
				dump := func(img string) string { return strings.ReplaceAll(sh("sfdisk -d %s", img), img, "disk") }
				if a, b := dump(old), dump(made); a != b {
					t.Errorf("the partition tables differ:\n%s\n%s", a, b)
				}
			}
			for i, mk := range c.mk {
				if mk == "" {
					continue
				}
				say := map[string]string{}
				for _, img := range []string{old, made} {
					with(img, i, func(dev string) {
						say[img] = sh("blkid -p -o export %s", dev)
						// What it can do, by the programs that know it best.
						switch {
						case strings.Contains(mk, "mkfs.ext"):
							say[img] += "\n" + sh("dumpe2fs -h %s 2>/dev/null | grep -E '^(Filesystem features|Inode|Block|Reserved block count|First inode|Fragment|Total journal size)' | grep -v 'Inodes used\\|Blocks used' | sed 's/ needs_recovery//; s/ orphan_present//'", dev)
						case strings.Contains(mk, "mkfs.xfs"):
							say[img] += "\n" + sh("xfs_db -r -c version %s; xfs_info %s | grep -vE '^(meta-data|log) '", dev, dev)
						case strings.Contains(mk, "mkntfs"):
							say[img] += "\n" + sh("ntfsinfo -m %s | grep -E 'Name|Version|Size|Serial'", dev)
						}
						say[img] = strings.ReplaceAll(say[img], dev, "dev") // the next one is another when something else on this machine has loop devices too
						if img == old {
							return
						}
						switch {
						case strings.Contains(mk, "mkfs.ext"):
							sh("e2fsck -fn %s", dev)
						case strings.Contains(mk, "mkfs.xfs"):
							sh("xfs_repair -n %s", dev)
						case strings.Contains(mk, "mkntfs"):
							want := hex.EncodeToString(asked.FS[0].Rights)
							if c.own != "" && want != goesOver {
								t.Errorf("read from the old volume:\n%s, not\n%s", want, goesOver)
							}
							got := sh("set -e; mount -t ntfs-3g %s %s; getfattr -e hex -n system.ntfs_acl %s 2>/dev/null | sed -n 's/^system.ntfs_acl=0x//p'; ls -A %s; umount %s", dev, mnt, mnt, mnt, mnt)
							if want == "" || got != want {
								t.Errorf("the first folder's descriptor, and what is in it:\n%s, not\n%s", got, want)
							}
							if l := sh("ntfssecaudit -a %s 2>&1", dev); strings.Count(l, "\n0 errors in $S") != 4 {
								t.Errorf("its list of descriptors:\n%s", l)
							}
						}
						if c.own == "" || !strings.HasPrefix(mk, "mkfs.") {
							return
						}
						sh("mount %s %s", dev, mnt)
						if in := sh("ls -A %s", mnt); in != "" && in != "lost+found" {
							t.Errorf("partition %d is not empty: %s", i+1, in)
						}
						if own := sh("stat -c '%%u:%%g %%04a' %s", mnt); i == 0 && own != c.own {
							t.Errorf("the first folder is %s, and was %s", own, c.own)
						}
						sh("umount %s", mnt)
					})
				}
				if say[old] != say[made] {
					t.Errorf("partition %d, blkid says\n%s\nand of the old one\n%s", i+1, say[made], say[old])
				}
			}
		})
	}
}
