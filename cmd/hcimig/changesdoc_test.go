package main

// docs/changes.md (and docs/changes.th.md) list every change hcimig makes,
// for the operating-system and application teams who audit a migration.
// This test keeps them in step with the code: it reads the names, paths,
// step ids, choices and actions from the source files themselves and
// fails when one of them is not in both documents.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const changesRoot = "../.."

var changesDocs = []string{"docs/changes.md", "docs/changes.th.md"}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(changesRoot, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("reading %s: %v", rel, err)
	}
	return string(b)
}

func parseRepoGo(t *testing.T, fset *token.FileSet, rel string) *ast.File {
	t.Helper()
	f, err := parser.ParseFile(fset, filepath.Join(changesRoot, filepath.FromSlash(rel)), nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", rel, err)
	}
	return f
}

// goFiles: the non-test Go files of a directory, relative to the repo root.
func goFiles(t *testing.T, dir string) []string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(changesRoot, filepath.FromSlash(dir), "*.go"))
	if err != nil || len(m) == 0 {
		t.Fatalf("no Go files in %s: %v", dir, err)
	}
	var out []string
	for _, p := range m {
		if !strings.HasSuffix(p, "_test.go") {
			out = append(out, dir+"/"+filepath.Base(p))
		}
	}
	return out
}

func strLit(e ast.Expr) (string, bool) {
	if b, ok := e.(*ast.BasicLit); ok && b.Kind == token.STRING {
		s, err := strconv.Unquote(b.Value)
		return s, err == nil
	}
	return "", false
}

func findFunc(f *ast.File, name, recv string) *ast.FuncDecl {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Name.Name != name {
			continue
		}
		got := ""
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			if st, ok := fd.Recv.List[0].Type.(*ast.StarExpr); ok {
				if id, ok := st.X.(*ast.Ident); ok {
					got = id.Name
				}
			}
		}
		if got == recv {
			return fd
		}
	}
	return nil
}

