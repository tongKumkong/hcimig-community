package source

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// A server somebody has run for years: what systemd, Docker and the mount
// table say of it, and what of that will not be there after a restart.
func TestWhatRunsAndDoesNotStartByItself(t *testing.T) {
	p := procTree{t, t.TempDir()}
	listens := []inventory.Listen{{Port: 2049}, {Port: 6010, By: "sshd-session", Unit: "session-9.scope"}, {Port: 53, By: "named", Unit: "named.service"}, {Port: 8080, By: "java", Unit: "app.service"}, {Port: 8443, By: "java", Unit: "app.service"},
		{Port: 8500, By: "python3", Unit: "session-4.scope"}, {Port: 8700, By: "node", Unit: "app.service"}, {Port: 9000, By: "worker", Unit: "worker.service"}, {Port: 9100, By: "probe", Unit: "run-r1.service"}, {Port: 9200, By: "helper", Unit: "helper.service"}, {Port: 9300, By: "oldapp", Unit: "oldapp.service"}, {Port: 9400, By: "gone", Unit: "gone.service"}}
	started := map[string]string{"build": "11:58:00"}
	var asked []string
	show := func(args ...string) string {
		if args[4] == "UpheldBy" { // one of RHEL 7 does not know it, and ends at the first unit
			return "Id=app.service\n"
		}
		if args[0] == "list-units" {
			return "worker.service loaded active running A worker\nrun-r1.service loaded active running A probe\napp.service loaded active running The application\nsync.service loaded active running It calls the head office\n"
		}
		if args[len(args)-1] == "sync.service" {
			return "Id=worker.service\nUnitFileState=disabled\nRequiredBy=app-all.service\nSubState=running\n\n" +
				"Id=run-r1.service\nUnitFileState=transient\nSubState=running\n\n" +
				"Id=app.service\nUnitFileState=disabled\nSubState=running\n\n" +
				"Id=sync.service\nUnitFileState=disabled\nSubState=running\n"
		}
		asked = args
		return "Id=named.service\nUnitFileState=enabled\nWantedBy=multi-user.target\n\n" +
			"Id=app.service\nUnitFileState=disabled\nWantedBy=\nRequiredBy=\nTriggeredBy=\n\n" +
			"Id=worker.service\nUnitFileState=disabled\nRequiredBy=app-all.service\n\n" + // another unit brings it
			"Id=run-r1.service\nUnitFileState=transient\n\n" +
			"Id=oldapp.service\nUnitFileState=bad\nSourcePath=/etc/rc.d/init.d/oldapp\n\n" + // an init script, on an old systemd
			"Id=gone.service\nUnitFileState=\n\n" + // its file was removed
			"Id=helper.service\nUnitFileState=static\n"
	}
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	box := func(id, name, policy, state, labels string) {
		if started[name] == "" {
			started[name] = "03:00:00"
		}
		p.file("srv/docker/containers/"+id+"/config.v2.json", `{"Name":"/`+name+`","State":{"Running":`+state+`,"StartedAt":"2026-12-24T`+started[name]+`.123456789Z"},"Config":{"Image":"example/`+id+`:1","Labels":{`+labels+`}}}`)
		p.file("srv/docker/containers/"+id+"/hostconfig.json", `{"RestartPolicy":{"Name":"`+policy+`"},"AutoRemove":`+fmt.Sprint(name == "tmp")+`}`)
	}
	p.file("etc/docker/daemon.json", `{"data-root": "/srv/docker"}`)
	box("a", "web", "no", "true", "")
	box("b", "db", "always", "true", "")
	box("b2", "build", "no", "true", "") // two minutes old
	box("c", "old", "no", "false", "")
	box("d", "k8s_app_pod", "no", "true", `"io.kubernetes.pod.name":"app"`)
	box("e", "shop.1.x", "", "true", `"com.docker.swarm.task.id":"x"`)
	box("g", "tmp", "no", "true", "")
	box("h", "shop", "no", "true", "")                                                           // a unit starts it
	box("i", "crm-web-1", "no", "true", `"com.docker.compose.project.working_dir":"/srv/crm"`)   // and a unit its project
	box("j", "wiki-web-1", "no", "true", `"com.docker.compose.project.working_dir":"/srv/wiki"`) // up by hand
	p.file("etc/systemd/system/shop.service", "[Service]\nExecStart=/usr/bin/docker run --rm --name=shop example/h:1\n")
	p.file("etc/systemd/system/crm.service", "[Service]\nWorkingDirectory=/srv/crm\nExecStart=/usr/bin/docker compose up -d\n")
	p.file("etc/systemd/system/wiki-backup.service", "[Service]\nExecStart=/usr/bin/tar cf /backup/wiki.tar /srv/wiki\n")
	p.file("srv/docker/containers/f/config.v2.json", "not json")
	p.file("etc/fstab", "UUID=1 / xfs defaults 0 0\nUUID=2 /srv/my\\040files ext4 defaults 0 0\n#/dev/sdz1 /old ext4 defaults 0 0\n")
	p.file("run/systemd/generator/srv-pg\\x2dmain.mount", "")
	p.file("proc/self/mountinfo", strings.Join([]string{
		`22 1 8:2 / / rw shared:1 - xfs /dev/sda2 rw`,
		`23 22 8:3 / /srv/my\040files rw - ext4 /dev/sda3 rw`,
		`24 22 8:4 / /srv/pg-main rw - ext4 /dev/sda4 rw`,
		`25 22 8:17 / /data rw shared:9 - ext4 /dev/sdb1 rw`,
		`26 22 8:17 /sub /export rw - ext4 /dev/sdb1 rw`, // a folder of /data, bound
		`27 22 0:40 / /home rw - autofs auto.home rw`,
		`28 27 0:41 / /home/ops rw - nfs4 nas.example.com:/ops rw`,
		`29 22 0:42 / /share rw - nfs4 nas.example.com:/share rw`,
		`30 22 0:43 / /var/lib/docker/overlay2/x rw - ext4 /dev/sdc rw`,
		`31 22 0:44 / /proc rw - proc proc rw`,
		`32 22 8:33 / /old rw - ext4 /dev/sdz1 rw`,
		`33 29 0:45 / /share/deep rw - nfs4 nas.example.com:/share/deep rw`, // the kernel's, below /share
		`34 22 0:46 /@vm /srv/vm rw - btrfs /dev/sde rw,space_cache,subvolid=258,subvol=/@vm`,
		`36 22 8:2 / /sysroot rw - xfs /dev/sda2 rw`,                                               // the system's own, once more
		`35 22 0:46 /@vm/iso /srv/iso rw - btrfs /dev/sde rw,space_cache,subvolid=258,subvol=/@vm`, // a folder of it
	}, "\n")+"\n")
	want := []inventory.ByHand{
		{What: "a program started in somebody's login (python3, port 8500)", Fix: "give it a service of its own"},
		{What: "app.service (java, port 8080, 8443; node, port 8700)", Fix: "systemctl enable app.service", Service: "app.service"},
		{What: "run-r1.service (probe, port 9100)", Fix: "give it a service of its own"},
		{What: "oldapp.service (oldapp, port 9300)", Fix: "systemctl enable oldapp.service"}, // since a few minutes
		{What: "gone.service (gone, port 9400)", Fix: "give it a service of its own"},
		{What: "sync.service", Fix: "systemctl enable sync.service", Service: "sync.service"}, // it serves no port
		{What: "container tmp (example/g:1)", Fix: "make it anew without --rm, with a restart policy"},
		{What: "container web (example/a:1)", Fix: "docker update --restart unless-stopped web"},
		{What: "container wiki-web-1 (example/j:1)", Fix: "docker update --restart unless-stopped wiki-web-1"},
		{What: "file system /data (/dev/sdb1)", Fix: "a line in /etc/fstab"},
		{What: "file system /share (nas.example.com:/share)", Fix: "a line in /etc/fstab"},
		{What: "file system /old (/dev/sdz1)", Fix: "a line in /etc/fstab"},
		{What: "file system /srv/vm (/dev/sde)", Fix: "a line in /etc/fstab"},
	}
	got := runsByHand(p.root, listens, show, now, 24*time.Hour)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
	if l := strings.Join(asked, " "); !strings.HasPrefix(l, "show -p Id -p UnitFileState -p SourcePath -p WantedBy ") || !strings.HasSuffix(l, " named.service app.service worker.service run-r1.service helper.service oldapp.service gone.service") {
		t.Errorf("asked: %s", l)
	}

	// Without systemd nothing is said of a port, and nothing at all on a node
	// of a cluster, which starts and mounts by itself.
	if got := runsByHand(p.root, listens, nil, now, 24*time.Hour); !reflect.DeepEqual(got, want[6:]) {
		t.Errorf("without systemd: %+v", got)
	}
	p.file("etc/corosync/corosync.conf", "")
	if got := runsByHand(p.root, listens, show, now, 24*time.Hour); got != nil {
		t.Errorf("a cluster's node: %+v", got)
	}
}

