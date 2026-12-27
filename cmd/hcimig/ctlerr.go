package main

// What ctl says when a command cannot be run as it was typed: the error
// first, then what fits it, not all three hundred lines of the help.

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"regexp"
	"strings"
)

// ctlPart is what the help says about one command: its entries with the
// lines that belong to them; "" when there is no such command.
func ctlPart(cmd string) string {
	var b strings.Builder
	mine := false
	for _, l := range ctlEntries() {
		if names := entryNames(l); names != nil {
			mine = false
			for _, n := range names {
				mine = mine || n == cmd
			}
		}
		if mine {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// ctlEntries: the lines of the help between "Commands:" and what follows them.
func ctlEntries() []string {
	_, s, _ := strings.Cut(ctlHelp, "\nCommands:\n")
	s, _, _ = strings.Cut(s, "\n\n")
	return strings.Split(s, "\n")
}

// entryNames: the command an entry of the help is about ("jobs | sources |
// vms" are three); nil for a line that goes on with the entry before it.
func entryNames(l string) []string {
	if !strings.HasPrefix(l, "  ") || strings.HasPrefix(l, "   ") {
		return nil
	}
	f := strings.Fields(l)
	names := f[:1]
	for i := 1; i+1 < len(f) && f[i] == "|"; i += 2 {
		names = append(names, f[i+1])
	}
	return names
}

// noSuchCommand says that cmd is no command, and the one it was probably
// meant to be.
func noSuchCommand(cmd string) string {
	best, d := "", 1+len(cmd)/3
	for _, l := range ctlEntries() {
		for _, n := range entryNames(l) {
			if x := typos(cmd, n); x < d {
				best, d = n, x
			}
		}
	}
	s := "no such command: " + cmd + "."
	if best != "" {
		s += ` Did you mean "` + best + `"?`
	}
	return s + " All commands: hcimig ctl help"
}

// typos: how many letters have to be added, left out or changed to make b
// of a; the end of b that was not typed counts as one.
func typos(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		diag := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			x := diag
			if a[i-1] != b[j-1] {
				x++
			}
			diag = row[j]
			if y := row[j] + 1; y < x {
				x = y
			}
			if y := row[j-1] + 1; y < x {
				x = y
			}
			row[j] = x
		}
	}
	if len(a) > 2 && strings.HasPrefix(b, a) && row[len(b)] > 1 {
		return 1
	}
	return row[len(b)]
}

// flagHelp is what follows the message about a wrong flag of cmd, and what
// "ctl <cmd> -h" prints.
func flagHelp(cmd string) func() {
	return func() {
		p := ctlPart(cmd)
		if p == "" {
			fmt.Fprintln(os.Stderr, "hcimig: "+noSuchCommand(cmd))
			return
		}
		fmt.Fprint(os.Stderr, p)
	}
}

// givenOf is the first of these flags that was given: all commands read the same flags, and
// one that a command cannot pass on would be dropped without a word.
func givenOf(fs *flag.FlagSet, names ...string) string {
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	for _, n := range names {
		if given[n] {
			return n
		}
	}
	return ""
}

// alsoTakes: what a command takes beside the flags that its own part of the help names. A word
// without dashes is another command: its flags too, as the help says in words ("the flags of
// create"). The others are read and not told: older names, and a time limit for scripts.
var alsoTakes = map[string]string{
	"act":       "machines target --with-vm",
	"batch":     "create",
	"check":     "--timeout",
	"collector": "--timeout",
	"create":    "target --keep-source-running --shutdown-source",
	"jobs":      "machines",
	"list":      "create",
	"report":    "machines",
	"stop":      "--timeout",
}

var flagInHelp = regexp.MustCompile(`(?m)(?:^|[\s\[(|,'])--?([a-z][a-z-]*)`)

// flagsOf: the flags that cmd takes.
func flagsOf(cmd string) map[string]bool {
	out := map[string]bool{"json": true, "yes": true} // --yes where nothing has to be confirmed does no harm
	for _, m := range flagInHelp.FindAllStringSubmatch(ctlPart(cmd), -1) {
		out[m[1]] = true
	}
	for _, w := range strings.Fields(alsoTakes[cmd]) {
		if f := strings.TrimPrefix(w, "--"); f != w {
			out[f] = true
			continue
		}
		for f := range flagsOf(w) {
			out[f] = true
		}
	}
	return out
}

// foreignFlag is the first flag given that cmd does not take ("" for none). All commands share one set
// of flags, so the parser takes one that belongs to another command, and it was dropped without a word:
// "ctl times limit 80 --source X" set the limit for every copy there is.
func foreignFlag(fs *flag.FlagSet, cmd string) string {
	if ctlPart(cmd) == "" {
		return "" // no such command: that is said, with the one that was probably meant
	}
	takes, out := flagsOf(cmd), ""
	fs.Visit(func(f *flag.Flag) {
		if out == "" && !takes[f.Name] {
			out = "--" + f.Name
		}
	})
	return out
}

// noAnswer: when there was no connection to the manager, that is said with
// the address that was tried, not with the whole call.
func (c *ctl) noAnswer(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("no manager answers at %s (--manager, HCIMIG_MANAGER): %v", c.base, op.Err)
	}
	return err
}
