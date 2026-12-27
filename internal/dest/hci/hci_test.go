package hci

import (
	"bytes"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"hcimig/internal/dest"
)

// fakeHCI answers the few calls these tests need, in HCI's envelope.
type fakeHCI struct {
	mu       sync.Mutex
	calls    []string
	uploaded map[string][]byte // "path|name" -> content
	field    string
	isos     []string
	isoSize  map[string]int64 // a size HCI lists for an ISO, when set

	// For sign-in and the probe (probe_test.go).
	key        *rsa.PrivateKey
	user, pass string
	version    string
	stores     []map[string]interface{}
	policies   []map[string]string
	vms        map[string]map[string]interface{}
	nextVM     int
	failDelete bool
	deletes    []string // each delete call: "<vm id> diskremain=<value sent>"
	failCreate string
	running    map[string]bool // VMs started and not stopped yet
	busy       map[string]int  // status reads of a VM that still answer with tmp_status "migrate"
	toolsLoads []string        // VMs the tools image was loaded into (mnt_vtool)
	starts     int
	failStart  string // a start is refused with this sentence
	failStop   string // a stop, too
	deaf       int    // so many orders to stop a VM come to nothing
	// vcpuType, vcpuAll, vcpuSupported: the cluster's vCPU setting and
	// model lists as HCI 6.12 answers them (all empty: the calls are not
	// known, as on another version).
	vcpuType               string
	vcpuAll, vcpuSupported []string
	onCreate               func(form map[string]string) // sees the form of each VM creation
	denyMAC                bool
	macSeq                 int
	groups                 []map[string]interface{} // the port groups; empty: one, the default of the edge
	// Clones (clone_test.go): each clone call's body; failClone refuses
	// one; cloneAsBIOS: the clone comes out with BIOS firmware whatever was
	// sent; keepNet: an edit leaves the network cards as they are.
	clones      []map[string]interface{}
	failClone   string
	cloneAsBIOS bool
	keepNet     bool
	cardsStay   bool // a card that an edit leaves out stays in the VM (else: it is gone)
	keepIDE     bool // an edit leaves "Support VirtIO" as it is
	// winAsHCI: a Windows guest type whose tools are not installed, as HCI
	// 6.12 treats it: "Support VirtIO" reads "no" whatever the disk is on
	// (realBus says that), an edit that sends "no" moves the disk to IDE,
	// and one that asks VirtIO for a disk on IDE is refused.
	winAsHCI bool
	realBus  map[string]string // VM id -> "yes" (VirtIO) | "no" (IDE), while winAsHCI
	edits    []url.Values
	stickyCD int                          // this many edits leave ide2 as it is (an image that stays)
	failEdit func(form url.Values) string // a message refuses the edit
	// keepFirmware: an edit leaves the firmware alone whatever it carries
	// (to show a VM whose firmware does not become what was asked).
	keepFirmware bool
	// hosts: index/host_list as HCI 6.12 answers it (nil: the call is not
	// known, as on another version).
	hosts []map[string]interface{}
	// tickets: sign-ins seen; expire: the next other call answers 401.
	tickets int
	expire  bool
	// plainUser: an older HCI that takes the user name as typed and refuses
	// one longer than 90 characters (an encrypted one).
	plainUser bool
	// lose says what happens to one call: "" (answered), "cut" (the line
	// drops before HCI has it), "502" (a server in front of HCI answers for
	// it), "done-cut" and "done-502" (HCI does it, the answer is lost);
	// "denied" (HCI's own no), "page" (an answer that is not one of HCI's).
	lose func(method, path string) string
	// taskAt says how far a task is (nil: each has ended), as HCI does: -1 failed.
	taskAt func(upid string) (process int, message string)
	// refuseCores: a VM asked for with this number of cores is refused.
	refuseCores string
	// dynamicEndsGB: a dynamic disk above it is refused.
	dynamicEndsGB int
}

func (f *fakeHCI) ok(w http.ResponseWriter, data interface{}) {
	b, _ := json.Marshal(data)
	io.WriteString(w, `{"success":1,"data":`+string(b)+`}`)
}

func (f *fakeHCI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	how := ""
	if f.lose != nil {
		how = f.lose(r.Method, r.URL.Path)
	}
	f.mu.Unlock()
	if how == "" {
		f.answer(w, r)
		return
	}
	switch how {
	case "denied":
		io.WriteString(w, `{"success":0,"message":"Permission denied"}`)
		return
	case "page":
		io.WriteString(w, "<html><h1>Welcome</h1></html>")
		return
	}
	if strings.HasPrefix(how, "done-") {
		f.answer(httptest.NewRecorder(), r)
	}
	if strings.HasSuffix(how, "502") {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "<html><h1>502 Bad Gateway</h1></html>")
		return
	}
	panic(http.ErrAbortHandler) // the connection ends without an answer
}

