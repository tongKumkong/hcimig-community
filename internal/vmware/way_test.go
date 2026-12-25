package vmware

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"hcimig/internal/transfer"
)

// wayRig: a VM whose first disk is big enough to measure, read over /folder
// at the pace of a vCenter in between and over NFC at the host's.
type wayRig struct {
	f    *fakeVC
	vm   *fakeVM
	nf   *fakeNFC
	c    *Client
	data []byte
}

func newWayRig(t *testing.T, power string) *wayRig {
	size, min, idle, step := raSize, wayMin, nfcIdle, wayTime
	raSize, wayMin, nfcIdle, wayTime = 64<<10, 2<<20, 5*time.Millisecond, 200*time.Millisecond
	readAhead = true
	t.Cleanup(func() { raSize, wayMin, nfcIdle, wayTime, readAhead = size, min, idle, step, false })
	r := &wayRig{f: newFake(t), nf: &fakeNFC{}, data: make([]byte, 4<<20)}
	for i := range r.data {
		r.data[i] = byte(i>>16) ^ byte(i>>9)*7 ^ byte(i) | 1
	}
	r.vm = &fakeVM{id: "vm-7", name: "db01", power: power, guest: "Ubuntu Linux (64-bit)", firmware: "bios", cpus: 2, mem: 2048, tools: "guestToolsRunning",
		ctrls: ctrlXML("ParaVirtualSCSIController", 1000, 0, "SCSI controller 0"),
		disks: []fakeDisk{{key: 2000, ctrl: 1000, unit: 0, label: "Hard disk 1", file: "[datastore 1] db01/db01.vmdk", capacity: int64(len(r.data))}}}
	r.f.addVM(r.vm)
	r.f.addDiskFiles("datastore 1", "db01/db01.vmdk", r.data)
	r.nf.disks = map[string][]byte{"[datastore 1] db01/db01.vmdk": r.data}
	useFakeNFC(t, r.nf)
	r.c = connect(t, r.f)
	r.f.latency = 3 * time.Millisecond
	return r
}

