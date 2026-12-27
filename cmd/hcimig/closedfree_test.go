package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/transfer"
)

type lookedAtDisk struct{ reads int }

func (d *lookedAtDisk) Info() inventory.Disk { return inventory.Disk{Name: "disk", Size: 1 << 20} }
func (d *lookedAtDisk) ReadAt(p []byte, off int64) (int, error) {
	d.reads++
	return len(p), nil
}

// The map of free space on a disk is right only when nobody works with it: a source
// was started from the boot image, or is off before its disks are opened, after that,
// and when the map is read, or they are read whole. A final copy that goes by the
// record of what was written leaves nothing out and never asks. It does not wait for
// the map then: 5 s on the lab for 60 GB, and 512 MB to read for a volume of 16 TB.
func TestFreeSpaceIsLookedUpOnlyWhereTheSourceIsOff(t *testing.T) {
	for _, k := range []struct {
		what   string
		wasOff bool
		says   []bool // its platform, once the disks are open and later
		err    error
		want   bool
	}{
		{"off", true, []bool{true, true}, nil, true},
		{"it runs", false, []bool{false, false}, nil, false},
		{"started meanwhile", true, []bool{false, true}, nil, false},
		{"started later", true, []bool{true, false}, nil, false},
		{"shut down meanwhile", false, []bool{true, true}, nil, false},
		{"its platform does not answer", true, []bool{true, true}, errors.New("no answer"), false},
	} {
		d, asked := &lookedAtDisk{}, int32(0)
		src := &passSource{wasOff: k.wasOff, isOff: func() (bool, error) { return k.says[atomic.AddInt32(&asked, 1)-1], k.err }}
		look := closedFree(src, &inventory.Machine{}, []transfer.SourceDisk{d}, 0, t.Logf)
		if d.reads > 0 {
			t.Errorf("%s: %d reads of the disk before the copy asked for anything", k.what, d.reads)
		}
		if look.Areas(); (d.reads > 0) != k.want {
			t.Errorf("%s: %d reads", k.what, d.reads)
		}
	}
	here, d := &passSource{}, &lookedAtDisk{}
	if closedFree(here, &inventory.Machine{}, []transfer.SourceDisk{d}, 0, nil).Areas(); d.reads > 0 {
		t.Error("a source that cannot tell was taken for one that is off")
	}
	if closedFree(here, &inventory.Machine{BootImage: true}, []transfer.SourceDisk{d}, 0, t.Logf).Areas(); d.reads == 0 {
		t.Error("a machine that was started from the boot image is read whole")
	}
}

// What a cutover asks of Hyper-V while its source is off: the machine is read and its
// checkpoint taken, what was written is asked once, and whether it stayed off twice
// (when its disks are open, beside the copy, and at the end). Every question is a
// PowerShell that has to start.
func TestWhatAFinalCopyAsksOfHyperVWithItsSourceOff(t *testing.T) {
	h := newHvReplay(t)
	on, off := map[string]interface{}{}, map[string]interface{}{}
	for k, v := range h.answers["inventory"].(map[string]interface{}) {
		on[k], off[k] = v, v
	}
	off["state"] = "Off"
	h.answers["inventory"] = []interface{}{on, off}
	at := func(state string) map[string]interface{} {
		return map[string]interface{}{"state": state, "status": "Operating normally", "drives": []interface{}{h.drive(h.disk, "")}}
	}
	// After the first copy, twice before the order to shut it down, and from then on.
	h.answers["status"] = []interface{}{at("Running"), at("Running"), at("Running"), at("Off")}
	h.answers["shutdown"] = map[string]interface{}{"state": "Off"}
	src, _ := h.source(t)
	const job, tok = "job-hv-asks", "tok-hv-asks-0123456789"
	defer passMemos.Delete(job)
	addr := e2eReceiverThat(t, filepath.Join(h.dir, "out.img"), e2eRawSize, job, tok, func(*inventory.Machine, []transfer.TargetInfo, map[string]string) (string, error) {
		return "adapted", nil
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("{}")) }))
	defer srv.Close()
	mc := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false), id: "n1", secret: "s1"}
	a := &agentFlags{blockKB: 1024, workers: 1, noComp: true}
	for _, cmd := range []manager.Command{{Pass: 1}, {Pass: 2, Final: true, ShutdownFirst: true, FreeLater: true}} {
		cmd.Job, cmd.Token, cmd.Targets, cmd.Options = job, tok, []string{addr}, map[string]string{}
		if _, err := managedPass(mc, a, src, cmd, newPassCtl(job, cmd.Pass)); err != nil {
			t.Fatalf("copy %d: %v\n%s", cmd.Pass, err, h.said.String())
		}
	}
	if r := src.removing(); r != nil {
		<-r.over
	}
	_, ops, _ := strings.Cut(h.ops(), " shutdown ")
	ops, _, _ = strings.Cut(ops, " rct-convert")
	n := map[string]int{}
	for _, op := range strings.Fields(ops) {
		n[op]++
	}
	if n["inventory"] != 1 || n["rct-checkpoint"] != 1 || n["rct-changes"] != 1 || n["status"] != 2 || len(n) != 4 {
		t.Fatalf("asked with the source off: %s", ops)
	}
}
