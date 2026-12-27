package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/receiver"
	"hcimig/internal/source"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// A disk that the new VM gets new and empty is opened with the others where a platform
// reads the VM, and described for the new VM. Its content is not sent. One whose content
// cannot be made again ends the pass with the reason, and the source is let go.
func TestAPassSetsNewDisksApart(t *testing.T) {
	dir := t.TempDir()
	const size, tok = 1 << 20, "tok-new-disk-0123456789"
	system := randImage(t, dir, size)
	image := func(name string, at int, what string) string {
		b := make([]byte, size)
		copy(b[at:], what)
		copy(b[700<<10:], "left over from before")
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	var targets []transfer.TargetDisk
	for _, n := range []string{"t0.img", "t1.img"} {
		d, err := transfer.OpenImageTarget(filepath.Join(dir, n), size)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		targets = append(targets, d)
	}
	rc := &transfer.Receiver{Disks: targets}
	addr := e2eServe(t, rc, "job1", tok)
	for _, c := range []struct {
		name, img, refused string
	}{
		{"swap", image("swap.img", 4086, "SWAPSPACE2"), ""},
		{"a program's own layout", image("raw.img", 1<<10, "volume 1"), "disk Hard disk 2 cannot be new and empty on the new VM: "},
	} {
		var said safeBuf
		lt := trace.New(trace.Options{Node: "db01", Role: "source", Stderr: &said})
		closed := 0
		var asked []string
		src := &passSource{empty: []string{"Hard disk 2"},
			inventory: func() (*inventory.Machine, error) { return &inventory.Machine{Hostname: "nvr"}, nil },
			open: func(_ *trace.Logger, _ bool, disks []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
				asked = disks
				m := &inventory.Machine{Hostname: "nvr", Platform: "vmware", Firmware: "bios"}
				var l []transfer.SourceDisk
				for i, p := range []string{system, c.img} {
					d, err := transfer.OpenImage(p, i)
					if err != nil {
						return nil, nil, nil, err
					}
					d.DiskInfo.Name, d.DiskInfo.Boot = []string{"Hard disk 1", "Hard disk 2"}[i], i == 0
					l, m.Disks = append(l, d), append(m.Disks, d.Info())
				}
				return m, l, func() error {
					closed++
					for _, d := range l {
						d.(*transfer.FileDisk).Close()
					}
					return nil
				}, nil
			}}
		a := agentFlags{blockKB: 256, workers: 2}
		res, err := runPassCtl(lt.With("job1", 1), src, addr, "job1", tok, false, []string{"Hard disk 1"}, a.sendOptions(nil), 2, nil, newPassCtl("job1", 1))
		if strings.Join(asked, ",") != "Hard disk 1,Hard disk 2" || closed != 1 {
			t.Errorf("%s: opened %q, closed %d times", c.name, asked, closed)
		}
		if c.refused != "" {
			no := (*source.CannotBeEmpty)(nil)
			if !errors.As(err, &no) || !strings.HasPrefix(err.Error(), c.refused) || no.Disk != "Hard disk 2" {
				t.Errorf("%s: %v", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if len(res.Sent) != 1 || res.Sent[0].Name != "Hard disk 1" || len(res.Empty) != 1 || res.Empty[0].New == nil || res.Empty[0].New.FS[0].Kind != "swap" {
			t.Errorf("%s: copied %+v, new %+v", c.name, res.Sent, res.Empty)
		}
		if s := said.String(); !strings.Contains(s, "disk Hard disk 2 (1.0 MiB) is not copied: the new VM gets it new and empty, as chosen") {
			t.Errorf("the record:\n%s", s)
		}
		if b, _ := os.ReadFile(filepath.Join(dir, "t1.img")); strings.Contains(string(b), "left over") {
			t.Error("what was on it is on the new VM")
		}
	}
}

// The adaptation asks which of them the copied system needs. For an agent the answer was
// given before: it sees what runs.
func TestNewDisksTheCopiedSystemNeeds(t *testing.T) {
	root := t.TempDir()
	put := func(name, text string) string {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	put("root/etc/fstab", "UUID=11111111-1111-4111-8111-111111111111 / ext4 defaults 0 1\nUUID=22222222-2222-4222-8222-222222222222 /srv/rec ext4 defaults 0 2\nUUID=33333333-3333-4333-8333-333333333333 /cams xfs defaults 0 0\n/srv/rec/swap none swap sw 0 0\n")
	disk := func(i int, name, uuid string) inventory.Disk {
		return inventory.Disk{Name: name, Index: i, Size: 1 << 30, New: &inventory.NewDisk{FS: []inventory.NewFS{{Kind: "ext4", ID: uuid}}}}
	}
	for platform, want := range map[string]string{"vmware": "Hard disk 2", "linux": ""} {
		b, err := json.Marshal(receiver.FinalizeJob{Machine: &inventory.Machine{Platform: platform, Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 1 << 30},
			disk(1, "Hard disk 2", "22222222-2222-4222-8222-222222222222"), disk(2, "Hard disk 3", "33333333-3333-4333-8333-333333333333")}}})
		if err != nil {
			t.Fatal(err)
		}
		l, err := neededNew(filepath.Join(root, "root"), put("job.json", string(b)))
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, n := range l {
			got = append(got, n.Disk)
		}
		if strings.Join(got, ",") != want || want != "" && l[0].Why != inventory.NeedPaging {
			t.Errorf("%s: %+v", platform, l)
		}
	}
}
