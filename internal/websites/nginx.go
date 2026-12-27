package websites

import (
	"path"
	"strings"

	"hcimig/internal/inventory"
)

// Nginx: the sites of an nginx, from the main file of its settings on.
func Nginx(main string, at Files) []inventory.WebSite {
	n := &nginx{reader: newReader(at), dir: path.Dir(strings.ReplaceAll(main, `\`, "/"))}
	n.file(main, "", nil, 0)
	return n.sites()
}

type nginx struct {
	reader
	dir string // from which its includes are named
}

// server is one block of that name.
type server struct {
	listen [][]string
	names  []string
	ssl    bool
}

// word is a word of the settings; mark: one of { } ; that stands for itself.
type word struct {
	text string
	mark bool
}

// words cuts the text as nginx does: a word ends at a space, at a ; or at a {, a comment
// begins where a word would, quotes hold together, and ${name} opens no block.
func words(s string) (out []word) {
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			i++
		case c == '#':
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case c == '{' || c == '}' || c == ';':
			out = append(out, word{string(c), true})
			i++
			if n := len(out); c == '{' && n > 1 && strings.HasSuffix(out[n-2].text, "_by_lua_block") {
				// A program in another language, up to its own end.
				for deep := 1; i < len(s) && deep > 0; i++ {
					if s[i] == '{' {
						deep++
					} else if s[i] == '}' {
						if deep--; deep == 0 {
							break
						}
					}
				}
			}
		case c == '"' || c == '\'':
			var b strings.Builder
			for i++; i < len(s) && s[i] != c; i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				}
				b.WriteByte(s[i])
			}
			i++
			out = append(out, word{b.String(), false})
		default:
			var b strings.Builder
			for ; i < len(s) && !strings.ContainsRune(" \t\r\n;{", rune(s[i])); i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
				} else if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
					for ; i < len(s) && s[i] != '}'; i++ {
						b.WriteByte(s[i])
					}
					if i == len(s) {
						break
					}
				}
				b.WriteByte(s[i])
			}
			out = append(out, word{b.String(), false})
		}
	}
	return out
}

func (n *nginx) file(name, in string, s *server, deep int) {
	if deep <= mostDeep {
		n.block(words(n.read(name)), 0, in, s, deep)
	}
}

// block goes through the words from i on up to the end of the block called in ("" is the
// file itself), and returns where that is.
func (n *nginx) block(w []word, i int, in string, s *server, deep int) int {
	var line []string
	for ; i < len(w); i++ {
		if !w[i].mark {
			line = append(line, w[i].text)
			continue
		}
		first := ""
		if len(line) > 0 {
			first = line[0]
		}
		switch w[i].text {
		case "}":
			return i
		case "{":
			switch {
			case in == "" && first == "http":
				i = n.block(w, i+1, "http", nil, deep)
			case in == "http" && first == "server":
				one := &server{}
				i = n.block(w, i+1, "server", one, deep)
				n.serves(one)
			default: // nothing in it says what a site is called
				i = n.block(w, i+1, "other", nil, deep)
			}
		case ";":
			switch {
			case first == "include" && len(line) > 1 && in != "other":
				for _, f := range n.glob(under(n.dir, line[1])) {
					n.file(f, in, s, deep+1)
				}
			case s == nil:
			case first == "listen" && len(line) > 1:
				s.listen = append(s.listen, line[1:])
			case first == "server_name":
				s.names = append(s.names, line[1:]...)
			case first == "ssl" && len(line) > 1:
				s.ssl = line[1] == "on"
			}
		}
		line = nil
	}
	return i
}

func (n *nginx) serves(s *server) {
	names := s.names
	for i, x := range names {
		if strings.HasPrefix(x, ".") { // the name itself and everything below it
			names[i] = x[1:]
		}
	}
	if len(s.listen) == 0 {
		s.listen = [][]string{{"80"}}
	}
	for _, l := range s.listen {
		addr, port, ok := hostPort(l[0])
		tls := s.ssl
		for _, o := range l[1:] {
			switch o {
			case "ssl":
				tls = true
			case "quic", "proxy_protocol": // not a connection of the usual kind
				ok = false
			}
		}
		if port == 0 {
			port = 80
		}
		if ok && !strings.HasPrefix(l[0], "unix:") {
			n.add(firstName(names), addr, port, tls)
		}
	}
}

// NginxMain: where the settings of a running nginx may begin, the likeliest first: as
// its command line says, beside its program as when it was built there, and where the
// packages have them. None for one of its processes that is not the first: they have the
// same settings.
func NginxMain(cmdline, program string) []string {
	args := strings.FieldsFunc(cmdline, func(r rune) bool { return r == 0 || r == ' ' })
	if len(args) > 1 && strings.HasSuffix(args[0], ":") { // "nginx: master process /usr/sbin/nginx -g daemon on;"
		if args[1] != "master" {
			return nil
		}
		args = args[1:]
	}
	program = strings.ReplaceAll(program, `\`, "/")
	prefix := path.Dir(program)
	if path.Base(prefix) == "sbin" || path.Base(prefix) == "bin" {
		prefix = path.Dir(prefix)
	}
	if p := option(args, "-p"); p != "" {
		prefix = p
	}
	if c := option(args, "-c"); c != "" {
		return []string{under(prefix, c)}
	}
	return []string{under(prefix, "conf/nginx.conf"), "/etc/nginx/nginx.conf"}
}

// option: what follows that option of a command line, "" when it is not there.
func option(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return strings.Trim(args[i+1], `"`)
		}
		if strings.HasPrefix(a, name) && len(a) > len(name) && (absolute(a[len(name):]) || a[len(name)] == '"') {
			return strings.Trim(a[len(name):], `"`)
		}
	}
	return ""
}
