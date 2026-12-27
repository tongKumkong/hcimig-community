package source

import (
	"reflect"
	"testing"

	"hcimig/internal/inventory"
)

// Which service a program belongs to when a child of the service holds the
// port, on a Windows with everything that looks like such a child and is none.
func TestServiceOfAProgramBehindAPort(t *testing.T) {
	procs := map[uint32]proc{
		0: {"[System Process]", 0}, 4: {"System", 0}, 600: {"wininit", 500}, 700: {"services", 600}, 710: {"explorer", 650},
		// PostgreSQL: pg_ctl is the service, postgres holds the port and
		// starts more of its kind.
		1000: {"pg_ctl", 700}, 1004: {"postgres", 1000}, 1008: {"postgres", 1004},
		// NSSM, a shell and a launcher before the program.
		1100: {"nssm", 700}, 1104: {"cmd", 1100}, 1108: {"launcher", 1104}, 1112: {"java", 1108},
		1200: {"sqlservr", 700}, // a service that listens itself
		// Scheduled tasks and remote management: Windows' own services start
		// them, one service in its svchost or several.
		1300: {"svchost", 700}, 1304: {"backupd", 1300}, 1310: {"svchost", 700}, 1314: {"taskeng", 1310}, 1318: {"agent", 1314},
		// Started by a person over SSH, and on the desktop.
		1400: {"sshd", 700}, 1404: {"sshd-session", 1400}, 1408: {"cmd", 1404}, 1412: {"tool", 1408}, 1500: {"cmd", 710}, 1504: {"shop", 1500},
		// The same with a wrapper as the service: sshd holds the port for it,
		// what a person starts through it is not the service's.
		1420: {"cygrunsrv", 700}, 1424: {"sshd", 1420}, 1428: {"sshd", 1424}, 1432: {"tool", 1428},
		1600: {"orphan", 1604},                     // its parent has ended
		1700: {"left", 1704}, 1704: {"other", 700}, // its parent has ended too, and its id is another service's now
		1800: {"hidden", 1804}, 1804: {"wrapper", 700}, // Windows does not say when one of them was started
		1900: {"host", 700}, 1904: {"worker", 1900}, // a process with two services
		2000: {"ring", 2004}, 2004: {"ring", 2000}, // ids used again can make a ring
		2100: {"winvnc", 700}, 2104: {"winvnc", 2100}, // a service that puts its program into a person's session
		2200: {"same", 2204}, 2204: {"tick", 700}, // both within one tick of the clock
		2300: {"SMSvcHost", 1300}, 2304: {"PSEXESVC", 700}, 2308: {"tool", 2304},
	}
	services := map[uint32]string{1000: "postgresql-x64-16", 1100: "ShopService", 1200: "MSSQLSERVER", 1300: "Schedule", 1310: "", 1400: "sshd", 1420: "cygsshd", 1704: "Other",
		1804: "Wrapped", 1900: "", 2100: "uvnc_service", 2204: "Tick", 2300: "NetTcpPortSharing", 2304: "PSEXESVC"}
	asked := map[uint32]int{}
	of := serviceFinder(procs, services, func(pid uint32) (int64, bool) {
		asked[pid]++
		switch pid {
		case 0, 1804:
			return 0, false
		case 1704:
			return 9999, true
		case 2204:
			return 2200, true
		}
		return int64(pid), true // in the order of their ids
	})
	for pid, want := range map[uint32]string{1004: "postgresql-x64-16", 1008: "postgresql-x64-16", 1000: "postgresql-x64-16", 1112: "ShopService", 1200: "MSSQLSERVER",
		1304: "", 1318: "", 1412: "", 1424: "cygsshd", 1432: "", 1504: "", 1600: "", 1700: "", 1800: "", 1904: "", 2000: "", 2104: "uvnc_service", 2200: "Tick", 2300: "NetTcpPortSharing", 2308: "", 1400: "sshd", 4: "", 0: "", 77: ""} {
		if got := of(pid); got != want {
			t.Errorf("%s (%d): service %q, want %q", procs[pid].name, pid, got, want)
		}
	}
	// A program with many ports is looked up once.
	before := asked[1112]
	of(1112)
	if asked[1112] != before || before != 1 {
		t.Errorf("asked %d times when it was started", asked[1112])
	}
	if s := serviceFinder(procs, nil, func(uint32) (int64, bool) { return 1, true })(1004); s != "" {
		t.Errorf("no list of services: %q", s)
	}
}

// The run on the lab: two services set to manual, one of which starts the
// program that holds the ports. It has one line, with every program it serves
// ports with.
func TestAServicesChildrenStandInItsLine(t *testing.T) {
	listens := []inventory.Listen{{Port: 8096, By: "helper", Unit: "labman2"}, {Port: 8097, By: "labload", Unit: "labman2"}, {Port: 8098, By: "labman", Unit: "labman"}, {Port: 8099, By: "labload"}}
	want := []inventory.ByHand{{What: "service labman2 (helper, port 8096; labload, port 8097)", Fix: "set its start type to automatic"},
		{What: "service labman (labman, port 8098)", Fix: "set its start type to automatic"}}
	if got := servicesByHand(listens, func(string) (uint32, bool) { return 3, false }, func(string) bool { return false }, func(string) bool { return true }, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("%+v", got)
	}
}