func (f *fakeHCI) answer(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/vapi/extjs/network/v1.0/evswitches":
		f.ok(w, map[string]interface{}{"evswitches": []map[string]string{{"id": "edge-1", "name": "DefaultEdge"}}})
	case "/vapi/extjs/network/v1.1/vlan-groups":
		if len(f.groups) == 0 {
			f.groups = []map[string]interface{}{{"id": "pg-1", "name": "DefaultGroup", "evs_id": "edge-1", "default": 1}}
		}
		f.ok(w, map[string]interface{}{"vlan_groups": f.groups})
	case "/vapi/extjs/network/v1.0/assembly-line/vm-iface":
		f.ok(w, map[string]interface{}{"vm_links": []map[string]string{
			{"name": "DefaultEdge", "id": "edge-1", "type": "evs"},
			{"name": "copy-net__c1f3bc62e0", "id": "sw-temp", "type": "dvs"},
			{"name": "lab__aaaaaaaaaa", "id": "sw-lab-a", "type": "dvs"},
			{"name": "lab__bbbbbbbbbb", "id": "sw-lab-b", "type": "dvs"},
		}})
	case "/vapi/json/vtpstorage/isolist":
		var list []map[string]interface{}
		for _, n := range f.isos {
			e := map[string]interface{}{"name": n, "path": "store-1/iso/" + n}
			if sz, ok := f.isoSize[n]; ok {
				e["size"] = sz
			}
			list = append(list, e)
		}
		f.ok(w, []map[string]interface{}{{"access": 1, "store_name": "DS1", "isos": list}})
	case "/vapi/extjs/cluster/restore/upload_init":
		r.ParseForm()
		// The real HCI wants the datastore's ID here, not its name.
		if r.Form.Get("storage") != "store-1" || !strings.HasPrefix(r.Form.Get("fpath"), "/store-1/iso/") || r.Form.Get("fsize") == "" {
			io.WriteString(w, "{\"success\":0,\"message\":\"\\u00011151msg1120未找到节点可访问目标位置，请检查存储网络domain04perlproduct03HCI\"}")
			return
		}
		f.mu.Lock()
		_, exists := f.uploaded["/store-1/iso/|"+strings.TrimPrefix(r.Form.Get("fpath"), "/store-1/iso/")]
		f.mu.Unlock()
		if exists {
			io.WriteString(w, `{"success":0,"message":"The file already exists at the destination location. Please rename it."}`)
			return
		}
		f.ok(w, nil)
	case "/vapi/htmljs/cluster/restore/upload":
		mr, err := r.MultipartReader()
		if err != nil {
			io.WriteString(w, `{"success":0,"message":"not multipart"}`)
			return
		}
		p, err := mr.NextPart()
		if err != nil {
			io.WriteString(w, `{"success":0,"message":"no part"}`)
			return
		}
		b, _ := io.ReadAll(p)
		f.mu.Lock()
		f.field = p.FormName()
		f.uploaded[r.URL.Query().Get("path")+"|"+p.FileName()] = b
		f.mu.Unlock()
		// The console's hidden frame gets this wrapped in HTML.
		io.WriteString(w, `<pre>{"success":1,"data":"UPID:host:0:0:0:move:1:admin:"}</pre>`)
	case "/vapi/json/log/process":
		at, said := 100, ""
		if f.taskAt != nil {
			at, said = f.taskAt(r.URL.Query().Get("upid"))
		}
		f.ok(w, map[string]interface{}{"process": at, "message": said})
	case "/vapi/json/cluster/restore/upload_finish":
		f.ok(w, nil)
	case "/vapi/json/cluster/vm/41/info_brief":
		f.ok(w, map[string]interface{}{"name": "with-tools", "vtool_installed": "1", "os_distribution": "Ubuntu 22.04.5 LTS"})
	case "/vapi/json/cluster/vm/42/info_brief":
		f.ok(w, map[string]interface{}{"name": "without-tools", "vtool_installed": 0})
	case "/vapi/json/cluster/vm/43/info_brief":
		f.ok(w, map[string]interface{}{"name": "older-hci"})
	case "/vapi/json/cluster/vm/44/info_brief":
		io.WriteString(w, `{"success":0,"message":"Internal error"}`)
	case "/vapi/json/cluster/vm/45/info_brief":
		// As the lab HCI answers for a deleted VM and for one in its
		// Recycle Bin (read there on 2026-12-06).
		io.WriteString(w, `{"success":0,"message":"VM (45) does not exist.\n"}`)
	default:
		if f.probeCall(w, r) {
			return
		}
		w.WriteHeader(404)
		io.WriteString(w, `{"success":0,"message":"no such call in the fake"}`)
	}
}

