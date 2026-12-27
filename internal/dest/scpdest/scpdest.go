// Package scpdest is the destination driver that makes and controls the new
// VM through Sangfor SCP alone: for a resource pool whose HCI cluster
// hcimig has no sign-in for. It does what the HCI driver does, step for
// step, with SCP's calls (tried on SCP 6.12.0):
//
//   - Create: the manager's boot image as a private image of the admin
//     project, distributed to the pool; the VM made by
//     scp.CreateFromConfig as a Linux VM with VirtIO disks, the boot image
//     in its first CD drive (CD first) and HCI's tools ISO in a second one,
//     on classic switches of the admin project. SCP chooses the MAC
//     addresses.
//   - BootImage, Start: power on, wait until SCP says running.
//   - LoadTools: the tools ISO is in the VM from its creation (SCP cannot
//     add it later); this confirms it.
//   - BootDisk: power off, scp.SwitchToDisk (every CD drive emptied, disk
//     first, VirtIO or IDE), then the real guest type (scp.SetOS), the
//     source's MAC addresses, and a check that no hcimig image is left in a
//     CD drive.
//   - Reimage, Remove, Power, ToolsRunning, FreeSpace, RunningNode.
//
// The VM stays in the admin project; the manager's hand-over moves it to
// its tenant, group and networks at the cutover, as on the HCI route.
//
// The driver is built by the manager with the SCP connection's shared
// client (one pacer and one sign-in per SCP), so it is not in dest's
// registry.
package scpdest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"hcimig/internal/askonce"
	"hcimig/internal/dest"
	"hcimig/internal/platform"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

// Timeouts of the steps. Variables so tests can shorten them.
var (
	stepTimeout   = 10 * time.Minute
	createTimeout = 40 * time.Minute // an upload of the boot image included
	unusedTimeout = 6 * time.Hour    // for thousands of VMs (removeUnused)
	powerWait     = 3 * time.Minute
	pollEvery     = 3 * time.Second
	shownWait     = 15 * time.Second // for an edit that is through and not in SCP's record yet
	stopAgainWait = 15 * time.Second // between power-off tries that SCP refused, at most
	stopSoonWait  = 2 * time.Second  // and at least
)

// stopTries: how often a power-off that SCP refuses is asked for.
const stopTries = 4

// Driver is one SCP destination: a pool, a datastore, a network.
type Driver struct {
	c *scp.Client
	p map[string]string
	// key identifies the SCP the client talks to (uploads are done once
	// per SCP, pool and image).
	key string
	tl  *trace.Logger
	// group, nets: AtSwitch.
	group string
	nets  []scp.Network
	back  []bool // ForCopies
}

// AtSwitch: the group of SCP's own project and the networks, by card, that BootDisk gives the
// VM in the order that switches it to its own disk (scp.SwitchOptions).
func (d *Driver) AtSwitch(group string, nets []scp.Network) { d.group, d.nets = group, nets }

// ForCopies: the cards, by number, that a cutover gives the network their system lives in.
// Reimage puts them back on the one for the copies, from where the boot image reaches the
// manager.
func (d *Driver) ForCopies(cards []bool) { d.back = cards }

// New builds the driver. Parameters: pool (the resource pool's id),
// storage (datastore id or name; "" = the virtual datastore (aSAN) with
// most room; another kind only when named), network (classic switch id or name of the admin project in
// that pool, for cards without their own), networks (one line per card),
// group (a VM group id of the admin project, optional). key names the SCP
// (its address).
func New(c *scp.Client, key string, p map[string]string) (*Driver, error) {
	if c == nil {
		return nil, errors.New("the SCP destination has no SCP client: sign in to the SCP again")
	}
	if p["pool"] == "" {
		return nil, errors.New("the SCP destination needs its resource pool (pool)")
	}
	return &Driver{c: c, p: p, key: key}, nil
}

// vmDesc: the description of every VM this driver makes.
const vmDesc = "made by hcimig: the new VM of a migration"

func (d *Driver) Manual() bool { return false }

// IDEDisks: an SCP VM is an HCI VM, with HCI's IDE layout (three disks
// beside the CD drive; dest.IDELimiter). Seen on HCI itself, not checked
// through SCP.
func (d *Driver) IDEDisks() int            { return 3 }
func (d *Driver) SetTrace(l *trace.Logger) { d.tl = l }
func (d *Driver) pool() string             { return d.p["pool"] }
func ctxFor(t time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), t)
}

// outageWait: how long a step that changes a VM goes on asking an SCP that
// does not answer (its services restart, the line drops).
var outageWait = 3 * time.Minute

// stepCtx is ctxFor for such a step. What the client has to say about it goes
// to the machine's record.
func (d *Driver) stepCtx(t time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := ctxFor(t)
	return scp.Telling(scp.Patient(ctx, outageWait), func(msg string) { d.tl.Infof("%s", msg) }), cancel
}

// optionalWait: how long an edit that the system starts without is waited for
// when SCP's task for it does not move and the VM's record does not prove it.
var optionalWait = 2 * time.Minute

// unsure: whether SCP carried out the order that ended in err is not known.
func unsure(err error) bool {
	return scp.Unanswered(err) || errors.As(err, new(*scp.TaskStillError))
}

// noAnswer is an error of SCP's client that is not SCP's no
// (dest.ErrNoAnswer).
type noAnswer struct{ error }

func (e noAnswer) Is(target error) bool { return target == dest.ErrNoAnswer }
func (e noAnswer) Unwrap() error        { return e.error }

func outcome(err error) error {
	if scp.Unanswered(err) {
		return noAnswer{err}
	}
	return err
}

// notYet: the error came before SCP was asked for the VM. An SCP that did not answer or
// was busy ("Please try again later" for the boot image, the lab 2026-12-25) is asked again
// by the manager, as after a creation without an answer. One whose program fails on the
// question gives the same answer each time.
func notYet(err error) error {
	if scp.OwnError(err) {
		return err
	}
	return outcome(err)
}

// ---------------------------------------------------------------------------
// Where the VM goes

// datastore picks the datastore of the pool named by "storage".
func (d *Driver) datastore(ctx context.Context) (scp.Datastore, []scp.Datastore, error) {
	all, err := d.c.Datastores(ctx, d.pool())
	if err != nil {
		return scp.Datastore{}, nil, fmt.Errorf("reading the pool's datastores: %w", err)
	}
	if len(all) == 0 {
		return scp.Datastore{}, nil, errors.New("SCP lists no datastore in this resource pool")
	}
	want := strings.TrimSpace(d.p["storage"])
	if want != "" {
		for _, s := range all {
			if s.ID == want || strings.EqualFold(s.Name, want) {
				return s, all, nil
			}
		}
		var names []string
		for _, s := range all {
			names = append(names, s.Name)
		}
		return scp.Datastore{}, nil, fmt.Errorf("the resource pool has no datastore %q (it has: %s)", want, strings.Join(names, ", "))
	}
	// Without a name: the virtual datastore (aSAN) with most room; never an
	// iSCSI, FC, NFS or local one, which must be named on purpose.
	var best *scp.Datastore
	var names []string
	for i := range all {
		s := &all[i]
		names = append(names, s.Name+" ("+s.Type+")")
		if s.Virtual() && (best == nil || s.FreeMB() > best.FreeMB()) {
			best = s
		}
	}
	if best == nil {
		return scp.Datastore{}, nil, fmt.Errorf("the resource pool has no virtual datastore (aSAN), and another kind is used only when the destination names it (it has: %s)", strings.Join(names, ", "))
	}
	return *best, all, nil
}

// policy: the storage policy the destination names for the datastore
// ("storage_policy": its policy id or name). "" = none named: nothing is
// sent and SCP takes the datastore's default.
func (d *Driver) policy(ctx context.Context, ds scp.Datastore) (scp.StoragePolicy, error) {
	want := strings.TrimSpace(d.p["storage_policy"])
	if want == "" {
		return scp.StoragePolicy{}, nil
	}
	ps, err := d.c.StoragePolicies(ctx, d.pool(), ds.ID)
	if err != nil {
		return scp.StoragePolicy{}, fmt.Errorf("reading the storage policies of datastore %s: %v (SCP lists them from 6.9.0; without the list, clear the destination's storage policy)", ds.Name, err)
	}
	var names []string
	for _, p := range ps {
		if p.PolicyID == want || p.ID == want || strings.EqualFold(p.Name, want) {
			if !p.Supported {
				return scp.StoragePolicy{}, fmt.Errorf("datastore %s does not support storage policy %s: choose another one in the destination", ds.Name, p.Name)
			}
			return p, nil
		}
		names = append(names, p.Name)
	}
	return scp.StoragePolicy{}, fmt.Errorf("datastore %s has no storage policy %q (it has: %s): choose one of them in the destination, or none", ds.Name, orText(d.p["storage_policy_name"], want), orText(strings.Join(names, ", "), "none"))
}

// copyNet is a classic network a card can be made on: a switch, or an
// edge's VLAN port group (PortID set).
type copyNet struct {
	ID, Name string // the switch or the edge
	PortID   string
	PortName string
}

func (n copyNet) label() string {
	if n.PortID != "" {
		return n.Name + "/" + n.PortName
	}
	return n.Name
}

// switches: the classic switches of the admin project in the pool, then
// its edges' port groups.
func (d *Driver) switches(ctx context.Context) ([]copyNet, error) {
	adm, err := d.c.AdminTenant(ctx)
	if err != nil {
		return nil, err
	}
	sws, err := d.c.ClassicSwitches(ctx, adm.ID, d.pool())
	if err != nil {
		return nil, fmt.Errorf("reading the admin project's networks in the pool: %w", err)
	}
	var out []copyNet
	for _, s := range sws {
		out = append(out, copyNet{ID: s.ID, Name: s.Name})
	}
	edges, _ := d.c.Edges(ctx, adm.ID, d.pool()) // none before SCP 6.3.80
	for _, n := range scp.EdgeNetworks(edges, adm.ID, d.pool()) {
		out = append(out, copyNet{ID: n.SwitchID, Name: n.SwitchName, PortID: n.PortID, PortName: n.PortName})
	}
	return out, nil
}

// pickSwitch: a switch by id or name, an edge port group by its id or
// "Edge/port group". An edge by its name alone is not enough: its card
// needs a port group.
func pickSwitch(nets []copyNet, want string) (copyNet, error) {
	want = strings.TrimSpace(want)
	for _, n := range nets {
		if n.PortID == "" && (n.ID == want || strings.EqualFold(n.Name, want)) {
			return n, nil
		}
		if n.PortID != "" && (n.PortID == want || strings.EqualFold(n.label(), want)) {
			return n, nil
		}
	}
	var names []string
	for _, n := range nets {
		names = append(names, n.label())
	}
	if len(names) == 0 {
		return copyNet{}, fmt.Errorf("the admin project has no classic network or edge in this resource pool: create one in SCP (Networks, classic network) for the copy")
	}
	return copyNet{}, fmt.Errorf("the admin project has no classic network or edge port group %q in this resource pool (it has: %s)", want, strings.Join(names, ", "))
}

// netFor: the one that card i of a new VM is on while it copies.
func (d *Driver) netFor(nets []copyNet, i int) (copyNet, error) {
	want := ""
	if perCard := strings.Split(d.p["networks"], "\n"); i < len(perCard) {
		want = strings.TrimSpace(perCard[i])
	}
	if want == "" {
		want = d.p["network"]
	}
	if strings.TrimSpace(want) == "" {
		return copyNet{}, errors.New("choose the network the new VM connects to while it copies (network: a classic network of the admin project in this resource pool)")
	}
	sw, err := pickSwitch(nets, want)
	if err != nil {
		return copyNet{}, fmt.Errorf("card %d: %v", i+1, err)
	}
	return sw, nil
}

