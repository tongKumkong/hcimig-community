// Package dest creates and controls the destination VM. A driver hides how a
// particular platform is driven: Sangfor HCI directly, Sangfor SCP, or a
// person following printed instructions ("manual").
package dest

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// NICSpec is one network card of the new VM.
type NICSpec struct {
	// MAC: the source card's address, for a job that keeps the MAC
	// addresses; empty = the platform chooses. A driver that operates its
	// platform creates the VM with an address of its own and gives the card
	// this one at the switch to its own disk (BootOptions.MACs), so that two
	// cards with one address never run at the same time. The manual driver's
	// instructions name it for the person who creates the VM.
	MAC     string `json:"mac,omitempty"`
	Network string `json:"network,omitempty"` // platform network / switch / port group
	Model   string `json:"model,omitempty"`   // e1000 | virtio | rtl8139
	Connect bool   `json:"connect"`
}

// VMSpec describes the VM to create. Disks[0] is the boot disk.
type VMSpec struct {
	Name     string    `json:"name"`
	CPUs     int       `json:"cpus"`
	MemoryMB int64     `json:"memory_mb"`
	Firmware string    `json:"firmware"` // bios | uefi
	DiskMB   []int64   `json:"disk_mb"`
	DiskBus  string    `json:"disk_bus"` // ide | virtio
	NICs     []NICSpec `json:"nics"`
	OS       string    `json:"os,omitempty"`
	Storage  string    `json:"storage,omitempty"`
	ISO      string    `json:"iso,omitempty"` // name of the hcimig boot image on the platform
	// TPM: the VM gets a TPM 2.0 of its own (HCI "Enable TPM 2.0", SCP
	// tpm_enabled): the source has one, or the job asks for it. A new,
	// empty TPM: the keys the source's TPM holds do not move.
	TPM bool `json:"tpm,omitempty"`
	// CPULevel: the x86-64 level the system is known to need of its CPU
	// model (CPUNeed); 0: nothing says so.
	CPULevel int `json:"cpu_level,omitempty"`
	// Asked, when set, is told by Create what the new VM will be known by:
	// its name and network addresses before the platform is asked for it,
	// and its id as soon as the platform said it. A creation whose answer is
	// lost, or whose manager ends meanwhile, is found by it (AskedFinder).
	Asked func(VM) `json:"-"`
}

// VM identifies a created VM.
type VM struct {
	ID   string   `json:"id"`
	Name string   `json:"name"`
	MACs []string `json:"macs,omitempty"`
	// Mark: a word the driver put into the VM's description, by which it
	// finds the VM again on a platform that says its addresses and its id
	// only after it was asked for (VMSpec.Asked).
	Mark string `json:"mark,omitempty"`
	// Cores, Sockets: the cores of each processor hcimig gave the VM, and
	// how many processors (cores.go). 0: a VM made before this was kept.
	Cores   int `json:"cores,omitempty"`
	Sockets int `json:"sockets,omitempty"`
	// NoTools: the platform's guest tools image is not in the VM and the
	// driver cannot put it there (a VM made through SCP with its boot image
	// by id, or restarted from a newer boot image): the tools are not
	// installed by themselves at the first start.
	NoTools bool `json:"no_tools,omitempty"`
	// IDEKept: at the switch to the system's own disk the platform kept the
	// disk on emulated IDE although VirtIO was asked for (the driver read
	// it back). DiskNote: the driver's sentence about what the platform did
	// with the disk type or the guest type there, for the machine's line.
	IDEKept  bool   `json:"ide_kept,omitempty"`
	DiskNote string `json:"disk_note,omitempty"`
	// DiskHint: something the operator should know about the VM's disks
	// that is not a fault (the platform shows a setting otherwise than the
	// disks are, and what not to do meanwhile). A plain line of the record.
	DiskHint string `json:"disk_hint,omitempty"`
	// NICModel: the model of the VM's network cards after BootDisk, as
	// the driver read it back ("virtio", "e1000"); "" = not known or not
	// changed. NICNote: the driver's sentence when the platform did not
	// take the model asked for (BootOptions.NICModel).
	NICModel string `json:"nic_model,omitempty"`
	NICNote  string `json:"nic_note,omitempty"`
	// OwnDisk: the manager switched the VM to its own disk and has not
	// restarted it from the boot image since: when it runs, the migrated
	// system runs.
	OwnDisk bool `json:"own_disk,omitempty"`
}