func newFake(t *testing.T) (*fakeHCI, *Client) {
	f := &fakeHCI{uploaded: map[string][]byte{}}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	return f, &Client{base: srv.URL, hc: srv.Client(), csrf: "x"}
}

func TestNetworksIncludeVirtualSwitches(t *testing.T) {
	_, c := newFake(t)
	// An edge, as before.
	n, err := c.pickNetwork("DefaultEdge")
	if err != nil || n.kind != "evs" || n.groupID != "pg-1" {
		t.Fatalf("edge: %+v %v", n, err)
	}
	if v := n.nicValue("e1000", "FE:FC:FE:00:00:01", "on"); !strings.Contains(v, "peer_device_type=evs") || !strings.Contains(v, "peer_vlan_group_id=pg-1") {
		t.Errorf("edge card: %s", v)
	}
	// A virtual switch by the name people see: HCI's suffix is not needed.
	n, err = c.pickNetwork("copy-net")
	if err != nil || n.kind != "dvs" || n.evsID != "sw-temp" || n.evsName != "copy-net__c1f3bc62e0" {
		t.Fatalf("switch: %+v %v", n, err)
	}
	want := "e1000=FE:FC:FE:00:00:01,peer_device_type=dvs,peer_device_id=sw-temp,bridgename=copy-net__c1f3bc62e0,connect=on,"
	if v := n.nicValue("e1000", "FE:FC:FE:00:00:01", "on"); !strings.HasPrefix(v, want) || strings.Contains(v, "peer_vlan_group_id") {
		t.Errorf("switch card: %s", v)
	}
	// Two switches with the same visible name: refuse, and say how to choose.
	if _, err := c.pickNetwork("lab"); err == nil || !strings.Contains(err.Error(), "lab__aaaaaaaaaa") {
		t.Errorf("ambiguous switch: %v", err)
	}
	if n, err := c.pickNetwork("lab__bbbbbbbbbb"); err != nil || n.evsID != "sw-lab-b" {
		t.Errorf("full name: %+v %v", n, err)
	}
	if _, err := c.pickNetwork("nope"); err == nil || !strings.Contains(err.Error(), "copy-net") || !strings.Contains(err.Error(), "DefaultEdge") {
		t.Errorf("unknown network: %v", err)
	}
}

