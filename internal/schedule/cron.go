// Package schedule reads when a system starts something by itself: a cron table, a timer of systemd,
// a scheduled task of Windows. The files are read, the commands in them are not run, and of a
// command only the name of its program is taken: the rest of it can hold a password.
package schedule

import (
	"path"
	"regexp"
	"strconv"
	"strings"

	"hcimig/internal/inventory"
)

// Line is one job of a cron table.
type Line struct {
	Times   inventory.JobTimes
	Command string
}

var (
	cronSets = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.*)$`)
	cronAt   = map[string]string{"@yearly": "0 0 1 1 *", "@annually": "0 0 1 1 *", "@monthly": "0 0 1 * *", "@weekly": "0 0 * * 0",
		"@daily": "0 0 * * *", "@midnight": "0 0 * * *", "@hourly": "0 * * * *"}
	months = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	days   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

// Table reads a cron table. users: one of the system's, with a user's name before each command.
func Table(text string, users bool) (out []Line) {
	zone := ""
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l == "" || l[0] == '#' {
			continue
		}
		if m := cronSets.FindStringSubmatch(l); m != nil {
			if m[1] == "CRON_TZ" { // the lines after it go by another clock
				zone = strings.Trim(m[2], `"' `)
			}
			continue
		}
		l = strings.TrimPrefix(l, "-") // SUSE: do not log it
		at, rest := cutWords(l, 1)
		if as := cronAt[at]; as != "" {
			at = as
		} else if at[0] == '@' {
			continue // at the start of the system
		} else {
			at, rest = cutWords(l, 5)
		}
		if users {
			_, rest = cutWords(rest, 1)
		}
		if t, ok := cronTimes(strings.Fields(at)); ok && rest != "" {
			t.Zone = zone
			out = append(out, Line{t, rest})
		}
	}
	return out
}

// cutWords: the first n words of s, and what follows them.
func cutWords(s string, n int) (words, rest string) {
	s = strings.TrimSpace(s)
	i := 0
	for ; n > 0 && i < len(s); n-- {
		for i < len(s) && s[i] != ' ' && s[i] != '\t' {
			i++
		}
		for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
			i++
		}
	}
	return strings.TrimSpace(s[:i]), s[i:]
}

func cronTimes(f []string) (t inventory.JobTimes, ok bool) {
	if len(f) != 5 {
		return t, false
	}
	min, ok1 := cronField(f[0], 0, 59, nil)
	hour, ok2 := cronField(f[1], 0, 23, nil)
	date, ok3 := cronField(f[2], 1, 31, nil)
	month, ok4 := cronField(f[3], 1, 12, months)
	day, ok5 := cronField(f[4], 0, 7, days)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 {
		return t, false
	}
	for _, h := range hour {
		for _, m := range min {
			t.At = append(t.At, h*60+m)
		}
	}
	t.Many()
	if len(date) < 31 {
		t.Dates = date
	}
	if len(month) < 12 {
		t.Months = month
	}
	seen := [7]bool{}
	for _, d := range day {
		seen[d%7] = true
	}
	for i, yes := range seen {
		if yes {
			t.Days = append(t.Days, days[i])
		}
	}
	if len(t.Days) == 7 {
		t.Days = nil
	}
	// With both given, one is enough, unless one of them begins with a star.
	t.Either = f[2][0] != '*' && f[4][0] != '*'
	return t, true
}

// cronField: the values that one of the five names, from lo to hi.
func cronField(s string, lo, hi int, names []string) (out []int, ok bool) {
	value := func(s string) (int, bool) {
		for i, n := range names {
			if strings.EqualFold(s, n) {
				return i + lo, true
			}
		}
		n, err := strconv.Atoi(s)
		return n, err == nil && n >= lo && n <= hi
	}
	for _, part := range strings.Split(s, ",") {
		span, by, stepped := strings.Cut(part, "/")
		step, from, to := 1, lo, hi
		if stepped {
			n, err := strconv.Atoi(by)
			if step = n; err != nil || n < 1 {
				return nil, false
			}
		}
		if span != "*" {
			a, b, isSpan := strings.Cut(strings.Replace(span, "~", "-", 1), "-") // "~": at random between them
			if from, ok = value(a); !ok {
				return nil, false
			}
			if isSpan {
				if to, ok = value(b); !ok || to < from {
					return nil, false
				}
				if strings.Contains(span, "~") {
					to = from
				}
			} else if !stepped {
				to = from
			}
		}
		if hi == 7 && span == "*" {
			to = 6 // (7 is Sunday again)
		}
		for v := from; v <= to; v += step {
			out = append(out, v)
		}
	}
	return out, true
}

