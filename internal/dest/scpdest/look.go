package scpdest

// A new VM that does not start is started from the boot image, which looks at its disks and
// writes nothing to them (dest.Looker). It goes there as for a new copy (Reimage) and back
// as at a cutover (BootDisk), but keeps its network cards and their MAC addresses, its
// cores and its display: the system that comes back is to find what it had.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"hcimig/internal/dest"
	"hcimig/internal/scp"
	"hcimig/internal/trace"
)

const lookDrive = "ide2"

// imageIn: the CD drives that hold one of hcimig's images.
func imageIn(s scp.Server) (left []string) {
	for _, cd := range s.CDs {
		if strings.Contains(cd.Location, "hcimig") {
			left = append(left, cd.ID)
		}
	}
	return left
}

// notHere marks SCP's word that it has no such VM any more.
func notHere(err error) error {
	if scp.IsNotFound(err) {
		return fmt.Errorf("%w (%v; it was deleted there or is in SCP's recycle bin)", dest.ErrVMGone, err)
	}
	return outcome(err)
}

func linuxType(t string) bool { return strings.HasPrefix(strings.ToLower(t), "l") }

// LookReady (dest.Looker).
func (d *Driver) LookReady(vm *dest.VM, was dest.LookWas) (dest.LookWas, error) {
	ctx, cancel := d.stepCtx(createTimeout)
	defer cancel()
	s, err := d.server(ctx, vm)
	if err != nil {
		return was, notHere(fmt.Errorf("reading the VM's record: %w", err))
	}
	was.On, was.OSType, was.Tools, was.Drive = stateOf(s) != "stopped", s.OSType, s.ToolsInstalled, lookDrive
	was.MACs = nil
	for _, c := range s.Cards {
		if c.MAC != "" {
			was.MACs = append(was.MACs, strings.ToLower(c.MAC))
		}
	}
	for _, cd := range s.CDs {
		if cd.ID == lookDrive && !strings.Contains(cd.Location, "hcimig") {
			was.CD = cd.ImageID
		}
	}
	if s.BusKnown { // somebody may have changed it since the cutover
		was.Virtio = s.VirtIO
	}
	_, err = d.bootImage(ctx, nil)
	return was, notYet(err)
}

// LookStart (dest.Looker).
func (d *Driver) LookStart(vm *dest.VM, was dest.LookWas) error {
	ctx, cancel := d.stepCtx(createTimeout)
	defer cancel()
	im, err := d.bootImage(ctx, nil)
	if err != nil {
		return notYet(err)
	}
	sp := d.tl.Step("power.look", trace.F{"server": vm.ID, "image": im.Name})
	if err := d.stop(ctx, vm); err != nil {
		return sp.End(notHere(err))
	}
	if was.OSType != "" && !linuxType(was.OSType) && was.OS != "" {
		// SCP takes VirtIO disks for a Linux VM; the type comes back with its own disk.
		if err := d.setOS(scp.Optional(ctx, optionalWait), vm, scp.LinuxOS, 0); err != nil {
			d.tl.Infof("the guest type of VM %s could not be set to Linux for the boot image (%v): carried on", vm.ID, err)
		}
	}
	if _, err := d.c.SwitchToCD(ctx, vm.ID); err != nil {
		return sp.End(notHere(fmt.Errorf("letting the VM start from its CD drive: %w", err)))
	}
	if _, err := d.c.SetCDImage(ctx, vm.ID, lookDrive, im.ID); err != nil {
		return sp.End(notHere(fmt.Errorf("putting the boot image into the VM's CD drive: %w", err)))
	}
	s, err := d.server(ctx, vm)
	if err != nil {
		return sp.End(notHere(fmt.Errorf("reading back that the VM starts from the boot image: %w", err)))
	}
	in := false
	for _, cd := range s.CDs {
		in = in || cd.ID == lookDrive && (cd.ImageID != "" || cd.Location != "")
	}
	if !in || s.BootKnown && !s.CDFirst {
		return sp.End(errors.New("SCP took the changes, and does not show that the VM starts from the boot image"))
	}
	if err := d.start(ctx, vm, s); err != nil {
		return sp.End(notHere(fmt.Errorf("starting the VM from the boot image: %w", err)))
	}
	return sp.End(nil)
}

// LookEnd (dest.Looker).
func (d *Driver) LookEnd(vm *dest.VM, was dest.LookWas, end dest.LookBack) (own bool, err error) {
	ctx, cancel := d.stepCtx(createTimeout)
	defer cancel()
	s, err := d.server(ctx, vm)
	if err != nil {
		return false, notHere(fmt.Errorf("reading the VM's record: %w", err))
	}
	sp := d.tl.Step("power.look-end", trace.F{"server": vm.ID, "power": stateOf(s), "start": end.Start})
	in := imageIn(s)
	if stateOf(s) != "stopped" && !end.Image &&
		(end.Runs || len(in) == 0 || s.BootKnown && !s.CDFirst || s.ToolsInstalled && !was.Tools) {
		// It runs its own system: only the image is taken out. A drive that is empty lets
		// the VM go on to its disk.
		sp.Set("own_system", true)
		if len(in) == 0 {
			return true, sp.End(nil)
		}
		if _, err = d.c.EmptyCDs(ctx, vm.ID, in); err == nil {
			err = d.imageGone(ctx, vm)
		}
		return true, sp.End(notHere(err))
	}
	if err := d.stop(ctx, vm); err != nil {
		return false, sp.End(notHere(err))
	}
	// As at a cutover: the disks while it is a Linux VM, then its own type.
	if _, err := d.c.SwitchToDisk(ctx, vm.ID, scp.SwitchOptions{KeepIDE: !was.Virtio}); err != nil {
		return false, sp.End(notHere(fmt.Errorf("letting the VM start from its own disk: %w", err)))
	}
	opt := scp.Optional(ctx, optionalWait)
	if was.OSType != "" && !linuxType(was.OSType) && was.OS != "" {
		if err := d.setOS(opt, vm, scp.GuestOSFor(was.OS), 0); err != nil {
			d.tl.Event(trace.Warn, "power.look-end", fmt.Sprintf("SCP did not take the guest type of VM %s back (%v): it is Linux there now, and it was %s. The system starts with any: set it in SCP when the VM is off", vm.ID, err, was.OSType), trace.F{"server": vm.ID})
		}
	}
	if was.CD != "" {
		if _, err := d.c.SetCDImage(opt, vm.ID, lookDrive, was.CD); err != nil {
			d.tl.Event(trace.Warn, "power.look-end", fmt.Sprintf("SCP did not take back what was in the CD drive of VM %s before (%v): the drive is empty now", vm.ID, err), trace.F{"server": vm.ID})
		}
	}
	if err := d.imageGone(ctx, vm); err != nil {
		return false, sp.End(notHere(err))
	}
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
func (d *Driver) imageGone(ctx context.Context, vm *dest.VM) error {
	s, err := d.server(ctx, vm)
	if err != nil {
		return fmt.Errorf("reading back whether the boot image is out of the VM's CD drive: %w", err)
	}
	if left := imageIn(s); len(left) > 0 {
		return fmt.Errorf("SCP took the change, and the boot image is still in the VM's CD drive (%s)", strings.Join(left, ", "))
	}
	return nil
}