func TestBootImageIsUploadedOnce(t *testing.T) {
	f, c := newFake(t)
	iso := bytes.Repeat([]byte("hcimig-iso-"), 5000)
	opens := 0
	dest.SetSiteImage(func() (*dest.Image, error) {
		return &dest.Image{Name: "hcimig-site-0123456789.iso", Size: int64(len(iso)),
			Open: func() (io.ReadCloser, error) { opens++; return io.NopCloser(bytes.NewReader(iso)), nil }}, nil
	})
	t.Cleanup(func() { dest.SetSiteImage(nil); uploaded = uploadSet{} })
	d := &driver{p: map[string]string{}}
	st := &storage{ID: "store-1", Name: "DS1"}

	// Checking a destination never uploads.
	ref, err := d.isoRef(c, st, false)
	if err != nil || ref != "store-1:iso/hcimig-site-0123456789.iso,media=cdrom" || opens != 0 || len(f.uploaded) != 0 {
		t.Fatalf("check: %q %v opens=%d uploads=%d", ref, err, opens, len(f.uploaded))
	}
	// Creating the first VM uploads the manager's image, as one form field
	// named like the console's.
	ref, err = d.isoRef(c, st, true)
	if err != nil || ref != "store-1:iso/hcimig-site-0123456789.iso,media=cdrom" {
		t.Fatalf("create: %q %v", ref, err)
	}
	got := f.uploaded["/store-1/iso/|hcimig-site-0123456789.iso"]
	if !bytes.Equal(got, iso) || f.field != "filename" {
		t.Fatalf("uploaded %d bytes in field %q, want %d in \"filename\"", len(got), f.field, len(iso))
	}
	joined := strings.Join(f.calls, "\n")
	for _, c := range []string{"POST /vapi/extjs/cluster/restore/upload_init", "POST /vapi/htmljs/cluster/restore/upload", "GET /vapi/json/log/process", "POST /vapi/json/cluster/restore/upload_finish"} {
		if !strings.Contains(joined, c) {
			t.Errorf("missing call %s", c)
		}
	}
	// The second VM does not upload again, even though HCI's list has not
	// caught up yet; and once HCI lists the image, its own entry is used.
	if _, err := d.isoRef(c, st, true); err != nil || opens != 1 {
		t.Fatalf("second VM: %v, image opened %d times", err, opens)
	}
	f.isos = []string{"hcimig-site-0123456789.iso"}
	uploaded = uploadSet{}
	if ref, err := d.isoRef(c, st, true); err != nil || ref != "store-1:iso/hcimig-site-0123456789.iso,media=cdrom" || opens != 1 {
		t.Fatalf("listed image: %q %v opens=%d", ref, err, opens)
	}
	// A manager that forgot it uploaded (it was restarted) and an HCI list
	// that has not caught up: HCI says the file exists, which is success,
	// and the 200 MB image is not even opened.
	uploaded = uploadSet{}
	f.isos = nil
	before := opens
	if _, err := d.isoRef(c, st, true); err != nil {
		t.Fatalf("image already on the datastore: %v", err)
	}
	if len(f.uploaded) != 1 || opens != before {
		t.Fatalf("uploads=%d opens=%d", len(f.uploaded), opens-before)
	}
	// A new VM that waits for the upload hears so, the next one does not wait.
	uploaded = uploadSet{}
	f.uploaded = map[string][]byte{}
	var said []int
	up := func(percent int) { said = append(said, percent) }
	if _, err := d.newVMsISO(c, st, true, up); err != nil {
		t.Fatal(err)
	}
	if n := len(said); n < 3 || said[0] != 0 || said[n-2] != 100 || said[n-1] != -1 {
		t.Fatalf("said while the image went up: %v", said)
	}
	said = nil
	if _, err := d.newVMsISO(c, st, true, up); err != nil || len(said) != 0 {
		t.Fatalf("the next VM: %v, said %v", err, said)
	}
	// HCI's wrapped messages are shown as the sentence they contain.
	if got := plainMessage("\x011151msg1120未找到节点可访问目标位置，请检查存储网络domain04perlproduct03HCI"); got != "未找到节点可访问目标位置，请检查存储网络" {
		t.Errorf("plainMessage: %q", got)
	}
	if got := plainMessage("  plain text  "); got != "plain text" {
		t.Errorf("plainMessage plain: %q", got)
	}
	// An image named by hand is never uploaded: say what to do instead.
	d2 := &driver{p: map[string]string{"iso": "custom.iso"}}
	if _, err := d2.isoRef(c, st, true); err == nil || !strings.Contains(err.Error(), "custom.iso") {
		t.Errorf("named image: %v", err)
	}
}

// The tools question reads the field behind "vmTools: Running" and treats a
// missing field as "cannot tell", not as "not running".
func TestToolsRunning(t *testing.T) {
	_, c := newFake(t)
	d := &driver{p: map[string]string{}, c: c}
	var _ dest.ToolsReporter = d
	if ok, err := d.ToolsRunning(&dest.VM{ID: "41"}); err != nil || !ok {
		t.Fatalf("VM with tools: %v %v, want true", ok, err)
	}
	if ok, err := d.ToolsRunning(&dest.VM{ID: "42"}); err != nil || ok {
		t.Fatalf("VM without tools: %v %v, want false", ok, err)
	}
	if _, err := d.ToolsRunning(&dest.VM{ID: "43"}); err == nil {
		t.Fatal("an answer without the field must be an error")
	}
	if _, err := d.ToolsRunning(&dest.VM{ID: "45"}); !errors.Is(err, dest.ErrVMGone) || !strings.Contains(err.Error(), "Recycle Bin") {
		t.Fatalf("a VM HCI no longer has: %v", err)
	}
	if _, err := d.ToolsRunning(&dest.VM{ID: "44"}); err == nil || errors.Is(err, dest.ErrVMGone) {
		t.Fatal("a failed call must be an error")
	}
}

// Vista has no type of its own on HCI: it is the Windows of Server 2008,
// not the newest one a name nobody knows gets.
func TestOstypeVista(t *testing.T) {
	for os, want := range map[string]string{"Windows Vista (TM) Business": "ws0864", "Microsoft Windows XP": "wxp", "Windows Server 2008 R2": "ws0864", "Windows 8.1 Pro": "win864"} {
		if got := ostype(os); got != want {
			t.Errorf("%s: %s, want %s", os, got, want)
		}
	}
}
