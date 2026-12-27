package inventory

import (
	"reflect"
	"testing"
)

func TestISCSIFavourites(t *testing.T) {
	const adapters = winCtl + `\Class\{4D36E97B-E325-11CE-BFC1-08002BE10318}`
	r := winReg{}
	r.set(adapters+`\0000`, "DriverDesc", sz("A disk controller"))
	r.set(adapters+`\0002`, "DriverDesc", sz("Microsoft iSCSI Initiator"))
	for _, k := range []string{"iqn.2020-01.test:files#0x8D3FA02B0195DD01", "iqn.2020-01.test:files#0x9E4FA02B0195DD01", "iqn.2020-01.test:Backup#0xC1EBAF2B0195DD01"} {
		r.set(adapters+`\0002\PersistentTargets\`+k+`\LoginTarget`, "LoginTargetIN", []byte{1})
	}
	want := []string{"iqn.2020-01.test:backup", "iqn.2020-01.test:files"}
	if got, starts := ISCSIFavourites(r); !reflect.DeepEqual(got, want) || starts {
		t.Errorf("no service: %v %v", got, starts)
	}
	r.set(winSvc+`\MSiSCSI`, "Start", []byte{3, 0, 0, 0})
	if _, starts := ISCSIFavourites(r); starts {
		t.Error("a service that somebody starts by hand")
	}
	r.set(winSvc+`\MSiSCSI`, "Start", []byte{2, 0, 0, 0})
	if got, starts := ISCSIFavourites(r); !reflect.DeepEqual(got, want) || !starts {
		t.Errorf("%v %v", got, starts)
	}
	if got, starts := ISCSIFavourites(winReg{}); got != nil || starts {
		t.Errorf("nothing there: %v %v", got, starts)
	}
}