// The systemctl of RHEL 7 ends at the first unit when it is asked for something that it
// does not know: all the others were missing then. b is upheld by another unit, which only
// a newer one can say.
func TestUnitsOfAnOldAndANewSystemd(t *testing.T) {
	units := []string{"a.service", "b.service", "c.service"}
	for _, old := range []bool{true, false} {
		show := func(args ...string) string {
			later := strings.Contains(strings.Join(args, " "), "-p UpheldBy")
			var out []string
			for _, u := range units {
				if !strings.Contains(" "+strings.Join(args, " ")+" ", " "+u+" ") {
					continue
				}
				say := "Id=" + u + "\nUnitFileState=" + map[bool]string{true: "enabled", false: "disabled"}[u == units[0]] + "\n"
				if later && u == units[1] && !old {
					say += "UpheldBy=keeper.service\n"
				}
				if out = append(out, say); later && old {
					break
				}
			}
			return strings.Join(out, "\n")
		}
		got := map[string]bool{}
		for _, p := range unitsShown(show, nil, units) {
			got[p["Id"]] = startsWithSystem(p)
		}
		if want := map[string]bool{"a.service": true, "b.service": !old, "c.service": false}; !reflect.DeepEqual(got, want) {
			t.Errorf("old %v: %v, want %v", old, got, want)
		}
	}
}

