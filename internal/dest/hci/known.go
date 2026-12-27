package hci

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

// Switching a new VM to its own disk happens while the source is off, so every second of it
// is downtime. HCI takes up to 2 s to show a VM's settings and 6 to 8 s for a change of
// them. On the lab (HCI 6.12, 2026-12-26) the switch took 40 s: three changes, and 14 looks
// at settings that nobody had changed since the look before. So the switch keeps what it
// read, and makes its changes in one.

// known is what one run of orders knows of the settings of its VM, which is off.
type known struct {
	vmid string
	cfg  Config // nil: nothing
}

// Remembering is this client for such a run; every copy made of it shares what it knows.
// Nothing counts as done because nobody looked: each change is followed by a look at what
// became of it (edit), and that is kept only when it shows the change. HCI refuses a change
// that was made from settings that somebody has changed since.
func (c *Client) Remembering(vmid string) *Client {
	p := *c
	p.known = &known{vmid: vmid}
	return &p
}

// recalls says whether config answers without asking HCI.
func (c *Client) recalls(vmid string) bool {
	return c.known != nil && c.known.vmid == vmid && c.known.cfg != nil
}

// learn keeps cfg as the VM's settings; nil: they are not known any more.
func (c *Client) learn(vmid string, cfg Config) {
	if c.known != nil && c.known.vmid == vmid {
		c.known.cfg = cfg.again()
	}
}

// again is a copy whose settings can be changed without changing cfg.
func (cfg Config) again() Config {
	if cfg == nil {
		return nil
	}
	out := make(Config, len(cfg))
	for k, v := range cfg {
		out[k] = v
	}
	return out
}

// config returns the VM's settings: as this run knows them, else as HCI shows them.
func (c *Client) config(vmid string) (Config, error) {
	if c.recalls(vmid) {
		return c.known.cfg.again(), nil
	}
	return c.configNow(vmid)
}

// configNow asks HCI for them.
func (c *Client) configNow(vmid string) (Config, error) {
	var cfg Config
	err := c.call("GET", "/vapi/extjs/cluster/vm/"+vmid+"/config", nil, &cfg)
	if err != nil {
		c.learn(vmid, nil)
	} else {
		c.learn(vmid, cfg)
		c.otherSettings(cfg)
	}
	return cfg, err
}

// otherSettings says once for each HCI, in the record that goes into the diagnostic bundle,
// which settings of a VM it names that hcimig does not send back with an edit: what a
// release of HCI has added shows there, by name.
func (c *Client) otherSettings(cfg Config) {
	if c.tr == nil || len(cfg) == 0 {
		return
	}
	if _, told := settingsTold.LoadOrStore(c.base, true); told {
		return
	}
	sent := map[string]bool{}
	for _, k := range editKeys {
		sent[k] = true
	}
	var more []string
	for k := range cfg {
		if !sent[k] && !isSlot(k, "ide") && !isSlot(k, "scsi") && !isSlot(k, "sata") && !isSlot(k, "virtio") && !isSlot(k, "net") {
			more = append(more, k)
		}
	}
	if len(more) > 0 {
		sort.Strings(more)
		c.tr.Event(trace.Info, "api.hci", "HCI "+c.base+" names settings of a VM that hcimig does not send back: "+strings.Join(more, ", "), nil)
	}
}

var settingsTold sync.Map // the addresses of the HCIs of which it was said

// atOnce is change, the edit that switches the VM to its own disk, with all that this
// switch gives the VM besides: the model and the source's MAC addresses of its network
// cards, its hardware id, the serial numbers of its disks; and without the card for the
// copy. nil: there is nothing of it to do. what names it. HCI takes the edit or refuses it
// as a whole. Then each is ordered by itself, as it is for what is missing afterwards
// (copyCardOut, nicModels, sourceMACs, sourceUUID, sourceSerials: they look, and say it).
func atOnce(cfg Config, vm *dest.VM, o dest.BootOptions, change map[string]string) (all map[string]string, what []string) {
	all, now := map[string]string{}, cfg.again()
	for k, v := range change {
		all[k], now[k] = v, v
	}
	more := func(ch map[string]string, name string) {
		if len(ch) == 0 {
			return
		}
		what = append(what, name)
		for k, v := range ch {
			all[k], now[k] = v, v
		}
	}
	ch, _ := cardModels(now, o.NICModel)
	more(ch, "the model of its network cards")
	ch, _ = macChanges(now, o.MACs)
	more(ch, "the source's MAC addresses")
	if was, _ := scalar(cfg["uuid"]); was != "" {
		if want, _ := uuidFor(vm, o.UUID); want != "" && !strings.EqualFold(was, want) {
			if vm.OwnUUID == "" {
				vm.OwnUUID = was
			}
			more(map[string]string{"uuid": want, "use_uuid": "1"}, "its hardware id")
		}
	}
	more(serialLines(now, serialsFor(vm, o.DiskSerials)), "its disks' serial numbers")
	if slot := copySlot(cfg, vm); vm.CopyMAC != "" && slot != "" {
		more(map[string]string{slot: ""}, "without the network card for the copy")
	}
	if len(what) == 0 {
		return nil, nil
	}
	return all, what
}

// cardModels: the lines of the network cards that get another model, and the one they have.
func cardModels(cfg Config, model string) (ch map[string]string, was string) {
	ch = map[string]string{}
	if model == "" {
		return ch, ""
	}
	for _, k := range netSlots(cfg) {
		cur := cfg[k].(string)
		if m := cardModelOf(cur); m != "" && m != model {
			ch[k], was = cardModel(cur, model), m
		}
	}
	return ch, was
}

// uuidFor: the hardware id the VM is to have, "" for the one it has. back: that is its own
// again, after an earlier switch gave it the source's.
func uuidFor(vm *dest.VM, source string) (want string, back bool) {
	if source == "" && vm.GivenUUID != "" && vm.OwnUUID != "" {
		return vm.OwnUUID, true
	}
	return source, false
}

// serialsFor: the serial number each of the VM's disks is to have, "" for HCI's own. A disk
// that an earlier switch gave one, and that is to have none any more, is among them.
func serialsFor(vm *dest.VM, want []string) []string {
	if n := len(vm.DiskSerials) - len(want); n > 0 {
		return append(append([]string(nil), want...), make([]string, n)...)
	}
	return want
}

// changedSince: HCI refused an edit that was made from settings known from before. It
// returns those of now when somebody changed them in between, for one more try.
func (c *Client) changedSince(vmid string, cfg Config) (Config, bool) {
	now, err := c.configNow(vmid)
	return now, err == nil && fmt.Sprint(now["digest"]) != fmt.Sprint(cfg["digest"])
}