// cards: one switch per card of spec.
func (d *Driver) cards(ctx context.Context, spec *dest.VMSpec) ([]scp.ConfigCard, error) {
	nets, err := d.switches(ctx)
	if err != nil {
		return nil, err
	}
	var out []scp.ConfigCard
	for i, n := range spec.NICs {
		sw, err := d.netFor(nets, i)
		if err != nil {
			return nil, err
		}
		// Always an address of SCP's own while the boot image copies: the
		// source's (NICSpec.MAC) is given at BootDisk, with the VM off.
		out = append(out, scp.ConfigCard{SwitchID: sw.ID, PortID: sw.PortID, Model: n.Model, Connected: n.Connect})
	}
	return out, nil
}

// planned has plan look at what a new VM needs, in the lists that all creations share, and once
// more in new ones when it cannot go on with those: no VM is refused because of an old list.
func (d *Driver) planned(ctx context.Context, plan func(context.Context) error) error {
	began, shared := time.Now(), scp.Sharing(ctx, askonce.Lists)
	err := plan(shared)
	if err != nil && !scp.Unanswered(err) && ctx.Err() == nil && d.c.OldLists(began) {
		err = plan(shared)
	}
	return err
}

// Check verifies the datastore, its room and the networks without making
// anything.
func (d *Driver) Check(spec *dest.VMSpec) error {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	return d.planned(ctx, func(ctx context.Context) error {
		ds, _, err := d.datastore(ctx)
		if err != nil {
			return err
		}
		var need int64
		for _, mb := range spec.DiskMB {
			need += mb
		}
		if free := ds.FreeMB(); free > 0 && need > free {
			return fmt.Errorf("datastore %s has %d GB free but the disks need up to %d GB", ds.Name, free>>10, need>>10)
		}
		_, err = d.cards(ctx, spec)
		return err
	})
}

// Finding is one line of Checkup: what was looked at, what was found, or
// why it will not work.
type Finding struct {
	ID, Title, Detail string
	Err               error
}

// Checkup looks at what a new VM needs in this pool without making or
// changing anything: the datastore and its room, each network the
// destination names, and whether the boot image is in SCP already. It is
// what a first machine would otherwise be the first to find out.
func (d *Driver) Checkup() []Finding {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	ctx = scp.Sharing(ctx, askonce.Since(time.Now()))
	var out []Finding
	f := Finding{ID: "scp-datastore", Title: "Datastore in the resource pool"}
	if ds, all, err := d.datastore(ctx); err != nil {
		f.Err = err
	} else {
		how := "named by the destination"
		if strings.TrimSpace(d.p["storage"]) == "" {
			how = "chosen automatically: the virtual datastore with most room"
		}
		f.Detail = fmt.Sprintf("%s, %d GB free (%s; the pool has %d)", ds.Name, ds.FreeMB()>>10, how, len(all))
	}
	out = append(out, f)

	// Only when the destination names one: without it nothing is sent.
	if strings.TrimSpace(d.p["storage_policy"]) != "" {
		f = Finding{ID: "scp-policy", Title: "Storage policy of the new VMs' disks"}
		if ds, _, err := d.datastore(ctx); err != nil {
			f.Err = errors.New("not looked at: the datastore is not known")
		} else if p, err := d.policy(ctx, ds); err != nil {
			f.Err = err
		} else {
			f.Detail = fmt.Sprintf("%s on %s", p.Name, ds.Name)
		}
		out = append(out, f)
	}

	f = Finding{ID: "scp-network", Title: "Network of the new VMs while they copy"}
	if nets, err := d.switches(ctx); err != nil {
		f.Err = err
	} else {
		var wants, labels []string
		for _, w := range append([]string{d.p["network"]}, strings.Split(d.p["networks"], "\n")...) {
			if w = strings.TrimSpace(w); w != "" {
				wants = append(wants, w)
			}
		}
		if len(wants) == 0 {
			f.Err = errors.New("the destination names no network: choose the network the new VM connects to while it copies (a classic network of the admin project in this resource pool)")
		}
		seen := map[string]bool{}
		for _, w := range wants {
			sw, err := pickSwitch(nets, w)
			if err != nil {
				f.Err = err
				break
			}
			if l := sw.label(); !seen[l] {
				seen[l] = true
				labels = append(labels, l)
			}
		}
		if f.Err == nil {
			f.Detail = fmt.Sprintf("%s (of %d the admin project has in this pool)", strings.Join(labels, ", "), len(nets))
		}
	}
	out = append(out, f)
	out = append(out, d.room(ctx))

	f = Finding{ID: "scp-image", Title: "Boot image in SCP"}
	name, size := "", int64(0)
	if site := dest.SiteImage(); site != nil {
		if img, err := site(); err == nil {
			name, size = imageName(img.Name), img.Size
		}
	}
	ims, err := d.c.Images(ctx, "")
	switch {
	case err != nil:
		f.Err = fmt.Errorf("SCP did not list its images: %w", err)
	case strings.TrimSpace(d.p["image"]) != "":
		// An image a person put into SCP: used as it is, never uploaded,
		// so one that is missing stops the first VM (its own line id).
		f.ID = "scp-image-named"
		if im, err := d.namedImage(ims); err != nil {
			f.Err = err
		} else {
			f.Detail = fmt.Sprintf("%s, an image already in SCP, named by the destination (the manager uploads nothing; after a manager update it must be replaced by hand)", im.Name)
		}
	case name == "":
		f.Detail = "the manager's boot image is not built yet; it is uploaded when the first new VM is made"
	default:
		own, others, err := d.ownImage(ctx, ims, name, size)
		if err != nil {
			f.Err = err
			break
		}
		f.Detail = fmt.Sprintf("%s is not in SCP yet: it is uploaded when the first new VM is made (about a minute)", name)
		if own != nil {
			f.Detail = fmt.Sprintf("%s is in SCP for this pool", name)
		}
		if len(others) > 0 {
			f.Detail += "; " + othersText(others)
		}
	}
	return append(out, f)
}

// Memory this short, or CPU this busy, is said on the room line.
const (
	memShort = 0.10 // less than a tenth of the cluster's memory free
	cpuBusy  = 0.90
)

// room: the memory and CPU of the pool's cluster as SCP reports them. A
// short cluster is told, never a block (the manager shows it as a
// warning): CPU and memory are overcommitted on HCI, and the check does
// not know how many machines will come.
func (d *Driver) room(ctx context.Context) Finding {
	f := Finding{ID: "scp-room", Title: "Memory and CPU of the pool's cluster"}
	cls, err := d.c.Clusters(ctx)
	if err != nil {
		f.Err = fmt.Errorf("SCP did not list its clusters: %w", err)
		return f
	}
	var parts, short []string
	for _, cl := range cls {
		if cl.PoolID != d.pool() || cl.MemoryTotalMB <= 0 {
			continue
		}
		free := cl.MemoryTotalMB - cl.MemoryUsedMB
		if free < 0 {
			free = 0
		}
		name := orText(cl.Name, cl.ID)
		line := fmt.Sprintf("%s: %.0f of %.0f GB of memory free", name, free/1024, cl.MemoryTotalMB/1024)
		busy := 0.0
		if cl.CPUTotalMHz > 0 {
			busy = cl.CPUUsedMHz / cl.CPUTotalMHz
			line += fmt.Sprintf(", CPU %.0f%% busy", 100*busy)
		}
		parts = append(parts, line)
		if free < memShort*cl.MemoryTotalMB {
			short = append(short, fmt.Sprintf("cluster %s has %.0f GB of memory free", name, free/1024))
		}
		if busy > cpuBusy {
			short = append(short, fmt.Sprintf("cluster %s's CPU is %.0f%% busy", name, 100*busy))
		}
	}
	switch {
	case len(parts) == 0:
		f.Detail = "SCP reports no memory or CPU figures for this resource pool's cluster"
	case len(short) > 0:
		f.Err = fmt.Errorf("%s: new VMs may not start there, or would slow the ones that run (%s)", strings.Join(short, "; "), strings.Join(parts, "; "))
	default:
		f.Detail = strings.Join(parts, "; ")
	}
	return f
}

// ---------------------------------------------------------------------------
// The boot image

var (
	uploadMu    sync.Mutex
	uploadLocks = map[string]*sync.Mutex{}
)

func uploadLock(key string) func() {
	uploadMu.Lock()
	l := uploadLocks[key]
	if l == nil {
		l = &sync.Mutex{}
		uploadLocks[key] = l
	}
	uploadMu.Unlock()
	l.Lock()
	return l.Unlock
}

// imageName: the SCP image of the manager's boot image. Its name changes
// whenever the content does (dest.Image).
func imageName(file string) string { return strings.TrimSuffix(file, ".iso") }

// namedImage: the image the destination names ("image": an SCP image's id
// or name), which must be an active ISO image of this pool.
func (d *Driver) namedImage(ims []scp.Image) (scp.Image, error) {
	want := strings.TrimSpace(d.p["image"])
	for _, im := range ims {
		if im.ID != want && !strings.EqualFold(im.Name, want) {
			continue
		}
		switch {
		case !strings.EqualFold(im.DiskFormat, "ISO"):
			return scp.Image{}, fmt.Errorf("SCP image %s is not an ISO image: the destination needs this manager's boot image (hcimig ISO) as an ISO image", im.Name)
		case im.Status != "active":
			return scp.Image{}, fmt.Errorf("SCP image %s is not ready (status %s)", im.Name, orText(im.Status, "unknown"))
		case !im.InPool(d.pool()):
			return scp.Image{}, fmt.Errorf("SCP image %s is not in resource pool %s: add the pool to the image in SCP", im.Name, orText(d.p["pool_name"], d.pool()))
		case dest.ManagerInstaller(im.Name) != "":
			// Named before this check existed: refused at every create and
			// restart from the image, and on the destination's check.
			return scp.Image{}, errors.New(dest.ManagerInstaller(im.Name))
		}
		return im, nil
	}
	return scp.Image{}, fmt.Errorf("SCP has no image %q: upload this manager's boot image in SCP as an ISO image for the pool, or change the destination so that the manager uploads it", orText(d.p["image_name"], want))
}

// bootImage returns the manager's boot image as an SCP image in the pool,
// uploading it (once per SCP, pool and image) when SCP does not have it.
// A destination that names an image already in SCP gets that one, and
// nothing is uploaded. up (may be nil) hears of an upload, as
// dest.VMSpec.ImageUp does.
func (d *Driver) bootImage(ctx context.Context, up func(percent int)) (scp.Image, error) {
	if strings.TrimSpace(d.p["image"]) != "" {
		var im scp.Image
		err := d.planned(ctx, func(ctx context.Context) error {
			ims, err := d.c.Images(ctx, "")
			if err != nil {
				return fmt.Errorf("SCP did not list its images: %w", err)
			}
			im, err = d.namedImage(ims)
			return err
		})
		return im, err
	}
	site := dest.SiteImage()
	if site == nil {
		return scp.Image{}, errors.New("the manager's boot image is not available to this driver")
	}
	img, err := site()
	if err != nil {
		return scp.Image{}, fmt.Errorf("the manager's boot image is not available: %w", err)
	}
	spec := d.imageSpec(imageName(img.Name))
	if up != nil {
		// Looked for before the wait for another creation's upload, so that this
		// wait is said too.
		shared := scp.Sharing(ctx, askonce.Lists)
		if ims, err := d.c.Images(shared, ""); err == nil {
			if own, _, err := d.ownImage(shared, ims, spec.Name, img.Size); err == nil && own != nil {
				return *own, nil
			}
		}
		up(0)
		defer up(-1)
	}
	unlock := uploadLock(d.key + "|" + d.pool() + "|" + spec.Name)
	defer unlock()
	// Already there? Only the manager's own image is (ownImage); one of
	// that name that someone else made is left alone, and said. Asked anew: the
	// list from before does not hold what another creation has just uploaded.
	others := ""
	if ims, err := d.c.Images(scp.Sharing(ctx, askonce.Anew), ""); err == nil {
		own, oth, err := d.ownImage(ctx, ims, spec.Name, img.Size)
		if err != nil {
			return scp.Image{}, err
		}
		if own != nil {
			return *own, nil
		}
		if len(oth) > 0 {
			others = othersText(oth)
			d.tl.Infof("%s", others)
		}
	}
	// SCP's upload is signed over the file's hash, then sent: it needs a
	// file it can read twice. The image is spooled to a temporary file.
	sp := d.tl.Step("provision.upload-iso", trace.F{"image": spec.Name, "pool": d.pool(), "bytes": img.Size})
	f, err := spool(img)
	if err != nil {
		return scp.Image{}, sp.End(err)
	}
	defer func() { f.Close(); os.Remove(f.Name()) }()
	st, err := f.Stat()
	if err != nil {
		return scp.Image{}, sp.End(err)
	}
	var file io.ReadSeeker = f
	if up != nil {
		file = scp.Sent(f, st.Size(), up)
	}
	im, err := d.c.EnsureImage(ctx, spec, file, st.Size())
	if err != nil {
		return scp.Image{}, sp.End(fmt.Errorf("uploading the boot image to SCP: %w", err))
	}
	msg := fmt.Sprintf("boot image %s uploaded to SCP and distributed to the resource pool", spec.Name)
	if others != "" {
		msg += "; " + others
	}
	sp.EndMsg(nil, msg)
	d.removeOldImages(ctx, im)
	d.c.OldLists(time.Now())
	return im, nil
}

