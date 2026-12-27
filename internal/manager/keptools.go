package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// SCP puts HCI's tools image into a new VM when that is made, and cannot do it later:
// a restart from this manager's current boot image takes it out (dest.ToolsDropper),
// and with it the VirtIO disk driver for a Windows and the installer of the tools. A
// person had to put it back by hand in HCI.
//
// The boot image copies what it needs of that image into the new VM's memory as soon as
// it runs (stage-tools). It offers this copy to the manager (cmd/hcimig/keptools.go),
// which keeps one of each content, and gives it back to the same new VM after such a
// restart. Never to another one: what a machine sent is not put into other systems.

// KeptTools: the copy of the platform's tools that the job's new VM had.
type KeptTools struct {
	SHA  string `json:"sha256"`
	Size int64  `json:"size"`
	// Back: since when the new VM is without them and is to get them back.
	Back *time.Time `json:"back,omitempty"`
}

const (
	ToolsPath  = "/api/node/tools-image"
	ToolsPiece = 4 << 20 // one piece of it on the way, within the time a call may take on a slow line

	toolsMost    = 512 << 20 // about 120 MB on HCI 6.12
	toolsKeptMax = 8         // contents: one per version of the platform
)

// toolsLate: a new VM that has not got them back after this long is said to be without them.
var toolsLate = 15 * time.Minute

var toolsSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (m *Manager) toolsFile(sha string) string {
	return filepath.Join(m.cfg.DataDir, "platform-tools", sha+".tar")
}

// keepsTools: the job's new VM loses the platform's tools image with a restart. m.mu held.
func (m *Manager) keepsTools(j *Job) bool {
	if j == nil || j.VM == nil || j.State == "done" {
		return false
	}
	drv, err := m.driverFor(j)
	if err != nil {
		return false
	}
	td, ok := drv.(dest.ToolsDropper)
	return ok && td.ReimageDropsTools()
}

// hNodeTools: a new VM offers its copy (POST), sends a piece (PUT) or gets one (GET).
func (m *Manager) hNodeTools(w http.ResponseWriter, r *http.Request) {
	id, secret := nodeAuth(r)
	n := m.nodeOK(id, secret)
	if n == nil {
		fail(w, http.StatusUnauthorized, errNodeAuth)
		return
	}
	at, _ := strconv.ParseInt(r.URL.Query().Get("at"), 10, 64)
	switch r.Method {
	case http.MethodPost:
		var in KeptTools
		if json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&in) != nil || !toolsSHA.MatchString(in.SHA) || in.Size <= 0 {
			fail(w, 400, errors.New("bad offer"))
			return
		}
		have, send := m.toolsOffered(n, in)
		writeJSON(w, 200, map[string]interface{}{"at": have, "send": send})
	case http.MethodPut:
		b, err := io.ReadAll(io.LimitReader(r.Body, ToolsPiece+1))
		if err != nil || len(b) == 0 || len(b) > ToolsPiece || at < 0 {
			fail(w, 400, errors.New("bad piece"))
			return
		}
		have, send, err := m.toolsTake(n, r.URL.Query().Get("sha256"), at, b)
		if err != nil {
			fail(w, 409, err)
			return
		}
		writeJSON(w, 200, map[string]interface{}{"at": have, "send": send})
	case http.MethodGet:
		m.toolsGive(w, n, at)
	default:
		wrongMethod(w, "GET, POST, PUT")
	}
}

// toolsOf: the open job of the new VM n that is to have its copy kept. m.mu held.
func (m *Manager) toolsOf(n *Node) *Job {
	j := m.Jobs[n.JobID]
	if n.Kind != "receiver" || j == nil || j.Receiver != n.ID || !m.keepsTools(j) {
		return nil
	}
	return j
}

// toolsHave: how much of this content is here already, and whether that is all.
func (m *Manager) toolsHave(sha string, size int64) (int64, bool) {
	if st, err := os.Stat(m.toolsFile(sha)); err == nil && st.Size() == size {
		return size, true
	}
	if st, err := os.Stat(m.toolsFile(sha) + ".part"); err == nil && st.Size() < size {
		return st.Size(), false
	}
	return 0, false
}

