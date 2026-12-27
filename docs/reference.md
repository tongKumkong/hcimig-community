# hcimig reference

> **hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.**

This is the detailed reference for an engineer: what has been proven on which system, how each way of
reading a source works, every step name of the trail, the collector, machines at other sites, the boot
image, consistency, removal, logs and security. What hcimig is: the [README](../README.md). The steps
of a first migration: [quick-start.md](quick-start.md). Running a large migration:
[operations.md](operations.md). The REST API: [api.md](api.md).

**Contents:** [Status](#status--read-this-first) · [Supported platforms](#supported-platforms) ·
[How it works](#how-it-works) · [Build](#build) · [The manager: details](#the-manager-details-beyond-the-quick-start) ·
[Command line and the trail](#command-line-and-the-trail) ·
[Checking a connection](#checking-a-connection) · [Without the manager](#without-the-manager) ·
[Hyper-V](#hyper-v) · [The collector](#vmware-site-on-a-slow-link-the-collector) ·
[Machines at other sites (WAN)](#machines-at-other-sites-wan) · [Consistency of the copy](#consistency-of-the-copy) ·
[The boot image](#the-boot-image) · [Several machines of one host](#several-machines-of-one-host) ·
[Planning the cutover](#planning-the-cutover-for-a-time) · [Application groups](#application-groups-one-service-cut-over-together) ·
[Migration report](#migration-report) ·
[Sangfor HCI as a source](#sangfor-hci-as-a-source) · [Guest adaptation](#what-the-guest-adaptation-does-final-pass-only) ·
[Removing hcimig](#removing-hcimig) · [Logs and troubleshooting](#logs-and-troubleshooting) ·
[Security](#security) · [Layout](#layout)

## Status — read this first

This table is the record of what has run on real systems and what is only built; where another page
and this table differ, the table is right. "Run on the lab" means the project's test lab (VMware ESXi
6.5 and vCenter 6.7, one Hyper-V host on Windows Server 2022, Sangfor HCI 6.12, Sangfor SCP 6.12); the
Nutanix runs were at one site. "Tested" without "on the lab" means unit tests, simulated platforms or
QEMU rehearsals. State of 2026-12-26.

| Part | State |
|---|---|
| Transfer engine (hash delta, resume, compression, rate limit, TLS + token auth) | Tested (unit tests + rehearsals) |
| Boot image (BIOS and UEFI, RAM-only, console menu with static IP / VLAN tag / bond / DHCP retry / LLDP) | Boots and receives under BIOS and UEFI in QEMU. LLDP display, a tagged port and LACP not yet seen against a real switch (`docs/hardware.md`) |
| Linux agent, including filesystem freeze with auto-thaw guard | Run inside live systems: Debian 12 (live pass from the raw disk, then a frozen final pass; the system thawed and the copy booted cleanly at the frozen point in time; killing the agent while frozen: the guard thawed the system), Rocky Linux 9.6 (UEFI, LVM, SELinux enforcing), CentOS 6.6 (no systemd; LVM and md RAID sets), and Ubuntu 16.04 to 26.04 and Red Hat Enterprise Linux 9.4 among others (the whole list is under *Supported platforms*). The final copy of a system that goes on writing shows its disks as they were at one moment: run on the lab under load on SUSE Linux Enterprise 15 (Btrfs), Red Hat Enterprise Linux 9.4, Oracle Linux 9.4 and Ubuntu 22.04. Not yet run with the agent: Debian 13, a RHEL-family 10 |
| Guest adaptation on Linux (initramfs, device names, NIC names, UEFI fallback loader) | Run on real guests that then started on HCI: Debian 12 (BIOS and UEFI), Ubuntu 16.04 to 26.04 (LTS releases), Red Hat Enterprise Linux 9.4, Oracle Linux 9.4, Rocky Linux 9.6 and AlmaLinux 9.9 (dracut), CentOS 7 and 6.6, CentOS 5.4, 4.8 and 3.9 (mkinitrd, kudzu), Fedora 45 and openSUSE Leap 16.0 on Btrfs (as cold copies, BIOS and UEFI). SUSE Linux Enterprise 12, 15 and 16.1 on Btrfs (agent). **Not yet run:** mkinitcpio (Arch), Secure Boot, unified kernel images / systemd-boot |
| Windows agent (VSS shadow copies, raw disk) | Run on the lab: Windows Server 2019 (UEFI), Windows Server 2022 (the whole path several times, write tracking under load), Windows Server 2008 R2 SP1, 2016 and 2025, Windows 7 SP1, Windows 8 and 8.1 Pro, Windows 10 22H2 and Windows 11 24H2, each migrated to HCI with the agent. A copy takes one shadow copy set of all volumes with the applications' VSS writers (a shadow copy per volume is what it falls back to), and a person can name services to stop for the final copy: **run on the lab** on a Windows Server 2022 domain controller with SQL Server Express under load (one set with Active Directory's and SQL Server's writers at every copy; SQL Server stopped before the final copy; every confirmed commit on the new VM). BitLocker volumes read this way arrive on HCI decrypted and the system is adapted (run on the lab). The copies go by the record of writes (ETW), without a compare of the whole disk before a cutover, unless a machine's setting asks for one. A source that goes off at the cutover has its network shut for everything but hcimig right before the final copy: run on the lab under load on Windows Server 2008 R2 and 2025 and Windows 11, no confirmed record lost. Also run: a Windows Server 2025 domain controller (replication both ways afterwards), and a file server with 1,022,846 files and 7,798 sets of permissions (contents, permissions, owners, times, streams and links the same). Not yet run with the agent: Server 2012, 2012 R2, a 32-bit agent. Windows older than 7 / 2008 R2 cannot run the agent and is migrated switched off (see *Build*) |
| Guest adaptation on Windows (inbox IDE/AHCI boot-start in the offline registry, VirtIO driver from HCI's tools image) | Run on the lab: Windows Server 2022 (BIOS), Windows Server 2019 (UEFI) and Windows 7 SP1 started on HCI from a VirtIO disk; **Windows Server 2003 R2 SP2 (32-bit)**, sent as a disk image file, started from a VirtIO disk with the driver put in offline (the platform's tools do not install by themselves on it). One early run asked for a disk check afterwards (cause not established) |
| VMware agentless source (snapshot, read over HTTPS, CBT for what changed between copies; as a list of unused areas only when switched on) | Run on the lab (ESXi 6.5, directly and through vCenter 6.7): sign in, list VMs, inventory, cold read of a powered-off VM, live read of a running VM from a temporary snapshot (interrupting the pass removed the snapshot); Ubuntu and Windows Server 2022 migrated whole and started on HCI; a running VM's later copies read only what changed-block tracking named (the compare of the whole disk before the cutover found nothing missed); a powered-off VM's unused areas skipped; the final copy of a VM shut down before it reads only what changed-block tracking names. **Not yet verified: quiesced snapshots.** ESXi 7 and later refuse a running VM's disks over HTTPS (seen on ESXi 8.0.3, HTTP 500): such disks are read over NFC (port 902). Run so far on a real ESXi 8.0.3: the read itself (a running VM's base disk frozen by a snapshot, opened read-only and read by offset); **not yet a whole migration that way**. A VM with a snapshot of its owner and a linked clone are read the same way, on fakes only so far, and not on ESXi before 6.7: a real ESXi 6.5.0 answered that its NFC service is too old for it |
| Manager, relay, schedule, one-click cutover, web console, `hcimig ctl` | Tested end to end with the manual destination |
| Collector at a VMware site (a small VM that reads the VMs there, see *VMware site on a slow link*) | Tested against a fake vSphere (vCenter and ESXi shapes) and with a real `hcimig collector` process enrolling with a local manager. Since then deployed through a real vCenter 6.7 (image upload, VM creation, start, enrolment) and used for full migrations. A collector updated itself to the manager's newer build on the lab and took its VMs back. **Not verified: distributed port groups, a collector restarted in the middle of a copy** |
| Destination driver for Sangfor HCI, direct (no SCP) | Run end to end against a real HCI 6.12.0 through the manager: sign in, list datastores/networks/ISOs, pre-check, upload of the boot image to the destination's datastore when the destination is saved, create the VM (boot disk first, CD-first boot order, VirtIO disk while it copies), start it from the ISO, then power off, empty the CD drive and switch to disk boot (VirtIO when the migrated system carries the driver, IDE otherwise). Run on the lab as well: UEFI VMs (they stay UEFI through the cutover), several disks (up to five), the source's MAC addresses kept (`--keep-mac`, a Linux VM), a virtual TPM 2.0 on the new VM when the machine's setting asks for one. VirtIO network cards (while copying, and after the cutover when the system has the driver) are built and not yet recorded as proven on their own |
| Hyper-V agentless source (`hcimig hyperv-host` on the host, checkpoint, pure-Go VHDX/VHD reader) | **Tested on one real host** (Windows Server 2022 with the Hyper-V role, nested on the lab; VM configuration version 10.0). Run there: generation 1 and generation 2 Linux guests (Debian 12, AlmaLinux 9.9) and two running Windows Server 2022 guests under steady writes, generation 2 (UEFI, Secure Boot, two SCSI disks) and generation 1 (BIOS, one IDE disk), migrated whole: application-consistent checkpoints, every copy after the first read only what Hyper-V reported as written (on each disk, across a restart of the guest), the compare of every block before each cutover found nothing missed, cutovers of 1 to 2 min, the new VMs started on VirtIO disks with every checksum equal. A source with "shut down" chosen is shut down before the final copy (the new VM held its last write; a cutover stopped on purpose started it again); "disconnect" before the final copy; a Windows Server 2022 domain controller with SQL Server Express under load, cut over with the source shut down first (a cutover held before the start keeps such a source off, and is not let go on when the source was started by hand). The host agent as a service: install, restart of the host, a killed service, removal, and updating itself when the manager is updated. A copy paused or stopped part way goes on at the next copy from its kept reference point; a reference point removed by hand makes the next copy compare the whole disk and say why; reference points left over from earlier copies or jobs are listed by the host check and removed by `hcimig ctl check <connection> --remove-left-over` (other products' points stay). **Not run:** a failover cluster or disks on shared storage, another host version (the check on the host says "not tested with this Windows version" there), older Windows guests read this way, the host service stopped in the middle of a copy on a Windows guest. A `.vhd` disk whose change tracking id Hyper-V does not accept is compared whole at every copy. Open: a checkpoint merge that Hyper-V itself fails (seen once on a Linux guest). Also tested without Hyper-V: the VHDX/VHD reader byte for byte against images made by qemu-img, and the PowerShell answers through a fake host |
| Sangfor HCI as a source (*Add a machine → Sangfor HCI VM → HCI only*: the manager starts a powered-off VM from the boot image and puts it back afterwards) | **Run on the lab** on HCI 6.12 with Windows XP SP3, Vista SP2, Server 2003 R2 and Server 2008 VMs (one disk, BIOS): list, add, start, report in, migrate, put back (off, its own CD and boot order; it started from its own disk afterwards). Tested against a simulated HCI only: a failure half-way, a manager restart, the question before a Windows without HCI's tools is started and what is said about its disk afterwards. A VM can also be added by its ID. A running VM is refused: it must be shut down first (no clone or snapshot call is built) |
| Nutanix AHV agentless source | **Tested on one real cluster** (AOS 7.3.0.6: a running Windows Server 2022 VM, BIOS, one 200 GiB disk, migrated whole and read by a collector on the cluster). Built from Nutanix's published API (Prism Element; each copy takes a snapshot and reads each disk of it through a temporary volume group over iSCSI, else temporary disk images, all removed afterwards). By default (the machine's setting "Track changes with a protection domain" = Automatic; job param `nutanix_pd`: `auto`, `existing`, `off`) a VM that is in no protection domain gets one of hcimig's own, holding only it, and each copy reads a local snapshot of it so later copies read only the regions changed since the last one; the domain is removed when the job is done or deleted (see changes.md 3.3). Proven on that cluster: the first copy read only the 46 GiB that hold data, later copies took 50 to 74 s for what was written in between, and the compare of the whole disk before the cutover found nothing missed; so this record is trusted by default (no compare before the cutover; "checked" can still be chosen). Not yet run: a VM already in a protection domain (`existing`: stays "not proven", a compare comes before its cutover), several disks, disks in several storage containers, Linux guests, UEFI, shutting the source down or disconnecting its cards at the cutover |
| Machines at other sites (public listener, join codes, relay through one port, proxy, automatic retry) | Tested in one process with real sockets (a forwarder standing in for NAT, the link cut mid-pass and during the guest adaptation, an HTTP CONNECT proxy). **Run on the lab through a real address translation** (Sangfor SCP 6.12 tenant networks; the manager reachable from outside only at TCP 443 of a mapped outside address): a Windows agent source enrolled with a join code, a 40 GiB first copy through the relay with the path taken away twice mid-copy (each time the copy went on where it had stopped), cutover, the migrated Windows up; a Hyper-V host's service installed with a join code, a Linux VM (UEFI, two disks) copied through the relay and cut over; a new VM made by the manager through SCP in a network that cannot reach the manager's inside address, reporting in through the public port, cut over and handed to the tenant; a second tenant as a second customer, the first tenant's machines untouched; a collector at a VMware site joining through the public port with a one-time reader code. **Not run:** the internet itself (loss, delay, idle timeouts), a proxy device, a VMware site the manager cannot reach at all (the manager signs in to vCenter itself: not built), a running VMware VM across such a path (see *Machines at other sites*) |
| Sangfor SCP as a destination (a tenant, group, network and quota in SCP; the new VM is created on the pool's HCI and handed over to SCP at the cutover) | Run on a real SCP 6.12.0 on the lab: sign-in with keys, pools and what each needs, Linux and Windows VMs handed over into a tenant with a VPC subnet and fixed IP, and without a tenant. Not run yet: a classic (non-VPC) network, a second pool |
| Auto-install of Sangfor guest tools (vmTools) at the first start | Run on the lab, the tools reported by HCI two to four minutes after the first start with nobody signed in: Ubuntu 14.04 and 20.04 to 26.04, Debian 12, CentOS 6.6 (no systemd, through `rc.local`) and 7, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5 and 9.9, Oracle Linux 9.4, Anolis OS 8.9, openEuler 24.03, SUSE Linux Enterprise 11, 12, 15 and 16.1; Windows 7, 8, 8.1, 10 and 11, Windows Server 2008, 2008 R2, 2019, 2022 and 2025. Not on Windows XP and Server 2003 (their installer asks for a restart in the middle) and Vista (HCI's installer does not finish there): see [after-migration.md](after-migration.md) |
| The old platform's guest tools (VMware Tools, open-vm-tools) taken out of the new VM | Run on the lab: Linux, open-vm-tools removed on Red Hat Enterprise Linux 9.4 and Ubuntu 20.04, 22.04 and 26.04, VMware Tools (tar install) on CentOS 7 (kept, and said so, where the system's own packages depend on it: Ubuntu 16.04 and 18.04 server); Windows, VMware Tools 11.1.1 removed by itself at the first start of a Windows Server 2016. Linux: removed during the adaptation with the system's own package manager. Windows: uninstalled at the first start by VMware's own uninstaller, without a restart. On by default; Settings or `remove_old_tools=off` keeps them. The source is never changed. See [after-migration.md](after-migration.md), section 5.5 |
| Windows network settings (what was set by hand on the source's cards, set again on the new ones at the first start, when the card is certain) | Run on the lab: Windows Server 2022 with two cards, on e1000 and on VirtIO cards, got both fixed settings back at the first start by itself and reported it to the manager; Windows 7 with one card. The script for routes, IPv6, MTU, ticks, firewall rules and names, and the way cards are known without an agent, on Windows 10, Server 2025 and Server 2008 R2 with two cards each. Not yet run: Server 2012, Vista / Server 2008, XP / Server 2003 |
| Another address on the new VM than on its source (written into the copied system: the network files of Linux, Windows at its first start) | Tested on network files of many ages and on registry hives, in containers. No machine has been cut over to another address on the lab yet |
| Application groups (the machines of one service cut over as one order: sources off in reverse start order, no new VM started until every final copy is good, start by tier; a hold with "start the ones that are good" or "give up") | **Run on the lab** with a three-tier service (PostgreSQL, an application, nginx) on three Rocky Linux 9.6 machines with the agent and a client recording what was confirmed: the order, the start by tier, give up, try again and start the ones that are good; with writes kept paused until the sources are off (a group's default) no confirmed request was lost. Tested against the manager's test platforms as well (a manager restart in the middle, scope, 200 groups of 10 machines). Run again with three tiers on SUSE Linux Enterprise 16.1, Oracle Linux 9.4 and Ubuntu 24.04 under load: 5 min 22 s from the order to the last tier up, no confirmed record lost. Not yet run: machines read without an agent in a group, a manager restart in the middle, an SCP member. The waiting times are first values (`docs/operations.md` 6.1) |
| What hangs on a source and does not come along: devices on a cable, cards, licences bound to the old hardware, and the MAC addresses that a router or a FlexNet licence needs ([after-migration.md](after-migration.md), 13.6 and 13.9) | Tested on recorded lists: the USB devices of 7,546 and the PCI devices of 9,829 servers, PCs and laptops, the registry files of 26 Windows systems, the unit names of seven Linux distributions. On the servers every line was a licence key, a card reader, a token or a special card. What vSphere, Hyper-V and Nutanix say of a VM's devices: against simulated platforms. **Not run on the lab:** a real key, serial adapter or card on a source, one mapped to a new VM on HCI, a licence server or a router with its MAC addresses kept |
| Virtual TPM 2.0 on the new VM | Run on the lab: a new VM created with the machine's setting on gets a TPM 2.0 of its own, on HCI and through SCP 6.12 (SCP's record shows it; the switch to the VM's own disk keeps it). Reading whether the source has a TPM: run on Hyper-V; not yet on VMware, Nutanix, an HCI or SCP source, the agents or the boot image. A new VM given its TPM because the source has one: not yet run end to end |
| BitLocker | Run on the lab. Through the Windows agent the volumes arrive decrypted, the system is adapted, and the record says to turn BitLocker on again (accepted with a TPM protector on the new VM's TPM). Read through the platform or the boot image, the volumes arrive encrypted and the recovery screen at the first start is expected; suspended on the source before the final copy, the new VM started without a key and `Resume-BitLocker` was accepted. Locked and suspended volumes are told apart in the record. See [after-migration.md](after-migration.md), section 11 |
| Test start before cutover (a clone of the new VM started with its cards disconnected; nothing happens on the source) | Run on the lab on HCI: Rocky Linux 9.6 (UEFI) and the Windows Server 2003 image. Not yet: through SCP, a test network |

The **manual** destination works everywhere as a fallback: hcimig tells you which VM to create, you
create it and attach the ISO, and everything else is automatic. For a Windows system on a VirtIO disk
it also asks for the platform's guest tools image in a second CD drive: Windows gets its VirtIO disk
driver from it at cutover (without it the new VM starts only from an IDE disk).

Logins to HCI and vSphere are typed into the console (*Destinations → Add a Sangfor HCI* or *Add an SCP*, *Add a machine → VMware*).
The passwords are never returned by the API. On a manager with a data disk they are kept encrypted on
that disk by default, so copies continue after a restart (*Settings → What this manager keeps* turns
that off and erases them); without a data disk, or with that switch off, they are kept in memory only
and asked for again after a restart.

## Supported platforms

Every way of reading a source, and how far it has been proven. The same levels are in one table in the
code (`internal/platform/platform.go`): the console puts an **Untested** badge on a route marked untested
(none of the routes below is today), and the agent, the job's trail and the diagnostics bundle say so.
Parts of a route are marked on their own: reading only what was written since the last copy is
**trusted** by default (no compare of the whole disk before a cutover) for the Linux agent (block trace;
since 2026-12-21, after a site migration whose compare found nothing missed), the Windows agent (ETW;
since 2026-12-23, compared whole on Windows Server 2022 only), VMware, Hyper-V, Nutanix (with hcimig's protection domain), SCP and a machine
started from the boot image. For the Linux agent on a kernel before 3.10 it is **off** by default.

| Source route | Status |
|---|---|
| Linux agent (inside the guest; kernel 2.6.32 and newer) | Tested on Debian 12, Ubuntu 16.04, 18.04, 20.04, 22.04, 24.04 and 26.04, SUSE Linux Enterprise 12, 15 and 16.1, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 and 7, Oracle Linux 9.4 (UEFI, UEK), Anolis OS 8.9 and openEuler 24.03 LTS-SP2. Other distributions not yet run with the agent |
| Windows agent (inside the guest, VSS; Windows 7 / Server 2008 R2 and newer) | Tested on Windows Server 2008 R2, 2016, 2019, 2022 and 2025, Windows 7 SP1, Windows 8 and 8.1 Pro, Windows 10 Pro 22H2 (UEFI) and Windows 11 Pro 24H2 (UEFI, vTPM). Not yet run on 2012 or 2012 R2 (Server 2012 R2 is run as a disk image file, without the agent) |
| Cold boot ISO (SOURCE mode) or a disk image file, any operating system, **also those too old for the agent** | Tested in QEMU and on HCI: Ubuntu, CentOS 3.9, 4.8 and 5.4, Windows XP SP3, Vista SP2 and 10 from the ISO; Windows Server 2003 R2 SP2, Fedora 45 and openSUSE Leap 16.0 as image files. The machine is off for the whole copy |
| VMware agentless (manager reads vCenter/ESXi) | Tested against a real ESXi 6.5 and vCenter 6.7; finished copies of Ubuntu and Windows Server boot on HCI |
| VMware through a collector at the VMware site | Deployed through a real vCenter 6.7 and used for full migrations to HCI 6.12 |
| Hyper-V agentless (`hcimig hyperv-host` on the host) | Tested on one real host: Windows Server 2022, running Windows Server 2022 and Linux guests of generation 1 and 2. Not run: a failover cluster, other host versions (see *Status*) |
| Nutanix AHV agentless (sign in to Prism Element) | Tested on one real cluster: AOS 7.3, a running Windows Server 2022 VM |
| Sangfor HCI VM → HCI only, powered off (sign in to HCI; the manager starts the VM from the boot image) | Tested on the lab with HCI 6.12 only: Windows XP SP3, Vista SP2, Server 2003 R2 and Server 2008, one disk each, BIOS. Running VMs are refused |
| Sangfor HCI VM → HCI with SCP, running (sign in to SCP; SCP and HCI 6.11.3 or newer) | Tested on the lab with SCP 6.12.0 only: a running Rocky Linux 9, a running Windows Server 2019 and a running Ubuntu 26.04 with one disk each, a running SUSE Linux Enterprise 15 with two and Ubuntu 20.04 with three, nothing in the guest, never stopped for the copies. Not yet run with another SCP version, and tested only against a stand-in for SCP: the look at the datastores' free space, and the look for the platform's own backup before a cutover. Read through the platform's backup interface: a temporary snapshot per copy, changed-block tracking switched on in the VM and left on. VMs that SCP only manages on VMware are not read this way (add their vCenter). "Shut down" and "disconnect" before the final copy ran on the lab (SCP 6.12, a Rocky Linux 9 guest; a cutover stopped on purpose put the source back each time); the edit that disconnects the cards also wrote the disks' IO mode into the VM's settings (`docs/changes.md`) |

**What each record was tested with.** The console says it in one sentence per record (*Settings → Copying and
cutover → What later copies read*); this is what was run:

| Record | Run on real systems | Not yet |
|---|---|---|
| Windows agent, what was written (kernel disk trace, ETW) | Windows Server 2022, two whole migrations under load (large files made and deleted, shadow copies made and deleted, a growing page file, a defragmentation, a steady writer): every later copy read only what was written, and the compare of the whole disk before each cutover found nothing missed. A Server 2022 domain controller with SQL Server and two disks: 1 to 32 blocks missed on builds 140 to 142, none since build 143. Windows 7 SP1 (the one `NT Kernel Logger` session): nothing missed. Cutovers by the record, 2026-12-25: Server 2008 R2, Server 2025, Windows 11; on Server 2025 everything that clients had been confirmed was on the new VM. Trusted by default since 2026-12-23, because a compare of a 16 TB file server before its cutover cannot be done | A compare of the whole disk on Server 2012, 2016 and 2019 |
| Linux agent, what was written (the kernel's block trace) | Tests on real kernels 3.10, 4.18 and 6.8. A whole migration at a site (2026-12-21, Ubuntu 24.04, LVM, 150 GB, running): the compare of the whole disk before the cutover found nothing missed, and the final copy read 176 MiB. Cutovers by the record under load, 2026-12-25: Ubuntu 22.04 and 24.04, Rocky Linux 9.6, Red Hat Enterprise Linux 9.4, Oracle Linux 9.4, SUSE Linux Enterprise 15 and 16.1. An earlier run on Rocky Linux 9.6 counted 1 block of 20,480 as missed, probably written while the compare ran. Trusted by default since 2026-12-21 | |
| Linux agent on a kernel before 3.10, such as Red Hat 6 and SLES 11, what was written (perf events of the kernel) | None. In an emulator, 2026-12-25 and 26, on the kernels of Red Hat Enterprise Linux 6.7 to 6.10 (that of 6.10 also with 32 bits), SUSE Linux Enterprise 11 SP4 and Debian 6, and on 2.6.34, 3.0, 3.2 and 3.8: 13,312 writes to a disk, a partition, a linear and a striped volume, none missed; copies while programs wrote, equal to the source; more writes than the buffer held, noticed, and the next copy compared the whole disks; an agent killed again and again. On 6.7, 6.10 and SLES 11 SP4 with 8 CPUs whole migrations of a plain disk, LVM and a RAID 1, up to the cutover of the running machine. **Off by default**: until a person chooses Checked or Trusted, the agent records nothing there and every copy compares the whole disk. With the kernels of 6.0 to 6.6 nothing is recorded in any case ([operations.md](operations.md), 8.3) | Any real machine; SLES 11 SP2 and SP3 (SLES 11 before SP2 has no such events: every copy compares the whole disk); the kernels of Oracle (UEK) and Xen; hours of load |
| VMware, a VM that is on (changed-block tracking) | ESXi 6.5 through vCenter 6.7: Ubuntu and Windows Server 2022 with 3.3 GiB written between copies, each compared whole before its cutover, nothing missed | ESXi 7 and 8 |
| VMware, a VM that is off (256 places of each disk) | The same hosts; a cutover of 67 s | |
| Hyper-V (resilient change tracking, reference points) | One Windows Server 2022 host (VM version 10.0): Linux guests of generation 1 and 2, also across a merge that Hyper-V failed, and two running Windows Server 2022 guests under steady writes, on each disk and across a restart of the guest; the compare of the whole disk before each cutover found nothing missed | A failover cluster, another host version, disks of several VMs on shared storage. A disk whose id Hyper-V does not accept (seen on a `.vhd` file) is compared whole |
| Nutanix (changed regions between protection-domain snapshots) | One cluster (AOS 7.3.0.6, Prism Element, 2026-12-09): a running Windows Server 2022 VM with a 200 GiB disk; three copies read only what Prism named (50 to 74 s each), and the compare of the whole disk before the cutover found nothing missed | A VM that is in a protection domain already, disks in several storage containers, a Linux guest |
| SCP (changed-block tracking, checkpoints) | SCP 6.12.0: Rocky Linux 9 and Windows Server 2019, each compared whole before its cutover, nothing missed; later also Ubuntu 20.04 with three disks and SUSE Linux Enterprise 15 with two | Another SCP version |
| A machine started from the boot image (write counters and 256 places of each disk) | CentOS 3.9, 4.8 and 5.4 (more than five compares of the whole disks after such a copy, none found a difference); Windows XP and Windows 10 were cut over this way | |

For an important machine on an untested platform, use the agent inside the guest instead (it works on
any platform), and when something fails, please send the diagnostics file.

## How it works

```
 source                                   manager                        Sangfor HCI
 ┌──────────────────────┐   control    ┌──────────────┐   control   ┌──────────────────────┐
 │ hcimig agent         │◄────────────►│ web console  │◄───────────►│ new VM, started from │
 │  Linux / Windows     │              │ schedule     │             │ hcimig-boot.iso      │
 │  or VMware snapshot  │              │ relay        │             │  = hcimig receiver   │
 │  or boot ISO (cold)  │              └──────┬───────┘             │  writes the disks,   │
 └──────────┬───────────┘      only if direct │ is blocked          │  then adapts guest   │
            └──────────── disk blocks, TLS ───┴────────────────────►└──────────────────────┘
```

1. The source reports its inventory (CPU, memory, disks, NICs, BIOS/UEFI, which disk it boots from).
2. A VM with matching hardware is created on HCI and started from the boot image, with a **VirtIO disk**
   while it copies (many times faster than IDE) and **VirtIO network cards**. At cutover the disk is
   switched to VirtIO when the migrated system carries the VirtIO driver (Windows gets it from HCI's
   tools image during the adaptation), otherwise to IDE, which every operating system can start from;
   the cards stay VirtIO when the system carries the VirtIO network driver, otherwise they become e1000.
3. The receiver in the VM tells the sender the hash of every block it holds; the sender reads its own
   disk and sends only blocks that differ. When a change record names what was written, the sender asks for
   the hashes of those blocks and of the check blocks only, so the first written block is sent at once
   on a disk of any size (all hashes of a disk are 16 MiB for each TiB); it asks for the others when the
   record turns out to be wrong. A boot image from before 2026-12-24 always tells all of them. Where several
   disks can be compared whole at once, the sender asks for the hashes a piece at a time, a few seconds
   ahead of its own reading: the new VM does not read on through a disk whose turn is over for now.
   Of a block of which the record names only a little (places of 4 KiB, together less than half of it),
   only these places are read and sent: the rest is what the last good copy left there. A block that
   something else speaks of as well is compared whole: one that a copy which did not end wrote to, or that
   could not be read whole. Up to 16 blocks of each disk that went in parts are then read whole and
   compared; a difference proves the record wrong, as one in a check block does. A boot image from before
   2026-12-24 gets whole blocks. Zero blocks are not sent. On VMware, areas that VMware lists as never written can also be left unread, but only when that is switched on in Settings. Why it is off: on the lab (vCenter 6.7.0 build 8170161, 2026-12-02) the list of one powered-off Windows Server VM with a thin disk, whose change tracking had been switched on that day, called areas unused that held about 80 MB of data; the list of an Ubuntu VM on the same host was right. VMware itself has confirmed a case with the same effect: after a disk was made larger than 128 GB, the same query gave a wrong list ([The Register, 2014](https://www.theregister.com/software/2014/10/27/esxi-is-telling-fibs-to-backup-software/1246461); [VMware's own article](https://knowledge.broadcom.com/external/article/310751/querychangeddiskareas-api-returns-incorr.html) needs a sign-in). With the setting on, a sample of the skipped areas is read every time, and a list caught that way is not used again for that machine.
   The disks of a new VM that hcimig made itself are not read before the first copy: the receiver looks at
   the ends of each disk and at 256 places spread over it, and when they are all empty the copy begins at
   once. Every block that no copy has written is read once in the background, one at a time and only while
   nothing is being written as long as a copy runs, otherwise like any other read of the disks, with pauses
   when the storage answers more slowly than usual. A block that is not empty gets zeros and is read again.
   No final copy ends, no cutover touches the source and no test start is made before all of them were read.
   Blocks are compressed lightly at first. While sending is the slow part, a harder effort or no
   compression at all is tried for some seconds, and it stays only when more data gets through (no
   compression: a quarter more, because it uses about twice the network). The steps are debug lines of
   `disk.send`. The job's setting `no_compress` switches compression off for good, also on a job that
   exists already (`POST /api/jobs/{id}/settings`), from its next copy.
4. Repeat on a schedule. Each pass sends only what changed since the last one.
   Between two copies the new VM reads back, once, the blocks that copies wrote to its disks and compares
   them with the hashes it was sent (of a block that went in parts, these parts; at most 131,072 of them
   for each disk): one block at a time, a quarter of the time and 32 MiB a second at most,
   and less while the storage answers more slowly than usual. The source is not read for it, and no copy or
   cutover waits for it. A block that is not what was sent, or cannot be read, is said in the record (step
   `disk.write`), and the next copy compares it with the source and sends it again.
5. **Cutover**: for a source that names what it wrote, ordinary copies first while they make the final
   one clearly shorter (operations.md, section 6); then quiesce the source, final pass, adapt the guest, remove the agent from the
   source (unless kept), do to the source what you chose (nothing by default; or disable its network cards; or shut it down), boot the VM from its own disk. What the source
   writes after the final pass has read it does not reach the new VM.
   The disks of a final pass are open side by side, up to four, where the agent reads them itself and goes by
   the change record; together they are read no more at once than one disk is. Every other pass begins with one
   disk and finds out how many pay (`internal/transfer/sidepace.go`): one more is read on trial, up to four in
   all, and stays when clearly more comes with it and the source's own programs wait no longer for their disks.
   What they write is looked at for all disks of the machine together (`internal/transfer/sidewrite.go`).
   The disks of VMware, of Nutanix and in image files are read one after another (operations.md, "Several
   disks"). The new VM reads and writes four blocks at a time for each disk that is open, up to 64 MiB in all.

The **boot disk is always the first one** and lands on the VM's first disk slot, which is what HCI boots
from, whatever order the source numbered its disks in.

## Build

Only Docker is needed.

```sh
make            # agents and manager for Linux, Windows, macOS (+ legacy builds) into dist/
make iso        # dist/hcimig-boot.iso (about 190 MB), dist/hcimig-manager.iso, plus vmlinuz + initrd.img (+ hardware.img) for network boot
make test
make e2e SRC=/path/to/some-linux-disk.raw    # full rehearsal in QEMU, no HCI needed
```

`SECURE_BOOT=1 make iso` puts Ubuntu's signed boot loaders into the image, so that a UEFI machine starts it
with Secure Boot on. An image with these loaders has started in an emulator with Microsoft's keys, on no
server yet. Without it, as in the released image, Secure Boot must be off.

This table says where the **agent program** runs (the way to copy a machine while it stays in use). It
is not the list of systems that can be migrated: an older system is migrated too, without the agent.

| Agent program | Runs on |
|---|---|
| `hcimig-linux-amd64`, `-arm64` | Linux kernel 3.2 and newer (ARM: not as a machine to migrate, the new VM is x86) |
| `hcimig-linux-amd64-legacy`, `-386-legacy` | Linux kernel 2.6.32 and newer (RHEL/CentOS 6, Ubuntu 10.04, SLES 11 SP1) |
| `hcimig-windows-amd64.exe` | Windows 10/11, Server 2016 – 2025 (on ARM: not as a machine to migrate, the new VM is x86) |
| `hcimig-windows-amd64-legacy.exe`, `-386-legacy.exe` | Windows 7, Server 2008 R2, 2012, 2012 R2 |
| none: the system is too old for the agent | **Still migrated.** Windows XP, Server 2003, Vista, Server 2008; Linux older than 2.6.32 (RHEL/CentOS 5 and before, SLES 10). A VM on VMware, Hyper-V, Nutanix or SCP is copied while it runs, read through its platform. Any other machine is copied switched off: start it from the ISO and choose **SOURCE**, or send its disk image file. The copied system is adapted to the new platform like any other (drivers, network, start-up). Run on the lab this way: Windows Server 2003 R2 SP2 and CentOS 5.4 |

The difference is the downtime: with the agent, or read through its platform, the machine works during
the copy and stops only for the cutover; started from the ISO it is off for the whole copy
([copied twice](hardware.md#shorter-outage-for-a-physical-machine-copy-it-twice), for a shorter one).

## The manager: details beyond the quick start

The steps of a first migration (start the manager from `hcimig-manager.iso`, say where the new VMs go,
add a machine, copy, cut over) are in [quick-start.md](quick-start.md) ([Thai](quick-start.th.md)).
Sizing the manager VM for thousands of machines: [operations.md](operations.md). What is only here:

**The manager as a program** on a computer you already have (Linux, macOS or Windows), with the folder
of builds next to it:

```sh
./hcimig manager --advertise 10.0.0.5 --dist dist
#   To set up: open https://10.0.0.5:8443 and enter setup code 4827 1593
```

`--advertise` is the address or name by which machines call this manager. Without it they use the IP of its
first network card. A name from your DNS is the safest: it can be given at any time under *Settings → This manager*
or with `hcimig ctl network --name`, goes before `--advertise`, and connected machines change over to it
([operations.md](operations.md), section 10.4).

**Sign-in.** The setup code (8 digits) is shown only on the manager's own screen: the terminal that
started it, or the boot console of a manager booted from the ISO. With it you choose a password (at
least 10 characters); from then on the password alone is enough. Your organisation's certificate can
be installed under **Settings → Secure address**. Forgot the password, or lost its second factor
([operations.md](operations.md), section 4.4)? On the manager itself: key **8** on its boot console, or
`hcimig manager --reset-password` (same `--data`): both are cleared, every browser is signed out and a
new setup code is shown there. Scripts and `hcimig ctl` use the admin
token (`hcimig-data/admin-token`, key **7** on the boot console); the sign-in page also has a folded
*Use the admin token instead*.

**The boot image for VMs made by hand.** With an HCI or SCP destination the manager puts the boot image
on the datastore itself. For a VM you create yourself (the *manual* destination), download
`hcimig-site.iso` (*Destinations*) and start the VM from it. It carries the manager's address and
enrollment secret: treat it as a secret.

**Copies from one host.** VMs on the same ESXi host wait their turn ("Waiting for its turn") and start by
themselves; see [Several machines of one host](#several-machines-of-one-host). A cutover never waits.

**Times and speed.** By themselves copies give way to the programs of the source, to its storage and to the people on
a link to another site. Where that is not enough, a limit, full speed or times without copies can be set for all
copies, a source, a site, a destination, a wave or one machine (*Settings*, or `hcimig ctl times`), and a first copy
can start at a set time. Nothing has to be set; see [operations.md](operations.md), 8.6.

**Ports.** Sources and new VMs connect *out* to the manager on TCP 8443 (control). Disk data goes from
the source to the new VM on TCP 7443, or through the manager on 7443 when they cannot reach each other. When that breaks in the middle of a copy and stays away for about a minute, the copy goes on the other way (not with "Direct only").
Machines at other sites use one more port, see [Machines at other sites](#machines-at-other-sites-wan).
Reading a running VMware VM without an agent also needs TCP 902 from the manager (or the collector) to
the ESXi host: ESXi 7 and later serve a running VM's disks only over NFC, not over HTTPS. With 902 open,
other VMs are read straight from their host too where that is faster than through vCenter. A VMkernel
adapter tagged for backup traffic (vSphere Backup NFC) is used first when it can be reached.

**The install commands** under *Add a machine* are one line each and never need editing: they download
from `/dl/auto?os=…&arch=…&kernel=…` (or `&ver=…` on Windows), and the manager picks the build (old
kernels and Windows before 10 / Server 2016 get the legacy build; a build missing from `--dist` falls
back to the legacy build of the same architecture). The page asks first which system the machine runs, with three
cards that name the systems, and shows the command for the chosen one:

- **Current Linux**, **Current Windows**, **Current host** (Hyper-V): the command is short. For Linux whose curl can check the manager's key
  (`--pinnedpubkey`: RHEL 8, Ubuntu 16.04, Debian 9, SLES 15 and newer; where there is no curl, as on a
  standard Debian, `wget` fetches it under the same check), and 64-bit Windows 10 / Server
  2016 and newer (on the manager's network the file comes over plain HTTP and `Get-FileHash` decides
  whether it is run; for another site PowerShell checks the manager's certificate). It deletes the
  downloaded file (`hcimig-agent`) when it ends. On Linux its exit code is the agent's, so a script that
  sends the line to many servers sees where it failed. Run on a system it is not for, it says which card to choose;
- **Older Linux**, **Older Windows**, **Older host** (`linux_old`, `windows_old`, `hyperv_old` in the API): the command is long,
  as it works round what older systems cannot do: RHEL/CentOS 6 and 7, SLES 11 and 12, Ubuntu before 16.04, Debian
  before 9, Windows 7 to 8.1, Server 2008 R2 to 2012 R2, 32-bit Windows;
- **Very old Linux**, **Very old Windows**, **Very old host**: no command, as the program does not run there. The page
  leads to the ways without it: through the VM's platform, or with the machine started from the boot ISO.

In the one for older systems,
where the system's curl cannot speak TLS 1.2 (RHEL/CentOS 6 before 6.7) it fetches the program with
`wget`. A system whose own programs have no TLS 1.2 at all (Windows 7 and Server 2008 R2 without their
updates, an old Linux) fetches the same file over plain HTTP: the manager's port, and the public one, answer
a caller without TLS with `/dl/auto` and nothing else (anything else gets 400). On every way this command
runs the file only when its SHA-256 is one of this manager's builds. The agent itself brings its own TLS
1.2/1.3 and uses nothing of the system's: the join code and everything after the download go over it. If
the download is blocked either way, open *The command cannot fetch the program?* below the command: it has the
file to fetch with a browser elsewhere and the second half to run.
A Linux older than 2.6.32 (RHEL/CentOS 5 and before) cannot run the agent: the command says so before
it downloads anything, `/dl/auto` answers 404 with the same sentence, and such a machine is migrated
switched off, from the boot ISO ([after-migration.md](after-migration.md), section 3.8).

## Command line and the trail


`hcimig ctl` does everything the console does, prints JSON with `--json`, and has testable exit
codes (0 ok, 1 error, 3 timed out, 4 job failed).

```sh
export HCIMIG_MANAGER='https://10.0.0.5:8443#sha256=<fingerprint>'
hcimig ctl status                # how many machines stand where, and what waits for you
hcimig ctl create --source web01 --interval 30
hcimig ctl provision web01 && hcimig ctl wait web01 --state ready
hcimig ctl sync web01      && hcimig ctl wait web01 --state synced
hcimig ctl cutover web01 --yes && hcimig ctl wait web01 --state done
hcimig ctl stop web01            # stop the running copy, or take back what waits; the job is usable again (ready or synced)
```

`ctl status --json` is the whole state of the manager. At 20,000 machines that is 6 MB, and nobody else
gets an answer for about two seconds: a script that asks often takes `GET /api/summary` (the counts) or
`ctl machines --json` with a filter.

**Stopping a copy.** *Stop this copy* (machine page; *Cancel this cutover* while one is under way) or `hcimig ctl stop` ends the running pass
as *stopped by the operator*: not a failure, nothing is retried, pending automatic retries are
cancelled. The source gets `abort`: it closes its data connection and releases what it holds exactly as
at a normal end (VMware snapshot or Hyper-V checkpoint removed, filesystems thawed, shadow copies
released), reports, and keeps serving; the destination VM gets `drop` and closes the session (during
the cutover's last copy only when the source does not answer: it never drops during the adaptation). Blocks
already written stay, so the next copy sends only the rest. When the source does not confirm within
30 s, the manager closes the pass anyway (trail: `pass.stop`, *did not confirm*): the source still ends
that copy, and making or removing a shadow copy, snapshot or checkpoint can take minutes. A copy or a
cutover ordered before the source is free waits and starts by itself when it is (`copy.wait-source`,
`cutover.wait-source`; the same holds while the agent updates itself, and for a copy while the source is
still being brought back after a cutover that did not happen, or while nobody reads it because its hcimig was
ended or lost its connection). During a cutover the last copy can be stopped; once the guest adaptation has begun it cannot (the console says why). A
source whose read hangs is released by the agent itself 20 s after the stop. Where no copy runs, the same
order takes back what would start by itself: a cutover that waits before its first step, a copy that
waits its turn or for its source, collector or reader, an automatic retry, the first copy of a new VM
that has not reported in. The answer says what that was. A cutover planned for a time to come stays, and
is named (`plan web01 off` takes it back). A copy that the manager
or a person *paused* (rather than stopped) is said as paused on all three sides, and the next copy
goes on from where it was: on Hyper-V from the paused copy's kept reference point (see
[Hyper-V](#hyper-v)).

A vSphere connection (signed in on the console) can get a collector at its site:

```sh
hcimig ctl collector deploy vcenter.example.com     # recommended host, datastore, network; waits until it reports in
hcimig ctl collector deploy esxi01 --datastore datastore1 --network 'VM Network' --ip 10.0.20.9/24 --gw 10.0.20.1
hcimig ctl collector status vcenter.example.com
hcimig ctl collector remove vcenter.example.com --yes   # stops its readers, deletes its VM and its ISO file
hcimig ctl collector update vcenter.example.com --wait  # start it again from this manager's image once its copies end (--force: now)
```

When a job fails (`ctl wait` exits 4), diagnose it from the trail:

```sh
hcimig ctl job web01                       # state, detail, short log
hcimig ctl trail web01                     # every step from manager, source and new VM (info and above)
hcimig ctl trail web01 --level debug --step finalize    # the guest adaptation, line by line
hcimig ctl trail web01 --json              # one event per line, for a program to read
hcimig ctl trail web01 --follow            # keep printing new events
hcimig ctl bundle web01 -o web01.tar.gz    # everything, for a support ticket (start at steps.txt)
```

Read it like this: find the first event with `"ph":"fail"` (or `level` error) in the latest `pass`;
its `step` says what was being done, `err` the underlying error, `f` the details (offset, disk,
URL path, HCI vmid/UPID, ...), `role`/`node` where it ran. The events just before it, from any
component, usually say why. `/api/state` also gives `failed_step` for a failed job.

**Event fields** (JSON): `t` node clock (UTC), `rt` manager receive time (strictly increasing; the
trail is ordered by it and the API's `since=` uses it), `seq` per node stream, `node` name, `nid` node
id (`manager` for the manager), `role` manager | source | receiver | collector, `job`, `pass` (0 = before the
first copy), `step`, `ph` start | ok | fail | skip | progress (absent on plain lines), `level` debug |
info | warn | error, `msg`, `dur_ms` (on the end of a step), `err`, `f` fields.

**Step names** (stable; one `start` and one `ok`/`fail`/`skip` event each, some only the end):

| Step | Where | What |
|---|---|---|
| `enroll`, `inventory` | source, receiver | joining the manager; reading CPUs, memory, disks, NICs |
| `job.create`, `preflight` | manager | the job and its pre-checks |
| `provision.check`, `provision.create`, `provision.attach-iso`, `provision.power-on` | manager (HCI driver) | creating the VM on the destination |
| `provision.reimage` | manager (HCI driver) | restarting a new VM that runs an older build from the manager's current boot image |
| `test.clone` | manager (HCI driver) | test start: the platform makes a copy of the new VM as it is after the last copy; the source is not asked anything |
| `test.report-in` | manager | the test VM, started from the boot image, reported in and was told to adapt its own disks (it never takes a copy) |
| `test.adapt` | manager | the test VM's boot image adapted the copied system (its sub-steps are the `finalize.*` steps) |
| `test.start` | manager (HCI driver) | the test VM is switched to its own disk with every network card disconnected, and started |
| `test.end` | manager (HCI driver) | the test VM is powered off and removed (HCI: to its Recycle Bin) |
| `bind` | manager, receiver | the booted VM is matched to the job |
| `bind.address` | manager | the new VM was restarted and taken back with another address (`f.from`, `f.to`) |
| `bind.claimed` | manager | another machine claimed to be the new VM and was refused, or a person's choice about it (`f.choice`: `take`, `keep`, `recreate`) |
| `pass.start`, `pass.done` | manager | one copy pass (`f.final` for the cutover pass) |
| `source.open`, `source.snapshot`, `source.snapshot-remove`, `source.freeze`, `source.thaw`, `source.vss` | source | a consistent view of the source (image files, VMware snapshot, Linux freeze, Windows shadow copies) |
| `source.net-shut`, `source.net-open`, `source.net-stays`, `source.net-ends` | source | the network of a Windows machine with the agent, shut for everything but hcimig before the shadow copies of its final copy (only when it is to be shut down or taken off the network and its setting `net_shut` says so), or why it was not; opened again, with the reason; told to shut down, it stays shut until Windows is down, or (a warning) it opens when Windows ends hcimig, some seconds before the services |
| `source.turn` | source | a running Linux machine of an application group: its final copy has read the disks and waits with its moment until the tiers in front have theirs; it ends when the manager says that it is its turn |
| `source.moment` | source | the end of a running machine's final copy (Linux; of a Windows machine the volumes without a shadow copy, `of`): what was written while it was read is read again until the copy shows the machine at one moment. `f.moment`: `at`, `of`, `exact`, `span_ms` (how far parts of it are apart otherwise), `why`, `rounds`, `again_bytes`, `paused_ms`, `unwritten` (what stopped services had left in memory was not all written out in time) |
| `connect` | source, receiver | direct or relay, with `f.reason` when the relay was used and `f.direct_failures`. "nothing gets through to … any more: the copy goes on …": it changed over in the middle (`f.before`, `f.target`, `f.mode`; since 2026-12-27). "the new VM answers at … again: the copy goes on there, no longer through the manager relay": it looks for that before each try and every five minutes while it copies, but not in a final copy. Over the relay "connected" and "reconnected" are said when the new VM has answered. The final copy of a VM read through its platform connects while the platform opens the disks (since 2026-12-27) and says so after that; `f.handshake_ms` is how long it took |
| `disk.open` | source, receiver | disks mapped source → destination |
| `disk.send` | source | per disk: bytes compared/changed/on the wire, rates, read errors and their first offsets |
| `link` | source | only when the copy gave way to other traffic on the link to the new VM for ten seconds or more: once when that begins (`f.round_trip_ms`, `f.quiet_ms`: of the quiet link, `f.mb_per_s`, `f.best_mb_per_s`), and once at the end (`f.gave_way_s` of `f.of_s`) |
| `disk.hash`, `disk.write` | receiver | per disk: hashing the destination, writing it. `disk.hash`: `f.asked_blocks` of `f.blocks` were asked for by the source, `f.known_blocks` of them needed no reading. A disk of which the source asks a piece at a time has no such line; `f.hashed_blocks` of its `disk.write` says how many blocks were read for the answers. `disk.hash` with `f.not_empty`: a new disk was read through after its first copy began; so many blocks were not empty and got zeros |
| `relay` | manager | a relay session with bytes each way; `f.gave_way_s`: so long it gave way to other traffic on the link from the manager to the new VM |
| `finalize` and `finalize.newdisks`, `.partitions`, `.scan`, `.detect`, `.mount`, `.initramfs`, `.fstab`, `.grub`, `.nics`, `.registry`, `.agent-cleanup`, `.uefi`, `.unmount`, `.cleanup` | receiver | adapting the guest; facts found (distro, kernels, initramfs tool, boot loader, ESP, fstab before → after, each agent file removed) are events of the sub-step; `finalize.output` holds every raw line (debug) |
| `log.flush` | receiver | the log shipped to the manager before the final pass is reported (the VM's memory is lost when it switches to its disk) |
| `boot.switch-to-disk`, `power.dest-on`, `power.dest-net`, `power.source-off` | manager (HCI and SCP drivers), source | the switch-over; `power.dest-net`: the new VM's network cards disconnected for its start, or connected again |
| `power.source-wait`, `power.source-cut` | manager, source | a source VM that was told to shut down and is still on: that its system still works after ten minutes, and how it went off in the end (`f.cut`: its power was cut, why, and how long after it was told); a person's order to cut its power, and what became of it |
| `boot.ide-disks` | manager | a warning before the new VM starts: it ends on IDE disks with more disks than its system can see there (three on HCI); how many are hidden |
| `pass.stop` | manager, source, receiver | the operator stopped a copy: asked, confirmed (or not within 30 s), refused during the guest adaptation |
| `collector.upload`, `collector.create`, `collector.power-on`, `collector.enroll`, `collector.attach`, `collector.detach`, `collector.remove` | manager, collector | putting a collector at a VMware site (ISO copied to the datastore, VM created and started, the collector reporting in), handing it VMs, stopping its readers, deleting it |
| `collector.update`, `collector.update.upload`, `.remove`, `.create`, `.power-on`, `.enroll`, `.cleanup`, `.restore` | manager | updating a collector to the manager's build (see *VMware site on a slow link*): why it started, each step, putting the old collector back after a failed step |
| `cleanup.agent`, `cleanup.host-agent`, `cleanup.collector-iso` | source, Hyper-V host, manager | removing hcimig: the agent from a source (what was removed, not found or left, and the program's fate), the host agent from a Hyper-V host, a collector's ISO file and empty `hcimig` folder from the datastore (see *Removing hcimig*) |
| `api.hyperv`, `hyperv.read`, `source.refpoint`, `platform` | source | Hyper-V: one debug event per PowerShell call (operation, cmdlets, duration; never the script), disk read statistics, the reference point a copy goes by (or why it compares the whole disk); `platform`: written only for a source route that is labelled Untested (none today) |
| `wan.listener`, `wan.settings`, `wan.code`, `wan.node`, `wan.refuse`, `pass.retry`, `download` | manager | the public listener starting/stopping, settings changes, join codes created/used/revoked (never the code), remote nodes, refused connections and requests (address and reason), automatic retries, agent downloads (what was asked and served; at most one line per address and outcome a minute, the next one with the count of the others) |
| `check`, `check.<kind>.<id>` (e.g. `check.vsphere.priv-snapshot`, `check.hci-destination.datastores`), `check.boot-image`, `check.collector-reach`, `check.nfc-port` | manager, collector, Hyper-V host | the connection check (see *Checking a connection*): one step per check with its result and detail, a `check` event with the verdict; `check.boot-image` puts the boot image on a destination's datastore (with upload progress) |
| `api`, `api.hci`, `api.vsphere`, `vsphere.read`, `schedule`, `node.state`, `node.logs`, `connection`, `report`, `manager.start`, `log.spool`, `log.dropped` | manager, nodes | admin API access, platform API calls (method, path, status, duration, HCI message, UPID), aggregated disk reads, scheduler decisions, nodes going offline/online, dropped events |

## Checking a connection

When a platform is signed in to in the console (or its password is entered again), when a Hyper-V host
agent reports in and when an HCI destination is saved, the manager tries **every read-only call hcimig
will need there later**, in the background, and shows the result on the connection's card: one quiet
line when everything passed, otherwise the failed items first, each with what it blocks and what to do.
Nothing is clicked for it; **Check again** runs it on demand. Each check runs on its own with a time
limit, so one failure never hides the others.

| Platform | What is tried |
|---|---|
| VMware | the address answers as vSphere; sign-in; ESXi or vCenter, version, build; the licence (the free ESXi licence makes the API read-only: no snapshots, no collector) and when it ends; the account's privileges on a datastore, a VM and the inventory (operations.md, section 2.1) for reading disks, the hosts' NFC service, snapshots, changed-block tracking, shutting the source down and deploying a collector (`HasPrivilegeOnEntity`; skipped on servers that do not have it); VM and datastore listings; one small file (a disk descriptor) read through the same datastore file access the copy uses; whether one ESXi host of every cluster answers on TCP port 902 (a warning when ESXi 7 or later does not); on hosts before ESXi 7, whether their NFC service is too old for reading disks (one host of each build is asked through one of its VMs, without opening a disk; a warning names the VMs that cannot be read there); through a collector, whether the collector itself reaches the server and those hosts |
| Sangfor HCI | sign-in; version; datastores and the one a destination names (free space, online); storage policies; edges, port groups and virtual switches and the network a destination names; the ISO list; MAC generation. For a destination, hcimig's boot image is then put on its datastore (progress shown), so the first new VM does not wait for the upload |
| Nutanix | sign-in; AOS version; Prism Element (not Central); AHV; VM, snapshot and image listings; the iSCSI address of the cluster (port 3260) and its controller VMs (port 3205), on a cluster with a network of its own for iSCSI its address in that network; the v3 image download endpoint (asked about an image that does not exist: nothing is downloaded) |
| Hyper-V | done by the host agent on the host: Windows and PowerShell versions, the Hyper-V module, running as administrator, VM listing, whether checkpoints can be taken (without taking one), free space where checkpoints go |

The result is **ready**, **limited** (something only some migrations need failed, e.g. snapshots: running
VMs cannot be copied, powered-off ones can) or **blocked**, and says **not tested with this version** for
every product version that has not been run for real (run so far: Sangfor HCI 6.11 and 6.12, Sangfor
SCP 6.12, VMware ESXi 6.5 and vCenter 6.7, Hyper-V on Windows Server 2022, Nutanix AOS 7.3; the list is
`TestedVersions` in `internal/platform/platform.go`). A warning never stops anything; a
failure refuses exactly the work it blocks, with the check's sentence (reading a running VM, creating a
VM on a destination, deploying a collector).

The **deep check** is optional and off by default; the console says what it will do before it starts.
On an HCI destination it creates a powered-off VM `hcimig-check-<random>` (1 CPU, 512 MB, 1 GiB disk on
the destination's datastore and network), reads it, applies the edit a cutover makes and deletes it; on
vSphere it takes and removes a snapshot `hcimig-check-<random>` of a VM you pick. The delete is always
attempted; anything it could not remove is named in the result.

```sh
hcimig ctl check vcenter.example.local          # the checklist, worst first; exit 4 when blocked
hcimig ctl check "HCI Bangkok" --deep           # also create and delete a test VM
hcimig ctl check esx01 --deep --vm web01        # also take and remove a snapshot of web01
```

The last result of each connection and destination is kept (no passwords), is in `/api/state`, in
`GET /api/connections/<name>/check` and `GET /api/destinations/<name>/check` (`POST` with
`{"deep": true, "vm": "<ref>"}` checks again), and in the diagnostics bundle (`checks.txt`).

## Without the manager

```sh
# destination VM: start it from hcimig-boot.iso; the console shows a one-time token
# source:
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443            # repeat as often as you like
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443 --final --freeze   # cutover pass
```

Other sources use the same command:

```sh
./hcimig agent --image disk0.raw --image disk1.raw --target ...            # raw image files (qemu-img convert -f vpc -O raw makes one of a VHD)
VSPHERE_USER=... VSPHERE_PASS=... ./hcimig agent --vsphere https://esxi --list-vms
VSPHERE_USER=... VSPHERE_PASS=... ./hcimig agent --vsphere https://esxi --vm web01 --target ...
```

Useful flags: `--disk sda` (repeatable; boot disk only is fine; without it every disk that is not on USB), `--exclude sdb`, `--limit-mbps 200`,
`--accept-mixed` (with `--final`: go on although the copy does not show the running machine, or the volumes of
a Windows one that are read without a shadow copy, at one moment, see "Consistency of the copy"),
`--no-compress`, `--rehash` (make the destination re-read its disks: verify or repair), `--list`
(print the inventory and exit), `--plain-disks` (without a manager: read software RAID as plain disks, as a migration through the
manager does by default), `--try-open` (open this machine's disks as a copy would, print what
was found, release everything and exit: nothing is sent and no manager is needed. On Windows this
makes the shadow copies, runs the checks a copy runs before it reads, names every place it compared,
and removes the shadow copies again).

The service that `agent --manager` installs keeps `--name`, `--disk`, `--exclude`, `--no-snapshot`, `--no-shadow-set` and
`--freeze-max`. Everything else is a setting of the migration in hcimig (times and speed, compression, a verify, what is adapted):
an option given with the install command that the service does not go by is named there.

## Hyper-V

Nothing is installed in the VMs. Under *Add a machine → Hyper-V VM* the console shows one command: paste it
into **Windows PowerShell (Run as Administrator)** on the Hyper-V host. It downloads hcimig, and
`hcimig hyperv-host` installs itself as a service on the host (startup task `hcimig-hyperv-host`,
running as SYSTEM; identity in `%ProgramData%\hcimig\hyperv-host.json`), waits until the manager has
seen it and exits, so the window can be closed. The service starts again when the host restarts and
reports the host and its VMs to the manager. When the manager is updated, the service updates itself
once nothing needs the host (it downloads the manager's build with its checksum, stops its readers,
replaces the program and starts again; a failure leaves the old service running and the host's card
says to run the install command again). With `--foreground` it runs in the window instead and stops
when the window is closed. Remove it with **Remove** on the host, or by hand with
`& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall`. Pick VMs from the host's list exactly
as from a vCenter. For each VM added, the host agent starts a reader on the host:

- A VM of **configuration version 8.0 or later** (Windows Server 2016 hosts and later) with checkpoints
  allowed is read through a **recovery checkpoint** `hcimig-<job>-<time>`, running or off. Each disk is
  read from the file it had at that moment by hcimig's own VHDX/VHD reader. After the copy the
  checkpoint becomes a Hyper-V **reference point** (its `.avhdx` is merged back as at a removal), and the
  next copy asks Hyper-V what was written since and reads only that (resilient change tracking). Kept
  per job: the two newest good copies' points (a third while neither of the two has a change tracking id
  for every disk), and one point of a copy that was paused, stopped or broken off part way (the connection
  to the new VM was lost, the watch on free space ended it), which the next copy goes on from. A copy that
  was refused, or whose VM could not be read, keeps nothing. Before going by a point the
  reader asks Hyper-V whether it still has it; a point removed by hand makes the copy compare the whole
  disk and say why. The host's record of the points is kept on the host
  (`%LOCALAPPDATA%\hcimig\hyperv-refpoints` of the service's account), never on the VM's storage. All
  of a job's points are removed at its cutover, when the job is deleted and when hcimig is removed from
  the host. Points named `hcimig-<job>-<time>` that no record holds (left over from an earlier copy or
  job) are listed by the host check and removed by `hcimig ctl check <connection> --remove-left-over`;
  reference points of other backup products are never touched.
- hcimig's **checkpoint** is on the host's record (in the same folder) from before Hyper-V is asked for it
  until it is gone. When Hyper-V's answer does not come in time, Hyper-V's own job is asked what it made,
  for up to 30 minutes, and that checkpoint is removed by its id. Checkpoints that no running copy holds
  are listed by the host check ("Checkpoints left by hcimig") and removed with the same command.
- The disk files are read past the host's **file cache** (`FILE_FLAG_NO_BUFFERING`), so a copy does not push
  out what the host keeps in memory, and several reads run at once, each on a handle of its own. How many
  (1 to 16) is found while the copy runs: more as long as that brings more data, fewer when a small read on
  the same storage, which stands for the host's VMs, takes clearly longer because of the copy. All
  handles are opened at the start of the copy, for every file of a chain. The tables of the files and
  pieces under 64 KiB go through the cache. When Windows refuses such a read, the ordinary handle does
  it. Not measured on a real host yet.
- An **older** VM (configuration version below 8.0) gets, while running, a production checkpoint for
  each pass (a fallback to a standard checkpoint is noted in the trail), which is removed by its id
  afterwards; every copy compares the whole disk. A VM with checkpoints turned off is read only while
  it is off. A VM that is off is read from its current files, and the pass fails if the VM was started
  meanwhile.
- Pass-through (physical) disks and shared virtual disks (shared VHDX, `.vhds`) are not copied; the
  inventory says so. Disks on a SAN that a VM reaches through a virtual Fibre Channel adapter are not
  copied either: the host does not list them. A VM with such an adapter is marked in the list and in its
  notes before the migration; the agent inside the VM reads those disks. A VHDX with an unreplayed log is refused, never read as if it were clean.
- Generation 1 → BIOS, boot disk IDE 0:0; generation 2 → UEFI, boot disk the first hard disk in the
  firmware boot order (Secure Boot must be off on the new VM).

Without the manager, on the Hyper-V host as Administrator:

```powershell
.\hcimig.exe agent --hyperv --list-vms
$env:HCIMIG_TOKEN='<token>'; .\hcimig.exe agent --hyperv --vm web01 --target <vm-ip>:7443
```

The PowerShell calls are documented Hyper-V module cmdlets (`Get-VM`, `Get-VMHardDiskDrive`, `Get-VHD`,
`Get-VMNetworkAdapter`, `Get-VMNetworkAdapterVlan`, `Get-VMFirmware`, `Get-VMSnapshot`, `Checkpoint-VM`,
`Remove-VMSnapshot`, `Stop-VM`, `Start-VM`, `Connect-VMNetworkAdapter`, `Disconnect-VMNetworkAdapter`)
from Windows Server 2012 R2 on, and for change tracking Hyper-V's documented WMI provider
(`root\virtualization\v2`: `Msvm_VirtualSystemSnapshotService` for the recovery checkpoint and
`ConvertToReferencePoint`, `Msvm_ImageManagementService.GetVirtualDiskChanges`,
`Msvm_VirtualSystemReferencePointService.DestroyReferencePoint`). They have been run on one real host
(Windows Server 2022), on no other version yet (see *Supported platforms*). The name of the system in a
running VM comes from the same provider (`Msvm_KvpExchangeComponent`, what the guest says through *Data
Exchange*): one question for all VMs of the host, and one for a VM when it is read. An answer that does not
come is no failure. This question has not been run on a real host yet.

## VMware site on a slow link: the collector

Without a collector the manager reads VMware disks itself, so every block crosses the link to the
manager just to be compared. When the VMware site is far from HCI or on a slow tunnel, press **Put a
collector there** under *Add a machine → VMware VM* (or `hcimig ctl collector deploy`). The manager:

1. builds a copy of the boot ISO in COLLECTOR mode with its address, certificate fingerprint,
   enrollment secret, a name `hcimig-collector-xxxx` and (optionally) a static address;
2. copies it to `[datastore] hcimig/<name>.iso` and creates a VM with 4 CPU and 4 GB (or what was chosen),
   no disk, one VMXNET3 card on the chosen network, the ISO in its CD drive and the note *created by hcimig*;
3. starts it and waits for it to report in (open the VM's console in vSphere when it does not: the
   menu shows the network status and can set an address or the manager's address).

From then on **Add** on a VM of that connection runs the reader on the collector: only changed,
compressed blocks cross the link. Nothing else changes for the operator. The collector keeps the
vSphere password in memory only; after it reboots the manager sends its VMs again (if the manager
still has the password; otherwise the connection asks for it, as after a manager restart). When the
collector is not reporting, VMs are added the old way, and machines it reads say that the collector
is the reason they are silent. **Remove** stops its readers (each removes its snapshot), powers the VM
off and deletes it (it refuses a VM without hcimig's note), then deletes the collector's ISO file and
the `hcimig` folder on the datastore if nothing else is in it.

**When the collector restarts** (same ISO), nothing has to be done: it runs from RAM and keeps nothing
on disk, but the manager knows it by its name, sends it its VMs again, their readers enrol again as the
same sources, and a copy cut short is retried by itself and continues from the blocks already copied.

**When the manager is updated**, a collector that reports an older build shows *Update ready* on
its card. While no copy runs through it, the manager updates it by itself (*Settings → Other sites and
closed networks → Automatic updates* switches that off); while a copy runs, it waits for the copy to end, and **Update now**
asks first, because the copy stops and then continues by itself. Updating keeps the name, host,
datastore, network, address and the VMs: the new ISO is copied next to the old one
(`hcimig/<name>-<hash>.iso`), the old VM is deleted, the VM is created again and started, and once it
reports in the old ISO is deleted (steps `collector.update.*`). If a step fails, the old collector is
started again (or created again from its ISO), the card says what failed and offers **Try again**. The
update needs the vSphere password: after a manager restart it waits until someone signs in to that
connection again, and the card says so. It also needs the boot image `hcimig-boot.iso` of the same build
next to the manager: a collector that comes back still on the old build is reported, not updated again.

**A new VM created before the update** keeps running the boot image of the older build, and the last
step of its cutover (adapting the copied system to HCI) is part of that image. The machine's page says
which build the new VM runs and offers **Restart from the current image**; the cutover dialog warns as
well. On HCI the manager powers the VM off, puts its current image into the CD drive and starts it
(step `provision.reimage`). A VM that no copy was started for is restarted without being asked, because
nothing is lost. One with a copy, finished or cut short, is restarted only when asked: its record of
what is on its disks goes with the restart, so the next copy compares the disks once in full (nothing is copied
twice), which the manager starts by itself when the VM is back. On a destination a person operates,
download the boot image for this new VM again on the machine's page and start the VM from it there: it
is taken back by itself, with what was copied.

## Machines at other sites (WAN)

Sources (agents, collectors, Hyper-V hosts, their readers) and destination VMs always connect *out* to
the manager. For machines at another site or in a closed network ([operations.md](operations.md#25-a-closed-network),
section 2.5), switch on **Settings → Other sites and closed networks**, give the address
and port that is used there (for example `mgr.example.com:443`), and create the **one firewall rule**
the console then shows, for example *Forward TCP port 443 of 203.0.113.10 to 10.0.0.5 port 8444*. When it is the
manager's own address, because nothing on the way changes addresses, the port is the listener's (8444, also when none is given)
and the rule only lets it through. The
console says when the first remote machine has connected. Under *Add a machine* tick **This machine is
at another site or in a closed network**: the command carries the public address and a fresh join code, and says when it
expires. A collector for a VMware site elsewhere has the same choice (its ISO carries both).

**New VMs in a network that cannot reach the manager** (a service provider: the manager has a public
address, each customer's new VMs sit in that customer's own network). While other sites are on, every
boot image the manager makes for a new VM or for a powered-off source names two addresses: the
manager's own and the public one. Where the manager has a name, every
image holds its IP too. The machine asks the manager's own address first and takes
another one when the first does not answer (its screen says which; a machine that merely holds the same
private address fails the certificate check and does not count). For new VMs the manager makes itself,
also tick **New VMs report in through the public address** in the same settings (off by default;
`--new-vms on`): only then is the new VMs' key accepted on the public listener, and there it admits
what it admits locally, the machine with the network cards of a VM this manager made and is waiting
for. Until it is on, such a VM is told so on its screen and the manager records the refusal. A new VM
that came in this way waits for its sender at the relay on the public port, like a remote source; a
source that can reach the new VM directly still sends directly (the migration's *path* setting can
fix it to the relay).
The hand-made VM of a *manual* destination needs no setting: its image carries a code for that one
migration, which the public listener has always taken.

```sh
hcimig manager --public-listen :8444 --public-address mgr.example.com:443 [--public-allow 198.51.100.0/24,203.0.113.7]
hcimig ctl wan enable --address mgr.example.com:443 [--listen :8444] [--allow CIDR,...] [--new-vms on|off]
hcimig ctl wan status            # settings, the firewall rule, remote nodes, join codes
hcimig ctl wan join-code --for linux|windows|hyperv|vmware|nutanix [--hours 24] [--uses 1]
hcimig ctl wan revoke <code-id>;  hcimig ctl wan disable
hcimig ctl collector deploy vcenter.example.com --remote
```

The settings are kept in the manager's state (`<data>/state/`) and are applied at once: the public listener starts and stops without
restarting the manager (also on a manager booted from the ISO). The flags replace the stored settings at
start-up. LAN use is unchanged and needs no setting.

**The public listener** (default `:8444`) serves only what a remote node needs: enrolment, the node API
(poll, report, logs), reader codes for collectors, agent downloads (`/dl/auto` and `/dl/hcimig-*`, never
ISOs) and the relay. Everything else — the console, every admin API, sign-in, events, site ISOs — answers
404 there. It uses the manager's certificate, so the fingerprint nodes pin is the same.

**Enrolment.** On the public listener a node enrols only with a **join code** made by an admin
(`hj1-xxxxx-…`, 128 random bits, stored as a SHA-256 hash, 24 h and one use by default, revocable,
listed in the console with who used it); the long-lived enrollment secret is refused there, and so is
the new VMs' key unless *New VMs report in through the public address* is on (above). After
enrolling the node has its own secret as on the LAN. A join code never takes over a node that enrolled
by other means. A collector's code lets *that* collector enrol again after a restart (it runs from RAM),
until it is removed or the code revoked. A collector or Hyper-V host that enrolled with a join code asks
the manager, over its authenticated channel, for a one-time **reader code** for each reader it starts
(valid 10 min, admits only an agent that names that collector; at most 40 per hour for one VM). The
console menu of the boot image (key 3) accepts a join code in place of the enrollment secret. When the same
manager only has another address, that address alone is enough there (`10.0.0.9` or `mgr.example.com:443`): its
port and key stay as they are.

**The relay through the same port.** A node whose relay address is `https://host:port/api/node/relay#sha256=<fp>`
opens TLS to the public listener (checking the pin), then sends

```
GET /api/node/relay HTTP/1.1
Connection: Upgrade
Upgrade: hcimig-relay/1
X-Hcimig-Node: <id>:<secret>
```

and after `101 Switching Protocols` the connection carries exactly what the raw relay port carries (the
job-token handshake, then frames). Remote nodes are given this address; LAN nodes keep `host:7443`. The
relay closes both sides as soon as either ends, closes a pair silent for 15 minutes, drops a destination
VM that waited 15 minutes without a sender (it simply parks again), and reports bytes and duration.

**Reliability.**

- Every long connection has TCP keep-alive (15 s). Data sessions also send a small ping every 15 s
  (when both ends support it), so a link that died silently is noticed within about a minute. The
  long-poll answers within 20 s (below common NAT and proxy idle timeouts). Nodes reconnect with
  jittered, growing pauses (1 s … 1 min; enrolment 2 s … 2 min) and obey `429 Retry-After`.
- **An order whose answer was lost is given again.** Each order to an agent, reader, collector or new VM has a
  mark (`order`), and each poll says which one was taken last. What was given after that one is given again
  at once, in its order; a node never gets an order twice that it has taken. An order whose reason is over by
  then (a copy that was given up, a source to start beside the new VM that took over) is dropped. A reader also
  says which copy it runs (`runs`). A job that counts as copying while its reader says twice in a row that it
  runs nothing is ended and ordered again; a final copy keeps its number, so that a new VM that has finished it
  only says so. Programs from before this say neither and work as before.
- **Automatic retry of a failed pass** when the cause is the network: connection reset or refused,
  timeouts, EOF, relay or proxy failures, the source not reporting during the pass, or the source or VM
  not reachable when the retry is due. Not retried: authentication or token errors, a destination disk
  too small, write errors, problems opening/snapshotting/freezing the source, the guest adaptation. Pauses
  1, 2, 5, 10, 15 minutes; the job shows *connection lost — trying again at HH:MM (2 of 5)*
  and the trail has a `pass.retry` event for each. A cutover is given up after these 5 tries. Any other copy is
  tried every hour from then on (*(try 6; it is not given up)*, plus up to 10 minutes by machine, so that a site
  does not come back all at once), until data gets through. It spends no try while the source or the new VM does not
  report in, and waits in its place in the line until they do. Any operator action on the job (or *Stop retrying*)
  cancels pending tries. Blocks already written stay: a retry is an ordinary pass and sends only what is
  missing. A cutover retried after the link broke during the guest adaptation gets the result of that
  adaptation from the destination VM instead of adapting again, and a repeated or late end-of-pass report
  is ignored, so the VM is switched once.
- **A link that others need.** The sending side (the source's agent or reader, and the manager's relay on its
  way to the new VM) asks its system ten times a second how long the round trip of the copy's own connection
  takes: Linux `TCP_INFO`; Windows `SIO_TCP_INFO`, and before Windows 10 and Server 2016 the statistics of that one
  connection (IPv4 only). What it takes longer than on the quiet link is the queue in front of the link. The copy
  sends so much that a short queue stays: 25 ms for a copy that gets 10 MB/s, 10 ms more for one that gets a tenth of
  that, and 10 ms less for one that gets ten times as much, so several copies come to about equal parts of the link.
  It sends in pieces of about 10 ms, and a speed limit is kept in such pieces too.
  When others make the queue longer the copy sends less, down to a tenth of what the link gave it of late, and never
  less than 64 KB/s. A final copy keeps half, and lets 25 ms more be, so other copies give way to it. Only a queue
  that stays counts, by the shortest round trip of the last half second; and the more unevenly the round trips
  change (mobile and wireless links), the longer a queue is let be.
  What the round trip of the quiet link is the copy has to see again and again. At every full minute of the clock it
  sends next to nothing for a moment (0.3 to 2 s), and the other copies on the link do the same then: the machines
  of a company have about the same time. When the round trip gets no shorter, others fill the link for long; or the
  way is a longer one now; or the other direction is full, a download into the site, and then nobody is served by a
  copy that keeps back. The round trip looks the same in all three, so the copy tries: it looks at it for 25 s, then
  it may send half of its best for at most 25 s, with a moment of next to nothing every 5 s. If the link does not
  take that half, or the round trip in a moment is shorter than it was before the try because others had made room,
  others send. Most of the moments decide, and one that shows the quiet link of before does at once. With others the
  copy goes back to its tenth, else it takes the longer round trip for that of the quiet link. The next try comes at
  a full two minutes when one found something new, and otherwise at a full ten. The next copy of the same program to
  the same address begins with what this one learned, a doubt too.
  On Linux the copy tells the kernel to take at most 20 ms of its data ahead, at the least 128 KB
  (`TCP_NOTSENT_LOWAT`, for this one connection): of the megabytes that it takes otherwise all would still go out
  after the copy decided to keep back. Below 2 ms nothing of this happens. The progress carries it (`link`), the
  step `link` says it once and sums it up at the end. *Full speed* (Times and speed) switches it off, for a copy
  that runs too.
  Measured on Linux over a made link of 20 Mbit/s with a round trip of 15 ms and a queue of 250 ms: a small question
  waits 30 ms longer while a copy runs alone (212 ms without this), and the copy takes 93 to 96 % of the link
  (97 %). While another connection fills the link, the copy takes 11 % of it, and 96 % again when that one is done.
  When others stay for five minutes on a link of 50 Mbit/s, one copy takes 9 to 10 % of it after the first minute
  and three take 11 to 14 % together, 27 to 29 % in the half minute with a try; three on 20 Mbit/s take 14 %. In the
  first ten seconds after the others are gone they are back at 70 to 80 %, then at 96 %. Beside a download that
  fills the other direction three copies are at 94 % after 100 s. Alone, from the tenth to the fortieth second, a
  copy takes 94 to 96 % of made links of 100 and 300 Mbit/s and of 50 Mbit/s with a round trip of 150 ms, and 88 to
  92 % of links of 2 and 5 Mbit/s, where the moments take longer; a small question waits 22 to 46 ms longer. Four
  copies side by side on 20 and on 200 Mbit/s take 93 to 97 % together, about equal parts after two minutes (16 to
  32 % each), and a small question waits 28 to 39 ms longer. That the kernel holds little costs nothing on 100 and
  300 Mbit/s; on 900 Mbit/s it was 91 % of the link against 96 % with a round trip of 5 ms, and 59 % against 58 %
  with 40 ms. Not measured on a real branch link yet, nor on Windows, which is not told how much to hold.
- **How far a source is, and what its first copy sends.** The manager takes the round trip of the connection that an
  agent or a reader polls over (`TCP_INFO`, on a Windows manager `SIO_TCP_INFO`), once for each connection, at its
  first poll: later the acknowledgements of a quiet connection come late. The shortest of a day counts (`round_ms` of
  the node), and a machine that comes from another network is looked at anew. A source is at another site (`far`) when it reports over the public port, or from 5 ms on. Sources with
  the same collector or Hyper-V host are one site, else those with the same public address, else those of one /24
  (IPv6: /64). A full line or a busy host makes a round trip long without a long way, never short. So a machine that
  shows 2 ms or more at first is looked at five times within seconds, each time on a new connection (the manager ends
  the one before), and a site is as near as the nearest machine there. A proxy in between hides the distance; nothing
  is said then.
  What the first copy sends at the most is the size of the disks less what is free on them (`free` of a disk). The
  agent asks each mounted file system for its own count while no copy runs (Linux: `statfs`, for Btrfs what its
  devices have given out; Windows: `GetDiskFreeSpaceEx`, NTFS only), and rounds it down to a 64th of the disk. It
  counts only where a copy leaves free space out. In the test that fills free space with rubbish (nine file systems
  of 600 MB) it was 2 to 8 % beside what the copy then left out.
- **How far a new VM is from its source.** The manager has `round_ms` of both. When one of the two sites is less than
  2 ms away from it and the other 5 ms or more, the second number is the way between them; with a manager at a third
  place it is not known. Once a minute it goes through the machines that are not cut over. One with SQL Server (not
  the Windows Internal Database), another database or Redis that others can reach, or shared folders, none of them
  stopped, gets one line in the check before starting (`preflight` with `round_ms`; `apart_said` on the job) and one
  in the Cut over and Plan dialogs (kind `far`). Whether others can reach a database is seen by the ports that its
  program holds (`listens`). SQL Server is taken as reachable, since its port can be one that Windows hands out.
- **With whom a machine is connected.** The agent inside a source reads its system's table of connections, at most
  once a minute and with a pause of at least 1,000 times as long as the reading took, and tells the manager once an
  hour which addresses it saw: those that are connected to the machine, and those that the machine connects to, with
  the program and whether they answer. The manager keeps a week of hours for each, of one machine the 4,000 users and
  the 1,000 others that were there in the most hours (`state/talks`). A machine connects to another *by habit* when it
  was connected in at least half of the hours watched, or at one hour of the day on two days and more, and on two
  thirds of those watched. Left out are name servers (port 53), and web addresses on the internet (80, 443) that are
  not reached: such a service has another address the next day. Ports from 32768 on count as one.
  Before a cutover the dialogs, and after 24 watched hours the check before starting, name those that may have to allow
  another address: one was chosen for a card of the new VM, or the two machines are at different sites. After it the
  new system says the same of itself, every 5 minutes, and the manager compares like hours with like hours. No answer
  counts after 10 minutes of trying, at an hour of the day at which the source had one, and only from a machine that
  answered the source in 19 of 20 hours. When fewer than one in twenty of those called give no answer, one of them
  alone says nothing of the way: some machine is always off. It is then named without a call for a person, unless
  hcimig knows that it runs, or nobody of its network (three and more) answers.
  The Excel file's sheet for the firewall lists the same connections, those made to the machine as well, one line for
  each other end. A server that hcimig knows, and an address on the internet that a program other than the system
  itself calls by habit, stand there by their address, up to 10 of a network at one port. The others do by their
  network (/24, /64) from three on, and on the internet as a whole. Whoever is in the network of an address that the
  machine keeps is left out.
- **Which machines belong together.** From the same notes: a machine is named for a group or a wave when it is
  connected by habit to one in it. What serves everybody is told from a machine of the service by its other
  connections of the same kind (the same port, called or calling): more than 5 others, and more than in the group, or
  more than half of all others that hcimig sees, and it comes last and is not named unasked. The 128 strongest
  connections of each machine are kept in memory for this, from the first time that somebody asks.
- **A link that loses packets, or a long way.** The sending side (the source's agent or reader, and the
  manager's relay on its way to the new VM) watches its own connection on Linux while sending is the slow
  part of a copy. When packets are lost although the link is not full (the round trip stays near its
  shortest), it tries the congestion control BBR on that connection and keeps it only when half as much
  again gets through; otherwise, and also when later less gets through than before the trial, the former
  one is set again and the next trial waits 10 minutes, then longer. When the kernel says that the send
  buffer holds the connection up, the buffer grows up to 32 MiB.
  Both are options of that one connection and end with it; the step `disk.send` or `relay` says each change
  (debug lines). BBR is used only where the system lists it already
  (`/proc/sys/net/ipv4/tcp_available_congestion_control`): the boot image does (collector, source started
  from it, manager), an agent's machine often does not, and hcimig loads nothing there. The boot image also
  lets a connection have up to 64 MiB of memory each way. A speed limit holds as before.
- **Times and speed** (operations.md, 8.6). The data of a copy go straight from its source to its new VM, so there is
  no one place at which several copies could be held to a limit. The manager gives each its part instead (in kbit/s), with
  the order for the copy and in the answers to its reports, which come every few seconds; the copy keeps to it and says
  so with the next one. A part is what the copy used of late, plus a fifth and 500 kbit/s, and those that their part holds up
  divide the rest. Copies before a cutover come first. A part goes down at once and up only by what is free, so the sum of
  what was given does not pass the limit while copies begin and end, nor after a restart of the manager (a copy that
  begins gets 256 kbit/s until the others have made room). What cannot be told anything, a final copy or a copy by
  an older program, is taken off before the rest is divided. Each copy gets 256 kbit/s at least. Where a limit is too
  small for that, those that began last are paused and wait for it.
  With the order go the next changes of the clock too (up to eight, for two days), so a copy follows them to the second,
  also while it does not reach the manager.
  95 % of a limit is data of the copy; the rest is left for what the network adds.
  While a limit that several share holds a copy up, the numbers of copies at once are not measured at its host, its
  datastore and its link: what it does says nothing about them. Such copies take no place at the datastore or the link
  from machines that the limit is not for. A copy with a limit of its own (its machine's, its wave's) is measured like
  any other. One that all but stands still takes a place only where a person set the number.
- **Proxy**: nodes use `HTTPS_PROXY` / `https_proxy` / `NO_PROXY`, or `--proxy http://[user:password@]host:port`
  (also `HCIMIG_PROXY`) on `agent`, `receiver`, `collector`, `hyperv-host`, for the control channel and
  the relay (HTTP CONNECT, basic authentication from the URL). TLS runs inside the tunnel, so the pin is
  still checked end to end. The proxy password is masked in every log and reaches a collector's readers
  only through the environment.

### Threat model (machines at other sites)

*Exposed to the internet*: one TCP port, the public listener, with the manager's self-signed certificate.

*Someone on the internet without a join code or node secret* can open TLS connections and is answered 404
on everything but the node paths, which refuse them; can download the agent programs (not secret); cannot
reach the console, the admin API, sign-in, events, the state, logs or ISOs, and cannot enrol with the
long-lived enrollment secret even if it leaked. Failed enrolments, failed node authentication (and failed
admin sign-ins on the admin listener) are counted per address: after 5, each further failure doubles a
lockout starting at 2 s, up to 15 min (`429` with `Retry-After`). Connections must finish TLS and the
request headers within 10 s and relay handshakes within 10 s; a connection that has not proved a
credential has 1 min to send a request body and 2 min to take an answer (a download also as long as its
file takes at 32 KiB/s) and is closed after 5 min; at most 32 connections per address (4 more for each
node that proved itself from it in the last 10 minutes) and 256 not yet authenticated at once from
addresses where no node proved itself in that time (an address where nodes proved themselves is held to
its own cap only, so strangers cannot keep a known site's nodes out); request bodies are limited (1 MiB enrolment, 8 MiB otherwise) and headers to
16 KiB; TLS 1.2 or newer (without TLS the port hands out the agent's program file, `/dl/auto`, under the
same limits, and refuses all else). An optional allow-list is checked before TLS. Every refusal is a `wan.refuse`
event with the address and the reason, never what was tried (at most one per address and reason per
minute, with the count of the others).

*With a join code* (it leaked, or someone copied the command): one machine can enrol as a new source or
destination VM until the code is used or expires; it appears in the console under that code, where it can
be removed and the code revoked. It does not get access to other nodes, jobs or the console.

*With the new VMs' key, when new VMs may report in through the public address*: the key is in the boot
image the manager uploads to a destination, so whoever can read images there holds it. By itself it
admits nothing. It admits one receiver per new VM, only while the manager waits for a VM it made, and
only to a machine that names that VM's network card addresses; a second machine claiming a VM that
already reports pauses the migration and is recorded. This is what the key does on the local listener
too; the setting widens *where* it may be presented, from the manager's own network to the internet.
Leave it off when every destination network reaches the manager directly.

*What the fingerprint pin protects against*: an interceptor between a node and the manager (a hostile
network, a TLS-inspecting proxy) presenting another certificate is refused before the node sends its
secret, join code or data; the data relay additionally proves the job token with an HMAC bound to the
certificate. The relay takes a job's token only while the job is not finished and, for the destination
side, while a new VM is bound to it; the token is renewed whenever that new VM is deleted, made again,
restarted from a fresh boot image or replaced, so a VM it was given to earlier cannot join the job
again. A connection that has not proved a token yet may send at most 4 KiB, and the relay port holds at
most 1024 such connections (128 from one address). The download commands (`curl --pinnedpubkey`, a PowerShell check of the certificate, and on every way the
SHA-256 of the file) refuse a substituted program.

*Honest limits*: the certificate is self-signed and only as good as the pin a person copied from the console
(whoever controls the console page controls the pin); the commands (with their join code) must be passed to
the remote site by a trusted channel; old curl (before 7.39, e.g. RHEL/CentOS 6 and 7) does not know
`--pinnedpubkey`: there the download is not pinned and the SHA-256 of the file, printed in the command, is
what is checked before it is run; a system without TLS 1.2 of its own (Windows 7 or Server 2008 R2 without updates) downloads the program over plain HTTP
under that same check; the
rate limits are per source address, so a distributed attack is only slowed by the global caps; this design
has **not been reviewed by a third party** and has never been exposed to the real internet.

## Consistency of the copy

| Source | Normal pass | Final pass |
|---|---|---|
| Linux agent | live read while programs write: parts of the copy are from different moments. The next copy reads again what was written, and only the final copy has to be of one moment | **One moment, as after a power cut, without holding anybody up**: the kernel's record names what was written while the copy read (areas of 4 KiB), those areas are read again, and what was written meanwhile again, in ever shorter rounds, until a round was not overtaken. Only exactly one moment counts, looked for up to 10 s, and up to a minute while its rounds take no more than half a second (three longer ones in a row end that); a machine that writes to the same places without a break, or faster than it can be read, does not get there: the final copy ends without being used and nothing is switched. Where the kernel does not record the writes, the cutover asks before it starts. Run on a real kernel (6.8) with ext4, XFS and Btrfs under load, in a container; not on the lab yet. With `--freeze` ("Also pause writes at the end of the final copy"): `sync`, then every filesystem is frozen for the last round only, when little is left to read (without a record of writes: for the whole copy; not begun, unless a person says so, when the machine's copies take longer than the limit named next). A guard process thaws them if the agent dies (also when systemd ends the rest of its service) or after `--freeze-max` minutes, and the agent's next start does if both were killed; a final copy cut short by that limit is refused, not cut over on. With the job setting `pause_hold` (cutover dialog: "Keep writes paused until the source is off the network"; off by default) and a source that is to be shut down or taken off the network, the freeze is kept after the final copy until the machine's cards are down: no write the source confirmed over the network after the final copy is missing on the new VM ([changes.md](changes.md), section 1.5; run on the lab on Rocky Linux 9.6 only). For data that was closed, name the services to stop for the final copy (`stop_services`, the cutover dialog; none by default), as on Windows |
| Windows agent | all NTFS/ReFS volumes are read from **one VSS shadow copy set, taken at one moment with the applications' writers** (SQL Server, Exchange, Active Directory and the others close their data as for a backup; backup type "copy", so no log is truncated). When that cannot be made the copy steps down and says so: a set without writers (one moment, as after a power cut), then a shadow copy per volume (seconds apart). Run on the lab on a Windows Server 2022 domain controller with SQL Server Express under load ([changes.md](changes.md), section 2.3). With *Ordinary copies without shadow copies* on (off by default, for large file servers), ordinary copies of a machine whose record is trusted read the volumes while Windows runs: no state to start a VM from, and the next copy reads what was written meanwhile. The final copy is from shadow copies in any case | the same set. A volume without a shadow copy (FAT32, exFAT, one that Windows makes none of) is read while Windows runs, and what was written to it meanwhile is read again at the end, as on Linux; where the writes are not recorded the cutover asks first (run on the lab with a Server 2025 and a Server 2008 R2). Nothing pauses writes on Windows: what is written after the set is taken is not on the new VM. For that, name the services to stop for the final copy (`stop_services`, the cutover dialog; none by default): they are stopped on the source, started again if the cutover does not happen and left stopped after it ([changes.md](changes.md), section 2.5), or choose to shut the source down |
| VMware | temporary snapshot, always removed | quiesced snapshot (needs VMware Tools), or power the VM off |
| Hyper-V | a recovery checkpoint that becomes a reference point after the copy (configuration version 8.0 and later); older VMs a temporary production checkpoint, removed afterwards | same, or shut the VM down before the final copy |
| Boot image (cold) | the system is not running: fully consistent | same |

A live pass followed by a cold final pass (shut the source down, start it from the ISO in SOURCE
mode) gives a perfectly consistent result and still only moves the changed blocks.

## The boot image

Runs entirely from RAM (the VM needs 2 GB), under BIOS or UEFI. Secure Boot must be off while it runs.
Boot menu: **DESTINATION** (default), **SOURCE** (cold send), **rescue shell**. The manager also
builds ISOs that start as MANAGER or COLLECTOR by themselves (config slot `mode`).

The image is Ubuntu 26.04 LTS (kernel 7.0). Start-up: the boot loader loads only the kernel and a
small first stage (about 26 MB together). The first stage finds the boot medium (CD, ISO or USB stick labelled HCIMIG) with Linux's own drivers,
checks the system archive and loads it into memory with progress on the console. It looks on CD drives
and USB or card-reader devices first, and on other disks only after 10 seconds. The device it checked
(`/etc/hcimig-medium`) is the only one the image's settings are read from; a volume labelled HCIMIG on
another disk, such as one copied from a source, is never read and is named in the log of
`hcimig-config.service`. Boot loaders on some
hypervisors read a CD very slowly (Sangfor HCI with an emulated IDE CD: well under 1 MB/s), so loading
the whole system through them took 6-15 minutes. If the first stage finds no medium within a minute it
says so on the console and opens a rescue shell; the second menu entry, **compatibility start (slow)**,
loads everything through the boot loader as before. It reads the settings from the one hcimig CD or USB
stick attached; with two attached the settings are refused (below). Network boot uses `vmlinuz` + `initrd.img` (the
whole system) as before, and for a physical server `hardware.img` as a second initrd (the firmware
of its controllers and network cards, which the ISO loads by itself only on a physical machine:
[docs/hardware.md](hardware.md)); give the kernel `initramfs_options=size=200%` as the boot menu does (since
kernel 7.0 the in-memory root is otherwise sized too small; see `bootimg/grub.cfg`). The first stage needs
about 1.1 GB of memory (1002 MB seen by Linux) and says so with less; the compatibility start still
starts with 1 GB, and with too little it ends in the kernel panic "VFS: Unable to mount root fs on
unknown-block(1,0)".

The console (screen and serial port) shows a menu: every network card with link state, address and the
switch/port it is plugged into (LLDP, or CDP from Cisco; the image only listens and announces nothing), whether the gateway and the manager are reachable, and options
to retry DHCP, set a static address, set the manager address, test connectivity, follow the log or open
a shell. For unattended static addressing use `hcimig.ip=10.0.0.50/24 hcimig.gw=10.0.0.1` on the
kernel line, or `https://manager:8443/dl/site.iso?ip=...&gw=...` for an ISO with it built in.
If the settings cannot be used (a manager address that is not a host name, an IPv4 address or an IPv6
address in brackets, with a port; a value that is not plain text; a boot medium that cannot be read, or
two of them), the machine stays in rescue mode, nothing runs by itself, and the menu shows SETTINGS NOT
USED with the reason.

In DESTINATION mode **every fixed disk of the machine is overwritten**. Start it only on the new VM.

Before the DESTINATION program opens any disk, an image that has a manager in its settings asks the
manager what this machine is (`hcimig role`, `POST /api/node/role` with the MAC addresses of its
network cards). The manager answers **source** only for a VM it started from the image itself to
read it (*Add a machine → Sangfor HCI VM → HCI only*): the image then switches to SOURCE, whose disks are opened
read-only. It answers **look** for a new VM that a person has it look at because it does not start
(*See why it does not start*): the image then sets every disk to read-only before it opens it, reads what
the system wrote at its start, reports it, and never becomes a DESTINATION in that start; an image that
does not know this answer is told to do nothing. It answers **receiver** for any machine it does not
know, as before. While the manager
cannot be reached, is older than the image, refuses the question, or cannot tell (a VM with the MAC
address of both a source and a new VM, or a source VM that is being put back), nothing happens and
the console says why (`WAITING`). An image without a manager in its settings waits for a copy on its
own as before.

## Free space on the source datastore

A running VM of VMware or Sangfor SCP is copied from a temporary snapshot, a running Hyper-V VM from a
temporary checkpoint. From that moment the guest's writes go into a new file next to each disk, and it grows for
as long as the copy runs. A Nutanix snapshot grows too: it keeps the old content of what the VM
overwrites. hcimig does not let that fill the datastore:

- Before the snapshot it reads the free space and capacity of the datastores of the VM's disks (and of
  the VM's snapshot directory), and takes no snapshot when one is under the **floor**: the larger of
  5 % of the datastore and 10 GiB (on a small datastore at most a quarter of it), plus what this VM
  wrote during a copy of that length before, when the manager knows it.
- While the snapshot is held it looks again about every two minutes, and ends the copy and removes the
  snapshot when the datastore is under the floor, or will be within ten minutes and before the copy
  ends. The copy so far is kept; the next copy sends the rest.
- The machine then *waits*: the manager tries the copy again by itself after 15 min, 30 min, 1 h, 2 h,
  4 h and 8 h, and reports a failure only after that. A copy that compared at least a twentieth of its plan
  more than every one since the last good copy starts these waits again, and one that did not counts also
  after a wait of another kind. A final copy (a cutover) is not tried again.
- A VM that is off is read without a snapshot that grows: the rule does not apply to it.
- Nutanix: the same for the storage containers of the VM's disks. The floor lies above the 5 % at which a
  cluster takes no writes any more (by default 10 % stay free), and a copy that finds less also removes
  the snapshots kept for the VM.
- Sangfor SCP: the same for the datastores of the VM's disks, with the numbers of SCP's own list.
- Hyper-V: the same for the volume of each disk file (drive, mounted folder, cluster shared volume or
  share), asked from Windows on the host. A VM without change tracking gets a standard checkpoint, which
  writes the VM's memory to its folder for checkpoint files: that volume needs room for it besides the
  floor. An ordinary copy of a VM with change tracking also ends when one and a half times what merging its
  checkpoint can need is more than is free, unless it is through within ten minutes. That is the size of the
  checkpoint's files, for each disk at most what its own file lacks to its full size, less what the last
  merge of a large checkpoint did not make the disk's file grow by (kept in the memory of the reader). A VM
  that was off and is started while its final copy
  reads it: the copy ends with that reason and is not used for a cutover.

The floor is set in *Settings > Copying and cutover > Ceilings for large sites* (`source_free_pct`,
`source_free_gib` in `POST /api/options`) and goes to the reader with every order to copy. Without the
manager: `hcimig agent --vsphere ... --source-free-pct 8 --source-free-gib 50` (0 or left out: the
defaults). The step is `source.space`: a failed step with the numbers when a copy was refused or ended,
one line per pass ("looked at N time(s) ... least room ...") when there was room. A look that cannot be
made (the account may not read the datastore, the server does not answer) does not stop a copy: the
record says once that the copy runs without it.

All numbers here (5 %, 10 GiB, the quarter, two minutes, ten minutes, the doubling of the VM's own
growth, the waits) are first values. Run on the lab (ESXi 6.5 VMFS and a Hyper-V host volume, with the
floor raised in *Settings*): a copy refused before any snapshot or checkpoint and let through once the
floor was back, and the looks during a copy. Not yet run: a datastore really filled under a write load,
a copy ended because of its checkpoint's merge,
vSAN, cluster shared volumes and SMB shares, ESXi 7 and later. vSAN reports raw free space before its
storage policy: see operations.md, section 2.2.

## Several machines of one host

Copies that read VMs of the same platform host (an ESXi host) share that host's disks and its link. How
many of them run at the same time is found by the manager for each host; the others wait their turn and
start by themselves (the page says "Waiting for its turn" and for which machine). A cutover never
waits.

- A host starts with one copy at a time. Each copy reports how much it read and how long the host took
  for it; the manager adds that up per host (megabytes a second in total, milliseconds per MiB).
- When another machine of that host waits and the running copies have been measured (about a minute
  and a half), the first one in the line starts as a **try** with one more at once. When other limits
  are reached too (the datastore's, the site's, a Nutanix cluster's), the try counts for each of them, as
  soon as each is due for one.
- The try stays when the host delivers clearly more in total (at least half of one copy's speed more)
  **and** does not take more than one and a half times as long per MiB. A host that answers slower is
  slower for the customer's own machines too, so a slower answer ends the try whatever the total says.
- A try that does not stay is taken back within about two minutes: that one copy is paused (what it
  wrote is kept), waits its turn again, and the record says the numbers. The next try on that host
  comes after 30 minutes, and twice as long after each further one, up to six hours.
- At a number that stayed the host is watched on. When it takes more than twice as long per MiB as when
  the number was taken, three measurements in a row, new copies wait at one fewer. Copies that run are
  not paused then: a long copy that is stopped has to read its source again from the start.
- The manager goes to four at once by itself (`copies_per_host_max` in `POST /api/options`).

*Settings → Copies at once per host* shows what was found for each host and can fix a
number instead ("Always one at a time", "Always 2 at once", …); with a fixed number nothing is
tried. The copies from one Nutanix cluster take turns in the same way, with these numbers for each of
its nodes: its hosts share one storage. A source that names no host (a machine with the agent, Hyper-V)
is never held back.

The datastore of the new VMs and the link to another site begin with four at once. They also take one
more with every 45 seconds in which the copies there hardly wait for them (less than a fifth of their
time) and another machine waits its turn (operations.md, "Per datastore and per site").
Steps: `copy.wait-turn`, `copy.pace`. Built and tested against simulated hosts; the numbers above are
first values, to be checked against real hosts.

## Planning the cutover for a time

On a machine's page, **Plan the cutover…** takes a date and time (`hcimig ctl plan <job> "YYYY-MM-DD HH:MM"`
on the command line). At that time the cutover starts by itself, if the machine is copied and its
source is online. While a copy is still running or the source is offline it waits; if it still cannot
start one hour after the planned time it is not started, nothing is changed, and the record says so.
The same holds for the final copy when the copy before it runs long: it does not start later than an
hour after the planned time, nor after the wave's window. When the last copy will be more than an hour
old by then, what was written since is copied ahead, so that the cutover itself is short.
The plan can be changed or cancelled until then, and cutting over by hand drops it.
The dialog says in which hours least changes on the machine, known from the copies that ran, and gives a word
when the time chosen is among its busiest (`internal/manager/cutovertime.go`; `hcimig ctl plan <job>` without a time).
It also names the jobs that the machine starts by itself about then, and so does the Cut over dialog for now
(`internal/schedule` and `internal/source/scheduled.go` read them on the source, `internal/manager/duejobs.go` works out
which are due). Of a wave and of an application group it says when all of it will be finished, against the end of the
window (`internal/manager/finish.go`).

## Application groups: one service, cut over together

The machines of one business service (a database, its application servers, its web servers) can be put
into an **application group** with a start order, under *Waves → Application groups* or with
`hcimig ctl app-group`. The group is cut over as one order: the sources go off in the reverse of the
start order, no new VM is started until the final copy and adaptation of every machine are good, and
the new VMs start tier by tier. When a machine fails, nothing is started: the group is held and asks
whether to try again, to start the ones that are good, or to give the cutover up (the sources then come
back in start order). After the cutover the whole group can go back to its sources in one order. The whole behaviour, its waiting times and its limits:
[docs/operations.md](operations.md#61-application-groups-one-service-cut-over-together) (ภาษาไทย:
[docs/operations.th.md](operations.th.md)); every step and its way back:
[docs/changes.md](changes.md#52-the-cutover-of-an-application-group).

## Migration report

**Report** stands on *All machines* (with the filter set there), on a wave's, an application group's and a
machine's page. It opens a page that says whether the report is ready to hand over and what is still open,
with two ways to take it: **Open the report** (one HTML file with nothing loaded from elsewhere: print it
from the browser, or save it as PDF there) and **Excel file** (machines, what is left to do, network cards,
disks and the columns for a CMDB, each on a sheet of its own). On the command line:
`hcimig ctl report [<job>] [-o FILE] [--xlsx] [--wave W | --group G] [--lang en|th]`. Per machine the report says what
was migrated from where to where, the options chosen, every copy with its numbers, when the cutover
was and how long it took, the steps of the cutover with the time each took, what the adaptation did
(in sentences) and warned about, whether the HCI tools run, what is left to do, and the job's record.
When a copy compared every block (`hcimig ctl verify <job>`), it says when, how much was compared and
how much differed and was written again. All of it is what the manager recorded; nothing is estimated.

**The plan.** While something is still to be cut over, the same page has **Open the plan**
(`hcimig ctl report --as-plan [<job>] [-o FILE] [--wave W | --group G] [--lang en|th]`): the sheet to have
approved before the cutover. It says when each machine moves, for how long by the copies so far, what
hcimig found that has to be decided or arranged first, what becomes of the old machine, the steps of a
cutover and the way back. It is made from what is set in hcimig; nothing is filled in for it.

**What is open, and marking it as done.** A point is something that a person has to look at or do on one
machine: what the check after the cutover found, a new system that nothing has confirmed, BitLocker to turn
on again. General advice is no point; it stands once under "Good to know". hcimig closes by itself what it
can see, and asks the platform again once a day, and when somebody opens the page, about new VMs that
nothing has confirmed or whose guest tools were not seen. The rest a person marks, one by one or all at once,
with a note; the report then says who, when, and the note. Nobody has to mark anything, and nothing has to be
filled in, for the report to be complete.

Times are written in the time zone of the browser that asks for the report (of the computer that runs
`hcimig ctl report`), and the page says which zone that is; only the lines of the record keep the
manager's clock. What stands on every report is set once under *Settings → Migration report*, all of it
optional: a customer's name and a logo (PNG or JPEG), the project, who prepared it, a remark, who signs, and a
test sheet for the people who use the machines.

**The hand-off record.** For the teams that keep the CMDB, the firewall rules, the backup and the
monitoring, the report's Excel file also has: what the
source platform calls the VM (for VMware also the vCenter's id, the VM's instance UUID and
its BIOS UUID), where it was, every card of the source and of the new VM with MAC address, network and
addresses, whether the MAC addresses were kept, the disks with the bus they ended on, who ordered the
cutover, what was done to the source, and the notes, custom attributes and tags of a VMware VM. For scripts
the same is in two CSVs whose columns never move: one line per machine (`hcimig ctl report --csv`; the
hand-off columns after those it always had) and one line per network card (`hcimig ctl report --cards`);
`--wave W` limits either to one wave. The same record of one machine is `handoff` in
`GET /api/jobs/<id>?handoff=1`. The addresses of the new VM are there once the new system reported them at its
first start (or, through SCP, the fixed address SCP gave the card); until then that cell is empty.
`hcimig ctl machines --csv` gained one column at its end, `source_ref`. The columns and what each
holds: [operations.md, section 8.10](operations.md#810-after-the-wave-the-hand-off-record).

| Part of the hand-off record | Status |
|---|---|
| The record, both CSV files, `handoff` in the API | built; run on the lab (cutovers from VMware and of Linux machines with the agent) |
| The Excel file, the open points and marking them | built; made from the records of 140 machines of the test lab |
| VMware notes, custom attributes, ids | built; read with the VM list in the same call; notes read from a real vCenter 6.7 into the record; custom attributes not run |
| VMware tags (vCenter's tagging interface, `/api` and `/rest` spellings) | built from VMware's reference; read through `/rest` on a real vCenter 6.7 that had no tags in use, so **tags on VMs not yet seen** |
| New VM's addresses from its first-start report (Linux `ip`, Windows WMI) | built; right for Linux machines on the lab; the Windows part not checked |
| Source tags onto the new VM as SCP tags (`carry_tags`, off by default) | built from SCP's document; **not run against a real SCP** |
| Notes into an HCI or SCP description, Hyper-V notes, Nutanix categories | not built |

## Sangfor HCI as a source

*Add a machine → Sangfor HCI VM*: sign in to the HCI (the same sign-in as an HCI destination; one HCI
can be both), pick a **powered-off** VM and press **Add**. The manager then, by itself:

1. writes down the VM's CD drive (`ide2`), boot order and power state, in the manager's state, before it
   changes anything;
2. puts its boot image on the datastore that holds the VM's configuration (uploading it if HCI does
   not have it);
3. puts the image in the CD drive and sets the boot order to CD first (one edit; every other setting is
   sent back as HCI reported it, and HCI's answer is compared afterwards, setting by setting: one that
   is different is named on the VM's card, what HCI writes by itself is not);
4. starts the VM. The image asks the manager what it is, gets **source** and reports in as a SOURCE
   (disks opened read-only). Set up its migration as for any powered-off machine.

**A Windows without HCI's tools** is not started before a person has said so. HCI does not tell whether
its disk is on VirtIO or on IDE, and with the edit in step 3 it can move the disk from VirtIO to IDE: a
Windows that ran on VirtIO may not start then, and HCI refuses the way back until its tools are in the
system. The console asks, and `hcimig ctl batch` wants `--disk-may-move`; the name is recorded. The agent
in the running Windows and the way through SCP do not edit the VM to read it. What became of the disk is
on the VM's card once the image runs ([changes.md](changes.md), 3.4).

When the migration is **finished or deleted**, or the source is removed, the manager powers the VM off
again (only if it started it), puts the CD drive and the boot order back, reads them again to check,
and says on the VM's card what it changed and what it put back. A failure half-way leaves the card
saying what is still changed, and **Put back again** repeats it; after a restart of the manager the
work it was doing is finished or put back. The sign-in cannot be removed while one of its VMs is not
put back.

**Put back now** does it also between two copies of a migration that is not finished, for example when
the VM is needed for the day. The migration stands: it says that its VM was put back, starts nothing by
itself, and a cutover planned for it is reported before its time. Add the VM again (shut it down first)
and the migration goes on with it; a copy that was waiting starts by itself, and the next copy compares
everything. It is refused while a copy runs, and from the order to cut over until the cutover is over:
also while the cutover waits to begin, and while the new VM waits to be started. A VM without a
migration leaves the list of sources when it is put back.

Never listed and never touched: the VM the manager runs in, and the new VMs hcimig made. Refused: a
running VM (shut it down first; to keep it running, clone it in HCI and add the clone; copying a running
HCI VM is not built), a VM without a CD drive or network card. The new VM of an HCI source cannot keep
the source's MAC addresses (the manager tells the two apart by them).

When HCI's VM list (`GET /vapi/extjs/cluster/vms`) fails, the console offers to add a VM by its ID (the
number after `vmid=` in the VM's address in HCI), which uses only calls the destination driver makes too.
What has run on a real HCI is in the table under [Status](#status--read-this-first).

## What the guest adaptation does (final pass only)

Script: `bootimg/rootfs/usr/lib/hcimig/finalize.sh`, readable and editable on site.

- Linux: checks each kernel's initramfs for the virtio and IDE/AHCI drivers; the drivers that one
  lacks are added to it from the guest's own modules, or it is built anew with the guest's own tool
  (dracut / update-initramfs / mkinitrd / mkinitcpio / mkinitfs); before the new VM starts, that is done
  for the kernels that the guest starts by default, and its first start does it for the others where
  it can (systemd, dracut or update-initramfs, and a manager that hears of it); the new VM gets a VirtIO disk and
  VirtIO network cards when the kernels the guest starts by default (the newest, and one GRUB's
  default or saved entry names; not one without a ramdisk that no entry of the boot menu names, as an
  update that found /boot full leaves it) carry the drivers; an older kernel that has them nowhere (not built
  in, no module file) does not hold the new VM back on IDE and
  e1000, and is named in the record as one that would not find its disk there (when its config and
  ramdisk are still in /boot, the platform's tools installer refuses while it is there: on Debian and
  Ubuntu, files of it that no package owns are moved to /var/backups/hcimig-leftover-kernel-<version>/
  (nothing deleted, no package script run); otherwise the record gives the command); sets the
  guest's tool to put these drivers into later ramdisks too; replaces `/dev/sdXN` style
  references in `fstab` and the boot loader by `UUID=`; pins network interface names to the new MAC
  addresses; keeps SELinux labels on the files it touches.
- Windows: sets the inbox IDE/AHCI drivers to start at boot in the offline registry (and the critical
  device entries XP/2003 need); puts the VirtIO disk driver from HCI's tools image into Windows; reads
  what was set by hand on the old adapters from the offline registry (addresses, routes, IPv6, DNS and more)
  and, when it is certain which new card it belongs to (addresses per card from an agent inside the source,
  the card's MAC address in Windows 10 and later, its place in the VM, or one card and one fixed
  configuration), has it set again on the new card at the first start; otherwise
  the record lists them to type. One one-time service (system account, no sign-in) does both at the
  first start: the network settings first, then the HCI tools install; each part can be switched off
  in Settings. The original SYSTEM hive is kept as `SYSTEM.hcimig-bak`.
- An encrypted volume (BitLocker, LUKS) read through the platform or by the boot image is copied as it
  is and cannot be adapted: the record says so and what to do (BitLocker: the recovery screen at the
  first start is expected; or suspend BitLocker on the source before the final copy and resume it on
  the new VM). The Windows agent reads BitLocker volumes through a shadow copy: they arrive decrypted
  and are adapted, and the record, the report and the machine's Clean up say to turn BitLocker on again
  on the new VM. The Linux agent reads the raw device: LUKS volumes arrive encrypted. See
  [after-migration.md](after-migration.md), section 11, and the status table above.
- The new VM gets a virtual TPM 2.0 of its own when the source has one, or when the machine's setting
  asks for one (Sangfor HCI "Enable TPM 2.0", SCP likewise). It is a new, empty TPM: the keys of the
  source's TPM do not move. What of it has run on real systems: the status table above.
- UEFI: installs the fallback loader `EFI/BOOT/BOOTX64.EFI` when missing, because firmware boot
  entries do not travel with a disk.
- GPT: moves the backup header when the new disk is larger.
- A partition table made for sectors of 4096 bytes is written for the new disk's 512, unless Windows' partitions are on it.
- Windows XP / Server 2003: the boot sector gets the disk geometry of the new VM's BIOS, by which the first part of the
  loader finds `ntldr`.
- The copy of the hcimig agent that came along with the source's disks is removed from the new VM
  (exactly the files the agent reported; see *Removing hcimig*), unless the job keeps the agent.

Each step is independent; one that cannot be applied prints a `WARN` line and the rest still run.

What is different on the new VM afterwards, what to check and do by hand, and the HCI tools with their automatic install on or off: [docs/after-migration.md](after-migration.md) (ภาษาไทย: [docs/after-migration.th.md](after-migration.th.md)).

Every change hcimig makes on sources, platforms and new VMs, the overrides, and how OS and application teams audit them: [docs/changes.md](changes.md) (ภาษาไทย: [docs/changes.th.md](changes.th.md)).

## Removing hcimig

hcimig removes what it put anywhere, by itself, and says so on the machine's page (**Clean up** on a
finished machine). Only what a program reported creating is removed: nothing is found by pattern,
nothing above those paths is touched, and a symbolic link is never followed out of where it belongs.

| Where | What hcimig put there | How it goes |
|---|---|---|
| Source machine with the agent (Linux, Windows) | the program you downloaded (`hcimig` / `hcimig.exe`, where you ran the command); its log spool `log-spool-*`: the Linux service's in `/var/lib/hcimig` beside its node file, an install run's in `~/.cache/hcimig`, on Windows in `%LOCALAPPDATA%\hcimig`; on Windows `%ProgramData%\hcimig` (shadow copy bookkeeping, normally empty) | At cutover, before the source is shut down (setting *Remove the agent from the source after cutover*, on by default), or **Remove agent** on the machine page at any time. The program file is deleted (on Windows by a small helper that waits for the agent to exit, or at the next restart when that helper cannot start: the page says which); in the spool only the spool's own files; the folders only when empty. A copy that is running is never interrupted: the agent refuses and says so |
| The new VM | the same files, copied with the disks | During the guest adaptation of the cutover (step `finalize.agent-cleanup`), same setting: the paths the agent reported, the agent's start-up entry (Linux: the `hcimig-agent.service` unit or the `# hcimig-agent` line in `rc.local`; Windows: the `hcimig-agent` scheduled task, its file and its registration in the offline SOFTWARE hive) and `log-spool-*` folders in hcimig's own cache folders (`~/.cache/hcimig` of each user, `/tmp/hcimig`, `/var/tmp/hcimig`, `/var/lib/hcimig`; on Windows `AppData\Local\hcimig` and `AppData\Local\Temp\hcimig` of each profile and of the system account, `Windows\Temp\hcimig`); a program must be a regular file named `hcimig*`, a folder must be named `hcimig*` (or be a `log-spool-*` inside one) and goes with its contents, which are hcimig's own; links are resolved inside the guest only (never on NTFS), never into the boot image's `/dev`, `/proc`, `/sys`, `/run`; Windows paths only on the system volume. With the setting off the agent's copy stays, without what it had noted on the source (its record of stopped services and its log spools; on Windows also its notes on shadow copies and on the kernel's trace). Problems are warnings; the adaptation never fails because of them. Tested with `scripts/test-finalize-agent-cleanup.sh` |
| VMware, Hyper-V and Nutanix VMs read without an agent | nothing inside the VM; a temporary snapshot or checkpoint per copy (Nutanix: also temporary disk images); on VMware, unless switched off in *Settings*, changed-block tracking switched on in the VM's settings | Each snapshot/checkpoint (and Nutanix image) is removed after its copy (`source.snapshot-remove`). Changed-block tracking is left on: switch it off in vSphere if it is not wanted |
| The new VM's CD drive | the hcimig boot image | Detached when the VM is switched to its own disk at cutover (HCI destination; the manual destination says to do it) |
| A source VM on HCI (*Sangfor HCI VM*) | the boot image in its CD drive, CD first in its boot order, powered on; the image file on the datastore | Put back when its migration is finished or deleted, when you choose **Put back now**, or when the source is removed: powered off (only if hcimig started it), CD drive and boot order as they were, checked by reading them again. The card on *Add a machine → Sangfor HCI VM* lists each change and whether it is put back; **Put back again** repeats a failed one. The image file stays on the datastore (it is the same file new VMs start from) |
| Hyper-V host | `hcimig.exe` where the command ran, its readers' log spools in `%LOCALAPPDATA%\hcimig`, the host service's task and files, the record of reference points (`hyperv-refpoints`) and the reference points themselves on the VMs it read | **Remove** on the host (*Add a machine → Hyper-V VM*): refused while a copy runs through the host (*Stop this copy* first, if it must go now); otherwise its readers stop (each removes its checkpoint), every reference point hcimig keeps is removed (one that cannot be is named in the record), the host agent deletes its files as above and the manager forgets the host |
| VMware site with a collector | the collector VM, its ISO `[datastore] hcimig/hcimig-collector-xxxx.iso` (after an update `hcimig-collector-xxxx-<hash>.iso`) | **Remove** on the vCenter/ESXi: the VM is deleted, then exactly that ISO file, then the `hcimig` folder if nothing else is in it |
| A source that was never set up | the agent | **Remove agent and forget** when it is connected; plain **Forget** (nothing is sent to it) when it is not |

A source the manager cannot reach is never a silent leftover: its page says so and shows the one
command to run on it by hand, the same removal without a manager:

```sh
sudo /path/to/hcimig agent --uninstall --log-spool /var/lib/hcimig/log-spool-xxxxxxxxxxxx   # the Linux service's spool
& 'C:\Users\admin\hcimig.exe' agent --uninstall --log-spool 'C:\Users\admin\AppData\Local\hcimig\log-spool-xxxxxxxxxxxx'   # PowerShell as Administrator
```

It prints what was removed, not found or left, and exits 1 when something was left.

```sh
hcimig ctl node uninstall web01            # remove the agent from a source (waits for its answer)
hcimig ctl node uninstall idle-box --forget   # ... and forget a source that has no migration
hcimig ctl node uninstall HV-BKK-01        # remove the host agent from a Hyper-V host
hcimig ctl create --source web01 --keep-agent  # keep the agent after cutover
```

An agent that sends image files (`--image`) and readers started by a collector, a Hyper-V host or the
manager install nothing on the machine being migrated and are never removed this way.

An image source is known by its files: their paths on the computer that sends them, their sizes, the time
they were last written, and what the disk in them calls itself in its partition table. The same file, not
written since, goes on with its migration when it is sent again under the same name. A file that was
written again is a new source, because it may hold another machine now: leave the agent running when you
want to send a newer export of the same machine to the same new VM. (An agent from before 2026-12-25 does
not say this; an image it sends is always a new source.)

Run on the lab: the removal from Linux and Windows sources and from the new VM at the cutover.
**Not yet verified:** the Windows fallback that deletes the program at the next restart when the helper
cannot start, and deleting a collector's ISO file on a real vSphere datastore (tested against a fake
vCenter and ESXi).

## Logs and troubleshooting

Running a migration of thousands of VMs (planning, sizing, accounts, mapping rules, waves, SCP, the cutover
night, upgrades, backup, troubleshooting by symptom): [docs/operations.md](operations.md) (ภาษาไทย: [docs/operations.th.md](operations.th.md)).

Nothing to set up: every component records what it does as events (see the step table above) and
the managed ones send them to the manager, which keeps one file per job.

- **Console**: a failed machine says *Stopped at: &lt;step&gt;* with the error in plain words, and has a
  **Download diagnostics** button (also on the machine page). The machine page shows every step with
  its result, duration and where it ran.
- **Bundle** (`hcimig-<machine>-<date>.tar.gz`): `steps.txt` (read this first: each step, start,
  duration, result, first error), `trail.txt` / `trail.jsonl` (every event; past 200 MB only info and
  above), `job.json` (with the manager's settings), `nodes.json`, `manager-tail.jsonl` and
  `nodes-tail.jsonl` (the manager's own events and the job's nodes' events from 10 minutes before the
  job until 10 minutes after it ended, or now: the newest 30 MB each), `versions.txt`, `README.txt`. It contains host names, addresses and disk
  layouts, never passwords, tokens, tickets or cookies.
- **Everything in one file** (when you do not know which machine, or the trouble is the manager itself:
  sign-in to HCI/vSphere, a destination, a node that never appears, the public listener): the download
  icon in the console header, *Settings → Troubleshooting*,
  `GET /api/bundle` or `hcimig ctl bundle` without a job. `hcimig-manager-<date>.tar.gz` holds the
  manager's events of the last 24 h (at most 20 000; routine reads by the console are not logged), the
  copy log of every machine that wrote in those 24 h (`machines/<name>-<id>/` with `steps.txt`,
  `trail.txt` and `job.json`: the 50 that wrote last, `machines-omitted.txt` names the others; one
  machine's whole history and its `trail.jsonl` are in that machine's own bundle), each node's own log, a redacted `state.json`
  (nodes, jobs summary, destinations, connections without logins, WAN settings without join codes, size
  and free room of the data disk),
  `versions.txt` and `README.txt`. Host names and addresses, no passwords or tokens.
- **Manager**: `<data>/logs/job-<id>.jsonl` (everything about a job, from every component, in arrival
  order), `manager.jsonl`, `node-<id>.jsonl`. 20 MB files, 500 MB in all (`--log-cap-mb` or
  `HCIMIG_LOG_CAP_MB`; without either at most two fifths of a small data disk, and less while that disk is short of
  room, but 64 MB at least; the audit record `audit.jsonl` is outside this and keeps ten older files of its
  own); the oldest logs of finished or removed jobs go first, then rotated manager and
  node files, then, only if still over, the oldest rotated files of running jobs, from the job with the
  most log first (the current file of a running job is never deleted; when only those are left the
  manager warns once an hour, step `logs.cap`). Directory 0700, files 0600. The console output looks as
  before (`HH:MM:SS message`).
- **Times**: the trail shows each event on the manager's clock. Nodes send their own clock with each
  batch; a node's time is corrected by how far its clock is off, `(clock -10m)` marks a node 2 minutes
  or more off, and the manager warns once (step `node.clock`). The job's short log, details such as
  "trying again at 23:15 UTC+07:00", `trail.txt` and `steps.txt` use the zone set in *Settings* (UTC
  without one) and say which; `hcimig ctl job` and `hcimig ctl trail` print times in the zone of the
  computer they run on and say so in their header. `p<N>` in a trail line is the pass (`p0`: before the
  first copy).
- **Agent log on the machine**: a source agent also writes a readable log next to its spool,
  `agent.log` (4 MB, two old files kept; `--log-file FILE`, `HCIMIG_LOG_FILE`, `off`). `hcimig logs`
  on the machine shows where it is, its last lines and how many events still wait for the manager.
- **Nodes**: events wait in memory and are sent every 2 s (at once on a warning or error) in batches of
  at most 500 events / 256 KiB; the manager drops duplicates, so after a broken connection a node
  simply sends again. Logging never waits for the network.
  - Memory buffer: 5000 events and 16 MiB (`HCIMIG_LOG_BUFFER_EVENTS`, `HCIMIG_LOG_BUFFER_MB`).
    When it is full while the manager cannot be reached, debug events go first, then info; warnings,
    errors and step start/end events are kept until nothing else is left, and one
    *N events dropped* event marks the gap.
  - Source agents also keep a spool on their own disk until the manager has the events, so a long
    outage or an agent restart loses nothing: 64 MiB, beside the node file for the agent's service on
    Linux (`/var/lib/hcimig`, root's own), else in the user cache directory (`--log-spool DIR`,
    `--log-spool-mb N`, `--no-log-spool`, or `HCIMIG_LOG_SPOOL_DIR`, `HCIMIG_LOG_SPOOL_MB`,
    `HCIMIG_LOG_SPOOL=off`). A spool folder that is a link, belongs to another user, can be written by
    others, or lies in a folder others can change is not used: the events stay in memory and the agent
    says so. A service of an earlier version kept its spool in `/tmp/hcimig` (systemd) or
    `/root/.cache/hcimig` (rc.local); the first start of this build moves its waiting events beside the
    node file, or leaves a folder that is not root's alone untouched and says so in the record.
  - The boot image never writes logs to the machine's disks: memory only. It ships everything before
    it reports the final pass and when its service is stopped (at most 10 s each).
  - `--log-json FILE` (or `HCIMIG_LOG_JSON`) additionally writes every event to a local JSONL file.
- **Secrets** are masked before an event is stored anywhere: registered values (admin token,
  enrollment secret, job tokens, node secrets, platform passwords, HCI CSRF token and ticket) wherever
  they appear, and anything after `token=`, `--token`, `--enroll`, `HCIMIG_TOKEN=`, `password`,
  `Authorization:`, cookies and similar, quoted values whole. Fields whose name has a secret word in it
  (password, token, secret, key words such as `sk` or `psk`, session, cookie and the like) are
  dropped; yes/no values and counts are kept (`password_set: true`, `pass: 3`).

## Security

The full picture for a security reviewer (what is stored where, what leaves the manager, roles, sign-in
protection, hooks and notifications): [security.md](security.md). In short:

- Data and control are TLS. Certificates are self-signed and not trusted by themselves: both ends
  prove they know the job token with an HMAC that also covers the certificate fingerprint, so an
  interceptor with another certificate fails. Nodes pin the manager's certificate fingerprint.
- On the command line, passwords are read from environment variables only and are never stored;
  destination settings refuse to save anything that looks like a secret and take the *name* of an
  environment variable instead. Platform sign-ins typed into the console are kept on the manager's data
  disk by default, in `signins.json`, encrypted with a key in `signins.key` on the same disk (both
  0600, never in the manager's state, a log or a bundle): whoever can read the whole data disk can recover
  them, so use an account made for the migration. *Settings → What this manager keeps* turns this off.
- The source's disks are only ever read. What hcimig does change on a source: the agent program and its
  log spool (Linux, Windows; removed after cutover unless kept), a freeze of the filesystems during the
  final pass when chosen, temporary snapshots or checkpoints, changed-block tracking switched on in a
  VMware VM's settings (unless switched off in *Settings*), and a shutdown after cutover when chosen. The
  receiver refuses a disk that is mounted or in use. With `--all-disks`, as the boot image starts it, it leaves
  disks on USB alone except those named with `--usb-disk`.
- The admin token (`<data>/admin-token`) and the state (`<data>/state/index.json`, one file per job
  under `state/jobs/` and per node under `state/nodes/`) are mode 0600 in a 0700 data directory. Join
  codes are kept only as hashes. Sign-in with a wrong password or admin token is locked out per address after 5 failures.
- **Console sign-in.** The console password is stored in the manager's state as PBKDF2-HMAC-SHA256 (210 000
  iterations, 16-byte random salt, parameters stored with the hash), compared in constant time. Sessions
  are random ids kept in memory (cookie HttpOnly, Secure, SameSite=Strict, 12 h); *Sign out* ends the
  session on the manager, a password change ends every other session, a reset ends all of them; a
  manager restart signs everyone out. The setup code (8 digits) exists only while no password is set: in
  memory, in `<data>/setup-code` (0600, for the boot console) and on the terminal that started the
  manager; never in the API, the trail, the state or a bundle. Wrong setup codes count towards the
  per-address lockout, and after 20 wrong codes from anywhere the code is replaced. Whoever can write the
  data directory can reset the password (`<data>/reset-password`): that is the manager's own machine.
- **Console certificate** (*Settings → Secure address*): a PEM certificate and key are checked (key
  matches, not expired, names) and served to browsers at once; the key is `<data>/console-key.pem`
  (0600), never in the API, the state, the trail or a bundle. hcimig's own programs (agents, destination
  VMs, collectors, Hyper-V hosts, `hcimig ctl`) keep getting the built-in certificate they pin, on the
  same port: they offer no ALPN in their TLS hello, browsers always do. The public listener and the relay
  always use the built-in certificate.
- Machines at other sites: see the threat model under *Machines at other sites*.
- Logs and diagnostics bundles are redacted (see *Logs and troubleshooting*).

## Layout

```
cmd/hcimig/          one binary: agent, receiver, manager, collector, hyperv-host, ctl
internal/trace/      events, spans, redaction, buffer, spool, shipping to the manager
internal/proto/      framing, TLS, token handshake
internal/transfer/   sender and receiver engine
internal/source/     local disks: Linux (raw + freeze), Windows (raw + VSS)
internal/vmware/     agentless vSphere source; placing, creating and deleting a collector VM
internal/hyperv/     agentless Hyper-V source: PowerShell on the host, checkpoints
internal/nutanix/    agentless Nutanix AHV source (Prism Element)
internal/scp/        Sangfor SCP: destination calls and the agentless source
internal/track/      records of what a source wrote since the last copy (wintrack: Windows)
internal/vhdx/       read-only VHDX/VHD reader (fixed, dynamic, differencing)
internal/platform/   the table of source platforms and their support level
internal/collector/  supervisor of readers: a collector at a VMware site, or a Hyper-V host
internal/receiver/   destination disks and the finalize hook
internal/manager/    state, pipeline, scheduler, relay, web console
internal/dest/       destination drivers: manual, hci (direct Sangfor HCI), scp
bootimg/             boot image: Dockerfile, units, console menu, finalize.sh
scripts/             containerized Go, QEMU rehearsals
```
