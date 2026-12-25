package manager

import (
	"strings"
	"testing"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/inventory"
)

// A machine that starts from the boot image and reports in is taken as the
// new VM of the one waiting hand-made job only when its disks are empty. A
// machine whose disks hold data (a source or somebody's server started from
// the image by mistake) would be overwritten by the first copy: it waits for
// a person, who is shown the warning. An older image that does not say
// whether the disks are empty is treated the same way.
func TestMachineWithDataIsNotTakenAsTheNewVMByItself(t *testing.T) {
	cases := []struct {
		name string
		data []bool
		want bool // bound by itself
	}{
		{"empty disks", []bool{false, false}, true},
		{"one disk holds data", []bool{false, true}, false},
		{"older image: not said", nil, false},
	}
	for _, c := range cases {
		m, _ := collectorManager(t, t.TempDir())
		m.mu.Lock()
		src := &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
		m.Nodes["s"] = src
		j := &Job{ID: "j1", Name: "j1", SourceNode: "s", State: "provisioned", Destination: "manual", Path: "auto", Token: "t",
			VM: &dest.VM{Name: "j1"}, Spec: &dest.VMSpec{Name: "j1", DiskMB: []int64{1024, 2048}}}
		m.Jobs["j1"] = j
		n := &Node{ID: "r", Kind: "receiver", Name: "vm-192.0.2.9", LastSeen: time.Now(), IPs: []string{"192.0.2.9"},
			DiskMB: []int64{1024, 2048}, DiskData: c.data, wake: make(chan struct{}, 1)}
		m.Nodes["r"] = n
		m.matchReceiver(n)
		bound := j.Receiver == "r" && j.State == "ready"
		if bound != c.want {
			t.Fatalf("%s: bound by itself = %v, want %v", c.name, bound, c.want)
		}
		if !c.want {
			if j.State != "provisioned" || n.JobID != "" {
				t.Fatalf("%s: the job or the machine changed: state %s, node job %q", c.name, j.State, n.JobID)
			}
			logged := 0
			for _, l := range j.Log {
				if strings.Contains(l, "not used as the new VM by itself") {
					logged++
				}
			}
			m.matchReceiver(n) // reports in again: said once, not every time
			again := 0
			for _, l := range j.Log {
				if strings.Contains(l, "not used as the new VM by itself") {
					again++
				}
			}
			if logged != 1 || again != 1 {
				t.Fatalf("%s: the record should say it once, said %d then %d times", c.name, logged, again)
			}
			// The person chooses it: then it is used.
			m.mu.Unlock()
			if err := m.Action("j1", "bind", "r"); err != nil {
				t.Fatalf("%s: choosing it by hand failed: %v", c.name, err)
			}
			m.mu.Lock()
			if j.Receiver != "r" {
				t.Fatalf("%s: chosen by hand but not bound", c.name)
			}
		}
		m.mu.Unlock()
	}
}

// One machine can be kept on an IDE disk after the cutover.
func TestVirtioCanBeSwitchedOffForOneMachine(t *testing.T) {
	m, _ := collectorManager(t, t.TempDir())
	m.mu.Lock()
	m.Nodes["s"] = &Node{ID: "s", Kind: "agent", Name: "src", LastSeen: time.Now()}
	j := &Job{ID: "j1", Name: "j1", SourceNode: "s", State: "synced", Destination: "manual", Path: "auto", Token: "t"}
	m.Jobs["j1"] = j
	m.mu.Unlock()
	if err := m.Action("j1", "virtio", "off"); err != nil {
		t.Fatal(err)
	}
	if j.Params["virtio"] != "off" {
		t.Fatalf("not kept: %v", j.Params)
	}
	if err := m.Action("j1", "virtio", "on"); err != nil {
		t.Fatal(err)
	}
	if _, ok := j.Params["virtio"]; ok {
		t.Fatalf("not cleared: %v", j.Params)
	}
	if err := m.Action("j1", "virtio", "maybe"); err == nil {
		t.Fatal("a wrong value was accepted")
	}
	m.mu.Lock()
	j.State = "done"
	m.mu.Unlock()
	if err := m.Action("j1", "virtio", "off"); err == nil {
		t.Fatal("changed after the cutover, when it no longer has an effect")
	}
}

