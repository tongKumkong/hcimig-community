# After the migration: what is different on the new VM

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This page is for the engineer who runs a migration with hcimig and for the customer who has to agree
to a maintenance window. It answers four questions:

- What is different between the source machine and the new VM on Sangfor HCI, for Linux and for Windows?
- What does hcimig change by itself, and where?
- What happens with the HCI guest tools (vmTools) when their automatic install is switched on, and when
  it is switched off?
- What must a person check or do by hand afterwards?

Everything here is taken from the code of this repository (the adaptation script
`bootimg/rootfs/usr/lib/hcimig/finalize.sh`, the HCI driver `internal/dest/hci/hci.go`, the manager
`internal/manager/`). What has really run on a real system, and what is only built and tested locally,
is listed at the end (section 10) and in the status table of [reference.md](reference.md#status--read-this-first).
Where this page and that table differ, the table is right.

Words used on this page:

- **Source**: the machine being migrated (a physical machine, or a VM on VMware, Hyper-V, Nutanix or
  another HCI).
- **New VM**: the VM on HCI that receives the copy. The manager names it `mig_<source name>_<date>-<time>`
  unless you type another name ("Name of the new VM").
- **Cut over**: the console's button. It runs the final copy, adapts the copied system to HCI (the
  "adaptation"), and switches the new VM to start from its own disk.
- **The job's record**: on the machine's page, "What happened, step by step" lists every step with its
  id (for example `finalize.initramfs`) and the "Activity log" keeps the adaptation's own lines. The
  diagnostics download contains the same.

Every change hcimig makes, also on the source and its platform, with the overrides and an audit checklist: [changes.md](changes.md).

## 1. Summary

