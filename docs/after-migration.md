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
| Disk size | As on the source | Rounded up to whole GiB. A larger GPT disk gets its backup header moved to the new end. Partitions and file systems are **not** grown. | Partly | Grow partitions yourself if you want the extra space. |
| Disk controller | Whatever the source had (VMware PVSCSI/LSI, Hyper-V, physical RAID, ...) | VirtIO disk (HCI "Support VirtIO") when the copied system was found to carry the VirtIO disk driver; emulated IDE otherwise. | Yes | If the VM is on IDE, see sections 3 and 4: it starts slowly (minutes of black screen in the boot loader). |
| Network card model | Whatever the source had | VirtIO for every card when the copied system was found to carry the VirtIO network driver (Linux: `virtio_net` for every kernel; Windows: `netkvm` installed, or put in from HCI's tools image and installed at the first start); Intel e1000 otherwise (Windows XP / Server 2003, very old Linux). The machine's page and the report say which, and why. | Yes | Nothing. A fixed model for one machine can be set through the API (`nic_model`). |
| Network the card is on | The source's networks | **Every card** of the new VM is connected to the one network chosen in the destination. | Yes | Move cards to other networks in HCI if the source had cards on several networks. |
| MAC address | The source's | New addresses from HCI. With "Give the new VM the same MAC addresses": the source's addresses. On HCI the new VM has addresses of its own while it copies and gets the source's at cutover, when it is switched to its own disk; on a destination you operate yourself, from the moment you create the VM. | Yes | On HCI: choose "taken off the network" or "shut down" for the source at cutover. By default hcimig does nothing to the source (see "The source machine" below): the new VM then starts beside it with the same MAC addresses, and you must take the source off the network yourself first, or cut over with the new VM left off. On a destination you operate yourself: keep the new VM on a network the source is not on until the source is off. |
| IP settings | Linux and Windows: what the system's own settings say | Linux: the system's own settings, unchanged, except that old MAC addresses written in them are replaced by the new ones. Windows: the new card is new hardware and starts with DHCP; **fixed IPv4 settings are set again on it at the first start** when it is certain which card they belong to (section 4.4; built, not yet proven on a real Windows). HCI's own address injection is not used (its fields are sent empty). | Windows: yes, when the card is certain (switchable) | A DHCP system gets an address from DHCP for the new MAC (a reservation by MAC no longer matches unless the MAC was kept). A **Windows** system with a fixed address: read the machine's page. "fixed IP settings: given back" means check the address after the first start; "NOT given back" means type the settings the record lists (section 4.4). |
| Interface names (Linux) | `ens160`, `eth0`, ... | The same names, pinned to the new MAC addresses by a udev rule. | Yes | Check `ip addr` after the first start (section 3.5). |
| Host name | As on the source | Unchanged | No (block copy) | Nothing. |
| Machine identity (Windows SID, Linux `/etc/machine-id`, SSH host keys, certificates) | As on the source | Unchanged: the disks are copied block for block and the adaptation does not touch these. | No | The new VM and the source must not both run on the same network. |
| Firmware | BIOS or UEFI | The same as the source reported (BIOS when unknown). UEFI: the fallback loader `EFI/BOOT/BOOTX64.EFI` is added if missing. Secure Boot must be off. | Yes | UEFI migration to HCI is not yet proven (section 10). |
| Boot loader | As on the source | The same boot loader. Linux: `/dev/sdX` and `/dev/disk/by-id`, `by-path` names are replaced by `UUID=`. It is not reinstalled. | Yes | Nothing, unless the record has WARN lines. |
| CPU | Source's count | Same number of cores, 1 socket. CPU type: the cluster's own setting for new VMs (HCI's "vCPU type", asked from HCI; on the lab `Haswell-noTSX`), unless the destination's parameter `cpu` names another. | Yes | Adjust in HCI if needed. |
| Memory | Source's size | Same size, but at least 2048 MB (the boot image needs it during the copy). | Yes | A source with less than 2 GB now has 2 GB; lower it in HCI if you wish. |
| Time and clock | As on the source | The adaptation does not change time zone, NTP or clock settings. | No | Check the time after the first start. |
| Old platform tools (VMware Tools, open-vm-tools, Hyper-V integration services) | Installed | Still installed. hcimig does not remove them. | No | Windows: the pre-check tells you to uninstall the old platform's tools after the first start on HCI. Linux: remove them if you wish. |
| HCI guest tools (vmTools) | Not there (unless the source was an HCI VM) | Installed by themselves at the first start when "Install the HCI tools (vmTools) in migrated systems" is on (the default). | Yes (switchable) | If the machine's page says "guest tools: NOT running", install them by hand (section 5). |
| Licences and activation tied to hardware or MAC | Valid on the source | Not checked by hcimig. The new VM has different hardware (CPU type, disk controller, network card) and, unless kept, other MACs. | No | Check Windows activation and any application licence tied to hardware or MAC. |
| hcimig agent | On the source, if one was used | Its copy is removed from the new VM during the adaptation; the agent removes itself from the source after cutover. Both unless "Remove the agent from the source after cutover" is unticked. | Yes | See "Clean up" on the machine's page. |
| The source machine | Running | What you chose under "The source machine at cutover": left as it is (the default: hcimig does nothing to it), taken off the network (its network cards are disabled, it keeps running, nothing is unplugged or reassigned), or shut down. Never deleted. | Only what you chose | Left as it is: take it off the network or shut it down yourself before the new VM is used. Taken off the network: to go back, enable its network cards again. Shut down: to go back, start it again. Delete it only when you are satisfied with the new VM. |

## 2. What the new VM is made of

The manager creates the VM through HCI's API (`internal/dest/hci/hci.go`, `createVM`) and changes it
once more at cutover (`BootDisk`).

| Setting | While the copy runs | After cutover |
|---|---|---|
| Name | `mig_<source name>_<date>-<time>` (the console uses the browser's clock), or the name typed in "Name of the new VM" | unchanged |
| CPU | cores = the source's CPU count (2 if unknown), 1 socket, type = the cluster's own vCPU type unless the destination sets `cpu` (`Haswell-noTSX` only when HCI does not say) | unchanged |
| Memory | the source's size, at least 2048 MB | unchanged |
| Firmware | BIOS, or UEFI when the source boots with UEFI | unchanged |
| Disks | one per source disk, boot disk first (slots `ide0`, `ide1`, `ide3`, ...; `ide2` is the CD drive), qcow2, thin with metadata preallocated, on the datastore and storage policy of the destination | unchanged |
| Disk type | VirtIO ("Support VirtIO" on), guest type Linux (`l2664`): the boot image runs in the VM | VirtIO when the adaptation reported `RESULT virtio=yes`, IDE otherwise. For a Windows system HCI shows "Support VirtIO" as off until its tools are installed, although the disks are VirtIO: do not save a change to the VM's settings on HCI before then, or HCI moves the disks to IDE (the record says so at `boot.switch-to-disk`). If HCI refuses VirtIO for the guest type, IDE (the record says so in `boot.switch-to-disk`) |
| Guest type | Linux 64-bit | the migrated system's type, taken from the system name the source reported (for example "Windows Server 2016" gives `ws1664`) |
| Network cards | one VirtIO card per source card (one card if the source reported none), all on the destination's network, connected: the boot image has the driver, and a VirtIO card is not limited to an emulated 1 Gbit link | VirtIO when the adaptation reported `RESULT virtio_net=yes`, e1000 otherwise; each card keeps its MAC address, network and connect state (set in an edit of its own while the VM is powered off; the record says so at `boot.switch-to-disk` and `boot.nic-model`). A job's `nic_model` sets one model for both |
| MAC addresses | generated by HCI, or the source's with "Give the new VM the same MAC addresses" | unchanged |
| CD drive `ide2` | the hcimig boot image, boot order CD first | emptied, boot order disk first |
| Second CD drive (HCI tools image) | loaded at the start of Cut over (step `tools.load`), see section 5 | the VM is powered off at cutover; HCI says this image is gone after a power-off (not yet checked on the lab) |
| Power | started from the boot image | powered off, switched to its disk, started again if "Start the new VM after cutover" is ticked (default on) |

Other values the VM is created with, as API fields (their names in HCI's console were not checked):
`onboot=0`, `ha_enable=1`, `balloon_memory=1`, `numa=1`, `hotplug=3` (CPU and memory can be added
while the VM runs), `timing_sync_vm_clock_enable=0`, `tpm_enabled=0`, `graphic_type=cirrus` (a UEFI VM: `std`, Standard VGA, see docs/changes.md),
`mouse_type=usb`, a new BIOS UUID (not the source's). Change them in HCI if your standard differs.

**Through SCP (a pool with no HCI sign-in) the VM is made by SCP and differs in a few settings**
(`internal/scp/config.go`): memory and disks are rounded up to whole GB; memory ballooning, NUMA and
CPU and memory hot-add are off; the board is Q35 (the only one SCP 6.12's call takes); the CPU model is
whatever SCP and its HCI give a new VM (hcimig does not send one); a new BIOS UUID as well. The cards are VirtIO while the VM copies and VirtIO or e1000 after the cutover on both routes (the model is set with SCP's edit of the VM's cards, which keeps each card's address and network). A team that wants one
standard for every migrated VM sets these in HCI or SCP after the cutover. On a lab HCI 6.12 with 60
hand-made VMs both values of each of these settings were in use, so neither route's choice is unusual.

With a **hand-made** destination ("manual"), you create the VM yourself from the list the manager
shows, and after the final copy you remove the ISO, set the VM to start from disk 1 and start it. The
manager tells you to use IDE if the system does not carry the VirtIO disk driver.

## 3. Linux: what the adaptation changes

The adaptation runs inside the new VM, from the boot image, after the last block of the final copy is
written. It works on the copied disks, uses the system's own tools in a chroot, and never stops at a
step that fails: a step that cannot be applied writes a WARN line and the others still run. It ends
with "finished: guest adapted, no warnings" or "finished with N warning(s)".

### 3.1 Steps, files and when each is skipped

| Step id in the record | What it does | Files it changes in the migrated system | Skipped when |
|---|---|---|---|
| `finalize.partitions` | re-reads the partition tables; moves the backup GPT header to the end of a larger disk | the disk's GPT backup header | never (the move only for GPT disks that grew) |
| `finalize.scan`, `finalize.detect` | finds the file systems, LVM and software RAID, and the Linux root (a file system with `/etc/fstab`) | none | option `fix_linux=0` (not offered in the console) |
| `finalize.mount` | mounts the root and `/boot`, `/boot/efi`, `/usr`, `/var` as the system's own fstab says | none | |
| `finalize.initramfs` | makes sure every kernel's ramdisk can find a VirtIO or IDE disk (section 3.2) | `/etc/dracut.conf.d/99-hcimig.conf`, or `/etc/initramfs-tools/modules` and `initramfs.conf`, or `/etc/mkinitcpio.conf`, or `/etc/sysconfig/kernel` (SUSE), and the ramdisks in `/boot` that are rebuilt | no ramdisk tool found (WARN) |
| `finalize.fstab` | replaces `/dev/sdXN`-style names and `/dev/disk/by-id`, `by-path` names by `UUID=` | `/etc/fstab`, `/etc/crypttab` | option `fix_names=0` |
| `finalize.grub` | the same replacement in the boot loader's files | `/etc/default/grub`, `/etc/kernel/cmdline`, `/boot/grub/grub.cfg`, `/boot/grub2/grub.cfg`, `menu.lst`, `grub.conf`, `grub.cfg` on the EFI partition, `/boot/loader/entries/*.conf`, `/etc/sysconfig/grub` (`grubenv` is never edited) | option `fix_names=0` |
| `finalize.nics` | keeps the interface names (section 3.5) | `/etc/udev/rules.d/70-hcimig-net.rules` (new); `70-persistent-net.rules` and `30-net_persistent_names.rules` emptied; the old MAC replaced by the new one in `ifcfg-*`, netplan, NetworkManager, `/etc/network/interfaces*`, `/etc/systemd/network/*`. On old systems (section 3.8): the network records in `/etc/sysconfig/hwconf` rewritten for this VM's cards (records of cards it does not have are taken out), the `alias ethN` line in `/etc/modprobe.conf` or `/etc/modules.conf` | no network card to pin. The naming rule alone is left out when the system has no `/etc/udev/rules.d` or a udev older than 098 |
| `finalize.tools` (lines `tools state`) | places the HCI tools installer for the first start (section 5) | `/var/lib/hcimig-tools/`, `/etc/systemd/system/hcimig-vmtools.service` and its link in `multi-user.target.wants`, or two lines in `rc.local` | switched off, tools already installed, no tools image, or no way to run it at the first start |
| `finalize.agent-cleanup` | removes the copy of the hcimig agent that came with the disks | only the paths the agent reported (`hcimig*` program, its log spool) | the job keeps the agent, or no agent was used |
| `finalize.unmount` | unmounts the system | | |
| `finalize.uefi` | adds the fallback loader `EFI/BOOT/BOOTX64.EFI` (a copy of `shimx64.efi` or `grubx64.efi` from the EFI partition) | the EFI system partition | BIOS system (no EFI partition), the loader is already there, or option `fix_uefi=0` |
| `finalize.cleanup` | writes everything to disk, stops LVM and RAID | | |

Files the adaptation creates get the SELinux label of a neighbouring file, and files it edits are
rewritten in place, so their owner, mode and label stay. It does not ask for a full SELinux relabel.

### 3.2 Ramdisk (initramfs)

A ramdisk that already contains `virtio_blk`, `virtio_scsi`, `virtio_pci`, `ata_piix` and `sd_mod` (or
whose kernel has them built in, or does not ship them at all) is **kept as it is**: the record says
"ramdisks kept: all N need nothing more to find the disk of the new hardware". Otherwise it is rebuilt
with the system's own tool:

| Tool found in the system | What is changed before the rebuild |
|---|---|
| dracut (Red Hat family, SUSE 12 and later) | `/etc/dracut.conf.d/99-hcimig.conf` with `hostonly="no"` (a generic ramdisk). This file is written even when every ramdisk is kept, so later kernel updates also build generic ramdisks. |
| update-initramfs (Debian, Ubuntu) | the VirtIO, IDE and AHCI modules added to `/etc/initramfs-tools/modules`; `MODULES=dep` changed to `MODULES=most` in `initramfs.conf`. Also written when the ramdisks are kept. |
| mkinitcpio (Arch) | a `MODULES+=(...)` line in `/etc/mkinitcpio.conf`; all ramdisks rebuilt |
| mkinitfs (Alpine) | `virtio scsi ata` added to `features=` |
| mkinitrd | SUSE style: modules added to `INITRD_MODULES` in `/etc/sysconfig/kernel`; Red Hat 4/5 style: `mkinitrd --with=...` per kernel, the ramdisk it replaces kept beside it as `<name>.before-hcimig`, and only for kernels 2.6.18 and later or without a built-in IDE driver (section 3.8) |

On the lab, rebuilding one ramdisk took 33 of the 40 seconds of a Linux adaptation; a kept ramdisk
costs nothing.

### 3.3 VirtIO or IDE

The new VM's disk is VirtIO only when the adaptation proved all three: the ramdisk step succeeded,
every kernel that has a ramdisk carries `virtio_blk`, and `/etc/fstab` no longer names a disk as
`/dev/sdX`, `/dev/hdX` or `/dev/xvdX` (a line for a CD or floppy drive, or one with `noauto`, does not
count). The record shows `RESULT virtio=yes` or `RESULT virtio=no (the
disk stays on IDE)` and, for no, the reason (line `initramfs virtio`). A system on IDE starts very slowly
on HCI (the boot loader reads the disk at a few hundred KB/s). After you have made the ramdisk carry
`virtio_blk`, you can turn on "Support VirtIO" in the VM's advanced settings on HCI. A system whose
kernels have no VirtIO driver at all (kernel 2.4 and early 2.6: Red Hat / CentOS 3 and 4) stays on IDE;
the platform's tools do not change that.

**More than three disks on IDE.** On HCI (and on SCP, whose VMs are HCI VMs) a VM with IDE disks shows
its system only the first three: IDE has four places and the CD drive takes one. A fourth disk is on
the platform, complete, and the system does not see it; a file system on it is missing and a software
RAID set with a member there starts degraded (seen on the lab, 2026-12-06). hcimig therefore:

- refuses at set-up a migration that is sure to end that way: more than three disks together with
  "stays on an IDE disk" (`virtio=off`, also when switched later), with `disk_bus=ide`, or with "leave
  the copied system as it is" when the source's own disks are not VirtIO disks. The message names the
  ways out;
- when only the cutover finds it out (the adaptation found no VirtIO driver in a machine with more
  than three disks), warns before the system starts (step `boot.ide-disks`), says it in the machine's
  status ("N of its M disks are NOT visible to its system on IDE"; job field `ide_hidden`) and puts it
  first under "Left to do" in the report. Nothing is lost: once the system has the VirtIO disk driver,
  "Support VirtIO" on the VM shows it every disk.

### 3.4 Disk names

Only names that depend on the old hardware are replaced (`/dev/sda2`, `/dev/cciss/c0d0p1`,
`/dev/nvme0n1p3`, `/dev/disk/by-id/...-part2`, `/dev/disk/by-path/...-part2`). `UUID=`, `LABEL=`,
`PARTUUID=` and LVM names are left alone, because they do not change. When a `by-id` or `by-path` name
fits more than one disk, it is left unchanged and the record has the WARN line "cannot tell which disk
... was": replace it with `UUID=` by hand after the first start.

A system whose boot program does not know `UUID=` (Red Hat / CentOS 3 and 4: their `nash` reads only
`LABEL=` and device names) gets `LABEL=<label>` when the file system has a label, or the IDE name
`/dev/hdaN` when it is on the VM's first disk and every kernel has the IDE driver built in. When
neither is certain, the boot menu file keeps the name as it was, with a WARN line, and `/etc/fstab` gets
`UUID=` (which the `mount` and `fsck` of such a system read; its `swapon` may not: check `swapon -s`).

### 3.5 Network cards

The adaptation runs on the new VM itself, so it sees the new VM's cards. It pairs them with the
source's cards in order (first with first) and writes a udev rule that gives each new MAC the name the
system used before. The names come from the source's report; for a source read from outside (a VM read
through VMware, or a machine started from the boot image), the names come from the system's own network
settings (netplan, `ifcfg-*`, NetworkManager, `/etc/network/interfaces`, systemd-networkd).

- If the new VM has a different number of cards than the source, the record has a WARN line: check the
  network settings.
- If the system's own settings name no card at all (seen on the lab: a netplan with `ethernets: {}`), the
  record says so. Such a system had no working network settings before the migration either.
- Addresses, gateways and DNS servers in these files are not changed. Only the old MAC is replaced by
  the new one where a file names it.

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

Nothing. The adaptation does not touch the host name, `/etc/hosts`, `/etc/machine-id`, SSH host keys,
users, services, the time settings, cloud-init, or application configuration. It does not remove
open-vm-tools or Hyper-V daemons.

### 3.7 Which Linux systems

| | State |
|---|---|
| Ubuntu 22.04 on LVM, BIOS, systemd, update-initramfs | **proven** on the lab: from VMware (through the collector) and from HCI; ramdisk kept; started to the login prompt |
| Debian 12, BIOS and UEFI | run on real guests (reference.md, TASKS "Known limits") |
| dracut systems (RHEL, CentOS, Rocky, Alma, Oracle Linux, Fedora, SUSE 12+), mkinitrd, mkinitcpio, mkinitfs | built, tested with stand-ins only |
| SELinux enforcing | built (labels kept), not yet tried |
| Systems without systemd (CentOS/RHEL 6, SLES 11, Ubuntu 14.04): HCI tools through `rc.local` | CentOS 6.6 run on the lab (2026-12-05, agent in the guest): copied, cut over, started from a VirtIO disk, tools installed through `rc.local`. Open: section 3.8, "CentOS 6" |
| CentOS 3.9, 4.8 and 5.4 (machine started from the boot ISO) | **run** on the lab (2026-12-05), twice: the first runs each found a fault, the second runs (release 69) started and answered on the network without help: section 3.8. CentOS, not RHEL itself |
| UEFI on HCI | not yet proven end to end |
| Several network cards, `ifcfg` / NetworkManager / ifupdown / networkd guests | container tests only |

### 3.8 Old Linux systems (Red Hat / CentOS 3, 4, 5 and 6, and systems of that age)

The agent runs on Linux 2.6.32 and later. An older system (RHEL/CentOS 5 and before, SLES 10) is migrated
switched off: *Add a machine → Powered-off machine*, started from the boot ISO, which needs a 64-bit
processor and about 1.1 GB of memory, whatever the system on the disks is (give a smaller VM 2 GB and a
64-bit processor type for the migration, and set the new VM's memory on the set-up form). The
install command says so itself on such a kernel, before it downloads anything. On RHEL/CentOS 6 before
6.7 the system's `curl` cannot speak TLS 1.2; the command then fetches the program with `wget`, and the
SHA-256 check decides as before whether it is run.

What the adaptation does differently there, each from a run on the lab on 2026-12-05 (release 67) and
from the system's own source code. **The fixes were run on the lab the same day (release 69): CentOS
3.9, 4.8 and 5.4 each started on the new VM and answered on the network without a hand's help** (kudzu
took about a second and changed nothing; no kernel panic on 4.8; the tools were not scheduled and the
record says why).

| System trait | What happened on the lab | What the adaptation does now |
|---|---|---|
| kudzu (Red Hat / CentOS 3 to 5) keeps a hardware list in `/etc/sysconfig/hwconf` | CentOS 5.4: at the first start kudzu saw the old card gone, renamed `ifcfg-eth0` to `ifcfg-eth0.bak` and removed the `alias eth0` line: no network | the card's record in `hwconf` is rewritten to describe this VM's card, in the fields kudzu compares: address, driver, description (from kudzu's own table where the system has one), PCI vendor, device and subsystem numbers. kudzu then finds the hardware it has on record and changes nothing. Records of cards this VM does not have are taken out. `HWADDR=` carries the new MAC; the `alias ethN <driver>` line is set to the driver this system's kernels have for the new card (left alone, with a line in the record, when none is found). The first version of this fix took the records out instead: on CentOS 3.9 kudzu then showed "Hardware configuration timed out" for 30 seconds at **every** start, which is why the records are rewritten now (the rewrite is tested on stand-in files built from kudzu's source; a real run on CentOS 3, 4 and 5 is still to come, section 10) |
| udev older than 098 (CentOS 5, SLES 10): knows `SYSFS{}`, not `ATTR{}` | CentOS 5.4: the naming rule lost its condition and renamed `lo` to `eth0` | no naming rule is written; in an existing `70-persistent-net.rules` or `30-net_persistent_names.rules` the old MAC is replaced by the new one instead of emptying the file. The record says "not written: udev older than 098" |
| no udev at all (kernel 2.4: CentOS 3) | CentOS 3.9: nothing of the network step ran, `ifcfg-eth0` kept the source's `HWADDR`, and `ifup` refused the card ("has different MAC address than expected") | the MAC is replaced in the `ifcfg` files without a naming rule, also under `/etc/sysconfig/networking/` |
| `mkinitrd` of Red Hat / CentOS 4 with the root on LVM | CentOS 4.8: the ramdisk rebuilt in the adaptation left out the LVM step and the new VM ended in a kernel panic | a kernel before 2.6.18 with the IDE driver built in keeps its ramdisk (the new VM's disk is IDE there, which such a kernel finds by itself). Where a ramdisk is rebuilt, the one it replaces is kept as `<name>.before-hcimig`, and a rebuilt ramdisk that lost a step the old one had (`vgscan`, `vgchange`, `raidautorun`, `mdadm`, `cryptsetup`, `mkrootdev`) is thrown away and the old one put back |
| boot program that does not know `UUID=` (CentOS 3 and 4) | not run yet | section 3.4 |
| no VirtIO serial driver in any kernel (CentOS 3, 4, 5.4) | CentOS 5.4: the tools were scheduled, could not install, and the manager waited for them | the tools are not placed; the record says "not scheduled: no VirtIO serial driver in this system's kernels" |

CentOS 3.9 and 4.8 run from an IDE disk on the new VM (`hda`); CentOS 5.4 started from a VirtIO disk
(release 69).

**RHEL/CentOS 5 and 6: the card's link at the first start after the tools.** A system with `virtio_net`
gets VirtIO cards at the cutover (section 3.5), so this change no longer happens there; the rest of this
paragraph is about a system whose cards are e1000. After the platform's tools
are installed, HCI changes the VM's network card from e1000 to VirtIO at the next start. At that one start
the card's link came 8.1 to 8.5 s after the system's network service asked for it (lab, CentOS 6.6, five
runs, 2026-12-05); the service waits 5 s, then gives up for good ("Determining IP information for eth0...
failed; no link present"), and the VM had no address until `ifup eth0` or a restart. Later starts have the
link at once. From release 71 the adaptation adds `LINKDELAY=30` to the files of cards that get their address
by DHCP (`/etc/sysconfig/network-scripts/ifcfg-*`; the service's own setting, the wait ends when the link is
there). Run by hand on the lab with that line in place: the VM got its address by itself. The adaptation
writing the line itself is proven on CentOS 5.4 (release 71: the two lines at the end of `ifcfg-eth0`, the
record line, the first start not slowed) and on CentOS 6.6 (release 71: the same two lines, the file's mode,
owner and SELinux label unchanged, link 6.6 s late at the start with the changed card, address by itself). A
card with a fixed address, a bonding master and a bridge are not changed: there the setting is a plain sleep
at every start. A fixed address does not need it (run on CentOS 6.6: the link came 7.2 s late, the address
and the route were set before it and worked as soon as it was there; the system's check for an address
already in use runs without a link at that one start and so finds nothing). The other way, also run on the lab: a VM made with a VirtIO card from the start
(job setting `nic_model=virtio`, API) has no card change and no late link; it needs `virtio_net` in the
guest's kernel, which Red Hat 6 has.

## 4. Windows: what the adaptation changes

The adaptation finds the Windows system volume (a volume with `Windows\System32\config`), mounts it with
the in-kernel `ntfs3` driver and, when that refuses or mounts it read-only ("the volume was not closed
cleanly"), with `ntfs-3g` and the option `remove_hiberfile`. That option **deletes the hibernation file**
of a Windows that was hibernated or not shut down cleanly; the record names the driver used
(`finalize.mount`, line `mount driver`). It then edits the offline registry and copies files. Only the
system volume is adapted.

### 4.1 Steps and changes

| Step id | What it does | Where |
|---|---|---|
| `finalize.mount` | mounts the system volume read-write | |
| `finalize.registry` | sets the inbox disk drivers that exist in this Windows (`atapi`, `intelide`, `pciide`, `msahci`, `storahci`, and `viostor`, `vioscsi` if present) to start at boot (`Start` = 0) and removes their `StartOverride` keys; on Windows XP/2003 also adds the IDE controllers to the critical device database | `HKLM\SYSTEM\<current control set>\Services\...` |
| `finalize.registry` (line `registry virtio`) | gives Windows the VirtIO disk driver (section 4.2) | `System32\drivers\viostor.sys`, `%SystemRoot%\Drivers\hcimig-virtio\`, the `viostor` service, the driver database (Windows 8 and later) or the critical device database (older), `DevicePath` in `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion` |
| `finalize.tools` (line `tools state`) | places the HCI tools installer (section 5) | `%SystemRoot%\Temp\hcimig-vmtools\` |
| `finalize.network` | reads the fixed IPv4 settings and, when the card is certain, places a script that sets them again at the first start (section 4.4) | `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd` |
| (part of `finalize.registry`) | one one-time service for the first start, placed when the tools or the network settings need it: network first, then the tools | `%SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd`, the service `hcimig-vmtools` |
| `finalize.agent-cleanup` | removes the copy of the hcimig agent | only the paths the agent reported, only on the system volume |
| `finalize.unmount` | unmounts and waits until the `ntfs-3g` process has written everything | |
| `finalize.uefi` | UEFI: copies `EFI\Microsoft\Boot\bootmgfw.efi` to `EFI\BOOT\BOOTX64.EFI` if that is missing | EFI system partition |

Before the registry is changed, the SYSTEM hive is copied to
`Windows\System32\config\SYSTEM.hcimig-bak`. If the change fails, the original is put back. The copy is
**not removed** after a successful change: it stays in the migrated system. You may delete it once the
VM runs well.

The computer name, the domain membership, the SID, users, services, the time settings and the page
file are not changed. The network settings in the registry are only read; they are set again on the new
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
3. **Otherwise** (Windows XP / Server 2003: no `pnputil`, and the platform's drivers are not installed
   unattended there; no tools image; no package for this version): `RESULT virtio_net=no (<why>; the
   network cards stay e1000)`, and the cutover gives the cards e1000, which Windows has a driver for.

Case 2 is built and tested with stand-in registry hives only: that Windows takes `netkvm` this way at its
first start, unattended, is still to be proven on the lab (Windows Server 2008 R2 to 2025).

### 4.3 Which Windows systems

| | State |
|---|---|
| Windows Server read from VMware (vCenter 6.7) without an agent, BIOS | **proven** on the lab: started on HCI from IDE, and from VirtIO with the driver from `Win10/amd64`; HCI tools came up by themselves |
| Windows Server 2003 R2 SP2, 32-bit (Microsoft's evaluation disk image, sent as an image file) | **run** on the lab (2026-12-05): started from a VirtIO disk with the driver from `viostor\Wnet\x86`, ran its own first-start set-up, reached the desktop, got its address by DHCP on the e1000 card. The platform's tools are left to a person there (section 5.2). A second run (release 69) started from VirtIO again, and one with the disk on IDE. What was looked into afterwards, over the guest's own Telnet server: (1) "At least one service or driver failed during system startup" comes from the driver of the *Virtual Machine Additions* this image carries (it was made for Microsoft Virtual PC): the message is gone with that driver switched off and back with it on. hcimig's own `pciide` entry shows as "never started" there, which is not a failure. (2) **A restart or shutdown that never finishes** (an empty grey screen until the VM is powered off from the platform): the cause was found on 2026-12-06. Sangfor HCI attaches a USB pointer device (a USB tablet, `USB\VID_0627&PID_0001`) to a VM for as long as the VM's web console is open, and while Windows Server 2003 drives that device it does not finish a restart or shutdown. Counted on two migrated VMs over the guest's own Telnet server: with the web console open, 8 of 8 hung (nobody signed in, an administrator signed in, the image's own HAL and the APIC HAL, USB selective suspend switched off); with it closed, 5 of 5 finished right afterwards on the same VM, as did two series of 25 on the other VM the same night; with the device disabled in Windows by hand, the restarts that followed finished. A restart that hangs does not go on when the console is closed afterwards. (On HCI a guest's restart ends the VM's process and starts a new one: the web console then loses its connection and the device is attached again only when the console is opened again. So only a restart counts here for which the device was seen attached just before, read on the HCI node.) The Virtual PC additions, the Shutdown Event Tracker and the Found New Hardware wizard were suspected first and are not the cause: the earlier counts looked that way because the console was open whenever someone was signed in at it. **From release 73 the adaptation disables that device** in a Windows older than Vista / Server 2008 (`ConfigFlags` bit 1, the value "Disable" in Device Manager sets; switch `usb_pointer_off=0`; undo: Device Manager, "Enable"); the web console's pointer then works as a PS/2 mouse. With an earlier release, with the switch off, or on a board where the platform names the device differently (then the first start disables it from the next start on): **close the web console of the VM before every restart or shutdown**. **Proven by a real migration on release 73 (2026-12-06):** the record names the step; at the first start Windows matched the attached device to the entry the adaptation had made (disabled, no driver loaded for it); and with the device attached each time (read on the HCI node just before), the restart at the end of Windows' own first-start set-up finished (the place where every earlier run hung), four more restarts finished in 56 to 83 s, two of them with an administrator signed in at the console, and a shutdown from inside had the VM off in 48 s. Not run: Windows XP, Server 2008 and later (Server 2022 restarts fine with the console open), and SCP's other board. (3) After a power-off from the platform, Windows Server 2003 asks at the next console sign-in why it was shut down (its own Shutdown Event Tracker). (4) At an administrator's sign-in the Found New Hardware wizard opened for three devices of the new VM that Windows 2003 has no driver for (HCI's communication device, a USB 3.0 controller, a configuration device). From release 72 the first start marks these three "do not ask again"; proven by two real migrations on 2026-12-06 (all three marked at the first start, the one-time service removed itself, no wizard asked anything; at a sign-in within a minute of the first start a "Found New Hardware" entry stood in the taskbar for under a minute while Windows installed the devices it has drivers for, and went away by itself). **Corrected in release 76 (2026-12-06):** two of those three have a driver in the platform's tools image, and a device is given its driver, not silenced. The USB 3.0 controller's driver had never been copied in; the communication device's had been, and Windows refused it unattended because it could not check its signature (`setupapi.log`: "blocked (server install) … a certificate chain could not be built to a trusted root authority"). Now both are copied and the three certificates the tools image carries are added (section 4.2); run by a real migration on release 76: at the first start Windows installed "Renesas Electronics USB 3.0 Host Controller" with its root hub and "FastIO Serial Driver" by itself, both services running, and only the configuration device, for which the image has a driver from Windows 7 on only, was marked "do not ask again"; no wizard at the administrator's sign-in. (5) This evaluation image runs Microsoft's own first-start set-up on the new VM: it stops at "This is an evaluation copy" and at a Date and Time dialog that someone has to close at the console, which is the image's doing and not a production case |
| Other Windows versions (2008 R2, 2012, desktop Windows), 64-bit 2003, Windows XP | built, tested with stand-in registry hives only |
| Windows read through the Windows agent (VSS) | the agent compiles; it has never run on Windows |
| UEFI Windows on HCI | not yet proven |

One Windows migration on the lab asked for a disk check afterwards ("Restart to repair drive errors").
The cause is not established (TASKS 2c).

### 4.4 Fixed IP settings (built, not yet proven on a real Windows)

Windows sees the new VM's network card (VirtIO, or e1000; section 4.2) as new hardware. It gives it a new adapter with DHCP, usually named
"Ethernet 2" or similar, while the old adapter, with the fixed settings, stays in the registry as a hidden
device. Without this step the engineer types address, mask, gateway and DNS again for every server.

**At cutover** (step `finalize.network`) the adaptation reads, for every interface in
`HKLM\SYSTEM\<control set>\Services\Tcpip\Parameters\Interfaces\{id}` with `EnableDHCP` = 0 and a real
address: `IPAddress` and `SubnetMask` (several pairs possible), `DefaultGateway` (several possible) and
`NameServer`, and the connection name from `Control\Network\{4D36E972-...}\{id}\Connection`. The record
lists each one ("network: fixed settings found: ..."). Then it decides which new card gets which
settings, **never by guessing**:

| Case | What happens |
|---|---|
| The source had an hcimig agent inside the running Windows, which reported the addresses of each card | each fixed configuration goes to the card that had its address, and the source's card N is the new VM's card N (as for Linux, section 3.5). A configuration that was on no card of the source (an adapter of earlier hardware) is named in the record and left alone |
| The new VM has one card and the system has one fixed configuration (the same settings on an old adapter and its successor count as one) | that configuration goes to the card |
| Anything else: several cards without addresses per card (VMware, Hyper-V, Nutanix, a machine started from the boot image, whose reported addresses are the image's own), one card and several different configurations, settings only on a team or virtual switch, no card | **nothing is changed**. The record has one WARN line per configuration: "network: NOT given back, type it on the console after the first start: "Ethernet0": address ..., gateway ..., DNS ..." |

**At the first start** the one-time service (section 5.2) first runs `hcimig-net.cmd`, before the tools
install. For each card it:

1. finds the adapter by its new MAC address with `getmac /v /fo csv /nh`, waiting up to 10 minutes (every
   10 s) for Windows to install the card's driver;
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

Only adapters it was told about are touched, by MAC address, and nothing is changed on an interface that
used DHCP. It does not use `wmic` or PowerShell.

**Not restored, only named in the record** (one WARN line per card, "given back on ... except"): WINS
servers, a DNS suffix of the connection, a VLAN id set in the card's driver, and IPv6 DNS servers. IPv6 fixed addresses are not looked at. Settings on an adapter that is not a
card (an LBFO team, a Hyper-V virtual switch, a VPN adapter) are named and never applied. The connection
name ("Ethernet0") is not given to the new adapter: the hidden old adapter still holds it.

**What the record and the page show**: the line `RESULT network=scheduled (Ethernet0: 192.0.2.10/24 gw
192.0.2.1 dns 192.0.2.53)`, `RESULT network=dhcp (nothing to restore)`, `RESULT network=not-restored
(<why>)` or `RESULT network=off (switched off in Settings)` (or `(switched off for this machine)`, or, in a test VM, `(a test VM is not given the source's addresses)`). The machine's page adds "fixed IP settings:
given back by themselves at the first start (...)" or "fixed IP settings NOT given back (...): type them
on the console", and the Activity log has "TYPE THE FIXED IP SETTINGS BY HAND" in the second case.

**Inside the VM** the script's own log is `%SystemRoot%\Temp\hcimig-net.log`, ending with
`network: RESULT set: N of N card(s) have their fixed settings` or `RESULT not all set: ...`.

**Open questions for the lab** (TASKS 26): whether `netsh` sets an address that the hidden old adapter
still holds without complaint (Windows' own dialog warns about it; `netsh` is not known to), whether
`getmac` lists the new adapter (VirtIO once `netkvm` is installed, or e1000) at the first start, and the whole on Windows Server 2008 R2 to 2025.

## 5. HCI guest tools (vmTools): automatic install on and off

The switch is in **Settings**: "Install the HCI tools (vmTools) in migrated systems". It is on by
default and applies to every cutover started after it is changed. (Through the API a job can also turn
it off for itself with the parameter `guest_tools=off`.)

### 5.1 Linux

| | Switched on (default) | Switched off |
|---|---|---|
| At the start of Cut over | the manager loads HCI's tools image into the new VM (`tools.load`) | the tools image is not loaded |
| Placed in the system | `/var/lib/hcimig-tools/` (`install.sh`, `VMOptimizationToolsLinux.tar.gz`, the busybox files, the `.deb` when the system has dpkg, `run-once.sh`), and either the unit `/etc/systemd/system/hcimig-vmtools.service` (enabled), or, without systemd, two marked lines in `/etc/rc.d/rc.local`, `/etc/rc.local` or `/etc/init.d/after.local` | nothing; the record says "guest tools: not asked for (switched off in Settings)" |
| Not placed when | the tools are already installed (`SangforVMSTool` service exists), no tools image with a Linux installer, no systemd and an `rc.local` that is not executable, no systemd and no known `rc.local`, or none of the system's kernels has the VirtIO serial driver the tools talk through (`virtio_console`: missing in RHEL/CentOS 3, 4 and early 5) | |
| At the first start | after `multi-user.target`, `run-once.sh` runs `install.sh -scmtinstall` without a terminal, beside the start of the system (which does not wait for it) and with no time limit: how long it takes depends on the system. When the installer has ended well, the unit (or the `rc.local` lines) and the copies are removed. When it has not (it failed, or the system was switched off in the middle), it is tried again at the next start, three starts at most; after that the copies stay for a run by hand | nothing |
| Removes itself | always: the unit or the lines go before the installer runs, so it never runs twice. `/var/lib/hcimig-tools` is deleted when the installer ends with status 0; after a failure it stays so you can run `./install.sh` there by hand | |
| Its own log | `/var/log/hcimig-vmtools.log` | |
| The manager reports | on the machine's page "guest tools: installing at the first start", then "running", "NOT running, install them from the platform's console" (after 20 minutes) or "not known (the platform could not be asked)"; step `tools.running` | nothing; HCI shows vmTools as not installed |
| Lab (Ubuntu 22.04) | "guest tools: running" 3 min 33 s after the new VM's start; nobody signed in | |

### 5.2 Windows

| | Switched on (default) | Switched off |
|---|---|---|
| At the start of Cut over | the manager loads HCI's tools image (`tools.load`) | **the same**: the image is loaded for the VirtIO disk driver |
| VirtIO disk driver and driver packages | injected from the image (section 4.2) | **the same** |
| Placed in the system | `%SystemRoot%\Temp\hcimig-vmtools\` (the whole tools image except the Linux packages), the script `%SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd`, and the service `hcimig-vmtools` ("hcimig: first start after the migration (network settings, platform guest tools), once": automatic start, LocalSystem account, no sign-in needed) | no tools copy; the record says "guest tools: not asked for (switched off in Settings)". The script and the service are still placed when fixed IP settings are to be given back (section 4.4), with the network part only |
| Not placed when | no tools image with `VMOptimizationTools.exe`, or Windows older than Vista / Server 2008 (XP, Server 2003): there the installer asks for a restart in the middle and cannot be watched (no PowerShell to report with), so the record says "not scheduled: Windows older than Vista / Server 2008; install the platform's tools by hand". On the lab's Server 2003 the unattended install failed five times, and run by hand the installer froze the console's keyboard and mouse until Windows was restarted from the platform: install the tools there in a maintenance window. There is no "already installed" check on Windows: Sangfor's service `sftoolservice` is also left by an install that did not work (TASKS, Proven), so it is only noted in the record | |
| At the first start | first the fixed network settings, if any (section 4.4); then, when the agent left stores of the source's shadow copies unread, those files are deleted once Windows lists no shadow copy (they hold zeros; log `%SystemRoot%\Temp\hcimig-vss.log`; switch `drop_dead_shadow_storage`; docs/changes.md); then, on a VM with more than one disk whose Windows had another new-disk policy (SAN policy) than "online", that policy, which was "online" for this first start so that the data disks came up by themselves, is put back to what the source had (log `%SystemRoot%\Temp\hcimig-disks.log` with the list of disks; switch `fix_disks_online`; docs/changes.md); then the script waits 60 s for Windows to finish starting, installs the driver of HCI's communication device (`pnputil` with `%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf`; the form of the command follows the Windows version, and when Windows does not take the driver here, as seen on Windows 7, the installer brings its own), then runs `VMOptimizationTools.exe /quiet`. When the installer leaves `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` (its sign of failure), it waits 60 s and tries again, at most 5 times. If Windows restarts before the installer started, the next start repeats this (at most 5 starts); that includes a wait Windows cut short when it went down for its own restart for the new disk device (the wait ends with an error, a second way to wait fails too, and the log says "the wait before the installer was cut short": before 2026-12-10 the script took such a wait for a finished one and the next start wrongly ended with "Windows restarted while the installer ran", seen once on the lab). If Windows restarted while the installer ran, it is not started again | nothing |
| Removes itself | the service is disabled and deleted at every ending, and last the script's folder `%SystemRoot%\Temp\hcimig-firstboot`. Windows' System log gets one Error 7009 from the Service Control Manager for `hcimig-vmtools` for each start the service saw ("A timeout was reached ... while waiting for the ... service to connect"): the service is a script, which does its work and does not answer Windows as a service program does. Usually there are two, because Windows restarts itself once for the new disk device right after the first start (System event 1074, "Operating System: Upgrade (Planned)"); the first-start logs then have their first lines twice. It is expected (seen on the lab, Windows Server 2022). After `RESULT installed` the copy `%SystemRoot%\Temp\hcimig-vmtools` (about the size of the tools image) is deleted too, unless a Windows `Run`/`RunOnce` entry points into it; after a failure it **stays**, for a run by hand | |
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

### 5.4 When the page says "NOT running"

1. Read the installer's log inside the VM: Linux `/var/log/hcimig-vmtools.log`, Windows
   `%SystemRoot%\Temp\hcimig-vmtools.log` (and `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` if it
   exists).
2. Install the tools from HCI's console: "Install Now" on the VM's console page loads the tools image;
   run the installer from the CD inside the system. On Linux, if `/var/lib/hcimig-tools` is still there,
   you can also run `cd /var/lib/hcimig-tools; ./install.sh`.
3. With the tools running, HCI offers "Support VirtIO" for a Windows VM that is still on IDE.

## 6. What hcimig does not do

So that nobody assumes it:

- It does not uninstall VMware Tools, open-vm-tools, Hyper-V integration services or any other software.
- It does not change IP addresses, gateways, DNS servers or host names. On Linux it only replaces an old
  MAC address written in network files. On Windows it only sets the system's own fixed IPv4 settings
  again on the new card, when that card is certain (section 4.4); it does not restore IPv6 addresses,
  WINS, DNS suffixes, NIC teams or VLAN ids set inside Windows, and does not rename the new
  adapter to the old connection name.
- It does not touch application configuration, databases, users, services, scheduled tasks or firewall
  rules.
- It does not change Windows activation or any licence, and does not check them.
- It does not grow partitions or file systems on a larger disk.
- It does not reinstall the boot loader and does not create UEFI boot entries (only the fallback loader).
- It does not copy what the source writes after the final copy has read it.
- It does not delete the source, and does not shut it down unless asked.
- It does not move network cards to different networks: all cards are on the destination's network.
- It does not keep the source's disk controller or network card model.
- It does not open encrypted volumes (BitLocker, LUKS): see section 11.

## 7. What stays on the source side, and how to remove it

| Where | What stays | How it goes |
|---|---|---|
| Source with the hcimig agent (Linux, Windows) | the agent program, its log spool | removed by the agent itself after cutover, before the source is shut down ("Remove the agent from the source after cutover", on by default); if the source is not reporting, the "Clean up" section of the machine's page shows the command to run on it (`hcimig agent --uninstall ...`) |
| The new VM | the copy of the agent that came with the disks | removed during the adaptation (`finalize.agent-cleanup`), same setting |
| VMware VM | a temporary snapshot per copy of a running VM | removed after each copy; one left by an interrupted copy is removed at the next copy (`source.snapshot-remove`) |
| VMware VM | changed-block tracking, switched on by the manager unless "Let VMware record which disk areas change" is off in Settings | **stays on**. Switch it off in vSphere if it is not wanted |
| VMware site | the collector VM `hcimig-collector-...` and its ISO in `[datastore] hcimig/` | stays while other machines use it; **Remove** on the vCenter/ESXi connection deletes the VM, the ISO and the empty `hcimig` folder |
| Hyper-V VM | a temporary checkpoint per copy | removed after each copy |
| Hyper-V host | `hcimig.exe` host agent, its startup task `hcimig-hyperv-host`, its identity file `hyperv-host.json` and its log spools | **Remove** on the host under Add a machine › Hyper-V VM; without the manager, `hyperv-host --uninstall` on the host (`docs/changes.md`) |
| Nutanix VM | a snapshot and a temporary volume group per copy (read over iSCSI), or temporary disk images when iSCSI cannot be reached | removed after each copy |
| Running VM on Sangfor SCP (run on SCP 6.12.0 only) | a temporary snapshot per copy; while a copy runs the VM shows as "Backing up"; changed-block tracking switched on in the VM | snapshot and lock removed after each copy; tracking stays on (switch it off in SCP if nothing else uses it) |
| Source VM on HCI (untested) | the hcimig image in its CD drive, CD first in its boot order, powered on | put back when the migration is finished or deleted: powered off (only if hcimig started it), CD drive and boot order as before. The image file stays on the datastore |
| Physical machine started from the boot image | nothing installed; it runs the image from memory | shut it down, or choose "Shut it down" under "The source machine at cutover" |
| HCI destination datastore | the hcimig boot image file | stays (new VMs start from it) |

hcimig does nothing to the source itself unless you choose it: the source is a production machine. "The
source machine at cutover" has three choices, in the set-up form and again in the cutover dialog (and
`hcimig ctl create --source-after keep|disconnect|shutdown`, `hcimig ctl source-after`):

- **Leave it as it is** (the default). Nothing is done to the source. It keeps running, on the network:
  take it off the network or shut it down yourself before the new VM is used. If the new VM is started as
  well, the cutover dialog warns that two machines with one name and one address will be on the network.
- **Take it off the network.** The source keeps running; only its network cards are disabled, and where
  they are connected is not changed, so nobody has to remember that to go back.
  A VMware VM: "Connected" and "Connect at power on" are switched off on every network card; each card
  stays on its port group with its MAC address. To go back, tick both again.
  A Hyper-V VM: Hyper-V has no such setting, so each network adapter is disconnected from its virtual
  switch; which switch (and VLAN) each was on is first written into the VM's notes in Hyper-V and into
  the job's record. To go back, connect each adapter to the same switch.
  A Windows machine with the agent: its network adapters are disabled in Windows 10 seconds after it is
  asked; no address or setting is changed, and they stay disabled after a restart. To go back, enable
  them at the machine's own screen (it cannot be reached over the network).
  A Linux machine with the agent: its network cards are set down 10 seconds after it is asked; no
  configuration file is changed. Where NetworkManager runs, its networking is switched off too, which
  stays across a restart (`nmcli networking on` to go back); without NetworkManager **the cards come back
  when the machine restarts**, and the record says so in capitals.
  Not offered for a Nutanix VM (disconnect its cards in Prism) or a machine started from the boot image
  (it is not running its own system). Built and tested against simulations; not yet run on real platforms.
- **Shut it down.** A machine with the agent shuts down 10 seconds after it is asked (a Linux without systemd, or with one
too old for a 10-second timer, after 1 minute); a VMware VM gets a guest
shutdown through VMware Tools, and is powered off if that fails within 10 minutes; a Hyper-V VM is shut down
through Hyper-V (`Stop-VM`: the guest's own shutdown through its integration services). **A VMware or Hyper-V VM
is shut down before the final copy**, not after it: the final copy then reads the disks of a VM that is off, so nothing it
wrote is missed (in the order of earlier releases the VM ran on for about a minute after the final copy had
read it). If the cutover then does not happen, hcimig starts the VM again and the record says so; the job
setting `shutdown_order=after` (API) keeps the old order. For Hyper-V this order ran on the lab (2026-12-10, a Windows
Server 2022 guest: in the old order three rounds of a writer, 63 seconds, were on the old VM only); for VMware it is
tested on fakes only so far. A Nutanix VM is asked to shut down through Prism and is powered off if it still
runs after 10 minutes (built, never run against a real Prism).
On an HCI destination the new VM is switched to its own disk first; the source is told to shut down
or to go off the network only when that worked, and the new VM is started when that is done: for a VMware, Hyper-V or
Nutanix VM as soon as its platform says so (after 90 seconds at most; the job's record then tells you
to check the source), for a machine with the agent when the delay it reported for its shutdown has
passed (10 seconds; the agent says so once hcimig is removed from the machine, and the manager waits
for that word while the removal runs, 5 minutes at most; an agent older than this takes 30 s on Windows
and 1 minute on Linux, and the manager waits that long for it). If the switch fails, the source keeps running and the console says so. If the source
could not be shut down, the record says "THE SOURCE COULD NOT BE SHUT DOWN": shut it down by hand. If it
could not be taken off the network, the record says "THE SOURCE COULD NOT BE TAKEN OFF THE NETWORK":
disconnect it by hand. An agent installed before this choice existed does not know the order to disable
its cards and says nothing; the record then tells you to check that the source is off the network.

## 8. Options that change the result

| Option (as the console shows it) | Default | Effect after the migration |
|---|---|---|
| Hold writes on the source during the final copy | on | Linux with the agent: file systems frozen during the final copy; VMware: quiesced snapshot. No effect on Windows, Hyper-V, Nutanix |
| Start the new VM after cutover | on | off: the VM is switched to its disk and left powered off; the guest tools are then not watched |
| The source machine at cutover | Leave it as it is | Leave it as it is: nothing is done to the source, and it must be taken off the network or shut down by hand before the new VM is used. Take it off the network: its network cards are disabled, it keeps running. Shut it down. See section 7 |
| Remove the agent from the source after cutover | on | off: the agent stays on the source and its copy stays in the new VM |
| Give the new VM the same MAC addresses (Advanced options) | off | on HCI the new VM gets the source's MACs at cutover, in its own edit after the switch to its disk (until then it has HCI's own); not yet tried on a real HCI; refused for an HCI source |
| Start the new VM from a VirtIO disk (Advanced options) | on | off: this machine's new VM stays on an IDE disk after the cutover (slower); a Windows system still gets the VirtIO driver |
| Settings: Install the HCI tools (vmTools) in migrated systems | on | section 5 |
| Settings: Give a migrated Windows its fixed IP settings back | on | section 4.4; off: the record says `RESULT network=off` and the settings are typed by hand |
| Settings: Let VMware record which disk areas change | on | changed-block tracking stays on on the VMware VM |
| Settings: Do not read areas of VMware disks that VMware calls unused | off | on: a shorter first copy; if VMware's list is wrong, those areas are empty in the new VM (a sample is read to catch that) |
| Settings: Copies at the same time from one host | automatic | nothing in the new VM; only how many machines of one host are copied at once |
| API or `hcimig ctl create --set KEY=VALUE` only: `firmware=uefi` or `firmware=bios` (a source that is a disk image file only: the new VM's firmware, where the file's partition table allows both), `disk_bus`, `nic_model`, `fix_linux=0`, `fix_windows=0`, `fix_names=0`, `fix_uefi=0`, `fix_linkdelay=0`, `fix_rebuild_ramdisk=1`, `fix_disks_online=0`, `guest_tools=off`, `restore_ip=off`, `drop_dead_shadow_storage=off`, `shutdown_order=after` | | another disk bus or card model; skip one part of the adaptation; always rebuild ramdisks; no tools for this job; no fixed IP settings for this job; the unread stores of a Windows source's shadow copies are not deleted at the first start; a VMware source is shut down after the cutover instead of before the final copy |
| Set-up form, More options: "Leave the copied system as it is" (any destination); API or `--set adapt=off` | off; on by itself when the destination reports that it is a physical machine and no RAID set was turned into a plain disk (`adapt=on` adapts it all the same) | nothing in this document's sections 2 to 4 is done to the copy: no driver, no ramdisk, no names, no network settings, no tools, no boot entry. Only hcimig's own agent is removed from the copy. Software RAID is copied as it is. See [hardware.md](hardware.md) |

## 9. Checklist after the first start of the new VM

1. On the machine's page: the state says the new VM boots from its own disk, "VirtIO disk" or "IDE
   disk". Read every WARN line of the adaptation ("finished with N warning(s)").
2. The source is off or disconnected (both must not be on the network, especially with the same MACs).
3. The new VM's console on HCI: the system reaches its login prompt or lock screen.
4. Network: the cards have the expected names (Linux `ip addr`) and addresses. Windows with a fixed
   address: if the page says "fixed IP settings: given back", check with `ipconfig /all` that the new
   adapter has them (and read `%SystemRoot%\Temp\hcimig-net.log` if not); if it says "NOT given back",
   type the settings the record lists. Move cards to the right networks in HCI if the source had several.
5. DHCP reservations, firewall rules and switch port security that use the old MAC: update them (unless
   the MAC was kept).
6. HCI tools: the page says "guest tools: running". If it says "NOT running", follow section 5.4.
7. Windows: uninstall VMware Tools (or the old platform's tools). Check activation. Check that no disk
   check is asked for; if it is, let it run and note it. Windows may show "You must restart your
   computer to apply these changes" to whoever signs in first (seen on Windows 7: the new hardware's
   drivers were installed); restart when it suits. Restore points and "previous versions" of the source
   do not come along (their storage is not copied, and Windows drops the shadow copies of a copied volume
   at its first start); the source keeps its own, and Windows makes new ones.
8. Linux: optionally remove open-vm-tools or Hyper-V daemons.
9. Applications: start and test them; check licences tied to hardware or MAC; check the time and NTP.
10. Disk space: grow partitions if the new disk is larger and you need it.
11. Clean up: on the machine's page, "Clean up" shows the agent removed from the source and its copy
    removed from the new VM. Windows: `%SystemRoot%\Temp\hcimig-vmtools` goes by itself after a good
    tools install; delete it if it is still there and the tools run. Once the VM runs well, delete
    `Windows\System32\config\SYSTEM.hcimig-bak`.
12. Only when you are satisfied: delete the source, and on VMware switch changed-block tracking off if
    the VM stays.

## 10. Proven on a real system, or built but not yet proven

Taken from the project's test record (lab: VMware vCenter 6.7 / ESXi 6.5 and HCI 6.12, 2026-12-02).

**Proven on a real system**

- Ubuntu 22.04 (LVM, BIOS) from VMware to HCI, fully automatic: copy, adaptation, switch to a VirtIO disk,
  start to the login prompt. Cutover of a powered-off VM: 67 s, later 36 s with the ramdisk kept because
  it already carried the drivers. "guest tools: running" 3 min 33 s after the first start, nobody signed
  in.
- Ubuntu 22.04 from HCI to HCI with the boot image on both sides: adaptation on a VirtIO disk with no
  warnings, started to the login prompt.
- Network card names kept after a source read from the boot image (netplan named `ens160`, the image saw
  `ens18`): the new VM got its address from DHCP.
- Windows Server from VMware to HCI: inbox disk drivers enabled, started on IDE (lock screen after about
  7 minutes); then VirtIO from the first start with `viostor` from `Win10/amd64` (lock screen after about 2
  minutes). Cutover 1 min 4 s for a powered-off VM. HCI tools reported 2 min 32 s after the first start,
  nobody signed in, no restart.
- HCI accepts VirtIO for a Windows guest type through its API, without vmTools in the guest.

**Built, tested locally, not yet proven**

- Linux families other than Debian and Ubuntu (dracut, mkinitrd, mkinitcpio, mkinitfs); SELinux enforcing.
- HCI tools on Linux without systemd (`rc.local`); on older Windows (2008 R2, 2012).
- The "NOT running" report after 20 minutes (never seen yet).
- UEFI guests end to end on HCI.
- Keeping the source's MAC addresses.
- Several network cards; `ifcfg`, NetworkManager, ifupdown, networkd guests; `by-id`/`by-path` names.
- VirtIO network cards after the cutover (section 3.5 and 4.2): the platform's change of the cards'
  model at the switch (HCI and SCP), Linux with `virtio_net`, Windows with `netkvm` installed at the
  first start, and the e1000 fallback on Windows Server 2003 and an old Linux.
- The HCI-as-a-source route (a powered-off VM, HCI only). (The Windows agent, Hyper-V and Nutanix have run on real systems since: see docs/reference.md, *Status*.)
- Whether HCI's tools CD is still attached to the new VM after cutover.
- Fixed IP settings of Windows given back at the first start (section 4.4): **built, tested with stand-in
  registry hives only; the Windows script has never run on Windows**.
- One one-time service for network and tools on Windows, and the removal of the tools copy after a good
  install: built, not yet run on Windows.

## 11. Encrypted disks (BitLocker, LUKS)

Nothing in this section has run on a real encrypted system. It is what the code does.

A volume that is encrypted on the disk is copied exactly as it is, still encrypted. The adaptation at
cutover cannot read inside it. It recognizes BitLocker and LUKS volumes by their first bytes and the
job's record names each one (step `detect`, fact `encrypted`, and a warning).

| Case | What happens at cutover | After the first start on HCI | What you do |
|---|---|---|---|
| **Windows system volume (C:) under BitLocker**, read through the platform (VMware, Hyper-V, Nutanix, HCI) | Nothing is adapted: no VirtIO disk driver, no storage drivers switched on in the registry, no HCI tools, the agent's copy is not removed. The disk stays on IDE. The cutover still completes and the VM is started. | Windows asks for the 48-digit recovery key when the key was kept by a TPM (the new VM does not have that TPM). An older Windows (2008 R2, 7) may also stop with "INACCESSIBLE_BOOT_DEVICE", because nothing switched its IDE driver on. | Before the final copy: `manage-bde -off C:` on the source and wait until `manage-bde -status` shows it fully decrypted. Suspending is not enough: the volume stays in the BitLocker format. Then copy again and cut over. Turn BitLocker on again on HCI afterwards. Keep the recovery key at hand in every case. |
| **Windows with the agent**, system volume under BitLocker | Not known. The agent reads NTFS volumes through a shadow copy, which Windows hands out decrypted, and the partition table from the disk. The copy on HCI may be unencrypted, or not usable. | Not known. | Do not rely on it. Turn BitLocker off first, as above. |
| **BitLocker only on a data volume**, C: not encrypted | Windows is adapted as usual. The data volume is named in the record. | The volume is unlocked the way it was on the source (password or recovery key). | Have its password or recovery key at hand. |
| **Linux with the root inside LUKS** | Nothing inside is adapted: no ramdisk check, no network names, no HCI tools. The disk stays on IDE. | The system asks for its passphrase as before. If its ramdisk has no driver for the new disk it does not find its root. | Before the migration, make the ramdisk generic on the source (dracut: `hostonly="no"`; Debian/Ubuntu: `MODULES=most`) and rebuild it. Fix network names and install the HCI tools by hand after the first start. |
| **LUKS only on a data volume** | The system is adapted as usual. The volume is named in the record. | Opened the way it was on the source. | Nothing. |

The warning is given twice: in the pre-check on the machine's page, as soon as the machine is added (every kind of source looks at the first bytes of each partition), and again in the job's record at the cutover.

When nothing could be adapted, the machine is not shown as plainly finished: its page says "Copied to HCI, but not adapted" with what to do, the list marks it "On HCI, not adapted", and the migration report puts it first under "Left to do". The same happens when no Linux or Windows system is recognized on the copied disks.

## 12. Software RAID and volume managers (md, LVM, dynamic disks, Storage Spaces)

Of this section only LVM has run on real systems (section 10). The rest is what the code does; it is
being tested on the lab and this section will say what was found.

hcimig copies whole disks, byte for byte, below every volume manager. A Linux md RAID set, an LVM volume
group, a Windows dynamic disk or a Storage Spaces pool arrives on the new VM as the same bytes on the same
number of disks, and the system's own volume manager puts it together there as it did on the source.
**Every disk that belongs to such a set must be in the migration.** Hardware RAID is not this case: the
system sees one disk, and that one disk is copied.

**The default for a Linux md RAID set read by the agent is different (run on the lab on 2026-12-06
with CentOS 6.6 and Rocky 9.6: data sets on RAID 1 and RAID 5, with LVM, with a partition table):** the set arrives as one plain disk with the same data, and its members are not copied,
because HCI's storage already keeps the copies. The set-up form shows the choice ("Turn software RAID
into plain disks") only for a machine that has such a set, ticked, with what each set becomes; untick it
to copy the sets as described in the rest of this section. Sets the system starts from (`/`, `/boot`),
Windows dynamic volumes, and every source not read by an agent in the running Linux are still copied as
they are. On the new VM the file system or LVM volume of such a set lies directly on a disk: `fstab`
entries by `/dev/mdN` or by the set's name (`/dev/md/NAME`) have become `UUID=`, the set's `ARRAY` line in `mdadm.conf` is commented out, and
`cat /proc/mdstat` no longer lists it. Later copies read what was written to the set since the copy before
(kernel 3.10 and later; on an older kernel every copy compares the whole disk, so plan the cutover window
by its size). What exactly is read and changed:
`docs/changes.md`, section 1.3a.

| Source read by | Linux md RAID / LVM | Windows dynamic disks (spanned, striped, mirrored, RAID-5), Storage Spaces |
|---|---|---|
| **Agentless** (VMware, Hyper-V, HCI/SCP, Nutanix): a snapshot of all the VM's disks | One point in time for all disks: consistent whatever is on them | The same |
| **Source boot image** (machine powered off) | Nothing writes: consistent | The same |
| **Agent in a running Linux** | The pre-check names every md RAID set with its level, its members and the disks they lie on, and says when a set is degraded or not started on the source now; a copy that leaves out one of a set's disks warns every time (built 2026-12-06, tested against a made-up `/sys` tree). The file systems are frozen for the cutover copy, also those on md and LVM. On kernel 3.10 and later, writes are recorded per physical disk, so md's and LVM's own writes are seen too. **On an older kernel (Red Hat / CentOS 6 and before) there is no write record**: every copy compares the whole disks, and the cutover copy does so while the file systems are frozen, so writes stand still for as long as that compare takes (lab, CentOS 6.6 with three md sets on 32 GiB: 76 s). Plan the cutover window by the time a copy takes, or use the boot image with the machine off. Proven on the lab on 2026-12-06 (CentOS 6.6: RAID 1 with a bitmap, RAID 5 under LVM, RAID 1 with 0.90 metadata, writers running): on the new VM every set was whole with no resync, a check found the halves and the parity equal, and no file was damaged | does not apply |
| **Agent in a running Windows** | does not apply | Every NTFS volume is read from its shadow copy, so the copy of each volume is from one point in time. For a volume made of several pieces (extended, spanned, mirrored, striped) the agent asks Windows where single bytes of each piece lie in the volume, checks a few hundred places per piece against the rule it found, and then compares data on the disk with the shadow copy at the places named; only then are the pieces read from the shadow copy (both halves of a mirror get the same data). Free space, page files and the shadow copy storage of such a volume are treated as on any other volume: not read, zeros on the new VM. **A RAID-5 volume, and any volume where one of these checks fails, is read while Windows runs**: the pre-check and every copy say so, with the volume, its disks and the reason. Its writes are recorded like all others, so the copies still converge, but the cutover copy of that volume is not from one point in time: stop what writes to it before the cutover, or use the boot image or an agentless source. **Run on the lab (2026-12-06, release 72, Windows Server 2022, three writers running on every volume):** a mirrored, a spanned, a striped and an extended volume arrived from one point in time: `chkdsk` found nothing on any of them, the static files had the same SHA-256, each volume's counter file ended at the same count with no torn line, the two halves of the mirror were equal byte for byte, and Windows put all of them together by itself at the first start. The RAID-5 volume, read while Windows ran as the pre-check had said, arrived damaged (index errors, a file mixed from three rounds of writing): take that warning at its word. What release 72 did badly: it read the free space of these volumes from the shadow copy, where a third to four fifths of the blocks differed from one shadow copy to the next with nothing written; the check of the write record took that for missed writes, and from the third copy on every copy and the cutover compared all disks (14 minutes for 106 GiB instead of a short final copy). Nothing was copied wrongly. From release 73 free space is not read on these volumes either (tested against made-up layouts; the lab rerun is under way). **A mirrored system volume** (C: mirrored onto a second dynamic disk) was run the same day: copied, adapted through the mirror, and Windows started by itself on the new VM with `chkdsk C:` clean; Windows resynchronised the mirror at that first start. On release 72 the write record did not start at all on such a machine (its self-test file lies on the mirrored volume, which it refused), so every copy compared all disks; from the release after 73 the self-test asks Windows where the file lies on the disks (built, not yet run on the lab). |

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
are not touched by the adaptation, whatever their layout. (Run on the lab on 2026-12-06 with real dynamic disks: with data volumes only, the adaptation put
the five volumes of three disks together, recorded it and changed nothing on them; with a *mirrored
system volume* as well, it found Windows through the mirror, made its changes there, and the new VM
started Windows by itself with a clean `chkdsk C:`. Windows resynchronises a mirror at the first
start of the new VM (the lab's 40 GiB C: took most of an hour): the machine works meanwhile, with
one copy of the data until that ends.)

**After the first start.** The redundancy of a software RAID has no purpose on HCI, whose storage is
already redundant. For the sets hcimig turned into plain disks (above) that is done; a set that was
copied as it is keeps working, and removing it (one disk instead of a mirror) is then a change for
the system's administrator to plan.