// systemDirs: what lies there came with the system and its packages.
var systemDirs = []string{"/usr/", "/bin/", "/sbin/", "/lib/", "/lib32/", "/lib64/", "/dev/", "/run/", "/proc/", "/sys/", "/var/run/", "/var/lock/", "/etc/cron."}

// ofSystem: a path below one of them. (/usr/local, and the folder of SAP's programs, are not the system's.)
func ofSystem(p string) bool {
	if strings.HasPrefix(p, "/usr/local/") || strings.HasPrefix(p, "/usr/sap/") {
		return false
	}
	for _, d := range systemDirs {
		if strings.HasPrefix(p, d) {
			return true
		}
	}
	return false
}

// Housekeeping: does this command of a table in /etc belong to the system itself? It runs the
// scripts of a folder (run-parts), or works with files of the system alone, by a program from one
// of the places where packages put those that nobody calls by hand.
func Housekeeping(command string) bool {
	own, system := false, false
	for _, c := range commands(command) {
		for _, w := range c {
			switch base := path.Base(w); {
			case base == "run-parts" || base == "run-crons" || base == "anacron":
				return true
			case base == "reboot" || base == "shutdown" || base == "poweroff":
				own = true // somebody ordered that
			case !strings.HasPrefix(w, "/") || strings.HasPrefix(w, "/dev/") || strings.HasPrefix(w, "/run/") || runners[base] != nil || quiet[base]:
			case !ofSystem(w) || strings.HasPrefix(w, "/usr/bin/") || strings.HasPrefix(w, "/bin/"):
				own = true
			default:
				system = true
			}
		}
	}
	return system && !own
}

// commands: those of a line for the shell, each as its words: without quotes, without where the
// output goes and without what other commands put in.
func commands(line string) (out [][]string) {
	line = strings.ReplaceAll(line, `\%`, "\x01")
	line, _, _ = strings.Cut(line, "%") // cron: what follows is its input
	line = strings.ReplaceAll(line, "\x01", "%")
	var words []string
	var word []byte
	in, moved := false, false // within a word; this word is a file for the output
	end := func() {
		if in && !moved {
			words = append(words, string(word))
		}
		moved = moved && !in
		word, in = nil, false
	}
	next := func() {
		if end(); len(words) > 0 {
			out = append(out, words)
		}
		words, moved = nil, false
	}
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ' || c == '\t':
			end()
		case strings.IndexByte("\n;|&()", c) >= 0:
			next()
		case c == '>' || c == '<':
			if strings.Trim(string(word), "0123456789") == "" { // "2>"
				word, in = nil, false
			}
			for end(); i+1 < len(line) && strings.IndexByte("<>&|", line[i+1]) >= 0; i++ {
			}
			moved = true
		case c == '\'' || c == '`' || c == '"':
			in = true
			for i++; i < len(line) && line[i] != c; i++ {
				if c == '"' && line[i] == '\\' && i+1 < len(line) {
					i++
				}
				if c != '`' {
					word = append(word, line[i])
				}
			}
		case c == '$' && strings.HasPrefix(line[i:], "$("):
			in = true
			deep := 0
			for i++; i < len(line); i++ {
				if line[i] == '(' {
					deep++
				} else if line[i] == ')' {
					if deep--; deep == 0 {
						break
					}
				}
			}
		default:
			if c == '\\' && i+1 < len(line) {
				i++
			}
			word, in = append(word, line[i]), true
		}
	}
	next()
	return out
}

// runner is a program that runs another one, which stands after its options.
type runner struct {
	valued string // the letters of its options that have a word of their own after them
	before int    // so many words more come before the other program
	code   string // after one of these options the command stands as one word
	script bool   // it runs a file in its own language
}

