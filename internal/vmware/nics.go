package vmware

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

// encode writes the element back as XML under the given name: what a
// reconfiguration needs to send a device as vSphere returned it, with one
// setting changed. The element order is kept, as the API's schema asks.
func (n *node) encode(name string) string {
	var b strings.Builder
	n.write(&b, name)
	return b.String()
}

// xsdTypes are the plain value types that carry the xsd prefix in an
// xsi:type (the prefix is dropped when a response is read).
var xsdTypes = map[string]bool{"string": true, "int": true, "long": true, "short": true, "byte": true, "boolean": true,
	"double": true, "float": true, "dateTime": true, "base64Binary": true, "anyURI": true}

func (n *node) write(b *strings.Builder, name string) {
	b.WriteString("<" + name)
	if n.XsiType != "" {
		t := n.XsiType
		if xsdTypes[t] {
			t = "xsd:" + t
		}
		b.WriteString(` xsi:type="` + esc(t) + `"`)
	}
	keys := make([]string, 0, len(n.Attr))
	for k := range n.Attr {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(" " + k + `="` + esc(n.Attr[k]) + `"`)
	}
	b.WriteString(">")
	if len(n.Kids) == 0 {
		b.WriteString(esc(n.Text))
	}
	for _, k := range n.Kids {
		k.write(b, k.Name)
	}
	b.WriteString("</" + name + ">")
}

// isNIC is the rule parseDevices uses for a network card.
func isNIC(d *node) bool {
	t := d.typ()
	return d.child("macAddress") != nil || strings.Contains(t, "Ethernet") || strings.Contains(t, "Vmxnet") || strings.Contains(t, "E1000")
}

// SetNICsConnected switches every network card of a VM off the network
// (on=false) or back on it (on=true) by the card's own "Connected" and
// "Connect at power on" settings. Nothing else of the card is changed: it
// stays on its port group with its MAC address, so going back is the same
// two tick boxes and nobody has to know where it was connected. A card that
// is already as asked is left alone. It returns the cards it changed, each
// as "label (network)".
func (c *Client) SetNICsConnected(vm string, on bool, timeout time.Duration) ([]string, error) {
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := ctxTimeout(timeout)
	defer cancel()
	p, err := c.props(ctx, vmRef(vm), "name", "runtime.powerState", "config.hardware")
	if err != nil {
		return nil, fmt.Errorf("vmware: reading the network cards of %s: %w", vm, err)
	}
	hw := p["config.hardware"]
	if hw == nil {
		return nil, fmt.Errorf("vmware: VM %s has no readable configuration", vm)
	}
	running := p["runtime.powerState"].str() == "poweredOn"
	wantStart, wantConn := on, on && running
	val := map[bool]string{true: "true", false: "false"}
	var spec strings.Builder
	var changed []string
	for _, d := range hw.children("device") {
		if !isNIC(d) {
			continue
		}
		cn := d.child("connectable")
		if cn != nil && cn.bool("startConnected") == wantStart && cn.bool("connected") == wantConn {
			continue
		}
		// The connect settings, in the order of the API's schema; the
		// read-only "status" is not sent back.
		nc := &node{Name: "connectable"}
		if cn != nil {
			nc.XsiType = cn.XsiType
			if mc := cn.child("migrateConnect"); mc != nil {
				nc.Kids = append(nc.Kids, mc)
			}
		}
		guest := "true"
		if cn != nil && cn.child("allowGuestControl") != nil {
			guest = cn.str("allowGuestControl")
		}
		nc.Kids = append(nc.Kids, &node{Name: "startConnected", Text: val[wantStart]}, &node{Name: "allowGuestControl", Text: guest},
			&node{Name: "connected", Text: val[wantConn]})
		kids := make([]*node, 0, len(d.Kids)+1)
		placed := false
		for _, k := range d.Kids {
			if k.Name == "connectable" {
				kids, placed = append(kids, nc), true
				continue
			}
			kids = append(kids, k)
		}
		if !placed {
			// After the backing (or the description, on a card without one).
			at := 0
			for i, k := range kids {
				if k.Name == "key" || k.Name == "deviceInfo" || k.Name == "backing" {
					at = i + 1
				}
			}
			kids = append(kids[:at], append([]*node{nc}, kids[at:]...)...)
		}
		dev := *d
		dev.Kids = kids
		spec.WriteString("<deviceChange><operation>edit</operation>" + dev.encode("device") + "</deviceChange>")
		label, b := d.str("deviceInfo", "label"), d.child("backing")
		net := b.str("deviceName")
		if net == "" {
			net = b.str("port", "portgroupKey")
		}
		if net != "" {
			label += " (" + net + ")"
		}
		changed = append(changed, label)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	what := "disconnecting the network cards of " + vm
	if on {
		what = "connecting the network cards of " + vm
	}
	if _, err := c.runTask("ReconfigVM_Task", vmRef(vm).xml("_this")+"<spec>"+spec.String()+"</spec>", what, timeout); err != nil {
		return nil, fmt.Errorf("vmware: %w", err)
	}
	return changed, nil
}
