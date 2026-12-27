package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var (
	ctlShown  = regexp.MustCompile(`hcimig(?:-ctl(?:\.exe)?| ctl) +([a-z][a-z-]*)`)
	shownArg  = regexp.MustCompile(` '\{[^']*\}'| \\?"[^"]*\\?"`) // a value in quotes: --arg '{...}'
	shownEnds = regexp.MustCompile(`["';|]|\\n|\. |<| \(`)        // where the command ends
	shownFlag = regexp.MustCompile(`(?:^|\s)--?([a-z][a-z-]*)`)
)

// flagsShown: how many flags the commands in text have, and those that their command does not take.
func flagsShown(text string) (n int, wrong []string) {
	everywhere := map[string]bool{"manager": true, "token-file": true, "h": true, "help": true}
	at := ctlShown.FindAllStringSubmatchIndex(text, -1)
	for i, m := range at {
		cmd, rest := text[m[2]:m[3]], text[m[1]:]
		if i+1 < len(at) {
			rest = text[m[1]:at[i+1][0]]
		}
		if ctlPart(cmd) == "" {
			continue // a word of the sentence
		}
		if e := strings.IndexAny(rest, "`\n"); e >= 0 {
			rest = rest[:e]
		}
		rest = shownArg.ReplaceAllString(rest, " x")
		if at := shownEnds.FindStringIndex(rest); at != nil {
			rest = rest[:at[0]]
		}
		takes := flagsOf(cmd)
		for _, f := range shownFlag.FindAllStringSubmatch(rest, -1) {
			if n++; !takes[f[1]] && !everywhere[f[1]] {
				wrong = append(wrong, fmt.Sprintf("%s%s: --%s", cmd, rest, f[1]))
			}
		}
	}
	return n, wrong
}

// The commands that the guides, the console and the manager's own sentences show are taken as they
// stand there: people copy them. A flag that a command does not take is refused (foreignFlag).
func TestTheCommandsThatAreShownAreTaken(t *testing.T) {
	if n, w := flagsShown(`note: hcimig ctl times limit 80 --source db01 --yes; then hcimig ctl act settings --ids %s --arg '{"start_destination":true}' --yes` + "\\n\""); n != 5 || len(w) != 1 || !strings.HasSuffix(w[0], "--source") {
		t.Fatalf("the look itself: %d, %q", n, w)
	}
	all := 0
	for _, g := range []string{"../../README*.md", "../../docs/*.md", "../../internal/manager/*.go", "../../internal/manager/web/*.js", "../../internal/dest/*.go", "*.go"} {
		files, err := filepath.Glob(g)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if strings.HasSuffix(f, "_test.go") {
				continue
			}
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n, wrong := flagsShown(string(b))
			all += n
			for _, w := range wrong {
				t.Errorf("%s shows a command with a flag that it does not take: %s", filepath.Base(f), w)
			}
		}
	}
	if all < 400 {
		t.Errorf("only %d flags were found: the look for them is broken", all)
	}
}
