package inventory

// What hangs on a machine and does not come along with a copy of its disks: a
// licence key or a card reader in a USB socket, serial lines in use, a card
// that a virtual machine does not have, a printer or a UPS on a cable, a tape
// drive. The copy is good and the program does not start on Monday, because
// what it asks for stayed behind.
//
// Almost everything that a machine shows on USB and PCI is its own: a server's
// management controller alone brings a keyboard, a mouse, a hub, a CD drive and
// a network card on USB. So a device is named only when what it says of itself
// (its class codes), what the system has made of it, or a program that has it
// open shows that somebody plugged it in for a purpose. A device that is missed
// is the smaller fault: a line on every ordinary server would be read on none.
//
// The readers (an agent, the boot image, a platform's record of a VM) list
// devices, and here they are judged. Nothing is opened and nothing is changed.

import (
	"fmt"
	"sort"
	"strings"
	"unicode"
)

// Attached is one thing that does not come along.
type Attached struct {
	Kind string `json:"kind"`
	// Name: what it calls itself ("Sentinel HL (SafeNet Inc.)"); of a serial or
	// parallel port, the port's own ("COM3", "ttyS1").
	Name string `json:"name"`
	// On: what a port belongs to where that is no part of the main board
	// ("Prolific USB-to-Serial Comm Port"), or the port of a printer ("LPT1"); of a
	// program its maker and the shared folder it lies in ("ExpressSoft, share ACC"), or
	// the connection of the card that its settings name ("Machines"); of a driver its
	// service.
	On string `json:"on,omitempty"`
	// By: the program that has it open, where the reader can see that.
	By string `json:"by,omitempty"`
}

// String names it as a person finds it: a port with what it belongs to and the
// program that has it open, a printer with its port.
func (a Attached) String() string {
	var in []string
	if a.On != "" {
		in = append(in, a.On)
	}
	if a.By != "" && a.Kind == AttachedPort {
		in = append(in, a.By)
	}
	if len(in) == 0 {
		return a.Name
	}
	return a.Name + " (" + strings.Join(in, ", ") + ")"
}

// attachedMost: how many names one line gives.
const attachedMost = 8

// AttachedNames names all of a list in one line: "2 x NVIDIA A40, COM3 (labif.exe)".
func AttachedNames(l []Attached) string {
	n := map[string]int{}
	var names []string
	for _, a := range l {
		if n[a.String()]++; n[a.String()] == 1 {
			names = append(names, a.String())
		}
	}
	for i, s := range names {
		if n[s] > 1 {
			names[i] = fmt.Sprintf("%d x %s", n[s], s)
		}
	}
	if len(names) > attachedMost {
		names = append(names[:attachedMost:attachedMost], fmt.Sprintf("%d more", len(names)-attachedMost))
	}
	return strings.Join(names, ", ")
}

// The kinds of Attached.
const (
	AttachedKey     = "licence-key"
	AttachedUSB     = "usb" // any other device that is worked with: a card reader, a token, an instrument
	AttachedPort    = "port"
	AttachedCard    = "card"
	AttachedTape    = "tape"
	AttachedPrinter = "printer"
	AttachedUPS     = "ups"
	// AttachedProgram: one that PCs start from a shared folder of this machine. It comes
	// along; what it is registered to does not.
	AttachedProgram = "program"
	// AttachedChoice: a program that was told to work with one of several network cards
	// (cardchoice.go). It comes along; the card does not.
	AttachedChoice = "card-choice"
	// AttachedCrypt: a driver that can encrypt files (fileGuards). It comes along; whether it
	// gets its key on another machine is up to its maker.
	AttachedCrypt = "file-encryption"
	// AttachedControl: a driver that lets programs do only what they are allowed to. It comes
	// along, and may refuse hcimig's first start. Told only when that did not report.
	AttachedControl = "program-control"
)

// attachedKinds is the order in which they are told: what stops a program first.
var attachedKinds = []string{AttachedKey, AttachedProgram, AttachedUSB, AttachedPort, AttachedCard, AttachedTape, AttachedPrinter, AttachedUPS, AttachedChoice, AttachedCrypt, AttachedControl}

// maxAttached: more of them are not told. (A telephone system can have several
// dozen serial ports.)
const maxAttached = 40

