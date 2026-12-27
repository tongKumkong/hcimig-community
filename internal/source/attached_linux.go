package source

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"hcimig/internal/inventory"
)

// What hangs on this machine and does not come along (inventory/attached.go),
// read from /sys and /proc. No device is opened: which program has one open
// shows in the list of its open files.

// localDesktop is a question of Windows (Machine.Desktop).
func localDesktop() string { return "" }

// hangs reads them below root ("/", or a test's folder).
type hangs struct {
	root string
	// open: the device files that programs have open, without "/dev/", and by
	// which program. nil: nobody knows (the boot image, where the machine's own
	// programs do not run). Then a port on an adapter or a card counts as it is:
	// somebody plugged it in.
	open map[string]string
	// physical: no virtual machine. There the ports of the main board lead to the
	// platform at most, and its tools may talk to it over one.
	physical bool
}

// localAttached: what hangs on this machine.
func localAttached(m *inventory.Machine) []inventory.Attached {
	h := hangs{root: "/", physical: localPhysical(m)}
	if !m.BootImage {
		h.open = devicesOpen.at("/proc", time.Now())
	}
	return h.all()
}

func (h hangs) all() []inventory.Attached {
	devs := append(h.usb(), h.pci()...)
	if h.physical {
		devs = append(devs, h.board(devs)...)
	}
	out := append(inventory.Attach(devs), h.tapes()...)
	if h.open != nil {
		out = append(out, inventory.CupsPrinters(readSmall(h.at("etc/cups/printers.conf")))...)
	}
	return inventory.CleanAttached(out)
}

func (h hangs) at(path string) string { return filepath.Join(h.root, path) }

// openFor: how long a look through the open files of all programs counts. On a
// busy server they are many, and a program that works with a device keeps it
// open for days.
const openFor = 30 * time.Minute

// devicesOpen remembers what was seen open since the agent started: a program
// that is stopped for an hour still needs its line on the new VM.
var devicesOpen = &openDevices{seen: map[string]string{}}

type openDevices struct {
	sync.Mutex
	last time.Time
	seen map[string]string
}

func (o *openDevices) at(proc string, now time.Time) map[string]string {
	o.Lock()
	defer o.Unlock()
	if o.last.IsZero() || now.Sub(o.last) >= openFor {
		o.last = now
		for dev, by := range openedDevices(proc) {
			if o.seen[dev] == "" { // of two that take turns, always the same one
				o.seen[dev] = by
			}
		}
	}
	out := map[string]string{}
	for d, by := range o.seen {
		out[d] = by
	}
	return out
}

// computes: the device file that a program opens when it computes on a graphics
// card, by the card's driver. (A picture on a screen needs none of them.)
var computes = map[string]string{"nvidia": "nvidia-uvm", "amdgpu": "kfd"}

// deviceFile: is it the file of a device that may hang on the machine? A
// terminal of a person (tty1, pts/0) is none.
func deviceFile(dev string) bool {
	if n := strings.TrimPrefix(dev, "tty"); n != dev {
		return strings.Trim(n, "0123456789") != ""
	}
	for _, f := range computes {
		if dev == f {
			return true
		}
	}
	for _, p := range []string{"bus/usb/", "hidraw", "usb/", "parport", "lp"} {
		if strings.HasPrefix(dev, p) {
			return true
		}
	}
	return false
}

// notUsers: programs that open a device for the system or for a person at a
// keyboard, whatever it is. consoles: a serial port that one of them holds is a
// place to sign in, and no line to a device.
var notUsers = map[string]bool{
	"fwupd": true, "pcscd": true, "usbmuxd": true, "upowerd": true, "colord": true, "ModemManager": true, "brltty": true, "udevd": true, "systemd-udevd": true, "systemd-logind": true, "nvidia-persiste": true,
	"minicom": true, "screen": true, "cu": true, "picocom": true, "tio": true, "putty": true, "hcimig": true,
}
var consoles = map[string]bool{"agetty": true, "getty": true, "mingetty": true, "mgetty": true, "login": true, "sulogin": true, "init": true, "systemd": true, "plymouthd": true}

