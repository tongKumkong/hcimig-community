package vmware

// Who holds a disk file of the VM.
//
// VMware cannot merge a VM's disks while another VM has one of their files
// open, and its change tracking of such a disk does not answer either. Mostly
// that is a backup proxy: a VM to which a backup product attached the disk to
// read it, and which still has it. vSphere's fault names the file at best and
// never the VM, so the person who has to take the disk off there would have to
// look through every VM.

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

var deltaNo = regexp.MustCompile(`-\d{6}\.vmdk$`)

// diskBase is a disk file's name without the number of a snapshot's file: the
// same for all files of one disk.
func diskBase(file string) string { return deltaNo.ReplaceAllString(file, ".vmdk") }

// Holders says which other VMs use a disk of this VM, in words; "" when none
// does, and when it cannot be asked. It reads the disks of the VMs on this
// VM's datastores. A linked clone of the VM is none: it has files of its own
// and only reads one that nothing is merged into.
func (c *Client) Holders(vm string) string {
	ctx, cancel := ctxTimeout(5 * time.Minute)
	defer cancel()
	v, err := c.vmInfo(ctx, vm)
	if err != nil || len(v.AllStores) == 0 {
		return ""
	}
	mine := map[string]string{} // file -> the disk's label
	for _, d := range v.Devices.disks {
		mine[diskBase(d.FileName)] = d.Label
	}
	spec := propSpec("VirtualMachine", "name", "config.hardware.device")
	for _, ds := range v.AllStores {
		spec += objSpec(ds, true, `<selectSet xsi:type="TraversalSpec">`+tag("name", "vms")+tag("type", "Datastore")+
			tag("path", "vm")+tag("skip", "false")+`</selectSet>`)
	}
	seen := map[string]bool{vm: true}
	var out []string
	err = c.retrieveEach(ctx, spec, func(oc objContent) error {
		dv := oc.Props["config.hardware.device"]
		if dv == nil || seen[oc.Ref.Value] {
			return nil
		}
		seen[oc.Ref.Value] = true // a VM on two of the datastores may come twice
		for _, d := range parseDevices(dv.Kids).disks {
			if label := mine[diskBase(d.FileName)]; label != "" {
				out = append(out, fmt.Sprintf("%s is in use by VM %q too (%s)", label, oc.Props["name"].str(), d.FileName))
			}
		}
		return nil
	})
	if err != nil {
		c.logf("vmware: looking for another VM that uses the disks of %q: %v", v.Name, err)
	}
	return strings.Join(out, "; ")
}

// leftOver is l as an error, with who holds the file when a lock is in the way.
func (c *Client) leftOver(l LeftError) error {
	if IsFault(l.Err, "FileLocked", "FileFault", "CannotAccessFile", "GenericVmConfigFault") {
		l.Holder = c.Holders(l.VM)
	}
	return &l
}