// Device is a device as a reader found it, before it is judged.
type Device struct {
	Bus string // "usb", "pci"; "" for a port of the main board
	// ID: the numbers of its maker and of the product, four hex digits each
	// ("0529:0001").
	ID    string
	Name  string // what it calls itself, or what the system calls it
	Maker string
	// Class: the class code of each of its functions: on USB class, subclass and
	// protocol ("030101" a keyboard), on PCI class and subclass ("0700").
	Class []string
	// Uses: what a HID function is for, usage page and usage ("0084:0004").
	Uses []string
	// Made: what the system has made of it, as Linux calls that ("net", "block",
	// "input").
	Made []string
	// Driver: the driver that works with it. On PCI only such a device counts:
	// for one without a driver no program can have a use.
	Driver string
	// Own: the driver makes something of it that is no ordinary kind of device: on
	// Windows a class of its maker's own.
	Own bool
	// Ports: its serial and parallel ports that are worth a word: all that a
	// program has open, or, where that cannot be seen, all it has. A card of
	// which every port was seen to be unused is not listed by its reader.
	Ports []Attached
	By    string // the program that works with the device itself
	// Passed: a platform hands this device of its host to a VM. Somebody chose it, so
	// nothing else has to show that.
	Passed bool
	// Fixed: built in. The reader says it of what the system calls so, and on a
	// laptop of all that is not known to be in a socket.
	Fixed bool
}

// keyMakers: the numbers of companies whose USB devices are licence keys. There
// is no class for a licence key: it says "vendor specific" or is a HID device
// without a use, as the lights of a gaming PC are. Among the 7,546 servers, PCs
// and laptops of a public collection of listings each device with one of these
// numbers was a key or a token, while the words "key" and "dongle" named radio
// sticks and lights (2026-12-26).
var keyMakers = map[string]string{
	"0529": "Aladdin, now Thales",        // HASP, Sentinel HL
	"04b9": "Rainbow, now Thales",        // SuperPro, UltraPro
	"064f": "WIBU-SYSTEMS",               // CodeMeter, WibuKey
	"096e": "Feitian",                    // Rockey; also sold under other names
	"0a89": "Aktiv",                      // Guardant
	"07f2": "Microcomputer Applications", // KEYLOK
	"073d": "Eutron",                     // SmartKey
	"0819": "eLicenser",
	"088e": "iLok",
	"0e50": "TechnoData", // Matrixlock
	"1404": "Fundamental Software",
}

// keyProducts: keys under a number of somebody else, the maker of their chip.
var keyProducts = map[string]string{
	"0403:c580": "UniKey",
	"0471:485d": "Senselock",
	"069e:0005": "MARX CryptoBox",
	"0dbf:0002": "SmartDongle",
}

// virtualMakers: the numbers under which hypervisors show devices of their own
// ("0627" is QEMU's tablet and keyboard).
var virtualMakers = map[string]map[string]bool{
	"usb": {"0e0f": true, "80ee": true, "0627": true, "46f4": true, "1d6b": true},
	"pci": {"1af4": true, "1b36": true, "15ad": true, "1414": true, "5853": true, "80ee": true, "1ab8": true, "1234": true},
}

// ordinaryUSB: a device with one of these classes is none that is looked for:
// sound, pictures (a phone, a camera), printer, hub, video, wireless. (A
// printer is gone from this list whenever it is switched off. It is told from
// the list of printers that the machine shares.)
var ordinaryUSB = map[string]bool{"01": true, "06": true, "07": true, "09": true, "0e": true, "e0": true}

// ordinaryMade: what the system makes of ordinary devices.
var ordinaryMade = map[string]bool{
	"net": true, "block": true, "input": true, "sound": true, "video4linux": true, "bluetooth": true,
	"ieee80211": true, "dvb": true, "drm": true, "mmc_host": true, "memstick_host": true, "rc": true, "biometric": true,
}

// chipMakers: the numbers of makers of processors, chipsets and the network
// chips of main boards. Their PCI devices are parts of the board: serial over
// LAN, the management engine.
var chipMakers = map[string]bool{"8086": true, "8087": true, "1022": true, "1106": true, "1039": true, "1d17": true, "1db7": true, "10ec": true}

// boardMakers: the numbers under which servers show their own management
// controllers on PCI.
var boardMakers = map[string]bool{
	"1a03": true, "19a2": true, "102b": true, "103c": true, "1590": true, "1028": true, "1734": true, "19e5": true, "1a8f": true, "1014": true,
}

