package compat

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRunnerVerdictAndOrder(t *testing.T) {
	rn := NewRunner("vsphere", "esx", false, nil)
	rn.Timeout = 50 * time.Millisecond
	rn.Run(Spec{ID: "a", Title: "A"}, func(c *Check) error { c.Detail = "fine"; return nil })
	rn.Run(Spec{ID: "b", Title: "B", Needs: []string{NeedLive}, Blocks: "running VMs", Fix: "add a role"}, func(c *Check) error { return errors.New("denied") })
	rn.Run(Spec{ID: "c", Title: "C"}, func(c *Check) error { c.Status = Warn; c.Detail = "old"; return nil })
	rn.Run(Spec{ID: "d", Title: "D"}, func(c *Check) error { time.Sleep(time.Second); return nil })
	rn.Run(Spec{ID: "e", Title: "E"}, func(c *Check) error { panic("boom") })
	rn.Skip(Spec{ID: "f", Title: "F"}, "not now")
	r := rn.Done()
	var ids []string
	for _, c := range r.Checks {
		ids = append(ids, c.ID+"="+c.Status)
	}
	if got := strings.Join(ids, " "); got != "b=fail d=fail e=fail c=warn a=ok f=skip" {
		t.Fatalf("order %s", got)
	}
	if r.Verdict != Limited {
		t.Fatalf("verdict %s", r.Verdict)
	}
	if d := r.Get("d"); !strings.Contains(d.Detail, "no answer within") {
		t.Errorf("timeout: %+v", d)
	}
	if e := r.Get("e"); !strings.Contains(e.Detail, "boom") {
		t.Errorf("panic: %+v", e)
	}
	if ok, ran := r.Counts(); ok != 1 || ran != 5 {
		t.Errorf("counts %d/%d", ok, ran)
	}
	if b := r.Blocking(NeedRead); b != nil {
		t.Errorf("read is not blocked: %+v", b)
	}
	b := r.Blocking(NeedLive)
	if b == nil || b.ID != "b" {
		t.Fatalf("live: %+v", b)
	}
	s := r.Sentence(b)
	for _, w := range []string{"esx", "B", "denied", "running VMs", "add a role", "Check again"} {
		if !strings.Contains(s, w) {
			t.Errorf("sentence lacks %q: %s", w, s)
		}
	}
	r.Set(Check{ID: "x", Title: "X", Status: Fail, Core: true})
	if r.Verdict != Blocked || r.Checks[0].ID != "x" && r.Checks[0].Status != Fail {
		t.Fatalf("core failure: %s", r.Verdict)
	}
}

func TestVersionCheck(t *testing.T) {
	for _, c := range []struct {
		plat, product, version string
		tested                 bool
	}{
		{"vmware", "VMware ESXi", "6.5.0", true}, {"vmware", "VMware ESXi", "6.50.1", false}, {"vmware", "VMware vCenter Server", "6.5.0", false},
		{"vmware", "VMware ESXi", "7.0.3", false}, {"hci", "Sangfor HCI", "6.12.0", true}, {"hci", "Sangfor HCI", "6.12", true}, {"hci", "Sangfor HCI", "6.11.3", true}, {"hci", "Sangfor HCI", "6.10.1", false}, {"nutanix", "Nutanix AOS", "7.3.0.6", true}, {"nutanix", "Nutanix AOS", "6.10", false},
		{"nutanix", "Nutanix AOS", "6.5.2", false},
	} {
		r := &Report{Product: c.product, Version: c.version}
		ck := r.VersionCheck(c.plat)
		if r.Tested != c.tested || (ck.Status == OK) != c.tested {
			t.Errorf("%+v: tested=%v %+v", c, r.Tested, ck)
		}
		if !c.tested && !strings.Contains(ck.Detail, "not tested with this version") {
			t.Errorf("%+v: %s", c, ck.Detail)
		}
	}
}