// PrepareBootImage puts the manager's boot image in SCP for this pool
// ahead of the first new VM, when a person asks for it (the key renewal's
// "upload now"). state: "listed" when SCP had it already, "uploaded" when
// it was sent now.
func (d *Driver) PrepareBootImage() (name, where, state string, err error) {
	where = "resource pool " + orText(d.p["pool_name"], d.pool())
	state = "uploaded"
	ctx, cancel := ctxFor(createTimeout)
	defer cancel()
	if site := dest.SiteImage(); site != nil && strings.TrimSpace(d.p["image"]) == "" {
		if img, e := site(); e == nil {
			if ims, e := d.c.Images(ctx, ""); e == nil {
				if own, _, e := d.ownImage(ctx, ims, imageName(img.Name), img.Size); e == nil && own != nil {
					state = "listed"
				}
			}
		}
	}
	im, err := d.bootImage(ctx, nil)
	if err != nil {
		return "", where, "", err
	}
	return im.Name, where, state, nil
}

// imageDesc: the boot image's description, with the manager that made it
// (within SCP's 100 characters).
func imageDesc(manager string) string {
	if manager == "" {
		return "hcimig boot image: new VMs start from it while they copy."
	}
	return "hcimig boot image of manager " + manager + ": new VMs start from it while they copy."
}

// imageSpec: the SCP image this manager makes of its boot image name, in
// the admin project.
func (d *Driver) imageSpec(name string) scp.ImageSpec {
	return scp.ImageSpec{Name: name, PoolIDs: []string{d.pool()}, Description: imageDesc(d.p["_manager"])}
}

// ownImage finds the manager's own boot image among ims: the one
// EnsureImage made (scp.Image.Made: the name, owned by the admin project
// the manager's sign-in uploads into, with this manager's description and
// the boot image's size), active and bound to the pool. others: the images
// of that name in the pool that are not the manager's, which no new VM
// starts from.
func (d *Driver) ownImage(ctx context.Context, ims []scp.Image, name string, size int64) (own *scp.Image, others []scp.Image, err error) {
	adm, err := d.c.AdminTenant(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("the owner of the boot image is not known: %w", err)
	}
	spec := d.imageSpec(name)
	for i := range ims {
		im := ims[i]
		switch {
		case im.Name != name:
		case !im.Made(spec, adm.ID, size):
			if im.InPool(d.pool()) {
				others = append(others, im)
			}
		case own == nil && im.Status == "active" && im.InPool(d.pool()):
			own = &im
		}
	}
	return own, others, nil
}

// othersText: the one line that says which images of the boot image's
// name were left alone.
func othersText(others []scp.Image) string {
	var parts []string
	for _, im := range others {
		parts = append(parts, fmt.Sprintf("%s (owner %s, %s)", im.ID, orText(im.OwnerID, "not given"), orText(im.Description, "no description")))
	}
	return fmt.Sprintf("SCP has %d image(s) named %s of another owner or not made by this manager, left alone: no new VM starts from them (%s)",
		len(others), others[0].Name, strings.Join(parts, "; "))
}

// removeOldImages deletes this manager's older boot images in the pool once
// a new one is up (one per release, about 190 MB each): only images whose
// description names this manager, never another manager's, and never one
// still in a CD drive of a VM hcimig made in the pool (a VM still copying
// boots from it again after a restart). Done once per new image; what
// fails is said and left.
func (d *Driver) removeOldImages(ctx context.Context, cur scp.Image) {
	mgr := d.p["_manager"]
	if mgr == "" {
		return
	}
	ims, err := d.c.Images(ctx, "")
	if err != nil {
		d.tl.Infof("older boot images not checked: %v", err)
		return
	}
	adm, err := d.c.AdminTenant(ctx)
	if err != nil {
		d.tl.Infof("older boot images not checked: %v", err)
		return
	}
	var old []scp.Image
	for _, im := range ims {
		if im.ID != cur.ID && strings.HasPrefix(im.Name, "hcimig-site-") && im.InPool(d.pool()) && im.OwnerID == adm.ID && im.Description == d.imageSpec(im.Name).Description {
			old = append(old, im)
		}
	}
	if len(old) > 0 {
		beside(func() { d.removeUnused(old) })
	}
}

// beside: what a creation does not wait for (tests do).
var beside = func(f func()) { go f() }

// removeUnused deletes those of old that no VM holds. SCP's list does not carry the CD
// drives, so the VMs that hcimig made in the pool are read one by one, those that were
// migrated long ago too. SCP takes seconds for each: with a thousand of them the creation
// that had uploaded the new image ran out of its time in here, and with it all that waited
// for the same upload. One pool of an SCP after the other.
func (d *Driver) removeUnused(old []scp.Image) {
	defer uploadLock(d.key + "|older images")()
	ctx, cancel := d.stepCtx(unusedTimeout)
	defer cancel()
	used := map[string]bool{}
	srvs, err := d.c.Servers(ctx, d.pool(), "")
	if err != nil {
		d.tl.Infof("older boot images kept: the pool's VMs could not be read: %v", err)
		return
	}
	for _, s := range srvs {
		if !strings.HasPrefix(s.Description, vmDesc) {
			continue
		}
		full, err := d.c.FindVM(ctx, s.ID)
		if errors.As(err, new(platform.NoVM)) {
			continue // deleted since the list was read
		}
		if err != nil {
			d.tl.Infof("older boot images kept: VM %s could not be read: %v", s.Name, err)
			return
		}
		for _, cd := range full.CDs {
			used[cd.ImageID] = true
		}
	}
	for _, im := range old {
		if used[im.ID] {
			d.tl.Infof("older boot image %s kept: a VM still has it in a CD drive", im.Name)
			continue
		}
		if err := d.c.DeleteImage(ctx, im.ID); err != nil {
			d.tl.Infof("older boot image %s not deleted: %v", im.Name, err)
			continue
		}
		d.tl.Infof("older boot image %s of this manager deleted from SCP: no VM uses it", im.Name)
	}
}

func spool(img *dest.Image) (*os.File, error) {
	if img.Open == nil {
		return nil, fmt.Errorf("the boot image %s cannot be read", img.Name)
	}
	r, err := img.Open()
	if err != nil {
		return nil, fmt.Errorf("reading the boot image: %w", err)
	}
	defer r.Close()
	f, err := os.CreateTemp("", "hcimig-scp-image-*.iso")
	if err != nil {
		return nil, err
	}
	os.Chmod(f.Name(), 0o600)
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, fmt.Errorf("reading the boot image: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, err
	}
	return f, nil
}

// ---------------------------------------------------------------------------
// The steps