// cardClasses: the PCI classes of cards that a virtual machine does not have:
// capture of pictures and other signals, serial, parallel and multi-port,
// modem, SERCOS and CAN bus, radio, satellite, signal processing, and a
// graphics card without a screen or another card that computes.
var cardClasses = map[string]bool{
	"0302": true, "1200": true, "0400": true, "0480": true, "0700": true, "0701": true, "0702": true, "0703": true, "0780": true, "0c08": true, "0c09": true,
	"0d10": true, "0d80": true, "0f00": true, "0f01": true, "0f02": true, "0f03": true, "1120": true, "1180": true,
}

// passDrivers hold a device ready for a virtual machine on this one, or for a
// program that reads network cards by itself; and nouveau shows a picture on a card
// whose programs for computing need the maker's own driver.
var passDrivers = map[string]bool{"vfio-pci": true, "pci-stub": true, "pciback": true, "xen-pciback": true, "uio_pci_generic": true, "igb_uio": true, "nouveau": true}

// Attach judges what the readers found.
func Attach(devs []Device) []Attached {
	var out []Attached
	for _, d := range devs {
		out = append(out, d.attached()...)
	}
	return CleanAttached(out)
}

func (d Device) attached() []Attached {
	maker, _, _ := strings.Cut(d.ID, ":")
	if virtualMakers[d.Bus][maker] || strings.HasPrefix(d.Name, "QEMU ") {
		return nil
	}
	var kind string
	switch {
	case d.Passed && d.Bus == "pci":
		kind = AttachedCard
	case d.Passed && keyMakers[maker] == "" && keyProducts[d.ID] == "":
		kind = AttachedUSB
	case d.Bus == "usb":
		kind = d.usb(maker)
	case d.Bus == "pci":
		kind = d.pci(maker)
	}
	switch {
	case kind == AttachedPort || d.Bus == "":
		return d.Ports
	case kind != "":
		return []Attached{{Kind: kind, Name: d.title(maker), By: d.By}}
	}
	return nil
}

// usb: which kind a USB device is, "" for an ordinary one.
func (d Device) usb(maker string) string {
	class := map[string]bool{}
	// keys: it is a keyboard or a mouse, whatever else it is.
	ordinary, keys, instrument := false, false, false
	for _, c := range d.Class {
		if len(c) != 6 {
			continue
		}
		class[c[:2]] = true
		ordinary = ordinary || ordinaryUSB[c[:2]]
		keys = keys || c[:2] == "03" && (c[4:] == "01" || c[4:] == "02")
		instrument = instrument || c[:4] == "fe03"
	}
	for _, m := range d.Made {
		ordinary = ordinary || ordinaryMade[m]
	}
	for _, u := range d.Uses {
		keys = keys || strings.HasPrefix(u, "0001:") // desktop: keyboard, mouse, joystick
	}
	reader := class["0b"] && !keys // a keyboard with a slot for a card is a keyboard
	switch {
	case !reader && (keyMakers[maker] != "" || keyProducts[d.ID] != ""):
		// Before "a disk": some show themselves as a small one. And whether it is
		// built in does not count: a key may be in a socket inside the server.
		return AttachedKey
	case keys || ordinary:
		return ""
	}
	for _, u := range d.Uses {
		if strings.HasPrefix(u, "0084:") { // the page for power devices
			return AttachedUPS
		}
	}
	switch {
	case len(d.Ports) > 0:
		return AttachedPort
	case class["08"] || d.Fixed:
		return ""
	case reader || instrument || d.Own || d.By != "":
		return AttachedUSB
	}
	return ""
}

// pci: whether a PCI device is such a card.
func (d Device) pci(maker string) string {
	if d.Driver == "" || passDrivers[d.Driver] || d.Fixed || chipMakers[maker] || boardMakers[maker] {
		return ""
	}
	if len(d.Ports) > 0 {
		return AttachedPort
	}
	for _, c := range d.Class {
		if cardClasses[c] {
			return AttachedCard
		}
	}
	if d.Own || d.By != "" {
		return AttachedCard
	}
	return ""
}

// plainNames: what a system calls a device of which it knows no name.
var plainNames = map[string]bool{
	"usb input device": true, "usb composite device": true, "hid-compliant device": true, "usb device": true, "device": true, "unknown device": true,
	"hid-compliant vendor-defined device": true, "usb human interface device": true, "human interface device": true, "usb dongle": true, "hid dongle": true,
}

