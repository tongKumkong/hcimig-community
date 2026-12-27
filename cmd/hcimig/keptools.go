package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/trace"
)

// What the adaptation needs of the platform's tools image is in this new VM's memory:
// stage-tools copied it from the CD drive. Where the platform cannot load that image
// again, the manager keeps a copy, and this VM gets it back after a restart from a newer
// boot image (internal/manager/keptools.go).

// toolsStage: where stage-tools puts them, and where finalize.sh looks for them.
var toolsStage = "/var/lib/hcimig-tools-stage"

// toolsAgain: how often a new VM looks whether they are there, and the shortest wait
// after a call that failed.
var toolsAgain = 5 * time.Second

func toolsStaged() bool {
	st, err := os.Stat(filepath.Join(toolsStage, "viostor"))
	return err == nil && st.IsDir()
}

// packTools writes dir as a tar: the same bytes for the same content, on every VM.
func packTools(dir string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.Walk(dir, func(p string, st os.FileInfo, err error) error { // in the order of the names
		if err != nil || p == dir {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		h := &tar.Header{Name: filepath.ToSlash(rel), Mode: 0o755, Typeflag: tar.TypeDir}
		switch {
		case st.IsDir():
			h.Name += "/"
		case st.Mode().IsRegular():
			h.Typeflag, h.Size = tar.TypeReg, st.Size()
		default:
			return nil
		}
		if err := tw.WriteHeader(h); err != nil || st.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

// unpackTools is the way back, into the new folder dir.
func unpackTools(r io.Reader, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			_, err = io.Copy(io.Discard, r)
			return err
		}
		if err != nil {
			return err
		}
		name := path.Clean("/" + h.Name)
		if strings.Contains(h.Name, "..") || name == "/" {
			return fmt.Errorf("unexpected name %q", h.Name)
		}
		p := filepath.Join(dir, filepath.FromSlash(name))
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(p, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			var f *os.File
			if f, err = os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755); err != nil {
				return err
			}
			if _, err = io.Copy(f, tr); err == nil {
				err = f.Close()
			} else {
				f.Close()
			}
		default:
			err = fmt.Errorf("unexpected entry %q", h.Name)
		}
		if err != nil {
			return err
		}
	}
}

// toolsCourier brings them to the manager, or back.
type toolsCourier struct {
	c    *mgrClient
	kick chan struct{}

	mu   sync.Mutex
	job  string // of this new VM
	want string // the content that it is to fetch
	said bool   // the manager knows that they are here

	sum  string // of what is here
	size int64
}

func newToolsCourier(c *mgrClient) *toolsCourier {
	return &toolsCourier{c: c, kick: make(chan struct{}, 1)}
}

// ordered: the manager gave this VM its job (again), and what to fetch for it.
func (t *toolsCourier) ordered(job, want string) {
	t.mu.Lock()
	t.job, t.want, t.said = job, want, false
	t.mu.Unlock()
	select {
	case t.kick <- struct{}{}:
	default:
	}
}

// need waits for what an adaptation is to use, for most at the longest.
func (t *toolsCourier) need(job, want string, most time.Duration) {
	if want == "" || toolsStaged() {
		return
	}
	t.ordered(job, want)
	for end := time.Now().Add(most); !toolsStaged() && time.Now().Before(end); {
		time.Sleep(200 * time.Millisecond)
	}
	if !toolsStaged() {
		tl().Event(trace.Warn, "tools.fetch", "the platform's tools did not come from the manager in "+most.String()+": the system is adapted without them", nil)
	}
}

func (t *toolsCourier) run(done <-chan struct{}) {
	wait := func() *backoff { return &backoff{min: toolsAgain, max: 24 * toolsAgain} }
	b, told := wait(), false
	for d := time.Duration(0); ; {
		select {
		case <-done:
			return
		case <-t.kick:
		case <-time.After(d):
		}
		t.mu.Lock()
		job, want, said := t.job, t.want, t.said
		t.mu.Unlock()
		d = toolsAgain // the platform may load its image at any time
		if job == "" || said {
			continue
		}
		if !toolsStaged() {
			if want == "" {
				continue
			}
			t0 := time.Now()
			if err := t.fetch(want); err != nil {
				if !told {
					told = true
					tl().Event(trace.Info, "tools.fetch", "the platform's tools are not here from the manager yet: "+err.Error(), nil)
				}
				d = b.next()
				continue
			}
			tl().Event(trace.Info, "tools.fetch", fmt.Sprintf("the platform's tools came back from the manager in %s", time.Since(t0).Round(100*time.Millisecond)), trace.F{"sha256": want})
		}
		if err := t.offer(); err != nil {
			tl().Event(trace.Debug, "tools.offer", "the platform's tools could not be offered to the manager: "+err.Error(), nil)
			d = b.next()
			continue
		}
		b, told = wait(), false
		t.mu.Lock()
		t.said = t.job == job
		t.mu.Unlock()
	}
}

type counted struct {
	io.Writer
	n int64
}

func (c *counted) Write(b []byte) (int, error) {
	n, err := c.Writer.Write(b)
	c.n += int64(n)
	return n, err
}

// offer says which content is here, and sends what the manager wants of it.
func (t *toolsCourier) offer() error {
	if t.sum == "" {
		h := sha256.New()
		c := &counted{Writer: h}
		if err := packTools(toolsStage, c); err != nil {
			return err
		}
		t.sum, t.size = hex.EncodeToString(h.Sum(nil)), c.n
	}
	var a struct {
		At   int64 `json:"at"`
		Send bool  `json:"send"`
	}
	b, _ := json.Marshal(manager.KeptTools{SHA: t.sum, Size: t.size})
	code, body, _, err := t.c.piece(http.MethodPost, "", b)
	switch {
	case err != nil:
		return err
	case code == http.StatusNotFound:
		return nil // an older manager
	case code != 200:
		return fmt.Errorf("the manager said %d", code)
	}
	if err := json.Unmarshal(body, &a); err != nil {
		return err
	}
	if !a.Send {
		return nil
	}
	pr, pw := io.Pipe()
	defer pr.Close()
	dir := toolsStage
	go func() { pw.CloseWithError(packTools(dir, pw)) }()
	buf := make([]byte, manager.ToolsPiece)
	for pos := int64(0); a.Send; {
		if a.At < pos {
			return errors.New("the manager began anew")
		}
		if _, err := io.CopyN(io.Discard, pr, a.At-pos); err != nil {
			return err
		}
		n, err := io.ReadFull(pr, buf)
		if n == 0 {
			return err
		}
		pos = a.At + int64(n)
		code, body, _, err := t.c.piece(http.MethodPut, fmt.Sprintf("?sha256=%s&at=%d", t.sum, a.At), buf[:n])
		if err != nil {
			return err
		}
		if code != 200 {
			return fmt.Errorf("the manager took no more (%d)", code)
		}
		was := a.At
		if err := json.Unmarshal(body, &a); err != nil {
			return err
		}
		if a.Send && a.At == was {
			return errors.New("the manager did not take a piece")
		}
	}
	return nil
}

// fetch gets the content want back.
func (t *toolsCourier) fetch(want string) error {
	tmp := toolsStage + ".got"
	os.RemoveAll(tmp)
	defer os.RemoveAll(tmp)
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := unpackTools(pr, tmp)
		pr.CloseWithError(err)
		done <- err
	}()
	h := sha256.New()
	fails := func(err error) error { pw.CloseWithError(err); <-done; return err }
	for at, size := int64(0), int64(1); at < size; {
		var b []byte
		var err error
		code := 0
		for try := 0; try < 3; try++ {
			if code, b, size, err = t.c.piece(http.MethodGet, "?at="+strconv.FormatInt(at, 10), nil); err == nil {
				break
			}
		}
		switch {
		case err != nil:
			return fails(err)
		case code != 200 || len(b) == 0:
			return fails(fmt.Errorf("the manager has none for this VM (%d)", code))
		}
		h.Write(b)
		if _, err := pw.Write(b); err != nil {
			return fails(err)
		}
		at += int64(len(b))
	}
	pw.Close()
	if err := <-done; err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return errors.New("what came is not what this VM had")
	}
	if toolsStaged() {
		return nil // meanwhile from the CD drive
	}
	os.RemoveAll(toolsStage)
	return os.Rename(tmp, toolsStage)
}

// piece is one call with bytes instead of JSON; size: how large the whole is.
func (c *mgrClient) piece(method, query string, body []byte) (code int, out []byte, size int64, err error) {
	req, err := http.NewRequestWithContext(context.Background(), method, c.at()+manager.ToolsPath+query, bytes.NewReader(body))
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	c.mu.Lock()
	req.Header.Set("X-Hcimig-Node", c.id+":"+c.secret)
	c.mu.Unlock()
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	defer resp.Body.Close()
	c.heardIt()
	if out, err = io.ReadAll(io.LimitReader(resp.Body, manager.ToolsPiece+1)); err != nil {
		return 0, nil, 0, err
	}
	size, _ = strconv.ParseInt(resp.Header.Get("X-Hcimig-Size"), 10, 64)
	return resp.StatusCode, out, size, nil
}
