package transfer

import (
	"bytes"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/inventory"
	"hcimig/internal/proto"
)

// passOverPipe runs one pass over an in-memory connection (no port).
func passOverPipe(t *testing.T, r *Receiver, src string, o SendOptions) (*SendResult, error) {
	t.Helper()
	a, b := net.Pipe()
	snd, rcv := proto.NewConn(a), proto.NewConn(b)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); defer rcv.Close(); r.Serve(rcv) }()
	d, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	res, err := Send(snd, &inventory.Machine{Hostname: "t", OS: "test", Firmware: "bios"}, []SourceDisk{d}, o)
	snd.Close()
	wg.Wait()
	return res, err
}

// A final pass repeated after its connection broke gets the result of the
// adaptation that already ran; the guest is never adapted twice. An
// operator's new cutover (not a resume) adapts again.
func TestResumedFinalPassFinalizesOnce(t *testing.T) {
	dir := t.TempDir()
	const size = 4 << 20
	src := mkImage(t, dir, "src.img", size, 7)
	tgt, err := OpenImageTarget(dir+"/dst.img", size)
	if err != nil {
		t.Fatal(err)
	}
	runs := 0
	r := &Receiver{Disks: []TargetDisk{tgt}, Finalize: func(*inventory.Machine, []TargetInfo, map[string]string) (string, error) {
		runs++
		return "adapted", nil
	}}
	res, err := passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20, Final: true, FinalID: "cut-1"})
	if err != nil || !res.FinalizeOK || runs != 1 {
		t.Fatalf("first final pass: %v ok=%v runs=%d", err, res != nil && res.FinalizeOK, runs)
	}
	res, err = passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20, Final: true, ResumeFinal: true, FinalID: "cut-1"})
	if err != nil || !res.FinalizeOK || res.FinalizeLog != "adapted" || runs != 1 || len(res.Disks) != 0 {
		t.Fatalf("resumed final pass: %v ok=%v runs=%d disks=%d", err, res != nil && res.FinalizeOK, runs, len(res.Disks))
	}
	res, err = passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20, Final: true, FinalID: "cut-2"})
	if err != nil || runs != 2 {
		t.Fatalf("operator's new cutover: %v runs=%d", err, runs)
	}
	// A normal pass in between forgets the result: a resume then copies
	// and adapts again (its blocks changed the disks).
	passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20})
	if _, err := passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20, Final: true, ResumeFinal: true}); err != nil || runs != 3 {
		t.Fatalf("resume after a normal pass: %v runs=%d", err, runs)
	}
	same(t, src, dir+"/dst.img", size)
}

// Keep-alive: a peer that goes silent (the link died without a FIN) is
// noticed after the idle time, even while this end only waits.
func TestKeepaliveDetectsSilentPeer(t *testing.T) {
	a, b := net.Pipe()
	defer b.Close()
	c := proto.NewConn(a)
	go func() { // the far end reads (so pings can be written) but never answers
		buf := make([]byte, 64)
		for {
			if _, err := b.Read(buf); err != nil {
				return
			}
		}
	}()
	c.StartKeepalive(20*time.Millisecond, 200*time.Millisecond)
	start := time.Now()
	_, _, err := c.ReadFrame(nil)
	if err == nil || time.Since(start) > 2*time.Second || time.Since(start) < 150*time.Millisecond {
		t.Fatalf("silent peer: err %v after %s", err, time.Since(start))
	}
	// Ping frames are invisible to the reader.
	x, y := net.Pipe()
	px, py := proto.NewConn(x), proto.NewConn(y)
	px.StartKeepalive(5*time.Millisecond, time.Second)
	go func() { time.Sleep(50 * time.Millisecond); px.WriteJSON(map[string]string{"op": "x"}) }()
	var m map[string]string
	if err := py.ReadJSON(&m); err != nil || m["op"] != "x" {
		t.Fatalf("frame after pings: %v %v", m, err)
	}
	x.Close()
	y.Close()
}

// A destination VM keeps one connection parked (at the relay) and serves a
// sender on another. The silent parked connection must not block the real
// session: this deadlocked a lab migration (the copy never started).
func TestSilentConnectionDoesNotBlockSession(t *testing.T) {
	dir := t.TempDir()
	size := int64(3 << 20)
	src := mkImage(t, dir, "src.img", size, 11)
	tgt, err := OpenImageTarget(dir+"/dst.img", size)
	if err != nil {
		t.Fatal(err)
	}
	r := &Receiver{Disks: []TargetDisk{tgt}}

	// The parked connection: accepted, never says anything.
	pa, pb := net.Pipe()
	defer pa.Close()
	go r.Serve(proto.NewConn(pb))
	time.Sleep(50 * time.Millisecond) // let it reach its wait

	done := make(chan error, 1)
	go func() {
		_, err := passOverPipe(t, r, src, SendOptions{BlockSize: 1 << 20})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("pass with a silent connection parked: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the pass never started: the silent connection holds the session")
	}
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dir + "/dst.img")
	if !bytes.Equal(a, b[:len(a)]) {
		t.Fatal("copy differs")
	}
}

// A destination that accepts the connection and never answers must fail the
// pass with a network-style error, not hang it for ever.
func TestSenderGivesUpOnSilentDestination(t *testing.T) {
	old := helloTimeout
	helloTimeout = 200 * time.Millisecond
	defer func() { helloTimeout = old }()
	dir := t.TempDir()
	src := mkImage(t, dir, "src.img", 1<<20, 12)
	d, err := OpenImage(src, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	a, b := net.Pipe()
	defer b.Close()
	go io.Copy(io.Discard, b) // reads the hello, says nothing
	start := time.Now()
	_, err = Send(proto.NewConn(a), &inventory.Machine{Hostname: "t", OS: "test", Firmware: "bios"}, []SourceDisk{d}, SendOptions{BlockSize: 1 << 20})
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > 5*time.Second {
		t.Fatalf("want a timeout error quickly, got %v after %s", err, time.Since(start))
	}
}