// openedDevices reads which device files the running programs have open.
func openedDevices(proc string) map[string]string {
	out, console := map[string]string{}, map[string]bool{}
	pids, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, p := range pids {
		d, err := os.Open(filepath.Join(p, "fd"))
		if err != nil {
			continue
		}
		fds, _ := d.Readdirnames(-1)
		d.Close()
		by := ""
		for _, fd := range fds {
			l, err := os.Readlink(filepath.Join(p, "fd", fd))
			dev := strings.TrimPrefix(l, "/dev/")
			if err != nil || dev == l || !deviceFile(dev) {
				continue
			}
			if by == "" {
				by = strings.TrimSpace(readSmall(filepath.Join(p, "comm")))
			}
			switch was := out[dev]; {
			case consoles[by]:
				console[dev] = true
			case !notUsers[by] && (was == "" || by < was): // the same one each time
				out[dev] = by
			}
		}
	}
	for dev := range console {
		delete(out, dev)
	}
	return out
}

// read: one line of a file of /sys.
func (h hangs) read(dir, file string) string {
	return strings.TrimSpace(readSmall(filepath.Join(dir, file)))
}

// laptop: what kind of case the machine says it has (SMBIOS).
func (h hangs) laptop() bool {
	switch h.read(h.at("sys/class/dmi/id"), "chassis_type") {
	case "8", "9", "10", "11", "14", "30", "31", "32":
		return true
	}
	return false
}

// below walks what the kernel has made of a device: the kinds ("net", "tty")
// and the names in them. It stays off other devices of the same bus.
func below(dir string, deep int, f func(kind, name, path string)) {
	l, err := os.ReadDir(dir)
	if err != nil || deep > 7 {
		return
	}
	for _, e := range l {
		n := e.Name()
		if !e.IsDir() || n == "power" || strings.Count(n, ":") == 2 && strings.Contains(n, ".") && len(n) == 12 {
			continue // another function on PCI ("0000:03:00.0")
		}
		if b, _, ok := strings.Cut(n, "-"); ok && deep == 0 && !strings.Contains(n, ":") && strings.Trim(b, "0123456789") == "" {
			continue // a device in a socket of this one ("1-4.2")
		}
		f(filepath.Base(dir), n, filepath.Join(dir, n))
		below(filepath.Join(dir, n), deep+1, f)
	}
}

// usb lists the devices on the machine's own USB controllers. One that comes
// over the network (usbip) hangs on another machine and comes along.
func (h hangs) usb() []inventory.Device {
	var out []inventory.Device
	laptop := h.laptop()
	l, _ := filepath.Glob(h.at("sys/bus/usb/devices/*"))
	for _, link := range l {
		base := filepath.Base(link)
		dir, err := filepath.EvalSymlinks(link)
		if err != nil || strings.Contains(base, ":") || strings.HasPrefix(base, "usb") || !strings.Contains(dir, "/pci") {
			continue
		}
		vendor, product := h.read(dir, "idVendor"), h.read(dir, "idProduct")
		if len(vendor) != 4 || len(product) != 4 {
			continue
		}
		d := inventory.Device{Bus: "usb", ID: strings.ToLower(vendor + ":" + product), Name: h.read(dir, "product"), Maker: h.read(dir, "manufacturer")}
		// "fixed", "removable", "unknown", or nothing before kernel 3.4.
		r := h.read(dir, "removable")
		d.Fixed = r == "fixed" || laptop && r != "removable"
		nodes := []string{"bus/usb/" + zeros(h.read(dir, "busnum")) + "/" + zeros(h.read(dir, "devnum"))}
		below(dir, 0, func(kind, name, path string) {
			if strings.HasPrefix(name, base+":") {
				d.Class = append(d.Class, strings.ToLower(h.read(path, "bInterfaceClass")+h.read(path, "bInterfaceSubClass")+h.read(path, "bInterfaceProtocol")))
			}
			switch kind {
			case "tty":
				if by := h.open[name]; by != "" || h.open == nil {
					d.Ports = append(d.Ports, inventory.Attached{Kind: inventory.AttachedPort, Name: name, On: d.Name, By: by})
				}
			case "hidraw":
				nodes = append(nodes, name)
			case "usbmisc":
				nodes = append(nodes, "usb/"+name, name)
			default:
				d.Made = append(d.Made, kind)
			}
			if b, err := os.ReadFile(filepath.Join(path, "report_descriptor")); err == nil {
				d.Uses = append(d.Uses, hidUses(b)...)
			}
		})
		for _, n := range nodes {
			if d.By == "" {
				d.By = h.open[n]
			}
		}
		out = append(out, d)
	}
	return out
}

