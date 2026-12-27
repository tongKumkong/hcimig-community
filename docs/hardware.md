# Physical servers: what the boot image covers

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

The boot image (`hcimig-boot.iso`) starts VMs and physical servers. A physical server is started
from it as a **source** (its disks are read while its own system is off) or as a **destination** (a
copy is written to its disks: a server that takes a system over, or the server a system is migrated
back to). This page says which hardware the image has drivers and firmware for, how that is
checked, what was run and what was not, how to start a server from it, and how a migration leaves
the copied system as it is on such a destination. Thai: [hardware.th.md](hardware.th.md).

## 1. What the image carries, and how to start a server from it

The image is Ubuntu's 64-bit kernel with all its storage and wired network drivers (sound, graphics,
wireless, Bluetooth and InfiniBand drivers are left out). The build fails when one of the drivers
below, or anything it depends on, is not in the image (`bootimg/hardware/check.sh`).

| | Drivers the build checks |
|---|---|
| Disks and controllers | SATA and NVMe (`ahci`, `ata_piix`, `nvme`, Intel VMD `vmd`); Broadcom/LSI MegaRAID and SAS HBAs (`megaraid_sas`, `mpt3sas`, `mpi3mr`, `mptsas`, `mptspi`, `megaraid_mbox`); HPE Smart Array (`hpsa`, `smartpqi`); Adaptec/Microchip (`aacraid`, `smartpqi`, `aic7xxx`, `pm80xx`); Areca (`arcmsr`); Intel C600 SAS (`isci`); Marvell (`mvsas`); 3ware (`3w_9xxx`, `3w_sas`); Fibre Channel HBAs (`qla2xxx`, `lpfc`); USB sticks and virtual media (`usb_storage`, `uas`) |
| Network cards | Intel (`e1000`, `e1000e`, `igb`, `igc`, `ixgbe`, `i40e`, `ice`, and the virtual functions `igbvf`, `ixgbevf`, `iavf`); Broadcom (`tg3`, `bnx2`, `bnx2x`, `bnxt_en`); Mellanox/NVIDIA (`mlx4_en`, `mlx5_core`); QLogic/Marvell (`qede`, `qlcnic`); Emulex (`be2net`); Cisco VIC (`enic`); Solarflare (`sfc`); Netronome (`nfp`); Chelsio (`cxgb4`); Realtek (`r8169`); Aquantia (`atlantic`) |
| Virtual hardware | VirtIO, VMware (`vmw_pvscsi`, `vmxnet3`), Hyper-V (`hv_storvsc`, `hv_netvsc`), Xen |
| On top | `bonding`, `8021q` (VLAN), `dm_multipath`, md RAID 1/5/6/10, LVM; USB keyboards and a remote console's virtual keyboard (`xhci_pci`, `ehci_pci`, `uhci_hcd`, `ohci_pci`, `usbhid`) |

**An NVMe disk behind Intel RST is not visible.** Many office PCs are delivered with "RAID" or "Intel RST"
set in the BIOS. The BIOS then hides the NVMe disk behind the SATA controller, and Linux has no driver for
that. The boot image says so: on its console, and as a line of the machine's checks when another disk could be
read. To migrate such a PC, start its own Windows and copy it with the agent. Do not switch the BIOS to AHCI for
the copy: its Windows does not start any more after that (0x7B). Where the PC is the *destination* and nothing on
it is kept, AHCI is the right setting; the copied Windows has the drivers for it.

**Firmware.** Some cards do nothing, or only part of what they can, without a file their driver
loads: no link on a Broadcom NetXtreme II (`bnx2`, `bnx2x`) or a QLogic FastLinQ (`qed`/`qede`),
"safe mode" on an Intel E810 (`ice`), no start for some QLogic Fibre Channel adapters (`qla2xxx`).
The image carries the files that its storage and network drivers name, and only those: 136 files
for 34 drivers, about 10 MB, taken from Ubuntu's own firmware packages while the image is built
(`bootimg/hardware/pick-firmware.sh`). The list is in the image at
`/usr/share/hcimig/hardware-firmware.txt`. The build fails when a file is missing for `bnx2`,
`bnx2x`, `tg3`, `qed`, `ice`, `qla2xxx`, `cxgb4`, `r8169` or `nfp`.