// ToolsDropper is a driver whose Reimage takes the platform's tools image
// out of the VM (SCP keeps only the CD drive it is given).
type ToolsDropper interface {
	ReimageDropsTools() bool
}

// Driver controls one destination platform.
// SiteImage is set by the manager: the name and content of the boot image
// its new VMs start from (the hcimig ISO with this manager's address and
// enrolment written in). A driver that can upload images uses it, so nobody
// has to copy an ISO to the destination by hand. The name changes whenever
// the content does. nil when there is no manager (tests, stand-alone use).
//
// It is set and read from several goroutines (every platform call runs on
// its own), so it is kept behind a lock: SetSiteImage and SiteImage.
var (
	siteImageMu sync.RWMutex
	siteImageFn func() (*Image, error)
)

// SetSiteImage sets where drivers get the manager's boot image (nil: none).
func SetSiteImage(fn func() (*Image, error)) {
	siteImageMu.Lock()
	siteImageFn = fn
	siteImageMu.Unlock()
}

// SiteImage is the function set by SetSiteImage, nil when there is none.
func SiteImage() func() (*Image, error) {
	siteImageMu.RLock()
	defer siteImageMu.RUnlock()
	return siteImageFn
}

// ManagerInstaller says why an image a person named on a platform cannot be
// the boot image of new VMs ("" when nothing is wrong with its name): the
// release ISO (hcimig-manager.iso, as it is downloaded) starts the machine
// as a manager, so a new VM started from it shows the manager's setup screen,
// keeps a manager's state on the disk it was made to receive, and never
// reports in (a site, 2026-12-08). New VMs need this manager's own boot
// image, hcimig-site-<id>.iso, which carries its address and enrolment.
func ManagerInstaller(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimSuffix(n, ".iso")
	if !strings.HasPrefix(n, "hcimig-manager") {
		return ""
	}
	return fmt.Sprintf("image %s is the hcimig-manager installer: a new VM started from it becomes a second manager and never reports in. "+
		"New VMs need this manager's own boot image (hcimig-site-....iso): leave the image empty so that the manager uploads it, "+
		"or download it from this console and upload that one", strings.TrimSpace(name))
}

// Image is the boot image a driver may upload. Size is known without
// reading it, so a driver can ask the platform whether it already has the
// image before opening it (it is about 200 MB).
type Image struct {
	Name string
	Size int64
	Open func() (io.ReadCloser, error)
}

// BootOptions says how the new VM starts from its own disk after cutover.
type BootOptions struct {
	Start bool // power the VM on
	// Virtio presents the disks as VirtIO instead of emulated IDE. Only set
	// when the guest adaptation proved the guest carries the driver: a
	// guest without it does not find its disk.
	Virtio bool
	// OS is the migrated system ("Microsoft Windows Server 2016 (64-bit)",
	// "Ubuntu 22.04"): the VM is given its real guest type here. While the
	// boot image copies, the VM is a Linux VM as far as the platform is
	// concerned, because that is what runs in it.
	OS string
	// MACs: the address each network card gets at this switch, in the
	// order of the spec's cards ("" = the card keeps the one it has). Set
	// for a job that keeps the source's MAC addresses: the VM is powered
	// off at this point, and it had addresses of its own while it copied.
	MACs []string
	// MustVirtio: the VM has more disks than its system sees on emulated
	// IDE. Should the platform keep the disk on IDE with the system's
	// guest type, the driver rather keeps the copy's guest type, with
	// which the platform keeps VirtIO, and says so: missing disks are
	// worse than a wrong label.
	MustVirtio bool
	// CPUs: the number of cores the migrated system gets (the spec's),
	// set by the manager only for a VM that copied with more (OtherCores):
	// the driver sets it at this switch, while the VM is powered off.
	// 0 = leave the VM's cores as they are.
	CPUs int
	// Disconnect: every network card of the VM is disconnected at this
	// switch (a test copy of a new VM, started beside the running source).
	Disconnect bool
	// Display: the display adapter the migrated system gets at this switch
	// (cirrus, std, qxl, vmware), and DisplaySet: a person chose it. "" =
	// as the driver decides. An adapter that is none of those hcimig gives
	// a VM was chosen on the platform and is changed only by DisplaySet.
	Display    string
	DisplaySet bool
	// NICModel: the model every network card gets at this switch, while
	// the VM is powered off: "virtio" when the guest adaptation proved the
	// system carries the VirtIO network driver, else "e1000"; the job's
	// nic_model setting wins. Each card keeps its MAC address (or gets the
	// one in MACs), its network and its connect state. "" = the cards stay
	// as they are.
	NICModel string
}

