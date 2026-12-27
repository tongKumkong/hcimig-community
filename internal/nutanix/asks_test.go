package nutanix

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/spaceguard"
)

// A final copy waits for its questions to Prism with the source off: nothing is asked twice, and
// what needs no other answer is asked beside it, three at a time.
func TestWhatACopyAsksBeforeItsSnapshot(t *testing.T) {
	f, c, dial := pdFake(t)
	if err := pdPass(t, c, dial, false).Close(); err != nil {
		t.Fatal(err)
	}
	var (
		mu                 sync.Mutex
		asked              []string
		open, most, rounds int
		ordered            bool
	)
	f.set(func() {
		f.hook = func(method, path string) {
			mu.Lock()
			if ordered = ordered || method != "GET"; ordered {
				mu.Unlock()
				return
			}
			asked = append(asked, strings.TrimPrefix(path, v2Base))
			if open == 0 {
				rounds++
			}
			if open++; open > most {
				most = open
			}
			mu.Unlock()
			time.Sleep(30 * time.Millisecond)
			mu.Lock()
			open--
			mu.Unlock()
		}
	})
	s := pdPass(t, c, dial, true)
	f.set(func() { f.hook = nil })
	defer s.Close()
	seen := map[string]bool{}
	for _, p := range asked {
		if seen[p] {
			t.Errorf("%s is asked twice", p)
		}
		seen[p] = true
	}
	if len(asked) != 9 || rounds > 6 || most > 3 {
		t.Errorf("%d questions in %d rounds, up to %d at once: %v", len(asked), rounds, most, asked)
	}
}

// The first disk of a copy over iSCSI is opened alone, to see whether that works at all. After a
// copy that was read this way all disks are opened together; after one that was not, one is again.
func TestDisksAreOpenedTogetherOnceISCSIWorked(t *testing.T) {
	f, c, dial := pdFake(t)
	var (
		mu         sync.Mutex
		open, most int
	)
	f.set(func() {
		f.hook = func(method, path string) {
			if method != "POST" || path != v2Base+"/volume_groups" {
				return
			}
			mu.Lock()
			if open++; open > most {
				most = open
			}
			mu.Unlock()
			time.Sleep(50 * time.Millisecond)
			mu.Lock()
			open--
			mu.Unlock()
		}
	})
	together := func() int {
		t.Helper()
		most = 0
		s := pdPass(t, c, dial, false)
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		return most
	}
	if n := together(); n != 1 {
		t.Errorf("the first copy began %d disks at once", n)
	}
	if n := together(); n != 2 {
		t.Errorf("the second copy began %d of its 2 disks at once", n)
	}
	f.set(func() { f.vgFail = "no volume groups today" })
	together()
	f.set(func() { f.vgFail = "" })
	if n := together(); n != 1 {
		t.Errorf("after a copy that could not be read over iSCSI %d disks were begun at once", n)
	}
}

// The look at free space alone needs the VM and the containers.
func TestTheLookAtSpaceAsksTwoQuestions(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	f.set(func() { f.calls = nil })
	if err := c.CheckSpace(context.Background(), legacyUUID, spaceguard.Config{}, true); err != nil {
		t.Fatal(err)
	}
	f.set(func() {
		if len(f.calls) != 2 {
			t.Errorf("asked: %v", f.calls)
		}
	})
}

// The source's network goes off for a cutover: the look that shows it needs no names.
func TestCardsAreReadBackWithoutTheListOfNetworks(t *testing.T) {
	f := newFake(t)
	f.networks[netProd] = "VLAN100-Prod"
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	f.set(func() { f.calls = nil })
	off, err := c.Disconnect(context.Background(), legacyUUID)
	if err != nil || len(off) != 2 || off[0].Network != "VLAN100-Prod" {
		t.Fatalf("%v %v", off, err)
	}
	f.set(func() {
		if n := strings.Count(strings.Join(f.calls, " "), "/networks"); n != 1 {
			t.Errorf("the networks were asked for %d times: %v", n, f.calls)
		}
	})
}

// Lists of thousands of VMs travel packed where Prism packs them; an image is read as it is,
// because its ranges are.
func TestListsTravelPacked(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	var mu sync.Mutex
	encodings := map[string]string{} // what was asked for, by the last part of the path
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		enc := r.Header.Get("Accept-Encoding")
		mu.Lock()
		encodings[r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]] = enc
		mu.Unlock()
		if enc != "gzip" {
			f.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		f.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		z := gzip.NewWriter(w)
		z.Write(rec.Body.Bytes())
		z.Close()
	})
	c := connectT(t, f, nil)
	if l, err := c.ListVMs(); err != nil || len(l) != 1 || l[0].Name != "web01" {
		t.Fatalf("%+v %v", l, err)
	}
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for i, d := range s.Disks {
		if got := readAll(t, d); len(got) == 0 || bytes.Count(got, []byte{0}) == len(got) {
			t.Errorf("disk %d reads as nothing", i)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if encodings["vms"] != "gzip" || encodings["networks"] != "gzip" || encodings["file"] != "identity" {
		t.Errorf("asked for %v", encodings)
	}
}