// serviceItems: the service name and every path servicePaths returns, on
// both systems (Windows paths written with their environment variable).
func serviceItems(t *testing.T) []string {
	fset := token.NewFileSet()
	f := parseRepoGo(t, fset, "cmd/hcimig/service.go")
	consts := map[string]string{}
	ast.Inspect(f, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok {
			for i, id := range vs.Names {
				if i < len(vs.Values) {
					if s, ok := strLit(vs.Values[i]); ok {
						consts[id.Name] = s
					}
				}
			}
		}
		return true
	})
	name := consts["serviceName"]
	if name == "" {
		t.Fatal("service.go: no const serviceName")
	}
	fd := findFunc(f, "servicePaths", "")
	if fd == nil {
		t.Fatal("service.go: no func servicePaths")
	}
	env := map[string]string{} // variable -> environment variable it is read from
	ast.Inspect(fd, func(n ast.Node) bool {
		as, ok := n.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != len(as.Rhs) {
			return true
		}
		for i, r := range as.Rhs {
			c, ok := r.(*ast.CallExpr)
			if !ok || len(c.Args) != 1 {
				continue
			}
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Getenv" {
				if v, ok := strLit(c.Args[0]); ok {
					if id, ok := as.Lhs[i].(*ast.Ident); ok {
						env[id.Name] = v
					}
				}
			}
		}
		return true
	})
	var eval func(e ast.Expr) (string, bool)
	eval = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			return strLit(x)
		case *ast.Ident:
			if v, ok := env[x.Name]; ok {
				return "%" + v + "%", true
			}
			v, ok := consts[x.Name]
			return v, ok
		case *ast.BinaryExpr:
			a, ok1 := eval(x.X)
			b, ok2 := eval(x.Y)
			return a + b, ok1 && ok2 && x.Op == token.ADD
		case *ast.CallExpr:
			// filepath.Join(%Var%, "a", "b"): a Windows path.
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Join" {
				var parts []string
				for _, a := range x.Args {
					s, ok := eval(a)
					if !ok {
						return "", false
					}
					parts = append(parts, s)
				}
				return strings.Join(parts, `\`), true
			}
		}
		return "", false
	}
	items := []string{name}
	ast.Inspect(fd, func(n ast.Node) bool {
		kv, ok := n.(*ast.KeyValueExpr)
		if !ok {
			return true
		}
		s, ok := eval(kv.Value)
		if !ok {
			t.Fatalf("service.go servicePaths: cannot read the value of %v", kv.Key)
		}
		items = append(items, s)
		return true
	})
	items = append(items, "/"+suseRC) // servicePaths asks rcFile
	if len(items) < 8 {
		t.Fatalf("service.go servicePaths: found only %v", items)
	}
	return items
}

// finalizeItems: every step finalize.sh reports, and the finalize.* ids
// the receiver and the manager add.
func finalizeItems(t *testing.T) []string {
	sh := readRepoFile(t, "bootimg/rootfs/usr/lib/hcimig/finalize.sh")
	re := regexp.MustCompile(`(?:^|[\s;&|({])(?:mark|fact) ([a-z][a-z0-9-]*)\s`)
	seen := map[string]bool{}
	for _, l := range strings.Split(sh, "\n") {
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		for _, m := range re.FindAllStringSubmatch(l, -1) {
			seen["finalize."+m[1]] = true
		}
	}
	if len(seen) < 10 {
		t.Fatalf("finalize.sh: found only %d steps", len(seen))
	}
	lit := regexp.MustCompile(`"(finalize\.[a-z][a-z-]*)"`)
	for _, dir := range []string{"internal/manager", "internal/receiver"} {
		for _, p := range goFiles(t, dir) {
			for _, m := range lit.FindAllStringSubmatch(readRepoFile(t, p), -1) {
				seen[m[1]] = true
			}
		}
	}
	return keys(seen)
}

var stepID = regexp.MustCompile(`^[a-z][a-z-]*\.[a-z][a-z-]*$`)

// cutoverItems: every cutover.* and cleanup.* id the manager emits, and
// every step id named in the functions that run the cutover.
func cutoverItems(t *testing.T) []string {
	seen := map[string]bool{}
	lit := regexp.MustCompile(`"((?:cutover|cleanup)\.[a-z][a-z-]*)"`)
	fset := token.NewFileSet()
	funcs := map[string]bool{"startCutover": true, "startCutoverPass": true, "passDone": true, "switchDestination": true,
		"sourceOff": true, "startDestination": true, "startUninstall": true, "startAnyway": true, "handOverFailed": true}
	found := map[string]bool{}
	for _, p := range goFiles(t, "internal/manager") {
		for _, m := range lit.FindAllStringSubmatch(readRepoFile(t, p), -1) {
			seen[m[1]] = true
		}
		f := parseRepoGo(t, fset, p)
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || !funcs[fd.Name.Name] || fd.Body == nil {
				continue
			}
			found[fd.Name.Name] = true
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				c, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := c.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch sel.Sel.Name {
				case "logStep", "Step", "Skipped", "Failed", "failStep", "Event":
				default:
					return true
				}
				for _, a := range c.Args {
					if s, ok := strLit(a); ok && stepID.MatchString(s) {
						seen[s] = true
					}
				}
				return true
			})
		}
	}
	for fn := range funcs {
		if !found[fn] {
			t.Fatalf("internal/manager: no func %s (rename it in this test too)", fn)
		}
	}
	return keys(seen)
}

// caseLabels: the string case labels of the switches on the variable tag
// in fd (not the nested switches on other variables).
func caseLabels(fd *ast.FuncDecl, tag string) []string {
	var out []string
	ast.Inspect(fd, func(n ast.Node) bool {
		sw, ok := n.(*ast.SwitchStmt)
		if !ok {
			return true
		}
		if id, ok := sw.Tag.(*ast.Ident); !ok || id.Name != tag {
			return true
		}
		for _, s := range sw.Body.List {
			for _, e := range s.(*ast.CaseClause).List {
				if v, ok := strLit(e); ok && v != "" {
					out = append(out, v)
				}
			}
		}
		return true
	})
	return out
}

// choiceAndActionItems: the source-at-cutover choices, every job action,
// every action for several machines, and the change-record modes.
func choiceAndActionItems(t *testing.T) []string {
	fset := token.NewFileSet()
	mf := parseRepoGo(t, fset, "internal/manager/manager.go")
	seen := map[string]bool{}
	sa := findFunc(mf, "setAfter", "Job")
	if sa == nil {
		t.Fatal("manager.go: no func (*Job) setAfter")
	}
	choices := caseLabels(sa, "v")
	if len(choices) < 3 {
		t.Fatalf("setAfter: found only %v", choices)
	}
	act := findFunc(mf, "Action", "Manager")
	if act == nil {
		t.Fatal("manager.go: no func (*Manager) Action")
	}
	actions := caseLabels(act, "action")
	if len(actions) < 20 {
		t.Fatalf("Action: found only %v", actions)
	}
	af := parseRepoGo(t, fset, "internal/manager/act.go")
	bulk := 0
	ast.Inspect(af, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "actActions" || len(vs.Values) != 1 {
			return true
		}
		for _, e := range vs.Values[0].(*ast.CompositeLit).Elts {
			if k, ok := strLit(e.(*ast.KeyValueExpr).Key); ok {
				seen[k] = true
				bulk++
			}
		}
		return false
	})
	if bulk == 0 {
		t.Fatal("act.go: no actActions")
	}
	tf := parseRepoGo(t, fset, "internal/manager/trust.go")
	modes := 0
	ast.Inspect(tf, func(n ast.Node) bool {
		vs, ok := n.(*ast.ValueSpec)
		if !ok {
			return true
		}
		for i, id := range vs.Names {
			if strings.HasPrefix(id.Name, "Record") && i < len(vs.Values) {
				if v, ok := strLit(vs.Values[i]); ok {
					seen[v] = true
					modes++
				}
			}
		}
		return true
	})
	if modes < 3 {
		t.Fatal("trust.go: no Record* modes")
	}
	for _, s := range append(choices, actions...) {
		seen[s] = true
	}
	return keys(seen)
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestChangesDocCoversTheCode(t *testing.T) {
	groups := []struct {
		what  string
		items []string
	}{
		{"service name or path (cmd/hcimig/service.go)", serviceItems(t)},
		{"guest adaptation step (finalize.sh)", finalizeItems(t)},
		{"cutover or cleanup step (internal/manager)", cutoverItems(t)},
		{"source-at-cutover choice, job action or change-record mode (internal/manager)", choiceAndActionItems(t)},
	}
	for _, doc := range changesDocs {
		text := readRepoFile(t, doc)
		for _, g := range groups {
			for _, it := range g.items {
				if !strings.Contains(text, "`"+it+"`") {
					t.Errorf("%s does not name the %s `%s`: update docs/changes.md and docs/changes.th.md (both languages) to say what it is, when it happens and how to undo it", doc, g.what, it)
				}
			}
		}
	}
}
