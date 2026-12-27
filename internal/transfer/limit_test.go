package transfer

import (
	"bytes"
	"compress/flate"
	"io"
	"testing"
)

// The stage that took most of the sender's time is named as the limit; too
// little time measured, or nothing standing out, gives no verdict.
func TestProgressLimit(t *testing.T) {
	for _, c := range []struct {
		p    Progress
		want string
	}{
		{Progress{ReadMS: 90000, WaitMS: 3000, PackMS: 4000, SendMS: 3000}, "read"},
		{Progress{ReadMS: 1000, WaitMS: 30000, PackMS: 1000, SendMS: 1000}, "wait"},
		{Progress{ReadMS: 1000, WaitMS: 1000, PackMS: 20000, SendMS: 1000}, "pack"},
		{Progress{ReadMS: 1000, WaitMS: 2000, PackMS: 1000, SendMS: 16000}, "send"},
		{Progress{ReadMS: 100, WaitMS: 100, PackMS: 100, SendMS: 100}, ""},
		{Progress{ReadMS: 5000, WaitMS: 5000, PackMS: 5000, SendMS: 5000}, ""},
		{Progress{}, ""},
	} {
		if got := c.p.Limit(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.p, got, c.want)
		}
	}
}

// The compression effort is tried in the direction the time shares point
// to and stays only where more data gets through; what does not help is
// taken back and left alone for a while.
func TestCompressionEffortTunesItself(t *testing.T) {
	s := &sender{o: SendOptions{Compress: true}, level: 1}
	sd := &sendDisk{}
	sec := int64(1e9)
	step := func(read, wait, pack, send, sentMiB int64) int {
		sd.tRead += read * sec
		sd.tWait += wait * sec
		sd.tPack += pack * sec
		sd.tSend += send * sec
		sd.stats.SentBytes += sentMiB << 20
		return s.tune(sd)
	}
	if got := step(2, 0, 4, 24, 400); got != 6 {
		t.Fatalf("sending is slow: effort %d, want 6 (on trial)", got)
	}
	if got := step(2, 0, 10, 18, 480); got != 6 || s.tuneTrial {
		t.Fatalf("more data got through at 6: effort %d (trial %v), want 6 kept", got, s.tuneTrial)
	}
	if got := step(2, 0, 10, 18, 480); got != 9 {
		t.Fatalf("sending is still slow: effort %d, want 9 (on trial)", got)
	}
	if got := step(2, 0, 26, 2, 300); got != 6 {
		t.Fatalf("less data got through at 9: effort %d, want 6 again", got)
	}
	// It is left alone for a while, however slow sending looks.
	for k := 0; k < tuneHoldMin; k++ {
		if got := step(2, 0, 10, 18, 480); got != 6 {
			t.Fatalf("at rest after a failed trial (judgement %d): effort %d, want 6", k, got)
		}
	}
	if got := step(2, 0, 10, 18, 480); got != 9 {
		t.Fatalf("after the rest: effort %d, want 9 (on trial again)", got)
	}
	if got := step(2, 0, 26, 2, 300); got != 6 || s.tuneHold != 2*tuneHoldMin {
		t.Fatalf("second failure in a row: effort %d, rest %d; want 6 and %d", got, s.tuneHold, 2*tuneHoldMin)
	}
	s.tuneHold = 0
	// Too little sent or too little work: no judgement, the measurement goes on.
	if got := step(0, 0, 1, 2, 500); got != 6 {
		t.Fatalf("too little work measured: effort %d, want 6", got)
	}
	if got := step(40, 1, 12, 9, 100); got != 6 {
		t.Fatalf("reading the source is slow: effort must stay, got %d", got)
	}
	// The processor is the slow part: down on trial, kept when it helps.
	if got := step(1, 0, 20, 8, 300); got != 1 {
		t.Fatalf("processor slow: effort %d, want 1 (on trial)", got)
	}
	if got := step(1, 0, 6, 22, 400); got != 1 || s.tuneTrial {
		t.Fatalf("more data got through at 1: effort %d, want 1 kept", got)
	}
	// A new disk starts its counters at zero: no jump from that.
	sd2 := &sendDisk{}
	if got := s.tune(sd2); got != 1 {
		t.Fatalf("new disk: effort %d, want 1", got)
	}
	// Switched off by the caller: never tuned.
	f := &sender{o: SendOptions{Compress: true, FixedCompression: true}, level: 1}
	fd := &sendDisk{tSend: 100 * sec}
	fd.stats.SentBytes = 1 << 30
	if got := f.tune(fd); got != 1 {
		t.Fatalf("fixed: effort %d, want 1", got)
	}
}

