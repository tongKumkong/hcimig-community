package source

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A Linux that has run for a day: which services its new VM starts, and for which it
// looks.
func TestServicesOfALinuxForItsNewVM(t *testing.T) {
	p := procTree{t, t.TempDir()}
	p.file("usr/share/dbus-1/system-services/fi.w1.wpa_supplicant1.service", "[D-BUS Service]\nName=fi.w1.wpa_supplicant1\nSystemdService=dbus-fi.w1.wpa_supplicant1.service\n")
	const up = 24 * time.Hour
	type unit struct {
		name, state, sub, more string
		run                    time.Duration
	}
	units := []unit{
		{"hotel-link.service", "disabled", "running", "", 10 * time.Hour},
		{"till.service", "disabled", "running", "", 11 * time.Hour},
		{"wg-quick@shop.service", "disabled", "exited", "", 5 * time.Hour}, // it has done its work, which holds
		{"old.service", "generated", "running", "SourcePath=/etc/init.d/old", 4 * time.Hour},
		{"new.service", "disabled", "running", "", 20 * time.Minute},
		{"part.service", "disabled", "running", "WantedBy=till-all.target", 10 * time.Hour},
		{"wpa_supplicant.service", "disabled", "running", "Names=wpa_supplicant.service dbus-fi.w1.wpa_supplicant1.service", 20 * time.Hour},
		{"run-r7.service", "transient", "running", "", 10 * time.Hour},
		{"gone.service", "", "running", "", 10 * time.Hour},
		{"payroll.service", "enabled", "running", "WantedBy=multi-user.target", 23 * time.Hour},
		{"ledger.service", "enabled", "running", "WantedBy=multi-user.target", 2 * time.Hour},
		{"payroll-setup.service", "enabled", "exited", "WantedBy=multi-user.target", 23 * time.Hour},
		{"helper.service", "static", "running", "RequiredBy=payroll.service", 23 * time.Hour},
		{"sshd.service", "enabled", "running", "WantedBy=multi-user.target", 23 * time.Hour},
		{"smartd.service", "enabled", "running", "WantedBy=multi-user.target", 23 * time.Hour},
		{"ipmievd.service", "disabled", "running", "", 23 * time.Hour},
		{"user@1000.service", "static", "running", "", 9 * time.Hour},
		{"systemd-networkd.service", "disabled", "running", "", 23 * time.Hour},
	}
	show := func(args ...string) string {
		var out []string
		if args[0] == "list-units" {
			for i, u := range units {
				out = append(out, []string{"", "* "}[i%2]+u.name+" loaded active "+u.sub+" Whatever other.service it is")
			}
			return strings.Join(out, "\n") + "\n"
		}
		for _, u := range append(units, unit{"tomcat.service", "disabled", "dead", "", 0}, unit{"db.service", "enabled", "dead", "WantedBy=multi-user.target", 0}) {
			if strings.Contains(" "+strings.Join(args, " ")+" ", " "+u.name+" ") {
				out = append(out, fmt.Sprintf("Id=%s\nUnitFileState=%s\nSubState=%s\nActiveEnterTimestampMonotonic=%d\n%s\n", u.name, u.state, u.sub, (up-u.run).Microseconds(), u.more))
			}
		}
		return strings.Join(out, "\n")
	}
	auto, hand := parted(unitsRun(p.root, show, up, nil), false)
	if want := []string{"payroll.service", "ledger.service"}; !reflect.DeepEqual(auto, want) {
		t.Errorf("they start with the system: %q, want %q", auto, want)
	}
	if want := []string{"till.service", "hotel-link.service", "wg-quick@shop.service", "old.service"}; !reflect.DeepEqual(hand, want) {
		t.Errorf("started by hand, in the order of their start: %q, want %q", hand, want)
	}
	if _, hand := parted(unitsRun(p.root, show, up, nil), true); hand != nil {
		t.Errorf("a node of a cluster, which starts its own: %q", hand)
	}

	// Those that hcimig had stopped for an earlier try of this final copy ran as well.
	auto, hand = parted(unitsRun(p.root, show, up, []string{"tomcat.service", "db.service", "docker.socket"}), false)
	if auto[0] != "db.service" || hand[0] != "tomcat.service" || len(auto) != 3 || len(hand) != 5 {
		t.Errorf("with those stopped: %q, %q", auto, hand)
	}

	if l := unitsRun(p.root, func(...string) string { return "" }, up, nil); l != nil {
		t.Errorf("a systemd that says nothing: %+v", l)
	}
}