// TestCloner is a driver whose platform can make a copy of a migration's
// new VM for a test start: the copy is a VM of its own (own id, own MAC
// addresses, cards on the same network as the original so that the boot
// image in it reaches the manager), powered off, with the same disks'
// content as the original at that moment. The original is not touched and
// may be running. The copy is then driven like a new VM (Reimage, BootDisk
// with Disconnect, Remove).
type TestCloner interface {
	CloneForTest(vm *VM, name string) (*VM, error)
}

// CardDisconnecter is a driver whose BootDisk honours
// BootOptions.Disconnect: every network card of the VM is disconnected at
// the switch to its own disk, confirmed before the VM is started. Besides
// a test copy, the manager offers this for a new VM whose source's address
// answered on its network before the start (a person's choice).
type CardDisconnecter interface {
	DisconnectsCards() bool
}

// CardSwitcher is a driver that can take the network cards of a VM off the
// network and put them back, whether the VM is off or runs. only names the
// cards (nil: every card); changed are those that were not as asked before.
// Read back: no error means that each of them is as asked. A card that is
// already so is left alone, so asking twice is safe. The manager starts a
// new VM with its cards disconnected when its source is not known to be
// off, and connects them (the ones it had disconnected, not one that was
// disconnected on the source too) when it is. A platform that refuses the
// change on a VM that runs says so in the error; the same change on the VM
// powered off is then what is left.
type CardSwitcher interface {
	SetCards(vm *VM, on bool, only []string) (changed []string, err error)
}

// MinCopyCoresUEFI: a VM with UEFI firmware has at least this many cores
// while the boot image runs in it. On Sangfor HCI 6.12 a UEFI VM with ONE
// core never started the image (lab, 2026-12-06: 6 starts of 6 on three
// VMs, with 2 GB and with 4 GB; two cores started every time; a BIOS VM
// with one core starts). Read from the hung VM: the image's kernel (7.0)
// panics at its first start-up call, "Real mode trampoline was not
// allocated", after "No sub-1M memory is available for the trampoline":
// that firmware leaves it nothing free below 1 MB with one CPU, and the
// panic comes before the screen is taken over, so the console stays black.
// Found the same day: that happens with the Cirrus display adapter only; the
// HCI driver now gives a UEFI VM Standard VGA, with which one core starts
// (hci.displayFor). This rule stays as a second safeguard, and for SCP,
// whose VMs are still made with Cirrus.
const MinCopyCoresUEFI = 2

// CopyCores is the number of cores the new VM has WHILE THE BOOT IMAGE RUNS
// in it: the spec's, and at least MinCopyCoresUEFI with UEFI firmware. The
// migrated system gets the spec's own number at the switch to its disk
// (BootOptions.CPUs).
func CopyCores(s *VMSpec) int {
	if s.Firmware == "uefi" && s.CPUs < MinCopyCoresUEFI {
		return MinCopyCoresUEFI
	}
	return s.CPUs
}

// ToolsLoader is a driver whose platform can put its own guest tools image
// (drivers for Windows among other things) into a running VM's CD drive.
// The guest adaptation takes the VirtIO disk driver for a Windows system
// from it, so the system can start from a VirtIO disk right away.
type ToolsLoader interface {
	LoadTools(vm *VM) error
}

// IDELimiter is a platform on which a VM with emulated IDE disks shows its
// system only so many disks: IDE has four places and the CD drive takes
// one. The disks after that many exist on the platform and were copied,
// but the system does not see them until its disks are VirtIO (seen on the
// lab, 2026-12-06: a fourth disk missing, RAID sets started degraded).
type IDELimiter interface {
	IDEDisks() int
}

