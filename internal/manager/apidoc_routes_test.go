package manager

// docs/api.md and docs/api-reference.md stay whole: every route the manager registers is named in
// it, and every "### METHOD /path" entry of it names a path a registered
// route serves. The routes are read from the source (mux.HandleFunc /
// mux.Handle calls in this package), so a route added anywhere here is
// seen without a list to keep.

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

type docRoute struct {
	pattern string
	where   string // file:line
}

var routeCall = regexp.MustCompile(`\bmux\.Handle(?:Func)?\("([^"]+)"`)

// registeredRoutes: every pattern registered on a mux in the non-test
// files of this package (the admin listener and the public one).
func registeredRoutes(t *testing.T) []docRoute {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	var out []docRoute
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			for _, m := range routeCall.FindAllStringSubmatch(line, -1) {
				if !seen[m[1]] {
					seen[m[1]] = true
					out = append(out, docRoute{pattern: m[1], where: fmt.Sprintf("internal/manager/%s:%d", f, i+1)})
				}
			}
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].pattern < out[b].pattern })
	if len(out) < 50 {
		t.Fatalf("found only %d routes in the source: has the way routes are registered changed (mux.HandleFunc(\"/path\", ...))? Update routeCall in this test", len(out))
	}
	return out
}

// named: the document names a pattern. "/api/jobs" must stand alone (not
// only as the start of "/api/jobs/batch"); "/api/jobs/" is named by any
// path under it ("/api/jobs/{id}"); "/" by "`/`".
func named(doc, p string) bool {
	if p == "/" {
		return strings.Contains(doc, "`/`")
	}
	if strings.HasSuffix(p, "/") {
		return strings.Contains(doc, p)
	}
	for i := 0; ; {
		k := strings.Index(doc[i:], p)
		if k < 0 {
			return false
		}
		end := i + k + len(p)
		if end == len(doc) {
			return true
		}
		c := doc[end]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '/' || c == '.') {
			return true
		}
		i = end
	}
}

var docHeading = regexp.MustCompile("(?m)^### (GET|POST|PUT|DELETE|PATCH|HEAD) (/\\S*)")

func TestAPIDocNamesEveryRoute(t *testing.T) {
	// The document is two files: the guide (start here, recipes, the table
	// of all calls) and the reference (one entry per call).
	doc := ""
	for _, f := range []string{"api.md", "api-reference.md"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "docs", f))
		if err != nil {
			t.Fatal(err)
		}
		doc += string(b) + "\n"
	}
	routes := registeredRoutes(t)

	// (a) Every registered route is named in the document.
	for _, r := range routes {
		if !named(doc, r.pattern) {
			t.Errorf("the manager registers %q (%s) but docs/api.md does not name it: add an entry \"### METHOD %s...\" in docs/api-reference.md and a row in \"All calls\" of docs/api.md (or, for a call only hcimig's own programs use, a row in the table of those calls)", r.pattern, r.where, r.pattern)
		}
	}

	// (b) Every "### METHOD /path" heading names a path a registered route
	// serves (the routes' own mux decides, as the manager's does).
	mux := http.NewServeMux()
	for _, r := range routes {
		mux.HandleFunc(r.pattern, func(http.ResponseWriter, *http.Request) {})
	}
	heads := docHeading.FindAllStringSubmatch(doc, -1)
	if len(heads) < 50 {
		t.Fatalf("docs/api-reference.md has only %d entries \"### METHOD /path\": the reference entries must keep that heading form", len(heads))
	}
	param := regexp.MustCompile(`\{[^}/]*\}`)
	for _, h := range heads {
		p := h[2]
		if i := strings.IndexAny(p, "?["); i >= 0 {
			p = p[:i]
		}
		p = param.ReplaceAllString(p, "x")
		u, err := url.Parse(p)
		if err != nil {
			t.Errorf("docs/api-reference.md heading %q: the path does not parse: %v", h[0], err)
			continue
		}
		_, pattern := mux.Handler(&http.Request{Method: h[1], URL: u, Host: "manager"})
		if pattern == "" || pattern == "/" && p != "/" {
			t.Errorf("docs/api-reference.md has the entry %q, but no route the manager registers serves %s: correct the path in the heading, or remove the entry (routes: internal/manager/server.go Handler and wan.go)", h[0], p)
		}
	}
}
