package vmware

import (
	"fmt"
	"strings"

	"hcimig/internal/inventory"
)

// attached: what this device of a VM leads to outside of the platform and does not
// come along (inventory/attached.go): a USB device or a card of the host, or of
// somebody's PC, a port that ends at a real socket or at a terminal server, a tape
// drive. A port that writes into a file, or that another program of the platform
// listens to, is none.
func attached(d *node, label string) []inventory.Attached {
	b := d.child("backing")
	name := b.str("deviceName")
	port := func(on string) []inventory.Attached {
		c := d.child("connectable")
		if label == "" || !c.bool("connected") && !c.bool("startConnected") {
			return nil
		}
		return []inventory.Attached{{Kind: inventory.AttachedPort, Name: label, On: on}}
	}
	switch t := d.typ(); t {
	case "VirtualUSB":
		id := ""
		if v, p := d.int64("vendor"), d.int64("product"); v > 0 {
			id = fmt.Sprintf("%04x:%04x", v&0xffff, p&0xffff)
		}
		if s := d.str("deviceInfo", "summary"); s != "" && !strings.EqualFold(s, label) {
			name = s
		}
		if strings.HasPrefix(name, "path:") || strings.Contains(name, "vid:") { // how ESXi finds it again
			name = ""
		}
		if name == "" && id == "" {
			name = label
		}
		return inventory.Attach([]inventory.Device{{Bus: "usb", ID: id, Name: name, Passed: true}})
	case "VirtualPCIPassthrough":
		id := ""
		if v, p := b.int64("vendorId"), b.str("deviceId"); v != 0 && p != "" {
			id = fmt.Sprintf("%04x:%04s", uint16(v), strings.ToLower(strings.TrimPrefix(p, "0x")))
		}
		if g := b.str("vgpu"); g != "" { // a part of a graphics card
			name = g
		}
		if l := b.str("customLabel"); l != "" {
			name = l
		}
		if name == "" && id == "" {
			name = label
		}
		return inventory.Attach([]inventory.Device{{Bus: "pci", ID: id, Name: name, Passed: true}})
	case "VirtualSerialPort", "VirtualParallelPort":
		switch b.typ() {
		case t + "DeviceBackingInfo":
			return port(name)
		case t + "URIBackingInfo":
			// The VM calls a terminal server. With a proxy, or when it is called, it is
			// a console that somebody may look at.
			if b.str("direction") == "client" && b.str("proxyURI") == "" {
				return port(b.str("serviceURI"))
			}
		}
	case "VirtualSCSIPassthrough":
		if s := d.str("deviceInfo", "summary"); name == "" {
			name = s
		}
		return []inventory.Attached{{Kind: inventory.AttachedTape, Name: name}}
	}
	return nil
}
