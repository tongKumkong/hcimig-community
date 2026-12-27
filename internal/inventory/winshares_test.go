package inventory

import "testing"

func TestWindowsShares(t *testing.T) {
	const service = winSvc + `\LanmanServer`
	r := winReg{}
	r.set(service, "Start", []byte{2, 0, 0, 0})
	for name, lines := range map[string][]string{
		"data":     {"CATimeout=0", `Path=D:\Data`, "Type=0"},
		"archive$": {`Path=E:\Archive`, "Type=2147483648"}, // hidden
		"print$":   {`Path=C:\Windows\system32\spool\drivers`, "Type=0"},
		"HP":       {"Path=HP,LocalsplOnly", "Type=1"},
		"Users":    {`Path=C:\Users`, "Type=0"},
		"broken":   {"Type=0"},
	} {
		r.set(service+`\Shares`, name, sz(lines...))
	}
	if n := WindowsShares(r); n != 2 {
		t.Errorf("%d folders, not 2", n)
	}
	// With what it says a VM that is read through its platform is a file server, too.
	if f := (GuestFacts{ProductType: "ServerNT", Services: []string{"LanmanServer"}, Shares: WindowsShares(r)}); !HasRole(f.Roles(), RoleFiles) {
		t.Errorf("no file server: %+v", f.Roles())
	}
	r.set(service, "Start", []byte{4, 0, 0, 0})
	if n := WindowsShares(r); n != 0 {
		t.Errorf("%d folders of a service that is switched off", n)
	}
	if n := WindowsShares(winReg{}); n != 0 {
		t.Errorf("%d folders of nothing", n)
	}
}
