package manager

import "testing"

// The Windows lines are as finalize.sh wrote them on the lab.
func TestDisplaysFound(t *testing.T) {
	for log, want := range map[string]string{
		"[finalize] RESULT os=windows|Windows Server 2025 Standard|26100|ServerStandard\n":                        "std",
		"[finalize] RESULT os=windows|Windows 10 Pro|19045|Professional\n":                                        "std",
		"[finalize] RESULT os=windows|Windows Server 2012 R2 Datacenter Evaluation|9600|ServerDatacenterEval\n":   "std",
		"[finalize] RESULT os=windows|Windows 8 Pro|9200|Professional\n":                                          "std",
		"[finalize] RESULT os=windows|Windows Server 2008 R2 Standard|7601|ServerStandard\n":                      "",
		"[finalize] RESULT os=windows|Windows Vista (TM) Business|6002|Business\n":                                "",
		"[finalize] RESULT os=windows|Microsoft Windows XP|2600|\n":                                               "",
		"[finalize] RESULT os=windows|||\n":                                                                       "",
		"[finalize] RESULT os=linux|ubuntu|24.04|Ubuntu 24.04\n[finalize] RESULT display=vmware,std,cirrus (x)\n": "vmware,std,cirrus",
		"[finalize] RESULT display= (display adapters)\n":                                                         "",
		"": "",
	} {
		if got := displaysFound(log); got != want {
			t.Errorf("%q: %q, want %q", log, got, want)
		}
	}
}
