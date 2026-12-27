package nutanix

// The network cards of a source VM: taken off the network for a cutover, and
// connected again when it does not happen.
//
// PUT v2.0 /vms/{uuid}/nics/{mac} takes the whole description of a card. So what
// GET v2.0 /vms/{uuid}/nics says of the card is sent back with "is_connected"
// changed and nothing else, and the cards are read again afterwards. A card that
// carries several VLANs (a trunk) is left alone: v2.0 does not name them, and the
// call could lose them.
//
// From the published API; not run on a real cluster yet.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Card is a network card of a VM.
type Card struct {
	MAC, Network string // Network: its name in Prism
	On           bool   // connected
	spec         map[string]interface{}
}

func (k Card) String() string { return k.MAC + " (" + k.Network + ")" }

func (k Card) text(field string) string {
	s, _ := k.spec[field].(string)
	return s
}

// cards reads the cards of a VM, with the names of their networks.
func (c *Client) cards(ctx context.Context, vm string) ([]Card, error) {
	l, err := c.cardsNow(ctx, vm)
	if err != nil {
		return nil, err
	}
	if nets, err := c.networks(ctx); err == nil { // for the words only
		for i := range l {
			for _, n := range nets {
				if n.UUID == l[i].Network && n.Name != "" {
					l[i].Network = n.Name
					break
				}
			}
		}
	}
	return l, nil
}

// cardsNow is cards with the uuid of each network in place of its name.
func (c *Client) cardsNow(ctx context.Context, vm string) ([]Card, error) {
	var l struct {
		Entities []map[string]interface{} `json:"entities"`
	}
	if _, err := c.call(ctx, "GET", v2Base, "/vms/"+url0(vm)+"/nics", nil, nil, &l); err != nil {
		return nil, fmt.Errorf("nutanix: reading the network cards of VM %s: %w", vm, err)
	}
	var out []Card
	for _, e := range l.Entities {
		k := Card{spec: e, On: true}
		k.MAC, k.Network = k.text("mac_address"), k.text("network_uuid")
		if on, ok := e["is_connected"].(bool); ok {
			k.On = on
		}
		out = append(out, k)
	}
	return out, nil
}

// PowerLook is what Prism says of a VM now: its power state, and its cards that are
// connected.
func (c *Client) PowerLook(ctx context.Context, vm string) (state string, on []Card, err error) {
	if state, err = c.powerState(ctx, vm); err != nil {
		return "", nil, err
	}
	l, err := c.cards(ctx, vm)
	if err != nil {
		return "", nil, err
	}
	for _, k := range l {
		if k.On {
			on = append(on, k)
		}
	}
	return state, on, nil
}

// IsOff: the VM is powered off now.
func (c *Client) IsOff(ctx context.Context, vm string) (bool, error) {
	st, err := c.powerState(ctx, vm)
	return st == "off", err
}

// takeBackFor: for how long it is tried to connect cards again when a VM could
// not be taken off its network whole.
var takeBackFor = 5 * time.Minute

// Disconnect takes every connected card of a VM off its network and returns
// them. With an error what was done is taken back, and it returns none, or, when
// Prism did not answer for that either, the cards that may still be off.
func (c *Client) Disconnect(ctx context.Context, vm string) ([]Card, error) {
	l, err := c.cards(ctx, vm)
	if err != nil {
		return nil, err
	}
	var todo []Card
	for _, k := range l {
		if !k.On {
			continue
		}
		if m := k.text("vlan_mode"); strings.EqualFold(m, "Trunked") || strings.EqualFold(m, "Trunk") {
			return nil, fmt.Errorf("nutanix: card %s carries several VLANs, and the call to disconnect it could lose which: disconnect the cards of this VM in Prism", k)
		}
		todo = append(todo, k)
	}
	if _, err := c.connect(ctx, vm, todo, false); err != nil {
		// Not cut short by whatever ended the first half.
		bctx, cancel := context.WithTimeout(context.Background(), takeBackFor)
		defer cancel()
		var macs []string
		for _, k := range todo {
			macs = append(macs, k.MAC)
		}
		// Nobody else knows of these cards: while Prism does not answer, this
		// is tried again.
		_, berr := c.Reconnect(bctx, vm, macs)
		for transient(berr) && sleepCtx(bctx, c.backoff<<4) {
			_, berr = c.Reconnect(bctx, vm, macs)
		}
		if berr != nil {
			return todo, fmt.Errorf("%w; and what was disconnected could not be connected again (%v): look at the VM's cards in Prism", err, berr)
		}
		return nil, err
	}
	return todo, nil
}

// Reconnect connects the cards with these MAC addresses again and returns those
// that were not connected already and are now; also with an error, about the
// others.
func (c *Client) Reconnect(ctx context.Context, vm string, macs []string) ([]Card, error) {
	l, err := c.cards(ctx, vm)
	if err != nil {
		return nil, err
	}
	var todo []Card
	var gone []string
	for _, mac := range macs {
		found := false
		for _, k := range l {
			if strings.EqualFold(k.MAC, mac) {
				if found = true; !k.On {
					todo = append(todo, k)
				}
			}
		}
		if !found {
			gone = append(gone, mac)
		}
	}
	done, err := c.connect(ctx, vm, todo, true)
	if err == nil && len(gone) > 0 {
		err = fmt.Errorf("nutanix: VM %s has no card %s any more", vm, strings.Join(gone, ", "))
	}
	return done, err
}

// connect switches the connection of these cards, one after the other, and reads
// them again: done are those that show it. Disconnecting ends at the first card
// that fails, for the caller to take back; connecting goes on with the others.
func (c *Client) connect(ctx context.Context, vm string, l []Card, on bool) (done []Card, failed error) {
	if len(l) == 0 {
		return nil, nil
	}
	what := "disconnecting"
	if on {
		what = "connecting"
	}
	for _, k := range l {
		spec := map[string]interface{}{}
		for f, v := range k.spec {
			spec[f] = v
		}
		spec["is_connected"] = on
		id, err := c.startTask(ctx, "PUT", "/vms/"+url0(vm)+"/nics/"+url0(k.MAC), map[string]interface{}{"nic_id": k.MAC, "uuid": vm, "nic_spec": spec})
		if err == nil {
			_, err = c.waitTask(ctx, id, what+" card "+k.String(), 2*time.Minute)
		}
		if err == nil {
			continue
		}
		if failed == nil {
			failed = fmt.Errorf("nutanix: %s card %s: %w", what, k, err)
		}
		if !on {
			return nil, failed
		}
	}
	now, err := c.cardsNow(ctx, vm)
	if err != nil {
		if failed == nil {
			failed = err
		}
		return nil, failed
	}
	var wrong []string
	for _, k := range l {
		ok := false
		for _, n := range now {
			ok = ok || n.MAC == k.MAC && n.On == on && n.text("network_uuid") == k.text("network_uuid")
		}
		if ok {
			done = append(done, k)
		} else {
			wrong = append(wrong, k.String())
		}
	}
	if len(wrong) > 0 && failed == nil {
		failed = errors.New("nutanix: Prism took the change, but does not show it for card " + strings.Join(wrong, ", "))
	}
	return done, failed
}