func TestUnitOfAProgram(t *testing.T) {
	for text, want := range map[string]string{
		"0::/system.slice/nginx.service\n":                                                 "nginx.service",
		"0::/user.slice/user-1000.slice/session-4.scope\n":                                 "session-4.scope",
		"4:memory:/user.slice\n1:name=systemd:/user.slice/user-0.slice/session-77.scope\n": "session-77.scope",
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/x.service\n":           "",
		"0::/\n": "",
	} {
		if got := cgroupUnit(text); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// Windows: what serves a port, is set to manual, and is started by nothing else,
// and the services of ran.go that serve none.
func TestWindowsServicesStartedByHand(t *testing.T) {
	listens := []inventory.Listen{{Port: 445, By: "System"}, {Port: 1433, By: "sqlservr", Unit: "MSSQLSERVER"}, {Port: 8080, By: "tomcat9", Unit: "Tomcat9"}, {Port: 808, By: "SMSvcHost", Unit: "NetTcpPortSharing"},
		{Port: 9000, By: "agentx", Unit: "AgentX"}, {Port: 9443, By: "shop", Unit: "session-2"}, {Port: 9444, By: "shop", Unit: "session-3"}}
	look := func(name string) (uint32, bool) {
		return map[string]uint32{"MSSQLSERVER": 2, "Tomcat9": 3, "NetTcpPortSharing": 3, "AgentX": 3}[name], name == "AgentX"
	}
	needed := func(name string) bool { return name == "NetTcpPortSharing" }
	want := []inventory.ByHand{{What: "service Tomcat9 (tomcat9, port 8080)", Fix: "set its start type to automatic", Service: "Tomcat9"},
		{What: "a program in somebody's session (shop, port 9443)", Fix: "give it a service of its own, or it starts again only when that person signs in", Desk: "shop"},
		{What: "service HotelLink", Fix: "set its start type to automatic", Service: "HotelLink"}}
	desk := func(yes bool) func(string) bool { return func(by string) bool { return yes && by == "shop" } }
	others := []ran{{name: "Tomcat9", hand: true}, {name: "Payroll"}, {name: "HotelLink", hand: true}}
	if got := servicesByHand(listens, look, needed, desk(true), others); !reflect.DeepEqual(got, want) {
		t.Errorf("a server, or a PC whose program others use: %+v", got)
	}
	want[0].Service = "" // one that has just been started is not started on the new VM
	if got := servicesByHand(listens, look, needed, desk(false), nil); !reflect.DeepEqual(got, want[:1]) {
		t.Errorf("a PC, or one that signs somebody in by itself: %+v", got)
	}
}

// A line of /etc/fstab that is not in effect now is tried again at the next start, and a
// cutover is one.
func TestLinesOfFstabThatAreNotMountedNow(t *testing.T) {
	p := procTree{t, t.TempDir()}
	mounts := []string{
		"22 1 8:2 / / rw - ext4 /dev/sda2 rw",
		"23 22 0:21 / /proc rw - proc proc rw",
		"24 22 0:22 / /run rw - tmpfs tmpfs rw",
		"30 22 8:17 / /data rw - xfs /dev/sdb1 rw",
		`31 22 8:18 / /srv/my\040files rw - xfs /dev/sdb2 rw`,
		"32 24 8:19 / /run/app rw - ext4 /dev/sdb3 rw",
	}
	p.file("proc/self/mountinfo", strings.Join(mounts, "\n"))
	p.file("run/app/file", "")
	os.Symlink("/run", filepath.Join(p.root, "varrun"))
	p.file("etc/fstab", strings.Join([]string{
		"# /dev/sdz1 /old ext4 defaults 0 2",
		"UUID=1 / ext4 defaults 0 1",
		"UUID=2 /data/ xfs defaults 0 2",
		`UUID=3 /srv/my\040files xfs defaults 0 2`,
		"UUID=4 /varrun/app ext4 defaults 0 2", // through a link
		"proc /proc proc defaults 0 0",
		"UUID=5 none swap sw 0 0",
		"/swapfile swap swap defaults 0 0",
		"tmpfs /srv/cache tmpfs size=2Q,mode=755 0 0", // a mistake
		"UUID=6 /archive ext4",                        // its disk was taken away
		`UUID=7 /srv/my\040photos xfs defaults 0 2`,
		"/data/share /export none bind 0 0",
		"UUID=8 /a ext4 noauto 0 0", "UUID=8 /b ext4 rw,nofail 0 0", "UUID=8 /c ext4 noatime,x-systemd.automount 0 0",
		"UUID=8 /d ext4 comment=systemd.automount 0 0", "UUID=8 /e ext4 nobootwait 0 0", "UUID=8 /f ext4 _netdev 0 0",
		"server:/vol /g nfs defaults 0 0", "//server/x /h cifs credentials=/root/c 0 0",
		"broken",
	}, "\n"))
	want := []string{"/srv/cache", "/archive", `/srv/my\040photos`, "/export"}
	if got := notMounted(p.root); !reflect.DeepEqual(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
	p.file("etc/corosync/corosync.conf", "totem {}")
	if got := notMounted(p.root); got != nil {
		t.Errorf("a cluster mounts by itself: %q", got)
	}
	os.Remove(filepath.Join(p.root, "etc/corosync/corosync.conf"))
	os.Remove(filepath.Join(p.root, "proc/self/mountinfo"))
	if got := notMounted(p.root); got != nil {
		t.Errorf("the kernel says nothing of its mounts: %q", got)
	}
}
