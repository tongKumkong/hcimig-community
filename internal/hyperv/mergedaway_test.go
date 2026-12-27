package hyperv

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/spaceguard"
	"hcimig/internal/transfer"
)

// mergeHost is a host on which another product's checkpoint is older than the
// one a copy reads from. What the VM wrote between the two lies in a file of its
// own, and when that product removes its checkpoint, Hyper-V merges the file
// into the disk below, cuts it and deletes it (Windows Server 2022).
type mergeHost struct {
	*rctFake
	content map[string][]byte // by the file at the bottom of a disk
	between transfer.Extent   // the place of every disk that only the file between holds
	mu      sync.Mutex
	at      int64             // a read at this offset or after it is the moment of the merge
	merged  bool              // it is over
	named   int               // so many more looks name the old files for the copy's checkpoint
	lost    bool              // the copy's own checkpoint goes too
	other   string            // the file Hyper-V names for each disk of it then
	was     map[string]string // the files between -> the disks below
	opened  []string
}

// mergeDisk reads a chain of files on that host.
type mergeDisk struct {
	h     *mergeHost
	files []string
	data  []byte
}

func (d *mergeDisk) Size() int64     { return int64(len(d.data)) }
func (d *mergeDisk) Close() error    { return nil }
func (d *mergeDisk) Chain() []string { return d.files }
func (d *mergeDisk) MergedAway() string {
	d.h.mu.Lock()
	defer d.h.mu.Unlock()
	if d.h.merged {
		for _, f := range d.files {
			if d.h.was[f] != "" {
				return f
			}
		}
	}
	return ""
}

func (d *mergeDisk) ReadAt(p []byte, off int64) (int, error) {
	if off >= d.h.at && len(p) >= 64<<10 {
		d.h.merge()
	}
	if b := d.h.between; off < b.Offset+b.Length && off+int64(len(p)) > b.Offset && d.MergedAway() != "" {
		return 0, fmt.Errorf("block 1: %w", io.EOF)
	}
	return bytes.NewReader(d.data).ReadAt(p, off)
}

func newMergeHost(t *testing.T) *mergeHost {
	h := &mergeHost{rctFake: newRCTFake(t, "Running"), content: map[string][]byte{}, between: transfer.Extent{Offset: 1 << 20, Length: 512 << 10}, at: 1 << 40, was: map[string]string{}}
	for i, d := range h.drives {
		b := make([]byte, d["size"].(int64))
		for k := range b {
			b[k] = byte(k>>12) + byte(k*7) + byte(i) + 1
		}
		h.content[d["path"].(string)] = b
	}
	if _, err := h.fakeHV.Run(context.Background(), "checkpoint", prelude+"Checkpoint-VM -SnapshotName 'nightly'"); err != nil {
		t.Fatal(err)
	}
	for _, d := range h.drives {
		h.was[d["path"].(string)] = d["parent"].(string)
	}
	return h
}

// merge: the other product removes its checkpoint, and Hyper-V is done with it.
func (h *mergeHost) merge() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.merged {
		return
	}
	h.merged = true
	f := h.fakeHV
	f.mu.Lock()
	defer f.mu.Unlock()
	f.merged = map[string]bool{}
	for a, base := range h.was {
		f.merged[a] = true
		for y, p := range f.parentOf {
			if p == a {
				f.parentOf[y] = base
			}
		}
	}
	for _, d := range f.drives {
		d["parent"] = f.parentOf[d["path"].(string)]
	}
	f.checkpoints = f.checkpoints[1:]
	if h.lost {
		f.checkpoints = nil
	}
}

func (h *mergeHost) Run(ctx context.Context, op, script string) ([]byte, error) {
	h.mu.Lock()
	if h.merged && op == "status-disks" {
		if h.named--; h.named < 0 {
			for _, cp := range h.fakeHV.checkpoints {
				for _, x := range cp["drives"].([]interface{}) {
					if m := x.(map[string]interface{}); h.was[m["path"].(string)] != "" {
						m["path"] = h.was[m["path"].(string)]
						if h.other != "" {
							m["path"] = h.other
						}
					}
				}
			}
		}
	}
	h.mu.Unlock()
	return h.rctFake.Run(ctx, op, script)
}

