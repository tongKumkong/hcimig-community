# hcimig: migrate VMware, Hyper-V, Nutanix, Sangfor, physical and old machines to Sangfor HCI and SCP

> **hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by
> Sangfor support.** Sangfor, VMware, Hyper-V, Nutanix and Windows are trademarks of their owners.

**hcimig** is a free, open-source migration tool (Apache 2.0) that copies running or powered-off machines to **Sangfor HCI** and
**Sangfor Cloud Platform (SCP)**: VMware vSphere VMs, Microsoft Hyper-V VMs, Nutanix AHV VMs, Linux and
Windows servers (virtual or physical), and systems as old as Windows Server 2003 and CentOS 3. It does
V2V and P2V with a short cutover, and it **never loads a driver into the source system**.

**Sangfor to Sangfor** works too: a VM that already runs on Sangfor HCI or SCP can be moved to another
HCI cluster or another SCP, read agentless through the platform's backup interface while it keeps
running.

**Download: [`hcimig-manager.iso`](https://github.com/tongKumkong/hcimig-community/releases/latest/download/hcimig-manager.iso)** (about 200 MB, the latest release). It is the only file you
need; the [release page](https://github.com/tongKumkong/hcimig-community/releases/latest) also has a zip with the stand-alone agents and boot files.

One file is enough to start: boot a VM from `hcimig-manager.iso`, open its web console, add machines,
let them copy while they stay in use, and cut over in a maintenance window.

![hcimig console: a VMware VM added, copied while in use and cut over to Sangfor HCI, then two VMs moved to Sangfor SCP, one without a tenant and one into a tenant](docs/img/demo.gif)

*About a minute from the lab, sped up: add a VMware VM, first copy while it stays in use, a new order lands on the source, plan the cutover, the cutover runs by itself and the new VM on HCI serves the same order. Then two VMs to SCP: one **without a tenant** and one **into a tenant** (tenant, group and VPC subnet picked in the form).*

ภาษาไทย: [README.th.md](README.th.md) · Quick start: [docs/quick-start.md](docs/quick-start.md) ·
Operations guide: [docs/operations.md](docs/operations.md) · Reference: [docs/reference.md](docs/reference.md)

## Contents

- [Why hcimig](#why-hcimig)
- [What you can migrate](#what-you-can-migrate)
- [Where machines can go](#where-machines-can-go)
- [Quick start](#quick-start)
- [Features](#features)
- [How it works](#how-it-works)
- [Requirements and ports](#requirements-and-ports)
- [Command line and API](#command-line-and-api)
- [What has been proven on real systems](#what-has-been-proven-on-real-systems)
- [Frequently asked questions](#frequently-asked-questions)
- [Documentation](#documentation)
- [Build from source](#build-from-source)
- [Security](#security)
- [Support, licence and credits](#support-licence-and-credits)

## Why hcimig

- **No driver on the source.** What changed between two copies is found by comparing block hashes
  between the source and the new VM, not by a changed-block driver in the source's kernel. A new kernel
  or Windows build therefore needs no matching patch. Where the platform or the system already records
  writes (VMware changed-block tracking, the Linux kernel's block trace, Windows disk trace events,
  Hyper-V and SCP change tracking), hcimig uses that record to read less, and checks it.
- **The source stays in use.** The first copy and every later copy run while the machine works. Only
  the cutover needs a short stop.
- **Any operating system.** Where no agent can run, the machine is started from the same small boot
  image and sends its disks while switched off. That covers Windows XP / Server 2003, Linux older than
  kernel 2.6.32, appliances and anything else that has disks.
- **The copied system is made to start on its new hardware.** The boot image adapts Linux and Windows
  offline: start-up drivers, VirtIO, disk and network names, UEFI loader, fixed IP settings, guest tools.
  Any other system (FreeBSD, pfSense, an appliance) is copied as it is and starts on an IDE disk and an
  E1000 card; hcimig says so when the machine is set up, with what to prepare.
- **Built for thousands of machines.** Batches, mapping rules, waves, cutover windows, accounts with
  scopes, limits that adapt to what each host and link can carry.
- **No licence key, no VM quota, nothing that expires.**
- **The source is not changed by default.** hcimig only reads source disks. What happens to the source
  at cutover (nothing, network cards disabled, or shut down) is the operator's choice, and every change
  hcimig makes anywhere is listed in [docs/changes.md](docs/changes.md).

## What you can migrate

| Source | How it is read | In the source system | Proof so far |
|---|---|---|---|
| **Linux server** (kernel 2.6.32 and newer; VM or physical) | hcimig agent, one command | a program file, removed after cutover; no driver, no restart | Run on Debian 12, Ubuntu 16.04 / 18.04 / 20.04 / 22.04 / 24.04 / 26.04, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 / 7, Oracle Linux 9.4, Anolis OS 8.9, openEuler 24.03 |
| **Windows server or PC** (Windows 7 / Server 2008 R2 and newer) | hcimig agent with VSS shadow copies, one PowerShell line | a program file, removed after cutover; no driver, no restart | Run on Windows Server 2008 R2, 2016, 2019, 2022, 2025, Windows 7 SP1, Windows 10 22H2 and Windows 11 24H2 |
| **Any machine, switched off** (old physical machines, appliances; an old VM on a platform below is copied while it runs) | started from the boot ISO in SOURCE mode, or its disk image files | nothing | Run for Windows Server 2003 R2 and 2008 SP2, Windows Server 2012 R2 (image file), CentOS 3.9 / 4.8 / 5.4, Ubuntu, Fedora, openSUSE |
| **VMware vSphere VM** (vCenter or ESXi) | agentless: snapshot, read over HTTPS, changed-block tracking | nothing | Run against ESXi 6.5 and vCenter 6.7 |
| **VMware site on a slow or remote link** | a small collector VM at the VMware site reads the VMs there | nothing | Run through vCenter 6.7 |
| **Microsoft Hyper-V VM** | agentless: a service on the Hyper-V host, checkpoints, built-in VHDX/VHD reader | nothing | One Windows Server 2022 host: running Windows Server 2022 and Linux guests, generation 1 and 2, with change tracking |
| **Nutanix AHV VM** | agentless through Prism Element | nothing | One real cluster (AOS 7.3): a running Windows Server 2022 VM, with change tracking |
| **Sangfor HCI / SCP VM, running** (SCP and HCI 6.11.3 or newer) | agentless through the platform's backup interface | nothing | Run on SCP 6.12 |
| **Sangfor HCI VM, powered off** (HCI only) | the manager starts it from the boot image and puts it back | nothing | Run on HCI 6.12: Windows XP SP3, Vista SP2 and Server 2008, one disk each |

The console marks every untested route with an **Untested** badge. For an important machine on an
untested platform, use the agent inside the guest: it works on any platform.

## Where machines can go

| Destination | What hcimig does |
|---|---|
| **Sangfor HCI** (signed in directly) | Uploads its boot image, creates the new VM with matching CPU, memory, disks, firmware (BIOS or UEFI) and network cards, starts it, copies, and switches it to its own disk at cutover |
| **Sangfor SCP** (cloud platform, tenants) | Creates the VM through SCP or on the pool's HCI, checks quota and pool before anything is copied, and at cutover hands the VM to the chosen **tenant, VM group and network** (VPC subnet or classic network, fixed IP) |
| **Manual: any platform** | Tells you which VM to create; you create it and start it from the hcimig ISO; everything else is automatic |
| **A physical server** | Start the server from the boot image as the destination. The copied system is left as it is by default |

## Quick start

The same steps with every choice explained: [docs/quick-start.md](docs/quick-start.md)
([ภาษาไทย](docs/quick-start.th.md)).

1. **Start the manager.** [Download `hcimig-manager.iso`](https://github.com/tongKumkong/hcimig-community/releases/latest/download/hcimig-manager.iso) and put it where your platform keeps ISO
   images. Create a VM
   with 2 vCPU, 4 GB of memory, the ISO as its CD, one small empty disk (5 GB) and a network card on a
   network that sources and new VMs can reach. Secure Boot off. Start it.
2. **Open the console.** The VM's screen shows the address and an 8-digit setup code. Open
   `https://<address>:8443`, enter the code and choose a password.
3. **Say where machines go.** Under *Destinations*, press *Add a Sangfor HCI* and sign in, or *Add an
   SCP* with an access key. The manager checks the connection and uploads its boot image.
4. **Add a machine.** Press *Add a machine* and choose what it is:
   - Linux or Windows: run the one line the console shows on the source.
   - VMware or Nutanix: sign in to the platform and pick VMs from its list.
   - Hyper-V: run the one line on the Hyper-V host and pick VMs from its list.
   - Old or switched-off machine: start it from `hcimig-source.iso`, which the page offers.
5. **Copy.** Press *Save and start*. The manager creates the new VM and starts the first copy. Leave
   it copying on the schedule you chose.
6. **Cut over.** In your maintenance window press *Cut over…*. The last changes are copied, the system
   is adapted, and the new VM starts from its own disk.

Without a platform sign-in the **manual** destination works everywhere: create the VM hcimig describes
and start it from `hcimig-site.iso`.

The manager also runs as a program on Linux, macOS or Windows:

```sh
./hcimig manager --advertise 10.0.0.5 --dist dist
#   To set up: open https://10.0.0.5:8443 and enter the setup code it prints
```

## Features

**Copy engine**

- Block-hash comparison: the first copy, a later copy, a resumed copy and a repair are the same operation.
- Only blocks that differ are sent; zero blocks are never sent; compression; a speed limit for one machine or for
  many together.
- Change records, where one exists, shorten later copies: VMware changed-block tracking, the Linux
  kernel's block trace, Windows disk trace events, Hyper-V and SCP change tracking. Check blocks outside
  the record catch a wrong record.
- **Verify**: a copy that reads and compares every block of the new VM and repairs what differs.
- Copies on a schedule (for example every 30 minutes) until the cutover.
- Direct data path from source to new VM, or through the manager's relay when direct is blocked.
- A broken connection is retried by itself and continues where it stopped; nothing is sent twice. A
  copy that was paused or stopped part way goes on from there at the next copy.
- The boot disk is always sent first and lands on the VM's first disk slot.
- Agents run below the machine's own programs during copies (CPU priority; on Linux disk priority too); only
  the final copy runs at normal priority. The agent also measures how long those programs wait for the disk,
  and reads less at once when the copy makes them wait longer.
- Where that is not enough, *Times and speed*: no copies while the backups run, slow in office hours, only at night,
  or at full speed. For all copies, a source, a destination, a wave or one machine; it holds at once, for a copy
  that runs too. A limit of a source or a destination is one for all its copies together. A first copy can start at
  a set time. Copies at full speed do not give way: on a slow disk the machine's own programs can wait for minutes,
  so use it only while nobody works on the machine.
- Older vCenter and ESXi that offer only old TLS settings (RSA cipher suites, TLS 1.0/1.1) are reached:
  hcimig steps down by itself, still checking the certificate, and says that it did.

**Cutover**

- One click, or **planned for a date and time**; waves and cutover windows for many machines.
- **Application groups**: the machines of one service are cut over as one order: sources off in reverse
  start order, no new VM started until every final copy is good, then the new VMs tier by tier; a failure
  holds the group and asks. Afterwards the whole group can go back to its sources as one order.
- Final copy of **one moment**: on a running Linux machine what is written meanwhile is read again until
  it is so (writes can also be paused for the last moment, with an automatic thaw guard); Windows VSS
  shadow copies, quiesced VMware snapshots, Hyper-V production checkpoints.
- **What happens to the source is your choice**: keep it running (default), disable its network cards
  in place, or shut it down.
- **Test start before cutover**: a clone of the new VM is adapted and started with its network cards
  disconnected; the source is not asked anything (Sangfor HCI).
- **What would stop a cutover is found before the source is touched**: a destination that does not answer or has no
  sign-in, another machine that has the IP address already, a source disk that grew. What does not come along by itself
  is named too, such as licences bound to the old hardware.
- **Another IP address for the new VM**, chosen before the cutover for one machine or for many at once.
- **The check after the cutover** compares the new VM with the source: open ports, web sites, services, drives and the
  clock. It names what is missing.
- **See why it does not start**: hcimig reads the disks of a new VM that does not come up, and says what stopped it and
  what to do.
- **A source that is lost before its cutover**: the new VM starts from the last copy.
- **Go back** after a cutover: the new VM is powered off (not deleted) and the source is brought back
  the way hcimig took it off.

**Guest adaptation (done offline by the boot image, at cutover)**

- Linux: a VirtIO or IDE/AHCI driver that the initramfs lacks is added to it, or it is built anew
  (dracut, update-initramfs, mkinitrd, mkinitcpio, mkinitfs); `fstab` and boot loader entries moved to
  `UUID=`; network interface names pinned to the new cards; SELinux labels kept; old systems with kudzu.
  The kernel the system starts decides VirtIO; the leftover files of a removed kernel (no package owns
  them) are moved aside, reversibly, so the platform's tools install.
- Windows: inbox IDE/AHCI drivers set to start at boot in the offline registry; the **VirtIO disk
  driver** put in from the platform's tools image; **network settings restored** on the new
  cards at the first start (addresses, routes, IPv6, DNS and what else was set by hand); disks brought online as on the source.
- UEFI: fallback loader installed when missing; display adapter set so UEFI systems start on Sangfor
  HCI and SCP; GPT backup header moved when the new disk is larger.
- **Sangfor guest tools (vmTools) installed by themselves** at the first start, Linux and Windows.
- The old platform's tools (VMware Tools, open-vm-tools) taken out of the new VM, with the vendor's
  own uninstaller and without a restart; the source keeps them. Run on the lab on Linux
  (Red Hat Enterprise Linux 9.4, Ubuntu 20.04 to 26.04, CentOS 7) and Windows (Server 2016, Windows 7).
- Software RAID (Linux md, Windows dynamic disks) arrives as plain disks by default; "as it is" on request.
- Encrypted volumes (BitLocker, LUKS) read through the platform or the boot image are copied as they
  are and named in the record, locked and suspended BitLocker told apart; a BitLocker system volume
  asks for its recovery key at the new VM's first start (expected). Through the agent inside Windows,
  BitLocker volumes arrive decrypted, the record says which, and you turn BitLocker on again there.
- **Virtual TPM 2.0 on the new VM** when the source has a TPM (or on request): a new, empty TPM.
  BitLocker suspended on the source before the final copy starts without a key and is resumed against
  this TPM.
- Optional: keep the source's MAC addresses; keep the new VM on an IDE disk; leave the system unadapted.

**Scale and operations**

- Web console and one **manager** for thousands of machines; sizing table in the operations guide.
- **Batch add** from a platform's VM list, a filter or a CSV file.
- **Plan from the list you already have** (an RVTools export, a CSV): an assessment before any platform
  is connected, then the same list matched to the VMs, previewed and applied in waves. Built from
  public sample exports; not yet run against a real export or a real vCenter.
- **Mapping rules** decide where each machine goes (destination, datastore, tenant, network), with a dry run.
- **Waves** and cutover windows; one action on many machines, with what was refused and why.
- **Limits that adapt**: how many copies run at once per source host, per datastore, per remote site
  and in total is measured at run time and backed off before production feels it.
- **Accounts, roles and scopes**, with a second step at sign-in for those who want it (a code from the phone); an audit
  record of who did what.
- **Messages** by mail, chat and LINE: when a person is needed, and ahead of a planned cutover.
- **Connection check**: every call hcimig will need on a platform is tried when you sign in; an
  optional deep check creates and deletes a test VM or snapshot.
- Backup and restore of the manager; several managers side by side; taking over from a lost manager.
- Upgrades: replace the ISO and restart; collectors, Hyper-V host services and new VMs are brought to
  the manager's build.

**Remote sites and service providers (WAN)**

- Sources and new VMs always connect **out** to the manager. No inbound rule at the source site.
- **One public TCP port** (for example 443) is enough: enrolment with one-time **join codes**, control
  and the data relay all use it. HTTP proxies are supported.
- Service-provider layout: a public manager, sources at customer sites, new VMs in tenant networks
  that cannot reach the manager's inside address.
- A documented threat model, lockouts and an optional allow-list for the public port.

**Records and troubleshooting**

- A **trail** per machine: every step from the manager, the source and the new VM, with stable step names.
- **Diagnostics bundle** for a support ticket, with secrets removed.
- **Migration report** per machine, wave, group or for all, ready to hand over (a page to print or save as PDF, one Excel
  file; English or Thai; your logo). It says what is still open, and you can mark it as done with a note.
- Agents report what they did on systems nobody has tested yet, so field results are evidence.

**Clean-up**

- hcimig removes what it put anywhere (agent, snapshots, checkpoints, boot image in a CD drive, collector
  VM and its ISO) and says what it removed, what it did not find and what it left.

**Automation**

- `hcimig ctl` does everything the console does, prints JSON and has testable exit codes.
- A documented REST API ([docs/api.md](docs/api.md)).
- The console and the documentation are in **English and Thai**.

## How it works

```
 source                                   manager                        Sangfor HCI / SCP
 ┌──────────────────────┐   control    ┌──────────────┐   control   ┌──────────────────────┐
 │ hcimig agent         │◄────────────►│ web console  │◄───────────►│ new VM, started from │
 │  Linux / Windows     │              │ schedule     │             │ hcimig-boot.iso      │
 │  or platform reader  │              │ relay        │             │  writes the disks,   │
 │  or boot ISO (cold)  │              └──────┬───────┘             │  then adapts guest   │
 └──────────┬───────────┘      only if direct │ is blocked          └──────────────────────┘
            └──────────── disk blocks, TLS ───┴────────────────────►
```

1. The source reports its inventory: CPU, memory, disks, network cards, BIOS or UEFI, its boot disk.
2. A VM with matching hardware is created on the destination and started from the boot image, which
   runs entirely from memory.
3. The new VM tells the sender the hash of every block it holds, or, when a change record names what was
   written, of the blocks that are compared then. The sender reads its own disk and sends only the blocks
   that differ.
4. This repeats on a schedule. Each copy sends only what changed.
5. **Cutover:** the last changes are copied, so that the copy shows the source at one moment, the boot image adapts the copied
   system to its new hardware, the source gets what you chose, and the VM starts from its own disk.

## Requirements and ports

| Part | Needs |
|---|---|
| Manager | A VM started from `hcimig-manager.iso` (2 vCPU, 2 to 4 GB, a 5 GB data disk), or the program on Linux, macOS or Windows |
| New VM | Created by hcimig; 2 GB of memory while it copies; Secure Boot off while the boot image runs |
| Linux agent | Kernel 2.6.32 or newer, root |
| Windows agent | Windows 7 / Server 2008 R2 or newer, administrator |
| VMware | vCenter or ESXi with a licence that allows snapshots (the free ESXi licence does not) |
| Hyper-V | Windows Server 2012 R2 or newer host, PowerShell as administrator |
| Build | Docker only |

| Connection | Port |
|---|---|
| Sources and new VMs → manager (control) | TCP 8443, outbound from them |
| Source → new VM (data), or both → manager relay | TCP 7443 |
| Machines at other sites or in a [closed network](docs/operations.md#25-a-closed-network) → manager | one TCP port of your choice (for example 443), outbound from them |
| Manager → Sangfor HCI / SCP, vCenter / ESXi | TCP 443 |
| Manager or collector → ESXi host, for a running VM on ESXi 7 and later | TCP 902 |
| Manager → Prism Element | TCP 9440 |
| The reader (manager or collector) → a Nutanix cluster's Data Services IP, which hands it on to a controller VM | TCP 3260 to the Data Services IP and TCP 3205 to every controller VM (without both, disks are read through Prism, more slowly). iSCSI is not encrypted: [what to do where that is not allowed](docs/operations.md#26-disk-data-on-the-network). A cluster with a network of its own for iSCSI: the same ports in that network; the reader needs a network card in it, or a route to it |
| Manager → a Sangfor cluster node, when a running Sangfor VM is the source | the disk port SCP names for each copy |

For VMware, the manager signs in to vCenter or ESXi itself (to list the VMs and to place a collector),
so it must reach that address. The VMs being read need no connection to the manager at all.

## Command line and API

```sh
export HCIMIG_MANAGER='https://10.0.0.5:8443#sha256=<fingerprint>'
hcimig ctl status
hcimig ctl create --source web01 --interval 30
hcimig ctl provision web01 && hcimig ctl wait web01 --state ready
hcimig ctl sync web01      && hcimig ctl wait web01 --state synced
hcimig ctl cutover web01 --yes && hcimig ctl wait web01 --state done
hcimig ctl trail web01                 # every step, from every component
hcimig ctl bundle web01 -o web01.tar.gz   # diagnostics for a support ticket
```

`hcimig ctl` reads the admin token from `hcimig-data/admin-token` or the file named by `--token-file`;
on a manager VM, key **7** on its screen shows the token.
Exit codes: 0 ok, 1 error, 3 timed out, 4 job failed, 5 some machines refused. `--json` prints JSON.
The cheat sheet is in [docs/operations.md](docs/operations.md), the HTTP API in [docs/api.md](docs/api.md).

A single copy also works without a manager:

```sh
# new VM: start it from hcimig-boot.iso; its screen shows a one-time token
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443                    # repeat as you like
sudo HCIMIG_TOKEN=<token> ./hcimig agent --target <vm-ip>:7443 --final --freeze   # cutover copy
```

## What has been proven on real systems

hcimig says plainly what has run on real systems and what is only built and tested against stand-ins.
[docs/reference.md](docs/reference.md#status--read-this-first) has the table per part. In short:

| Area | Run for real | Not yet |
|---|---|---|
| VMware → Sangfor HCI | ESXi 6.5 and vCenter 6.7 to HCI 6.12: Ubuntu and Windows Server end to end, changed-block tracking, the collector | Distributed port groups, other vSphere versions |
| Agents | Debian 12, Ubuntu 16.04 / 18.04 / 20.04 / 22.04 / 24.04 / 26.04, Red Hat Enterprise Linux 9.4, Rocky Linux 9.6, AlmaLinux 9.5, CentOS 6.6 / 7, Oracle Linux 9.4, Anolis OS 8.9, openEuler 24.03, SUSE Linux Enterprise 11 / 12 / 15 / 16.1, Ubuntu 14.04 (32-bit); Windows Server 2008 R2, 2016, 2019, 2025, Windows 7, 8, 8.1, 10 and 11, Windows Server 2022 (a domain controller with SQL Server under load: VSS writers, services stopped for the final copy) | Windows Server 2012 / 2012 R2 |
| Application groups | Three Rocky Linux 9.6 machines with the agent (database, application, web): order, start by tier, give up, try again, start the good ones; three tiers on SUSE Linux Enterprise 16.1, Oracle Linux 9.4 and Ubuntu 24.04 under load in 5 min 22 s; no confirmed request lost | Machines read without an agent, an SCP member |
| Old systems, switched off | Windows XP SP3, Vista SP2, Server 2003 R2 and 2008 SP2, CentOS 3.9 / 4.8 / 5.4 | Other distributions of that age |
| Hyper-V | One Windows Server 2022 host: running Windows Server 2022 guests (generation 2 with two disks, generation 1) migrated whole under steady writes, Linux guests of generation 1 and 2, the host service (it also updates itself with the manager), change tracking, a paused or stopped copy that goes on where it stopped, left-over reference points listed and removed, the source shut down or taken off the network before the final copy | Failover clusters and shared storage, other host versions, older Windows guests read this way |
| Sangfor SCP | SCP 6.12: tenants, VPC subnets, fixed IP, hand-over, UEFI systems, a running SCP VM as a source, that source shut down or taken off the network before the final copy | Other SCP versions, a second pool |
| Remote sites | Through a real address translation on a lab: agents, a Hyper-V host, a VMware collector, new VMs in tenant networks, two tenants as two customers, an outage in the middle of a copy | The internet itself, a proxy device, a VMware site the manager cannot reach |
| Nutanix AHV | One cluster on AOS 7.3 through Prism Element: a running Windows Server 2022 VM (BIOS, one 200 GiB disk) migrated whole, read by a collector on the cluster, change tracking through a protection domain of hcimig's own | Linux guests, UEFI, several disks or storage containers, a VM that is already in a protection domain, other AOS versions |
| BitLocker and TPM | Windows Server with C: and D: under BitLocker: through the agent the volumes arrive decrypted; through Hyper-V the recovery screen at the first start, and suspended on the source then resumed on the new VM without a key; locked and suspended told apart. A virtual TPM 2.0 made on the new VM on HCI and through SCP 6.12 | The TPM made because the source has one, end to end; what follows a typed recovery key; the TPM read on VMware, Nutanix, SCP and the agents |
| Sangfor HCI as a powered-off source | HCI 6.12: a Windows Server 2008 VM listed, started from the boot image, migrated, and put back as it was (off, its own CD and boot order) | Other HCI versions, a VM with several disks |
| Linux adaptation | Debian, Ubuntu, Red Hat Enterprise Linux 9.4, Rocky, AlmaLinux, Oracle Linux, CentOS 3 to 7, Fedora, openSUSE and SUSE Linux Enterprise 12 to 16.1 (BIOS and UEFI, Btrfs) | Arch, Secure Boot, unified kernel images |

All of this ran on one lab. Treat a platform version that is not listed as untested, run the built-in
connection check, and try a test machine first.

## Frequently asked questions

### Is hcimig an official Sangfor product?

No. It is a community-supported tool. Sangfor does not support it. For an officially supported
migration use Sangfor's own tools and services.

### How is hcimig different from a driver-based migration tool?

Driver-based tools install a kernel driver in the source to record changed blocks, and that driver has
to match each kernel and Windows build. hcimig installs no driver: it compares block hashes between
the source and the new VM, and uses change records only where the platform or system already keeps one.

### How long is the downtime?

With an agent or an agentless platform reader, the machine works during every copy. It stops only for
the cutover: the last copy of what changed, the adaptation and the first start, usually minutes. A
machine migrated from the boot ISO is switched off for its whole copy.

### Does anything need to be installed on the source?

For VMware, Hyper-V, Nutanix and Sangfor VMs read from the platform: nothing inside the VM (for
Hyper-V, a service on the host). For the agent: one program file, started with one command, no driver
and no restart, removed after the cutover.

### Does the source need to reach the internet or the manager?

A machine with the agent connects out to the manager. VMs read without an agent need no connection at
all: the reader (the manager, a collector at the VMware site, or the Hyper-V host) does the talking.
For VMware the manager must be able to reach vCenter or ESXi.

### Can I migrate Windows Server 2003, Windows XP or CentOS 5?

Yes. A VM on VMware, Hyper-V, Nutanix or SCP is copied while it runs, whatever system is in it: its
platform is read, and nothing is installed in the VM. A physical machine is copied switched off: start
it from the boot ISO in SOURCE mode, or send its disk image. If that takes too long, [copy it
twice](docs/hardware.md#shorter-outage-for-a-physical-machine-copy-it-twice). The copied system is
adapted like any other, including the VirtIO driver for Windows Server 2003. Windows Server 2003 R2,
Windows XP, Vista and CentOS 3 to 5 have run on the lab.

### Can I migrate a physical server (P2V)?

Yes. Use the agent on a running Linux or Windows server, or start the server from the boot ISO, which
carries drivers and firmware for common controllers and network cards ([docs/hardware.md](docs/hardware.md)).

### Can I test the migrated machine before the cutover?

Yes, on Sangfor HCI: *Test start* clones the new VM, adapts the clone and starts it with its network
cards disconnected. The source and the migration are not touched.

### What does hcimig change on my source and my platform?

It reads source disks only. Everything else it does (the agent file, temporary snapshots and
checkpoints, changed-block tracking switched on in a VMware VM, your choice for the source at cutover)
is listed for audit in [docs/changes.md](docs/changes.md).

### Can I go back after a cutover?

Yes. *Go back* on the machine's page (`hcimig ctl go-back`) powers the new VM off (it is not deleted)
and brings the source back the way hcimig took it off; what was written on the new VM since stays
there. The operations guide has the details for each choice.

### Does it work for a service provider with many tenants?

Yes. The manager can sit behind one public port, sources connect out from customer sites with one-time
join codes, and each machine is handed to its tenant, VM group and network on SCP at cutover. The operations
guide, section 4.5, says how to keep many customers of one vCenter apart.

### How many machines can one manager handle?

It is designed for thousands of machines and hundreds of clusters; the sizing table is in
[docs/operations.md](docs/operations.md). How many copy at once is measured and adapted per host,
datastore and site.

### Is it free? Is there a licence key?

Yes. The code is open source under the Apache License 2.0, and there is no licence key, no VM quota
and nothing that expires.

### Where do I get help?

Open an issue in this repository with the hcimig version, the source and destination, and the step
that failed (the machine's page shows it; `steps.txt` in the diagnostics bundle lists every step with
its first error).

**Do not attach the diagnostics bundle to an issue.** Issues are public. The bundle holds no passwords
or tokens, but it does hold your host names, addresses, machine names and disk layouts. Paste only the
lines that matter, with names and addresses replaced.

## Documentation

| Document | What it covers |
|---|---|
| [docs/quick-start.md](docs/quick-start.md) · [ไทย](docs/quick-start.th.md) | From the ISO to the first cutover |
| [docs/operations.md](docs/operations.md) · [ไทย](docs/operations.th.md) | Planning, sizing, accounts, mapping rules, waves, SCP, the cutover night, upgrades, backup, troubleshooting by symptom, command cheat sheet |
| [docs/after-migration.md](docs/after-migration.md) · [ไทย](docs/after-migration.th.md) | What is different on the new VM, per operating system; what to check; guest tools; encrypted disks; software RAID |
| [docs/changes.md](docs/changes.md) · [ไทย](docs/changes.th.md) | Every change hcimig makes on sources, platforms and new VMs, for OS and application teams to audit |
| [docs/hardware.md](docs/hardware.md) · [ไทย](docs/hardware.th.md) | Physical servers: what the boot image carries, VLAN tags and bonds, a physical destination |
| [docs/security.md](docs/security.md) | What is stored where, who may do what, credentials, sign-in protection |
| [docs/api.md](docs/api.md) | The manager's HTTP API: where to start, recipes with curl, a table of every call |
| [docs/api-reference.md](docs/api-reference.md) | Every API call in detail, the objects, the rules behind the answers |
| [docs/reference.md](docs/reference.md) | Status per part, trail step names, collector, remote sites and threat model, boot image, consistency, removal, logs |

## Build from source

Only Docker is needed.

```sh
make            # agents and manager for Linux, Windows, macOS (and legacy builds) into dist/
make iso        # dist/hcimig-boot.iso, dist/hcimig-manager.iso, vmlinuz + initrd.img for network boot
make test       # unit tests
make e2e SRC=/path/to/some-linux-disk.raw    # a full rehearsal in QEMU, no HCI needed
```

| Program | Runs on |
|---|---|
| `hcimig-linux-amd64`, `-arm64` | Linux kernel 3.2 and newer (ARM: not as a machine to migrate, the new VM is x86) |
| `hcimig-linux-amd64-legacy`, `-386-legacy` | Linux kernel 2.6.32 and newer (RHEL / CentOS 6, SLES 11 SP1) |
| `hcimig-windows-amd64.exe` | Windows 10 / 11, Server 2016 to 2025 (on ARM: not as a machine to migrate, the new VM is x86) |
| `hcimig-windows-amd64-legacy.exe`, `-386-legacy.exe` | Windows 7, Server 2008 R2, 2012, 2012 R2 |
| `hcimig-darwin-arm64`, `-amd64` | macOS (manager and `hcimig ctl`) |

One binary holds every role: `agent`, `receiver`, `manager`, `collector`, `hyperv-host`, `ctl`.

## Security

- Control and data are TLS. Nodes pin the manager's certificate fingerprint, and both ends of a copy
  prove the job token with an HMAC bound to the certificate.
- Platform sign-ins are never returned by the API and are kept encrypted on the manager's data disk, or
  in memory only if you choose.
- Console passwords are stored as PBKDF2 hashes; failed sign-ins are locked out per address.
- Logs and diagnostics bundles are redacted before anything is stored.
- The design has **not been reviewed by a third party**. Do not expose the console to the internet;
  the public port for remote sites serves only what a remote machine needs.

Details: [docs/security.md](docs/security.md) and the threat model in
[docs/reference.md](docs/reference.md#threat-model-machines-at-other-sites). Please report a security
problem privately to the maintainer, not in a public issue.

## Support, licence and credits

- **Support:** community only, through this repository's issues. No warranty: test with a machine
  that does not matter before you migrate one that does, and keep the source until you have checked
  the new VM.
- **Licence:** [Apache License 2.0](LICENSE); see also [NOTICE](NOTICE). It covers hcimig's own code
  and grants no right to any trademark. The boot images contain Ubuntu packages, the Ubuntu
  kernel, firmware and GRUB, which keep their own licences: the list, where their source is, and the
  licence texts are on each image (folder `licences`) and next to each release
  (`THIRD-PARTY-PACKAGES.txt`, `THIRD-PARTY-LICENSES.txt`).
- **Credits:** a community build by Tong Kumkong.
