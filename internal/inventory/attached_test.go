package inventory

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// readListing reads recorded listings: "== machine", then a line for each
// device: the bus, its numbers, its class codes, its driver and its name. The
// machine is a laptop when its name says so: all that is not known to be in a
// socket is built in there.
func readListing(t *testing.T, file string) (names []string, machines map[string][]Device) {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	machines = map[string][]Device{}
	name := ""
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "== ") {
			name = l[3:]
			names = append(names, name)
			continue
		}
		f := strings.SplitN(l, " ", 5)
		if len(f) < 4 || strings.HasPrefix(l, "#") {
			continue
		}
		d := Device{Bus: f[0], ID: f[1], Fixed: strings.Contains(name, "laptop")}
		if f[2] != "-" {
			d.Class = strings.Split(f[2], ",")
		}
		if f[3] != "-" {
			d.Driver = f[3]
		}
		if len(f) == 5 {
			d.Name = f[4]
			if maker, n, ok := strings.Cut(f[4], " / "); ok {
				d.Maker, d.Name = maker, n
			}
		}
		machines[name] = append(machines[name], d)
	}
	return names, machines
}

// Servers of nine makers with the keyboards, hubs, disks and network cards of
// their management controllers, office PCs and laptops: not one line.
func TestOrdinaryMachinesHaveNothingAttached(t *testing.T) {
	names, machines := readListing(t, "testdata/ordinary-machines.txt")
	if len(names) < 30 {
		t.Fatalf("%d machines read", len(names))
	}
	for _, n := range names {
		if len(machines[n]) == 0 {
			t.Errorf("%s: no device read", n)
		}
		if got := Attach(machines[n]); got != nil {
			t.Errorf("%s: %+v", n, got)
		}
	}
	// What hypervisors show their VMs.
	for _, d := range []Device{
		{Bus: "usb", ID: "0e0f:0003", Name: "VMware Virtual USB Mouse", Class: []string{"030000"}, Uses: []string{"0001:0002"}},
		{Bus: "usb", ID: "0e0f:0004", Name: "Virtual USB CCID", Class: []string{"0b0000"}},
		{Bus: "usb", ID: "0627:0001", Maker: "QEMU", Name: "QEMU USB Tablet", Class: []string{"030000"}, Uses: []string{"0001:0002"}, By: "Xorg"},
		{Bus: "usb", ID: "08e6:4433", Name: "QEMU USB CCID", Class: []string{"0b0000"}},
		{Bus: "pci", ID: "15ad:0740", Class: []string{"0880"}, Driver: "vmw_vmci", Own: true},
		{Bus: "pci", ID: "1af4:1003", Class: []string{"0780"}, Driver: "virtio-pci"},
		{Bus: ""}, // a serial port that nobody has open
	} {
		if got := Attach([]Device{d}); got != nil {
			t.Errorf("%s %s: %+v", d.ID, d.Name, got)
		}
	}
}

