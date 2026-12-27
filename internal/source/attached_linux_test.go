package source

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hcimig/internal/inventory"
)

// layOut puts files into a folder: "path = content", "path -> where a link leads",
// "path/" a folder. "\t" stands for a tab in a content, "\0" for a zero.
func layOut(t *testing.T, root, text string) {
	t.Helper()
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		p, content, file := strings.Cut(l, " = ")
		p, to, link := strings.Cut(p, " -> ")
		full := filepath.Join(root, p)
		dir := filepath.Dir(full)
		if strings.HasSuffix(p, "/") {
			dir = full
		}
		err := os.MkdirAll(dir, 0o755)
		switch {
		case err != nil:
		case link:
			err = os.Symlink(to, full)
		case file:
			err = os.WriteFile(full, []byte(strings.NewReplacer(`\t`, "\t", `\0`, "\x00", `\n`, "\n").Replace(content)), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A rack server as it comes: its management controller shows a keyboard, a mouse, a
// CD drive and a network card on USB, and its first serial port is a console.
const rackServer = `
sys/class/dmi/id/chassis_type = 23
sys/class/tty/console/active = tty0
sys/bus/usb/devices/usb1 -> ../../../devices/pci0000:00/0000:00:14.0/usb1
sys/devices/pci0000:00/0000:00:14.0/usb1/idVendor = 1d6b
sys/bus/usb/devices/1-14 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-14
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/idVendor = 413c
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/idProduct = a001
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14:1.0/bInterfaceClass = 09
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14:1.0/bInterfaceSubClass = 00
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14:1.0/bInterfaceProtocol = 00
sys/bus/usb/devices/1-14:1.0 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14:1.0
sys/bus/usb/devices/1-14.1 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/idVendor = 0624
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/idProduct = 0249
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/product = Keyboard/Mouse Function
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/1-14.1:1.0/bInterfaceClass = 03
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/1-14.1:1.0/bInterfaceSubClass = 01
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/1-14.1:1.0/bInterfaceProtocol = 01
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/1-14.1:1.0/0003:0624:0249.0001/hidraw/hidraw0/
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.1/1-14.1:1.0/0003:0624:0249.0001/input/input1/
sys/bus/usb/devices/1-14.2 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/idVendor = 413c
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/idProduct = a102
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/product = iDRAC Virtual NIC USB Device
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/1-14.2:1.0/bInterfaceClass = 02
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/1-14.2:1.0/bInterfaceSubClass = 06
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/1-14.2:1.0/bInterfaceProtocol = 00
sys/devices/pci0000:00/0000:00:14.0/usb1/1-14/1-14.2/1-14.2:1.0/net/idrac/
sys/bus/pci/devices/0000:00:14.0 -> ../../../devices/pci0000:00/0000:00:14.0
sys/devices/pci0000:00/0000:00:14.0/class = 0x0c0330
sys/devices/pci0000:00/0000:00:14.0/vendor = 0x8086
sys/devices/pci0000:00/0000:00:14.0/device = 0xa12f
sys/devices/pci0000:00/0000:00:14.0/driver -> ../../../bus/pci/drivers/xhci_hcd
sys/bus/pci/devices/0000:01:00.0 -> ../../../devices/pci0000:00/0000:00:1c.0/0000:01:00.0
sys/devices/pci0000:00/0000:00:1c.0/0000:01:00.0/class = 0x020000
sys/devices/pci0000:00/0000:00:1c.0/0000:01:00.0/vendor = 0x14e4
sys/devices/pci0000:00/0000:00:1c.0/0000:01:00.0/device = 0x165f
sys/devices/pci0000:00/0000:00:1c.0/0000:01:00.0/driver -> ../../../../bus/pci/drivers/tg3
sys/devices/pci0000:00/0000:00:1c.0/0000:01:00.0/net/eno1/
proc/1/comm = systemd
proc/1/fd/0 -> /dev/null
proc/800/comm = agetty
proc/800/fd/0 -> /dev/ttyS0
proc/900/comm = sshd
proc/900/fd/3 -> socket:[1234]
proc/900/fd/4 -> /dev/pts/0
`

// What people plug into one: an adapter with a serial line, a licence key, a card
// reader, a UPS, a card with many ports, one that computes, a telephone card.
const pluggedIn = `
sys/bus/usb/devices/1-1 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-1
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/idVendor = 0403
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/idProduct = 6001
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/product = FT232R USB UART
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/manufacturer = FTDI
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/removable = removable
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/1-1:1.0/bInterfaceClass = ff
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/1-1:1.0/bInterfaceSubClass = ff
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/1-1:1.0/bInterfaceProtocol = ff
sys/devices/pci0000:00/0000:00:14.0/usb1/1-1/1-1:1.0/ttyUSB0/tty/ttyUSB0/
sys/bus/usb/devices/1-2 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-2
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/idVendor = 0529
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/idProduct = 0001
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/product = HASP HL 3.25
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/manufacturer = AKS
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/removable = fixed
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/bInterfaceClass = ff
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/bInterfaceSubClass = 00
sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/bInterfaceProtocol = 00
sys/bus/usb/devices/1-3 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-3
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/idVendor = 051d
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/idProduct = 0002
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/product = Smart-UPS 1500
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/bInterfaceClass = 03
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/bInterfaceSubClass = 00
sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/bInterfaceProtocol = 00
sys/bus/usb/devices/1-4 -> ../../../devices/pci0000:00/0000:00:14.0/usb1/1-4
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/idVendor = 1234
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/idProduct = 0007
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/busnum = 1
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/devnum = 9
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/product = ACME spectrometer
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/1-4:1.0/bInterfaceClass = ff
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/1-4:1.0/bInterfaceSubClass = 00
sys/devices/pci0000:00/0000:00:14.0/usb1/1-4/1-4:1.0/bInterfaceProtocol = 00
sys/bus/usb/devices/2-1 -> ../../../devices/platform/vhci_hcd.0/usb2/2-1
sys/devices/platform/vhci_hcd.0/usb2/2-1/idVendor = 0529
sys/devices/platform/vhci_hcd.0/usb2/2-1/idProduct = 0001
sys/devices/platform/vhci_hcd.0/usb2/2-1/product = A key that comes over the network
sys/bus/pci/devices/0000:03:00.0 -> ../../../devices/pci0000:00/0000:00:1d.0/0000:03:00.0
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/class = 0x070200
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/vendor = 0x1393
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/device = 0x1080
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/driver -> ../../../../bus/pci/drivers/mxser
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/tty/ttyMI0/
sys/devices/pci0000:00/0000:00:1d.0/0000:03:00.0/tty/ttyMI1/
sys/bus/pci/devices/0000:04:00.0 -> ../../../devices/pci0000:00/0000:00:1e.0/0000:04:00.0
sys/devices/pci0000:00/0000:00:1e.0/0000:04:00.0/class = 0x030200
sys/devices/pci0000:00/0000:00:1e.0/0000:04:00.0/vendor = 0x10de
sys/devices/pci0000:00/0000:00:1e.0/0000:04:00.0/device = 0x1eb8
sys/devices/pci0000:00/0000:00:1e.0/0000:04:00.0/driver -> ../../../../bus/pci/drivers/nvidia
sys/bus/pci/devices/0000:05:00.0 -> ../../../devices/pci0000:00/0000:00:1f.0/0000:05:00.0
sys/devices/pci0000:00/0000:00:1f.0/0000:05:00.0/class = 0x030000
sys/devices/pci0000:00/0000:00:1f.0/0000:05:00.0/vendor = 0x10de
sys/devices/pci0000:00/0000:00:1f.0/0000:05:00.0/device = 0x2684
sys/devices/pci0000:00/0000:00:1f.0/0000:05:00.0/driver -> ../../../../bus/pci/drivers/nvidia
sys/bus/pci/devices/0000:06:00.0 -> ../../../devices/pci0000:00/0000:00:1f.1/0000:06:00.0
sys/devices/pci0000:00/0000:00:1f.1/0000:06:00.0/class = 0x020000
sys/devices/pci0000:00/0000:00:1f.1/0000:06:00.0/vendor = 0xd161
sys/devices/pci0000:00/0000:00:1f.1/0000:06:00.0/device = 0x0205
sys/devices/pci0000:00/0000:00:1f.1/0000:06:00.0/driver -> ../../../../bus/pci/drivers/wct4xxp
sys/bus/pci/drivers/wct4xxp/module -> ../../../../module/wct4xxp
sys/module/wct4xxp/taint = OE
sys/bus/scsi/devices/5:0:3:0 -> ../../../devices/pci0000:00/0000:00:02.0/host5/target5:0:3/5:0:3:0
sys/devices/pci0000:00/0000:00:02.0/host5/target5:0:3/5:0:3:0/type = 1
sys/devices/pci0000:00/0000:00:02.0/host5/target5:0:3/5:0:3:0/vendor = HP
sys/devices/pci0000:00/0000:00:02.0/host5/target5:0:3/5:0:3:0/model = Ultrium 6-SCSI
sys/bus/scsi/devices/9:0:0:0 -> ../../../devices/platform/host9/session1/9:0:0:0
sys/devices/platform/host9/session1/9:0:0:0/type = 1
sys/devices/platform/host9/session1/9:0:0:0/vendor = OVER
sys/devices/platform/host9/session1/9:0:0:0/model = THE-NETWORK
run/udev/data/+pci:0000:06:00.0 = E:ID_VENDOR_FROM_DATABASE=Digium, Inc.\nE:ID_MODEL_FROM_DATABASE=Wildcard TE205P/TE207P dual-span T1/E1/J1 card
usr/share/hwdata/pci.ids = # list\n10de  NVIDIA Corporation\n\t1eb8  TU104GL [Tesla T4]\n\t\t10de 12a2  a subsystem\n\t2684  AD102 [GeForce RTX 4090]\n1393  Moxa Technologies Co Ltd\n\t1080  CP-118U (8-port RS-232/422/485 Smart Universal PCI)\nC 00  Unclassified device
etc/cups/printers.conf = # Printer configuration\n<Printer Forms>\nDeviceURI parallel:/dev/lp0\n</Printer>\n<DefaultPrinter Office>\nDeviceURI ipp://192.0.2.30/ipp/print\n</DefaultPrinter>
proc/950/comm = labif
proc/950/fd/7 -> /dev/ttyUSB0
proc/950/fd/8 -> /dev/ttyS1
proc/950/fd/9 -> /dev/ttyMI1
proc/951/comm = spectro
proc/951/fd/4 -> /dev/bus/usb/001/009
proc/952/comm = python3
proc/952/fd/5 -> /dev/nvidia-uvm
proc/953/comm = fwupd
proc/953/fd/5 -> /dev/hidraw0
`

func TestWhatHangsOnALinux(t *testing.T) {
	look := func(root string, image, physical bool) []inventory.Attached {
		h := hangs{root: root, physical: physical}
		if !image {
			h.open = openedDevices(filepath.Join(root, "proc"))
		}
		return h.all()
	}
	plain, full := t.TempDir(), t.TempDir()
	layOut(t, plain, rackServer)
	for _, image := range []bool{false, true} {
		if got := look(plain, image, true); len(got) != 0 {
			t.Errorf("an ordinary server, boot image %v: %+v", image, got)
		}
	}
	layOut(t, full, rackServer+pluggedIn)
	// The UPS says what it is in the description of its own functions.
	desc := filepath.Join(full, "sys/devices/pci0000:00/0000:00:14.0/usb1/1-3/1-3:1.0/0003:051D:0002.0002/report_descriptor")
	if err := os.MkdirAll(filepath.Dir(desc), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(desc, []byte{0x05, 0x84, 0x09, 0x04, 0xa1, 0x01, 0x09, 0x24, 0xa1, 0x00, 0x85, 0x01, 0xc0, 0xc0}, 0o644); err != nil {
		t.Fatal(err)
	}
	want := []inventory.Attached{
		{Kind: "licence-key", Name: "HASP HL 3.25 (Aladdin, now Thales)"},
		{Kind: "usb", Name: "ACME spectrometer", By: "spectro"},
		{Kind: "port", Name: "ttyS1", By: "labif"},
		{Kind: "port", Name: "ttyMI1", On: "CP-118U 8-port RS-232/422/485 Smart Universal PCI", By: "labif"},
		{Kind: "port", Name: "ttyUSB0", On: "FT232R USB UART", By: "labif"},
		{Kind: "card", Name: "GeForce RTX 4090 (NVIDIA Corporation)", By: "python3"},
		{Kind: "card", Name: "Tesla T4 (NVIDIA Corporation)", By: "python3"},
		{Kind: "card", Name: "Wildcard TE205P/TE207P dual-span T1/E1/J1 card (Digium, Inc)"},
		{Kind: "tape", Name: "HP Ultrium 6-SCSI"},
		{Kind: "printer", Name: "Forms", On: "parallel port"},
		{Kind: "ups", Name: "Smart-UPS 1500"},
	}
	if got := look(full, false, true); !reflect.DeepEqual(got, want) {
		t.Errorf("a server with devices:\n got %+v\nwant %+v", got, want)
	}
	// In a VM the port of the board leads to the platform at most.
	for _, a := range look(full, false, false) {
		if a.Name == "ttyS1" {
			t.Error("a VM's own serial port is told")
		}
	}
	// From the boot image nobody can see what is in use: what is plugged in counts,
	// the main board's ports do not.
	var got []string
	for _, a := range look(full, true, true) {
		got = append(got, a.Name)
	}
	if want := []string{"HASP HL 3.25 (Aladdin, now Thales)", "ttyMI0", "ttyMI1", "ttyUSB0", "Tesla T4 (NVIDIA Corporation)", "Wildcard TE205P/TE207P dual-span T1/E1/J1 card (Digium, Inc)", "HP Ultrium 6-SCSI", "Smart-UPS 1500"}; !reflect.DeepEqual(got, want) {
		t.Errorf("from the boot image:\n got %q\nwant %q", got, want)
	}
	// A laptop's own reader is built in.
	if err := os.WriteFile(filepath.Join(full, "sys/class/dmi/id/chassis_type"), []byte("10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, a := range look(full, false, true) {
		if a.Kind == "card" || a.Name == "ACME spectrometer" {
			t.Errorf("a laptop: %+v", a)
		}
	}
	if got := makersHere(full); !got["usb 0529"] || !got["pci 10de"] || got["usb 10de"] {
		t.Errorf("makers here: %v", got)
	}
}

// What was seen in use stays, also when the program is stopped for a while, and
// a look at the open files of every program is not taken each time.
func TestDevicesSeenOpenStay(t *testing.T) {
	proc := t.TempDir()
	layOut(t, proc, "7/comm = labif\n7/fd/3 -> /dev/ttyS1\n8/comm = login\n8/fd/0 -> /dev/ttyS0\n9/comm = labif\n9/fd/0 -> /dev/ttyS0\n")
	o := &openDevices{seen: map[string]string{}}
	now := time.Now()
	want := map[string]string{"ttyS1": "labif"} // somebody signs in on ttyS0
	if got := o.at(proc, now); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
	if err := os.RemoveAll(filepath.Join(proc, "7")); err != nil {
		t.Fatal(err)
	}
	layOut(t, proc, "70/comm = backup\n70/fd/3 -> /dev/ttyS1\n70/fd/4 -> /dev/ttyS2\n")
	if got := o.at(proc, now.Add(openFor-time.Second)); !reflect.DeepEqual(got, want) {
		t.Errorf("within the half hour: %v", got)
	}
	want["ttyS2"] = "backup"
	if got := o.at(proc, now.Add(openFor)); !reflect.DeepEqual(got, want) {
		t.Errorf("after it: %v", got)
	}
}
