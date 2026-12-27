package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
	"hcimig/internal/transfer"
)

// F1, the lab, release 145 (lane vmware): the report of a cutover whose
// source was off already before the final copy, which ran outside hcimig
// after that copy and which a person then went back from, said "Source
// shut down", "Source started again", "At the cutover the source was:
// left running, on the network" (the setting changed since), nothing of
// the run outside hcimig, and "Bring the source back yourself: hcimig
// could not". It now says what happened.
func TestReportOfAWentBackSourceThatWasOffAlready(t *testing.T) {
	c := newAddrCase(t)
	m := c.m
	m.mu.Lock()
	src := &Node{ID: "src-wb", Name: "wb", Kind: "agent", Secret: "s-wb", LastSeen: time.Now(), wake: make(chan struct{}, 1), VMRef: "vm-wb", Knows: []string{KnowsSourceLook},
		Machine: &inventory.Machine{Platform: "vmware", NICs: []inventory.NIC{{Name: "ens192", MAC: strings.ToUpper(srcMAC), Addrs: []string{"192.0.2.10/24"}}}}}
	rcv := &Node{ID: "rcv-wb", Name: "vm-wb", Kind: "receiver", JobID: "wb", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[src.ID], m.Nodes[rcv.ID] = src, rcv
	j := &Job{ID: "wb", Name: "wb", Destination: "a", State: "cutover", StartDest: true, KeepAgent: true, ShutdownSrc: true, SourceAfter: "shutdown", SourceNode: src.ID, Receiver: rcv.ID, PassNo: 1,
		VM: &dest.VM{ID: "1", Name: "wb"}, Spec: &dest.VMSpec{Name: "wb"}, Passes: []Pass{{Final: true, Start: time.Now().Add(-30 * time.Second)}}}
	j.final = true
	m.Jobs["wb"] = j
	m.track(j)
	m.cutoverBegins(j)
	m.mu.Unlock()
	if err := m.report(src.ID, src.Secret, &Report{Job: "wb", Pass: 1, SourceWasOff: true}); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: addrLog("")}, "")
	state := j.State
	// It ran after the final copy, started outside hcimig (as the watch of
	// a held cutover records it), and the setting was changed since.
	since := time.Now().Add(-10 * time.Second).UTC()
	j.SrcStarted = &SrcStarted{Seen: time.Now().UTC(), Since: &since}
	j.SourceAfter = "keep"
	m.mu.Unlock()
	if state != "done" {
		t.Fatalf("the cutover: %q", state)
	}
	if err := m.Action("wb", "go-back", "wb"); err != nil {
		t.Fatal(err)
	}
	m.Flush()
	h := reportPageOf(t, m, "job=wb&tz=0")
	m.mu.Lock()
	r := m.reportData("wb")[0]
	back := *j.Back
	m.mu.Unlock()
	m.reportTrails([]*reportMachine{r})
	if back.ByHand || !back.LeftOff {
		t.Fatalf("went back: %+v", back)
	}
	for _, s := range []string{"Source was off already: hcimig did not shut it down", "Source left off: it was off before the cutover",
		"At the cutover the source was: off already", "hcimig had not started it", "The source was off before the cutover and was left off"} {
		if !strings.Contains(h, s) {
			t.Errorf("the page lacks %q", s)
		}
	}
	for _, s := range []string{"Source shut down", "Source started again", "left running, on the network", "Bring the source back yourself"} {
		if strings.Contains(h, s) {
			t.Errorf("the page says %q", s)
		}
	}
	if row := sourceRow(r); row.K != rsBad || !strings.Contains(row.Ev, "hcimig had not started it") {
		t.Errorf("the source row: %+v", row)
	}
}