**The firmware is a pack of its own and is loaded only where it is needed.** It is one file on the
medium (`boot/hardware.img`, 9 MB), not part of the system that every start loads into memory:

- on a **physical machine** (its processor does not say that a hypervisor runs it) the start loads
  it by itself and says so: "this is a physical machine: loading the firmware ...";
- on a **VM** it is not loaded, so a VM needs no more memory than before;
- the boot menu's entry **"PHYSICAL SERVER: start with the hardware firmware loaded"** loads it in
  any case (a machine that is not recognized as physical, a VM with a physical card passed
  through); `hcimig.hardware=0` on the kernel command line never loads it;
- when it cannot be loaded (too little memory, a damaged copy) the start goes on without it and
  says so;
- for network boot give `hardware.img` as a second initrd after `initrd.img`.

The drivers themselves are in the system as they always were; a driver is loaded into the kernel
only when its device is there.

- The firmware is loaded into the card's memory for the time the image runs. Nothing is written to
  a card's flash; no firmware is updated; no RAID controller setting is read or changed.
- Left out on purpose: graphics, wireless and Bluetooth firmware (several hundred MB, and the image
  runs from memory), and the firmware of network *switch* chips (Mellanox Spectrum).
- Named by a driver but not shipped by Ubuntu, so not in the image: `aic94xx` (Adaptec 94xx SAS
  sequencer), `wd719x`, `qt2025` and one `tn40xx` PHY file (Tehuti 10G with those PHYs), the
  Renesas uPD72020x USB 3 controller's loader. A new gap of this kind fails the build until it is
  looked at.
- The disk and RAID controller drivers of servers (`megaraid_sas`, `mpt3sas`, `mpi3mr`, `hpsa`,
  `smartpqi`, `aacraid`, `ahci`, `nvme`, `lpfc`) need no firmware file; neither do `e1000e`, `igb`,
  `ixgbe`, `i40e`, `mlx5_core`, `bnxt_en`.

**The machine.** A 64-bit processor and 1.1 GB of memory or more. UEFI or BIOS. The stick or
virtual disk the machine is started from (label `HCIMIG`) is left out: it is not among the disks a
source copies, and not among the disks a destination writes to. **Secure Boot must
be off** while the image runs: its boot loader is not signed. A hardware RAID controller presents
its logical drives as disks; hcimig copies those, not the physical drives behind them.

**Disks on USB.** A disk in a USB case or on a USB adapter is usually somebody's backup, so hcimig leaves it
alone until you choose it. On a source it is listed under "Disks to copy", marked "on USB", and is copied only
when you tick it; the machine's checks name the folders that Windows or Samba shares from it. On a new machine
nothing is written to it unless you choose it on that machine's own screen (key **7**; it holds until the
machine is restarted). When nothing else in a source looks as if the machine could start from it, the first
disk on USB that does is taken for the machine's own.

**An older machine** (a 32-bit processor, or less memory) cannot start the image. Disconnect the disk of a
newer PC, put the old machine's disk in or connect it through a USB adapter, and start that PC from the image:
hcimig then finds the old machine's name and system. (With the PC's own disk still connected it finds those of
the PC: tick the old disk under "Disks to copy", untick the other one, and name the new VM yourself.) Or make a
raw image of the disk and send it from any computer
that reaches the manager: run the command of **Linux** or **Windows** there with `--image old.raw` put
before `--manager`, and leave its window open until the cutover. The machine is called like the file in
hcimig (`web01.raw`: web01), or like its folder when the file is only called `disk0.raw` or the like; `--name`
gives it another name. A running Windows XP or Server 2003
can make the image itself with Microsoft's Disk2vhd. A VHD file is made raw with
`qemu-img convert -f vpc -O raw old.vhd old.raw` (`-f vhdx`, `-f vmdk` or `-f qcow2` for those); hcimig
refuses it as it is, because the file would be copied and not the disk in it.

**A PC or notebook under BitLocker** can ask for its 48-digit recovery key when Windows starts on it again
after the image ran: its TPM hands the key out only to a machine that starts as before, with Secure Boot on
and the same start order. With "device encryption" often nobody knows that there is a key. Before you start
the image, in that Windows as administrator:

