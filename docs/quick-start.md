# hcimig: quick start

> **hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.**

hcimig moves machines to Sangfor HCI (or SCP). The machine you move (the **source**) keeps
running while its disks are copied; at a time you choose you press one button (the **cutover**) and the
new VM on HCI takes over. Nothing is changed on the source unless you choose it.

You need one file: **`hcimig-manager.iso`** ([download the latest](https://github.com/tongKumkong/hcimig-community/releases/latest/download/hcimig-manager.iso)). Everything else is downloaded
from the manager's own web page.

Thai: [quick-start.th.md](quick-start.th.md)

## 1. Start the manager (about 5 minutes)

1. Upload `hcimig-manager.iso` to your HCI, where ISO images are kept.
2. Create a VM:
   - 2 vCPU, 4 GB memory (2 GB is the minimum)
   - CD drive: `hcimig-manager.iso`
   - **one empty disk, 5 GB.** The manager keeps its data on it. Without it, a restart starts from nothing.
   - one network card, on a network that the sources and the new VMs can reach (a closed network, or none that
     reaches everything: [operations.md](operations.md#25-a-closed-network), section 2.5)
   - Secure Boot off
3. Start the VM and open its console. After about a minute it shows:
   - the manager's **address**
   - the **setup code** (8 digits)
4. No DHCP on that network? On the VM's console press **2** and type a fixed address.
5. In a browser open `https://<address>:8443`. The browser warns about the certificate once: choose
   *Advanced*, then *Continue*.
6. Type the setup code and a password of your own (10 characters or more). Press **Set password and
   sign in**.

## 2. Say where the new VMs go

1. Open **Destinations**.
2. Press **Add a Sangfor HCI** and sign in: the HCI's address, an administrator's name and password.
3. Pick the **network and datastore** for the new VMs. *Automatic* uses only the virtual datastore
   (aSAN). An iSCSI, FC or NFS datastore is used only when you pick it here. The own disk of one node
   (local) cannot be used when the HCI has several. New VMs copy in that network: they need an address there (DHCP) and a
   way to the manager. A closed network has neither? Open **Copy over another network** and choose one that has.
4. Press **Save destination**. The manager uploads its boot image to that HCI in the background.

From now on hcimig creates each new VM on that HCI by itself.

No HCI sign-in, only SCP? Add the SCP instead (**Add an SCP**): hcimig then makes the VMs through SCP. A resource pool where SCP's admin project has one network to copy on is set up by itself (its row says **Ready**). Where it has several, choose in the pool's row the network the new VMs copy on (it must reach the manager) and press **Use this pool**; **More settings** has the datastore, VM group, name and boot image.

## 3. Add a machine

Press **Add a machine** (top right) and choose what the machine is.

| The machine is | Choose | What you do |
|---|---|---|
| A VM on VMware | **VMware VM** | Sign in to vCenter or ESXi. Press **Migrate** on the VM. Nothing is installed in it. |
| A VM on Nutanix AHV | **Nutanix AHV VM** | Sign in to Prism (Prism Element, not Prism Central). Press **Migrate** on the VM. Nothing is installed in it. |
| A running VM on Sangfor HCI managed by SCP (6.11.3 or newer) | **Sangfor HCI VM**, then **HCI with SCP** | Sign in to SCP. Press **Migrate** on the VM. Nothing is installed in it. |
| A powered-off VM on Sangfor HCI without SCP | **Sangfor HCI VM**, then **HCI only** | Sign in to HCI. Press **Migrate** on the VM. A running VM has to be shut down first. |
| Any Linux machine | **Linux** | Choose the card that names its system. Copy the one line shown then and run it on the machine as root. |
| Any Windows machine | **Windows** | Choose the card that names its Windows. Copy the one line shown then and run it in PowerShell as Administrator. |
| A VM on Hyper-V | **Hyper-V VM** | Choose the card that names the host's Windows. Copy the one line shown then and run it on the Hyper-V host in PowerShell as Administrator. It installs a service on the host (nothing in the VMs), and the window can then be closed. Tested on one host version so far (Windows Server 2022); the check on the host says so on another. With `--foreground` added, it runs in the window instead and stops when the window is closed. |
| A VM on another platform (Proxmox VE, KVM, Xen, a cloud) | **Linux** or **Windows** | Run the one line inside the VM, as for any machine. Too old for the agent, or switched off: start the VM from `hcimig-source.iso`, or send its disk from the host ([how](hardware.md#a-vm-on-proxmox-ve-or-kvm)). |
| A physical machine that is too old for the agent, or any machine that is switched off | **Powered-off machine** | Download `hcimig-source.iso` from the page and start the machine from it. It finds the manager by itself and only reads the disks. |

An old VM (Windows XP or Server 2003, CentOS 5) stays on while it is copied: choose the platform it runs
on, not **Powered-off machine**.

The machine then appears in the console with a set-up form. If it does not, look at the line under the
command: it says whether a machine has fetched the program, and after a minute without one which port
to open (TCP 8443 from that machine to the manager, unless you chose another).

**Many machines, and a list of them already?** Under the kinds of machine, **Plan from a list** reads
an RVTools export or a CSV (`docs/example-list.csv` shows the columns). Before anything is connected
it says how many machines there are, how big, which systems hcimig has been run with, and which need
the agent and why: from the list only, each machine is checked again when it is added. With the
platform connected, the same list with a `wave` or `destination` column filled in is matched to the
VMs, shown as a preview, and applied. See section 2.4 of `docs/operations.md`.

## 4. Copy

1. On the set-up form check the name, the CPU and memory, and where the new VM goes.
2. Under **The source at cutover** keep **Leave it as it is** unless you want hcimig to take the
   source off the network or shut it down for you. You can still change this at the cutover.
3. Press **Save and start**.

hcimig creates the new VM and makes the first copy. This takes as long as the disks are big. After
that it copies only what changed, as often as you chose on the form. The source keeps running the
whole time. You can close the browser.

**Today** shows what needs you. **All machines** shows everything, with what needs you first.

## 5. Cut over

Do this in a maintenance window, when the machine may be offline for a few minutes.

1. Open the machine and press **Cut over…**. Read what the page says it will do, then confirm.
2. hcimig makes the last copy, prepares the system for HCI (drivers, boot) and starts the new VM.
   Measured on the test lab: 1 to 4 minutes. With some sources hcimig first
   compares the whole disk once while the machine keeps running; the page says so and how long.
3. Sign in to the new VM and check it: network address, services, applications.

Mind the address: with **Leave it as it is** the source keeps running with its address. When that
address answers on the new VM's network, hcimig does not start the new VM: the machine shows
**The new VM waits: the source's IP address is in use**. Take the source off the network (or shut it down), then
press **Look again and start**. An address from DHCP does not count when the new VM gets another one.

Changed your mind before the cutover? Nothing happened to the source. Remove the migration with
**Remove…** and the source is as it was.

## 6. When something goes wrong

The page says what went wrong and what to do, in one sentence. If that does not solve it, send the
diagnostics file to whoever supports you:

- **Everything** (the manager's log and every machine's copy log of the last 24 hours): the
  download icon at the top of the console, or **Settings**, section **Troubleshooting**,
  **Download diagnostics**. When in doubt, send this one.
- **One machine only** (its whole history): open the machine and press **Download diagnostics**. It
  is under **Actions** while something is wrong with it, otherwise in the tab **Activity**.

The files have host names and IP addresses in them. They have no passwords and no tokens. Add one
sentence: what you did, and what you expected.

## 7. What has been run for real

All of this was run on one lab (VMware ESXi 6.5 with vCenter 6.7, Sangfor HCI 6.12, Sangfor SCP
6.12.0, Hyper-V on Windows Server 2022, Nutanix AOS 7.3). Start with machines that are not critical.

| Way | Run on real systems |
|---|---|
| VMware VM | Yes: Ubuntu 22.04 and Windows Server 2022 |
| Sangfor HCI VM, HCI with SCP (running) | Yes: Rocky Linux 9 and Windows Server 2019, one disk each |
| Linux (agent) | Yes: Debian 12, Ubuntu 24.04, Rocky Linux 9, CentOS 6 |
| Windows (agent) | Yes: Windows Server 2019 and 2022, Windows 7 SP1 |
| Powered-off machine (boot ISO) | Yes: Windows Server 2003 R2, CentOS 3 to 5 and newer Linux |
| Nutanix AHV VM (running) | Yes: Windows Server 2022, one disk, on one cluster (AOS 7.3) |
| Hyper-V VM (running) | Yes: Windows Server 2022 guests of generation 1 and 2, and Linux guests, on one host (Windows Server 2022) |
| Sangfor HCI VM through HCI only | Yes, on HCI 6.12: Windows XP SP3, Vista SP2 and Server 2008, one disk each |

## 8. Good to know

- **Ports.** The sources and the new VMs connect to the manager on TCP 8443. The disk data goes from
  the source to the new VM on TCP 7443, or through the manager on 7443 when they cannot reach each
  other.
- **The manager's console** (the VM's screen): **1** asks DHCP again, **2** sets a fixed address,
  **7** shows the admin token (for scripts and `hcimig ctl`), **8** resets the console password (it
  shows a new setup code).
- **Update the manager:** replace the ISO with a newer `hcimig-manager.iso` and restart the VM. Its
  data stays on the disk.
- **Clean up:** after a cutover the agent removes itself from the new VM and from the source. The
  machine's page lists what was put where and what was removed (**Clean up**).
- **BitLocker:** a Windows system volume under BitLocker read through the platform (not with the
  agent) asks for its recovery key at the new VM's first start. That is expected: have the key at
  hand. Details in `docs/after-migration.md`, section 11. Before a PC under BitLocker is started from the
  boot ISO, suspend it (`docs/hardware.md`, section 1), or the old PC can ask for the key as well.
- **Every change** hcimig makes to a source, to the platforms and to a new VM is listed in
  `docs/changes.md`, for the teams that own those systems.
- **What to check on the new VM**, per operating system: `docs/after-migration.md`.
- The full guides are the project's `README.md`, `docs/operations.md` and `docs/reference.md`.
