# Running hcimig at enterprise size

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This guide is for the engineer who runs a migration of thousands of VMs from hundreds of clusters with
one hcimig manager. It is written from the code as it is now. Where a sentence is in quotes, it is what
the product prints, word for word, so you can search for it.

Other documents:

- [README.md](../README.md): what hcimig is, its features, the quick start.
- [reference.md](reference.md): status per part, how a copy works, the boot image, logs.
- [docs/api.md](api.md): every API call.
- [docs/after-migration.md](after-migration.md): what is different on the new VM.
- [docs/changes.md](changes.md): every change hcimig makes on sources, platforms and the new VM, the overrides, and how to audit them.
- [docs/reference.md](reference.md#status--read-this-first): what is proven on real systems and what is
  only built. Where this guide and its status table differ, the table is right.

Names in this guide are made up: `vc-north` and `vc-south` (vCenter connections), `col-north` (a
collector), `hci-a` and `hci-b` (destinations), `scp-one` (an SCP connection), `Pool-A` (an SCP
resource pool), `tenant-one` (an SCP tenant), `w-finance` (a wave). Addresses are from the
documentation ranges (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24).

Contents:

1. [The two rules of the project](#1-the-two-rules-of-the-project)
2. [Planning](#2-planning)
3. [Sizing the manager VM](#3-sizing-the-manager-vm)
4. [Accounts and scopes](#4-accounts-and-scopes)
5. [Mapping rules: where each machine goes](#5-mapping-rules-where-each-machine-goes)
6. [Waves and cutover windows](#6-waves-and-cutover-windows)
7. [SCP as a destination](#7-scp-as-a-destination)
8. [The cutover night](#8-the-cutover-night)
9. [Upgrading the manager and the collectors](#9-upgrading-the-manager-and-the-collectors)
10. [Backup, restore, and a second manager](#10-backup-restore-and-a-second-manager)
11. [The audit record](#11-the-audit-record)
12. [Troubleshooting by symptom](#12-troubleshooting-by-symptom)
13. [Command line cheat sheet](#13-command-line-cheat-sheet)

Looking for one thing on the night? Section 8 starts with a list of its parts; section 12 is ordered by
what you see on the screen.

---

## 1. The two rules of the project

Keep these two rules in mind. Most of the behaviour below follows from them.

**It measures and adapts at run time.** No limit is fixed from a lab. The manager starts low, measures
how fast each host, datastore, site and destination answers, and adds work only while the numbers show
that more work gives more speed and does not make the platform slower. When the platform gets slower,
the manager backs off *before* the customer's own machines feel it. You can set ceilings in Settings;
you rarely need to. An agent on a running machine does the same with that machine's own disk: it
reads more at once while that brings more data, and less as soon as the machine's programs wait longer
for the disk because of it.

**It never touches a production source by default.** What is done to the source at the cutover is
`keep` unless someone chose otherwise: nothing, the source keeps running on the network. The other
choices are `disconnect` (its network cards are disabled in place, it keeps running) and `shutdown`.
Nobody chooses for you. The source's disks are only ever read.

A consequence: with `keep`, the source and the new VM must not be on the same network with the same
address at the same time. That is why a job made by a hand-written API request leaves the new VM off
after the cutover (`start_destination` defaults to `false` in `POST /api/jobs`). The console and the CLI
ask. The new VM of a machine that is switched off when it is added is left off as well, unless you say
otherwise (8.3, "Machines that are switched off").

---

## 2. Planning

### 2.1 One collector per VMware site

Without a collector, the manager reads VMware disks itself: every block crosses the link to the manager
only to be compared. A **collector** is a small VM the manager puts at a VMware site (4 CPU, 4 GB, no
disk, one VMXNET3 card, started from a copy of the boot image in COLLECTOR mode). Readers then run on the
collector, next to the disks, and only changed, compressed blocks cross the link. See reference.md,
"VMware site on a slow link: the collector".

All copies of the site are hashed, compressed and encrypted on the collector, so its CPUs limit them first.
Choose the number when it is made (**CPUs**, or `--cpus` on the command line; 2 is enough for one or two
copies at a time). On a VMware host that is short of CPU, the collector gets no more than a VM with 2 CPUs
would, whatever its number. Later, change CPUs and memory of the VM on the platform: an update of the
collector keeps what it finds. A collector made by an older hcimig keeps its size and gets the VMXNET3 card
at its next update.

Its memory limits how many VMs it reads at the same time. Every VM that was added has a reader there, a
program of its own: about 23 MiB while it waits and up to about 250 MiB while it copies. A quarter of the
memory is kept for the copies. Choose the size when the collector is made (**Memory**, or `--memory` in GB):

| VMs at the same time whose migration is not finished | Memory of the collector |
|---|---|
| up to 80 | 4 GB |
| up to 200 | 8 GB |
| up to 450 | 16 GB |
| up to 1,000 | 32 GB |

These numbers are calculated from readers that were measured, not from a collector with 1,000 of them. A VM
without room waits, says so and starts when there is room (section 12, "VMs wait to be read"). A machine that is finished
needs no room: its reader ends one hour after the migration, unless a copy left something on the source. The
machine stays in the list, and its reader is started again by itself when it is needed, for example when you
go back. That needs its connection: keep the connection to the platform as long as you may want to go back.

Plan **one collector per vCenter connection** (that is how the code ties them: a collector belongs to a
vSphere connection). A site that is far from HCI, or behind a slow tunnel, should always have one.

```sh
hcimig ctl collector deploy vc-north                 # recommended host, datastore, network; waits until it reports in
hcimig ctl collector deploy vc-north --datastore ds-01 --network 'VM Network' --ip 192.0.2.20/24 --gw 192.0.2.1
hcimig ctl collector status vc-north
hcimig ctl collector deploy vc-south --remote        # a VMware site elsewhere: it joins through the public address
```

The collector keeps the vSphere password in memory only. After it reboots, the manager sends it its VMs
again, if the manager still has the password. Otherwise the connection asks for it.

#### The vSphere account

An administrator's account works. For a role of its own give it these privileges, on the datacenter with
*Propagate*: a role on a VM folder alone does not reach the datastores. **Check** on the connection asks
vSphere for them and names what is missing.

| For | Privilege in vCenter | Id |
|---|---|---|
| Seeing VMs, hosts and datastores | the role *Read-only* | `System.Read`, `System.View` |
| Reading disk files (VMs that are off, running VMs on ESXi 6.x), and in the log of a running VM how long it stood still for a copy | Datastore: *Browse datastore*, *Low level file operations* | `Datastore.Browse`, `Datastore.FileManagement` |
| Reading over port 902 (running VMs on ESXi 7 and later, VMs with a snapshot, vSAN, vVol) | Virtual machine, Provisioning: *Allow virtual machine download* | `VirtualMachine.Provisioning.GetVmFiles` |
| Copying a running VM | Virtual machine, Snapshot management: *Create snapshot*, *Remove snapshot* | `VirtualMachine.State.CreateSnapshot`, `VirtualMachine.State.RemoveSnapshot` |
| Reading only what changed since the last copy | Virtual machine: Change configuration, *Toggle disk change tracking*; Provisioning, *Allow read-only disk access* | `VirtualMachine.Config.ChangeTracking`, `VirtualMachine.Provisioning.DiskRandomRead` |
| Shutting the source down at the cutover, starting it again after one that did not happen | Virtual machine, Interaction: *Power off*, *Power on* | `VirtualMachine.Interact.PowerOff`, `VirtualMachine.Interact.PowerOn` |
| Taking a source that is shut down off the start list of its ESXi host, so that it does not come back when the host restarts | Host, Configuration: *Virtual machine autostart configuration*; Virtual machine, Change configuration: *Set annotation* | `Host.Config.AutoStart`, `VirtualMachine.Config.Annotation` |
| Taking the source off the network instead | Virtual machine: Interaction, *Device connection*; Change configuration, *Modify device settings* | `VirtualMachine.Interact.DeviceConnection`, `VirtualMachine.Config.EditDevice` |
| Disks encrypted by vSphere | Cryptographic operations: *Direct Access* | `Cryptographer.Access` |
| Deploying a collector | Virtual machine: *Create new*, *Remove*, *Power on*, *Power off*; Datastore: *Low level file operations*, *Allocate space*; Network: *Assign network*; Resource: *Assign virtual machine to resource pool* | `VirtualMachine.Inventory.Create`, `VirtualMachine.Inventory.Delete`, `VirtualMachine.Interact.PowerOn`, `VirtualMachine.Interact.PowerOff`, `Datastore.FileManagement`, `Datastore.AllocateSpace`, `Network.Assign`, `Resource.AssignVMToPool` |

The names vary a little between vCenter releases; the ids do not. The rights for reading were not tried one by
one with hcimig on a real vCenter yet.

### 2.2 What the manager limits, and how it adapts

A copy passes through **gates**. When a gate is full, the copy waits its turn and starts by itself. The
row shows what it waits for (`queue_for`), its place (`queue_pos` of `queue_len`) and the machine it
waits behind (`queued_behind`). A cutover never waits at a gate for another machine's copy: not with its
final copy, not with the copies before it (its own, or those of its application group: 6.1), and not with
the copy ahead of its planned time (section 6). The machines of one application group take turns among
themselves, and so do the copies ahead of planned times. Times without copies, and limits, can be set too
(8.6, "Times and speed").

In a line, a copy of what changed goes before first copies and before copies that compare everything: it is
over in minutes, they can take many hours. Within each kind the one that has waited longest goes first. The long
copies keep half of the places all the same. Where only one copy runs at a time, the next free place is
theirs once others went before them for an hour.

| Gate | Starts at | Ceiling (default) | Setting (`POST /api/options`) | How it adapts |
|---|---|---|---|---|
| One source host (an ESXi host) | 1 copy | 4 | `copies_per_host_max` (1 to 16); `copies_per_host` fixes a number instead | measured, see below |
| One Nutanix cluster | 1 copy for each node | 4 for each node | the same two, for each node | measured, see below |
| One datastore the new VMs write to | 4 copies | 16 | `copies_per_datastore_max` | measured |
| One other site (a collector, a Hyper-V host, or an address at another site) | 4 copies | 16 | `copies_per_site_max` | measured |
| All copies of this manager | – | 100 | `copies_total_max` | a ceiling only |
| A speed limit that several copies share | one copy for each 10 Mbit/s, at least 2 | the same | *Times and speed* (8.6) | fixed |
| New VMs created at once on one destination platform | 2 | 8 | `creates_per_destination_max` | measured |
| Readers a batch starts at once | 4 | 32 | `batch_parallel_max` | measured |
| SCP hand-overs at once in "Hand over again" on many machines | 2 | 8 (at most 100) | `handover_parallel_max` | measured |

0 in any of these settings means "the default".

In the console they are in *Settings > Copying and cutover > Ceilings for large sites* (admins): one field
each, with its default; an empty field is the default, and only what you change is sent. The change is in
the audit record as `settings.change`, with the values.

**Many branches with slow links.** Sixteen copies at 20 Mbit/s bring 40 MB/s together. With hundreds of branches
it is then the ceiling of the datastore that lets the others wait, not its storage. Raise *Copies at once writing to
one datastore* there, for example to 60: hcimig still begins with 4 and adds one at a time, for as long as the total
grows.

**Free space on a source datastore** (`internal/spaceguard`, `internal/manager/spacefloor.go`): the last
two fields of that list are not ceilings but a floor. A running VM of VMware, Nutanix or Sangfor SCP is
copied from a snapshot, a running Hyper-V VM from a checkpoint, and that grows on the storage of the VM's
disks for as long as the copy runs. A datastore that fills up stops every VM on it, so hcimig keeps a part of it free:

| Setting (`POST /api/options`) | Default | Range | Meaning |
|---|---|---|---|
| `source_free_pct` | 5 | 1 to 50 | this share of the datastore (or the volume of a Hyper-V host, the storage container of a Nutanix cluster) stays free |
| `source_free_gib` | 10 | 1 to 100000 | and at least this much, whatever the size of the store; the default 10 GiB is never more than a quarter of a small store |

The floor is the larger of the two. It has no off switch. Both defaults are first values, not measured on
a production site: raise them where datastores are shared with machines that grow fast.

- **Before a copy**: the reader reads the free space and the capacity of the datastores the snapshot will
  grow on (those of the VM's disks, and of its snapshot directory when that is elsewhere), in one call.
  Under the floor, no snapshot is taken and the VM is not touched. From its second copy on, what the VM
  wrote between its last two copies is added to the floor for this look (the rate it wrote at, times how
  long its last copy took, doubled): a VM that writes a lot needs more room than the floor alone.
- **During a copy**: the same look about every 2 minutes (between 30 seconds and 10 minutes: more often
  near the floor, less often when the platform answers slowly). The copy is ended, and its snapshot
  removed, when the free space is under the floor, or when it falls so fast that the floor would be
  reached in under 10 minutes and before the copy can end. What was copied is kept.
- **During a copy, on Hyper-V**: it is also ended when merging its checkpoint could fill the volume. The
  checkpoint's files are merged into the VM's disks, and a dynamically expanding disk file can need as much
  again before they go; a volume that fills up then pauses every VM on it. What counts is the size of the
  checkpoint's files, for each disk at most what its own file lacks to its full size, and half as much
  again, because the VM writes on until the merge is over. hcimig learns from each merge: what did not make
  the disk file grow was written over older data, and does not count at the next copy. Only for a VM with
  change tracking, whose next copy goes on from there, not for a final copy, and not when the copy is
  through in less than 10 minutes. Few VMs ever meet this: the checkpoint has to hold about 40 % of what was
  free when the copy began.
- **What happens to the machine**: it is not a failure to look at. Its line says "waits: its source
  datastore is short of free space", with the datastore, its free space and the floor, and the copy is
  tried again by itself after 15 and 30 minutes, then 1, 2, 4 and 8 hours. Only when the sixth try finds
  the datastore still short does the machine count as one that needs you. The count starts again each time
  a copy got on, that is, compared at least a twentieth of its work more than every copy before it: a large
  VM whose snapshot uses up the room every few hours is copied in parts until it is through. A copy that
  gets no further counts, also when it waited for something else in between (a merge that still runs, a
  lost connection): without a record of what was written each part starts at the first block and ends at
  the same place, and no source is read like that without an end.
- **At a cutover**: the final copy is under the same rule, but is never tried again by itself. The
  cutover did not happen and nothing was switched; a source that was taken off the network for it is put
  back (section 8.8, and changes.md 3.1). With "shut the source down first" the VM is off when it is
  read: no snapshot grows, and the rule does not apply.
- **A VM that is off** is read without a snapshot that grows, and is not concerned.
- **Where you see it earlier**: when a machine is added, a running VM on a datastore under the floor has a
  pre-check line that says so; the check of a vSphere connection names the datastores under the floor
  (as information: a datastore that is full on purpose, for ISO files, is no fault of the connection).
  That line is made with the floor the reader was started with: for a VM read through a collector or a
  Hyper-V host that is the default floor until its first copy, whatever Settings says; the copies
  themselves always use the floor from Settings.
- **vCenter's numbers**: vCenter renews a datastore's free space only about every half hour by itself.
  When the number has not moved since the reader's last look, it asks vCenter to refresh that datastore
  first (`RefreshDatastore`: a read on the host, nothing on the datastore changes). An account that may
  not ask is served with vCenter's numbers as they are, and the step says so (`numbers_may_be_old`).
- **vSAN**: the free space of a vSAN datastore is the cluster's raw free space, before its storage
  policy is applied (a mirrored object takes twice what the guest writes), and vSAN itself asks for more
  slack than 5 %. Set the floor higher for vSAN (25 to 30 per cent is what VMware recommends to keep
  free). hcimig does not read the policy. Not run on a vSAN yet.
- **Nutanix**: the storage containers of the VM's disks are looked at (`usage_stats`). A Nutanix
  snapshot keeps the old content of what the VM overwrites, also between two copies. A cluster that is
  95 % full takes no writes any more, so the floor lies above that mark: with the default, 10 % of the
  container stay free. A copy that finds less also removes the snapshots kept for the VM: the next copy
  compares the whole disk. All containers of a cluster share its storage, so moving the VM to another
  one does not help.
- **SCP's numbers**: the reader takes the datastores of the VM's disks from SCP's own list. When SCP does
  not show them to the account, the step `source.snapshot` says so and the copy runs without this look.
- **HCI without SCP as a source**: no look; its VM is off while it is read.

Built and tested against simulated platforms; not yet run against a real datastore that fills up.

**What a running VMware VM feels of its copy** (`internal/vmware/vmwait.go`): while a copy reads, the VM writes
into a snapshot, and the copy's reads load the same disks. On VMFS a write into a snapshot costs several, so a
busy VM can get much less from its disks for as long as the copy runs; a first copy of 5 TB at 100 MB/s takes
14 hours. Start the first copy of a busy VM at a quiet time.

- The reader asks vSphere how long the VM's own writes and reads take: for the half hour before the snapshot,
  and once a minute while the copy reads. The VM is compared with itself. There is nothing to set.
- When it waits clearly longer than before (twice as long, at least 5 ms and at most 10 ms more) in two
  looks, the copy reads half as much for some minutes, or a quarter when the VM waits more than 20 ms longer.
  When that helps, the copy goes on slower and tries more again every ten minutes. When it does not, the wait
  comes from the snapshot itself or from the VM's own work: the copy goes on at full speed, so that the snapshot
  is gone sooner, and tries again later. For a few ms the copy does not give way: it would only take longer, and
  the VM would write into its snapshot for longer.
- With *Full speed* (section 8.6) the copy does not give way to the VM either.
- The record says it in the step "What the source VM feels of the copy", as a warning when reading less did
  not help. If the VM's users notice it, pause the copy: the snapshot goes, and with a trusted change record
  the copy goes on where it was (section 8.6). The step "Remove the snapshot" ends with how long a write and a
  read took on the VM, before the copy and during it.
- The final copy of a cutover is not held back. A VM that did next to nothing in the half hour before the
  copy, and a server without these counters, are not compared.
- A snapshot can move the VM's clock: VMware Tools can set it to the ESXi host's time when one is taken and
  again when it is removed, so at the start of a copy and at its end, also when the periodic synchronization is
  off. When the host's clock and the reader's are more than a minute apart, the first copy waits for a person
  before anything is done to the VM (section 12.4).

Tested against a simulated vCenter only.

**The moment a running VMware VM stands still for a copy** (`internal/vmware/stood.go`, `internal/manager/stood.go`).
ESXi stops a running VM for a moment when a snapshot of it is made, and again when it is removed. Mostly that is
a fraction of a second. On busy or slow storage it can be seconds, and the VM answers nobody in that time: a
server that stands in for it may take over, and a program that looks for it every second may give it up.

- hcimig reads in the VM's own log (`vmware.log`, beside its disks) how long it was. The record says it for each
  copy of a running VM except the final one, in the step "Remove the snapshot". It says nothing where the VM
  writes no log or the log cannot be read; the copy is the same then.
- When a copy stopped the VM for 2 seconds or more (1 second where another server stands in for this one), its
  copies start by themselves **once a day** from then on, in the hour in which the VM does least, outside the
  times without copies (8.6). That is seen from vSphere's numbers of the last day; without them it is about
  03:00. The first copy does not count, and a machine that is copied once a day or less often, or only when you
  ask, stays as it is.
- The machine's settings say so, with one button for what was set before. Once you have set how often the machine
  is copied, hcimig leaves it at that.
- A cutover gets no longer by it than by what was written since the last copy, and a planned one gets a copy
  shortly before its time (section 8).
- Two servers that stand in for each other are not copied within the same two minutes (one that is
  copied more often than every three minutes leaves the other one half of its interval).
- Copies that come more often do not make the moment shorter: since vSphere 6 it depends on what the VM and its
  storage do right then, not on how much was written since the snapshot.
- **A VM of which nobody may take a snapshot while it runs**, because the maker of its software forbids it: set
  *Copy changes automatically* to *Only when I ask* and copy it while it is shut down. A VM that is off is read
  without a snapshot. Or install the agent in it: the agent takes no snapshot of the VM.

Tested against a simulated vCenter only.

**A Windows machine with the agent: nightly jobs beside a copy.** The copy gives way to programs at normal disk
priority. Windows starts the program of a scheduled task at low disk priority unless the task names another one,
and beside anything that reads at normal priority, a copy too, such a program gets only one or two reads a
second. So do not let a job that must be ready by the morning (a report, an export, an index) run beside a first
copy: start the copy after it, keep copies of this machine out of that time (*Times and speed*, 8.6), or pause it then.
The final copy is short, and the later copies are too.

**A VMware VM whose disks run through an I/O filter**: products for replication and continuous backup can put a
filter into the write path of the disks they protect. A copy of the running VM takes a snapshot and removes it,
and a filter that does not fit its host can make the VM hang or stop at that. vSphere names the filter with the
disk, so hcimig says it in the list of VMs and in the machine's pre-check, with the filter's id. Before the first
copy, take the VM out of that product (this takes the filter out of its disks), or copy it while it is off: then
there is no snapshot. When it has to stay protected, ask the maker whether the filter is supported on that ESXi
build. hcimig does not hold the copy back for it. ESXi's own filter for the limits of a storage policy is not
meant. Not seen on a real filter yet.

**A VMware VM that another product made and looks after** says so in the list of VMs and in the preview of a
planned list, with the key that product has in vCenter. It can change the VM, or delete it and make a new one,
also while it is copied. The desktops of a pool (virtual desktops made from one golden image) are such VMs: do
not migrate them one by one. Move the golden image, and the desktops that belong to one person and are never
thrown away, and build the pool new on the destination with its broker. Small helper VMs of vCenter itself are
left alone too: they mean nothing without it. Other products mark ordinary VMs that they run for their users:
ask who runs that product before you migrate them, so that it does not touch the source meanwhile. Not every
product sets the mark, so look at the names too when you take a whole cluster. hcimig does not hold a copy
back for it, and "all" takes these VMs along. Not seen on a real broker yet.

**Per host** (reference.md "Several machines of one host", `internal/manager/pace.go`):

- A host starts with one copy at a time. Each copy reports how much it read and how long the host took.
  The manager adds that up per host: MB/s in total, and milliseconds per MiB.
- When another machine of that host waits and the running copies have been measured, the first one
  in the line starts as a **try** with one more at once.
- Several limits can be reached together, for example a Nutanix cluster's and the datastore's. The try then
  counts for each of them, and each keeps its own number by its own measurement.
- The try stays only when the host delivers clearly more in total (at least half of one copy's speed
  more) **and** does not take more than 1.5 times as long per MiB. A host that answers slower is slower
  for the customer's machines too. That ends the try, whatever the total says.
- A try that does not stay is taken back: that one copy is paused (what it wrote is kept) and waits its
  turn again. The next try on that host is in 30 minutes, then twice as long after each failed try, up
  to 6 hours.
- At a number that stayed, the host is watched. When it takes more than twice as long per MiB as when
  the number was taken, three measurements in a row, new copies wait at one fewer. Running copies are
  not paused: a long copy that is stopped has to read its source again.
- A try that ends without a result (another copy of that host ended or started meanwhile, or the copies
  read too little to tell) does not stay as one copy more than the number: it is paused like a try that
  did not stay, and waits its turn.
- **A cutover's final copy comes first** (`internal/manager/cutoverfirst.go`). While it reads its source
  (the source is off, off the network or paused), every other copy from the same host or through the
  same site (collector, link between sites) is paused at a block boundary: its source releases its
  snapshot or checkpoint, what it wrote stays on its new VM, and it waits in the line. No new copy starts
  from that host or site. The destination's datastore is not part of this rule (one HCI usually has one
  datastore for every machine, so holding it would hold every copy for unrelated cutovers); the
  datastore keeps only its own count of copies at once. When the final copy
  has read its source (the new VM adapts the system), they go on by themselves. So they do while the final
  copy waits for a source that is still shutting down after ten minutes (8.4). Each one's record says
  "gives way to the cutover of <name>" and, at the end, either "this copy goes on" or, when the host's
  or the site's own line still holds it, "this copy takes its place in the line again (waits for …)".
  The copy before a cutover (its source keeps
  running) and other final copies do not give way. What it costs the paused copy: its next pass reads
  again what was written since its last good copy (all of the disk where the source keeps no record of
  its writes, such as a first copy) and sends only what the new VM does not have yet. A paused copy
  that was comparing every block goes on from what it compared where that is provably right: section
  8.6, "When a paused or stopped copy goes on".
- **A Nutanix cluster** has one storage for all its hosts, so its copies take turns together: every
  number for a host counts once for each node. A cluster of three nodes begins with three copies and
  goes to twelve at most by itself. It is measured like a host, and watched from the number it begins
  with. The final copy of a cutover does not pause the other copies from it. Before you raise the
  ceiling: a copy holds one iSCSI session for each disk of its VM, and Nutanix advises at most 20 for
  each controller VM.
- A source that names no host (an agent inside the machine, Hyper-V) is not held at the host gate.

**Per datastore and per site** (`internal/manager/pace.go`, `internal/manager/paceflow.go`, since 2026-12-25):
they begin with four copies at once and are found out in the same way. Because their copies are often
held back by something else (a slow source, or work that is mostly done before and after the copying),
the manager also looks at which part of their time the copies wait for the datastore or the link, in
windows of 45 seconds:

- Less than a fifth, while the number is used up and a machine waits: it takes one more, and one more
  with every such window, up to the ceiling in Settings. So a fleet that is kept in sync with many short
  copies, or a few machines with slow sources, do not hold everybody else in the line.
- Half or more: what came on top of the number found by trying is taken back. Copies that run go on,
  and new ones wait until enough have ended.
- A copy that reads whole disks (a first copy) takes such an extra place only after the one before it
  was seen at work for a window. A wave of first copies never takes all of them at once.
- "Answers slower" counts only while the copies wait for the datastore or link, and never takes the
  number below the four it begins with.

**A copy over a link that people need** (`internal/proto/giveway.go`): a copy from a branch goes over the link
that the tills, the telephones and the programs there use. By itself it would fill the queue in the router in
front of the link, and every question to the head office would wait in it. So a copy to another site measures how
long the round trip of its own connection takes, and sends as much as the link carries with a short queue. There
is nothing to set.

- Alone on the link it is about as fast as without this. When others need the link it takes less, down to a tenth
  of what the link gave it (but never below 0.5 Mbit/s), and more again within seconds when they are done. The
  machine's page says meanwhile that the link is busy, and the step "Share the link to the new VM" says at the end
  for how long.
- The final copy keeps half of what the link gave it, because the machine stands still for it. Ordinary copies over
  the same link give way to it.
- When the link stays full, the copy finds out why: after one to two minutes, and then every ten minutes, it takes up
  to half of its usual speed for at most 25 seconds. If other people or programs are sending, it goes back to a
  tenth. If it is only a download *into* the site, which uses the other direction of the link, waiting helps nobody,
  and the copy goes on at full speed.
- A link that others fill all day leaves an ordinary copy a tenth. (Each copy sends at least 0.5 Mbit/s, so many
  copies over a narrow link take more than that together.) The time left on the machine's page is measured,
  so it shows that. When that copy matters more, set *Times and speed* to *Full speed* for its machine (8.6), or for the
  hours in which nobody works: it then takes what it gets, and the others wait.
- Within one building (a round trip of less than 2 ms) nothing is held back.
- Not covered: what a manager here reads over the link from a platform at the other site (put a collector there,
  section 2.1), and a link on which a proxy or a WAN optimizer answers for the other end.

**The first copy of a machine at another site** (`internal/manager/farsource.go`): the page on which the machine is
set up says beside its disks how much its first copy sends over the link at most, and about how long that takes;
`hcimig ctl` says it when the machine is set up.

- The size is what is in use on the disks. Empty blocks are not sent and the rest is packed, so mostly it is less.
  Where the source does not say what is free on them, the size of the disks counts: a VM that is read through its
  platform, a Linux with a kernel before 4.12, a volume that is not NTFS.
- The time goes by the fastest copy from the same site in the last 30 days, or by the limits that hold for it (8.6) where
  they are lower. Times without copies are counted too. Until a copy has run, it is given for 20 and for 100 Mbit/s.
- A mobile link has an allowance for each month. Compare it with the size, and leave some for the copies after the
  first: each of them sends what was written since the one before. A longer interval sends less where the same places
  are written again and again.

**Several disks of one machine** (`internal/manager/diskpace.go`): a copy can read up to four disks at once
(8.3, "Several disks"), and each of them counts at every gate like a copy of its own.

- While a machine waits for its turn at a gate, or one more copy is being tried there, the copies at that
  gate read one disk each.
- Otherwise they share the places that are left. A host goes up to its ceiling, unless one more copy was too
  much for it lately; a datastore and a site do once the copies there hardly wait for them. A number that you
  fixed holds for the disks too.
- All copies that read from one SCP share eight disks, and each has at least one.
- A cutover is not held back.

In the console: *Settings → Copies at once per host* shows what was found for each host and can fix a
number ("Always one at a time", "Always 2 at once", ...). With a fixed number, nothing is tried.

**New VM creation** (`internal/manager/create.go`): machines saved with "Save and start" wait in a line
per HCI. The manager starts with 2 creations at once, adds one when creations keep coming back about as
fast as the fastest it has seen, and halves the number when one fails or takes far longer (2.5 times the
fastest). Before a VM is created, the datastore must have room for it **and** for the new VMs already
created there whose first copy has not finished (their disks are thin and fill as they are copied). If
not, the machine waits in the line with the reason. It does not fail.

**Reading VMware disks** (`internal/vmware/disk.go`, `raTune`): one HTTPS request to vSphere delivers a
roughly fixed speed, so a reader keeps several requests of 8 MiB in flight. It starts with 4 at once and
goes up in steps of 2 to at most 16 (128 MiB in flight). Once per 10-second window it looks at the
result. A step up stays only when reading got at least 5 % faster; otherwise it is taken back and
nothing is tried for six windows. When reading becomes much slower (below 60 % of the speed when the
level was chosen), it goes down. When the copy asks for less than the requests could deliver, nothing
changes. The next pass of the same disk starts at the level that worked.

**Which way VMware disks are read** (`internal/vmware/way.go`): the disks of a powered-off VM, and on
ESXi 6.x those of a running one, can be read as files over HTTPS or, from ESXi 6.7 on, over NFC (port 902 of
the host the VM is on). With vCenter the files pass through vCenter, for all copies of a site; NFC comes
straight from the host. Where a copy begins to read a whole disk of 1 GiB or more, each way reads for up to 3 seconds, once for a
host. NFC is taken when it is at least as fast and gives the same bytes. The later copies of the VM and the
final one measure nothing and read the way that was found; so does the final copy of a VM on ESXi 7 or later that
was read over NFC while it ran and is off now. When NFC fails, the files are read over HTTPS as before. The
job's log says `disks on <host> are read over NFC from now on` or `are read through <vCenter>`, with both
speeds. To have it, open TCP 902 from the manager or the collector to the hosts.

While a powered-off VM is read over NFC its disk is open on the host, and the host may refuse to start the VM.
Stop or pause the copy first. When the final copy has read the source, the disk is closed within seconds.

**Disks on vSAN or vVol, and disks encrypted by vSphere (VM encryption)** have no file that holds what the VM
sees. They are read over NFC only, running or off, so port 902 must be open and the host needs ESXi 6.7 or later
("On ESXi before 6.7", below). The account needs one more privilege for an encrypted disk: "Cryptographic operations > Direct Access" (`Cryptographer.Access`) on the
VM. The host hands the data out in the clear: **the new VM's disk is not encrypted**, and the machine's page
says so. When the host refuses a disk, the copy ends with the host's words. Not run on a real vSAN, vVol or
encrypted VM yet. These stay refused: raw device mappings, shared disks, disks on persistent memory and, while
the VM runs, independent disks.

**A VMware VM with a snapshot, and a linked clone**, is copied as it is. The disks are read over NFC only,
running or off, so port 902 must be open and the host needs ESXi 6.7 or later. hcimig's own snapshot of a
running VM goes on top for the time of the copy; the owner's snapshots stay, and nothing of them is removed, merged or renamed. A snapshot younger than
a day is taken as a backup's and is waited for first (section 12, "A machine waits for another program on its source").
VMware's change tracking is not switched on for such a VM, because a tracking that begins on top of a
snapshot leaves writes out on some releases: every copy then compares the whole disks, the final one too. A
tracking that was on before the snapshot is used. When nobody needs the snapshot, delete it before the
first copy: the cutover gets shorter. When somebody deletes it during a copy, that copy is not relied on and
the next one compares. Tested on fakes only.

**On ESXi before 6.7** a disk that only NFC can read cannot be read from outside: the NFC service of such a host
answers, but does not have the way of reading that hcimig uses. This concerns a VM with a snapshot, a linked
clone, disks on vSAN or vVol and disks encrypted by vSphere. All other VMs there are read as files over HTTPS,
running or off, and need no port 902. hcimig asks the host before it touches the VM: no snapshot is taken and
nothing is set on it. The connection check names the hosts and the VMs ("VMs with a snapshot on older ESXi
hosts"), and the machine says it when it is added and when a copy is started. What works for such a VM:

- the agent inside it, or the boot image;
- moving it to a host with ESXi 6.7 or later;
- a full clone made in vCenter on a VMFS or NFS datastore, copied in its place. A clone holds what the VM had
  when it was made: shut the VM down before you make the one you cut over with;
- deleting its snapshots, if nobody needs them. That does not help a linked clone.

VMware documents this way of reading from vSphere 6.7 on. hcimig has read a disk with it on ESXi 8.0.3; a real
ESXi 6.5.0 does not have it. A host is asked again when it runs another build.

**Reading VMware disks over NFC** (`internal/vmware/nfcread.go`): ESXi 7 and later serve the disks of a
running VM only over NFC (port 902 of the host). The host serves one NFC session one buffer after the
other, so a session asks for 4 buffers of 1 MiB, the size VMware found fastest, and for zeros to be left
out. A copy starts with one session for the disk it reads, tries two and then four, and keeps a step only
when the host then delivers at least half as much again.

- The buffers are part of the host's NFC memory, 96 MB on current releases, which backups and clones
  need too. One copy takes at most 16 MiB of it, four copies from one host 32 MiB together: the second to
  start may have two sessions, the later ones one each. A final copy may take 16 MiB. Hosts before 7.0
  have less of this memory: there a copy has one session.
- A disk that is not read for 3 seconds gives its sessions back.
- When the host ends a session or gives no further one, the copy goes on with those it has and asks for no
  more. When it gives none with these buffers, the copy reads with one session and the host's own buffer
  size (64 KiB).
- The job's log says the number: `NFC session(s) at once now`, or `the host gives this copy no more NFC
  sessions`.

**Where the host is reached** (`internal/vmware/hostaddr.go`): on the VMkernel adapter the site tagged for
backup traffic (vSphere Backup NFC), else by the name vCenter gives, else at the host's management address.
The first of these that answers on port 902 within 5 seconds is used and remembered. At each address the
host's certificate must be the one vCenter names. When none answers, the error says for each address why, and
whether a port or a DNS server is missing. The connection check looks at one host of every cluster ("Reach
the ESXi hosts on TCP port 902"); with a collector at the site the collector's answer counts. Hosts that are
too old for reading over NFC are left out: their port is not needed.

All of this is built against a simulated host. How fast a real one is with it has not been measured.

**What a source platform is asked while nothing is copied** (`internal/manager/restpace.go`, since 2026-12-27):
each VM that is read through its platform has a reader, and the reader looks at the VM's description again while
it waits: a disk that was added is then known before the VM's migration is made. The readers of one connection
share a pace, wherever they run (this manager, a collector, a Hyper-V host): together one look in 10 seconds, and
none sooner than 5 minutes after its last one. With up to 30 VMs that is every 5 minutes for each, with 300 every
50 minutes, with 1,000 every 2 h 47 min (on vSphere, from 180 VMs on, half as often: each look then has to
sign in first, because vSphere ends an idle session after half an hour). What is needed is not kept waiting: a
migration that is made, and a copy that was refused for its disks, have the VM looked at at once, and every copy
reads the description itself. A reader of an earlier version goes on every 5 minutes until it is updated. A VM
that was deleted on the platform is asked for by its id alone, less and less often, at last once an hour (12, "VM
NOT FOUND").

**What the platform of the new VMs is asked while nothing is copied** (the same file, since 2026-12-27): the
manager has small questions about its new VMs. Is the tools image in the CD drive again, do the guest tools run by
now, does a new VM that was found off run again, do the two of a pair still share a node, and on an SCP: what is
left of a tenant's quota, and which networks it has. With a few machines each is asked as often as this manual says
where it describes it. Many stand in a row: together one question in 10 seconds for each platform, and none while
the platform still owes an answer. For 1,000 new VMs without the tools image that is once in 2 h 47 min for each.
First come the questions whose answer somebody may be waiting for, such as a new VM that was found off. At once, and
not in the row, comes what is needed now: all that a cutover asks, the first 20 minutes after it, SCP's figures when
a cutover is ordered or planned for the next 10 minutes, and the first 50 machines of a report that you open. Where
sources are read and new VMs are made through the same connection, the readers and this row have half of the pace
each.

**Adding VMs in a batch** (`internal/manager/batch.go`): a batch starts a reader for each VM, 4 at
first, one more each time a reader reports in within a minute, half as many when one fails or takes
over 3 minutes, never more than `batch_parallel_max` (default 32). A VM whose reader does not report in
within 10 minutes is `refused` with "reading this VM did not begin within 10 min".

### 2.3 What this means for your plan

- Do not plan throughput by hand. Plan **order**: which clusters and folders go in which wave, and when
  the cutover windows are.
- Hosts that are busy with production will stay at one copy. That is correct. If a wave must finish
  faster, spread it over more hosts, not more VMs per host.
- A cutover never waits for a gate, so a cutover night is not slowed by copies that are still running
  for later waves. But the copies of later waves still share the hosts and links. Pause them for the
  night if you want the network quiet (section 8.6).
- Ceilings in Settings are for when the customer asks for a hard limit (for example "never more than 8
  copies through the WAN"). Set `copies_per_site_max` then.

```sh
# All machines that wait their turn, and what they wait for (API; the CLI has no --queued flag)
curl -sk -H "Authorization: Bearer $TOKEN" 'https://192.0.2.10:8443/api/machines?queued=yes&page_size=50'
```

### 2.4 Planning from the list you already have

A customer with thousands of VMs already has a list: an RVTools export, or a spreadsheet somebody
keeps. hcimig reads that list, so the plan does not have to be clicked together VM by VM.

Open **Add**, then **Plan from a list** (the link under the kinds of machine). Admins and operators
have it. It works **before any platform is connected** and again after.

**What you can give it**

- the RVTools export (`.xlsx`) as it is;
- the same sheets saved as CSV (one file, or several in a `.zip`);
- a CSV with hcimig's own column names. `docs/example-list.csv` is a small one to copy; the page *Plan from a list* has the same file to download.

The manager reads the file and keeps only the cleaned rows, not the file. Nothing in the file is run:
formulas are not evaluated and macros are not opened. A file may be 64 MiB and hold 100,000 machines
at most; a larger one is refused with a sentence that says how to split it. At most 20 lists are kept.

> The RVTools column names hcimig looks for were taken from public sample exports of RVTools 3.x and
> 4.x. **No real export has been run through it yet.** If your export names a column differently, the
> page says which column it did not find ("Not in the file"), and the numbers that depend on it are
> shown as not known rather than as zero. Tell the project when that happens.

**Step 1: the assessment (no platform needed)**

The page says, from the list only:

- how many machines, CPUs, memory and disk (provisioned, in use, used inside the systems);
- how many are powered off, and how many are templates or placeholders (these are left out);
- **by system**, with hcimig's own record: *Run in the lab*, *Not run yet* (built for it, nobody has
  reported a run: try one machine first), *Copied as it is* (not Linux or Windows: the disks are
  copied, nothing inside is adapted), or *System not named* (the list does not say what it is);
- how each machine would be read: from outside with nothing installed, or with the agent inside, and
  **why** (an RDM, an independent disk, a disk shared between VMs); and which machines have a disk on vSAN
  or vVol, which is read over port 902 of the ESXi hosts only (ESXi 6.7 or later);
- what a list cannot say: whether the machine still looks like that, snapshots, encryption, whether the
  destination has room. hcimig does not keep a table of destination limits; the destination is asked
  when the machine is added.

Every line of it is **from the list only; each machine is checked again when it is added**. Use it to
size the work and to find the machines that need a second look. **Download as CSV** gives every row
with its verdict, for the customer's report or for step 2.

```sh
hcimig ctl list import estate.xlsx        # prints the assessment and the list's id
hcimig ctl list csv <list> -o plan.csv    # every row with its verdict
hcimig ctl list from vc-north -o plan.csv # no RVTools export or CSV: the connection's VMs as a list
```

**Step 2: write the plan into the list**

Fill in these columns of the CSV (any of them; leave the rest empty) and import it again with
**Import a newer list over this one**:

| Column | What to write |
|---|---|
| `wave` | the wave the machine belongs to (section 6) |
| `destination` | the destination by its name in hcimig. Empty: the mapping rules (section 5), the wave's target or the only destination decide, as for any machine |
| `datastore`, `network_map` | only with `destination`: the datastore for the new VM, and `source network=destination network` pairs with `;` between |
| `window_start`, `window_end` | the wave's cutover window, as `2027-01-16 22:00`. Used when the wave is made from the list |
| `group`, `order` | the application the machine belongs to and its place in the start order. The machine is put into the application group of that name (section 6.1), with `order` as its tier (1 starts first); the group is made when there is none. Write the name as a group's name: letters, digits, `. _ -`, no spaces. A name or an order that does not fit does not refuse the machine: it is added without a group, and its record says why. A list never takes a machine out of a group or moves it to another: for that, change it on the group's page |
| `owner`, `note` | whose machine it is or who to ask, and anything worth knowing. Kept with the machine and written into its trail. The owner is also named in messages and hooks, and in the report (4.5) |
| `new_address`, `new_gateway`, `new_dns` | only for a machine that goes into another network (5.7): the new VM's address with the length of its network (`198.51.100.20/24`), its gateway (empty: the router of that network) and its DNS servers with a space between (empty: as on the source). Several network cards: one value for each in their order, with `;` between. `source` in `new_address`: it keeps the source's address |

A newer import does not make a second list: it replaces the one it is imported over, and the page says
what changed (new rows, changed rows, rows no longer there). That note is replaced by the next import.

**Step 3: match and apply (with the platform connected)**

Choose the connection whose VMs the list describes. hcimig matches each row to a VM: by the VM's UUID,
then its BIOS UUID, then its name within the datacenter, cluster and folder the row gives. **It never
guesses.** The preview shows every row in one of these groups:

| Group | Meaning |
|---|---|
| To add | found, and the list gives it a wave or a destination |
| To change | already added; the list moves it to another wave or changes its group, owner or note |
| Already as the list says | nothing to do |
| No wave or destination | found, but the row gives neither: fill one in and import again |
| Left out | a template, a placeholder, a machine without a disk |
| Could be several VMs | two VMs fit the row. Give the row a UUID, or its cluster and folder |
| No VM found | no VM fits, or the row's UUID belongs to no VM (a VM of the same name is then another machine) |
| Cannot be added | found, but it cannot be added as the list says, with the reason: the destination does not exist, your account's scope does not cover the wave or the destination, the VM cannot be read from outside |

The preview also says which waves will be made and how much each destination would receive (CPUs,
memory, disk). **Nothing changes until you press Apply.**

**Apply** does what the preview says, through the same path as adding a cluster by hand (section 2.2:
the batch, its readers, its limits; your role and scope are checked for every machine). By default
the machines are **added and not started**; tick "Also start the first copy of each machine now" to start them. Waves that do
not exist are made (admins only; for an operator the rows of a wave that does not exist are "Cannot be added: an admin makes waves"). Each machine's trail gets
a line "Plan from a list" that says what the list gave it.

What an apply never does: remove a machine, change a machine whose row left the list, change where an
already added machine goes (do that on the machine), change an existing wave's window, or touch a
source. Applying the same list twice adds nothing twice.

```sh
hcimig ctl list preview <list> vc-north --show unmatched
hcimig ctl list apply <list> vc-north --wave w-finance --yes
```

**Good to know**

- A list is seen by the account that imported it and by admins.
- **Lists are not in the manager's backup** (section 10). Keep the file; after a restore import it
  again. What the list said about a machine that was added is in the backup, with the machine.
- The limits above (64 MiB, 100,000 machines, 20 lists) are first guesses, not measured on a
  customer's export.
- Platforms other than VMware: a CSV of hcimig's own columns works for any connection (rows are
  matched by the VM's id or name). The assessment's "how they would be read" speaks about VMware.

### 2.5 A closed network

The network of a control system, a laboratory or a clinic's devices is often closed: nobody may connect to it from
outside, and little goes out. hcimig fits there. Its agents, its host agents and the new VMs always connect *out* to the
manager, and nothing of hcimig needs the internet. What matters is where the manager stands:

| | The situation | The manager stands | The firewall lets through |
|---|---|---|---|
| A | the old machines, HCI and the new VMs are all in the closed network | in the closed network, as a VM on that HCI | nothing |
| B | HCI is managed from outside, and the manager may stand inside | in the closed network | from the manager out to the management of HCI (and of SCP): TCP 443 |
| C | HCI is managed from outside, and the manager may not stand inside | beside the management of HCI, or in a zone between the two (DMZ) | from the closed network out to the manager: one TCP port |
| D | the old machines are VMs, and their platform (VMware, Hyper-V, Nutanix, HCI, SCP) is managed from outside, like the new HCI | outside | nothing: hcimig reads the VMs through their platform, and the new VMs copy over another network (5.8) |
| E | the line lets data through in one direction only (a data diode), or there is none | in the closed network, when there is an HCI: see A | hcimig does not work through such a line: every copy needs answers |

In none of them does anything connect from outside into the closed network. Do not open TCP 8443, the manager's usual
port, to a closed network or out of it: the console, which can switch machines off, is on the same port. The port of
situation C has no console and no sign-in, and takes no orders ([security.md](security.md)).

**C, step by step**

```
  closed network                          firewall               outside, or in the zone between

  old machines with the agent ──┐
  Hyper-V hosts               ──┼────── TCP 8444, outwards ─────►  manager ────►  HCI, SCP (TCP 443)
  new VMs                     ──┘
```

1. *Settings → Other sites and closed networks*: switch it on. As the public address enter the manager's address as the
   closed network sees it. Where the firewall changes no addresses, that is the manager's own, for example
   `192.0.2.5:8444`; the page shows it. Under **Only these addresses** enter the closed network, for example
   `198.51.100.0/24`. Tick **New VMs report in through the public address**, and save.
   (`hcimig ctl wan enable --address 192.0.2.5 --allow 198.51.100.0/24 --new-vms on`)
2. The page now names the one rule for the firewall.
3. *Add a machine*: choose the system, tick **This machine is at another site or in a closed network**, and run the
   command on the machine. For a system that is too old for the agent (Windows XP, Server 2003, old Linux) download the boot
   image after step 1: it knows this address too.

The data of a copy goes straight from the old machine to its new VM (TCP 7443) when the two reach each other in the
closed network, else through the manager, over the one port. All of it is encrypted (TLS), and each machine checks
that it talks to this manager.

What you do without in C:

- VMs of a VMware, Nutanix, HCI or SCP that is managed inside: the manager has to sign in there itself. Install the
  agent in each of them, or choose B.
- After a cutover the manager cannot ask the ports of the new VM: the check has "Not checked" in that row. The new
  system itself says that it is up, over the one port. Try its services from inside.

**What is carried in.** One file, `hcimig-manager.iso`: the manager, the agents, the boot image and its drivers are
in it. Take its SHA-256 where you download it (`Get-FileHash` in PowerShell, `sha256sum` on Linux) and compare it
inside. An update is the next such file (9.1).

**E without an HCI inside.** What is left are image files: shut the machine down, make a raw image of each disk
inside, carry the files over, and send them from a computer that reaches the manager with `--image`
([hardware.md](hardware.md), section 1). The machine stays off from then on: what it writes later is not in them.

### 2.6 Disk data on the network

Everything that leaves the program that reads a disk is encrypted, to the new VM. Two sources hand their disks to that
program without encryption: a Nutanix cluster (iSCSI) always, and an SCP where it offers no encrypted way. If your
rules do not allow that on the network in between, choose one:

- Install hcimig's agent in the machine. It encrypts, and it copies only what changed. The best way for a large machine.
- Put the collector on that cluster (*Put a collector there*). The unencrypted part is then only the way from the
  cluster's nodes to a VM on it.
- Tick **Read disks encrypted only** at the connection (*Add a machine*, the connection, *How its disks are read* or its
  details). A Nutanix cluster is then read over HTTPS, and every copy compares the whole disks, the one at the cutover
  too: for a large machine the cutover takes much longer. A machine of an SCP that offers no encrypted way is not copied.

The report says "Disk data on the network" for each machine: encrypted, or between which addresses not. All ways in one
table: [security.md](security.md), section 2.

---

## 3. Sizing the manager VM

Measured numbers (the scale tests in `internal/manager`):

| Machines (jobs) | Manager heap | Backup file | Console sign-in |
|---|---|---|---|
| 5,000 | about 51 MiB | – | – |
| 20,000 | about 190 MiB filled in memory, about 325 MiB after a restart | about 235 MiB, made in 2 to 3 s | about 3.5 MB fetched (shell, summary, one page of machines) |

Start-up at 20,000 machines (reading 20,000 job files and 40,000 node files): 3 to 6 s. A save writes
only what changed: one job changed is one file of a few KB; the lock that every page waits for is held
for under 10 ms per step.

The state is kept in the manager's data disk: `state/index.json` (everything but the jobs and
machines, and the list of jobs), `state/jobs/<id>.json` (one file per job), `state/nodes/<id>.json`
(one file per machine that reported in), `state/talks/<id>.json` (who used a source with the agent inside, 8.7a:
usually a few KB, 1 MB at most), `archive.json`, job logs in `joblogs/`, the sign-ins when they
are kept. `state.json` only holds a sentence for an older release (below). Leave **at least 2 GB free** for state, job logs and backups at
20,000 machines. Logs are capped (500 MB by default, `--log-cap-mb`; without that setting at most two fifths of a
small data disk); the
audit record is not part of that and keeps its own ten files of 20 MB. Running jobs keep their current
log file; if the cap is reached with only running jobs left, the oldest part of the busiest job's log
goes first and the manager warns (step `logs.cap`): at thousands of running jobs, raise the cap.

When the data disk cannot be written to (full, read-only, gone), every page says so and the notifications
tell it once. Copies go on. Orders that change a machine for good (the final copy of a cutover, shutting a
source down, starting a new VM) wait until the manager can write down that it gave them: a manager that is
started again without that record would not know that the source is off or that the new VM runs. Free some
room on the disk, or see to it. The manager tries again every few seconds and goes on by itself; do not
restart it before. A new VM whose source is off already waits for the disk for at most 10 minutes; then its
cutover is held for a person as after any start that failed.

**When the data disk gets short of room** (less than 1 GB free, on a disk under 5 GB less than a fifth of it), the
manager deletes the oldest logs of finished machines first, by itself. Only when that is not enough, every page
says how much is left. Then make the disk larger; nothing has to be deleted or copied:

1. When no cutover runs, shut the manager's VM down.
2. Set its data disk to a larger size on the platform (the page names one, 5 GB at least).
3. Start the VM. The manager uses the new size by itself, and its data stays. (A disk that the platform can make
   larger while the VM is on is taken into use without a restart the next time the manager is short of room.)

Recommendation, with headroom over the measured heap:

| Machines | vCPU | RAM | Data disk |
|---|---|---|---|
| up to 1,000 | 2 | 2 GB | 5 GB |
| up to 5,000 | 4 | 4 GB | 5 GB |
| up to 20,000 | 8 | 8 GB | 20 GB |

A data disk of 1 GB from an earlier release goes on working: its logs then take 400 MB at most.

This is a recommendation, not a measured limit. The manager started from the boot image runs from RAM
and needs 2 GB for that alone, so do not go below the first row.

It is meant for a manager that reads no VMs itself. VMs of VMware, Nutanix or SCP that are added without a
collector are read on the manager: it then needs the memory of the table in section 2.1 on top, about 30 GB
for 1,000 VMs at the same time.

Notes:

- Use the lean API calls in scripts. `GET /api/state` (the full form) is 242 MB at 20,000 machines and
  is for admins only. Use `/api/machines`, `/api/summary`, `/api/state?jobs=0` and
  `/api/state?slim=1&ids=...` instead, and keep `GET /api/events` open to know when to read again
  (docs/api-reference.md, "Following progress at scale").
- Finished machines leave the lists `archive_after_days` after their cutover (default 30). They go to
  `archive.json`; the migration report still lists them. This keeps the working state small.
- Download backups to somewhere else than the manager's data disk.

---

## 4. Accounts and scopes

The **admin token** and the **console password** are the break-glass account. In the audit record its
actor is `admin`, and it is never limited. Use it to set up, then give people named accounts.

Named accounts are made in the console (*Settings → Accounts*) or with `POST /api/accounts`. Passwords
are at least 12 characters.

### 4.1 Roles

| Role (API value) | Console label | What it may do |
|---|---|---|
| `admin` | Admin | everything, accounts included; its scope is ignored |
| `operator` | Operator | sees and acts within its scope |
| `read-only` | Read only | sees within its scope, changes nothing |

There is no other role.

### 4.2 Scope

Each part of a scope is a list. `"*"` means all of that kind; an empty list means none.

| Part | What it means |
|---|---|
| `connections` | source connections whose VMs the account sees and adds |
| `destinations` | destinations its machines may go to |
| `tenants` | SCP tenants, written `"<scp connection>/<tenant id or exact name>"`: the name as SCP shows it, letter case included (a name that several tenants share grants none of them: write the id); `"scp-one/admin"` is the no-tenant case, never a tenant called Admin; `"scp-one/*"` is every tenant of that SCP. A job with an SCP target is allowed by its tenant (its HCI destination need not be listed) |
| `waves` | waves it sees, fills and runs |
| `add_sources` | it may add its own source connections; they are then in its scope |

An account **sees and acts on** a machine only when **both sides** are in its scope: the source
(its connection is listed or the account added it; an agent source only when the account created
the job) **and** the destination (or the SCP tenant). A machine with no destination yet is decided by
its source. A wave in the scope only narrows: the machine must also be in one of those waves; a wave
never grants on its own. A machine outside its scope answers `404`, as if it did not exist.
So an account given only a destination sees no machine until it is also given their source.

An **operator** may create jobs and batches from a source in scope to a destination or tenant in scope,
run job actions and many-machine actions on machines it sees, run the actions of waves in scope, and use
the mapping dry run. In the console it adds machines as an admin does (the command for a machine at
another site comes from an admin, who makes the join codes); the datastore and the network of a new VM
are the destination's or a mapping rule's. Operators and read-only accounts can take the report of the
machines they see, as a page and as an Excel file; operators also mark its points as done. Settings, destinations, mapping rules, waves themselves, other connections,
accounts, backup and restore are admin only. On a wave that also holds machines outside its scope, an
operator sees and counts only its own machines, cannot release the wave's hold (an admin does), and
cannot plan the cutover of an application group that has machines outside its scope. A machine an
operator adds through a list or a mapping rule joins only an application group the operator may use;
otherwise it is added without it and its record says why. A batch `key` belongs to the account that
sends it.

Example: a team that migrates the finance cluster of the north site into one tenant.

```json
{"name": "op-finance", "role": "operator", "password": "a-long-password-here",
 "scope": {"connections": ["vc-north"], "destinations": [], "tenants": ["scp-one/tenant-one"],
           "waves": ["w-finance"], "add_sources": false}}
```

### 4.3 Sessions

- A named session lasts 12 hours, and ends after 2 hours unused. A manager restart signs everybody out.
- Five wrong passwords for a name: refused for a minute. Wrong sign-ins also slow down per address
  (`429` with `Retry-After`, from 2 s doubling up to 15 minutes).
- An account changes its own password on its page (press the name in the bar at the top); an admin can end all sessions of an account: the
  *Accounts* page says how many sessions an account has open and offers **Sign out everywhere**
  (`POST /api/accounts/{name}/signout`). The account and its password stay as they are.
- **Disabling an account, making it read-only, or removing it** also ends the install commands it made
  (machines already added keep working), cancels its running batches and stops its running many-machine
  operations. Enabled again, it is shown a new install command.
- **A removed account's** connections, machines, jobs, batches, groups and lists stay, marked
  `<name> (removed)` ("set up by op-finance (removed)"): admins see them; a new account given the same
  name starts empty and takes none of them over.

When an operator tries something it may not do, it gets `403` with a sentence like
"your account op-finance (operator) may not ..." followed by what it tried. Other refusals you may see:

| Sentence | Meaning |
|---|---|
| "your account op-finance (read-only) may not add machines" | the role cannot add machines |
| "your account op-finance may not add machines of vc-south" | that connection is not in its scope |
| "your account op-finance may not migrate to destination hci-b" | that destination is not in its scope |
| "your account op-finance may not migrate into SCP tenant tenant-two" | that tenant is not in its scope |
| "your account op-finance may not migrate into SCP tenant tenant-one (the entry "scp-one/TENANT-ONE" of your account's scope is not this tenant's exact name, "tenant-one": …)" | the scope names the tenant in another letter case; an admin writes the exact name or the tenant's id into the scope. With "names more than one SCP tenant": several tenants have that name, and the scope needs the id |
| "your account op-finance may not use wave w-payroll" | that wave is not in its scope |
| "your account op-finance may not migrate into that SCP resource pool and tenant: it is not in your account's scope" | an SCP target (given, or chosen by a rule, a wave or a default) is outside its tenants; the same sentence whatever is there |
| "wave w-finance has machines outside the scope of your account op-finance: an admin releases its hold" | the wave is shared with machines it does not see |
| "the name "vc-old" is still used by machines of a removed connection: choose another name (an admin can add that connection again under it)" | that name belonged to a connection an admin removed; its machines would come with it |
| "your account op-finance is no longer active" | work it started (a batch) after the account was disabled or removed |

### 4.4 Two-factor sign-in (2FA)

A sign-in can ask for a code from an authenticator app on the person's phone, besides the password.
It is off until somebody sets it up, each person for their own sign-in.

- **Set it up.** A named account: press your name in the bar at the top, then **Set it up**. The console
  password: *Settings → Sign-in and security*. Scan the picture with the app, enter the code that it
  shows, and keep the ten recovery codes. Each of them works once in place of the app's code, and they
  are shown only then. The other browsers of that sign-in are signed out.
- **Require it for admins and operators** (the same page, off at first; you need your own before): who
  has none sets it up at the next sign-in and can do nothing else before. Sign-ins that are open go on.
  Read-only accounts are not asked.
- **What is never asked:** the admin token, and with it `hcimig ctl`; agents, collectors and boot images.
  A script that signs in with the name of such an account needs a code each time (`otp` in
  [`POST /api/login`](api-reference.md#post-apilogin)): give it an account of its own.
- **The phone is lost.** Sign in with a recovery code, then press **New phone or new recovery codes**.
  Without a recovery code, an admin turns it off: *Settings → Accounts*, **Change**, **Turn off 2FA**,
  **Save**. For the console password it is key **8** on the manager's console, or
  `hcimig manager --reset-password` on its machine: the password and its second factor are cleared.
- **"This code is for another time."** The codes follow the clock. Set the clock of the manager or of the
  phone right; the message says what the manager's shows. A recovery code works meanwhile.
- **Wrong codes** count for that sign-in, wherever they come from: five are free, then each makes the
  wait longer, from 2 seconds to 15 minutes.
- **A backup** holds the second factors with the key that opens them (`second-factor.key` in the data
  folder), so everybody signs in to the restored manager with the same app.

### 4.5 A provider with many customers

One vCenter carries the machines of many customers. What your list says already keeps them apart; nothing
has to be set up for each customer, unless that customer is to sign in to hcimig.

- **Say whose machine it is.** Put the customer into the column `owner` of your list (2.4). Every message and
  hook about the machine then names it, with the SCP tenant and the application group, so that your ticket
  system can give it to the right customer (8.11, 8.12). It is on the first page of the report too, and in its
  Excel and CSV files. Type the customer's name into the search of *All machines*, and the list, its report and
  its files are of this customer's machines only.
- **Make one wave per customer** (section 6). It has its own window, its own report (**Report** on the wave's
  page) and its own hand-off list (8.10). For the customer's name in the title of that report, add `customer=`
  to its address: `/api/migration-report?wave=w-acme&customer=Acme%20Co.`
- **Tell each customer its night.** Once the cutovers are planned, take the report's **Excel file**. Its sheet
  *Machines* has *Machine*, *Owner*, *Planned for* and *Expected to take* in columns: use it for the mail merge
  of your mail program. For a program of your own, the CSV file has `machine`, `owner`, `planned_at` (UTC) and
  `expected_seconds`. Take the file again when a night has moved.
- **A customer who wants to look** needs a connection of its own, because an account sees every VM of the
  connections in its scope (4.2):
  1. In vCenter, make a user for the customer. Give it the role of 2.1 on the customer's VM folder with
     *Propagate*, and on the datastores of its disks. On each ESXi host give it *Read-only* without
     *Propagate*. Give it nothing on the cluster or a resource pool with *Propagate*: a VM takes the rights of
     its cluster too, and this user would see every VM there.
  2. In hcimig choose **Add**, **VMware VM**, **Another vCenter or ESXi**, and sign in to the same address as
     this user. hcimig says that it is connected already and asks for the name of the second connection.
  3. Look at the list of the new connection: it must show the VMs of this customer only.
  4. Make the account (4.1, *Read only*) with this connection, and with the customer's tenant or destination.

  Add the customer's machines through this connection: a machine that was added through another one is outside
  the account's scope. The copies at the same time from one ESXi host are counted together, however many
  connections lead to it. A collector belongs to one connection, so a vCenter far from the manager needs one
  for each of them (2.1).

---

## 5. Mapping rules: where each machine goes

With hundreds of clusters, you do not want to pick a destination for each VM. **Mapping rules** pick
it. They are stored on the manager (admin only) and used when a job is created without a destination
and without a target. Details: docs/api-reference.md, "Mappings".

**Rules place a machine when it is added.** After a rule is corrected, the machines it placed stay where
they were sent until someone applies the rules again: in *All machines* filter by **Placed by** (the rule's
name), select the machines and choose **Apply the rules again** (`POST /api/machines/act` with
`"action": "apply-rules"`). Only machines the rules placed, and only until their new VM is made, are placed
again. A place someone chose for a machine is kept, and a new VM that exists is not moved: those are listed
with the reason, and are changed on the machine's page (*Change where it goes*). Each machine's record says
which rule places it now.

### 5.1 The shape of a rule

```json
{"version": 4,
 "rules": [
   {"name": "finance",
    "match": {"connection": "vc-north", "cluster": "Cluster-A", "folder": "Finance", "name": "fin-*"},
    "target": {"destination": "hci-a", "datastore": "ssd-01", "networks": {"VM Network": "Edge-1/vlan20", "*": "Edge-1"}}},
   {"name": "web-south",
    "match": {"connection": "vc-south", "network": "DPG-Web"},
    "target": {"destination": "hci-b"}}
 ],
 "defaults": {"site-east": {"destination": "hci-b"}, "*": {"destination": "hci-a"}}}
```

- `match`: every field you give must match; an empty field matches anything.
  `site`, `connection`, `cluster`, `host` are compared exactly, case ignored.
  `folder` matches that folder or one below it (`Finance` matches `Finance/Payroll`).
  `network` matches when it is one of the source's networks.
  `name` is a pattern on the source VM's name with `*` and `?`, case ignored.
  `tag` matches when the source VM has that tag: `"tag": "environment=production"` (category=name, as
  hcimig shows it), or the tag's name alone for any category. `attribute` matches a custom attribute:
  `"attribute": "owner=finance*"`, or the attribute's name alone for any value. `*` and `?` work in
  both parts, case ignored. Tags and attributes are read from vCenter (section 8.10); a machine whose
  platform gave none matches no such rule. The dry run (section 5.4) shows each machine's tags and
  attributes beside the rule that took it.
- `target`: where it goes. `destination`, `datastore`, `networks` (per source network; `"*"` for every
  other card), or an SCP route (`pool`, `tenant`, `group`, ...; see section 7).
- Every rule needs a unique `name`, and its target must say something.

### 5.2 The order

1. What the request names (a destination or a target) always wins.
2. The first rule that matches.
3. The wave's target, when the machine joins a wave that has one.
4. The default for the machine's site.
5. `defaults["*"]`.
6. The one configured destination, when there is exactly one.

The job's target says what chose it, in `rule`: `"rule finance (1 of 5)"`, `"the wave's target"`,
`"default for site site-east"`, `"default for every site"`, `"the only destination"`, `"given"`.

### 5.3 Saving rules

`PUT /api/mappings` replaces all rules at once. Send the `version` you read; if someone else saved in
between, you get `409` and nothing changes. Read again and retry. Refusals name the rule:

| Sentence | What to do |
|---|---|
| "rule 3 has no name" | give every rule a name |
| "there are two rules called "finance"" | rename one |
| "rule finance says nowhere to go: give a destination, datastore, pool or networks" | complete its target |
| "rule finance: the name pattern "fin-[" is not valid" | use only `*` and `?` |
| "rule finance: destination "hci-c" is not configured" | add the destination first, or fix the name |
| "rule finance: there are 2 SCP connections (scp-one, scp-two): say which one this rule uses (scp)" | add `"scp"` to the target |

### 5.4 Dry run before you add anything

`POST /api/mappings/resolve` shows where each VM would go, without changing anything. It takes the same
selection as a batch (`connection` with `refs`, `select` or `selects`), and optionally `"mappings"` (rules
not saved yet) and `"wave"`.

```json
{"connection": "vc-north", "selects": [{"cluster": "Cluster-A"}, {"folder": "Finance"}]}
```

What to read in the answer:

- each item: `rule` (what chose it), `target`, `need` (CPU, memory, disk), `problems`, and `networks`
  (per network card; `mapped: false` with `"text": "not mapped"` when nothing says where that source
  network goes; a card of a plain HCI destination that is not mapped stays on the destination's default
  network);
- `totals`: per destination (and per SCP pool and tenant) the machines and what they need, with
  `capacity` (the destination's last known free memory and space, `known: false` when not read yet) and
  `quota` (for an SCP tenant);
- `unmatched`: how many VMs no rule takes.

### 5.5 A VM no rule takes

- With exactly one destination configured, it goes there (`rule` says `"the only destination"`).
- With no destination configured, it goes to `manual`.
- With several destinations it is refused:
  "no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine goes to".
  In a batch, that VM is `refused` with this reason and the others go on. Add a rule or a default, or
  give the destination in the batch.

### 5.6 What the machine's page shows, and what can still change

Under *New VM*, the machine's page shows the network and datastore of this machine, not only its
destination's settings:

- Before the new VM is made: the machine's own choice "(chosen for this machine)", or the destination's
  setting "(the destination's setting; used when the new VM is made)".
- Once the new VM is made: what it was made with "(as the new VM was made)". Editing the destination
  afterwards does not change this line, because the VM does not move.

*Change settings* (the machine's page, under *Settings*) changes what was chosen at the set-up, until the
cutover starts: how fast its copies go and when (*Times and speed*, 8.6), the data path, pausing writes during the
final copy, starting the new VM after the cutover, removing the agent, keeping the MAC addresses, keeping the hardware id (through SCP only until the new VM is made), the disk type the new VM starts from
(VirtIO when its system has the driver, or IDE), and what is done to the source at cutover. Until the new VM is made, the same form has its size: CPU and memory (the source's values are
shown; memory is rounded up to a multiple of 512 MB; for a Hyper-V VM with dynamic memory it is the most
that VM was seen with, and for one that is off and was never seen running only its startup memory: the
VM's row, the plan and the machine's log say so, set the size here). Once the VM is made, change its size on the platform
after the cutover, or make the new VM again. A change holds from the next copy; nothing is done to the
source or the new VM when you save.
Which disks the new VM has and its network cards are fixed at the set-up (*Advanced options*): to change them, remove the machine and set it up again. A
disk on USB is listed there too and is copied only when you tick it. For
many machines at once: *All machines*, tick them, **Change settings…**. Every setting there starts at
"Leave as it is", so only what you choose is sent and each machine keeps the rest; machines whose cutover
has started are refused with the reason. The same from a script: `POST /api/machines/act` with action
`settings` (docs/api.md).

**A disk that is new and empty on the new VM.** Recordings of cameras, old backups and the like need not
always move, and can be most of what a machine holds. Under *Disks to copy* (*Advanced options* of the set-up)
such a disk has a second tick, **New and empty on the new VM**. No copy reads it then. The new VM gets the disk in
its size and its place, with the same drive letters (Windows) or the same UUIDs and labels (Linux), and
without the files. The first folder of each volume (`T:\`, `/srv/rec`) keeps its owner and its permissions, so whoever
could write there before can do so again, and nobody else. The default is always to copy.

- *Where the tick is offered*: at a disk that the system does not need. Not at the disk it starts from, nor at one with a
  page or swap file, installed programs or services, a database, folders of accounts, LVM, RAID, a
  dynamic disk or encryption. Its volumes have to be ext2, ext3, ext4, XFS, NTFS or swap.
- *Look at these two first*: whether what is on it must be kept (a contract, a rule of your organisation; then copy
  it, or keep the source for as long), and whether the recording program keeps its settings or its index
  there. hcimig sees databases and installed programs, not every program's own files.
- *After the cutover*: the program that uses the disk makes its folders again, or you do. Folders that
  others reach over the network have to be made by hand, with their permissions: the form names them at the
  tick, and the report after the cutover.
- *A machine read through its platform*: nobody can look inside it before the copy. hcimig looks at the
  copied system after the first copy, and once more at the cutover. When the system needs such a disk, the cutover is held
  before anything is switched, and the machine's page has the button **Copy this disk**. The Cut over
  dialog can do both in one go: it copies the disk first, while the machine keeps running.
- *Later*: *Change settings* changes the choice until the cutover starts. When a copy sees again and again that a nearly full disk is
  written over, the machine's page says so, with how much it is in a day.

*Change where it goes* can still change the destination, datastore and networks until the new VM is made.
For an HCI destination the form has **Networks of the new VM**: one choice per network the source's cards
are on ("Cards on VM Network"), each "As the destination" unless you choose one of the HCI's networks. A source
read by its agent names no networks: the subnets of its cards stand for them ("Cards on 192.0.2.0/24"), here and
in mapping rules and lists; where all its cards are in one, the choice is "All cards". The same part is in the set-up form, the batch form, a mapping rule and a wave, where it says "All cards" when
the source's networks are not known there.

**By VLAN.** vCenter, ESXi, Hyper-V and Nutanix say which VLANs a network hands to a card, and HCI and SCP say it of an
edge's port groups. The network with the same VLAN therefore stands first in each choice ("Same VLAN (110)"), and for
a network with tagged VLANs those that let them through ("Lets these VLANs through"). **Fill in by VLAN** takes it for
every network that has just one like it: look the list over before you save. In a mapping rule, a site's default and
the form for many VMs, the line **Each network on its own** opens the networks of the machines meant, with the number of
machines on each. One without a choice goes where "Cards on every other network" says. Virtual switches, and SCP's
classic switches, are offered by name only: the platform does not say which VLANs they carry.

*Where it comes from* on the machine's page says of each network what its name does not: its VLANs, whether other MAC
addresses pass (a system that hosts VMs or shares an address with another server needs that), and whether it ends on its
host. When the network chosen for the new VM lets fewer VLANs through than the old one, *Checked before starting* names
the card, its VLANs and the new network. The copy is whole then and the new VM answers on its first address, but a
router, a firewall or a host of VMs no longer reaches what is behind the other VLANs. The line goes when you choose a
network that lets them through. Where there is none, make a port group of the type "trunk" on an edge first.

**A Linux with VLANs of its own on one card** (`eth0.20`) says so. Its agent reads which are in use; of a Linux
without an agent hcimig reads them from the settings on its disk, after the first copy. *The source* names them behind
the card, each address with its VLAN. The line in *Checked before starting* then speaks of the VLANs that the system uses,
and there is none when it uses no VLAN. A network that lets them through stands first in the choice. After the start *It
answers at its IP address* holds for one address, and names the VLANs that nobody has tried yet. hcimig does not see such
VLANs in a Windows.

Once the new VM is made, its datastore and network are shown as facts: "Its new VM exists, and hcimig does not
move it". The API and CLI refuse a change with the same reason. To put it elsewhere, move it on the platform
(storage migration), or tick **Make the new VM again with these settings** in the same form. hcimig then
deletes the new VM it made, with its disks, and makes it again with the destination, datastore and
networks you chose. You type the machine's name to confirm. What it costs: everything copied so far is
lost and the first copy runs again in full; a planned cutover is dropped. Sangfor HCI and SCP keep the
deleted VM in their recycle bin for a time, and its disks take their space on the datastore until it
leaves the bin: empty it on the platform first if the datastore has no room for both. The source is not touched. It
is not offered while a copy runs. A VM you made by hand has no *Change where it goes*: for another place, remove the
machine and set it up again.

### 5.7 Another address on the new VM

A machine that moves into another network (a shop's server into the head office, a site into a data centre)
needs an address of that network. The new VM keeps its source's address unless you give it another one.

**hcimig says when it is needed.** Once the new VM has reported in, its network is known. When the source's address
does not belong there, and nobody answers there for the source's gateway (or for the source itself while it runs,
where its gateway is not known), the machine is marked **Needs another address**: a filter above the list of
machines, a line on the wave's page, and on the machine's page, under *Settings*, *Address on the new VM* is
open. This stops nothing. If you move the new VM's card to another VLAN at the cutover, choose **Keep the
source's address**: it is not asked about again.

**Give it one.** Enter the new address there. The length of the network and the gateway come from the new VM's
own network, so they can stay empty; with no DNS servers entered, the source's are used. The same without a mark, for
any machine: open *Address on the new VM* yourself. It can change until the cutover starts.

| For | |
|---|---|
| one machine | its page, or `hcimig ctl address web01 198.51.100.20/24 --dns 198.51.100.53` (`source` in place of the address: it keeps the source's; `--card 2` for the second network card) |
| many machines | the columns `new_address`, `new_gateway`, `new_dns` of a list (2.4). `hcimig ctl machines --other-network` names those that still need one |
| a script | `POST /api/jobs/{id}/addresses` ([docs/api-reference.md](api-reference.md#post-apijobsidaddresses)) |

**What happens then.** At the cutover hcimig writes the address into the copied system's own network settings: on
Linux in the files that held the old one, on Windows at its first start. The source is never changed, so going
back to it needs nothing. Before the new VM starts it looks whether somebody has the new address, and waits as in 8.4 when
one answers. You can choose another address while it waits; then press *Run cutover again*, which sets it. After the start the check, the hand-off record and the migration report speak of the new address. Files
under `/etc`, or on Windows the `hosts` file and the settings of IIS, that still name the old one are listed in the machine's record and as an open point of its report;
hcimig does not change them. What other machines know this one by (DNS, firewall rules, connection strings) is yours; for
whoever keeps the firewall rules the report's Excel file has a sheet to send on, before the cutover (8.10).

**Several addresses on one card.** They all come along where the network stays the same; a new address in that network
takes the place of the first. In another network one new address takes the place of all. In the subnet of an SCP tenant a
card has one address: the first of the source's that belongs to the subnet, the one that you enter, or else one that SCP
chooses. hcimig says so with the addresses that go: where you choose the subnet, in "Checked before starting" and in the
Cut over dialog. Whoever uses one of them (a publisher who admits it, a partner's firewall, DNS) has to know before the
cutover. Files on the new VM that still name them are listed as above.

**Several cards.** The machine's default gateway stays at the card that has it on the source. Another card, one for
backups for example, gets none, also where you enter a gateway for it or its new subnet has one: that is then used for
this card's own routes only. To have the default gateway at another card, change it in the new VM's system after the cutover.

**When it cannot be set.** A Linux whose network files have a form hcimig does not know is left as it is, whole.
The cutover goes on, and the check after it says why and that the address is to be set on the new VM's console.

A test start (8.9) does not get the new address: whether it works shows after the cutover. IPv6 addresses are left as
they are; the record names a fixed one of the old network.

### 5.8 New VMs copy over another network

While it is copied to, a new VM on an HCI is in the network its system will work in later. Its boot image needs an
address there (it asks DHCP) and a way to the manager (TCP 8443 and 7443). A closed production network has neither: the
new VM then never reports in (12.2).

**Choose a network for the copies, once for the destination:** *Destinations*, *Change settings*, *Copy over another
network*. Each new VM then gets one network card more, in the network you choose there, and copies over it. The cards of
its system are in their own networks from the start, as before. At the cutover hcimig takes the additional card out while
the new VM is off, before the migrated system starts for the first time: the system never sees it. The look for the
source's address (8.4) goes over the system's own cards. A source that cannot reach the new VM in that network sends its
copy through the manager. New VMs that wait in silence when you choose the network are started again by themselves; one
that has reported in goes on as it is.

**No DHCP in that network either?** Enter free addresses of it, and its gateway: for example
`198.51.100.200-198.51.100.220/24` and `198.51.100.1`. A new VM asks DHCP first. Without an answer it takes one of these
addresses that nobody uses, and keeps it until its cutover; new VMs that start together each take another one. So give as
many addresses as there are new VMs at a time. One too many waits for the next free address, and its console says so.

From the command line: `hcimig ctl destination hci-a --set copy_network=Edge/copies`, and `--set copy_range=...`
`--set copy_gateway=...` for the addresses. In the API they are `params` of the destination
([docs/api-reference.md](api-reference.md#post-apidestinations)).

If HCI leaves the card in the VM at the cutover, hcimig disconnects it, and the machine's line and the migration report say
so: remove it on HCI while the VM is off. Through SCP new VMs always copy in the network chosen for the pool (7.1a).

---

## 6. Waves and cutover windows

A **wave** is a group of machines that move together, with a cutover window. Waves are made by an admin
(console *Waves*, or `POST /api/waves`); operators run the waves in their scope. Details: docs/api.md,
"Waves".

```json
{"name": "w-finance", "note": "finance, weekend 1", "interval_min": 30,
 "window_start": "2026-12-12T15:00:00Z", "window_end": "2026-12-12T21:00:00Z",
 "max_copies": 10, "limit_mbps": 500, "source_after": "keep"}
```

- `interval_min`: applies to a machine that has no schedule of its own.
- `limit_mbps`: at most so many Mbit/s for each copy while the machine is in the wave, at all times. `times` says the
  same and more, by days and hours (8.6, "Times and speed"); with both, they have to agree.
- `max_copies`: copies of this wave at one time, inside the global limits of section 2.2. The other machines
  stand in a line, also when the whole wave is started at once, and each says its place in it. Final copies do
  not count and do not wait for it.
- `source_after`: applies when nobody chose for the job. Default `keep`.
- `target`: where its machines go when a job names nothing; after the mapping rules, before the site
  defaults.
- A machine is in one wave at most.

**What a machine has from its wave follows the wave.** The copy interval and the choice for the source
that a machine got from its wave change with the wave when an admin changes it, until the machine's
cutover starts; each machine's record says what changed. The console asks first, with the number of
machines, when the choice for the sources changes. A choice made for one machine (its page, the bulk bar,
the set-up form) is that machine's own and is not touched; the wave's page says how many machines keep
their own choice. A machine taken out of its wave goes back to "nothing is done to the source" if that
choice was the wave's, and the wave's speed limit no longer applies to it. In the set-up forms a machine
put in a wave shows the wave's choice for the source; choosing there sets it for that machine only.

**Renaming a wave**: change the name in *Change the wave* (or `POST /api/waves/<name>/rename`). Its
machines, settings and the accounts limited to it move with it.

**Planning a wave's cutover** says how many sources are left running, taken off the network and shut down,
and warns for those that stay: such a source and its new VM would both be on the network after the
cutover, so each of those cutovers waits, with its new VM not started, when the source's address answers
on the new VM's network (8.4).

The wave's `state` is worked out: `planned`, `copying`, `stopped` (nothing is copying and a machine
failed or is paused), `ready` (every machine copied, or done), `cutting-over`, `done`. Each machine is
counted once. `counts` has `machines`, `new`, `copying`, `ready`, `cutting_over`, `done`,
`problems`, `paused`. One in sync whose source or new VM does not report in is one of the `problems`, as in
*All machines*, not of the `ready`.

Filling a wave: give `wave` in a batch (`hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance`),
or move machines with the action `set-wave`:

```sh
hcimig ctl act set-wave --cluster Cluster-A --group to-start --arg w-finance --yes
hcimig ctl act set-wave --ids a1b2c3d4e5 --arg "" --yes      # take it out of its wave
```

The wave's page names machines that are connected to those in it and are in no wave yet (6.1, "Is a machine
missing?").

It also names a **network that does not leave its host** (a VMware port group on a switch without an uplink, an
internal or private switch of Hyper-V) when the wave has some of its running machines and not the others, also those
that nobody has added yet. While only some of them are cut over, they do not reach each other over it. Put them into one
wave, or give them a VLAN that both platforms have. A network that is closed in another way, such as an isolated network
of VMware Cloud Director or a segment of NSX, looks like any other in the platform's list: keep the machines of such a
network in one wave yourself.

Wave actions (`POST /api/waves/w-finance/<action>`): `add`, `remove`, `start-copies`, `plan-cutover`
(at `window_start`, or `{"at": "..."}` inside the window), `pause`, `resume`.

- *Start copies* is for the machines that have something to start: not copied yet, with a problem, or
  paused. One in sync or with a copy under way is left alone.
- *Plan the cutover for all* plans every machine of the wave that is not cut over, also one that is not
  in sync yet: it goes if it is in sync by then, or at most one hour later. The dialog says how many
  are not ready and offers *Only the ones that are ready now* instead (`"only_ready": true`).
- Once planned, the wave says "Cutover planned: 24 of 26, Sat 16 Jan 22:00" on its page, in *Waves* and on
  *Today*, and each machine's row says its time. Then the wave's page has *Change the planned time…* and
  *Cancel planned cutover* (`"cancel": true`). A window that opens within a day with nothing planned says
  "No cutover planned yet".

**When it is finished** (since 2026-12-27). *Plan the cutover* of a wave or an application group says when all of it
will be finished: "Expected to be finished at about Sat 23:40, within the window." The same line stands on
its page while its cutover is planned and while it runs, and in the dialog before a group is cut over now. hcimig adds
up what it knows of each machine: its last copy, by the copies that ran, and longer at an hour at which more changes on
it; the copies that share a host or a datastore with it at that time; the tiers of a group; and how long new VMs on
that destination took to come up.
- When that is after the end of the window, the line says by when to begin, or that the window is too short, and names
  the machines that take longest. The plan is taken all the same, and a cutover that has begun goes on after the end
  of the window.
- A machine that was copied only once is not counted: that copy does not say how long the last one takes. The line
  names it, and the rest of its group with it, which waits for it.
- Where a cutover waits for a person, nobody can say how long that takes. Such a machine is not counted either.
- `hcimig ctl app-group show`, `plan` and `cutover` say it for a group.

**Which hours are quiet.** Under the time in *Plan the cutover* stands in which hours least changes on the
machine and in which most does, with one button that takes the quiet ones. hcimig knows it from the copies
that ran, each of which says how much has changed since the one before it; there is nothing to set up. A
time at which about as much changes as in the machine's busiest hours gets a word: the last copy takes
longer then, and a backup or other work that runs ends half way on the new VM. The time is taken all the same.
- For a wave and an application group it is the hours in which their machines are quietest together, of a
  wave inside its window. A machine that is busy then all the same is named.
- It needs copies of at least two days, not more than four hours apart. Working days and weekends count
  apart; as long as no weekend was among them, it says so. Where it makes no difference, nothing is shown.
- Little change does not mean that nobody works on the machine: an application that is only read changes
  little. Ask its users as before.
- `hcimig ctl plan <job>` without a time shows the same, and so does a plan for one of the busiest hours.

**Jobs that are due then.** The dialog also names the jobs that the machine starts by itself around the time you
choose: "Its own scheduled jobs around then: Day end at 22:00 (took 40 min last time)." One that the cutover cuts
into is not finished on the new VM: start it there again, or take another time. One button takes the nearest time at
which none is due, a later one where there is one. *Cut over* says the same about now. No cutover waits for a job, and nothing is stopped or
changed on the source.
- hcimig reads them on the machine: the scheduled tasks of Windows, the timers of systemd and the tables of cron
  ([changes.md](changes.md), 1.2 and 2.2). Of a machine that is read through its platform it knows them from the look
  at the copied disks, so from the first copy on.
- Not named are jobs of the system itself and of its packages (rotating logs, looking for updates), and one that
  starts again within three hours.
- Not seen are scripts in `/etc/cron.daily` and the like, the timetable that an application or a database keeps for
  itself, and what a scheduler on another server starts. Where a SQL Server Agent runs, the dialogs say that its jobs
  are to be checked there.
- Where the source stays on beside its new VM, its jobs run on both. The *Cut over* dialog names them, and so does the
  record of the cutover: switch them off on one of the two.
- On the command line `hcimig ctl plan`, `hcimig ctl cutover` and the same of `app-group` say it.

**Planned cutovers.** At the planned time, a cutover starts by itself if the machine is copied and its
source is online. The schedule starts no copy that is not expected to be over by then, unless the cutover
needs it: the cutover copies what is missing. While a copy still runs or the source is offline, it waits.
The job's log says "the planned cutover waits: a copy is still running. It starts by itself as soon as that is over,
until 23:00 UTC" (the reason and time vary). A copy that waits for something on its source (a backup, for
one) is tried at the planned time and then every five minutes. If the cutover still cannot start one hour
after the planned time (three hours where it waits for a server that stands in for it, 6.2), or the wave's
window is over, it is not started and nothing is changed:
"the cutover planned for 2026-12-12 22:00 UTC was not started within 1 h: a copy is still running; the
cutover window of wave w-finance is over. Nothing was changed. Plan it again, or cut over now".
The machine's page says both as well, under the plan: "It waits: the source is not reporting in" while it
waits, and "The cutover of ... did not start: ... The source was left as it was. Plan it again, or cut
over now." afterwards, until you plan it again or cut over.

**A cutover that waits.** A cutover you order may not be able to begin at once: the new VM still reads its
new disks through, a collector or an agent updates itself, the source still ends another copy, a server that
stands in for it is away for its own cutover (6.2). Nothing is done to the source meanwhile, and it starts by
itself. The answer says so ("ordered: the cutover of web01
has not begun. It waits: ..."), and so do the machine's page, its row in the lists ("Cutover waits") and
`hcimig ctl jobs`. **Cancel this cutover** on the machine's page, or `hcimig ctl stop <job>`, takes it back.

**Known before its time.** Some things keep a cutover from starting until a person has settled them: a
domain controller whose source stays on, a volume read without a shadow copy (12.4), disks that no copy has, a
running Linux machine whose writes are not recorded, parts of the source that could not be read. When one
of them comes up after the cutover was planned, with a later copy for example, the machine is at once among
the Problems: "The planned cutover will not start as the machine is now", with the reason, in the lists, in
its record and as a notification (once). The plan stays. **Decide…** on the machine's page has the choices;
or put it right on the source and copy once more: then it goes away by itself. Parts that could not be read
are tried by one more copy at the planned time, while the source keeps running; where that reads them, the
cutover goes on by itself. A machine that is planned with its application group says it too: the group is
started for none of its machines until then.

**A cutover soon after the first copy** can wait too. The first copy onto a VM that hcimig made begins
at once; the empty disks are read through meanwhile, and a cutover before the end of that would have to
stand still for it. The machine then says "the cutover waits: the new VM still reads its new disks
through where nothing was copied (200 GiB left, about 23 min)". The source keeps running, and the cutover
starts by itself when that is over; so does a group's. A cutover that makes the first copy itself waits the
same way before its final copy. A test start is refused until then. "A new disk of the
new VM cannot be read through (...)" stands there instead when a place of it gives an error, or does not hold
the zeros that were written to it: look at the storage the new VM is on. It is tried again by itself.

The same limit holds until the final copy starts, not only for the first step. A cutover often begins
with a copy (what was written since the last one, or a compare of the whole disk) while the source
keeps running. When that copy is not finished one hour after the planned time, or the wave's window
is over, the copy goes on and the cutover does not: the source is not paused, not shut down, and
nothing is switched. The page and a notification say so at that moment, not when the copy ends. A
cutover you start by hand has a limit as well: its final copy follows by itself within 3 hours, or, when
a longer compare was announced, within half as much again and an hour. After that it asks you again.
A cutover planned for the night therefore never shuts a machine down the next morning.

**The copy ahead of it.** When the last copy will have begun more than an hour before the planned time,
hcimig copies what was written since then ahead of it, so that this copy ends about 15 minutes before the
planned time and the cutover itself has only the last minutes to bring over. The page says when it
starts. It does not wait its turn behind other copies, only for another machine's final copy and for the
copies ahead of other planned cutovers. These take turns at their host, so in a large wave the first begin
hours before the planned time. They are made again later, so that none is old by then. A time without copies
holds this copy too, for as long as there is enough time after it (8.6). (Not for a machine whose own copies
repeat at least every hour, unless they are waiting their turn or for the end of such a time, and not with
`catch_up=off`.)

**The copies before the final copy.** What is written while a copy runs is not in it. The final copy, for
which the source is paused or off, therefore brings over what was written since the copy before it
*began*. For a source that names what it wrote, the cutover copies that first, while the source keeps
running, and again as long as more than about 30 seconds are left for the final copy and each copy
leaves clearly less than the one before: at most five times. Each is much shorter than the last, so the
source is off for about as long however large its disks are. You do nothing for it; the machine's record
has a line per round. It ends sooner, and the record says why, when

- the machine writes about as fast as its changes are copied. Then no round helps: cut over at an hour
  when it writes less, or give the copy more speed;
- another round would not be over by the time the final copy has to begin (above).

A cutover of a running machine that was never copied begins with its first copy for the same reason: the
source keeps running, and the final copy follows by itself when the first one is over within the time limit
above. (Until 2026-12-25 the final copy brought everything over, with the source paused or off for as long.)

A machine that copies on a schedule gets its next copy at once, not after its interval, when a copy took
longer than the interval, for the same reason. A source that is read in full by every copy is given as
much rest as the copy took.

**The morning after.** You do not have to open each machine to find these. *Today* and the wave's page
count them: "3 cutovers did not start" with **Show the 3**, and a quiet line for those that are due
and still wait (they start by themselves). In *All machines* the filter **Planned cutover** has
*Planned*, *Will not start as it is*, *Due, waiting* and *Did not start*. A machine leaves the
count when its cutover is planned again or done, or when you choose **Clear this note** on its page (for
many: `hcimig ctl act plan-cutover --plan missed --arg off --yes`): that says you saw it, and the
machine's record keeps the line. The machines of an application group (6.1) count like the others: each
one's page names the group, and the group's page says which machine was not ready. **Clear this note** on
the group's page is for all of them.

**Moving a wave, or taking a machine out.** A planned cutover never outlives the plan it was made
for:

- You change the wave's window (the wave's page, **Edit**). Every planned cutover that lay in the old
  window and is outside the new one is cancelled. The page says how many, each machine's log says "the
  cutover planned for … was cancelled: the cutover window of wave w-finance was changed and that time
  is outside it now", and you plan the wave again. A planned time that is still inside the new window
  stays.
- You take a machine out of its wave, or move it to another wave (also from a list). Its planned
  cutover is cancelled ("… the machine was taken out
  of wave w-finance. Plan it again if it is still wanted").

Nothing is done to a source in either case.

Refusals you may see:

| Sentence | What to do |
|---|---|
| "the cutover window ends before it starts" | fix the times |
| "the wave has no cutover window: give one, or a time (at)" | add a window, or give `at` |
| "that time is after the wave's cutover window" | choose a time inside it |
| "already in wave w-payroll: a machine is in one wave at most (take it out there first)" | `set-wave` with `""` first |
| "the wave still has machines that are not cut over: take them out first" | a wave is removed only when it is empty or finished |

For one machine: `hcimig ctl plan <job> "2026-12-12 22:00"` (local time), `off` cancels; without a time it
shows what is planned and which hours are quiet. For many:
`hcimig ctl act plan-cutover --wave w-finance --group ready --arg "2026-12-12 22:00" --yes`.
Cancelled just after its time, while a copy before the final one runs, the cutover does not follow that
copy. Once the final copy has begun, stop it on the machine's page.

### 6.1 Application groups: one service, cut over together

An **application group** is the machines of one business service: a database, its application servers,
its web servers. The group has a **start order**: tier 1 starts first, the machines of one tier start
together. Its cutover is one order: the machines are cut over together, in that order, or not at all.

- A machine is in one group at most. A group can be inside a wave, across waves, or without one.
- Admins and operators make and fill groups. An operator sees and acts on a group when every machine
  of it is in their scope (and on an empty group they made); a group that reaches outside is not there
  for that account. Read-only accounts look.
- In the console groups live with the waves: *Waves → Application groups*. There is no entry of their
  own, and Today shows a group only when its cutover is held.

**Making and filling a group**

```sh
hcimig ctl app-group create erp-shop --note "the shop: database, application, web"
hcimig ctl app-group add erp-shop a1b2c3d4e5 --tier 1            # the database
hcimig ctl app-group add erp-shop b2c3d4e5f6 c3d4e5f6a7 --tier 2 # the application servers
hcimig ctl app-group add erp-shop d4e5f6a7b8 --tier 3            # the web server
hcimig ctl app-group show erp-shop
hcimig ctl app-group tier erp-shop d4e5f6a7b8 --tier 2
hcimig ctl app-group remove erp-shop d4e5f6a7b8
```

Other ways in: the group's page (*Add machines*, and the tier on each row); `"app_group": "erp-shop",
"app_tier": 2` in a job or a batch (the group is made when it is not there); the action `set-app-group`
for many machines (`hcimig ctl act set-app-group --ids a1b2c3d4e5,b2c3d4e5f6 --arg erp-shop:2 --yes`,
`--arg ""` takes them out); and a mapping rule with `app_group` and `app_tier`: the first rule that
matches a machine gives it that group when the machine is added. Machines that are there already are
not moved by a rule, and a rule is not changed when its group is renamed (edit the rule too). A machine
cannot join, leave or change tier while its group is being cut over.

**Is a machine missing?** The one that is forgotten is as a rule the one whose name says nothing: the server
that hands messages to the laboratory. The agents note with whom their machines are connected, so the group's
page names, under *Start order*, the machines that are connected to those of the group and are in no group
yet. **Add…** puts them in; untick what does not belong. *Add machines* lists them before you type a name, each
with the connection that says so ("connects to shop-db, port 3306"). At the end of that list, and not named on
the page, are machines that are connected to many others in the same way: the monitoring, the backup, a database
that several applications share. The page of a wave does the same with machines that are in no wave, and
`hcimig ctl app-group show` names them as well. hcimig puts none in by itself.

An agent has to be there for three hours before it says anything, and for two days for what runs once a night.
A machine that is read through its platform does not say with whom it is connected. It is named when the agent
of another machine sees it.

**The cutover of a group**

Asked for with *Cut over the group…* on its page (the group's name is typed), with
`hcimig ctl app-group cutover erp-shop --yes`, at a planned time (*Plan the cutover…*, or
`hcimig ctl app-group plan erp-shop "2026-12-12 22:00"`; `off` drops it), or by its wave: a wave's
*plan the cutover* plans a group once, for all its machines, when every machine of the group that is
still to cut over is in that wave and none of them needs your word first (step 1); otherwise those
machines are refused with that reason.

1. **Nothing is changed unless every machine is ready.** Each must have a good copy and pass the checks
   a single cutover makes, and have your word where one is asked for (a domain controller whose source
   stays on, 8.3; a volume read without a shadow copy, where that needs it, 12.4). The refusal lists what is missing, machine
   by machine; the group's page shows the same list before anybody asks. A planned cutover that cannot start within one hour of its
   time is not started, and the group says why. While the group's cutover runs, the copies its machines
   make on their own interval are left out.
2. **Copies first.** What a single cutover runs before its final copy (what was written since the last
   copy, or the compare of a change record that is not proven) runs for every machine
   while every source keeps working. These copies do not wait for those of other machines; the machines of
   the group take turns among themselves at the limits (2.2). While a copy waits, for its turn or for the
   update of its collector, the group's page says so beside the machine. When the
   slowest machine is through, those that waited for it are copied once more, all together, so that
   every machine is fresh when the first source goes off. From then on only final copies run. Before
   that, the reader of every VM, and the agent of every Windows machine, is asked whether a final copy
   could begin now: when another program is at work on one of them (a backup), the group waits with every
   source serving, its page names the machine and the program, and it goes on by itself when that has
   finished. A copy that is refused for such a program is the same wait and no failure. Nothing is copied
   while the group waits; when it is over, the machines whose copy is not fresh any more are copied once
   more first. When one of these copies finds out something that needs your word (step 1), the group's
   cutover ends here, with every source still on, and says which machine and why.
   When one of the copies fails, the group's page names the machine and why at once. A copy that hcimig
   does not try again by itself holds the group at once; one that it tries again holds the group when it
   still fails after the group's hold time (*Wait for machines that are late*). The choices are those of step 5: *Try
   again* (now, without waiting for the automatic try), *Start the ones that are good* (the failed
   machine is left out, the rest goes on to its final copies), *Give up*. Nothing was changed yet.
   A copy that **cannot reach its new VM** and keeps trying (its connection refused or lost, the
   reader's attempts 1 to 20) is named on the group's page from its first failed attempt: "its copy
   before the cutover cannot reach the new VM, retrying since <time>, attempt N of 20". It holds the
   group, with the same choices, when it has made no progress for the group's hold time counted from
   the cutover's order (or from its last progress), without waiting for the copy to give up. *Wait
   longer* then gives it the hold time once more (its copy goes on trying by itself); *Start the ones
   that are good* leaves it out. A copy that gives up while the group is held for it keeps the group
   held, as a failed copy.
   The hold time counts the time **without progress** (data read, compared or sent): a pass that starts
   again, by the manager's automatic try or taken up again, does not start it anew, and a hold that was
   raised stays until a person answers, the machine is left out, or its copy really moves data again.
   While the reader keeps saying that it retries (a warning younger than twice its pause between
   attempts plus a minute), the manager leaves the retry to it: it does not end that pass as lost even
   when the new VM has ended its session, and starts no automatic try of its own. When the reader gives
   up (after its 20 attempts) or falls silent, the usual rule applies again. Automatic tries count up
   over such rounds ("automatic try 2 of 5") and start from the first again only when the copy moves data.
3. **Final copies in reverse start order, moment by moment.** The last tier first, tier 1 last. The
   final copies of a tier start when the tier behind it **has taken its moment**, not merely started
   its copies: a source that is shut down or disconnected before its final copy (VMware, Hyper-V, Nutanix or SCP
   VM read without an agent, with that choice) is confirmed off (one whose system still works at its shutdown
   is waited for: 8.4, "The source is still shutting down"); an agent says that its writes are
   paused (Linux with "Also pause writes"), its shadow copy is made (Windows) or its source is opened;
   a VM read through its platform says its snapshot is made. So nothing in front still talks to what
   is behind it once that is copied. A source whose final copy runs and that does not say so within 2
   minutes is not waited for longer: the group's page then says that its copy can be newer than those of
   the tiers before it. The moments are recorded per tier in the group's record and in the report. Final
   copies read from one source host start 15 seconds apart.
   A running Linux machine read by its agent takes its moment at the **end** of its final copy (what was
   written meanwhile is read again until the copy shows one moment). So that the times of these copies
   do not add up, they all start at once, whatever their tier. Each one waits with its moment until it is
   its tier's turn, and sends what is written meanwhile ("the final copy is running; it waits for its
   turn in the application group"). No turn is given, and no other final copy is started, before all of them have
   sent what was written since the last copy. So a slow machine does not keep the writes of the others paused, or
   their sources off: until then every source of the group keeps working, and the group's page names the machine
   that still sends. One that has sent nothing for the group's hold time is not waited for any longer.
   A copy whose turn has come is waited for as long as it runs, at most 30 minutes.
   A Windows machine with a volume that is read without a shadow copy (12.4) comes to its moment at the end as well.
   Its copy starts at its tier's turn, and the tier behind it waits for that end, also at most 30 minutes.
   Services that are to be stopped on such a machine run on while it waits: they are stopped when its turn
   has come. With an older agent such a machine starts its final copy only at its tier's turn, so that its
   services stand still for its own copy and not for the others'.
4. **No new VM is started until every machine is that far.** A machine whose final copy and adaptation
   are good is switched to its own disk and waits, not started. Its page says "Ready, waiting for its
   group".
5. **If one fails, nothing is started.** The others wait, switched and not started, for 30 minutes (per
   group: *Wait for machines that are late*). Then, or at once when a machine failed for good, the group is **held**
   with one reason, and waits for a person:

   | Choice | What it does |
   |---|---|
   | *Try again* (`app-group retry`) | the failed machines' cutovers are started again; the others keep waiting. Where none has failed and some are only late, the button is *Wait longer*: they get the time once more |
   | *Start the ones that are good* (`app-group start-good --yes`) | the machines that are not ready are left out of this cutover and the rest goes on. Your name and the machines left out are written into the record. A machine left out stays as it is, or ends its own cutover by itself, and is cut over alone later |
   | *Give up this cutover* (`app-group give-up --yes`; also without a hold, and still in step 6) | no new VM is started. Sources that were shut down or disconnected for it come back in start order, tier 1 first, and each machine's record says what its reader found (section 8.4, "When a held cutover is given up"); the new VMs that were switched go back to the hcimig image, so the next copy sends only what changed. The group can be cut over again |

   A hold ends by itself when its cause is gone (the machine that was behind became ready).
   When hcimig is not signed in to the platform of the new VMs at this point (the manager was restarted and
   does not keep the password), the group is held as well: no source goes off before it can start the new
   VMs. Sign in under **Destinations**; the cutover then goes on by itself.
6. **Sources off, then the start by tier.** When every machine is ready, the sources that are still on
   are told what was chosen for them, in reverse start order. Then the new VMs start: tier 1, and each
   next tier when the tier before is **up**. A machine counts as up when its guest tools answer; where
   no tools are reported, when the new system itself says from its first start that it is up; and where
   neither can be expected, when the platform says it runs and the tier's wait is over (2 minutes; per
   group: *Wait after a tier starts*); in every case not before the ports that accepted connections
   before the cutover accept them again (a database starts later than its system; section 8.7a); a
   hand-made VM counts after the wait; a machine set not to start
   its new VM counts at once. If a tier is not up after 20 minutes, the group is held and names the
   machine it waits for; *Wait longer* gives it that time once more, *Go on without waiting for it* starts the next tiers on your word.
   When a new VM could not be started, *Try again* asks for the same start again. It is not offered where
   the services stopped for the final copy have run again on the source meanwhile, because what they wrote
   is not on that copy: go on without the machine and cut it over again when the group is through, or start
   the new VM from that copy all the same on the machine's page.

**Giving up after new VMs were started.** When the database does not come up, everything in front of it waits,
with its source off. *Give up this cutover* then takes the whole group back in one order. You type the group's
name for it, and `domain-controller` behind it when a domain controller was started (section 8.8). hcimig does this:

1. The new VMs that were started are powered off through their platform, all at the same time. That is not a
   shutdown of their systems. They are not deleted, and what was written on them stays on their disks only. On a
   manual destination you shut them down before you confirm; the dialog names them.
2. The new VMs that waited go back to the hcimig image.
3. The sources come back in start order, tier 1 first. Those that their own agent shut down or took off the
   network you bring back yourself (section 8.8); the dialog names them.

No source comes back before the new VMs are off. When the platform does not power one off, the group is held and
names it. hcimig tries again every minute. You can also shut it down on its platform and choose *Try again*, or
choose *Go on without it*: this machine stays as it is, and the others are taken back. A machine whose source is
gone stays on its new VM; the dialog names it.

**Going back with the whole group after its cutover** (since 2026-12-27). *Go back with the whole group…* stands on
the group's page beside how its last cutover ended (`hcimig ctl app-group go-back <group> --yes --arg <group>`). It is
offered when a machine of the group is on its new VM, also when the machines were cut over one by one. The question names the
new VMs that go off, the sources that you bring back yourself, and the machines that stay because their source is gone. You type
the group's name for it, as above. Then:

1. Every new VM of the group is powered off, all at the same time. If you can still reach those systems, shut them
   down yourself first. The VMs and their disks are kept.
2. The sources come back in start order, tier 1 first, each tier when the one before has answered, or after 90 seconds.
3. The group's planned cutover is taken back, and nothing of the group is cut over again by itself.

What was written on the new VMs since the cutover stays only there. A new VM that cannot be powered off holds the group as
above, and no source comes back before it is off. Afterwards the group's page names the sources that still need you. The new VMs are
left off: to cut over again later, restart each from the boot image on its machine's page, then copy. One machine alone goes back on
its own page (section 8.8).

**Nothing is added to what was chosen for the sources**, with one exception. Each machine keeps its own
choice (left running, disconnected, shut down). The cutover dialog of the group says how many sources
stay on the network: such a source and its new VM are both on the network afterwards. The exception:
for a Linux machine read by its own agent, with "Also pause writes" and "shut down"
or "disconnect", "Keep writes paused until the source is off the network" is ticked by hcimig in a group
(docs/changes.md, "Preselected for databases and application groups"; a database found on a machine
preselects it outside a group too). The group's dialog lists those machines, each with its box and why, and unticking one is
saved for that machine with your name before the cutover starts.

**While writes are paused.** The group's page and each machine's page say "writes on the source paused
since <time>" for as long as a final copy keeps a source's writes paused; a failed copy is named there
with its reason and when hcimig tries again. A final copy that pauses a source's writes (a Linux machine
read by its own agent) pauses them at the end of that copy, when little is left to read, and only once
the new VM has answered on the data connection (connected, and the token handshake done): while the new VM cannot be reached, its attempts are those of any copy
and the writes are not touched (the record says "This machine's writes are not paused"). While they are
paused the connection is watched closely (a ping every 5 s; a read or write that makes no progress for
20 s ends it; on Linux the kernel ends it when data stays unacknowledged for 10 s), and a lost
connection gets one window of 30 s counted from when the new VM was last heard. Until every disk is
stored, only the new VM's own answer ends that window: the manager's relay takes a connection also when
no new VM is there any more, and that does not count. So the writes go on
again at most about 30 s after the link went silent, and this final copy ends as failed; the next try
is a new final copy that again pauses only once the new VM answers.

**Going back after a group cutover.** When a person goes back from the cutover of machines of a group
(section 8.8), the group's state is `went-back` and each such machine says *Went back*, not "up".

**While a group is cut over or goes back**, its machines take orders from the group only: a single stop, copy or
cutover of a member is refused with "the cutover of application group erp-shop is running, and this machine is
part of it". When no group cutover runs, a member can still be cut over alone; the dialog and the
command line say first that it is in a group and where the group's cutover is.

**A manager that stops while a new VM is being started** (a crash, a power cut) asks the platform when it is
back, before it does anything: a new VM that runs ends the cutover. One that is still off three minutes
after the order was not started. Where hcimig took the source off through its platform, the source is put
back and the new VM is restarted from the hcimig image. Everywhere else a person decides, with *Start the
new VM* or *Give up this cutover*, and the final copy stays good: a source that shut itself down (hcimig
cannot start it), one that was off before or is left alone, a machine of an application group that is
cutting over (the group's *Try again* starts it, and the group goes on), and a cutover that had waited for
a person before. Until the platform answers, the machine says "the platform is asked whether it runs", and
no copy, start or removal is taken.

**After a manager restart** the cutover goes on where it was: what was asked, who is ready and what was
decided are on the manager's disk. A new VM whose start was under way when the manager stopped is not
started a second time: the group is held until the platform has said whether it runs.

**What you see.** One state per group (`copying`, `ready`, `cutting-over`, `held`, `done`,
`partly-done`, `went-back`, or `stopped`: machines failed and none copies) and one progress line ("3 of 4 ready, 0 started, 0 up"); each machine keeps its own
record with the group's steps in it. The migration report has a section per group with its tiers, its
cutover, how long it was held for a person, each machine's final-copy moment and how long its writes
were paused or it ran on after it, how long the service was away (per tier and for the whole stack:
from the first source that went off, or whose writes stayed paused until then, to the last new VM
counted as up), and the choices made (`hcimig ctl report --group erp-shop`, or
`GET /api/migration-report?app_group=erp-shop` for one group); the Excel file and the CSV name each machine's
group and tier.

| The manager says | What to do |
|---|---|
| "the cutover of application group erp-shop was not started: 1 of its machines is not ready. Nothing was changed" | read the list under it; finish or fix that machine, or take it out of the group |
| "application group erp-shop is cutting over: its machines stay as they are until that is over" | wait, or give the cutover up on the group's page |
| "your account noi may not use application group erp-shop" | a machine of the group is outside your scope; ask an admin |
| "already in application group crm-portal: a machine is in one group at most (take it out there first)" | take it out of the other group first |

**Limits to know.** The times above are first values, not yet tuned on real services. A Linux agent
source that keeps its writes paused until it is off the network lets them go on by itself when no order
reaches it for 15 minutes: in a group whose other machines take longer than that, its application may
write again before the source is taken off (the machine's record says so). At most 25 planned group
cutovers are started per scheduler round; the others start in the next rounds, in the order of their
times. The cutover of a group has been run against the manager's test platforms only; see the status
table in [reference.md](reference.md#status--read-this-first).

### 6.2 Servers in pairs: one after the other

Two servers that stand in for each other are there so that one of them works at any time. A wave or an
application group gives all its machines one time, and would switch both off in the same minutes. So hcimig
cuts over one of them, and **the other follows by itself when the first is checked on its new VM** (8.7a). There
is nothing to set up for this.

| Question | Answer |
|---|---|
| Which machines are a pair? | What the machines themselves say: nodes of one cluster, servers that share an address, a database or a DRBD disk and its second copy ([after-migration.md](after-migration.md), 13.11), domain controllers of one domain. Also two machines with a network on which only these two are, when their names differ in one letter or digit. Both have to be in hcimig. Names alone count for nothing. Machines of two accounts that do not see each other's machines are no pair |
| Which one goes first? | The one that does not do the work at that moment, where hcimig can tell. The work then moves once and not twice |
| And where all of them work at the same time? | Of the domain controllers of a domain, and of the servers of a Network Load Balancing, up to half are off together, and never both of two |
| What does the second one wait for? | Until the first is checked after its cutover. While that check says "Needs a look", or the cutover of the first waits for a person, the second one waits on. It does not wait for what holds no wave either: a wrong clock, the licence of Windows, a network from which nobody has come back (8.7a). A planned one waits too when the cutover of the first failed or was taken back: the same could happen to it |
| How long does it wait? | Three hours from its time, or to the end of the wave's window when that is later. After that it is not started, and nothing on it is changed |

**What you see.** The machine's page and its row say what it waits for, with a link: "erp-app1, which stands in for
erp-app2, is being cut over". The Cut over dialog says it before you confirm. The Plan dialog says it when the other
one is planned within three hours of the time you choose. The answer to a wave's *plan the cutover* names the machines
that start later.

**An application group is cut over in parts.** First one machine of each pair, by the rules of 6.1. When these are
checked, the others follow, together with every machine of the group that has none to stand in for it: the database
behind two web servers goes with the second of them. The group's dialog names who goes first. The others need no
second order. *Drop the plan* on the group's page takes them back.

**Give the window time for two cutovers**, one after the other, with the check of the first between them.

**Both at once.** Tick *Do not wait: both can be off at the same time* in the machine's Cut over dialog, or *All at
once* in the group's. This is right

- where the maker of the software allows no mixed pair, because both servers must have the same hardware or version;
- where a licence is bound to both of them;
- where the whole service is stopped for that night anyway.

On the command line: `hcimig ctl act settings --ids a1b2c3d4e5 --arg '{"pair_wait":false}' --yes` for a machine, before
its cutover, and `hcimig ctl app-group cutover erp-shop --at-once --yes` for a group (`--in-turn`: one after the other
again; both also with `plan`).

**What you do yourself**

- *Pairs that hcimig does not know*: servers behind a load balancer or a name in DNS, and those that only their programs
  know. Give them different times.
- *A server that collects values and the one that stores them.* The first keeps the values while the second is away.
  Do not cut both over in the same minutes.
- *A network that only the two use.* Choose a network at the destination for it that every node has: the two new VMs can
  run on different nodes. While one of the two is cut over and the other is not, this network has to reach both
  platforms. Otherwise each of them can take itself for the only one. Where that is not possible, cut both over at once.
- *Two nodes for the two.* When both are cut over, hcimig asks the platform on which nodes the new VMs run. Both on one
  node is an open point in the migration report: move one of them to another node. A rule of the old platform that kept
  the two apart does not come along. Make one on the new platform as well.

No pair has been cut over on the lab yet. The order, the wait and the parts of a group were run against the manager's
test platforms.

---

## 7. SCP as a destination

Details: docs/api-reference.md, "SCP". The route offered is the **admin route**: the new VM is made and copied
on the HCI cluster of an SCP resource pool, like any HCI destination. At the cutover, after the VM is
switched to its own disk and before it is started, SCP is asked to find it, hand it to the tenant (when
there is one), and put it into its group and onto its networks. A pool whose HCI you are not signed in
to is used **through SCP** instead (section 7.1a).

### 7.1 Set-up, once

1. Add the HCI connection of each pool's cluster and a **destination** on it (it gives the datastore
   and the network used while copying).
2. Add the SCP connection: `POST /api/connections` with `"kind": "scp"`, the URL and an access key and
   secret key (or a user and password). The certificate seen at the first sign-in is pinned.
3. Look at the pools: `GET /api/connections/scp-one/scp`. Only pools in state `ready` are offered.

| Pool `state` | Its text | What to do |
|---|---|---|
| `ready` | "VMs are made on HCI 192.0.2.11 (connection hci-a-conn, destination hci-a) and handed over at the cutover" | nothing |
| `needs-sign-in` | "sign in to HCI 192.0.2.25 to migrate into this pool" | add an HCI connection for that address |
| (no address) | "SCP does not say the address of this pool's HCI cluster: link it to an HCI connection by hand" | `PUT /api/connections/scp-one/scp/pools/<az>` with `{"hci_connection": "hci-a-conn"}` |
| `locked` | "sign in to HCI 192.0.2.11 again (connection hci-a-conn): this manager does not have its password any more" | sign in to that HCI again |
| `needs-destination` | "add a destination on HCI connection hci-a-conn: it gives the datastore and the network the copy uses" | add a destination |
| `not-a-target` | "a vmware pool: not a target" | not usable |

The four between `ready` and `not-a-target` go on with ", or add an SCP destination for this pool: VMs are
then made through SCP": the other way into the pool, without a sign-in to its HCI.

When SCP knows the cluster by another address than your HCI connection, link the pool by hand: on the SCP
card under *Destinations*, each pool's line says which HCI connection it uses and how it was found ("found
by the cluster's address" or "linked by hand"), with **Link to an HCI connection** / **Change the link**
(admins). The same PUT as above does it from a script. Link the cluster the pool is really made of: with a
wrong link the new VMs are made on another cluster and SCP refuses them at the hand-over.

### 7.1a Without an HCI sign-in: through SCP (the default)

A pool with no HCI route ready (`needs-sign-in`, `locked`, `needs-destination`) is used through SCP alone:
an **SCP destination** of the pool makes the VMs with SCP's API, under the admin project while they copy.
Its one real choice is the network the new VMs copy on (a classic switch or an edge port group of the
admin project in the pool, that reaches the manager); the datastore is automatic (the virtual datastore
with most room) and the name `scp-<pool>`.

- **One network to copy on**: when you add the SCP, and when you press **List again** on its card, the
  manager saves the pool's SCP destination by itself with that network (its parameters say `"auto": "1"`;
  the log has a `scp.route` line and the audit record a `destination.add` by `manager`). The row says
  **Ready** and, in one line, the network; **Change settings** edits it (it is then yours: the mark goes).
  It is checked through SCP as any SCP destination (below).
- **Several networks**: the row says **Choose the network to copy on**, with the network list and
  **Use this pool** in it. **More settings** opens the whole form (datastore, storage policy, VM group,
  name, boot image).
- **No network**: the row says **No network to copy on**; create one in SCP and press **List again**, or sign
  in to the HCI. Where the HCI is signed in to and has no destination yet, the row says **Needs a
  destination** and offers **Add a destination**: nothing is needed in SCP then.

The HCI sign-in stays offered as the quiet other way on these rows. What it adds: a **test start** before
the cutover (cloning the new VM) needs it.

Not made by itself:

- for an SCP connection added by a manager that did not do this yet (**List again** on it does not
  either), and while this manager has exactly one destination: a job created without a destination
  (`hcimig ctl create` without `--destination`) goes to that one, and a second destination would turn it
  into "say which". Set the pool up in its row then;
- for a pool whose SCP destination a person removed (the pool's row then has the HCI sign-in first and
  **Make VMs through SCP** beside it; `route_removed` in the pool list);
- when the name `scp-<pool>` belongs to another destination;
- for an SCP added by an account that is not an admin.

When a pool's HCI route becomes ready later, new VMs go that way (`route: hci`, the default when both are).

### 7.2 With a tenant, or without

- **With a tenant**: the VM is handed to the tenant, put into its group, and its cards are put on the
  tenant's networks (VPC subnets, classic switches, or edge VLAN port groups it owns). The tenant's **quota** applies. Every card needs
  one of the tenant's networks in that pool, because SCP detaches the cards when it hands a VM to a
  tenant.
- **Without a tenant** (empty `tenant`): nothing is handed over. The VM stays under SCP's admin
  project, on its classic network unless cards are given: a card can go onto one of the admin's
  classic switches or onto an **edge's VLAN port group** ("Edge1 / VLAN40"), as SCP lists them for
  the pool (`classic-bvswitches`). No quota applies.

Example target, by name (names are turned into SCP ids):

```sh
hcimig ctl create --source fin-db01 --pool Pool-A --tenant tenant-one --vm-group finance \
  --network vpc:sub-1=198.51.100.50 --interval 60
hcimig ctl batch vc-north --folder Finance --pool Pool-A --tenant tenant-one --vm-group finance \
  --network vpc:sub-1 --wave w-finance --auto-start
```

A network is named the way the list in an error prints it, with or without the bracket at its end
(`"demo-vpc / app-subnet"`), as `vpc:subnet` or `vpc/subnet` (here a VPC called `vpc` and its subnet
`sub-1`), by the subnet's name alone when only one of the tenant's networks has that name, or by
SCP's id. Case and spacing do not matter. A classic switch is named by its name, an edge's port
group as `edge / port group`. `=address` after the name gives the card a fixed address on a VPC
subnet; in the console it is *Address on the new VM* on the machine's page (5.7).

**With no address chosen**, hcimig asks SCP for the source's own when it belongs to the subnet, of several the first.
Otherwise SCP chooses one. It also does when it refuses the source's, for example because another VM has it; the
machine's record then says so.

**The address inside the system.** An address chosen here is set in the copied system too, with the subnet's
mask and gateway (5.7). With none chosen, a Windows with a fixed address gets the source's back when that is
in the subnet, and otherwise keeps DHCP and takes what the subnet gives. A Linux with DHCP takes the
subnet's address. The files of a Linux with a fixed address are then not changed; Sangfor's guest tools set the
subnet's address once they are installed, some minutes after the first start (seen on CentOS 7 and
Windows 7). With the tools install switched off, hcimig warns and you set the address on the new VM's
console.

`--storage-class` is needed only when the tenant has quota for more than one storage class in that
pool.

### 7.3 Quotas

The quota check counts **this machine together with every other job of that tenant and pool not yet
handed over**. So it covers the whole batch and the whole wave, not one VM at a time. Figures are at
most 10 minutes old.

Before you start a large wave into a tenant, run the dry run (section 5.4) and read `totals[].quota`.
The tenant picker also shows what is left per pool when the manager has read it in the last 10 minutes.

A tenant's quota for its own images (SCP: *Private Image Repository*) is not used by a migration: the
manager uploads its boot image into the admin project. It counts only when somebody uploads a hcimig ISO
into the tenant by hand, for example to run a manager there: about 210 MB for each version, so delete the
older ones that no VM uses.

### 7.4 The checks before anything is copied

They run at job creation, for each VM of a batch, in the dry run, and again when a cutover starts. A
refusal is a `400` (in a batch: the VM's `reason`). Each sentence as `hcimig ctl` and the API print it,
what it means, what to do (the console leaves out the names of API fields in brackets, such as
`(create_group)`, and says the sentence in Thai when Thai is chosen):

| Sentence (as printed) | Meaning | What to do |
|---|---|---|
| "tenant tenant-one has 1 cores left in pool Pool-A: needs 6 (this machine and 2 others waiting for this tenant and pool)" | not enough CPU quota for this VM plus the ones already waiting | raise the quota in SCP, or move some machines to another tenant or wave. Deleted VMs count until SCP's recycle bin is emptied |
| "tenant tenant-one has 2048 MB of memory left in pool Pool-A: needs 16384 MB (this machine and 2 others waiting for this tenant and pool)" | same for memory | same |
| "tenant tenant-one is not linked to resource pool Pool-A: link it in SCP (Tenants, resource pools) or choose another tenant" | the tenant cannot use that pool | link it in SCP |
| "tenant tenant-one has no group "finance" in resource pool Pool-A: choose one of its groups, or let hcimig create it (create_group)" | the group does not exist | pick an existing group, or set `create_group` |
| "tenant tenant-one has no network in pool Pool-A: create one in SCP first (a VPC with a subnet, or a classic switch once the tenant's classic network is turned on in SCP's console)" | the tenant has nowhere to put the cards | create a network in SCP; hcimig never creates networks |
| "card 1 needs one of tenant tenant-one's networks in pool Pool-A: SCP detaches the cards when it hands a VM to a tenant (...)" | a card has no network given | give a network for every card (the list of the tenant's networks is in the brackets) |
| "card 2: "vpc:sub-9" is not one of tenant tenant-one's networks in pool Pool-A (...)" | wrong network for that tenant | choose one from the list in the brackets |
| "card 1: a fixed address is given for a VPC subnet only, ... is a classic switch" | fixed IP on a classic switch | remove the IP, or use a VPC subnet |
| "tenant tenant-one has quota for 2 storage classes in pool Pool-A: say which one the disks go on (storage_class): ..." | more than one storage class | give `--storage-class`; the list shows what is left in each |
| "tenant tenant-one has no quota for storage class "Gold" in pool Pool-A: choose one of ..." | that class is not in the tenant's quota | choose one from the list |
| "SCP scp-one has no resource pool "az-9"" / "SCP scp-one has no tenant "tenant-x"" | wrong id or name | check the pickers |
| "SCP scp-one has no tenant named exactly "TENANT-ONE" (tenant names are matched with their letter case; SCP has "tenant-one"): write the name as SCP shows it, or the tenant's id" | the tenant's name differs in letter case | write it as SCP shows it, or give the id (the console's pickers send ids) |
| "SCP scp-one has 2 tenants named "finance" (ids ...): name the tenant by its id" | several tenants share that name | give the tenant's id |
| "resource pool Pool-A is reached through HCI 192.0.2.11, which has 2 destinations for it (hci-a, hci-a2): say which one (destination)" | the pool's HCI has several destinations | add `destination` |
| "destination hci-b does not make VMs in resource pool Pool-A (its destinations: hci-a)" | destination and pool do not match | use one of the pool's destinations, the list in the brackets |
| "there are 2 SCP connections (scp-one, scp-two): say which one (scp)" | ambiguous | give `--scp` |
| "there is no SCP connection: add one first (Destinations, "Add an SCP")" | none set up | add it |
| "sign in to SCP scp-one again: this manager does not have its secret key any more" | after a restart, without kept sign-ins | sign in to SCP again |

**The check of an SCP destination.** A pool used through SCP alone (its SCP destination) is looked at
through SCP when the destination is saved, when you press **Check again** on the pool's row
(`hcimig ctl check <destination>`, `POST /api/destinations/<name>/check`), and whenever its SCP
connection is checked. It reads only: nothing is made or changed. Five lines, and one more when the
destination names a storage policy; the last line, the test VM, is "not needed" until you run the deep
check:

| Line | What is looked at | When it fails |
|---|---|---|
| Sign in to SCP | the SCP connection and its key | "sign in to scp-one again ...": use Change sign-in on the SCP's card |
| Datastore in the resource pool | the datastore the destination names, or the virtual datastore with most room | "the resource pool has no datastore "gold-1" (it has: ...)": change the destination's settings |
| Memory and CPU of the pool's cluster | what SCP reports for the cluster: memory free, CPU in use | a warning, never a block: "cluster ... has 12 GB of memory free", "cluster ...'s CPU is 95% busy" (under a tenth of the memory free, or CPU over 90%): look at the cluster before a large wave goes there |
| Network of the new VMs while they copy | each network the destination names, among the admin project's classic networks and edge port groups in the pool | "the admin project has no classic network or edge port group "copy-net" in this resource pool (it has: ...)": change the settings |
| Boot image in SCP | whether hcimig's boot image is in SCP for this pool; when it is not, it is uploaded with the first new VM. Only an image the manager uploaded itself (in the admin project, with its description and the boot image's size) is used; one of the same name that anyone else made is left alone and named on this line ("SCP has 1 image(s) named ... of another owner or not made by this manager, left alone: no new VM starts from them (...)") | a warning, never a block: "SCP did not list its images ..." (the account needs the right to list and upload images) |
| Boot image in SCP (an image you named) | that the ISO image the destination names is in SCP, ready, and in this pool | a block, because nothing is uploaded in its place: "SCP has no image "..."": upload the boot image in SCP, or let the manager upload it |
| Storage policy of the new VMs' disks | only when the destination names one: that the datastore has it | "datastore ... has no storage policy "..." (it has: ...)": change the settings |
| Make, read and delete a test VM through SCP | only in the deep check: a small VM made as a migration makes one, read back, deleted | SCP's own sentence for what it refused; a block until a check passes again |

**The deep check of an SCP destination** (*Deep check…* on the pool's row, `{"deep": true}`; measured on
SCP 6.12.0 of the test lab: 1 min 28 s with the upload of the boot image, about half a minute after that).
Reading cannot show everything: sites have met their first refusal (the host name of the VM, the path of
the boot image) only when the first machine was added. The deep check makes that first VM without a machine: `hcimig-check-…`, 1 CPU, 512 MB,
a 1 GiB disk, on the destination's datastore, storage policy and network, with the boot image in its CD
drive (uploaded first when SCP does not have it yet, about a minute). It is never started and its card is
not connected. It is read back and deleted; SCP keeps a deleted VM in its recycle bin until it empties it.
The dialog lists this before anything is made. If the delete fails, the report names the VM and its id so
you can delete it in SCP. It is not tried when a line above it failed. A read-only **Check again**
afterwards shows the test VM line as "not needed" again.

**Storage policy and boot image of an SCP destination** (the pool's row, *Change*; on SCP 6.12.0 of the
test lab the policy list was read and a test VM was made with a policy that is not the default). Choose a datastore and the form offers its
storage policies (replicas, performance class); with *Automatic* as the datastore, or on an SCP older than
6.9.0, there is none to choose and SCP's default applies. It applies to VMs made from then on. The boot
image is uploaded by the manager by itself, once per pool. The first new VM in a pool waits for that, and so does the
first one after an update of hcimig (a minute or two, longer on a slow line): its page says that the boot image is
being uploaded and how much of it is sent. **Use an ISO image already in SCP** is for a site
where you put this manager's boot ISO into SCP yourself (download it from the console's header). It must be
the current one: after a manager update, upload the new ISO and choose it again. SCP does not say where an
image's file is. One that is not where SCP puts the images uploaded through its API is refused by its path
(SCP 6.12.0: "The ISO file does not exist. Please check the CD/DVD configuration of the VM and try again.";
6.11.3: "The image file (...) does not exist"); the VM is then made without it and the image goes into its
CD drive by id, so that VM has no tools ISO (next paragraph). That the 6.12.0 sentence is taken so is
tested on the fake SCP, not yet on a real one.

**A new VM without HCI's tools image.** When SCP did not take the boot image by its path, the VM is made
with the image by id and has no tools ISO. The machine's page and the Cut over dialog say so before the
cutover: the tools are not installed by themselves (a Windows system then starts from an IDE disk).
Before the cutover, open this VM in SCP and install vmTools from its page. SCP's console puts the image into
the running VM (its API has no such call), the boot image finds it within seconds, and the note goes. After
the cutover you can still install them there yourself.

A new VM that is started from the boot image again loses that ISO too, and so does every test VM: SCP
cannot put it in later. Since 2026-12-26 the manager keeps what the new VM had of it (about 120 MB in its
data folder, `platform-tools`, once per version of the tools) and gives it back by itself, only to the same
new VM and its test VMs. It is removed when no open migration needs it. The note on the machine's page
appears only when there is nothing to give back: the new VM ran an older boot image, or the manager's data
disk had no room (four times the size must be free).

While a line fails the pool's row reads "Can't be used", and no new VM is tried there: a job is refused
with the line's sentence, as on an HCI destination. A check that got no answer from SCP is repeated by
itself after 1, 5 and 15 minutes. What the check cannot tell: whether SCP accepts the VM itself (the
host name, attaching the image); that still shows at the first machine.

### 7.5 The hand-over at the cutover

Each step is in the job's log by name:

1. `scp.find`: SCP looks for the new VM by its exact name in the pool, confirmed by a MAC address, in
   the admin project (where a VM made on HCI appears) or the target tenant only: a VM of that name in
   any other project is left alone. A hand-over done again uses the VM found the first time, by its SCP
   id. It asks again until SCP lists it (3 minutes at first; the deadline adapts to how long SCP took
   before).
2. `scp.allocate` (only with a tenant): about 45 s. SCP detaches the card; that is expected.
3. `scp.place`: one edit for the group and the cards. MACs and every other card setting are kept; only
   the network changes, and on a tenant's subnet the address: the one chosen, or the source's own where it
   belongs there (7.2). If SCP refuses that one, the order goes once more without it (`scp.address`).
4. The start, as for any job that starts its new VM.
5. `scp.verify`: SCP says the VM runs.

The job stays `cutting-over` (step `cutover.handover`, "handing the new VM to SCP") until the hand-over
ends. It becomes `done` only after a hand-over that worked, or after one that failed.

**SCP is asked before you confirm.** For a machine that goes into a pool, the Cut over dialog shows
"SCP was asked: the tenant has room for this machine, and its group and networks are there." If SCP
would refuse it (no quota left, the tenant not linked to the pool, a network or group that is gone),
the dialog shows the refusal in SCP's words with what to do, and the cutover cannot be confirmed until
that is fixed. The same "what to do" line is shown with a hand-over that failed. A refusal hcimig does
not know is not left bare either: its line says where to read more (SCP's operation log, at that time).
When many machines are added at once, the result card says what to do once per kind of refusal it knows,
with how many machines it is about ("What to do: 12 machines: Link the tenant to the resource pool in
SCP ..."), next to **Try the 12 not added again**.

A machine that goes into a pool names its sixth step "Running in SCP"; handed over, its state reads
"In SCP" in both lists (`in_scp` on its row). The last column of the board is "Running on HCI or in SCP"
when the manager has destinations of both kinds. Where a person made the new VM, on whatever platform,
the sixth step is "Running on the new VM" and the state "Migrated": hcimig does not say "HCI" of it. A
machine whose system was not adapted is called so in the lists too (`not_adapted` on its row).

**A failure never undoes the cutover.** The new VM is ready but not started, and the source was not
touched, unless it was shut down or taken off the network before the final copy: then it stays so, the
machine says "the source is off", and a third choice brings it back (7.6). The detail says:
"cut over; not yet in tenant tenant-one: <SCP's message>. The new VM is ready but not started, and nothing
was done to the source. Hand over again, or start the new VM under the admin project (Start outside the
tenant). What the source writes after the final copy is not on the new VM: if it was in use since, give this
cutover up and cut over again".

Hand-over failures and what to do:

| Sentence | Meaning | What to do |
|---|---|---|
| "SCP has no VM named "fin-db01-hci" in pool Pool-A: check that the VM exists on the HCI cluster of this pool and that SCP has picked it up (it can take a few minutes after the VM is made)" | SCP has not listed the VM yet | wait a few minutes, then Hand over again |
| "SCP has 2 VMs named "fin-db01-hci" in pool Pool-A that match (ids ...): rename the extra ones in HCI or SCP so the VM to hand over is unique, then try again" | name clash | rename the other VM, then Hand over again |
| "SCP has a VM named "fin-db01-hci" in pool Pool-A, but none of its network cards (...) has the MAC address of the migrated VM (...): it may be another VM with the same name" | a different VM with that name | find and rename it |
| "SCP lists a VM named "fin-db01-hci" in pool Pool-A with the new VM's MAC address only in another project (...), neither the admin project, where a VM made on HCI appears, nor the target tenant: it is not taken as the new VM and nothing is handed over ..." | a VM in another project has the new VM's name and MAC address, and the new VM itself was not listed in time | look in SCP at who made that VM; if the new VM is still to appear, Hand over again later |
| "SCP task ... still running after ...: it may still finish; look it up in SCP's operation log" | SCP is slow | check SCP's operation log; Hand over again is safe |
| "SCP task ... failed without saying why: look it up in SCP's operation log" | SCP failed | read SCP's log, fix, Hand over again |
| "the manager restarted during the hand-over" | restart in the middle | Hand over again |
| "the SCP connection "scp-one" no longer exists" | removed | add it again |
| "card 1: "vpc:sub-1" is not one of tenant tenant-one's networks in pool Pool-A any more" | the network changed in SCP since the job was made | change the job's target (`hcimig ctl target`), then Hand over again |
| a quota sentence (7.4) | quota was used up by others before this cutover | raise the quota, or Start outside the tenant |

### 7.6 Hand over again, and Start outside the tenant

- **Hand over again** (`hcimig ctl handover <job>`, console "Hand over again", act `handover`): safe to
  repeat. A VM already in the tenant is not allocated again; one already in its group and on its
  networks is not edited again, and the log says
  "already in tenant tenant-one, group finance, on its networks: nothing to do". When it succeeds, the
  rest of the cutover follows (what was chosen for the source, then the start). A source that was taken off
  before the final copy is looked at first: one that was started since holds the new VM back (8.4).
- **Give up this cutover** (console, or `POST /api/jobs/<id>/stop`): offered when the source was
  shut down or taken off the network before the final copy, because then nothing of the machine runs
  while the hand-over waits (the machine's page says "the source is off"). The new VM is not started, the
  source is started or connected again, and the machine is copied again before its next cutover.
- **Start outside the tenant** (console "Start outside the tenant", act `start-anyway`): runs the rest of the cutover now (the
  source is looked at first here too), with
  the VM where it is (under the admin project; or, after a successful allocation, in the tenant without
  its network). So a night cutover never waits for someone to raise a quota. Hand over again works
  later on the running VM. The row then says
  "started without the hand-over to SCP: not yet in tenant tenant-one".

For many machines at once:

```sh
hcimig ctl machines --cause handover:tenant-one              # list them
hcimig ctl act handover --cause handover:tenant-one --yes    # runs a few at once; prints progress
hcimig ctl act start-anyway --cause handover:tenant-one --yes
```

`handover` on many machines runs as an operation: it starts at 2 at once, adds one after each hand-over
under 10 s, halves after one that failed or took over 60 s, at most `handover_parallel_max` (default 8).

Refusals of these actions: "this machine does not go to an SCP tenant: there is nothing to hand over"; "the
hand-over to SCP is part of the cutover: this machine is not cut over yet"; "only a cutover whose hand-over to SCP failed waits to be
started"; "the destination cannot start the new VM: start it on the platform".

### 7.7 Changing a sign-in, removing a destination, removing an SCP

These hold for an HCI destination and for an SCP alike.

- **Change sign-in** (the card of the HCI, vCenter or SCP): a new password or key, another account or a
  new address. It is saved under the same name (`POST /api/connections` with the same `name`), so the
  destinations, the pool links, the machines and the collector that use the connection stay. At the
  same address the pinned certificate stays (a different one is refused until you accept it); at a new
  address the certificate seen there is pinned, as at a first sign-in, and written to the log.
- **Rename a destination** (its form: *Change*, the **Name** field;
  `POST /api/destinations/<name>/rename` with `{"to": "bkk-prod"}`): a destination is first called by its
  address (an SCP destination `scp-<pool>`), and can be given a name that says more, when it is added or
  later. Everything that names it moves with it: its machines (their record says "its destination ... is
  called ... now"), the mapping rules, site defaults and waves that send machines there, and the accounts
  limited to it. Nothing changes on the platform. Refused for a name another destination has, while the
  destination is being checked, and while machines are still being added to it. Machines already archived
  keep the old name in their record.
  A **connection** (the sign-in to an HCI, vCenter, SCP) keeps the name it was added with: its kept
  sign-in, its collector, its readers and the origin of every machine are filed under it. What people
  choose and read in rules and reports is the destination.
- **Remove destination** (`DELETE /api/destinations/<name>`): new VMs can no longer be made there.
  Nothing on the platform is deleted (the VMs made there and the boot image stay), finished machines keep
  their record, and the sign-in stays as a connection. It is refused while something still sends machines
  there, and the answer names them: "destination hci-a is still in use: 3 machine(s) not cut over go
  there (erp-01, erp-02, erp-03): change where they go, or remove them; the mapping rules send machines
  there (rule erp): change the rules; wave w-erp sends its machines there: change the wave. Then remove
  it". In the console the button leads to those machines first.
- **An SCP whose sign-in the manager no longer holds** (its key was lost, e.g. after a restore): the card
  keeps the address, the destinations that wait, and each pool that has a destination with what it was
  saved with (network, datastore, group, storage policy, boot image, machines). That is the manager's
  own record. The other pools are read from SCP and are listed again after you sign in.
- **Remove an SCP** (`DELETE /api/connections/<scp>`): refused while an SCP destination makes its VMs
  through it, or while a machine not cut over, a rule or a wave still goes into one of its pools. Remove
  those first (a pool's SCP destination has its own "Remove destination" on the pool's row).
- A destination whose connection was removed says so on its card and offers "Sign in again" (sign in to
  the same address: the destination is used again as it was) and "Remove destination".

### 7.8 Removing a machine, with or without its new VM

*Remove…* on a machine's page takes the machine out of hcimig. It is refused while a copy runs. The
source is not touched, with one exception: when hcimig shut it down or took it off the network for a cutover
that did not finish (one that waits for a person, a hand-over to SCP that failed), its reader is told to
start or connect it again. When no reader reports, the manager's log says that the source is still off.

- The dialog names the new VM hcimig made and where it is: "Its new VM erp-01 stays on hci-a, unless
  you tick the box below. Setting this machine up again makes another VM and copies everything again."
- **Also delete the new VM** is offered below it and is not ticked. Ticked, hcimig deletes that VM on
  the destination with its disks first, then removes the machine. The copy so far is lost to hcimig. On
  Sangfor HCI and SCP the deleted VM goes to the platform's recycle bin: it can be restored there until the
  bin is emptied, and its disks take their space until then. If the platform refuses the deletion, the machine stays in the list and the reason is
  shown.
- It is not offered for a migration that is finished (that VM is the machine in use now) or for a VM a
  person made by hand (`manual` destination): delete those on the platform yourself.
- API: `POST /api/jobs/<id>/delete?arg=with-vm`. The manager log names the VM in both cases.
  CLI: `hcimig ctl delete <job> --yes --with-vm`.
- **Many machines** (*All machines*, tick them, **Remove**): the same box, "Also delete the new VMs hcimig
  made for them", not ticked. Ticked, the removal runs as an operation with its progress on the page; a
  finished migration among them, or a machine that went back after its cutover (its new VM holds what was
  written in between), is refused with the reason and stays in the list, the others go. CLI:
  `hcimig ctl act remove --ids ... --with-vm --yes`.
- **Forget** (a machine that is not set up): for a VM read through its platform, hcimig also stops reading
  it, so it does not come back to the list by itself. Nothing changes on the VM; pick it again under *Add a
  machine* to migrate it later. A machine with an agent inside is only taken off the list (or use *Remove
  agent and forget*).

---

## 8. The cutover night

In short: the day before, check that the wave is In sync and has no problems, read each machine's
forecast and what it does to its source (8.3). On the night, planned cutovers start by themselves;
watch Problems, and answer a cutover that waits for a person (8.4). Pause the other waves if you want
the links quiet (8.6). Afterwards read the check of each new VM (8.7a) and hand over the report (8.13).

| You want to know | Where |
|---|---|
| what a status, a group or a cause means | 8.1, 8.2 |
| how long a cutover will take, and why a machine's is long | 8.3 |
| domain controllers, databases, services to stop, BitLocker, the TPM | 8.3 |
| a licence key, a serial line, a special card or a licence that does not come along | 8.3; [after-migration.md](after-migration.md), 13.6 and 13.9 |
| a cutover that waits: the copied system may not start, source not confirmed off, its address answers, a source started by hand | 8.4 |
| what happens to the source when a held cutover is given up | 8.4 |
| compare every block before the cutover (verify) | 8.5 |
| spare a large Windows server the shadow copies of its ordinary copies | 8.5 |
| pause every copy of a wave, and what a paused copy does when it goes on | 8.6 |
| act on many machines at once | 8.7 |
| after the cutover: checked, not checked yet, needs a look | 8.7a |
| go back to the source | 8.8 |
| look at the migrated machine without a cutover (test start) | 8.9 |
| the CSV files for the CMDB and firewall teams | 8.10 |
| notifications, cutover hooks | 8.11, 8.12 |
| the migration report | 8.13 |

### 8.1 What the pages show

*All machines* filters and groups by site, cluster, host, destination, wave and cause. Where an SCP is
connected it also filters and groups by **SCP pool** and **Tenant**, so one tenant's machines can be
listed, counted and acted on together. The migration report and its CSV name the pool, tenant, VM group
and how the hand-over to SCP stands for each machine. When machines have a device or a licence that does not
come along, the filter **Stays behind** is there and shows only those (8.3). In sight are the state, the
destination, the wave, the connection and every filter that is set; the others are behind **More filters**.

A copy under way says how far it is and about how long it still takes ("43% · about 25 min left"), in
the list, on the machine's page, on *Today* and in `hcimig ctl machines`; *Sort* by **Time left** shows
what is done first. The time is what is left to read, over all disks of the machine, at the speed of the
last two minutes. Nothing is said for the first half minute of a copy, and when no report came for a
minute.

Every machine is in one **group**:

| Group (API) | Console label | What it means |
|---|---|---|
| `problem` | Problems | failed (and not being retried), source or new VM not reporting, the SCP hand-over failed, or a planned cutover that would be refused as the machine is now (section 6) |
| `ready` | Ready for cutover | copied and in sync |
| `to-start` | To start | waits for a person: not created, not copied yet, paused |
| `moving` | Moving on their own | the manager's turn: copying, waiting its turn, planned cutover, retrying by itself |
| `done` | Finished | on HCI |

The **turn** says whose move it is: `you` (the console says "needs you"), `auto` (the manager's), or
`done`. Problems, Ready and To start are all "needs you". The header of Today counts the ones that are
only not started apart: "N machines need you. M more are not started yet.", or "Nothing needs you.".

**Statuses** (API value → console label):

| Status | Label | Group |
|---|---|---|
| `create-vm` | VM not created | to-start |
| `vm-starting` | VM starting | moving |
| `waiting-vm` | Waiting for VM | to-start |
| `ready` | Ready to copy | to-start |
| `queued` | Waiting for its turn | moving |
| `scheduled-first` | Scheduled | moving |
| `copying-first` | First copy | moving |
| `copying` | Copying | moving |
| `synced` | In sync | ready (moving when a cutover is planned) |
| `paused` | Paused | to-start |
| `cutting-over` | Cutting over | moving |
| `failed` | Migration stopped. A cutover or a first copy that waits for a person: "Cutover waits for you", "First copy waits for you". A machine that a person took back: "Went back after the cutover" | problem (moving while it retries by itself: "Trying again"; problem once it is tried only every hour) |
| `src-offline` | Source not reporting | problem |
| `src-put-back` | VM put back | to-start |
| `rcv-offline` | New VM not reporting | problem |
| `handover-failed` | Hand-over failed | problem |
| `done` | On HCI | done |

### 8.2 Causes

A machine that is held up has a **cause**, a stable key you can filter on (`--cause`). The text is what
the Today page and the filters show (`causeText` in `internal/manager/machines.go`):

| Cause key | Text on screen | What to do |
|---|---|---|
| `other-manager:<id>` | "Another manager (<id>) is copying these VMs" | section 10.3 |
| `collector-offline:<name>` | "The collector or Hyper-V host <name> is not reporting in" | open the collector VM's console; check its network; it comes back by itself |
| `manager-moved:<ip>` | "No contact since this manager's IP changed (before: <ip>). …" | section 10.4 |
| `sites-offline:<n>` | "<n> other sites fell silent together. …" | check the internet line, the public address and the firewall rule at this end (section 10.4) |
| `source-offline:local` | "The source is not reporting in" | check the source machine or its agent; a source that is gone for good: section 8.4, "The source is gone" |
| `source-offline:<site>` | "The source at <site> is not reporting in" | check the link to that site |
| `source-set-back` | "The source was set back to an earlier state, or a copy of it was started: install the agent again on the source" | section 12.3, "The source was set back to a snapshot" |
| `source-elsewhere:<address>` | "The source seems to have another IP address now (<address>): say whether it is the same machine" | compare that address with the source's own screen, then *It is the same machine* (section 9.4) |
| `receiver-offline:<destination>` | "The new VM on <destination> is not reporting in" | open the new VM's console on HCI; the boot image menu shows network status |
| `connection-locked:<connection>` | "The connection <connection> needs its sign-in" | sign in to that connection again |
| `vm-late:<destination>` | "The new VM on <destination> was started but has not reported in: open its console on the platform" | section 12, "The new VM never reports in" |
| `vm-claimed:<address>` | "Two machines say that they are the new VM (the second from <address>): choose which one to keep" | check the machine at <address>: it holds the enrollment secret and copied the new VM's MAC (section 6 of docs/security.md). Nothing is copied until you choose (section 9.4) |
| `vm-new-address:<address>` | "The new VM seems to have another IP address now (<address>): say whether it is the same VM" | compare that address with the new VM's console, then *It is the same VM* (section 9.4) |
| `destination-blocked:<destination>` | "The destination <destination> cannot create VMs (see its check)" | open the destination's check (`hcimig ctl check hci-a`) |
| `destination-full:<destination>` | "The destination <destination> has no room now" | free space or memory on HCI; it continues by itself |
| `handover:<tenant>` | "Cut over, not yet in tenant <tenant>" | section 7.6 |
| `handover:admin` | "Cut over, not yet in its SCP group and networks" | section 7.6 |
| `retrying:<step>` | "Stopped at the step "<its name>"; tried again by itself" | usually wait; it retries after 1, 2, 5, 10, 15 minutes |
| `not-through` | "The copy breaks off in every try; tried again by itself" | look at the link between the source, the new VM and the manager (section 12.4, "Connection lost" on a copy); nothing has to be started again |
| `retrying:source.away` | "Waits for the PC, which may be asleep or switched off; goes on by itself when it is back" | nothing, or switch the PC on |
| `failed:<step>` | "Stopped at the step "<its name>""; "The copy stopped" for `failed:pass.done`, when no step of its own is known | read the trail (section 12) |
| `failed:<step>` of a cutover held for a person | "The cutover waits for a person: an address of the source answered on the new VM's network" (or "...: the copied system may not start on the new VM", "...: the hook before the start did not agree", "...: the source is not confirmed off") | section 8.4 (8.12 for the hook) |
| `failed:source.clock` | "The first copy waits for a person: the clock of the VM's host differs from hcimig's, and a snapshot can set the VM's clock to it" | section 12.4 |
| `agent-service` | "Installed, but its service has not reached the manager" | section 12, "The agent's service never reached the manager" |
| `check-look` | "Migrated, needs a look" | section 8.7a |
| `source-off` | "The source is still off after a cutover that did not happen" | section 8.4, "When a held cutover is given up": start it on its own platform, or let hcimig do it when its reader reports |
| `source-put-back` | "Its source VM was put back: add it again to go on" | nothing starts by itself until you do: shut the VM down in HCI if it runs, and add it again (*Add a machine → Sangfor HCI VM*). The migration goes on with it, and its next copy compares everything |
| `went-back` | "A person went back after the cutover: decide what is next" | section 8.8 |
| `plan-held` | "The planned cutover will not start as the machine is now" | **Decide…** on the machine's page (section 6, "Known before its time") |

Today's summary (`/api/summary`) lists every cause with its count and up to five machine names. A machine
that stopped at a step says in its row what stopped it (the first sentence of its detail line, the whole
of it on hover); when all machines of the cause stopped for one reason, *Today* says that reason instead
of the names. `hcimig ctl machines --group problem` lists the machines themselves, with a cause column in
words; `--json` and `--csv` have the key.

### 8.3 Before the window

Does somebody have to approve the cutovers first? **Report** on the wave's page, then **Open the plan**, gives
the sheet for that (8.13).

1. All machines of the wave are `ready` (In sync). `hcimig ctl machines --wave w-finance --group ready`.
2. No `problem` in the wave: `hcimig ctl machines --wave w-finance --group problem`.
3. Read the **cutover forecast** on each machine's cutover dialog (or `cutover_forecast` in
   `GET /api/jobs/{id}`):
   - "Final copy and switch to the new VM: about 4 min of downtime." The target is 5 minutes from the
     click to the new VM started. The estimate is the last copy of the same kind plus about 60 s for the
     adaptation and the switch. Once three new VMs of the destination have come up, the time until the
     system of the new VM is up is counted too. Where a person starts the new VM, the line says that the
     downtime ends with that.
   - "The final copy takes longer here", with the reason. Plan such a machine for a quiet hour.
   - "Copy what changed since the last copy, more than once if that shortens the final copy." (copies before
     the final one, while the source keeps running: "The copies before the final copy", section 6)
   - Under "All steps and details", what the final copy reads: only what changed since the last copy (VMware
     change tracking); nothing, if nothing changed (a powered-off VM, a machine started from the boot image);
     or all disks, when there is no usable record of what changed. Without an estimate: "No estimate yet. Run
     one more copy to get one."
4. Check what each machine does to its source (`keep` by default). If you chose `keep`, take the source
   off the network yourself before you start the new VM. Where both can run, because the new VM has another
   address or is on another network, the old machine goes on with its work beside the new one: what one of them
   fetches (a partner's files, mail, messages of a queue) the other never gets, and scheduled jobs run twice.
   For a machine with the agent inside, the Cut over and Plan dialogs name what it works with. Shut it down,
   disconnect it, or stop those programs on it.
5. Read "Checked before starting" on each machine's page: domain controllers, databases, services to
   stop and encrypted disks are decided before the window (below).
6. Restart the Windows servers that wait for a restart, and see to the VMs whose system cannot be asked to
   shut down (below). The pages of the wave and of an application group name both.
7. See to what does not come along: a licence key on USB, a serial line, a special card, a licence that is
   bound to the old machine. The filter **Stays behind** and the pages of the wave and of an application group
   show which machines have such a thing. What to do is on each machine's page, and in
   [after-migration.md](after-migration.md), 13.6 and 13.9. No cutover waits for it.
8. Tell those who let a machine in by its address, when its new VM gets another one or comes to another site:
   a bank, another agency, whoever looks after the firewall on the way. They can take days. For a machine with
   the agent inside, the Cut over and Plan dialogs name the machines that it connects to, with port and program,
   and so does "Checked before starting" once the agent has watched for a day. For a whole wave the report's
   Excel file has them in one sheet to send on, *For the firewall* (8.10). Of a machine that is read through its
   platform hcimig does not know them.
9. Know an account for the console of each new VM: one of the machine's own, with a password. You need it when the
   network of the new VM does not come up: nobody gets in over the network then, and no domain answers. Where nobody
   knows one, because whoever ran the server has left, set it on the source while that runs; the final copy brings it
   along. "Checked before starting" says it of a Linux on which no account has a password, as is usual where all sign
   in with keys. The copy itself needs no password of the machine.
10. Decide which machine keeps its computer name when two of one name come into one network. The servers of
   several sites are often all called `SERVER`. The pages of the machine, of the wave and of an application group
   name them. What to do: [after-migration.md](after-migration.md), 13.12.
11. For SCP: the quota checks run again at the cutover. Run the dry run (section 5.4) the day before.
12. Look at **Short cutover** on each machine (`short_cutover` in `GET /api/machines`): yes or no, and
    why. A "no" means that machine's final copy reads its whole disks: plan its downtime by size, or
    fix the reason first (table below).

#### Domain controllers and database servers

Read "Checked before starting" on each machine's page (API: `guest_roles` of the job; for a VM read
through its platform it is filled after the first copy). A machine found to be a domain controller is
cut over only with its source shut down or off the network before the final copy (`source-after`
`shutdown` or `disconnect` on VMware, Hyper-V, Nutanix and SCP); with the agent in Windows, when its
directory service is among the services to stop for the final copy and the source goes off after it
(`stop_services` with `NTDS`, and `source-after` `shutdown` or `disconnect`; whether it is stopped before
that copy or at its end depends on the network, [after-migration.md](after-migration.md), 13.2); or on a
person's recorded word (`hcimig ctl accept-role <job> domain-controller`); decide which before the window,
because a wave's "plan cutover" lists such a machine as refused with the reason. While such a cutover waits for a person
(an address that answered), the source stays off; a cutover whose source ran again after its final copy
is not let go on from that copy (8.4). A domain controller that is switched off already needs none of
this, because nothing is written there; when somebody starts it before its final copy reads it, the
cutover stops before anything is switched and says so. For SQL Server, Exchange and other databases the line names
the services to stop for the final copy, and for a file server the one that serves its shared folders. A
machine that replicates with others or hands something out (DFS Replication, etcd, a database with a
standby, a DHCP server, a certificate authority) gets a line too: stop that service for the final copy, or
have the source off first (section 13.7 there). Where another server takes over while the machine is off (a cluster,
a shared address, a database with a standby), the Cut over dialog says who, and whether anything is to be done before
(section 13.11 there). A machine that runs virtual machines of its own (Hyper-V,
KVM, VMware, VirtualBox) gets a line that says how many: better move each of them by itself; if they stay
in its copy, shut them down before the cutover, because nothing that hcimig does to the source holds them.
What somebody once started by hand on a machine with an agent would be missing after this restart: its services
are started on the new VM as well, by a ticked line in the same dialog, and the rest is named (13.8). The whole of it, with the usual alternative of building a new domain
controller: [after-migration.md](after-migration.md), section 13.

**Each copy of a Windows VM read through Hyper-V counts inside it as a backup** (the checkpoint is
taken with the guest's backup service): Active Directory notes a backup time at every copy (event
1917), so its warning about a domain controller without a backup stays silent while copies run,
although hcimig asks for a backup of the type copy: keep your own backups going. SQL Server notes a
copy-only backup and truncated no log (seen on the test lab); Exchange is untested. The quiesced final
copy on VMware is untested in this respect. Details: [changes.md](changes.md), sections 3.1 and 3.2. A
Windows agent tells the writers that no backup was made, and Active Directory notes nothing (section
2.3 there).

#### Windows that waits for a restart, and a VM that cannot be asked to shut down

**Windows installs updates, and roles or features that were changed, while it shuts down and starts again.**
A server that was updated and not restarted does that work in its cutover: while the source shuts down before
the final copy, and at the first start of the new VM. That can take an hour or more. hcimig says so
beforehand: "Windows has been waiting for a restart since ...", on the machine's page, in its Cut over and
Plan dialogs, with the names on the page of its wave and of its application group, and in `hcimig ctl job
<job>`, `hcimig ctl cutover <job>` and `hcimig ctl app-group show <group>` (API: `restart_wait_since`).
**Restart the machine before the cutover.** It is a note and no more: no cutover waits for it.

- Windows with the agent: the note goes away by itself some minutes after the restart.
- A Windows VM read through its platform: the new VM looks for it on the copied disks (after the first copy,
  then at most once a day, and after every copy for as long as the note stands). After the restart copy once
  more, and the note goes away. What only Windows Update itself knows of is kept in the memory of the
  running system: an agent sees it, the disks do not show it.

**A VM whose system cannot be asked to shut down.** "Shut it down" asks the system of a VMware VM through
VMware Tools, and that of a Hyper-V VM through its integration services. Where these do not run, the VM's page
and its Cut over dialog say so when "Shut it down" is chosen: start them, or shut the VM down from inside
before the cutover. Otherwise the power of the VMware VM is cut, and the Hyper-V VM is read while it runs.
Nutanix and SCP do not say this beforehand.

#### Machines that are switched off

A VM that is off where it is now is off for a reason: an old accounting server that is kept for its papers,
a spare, a machine that was replaced and never deleted. Started without a word on the new platform, it does
what it did when it was last at work: it sends the mails and files that still wait in it, runs its scheduled
jobs, and answers under a name that another machine may have by now. So hcimig copies it like any other and
leaves its new VM off too.

- **When you add it**, the box "Start the new VM after cutover" is not ticked, and the page says why. For many
  VMs at once and for a list, the page says how many of them are off, with one box that starts them as well.
  `hcimig ctl create`, `batch` and `list apply` do the same; `--start-if-off` starts them all the same.
- **It goes by the machine, not by the day it was added.** Once it is seen running, by its reader when a copy
  begins or in its platform's list of VMs, before its final copy is over, its new VM is started like every
  other, and the record says so. A machine that runs when it is added and is shut down later, for the move for
  example, was at work: its new VM is started.
- **At the cutover** the dialog shows its new VM as left off, with one box to start it. What a person says
  there or in the machine's settings stands.
- **Afterwards** it is "Migrated, left off" (8.7a): finished, with nothing to look at. Start it on the day
  somebody needs it, with **Start the new VM** on its page (`hcimig ctl start-vm <job> --yes`). From then on
  it is checked like a machine that was just cut over.
- **The old machine** is left as it is: hcimig never starts a machine that was off before the cutover, not
  even when you go back (8.8). When somebody starts it while its new VM is off, the machine needs a look: what
  is written on the old one from then on is not on the new one.

To find them: "New VM stays off" above the list of machines (`hcimig ctl machines --left-off`), and a line on
the wave's page.

This holds for a VM that hcimig reads through its platform. Where the platform does not say whether a VM runs,
for a VM of an HCI (it has to be off to be read), for a disk image and for a destination that a person
operates, the box is as for any other machine.

#### Windows with the agent: services to stop for the final copy

**A Windows machine with the agent keeps running during and after its final copy: nothing pauses its
writes.** Its final copy reads one shadow copy set of all volumes, taken with the applications'
writers. A program that has one (SQL Server, Exchange, Active Directory and others) closes its files for that
moment, so its database arrives as its own backup would hold it. The files of any other program arrive as
after a power cut, unless its service is stopped for the final copy (below). What happens after that moment
depends on what you chose for the source:

- **Shut it down, or take it off the network**: where the machine's setting `net_shut` says so
  ([changes.md](changes.md), 2.5), hcimig shuts its network for everything but itself right before the
  shadow copies, and keeps it shut until the machine is off. Users and applications lose their
  connections there, **remote control (RDP) too**, and nobody can store anything the new VM would not
  have. The network opens again by itself when the cutover does not happen. A machine that needs its
  network to run (iSCSI disks, a failover cluster) is not shut, and the record says so (step
  `source.net-shut`). Where the network stays open, what is written from that moment until the machine is
  off is on the old machine only. The steps in the cutover dialog say which of the two it is.
- **Leave it as it is**: what is written after that moment is on the old machine only. On a file server
  that is every file users save from then on, unless its service `LanmanServer` is stopped (below).

For data that is closed as after a clean stop: in the machine's cutover dialog, name the
services to stop for the final copy (**Services to stop for the final copy**: the names
`sc query` shows, for example `MSSQLSERVER, SQLSERVERAGENT`; `hcimig ctl act settings --arg
'{"stop_services":["MSSQLSERVER"]}'` for many). They are stopped on the source right before the final
copy, started again by hcimig if the cutover does not happen, and left stopped after it. Save the
names before the window: the machine's record then says whether the source has services of these
names and which services depend on them and are stopped with them. A comma parts two names; a name can hold
blanks (`Zabbix Agent`), and the one that the Services window displays is understood too.

The field is behind the line **Stop services first**, which names what writes to this machine. The line is open
where services are named already, a database was found, or files can suffer without a stop. The dialog offers the
services that write to this machine, with about how much, whatever product they are; nothing is chosen for you. Below them it names those whose files can arrive as after a power cut unless they are
stopped. A program that writes and is no service (in a person's session, or a scheduled task) is named too: hcimig
cannot stop it, so stop it yourself right before you confirm if it holds data. Not seen: what a program writes
through a file that it has mapped into its memory. An agent from before this offers the services of the
databases that hcimig knows.

**Somebody is signed in.** The agent tells the manager how many people are signed in to its Windows and when
the last of them did something there: a number and a time, no names. The cutover dialog says it for a PC, for
several people, and for somebody at work within the last hour. Ask them to save their work and sign out before
you confirm: what they save after the final copy is not on the new VM. The shutdown at the end of the cutover
shows a notice for 10 seconds and then closes what is still open without saving. A longer notice at that point
would not bring their work to the new VM.

**Somebody has its files open** (since 2026-12-26). People who work with the files of a server from their own
computers are not signed in to it. So the agent in a Windows also counts how many files others have open in its shared
folders and may write to, and from how many computers: two numbers, no names, about once a minute. The cutover dialog
says it in the same note. Have these files closed before you confirm: what is saved after the final copy is not on the
new VM, and a file that is being written to when the source goes off the network can be damaged, above all a database
that each computer opens by itself (dBASE, FoxPro, Access). A file that is only read does not count. A computer may
keep a file open for a while after its program was closed, so look again after a minute. Right before the network of the
source is shut (above), the agent counts once more, and the machine's record says what was open then: should a program
find its data damaged later, that is where to look for the cause. Not known: for a Linux that shares folders with
Samba, and for a VM that is read through its platform.

**You work on the machine that is about to be moved** (since 2026-12-26). A server that is looked after from outside
often has this console open in its own browser. With *Shut it down* or *Take it off the network* that connection ends
during the cutover. The cutover goes on by itself, but you do not see it any more, not even when it waits for your word.
The dialog says so, also for a group, a wave or a selection with that machine in it: open the page on another computer or
a phone before you confirm. `hcimig ctl cutover` says it as well. The manager knows it by the address from which the page
is opened. Behind a proxy or the address translation of a site it does not know it, and says nothing. If you come in
through a remote support program, its number may be another one on the new VM: have a second way in, such as the
platform's own console of the new VM.

**Its users can go back to earlier versions of their files** (since 2026-12-26). A Windows can keep earlier states of its
folders for its users ("Previous Versions" of a file; Windows calls the function Shadow Copies of Shared Folders). A copy
that the agent reads does not bring them along: the new VM begins without any, and makes new ones by the same schedule.
The agent counts them at every ordinary copy. Where there are some, the cutover dialog says how many and how far back they
go, and the report says it once more beside the old machine: keep that machine for as long as somebody may ask for
such a version, and fetch what is still needed before you delete it. System Restore's points do not count, nor do the
shadow copies of a backup program. Of a VM that is read through its platform nothing is said. Its disks are copied with
everything on them: look at the tab *Previous Versions* of a folder on the new VM before you delete the old one.

#### Linux with the agent: services to stop for the final copy

A pause of the writes gives a database the state of a power cut. For data that was closed, name its
services in the cutover dialog (**Services to stop for the final copy**), as `systemctl` shows them,
for example `postgresql@14-main, tomcat`. The field and the pause are behind the line **Pause or stop
something first**, which names what writes to this machine; it is open where something of it is chosen or a
database was found. The dialog offers the services that write to this machine's
disks, with about how much, whatever product they are; nothing is chosen for you. hcimig brings over
the rest first, and the final copy begins while the services run. They are stopped when little of it is
left to read, and what they write out at their end is copied too, so they are down for that end and for
the start of the new VM, not for the whole final copy. (Where the writes to one of the machine's disks
are not recorded, they are stopped before the final copy reads; the step `source.open` says so.) hcimig
starts them again if the cutover does not happen (also when its own agent or the machine was restarted in
between), and leaves them stopped after it. Do not stop them yourself before you confirm: they would be
down for the whole copy before the final one. What is stopped with a service, and what is refused:
[changes.md](changes.md), section 1.5. An agent from before this setting is asked to be updated first.

#### Encrypted disks (BitLocker) and the new VM's TPM

hcimig never asks you to decrypt a source first. What happens depends on the route the machine is
read on, and "Checked before starting" says it for each disk:

- **Read through its platform (VMware, Hyper-V, Nutanix, SCP, HCI) or by the boot image**: a BitLocker
  volume is copied as it is, still encrypted. When it is the Windows system volume, nothing can be
  adapted at the cutover (no VirtIO driver, no guest tools, the disk stays on IDE), and **Windows asks for
  the recovery key at its first start on HCI: that is expected**. Have the recovery key at hand for the
  night. To start without the prompt, suspend BitLocker on the source before the final copy and resume
  it on the new VM afterwards, with the commands the pre-check gives:
  `Suspend-BitLocker -MountPoint C: -RebootCount 0` for the system volume, plain
  `Suspend-BitLocker -MountPoint D:` for a data volume (Windows refuses `-RebootCount` there), then
  `Resume-BitLocker -MountPoint C:` (and each data volume) on the new VM. A volume whose key a TPM kept
  needs the new VM's TPM for that. When the line comes: a reader through the platform finds encryption
  when a copy opens the disks, so the pre-check says it at the first copy, not when the machine is
  added.
- **Read by the agent inside Windows**: Windows hands the agent the volumes decrypted. The copy on HCI is
  not encrypted and Windows is adapted as usual; at the end of the cutover the record, the report and
  the machine's Clean up say to turn BitLocker on again on the new VM.

**The virtual TPM.** The new VM gets a TPM 2.0 of its own when the source has one; the machine's
setting "TPM 2.0 on the new VM" (as the source, on, off) can say otherwise, until the new VM is made
(`tpm` in `ctl act settings`). It is a new, empty TPM: keys the source's TPM holds do not move. The
whole of it, per route and per system volume or data volume, with what was seen on the test lab:
[after-migration.md](after-migration.md), section 11.

#### What keeps a cutover short, by kind of source

A cutover is the final copy, adapting the guest
and switching the new VM to its own disk. Only the final copy can grow with the size of the disks,
and only when the source cannot say what was written since the last copy. "Not proven" means built
and tested against fakes, not yet run on a real system of that kind.

On VMware, Hyper-V, SCP and Nutanix the snapshot of the final copy (on Hyper-V: its checkpoint) is removed from
the source meanwhile, which takes some platforms minutes. The new VM does not wait for it, unless the source is to be shut down or taken off its network
only after the copy (`shutdown_order=after`). If it cannot be removed, the machine's page says so.

| Source | What makes its cutover short | What breaks it (the next copy then compares everything, once) | Proven |
|---|---|---|---|
| VMware VM, powered off | Nothing was written: 256 check blocks per disk | The VM was started in between | yes (67 s cutover) |
| VMware VM, running | Changed-block tracking (turned on by the first copy) | Tracking switched off in Settings; tracking reset by others. After a disk was resized or the VM was set back to a snapshot every copy compares everything, until the tracking is reset; so does a VM that already has a snapshot (section 2.2) | yes (test lab: ESXi 6.5 through vCenter 6.7; two running VMs, each compared whole before its cutover, nothing missed) |
| Hyper-V VM | Resilient change tracking: a reference point kept after each copy (two per job, a third only while neither of the two has a change tracking id for every disk, and one more while a copy that was paused, stopped or broken off part way waits to go on; removed when the job is deleted or moved; listed in the host check, section 9.4). Which id belongs to which disk is asked when Hyper-V has merged the checkpoint's file; when that takes longer than the copy waits (30 minutes), or another product's checkpoint lies on top, the next copy asks it. A disk without an id in the last copy's point is asked about from an earlier good copy's point: a little is read again, nothing is missed. Not when the VM had a checkpoint at the last copy that is newer than that earlier point: it may have been set back to it since, and the disk is compared whole | Configuration version below 8.0 (upgrade it); checkpoints turned off (perhaps on purpose: the maker of some software asks for that. Such a VM is copied only while it is shut down); the reference point removed by others (the copy asks Hyper-V first and says so); the host's record of reference points lost; a disk resized; a disk's file moved to another place | yes (test lab: one Windows Server 2022 host; Linux guests, and two running Windows Server 2022 guests under steady writes, each compared whole before its cutover, nothing missed). A disk whose id Hyper-V does not accept (seen on a `.vhd` file) is compared whole |
| Nutanix AHV VM | The machine's setting "Track changes with a protection domain" (Automatic by default: a protection domain holding only this VM is added on the cluster for a VM in none; "Also use the VM's existing protection domain" adds hcimig's local snapshots to the domain a VM is already in, of this VM alone where the cluster takes that; Off: none): changed regions between the protection-domain snapshot kept from the last good copy and the new one (at most two per job, so a failed or retried copy still asks Prism; removed after the cutover and when the job is deleted or moved). Off, or a VM already in a domain under Automatic: every copy compares the whole disks | Setting Off; a connection that is read encrypted only (2.6); the VM in another protection domain (Automatic), or in a Metro Availability, synchronous or inactive one; a kept snapshot deleted or expired (7 days); a disk resized; a VM that the cluster cannot snapshot in a domain (a virtual TPM before AOS 7.3, a passed-through card, a container that keeps one copy of the data): the machine's notes give the cluster's own words; Prism not answering for two minutes. When it answers for a part of the disk only, the rest of the disk is compared, not all of it | on one cluster (AOS 7.3, a whole migration of a VM with one disk). The existing-domain case has not run |
| Agent inside a running Linux (managed) | The kernel's block trace since the last copy | A restart of the agent or the machine; lost trace events; a kernel without the trace; on a kernel before 3.10 a CPU that is switched on (one that is switched off ends the record until the agent starts again). Of one disk: another disk or RAID set under its name; on a node of a cluster, an ext4 or XFS file system on it that was mounted again (another node can have written to it before); a program that writes to it with SCSI or NVMe commands of its own (`sg_write_same`, `sg_dd oflag=sgio`, a virtual machine that was given the disk). Those are noticed up to kernel 4.10; from 4.11 on only where one moves 64 KiB or more, and before 5.17 not where they are sent through `/dev/sgN` | run on the test lab on Rocky Linux 9.6 (kernel 5.14; compared whole, nothing missed) and Ubuntu 24.04 (kernel 6.8), and at a site (compared whole, nothing missed); on other kernels only in tests. Trusted by default since 2026-12-21: no compare before the cutover; set the machine's change record to "checked" to have it. On a kernel before 3.10 (Red Hat 6, SLES 11) it works in another way, which has only run in an emulator: there it is off until you switch it on (below, "A record that is not proven is checked") |
| Agent inside a running Windows (managed) | The disk I/O event trace (ETW), checked by a self-test at the agent's start. On a disk that says it can copy files by itself (ODX: a storage array, a disk under Hyper-V), which no trace shows, the files whose entry in the file table changed are read as well | A failed self-test; lost events; a restart of the agent or the machine; write counters that disagree with the trace. Of one disk: another disk under its number. Of one volume: it was offline, or with another node of a cluster | run on the test lab on Windows Server 2022 (two migrations under load, nothing missed) and once on Windows 7 SP1; not yet compared whole on other Windows versions. Trusted by default since 2026-12-23: no compare before the cutover; set the machine's change record to "checked" to have it |
| Machine started from the hcimig image | The kernel's write counters did not move: 256 check blocks per disk | Anything written to the disks while it ran | yes (test lab: CentOS 3.9, 4.8 and 5.4 machines; every compare of the whole disks after an "unchanged" copy found nothing) |

When a copy could not use the tracking, its log says why (step `source.changed-areas`), and the
machine's Short cutover turns to "no" until a copy that can use it again.

**A disk that the nodes of a cluster share** can be with another node between two copies, which writes to it.
An agent sees that when the disk is back and in use here, and compares it whole. When the cluster is stopped
for the cutover, a Linux shows it no longer: after such a move make one more copy before you stop it. A
Windows then no longer shows the volumes of the disk, and the final copy compares them whole.

**A disk that its storage changes underneath the running machine** (a LUN set back to a snapshot on the
array, or filled anew from a clone, as test databases are) is in no record: the machine wrote none of it.
The 256 check blocks of each disk find a large change, and the disk is then compared whole; a small one they
can miss. After such a step choose *Compare every block* for the machine (under **More**) before its cutover.

**Many small writes** (a database): where the record names only a little of a block of 1 MiB, only the
written places are read and sent, in the final copy too. The step `source.changed-areas` says how much is
read for what was written. The new VM needs a boot image from 2026-12-24 or later for it; one that runs an
older image gets whole blocks.

**Several disks**: a copy can read up to four disks of a machine at once. It takes at least as long as the
largest of them.

- *The final copy*, where the agent reads the disks itself (on the source, or on a Hyper-V host) and goes by
  the record of writes, has up to four disks open from the start. Together they are read no more at once than
  one disk is, so the source's storage has no more to do.
- *Every other copy, and disks that are compared whole*: the copy finds out how many disks pay. It begins with
  the boot disk. Then it reads one more for some seconds, the largest that is left, and compares what comes
  with it and without it. The disk stays when clearly more came both times and the machine's own programs did
  not wait noticeably longer because of it. Otherwise it goes on later, and the next try
  comes after a minute, then after longer and longer pauses. So disks that have a limit each (Sangfor SCP
  holds a disk to 100 MB/s), or storage of their own, are read at once. Where one disk fills the network, or
  all of them lie on the same spinning disks, they are copied one after another. The machine's log says when
  the number changes, with both speeds, and how long the programs' reads took where these were the reason.
- *What the machine's programs write* counts too, to whichever of its disks: several disks at once may not hold
  it up clearly more than one of them does. The copy looks at that within seconds, and again and again after
  that; for each look it stands still for a moment. When the writes suffer, the disk that came last goes back,
  or all but one do, and more are tried again after ten minutes at the earliest. The machine's log says so
  ("reading 2 disks at once holds up this machine's writes").
- *What was written to the disks*: for the final copy of a VM that is read through its platform, the platform is
  asked about up to four disks at the same time (since 2026-12-27). The cutover waits for these answers, and on
  some platforms each takes seconds.
- *Always one after another*: the disks of a VMware or Nutanix VM, disk image files, and every copy onto a new
  VM that runs a boot image from before 2026-12-26 (for the final copy: from before 2026-12-24).

Each disk that is read at once counts at the manager's limits like a copy of its own (2.2).

**A copy that left no record** for the next one (for Hyper-V: its change ids were lost because a merge on
the host took too long, or another product's checkpoint was in the way) makes that next copy compare the
whole disks. A cutover asked for then makes this copy first, while the source keeps running, and the final
copy after it is short again. When that copy leaves no record either, the final copy would compare the
whole disks with the source paused or shut down, for hours on a large machine. It does not start by itself
if that was not known when the cutover was ordered or planned: the page says why and how long it would
take, and nothing was done to the source. *Cut over* then goes ahead that way at once; or run another copy
later and look whether Short cutover is back at "yes". A planned cutover for which this is already clear
is said in the machine's record before its time (step `source.no-record`). An application group does the
same before any of its sources goes off.

The same holds for **a VM that was off at its last copy and was started since**: nothing records what it
writes until the next copy has begun. A cutover asked for before that copy compares its disks first, while
it runs. While it is still off, the final copy has nothing to read.

**VMware's change tracking does not answer.** VMware can give change ids and still refuse every
question about them (`FileFault`). Each copy tests this. The machine's page and the cutover dialog
then say so, with the expected time: every copy compares the whole disk, the final one too. **Reset
change tracking** (or `hcimig ctl reset-tracking <job>`) switches the tracking off and on again on the
running source VM and starts a copy that compares everything. The next backup that uses the tracking
reads the whole disk once. When the page still says it after that copy, plan the cutover for a full
compare, or shut the source down first. Run on the lab on a VM that was on (ESXi 6.5, 2026-12-25).

**VMware's change tracking is not trusted for a VM.** VMware had defects after which the tracking
answers and leaves writes out, without an error. hcimig does not ask it then, also not for the unused
areas that the setting "Do not read disk areas that VMware lists as unused" leaves out: every copy compares the
whole disk, the final one too, until the tracking was started anew. The page and the cutover dialog say
which of these happened, with the button **Reset change tracking**:

- A disk was resized since the last copy.
- The VM was set back to a snapshot since the last copy. vCenter's events tell it. For an ESXi host
  without vCenter, and when the last copy is older than the events vCenter keeps (30 days as a rule), only
  a change number that went back does. Reset the tracking after you set such a source back
  (`hcimig ctl reset-tracking <job>`). **Compare every block** makes that one copy right and the tracking
  no better.
- The tracking was switched on while the VM had a snapshot of somebody else. Delete that snapshot, then reset
  the tracking.
- The VM's host runs ESXi 6.0 before build 3247720 (patch ESXi600-201511001). There the tracking breaks
  at the removal of any snapshot, so hcimig does not switch it on and does not reset it. Update the host,
  or move the VM to a newer one, then reset the tracking.

hcimig keeps this with the source, not with one copy: it holds after a cutover that was taken back, after
the new VM was started again, after a copy that was stopped, when disks are added or removed, and for the
source's next migration. A machine that is removed from hcimig together with its source and added again
starts without it: reset the tracking first.

Most releases of ESXi have none of these defects any more. hcimig goes by the event, not by a list of
releases, so one reset is the price of a resized disk. Tested on fakes only.

#### A record that is not proven is checked

A record that says too little means blocks that are
never copied: a new VM that boots and is silently different. So each kind of source has a mode
(`change_record` in `POST /api/options`; a machine can override it with the action
`change-record`):

- **Checked** (the default for every record marked "no" above). Copies use the record and also
  compare a random sample of blocks outside what it reported, at fresh places every copy (about
  0.1 % of the disk, at most about a minute of reading). Before the cutover, hcimig first compares
  the whole disk while the machine keeps running. The cutover dialog says so: "Compare all disks,
  about 20 min. The machine keeps running. Final copy and switch to the new VM: about 3 min of
  downtime. This kind of source's record of what changed is not proven yet". For a planned cutover, or a
  wave's "plan the cutover for all" or an application group's time, that compare starts by itself so that
  it ends 15 minutes before the planned time. The plan dialog says when it cannot end by the time you
  choose. The time is that of the last such copy, or longer when the copies that run now from the same host,
  to the same datastore or over the same link are slower. Compares on one host run one after the other,
  and the plan lists the machines whose compare cannot end in time. After the compare, the final copy relies on the record only for
  the minutes since.
- **Trusted** (the default for a proven record): the record is used, with the fixed check blocks
  only, and up to 16 of the blocks of which only the written places were copied (in every mode but Off).
- **Off**: every copy compares everything, as if the source had no record. This is the default for a
  running Linux with a kernel before 3.10, such as Red Hat 6 and SLES 11, because its record has not run on
  a real machine yet. There the agent does not record anything while this is Off. A final copy is then of
  one moment only when the machine's writes are paused for all of it, so a cutover asks you first (12.4).

In the final copy of a VM that is off and is read through its platform, its users wait for these test blocks.
When the copy before it went by the same record, tested it in full and ended less than an hour ago, the final
copy compares only as many as the source delivered in 2 seconds then, at least 16 on each disk. Its log says
how many.

To have the writes of machines with a kernel before 3.10 recorded, choose Checked for "Linux agent, kernel
before 3.10" in *Settings → Copying and cutover → What later copies read*. For one machine only, do it on the
machine's page, in *Settings → Change settings → Record of what changed*. That holds from the next copy on:
the one after it and the cutover read only what was written, and the cutover no longer asks you first. When
you choose Off again, the record ends at once, or after the copy that runs. Two things to know:

- It needs a kernel such as those of Red Hat 6.7 to 6.10 or SLES 11 SP2 to SP4. With another one every copy goes
  on comparing whole disks, and its log says why. SLES 11 before SP2 has no such events in its kernel. The
  kernels of Red Hat 6.0 to 6.6 have them, but can damage their own memory when a CPU is switched off while
  writes are recorded, so hcimig does not record there. To have the record on such a machine, update its
  kernel and restart it first.
- When a CPU of the machine is switched off (`echo 0 > /sys/devices/system/cpu/cpu1/online`), the record ends
  until the agent starts again.

If a sampled block or the compare finds a difference the record did not report, the copy repairs it
and the machine's record is distrusted for good: every later copy compares everything. The machine
page and Today say that the record of what changed missed N blocks, and once a copy has sent them, that too. If this happened in the compare just before a cutover, the cutover does not start:
choose Cut over again to go ahead with a final copy that compares everything. The diagnostics
bundle has every such case in `records.json` (kind, platform version, offsets, what the record
said). `/api/summary` counts them per kind. Please send the bundle: it is how a record gets proven or
fixed.

Blocks of zeros are treated otherwise on Hyper-V. Its record was seen to leave out blocks of a Windows page file
that read as zeros on the source; why is not known. When a sampled block of a Hyper-V VM differs and reads as
zeros, all of it, that copy compares the whole disk, as above. If every block that the record left out reads as
zeros, they are sent, and the machine's record says "the source's change record left out 17 block(s) that read as zeros on the
source (17 on disk 0)" (step `source.unnamed-zeros`). Nothing is distrusted then: the next copy goes by the
record again. A final copy that meets such a block takes as long as a compare of the whole disk. If one block
holds anything else, the record is distrusted for good. On the other kinds of source a missed block is a missed
block; the line says how many of them read as zeros.

### 8.4 During the window

In short: planned cutovers start by themselves; a cutover that cannot finish safely stops **before its
new VM is started** and waits for you, in Problems. The reasons it waits are below, each with its
ways on; giving the cutover up puts the source back as it was.

- Planned cutovers start by themselves (section 6). To start by hand:
  `hcimig ctl cutover <job> --yes`, or for a wave `POST /api/waves/w-finance/plan-cutover`.
- Watch the **Problems** group. Each problem says its cause and the actions that fix it.
- `hcimig ctl wait <job> --state done` returns only after the SCP hand-over ended.
- In a wave, or with several machines chosen, each machine that waits does so on its own and counts as
  needing you on Today ("Your turn"); the others go on.

#### The source is still shutting down

A VM on VMware, Hyper-V, Nutanix or SCP that is to be shut down goes off **before** its final copy, which
begins when it is off. As a rule that takes a minute or two. A Windows that installs updates while it shuts
down, or a database that writes out what it holds, can take an hour. A copy made meanwhile, or a cut of the
power, would leave the new VM with half of that work. So hcimig waits:

- For the first ten minutes it only waits. After that it goes by what the platform showed of the VM in the
  last five minutes: where the processors were busy or the disks were written to, the system still works, and
  hcimig waits until it is off.
- A system that does nothing any more hangs. On VMware and Nutanix its power is cut then. On Hyper-V and SCP
  hcimig never does that by itself: the final copy reads the VM while it runs, and after it the new VM waits
  until the source is off (the next part).
- The machine's page has the minutes: "The source was told to shut down 34 min ago and is still on. Its
  system still works, so hcimig waits until it is off." So has `hcimig ctl job <job>` (API:
  `source_shutting`). After an hour a notification says it too (`source.shutting-down`, once for each wait).
- **Switch it off now** on the machine's page (`hcimig ctl cut-power <job> --yes`, `POST
  /api/jobs/<id>/cut-power`) cuts its power at once. What its system has not finished is lost: a Windows that
  is installing updates may not start again, and the new VM is made of the same disks.
- **The time of the cutover ends the wait.** The final copy of a planned cutover does not begin more than one
  hour after the planned time, that of an application group not more than 3 hours after its cutover was
  started, and neither begins after the end of the wave's window. When the source is still shutting down then,
  the cutover did not happen: the source is left to finish, and started again as soon as it is off. A cutover
  that you started by hand outside a window waits for as long as the system works. **Cancel this cutover** ends it,
  and the source is started again in the same way.

The record says how the source went off: "the source is off: its system ended by itself, 32 min after it was
told to shut down", or "the source is off: its power was cut after 11 min, because its system did not end by
itself". A new VM whose source lost its power starts as after a power cut: check its databases and services.
The migration report says it too, and has this look among what is still open until somebody marks it as done
(8.13).

#### The source is not confirmed off

With "Shut the source down" or "Take it off the network", the new VM is started when the source is off.
hcimig knows that from any one of these:

- the source's platform says so, or the agent does just before its machine goes off;
- the source's address stops answering: a port that answered this manager before the cutover (SSH, RDP,
  SMB, ...) is asked again until it is silent;
- the two networks do not meet: before the switch nobody answered for the source's addresses on the new
  VM's network while the source was still on its own, or the new VM goes to a tenant's subnet that does
  not contain them (a machine that moves to another VLAN). **Nothing is held back then**: the new VM
  starts after the time a machine usually takes to go off. When the source did not confirm it, a line in
  the record and a row of the check after the cutover say so.

A machine that says that it goes off and still answers gets up to five minutes for it. Otherwise the
cutover stops at its last step: the copy is complete, the new VM boots from its own disk, and it is **not
started**. That happens when the source's platform says that the order failed or says nothing within 90 s,
when an agent never fetched the order (the order is then taken back, so that it is not carried out hours
later), when an agent said nothing and its machine still answers, and when an agent told to disconnect
said nothing. The machine is in Problems, and its page says what was seen of the source and when. It is
no lock. Ways on:

- do nothing: the manager asks the source's address every 2.5 minutes and its platform about once a
  minute, and the new VM starts by itself when the source is off (an address counts as gone after five
  silent minutes, so that a restart is not taken for it). Only when the source worked on for more than 30
  minutes after the final copy does it wait for you: what was written in that time is not on the new VM;
- **Tell the source again** (`hcimig ctl start-held <job> tell-again`, `POST /api/jobs/<id>/source-off`),
  where the source can still be told: the order is given again, its word awaited, the new VM started;
- **Start without the network** (`hcimig ctl start-held <job> cards-off --yes`; Sangfor HCI,
  also through SCP): the new system comes up now and reaches nobody. Its cards are connected by
  themselves when the source is off, or on your word with **Connect the network** (`start-held <job>
  connect --yes`, `POST /api/jobs/<id>/connect-cards`). A service that needs the network while the system
  starts (one under a domain account, a mounted share) may have to be started again. Not offered for a
  domain controller, nor where a hook decides about the start;
- check the source yourself, shut it down or disconnect it by hand, then **Start the new VM**
  (`hcimig ctl start-held <job> anyway --yes`, `POST /api/jobs/<id>/boot`). The record says that a person
  chose to start, and the check after the cutover keeps a row until the source is known to be off;
- **Give up this cutover** (`hcimig ctl stop <job>`): the new VM is restarted from the hcimig image, ready
  for the next copy, and the source is brought back if this cutover took it off.

#### The copied system may not start on the new VM

The adaptation ends with one line about the new VM's first start: `RESULT starts=yes`, `ide` (it starts,
with its disk on IDE), `no` or `unknown`, with the reason. `no`: the kernel the system starts by default
has no driver for the new VM's disk and its ramdisk could not be made again, a volume group it needs is
not found, or a registry file of a Windows is damaged: in the copy (it was read while Windows ran and is not
of one moment), or by an error of the new VM's disk while it was written (cut over again), or the programs of a Linux do not run on the CPU model the new VM has. `unknown`: `/etc/fstab` names a disk by a name of the old machine and which disk that is cannot
be told, the root file system could not be opened (it is damaged, or of a kind the boot image
does not know), no ramdisk was found for the kernel it starts and what is built into that kernel could not
be told, or no Linux or Windows was found on the disks. The cutover then stops before anything is
switched: **the new VM is not switched to its own disk and not started, and nothing is done to the
source**. The machine is in Problems and its page names the reason.

A system that would start but miss disks waits in the same way: no VirtIO disk driver was found in what it
starts from, so the new VM's disks are IDE disks, and the machine has more of them than IDE shows a system
(three on HCI). Ways on:

- fix the reason on the source, then **Cut over again**: the next copy sends only what changed. For a
  damaged file system that is a file system check on the source; for a ramdisk that could not be made,
  mostly free space in `/boot`; for missing disks, a ramdisk or kernel with the VirtIO disk driver, or
  fewer disks in this migration;
- for a CPU model that is too old, nothing is wrong with the source: shut the **new VM** down on the
  platform, give it a newer CPU model (HCI: vCPU type; the reason names which), start it again and
  **Cut over again**. Nothing in the copied system was adapted, so do not start it anyway. This is known
  before the cutover: after the first copy the new VM runs one small program of the copied system, and
  the check before starting has a line when it does not run;
- **Start anyway** (`hcimig ctl start-held <job> anyway --yes`, `POST /api/jobs/<id>/boot`): your word,
  recorded. For a system hcimig does not know (an appliance) this is the usual answer, because
  hcimig cannot tell whether it starts. The check after the cutover then says "needs a look" until
  something reports that the new system is up. When you know beforehand, move the machine with "Leave the
  system as it is" (`adapt=off`): it is then not judged and does not wait;
- **Give up this cutover**, where the source was taken off before the final copy: it is brought back.

A volume under BitLocker or LUKS does not wait here: it is copied as it is and starts with its own
password or recovery key. A system that the source's platform names as one hcimig cannot adapt (FreeBSD,
pfSense, Solaris) does not wait either: the check before starting and the cutover's dialog have said it.
A router or a firewall often knows its ports by the MAC address, so for such a system the dialog has the button
**Keep the same MAC addresses** ([after-migration.md](after-migration.md), section 6).

#### The source's IP address is in use on the new VM's network

At the end of the final copy, before anything is switched, the boot image in the new VM asks on the new
VM's own network cards whether the source's IPv4 addresses answer (a few ARP probes that set no address
and change nothing). Nobody answers: one line in the record, and the cutover goes on. Somebody answers:
**the new VM is not switched to its own disk and not started**, nothing is done to the source, and the
machine is in Problems ("The new VM waits: the source's IP address is in use"). Its page names the address and
the MAC address that answered, and says whether that is the source itself or another machine. Of a source that is
read through its platform hcimig knows only the network cards. A bridge that its system has on a card can answer with a
MAC address of its own, so the page then says that it is no card of the source, and names both: another machine, or a
bridge inside the source. `ip link` in the source shows it.

A card that gets another address on the new VM (5.7) is asked for that one, not for the source's. An address that a
Linux with an agent has in a VLAN of its own (`eth0.20`) is asked for in that VLAN. Of a Linux without an agent hcimig does
not know which address is in which VLAN: it asks without a VLAN number, and the record says so.

Three answers stop nothing, and the record says why: an address the source had from DHCP, when the new
VM is given another one there (below); for a machine started from the hcimig image, the address that
image holds (what is looked for then are the addresses set in the copied system); and, for a new VM in an
SCP tenant, an address outside the tenant's subnets (the look is made on the network the copy runs on,
not on the tenant's subnet).

**An address from DHCP.** The new VM's card has a MAC address of its own, so that the DHCP server gives it
another address, and the source can go on running beside it. That is so for every card of a Windows that
has no fixed address. A Linux can also send the server an identifier in place of the MAC address, and that is copied
with the system:

| How the copied Linux asks DHCP | What the server sees | The source's address still answers |
|---|---|---|
| NetworkManager, Red Hat's `ifcfg` files, Debian's `interfaces`, SUSE before wicked, as they are installed | the card's MAC address | the new VM starts |
| systemd-networkd, also through netplan (Ubuntu) | an identifier made of the machine-id and of the place of the card | the new VM starts, and the record says that it can be given the same address. If the new VM then reports that address, the check after the cutover asks you to look |
| the same, and the card of the new VM has the source's name (`ens18` on both) | the same identifier | the cutover waits |
| an identifier set in its files (`DHCP_CLIENT_ID`, `dhcp-client-id`, `client`, `send dhcp-client-identifier`, `DHCLIENT_CLIENT_ID`), or the one wicked (SUSE) keeps | the same identifier | the cutover waits |

To let such a machine run beside its source, set in the copied system that it sends the MAC address:
`dhcp-identifier: mac` in netplan, `ClientIdentifier=mac` under `[DHCPv4]` in a `.network` file,
`dhcp-client-id=mac` in NetworkManager. Start the new VM with its cards disconnected for that (below), or
set it on the source before the final copy.

A machine with one fixed address and one from DHCP waits for the fixed one only. The cutover also waits when
the settings do not say where an address came from: the card has a second address,
the address is on a bond, a bridge or a VLAN, or a script sets it. With "Keep the same MAC addresses" the DHCP server
gives the new VM the source's address, so it always waits.

What reaches the machine by its address does not find a new VM that got another one. So hcimig says before the
cutover when that can happen: on the machine's page, in the Cut over and Plan dialogs, and for a wave or an
application group in one line with the names. The button **Keep the same MAC addresses** there prevents it, for a
wave for all of them at once: the DHCP server then knows the new VM by the old address. It is said when the agent on
the machine sees that its address comes from DHCP, and other machines were connected to it in the last week or it has
a database or shared folders; not when SCP gives the new VM its address, and not when the new VM is in another
network already. Of a VM that is read through its platform, and of a Linux whose DHCP client notes no lease time
with the address (busybox, Red Hat Enterprise Linux 6 and older), it is not known. The other way is a reservation
in the DHCP server for the new VM's MAC address.

This is what happens with the default choice "Leave it as it is" when the source and the new VM are on
the same network: the cutover ends waiting for you instead of starting a second machine with the same
address. With "Shut the source down" or "Take it off the network" the source's own answer is expected
and nothing waits because of it; an answer from another machine waits all the same. Ways on:

- take the machine that answers off the network (shut the source down, disable its cards), then **Look
  again and start** (`hcimig ctl start-held <job> look`, `POST /api/jobs/<id>/boot?arg=look`): the new VM
  asks again and the cutover goes on by itself when nobody answers;
- **Start anyway** (`hcimig ctl start-held <job> anyway --yes`): your word, recorded, for an address that
  is meant to answer;
- **Start without the network** (`hcimig ctl start-held <job> cards-off --yes`; Sangfor HCI,
  not for a VM handed to SCP): the new VM starts with every card disconnected. Once the machine that
  answers is off the network, choose **Connect the network** (`start-held <job> connect --yes`);
- **Cut over again**: a new final copy, which looks anew. Use it when the source kept running for long:
  the new VM holds the source as it was at the end of the final copy, and the page says how long ago.

What the look cannot see, and then says so in the record without stopping anything: IPv6 addresses; a
new VM whose card has no link; a new VM running an older boot image without the look; a source read
through its platform whose Linux gets its address from DHCP (only fixed addresses can be read from the
copied system; a Windows also gives the DHCP address of a lease that has not run out); a machine that
answers only on another network segment (an isolated or different destination network: nobody answers,
the VM starts). The record line of a look that found nobody names the network it looked on ("nobody
answered there" on the new VM's network, by name), and says when the source was still on its own
network and did not answer either: then the source's own network was not visible to the look (a
Hyper-V internal switch, for one), and the look says only that no machine on the new VM's network holds
the address. The check after the cutover looks at the address the new system reports; for a source
read through its platform, which reports none, or started from the hcimig image, at the first address
set in the copied system's own settings.

**The same look long before the cutover.** The new VM waits on its network in the boot image from its creation on. So
it looks there for the addresses that it is to get when a copy has ended, every six hours after that, and once more
before a planned cutover. Another machine that has one of them is named on the machine's page, in the list (filter
"Address in use"), in its wave, in the report before a cutover and in the Cut over dialog. A cutover then waits before
its first step, and the source goes on working: the new VM looks every five minutes, and the cutover starts by itself
when the address is free, within an hour of the time it was ordered or planned for. To go on without waiting, tick "Do
not wait" in the dialog, or `hcimig ctl accept-address web01 yes`. Not looked for this way: an address from DHCP, one
that two servers share, and those of a source that is read through its platform, which does not say whether an address
is fixed. The look at the end of the final copy covers the last ones.

A network device that answers for every address (proxy ARP) makes every cutover wait: set
`address_check=warn` for those machines (`--address-check warn`), or switch "Look for the source's
address before starting a new VM" off in Settings.

**An address that two servers share.** A failover cluster, keepalived or Network Load Balancing has an address that
goes from one server to the other. While the source is off, the other server has it. That is no conflict: the new VM
starts, and the record says who has the address. It waits when the other server has taken over the source's data as well
and no cluster software settles which of the two is in charge: "The new VM waits: another server has taken over". The page
then gives two ways on ([after-migration.md](after-migration.md), section 13.11).

#### The platform does not start the new VM

The copy is complete, the new VM boots from its own disk, the source is off as chosen, and the destination
refuses the start (no memory left on any node, a licence that ran out) or does not answer. hcimig asks four
times within about a minute. Then the cutover waits, the source stays as it is, and the machine is in
Problems with the platform's own words. Ways on:

- fix the reason on the platform, then **Start the new VM** (`hcimig ctl start-held <job> anyway --yes`,
  `POST /api/jobs/<id>/boot`). A new VM that somebody started on the platform meanwhile is found running:
  the cutover is then finished, and nothing is switched off or started twice;
- **Give up this cutover** (`hcimig ctl stop <job>`): the source is brought back if this cutover took it
  off, and the new VM is restarted from the hcimig image. The machine can then be cut over again. The
  platform is asked first: a new VM that it did start after all ends the cutover instead. When it does not
  answer, look there yourself; if the new VM is off, give up once more.

#### While a cutover waits, the source stays off

A source that hcimig shut down or disconnected before the final copy (a VMware, Hyper-V, Nutanix or SCP VM)
**stays off (or off the network) while the machine waits**, for as long as it waits: a source started
again while the new VM waits would write what the new VM never gets (seen on the test lab: a domain
controller wrote directory objects in between). It is started or connected again only when you give the
cutover up (below). If an older manager put the source back itself, letting the cutover go on makes a
new final copy first, with the source off again; for a domain controller it is refused: cut over again.
A source that goes off only after the final copy (`shutdown_order=after`) stays off in the same way
while its new VM waits for its before-start hook or for a platform that did not start it.

**A source started outside hcimig while the cutover waits.** The manager asks the source's reader what
the platform says now (VMware: power state and boot time; Hyper-V: state and uptime; SCP: power state;
for a source taken off the network: which cards are connected) about once a minute while the cutover
waits, and again before any release goes on (*Look again and start*, the look finding nobody, *start
anyway*, a hook's release). When the final copy took longer than a minute it also asks right before the
new VM starts: somebody may have started the source while that copy ran. A source seen running is written
into the machine's record at once, as a
warning with the time it started ("the source was started, not by hcimig (since about 09:52 UTC) …"),
and into its application group's hold. Then:

- a domain controller is refused, also on your word: give the cutover up (below) and cut over again;
- another machine is **not** shut down again by hcimig (somebody started it, perhaps on purpose) and the
  cutover keeps waiting. The machine's page says what the new VM misses. Give the cutover up and cut over
  again: a new final copy brings that over, with the source shut down first. Or shut the source down
  yourself and then choose *start anyway*: the new VM starts from the old copy, and the record says that
  what the source wrote while it ran is not on it. *Start anyway* is refused while the source still runs:
  hcimig never starts the new VM beside it;
- the reader does not answer within 20 s, cannot ask its platform, or is older than the manager and
  cannot be asked: "could not be confirmed". The manager's own release (the look finding nobody) does
  not go on; *start anyway* does, recorded as your word. Update the readers (the Hyper-V host service,
  the VMware collector or reader, the SCP reader) before a cutover with the source off first.

The record's line "the source is off" says only what is known: "its platform said so at 09:55" after a
look; on the straight way, where the cutover goes on at once after the final copy, that it goes on at
once. What no platform tells: a source that was started and shut down again while the cutover waited is
off when asked.

#### When a held cutover is given up

*Give up this cutover* on the machine's page (`hcimig ctl stop <job>`; for a group, *Give up this
cutover* on the group's page, `hcimig ctl app-group give-up <group> --yes`; also for a cutover that waits
for its hook, section 8.12) starts no new VM and puts the source back as it was before the cutover:

- a VMware, Hyper-V, Nutanix or SCP VM that hcimig shut down is started again through its platform; cards that
  were disconnected are connected again. The record first says that this was asked for, then what became
  of it, also on the machine's line:
  - "The source VM was running already, not started by hcimig: nothing was started" (for cards: "The
    source's network cards were connected already ...");
  - "The source VM runs: there was nothing to start", where nothing had said that the VM went off;
  - "The source VM was started again at 21:14:05 UTC" (or "The source's network cards were connected again
    at ...");
  - "The source is still off: it could not be started again (...). Start it on its own platform" (or "The
    source is still off the network: its network cards could not be connected again ...").
  The first three end "Check that its application answers": do so.
- the same VM when the order to it failed or ended half way. It may still go off: its reader looks for
  4 minutes, for longer while the VM's system still works (3 hours at most), and starts it if it does. Cards
  that came off are connected again, also when others did not.
- a machine shut down from inside (an agent, the boot image), or cards hcimig has no record of: hcimig
  cannot reach it; the record says what to do by hand (the table of section 8.8).
- a source that was off already before the final copy stays off.

A new VM that somebody started on its platform while the cutover waited is not powered off by this: hcimig
asks the platform first, and says "nothing was given up: the new VM runs. Somebody started it on the platform ...".
To keep it, start the new VM on the machine's page: the cutover is complete then. After a hand-over to SCP
that failed, that is *Start outside the tenant* (section 7.6). To go back to the source,
power the new VM off on its platform and give the cutover up once more. A group's cutover is not given up
either while one of its new VMs that wait runs: the answer names them. To keep them, let the group's cutover
go on.

**A source that is still off is never left without a word.** The same goes for a cutover that failed or
was stopped. When the reader does not report at that moment (it, its computer or the manager was started
again, the link is down), the source is started or connected as soon as the reader reports, however long
that takes; an order nobody answered within 5 minutes is given again, up to six times in all. (Not one that
is over a day old and that you were not told of, because the manager was off or of an older release: the
machine's line says to look at the source, which may be off for good by then.) The reader looks first and
starts nothing that runs. When nobody has heard how the final copy ended, the reader first gets up to 15
minutes to say it (2 minutes when it is of an older release). If that copy ended well, and the source's
platform says that the source is still off, the cutover goes on from it, also when all automatic tries were
over. Until the source runs again the machine is a problem of its own,
"The source is still off after a cutover that did not happen" (cause `source-off`), in the notifications
too, also when the reader said that it could not do it, or when nobody knows whether the source went
off. You can start it on its own platform at any time: while the reader reports, its platform is asked
about once a minute, and the message goes away by itself.

The new VM, already switched to its own disk, is restarted from the hcimig image, so that the next copy
reaches it. Where that fails, hcimig tries again after 1, 2, 5, 10, 15 and 30 minutes and then every hour,
for a day (the record says when); *Start it from the boot image again* on the machine's page does it at
once. A new VM that runs by then, started on the platform, is left as it is: somebody may work on it. Until
the restart has worked every refusal says to restart the new VM from the image first. The next copy
compares everything.

**When the platform did not start the new VM** ("the new VM is ready but could not be started"), it may have taken the order all the same, with only its answer lost: SCP has been seen carrying
out such a start minutes later. The new VM would then come up beside its source. So before the source is
started again hcimig asks the platform whether the new VM runs (if it does, the cutover is complete and is
not given up) and orders it off, through SCP also when SCP shows it as off. With an SCP that is slow to
answer this can take a few minutes. If the platform does not answer, or does not take that order, nothing is
done yet and you are told "hcimig could not make sure that the new VM of app-01 is off (...)": look on the
platform, and when the new VM is off give the cutover up once more within 10 minutes. hcimig then goes by
your word. When somebody starts the source on its own platform while the cutover still waits, hcimig orders
the new VM off as soon as it sees that, and asks again until the platform has taken the order. If the
platform says that the new VM runs already, hcimig powers neither machine off: the machine's page then says
"the new VM runs, and so does its source" and how to keep the one or the other.

#### The source is gone: start from the last copy

A server can fail for good before its cutover: its disks fail, or its host does. No final copy can be made
then, but the new VM holds everything up to the last copy that ended well. **Start from the last copy…** on
the machine's page starts the new VM as the source was then. The button is there when the source has not
reported for 10 minutes, or when the last copy failed and is not tried again by itself, or only every hour. On the command line:
`hcimig ctl start-from-copy <job>` says as of when the new VM would be, and with `--yes` it starts it.

If the source can be repaired within the time you have, repair it and cut over: nothing is lost then.

What you confirm, and what hcimig does:

- **What was written on the source after that copy is not on the new VM.** The dialog names the time. The
  machine's page, its record, the migration report and the column `from_copy_of` of its CSV keep it. Tell the
  people who work with the machine.
- **A machine that does not report stays off the network.** hcimig cannot switch it off, and it has the name and
  the IP addresses of the new VM. If it reports again before the new VM is started, the new VM is not
  started: cut over instead, and what is new on the source comes over too. If it reports after the start, the
  new VM "needs a look" until the old machine is off.
- **A source that still reports, but cannot be read**, is treated as in any cutover: left running,
  disconnected or shut down, as set under "The source at cutover".
- **When something answers at the source's address**, the new VM is prepared but not started: the old machine may
  be at work with only its hcimig gone. Take it off the network, then press **Boot from own disk…**. When the
  copied system could not be prepared and you press **Start anyway…**, hcimig looks again and says so first.

When the data may be damaged. The dialog says so, and the new VM "needs a look" after the start:

- The copy was read while the system was working (a Linux machine with the agent, or a Windows volume without a
  shadow copy). It holds data from the time between its start and its end. Check databases first.
- A later copy broke off after it had changed some of the new VM's disks. They hold data of two different
  times, and the system may not start. Make a snapshot of the new VM on its platform first; then you have a
  second try. On the command line this needs `--arg mixed`.

Machines whose partners know more than the copy does. For them this is the same as a server that was restored
from a backup, and the maker's steps for that apply **before** people or partners reach it again:

- **A domain controller** with others in its domain: do not start it. Remove it from the domain on another
  one and build a new one. Only when it was the only one, start it (the dialog asks; on the command line first
  `hcimig ctl accept-role <job> domain-controller`).
- **A server that keeps files in step with PCs** can take newer files away from them: close that program on the PCs
  first (the dialog says so where the machine shares folders or serves web pages). Nextcloud: start the new VM
  with its network cards disconnected, run `occ maintenance:data-fingerprint` in it, then connect the cards.
- **A server that hands out models or projects to work on** (Revit Server, for example): everybody makes a new local
  copy before going on.
- **A database with a standby or a replica**: the partner may be ahead. Build the standby again from the new VM, or
  make the standby the main one and leave the new VM off.

The hook before the start of the new VM (8.12) is asked as always. The one before the cutover is not: there
is nothing to get ready on the source.

### 8.5 Verify: the copy that compares everything

Normally the receiver trusts its own record of what is on the new VM's disks. **Verify** starts a copy
that re-reads the new VM's disks and compares every block with the source (both read in full; as long
as a first copy). Use it on an important machine before the cutover, or when you doubt a copy.

```sh
hcimig ctl verify <job>
hcimig ctl act verify --wave w-finance --group ready --yes
```

Not during or after the cutover ("the cutover has started or is over"). The manager also does this by
itself after a copy whose source's report of changed areas was caught wrong; the log says
"the next copy also re-reads the new VM's disks and compares every block with the source".

#### What a copy of a Windows machine with the agent does not read

**Free space.** The agent asks each NTFS volume's shadow copy which clusters are free and does not read
them; the new VM gets zeros there. A copy, a verify and the cutover therefore take time in proportion
to the data, not to the size of the disk. The source's step says, per volume, for example "C: NTFS 39.7
GiB, 8.2 GiB in use; 31.5 GiB of free space is not read". An NTFS volume that gets no shadow copy is
asked itself, "by the running volume": its free space is left out as well, but for a final copy that
compares everything. ReFS and FAT volumes and everything outside the volumes (partition table, EFI
partition) are read whole; the line then says why. A FAT32 or exFAT volume with a drive letter is named as read without a shadow copy
(section 12, "read while Windows was running"), and every volume read so is read in full at the first
copy and after a change of the partitions, and then where the record of writes names a write. The space
outside every volume is read the same way, and a copy after a change of a disk's partitions (a volume
made larger or smaller, a new or deleted partition; also a volume that was offline or with another node of
a cluster in between) reads and compares everything on that disk that is not the same volume at the same
place ("the partitions of PhysicalDriveN changed since the last copy"):
a disk may hand back zeros there without a write. A verify compares free space as zeros, so space freed
since the last copy (a deleted file) is zeroed on the new VM and is not counted against the source's
record of written areas. Nor is it on a ReFS volume, where hcimig does not know which places are free: a
block there that differs and holds zeros is copied without blaming the record.

**Page file and hibernation file.** VSS does not keep the content of the page files (`pagefile.sys`,
`swapfile.sys`, and any other the registry names) or of `hiberfil.sys`: it reads differently through
each shadow copy without a recorded write. Their clusters are treated like free space: not read, zeros
on the new VM. The files stay; Windows sets up the page file at start, and a zeroed hibernation file
just means a normal start. One thing is lost: a crash dump that a blue screen left in the page file and
that Windows has not yet saved as `MEMORY.DMP`. Save such a dump before the cutover. The step says, per
volume, for example "C: page file and hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys
1.4 GiB)"; a file that cannot be looked up is read, and the line says why.

**Files Windows leaves out of shadow copies.** One of Windows' own writers, the "Shadow Copy
Optimization Writer", deletes inside a shadow copy the files listed in the registry under
`HKLM\SYSTEM\CurrentControlSet\Control\BackupRestore\FilesNotToSnapshot`: Windows Update's downloads and
logs, and Outlook's offline files (`.ost`). An `.ost` can hold what is nowhere else: the calendar and
contacts of an IMAP account, and mail that was not sent yet. The agent leaves this writer out of its
shadow copies, so all these files are copied like any other. Should Windows run the writer all the same, the
record has a line per volume ("C: 12 folder index(es) of files Windows leaves out of shadow copies …"):
the files are not on the new VM then. Export the calendar and contacts of IMAP accounts from Outlook
before the cutover.

#### Ordinary copies of large Windows servers without shadow copies

Every copy of a Windows machine with the agent is read from shadow copies. On a file server of many
terabytes Windows can take minutes to make them, and for as long as the copy runs they cost the server
memory and disk work. When the space for shadow copies is full, Windows also deletes older ones, the
"previous versions" people go back to. An admin can spare such servers this: *Settings > Copying and cutover > What
later copies read*, **Ordinary copies without shadow copies**. It is off by default. (So far it has run on two
Windows servers of a lab, not on one with many terabytes.) It counts for every Windows machine with the agent
whose record of what changed is on *Trusted*.

- An ordinary copy then reads the disks while Windows runs. What is written meanwhile is read by the next copy.
- These copies still use shadow copies: the final copy (and the last one before it, when there is time for
  it), the one right after the first copy, one a week at least, and the copy you start with **Copy changes
  now** with all those of the 24 hours after it. A cutover brings over the same as before.
- **Do not start a VM from a copy without shadow copies**: files that were being written then may not fit
  together. *Copies* on the machine's page and the report mark it: "Read without shadow copies: not a state
  to start a VM from". A test start is refused after it. Before a test start, and before you clone the new
  VM yourself, choose **Copy changes now** and wait until that copy is over.
- If the source is lost between two copies, the new VM can be in such a state. Keep the source's own backup
  running, as before every migration.
- Some volumes keep their shadow copy in every copy, for example ReFS and volumes made of several disks. The
  copy's record names them, each with the reason ([changes.md](changes.md), section 2.3).

#### What a copy of a running Linux machine does not read

**Free space.** The agent asks the kernel what is free in each mounted XFS, ext4 and Btrfs file system and
does not read it; the new VM gets zeros there. The copy's log says, per file system, for example "/var xfs
500.0 GiB, 41.3 GiB in use; 452.0 GiB of free space is not read on sda". It needs kernel 4.12 or later and
a file system on a partition, an ordinary LVM volume or a RAID 1. Everything else is read whole: another
file system, a thin, striped or encrypted volume, a Btrfs with RAID 5 or 6, a file system that is mounted
read-only or has errors.
Swap in use is not read either, but for its start.

What programs write while the copy reads is in the record of writes, and the next copy, or the end of the
final one, reads it, whatever was free before. So a final copy leaves free space out only when it reads
whole disks and has that record for all of them.

#### What a copy of a machine that is off does not read

**Free space.** This is for a VM that is off and is read through its platform (VMware, Hyper-V,
Nutanix, and SCP for a VM with one disk), and for a machine started from the boot image. hcimig reads what is free from each NTFS
volume's own map (`$Bitmap`) and does not read those areas; the new VM gets zeros there. The copy's log says,
per volume, for example "partition 3 of Hard disk 1 NTFS 500.0 GiB, 41.3 GiB in use; 452.0 GiB of free space is
not read".

It does so only where that map is sure to be right: Windows was shut down in full and has closed the
volume. A volume is read whole, with the reason in the same line, when

- Windows has not closed it (a crash, a power cut) or has marked it for a check;
- Windows is hibernated or was shut down with fast startup. On Windows 8, 10 and 11 the Start menu does
  that; `shutdown /s /t 0` shuts it down in full;
- a volume of the machine holds shadow copies, or one could that cannot be read from outside: BitLocker,
  ReFS, dynamic disks, storage pools, another maker's encryption. These are read whole themselves;
- a disk of the machine has a partition of another system (Linux), or its partition table is damaged or not
  the only one: an old GPT that stayed when the disk got an MBR, or a hybrid of both;
- its platform gives a disk from its start to its end only (Nutanix, when a proxy on the way ignores which
  part is asked for). Looking for the map would read the disk from the start many times.

When the machine was started between two copies, the next one compares everything, once.

A copy looks for these maps only when it needs them: it compares a whole disk, or the copy before it left out
what was free, or the source's record names 16 GiB or more as written, or a block that tests that record
differs. The final copy of a VM that ran until its cutover mostly needs none of them, so the cutover does not
wait for the look.

A running VM that is read through its platform is read whole: the map on its disk is behind what Windows
has in memory, and nothing tells by how much. An agent in the machine can leave free space out (see above).

### 8.6 Keep the night quiet

In short: `act pause` on the other waves holds their copies and everything that would start by
itself; `act resume` lets them go on, and each goes on from what it had done. For every night, or for the
hours in which people need a slow link, set *Times and speed* once instead (below).

Copies of other waves still run on their schedule. To hold them (the console: the wave's page,
**Pause the wave**; or *All machines*, filter by wave, tick them, **Pause**):

```sh
hcimig ctl act pause --wave w-payroll --yes      # a copy under way is paused; nothing starts by itself
hcimig ctl act resume --wave w-payroll --yes
```

A pause ends a copy under way (its source releases its snapshot or checkpoint; what it wrote stays on
the new VM) or waiting, and stops everything that would start by itself (schedule, creation, retry, planned cutover) until resumed. Pausing does not touch a
cutover that has started. The machine's line says "the copy was paused by a person. What was
copied is kept: …", and the source's and the new VM's own lines say "paused by the operator" too (an
older source or new VM says "stopped").

`resume` lets the copy that the pause ended go on, once, whoever had started it. A copy that waited its
turn waits for it again, and one that was to compare every block still does. The cutover that was to
follow a copy is not started: order it again. Right after a start of the manager the copy waits until
its source and its new VM have reported in.

**Stop** ends a copy for good: *Stop this copy* on the machine's page (*Cancel this cutover* while one is under way), *Stop copies* behind **More** for the
machines you ticked, `hcimig ctl stop <machine>`, or `hcimig ctl act stop --wave w-payroll --yes` for a wave.
It also takes back everything that waits and would start by itself on the machine: a cutover that was
ordered or whose planned time has come, a copy that waits (its turn, its source, a collector, a reader, the
next automatic try) or that was to go on after a pause, and the first copy of a new VM that has not
reported in. The answer says what was taken back. A cutover planned for a time to come stays, and the
answer names it: **Cancel planned cutover**, or `hcimig ctl plan <machine> off`. The schedule stays too, and
counts from the stop. For an application group, **Give up this cutover** on the group's page takes back
what its cutover had ordered.

#### Times and speed

How fast the copies go, and when, is one setting, and nobody has to touch it. Without it they are
**automatic**: they run at any time and give way by themselves to the programs of the source, to its storage and
to the people on a link to another site (section 2.2). Set something where that is not enough: the night belongs to
the backups, a line has a price, or nobody works at the weekend and the copies may take all they can get.

| Choice | What the copies do |
|---|---|
| **Automatic** | the default |
| **Full speed** | they give way to nobody. Programs on the source and people on the same link may have to wait, on a slow disk for minutes: for times when nobody works |
| **At most … Mbit/s** | they send no more than that, and otherwise go as with *Automatic* |
| **Slow in office hours**, **Only at night**, **Weekends only** | rows of the next choice, filled in with one click |
| **Custom times** | rows of days, a beginning and an end, each with *no copies*, *automatic*, *full speed* or *at most*, and what holds for the rest of the time |

It can be set for all copies, and for some of them:

| For | In the console | `hcimig ctl times …` | A limit is |
|---|---|---|---|
| all copies | *Settings > Copying and cutover > Times and speed* | | one for all of them together |
| a source: a vCenter or ESXi host, a Hyper-V host, a Nutanix cluster, an SCP or an HCI | *Times and speed* on its card under *Add a machine*, or in Settings | `--connection` | one for its copies together |
| the machines with an agent at another site | in Settings | `--site` | one for their copies together |
| a destination | *Times and speed* on its card (a pool of an SCP: under *Change settings* on the pool's line), or in Settings | `--destination` | one for the copies to it together |
| a wave | *Change the wave* | `--wave` | for each copy |
| a machine | the set-up form, *Change settings* on its page, or for many machines in the list | `--job` | for each copy |

A machine with an agent, or one that you started from the boot image by hand, belongs to no source here, also when it
is a VM of a vCenter that hcimig knows.

```sh
hcimig ctl times                                                       # what is set, and what it says now
hcimig ctl times limit 200                                             # all copies together: at most 200 Mbit/s
hcimig ctl times mon-fri 08:00-18:00 limit 50 --connection vcenter-1   # slow in office hours, else automatic
hcimig ctl times 20:00-06:00 auto rest none --wave w-finance           # only at night
hcimig ctl times 22:00-04:00 none                                      # no copies while the backups run
hcimig ctl times off                                                   # nothing is set for all copies any more
```

- **It holds at once**, for a copy that runs too, and so does each change of the clock. The copy goes on at its new
  speed without a break; only *no copies* pauses it (below). A copy whose agent or reader is older than the manager
  keeps the speed that it began with, to its end; the machine's page says so.
- **Several settings hold together.** One that says *no copies* is enough to keep a copy back, and a copy keeps to
  every limit. Whether it gives way, the nearest one decides that says *automatic* or *full speed*: the machine,
  its wave, its source, its destination, all copies. The machine's page names what others have set for it.
- **A limit for several copies** is divided anew every few seconds: what one copy cannot use, the others get. It
  lets one copy run for each 10 Mbit/s, at least two, and the others wait in a line, so that a few copies end
  instead of many that crawl.
- **What a limit counts** is what goes over the wire. Where hcimig reads a VM through its platform over the network
  (VMware, Nutanix, SCP), it holds the reading as well, so a copy that compares everything, which reads much and
  sends little, takes longer under it. It does not hold the reading where only the destination has the limit, or
  where a collector reads at the source's own site and only the copy leaves it. A copy that goes through the manager
  passes the manager's network twice, in and out, and counts once.
- **The clock** is that of the person who set the times, or the time zone in *Settings* where one is set; it stands
  under the rows. The times stay the same when that clock is changed for summer time.
- **When a first copy is ready** is said before anything is set, with the times and limits counted: "It takes about
  3 nights: ready about Thu 05:40, at 100 Mbit/s, held by the limit." It is for the most that the copy can send.

**No copies.** In such a time:

- **No copy starts by itself**, except the last one before a planned cutover where it would not be ready otherwise
  (below). One that is due, and one ordered with **Copy now**, starts at its end; the machine's page says when.
  **Start now** on that page, or `hcimig ctl sync web01 now`, starts it at once.
- **A copy that runs when it begins is paused.** What it copied is kept, its snapshot or checkpoint is
  removed, and it goes on by itself afterwards.
- **A machine that is away at its end**, because it is being restarted or a line is down, is waited for: its copy
  starts when the source and the new VM report in again. The same holds for the start time of a first copy.
- **A copy with less than 10 minutes left** runs on to its end.
- **A copy that a pause would set back too far stays, and all but stands still.** Without a trusted record of what
  was written (below), a copy reads again after a pause what it had read before. Where that takes longer than half
  of the time that is left for copies each day, it would never end. It keeps its snapshot or checkpoint meanwhile.
  The machine's page says so. One whose agent or reader is older than the manager runs on to its end. Where its
  cutover is planned for so soon after that time that it would have to wait for this copy, the copy is paused all the
  same.
- **What copies in such a time all the same** (one that is nearly over, one that you started, one before a
  cutover) keeps to a limit that held until the time began, and gives way to the others.

A snapshot that is removed has to be merged before a backup can start well: let the time without copies begin half
an hour before the backup. When copies met another program on their sources at the same time of the day on two days
or more (section 12.4, "A machine waits for another program on its source"), Settings names those hours, and one
click keeps the copies out of them. The other program may have begun earlier than the copies saw it.

**A start time for the first copy.** At the set-up: *Start the first copy at a set time* under *Until cutover*, or
*First copy: At a set time* for many machines; `--start-at "2026-01-31 20:00"` with `hcimig ctl`. The new VM is made
at once, so what is wrong with the room, the network or the start is seen while somebody is there. Only the copy
waits. The machine's page says when it starts, with *Change the start time* and **Start now**.

**A cutover waits for none of this**, and neither do the copies that it makes. Its final copy is held to one thing
only: a limit that the machine or its wave has for all times. What it sends is taken from the part of the others.

**Before a planned cutover** a time without copies holds as well, except for the last copy, and for that one only if it
would not be ready otherwise. It starts as late as its expected time allows, with half as much again and a quarter of an
hour to spare, and the machine's page says when. Say there are no copies from 08:00 to 18:00, and the last copy is
expected to take 20 minutes: for a cutover at 18:30 it starts at 17:45, for one at 19:30 at 18:45.

- What is written while it runs is copied after that time, or by the cutover itself. One more copy runs in that time
  only if the cutover would have to wait for it for more than a quarter of an hour.
- A first copy that is not through yet is paused like any other, and goes on in that time only if the cutover needs it
  to, as late as possible.
- A machine whose copies read the whole disks each time has none of them in that time, apart from its first one: its
  cutover reads the disks once more in any case.
- The machines of one host take turns, so in a large wave the first of these copies start hours earlier.
- A copy that waits for the end of that time, or for its turn, does not start any more when it is not expected to be
  over by the planned time, unless the cutover needs it. The cutover copies what is missing.
- When the plan is cancelled, put off or given up, the copy is paused until the end of that time like any other. A start
  time that you gave its first copy still holds, unless the cutover is planned for before it.

#### When a paused or stopped copy goes on

A copy that only reads what was written since the last good copy goes on that way, whether it was
paused, stopped, failed or lost its connection, and also when it is the final copy of a cutover: the
next pass reads what was written since the last good copy and the blocks that the broken copy wrote to
the new VM, and sends only what the new VM does not have yet. Its log says so ("a copy that did not end
wrote to the new VM since the last good one: the … block(s) … in question are compared too, and not the
whole disks"). The same holds when the new VM had finished a copy and only its answer was lost on the way.
Until 2026-12-24 the first block that such a copy wrote made the next one compare the
whole disks; a new VM started from a boot image older than that still makes it so.

A copy that was comparing every block (the first one, one after the new VM was restarted from the boot
image, a verify, the compare before a cutover) may be paused (by you, by a try of one more copy at once,
or to give way to a cutover), stopped by a person, or broken off. Its reader keeps what it compared, in
its memory, and the next pass does not read that again where the source provably still holds it:

- the source is in the same state (a powered-off VMware VM whose disk is unchanged): all of it is used;
- the platform's record of writes (VMware changed-block tracking, Hyper-V, SCP) names what was written
  since: all of it is used but those areas, which are read again. Not where that record is not proven
  yet (mode "checked", 8.3) or is off;
- otherwise (a running source without such a record, other disks, a compare that tests the source's
  record, a reader that was started again since) the compare starts from the first block.

Either way what is already on the new VM is not sent again: a block is skipped only when the new VM
gives for it the hash read from the source then. The next pass's first lines (step "Go on from a copy
that stopped") name the copy it goes on from ("the paused copy", "the stopped copy", "the copy that
broke off"), how much it does not read again, and why; a reader that was started again since, or that is
another one because the VM moved to another host, says
"this reader keeps nothing of what the copy … had compared". A reader older than the manager compares
every block again, and the pause line says so ("its reader is older than this manager").

The source's word is tested in such a copy too. The fixed check blocks (8.3) that the stopped copy had read
are read again. When one of them holds something else than then and the source does not name it as written,
nothing counts that was taken over, every disk is compared whole, and the log says so.

**On Hyper-V** the go-on needs a point Hyper-V can be asked from. A copy that was paused, stopped by a
person or broken off (the connection to the new VM was lost, or the watch on free space ended it) after it
had compared whole blocks keeps its checkpoint as one more reference point, marked unfinished; it takes no
space. A copy that was refused, or whose VM could not be read, keeps none. The next copy asks Hyper-V what
was written since that point and reads that again. A try that ends before it has compared anything (the
line is still down) leaves that point as it is. Before it goes by any reference point (this one, or the
last good copy's), Hyper-V is asked once whether the VM still has it: a point removed outside hcimig,
or a question that fails, makes the copy compare the disks whole, with one line that says why
("reference point … is no longer on this host (removed outside hcimig?): this copy compares the disks
whole"), and a point that is gone is taken off the host's record. When one disk cannot be answered for
(a disk's size or file changed, the host's record cannot be read) no disk of the VM goes on. The
unfinished point never counts as a good copy: no copy that reads only what was written goes by it, the
two reference points of the last good copies stay, a newer pause replaces it and the next good copy
removes it. Run on a Hyper-V host of the test lab under a steady write load in the guest: the paused
copy went on in under a minute where a whole compare took close to two, and every full compare
afterwards found nothing missed.

### 8.7 Acting on many machines safely

`hcimig ctl act` with a filter first counts the machines the filter matches, then sends that number as
`expect`. If the number changed in between, the manager answers `409` and does nothing. Run it again
and read the new number. The answer lists what was done and what was refused, with the reason; the CLI
exits 5 when something was refused.

### 8.7a After a cutover: checked, not checked yet, needs a look

After a cutover hcimig checks what it can see of the new VM and says how it stands: on the machine's
page, in its row in the list, and in `hcimig ctl job <job>`.

| It says | It means | What you do |
|---|---|---|
| **Migrated, checked** | the new system itself was seen up: the platform's tools answer in it, or it reported from its first start, or it accepted a connection on its address; and the ports that accepted connections before the cutover accept them again, its web sites answer as before, and its UDP ports are open again, as far as the new system says what it has open. Or a person looked at it and marked it as checked (below) | nothing |
| **Migrated, not checked yet** | nothing has said yet that its system is up. This is not a failure: hcimig cannot see into this machine (no tools yet, no report, an address the manager cannot reach). Or its system is up and a service is not yet: the line names the port and the program | nothing at first. When it stays so, open the VM's console |
| **Migrated, needs a look** | something was found: the platform says the VM is off or no longer there; its fixed IP settings were not given back, or not all were set; a drive of the old machine is not there, or its system cannot see a disk; it answered on its address before the cutover and does not answer now, or not on every port ("port 1433 (sqlservr)"); or anything else the migration report finds that needs a person (the adaptation warned, a disk is hidden from the system, zeros where the source could not be read, a hook that did not answer, volumes read without a shadow copy, the last files of stopped services that the source had not written out in time, the new VM started although the source's address answered). Also a new VM that nobody has seen on the network although its card is known to be on another network than the source's address belongs to | look at the VM's console. The page says what was found and what to do. When it is in order and hcimig cannot find that out by itself, choose **Mark as checked** |
| **Migrated, left off** | the machine was switched off before the cutover, so its new VM was left off too (8.3). There is nothing to check until somebody starts it | nothing. Start it when somebody needs it |

The page, `hcimig ctl job` and the migration report give the same verdict: the report's statements
decide it. When the report finds something the check's own rows do not, the check gets a row "The
migration report has nothing to look at" that says "Needs a look" with the first such statement
(and how many more there are); it goes when that is put right. It is worked out by the manager in the
background, a few seconds after the check changes.

**hcimig changes nothing because of this check.** It does not stop, disconnect or change the new VM,
and it does not touch the source. It tells a person (notification `check.look`), and the planned
cutovers that are left in the machine's wave wait (below). The machine stays "Migrated".

When several things need a look, the machine's line names first what its wave waits for. A person is told of
that also after a message about something that keeps nobody waiting: the clock, the licence of Windows, a
network from which nobody has come back. Once nothing needs a look any more, the next finding is told again.

Behind the line, the page lists what was checked and how hcimig knows it: the VM was started,
its system is up, it answers at its IP address, its web sites answer as before, its UDP ports are open again,
the machines that use it have come back, it reaches the machines that it uses, programs that need somebody signed
in, its clock, the activation of Windows, its other kernels, a disk that was added to the source, its services run as before,
its network cards have their settings, its drives are there. Each row is "Checked" (something looked, and it was right), "Done, not checked" (hcimig
did it and nothing has looked since), "Needs a look" or "Not checked". A row is never called checked when nothing
looked.

- **It answers at its IP address, as before.** When the cutover starts, the manager opens a TCP connection
  to each port the machine serves and closes it again: the ports its agent reports, with the program
  that holds each; for a machine read through its platform, where its roles usually listen (SQL Server:
  1433); and the usual ones (Windows: 3389, 445, 135, 5985, 443, 80; other systems: 22, 443, 80, 3389,
  445). At most 24 ports, no scan of others, no ping, no data sent. Where the source is to go off, or off its network, for
  the final copy, or services are stopped for it, that begins after this look: usually within a second, at the latest
  after about 25 seconds. The source works on until then. The manager asks at the machine's main address. When nothing answers there, it asks at the address from which the agent talks to the manager: the first card of a
  server can be on a network that the manager does not reach. After the start it asks again, up to
  six times in 25 minutes, and every 15 seconds while the system is up and a port is missing (then only
  the missing ones; the last look asks for all). Where the new VM's address does not answer, it asks up to
  three others that the new system itself named and the source did not have, and says which one did not answer. The
  machine is checked when every port that accepted before accepts again. One that does not by the last
  look is a finding, and is named. It is asked again for a day, every minute in the first hour and then every five
  minutes: once it accepts, the finding goes by itself, and the wave or the group that waited for this machine goes
  on. Such a later answer counts only while the destination says that the new VM runs, and nobody is asked while
  the source is known to be on again: it would answer at the same address. A port the manager could not reach before the cutover is not asked
  for, and neither is one from the range the system hands out by itself (it is another one after every
  start). A manager that cannot reach that network learns nothing and says "Not checked"; that is never
  a problem.
  When the source stays on the network with the same address, nothing is looked at (an answer would
  say nothing). Switch it off for the site in Settings ("After a cutover, look whether the new VM
  answers on its address"; `answer_look` in `POST /api/options`), or for one machine with its setting
  `answer_look` = `off`. Do that before the cutover for a machine that talks to one caller at a time, such
  as the gateway of a control system: some end the talk with the control centre when another caller comes.
  - **A Windows that takes its new network for a public one.** Windows knows a network by its gateway. One that it
    does not know, behind another router or at another site, counts as a public one outside a domain; for a member
    of a domain it does when no domain controller is found. Its firewall then keeps closed what it opens in a
    private network, such as shared folders and often Remote Desktop: the service runs, and nobody gets through. Where a
    port stays silent, hcimig asks the new system whether it is that (Windows 7 / Server 2008 R2 and later). The
    finding then names it, with the command that makes the network a private one. hcimig does not run that
    command: in a network of others, closed is right. Once it is set right, the finding goes by itself within
    minutes.
- **Its web sites answer as before.** A web server takes the connections for all of its sites on one port, so an
  open port says nothing about any one of them. The agent reads the names of the sites from the settings of the
  web server on the source (IIS, Apache, nginx). When the cutover starts, the manager asks there for the front page
  of each site by its name, as a browser does, and keeps the number of the answer and where it leads. The new VM
  is asked the same. The machine is checked when every site answers as before. One that does not 25 minutes after
  the system is up is a finding, and is named with what it says: "reg.example.org (error 500)", "(no answer)",
  "(bound to 192.0.2.61, which the new VM does not have)". A site without a name is called by the address at which
  the new VM is asked, which need not be the source's. **Show all** lists them when there are more than five.
  Within a day the finding goes by itself when the site is back.
  - Often the cause is not the web server but what it needs: a database that its settings name by an old address, a
    folder of another server that is not there yet, a second IP address that did not come along. The web server's
    log on the new VM names it.
  - A site that gave an error before the cutover already is listed apart and does not count. One that gave no answer
    before is left out.
  - Not looked at: what the page shows, the certificate, and whether the name leads to the new VM. Where hcimig knows
    no name (another web server, or one in a container with a network of its own), it asks for the page at the
    machine's address. A machine that is read through its platform has no such row.
- **Its UDP ports are open again.** For a log server, RADIUS, DHCP, SNMP traps and the like. Who sends there
  by UDP is not told when nobody takes it, and asked from outside such a service gives no answer even when it
  runs. So the agent notes on the source which UDP ports it has open to other machines, and with which program,
  and after the cutover the new system says by itself, from its first start on, which of them it has open again.
  The machine is checked when they are. One that is missing 25 minutes after the new system's first word is a
  finding: "the new VM does not have port 514/udp (syslog-ng) open". Start the service: within a day the finding
  goes by itself. A name server and a time server (ports 53 and 123) are asked by the manager as well.
  - "Not checked" beside it means that nothing in the new system can say it (a Windows older than Windows 7 or
    Server 2008 R2, or a Linux that has neither systemd nor an `rc.local` that runs at its start), or that the new
    system does not reach the manager. The machine is not kept waiting for it: 3 minutes after its system is up it
    is checked without. Look at the service yourself then. A machine that is read through its platform has no such
    row: hcimig does not know what it serves by UDP.
  - Ports with which a system only finds its neighbours or its own address (DHCP client, NetBIOS names, SSDP,
    mDNS, LLMNR), the service `rpcbind` and what it hands out, and ports that a program takes anew at each
    start are left out.
  - Between the last word of the old machine and the first of the new one nobody takes what is sent by UDP. A
    device that sends its log lines or traps that way does not send them again. If such a gap must not be, point the
    devices to a second log server for that time.
- **The machines that use it have come back.** That a port answers says that a program listens, seen from where
  the manager stands. It does not say that a branch office has a way to the new VM, that a firewall between them
  lets it through, or that a device looks for its server at another address. So the agent notes on the source
  which machines are connected to it, hour by hour from the day it is added, and after the cutover the new system
  says the same. The row then reads "184 of 200 machines that used the source at the same time of day have
  connected to the new VM" and names those that have not, by their network. **Show all** lists every one of them,
  by its name where hcimig knows the machine, with the ports it used.
  - Nobody is missed too early. A machine is, when an hour has passed in which it used to be connected: at that
    hour on at least half of the days that hcimig watched, and also on this day of the week, if that was watched. So
    put the agent on the source a week before its cutover, and a Monday is compared with a Monday. A server that
    hcimig knows, and that was connected day and night, is missed after 25 minutes.
  - Many stay away for a good reason: a day off, another address, switched off. The row is there to look at when
    somebody calls. It keeps no machine from being checked, and tells nobody. When all who used the source
    regularly have connected, it says so and ends; otherwise after four days.
  - One thing needs a look: from a whole network nobody has connected to the new VM, or to one of its ports, while
    other servers that hcimig watches see that network's machines at work. Look at the route and the firewalls on
    the way, the new VM's own included. It goes by itself when the first of them connects. The rest of its wave or
    its group does not wait for this.
  - There is no such row for a machine that is read through its platform, for one that has others doing the same
    work (a domain controller, the node of a cluster, a database with a partner: its users go to those while it
    moves), where the new system cannot report (as for UDP, above), and with `answer_look` off.
- **It reaches the machines that it uses.** A server also connects to others: its database, another agency's
  register, a bank's gateway, the controllers in a factory. When a firewall there knows only the old address, a
  second card is on the wrong network, or a setting names an old address, the machine's own page opens all the
  same. So the agent also notes on the source which machines it connects to, and after the cutover the new system
  says which of them it has connected to and which gave it no answer. The row then reads "the new VM has reached
  9 of 12 machines that the source connected to at the same time of day" and names the others, with port and
  program. **Show all** lists every one.
  - hcimig itself connects to none of them. A gateway can have room for one session only, and a caller that it
    does not know can raise an alarm.
  - Four things need a look, and each goes by itself once it is put right. Within minutes: the new VM still connects
    to an address that it, or another migrated machine, had before the cutover, so one of its settings names it. From
    25 minutes after the start on: it does not reach the internet; it has no connection to any machine of a private
    network, although the source was connected to three or more of them day and night; or a machine that always
    answered the source has given it no answer for ten minutes. The rest of its wave or its group does not wait for
    this.
  - A machine that it has not connected to yet is only named: the program may have nothing to do there yet. When all
    are reached, the row says so and ends; otherwise after four days.
  - A device that stays silent may still keep the place of the old machine. A gateway for meters or a controller often
    has room for one caller, or for a few, and does not notice that a cable was pulled. So a machine with the agent
    closes what its programs had opened to others before it leaves its network. A VM that is read through its platform
    cannot do that when its cards are disconnected: for one that talks to such devices choose **Shut it down**, or stop
    the program there first. Otherwise restart the device, or wait until it finds out by itself: some minutes, or up to
    two hours. Going back to the old machine does not help, because the device refuses it as well.
  - Not seen: what goes by UDP, what the source did on few days only (a weekly or a monthly job), and why a
    connection was refused at once ("not reached yet"). There is no such row for a machine that is read through its
    platform, where the new system cannot report (as for UDP, above), and with `answer_look` off.
- **What another server has taken over** is not missing. Where one stands in for this machine (the nodes of a
  cluster, two servers with an address that moves between them, or with a network of their own, 6.2), it does the
  work while this one is off, and mostly goes on with it. hcimig knows which TCP ports each of them had open when
  the cutover started. One that only this machine had, and that the other has now, is back: "The server that stands
  in for this one (db2) has port 5432 (postgres) open now". Where both had it open, each has a service of its own,
  and that of the new VM has to come up.
  - Of a UDP port nobody can ask that. The row says where to look, and the machine is checked all the same.
  - Web sites on such a port are not asked for on the new VM. A site on the address that moves between the two is asked
    for at that address, whichever of them has it.
  - Whom the new VM has not connected to is not named: the program may run on the other server. What it tries in vain
    is a finding as on any other machine.
  - hcimig has to know the other server (its agent, or its VM added as a source; without an agent only the usual
    ports and those of its databases and roles are looked at). Where it does not, a service that has moved is a
    finding: see that it runs there, and mark the machine as checked.
- **Programs that need somebody signed in.** The screen of a control room, or the program at a scale, often runs
  at the desktop of a person, and starts again only when that person signs in. The new VM is up and answers, and
  this program is not there. When the agent on the old Windows knew of one (after-migration.md, section 13.8), the
  new system is asked for it by its name. Until it runs, the machine needs a look: "not seen running on the new VM
  yet: control. On the old machine this ran at the desktop of somebody who was signed in, and here nobody was yet.
  Sign in on the new VM's console, and start it if it does not start by itself". Minutes later the row says that it
  runs, and the finding goes by itself. This works for four days after the start of the new system, so for a cutover
  before a weekend too; after that, **Mark as checked**.
  - While the old machine is left running this is no finding: the program may be at work there, and two of them can
    be in each other's way.
  - The rest of its wave or its group does not wait for a sign-in. A program that serves a port is the exception:
    its port does not answer, and that is a finding of its own, with the reason. When the program runs, the port is
    asked again.
  - There is no such row where the agent knew of no such program, or where the source was read through its platform.
- **Its clock.** A new VM starts with the clock of the node it runs on. So the new system says with each of its
  first reports what its own clock shows. When that is more than a minute off, a time service in the system has ten
  minutes to set it right. After that it is a finding: "its clock is 4 min ahead of the manager's, and no time
  service has set it right". Look at the time on the new VM. If it is wrong, set it, and a time server for it. If it
  is right, the manager's clock is the wrong one: set a time server where the manager runs, then restart it. Within a
  day the finding goes by itself. The rest of its wave or its group does not wait for this.
  - A clock that is off by as much as the old machine's was is only named: the migration has not changed it.
  - There is no such row where the new system sends no report. A machine that is read through its platform has it,
    and so has one with `answer_look` off: nothing is asked from outside for it.
  - When the clock of a whole destination is wrong, *Today* says so while its machines are still being copied
    (section 12.1, "Times and time zones"). Set that one right first.
- **The activation of Windows.** To its licence the new VM is another machine, and Windows says so only to whoever
  signs in. The new system asks Windows' licence service and tells the manager. When the new hardware is the reason, the
  row says what to do for this kind of licence, for example: "its Windows is no longer activated (0xC004F00F): to its
  licence the new VM is another machine. Run "slmgr /ato" on the new VM". When that is done, the finding goes by itself
  within half an hour. Where it asked for another key and that was put in, it says so by then and names what is
  left to do. This works for four days after the start of the new system, so for a cutover before a weekend too;
  after that, **Mark as checked**. The rest of its wave or its group does not wait for this.
  - A Windows that asks a server of the site or its domain for it (KMS) does that by itself. It has three hours before
    there is a finding.
  - There is no such row where Windows is activated, where it was not on the source either, or where the new system sends
    no report. The kinds of licences, and a Windows that activates others: after-migration.md, section 13.6.
- **Its other kernels.** This row is there only where a kernel that the system does not start by itself got no ramdisk
  for the new VM. Picked by hand in GRUB's menu, that kernel would not find its disk. The row says which one it is, and
  the command that makes its ramdisk, for example: "kernel 5.14.0-570.18.1.el9_6.x86_64 may not start on the new VM: no
  new ramdisk could be made for it. The system does not start it by itself. If you still need it, run there: sudo
  dracut -f --kver 5.14.0-570.18.1.el9_6.x86_64". Where `/boot` was too full for it, the row says that. When the command
  has run, or when nobody needs that kernel, press **Mark as checked**. The rest of its wave or its group does not wait
  for this. Why it failed is in `/var/log/hcimig-vmtools.log` on the new VM, or in the machine's log
  ([after-migration.md](after-migration.md), section 3.2).
- **A disk was added to the source after the set-up.** This row is there only where that happened. A migration goes on
  copying the disks that were chosen when it was set up, so what is on a later one is only on the old machine: "not on
  the new VM: Hard disk 3 (500.0 GiB), added to the source after this machine was set up. Copy what is needed from there
  before the old machine is deleted". When that is done, or when nobody needs what is on it, press **Mark as checked**.
  The rest of its wave or its group does not wait for this. The Cut over dialog names such a disk before the cutover.
- **Its services run as before.** When the final copy begins, the agent notes which services of the machine's own programs
  run: those that start with the system, and those that somebody once started by hand. The latter hcimig starts on the
  new VM ([after-migration.md](after-migration.md), section 13.8), and the new system says which of them all do not
  run. In its first ten minutes the row says "hcimig looks again". After that a service that failed is a finding, with
  the error that the system has for it: "a service that ran on the old machine does not run on the new VM: LicenceSrv (error
  1067)". Look at its log on the new VM, and start it. The finding then goes by itself: hcimig looks for a day. The rest of its
  wave or its group does not wait for this.
  - One that does not run and has no error is only named: its work was done, or somebody stopped it. One that was
    switched off or removed on the new VM is not counted.
  - One that ends again and again and is started anew each time counts as not running.
  - Not counted are the parts of the system itself, and what looks after the old hardware or the old platform. Where
    nothing else ran there is no such row, nor for a machine that is read through its platform, or a Linux
    without systemd.
- **Its drives are there.** The new system says which disks it sees and which drives it has on them, and the manager
  compares that with what the agent saw on the source when the cutover started: "every drive of the old machine is there:
  C:, D: "Data"". When one is missing, the row names it with its size, and says why, as far as the system knows: its disk
  is offline, BitLocker keeps it locked, it has another letter, Linux could not mount it, or the system sees fewer disks
  than the new VM has. In the first five minutes it says "hcimig looks again", because a drive can come a little later.
  Once the drive is there, the finding goes by itself: hcimig looks for four days at most.
  - Of a source that is read through its platform hcimig does not know the drives. A disk that is offline, a drive that is
    locked and a disk that the system does not see are said all the same.
  - Not counted are disks that were left out, CDs, disks on USB and of an iSCSI storage, shares, swap space, and what
    Linux mounts only when somebody asks for it (`noauto` in `/etc/fstab`, an automounter).
  - When somebody took the drive away on purpose, **Mark as checked** settles it. What happens later to a drive that was
    there is not looked at.
  - There is no such row for a machine with one disk and one drive: its system started from it.
- **Who else answers there.** Right before the new VM is started, when neither machine can answer, the manager
  asks the same address once more, and also a port that nothing uses (47). What answers then is somebody
  else: a firewall or a proxy on the way, a partner that shares the address, or another machine that has the
  same private address near the manager. Its answers are never taken for the new VM's. The row then says "not
  looked at: somebody else answered at ...", and the machine counts as checked when the platform's tools or
  the new system's own report say that it is up. Without either, look at its console and choose **Mark as
  checked**. Ports of the source on which nobody else answered are looked at as usual. The address of a
  source at another site (one that reports over the public port) is not asked before the cutover: near the
  manager it can be another machine's.
- **On another network, with the source's address.** The platform's tools say "the system is up" even when
  nobody can reach the machine: they talk to the platform, not over the network. So when the look at the
  addresses before the start showed that the new VM's card is not on the source's network (nobody answered
  for the address there although the source was on), and the new VM keeps that address, "checked" also needs
  a sign that it can be reached: its first report, or an answer on its address. Ten minutes after its system
  is up without either, it needs a look: the card is on the wrong network, or the new VM needs an address of
  the network it is on (5.7 gives it one before the cutover). It clears by itself when the new system reports. Not for a new VM that gets its
  address from DHCP or from SCP, and not while its cards are disconnected.
- **Mark as checked** is a person's word that the new VM is in order, on the page of a machine that needs a
  look or is not checked yet (`hcimig ctl mark-checked <job> --arg "what you looked at"`). Your name, the time
  and your note stay in the record, on the page, in the migration report ("Looked at") and in its CSV
  (`checked_by`, `checked_at`, `checked_note`). The planned cutovers of the wave that waited for this machine
  go on. It settles what was found until then: when hcimig finds something else later, the machine needs a
  look again. For many machines at once, or for one finding alone, use the report's page (8.13), or
  `hcimig ctl act mark-checked --wave w-finance --cause check-look --arg "checked by the application team" --yes`.
- **"Not checked yet" is told once** (notification `check.pending`), when it has lasted longer than
  machines on that destination take to come up: twice the longest of the last 20 that were seen up,
  never less than 10 minutes or more than 2 hours. Until three have been measured it is 20 minutes
  (a first guess, not a measured value). To fix the time yourself: `check_tell_minutes` in
  `POST /api/options` (0: the manager finds it). At that moment the platform is asked once whether
  the VM runs; "stopped" is a finding. A machine that needs a look for something else by then is asked about as well,
  within the next 5 minutes, and that its VM is off is told also when you were told of the other thing before.
  Start the VM, in hcimig or on the platform, and the finding goes by itself:
  when the new system reports, or when the platform says that the VM runs (it is asked again every 5 minutes, for a
  day; less often while many questions wait for it, 2.2). What did not answer while the VM was off is then asked
  again.
- **Today** counts "needs a look" with what needs a person (cause "Migrated, needs a look"). "Not
  checked yet" is one quiet line with the way to those machines (the list filter `unchecked=yes`).
- **A wave is held** when one of its machines needs a look: its planned cutovers that are left wait
  (also those of application groups with a machine in it),
  and past the window they are recorded as not started, as any planned cutover that could not start.
  Nothing that runs is stopped, and a cutover you start by hand is not held. When that machine no longer
  needs a look (also when you mark it as checked), or you go back for it (8.8), the wave waits for the next one
  that needs a look, and goes on when there is none. **Let the others go on** on the wave's page
  (`POST /api/waves/<name>/release-hold`) ends the hold for all that need a look at that time. "Not
  checked yet" holds nothing. This is the wave's own setting, on by default (the wave's form; `no_check_hold`).
- **An application group** (section 6) counts a member as up from this check as well, and does not
  count one that needs a look. One whose new VM is left off with its source keeps nobody waiting.
- A machine alone, in no wave and no group, gets the same check and the same telling.

Not checked: whether the application works. That is still yours: the checklist is section 9 of
docs/after-migration.md.

#### See why a new VM does not start

As long as nothing says that the new VM's system is up, its page has **See why it does not start** (under **More**,
and as the first button once "Not checked yet" was told). A system that stops at its start often leaves the reason
on its disks. On your order hcimig switches the new VM off, starts it from the boot image, which only reads the
disks, and then gives the VM its own disk back and starts it again. The VM is off for some minutes meanwhile.
The page then says what was found and what to do about it. From the command line: `hcimig ctl see-why <job> --yes`,
and `hcimig ctl job <job>` shows the answer.

- **Of a Windows** it reads the stop code (from the page file, `MEMORY.DMP` or `Minidump`, and from the System event
  log), what Windows' automatic repair wrote down (`SrtTrail.txt`), a driver in front of the disks that is gone, an
  update that waits, and the logs of hcimig's own first-start scripts, or that Windows did start and they did not run
  ([security.md](security.md), section 6, "The new VM's first start"). What a stop code means is in
  docs/after-migration.md, 4.3.
- **Of a Linux** it reads the last start in the journal, or in `/var/log/messages`, `syslog` or `kern.log`: how it
  ended, or that the system did start. Also a line of `/etc/fstab` that Linux could not mount, with the reason that
  `mount` gave, a disk that it wants and that the VM does not have, a file system with errors, a passphrase that Linux
  waits for, and hcimig's own log.
- **Of both**: fewer disks than the source had, a disk that is encrypted (BitLocker, LUKS), full or cannot be read; a
  VM that starts with BIOS while its system is set up for UEFI, or the other way round.
- Only what was written since the new VM was started counts; the rest is the source's. "Nothing on its disks says
  why" is an answer too: then the VM's console is the place to look.

**It ends with the VM on its own disk in every case**: also when the image finds nothing, does not report within
15 minutes, when you choose **End it**, go back to the source (8.8; the VM then stays off) or remove the machine, and
when the manager is restarted meanwhile. When the platform refuses that, hcimig tries it again, the page says how to
do it by hand, and after the third time a message goes out (`check.why`). A VM that was off stays off.

- It is refused for a new VM whose system is up (its tools, its first report or its address say so), or that a
  person marked as checked. hcimig asks once more right before it switches the VM off. A Linux that only refuses
  connections does not count as up: one that stopped in its repair shell can have its network.
- It is refused while the VM's network cards are disconnected, because the image reports over the network, and while
  the source is on and the new VM has its MAC addresses (`keep_mac`).
- Where the network gives no IP address by itself, open the VM's console, press 2 and type one.
- On Sangfor HCI a VM with less than 1.5 GB of memory gets 2 GB meanwhile. HCI does not say which disk type a Windows
  without its tools has, and moves such disks from VirtIO to IDE when the VM is changed by hand: hcimig reads
  in Windows which one it used last, and gives that back.
- **A new machine on a platform that hcimig does not operate** (made by hand, or a physical one): the same button.
  You switch the machine off, start it from its hcimig boot image (**Download the boot image for this new VM** on
  the page), and take the image out again when the page says so. hcimig reads the disks in between.

#### The source after the cutover

hcimig deletes no source. It leaves it as chosen for the cutover (running, off the network, or shut down), so
that you can go back (8.8). The page of a finished machine says in one line what its source does now.

**Shut it down when the new VM has proven itself.** Most sources are left running at the cutover. **Shut the
source down** on the machine's page shuts it down later. For many: choose the machines in the list (the filter
"Source after the cutover") and **Shut sources down**; the page of a wave says how many of its sources still run,
and leads to them. From the command line: `hcimig ctl old-off <job> --yes`, or
`hcimig ctl act old-off --wave w-finance --old on --yes`.

- The source's own system is asked to shut down, as at a cutover (8.4, "The source is still shutting down").
  Nothing on it is deleted.
- At most 20 VMs of one connection are shut down at a time; the others follow by themselves. A source that is
  off already is left as it is.
- **Go back** starts a VM again that is read through its platform.
- Where hcimig has no way to the source any more, there is no button, and the page says why where it asks you to
  shut the source down: for example the agent was removed at the cutover, or the connection was removed. Shut it
  down on its platform then.

**The source works on beside the new VM.** A source that was left running, and that fetches files, mail or messages
from other machines, goes on doing so: what it takes there is missing on the new VM. The Cut over dialog says it
beforehand (8.3). When the agent stays on the source ("Remove the agent after cutover" is not ticked), hcimig also
sees it afterwards, for about four days: the machine then needs a look, with the names of those it works on with.
Shut it down, or stop those programs on it. The finding goes when an hour has passed without it, or when the source
is off. No wave and no group is held for it.

**The source runs again.** An old VM comes back when its host restarts and starts what is on its list, when
somebody powers a whole folder on, or when a site has its electricity again. It has the name and the addresses of
the new VM: people may reach the wrong one, and what they write there is not on the new VM. hcimig looks for that
in the lists of the platforms it is signed in to: every 30 minutes on the first day after a cutover, every hour
for the rest of the first month, and once a day after that. A Hyper-V host sends its list every five minutes. An agent that is still on the source says so by
reporting.

- The machine then needs a look ("the source is on again ..."), a message goes out (`source.on-again`), and the
  report has it among what is open. No wave is held for it.
- Choose **Shut the source down**. If people already work on the source, go back to it instead (8.8): what they
  wrote since is only there.
- It ends by itself when the source is off again.
- hcimig cannot see this of a physical machine whose agent was removed. Such a machine may start by itself when the
  electricity comes back: pull its network cable.

### 8.8 Going back after a cutover

hcimig copies one way, and going back changes production machines: hcimig never goes back by itself.
A person does it, by hand with the steps below, or with the action **Go back**, which does steps 1
and 2 on your order (after the steps). The page of a finished machine has the steps under **Going back
to the source**, for what that cutover did. In order:

1. **Shut the new VM down first** (on its HCI, or in SCP in its tenant). The source and the new VM have
   the same addresses and must never be on the network together.
2. **Bring the source back**, by what the cutover did to it (the machine's page and the migration report
   say which):

   | The cutover... | Undo |
   |---|---|
   | left the source running and on the network (the default) | nothing was changed on it: check that its application answers and that nothing else took its address |
   | shut the source down | power it on again on its platform |
   | took a VMware VM off the network | in vSphere, tick "Connected" and "Connect at power on" again on each card |
   | took a Hyper-V VM off the network | connect each adapter to the switch named in the VM's Notes (hcimig wrote the old switch and VLAN there) |
   | took a Windows machine with an agent off the network | on its console: enable its cards in Network Connections (`ncpa.cpl`), or `Enable-NetAdapter -Name *` (not on Windows 7 and Server 2008 R2) |
   | took a Linux machine with an agent off the network | on its console: `nmcli networking on`; without NetworkManager, restart it |

   A source that was shut down later (8.7a) is started again in the same way. One that was off before the cutover
   is left off.

   Every change hcimig makes to a source, with its undo, is in docs/changes.md.

   **A Windows that is a member of a domain**: the source and the new VM are one computer account there.
   Each of them changes the password of that account by itself, about every 30 days, and LAPS does the
   same with the local administrator's. So do not leave both on for weeks, and before you go back after
   more than a day, have the password of a local administrator of the source at hand. If Windows says
   that the trust relationship with the domain failed, sign in with it and run
   `Test-ComputerSecureChannel -Repair -Credential DOMAIN\administrator` in PowerShell. The cutover and
   Go back say so where it matters.

   **A server whose files are also kept on PCs** (file synchronisation such as Nextcloud, a drawing program with
   local models): the source is older than the new VM was, and such a program can then delete or overwrite the
   newer files on the PCs. Close it there before the source comes back, and do its maker's steps for a server that
   was restored from a backup before anybody opens it again (examples in 8.4). Go back says so before you confirm,
   for a machine that shares folders or serves web pages.

   **The licence of the old VMware platform ends on a day** (since 2026-12-26). When a subscription or an evaluation
   of vSphere is over, VMs that run go on, VMs that are off cannot be started, and hosts leave their vCenter, so that
   copies can stop. hcimig reads that day from vSphere for each host: at every check of the connection, once a week by
   itself, and once a day when it is near. From 60 days before, Today and the connection say the day and how many machines
   are left there. From 30 days before, the cutover dialog says it when the source is to be shut down: you can go back to it
   only until then. After that day Go back says before you confirm that the source may not start, which would leave both
   machines off. Cut over before that day, or have the licence renewed and press **Check again** on the connection. Nothing
   is said of a licence without an end. The licences of other platforms are not read.
3. **What was written on the new VM after the cutover is only there.** Moving that data back is for the
   application's team; decide early, before much is written. To fetch something later, start the new VM on
   its platform with its network cards disconnected: it has the source's addresses.
4. **When you went back by hand, the machine stays finished in hcimig**, as the record of what was
   done; nothing there needs undoing. To migrate it again later, remove the machine (you choose whether
   its new VM is deleted, section 7.8) and add it again: the first copy then runs in full. If its agent
   was removed at the cutover, install the agent again first.

**The action Go back** (administrators and operators; on the machine's page under "Going back to the
source", or `hcimig ctl go-back <job> --arg <the machine's name>`; for a whole application group in one order,
see section 6.1). You type the machine's name; the
order is in the audit log and in the machine's record. For a **domain controller** you type its name and
`domain-controller`: bringing an old one back beside others can damage the directory (after-migration,
section 13). It does this, in this order:

1. **It powers the new VM off through its platform** (HCI or SCP). This is the platform's power-off,
   not a shutdown from inside the system: if you can still reach the system, shut it down yourself
   first; a VM that is already off is fine. The VM is not deleted and its disks are not touched. If the
   platform refuses, nothing else is done and the source is left as it is, so the two are never on the
   network together. The same when hcimig is not signed in to that platform: sign in, then choose Go back
   again; or shut the new VM down there yourself and choose it again within 10 minutes. On a manual
   destination hcimig cannot power the VM off: you shut it down before you confirm.
2. **It brings the source back the way hcimig took it off**, where it can:

   | The cutover... | Go back |
   |---|---|
   | left the source running and on the network | nothing is done to it |
   | shut down a VM that is read through its platform | its reader is told to start it again |
   | disconnected the cards of such a VM | its reader connects again exactly the cards it disconnected |
   | shut down, or took off the network, a machine with an agent or one started from the boot image | hcimig cannot: nothing on that machine listens any more. The page says what you do (power it on, or enable its cards on its console) |
   | came after copies from a powered-off HCI VM that hcimig had started from its image | hcimig has put the VM back as it was, off: you power it on in HCI. To copy it again later, shut it down and add it again (*Add a machine → Sangfor HCI VM*): this migration goes on with it |
   | left services stopped on the source (chosen at the cutover) | you start them: the page names them |

   Where the reader is not reporting, the page says so, and hcimig does that step as soon as the reader
   reports; if you need the source before that, do it by hand (the table of step 2 above). Where the record
   does not say which cards were disconnected, that step is yours. Once the agent on a source
   you powered on (or put back on the network) reports again, the page and `hcimig ctl job` say "The
   source is on again: hcimig's agent on it reports since ..." instead of "The source is still off";
   `ctl job` shows its "went back:" line only while the machine stands where going back left it, not
   after a new copy or cutover.
3. **What was written on the new VM since the cutover stays on the new VM only**, until the next copy
   overwrites it or the VM is deleted. hcimig says so before you confirm, in the record, before that VM is
   restarted from the boot image, and before the machine is removed.
4. **The machine then counts as not cut over**: "Went back to the source", in the list with what needs
   a person. The new VM is kept, off, for you to look at. To cut over again: choose **Start it
   from the boot image again** on its page, wait until it reports in, then copy and cut over; the copy
   compares everything and sends only what differs. Starting that VM as it is from hcimig is refused.
   Unlike a machine that waits between copies, whose restarted new VM gets that compare started by
   itself, nothing is started after going back: you went back for a reason, and you decide when the
   machine is copied to again (the record says so). A cutover asked for before that copy runs the
   compare first, with the source on.

Go back is not offered when hcimig no longer knows the machine's source, or when the source VM is gone
from its platform: there is nothing it could bring back. A hook is not called for going back.

### 8.9 A test start: look at the migrated machine, the source left alone

A cutover pauses the business for a few minutes, because the last copy needs the source to hold
still. When people only want to **see** the machine on the new platform first, use **Test start**
on the machine's page (`hcimig ctl test-start <job>`). It asks nothing of the source: no final copy,
no held writes, no command to it at all.

What happens (steps `test.*` in the machine's record):

1. The platform makes a copy of the migration's new VM as it is after the last copy, named
   `<new VM>-test`. The new VM itself is not changed; no copy runs while the platform clones.
2. The test VM starts from the boot image, reports in, and is told one thing: adapt the system on
   its own disks, as a cutover does. It never takes a copy and can never become a job's new VM.
3. hcimig switches it to its own disk **with every network card disconnected**, reads back that
   they are, and starts it. If the platform leaves a card connected, the test VM is not started.
4. You look at it on the platform's console. The machine's page shows the test VM, its state and
   which copy its data is from.
5. **End test** (`hcimig ctl test-end <job>`) powers it off and removes it; Sangfor HCI keeps it in
   its Recycle Bin until that is emptied. If somebody deleted the test VM on the platform already, **End test**
   closes the test.

The migration goes on meanwhile: the job stays as it was, copies continue, and a cutover is
possible with a test VM still there. A machine is not removed from hcimig while it has a test VM, and
not sent to another destination: hcimig could not end the test from there. After the cutover the machine's
report says that its test VM is still there (8.10).

What a test VM is not:

- It holds the data of the last copy, not what the source wrote since. After a copy that was stopped or
  paused, run one to its end first: parts of the stopped one are on the new VM's disks. The same after a
  copy of a Windows machine that was read without shadow copies (8.5): choose **Copy changes now** first.
- A volume of which no shadow copy is made (FAT32 and exFAT; every volume when the agent was installed with
  `--no-snapshot`) is read while Windows writes to it. Files that were being written there can be incomplete in
  the test. The dialog names these volumes. Only the final copy brings them to one moment.
- It has MAC addresses and a hardware id of its own, also when the machine is set to keep those of the source. What goes by the
  old ones, a licence or the ports of a router, can fail in the test for that reason alone and work on the new
  VM. Do not activate a licence on a test VM: it would be bound to a machine that is deleted again.
- A Windows in it does not get the source's fixed addresses back. A Linux keeps its own network files, so a
  fixed address in them is the source's: connect a test VM only to a network the source is not on. hcimig never
  connects it.
- **A domain controller's test VM must never reach the other domain controllers or their clients.**
  For a machine found to be one, the test start is refused until you tick that the test VM stays
  off every network production can reach (`hcimig ctl test-start <job> isolated`); the record says
  that you did ([after-migration.md](after-migration.md), section 13.2).
- It takes the room of the machine's disks on the datastore until the test is ended.
- Guest tools are scheduled as at a cutover, but a test VM never reports them to the manager.

Where: Sangfor HCI that hcimig is signed in to (run on the test lab with HCI 6.12.0). Not yet through
SCP alone, and not for a VM made by hand: there, clone the new VM on the platform yourself while
no copy runs; that clone holds the copied system before its adaptation. Where ordinary copies do without
shadow copies (8.5), clone it after a copy that you started with **Copy changes now**.

### 8.10 After the wave: the hand-off record

The teams that keep the CMDB, the firewall rules, the backup and the monitoring need to know what moved
and what it is called now. hcimig writes that down per machine, from what it recorded; nothing in it is
guessed. The backup team has to act on it: a new VM is in no backup job, its platform id is new (its
BIOS UUID too, unless the machine kept it), and a backup agent in it counts as a new computer (add it, make a full backup, keep the
restore points of the old machine).

**One Excel file holds all of it**: **Report** on *All machines*, on a wave's, a group's or a machine's
page, then **Excel file** (`hcimig ctl report --wave w-finance --xlsx`). Its sheets:

| Sheet | One line per | For |
|---|---|---|
| Machines | machine | everybody: the result, what is open, where it was and where it is, addresses, size, times |
| Left to do | machine and point | whoever does it: what, on which machine, and who marked it as done, when, with the note |
| Network cards | network card | firewall rules, DHCP reservations, IP address management, and networks that admit only registered cards: old and new MAC address, network and addresses side by side. The new MAC addresses stand there as soon as the new VMs exist, so send it on before the cutover |
| For the firewall | connection | whoever keeps the firewall rules: from, to, ports, program and the old address, of each machine whose new VM has or gets another IP address. The sheet is there before the cutover too, and only when there is such a machine (below) |
| Disks | disk | storage and backup |
| For the CMDB | machine | the ids of both platforms, folder, tags, attributes and notes; of a physical server its maker, model and serial number, to write it off |
| About this file | | which machines it is of, when it was made, in which time zone |

It has the filter you had on the list, headings in your language, real dates and sizes in GiB.

**Maker, model and serial number** of a physical server come from its firmware: its agent reads them, or the boot
image. They stand in this sheet, in the report's list of machines and on the machine's own page. The asset number
stands beside them where somebody wrote it into the firmware (*asset tag*), or into a custom attribute of the VM
whose name says so (`Asset number`, `Asset tag`, `Asset ID`, `เลขครุภัณฑ์`). Where the firmware has no number, or
only the filler of its maker ("To be filled by O.E.M."), the place stays empty.

**The sheet for the firewall** is made from what the agent noted of its machine's connections (8.7a), so send it on
before the cutover, once the agent has watched for a day or two. A server stands there by its own address, PCs by
their network, and services on the internet that have another address every day as "the internet". A machine at the
other end that gets another address as well stands there with both, until its own new VM has taken over. UDP ports
that the machine has open (log lines, RADIUS) stand there without a sender: hcimig does not see who sends there, and
these devices have to learn the new address too. Not in it: where the machine itself sends by UDP (name servers,
time), connections that hardly ever happen, machines that are read through their platform, and a new address that
nobody chose in hcimig (DHCP, or typed in the new VM) until the new VM reports it.

**For scripts and imports** the two CSVs of before are there unchanged, in the API and the command line
only: one line per machine (`hcimig ctl report --csv --wave w-finance -o machines.csv`) and one line per
network card (`hcimig ctl report --cards --wave w-finance -o cards.csv`). They have code names for
columns and states, bytes, and times in UTC, and their columns never move.

**The machines CSV** keeps the columns it always had, in their place; the hand-off columns come after
them, so a sheet or an import built on the old columns keeps working. The new columns:

| Columns | What they hold |
|---|---|
| `job_id`, `wave` | hcimig's id of the migration, and its wave |
| `source_site`, `source_connection`, `source_datacenter`, `source_cluster`, `source_host`, `source_folder` | where the machine was |
| `source_ref` | what the source platform calls the VM: a vCenter's managed object id (`vm-42`), the VM id of Hyper-V, the VM uuid of Nutanix, the id of SCP or HCI. Empty for a machine read by an agent inside it |
| `source_server_id`, `source_vm_uuid`, `source_bios_uuid` | VMware: the vCenter's own id (its instance UUID), the VM's instance UUID, and the BIOS UUID the guest system sees. A CMDB usually finds a VM by one of these |
| `source_maker`, `source_model`, `source_serial_number`, `source_asset_number` | a physical server, as its firmware names it, and the asset number |
| `planned_at`, `expected_seconds` | for a machine that is still to be cut over: when, and how long it takes by the copies so far |
| `disk_data_encrypted` | `yes`, or `no` where a copy came from the platform without encryption (2.6); empty where the record does not say |
| `left_copies` | other VMs with a copy of the machine: `erp-01-test (test, hci-a, exists)` for a test VM, `erp-01 (earlier, hci-a, deleted 2026-12-12T07:05:00Z)` for a deleted one that may still be in the recycle bin |
| `source_limits` | limits and guarantees that somebody set for it on VMware or Hyper-V, which the new VM does not have: "CPU at most 2,000 MHz". For a provider that sells machines by them this is the list to work through |
| `owner` (at the very end) | whose machine it is, as your list says (4.5) |
| `source_macs`, `source_networks`, `source_ips` | every card of the source, in card order |
| `new_macs`, `new_networks`, `mac_kept` | every card of the new VM, in the same order; `mac_kept` is `yes`, `no` or `some` |
| `new_ips`, `new_ips_from` | the addresses of the new VM and who said them: `guest` (the new system itself, at its first start), `platform` (the fixed address SCP gave the card) or `adaptation` (nothing reported: the fixed settings the adaptation gave the card, as it said). Empty until one of them said so |
| `firmware`, `disks` | BIOS or UEFI; each disk as `name bytes bus` (the bus it ended on: `virtio` or `ide`), and `new-empty` after it for one that is new and empty, as chosen |
| `cutover_by` | who ordered the cutover: the account's name, `admin` for the administrator's token, `somchai (planned)` when it started by itself at the time that person had set |
| `source_after`, `source_before_final` | what the cutover did to the source (`keep`, `disconnect`, `shutdown`), and whether it was shut down (`off`) or taken off the network (`net-off`) before the final copy |
| `source_notes`, `source_attributes`, `source_tags` | what people wrote about the VM on the source platform (below) |
| `carried_to_new_vm` | what of that was written onto the new VM |
| `disks_left_out` | the source's disks this migration does not copy, as chosen under "Disks to copy" (`name bytes`; `name bytes usb` for a disk on USB that nobody ticked), so that nobody takes the new VM for the whole machine |

Several values in one cell are joined with `; `. A cell that starts with `=`, `+`, `-` or `@` gets a
leading `'`, so a spreadsheet shows it as text and never runs it as a formula.

**The cards CSV** has one line per card: card 1 of the source beside card 1 of the new VM (that is how
hcimig makes the new VM's cards), with `source_mac`, `source_network`, `source_ips`, `new_mac`,
`new_network`, `new_ips`, `new_ips_from`, `mac_kept`, `nic_model` and `cutover_at`. This is the file for
firewall rules, DHCP reservations and IP address management. A line with `other` in the `card` column
holds addresses the new system reported on something that is not one of the VM's cards (a bond or a
bridge of its own).

**Where other copies of a machine still lie.** A migration leaves more than the new VM: the old machine, a test VM
that nobody ended, and the VMs that went into the recycle bin of HCI or SCP (an ended test, a new VM that was made
again). Each holds everything the machine held, and those on the platform take room on the datastore. The
machine's report names them:

- A test VM that is still there stands under what is to do. It goes from there when the test has ended.
- Deleted VMs stand under *Good to know*, each with its destination and the time. hcimig does not look into the
  recycle bin and empties none, so the line says that they *may* still be there. A new VM into which nothing was
  copied is not named.
- A physical server cannot simply be deleted: the report says that its disks are to be wiped or destroyed before you
  give it away.

The report of many machines has one line each for the deleted VMs and the physical servers. The list, machine by
machine, is the column `left_copies` of the machines CSV. What was deleted together with its machine (*Remove…* with
**Also delete the new VM**) is in the manager's log only.

**Where the new VM's addresses come from.** The new system reports them itself with its first-start
report (the same report that says whether the guest tools installed): every card's MAC address with its
addresses. That needs the new VM to reach the manager once after the cutover, and guest tools left on
(the default). A new VM that cannot reach the manager has an empty `new_ips`; the source's addresses are
in the line beside it, and a system that kept its fixed settings has the same ones. hcimig does not
read addresses from the HCI platform.

**Notes, custom attributes and tags of VMware VMs.** When hcimig lists a vCenter's VMs it also reads,
read-only, each VM's notes (the first 2,000 characters), its custom attributes, and its tags with their
categories, written `category=name`. Tags come from vCenter's tagging interface with a sign-in of its
own; a direct ESXi host has no tags, and a vCenter account without the right to read them gives none.
Neither is an error: the VM list says in one line that tags were not read, and everything else works.
They are on the machine's page (*Machines* tab, *Where it comes from*), in the hand-off record, and a
mapping rule can use them (section 5.1). Nutanix and SCP VMs give their description as notes. Hyper-V
notes and Nutanix categories are not read.

**Carrying them onto the new VM.** They are always in the hand-off record. Onto the platform:

- SCP: hcimig can put the source's tags on the new VM as SCP tags, after the hand-over. This is **off
  by default** because the calls come from SCP's document and were never run against a real SCP; switch
  it on with `POST /api/options {"carry_tags": true}` after trying it on a test tenant. A tag that
  cannot be written is one line in the machine's record, never a failed migration. At most 20 tags,
  each at most 64 characters (first guesses).
- HCI, and notes anywhere: not written. hcimig does not know a field of an HCI VM for them, and SCP's
  description takes 100 characters and already carries hcimig's own mark.

### 8.11 Being told without watching: notifications

Nobody watches Today all night. An admin sets, in Settings under "Notifications and hooks", who is
told when hcimig needs a person:

- **A webhook**: any HTTPS address that takes a JSON document. Most chat tools give you such an
  address for a channel ("incoming webhook"); the message's `text` field is one plain line they show
  as it is. A ticket system or your monitoring can take the same document (docs/api.md). It says whose machine
  it is, as far as hcimig knows: the owner in your list, the SCP tenant and the application group.
- **LINE**, which gives no such address: hcimig writes to people or a group itself, through an account that you
  make for it. [Setting it up](#line-step-by-step) takes some minutes in LINE's own pages.
- **Email**, through your own SMTP relay: its host and port, STARTTLS or TLS, a user and password if
  the relay wants one, a From address and one or more To addresses.

Add as many as you need (20 at most), and choose for each what it is told about: a machine that needs
a person, something that is not reporting in, a destination that cannot be used, a planned cutover that is
about to start, a finished cutover, a finished wave. A night-shift channel may want everything; a project
mailbox only the finished waves.
Press **Send a test** after adding one: the result is shown on its row, and so is the result of every
later message.

What you get, and what you do not:

- One message when a thing *starts* to need a person. None while it stays so (a failed machine whose
  source stopped reporting in and came back is not told again). A cutover that went on and then waits for
  something else, or fails at another step, is told again: that is another thing to do. What was already
  wrong when you added the first destination, or when the manager was started, is not sent: look at Today
  for that. What goes wrong with such a machine after that is, and so is a cutover that was stopped by the
  manager's own restart. A machine
  that is fine again by the time the gathered messages go out (a held cutover started meanwhile) is
  left out of them.
- A collector that takes 200 machines with it is **one** message ("200 machines need you. The
  collector or Hyper-V host vc-north-col is not reporting in. Machines: web-01, web-02 … and 195 more"), not 200.
- A source, a collector or a new VM that stops reporting in is told after 10 minutes: most
  come back by themselves.
- An application group is one message too, with its name: when its cutover did not start, and when
  its cutover waits for you because a machine keeps the others waiting. A machine of it that failed is told
  as that machine.
- A failure that hcimig tries again by itself is not told. When it gives up, it is. So is a copy that broke off
  in all of its first 5 tries, or got nothing through for an hour (10 minutes where a cutover waits for it): once,
  although it is tried on.
- Each destination gets at most 30 messages in an hour. The last one says that no more come and until
  when. What comes up in between is not sent later (the next message says how many were left out): look at
  Today in the console.
- "Wave finished" comes when nothing in the wave moves by itself any more: every machine is cut over
  or needs a person. The message has the counts.

**Before a planned cutover** (since 2026-12-27) those hear of it who work with the machine at that hour and do
not look at the console:

- A working day ahead, where it was planned more than two weeks before: from 8:00 on the last day from Monday to
  Friday before it. hcimig does not know public holidays.
- 30 minutes ahead: when it starts, and about when it is finished.
- When it starts, also where you start it by hand before its time.
- When its time has come and something is in its way: what that is, and until when it still starts by itself.
- When you cancel it or give it another time after one of these messages: the old time and the new one. That comes
  two minutes after your last change, so several machines that you change one after the other are one message.

All that start together are one message: a wave, an application group, or the machines without either that are
planned for the same minute. One that had to wait gets another when it does start. A cutover that you order for
now is not said, and a change is said only to the destinations that were told the old time. A new webhook or email
destination gets these messages; LINE, and a destination that was there before, only after you tick "A planned
cutover is about to start" under **Change…**. The times, and the working days, are in the time zone set in
Settings, else in that of whoever saved the destination last.

The three numbers (gather for 30 s, 30 an hour, not reporting in for 10 minutes) are first values, not
measured at a real site. Change them under "How often" if they do not fit yours.

A destination that does not answer never slows a copy or a cutover: messages wait in their own line,
are tried three times and then dropped, and the destination's row in Settings says why. A mail relay's
permanent refusal (an answer starting with 5, such as "550 user unknown") is not tried again.

The address of a chat webhook is a secret (anyone who has it can post to your channel), so the console
shows only its host and last four characters, and it is stored with the platform sign-ins. A LINE token is
kept the same way and never shown. If "Keep
platform sign-ins" is off, they are forgotten when the manager restarts and the row says "enter it again".

From the command line: `hcimig ctl notify`, `notify add-webhook --name "ops chat" --url-file FILE`,
`notify add-line --name "night shift" --line-token-file FILE --to U...`, `notify test "ops chat"`
(`hcimig ctl help`). Addresses, passwords and tokens are read from a file, so that
they are not left in the shell's history.

#### LINE, step by step

1. In the [LINE Official Account Manager](https://manager.line.biz/) make an account for hcimig and switch on the
   Messaging API for it. **Do not take the account that your guests or customers follow**: an account (LINE calls it a
   *channel* there) has one long-lived token, and issuing a new one stops the program that uses the old one. Switch
   the greeting and the automatic replies off; LINE has both on at first.
2. Open its channel in the [LINE Developers console](https://developers.line.biz/console/). The tab **Messaging API**
   shows a QR code: each person who is to be told scans it and adds the account as a friend. On the same tab issue
   the **Channel access token (long-lived)**.
3. The tab **Basic settings** shows **Your user ID**: U and 32 characters. It is not the LINE ID by which friends
   find each other. It belongs to whoever is signed in there. The id of another person or of a group (C and 32
   characters) is only in what LINE sends to a program behind the channel's webhook address (`source.userId`,
   `source.groupId`); whoever runs such a program for you can read it there. For a group, the account has to be a
   member of it.
4. *Settings → Notifications and hooks → Add LINE*: enter the token and the ids, then **Send a test** and look
   at the phone. LINE takes a message for a person who has not added the account as a friend like any other,
   and it arrives nowhere; so hcimig can only say that LINE took it.

**A month has a limit.** LINE counts each person who gets a message, in a group of five that is five, and its
free plan has few messages a month. A new LINE destination is therefore told only when a machine needs a
person and when a destination cannot be used; tick more if your plan has room. The row shows LINE's own
count after each message ("LINE counts 41 of 300 messages this month"). When they are used up, LINE takes no more
until the next month, and the row says so. Where nobody may miss a held cutover, add email as well.

The manager needs a way out to `api.line.me`, TCP port 443. The messages hold names of machines, and they pass
through LINE's servers.

### 8.12 Your own automation around a cutover: hooks

A cutover is rarely alone: a change ticket has to be open, a DNS record or a load balancer has to
point at the new VM, monitoring has to be told. A **cutover hook** lets hcimig ask your automation at
the right moment instead of a person doing it from a list. A hook is an HTTPS address of yours that
gets a JSON document about the machine (docs/api.md, "Hooks"), with its owner, tenant and application group. hcimig runs no scripts
(docs/security.md says why): the address is your automation's own entry, for example a job template
of your automation platform or a small service next to your DNS.

| Point | When it is asked | If it does not answer 2xx |
|---|---|---|
| Before the cutover | when a cutover is asked for, by a person or at its planned time; nothing is changed yet | the cutover does not start. A person sees the answer; a planned cutover is dropped with the reason and is shown as a planned cutover that did not start |
| Before the new VM is started | after the final copy, when the source has been shut down or disconnected (if you chose that), right before hcimig starts the new VM | the new VM is **not started**. The machine shows "The new VM waits: the cutover hook did not agree" with the hook's answer, and waits |
| After the cutover | when the cutover is finished | nothing waits: three tries, then a warning in the machine's log (and a notification) so that you do yourself what the hook does |

Use the first for "may this cutover happen now?" (an approved change, a backup that finished). Use the
second for what must be true before users reach the new VM (DNS, load balancer). Use the third for
book-keeping (close the ticket, update the inventory).

Set them in Settings for all machines. A wave or a machine can have its own hook for a point, or "No hook
here": open the wave or the machine, "Cutover hooks of this wave / machine". The narrowest one wins.
**Send a test** calls the hook with `"test": true` and shows what came back; make your automation answer 200
to a test without doing anything.

When a machine is held before the start, on its page:

- **Ask the hook again and start**: after you put right what the hook complained about.
- **Start without the hook…**: you take over what the hook would have done. The record says that a
  person chose this.
- **Give up this cutover**: the new VM is not started, and the source is put back as it was
  before the cutover; the record says what the source's reader found (section 8.4, "When a held
  cutover is given up").

While it is held, a source you chose to shut down or disconnect is already off, and the new VM is not
on yet: the service is down. This is on purpose (the alternative is a new VM that users cannot find,
or two machines on one address), but it means a hook before the start must be reliable and quick.

Time: a gate waits 30 seconds for the answer unless you set another limit (120 at most), and that time
is part of the cutover, which is meant to stay under five minutes. A hook that needs longer should
answer at once and do its work before it is asked (the first gate), not hold the second one. With no
answer at all the cutover stops. "Go on, and say so in the log" is there for a hook that is nice to have:
the log then says that the cutover went on without an answer. A refusal always stops.

Your automation should check the signature (set a shared secret; header `X-Hcimig-Signature`), and it
may be asked twice for the same machine, so it must give the same answer to the same question.

From the command line: `hcimig ctl hooks`, `hooks set before-start --url-file FILE --secret-file FILE`,
`hooks set before-cutover --wave night-1 --url-file FILE`, `hooks none before-start --job web-01`,
`hooks test before-start`. A machine that is held: `hcimig ctl boot web-01` asks the hook again and
starts the new VM; `hcimig ctl boot web-01 --arg without-hook` starts it on your own word.

### 8.13 The migration report: what it says and how to read it

The report is the sheet you hand over: for one machine, for a wave, for an application group or for
all machines. It is one HTML file that opens without the network and prints on A4, in English or Thai.

**Report** is on *All machines* (with the filter you set there), on a wave's page, on an application
group's page and on a machine's page. It opens a page that says whether the report is ready to hand over,
and what is still open if it is not. From there:

- **Open the report** shows it in a new tab. Print it from the browser, or save it as PDF there.
- **Excel file** gives everything in one file to work on with (8.10).
- **Open the plan** is there while something is still to be cut over.

On the command line: `hcimig ctl report <job> -o report.html`, `hcimig ctl report --wave w-finance -o wave.html`
(`--lang th` for Thai, `-o wave.xlsx` for the Excel file, `--as-plan -o plan.html` for the plan).

**The plan before the cutover.** The plan is the sheet to print and have approved before anything is switched
off. It has the head and the lines to sign of the report, and says:

- when each machine moves: the time set for it or for its application group, else the window of its wave;
- how long that takes, by the copies so far. Before the second copy this is not known;
- what hcimig found beforehand: a machine that cannot be cut over as it is set up, or that went back to its
  source and has to be copied again first, a disk that it got after the set-up, another IP address, a
  licence that may be bound to the old machine, something plugged into it that does not come along;
- what becomes of the old machine, the steps of a cutover, and the way back.

You fill nothing in. The plan says what is set in hcimig when you open it: after a change of a time, open it again.

**What is still open, and marking it as done.** You need not mark anything: the report is complete
without it, and lists what is open as left to do. hcimig closes by itself what it can see: guest tools that
start, a new system that reports, an old machine that is off. For a new VM that nothing has confirmed, or
whose guest tools were not seen, it asks the platform again once a day and when you open this page (a
question that changes nothing; about more than 50 machines one after the other, 2.2). General advice, such
as "add the new VM to a backup job", is no open point: it stands once under "Good to know".

What only you can know, you say in one of two ways:

- **Mark all as done…** marks everything that is open on these machines at once, with one note if you like.
- **Done** beside a machine marks that one point. A point that several machines have can be marked on all of
  them.

The report, the Excel file and this page then show the point as done, with your name, the time and the
note; **Undo** takes it back. What needed a look counts as looked at, so the machine is "Checked" once
nothing else is found on it, and a wave that was held for it goes on. A mark covers what was found then:
when the same thing is found again later, or the machine is cut over once more, it is open again.
Operators mark the machines in their scope; read-only accounts see the page and take the files. On the
command line: `hcimig ctl report --open`, `hcimig ctl report --mark all --wave w-finance --note "looked at on site" --yes`.

*Leave out machines that are not cut over* makes the report of the finished ones only; the report says so.

**What stands on the first page.** Nothing has to be filled in. *Settings → Migration report* takes a
customer's name and a logo, and under *More for the report, if you want it*: the project or contract, who
prepared the report, a remark, who signs (up to seven lines, for a committee) and a test sheet (one line
per machine, to be filled in by hand by those who use it). They are set once and are on every report after
that. The Thai report writes dates with the Buddhist year.

Every statement in the report has one of these states, shown as a shape and a word, and one line that says
what it rests on:

| State | Meaning |
|---|---|
| **Checked** | hcimig looked, and it was so |
| **Done, not checked** | hcimig ordered it; nothing looked afterwards |
| **Needs a look** | a check found a problem: a person has to look |
| **Looked at** | a check found a problem, and a person marked it as done: the line says who, when, and the note |
| **Not checked** | hcimig cannot tell (it does not test applications, for example) |

Nothing is "Checked" without a record behind it. Whether the new system came up is answered only by the
check after the cutover; a machine without that check (cut over by an older build, or the check has not
run yet) has those lines as "Not checked" and is "Not checked yet" as a whole. A machine whose new VM was
left off because its source was off (8.3) is "Migrated, left off": it is counted for itself on the first page,
and what is open for it is only what concerns its data or its old machine.

A machine's page, top to bottom:

1. **The verdict**: the worst state, in one sentence. Then four figures: how long the cutover took and
   who ordered it, the downtime (from when the source stopped serving for the
   cutover to the first word that the new VM is up; not where the source was left running), the data,
   and how many statements are checked.
2. **What needs you**: each problem with the exact values to type (the addresses card by card with the
   new VM's MAC addresses), then what is left to do on this machine ("Then, when you are satisfied"), what
   somebody marked as done, and what is good to know. What the record shows as done is not listed.
3. **From and to**: source and new VM side by side, the network cards paired with the addresses the new
   VM reported, the disks, and the ids for a CMDB.
4. **What was checked**, under three questions: is the copy complete, was it safe to start, did the new
   system come up. This is the part to read with the owner of the machine.
5. **The cutover step by step** (times from the stored steps), **what hcimig changed** on the source and
   in the copied system and whether it is still there, the options chosen and what happened, every copy,
   and the first and last 15 lines of the record.
6. The lines to sign: the team that ran the migration and the owner of the machine, or those you set.

A report of several machines starts with the part to sign, the same at any size (one or two A4
pages): how many machines are checked, not checked yet, need a look or are not finished; what needs a
person, by kind, with the machines' names; the figures (the cutovers' first and last day when they ran
on more than one); what is left to do, each thing once with its machines; what was marked as done; and
what is good to know. Then one line per machine, those that need a person first. After the list, only
the machines that need a look or are not finished get a short block of their own (at most 200; the rest
are in the list and each has its own report): what was found, and what to do. Everything else about them
is in the machine's own report. `hcimig ctl report --wave w-finance --full` gives every machine its whole
page.

A machine that a person took back to its source after the cutover (8.8) is not "migrated" in the report:
its page says "Went back to the source", with what was done to the new VM and to the source as the record
has it, and what you have to do on the source yourself where hcimig could not bring it back.
Its statements say what the cutover did to the source and then what going back did, that the cutover
started the new VM and going back powered it off (with both times), and what the check after the
cutover had found when the person went back.

Lines that are easy to misread:

- **No IP address conflict on the new network: "Done, not checked", "rests on the source's
  word"**: the look before the start found only the source itself answering, and this cutover took the
  source off the network after it. Nothing looked again there once it was off, so that the addresses were free
  when the new VM started is the source's word, not a look. Where the manager itself had reached the source at
  that address, it looks again right before the start, and the line says "Checked".
- **"waited 2 min for a person, not counted"** beside the cutover's time: the cutover stopped for a person
  (an address that answered, a hook); that wait is shown and is not part of the cutover's duration.
- **"New and empty on the new VM, as chosen"** in the disks: the new VM has this disk without what was on
  it. Folders that were shared from it are among what is still open.
- **"Not copied, as chosen"** in the disks: a disk of the source left out under "Disks to copy". The
  hand-off record names it too (`disks_left_out`). **"Not copied: added to the source after this machine was
  set up"**: a disk a copy found added since, which nobody chose to leave out (`added_later` in the hand-off
  record). What is on it is only on the old machine, so it needs a look until a person marks it as done. **"On USB, not copied"**: a disk on USB that nobody ticked at the set-up (`usb` in the hand-off
  record), with the folders that were shared from it. The new VM does not have those folders, so they are
  among what is still open. After the cutover these lists are the disks as they were when the final copy
  started.
- **"Needs a person"** for a machine that is not cut over: the list of machines counts it as a problem
  (its source or its new VM does not report, for example); it does not move on by itself.
- **"waits; hcimig tries again by itself"** for a machine that is not cut over: its last copy ended early or
  could not begin (no free space on the source's storage, another program at work on the source, a lost
  connection), and the next try is due. Nobody has to start it. In the CSV its state is `failed`, as in the
  API, where `retry_at` says when the next try is.
- **"powered off on its platform (as last listed); not cut over"**: the source VM was off when its
  platform last listed it.
- **"Found to be: an ordinary machine: nothing in it decides how it is migrated (hcimig looked)"**: it was looked at
  and is none of the kinds that change how it is migrated; where the line is missing, it was not looked at.

The verdict of a machine in the report is the one its page and `hcimig ctl job` show (8.7a).

The CSV for scripts has the same judgement in its column `result`: `checked`,
`not-checked-yet`, `needs-a-look` or `left-off` for a machine that is cut over, `went-back` for one that a person took
back to its source, and its state for any other. `checked_by`, `checked_at` and `checked_note` at its end say
who marked a machine as checked, when, and the note (8.7a). `from_copy_of` has a time only for a new VM that was
started without a final copy (8.4): it holds its source as it was then. `windows_licence` has `oem` for a Windows
that was sold with its old machine: the new VM needs a licence of its own (after-migration.md, 13.6).

What the report cannot do:

- It does not test applications. The last line of every machine says so, and the application team
  confirms.
- Lines taken from the record are printed as the manager wrote them, in English, also in the Thai report.
- Some lines rest on the stored steps of the cutover (the look for the source's address, the hooks, the
  source's free space, whether the source went off before the final copy). When those steps are no longer
  kept, as for a machine archived long ago, the line says so and is "Not checked", never "Checked".
- It is a record of what hcimig did and saw, not a guarantee by any vendor. hcimig is a community tool,
  not a Sangfor product; the report says that at its foot.

## 9. Upgrading the manager and the collectors

### 9.1 Order

1. Take a backup (section 10.1) and copy it off the manager.
2. Choose a quiet time: no cutover running or planned in the next 30 minutes.
3. Update the manager. With a data disk, its state, the kept sign-ins and the SCP connection stay
   (seen at every upgrade on the test lab). Keep the previous image as a fallback.
4. After it starts: sign in again (all sessions end at a restart). If the manager does not keep
   sign-ins, sign in to every connection again: until then their machines show
   "The connection <name> needs its sign-in".
5. Collectors update by themselves (9.2).
6. New VMs that run an older boot image: see 9.3.
7. Once, after upgrading to this release: section 9.6.

The first start of a release with one file per job converts the old `state.json` once (at 20,000
machines this takes about 10 s more than a usual start) and keeps it as `state.json.before-split`
until the next start. After that, going back to an older release does not work: it finds this
sentence in `state.json` and stops, instead of starting with no jobs: "This data directory was
written by hcimig with one file per job (state/index.json, state/jobs, state/nodes). This release
cannot read it: start the release that wrote it, or a newer one. Nothing here was changed." To go
back anyway, restore a backup made before the update.

If a job's file cannot be read at a start (a disk fault), the manager starts with the other jobs and
names it in its log ("job <name> (<id>) could not be read from state/jobs/<id>.json: ... The manager
started without it; the other jobs are as they were.") and under `unreadable` in `GET /api/manager`.
The file is kept as `<id>.json.unreadable-<time>`. Restore it from a backup, or add the machine again.

What a restart forgets: running batches (send the same batch again; with the same `key`, or without, only
what is missing is added), many-machine operations (the audit keeps each machine's result), sessions.
A hand-over to SCP running at the restart is marked failed; hand it over again.

### 9.2 Collectors: what waits for what

A collector that reports an older build shows the badge *Update* ("Update ready (old → new)"). While no copy runs through it, the
manager updates it by itself (*Settings → Other sites and closed networks → Automatic updates* turns that off). The update keeps
the name, host, datastore, network, address and VMs.

- **A copy waits for an update** that is under way: "waits: the collector col-north of vc-north is being
  updated; the copy starts after it, at the latest at 23:10 on the old collector". After
  10 minutes it starts on the old collector and the update is put off.
- **A cutover never waits for an update that has not touched the collector VM yet**: the update is put
  off ("the update of collector col-north is put off: a cutover goes first").
- Once the update has removed the old collector VM, a cutover asked for becomes a cutover planned for
  now: "the cutover waits: ...; it starts by itself as soon as the collector is back".
- **The update does not touch the collector VM** while a copy of its readers runs, a cutover runs, or a
  cutover is planned in the next 30 minutes. It is put off, and tried again 15 minutes later at the
  earliest.
- An update or removal a person asks for (`hcimig ctl collector update vc-north`, `collector remove
  vc-north --yes`) is refused while copies run through the collector, a cutover runs, or one is planned
  in 30 minutes: "2 copies run through this collector (fin-web01, fin-db02): it is updated when they end;
  say --force to interrupt them now", or "not now: the cutover of fin-db01 is planned for 23:00, and a
  cutover goes first; say --wait to have it updated after that".
  - `--wait` (use this one): the manager does it when they end. New copies through that collector wait
    meanwhile, at most 10 minutes; cutovers never wait.
  - `--force`: goes ahead over running copies (they stop and continue by themselves when the collector is
    back). Never over a cutover.
- The update needs the vSphere password. After a manager restart it waits until someone signs in to that
  connection again.

### 9.3 New VMs made before the update

A new VM keeps running the boot image it started from, and the last step of its cutover (the guest
adaptation) is part of that image. Its page says which build it runs and offers **Start it from the
boot image again**, which restarts it from the current one. A VM that no copy was started for is
restarted without asking. One with a copy is restarted only when asked; its next copy then compares the disks once in full (nothing is copied twice).

hcimig cannot restart a VM you made by hand (`manual` destination). Download the boot image for this new
VM again on the machine's page and start the VM from it. It is taken back by itself 90 seconds after its
last report, what was copied stays, and the next copy compares the disks once in full.

### 9.4 Install commands, the new VMs' key, the agent service and the Hyper-V host service

Nothing to do at the update. What changes:

- **Install commands expire.** *Add a machine* gives a command that works for 24 hours (or 7 / 30 days:
  the *Valid for* choice, for a rollout to many machines). Copy a fresh one when it says so. One command
  serves any number of machines. A named account's command adds machines to that account's scope only.
  Admins see and revoke the codes in *Settings*.
- **Commands copied before the update** work 7 more days; the console's notices say until when.
  Machines already added are not affected.
- An expired command prints on the machine: "This install command has expired. Copy a fresh one from
  the console (Add a machine) at https://… and run it again."
- **The agent stays installed as a service.** Run as root (`sudo`) or in an elevated PowerShell, the
  command enrols the machine and leaves a service that starts at boot and restarts after a failure:
  Linux `hcimig-agent.service` (without systemd a line in `/etc/rc.local`, on SUSE 11 in `/etc/init.d/after.local`), Windows a startup task
  `hcimig-agent` running as SYSTEM. Its identity is in `/var/lib/hcimig/node.json` or
  `%ProgramData%\hcimig\node.json`, readable by root / SYSTEM and Administrators only; the install code
  is never written. `--foreground` runs it in the terminal only.
- **Removing it**: `sudo /usr/local/sbin/hcimig agent --uninstall` on a Linux machine,
  `& 'C:\Program Files\hcimig\hcimig.exe' agent --uninstall` in PowerShell as Administrator on Windows (the
  installer and the task's description name it too), or the removal after the cutover, removes
  the service, the identity file and the program. The copy on the new VM loses them too. Both take
  hcimig's log spools wherever the agent or its install run kept them: under the cache folder of the
  account that ran it (`$XDG_CACHE_HOME/hcimig`, `~/.cache/hcimig`, also root's and, after `sudo`, the
  user's), under the temporary folder (`$TMPDIR/hcimig`, `/tmp/hcimig`, `/var/tmp/hcimig`, where a
  service of an earlier version wrote) and beside the service's node file (`/var/lib/hcimig`), then
  those folders when they are empty. Only
  folders named `hcimig`, only `log-spool-*` in them, and in those only the files a spool consists of; a
  folder with anything else in it is kept and listed as LEFT with what is in it. A removal by hand stops
  the service first, so that its last lines do not make its spool again. The last line says the result
  with the numbers: `result: removed (9 removed, nothing of hcimig's left)`, or `result: partial (…, 1
  LEFT: see the LEFT lines for why)`.
- **Installing it again** on the same machine, with the same install command or a new one: the machine
  keeps its entry and its migration, at once when the removal reached the manager. When the agent before
  ended some other way and may still run, the command says so and goes on by itself 90 seconds after that
  one's last report. hcimig knows the machine by its hardware UUID and the system's own id: a copy of the
  machine that runs beside it becomes an entry of its own, and removing hcimig from the copy changes
  nothing for the machine it was made from. A machine that is in the list more than once (tried several
  times, under different names) goes on with the entry whose migration is not finished; of two such
  entries, with the one heard from last.
  A powered-off machine started from the boot image keeps its entry and its migration too, also when the
  image was downloaded again in between: hcimig knows it by a network card and its disks.
- **A machine that comes back from another network**, because it was carried to another site or because
  the internet line of its site has another address since a power cut, goes on with its migration, and what
  was copied stays. hcimig takes it back by itself when it shows that it is the same machine: by its
  hardware UUID or the number of one of its disks, beside its network card. The readers of a Hyper-V host
  or a collector are vouched for by that host or collector. The record says the address before and now.
  Where a machine shows nothing of the kind (a VM whose platform gives its disks no numbers, started from
  a boot image of an earlier version), its migration waits and its page asks: compare the address on the machine's own
  screen with the one on the page, then press *It is the same machine* (`hcimig ctl source-take <job>
  --yes`). It is let in when it asks again, within about half a minute. If it is another machine, do
  nothing: it gets nothing from hcimig. A copy of a source that runs beside it, and is to be migrated
  too, needs a new boot image or a new install command: it then is a source of its own.
- **The Hyper-V host agent is a service too.** Run on a host of the test lab (Windows Server 2022):
  install, a restart of the host, a service ended by force, removal. The command under *Add a machine → Hyper-V VM*, run in PowerShell as
  Administrator, enrols the host, puts the program at `%ProgramFiles%\hcimig\hcimig.exe`, keeps the
  host's own id and secret in `%ProgramData%\hcimig\hyperv-host.json` (SYSTEM and Administrators only;
  the join code is never written), registers the startup task `hcimig-hyperv-host` (SYSTEM, at the start
  of Windows and every minute, one instance at a time, like the agent's), starts it, waits until the
  manager has seen it and exits. The window can then be closed, and signing out does not stop it. A
  restart of the host stops the copies running at that moment; after it the service starts by itself,
  registers again with the same identity, and the manager sends it its VMs again, as it does for a
  collector (the console's command does not have to be run again). Its log and its
  readers' logs are in the system account's cache folder
  (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`). The service keeps no enrolment
  code: each reader asks the manager for a one-time code of its own. `--foreground` runs the host agent
  in the window only and installs nothing; so does a shell that is not elevated, and it says so.
- **Every node of a cluster at once.** The console's command is for one host. `hcimig ctl enroll hyperv 8`
  gives one that is good for 8 hosts (up to 64) for 24 hours, and a second line that runs it on every node
  of a failover cluster through PowerShell remoting: run that line on one node, in PowerShell as
  Administrator. Where remoting is closed, run the first command on each node. Each host is still a
  connection of its own. Not run on a real cluster yet. Whoever has the command can add a host until its
  number is used up: revoke what is left of it with `hcimig ctl wan revoke <code-id>`.
- **The system in each VM of a Hyper-V host** is named in the host's list and on the machine by its own guest: one
  that runs with the integration service *Data Exchange* (on by default; a Linux needs `hv_kvp_daemon`) tells
  Hyper-V its name and version. A VM that is off, or whose guest does not say it, is listed as *Generation 1* or
  *Generation 2*. Its first copy works the same, and the copied disks name the system then.
- **Running the Hyper-V command again** on a host whose service is installed (to update it, or to repair
  it) keeps the host's identity. The earlier service is asked to stop: its readers stop first and remove
  the checkpoints of the copies they were making, so copies running at that moment end and are tried
  again. If hcimig hyperv-host still runs in a PowerShell window from before, close that window first.
- **Removing the Hyper-V host agent**: **Remove** on the host in the console (the service stops its
  readers, deletes its task, identity file, program and spools, gives back the reference points and
  reports). When the manager is gone: `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall`
  in PowerShell as Administrator on the host. A running service is asked to do the same removal and the
  command waits for it (a checkpoint merge can take a while; the window can be closed meanwhile, and the
  command run again later shows what is left). What is still there afterwards, or everything when no
  service runs, the command removes itself. A reader ended by force (Task Manager, or Windows ending it
  with the service) leaves the checkpoint of its running copy on the VM, named `hcimig-<job>-...`: the
  next copy of the same migration removes it, and so does this removal. The host's check lists one that
  is still there ("Checkpoints left on a Hyper-V host", below).
- **The Hyper-V host service updates itself** when the manager is updated, as agents
  do, and only when nothing needs the host: no copy or cutover runs through any of its readers, none is
  about to start or planned within 30 minutes, no copy the manager lost sight of may still run there, and
  no held cutover waits whose source the host would bring back if it is given up. It downloads the
  manager's build for its Windows (checked against the checksum the manager sends with it, and run once
  to see that it is that build) while its readers go on; then it asks the manager again, and a copy that
  started meanwhile wins (the update is put off and tried again later). On the manager's word it stops
  its readers the way a service stop does (each removes its checkpoint), puts the new program in place,
  has its task started again and ends; the readers come back on the new build by themselves. Meanwhile a
  copy through the host waits and a cutover is planned for when the host service is back. The host's
  card shows the update; a failed one leaves the old service running, says why once (record and card)
  and is tried again an hour later, three times at most. "Update collectors automatically" (*Settings >
  Other sites and closed networks > Automatic updates*; `collector_auto_update` in `POST /api/options`) switches it off for
  collectors and host services alike. A host service whose build is too old to update itself, or one run
  in a window with `--foreground`, says on its card and in its connection's check: "run the install
  command again on the host: this build is older than the manager and cannot update itself"; do that
  (it keeps the host's identity, above). Run twice on a Windows Server 2022 host of the test lab, each
  time about a minute after the manager came up, with nobody at the host; other Windows versions not yet.
- **Checkpoints left on a Hyper-V host.** A checkpoint of hcimig's that no copy on the host reads from
  any more grows with everything its VM writes. The host's check then has a line "Checkpoints left by
  hcimig" with the VM, the time it was made, what the VM's differencing files take, and the PowerShell
  line that removes it (Hyper-V Manager has no *Delete* for a recovery checkpoint).
  `hcimig ctl check <connection> --remove-left-over` removes them, and Hyper-V merges the files. It
  leaves one alone whose migration copies right now, which on a cluster can be through another host. A
  checkpoint that is only *probably* hcimig's is listed and never removed by hcimig: a copy asked for a
  checkpoint, Hyper-V never said whether it made one, and a backup product may have made this one in the
  same minutes.
- **Reference points left on a Hyper-V host.** hcimig keeps two reference points per job (a third while
  neither of the two has a change tracking id for every disk, and one more for a copy that did not finish), and names them `hcimig-<job>-<time>`. The host's check
  (`hcimig ctl check <connection>`; the line "Reference points kept by hcimig") asks Hyper-V for every
  point of that name that hcimig's record does not hold, and lists them as "left over from an earlier
  copy or job: 3 reference points on VM …", by VM and job, with the command that removes them. They go with their job at a cutover or a detach, all of them when hcimig is
  removed from the host, or at once with `hcimig ctl check <connection> --remove-left-over`: the check
  then says what it removed (none on this host, how many, how many could not be, by VM and job), and the
  manager writes it once into the connection's record. A reference point that does not have hcimig's
  name (a backup product's) is never removed, and one being made is left alone until it is on record.
  `ctl check` prints only a report made after its own request, with the time it was made; when none
  comes within the wait it prints the last one and says how old it is.
- **The new VMs' key** is only in the boot image the manager uploads to a destination. It renews by itself
  every 30 days; destinations get the new image at their next new VM. To renew at once (for example after
  someone copied an image off a datastore): *Settings > This manager > The new VMs' key > Renew now…* in
  the console (it shows the key's generation and dates, never the key), or `hcimig ctl enroll renew` (add
  `now` to upload everywhere at once). New VMs already created keep working.
- **Two machines claim one new VM**: the machine shows the problem and its copies stop until you choose
  *Keep the first one* or *Create the new VM again* (deleted and made again; its copy starts
  over). Choose recreate unless you know the other machine is a mistake.
- **A new VM comes back with another address** (DHCP gave it a new one). When hcimig restarted it, or when
  it names the hardware UUID it had, it is taken back by itself; the record and the report say the address
  before and now. Where it names none (a boot image of an earlier version) and something else restarted it
  (the platform after a host failure, a person), it could be another machine: copying is paused, and the
  machine's page names the address that reported. Open the new VM's console on the platform. If it shows
  that address, choose *It is the same VM* (`hcimig ctl claimed <job> take --yes`): what was copied
  stays, and the next copy compares the disks once. Or choose *Start it from the boot image again*: hcimig
  restarts the VM and then knows it by itself.
- The image for powered-off sources (*Download*) works for 30 days; the download says until when.
- **Agents update themselves** when the manager is updated: between copies, never during one, nor while
  services that were stopped for a cutover are not back on the machine, and only when they run as the service
  (*Settings*: `agent_auto_update`). A copy waits up to 10 minutes for it; a copy on
  an older agent says so in the job log. An agent run in a terminal is updated by running the install
  command again.
  An agent keeps the record of what its machine wrote since the last copy in its memory, and a new program
  starts without it: the next copy then reads and compares every disk, which takes days for a large file
  server. So the update of an agent whose copies go by that record waits. It is made after the cutover, or
  before a verify, which reads everything anyway; copies run on the older agent until then. To have it at
  once: *Update now* beside the agent's version on the machine's page, or `hcimig ctl update-agent <job>`.
  Both say how long the next copy takes.
- **An agent that lost its record** (its program or its machine was started again, or another program ended
  its trace) says so when it reports in, and the job's record has the line `source.record-lost`. The
  forecast and the start of a planned cutover count the copy that compares every disk from then on. It
  needs nothing from you, unless the line says that a planned cutover will not start in time.
- **The migrated copy** of a source does not come up as a second source: the cutover removes the service
  from the copy, and an agent reporting from a cut-over new VM is refused ("this is the migrated copy").
  When the agent is kept, its copy in the new VM says nothing to the manager beyond that.
  **To migrate such a VM onward** (it is a source of its own now): copy a fresh install command from the
  console (Add a machine) and run it on the VM. A command made after that cutover is accepted, because it
  cannot have come over with the disks; an older command, or the old source's files, are not. Add a
  machine shows a new command once a cutover has ended (commands handed out before stay valid for other
  machines), and an install run on such a VM with an older command stops and says this instead of trying on. Reading the
  VM from its platform (agentless) or starting it from the source boot image needs nothing extra.

### 9.5 The console and an older manager

The console asks `GET /api/capabilities`. A manager from before that call answers `404`; the console then
says once that the manager is older and hides what it does not have. Scripts should do the same: check
`features` with "contains" before using a family of calls.

### 9.6 After upgrading to this release

Once, after the first start of this release on a manager that ran an earlier one:

- **Replace the admin token.** Backups made by earlier releases hold it whenever the manager kept
  sign-ins (the default), so every copy of such a backup carries a token that works. On the manager
  machine: `hcimig ctl manager rotate-admin-token --yes`; or in the console, signed in as an admin:
  *Settings > Sign-in and security > Console password > Renew the admin token*. The old token stops at
  once, together with the browser sessions opened with it; the console password does not change. The
  new token is only in `<data>/admin-token` on the manager machine: `hcimig ctl` there reads it by
  itself, and a script on another machine needs it copied over. A token set by `admin_token` in the boot
  image's configuration (`HCIMIG_ADMIN_TOKEN`) is changed there instead, followed by a restart. Backups
  made from now on never hold the token; destroy the old ones you do not need.
- **Connections without an accepted certificate.** A connection an earlier release added without
  pinning its certificate, whose server did not answer at this start, is not signed in to any more. Its
  card says "No certificate is trusted yet: nothing is sent to this server", and its machines cannot be
  read or copied. Check the connection once the server answers, compare the SHA-256 the card shows with
  the server's own certificate, and press **Trust this certificate** (admin); or sign in to the
  connection again, which pins the certificate the server shows then. Without the console:
  `POST /api/connections/{name}/certificate` (`hcimig ctl check <connection>` prints the same sentence;
  it has no accept command).
- **Collectors and Hyper-V hosts are held to their network.** A collector or Hyper-V host that comes
  back with only its join code is taken back only while it is silent (90 s after its last report) and
  only from the network it last reported from. One that was moved to another network is refused: update
  or redeploy the collector from its connection (this makes a new image and code), or run the Hyper-V
  host command of *Add a machine* on the host again. A collector VM restarted within 90 s of its last
  report waits until the 90 s have passed.
- **Waves shared between scopes.** An operator whose wave also holds machines outside its scope now
  sees only its own machines on the wave's page and cannot release the wave's hold: an admin does. Plan
  the cutover of an application group that spans scopes as an admin.
- **Batch keys are per account.** A script that sent the same `key` from two accounts to reach one
  batch now gets one batch per account; use one account for such a script.
- **A new VM that something else than hcimig restarts and that comes back from another address** (a lost
  DHCP lease, a changed reservation) pauses its job, instead of being taken back. Section 9.4 says how to
  take it with what was copied.
- **Source agents get a new secret after each copy**, from their next update on (agents installed as a
  service update themselves between copies). Until it has updated, an agent keeps its secret, and so
  does the copy of its node file on the new VM.
- **The old platform's tools are taken out of new VMs, by default.** From this release a cutover (and a
  test start) removes VMware Tools / open-vm-tools from the NEW VM: on Linux during the adaptation, on
  Windows at the first start, without a restart; the source is not touched. A site that wants the old
  behaviour (the tools stay, a person uninstalls them) switches it off before the next cutover: *Settings
  > Remove the old platform's tools after migration*, or for one migration its setting
  `remove_old_tools=off`. See [after-migration.md](after-migration.md), section 5.5.
- **The Linux agent's log spool moves** at the service's first start of this release, from `/tmp/hcimig`
  (or `/root/.cache/hcimig`) to `/var/lib/hcimig`, with the events not yet sent. See
  [changes.md](changes.md), section 1.2.
- **SCP tenants are matched by id or exact name.** An account scope, a target or a mapping rule that
  names a tenant in another letter case than SCP shows it no longer reaches that tenant. Saved rules and
  jobs keep working (they are stored by the tenant's id; only a rule saved while SCP could not be read
  keeps the name as typed, and is matched the same way). An account whose scope has such an entry no
  longer sees or acts on that tenant's machines, and a refusal says which entry: an admin writes the
  name exactly as SCP shows it, or the tenant's id, into the account's scope (*Accounts*). A
  script that passes `--tenant` with another letter case gets "has no tenant named exactly ..." and must
  use SCP's spelling or the id. A name that several tenants share is refused as well: use the id.
- **SCP and HCI boot images.** This release's boot image is uploaded once to each SCP pool and each
  HCI datastore in use, as after every update. In SCP an image of that name that the manager
  did not upload itself is now left alone: it is named on the destination's check line and the manager
  uploads its own beside it. On HCI a file whose name differs in letter case is not used, and a file of the exact name whose listed size is not the boot
  image's stops the creation of new VMs with a sentence naming the datastore and the file (delete or
  rename it in HCI). Older boot images are deleted in SCP only when they are the manager's own (admin
  project, its description).
- **Windows agents and Hyper-V host services set their folder right.** At its first start after the
  update (the service updates itself between copies), the service makes `%ProgramData%\hcimig` safe:
  owner Administrators, SYSTEM and Administrators only, nothing inherited. The machine keeps its
  identity (a node file whose rights were already SYSTEM and Administrators only is kept). Anything in
  the folder that hcimig did not make is deleted, one log line each ("... was not made by hcimig ...:
  it was removed and nothing in it was used"); on client editions of Windows this can be a record of
  shadow copies or of tries that an earlier build left after a run by hand, so a shadow copy such a
  record named stays on the machine (`vssadmin list shadows`; delete it there if it is hcimig's). The
  log then says `state folder check: ...: owner Administrators ..., protected yes, as it must be yes`.
  When the folder cannot be made safe, the service ends with "the folder ... could not be made safe
  (...)" and the task starts it again each minute, so the machine shows as not reporting: the sentence
  names what stands in the way, for example a file there that another program holds open (close it).
- **A machine started from the boot image may stop at SETTINGS NOT USED.** The image now reads its
  settings only from the medium it started from and refuses a manager address that is not
  `https://host:port` (a host name, an IPv4 address or an IPv6 address in brackets) or a value that is
  not plain text. Its console then shows "THE SETTINGS OF THIS START ARE NOT USED." with the reason,
  the menu shows **SETTINGS NOT USED** in red, and nothing runs. Use an image made by this manager
  (**Start it from the boot image again** for a new VM; download or make the image again for a source
  or a collector), and check the manager's address if the reason names it. A hcimig ISO attached as a
  plain disk is used only when no CD drive or USB device holds one within 10 seconds, and never after
  a compatibility start: attach it as a CD drive or a USB device.

---

## 10. Backup, restore, and a second manager

### 10.1 Backup

```sh
hcimig ctl backup /secure/place/mgr-2026-12-12.json      # written with mode 600
```

One JSON file with the manager's id, its certificate with the private key, its jobs, waves, archive and
job logs. It always holds every job's token (without them no source reconnects). When the manager keeps
sign-ins, it also holds the kept platform passwords. It never holds the admin token (backups of releases
before this one did: see 9.6). **Keep the file like a password.** Admin only.

Not in it: imported lists, the audit record (`logs/audit.jsonl`), a certificate installed for the console
(install it again), and the boot image's network settings.

The manager makes no backup by itself. Take one before every update and after every change you would not
want to do again; for one every night, let a scheduler on another computer run the command above with
`--manager` and `--token-file`, so that the file is not on the disk it protects.

### 10.2 Restore

```sh
hcimig ctl restore /secure/place/mgr-2026-12-12.json --yes
```

The file is checked (format, and that its state belongs to its manager id) and staged. It applies **at
the next start**: restart the manager. The replaced `state.json`, `state/` folder, `archive.json` and job logs
are kept as `*.before-restore-<time>`. The manager keeps its own admin token: a token in a backup of an
earlier release does not come back. Refusals: "this is not an hcimig backup file", "the backup's state
does not belong to its manager id", and for a file whose job or machine ids are not plain names "the
backup names a job "…" whose id is not usable (only letters, digits, - and _, as hcimig makes them): the
file was changed or damaged and is refused as a whole". A restore staged by an earlier release with such
ids is not applied at the start; it is kept as `restore-refused-<time>.json` and the manager's record
says why.

The manager id travels with the backup, so a restored manager is the same manager to the platforms (it
finds and removes its own snapshots). So does its certificate, the only one its agents and boot images
accept: a certificate the backup replaces is kept as `*.before-restore-<time>` too.

**Restoring on another computer** (the old manager is lost):

1. Keep the old manager switched off. Two managers with one id copy the same machines and remove each
   other's snapshots.
2. Give the new one the old one's address: agents and boot images call the address they were given.
3. Install the same release or a newer one, sign in, restore, restart.

A backup of a release before the certificate was in it restores everything else; the answer says so in a
note. Agents and boot images then refuse the new manager. Copy `manager.crt` and `manager.key` from the
old manager's data folder into the new one's and restart, or install the agents again.

If the manager finds its certificate damaged at a start, it makes a new one, keeps the old files with the
ending `.unreadable-<time>` and says so in the console. Restore a backup, or put the two files back.

### 10.3 Several managers, and taking over

Every manager has an id (8 hex digits) and a display name (`hcimig ctl manager --name "Site East"`).
Snapshots carry the id, and a manager removes only its own. When a VM has another manager's snapshot,
the copy stops, nothing is removed, and the detail says, for example:

"manager "Site East" (aaaa1111) is copying this VM: VM "web01" has its snapshot
"hcimig-maaaa1111-20261203T081500Z". Nothing was removed. If that manager is gone for good, take this
machine over from it (Take over, or: hcimig ctl takeover <job> aaaa1111)"

The cause is `other-manager:aaaa1111` ("Another manager (aaaa1111) is copying these VMs").

**Only if that manager is gone for good** (or no longer copies this machine):

```sh
hcimig ctl takeover <job> aaaa1111 --yes
```

This manager's next copy of **this machine only** then removes that manager's snapshots of it. Admin
only. Repeating it is harmless.

Take-over works for VMware and Nutanix sources. A VM on HCI or SCP read through its platform says
instead "VM web01 carries the snapshot hcimig-maaaa1111-… of another hcimig manager (aaaa1111): two
managers must not copy one VM. Remove the machine there, or delete that snapshot in the platform if
that manager is gone": delete that snapshot in HCI or SCP by hand, then copy again.

What a manager leaves on a platform carries its id: on VMware, HCI and SCP `hcimig-m<manager id>-<time>`;
on Nutanix `hcimig-<first 8 characters of the VM id>-m<manager id>-…` (snapshots, temporary images,
volume groups, protection domains).

**Old boot images on HCI.** Each manager uploads its own boot image to a destination's datastore (its
name carries a hash of the manager, so two managers never share one). hcimig does not delete older
ones: `GET /api/manager` lists the images this manager uploaded and marks as `removable` those no
destination uses and no unfinished machine's new VM starts from. Delete those in HCI by hand when you
tidy the datastore.

**A second manager after a lost one**: restore the lost manager's backup on the new one. It becomes the
same manager (same id), so no take-over is needed. Take-over is for machines that a *different* manager
was copying.

---

### 10.4 The manager gets another address

Every machine knows more than one way to its manager: the address it was installed with, and those the
manager has told it since (its name, its IP, its public address). When the one in use is silent for about a
minute, the machine asks at the others and goes on at the first that answers. Only a machine that holds the
manager's own key counts as an answer. Nothing that was copied is lost.

| What changes | What happens by itself | What is left for you |
|---|---|---|
| The IP of a manager that has a **name** | the machines look the name up again | correct the entry in your DNS |
| You change its IP in the console, with `hcimig ctl network`, or with key 1 or 2 on its own screen | connected machines hear of the new IP before it changes, and move there | nothing |
| You change the **public address** under *Other sites and closed networks* | connected machines at other sites hear of the new one before, and move there as soon as it answers | keep the old line or forwarding until the notice in the settings is gone |
| Its IP changes without a word before (DHCP, a start in another network) | machines that know another address find it there. A new VM on HCI or SCP that does not is restarted from an image with the new address, some minutes later; its next copy compares the disks once | the rest is listed under *Settings → This manager*: with the agent, run the install command there once more (the machine keeps its place); started from the hcimig image, press 3 on its screen and type the new address, which is enough |
| Three or more other sites fall silent within five minutes | one message and one cause for all of them | look at this end first: the internet line, the public address, the firewall rule |

**Give the manager a name** where your DNS allows it: *Settings → This manager → Use a name instead of the IP*, or
`hcimig ctl network --name hcimig.example.com`. It needs no other sites. hcimig looks the name up and asks there
for itself before it saves it, and says what to correct when it leads elsewhere. New install commands and images
then carry the name (an image the IP too, for a network without a DNS server), and connected machines change over
by themselves. `--name none` goes back to the IP.

An agent of release 2026.12.25 or earlier knows only the address it was installed with. It learns the others once
it has updated itself, which it does between two copies. A machine that starts again from an old hcimig image
calls the addresses in that image: make a new one after a change.

## 11. The audit record

Every change made through the API is one line: who (`actor`: the account name, `admin` for break-glass),
what (`action`), on what (`target`), from where (`remote`), and `result` (`""` when done, otherwise the
reason it was refused). Sign-ins and their failures are in it too (`account.login`, `console.login`, and the first set-up `console.setup`); a failed sign-in by name has the actor `anonymous` and the name tried as its target.
The SCP hand-over run by the manager at the cutover is `scp.handover`, with SCP's message when it failed.

In the console: the audit record in *Settings*. API (admin only):

```sh
# what op-finance did on the night
curl -sk -H "Authorization: Bearer $TOKEN" \
 'https://192.0.2.10:8443/api/audit?actor=op-finance&since=2026-12-12T14:00:00Z&until=2026-12-12T22:00:00Z'
# every many-machine action
curl -sk -H "Authorization: Bearer $TOKEN" 'https://192.0.2.10:8443/api/audit?action_prefix=machines.'
```

Filters combine: `actor`, `action`, `action_prefix`, `target`, `q` (a part of the target or of the
machine's name), `since`, `until`, `before` (next page, from `next_before`), `limit` (1 to 5000,
default 200). Newest first.

Action names you will see: `job.<action>`, `jobs.batch`, `machines.<action>`, `wave.*`, `mappings.set`,
`scp.link`, `account.*`, `archive.run`, `manager.backup`, `manager.restore`, `manager.rename`,
`manager.network.*`, `destination.add` / `.change` / `.remove` / `.check`, `connection.add` / `.signin` /
`.remove`, `settings.change` (with the settings that were sent and their new values), `node.remove`;
a path nobody named as `api.<method>` with the path. A refused change keeps the answer's own words.

In the console (*Settings > Housekeeping > Audit record*) the same record is filtered by what it is about
(machines, waves, destinations, connections, settings, accounts, ...), by who, by a range of days
(**From**, **To**) and by "refused only". A destination or settings entry says what changed.

---

## 12. Troubleshooting by symptom

In short: start with the commands below; then find the sentence you see in the groups that follow.
Each entry gives what you see (the product's own words), why, and what to do.

| You see a problem with | Where |
|---|---|
| creating or starting the new VM | 12.2 |
| an agent, a reader, a collector or a Hyper-V host | 12.3 |
| a copy: waiting, slow, lost, refused, repaired | 12.4 |
| the cutover or the new VM after it | 12.5 |
| a connection, a sign-in, an account, the console | 12.6 |

### 12.1 Where to look first

First, for any failed machine:

```sh
hcimig ctl job <job>                         # state, detail, short log
hcimig ctl trail <job>                       # every step from manager, source and new VM
hcimig ctl bundle <job> -o job.tar.gz        # for a support ticket; start reading at steps.txt
hcimig ctl bundle -o manager.tar.gz          # problems before any machine exists
```

In `hcimig ctl trail <job>`, find the first line whose step ends in `:fail` (for example
`disk.send:fail`) in the latest pass (`p3` at the start of the line is pass 3). Its step says what was
being done; the message, and `ERROR:` after it, say what went wrong. In `trail.jsonl` the same event has
`"ph":"fail"`. See reference.md, "Logs and troubleshooting".

**How to read steps.txt** (in a bundle): one line per step, per pass and per disk. `PASS` 0 is before
the first copy (creating the VM, the boot image). `WHERE` is the role and the machine that did it
(`manager/`, `source/web07`, `receiver/vm-...`). `START` is on the manager's clock, in the zone in the
column title. `RESULT` is `ok`, `FAILED`, `skipped` or `running/unfinished` (the step never ended: look
at the last lines of that machine in trail.txt). Read the first `FAILED` line from the top; later
failures are often its consequences.

#### Times and time zones

- Each place says its zone: the job's short log and details ("trying again at 23:15 UTC+07:00") use
  the zone in *Settings* (UTC without one); `hcimig ctl job`, `ctl trail` and `ctl app-group show`
  print in the zone of the computer they run on, also the times inside the manager's lines ("paused
  since 04:07 ICT (UTC+07:00)"), and say so in their first line; a report writes every time, also
  those inside the record's lines, in its own zone; the console uses the browser's zone.
- One rule: what the manager stores (record lines, check rows,
  decisions, the trail) keeps its times in UTC or as an offset from it, as a record; every view
  (`ctl job`, `ctl wait`, `ctl trail`, `ctl app-group show`, the reports in English and Thai, the
  console's pages) writes them in its viewer's zone, in every form the manager writes: "00:04 UTC",
  "00:04:05.7 UTC", "2026-12-11 00:04 UTC", "2026-12-11 00:04:05Z", "2026-12-11T00:04:05Z",
  "07:04 UTC+07:00". Words quoted from a guest or a platform ("…") and a machine's own error text are
  left as they were written.
- A machine added without a name gets `mig_<source>_<YYYYMMDD-HHMM>`. The time is in the zone set in
  *Settings* (`time_zone`); without one, in the zone of the browser or the computer running
  `hcimig ctl`; without that, UTC.
- The manager's clock is the reference. Each machine measures how far its clock is from the manager's
  and reports it: the machine's page shows *Clock: 3 min behind the manager* when it is 2 seconds or
  more off (API: `clock_off_ms` on the node, positive when it is behind).
- The trail puts every line on the manager's clock (the machine's own time stays in `t` in
  trail.jsonl). A machine 2 minutes or more off shows `(clock -10m)` after its name, and the manager
  warns once: "the clock of source "web07" is 10m0s behind the manager's ...".
- hcimig's own appliances (the boot image of a new VM or of a source started from it, and the
  collector) set their clock from the manager's when they reach it, and again when it drifts more than
  5 seconds, unless NTP keeps it; the line "set this appliance's clock from the manager's: ... -> ..."
  says so. The hardware clock of a new VM is not written.
- **The clock of a destination.** A new VM starts with the clock of the node it runs on, and the copied system with
  it. The boot image says what that clock shows. When it is more than a minute off, *Today* says so, once for the
  whole destination: "The clock of HCI "hci-bkk" is 4 min ahead of the manager's. New VMs start with it. Set a time
  server in HCI." The clock of a Windows VM can show local time while it copies: the line says "at least 4 min
  off" then. Do it before the first cutover. A system that has a time server sets itself right within minutes;
  one without keeps the wrong time, and hands it on to whoever asks it. The line goes by itself when the new VM
  that was started last shows the right time. After its cutover the new system says its own time (8.7a, "Its
  clock").
- **The manager's own clock** can be the wrong one, above all when the manager is a VM itself. When three or more
  source machines with the agent agree with each other and not with the manager, *Today* says that. Planned cutovers
  start by the manager's clock. Check the time where the manager runs. The manager's own VM (the image) has no time
  service: it starts with the clock of its node, so set a time server on that platform, then restart the VM.
- **A system that had its time from the old platform** has no other source of it on the new VM: Hyper-V gives its
  VMs the time unless that is switched off, and VMware Tools can. Give such a machine a time server before its
  cutover. hcimig does not switch on that the new platform sets the clock of its VMs: a system with a time server
  of its own would then have two.
- The clock of a running source is the customer's: hcimig reports it, never changes it. What to do:
  set its time right (NTP) if anything on it depends on the time. Copies, retries, codes and the
  manager's certificate do not depend on any machine's clock, so nothing fails because of it. VMware Tools
  can change it when a copy takes its snapshot and when it removes it: a first copy asks before that when the
  difference is more than a minute (section 12.4). From 5 seconds on the copy has a line about it in its record.

#### os-results.jsonl: which systems go through, across sites

Both bundles hold `os-results.jsonl`: one flat JSON line per machine that had a cutover
(`"kind":"migration"`) and, in the manager's bundle, per agent install (`"kind":"agent-install"`). No
names, addresses or MACs; the job id is the only identifier, so lines from many sites can be put side by
side to see which operating systems go through end to end and where the others stop.

- `kind`, `job`, `at` (the final pass's start), `state`.
- `source`: `platform` (what the reader is), `route` (vsphere, hyperv, nutanix, hci, agent), `path`
  (direct, relay), `destination` (hci, scp, manual).
- `os`: `name`, `kernel`, `arch`, `firmware` as the source's reader saw it.
- `adapt` (the final pass's adaptation): `done`, `seconds`, `system`, `os_id`, `os_version`, `os_name`,
  `edition`, `initramfs` ("dracut ok"), `virtio`, `network`, `tools_scheduled`, `not_adapted`,
  `warnings` and up to 10 `warn` lines (addresses and names masked).
- `new_vm`: `started`, `first_report_after_seconds` (from the new VM's start to its first tools report).
- `tools`: `platform` (the platform's state), `platform_seen_after_seconds`, `result` (the last report:
  start, try, ok, failed, gave-up; or `no-report`), `reports`, `first_report_after_seconds`, `tries`,
  `failed_tries`, `exit` (the vendor installer's), `stage`, `seconds`, `tls`, `installer`, `env` (what
  the guest said it is).
- `old_tools`: the old platform's guest tools in the copied system, one entry per product: `name`,
  `version`, `state` (scheduled, removing, removed, kept, manual, failed, off, not-reported), `why`
  (addresses and names masked), and from the uninstall at the first start `method` (edited, plain),
  `exit` (the vendor uninstaller's), `seconds`, `restart`, `net_changed`, `ps` (the PowerShell version
  the uninstall ran under). `old_tools_none`: the
  adaptation looked and found none. Neither: it did not say (an older boot image, or a system that was
  not adapted).
- `install` (kind agent-install): `how` (systemd, rc.local, windows-task), `ok`, `seen_after_seconds`,
  `replaced`, `reason` (the state when not seen), `version`, `env`.

### 12.2 Creating and starting the new VM

#### The new VM could not be created

- You see: status failed at `provision.create`, detail "the new VM could not be created: HCI task
  "create VM" (VM 4711): failed after 39s: ... What to do: ...". The machine's page is headed "The new
  VM could not be created" and the machine is under *Problems* in the lists with the cause "Create the
  new VM". Nothing was copied and the source was not touched. It is not tried again by itself: a refusal
  of the platform needs a person. (A datastore without room, and a platform that does not answer, are
  different: the machine waits in line and is looked at again by itself, see "Machines wait to be
  created".)
- Why: the platform refused (no room, memory not a multiple of 512 MB, a VM of that name exists, a
  permission, the license). The hint after "What to do:" names it.
- What to do: fix that on the platform, then **Try creating the VM again** (or *Start* for many;
  `hcimig ctl provision <job>`).
- **A half-made VM.** When the platform gave the VM an id and then reported a failure, it may have kept
  it; the detail adds "HCI may have kept a half-made VM (id 4711, named "...")". hcimig does not make a
  second VM next to it: creating again is refused until it is cleared, and the page's button is
  **Delete the half-made VM…** (`hcimig ctl remove-half-made <job> --yes`, action `remove-half-made`).
  hcimig looks first: if the platform no longer has a VM with that id, nothing is deleted; if the VM with
  that id has another name, it is refused and never deleted; otherwise it is deleted with its empty disks
  (in SCP: to the recycle bin). If the platform cannot be asked, the page offers "It is deleted: clear the
  note" for when you deleted it yourself (`--gone`): hcimig then deletes nothing. Removing the machine
  "with its new VM" clears a half-made VM in the same way.
- "HCI has not finished the new VM: HCI task still running after 1h40m0s, at 40 %, ...": the creation stood
  still for longer than hcimig waits: 10 minutes, and 10 more for each full TB of the disks (HCI needed 10
  minutes for a dynamic disk of 9 TB in the lab). Before that the record says how long HCI's task has been at
  the same point. Look at the task in HCI. When it has ended, press **Try creating the VM again**: the VM that
  HCI has made by then is looked for first, and used when it is complete.
- "datastore ... is the own disk of one node: HCI makes no VM there while it chooses the node itself, ...":
  said by the destination's check and before a creation. Choose a datastore that every node uses.

#### The processor is too old for the system

- You see: "this system does not start on this cluster: it needs a processor with ..., and no CPU model
  that has it runs on every node", and no VM is made. Or, once the new VM reported in: "the new VM's
  processor has no ...: this system needs it and will not start". Or, after the first copy: "this Linux
  will not start on its new VM: the VM's CPU model is too old for its programs": the new VM ran one small
  program of the copied system, and it said so itself.
- Why: Windows Server 2025, Windows 11 24H2 and the Red Hat family from release 9 on need instructions
  that old processors do not have, nor the old CPU models a platform can show to a VM. On HCI hcimig
  gives the new VM a model that has them whenever every node of the cluster runs one.
- What to do in the first case: choose a destination whose nodes are all newer. (A CPU model named in the
  destination's settings, parameter `cpu`, is used as it is.) In the second case (a VM made through SCP,
  or a model named in the destination): before the cutover, power the new VM off, give it a newer CPU
  model in its settings on the platform, then press **Start it from the boot image again**.

#### The new VM never reports in

- You see: cause "The new VM on hci-a was started but has not reported in: open its console on the
  platform", group Problems; in the job log "the new VM "..." was started 6m0s ago from the boot image
  and has not reported in (allowed: 5m0s)".
- Why: the boot image cannot reach the manager: no network card on the right network, no address
  (DHCP), a firewall, a network that admits only registered network cards (register the new VM's MAC
  address: sheet "Network cards" of the report's Excel file, 8.10), or the VM did not boot from the image. The time allowed is twice the longest a
  new VM took on this manager, at least 5 minutes.
- What to do: open the VM's console on HCI. The boot image's screen says what is missing.
- Network cards in several networks are no obstacle: the boot image uses the one over which the manager answers.
- Its network has no DHCP, or no way to the manager, and is to stay so: choose another network for the copies in the
  settings of the destination (5.8). hcimig then starts the new VM again by itself.
- A cutover had handed it to a tenant of SCP, and it copies once more (after **Go back**): it runs the boot image on
  the tenant's network. Where that has no way to the manager, give its network card another network in SCP, then press
  **Start it from the boot image again**.
- The menu shows **SETTINGS NOT USED** in red (the console: "THE SETTINGS OF THIS START ARE NOT
  USED." and the reason): the image refused its own settings and runs nothing (a manager address that
  is not `https://host:port`, a value that is not plain text, a boot medium it could not read, or two
  hcimig CDs or sticks after a compatibility start). Press **Start it from the boot image again** on the
  machine's page, so that it starts from the manager's current image; check the manager's address in
  its settings if the reason names it. An address typed on the menu (key 3) does not get it going: the
  machine stays in rescue mode, and a restart from the same image reads the same settings again.
- A **black screen with only a cursor** on a VM with **UEFI firmware and one core**: the boot image does
  not start on such a VM on HCI when its display adapter is **Cirrus** (HCI's UEFI firmware then leaves
  the kernel no memory below 1 MB, and it stops before the screen comes up). hcimig
  makes UEFI VMs with the Standard VGA adapter (and, as a second safeguard, with two cores while the
  boot image runs; the system gets its one core at cutover). For a VM made by an older manager, press **Start
  it from the boot image again**: it gets Standard VGA and two cores for the copy. A VM you made by
  hand: choose Standard VGA as its display adapter (or give it two cores for the copy).
- A migrated **UEFI system that stays in its boot loader** (Debian 12 and other systems with GRUB 2.06:
  `error: cannot allocate real mode pages`, then the boot menu for ever): the same cause, a UEFI VM
  with the Cirrus display adapter. Power the VM off, set its display adapter to Standard VGA on HCI
  (or on SCP: the VM's settings, graphics card), start it. hcimig sets this itself at cutover, on HCI
  and through SCP.
  A VM you made by hand keeps what you chose: the instructions for it name Standard VGA.
- A migrated system **runs but its console stays black** (it answers on the network): press Refresh on the
  console first, its picture can be old. Still black: power the VM off, choose another display adapter
  (Standard VGA for a recent Linux, Cirrus for Windows XP and Server 2003), start it. For machines still to
  be cut over, set **Display adapter after the cutover** under Settings; a test start shows the screen before
  the cutover. Remote Desktop and SSH do not depend on this adapter.
- If the VM is not running the boot image at all (it could not be started from it: "the new VM was
  created but could not be started from the boot image", or it was restarted into something else), press **Start it from
  the boot image again** on the machine's page. hcimig attaches its current boot image and restarts the
  VM; the machine waits for the VM again and takes it by itself when it reports in. The button is there
  for a VM that never reported in, for one that is silent long after its start, and for one that reported
  in and went silent (then the next copy compares both disks once in full; nothing is copied twice). It
  is not there for a VM a person made by hand (`manual` destination): start that one from its boot
  image yourself, from the file it had or a new download on the machine's page. It is taken back by
  itself 90 seconds after its last report. If it is not, its screen and the machine's page say why and
  what to do: two machines run, for example, or the VM is in another network now and needs a new
  download.

#### Machines wait to be created

- You see: "waits for its new VM to be created: place 12 of 300 in the line for hci-a, which takes 4
  creations at once", or "waits for room on hci-a: this VM may need up to 500.0 GiB, and datastore
  X has 3.7 TiB free, but new VMs whose first copy has not finished (2) may still write up to 16.8 TiB
  there. ...". The machine's page says "Waiting for datastore space" (or memory, or vCPUs).
- Why: the creation line, or the datastore or memory on HCI is full counting what is already promised.
  Disks count with their full size, not with the data in them, less what a running first copy has done:
  it is the worst case. Only VMs on the same datastore count. No setting of hcimig raises this limit.
- What to do: free space on HCI, or split the wave. Cause `destination-full:hci-a`.
- Or you see: "waits until HCI answers (hci-a): ... Nothing has failed: the new VM is created by itself
  once it does", and on the machines behind it "... on hci-a, which does not answer at the moment".
- Why: HCI (or SCP) did not answer for 3 minutes: its web service restarts, or the line to it is down.
  SCP can also be too busy to take the boot image ("Please try again later").
  One machine at a time asks again, about once a minute; the others wait behind it.
- A VM that was asked for and whose answer was lost is looked for before one is asked for again: by its
  id or its network addresses, through SCP also by a word in its description. It is used when it is
  complete; when it is not, the machine is failed with "may have kept a half-made VM" (see above).
  There is never a second VM beside it.
- After a restart of the manager in the middle of a creation it goes on by itself, also for a VM that you
  ordered with **Create the new VM**: "waits until HCI has finished the new VM it was asked for at 15:04 (id
  4711, its task is at 40 %)". HCI is asked how far its task is; when that failed, the machine says why. A
  VM that was made and not started yet is started.
- SCP may show such a VM only minutes later (seen: nearly 5), so its machine waits up to 10
  minutes, with the time on its row, and the others go on: "waits until SCP shows the new VM it was asked
  for at 15:04. It may need until 15:14, and only then is another one asked for".
- What to do: nothing, when HCI's own web console opens again. If it does not, look at the HCI and at
  the network between it and the manager.

#### Lines on a new VM that look like errors but are not

- "connection test from ..." and "a connection closed without being used" (debug): the manager or a
  collector tested the port. Nothing to do.
- "refused a connection from ...": a program that does not know the job's token. Something else on the
  network tried the port.
- "this new VM has not reached the manager's relay at … for …. A copy still works when the source can
  reach this VM directly; if it cannot, open TCP port 7443 from this VM to the manager in the firewall"
  (said once, after a minute): open the port when the source cannot reach the new VM directly.

### 12.3 Agents, readers, the collector and the Hyper-V host

#### The agent cannot enroll, or "does not match the pinned fingerprint"

- You see on the source (`hcimig logs`, or `agent.log`): "the manager certificate does not match the
  pinned fingerprint", or enrollment refused; on the manager, step `api.tls` "admin listener: ... bad
  certificate: a program at that address refused this manager's certificate".
- Why: the agent was started with the address and fingerprint of a manager whose certificate has
  changed since (a new data disk, a restore), or of another manager.
- What to do: start the agent again with the address and fingerprint the console shows now
  (*Add machine*). Do not turn the check off.

#### The source was set back to a snapshot, or a copy of it was started

- You see: the source is in Problems with "a machine that is this source as it was before the copy that
  ended at <time> asks to sign in". Or its record says "a copy that this manager did not order was
  refused", or "a copy that this manager did not order wrote to the new VM".
- Why: an agent inside its machine gets a new secret after each copy. A machine that was set back to a
  snapshot or restored from a backup holds an earlier one, and so does a clone or a test restore that
  somebody started. The manager cannot tell which of them is the source, and lets none of them in. One
  that wakes up with its memory even goes on with the copy that ran at that time. The relay and the new VM
  refuse that: only the copy that the manager has under way can write.
- What to do: if it is the source, run the install command on it again (*Add machine*). The migration goes
  on with the same new VM, and the next copy compares everything. If it is a clone, switch it off or
  remove the agent there. After a cutover it can also be the new VM, with the agent that came over with
  the disks: remove the agent there. The agent's own log names which one it is, or both when the manager
  cannot tell.
- "... wrote to the new VM": the new VM runs a boot image from before 2026-12-25, and the source reached
  it directly. The new VM holds a mixture of two states of the source. The migration no longer counts as
  copied, and a copy that compares everything starts by itself. Until it has ended well no test VM is made
  from this new VM, and it is not started from its own disk.
- With such an older new VM the manager does not see a session that came during the next copy or just
  before it. After you set such a source back, choose *Compare every block* (under **More**) before its cutover.
- A clone that was made while a copy ran, and that wakes up during that same copy, cannot be told from
  the source. Do not start a clone on a network that reaches the manager or the new VM while a copy runs.

#### The install command says that programs may not run in this folder

- You see: "Permission denied" or "Operation not permitted", then "hcimig: programs may not run in this
  folder", and the command ends with status 126. Nothing was installed; the downloaded `hcimig-agent`
  stays in the folder. Or, in Problems: "this server refuses to run /usr/local/sbin/hcimig", with the
  reason.
- Why: a control of a hardened server, for root too. The folder is on a file system mounted `noexec`
  (common for `/home` and `/tmp`), or `fapolicyd` runs (RHEL and its relatives with a STIG profile) and
  lets only programs run that it trusts, or KYSEC on a Kylin is set to enforcing and does the same.
- What to do, as root in that folder. The second line is for `fapolicyd` only, the third for KYSEC only;
  the code and the address are the ones in the install command:

  ```sh
  install -m 755 hcimig-agent /usr/local/sbin/hcimig
  fapolicyd-cli --file add /usr/local/sbin/hcimig && fapolicyd-cli --update
  kysec_set -n exectl -v trusted /usr/local/sbin/hcimig
  env HCIMIG_ENROLL=<code> /usr/local/sbin/hcimig agent --manager '<address>'
  ```

  hcimig changes nothing in these controls. The KYSEC line has not been tried on a Kylin by the project.
  The first start of the new VM runs scripts that hcimig put there, which an enforcing KYSEC may refuse
  too: set it to its permissive mode for the time of the move.
- For an allow list: the only program is `/usr/local/sbin/hcimig`; `sha256sum` of it is the value to enter.
  An update of the agent is another program with another value: it is refused until it is allowed too, and
  the agent goes on with the version it has.
- For a narrow `sudo` rule: allow `/usr/local/sbin/hcimig agent *`, and give the code as `--enroll <code>`
  in place of the variable, which `sudo` does not pass on.

#### Windows does not run the program of the install command

- You see: the install command ends with "This program is blocked by group policy" or "An Application
  Control policy has blocked this file", or Smart App Control says that it blocked an app. Nothing was
  installed.
- Why: this Windows runs only programs that are allowed, and hcimig's carry no publisher's signature.
- What to do: have it allowed by those who look after that control. What to allow for each kind is in
  [security.md](security.md), section 6.

#### The agent's service never reached the manager

- You see: the source is in Problems with "Installed, but its service has not reached the manager",
  step `agent.install-failed` in its trail, and on the machine the install command said "its service
  ... has not reached the manager" and ended with status 1.
- Why: the install command now waits until the service it left registers with the manager (it says
  "installed" only then). There is no short deadline: it prints one "still waiting" line when it takes
  longer than usual and gives up after 10 minutes. Two causes were seen on the test lab: SELinux confining
  the service so it could not connect, and a Windows startup task that never started.
- What to do: read the evidence in the event (or the node's `install.text`): `systemctl status` and
  the journal, or the Task Scheduler's own listing of the task (in the system's language), the
  service's last log lines, and the last SELinux denial when there is one. Fix that on the machine,
  then run the install command again. "unconfirmed" means the manager could not be asked; the service
  may be fine: look at the machine in the console. A service that arrives later clears the problem.

#### A VM read through a Hyper-V host or a collector whose reader is not reporting in

- You see, for a VM whose host or collector reports in: "the reader of <VM> is started on the Hyper-V host
  "<host>" again" (or "... on the collector "<name>" again") in the machine's record, when it is set up,
  when a copy is asked for, or when a batch finds it already added (the batch lists it with that line). A
  copy asked for then waits: "... : the copy starts when it reports in", and starts by itself once the
  reader reports in (usually within a minute). If it does not within 15 minutes the machine says so;
  look at hcimig on that host or collector, then copy again.
- You see, when the host or collector does not report in either: "the reader of this VM runs on the
  Hyper-V host "<host>", which is not reporting in: check that it is on and that hcimig runs on it", as a warning when the machine is
  set up (its new VM can be made all the same, and nothing is copied to it until the reader reports in) and as
  the answer to a copy. Nothing is to be started on the source: start the host agent service (or the
  collector VM) again.

#### A Hyper-V VM is on another host now

- You see: "waits: the VM is on another Hyper-V host now — trying again at 14:05 (1 of 8). ... the VM is not
  on this host any more: its cluster runs it on HV02 now". Then in the machine's record: "the VM is on the
  Hyper-V host "HV02" now (it was on "HV01"): this migration goes on there, with the same new VM".
- Why: a failover cluster moved the VM (an update of its nodes, balancing, maintenance), or a person moved it.
- What to do: nothing when hcimig's Hyper-V host agent runs on the new host too. When a copy is to start and
  the old host's list no longer has the VM and exactly one other host's list has it, the reader is started
  there and the migration goes on. The first copy after a move compares whole disks and sends what
  differs; a cutover asked for before it makes that copy first, while the source keeps running.
  Otherwise run the command of *Add a machine → Hyper-V VM* on the host that has the VM now, then copy
  again. Adding the VM on that host goes on with the same migration too; it does not make a second one.
  Best is to install the host agent on every node of a cluster before the first copy (9.4: one command
  for all nodes).
- Not followed by itself: a VM whose old host does not report in, a VM that two other hosts list (an import
  that kept the id), and the copy that Hyper-V Replica keeps. An account that may not use the new host's
  connection is told that an administrator gives it.
- A checkpoint that a copy left on the VM when it moved goes with it. The next copy removes it.

#### A reader ended, or was stopped by the system

- You see: on a machine or its connection "the reader was stopped by the system, as a rule because the
  machine it runs on is out of memory"; or, in the connection's record, "agentless source for VM ... ended
  (...): it is started again in 5s".
- Why: a reader is one program per VM, on the collector, on the Hyper-V host or, without a collector, on
  the manager itself. When memory runs out there, the kernel ends one of the readers; the others and the
  service go on.
- What to do: nothing at first. The reader is started again by itself after 5 seconds, then after pauses
  that double up to 5 minutes, and the copy it ran is tried again. If readers are stopped again and again,
  give the collector (or the manager's machine) more memory, or let fewer copies run at once through that
  site (Settings, "Copies at once from one other site").
- A reader whose sign-in the platform refused is not started again and again (that locks accounts out):
  sign in again on the connection's card.

#### A VM cannot be read: "VM NOT FOUND"

- You see: on the card of a connection "hcimig could not read web01", and under it "VM NOT FOUND: SCP
  https://...: it has no VM with the id ..." (or the same of vSphere, Nutanix or the Hyper-V host).
- Why: the platform answers, and says that it does not have this VM. It was deleted there, or, on Hyper-V, it
  runs on another host now.
- What to do: if the VM is gone for good, take the machine off the list (*Forget*, or *Remove* when it has a
  migration): hcimig then stops asking for it. If it is back, add it again on the connection's card, or start
  its copy: it is then looked for at once. On Hyper-V, when a copy is to start, hcimig finds the VM on the host
  that has it now ("A Hyper-V VM is on another host now", above).
- Without that, hcimig goes on asking: after 5 seconds at first, then after pauses that double, up to an hour
  (5 minutes for any other failure). It asks for the VM's id alone, never for the list of all VMs.

#### VMs wait to be read: no memory for another reader

- You see: on a VM in the connection's card, or as the answer when it is added, "no memory for another reader
  on the collector hcimig-collector-1a2b: 1010 of 3921 MiB are free, and 980 MiB of that are kept for the
  copies. ...". The same with "on the manager" for VMs that are read without a collector.
- Why: every VM that is read has a program of its own (section 2.1). hcimig starts no more of them than there
  is memory for, so that the kernel does not end one in the middle of a copy. Only a VM that was never read
  waits, and the source of a finished machine that you removed from the list (it is read again, so that it can
  be set up anew). Every other VM that was read before is read again at once, whatever is free: after an update
  or a restart of the manager or the collector, when its reader ended by itself in a cutover, and when you go
  back.
- What to do: nothing, when other machines are finished soon: the reader of a machine ends an hour after its
  migration, and the next one starts by itself. Otherwise give the collector more memory: when no copy runs
  through it, shut its VM down, change the memory on its platform and start it. It reports in by itself, gets
  its VMs again, and an update keeps the size. For VMs the manager reads itself: give the manager more memory,
  or put a collector at the site. A VM that was refused when it was added is added again then.

#### The collector is offline

- You see: cause "The collector or Hyper-V host col-north is not reporting in"; adding a VM says
  "the collector col-north is being updated; add the VM again when it reports in (a few minutes)" when
  it is in an update.
- What to do: open the collector VM's console in vSphere; the menu shows network status. When it
  restarts, nothing has to be done: the manager sends it its VMs again and cut-short copies continue.
- A Hyper-V host: on the host, look at the task `hcimig-hyperv-host` in Task Scheduler (it should be
  running) and at its log in `C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`. A host agent
  started with `--foreground` runs only while its window is open.

#### A Hyper-V host says "run the install command again on the host"

- You see: on the host's card and in its connection's check, "run the install command again on the
  host: this build is older than the manager and cannot update itself".
- Why: the host service's build is too old to update itself, or it runs in a window (`--foreground`).
- What to do: run the install command of *Add a machine → Hyper-V VM* again on the host, in PowerShell as
  Administrator. It keeps the host's identity; copies running at that moment end and are tried again
  (section 9.4).

#### The host check lists "Checkpoints left by hcimig"

- You see: the host's check has this line, with a VM, a time and a size. Or a copy's record says that a
  recovery checkpoint "is probably hcimig's".
- Why: a reader was ended by force while it copied, or the VM went to another node of its cluster while
  it was read. *Probably*: Hyper-V took longer over the checkpoint than hcimig waits, and does not say
  any more what it made.
- What to do: when no copy of that VM runs, `hcimig ctl check <connection> --remove-left-over`. For one
  that is probably hcimig's, look that no backup of the VM is running, and run the PowerShell line of the
  check on the host. Do not delete `.avhdx` files by hand: the VM's disk is not complete without them.

#### The host check lists reference points "left over from an earlier copy or job"

- You see: the host's check, line "Reference points kept by hcimig", says "left over from an earlier
  copy or job: 3 reference points on VM … (jobs …), not in hcimig's record".
- Why: Hyper-V holds reference points with hcimig's name that hcimig's record does not hold: from jobs
  removed while their host was away, or made by an older build.
- What to do: `hcimig ctl check <connection> --remove-left-over`. Only points with hcimig's name are
  removed; those of other products stay. The check then says what it removed (section 9.4).

#### A batch has refused VMs

- You see: item `reason` "reading this VM did not begin within 10 min".
- Why: the reader on the collector (or the manager) could not start or reach the VM.
- What to do: check the collector (`hcimig ctl collector status vc-north`); send the same batch again,
  only what is missing is added.
- You see: "no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine
  goes to". What to do: section 5.5.

### 12.4 Copies

#### Many machines say "Waiting for its turn"

- You see: "this copy waits its turn: "web07" is being copied from the same host (esx-07), which takes 1
  at once (...). It starts by itself" or "waits its turn: datastore ... takes 4 at once; place 3 of 40 in
  its line".
- Why: a gate is full (section 2.2). On a busy host the manager keeps one copy at a time on purpose.
- What to do: usually nothing. Is one machine urgent, start its copy ahead of the line: the button on
  its page, or `hcimig ctl sync web01 now`. For all of them look at *Settings → Copies at once per host*.
  Spread waves over more hosts. Raise a ceiling only if the customer agrees.
- A machine that does not report in when its turn comes (it is restarted, its site has no line, its reader is
  started again) keeps its place: the next one goes first, and its copy starts by itself when it is back.
- "Waiting until 04:00" is something else: the copy waits for a time in which it may run, or for its start time
  (8.6, "Times and speed").
- A line that names a speed limit ("the limit of 50 Mbit/s for vcenter-1"): so many copies share it already that one
  more would leave each of them too little. They take turns.

#### A try was taken back

- You see (job log, step `copy.pace`): "with 2 copies at once host esx-07 delivered 60 MB/s in total
  (55 MB/s with 1) and answered 80% slower ..." and the copy goes back to waiting.
- Why: one more copy did not pay, or made the host slower.
- What to do: nothing. The next try is in 30 minutes or later.

#### One copy a day is many times larger than the others

- You see: most copies of a machine bring a few hundred MB, and every night one brings 40 GB.
- Why: a job on that machine writes large files anew: a backup to a disk of its own, a packed database folder, a
  rebuild of the indexes.
- What to do: nothing for the length of the outage. What the job wrote is copied before the final copy, while the
  source runs (section 6). But plan the cutover for a time before the job: after it, that copy can take longer than the
  hour for which a planned cutover waits.
- To see which files they are, on Windows (PowerShell):
  `Get-ChildItem D:\ -Recurse -Force -ErrorAction SilentlyContinue | Where-Object { $_.Length -gt 100MB -and $_.LastWriteTime -gt (Get-Date).AddDays(-1) } | Select-Object FullName, Length, LastWriteTime`,
  on Linux: `find / -xdev -type f -size +100M -mtime -1 -exec ls -lh {} +`. A database file that is open can show an
  older time.
- When these copies take too long over a slow link: let the job write to another server until the move. Or set a time
  without copies that covers the job (8.6, "Times and speed"): then one copy after it brings the result, instead of
  one during it and one after it.

#### "Connection lost" on a copy

- You see: "connection lost — trying again at 23:15 (2 of 5)", later "(try 6; it is not given up)".
- Why: a network cause (reset, timeout, relay), or the platform that a VM is read from does not
  answer (its services restart). The manager retries after 1, 2, 5, 10, 15 minutes.
  Blocks already written stay.
- Before that the source tries by itself to get through again, about once a minute and 20 times in a row, also at
  each of those tries. The machine's page says meanwhile "This copy stands still", which address the source does
  not reach and since when; `hcimig ctl jobs` says the same. Look at the network and the firewalls between the
  source and that address (TCP 7443).
- With the data path "Direct, or via the manager if needed" the copy goes on another way after about a minute, when
  the new VM answers there: at another address of it, or through the manager.
- When these 5 tries are over, a copy that no cutover waits for is tried every hour by itself, until data gets
  through. The machine is listed among those with a problem meanwhile, and one notification is sent; both come
  sooner when nothing got through for an hour, or for 10 minutes where a cutover waits for it. A cutover
  is given up after the 5 tries and waits for you.
- A copy that no cutover waits for spends no try while its machine does not report in (it is shut down or
  restarted, its site has no line). It goes back to its place in the line and starts by itself when the machine is
  back, however long that takes. A copy that you order meanwhile waits in the same way.
- A machine whose "Data path" is "Direct only" and whose new VM is not reached at all: before any data went that
  way, nothing is tried by itself, because a person has to open port 7443 first or choose another data path.
  Once data has gone through, its line is tried again like any other.
- A machine that is copied by its agent and went down in the middle of its copy three times in a row, with
  nobody shutting it down, is not copied again by itself when the copy had just begun or got no further: the
  load of the copy may be what brings it down. Look for disk and driver errors in its system log, then start
  the copy again.
- When the final copy of a cutover broke off and the source's record of what it wrote was lost with it (its
  agent was started again), a copy that compares the whole disks comes first, while the source runs, and
  the final copy follows. The 5 tries count over these copies.
- A source that does not report for 3 minutes during the final copy of a cutover counts as lost, and may have
  ended that copy well all the same. When it reports again, the cutover goes on from that copy only when the
  source was held since as planned: off or off its network, the chosen services stopped, its writes still
  paused, its network still shut. The record then says "the source reports again". Not when hcimig, or its
  agent, had put any of that back, and not when a source that nothing holds has worked on for more than
  30 minutes: a new final copy is made, by the next automatic try or when you cut over again.
- **Cancel this cutover**, **Stop retrying**, a pause, a copy you ask for, or another time for the cutover ends a
  cutover that is tried again by itself. A final copy that ends on the source after that starts nothing.
- Before that, inside one copy, the source connects again by itself: up to 20 tries in a row that bring
  nothing new to the new VM, with pauses from 5 seconds to a minute. A try that brought more of the disk
  across starts the count again, so a long copy over a line that drops now and then is not ended by the
  number of drops. Blocks that arrived are not sent again, and the copy's figures ("changed", "on the
  wire") cover all its stretches. Lines a machine wrote while it could not reach the manager appear in
  the record with the time they were written.
- What to do: wait. When all 5 tries failed, look for what is in the way: as a rule the link between the source,
  the new VM and the manager. The copy then goes on at its next try, or at once with **Try again now**. A cutover
  you order again.

#### The page says that the PC may be asleep or switched off

- You see: "The PC does not answer. It may be asleep or switched off", on a Windows 7 to 11 that is copied by
  its agent. The list says that the machine waits for the PC.
- Why: it stopped reporting during a copy, or before its copy could begin. While a copy runs, waits its turn
  or is tried again later, the agent asks Windows not to go to sleep by itself, but a closed lid, an empty
  battery or somebody who switches the PC off still ends it.
- What to do: nothing. The copy waits as long as it takes and goes on by itself when the PC is back; what was
  copied stays. For a copy overnight leave the PC switched on, the lid open and the power supply connected;
  the copy's record has a line when the PC runs on its battery.
- A copy whose turn in the line comes while the PC does not answer keeps its place: the next machine goes
  first, and the PC's copy starts by itself when it is back.
- A PC that went down in the middle of its copy three times in a row, with nobody restarting it, and whose copy
  had just begun or got no further, is not copied again by itself: the load of the copy may be what brings it
  down. Look for disk and driver errors in its event log, then start the copy again. Restarts by a person or for
  updates do not count.
- A cutover does not wait like that. It is tried again a few times, as after a lost connection, and then a
  person decides. Between two copies the PC may sleep: a planned copy or cutover does not wake it up.

#### The platform gives no port to read a disk (Sangfor SCP or HCI as a source)

- You see: "the platform gives no port to read this disk (…), and gave one for disk ide0 right after: it is
  this disk", or "another program is at work on this machine: the platform gave no port to read this disk
  within 5m0s (…)".
- Why: the platform hands a shared disk, a physical disk or a USB disk to no reader from outside. Or it
  serves as many disks as it may at once: by default 10 of one datastore and 16 on one node, for hcimig, a
  backup product and other readers together.
- What to do: for the first message, leave that disk out (**Disks to copy**) and copy again; move what is on
  it another way. For the second one nothing: the copy is tried again by itself. If it stays, look whether
  *Agentless backup data transfer service* is enabled in HCI (*System > Port Management*), what else
  reads from the cluster, and whether the limit can be raised there.

#### A copy ended because its reader went away

- You see: "the reader was restarted while the copy ran (it reported in again from ...)", or "the copy
  stopped: the new VM ended its session (...) and the reader has sent nothing for ...".
- Also: "the reader was started anew while the new VM finished this copy, so nobody reported its end",
  or "the reader says that it runs no copy, and did not report how this one ended".
- Or: "the program that reads the source was started anew before it had taken the order for this copy, so
  nobody had begun it": the source was restarting while the copy was ordered. It is ordered again at once.
- Why: the reader restarted, or the new VM dropped the session.
- What to do: nothing when the cause is the connection; automatic tries start the pass again. A cutover
  whose reader restarted while the new VM adapted the copied system goes on when that is through: the same
  final copy is asked for once more, and the new VM answers that it has it. Nothing is copied or adapted
  a second time. The record still counts from the moment of the first final copy.

#### A machine waits for free space on its source datastore

- You see: "waits: its source datastore is short of free space — trying again at 02:15 (2 of 6). ...
  datastore "ds-prod-01" has 30.0 GiB free of 1000.0 GiB; hcimig keeps 50.0 GiB free on it (5 % of it,
  at least 10 GiB) ...". In the trail: step `source.space`, failed, with `store`, `free`, `capacity`,
  `floor` and, for a copy that was ended on the forecast, `lost_per_min`; for one that was ended because
  merging its checkpoint could fill the volume, `merge_can_need`.
- Why: the copy of a running VM takes a snapshot (Hyper-V: a checkpoint) that grows on that datastore.
  hcimig takes none, and gives up the one it holds, before the datastore is full (section 2.2).
- What to do: nothing at first; it is tried again by itself for most of a day (15 min, 30 min, 1 h, 2 h,
  4 h, 8 h), and from the first of these waits again after each copy that got on. If it keeps waiting, free space on that datastore (old snapshots of other machines are the
  usual cause), move the VM to a datastore with room, or lower the floor in *Settings > Copying and
  cutover > Ceilings for large sites*. **Try again now** does it at once. A cutover that ended this way did
  not happen: cut over again when there is room.
- If the step has `numbers_may_be_old`: the account of the connection may not refresh a datastore's
  numbers; vCenter's own are up to half an hour old.

#### A machine waits for another program on its source

- You see: "waits: another program is at work on the source — trying again at 02:15 (2 of 9). ... VM
  "db01" has a snapshot that is not hcimig's ("...", taken 2026-12-24 01:10 UTC), as a backup makes one
  while it runs ...". The failed step is `source.held`. When it is Hyper-V itself: "waits: Hyper-V is still
  merging a checkpoint of this VM — trying again at 02:15 (2 of 9). ...".
- Why: a VMware VM with a snapshot that hcimig did not make and that is younger than a day is not read:
  it is taken as a backup at work. On a Windows machine with the agent it is the final copy that says this
  ("it is making its shadow copy (a backup?), and Windows makes one at a time"); an ordinary copy waits
  up to 20 minutes inside itself. A Hyper-V VM is read beside another program's checkpoint. It waits while
  Hyper-V merges the files of a removed checkpoint, because they cannot be read until that is done, and when
  Hyper-V refuses the copy's checkpoint while it backs up, exports or moves the VM. A cutover waits when
  Hyper-V is at any of these, or the VM has a recovery checkpoint younger than a day that is not hcimig's.
- What to do: nothing while the backup or the merge runs. The copy is tried again by itself for about 11
  hours (5, 10, 15, 30 min, 1 h, 1 h, 2 h, 2 h, 4 h), and sooner when a planned cutover waits for it
  (section 6). If nothing runs that will remove the snapshot, delete it in vSphere, then **Try again now**. For a
  recovery checkpoint the message holds the PowerShell line that removes it: Hyper-V Manager has no *Delete*
  for that kind. **Stop retrying** ends the wait.
- When it happens every night: set a time without copies (8.6, "Times and speed"). Then the copies are out of the way
  before the backup starts.
- A cutover waits as well, for an hour (ten tries), and the source keeps serving meanwhile: its reader looks
  for the other program before the source is shut down or taken off the network, or its services are
  stopped. When it waited for more than ten minutes, what the source wrote meanwhile is copied first, and the
  final copy follows. If the other program turns up after that, the cutover ends and the source is put back.
- A VMware VM is waited for as well while a task takes or removes a snapshot of it, merges its disk files,
  clones it or moves it, and while a backup product has the snapshot call switched off. The files of a
  removed snapshot can take hours to merge on a busy server. When VMware could not merge them, backup
  products try again by themselves; if nothing has by the last try, the machine stays with the advice: on
  the VM in vSphere, *Snapshots*, *Consolidate*, then **Try again**.
- On Hyper-V a merge is waited for 5 minutes within the copy, then as above. It can be the merge of hcimig's
  own checkpoint: after a first copy of many hours it may take hours too, and that copy ends when it has
  waited 30 minutes for it. The next copy, or the cutover, begins when the merge is over.
- A VM on SCP is waited for while SCP backs it up itself: first 30 minutes within the copy, then as above. A
  cutover does not switch the VM off while such a backup runs.
- A snapshot older than a day was made to stay. The VM is not waited for and is copied with it
  (section 2.2).

#### The first copy waits for a person: the clock of the VM's host differs from hcimig's

- You see: "the first copy of "db01" waits for a person: the clock of its host esx07.example is 1 h 5 min
  behind this computer's (the host says ..., this computer ...) ...". The failed step is `source.clock`.
- Why: VMware Tools can set the clock of a running VM to its ESXi host's time when a snapshot is taken and
  again when it is removed, forward or backward, also when the periodic synchronization is off. A copy does
  both. Measured on ESXi 6.5 with a host that was ahead: Ubuntu 22.04 (systemd-timesyncd) put its clock right in
  less than a second, Windows Server 2016 after 19 seconds, CentOS 7 (chronyd) only when chronyd was started
  again. The machines of a domain follow their domain controller. So the reader compares the two clocks before
  the first copy. More than a minute apart, nothing is done to the VM.
- Best: set the clock that is wrong. The host's: set it, or its time server, in vSphere; that cures all VMs of
  the host. The reader's (the manager's; a collector takes the time from it): set the manager's. Then **Try
  again**. A machine that is copied on a schedule looks again by itself.
- Or put these seven settings into the VM (its configuration parameters; `extraConfig` in the API), each = 0:
  `time.synchronize.continue`, `time.synchronize.restore`, `time.synchronize.resume.disk`,
  `time.synchronize.resume.host`, `time.synchronize.shrink`, `time.synchronize.tools.startup`,
  `time.synchronize.tools.enable` (VMware KB 1189). With them the clock stood still on ESXi 6.5, at the start of
  a copy and at its end. Set through the API they count at once, also in a VM that runs; whether the vSphere
  Client changes them while the VM runs was not tried. hcimig sees them and does not ask. It never sets them.
- vSphere 7.0 U1 and later also has an option for it: *Synchronize at startup and resume* (the VM's *Edit
  Settings*, *VM Options*, *VMware Tools*). Where it is off hcimig does not ask either. Not tried on a real host.
- **Copy anyway** copies the VM as it is: `hcimig ctl accept-clock <job>`, or all that wait for this:
  `hcimig ctl act accept-clock --cause failed:source.clock --yes`. Your name and the time are recorded. Later
  copies and the cutover do not ask again: each writes a line in the record. Put the VM's clock right when the
  copy has ended, not while it runs: at its end the clock is set once more.
- Nobody is asked about a VM that is off or has no VMware Tools running, nor when the host's clock cannot
  be read.

#### "The platform did not remove snapshot ... after a copy: it grows on the source"

- Why: at the end of a copy the platform refused to remove hcimig's snapshot, checkpoint or the like, or
  could not merge the disks (another task holds the VM, a full datastore, a lost connection).
- What hcimig does: it tries again after 5, 20 and 50 minutes, then less often, at least every six hours,
  and with the next copy, also after the cutover. When it is gone, however it went, the line goes away.
- What to do: nothing at first. After about two hours of tries a notification says so: look on the
  platform what holds the VM, or remove the named snapshot there. **Try again now** (machine page,
  *Clean up*; `hcimig ctl tidy-source <job>`) has the reader look at once. When the reader is gone for
  good, remove it by hand and choose **It is gone** (`--gone`).
- VMware: what holds a disk file is mostly a backup proxy, a VM to which a backup product attached the disk
  and which still has it. hcimig names the other VM that uses the disk. If that VM is a proxy that no longer
  reads the disk, take the disk off it in vSphere **without** deleting its files. hcimig does not try while a
  task changes the VM's files, or while another product's snapshot younger than a day is on it.
- While another VM uses a disk, VMware's change tracking of it may not answer either. **Reset change
  tracking** is not carried out then: free the disk first.

#### The check of a Nutanix connection says "What hcimig still has there for VMs it no longer reads"

- Why: when a VM is no longer read, hcimig takes it out of its protection domain and deletes the domain.
  Nutanix does not delete a domain that holds somebody else's snapshot, and a backup product keeps its
  snapshots of a VM in the domain the VM is in. hcimig never deletes those.
- What hcimig does: the VM is out of the domain, so a policy can protect it. The domain is tried again
  once a day until it is gone, also after a restart of the manager. The line names the domain and the end
  of the last snapshot in it.
- What to do: nothing, when the line is an ordinary one. When it is a warning, the cluster refuses hcimig
  (a changed password, a role that was taken away): sign in to the connection again, or delete what the
  line names in Prism. Keep the connection until the line has gone: its sign-in is what hcimig deletes
  with.

#### A copy says "hcimig's snapshot was deleted by somebody else while its disks were being read"

- Why: "Delete All" in the VM's snapshot manager, or a clean-up job, removed hcimig's snapshot during the
  copy. VMware then merged newer data into the files being read.
- What to do: after an ordinary copy nothing: a line in the record says it, and the next copy brings every
  block written since. A final copy fails for it, and nothing was switched: cut over again.

#### A Hyper-V copy compares the disks whole: "reference point … is no longer on this host"

- You see, in a Hyper-V copy's first lines: "reference point … is no longer on this host (removed
  outside hcimig?): this copy compares the disks whole", or "whether reference point … is still on this
  host could not be asked (…): this copy compares the disks whole".
- Why: before a copy goes by a reference point (the last good copy's, or a paused copy's), Hyper-V is
  asked whether the VM still has it. Something outside hcimig removed it (a backup product, a person in
  Hyper-V Manager), or Hyper-V could not answer.
- What to do: nothing; this copy reads the disks whole and keeps a new reference point, so the next copy
  is short again. If it keeps happening, look at what removes reference points or checkpoints on the
  host.

#### Hyper-V's log shows the errors 18012 and 18016 for a VM

- You see, in the host's log *Hyper-V-VMMS / Admin* at the time of a copy: "Checkpoint operation for '...'
  failed" (18012) and "Production checkpoints cannot be created for '...'" (18016). The copy went on, and
  its record says "crash-consistent".
- Why: hcimig asks for a checkpoint that the guest helps with. A Linux in which Hyper-V's daemons do not run
  cannot help (package `hyperv-daemons`; some distributions name it differently), nor can a guest that is
  still starting. The checkpoint is then taken without the guest: the disks are as after a power loss, which
  a journaling file system and a database recover from at their next start.
- What to do: nothing. Such a Linux is asked at its first copy, at the final copy, and once more after hcimig
  was started again on the host, not at every copy. If you want its help, install the package and start its
  backup service (`hv_vss_daemon`): the next copy asks for it again.

#### Parts of the source could not be read

- You see: "4 MB of the source could not be read", with "the copy of 14:05 wrote zeros there on the new VM.
  The next copy reads these places again". hcimig refuses a cutover while this stands.
- Why: places of the source disk that cannot be read, while the rest of it can. Each was read three
  times, the last time after the disk had answered elsewhere. A storage that is away for a moment (a path
  that fails over) is not this: the copy waits for it, for up to a minute, and says so ("the source disk
  does not answer ...: waiting for it", then "the source answers again after 2.3s: ... nothing is missing").
- The next copy reads what was written since and, once more, the blocks with these places, not the whole
  source. A place that can be read by then is copied, and the note goes away when none is left. (With more
  than 1024 such areas, or an agent of an earlier release, the text says "the whole source".) A place that
  went bad after it had been copied, and was not written since, is not missing: the new VM keeps what it
  has, and the record says "the check block at offset ... can no longer be read".
- What to do: check the source's storage. A cutover with the error left needs your explicit choice.

#### A block on the new VM is not what a copy wrote there

- You see: "/dev/vda: the block at offset ... is not what a copy wrote there, although the disk had taken it.
  The next copy sends it again", in the machine's record.
- Why: between two copies the new VM reads back what was written to its disks. The storage it is on lost or
  changed that block after it had confirmed it (or the new VM's memory is faulty). It was read twice.
- What to do: nothing for this machine: the next copy, also the final one of a cutover, sends the block
  again. Look at the storage of the destination: other VMs on it may have lost data too.
- "/dev/vda: the block at offset ... cannot be read (...): the source sends it again" is the same for a
  place that gives an error instead of data: writing it can put it right. Up to 32 such blocks of a disk are
  sent again; with more the copy ends with that error. A final copy reads them once more before it adapts the
  new VM, and ends with "the new VM's disk has a place that cannot be read, not even after it was written
  again" when one stays like that. Nothing was switched then: put the storage right first.

#### The source disk stopped answering during the copy

- You see: "waits: the source is opened anew — trying again at 14:05 (1 of 8). the source disk stopped
  answering during the copy (at 48.2 GiB: what was read moments before can no longer be read) ... Nothing
  was replaced by zeros". On a Windows machine with the agent it names the volume: "the
  shadow copy of D: can no longer be read".
- Why: not one bad place but the whole disk, or everything that is read from one shadow copy: the
  snapshot, shadow copy or checkpoint the copy read from was removed while it ran, or the device did not
  answer for a minute. Windows drops a volume's shadow copies by itself when their storage area is full or
  cannot grow as fast as the machine writes (System log, source `volsnap`, events 36 and 25).
- What to do: nothing. The manager tries again by itself, and that copy opens the source anew and goes on
  where this one stopped (when the source's record says what was written since). In a cutover whose source
  is off already it is tried twice within two minutes; then the source is started again. If it keeps
  happening, look at what removes snapshots or checkpoints on the source (a backup product, a clean-up job).
- A Nutanix VM read over iSCSI: "A controller VM of the cluster restarted or cannot be reached from here any
  more, and none took its place". A controller VM that restarts (each does once in an AOS upgrade) does not
  end a copy: the reader signs in again at the Data Services IP for up to 3 minutes, then opens the same
  snapshot through a new volume group, and goes on at the same place (log: "logged in to ... again at ...,
  17s after the connection was lost"). While an upgrade runs the machine's notes say "the cluster is being
  upgraded": plan the cutover after it.
- A read that is neither answered nor refused: "the source has not answered a read of disk 0 for 3m0s: the
  copy waits, and goes on by itself when the answer comes". The request is stuck in the storage or in a driver
  of the machine that reads it, and no program can take it back: a copy that is stopped then waits for it too,
  and so does the next one. Look at that storage, and whether the source itself stands still. In the lab it
  was a Hyper-V VM on a volume that is a virtual disk file itself: the VM stood still as well, until the host
  was restarted. The notes of a running VM on such a volume say so when it is added ("The volume ... is a
  virtual disk file itself"): move its files to an ordinary volume first, or use the agent inside the VM.
- A Hyper-V VM whose backup ends during a copy: Hyper-V merges the file of the backup's checkpoint into the
  disk below and deletes it while the copy reads it. That does not end the copy: hcimig asks Hyper-V where the
  data is now and reads on from there (log: "Hyper-V merged ... while the copy read it"). It ends as above when
  hcimig's own checkpoint was removed, or when Hyper-V does not name the new file within a minute.
- A Windows volume that loses its shadow copy during two copies is read while Windows runs until one copy
  got through, because no storage area with a limit lasts through a copy of days: "Windows dropped its
  shadow copy during 2 copies (its storage area may hold 320.0 MiB); the final copy reads what was written
  since then from a shadow copy". A cutover is not held for it. To keep shadow copies longer, give them more
  room on the source: `vssadmin list shadowstorage`, then for example
  `vssadmin resize shadowstorage /for=D: /on=D: /maxsize=20%`. hcimig does not change that by itself.
- The agent, a reader or the Hyper-V host service being stopped while a copy runs does not cause it:
  a stop cuts the copy's connection first, waits up to 10 s for the copy to end, and only then removes
  the snapshot or checkpoint ("this program was told to stop while the copy ran").

#### A platform's certificate changed

- You see: on the connection's card "The certificate changed: nothing is sent to this server", with the
  fingerprint trusted and the one shown now; its check is blocked with the line "The server shows the
  certificate pinned when it was added" first; signing in again is refused with "the certificate of
  <name> changed since it was added".
- Why: the server got a new certificate (renewed, replaced, or a different machine answering at that
  address), or something sits between the manager and the server.
- What the manager does: it sends nothing to that server until a person decides. When both the old and
  the new certificate are valid for the address under the system's certificate authorities, it takes the
  new one by itself and writes that into the audit record.
- What to do: compare the new fingerprint with the one on the server (its own certificate page, or the
  platform's administrator). When it is the same, an admin presses **Accept the new certificate** on the
  card (written to the audit record). When it is not, do not accept it: find out what answers at that
  address. To trust a known certificate from the start, give its SHA-256 fingerprint when you add the
  connection (a vCenter or Nutanix also takes SHA-1).

#### A copy is refused: "the source's disks are not the ones the earlier copies read"

- You see: the copy fails at once with that sentence, what is gone or new, and the two lists of disks
  (earlier and now). Nothing was copied, and the copy's snapshot (Hyper-V: checkpoint) is already
  removed. The job waits with this reason: it is not tried again as after a lost connection. The next
  scheduled copy, or **Try again**, goes through once the disks are as before. A reader
  through the platform sends the VM's description at once after the refusal and at each of its looks
  (every 5 minutes) until the next copy; once the disks are as before, the job says "copy again: the
  disks fit now", also when the disk was added and removed again between two looks. At a cutover that first
  shuts a VM down or takes it off the network, the reader looks at its disks before that: the source runs on.
- Why: a disk was removed from the source, or added to it, after the first good copy (for a VMware VM also:
  another disk took a removed one's place; for a Hyper-V VM also: another disk at the same controller place,
  "another disk in the same place: Hard disk SCSI 0:1 was disk id ..., is disk id ... now", known by the disk
  identifier of its base VHDX, which stays when the file is moved, else by the base file's path; for a
  Nutanix VM: another vmdisk in the same place). A storage migration that moves a VHD (not VHDX) file to
  another path is refused the same way: there the path is all Hyper-V gives. Each disk goes to its place on the new VM by its position, so
  a copy now would write one disk over another's copy and leave an old copy on the new VM.
- What to do: if the change was a mistake, put the disk back as it was and copy again. If it is meant,
  remove this migration and add the machine again, so that the new VM is made for the disks the source has
  now. The same sentence with "do not cut over from it" means an older agent or boot image made the copy
  and already wrote to the new VM: update it, and remove and add the machine.
- **A disk of the source was made larger.** While it still fits on the new VM's disk, the copies go on: the
  next one compares everything. When it does not, the copy fails with "no destination disk is large enough for
  source disk ...". The Cut over dialog, the order of a cutover and a planned cutover say it before that:
  "disk sdb of the source has grown to 120.0 GiB and fits on no disk of the new VM any more". They also say it
  when the source has other disks than its copies read. Shut the new VM down, make its disk at least that large in
  HCI or SCP, and start the VM again. It starts from the hcimig image, and the next copy compares everything.
- "this migration copies the disks ..., but the source no longer has ...": the same for a machine added
  with only some of its disks ("Disks to copy"), when one of the chosen disks is gone.
- "the disk that this migration copies as sdb is not where it was: a disk on USB has this name now": a disk is
  missing and one on USB got its name, or a disk on USB that is copied was plugged into another port. Put it
  back into the same place and copy again.
- "disk sdb cannot be new and empty on the new VM: ...": the system needs what is on it (the reason follows: a page file, a
  database, installed programs). Choose to copy it: **Copy this disk** on the machine's page, or *Change
  settings*. A cutover then copies this disk first, while the source keeps running.
- A disk added to such a machine later is not copied and does not stop the copies: the job's record says
  once "the source has Hard disk 3 (2.0 GiB), added since this migration was set up: it is not copied"
  (step `source.disks-left`), and its "Disks to copy" line names every disk left out. To copy it too,
  remove the migration and add the machine again with that disk chosen. The Cut over dialog names it too, and
  after the cutover it is a finding of the check until a person has looked.
  A disk left out that is removed from the source is said once ("... which this migration does not copy,
  is no longer on the source"); a disk added later under the same name (VMware gives a new disk the free
  number) is said as added since, not taken for the one left out before. On a migration set up by an
  older manager, a disk a copy found added later is marked so from that record line.
- A disk the source loses before the first good copy keeps its disk on the new VM (made at set-up), and no
  copy writes it. The first good copy says so once ("the new VM has 1 disk(s) that no copy writes (1.0
  GiB) ...", step `destination.disks`) and the report lists it as "Disk on the new VM only". hcimig deletes
  nothing: remove it on the platform if it is not wanted.
- Setting a machine up with a disk name it does not have is refused with the names asked for and those
  the source has ("asked for "Hard disk 9"; the source has "Hard disk 1" (60.0 GiB), ...").

#### A verify repaired differences

- You see: "compared every block: 60 GiB, differences repaired: 14.0 MiB (12.0 MiB in what the source's
  record reported as written since the last copy, expected while the machine runs; 2.0 MiB the record
  had not reported: ...)".
- Why: the machine kept running, so blocks written since the last copy differ: that is expected. Blocks
  the record had not reported were either written after the verify began, or the record missed them;
  `source.record-missed` then says so and later copies compare everything.
- What to do: nothing for the expected part. A cutover's final copy covers what is written later.

#### A Windows machine's copy warns about its shadow copies

- You see, on a copy of a Windows machine with the agent (step `source.vss`): "one shadow copy set ...
  without the applications' writers", or volumes that are "seconds apart on the copy", or a set "with the
  applications' writers" but "not all of them did their part". On a final copy the job
  repeats it as a warning.
- Why: the agent asks Windows for one set of all volumes with every application's VSS writer. When a
  writer fails or the set cannot be made, the copy steps down and says which step it took and why
  (the reason is Windows' own: a writer in a failed state, a volume without room for shadow copies, a
  32-bit agent on 64-bit Windows). A backup that is making its own shadow copy is waited for: "waiting for
  another program's shadow copy (a backup?)". A machine too busy to make one is tried three times, some
  minutes apart. On a domain controller whose directory service (`NTDS`) is stopped before the final copy,
  because its network could not be shut for it, Windows makes no set as long as it is stopped: that is expected
  there, and nothing is wrong with the writers. The step `source.services` says why it was stopped that early.
- What to do: on the source, `vssadmin list writers` shows each writer's state and last error; a writer
  in a failed state usually needs its service restarted. Run a copy again and read the step. For a
  final copy that must be complete whatever the writers do, name the services to stop before it
  (section 8.3), or shut the source down at the cutover. A copy without writers is as after a power
  cut at one moment: a database recovers from it at its first start, as it would after one.
- "none is tried until hcimig is updated": the agent's tries to make a shadow copy set on this
  machine never ended (the program stopped in the middle of asking Windows for one). Copies go on with a shadow copy per volume. Please send the diagnostics bundle;
  deleting `%ProgramData%\hcimig\shadowset-try.txt` on the source allows a new try.
- "the change record … missed N block(s) … a shadow copy with application writers changes blocks
  hcimig's change record cannot see": a writer (a database built on ESENT) finished its own recovery
  inside the shadow copy, where no record of the disk's writes can see it. hcimig reads the files
  that are rewritten so at every copy (NTFS metadata and the databases of every writer that says it does
  this: `docs/changes.md` section 2.3); the warning names the files of the blocks that
  were missed (NTFS's own files such as `$LogFile` first; "outside every volume read from a shadow
  copy" for a block past the partitions). Every later copy of this machine compares everything, so its
  data is right; only the cutover takes longer. Please send the diagnostics bundle so that the files can
  be added.
- "C: where these lie in the shadow copy is not known: …": files that are rewritten inside the shadow
  copy, as above, could not be placed on the disk, or the folder they are in could not be listed ("the files of … in …").
  The whole volume is read and compared at every copy for as
  long as that is so, the final one too: its data is right, and each copy takes as long as reading the
  volume. Please send the diagnostics bundle so that the cause can be found.
- "The writers at the end of the copy: … waiting for the end of the backup": after each copy the
  writers that took part show "[5] Waiting for completion" in `vssadmin list writers` until the next
  backup session on the machine. That is the price of not reporting the copy to them as a completed
  backup (so that Active Directory does not take it for its own backup). A backup monitor that flags such writers flags them after a migration copy.
- "its program ended during the copy: its data was not closed for it": a writer's program (for example
  `sqlwriter.exe`) ended while the set was made; the copy treats that application's data as after a
  power cut, and tries the set once more first. "could not be confirmed": hcimig could not ask the
  writers again after the snapshot; the copy went on as the set's session reported them.
- "read while Windows was running, without a shadow copy: D: (why)": no shadow copy could be made or
  opened for that volume (the Volume Shadow Copy service is stopped or refuses, the volume has no room
  for one), or a volume of several pieces could not be laid onto its disks, or the
  volume is neither NTFS nor ReFS (FAT32, exFAT): hcimig makes shadow copies of NTFS and ReFS volumes
  only. Every volume is named with "shadow copies are switched off for this agent" when the agent runs
  with `--no-snapshot`: install it again without that flag. Such a volume is read in full at the first
  copy and after a change of the partitions, then where the record of writes names a write. A volume
  without a drive letter (the EFI system partition) is said in one quiet line and holds nothing.
  What is written to such a volume during the final copy is read again at the end of that copy, until all
  of it is as it was at one moment. The record says so at every copy ("the end of the final copy reads
  again what is written to D: while it runs"), and nothing is asked of you. That is not possible when the
  writes to one of its disks are not recorded, or its disks never come to rest, for example: the record
  gives the reason. What was being written then may not fit together on the new VM, and the record, the
  cutover dialog and the report name the volume (an older agent only writes its own WARNING line).
  - When the last ordinary copy read a volume that way and the end of the final copy cannot put it right,
    a cutover (also a planned one) is refused with that reason. Put the cause right
    (`vssadmin list shadowstorage`, the service, free space) and make another copy. Of a FAT32 or exFAT
    volume no shadow copy can be made: stop the programs that write to it and make another copy, and when
    that one says the same, leave them stopped until the new VM runs and confirm as below. Or migrate the
    machine powered off from the boot image (hcimig cannot shut a source with the agent down before its
    final copy, because the agent reads it from inside); or confirm that you want to go on as it is: tick
    the line in the Cut over dialog, or `hcimig ctl accept-live <job> yes` (`no` takes it back). Your
    name and the time are recorded with the machine and in the report; a later copy that reads other
    volumes live asks again. The refusal ends by itself with the first copy, of any kind, after which the
    end of the final copy can put the volume right.
  - A final copy does not read a volume that way when the copy before it had a shadow copy of it, nor
    when its end was to put that right and cannot any more: "the final copy did not start, and the
    cutover did not happen: ...". Nothing was read, and the services stopped for it are started again.
    Put the cause right and cut over again. To go on without a shadow copy, make another copy first: it
    reads the volume while Windows runs, and you can then confirm that as above. An agent from before
    2026-12-24 still reads it: the warning names the volume, and the check after the cutover says "needs
    a look" until a person has checked the applications that keep data there.
  - "Windows' shadow copy service did not answer within 3m0s": the service "Volume Shadow Copy" of that
    machine hangs. Restart it (`Restart-Service VSS -Force`), or the machine when it does not stop, then
    copy again; a cutover that waits for it goes on by itself within an hour. An application group waits for
    it before its first source goes off, and asks again every minute ("within 10s": said only once, the
    service was just slow to start). When the next copy says "has still not answered an earlier call of
    hcimig", restart the hcimig service too.
- **"... this machine uses them, and they cannot be copied the way it is read"** (a Nutanix VM with
  disks on a volume group).
  - Why: a volume group is no part of the VM: neither the VM's snapshot nor its protection domain holds
    its disks, so no copy has them. The pre-check, the machine's page and the Cut over dialog name how
    many there are, their size and the volume group. A cutover (also a planned one) is refused, because
    the new VM would start without them.
  - What to do: migrate the machine with the agent inside it instead: it reads every disk its system
    has, these too. When the new VM does not need them, or gets their data another way: tick the line in
    the Cut over dialog, or `hcimig ctl accept-stay-behind <job> yes` (`no` takes it back). Your name and
    the time are recorded; a disk added to a volume group later asks again.
- **"the final copy does not show this machine as it was at one moment"** (a Linux machine read by its
  agent while it runs, or a volume of a Windows machine that is read without a shadow copy: the text names it).
  - Why: its programs wrote faster than the end of the final copy could read and send, or to the same
    places without a break: hcimig looks for a moment between two writes for 10 seconds, and for up to a
    minute while that takes it only half a second each time. Parts of the copy are then of different
    moments, and a file system or a database on the new VM could be damaged and not say so. The copy was
    not used: nothing was switched, the source goes on, and everything copied is kept.
  - What to do: cut over again when the machine writes less; or, on Linux, tick "Also pause writes at the
    end of the final copy" in the Cut over dialog, then programs that write wait for the last moment
    (usually seconds); or stop the program that writes most (a backup, an import, a batch job; on Windows
    also by naming its service under "Services to stop for the final copy"). When the new VM runs an
    older boot image, start it from the current one first (*Start it from the boot image again*): an
    older one takes whole blocks of 1 MiB only, so there is much more to read again.
  - Only for a machine whose programs are stopped: tick the line in the Cut over dialog, or
    `hcimig ctl accept-live <job> yes`. That holds for the next cutover alone. Your name and the time are
    recorded, and the check after the cutover asks to check its data.
- **"the writes to its disks are not recorded: sda (why)"** (a Linux machine read by its agent).
  - Why: the kernel tells hcimig what is written while a copy reads (its trace events). Here it does not:
    tracing switched off or taken away (some hardened kernels, a container), a disk the kernel has no event
    for, or a kernel before 3.10 (Red Hat 6, SLES 11), where hcimig records the writes only when you switch
    that on. The text says which. Copies go on (each compares the whole disk), but a final copy could not be
    brought to one moment, so a cutover asks first.
  - What to do: let its writes be paused for the final copy (the button in the Cut over dialog): programs
    that write wait for as long as that copy runs. After 60 minutes the agent lets them go on, and that
    copy is not used. Where every copy of this machine after the first took longer, the cutover is refused
    before anything is paused ("its agent ends a pause after 60 minutes"): install its agent again, with
    `--freeze-max <minutes>` behind the manager's address in the line, and make one more copy; or have the
    pause tried all the same (the line in the dialog, or `hcimig ctl accept-live <job> pause`). Or migrate
    the machine powered off from the boot image. Or, when its programs are stopped, confirm that you want
    to go on as it is, as above. With a kernel before 3.10 you can also switch its record on (8.3, "A record
    that is not proven is checked", says for which kernels); a cutover then makes one more copy first.
- "volume D: (NTFS) has no shadow copy to be read from (why); it lies encrypted on PhysicalDrive1
  (BitLocker), and it cannot be read through Windows' own volume either": Windows gave neither a shadow
  copy of a BitLocker volume nor the volume itself. The copy did not start: the disk holds the volume
  encrypted, the other copies deliver it decrypted, and the new VM could not open a mix of both. What
  was copied before is kept. Put the cause right (`vssadmin list writers`,
  `vssadmin list shadowstorage`; the volume must be unlocked) and run the copy again.

### 12.5 The cutover and the new VM after it

#### The planned cutover did not start

- You see (job log): "the cutover planned for ... was not started within ...: ... Nothing was changed.
  Plan it again, or cut over now".
- Why: a copy was still running, the machine was not ready, the source was offline, something was left
  that only a person settles (said since it was known: section 6, "Known before its time"), or the wave's
  window was over, for an hour after the planned time.
- Or: "... does not go on to its final copy by itself: the copy before it was not finished ...". The copy
  before the cutover took too long (section 6). It goes on, and the source keeps running.
- What to do: fix the reason, then plan again or cut over by hand. When the copy has ended, the next
  cutover is short.

#### HCI or SCP did not answer during the cutover

- You see, when it was short: nothing but two lines in the record, "HCI does not answer (...): asked
  again for up to 3m0s" and "HCI answers again after 12s". The cutover went on where it was.
- When it stayed away for longer than 3 minutes: failed at `boot.switch-to-disk` with "HCI did not
  answer for 3m0s". The copy and the adaptation are done, and the source is untouched.
- Why: HCI's web service restarted, its address moved to another node, or the line to it dropped. An
  answer that is missing is not taken for a refusal: hcimig looks at the VM on HCI whether the order was
  carried out, and gives it again only when it was not. The disks do not go to IDE for it.
- What to do: when HCI answers again, press **Boot from own disk…** on the machine's page. The cutover
  goes on from there: the new VM is switched to its own disk, the source goes off as chosen, and only
  then does the new VM start. What the source wrote after the final copy is not on the new VM; the
  question says for how long it worked on. After more than 30 minutes, or when services that were
  stopped for the final copy run again on the source, hcimig refuses at first and says so, and starts
  from that copy when you press it once more. When the source went off before the final copy and
  hcimig cannot see now whether it is still off, the new VM waits ("The source is not confirmed off").
  **Run cutover again…** loses nothing: it makes a new final copy.
- Do not start the new VM on HCI itself: nobody tells the source then, and it may still run with the same
  address.

#### Nobody is signed in to HCI or SCP when the final copy ends

- You see: failed at `boot.switch-to-disk` with "sign in to hci1 again in the console: this manager does not
  have its password any more".
- Why: the manager was restarted during the cutover and does not keep this password. It can neither switch
  nor start the new VM, so nothing is done to the source. One that went off before the final copy is started
  again.
- What to do: sign in under **Destinations**, then press **Boot from own disk…** on the machine's page; or
  **Run cutover again…** where the source went off before the final copy. An application group waits before
  its sources go off, and goes on by itself when you have signed in.

#### SCP's task stays on "waiting"

- You see in the record: "SCP carried out the order (SCP shows the VM as stopped), though its task ... still
  says "waiting" after 35s". Nothing to do for the migration: hcimig saw in SCP's record of the VM that the
  order was carried out, and went on. Tell whoever runs SCP that its tasks stay on "waiting".
- The same, with other words at the end: "though it could not show the record of its own task ..." (SCP
  answers "Failed to obtain the task."), or "though its task ... ended as failed (...)": SCP had carried
  the order out all the same.
- "SCP did not answer POST ...: HTTP 500 Service is unavailable, possibly because system is busy...": SCP is
  overloaded. This is not taken for a refusal, because SCP was seen carrying out orders that it had answered
  like this. hcimig looks at the VM, and gives a start or an edit again only when SCP does not show it. The
  same for "HTTP 403 Request timed out". When every call ends like that, check this computer's clock.
- "SCP ended the order to create the VM with an error of its own, and does not show the VM: ... HTTP 500 ...":
  SCP answered with another error of its own, and the VM was not there four minutes later. That counts as a
  refusal. hcimig has asked once more, without the settings that not every SCP takes, before it says this.
  Only this machine has failed; the others go on. Look the text up in SCP's log.
- "SCP is at work on something else there and puts the order off (...)": hcimig gives the edit again for up to
  two minutes.
- Or: "SCP's task ... has said "waiting" for 2m0s without moving (SCP shows the VM as running): waiting goes
  on. Look at the task in SCP". SCP does not show what was asked for. hcimig waits for up to 10 minutes for a
  start and up to 30 minutes for all other steps of the switch together, and the source stays as it is.
- Why: SCP was seen carrying out its orders while it left all their tasks on "waiting". Or SCP has not begun
  with the order: another task holds it up.
- What to do for the second line: look in SCP for a task that runs before this one, and at the VM on HCI. When
  the step failed and SCP works again, press **Boot from own disk…** on the machine's page.
- "the guest type ... of the new VM is not confirmed": the system starts with any type. After the cutover, look
  at the type when you edit the VM in SCP.

#### SCP takes orders and does not begin them

- You see at a cutover: "SCP took this order twice and in 2m5s did not begin it. 7 of its tasks have not ended, the
  oldest since ... by SCP's clock". At the other machines that go to this SCP: "waits: ... takes orders and does not
  begin them (since ...)".
- Why: SCP answers every change of a VM as if it had taken it, and carries none out. One was seen like this for
  hours, with some of its tasks stuck since the afternoon.
- The source: it goes on, or is started again, as after every cutover that stops before its new VM starts.
- The other cutovers to this SCP: they wait before anything is done to their sources, also those whose copies before
  the final one run already. hcimig gives SCP an order that changes nothing every two minutes (the description of the
  new VM that stopped). As soon as SCP begins it, they start by themselves. Nothing else lets them go, and a restart
  of the manager does not either. A planned one waits for up to an hour after its time, as it does for everything
  else.
- "Another cutover goes first to find out whether it does now": the machine that stopped was removed, or SCP does not
  take that order for it. One cutover is let go, and the others wait for how it ends.
- An application group that has begun its final copies does not wait. It is held, and asks you at once.
- What to do: look at the task list in SCP for tasks that do not end, and have whoever runs SCP look at its task
  service. Then press **Run cutover again…** at the machine that stopped: its source has worked on, and a new final
  copy brings that over. When the page does not offer it, the new VM is off: press **Start it from the boot
  image again** first.
- SCP may carry out the lost orders later. From its next start on, the new VM then boots from its own disk, beside its
  source. Restart it from hcimig, which looks at that first, and not in SCP.

#### A cutover waits: "... has not answered since ..."

- You see, at every machine that goes to this HCI or SCP and is to be cut over: "waits: HCI Bangkok has not answered
  since 22:04. hcimig asks it every 2 minutes". The Cut over dialog says it, too.
- Why: hcimig asks the platform for the state of the new VM before it does anything to a source, and got no answer. A
  cutover would come to its last step, the switch of the new VM to its own disk, with the source off, and could not go
  on. An SCP was seen like this for hours: its address and its port answered, its web page did not.
- The source: it is not touched, and goes on working.
- What to do: open the platform's own page in a browser. When that does not come up either, have whoever runs the
  platform look at it. The cutovers start by themselves when it answers. A planned one waits for up to an hour after
  its time; after that it is given a new time, or started by hand.
- The same with "hcimig has no sign-in that HCI Bangkok takes" (the password was changed there, or the manager was
  started again and keeps no passwords) and "... shows another certificate than the one that is trusted": here a person
  has to act. Open that connection's card and sign in again, or accept the certificate. The list and the messages say so
  as soon as it is known, for every machine with a planned cutover, and not only at its time.
- Found out at the switch itself, because the platform fell silent during the final copy: that cutover stops, its
  source goes on or is started again, and the other cutovers wait as above.

#### A machine that is read through SCP says "waits: SCP does not answer"

- You see: "waits: SCP does not answer — trying again at 02:15 (try 3; it is not given up)", with SCP's own words
  after it. The source is not touched while it waits, and nothing copied is lost.
- Before that, while a copy starts: "Opening the source: waiting for SCP to take the snapshot (1m30s so far)". The
  line names the step SCP is at: switching changed-block tracking on, the snapshot, the lock for reading, the first
  disk. It appears when the opening takes longer than 30 seconds.
- Why: SCP is overloaded, its services restart, or the line to it is down. hcimig tries again after 1, 2, 5, 10, 15
  and 30 minutes, then every hour, for as long as it takes. A cutover is different: it tries five times, about half
  an hour, and then waits for you.
- What to do: nothing while SCP is busy or restarting. If it lasts for hours, open SCP's own console: when it does not
  answer there either, tell whoever runs it. **Try again now** on the machine's page does it at once.

#### A cutover failed with "the service ... could not be stopped"

- You see: the final copy of a machine failed at `source.services`, naming a service, with
  "The final copy is not made, and nothing was switched. Started again: ...".
- Why: a service named under "Services to stop for the final copy" did not stop in time (all of
  them together have 15 minutes), or the source has no service of that name; on Linux also when the
  service could not be started again, or when something the machine needs would stop with it (the line
  says which). Nothing was switched, and what had been stopped runs again.
- What to do: look at the service on the source (`sc query <name>`, `systemctl status <name>`, its own
  log). Correct the name, or
  take it off the list, in the cutover dialog; then cut over again.
- "this domain controller's directory service (NTDS) ran again before the final copy was over", or "network
  was not shut all the time during the final copy": hcimig ended that copy. The other domain controllers may have changes
  that the new VM would lack. Nothing was switched, and what had been stopped runs again. Look for what starts
  that service on the source (a monitoring program, a scheduled task, a person), or at the step
  `source.net-open`, which says why the network opened. Keep it from happening again, and cut over again.
- "Services may still be stopped on the source": the cutover did not happen and the source's agent is
  not reporting, so hcimig cannot start them. It does as soon as the agent reports; the line gives
  the commands for doing it by hand.
- "the services stopped for the final copy run again on the source": the line says why. The source was
  restarted after the final copy, somebody or something on it started one of them, its agent heard no
  manager for 15 minutes and started them by itself, or hcimig had it start them because the new VM could
  not be switched to its own disk. The agent looks every half minute and once more right before the new VM
  is started. The new VM was not started, because it lacks what they wrote since. The source is the machine in use, and hcimig starts the others of these
  services there too: run the cutover again. A new VM that was switched to its own disk already is
  restarted from the boot image for that by itself, and an order to go off that the source has not
  fetched yet is taken back. When it had taken that order, it goes off all the same, and the cutover
  waits for you: give it up (hcimig brings the source back where it can, or says what to do by hand)
  and cut over again, or start the new VM from this copy. An application
  group is held for this before anything of it is started: try again on the group's page. A new VM that
  waits for you is started from this copy only when you ask for it a second time. The new VM of a domain
  controller whose directory service (`NTDS`) was stopped is not started from it however often you ask:
  give the cutover up if it still waits, and cut over again.
- "The new VM waits: the source has not confirmed that its services stay stopped"
  (`source.services-stay`): the source is left running, and right before the start of the new VM it did not
  answer, or it could not write down that it leaves the services stopped. Its agent starts them again by
  itself when it does not hear this manager for 15 minutes, and then both machines would serve; the page says
  when that would be. The new VM starts by itself as soon as the source has confirmed. You need not wait: when
  the source is off, or you keep the services stopped there yourself, press **Start the new VM**. The check
  after the cutover then shows "The services stopped on the source stay stopped" as open until the source has
  said so. A domain controller whose directory service was stopped is not started on your word: bring the
  source back in reach, or give the cutover up and cut over again. When that source is lost for good, start
  the new VM on its platform, then press **Start the new VM**: hcimig sees that it runs and ends the cutover.
- "the source is at work beside the new VM": the new VM took over, and the old machine was restarted
  or one of these services was started on it. Shut the old machine down, or stop the services there.
- "the services stopped on it for the final copy are still stopped": the cutover waits for a person (a hook, an
  address that answered, a system that may not start, a hand-over to SCP), and nobody is served by these
  services meanwhile. There is no time limit. Let the cutover go on, or give it up (*Give up this
  cutover*): hcimig then starts them again on the source.
- "the chosen services were not stopped, as far as hcimig knows": the source ended its final copy
  without saying that it stopped them: its hcimig is older than this setting and does not know the
  order. Update hcimig on the source (section 9.4) and cut over again, or check the applications on
  the new VM before it takes over.

#### Adapting the copied system failed

- You see: failed at a `finalize.*` step (for example `finalize.initramfs`), with the tool's last lines
  in the error.
- Why: the new VM's system could not be prepared for HCI (drivers, boot loader, network names).
- What to do: read the first `FAILED` line of steps.txt and the `finalize.output` lines before it in
  trail.txt. The source works on: one that went off before the final copy is started again. Fix the cause
  in the source system (often a full `/boot`), then press **Run cutover again…**.
- If you know that the system starts as it is, press **Start anyway…**: the source goes off as chosen, then
  the new VM starts. It may miss disks or its network. The button is not there when the source went off
  before the final copy, because what it wrote since is not on the new VM.

#### The new VM asks for the BitLocker recovery key

- You see: on the new VM's console, Windows asks for the BitLocker recovery key at its first start; the
  machine's "Checked before starting" said "disk … holds a BitLocker volume (…): it is copied as it is,
  still encrypted".
- Why: the machine was read through its platform or by the boot image, and its system volume is under
  BitLocker. That is expected: hcimig copies the volume as it is, and the new VM's TPM is a new one.
- What to do: type the recovery key. Next time, to start without the prompt, suspend BitLocker on the
  source before the final copy and resume it on the new VM (section 8.3). Do not decrypt the source.

#### The source was not put back: "The source is still off"

- You see, after a held cutover was given up (or failed or was stopped after the source was shut down
  or taken off the network): "The source is still off: it could not be started again (…). Start it on
  its own platform", or "The source is still off the network: its network cards could not be connected again …".
- Why: the source's reader was asked to put the source back and the platform refused, or the reader
  could not reach it. Where the platform did not answer, the line ends with "hcimig has it tried again
  in a few minutes": the order is given every 5 minutes, six times in all.
- What to do: start the source VM (or connect its cards) on its platform, then check that its
  application answers. "The source VM was running already, not started by hcimig" means that somebody, or
  its platform, had started it: nothing was done (section 8.4).

#### "Start … from the boot image?": a Windows on HCI without HCI's tools

- You see, when you add a powered-off VM of an HCI, the question "Start erp-app from the boot image?".
  `hcimig ctl batch` refuses the VM: "HCI does not say whether its disk is on VirtIO or on IDE".
- Why: for a Windows without its tools HCI shows "Support VirtIO: no" whatever the disk is on. To read
  the VM, hcimig puts its image into the CD drive. With this change HCI can move the disk from VirtIO to
  IDE, and it refuses to move it back until its tools are in the system. A Windows that ran on VirtIO may
  not start from IDE. HCI 6.12 also lists the disks that are on VirtIO, and hcimig then asks nothing: the
  question comes from an HCI without that list, or when some disks are on VirtIO and some on IDE.
- What to do: take a way that does not edit the VM. Install the agent in the running Windows (Windows 7,
  Server 2008 R2 or newer), or add the VM through Sangfor SCP. Or start the VM, install HCI's tools, shut
  it down and add it again.
- If none of these is possible: **Start it all the same** (`--disk-may-move` with `hcimig ctl batch`).
  Your name is recorded. When the image runs, the VM's card says what the disk is on and whether HCI
  moved it.
- "HCI moved this VM's disk from VirtIO to IDE", and the system does not start after the VM is put back:
  in HCI set the guest type to a Linux, turn on "Support VirtIO" and start the VM. The system runs on
  VirtIO again. Install HCI's tools in it, shut it down and set the guest type back.

#### "Other settings changed in HCI" on a VM that hcimig started from its boot image

- You see, on the VM's card (*Add a machine → Sangfor HCI VM*), the settings that differ from before
  hcimig changed the VM: "disk ide0: async I/O mode native -> not set".
- Why: HCI did not keep a setting when hcimig changed the CD drive and the boot order, or somebody
  changed the VM meanwhile. What HCI writes by itself is not listed.
- What to do: when the VM was put back, set it again where it was set. The async I/O mode is a setting
  of SCP ("Async IO Mode"). hcimig compares once more when it puts the VM back, and a line whose setting
  is as before is gone then.

#### Guest tools in the new VM: what happened inside

- You see: on the job, "guest tools: installed, seen at ... UTC" (the platform's word), or the steps
  `tools.install`, `tools.install-failed`, `tools.gave-up` with the try, the vendor installer's exit
  code, the stage (unpacking, packages, initramfs, service, vendor installer) and the end of its output.
- "guest tools: not reported yet" for more than 20 minutes after the new VM's start: not a failure by
  itself, but the system may not have started (it may sit in its boot loader or firmware). Open the
  VM's console on the platform. Across many machines: Today counts them, and the machines list has
  the filter "Cut over, system not seen started" (`unseen=yes`).
- "No report from the new VM either": normal when the new VM sits in a network that cannot reach the
  manager. The install is not affected. Its own log is in the guest: Linux `/var/log/hcimig-vmtools.log`,
  Windows `%SystemRoot%\Temp\hcimig-vmtools.log`.
- After `tools.gave-up` the installer stays in the guest for a run by hand
  (Linux `/var/lib/hcimig-tools/install.sh`).

#### Only some of the new VM's addresses answer

- You see: a server with several IPv4 addresses answers on its first one. From other networks the others do not
  answer, although the new VM has them all. After some hours it is right by itself.
- Why: the router still sends their packets to the source's network card. It keeps that note for a while, some
  routers for four hours, and the new VM speaks first only with its first address. A new Linux whose tools hcimig
  installs says at its first start which addresses it has; the log `/var/log/hcimig-vmtools.log` names them, and
  every address that another machine answered for. Windows does it by itself. A Linux without the tools may not.
- What to do: on the new VM, for each address that does not answer: `arping -U -c 3 -I eth0 192.0.2.11` (the
  card's name and the address). Or clear the ARP table of the router. When the log says that another machine
  answers for the address, take that machine off the network first.

#### A program is slow after the cutover, and the new VM has nothing to do

- You see: one page of a program takes seconds that was there at once before. The new VM has free CPU and memory,
  and the link between the sites is not full.
- Why: the program runs at the source's site and asks its database, or a file in a shared folder, on the new VM at
  another site. Each of its hundreds of questions waits for the way there and back. "Checked before starting" on the
  machine's page says how long that takes when it is 5 ms or more. A ping from that PC to the new VM shows it too.
- What to do: [after-migration.md](after-migration.md), section 13.10.

#### Cut over, not yet in the tenant

- You see: status "Hand-over failed", cause "Cut over, not yet in tenant tenant-one".
- What to do: section 7.5 and 7.6.

### 12.6 Connections, sign-ins, accounts and the console

#### A connection needs its sign-in after a restart

- You see: cause text "The connection vc-north needs its sign-in"; in checks and calls,
  "sign in to this connection again: this manager does not have its password any more".
- Why: the manager does not keep sign-ins (*Settings → What this manager keeps*), or has no data disk.
- What to do: sign in again in the console. For SCP: "sign in to SCP scp-one again: this manager does
  not have its secret key any more".

#### A platform refuses the sign-in the manager keeps (a rotated password, a locked account)

- You see: on Today "<name> refused the sign-in kept here"; the same box on the connection's card (under
  *Add a machine*, *Destinations*, or the SCP card) with the platform's own words, and the badge
  "Sign-in refused"; its machines show "The connection <name> needs its sign-in".
- Why: the password or key was changed on the platform, or the account is locked, disabled or expired.
- What the manager does: it stops using that sign-in by itself, so that repeated tries do not lock the
  account out, and tries it once every 15 minutes. If the platform takes it again (an identity source that
  was away), the box goes away by itself. Copies already made are kept.
- Nutanix: Prism gives the same answer for a wrong password and for a directory (AD) that did not reply in
  time. A sign-in that Prism took within the last hour is therefore tried again, by the manager or one reader
  alone, after 30 seconds and after 2 minutes; the box comes only when all three were refused. A copy that
  runs waits for it. A local Prism account does not depend on the directory at all.
- What to do: press **Sign in again** on the box and enter the new password, under the same name (or the
  same one, when the account was only locked and is unlocked now). Machines go on from where they were.
  Every reader of the connection starts again with the new sign-in, one whose copy runs after that copy; a
  reader you started by hand keeps its own and says so in its log.
- One reader that is refused is enough: the others of that connection are told to leave the old sign-in
  alone, so a password change costs the account a few failures and not some from every reader.
- A collector's readers: when the platform refuses their sign-in, the collector holds every reader of that
  connection for 15 minutes and then lets one try once, and the connection's card shows the same box. The
  readers say "the platform refused the sign-in of connection <name>: this VM is not read". After
  **Sign in again** they start with the new sign-in by themselves.

#### Adding a connection fails with a name

- You see: "this manager cannot look up names (no DNS server is set, or it does not answer): set one in
  the manager's network settings (Settings > Network, PUT /api/manager/network, hcimig ctl network
  --dns, or key 2 on the manager's console screen), or use the IP address instead of the name".
- What to do: `hcimig ctl network --dns "192.0.2.53 192.0.2.54"`, or use the IP address. A manager that
  has its address by DHCP takes its DNS server from DHCP too; when that network names none, give the
  manager a fixed address together with the DNS server:
  `hcimig ctl network --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53` (an address given means a
  fixed address; the change is confirmed from where you are, or rolled back after 60 s).
- You see: "the DNS server of this manager does not know the name vcenter.example.com: check the name,
  or use the IP address instead".
- You see: "192.0.2.30 closed the connection as soon as HTTPS began, also with older TLS settings.
  Behind a proxy it may answer only under its name ...".
  hcimig has already tried its older TLS settings (RSA cipher suites, TLS 1.0/1.1) by itself: a platform that needs them (ESXi 6.0,
  HCI 6.11, TLS 1.0-only stacks) is reached and said once in the log ("accepts only TLS cipher suites
  with RSA key exchange ..."), so this message means something else closes the connection.
- What to do: behind a proxy, use the name, or for SCP give `server_name`. Otherwise open the address
  in a browser on the same network: if the browser gets through, a firewall or IPS rule is stopping
  HTTPS from the manager's address.

#### Another manager is copying

- You see: "manager "..." (aaaa1111) is copying this VM: ... Nothing was removed. ..."
- What to do: section 10.3. Never take over from a manager that still runs.

#### An operator cannot see a machine

- You see: `404` for a machine that exists, or the machine is missing from lists.
- Why: it is outside the account's scope (section 4.2).
- What to do: an admin adds the connection, destination, tenant or wave to the scope.

#### A many-machine action answers 409

- Why: the number of machines the filter matches changed since you counted.
- What to do: run it again and check the new count.

#### The console is slow to sign in at very large size

- Why: a script or an old page reads the full `/api/state`.
- What to do: use the lean calls (section 3). The console itself fetches about 3.5 MB at 20,000
  machines.

---

## 13. Command line cheat sheet

Set the manager once:

```sh
export HCIMIG_MANAGER='https://192.0.2.10:8443#sha256=<fingerprint>'
```

| Task | Command |
|---|---|
| Problems now | `hcimig ctl machines --group problem` |
| One cause | `hcimig ctl machines --cause connection-locked:vc-north` |
| A wave as CSV | `hcimig ctl machines --wave w-finance --csv -o w-finance.csv` |
| One machine: record, trail, bundle (12.1) | `hcimig ctl job <job>`, `hcimig ctl trail <job>`, `hcimig ctl bundle <job> -o job.tar.gz` |
| Add a cluster | `hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance --auto-start --key w-finance-a` |
| Add VMs named in a file | `hcimig ctl batch vc-north --from vms.csv --destination hci-a` (a `ref` or `name` column) |
| Assess a list (2.4) | `hcimig ctl list import estate.xlsx`, `hcimig ctl list csv <list> -o plan.csv` |
| Apply a planned list (2.4) | `hcimig ctl list preview <list> vc-north`, `hcimig ctl list apply <list> vc-north --yes` |
| Start many | `hcimig ctl act start --wave w-finance --group to-start --yes` |
| Pause, resume every copy of a wave (8.6) | `hcimig ctl act pause --wave w-payroll --yes`, `hcimig ctl act resume --wave w-payroll --yes` |
| Stop one copy, or take back what waits on the machine | `hcimig ctl stop <job>` |
| Stop the copies of a wave, and what waits there (8.6) | `hcimig ctl act stop --wave w-payroll --yes` |
| Put machines into a wave (6) | `hcimig ctl act set-wave --cluster Cluster-A --arg w-finance --yes` (`--arg ""` takes them out) |
| Change a setting on many (5.6) | `hcimig ctl act settings --wave w-finance --arg '{"stop_services":["MSSQLSERVER"]}' --yes` |
| Place many again by the rules (5) | `hcimig ctl act apply-rules --rule finance --yes` |
| Application groups (6.1) | `hcimig ctl app-group create erp-shop`, `app-group add erp-shop <job> --tier 1`, `app-group show erp-shop` |
| Cut over a group (6.1) | `hcimig ctl app-group cutover erp-shop --yes`, or `app-group plan erp-shop "2026-12-12 22:00"`; held: `app-group retry erp-shop`, `app-group start-good erp-shop --yes`, `app-group give-up erp-shop --yes` |
| Plan cutovers (6) | one: `hcimig ctl plan <job> "2026-12-12 22:00"` (`off` cancels; without a time: what is planned, and the quiet hours); many: `hcimig ctl act plan-cutover --wave w-finance --arg "2026-12-12 22:00" --yes` |
| Planned cutovers that will not start as the machines are now (6) | `hcimig ctl machines --plan held` |
| Planned cutovers that did not start (6) | `hcimig ctl machines --plan missed`; clear the note: `hcimig ctl act plan-cutover --plan missed --arg off --yes` |
| Source choice | `hcimig ctl act source-after --wave w-finance --arg disconnect --yes`, or `hcimig ctl source-after <job> shutdown` |
| Disks that are new and empty on the new VM | at the set-up `hcimig ctl create --empty-disks sdb,sdc ...`; later `hcimig ctl act settings --ids <job> --arg '{"empty_disks":["sdb"]}' --yes`, and `[]` to copy all |
| Your word for a domain controller, for a copy that may not be of one moment, or for disks that stay behind (8.3, 12.4) | `hcimig ctl accept-role <job> domain-controller`, `hcimig ctl accept-live <job> yes`, `hcimig ctl accept-stay-behind <job> yes` (`off` / `no` take it back) |
| Shut the sources down after the cutover (8.7a) | `hcimig ctl old-off <job> --yes`; all of a wave that still run: `hcimig ctl act old-off --wave w-finance --old on --yes` |
| Start a new VM that was left off, or that was stopped since (8.3) | `hcimig ctl start-vm <job> --yes`; the machines whose new VMs stay off: `hcimig ctl machines --left-off` |
| Say that a new VM is in order when hcimig cannot find that out by itself (8.7a) | `hcimig ctl mark-checked <job> --arg "what you looked at"` |
| See why a new VM does not start (8.7a) | `hcimig ctl see-why <job> --yes`; what was found: `hcimig ctl job <job>`; end it early: `hcimig ctl see-why-end <job>` |
| The source is gone for good: start the new VM from its last copy (8.4) | `hcimig ctl start-from-copy <job>` says as of when, `hcimig ctl start-from-copy <job> --yes` does it |
| Copy although the clock of the VM's host differs from hcimig's (12.4) | `hcimig ctl accept-clock <job>`; all that wait for it: `hcimig ctl act accept-clock --cause failed:source.clock --yes` |
| Verify (8.5) | `hcimig ctl verify <job>`, or `hcimig ctl act verify --wave w-finance --group ready --yes` |
| Test start, end test (8.9) | `hcimig ctl test-start <job>` (`isolated` for a domain controller), `hcimig ctl test-end <job>` |
| Cut over one | `hcimig ctl cutover <job> --yes && hcimig ctl wait <job> --state done` |
| A source that takes long to shut down (8.4) | `hcimig ctl job <job>` says for how long and whether its system still works; `hcimig ctl cut-power <job> --yes` switches it off now |
| A cutover that waits (8.4) | `hcimig ctl start-held <job> look`, `start-held <job> anyway --yes`, `start-held <job> cards-off --yes`, `start-held <job> connect --yes`, `start-held <job> tell-again`; held by a hook (8.12): `hcimig ctl boot <job>` (`--arg without-hook`) |
| Give up a held cutover (8.4) | `hcimig ctl stop <job>`; a group: `hcimig ctl app-group give-up <group> --yes` |
| Go back after a cutover (8.8) | `hcimig ctl go-back <job> --arg <the machine's name>`; a whole group (6.1): `hcimig ctl app-group go-back <group> --yes --arg <group>` |
| Restart a new VM from the current boot image | `hcimig ctl reimage <job>` |
| The source reports from another address, and hcimig asks whether it is the same machine (9.4) | `hcimig ctl source-take <job> --yes` |
| A machine claims to be the new VM (9.4) | `hcimig ctl claimed <job> take --yes`, `claimed <job> keep`, `claimed <job> recreate --yes` |
| Hand over again (7.6) | `hcimig ctl handover <job>`, or `hcimig ctl act handover --cause handover:tenant-one --yes` |
| Start outside the tenant (7.6) | `hcimig ctl act start-anyway --ids <job> --yes` |
| Another address on the new VM (5.7) | `hcimig ctl address <job> 198.51.100.20/24`, `address <job> source`; those that need one: `hcimig ctl machines --other-network` |
| Change the target | `hcimig ctl target <job> --pool Pool-A --tenant tenant-one --vm-group finance --network vpc:sub-1`; many: `hcimig ctl act set-target --ids <job>,<job> --destination hci-b --yes` |
| Remove machines (7.8) | `hcimig ctl delete <job> --yes` (`--with-vm` also deletes the new VM); many: `hcimig ctl act remove --ids ... --with-vm --yes` |
| Collector (2.1, 9.2) | `hcimig ctl collector deploy vc-north`, `collector status vc-north`, `collector update vc-north --wait` |
| A destination's settings, such as the network for the copies (5.8) | `hcimig ctl destination`, `destination hci-a --set copy_network=Edge/copies` (`--set KEY=` with nothing behind it takes the setting away) |
| Check a platform | `hcimig ctl check hci-a` (`--deep` also makes and removes a test VM, or a snapshot of `--vm`) |
| Remove hcimig's left-over reference points on a Hyper-V host (9.4) | `hcimig ctl check <connection> --remove-left-over` |
| Remove hcimig from a source or a Hyper-V host | `hcimig ctl node uninstall <node>` |
| Install commands, the new VMs' key (9.4) | `hcimig ctl enroll 7d`, `hcimig ctl enroll renew now` |
| Machines at other sites or in a closed network (2.5) | `hcimig ctl wan status`, `wan enable --address mgr.example.com:443`, `wan join-code --for hyperv` |
| The manager's own network | `hcimig ctl network --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53` |
| Backup, restore (10) | `hcimig ctl backup FILE`, `hcimig ctl restore FILE --yes` |
| Take over (10.3) | `hcimig ctl takeover <job> <manager-id> --yes` |
| Report (8.13) | `hcimig ctl report -o report.html`, `report --wave w-finance --lang th -o wave.html`, `report --group erp-shop -o erp.html` |
| Plan to have approved (8.13) | `hcimig ctl report --as-plan --wave w-finance -o plan.html` |
| Hand-off files of a wave (8.10) | `hcimig ctl report --csv --wave w-finance -o machines.csv`, `hcimig ctl report --cards --wave w-finance -o cards.csv` |
| Who is told (8.11) | `hcimig ctl notify`, `notify add-webhook --name "ops chat" --url-file FILE`, `notify test "ops chat"` |
| Cutover hooks (8.12) | `hcimig ctl hooks`, `hooks set before-start --url-file FILE --secret-file FILE`, `hooks test before-start` |

`hcimig ctl help` lists every command and flag, `hcimig ctl help machines` those of one command. A flag that the
command does not take is refused, and nothing is done.

Exit codes: 0 ok, 1 error, 2 a command line it does not understand (and `list apply` without
`--yes`, after the preview), 3 timed out, 4 job failed (or a check is blocked), 5 something was refused
in `act`, `batch` or `list apply`.

There is no CLI command for accounts, mapping rules, waves themselves, options or the audit record:
use the console or the API (docs/api.md).
