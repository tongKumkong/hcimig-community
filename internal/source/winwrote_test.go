package source

import (
	"reflect"
	"sort"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// aWindows is a made-up Windows: its programs with what each has written.
func aWindows() winPrograms {
	const mb = 1 << 20
	type row struct {
		proc
		mb      uint64
		file    string
		session uint32
	}
	const sys, ms = `C:\Windows\System32\`, "Microsoft Corporation"
	rows := map[uint32]row{
		4: {proc{"System", 0}, 900000, "", 0}, 700: {proc{"services", 600}, 9, sys + `services.exe`, 0},
		1000: {proc{"sqlservr", 700}, 9000, `C:\Program Files\Microsoft SQL Server\MSSQL15.MSSQLSERVER\MSSQL\Binn\sqlservr.exe`, 0},
		1010: {proc{"sqlwriter", 700}, 3, `C:\Program Files\Microsoft SQL Server\90\Shared\sqlwriter.exe`, 0},
		1020: {proc{"sqlservr", 700}, 200, `C:\Windows\WID\Binn\sqlservr.exe`, 0},
		// A wrapper that somebody put into Windows' folder, and one that runs a
		// script with Windows' own program.
		1100: {proc{"nssm", 700}, 0, `c:\windows\system32\nssm.exe`, 0}, 1104: {proc{"histd", 1100}, 5000, `D:\Plant\histd.exe`, 0},
		1110: {proc{"nssm", 700}, 0, `C:\Shop\nssm.exe`, 0}, 1114: {proc{"powershell", 1110}, 50, sys + `WindowsPowerShell\v1.0\powershell.exe`, 0},
		1120: {proc{"plantcol", 700}, 700, `D:\Plant\plantcol.exe`, 0}, // two services in one program
		1130: {proc{"oldpos", 700}, 80, `C:\Windows\oldpos.exe`, 0}, 1140: {proc{"nameless", 700}, 8000, sys + `nameless.exe`, 0},
		// Windows' own, its protection, and what is on every machine.
		1200: {proc{"svchost", 700}, 80000, sys + `svchost.exe`, 0}, 1210: {proc{"svchost", 700}, 70000, sys + `svchost.exe`, 0},
		1220: {proc{"MsMpEng", 700}, 60000, `C:\ProgramData\Microsoft\Windows Defender\Platform\4.18\MsMpEng.exe`, 0},
		1230: {proc{"guard", 700}, 60000, `C:\Program Files\Guard\guard.exe`, 0}, 1240: {proc{"vmtoolsd", 700}, 50, `C:\Program Files\VMware\VMware Tools\vmtoolsd.exe`, 0},
		1250: {proc{"hcimig", 700}, 5000, `C:\Program Files\hcimig\hcimig.exe`, 0},
		1300: {proc{"w3wp", 1210}, 400, sys + `inetsrv\w3wp.exe`, 0},
		// Scheduled tasks, one of them just begun.
		1400: {proc{"exportd", 1200}, 300, `D:\Export\exportd.exe`, 0}, 1410: {proc{"scan", 1200}, 300, `C:\Program Files\Scan\scan.exe`, 0},
		// In sessions: a person's browser, and a program that serves others.
		1500: {proc{"browser", 1490}, 3000, `C:\Program Files\Browser\browser.exe`, 2}, 1510: {proc{"scada", 1491}, 100, `C:\Scada\scada.exe`, 1},
		1600: {proc{"small", 700}, 0, `C:\Small\small.exe`, 0},
	}
	w := winPrograms{procs: map[uint32]proc{}, windows: `C:\WINDOWS`,
		services: map[uint32][]string{1000: {"MSSQLSERVER"}, 1010: {"SQLWriter"}, 1020: {"MSSQL$MICROSOFT##WID"}, 1100: {"PlantHistorySvc"}, 1110: {"ShopService"}, 1120: {"PlantCollect", "PlantStore"},
			1130: {"OldPos"}, 1140: {"Nameless"}, 1200: {"Schedule"}, 1210: {"W3SVC", "WAS"}, 1220: {"WinDefend"}, 1230: {"GuardSvc"}, 1240: {"VMTools"}, 1250: {"hcimig-agent"}, 1600: {"Small"}},
		offered: []string{"mssql$microsoft##wid"}, serving: map[string]bool{"scada": true},
		started: func(pid uint32) (int64, bool) {
			if pid == 1410 {
				return hours(10) - int64(2*time.Minute/100), true
			}
			return int64(pid), true
		},
		wrote:   func(pid uint32) uint64 { return rows[pid].mb * mb },
		file:    func(pid uint32) string { return rows[pid].file },
		session: func(pid uint32) uint32 { return rows[pid].session },
		canStop: func(s string) bool { return s != "WinDefend" && s != "GuardSvc" },
		maker: func(file string) string {
			switch file {
			case `c:\windows\system32\nssm.exe`, `C:\Windows\oldpos.exe`:
				return "somebody else"
			case sys + `nameless.exe`: // a 32-bit agent does not see every file there
				return ""
			}
			return ms
		}}
	for pid, r := range rows {
		w.procs[pid] = r.proc
	}
	return w
}

// hours of a Windows clock that began at 0, in units of 100 ns.
func hours(n int64) int64 { return n * int64(time.Hour/100) }

// On Windows, too, whatever writes is offered to be stopped, whatever product it is;
// until 2026-12-26 only what hcimig knows by name was.
func TestWindowsNamesWhatWrites(t *testing.T) {
	var got []string
	for _, p := range aWindows().look(hours(10)) {
		got = append(got, p.name+" "+p.service)
		if p.age < 35990 || p.age > 36000 {
			t.Errorf("%s runs since %v s", p.name, p.age)
		}
	}
	sort.Strings(got)
	want := []string{"exportd ", "histd PlantHistorySvc", "oldpos OldPos", "plantcol PlantCollect", "plantcol PlantStore", "powershell ShopService", "scada ",
		"sqlservr MSSQL$MICROSOFT##WID", "sqlservr MSSQLSERVER", "w3wp W3SVC"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
}

// The six that write most, the services first, and with them those of a database that
// hcimig knows, each once.
func TestWindowsOffersWhatWritesMost(t *testing.T) {
	win := aWindows()
	var w writersLook
	t0 := time.Now()
	got := w.take(t0, func() []wrote { return win.look(hours(10)) })
	want := []inventory.Writer{{Program: "sqlservr", Service: "MSSQLSERVER", PerSec: 100 << 10}, {Program: "histd", Service: "PlantHistorySvc", PerSec: 100 << 10},
		{Program: "plantcol", Service: "PlantCollect", PerSec: 10 << 10}, {Program: "plantcol", Service: "PlantStore", PerSec: 10 << 10}, {Program: "w3wp", Service: "W3SVC", PerSec: 10 << 10},
		{Program: "sqlservr", Service: "MSSQL$MICROSOFT##WID", PerSec: 1 << 10}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	c := stopCandidates(got, []inventory.Role{{Kind: inventory.RoleSQL, Stop: []string{"SQLSERVERAGENT", "MSSQLSERVER"}}})
	if want := []string{"MSSQLSERVER", "PlantHistorySvc", "PlantCollect", "PlantStore", "W3SVC", "MSSQL$MICROSOFT##WID", "SQLSERVERAGENT"}; !reflect.DeepEqual(c, want) {
		t.Fatalf("offered: %v, want %v", c, want)
	}
}

// A program that had written too little to be counted at the look before is not
// said to have written all of it since then.
func TestARateIsOfTheTimeInWhichItWasWritten(t *testing.T) {
	var w writersLook
	t0 := time.Now()
	p := wrote{pid: 7, start: 1, age: 100000, bytes: 2 << 20, name: "slow", service: "Slow"}
	w.take(t0, func() []wrote { return nil })
	if got := w.take(t0.Add(time.Minute), func() []wrote { return []wrote{p} }); len(got) != 1 || got[0].PerSec != 0 {
		t.Fatalf("%+v", got)
	}
}