// The pre-check names encrypted volumes before anything is copied.
func TestPreflightNamesEncryptedVolumes(t *testing.T) {
	has := func(w []string, s string) bool {
		for _, l := range w {
			if strings.Contains(l, s) {
				return true
			}
		}
		return false
	}
	vm := &inventory.Machine{Platform: "vmware", OS: "Microsoft Windows Server 2019", Firmware: "bios",
		Disks: []inventory.Disk{{Name: "Hard disk 1", Size: 60 << 30, Boot: true, Bootable: true, Encrypted: "BitLocker, partition 2"}}}
	if w := Preflight(vm); !has(w, "BitLocker volume (BitLocker, partition 2)") || !has(w, "asks for the recovery key at its first start on HCI: that is expected") || !has(w, "Have the recovery key at hand") || has(w, "manage-bde") || has(w, "off first") {
		t.Fatalf("a VMware VM with BitLocker: %q", w)
	}
	// The lab, release 148: Windows refuses -RebootCount for a data volume.
	if w := Preflight(vm); !has(w, "Suspend-BitLocker -MountPoint C: -RebootCount 0 for the system volume, plain Suspend-BitLocker -MountPoint D: for a data volume") || has(w, "for the data volumes too") {
		t.Fatalf("the suspend command: %q", w)
	}
	if w := Preflight(vm); !has(w, "To start without the prompt, suspend BitLocker on the source before the final copy") || !has(w, "migrate it through the agent inside Windows") || has(w, "suspended on it") {
		t.Fatalf("a locked BitLocker volume: the options are not said: %q", w)
	}
	// Suspended on the source: Windows starts without the key (seen on a
	// lab run, 2026-12-11).
	susp := &inventory.Machine{Platform: "hyperv", OS: "Microsoft Windows Server 2022", Firmware: "uefi",
		Disks: []inventory.Disk{{Name: "Hard disk 0:0", Size: 60 << 30, Boot: true, Bootable: true, Encrypted: "BitLocker suspended, partition 3"}}}
	if w := Preflight(susp); !has(w, "BitLocker is suspended on it: Windows starts without asking for the key; run Resume-BitLocker on the new VM afterwards (a volume whose key is kept by a TPM needs the new VM's TPM 2.0)") || has(w, "recovery key") || has(w, "it needs the new VM's TPM") {
		t.Fatalf("a suspended BitLocker volume: %q", w)
	}
	if s := notAdaptedText("bitlocker"); !strings.Contains(s, "unless BitLocker was suspended on the source before the final copy") || strings.Contains(s, "manage-bde") {
		t.Fatalf("the record's line of a BitLocker system that was not adapted: %q", s)
	}
	agent := &inventory.Machine{Platform: "windows", OS: "Windows Server 2019", Firmware: "bios",
		Disks: []inventory.Disk{{Name: "PhysicalDrive0", Size: 60 << 30, Boot: true, Bootable: true, Encrypted: "BitLocker, partition 2"}}}
	if w := Preflight(agent); !has(w, "The agent reads it decrypted, so it is not encrypted on the new VM") || !has(w, "TPM 2.0 on the new VM") || has(w, "manage-bde") || has(w, "off first") {
		t.Fatalf("a Windows agent with BitLocker: %q", w)
	}
	// The boot image reads the disks as they are: copied encrypted, as
	// through a platform.
	img := &inventory.Machine{Platform: "windows", BootImage: true, OS: "Windows Server 2019", Firmware: "bios",
		Disks: []inventory.Disk{{Name: "sda", Size: 60 << 30, Boot: true, Bootable: true, Encrypted: "BitLocker, partition 2"}}}
	if w := Preflight(img); !has(w, "copied as it is, still encrypted") || has(w, "decrypted") {
		t.Fatalf("a Windows machine on the boot image with BitLocker: %q", w)
	}
	lin := &inventory.Machine{Platform: "linux", OS: "Ubuntu 22.04", Firmware: "bios",
		Disks: []inventory.Disk{{Name: "sda", Size: 60 << 30, Boot: true, Bootable: true, Encrypted: "LUKS, partition 3"}}}
	if w := Preflight(lin); !has(w, "encrypted volume (LUKS, partition 3)") || !has(w, "ramdisk generic") {
		t.Fatalf("a Linux machine with LUKS: %q", w)
	}
	lin.Disks[0].Encrypted = inventory.LUKSTPM + ", partition 3"
	if w := Preflight(lin); !has(w, "asks on its console for the recovery key or a passphrase") || !has(w, "ramdisk generic") {
		t.Fatalf("a Linux machine with LUKS and its key in the TPM: %q", w)
	}
	clean := &inventory.Machine{Platform: "linux", OS: "Ubuntu 22.04", Firmware: "bios", Disks: []inventory.Disk{{Name: "sda", Size: 60 << 30, Boot: true, Bootable: true}}}
	if w := Preflight(clean); has(w, "encrypted") || has(w, "BitLocker") {
		t.Fatalf("a machine without encrypted volumes: %q", w)
	}
}

