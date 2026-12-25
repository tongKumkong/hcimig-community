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

// NICState is one network card of a VM and how it was connected before a
// change: what RestoreNICs needs to put it back exactly.
type NICState struct {
	Key   string // the device's key in the VM's hardware
	Label string // "label (network)"
	Start bool   // "Connect at power on" before the change
	Conn  bool   // "Connected" before the change
}

// SetNICsConnected switches every network card of a VM off the network
// (on=false) or back on it (on=true) by the card's own "Connected" and
// "Connect at power on" settings. Nothing else of the card is changed: it
// stays on its port group with its MAC address, so going back is the same
// two tick boxes and nobody has to know where it was connected. A card that
// is already as asked is left alone. It returns the cards it changed, each
// as "label (network)".
func (c *Client) SetNICsConnected(vm string, on bool, timeout time.Duration) ([]string, error) {
	was, err := c.setNICs(vm, func(string, bool) (bool, bool, bool) { return on, on, true }, on, timeout)
	var changed []string
	for _, w := range was {
		changed = append(changed, w.Label)
	}
	return changed, err
}

// DisconnectNICs is SetNICsConnected(false) that also returns how each
// card it changed was set before, for RestoreNICs.
func (c *Client) DisconnectNICs(vm string, timeout time.Duration) ([]NICState, error) {
	return c.setNICs(vm, func(string, bool) (bool, bool, bool) { return false, false, true }, false, timeout)
}

// RestoreNICs puts the given cards, and no other, back as DisconnectNICs
// found them: the way back when a cutover for which the VM was taken off
// the network did not happen. A card that somebody had disconnected before
// stays disconnected. It returns the cards it changed.
func (c *Client) RestoreNICs(vm string, cards []NICState, timeout time.Duration) ([]string, error) {
	by := map[string]NICState{}
	for _, k := range cards {
		by[k.Key] = k
	}
	was, err := c.setNICs(vm, func(key string, _ bool) (bool, bool, bool) {
		k, ok := by[key]
		return k.Start, k.Conn, ok
	}, true, timeout)
	var changed []string
	for _, w := range was {
		changed = append(changed, w.Label)
	}
	return changed, err
}

// setNICs sets "Connect at power on" and "Connected" of the cards want
// names (by device key; touch=false leaves a card alone) in one
// reconfiguration, and returns each changed card with its settings before.
// A VM that is not running cannot have a card "connected".
func (c *Client) setNICs(vm string, want func(key string, running bool) (start, conn, touch bool), connecting bool, timeout time.Duration) ([]NICState, error) {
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
	val := map[bool]string{true: "true", false: "false"}
	var spec strings.Builder
	var changed []NICState
	for _, d := range hw.children("device") {
		if !isNIC(d) {
			continue
		}
		wantStart, wantConn, touch := want(d.str("key"), running)
		if !touch {
			continue
		}
		wantConn = wantConn && running
		cn := d.child("connectable")
		if cn != nil && cn.bool("startConnected") == wantStart && cn.bool("connected") == wantConn {
			continue
		}
		// A card without connect settings is one vSphere connects.
		was := NICState{Key: d.str("key"), Start: true, Conn: running}
		if cn != nil {
			was.Start, was.Conn = cn.bool("startConnected"), cn.bool("connected")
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
		was.Label = label
		changed = append(changed, was)
	}
	if len(changed) == 0 {
		return nil, nil
	}
	what := "disconnecting the network cards of " + vm
	if connecting {
		what = "connecting the network cards of " + vm
	}
	// The order says how the cards are to be, so it can be given twice: without
	// an answer, and while another task holds the VM, it is given again. Taken for
	// failed, cards that are disconnected would stay so when the cutover does not
	// happen.
	end, _ := ctx.Deadline()
	for {
		_, err := c.runTask("ReconfigVM_Task", vmRef(vm).xml("_this")+"<spec>"+spec.String()+"</spec>", what, time.Until(end))
		if err == nil {
			return changed, nil
		}
		if !unanswered(err) && !IsFault(err, "TaskInProgress") || !sleepCtx(ctx, c.pollMax) {
			return nil, fmt.Errorf("vmware: %w", err)
		}
	}
}

// PowerLook is what vSphere says of a VM right now: its power state, when
// it was last powered on (runtime.bootTime; nil when it is off or vSphere
// does not say) and which of its network cards are connected, each as
// "label (network)". The manager asks for it before a cutover that waited
// with its source off goes on (manager/srclook.go).
type PowerLook struct {
	State   string
	Boot    *time.Time
	CardsOn []string
}

// Look reads the power state, the boot time and the cards of a VM in one
// call.
func (c *Client) Look(vm string) (*PowerLook, error) {
	ctx, cancel := ctxTimeout(time.Minute)
	defer cancel()
	p, err := c.props(ctx, vmRef(vm), "runtime.powerState", "runtime.bootTime", "config.hardware")
	if err != nil {
		return nil, fmt.Errorf("vmware: looking at %s: %w", vm, err)
	}
	l := &PowerLook{State: p["runtime.powerState"].str()}
	if l.State == "" {
		return nil, fmt.Errorf("vmware: VM %s not found", vm)
	}
	running := l.State == "poweredOn"
	if t, err := time.Parse(time.RFC3339Nano, p["runtime.bootTime"].str()); err == nil && running {
		l.Boot = &t
	}
	if hw := p["config.hardware"]; hw != nil && running {
		for _, d := range hw.children("device") {
			if !isNIC(d) {
				continue
			}
			if cn := d.child("connectable"); cn != nil && !cn.bool("connected") {
				continue
			}
			label, b := d.str("deviceInfo", "label"), d.child("backing")
			net := b.str("deviceName")
			if net == "" {
				net = b.str("port", "portgroupKey")
			}
			if net != "" {
				label += " (" + net + ")"
			}
			l.CardsOn = append(l.CardsOn, label)
		}
	}
	return l, nil
}
