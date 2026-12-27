package manager

import (
	"bytes"
	"compress/gzip"
	"net/http"
	"strings"
	"sync"
)

// The console is sent packed (gzip) to a browser that takes it. Over a VPN
// or a phone the first visit is a quarter of its size, and a page of the
// list, read again every second while copies run, about a twentieth.

// packedReads: the reads whose answers are packed: the lists, which grow
// with the number of machines. An answer that holds a secret (an install
// code, a session) is not among them: packed with text that a machine chose,
// its name, the size of an answer would tell something about the secret.
var packedReads = []string{"/api/state", "/api/summary", "/api/machines", "/api/jobs", "/api/nodes", "/api/waves", "/api/app-groups",
	"/api/connections", "/api/plans", "/api/audit", "/api/archive"}

// packFrom: a smaller answer is one packet either way.
const packFrom = 1024

func packs(r *http.Request) bool {
	if r.Method != http.MethodGet || !takesGzip(r) {
		return false
	}
	for _, p := range packedReads {
		if r.URL.Path == p || strings.HasPrefix(r.URL.Path, p+"/") {
			return true
		}
	}
	return false
}

func takesGzip(r *http.Request) bool {
	for _, e := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, q, _ := strings.Cut(strings.TrimSpace(e), ";")
		if strings.EqualFold(strings.TrimSpace(name), "gzip") {
			q = strings.ReplaceAll(q, " ", "")
			return q != "q=0" && !strings.HasPrefix(q, "q=0.0")
		}
	}
	return false
}

var packers = sync.Pool{New: func() interface{} {
	z, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return z
}}

func packed(w http.ResponseWriter) bool {
	s, ok := w.(*statusWriter)
	return ok && s.pack
}

// writeEncoded sends a JSON answer that is encoded already.
func writeEncoded(w http.ResponseWriter, code int, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	if packed(w) {
		w.Header().Set("Vary", "Accept-Encoding")
		if len(b) >= packFrom && code < 400 {
			w.Header().Set("Content-Encoding", "gzip")
			w.WriteHeader(code)
			z := packers.Get().(*gzip.Writer)
			defer packers.Put(z)
			z.Reset(w)
			z.Write(b)
			z.Close()
			return
		}
	}
	w.WriteHeader(code)
	w.Write(b)
}

// packedAssets: the console's files packed, made once, when the first
// browser asks (every role of the program has the files in it, and only the
// manager serves them). Each has a content tag of its own.
var packedAssets = struct {
	once sync.Once
	of   map[string]webAsset
}{}

func packedAsset(name string) webAsset {
	packedAssets.once.Do(func() {
		packedAssets.of = map[string]webAsset{}
		for n, a := range webAssetsAll() {
			var b bytes.Buffer
			z, _ := gzip.NewWriterLevel(&b, gzip.BestCompression)
			z.Write(a.body)
			z.Close()
			packedAssets.of[n] = webAsset{body: b.Bytes(), ctype: a.ctype, etag: strings.TrimSuffix(a.etag, `"`) + `-gz"`}
		}
	})
	return packedAssets.of[name]
}
