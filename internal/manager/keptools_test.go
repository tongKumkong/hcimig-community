package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/proto"
)

// dropDriver: a platform that cannot put its tools image into a VM again, as SCP.
type dropDriver struct {
	reimageDriver
	loads *int32
}

func (dropDriver) ReimageDropsTools() bool { return true }
func (d dropDriver) LoadTools(*dest.VM) error {
	atomic.AddInt32(d.loads, 1)
	return errors.New("HCI's tools ISO is not in the VM's CD drives")
}

// SCP cannot load HCI's tools image into a VM again: a new VM that was restarted from a
// newer boot image had no VirtIO driver for its Windows and no tools, until a person put
// the image back by hand in HCI. The manager keeps what the VM had and gives it back.
func TestAnotherStartFromTheImageKeepsThePlatformsTools(t *testing.T) {
	var n, loads int32
	dest.Register("kt-drops", func(map[string]string) (dest.Driver, error) {
		return dropDriver{reimageDriver{n: &n}, &loads}, nil
	})
	dest.Register("kt-loads", func(map[string]string) (dest.Driver, error) { return reimageDriver{n: &n}, nil })
	m, _ := testManager(t)
	add := func(id, d string) (*Job, *Node) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.Dests[d] = &Destination{Name: d, Driver: d}
		mapNode(m, "s"+id, "erp-"+id, &Origin{})
		r := &Node{ID: "r" + id, Kind: "receiver", Name: "vm-" + id, JobID: id, Secret: "secret-" + id, LastSeen: time.Now(), wake: make(chan struct{}, 1)}
		m.Nodes[r.ID] = r
		j := &Job{ID: id, Name: id, SourceNode: "s" + id, Destination: d, State: "synced", Receiver: r.ID, VM: &dest.VM{ID: "1", Name: id},
			Spec: &dest.VMSpec{Name: id, OS: "windows"}, Passes: []Pass{{OK: true, Start: time.Now()}}, PassNo: 1, Token: proto.NewToken()}
		m.Jobs[id] = j
		return j, r
	}
	call := func(r *Node, method, query string, body []byte) (int, []byte) {
		q := httptest.NewRequest(method, ToolsPath+query, bytes.NewReader(body))
		q.Header.Set("X-Hcimig-Node", r.ID+":"+r.Secret)
		w := httptest.NewRecorder()
		m.hNodeTools(w, q)
		return w.Code, w.Body.Bytes()
	}
	type answer struct {
		At   int64
		Send bool
	}
	say := func(code int, b []byte) (a answer) {
		if code != 200 {
			t.Fatalf("answer %d: %s", code, b)
		}
		if err := json.Unmarshal(b, &a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	content := make([]byte, 2*ToolsPiece+12345)
	rand.New(rand.NewSource(1)).Read(content)
	h := sha256.Sum256(content)
	sum := hex.EncodeToString(h[:])
	offer := func(r *Node, sum string, size int) answer {
		b, _ := json.Marshal(KeptTools{SHA: sum, Size: int64(size)})
		return say(call(r, "POST", "", b))
	}
	piece := func(at int) []byte {
		if end := at + ToolsPiece; end < len(content) {
			return content[at:end]
		}
		return content[at:]
	}

	a, ra := add("a", "kt-drops")
	if x := offer(ra, sum, len(content)); !x.Send || x.At != 0 {
		t.Fatalf("the first offer: %+v", x)
	}
	if code, _ := call(ra, "GET", "?at=0", nil); code != 204 {
		t.Errorf("before a restart there is nothing to fetch: %d", code)
	}
	// Cut off after the first piece, and offered again: it goes on there. A piece from
	// another place is not taken.
	put := func(r *Node, at int) answer {
		return say(call(r, "PUT", fmt.Sprintf("?sha256=%s&at=%d", sum, at), piece(at)))
	}
	put(ra, 0)
	if x := offer(ra, sum, len(content)); !x.Send || x.At != ToolsPiece {
		t.Fatalf("offered again: %+v", x)
	}
	if x := put(ra, 0); !x.Send || x.At != ToolsPiece {
		t.Fatalf("the first piece once more: %+v", x)
	}
	// Another new VM with the same image goes on with the same file, and both are done.
	b, rb := add("b", "kt-drops")
	if x := offer(rb, sum, len(content)); !x.Send || x.At != ToolsPiece {
		t.Fatalf("the second VM: %+v", x)
	}
	put(rb, ToolsPiece)
	if x := put(rb, 2*ToolsPiece); x.Send || x.At != int64(len(content)) {
		t.Fatalf("the last piece: %+v", x)
	}
	if x := put(ra, 2*ToolsPiece); x.Send {
		t.Fatalf("the slower VM: %+v", x)
	}
	if got, err := os.ReadFile(m.toolsFile(sum)); err != nil || !bytes.Equal(got, content) {
		t.Fatalf("what is kept is not what was sent: %v", err)
	}
	if a.KeptTools == nil || b.KeptTools == nil || a.KeptTools.SHA != sum {
		t.Fatalf("not noted: %+v %+v", a.KeptTools, b.KeptTools)
	}

	// What is not what it was said to be is not kept; nor what nobody asked for; and a
	// platform that can load its image again is not asked.
	_, rc := add("c", "kt-drops")
	other := strings.Repeat("ab", 32)
	offer(rc, other, 1000)
	if code, _ := call(rc, "PUT", "?sha256="+other+"&at=0", content[:1000]); code != 409 {
		t.Errorf("wrong content was taken: %d", code)
	}
	if code, _ := call(rc, "PUT", "?sha256="+sum+"&at=0", content[:10]); code != 409 {
		t.Errorf("a content that this VM did not offer was taken: %d", code)
	}
	if l, _ := os.ReadDir(m.cfg.DataDir + "/platform-tools"); len(l) != 1 {
		t.Errorf("left behind: %v", l)
	}
	_, rd := add("d", "kt-loads")
	if x := offer(rd, other, 1000); x.Send {
		t.Error("asked for although the platform can load its image again")
	}
	if code, _ := call(&Node{ID: "ra", Secret: "wrong"}, "GET", "?at=0", nil); code != 401 {
		t.Errorf("with a wrong secret: %d", code)
	}

	// The restart: the order names the content, the VM gets it, and says so.
	if err := m.Action("a", "reimage", ""); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	if a.VM.NoTools || a.KeptTools.Back == nil || ra.tools != "" {
		t.Errorf("after the restart: %+v %+v %q", a.VM, a.KeptTools, ra.tools)
	}
	ra.queue, ra.LastSeen = nil, time.Now()
	m.matchReceiver(ra)
	served := ""
	for _, c := range ra.queue {
		served += c.Tools
	}
	m.mu.Unlock()
	if served != sum {
		t.Fatalf("the order names %q", served)
	}
	var back []byte
	for at := 0; at < len(content); at = len(back) {
		code, b := call(ra, "GET", fmt.Sprintf("?at=%d", at), nil)
		if code != 200 {
			t.Fatalf("piece at %d: %d", at, code)
		}
		back = append(back, b...)
	}
	if !bytes.Equal(back, content) {
		t.Fatal("what came back is not what it had")
	}
	for _, r := range []*Node{rb, rc} { // one that lost nothing, one that had nothing
		if code, _ := call(r, "GET", "?at=0", nil); code != 204 {
			t.Errorf("%s got the tools of another: %d", r.Name, code)
		}
	}
	if x := offer(ra, sum, len(content)); x.Send {
		t.Errorf("sent once more: %+v", x)
	}
	m.mu.Lock()
	if a.KeptTools.Back != nil || a.VM.NoTools || !strings.Contains(strings.Join(a.Log, "\n"), "had kept them from before its restart") {
		t.Errorf("not noted: %+v %s", a.KeptTools, strings.Join(a.Log, "\n"))
	}
	// The cutover does not ask the platform for what it cannot do.
	m.loadTools(a)
	if atomic.LoadInt32(&loads) != 0 {
		t.Error("the platform was asked for its image")
	}
	// A test VM is always started from the boot image: it gets them too.
	tv := &Node{ID: "tv", Kind: "receiver", Name: "a-test", JobID: "a", TestOf: "a", Secret: "tv", LastSeen: time.Now(), wake: make(chan struct{}, 1)}
	m.Nodes[tv.ID] = tv
	a.Test = &TestRun{Node: "tv", State: "adapting"}
	m.mu.Unlock()
	if code, _ := call(tv, "GET", "?at=0", nil); code != 200 {
		t.Errorf("the test VM: %d", code)
	}
	if code, _ := call(ra, "GET", "?at=0", nil); code != 204 {
		t.Errorf("the new VM has them: %d", code)
	}

	// Not back after a while: said on its page; and right again when they come after all.
	m.mu.Lock()
	long := time.Now().Add(-toolsLate - time.Minute)
	b.KeptTools.Back = &long
	m.keptToolsTick(time.Now())
	late := b.VM.NoTools
	m.mu.Unlock()
	offer(rb, sum, len(content))
	m.mu.Lock()
	defer m.mu.Unlock()
	if !late || b.VM.NoTools || b.KeptTools.Back != nil {
		t.Errorf("late: %v, then %v %+v", late, b.VM.NoTools, b.KeptTools)
	}
	// Its file is gone at the next restart: said at once, as before.
	old := time.Now().Add(-48 * time.Hour)
	os.Chtimes(m.toolsFile(sum), old, old)
	m.keptToolsAt = time.Time{}
	m.keptToolsTick(time.Now())
	if _, err := os.Stat(m.toolsFile(sum)); err != nil {
		t.Error("removed although open migrations refer to it")
	}
	a.State, b.State, m.keptToolsAt = "done", "done", time.Time{}
	m.keptToolsTick(time.Now())
	if _, err := os.Stat(m.toolsFile(sum)); err == nil {
		t.Error("kept although nobody needs it")
	}
	a.State = "synced"
	if m.toolsLost(a); !a.VM.NoTools || a.KeptTools != nil {
		t.Errorf("without the file: %+v %+v", a.VM, a.KeptTools)
	}
}