// ErrVMGone: the platform says it has no VM with this id any more (it was
// deleted there; on HCI and SCP it may still lie in the recycle bin). A
// driver wraps it so that the manager stops asking about that VM.
var ErrVMGone = errors.New("the VM is no longer on the platform")

// AskedFinder is a driver that can look for a new VM whose creation was
// asked for and whose end nobody saw (VMSpec.Asked), so that a second one
// is never made beside it. vm nil: the platform does not have it. whole: it
// is complete, with as many disks as it was asked for, and can be used.
type AskedFinder interface {
	FindAsked(asked *VM, disks int) (vm *VM, whole bool, err error)
}

// SlowToShow is an AskedFinder whose platform may show a new VM only long after
// it was asked for it: until ShowsWithin has passed since the order, "the platform
// does not have it" is not its last word, and no second one is asked for.
type SlowToShow interface {
	ShowsWithin() time.Duration
}

// ErrNoAnswer: the platform did not answer (the line to it dropped, its web
// service restarts), which is not its no: whether what was asked for was
// done is not known from the call. A driver wraps it after it asked again
// and looked for itself; the caller waits and tries later instead of
// calling it a failure of the machine.
var ErrNoAnswer = errors.New("the platform did not answer")

// ErrStillMaking: the platform accepted the order for a new VM and is still at
// work on it, longer than it is waited for (DiskTime). The VM may yet be there:
// before another one is asked for, this one is looked for (AskedFinder).
var ErrStillMaking = errors.New("the platform is still making the VM")

// ToolsReporter is a driver whose platform can say whether its guest tools
// answer from inside a VM. The manager asks after a cutover that scheduled
// the tools for the first start, so nobody has to look it up on the
// platform's console.
type ToolsReporter interface {
	ToolsRunning(vm *VM) (bool, error)
}

// Starter is a destination that can power a VM on apart from BootDisk.
// With it the cutover switches the VM to its own disk first (BootDisk
// without Start), tells the source to shut down only when that worked, and
// starts the new VM last: a switch that fails leaves the source running.
type Starter interface {
	Start(vm *VM) error
}

// Stopper is a driver that can power a VM off: the platform's power-off,
// not a shutdown inside the VM's system. The manager uses it for one thing:
// a person who goes back after a cutover (the new VM must be off before
// the source comes back with the same address). The VM and its disks stay
// as they are. A VM that is off already is no error.
type Stopper interface {
	Stop(vm *VM) error
}

// StartTaker is a Stopper whose platform may carry out a start minutes after it
// was asked for, and shows the VM as off until then. TakeStartBack gives the order
// to power the VM off whatever the platform shows, and returns nil when the
// platform took it and shows the VM as off after it.
type StartTaker interface {
	TakeStartBack(vm *VM) error
}

// Reimager is a driver that can restart a VM of ours from the manager's
// current boot image: power it off, put the current image into its CD
// drive, start it. For a new VM that still runs the image of an older
// build than the manager (the manager was updated after the VM was made):
// its last step at cutover, the adaptation of the copied system, is part
// of the image it runs.
type Reimager interface {
	Reimage(vm *VM) error
}

// Remover is a driver that can delete a new VM it created, with its disks
// (a person chose to recreate a new VM that two machines claimed to be).
// Only ever called for the job's new VM, never for a source.
type Remover interface {
	Remove(vm *VM) error
}

// RemovalNoter is a Remover whose platform keeps what Remove took away for
// a time (a recycle bin): the note says where it is and what that costs,
// for the record of the removal. A driver without it deletes for good.
type RemovalNoter interface {
	RemovedNote() string
}

// HalfMadeRemover is a driver that can clear away a VM whose creation
// failed half way: the platform gave it an id and then reported a failure,
// and may have kept it. Nothing was ever copied into it. The driver looks
// first: gone = the platform has no VM with this id any more (nothing is
// deleted); a VM with this id that carries another name than hcimig gave
// it is refused, never deleted.
type HalfMadeRemover interface {
	RemoveHalfMade(id, name string) (gone bool, err error)
}