func TestAttach(t *testing.T) {
	com3 := []Attached{{Kind: AttachedPort, Name: "COM3", On: "Prolific USB-to-Serial Comm Port"}}
	for _, c := range []struct {
		why  string
		d    Device
		want []Attached
	}{
		{"a licence key, as it calls itself", Device{Bus: "usb", ID: "0529:0001", Maker: "SafeNet Inc.", Name: "Sentinel HL", Class: []string{"ff0000"}},
			[]Attached{{Kind: AttachedKey, Name: "Sentinel HL (SafeNet Inc)"}}},
		{"one that says nothing of itself", Device{Bus: "usb", ID: "0529:0001", Class: []string{"ff0000"}},
			[]Attached{{Kind: AttachedKey, Name: "Aladdin, now Thales (0529:0001)"}}},
		{"one that calls itself a HID device, in a socket inside the server", Device{Bus: "usb", ID: "096e:0201", Maker: "OEM", Name: "USB DONGLE", Class: []string{"030000"}, Uses: []string{"ffa0:00a2"}, Fixed: true},
			[]Attached{{Kind: AttachedKey, Name: "Feitian (096e:0201)"}}},
		{"one that shows a small disk", Device{Bus: "usb", ID: "064f:03e9", Maker: "WIBU-SYSTEMS AG", Name: "CodeMeter-Stick", Class: []string{"080650"}, Made: []string{"block"}},
			[]Attached{{Kind: AttachedKey, Name: "CodeMeter-Stick (WIBU-SYSTEMS AG)"}}},
		{"a token of a maker of keys", Device{Bus: "usb", ID: "0a89:0030", Maker: "Aktiv", Name: "Rutoken ECP", Class: []string{"0b0000"}},
			[]Attached{{Kind: AttachedUSB, Name: "Rutoken ECP (Aktiv)"}}},
		{"a card reader", Device{Bus: "usb", ID: "076b:3021", Maker: "OMNIKEY AG", Name: "Smart Card Reader USB", Class: []string{"0b0000"}, By: "pcscd"},
			[]Attached{{Kind: AttachedUSB, Name: "Smart Card Reader USB (OMNIKEY AG)", By: "pcscd"}}},
		{"the card reader of a laptop", Device{Bus: "usb", ID: "0a5c:5804", Name: "5880", Class: []string{"fe0000", "0b0000", "ff0000"}, Fixed: true}, nil},
		{"a keyboard with a slot for a card", Device{Bus: "usb", ID: "413c:2101", Class: []string{"030101", "0b0000"}}, nil},
		{"a UPS", Device{Bus: "usb", ID: "051d:0002", Maker: "American Power Conversion", Name: "Smart-UPS 2200 RM XL FW:690.16.D USB FW:7.3", Class: []string{"030000"}, Uses: []string{"0084:0004"}},
			[]Attached{{Kind: AttachedUPS, Name: "Smart-UPS 2200 RM XL FW:690.16.D USB FW:7.3 (American Power Conversion)"}}},
		{"the lights of a PC", Device{Bus: "usb", ID: "0b05:18f3", Name: "AURA LED Controller", Class: []string{"ffffff", "030000"}, Uses: []string{"ff72:00a1"}}, nil},
		{"a radio stick that calls itself a dongle, unused", Device{Bus: "usb", ID: "10c4:ea60", Name: "Sonoff Zigbee 3.0 USB Dongle Plus", Class: []string{"ff0000"}, Made: []string{"tty"}}, nil},
		{"a serial adapter in use", Device{Bus: "usb", ID: "067b:2303", Class: []string{"ff0000"}, Made: []string{"tty"}, Ports: com3}, com3},
		{"a WLAN stick", Device{Bus: "usb", ID: "148f:7601", Class: []string{"ffffff"}, Made: []string{"net"}, By: "wpa_supplicant"}, nil},
		{"a device that only its program knows, in use", Device{Bus: "usb", ID: "1234:5678", Maker: "Example Scales", Name: "Bench scale", Class: []string{"ff0000"}, By: "weighd"},
			[]Attached{{Kind: AttachedUSB, Name: "Bench scale (Example Scales)", By: "weighd"}}},
		{"the same, unused", Device{Bus: "usb", ID: "2a35:5678", Name: "Bench scale", Class: []string{"ff0000"}}, nil},
		{"an instrument, by its class", Device{Bus: "usb", ID: "0957:1755", Maker: "Agilent", Name: "Oscilloscope", Class: []string{"fe0301"}},
			[]Attached{{Kind: AttachedUSB, Name: "Oscilloscope (Agilent)"}}},
		{"a printer (its queue is told, not the device)", Device{Bus: "usb", ID: "04b8:0844", Maker: "EPSON", Name: "USB2.0 MFP(Hi-Speed)", Class: []string{"ffffff", "070102", "080650"}, Made: []string{"block"}},
			nil},
		{"a phone", Device{Bus: "usb", ID: "18d1:4ee2", Class: []string{"060101", "ff4201"}, By: "adb"}, nil},
		{"a frame grabber", Device{Bus: "pci", ID: "1805:0812", Maker: "Euresys S.A.", Name: "Coaxlink Quad", Class: []string{"1180"}, Driver: "coaxlink"},
			[]Attached{{Kind: AttachedCard, Name: "Coaxlink Quad (Euresys S.A)"}}},
		{"the same without a driver", Device{Bus: "pci", ID: "1805:0812", Class: []string{"1180"}}, nil},
		{"a function of a management controller that has a driver", Device{Bus: "pci", ID: "1a8f:2000", Class: []string{"1180"}, Driver: "bmc_mdrv"}, nil},
		{"serial over LAN", Device{Bus: "pci", ID: "8086:a13d", Class: []string{"0700"}, Driver: "serial"}, nil},
		{"a card for computing", Device{Bus: "pci", ID: "10de:1eb8", Name: "NVIDIA Tesla T4", Maker: "NVIDIA", Class: []string{"0302"}, Driver: "nvidia"},
			[]Attached{{Kind: AttachedCard, Name: "NVIDIA Tesla T4"}}},
		{"the second graphics chip of a laptop", Device{Bus: "pci", ID: "10de:1c8c", Class: []string{"0302"}, Driver: "nvidia", Fixed: true}, nil},
		{"a graphics card with a screen", Device{Bus: "pci", ID: "10de:1c8c", Class: []string{"0300"}, Driver: "nvidia"}, nil},
		{"a card that is held for a virtual machine", Device{Bus: "pci", ID: "10de:1eb8", Class: []string{"0302"}, Driver: "vfio-pci"}, nil},
		{"a card with a class of its maker's own", Device{Bus: "pci", ID: "110a:4035", Name: "CP5611 A2", Class: []string{"0280"}, Driver: "cp5611", Own: true},
			[]Attached{{Kind: AttachedCard, Name: "CP5611 A2"}}},
		{"a serial port of the main board in use", Device{Ports: []Attached{{Kind: AttachedPort, Name: "ttyS1", By: "labif"}}},
			[]Attached{{Kind: AttachedPort, Name: "ttyS1", By: "labif"}}},
	} {
		if got := Attach([]Device{c.d}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.why, got, c.want)
		}
	}
}

