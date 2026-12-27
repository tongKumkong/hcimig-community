package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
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
		{base + "act settings --ids j1 --arg x --start-at now --yes", "hcimig: --arg: give a JSON object with what changes", 1, 1},
		{base + "act settings --ids j1 --start-at tonight --yes", `hcimig: --start-at: give the time as "2006-01-02 15:04" (local time), or now`, 1, 1},
		{base + "act settings --ids j1 --times 5 --yes", `hcimig: --times: "5": ` + timesForm, 1, 1},
		{base + "times full --wave w --site s", "hcimig: times: give one of --connection, --site, --destination, --wave and --job", 1, 1},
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

// A flag that a command does not take is refused (foreignFlag), so each one that it reads has to be
// among those it takes: named in its part of the help, or in alsoTakes. This reads ctlMain itself:
// which variable holds which flag, and which of them the part of each command looks at.
func TestCtlTakesEveryFlagThatItReads(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "ctl.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, d := range file.Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Name == "ctlMain" {
			body = f.Body
		}
	}
	// A variable, by its declaration (a case may have one of its own with the same name), and mf.x.
	type variable struct {
		is    *ast.Object
		field string
	}
	of := func(e ast.Expr) variable {
		switch e := e.(type) {
		case *ast.Ident:
			return variable{is: e.Obj}
		case *ast.SelectorExpr:
			if x, ok := e.X.(*ast.Ident); ok {
				return variable{x.Obj, e.Sel.Name}
			}
		}
		return variable{}
	}
	flagOf := map[variable][]string{} // also a function of ctlMain: the flags that it reads
	named := func(n string) (all []string) {
		for v, f := range flagOf {
			if v.is.Name == n && v.field == "" {
				all = f
			}
		}
		return all
	}
	declared := func(e ast.Expr) (flag string, into variable) {
		c, ok := e.(*ast.CallExpr)
		if !ok {
			return "", into
		}
		if f, ok := c.Fun.(*ast.SelectorExpr); !ok || of(f).is == nil || of(f).is.Name != "sub" {
			return "", into
		}
		for _, a := range c.Args {
			if u, ok := a.(*ast.UnaryExpr); ok && u.Op == token.AND {
				into = of(u.X)
			} else if l, ok := a.(*ast.BasicLit); ok && l.Kind == token.STRING && flag == "" {
				flag, _ = strconv.Unquote(l.Value)
			}
		}
		return flag, into
	}
	reads := func(n ast.Node) map[string]bool {
		out := map[string]bool{}
		ast.Inspect(n, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok {
				if v := of(e); v.is != nil {
					for _, f := range flagOf[v] {
						out[f] = true
					}
				}
				if _, ok := n.(*ast.SelectorExpr); ok { // mf.q is one flag, mf all of them
					return false
				}
			}
			return true
		})
		return out
	}
	var cases []*ast.CaseClause
	for _, st := range body.List {
		switch st := st.(type) {
		case *ast.ExprStmt:
			if f, into := declared(st.X); f != "" && into.is != nil {
				flagOf[into] = []string{f}
				if all := (variable{is: into.is}); all != into {
					flagOf[all] = append(flagOf[all], f)
				}
			}
		case *ast.AssignStmt:
			for i, r := range st.Rhs {
				if f, _ := declared(r); f != "" {
					flagOf[of(st.Lhs[i])] = []string{f}
				} else if _, ok := r.(*ast.FuncLit); ok {
					for f := range reads(r) {
						flagOf[of(st.Lhs[i])] = append(flagOf[of(st.Lhs[i])], f)
					}
				}
			}
		case *ast.SwitchStmt:
			if tag := of(st.Tag); tag.is != nil && tag.is.Name == "cmd" && len(st.Body.List) > len(cases) {
				cases = nil
				for _, c := range st.Body.List {
					cases = append(cases, c.(*ast.CaseClause))
				}
			}
		}
	}
	if filter, target := named("mf"), named("target"); len(flagOf) < 90 || len(cases) < 50 || len(filter) < 14 || len(target) < 7 {
		t.Fatalf("%d flags, %d of the filter, %d of a target and %d commands found in ctlMain", len(flagOf), len(filter), len(target), len(cases))
	}
	for _, c := range cases {
		var cmds []string
		takes := map[string]bool{}
		for _, e := range c.List {
			cmd, _ := strconv.Unquote(e.(*ast.BasicLit).Value)
			cmds = append(cmds, cmd)
			for f := range flagsOf(cmd) {
				takes[f] = true
			}
		}
		for f := range reads(&ast.BlockStmt{List: c.Body}) {
			if !takes[f] {
				t.Errorf("%s reads --%s, which its help does not name: a person who gives it is refused", strings.Join(cmds, ", "), f)
			}
		}
	}
}
