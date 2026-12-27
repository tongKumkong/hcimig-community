package source

import (
	"path/filepath"
	"reflect"
	"testing"

	"hcimig/internal/inventory"
)

// Of a disk: every service that keeps licences, no other unit, printers on a cable, no password, and
// what starts by itself at a time.
func TestDiskFacts(t *testing.T) {
	root := t.TempDir()
	layOut(t, root, `
etc/systemd/system/multi-user.target.wants/acme-license-server.service -> x
etc/systemd/system/multi-user.target.wants/hasplmd.service -> x
etc/systemd/system/multi-user.target.wants/mysqld.service -> x
etc/systemd/system/multi-user.target.wants/sshd.service -> x
etc/systemd/system/timers.target.wants/day-end.timer -> ../day-end.timer
etc/systemd/system/day-end.timer = [Timer]\nOnCalendar=22:00\n
etc/cups/printers.conf = <Printer Forms>\nDeviceURI usb://EPSON/LQ-310\n</Printer>
etc/passwd = root:x:0:0::/root:/bin/sh\n
etc/shadow = root:*:19000::::::\n
`)
	jobs := []inventory.ScheduledJob{{Name: "day-end", Times: []inventory.JobTimes{{At: []int{22 * 60}}}}}
	want := inventory.GuestFacts{NoPassword: true, Scheduled: &inventory.Scheduled{Zone: "UTC", Jobs: jobs}, Units: []string{"acme-license-server.service", "hasplmd.service"}, Attached: []inventory.Attached{{Kind: inventory.AttachedPrinter, Name: "Forms", On: "USB"}}}
	if got := DiskFacts(root, ""); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

// A link on a disk is followed as the system on it would, and never out of the disk.
func TestInRoot(t *testing.T) {
	root := t.TempDir()
	layOut(t, root, `
usr/lib/os-release = x
etc/os-release -> ../usr/lib/os-release
etc/abs -> /usr/lib
etc/up -> ../../../../usr
etc/loop -> loop
Windows/System32/Config/SYSTEM = x
`)
	for p, want := range map[string]string{
		"/etc/os-release": "usr/lib/os-release", "/etc/abs/os-release": "usr/lib/os-release", "/etc/up/lib": "usr/lib", "/etc/loop": "-", "/etc/none": "-",
		"/windows/system32/config/system": "-",
	} {
		if want != "-" {
			want = filepath.Join(root, want)
		} else {
			want = ""
		}
		if got := InRoot(root, p, false); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
	if got := InRoot(root, "/windows/SYSTEM32/config/system", true); got != filepath.Join(root, "Windows/System32/Config/SYSTEM") {
		t.Errorf("Windows: %q", got)
	}
}
