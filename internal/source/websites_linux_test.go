package source

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// The names come from the settings of the web server that runs, wherever they begin, also
// of one in a container that uses the machine's own network; and only those count that
// are on a port it has open.
func TestWebSitesOfThisLinux(t *testing.T) {
	proc := t.TempDir()
	put := func(name, text string) {
		p := filepath.Join(proc, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if to := strings.TrimPrefix(text, "->"); to != text {
			if err := os.Symlink(to, p); err != nil {
				t.Fatal(err)
			}
			return
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	process := func(pid int, comm, cmdline, exe, mnt, root string) {
		d := fmt.Sprint(pid)
		put(d+"/comm", comm+"\n")
		put(d+"/cmdline", cmdline)
		put(d+"/exe", "->"+exe)
		put(d+"/ns/mnt", "->"+mnt)
		put(d+"/root", "->"+filepath.Join(proc, root))
	}
	// The machine's own Apache, and an nginx in a container.
	for pid := 100; pid < 104; pid++ {
		process(pid, "apache2", "/usr/sbin/apache2\x00-k\x00start\x00", "/usr/sbin/apache2", "mnt:[1]", "host")
	}
	process(99, "nginx", "nginx: worker process", "/usr/sbin/nginx", "mnt:[2]", "box")
	process(98, "nginx", "nginx: master process nginx -g daemon off;", "/usr/sbin/nginx", "mnt:[2]", "box")
	process(5, "sshd", "sshd", "/usr/sbin/sshd", "mnt:[1]", "host")
	put("host/etc/apache2/apache2.conf", "Listen 8080\nListen 8443\nIncludeOptional sites-enabled/*.conf\n")
	put("host/etc/apache2/sites-available/lib.conf", "<VirtualHost *:8080>\nServerName lib.example.ac.th\n</VirtualHost>\n<VirtualHost *:8443>\nServerName off.example.ac.th\n</VirtualHost>\n")
	put("host/etc/apache2/sites-enabled/lib.conf", "->/etc/apache2/sites-available/lib.conf")
	put("box/etc/nginx/nginx.conf", "http { include /etc/nginx/conf.d/*.conf; }")
	put("box/etc/nginx/conf.d/a.conf", "->/data/a.conf")
	put("box/data/a.conf", "server { listen 80; server_name arts.example.ac.th; }")
	listens := []inventory.Listen{{Port: 80, By: "nginx"}, {Port: 22, By: "sshd"}, {Port: 8080, By: "apache2"}}
	got := linuxWebSites(proc, listens)
	want := []inventory.WebSite{{Name: "arts.example.ac.th", Port: 80}, {Name: "lib.example.ac.th", Port: 8080}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if l := linuxWebSites(proc, listens[1:2]); l != nil {
		t.Fatalf("no web server has a port open, and there are sites: %v", l)
	}
}

// Settings that lie on a server which does not answer hold up nothing, and what was read
// before stands meanwhile.
func TestWebSitesDoNotWait(t *testing.T) {
	var r lastRead[[]inventory.WebSite]
	a := []inventory.WebSite{{Name: "a.example.ac.th", Port: 80}}
	if got := r.take(time.Minute, func() []inventory.WebSite { return a }); len(got) != 1 {
		t.Fatal(got)
	}
	hangs := make(chan struct{})
	begun := time.Now()
	if got := r.take(time.Millisecond, func() []inventory.WebSite { <-hangs; return nil }); len(got) != 1 {
		t.Fatal(got)
	}
	if got := r.take(time.Minute, func() []inventory.WebSite { t.Error("a second reading beside the one that hangs"); return nil }); len(got) != 1 {
		t.Fatal(got)
	}
	if time.Since(begun) > 10*time.Second {
		t.Fatal("it waited")
	}
	close(hangs)
}
