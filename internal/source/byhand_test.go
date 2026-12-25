package source

import (
	"fmt"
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
		{What: "app.service (java, port 8080, 8443; node, port 8700)", Fix: "systemctl enable app.service"},
		{What: "run-r1.service (probe, port 9100)", Fix: "give it a service of its own"},
		{What: "oldapp.service (oldapp, port 9300)", Fix: "systemctl enable oldapp.service"},
		{What: "gone.service (gone, port 9400)", Fix: "give it a service of its own"},
		{What: "container tmp (example/g:1)", Fix: "make it anew without --rm, with a restart policy"},
		{What: "container web (example/a:1)", Fix: "docker update --restart unless-stopped web"},
		{What: "container wiki-web-1 (example/j:1)", Fix: "docker update --restart unless-stopped wiki-web-1"},
		{What: "file system /data (/dev/sdb1)", Fix: "a line in /etc/fstab"},
		{What: "file system /share (nas.example.com:/share)", Fix: "a line in /etc/fstab"},
		{What: "file system /old (/dev/sdz1)", Fix: "a line in /etc/fstab"},
		{What: "file system /srv/vm (/dev/sde)", Fix: "a line in /etc/fstab"},
	}
	got := runsByHand(p.root, listens, show, now)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%+v\nwant\n%+v", got, want)
	}
	if l := strings.Join(asked, " "); !strings.HasPrefix(l, "show -p Id -p UnitFileState -p SourcePath -p WantedBy ") || !strings.HasSuffix(l, " named.service app.service worker.service run-r1.service helper.service oldapp.service gone.service") {
		t.Errorf("asked: %s", l)
	}

	// Without systemd nothing is said of a port, and nothing at all on a node
	// of a cluster, which starts and mounts by itself.
	if got := runsByHand(p.root, listens, nil, now); !reflect.DeepEqual(got, want[5:]) {
		t.Errorf("without systemd: %+v", got)
	}
	p.file("etc/corosync/corosync.conf", "")
	if got := runsByHand(p.root, listens, show, now); got != nil {
		t.Errorf("a cluster's node: %+v", got)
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

// Windows: only what serves a port, is set to manual, and is started by
// nothing else.
func TestWindowsServicesStartedByHand(t *testing.T) {
	listens := []inventory.Listen{{Port: 445, By: "System"}, {Port: 1433, By: "sqlservr", Unit: "MSSQLSERVER"}, {Port: 8080, By: "tomcat9", Unit: "Tomcat9"}, {Port: 808, By: "SMSvcHost", Unit: "NetTcpPortSharing"},
		{Port: 9000, By: "agentx", Unit: "AgentX"}, {Port: 9443, By: "shop", Unit: "session-2"}, {Port: 9444, By: "shop", Unit: "session-3"}}
	look := func(name string) (uint32, bool) {
		return map[string]uint32{"MSSQLSERVER": 2, "Tomcat9": 3, "NetTcpPortSharing": 3, "AgentX": 3}[name], name == "AgentX"
	}
	needed := func(name string) bool { return name == "NetTcpPortSharing" }
	want := []inventory.ByHand{{What: "service Tomcat9 (tomcat9, port 8080)", Fix: "set its start type to automatic"},
		{What: "a program in somebody's session (shop, port 9443)", Fix: "give it a service of its own, or it starts again only when that person signs in"}}
	if got := servicesByHand(listens, look, needed, true); !reflect.DeepEqual(got, want) {
		t.Errorf("a server: %+v", got)
	}
	if got := servicesByHand(listens, look, needed, false); !reflect.DeepEqual(got, want[:1]) {
		t.Errorf("a client: %+v", got)
	}
}
