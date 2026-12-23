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
QEMU rehearsals. State of 2026-12-11.

| Part | State |
|---|---|
| Transfer engine (hash delta, resume, compression, rate limit, TLS + token auth) | Tested (unit tests + rehearsals) |
| Boot image (BIOS and UEFI, RAM-only, console menu with static IP / VLAN tag / bond / DHCP retry / LLDP) | Boots and receives under BIOS and UEFI in QEMU. LLDP display, a tagged port and LACP not yet seen against a real switch (`docs/hardware.md`) |
| Linux agent, including filesystem freeze with auto-thaw guard | Run inside live systems: Debian 12 (live pass from the raw disk, then a frozen final pass; the system thawed and the copy booted cleanly at the frozen point in time; killing the agent while frozen: the guard thawed the system), Rocky Linux 9.6 (UEFI, LVM, SELinux enforcing), CentOS 6.6 (no systemd; LVM and md RAID sets), and Ubuntu 16.04 to 26.04 and Red Hat Enterprise Linux 9.4 among others (the whole list is under *Supported platforms*). Not yet run with the agent: a running Btrfs system, Debian 13, a RHEL-family 10 |
| Guest adaptation on Linux (initramfs, device names, NIC names, UEFI fallback loader) | Run on real guests that then started on HCI: Debian 12 (BIOS and UEFI), Ubuntu 16.04 to 26.04 (LTS releases), Red Hat Enterprise Linux 9.4, Oracle Linux 9.4, Rocky Linux 9.6 and AlmaLinux 9.9 (dracut), CentOS 7 and 6.6, CentOS 5.4, 4.8 and 3.9 (mkinitrd, kudzu), Fedora 45 and openSUSE Leap 16.0 on Btrfs (as cold copies, BIOS and UEFI). SUSE Linux Enterprise 12, 15 and 16.1 on Btrfs (agent). **Not yet run:** mkinitcpio (Arch), Secure Boot, unified kernel images / systemd-boot |
| Windows agent (VSS shadow copies, raw disk) | Run on the lab: Windows Server 2019 (UEFI), Windows Server 2022 (the whole path several times, write tracking under load), Windows Server 2008 R2 SP1, 2016 and 2025, Windows 7 SP1, Windows 8 and 8.1 Pro, Windows 10 22H2 and Windows 11 24H2, each migrated to HCI with the agent. A copy takes one shadow copy set of all volumes with the applications' VSS writers (a shadow copy per volume is what it falls back to), and a person can name services to stop before the final copy: **run on the lab** on a Windows Server 2022 domain controller with SQL Server Express under load (one set with Active Directory's and SQL Server's writers at every copy; SQL Server stopped before the final copy; every confirmed commit on the new VM). BitLocker volumes read this way arrive on HCI decrypted and the system is adapted (run on the lab). Write tracking (ETW) stays "checked": a compare of the whole disk comes before each cutover. Not yet run with the agent: Server 2012, 2012 R2, a 32-bit agent. Windows older than 7 / 2008 R2 cannot run the agent and is migrated switched off (see *Build*) |
| Guest adaptation on Windows (inbox IDE/AHCI boot-start in the offline registry, VirtIO driver from HCI's tools image) | Run on the lab: Windows Server 2022 (BIOS), Windows Server 2019 (UEFI) and Windows 7 SP1 started on HCI from a VirtIO disk; **Windows Server 2003 R2 SP2 (32-bit)**, sent as a disk image file, started from a VirtIO disk with the driver put in offline (the platform's tools do not install by themselves on it). One early run asked for a disk check afterwards (cause not established) |
| VMware agentless source (snapshot, read over HTTPS, CBT for what changed between copies; as a list of unused areas only when switched on) | Run on the lab (ESXi 6.5, directly and through vCenter 6.7): sign in, list VMs, inventory, cold read of a powered-off VM, live read of a running VM from a temporary snapshot (interrupting the pass removed the snapshot); Ubuntu and Windows Server 2022 migrated whole and started on HCI; a running VM's later copies read only what changed-block tracking named (the compare of the whole disk before the cutover found nothing missed); a powered-off VM's unused areas skipped; the final copy of a VM shut down before it reads only what changed-block tracking names. **Not yet verified: quiesced snapshots.** ESXi 7 and later refuse a running VM's disks over HTTPS (seen on ESXi 8.0.3, HTTP 500): such disks are read over NFC (port 902). Run so far on a real ESXi 8.0.3: the read itself (a running VM's base disk frozen by a snapshot, opened read-only and read by offset); **not yet a whole migration that way** |
| Manager, relay, schedule, one-click cutover, web console, `hcimig ctl` | Tested end to end with the manual destination |
| Collector at a VMware site (a small VM that reads the VMs there, see *VMware site on a slow link*) | Tested against a fake vSphere (vCenter and ESXi shapes) and with a real `hcimig collector` process enrolling with a local manager. Since then deployed through a real vCenter 6.7 (image upload, VM creation, start, enrolment) and used for full migrations. A collector updated itself to the manager's newer build on the lab and took its VMs back. **Not verified: distributed port groups, a collector restarted in the middle of a copy** |
| Destination driver for Sangfor HCI, direct (no SCP) | Run end to end against a real HCI 6.12.0 through the manager: sign in, list datastores/networks/ISOs, pre-check, upload of the boot image to the destination's datastore when the destination is saved, create the VM (boot disk first, CD-first boot order, VirtIO disk while it copies), start it from the ISO, then power off, empty the CD drive and switch to disk boot (VirtIO when the migrated system carries the driver, IDE otherwise). Run on the lab as well: UEFI VMs (they stay UEFI through the cutover), several disks (up to five), the source's MAC addresses kept (`--keep-mac`, a Linux VM), a virtual TPM 2.0 on the new VM when the machine's setting asks for one. VirtIO network cards (while copying, and after the cutover when the system has the driver) are built and not yet recorded as proven on their own |
| Hyper-V agentless source (`hcimig hyperv-host` on the host, checkpoint, pure-Go VHDX/VHD reader) | **Tested on one real host** (Windows Server 2022 with the Hyper-V role, nested on the lab; VM configuration version 10.0). Run there: generation 1 and generation 2 Linux guests (Debian 12, AlmaLinux 9.9) and two running Windows Server 2022 guests under steady writes, generation 2 (UEFI, Secure Boot, two SCSI disks) and generation 1 (BIOS, one IDE disk), migrated whole: application-consistent checkpoints, every copy after the first read only what Hyper-V reported as written (on each disk, across a restart of the guest), the compare of every block before each cutover found nothing missed, cutovers of 1 to 2 min, the new VMs started on VirtIO disks with every checksum equal. A source with "shut down" chosen is shut down before the final copy (the new VM held its last write; a cutover stopped on purpose started it again); "disconnect" before the final copy; a Windows Server 2022 domain controller with SQL Server Express under load, cut over with the source shut down first (a cutover held before the start keeps such a source off, and is not let go on when the source was started by hand). The host agent as a service: install, restart of the host, a killed service, removal, and updating itself when the manager is updated. A copy paused or stopped part way goes on at the next copy from its kept reference point; a reference point removed by hand makes the next copy compare the whole disk and say why; reference points left over from earlier copies or jobs are listed by the host check and removed by `hcimig ctl check <connection> --remove-left-over` (other products' points stay). **Not run:** a failover cluster or disks on shared storage, another host version (the check on the host says "not tested with this Windows version" there), older Windows guests read this way, the host service stopped in the middle of a copy on a Windows guest. A `.vhd` disk whose change tracking id Hyper-V does not accept is compared whole at every copy. Open: a checkpoint merge that Hyper-V itself fails (seen once on a Linux guest). Also tested without Hyper-V: the VHDX/VHD reader byte for byte against images made by qemu-img, and the PowerShell answers through a fake host |
| Sangfor HCI as a source (*Add a machine → Sangfor HCI VM → HCI only*: the manager starts a powered-off VM from the boot image and puts it back afterwards) | **Run on the lab** on HCI 6.12 with Windows XP SP3, Vista SP2 and Server 2008 VMs (one disk, BIOS): list, add, start, report in, migrate, put back (off, its own CD and boot order; it started from its own disk afterwards). Tested against a simulated HCI only: a failure half-way, a manager restart. A VM can also be added by its ID. A running VM is refused: it must be shut down first (no clone or snapshot call is built) |
| Nutanix AHV agentless source | **Tested on one real cluster** (AOS 7.3.0.6: a running Windows Server 2022 VM, BIOS, one 200 GiB disk, migrated whole and read by a collector on the cluster). Built from Nutanix's published API (Prism Element; each copy takes a snapshot and reads it through a temporary volume group over iSCSI, else temporary disk images, all removed afterwards). By default (the machine's setting "Track changes with a protection domain" = Automatic; job param `nutanix_pd`: `auto`, `existing`, `off`) a VM that is in no protection domain gets one of hcimig's own, holding only it, and each copy reads a local snapshot of it so later copies read only the regions changed since the last one; the domain is removed when the job is done or deleted (see changes.md 3.3). Proven on that cluster: the first copy read only the 46 GiB that hold data, later copies took 50 to 74 s for what was written in between, and the compare of the whole disk before the cutover found nothing missed; so this record is trusted by default (no compare before the cutover; "checked" can still be chosen). Not yet run: a VM already in a protection domain (`existing`: stays "not proven", a compare comes before its cutover), disks in several storage containers, Linux guests, UEFI |
| Machines at other sites (public listener, join codes, relay through one port, proxy, automatic retry) | Tested in one process with real sockets (a forwarder standing in for NAT, the link cut mid-pass and during the guest adaptation, an HTTP CONNECT proxy). **Run on the lab through a real address translation** (Sangfor SCP 6.12 tenant networks; the manager reachable from outside only at TCP 443 of a mapped outside address): a Windows agent source enrolled with a join code, a 40 GiB first copy through the relay with the path taken away twice mid-copy (each time the copy went on where it had stopped), cutover, the migrated Windows up; a Hyper-V host's service installed with a join code, a Linux VM (UEFI, two disks) copied through the relay and cut over; a new VM made by the manager through SCP in a network that cannot reach the manager's inside address, reporting in through the public port, cut over and handed to the tenant; a second tenant as a second customer, the first tenant's machines untouched; a collector at a VMware site joining through the public port with a one-time reader code. **Not run:** the internet itself (loss, delay, idle timeouts), a proxy device, a VMware site the manager cannot reach at all (the manager signs in to vCenter itself: not built), a running VMware VM across such a path (see *Machines at other sites*) |
| Sangfor SCP as a destination (a tenant, group, network and quota in SCP; the new VM is created on the pool's HCI and handed over to SCP at the cutover) | Run on a real SCP 6.12.0 on the lab: sign-in with keys, pools and what each needs, Linux and Windows VMs handed over into a tenant with a VPC subnet and fixed IP, and without a tenant. Not run yet: a classic (non-VPC) network, a second pool |
| Auto-install of Sangfor guest tools (vmTools) at the first start | Proven on HCI for Ubuntu 22.04 and for Windows Server (tools reported by HCI two to four minutes after the first start, nobody signed in). Linux without systemd (through `rc.local`): run on the lab on CentOS 6.6 |
| The old platform's guest tools (VMware Tools, open-vm-tools) taken out of the new VM | Run on the lab: Linux, open-vm-tools removed on Red Hat Enterprise Linux 9.4 and Ubuntu 20.04, 22.04 and 26.04, VMware Tools (tar install) on CentOS 7 (kept, and said so, where the system's own packages depend on it: Ubuntu 16.04 and 18.04 server); Windows, VMware Tools 11.1.1 removed by itself at the first start of a Windows Server 2016. Linux: removed during the adaptation with the system's own package manager. Windows: uninstalled at the first start by VMware's own uninstaller, without a restart. On by default; Settings or `remove_old_tools=off` keeps them. The source is never changed. See [after-migration.md](after-migration.md), section 5.5 |
| Windows static-IP restore (fixed IPv4 settings set again on the new card at the first start, when the card is certain) | Run on the lab: Windows Server 2022 with two cards, on e1000 and on VirtIO cards, got both fixed settings back at the first start by itself and reported it to the manager; Windows 7 with one card. Not yet run: Server 2008 R2 / 2012, a Windows read without the agent |
| Application groups (the machines of one service cut over as one order: sources off in reverse start order, no new VM started until every final copy is good, start by tier; a hold with "start the ones that are good" or "give up") | **Run on the lab** with a three-tier service (PostgreSQL, an application, nginx) on three Rocky Linux 9.6 machines with the agent and a client recording what was confirmed: the order, the start by tier, give up, try again and start the ones that are good; with writes kept paused until the sources are off (a group's default) no confirmed request was lost. Tested against the manager's test platforms as well (a manager restart in the middle, scope, 200 groups of 10 machines). Not yet run: machines read without an agent in a group, a manager restart in the middle, an SCP member. The waiting times are first values (`docs/operations.md` 6.1) |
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
started from the boot image.

| Source route | Status |
|---|---|
| Linux agent (inside the guest; kernel 2.6.32 and newer) | Tested on Debian 12, Ubuntu 16.04, 18.04, 20.04, 22.04, 24.04 and 26.04, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 and 7, Oracle Linux 9.4 (UEFI, UEK), Anolis OS 8.9 and openEuler 24.03 LTS-SP2. Other distributions not yet run with the agent |
| Windows agent (inside the guest, VSS; Windows 7 / Server 2008 R2 and newer) | Tested on Windows Server 2008 R2, 2016, 2019, 2022 and 2025, Windows 7 SP1, Windows 8 and 8.1 Pro, Windows 10 Pro 22H2 (UEFI) and Windows 11 Pro 24H2 (UEFI, vTPM). Not yet run on 2012 or 2012 R2 (Server 2012 R2 is run as a disk image file, without the agent) |
| Cold boot ISO (SOURCE mode) or a disk image file, any operating system, **also those too old for the agent** | Tested in QEMU and on HCI: Ubuntu, CentOS 3.9, 4.8 and 5.4, Windows XP SP3 and Vista SP2 from the ISO; Windows Server 2003 R2 SP2, Fedora 45 and openSUSE Leap 16.0 as image files. The machine is off for the whole copy |
| VMware agentless (manager reads vCenter/ESXi) | Tested against a real ESXi 6.5 and vCenter 6.7; finished copies of Ubuntu and Windows Server boot on HCI |
| VMware through a collector at the VMware site | Deployed through a real vCenter 6.7 and used for full migrations to HCI 6.12 |
| Hyper-V agentless (`hcimig hyperv-host` on the host) | Tested on one real host: Windows Server 2022, running Windows Server 2022 and Linux guests of generation 1 and 2. Not run: a failover cluster, other host versions (see *Status*) |
| Nutanix AHV agentless (sign in to Prism Element) | Tested on one real cluster: AOS 7.3, a running Windows Server 2022 VM |
| Sangfor HCI VM → HCI only, powered off (sign in to HCI; the manager starts the VM from the boot image) | Tested on the lab with HCI 6.12 only: Windows XP SP3, Vista SP2 and Server 2008, one disk each, BIOS. Running VMs are refused |
| Sangfor HCI VM → HCI with SCP, running (sign in to SCP; SCP and HCI 6.11.3 or newer) | Tested on the lab with SCP 6.12.0 only: a running Rocky Linux 9 and a running Windows Server 2019, one disk each, nothing in the guest, never stopped. Not yet run with several disks or another SCP version. Read through the platform's backup interface: a temporary snapshot per copy, changed-block tracking switched on in the VM and left on. VMs that SCP only manages on VMware are not read this way (add their vCenter). "Shut down" and "disconnect" before the final copy ran on the lab (SCP 6.12, a Rocky Linux 9 guest; a cutover stopped on purpose put the source back each time); the edit that disconnects the cards also wrote the disks' IO mode into the VM's settings (`docs/changes.md`) |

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
   disk and sends only blocks that differ. Zero blocks are not sent. On VMware, areas that VMware reports as never written can also be left unread, but only when that is switched on in Settings: on a test system VMware's list called areas unused that held data (a sample of the skipped areas is read every time, and a list caught that way is not used again for that machine).
4. Repeat on a schedule. Each pass sends only what changed since the last one.
5. **Cutover**: for a source that names what it wrote, an ordinary copy first when the last one is more
   than 10 minutes old; then quiesce the source, final pass, adapt the guest, remove the agent from the
   source (unless kept), do to the source what you chose (nothing by default; or disable its network cards; or shut it down), boot the VM from its own disk. What the source
   writes after the final pass has read it does not reach the new VM.

The **boot disk is always sent first** and lands on the VM's first disk slot, which is what HCI boots
from, whatever order the source numbered its disks in.

## Build

Only Docker is needed.

```sh
make            # agents and manager for Linux, Windows, macOS (+ legacy builds) into dist/
make iso        # dist/hcimig-boot.iso (about 190 MB), dist/hcimig-manager.iso, plus vmlinuz + initrd.img (+ hardware.img) for network boot
make test
make e2e SRC=/path/to/some-linux-disk.raw    # full rehearsal in QEMU, no HCI needed
```

This table says where the **agent program** runs (the way to copy a machine while it stays in use). It
is not the list of systems that can be migrated: an older system is migrated too, without the agent.

| Agent program | Runs on |
|---|---|
| `hcimig-linux-amd64`, `-arm64` | Linux kernel 3.2 and newer (ARM: not as a machine to migrate, the new VM is x86) |
| `hcimig-linux-amd64-legacy`, `-386-legacy` | Linux kernel 2.6.32 and newer (RHEL/CentOS 6, Ubuntu 10.04, SLES 11 SP1) |
| `hcimig-windows-amd64.exe` | Windows 10/11, Server 2016 – 2025 |
| `hcimig-windows-amd64-legacy.exe`, `-386-legacy.exe` | Windows 7, Server 2008 R2, 2012, 2012 R2 |
| none: the system is too old for the agent | **Still migrated, switched off.** Windows XP, Server 2003, Vista, Server 2008; Linux older than 2.6.32 (RHEL/CentOS 5 and before, SLES 10): start the machine from the ISO and choose **SOURCE**, or send its disk image file. The copied system is adapted to the new platform like any other (drivers, network, start-up). Run on the lab this way: Windows Server 2003 R2 SP2 and CentOS 5.4 |

The difference is the downtime: with the agent the machine works during the copy and stops only for the
cutover; without it the machine is off for the whole copy.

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

**Sign-in.** The setup code (8 digits) is shown only on the manager's own screen: the terminal that
started it, or the boot console of a manager booted from the ISO. With it you choose a password (at
least 10 characters); from then on the password alone is enough. Your organisation's certificate can
be installed under **Settings → Secure address**. Forgot the password? On the manager itself: key **8**
on its boot console, or `hcimig manager --reset-password` (same `--data`): the password is cleared,
every browser is signed out and a new setup code is shown there. Scripts and `hcimig ctl` use the admin
token (`hcimig-data/admin-token`, key **7** on the boot console); the sign-in page also has a folded
*Sign in with the admin token instead*.

**The boot image for VMs made by hand.** With an HCI or SCP destination the manager puts the boot image
on the datastore itself. For a VM you create yourself (the *manual* destination), download
`hcimig-site.iso` (*Destinations*) and start the VM from it. It carries the manager's address and
enrollment secret: treat it as a secret.

**Copies from one host.** VMs on the same ESXi host wait their turn ("Waiting for its turn") and start by
themselves; see [Several machines of one host](#several-machines-of-one-host). A cutover never waits.

**Ports.** Sources and new VMs connect *out* to the manager on TCP 8443 (control). Disk data goes from
the source to the new VM on TCP 7443, or through the manager on 7443 when they cannot reach each other.
Machines at other sites use one more port, see [Machines at other sites](#machines-at-other-sites-wan).
Reading a running VMware VM without an agent also needs TCP 902 from the manager (or the collector) to
the ESXi host: ESXi 7 and later serve a running VM's disks only over NFC, not over HTTPS.

**The install commands** under *Add a machine* are one line each and never need editing: they download
from `/dl/auto?os=…&arch=…&kernel=…` (or `&ver=…` on Windows), and the manager picks the build (old
kernels and Windows before 10 / Server 2016 get the legacy build; a build missing from `--dist` falls
back to the legacy build of the same architecture). There are two of each:

- the one shown is short and for current systems: Linux whose curl can check the manager's key
  (`--pinnedpubkey`: RHEL 8, Ubuntu 16.04, Debian 9, SLES 15 and newer), and 64-bit Windows 10 / Server
  2016 and newer (on the manager's network the file comes over plain HTTP and `Get-FileHash` decides
  whether it is run; for another site PowerShell checks the manager's certificate). It deletes the
  downloaded file (`hcimig-agent`) when it ends;
- the one under *Older Linux / Older Windows* (`linux_old`, `windows_old`, `hyperv_old` in the API) is long,
  as it works round what older systems cannot do: RHEL/CentOS 6 and 7, SLES 11 and 12, Windows 7 to 8.1,
  Server 2008 R2 to 2012 R2, 32-bit Windows.

In the one for older systems,
where the system's curl cannot speak TLS 1.2 (RHEL/CentOS 6 before 6.7) it fetches the program with
`wget`. A system whose own programs have no TLS 1.2 at all (Windows 7 and Server 2008 R2 without their
updates, an old Linux) fetches the same file over plain HTTP: the manager's port, and the public one, answer
a caller without TLS with `/dl/auto` and nothing else (anything else gets 400). On every way this command
runs the file only when its SHA-256 is one of this manager's builds. The agent itself brings its own TLS
1.2/1.3 and uses nothing of the system's: the join code and everything after the download go over it. If
the download is blocked either way, the console shows the file to fetch with a browser elsewhere and the
second half to run.
A Linux older than 2.6.32 (RHEL/CentOS 5 and before) cannot run the agent: the command says so before
it downloads anything, `/dl/auto` answers 404 with the same sentence, and such a machine is migrated
switched off, from the boot ISO ([after-migration.md](after-migration.md), section 3.8).

## Command line and the trail


`hcimig ctl` does everything the console does, prints JSON with `--json`, and has testable exit
codes (0 ok, 1 error, 3 timed out, 4 job failed).

```sh
export HCIMIG_MANAGER='https://10.0.0.5:8443#sha256=<fingerprint>'
hcimig ctl status
hcimig ctl create --source web01 --interval 30
hcimig ctl provision web01 && hcimig ctl wait web01 --state ready
hcimig ctl sync web01      && hcimig ctl wait web01 --state synced
hcimig ctl cutover web01 --yes && hcimig ctl wait web01 --state done
hcimig ctl stop web01            # stop the running copy; the job is usable again (ready or synced)
```

**Stopping a copy.** *Stop this copy* (machine page) or `hcimig ctl stop` ends the running pass
as *stopped by the operator*: not a failure, nothing is retried, pending automatic retries are
cancelled. The source gets `abort`: it closes its data connection and releases what it holds exactly as
at a normal end (VMware snapshot or Hyper-V checkpoint removed, filesystems thawed, shadow copies
released), reports, and keeps serving; the destination VM gets `drop` and closes the session (during
the cutover's last copy only when the source does not answer: it never drops during the adaptation). Blocks
already written stay, so the next copy sends only the rest. When the source does not confirm within
30 s, the manager closes the pass anyway (trail: `pass.stop`, *did not confirm*). During a cutover the
last copy can be stopped; once the guest adaptation has begun it cannot (the console says why). A
source whose read hangs is released by the agent itself 20 s after the stop. A copy that the manager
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
| `pass.start`, `pass.done` | manager | one copy pass (`f.final` for the cutover pass) |
| `source.open`, `source.snapshot`, `source.snapshot-remove`, `source.freeze`, `source.thaw`, `source.vss` | source | a consistent view of the source (image files, VMware snapshot, Linux freeze, Windows shadow copies) |
| `connect` | source, receiver | direct or relay, with `f.reason` when the relay was used and `f.direct_failures` |
| `disk.open` | source, receiver | disks mapped source → destination |
| `disk.send` | source | per disk: bytes compared/changed/on the wire, rates, read errors and their first offsets |
| `disk.hash`, `disk.write` | receiver | per disk: hashing the destination, writing it |
| `relay` | manager | a relay session with bytes each way |
| `finalize` and `finalize.partitions`, `.scan`, `.detect`, `.mount`, `.initramfs`, `.fstab`, `.grub`, `.nics`, `.registry`, `.agent-cleanup`, `.uefi`, `.unmount`, `.cleanup` | receiver | adapting the guest; facts found (distro, kernels, initramfs tool, boot loader, ESP, fstab before → after, each agent file removed) are events of the sub-step; `finalize.output` holds every raw line (debug) |
| `log.flush` | receiver | the log shipped to the manager before the final pass is reported (the VM's memory is lost when it switches to its disk) |
| `boot.switch-to-disk`, `power.dest-on`, `power.source-off` | manager (HCI driver), source | the switch-over |
| `boot.ide-disks` | manager | a warning before the new VM starts: it ends on IDE disks with more disks than its system can see there (three on HCI); how many are hidden |
| `pass.stop` | manager, source, receiver | the operator stopped a copy: asked, confirmed (or not within 30 s), refused during the guest adaptation |
| `collector.upload`, `collector.create`, `collector.power-on`, `collector.enroll`, `collector.attach`, `collector.detach`, `collector.remove` | manager, collector | putting a collector at a VMware site (ISO copied to the datastore, VM created and started, the collector reporting in), handing it VMs, stopping its readers, deleting it |
| `collector.update`, `collector.update.upload`, `.remove`, `.create`, `.power-on`, `.enroll`, `.cleanup`, `.restore` | manager | updating a collector to the manager's build (see *VMware site on a slow link*): why it started, each step, putting the old collector back after a failed step |
| `cleanup.agent`, `cleanup.host-agent`, `cleanup.collector-iso` | source, Hyper-V host, manager | removing hcimig: the agent from a source (what was removed, not found or left, and the program's fate), the host agent from a Hyper-V host, a collector's ISO file and empty `hcimig` folder from the datastore (see *Removing hcimig*) |
| `api.hyperv`, `hyperv.read`, `source.refpoint`, `platform` | source | Hyper-V: one debug event per PowerShell call (operation, cmdlets, duration; never the script), disk read statistics, the reference point a copy goes by (or why it compares the whole disk); `platform`: written only for a source route that is labelled Untested (none today) |
| `wan.listener`, `wan.settings`, `wan.code`, `wan.node`, `wan.refuse`, `pass.retry`, `download` | manager | the public listener starting/stopping, settings changes, join codes created/used/revoked (never the code), remote nodes, refused connections and requests (address and reason), automatic retries, agent downloads (what was asked and served; at most one line per address and outcome a minute, the next one with the count of the others) |
| `check`, `check.<kind>.<id>` (e.g. `check.vsphere.priv-snapshot`, `check.hci-destination.datastores`), `check.boot-image`, `check.collector-reach` | manager, collector, Hyper-V host | the connection check (see *Checking a connection*): one step per check with its result and detail, a `check` event with the verdict; `check.boot-image` puts the boot image on a destination's datastore (with upload progress) |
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
| VMware | the address answers as vSphere; sign-in; ESXi or vCenter, version, build; the licence (the free ESXi licence makes the API read-only: no snapshots, no collector); the account's privileges on a VM and on the inventory for reading disks, snapshots, changed-block tracking, shutting the source down and deploying a collector (`HasPrivilegeOnEntity`; skipped on servers that do not have it); VM and datastore listings; one small file (a disk descriptor) read through the same datastore file access the copy uses; through a collector, whether the collector itself reaches the server |
| Sangfor HCI | sign-in; version; datastores and the one a destination names (free space, online); storage policies; edges, port groups and virtual switches and the network a destination names; the ISO list; MAC generation. For a destination, hcimig's boot image is then put on its datastore (progress shown), so the first new VM does not wait for the upload |
| Nutanix | sign-in; AOS version; Prism Element (not Central); AHV; VM, snapshot and image listings; the v3 image download endpoint (asked about an image that does not exist: nothing is downloaded) |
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
./hcimig agent --image disk0.raw --image disk1.raw --target ...            # raw image files
VSPHERE_USER=... VSPHERE_PASS=... ./hcimig agent --vsphere https://esxi --list-vms
VSPHERE_USER=... VSPHERE_PASS=... ./hcimig agent --vsphere https://esxi --vm web01 --target ...
```

Useful flags: `--disk sda` (repeatable; boot disk only is fine), `--exclude sdb`, `--limit-mbps 200`,
`--no-compress`, `--rehash` (make the destination re-read its disks: verify or repair), `--list`
(print the inventory and exit), `--plain-disks` (without a manager: read software RAID as plain disks, as a migration through the
manager does by default), `--try-open` (open this machine's disks as a copy would, print what
was found, release everything and exit: nothing is sent and no manager is needed. On Windows this
makes the shadow copies, runs the checks a copy runs before it reads, names every place it compared,
and removes the shadow copies again).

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
  per job: the two newest good copies' points, and one point of a copy that was paused or stopped part
  way, which the next copy goes on from. A copy that failed keeps nothing. Before going by a point the
  reader asks Hyper-V whether it still has it; a point removed by hand makes the copy compare the whole
  disk and say why. The host's record of the points is kept on the host
  (`%LOCALAPPDATA%\hcimig\hyperv-refpoints` of the service's account), never on the VM's storage. All
  of a job's points are removed at its cutover, when the job is deleted and when hcimig is removed from
  the host. Points named `hcimig-<job>-<time>` that no record holds (left over from an earlier copy or
  job) are listed by the host check and removed by `hcimig ctl check <connection> --remove-left-over`;
  reference points of other backup products are never touched.
- An **older** VM (configuration version below 8.0) gets, while running, a production checkpoint for
  each pass (a fallback to a standard checkpoint is noted in the trail), which is removed by its id
  afterwards; every copy compares the whole disk. A VM with checkpoints turned off is read only while
  it is off. A VM that is off is read from its current files, and the pass fails if the VM was started
  meanwhile.
- Pass-through (physical) disks and shared virtual disks (shared VHDX, `.vhds`) are not copied; the
  inventory says so. A VHDX with an unreplayed log is refused, never read as if it were clean.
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
(Windows Server 2022), on no other version yet (see *Supported platforms*).

## VMware site on a slow link: the collector

Without a collector the manager reads VMware disks itself, so every block crosses the link to the
manager just to be compared. When the VMware site is far from HCI or on a slow tunnel, press **Put a
collector there** under *Add a machine → VMware VM* (or `hcimig ctl collector deploy`). The manager:

1. builds a copy of the boot ISO in COLLECTOR mode with its address, certificate fingerprint,
   enrollment secret, a name `hcimig-collector-xxxx` and (optionally) a static address;
2. copies it to `[datastore] hcimig/<name>.iso` and creates a VM with 2 CPU, 4 GB, no disk, one
   e1000 card on the chosen network, the ISO in its CD drive and the note *created by hcimig*;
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

**When the manager is updated**, a collector that reports an older build shows *Update available* on
its card. While no copy runs through it, the manager updates it by itself (*Settings → Collectors at
VMware sites* switches that off); while a copy runs, it waits for the copy to end, and **Update now**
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
start the VM from the current hcimig ISO there.

## Machines at other sites (WAN)

Sources (agents, collectors, Hyper-V hosts, their readers) and destination VMs always connect *out* to
the manager. For machines at another site, switch on **Settings → Other sites (WAN)**, give the address
and port the other site uses (for example `mgr.example.com:443`), and create the **one firewall rule**
the console then shows, for example *Forward TCP port 443 of 203.0.113.10 to 10.0.0.5 port 8444*. The
console says when the first remote machine has connected. Under *Add a machine* tick **This machine is
at another site**: the command carries the public address and a fresh join code, and says when it
expires. A collector for a VMware site elsewhere has the same choice (its ISO carries both).

**New VMs in a network that cannot reach the manager** (a service provider: the manager has a public
address, each customer's new VMs sit in that customer's own network). While other sites are on, every
boot image the manager makes for a new VM or for a powered-off source names two addresses: the
manager's own and the public one. The machine asks the manager's own address first and takes the
public one when the first does not answer (its screen says which; a machine that merely holds the same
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
(valid 10 min, admits only an agent that names that collector; at most 10 unused and 60 per hour). The
console menu of the boot image (key 3) accepts a join code in place of the enrollment secret.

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
- **Automatic retry of a failed pass** when the cause is the network: connection reset or refused,
  timeouts, EOF, relay or proxy failures, the source not reporting during the pass, or the source or VM
  not reachable when the retry is due. Not retried: authentication or token errors, a destination disk
  too small, write errors, problems opening/snapshotting/freezing the source, the guest adaptation. Pauses
  1, 2, 5, 10, 15 minutes, at most 5 tries; the job shows *connection lost — trying again at HH:MM (2 of 5)*
  and the trail has a `pass.retry` event for each. Any operator action on the job (or *Stop retrying*)
  cancels pending tries. Blocks already written stay: a retry is an ordinary pass and sends only what is
  missing. A cutover retried after the link broke during the guest adaptation gets the result of that
  adaptation from the destination VM instead of adapting again, and a repeated or late end-of-pass report
  is ignored, so the VM is switched once.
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
| Linux agent | live read; the result is like a machine that lost power | `--freeze`: `sync`, then every filesystem is frozen for the pass. A guard process thaws them if the agent dies or after `--freeze-max` minutes; a final copy cut short by that limit is refused, not cut over on. With the job setting `pause_hold` (cutover dialog: "Keep writes paused until the source is off the network"; off by default) and a source that is to be shut down or taken off the network, the freeze is kept after the final copy until the machine's cards are down: no write the source confirmed over the network after the final copy is missing on the new VM ([changes.md](changes.md), section 1.5; run on the lab on Rocky Linux 9.6 only) |
| Windows agent | all NTFS/ReFS volumes are read from **one VSS shadow copy set, taken at one moment with the applications' writers** (SQL Server, Exchange, Active Directory and the others close their data as for a backup; backup type "copy", so no log is truncated). When that cannot be made the copy steps down and says so: a set without writers (one moment, as after a power cut), then a shadow copy per volume (seconds apart). Run on the lab on a Windows Server 2022 domain controller with SQL Server Express under load ([changes.md](changes.md), section 2.3) | the same set. Nothing pauses writes on Windows: what is written after the set is taken is not on the new VM. For that, name the services to stop before the final copy (`stop_services`, the cutover dialog; none by default): they are stopped on the source, started again if the cutover does not happen and left stopped after it ([changes.md](changes.md), section 2.5), or choose to shut the source down |
| VMware | temporary snapshot, always removed | quiesced snapshot (needs VMware Tools), or power the VM off |
| Hyper-V | a recovery checkpoint that becomes a reference point after the copy (configuration version 8.0 and later); older VMs a temporary production checkpoint, removed afterwards | same, or shut the VM down before the final copy |
| Boot ISO (cold) | the system is not running: fully consistent | same |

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
switch/port it is plugged into (LLDP), whether the gateway and the manager are reachable, and options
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
read-only. It answers **receiver** for any machine it does not know, as before. While the manager
cannot be reached, is older than the image, refuses the question, or cannot tell (a VM with the MAC
address of both a source and a new VM, or a source VM that is being put back), nothing happens and
the console says why (`WAITING`). An image without a manager in its settings waits for a copy on its
own as before.

## Free space on the source datastore

A running VMware VM is copied from a temporary snapshot, a running Hyper-V VM from a temporary
checkpoint. From that moment the guest's writes go into a new file next to each disk, and it grows for
as long as the copy runs. hcimig does not let that file fill the datastore:

- Before the snapshot it reads the free space and capacity of the datastores of the VM's disks (and of
  the VM's snapshot directory), and takes no snapshot when one is under the **floor**: the larger of
  5 % of the datastore and 10 GiB (on a small datastore at most a quarter of it), plus what this VM
  wrote during a copy of that length before, when the manager knows it.
- While the snapshot is held it looks again about every two minutes, and ends the copy and removes the
  snapshot when the datastore is under the floor, or will be within ten minutes and before the copy
  ends. The copy so far is kept; the next copy sends the rest.
- The machine then *waits*: the manager tries the copy again by itself after 15 min, 30 min, 1 h, 2 h,
  4 h and 8 h, and reports a failure only after that. A final copy (a cutover) is not tried again.
- A VM that is off is read without a snapshot that grows: the rule does not apply to it.
- Hyper-V: the same for the volume of each disk file (drive, mounted folder, cluster shared volume or
  share), asked from Windows on the host. A VM that was off and is started while its final copy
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
  and a half), the one that waited longest starts as a **try** with one more at once.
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

*Settings → Copies at the same time from one host* shows what was found for each host and can fix a
number instead ("Always one at a time", "Always 2 at the same time", …); with a fixed number nothing is
tried. A source that names no host (a machine with the agent, Hyper-V, Nutanix) is never held back.
Steps: `copy.wait-turn`, `copy.pace`. Built and tested against simulated hosts; the numbers above are
first values, to be checked against real hosts.

## Planning the cutover for a time

On a machine's page, **Plan the cutover…** takes a date and time (`hcimig ctl plan <job> "YYYY-MM-DD HH:MM"`
on the command line). At that time the cutover starts by itself, if the machine is copied and its
source is online. While a copy is still running or the source is offline it waits; if it still cannot
start one hour after the planned time it is not started, nothing is changed, and the record says so.
The plan can be changed or cancelled until then, and cutting over by hand drops it.

## Application groups: one service, cut over together

The machines of one business service (a database, its application servers, its web servers) can be put
into an **application group** with a start order, under *Waves → Application groups* or with
`hcimig ctl app-group`. The group is cut over as one order: the sources go off in the reverse of the
start order, no new VM is started until the final copy and adaptation of every machine are good, and
the new VMs start tier by tier. When a machine fails, nothing is started: the group is held and asks
whether to try again, to start the ones that are good, or to give the cutover up (the sources then come
back in start order). The whole behaviour, its waiting times and its limits:
[docs/operations.md](operations.md#61-application-groups-one-service-cut-over-together) (ภาษาไทย:
[docs/operations.th.md](operations.th.md)); every step and its way back:
[docs/changes.md](changes.md#52-the-cutover-of-an-application-group).

## Migration report

The console offers **Report** on the list of machines (all machines, and a CSV with one line per
machine) and **Report for this machine** on a machine's page; the command line has
`hcimig ctl report [<job>] [-o FILE] [--csv] [--cards] [--wave W] [--lang en|th]`. The report is one HTML file with nothing
loaded from elsewhere: open it in a browser and print it to keep it as a PDF. Per machine it says what
was migrated from where to where, the options chosen, every copy with its numbers, when the cutover
was and how long it took, the steps of the cutover with the time each took, what the adaptation did
(in sentences) and warned about, whether the HCI tools run, what is left to do, and the job's record.
When a copy compared every block (`hcimig ctl verify <job>`), it says when, how much was compared and
how much differed and was written again (the CSV has `verified_at`, `verify_compared_bytes`,
`verify_repaired_bytes`). All of it is what the manager recorded; nothing is estimated.

Times are written in the time zone of the browser that asks for the report (of the computer that runs
`hcimig ctl report`), and the page says which zone that is; only the lines of the record keep the
manager's clock. A customer's name and a logo (PNG or JPEG) for the first page are set once under
*Settings → Migration report* and are on every report after that.

**The hand-off record.** For the teams that keep the CMDB, the firewall rules, the backup and the
monitoring, the CSV also carries, after the columns it always had (those stay where they were): what the
source platform calls the VM (`source_ref`; for VMware also the vCenter's id, the VM's instance UUID and
its BIOS UUID), where it was, every card of the source and of the new VM with MAC address, network and
addresses, whether the MAC addresses were kept, the disks with the bus they ended on, who ordered the
cutover, what was done to the source, and the notes, custom attributes and tags of a VMware VM. A second
CSV has one line per network card, for firewall rules and DHCP: **Export → CSV, one line per network
card** in the console (on *All machines* and on a wave's page), `hcimig ctl report --cards` on the
command line; `--wave W` limits either file to one wave. The same record of one machine is `handoff` in
`GET /api/jobs/<id>?handoff=1`. The addresses of the new VM are there once the new system reported them at its
first start (or, through SCP, the fixed address SCP gave the card); until then that cell is empty.
`hcimig ctl machines --csv` gained one column at its end, `source_ref`. The columns and what each
holds: [operations.md, section 8.10](operations.md#810-after-the-wave-the-hand-off-record).

| Part of the hand-off record | Status |
|---|---|
| The record, both CSV files, `handoff` in the API | built; run on the lab (cutovers from VMware and of Linux machines with the agent) |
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
   sent back as HCI reported it, and HCI's answer is compared afterwards: any other setting that
   changed is shown on the VM's card);
4. starts the VM. The image asks the manager what it is, gets **source** and reports in as a SOURCE
   (disks opened read-only). Set up its migration as for any powered-off machine.

When the migration is **finished or deleted**, or the source is removed, the manager powers the VM off
again (only if it started it), puts the CD drive and the boot order back, reads them again to check,
and says on the VM's card what it changed and what it put back. A failure half-way leaves the card
saying what is still changed, and **Put back again** repeats it; after a restart of the manager the
work it was doing is finished or put back. **Put back now** does it at any time when the VM's
migration is not running. The sign-in cannot be removed while one of its VMs is not put back.

Never listed and never touched: the VM the manager runs in, and the new VMs hcimig made. Refused: a
running VM (shut it down first; to keep it running, clone it in HCI and add the clone; copying a running
HCI VM is not built), a VM without a CD drive or network card. The new VM of an HCI source cannot keep
the source's MAC addresses (the manager tells the two apart by them).

**Not yet run on a real HCI.** HCI's VM list call (`GET /vapi/extjs/cluster/vms`) is an assumption;
when it fails the console offers to add a VM by its ID (the number after `vmid=` in the VM's address in
HCI), which uses only calls the destination driver already makes on HCI 6.12.

## What the guest adaptation does (final pass only)

Script: `bootimg/rootfs/usr/lib/hcimig/finalize.sh`, readable and editable on site.

- Linux: checks each kernel's initramfs for the virtio and IDE/AHCI drivers and rebuilds only those
  that lack one, with the guest's own tool (dracut / update-initramfs / mkinitrd / mkinitcpio /
  mkinitfs); the new VM gets a VirtIO disk and VirtIO network cards when the kernels the guest starts
  by default (the newest, and one GRUB's default or saved entry names) carry the drivers; an older
  kernel that has them nowhere (not built in, no module file) does not hold the new VM back on IDE and
  e1000, and is named in the record as one that would not find its disk there (when its config and
  ramdisk are still in /boot, the platform's tools installer refuses while it is there: on Debian and
  Ubuntu, files of it that no package owns are moved to /var/backups/hcimig-leftover-kernel-<version>/
  (nothing deleted, no package script run); otherwise the record gives the command); sets the guest to build generic ramdisks from then on; replaces `/dev/sdXN` style
  references in `fstab` and the boot loader by `UUID=`; pins network interface names to the new MAC
  addresses; keeps SELinux labels on the files it touches.
- Windows: sets the inbox IDE/AHCI drivers to start at boot in the offline registry (and the critical
  device entries XP/2003 need); puts the VirtIO disk driver from HCI's tools image into Windows; reads
  the fixed IPv4 settings of the old adapters from the offline registry and, when it is certain which
  new card they belong to (one card and one fixed configuration, or addresses per card from an agent
  inside the source), has them set again on the new card with `netsh` at the first start; otherwise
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
| The new VM | the same files, copied with the disks | During the guest adaptation of the cutover (step `finalize.agent-cleanup`), same setting: the paths the agent reported, the agent's start-up entry (Linux: the `hcimig-agent.service` unit or the `# hcimig-agent` line in `rc.local`; Windows: the `hcimig-agent` scheduled task, its file and its registration in the offline SOFTWARE hive) and `log-spool-*` folders in hcimig's own cache folders (`~/.cache/hcimig` of each user, `/tmp/hcimig`, `/var/tmp/hcimig`, `/var/lib/hcimig`; on Windows `AppData\Local\hcimig` and `AppData\Local\Temp\hcimig` of each profile and of the system account, `Windows\Temp\hcimig`); a program must be a regular file named `hcimig*`, a folder must be named `hcimig*` (or be a `log-spool-*` inside one) and goes with its contents, which are hcimig's own; links are resolved inside the guest only (never on NTFS), never into the boot image's `/dev`, `/proc`, `/sys`, `/run`; Windows paths only on the system volume. Problems are warnings; the adaptation never fails because of them. Tested with `scripts/test-finalize-agent-cleanup.sh` |
| VMware, Hyper-V and Nutanix VMs read without an agent | nothing inside the VM; a temporary snapshot or checkpoint per copy (Nutanix: also temporary disk images); on VMware, unless switched off in *Settings*, changed-block tracking switched on in the VM's settings | Each snapshot/checkpoint (and Nutanix image) is removed after its copy (`source.snapshot-remove`). Changed-block tracking is left on: switch it off in vSphere if it is not wanted |
| The new VM's CD drive | the hcimig boot image | Detached when the VM is switched to its own disk at cutover (HCI destination; the manual destination says to do it) |
| A source VM on HCI (*Sangfor HCI VM*) | the boot image in its CD drive, CD first in its boot order, powered on; the image file on the datastore | Put back when its migration is finished or deleted, or the source is removed: powered off (only if hcimig started it), CD drive and boot order as they were, checked by reading them again. The card on *Add a machine → Sangfor HCI VM* lists each change and whether it is put back; **Put back again** repeats a failed one. The image file stays on the datastore (it is the same file new VMs start from) |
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
  (nodes, jobs summary, destinations, connections without logins, WAN settings without join codes),
  `versions.txt` and `README.txt`. Host names and addresses, no passwords or tokens.
- **Manager**: `<data>/logs/job-<id>.jsonl` (everything about a job, from every component, in arrival
  order), `manager.jsonl`, `node-<id>.jsonl`. 20 MB files, 500 MB in all (`--log-cap-mb` or
  `HCIMIG_LOG_CAP_MB`; the audit record `audit.jsonl` is outside this and keeps ten older files of its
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
  receiver refuses a disk that is mounted or in use.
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