// pass opens the VM, reads all of the disk as a first copy does (or, delta,
// one block of it as a later one) and compares it; what came over /folder
// and over NFC is returned.
func (r *wayRig) pass(t *testing.T, o Options, delta bool) (folder, over int) {
	t.Helper()
	r.nf.mu.Lock()
	n0 := 0
	for _, n := range r.nf.reads {
		n0 += n
	}
	r.nf.mu.Unlock()
	r.f.mu.Lock()
	f0 := r.f.rangedGets
	r.f.mu.Unlock()
	s, err := r.c.Open("vm-7", o)
	if err != nil {
		t.Fatal(err)
	}
	d := s.Disks[0].(transfer.Prefetcher)
	if delta {
		d.Prefetch([]transfer.Extent{{Offset: 1 << 20, Length: 1 << 20}})
		b := make([]byte, 1<<20)
		if _, err := s.Disks[0].ReadAt(b, 1<<20); err != nil || !bytes.Equal(b, r.data[1<<20:2<<20]) {
			t.Fatalf("a later copy read other bytes: %v", err)
		}
	} else {
		d.Prefetch(nil)
		if !bytes.Equal(readAll(t, s.Disks[0]), r.data) {
			t.Fatal("the copy read other bytes")
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	r.nf.mu.Lock()
	defer r.nf.mu.Unlock()
	for _, n := range r.nf.reads {
		over += n
	}
	r.f.mu.Lock()
	defer r.f.mu.Unlock()
	return r.f.rangedGets - f0, over - n0
}

// A powered-off VM is served by /folder, through vCenter. When the host's
// NFC service gives the same bytes faster, the copy reads there, and so do
// the later ones and the final one, which measure nothing.
func TestFasterWayIsTaken(t *testing.T) {
	r := newWayRig(t, "poweredOff")
	folder, over := r.pass(t, Options{}, false)
	if folder > 2+wayAreas || over < 2*wayAreas+4 {
		t.Fatalf("first copy: %d requests to vCenter and %d over NFC, want the measured areas and then NFC alone", folder, over)
	}
	for _, o := range []Options{{}, {Final: true}} {
		if folder, over = r.pass(t, o, true); folder != 0 || over == 0 {
			t.Fatalf("a later copy (final: %v): %d requests to vCenter, %d over NFC", o.Final, folder, over)
		}
	}
	// NFC works no more: a later copy is not lost by it.
	r.nf.refuse = errors.New("connection refused")
	if folder, _ = r.pass(t, Options{Final: true}, true); folder == 0 {
		t.Fatal("nothing was read from vCenter")
	}
}

// The final copy measures nothing, and a copy of a few blocks neither.
func TestWaysAreNotMeasuredInAFinalCopy(t *testing.T) {
	r := newWayRig(t, "poweredOff")
	if _, over := r.pass(t, Options{Final: true}, false); over != 0 {
		t.Fatalf("a final copy read %d times over NFC to measure it", over)
	}
	if _, over := r.pass(t, Options{}, true); over != 0 {
		t.Fatalf("a copy of one block read %d times over NFC to measure it", over)
	}
}

// NFC is not taken when it is slower, gives other bytes or cannot be
// reached; that is found once and not looked at again.
func TestTheOtherWayStays(t *testing.T) {
	for name, set := range map[string]func(r *wayRig){
		"slower": func(r *wayRig) { r.nf.delay = 150 * time.Millisecond },
		"other bytes": func(r *wayRig) {
			r.nf.disks["[datastore 1] db01/db01.vmdk"] = append([]byte{0}, r.data[:len(r.data)-1]...)
		},
		"port closed": func(r *wayRig) { r.nf.refuse = errors.New("connection refused") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newWayRig(t, "poweredOff")
			set(r)
			r.pass(t, Options{}, false)
			if _, over := r.pass(t, Options{}, false); over != 0 {
				t.Fatalf("looked at again: %d reads over NFC", over)
			}
			if v, ok := r.c.ways.Load("esx01.example"); !ok || v.(bool) {
				t.Fatalf("found for the host: %v %v", v, ok)
			}
		})
	}
}

// NFC was taken and breaks down in the middle of a copy: the file is read
// through vCenter as before, and the copy goes on.
func TestTheOtherWayTakesOver(t *testing.T) {
	r := newWayRig(t, "poweredOff")
	r.c.retries = 1
	s, err := r.c.Open("vm-7", Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	d := s.Disks[0].(*Disk)
	d.Prefetch(nil)
	if d.nfc.Load() == nil {
		t.Fatal("NFC was not taken")
	}
	b := make([]byte, 1<<20)
	if _, err := d.ReadAt(b, 0); err != nil {
		t.Fatal(err)
	}
	r.nf.mu.Lock()
	r.nf.failNext, r.nf.refuse = 1, errors.New("connection refused")
	r.nf.mu.Unlock()
	if !bytes.Equal(readAll(t, d), r.data) {
		t.Fatal("the copy read other bytes")
	}
	if d.nfc.Load() != nil {
		t.Fatal("still over NFC")
	}
}

// ESXi 7 and later: the running VM was read over NFC, because /folder
// refuses it. Shut down for the final copy, it is read the same way.
func TestShutDownVMIsReadAsItWasWhileItRan(t *testing.T) {
	r := newWayRig(t, "poweredOn")
	r.c.retries = 0
	r.f.failReads = true
	r.pass(t, Options{}, true)
	r.vm.power, r.f.failReads = "poweredOff", false
	if folder, over := r.pass(t, Options{Final: true}, true); folder != 0 || over == 0 {
		t.Fatalf("the final copy: %d requests to vCenter, %d over NFC", folder, over)
	}
	r.nf.refuse = errors.New("connection refused")
	if folder, _ := r.pass(t, Options{Final: true}, true); folder == 0 {
		t.Fatal("nothing was read from vCenter")
	}
}
