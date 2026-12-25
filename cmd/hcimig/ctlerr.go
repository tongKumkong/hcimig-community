package main

// What ctl says when a command cannot be run as it was typed: the error
// first, then what fits it, not all three hundred lines of the help.

import (
	"errors"
	"fmt"
	"net"
	"os"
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

// noAnswer: when there was no connection to the manager, that is said with
// the address that was tried, not with the whole call.
func (c *ctl) noAnswer(err error) error {
	var op *net.OpError
	if errors.As(err, &op) && op.Op == "dial" {
		return fmt.Errorf("no manager answers at %s (--manager, HCIMIG_MANAGER): %v", c.base, op.Err)
	}
	return err
}