// The same of a Windows. One without programs of its own has none.
func TestServicesOfAWindowsForItsNewVM(t *testing.T) {
	const up, minute = 24 * time.Hour, int64(time.Minute / 100)
	now := 100000 * minute
	kinds := map[string]uint32{"Spooler": 2, "msiserver": 3, "SQLSERVERAGENT": 3, "HotelLink": 3, "Payroll": 2, "OnEvent": 3, "OnEventToo": 2, "NeededOne": 3, "OffButRuns": 4, "Fresh": 3, "Omsa": 2, "VendorVss": 3, "edgeupdatem": 3, "TillSync": 3, "od;d": 2}
	file := map[uint32]string{1: `C:\Windows\System32\spoolsv.exe`, 2: `C:\Windows\System32\msiexec.exe`, 3: `D:\SQL\Binn\SQLAGENT.EXE`, 4: `C:\Hotel\link.exe`, 5: `C:\Payroll\srv.exe`, 10: `C:\Dell\omsa.exe`, 14: ``}
	run := map[uint32]time.Duration{8: 20 * time.Minute, 4: 2 * time.Hour, 3: 20 * time.Hour}
	w := winRan{
		services: map[uint32][]string{1: {"Spooler"}, 2: {"msiserver"}, 3: {"SQLSERVERAGENT"}, 4: {"HotelLink"}, 5: {"Payroll", "od;d"}, 6: {"OnEvent", "OnEventToo"}, 7: {"NeededOne", "OffButRuns"}, 8: {"Fresh"}, 10: {"Omsa"}, 11: {"VendorVss"}, 12: {"edgeupdatem"}, 14: {"Protected"}, 15: {"NoSuchProcess"}},
		look:     func(n string) (uint32, bool) { return kinds[n], strings.HasPrefix(n, "OnEvent") },
		needed:   func(n string) bool { return n == "NeededOne" },
		started: func(pid uint32) (int64, bool) {
			d, ok := run[pid]
			if !ok {
				d = 23 * time.Hour
			}
			return now - int64(d/100), pid != 15
		},
	}
	maker := func(f string) string {
		return map[string]string{file[1]: "Microsoft Corporation", file[2]: "Microsoft Corporation", file[3]: "Microsoft Corporation", file[10]: "Dell Inc."}[f]
	}
	w.own = func(pid uint32) bool {
		f, ok := file[pid]
		if !ok {
			f = `C:\Some\program.exe`
		}
		return !ofWindows(f, `C:\WINDOWS`, maker) && !makesDevices(maker(f))
	}
	auto, hand := parted(w.list(now, up, []string{"TillSync"}), false)
	if want := []string{"Payroll"}; !reflect.DeepEqual(auto, want) {
		t.Errorf("they start with Windows: %q, want %q", auto, want)
	}
	if want := []string{"TillSync", "SQLSERVERAGENT", "HotelLink"}; !reflect.DeepEqual(hand, want) {
		t.Errorf("started by hand: %q, want %q", hand, want)
	}
	w.services = map[uint32][]string{1: {"Spooler"}, 2: {"msiserver"}}
	if l := w.list(now, up, nil); l != nil {
		t.Errorf("a Windows without programs of its own: %+v", l)
	}
}

// How long one has to run to count: an hour, or for the most part of the time since the
// machine was started.
func TestWhatRunsForLong(t *testing.T) {
	for _, c := range []struct {
		age, up time.Duration
		want    bool
	}{{time.Hour, 24 * time.Hour, true}, {59 * time.Minute, 24 * time.Hour, false}, {20 * time.Minute, 30 * time.Minute, true}, {10 * time.Minute, 30 * time.Minute, false}, {time.Minute, 0, false}, {2 * time.Hour, 0, true}} {
		if got := ranLong(c.age, c.up); got != c.want {
			t.Errorf("%s of %s: %v", c.age, c.up, got)
		}
	}
}
