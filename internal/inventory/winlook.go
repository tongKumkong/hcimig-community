package inventory

// What the registry of a Windows says of the things that do not come along
// (attached.go, licence.go). The same function reads the registry of the
// running system (the agent) and the one on a disk (the boot image: a source
// that is powered off, and the copied disks of one that is read through its
// platform). Nothing is written and no device is opened.

import (
	"encoding/binary"
	"sort"
	"strings"
	"unicode/utf16"
)

// Registry answers what the look asks of HKEY_LOCAL_MACHINE.
type Registry interface {
	Keys(key string) []string  // the names of the keys below a key
	Names(key string) []string // the names of its values
	// Value: a value as it is stored, nil when it is not there. The name "" is
	// the key's default value.
	Value(key, name string) []byte
}

// Presence says what the registry alone does not: which devices are there.
// Windows keeps the record of each device it ever saw.
type Presence interface {
	Present(instance string) bool // "USB\VID_0529&PID_0001\5&1a2b3c&0&2"
	Parent(instance string) string
}

// Machine.Desktop.
const (
	DesktopRemote = "remote" // Remote Desktop is allowed
	DesktopOff    = "off"    // it is switched off
	DesktopNone   = "none"   // this edition of Windows has none (Home)
)

const (
	winEnum = `SYSTEM\CurrentControlSet\Enum`
	winCtl  = `SYSTEM\CurrentControlSet\Control`
	winSvc  = `SYSTEM\CurrentControlSet\Services`

	// Properties of a device: when it last came, when it last went, its parent,
	// and what it calls itself on its bus.
	propArrived = `{83da6326-97a6-4088-9453-a1923f573b29}\0066`
	propRemoved = `{83da6326-97a6-4088-9453-a1923f573b29}\0067`
	propParent  = `{83da6326-97a6-4088-9453-a1923f573b29}\000A`
	propItsName = `{540b947e-8b40-45bc-a8a2-6a0b894cbda2}\0004`

	propItsName7 = `{540b947e-8b40-45bc-a8a2-6a0b894cbda2}\00000004\00000000`

	classSuffix  = "-e325-11ce-bfc1-08002be10318}" // of the oldest classes of Windows
	classPorts   = "{4d36e978" + classSuffix
	classTape    = "{6d807884-7d21-11cf-801c-08002be10318}"
	classChanger = "{ce5939ae-ebde-11d0-b181-0000f8753ec4}"
)

