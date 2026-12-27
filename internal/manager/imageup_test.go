package manager

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// imageDriver makes a VM once its boot image is there, and says so step by step.
type imageDriver struct {
	autoDriver
	step chan int
}

func (d imageDriver) Create(s *dest.VMSpec) (*dest.VM, error) {
	for p := range d.step {
		s.ImageUp(p)
	}
	return d.autoDriver.Create(s)
}

// The first new VM on a destination waits for the upload of the boot image, and the
// machine stood on "new" for minutes without a word.
func TestTheWaitForTheBootImageIsSaid(t *testing.T) {
	created := 0
	drv := imageDriver{autoDriver{created: &created}, make(chan int)}
	dest.Register("image-test", func(map[string]string) (dest.Driver, error) { return drv, nil })
	m, srv := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Dests["scp-a"] = &Destination{Name: "scp-a", Driver: "image-test"}
	m.Nodes["s1"] = &Node{ID: "s1", Kind: "agent", Name: "s1", LastSeen: time.Now(), wake: make(chan struct{}, 1),
		Machine: &inventory.Machine{Hostname: "s1", Platform: "linux", OS: "Debian GNU/Linux 12", Firmware: "bios", CPUs: 1, MemoryMB: 1024,
			Disks: []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true}}}}
	m.mu.Unlock()
	j, err := m.CreateJob(&Job{SourceNode: "s1", Destination: "scp-a"})
	if err != nil {
		t.Fatal(err)
	}
	// A person's own order to create it: the same wait, and the page may not offer it again.
	ended := make(chan error, 1)
	go func() { ended <- m.Action(j.ID, "provision", "") }()
	seen := func() (state, status, detail string, up *ImageUp) {
		t.Helper()
		code, got := api(t, m, srv, "GET", "/api/jobs/"+j.ID, "")
		b, _ := json.Marshal(got)
		var v struct {
			State, Detail string
			ImageUp       *ImageUp `json:"image_up"`
		}
		if code != 200 || json.Unmarshal(b, &v) != nil {
			t.Fatalf("%d %s", code, b)
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		return v.State, m.jobRow(j, m.rowContext()).Status, v.Detail, v.ImageUp
	}
	drv.step <- 0
	drv.step <- 45 // taken when 0 has been said
	state, status, detail, up := seen()
	if state != "new" || status != "vm-starting" || up == nil || up.Since.IsZero() || !strings.HasPrefix(detail, "hcimig's boot image is being uploaded to scp-a first") {
		t.Fatalf("%s, %s, %q, %+v", state, status, detail, up)
	}
	drv.step <- 100 // taken when 45 has been said
	if _, _, _, up := seen(); up == nil || up.Percent != 45 && up.Percent != 100 {
		t.Fatalf("how much is sent: %+v", up)
	}
	drv.step <- -1
	drv.step <- -1 // taken when the first has been said
	if state, status, detail, up := seen(); state != "new" || status != "vm-starting" || detail != "" || up != nil {
		t.Fatalf("the image is there: %s, %s, %q, %+v", state, status, detail, up)
	}
	close(drv.step)
	if err := <-ended; err != nil || created != 1 {
		t.Fatalf("%v, %d made", err, created)
	}
}

// The manager ended during the upload: nobody waits for it any more.
func TestTheWaitForTheBootImageEndsWithTheManager(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Jobs["a"] = &Job{ID: "a", Name: "web01", Destination: "manual", State: "new", ImageUp: &ImageUp{Since: time.Now(), Percent: 30}, Detail: "hcimig's boot image is being uploaded"}
	m.Jobs["b"] = &Job{ID: "b", Name: "web02", Destination: "manual", State: "new", Detail: "waits for room"}
	m.save()
	m.mu.Unlock()
	m.Close()
	m2, err := New(Config{DataDir: m.cfg.DataDir, Advertise: "127.0.0.1", HTTPPort: 8443, RelayPort: 7443, DistDir: t.TempDir(), LogOut: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	m2.mu.Lock()
	defer m2.mu.Unlock()
	if s := fmt.Sprint(m2.Jobs["a"].ImageUp, "|", m2.Jobs["a"].Detail, "|", m2.Jobs["b"].Detail); s != "<nil>||waits for room" {
		t.Fatal(s)
	}
}
