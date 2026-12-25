package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hcimig/internal/inventory"
	"hcimig/internal/manager"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
	"hcimig/internal/vmware"
)

// A copy is stopped while its source is being opened, and the platform does not
// answer: the report of the stopped copy names what may be on the VM.
func TestAStoppedCopyNamesWhatStaysOnTheSource(t *testing.T) {
	ctl := newPassCtl("job1", 1)
	src := &passSource{name: "db1", platform: "scp", open: func(*trace.Logger, bool, []string) (*inventory.Machine, []transfer.SourceDisk, func() error, error) {
		ctl.abort()
		return nil, nil, nil, &inventory.LeftError{Left: []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}}, Err: errors.New("no answer")}
	}}
	_, err := runPassCtl(tl().With("job1", 1), src, "127.0.0.1:1", "job1", "tok", false, nil, transfer.SendOptions{}, 0, nil, ctl)
	if w := src.left.Load(); !errors.Is(err, errStopped) || w == nil || w.Left[0].Name != "hcimig-1" {
		t.Fatalf("%v, %+v", err, w)
	}
}

// What a platform's session says stays on the source goes with the report of
// the copy; other errors at its end say nothing of the kind.
func TestTheReportNamesWhatStaysOnTheSource(t *testing.T) {
	w := leftOnSource(fmt.Errorf("closing: %w", &vmware.LeftError{VM: "vm-1", Snapshot: "hcimig-1", Err: errors.New("busy")}))
	if w == nil || len(w.Left) != 1 || w.Left[0] != (inventory.Left{Kind: "snapshot", Name: "hcimig-1"}) || w.Why == "" || w.Asked {
		t.Errorf("VMware: %+v", w)
	}
	// The VM that holds the disk comes first: the manager cuts what is long.
	w = leftOnSource(fmt.Errorf("closing: %w", &vmware.LeftError{VM: "vm-1", Disks: true, Holder: `Hard disk 1 is in use by VM "proxy1" too`, Err: errors.New("locked")}))
	if w == nil || len(w.Left) != 1 || w.Left[0].Kind != "disks" || !strings.HasPrefix(w.Why, `Hard disk 1 is in use by VM "proxy1" too`) || !strings.HasSuffix(w.Why, "locked") {
		t.Errorf("VMware, disks: %+v", w)
	}
	w = leftOnSource(&inventory.LeftError{Left: []inventory.Left{{Kind: "checkpoint", ID: "c1"}}, Err: errors.New("in use")})
	if w == nil || len(w.Left) != 1 || w.Left[0].ID != "c1" || w.Why != "in use" {
		t.Errorf("Hyper-V: %+v", w)
	}
	if w := leftOnSource(vmware.ErrSnapshotDeleted); w != nil || leftOnSource(nil) != nil {
		t.Errorf("nothing stays: %+v", w)
	}
	// What the source is to be looked at for once more goes with it, once.
	again := []inventory.Left{{Kind: "snapshot", Name: "hcimig-2"}}
	src := &passSource{again: again}
	if w := src.leftWord(nil); w == nil || len(w.Left) != 0 || len(w.Again) != 1 || w.Again[0] != again[0] || src.leftWord(nil) != nil {
		t.Errorf("to be looked for once more: %+v", w)
	}
	src.again = again
	if w := src.leftWord(&inventory.LeftError{Left: []inventory.Left{{Kind: "snapshot", Name: "hcimig-3"}}, Err: errors.New("in use")}); w == nil || len(w.Left) != 1 || len(w.Again) != 1 || w.Why != "in use" {
		t.Errorf("both: %+v", w)
	}
}

// The manager's order is carried out between copies only, and answered with
// what stays.
func TestTheReaderTidiesItsSource(t *testing.T) {
	reports := make(chan manager.Report, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rep manager.Report
		json.NewDecoder(r.Body).Decode(&rep)
		reports <- rep
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, hc: srv.Client(), clock: newNodeClock(false)}
	c.shipOnce.Do(func() {})
	there := []inventory.Left{{Kind: "snapshot", Name: "hcimig-1"}}
	tries, refused := 0, errors.New("another task is in progress")
	src := &passSource{name: "db1", platform: "vmware", tidy: func(sp *trace.Span, left []inventory.Left) ([]inventory.Left, error) {
		if tries++; len(left) != 1 || left[0] != there[0] {
			t.Errorf("told to remove %v", left)
		}
		if refused != nil {
			return left, refused
		}
		return nil, nil
	}}
	st := &agentBusy{running: true}
	cmd := manager.Command{Cmd: manager.CmdTidySource, Job: "j1", Left: there}
	if c.tidySource(st, src, cmd); tries != 0 || len(reports) != 0 {
		t.Fatal("beside a copy")
	}
	st.running = false
	c.tidySource(st, src, cmd)
	if r := <-reports; r.Job != "j1" || r.Done || r.SourceLeft == nil || !r.SourceLeft.Asked || len(r.SourceLeft.Left) != 1 || r.SourceLeft.Why != refused.Error() {
		t.Errorf("refused: %+v", r.SourceLeft)
	}
	refused = nil
	c.tidySource(st, src, cmd)
	if r := <-reports; r.SourceLeft == nil || !r.SourceLeft.Asked || len(r.SourceLeft.Left) != 0 || r.SourceLeft.Why != "" {
		t.Errorf("removed: %+v", r.SourceLeft)
	}
	if st.tidying {
		t.Error("it still counts as busy")
	}
}