// windowsClasses: the classes that Windows itself defines for devices, by what
// Linux calls what such a device is ("": nothing that decides). A device of any
// other class has one of its maker's own.
var windowsClasses = map[string]string{
	"{4d36e972" + classSuffix: "net", "{4d36e96b" + classSuffix: "input", "{4d36e96f" + classSuffix: "input", "{4d36e96c" + classSuffix: "sound",
	"{4d36e967" + classSuffix: "block", "{4d36e965" + classSuffix: "block", "{4d36e97b" + classSuffix: "block", "{4d36e970" + classSuffix: "block",
	"{4d36e968" + classSuffix:                "drm",
	"{6bdd1fc6-810f-11d0-bec7-08002be2092f}": "video4linux", "{ca3e7ab9-b4c3-4ae6-8251-579ef933890f}": "video4linux", // scanner and camera
	"{e0cbf06c-cd8b-4647-bb8a-263b43f0f974}": "bluetooth", "{53d29ef7-377c-4d14-864b-eb3a85769359}": "biometric",
	"{eec5ad98-8080-425f-922a-dabf3de3f69a}": "block",                                                                                        // a phone or a player
	"{a0a588a4-c46f-4b37-b7ea-c82fe89870c6}": "mmc_host",                                                                                     // a reader of memory cards
	"{4d36e97d" + classSuffix:                "",                                                                                             // system
	"{745a17a0-74d3-11d0-b6fe-00a0c90f57da}": "", "{36fc9e60-c465-11cf-8056-444553540000}": "", "{88bae032-5a81-49f0-bc3d-a4ff138216d6}": "", // HID, USB, WinUSB
	"{50dd5230-ba8a-11d1-bf5d-0000f805f530}": "", "{990a2bd7-e738-46c7-b26f-1cf8fb9f1391}": "", "{db4f6ddd-9c0e-45e4-9597-78dbbad0f412}": "", // card readers
	"{50906cb8-ba12-11d1-bf5d-0000f805f530}": "", classTape: "", classChanger: "", "{4658ee7e-f050-11d1-b6bd-00c04fa372a7}": "", // cards with many ports, printers
	"{49ce6ac8-6f86-11d2-b1e5-0080c72e74a2}": "", "{48721b56-6795-11d2-b1a8-0080c72e74a2}": "", "{72631e54-78a4-11d0-bcf7-00aa00b7b32a}": "",
	"{5175d334-c371-4806-b3ba-71fd53c9258d}": "", "{f2e7dd72-6468-4e36-b6f1-6488f42c1b52}": "", "{62f9c741-b25a-46ce-b54c-9bccce08b6f2}": "",
	"{5c4c3332-344d-483c-8739-259e934c9cc8}": "", "{e2f84ce7-8efa-411c-aa69-97454ca4cb57}": "", "{d94ee5d8-d189-4994-83d2-f68d7d41b0e6}": "",
	"{268c95a1-edfe-11d3-95c3-0010dc4050a5}": "", "{6bdd1fc1-810f-11d0-bec7-08002be2092f}": "", "{6bdd1fc5-810f-11d0-bec7-08002be2092f}": "",
	"{50127dc3-0f36-415e-a6cc-4cb3be910b65}": "", "{e6f1aa1c-7f3b-4473-b2e8-c97d8ac71d53}": "", "{f01a9d53-3ff6-48d2-9f97-c8a7004be10c}": "",
	"{5630831c-06c9-4856-b327-f5d32586e060}": "", "{71a27cdd-812a-11d0-bec7-08002be2092f}": "", "{8ecc055d-047f-11d1-a537-0000f8753ed1}": "",
}

// WindowsAttached: what hangs on a Windows machine. here: which devices are there;
// nil where nobody knows, and then none is told.
func WindowsAttached(r Registry, here Presence) []Attached {
	var out []Attached
	if here != nil {
		out = append(Attach(windowsDevices(r, here)), windowsTapes(r, here)...)
	}
	return CleanAttached(append(append(out, sharedPrinters(r)...), fileGuards(r)...))
}

// fileGuards lists the drivers that stand between programs and files and may treat the new
// VM as another machine. Windows names them itself: every driver of that kind says in its
// service key which group it belongs to, and Microsoft wrote down what each group is for:
// "encrypt and decrypt data during file I/O", "lockdown and enhanced access control lists".
//
// Of a PC the first kind is not told: many a security suite brings such a driver along,
// whether it encrypts anything or not.
func fileGuards(r Registry) (out []Attached) {
	pc := regText(r.Value(winCtl+`\ProductOptions`, "ProductType")) == "WinNT"
	for _, n := range r.Keys(winSvc) {
		key, kind := winSvc+`\`+n, ""
		switch strings.ToLower(regText(r.Value(key, "Group"))) {
		case "fsfilter encryption":
			// Windows brings one itself (FileCrypt), and so does every licence key of one
			// maker (aksdf), for the data files of programs that ask for the key.
			if low := strings.ToLower(n); !pc && low != "filecrypt" && !strings.HasPrefix(low, "aks") {
				kind = AttachedCrypt
			}
		case "fsfilter security enhancer":
			kind = AttachedControl
		}
		if start := r.Value(key, "Start"); kind == "" || !ServiceCounts(regNumber(start), len(start) >= 4) {
			continue
		}
		a := Attached{Kind: kind, Name: regLast(r.Value(key, "DisplayName")), On: n}
		if a.Name == "" || strings.HasPrefix(a.Name, "@") || strings.EqualFold(a.Name, n) {
			a.Name, a.On = n, "" // its name stands in its own file
		}
		out = append(out, a)
	}
	return out
}

// DesktopOf: how the desktop of a Windows that is no server can be reached from
// elsewhere (Machine.Desktop); "" for a server.
func DesktopOf(r Registry) string {
	if regText(r.Value(winCtl+`\ProductOptions`, "ProductType")) != "WinNT" {
		return ""
	}
	edition := regText(r.Value(`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "EditionID"))
	home := contains(regList(r.Value(winCtl+`\ProductOptions`, "ProductSuite")), "Personal")
	for _, e := range []string{"Core", "Home", "Starter"} { // "CoreSingleLanguage", "HomePremium"
		home = home || strings.HasPrefix(edition, e)
	}
	if home {
		return DesktopNone
	}
	off := r.Value(`SOFTWARE\Policies\Microsoft\Windows NT\Terminal Services`, "fDenyTSConnections") // the domain's word goes first
	if len(off) < 4 {
		off = r.Value(winCtl+`\Terminal Server`, "fDenyTSConnections")
	}
	if len(off) >= 4 && regNumber(off) == 0 {
		return DesktopRemote
	}
	return DesktopOff
}

