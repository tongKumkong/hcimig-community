package inventory

import (
	"encoding/binary"
	"os"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

// winReg is a registry in memory: keys by their path in lower case.
type winReg map[string]*winKey

type winKey struct {
	keys    []string
	names   []string
	values  map[string][]byte
	written uint64
}

func (r winReg) at(path string) *winKey {
	low := strings.ToLower(path)
	if k := r[low]; k != nil {
		return k
	}
	k := &winKey{values: map[string][]byte{}}
	r[low] = k
	if i := strings.LastIndexByte(path, '\\'); i > 0 {
		up := r.at(path[:i])
		up.keys = append(up.keys, path[i+1:])
	}
	return k
}

func (r winReg) set(path, name string, v []byte) {
	k := r.at(path)
	k.names = append(k.names, name)
	k.values[strings.ToLower(name)] = v
}

func (r winReg) Keys(p string) []string {
	if k := r[strings.ToLower(p)]; k != nil {
		return k.keys
	}
	return nil
}

func (r winReg) Names(p string) []string {
	if k := r[strings.ToLower(p)]; k != nil {
		return k.names
	}
	return nil
}

func (r winReg) Value(p, n string) []byte {
	if k := r[strings.ToLower(p)]; k != nil {
		return k.values[strings.ToLower(n)]
	}
	return nil
}

func (r winReg) Written(p string) uint64 {
	if k := r[strings.ToLower(p)]; k != nil {
		return k.written
	}
	return 0
}

func sz(l ...string) []byte {
	var b []byte
	for _, c := range utf16.Encode([]rune(strings.Join(l, "\x00") + "\x00")) {
		b = binary.LittleEndian.AppendUint16(b, c)
	}
	return b
}
func dword(n uint32) []byte { return binary.LittleEndian.AppendUint32(nil, n) }
func when(n uint64) []byte  { return binary.LittleEndian.AppendUint64(nil, n) }

// devices puts the listing of a test into the registry: "[bus\device\instance]
// here", then what Windows noted of it. Without times: a Windows 7.
func (r winReg) devices(text string, times bool) winReg {
	const start = 5000
	key := ""
	if times {
		r.set(winEnum+`\ACPI_HAL\PNP0C08\0\Properties\`+propArrived, "", when(start))
	} else {
		r.at(winEnum + `\ACPI_HAL\PNP0C08\0`).written = start
	}
	for _, l := range strings.Split(text, "\n") {
		if strings.HasPrefix(l, "[") {
			inst, how, _ := strings.Cut(l[1:], "] ")
			key = winEnum + `\` + inst
			if r.at(key).written = start + 9; how == "old" {
				r.at(key).written = start - 900
			}
			if times {
				came, went := uint64(start+9), uint64(0)
				switch how {
				case "gone":
					went = came + 1
				case "old":
					came = start - 1
				case "again":
					went = came - 1
				}
				r.set(key+`\Properties\`+propArrived, "", when(came))
				if went > 0 {
					r.set(key+`\Properties\`+propRemoved, "", when(went))
				}
			}
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok || key == "" {
			continue
		}
		switch k {
		case "class":
			r.set(key, "ClassGUID", sz(v))
		case "service":
			r.set(key, "Service", sz(v))
		case "caps":
			n := uint32(0)
			for _, c := range v {
				n = n*10 + uint32(c-'0')
			}
			r.set(key, "Capabilities", dword(n))
		case "shown":
			r.set(key, "DeviceDesc", sz("@oem1.inf,%x%;"+v))
		case "friendly":
			r.set(key, "FriendlyName", sz(v))
		case "mfg":
			r.set(key, "Mfg", sz("@oem1.inf,%m%;"+v))
		case "name":
			r.set(key+`\Properties\`+propItsName, "", sz(v))
		case "hard":
			r.set(key, "HardwareID", sz(strings.Split(v, "|")...))
		case "compat":
			r.set(key, "CompatibleIDs", sz(strings.Split(v, "|")...))
		case "port":
			r.set(key+`\Device Parameters`, "PortName", sz(v))
		case "up":
			r.set(key+`\Properties\`+propParent, "", sz(v))
		}
	}
	return r
}

func TestWindowsPC(t *testing.T) {
	b, err := os.ReadFile("testdata/windows-pc.txt")
	if err != nil {
		t.Fatal(err)
	}
	r := winReg{}.devices(string(b), true)
	want := []Attached{{Kind: AttachedKey, Name: "Feitian (096e:0006)"}}
	if got := WindowsAttached(r, LastRun(r)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// The key was pulled out before Windows was shut down.
	r = winReg{}.devices(strings.Replace(string(b), `[USB\VID_096E&PID_0006\0] here`, `[USB\VID_096E&PID_0006\0] gone`, 1), true)
	if got := WindowsAttached(r, LastRun(r)); got != nil {
		t.Errorf("pulled out: %+v", got)
	}
	// A Windows 7 does not write when a device came, but it changes its key.
	r = winReg{}.devices(string(b), false)
	if got := WindowsAttached(r, LastRun(r)); !reflect.DeepEqual(got, want) {
		t.Errorf("Windows 7: %+v", got)
	}
	// In the machine that stands here the key is not plugged in any more.
	if got := WindowsAttached(r, StillHere(LastRun(r), map[string]bool{"usb 046d": true, "pci 8086": true, "pci 10de": true})); got != nil {
		t.Errorf("Windows 7, pulled out since: %+v", got)
	}
	// Nobody can tell when it started: nothing, rather than each device it ever saw.
	r[strings.ToLower(winEnum+`\ACPI_HAL\PNP0C08\0`)].written = 0
	if here := LastRun(r); here != nil {
		t.Errorf("without a start: %+v", here)
	}
	if got := WindowsAttached(r, nil); got != nil {
		t.Errorf("without a start: %+v", got)
	}
}

// A PC of a test bench with a Windows XP: a measuring card in a slot, a scale on
// an adapter, and what was unplugged years ago.
func TestWindowsXP(t *testing.T) {
	r := winReg{}.devices(`
[PCI\VEN_8086&DEV_2670&SUBSYS_00000000&REV_09\3&11583659&0&F8] here
class={4d36e97d-e325-11ce-bfc1-08002be10318}
service=isapnp
shown=Intel(R) LPC Interface Controller
compat=PCI\CC_0601
[PCI\VEN_10B5&DEV_9030&SUBSYS_00000000&REV_01\4&2e98101c&0&10F0] here
class={11112222-3333-4444-5555-666677778888}
service=acmedaq
shown=ACME DAQ-2000 multifunction board
mfg=ACME Instruments
compat=PCI\CC_1180
[PCI\VEN_10B5&DEV_9030&SUBSYS_00000000&REV_01\4&2e98101c&0&18F0] old
class={11112222-3333-4444-5555-666677778888}
service=acmedaq
shown=ACME DAQ-2000 multifunction board
mfg=ACME Instruments
compat=PCI\CC_1180
[USB\VID_0403&PID_6001\A6008ISP] here
class={36fc9e60-c465-11cf-8056-444553540000}
service=FTDIBUS
caps=20
shown=USB Serial Converter
mfg=FTDI
compat=USB\Class_ff&SubClass_ff&Prot_ff
[FTDIBUS\VID_0403+PID_6001+A6008ISPA\0000] here
class={4D36E978-E325-11CE-BFC1-08002BE10318}
friendly=USB Serial Port (COM5)
port=COM5
[USB\VID_0529&PID_0001\5&2890d699&0&1] old
class={36fc9e60-c465-11cf-8056-444553540000}
service=hardlock
caps=4
shown=HASP HL key
compat=USB\Class_ff&SubClass_00&Prot_00
[ACPI\PNP0501\1] here
class={4D36E978-E325-11CE-BFC1-08002BE10318}
friendly=Communications Port (COM1)
port=COM1
`, false)
	want := []Attached{
		{Kind: AttachedPort, Name: "COM5", On: "USB Serial Port"},
		{Kind: AttachedCard, Name: "ACME DAQ-2000 multifunction board"},
	}
	if got := WindowsAttached(r, LastRun(r)); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestDesktop(t *testing.T) {
	for _, c := range []struct {
		name, product, edition, suite string
		own, policy                   int // -1: not there
		want                          string
	}{
		{"a server", "ServerNT", "ServerStandard", "Terminal Server", 1, -1, ""},
		{"a PC as it is set up", "WinNT", "Professional", "Terminal Server", 1, -1, DesktopOff},
		{"allowed", "WinNT", "Professional", "Terminal Server", 0, -1, DesktopRemote},
		{"the domain allows it", "WinNT", "Enterprise", "Terminal Server", 1, 0, DesktopRemote},
		{"the domain forbids it", "WinNT", "Enterprise", "Terminal Server", 0, 1, DesktopOff},
		{"Windows 11 Home", "WinNT", "CoreSingleLanguage", "Terminal Server", 1, -1, DesktopNone},
		{"Windows XP Home", "WinNT", "", "Personal", 1, -1, DesktopNone},
		{"no word of it", "WinNT", "", "", -1, -1, DesktopOff},
	} {
		r := winReg{}
		r.set(winCtl+`\ProductOptions`, "ProductType", sz(c.product))
		r.set(winCtl+`\ProductOptions`, "ProductSuite", sz(c.suite))
		r.set(`SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "EditionID", sz(c.edition))
		if c.own >= 0 {
			r.set(winCtl+`\Terminal Server`, "fDenyTSConnections", dword(uint32(c.own)))
		}
		if c.policy >= 0 {
			r.set(`SOFTWARE\Policies\Microsoft\Windows NT\Terminal Services`, "fDenyTSConnections", dword(uint32(c.policy)))
		}
		if got := DesktopOf(r); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestWindowsAttached(t *testing.T) {
	const usb, ports, reader, media = "{36fc9e60-c465-11cf-8056-444553540000}", "{4D36E978-E325-11CE-BFC1-08002BE10318}", "{50dd5230-ba8a-11d1-bf5d-0000f805f530}", "{4d36e97d-e325-11ce-bfc1-08002be10318}"
	r := winReg{}.devices(`
[ACPI\PNP0501\1] here
class=`+ports+`
friendly=Communications Port (COM1)
port=COM1
[USB\VID_0529&PID_0001\1] here
class=`+usb+`
service=aksusb
caps=132
shown=Sentinel HL Key
mfg=SafeNet Inc.
compat=USB\Class_FF&SubClass_00&Prot_00|USB\Class_FF
[USB\VID_067B&PID_2303\1] here
class=`+ports+`
service=Ser2pl
caps=132
friendly=Prolific USB-to-Serial Comm Port (COM3)
mfg=Prolific
compat=USB\Class_FF&SubClass_00&Prot_00
port=COM3
[USB\VID_0403&PID_6001\A1] here
class=`+usb+`
service=FTDIBUS
caps=132
shown=USB Serial Converter
mfg=FTDI
compat=USB\Class_FF&SubClass_FF&Prot_FF
[FTDIBUS\VID_0403+PID_6001+A1A\0000] here
class=`+ports+`
friendly=USB Serial Port (COM12)
port=COM12
up=USB\VID_0403&PID_6001\A1
[VSBC9\DEVICES\0000] here
class=`+ports+`
friendly=ELTIMA Virtual Serial Port (COM20)
port=COM20
up=ROOT\VSBC9\0000
[USB\VID_076B&PID_3021\1] again
class=`+reader+`
service=WUDFRd
caps=148
shown=Microsoft Usbccid Smartcard Reader (WUDF)
mfg=Microsoft
name=Smart Card Reader USB
compat=USB\Class_0b&SubClass_00&Prot_00
[USB\VID_0A5C&PID_5804\1] here
class={12345678-1111-2222-3333-444455556666}
service=ush
caps=0
shown=A reader inside
compat=USB\Class_0b&SubClass_00&Prot_00
[USB\VID_1E10&PID_4000\1] here
class={12345678-1111-2222-3333-444455556666}
service=acmecam
caps=132
shown=Acme inspection camera
mfg=Acme Vision
compat=USB\Class_FF&SubClass_FF&Prot_FF
[PCI\VEN_1393&DEV_1080&SUBSYS_00000000&REV_01\1] here
class={50906cb8-ba12-11d1-bf5d-0000f805f530}
service=mxmport
shown=MOXA CP-118U series (PCI Bus)
mfg=MOXA Inc.
compat=PCI\CC_0700
[MXPORT\COM\1] here
class=`+ports+`
friendly=MOXA Communication Port 1 (COM30)
port=COM30
up=PCI\VEN_1393&DEV_1080&SUBSYS_00000000&REV_01\1
[PCI\VEN_110A&DEV_4035&SUBSYS_00000000&REV_01\1] here
class={99999999-1111-2222-3333-444455556666}
service=cp5611
shown=CP5611 A2
mfg=SIEMENS AG
compat=PCI\CC_0280
[PCI\VEN_8086&DEV_A13D&SUBSYS_00000000&REV_31\1] here
class=`+ports+`
service=Serial
friendly=Intel(R) Active Management Technology - SOL (COM4)
port=COM4
compat=PCI\CC_0700
[PCI\VEN_1734&DEV_1228&SUBSYS_00000000&REV_31\1] here
class=`+media+`
shown=A part of a management controller
compat=PCI\CC_0B40
[HID\VID_051D&PID_0002\1] here
hard=HID\VID_051D&PID_0002&REV_0090|HID\VID_051D&PID_0002|HID\VID_051D&UP:0084_U:0004|HID_DEVICE_UP:0084_U:0004|HID_DEVICE
[USB\VID_051D&PID_0002\1] here
class={745a17a0-74d3-11d0-b6fe-00a0c90f57da}
service=HidUsb
caps=132
shown=USB Input Device
mfg=(Standard system devices)
name=Smart-UPS 1500
compat=USB\Class_03&SubClass_00&Prot_00
[SCSI\Sequential&Ven_HP&Prod_Ultrium_6-SCSI\1] here
class={6d807884-7d21-11cf-801c-08002be10318}
up=PCI\VEN_1000&DEV_0072&SUBSYS_00000000&REV_03\1
[SCSI\Sequential&Ven_ACME&Prod_VTL\1] here
class={6d807884-7d21-11cf-801c-08002be10318}
up=ROOT\ISCSIPRT\0000
`, true)
	printer := func(name, port string, attr uint32) {
		k := winCtl + `\Print\Printers\` + name
		r.set(k, "Port", sz(port))
		r.set(k, "Attributes", dword(attr))
	}
	printer("Forms", "LPT1:", 0x48)
	printer("Office laser", "USB001", 0x848)
	printer("Mine", "USB002", 0x840)
	printer("Second floor", "IP_192.0.2.30", 0x48)
	printer("PDF", "PORTPROMPT:", 0x48)
	svc := func(name, shown, image string, start uint32) {
		r.set(winSvc+`\`+name, "ImagePath", sz(image))
		r.set(winSvc+`\`+name, "DisplayName", sz(shown))
		r.set(winSvc+`\`+name, "Start", dword(start))
	}
	svc("Acme License Manager", "Acme License Manager", `"C:\Acme\lmgrd.exe"`, 2)
	svc("OldLicensing", "Old Licensing", `C:\Old\oldlic.exe`, 4)
	svc("SolidWorks Licensing Service", "SolidWorks Licensing Service", `C:\sw\SolidWorksLicensing.exe`, 3)
	svc("Spooler", "Print Spooler", `%SystemRoot%\System32\spoolsv.exe`, 2)
	r.set(`SOFTWARE\WOW6432Node\FLEXlm License Manager\Acme License Manager`, "License", sz(`C:\Acme\acme.lic;27000@lic02`))
	r.set(`SOFTWARE\WOW6432Node\FLEXlm License Manager\Acme License Manager`, "LMGRD_LOG_FILE", sz(`C:\Acme\lm.log`))

	attached := WindowsAttached(r, LastRun(r))
	if want := []Attached{
		{Kind: AttachedKey, Name: "Sentinel HL Key (SafeNet Inc)"},
		{Kind: AttachedUSB, Name: "Acme inspection camera"},
		{Kind: AttachedUSB, Name: "Smart Card Reader USB"},
		{Kind: AttachedPort, Name: "COM3", On: "Prolific USB-to-Serial Comm Port"},
		{Kind: AttachedPort, Name: "COM12", On: "USB Serial Port"},
		{Kind: AttachedPort, Name: "COM30", On: "MOXA Communication Port 1"},
		{Kind: AttachedCard, Name: "CP5611 A2 (SIEMENS AG)"},
		{Kind: AttachedTape, Name: "HP Ultrium 6-SCSI"},
		{Kind: AttachedPrinter, Name: "Forms", On: "LPT1"},
		{Kind: AttachedPrinter, Name: "Office laser", On: "USB"},
		{Kind: AttachedUPS, Name: "Smart-UPS 1500"},
	}; !reflect.DeepEqual(attached, want) {
		t.Errorf("attached:\n got %+v\nwant %+v", attached, want)
	}
	licences, files := WindowsLicences(r)
	if want := map[string]string{"Acme License Manager": "FlexNet", "SolidWorks Licensing Service": "SolidWorks Licensing Service"}; !reflect.DeepEqual(licences, want) {
		t.Errorf("licences %v", licences)
	}
	if want := []string{`C:\Acme\acme.lic`, `C:\Acme\lm.log`}; !reflect.DeepEqual(files, want) {
		t.Errorf("licence files %q", files)
	}
	// The shared printers are told where nobody knows which devices are there.
	if got := WindowsAttached(r, nil); len(got) != 2 {
		t.Errorf("without knowing which devices are there: %+v", got)
	}
}

// Windows says itself what a driver is for: Microsoft gives every one that stands between
// programs and files its group.
func TestProgramsThatGuardFiles(t *testing.T) {
	reg := func(product string) winReg {
		r := winReg{}
		r.set(winCtl+`\ProductOptions`, "ProductType", sz(product))
		for _, d := range []struct {
			name, group, shown string
			start              byte
		}{
			{"exguard", "FSFilter Encryption", "Example File Guard", 0}, {"exlock", "fsfilter security enhancer", "@oem7.inf,%Desc%;Example Lock", 1},
			{"explain", "FSFilter Encryption", `@%SystemRoot%\system32\drivers\explain.sys,-100`, 2}, {"exbare", "FSFilter Security Enhancer", "", 3},
			{"exoff", "FSFilter Encryption", "Example Switched Off", 4},
			{"FileCrypt", "FSFilter Encryption", `@%systemroot%\system32\drivers\filecrypt.sys,-100`, 1}, // Windows' own
			{"aksdf", "FSFilter Encryption", "aksdf", 2},                                                 // of a licence key
			{"exscan", "FSFilter Anti-Virus", "Example Scanner", 0}, {"Spooler", "SpoolerGroup", "Print Spooler", 2}} {
			r.set(winSvc+`\`+d.name, "Group", sz(d.group))
			r.set(winSvc+`\`+d.name, "Start", []byte{d.start, 0, 0, 0})
			if d.shown != "" {
				r.set(winSvc+`\`+d.name, "DisplayName", sz(d.shown))
			}
		}
		r.set(winSvc+`\exsettings`, "Group", sz("FSFilter Encryption")) // no Start: no service
		return r
	}
	locks := []Attached{{Kind: AttachedControl, Name: "Example Lock", On: "exlock"}, {Kind: AttachedControl, Name: "exbare"}}
	if got, want := WindowsAttached(reg("ServerNT"), nil), append([]Attached{{Kind: AttachedCrypt, Name: "Example File Guard", On: "exguard"}, {Kind: AttachedCrypt, Name: "explain"}}, locks...); !reflect.DeepEqual(got, want) {
		t.Errorf("a server: %+v", got)
	}
	// On PCs the driver comes with many a security suite, whether it encrypts or not.
	if got := WindowsAttached(reg("WinNT"), nil); !reflect.DeepEqual(got, locks) {
		t.Errorf("a PC: %+v", got)
	}
}