// SUSE 11 and Red Hat 5 have a kernel for Xen alone; later ones do not.
func TestPreflightNamesAXenKernel(t *testing.T) {
	for k, want := range map[string]bool{"3.0.76-0.11-xen": true, "2.6.18-194.el5xen": true, "3.0.76-0.11-default": false, "5.10.0-xen.1.el9": false, "": false} {
		w := strings.Join(Preflight(&inventory.Machine{Platform: "linux", OS: "SUSE", Kernel: k}), "\n")
		if got := strings.Contains(w, "only on a Xen host"); got != want {
			t.Errorf("%q: %v", k, got)
		}
	}
}

// Seen on the lab: a Windows 7 VM that already ran on HCI was told to take
// out VMware Tools. A machine whose disks are Sangfor's has none.
// A machine started from the boot image: the pre-check names the system
// when the image has read it off the disks, and never the image's own.
func TestPreflightBootImageNamesTheSystemWhenKnown(t *testing.T) {
	disks := []inventory.Disk{{Name: "sda", Size: 1 << 30, Boot: true, Bootable: true}}
	nics := []inventory.NIC{{Name: "eth0"}}
	known := strings.Join(Preflight(&inventory.Machine{Platform: "linux", BootImage: true, OS: "CentOS release 5.4 (Final)", Disks: disks, NICs: nics}), "\n")
	if !strings.Contains(known, "(CentOS release 5.4 (Final)) is not running") || strings.Contains(known, "does not know yet") || strings.Contains(known, "no problems found") {
		t.Fatalf("system read off the disks: %q", known)
	}
	own := strings.Join(Preflight(&inventory.Machine{Platform: "linux", BootImage: true, OS: "Ubuntu 26.04", Kernel: "7.0.0-44", Disks: disks, NICs: nics}), "\n")
	if !strings.Contains(own, "does not know yet which one it is") || strings.Contains(own, "Ubuntu") {
		t.Fatalf("only the image's own system is known: %q", own)
	}
}

func TestPreflightOldToolsOnlyWhereThereCanBeSome(t *testing.T) {
	line := func(mc *inventory.Machine) string {
		for _, l := range Preflight(mc) {
			if strings.Contains(l, "guest tools") {
				return l
			}
		}
		return ""
	}
	disk := func(model string) []inventory.Disk {
		return []inventory.Disk{{Name: "PhysicalDrive0", Size: 40 << 30, Boot: true, Bootable: true, Model: model}}
	}
	if l := line(&inventory.Machine{Platform: "windows", OS: "Windows 7 Ultimate Service Pack 1", Firmware: "bios", Disks: disk("SANGFOR HARDDISK")}); l != "" {
		t.Fatalf("a Windows machine on Sangfor disks was told about another platform's tools: %q", l)
	}
	if l := line(&inventory.Machine{Platform: "scp", OS: "Windows Server 2019", Firmware: "bios", Disks: disk("")}); l != "" {
		t.Fatalf("an SCP source was told about another platform's tools: %q", l)
	}
	if l := line(&inventory.Machine{Platform: "windows", OS: "Windows Server 2019", Firmware: "bios", Disks: disk("VMware Virtual disk")}); !strings.Contains(l, "VMware Tools if it has them, unless Settings say otherwise") || !strings.Contains(l, "Nothing is uninstalled on the source") {
		t.Fatalf("a Windows machine on another platform: %q", l)
	}
	if l := line(&inventory.Machine{Platform: "vmware", OS: "Microsoft Windows Server 2003 (32-bit)", Firmware: "bios", Disks: disk("")}); !strings.Contains(l, "hcimig installs no guest tools in it") {
		t.Fatalf("a Windows whose tools hcimig does not install: %q", l)
	}
	if l := line(&inventory.Machine{Platform: "linux", OS: "Ubuntu 22.04", Firmware: "bios", Disks: disk("VMware Virtual disk")}); l != "" {
		t.Fatalf("a Linux machine: %q", l)
	}
}