1. `manage-bde -status C:` says whether C: is encrypted. If it is, `manage-bde -protectors -get C:` shows the
   recovery key: have it at hand.
2. In PowerShell: `Suspend-BitLocker -MountPoint C: -RebootCount 0` (Windows 7:
   `manage-bde -protectors -disable C:`).

After the copy switch Secure Boot on again, start Windows and run `Resume-BitLocker -MountPoint C:` (Windows 7:
`manage-bde -protectors -enable C:`). Until then whoever has the disk can read it. The agent inside the running
Windows needs none of this.

**On-board RAID is not one of these** (Intel RST and VROC, HPE S100i, Dell S140 and others). The set exists
only in the server's firmware and in a driver of the installed system, and the image sees each member as a
disk of its own. The image recognises the marks of the known kinds and the machine's checks say it before
the first copy. Do not copy such a server from the image: copy a running Windows with the agent, which sees
the set as one disk. Of a mirror every disk holds the whole system, so one of them can be chosen under
"Disks to copy".

The same checks say when no system was recognised because the image has no driver for its file system
(ReiserFS, ZFS, UFS and a few more).

### Starting a server from the image

| The server is | Start it from |
|---|---|
| a **source** | `hcimig-source.iso` from the web console: Add a machine > **Powered-off machine**. It starts as SOURCE, reports to the manager by itself and only reads the disks |
| a **destination** | the image of its migration: set the migration up with the destination **Manual: I create the VM**, then on the migration's page **Download the boot image for this new VM** (made for that one migration; one server can be started from it, as often as needed) |

Both carry the manager's address and a code. No DHCP on the server's network, a tagged VLAN or a
bond: for a source put that into the image before you download it; on a destination set it on its
console (key **2**; section 5). The release's plain
`hcimig-boot.iso` (in `hcimig-other-files.zip`) carries no manager and starts as DESTINATION: choose
the role in its boot menu and set the manager on its console (key **3**, address and secret from
Add a machine).

- **Virtual media** of the server's remote console (iDRAC, iLO, XClarity, a BMC): attach the ISO as
  a virtual CD and start from it.
