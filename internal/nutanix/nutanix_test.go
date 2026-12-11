package nutanix

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hcimig/internal/iscsi/iscsitest"
	"io"
	"math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

func init() {
	tune = func(c *Client) {
		c.backoff, c.pollMin, c.pollMax = time.Millisecond, time.Millisecond, 5*time.Millisecond
	}
}

// recorder keeps every trace event and every Logf line.
type recorder struct {
	mu     sync.Mutex
	events []trace.Event
	lines  []string
	tl     *trace.Logger
}

func newRecorder() *recorder {
	r := &recorder{}
	r.tl = trace.New(trace.Options{Node: "test", Role: "source", Stderr: io.Discard, Sink: func(e *trace.Event) {
		r.mu.Lock()
		r.events = append(r.events, *e)
		r.mu.Unlock()
	}})
	return r
}

func (r *recorder) logf(format string, a ...interface{}) {
	r.mu.Lock()
	r.lines = append(r.lines, fmt.Sprintf(format, a...))
	r.mu.Unlock()
}

// all returns every event as JSON plus every log line.
func (r *recorder) all() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for i := range r.events {
		b.Write(trace.MarshalLine(&r.events[i]))
	}
	for _, l := range r.lines {
		b.WriteString(l + "\n")
	}
	return b.String()
}

func (r *recorder) steps(name, ph string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, e := range r.events {
		if e.Step == name && e.Ph == ph {
			n++
		}
	}
	return n
}

func (r *recorder) noSecret(t *testing.T) {
	t.Helper()
	s := r.all()
	if strings.Contains(s, testPass) {
		t.Fatalf("the password appears in the trail or log")
	}
	if strings.Contains(strings.ToLower(s), "basic ") && strings.Contains(s, "Authorization") {
		t.Fatalf("an Authorization header appears in the trail")
	}
}