// zeros: "3" as udev writes it into the name of a device file, "003".
func zeros(n string) string {
	for len(n) < 3 {
		n = "0" + n
	}
	return n
}

// hidUses: what the functions of a HID device are for, by its own description:
// the usage of each application ("0084:0004", a UPS).
func hidUses(b []byte) []string {
	var out []string
	page, use := uint32(0), uint32(0)
	for i := 0; i < len(b); {
		size, tag := int(b[i]&3), b[i]&0xfc
		if size == 3 {
			size = 4
		}
		if b[i] == 0xfe || i+1+size > len(b) { // a long item: none is in use
			break
		}
		v := uint32(0)
		for k := size; k > 0; k-- {
			v = v<<8 | uint32(b[i+k])
		}
		switch tag {
		case 0x04:
			page = v
		case 0x08:
			if use = v; size < 4 {
				use |= page << 16
			}
		case 0xa0:
			if v == 1 { // an application
				out = append(out, hex4(use>>16)+":"+hex4(use&0xffff))
			}
		}
		i += 1 + size
	}
	return out
}

func hex4(v uint32) string {
	const d = "0123456789abcdef"
	return string([]byte{d[v>>12&15], d[v>>8&15], d[v>>4&15], d[v&15]})
}

// pci lists the cards. Of one with serial or parallel ports those count that
// are in use. One that calls itself a network card counts when it is none (a
// telephone card, a fieldbus): its driver is no part of the kernel and has made
// no network card of it.
func (h hangs) pci() []inventory.Device {
	var out []inventory.Device
	var slots []string
	laptop := h.laptop()
	net := map[string]bool{} // slots with a network card
	l, _ := filepath.Glob(h.at("sys/bus/pci/devices/*"))
	for _, link := range l {
		dir, err := filepath.EvalSymlinks(link)
		class := strings.TrimPrefix(h.read(dir, "class"), "0x")
		if err != nil || len(class) != 6 || class[:2] == "06" || class[:2] == "0c" && class[:4] != "0c08" && class[:4] != "0c09" {
			continue // a bridge, a controller of another bus
		}
		d := inventory.Device{Bus: "pci", ID: strings.TrimPrefix(h.read(dir, "vendor"), "0x") + ":" + strings.TrimPrefix(h.read(dir, "device"), "0x"), Class: []string{class[:4]}, Fixed: laptop}
		if drv, err := os.Readlink(filepath.Join(dir, "driver")); err == nil {
			d.Driver = filepath.Base(drv)
		} else if h.open == nil {
			d.Driver = "none in the boot image" // the machine's own system may have one
		}
		slot, _, _ := strings.Cut(filepath.Base(link), ".")
		below(dir, 0, func(kind, name, _ string) {
			switch kind {
			case "tty":
				if by := h.open[name]; by != "" || h.open == nil {
					d.Ports = append(d.Ports, inventory.Attached{Kind: inventory.AttachedPort, Name: name, By: by})
				}
			case "net", "infiniband", "ptp":
				net[slot] = true
			}
		})
		switch class[:2] {
		case "07":
			if class[2:4] != "80" && len(d.Ports) == 0 {
				continue
			}
		case "02":
			mod, _ := os.Readlink(filepath.Join(dir, "driver/module"))
			d.Own = strings.Contains(h.read(h.at("sys/module/"+filepath.Base(mod)), "taint"), "O")
		case "03":
			d.By = h.open[computes[d.Driver]]
		}
		out, slots = append(out, d), append(slots, filepath.Base(link))
	}
	for i := range out {
		d := &out[i]
		if slot, _, _ := strings.Cut(slots[i], "."); net[slot] {
			d.Own = false
		}
		if len(inventory.Attach([]inventory.Device{*d})) > 0 {
			d.Name, d.Maker = h.pciName(slots[i], d.ID)
			for k := range d.Ports {
				d.Ports[k].On = d.Name
			}
		}
	}
	return out
}

