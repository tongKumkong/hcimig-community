package source

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// procTree is a made-up /proc.
type procTree struct {
	t    *testing.T
	root string
}

func (p procTree) file(name, text string) {
	p.t.Helper()
	f := filepath.Join(p.root, name)
	if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

func (p procTree) proc(pid int, name, cgroup string, start int, wrote int64) {
	d := fmt.Sprintf("proc/%d/", pid)
	p.file(d+"stat", fmt.Sprintf("%d (%s) S 1 1 1 0 -1 4194560 1 0 0 0 1 1 0 0 20 0 1 0 %d 1 1", pid, name, start))
	p.file(d+"io", fmt.Sprintf("rchar: 1\nwchar: 9999999999\nsyscr: 1\nsyscw: 1\nread_bytes: 5\nwrite_bytes: %d\ncancelled_write_bytes: 0\n", wrote))
	p.file(d+"cgroup", cgroup)
	p.file(d+"cmdline", "/opt/"+name)
}

func (p procTree) wrote() []wrote { return procWrites(p.root) }

// Every product is offered by what it writes, not by its name: here a
// database hcimig has never heard of.
func TestWritersByWhatTheyWrite(t *testing.T) {
	p := procTree{t, t.TempDir()}
	p.file("run/systemd/system/x", "")
	p.file("proc/uptime", "10000.00 1.00\n")
	v2 := func(c string) string { return "0::" + c + "\n" }
	v1 := func(c string) string { return "11:memory:/x\n1:name=systemd:" + c + "\n0::/\n" }
	const mb = 1 << 20
	p.proc(10, "dm.ctl (main)", v2("/system.slice/DmServiceDMSERVER.service"), 0, 20000*mb)
	p.proc(11, "dmap", v1("/system.slice/DmServiceDMSERVER.service"), 0, 10000*mb)
	p.proc(12, "java", v1("/system.slice/system-erp.slice/erp@1.service/worker"), 500000, 1000*mb)
	p.proc(13, "java", v2("/user.slice/user-1000.slice/session-3.scope"), 0, 500*mb)
	p.proc(14, "node", v2("/system.slice/docker-0a1b.scope"), 0, 40*mb)
	p.proc(15, "etcd", v2("/kubepods.slice/kubepods-pod1.slice/cri-1.scope"), 0, 90*mb)
	p.proc(20, "systemd-journal", v2("/system.slice/systemd-journald.service"), 0, 90000*mb)
	p.proc(21, "rsyslogd", v2("/system.slice/rsyslog.service"), 0, 90000*mb)
	p.proc(22, "hcimig", v2("/system.slice/hcimig-agent.service"), 0, 90000*mb)
	p.proc(23, "small", v2("/system.slice/small.service"), 0, mb-1)
	p.proc(24, "jbd2/sda1-8", v2("/"), 0, 90000*mb)
	p.file("proc/24/cmdline", "")
	p.file("proc/self/x", "")

	var w writersLook
	t0 := time.Now()
	got := w.take(t0, p.wrote)
	want := []inventory.Writer{
		{Program: "dm.ctl (main)", Service: "DmServiceDMSERVER.service", PerSec: 1 << 20},
		{Program: "java", Service: "erp@1.service", PerSec: 100 << 10},
		{Program: "node", Service: "docker.service", PerSec: 1 << 10},
		{Program: "java", PerSec: 10 << 10},
		{Program: "etcd", PerSec: 1 << 10},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if c := stopCandidates(got, []inventory.Role{{Kind: inventory.RoleMySQL, Stop: []string{"mysqld.service"}}}); !reflect.DeepEqual(c, []string{"DmServiceDMSERVER.service", "erp@1.service", "docker.service", "mysqld.service"}) {
		t.Fatalf("offered: %v", c)
	}
	// A moment later nothing is read again; after five minutes in which the
	// rates moved a little, the same is told.
	p.proc(10, "dm.ctl (main)", v2("/system.slice/DmServiceDMSERVER.service"), 0, 20400*mb)
	p.proc(11, "dmap", v1("/system.slice/DmServiceDMSERVER.service"), 0, 10000*mb)
	p.proc(12, "java", v1("/system.slice/system-erp.slice/erp@1.service/worker"), 500000, 1030*mb)
	p.proc(13, "java", v2("/user.slice/user-1000.slice/session-3.scope"), 0, 503*mb)
	p.proc(14, "node", v2("/system.slice/docker-0a1b.scope"), 0, 41*mb)
	p.proc(15, "etcd", v2("/kubepods.slice/kubepods-pod1.slice/cri-1.scope"), 0, 91*mb)
	for _, d := range []time.Duration{time.Second, 5 * time.Minute} {
		if again := w.take(t0.Add(d), p.wrote); !reflect.DeepEqual(again, want) {
			t.Fatalf("after %s: %+v", d, again)
		}
	}
	// Now the other one writes much more.
	p.proc(12, "java", v1("/system.slice/system-erp.slice/erp@1.service/worker"), 500000, 90000*mb)
	if again := w.take(t0.Add(10*time.Minute), p.wrote); again[0].Service != "erp@1.service" || again[0].PerSec != 100<<20 {
		t.Fatalf("after a burst: %+v", again)
	}
}

// Without systemd the name of the program leads to its script.
func TestWritersWithoutSystemd(t *testing.T) {
	p := procTree{t, t.TempDir()}
	p.file("proc/uptime", "1000.00 1.00\n")
	for _, f := range []string{"etc/init.d/postgresql-9.4", "etc/init.d/mysqld", "etc/init/mongo.conf", "etc/init.d/functions"} {
		p.file(f, "")
	}
	for i, n := range []string{"postgres", "mysqld", "mongod", "java"} {
		p.proc(10+i, n, "", 0, 1<<30)
	}
	var w writersLook
	got := map[string]string{}
	for _, x := range w.take(time.Now(), p.wrote) {
		got[x.Program] = x.Service
	}
	if want := map[string]string{"postgres": "postgresql-9.4", "mysqld": "mysqld", "mongod": "mongo", "java": ""}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
}
