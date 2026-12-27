package inventory

// Licences that belong to a machine and not to its disks. A service that keeps
// or hands out licences is told from others by what it is called, since there
// are far more makers of such programs than anybody can list, and of the one
// kind of licence file that very many of them share (FlexNet's) it can be read
// what exactly the licence is bound to.

import (
	"sort"
	"strings"
)

// licenceStems: one of them is in the name, the shown name or the program of
// nearly every service that keeps licences. Stems, since "license" is not in
// "SolidWorks Licensing Service".
var licenceStems = []string{"licens", "licenc", "dongle", "hardlock", "hasp", "codemeter", "wibu", "flexlm", "flexnet"}

// notLicences: services that a stem names and that keep no licence of a program:
// they belong to a chipset, to a sound card and to Windows, whose own licensing
// is no matter of a move of this kind.
var notLicences = []string{"intel(r) capability licensing", "creative audio engine licensing", "windows licensing monitoring", "termservlicensing"}

// sentinelForms: what follows "Sentinel" in the names of the licence maker's
// own services. (Others have the word too: a virus scanner, a watcher of
// Redis.)
var sentinelForms = []string{"hasp", "ldk", "rms", "keys", "protection", "security", "licen", "hl", "spro", "super", "ultra"}

func licenceWord(s string) bool {
	s = strings.ToLower(s)
	for _, w := range licenceStems {
		if strings.Contains(s, w) {
			return true
		}
	}
	_, after, _ := strings.Cut(s, "sentinel")
	after = strings.TrimLeft(after, " _-")
	for _, f := range sentinelForms {
		if strings.HasPrefix(after, f) {
			return true
		}
	}
	return false
}

// licenceProduct: is name that of a known product?
func licenceProduct(name string) bool {
	for _, p := range licencePrograms {
		if p.name == name {
			return true
		}
	}
	return false
}

// KeyLicence: do the services of this Role.Name (one or several names) serve
// licence keys? With such a key plugged in, the licence is in the key.
func KeyLicence(names string) bool {
	for _, n := range strings.Split(strings.ToLower(names), ", ") {
		yes := false
		for _, w := range []string{"sentinel", "codemeter", "hasp", "hardlock", "dongle", "wibu"} {
			yes = yes || strings.Contains(n, w)
		}
		if !yes {
			return false
		}
	}
	return true
}

// LicenceService: the licence service that a service of Windows is: the name
// of a product that is known, else what Windows shows; "" for every other
// service. Tried on the 1,308 services of 26 public registries, 11 of them of
// servers: it names three (FlexNet twice, SolidWorks) and no wrong one
// (2026-12-26).
func LicenceService(name, shown, image string) string {
	program := strings.ToLower(ImageProgram(image))
	for _, p := range licencePrograms {
		if matchAny(p.services, strings.ToUpper(name)) {
			return p.name
		}
		for _, q := range p.procs {
			if matchName(strings.ToLower(q), program) {
				return p.name
			}
		}
	}
	// A driver, a part of Windows, or what a driver brought.
	if program == "" || program == "svchost" || strings.Contains(strings.ToLower(image), `\driverstore\`) {
		return ""
	}
	if shown == "" || strings.HasPrefix(shown, "@") { // a text in a library
		shown = name
	}
	for _, n := range notLicences {
		if strings.Contains(strings.ToLower(name+" "+shown), n) {
			return ""
		}
	}
	if licenceWord(name) || licenceWord(shown) || licenceWord(program) {
		return cleanName(shown)
	}
	return ""
}

// LicenceUnit: the same for a unit or init script of a Linux. Of the 4,030
// names of units in seven distributions it is wrong about one, a check of
// Ubuntu's own that is never set to start (2026-12-26).
func LicenceUnit(name string) string {
	b := unitBase(name)
	for _, p := range licencePrograms {
		if matchAny(p.units, b) {
			return p.name
		}
	}
	if strings.HasPrefix(b, "ua-") || strings.HasSuffix(b, ".timer") || strings.HasSuffix(b, ".path") || strings.HasSuffix(b, ".socket") || !licenceWord(b) {
		return ""
	}
	return b
}

// LicenceHost is what the licence of a FlexNet server is bound to, as its
// licence file says it, or that of a Windows that activates others.
type LicenceHost struct {
	Kind string `json:"kind"`
	// Value: of LicenceMAC the address, in the form of NIC.MAC. Of LicenceVM the
	// hardware id of the machine, where it is bound to that.
	Value string `json:"value,omitempty"`
}

// The kinds of LicenceHost.
const (
	// LicenceMAC: the MAC address of a network card.
	LicenceMAC = "mac"
	// LicenceVM: a virtual machine, by its own number or because it is one of
	// another platform. LicencePhysical: a machine that is none.
	LicenceVM       = "vm"
	LicencePhysical = "physical"
	// LicenceKey: a licence key that is plugged in, into USB or, on Windows, a
	// parallel port.
	LicenceKey = "key"
	// LicenceStays: something that the new VM has as well: its name or address,
	// the number of the volume C:, or nothing at all.
	LicenceStays = "stays"
	LicenceOther = "other"
	// LicenceActivation: of a Windows that activates others (LicenceKMS): its own
	// activation, which it can renew on another machine.
	LicenceActivation = "activation"
)

// LicenceKMS is the licence service of a Windows that activates others (activation.go).
const LicenceKMS = "KMS"

// FlexNetHosts reads what the licences of a FlexNet server are bound to: the
// SERVER lines of its licence file. Only such lines and the names of the makers'
// programs are looked at, never a line with a key. host is the machine's name:
// where three servers share a licence, the line that names it counts. ok: it is
// a licence file of a server.
func FlexNetHosts(text, host string) (hosts []LicenceHost, ok bool) {
	short := func(s string) string { s, _, _ = strings.Cut(strings.ToLower(s), "."); return s }
	var all, own [][]LicenceHost
	vendor := false
	for _, l := range strings.Split(text, "\n") {
		f := flexNetFields(l)
		if len(f) < 2 {
			continue
		}
		switch strings.ToUpper(f[0]) {
		case "VENDOR", "DAEMON":
			vendor = true
		case "SERVER":
			if len(f) < 3 {
				continue
			}
			var h []LicenceHost
			for _, id := range strings.Fields(f[2]) { // several in quotes: any of them will do
				h = append(h, licenceHost(id))
			}
			all = append(all, h)
			if short(f[1]) == short(host) || strings.EqualFold(f[1], "this_host") {
				own = append(own, h)
			}
		}
	}
	if !vendor || len(all) == 0 {
		return nil, false
	}
	if len(own) > 0 {
		all = own
	}
	for _, h := range all {
		for _, x := range h {
			seen := false
			for _, y := range hosts {
				seen = seen || x == y
			}
			if !seen {
				hosts = append(hosts, x)
			}
		}
	}
	return hosts, true
}

// flexNetFields: the words of a line; what stands in quotes is one.
func flexNetFields(l string) []string {
	var out []string
	for i, part := range strings.Split(strings.TrimRight(l, "\r"), `"`) {
		if i%2 == 1 {
			out = append(out, part)
		} else {
			out = append(out, strings.Fields(part)...)
		}
	}
	return out
}

