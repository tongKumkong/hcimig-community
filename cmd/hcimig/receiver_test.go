package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// The adaptation looks for the copied system on every disk that the machine shows,
// and writes to it: it begins when the disks on USB are out of reach, and does not
// begin when one of them is not. The same goes for the look at that system.
func TestTheLastStepBeginsWithoutTheDisksOnUSB(t *testing.T) {
	var did []string
	var stays error
	rc := &transfer.Receiver{
		FinalizeT: func(*trace.Logger, *inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
			did = append(did, "adapted")
			return "log", nil
		},
		Look: func(*trace.Logger, []transfer.TargetInfo) (*inventory.GuestLook, error) {
			did = append(did, "looked")
			return &inventory.GuestLook{}, nil
		},
	}
	hideFirst(rc, func(_ *trace.Logger, own []transfer.TargetInfo) error {
		did = append(did, "all but "+own[0].Device+" away")
		return stays
	})
	own := []transfer.TargetInfo{{Device: "/dev/sdb"}}
	for _, c := range []struct {
		stays error
		want  string
	}{
		{nil, "[all but /dev/sdb away adapted all but /dev/sdb away looked]"},
		{errors.New("sda stays in reach"), "[all but /dev/sdb away all but /dev/sdb away]"},
	} {
		did, stays = nil, c.stays
		out, err := rc.FinalizeT(nil, nil, own, nil)
		look, lerr := rc.Look(nil, own)
		if fmt.Sprint(did) != c.want || err != c.stays || lerr != c.stays || (out == "log") != (err == nil) || (look != nil) != (lerr == nil) {
			t.Errorf("with %v: %v, %v, %v; want %s", c.stays, did, err, lerr, c.want)
		}
	}
	hideFirst(&transfer.Receiver{}, nil) // neither of the two is set: nothing to put it before
}

// A new machine that lacks a disk and has one on USB that nobody chose: the refusal
// names that one and what to do. It does not say that the source's disk has grown.
func TestARefusalForADiskOnUSBDoesNotBlameTheSource(t *testing.T) {
	tl := trace.New(trace.Options{Node: "t", Role: "source", Stderr: io.Discard})
	dir, tok := t.TempDir(), "tok-usb-0123456789ab"
	f := &fakeSource{img: randImage(t, dir, 2<<20)}
	own, err := transfer.OpenImageTarget(filepath.Join(dir, "out.img"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { own.Close() })
	const grown, choose = "it was made larger since. Shut the new VM down, make its disk for it at least as large", "press 7 on the screen of the new machine"
	for _, c := range []struct {
		left      []transfer.DiskRef
		says, not string
	}{{nil, grown, choose}, {[]transfer.DiskRef{{Name: "sdb", Size: 4 << 30}}, choose, grown}} {
		addr := e2eServe(t, &transfer.Receiver{Disks: []transfer.TargetDisk{own}, OnUSB: c.left}, "job1", tok)
		_, err := runPassCtl(tl.With("job1", 1), f.pass(), addr, "job1", tok, false, nil, (&agentFlags{blockKB: 256, workers: 2}).sendOptions(nil), 0, nil, newPassCtl("job1", 1))
		if err == nil || !strings.Contains(err.Error(), c.says) || strings.Contains(err.Error(), c.not) {
			t.Errorf("on USB %v: %v", c.left, err)
		}
	}
}