// toolsKept notes for n's job that its content is here.
func (m *Manager) toolsKept(n *Node, sha string, size int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.toolsOf(n); j != nil && (j.KeptTools == nil || j.KeptTools.SHA != sha) {
		j.KeptTools = &KeptTools{SHA: sha, Size: size}
		m.save()
	}
}

// toolsOffered: the new VM n has this copy in its memory. have, send: how much of it is
// here already, and whether the manager wants the rest.
func (m *Manager) toolsOffered(n *Node, in KeptTools) (have int64, send bool) {
	m.mu.Lock()
	if j := m.Jobs[n.JobID]; j != nil && j.Receiver == n.ID && j.VM != nil {
		n.tools, n.toolsSize = in.SHA, 0
		m.toolsHere(j, in.SHA)
	}
	keeps := m.toolsOf(n) != nil
	m.mu.Unlock()
	if !keeps || in.Size > toolsMost {
		return 0, false
	}
	m.toolsMu.Lock()
	defer m.toolsMu.Unlock()
	have, all := m.toolsHave(in.SHA, in.Size)
	if all {
		m.toolsKept(n, in.SHA, in.Size)
		return have, false
	}
	dir := filepath.Dir(m.toolsFile(in.SHA))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return 0, false
	}
	if l, _ := filepath.Glob(filepath.Join(dir, "*.tar")); len(l) >= toolsKeptMax {
		return 0, false
	}
	if free, _, err := freeRoomOf(dir); err == nil && free < 4*in.Size {
		m.tr.Event(trace.Warn, "tools.keep", fmt.Sprintf("the platform's tools (%s) are not kept for the new VMs: the manager's data disk has %s free", humanBytes(in.Size), humanBytes(free)), nil)
		return 0, false
	}
	m.mu.Lock()
	n.toolsSize = in.Size
	m.mu.Unlock()
	return have, true
}

// toolsTake adds a piece. Two new VMs may send the same content at once: each goes on
// where the file ends now.
func (m *Manager) toolsTake(n *Node, sha string, at int64, b []byte) (have int64, send bool, err error) {
	m.mu.Lock()
	size := n.toolsSize
	asked := m.toolsOf(n) != nil && sha != "" && sha == n.tools && size > 0
	m.mu.Unlock()
	if !asked {
		return 0, false, errors.New("not asked for")
	}
	m.toolsMu.Lock()
	defer m.toolsMu.Unlock()
	have, all := m.toolsHave(sha, size)
	if all { // another new VM was faster
		m.toolsKept(n, sha, size)
		return size, false, nil
	}
	if have != at {
		return have, true, nil
	}
	name := m.toolsFile(sha)
	bad := func(why string) (int64, bool, error) {
		os.Remove(name + ".part")
		return 0, false, errors.New(why)
	}
	if have+int64(len(b)) > size {
		return bad("larger than it was said to be")
	}
	f, err := os.OpenFile(name+".part", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()
	if at == 0 {
		f.Truncate(0)
	}
	if _, err := f.WriteAt(b, at); err != nil {
		f.Truncate(at)
		return at, false, err
	}
	if have += int64(len(b)); have < size {
		return have, true, nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, size)); err != nil {
		return 0, false, err
	}
	if hex.EncodeToString(h.Sum(nil)) != sha {
		f.Close()
		return bad("its content is not what it was said to be")
	}
	if err := f.Sync(); err != nil {
		return 0, false, err
	}
	f.Close()
	if err := os.Rename(name+".part", name); err != nil {
		return 0, false, err
	}
	m.tr.Event(trace.Info, "tools.keep", fmt.Sprintf("the platform's tools (%s) are kept for new VMs: one that is restarted from a newer boot image gets them back", humanBytes(size)),
		trace.F{"sha256": sha, "size": size, "node_id": n.ID})
	m.toolsKept(n, sha, size)
	return size, false, nil
}

