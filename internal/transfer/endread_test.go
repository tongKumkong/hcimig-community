package transfer

import (
	"path/filepath"
	"sync"
	"testing"

	"hcimig/internal/inventory"
)

// endingDisk writes down when it was read and when the pass was through with it.
type endingDisk struct {
	SourceDisk
	name string
	mu   *sync.Mutex
	log  *[]string
}

func (d endingDisk) note(what string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if l := *d.log; len(l) == 0 || l[len(l)-1] != what+d.name {
		*d.log = append(l, what+d.name)
	}
}

func (d endingDisk) ReadAt(p []byte, off int64) (int, error) {
	d.note("read ")
	return d.SourceDisk.ReadAt(p, off)
}
func (d endingDisk) EndRead() { d.note("end ") }

// A source whose reading takes up something that others wait for is told when
// the pass is through with a disk: after the disk's last read, and before the
// next disk is read (SCP: a cluster node serves few disks at once).
func TestADiskIsToldWhenItsReadingEnds(t *testing.T) {
	dir := t.TempDir()
	const size = 2 << 20
	var mu sync.Mutex
	var log []string
	var src []SourceDisk
	var dst []TargetDisk
	for i, n := range []string{"a", "b"} {
		fd, err := OpenImage(mkImage(t, dir, n+".img", size, int64(i+1)), i)
		if err != nil {
			t.Fatal(err)
		}
		defer fd.Close()
		td, err := OpenImageTarget(filepath.Join(dir, n+".out"), size)
		if err != nil {
			t.Fatal(err)
		}
		defer td.Close()
		src, dst = append(src, endingDisk{fd, n, &mu, &log}), append(dst, td)
	}
	snd, rcv, err := pair(t, "secret", "secret")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); defer rcv.Close(); (&Receiver{Disks: dst}).Serve(rcv) }()
	_, err = Send(snd, &inventory.Machine{Hostname: "test", OS: "test", Firmware: "bios"}, src, SendOptions{BlockSize: 64 << 10, Workers: 2})
	snd.Close()
	<-done
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"read a", "end a", "read b", "end b"}
	if len(log) != len(want) {
		t.Fatalf("got %v", log)
	}
	for i := range want {
		if log[i] != want[i] {
			t.Fatalf("got %v", log)
		}
	}
}