// windowsDevices lists what is on USB and PCI, with the serial ports it has.
func windowsDevices(r Registry, here Presence) []Device {
	// A battery's or a lid's place in the firmware: a laptop. Its card reader and
	// its second graphics chip are built in.
	laptop := len(r.Keys(winEnum+`\ACPI\PNP0C0D`)) > 0
	uses := map[string][]string{} // of the HID functions, by the numbers of their device
	eachDevice(r, here, "HID", func(dev, inst, key string) {
		_, id := numbers(dev)
		for _, h := range regList(r.Value(key, "HardwareID")) {
			if _, u, ok := strings.Cut(h, "HID_DEVICE_UP:"); ok && len(u) >= 11 {
				uses[id] = append(uses[id], strings.ToLower(u[:4]+":"+u[7:11])) // 0084_U:0004
			}
		}
	})
	found := map[string]*Device{} // by its instance
	var order []string
	parts := map[string][]string{} // class codes and what Windows made of the functions, by the numbers
	made := map[string][]string{}
	own := map[string]bool{}
	eachDevice(r, here, "USB", func(dev, inst, key string) {
		_, id := numbers(dev)
		if id == "" {
			return // a hub of the machine's own
		}
		for _, c := range regList(r.Value(key, "CompatibleIDs")) {
			// "USB\Class_03&SubClass_01&Prot_01"
			c = strings.ToLower(c)
			if strings.HasPrefix(c, `usb\class_`) && len(c) == 32 {
				parts[id] = append(parts[id], c[10:12]+c[22:24]+c[30:32])
			}
		}
		class := strings.ToLower(regText(r.Value(key, "ClassGUID")))
		what, known := windowsClasses[class]
		if what != "" {
			made[id] = append(made[id], what)
		}
		if !strings.Contains(strings.ToUpper(dev), "&MI_") {
			d := &Device{Bus: "usb", ID: id, Name: itsName(r, key), Maker: maker(r, key)}
			d.Fixed = laptop
			if caps := r.Value(key, "Capabilities"); len(caps) >= 4 {
				d.Fixed = regNumber(caps)&4 == 0 // Windows does not say that it can be pulled out
			}
			found[strings.ToUpper(`USB\`+dev+`\`+inst)] = d
			order = append(order, strings.ToUpper(`USB\`+dev+`\`+inst))
		}
		if class != "" && !known && !strings.HasSuffix(class, classSuffix) && regText(r.Value(key, "Service")) != "" {
			own[id] = true
		}
	})
	eachDevice(r, here, "PCI", func(dev, inst, key string) {
		_, id := numbers(dev)
		d := &Device{Bus: "pci", ID: id, Name: shownName(r, key), Maker: maker(r, key), Driver: regText(r.Value(key, "Service")), Fixed: laptop}
		for _, c := range append(regList(r.Value(key, "HardwareID")), regList(r.Value(key, "CompatibleIDs"))...) {
			if i := strings.Index(strings.ToUpper(c), "CC_"); i >= 0 && len(c) >= i+7 {
				d.Class = []string{strings.ToLower(c[i+3 : i+7])}
				break
			}
		}
		class := strings.ToLower(regText(r.Value(key, "ClassGUID")))
		_, known := windowsClasses[class]
		d.Own = class != "" && !known && !strings.HasSuffix(class, classSuffix)
		found[strings.ToUpper(`PCI\`+dev+`\`+inst)] = d
		order = append(order, strings.ToUpper(`PCI\`+dev+`\`+inst))
	})
	// The serial ports of an adapter or a card, whatever bus its driver made for
	// them. A port of the main board is always there, and one that a program made
	// (its lines go over the network) comes along.
	for _, bus := range r.Keys(winEnum) {
		if up := strings.ToUpper(bus); up == "ROOT" || up == "ACPI" || up == "SWD" || up == "HID" || up == "STORAGE" || up == "BTHENUM" {
			continue
		}
		eachDevice(r, here, bus, func(dev, inst, key string) {
			if !strings.EqualFold(regText(r.Value(key, "ClassGUID")), classPorts) {
				return
			}
			port := regText(r.Value(key+`\Device Parameters`, "PortName"))
			at := strings.ToUpper(bus + `\` + dev + `\` + inst)
			d := found[at]
			for i := 0; i < 5 && at != "" && d == nil; i++ {
				at = strings.ToUpper(here.Parent(at))
				d = found[at]
			}
			if d == nil { // an older Windows does not keep the parent
				b, id := numbers(dev)
				for _, o := range order {
					if f := found[o]; f.Bus == b && f.ID == id {
						d = f
					}
				}
			}
			if d != nil && port != "" {
				name, _, _ := strings.Cut(shownName(r, key), " ("+port)
				d.Ports = append(d.Ports, Attached{Kind: AttachedPort, Name: port, On: name})
			}
		})
	}
	var out []Device
	for _, at := range order {
		d := *found[at]
		if d.Bus == "usb" {
			d.Class, d.Made, d.Uses, d.Own = parts[d.ID], made[d.ID], uses[d.ID], own[d.ID]
		}
		out = append(out, d)
	}
	return out
}

// windowsTapes lists the tape drives and libraries on a cable. One that a
// program or another machine offers over the network comes along.
func windowsTapes(r Registry, here Presence) []Attached {
	var out []Attached
	eachDevice(r, here, "SCSI", func(dev, inst, key string) {
		class := strings.ToLower(regText(r.Value(key, "ClassGUID")))
		if class != classTape && class != classChanger {
			return
		}
		for at, i := strings.ToUpper(`SCSI\`+dev+`\`+inst), 0; i < 5 && at != ""; i++ {
			if strings.HasPrefix(at, `PCI\`) || strings.HasPrefix(at, `USB\`) {
				out = append(out, Attached{Kind: AttachedTape, Name: scsiName(dev)})
				return
			}
			at = strings.ToUpper(here.Parent(at))
		}
	})
	return out
}

// scsiName: "Sequential&Ven_HP&Prod_Ultrium_6-SCSI" as a name.
func scsiName(dev string) string {
	_, ven, _ := strings.Cut(dev, "&Ven_")
	ven, prod, _ := strings.Cut(ven, "&Prod_")
	prod, _, _ = strings.Cut(prod, "&")
	return strings.ReplaceAll(ven+" "+prod, "_", " ")
}

// sharedPrinters lists the printers on a cable that others print on through
// this machine.
func sharedPrinters(r Registry) []Attached {
	const shared = 8 // PRINTER_ATTRIBUTE_SHARED
	var out []Attached
	for _, n := range r.Keys(winCtl + `\Print\Printers`) {
		key := winCtl + `\Print\Printers\` + n
		port := regText(r.Value(key, "Port"))
		if on := CablePort(port); on != "" && regNumber(r.Value(key, "Attributes"))&shared != 0 {
			out = append(out, Attached{Kind: AttachedPrinter, Name: n, On: on})
		}
	}
	return out
}

// CablePort: the kind of cable that a printer's port in Windows stands for,
// "" for the network, a file and the like.
func CablePort(port string) string {
	up := strings.ToUpper(strings.TrimSuffix(strings.TrimSpace(port), ":"))
	for _, p := range []string{"LPT", "COM"} {
		if strings.HasPrefix(up, p) && strings.Trim(up[len(p):], "0123456789") == "" && len(up) > len(p) {
			return up
		}
	}
	if strings.HasPrefix(up, "USB") && strings.Trim(up[3:], "0123456789") == "" || strings.HasPrefix(up, "DOT4") {
		return "USB"
	}
	return ""
}

// WindowsLicences lists the services that keep licences, by the service's name
// (LicenceService), and where the licence file of a FlexNet server may be, or a
// folder with it: on its command line, in the settings of the maker's own service
// manager, in the machine's environment.
func WindowsLicences(r Registry) (services map[string]string, files []string) {
	services = map[string]string{}
	flexnet := false
	for _, n := range r.Keys(winSvc) {
		key := winSvc + `\` + n
		image := regText(r.Value(key, "ImagePath"))
		start := r.Value(key, "Start")
		if image == "" || !ServiceCounts(regNumber(start), len(start) >= 4) {
			continue
		}
		if l := LicenceService(n, regText(r.Value(key, "DisplayName")), image); l != "" {
			services[n] = l
			if l == flexNet {
				flexnet = true
				files = append(files, LicenceFiles(image, ";")...)
			}
		}
	}
	if activatesOthers(r) {
		n := "sppsvc"
		if r.Value(winSvc+`\slsvc`, "ImagePath") != nil { // Vista and Server 2008
			n = "slsvc"
		}
		services[n] = LicenceKMS
	}
	if !flexnet {
		return services, nil
	}
	for _, k := range []string{`SOFTWARE\FLEXlm License Manager`, `SOFTWARE\WOW6432Node\FLEXlm License Manager`} {
		for _, n := range r.Keys(k) {
			// The name of the value differs from what is documented for others; a file
			// that is no licence file is told by what is in it.
			for _, v := range r.Names(k + `\` + n) {
				files = append(files, splitFiles(regText(r.Value(k+`\`+n, v)), ";")...)
			}
		}
	}
	files = append(files, splitFiles(regText(r.Value(winCtl+`\Session Manager\Environment`, "LM_LICENSE_FILE")), ";")...)
	var out []string
	for _, f := range files {
		if len(f) > 3 && f[1] == ':' && !contains(out, f) { // on a disk of this machine
			out = append(out, f)
		}
	}
	return services, out
}

// eachDevice calls f for each device of a bus that is there.
func eachDevice(r Registry, here Presence, bus string, f func(dev, inst, key string)) {
	for _, dev := range r.Keys(winEnum + `\` + bus) {
		for _, inst := range r.Keys(winEnum + `\` + bus + `\` + dev) {
			if here.Present(bus + `\` + dev + `\` + inst) {
				f(dev, inst, winEnum+`\`+bus+`\`+dev+`\`+inst)
			}
		}
	}
}

// itsName: what a device calls itself, else what Windows shows for it.
func itsName(r Registry, key string) string {
	n := regText(r.Value(key+`\Properties\`+propItsName, ""))
	if n == "" { // Windows 7
		n = regText(r.Value(key+`\Properties\`+propItsName7, "Data"))
	}
	if n != "" && !plainNames[strings.ToLower(n)] {
		return n
	}
	return shownName(r, key)
}

// shownName: what Windows shows for a device.
func shownName(r Registry, key string) string {
	if n := regLast(r.Value(key, "FriendlyName")); n != "" {
		return n
	}
	return regLast(r.Value(key, "DeviceDesc"))
}

// maker: whose device it is, "" where Windows knows it by its kind only
// ("(Standard system devices)", "Microsoft").
func maker(r Registry, key string) string {
	if m := regLast(r.Value(key, "Mfg")); m != "Microsoft" && !strings.HasPrefix(m, "(") {
		return m
	}
	return ""
}

// Dated is a registry on a disk: it says when a key was last changed.
type Dated interface {
	Registry
	Written(key string) uint64
}

// LastRun tells from the registry alone which devices were there when this
// Windows last ran: at each start every device that is there gets a new time of
// arrival, and one that is pulled out a time of removal. The firmware's own
// device arrives with the start and never again. Windows before 8 and Server
// 2012 does not write these times. It changes the key of each device that is
// there at the start, which newer ones do for most only. (21 public registries
// with 981 devices, 2026-12-26: none was called there by its key and gone by its
// times.) nil: nobody can tell when it started.
func LastRun(r Dated) Presence {
	const firmware = winEnum + `\ACPI_HAL\PNP0C08\0`
	l := lastRun{r: r, start: regTime(r.Value(firmware+`\Properties\`+propArrived, ""))}
	if l.start == 0 {
		l.keys, l.start = true, r.Written(firmware)
	}
	if l.start == 0 {
		return nil
	}
	return l
}

type lastRun struct {
	r     Dated
	start uint64
	keys  bool // go by when the keys were changed
}

func (l lastRun) Present(inst string) bool {
	if l.keys {
		return l.r.Written(winEnum+`\`+inst) >= l.start
	}
	p := winEnum + `\` + inst + `\Properties\`
	came := regTime(l.r.Value(p+propArrived, ""))
	return came >= l.start && regTime(l.r.Value(p+propRemoved, "")) < came
}

func (l lastRun) Parent(inst string) string {
	return regText(l.r.Value(winEnum+`\`+inst+`\Properties\`+propParent, ""))
}

// StillHere is p for a machine that the disk is in: of a maker of whom nothing
// is there now, everything was pulled out since. makers: "usb 0529", "pci 10b5".
// (Only the maker's number: a device that gets its program from its driver has
// another product number before that.)
func StillHere(p Presence, makers map[string]bool) Presence { return stillHere{p, makers} }

type stillHere struct {
	Presence
	makers map[string]bool
}

func (s stillHere) Present(inst string) bool {
	bus, id := numbers(inst)
	maker, _, _ := strings.Cut(id, ":")
	return s.Presence.Present(inst) && (id == "" || s.makers[bus+" "+maker])
}

// numbers: the numbers of the device in the name of an instance, also of a port
// on another bus that its driver made ("FTDIBUS\VID_0403+PID_6001+A6008ISP\0000").
func numbers(inst string) (bus, id string) {
	up := strings.ToUpper(inst)
	for _, b := range []struct{ bus, maker, product string }{{"usb", "VID_", "PID_"}, {"pci", "VEN_", "DEV_"}} {
		if i := strings.Index(up, b.maker); i >= 0 && len(up) >= i+17 && up[i+9:i+13] == b.product {
			return b.bus, strings.ToLower(up[i+4:i+8] + ":" + up[i+13:i+17])
		}
	}
	return "", ""
}

// Values as the registry stores them.

// RegText: the text in a value of the registry, "" where there is none.
func RegText(b []byte) string { return regText(b) }

func regText(b []byte) string {
	if l := regList(b); len(l) > 0 {
		return l[0]
	}
	return ""
}

func regList(b []byte) []string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	var out []string
	for _, s := range strings.Split(string(utf16.Decode(u)), "\x00") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// regLast: the text behind the place in a driver's file ("@oem3.inf,%x%;Text").
func regLast(b []byte) string {
	s := regText(b)
	return s[strings.LastIndexByte(s, ';')+1:]
}

func regNumber(b []byte) uint32 {
	if len(b) < 4 {
		return 0
	}
	return binary.LittleEndian.Uint32(b)
}

func regTime(b []byte) uint64 {
	if len(b) != 8 {
		return 0
	}
	return binary.LittleEndian.Uint64(b)
}

// sortedKeys: the keys of a map of texts, in order.
func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