// Create makes the VM, stopped, as described in the package comment.
func (d *Driver) Create(spec *dest.VMSpec) (*dest.VM, error) {
	spec = dest.WithEvenCores(spec)
	disks := dest.DiskTime(spec.DiskMB) // large ones take the platform longer
	ctx, cancel := d.stepCtx(createTimeout + disks)
	defer cancel()
	ctx = scp.Longer(ctx, disks)
	var ds scp.Datastore
	var all []scp.Datastore
	var cards []scp.ConfigCard
	var pol scp.StoragePolicy
	err := d.planned(ctx, func(ctx context.Context) (err error) {
		if ds, all, err = d.datastore(ctx); err != nil {
			return err
		}
		if cards, err = d.cards(ctx, spec); err != nil {
			return err
		}
		pol, err = d.policy(ctx, ds)
		return err
	})
	if err != nil {
		return nil, notYet(err)
	}
	im, err := d.bootImage(ctx, spec.ImageUp)
	if err != nil {
		return nil, notYet(err)
	}
	// What finds the VM again when nobody sees its creation end.
	asked := &dest.VM{Name: spec.Name}
	noted := func() {
		if spec.Asked != nil {
			spec.Asked(*asked)
		}
	}
	cs := scp.ConfigSpec{Name: spec.Name,
		Named:  func(id string) { asked.ID = id; noted() },
		PoolID: d.pool(), DatastoreID: ds.ID, GroupID: d.p["group"], StoragePolicyID: pol.PolicyID,
		Cores: dest.CopyCores(spec), MemoryMB: spec.MemoryMB, DiskMB: spec.DiskMB,
		VirtIO: spec.DiskBus != "ide", UEFI: spec.Firmware == "uefi", CDFirst: true, Cards: cards, TPM: spec.TPM, UUID: spec.UUID}
	if cs.Cores != spec.CPUs {
		// dest.MinCopyCoresUEFI says why; BootDisk gives the system its own.
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("the new VM gets %d cores while it copies instead of the source's %d: with UEFI firmware and one core the boot image does not start on Sangfor HCI, which runs SCP's VMs. It gets %d at the switch to its own disk",
			cs.Cores, spec.CPUs, spec.CPUs), trace.F{"copy_cores": cs.Cores, "cores": spec.CPUs, "firmware": spec.Firmware})
	}
	if cs.Cores > 1 {
		cs.Sockets = d.nodeCPU(ctx).SocketsFor(cs.Cores, spec.OS)
		asked.Cores, asked.Sockets = cs.Cores/cs.Sockets, cs.Sockets
	}
	if cs.Sockets > 1 {
		d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("the new VM gets %s: they do not fit into one processor of the pool's smallest node", dest.CoresText(cs.Cores, cs.Sockets)), trace.F{"cores": cs.Cores, "sockets": cs.Sockets})
	}
	// While the boot image copies, the VM is a Linux VM: it is what runs
	// in it, and SCP refuses VirtIO disks for a Windows guest type without
	// its tools, so a Windows gets its own at the switch to its disk. A Linux
	// has it from now on: at the switch that is 12 s with the source off.
	cs.OS = scp.LinuxOS
	if g := scp.GuestOSFor(spec.OS); spec.OS != "" && (!cs.VirtIO || !g.Windows()) {
		cs.OS = g
	}
	// SCP does not say on which datastore it put the image's file: the
	// chosen one first, then the pool's others.
	order := []scp.Datastore{ds}
	for _, s := range all {
		if s.ID != ds.ID {
			order = append(order, s)
		}
	}
	sp := d.tl.Step("provision.create", trace.F{"name": spec.Name, "pool": d.pool(), "datastore": ds.Name, "image": im.Name, "storage_policy": pol.Name})
	// open: whether the VM is made is not known from the error. SCP named it
	// and its task did not say no, or the time for all of it (the upload of
	// the boot image too) ended in the middle of the order.
	open := false
	create := func() (scp.Server, error) {
		// A try before this one was refused: what SCP still shows of its VM
		// is not this one.
		asked.ID, asked.Mark = "", newMark()
		cs.Description = vmDesc + " (" + asked.Mark + ")"
		noted()
		srv, err := d.c.CreateFromConfig(ctx, cs)
		if open = err != nil && (scp.Unanswered(err) || ctx.Err() != nil || srv.ID != "" && !errors.As(err, new(*scp.TaskError))); open {
			look, done := d.stepCtx(createTimeout + disks) // with a time of its own
			defer done()
			srv, open, err = d.lostCreation(look, asked, spec.DiskMB, noted, err)
		}
		return srv, err
	}
	var srv scp.Server
	byID := false // the boot image goes into its drive after the creation
	tools := []scp.CDPath{scp.ToolsISO}
	if (spec.OnIDE || !cs.VirtIO) && len(spec.DiskMB) > 2 {
		tools = nil // a system on IDE sees four places: the third disk needs that of the second CD drive
	}
	ask := func() {
		byID = false
		for i, where := range order {
			cs.CDs = append([]scp.CDPath{scp.ImagePath(where.ID, im)}, tools...)
			srv, err = create()
			if err == nil || open || !noSuchImage(err) || i == len(order)-1 {
				break
			}
			d.tl.Infof("the boot image is not at %s; trying the pool's next datastore", cs.CDs[0])
		}
		// Not at the path on any datastore (field report 2026-12-04, SCP
		// 6.11.3: "The image file (data2/iso/..._acmp_0fdf.iso) does not
		// exist", the last datastore tried): the VM is made on the chosen
		// datastore without it, and the image goes into its drive by id.
		if !open && noSuchImage(err) {
			d.tl.Infof("SCP has the boot image at none of the paths tried (%v); making the VM without it and putting the image into its CD drive by id", err)
			byID = true
			cs.CDs = tools
			srv, err = create()
			if !open && noSuchImage(err) && tools != nil {
				// HCI's tools ISO is not where it is on 6.12 either: no CD at all.
				d.tl.Infof("SCP does not take HCI's tools ISO either (%v); making the VM with no CD", err)
				cs.CDs = nil
				srv, err = create()
			}
		}
	}
	// As a VM made on HCI: dynamic disks (thin where that ends), NUMA, the
	// KVM clock, Pause-Loop Exiting. SCP's no may be about one of these: it
	// is asked once more without them, when it has nothing of the VM, and
	// after a second such VM (one may be chance) without them at once. So it
	// is after a no that left a VM behind: a person deletes that one and
	// tries again, and must not get the same no for ever.
	const without = "with the disks' allocation left to SCP and without NUMA, Pause-Loop Exiting and a Linux system's KVM clock"
	cluster := d.key + "|" + d.pool()
	v, _ := plainSCPs.Load(cluster)
	noes, _ := v.(int)
	// uuidNo: SCP's no to a VM with the hardware id of its source. A no that left a VM
	// behind is not provoked a second time either.
	var uuidNo error
	if v, _ := refusedUUIDs.Load(cluster + "|" + spec.UUID); v != nil {
		uuidNo, cs.UUID = v.(error), ""
	}
	if noes > 1 {
		d.tl.Infof("the new VM is asked for %s: this SCP refused VMs with them", without)
	} else {
		cs.AsOnHCI = true
		for i, mb := range spec.DiskMB {
			cs.Allocation = append(cs.Allocation, "METADATA")
			if gb := (mb + 1023) / 1024; gb > dest.DynamicEndsGB {
				cs.Allocation[i] = "OFF"
				d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("disk %d (%s): thin, because the platform's dynamic allocation ends below that size", i+1, dest.SizeText(gb)), nil)
			}
		}
	}
	ask()
	refused := func() bool { return err != nil && !open }
	kept := refused() && !d.forgotten(ctx, srv.ID)
	// SCP's no may be about the hardware id: the same VM without it. When that is
	// refused too, it was not the id.
	withoutUUID := func() {
		if cs.UUID == "" || !refused() {
			return
		}
		if kept {
			refusedUUIDs.Store(cluster+"|"+cs.UUID, err)
			return
		}
		no := err
		d.tl.Infof("SCP did not take the new VM (%v): asked once more, without the hardware id of its source", no)
		cs.UUID = ""
		if ask(); refused() {
			cs.UUID, kept = spec.UUID, !d.forgotten(ctx, srv.ID)
			return
		}
		uuidNo = no
	}
	withoutUUID()
	switch {
	case noes > 1:
	case err == nil:
		plainSCPs.Delete(cluster)
	case kept:
		plainSCPs.Store(cluster, 2)
	case refused():
		d.tl.Infof("SCP did not take the new VM (%v): asked once more, %s", err, without)
		cs.AsOnHCI, cs.Allocation = false, nil
		if cs.VirtIO {
			cs.OS = scp.LinuxOS
		}
		if ask(); err == nil {
			plainSCPs.Store(cluster, noes+1)
		}
		kept = refused() && !d.forgotten(ctx, srv.ID)
		withoutUUID()
	}
	if err != nil {
		d.c.OldLists(time.Now()) // what it was planned from may be the reason
	}
	if open {
		return asked, sp.End(err)
	}
	if ctx.Err() != nil { // the VM was found after the time for its order was over
		ctx, cancel = d.stepCtx(createTimeout)
		defer cancel()
	}
	if err != nil {
		if spec.TPM {
			// An SCP without a virtual TPM may refuse the field: say so.
			err = fmt.Errorf("%w (the VM was asked with a TPM 2.0, because the source has one or the machine's setting asks for it: an SCP version without a virtual TPM refuses that. Set \"TPM 2.0 on the new VM\" to off for this machine and try again)", err)
		}
		if srv.ID != "" && kept {
			return &dest.VM{ID: srv.ID, Name: spec.Name}, sp.End(err)
		}
		return nil, sp.End(err)
	}
	if byID {
		if _, err := d.c.SetCDImage(ctx, srv.ID, "ide2", im.ID); err != nil {
			return &dest.VM{ID: srv.ID, Name: srv.Name}, sp.End(fmt.Errorf("SCP made VM %s but did not take the boot image %s into its CD drive: %v (delete the VM in SCP and try again)", srv.Name, im.Name, err))
		}
		if srv, err = d.c.Server(ctx, srv.ID); err != nil {
			return &dest.VM{ID: srv.ID, Name: srv.Name}, sp.End(fmt.Errorf("reading the new VM: %w", err))
		}
	}
	if len(srv.Disks) > 0 && srv.Disks[0].Allocation != "" {
		d.tl.Infof("SCP made the disks of VM %s with allocation %q", srv.Name, srv.Disks[0].Allocation)
	}
	vm := &dest.VM{ID: srv.ID, Name: srv.Name, NoTools: byID || tools == nil, Cores: asked.Cores, Sockets: asked.Sockets, GivenUUID: srv.UUID}
	if cs.AsOnHCI {
		vm.GuestOS = cs.OS.String() // with all that SetOS sets beside it
	}
	if spec.UUID != "" && !strings.EqualFold(srv.UUID, spec.UUID) {
		vm.GivenUUID, vm.UUIDNote = "", "SCP did not give the new VM the hardware id of its source (its record does not show it): it has one of its own"
		if uuidNo != nil {
			vm.UUIDNote = fmt.Sprintf("SCP did not take the new VM with the hardware id of its source (%v): it has one of its own", uuidNo)
		}
		d.tl.Event(trace.Warn, "provision.create", fmt.Sprintf("VM %s: %s", srv.Name, vm.UUIDNote), trace.F{"server": srv.ID, "uuid": spec.UUID, "uuid_shown": srv.UUID})
	}
	if len(srv.CDs) > 1 && len(spec.DiskMB) > 2 {
		vm.IDESeen = 2
	}
	for _, cd := range srv.Cards {
		vm.MACs = append(vm.MACs, cd.MAC)
	}
	// The boot image must be in the first CD drive: SCP links a drive
	// given the image's path to the image.
	inCD := false
	for _, cd := range srv.CDs {
		inCD = inCD || cd.ImageID == im.ID || strings.HasSuffix(cd.Location, ":"+scp.ImagePath("", im).Path)
	}
	if !inCD && len(srv.CDs) > 0 {
		return vm, sp.End(fmt.Errorf("SCP made VM %s but its CD drives do not hold the boot image %s: delete the VM in SCP and try again", srv.Name, im.Name))
	}
	if byID {
		sp.EndMsg(nil, fmt.Sprintf("VM %s made through SCP in resource pool %s (datastore %s), the boot image in its CD drive by id; HCI's tools ISO is not in the VM (SCP keeps only the drive it is given)%s", srv.Name, d.pool(), ds.Name, map[bool]string{true: "; with a TPM 2.0"}[cs.TPM]))
		return vm, nil
	}
	sp.EndMsg(nil, fmt.Sprintf("VM %s made through SCP in resource pool %s (datastore %s), the boot image and HCI's tools ISO in its CD drives%s", srv.Name, d.pool(), ds.Name, map[bool]string{true: "; with a TPM 2.0"}[cs.TPM]))
	return vm, nil
}

// refusedUUIDs: by SCP, pool and hardware id, its no to a VM with that id which left a
// VM behind.
var refusedUUIDs sync.Map

// GivesHardwareID: SCP takes one only for a VM that is being made (dest.HardwareIDGiver).
func (d *Driver) GivesHardwareID() bool { return false }

// uuidStays: the hardware id that this VM was made with is in its record also after the
// changes of the switch to its own disk.
func (d *Driver) uuidStays(ctx context.Context, vm *dest.VM, rec *lastRecord) {
	if vm.GivenUUID == "" {
		return
	}
	s, err := rec.get(ctx)
	if err != nil || strings.EqualFold(s.UUID, vm.GivenUUID) {
		return
	}
	vm.UUIDNote = "SCP took the hardware id of its source from the new VM again when it was switched to its own disk: it has another one now"
	d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.UUIDNote), trace.F{"server": vm.ID, "uuid": vm.GivenUUID, "uuid_shown": s.UUID})
	vm.GivenUUID = ""
}

// plainSCPs: by SCP and pool, how many VMs made as on HCI it refused and then
// made without that (2: not asked for it any more).
var plainSCPs sync.Map

// forgotten: SCP has nothing of a VM whose creation it ended with a no. It
// names a VM before it makes it, so what is left is there under that id; it
// is given a moment to clear that away.
func (d *Driver) forgotten(ctx context.Context, id string) bool {
	for end := time.Now().Add(madeWait / 2); id != ""; {
		asked := time.Now()
		if _, err := d.c.Server(ctx, id); scp.IsNotFound(err) {
			break
		}
		if time.Now().After(end) || ctx.Err() != nil {
			return false
		}
		time.Sleep(askonce.Pause(pollEvery, time.Since(asked)))
	}
	return true
}

// newMark: a word of its own for a VM's description.
func newMark() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// vmMade looks for the VM that a creation asked for: by its id when SCP
// said one, else by the word in its description. whole: it has the disks it
// was asked with and SCP is not at work on it.
func (d *Driver) vmMade(ctx context.Context, asked *dest.VM, disks int) (srv scp.Server, there, whole bool, err error) {
	id := asked.ID
	if id == "" {
		all, err := d.c.Named(ctx, d.pool(), asked.Name)
		if err != nil {
			return srv, false, false, err
		}
		for _, s := range all {
			if asked.Mark == "" {
				continue
			}
			if s.Description == "" { // a list that leaves it out
				if s, err = d.c.Server(ctx, s.ID); err != nil && !scp.IsNotFound(err) {
					return srv, false, false, err
				}
			}
			if strings.Contains(s.Description, "("+asked.Mark+")") {
				id = s.ID
			}
		}
		if id == "" {
			return srv, false, false, nil
		}
	}
	srv, err = d.c.Server(ctx, id)
	if scp.IsNotFound(err) {
		return srv, false, false, nil
	}
	if err != nil {
		return srv, false, false, err
	}
	st := stateOf(srv)
	return srv, true, len(srv.Disks) >= disks && (st == "stopped" || st == "running"), nil
}

