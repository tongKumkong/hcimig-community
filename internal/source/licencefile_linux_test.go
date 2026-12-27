package source

import (
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A FlexNet server: what its licences are bound to stands in its licence file, and
// where that is says the program that runs, or on a disk the unit that starts it.
func TestFlexNetLicenceFile(t *testing.T) {
	mac := []inventory.LicenceHost{{Kind: inventory.LicenceMAC, Value: "00:11:22:aa:bb:cc"}}
	const file = `SERVER lic01 001122aabbcc 27000\nVENDOR acmelmd\nFEATURE cad acmelmd 1.0 permanent 5 SIGN=00\n`
	for _, c := range []struct {
		why, live, disk string
		want            []inventory.LicenceHost
	}{
		{"named on the command line", `
proc/31/comm = lmgrd
proc/31/cmdline = /opt/flex/lmgrd\0-c\0/opt/flex lm/acme.lic\0-l\0/var/log/lm.log\0
proc/31/root/opt/flex lm/acme.lic = ` + file, `
etc/systemd/system/multi-user.target.wants/lmgrd.service -> /usr/lib/systemd/system/lmgrd.service
usr/lib/systemd/system/lmgrd.service = [Service]\n# ExecStart=/opt/old/lmgrd -c /opt/old.lic\nExecStart=/opt/flex/lmgrd -c "/opt/flex lm/acme.lic" -l /var/log/lm.log\n
opt/flex lm/acme.lic = ` + file, mac},
		{"a folder, reached from where it works", `
proc/31/comm = lmgrd
proc/31/cmdline = ./lmgrd\0-c\0licenses:27000@lic02\0
proc/31/cwd/licenses/a.lic = ` + file + `
proc/31/cwd/licenses/readme.txt = SERVER x ANY\nVENDOR y\n`, `
etc/rc3.d/S90flexlm -> ../init.d/flexlm
etc/init.d/flexlm = #!/bin/sh\nLM_LICENSE_FILE=/srv/licenses\nexport LM_LICENSE_FILE\n/opt/lmgrd -l /var/log/lm.log\n
srv/licenses -> /data/licenses
data/licenses/a.lic = ` + file, mac},
		{"in its environment", `
proc/31/comm = lmgrd
proc/31/cmdline = lmgrd\0
proc/31/environ = PATH=/bin\0LM_LICENSE_FILE=/a.lic\0
proc/31/root/a.lic = SERVER lic01 ANY 27000\nDAEMON acmelmd\n`, `
etc/systemd/system/multi-user.target.wants/flexlm.service -> x
etc/systemd/system/flexlm.service = [Service]\nEnvironment="LM_LICENSE_FILE=/a.lic"\nExecStart=/opt/lmgrd\n
a.lic = SERVER lic01 ANY 27000\nDAEMON acmelmd\n`, []inventory.LicenceHost{{Kind: inventory.LicenceStays}}},
		{"no licence file there", `
proc/31/comm = lmgrd
proc/31/cmdline = lmgrd\0-c\0/none.lic\0`, `
etc/systemd/system/multi-user.target.wants/lmgrd.service -> x
etc/systemd/system/lmgrd.service = ExecStart=/opt/lmgrd -c /none.lic\n`, nil},
	} {
		live, disk := t.TempDir(), t.TempDir()
		layOut(t, live, c.live)
		layOut(t, disk, c.disk)
		f := linuxFacts(live)
		if !reflect.DeepEqual(f.LicenceHosts, c.want) {
			t.Errorf("%s, running: %+v, want %+v", c.why, f.LicenceHosts, c.want)
		}
		if r := f.Roles(); len(r) != 1 || r[0].Kind != inventory.RoleLicence || r[0].Name != "FlexNet" || !reflect.DeepEqual(r[0].Hosts, c.want) {
			t.Errorf("%s, its role: %+v", c.why, r)
		}
		if f := DiskFacts(disk, "lic01"); !reflect.DeepEqual(f.LicenceHosts, c.want) || len(f.Units) != 1 {
			t.Errorf("%s, on a disk: %+v", c.why, f)
		}
	}
}

// The licence files lie on storage that does not answer: the inventory goes on.
func TestLicenceFileThatHangs(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "a.lic")
	hang := make(chan struct{})
	at := func(p string) string { <-hang; return p }
	r := &hostsReader{wait: 10 * time.Millisecond}
	if got := r.read([]string{pipe}, "", at); got != nil {
		t.Errorf("got %v", got)
	}
	if got := r.read([]string{pipe}, "", at); got != nil || !r.busy { // no second one waits beside it
		t.Errorf("got %v, busy %v", got, r.busy)
	}
	if err := os.WriteFile(pipe, []byte("SERVER a ANY\nVENDOR b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	close(hang)
	r.wait = 5 * time.Second
	for i := 0; i < 500; i++ {
		if got := r.read([]string{pipe}, "", at); len(got) == 1 {
			break
		} else if time.Sleep(time.Millisecond); i == 499 {
			t.Error("it is read when the storage answers again")
		}
	}
	// A pipe of that name is no file: opening it would wait for ever.
	fifo := filepath.Join(dir, "b.lic")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip(err)
	}
	if got := LicenceHosts([]string{fifo}, "", func(p string) string { return p }); got != nil {
		t.Errorf("a pipe: %v", got)
	}
}
