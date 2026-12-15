// Package align32 holds one check of the whole code: on a 32-bit system a
// 64-bit counter changed with sync/atomic must lie on an 8-byte boundary, or
// the program stops there ("unaligned 64-bit atomic operation"). The
// compiler does not say so, go vet neither, and every 64-bit test passes:
// the lab, 2026-12-15, Ubuntu 14.04 i386: the agent stopped at its first
// line of log on every 32-bit Linux.
package align32

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// helpers take the address of a counter and hand it to sync/atomic.
var helpers = map[string]bool{"hcimig/internal/transfer.add": true, "hcimig/internal/transfer.get": true}

func TestCountersAlignedOn32Bit(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, goos := range []string{"linux", "windows"} {
		// The compiler's own description of every package, for this system.
		cmd := exec.Command("go", "list", "-export", "-deps", "-f", "{{.ImportPath}}|{{.Export}}|{{.Dir}}|{{join .GoFiles \",\"}}", "./cmd/...", "./internal/...")
		cmd.Dir, cmd.Stderr = root, os.Stderr
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=386", "CGO_ENABLED=0")
		list, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s/386: %v", goos, err)
		}
		export := map[string]string{}
		var pkgs [][]string
		for _, l := range strings.Split(strings.TrimSpace(string(list)), "\n") {
			f := strings.Split(l, "|")
			export[f[0]] = f[1]
			if strings.HasPrefix(f[0], "hcimig/") && f[3] != "" {
				pkgs = append(pkgs, f)
			}
		}
		fset := token.NewFileSet()
		imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(export[path]) })
		sizes := types.SizesFor("gc", "386")
		for _, pkg := range pkgs {
			var files []*ast.File
			for _, f := range strings.Split(pkg[3], ",") {
				a, err := parser.ParseFile(fset, filepath.Join(pkg[2], f), nil, 0)
				if err != nil {
					t.Fatal(err)
				}
				files = append(files, a)
			}
			info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
			conf := types.Config{Importer: imp, Sizes: sizes, Error: func(err error) { t.Errorf("%s: %v", goos, err) }}
			conf.Check(pkg[0], fset, files, info)
			for _, f := range files {
				ast.Inspect(f, func(n ast.Node) bool {
					c, ok := n.(*ast.CallExpr)
					if !ok || len(c.Args) == 0 {
						return true
					}
					var fn types.Object
					switch x := c.Fun.(type) {
					case *ast.SelectorExpr:
						fn = info.Uses[x.Sel]
					case *ast.Ident:
						fn = info.Uses[x]
					}
					if fn == nil || fn.Pkg() == nil {
						return true
					}
					atomic64 := fn.Pkg().Path() == "sync/atomic" && strings.HasSuffix(fn.Name(), "nt64")
					if !atomic64 && !helpers[fn.Pkg().Path()+"."+fn.Name()] {
						return true
					}
					u, ok := c.Args[0].(*ast.UnaryExpr)
					if !ok || u.Op != token.AND {
						return true
					}
					found++
					off, ok := offset(u.X, info, sizes)
					if !ok {
						t.Errorf("%s/386: %s: this check cannot tell where the counter lies", goos, fset.Position(u.Pos()))
					} else if off%8 != 0 {
						t.Errorf("%s/386: %s: the 64-bit counter lies %d bytes into its allocation: put it behind a field of type [0]atomic.Int64, or make it an atomic.Int64", goos, fset.Position(u.Pos()), off)
					}
					return true
				})
			}
		}
	}
	if found < 50 {
		t.Errorf("only %d counters looked at: the check no longer finds them", found)
	}
}

// offset: how far x lies from the start of the memory it was allocated
// with. A variable, and what a pointer points at, starts at a boundary.
func offset(x ast.Expr, info *types.Info, sizes types.Sizes) (int64, bool) {
	switch e := x.(type) {
	case *ast.ParenExpr:
		return offset(e.X, info, sizes)
	case *ast.Ident, *ast.StarExpr:
		return 0, true
	case *ast.SelectorExpr:
		s := info.Selections[e]
		if s == nil {
			return 0, true // a variable of another package
		}
		base, typ := int64(0), s.Recv()
		if p, ok := typ.Underlying().(*types.Pointer); ok {
			typ = p.Elem()
		} else if b, ok := offset(e.X, info, sizes); ok {
			base = b
		} else {
			return 0, false
		}
		for i, idx := range s.Index() {
			st, ok := typ.Underlying().(*types.Struct)
			if !ok {
				return 0, false
			}
			fields := make([]*types.Var, st.NumFields())
			for k := range fields {
				fields[k] = st.Field(k)
			}
			base += sizes.Offsetsof(fields)[idx]
			typ = st.Field(idx).Type()
			if p, ok := typ.Underlying().(*types.Pointer); ok && i < len(s.Index())-1 {
				base, typ = 0, p.Elem()
			}
		}
		return base, true
	}
	return 0, false
}