// lostCreation follows a creation whose answer or whose task SCP does not
// show (err) in SCP's own record of the VM: the VM once it is complete. One
// that SCP does not have may still come: no second one is asked for, the
// error is dest.ErrNoAnswer, and the caller looks for it later (FindAsked).
// Unless SCP answered, with an error of its own: that was its no then. open: what
// became of the order is still not known.
func (d *Driver) lostCreation(ctx context.Context, asked *dest.VM, diskMB []int64, noted func(), err error) (srv scp.Server, open bool, _ error) {
	var since time.Time
	for {
		looked := time.Now()
		srv, there, whole, e := d.vmMade(ctx, asked, len(diskMB))
		took := time.Since(looked)
		if e != nil {
			// Also when SCP refuses to say: the VM may be there.
			return srv, true, noAnswer{fmt.Errorf("SCP did not answer the order to create the VM, nor whether it exists: %w", e)}
		}
		if there && asked.ID == "" {
			asked.ID = srv.ID
			noted()
		}
		if whole {
			d.tl.Event(trace.Info, "provision.create", fmt.Sprintf("SCP's answer to the creation of VM %s was lost (%v); SCP shows that it was made", asked.Name, err), trace.F{"server": srv.ID})
			return srv, false, nil
		}
		if since.IsZero() {
			since = time.Now()
		}
		limit := madeWait
		if scp.OwnError(err) {
			limit = ownErrorWait // it is asked for again after that: never while it may be there
		}
		if there {
			limit = 10*madeWait + dest.DiskTime(diskMB) // it is being made
		}
		if time.Since(since) >= limit {
			if there {
				return srv, true, fmt.Errorf("SCP did not answer while it created the VM (%v), and the VM is not complete", err)
			}
			if scp.OwnError(err) {
				return scp.Server{}, false, notShown{fmt.Errorf("SCP ended the order to create the VM with an error of its own, and does not show the VM: %w", err)}
			}
			return srv, true, noAnswer{fmt.Errorf("SCP did not answer the order to create the VM, and does not show it: %w", err)}
		}
		select {
		case <-ctx.Done():
			return srv, true, noAnswer{ctx.Err()}
		case <-time.After(askonce.Pause(pollEvery, took)):
		}
	}
}

// madeWait: how long a VM whose creation SCP did not confirm is looked for.
var madeWait = time.Minute

// ownErrorWait: the same after an error of SCP's own. SCP 6.12 was seen carrying out
// orders that it had answered with HTTP 500, and its list of the VMs was up to a
// minute and a half old (2026-12-25). It has been older: the VM is looked for once
// more when a person orders it again (dest.ErrNotShown).
var ownErrorWait = 4 * time.Minute

// notShown is an error of SCP's own to the creation of a VM that SCP does not show
// (dest.ErrNotShown).
type notShown struct{ error }

func (e notShown) Is(target error) bool { return target == dest.ErrNotShown }
func (e notShown) Unwrap() error        { return e.error }

// showsWithin: SCP 6.12 was seen showing a new VM for the first time between 3 min 38 s
// and 4 min 46 s after an order that it had not answered (2026-12-25): twice that time.
const showsWithin = 10 * time.Minute

// ShowsWithin is dest.SlowToShow: how long SCP may need until it shows a VM.
func (d *Driver) ShowsWithin() time.Duration { return showsWithin }

// FindAsked looks for a new VM whose creation was asked for and whose end
// nobody saw (dest.AskedFinder).
func (d *Driver) FindAsked(asked *dest.VM, disks int) (*dest.VM, bool, error) {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	srv, there, whole, err := d.vmMade(ctx, asked, disks)
	if err != nil || !there {
		return nil, false, outcome(err)
	}
	vm, image := &dest.VM{ID: srv.ID, Name: srv.Name, Cores: asked.Cores, Sockets: asked.Sockets, GivenUUID: srv.UUID}, false
	for _, cd := range srv.Cards {
		vm.MACs = append(vm.MACs, cd.MAC)
	}
	for _, cd := range srv.CDs {
		image = image || strings.Contains(cd.Location, "hcimig") || cd.ImageID != "" // the boot image is in it
	}
	return vm, whole && image, nil
}

func (d *Driver) server(ctx context.Context, vm *dest.VM) (scp.Server, error) {
	if vm == nil || vm.ID == "" {
		return scp.Server{}, errors.New("the new VM has no SCP id")
	}
	return d.c.Server(ctx, vm.ID)
}

func stateOf(s scp.Server) string {
	switch {
	case s.Status != "":
		return s.Status
	case s.PowerState == "on":
		return "running"
	case s.PowerState == "off":
		return "stopped"
	}
	return "unknown"
}

