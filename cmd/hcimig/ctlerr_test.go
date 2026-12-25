package main

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestNoSuchCommand(t *testing.T) {
	for typed, meant := range map[string]string{"machin": "machines", "cutver": "cutover", "job1": "jobs", "statsu": "status", "app-groups": "app-group", "prov": "provision", "xyzzy": "", "reboot": "boot"} {
		want := "no such command: " + typed + "."
		if meant != "" {
			want += ` Did you mean "` + meant + `"?`
		}
		if got := noSuchCommand(typed); got != want+" All commands: hcimig ctl help" {
			t.Errorf("%s", got)
		}
	}
}

// Every command that ctl runs has its part of the help: a wrong flag, and
// "ctl <command> -h", print that part.
func TestEveryCommandHasItsHelp(t *testing.T) {
	src, err := os.ReadFile("ctl.go")
	if err != nil {
		t.Fatal(err)
	}
	_, s, _ := strings.Cut(string(src), "\nfunc ctlMain(")
	s, _, _ = strings.Cut(s, "\n}\n")
	n := 0
	for _, l := range regexp.MustCompile(`(?m)^	case ((?:"[a-z-]+"(?:, )?)+):$`).FindAllStringSubmatch(s, -1) {
		for _, c := range strings.Split(l[1], ", ") {
			n++
			if ctlPart(strings.Trim(c, `"`)) == "" {
				t.Errorf("the help has nothing about %s", c)
			}
		}
	}
	if n < 40 {
		t.Fatalf("%d commands found in ctl.go", n)
	}
	p := ctlPart("machines")
	if !strings.HasPrefix(p, "  machines [--q TEXT]") || !strings.Contains(p, "--cause K") || strings.Contains(p, "\n  act ") {
		t.Fatalf("the part about machines:\n%s", p)
	}
	if p := ctlPart("sources"); !strings.HasPrefix(p, "  jobs | sources | vms") {
		t.Fatalf("the part about sources:\n%s", p)
	}
}

// What a person or a script gets back for a command that cannot be run: the
// error in the first line, little after it, and exit status 2 (1 when the
// manager does not answer).
func TestCtlSaysWhatIsWrong(t *testing.T) {
	if a := os.Getenv("HCIMIG_TEST_CTL"); a != "" {
		ctlMain(strings.Split(a, " "))
		return
	}
	tok := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tok, []byte("t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := "--manager https://127.0.0.1:1 --token-file " + tok + " "
	for _, c := range []struct {
		args, first string
		code, lines int
	}{
		{base + "machin", `hcimig: no such command: machin. Did you mean "machines"? All commands: hcimig ctl help`, 2, 1},
		{base + "machines --grup problem", "flag provided but not defined: -grup", 2, 8},
		{base + "hooks --wav x", "flag provided but not defined: -wav", 2, 20},
		{"--managr x machines", "flag provided but not defined: -managr", 2, 12},
		{base + "machines", "hcimig: no manager answers at https://127.0.0.1:1 (--manager, HCIMIG_MANAGER): connect: connection refused", 1, 1},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestCtlSaysWhatIsWrong$")
		cmd.Env = append(os.Environ(), "HCIMIG_TEST_CTL="+c.args)
		var out strings.Builder
		cmd.Stderr = &out
		err := cmd.Run()
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != c.code {
			t.Errorf("%s: %v, want exit status %d", c.args, err, c.code)
		}
		ls := strings.Split(strings.TrimSpace(out.String()), "\n")
		if ls[0] != c.first || len(ls) > c.lines {
			t.Errorf("%s: %d lines\n%s", c.args, len(ls), out.String())
		}
	}
}

func TestNoAnswerKeepsOtherErrors(t *testing.T) {
	c := &ctl{base: "https://192.0.2.1:8443"}
	if err := c.noAnswer(http.ErrHandlerTimeout); err != http.ErrHandlerTimeout {
		t.Fatal(err)
	}
}
