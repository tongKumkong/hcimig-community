package main

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// scpReader is the reader of a running VM of a stand-in for SCP.
func scpReader(t *testing.T, settle time.Duration) (*scptest.Fake, string, *passSource) {
	was := scpSettle
	scpSettle = settle
	defer func() { scpSettle = was }()
	f := scptest.New(t)
	vm := f.AddServer("db01", scptest.PoolA, "fe:fc:fe:00:00:02", 4, 8192, 20480)
	f.Start("db01")
	t.Setenv("HCIMIG_SCP_ACCESS_KEY", scptest.AccessKey)
	t.Setenv("HCIMIG_SCP_SECRET_KEY", scptest.SecretKey)
	return f, vm, scpSource(&agentFlags{scp: f.URL(), scpFingerprint: f.Fingerprint(), vm: vm})
}

// The reader of an SCP source answers what is asked before anything is done to
// the source for a cutover: is the platform backing the VM up, and is there room
// for the snapshot. Until 2026-12-24 it had neither answer. It changes nothing.
func TestSCPReaderIsAskedBeforeACutover(t *testing.T) {
	f, vm, src := scpReader(t, 20*time.Millisecond)
	if err := src.refuses(finalAsk{off: true}); err != nil {
		t.Errorf("no backup runs: %v", err)
	}
	f.SetDatastore(vm, "vs-prod", 1000<<10, 400<<10)
	if err := src.spaceCheck(); err != nil {
		t.Errorf("600 GiB are free: %v", err)
	}
	f.SetDatastore(vm, "vs-prod", 1000<<10, 980<<10)
	if err := src.spaceCheck(); asSpaceLow(err) == nil {
		t.Errorf("20 GiB of 1000 are free: %v", err)
	}
	f.PlatformBacksUp(vm, 1000)
	if err := src.refuses(finalAsk{off: true}); err == nil || !transfer.IsHeld(err.Error()) {
		t.Errorf("a backup runs: %v", err)
	}
	if n := len(f.Calls("POST ")); n != 0 {
		t.Errorf("%d calls that change something", n)
	}
}

// SCP shows the VM as "Backing up" for a moment after hcimig's own copy has let
// go of it. That is no backup to wait for.
func TestSCPReaderLetsItsOwnLockEnd(t *testing.T) {
	f, vm, src := scpReader(t, 2*time.Second)
	f.PlatformBacksUp(vm, 1000)
	go func() {
		time.Sleep(20 * time.Millisecond)
		f.PlatformBacksUp(vm, 0)
	}()
	if err := src.refuses(finalAsk{off: true}); err != nil {
		t.Error(err)
	}
}

// SCP carries out what it is asked to for the source of a cutover, and its answer
// is lost: the reader goes by what the VM does. A source that goes off is not
// read as one that runs, and one that is on again is not called off.
func TestSCPReaderGoesByTheVMWhenAnAnswerIsLost(t *testing.T) {
	again := scpAgain
	scpAgain = time.Millisecond
	defer func() { scpAgain = again }()
	f, _, src := scpReader(t, time.Millisecond)
	for _, how := range []string{"done-cut", "done-502"} {
		lose := func(method, end string) {
			n := 0
			f.Lose = func(m, path string) string {
				if m == method && strings.HasSuffix(path, end) {
					if n++; n == 1 {
						return how
					}
				}
				return ""
			}
		}
		lose("POST", "/stop")
		if did, _, err := shutJob(tl().With("j1", 3), src, "j1"); !did {
			t.Errorf("%s: the source was shut down, and nobody says so (%v)", how, err)
		}
		lose("POST", "/start")
		if err := src.start(); err != nil {
			t.Errorf("%s: started, and said to be off: %v", how, err)
		}
		if off, err := src.isOff(); off || err != nil {
			t.Errorf("%s: off %v, %v", how, off, err)
		}
		lose("PUT", "")
		cards, ok, err := disconnectFirst(tl().With("j1", 3), src)
		if !ok || len(cards) != 1 || err != nil {
			t.Fatalf("%s: its card went off, and nobody says so: %v, %v", how, cards, err)
		}
		lose("PUT", "")
		if did, err := src.reconnect(cards); err != nil {
			t.Errorf("%s: %s %v", how, did, err)
		}
	}
}

// recordReads: how often the VM's record was asked for after the first from calls.
func recordReads(f *scptest.Fake, vm string, from int) (n int) {
	for _, c := range f.Calls("")[from:] {
		if strings.HasPrefix(c, "GET ") && strings.HasSuffix(c, "/servers/"+vm+"?") {
			n++
		}
	}
	return n
}

// The record that a new reader finds its VM by is also its first look at it. Every later look
// asks SCP: a person who orders one has changed something.
func TestSCPReaderDescribesTheVMItHasJustFound(t *testing.T) {
	f, vm, src := scpReader(t, time.Millisecond)
	for i, want := range []int{1, 2, 3} {
		if i > 0 {
			f.SetField(vm, "name", "db01-new")
		}
		m, err := src.inventory()
		if err != nil || i > 0 != (m.Hostname == "db01-new") {
			t.Fatalf("look %d: %+v, %v", i+1, m, err)
		}
		if n := recordReads(f, vm, 0); n != want {
			t.Errorf("SCP was asked for the VM's record %d times up to look %d, want %d", n, i+1, want)
		}
	}
}

// SCP takes 1 to 3 s for a VM's record and up to 13 s right after an order (6.12, the lab,
// 2026-12-26). It is asked for once before the source is told to shut down, and once when
// the source is off.
func TestSCPReaderLooksOnceAtASourceThatIsOff(t *testing.T) {
	f, vm, src := scpReader(t, time.Millisecond)
	looks := func(from int) int { return recordReads(f, vm, from) }
	from := len(f.Calls(""))
	if did, _, err := shutJob(tl().With("j1", 3), src, "j1"); !did || err != nil {
		t.Fatalf("the shutdown: %v %v", did, err)
	}
	if n := looks(from); n != 1 {
		t.Errorf("the VM was looked up %d times for its shutdown, want once", n)
	}
	f.SetField(vm, "encrypted", 1) // ends the copy after what is asked first
	from = len(f.Calls(""))
	if _, _, _, err := src.open(tl().With("j1", 3), true, nil); err == nil {
		t.Fatal("a VM with encrypted disks was opened")
	}
	if n := looks(from); n != 1 {
		t.Errorf("the VM that is off was looked up %d times before its snapshot, want once", n)
	}
}