// PowerReporter is a driver whose platform can say whether a VM is running:
// "running", "stopped", or the platform's own word for anything else.
type PowerReporter interface {
	Power(vm *VM) (string, error)
}

type Driver interface {
	// Check verifies credentials, storage, networks and the boot image
	// before anything is created.
	Check(spec *VMSpec) error
	// Create makes the VM (powered off) with empty disks.
	Create(spec *VMSpec) (*VM, error)
	// BootImage attaches the hcimig boot image, makes it the boot device and
	// powers the VM on.
	BootImage(vm *VM, spec *VMSpec) error
	// BootDisk powers the VM off, detaches the boot image, boots from the
	// first disk and, if o.Start is true, powers it on.
	BootDisk(vm *VM, o BootOptions) error
	// Manual reports whether a person performs these steps; the texts
	// returned by the Instructions method are shown to them.
	Manual() bool
}

// SpaceReporter is a driver that can say how much room the datastore it
// creates VMs on has (bytes; 0 = not known).
type SpaceReporter interface {
	FreeSpace() (datastore string, free int64, err error)
}

// Cluster is what the destination's nodes offer to new VMs: the healthy
// nodes' configured vCPUs and memory (bytes), total and in use.
type Cluster struct {
	Nodes     int   `json:"nodes"`
	Healthy   int   `json:"healthy_nodes"`
	VCPUTotal int64 `json:"vcpu_total"`
	VCPUUsed  int64 `json:"vcpu_used"`
	MemTotal  int64 `json:"memory_total"`
	MemUsed   int64 `json:"memory_used"`
	// The processors of the smallest healthy node.
	NodeCPU
}

// ClusterReporter is a driver that can say what its nodes offer.
type ClusterReporter interface {
	Cluster() (*Cluster, error)
}

// PlacementReporter is a driver whose platform chooses the node a VM runs
// on and can say which it chose.
type PlacementReporter interface {
	RunningNode(vm *VM) (string, error)
}

// Factory builds a driver from its parameters. Secrets are given as names of
// environment variables, never as values.
type Factory func(params map[string]string) (Driver, error)

// factories: the driver types by name, behind a lock: drivers are made
// from many goroutines.
var (
	factoriesMu sync.RWMutex
	factories   = map[string]Factory{}
)

// Register adds a driver type.
func Register(name string, f Factory) {
	factoriesMu.Lock()
	factories[name] = f
	factoriesMu.Unlock()
}

// New builds a driver.
func New(driver string, params map[string]string) (Driver, error) {
	factoriesMu.RLock()
	f, ok := factories[driver]
	var n []string
	if !ok {
		for k := range factories {
			n = append(n, k)
		}
	}
	factoriesMu.RUnlock()
	if !ok {
		sort.Strings(n)
		return nil, fmt.Errorf("unknown destination driver %q (available: %s)", driver, strings.Join(n, ", "))
	}
	return f(params)
}

// MemoryFor is the memory of a new VM whose source has mb.
func MemoryFor(mb int64) int64 {
	// The boot image runs from RAM and needs about 1.5 GiB to unpack.
	if mb < 2048 {
		mb = 2048
	}
	// A size read inside the machine is never round (the kernel keeps some
	// back), and the platforms take memory in 512 MB steps: HCI refused
	// 3660 MB with "must be an integral multiple of 512" (lab, 2026-12-03).
	return (mb + 511) / 512 * 512
}