| Aspect | Source | New VM on HCI | Done by hcimig? | What you do |
|---|---|---|---|---|
| Disks and data | Its disks | The same content, block for block, up to the moment the final copy read it. Files the adaptation changes (sections 3 and 4) are the only differences. | Yes | Stop the services on the source, or treat them as down, from the start of the final copy until the new VM is up: what the source writes after the final copy has read it does not reach the new VM. |
| A disk chosen to be new and empty | Its volumes and files | The same size and place, the same drive letter or UUID, the same label, the same permissions on the first folder, and no files. | Yes, where a person chose it | Look whether the program that writes there has made its folders again (Linux: section 3.4). Make folders that were shared from it by hand, with their permissions, and restart the new VM: it shares them again then. |
| Disk size | As on the source | Rounded up to whole GiB. A larger GPT disk gets its backup header moved to the new end. Partitions and file systems are **not** grown. | Partly | Grow partitions yourself if you want the extra space. |
| Disk controller | Whatever the source had (VMware PVSCSI/LSI, Hyper-V, physical RAID, ...) | VirtIO disk (HCI "Support VirtIO") when the copied system was found to carry the VirtIO disk driver; emulated IDE otherwise. | Yes | If the VM is on IDE, see sections 3 and 4: it starts slowly (minutes of black screen in the boot loader). |
| Network card model | Whatever the source had | VirtIO for every card when the copied system was found to carry the VirtIO network driver (Linux: `virtio_net` for every kernel; Windows: `netkvm` installed, or put in from HCI's tools image and installed at the first start); Intel e1000 otherwise (Server 2003, very old Linux); Realtek RTL8139 for a Windows that has a driver for that card and none for the e1000 (Windows XP). The machine's page and the report say which, and why. | Yes | Nothing. A fixed model for one machine can be set through the API (`nic_model`). |
| Network the card is on | The source's networks | The network chosen for the cards on that network of the source: at the set-up ("Networks of the new VM"), by a mapping rule or in a list. Where nothing is chosen: the destination's network, for **every card**. A source read by its agent names no networks, so the subnets of its cards stand for them ("Cards on 192.0.2.0/24"). A card that the new VM had only for the copy (operations.md, 5.8) is gone. | Yes | Choose one for each when the source has cards on several networks. "Checked before starting" names cards that are on different networks and would all get the same one. |
| MAC address | The source's | New addresses from HCI. With "Keep the same MAC addresses": the source's addresses. On HCI the new VM has addresses of its own while it copies and gets the source's at cutover, when it is switched to its own disk. When that cutover is given up and the new VM goes back to copying, it has its own again; on a destination you operate yourself, from the moment you create the VM. | Yes | On HCI: choose "taken off the network" or "shut down" for the source at cutover. By default hcimig does nothing to the source (see "The source machine" below): the new VM then starts beside it with the same MAC addresses, and you must take the source off the network yourself first, or cut over with the new VM left off. On a destination you operate yourself: keep the new VM on a network the source is not on until the source is off. Routers and neighbours have to learn the new addresses: a new Linux whose tools hcimig installs announces all its IPv4 addresses at its first start, and Windows does it by itself; for any other system see "Only some of its addresses answer" in [operations.md](operations.md). |
| IP settings | Linux and Windows: what the system's own settings say | Linux: the system's own settings, unchanged, except that old MAC addresses written in them are replaced by the new ones. Windows: the new card is new hardware and starts with DHCP; **fixed IPv4 settings are set again on it at the first start** when it is certain which card they belong to (section 4.4; run on the lab). Another address that you gave the new VM is written in place of the old one, on both (operations guide, 5.7). HCI's own address injection is not used (its fields are sent empty). | Windows: yes, when the card is certain (switchable) | A DHCP system gets an address from DHCP for the new MAC (a reservation by MAC no longer matches unless the MAC was kept). A **Windows** system with a fixed address: read the machine's page. "fixed IP settings: in place" means check the address after the first start; "not given back" means set what the log lists (section 4.4). |
| Interface names (Linux) | `ens160`, `eth0`, ... | The same names, pinned to the new MAC addresses by a udev rule. | Yes | Check `ip addr` after the first start (section 3.5). |
| Host name | As on the source | Unchanged | No (block copy) | Nothing. |
| Machine identity (Windows SID, Linux `/etc/machine-id`, SSH host keys, certificates) | As on the source | Unchanged: the disks are copied block for block and the adaptation does not touch these. | No | The new VM and the source must not both run on the same network. |
| Firmware | BIOS or UEFI | The same as the source reported (BIOS when unknown). Where the new VM is one that you made or changed yourself and starts with the other one, its page says so before the cutover, with what to do. UEFI: the fallback loader `EFI/BOOT/BOOTX64.EFI` is added if missing. Secure Boot must be off. | Yes | Nothing (UEFI Linux and Windows migrations to HCI have run on the lab). |
| Boot loader | As on the source | The same boot loader. Linux: `/dev/sdX` and `/dev/disk/by-id`, `by-path` names are replaced by `UUID=`. It is not reinstalled. | Yes | Nothing, unless the record has WARN lines. |
| CPU | Source's count | Same number of cores, as 1 socket; as more when they do not fit into one processor of the smallest node (docs/changes.md, "CPUs"). CPU type: the cluster's own setting for new VMs (HCI's "vCPU type", asked from HCI; on the lab `Haswell-noTSX`), unless the destination's parameter `cpu` names another. When that setting is too old for current systems (`core2duo`, `phenom`) or for this one, and every node runs a newer model, the VM gets the newer one. Whether a copied Linux runs on that type is tried on the new VM after the first copy: Red Hat's release 9 and its relatives need `Nehalem` or newer, release 10 `Haswell` or newer. When it does not, the check before starting says so, and a cutover waits instead of starting it. | Yes | Adjust in HCI if needed. |
| Memory | Source's size | Same size, but at least 2048 MB (the boot image needs it during the copy). A Hyper-V VM with dynamic memory: a fixed size, the most that VM was seen with. | Yes | A source with less than 2 GB now has 2 GB; lower it in HCI if you wish. |
| Limits and guarantees (a CPU limit or reservation, reserved memory, shares, a ceiling of disk operations, the bandwidth of a card) | As somebody set them on VMware or Hyper-V | None. hcimig reads them from the platform and names them: on the machine's page, in the record when the new VM is made, in the report, and in its Excel file for all machines in one column. A limit that comes from a storage policy, a resource pool or a port group is not seen. | No, on purpose: many are leftovers, and a limit nobody knows of makes a machine slow | Where somebody pays for one or relies on it, set it on the new platform. |
| Time and clock | As on the source | The adaptation does not change time zone, NTP or clock settings. The new VM starts with the clock of the node it runs on; the new system says what its clock shows, and the check after the cutover names one that is off and that no time service has set right (docs/operations.md, 8.7a). | No | Nothing, unless the check says so. Give a system that had its time from the old platform a time server. |
| Old platform tools (VMware Tools, open-vm-tools, Hyper-V integration services) | Installed | VMware Tools and open-vm-tools are taken out of the new VM (section 5.5; run on the lab): on Linux during the adaptation, on Windows at the first start. Other platforms' tools stay and are named. The source keeps its tools. | Yes, by default (Settings, or `remove_old_tools=off`) | Read the row "Guest tools of the old platform" on the machine's page; uninstall yourself what it names as left for you. |
| HCI guest tools (vmTools) | Not there (unless the source was an HCI VM) | Installed by themselves at the first start when "Install HCI tools (vmTools) after migration" is on (the default). | Yes (switchable) | If the machine's page says "guest tools: their install failed in the new VM", install them yourself (section 5). |
| Licences and activation tied to hardware or MAC | Valid on the source | hcimig changes none and activates nothing. A Windows XP or Server 2003 that came with its machine (OEM) or was bought in a box is named before the cutover: it will ask for activation, and after some days it lets nobody sign in. A later Windows that came with its machine (Server 2008, Vista and newer) is named, too: it runs on, but its licence stays with that machine. One that activates other PCs (KMS), and one that its Hyper-V host activates (AVMA), are named as well. After the first start each Windows since 7 and Server 2008 R2 says itself when it is no longer activated (section 13.6). The new VM has different hardware (CPU type, disk serial numbers, disk controller, network card) and, unless kept, another BIOS UUID and other MACs. Licence services are named before the cutover, and of a FlexNet server what its licence is bound to (section 13.6). | No | For Windows, what the check after the cutover says. Check every application licence tied to hardware or MAC, Office among them. |
| Devices on a cable and special cards (a licence key on USB, serial lines, a capture card, a tape drive) | Connected | Not there: a copy of the disks does not have them. What is found on the machine is named before the cutover, with what to do about it (section 13.9). | No | Map the device to the new VM on its platform, or what the line on the machine's page says. |
| Backup | In its backup jobs | In no backup job: hcimig does not add it. A backup knows a machine by its platform's id or by its BIOS UUID, and both are new (the BIOS UUID unless you keep it, section 13.6), so a job that names the old VM does not take the new one, and a backup agent inside the system counts as a new computer. | No | Add the new VM to a job and make a full backup. Keep the restore points of the old machine; they are not continued. |
| Second copy elsewhere | Perhaps one: Hyper-V Replica, vSphere Replication or a Nutanix protection domain keeps it at another site | None: hcimig sets none up, and the old one belongs to the old machine. The report has "Set up a second copy elsewhere again" as left to do for every machine whose platform said that one of these was set up. A replication in the storage, by another product, or of a machine read by the agent is not seen | – | Set one up for the new VM on the new platform and test it. Keep the old machine and its copy until then. |
| hcimig agent | On the source, if one was used | Its copy is removed from the new VM during the adaptation; the agent removes itself from the source after cutover (a source left running: once the new VM is started, so that a cutover that waits for a person can still copy again). Both unless "Remove the agent after cutover" is unticked. | Yes | See "Clean up" on the machine's page. |
| The source machine | Running | What you chose under "The source at cutover": left as it is (the default: hcimig does nothing to it), taken off the network (its network cards are disabled, it keeps running, nothing is unplugged or reassigned), or shut down. Never deleted. | Only what you chose | Left as it is: take it off the network or shut it down yourself before the new VM is used. Taken off the network: to go back, enable its network cards again. Shut down: to go back, start it again. Delete it only when you are satisfied with the new VM. |

## 2. What the new VM is made of

The manager creates the VM through HCI's API (`internal/dest/hci/hci.go`, `createVM`) and changes it
once more at cutover (`BootDisk`).

| Setting | While the copy runs | After cutover |
|---|---|---|
| Name | `mig_<source name>_<date>-<time>` (the console uses the browser's clock), or the name typed in "Name of the new VM" | unchanged |
| CPU | cores = the source's CPU count (2 if unknown), up to 4 while it copies (docs/changes.md, "CPUs"); 1 socket, or more for a VM larger than one processor of a node; type = the cluster's own vCPU type unless the destination sets `cpu` or a newer type is needed (docs/changes.md, "CPU model"; `Haswell-noTSX` only when HCI does not say) | the source's count of cores; the type is unchanged |
| Memory | the source's size, at least 2048 MB (Hyper-V with dynamic memory: the most the VM was seen with) | unchanged |
| Firmware | BIOS, or UEFI when the source boots with UEFI | unchanged |
| Disks | one per source disk, boot disk first (slots `ide0`, `ide1`, `ide3`, ...; `ide2` is the CD drive), qcow2, dynamic (thin with metadata preallocated; a very large disk is thin: docs/changes.md, "Disks"), on the datastore and storage policy of the destination | unchanged |
| Disk type | VirtIO ("Support VirtIO" on), guest type Linux (`l2664`): the boot image runs in the VM | VirtIO when the adaptation reported `RESULT virtio=yes`, IDE otherwise. For a Windows system HCI shows "Support VirtIO" as off until its tools are installed, although the disks are VirtIO: do not save a change to the VM's settings on HCI before then, or HCI moves the disks to IDE (the record says so at `boot.switch-to-disk`). If HCI refuses VirtIO for the guest type, IDE (the record says so in `boot.switch-to-disk`) |
| Guest type | Linux 64-bit | the migrated system's type, taken from the system name the source reported (for example "Windows Server 2016" gives `ws1664`) |
| Network cards | one VirtIO card per source card that the source works with (docs/changes.md, "Network cards"; one card if the source reported none), each on the network chosen for it, else on the destination's, connected: the boot image has the driver, and a VirtIO card is not limited to an emulated 1 Gbit link | VirtIO when the adaptation reported `RESULT virtio_net=yes`, e1000 otherwise; each card keeps its MAC address, network and connect state (set in an edit of its own while the VM is powered off; the record says so at `boot.switch-to-disk` and `boot.nic-model`). A job's `nic_model` sets one model for both |
| MAC addresses | generated by HCI, or the source's with "Keep the same MAC addresses" | unchanged |
| CD drive `ide2` | the hcimig boot image, boot order CD first | emptied, boot order disk first |
| Second CD drive (HCI tools image) | loaded at the start of Cut over (step `tools.load`), see section 5 | the VM is powered off at cutover; HCI says this image is gone after a power-off (not yet checked on the lab) |
| Power | started from the boot image | powered off, switched to its disk, started again if "Start the new VM after cutover" is ticked (default on) |

Other values the VM is created with, as API fields (their names in HCI's console were not checked):
`onboot=0`, `ha_enable=1`, `balloon_memory=1`, `numa=1`, `hotplug=3` (CPU and memory can be added
while the VM runs), `timing_sync_vm_clock_enable=0`, `tpm_enabled=0` (`1`, "Enable TPM 2.0", when the source has a TPM or the machine's setting asks for one: see "The new VM's TPM" in section 11), `graphic_type=cirrus` (a UEFI VM: `std`, Standard VGA, see docs/changes.md),
`mouse_type=usb`, a new BIOS UUID (the source's with "Keep the same hardware id", section 13.6). Change them in HCI if your standard differs.
`onboot=0` is HCI's "Power on at node startup": switch it on for a machine that must start by itself after a
power cut.

**Through SCP (a pool with no HCI sign-in) the VM is made by SCP and differs in a few settings**
(`internal/scp/config.go`): memory and disks are rounded up to whole GB; memory ballooning and
CPU and memory hot-add are off (NUMA, dynamic disks, Pause-Loop Exiting and, for Linux too, the KVM clock
are asked for, as on HCI; an SCP that refuses them makes the VM without them, and the record says so); the board is Q35 (the only one SCP 6.12's call takes); the CPU model is
whatever SCP and its HCI give a new VM (hcimig does not send one; when the new VM's processor lacks what
the system needs, the machine is warned about as soon as the VM reports in: change the VM's CPU type and
start it from the boot image again); a new BIOS UUID as well, unless the source's is kept (section 13.6). The cards are VirtIO while the VM copies and VirtIO or e1000 after the cutover on both routes (the model is set with SCP's edit of the VM's cards, which keeps each card's address and network). A Windows with one or two disks has its own guest type already while the boot image runs, one with more from the cutover on. A team that wants one
standard for every migrated VM sets these in HCI or SCP after the cutover. On a lab HCI 6.12 with 60
hand-made VMs both values of each of these settings were in use, so neither route's choice is unusual.

With a **hand-made** destination ("manual"), you create the VM yourself from the list the manager
shows, and after the final copy you remove the ISO, set the VM to start from disk 1 and start it. The
manager tells you to use IDE if the system does not carry the VirtIO disk driver.

## 3. Linux: what the adaptation changes

The adaptation runs inside the new VM, from the boot image, after the last block of the final copy is
written. It works on the copied disks, uses the system's own tools in a chroot, and never stops at a
step that fails: a step that cannot be applied writes a WARN line and the others still run. It ends
with "finished: guest adapted, no warnings", "finished with N warning(s)" or, when no system could be
adapted, "finished: nothing was adapted". One line before that says whether the new VM finds its disk with
what the system starts from (`RESULT starts=yes`, `ide`, `no` or `unknown`, with the reason); after `no`
and `unknown` the cutover waits for a person ([operations.md](operations.md) 8.4).

### 3.1 Steps, files and when each is skipped

| Step id in the record | What it does | Files it changes in the migrated system | Skipped when |
|---|---|---|---|
| `finalize.partitions` | re-reads the partition tables; moves the backup GPT header to the end of a larger disk; writes a table made for sectors of 4096 bytes anew for the new VM's disk with sectors of 512; gives the boot sector of an old Windows (XP, Server 2003) the numbers of the new VM's BIOS | the disk's GPT backup header; the partition table of a disk that had sectors of 4096 bytes; sectors per track and heads in the boot sector of such a Windows and its partition table | never (the move only for GPT disks that grew; the other table not when a partition is NTFS, BitLocker or ReFS, WARN; the boot sector only when its numbers do not fit) |
| `finalize.scan`, `finalize.detect` | finds the file systems, LVM and software RAID, and the Linux root (a file system with `/etc/fstab`) | none | option `fix_linux=0` (not offered in the console) |
| `finalize.mount` | mounts the root and `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var` as the system's own fstab says; a root that is a read-only snapshot (SLE Micro, openSUSE MicroOS) is made writable for the adaptation and read-only again at its end, and an `/etc` that is an overlay is opened as the running system sees it | none | |
| (between `finalize.mount` and `finalize.initramfs`, when the migration made software RAID sets plain disks, section 12) | the system no longer looks for the sets | `ARRAY` lines in `/etc/mdadm.conf` or `/etc/mdadm/mdadm.conf` commented out (`# hcimig: this RAID set is a plain disk on this VM:`); the `mdmonitor.service` links in `/etc/systemd/system/*.wants/` deleted when no set is left; `/dev/mdN` and `/dev/md/NAME` names replaced by `UUID=` (with the next two steps) | the sets are copied as they are |
| (before `finalize.initramfs`, when LVM's settings name the old disks) | asks the system's own LVM which volumes it finds on the new disks; when one it uses is missing, takes what hides it out of the way | `/etc/lvm/devices/system.devices` renamed to `system.devices.hcimig-<UTC time>`; a `filter` in `/etc/lvm/lvm.conf` or `lvmlocal.conf` that names the new disks too (`sda` becomes `x?[hsv]da`), or is put into comments where that is not enough | LVM finds its volumes as it is |
| `finalize.initramfs` | makes sure every kernel's ramdisk can find a VirtIO or IDE disk (section 3.2) | `/etc/dracut.conf.d/99-hcimig.conf`, or `/etc/initramfs-tools/modules` and `initramfs.conf`, or `/etc/mkinitcpio.conf`, or `/etc/sysconfig/kernel` (SUSE), and the ramdisks in `/boot` or on the EFI partition that are rebuilt | never (WARN when a ramdisk lacks a driver and none of these tools exists) |
| `finalize.fstab` | replaces `/dev/sdXN`-style names, `/dev/mdN` names of sets made plain, and `/dev/disk/by-id`, `by-path` names by `UUID=`; gives a line whose disk was left out of the copy the option `nofail` (section 3.4), and a line where nothing is mounted on the source (section 13.8); writes udev rules that know a partition by the serial number of its old disk (Oracle ASM) a second time, by the partition's own identity. A rule for a whole disk is named instead (WARN): change it on the new VM | `/etc/fstab`, `/etc/crypttab`, `/etc/udev/rules.d/99-hcimig-disks.rules` (new), `/etc/systemd/system/local-fs.target.requires/` | option `fix_names=0` |
| `finalize.grub` | the same replacement in the boot loader's files; an old system whose menu starts a kernel for Xen alone is set to its ordinary kernel. HCI's tools do not install while that Xen kernel is still in the system: remove its package in the new VM and restart | `/etc/default/grub`, `/etc/kernel/cmdline`, `/boot/grub/grub.cfg`, `/boot/grub2/grub.cfg`, `menu.lst`, `grub.cfg` and `grub.conf` on the EFI partition, `loader/entries/*.conf` in `/boot` and on the EFI partition, `extlinux.conf`, `/etc/sysconfig/grub`, and the kernel's options in `grubenv` (release 8 of Red Hat's family) | option `fix_names=0` |
| `finalize.nics` | keeps the interface names (section 3.5) | `/etc/udev/rules.d/70-hcimig-net.rules` (new); `70-persistent-net.rules` and `30-net_persistent_names.rules` emptied; the old MAC replaced by the new one in `ifcfg-*` (also SUSE's `/etc/sysconfig/network/` and `/etc/sysconfig/networking/`), netplan, NetworkManager, `/etc/network/interfaces*`, `/etc/systemd/network/*`; the old card's driver replaced by the new card's in netplan, NetworkManager and `/etc/systemd/network/*`, where an entry for the card asks for it. On old systems (section 3.8): the network records in `/etc/sysconfig/hwconf` rewritten for this VM's cards (records of cards it does not have are taken out), the `alias ethN` line in `/etc/modprobe.conf` or `/etc/modules.conf`; `LINKDELAY=30` added to the `ifcfg-*` of DHCP cards where the system's network service knows it (section 3.8, switch `fix_linkdelay=0`); a `70-hcimig-net.rules` of an earlier run deleted where udev is too old; on a machine that cloud-init set up in a cloud, and where it would run again: `/etc/cloud/cloud-init.disabled` or `/etc/cloud/cloud.cfg.d/99-hcimig.cfg` (new; section 3.6, switch `fix_cloud_init=0`); SUSE 9 and 10: files named after the card's address (`ifcfg-eth-id-<MAC>`, `ifroute-`, `ifservices-`) get the new address in their names | no network card to pin. The naming rule alone is left out when the system has no `/etc/udev/rules.d` or a udev older than 098 |
| `finalize.tools` (lines `tools state`) | places the HCI tools installer for the first start (section 5) | `/var/lib/hcimig-tools/` (with `report.conf`, 0600, and `report.sh`, `hcimig-report` when the new VM reports to the manager), `/etc/systemd/system/hcimig-vmtools.service` and its link in `multi-user.target.wants`, or two lines in `rc.local` (an `rc.local` with mode 0755 is created when the system has none) | switched off, tools already installed, no tools image, or no way to run it at the first start |
| `finalize.agent-cleanup` | removes the copy of the hcimig agent that came with the disks | the paths the agent reported (`hcimig*` program, its log spool); the agent's start-up entry (`hcimig-agent.service` in the systemd unit folders, the `# hcimig-agent` line in `rc.local`); `log-spool-*` folders, then the folder if empty, in `/tmp/hcimig`, `/var/tmp/hcimig` and `~/.cache/hcimig` of root and of each user in `/etc/passwd` | the job keeps the agent, or no agent was used: then only what hcimig had noted on the source goes (`/var/lib/hcimig/stopped-services.json` and the agent's own `log-spool-*` folders) |
| `finalize.unmount` | unmounts the system | | |
| `finalize.uefi` | adds the fallback loader `EFI/BOOT/BOOTX64.EFI` (a copy of `shimx64.efi`, or SUSE's `shim.efi`, with the other files of its vendor folder; of `grubx64.efi` with its `grub.cfg`; or of Red Hat 6's `grub.efi` with its `grub.conf` as `BOOTX64.conf`) | the EFI system partition, also one that is kept on two disks as a RAID set | BIOS system (no EFI partition), the loader is already there, or option `fix_uefi=0` |
| `finalize.cleanup` | writes everything to disk, stops LVM and RAID | | |

Files the adaptation creates get the SELinux label of a neighbouring file, and files it edits are
rewritten in place, so their owner, mode and label stay (one exception: the `rc.local` line of the agent
is removed with `sed -i`, which writes the file anew). On a file system that is full a file is not
touched, and a warning names it. The part of an ext4 file system that is kept for root counts as room: a
root that `df` shows at 100% can still be adapted. It does not ask for a full SELinux relabel.

### 3.2 Ramdisk (initramfs)

Which kernel uses which ramdisk is read from the file names and, where these do not carry the kernel's
version, from the boot menu itself: `grub.cfg`, `menu.lst`, `extlinux.conf` and the entries in
`loader/entries` under `/boot` or on the EFI partition (Arch, Alpine, systemd-boot, openSUSE with
GRUB2-BLS). A unified kernel image (one `.efi` file with kernel and ramdisk) is looked into; hcimig does not
make such a file anew, and says so when it lacks a driver.

**Before the first start, only the ramdisks of the kernels that the system starts by itself are made ready**: its
newest kernel, and one that GRUB's default or saved entry names. The machine is off for these. Those of its other
kernels are looked at by the new system, after its first start and with its own tool: one after the other, behind
everything else that runs (lowest priority for CPU and disk), and a restart goes on with what is left. One that has
the driver is kept. A new one is made aside and looked through before it takes the place of the old one, which stays
when anything fails. `/var/log/hcimig-vmtools.log` on the new VM has a line for each. The platform's tools are
installed after that: their installer refuses while the ramdisk of any kernel lacks VirtIO.

All of them are looked at before the start, as many side by side as the new VM has CPUs (and memory and room for),
where the new system could not do it: without systemd, with another tool than dracut or update-initramfs, when the
new VM does not report to the manager, when `/boot` is not mounted for writing or GRUB is set to start another
kernel once, and when a kernel that the system starts by itself got no good ramdisk, because the others are then what
is left to start it with.

A kernel that has no ramdisk for the new VM in the end is named in the check after the cutover, with the command that
makes one ([operations.md](operations.md), "Its other kernels"). When all went well, nothing is said.

A ramdisk that already has the driver of the new VM's disk is **kept as it is**: `virtio_blk` and
`virtio_pci`, and the driver of any other controller that a disk of this VM is on now. `ata_piix` and `sd_mod`
are asked for too when the disks are to stay on IDE, when the system turns out not to start from VirtIO
(section 3.3), and for a VM that hcimig does not operate. A driver that is built into the kernel counts; one
that the kernel does not have at all is not asked for. So a system that comes from KVM or HCI keeps its
ramdisks. The record says "ramdisks kept: all N need nothing more to find the disk of the new hardware".

Otherwise **the missing drivers are added to the ramdisk the system has** (dracut, update-initramfs, or no
tool at all). It is unpacked, the drivers and what they need are copied in from the system's own
`/lib/modules` (as plain `.ko` files, also where that folder has them compressed), the system's own `depmod`
makes its list of modules again, and it is packed as it was, but quickly, because the machine is off for it: the
file grows by a tenth or so (not where `/boot` has no room for that). Everything else in
it stays.

It is **rebuilt with the system's own tool** only when it has no udev (Red Hat 5 and older), waits for a disk
by a name of the old hardware, is packed in an unknown way or fails a check afterwards, when LVM's settings
were changed for the new disks, and with mkinitcpio, mkinitfs and SUSE's mkinitrd.

SUSE's dracut writes into the ramdisk itself which LVM volumes, RAID sets and encrypted volumes it opens
before the root, and the start waits for each of them. That list stays, without the RAID sets that are plain
disks on the new VM (a swap area on a set of its own), and a ramdisk that is rebuilt gets the same list.

| Tool found in the system | What is changed in its settings, for this ramdisk and those of later kernels |
|---|---|
| dracut (Red Hat family, SUSE 12 and later) | `/etc/dracut.conf.d/99-hcimig.conf` with `add_drivers+=` and the VirtIO, IDE and AHCI drivers. This file is written even when every ramdisk is kept, so the ramdisks of later kernels carry them too. For a full build it says `hostonly="no"` instead (a ramdisk for any hardware), and stays that way; not where the ramdisk holds a list of what it opens (SUSE): there only this one build is for any hardware. |
| update-initramfs (Debian, Ubuntu) | the VirtIO, IDE and AHCI modules added to `/etc/initramfs-tools/modules`; `MODULES=dep` changed to `MODULES=most` in `initramfs.conf`. Also written when the ramdisks are kept. |
| mkinitcpio (Arch) | a `MODULES+=(...)` line in `/etc/mkinitcpio.conf`; all ramdisks rebuilt when one lacks a driver |
| mkinitfs (Alpine) | `virtio scsi ata` added to `features=`; all ramdisks rebuilt when one lacks a driver |
| mkinitrd | SUSE style: modules added to `INITRD_MODULES` in `/etc/sysconfig/kernel`, all ramdisks rebuilt; Red Hat 4/5 style: `mkinitrd --with=...` per kernel, the ramdisk it replaces kept beside it as `<name>.before-hcimig`, and only for kernels 2.6.18 and later or without a built-in IDE driver (section 3.8) |

**A new ramdisk never overwrites a good one.** It is built aside (in `/var/tmp`, or in memory when that has
too little room), looked through, and only then put in place: beside the old one and renamed when `/boot` has
room for both, else in the old one's place, with a copy of the old one kept elsewhere until the new one has
been compared. What fits neither way is not begun. It is not used either when it lacks a driver, or lost a
program the old one needed to open the root disk (LVM, RAID, encryption). In all these cases the old ramdisk
stays as it was, and a warning says so with the numbers. A kernel the system starts by default that ends
without a good ramdisk fails the step, whatever the other kernels have.

On the lab, a full build of one ramdisk took 33 of the 40 seconds of a Linux adaptation; a kept ramdisk
costs nothing. Rocky Linux 9.6 with four kernels, measured on a test machine with two CPUs (2026-12-27): 8 s before
the start, where the four took 53 s one after the other in earlier releases. The other three took two minutes in the
new system, while it ran.

### 3.3 VirtIO or IDE

The new VM's disk is VirtIO only when the adaptation proved all three: the ramdisk step succeeded,
every kernel that has a ramdisk carries `virtio_blk` (one whose ramdisk waits for the first start is not
asked, section 3.2), and `/etc/fstab` no longer names a disk as
`/dev/sdX`, `/dev/hdX` or `/dev/xvdX` (a line for a CD or floppy drive, or one with `noauto` or `nofail`,
does not count; nor do names that no IDE disk has either, such as `/dev/cciss/...`). The record shows `RESULT virtio=yes` or `RESULT virtio=no (the
disk stays on IDE)` and, for no, the reason (line `initramfs virtio`). A system on IDE starts very slowly
on HCI (the boot loader reads the disk at a few hundred KB/s). After you have made the ramdisk carry
`virtio_blk`, you can turn on "Support VirtIO" in the VM's advanced settings on HCI. A system whose
kernels have no VirtIO driver at all (kernel 2.4 and early 2.6: Red Hat / CentOS 3 and 4) stays on IDE;
the platform's tools do not change that.

**More than three disks on IDE.** On HCI (and on SCP, whose VMs are HCI VMs) a VM with IDE disks shows
its system only the first three: IDE has four places and the CD drive takes one. A fourth disk is on
the platform, complete, and the system does not see it; a file system on it is missing and a software
RAID set with a member there starts degraded (seen on the lab). hcimig therefore:

- refuses at set-up a migration that is sure to end that way: more than three disks together with
  "stays on an IDE disk" (`virtio=off`, also when switched later), with `disk_bus=ide`, or with "leave
  the copied system as it is" when the source's own disks are not VirtIO disks. The message names the
  ways out;
- when only the cutover finds it out (the adaptation found no VirtIO driver in a machine with more
  than three disks), warns before the system starts (step `boot.ide-disks`), says it in the machine's
  status ("N of its M disks are not visible to its system on IDE"; job field `ide_hidden`) and puts it
  first under "Left to do" in the report. Nothing is lost: once the system has the VirtIO disk driver,
  "Support VirtIO" on the VM shows it every disk.

A new VM that SCP makes has a second CD drive, with the platform's tools, and with three disks or more it
shows two of them on IDE (job field `vm.ide_seen`). A machine with three disks that is known to stay on
IDE gets its new VM without that drive and sees all three.

### 3.4 Disk names

Only names that depend on the old hardware are replaced (`/dev/sda2`, `/dev/cciss/c0d0p1`,
`/dev/nvme0n1p3`, `/dev/disk/by-id/...-part2`, `/dev/disk/by-path/...-part2`). `UUID=`, `LABEL=`,
`PARTUUID=` and LVM names are left alone, because they do not change. When a `by-id` or `by-path` name
fits more than one disk, or two such names fit the same one (the disk of one was left out of the copy, and its
folder would get the data of the other), it is left unchanged and the record has the WARN line "cannot tell which disk
... was". When `/etc/fstab` mounts a folder by such a name, the cutover waits for a person: write the
`UUID=` on the source and cut over again. In the boot loader's files, replace it after the first start.

**A folder whose disk was left out of the copy**, as a disk on USB is unless somebody ticked it. Without its disk, a line such as
`UUID=... /data ext4 defaults 0 2` makes the start wait 90 seconds and then stop in the repair shell. When
no disk of the new VM has the `UUID=`, `LABEL=`, `PARTUUID=`, `by-id`, `by-path`, LVM or RAID name of a
line, the line gets the option `nofail` on the new VM; nothing is changed on the source. The system starts,
the folder is empty, and a WARN line names it: see to it that no service works in it (a database can make
itself a new, empty one there). When the disk is added to the VM later, the line mounts it again at the next
start. The same is done for what is mounted below that folder or from it (a bind mount), for a swap area,
for a volume in `/etc/crypttab`, and for a systemd mount unit that the start requires. Lines with `noauto`,
`nofail` or `_netdev`, and network shares, are left alone. Two cases wait for a person or for a look:

- the missing folder is `/boot`, `/boot/efi`, `/efi`, `/usr` or `/var`: the system cannot be without it, the
  line stays as it was and the cutover waits. Copy that disk too, or correct the line on the source;
- the copy has an encrypted volume or another container that cannot be opened here: the name can be inside.
  The line stays as it was, and a WARN line says both cases.

**A folder on a disk that is new and empty, as chosen** (`new_empty` in the hand-off record, "New and empty on
the new VM" in the report). Its line in `/etc/fstab` is unchanged: the new file system has the UUID and the label of the old one,
so it is mounted at the same place, with the same owner and rights at its first folder. Folders that `/etc/fstab` binds from
it, or mounts something at, are there too. All other folders and files are missing. Look whether the
program that writes there has made its folders again; where it has not, make them, with the owner that they had on the
source, and restart that program. When the file system could not be made, a WARN line names the disk, and the line has the
option `nofail`: the system starts, and the folder is on the system's own disk until you make a
file system there.

Which disk a plain name such as `/dev/sdb1` meant is known when an agent in the running system read the
disks. For a machine read through its platform, or started from the hcimig image, it is worked out: the
line for `/` is the file system that is opened as `/`; the system's own table of names
(`/etc/blkid.tab`, old systems) says it; only one disk has partitions that fit and that no other line
names; an ext4 file system was last mounted at the folder the line names. When several disks still fit,
the disk that the hcimig image had under that name is taken, or, for a machine read through its platform,
the one at that place in the order the disks have on the source. This is done only if nothing speaks against
it, and a WARN line names the folders to look at.
A line that means nothing on a disk known in this way (its partition is gone, or a swap area is none any
more) stays as it was, as on the source, and the other lines with that disk's name are changed all the same.
When more names fit a disk than there are disks, the disk of one was left out of the copy: without one of
the proofs above none of them is taken for it, so that no folder gets the data of another.
When that cannot be told either, the line stays as it was, a WARN line names the disks that fit, and the
cutover waits for a person before the new VM is started: write the `UUID=` on the source and cut over
again. For a folder on a disk that was left out of the copy, give the line the option `nofail` instead, or
take it out: without its disk the new VM would stop in its repair shell. A line with `nofail` or `noauto`
does not make it wait. Nor does a swap area, such as one on a disk that was left out of the copy: the new
VM starts without it (systemd first waits 90 seconds for it), and a WARN line says what to write. Only
where Upstart starts the system (Ubuntu up to 14.10) does such a line wait too, because its `mountall`
asks at the console. A system from before systemd whose start scripts mount the folders (CentOS 5 and 6,
for example) also starts without one whose line ends in `0` (not checked first), such as an old USB disk:
when no disk of the new VM fits that line, the cutover does not wait for it either.

A swap area that gets a new key at every start (`/etc/crypttab` with `/dev/urandom`) has no UUID: its line
gets the partition's own name, `/dev/disk/by-partuuid/...`. Such a volume is written over at every start, so
this is done only when the partition is certain. Otherwise the line stays as it was, a WARN line names it,
and the new VM starts without that swap area until the partition's name is written there.

A system whose boot program does not know `UUID=` (Red Hat / CentOS 3 and 4: their `nash` reads only
`LABEL=` and device names) gets `LABEL=<label>` when the file system has a label, or the IDE name
`/dev/hdaN` when it is on the VM's first disk and every kernel has the IDE driver built in. When
neither is certain, the boot menu file keeps the name as it was, with a WARN line, and `/etc/fstab` gets
`UUID=` (which the `mount` and `fsck` of such a system read; its `swapon` may not: check `swapon -s`).

**Disks from iSCSI storage.** Read by the agent, such a disk is copied like a local one and is a plain disk
of the new VM. When every disk of its target was copied, the target's entry is set to be signed in to by
hand only (`node.startup = manual`), or the new VM would have the disk twice. A target of which no disk was
copied stays as it is: the new VM signs in to it under the same name as the old server, so the old server
must be off, or off the network, before the new VM starts. The machine's checks and the Cut over dialog say
so. With multipath the paths of one disk count as one. Check with `iscsiadm -m session` and `lsblk`.

### 3.5 Network cards

The adaptation runs on the new VM itself, so it sees the new VM's cards. It pairs them with the
source's cards in order (first with first) and writes a udev rule that gives each new MAC the name the
system used before. With the agent inside the source system, that is the name the agent saw. A source
read from outside (a VM read through VMware, Hyper-V, Nutanix or SCP, an image file, a machine started
from the boot image) does not know the names: the platform only has labels (`Network adapter 1`, `nic0`,
`net0`). There the names come from the system's own network settings (netplan, `ifcfg-*`,
NetworkManager, `/etc/network/interfaces`, systemd-networkd, udev's `70-persistent-net.rules`):

- An entry that is tied to a card's old MAC address goes to that card, whatever the order.
- An entry with a pattern instead of a name (netplan `match: name: "ens*"`, as in cloud-init's vSphere
  example and Debian's cloud image): the card gets a name that fits. One that something else in `/etc`
  uses comes first (a firewall, keepalived), else a usual one (`ens192`).
- An entry that asks for the old card's driver (netplan `driver: hv_netvsc` on Azure, `Driver=` of
  systemd-networkd, `driver=` of NetworkManager): the new card's driver is written in its place. A file
  of the distribution stays as it is (`/usr/lib/systemd/network/80-ec2.network` of Amazon Linux 2023,
  which is for Amazon's drivers only): a changed copy in `/etc/systemd/network` counts instead of it,
  without Amazon's packet size (`MTUBytes`).
- An entry that asks for neither: no name is pinned, the system names the card itself.

At the end the adaptation checks that these settings are for a card of the new VM. For netplan it asks
the system's own netplan, which works on a copy of the files, without a network. If none of the settings
is for a card of the new VM, the record has a WARN line with what they ask for.

- For each card that has its address from DHCP the record says whether the new VM is given another one
  there, and in one line for all: `RESULT dhcp-addrs=192.0.2.10=card 198.51.100.7=id`. `card`: the DHCP
  server goes by the card's MAC address, the new VM gets another address. `same`: by an identifier that was
  copied with the system, it gets the same address. `id`: by one that is copied in part, it can be the same.
  Nothing is changed for it. It decides whether the new VM is started beside a source that still runs
  (operations guide, "The source's IP address is in use on the new VM's network").
- If the new VM has a different number of cards than the source, the record has a WARN line: check the
  network settings.
- **Another address that you gave the new VM** (operations guide, 5.7) is written into the files that hold the old
  one, each in its own form: `ifcfg-*` of Red Hat and SUSE, `/etc/network/interfaces`, netplan, NetworkManager,
  systemd-networkd. With it go the gateway, the network and broadcast lines, the routes through the old gateway and,
  when you gave some, the DNS servers. A second address and routes of the old network stay in the file as
  comments; in the same network they stay in force. A file in a form hcimig does not know (the address twice in it, for one) stops all of it: nothing is
  changed, and the record and the page say why. `RESULT new-addrs=192.0.2.10=198.51.100.20` names what was set,
  `RESULT old-addr-in=/etc/hosts` the files under `/etc` that still name an address which the new VM no longer has.
- **Settings for more cards than the new VM has**, left behind by a template or an earlier card: a source
  that is read from outside does not say which of them is in use. On VMware the card's slot says it
  (slot 192 is `ens192`). Elsewhere the card gets a name that the system brings up by itself (`ONBOOT`,
  `STARTMODE`, `autoconnect`, `auto`), and of several the one NetworkManager had up last. The record names
  the others. When a card of the source was left out, the cards behind it keep their own settings.
- If the system's own settings name no card at all (seen on the lab: a netplan with `ethernets: {}`), the
  record says so, and whether any settings for a wired card were found.
- Addresses, gateways and DNS servers in these files are not changed. Only the old MAC is replaced by
  the new one where a file names it.
- **Cards in a bond.** The bond stays as it is set up. For a physical machine the new VM gets one card
  for the bond (the platform's own switch has the spare lines; the others can be chosen when the machine
  is set up); a VM keeps a card for each. The agent
  reports each card with the MAC address it was built with (the running system shows the bond's for all
  of them), and the address of the bond, or of a VLAN or bridge on it, with the bond's first card. The
  machine's notes say which cards form which bond: put those the new VM gets on the same network. An address on an
  Open vSwitch bridge is not found this way. "Keep the same MAC addresses" gives each card
  its own.

How to check: `ip addr` shows the expected names; `cat /etc/udev/rules.d/70-hcimig-net.rules` shows the
pinning. On an old system without that rule (section 3.8), `HWADDR=` in `ifcfg-ethN` carries the new MAC.

**The card model.** The new VM copies with VirtIO cards. The adaptation checks every kernel the system
may start (those with a kernel or ramdisk in `/boot`): each must carry `virtio_net` and `virtio_pci`,
built in (`modules.builtin`) or as a module. The network driver does not have to be in the ramdisk: the
card is brought up after the root file system is mounted. The record says `RESULT virtio_net=yes (all N
kernel(s) carry virtio_net)` or `RESULT virtio_net=no (a kernel lacks the VirtIO network driver
(<kernel>:<module>))`, and the cutover gives the cards VirtIO or e1000 accordingly. The interface names
do not depend on the model: the naming rule matches the card's MAC address (and `DRIVERS=="?*"`, which
any driver satisfies), and a predictable name (`ens18`) comes from the card's PCI slot, which the
platform keeps. On an old system that names a card's driver (section 3.8: `alias ethN` in
`modprobe.conf`, kudzu's `hwconf`), the adaptation writes the driver and PCI ids of the card the system
meets at its first start, not of the card it copies with (e1000, `8086:100e`, when the system has no
`virtio_net`).

### 3.6 What else changes on Linux

**cloud-init, on a machine that it set up in a cloud** (Azure, Amazon EC2, OpenStack, a vSphere template
that uses it). At every start cloud-init asks its cloud whether this is still the same machine. The new
VM does not have that cloud. Most systems then leave cloud-init off by themselves, and nothing is
changed. Some do not: Ubuntu 16.04, Amazon Linux, and every system whose `datasource_list` names one
cloud only. They would take the new VM for a new machine: DHCP in place of the fixed address, new SSH
host keys, the password of the first user locked, after minutes of waiting at the start. The adaptation
asks the system's own `ds-identify` whether cloud-init would run on the new VM. If it would, it is
switched off by the file `/etc/cloud/cloud-init.disabled` (on a system without systemd it is told to
keep what it knows, by `manual_cache_clean: true` in `/etc/cloud/cloud.cfg.d/99-hcimig.cfg`). The record
says so. To let cloud-init run again, delete the file.

What cloud-init ran at every start on the source (scripts in `/var/lib/cloud/scripts/per-boot`,
`bootcmd`) then no longer runs; a WARN line names it. `fix_cloud_init=0` leaves cloud-init as it is.

Nothing else. The adaptation does not touch the host name, `/etc/hosts`, `/etc/machine-id`, SSH host
keys, users, services, the time settings, or application configuration. The one piece of software it
removes is the old platform's tools (open-vm-tools, VMware Tools; section 5.5), unless that is switched
off; Hyper-V daemons that came with the distribution stay.

### 3.7 Which Linux systems

| | State |
|---|---|
| Ubuntu 22.04 on LVM, BIOS, systemd, update-initramfs | **run** on the lab: from VMware (through the collector) and from HCI; ramdisk kept; started to the login prompt |
| Ubuntu 16.04, 18.04, 20.04, 22.04 and 26.04 with the agent | **run** on the lab: started on HCI from a VirtIO disk with a VirtIO network card, services running, HCI tools installed by themselves |
| Debian 12, BIOS and UEFI | **run** on the lab |
| Red Hat Enterprise Linux 9.4 (SELinux enforcing) and Oracle Linux 9.4 (UEFI, UEK) with the agent | **run** on the lab |
| dracut: Rocky Linux 9.6 (UEFI, LVM, SELinux enforcing), AlmaLinux 9.9, Fedora 45 and openSUSE Leap 16.0 on Btrfs (cold copies, BIOS and UEFI) | **run** on the lab |
| dracut on SUSE: SUSE Linux Enterprise 12, 15 and 16.1 on Btrfs (agent, BIOS) | **run** on the lab |
| mkinitcpio (Arch), mkinitfs (Alpine), SUSE mkinitrd | built, tested with stand-ins only |
| Systems without systemd (CentOS/RHEL 6, SLES 11, Ubuntu 14.04): HCI tools through `rc.local` | CentOS 6.6 **run** on the lab (agent in the guest): copied, cut over, started from a VirtIO disk, tools installed through `rc.local`. See section 3.8 for its first start after the tools |
| CentOS 3.9, 4.8 and 5.4 (machine started from the boot ISO) | **run** on the lab: each started on the new VM and answered on the network without help (section 3.8). CentOS, not RHEL itself |
| UEFI on HCI | **run** on the lab (Debian 12, Rocky Linux 9.6; the VM stays UEFI through the cutover) |
| Several network cards, `ifcfg` / NetworkManager / ifupdown / networkd guests | container tests only, apart from the systems above |

### 3.8 Old Linux systems (Red Hat / CentOS 3, 4, 5 and 6, and systems of that age)

The agent runs on Linux 2.6.32 and later. An older system (RHEL/CentOS 5 and before, SLES 10) on a VM of
VMware, Hyper-V, Nutanix or SCP is copied while it runs, read through its platform. Any other machine with
such a system is migrated switched off: *Add a machine → Powered-off machine*, started from the boot ISO,
which needs a 64-bit processor and about 1.1 GB of memory, whatever the system on the disks is (give a
smaller VM 2 GB and a 64-bit processor type for the migration, and set the new VM's memory on the set-up
form). The install command says so itself on such a kernel, before it downloads anything. On RHEL/CentOS 6
before 6.7 the system's `curl` cannot speak TLS 1.2; the command then fetches the program with `wget`, or
over plain HTTP where that cannot either, and the SHA-256 check decides as before whether it is run.

What the adaptation does differently there, each from a run on the lab and from the system's own source
code. **With these changes CentOS 3.9, 4.8 and 5.4 each started on the new VM on the lab and answered on
the network without a hand's help** (kudzu took about a second and changed nothing; no kernel panic on
4.8; the tools were not scheduled and the record says why).

| System trait | What happened on the lab | What the adaptation does now |
|---|---|---|
| kudzu (Red Hat / CentOS 3 to 5) keeps a hardware list in `/etc/sysconfig/hwconf` | Without this change, CentOS 5.4: at the first start kudzu saw the old card gone, renamed `ifcfg-eth0` to `ifcfg-eth0.bak` and removed the `alias eth0` line: no network | the card's record in `hwconf` is rewritten to describe this VM's card, in the fields kudzu compares: address, driver, description (from kudzu's own table where the system has one), PCI vendor, device and subsystem numbers. kudzu then finds the hardware it has on record and changes nothing. Records of cards this VM does not have are taken out. `HWADDR=` carries the new MAC; the `alias ethN <driver>` line is set to the driver this system's kernels have for the new card (left alone, with a line in the record, when none is found). (Taking the records out instead makes kudzu show "Hardware configuration timed out" for 30 seconds at **every** start: seen on CentOS 3.9.) |
| udev older than 098 (CentOS 5, SLES 10): knows `SYSFS{}`, not `ATTR{}` | CentOS 5.4: the naming rule lost its condition and renamed `lo` to `eth0` | no naming rule is written; in an existing `70-persistent-net.rules` or `30-net_persistent_names.rules` the old MAC is replaced by the new one instead of emptying the file. The record says "not written: udev older than 098" |
| no udev at all (kernel 2.4: CentOS 3) | CentOS 3.9: nothing of the network step ran, `ifcfg-eth0` kept the source's `HWADDR`, and `ifup` refused the card ("has different MAC address than expected") | the MAC is replaced in the `ifcfg` files without a naming rule, also under `/etc/sysconfig/networking/` |
| `mkinitrd` of Red Hat / CentOS 4 with the root on LVM | CentOS 4.8: the ramdisk rebuilt in the adaptation left out the LVM step and the new VM ended in a kernel panic | a kernel before 2.6.18 with the IDE driver built in keeps its ramdisk (the new VM's disk is IDE there, which such a kernel finds by itself). Where a ramdisk is rebuilt, the one it replaces is kept as `<name>.before-hcimig`, and a rebuilt ramdisk that lost a step the old one had (`vgscan`, `vgchange`, `raidautorun`, `mdadm`, `cryptsetup`, `mkrootdev`) is thrown away and the old one put back |
| boot program that does not know `UUID=` (CentOS 3 and 4) | not run yet | section 3.4 |
| no VirtIO serial driver in any kernel (CentOS 3, 4, 5.4) | CentOS 5.4: the tools were scheduled, could not install, and the manager waited for them | the tools are not placed; the record says "not scheduled: no VirtIO serial driver in this system's kernels" |

CentOS 3.9 and 4.8 run from an IDE disk on the new VM (`hda`); CentOS 5.4 starts from a VirtIO disk.

**RHEL/CentOS 5 and 6: the card's link at the first start after the tools.** A system with `virtio_net`
gets VirtIO cards at the cutover (section 3.5), so this change no longer happens there; the rest of this
paragraph is about a system whose cards are e1000. After the platform's tools
are installed, HCI changes the VM's network card from e1000 to VirtIO at the next start. At that one start
the card's link came 8.1 to 8.5 s after the system's network service asked for it (lab, CentOS 6.6, five
runs); the service waits 5 s, then gives up for good ("Determining IP information for eth0...
failed; no link present"), and the VM had no address until `ifup eth0` or a restart. Later starts have the
link at once. The adaptation therefore adds `LINKDELAY=30` to the files of cards that get their address
by DHCP (`/etc/sysconfig/network-scripts/ifcfg-*`; the service's own setting, the wait ends when the link is
there). Run by hand on the lab with that line in place: the VM got its address by itself. The adaptation
writing the line itself is proven on CentOS 5.4 (the two lines at the end of `ifcfg-eth0`, the
record line, the first start not slowed) and on CentOS 6.6 (the same two lines, the file's mode,
owner and SELinux label unchanged, link 6.6 s late at the start with the changed card, address by itself). A
card with a fixed address, a bonding master and a bridge are not changed: there the setting is a plain sleep
at every start. A fixed address does not need it (run on CentOS 6.6: the link came 7.2 s late, the address
and the route were set before it and worked as soon as it was there; the system's check for an address
already in use runs without a link at that one start and so finds nothing). The other way, also run on the lab: a VM made with a VirtIO card from the start
(job setting `nic_model=virtio`, API) has no card change and no late link; it needs `virtio_net` in the
guest's kernel, which Red Hat 6 has.

## 4. Windows: what the adaptation changes

The adaptation finds the Windows system volume (a volume with `Windows\System32\config`, or `WINNT\System32\config`), mounts it with
the in-kernel `ntfs3` driver and, when that refuses or mounts it read-only ("the volume was not closed
cleanly"), with `ntfs-3g` and the option `remove_hiberfile`. The record names the driver used
(`finalize.mount`, line `mount driver`), and the kernel's own reason when `ntfs3` refused (line `mount ntfs3`).

A Windows that was **hibernated, or shut down with Fast Startup** (the default of a PC) and read while it was
off keeps its running kernel in `hiberfil.sys` and would wake it up on the new hardware. That state is given
up: the first 4 KB of the file, with the mark Windows looks for, become zeros (`ntfs-3g` deletes the file),
and Windows starts afresh. Nothing is lost after Fast Startup; after a real hibernation what was open and not
saved is. The check before starting says so when such a disk is read. For a full shutdown of the source use
`shutdown /s /t 0`.

NTFS writes a change of its own structures (the file table, the folders) into a **journal** first and to its
place some seconds later. A volume that Windows had not closed is whole only together with its journal: the
copy of a running machine without a shadow copy, the snapshot of a running VM whose Windows took no part in it,
a machine whose power was cut. Windows applies the journal when it opens the volume. Here the boot image opens
it first, so since 2026-12-26 hcimig applies the journal itself before a driver of Linux sees the volume. The
record says how many changes that were (`finalize.mount`, line `mount journal`); nobody has to do anything.
Before, `ntfs3` did it, and on the lab it left wrong names in the folders of a Server 2025. If a new VM was made
from such a copy before 2026-12-26, look at it once: `chkdsk C: /scan` (before Windows 8 and Server 2012
`chkdsk C:`) changes nothing and says whether something is wrong.

hcimig writes nothing when the journal holds something it does not know. It then tries `ntfs3` on a layer over the
volume, which is thrown away (line `mount journal_ntfs3`):
- `ntfs3` gets through the journal: it applies it on the volume, and the new VM starts. A warning asks you to look
  once on the new VM: `chkdsk C: /scan` (before Windows 8 and Server 2012 `chkdsk C:`);
- it does not: **nothing is written to the volume.** The new VM is not started, and the cutover waits for you before
  anything is done to the source. Shut Windows down on the source (`shutdown /s /t 0`) and copy it once more while
  it is off; a machine that the agent copies is started from the boot image for that. **Start anyway** is for a
  system that already has the drivers for the new VM: its Windows then applies the journal itself.

Every file record and folder block of NTFS carries the number of its last change. `ntfs3` always leaves the
journal empty, `ntfs-3g` does when Windows had not closed the volume. In an empty journal Windows **counts from
the start again**, below the numbers that are on the volume. When the power of the new VM was cut later, Windows
then left out the first change of everything that had not been changed since the migration: wrong names in
folders. So since 2026-12-26 the last thing written to the volume is the mark that `chkdsk` has for this case. It
says up to which number the volume has counted, and Windows goes on above it (`finalize.unmount`, line
`unmount journal`).

A Windows that was migrated before 2026-12-26 runs well, but keeps this weakness for a power cut. To end it,
order `chkdsk C: /f` and restart at a quiet time: `chkdsk` sets the same mark (seen on data volumes of both
Windows below). If the power was cut already, `chkdsk C: /scan` says whether something is wrong.

How far this is tried (lab, 2026-12-26): volumes of a Server 2025 and a Server 2008 R2 that were caught at work,
with clusters of 512 bytes to 64 KB. Their own `chkdsk` found nothing wrong after hcimig had applied the journal
and `ntfs3` had written to them. With the mark both went on above the old numbers, and of volumes caught in the
first moments of a new journal six of six came out sound, without it none of six. Then a Server 2025 and a
Server 2008 R2 were migrated whole, without shadow copies and while programs wrote: the journal was applied
(13,679 of 86,875 changes were not on the disk yet, and 1,897 of 1,897), `chkdsk` found nothing, and two hard
power cuts on each, during 10,000 and 8,000 file operations, left no damage. Other versions of Windows have not
been tried.

No volume is known so far whose journal hcimig refuses. What happens then was tried with the boot image's own
kernel, on volumes that it was made to refuse: `ntfs3` got through the `C:` of a Server 2008 R2, and refused four
that were caught at work; those stayed as they were.

The adaptation then edits the offline registry and copies files. Only the
system volume is adapted (the one exception: the first-start clean-up of unread shadow-copy stores in
section 5.2 runs on every volume).

### 4.1 Steps and changes

| Step id | What it does | Where |
|---|---|---|
| `finalize.mount` | mounts the system volume read-write | |
| `finalize.registry` | sets the inbox disk drivers that exist in this Windows (`atapi`, `intelide`, `pciide`, `msahci`, `storahci`, and `viostor`, `vioscsi` if present) to start at boot (`Start` = 0) and removes their `StartOverride` keys; where the hive has a critical device database (Windows XP/2003 and other older versions) also adds the IDE controllers (`atapi`, `intelide`, `pciide`) to it | `HKLM\SYSTEM\<current control set>\Services\...` |
| `finalize.registry` (line `registry virtio`) | gives Windows the VirtIO disk driver (section 4.2) | `System32\drivers\viostor.sys` (overwritten when the file is there without its service), `%SystemRoot%\Drivers\hcimig-virtio\`, the `viostor` service, the driver database (Windows 8 and later) or the critical device database (older), `DevicePath` in `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion` |
| `finalize.tools` (line `tools state`) | places the HCI tools installer (section 5) | `%SystemRoot%\Temp\hcimig-vmtools\` |
| `finalize.network` | reads what was set by hand on the network cards and, when the card is certain, places a script that sets it again at the first start (section 4.4); gives the old adapter another name | `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd`, `hcimig-net.ps1` where PowerShell is needed; the name of the old adapter in the SYSTEM registry |
| (part of `finalize.registry`) | one one-time service for the first start (section 5.2), placed when any of its jobs is needed: the network driver `netkvm`, the fixed network settings, quieting devices that have no driver, deleting unread shadow-copy stores, putting back the new-disk policy, the tools | `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd`, and as needed `hcimig-net.cmd`, `hcimig-hw.cmd`, `hcimig-vss.cmd`, `hcimig-disks.cmd`, `hcimig-report.ps1`, `hcimig-report.exe` with `report.conf` when the new VM reports to the manager), the service `hcimig-vmtools` (own process, automatic start, LocalSystem). Logs left in `%SystemRoot%\Temp`: `hcimig-net.log`, `hcimig-hw.log`, `hcimig-vss.log`, `hcimig-disks.log`, `hcimig-vmtools.log` |
| (part of `finalize.registry`) | new-disk policy "online" for the first start, so the data disks come up (put back at the first start, section 5.2; switch `fix_disks_online`) | `HKLM\SYSTEM\<control set>\Services\partmgr\Parameters\SanPolicy` = 1 |
| (part of `finalize.registry`, Windows before Vista) | disables the platform's USB pointer device (section 4.3; switch `usb_pointer_off=0`) | `HKLM\SYSTEM\<control set>\Enum\USB\Vid_0627&Pid_0001\...\ConfigFlags` (bit 1 added, or `0x41` for a new entry) |
| (part of `finalize.registry`, Windows before Vista on a virtual machine) | switches the drivers of a real processor off (section 4.3) | `HKLM\SYSTEM\<control set>\Services\` `Intelppm`, `Processor` and those the old processors name: `Start` = 4 |
| `finalize.agent-cleanup` | removes the copy of the hcimig agent | on the system volume only: the paths the agent reported; the agent's scheduled task `hcimig-agent` (`System32\Tasks\hcimig-agent` and its `TaskCache` keys in the SOFTWARE hive); `log-spool-*` folders, then the folder if empty, in `AppData\Local\hcimig` and `AppData\Local\Temp\hcimig` of every profile and of the system account, and in `Windows\Temp\hcimig`. When the job keeps the agent, or none was used: only what hcimig had noted on the source, that is `stopped-services.json`, `kernel-logger-started`, `shadowset-try.txt` and `shadows.txt` in `ProgramData\hcimig`, and the agent's own `log-spool-*` folders |
| `finalize.unmount` | unmounts and waits until the `ntfs-3g` process has written everything; then puts zeros between two entries of NTFS's list of access rights where the kernel's driver left something else (below) | the list `$Secure:$SDS`, up to 15 bytes in each place (line `access_rights` of the record) |
| `finalize.uefi` | UEFI: copies `EFI\Microsoft\Boot\bootmgfw.efi` to `EFI\BOOT\BOOTX64.EFI` if that is missing | EFI system partition |
| `finalize.registry` (Windows before 10 / Server 2016, switch `trust_platform_drivers`) | adds the certificates of the tools image's drivers (section 4.2) | `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<sha1>` |

**The logs of the registry.** A running Windows writes a change of its registry into a log beside the file
first (`SYSTEM.LOG1`, `SYSTEM.LOG2`) and, from Windows 8.1 / Server 2012 R2 on, into the file itself up to an
hour later; at its start it takes the logs over. The copy of a machine that ran is in that state. So before
anything is read or changed, hcimig takes the logs of SYSTEM and SOFTWARE over in the same way (record:
`registry log_SYSTEM`, "applied ..."). A log that is damaged, or does not belong to its file, is not used: the
record then has a warning that the last changes, up to about an hour, are missing on the new VM. To have
them, shut the source down and copy once more. The logs themselves and the other registry files (SAM,
SECURITY, the users' own) are left to Windows, which takes them over at its start.

A registry file is changed in a work copy in the boot image's memory, checked, and only what differs is
written back into the file, in its place. When that fails (no room, an error of the disk), the file is what
it was, and the record says why. hcimig's own changes are collected and written together, one time into
SYSTEM and one time into SOFTWARE; when those for SOFTWARE cannot be written together, each is tried by
itself. One process keeps both files open while they are read. With files of the size of a Server 2022 (93
and 26 MB) this step took 6 seconds on a test machine with 2 CPUs, against 26 to 30 when each question and
each change read a whole file.

Before hcimig's own changes the SYSTEM file, complete with its log, is copied to
`Windows\System32\config\SYSTEM.hcimig-bak`, when the volume has the room for it and 32 MB more. The copy is
**not removed** after a successful change: it stays in the migrated system. You may delete it once the
VM runs well. When the same disks are adapted once more before a first start has ended, the first copy is kept: the
file itself has hcimig's changes by then. No copy of SOFTWARE (`DevicePath`, the certificates, the agent's task) is kept. Files copied
before a registry change that then fails (`viostor.sys`, the
`Drivers\hcimig-virtio` folders, `Temp\hcimig-vmtools`, `Temp\hcimig-firstboot`) stay in place; without
their registry entries nothing starts them.

**When the system volume is nearly full.** Each file is copied whole or not at all, and only when there is
room: the driver packages with 8 MB to spare, the tools' installer with 32 MB to spare, the first-start
scripts with 16 MB free. What is not placed is named in the record with what to do: without the disk driver
the new VM stays on an IDE disk, without the scripts the fixed addresses are listed to be typed, without the
installer the platform's tools are installed by hand. The changes to the registry are made all the same.

**When `chkdsk` finds a corrupt security descriptor.** NTFS keeps the access rights of all files in one list
(`$Secure:$SDS`). hcimig sets the rights of the few files it places, and the kernel's NTFS driver adds them to
that list. It leaves the unused bytes before its entry as the disk had them, where Windows has zeros, and
`chkdsk C: /scan` then says "Found corrupt security descriptor entry". So after the last write hcimig puts the
zeros there (record: `unmount access_rights`). On a new VM that shows the message all the same, or was made by
an earlier release, no file is damaged: `chkdsk C: /spotfix` (before Windows 8 / Server 2012 `chkdsk C: /f`)
and a restart put it right.

The computer name, the domain membership, the SID, users, services, the time settings and the page
file are not changed (two machines of one computer name in one network: section 13.12). The network settings in the registry are only read; they are set again on the new
card by Windows' own `netsh` at the first start (section 4.4).

### 4.2 VirtIO disk driver

Windows can only start from a VirtIO disk if the driver is already inside it and registered as a boot
driver. There are three cases:

1. **The driver is already installed** (`viostor.sys` and its service exist, for example a source that
   was itself an HCI VM with vmTools): it is only made a boot driver. Nothing is copied.
2. **HCI's tools image is in a CD drive of the new VM** (the manager loads it at the start of Cut over,
   step `tools.load`, for every Windows system, whatever the tools setting is; the new VM keeps a copy in
   memory when it appears): `viostor.sys` for this Windows version is copied to `System32\drivers` and
   registered offline as a boot driver. The packages `viostor`, `vioscsi`, `netkvm`, `balloon` and
   `vioserial` of the same version are copied to `%SystemRoot%\Drivers\hcimig-virtio\<name>`, and that
   folder is added to `DevicePath`, so Windows installs them by itself when it meets the hardware. These
   files and the `DevicePath` entry stay in the system.
   On a Windows before Vista (XP, Server 2003) two more things are done so that this really happens there:
   the driver for the platform's USB 3.0 controller (`nusb3`, the maker's, signed by Microsoft) is copied
   as well, and the three certificates the tools image carries for its own drivers are added to the
   machine's certificate stores, because such a Windows without root updates cannot check their signature
   and then refuses them ("blocked (server install)" in its `setupapi.log`). Switch:
   `trust_platform_drivers`. Only a device for which the image has no driver for that Windows is marked
   "do not ask again" (on Server 2003: QEMU's configuration device).
   Windows Vista to 8.1 and Server 2008 to 2012 R2 get the same certificates and one more root, which the
   time stamps on their drivers lead to. Without them such a Windows refuses the network driver at its
   first start, and the new VM has no network until the platform's tools are installed. Certificates the
   Windows has already are not touched.
3. **Neither**: the system stays on IDE. The record says why ("no VirtIO disk driver in this Windows and
   no tools image in a CD drive of this VM", or "the tools image has no VirtIO disk driver for this
   Windows").

The driver folder on the tools image is chosen from the Windows version in the registry, and `amd64` or
`x86` from the presence of `Windows\SysWOW64`:

| Windows | Version | Folder on the tools image |
|---|---|---|
| Windows 10, 11, Server 2016, 2019, 2022, 2025 | 10.0 | `viostor\Win10\<arch>` |
| Windows 8, 8.1, Server 2012, 2012 R2 | 6.2, 6.3 | `viostor\Win8\<arch>` |
| Windows 7, Server 2008 R2 | 6.1 | `viostor\Win7\<arch>` |
| Windows Vista, Server 2008 | 6.0 | `viostor\Wlh\<arch>` |
| Server 2003, XP 64-bit | 5.2 | `viostor\Wnet\<arch>` |
| Windows XP | 5.1 | `viostor\WXp\<arch>` |
| unknown version with a driver database | | `viostor\Win10\<arch>` |

The record shows `RESULT virtio=yes (Windows carries the VirtIO disk driver: injected)` or `... present`,
or `RESULT virtio=no` with the reason. On the lab, Windows Server reached its lock screen about 2
minutes after power-on from a VirtIO disk and about 7 minutes from IDE.

HCI's console greys out VirtIO for a Windows guest type without vmTools; its API accepted it on HCI 6.12.
Should HCI refuse it, the manager falls back to IDE and the record says so (`boot.switch-to-disk`, WARN).

**The VirtIO network driver (`netkvm`).** The new VM copies with VirtIO cards. The migrated Windows keeps
them only when it can drive them (step `finalize.registry`, line `registry virtio_net`):

1. **Installed already**: `System32\drivers\netkvm.sys` and the `netkvm` service exist (the platform's
   tools were installed before). `RESULT virtio_net=yes (... present)`.
2. **Put in**: Windows Vista / Server 2008 or later, and HCI's tools image has `netkvm` for this version
   (the folder `netkvm\<Windows folder>\<arch>`, as for `viostor` in the table above). The package is
   copied to `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (also when the disk driver was installed
   already) and named in `DevicePath`; the one-time first-start script installs it with `pnputil` (the
   form by Windows version, as for the serial-port driver in section 5) **before** it gives back the fixed
   network settings (section 4.4), which wait for the card. Its lines are in
   `%SystemRoot%\Temp\hcimig-net.log`. `RESULT virtio_net=yes (... staged)`.
3. **Otherwise** (Windows XP / Server 2003: Windows of that age installs a network driver by itself only
   with Microsoft's own signature, which the platform's driver does not have. Seen on Server 2003 R2 SP2 in
   the lab, with the certificates added: the balloon and serial drivers went in, the network driver was
   blocked, and the VM had no network; no tools image; no package for this version): `RESULT virtio_net=no (<why>; the
   network cards become e1000)`, and the cutover gives the cards e1000, which Windows has a driver for. Windows XP has none:
   it knows the RTL8139, and gets that card (`RESULT nic_model=rtl8139`). A VirtIO card works in XP too, but only after a
   person allows its driver: shut the VM down, change the card's model to VirtIO on HCI, start it, and in the Found New
   Hardware wizard choose "No, not this time", "Install automatically" and "Continue Anyway" (the driver is already in the
   system; run on the lab, 2026-12-15). Windows asks because the driver has Sangfor's signature and not Microsoft's.

Case 2 **ran** on the lab with Windows 7 SP1: the network driver was installed at the first start, unattended,
and the VM came up with its network. Windows Server 2012 R2 (a disk image file), 2022 and 2025 and Windows 10
also came up with VirtIO cards. Windows Server 2008 R2 SP1 and Server 2008 SP2 also came up with VirtIO disks and cards (2026-12-15); Server 2012 is tested with stand-in registry hives only.

### 4.3 Which Windows systems

| | State |
|---|---|
| Windows Server 2016 / 2022 read from VMware (vCenter 6.7) without an agent, BIOS | **run** on the lab: started on HCI from IDE, and from VirtIO with the driver from `Win10/amd64`; HCI tools came up by themselves |
| Windows Server 2016, 2019 (UEFI), 2022 and 2025, Windows 7 SP1, Windows 10 22H2 (UEFI) and Windows 11 24H2 (UEFI, TPM 2.0) with the agent | **run** on the lab, started on HCI from a VirtIO disk |
| Windows Server 2022, generation 1 and 2 (UEFI), read from Hyper-V; Windows Server 2022 from Nutanix | **run** on the lab (Nutanix: at one site) |
| Windows Server 2003 R2 SP2, 32-bit (a disk image file) | **run** on the lab: see below |
| Windows Server 2012 R2 (a disk image file of Microsoft's evaluation) | **run** on the lab: started on HCI from a VirtIO disk with a VirtIO network card, HCI tools installed; it stops at Windows' own first-start setup, as such an image does. The agent inside it: not run |
| Windows Server 2008 R2 SP1, Windows Server 2008 SP2 (64-bit) | **run** on the lab |
| Windows Server 2012, Windows 8 / 8.1, 64-bit 2003, Windows XP | built, tested with stand-in registry hives only |

**Windows Server 2003 on HCI** (run on the lab with Microsoft's evaluation image, sent as an image file):

- It starts from a VirtIO disk with the driver from `viostor\Wnet\x86`, runs its own first-start set-up
  and gets its address by DHCP on the e1000 card. The platform's tools are left to a person (section 5.2).
- At its first start it tells the manager that it is up and which addresses it has, with hcimig's own small
  program (it has no PowerShell 2.0). Not on a FAT32 volume, where the one-time code for it could not be kept
  from other users. Not seen on a real one yet.
- **A restart or shutdown that never finishes** (an empty grey screen until the VM is powered off from the
  platform): Sangfor HCI attaches a USB pointer device (a USB tablet, `USB\VID_0627&PID_0001`) to a VM while
  the VM's web console is open, and Windows Server 2003 does not finish a restart or shutdown while it
  drives that device. The adaptation therefore **disables that device** in a Windows older than Vista /
  Server 2008 (`ConfigFlags` bit 1, what "Disable" in Device Manager sets; switch `usb_pointer_off=0`;
  undo: Device Manager, "Enable"); the web console's pointer then works as a PS/2 mouse. Run on the lab:
  with the device attached, the restart at the end of Windows' own first-start set-up and later restarts
  and a shutdown finished. With the switch off, or on a board where the platform names the device
  differently (then the first start disables it from the next start on): **close the web console of the
  VM before every restart or shutdown**. Not run: Windows XP, Server 2008 and later (Server 2022 restarts
  fine with the console open), and SCP's other board.
- The devices of the new VM get their drivers: the USB 3.0 controller and HCI's communication device are
  installed from the tools image at the first start (section 4.2: their packages and the tools image's
  three certificates are put in). Only the configuration device, for which the image has no driver for
  this Windows, is marked "do not ask again", so no Found New Hardware wizard opens at a sign-in.
- The drivers of a real processor (`intelppm.sys`, `processr.sys`, AMD's) are switched off in a Windows older
  than Vista: on a virtual processor they can stop it with a blue screen, soon after the desktop appears. In
  Device Manager the processor then shows as disabled (code 32), which costs nothing on a virtual machine. The
  old values are in the record. Seen in reports from other platforms, not on the lab, whose systems were never
  on real hardware.
- "At least one service or driver failed during system startup" on the lab image came from the driver of
  the *Virtual Machine Additions* it carries (made for Microsoft Virtual PC), not from hcimig; hcimig's
  `pciide` entry shows as "never started", which is not a failure.
- After a power-off from the platform, Windows Server 2003 asks at the next sign-in why it was shut down
  (its own Shutdown Event Tracker).
- A Windows of this age on a FAT32 volume (many a Windows XP) is found and adapted like one on NTFS. FAT32 has
  no rights: every user of the new VM can change the files on it, as on the source.

One Windows migration on the lab asked for a disk check afterwards ("Restart to repair drive errors").
`ntfs-3g` had been used; the likely cause is in section 4 (the volume's journal).

**Known before the cutover.** After the first copy the new VM's boot image looks at the copied Windows, read
only, and the machine's check before starting then says when its next start will probably fail: a name in the
filter lists of its disks or volumes whose driver is gone or disabled. A server that was not restarted since a
backup or security program was removed shows nothing of it, and stops with 0x7B at its next start, on the old
platform too. Repair the source before the cutover, without restarting it, and prove it with a test start.
hcimig does not take such a name out by itself. The same check names a system volume with less than 1 GB free,
and a **write filter** that is on (Unified, Enhanced or File-Based Write Filter, on kiosks, thin clients and
factory PCs): it throws away at every restart what was written, so the new VM would set its address and install
the platform's tools again at every start. Switch it off on the source for the move (`uwfmgr filter disable`, then
a restart), copy once more, and switch it on again on the new VM when its tools are installed. And it names a
Windows that is told not to start without its own hypervisor (`Mandatory` = 1 under
`HKLM\SYSTEM\CurrentControlSet\Control\DeviceGuard`): in a VM that needs nested virtualization, which hcimig does
not switch on. The cutover sets the value to 0 on the new VM, so that it starts, without Credential Guard and memory
integrity. Where your rules ask for these, switch nested virtualization on for the new VM before the cutover, if its
platform offers it; the value then stays as it is.

**When the new Windows stops at its first start.** By itself Windows restarts after a stop, and after the
second one it shows "Preparing Automatic Repair", which has no driver for a VirtIO disk and finds no Windows.
So for the first start the adaptation switches the automatic restart off (`AutoReboot` = 0 under
`HKLM\SYSTEM\<control set>\Control\CrashControl`): the blue screen with its stop code stays on the VM's
console. When the first start has ended well, the first-start script puts back what the source had; it counts
from the next start of Windows on.

When nobody saw the console, choose **See why it does not start** on the machine's page: hcimig reads the stop code
and what else says why from the new VM's disks (docs/operations.md, 8.7a). It finds it for a Linux too.

| On the console | Most likely | What to do |
|---|---|---|
| "A disk read error occurred", "NTLDR is missing", "Error loading operating system", or a black screen with a cursor, before any Windows logo (XP, Server 2003) | the boot sector reads the disk with the numbers of the old machine's BIOS | the adaptation puts in those of the new VM: look for the line `boot_sector` in the job's record. Below 4 GB they depend on the size of the disk: do not make such a disk larger than 4 GB afterwards |
| 0x7B `INACCESSIBLE_BOOT_DEVICE` | Windows does not reach its disk: no disk driver, or a filter driver of an old backup, security or platform product whose file is gone or that does not run here | the job's record: lines `virtio=` and `mount driver`. Set the VM's disk to IDE on the platform and start it. If it stops again, look at `UpperFilters` and `LowerFilters` of the classes disk, volume, SCSI and IDE controllers |
| 0xA5, "The BIOS in this system is not fully ACPI compliant" (XP, Server 2003) | the board of the new VM: a Windows of this age cannot read how a newer board (Q35, which SCP always gives) describes itself, nor the older board of HCI once the VM has about 3.5 GB of memory or more. Reported for this kind of platform, not tried on HCI or SCP yet | shut the VM down and give it 3 GB of memory or less. If it stops again and stands in an SCP pool, migrate it to HCI directly, which has the older board |
| 0xC0000221, or "a required file is missing or contains errors" | a file of Windows is missing or damaged on the copy | make the final copy again, with the source shut down |
| 0x74 `BAD_SYSTEM_CONFIG_INFO` | the registry | the same; the registry without hcimig's changes is `System32\config\SYSTEM.hcimig-bak` |
| the name of a `.sys` file under the code | that driver, often of a product for the old hardware | start Windows in Safe Mode and uninstall the product |
| it asks for activation and lets nobody sign in (XP, Server 2003) | the licence is bound to the old machine: a maker's copy (OEM) compares the BIOS, a boxed copy the hardware | it needs a licence for this VM; a volume licence does not ask. The check before the cutover names such a system. Microsoft moved activation by telephone to its Product Activation Portal in December 2025; whether that takes these versions is not known |
| black after the logo, no code | the picture or a slow first start: look at the VM's disk activity on the platform before a reset; two resets bring the repair | wait while the disk works; then try the display adapter "Standard VGA". On Sangfor HCI also count: network cards times cores should not be more than the VM's memory in GB (Sangfor's rule for Windows after a migration; 4 cards and 8 cores need 32 GB). Give the VM more memory or take out a card it does not need. hcimig says this before the copy when the new VM would break the rule |

### 4.4 Fixed IP settings

Windows sees the new VM's network card (VirtIO, or e1000; section 4.2) as new hardware. It gives it a new adapter with DHCP, usually named
"Ethernet 2" or similar, while the old adapter, with the fixed settings, stays in the registry as a hidden
device. Without this step the engineer types address, mask, gateway and DNS again for every server.

**At cutover** (step `finalize.network`) the adaptation reads, for every interface in
`HKLM\SYSTEM\<control set>\Services\Tcpip\Parameters\Interfaces\{id}` with `EnableDHCP` = 0 and a real
address: `IPAddress` and `SubnetMask` (several pairs possible), `DefaultGateway` (several possible) and
`NameServer`, and the connection name from `Control\Network\{4D36E972-...}\{id}\Connection`; of a card that
takes its address from DHCP, what somebody set on it by hand (DNS servers, a route, an MTU ...). The record
lists each one ("network: fixed settings found: ..."). Then it decides which new card gets which
settings, **never by guessing**. The source's card N is the new VM's card N (as for Linux, section 3.5), and
which of the source's cards an adapter in the registry was is known by the first of these that fits exactly
one card:

| What tells it | Where it is known |
|---|---|
| the id under which Windows keeps the card's settings: the hcimig agent inside the running Windows names it for each card (since 2026-12-26) | sources with an agent |
| the address: the agent saw it on that card | sources with an agent |
| the card's MAC address: Windows 10 / Server 2016 and later keep it for every adapter | all sources |
| the card's place in the VM: VMware's slot number, Hyper-V's id of the card on its bus, the place on the PCI bus on Sangfor HCI and SCP; for a machine started from the boot image its place on the PCI bus and what it is | what the platform or the image says is compared with what Windows kept |
| an address that the platform itself saw on the card (Nutanix, VMware with its tools, Hyper-V) | where the platform shows one |
| nothing of these, but there is one card and one fixed configuration (the same settings on an old adapter and its successor count as one) | all sources |

Several adapters can have been the same card: the server had other hardware before, or its card's type was changed. The card of
today is the one that the agent names. Where no agent does, it is the one whose connection (its name, such as "Office") an older
agent saw with that address, else the one that Windows saw last. A Windows before 8 / Server 2012 keeps only when each was
installed: the last one installed is taken there. A card that was tried and taken out again has the later date too, so where their settings
differ one WARN line names both and says what to look at on the new VM ("network: two adapters of this Windows fit the source's card 1 ..."). What
the older one had is named in the record and not given to anybody. So a server that takes its address from DHCP today does not get the fixed address of a card it had
years ago. Where nothing decides (two different configurations that both may be today's, settings only on a
team or a virtual switch, no card), **nothing is changed**, and the record has one WARN line per
configuration: "network: not given back, set it on the console after the first start: "Ethernet0": address
..., gateway ..., DNS ...". A new VM with fewer cards than the source: the settings of the cards that are
missing are named the same way.

**On a subnet of an SCP tenant** the new network decides: with an address chosen for the card
(`--network vpc:sub-1=198.51.100.50`), that address is set, with the subnet's mask and gateway and the
source's DNS servers and other settings. With none chosen, the source's address is given back when it is in
the subnet; otherwise the card keeps DHCP and the record names what was not set. Further addresses of the
same card are named, not set, when a new address is chosen.

**At the first start** the one-time service (section 5.2) first runs `hcimig-net.cmd`, before the tools
install. For each card it:

1. finds the adapter by its new MAC address with `getmac /v /fo csv /nh`, waiting up to 10 minutes (every
   10 s) for Windows to install the card's driver; a card that was not there by then is looked for once
   more after the platform's tools are installed;
2. leaves the adapter alone if it already has the first address (`netsh interface ipv4 show addresses`);
3. otherwise sets the settings with `netsh interface ipv4`: `set address ... source=static address= mask=
   gateway=` for the first address and gateway, `add address` for each further address, `add route
   prefix=0.0.0.0/0 ... nexthop=` for each further gateway, `set dnsservers ... source=static` and `add
   dnsservers ... index=N` for the DNS servers in their order (with `validate=no`, and again without it
   for Windows versions that do not know that word). A gateway metric that was set by hand goes with
   its gateway (`gwmetric=`, or `metric=` on the route), and an interface metric set by hand is set
   again (`set interface ... metric=`); "automatic" stays automatic;
4. waits until Windows lists the address on the adapter (it looks every 3 s, for up to a minute; Windows
   lists a set address some seconds later, longer on a card whose driver has just been installed), sets
   once more if it did not come, and waits up to two more minutes before it writes `FAILED`.

Only adapters it was told about are touched, by MAC address; a card that used DHCP keeps DHCP and gets only
what was set by hand on the old one. It does not use `wmic`. PowerShell is used for three things that netsh
cannot do, only where the source had one of them (the table below), and is ended after five minutes at most
so that nothing waits for it.

**The Windows service "DHCP Client"** has to run for this, on a card with fixed addresses too: `netsh` sets IPv4
addresses and DNS servers through it, and otherwise only answers "The interface is unknown." or "The RPC server is
unavailable.". On a server with fixed addresses somebody may have switched it off. Since 2026-12-26 the script runs it
while the cards get their settings and then switches it off again; the record and the script's log each have a line
for it. (Before, such a server came up without its addresses.) Run with a Server 2008 R2 in an emulator: both cards
had their addresses, the service was off again, and at the next start the addresses were still there.

**Several network cards.** While Windows installs a card it has read what the other cards are set to, and at the end it
writes that back. A card that gets its settings in between has no DNS servers afterwards and asks for another address
at the next start, although `netsh` reported no error. Since 2026-12-26 the script sets nothing before Windows lists
every card of the new VM (it waits three minutes at most, and its log says for which card). Seen on a Server 2008 R2
with two cards in an emulator, before the change and after it.
For a server with several cards that was moved before: look at `ipconfig /all` once. A card that has its fixed address
and says "DHCP Enabled: Yes" loses it at the next start: set its address and its DNS servers by hand again.

On **Windows XP and Server 2003** `netsh` has other words for the same, and the script uses those: `netsh
interface ip set address ... source=static addr= mask= gateway= gwmetric=` (1 where the source's metric is
"automatic"), `add address`, `set dns`, `add dns`, `set wins`, `add wins`, `show address`. Written after Microsoft's
command reference for both; not run on a real one yet. A Windows without `getmac.exe` (XP Home, Windows 2000)
cannot find its new card this way: its settings are named for you to type.

**Also given back** (one INFO line per card in the
record, "network: also given back on "Ethernet0" at the first start, each checked there afterwards: ..."):
after the card has its address, the same script (subroutine `:moreN`) sets

| Setting (read from the copied system) | How it is set on the new card | How it is checked |
|---|---|---|
| IPv6 DNS servers (`Tcpip6\Parameters\Interfaces\{id}\NameServer`; a domain controller has `::1`), from Vista / Server 2008 on; on an older Windows they are named for you to type | `netsh interface ipv6 set dnsservers ... source=static address= validate=no`, `add dnsservers ... index=N` (each again without `validate=` for Windows that does not know it) | `netsh interface ipv6 show dnsservers` lists it |
| WINS servers (`NetBT\Parameters\Interfaces\Tcpip_{id}\NameServerList`) | `netsh interface ipv4 set winsservers ... source=static address=`, `add winsservers ... index=N` | `netsh interface ipv4 show winsservers` lists it |
| The connection's DNS suffix (`Tcpip\...\{id}\Domain`; there is no netsh word for it) | `reg add` of `Domain` in the NEW adapter's own key; its id is read from `getmac /v /fo csv`, "Transport Name" `\Device\Tcpip_{id}` (for a card without a link, which has none there, from the registry by the connection's name), and used only when that key is there | `reg query` |
| NetBIOS over TCP/IP set on or off by hand (`NetbiosOptions` 1 or 2) | `reg add` in `NetBT\Parameters\Interfaces\Tcpip_{new id}` | `reg query` |
| "Register this connection's addresses in DNS" off (`RegistrationEnabled` 0), or "Use this connection's DNS suffix in DNS registration" on (`RegisterAdapterName` 1) | `reg add` in the new adapter's key | `reg query` |
| Fixed routes of the card (`route -p add`, `netsh ... add route`; from Vista / Server 2008 on Windows keeps them in `Control\Nsi\{eb004a00-...}\16`, by the card) with their metric. Routes that name no card are in force by themselves and are left alone | `netsh interface ipv4 add route prefix= interface= nexthop= metric= store=persistent` | `netsh interface ipv4 show route store=persistent` lists it on this card, or for no card (number 0): when the same route was set both ways it is in force already, and `netsh` refuses the second one ("The object already exists") |
| Fixed IPv6 addresses and routes (`Control\Nsi\{eb004a01-...}\10` and `\16`) | `netsh interface ipv6 add address`, `add route`, both with `store=persistent` | `netsh interface ipv6 show addresses`, `show route` |
| An address that is not used for outgoing traffic ("skip as source") | `add address ... skipassource=true`. Where every address of the card has the mark, the first one by `Set-NetIPAddress` (Windows 8 / Server 2012 and later; named on older ones) | |
| An MTU below 1,500 set by hand. A larger one (large frames) belongs to the new card's driver and its network: it is noted in the log and not set | `netsh interface ipv4 set subinterface ... mtu= store=persistent`, the same with `ipv6` | `show subinterfaces` |
| `TcpAckFrequency`, `TCPNoDelay`, `TcpDelAckTicks`, which makers' guides have people write into the card's key | `reg add` in the new adapter's key | `reg query` |
| A tick that was taken away in the connection's properties: File and Printer Sharing, Client for Microsoft Networks, IPv6 (Windows 8 / Server 2012 and later; named on older ones) | PowerShell, `Disable-NetAdapterBinding` | `Get-NetAdapterBinding` |
| Firewall rules that hold for this card only, and "the firewall is off for this card" in one of the profiles (Windows 8 / Server 2012 and later; named on older ones) | PowerShell, `Set-NetFirewallRule -InterfaceAlias`, `Set-NetFirewallProfile -DisabledInterfaceAliases` | the same with `Get-` |
| The connection's name ("Office", "SAN"), which scripts and programs may use (one that goes by the card's own name or by the id of its adapter: section 13.9). A name that Windows made itself ("Ethernet 2") is given back only to a card with settings of its own. The old adapter is renamed to "Office (before the move)" in the copy, because Windows refuses a name that another card has. A name with a comma or a sign that a script cannot hold stays as Windows made it, and the log says so | `netsh interface set interface name= newname=`, last of all | |
| A card that somebody had switched off in Windows is switched off again, when another card stays on. It gets none of its settings; the record names them | `netsh interface set interface name= admin=disabled` | |

It looks every 3 s for up to 30 s, sets them once more if one is missing, and then writes for each one
`network: done: "<adapter>" has <setting>` or `network: FAILED: "<adapter>" has not got <setting>`. A
failure makes the script's last line `RESULT not all set: 1 of 1 card(s) have their fixed addresses, N
other setting(s) FAILED`, which the check after the cutover shows as a finding. Nothing of this is a
warning of the adaptation any more: a domain controller whose only extra setting is its IPv6 DNS server
`::1` ends without "needs a look". The DNS suffix search list, the primary DNS suffix and the host name
are settings of the whole system: they are in the copied registry and stay as they were.

**Not given back, named in the record** (one WARN line per card, "given back on ... except: ..."):
- **a VLAN id set in the old card's driver**: the new card is another device and does not carry it. Put
  the new VM's card on a network with that VLAN on the platform (on HCI the virtual network or port the
  card is connected to), or, only if that port passes tagged traffic, set the id in the new card's driver;
- on Windows before 8 / Server 2012, **a tick that was taken away and firewall rules for one card**: there is
  no command for them there.

**The shared addresses of a Network Load Balancing cluster** are not given back either, only the server's own. The new
card is not in the cluster yet, and the other servers have these addresses. Add it in Network Load Balancing Manager
(*Add Host To Cluster*), which sets them. The migration report has a line for it.

**When the new card is on another network** (you gave the new VM another address, or a subnet of an SCP tenant did):
it gets the new address with its gateway, and the DNS servers you gave, else the source's. Routes
stay when their gateway is in the new network. The others, and the fixed IPv6 addresses, are named in one WARN
line and not set.

A network with another gateway is one that Windows does not know. Outside a domain it then counts as a public
one, and Windows' firewall closes shared folders in it, and often Remote Desktop. hcimig does not change that; where a
port of the source stays silent because of it, the check after the cutover says so, with the command
([operations.md](operations.md) 8.7a).

A **network team** (NIC teaming) stands for the cards under it, which have no address of their own. When an
agent inside the source listed the team as a card, the new VM has one card for it, and the team's settings
go there; the team itself is not built again (the platform's own uplinks do that work), and a VLAN set on the
team is not carried: put the new VM's card on a network with that VLAN. This holds for Windows' own teaming
(LBFO), and for the team of a card maker or the switch of a Hyper-V host when it has the gateway and no real
card had an address. Settings on any other adapter that is not a card are never applied. Those of a program
(a VPN, VMware Workstation, WSL, Docker: an adapter made by software, without a gateway) stay with the
program, and there is nothing to do: the log has one plain line, and a machine whose cards use DHCP ends as
"DHCP". With a gateway, or on a team that no agent listed, they are named as something to look at.
Everything that is not made by software counts as a card, since 2026-12-27 also one that its maker's own bus
driver shows to Windows (the on-board cards of many servers; their device ids begin with `B06BDRV`, `EBDRV` or
`MLX4`, those of NVIDIA's boards with a number in braces and `NVNET`) and a USB card whose address the source's
agent saw. Before, these were taken for virtual adapters: a server with two of them got back only the settings of
the one with the gateway.
A Windows keeps the settings of cards that it no longer has. Those of a card that the machine cannot have now (a
card behind such a bus driver in a VM that was a computer once; for a machine started from the boot image, a kind
of card that the image does not see in it) are not given back. For the second there is one WARN line with the
settings, because the card may have been replaced only now, or the image has no driver for it: where the server still
uses that address, set it by hand.

**What the record and the page show**: the line `RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw
192.0.2.1 dns 192.0.2.53 routes 2; Office: DHCP dns 192.0.2.53)`, `RESULT network=dhcp (nothing to restore)`, `RESULT network=platform (...)` (the new VM's network gives it the address and the source's does not fit there), `RESULT network=not-restored
(<why>)` or `RESULT network=off (switched off in Settings)` (or `(switched off for this machine)`, or, in a test VM, `(a test VM is not given the source's addresses)`). The machine's page adds "fixed IP settings:
the new system sets them at its first start (...)" or "fixed IP settings: not given back (...). Set them on
the new VM's console, the log lists them", and the log has those settings in the second case. A system that
cannot report to the manager is named as such there, and its row in the check after the cutover stays "not
known": look at its cards on the console.

**Inside the VM** the script's own log is `%SystemRoot%\Temp\hcimig-net.log`, ending with
`network: RESULT set: N of N card(s) have their fixed settings` (`their settings` when one of them uses DHCP)
or `RESULT not all set: ...`.

**Run on the lab:** Windows Server 2022 with two cards (on e1000 and on VirtIO cards) got both fixed
configurations back at the first start by itself, Windows 7 SP1 with one card; the IPv6 DNS server, WINS
servers and the connection's DNS suffix were set and still there 40 minutes later. On Windows 10, Server 2025
and Server 2008 R2 with two cards each, whose cards were exchanged for others, the script gave back what each
had: between them addresses, routes, IPv6 addresses, MTU, metric, "skip as source", DNS servers on a card with
DHCP, ticks, a firewall rule for one card, and the names of the connections; compared afterwards with what
Windows itself shows. Their cards were known by MAC address or place, without an agent. A Server 2008 R2
with two cards was then migrated whole, by its agent (2026-12-26): at the first start both had their addresses,
routes, MTU and names. **Not yet run:** Windows Server 2012 and 2012 R2, Vista and Server 2008, XP and Server 2003.

## 5. HCI guest tools (vmTools): automatic install on and off

The switch is in **Settings**: "Install HCI tools (vmTools) after migration". It is on by
default and applies to every cutover started after it is changed. (Through the API a job can also turn
it off for itself with the parameter `guest_tools=off`.)

### 5.1 Linux

| | Switched on (default) | Switched off |
|---|---|---|
| At the start of Cut over | the manager loads HCI's tools image into the new VM (`tools.load`) | the tools image is not loaded |
| Placed in the system | `/var/lib/hcimig-tools/` (`install.sh`, `VMOptimizationToolsLinux.tar.gz`, the busybox files, `sangfor-uos-ca-certificates.deb` when the image has it, `VMOptimizationTools.deb` when the system has dpkg, `run-once.sh`, and `ramdisks` with `ramdisks.sh` where ramdisks wait for the first start, section 3.2), and either the unit `/etc/systemd/system/hcimig-vmtools.service` (enabled), or, without systemd, two marked lines in `/etc/rc.d/rc.local`, `/etc/rc.local` or `/etc/init.d/after.local` | the first-start script without the installer (`run-once.sh`, `report.*`, `hcimig-report`, about 4 MB) and what starts it; the record says "guest tools: not asked for (switched off, in Settings or for this migration)" |
| Tools that are there already (the source ran on HCI) | stay as they are: the installer skips, and the step then tells HCI that the new VM has them, with the tools' own program (`/usr/local/VMOptimizationTools/<x64, x86 or aarch64>/vtp-sangfor-vmstools-install InstallSuccess`). Without that HCI shows them as not installed although they run | |
| Not placed when | no tools image with a Linux installer, no systemd and an `rc.local` that is not executable (SUSE 11 and before use `/etc/init.d/after.local`, which they run whatever its mode), no systemd and no known `rc.local`, none of the system's kernels has the VirtIO serial driver the tools talk through (`virtio_console`: missing in RHEL/CentOS 3, 4 and early 5), or the installer does not fit into the system's `/var/lib` with 32 MB to spare (a warning in the record says so: make room, then install the tools by hand) | |
| At the first start | after `multi-user.target`, `run-once.sh` first makes the ramdisks that wait (section 3.2), then runs `install.sh -scmtinstall` without a terminal, beside the start of the system (which does not wait for it) and with no time limit: how long it takes depends on the system. When the installer has ended well, the unit (or the `rc.local` lines) and the copies are removed. When it has not (it failed, or the system was switched off in the middle), it is tried again at the next start, three starts at most; after that the copies stay for a run by hand | `run-once.sh` makes the ramdisks that wait (section 3.2), says to the manager once that the system is up, with its addresses, tells the routers of its networks these addresses, and looks at its open ports where the manager asked. This takes about five minutes and changes nothing in the system |
| Removes itself | the unit (or the `rc.local` lines) and `/var/lib/hcimig-tools` are deleted when the installer has ended with status 0, or after the third start that tried; after a failure the copies stay so you can run `./install.sh` there by hand. A new VM that cannot reach the manager (started with its cards disconnected, for example) keeps the unit running for a day at most, to report how it ended as soon as it can; the unit can be stopped and disabled at any time | the same, after those five minutes |
| Its own log | `/var/log/hcimig-vmtools.log` | the same |
| The manager reports | on the machine's page "guest tools: not reported yet", then "installed, seen at ...", or "their install failed in the new VM. Install them yourself; the log says why", or "this platform does not say whether they run"; step `tools.running`. Where they were not seen, the platform is asked again once a day and when somebody opens the report, so tools that you install by hand later are noted by themselves | nothing; HCI shows vmTools as not installed |
| Lab (Ubuntu 22.04) | guest tools "installed, seen at ..." 3 min 33 s after the new VM's start; nobody signed in | |

### 5.2 Windows

| | Switched on (default) | Switched off |
|---|---|---|
| At the start of Cut over | the manager loads HCI's tools image (`tools.load`) | **the same**: the image is loaded for the VirtIO disk driver |
| VirtIO disk driver and driver packages | injected from the image (section 4.2) | **the same** |
| Placed in the system | `%SystemRoot%\Temp\hcimig-vmtools\` (the whole tools image except the Linux packages), the script `%SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd`, and the service `hcimig-vmtools` ("hcimig: first start after the migration (network settings, platform guest tools), once": automatic start, LocalSystem account, no sign-in needed) | no tools copy; the record says "guest tools: not asked for (switched off in Settings)". The script and the service are still placed when fixed IP settings are to be given back (section 4.4), with the network part only |
| Not placed when | no tools image with `VMOptimizationTools.exe`, or Windows older than Vista / Server 2008 (XP, Server 2003): there the installer asks for a restart in the middle and cannot be watched (no PowerShell to report with), so the record says "not scheduled: Windows older than Vista / Server 2008; install the platform's tools by hand". On the lab's Server 2003 the unattended install failed five times, and run by hand the installer froze the console's keyboard and mouse until Windows was restarted from the platform: install the tools there in a maintenance window. There is no "already installed" check on Windows: Sangfor's service `sftoolservice` is also left by an install that did not work (seen on the lab), so it is only noted in the record | |
| At the first start | first the fixed network settings, if any (section 4.4); then, when the agent left stores of the source's shadow copies unread, those files are deleted once Windows lists no shadow copy (they hold zeros; log `%SystemRoot%\Temp\hcimig-vss.log`; switch `drop_dead_shadow_storage`; docs/changes.md); then, on a VM with more than one disk whose Windows had another new-disk policy (SAN policy) than "online", that policy, which was "online" for this first start so that the data disks came up by themselves, is put back to what the source had (log `%SystemRoot%\Temp\hcimig-disks.log` with the list of disks; switch `fix_disks_online`; docs/changes.md); then the script waits 60 s for Windows to finish starting, installs the driver of HCI's communication device (`pnputil` with `%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf`; the form of the command follows the Windows version, and when Windows does not take the driver here, as seen on Windows 7, the installer brings its own), then runs `VMOptimizationTools.exe /quiet`. When the installer leaves `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` (its sign of failure), it waits 60 s and tries again, at most 5 times. If Windows restarts before the installer started, the next start repeats this (at most 5 starts); that includes a wait Windows cut short when it went down for its own restart for the new disk device (the wait ends with an error, a second way to wait fails too, and the log says "the wait before the installer was cut short"). If Windows restarted while the installer ran, it is not started again | nothing |
| Windows Vista / Server 2008 only | Windows is given the copied disk, network and memory drivers (`pnputil -i -a`) right before the installer: run by itself it fails there with "Failed to install FastIO disk driver" (a 32-bit program whose copy of the driver the 64-bit Windows does not find). Seen on Server 2008 SP2 on the lab, 2026-12-15; with the drivers there first, it installs. Windows needs **one restart** afterwards before its memory and serial-port devices (and so the tools' service) work, and Sangfor's installer may only end at that restart (seen once in two runs; hcimig then records "installed"). The machine's page says so | |
| Windows Vista | HCI's installer (6.12) does not finish there: five tries on the lab, each ended within seconds without a reason, and its own list of systems does not name Vista. The VM runs without the tools on VirtIO disk and network; the machine's page says that the install failed | |
| Windows may restart itself once | not ordered by hcimig: seconds into its first start on HCI, Windows Server 2016 and newer finish their own device set-up for the new hardware, and when the controller of the boot disk cannot take its driver while the disk is in use, Windows restarts (System log: event 1074 from `winlogon.exe`, reason "Operating System: Upgrade (Planned)"; `%SystemRoot%\INF\setupapi.dev.log`: section "Sysprep Respecialize", "Devices need reboot"). Seen on the lab on Windows Server 2022, 16 s after the start. The first-start steps count on it: a network setting that Windows refused because it was shutting down is set at the next start (mark `hcimig-net-setN.ok` only when every call went through), and the tools installer waits until Windows has finished starting | **the same** |
| A source that had Sangfor's guest tools already | not done by hcimig: on a new VM with another board (a VM made for i440FX moved to Q35, which SCP always uses) the tools' service `sftoolservice` switches the Windows service *DHCP Client* off at the first start, sets up the new devices and switches it on again. Until then the new VM has no address and reports nothing: wait before you go back. Seen on Server 2008 R2 on the lab: 6 min 10 s, after that everything ran by itself | the same |
| Removes itself | the service is disabled and deleted at every ending, and last the script's folder `%SystemRoot%\Temp\hcimig-firstboot`. A new VM that cannot reach the manager (started with its cards disconnected, for example) keeps both for a day at most, to report how it ended as soon as it can (`hcimig-report.exe` in Task Manager; it can be ended at any time). Windows' System log gets one Error 7009 from the Service Control Manager for `hcimig-vmtools` for each start the service saw ("A timeout was reached ... while waiting for the ... service to connect"): the service is a script, which does its work and does not answer Windows as a service program does. Usually there are two, because Windows restarts itself once for the new disk device right after the first start (System event 1074, "Operating System: Upgrade (Planned)"); the first-start logs then have their first lines twice. It is expected (seen on the lab, Windows Server 2022). After `RESULT installed` the copy `%SystemRoot%\Temp\hcimig-vmtools` (about the size of the tools image) is deleted too, unless a Windows `Run`/`RunOnce` entry points into it; after a failure it **stays**, for a run by hand | |
| Its own log | `%SystemRoot%\Temp\hcimig-vmtools.log`, ending with a line `RESULT installed`, `RESULT failed after N attempts`, `RESULT unknown: Windows restarted while the installer ran` or `RESULT not installed: Windows ended five times ...` | |
| The manager reports | as for Linux | nothing; HCI shows vmTools as not installed |
| Lab (Windows Server) | tools reported 2 min 32 s after the new VM's start, nobody signed in, no restart. Windows 7 SP1: tools seen about 4 min after the start (three runs), and Windows asked the signed-in user for a restart | |

### 5.3 The same in both cases

- Windows gets its VirtIO disk driver from HCI's tools image whether the switch is on or off.
- The manager asks HCI whether the tools answer only when it started the new VM ("Start the new VM after
  cutover" ticked), on an HCI destination, and when the adaptation placed the installer. It asks every 30
  seconds for 20 minutes.
- A hand-made destination: the manager cannot load the tools image. Load it yourself before Cut over
  (HCI: "Install Now" on the VM's console page). Without it, the tools are not installed by themselves
  and Windows starts on IDE.
- If the tools image could not be loaded, the log says "the platform's tools image could not be loaded
  into the new VM ...: the tools are not installed by themselves, and a Windows system starts from an
  IDE disk".
- The install inside the new VM reports each start, try, failure and its end to the manager (job steps
  `tools.install`, `tools.install-failed`, `tools.gave-up`) when the new VM can reach it; when it cannot,
  nothing changes for the install and its log stays in the guest (docs/operations.md §12). On Windows
  the agent's own startup task `hcimig-agent`, copied from the source, is removed from the new VM with the agent's other files.

### 5.4 When the install of the guest tools failed, or nothing is reported

1. Read the installer's log inside the VM: Linux `/var/log/hcimig-vmtools.log`, Windows
   `%SystemRoot%\Temp\hcimig-vmtools.log` (and `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` if it
   exists).
2. Install the tools from HCI's console: "Install Now" on the VM's console page loads the tools image;
   run the installer from the CD inside the system. On Linux, if `/var/lib/hcimig-tools` is still there,
   you can also run `cd /var/lib/hcimig-tools; ./install.sh`.
3. With the tools running, HCI offers "Support VirtIO" for a Windows VM that is still on IDE.

### 5.5 The old platform's tools (VMware Tools, open-vm-tools): taken out of the new VM

Run on the lab: `open-vm-tools` removed on Red Hat Enterprise Linux 9.4 and Ubuntu 20.04, 22.04 and 26.04,
VMware Tools (tar install) on CentOS 7, VMware Tools 11.1.1 on Windows Server 2016 and Windows 7. The switch is in **Settings**:
"Remove the old platform's tools after migration", on by default; a job turns it off for itself with
`remove_old_tools=off`. Nothing is ever removed on the source: only in the copy, so a source that is
started again still has its tools. What exactly is changed is listed in
[changes.md](changes.md) (4.2 `finalize.oldtools` and 4.3a).

| System | What happens | When |
|---|---|---|
| Linux with VMware's packages (`open-vm-tools`, `vmware-tools-*`, `VMwareTools`) or Microsoft's Linux Integration Services packages | removed with the system's own `rpm` / `dpkg`, after a trial showed that no other installed package needs them. When one does, they stay and the record says which | at the cutover, during the adaptation |
| Linux with VMware Tools installed from the tar file | removed by its own `vmware-uninstall-tools.pl` | at the cutover, during the adaptation |
| Windows Vista / Server 2008 and later with VMware Tools | its services are set to disabled during the adaptation; at the first start, after the fixed IP settings and the HCI tools, VMware's own uninstaller removes it. hcimig first takes out of the cached installer the steps that ask the VMware host (without that the uninstall fails on some Windows versions outside VMware) and keeps a copy of the file. **Windows is not restarted**; where the uninstaller wants a restart the page says "complete at the next Windows restart" | first start of the new VM |
| Windows XP / Server 2003 with VMware Tools | its services are set to disabled, and its library in the sign-in process (`VMUpgradeAtShutdownWXP.dll`), which stops such a Windows with a blue screen (`c000021a`) at each shutdown off VMware, is taken out of use. Uninstall the rest yourself if you want it gone. VMware's uninstaller of that time may refuse on another platform ("failed to determine which VM product this virtual machine is running on"): the surest time is before the move, on the source, if you may change it. It can also stay: nothing of it runs | during the adaptation |
| Nutanix Guest Tools, Xen tools, VirtualBox additions, Parallels Tools, AWS PV Drivers | named on the machine's page and in the report for you to uninstall. In a Windows from XenServer or XCP-ng (or with the AWS PV Drivers) the Xen drivers also stand in front of the disk controllers, and outside Xen they do not start: Windows would stop with 0x7B. So the adaptation takes `xenfilt` and `scsifilt` out of the filter lists of the classes System and IDE controllers and disables the Xen services; the record has what was there. Keep "Nutanix VirtIO" and "Nutanix VM Mobility": a Windows may not start without their drivers | - |
| Hyper-V integration components in Windows; distribution packages such as hyperv-daemons | part of the system, harmless off their platform: left alone | - |

The uninstall never removes tools that a disk controller or network card of the new machine is working
with, and it keeps the tools of a system that (still) runs on VMware.

Where to see the result: the machine's page, row **Guest tools of the old platform**
(Removed, Uninstalled at the first start, Uninstall failed, Uninstall it yourself, Left installed, No report); the migration report (a line in
"things to do" only when something is left for you); in the new VM `%SystemRoot%\Temp\hcimig-oldtools.log`.
A new VM that cannot reach the manager still uninstalls; the page then says "No report, check in the VM"
after 30 minutes.

When the page says "Uninstall failed": the tools' services stay disabled, so nothing of them runs.
Uninstall VMware Tools from Programs and Features; if Windows' own uninstall also fails, the log above
and `%SystemRoot%\hcimig-oldtools\msiexec-uninstall.log` say where it stopped.

## 6. What hcimig does not do

So that nobody assumes it:

- It does not uninstall any software, with one exception: the old platform's tools in the new VM (VMware
  Tools, open-vm-tools; section 5.5). Hyper-V integration services and every other program stay.
- It does not change IP addresses, gateways, DNS servers or host names. On Linux it only replaces an old
  MAC address written in network files. On Windows it only sets the system's own fixed settings
  again on the new card, when that card is certain (section 4.4): IPv4, and from Vista / Server 2008 on
  also fixed routes, IPv6 addresses, MTU, DNS and WINS servers, what was ticked off or set on the card by hand,
  and the connection's name; it does not restore VLAN ids set
  inside Windows and does not build a NIC team again (its address goes to the one new card).
- It does not touch application configuration, databases, users, services, scheduled tasks or firewall
  rules. One exception, on the source and only when a person asks for it: the services named under
  "Services to stop for the final copy" are stopped on a Windows source (section 7).
- It does not change Windows activation or any licence. It names a Windows whose licence is bound to its old machine, and licence services (section 13.6), before the cutover. After it, it says when Windows is no longer activated.
- It does not bring what hangs on the machine: a licence key, a card reader, a serial line, a special card. It names what it finds there, before the cutover (section 13.9).
- It does not grow partitions or file systems on a larger disk.
- It does not make Windows' partitions on a disk with 4096-byte sectors ("4K native") usable: NTFS is made for
  one size of sectors, and the disks of a new VM have 512. The check before starting names the disk, and the new
  VM refuses the first copy before anything is written. Where nobody says that the machine is a Windows (a
  Hyper-V VM that is off), what is on the disk decides. On the source, move its files to a new disk with
  512-byte sectors (512e is enough; a platform can make a virtual disk so) and copy that one, or leave the disk
  out and copy its files another way. A Linux disk of this kind is copied, and its partition table is written
  anew at the cutover (`finalize.partitions`).
- It does not reinstall the boot loader and does not create UEFI boot entries (only the fallback loader).
- It does not copy what the source writes after the final copy has read it.
- It does not delete the source, and does not shut it down unless asked.
- It does not know which of the destination's networks belongs to which of the source's: a card for which none is
  chosen is on the destination's network.
- It does not keep the source's disk controller or network card model.
- It does not open encrypted volumes (BitLocker, LUKS): see section 11.
- It does not switch on nested virtualization for the new VM. **Credential Guard, memory integrity and hotpatching**
  of a Windows need it (Credential Guard is on by default on a Windows Server 2025 in a domain that is no domain
  controller): Windows starts without them. With the agent the check before starting says so when Credential
  Guard runs on the source. Where your rules ask for these functions, switch nested virtualization on for the new
  VM if its platform offers it, and look with `msinfo32`, "Virtualization-based security". A server that got its
  updates by hotpatching needs its monthly restart again.
- It does not keep a copied Windows off iSCSI disks that were not copied. Its iSCSI Initiator keeps a list of
  favourite targets and signs in to them again at every start, and the new VM has that list and the same name:
  once it is on the network it opens the same disks as the old server, and two Windows on one volume damage it.
  Shut the old server down, or take it off the network, before the new VM starts. The check before starting and
  the Cut over dialog name the targets. A VM read through its platform: such disks are not disks of the VM and are
  not copied. With the agent they are copied like local ones unless you leave them out, and a target whose disks
  were all copied is taken off the new VM's list by itself: it has them as plain disks now. To use such a target
  on the new VM all the same: iSCSI Initiator, tab "Targets", **Connect**.
- It does not adapt a system that is neither Linux nor Windows (FreeBSD, pfSense, OPNsense, Solaris, a
  vendor's appliance). The disks are copied complete and nothing in them is changed; the new VM gets
  IDE disks and E1000 network cards. "Checked before starting" on the machine's page names such a
  system when it is set up, or after the first copy when nothing was recognised on the copied disks,
  and the Cut over dialog says it again. Before the cutover: make a test start; on FreeBSD let
  `/etc/fstab` name the disk by a label (`da0` and `vtbd0` become `ada0`) and give the card its old name
  in `/etc/rc.conf` (`ifconfig_em0_name="vmx0"`); on pfSense and OPNsense have the console open, they
  ask there which card is which. For a vendor's appliance ask the vendor for an image for KVM and take
  its saved configuration along.
  Many routers and firewalls know their ports by the MAC address: with new addresses the ports come up under
  other names and without their settings. "Keep the same MAC addresses" gives the new VM the old ones. The
  check before starting and the Cut over dialog propose it for such a system. After the first copy the boot
  image in the new VM also looks through the small text files of a system it does not recognise: when one of
  them names the MAC address of a card of the source, the line says which card and which file. A test VM has
  MAC addresses of its own, so there the ports of such a router can lack their settings for that reason alone.
- It does not stop a database, a mail server or a directory service on the source by itself, and does not make
  them consistent beyond what the pause and the platform's snapshot give. It says when it found a
  domain controller, SQL Server, Exchange or one of the common databases, and what to do
  (section 13).

## 7. What stays on the source side, and how to remove it

| Where | What stays | How it goes |
|---|---|---|
| Source with the hcimig agent (Linux, Windows) | the agent program, its log spool | removed by the agent itself after cutover, before the source is shut down ("Remove the agent after cutover", on by default); if the source is not reporting, the "Clean up" section of the machine's page shows the command to run on it (`hcimig agent --uninstall ...`) |
| Source with the agent, only when services were named for it ("Services to stop for the final copy" in the cutover dialog; none by default) | **the named services, and the services that depended on them, are stopped** on the old machine, so that nothing is written to them there after the final copy | they stay stopped on the old machine after the cutover; the new VM starts them at its first start, as soon as its network is set (their start type is not changed). The machine's page says so and names them; to start one on the old machine, only when going back to it: `net start "<name>"`, on Linux `systemctl start <name>`. If the cutover does not happen hcimig starts them again itself ([changes.md](changes.md), sections 1.5 and 2.5) |
| The new VM | the copy of the agent that came with the disks | removed during the adaptation (`finalize.agent-cleanup`), same setting. When it is kept, it stays without what the agent had noted on the source |
| VMware VM | a temporary snapshot per copy of a running VM | removed after each copy; one left by an interrupted copy is removed at the next copy (`source.snapshot-remove`) |
| VMware VM | changed-block tracking, switched on by the manager unless "Turn on change tracking (CBT) on VMware and SCP VMs" is off in Settings | **stays on**. Switch it off in vSphere if it is not wanted |
| VMware site | the collector VM `hcimig-collector-...` and its ISO in `[datastore] hcimig/` | stays while other machines use it; **Remove** on the vCenter/ESXi connection deletes the VM, the ISO and the empty `hcimig` folder |
| Hyper-V VM | a temporary checkpoint per copy | removed after each copy |
| Hyper-V host | `hcimig.exe` host agent, its startup task `hcimig-hyperv-host`, its identity file `hyperv-host.json` and its log spools | **Remove** on the host under Add a machine › Hyper-V VM; without the manager, `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` in PowerShell as Administrator on the host (`docs/changes.md`) |
| Nutanix VM | per copy a snapshot and one temporary volume group per disk (read over iSCSI), or temporary disk images when iSCSI cannot be reached | removed after each copy |
| Running VM on Sangfor SCP (run on SCP 6.12.0 only) | a temporary snapshot per copy; while a copy runs the VM shows as "Backing up"; changed-block tracking switched on in the VM | snapshot and lock removed after each copy; tracking stays on (switch it off in SCP if nothing else uses it) |
| Source VM on HCI (run on HCI 6.12 only) | the hcimig image in its CD drive, CD first in its boot order, 2048 MB of memory if it has less than 1536 MB, powered on | put back when the migration is finished or deleted, or when you choose **Put back now** between two copies: powered off (only if hcimig started it), CD drive, boot order and memory as before. The image file stays on the datastore |
| Physical machine started from the boot image | nothing installed; it runs the image from memory | shut it down, or choose "Shut it down" under "The source at cutover" |
| HCI destination datastore | the hcimig boot image file | stays (new VMs start from it) |

hcimig does nothing to the source itself unless you choose it: the source is a production machine. "The
source at cutover" has three choices, in the set-up form and again in the cutover dialog (and
`hcimig ctl create --source-after keep|disconnect|shutdown`, `hcimig ctl source-after`):

- **Leave it as it is** (the default). Nothing is done to the source: a VM that is off stays off, and a
  source that runs keeps running, on the network: take it off the network or shut it down yourself before
  the new VM is used. If the new VM is to be
  started as well, the cutover dialog says so, and the new VM first looks for the source's
  IPv4 address on its own network: when it answers (the source is still there, or another machine holds
  the address), the new VM is **not started** and the cutover waits for you, with nothing done to the
  source. Take the source off the network and choose "Look again and start". When nobody answers (the new
  VM is on a separate network, or the source is already off) the new VM starts as before. IPv6 addresses
  are not looked for, and what the look could not see is said in the record without stopping the cutover
  ([operations.md](operations.md), 8.4).
- **Take it off the network.** The source keeps running; only its network cards are disabled, and where
  they are connected is not changed, so nobody has to remember that to go back.
  A VMware VM: "Connected" and "Connect at power on" are switched off on every network card; each card
  stays on its port group with its MAC address. To go back, tick both again.
  A Hyper-V VM: Hyper-V has no such setting, so each network adapter is disconnected from its virtual
  switch; which switch (and VLAN) each was on is first written into the VM's notes in Hyper-V and into
  the job's record. To go back, connect each adapter to the same switch. **If the guest still shows the
  adapter as disconnected after that, disconnect and connect it once more:** after the checkpoint of the
  final copy, taken while the adapter was off its switch, a first connect does not always reach the guest
  (seen on a Windows Server 2022 host and guest; Hyper-V itself says "connected"). When hcimig puts the
  adapters back itself, after a cutover that did not happen, it always connects, disconnects and connects
  again for that reason; look inside the guest all the same.
  A VM read through Sangfor SCP: "Connect" is switched off on every network card with an edit of the VM
  through SCP; each card stays on its network with its MAC address and its address. To go back, tick
  "Connect" again. With that edit SCP can change more than the cards: on the lab it also wrote the async
  IO mode (`aio=native`) into the disk settings of a VM that had been made on the HCI side; the step's
  record quotes SCP's own list of what the edit changed.
  A VM read through Nutanix Prism: every connected network card is set to disconnected with one call per
  card; each stays on its network with its MAC address. A card that carries several VLANs (a trunk) is not
  touched, because the call could lose which VLANs it carries: then nothing is changed and the record says
  so. To go back, connect each card again in Prism.
  **A VMware, Hyper-V, Nutanix or SCP VM is taken off the network before the final copy**, not after it, so nothing
  reaches it over the network that the copy would miss (it keeps running: what it writes by itself after
  the final copy stays on it alone). If the cutover then does not happen, hcimig connects the cards again
  as they were and the record says so; the job setting `shutdown_order=after` (API) keeps the old order.
  A Windows machine with the agent: where its setting `net_shut` says so ([changes.md](changes.md), 2.5),
  its network is shut for everything but hcimig from right before its final copy on, remote control (RDP)
  included, so nobody can store anything on it that the new VM would not have; it opens again by itself
  when the cutover does not happen. It is the same with "Shut it down". At the end its network adapters are
  disabled in Windows 10 seconds after it is asked; no address or setting is changed, and they stay disabled after a restart. To go back, enable
  them at the machine's own screen (it cannot be reached over the network).
  A Linux machine with the agent: its network cards are set down 10 seconds after it is asked; no
  configuration file is changed. Where NetworkManager runs, its networking is switched off too, which
  stays across a restart (`nmcli networking on` to go back); without NetworkManager **the cards come back
  when the machine restarts**, and the record says so in capitals.
  **A Linux machine with the agent can keep its writes paused until it is off the network** ("Keep writes
  paused until the source is off the network" in the cutover dialog, shown when "Also pause writes" is
  ticked and the source is to be taken off the network or shut down; off by default; job setting
  `pause_hold`). Without it the pause ends when the final copy is stored, and the machine runs on, on the
  network, while the new VM is adapted and switched and until its cards are down (57 seconds on the lab:
  of 118 database writes confirmed to a client outside, 59 were not on the new VM): what it is given in
  that time is on the source only. With it the cards go down 3 seconds after
  the order, with the writes still paused, and the pause ends only then: no write that the source
  confirmed to anyone over the network after the final copy is missing on the new VM, except what a program
  keeps only in memory (Redis as shipped, section 13.1). The price: every
  program that writes waits from the start of the final copy until the cards are down (44 to 47 seconds on
  the lab; longer when the adaptation takes longer), and requests that arrive meanwhile wait, are written on
  the source at the end and are never answered. On the lab a web server served nothing in that time (it
  writes its access log), one database went on answering reads and another did not, and a service with a
  10-second systemd watchdog was killed and started again; a member of a cluster should be taken out of
  its cluster first ([changes.md](changes.md), section 1.3). hcimig removes itself after the cards are down, where the
  manager cannot see it: the list of what was removed is in the machine's own log. If the machine does not
  reach the manager for 2 minutes, or gets no order for 15, it ends the pause by itself and the record
  warns; a final copy that the manager repeats after that is made again under a new pause, not taken
  from the earlier try. With "shut down" the cards are held down until the machine is off only: a source
  that is started again is on the network again. Run on the lab (Rocky Linux 9.6 with
  NetworkManager: three cutovers, each checked with a client outside whose every confirmed request was
  on the new VM); see [changes.md](changes.md), section 1.5.
  Not offered for a machine started from the boot image (it is not running its own system), or for a Nutanix
  VM whose reader is from a release before this was built. Run on the lab for an SCP VM (the card's link went down
  inside a running Linux guest 9 to 11 seconds after the order, and came up again after a cutover that was
  stopped on purpose) and for a Hyper-V VM (the same day, a Windows Server 2022 guest: off its switch about a
  second after the order, before the final copy's checkpoint; see the note on Hyper-V above); for a VMware or
  Nutanix VM and for machines with the agent it is tested against simulations only.
- **Shut it down.** A machine with the agent shuts down 10 seconds after it is asked (a Linux without systemd, or with one
too old for a 10-second timer, after 1 minute); a VMware VM gets a guest
shutdown through VMware Tools, and if it was on the start list of its ESXi host (Autostart), it comes off that list
and its notes say so; a Hyper-V VM is shut down
through Hyper-V (`Stop-VM`: the guest's own shutdown through its integration services), and if it was set to
start with its host also when it was off ("always start"), that setting becomes "nothing" and its notes say so; a VM read through SCP is
asked to shut down through SCP, and a Nutanix VM through Prism. A VM that is still on after 10 minutes and whose
system still works, one that installs updates for example, is waited for, and a person can switch it off
([operations.md](operations.md), 8.4, "The source is still shutting down"). On VMware and Nutanix the power of a
system that does nothing any more is cut then, and that of a VMware VM without running VMware Tools at once: the
new VM starts as after a power cut, and the record and the report say so. **A VMware, Hyper-V, Nutanix or SCP VM
is shut down before the final copy**, not after it: the final copy then reads the disks of a VM that is off, so nothing it
wrote is missed (in the other order the VM runs on for about a minute after the final copy has
read it). If the cutover then does not happen, hcimig starts the VM again and the record says so; the job
setting `shutdown_order=after` (API) keeps the other order. For Hyper-V this order ran on the lab (a Windows
Server 2022 guest: in the other order three rounds of a writer, 63 seconds, were on the old VM only); for SCP it ran on the lab the same day (a Rocky Linux 9 guest: off about 20 seconds after the order, SCP's change
tracking still answered for the VM that was off, and a cutover stopped on purpose started it again); for VMware and
Nutanix it is tested on fakes only so far.
On an HCI destination the new VM is switched to its own disk first; the source is told to shut down
or to go off the network only when that worked, and the new VM is started when that is done: for a VMware, Hyper-V or
Nutanix VM as soon as its platform says so (after 90 seconds at most; the job's record then tells you
to check the source), for a machine with the agent when the delay it reported for its shutdown has
passed (10 seconds; the agent says so once hcimig is removed from the machine, and the manager waits
for that word while the removal runs, 5 minutes at most; an agent older than this takes 30 s on Windows
and 1 minute on Linux, and the manager waits that long for it). If the switch fails, the source keeps running and the console says so. If the source
could not be shut down, the record says "the source could not be shut down": shut it down yourself.
When the platform of a VM does not answer, and nobody can say whether the VM went off (or off the network) before
the final copy, that copy does not begin. It is tried again by itself when the platform could not be reached. If
the cutover ends without happening, hcimig has the VM started, or its cards connected, and tries that again for
about half an hour while the platform does not answer.
If it
could not be taken off the network, the record says "the source could not be taken off the network":
take it off yourself. An agent installed before this choice existed does not know the order to disable
its cards and says nothing; the record then tells you to check that the source is off the network.

## 8. Options that change the result

| Option (as the console shows it) | Default | Effect after the migration |
|---|---|---|
| Pause writes during the final copy | on | Linux with the agent: file systems frozen for the last moment of the final copy, usually seconds (off in the console unless you tick it; without it the final copy reads again what was written meanwhile until it shows one moment); VMware: quiesced snapshot. It does not exist for Windows, Hyper-V, Nutanix, SCP or a machine started from the hcimig image: the option is not offered there, a request for it through the API or the command line is not kept, and the record and the report say that nothing was paused |
| Services to stop for the final copy (cutover dialog, a machine with the agent; job setting `stop_services`) | none | the named services are stopped on the source for the final copy (Windows: right before it; Linux: when little of it is left to read), so their data on the new VM is complete and closed, as after a clean stop. A new Windows VM starts them at its first start, as soon as its network is set; a Linux VM starts what its system is set to start. How they start is not changed. On the old machine they stay stopped (section 7) |
| API or `--set shadow_set=off` (a Windows machine with the agent) | on | on: all volumes of a copy are from one moment, with the applications' VSS writers (a database arrives as its own backup would hold it). off: a shadow copy per volume, seconds apart, no writers: data an application keeps on several volumes may not fit together |
| Start the new VM after cutover | on | off: the VM is switched to its disk and left powered off; the guest tools are then not watched |
| The source machine at cutover | Leave it as it is | Leave it as it is: nothing is done to the source, and it must be taken off the network or shut down by hand before the new VM is used. Take it off the network: its network cards are disabled, it keeps running. Shut it down. See section 7 |
| Remove the agent from the source after cutover | on | off: the agent stays on the source and its copy stays in the new VM |
| Keep the same MAC addresses (Advanced options) | off | on HCI the new VM gets the source's MACs at cutover, in its own edit after the switch to its disk (until then it has HCI's own); run on the lab (a Linux VM); refused for an HCI source. For licences that are bound to a MAC address (section 13.6), for a server that is to keep its address from DHCP ([operations.md](operations.md), section 8.4), and for routers and firewalls (section 6). Where hcimig finds a reason for it, the machine's page and the Cut over dialog say so, with a button that switches it on. The old machine and the new VM must then not be on one network at the same time |
| Keep the same hardware id (Advanced options) | off | the new VM gets the source's BIOS UUID, for licences that are bound to it (section 13.6). On HCI it gets it at the cutover, and only when the source is shut down by then or was off already. SCP gives an id only to a VM that it is making: choose it before the new VM is made. The source has to stay off after the cutover. Where hcimig finds a licence that needs it, the machine's page and the Cut over dialog say so, with a button that switches it on. HCI and SCP 6.12 took such an id on the lab; a whole migration with it has not been run yet |
| Start the new VM from a VirtIO disk (Advanced options) | on | off: this machine's new VM stays on an IDE disk after the cutover (slower); a Windows system still gets the VirtIO driver |
| Settings: Install HCI tools (vmTools) after migration | on | section 5 |
| Settings: Restore fixed IPs on migrated Windows | on | section 4.4; off: the record says `RESULT network=off` and the settings are typed by hand |
| Settings: Look for the source's address before starting a new VM (for one machine: `--address-check hold\|warn\|off`) | on | nothing in the new VM. on: when the source's IPv4 address answers on the new VM's network the cutover waits with the new VM not started. `warn`: recorded, started all the same. off: not looked |
| Settings: Turn on change tracking (CBT) on VMware and SCP VMs | on | changed-block tracking stays on on the VMware VM |
| Settings: Do not read disk areas that VMware lists as unused | off | on: a shorter first copy; if VMware's list is wrong, those areas are empty in the new VM (a sample is read to catch that) |
| Settings: Copies at once per host | automatic | nothing in the new VM; only how many machines of one host are copied at once |
| API or `hcimig ctl create --set KEY=VALUE` only: `firmware=uefi` or `firmware=bios` (a source that is a disk image file only: the new VM's firmware, where the file's partition table allows both), `disk_bus`, `nic_model`, `fix_linux=0`, `fix_windows=0`, `fix_names=0`, `fix_uefi=0`, `fix_linkdelay=0`, `fix_cloud_init=0`, `fix_rebuild_ramdisk=1`, `fix_disks_online=0`, `guest_tools=off`, `restore_ip=off`, `drop_dead_shadow_storage=off`, `shutdown_order=after`, `net_shut=on` or `net_shut=off` | | another disk bus or card model; skip one part of the adaptation; always rebuild ramdisks; no tools for this job; no fixed IP settings for this job; the unread stores of a Windows source's shadow copies are not deleted at the first start; a VMware source is shut down after the cutover instead of before the final copy; the network of a Windows source with the agent is shut for the final copy or stays open ([changes.md](changes.md), 2.5) |
| Set-up form, More options: "Leave the copied system as it is" (any destination); API or `--set adapt=off` | off; on by itself when the destination reports that it is a physical machine and no RAID set was turned into a plain disk (`adapt=on` adapts it all the same) | nothing in this document's sections 2 to 4 is done to the copy: no driver, no ramdisk, no names, no network settings, no tools, no boot entry. Only hcimig's own agent is removed from the copy. Software RAID is copied as it is. See [hardware.md](hardware.md) |

## 9. Checklist after the first start of the new VM

hcimig itself checks part of this after the start, and says "Migrated, checked", "not checked yet" or
"needs a look" on the machine's page (docs/operations.md, 8.7a): that the VM was started, that its
system is up, that it answers on its address, that each of its web sites answers as before the cutover, that the UDP
ports of a server are open again, that the machines which used it connect to it again, that it reaches the
machines to which the source connected, that its network cards got their settings, and that the drives of the old
machine are there. It changes nothing because of what it finds, and it does not check the application: the list below is
still yours.

1. On the machine's page: the state says the new VM boots from its own disk, "VirtIO disk" or "IDE
   disk". Read every WARN line of the adaptation ("finished with N warning(s)").
2. The source is off or disconnected (both must not be on the network, especially with the same MACs).
3. The new VM's console on HCI: the system reaches its login prompt or lock screen.
4. Network: the cards have the expected names (Linux `ip addr`) and addresses. Windows with a fixed
   address: if the page says "fixed IP settings: in place", check with `ipconfig /all` that the new
   adapter has them (and read `%SystemRoot%\Temp\hcimig-net.log` if not); if it says "not given back",
   set what the log lists. Move cards to the right networks in HCI if the source had several.
5. DHCP reservations, firewall rules and switch port security that use the old MAC: update them (unless
   the MAC was kept). Better before the cutover: the sheet "Network cards" of the report's Excel file has the
   old and the new MAC addresses side by side as soon as the new VMs exist. In a network that admits only
   registered MAC addresses a new VM is otherwise cut off while everything in its console is right; the
   check after the cutover then names both addresses.
6. Guest tools of HCI: the page shows them as running. If it says that their install failed, follow section 5.4.
7. Windows: read the row "Guest tools of the old platform" on the machine's page (section 5.5): VMware Tools is
   uninstalled by hcimig at the first start; uninstall yourself what the row names as left for you.
   When Windows is no longer activated, the check after the cutover says so, with what to do (section 13.6).
   Office is not looked at: open one of its programs. Check that no disk
   check is asked for; if it is, let it run and note it. Windows may show "You must restart your
   computer to apply these changes" to whoever signs in first (seen on Windows 7: the new hardware's
   drivers were installed); restart when it suits. Restore points and "previous versions" of the source
   do not come along (their storage is not copied, and Windows drops the shadow copies of a copied volume
   at its first start); the source keeps its own, and Windows makes new ones. Where the source kept some for its
   users, the report says how far back they go: fetch what is still needed before the old machine is deleted.
   Events seen at the first start that need no action from hcimig's side: Service Control Manager
   7009 for `hcimig-vmtools` (section 5.2). Seen once on a Windows Server 2022 from Hyper-V (lab)
   and not yet explained: VSS 22 and 12292, "Error creating the Shadow Copy Provider COM
   class with CLSID {3e02620c-e180-44f3-b154-2473646e4c…}" (a shadow copy provider is listed whose
   program is not registered). hcimig does not add, remove or change shadow copy providers, and
   which software this provider belongs to is not known yet. To see it: `vssadmin list providers`,
   `reg query "HKLM\SYSTEM\CurrentControlSet\Services\VSS\Providers" /s` and the same on the source.
   If it belongs to the old platform's tools, uninstalling them (as above) removes it; if not, ask
   the vendor whose name the provider's key carries before deleting it.
8. Linux: open-vm-tools is removed by hcimig (section 5.5; the row "Guest tools of the old platform" says so).
   Optionally remove Hyper-V daemons.
9. Applications: start and test them; check licences tied to hardware or MAC (section 13.6), and what hung on the old
   machine by a cable (section 13.9). Where the new system sends no report, check the time too.
10. Disk space: grow partitions if the new disk is larger and you need it.
11. Clean up: on the machine's page, "Clean up" shows the agent removed from the source and its copy
    removed from the new VM. Windows: `%SystemRoot%\Temp\hcimig-vmtools` goes by itself after a good
    tools install; delete it if it is still there and the tools run. Once the VM runs well, delete
    `Windows\System32\config\SYSTEM.hcimig-bak`.
12. Only when you are satisfied, and the new VM has a full backup of its own (and a second copy elsewhere, where the
    old machine had one): delete the source, and on VMware switch changed-block tracking off if
    the VM stays. Of a physical server wipe or destroy the disks before you give it away: all its data is still on
    them. Test VMs and new VMs that were made again are whole copies too; the report names those that may still be in
    the recycle bin of HCI or SCP (operations.md, 8.10).
13. A domain controller, SQL Server or Exchange server: the checks of section 13 (replication,
    the database's own recovery), before users are let back.

## 10. Proven on a real system, or built but not yet proven

The full record is the status table in [reference.md](reference.md#status--read-this-first); this is
the part about the new VM. "Run on the lab": the project's test lab (VMware ESXi 6.5 / vCenter 6.7, one
Hyper-V host on Windows Server 2022, Sangfor HCI 6.12, SCP 6.12).

**Run on real systems**

- Linux: Ubuntu 16.04 to 26.04 (LTS releases), Red Hat Enterprise Linux 9.4, Oracle Linux 9.4, Debian 12 (BIOS and UEFI), Rocky Linux 9.6 (UEFI, LVM, SELinux enforcing),
  AlmaLinux 9.9, Fedora 45 and openSUSE Leap 16.0 on Btrfs, CentOS 6.6 (no systemd, md RAID), CentOS
  3.9, 4.8 and 5.4: copied, adapted and started on HCI; the ramdisk kept when it already carried the
  drivers; network names kept; HCI tools installed by themselves (systemd and `rc.local`).
- Windows: Server 2016/2022 from VMware, Server 2016, 2019 (UEFI), 2022 and 2025, Windows 7 SP1, 10 and 11 with the agent,
  Server 2022 from Hyper-V (generation 1 and 2) and from Nutanix, Server 2003 R2 and 2012 R2 as image files:
  started from a VirtIO disk (the driver put in from HCI's tools image); HCI tools installed by
  themselves; fixed IP settings, IPv6 DNS, WINS and the DNS suffix given back at the first start.
- Windows 8 and 8.1 with the agent, Windows XP SP3 and Vista SP2 switched off (Vista: HCI's tools did not install by
  themselves), Server 2008 R2 with the agent; SUSE Linux Enterprise 11 to 16.1; a switched-off HCI VM as the source.
- UEFI VMs on HCI (they stay UEFI through the cutover); the source's MAC addresses kept (a Linux VM);
  disks over three on a VirtIO disk; a virtual TPM 2.0 on the new VM when the machine's setting asks.
- Domain controller and SQL Server (Windows Server 2022, SQL Server Express) as an agent source and read
  through Hyper-V; BitLocker (section 11); md RAID and Windows dynamic disks made plain disks (section 12).
- The old platform's tools taken out (section 5.5): open-vm-tools on Red Hat Enterprise Linux 9.4 and Ubuntu 20.04,
  22.04 and 26.04 (kept on Ubuntu 16.04 and 18.04, whose server package needs it), VMware Tools on CentOS 7 (tar
  install), and VMware Tools 11.1.1 on Windows Server 2016 and Windows 7 at the first start.
- HCI accepts VirtIO for a Windows guest type through its API, without vmTools in the guest.

**Built, tested locally, not yet proven**

- Linux families not named above (SUSE 10 and older, Arch, Alpine); several
  network cards with `ifcfg`, NetworkManager, ifupdown or networkd; `by-id`/`by-path` names.
- Windows Server 2012; the agent inside Server 2012 R2.
- Another address on the new VM (sections 3.5 and 4.4): tried on network files of many ages and on Windows' registry
  hives in containers. No machine has been cut over to another address in the lab yet.
- `netkvm` put in from the tools image and installed at the first start, on its own (section 4.2).
- The report that the guest tools were not seen after 20 minutes (never seen yet).
- Whether HCI's tools CD is still attached to the new VM after cutover.
- A new VM given a TPM because the source has one (the read of the source's TPM has run on Hyper-V only).
- Devices on a cable, cards and licences (sections 13.6 and 13.9): the rules were tried on public listings of the
  devices of several thousand servers and PCs and on public registry files. Not run yet: a real licence key or serial
  adapter on a source, and one mapped to a new VM on HCI.
- The activation of Windows (section 13.6): the kinds of keys were read from public registry files, the rest was tested
  with made-up answers. Not run yet: a moved Windows of each kind, and an activation server (KMS).
- How far a new VM is from its source (section 13.10): tested with made-up distances. Not run yet over a real link
  between two sites, with a program that asks its database over it.
- Servers that stand in for each other (section 13.11): with which servers a database works was read correctly from real
  servers in containers (MySQL 5.7, 8.0 and 8.4, MariaDB 10.11 and 11.4, PostgreSQL 13 and 17, MongoDB 7). Clusters,
  shared addresses, DRBD, Oracle and everything on Windows were tried only on settings files and registry hives written
  for the tests. No pair and no cluster has been cut over in the lab.
- Exchange, cluster nodes and the databases other than SQL Server on Windows (section 13): found from made-up
  registry hives only.
- A MySQL, MariaDB or PostgreSQL that replicates (section 13.7): real servers in containers were recognised as
  what they are (alone, main server, standby, node, subscriber; MySQL 5.7, 8.0 and 8.4, MariaDB 10.11 and
  11.4, PostgreSQL 13 and 17). No such pair has been cut over on the lab yet.

## 11. Encrypted disks (BitLocker, LUKS)

The BitLocker rows on a Windows system volume were seen on lab runs (Windows Server, HCI 6.12, one run
each): through the agent inside Windows, through the platform with protection on,
and through the platform with protection suspended. The other rows are what the code does.

A volume that is encrypted on the disk is copied exactly as it is, still encrypted, except through the
agent inside Windows (second row). The adaptation at cutover cannot read inside an encrypted volume. It recognizes BitLocker and LUKS volumes by their first bytes and the
job's record names each one (step `detect`, fact `encrypted`, and a warning). A BitLocker volume
whose protection is suspended (Windows 7 / Server 2008 R2 and later) is told apart: its metadata keeps
the key in the clear (a key protector of type "clear key"), and the record calls it "BitLocker
suspended". The volume is still in the BitLocker format, so it is not adapted either.

| Case | What happens at cutover | After the first start on HCI | What you do |
|---|---|---|---|
| **Windows system volume (C:) under BitLocker**, protection on, read through the platform (VMware, Hyper-V, Nutanix, HCI) or by the boot image | Nothing is adapted: no VirtIO disk driver, no storage drivers switched on in the registry, no HCI tools, the agent's copy is not removed. The disk stays on IDE (seen on a lab run: IDE disk, e1000 card). The cutover still completes and the VM is started. | Windows asks for the 48-digit recovery key when the key was kept by a TPM (the new VM does not have that TPM). Seen on a lab run: the recovery screen, also when the new VM had HCI's TPM 2.0 (a new, empty TPM). An older Windows (2008 R2, 7) may also stop with "INACCESSIBLE_BOOT_DEVICE", because nothing switched its IDE driver on. | This is expected. Have the recovery key at hand for the first start on HCI and type it there. hcimig does not ask you to turn BitLocker off first. Options, not conditions: to start without the prompt, suspend BitLocker on the source before the final copy (next row); for an adapted system (VirtIO, HCI tools), migrate it through the agent inside Windows (the row after). |
| **Windows system volume (C:) under BitLocker, protection suspended** on the source before the final copy (`Suspend-BitLocker -MountPoint C: -RebootCount 0`; each data volume with plain `Suspend-BitLocker -MountPoint D:`, because Windows refuses `-RebootCount` for a data volume), read through the platform or by the boot image | As in the row above: nothing is adapted, the disk stays on IDE. The pre-check (from the first copy on for a reader through the platform) and the record say "BitLocker suspended". | Seen on a lab run (new VM not adapted, TPM 2.0 on): Windows started without asking for a key. | Run `Resume-BitLocker` for C: and the data volumes on the new VM: seen on a lab run, it was accepted (Windows sealed a new key to the new VM's TPM 2.0) and a restart came up by itself with protection on. Without a TPM on the new VM a TPM protector cannot be made. |
| **Windows with the agent**, volumes under BitLocker (system or data) | The agent reads NTFS volumes through a shadow copy, which Windows hands it decrypted: the copy on HCI is not encrypted, and Windows is adapted as usual (seen on a lab run). A volume without a shadow copy is read through Windows' own volume, decrypted as well (not seen on a lab run yet). A volume that is locked while the agent copies is copied as it is, encrypted, and the pre-check names it as locked. At the cutover's end the record says which volumes are not encrypted, and the migration report ("What needs you") and the machine's Clean up say it too. | Windows starts without asking for a recovery key. The volumes are plain, not encrypted. | Turn BitLocker on again in the new VM. A TPM protector needs a TPM on the new VM: the machine's setting "TPM 2.0 on the new VM" (below). Seen on a lab run: with the new VM's TPM 2.0 on, `Enable-BitLocker -TpmProtector` was accepted and a restart came up by itself with protection on. |
| **BitLocker only on a data volume**, C: not encrypted, read through the platform or by the boot image | Windows is adapted as usual. The data volume is named in the record. | The volume is unlocked the way it was on the source (password or recovery key). | Have its password or recovery key at hand. |
| **Linux with the root inside LUKS** | Nothing inside is adapted: no ramdisk check, no network names, no HCI tools. The disk stays on IDE. | The system asks for its passphrase as before. If its ramdisk has no driver for the new disk it does not find its root. | Before the migration, make the ramdisk generic on the source (dracut: `hostonly="no"`; Debian/Ubuntu: `MODULES=most`) and rebuild it. Fix network names and install the HCI tools by hand after the first start. |
| **Linux whose LUKS key is kept in the TPM** (`systemd-cryptenroll`, clevis with a TPM, the TPM encryption of Ubuntu) | The same as for any LUKS. The check before starting names it: "LUKS with its key in the TPM". | The new VM does not have the old machine's TPM. It asks on its console for the recovery key or a passphrase, which on the source nobody had to type. (clevis with a Tang server on the network goes on by itself while the server can be reached.) | Before the cutover, have a recovery key or passphrase at hand and try it on the source (`cryptsetup open --test-passphrase --disable-external-tokens <device>`). A new one: `systemd-cryptenroll --recovery-key <device>`. After the cutover, a TPM of the new VM (section 2) can keep the key again. |
| **LUKS only on a data volume** | The system is adapted as usual. The volume is named in the record. | Opened the way it was on the source. | Nothing. |
| **Disks encrypted by vSphere (VM encryption)**, not inside the system | The system is adapted as usual: the ESXi host hands the data out in the clear. Not run on a real encrypted VM yet. | The new VM's disk is **not** encrypted. | If the data must be encrypted at rest, use an encrypted storage on the destination or encrypt inside the system. |
| **Disks encrypted by Sangfor HCI** (the source is a VM of SCP), not inside the system | hcimig does not read such a VM from outside, because the platform hands its disks out still encrypted: in the list of SCP's VMs it cannot be picked. With the agent inside the VM the system is adapted as usual. Not run on a real encrypted VM yet. | The new VM's disk is **not** encrypted. | If the data must be encrypted at rest, use an encrypted storage on the destination or encrypt inside the system. |

**The new VM's TPM.** Sangfor HCI and SCP can give a VM a virtual TPM 2.0 (HCI: "Enable TPM 2.0").
The new VM gets one when the source has a TPM (a TPM 1.2 source gets a 2.0: HCI and SCP offer no other).
The machine's setting "TPM 2.0 on the new VM" (as the source, on, off) can say otherwise: under Advanced
options when the machine is set up, or in its settings until the new VM is made (job param `tpm`). The
sources that say whether they have one: Hyper-V (generation 2), VMware, Nutanix (an AOS that reports it),
an HCI VM, the agent inside Windows (8 / Server 2012 and later) or Linux, and the boot image on a physical
machine. A VM read from SCP: its record's `advance_param.tpm` (1 or 0; `tpm_enabled` in the same block is
taken as a second name) says on or off; a record without the field leaves it not known, and its new VM
then gets none unless the setting says on. This read as a source has not yet run on a real SCP. Seen on
SCP 6.12: a VM made through SCP with a TPM reads back `advance_param.tpm` 1, and the switch to its own
disk keeps it (hcimig sends no TPM field in that edit; if the record read back says it was lost, the
record says so). Run on the lab with the setting on: on HCI the new VM is made with its TPM 2.0 (HCI's
configuration shows it), and through SCP 6.12 SCP's record of the VM shows it on. Whether a source has a
TPM has been read on Hyper-V only; a new VM given its TPM because the source has one has not yet run end
to end.

It is a new, empty TPM: keys that the source's TPM holds do not move. Through the agent inside Windows
the volumes arrive decrypted: turn BitLocker on again in the new VM, with this TPM. Read through the
platform, a BitLocker system volume arrives encrypted and Windows asks for the recovery key at its first
start, with this TPM or without (seen on a lab run): have it at hand. Suspending BitLocker on the source
before the final copy (`Suspend-BitLocker -MountPoint C: -RebootCount 0`; a data volume with plain `Suspend-BitLocker -MountPoint D:`, which stays suspended until it is resumed) and
resuming it on the new VM (`Resume-BitLocker -MountPoint C:`) was seen on a lab run (one run, Windows
Server, HCI 6.12): the new VM started without a key and `Resume-BitLocker` sealed a new key to this TPM.
Suspending does not let hcimig adapt a system volume that is read through the platform (first row
above): the volume is still in the BitLocker format. Windows 11 and Credential Guard need a TPM.

**What else a PC kept in its TPM**, and what its people notice after the move:

- **Windows Hello PINs and virtual smart cards** are set up again on the new VM.
- **The PC's own key for Microsoft Entra ID.** Without it nobody can sign in to Microsoft 365 there. Look on
  the source, before the cutover, with `dsregcmd /status`: `AzureAdJoined : YES` with `DomainJoined : NO` and
  `TpmProtected : YES` is a PC that needs a hand. After the cutover an administrator opens a command prompt
  "as administrator" on the new VM, runs `dsregcmd /forcerecovery`, signs in, and signs out and in again. A PC
  that is joined to a domain too (`DomainJoined : YES`) registers again by itself once it reaches its domain.
  With `TpmProtected : NO` the key is a part of the disk and moves along.
- **The certificate with which Intune manages the PC** can be there too. See in Intune whether the PC reports
  after the move; when it does not, enrol it again.
- **Personal Data Encryption** (only where the company switched it on): the files under it, often Desktop,
  Documents and Pictures, **cannot be opened on the new VM, and never again once the old PC is wiped**. Have
  them decrypted on the source before the final copy, or have a backup from which they can be restored.

The warning is given twice: in the pre-check on the machine's page, and again in the job's record at
the cutover. When the pre-check says it depends on the route: for a machine with an agent (Windows or
Linux) or on the boot image, as soon as the machine is added (they look at the first bytes of each
partition then). For a VM read through its platform (VMware, Hyper-V, Nutanix, SCP), when its first
copy starts, because the reader opens the disks only then: the copy's first progress report carries it
to the manager, and the pre-check gets the line at that moment. A later change (suspended, resumed) is said again when a copy or a look finds it; the same
word found again is not. The migration report names the encrypted volumes too
("Encrypted on the source").

When nothing could be adapted, the machine is not shown as plainly finished: its page says "On the new VM, but not adapted" with what to do, the list marks it "On HCI, not adapted", and the migration report puts it first under "Left to do". The same happens when no Linux or Windows system is recognized on the copied disks.

## 12. Software RAID and volume managers (md, LVM, dynamic disks, Storage Spaces)

Of this section only LVM has run on real systems (section 10). The rest is what the code does; it is
being tested on the lab and this section will say what was found.

hcimig copies whole disks, byte for byte, below every volume manager. A Linux md RAID set, an LVM volume
group, a Windows dynamic disk or a Storage Spaces pool arrives on the new VM as the same bytes on the same
number of disks, and the system's own volume manager puts it together there as it did on the source.
**Every disk that belongs to such a set must be in the migration.** Hardware RAID is not this case: the
system sees one disk, and that one disk is copied.

**The default for a Linux md RAID set read by the agent is different (run on the lab
with CentOS 6.6 and Rocky 9.6: data sets on RAID 1 and RAID 5, with LVM, with a partition table):** the set arrives as one plain disk with the same data, and its members are not copied,
because HCI's storage already keeps the copies. The set-up form shows the choice ("Turn software RAID
into plain disks") only for a machine that has such a set, ticked, with what each set becomes; untick it
to copy the sets as described in the rest of this section. Sets the system starts from (`/`, `/boot`),
Windows dynamic volumes, and every source not read by an agent in the running Linux are still copied as
they are. On the new VM the file system or LVM volume of such a set lies directly on a disk: `fstab`
entries by `/dev/mdN` or by the set's name (`/dev/md/NAME`) have become `UUID=`, the set's `ARRAY` line in `mdadm.conf` is commented out, and
`cat /proc/mdstat` no longer lists it. Later copies read what was written to the set since the copy before.
What exactly is read and changed:
`docs/changes.md`, section 1.3a.

| Source read by | Linux md RAID / LVM | Windows dynamic disks (spanned, striped, mirrored, RAID-5), Storage Spaces |
|---|---|---|
| **Agentless** (VMware, Hyper-V, HCI/SCP, Nutanix): a snapshot of all the VM's disks | One point in time for all disks: consistent whatever is on them | The same |
| **Source boot image** (machine powered off) | Nothing writes: consistent | The same |
| **Agent in a running Linux** | The pre-check names every md RAID set with its level, its members and the disks they lie on, and says when a set is degraded or not started on the source now; a copy that leaves out one of a set's disks warns every time (run on the lab with CentOS 6.6). The file systems are frozen for the cutover copy, also those on md and LVM. On kernel 3.10 and later, writes are recorded per physical disk, so md's and LVM's own writes are seen too. **On an older kernel (Red Hat / CentOS 6, SLES 11) there is no write record unless you switch it on** ([operations.md](operations.md), 8.3, which also says for which kernels; so far it has run in an emulator only): every copy compares the whole disks, and the cutover copy does so while the file systems are frozen, so writes stand still for as long as that compare takes (lab, CentOS 6.6 with three md sets on 32 GiB: 76 s). Plan the cutover window by the time a copy takes, or use the boot image with the machine off. Proven on the lab (CentOS 6.6: RAID 1 with a bitmap, RAID 5 under LVM, RAID 1 with 0.90 metadata, writers running): on the new VM every set was whole with no resync, a check found the halves and the parity equal, and no file was damaged | does not apply |
| **Agent in a running Windows** | does not apply | Every NTFS volume is read from its shadow copy (an admin can have ordinary copies of NTFS volumes do without, [operations.md](operations.md) 8.5; the final copy never does), and the shadow copies of all volumes of a copy are one set taken at one moment, with the applications' writers (run on the lab; when Windows cannot make the set, each volume has a shadow copy of its own moment, seconds apart, and the record warns). For a volume made of several pieces (extended, spanned, mirrored, striped) the agent asks Windows where single bytes of each piece lie in the volume, checks a few hundred places per piece against the rule it found, and then compares data on the disk with the shadow copy at the places named; only then are the pieces read from the shadow copy (both halves of a mirror get the same data). Free space, page files and the shadow copy storage of such a volume are treated as on any other volume: not read, zeros on the new VM. **A RAID-5 volume, and any volume where one of these checks fails, is read while Windows runs**: the pre-check and every copy say so, with the volume, its disks and the reason. Its writes are recorded like all others. Since 2026-12-26 the end of the final copy reads again what was written to it meanwhile, until the whole volume is from one point in time (not yet run on a real Windows). Where that is not possible the copies say so and the cutover asks first: then stop what writes to the volume before the cutover, or use the boot image or an agentless source. **Run on the lab (Windows Server 2022, three writers running on every volume):** a mirrored, a spanned, a striped and an extended volume arrived from one point in time: `chkdsk` found nothing on any of them, the static files had the same SHA-256, each volume's counter file ended at the same count with no torn line, the two halves of the mirror were equal byte for byte, and Windows put all of them together by itself at the first start. The RAID-5 volume, read while Windows ran as the pre-check had said, arrived damaged (index errors, a file mixed from three rounds of writing; nothing was read again at the end then): take a warning about such a volume at its word. Free space is not taken from the shadow copies of these volumes (there it changes from one shadow copy to the next with nothing written; tested against made-up layouts). **A mirrored system volume** (C: mirrored onto a second dynamic disk): copied, adapted through the mirror, and Windows started by itself on the new VM with `chkdsk C:` clean; Windows resynchronised the mirror at that first start. The write record's self-test asks Windows where its file lies on the disks, so it works when that file is on a mirrored volume (built, not yet run on the lab). |

**LVM's list of disks and its filter.** Newer systems keep a list of the disks LVM may use
(`/etc/lvm/devices/system.devices`), and some have a `filter` in `lvm.conf`. Both can name the old
machine's disks, and the new VM would then start without `/home` or `/var`. The adaptation asks the
system's own LVM and changes something only when a volume group stays hidden: it moves the list aside,
and makes a filter for `/dev/sda` mean `/dev/vda` too, so that a disk the filter hides on purpose (the one
below a DRBD device) stays hidden. A filter for other names, such as multipath, is put into comments.
Without a list LVM uses every disk of the VM. To have a list again, run on the new VM:
`vgimportdevices -a`. A volume group that is still not found is a warning with its name.

**The adaptation at cutover.** For Linux it puts md sets and LVM together before it looks for the system
(`mdadm --assemble --scan`, `vgchange -ay`), changes the system through the md or LVM device, so both
halves of a mirror get the same change, and stops them again before the new VM starts. The record has one
line per md set (level, which members were found, its state); a set that came up with a member missing, or
could not be started, is a warning: a disk of the source is then missing from the migration. A ramdisk that has
to be rebuilt is rebuilt with the system's own tool, which includes its md and LVM steps (but see the
CentOS 4 row in section 3). **For Windows** the adaptation puts the volumes of dynamic disks together the way Windows does (libldm,
in the boot image's memory only) and works on those: a Windows system volume that is a *software mirror*
(C: mirrored over two dynamic disks) is changed through the mirror, so both halves get the same drivers
and registry changes. The halves themselves, which the kernel shows as partitions, are left out. If a
mirrored volume cannot be put together, the record says so with a warning, and its halves are then
changed one at a time as before: check the volume in Disk Management after the first start. Data volumes
are not touched by the adaptation, whatever their layout. (Run on the lab with real dynamic disks: with data volumes only, the adaptation put
the five volumes of three disks together, recorded it and changed nothing on them; with a *mirrored
system volume* as well, it found Windows through the mirror, made its changes there, and the new VM
started Windows by itself with a clean `chkdsk C:`. Windows resynchronises a mirror at the first
start of the new VM (the lab's 40 GiB C: took most of an hour): the machine works meanwhile, with
one copy of the data until that ends.)

**After the first start.** The redundancy of a software RAID has no purpose on HCI, whose storage is
already redundant. For the sets hcimig turned into plain disks (above) that is done; a set that was
copied as it is keeps working, and removing it (one disk instead of a mirror) is then a change for
the system's administrator to plan.

## 13. Domain controllers and database servers

Run on the lab: a Windows Server 2022 domain controller with SQL Server Express (a named instance), as
an agent source and read through Hyper-V, cut over with its source shut down first. Exchange, cluster
nodes and the other databases are what the code does, tested with made-up registry hives and file
systems, and with real servers in containers (section 10).

hcimig copies disks and does not know applications. For a few kinds of machine the way the last copy
is made decides whether the application is whole afterwards. hcimig looks for those, says what it
found before the cutover, and for a domain controller it refuses the unsafe way until a person says
otherwise.

### 13.1 What is looked for, and how

| Found to be | From what |
|---|---|
| Domain controller | Windows calls itself one (`ProductType` = `LanmanNT` under `HKLM\SYSTEM\CurrentControlSet\Control\ProductOptions`), or the service `NTDS` is there and not disabled |
| SQL Server, one line per instance | the service `MSSQLSERVER` (default instance) or `MSSQL$<name>`, not disabled. Windows Internal Database (`MSSQL$MICROSOFT##WID`) is called that |
| Exchange server | the service `MSExchangeIS` (mailbox store), or only `MSExchangeTransport` |
| DFS Replication | the service `DFSR`, not disabled, on a machine that is no domain controller |
| DHCP server, certificate authority, WINS server, AD LDS (one line per instance) | the service `DHCPServer`, `CertSvc`, `WINS` or `ADAM_<instance>`, not disabled and, with an agent, not stopped |
| File server | folders that somebody shared (`HKLM\SYSTEM\CurrentControlSet\Services\LanmanServer\Shares`) and the service `LanmanServer`, not disabled; not on a domain controller or a cluster node. Printers, their drivers and a PC's own share of `C:\Users` do not count |
| Windows failover cluster node | the service `ClusSvc`, not disabled. Its name, its nodes, its addresses and whether the nodes share disks: from the cluster's part of the registry (`HKLM\Cluster`, on copied disks `Windows\Cluster\CLUSDB`) |
| Another server that takes over | section 13.11 |
| Licence service | a service, not disabled, with one of the usual words in its name, in the name that Windows shows for it or in the name of its program: `licens`, `licenc`, `dongle`, `hasp`, `hardlock`, `codemeter`, `wibu`, `flexlm`, `flexnet`, or `sentinel` with a word of the licence maker behind it. FlexNet also by its program (`lmgrd`, `lmadmin`), whatever the service is called. One of FlexNet, Sentinel or CodeMeter that an agent sees stopped does not count. Services of Windows itself, of a chipset and of a sound card do not count either. On Linux the same words in the units and init scripts that start with the system, or, with an agent, the running program of FlexNet, Sentinel or CodeMeter |
| What a FlexNet licence is bound to | the `SERVER` lines of its licence file, where the service, the settings of FlexNet's own service manager or `LM_LICENSE_FILE` name that file |
| Devices, ports and cards that do not come along | section 13.9 |
| A database or shared folders whose new VM is at another site | section 13.10 |
| Two machines of one computer name whose new VMs come into one network | section 13.12 |
| PostgreSQL, MySQL / MariaDB, MongoDB, Oracle Database, Firebird, SQL Anywhere, Db2, Actian Zen (Pervasive PSQL), Informix | on Windows a service, not disabled, that starts the program of one (`mysqld.exe`, `postgres.exe`, `pg_ctl.exe`, `mongod.exe`, `oracle.exe`, `firebird.exe`, `fbserver.exe`, `dbsrv17.exe`, `db2syscs.exe`, `ntdbsmgr.exe` and their like), whatever the service is called; with an agent also such a program that runs without a service. On Linux a unit or init script the system starts (`postgresql*`, `mysql`, `mysqld`, `mariadb`, `mongod`, `oracle*`, `dbora`, `firebird*`); with an agent also a process of that name, whatever its unit is called; `/etc/oratab` naming a database |
| Redis / Valkey | the same way (`redis`, `redis-server`, `valkey`, `valkey-server`, and their instances; on Windows `redis-server.exe`, `memurai.exe`) |
| iSCSI client | on copied disks: its list of targets to sign in to at every start (Linux: `node.startup = automatic` under `/var/lib/iscsi/nodes` or `/etc/iscsi/nodes`; Windows: the favourite targets of its iSCSI Initiator, when its service `MSiSCSI` starts by itself); with an agent the storage it is signed in to (section 3.4, for Windows section 6) |
| SAP | the folder `/usr/sap/<ID>/SYS` of a system; on copied disks also the user `<id>adm` with the group `sapsys` |
| etcd | a unit `etcd`, or (an agent) a process of that name, also one in a container |
| A database that replicates | with an agent on Linux: a PostgreSQL process that sends or receives changes or works for a subscription; the files a MySQL or MariaDB has open (its own log once more for each server that follows it, a relay log, `galera.cache`); a replica set named in `/etc/mongod.conf`; the processes of an Oracle that send its changes or apply those of another server. With an agent on Windows: a MySQL or MongoDB that is connected with another server, and a SQL Server that is connected with one at a port that it does not have for clients (mirroring, an availability group). With which server: from the same connections |
| Disks mirrored with DRBD | `/etc/drbd.conf` and what it includes; with an agent only while such a disk is there |
| Tables that do not recover by themselves | MyISAM tables (`*.MYI`, `*.MYD`) in the data directory of a MySQL or MariaDB that were written within the last day, without the server's own; on copied disks only where that directory is on the system's own volume |

**SAP.** The licence belongs to the machine's hardware key, which changes with the VM. Without a new licence a
Java system stops 30 minutes after its start and an ABAP system after 28 days. Have somebody ready who reads
the new VM's key right after the cutover (`saplikey -get`, or transaction `SLICENSE`) and orders the licence
with it. The VM of a test start is another one: its key is not the new VM's. Stop SAP with its own tools
(`sapcontrol`) for the final copy: copy once more, stop it, and cut over within 10 minutes.

**Redis and Valkey** confirm a change from memory and write it to disk later: as shipped, up to an hour later
when little changes. What is not written yet is on no copy, and pausing the writes does not change that. A
clean stop writes it all, so stop the service for the final copy, or have the source shut down before it.
Where it is only a cache, nothing of value is lost.

It is a list of names. A database of another make is not found; nor is one whose program has another name,
one in a container when only the disks are looked at, or Samba run as a domain controller. So a machine with
an agent gets one more line, "hcimig has no advice of its own for these programs, which other machines use":
the programs that take connections and that no role tells of, with their ports, without those of the system
itself. Ask their owners before the cutover whether a licence is bound to the hardware, or to the IP address if the
new VM gets another one; after it hcimig checks that the ports answer again. A source read through its platform has no such line.
**No line does not mean no database.**

Who reads, always read-only (the reads are listed in [changes.md](changes.md)):

- **An agent in the running system** reads the service keys of the registry and the names of the programs
  that run (Windows), or the links under `/etc/systemd/system/*.wants`, the `rc?.d` start links, the process
  names in `/proc`, `/etc/oratab` and `/etc/mongod.conf` (Linux), and sends the result with what it reports
  of its machine. No question is put to a database, and none of its files is opened.
- **The boot image on a powered-off source** reads the same from the disks.
- **A source read through its platform** (VMware, Hyper-V, Nutanix, HCI, SCP): nothing runs in it,
  so nothing is read on it. After a copy the boot image in the new VM looks at the disks it has just
  been given: they are switched to read-only for the look, mounted without replaying a journal,
  released, and writable again before the next copy. This happens after the first copy and then at
  most once a day, never on the way to a cutover. It takes seconds and is ended after 30; a look
  that fails is a line in the new VM's record and changes nothing of the copy. An encrypted system
  volume (section 11) cannot be looked into.

Where it shows: one line per role in "Checked before starting" on the machine's page (for a
platform-read source it appears after the first copy), a line in the Cut over dialog and the Plan
dialog, only for machines with such a role, and in the migration report ("Found to be"; CSV columns
`roles` and `role_accepted`).

### 13.2 Domain controllers

Every domain controller numbers its own changes, and the others remember the highest number they
have received from it. A copy that starts with an older state than the others have already seen
gives out numbers a second time. The others ignore those changes, and the directories differ from
then on without an error (a "USN rollback"). Windows notices some cases and stops replicating
(Directory Service event 2095); it does not notice all of them, and the damage shows days later.
The same happens when the copy and the original both run.

What keeps it safe is that the source does not replicate after the final copy has read it. So:

| Source | What hcimig does |
|---|---|
| VM on VMware, Hyper-V, Nutanix or SCP, "Shut it down" or "Take it off the network" chosen for the cutover | The source is shut down, or its cards disconnected, **before** the final copy (the order hcimig uses on these platforms anyway). The cutover is taken. Shut down is the better choice for a domain controller: a disconnected one keeps running and goes on changing its own database |
| Powered off, read from the boot image | Nothing runs. The cutover is taken |
| The same VM with "Leave it as it is", or with the job setting `shutdown_order=after` | Refused, with the reason and the choices |
| An agent in the running Windows, its directory service stopped for the final copy (below) **and** "Shut it down" or "Take it off the network" chosen | The agent sends the final copy itself, so the machine cannot be off for it. Its network is shut for the copy, or its directory service is stopped before it. The cutover is taken |
| An agent in the running Windows, set up in any other way | Refused, with the reason and the choices |

**With its directory service stopped.** On the page of a domain controller with the agent, `NTDS`
(Active Directory Domain Services) is offered under "Services to stop for the final copy" when
Windows says that this service can be stopped. It is never chosen for you. What happens then:

1. The connection to the new VM stands first. Then the other services you named are stopped, and with them
   what depends on the directory service (as a rule the replication of SYSVOL, `DFSR`). Kerberos and DNS run
   on: the server itself asks them.
2. The network of the server is shut for everything but hcimig (its setting `net_shut`,
   [changes.md](changes.md), 2.5). From that moment nothing leaves the directory, so the other domain
   controllers cannot get a change that the new VM does not have. This server answers no sign-in and no name
   lookup until the new VM is up: its clients need a second domain controller and a second DNS server in
   their settings.
3. The final copy is made while the directory service runs. Only then does Windows make one shadow copy set
   of all volumes, with the applications' writers.
4. When every disk is on the new VM, the directory service is stopped, with Kerberos and DNS. The new VM
   prepares its system meanwhile, so nobody waits for that stop.
5. The source is shut down, or taken off the network, and the new VM is started.

**There is no cutover from this copy** when the directory service cannot be stopped or runs again, or when the
network was not shut all the time while it ran. hcimig looks every few seconds, and ends a copy that still runs
at once. Everything that was stopped is then started again, the directory first. The same happens when the copy
fails or you stop it.

**Leave the directory service running until the cutover.** hcimig stops it itself at the right time. One that
you have stopped before is not started for the copy, and Windows makes no shadow copy set then (next
paragraph). The Cut over dialog says so; `net start NTDS` starts it again.

**Where the network cannot be shut** (the setting is off, or the machine needs its network to run), or
Windows makes no shadow copy set, the directory service is stopped before anything is read, last of the
services you named. A copy during which it runs again is ended here too. While it is stopped, Windows makes no
set and asks no application's writer: each volume is read from a shadow copy of its own, seconds apart. The
directory itself is closed. **Every other database on this server** (SQL Server, DHCP, a certificate
authority) has to be among the services to stop as well: left running, it is on the new VM as after a power
cut, and one with files on two volumes may not fit together. The Cut over dialog says which of the two ways is
planned and names the programs that hcimig found and you have not named yet; the step `source.vss` of the
final copy says which it was.

While the directory service is stopped, signing in on the server itself needs another domain controller, or
the password for Directory Services Restore Mode.

A refused cutover goes on when a person ticks "I checked: this is the only domain controller of its
domain, or it no longer replicates" in the Cut over dialog (API: `accept-role?arg=domain-controller`).
That word is written into the machine's record, the audit record and the report, and can be taken
back (`arg=off`) until the cutover starts. A planned cutover is refused when it is saved, also when
a wave plans it; when the machine is found to be a domain controller only after its cutover was
planned, the plan waits with that reason and is then recorded as not started. Right to confirm: a domain with one domain controller, or one you
have isolated yourself. Not right: a domain controller that still replicates with others.

After the cutover, **never start the source again on the network**, and never connect it again
after "Take it off the network". Going back to the source once the new VM has replicated is the
same damage the other way round.

**Test start.** A test VM starts with every network card disconnected (operations guide, 8.9). For a
domain controller the test is made only when you tick that the test VM stays off every network
production can reach (API: `test-start?arg=isolated`), and the record says so. Connect a domain
controller's test VM only to a network with nothing else of that domain on it, or leave it
disconnected.

**VM-GenerationID.** Windows Server 2012 and later protect themselves when the platform gives the
VM a generation ID and that ID changes (a restored snapshot, a clone): the domain controller then
takes a new identity for its changes. Sangfor HCI gives the new VM no such device (seen on the lab: no
`msDS-GenerationId`, the generation counter device unknown), so a copied domain controller cannot notice
that it is a copy. hcimig's rule does not count on it.

**Two domain controllers of one domain** are not off at the same time: the second one's cutover starts when the first is
checked on its new VM ([operations.md](operations.md), section 6.2). Somebody can always sign in.

**The usual alternative**, and what Microsoft describes for moving a domain controller: do not
migrate it. Create a new Windows VM on the destination, make it a domain controller of the same
domain, let it replicate, move the operations master (FSMO) roles and what else lives on the old
one (DNS, time source, certificates), point clients at it, then demote the old one. hcimig is not
needed for that, and nothing can roll back.

After the first start of a migrated domain controller: `repadmin /replsummary`, `repadmin /showrepl`
and `dcdiag` on it and on a partner; the Directory Service event log (2095 is the rollback Windows
caught); the time source (`w32tm /query /status`); DNS registration.

### 13.3 SQL Server and Exchange

The new VM holds the databases as they were at the moment the final copy read them: for a source
read through its platform, one moment for all disks; with an agent in Windows, one set of shadow
copies of all volumes, taken at one moment with the applications' writers (when Windows cannot make
the set, each volume has its own moment, seconds apart, and the record warns; a volume without a
shadow copy is of a later moment than the others, the end of the final copy). The server repairs
that at its first start as after a power cut. What it committed after that moment is on the source
only.

For a copy of databases that were closed properly:

- on a Windows machine with the agent, name the services in the cutover dialog under "Services to stop
  for the final copy" (job setting `stop_services`): hcimig stops them right before the final copy
  and starts them again if the cutover does not happen. None are named by default;
- or stop the services on the source yourself, right after a copy has ended, and confirm the cutover at
  once. When the last copy is over 10 minutes old, the cutover brings over the rest before its final copy,
  and the services are down for all of it. The pre-check and the
  dialog name them, in the order to stop them: the SQL Server Agent before the engine (`SQLSERVERAGENT`,
  `MSSQLSERVER`; for a named instance `SQLAgent$<name>`, `MSSQL$<name>`), the Exchange transport
  services before the store (`MSExchangeFrontEndTransport`, `MSExchangeTransport`, `MSExchangeIS`);
- or, for a VM on VMware, Hyper-V, Nutanix or SCP, choose "Shut it down": Windows is shut down before the
  final copy, which closes the databases.

A SQL Server whose data and log files are on different volumes, read by an agent: when the record warns
that the volumes were read from separate shadow copies, their moments differ. Stop the services, by one
of the two ways above, and copy again before you use the databases.

After the first start: read the SQL Server error log (recovery of each database completed), run
`DBCC CHECKDB` when time allows; on Exchange `Get-MailboxDatabase -Status`.

**Availability groups** of SQL Server and database availability groups of Exchange have a copy of the databases
on each node and share no disk. They are cut over one node after the other: section 13.11.

**Oracle Database on Windows.** Oracle's own shadow copy writer (service `OracleVssWriter<SID>`) puts the data
files into backup mode while a shadow copy is made, and counts on being called at a restore. hcimig's agent
keeps that writer out of its shadow copies (the record says so): the database arrives as after a power cut, at
one moment on all volumes, and recovers by itself when it starts. A quiesced snapshot of the platform calls the
writer, and so does an older agent. Such a copy can arrive in backup mode: Oracle mounts the database
and does not open it (`ORA-01113`, `ORA-10873`). The check before starting says so once the copied disks were
looked at. Stop `OracleService<SID>` for the final copy, or shut the source down before it. Otherwise run on
the new VM, as SYSDBA: `ALTER DATABASE END BACKUP;` then `ALTER DATABASE OPEN;`. Not yet seen on a real server.

**File servers.** What users save in the shared folders after the final copy is on the old server only. Three
ways to lose nothing: name `LanmanServer` under "Services to stop for the final copy", lock your users out
yourself before you confirm, or choose "Shut it down" or "Take it off the network" for a machine whose
setting `net_shut` has its network shut before the final copy ([changes.md](changes.md), 2.5). The cutover
dialog names the ways that work for the machine. With the service stopped nobody can open the
shared folders; it is started again if the cutover does not happen. Its start type is not changed, so it
starts with the new VM, and the shares with their permissions come over with the registry.

### 13.4 Failover cluster nodes

Read through its platform, a node is copied without the disks it shares with the others (for Hyper-V:
reference.md, shared virtual disks). An agent in the node copies the shared disks that this node holds
at that time like its own: use one node for that, the same one for every copy. A node migrated alone is
not a cluster. The line in the pre-check says so and nothing is refused. Plan the cluster as a whole:
usually a new cluster or a single server on the destination, and the data moved with the application's own
tools.

This is about clusters whose nodes share disks. One whose nodes share none is migrated node by node, and the
pre-check says nothing about it: section 13.11. hcimig tells the two apart by the cluster's own settings (a disk that
only casts a vote does not count). Where it cannot read them, the line stays.

### 13.5 Other databases

**Windows, and any VM read through its platform.** The final copy reads its disks as they were at one moment (a
shadow copy set, or a snapshot), and the database recovers from that as after a power cut. These databases
do not take part in a shadow copy as SQL Server does, so for data that was closed cleanly the service has to
stop (below).

**Linux with an agent.** The final copy of a running Linux machine shows all its disks at one moment: what was written while it
was read is read again until that is so. The new VM gets a state the database recovers from as after a
power cut. "Also pause writes at the end of the final copy" makes sure that a machine that writes all
the time gets there too: programs that write wait for the last moment. With "Keep writes paused until
the source is off the network" (a Linux machine with an agent) nothing is committed on the source
after that moment either; what the applications do meanwhile was measured on the lab with PostgreSQL
and MariaDB ([changes.md](changes.md), "What the source's applications do while their writes are
paused").

**For a database that was closed properly**, on a machine with the agent: name its service in the cutover
dialog under "Services to stop for the final copy" (job setting `stop_services`). hcimig stops it when
all else is done and starts it again if the cutover does not happen. The dialog offers the services that
write to the disks and those of the databases it found. Do not stop it yourself before you confirm: a cutover whose last copy is over 10
minutes old brings over the rest first, and the database is down for all of it. For a VM on VMware,
Hyper-V or SCP "Shut it down" does the same.

hcimig can stop services only. A database that somebody starts by hand you stop yourself: copy once more,
stop it, and cut over within 10 minutes. For one in a Docker container the service offered is
`docker.service`, and stopping it stops all containers of the machine; where Docker is set to leave them
running (`live-restore`), and under Podman or Kubernetes, stop the container yourself in the same way.

**MyISAM tables** of a MySQL or MariaDB have no log to recover from. Each one that was in use when the final
copy read it arrives as not closed. MariaDB checks and repairs such a table when it is first opened, and
whoever asks for it waits meanwhile. MySQL as shipped opens it as it is, with whatever is wrong in it. hcimig
says how many were written within the last day, before the first copy, in the Cut over dialog and in the
report's "Left to do". Stop the service for the final copy, which closes them. Where that is not possible, put
`myisam-recover-options=BACKUP,FORCE` under `[mysqld]` in the settings on the new VM and restart the service:
MySQL then does as MariaDB does. `mysqlcheck --auto-repair --all-databases` repairs all of them at once.

### 13.6 Licence services

A licence service keeps a licence for its own machine or hands licences out to others (FlexNet, Sentinel,
CodeMeter, and those that many makers bring with their programs). Most of these licences are bound to the
machine: to a MAC address, the BIOS UUID, the CPU, the serial number of the disk, or a key on USB. The new VM
has new serial numbers, another UUID and other MAC addresses unless you keep them, and often another CPU type. A
licence may be refused there: at once, or after some days in which the program runs on without it.

hcimig names the service in "Checked before starting" and in the Cut over dialog, holds nothing up and changes
nothing. A service whose name has none of the usual words (section 13.1) is not found. What else it says
depends on what is known of the licence. The licence file of a FlexNet server says what the licence is bound to;
hcimig reads only its `SERVER` lines and the names of the makers' programs, no line with a key.

| The licence is bound to | What the dialog says | What to do |
|---|---|---|
| the MAC address of a network card of this machine | which card, with the button **Keep the same MAC addresses** | press it. Nothing is left to do after the cutover |
| the hardware id (BIOS UUID) of this machine | that the new VM needs the same one, with the button **Keep the same hardware id** | press it, and have the source shut down at the cutover. Nothing is left to do after it |
| a MAC address that none of the copied cards has | which address | ask the maker for a licence file for the new VM before the cutover |
| another number of a machine, or its platform (a VM of VMware or Hyper-V, a physical machine) | that the new VM cannot use it | the same |
| a licence key that is plugged in | the key by its name (section 13.9), or that the licence needs one | map it to the new VM, or ask the maker for a licence without a key. For a key on a parallel port, ask for one on USB |
| the machine's name or IP address, the number of its volume C:, or nothing at all | nothing: the new VM has the same | nothing. If you give the new VM another IP address, a licence that is bound to the old one needs a new file |
| something else, or it is not known: every other licence service | that such licences are usually bound to the machine | ask the maker how they move to the new VM |

**A licence that knows the machine by its IP address**, such as that of a web hosting panel, goes on as long as the new
VM has the same address. Where it gets another one ([operations.md](operations.md) 5.7), have the maker change the
address of the licence before the cutover. hcimig does not find such a licence by itself.

**A licence that has to be released first.** Some makers want a licence released on the old machine before
another one gets it. When that is done depends on what the cutover does with the source:

- it is shut down or taken off the network: release the licence before the cutover, or choose "Leave it as it is"
  for the source and take the old machine off the network yourself later;
- it is left as it is: release the licence after the final copy, before you take the old machine off the network.
  Where both are in one network, the new VM waits until the source is off it, and the machine's page says at that
  moment that this is the time for it.

Once the new VM runs, start the old machine only without its network: the two have the same name and addresses.
It can then release a licence only in a way that needs no network, where the maker has one.

**"Keep the same MAC addresses"** helps a licence that is bound to a MAC address alone. It does not help one that
also looks at the UUID, the CPU or the disk. Where hcimig cannot set the addresses (a new VM that you made
yourself, a source on HCI), the line says to set them on the platform.

**"Keep the same hardware id"** gives the new VM the BIOS UUID of the source, the number that a program gets when
it asks the system for that of the machine (`wmic csproduct get uuid` on Windows,
`/sys/class/dmi/id/product_uuid` on Linux). It is off until somebody chooses it. When the maker of a program says
that its licence hangs on this id, switch it on under **Change settings** on the machine's page, or when you set the machine
up. It does not help a licence that also looks at the CPU or the maker of the machine.

- Two running machines must not have the same id. The source is shut down at the cutover and stays off. On HCI the
  new VM gets the id only then. When the source is left running, the new VM keeps its own, and the machine's page
  and the report say so.
- SCP gives an id only to a VM that it is making. The new VM has it from then on, also while it copies. When the
  new VM exists already, remove the migration together with that VM and set the machine up again.
- On HCI the disks of the new VM get the serial numbers of the source's disks with it (`wmic diskdrive get
  serialnumber` on Windows, `lsblk -o NAME,SERIAL` on Linux), at the cutover. A disk can show 20 characters at most, and
  only letters, digits, `-`, `_` and `.` are taken: the longer numbers of a SAN or of VMware cannot be kept. The
  machine's record names the numbers that were given. SCP has no setting for it. What a licence often calls the disk's number is
  that of the volume (`vol C:`): it is part of what is copied, and always the same.
- A platform that refuses the id stops nothing: the new VM has one of its own, and hcimig says so.
- For a new VM that you make yourself, set the id on the platform.
- On a Linux with a kernel before 3.8, `dmidecode` may show the first half of the id in another order than before.
  `product_uuid` shows it as on the source.

**A test VM is another machine.** It has a UUID and MAC addresses of its own, also when the new VM is to get those
of the source. A licence that is refused in a test start may work on the new VM. Do not activate or release a
licence on a test VM: it would be bound to a machine that is deleted again.

**A program that PCs start from a shared folder of this machine.** The accounting program of a small office often lies in
a folder of its server, and no service shows it there. The agent finds it by its use: two PCs have it open over the share
at the same time, or one PC for an hour or longer. When nobody works, it looks once a day for a program beside the files
of its database (`.dbf`, `.mdb`, `.accdb`, `.tps`, `.btr`), not deeper than one folder below the shared one. It reads names
of files and what the program says of itself, not who has a file open. On Linux only the second way exists, and a machine
that is read through its platform is not looked at.

Such a program is often registered to its machine. Before the cutover, ask its maker whether it may run on a virtual
machine and how it is registered there. Choose a cutover after which the maker can be reached. For that talk:

| The new VM has the same | The new VM has another |
|---|---|
| computer name, users and groups, IP address (unless you choose another) | board and serial number; BIOS UUID, unless "Keep the same hardware id" is chosen |
| drive letters, names of the shared folders, paths | processor type, as a rule |
| serial numbers of the volumes (`vol C:`) | serial numbers and model names of the disks |
| Windows' own machine identity (SID, MachineGuid) | MAC addresses, unless "Keep the same MAC addresses" is chosen |

**The licence of Windows itself** (since 2026-12-26). A Windows that a maker sold with a server or a PC (an OEM
licence) stays with that machine by Microsoft's terms, also when it runs in a VM on it. hcimig sees this in the product
id on the copied disks and says it once in "Checked before starting". The report says it again, and its CSV has `oem`
in the column `windows_licence`: that is the list of licences to plan. Nothing stops for it. From Server 2008 and
Vista on such a Windows starts on the new VM and may say that it is not activated. The new VM needs a licence of its
own; Windows Server licences that were bought for the hosts of the new platform cover its servers. Of volume and boxed
copies nothing is said. A Windows XP or Server 2003 lets nobody sign in without activation: section 4.3. hcimig does not
read the product key.

**The activation of Windows** (since 2026-12-26). To the licence of a Windows the new VM is another machine. The system runs on without
activation and tells only somebody who signs in, which on a server can take months. So the new system asks Windows'
own licence service and tells the manager what it says (Windows 7, Server 2008 R2 and newer, where the new VM reaches
the manager). The check after the cutover has a row **Activation of Windows** only when somebody has something to do,
and the row closes by itself within half an hour of that. hcimig activates nothing. Of the product key it reads only the kind,
which `slmgr /dlv` shows as "Product Key Channel".

| Kind of key | What comes of the move | What to do on the new VM, in a command prompt opened as administrator |
|---|---|---|
| `Volume:GVLK`: a server of the site (KMS) or the domain activates it | it asks again by itself, every two hours. The row comes only when it has had no answer for three hours | `slmgr /ato`. The answer says what is in the way: often port 1688 of that server, or its entry in DNS |
| `Volume:MAK` (one key for many machines), `Retail` | it is no longer activated | `slmgr /ato`. A MAK is good for a number of activations, and this is one of them |
| `OEM:...`: it came with the old machine | it is no longer activated, and its licence stays with that machine | put in the key of another licence with `slmgr /ipk`, then `slmgr /ato` |
| `VT:IA`: its Hyper-V host activates it (AVMA) | named before the cutover: nothing but a Hyper-V host can do that | the same |

When Windows gives another reason than the new hardware, it was not activated on the source either, and there is no row.
Office has an activation of its own, which is not looked at.

**A Windows that activates others (KMS).** hcimig knows it by the program that serves its port 1688, by the kind of its
key, or by what such a Windows notes in its registry (`KeyManagementServiceVersion`), and names it before
the cutover. Its own activation is bound to the hardware as well, and without it the new VM activates nobody. No PC
shows that at first: each stays activated for 180 days after its last answer.

- After the cutover run `slmgr /ato` on the new VM. For that it needs a way to Microsoft. One key is good for six such
  servers, and each of them can be activated ten times.
- `slmgr /dlv` shows whether it is activated, and how many machines have asked it: it activates servers from 5 machines on,
  and PCs from 25. Where it activates Office too, `slmgr /dlv all` lists that key as well; its "Activation ID" goes behind
  `slmgr /ato`.
- Let the new VM keep the name and the IP address: PCs may have them typed in.
- The other way is a new server of this kind, set up beside the old one before the cutover.

### 13.7 Machines that replicate with others, or hand something out

DFS Replication, etcd and replicating databases have the trouble of 13.2 as well. Each member numbers
its changes, and the others remember the numbers. When the source goes on after its final copy, the
others have seen numbers that the new VM does not know and gives out again for something else: files
made on the new file server look fine there and never reach the others, an etcd member breaks what its
cluster agreed on, the standby of a MySQL stops with an error or skips changes without a word, a PostgreSQL
standby that is ahead stops following.

The same holds for what hands something out. A DHCP server that goes on gives out addresses that the new VM
does not know and gives to other machines as well. The certificates that a certificate authority issues
after the final copy are not in the new VM's database. WINS and AD LDS number their changes.

One of these prevents it:

- the service is stopped on the source for the final copy. Where the cutover dialog has "Services to stop
  for the final copy" (hcimig runs on the machine itself), name it there: `DFSR`, `DHCPServer`, `CertSvc`,
  `WINS` and `ADAM_<instance>` are offered where the machine has them. Elsewhere
  stop it by hand right after a copy has ended and confirm at once;
- the source is shut down, or taken off the network, before the final copy (`source-after`; VMware,
  Hyper-V and SCP);
- writes stay paused until the source is off the network (a Linux machine with an agent that is shut down
  or disconnected at the cutover). hcimig preselects it for a machine with a database or etcd.

Some databases ask for less, or for something else:

- **A standby** (a MySQL, MariaDB or PostgreSQL that only takes the changes of another server) asks that
  server for all since its last one. It catches up by itself after the cutover, as long as the other still
  keeps its log since the final copy. A MySQL of version 5.7 or older that does not go by GTIDs keeps its
  place in that log in a file of its own, which can be behind after a power cut: stop its service for the
  final copy.
- **A node of a Galera cluster** takes what it lacks from the other nodes. Cut over one node at a time, the
  next one when this one is in step again. The same holds for a PostgreSQL under Patroni, pg_auto_failover or
  Stolon, which settle by themselves which server is in charge.
- **Disks mirrored with DRBD**: what the source writes after the final copy is on the other machine and not on the
  new VM, and DRBD does not notice the difference. It takes both for the same, and the old blocks stay. So one of the
  three ways above is needed. The service to stop is the cluster software (`pacemaker`), or what uses the disk. If it
  was not stopped, have the new VM take the whole disk again from the other machine: `drbdadm invalidate <resource>`
  on the new VM, while the other one is in charge.
- **A PostgreSQL with a subscription**: the server it subscribes to does not send again what the source has
  confirmed. What the source takes after the final copy, the new VM never gets, so one of the three ways
  above is needed.

Look after the cutover whether it goes on (the report's "Left to do" has the line that fits): MySQL and
MariaDB `SHOW REPLICA STATUS` on the standby (older versions `SHOW SLAVE STATUS`), Galera
`SHOW STATUS LIKE 'wsrep_local_state_comment'` (`Synced`), PostgreSQL the view `pg_stat_replication` on the
main server or `pg_stat_subscription` on the one that subscribes, MongoDB `rs.status()`, SQL Server
"Always On High Availability" in Management Studio, Oracle the view `V$ARCHIVE_DEST_STATUS` on the main server,
DRBD `drbdadm status`.

And do not start the source again once the new VM runs. hcimig says this in the pre-check and in the
cutover dialog, and leaves the decision to you: unlike a domain controller, such a machine is not held.
Not recognized: a database with partners on a source read through its platform (its cluster and DRBD are, by their
settings on the copied disks), and one whose partner was not connected when the agent looked. What
DFS Replication does on a new VM was not run on the lab; the rule follows what Microsoft says about
members that were restored from a snapshot.

### 13.8 What runs now and does not start by itself

A migration is a restart. What somebody once started by hand on the old machine is not there on the new
VM. The agent looks for that while the machine runs.

**Services are started on the new VM by hcimig.** The Cut over dialog names them in one ticked line: "Also start
on the new VM: Tomcat9". Untick it if another server takes over that work. There is nothing else to do.

- Which ones: a service of the machine's own programs that runs, and that nothing starts with the system. On Windows
  its start type is manual, no event starts it, and no service that starts with Windows depends on it. On Linux it is
  not enabled, and no other unit, socket or timer brings it. It serves a port, or it has run for an hour. Not meant
  are the parts of the system itself, and what looks after the old hardware or the old platform.
- When: at the first start of the new VM, once the services that start with the system are up, or after 3 minutes. They
  come one after the other, in the order in which they were started on the source. One that fails is tried again after 2
  minutes, and once more after another 5. One that ended without an error, or that somebody stopped, is left alone.
- A restart in the first hour of the new VM starts them again. After that it is as it was on the old machine: how a
  service starts is not changed. To have one after every restart, set its start type to automatic (Windows) or
  enable it (`systemctl enable <name>`).
- Not started are those of a machine that shares its address with another one (section 13.11): the other may do that
  work by then. Nor does a boot image do it that is older than this function. They are named then, as below.

**What the new VM does not start is named** in "Checked before starting", as it was when the machine was set up, and in
the Cut over dialog, as it is by then, each with what to do about it:

| What | When it is named | What to do |
|---|---|---|
| A service that serves a port or has run for an hour | nothing starts it with the system, and the new VM does not either (see above) | set its start type to automatic (Windows), `systemctl enable <name>` (Linux) |
| A program that serves a port (Linux) | it was started in somebody's login, or with `systemd-run` | give it a service of its own |
| A program in somebody's session (Windows): the screen of a control room, the program at a scale, one that prints labels | it serves a port (on Windows 10 and 11: one that another machine uses); or it has worked for a day without a stop, with the processor or together with another machine of the site; or a file in a Startup folder starts it, and it has run for a day | give it a service of its own, or have that person sign in after each start |
| A Docker container (Linux) | it has run for an hour, has no restart policy (Docker's default), and no unit, init script or cron file names it or its compose project. Not those of Kubernetes, a swarm, Nomad or ECS | `docker update --restart unless-stopped <name>` |
| A mounted disk or share (Linux) | neither `/etc/fstab` nor a unit nor the automounter names it | a line in `/etc/fstab` |
| An IP address on a network card (Linux) | it is in effect, did not come from a DHCP server, and none of the files names it in which a Linux keeps its network or starts something | add it to the network settings of that card |
| A route through a network card (Linux) | somebody or a script set it (`ip route` shows it with `proto boot`), and none of those files names that network | add it to the network settings |
| A route through a network card (Windows) | it was set without `-p`, so Windows does not keep it (`netsh interface ipv4 show route store=persistent`) | the command that is shown with it: `route -p add ...` |
| The reverse: a line of `/etc/fstab` (Linux) | it mounts something at every start, and nothing is mounted there now: a mistake in the line, a disk that was taken away. Linux stops its start at a line that fails | nothing: on the new VM the line gets the option `nofail`. If you need what belongs there, mount it before the final copy |

On a node of a cluster (corosync, or a Windows failover cluster) nothing is started or named: there the cluster starts
and mounts. Of a card that has its address from a DHCP server no route is named, because that server may have
sent it.

Set it up on the source before the final copy: it is then copied with the rest, and the line in the Cut over
dialog goes away with the agent's next look (5 minutes, not while a copy runs). Or start it by hand on the
new VM.

**After the start hcimig looks whether they run**, and with them the services that start with the system: "Its services
run as before", in the check after the cutover ([operations.md](operations.md), section 8.7a).

**Programs in somebody's session.** People have many programs open, and few of them matter to anybody else.
So these are not named: what belongs to Windows or comes from Microsoft; a browser, a chat, and whatever is
connected with the internet most of the time; a program that runs in the sessions of several people; and one
that lies beside the program of a service, because it is only that service's window. Nothing is named where
Windows signs somebody in by itself after each start (`AutoAdminLogon`): there the program comes back as on
the old machine. A day of work is known when the agent has run for a day.

A new VM stands at its sign-in screen after the cutover, and such a program is not there until somebody signs
in. So the check after the cutover asks the new system for it by its name, and the machine needs a look until
it runs ([operations.md](operations.md), section 8.7a, "Programs that need somebody signed in").

Not looked for: programs without a port that somebody left running on a Linux, Podman, a Docker that runs without
root, services of a user (`systemctl --user`), firewall rules that are in no file, services on a Linux without
systemd (containers and mounts are looked at there), and sources read through their platform. After the cutover
hcimig asks the ports that the source served, and says which do not answer.

### 13.9 What hangs on the machine and does not come along

A copy of the disks has every file, and nothing of what is plugged into the machine. The new VM starts, and a
program on it does not, because its licence key, its serial line or its card stayed behind. hcimig looks for
such things on the source and names each one it finds, with what to do about it:

| Found | What to do |
|---|---|
| A licence key on USB | At the cutover, plug it into a node of the new platform and map it to the new VM (Sangfor HCI: USB Mapping). Or ask the maker before that for a licence without a key |
| Another USB device that is worked with: a card reader, a token, an instrument | The same, if a program on this machine needs it. Or use a box that brings USB over the network |
| A serial or parallel port in use | For a device on it, map a USB adapter with such a port to the new VM, or use a box that brings serial lines over the network. Try it before the cutover |
| A card that a VM does not have: for capturing pictures or signals, a fieldbus, telephone lines, many serial ports, a graphics card that computes | If a program needs it, put it into a node of the new platform and map it to the new VM (Sangfor HCI: PCIe Mapping). Or leave this machine where it is, and move only its database or its files |
| A tape drive or a tape library | Move the backup job that writes to it to a machine that keeps the drive |
| A printer on a cable that others print on through this machine | Connect it to the network or to a PC, and share it there |
| A UPS that reports by cable | When this machine tells others to shut down at a power cut, another machine has to do that |
| A program on a Windows with several network cards that is set to one of them | Nothing before the cutover. On the new VM, open the program's settings and choose the new card. The line names the connection that was chosen |
| A program on a Windows Server that can encrypt files | Ask the person who looks after it how the new VM gets the key. Below |
| A PC that somebody works at, whose Remote Desktop is switched off, or whose edition of Windows has none | Nobody reaches the desktop of the new VM without it. Switch it on, or upgrade to Windows Pro. When that PC has a licence key, try first whether its program starts in a Remote Desktop session: some keys do not allow it |

**Where it is said.** The machine's page has one line, "Does not come along to the new VM: …", and says under
"Checked before starting" what to do about each. The Cut over dialog names it again. In the list of machines such
a machine has a quiet word ("Stays behind: USB licence key"), and the filter **Stays behind** shows only those; the
page of a wave or an application group has one line for all of its machines. After the cutover each is an open
point of the migration report, until somebody marks it as done ([operations.md](operations.md), section 8.13);
a UPS and Remote Desktop are only a note there. No cutover waits for any of it. A program that is set to one network
card has nothing to be arranged before the cutover: it is said under "Checked before starting" and in the report only.
One that can encrypt files is said there once, and again only when a service of the new VM does not answer.

**A program that can encrypt files** keeps them closed for whoever has no key. Many get the key from a server, for the
machine that they were registered on, and some refuse it to a copy of that machine: the new VM starts, its files are
there and its database cannot read them. The person who can register it, or switch that binding off beforehand, is then
hard to find at night. hcimig knows such a program by the group in which Windows keeps its driver (`FSFilter
Encryption`), not by a list of products. It cannot see whether any file is encrypted, so ask even when nobody knows of
one. Not looked for on a PC, where many security suites bring such a driver along, and not on Linux. Whole disks that
are encrypted are another matter (section 11). No such program has been moved on the lab.

**A program that is set to one network card** is silent on the new VM although every address answers a ping: the
control software, call recorder or backup agent looks for a card that is gone. Windows lets a program keep that
choice by what the card is called ("vmxnet3 Ethernet Adapter #2") or by the id of its adapter, and the new card has
another name and another id. The connection's name and its addresses do come back (section 4.4), so programs that go by
these need nothing. hcimig searches the settings that programs keep in the registry (`SOFTWARE`, without what Windows
itself keeps there) for the cards of the old machine. It names a program that knows some of the cards and not all that
have an address: one that lists them all has chosen none. A name that hcimig gives is the first two levels of the
program's settings there, mostly the maker and the program. What was tried: made registries, and fifteen
public ones of ordinary systems (Windows 7 to 11, Server 2008 to 2022), where only VMware Tools keep a card; those are
left out. No program that is set to a card has been moved on the lab yet.

**A mapped device stays in one node.** Write down which one: when that node is down, the device is gone too. On
Sangfor HCI a USB device can stay in its node while the new VM runs on another node of the same cluster, and it is
mapped again by itself after a failure; it may have to be allowed on HCI's management page before a VM can have it
(by Sangfor's documentation for HCI 6.11; not run on the lab yet). A card is different: with it, the new VM runs
only on the node that the card is in. On a platform that a provider runs, ask the provider first whether a device of
yours can be plugged in there. If not, a box that brings USB or serial lines over the network is left, or a licence
without a key.

**Which source says what:**

| How the source is read | What is seen |
|---|---|
| The agent on Windows | What is plugged in now: USB devices, cards, tape drives, the serial ports of adapters and cards, shared printers on a cable. On a server also a driver that can encrypt files. A serial port of the main board only on a physical machine and once a program had it open; Windows does not say which program |
| The agent on Linux | The same. Of ports only those that a program had open since the agent started, with the program's name; printers from the list of CUPS |
| The boot image on a machine that is switched off | Windows: what was plugged in when it last ran, unless nothing of that maker is in the machine any more. Linux: what is in the machine now |
| VMware, Hyper-V, Nutanix | What the platform hands to the VM: a USB device, a card or a tape drive of the host, a part of a graphics card, a serial port that leads to one of the host, to a terminal server or to a named pipe. After the first copy also what the copied disks say |
| HCI, SCP, a disk image | What the copied disks say after the first copy: of a Windows the devices it had when it last ran, and on a server a driver that can encrypt files; of a Linux its printers on a cable |
| Every Windows, however it is read | From the copied disks, at most once a day: the programs that are set to one network card. The agent does not search for them on the running system |

An agent looks again every few minutes, except while a copy runs: what was unplugged is then gone from the line.

**Never named**, since most machines have it: keyboards, mice, hubs, sound, cameras, phones, disks on USB (they have
a note of their own), network and storage cards, a graphics card for a screen, what a server's management
controller shows (a virtual keyboard, a CD drive, a network card), what is built into a laptop, a platform's own
virtual devices, a serial port that is only a console.

**Not found:** what was not plugged in when hcimig looked; what hangs on the parallel port of a Windows machine's
main board, except a shared printer; a licence key that has neither a number known for such keys nor a driver of
its own while no program is seen to use it; and the choice of a network card that a program keeps in a file of its own,
in a project or for one user. **No line does not mean that nothing hangs on the machine:** those who
work with it know.

### 13.10 When the new VM is at another site than its source

A program that stays at the source's site works with the new VM over the link from then on. For one page it can ask
a database, or a file in a shared folder, hundreds of small questions, one after the other, and each of them waits
for the way there and back. 300 questions take 0.2 seconds within a building and 6 seconds at 20 ms. The link is
not full then and the new VM has nothing to do, but the program is slow.

**What hcimig says.** For a machine with a database that others use, or with shared folders, "Checked before
starting" on its page says how long a ping from the source's site to the new VM takes, when that is 5 ms or more.
The Cut over dialog says it again. No cutover waits for it.

**Try it before the cutover.** Start the program on a computer at the new VM's site and let it work with the source.
The way is as long as it will be after the cutover, so the program is as slow as it will be then.

**When it is too slow:**

- Cut over the servers that use the database together with it: put them into one application group
  ([operations.md](operations.md), section 6.1).
- Let the people at the old site work with the program by Remote Desktop, on a server at the new VM's site. Then only
  pictures and keys go over the link.
- Ask the maker of the program for a way to work from another site.
- Or leave this machine where it is.

A program in a browser hardly feels the way when the web server is at the same site as its database.

**When nothing is said although the way is long:** hcimig sees how far each of the two is from the manager. So it
knows the way between them only when the manager is at the site of one of them. It does not know it either for a VM
that a manager at the new VM's site reads through its platform; with a collector at the source's site it does.
A database that takes nobody from another machine is not mentioned (a PostgreSQL or MySQL as many web servers have
it): with the agent hcimig sees that.

### 13.11 Servers that stand in for each other

Many services run on two or more servers: when one is gone, another one goes on with its work. A cutover switches
one of them off for some minutes, so the other one does take over. For most of them that is what they are made for.
hcimig recognises it, says in the Cut over dialog who does the work meanwhile, and holds no cutover for it. A service
that goes on running on the other server afterwards is not missing on the new VM: the check says where it runs
([operations.md](operations.md), section 8.7a).

| What there is | From what hcimig knows it | What the dialog says | What to do |
|---|---|---|---|
| Cluster software, and each node has its own disks: an availability group, Pacemaker | the settings of the cluster (Windows: `HKLM\Cluster`; Linux: `/etc/corosync/corosync.conf`, `/var/lib/pacemaker/cib/cib.xml`, `/etc/cluster/cluster.conf`) | to which node the work moves, and that the new VM catches up by itself | if the source is in charge now, move its roles to another node before the cutover: an availability group with *Failover* in SQL Server Management Studio, other roles with *Pause*, *Drain Roles* in Failover Cluster Manager, Pacemaker with `pcs node standby <node>` |
| Cluster software, and the nodes share disks | the same | that these disks are not copied | section 13.4 |
| An address that moves between servers | keepalived's settings; on Windows an address that a card has now and that is in none of its settings | to which server it moves | nothing |
| Network Load Balancing in Windows | its settings in the registry | that all users go to the other servers | nothing before the cutover. After it, add the new VM to the cluster with its new network card (section 4.4) |
| A database, or a disk mirrored with DRBD, that another server has as well, and no cluster software | section 13.1 | that an automatic take-over has to be off | below |

**Why an automatic take-over has to be off.** A standby that takes over while the source is off becomes the main server
and takes in data. The new VM then starts as the main server too, as it was at its final copy. Two servers take in
data, and what one of them took in is lost. So switch the take-over off before the cutover, and on again when
both are in step: `repmgr service pause` and `unpause` for PostgreSQL with repmgr, `ALTER DATABASE <name> SET WITNESS
OFF` for a mirrored SQL Server, `DISABLE FAST_START FAILOVER` in Oracle's `DGMGRL`. Or move the work to the other
server yourself, wait until the source follows it, and cut over the source as the standby. With cluster software none of
this is needed: it settles who is in charge when the new VM comes back.

**When the other server has taken over all the same.** Before the new VM starts, hcimig looks for the addresses of the
source on its network ([operations.md](operations.md), section 8.4). Another server that has a shared address then is
expected, and the new VM starts. It waits only when all of this is so: the source had that address when its cutover
began, another server has the same data, and no cluster software settles who is in charge. The page then says who took
over. If nothing was saved there, make that server the standby again and press **Look again and start**. Otherwise leave
it in charge: start the new VM without its network, set it up as the standby of that server, and connect its network.
The migration report has an open point for each such database: whether the servers are in step again, and that the
take-over is to be switched on again.
hcimig sees this only by a shared address. Where programs know both servers by name, look yourself which one is in
charge before you start the new VM.

**One at a time, and the one that is not in charge first.** Then each service has one break of seconds, or none.
hcimig sees to that by itself when both are in hcimig, also in one wave or application group: the second one starts
when the first is checked on its new VM ([operations.md](operations.md), section 6.2). That check does not see whether a
database is in step again (section 13.7 says how to look). Where that has to be certain before the second one goes off,
give the second one a later time.

**"Shut it down" or "Take it off the network".** A node that is shut down leaves its cluster in order. One that only
disappears can take a cluster of two with it, when no witness is there to vote. So choose "Shut it down" for a cluster node.

**The log since the final copy.** A standby and a node catch up from what the server in charge kept since then. The time
between the final copy and the start of the new VM is a few minutes. A log backup in these minutes can cut the log of an
availability group shorter than the new VM needs. It then has to be seeded again. So make no log backup during the
cutover.

**What hcimig does not see:** servers behind a load balancer or a name in DNS that spreads the users, and pairs that only
their programs know. It says nothing about them. Two names that end in 1 and 2 are no proof, and it does not go by names.

### 13.12 Two machines of one computer name in one network

The servers of several sites are often set up by one recipe, and each of them is called `SERVER`. While each stands
alone, nobody notices. In one network Windows gives a name to one machine only. When both new VMs come into one
network, both start and both look in order. But whoever opens `\\SERVER` finds one of the two, not always the same
one, and a program that looks for its server by that name can end up at the wrong one.

**What hcimig says.** It compares the computer names of the machines whose new VMs come into the same network: of a
Windows, and of a Linux that shares folders. The machine's page names the others with the same name, and so do the
pages of its wave and of its application group and `hcimig ctl job <job>`. No cutover waits for it, and hcimig
renames nothing: people and programs know a machine by its name.

After the cutover the machine that came later has an open point in the migration report. It goes by itself when the
name of its new VM is changed. For that hcimig's program in the new VM says its name for a day at most; after that,
tick the point.

**What to do.** Let the machine keep the name that more people and programs use, and rename the other one on its new
VM, before the second of the two starts there where that can be done. In Windows: **System Properties**
(`sysdm.cpl`), **Change…**, then restart. Then give the new name to those who used the old one: shortcuts and
connected drives (`\\SERVER\…`), the settings of programs that work with this server. SQL Server also keeps its own
record of the name: `sp_dropserver '<old>'`, `sp_addserver '<new>', 'local'`, and restart its service.

A domain controller, a certificate authority, an Exchange server and a node of a cluster are not renamed like that.
Rename the other machine, or give one of the two a network of its own.

**When nothing is said although two machines have one name:** they are in one network already, before the migration;
their new VMs come into different networks; or it is not known into which network a new VM comes (a destination where
VMs are made by hand). Of a VM that is read through its platform the computer name is known after its first copy.