func (h *mergeHost) open(p string) (VirtualDisk, error) {
	h.mu.Lock()
	h.opened = append(h.opened, p)
	h.mu.Unlock()
	return &mergeDisk{h: h, files: h.chain(p), data: h.content[h.bottom(p)]}, nil
}

func (h *mergeHost) client(dir string) *Client {
	c := rctClient(h.rctFake, dir)
	c.cfg.Runner, c.cfg.OpenDisk = h, h.open
	return c
}

// copyTo is one whole copy of the VM's disks into images in dir, over a real
// connection. It returns the tokens, what the sender ended with, and the images.
func (h *mergeHost) copyTo(t *testing.T, c *Client, dir string) (toks []string, res *transfer.SendResult, err error, images [][]byte) {
	t.Helper()
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	r := &transfer.Receiver{}
	for i, d := range s.Disks {
		td, err := transfer.OpenImageTarget(filepath.Join(dir, fmt.Sprintf("%d.img", i)), d.Info().Size)
		if err != nil {
			t.Fatal(err)
		}
		defer td.Close()
		r.Disks = append(r.Disks, td)
		toks = append(toks, d.(transfer.ChangeTracker).ChangeToken())
	}
	snd, rcv := pair(t)
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); r.Serve(rcv) }()
	res, err = transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: 64 << 10, Workers: 4})
	snd.Close()
	<-done
	if err != nil {
		s.NothingCopied()
	}
	if cerr := s.Close(); cerr != nil {
		t.Fatal(cerr)
	}
	for i := range s.Disks {
		b, rerr := os.ReadFile(filepath.Join(dir, fmt.Sprintf("%d.img", i)))
		if rerr != nil {
			t.Fatal(rerr)
		}
		images = append(images, b)
	}
	return toks, res, err, images
}

// A backup ends while a copy reads that began during it. Until 2026-12-25 every
// place that only the merged file held went over as zeros, with "unreadable
// source range", from a disk that had nothing (the lab, 2026-12-25: 18 places of
// an idle Linux).
func TestAMergeUnderARunningCopyLeavesNothingOut(t *testing.T) {
	for _, tc := range []struct {
		name  string
		at    int64
		named int
	}{
		{"before the first read", 0, 0},
		{"in the middle", 900 << 10, 0},
		{"Hyper-V names the new files a while later", 0, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMergeHost(t)
			h.at, h.named = tc.at, tc.named
			dir := t.TempDir()
			c := h.client(dir)
			said := listen(c)
			toks, res, err, images := h.copyTo(t, c, dir)
			if err != nil {
				t.Fatalf("the copy ended: %v\n%s", err, said.String())
			}
			for i, want := range [][]byte{h.content[bootBase], h.content[dataBase]} {
				if !bytes.Equal(images[i], want) {
					t.Errorf("disk %d of the new VM is not the source's", i)
				}
				if n := res.Disks[i].ReadErrors; n != 0 {
					t.Errorf("disk %d: %d places are called unreadable", i, n)
				}
			}
			if n := strings.Count(said.String(), "Hyper-V merged"); n != 2 {
				t.Errorf("said %d times, want once for each disk:\n%s", n, said.String())
			}
			// The ids are matched on the files the disks have now, and the next
			// copy reads what was written.
			for i, tok := range toks {
				if !c.RecordKept("job-a", tok) {
					t.Errorf("disk %d: the next copy would compare it whole", i)
				}
			}
			h.write(bootBase, 4096, 512)
			if _, ext, errs := rctPass(t, c, toks); errs[0] != nil || errs[1] != nil || fmt.Sprint(ext) != "[[{4096 512}] []]" {
				t.Errorf("the next copy: %v %v", ext, errs)
			}
		})
	}
}

