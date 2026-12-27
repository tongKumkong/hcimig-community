// Package websites reads which sites a web server serves, by their names, out of its own
// settings: nginx, Apache and IIS each have a file format of their own, and there is no
// common place to ask. The files are only read; no program is started or asked.
//
// Not everything there has to be understood. What the reader makes of it is compared with
// the ports that the web server really has open, and each site is asked for before the
// cutover: one that is not there gives no answer then, and nothing is said of it.
package websites

import (
	"net"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// What is read and kept at most: a server for a thousand sites has a file for each.
const (
	mostSites = 300
	mostFiles = 3000
	mostBytes = 32 << 20
	mostDeep  = 12
)

// Files leads to the settings: where a path of the web server's own system is for this
// program, "" when there is nothing. The two differ for one that runs in a container.
type Files func(path string) string

// reader reads the files of one web server.
type reader struct {
	at    Files
	files int
	bytes int64
	found []inventory.WebSite
}

func newReader(at Files) reader { return reader{at: at, files: mostFiles, bytes: mostBytes} }

func (r *reader) read(name string) string {
	p := r.at(name)
	if p == "" || r.files <= 0 {
		return ""
	}
	st, err := os.Stat(p)
	if err != nil || !st.Mode().IsRegular() || st.Size() > r.bytes {
		return ""
	}
	r.files--
	r.bytes -= st.Size()
	b, _ := os.ReadFile(p)
	return string(b)
}

// folder: whether that is one.
func (r *reader) folder(name string) bool {
	p := r.at(name)
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

// glob: the files that a path with wildcards names, in their order.
func (r *reader) glob(pattern string) []string {
	pattern = strings.ReplaceAll(pattern, `\`, "/")
	if !strings.ContainsAny(pattern, "*?[") {
		return []string{pattern}
	}
	dir, last := path.Split(pattern)
	var out []string
	for _, d := range r.glob(strings.TrimSuffix(dir, "/")) {
		if !strings.ContainsAny(last, "*?[") {
			out = append(out, d+"/"+last)
			continue
		}
		p := r.at(d + "/")
		if p == "" {
			continue
		}
		list, _ := os.ReadDir(p)
		for _, e := range list {
			if ok, _ := path.Match(last, e.Name()); ok && (e.Name()[0] != '.' || last[0] == '.') {
				out = append(out, d+"/"+e.Name())
			}
		}
	}
	return out
}

// absolute: does this path begin at a root ("/etc", "C:/Apache24")?
func absolute(p string) bool {
	return strings.HasPrefix(p, "/") || len(p) > 2 && p[1] == ':' && (p[2] == '/' || p[2] == '\\')
}

// under: p itself when it is absolute, else below dir.
func under(dir, p string) string {
	if absolute(p) {
		return p
	}
	return strings.TrimSuffix(dir, "/") + "/" + p
}

// Name: a name by which a site can be asked for, "" for none: a pattern, a variable
// or an address names no site, and nor does what every example calls the machine itself.
func Name(s string) string {
	s = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), "."))
	if s == "" || s == "_" || s == "localhost" || strings.HasPrefix(s, "localhost.") || len(s) > 253 || net.ParseIP(s) != nil {
		return ""
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '-' && c != '_' {
			return ""
		}
	}
	if s[0] == '.' || s[0] == '-' {
		return ""
	}
	return s
}

// firstName: the first of these that is one. A site has often several, of which the
// others lead to the first.
func firstName(names []string) string {
	for _, n := range names {
		if n = Name(n); n != "" {
			return n
		}
	}
	return ""
}

// hostPort cuts an address of a setting: "80", "*:80", "192.0.2.11:80", "[::]:443",
// "192.0.2.11". addr is "" for all addresses, port 0 when none is given.
func hostPort(s string) (addr string, port int, ok bool) {
	if n, err := strconv.Atoi(s); err == nil {
		return "", n, n > 0 && n < 65536
	}
	host := s
	if i := strings.LastIndexByte(s, ':'); i >= 0 && strings.Count(s, ":") == 1 || i > 0 && s[i-1] == ']' {
		n, err := strconv.Atoi(s[i+1:])
		if err != nil && s[i+1:] != "*" || n < 0 || n > 65535 {
			return "", 0, false
		}
		host, port = s[:i], n
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	switch {
	case ip == nil || ip.IsUnspecified(): // "*", "_default_", or a name, which stands for one of the machine's own
		return "", port, true
	case ip.IsLoopback():
		return "", 0, false // for this machine alone
	}
	return ip.String(), port, true
}

func (r *reader) add(name, addr string, port int, tls bool) {
	r.found = append(r.found, inventory.WebSite{Name: name, Port: port, TLS: tls, Addr: addr})
}

// sites: what was found, each once. The one without a name is only asked for where no
// other site has that port: else it is one of those.
func (r *reader) sites() (out []inventory.WebSite) {
	named, have := map[int]bool{}, map[inventory.WebSite]bool{}
	for _, s := range r.found {
		named[s.Port] = named[s.Port] || s.Name != ""
	}
	for _, s := range r.found {
		if !have[s] && (s.Name != "" || !named[s.Port]) {
			have[s] = true
			out = append(out, s)
		}
	}
	return out
}

// Served keeps those on the ports that the web server really has open to others, and of
// very many the first.
func Served(sites []inventory.WebSite, open func(port int) bool) (out []inventory.WebSite) {
	have := map[inventory.WebSite]bool{}
	for _, s := range sites {
		if open(s.Port) && !have[s] && len(out) < mostSites {
			have[s] = true
			out = append(out, s)
		}
	}
	// What a person knows them by first: 443, 80, then the others.
	rank := func(p int) int {
		switch p {
		case 443:
			return 0
		case 80:
			return 1
		}
		return 2
	}
	sort.SliceStable(out, func(i, k int) bool { return rank(out[i].Port) < rank(out[k].Port) })
	return out
}

// kind: which of the web servers whose settings can be read runs as this program.
func kind(program string) string {
	p := strings.ToLower(program)
	switch {
	case strings.HasPrefix(p, "nginx"), strings.HasPrefix(p, "openresty"), strings.HasPrefix(p, "angie"):
		return "nginx"
	case strings.HasPrefix(p, "httpd"), strings.HasPrefix(p, "apache"):
		return "apache"
	}
	return ""
}

// Known: is it one whose settings Of can read?
func Known(program string) bool { return kind(program) != "" }

// Of: the sites of a web server that runs as this program (its name, its command line and
// the file it was started from), from the first place where its settings are.
func Of(name, cmdline, file string, at Files) []inventory.WebSite {
	there := func(l []string) string {
		for _, f := range l {
			if p := at(f); p != "" {
				if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
					return f
				}
			}
		}
		return ""
	}
	switch kind(name) {
	case "nginx":
		if f := there(NginxMain(cmdline, file)); f != "" {
			return Nginx(f, at)
		}
	case "apache":
		l, root := ApacheMain(cmdline, file)
		if f := there(l); f != "" {
			return Apache(f, root, at)
		}
	}
	return nil
}
