package vmware

import (
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"hcimig/internal/proto"
	"hcimig/internal/transfer"
)

// TestSnapshotRemovedWhenThePassIsStopped: the operator stops a running copy
// of a VMware VM. The agent closes its data connection (that is all "abort"
// does to the transfer); the transfer ends with an error and the agent's
// normal clean-up removes exactly the snapshot it made.
func TestSnapshotRemovedWhenThePassIsStopped(t *testing.T) {
	f := newFake(t)
	vm, _ := f.webVM("vm-1", "poweredOn")
	c := connect(t, f)
	s, err := c.Open("vm-1", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 1 {
		t.Fatalf("no snapshot taken: %v", f.created)
	}
	var targets []transfer.TargetDisk
	dir := t.TempDir()
	for i, d := range s.Disks {
		td, err := transfer.OpenImageTarget(filepath.Join(dir, fmt.Sprintf("t%d.img", i)), d.Info().Size+1<<20)
		if err != nil {
			t.Fatal(err)
		}
		defer td.Close()
		targets = append(targets, td)
	}
	a, b := net.Pipe()
	snd, rcv := proto.NewConn(a), proto.NewConn(b)
	r := &transfer.Receiver{Disks: targets}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); r.Serve(rcv); rcv.Close() }()
	started := make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		_, err := transfer.Send(snd, s.Machine, s.Disks, transfer.SendOptions{BlockSize: 64 << 10, Workers: 2, LimitBytesPerSec: 256 << 10,
			Progress: func(p transfer.Progress) {
				if p.TotalDone > 0 {
					once.Do(func() { close(started) })
				}
			}})
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy did not start")
	}
	snd.Close() // abort
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the stopped transfer reported success")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the transfer did not end after its connection was closed")
	}
	wg.Wait()
	if len(vm.snaps) != 1 {
		t.Fatal("the snapshot went away before the clean-up")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(vm.snaps) != 0 || len(f.removed) != 1 || f.removed[0] != f.created[0] {
		t.Fatalf("snapshot not removed after the stop: created %v removed %v", f.created, f.removed)
	}
}