// cardMakers: names for the cards that a platform knows by their numbers only.
var cardMakers = map[string]string{"10de": "NVIDIA", "1002": "AMD"}

// title is how a device is named: its own name with its maker's, or the maker's
// alone, or its numbers.
func (d Device) title(maker string) string {
	name, by := cleanName(d.Name), cleanName(d.Maker)
	known := keyMakers[maker]
	if d.Bus == "pci" {
		known = cardMakers[maker]
	}
	if p := keyProducts[d.ID]; p != "" {
		return p
	}
	if by == "" || known != "" && (by == "OEM" || by == "AKS") {
		by = known
	}
	if plainNames[strings.ToLower(name)] {
		name = ""
	}
	switch {
	case name == "" && by == "":
		return d.ID
	case name == "":
		return by + " (" + d.ID + ")"
	case by == "" || strings.Contains(strings.ToLower(name), strings.ToLower(strings.Fields(by)[0])):
		return name
	}
	return name + " (" + by + ")"
}

// cleanName: a name that a device or a file gives, fit to stand in a sentence:
// no signs that end one, no control characters, not long.
func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '(' || r == '[' || r == '{':
			return ' '
		case r == ')' || r == ']' || r == '}' || r == '"' || r == unicode.ReplacementChar || !unicode.IsPrint(r):
			return ' '
		case r == ';':
			return ','
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, ". ", " ")
	s = strings.ReplaceAll(s, ": ", " ")
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return strings.TrimRight(s, ".,:- ")
}

// CupsPrinters reads the printers on a cable from CUPS' list of its printers
// (/etc/cups/printers.conf).
func CupsPrinters(conf string) []Attached {
	var out []Attached
	name := ""
	for _, l := range strings.Split(conf, "\n") {
		l = strings.TrimSpace(l)
		if n := strings.TrimPrefix(strings.TrimPrefix(l, "<Default"), "<"); strings.HasPrefix(n, "Printer ") {
			name = strings.TrimSuffix(n[8:], ">")
		}
		uri := strings.TrimPrefix(l, "DeviceURI ")
		if name == "" || uri == l {
			continue
		}
		for _, c := range []struct{ scheme, on string }{{"usb:", "USB"}, {"hp:/usb/", "USB"}, {"parallel:", "parallel port"}, {"serial:", "serial port"}} {
			if strings.HasPrefix(uri, c.scheme) {
				out = append(out, Attached{Kind: AttachedPrinter, Name: name, On: c.on})
			}
		}
	}
	return out
}

// CleanAttached puts them in their order and drops what is no such thing. Also
// for lists that come from another machine (a copied disk's registry).
func CleanAttached(l []Attached) []Attached {
	rank := map[string]int{}
	for i, k := range attachedKinds {
		rank[k] = i + 1
	}
	var out []Attached
	for _, a := range l {
		if a.On, a.By = cleanName(a.On), cleanName(a.By); rank[a.Kind] == 0 {
			continue
		}
		if a.Name = trimName(a.Name); a.Name != "" {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, k int) bool {
		a, b := out[i], out[k]
		if a.Kind != b.Kind {
			return rank[a.Kind] < rank[b.Kind]
		}
		if len(a.Name) != len(b.Name) && a.Kind == AttachedPort { // COM3 before COM12
			return len(a.Name) < len(b.Name)
		}
		return a.Name < b.Name
	})
	if len(out) > maxAttached {
		out = out[:maxAttached]
	}
	return out
}

// MoreAttached is l with what more has of the kinds that l has none of: two readers
// of one machine call the same thing by different names.
func MoreAttached(l, more []Attached) []Attached {
	has := map[string]bool{}
	for _, a := range l {
		has[a.Kind] = true
	}
	for _, a := range more {
		if !has[a.Kind] {
			l = append(l[:len(l):len(l)], a)
		}
	}
	return CleanAttached(l)
}

// trimName is cleanName for a title, which may have its maker in brackets.
func trimName(s string) string {
	name, by, ok := strings.Cut(strings.TrimSuffix(s, ")"), " (")
	if name = cleanName(name); !ok || cleanName(by) == "" || name == "" {
		return name
	}
	return name + " (" + cleanName(by) + ")"
}