- **USB stick:** write the ISO to the stick byte for byte (`dd if=hcimig-source.iso of=/dev/sdX
  bs=4M`, or a writing tool's "DD image" mode); it starts from a stick under BIOS and UEFI. A PC's
  boot menu often shows the stick twice, with "UEFI" and without: either will do. The new VM gets
  the one (BIOS or UEFI) that the system on the PC's disks starts with. Where the disks do not show it
  (they can be started both ways, or nothing on them says so), it gets the one that the stick was started
  with, and the check before starting names what to look at: the boot mode in the PC's setup.
- **Network boot (PXE, iPXE):** the folder `network-boot/` of `hcimig-other-files.zip` has `vmlinuz`,
  `initrd.img` and `hardware.img`. Load `vmlinuz` with `initrd.img` and, on a physical server,
  `hardware.img` as a second initrd: on this path nothing loads it by itself. Give the kernel what
  the boot menu gives it: `console=tty0 console=ttyS0,115200 systemd.gpt_auto=0 systemd.swap=0
  initramfs_options=size=200%` (without the last, kernel 7.0 makes the in-memory root too small for
  the system), the role (`hcimig.mode=source`; without it DESTINATION), and the settings an image
  would carry as `hcimig.<key>=<value>` (`hcimig.manager=`, `hcimig.enroll=`, `hcimig.ip=` ...),
  or set the manager on the console (key **3**). The whole system is loaded at once, as by the
  boot menu's "compatibility start".

### Shorter outage for a physical machine: copy it twice

A machine that is started from the image is off for as long as its copy takes. Where that is too long,
for example over a slow line, do it on two evenings:

1. Start the machine from the image, set it up and let the first copy end. Do not cut over.
2. Start the machine from its own disk again. It works as before; in the console it is offline.
3. On the evening of the move start it from the image again. hcimig knows it by its network cards and
   its disks and goes on with the same migration, also from another place: you can carry it to the site of
   the new platform, where the last copy goes over the local network. Press **Copy changes now**, then cut over.

The second copy reads all disks and sends only what changed since the first. The outage of that evening
is about the time to read the disks once, not the time to send them.

The first copy is also what you have when an old server dies before that evening: the new VM can be started from
it (docs/operations.md, section 8.4, "The source is gone").

### A VM on Proxmox VE or KVM

hcimig has no sign-in for these platforms, nor for Xen or a cloud. Take the first way that fits:

1. **Its system runs and takes the agent** (Linux with kernel 2.6.32 or newer, Windows 7 or Server 2008 R2 or
   newer): choose **Linux** or **Windows** and run the line inside the VM. Not on its host: there it would copy
   the host.
2. **The VM can be off while it is copied:** give it `hcimig-source.iso` as its CD and start it from that, as
   described above.
3. **Neither:** shut the VM down and send its disks from its host. Run the line of **Linux** there, with
   `--image` and the path of each disk put before `--manager`, and leave its window open until the cutover. The
   VM stays off. A raw file is taken, and so is a volume of LVM or ZFS (`/dev/pve/vm-100-disk-0`,
   `/dev/zvol/rpool/data/vm-100-disk-0`). On Proxmox VE `qm config 100` lists the disks and `pvesm path` says where
   each one is; on KVM `virsh domblklist NAME` does. A qcow2 file is made raw first
   (`qemu-img convert -O raw`). An LVM volume that is not there while the VM is off comes with
   `lvchange -ay VG/VOLUME`.

A container (LXC, Docker) has no disk and no kernel of its own and cannot be moved this way.

Way 3 was run with a volume on a Linux machine, not yet on a Proxmox host.

## 2. How this is checked, and what was not run

| Check | What it shows |
|---|---|
| The build (`bootimg/hardware/check.sh`) | every driver of the table above can be loaded in the image's kernel with all it depends on, and the firmware files are in the image |
| The emulator matrix (`bootimg/test/matrix.sh`, QEMU) | the image starts and sees its disk and its network card on: LSI MegaRAID SAS 1078 and 2108 (`megaraid_sas`), LSI SAS 1068 (`mptsas`), NVMe, AHCI; Intel 82576 (`igb`), 82574L (`e1000e`), `vmxnet3`; BIOS and UEFI; started from CD (IDE, SATA, VirtIO-SCSI) and from a USB stick as a server's virtual media presents it (xHCI, EHCI); with 1024 MB of memory. LSI SAS 1068: the kernel writes a warning of its own (`mptsas.c`) while the driver starts; the disk is there all the same. A disk in a USB case is left alone, with the older and with the faster protocol (UAS) of such cases |
| The lab | VMs on Sangfor HCI and VMware ESXi only |
| Network boot | not run |

**No physical server has been started from this image by the project.** HPE Smart Array, Broadcom
NetXtreme, QLogic, Mellanox, Emulex and Fibre Channel hardware have no model in the emulator: for
them the build's check is all there is. A first run on a kind of server is worth a report (section 3).

## 3. When a disk or a card is not found

Open the shell from the image's console menu (key **s**) and look:

```
lspci -nnk | grep -A3 -E 'RAID|SAS|SATA|Non-Volatile|Ethernet|Fibre'   # each device and its driver
dmesg | grep -i -E 'firmware|failed to load'                          # a file a driver asked for and did not get
lsblk -o NAME,SIZE,TYPE,TRAN,MODEL                                     # the disks the image sees
```

A device with no "Kernel driver in use" line has no driver in the image; a "firmware ... failed to
load" line names a missing file. Send both outputs with the server's model: a driver or file is then
added to the lists in `bootimg/hardware/`. Until then: use another port (an onboard Intel port needs
no firmware), or present the disks through a controller mode the image knows.

## 4. A physical destination: the copied system is left as it is

What hcimig adds to a copied system is for the platform's virtual hardware: VirtIO drivers, a
ramdisk that finds a VirtIO disk, names and settings for the new network cards, the platform's
tools, a boot entry. On a physical server, and for a system that goes back where it came from,
that is wrong or not wanted. So:

- **The default is to adapt.** Every destination is adapted unless one of the two lines below
  applies.
- **Hardware is left as it is by default:** a destination machine that reports itself as a physical
  machine (no hypervisor flag on its processor and no virtual platform named by its firmware; the
  record names its maker and model).
- **By choice, for any destination:** "Leave the copied system as it is" on the set-up form
  (Advanced options; off by default), or `adapt=off` with `hcimig ctl create --set adapt=off` or the API.
- **The other way:** `adapt=on` adapts the system also on a physical destination (as for a VM of
  the platform, without the platform's tools).

Left as it is means: no driver is added, no ramdisk rebuilt, no device or network name changed, no
network setting or tool placed, no boot entry written; software RAID is copied as it is. Still done:
the partition tables are re-read, a GPT's backup header is moved to the end of a larger disk, a
table made for sectors of 4096 bytes is written for a disk with 512, and hcimig's own agent is
removed from the copy when the source ran it and the migration does not keep it. The exact list is in [changes.md](changes.md), section 4.2a.

**BIOS or UEFI:** a system that is set up for one of them does not start with the other. When the destination
was started from the image with the other one, the machine's page says so before the first copy, with what to
set in the destination's setup.

One exception to "by itself": a migration that turned software RAID into plain disks is adapted
also on a physical machine, because the system has to be told about its disks. To send RAID to
hardware unchanged, choose "left as it is" (the sets are then copied as they are).

**Which disk goes where.** The source's disks, its boot disk first, go to the machine's disks in the
order of their places: the controller's place on the PCI bus, then the disk's place on the controller.
A disk on USB is one of them only when you chose it on the machine's screen (key **7**), and comes after the
SATA and SAS disks; NVMe disks come last. When one of them is too small for
the source disk in its position, both sides are taken by size, the largest first. The names `sda` and
`sdb` do not count: Linux can give them to other disks at every start. The log of each copy says which
disk went where ("disk 0 (sda, 100.0 GiB) -> /dev/sdb (100.0 GiB)"). Read that line before the cutover,
and start the server from the disk that got disk 0.

The copied system must have the drivers of the destination's disk controller and network card in
itself. It has them when it returns to the server or platform it ran on before. A system that came
from a VM and never ran on that server may not start there: hcimig does not add a physical
controller's driver to a system (see section 6).

On a VM that hcimig creates on the platform, a system left as it is gets IDE disks: the new VM is
given VirtIO disks only when the adaptation found the driver for them, and here nothing was looked
at. The exception is a source whose own disks are all VirtIO disks (its agent says so, for example a
Linux VM on KVM or HCI): that system runs on the VirtIO driver now, so the new VM's disks are VirtIO
too. A system whose ramdisk has no IDE driver does not start from IDE; adapt such a migration, or
change the VM's disk type by hand on the platform. A machine with more than three disks cannot be
left as it is on IDE at all (IDE shows a system three disks there, see
[after-migration.md](after-migration.md), section 3.3): that is refused at set-up. The platform's
tools image is not put into such a VM's CD drive either.

The network settings are the source's too. A system that ties them to the old card's hardware
address (udev rules or `HWADDR` on older Linux, a fixed address on a Windows adapter) comes up
without network on the new card; the migration's report says so under "Left to do".

Run on the test lab (CentOS 6.6 with three md RAID sets on four disks, to an HCI VM, left as it
is): the new VM's disks were VirtIO because the source's were; the system started by itself with
all four disks and the three sets complete, and a file-by-file comparison with the source found
nothing changed (fstab, mdadm.conf, the ramdisk, the boot loader's file, the network files, the
package list; only hcimig's own agent was gone). Its new card was `eth1`, down, because the copied
rule keeps `eth0` for the source's card. The same source with IDE chosen was refused at set-up.
**Not run:** the warning when only the cutover finds more than three disks on IDE, and any physical
destination.

## 5. A trunk port or a port-channel: VLAN tag and bond

A server's ports are often not plain access ports: the network the manager is on arrives as a
tagged VLAN, or two ports are one port-channel. The image can be told, on its console or in its
settings. Nothing of this is needed on a VM.

**On the console:** key **2** ("Address, VLAN, bond") asks, in this order:

1. *Bond these cards* (only when the machine has two cards or more): the names of the cards that
   become one (`bond0`), then the mode. **LACP** (802.3ad) when the switch ports are one
   port-channel; **active-backup** when they are two ordinary ports (nothing is needed on the
   switch, one port carries the traffic and the other takes over).
2. *VLAN tag* (1 to 4094, empty for none). When the switch announces itself (LLDP or CDP), the question
   shows the VLAN the switch names for the port, as a hint.
3. *IP address*. With a tag or a bond it may stay empty: the address is then asked by DHCP on that
   VLAN or bond. Gateway and DNS server as before.

The screen then shows the cards with where they went ("in bond0", "carries vlan20") and a row for
the bond and for the VLAN with its address. When LACP was chosen and the switch does not answer
it, the dialog says so and names active-backup. Key **1** ("Retry DHCP") takes all of it back:
plain DHCP on every card.

**In the image's settings** (for a machine nobody sits at): `vlan=20`, `bond=eno1,eno2`,
`bond_mode=lacp` or `backup`, beside `ip=`, `gw=`, `dns=`, `nic=`:

```
hcimig iso --base hcimig-boot.iso --out server7.iso mode=source manager=... enroll=@code.txt \
    bond=eno1,eno2 bond_mode=lacp vlan=20 ip=192.0.2.50/24 gw=192.0.2.1
```

The web console writes the same settings into the source image it gives for download: Add a machine >
**Powered-off machine**, "No DHCP, a tagged VLAN or a bond? Build it into the boot image" has the
address fields and, below them, VLAN tag, cards of the bond, bond mode and card. The manager refuses
a download with a value the image would not use (`GET /dl/site.iso?vlan=&bond=&bond_mode=&nic=`).

The same keys work on the kernel command line as `hcimig.vlan=20` and so on (the boot menu, key
`e`). A card name may be a pattern (`bond=en*`; one pattern is enough for a bond, one card's name
is not). With `vlan=` and no `nic=` and no bond, the tag
sits on the first card. A setting that cannot be used (a tag outside 1 to 4094, a bond of one
card) is not applied at all: the machine starts with DHCP on every card.

**What is kept:** a manager with a data disk keeps what was set on its console, tag and bond
included. A source or a destination started from the image keeps nothing between starts: its
settings come from its image, or are typed again.

**How this was checked:** the files the image writes for each case (`scripts/test-bootimg-net.sh`),
and in the emulator two starts (`bootimg/test/matrix.sh`). `net-bond-vlan`: two cards as an
active-backup bond from the image's settings, the tag 20 on the bond and a fixed address on the
tag; the devices are made, the address sits on the VLAN and the bond has the address of its first
card (systemd would otherwise make one up, which a DHCP reservation or a switch's port security
does not know). `net-console-dialog`: the same through the console's dialog on a machine that
started with plain DHCP, then key 1, after which no bond or VLAN is left and the cards have their
DHCP addresses again. **Not run:** traffic through a real tagged port, and LACP against a real
switch. The emulator has neither.

## 6. Not covered

- **Adapting a system *for* a physical server** (putting the destination controller's driver into a
  Linux ramdisk, enabling an inbox Windows storage driver for it): not built. The system is adapted
  for the platform, or left as it is.
- **More than one VLAN or bond, a bridge, jumbo frames set from the console:** one bond, one tag
  and one address are what the console and the settings offer (section 5). Anything else is typed
  in the image's shell (`ip link`), or the copy uses a plain port for its time.
- **LSI SAS 1068 and its relatives (`mptsas`: Dell SAS 5/6, older HP and IBM HBAs):** found in the
  emulator (section 2), not yet seen on a real server. If such a controller shows no disks, send the
  outputs of section 3.
- **SAN multipath:** on a machine started from this image a LUN seen over several paths appears as
  several disks; the image does not put the paths together. Leave one path connected for the copy.
  The agent on the running system needs nothing of that: it reads the device that the system's own
  multipath service has made of the paths (`/dev/mapper/mpatha`), as one disk.
- **Secure Boot:** off for the time the image runs. A PC under BitLocker needs a step before that
  (section 1).
