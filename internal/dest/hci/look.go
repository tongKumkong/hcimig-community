package hci

// A new VM that does not start is started from the boot image, which looks at its disks and
// writes nothing to them (dest.Looker). Only its CD drive and its boot order are changed,
// and its memory when the image needs more; guest type, cores, display, network cards and
// their MAC addresses stay: the system that comes back is to find what it had.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"hcimig/internal/dest"
	"hcimig/internal/trace"
)

const emptyCD = "none,media=cdrom"

// notHere marks HCI's word that it has no such VM any more.
func notHere(err error) error {
	if VMGone(err) {
		return fmt.Errorf("%w (HCI: %s; it was deleted there or is in HCI's Recycle Bin)", dest.ErrVMGone, strings.TrimSpace(err.Error()))
	}
	return err
}

// LookReady (dest.Looker).
func (d *driver) LookReady(vm *dest.VM, was dest.LookWas) (dest.LookWas, error) {
	c, err := d.patient()
	if err != nil {
		return was, err
	}
	cfg, err := c.config(vm.ID)
	if err != nil {
		return was, notHere(fmt.Errorf("reading the VM's settings: %w", err))
	}
	power, err := c.Status(vm.ID)
	if err != nil {
		return was, notHere(fmt.Errorf("reading whether the VM is on: %w", err))
	}
	v := sourceVMFrom(vm.ID, cfg)
	was.On, was.OSType, was.MemoryMB, was.MACs = !powerIs(power, "stopped"), v.OSType, v.MemoryMB, v.MACs
	was.Drive, was.CD, was.Boot = v.CDSlot, v.CD, v.Boot
	was.Tools = toolsIn(cfg)
	if was.Unsure = v.BusUnknown; !was.Unsure { // HCI shows what the disks are on
		shown, _ := scalar(cfg["use_vblk"])
		was.Virtio = shown == "yes" || cfg.disksOn() == onVirtIO
	}
	if was.Drive == "" {
		if _, taken := cfg["ide2"]; taken {
			return was, errors.New("the VM has no CD drive, and there is a disk in its place (IDE 3): give it a CD drive on HCI first")
		}
		was.Drive, was.CD = "ide2", emptyCD
	}
	if was.CD == "" || len(imagesInCD(cfg)) > 0 { // hcimig's own image is not what the system gets back
		was.CD = emptyCD
	}
	if was.Boot == "" || strings.HasPrefix(was.Boot, "d") && was.CD == emptyCD {
		was.Boot = "cd" // disk first
	}
	st, err := c.pickStorage(d.p["storage"])
	if err != nil {
		return was, err
	}
	_, err = d.isoRef(c, st, true)
	return was, err
}

func toolsIn(cfg Config) bool { s, _ := scalar(cfg["vtool_installed"]); return s == "1" }

// LookStart (dest.Looker).
func (d *driver) LookStart(vm *dest.VM, was dest.LookWas) error {
	c, err := d.patient()
	if err != nil {
		return err
	}
	st, err := c.pickStorage(d.p["storage"])
	if err != nil {
		return err
	}
	iso, err := d.isoRef(c, st, true)
	if err != nil {
		return err
	}
	copyNet, err := d.copyNet(c)
	if err != nil {
		return err
	}
	sp := d.tl.Step("power.look", trace.F{"vmid": vm.ID, "iso": iso, "drive": was.Drive})
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return sp.End(notHere(fmt.Errorf("powering off: %w", err)))
	}
	mem := int64(0)
	if was.MemoryMB > 0 && was.MemoryMB < dest.ImageMemoryLeast {
		mem = dest.ImageMemoryGiven
		sp.Set("memory_mb", mem)
	}
	if err := d.lookEdit(c, vm.ID, was, map[string]string{was.Drive: iso, "boot": "dc"}, mem); err != nil {
		return sp.End(notHere(fmt.Errorf("putting the boot image into the VM's CD drive: %w", err)))
	}
	cfg, _ := c.config(vm.ID)
	d.copyCardIn(c, vm, copyNet, d.lookBus(cfg, was), "power.look")
	if err := c.PowerOn(vm.ID, 3*time.Minute); err != nil {
		return sp.End(notHere(fmt.Errorf("starting the VM from the boot image: %w", err)))
	}
	return sp.End(nil)
}