// SpecFor derives the VM to create from the source inventory. The disks
// and the network cards are VirtIO WHILE COPYING: the boot image has both
// drivers, and on HCI an emulated IDE disk reads and writes at 15-20 MB/s
// where VirtIO does 160 (measured on the lab, 2026-12-02: the whole copy
// was limited by the new VM's IDE disk); an emulated e1000 card is a 1 Gbit
// link that costs the host CPU for every packet. What the migrated system
// gets afterwards is decided at cutover, when the guest adaptation knows
// whether it carries the VirtIO drivers (BootOptions.Virtio, NICModel):
// without them, an IDE disk and e1000 cards.
func SpecFor(m *inventory.Machine, name string, keepMAC bool) *VMSpec {
	s := &VMSpec{Name: name, CPUs: m.CPUs, Firmware: m.Firmware, DiskBus: "virtio", OS: m.OS, TPM: m.HasTPM(), CPULevel: CPUNeed(m)}
	if s.CPUs < 1 {
		s.CPUs = 2
	}
	s.MemoryMB = MemoryFor(m.MemoryMB)
	if s.Firmware == "" {
		s.Firmware = "bios"
	}
	for _, d := range m.Disks {
		s.DiskMB = append(s.DiskMB, (d.Size+(1<<20)-1)>>20)
	}
	for _, n := range m.NICs {
		nic := NICSpec{Model: CopyNICModel, Connect: true, Network: n.Network}
		if keepMAC {
			nic.MAC = n.MAC
		}
		s.NICs = append(s.NICs, nic)
	}
	if len(s.NICs) == 0 {
		s.NICs = []NICSpec{{Model: CopyNICModel, Connect: true}}
	}
	return s
}

// CopyNICModel is the network card model of a new VM while the boot image
// copies (SpecFor). FallbackNICModel is the one a migrated system gets
// when it was not found to carry the VirtIO network driver: every system
// of the last twenty years has a driver for it.
const (
	CopyNICModel     = "virtio"
	FallbackNICModel = "e1000"
)

// CutoverNICModel is the model the network cards of the migrated system
// get at the switch to its own disk, and why: the job's setting ("job"),
// VirtIO when the guest adaptation found the driver ("driver"), the card
// the adaptation found the system to know instead ("own-driver": an old
// Windows without one for the e1000), else e1000 ("no-driver").
func CutoverNICModel(jobSetting string, virtioNet bool, own string) (model, why string) {
	switch {
	case jobSetting != "":
		return jobSetting, "job"
	case virtioNet:
		return CopyNICModel, "driver"
	case own != "":
		return own, "own-driver"
	}
	return FallbackNICModel, "no-driver"
}

// The display adapters of the platform, in its own words.
const (
	DisplayCirrus = "cirrus"
	DisplayStd    = "std"
	DisplayQXL    = "qxl"
	DisplayVMware = "vmware"
)

// Displays: what a machine's setting "display" may name.
var Displays = []string{DisplayCirrus, DisplayStd, DisplayQXL, DisplayVMware}

// CutoverDisplay is the display adapter the migrated system gets at the
// switch to its own disk, and why: the machine's setting ("job"); Standard
// VGA for a system that does well with it ("driver": found names those
// adapters, from the guest adaptation: a Linux whose kernels that start have
// the driver, Windows 8 and Server 2012 or later); else "" (the driver's
// rule: Cirrus for BIOS, Standard VGA for UEFI), as for older systems.
//
// Having a driver is not enough for the other two (HCI 6.12, 2026-12-22):
// "VMware compatible" is there for vmwgfx, which on Ubuntu 26.04 turns the
// working screen off and then fails ("unsupported hypervisor"), so that the
// system has none; and the platform's QXL is 1b36:0101, which Linux' qxl
// driver does not take, so that the screen stays at the firmware's 640x480.
// They are given only when a person chooses them. A UEFI VM never gets
// Cirrus: the platform's firmware then leaves its system no memory below 1 MB.
func CutoverDisplay(setting string, uefi bool, found string) (display, why string) {
	if setting != "" {
		if uefi && setting == DisplayCirrus {
			return DisplayStd, "uefi"
		}
		return setting, "job"
	}
	for _, f := range strings.Split(found, ",") {
		if f == DisplayStd {
			return DisplayStd, "driver"
		}
	}
	return "", ""
}

// ---------------------------------------------------------------------------
// manual driver

type manual struct{}

func init() { Register("manual", func(map[string]string) (Driver, error) { return manual{}, nil }) }

func (manual) Manual() bool                    { return true }
func (manual) Check(*VMSpec) error             { return nil }
func (manual) Create(s *VMSpec) (*VM, error)   { return &VM{ID: "manual", Name: s.Name}, nil }
func (manual) BootImage(*VM, *VMSpec) error    { return nil }
func (manual) BootDisk(*VM, BootOptions) error { return nil }

