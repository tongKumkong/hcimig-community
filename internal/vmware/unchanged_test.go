package vmware

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/transfer"
)

// A powered-off VM whose disks carry the same content id as at the last
// pass is not read again (on the lab the cutover of such a VM read 60 GiB
// a second time in 33 minutes and sent nothing). A new content id (VMware
// writes one at the first change after a disk is opened, so after any start
// of the VM that wrote) means everything is compared as before.
func TestPoweredOffVMIsNotReadTwice(t *testing.T) {
	f := newFake(t)
	_, data := f.webVM("vm-1", "poweredOff")
	c := connect(t, f)
	dir := t.TempDir()
	var targets []transfer.TargetDisk
	var paths []string
	r := &transfer.Receiver{}
	var memo *transfer.PassMemo

	pass := func() (*transfer.SendResult, *Session) {
		t.Helper()
		s, err := c.Open("vm-1", Options{})
		if err != nil {
			t.Fatal(err)
		}
		if targets == nil {
			for i, d := range s.Disks {
				p := filepath.Join(dir, fmt.Sprintf("t%d.img", i))
				td, err := transfer.OpenImageTarget(p, d.Info().Size)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { td.Close() })
				targets = append(targets, td)
				paths = append(paths, p)
			}
			r.Disks = targets
		}
		snd, rcv, err := pair(t, "secret", "secret")
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var rerr error
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer rcv.Close()
			_, rerr = r.Serve(rcv)
		}()
		res, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: 64 << 10, Workers: 4, Last: memo})
		snd.Close()
		wg.Wait()
		if cerr := s.Close(); cerr != nil {
			t.Fatal(cerr)
		}
		if err != nil || rerr != nil {
			t.Fatalf("send: %v, receive: %v", err, rerr)
		}
		memo = res.Memo
		return res, s
	}
	notRead := func(res *transfer.SendResult) (n int64) {
		for _, d := range res.Disks {
			n += d.NotRead
		}
		return n
	}

	// First copy: everything is read, and the session says what it will
	// compare next time.
	res, s := pass()
	if res.SourceUnchanged || notRead(res) != 0 {
		t.Fatalf("first pass skipped something: %+v", res.Disks)
	}
	for _, d := range s.Disks {
		if tok := d.(*Disk).StateToken(); !strings.Contains(tok, "cid=fffffffe") {
			t.Fatalf("state token of a powered-off VM's disk: %q", tok)
		}
	}
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "content ids of the disks: fffffffe") {
		t.Fatalf("the notes do not name the content ids: %q", s.Machine.Notes)
	}
	if memo == nil {
		t.Fatal("no memo after the first pass")
	}

	// Second pass, nothing happened to the VM: checked, not read again.
	before := f.count("GET")
	res, _ = pass()
	if !res.SourceUnchanged {
		t.Fatal("the unchanged powered-off VM was read again")
	}
	var blocks int64
	for _, d := range res.Disks {
		blocks += d.Blocks
	}
	if blocks > 3*256 && notRead(res) == 0 {
		t.Fatalf("nothing was skipped: %+v", res.Disks)
	}
	t.Logf("second pass: %d of %d blocks not read, %d GETs", notRead(res), blocks, f.count("GET")-before)

	// The VM was started in between and wrote: VMware gave the first disk a
	// new content id. Everything is compared, and the change arrives.
	f.mu.Lock()
	var flat string
	for k, v := range f.files {
		if strings.HasSuffix(k, ".vmdk") && !strings.HasSuffix(k, "-flat.vmdk") && bytes.Contains(v, []byte("CID=fffffffe")) && flat == "" {
			f.files[k] = bytes.Replace(v, []byte("CID=fffffffe"), []byte("CID=0a1b2c3d"), 1)
			flat = strings.TrimSuffix(k, ".vmdk") + "-flat.vmdk"
		}
	}
	changed := f.files[flat]
	copy(changed[len(changed)/2:], []byte("written while the VM was running"))
	f.mu.Unlock()
	if flat == "" || changed == nil {
		t.Fatal("test setup: no descriptor found to change")
	}
	res, _ = pass()
	if res.SourceUnchanged || notRead(res) != 0 {
		t.Fatalf("a VM with a new content id was not read: %+v", res.Disks)
	}
	var sent int64
	for _, d := range res.Disks {
		sent += d.SentBlocks
	}
	if sent != 1 {
		t.Fatalf("expected the one changed block to be sent, got %d", sent)
	}
	found := false
	for i := range paths {
		got, _ := os.ReadFile(paths[i])
		if bytes.Contains(got, []byte("written while the VM was running")) {
			found = true
		}
		_ = data
	}
	if !found {
		t.Fatal("the change did not arrive at the destination")
	}
}

// A running VM gives no state token: each pass reads a new snapshot.
func TestRunningVMHasNoStateToken(t *testing.T) {
	f := newFake(t)
	f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range s.Disks {
		if tok := d.(*Disk).StateToken(); tok != "" {
			t.Fatalf("a running VM's disk has a state token: %q", tok)
		}
	}
}

func TestDescriptorCID(t *testing.T) {
	for in, want := range map[string]string{
		"# Disk DescriptorFile\nversion=1\nCID=FFFFFFFE\nparentCID=ffffffff\n": "fffffffe",
		"CID = 0a1b2c3d\n":            "0a1b2c3d",
		"parentCID=ffffffff\n":        "",
		"CID=not-hex\n":               "",
		"":                            "",
		"ddb.x = \"CID=1\"\nCID=12\n": "12",
	} {
		if got := descriptorCID([]byte(in)); got != want {
			t.Errorf("descriptorCID(%q) = %q, want %q", in, got, want)
		}
	}
}