// waitState polls until SCP says the VM is want.
func (d *Driver) waitState(ctx context.Context, vm *dest.VM, want string) error {
	deadline := time.Now().Add(powerWait)
	last := ""
	for {
		asked := time.Now()
		s, err := d.server(ctx, vm)
		took := time.Since(asked)
		if scp.Unanswered(err) {
			deadline = deadline.Add(took) // SCP was away, not the VM
		}
		if err == nil {
			if last = stateOf(s); last == want {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("SCP still says the VM is %s after %s, not %s", orText(last, "unknown"), powerWait, want)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(askonce.Pause(pollEvery, took)):
		}
	}
}

func orText(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Power says whether the VM runs, in SCP's words (dest.PowerReporter).
func (d *Driver) Power(vm *dest.VM) (string, error) {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	s, err := d.server(ctx, vm)
	if err != nil {
		return "", outcome(err)
	}
	return stateOf(s), nil
}

// Start powers the VM on and waits until SCP says it runs (dest.Starter).
//
// An order whose answer was lost may have been carried out: what SCP says of
// the VM decides. While it stays off the order is given again, soon, because
// both machines are off then. A no to an order given again is not the end: the
// one before may be under way after all.
func (d *Driver) Start(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(stepTimeout)
	defer cancel()
	// The switch to its own disk has just shown that it is off. When somebody started it since,
	// the order ends in a look at it.
	if vm != nil && d.c.SeenOff(vm.ID, offKnown) {
		return d.start(ctx, vm, scp.Server{Status: "stopped", PowerState: "off"})
	}
	if s, err := d.server(ctx, vm); err == nil {
		return d.start(ctx, vm, s)
	}
	return d.start(ctx, vm)
}

// offKnown: for so long after hcimig itself saw a VM off, it is started without being asked
// for: with the source off, that question takes SCP 1 to 13 s (6.12, the lab, 2026-12-26).
const offKnown = 10 * time.Minute

// start is Start with the VM's record as it was just read, which is not read again
// for the order.
func (d *Driver) start(ctx context.Context, vm *dest.VM, was ...scp.Server) error {
	if len(was) > 0 && stateOf(was[0]) == "running" {
		return nil
	}
	began := time.Now()
	for try := 1; ; try++ {
		err := d.c.Start(ctx, vm.ID, was...)
		switch {
		case err == nil:
			return outcome(d.waitState(ctx, vm, "running"))
		case scp.Unanswered(err) && d.staysOff(ctx, vm):
			if try == startTries {
				return outcome(err)
			}
			d.tl.Infof("SCP did not answer the order to start VM %s (%v) and says that it is off: the order is given again", vm.ID, err)
			continue
		case try == 1 && scp.Later(err) && time.Since(began) < powerWait:
			// The edits before it are not through on the platform yet.
			wait := againIn(time.Since(began))
			d.tl.Infof("SCP puts off the order to start VM %s (%v): it is given again in %s", vm.ID, err, wait.Round(time.Second))
			select {
			case <-ctx.Done():
				return outcome(err)
			case <-time.After(wait):
			}
			try--
			continue
		case errors.As(err, new(*scp.SignInRefused)):
			return err
		case !scp.Unanswered(err) && try == 1:
			if s, e := d.server(ctx, vm); e == nil && stateOf(s) == "running" {
				return nil // somebody started it since it was seen off
			}
			return err
		}
		if e := d.waitState(ctx, vm, "running"); e != nil {
			return outcome(fmt.Errorf("%w (%v)", err, e))
		}
		return nil
	}
}

// startSettles: how long SCP may call a VM stopped that it was told to start.
// After that an order without an answer counts as one that never arrived.
var startSettles = 20 * time.Second

// startTries: how often an order to start a VM is given that gets no answer.
const startTries = 4

// staysOff: SCP says that the VM is stopped, and goes on saying it for
// startSettles. The time in which SCP does not answer does not count.
func (d *Driver) staysOff(ctx context.Context, vm *dest.VM) bool {
	var since time.Time
	for {
		asked := time.Now()
		s, err := d.server(ctx, vm)
		took := time.Since(asked)
		switch {
		case scp.Unanswered(err):
			since = time.Time{}
		case err != nil || stateOf(s) != "stopped":
			return false
		case since.IsZero():
			since = time.Now()
		case time.Since(since) >= startSettles:
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(askonce.Pause(pollEvery, took)):
		}
	}
}

// againIn: how long after a refusal an order is given again, when the first one was given so
// long ago. What refuses it is often over in a moment, and the source may be off.
func againIn(since time.Duration) time.Duration {
	wait := since / 2
	if wait > stopAgainWait {
		wait = stopAgainWait
	}
	if wait < stopSoonWait && stopSoonWait < stopAgainWait {
		wait = stopSoonWait
	}
	return wait
}

// arrived: what SCP says of the VM once it no longer moves it to another node, "" when it does
// not say.
func (d *Driver) arrived(ctx context.Context, vm *dest.VM) string {
	for began := time.Now(); ; {
		asked := time.Now()
		s, err := d.server(ctx, vm)
		st := ""
		if err == nil {
			st = stateOf(s)
		}
		if st != "migrate" || time.Since(began) > powerWait {
			return st
		}
		select {
		case <-ctx.Done():
			return st
		case <-time.After(askonce.Pause(pollEvery, time.Since(asked))):
		}
	}
}

// BootImage starts the new VM from the boot image.
//
// Before that it gets the guest type of its own system: at the switch to its disk that order is
// 14 s with the source off (6.12, the lab, 2026-12-26). A VM that changes its cores there needs
// the order there anyway. SCP takes the switch from a Windows without its tools and leaves its
// disks on VirtIO (scp.SwitchToDisk), but not when it has more than windowsPlaces disks and CD
// drives: such a VM is a Linux VM until its switch is done.
func (d *Driver) BootImage(vm *dest.VM, spec *dest.VMSpec) error {
	g := scp.GuestOSFor(spec.OS)
	if spec.OS != "" && vm.GuestOS != g.String() && dest.CopyCores(spec) == spec.CPUs && !(g.Windows() && d.typeLate()) {
		ctx, cancel := d.stepCtx(stepTimeout)
		defer cancel()
		s, err := (&lastRecord{d: d, vm: vm}).get(ctx)
		if err == nil && stateOf(s) == "stopped" && !(g.Windows() && manyDrives(s)) {
			err = d.setOS(scp.Optional(ctx, optionalWait), vm, g, 0, s)
		}
		if err != nil {
			d.tl.Infof("the guest type of VM %s could not be set before its first start (%v): it is set when the VM is switched to its own disk", vm.ID, err)
		}
	}
	return d.Start(vm)
}

// windowsPlaces: so many disks and CD drives together SCP leaves a Windows VM without its tools
// when it is edited, on whatever bus they are. A new VM has two CD drives.
const windowsPlaces = 4

func manyDrives(s scp.Server) bool { return len(s.Disks)+len(s.CDs) > windowsPlaces }

// lateTypes: by SCP and pool, those that refused the switch of a VM that had the guest type of
// its Windows already. It stays a Linux VM there until then.
var lateTypes sync.Map

func (d *Driver) typeLate() bool {
	_, late := lateTypes.Load(d.key + "|" + d.pool())
	return late
}

// switched orders the edit by which vm starts from its own disk, or from the boot image again.
// SCP makes no Windows VM with VirtIO disks before the tools are in it. Where it refuses this
// edit for that reason as well, the VM is a Linux VM for the time of it.
func (d *Driver) switched(ctx context.Context, vm *dest.VM, sw scp.SwitchOptions) (string, *scp.Server, error) {
	asLinux := func() bool {
		err := d.setOS(scp.Optional(ctx, optionalWait), vm, scp.LinuxOS, 0)
		if err != nil {
			d.tl.Infof("the guest type of VM %s could not be set to Linux for the change of its disks (%v): carried on", vm.ID, err)
		}
		return err == nil
	}
	helped := false
	switch {
	case sw.KeepIDE || strings.HasPrefix(vm.GuestOS, "linux "):
	case d.typeLate():
		asLinux()
	default:
		tried := false
		sw.Refused = func(err error) bool {
			if helped = !tried && aboutVirtIO(err); helped {
				tried, helped = true, asLinux()
			}
			return helped
		}
	}
	text, now, err := d.c.SwitchAndRead(ctx, vm.ID, sw)
	if err == nil && helped && (now == nil || !manyDrives(*now)) { // else it is this VM alone, which got a disk since
		lateTypes.Store(d.key+"|"+d.pool(), true)
	}
	return text, now, err
}

// aboutVirtIO: SCP's no names what it does not do for a Windows VM without its tools.
func aboutVirtIO(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "virtio") || strings.Contains(m, "vmtool")
}

func (d *Driver) stop(ctx context.Context, vm *dest.VM) error { return d.stopIt(ctx, vm, false) }

// stopIt is stop. runs: the VM ran a moment ago, which SCP need not be asked.
func (d *Driver) stopIt(ctx context.Context, vm *dest.VM, runs bool) error {
	var was []scp.Server // as in Start
	if runs {
		was = append(was, scp.Server{Status: "running", PowerState: "on"})
	} else if s, ok := d.c.Known(vm.ID, 10*time.Second); ok && stateOf(s) == "running" {
		was = append(was, s) // one that was off a moment ago may run: that is asked
	} else if s, err := d.server(ctx, vm); err == nil {
		if stateOf(s) == "stopped" {
			return nil
		}
		was = append(was, s)
	}
	// The boot image keeps nothing that is not on the disks or with the
	// manager: powered off, as on the HCI route.
	//
	// A refusal is not the end: SCP 6.12.0 answered a power-off with an
	// error of its own making (HTTP 500, a Python exception as text, no
	// task; lab, 2026-12-05) and took the same call later. The VM's state
	// is read after every refusal, and the call is made again when it
	// still runs. Powering off a VM that is off changes nothing.
	//
	// The usual reason is a move: SCP moves a VM that works to another node by
	// itself, and says of one that is just arriving "VM (...) is not running."
	// (the lab, 2026-12-27, with the source off). So the order is given again as
	// soon as SCP no longer says "migrate".
	var last error
	for try, began := 1, time.Now(); try <= stopTries; try++ {
		err := d.c.Stop(ctx, vm.ID, true, was...)
		if err == nil {
			return d.waitState(ctx, vm, "stopped")
		}
		last = err
		st := d.arrived(ctx, vm)
		if st == "stopped" {
			d.tl.Event(trace.Warn, "boot.power-off", fmt.Sprintf("SCP refused the power-off (%v) and says the VM is off: carried on", err),
				trace.F{"server": vm.ID, "try": try, "error": err.Error()})
			return nil
		}
		if try == stopTries {
			break
		}
		wait := againIn(time.Since(began))
		d.tl.Event(trace.Warn, "boot.power-off", fmt.Sprintf("SCP refused the power-off (try %d of %d): %v. Asked again in %s", try, stopTries, err, wait.Round(time.Second)),
			trace.F{"server": vm.ID, "try": try, "error": err.Error(), "state": st})
		select {
		case <-ctx.Done():
			return fmt.Errorf("powering off: %v", last)
		case <-time.After(wait):
		}
		if s, serr := d.server(ctx, vm); serr == nil && stateOf(s) == "stopped" {
			return nil // the refused call went through after all
		}
	}
	return outcome(fmt.Errorf("powering off: SCP refused it %d times, the last time with: %w", stopTries, last))
}

// LoadTools confirms HCI's tools ISO is in a CD drive of the VM
// (dest.ToolsLoader). It was put there when the VM was made: SCP cannot
// add it to a VM later.
func (d *Driver) LoadTools(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(stepTimeout)
	defer cancel()
	s, err := d.server(ctx, vm)
	if err != nil {
		return err
	}
	for _, cd := range s.CDs {
		// By its file name: put back by hand, SCP may name it from another
		// datastore or with its own path.
		if strings.Contains(cd.Location, scp.ToolsISO.Path) || strings.Contains(strings.ToLower(cd.Location), strings.ToLower(path.Base(scp.ToolsISO.Path))) {
			return nil
		}
	}
	return errors.New("HCI's tools ISO is not in the VM's CD drives (it is put there when the VM is made through SCP, and an update of the boot image takes it out)")
}

// ToolsRunning reports SCP's vtool_installed for the VM (dest.ToolsReporter).
func (d *Driver) ToolsRunning(vm *dest.VM) (bool, error) {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	s, err := d.server(ctx, vm)
	if scp.IsNotFound(err) {
		// SCP 6.12 says so of a VM that was deleted and of one in its recycle bin (the
		// lab, 2026-12-26: "The virtual machine does not exist.").
		return false, fmt.Errorf("%w (%v; it was deleted there or is in SCP's recycle bin)", dest.ErrVMGone, err)
	}
	if err != nil {
		return false, err
	}
	if !s.ToolsKnown {
		return false, errors.New("SCP's answer has no vtool_installed field")
	}
	return s.ToolsInstalled, nil
}

// BootDisk powers the VM off, switches it to its own disk and gives it its
// real guest type and the source's MAC addresses; starts it if asked.
func (d *Driver) BootDisk(vm *dest.VM, o dest.BootOptions) error {
	o.CPUs = dest.EvenCores(o.CPUs)
	ctx, cancel := d.stepCtx(3 * stepTimeout)
	defer cancel()
	if err := d.stopIt(ctx, vm, o.Runs); err != nil {
		return err
	}
	sp := d.tl.Step("boot.switch-to-disk", trace.F{"server": vm.ID, "virtio": o.Virtio, "os": o.OS})
	text, now, err := d.switched(ctx, vm, scp.SwitchOptions{KeepIDE: !o.Virtio, Display: o.Display, DisplaySet: o.DisplaySet, NICModel: o.NICModel, MACs: o.MACs, GroupID: d.group, Nets: d.nets})
	if err != nil {
		err = fmt.Errorf("switching to disk boot: %w", err)
		if errors.As(err, new(*scp.NotBegunError)) {
			return sp.End(&dest.NotBegunError{Err: err})
		}
		return sp.End(outcome(err))
	}
	rec := &lastRecord{d: d, vm: vm, s: now}
	// The boot image carries a credential (the new VMs' key): the migrated
	// system must never see it. Looked at once more before the start. Here it says that the
	// record is from after the switch: the cards of an older one, sent back below, would take
	// the addresses, the model and the networks away again that the switch brought.
	if err := d.imageOut(ctx, vm, !o.Virtio, rec); err != nil {
		return sp.End(err)
	}
	// The system starts without what follows.
	opt := scp.Optional(ctx, optionalWait)
	cores := 0 // that go with the guest type
	if o.OS != "" && vm.GuestOS != scp.GuestOSFor(o.OS).String() {
		if s, err := rec.get(ctx); err == nil && s.Cores == dest.MinCopyCoresUEFI && s.Cores != o.CPUs {
			cores = o.CPUs
		}
		err := d.setOS(opt, vm, scp.GuestOSFor(o.OS), cores, rec.known()...)
		rec.changed()
		if unsure(err) {
			d.tl.Infof("the guest type %s of the new VM is not confirmed: %v. The system starts with any; SCP shows the type when you edit the VM", o.OS, err)
		} else if err != nil {
			// Never a reason to stop the cutover: the system starts whatever
			// the guest type says, and the disk keeps the bus the adaptation
			// chose (VirtIO unless the driver was not found).
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("SCP did not accept the guest type %q (%v): the VM keeps the guest type that it copied with; the disk is unchanged. After the tools are installed in the system, set the guest type to %s in SCP (edit the VM).", o.OS, err, o.OS),
				trace.F{"server": vm.ID, "os": o.OS, "error": err.Error()})
		}
	}
	d.sourceCores(opt, vm, o.CPUs, cores > 0, rec)
	vm.NICModel, vm.NICNote = "", ""
	d.nicModels(opt, vm, o.NICModel, rec) // these two find what the switch brought, or order it
	d.sourceMACs(opt, vm, o.MACs, rec)
	if err := d.imageOut(ctx, vm, !o.Virtio, rec); err != nil {
		return sp.End(err)
	}
	d.uuidStays(opt, vm, rec)
	disk := "emulated IDE: the migrated system was not found to carry the VirtIO disk driver"
	if o.Virtio {
		disk = "VirtIO"
	}
	sp.EndMsg(nil, fmt.Sprintf("VM switched to its own disk through SCP (disk %s). %s", disk, text))
	if !o.Start {
		return nil
	}
	return d.Start(vm)
}

// ProveOrders gives SCP the VM's own description once more (dest.OrderProver).
func (d *Driver) ProveOrders(vm *dest.VM) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	s, err := d.server(ctx, vm)
	if err == nil {
		err = d.c.Begins(ctx, s)
	}
	if lost := (*scp.TaskLostError)(nil); errors.As(err, &lost) && lost.NotBegun {
		return &dest.NotBegunError{Err: err}
	}
	return outcome(err)
}

// lastRecord is what SCP last showed of a VM, which is off, to the one that works on it.
// SCP takes up to 13 s to show it (6.12, the lab, 2026-12-26).
type lastRecord struct {
	d  *Driver
	vm *dest.VM
	s  *scp.Server
}

// get returns it, from SCP when it is not known (any more).
func (r *lastRecord) get(ctx context.Context) (scp.Server, error) {
	if r.s != nil {
		return *r.s, nil
	}
	s, known := r.d.c.Known(r.vm.ID, time.Minute) // SetCores has read it back
	if !known {
		return r.again(ctx)
	}
	r.s = &s
	return s, nil
}

// again asks SCP for it, whatever is known.
func (r *lastRecord) again(ctx context.Context) (scp.Server, error) {
	s, err := r.d.server(ctx, r.vm)
	if err == nil {
		r.s = &s
	}
	return s, err
}

// shows returns it once it shows what an order has just changed (done): SCP's record can be a
// moment behind (shownWait). As it is, when it does not.
func (r *lastRecord) shows(ctx context.Context, done func(scp.Server) bool) (scp.Server, error) {
	s, err := r.get(ctx)
	for end := time.Now().Add(shownWait); err == nil && !done(s) && time.Now().Before(end) && ctx.Err() == nil; s, err = r.again(ctx) {
		time.Sleep(pollEvery)
	}
	return s, err
}

func (r *lastRecord) known() []scp.Server {
	if r.s == nil {
		return nil
	}
	return []scp.Server{*r.s}
}

// changed: an order may have changed the VM.
func (r *lastRecord) changed() { r.s = nil }

// setOS gives the VM a guest type and notes it.
func (d *Driver) setOS(ctx context.Context, vm *dest.VM, g scp.GuestOS, cores int, was ...scp.Server) error {
	vm.GuestOS = ""
	_, err := d.c.SetOS(ctx, vm.ID, g, cores, was...)
	if err == nil {
		vm.GuestOS = g.String()
	}
	return err
}