// Instructions is what a person has to do on the platform for the manual
// driver, or as a fallback when an API call fails.
func Instructions(s *VMSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Create a VM named %q on the destination:\n", s.Name)
	fmt.Fprintf(&b, "  CPU %d cores, memory %d MB, firmware %s\n", s.CPUs, s.MemoryMB, strings.ToUpper(s.Firmware))
	if c := CopyCores(s); c != s.CPUs {
		fmt.Fprintf(&b, "    (give it %d cores while it copies: on Sangfor HCI a UEFI VM with one core does not start the boot image,\n", c)
		fmt.Fprintf(&b, "     the screen stays black. Set it back to %d after the cutover, before the system's first start)\n", s.CPUs)
	}
	if strings.EqualFold(s.Firmware, "uefi") {
		// Lab, 2026-12-06 (HCI) and 2026-12-07 (a VM made by hand through
		// SCP): with Cirrus, the default, a migrated UEFI Debian 12 stayed
		// in its boot loader for ever; with Standard VGA it started.
		b.WriteString("    display adapter (Sangfor HCI or SCP): Standard VGA, not the default Cirrus. With Cirrus a UEFI system such as\n")
		b.WriteString("    Debian 12 stays in its boot loader after the cutover (\"cannot allocate real mode pages\")\n")
	}
	for i, mb := range s.DiskMB {
		role := ""
		if i == 0 {
			role = "  <- boot disk: must be the FIRST disk"
		}
		bus := "IDE"
		if s.DiskBus != "ide" {
			bus = "VirtIO (the copy is many times faster than on IDE; IDE works too)"
		}
		fmt.Fprintf(&b, "  disk %d: at least %d MB, bus %s%s\n", i+1, mb, bus, role)
	}
	for i, n := range s.NICs {
		mac := "any MAC"
		if n.MAC != "" {
			mac = "MAC " + n.MAC
		}
		fmt.Fprintf(&b, "  NIC %d: model %s, %s\n", i+1, n.Model, mac)
	}
	if s.TPM {
		b.WriteString("  TPM: on (Sangfor HCI: Enable TPM 2.0). It is a new, empty TPM: keys the source's TPM holds do not move\n")
	}
	b.WriteString("  CD/DVD: the hcimig boot image; boot order: CD first\n")
	if windowsGuest(s.OS) && s.DiskBus != "ide" {
		// Windows has no VirtIO disk driver of its own: the adaptation at
		// cutover takes it from the platform's tools image when that is in
		// a CD drive of the new VM. A platform the manager drives loads the
		// image itself; a person has to be told (lab, 2026-12-07: a
		// hand-made VM on a VirtIO disk ended "change it to IDE first").
		b.WriteString("  CD/DVD 2 (this is a Windows system): the platform's guest tools image (Sangfor HCI or SCP: vmTools), now or any time\n")
		b.WriteString("    before the cutover: Windows gets its VirtIO disk driver from it. Without it the migrated system starts only\n")
		b.WriteString("    after you change the disk to IDE.\n")
	}
	b.WriteString("Power it on. It reports in to this manager by itself.")
	return b.String()
}

func windowsGuest(os string) bool { return strings.Contains(strings.ToLower(os), "windows") }

// AfterCutover is what a person does once the final pass is finalized.
// virtio: the guest adaptation found the VirtIO driver in the migrated
// system (false: it must start from an IDE disk). nicModel: the model its
// network cards must have (CutoverNICModel); "" says nothing about them.
func AfterCutover(s *VMSpec, virtio bool, nicModel string) string {
	// The VM switches itself off after the final pass (the manager tells it
	// to), so there is no "power off" step for the person.
	t := fmt.Sprintf("The new VM %q switches itself off. Set it to boot from disk 1, or take the boot image out of its CD drive, then start it.", s.Name)
	if !virtio {
		t += " Its system has no VirtIO disk driver: if the VM's disk is VirtIO, change it to IDE first (on HCI: turn off \"Support VirtIO\" in the VM's advanced settings)."
	}
	if nicModel != "" && nicModel != CopyNICModel {
		t += fmt.Sprintf(" Its network cards must be %s, because no VirtIO network driver was found in its system: change the model of each card to %s before you start it (keep its MAC address and network).", nicModel, nicModel)
	}
	return t
}