// The merge ends when a disk has been read already: nothing failed, and the ids
// of the reference point are asked about on the file that is there now.
func TestAMergeAfterTheLastReadKeepsTheRecord(t *testing.T) {
	h := newMergeHost(t)
	dir := t.TempDir()
	c := h.client(dir)
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a"})
	if err != nil {
		t.Fatal(err)
	}
	tok := s.Disks[0].(transfer.ChangeTracker).ChangeToken()
	h.merge()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if !c.RecordKept("job-a", tok) || h.matches != 1 {
		t.Fatalf("asked %d times; the next copy would compare the disk whole", h.matches)
	}
}

// What removing the copy's checkpoint can need is reckoned on the file it is
// merged into now, also for a disk that is not read any more.
func TestAMergeUnderACopyDoesNotHideTheRoomItNeeds(t *testing.T) {
	h := newMergeHost(t)
	c := h.client("")
	v := &fakeVolumes{free: map[string]int64{`D:\`: 400 * hvGiB}, total: 1000 * hvGiB}
	c.cfg.VolumeSpace = v.look
	c.cfg.FileSize = func(p string) (int64, error) {
		switch {
		case h.fakeHV.merged[p]:
			return 0, os.ErrNotExist
		case strings.HasSuffix(p, ".avhdx"):
			return 700 << 10, nil
		}
		return 1000 << 10, nil
	}
	s, err := c.Open(context.Background(), vmID, Options{Job: "job-a", Space: &spaceguard.Config{}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, when := range []string{"before", "after"} {
		if st, err := s.Space(); err != nil || len(st) != 1 || st[0].Merge != 2*700<<10 {
			t.Errorf("%s the merge: %+v %v", when, st, err)
		}
		h.merge()
	}
}

// The copy's own checkpoint went with the other one, or Hyper-V names a file for
// it that was not read before (a disk that was restored): the copy ends, and
// nothing goes over as zeros.
func TestAMergeThatCannotBeFollowedEndsTheCopy(t *testing.T) {
	for _, tc := range []struct{ other, want string }{
		{"", "hcimig's checkpoint is not on the VM any more"},
		{`D:\VMs\erp-hv\restored.vhdx`, `Hyper-V names other files for disk SCSI 0:1 of hcimig's checkpoint (D:\VMs\erp-hv\restored.vhdx)`},
	} {
		h := newMergeHost(t)
		h.at, h.lost, h.other = 0, tc.other == "", tc.other
		h.content[tc.other] = make([]byte, len(h.content[bootBase]))
		dir := t.TempDir()
		_, _, err, images := h.copyTo(t, h.client(dir), dir)
		var g *transfer.SourceGoneError
		if !errors.As(err, &g) || !g.Gone || !strings.Contains(err.Error(), "Nothing was replaced by zeros") || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v", err)
		}
		for _, x := range images { // what was not copied is still as it was: nothing
			for i := h.between.Offset; i < h.between.Offset+h.between.Length; i++ {
				if x[i] != 0 {
					t.Fatal("a place of the file that is gone was written")
				}
			}
		}
	}
}

func pair(t *testing.T) (snd, rcv *proto.Conn) {
	t.Helper()
	cert, fp, err := proto.SelfSigned()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", proto.ServerTLS(cert))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan *proto.Conn, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- nil
			return
		}
		pc := proto.NewConn(c)
		if _, _, err := proto.ServerHandshake(pc, fp, func(role, job string) (string, bool) { return "secret", true }); err != nil {
			pc = nil
		}
		got <- pc
	}()
	c, seen, err := proto.DialTLS(ln.Addr().String(), 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	snd = proto.NewConn(c)
	if err := proto.ClientHandshake(snd, proto.RoleSender, "job-a", "secret", seen); err != nil {
		t.Fatal(err)
	}
	if rcv = <-got; rcv == nil {
		t.Fatal("no connection")
	}
	return snd, rcv
}