func licenceHost(id string) LicenceHost {
	key, _, _ := strings.Cut(strings.ToUpper(id), "=")
	switch key {
	case "ANY", "DEMO", "ID", "HOSTNAME", "INTERNET", "USER", "DISPLAY", "DISK_SERIAL_NUM":
		return LicenceHost{Kind: LicenceStays}
	case "FLEXID":
		return LicenceHost{Kind: LicenceKey}
	case "VM_UUID":
		_, v, _ := strings.Cut(id, "=")
		return LicenceHost{Kind: LicenceVM, Value: uuidFrom(v)}
	}
	// Not LMB_: the machine that FlexNet's lmbind runs on can be another one, which stays.
	for p, kind := range map[string]string{"VMW_": LicenceVM, "HPV_": LicenceVM, "AMZN_": LicenceVM, "PHY_": LicencePhysical} {
		if strings.HasPrefix(key, p) {
			return LicenceHost{Kind: kind}
		}
	}
	if m := macForm(id); m != "" {
		return LicenceHost{Kind: LicenceMAC, Value: m}
	}
	return LicenceHost{Kind: LicenceOther}
}

// macForm: twelve hex digits, with or without signs between them, in the form
// of NIC.MAC; "" for anything else.
func macForm(s string) string {
	s = strings.ToLower(strings.NewReplacer(":", "", "-", "").Replace(s))
	if len(s) != 12 || strings.Trim(s, "0123456789abcdef") != "" {
		return ""
	}
	return s[:2] + ":" + s[2:4] + ":" + s[4:6] + ":" + s[6:8] + ":" + s[8:10] + ":" + s[10:]
}

// uuidFrom: 32 hex digits, with or without signs between them, as a UUID is written; ""
// for anything else.
func uuidFrom(s string) string {
	s = strings.ToLower(strings.NewReplacer("-", "", "{", "", "}", "").Replace(s))
	if len(s) != 32 {
		return ""
	}
	if s = s[:8] + "-" + s[8:12] + "-" + s[12:16] + "-" + s[16:20] + "-" + s[20:]; OtherUUID(s) == "" {
		return ""
	}
	return s
}

// LicenceFiles: the licence files and folders that the command line of FlexNet's
// lmgrd names behind -c. sep separates several: ":" on a Linux, ";" on a Windows.
func LicenceFiles(cmdline, sep string) []string {
	f := flexNetFields(cmdline)
	for i, w := range f {
		if w == "-c" && i+1 < len(f) {
			return splitFiles(f[i+1], sep)
		}
	}
	return nil
}

// splitFiles: the entries of such a list that are files. ("27000@server" is
// another machine.)
func splitFiles(list, sep string) []string {
	var out []string
	for _, p := range strings.Split(list, sep) {
		if p = strings.TrimSpace(p); p != "" && !strings.Contains(p, "@") {
			out = append(out, p)
		}
	}
	return out
}

// CleanLicences does the same as CleanHosts for GuestFacts.Licences.
func CleanLicences(l map[string]string) map[string]string {
	out := map[string]string{}
	for _, s := range sortedKeys(l) {
		if n := cleanName(l[s]); n != "" && cleanName(s) != "" && len(out) < 40 {
			out[cleanName(s)] = n
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// CleanHosts keeps what is known of a list that came from another machine.
func CleanHosts(l []LicenceHost) []LicenceHost {
	var out []LicenceHost
	for _, h := range l {
		switch h.Kind {
		case LicenceMAC:
			if h.Value = macForm(h.Value); h.Value == "" {
				continue
			}
		case LicenceVM:
			h.Value = uuidFrom(h.Value)
		case LicencePhysical, LicenceKey, LicenceStays, LicenceOther:
			h.Value = ""
		default:
			continue
		}
		if len(out) < 12 {
			out = append(out, h)
		}
	}
	sort.SliceStable(out, func(i, k int) bool { return out[i].Kind < out[k].Kind })
	return out
}