// toolsFor: the content that the machine n of job j is to fetch: its new VM after such a
// restart, and a test VM, which is a clone of that and always started from the boot image.
// "": none. m.mu held.
func (m *Manager) toolsFor(j *Job, n *Node) string {
	k := j.KeptTools
	if k == nil || n.Kind != "receiver" || !(j.Receiver == n.ID && k.Back != nil || n.TestOf == j.ID && j.Test != nil && j.Test.Node == n.ID) {
		return ""
	}
	return k.SHA
}

// toolsGive: a piece of the copy that this new VM had before its restart.
func (m *Manager) toolsGive(w http.ResponseWriter, n *Node, at int64) {
	m.mu.Lock()
	var k KeptTools
	if j := m.Jobs[n.JobID]; j != nil && m.toolsFor(j, n) != "" {
		k = *j.KeptTools
	}
	name := m.toolsFile(k.SHA)
	m.mu.Unlock()
	if k.SHA == "" || at < 0 || at >= k.Size {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	f, err := os.Open(name)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	defer f.Close()
	b := make([]byte, ToolsPiece)
	c, err := f.ReadAt(b, at)
	if err != nil && err != io.EOF {
		fail(w, 500, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Hcimig-Size", strconv.FormatInt(k.Size, 10))
	w.Write(b[:c])
}

// toolsLost: the new VM was restarted and its tools image is gone. m.mu held.
func (m *Manager) toolsLost(j *Job) {
	if n := m.Nodes[j.Receiver]; n != nil {
		n.tools, n.toolsSize = "", 0 // they were in its memory
	}
	if k := j.KeptTools; k != nil {
		if st, err := os.Stat(m.toolsFile(k.SHA)); err == nil && st.Size() == k.Size {
			now := time.Now().UTC()
			k.Back, j.VM.NoTools = &now, false
			return
		}
		j.KeptTools = nil
	}
	j.VM.NoTools = true // said on the machine's page before the cutover
}

// toolsHere: the new VM has the tools in its memory (again): given back by the manager, or
// from an image that a person put into its CD drive. m.mu held.
func (m *Manager) toolsHere(j *Job, sha string) {
	k := j.KeptTools
	given := k != nil && k.Back != nil && k.SHA == sha
	if !j.VM.NoTools && (k == nil || k.Back == nil) {
		return
	}
	j.VM.NoTools = false
	if k != nil {
		k.Back = nil
	}
	msg := "the platform's tools are in the new VM again. At the cutover " + m.toolsImageUse(j)
	if given {
		msg = "the platform's tools are in the new VM again: the manager had kept them from before its restart. At the cutover " + m.toolsImageUse(j)
	}
	j.logStep(trace.Info, "tools.back", trace.PhOK, msg, trace.F{"sha256": sha, "kept": given})
	m.save()
}

// toolsWait: before a cutover, the tools that are on their way to the new VM. Called
// without m.mu.
func (m *Manager) toolsWait(id string) error {
	for end := time.Now().Add(5 * time.Minute); ; time.Sleep(time.Second) {
		m.mu.Lock()
		j := m.Jobs[id]
		coming := j != nil && j.KeptTools != nil && j.KeptTools.Back != nil
		m.mu.Unlock()
		if !coming {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the new VM has not got the platform's tools back yet")
		}
	}
}

// keptToolsTick: one that does not get them back is without them, as said on its page;
// and a content that no open migration refers to goes. m.mu held.
func (m *Manager) keptToolsTick(now time.Time) {
	used := map[string]bool{}
	for _, j := range m.Jobs {
		k := j.KeptTools
		if k == nil || j.State == "done" {
			continue
		}
		used[k.SHA] = true
		if k.Back != nil && j.VM != nil && !j.VM.NoTools && now.Sub(*k.Back) > toolsLate {
			j.VM.NoTools = true
			m.save()
		}
	}
	if now.Sub(m.keptToolsAt) < time.Hour {
		return
	}
	m.keptToolsAt = now
	l, _ := filepath.Glob(filepath.Join(filepath.Dir(m.toolsFile("x")), "*.tar*"))
	for _, f := range l {
		if st, err := os.Stat(f); err == nil && now.Sub(st.ModTime()) > 24*time.Hour && !used[strings.SplitN(filepath.Base(f), ".", 2)[0]] {
			os.Remove(f)
		}
	}
}
