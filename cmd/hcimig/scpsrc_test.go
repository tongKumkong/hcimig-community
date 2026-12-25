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
		if did, _, err := shutFirst(tl().With("j1", 3), src, "j1"); !did {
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
