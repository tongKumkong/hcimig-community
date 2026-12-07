package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/scp/scptest"
	"hcimig/internal/transfer"
)

// A job handed to SCP is not "done" while the hand-over runs, also when
// the new VM is left off; start-vm later asks SCP whether it runs and
// records the answer in job.scp.
func TestSCPDoneOnlyAfterHandOver(t *testing.T) {
	m, f := scpSetup(t, t.TempDir())
	m.mu.Lock()
	scpNode(m, "s1", "00:50:56:00:00:01")
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Target: &Target{Pool: scptest.PoolA, Tenant: scptest.Tenant1, Cards: []CardTarget{{Network: "vpc:sub-1"}}}})
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	j.Wave = "wave-h" // counted in its wave (the wave need not exist for the count)
	m.mu.Unlock()
	mac := "fe:fc:fe:aa:00:" + j.ID[:2]
	vmName := "vm-" + j.ID
	f.AddServer(vmName, scptest.PoolA, mac, j.Spec.CPUs, j.Spec.MemoryMB, 10240)
	f.HideFor(vmName, 20) // the search takes a while: the lock is free meanwhile
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		m.mu.Lock()
		defer m.mu.Unlock()
		j.State, j.StartDest = "cutover", false
		j.VM = &dest.VM{ID: "1", Name: vmName, MACs: []string{mac}}
		j.Passes = []Pass{{Final: true, Start: time.Now()}}
		m.passDone(j, &transfer.SendResult{FinalizeOK: true, FinalizeLog: "[finalize] RESULT virtio=yes"}, "")
	}()
	sawRunning := false
	for done := false; !done; {
		select {
		case <-finished:
			done = true
		default:
			time.Sleep(2 * time.Millisecond)
		}
		m.mu.Lock()
		if j.SCP != nil && j.SCP.State == "running" {
			sawRunning = true
			if j.State == "done" {
				m.mu.Unlock()
				t.Fatalf("done while the hand-over runs: %q", j.Detail)
			}
			if j.State != "cutover" || !strings.Contains(j.Detail, "handing it over to SCP") {
				m.mu.Unlock()
				t.Fatalf("during the hand-over: %s %q", j.State, j.Detail)
			}
			// What the lists say meanwhile: the machine row is cutting over
			// (the manager's turn), and its wave counts it under
			// cutting_over, not done. (ctl wait --state done and the event
			// stream read the same job state.)
			r := m.jobRow(j, m.rowContext())
			wc := m.waveCountsAll()["wave-h"]
			if r.Status != "cutting-over" || r.Group != "moving" || r.Turn != "auto" || wc.Done != 0 || wc.CuttingOver != 1 {
				m.mu.Unlock()
				t.Fatalf("lists during the hand-over: row %s/%s/%s, wave %+v", r.Status, r.Group, r.Turn, wc)
			}
		}
		m.mu.Unlock()
	}
	if !sawRunning {
		t.Fatal("the hand-over was never seen running")
	}
	if j.State != "done" || j.SCP.State != "done" || started(vmName) || !strings.Contains(j.Detail, "boots from its own disk") {
		t.Fatalf("after: %s %q %+v", j.State, j.Detail, j.SCP)
	}
	// Started later: SCP is asked whether it runs.
	if err := m.Action(j.ID, "start-vm", ""); err != nil {
		t.Fatal(err)
	}
	if j.SCP.Verified == nil || j.SCP.Verify == "" || !strings.Contains(jobLog(m, j), "SCP") {
		t.Fatalf("start-vm did not verify: %+v", j.SCP)
	}
	// The place sent the card's other settings back: jumbo frames stay on.
	if s := f.Server(vmName); s.Jumbo != "1" || s.CardNetwork != "vpc:sub-1" {
		t.Fatalf("card after the place: %+v", s)
	}
	// Hand over again on a VM that is where it belongs: nothing is sent.
	edits := len(f.Calls("PUT /janus/20210725/servers/"))
	if err := m.Action(j.ID, "handover", ""); err != nil {
		t.Fatal(err)
	}
	if len(f.Calls("PUT /janus/20210725/servers/")) != edits || !strings.Contains(jobLog(m, j), "on its networks: nothing to do") {
		t.Fatalf("hand over again edited the VM: %d -> %d", edits, len(f.Calls("PUT /janus/20210725/servers/")))
	}
	if f.Server(vmName).Jumbo != "1" {
		t.Fatal("jumbo frames turned off")
	}
}
