package main

import (
	"errors"
	"strings"
	"testing"

	"hcimig/internal/compat"
	"hcimig/internal/hyperv"
)

// ctl check --remove-left-over printed nothing about what it removed: the
// host only logged a count. The result is a line of the check's report
// (which ctl check prints and the manager records), each point named.
func TestLeftOverCheckSaysWhatWasRemoved(t *testing.T) {
	pt := func(vm, job, name string, ok bool) hyperv.LeftOverGone {
		return hyperv.LeftOverGone{LeftOver: hyperv.LeftOver{VMName: vm, Job: job, Name: name}, Removed: ok}
	}
	cases := []struct {
		gone   []hyperv.LeftOverGone
		err    error
		status string
		want   []string
	}{
		{nil, nil, compat.OK, []string{"none on this host"}},
		{[]hyperv.LeftOverGone{pt("erp-hv", "job-a", "hcimig-job-a-1", true), pt("db-hv", "job-x", "hcimig-job-x-1", true)}, nil, compat.OK,
			[]string{"2 removed: hcimig-job-a-1 on VM erp-hv (job job-a); hcimig-job-x-1 on VM db-hv (job job-x)"}},
		{[]hyperv.LeftOverGone{pt("erp-hv", "job-a", "hcimig-job-a-1", true), pt("db-hv", "job-x", "hcimig-job-x-1", false)}, nil, compat.Warn,
			[]string{"1 removed, 1 could not be removed", "Removed: hcimig-job-a-1 on VM erp-hv (job job-a)", "Not removed: hcimig-job-x-1 on VM db-hv (job job-x)"}},
		{nil, errors.New("access denied"), compat.Warn, []string{"Hyper-V could not be asked (access denied); none was removed"}},
	}
	for i, k := range cases {
		ck := leftOverCheck(k.gone, k.err)
		if ck.ID != leftOverCheckID || ck.Status != k.status {
			t.Fatalf("%d: %+v", i, ck)
		}
		for _, w := range k.want {
			if !strings.Contains(ck.Detail, w) {
				t.Fatalf("%d: %q does not say %q", i, ck.Detail, w)
			}
		}
	}
}
