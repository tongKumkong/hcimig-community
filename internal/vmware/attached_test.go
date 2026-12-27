package vmware

import (
	"reflect"
	"strings"
	"testing"

	"hcimig/internal/inventory"
)

// What a VM has of its host: by vSphere's own record of its hardware.
func TestAttached(t *testing.T) {
	const on, off = `<connectable><startConnected>true</startConnected><connected>false</connected></connectable>`, `<connectable><startConnected>false</startConnected><connected>false</connected></connectable>`
	dev := func(typ, label, rest string) string {
		return `<device xsi:type="` + typ + `"><key>9000</key><deviceInfo><label>` + label + `</label><summary>` + label + `</summary></deviceInfo>` + rest + `</device>`
	}
	backing := func(typ, rest string) string { return `<backing xsi:type="` + typ + `">` + rest + `</backing>` }
	for _, c := range []struct {
		why, device string
		want        []inventory.Attached
	}{
		{"a licence key, found by its numbers", dev("VirtualUSB", "USB 1", backing("VirtualUSBRemoteHostBackingInfo", `<deviceName>path:1/0/1 version:2</deviceName>`)+`<connected>true</connected><vendor>1321</vendor><product>1</product>`),
			[]inventory.Attached{{Kind: "licence-key", Name: "Aladdin, now Thales (0529:0001)"}}},
		{"a disk on USB: somebody chose it", dev("VirtualUSB", "USB 2", backing("VirtualUSBUSBBackingInfo", `<deviceName>Acme Backup Plus</deviceName>`)+`<connected>true</connected><vendor>3034</vendor><product>9728</product><family>storage</family>`),
			[]inventory.Attached{{Kind: "usb", Name: "Acme Backup Plus"}}},
		{"vSphere names neither the device nor its numbers", dev("VirtualUSB", "USB 3", backing("VirtualUSBUSBBackingInfo", `<deviceName></deviceName>`)), []inventory.Attached{{Kind: "usb", Name: "USB 3"}}},
		{"a card of the host", dev("VirtualPCIPassthrough", "PCI device 0", backing("VirtualPCIPassthroughDeviceBackingInfo", `<deviceName>TU104GL [Tesla T4]</deviceName><id>0000:3b:00.0</id><deviceId>0x1eb8</deviceId><vendorId>4318</vendorId>`)),
			[]inventory.Attached{{Kind: "card", Name: "TU104GL Tesla T4 (NVIDIA)"}}},
		{"a card with a number above 32767", dev("VirtualPCIPassthrough", "PCI device 0", backing("VirtualPCIPassthroughDeviceBackingInfo", `<deviceName></deviceName><deviceId>205</deviceId><vendorId>-11935</vendorId>`)),
			[]inventory.Attached{{Kind: "card", Name: "d161:0205"}}},
		{"a part of a graphics card", dev("VirtualPCIPassthrough", "PCI device 0", backing("VirtualPCIPassthroughVmiopBackingInfo", `<vgpu>grid_t4-2q</vgpu>`)), []inventory.Attached{{Kind: "card", Name: "grid_t4-2q"}}},
		{"the host's own port", dev("VirtualSerialPort", "Serial port 1", backing("VirtualSerialPortDeviceBackingInfo", `<deviceName>/dev/char/serial/uart0</deviceName>`)+on), []inventory.Attached{{Kind: "port", Name: "Serial port 1", On: "/dev/char/serial/uart0"}}},
		{"a key on the printer port", dev("VirtualParallelPort", "Parallel port 1", backing("VirtualParallelPortDeviceBackingInfo", `<deviceName>/dev/parport0</deviceName>`)+on), []inventory.Attached{{Kind: "port", Name: "Parallel port 1", On: "/dev/parport0"}}},
		{"that is not connected", dev("VirtualSerialPort", "Serial port 1", backing("VirtualSerialPortDeviceBackingInfo", `<deviceName>/dev/char/serial/uart0</deviceName>`)+off), nil},
		{"a terminal server", dev("VirtualSerialPort", "Serial port 2", backing("VirtualSerialPortURIBackingInfo", `<serviceURI>telnet://192.0.2.9:2001</serviceURI><direction>client</direction>`)+on), []inventory.Attached{{Kind: "port", Name: "Serial port 2", On: "telnet://192.0.2.9:2001"}}},
		{"a console that is called", dev("VirtualSerialPort", "Serial port 1", backing("VirtualSerialPortURIBackingInfo", `<serviceURI>telnet://:2001</serviceURI><direction>server</direction>`)+on), nil},
		{"a console that a collector keeps", dev("VirtualSerialPort", "Serial port 1", backing("VirtualSerialPortURIBackingInfo", `<serviceURI>x</serviceURI><direction>client</direction><proxyURI>telnet://192.0.2.8:13370</proxyURI>`)+on), nil},
		{"a console in a file", dev("VirtualSerialPort", "Serial port 1", backing("VirtualSerialPortFileBackingInfo", `<fileName>[ds] vm/console.log</fileName>`)+on), nil},
		{"a tape drive", dev("VirtualSCSIPassthrough", "SCSI device 1", backing("VirtualSCSIPassthroughDeviceBackingInfo", `<deviceName>IBM ULT3580-HH7</deviceName>`)), []inventory.Attached{{Kind: "tape", Name: "IBM ULT3580-HH7"}}},
		{"what every VM has", dev("VirtualKeyboard", "Keyboard", "") + dev("VirtualPointingDevice", "Pointing device", "") + dev("VirtualMachineVideoCard", "Video card", "") + dev("VirtualMachineVMCIDevice", "VMCI device", "") +
			dev("VirtualUSBXHCIController", "USB xHCI controller", "") + dev("VirtualCdrom", "CD/DVD drive 1", backing("VirtualCdromRemotePassthroughBackingInfo", "")) + dev("VirtualFloppy", "Floppy drive 1", backing("VirtualFloppyDeviceBackingInfo", "<deviceName>/dev/fd0</deviceName>")), nil},
	} {
		root, err := parseXML(strings.NewReader(`<x xmlns:xsi="` + xsiNS + `">` + c.device + `</x>`))
		if err != nil {
			t.Fatal(c.why, err)
		}
		v := vmInfo{Devices: parseDevices(root.Kids)}
		if m, _ := v.machine(); !reflect.DeepEqual(m.Attached, c.want) {
			t.Errorf("%s: %+v, want %+v", c.why, m.Attached, c.want)
		}
	}
}