func connectT(t *testing.T, f *fake, rec *recorder) *Client {
	t.Helper()
	cfg := Config{URL: f.srv.URL, User: testUser, Password: testPass, Insecure: true}
	if rec != nil {
		cfg.Trace, cfg.Logf = rec.tl, rec.logf
	} else {
		cfg.Logf = t.Logf
	}
	c, err := Connect(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func readAll(t *testing.T, d transfer.SourceDisk) []byte {
	t.Helper()
	out := make([]byte, d.Info().Size)
	for off := int64(0); off < int64(len(out)); off += 1 << 20 {
		end := off + 1<<20
		if end > int64(len(out)) {
			end = int64(len(out))
		}
		if _, err := d.ReadAt(out[off:end], off); err != nil && err != io.EOF {
			t.Fatalf("read %s at %d: %v", d.Info().Name, off, err)
		}
	}
	return out
}

// readParallel reads the disk the way the sender does: a few workers taking
// 1 MiB blocks in increasing order.
func readParallel(t *testing.T, d transfer.SourceDisk, workers int) []byte {
	t.Helper()
	size := d.Info().Size
	out := make([]byte, size)
	var next int64
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			buf := transfer.AlignedBuf(1 << 20)
			for {
				mu.Lock()
				off := next
				next += 1 << 20
				mu.Unlock()
				if off >= size {
					return
				}
				n, err := d.ReadAt(buf, off)
				if err != nil && err != io.EOF {
					errs <- fmt.Errorf("read at %d: %w", off, err)
					return
				}
				copy(out[off:], buf[:n])
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	return out
}

func diskData(vm *fVM, name string) []byte {
	for _, d := range vm.disks {
		if strings.ToLower(d.bus)+"."+fmt.Sprint(d.index) == name {
			return d.data
		}
	}
	return nil
}

// ---------------------------------------------------------------------------

func TestConnect(t *testing.T) {
	f := newFake(t)
	rec := newRecorder()
	c := connectT(t, f, rec)
	a := c.About()
	if a.Name != "fake-cluster" || a.Version != "6.5.2" || a.UUID != "cl-uuid" {
		t.Fatalf("about: %+v", a)
	}
	if f.count("GET "+v2Base+"/cluster") != 1 {
		t.Fatalf("calls: %v", f.calls)
	}

	// Prism Central and non-AHV clusters are refused.
	f.multicluster = true
	if _, err := Connect(Config{URL: f.srv.URL, User: testUser, Password: testPass, Insecure: true}); err == nil || !strings.Contains(err.Error(), "Prism Central") {
		t.Fatalf("Prism Central: %v", err)
	}
	f.multicluster = false
	f.hypervisors = []string{"kVMware"}
	if _, err := Connect(Config{URL: f.srv.URL, User: testUser, Password: testPass, Insecure: true}); err == nil || !strings.Contains(err.Error(), "not AHV") {
		t.Fatalf("ESXi cluster: %v", err)
	}

	// Bad configuration.
	for _, cfg := range []Config{
		{URL: "", User: "u", Password: "p"},
		{URL: "http://x", User: "u", Password: "p"},
		{URL: "https://admin:" + testPass + "@x", User: "u", Password: "p"},
		{URL: "https://x", User: "u", Password: "p", Thumbprint: "abc"},
	} {
		_, err := Connect(cfg)
		if err == nil {
			t.Fatalf("%q: accepted", cfg.URL)
		}
		if strings.Contains(err.Error(), testPass) {
			t.Fatalf("error shows the password: %v", err)
		}
	}
	rec.noSecret(t)
}

func TestDefaultPort(t *testing.T) {
	c, err := newClient(Config{URL: "prism.example", User: "u", Password: "pppppp"})
	if err != nil {
		t.Fatal(err)
	}
	if c.base != "https://prism.example:9440" {
		t.Fatal(c.base)
	}
	c, _ = newClient(Config{URL: "https://192.0.2.1:443/console/#login", User: "u", Password: "pppppp"})
	if c.base != "https://192.0.2.1:443" {
		t.Fatal(c.base)
	}
}

func TestHTTP401(t *testing.T) {
	f := newFake(t)
	rec := newRecorder()
	_, err := Connect(Config{URL: f.srv.URL, User: testUser, Password: "Wrong-" + testPass, Insecure: true, Trace: rec.tl, Logf: rec.logf})
	if err == nil {
		t.Fatal("wrong password accepted")
	}
	msg := err.Error()
	for _, want := range []string{"GET v2.0/cluster", "HTTP 401", "user name or password is wrong", "Authentication required"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("error %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, testPass) {
		t.Fatal("password in error")
	}
	if n := f.count("GET " + v2Base + "/cluster"); n != 1 {
		t.Fatalf("401 retried %d times", n)
	}
	rec.noSecret(t)
}

func TestFingerprint(t *testing.T) {
	f := newFake(t)
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	good := hex.EncodeToString(sum[:])
	c, err := Connect(Config{URL: f.srv.URL, User: testUser, Password: testPass, Thumbprint: strings.ToUpper(good[:2]) + ":" + good[2:]})
	if err != nil {
		t.Fatalf("correct pin refused: %v", err)
	}
	c.Close()

	bad := strings.Repeat("ab", 32)
	before := f.count("")
	_, err = Connect(Config{URL: f.srv.URL, User: testUser, Password: testPass, Thumbprint: bad})
	var tp *ErrThumbprint
	if !errors.As(err, &tp) || tp.Got != good {
		t.Fatalf("mismatch not refused: %v", err)
	}
	// Neither pinned nor insecure: the self-signed certificate is refused,
	// without retries.
	_, err = Connect(Config{URL: f.srv.URL, User: testUser, Password: testPass})
	if err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("unverified certificate accepted: %v", err)
	}
	if n := f.count("") - before; n != 0 {
		t.Fatalf("%d requests reached the server through a refused certificate", n)
	}
}

func TestListVMs(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.addVM(uefiVM())
	c := connectT(t, f, nil)
	vms, err := c.ListVMs()
	if err != nil {
		t.Fatal(err)
	}
	if len(vms) != 2 || vms[0].Name != "db01" || vms[1].Name != "web01" {
		t.Fatalf("%+v", vms)
	}
	w := vms[1]
	if w.UUID != legacyUUID || w.CPUs != 4 || w.MemoryMB != 4096 || w.Disks != 2 || w.DiskBytes != 12<<20+4096+3<<20 ||
		w.PowerState != "ON" || !w.PoweredOn() || w.GuestOS != "Windows Server 2019" || w.Description != "fake web01" {
		t.Fatalf("web01: %+v", w)
	}
	d := vms[0]
	if d.CPUs != 4 || d.Disks != 3 || d.DiskBytes != 5<<20 || d.PoweredOn() {
		t.Fatalf("db01 (volume-group disk and CD-ROM must not count): %+v", d)
	}
	if n := f.count("GET " + v2Base + "/vms"); n != 1 {
		t.Fatalf("%d list calls", n)
	}
	// Where it lives: the cluster's name; network names from /networks.
	if w.Cluster != "fake-cluster" || len(w.Networks) == 0 || w.Networks[0] == "" {
		t.Fatalf("web01 origin: %+v", w)
	}
	for _, n := range w.Networks {
		if _, isUUID := f.networks[n]; isUUID {
			t.Fatalf("network shown by uuid although it has a name: %v", w.Networks)
		}
	}
}

func TestInventoryLegacy(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.networks[netProd] = "Production"
	f.networks[netBackup] = "Backup"
	f.pds = []map[string]interface{}{{"name": "pd-gold", "active": true, "vms": []map[string]interface{}{{"vm_id": legacyUUID, "vm_name": "web01"}}},
		{"name": "pd-other", "active": true, "vms": []map[string]interface{}{{"vm_id": "other", "vm_name": "x"}}}}
	c := connectT(t, f, nil)
	m, err := c.Inventory(legacyUUID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Platform != "nutanix" || m.Firmware != "bios" || m.CPUs != 4 || m.MemoryMB != 4096 || m.Hostname != "web01" || m.OS != "Windows Server 2019" {
		t.Fatalf("%+v", m)
	}
	if len(m.Disks) != 2 || m.Disks[0].Name != "sata.0" || !m.Disks[0].Boot || m.Disks[1].Name != "scsi.0" || m.Disks[1].Boot ||
		m.Disks[0].Size != 3<<20 || m.Disks[1].Size != 12<<20+4096 || m.Disks[0].Path != "vd-sata-0" || m.Disks[0].Index != 0 || m.Disks[1].Index != 1 {
		t.Fatalf("disks (configured boot disk sata.0 first, CD-ROM skipped): %+v", m.Disks)
	}
	if len(m.NICs) != 2 || m.NICs[0].MAC != "50:6b:8d:aa:bb:01" || m.NICs[0].Network != "Production" || m.NICs[1].Network != "Backup" {
		t.Fatalf("nics: %+v", m.NICs)
	}
	notes := strings.Join(m.Notes, "\n")
	if !strings.Contains(notes, `protection domain "pd-gold"`) || strings.Contains(notes, "pd-other") {
		t.Fatalf("notes: %s", notes)
	}
}

func TestInventoryUEFI(t *testing.T) {
	f := newFake(t)
	f.addVM(uefiVM())
	f.vgs = []map[string]interface{}{
		{"uuid": "vg-iscsi", "name": "sqldata", "attachment_list": []map[string]interface{}{{"vm_uuid": uefiUUID}},
			"disk_list": []map[string]interface{}{{"index": 0, "vmdisk_size_bytes": 1 << 30}}},
		{"uuid": "vg-not-mine", "name": "other", "attachment_list": []map[string]interface{}{{"vm_uuid": legacyUUID}}},
	}
	c := connectT(t, f, nil)
	m, err := c.Inventory(uefiUUID)
	if err != nil {
		t.Fatal(err)
	}
	if m.Firmware != "uefi" || m.CPUs != 4 {
		t.Fatalf("%+v", m)
	}
	var names []string
	for _, d := range m.Disks {
		names = append(names, d.Name)
	}
	// No boot disk configured: lowest bus/index (SCSI before PCI) first.
	if strings.Join(names, ",") != "scsi.0,scsi.1,pci.0" || !m.Disks[0].Boot || m.Disks[0].Bus != "scsi" {
		t.Fatalf("disks: %v %+v", names, m.Disks)
	}
	if len(m.NICs) != 1 || m.NICs[0].Network != "33333333-0000-4000-8000-000000000000" {
		t.Fatalf("NIC without a network name keeps the uuid: %+v", m.NICs)
	}
	notes := strings.Join(m.Notes, "\n")
	for _, want := range []string{"volume group vg-uuid-1", `volume group "sqldata"`, "GPU", "Secure Boot"} {
		if !strings.Contains(notes, want) {
			t.Fatalf("notes lack %q:\n%s", want, notes)
		}
	}
	if strings.Contains(notes, "vg-not-mine") {
		t.Fatalf("another VM's volume group reported: %s", notes)
	}
}

// Whether the VM has a virtual TPM: the v3 VM description's vtpm_config;
// not known when the cluster has no such call or does not say.
func TestInventoryTPM(t *testing.T) {
	f := newFake(t)
	f.addVM(uefiVM())
	c := connectT(t, f, nil)
	for _, k := range []struct{ body, want string }{
		{"", ""}, // no v3 call for VMs: 404
		{`{"spec":{"resources":{"num_sockets":4}}}`, ""},
		{`{"spec":{"resources":{"vtpm_config":{"vtpm_enabled":true}}}}`, "2.0"},
		{`{"spec":{"resources":{"vtpm_config":{"vtpm_enabled":false}}}}`, "none"},
	} {
		f.mu.Lock()
		f.v3VMs = map[string]string{}
		if k.body != "" {
			f.v3VMs[uefiUUID] = k.body
		}
		f.mu.Unlock()
		m, err := c.Inventory(uefiUUID)
		if err != nil {
			t.Fatal(err)
		}
		if m.TPM != k.want {
			t.Errorf("%s: TPM %q, want %q", k.body, m.TPM, k.want)
		}
	}
}

func Test5xxRetried(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	rec := newRecorder()
	// The first /cluster answer is a 500 whose body echoes the password:
	// retried, and the password never reaches the trail.
	f.failNext("GET", v2Base+"/cluster", 500, 1, `{"message":"internal error for admin password `+testPass+`"}`)
	c := connectT(t, f, rec)
	f.failNext("GET", v2Base+"/vms/"+legacyUUID, 503, 2, `{"message":"Service Unavailable"}`)
	if _, err := c.Inventory(legacyUUID); err != nil {
		t.Fatal(err)
	}
	if n := f.count("GET " + v2Base + "/vms/" + legacyUUID); n != 3 {
		t.Fatalf("%d calls, want 3", n)
	}
	// A permanent 5xx gives up with the call and the message.
	f.failNext("GET", v2Base+"/vms/"+legacyUUID, 502, 100, `{"message":"bad gateway"}`)
	_, err := c.Inventory(legacyUUID)
	if err == nil || !strings.Contains(err.Error(), "GET v2.0/vms/"+legacyUUID) || !strings.Contains(err.Error(), "HTTP 502") ||
		!strings.Contains(err.Error(), "bad gateway") || !strings.Contains(err.Error(), "giving up after 6 attempts") {
		t.Fatalf("%v", err)
	}
	rec.noSecret(t)
	if !strings.Contains(rec.all(), `"step":"api.nutanix"`) {
		t.Fatal("no api.nutanix events")
	}
}

func checkClean(t *testing.T, f *fake) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, sn := range f.snaps {
		if strings.HasPrefix(sn.name, Prefix) {
			t.Errorf("snapshot %q left behind", sn.name)
		}
	}
	for _, vg := range f.vgroups {
		if strings.HasPrefix(vg.name, Prefix) {
			t.Errorf("volume group %q left behind", vg.name)
		}
	}
	for _, im := range f.images {
		if strings.HasPrefix(im.name, Prefix) {
			t.Errorf("image %q left behind", im.name)
		}
	}
}

func TestSessionFull(t *testing.T) {
	f := newFake(t)
	vm := legacyVM()
	f.addVM(vm)
	rec := newRecorder()
	c := connectT(t, f, rec)
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	s, err := c.Open(legacyUUID, Options{Trace: rec.tl, Logf: rec.logf, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if s.SnapshotName() != "hcimig-6a1b2c3d-20261201T100000Z" {
		t.Fatal(s.SnapshotName())
	}
	if got := strings.Join(s.ImageNames(), ","); got != "hcimig-6a1b2c3d-20261201T100000Z-scsi.0,hcimig-6a1b2c3d-20261201T100000Z-sata.0" {
		t.Fatal(got)
	}
	if f.snapCount() != 1 || f.imageCount() != 2 {
		t.Fatalf("%d snapshots, %d images", f.snapCount(), f.imageCount())
	}
	m := s.Machine
	if len(s.Disks) != 2 || s.Disks[0].Info().Name != "sata.0" || !s.Disks[0].Info().Boot || s.Disks[0].Info().Table != "mbr" || !s.Disks[0].Info().Bootable {
		t.Fatalf("%+v", m.Disks)
	}
	// The snapshot froze the disks: later writes to the VM are not seen.
	orig := map[string][]byte{}
	for _, d := range vm.disks {
		if !d.cdrom {
			orig[d.bus+"."+fmt.Sprint(d.index)] = append([]byte(nil), d.data...)
			f.mu.Lock()
			for i := 0; i < len(d.data); i += 4096 {
				d.data[i] ^= 0xff
			}
			f.mu.Unlock()
		}
	}
	for _, d := range s.Disks {
		if !d.(*Disk).Ranged() {
			t.Fatal("ranged server read as a stream")
		}
		got := readParallel(t, d, 4)
		if !bytes.Equal(got, orig[d.Info().Name]) {
			t.Fatalf("disk %s differs from the snapshot content", d.Info().Name)
		}
		// Random ranged reads, including the unaligned tail.
		r := rand.New(rand.NewSource(9))
		for i := 0; i < 50; i++ {
			off := r.Int63n(d.Info().Size)
			n := 1 + r.Intn(3<<20)
			buf := make([]byte, n)
			k, err := d.ReadAt(buf, off)
			if err != nil && err != io.EOF {
				t.Fatal(err)
			}
			if !bytes.Equal(buf[:k], orig[d.Info().Name][off:off+int64(k)]) {
				t.Fatalf("disk %s: %d bytes at %d differ", d.Info().Name, n, off)
			}
			if off+int64(n) > d.Info().Size && err != io.EOF {
				t.Fatalf("read past the end without EOF")
			}
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	checkClean(t, f)
	if _, err := s.Disks[0].ReadAt(make([]byte, 10), 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("read after close: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal("second Close:", err)
	}
	if f.count("DELETE "+v2Base+"/images/") != 2 || f.count("DELETE "+v2Base+"/snapshots/") != 1 {
		t.Fatalf("calls: %v", f.calls)
	}
	if rec.steps("source.snapshot", trace.PhOK) != 1 || rec.steps("source.image", trace.PhOK) != 2 || rec.steps("source.snapshot-remove", trace.PhOK) != 1 {
		t.Fatalf("steps missing:\n%s", rec.all())
	}
	all := rec.all()
	for _, want := range []string{`"step":"nutanix.read"`, `"task":`, `"state":"SUCCEEDED"`, `"path":"v2.0/snapshots"`} {
		if !strings.Contains(all, want) {
			t.Fatalf("trail lacks %s", want)
		}
	}
	// Query values (vm uuid filters, include flags) are not in the trail
	// as part of the path.
	if strings.Contains(all, "include_vm_disk_config=true") {
		t.Fatal("query values in the trail")
	}
	rec.noSecret(t)
}

func TestPoweredOffStillSnapshotted(t *testing.T) {
	f := newFake(t)
	f.addVM(uefiVM())
	c := connectT(t, f, nil)
	s, err := c.Open(uefiUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if f.count("POST "+v2Base+"/snapshots") != 1 || len(s.Disks) != 3 {
		t.Fatalf("powered-off VM: %v, %d disks", f.calls, len(s.Disks))
	}
	if s.Machine.Firmware != "uefi" || s.Disks[0].Info().Name != "scsi.0" {
		t.Fatalf("%+v", s.Machine)
	}
	for _, d := range s.Disks {
		if !bytes.Equal(readAll(t, d), diskData(uefiVM(), d.Info().Name)) {
			t.Fatalf("disk %s differs", d.Info().Name)
		}
	}
	s.Close()
	checkClean(t, f)
}

func TestRangeIgnoredStreaming(t *testing.T) {
	old := streamWindow
	streamWindow = 4 // 4 MiB kept behind the stream position
	defer func() { streamWindow = old }()
	for _, noLen := range []bool{false, true} {
		t.Run(fmt.Sprintf("noContentLength=%v", noLen), func(t *testing.T) {
			f := newFake(t)
			f.ignoreRange, f.noLength = true, noLen
			vm := legacyVM()
			f.addVM(vm)
			rec := newRecorder()
			c := connectT(t, f, rec)
			s, err := c.Open(legacyUUID, Options{Trace: rec.tl, Logf: rec.logf})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var big *Disk
			for _, d := range s.Disks {
				dd := d.(*Disk)
				if dd.Ranged() {
					t.Fatal("Range-ignoring server not detected")
				}
				if d.Info().Name == "scsi.0" {
					big = dd
				}
			}
			want := diskData(vm, "scsi.0")
			if !bytes.Equal(readParallel(t, big, 4), want) {
				t.Fatal("streamed bytes differ")
			}
			// Backward seek far behind the window: the stream restarts and
			// still returns the right bytes. The parallel readers above can
			// leave the stream anywhere (one of them may have restarted it
			// near the start), so it is first moved to the end.
			if _, err := big.ReadAt(make([]byte, 4096), int64(len(want))-8192); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			gets := f.streamGETs
			f.mu.Unlock()
			buf := make([]byte, 100000)
			if _, err := big.ReadAt(buf, 4096); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(buf, want[4096:4096+len(buf)]) {
				t.Fatal("bytes after a backward seek differ")
			}
			f.mu.Lock()
			newGETs := f.streamGETs - gets
			f.mu.Unlock()
			if newGETs != 1 {
				t.Fatalf("backward seek: %d new stream requests, want 1", newGETs)
			}
			// A read larger than the kept window, unaligned.
			large := make([]byte, 6<<20+333)
			if _, err := big.ReadAt(large, 1234567); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(large, want[1234567:1234567+len(large)]) {
				t.Fatal("large unaligned streamed read differs")
			}
			// Then the tail, crossing the end.
			tail := make([]byte, 8192)
			n, err := big.ReadAt(tail, int64(len(want))-4096)
			if n != 4096 || err != io.EOF || !bytes.Equal(tail[:n], want[len(want)-4096:]) {
				t.Fatalf("tail: n=%d err=%v", n, err)
			}
			if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "ignored HTTP Range") {
				t.Fatalf("no note: %v", s.Machine.Notes)
			}
			if !strings.Contains(rec.all(), "restarting the stream") {
				t.Fatal("restart not in the trail")
			}
			s.Close()
			checkClean(t, f)
			rec.noSecret(t)
		})
	}
}

func TestRangeIgnoredLater(t *testing.T) {
	f := newFake(t)
	f.ignoreRangeAt = 2 // the two probes work, later ranged requests get 200 with the whole image
	vm := legacyVM()
	f.addVM(vm)
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, d := range s.Disks {
		if !bytes.Equal(readParallel(t, d, 3), diskData(vm, d.Info().Name)) {
			t.Fatalf("disk %s differs after switching to streaming", d.Info().Name)
		}
	}
	streamed := 0
	for _, d := range s.Disks {
		if !d.(*Disk).Ranged() {
			streamed++
		}
	}
	if streamed == 0 {
		t.Fatal("no disk switched to streaming")
	}
}

func TestTaskFailure(t *testing.T) {
	t.Run("snapshot", func(t *testing.T) {
		f := newFake(t)
		f.addVM(legacyVM())
		f.snapTaskFail = "Failed to snapshot VM: insufficient space"
		c := connectT(t, f, nil)
		_, err := c.Open(legacyUUID, Options{})
		if err == nil {
			t.Fatal("no error")
		}
		for _, want := range []string{"creating snapshot", "ended FAILED", "insufficient space", "error code 7"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("%q lacks %q", err, want)
			}
		}
		checkClean(t, f)
	})
	t.Run("image", func(t *testing.T) {
		f := newFake(t)
		f.addVM(legacyVM())
		f.imageTaskFail = "Image create failed"
		rec := newRecorder()
		c := connectT(t, f, rec)
		_, err := c.Open(legacyUUID, Options{Trace: rec.tl})
		if err == nil || !strings.Contains(err.Error(), "creating image") || !strings.Contains(err.Error(), "Image create failed") {
			t.Fatalf("%v", err)
		}
		checkClean(t, f)
		if f.count("DELETE "+v2Base+"/snapshots/") != 1 {
			t.Fatal("snapshot not deleted after the image failed")
		}
		if rec.steps("source.image", trace.PhFail) != 1 || rec.steps("source.snapshot-remove", trace.PhOK) != 1 {
			t.Fatalf("steps:\n%s", rec.all())
		}
	})
}

func TestTaskTimeout(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.snapTaskNever = true // the snapshot exists, its task never ends
	c := connectT(t, f, nil)
	_, err := c.Open(legacyUUID, Options{TaskTimeout: 100 * time.Millisecond})
	var te *TaskError
	if !errors.As(err, &te) || !te.TimedOut || !strings.Contains(err.Error(), "still RUNNING") {
		t.Fatalf("%v", err)
	}
	checkClean(t, f)
}

func TestImageSizeMismatch(t *testing.T) {
	f := newFake(t)
	vm := legacyVM()
	f.addVM(vm)
	c := connectT(t, f, nil)
	// The cluster's image comes out one sector shorter than the disk.
	f.hook = func(method, path string) {
		if method == "GET" && strings.HasPrefix(path, v2Base+"/images/") {
			f.mu.Lock()
			for _, im := range f.images {
				if len(im.data) == 3<<20 {
					im.data = im.data[:len(im.data)-512]
				}
			}
			f.mu.Unlock()
		}
	}
	_, err := c.Open(legacyUUID, Options{})
	if err == nil || !strings.Contains(err.Error(), fmt.Sprint(3<<20-512)) || !strings.Contains(err.Error(), fmt.Sprint(3<<20)) {
		t.Fatalf("%v", err)
	}
	checkClean(t, f)
}

func TestCleanupAfterReadError(t *testing.T) {
	// No reading ahead: what the look at the disks at Open set going must
	// not answer the read below from memory before the fault is in place.
	readAhead = false
	defer func() { readAhead = true }()
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.fileFail = func(off int64) int {
		if off >= 8<<20 {
			return 404
		}
		return 0
	}
	f.mu.Unlock()
	var big transfer.SourceDisk
	for _, d := range s.Disks {
		if d.Info().Name == "scsi.0" {
			big = d
		}
	}
	_, err = big.ReadAt(make([]byte, 1<<20), 9<<20)
	if err == nil || !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "scsi.0") || !strings.Contains(err.Error(), "image") {
		t.Fatalf("%v", err)
	}
	// A transient error is retried.
	var fails int
	f.mu.Lock()
	f.fileFail = func(off int64) int {
		if fails < 2 {
			fails++
			return 503
		}
		return 0
	}
	f.mu.Unlock()
	if _, err := big.ReadAt(make([]byte, 4096), 10<<20); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	checkClean(t, f)
}

func TestCloseReportsWhatRemains(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	var stuck string
	for id, im := range f.images {
		if strings.HasSuffix(im.name, "-sata.0") {
			stuck = id
			f.deleteFail[id] = 403
		}
	}
	f.mu.Unlock()
	err = s.Close()
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"NOT REMOVED", s.SnapshotName() + "-sata.0", stuck, "HTTP 403"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%q lacks %q", err, want)
		}
	}
	if f.snapCount() != 0 || f.imageCount() != 1 {
		t.Fatalf("the rest must still be removed: %d snapshots, %d images", f.snapCount(), f.imageCount())
	}
}

func TestCancelDuringRead(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	rec := newRecorder()
	c := connectT(t, f, rec)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := c.OpenContext(ctx, legacyUUID, Options{Trace: rec.tl})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Disks[1].ReadAt(make([]byte, 1<<20), 0); err != nil {
		t.Fatal(err)
	}
	cancel()
	// The session closes itself; Close waits for that and reports it.
	deadline := time.Now().Add(10 * time.Second)
	for f.snapCount()+f.imageCount() > 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	checkClean(t, f)
	if _, err := s.Disks[1].ReadAt(make([]byte, 10), 0); !errors.Is(err, ErrClosed) {
		t.Fatalf("read after cancel: %v", err)
	}
	if rec.steps("source.snapshot-remove", trace.PhOK) != 1 {
		t.Fatal("no source.snapshot-remove")
	}
}

func TestCancelDuringOpen(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.imageTaskNever = true
	c := connectT(t, f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	f.hook = func(method, path string) {
		if method == "POST" && path == v2Base+"/images" {
			go func() { time.Sleep(20 * time.Millisecond); cancel() }()
		}
	}
	_, err := c.OpenContext(ctx, legacyUUID, Options{})
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	checkClean(t, f)
}

func TestCancelDuringStream(t *testing.T) {
	f := newFake(t)
	f.ignoreRange = true
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := c.OpenContext(ctx, legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var big transfer.SourceDisk
	for _, d := range s.Disks {
		if d.Info().Name == "scsi.0" {
			big = d
		}
	}
	if _, err := big.ReadAt(make([]byte, 1<<20), 0); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	checkClean(t, f)
	if _, err := big.ReadAt(make([]byte, 1<<20), 2<<20); !errors.Is(err, ErrClosed) {
		t.Fatalf("%v", err)
	}
}

func TestLeftovers(t *testing.T) {
	f := newFake(t)
	f.addVM(legacyVM())
	f.addVM(uefiVM())
	f.ignoreVMFilter = true // prove the vm_create_spec check, not only the server's filter
	mine := NamePrefix(legacyUUID) + "20250101T000000Z"
	other := NamePrefix(uefiUUID) + "20250101T000000Z"
	// Same short id as legacyUUID, different VM.
	twin := "6a1b2c3d-9999-4999-8999-999999999999"
	f.mu.Lock()
	f.snaps["s-mine"] = &fSnap{uuid: "s-mine", name: mine, vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.snaps["s-user"] = &fSnap{uuid: "s-user", name: "nightly-backup", vm: legacyUUID, spec: map[string]interface{}{"uuid": legacyUUID}}
	f.snaps["s-other"] = &fSnap{uuid: "s-other", name: other, vm: uefiUUID, spec: map[string]interface{}{"uuid": uefiUUID}}
	f.snaps["s-twin"] = &fSnap{uuid: "s-twin", name: NamePrefix(twin) + "20250101T000000Z", vm: twin, spec: map[string]interface{}{"uuid": twin}}
	f.images["i-mine"] = &fImage{uuid: "i-mine", name: mine + "-scsi.0", annotation: annotation(legacyUUID, "web01", "scsi.0")}
	f.images["i-twin"] = &fImage{uuid: "i-twin", name: NamePrefix(twin) + "20250101T000000Z-scsi.0", annotation: annotation(twin, "web02", "scsi.0")}
	f.images["i-other"] = &fImage{uuid: "i-other", name: other + "-scsi.0", annotation: annotation(uefiUUID, "db01", "scsi.0")}
	f.images["i-user"] = &fImage{uuid: "i-user", name: "ubuntu-22.04"}
	f.images["i-noanno"] = &fImage{uuid: "i-noanno", name: mine + "-sata.0"}
	f.mu.Unlock()
	rec := newRecorder()
	c := connectT(t, f, rec)
	s, err := c.Open(legacyUUID, Options{Logf: rec.logf, Trace: rec.tl})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	for _, gone := range []string{"s-mine"} {
		if f.snaps[gone] != nil {
			t.Errorf("leftover snapshot %s not removed", gone)
		}
	}
	for _, keep := range []string{"s-user", "s-other", "s-twin"} {
		if f.snaps[keep] == nil {
			t.Errorf("snapshot %s removed", keep)
		}
	}
	if f.images["i-mine"] != nil {
		t.Error("leftover image not removed")
	}
	for _, keep := range []string{"i-twin", "i-other", "i-user", "i-noanno"} {
		if f.images[keep] == nil {
			t.Errorf("image %s removed", keep)
		}
	}
	f.mu.Unlock()
	if !strings.Contains(rec.all(), "removing leftover snapshot") || !strings.Contains(rec.all(), "removing leftover image") {
		t.Fatalf("leftover removal not logged:\n%s", rec.all())
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.snaps) + len(f.images)
	f.mu.Unlock()
	if n != 7 {
		t.Fatalf("%d objects remain, want the 7 that are not this session's", n)
	}
}

func TestErrorMessages(t *testing.T) {
	cases := map[string]string{
		`{"message":"VM not found","error_code":{"code":1202,"help_url":"x"}}`:                                             "VM not found; error code 1202",
		`{"api_version":"3.1","code":404,"state":"ERROR","message_list":[{"message":"gone","reason":"ENTITY_NOT_FOUND"}]}`: "gone (ENTITY_NOT_FOUND)",
		`<html>Bad Gateway</html>`: "<html>Bad Gateway</html>",
		``:                         "(empty body)",
	}
	for in, want := range cases {
		if got := errorMessage([]byte(in)); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
	e := &APIError{Method: "GET", Path: "v2.0/vms", Status: 500, Message: "password=" + testPass}
	trace.Secret(testPass)
	if strings.Contains(e.Error(), testPass) {
		t.Fatal(e.Error())
	}
}

// A source VM is switched off through Prism: the guest is asked first; a
// guest that does not answer is powered off; a VM that is off is left.
func TestShutdownThroughPrism(t *testing.T) {
	old := powerPoll
	powerPoll = 5 * time.Millisecond
	defer func() { powerPoll = old }()
	f := newFake(t)
	f.addVM(legacyVM())
	c := connectT(t, f, nil)
	ctx := context.Background()
	calls := func() string {
		f.mu.Lock()
		defer f.mu.Unlock()
		s := strings.Join(f.powerCalls, ",")
		f.powerCalls = nil
		return s
	}
	set := func(power string, ignore bool) {
		f.mu.Lock()
		f.vms[legacyUUID].power, f.ignoreACPI = power, ignore
		f.mu.Unlock()
	}
	set("on", false)
	if err := c.Shutdown(ctx, legacyUUID, time.Second); err != nil {
		t.Fatal(err)
	}
	if got := calls(); got != "ACPI_SHUTDOWN" {
		t.Fatalf("a guest that answers is only asked: %s", got)
	}
	set("on", true)
	if err := c.Shutdown(ctx, legacyUUID, 30*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got := calls(); got != "ACPI_SHUTDOWN,OFF" {
		t.Fatalf("a guest that does not answer is powered off: %s", got)
	}
	if err := c.Shutdown(ctx, legacyUUID, time.Second); err != nil || calls() != "" {
		t.Fatalf("a VM that is off is left alone: %v", err)
	}
	if err := c.Shutdown(ctx, "no-such-vm", time.Second); err == nil {
		t.Fatal("an unknown VM must be an error")
	}
}

// A real cluster (AOS, 2026-12-09) answered GET v2.0/snapshots/{uuid}
// without vm_disk_info in vm_create_spec: the create-spec shape lists the
// disks as vm_disks, possibly with the address under vm_disk_clone.
func TestSnapshotSpecShapes(t *testing.T) {
	for _, shape := range []string{"real", "vm_disks", "clone", "nobus", "byvmdisk"} {
		t.Run(shape, func(t *testing.T) {
			f := newFake(t)
			f.snapShape = shape
			f.addVM(uefiVM())
			c := connectT(t, f, nil)
			s, err := c.Open(uefiUUID, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if len(s.Disks) != 3 {
				t.Fatalf("%d disks", len(s.Disks))
			}
			for _, d := range s.Disks {
				if !bytes.Equal(readAll(t, d), diskData(uefiVM(), d.Info().Name)) {
					t.Fatalf("disk %s differs", d.Info().Name)
				}
			}
			s.Close()
			checkClean(t, f)
		})
	}
	t.Run("real-without-group", func(t *testing.T) {
		f := newFake(t)
		f.snapShape, f.noGroup = "real", true
		f.addVM(uefiVM())
		c := connectT(t, f, nil)
		_, err := c.Open(uefiUUID, Options{})
		if err == nil || !strings.Contains(err.Error(), "copy the running disk") {
			t.Fatalf("a live vmdisk without a snapshot group must be refused: %v", err)
		}
		if f.count("POST "+v2Base+"/images") != 0 {
			t.Fatalf("an image was asked for: %v", f.calls)
		}
		checkClean(t, f)
	})
	t.Run("none", func(t *testing.T) {
		f := newFake(t)
		f.snapShape = "none"
		f.addVM(uefiVM())
		c := connectT(t, f, nil)
		_, err := c.Open(uefiUUID, Options{})
		if err == nil || !strings.Contains(err.Error(), "lists no disks") || !strings.Contains(err.Error(), `"vm_nics"`) {
			t.Fatalf("want the error to show what the cluster sent: %v", err)
		}
		checkClean(t, f)
	})
}

// Prism ignoring Range (seen on AOS 7.3.0.6): opening a disk whose last
// partition starts near its end must not stream the whole disk and then
// start again from byte 0 for the copy.
func TestRangeIgnoredOpenStaysNearStart(t *testing.T) {
	oldW, oldL := streamWindow, probeStreamLimit
	streamWindow, probeStreamLimit = 4, 2<<20 // 4 MiB window, checks see 2 MiB
	defer func() { streamWindow, probeStreamLimit = oldW, oldL }()
	f := newFake(t)
	f.ignoreRange = true
	vm := legacyVM()
	d0 := vm.disks[1].data // scsi.0, 12 MiB: MBR with a partition at 1 MiB and one at 11 MiB (BitLocker)
	d0[510], d0[511] = 0x55, 0xaa
	for i, lba := range []uint32{2048, 11 * 2048} {
		e := d0[446+i*16:]
		e[4] = 0x07
		binary.LittleEndian.PutUint32(e[8:], lba)
		binary.LittleEndian.PutUint32(e[12:], 1024)
	}
	copy(d0[11<<20+3:], "-FVE-FS-")
	f.addVM(vm)
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var big *Disk
	for _, d := range s.Disks {
		if d.Info().Name == "scsi.0" {
			big = d.(*Disk)
		}
	}
	if big.Info().Encrypted != "" {
		t.Fatalf("the partition beyond the limit was read: %q", big.Info().Encrypted)
	}
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "were not checked for BitLocker") {
		t.Fatalf("no note: %v", s.Machine.Notes)
	}
	f.mu.Lock()
	gets := f.streamGETs
	f.mu.Unlock()
	buf := make([]byte, 1<<20)
	if _, err := big.ReadAt(buf, 0); err != nil || !bytes.Equal(buf, d0[:len(buf)]) {
		t.Fatalf("read at 0: %v", err)
	}
	f.mu.Lock()
	again := f.streamGETs - gets
	f.mu.Unlock()
	if again != 0 {
		t.Fatalf("the copy's first read restarted the stream (%d new requests): opening went too far", again)
	}
	s.Close()
	checkClean(t, f)
}

// iscsiFake makes the fake cluster report a Data Services IP and serve
// every volume group it opens from an iscsitest target that redirects, as
// Nutanix does, from the Data Services IP to a controller VM address. The
// returned dial maps those two made-up addresses to the fake's listeners.
func iscsiFake(t *testing.T, f *fake) (dial func(ctx context.Context, addr string) (net.Conn, error), last func() *iscsitest.Target) {
	f.mu.Lock()
	f.dsip = "192.0.2.19"
	var tg *iscsitest.Target
	f.onVGOpen = func(vg *fVG) {
		luns := map[uint64][]byte{}
		for i, d := range vg.disks {
			luns[uint64(i)] = d
		}
		tg = iscsitest.Start(t, iscsitest.Config{TargetName: "iqn.2010-06.com.nutanix:" + vg.target + "-tgt0", LUNs: luns,
			RedirectFrom: true, RedirectAddress: "192.0.2.21:3260,1"})
	}
	f.mu.Unlock()
	dial = func(ctx context.Context, addr string) (net.Conn, error) {
		f.mu.Lock()
		cur := tg
		f.mu.Unlock()
		if cur == nil {
			return nil, fmt.Errorf("no fake target yet for %s", addr)
		}
		to := map[string]string{"192.0.2.19:3260": cur.Addr(), "192.0.2.21:3260": cur.TargetAddr()}[addr]
		if to == "" {
			return nil, fmt.Errorf("unexpected iSCSI address %s", addr)
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", to)
	}
	return dial, func() *iscsitest.Target { f.mu.Lock(); defer f.mu.Unlock(); return tg }
}

// The cluster has a Data Services IP: the disks are read over iSCSI from a
// volume group of the snapshot, every byte the same as the snapshot, in
// parallel and in any order; Close logs out, closes the volume group for
// our initiator and deletes it, then the snapshot.
func TestISCSIRoute(t *testing.T) {
	f := newFake(t)
	f.snapShape = "real"
	vm := legacyVM()
	f.addVM(vm)
	dial, last := iscsiFake(t, f)
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{Owner: "0a0b0c0d", ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !strings.Contains(strings.Join(s.Machine.Notes, "\n"), "disks read through iSCSI from a temporary volume group (Data Services IP 192.0.2.19)") {
		t.Fatalf("route not said: %v", s.Machine.Notes)
	}
	if f.count("POST "+v2Base+"/images") != 0 {
		t.Fatalf("an image was made although iSCSI works: %v", f.calls)
	}
	for _, d := range s.Disks {
		dd := d.(*Disk)
		if dd.blk == nil {
			t.Fatalf("disk %s not read over iSCSI", d.Info().Name)
		}
		want := diskData(vm, d.Info().Name)
		if !bytes.Equal(readParallel(t, dd, 6), want) {
			t.Fatalf("disk %s differs", d.Info().Name)
		}
		tail := make([]byte, 8192)
		if n, err := dd.ReadAt(tail, int64(len(want))-4096); n != 4096 || err != io.EOF || !bytes.Equal(tail[:n], want[len(want)-4096:]) {
			t.Fatalf("tail of %s: n=%d err=%v", d.Info().Name, n, err)
		}
	}
	tg := last()
	if names := tg.InitiatorNames(); len(names) != 1 || !strings.HasPrefix(names[0], "iqn.2026-12.org.hcimig:"+ShortID(legacyUUID)+"-") {
		t.Fatalf("initiator names %v", names)
	}
	if tg.Redirects() == 0 {
		t.Fatal("the Data Services IP's redirect was not followed")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if tg.Logouts() == 0 {
		t.Fatal("no iSCSI logout at Close")
	}
	checkClean(t, f)
}

// Anything on the iSCSI way failing (port not reachable, Prism refusing
// the volume group) falls back to the image download, says why, and
// leaves no volume group behind.
func TestISCSIFallsBack(t *testing.T) {
	for _, tc := range []struct {
		name, why string
		set       func(f *fake)
		dial      bool
	}{
		{"no data services ip", "no iSCSI Data Services IP", func(f *fake) { f.dsip = "" }, true},
		{"port not reachable", "iSCSI login to 192.0.2.19:3260", func(f *fake) {}, false},
		{"volume group refused", "creating volume group", func(f *fake) { f.vgFail = "kPermissionDenied" }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.snapShape = "real"
			vm := legacyVM()
			f.addVM(vm)
			dial, _ := iscsiFake(t, f)
			f.mu.Lock()
			tc.set(f)
			f.mu.Unlock()
			if !tc.dial {
				dial = func(ctx context.Context, addr string) (net.Conn, error) {
					return nil, fmt.Errorf("dial tcp %s: connection refused", addr)
				}
			}
			c := connectT(t, f, nil)
			s, err := c.Open(legacyUUID, Options{ISCSIDial: dial})
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(s.Machine.Notes, "\n")
			if !strings.Contains(notes, "disks read through the image download, because iSCSI could not be used") || !strings.Contains(notes, tc.why) {
				t.Fatalf("fallback not said with its reason %q: %v", tc.why, s.Machine.Notes)
			}
			f.mu.Lock()
			nvg := len(f.vgroups)
			f.mu.Unlock()
			if nvg != 0 {
				t.Fatalf("%d volume group(s) left after the fallback", nvg)
			}
			for _, d := range s.Disks {
				if !bytes.Equal(readAll(t, d.(*Disk)), diskData(vm, d.Info().Name)) {
					t.Fatalf("disk %s differs", d.Info().Name)
				}
			}
			s.Close()
			checkClean(t, f)
		})
	}
}

// A volume group left by an interrupted run (still open for our initiator)
// is closed and removed by the next Open; one attached to anyone else is
// not ours to cut off and stays.
func TestISCSILeftovers(t *testing.T) {
	f := newFake(t)
	f.snapShape = "real"
	vm := legacyVM()
	f.addVM(vm)
	dial, _ := iscsiFake(t, f)
	prefix := NamePrefix(legacyUUID)
	f.mu.Lock()
	f.vgroups["old-1"] = &fVG{uuid: "old-1", name: prefix + "20261201T000000Z", desc: vgAnnotation(legacyUUID, vm.name),
		target: "volumegroup-old-1", disks: [][]byte{make([]byte, 4096)}, attached: []string{"iqn.2026-12.org.hcimig:x-old"}}
	f.vgroups["foreign"] = &fVG{uuid: "foreign", name: "pvc-1234", desc: "kubernetes", target: "volumegroup-foreign",
		disks: [][]byte{make([]byte, 4096)}, attached: []string{"iqn.1994-05.com.example:node1"}}
	f.mu.Unlock()
	c := connectT(t, f, nil)
	s, err := c.Open(legacyUUID, Options{ISCSIDial: dial})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	f.mu.Lock()
	_, old := f.vgroups["old-1"]
	fg := f.vgroups["foreign"]
	f.mu.Unlock()
	if old {
		t.Fatal("the leftover volume group was not removed")
	}
	if fg == nil || len(fg.attached) != 1 {
		t.Fatal("a volume group that is not hcimig's was touched")
	}
	checkClean(t, f)
}

// The cluster serves a volume group from a controller VM this machine
// cannot reach: the reader drops it and makes a new one, which the cluster
// serves from another; after vgTries unreachable ones it falls back.
func TestISCSIRetriesOtherCVM(t *testing.T) {
	for _, tc := range []struct {
		name     string
		badFirst int // how many volume groups land on the unreachable CVM
		iscsi    bool
	}{{"second lands elsewhere", 1, true}, {"all land on it", 99, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.snapShape = "real"
			vm := legacyVM()
			f.addVM(vm)
			f.mu.Lock()
			f.dsip = "192.0.2.19"
			var tg *iscsitest.Target
			made := 0
			f.onVGOpen = func(vg *fVG) {
				made++
				red := "192.0.2.23:3205,1"
				if made <= tc.badFirst {
					red = "192.0.2.21:3205,1"
				}
				luns := map[uint64][]byte{}
				for i, d := range vg.disks {
					luns[uint64(i)] = d
				}
				tg = iscsitest.Start(t, iscsitest.Config{TargetName: "iqn.2010-06.com.nutanix:" + vg.target + "-tgt0", LUNs: luns,
					Redirect: true, RedirectAddress: red})
			}
			f.mu.Unlock()
			dial := func(ctx context.Context, addr string) (net.Conn, error) {
				f.mu.Lock()
				cur := tg
				f.mu.Unlock()
				to := map[string]string{"192.0.2.19:3260": cur.Addr(), "192.0.2.23:3205": cur.TargetAddr()}[addr]
				if to == "" {
					return nil, fmt.Errorf("dial tcp %s: connection refused", addr)
				}
				var d net.Dialer
				return d.DialContext(ctx, "tcp", to)
			}
			c := connectT(t, f, nil)
			s, err := c.Open(legacyUUID, Options{ISCSIDial: dial})
			if err != nil {
				t.Fatal(err)
			}
			notes := strings.Join(s.Machine.Notes, "\n")
			got := strings.Contains(notes, "disks read through iSCSI")
			if got != tc.iscsi {
				t.Fatalf("iSCSI used=%v, want %v: %v", got, tc.iscsi, s.Machine.Notes)
			}
			if !tc.iscsi && (made != vgTries || !strings.Contains(notes, "3 volume groups tried; controller VM(s) 192.0.2.21:3205 could not be reached")) {
				t.Fatalf("made %d volume groups; notes %v", made, s.Machine.Notes)
			}
			if tc.iscsi && made != 2 {
				t.Fatalf("made %d volume groups, want 2", made)
			}
			for _, d := range s.Disks {
				if !bytes.Equal(readAll(t, d.(*Disk)), diskData(vm, d.Info().Name)) {
					t.Fatalf("disk %s differs", d.Info().Name)
				}
			}
			s.Close()
			checkClean(t, f)
		})
	}
}
