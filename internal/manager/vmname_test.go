package manager

import (
	"testing"
	"time"
)

func TestDefaultVMName(t *testing.T) {
	at := time.Date(2026, 12, 2, 15, 4, 59, 0, time.UTC)
	for src, want := range map[string]string{
		"web01":                   "mig_web01_20261202-1504",
		"  SQL Server (prod) #2 ": "mig_SQL-Server-prod-2_20261202-1504",
		"vc-win2022-G2.lab_a":     "mig_vc-win2022-G2.lab_a_20261202-1504",
		"เซิร์ฟเวอร์ บัญชี": "mig_เซิร์ฟเวอร์-บัญชี_20261202-1504",
		"///": "mig_vm_20261202-1504",
		"a-very-long-name-that-goes-on-and-on-and-on-and-on-and-on": "mig_a-very-long-name-that-goes-on-and-on-and_20261202-1504",
	} {
		if got := DefaultVMName(src, at); got != want {
			t.Errorf("%q: got %q, want %q", src, got, want)
		}
	}
}
