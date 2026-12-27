package manager

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"strings"
	"sync"
)

// The web console is a set of static files in web/, built into the binary.
// It talks to the manager only through the JSON API and /api/events, and
// inserts everything that comes from the API as text, never as HTML: machine
// names and logs are supplied by the machines being migrated.
//
//go:embed web/index.html web/*.css web/*.js web/*.svg web/*.csv
var webFiles embed.FS

// uiCSP allows scripts and styles from this manager only: no inline code, no
// other origin. Inline style attributes are blocked too; the page sets sizes
// such as progress bar widths through the CSS object model, which CSP allows.
const uiCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; " +
	"manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

var webTypes = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".csv":  "text/csv; charset=utf-8",
}

type webAsset struct {
	body  []byte
	ctype string
	etag  string
}

// webAssets: the console's files, made once, when the first browser asks.
var webAssets = struct {
	once sync.Once
	of   map[string]webAsset
}{}

func webAssetsAll() map[string]webAsset {
	webAssets.once.Do(func() { webAssets.of = loadWebAssets() })
	return webAssets.of
}

func loadWebAssets() map[string]webAsset {
	out := map[string]webAsset{}
	ents, err := webFiles.ReadDir("web")
	if err != nil {
		panic(err)
	}
	for _, e := range ents {
		b, err := webFiles.ReadFile("web/" + e.Name())
		if err != nil {
			panic(err)
		}
		sum := sha256.Sum256(b)
		out[e.Name()] = webAsset{body: b, ctype: webTypes[path.Ext(e.Name())], etag: `"` + hex.EncodeToString(sum[:8]) + `"`}
	}
	// The demo is a sixth of the console and runs with ?demo=1 only: any
	// other visit gets the page without its scripts.
	whole := out["index.html"]
	out[demoPage] = whole
	whole.body = demoScripts.ReplaceAll(whole.body, nil)
	sum := sha256.Sum256(whole.body)
	whole.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	out["index.html"] = whole
	// The demo has no manager to ask: what a job's setting net_shut comes to
	// when nobody chose (netShutAuto) is written into it.
	demo := out["demo.js"]
	demo.body = demoNetShut.ReplaceAll(demo.body, []byte(fmt.Sprintf("W.NET_SHUT = %v;", netShutAuto)))
	sum = sha256.Sum256(demo.body)
	demo.etag = `"` + hex.EncodeToString(sum[:8]) + `"`
	out["demo.js"] = demo
	return out
}

const demoPage = "?demo=1"

var demoNetShut = regexp.MustCompile(`W\.NET_SHUT = \w+;`)

var demoScripts = regexp.MustCompile(`(?m)^<script src="/ui/demo[a-z]*\.js" defer></script>\n`)

// hUI serves the console: "/" is the page, "/ui/<file>" its scripts, styles
// and icon. Anything else is not found.
func (m *Manager) hUI(w http.ResponseWriter, r *http.Request) {
	name := ""
	switch {
	case r.URL.Path == "/":
		name = "index.html"
		if r.URL.Query().Get("demo") == "1" {
			name = demoPage
		}
	case strings.HasPrefix(r.URL.Path, "/ui/"):
		name = strings.TrimPrefix(r.URL.Path, "/ui/")
		if name == "index.html" || name == demoPage {
			name = ""
		}
	}
	a, ok := webAssetsAll()[name]
	if !ok || name == "" || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", a.ctype)
	h.Set("Content-Security-Policy", uiCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cache-Control", "no-cache")
	h.Set("Vary", "Accept-Encoding")
	if takesGzip(r) {
		a = packedAsset(name)
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("ETag", a.etag)
	if r.Header.Get("If-None-Match") == a.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	w.Write(a.body)
}