var (
	shell   = &runner{valued: "oO", code: "c", script: true}
	runners = map[string]*runner{"sh": shell, "bash": shell, "dash": shell, "ksh": shell, "zsh": shell, "csh": shell, "tcsh": shell,
		"nice": {valued: "n"}, "ionice": {valued: "cnpPu"}, "chrt": {valued: "pTPD", before: 1}, "timeout": {valued: "ks", before: 1}, "flock": {valued: "wE", before: 1, code: "c"},
		"sudo": {valued: "ughpCrtTUD"}, "su": {valued: "sgGwT", before: 1, code: "c"}, "runuser": {valued: "ugGsw", before: 1, code: "c"}, "env": {valued: "uCS"}, "time": {valued: "fo"},
		"nohup": {}, "setsid": {}, "exec": {valued: "a"}, "command": {}, "chronic": {}, "stdbuf": {valued: "ioe"}, "systemd-cat": {valued: "tp"},
		"php": {valued: "dcz", script: true}, "python": {valued: "WX", script: true}, "perl": {script: true}, "ruby": {script: true}, "node": {valued: "r", script: true},
		"java": {script: true}, "Rscript": {script: true}}
	// inline: options after which a program of the language itself stands, and no file.
	inline = map[string]string{"php": "rBR", "python": "c", "perl": "eE", "ruby": "e", "node": "ep", "Rscript": "e"}
	// quiet: commands that do no work of their own, and whose words are no programs.
	quiet = set("cd . source echo printf date test [ [[ export set unset umask ulimit sleep true false : exit logger wait trap read mkdir touch")
	// parts of the shell's language: a command comes after them.
	parts = set("if then elif else fi while until do done ! { } time")
	sets  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	since = regexp.MustCompile(`[0-9.]+$`)
)

func set(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// NameOf: what a command is called by: its first program, or the script that this one runs. "": it
// cannot be told. Only a word that stands where a program does is taken, never an argument: that
// could be a password.
func NameOf(command string) string { return nameOf(command, 0) }

func nameOf(command string, deep int) string {
	for _, c := range commands(command) {
		if n := nameIn(c, deep); n != "" {
			return n
		}
	}
	return ""
}

func nameIn(w []string, deep int) string {
	for len(w) > 0 && (sets.MatchString(w[0]) || parts[w[0]]) {
		w = w[1:]
	}
	if len(w) == 0 || deep > 5 {
		return ""
	}
	base := path.Base(w[0])
	if quiet[w[0]] || quiet[base] && ofSystem(w[0]) {
		return ""
	}
	name := base
	if t := since.ReplaceAllString(base, ""); runners[base] == nil && runners[t] != nil && runners[t].script { // python3.11
		name = t
	}
	r := runners[name]
	switch {
	case r == nil && strings.ContainsAny(base, "$*?~"):
		return "" // the shell puts it together
	case r == nil:
		return base
	}
	before := r.before
	for w = w[1:]; len(w) > 0; w = w[1:] {
		o := w[0]
		switch {
		case o == "--" || o == "-" || strings.HasPrefix(o, "--"):
		case name == "python" && o == "-m":
			if len(w) > 1 {
				return path.Base(w[1])
			}
		case name == "java" && (o == "-cp" || o == "-classpath"):
			w = w[1:]
		case name == "java" && o[0] == '-':
		case o[0] == '-' && r.code != "" && strings.HasSuffix(o, r.code):
			if len(w) > 1 {
				return nameOf(w[1], deep+1)
			}
		case o[0] == '-' && inline[name] != "" && strings.IndexByte(inline[name], o[len(o)-1]) >= 0:
			return base
		case o[0] == '-' && len(o) == 2 && strings.IndexByte(r.valued, o[1]) >= 0:
			if name == "runuser" && o == "-u" {
				before = 0
			}
			if w = w[1:]; len(w) == 0 {
				return ""
			}
		case o[0] == '-' || o[0] == '+':
		case before > 0:
			before--
		case r.script:
			return path.Base(o)
		default:
			return nameIn(w, deep+1)
		}
	}
	if r.script && r != shell {
		return base
	}
	return ""
}
