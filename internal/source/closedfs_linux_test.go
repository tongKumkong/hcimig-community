package source

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"hcimig/internal/transfer"
)

// The reader of closed volumes against volumes that another program made: mkntfs, and
// ntfs-3g with files written and deleted. Everything it calls free is filled with
// rubbish in a copy of the disk, and there every file has to be right. ntfs-3g empties
// the log, which says nothing then; the test puts the two pages into it that say
// that Windows has closed the volume.
// Needs root, loop devices and FUSE: scripts/test-live-linux.sh runs it.
func TestForeignNTFSFreeSpace(t *testing.T) {
	if os.Getenv("HCIMIG_LIVE") == "" {
		t.Skip("scripts/test-live-linux.sh runs it")
	}
	const size, start = 600 << 20, 2100 * 512 // not at a whole MiB
	for _, cluster := range []string{"512", "4096", "65536"} {
		t.Run(cluster, func(t *testing.T) {
			dir, r := t.TempDir(), rand.New(rand.NewSource(int64(os.Getpid())))
			img, dup, mnt := filepath.Join(dir, "img"), filepath.Join(dir, "dup"), filepath.Join(dir, "mnt")
			must := func(out string, err error) {
				t.Helper()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
			}
			mbr := make([]byte, 512)
			mbr[446+4], mbr[510], mbr[511] = 0x07, 0x55, 0xAA
			for i, n := range []uint32{start / 512, (size - start) / 512} {
				for b := 0; b < 4; b++ {
					mbr[446+8+4*i+b] = byte(n >> (8 * b))
				}
			}
			if err := os.WriteFile(img, mbr, 0o600); err != nil {
				t.Fatal(err)
			}
			os.Truncate(img, size)
			if cluster == "4096" { // a GPT as another program writes it
				must(run("sh", "-c", fmt.Sprintf("printf 'label: gpt\nstart=%d, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7\n' | sfdisk -q %s", start/512, img)))
			}
			os.Mkdir(mnt, 0o700)
			// with does something with the volume of an image, mounted or not.
			with := func(img string, mount bool, do func(part string)) {
				t.Helper()
				loop, part, err := liveDisk(img)
				must(part, err)
				defer func() { os.Remove(part); run("losetup", "-d", loop) }()
				if mount {
					must(run("ntfs-3g", "-o", "compression", part, mnt))
					defer func() { must(run("umount", mnt)) }()
				}
				do(part)
			}
			with(img, false, func(part string) { must(run("mkntfs", "-Q", "-F", "-c", cluster, part)) })
			files := map[string][]byte{}
			write := func(p string, b []byte) {
				t.Helper()
				os.MkdirAll(filepath.Dir(filepath.Join(mnt, p)), 0o700)
				if err := os.WriteFile(filepath.Join(mnt, p), b, 0o600); err != nil {
					t.Fatal(err)
				}
				files[p] = b
			}
			some := func(n int) {
				for i := 0; i < n; i++ {
					b := make([]byte, 1+r.Intn(1<<uint(6+r.Intn(16))))
					r.Read(b)
					in := []string{"", "Windows/", "Users/somebody/", "Users/somebody else/", "Program Files/"}[r.Intn(5)]
					write(in+fmt.Sprintf("file %d.dat", r.Intn(1<<30)), b)
				}
			}
			with(img, true, func(string) { some(300) })
			// Compressed files, and files with holes, have fewer clusters than bytes. (Not
			// compressed: a volume with clusters of more than 4 KiB, which NTFS cannot.)
			with(img, true, func(string) {
				small := filepath.Join(mnt, "small")
				os.Mkdir(small, 0o700)
				if err := syscall.Setxattr(small, "system.ntfs_attrib", []byte{0, 8, 0, 0}, 0); err != nil {
					t.Fatal(err)
				}
				for i := 0; i < 40; i++ {
					b := make([]byte, 1+r.Intn(1<<20))
					for at := 0; at < len(b); at += 1 + r.Intn(3000) {
						copy(b[at:], fmt.Sprintf("line %d of a text that says little; ", r.Intn(99)))
					}
					write(fmt.Sprintf("small/text %d.log", i), b)
				}
				for i := 0; i < 20; i++ {
					p, b := fmt.Sprintf("holes/table %d.mdf", i), make([]byte, 2<<20)
					write(p, nil)
					f, err := os.OpenFile(filepath.Join(mnt, p), os.O_RDWR, 0)
					if err != nil {
						t.Fatal(err)
					}
					for k := 0; k < 5; k++ {
						at := r.Intn(len(b) - 5000)
						r.Read(b[at:][:1+r.Intn(5000)])
						if _, err := f.WriteAt(b[at:][:5000], int64(at)); err != nil {
							t.Fatal(err)
						}
					}
					must("", f.Truncate(int64(len(b))))
					f.Close()
					files[p] = b
				}
				for _, dir := range []string{"small", "holes"} {
					bytes, clusters := int64(0), int64(0)
					filepath.Walk(filepath.Join(mnt, dir), func(p string, fi os.FileInfo, err error) error {
						if err == nil && fi.Mode().IsRegular() {
							bytes, clusters = bytes+fi.Size(), clusters+fi.Sys().(*syscall.Stat_t).Blocks*512
						}
						return nil
					})
					t.Logf("%s: %s of files in %s of clusters", dir, transfer.Human(bytes), transfer.Human(clusters))
					if clusters*10 > bytes*9 && (dir == "holes" || cluster != "65536") {
						t.Errorf("%s: nothing was saved", dir)
					}
				}
			})
			with(img, true, func(string) {
				n := 0
				for p := range files {
					if n++; n%2 == 0 {
						if err := os.Remove(filepath.Join(mnt, p)); err != nil {
							t.Fatal(err)
						}
						delete(files, p)
					}
				}
				some(60)
			})
			said := ""
			look := func(closed bool) []transfer.Extent {
				t.Helper()
				f, err := os.OpenFile(img, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				v, err := openNTFS(f, start, size-start)
				if err != nil {
					t.Fatal(err)
				}
				log, _, _, err := v.data(recLogFile, "", false)
				if err != nil {
					t.Fatal(err)
				}
				for i := int64(0); closed && i < 16; i++ { // two pages, by the sector
					for _, q := range log {
						if at := i*512 - q.VCN*v.cs; at >= 0 && at < q.N*v.cs {
							page := restartPage(1, 7+i/8, false, true)
							if _, err := f.WriteAt(page[i%8*512:][:512], start+q.LCN*v.cs+at); err != nil {
								t.Fatal(err)
							}
						}
					}
				}
				d, err := transfer.OpenImage(img, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer d.Close()
				said = ""
				l := ClosedFree([]transfer.SourceDisk{d}, 0, func(f string, a ...interface{}) { said += fmt.Sprintf(f, a...) + "\n" })
				t.Log(strings.TrimSpace(said))
				return l[0]
			}
			if got := look(false); len(got) > 0 {
				t.Error("a log that says nothing was taken for a closed volume")
			}
			free := look(true)
			if n := extentBytes(free); n < size/4 {
				t.Errorf("only %s named as free", transfer.Human(n))
			}
			must(run("cp", img, dup))
			f, err := os.OpenFile(dup, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			junk := bytes.Repeat([]byte("nobody's data   "), transfer.DefaultBlockSize/16)
			for _, e := range free {
				for at := e.Offset; at < e.Offset+e.Length; at += int64(len(junk)) {
					if _, err := f.WriteAt(junk, at); err != nil {
						t.Fatal(err)
					}
				}
			}
			f.Close()
			with(dup, true, func(string) {
				found := 0
				filepath.Walk(mnt, func(p string, fi os.FileInfo, err error) error {
					if err != nil {
						t.Error(err)
					} else if fi.Mode().IsRegular() {
						found++
						rel, _ := filepath.Rel(mnt, p)
						if b, err := os.ReadFile(p); err != nil || !bytes.Equal(b, files[rel]) {
							t.Errorf("%s: %v, %d bytes, not what was written", rel, err, len(b))
						}
					}
					return nil
				})
				if found != len(files) {
					t.Errorf("%d files of %d", found, len(files))
				}
			})
			// Among the names of its folders is found what has it read whole.
			store := "System Volume Information/{7d3f0b1c-0001-11ee-9c5a-005056000001}{3808876b-c176-4e48-b7ae-04046e6cc752}"
			with(img, true, func(string) { write(store, make([]byte, 1<<20)) })
			if got := look(true); len(got) > 0 {
				t.Error("free space left out beside a shadow copy")
			}
			with(img, true, func(string) { os.Remove(filepath.Join(mnt, store)) })
			if got := look(true); len(got) == 0 {
				t.Error("read whole, though the shadow copy is gone")
			}
			with(img, true, func(string) { write("hiberfil.sys", append([]byte("HIBR"), make([]byte, 8192)...)) })
			if got := look(true); len(got) > 0 {
				t.Error("free space left out of a Windows that is hibernated")
			}
		})
	}
}
