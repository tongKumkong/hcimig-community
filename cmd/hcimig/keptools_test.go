package main

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"hcimig/internal/manager"
)

// toolsTree writes a small stand-in for what stage-tools keeps.
func toolsTree(t *testing.T, dir string, big []byte) {
	t.Helper()
	for name, b := range map[string][]byte{"viostor/Win10/amd64/viostor.sys": []byte("driver"), "viostor/Win10/amd64/viostor.inf": []byte("[Version]"),
		"install.sh": []byte("#!/bin/bash\n"), "VMOptimizationTools.exe": big, "empty": nil} {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestToolsArePackedTheSameWayEverywhere(t *testing.T) {
	a, b, c := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "new")
	toolsTree(t, a, []byte("installer"))
	toolsTree(t, b, []byte("installer"))
	os.Chtimes(filepath.Join(b, "install.sh"), time.Unix(1, 0), time.Unix(1, 0))
	os.Chmod(filepath.Join(b, "install.sh"), 0o755)
	var x, y, z bytes.Buffer
	if err := packTools(a, &x); err != nil {
		t.Fatal(err)
	}
	if err := packTools(b, &y); err != nil || !bytes.Equal(x.Bytes(), y.Bytes()) {
		t.Fatalf("the same content gives another tar (%v)", err)
	}
	if err := unpackTools(bytes.NewReader(x.Bytes()), c); err != nil {
		t.Fatal(err)
	}
	if err := packTools(c, &z); err != nil || !bytes.Equal(x.Bytes(), z.Bytes()) {
		t.Fatalf("not the same after the way back (%v)", err)
	}
	for _, h := range []tar.Header{{Name: "../out", Typeflag: tar.TypeReg, Size: 1}, {Name: "viostor/../../out", Typeflag: tar.TypeReg, Size: 1},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc/passwd"}} {
		var bad bytes.Buffer
		w := tar.NewWriter(&bad)
		w.WriteHeader(&h)
		if h.Size > 0 {
			w.Write([]byte("x"))
		}
		w.Close()
		if err := unpackTools(&bad, filepath.Join(t.TempDir(), "d")); err == nil {
			t.Errorf("%q was unpacked", h.Name)
		}
	}
}

// The new VM's side of internal/manager/keptools.go: it offers what stage-tools copied,
// sends what is wanted, and fetches it after a restart, also over a bad line.
func TestTheNewVMBringsItsToolsAndGetsThemBack(t *testing.T) {
	was, again := toolsStage, toolsAgain
	defer func() { toolsStage, toolsAgain = was, again }()
	toolsStage, toolsAgain = filepath.Join(t.TempDir(), "stage"), 20*time.Millisecond
	big := make([]byte, 2*manager.ToolsPiece+777)
	rand.New(rand.NewSource(2)).Read(big)

	var mu sync.Mutex
	var kept []byte
	var sum string
	offers, broken, gives := 0, 1, false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		at, _ := strconv.Atoi(r.URL.Query().Get("at"))
		if r.URL.Path != manager.ToolsPath || r.Header.Get("X-Hcimig-Node") != "n1:s1" {
			w.WriteHeader(401)
			return
		}
		answer := func() {
			json.NewEncoder(w).Encode(map[string]interface{}{"at": len(kept), "send": sha(kept) != sum})
		}
		switch r.Method {
		case "POST":
			var in manager.KeptTools
			json.NewDecoder(r.Body).Decode(&in)
			offers, sum = offers+1, in.SHA
			answer()
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			if len(kept) > 0 && broken > 0 { // the line breaks once: the piece is lost
				broken--
				w.WriteHeader(502)
				return
			}
			if at == len(kept) {
				kept = append(kept, b...)
			}
			answer()
		case "GET":
			if !gives || at >= len(kept) {
				w.WriteHeader(204)
				return
			}
			w.Header().Set("X-Hcimig-Size", fmt.Sprint(len(kept)))
			end := at + manager.ToolsPiece
			if end > len(kept) {
				end = len(kept)
			}
			w.Write(kept[at:end])
		}
	}))
	defer srv.Close()
	c := &mgrClient{base: srv.URL, id: "n1", secret: "s1", hc: srv.Client(), heard: time.Now(), homeSaid: make(chan string, 1)}
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			mu.Lock()
			yes := ok()
			mu.Unlock()
			if yes {
				return
			}
			if time.Now().After(end) {
				t.Fatalf("not in 10 s: %s", what)
			}
		}
	}
	var over func() // ends the one before: there is one in each new VM
	defer func() { over() }()
	courier := func() *toolsCourier {
		if over != nil {
			over()
		}
		tc, done, ended := newToolsCourier(c), make(chan struct{}), make(chan struct{})
		go func() { tc.run(done); close(ended) }()
		over = func() { close(done); <-ended }
		return tc
	}
	tc := courier()
	tc.ordered("j1", "") // the job, before the platform's image was copied
	time.Sleep(60 * time.Millisecond)
	toolsTree(t, toolsStage, big)
	until("sent in full", func() bool { return sum != "" && sha(kept) == sum })
	first := sum
	n := 0
	until("counted", func() bool { n = offers; return true })
	time.Sleep(100 * time.Millisecond)
	until("offered once", func() bool { return offers == n })
	tc.ordered("j1", "")
	until("offered again with the next order", func() bool { return offers == n+1 })

	// The restart: nothing is here, and the order names what it had. The manager does
	// not give it at once.
	os.RemoveAll(toolsStage)
	tc = courier()
	tc.ordered("j1", first)
	time.Sleep(60 * time.Millisecond)
	if toolsStaged() {
		t.Fatal("from nowhere")
	}
	mu.Lock()
	gives, n = true, offers
	mu.Unlock()
	tc.need("j1", first, 10*time.Second)
	if got, err := os.ReadFile(filepath.Join(toolsStage, "VMOptimizationTools.exe")); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("not back: %v", err)
	}
	until("said that they are here", func() bool { return offers > n && sum == first })

	// Something else than it had is not used, and the adaptation does not wait forever.
	os.RemoveAll(toolsStage)
	tc = courier()
	t0 := time.Now()
	tc.need("j1", sha([]byte("other")), 300*time.Millisecond)
	if toolsStaged() || time.Since(t0) > 5*time.Second {
		t.Errorf("other content was used, or it waited %s", time.Since(t0))
	}
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
