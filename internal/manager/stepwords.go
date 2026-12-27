package manager

// The steps a machine can stop at, in words: for the texts that leave the
// manager in English (hcimig ctl, the API's cause_text, notifications). The
// console names the same steps from its own list (stepname.* in i18n.js), in
// both languages; a test keeps the two the same.
var stepNames = map[string]string{
	"address.ahead":          "Look whether the new VM's IP address is free, before a cutover",
	"address.look":           "Look for the source's IP address on the new VM's network",
	"address.network":        "Check the new VM's network",
	"address.new":            "Set the new VM's IP address",
	"boot.switch-to-disk":    "Boot the new VM from its own disk",
	"connect":                "Connect the source to the new VM",
	"disk.hash":              "Check what the new VM already has",
	"disk.open":              "Open the disk",
	"disk.send":              "Compare and send changed blocks",
	"disk.write":             "Write to the new VM's disk",
	"finalize":               "Adapt the system to HCI",
	"finalize.detect":        "Detect the OS",
	"finalize.fstab":         "Fix disk names in fstab",
	"finalize.grub":          "Fix the boot loader (GRUB)",
	"finalize.initramfs":     "Rebuild initramfs (boot drivers)",
	"finalize.mount":         "Mount the copied system",
	"finalize.not-adapted":   "The copied system could not be adapted",
	"finalize.newdisks":      "Make the new and empty disks",
	"finalize.partitions":    "Re-read the partition tables",
	"finalize.registry":      "Enable Windows disk drivers",
	"finalize.scan":          "Find the filesystems",
	"finalize.starts":        "Check that the new VM will start",
	"finalize.uefi":          "Install the UEFI fallback loader",
	"finalize.unmount":       "Unmount the copied system",
	"group.give-up":          "Cutover of the group given up",
	"group.go-back":          "Going back with the whole group",
	"guest.look":             "Look at the copied disks: what the machine is used for",
	"hook.before-start":      "Cutover hook: before the new VM is started",
	"pass.done":              "Finish the copy",
	"pass.start":             "Start the copy",
	"power.dest-off":         "Power off the new VM",
	"power.dest-on":          "Start the new VM",
	"power.source-cut":       "Cut the power of the source",
	"power.source-off":       "Shut down the source",
	"power.source-wait":      "Wait until the source is off",
	"provision.attach-iso":   "Attach hcimig's boot image",
	"provision.check":        "Check the destination (datastore, network, boot image)",
	"provision.create":       "Create the new VM",
	"provision.power-on":     "Start the new VM from the boot image",
	"provision.reimage":      "Start the new VM from the current boot image",
	"provision.upload-image": "Upload the boot image",
	"provision.upload-iso":   "Upload the boot image to SCP",
	"scp.address":            "Give the new VM the source's address in SCP",
	"scp.allocate":           "Hand the new VM to the SCP tenant",
	"scp.find":               "Find the new VM in SCP",
	"scp.place":              "Put the new VM into its SCP group and networks",
	"source.changed-areas":   "Ask the platform what changed",
	"source.clock":           "Compare the clock of the VM's host",
	"source.disk-set":        "Check the source still has the same disks",
	"source.freeze":          "Pause writes on the source (freeze)",
	"source.image":           "Image the snapshot disk (Nutanix)",
	"source.moment":          "Bring the final copy to one point in time",
	"source.net-shut":        "Shut the source's network for the final copy",
	"source.open":            "Open the source disks",
	"source.read":            "Read the source disk",
	"source.services":        "Stop or start the chosen services on the source",
	"source.services-run":    "Which services run on the source",
	"source.services-stay":   "The stopped services stay stopped on the source",
	"source.snapshot":        "Take a snapshot or checkpoint",
	"source.space":           "Check free space on the source datastore",
	"source.thaw":            "Resume writes (thaw)",
	"source.turn":            "Final copy waits for its turn in the group",
	"source.unreadable":      "Source areas that could not be read",
	"source.volume-group":    "Volume group of the snapshot, read over iSCSI (Nutanix)",
	"source.vss":             "Take Windows shadow copies (VSS)",
	"tools.load":             "Put the guest tools into the new VM",
}

// stepWords: a step's name in words; its key where the table has none (a
// step that a newer agent reports).
func stepWords(step string) string {
	if w := stepNames[step]; w != "" {
		return w
	}
	return step
}
