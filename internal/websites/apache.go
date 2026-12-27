package websites

import (
	"path"
	"regexp"
	"strings"

	"hcimig/internal/inventory"
)

// Apache: the sites of an Apache, from the main file of its settings on. root: its
// ServerRoot where the command line names one.
//
// Sections that depend on something (IfModule, IfDefine) are read as if it were so: what
// of them is not in use has no port open.
func Apache(main, root string, at Files) []inventory.WebSite {
	main = strings.ReplaceAll(main, `\`, "/")
	a := &apache{reader: newReader(at), root: root, vars: map[string]string{}}
	if root == "" { // as the packages have it, until the file says otherwise
		if a.root = path.Dir(main); path.Base(a.root) == "conf" {
			a.root = path.Dir(a.root)
		}
	}
	a.file(main, 0)
	return a.sites()
}

type apache struct {
	reader
	root   string
	vars   map[string]string
	main   host
	hosts  []*host
	in     *host    // the VirtualHost that is read now
	listen []listen // where it takes connections
	macro  bool
}

type host struct {
	addrs, names []string
	tls          bool
}

type listen struct {
	addr string
	port int
	tls  bool
}

func (a *apache) file(name string, deep int) {
	if deep > mostDeep {
		return
	}
	text := strings.ReplaceAll(a.read(name), "\r\n", "\n")
	for _, l := range strings.Split(strings.ReplaceAll(text, "\\\n", " "), "\n") {
		if l = strings.TrimSpace(l); l != "" && l[0] != '#' {
			a.line(a.expand(arguments(l)), deep)
		}
	}
}

// arguments cuts a line into its words; what stands in quotes is one.
func arguments(l string) (out []string) {
	for l = strings.TrimSpace(l); l != ""; l = strings.TrimSpace(l) {
		if q := l[0]; q == '"' || q == '\'' {
			if i := strings.IndexByte(l[1:], q); i >= 0 {
				out, l = append(out, l[1:1+i]), l[i+2:]
				continue
			}
		}
		i := strings.IndexAny(l, " \t")
		if i < 0 {
			i = len(l)
		}
		out, l = append(out, l[:i]), l[i:]
	}
	return out
}

var variable = regexp.MustCompile(`\$\{(\w+)\}`)

// expand puts in what Define gave. Of what is not known the word stays as it is, and names
// no file and no site.
func (a *apache) expand(args []string) []string {
	for i, w := range args {
		if strings.Contains(w, "${") {
			args[i] = variable.ReplaceAllStringFunc(w, func(v string) string {
				if x, ok := a.vars[v[2:len(v)-1]]; ok {
					return x
				}
				return v
			})
		}
	}
	return args
}

func (a *apache) line(args []string, deep int) {
	name := strings.ToLower(args[0])
	args = args[1:]
	if a.macro { // a form, filled in elsewhere
		a.macro = name != "</macro>"
		return
	}
	h := &a.main
	if a.in != nil {
		h = a.in
	}
	one := ""
	if len(args) > 0 {
		one = args[0]
	}
	switch name {
	case "<macro":
		a.macro = true
	case "<virtualhost":
		a.in = &host{}
		for _, x := range args {
			if x = strings.TrimSuffix(x, ">"); x != "" {
				a.in.addrs = append(a.in.addrs, x)
			}
		}
		a.hosts = append(a.hosts, a.in)
	case "</virtualhost>":
		a.in = nil
	case "serverroot":
		a.root = strings.ReplaceAll(one, `\`, "/")
	case "define":
		if len(args) > 1 {
			a.vars[one] = args[1]
		}
	case "listen":
		if addr, port, ok := hostPort(one); ok {
			a.listen = append(a.listen, listen{addr, port, len(args) > 1 && strings.EqualFold(args[1], "https")})
		}
	case "servername":
		// The name comes first of those of a site: it may be written with a scheme and a port.
		if i := strings.Index(one, "://"); i >= 0 {
			one = one[i+3:]
		}
		if i := strings.LastIndexByte(one, ':'); i >= 0 {
			one = one[:i]
		}
		h.names = append([]string{one}, h.names...)
	case "serveralias":
		h.names = append(h.names, args...)
	case "sslengine":
		h.tls = strings.EqualFold(one, "on") || strings.EqualFold(one, "optional")
	case "include", "includeoptional":
		if one == "" || strings.Contains(one, "$") {
			return
		}
		for _, f := range a.glob(under(a.root, one)) {
			a.include(f, deep+1)
		}
	}
}

// include reads a file, or all that is in a folder.
func (a *apache) include(name string, deep int) {
	if deep > mostDeep || !a.folder(name) {
		a.file(name, deep)
		return
	}
	for _, f := range a.glob(strings.TrimSuffix(name, "/") + "/*") {
		a.include(f, deep+1)
	}
}

func (a *apache) sites() []inventory.WebSite {
	taken := map[int]bool{} // ports that belong to a VirtualHost
	for _, h := range a.hosts {
		name := firstName(h.names)
		for _, x := range h.addrs {
			addr, port, ok := hostPort(x)
			if !ok {
				continue
			}
			on := a.listen
			if port != 0 { // else on all of them
				on = []listen{{addr: addr, port: port}}
				for _, l := range a.listen {
					if l.port == port && (addr == "" || l.addr == "" || l.addr == addr) {
						if on[0].tls = on[0].tls || l.tls; addr == "" {
							on[0].addr = l.addr
						}
					}
				}
			}
			for _, l := range on {
				taken[l.port] = true
				a.add(name, l.addr, l.port, h.tls || a.main.tls || l.tls || l.port == 443)
			}
		}
	}
	for _, l := range a.listen {
		if !taken[l.port] {
			a.add(firstName(a.main.names), l.addr, l.port, a.main.tls || l.tls || l.port == 443)
		}
	}
	return a.reader.sites()
}

// ApacheMain: where the settings of a running Apache may begin, the likeliest first, and
// its ServerRoot if its command line names one: as that line says, beside its program as
// when it was built there or came in a bundle, and where the packages have them.
func ApacheMain(cmdline, program string) (files []string, root string) {
	args := strings.FieldsFunc(cmdline, func(r rune) bool { return r == 0 || r == ' ' })
	root = strings.ReplaceAll(option(args, "-d"), `\`, "/")
	program = strings.ReplaceAll(program, `\`, "/")
	home := path.Dir(path.Dir(program))
	if f := option(args, "-f"); f != "" {
		if root != "" {
			home = root
		}
		return []string{under(home, strings.ReplaceAll(f, `\`, "/"))}, root
	}
	if root != "" {
		files = append(files, root+"/conf/httpd.conf", root+"/httpd.conf", root+"/apache2.conf")
	}
	return append(files, home+"/conf/httpd.conf", home+"/etc/httpd.conf",
		"/etc/httpd/conf/httpd.conf", "/etc/apache2/apache2.conf", "/etc/apache2/httpd.conf", "/etc/apache2/conf/httpd.conf"), root
}