// LookEnd (dest.Looker).
func (d *driver) LookEnd(vm *dest.VM, was dest.LookWas, end dest.LookBack) (own bool, err error) {
	c, err := d.patient()
	if err != nil {
		return false, err
	}
	cfg, err := c.config(vm.ID)
	if err != nil {
		return false, notHere(fmt.Errorf("reading the VM's settings: %w", err))
	}
	power, err := c.Status(vm.ID)
	if err != nil {
		return false, notHere(fmt.Errorf("reading whether the VM is on: %w", err))
	}
	sp := d.tl.Step("power.look-end", trace.F{"vmid": vm.ID, "power": power, "drive": was.Drive, "start": end.Start})
	boot, _ := scalar(cfg["boot"])
	inCD := imagesInCD(cfg)
	if !powerIs(power, "stopped") && !end.Image &&
		(end.Runs || len(inCD) == 0 || !strings.HasPrefix(boot, "d") || toolsIn(cfg) && !was.Tools) {
		// It runs its own system: the image goes out of its drive, and nothing else is
		// done to it.
		sp.Set("own_system", true)
		d.copyCardOut(c, vm, d.lookBus(cfg, was), "power.look-end")
		if len(inCD) == 0 && !strings.HasPrefix(boot, "d") {
			return true, sp.End(nil)
		}
		err := d.lookBack(c, vm.ID, was, 0)
		if refused(err) { // its boot order may wait until it is off
			err = d.lookEdit(c, vm.ID, was, map[string]string{was.Drive: was.CD}, 0)
		}
		if err == nil {
			err = imageGone(c, vm.ID)
		}
		if now, _ := scalar(cfg["memory"]); err == nil && was.MemoryMB > 0 && was.MemoryMB < dest.ImageMemoryLeast && now != strconv.FormatInt(was.MemoryMB, 10) {
			d.tl.Event(trace.Warn, "power.look-end", fmt.Sprintf("VM %s runs with %s MB of memory, which it was given for the boot image; it had %d MB. hcimig does not switch it off for that: set it on HCI when it is off", vm.ID, now, was.MemoryMB), trace.F{"vmid": vm.ID})
		}
		return true, sp.End(notHere(err))
	}
	if err := c.PowerOff(vm.ID, 3*time.Minute); err != nil {
		return false, sp.End(notHere(fmt.Errorf("powering off: %w", err)))
	}
	if err := d.lookBack(c, vm.ID, was, was.MemoryMB); err != nil {
		return false, sp.End(notHere(fmt.Errorf("letting the VM start from its own disk: %w", err)))
	}
	if err := imageGone(c, vm.ID); err != nil {
		return false, sp.End(notHere(err))
	}
	d.copyCardOut(c, vm, d.lookBus(cfg, was), "power.look-end")
	if !end.Start {
		return false, sp.End(nil)
	}
	if err := d.Start(vm); err != nil {
		return false, sp.End(notHere(fmt.Errorf("starting the VM from its own disk: %w", err)))
	}
	return false, sp.End(nil)
}

// imageGone reads back that no hcimig image is in a CD drive of the VM: it holds the new
// VMs' key, and its next start is to be from its own disk.
func imageGone(c *Client, vmid string) error {
	cfg, err := c.config(vmid)
	if err != nil {
		return fmt.Errorf("reading back whether the boot image is out of the VM's CD drive: %w", err)
	}
	if left := imagesInCD(cfg); len(left) > 0 {
		return fmt.Errorf("HCI took the change, and the boot image is still in the VM's CD drive (%s)", strings.Join(left, ", "))
	}
	return nil
}

// lookBack gives the VM the CD drive and the boot order it had. What was in the drive may
// be gone by now: then it stays empty.
func (d *driver) lookBack(c *Client, vmid string, was dest.LookWas, mem int64) error {
	err := d.lookEdit(c, vmid, was, map[string]string{was.Drive: was.CD, "boot": was.Boot}, mem)
	if refused(err) && was.CD != emptyCD {
		if e := d.lookEdit(c, vmid, was, map[string]string{was.Drive: emptyCD, "boot": was.Boot}, mem); e == nil {
			d.tl.Event(trace.Warn, "power.look-end", fmt.Sprintf("VM %s: HCI did not take back what was in its CD drive before (%s): %v. The drive is empty now", vmid, was.CD, err), trace.F{"vmid": vmid})
			return nil
		}
	}
	return err
}

// lookBus is what an edit of the VM names as "Support VirtIO", so that no disk moves: what
// HCI shows, but for a Windows whose disks are on VirtIO. Without HCI's tools it shows "no"
// for that (disksOn), and they may have come up only now.
func (d *driver) lookBus(cfg Config, was dest.LookWas) string {
	shown, told := scalar(cfg["use_vblk"])
	gt, _ := scalar(cfg["ostype"])
	if told && (was.Virtio && strings.HasPrefix(gt, "w") || cfg.disksOn() == onVirtIO) {
		return "yes"
	}
	return shown
}

// lookEdit is one edit of the VM: what is in its CD drive, its boot order, and its memory
// when mem is not 0.
func (d *driver) lookEdit(c *Client, vmid string, was dest.LookWas, change map[string]string, mem int64) error {
	cfg, err := c.config(vmid)
	if err != nil {
		return err
	}
	more := map[string]string{}
	if bus := d.lookBus(cfg, was); bus != "" {
		more["use_vblk"] = bus
	}
	if now, _ := scalar(cfg["memory"]); mem > 0 && now != strconv.FormatInt(mem, 10) {
		more["memory"] = strconv.FormatInt(mem, 10)
	}
	boot, _ := scalar(cfg["boot"])
	if b := change["boot"]; b != "" {
		boot = b
	}
	edit := func() error { return c.setCDAndBoot(vmid, was.Drive, change[was.Drive], boot, more) }
	err = edit()
	if refused(err) && aboutVirtio(err) && more["use_vblk"] == "yes" {
		// Its disks are on IDE, whatever the manager remembers.
		more["use_vblk"] = "no"
		err = edit()
	}
	if refused(err) { // it may be locked by another task for a moment
		time.Sleep(refusedAgain)
		err = edit()
	}
	return err
}