// nodeCPU: the processors of the smallest node of the pool that runs. An
// account that may not see the nodes learns nothing.
func (d *Driver) nodeCPU(ctx context.Context) (n dest.NodeCPU) {
	hosts, err := d.c.Hosts(scp.Sharing(ctx, askonce.Lists))
	if err != nil {
		return n
	}
	for _, h := range hosts {
		if h.PoolID != d.pool() || h.Status != "running" {
			continue
		}
		if h.CPUSockets < 1 || h.CoresPerCPU < 1 {
			return dest.NodeCPU{}
		}
		n = n.Least(dest.NodeCPU{Sockets: h.CPUSockets, Cores: h.CoresPerCPU})
	}
	return n
}

// sourceCores gives the stopped VM the source's number of cores when it
// copied with the number hcimig gave it for the boot image
// (dest.CopyCores). want 0: nothing to do; ordered: it went with the guest
// type, and is ordered here when it did not get there. A refusal is recorded with what
// to set by hand and never stops the cutover: the system starts with one
// core more than its source had.
func (d *Driver) sourceCores(ctx context.Context, vm *dest.VM, want int, ordered bool, rec *lastRecord) {
	if want <= 0 {
		return
	}
	s, err := rec.get(ctx)
	if err == nil {
		if s.Cores == want {
			if ordered {
				d.tl.Infof("VM %s set to %d core(s), the source's number (it had %d while the boot image copied)", vm.ID, want, dest.MinCopyCoresUEFI)
			}
			return
		}
		if s.Cores != dest.MinCopyCoresUEFI {
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s has %d cores, which is neither the source's %d nor the %d hcimig gave it for the copy: somebody set it on SCP, so it is left as it is", vm.ID, s.Cores, want, dest.MinCopyCoresUEFI),
				trace.F{"server": vm.ID, "cores": s.Cores, "source_cores": want})
			return
		}
		err = d.c.SetCores(ctx, vm.ID, want, 1)
		rec.changed()
	}
	if err != nil {
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("SCP did not set the new VM to the source's %d core(s) (%v): the VM keeps the %d it copied with (a UEFI VM with one core does not start the boot image). The system works with them; to match the source, shut the VM down and set its cores to %d on SCP",
			want, err, dest.MinCopyCoresUEFI, want), trace.F{"server": vm.ID, "source_cores": want, "error": err.Error()})
		return
	}
	d.tl.Infof("VM %s set to %d core(s), the source's number (it had %d while the boot image copied)", vm.ID, want, dest.MinCopyCoresUEFI)
}

// place sends the cards back as given. Where SCP does not say what became
// of the edit, the VM's own record does.
func (d *Driver) place(ctx context.Context, vm *dest.VM, cards []scp.Card) error {
	_, err := d.c.Place(ctx, vm.ID, "", cards)
	if !unsure(err) {
		return err
	}
	if s, rerr := d.server(ctx, vm); rerr != nil || !sameCards(s, cards) {
		return err
	}
	return nil
}

// sameCards: the VM's cards have these addresses and models.
func sameCards(s scp.Server, cards []scp.Card) bool {
	if len(s.Cards) != len(cards) {
		return false
	}
	for i, c := range s.Cards {
		if !strings.EqualFold(c.MAC, cards[i].MAC) || !strings.EqualFold(c.Model, cards[i].Model) {
			return false
		}
	}
	return true
}

// placed is place for the VM that rec is about: what follows goes by a record that shows it.
func (d *Driver) placed(ctx context.Context, rec *lastRecord, cards []scp.Card) error {
	err := d.place(ctx, rec.vm, cards)
	rec.changed()
	if err == nil {
		rec.shows(ctx, func(s scp.Server) bool { return sameCards(s, cards) })
	}
	return err
}

// nicModels gives the stopped VM's network cards the model the migrated
// system gets (BootOptions.NICModel), each card otherwise as SCP has it
// (address, network, connect state: Place sends back what SCP returned).
// Read back. A refusal never stops the cutover; the record says what to set
// by hand, as for the MAC addresses.
func (d *Driver) nicModels(ctx context.Context, vm *dest.VM, model string, rec *lastRecord) {
	if model == "" {
		return
	}
	s, err := rec.get(ctx)
	was := ""
	if err == nil {
		cards := append([]scp.Card(nil), s.Cards...)
		change := false
		for i := range cards {
			if m := strings.ToLower(cards[i].Model); m != "" && m != model {
				cards[i].Model, was, change = model, m, true
			}
		}
		vm.NICModel = model
		if !change {
			return
		}
		err = d.placed(ctx, rec, cards)
	}
	if err != nil {
		vm.NICModel = was
		vm.NICNote = fmt.Sprintf("SCP did not change the network cards to %s (%v): they stay %s. Set the model of each card to %s in SCP (edit the VM, network card; keep its MAC address) before the system is used", model, err, orText(was, "as they are"), model)
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.NICNote), trace.F{"server": vm.ID, "nic_model": model, "error": err.Error()})
		return
	}
	if s2, rerr := rec.get(ctx); rerr == nil {
		var off []string
		for _, c := range s2.Cards {
			if m := strings.ToLower(c.Model); m != "" && m != model {
				off = append(off, c.VIFID+" "+m)
				vm.NICModel = m
			}
		}
		if len(off) > 0 {
			vm.NICNote = fmt.Sprintf("SCP kept network cards on another model than %s although it took the change (%s). Set the model of each card to %s in SCP (edit the VM, network card; keep its MAC address) before the system is used", model, strings.Join(off, ", "), model)
			d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("VM %s: %s", vm.ID, vm.NICNote), trace.F{"server": vm.ID, "nic_model": model, "cards": off})
			return
		}
	}
	d.tl.Event(trace.Info, "boot.switch-to-disk", fmt.Sprintf("network cards of VM %s set to %s (they were %s while the boot image copied)", vm.ID, model, was),
		trace.F{"server": vm.ID, "nic_model": model, "nic_model_was": was})
}

// sourceMACs gives the stopped VM's cards the source's addresses. A
// refusal is recorded with what to set by hand, as on the HCI route.
func (d *Driver) sourceMACs(ctx context.Context, vm *dest.VM, want []string, rec *lastRecord) {
	if len(want) == 0 {
		return
	}
	s, err := rec.get(ctx)
	var said []string
	if err == nil {
		var cards []scp.Card
		if cards, said = withMACs(s.Cards, want); len(said) == 0 {
			return
		}
		err = d.placed(ctx, rec, cards)
	}
	if err != nil {
		d.tl.Event(trace.Warn, "boot.switch-to-disk", fmt.Sprintf("SCP did not accept the source's MAC addresses for the new VM (%v): the VM keeps the addresses SCP gave it. The copied system was adapted for the source's addresses: set them in SCP before you use the VM (edit the VM, network card, MAC address): %s",
			err, strings.Join(want, ", ")), trace.F{"server": vm.ID, "macs": want, "error": err.Error()})
		return
	}
	d.tl.Infof("network cards of VM %s given the source's MAC addresses (%s)", vm.ID, strings.Join(said, "; "))
}

// withMACs is a VM's cards with the addresses in want (by card; "" = as it is),
// and what that changes in words; nothing: they have them. In small letters: SCP takes no
// others (SCP 6.12, the lab, 2026-12-26: "Value must be MAC address (lower-case letters ...").
func withMACs(have []scp.Card, want []string) (cards []scp.Card, said []string) {
	cards = append(cards, have...)
	for i := range cards {
		if i < len(want) && want[i] != "" && !strings.EqualFold(cards[i].MAC, want[i]) {
			said = append(said, fmt.Sprintf("card %d: %s instead of %s", i+1, strings.ToLower(want[i]), cards[i].MAC))
			cards[i].MAC = strings.ToLower(want[i])
		}
	}
	return cards, said
}

// imageOut fails when a CD drive of the VM still holds one of hcimig's images after the
// switch, which empties them all.
func (d *Driver) imageOut(ctx context.Context, vm *dest.VM, keepIDE bool, rec *lastRecord) error {
	for try := 0; try < 2; try++ {
		s, err := rec.shows(ctx, func(s scp.Server) bool { return len(imageIn(s)) == 0 })
		if err != nil {
			return fmt.Errorf("could not confirm that the hcimig boot image is out of the VM's CD drive (%v): the VM was not started; try the cutover again", err)
		}
		left := imageIn(s)
		if len(left) == 0 {
			return nil
		}
		if try == 0 {
			d.tl.Event(trace.Warn, "boot.switch-to-disk", "the hcimig boot image was still in the VM's CD drive ("+strings.Join(left, ", ")+"): switching again", trace.F{"server": vm.ID})
			if _, err := d.c.SwitchToDisk(ctx, vm.ID, scp.SwitchOptions{KeepIDE: keepIDE}); err != nil {
				return fmt.Errorf("emptying the VM's CD drive: %w (the VM was not started)", err)
			}
			rec.changed()
			continue
		}
		return fmt.Errorf("the hcimig boot image stays in the VM's CD drive (%s): the VM was not started. Remove the image from the VM's CD drive in SCP, then start the cutover again", strings.Join(left, ", "))
	}
	return nil
}

// ReimageDropsTools: Reimage leaves the VM without HCI's tools ISO
// (dest.ToolsDropper).
func (d *Driver) ReimageDropsTools() bool { return true }

// SetCards connects or disconnects network cards of the VM (only nil: all
// of them), off or running (dest.CardSwitcher; scp.Client.SetCardsConnected,
// seen on SCP 6.12 with a VM that ran).
func (d *Driver) SetCards(vm *dest.VM, on bool, only []string) ([]string, error) {
	ctx, cancel := d.stepCtx(stepTimeout)
	defer cancel()
	word := "connected"
	if !on {
		word = "disconnected"
	}
	sp := d.tl.Step("power.dest-net", trace.F{"server": vm.ID, "connected": on})
	changed, said, err := d.c.SetCardsConnected(ctx, vm.ID, on, only)
	var ids []string
	for _, c := range changed {
		ids = append(ids, c.VIFID)
	}
	if err != nil {
		return ids, sp.End(err)
	}
	if len(ids) == 0 {
		return nil, sp.EndMsg(nil, fmt.Sprintf("the network cards of VM %s are %s already", vm.ID, word))
	}
	return ids, sp.EndMsg(nil, fmt.Sprintf("network card(s) %s of VM %s %s. %s", strings.Join(ids, ", "), vm.ID, word, said))
}

// Stop powers the VM off (dest.Stopper): a person went back after a
// cutover. SCP's own power-off, as before a restart from the boot image;
// the VM and its disks stay as they are.
func (d *Driver) Stop(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(createTimeout)
	defer cancel()
	sp := d.tl.Step("power.dest-off", trace.F{"server": vm.ID})
	return sp.End(d.stop(ctx, vm))
}

// TakeStartBack powers the VM off also when SCP shows it as off
// (dest.StartTaker): SCP 6.12 began starts that it had answered with HTTP 500, some
// of them minutes later (2026-12-25). Given twice, the order does no harm. What
// counts is that SCP has it: the record cannot prove it for a VM that was off, so
// its task is waited for only while it moves. A person may be waiting for this,
// with the source off.
func (d *Driver) TakeStartBack(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(powerWait)
	defer cancel()
	sp := d.tl.Step("power.dest-off", trace.F{"server": vm.ID, "why": "a start may still be under way"})
	for try := 1; ; try++ {
		err := d.c.Stop(scp.Optional(ctx, optionalWait/4), vm.ID, true)
		has := err == nil || !scp.Unanswered(err) || errors.As(err, new(*scp.TaskLostError))
		if err != nil {
			if s, serr := d.server(ctx, vm); serr != nil {
				err, has = fmt.Errorf("%w (and SCP did not say whether the VM is off: %v)", err, serr), false
			} else if st := stateOf(s); st != "stopped" {
				err, has = fmt.Errorf("SCP shows it as %s after the order: %w", st, err), false
			}
		}
		if has {
			return sp.EndMsg(nil, "the new VM was ordered off before its source is started, although SCP showed it as off: a start that SCP did not answer for may still have been under way")
		}
		if try < stopTries {
			select {
			case <-ctx.Done():
			case <-time.After(stopAgainWait):
				continue
			}
		}
		return sp.End(outcome(err))
	}
}