// What a list from another machine holds is put in order and cut to size, and a
// name cannot end the sentence it stands in.
func TestCleanAttached(t *testing.T) {
	got := CleanAttached([]Attached{
		{Kind: AttachedPort, Name: "COM12"},
		{Kind: "rocket", Name: "x"},
		{Kind: AttachedPort, Name: "COM3", On: "Prolific Technology Inc. USB; Serial\x00", By: "labif.exe"},
		{Kind: AttachedKey, Name: "Acme Co. Key: v2 \"x\" (Acme; Co.)"},
		{Kind: AttachedKey, Name: " \u0000 "},
		{Kind: AttachedKey, Name: strings.Repeat("a", 200)},
		{Kind: AttachedKey, Name: "b . c " + strings.Repeat("d", 54) + ".e"},
	})
	want := []Attached{
		{Kind: AttachedKey, Name: "Acme Co Key v2 x (Acme, Co)"},
		{Kind: AttachedKey, Name: strings.Repeat("a", 60)},
		{Kind: AttachedKey, Name: "b c " + strings.Repeat("d", 54) + ".e"},
		{Kind: AttachedPort, Name: "COM3", On: "Prolific Technology Inc USB, Serial", By: "labif.exe"},
		{Kind: AttachedPort, Name: "COM12"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if again := CleanAttached(got); !reflect.DeepEqual(again, want) {
		t.Errorf("cleaned twice: %+v", again)
	}
	many := make([]Attached, 100)
	for i := range many {
		many[i] = Attached{Kind: AttachedPort, Name: "ttyD" + strings.Repeat("1", i%50+1)}
	}
	if n := len(CleanAttached(many)); n != maxAttached {
		t.Errorf("%d of 100 kept", n)
	}
}

// Two readers of one machine call one thing by two names: the second one is asked
// for what the first has none of.
func TestMoreAttached(t *testing.T) {
	disk := []Attached{{Kind: AttachedKey, Name: "Sentinel HL Key"}, {Kind: AttachedPrinter, Name: "Forms", On: "USB"}}
	here := []Attached{{Kind: AttachedCard, Name: "Tesla T4"}, {Kind: AttachedKey, Name: "HASP 2.17"}}
	want := []Attached{disk[0], here[0], disk[1]}
	if got := MoreAttached(disk, here); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if got := MoreAttached(nil, here); len(got) != 2 {
		t.Errorf("no list yet: %+v", got)
	}
	if disk[1].Kind != AttachedPrinter || len(disk) != 2 {
		t.Errorf("the first list was changed: %+v", disk)
	}
}

func TestCupsPrinters(t *testing.T) {
	const conf = `# Printer configuration file for CUPS
<DefaultPrinter Office>
Info A printer
DeviceURI ipp://192.0.2.30/ipp/print
</DefaultPrinter>
<Printer Labels>
DeviceURI usb://Zebra/ZD420?serial=1
</Printer>
<Printer Forms>
DeviceURI parallel:/dev/lp0
</Printer>
<Printer Till>
DeviceURI serial:/dev/ttyS0?baud=9600
</Printer>
<Printer Laser>
DeviceURI hp:/usb/HP_LaserJet?serial=2
</Printer>
<Printer Queue>
DeviceURI socket://192.0.2.31
</Printer>
`
	want := []Attached{{Kind: "printer", Name: "Labels", On: "USB"}, {Kind: "printer", Name: "Forms", On: "parallel port"}, {Kind: "printer", Name: "Till", On: "serial port"}, {Kind: "printer", Name: "Laser", On: "USB"}}
	if got := CupsPrinters(conf); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestAttachedNames(t *testing.T) {
	l := []Attached{
		{Kind: AttachedKey, Name: "Sentinel HL (SafeNet Inc.)"}, {Kind: AttachedKey, Name: "Sentinel HL (SafeNet Inc.)"},
		{Kind: AttachedPort, Name: "COM3", By: "labif.exe"}, {Kind: AttachedPort, Name: "ttyUSB0", On: "USB2.0-Serial", By: "scale"},
		{Kind: AttachedPrinter, Name: "Forms", On: "LPT1", By: "spoolsv"}, {Kind: AttachedUSB, Name: "ACR122U", By: "pcscd"},
	}
	if got, want := AttachedNames(l), "2 x Sentinel HL (SafeNet Inc.), COM3 (labif.exe), ttyUSB0 (USB2.0-Serial, scale), Forms (LPT1), ACR122U"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	var many []Attached
	for i := 1; i <= 24; i++ {
		many = append(many, Attached{Kind: AttachedPort, Name: fmt.Sprintf("COM%d", i)})
	}
	if got := AttachedNames(many); !strings.HasSuffix(got, "COM7, COM8, 16 more") {
		t.Errorf("a telephone system: %q", got)
	}
	if got := AttachedNames(nil); got != "" {
		t.Errorf("nothing: %q", got)
	}
}