// pciName: how a card is called: as udev found it in its list, or in the list of
// the distribution's own tools. A name in brackets is the one on its box ("TU104GL
// [Tesla T4]").
func (h hangs) pciName(addr, id string) (name, maker string) {
	for _, l := range strings.Split(readSmall(h.at("run/udev/data/+pci:"+addr)), "\n") {
		if v := strings.TrimPrefix(l, "E:ID_MODEL_FROM_DATABASE="); v != l {
			name = v
		} else if v := strings.TrimPrefix(l, "E:ID_VENDOR_FROM_DATABASE="); v != l {
			maker = v
		}
	}
	for _, p := range []string{"usr/share/hwdata/pci.ids", "usr/share/misc/pci.ids", "usr/share/pci.ids"} {
		if name != "" {
			break
		}
		name, maker = listedName(readSmall(h.at(p)), id)
	}
	if _, in, ok := strings.Cut(name, "["); ok {
		name = strings.TrimSuffix(in, "]")
	}
	return name, maker
}

// listedName looks the numbers of a device up in a pci.ids: a maker's line
// begins with its number, those of its devices follow with a tab before them.
func listedName(list, id string) (name, maker string) {
	vendor, device, _ := strings.Cut(id, ":")
	_, after, ok := strings.Cut("\n"+list, "\n"+vendor+"  ")
	if !ok || vendor == "" {
		return "", ""
	}
	for i, l := range strings.Split(after, "\n") {
		switch {
		case i == 0:
			maker = l
		case strings.HasPrefix(l, "\t"+device+"  "):
			return l[7:], maker
		case l != "" && l[0] != '\t' && l[0] != '#':
			return "", maker
		}
	}
	return "", maker
}

// board: the serial and parallel ports of the main board that a program has
// open. The kernel's own console is none of them.
func (h hangs) board(devs []inventory.Device) []inventory.Device {
	told := map[string]bool{}
	for _, c := range strings.Fields(h.read(h.at("sys/class/tty/console"), "active")) {
		told[c] = true
	}
	for _, d := range devs {
		for _, p := range d.Ports {
			told[p.Name] = true
		}
	}
	var names []string
	for dev := range h.open {
		if !told[dev] && (strings.HasPrefix(dev, "ttyS") || strings.HasPrefix(dev, "parport") || strings.HasPrefix(dev, "lp")) {
			names = append(names, dev)
		}
	}
	sort.Strings(names)
	var out []inventory.Device
	for _, n := range names {
		out = append(out, inventory.Device{Ports: []inventory.Attached{{Kind: inventory.AttachedPort, Name: n, By: h.open[n]}}})
	}
	return out
}

// tapes: the tape drives and libraries on a controller of this machine. One
// that is reached over the network (iSCSI) comes along.
func (h hangs) tapes() []inventory.Attached {
	var out []inventory.Attached
	l, _ := filepath.Glob(h.at("sys/bus/scsi/devices/*:*"))
	for _, link := range l {
		dir, err := filepath.EvalSymlinks(link)
		if t := h.read(dir, "type"); err != nil || t != "1" && t != "8" || !strings.Contains(dir, "/pci") {
			continue
		}
		out = append(out, inventory.Attached{Kind: inventory.AttachedTape, Name: h.read(dir, "vendor") + " " + h.read(dir, "model")})
	}
	return out
}