// Reimage restarts the VM from the manager's current boot image
// (dest.Reimager). SCP replaces the VM's CD drives with the one given, so
// HCI's tools ISO goes out with the old image.
func (d *Driver) Reimage(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(createTimeout)
	defer cancel()
	im, err := d.bootImage(ctx, nil)
	if err != nil {
		return err
	}
	sp := d.tl.Step("provision.reimage", trace.F{"server": vm.ID, "image": im.Name})
	if err := d.stop(ctx, vm); err != nil {
		return sp.End(err)
	}
	// A VM that was switched to its own disk starts from that first, and would
	// come up as the migrated system beside its source.
	// Until the image is in, a start that SCP did not answer for earlier may still
	// come through and do just that: whatever ends this leaves the VM off.
	fails := func(what string, err error) error {
		octx, done := d.stepCtx(powerWait)
		defer done()
		if e := d.stop(octx, vm); e != nil {
			return sp.End(outcome(fmt.Errorf("%s: %w. SCP does not say that the VM is off (%v): look there", what, err, e)))
		}
		return sp.End(outcome(fmt.Errorf("%s: %w (the VM is powered off and was not started: try again)", what, err)))
	}
	s, err := d.server(ctx, vm)
	if err != nil {
		return fails("reading what the VM starts from", err)
	}
	if !s.CDFirst && s.OSType != "" && !linuxType(s.OSType) && (manyDrives(s) || !s.VirtIO) {
		// As it was made: SCP may refuse the change of a Windows with many drives, and whether
		// it brings the disks of one from IDE back to VirtIO is not known. HCI does not.
		if err := d.setOS(scp.Optional(ctx, optionalWait), vm, scp.LinuxOS, 0); err != nil {
			d.tl.Infof("the guest type of VM %s could not be set back to Linux for the boot image (%v): carried on", vm.ID, err)
		}
	}
	// The source's MAC addresses, which a cutover gave it (sourceMACs), go with that
	// cutover: the source is on the network with them, and the manager knows the new
	// VM by its own. So does the network of the migrated system (ForCopies).
	cards, said := withMACs(s.Cards, vm.MACs)
	cards, moved, err := d.onCopyNets(ctx, s, cards)
	if err != nil {
		d.tl.Event(trace.Warn, "provision.reimage", fmt.Sprintf("VM %s stays on the network it has: that for the copies was not found (%v). If the VM does not report in, choose another one in the settings of the destination and start it from the boot image again", vm.ID, err),
			trace.F{"server": vm.ID, "error": err.Error()})
	}
	if said = append(said, moved...); len(said) > 0 {
		if err := d.place(ctx, vm, cards); err != nil {
			return fails("giving the VM its own MAC addresses and the network for the copies again", err)
		}
		d.tl.Infof("while VM %s runs the boot image it has again what it was made with (%s)", vm.ID, strings.Join(said, "; "))
	}
	if !s.CDFirst {
		if _, _, err := d.switched(ctx, vm, scp.SwitchOptions{CDFirst: true}); err != nil {
			return fails("setting the VM to start from its CD drive again", err)
		}
	}
	if _, err := d.c.SetCDImage(ctx, vm.ID, "ide2", im.ID); err != nil {
		return fails("putting the current boot image into the CD drive", err)
	}
	if s, err = d.server(ctx, vm); err != nil {
		return fails("confirming that the VM starts from the boot image", err)
	}
	in := false
	for _, cd := range s.CDs {
		in = in || cd.ID == "ide2" && (cd.ImageID != "" || cd.Location != "")
	}
	if !in || s.BootKnown && !s.CDFirst {
		return fails("confirming that the VM starts from the boot image", errors.New("SCP does not show it"))
	}
	sctx, done := d.stepCtx(stepTimeout)
	defer done()
	was := []scp.Server{s}
	if stateOf(s) != "stopped" {
		// Started meanwhile, and not from the image.
		if err := d.stop(sctx, vm); err != nil {
			return sp.End(err)
		}
		was = nil
	}
	if err := d.start(sctx, vm, was...); err != nil {
		return sp.End(fmt.Errorf("starting: %w (the VM has the current boot image in its CD drive: start it in SCP, or try again)", err))
	}
	return sp.EndMsg(nil, "restarted from the current boot image; HCI's tools ISO is no longer in the VM (SCP keeps only the drive it is given)")
}

// onCopyNets is have, the cards of s, with those of ForCopies on the networks that the VM was
// made on, and what that changes in words. A VM that was handed to a tenant stays as it is: the
// networks for the copies belong to SCP's own project.
func (d *Driver) onCopyNets(ctx context.Context, s scp.Server, have []scp.Card) (cards []scp.Card, said []string, err error) {
	if len(d.back) == 0 {
		return have, nil, nil
	}
	err = d.planned(ctx, func(ctx context.Context) error {
		cards, said = append([]scp.Card(nil), have...), nil
		adm, err := d.c.AdminTenant(ctx)
		if err != nil || s.TenantID != adm.ID {
			return err
		}
		nets, err := d.switches(ctx)
		if err != nil {
			return err
		}
		for i, cd := range cards {
			if i >= len(d.back) || !d.back[i] {
				continue
			}
			to, err := d.netFor(nets, i)
			if err != nil {
				return err
			}
			if cd.SwitchID == to.ID && (to.PortID == "" || cd.PortID == to.PortID) {
				continue
			}
			n := scp.Network{Kind: "classic", SwitchID: to.ID, SwitchName: to.Name, PortID: to.PortID}
			if to.PortID != "" {
				n.Kind = "edge"
			}
			cards[i] = n.Apply(cd)
			cards[i].IP = ""
			said = append(said, fmt.Sprintf("card %d: on %s", i+1, to.label()))
		}
		return nil
	})
	if err != nil {
		return have, nil, err
	}
	return cards, said, nil
}

// noSuchImage: SCP refused a VM because a file named for its CD drive
// is not there. Each release says it its own way: 6.11.3 "The image file
// (data2/iso/..._acmp_0fdf.iso) does not exist" (a site, 2026-12-04);
// 6.12.0 "The ISO file does not exist. Please check the CD/DVD
// configuration of the VM and try again." (the lab SCP, 2026-12-05, for
// an image named by hand: its file is not at the path of an image
// uploaded through SCP's API). The second has no "image" in it, so the
// VM was not made with the image by id.
func noSuchImage(err error) bool {
	if err == nil {
		return false
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "image") || strings.Contains(s, "iso file") || strings.Contains(s, "cd/dvd configuration")
}

// Remove powers off and deletes the new VM; SCP keeps it in its recycle
// bin for its retention time (dest.Remover). Only the job's own VM: SCP
// is asked to delete it by id and name.
func (d *Driver) Remove(vm *dest.VM) error {
	ctx, cancel := d.stepCtx(stepTimeout)
	defer cancel()
	sp := d.tl.Step("provision.remove", trace.F{"server": vm.ID})
	s, err := d.server(ctx, vm)
	if scp.IsNotFound(err) {
		return sp.End(notHere(err)) // somebody deleted it in SCP
	}
	if err != nil || stateOf(s) != "stopped" {
		if err := d.stop(ctx, vm); err != nil {
			return sp.End(err)
		}
	}
	return sp.End(d.c.DeleteServer(ctx, vm.ID, vm.Name, false))
}

// RemovedNote: where SCP keeps what Remove took away (dest.RemovalNoter).
func (d *Driver) RemovedNote() string {
	return "SCP keeps it in its recycle bin, where it can be restored until SCP empties the bin; its disks take their space on the datastore until then"
}

// RemoveHalfMade deletes a VM whose creation failed half way
// (dest.HalfMadeRemover): one SCP no longer has is left alone, one with
// another name is refused. It goes to SCP's recycle bin, as Remove does.
func (d *Driver) RemoveHalfMade(id, name string) (bool, error) {
	ctx, cancel := d.stepCtx(stepTimeout)
	defer cancel()
	srv, err := d.c.Server(ctx, id)
	if scp.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("cannot tell whether VM %s is still in SCP: %v", id, err)
	}
	if srv.Name != name {
		return false, fmt.Errorf("the VM with id %s in SCP is called %q, not %q: hcimig does not delete it. Look at it in SCP", id, srv.Name, name)
	}
	return false, d.Remove(&dest.VM{ID: id, Name: name})
}

// FreeSpace: the datastore's room (dest.SpaceReporter).
func (d *Driver) FreeSpace() (string, int64, error) {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	ds, _, err := d.datastore(scp.Sharing(ctx, askonce.Room))
	if err != nil {
		return "", 0, err
	}
	return ds.Name, ds.FreeMB() << 20, nil
}

// RunningNode: the node HCI runs the VM on (dest.PlacementReporter).
func (d *Driver) RunningNode(vm *dest.VM) (string, error) {
	ctx, cancel := ctxFor(stepTimeout)
	defer cancel()
	if s, ok := d.c.Known(vm.ID, time.Minute); ok && s.Node() != "" {
		return s.Node(), nil // SCP has shown it with the start
	}
	s, err := d.server(ctx, vm)
	return s.Node(), err
}

// DeepCheck makes a small VM through SCP exactly as Create does (this
// destination's datastore, storage policy, network and boot image), reads
// it back and deletes it again. It shows what only making a VM shows (the
// field failures of 2026-12-04: the host name, the boot image's path).
// The VM is never started. The delete is always attempted, also after a
// failure; a VM that could not be removed is named in leftover.
func (d *Driver) DeepCheck() (detail, leftover string, err error) {
	b := make([]byte, 4)
	rand.Read(b)
	name := "hcimig-check-" + hex.EncodeToString(b)
	spec := &dest.VMSpec{Name: name, OS: "linux", CPUs: 1, MemoryMB: 512, DiskMB: []int64{1024}, Firmware: "bios", DiskBus: "virtio",
		NICs: []dest.NICSpec{{Model: "virtio", Connect: false}}}
	var steps []string
	vm, cerr := d.Create(spec)
	if cerr != nil {
		err = fmt.Errorf("making the test VM %s: %v", name, cerr)
	} else {
		steps = append(steps, fmt.Sprintf("made (id %s, 1 CPU, 512 MB, 1 GiB disk, its card not connected, never started)", vm.ID))
		if vm.NoTools {
			steps = append(steps, "the boot image went into its CD drive by id, so HCI's tools ISO is not in the VMs made here")
		} else {
			steps = append(steps, "the boot image and HCI's tools ISO are in its CD drives")
		}
		ctx, cancel := ctxFor(stepTimeout)
		srv, rerr := d.server(ctx, vm)
		cancel()
		switch {
		case rerr != nil:
			err = fmt.Errorf("reading the test VM %s back: %v", name, rerr)
		case srv.Name != name:
			err = fmt.Errorf("reading the test VM back: SCP calls it %q, not %s", srv.Name, name)
		default:
			steps = append(steps, "read back")
		}
	}
	if vm != nil && vm.ID != "" {
		if vm.Name == "" {
			vm.Name = name
		}
		if derr := d.Remove(vm); derr != nil {
			leftover = fmt.Sprintf("%s (id %s)", name, vm.ID)
			if err == nil {
				err = fmt.Errorf("%s; the test VM %s (id %s) could not be removed: %v", strings.Join(steps, ", "), name, vm.ID, derr)
			} else {
				err = fmt.Errorf("%v; and the test VM (id %s) could not be removed: %v", err, vm.ID, derr)
			}
			return "", leftover, err
		}
		steps = append(steps, "deleted (it is in SCP's recycle bin until SCP empties it)")
	}
	if err != nil {
		if len(steps) > 0 {
			err = fmt.Errorf("%v (the test VM was removed again)", err)
		}
		return "", "", err
	}
	return fmt.Sprintf("test VM %s: %s", name, strings.Join(steps, ", ")), "", nil
}
