package hyperv

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/trace"
)

// The lab, 2026-12-11: ten reference points named by hcimig, from jobs
// that had ended days before on earlier builds, stayed on two VMs, and the
// host check did not show them (it read only hcimig's record). Hyper-V is
// asked too: a point with hcimig's name that no record holds is listed as
// left over and removed with its job, at a detach, at the removal of
// hcimig and on an operator's request. A point of another product, or one
// whose name only looks like hcimig's, survives every one of them.
func TestRCTLeftOverPointsListedAndRemoved(t *testing.T) {
	r := newRCTFake(t, "Running")
	dir := t.TempDir()
	c := rctClient(r, dir)
	var said bytes.Buffer
	c.cfg.Trace = trace.New(trace.Options{Node: "HV01", Role: "source", Stderr: &said})
	foreign := map[string]string{
		"Microsoft:veeam-1":  "Veeam Backup 2026-12-06",
		"Microsoft:person-1": "hcimig-kept-by-hand",
		"Microsoft:other-1":  "xhcimig-job-a-20261206T092537Z",
	}
	for id, n := range foreign {
		r.foreign(id, n)
	}
	r.foreign("Microsoft:old-a1", "hcimig-job-a-20261206T092537Z")
	r.foreign("Microsoft:old-x1", "hcimig-job-x-20261206T112227Z")
	rctPass(t, c, nil) // job-a: Microsoft:rp-1 on record
	survivors := func(when string) {
		t.Helper()
		for id := range foreign {
			if _, ok := r.rps[id]; !ok {
				t.Fatalf("%s: a reference point without hcimig's mark was removed: %s", when, id)
			}
		}
	}
	// The host check lists those left over apart from the kept ones.
	var ck compat.Check
	for _, x := range c.SelfCheck(context.Background(), "hv01").Checks {
		if x.ID == "reference-points" {
			ck = x
		}
	}
	if ck.Status != compat.Warn || !strings.Contains(ck.Detail, "1 kept so that the next copy reads only what was written") ||
		!strings.Contains(ck.Detail, "left over from an earlier copy or job: 2 reference points on VM erp-hv (jobs job-a, job-x), not in hcimig's record") ||
		!strings.Contains(ck.Fix, "hcimig ctl check <this host's connection> --remove-left-over") || strings.Contains(ck.Detail, "Veeam") {
		t.Fatalf("host check: %+v", ck)
	}
	// The job is cut over: its points go, those on record and those left
	// over; another job's stay.
	if left := c.DropJob(context.Background(), vmID, "job-a"); left != 0 {
		t.Fatalf("left %d", left)
	}
	_, a1 := r.rps["Microsoft:old-a1"]
	_, rp1 := r.rps["Microsoft:rp-1"]
	if a1 || rp1 {
		t.Fatalf("after the cutover: %v", r.rps)
	}
	if _, ok := r.rps["Microsoft:old-x1"]; !ok {
		t.Fatal("another job's left-over point went with this job")
	}
	if !strings.Contains(said.String(), "reference point Microsoft:old-a1 (hcimig-job-a-20261206T092537Z) on VM erp-hv is left over from an earlier copy or job and is not in hcimig's record: it carries hcimig's name and is removed") {
		t.Fatalf("record:\n%s", said.String())
	}
	survivors("cutover")
	// A point being made (converted, not on record yet) is not left over.
	done := c.markMaking(vmID, "job-x", "hcimig-job-x-20261206T112227Z")
	if n, _, err := c.DropLeftOvers(context.Background(), nil, "", ""); n != 0 || err != nil {
		t.Fatalf("a point being made was removed: %d %v", n, err)
	}
	done()
	// The operator's clean-up names what it removed.
	if gone, err := c.DropLeftOversNamed(context.Background(), nil, "", ""); len(gone) != 1 || !gone[0].Removed || gone[0].Name != "hcimig-job-x-20261206T112227Z" || gone[0].VMName != "erp-hv" || err != nil {
		t.Fatalf("clean-up: %+v %v", gone, err)
	}
	survivors("clean-up")
	// A detach: the VM's jobs on record take their left-over points along.
	rctPass(t, c, nil)
	r.foreign("Microsoft:old-a2", "hcimig-job-a-20261207T010101Z")
	r.foreign("Microsoft:old-z1", "hcimig-job-z-20261207T010101Z")
	c.RequestDrop(vmID)
	if left := c.DropPending(context.Background(), 0); left != 0 {
		t.Fatalf("left %d", left)
	}
	if _, ok := r.rps["Microsoft:old-a2"]; ok {
		t.Fatal("the detached job's left-over point stayed")
	}
	if _, ok := r.rps["Microsoft:old-z1"]; !ok {
		t.Fatal("a job that had nothing on record lost its point at a detach")
	}
	survivors("detach")
	// hcimig is removed from the host: every point with its mark goes.
	if left := c.DropAll(context.Background()); left != 0 {
		t.Fatalf("left %d", left)
	}
	if _, ok := r.rps["Microsoft:old-z1"]; ok {
		t.Fatal("a left-over point stayed after the removal of hcimig")
	}
	survivors("removal")
	if len(r.rps) != len(foreign) {
		t.Fatalf("on the VM: %v", r.rps)
	}
	if es, _ := os.ReadDir(dir); len(es) != 0 {
		t.Fatalf("files left %v", es)
	}
}

// The mark: only hcimig's checkpoint names, with the job they name.
func TestRefPointMark(t *testing.T) {
	for name, want := range map[string]string{
		"hcimig-c8e947360f-20261206T133416Z": "c8e947360f",
		"hcimig-job-a-20261206T133416Z":      "job-a",
		"hcimig-x":                           "",
		"hcimig-c8e947360f-20261206T1334Z":   "",
		"Veeam hcimig-a-20261206T133416Z":    "",
		"HCIMIG-a-20261206T133416Z":          "",
		"":                                   "",
	} {
		if job, ok := refPointMark(name); job != want || ok != (want != "") {
			t.Errorf("%q: %q %v", name, job, ok)
		}
	}
	if markOf("job a/b") != "job_a_b" || markOf("") != "default" {
		t.Fatal(markOf("job a/b"))
	}
	// The scripts that list reference points change nothing.
	for _, s := range []string{scriptRCTList(vmID), scriptRCTList("")} {
		for _, bad := range []string{"DestroyReferencePoint", "Remove-", "ConvertToReferencePoint", "Set-VM", "ModifySystemSettings", "CreateSnapshot"} {
			if strings.Contains(s, bad) {
				t.Fatalf("the list changes something (%s):\n%s", bad, s)
			}
		}
		if !strings.Contains(s, "Msvm_VirtualSystemReferencePoint") || !strings.Contains(s, "name=[string]$_.ElementName") || !strings.Contains(s, "asked=$true") {
			t.Fatalf("list script:\n%s", s)
		}
	}
	if !strings.Contains(scriptRCTList(vmID), `-Filter "VirtualSystemIdentifier='`+vmID+`'"`) || strings.Contains(scriptRCTList(""), "-Filter") {
		t.Fatal("the VM filter")
	}
}