// A disk is on trial (sideRun): what gets through changes by that. No effort is tried
// meanwhile, and one that was on trial is taken back without a word against it.
func TestCompressionWaitsForADiskOnTrial(t *testing.T) {
	s, sd := &sender{o: SendOptions{Compress: true, Workers: 4}, level: 1}, &sendDisk{}
	step := func(sentMiB int64) int {
		sd.tPack, sd.tSend = sd.tPack+2e9, sd.tSend+26e9
		sd.stats.SentBytes += sentMiB << 20
		return s.tune(sd)
	}
	s.disks.trial = 1
	if got := step(300); got != 1 || s.tuneTrial {
		t.Fatalf("beside a disk on trial: effort %d (trial %v), want 1", got, s.tuneTrial)
	}
	s.disks.trial = 0
	if got := step(300); got == 1 || !s.tuneTrial {
		t.Fatalf("effort %d (trial %v), want another one on trial", got, s.tuneTrial)
	}
	s.disks.trial = 1
	if got := step(3000); got != 1 || s.tuneTrial || s.level != 1 || s.tuneFails != 0 {
		t.Fatalf("a disk came on trial as well: effort %d (%d, trial %v, %d failed), want 1 again", got, s.level, s.tuneTrial, s.tuneFails)
	}
	s.disks.trial = 0
	if got := step(300); got == 1 { // by what came since then, and it is tried again at once
		t.Fatalf("after the disk's trial: effort %d, want another one on trial", got)
	}
}

// Compression can be the brake itself: a new VM with one processor, or a
// fast network. Then none is tried first, and stays where clearly more gets
// through; it is no trap when the network becomes the slow part later.
func TestCompressionSwitchesItselfOff(t *testing.T) {
	sec := int64(1e9)
	start := func() (*sender, func(pack, send, sentMiB int64) int) {
		s := &sender{o: SendOptions{Compress: true, Workers: 4}, level: 1}
		sd := &sendDisk{}
		return s, func(pack, send, sentMiB int64) int {
			sd.tPack += pack * sec
			sd.tSend += send * sec
			sd.stats.SentBytes += sentMiB << 20
			return s.tune(sd)
		}
	}
	// 28 seconds of four workers are 7 on the clock: 240 MB/s, and sending
	// is slow because the new VM cannot unpack faster.
	s, step := start()
	if got := step(6, 22, 1600); got != 0 {
		t.Fatalf("a fast copy that waits in sending: effort %d, want 0 (on trial)", got)
	}
	if got := step(4, 24, 9000); got != 0 || s.tuneTrial {
		t.Fatalf("far more got through without: effort %d (trial %v), want 0 kept", got, s.tuneTrial)
	}
	// Sending is still where the time goes: the light effort gets its try,
	// and is taken back while it is the worse one.
	if got := step(4, 24, 9000); got != 1 {
		t.Fatalf("effort %d, want 1 (on trial)", got)
	}
	if got := step(6, 22, 1600); got != 0 || s.tuneHold != tuneHoldMin {
		t.Fatalf("less got through at 1: effort %d, rest %d", got, s.tuneHold)
	}
	// The network becomes the slow part: back to compressing.
	s.tuneHold = 0
	if got := step(1, 27, 300); got != 1 {
		t.Fatalf("effort %d, want 1 (on trial)", got)
	}
	if got := step(2, 26, 540); got != 1 || s.tuneTrial {
		t.Fatalf("more got through at 1: effort %d, want 1 kept", got)
	}

	// 1 Gbit/s: none is slower, so it is taken back, and the harder effort
	// is what is tried after the rest, not none again.
	s, step = start()
	if got := step(6, 22, 1500); got != 0 {
		t.Fatalf("effort %d, want 0 (on trial)", got)
	}
	if got := step(2, 26, 800); got != 1 {
		t.Fatalf("less got through without: effort %d, want 1 again", got)
	}
	s.tuneHold = 0
	if got := step(6, 22, 1500); got != 6 {
		t.Fatalf("after none was taken back: effort %d, want 6 (on trial)", got)
	}
	if got := step(20, 8, 1500); got != 1 {
		t.Fatalf("effort %d, want 1 again", got)
	}
	s.tuneHold = 0
	if got := step(6, 22, 1500); got != 0 {
		t.Fatalf("after 6 was taken back: effort %d, want 0 (on trial)", got)
	}
	// A little more is not enough: it costs twice the network.
	if got := step(3, 25, 1700); got != 1 {
		t.Fatalf("13%% more without compression: effort %d, want 1 again", got)
	}

	// This machine's processor is the slow part at the light effort.
	_, step = start()
	if got := step(20, 8, 1000); got != 0 {
		t.Fatalf("processor slow at 1: effort %d, want 0 (on trial)", got)
	}
}

func TestPackerOfEachEffort(t *testing.T) {
	block := bytes.Repeat([]byte("hcimig block "), 5000)
	on, off := &sender{o: SendOptions{Compress: true}}, &sender{}
	for _, l := range compressLevels {
		var b bytes.Buffer
		if off.packer(&b, l) != nil {
			t.Errorf("effort %d: compressed although the copy must not", l)
		}
		zw := on.packer(&b, l)
		if l == 0 {
			if zw != nil {
				t.Error("no compression, and yet a compressor")
			}
			continue
		}
		zw.Write(block)
		zw.Close()
		if got, err := io.ReadAll(flate.NewReader(&b)); err != nil || !bytes.Equal(got, block) || b.Len() >= len(block)/4 {
			t.Errorf("effort %d: %d bytes back, %v", l, len(got), err)
		}
	}
}
