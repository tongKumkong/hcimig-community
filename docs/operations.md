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
you rarely need to.

**It never touches a production source by default.** What is done to the source at the cutover is
`keep` unless someone chose otherwise: nothing, the source keeps running on the network. The other
choices are `disconnect` (its network cards are disabled in place, it keeps running) and `shutdown`.
Nobody chooses for you. The source's disks are only ever read.

A consequence: with `keep`, the source and the new VM must not be on the same network with the same
address at the same time. That is why a job made by a hand-written API request leaves the new VM off
after the cutover (`start_destination` defaults to `false` in `POST /api/jobs`). The console and the CLI
ask.

---

## 2. Planning

### 2.1 One collector per VMware site

Without a collector, the manager reads VMware disks itself: every block crosses the link to the manager
only to be compared. A **collector** is a small VM the manager puts at a VMware site (2 CPU, 4 GB, no
disk, one e1000 card, started from a copy of the boot image in COLLECTOR mode). Readers then run on the
collector, next to the disks, and only changed, compressed blocks cross the link. See reference.md,
"VMware site on a slow link: the collector".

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

### 2.2 What the manager limits, and how it adapts

A copy passes through **gates**. When a gate is full, the copy waits its turn and starts by itself. The
row shows what it waits for (`queue_for`), its place (`queue_pos` of `queue_len`) and the machine it
waits behind (`queued_behind`). A cutover never waits at a gate: neither its final copy nor the copy
before it.

| Gate | Starts at | Ceiling (default) | Setting (`POST /api/options`) | How it adapts |
|---|---|---|---|---|
| One source host (an ESXi host) | 1 copy | 4 | `copies_per_host_max` (1 to 16); `copies_per_host` fixes a number instead | measured, see below |
| One datastore the new VMs write to | 4 copies | 16 | `copies_per_datastore_max` | measured |
| One other site (a collector, a Hyper-V host, or an address at another site) | 4 copies | 16 | `copies_per_site_max` | measured |
| All copies of this manager | – | 100 | `copies_total_max` | a ceiling only |
| New VMs created at once on one destination platform | 2 | 8 | `creates_per_destination_max` | measured |
| Readers a batch starts at once | 4 | 32 | `batch_parallel_max` | measured |
| SCP hand-overs at once in "Hand over again" on many machines | 2 | 8 (at most 100) | `handover_parallel_max` | measured |

0 in any of these settings means "the default".

In the console they are in *Settings > Copying and cutover > Ceilings for large sites* (admins): one field
each, with its default; an empty field is the default, and only what you change is sent. The change is in
the audit record as `settings.change`, with the values.

**Free space on a source datastore** (`internal/spaceguard`, `internal/manager/spacefloor.go`): the last
two fields of that list are not ceilings but a floor. A running VMware VM is copied from a snapshot, a
running Hyper-V VM from a checkpoint, and that grows on the storage of the VM's disks for as long as the
copy runs. A datastore that fills up stops every VM on it, so hcimig keeps a part of it free:

| Setting (`POST /api/options`) | Default | Range | Meaning |
|---|---|---|---|
| `source_free_pct` | 5 | 1 to 50 | this share of the datastore (or the volume of a Hyper-V host) stays free |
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
- **What happens to the machine**: it is not a failure to look at. Its line says "waits: its source
  datastore is short of free space", with the datastore, its free space and the floor, and the copy is
  tried again by itself after 15 and 30 minutes, then 1, 2, 4 and 8 hours. Only when the sixth try finds
  the datastore still short does the machine count as one that needs you.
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
- **Nutanix, SCP, HCI as a source**: no look. A Nutanix snapshot does not grow in a file next to the
  disk, and the container's free space is not in a call the reader makes for a VM.

Built and tested against simulated platforms; not yet run against a real datastore that fills up.

**Per host** (reference.md "Several machines of one host", `internal/manager/pace.go`):

- A host starts with one copy at a time. Each copy reports how much it read and how long the host took.
  The manager adds that up per host: MB/s in total, and milliseconds per MiB.
- When another machine of that host waits and the running copies have been measured, the one that
  waited longest starts as a **try** with one more at once.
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
  has read its source (the new VM adapts the system), they go on by themselves. Each one's record says
  "gives way to the cutover of <name>" and, at the end, either "this copy goes on" or, when the host's
  or the site's own line still holds it, "this copy takes its place in the line again (waits for …)".
  The copy before a cutover (its source keeps
  running) and other final copies do not give way. What it costs the paused copy: its next pass reads
  again what was written since its last good copy (all of the disk where the source keeps no record of
  its writes, such as a first copy) and sends only what the new VM does not have yet. A paused copy
  that was comparing every block goes on from what it compared where that is provably right: section
  8.6, "When a paused or stopped copy goes on".
- A source that names no host (an agent inside the machine, Hyper-V, Nutanix) is not held at the host
  gate.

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

**Adding VMs in a batch** (`internal/manager/batch.go`): a batch starts a reader for each VM, 4 at
first, one more each time a reader reports in within a minute, half as many when one fails or takes
over 3 minutes, never more than `batch_parallel_max` (default 32). A VM whose reader does not report in
within 10 minutes is `refused` with "its reader did not report in within 10m0s".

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
- a CSV with hcimig's own column names. `docs/example-list.csv` is a small one to copy.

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
  **why** (an RDM, an independent disk, a disk shared between VMs, a vSAN or vVol datastore);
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
| `owner`, `note` | who to ask, and anything worth knowing. Kept with the machine and written into its trail |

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
(one file per machine that reported in), `archive.json`, job logs in `joblogs/`, the sign-ins when they
are kept. `state.json` only holds a sentence for an older release (below). Leave **at least 2 GB free** for state, job logs and backups at
20,000 machines. Logs are capped (500 MB by default, `--log-cap-mb`); the
audit record is not part of that and keeps its own ten files of 20 MB. Running jobs keep their current
log file; if the cap is reached with only running jobs left, the oldest part of the busiest job's log
goes first and the manager warns (step `logs.cap`): at thousands of running jobs, raise the cap.

Recommendation, with headroom over the measured heap:

| Machines | vCPU | RAM | Data disk |
|---|---|---|---|
| up to 1,000 | 2 | 2 GB | 1 GB |
| up to 5,000 | 4 | 4 GB | 5 GB |
| up to 20,000 | 8 | 8 GB | 20 GB |

This is a recommendation, not a measured limit. The manager started from the boot image runs from RAM
and needs 2 GB for that alone, so do not go below the first row.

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
are the destination's or a mapping rule's. Operators and read-only accounts can save the report and its
CSVs of the machines they see. Settings, destinations, mapping rules, waves themselves, other connections,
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
- An account changes its own password in the console; an admin can end all sessions of an account: the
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
cutover starts: the speed limit, the copy priority on the source (an agent on a running machine, or a
Hyper-V host: low, the default, or normal), the data path, pausing writes during the final copy, starting the new VM
after the cutover, removing the agent, keeping the MAC addresses, the disk type the new VM starts from
(VirtIO when its system has the driver, or IDE), and what is done to the source at cutover. Until the new VM is made, the same form has its size: CPU and memory (the source's values are
shown; memory is rounded up to a multiple of 512 MB). Once the VM is made, change its size on the platform
after the cutover, or make the new VM again. A change holds from the next copy; nothing is done to the
source or the new VM when you save.
The disks to copy are fixed at the set-up: to change them, remove the machine and set it up again. For
many machines at once: *All machines*, tick them, **Change settings…**. Every setting there starts at
"Leave as it is", so only what you choose is sent and each machine keeps the rest; machines whose cutover
has started are refused with the reason. The same from a script: `POST /api/machines/act` with action
`settings` (docs/api.md).

*Change where it goes* can still change the destination, datastore and networks until the new VM is made.
For an HCI destination the form has **Networks of the new VM**: one choice per network the source's cards
are on ("Cards on VM Network"), each "As the destination" unless you choose one of the HCI's networks. The
same part is in the set-up form, the batch form, a mapping rule and a wave, where it says "All cards" when
the source's networks are not known there.
After that the datastore is shown as a fact: "The new VM is already on this datastore and hcimig does not
move it." The API and CLI refuse it with the same reason. To put it elsewhere, move it on the platform
(storage migration), or tick **Make the new VM again with these settings** in the same form. hcimig then
deletes the new VM it made, with its disks, and makes it again with the destination, datastore and
networks you chose. You type the machine's name to confirm. What it costs: everything copied so far is
lost and the first copy runs again in full; a planned cutover is dropped. Sangfor HCI and SCP keep the
deleted VM in their recycle bin for a time, and its disks take their space on the datastore until it
leaves the bin: empty it on the platform first if the datastore has no room for both. The source is not touched. It
is not offered while a copy runs or for a VM you made by hand.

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
- `limit_mbps`: caps each job's rate, while the machine is in the wave.
- `max_copies`: copies of this wave at one time, inside the global limits of section 2.2.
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
`problems`, `paused`.

Filling a wave: give `wave` in a batch (`hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance`),
or move machines with the action `set-wave`:

```sh
hcimig ctl act set-wave --cluster Cluster-A --group to-start --arg w-finance --yes
hcimig ctl act set-wave --ids a1b2c3d4e5 --arg "" --yes      # take it out of its wave
```

Wave actions (`POST /api/waves/w-finance/<action>`): `add`, `remove`, `start-copies`, `plan-cutover`
(at `window_start`, or `{"at": "..."}` inside the window), `pause`, `resume`.

**Planned cutovers.** At the planned time, a cutover starts by itself if the machine is copied and its
source is online. While a copy still runs or the source is offline, it waits. The job's log says
"the planned cutover waits: a copy is still running. It starts by itself as soon as that has passed,
until 23:00 UTC" (the reason and time vary). If it still cannot start one hour after the planned time,
or the wave's window is over, it is not started and nothing is changed:
"the cutover planned for 2026-12-12 22:00 UTC was NOT started: 1h0m0s later a copy is still running;
the cutover window of wave w-finance is over. Nothing was changed. Plan it again, or cut over by hand".
The machine's page says both as well, under the plan: "It is waiting: the source is offline" while it
waits, and "The cutover planned for ... did not start: ... Nothing was changed. Plan it again, or cut
over now." afterwards, until you plan it again or cut over.

**The morning after.** You do not have to open each machine to find these. *Today* and the wave's page
count them: "3 planned cutovers did not start" with **Show the 3**, and a quiet line for those past their
time and still waiting (they start by themselves). In *All machines* the filter **Planned cutover** has
*Planned*, *Past its time, waiting* and *Did not start*. A machine leaves the count when its cutover is
planned again or done, or when you choose **Clear this note** on its page (for many:
`hcimig ctl act plan-cutover --plan missed --arg off --yes`): that says you saw it, and the machine's
record keeps the line.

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

For one machine: `hcimig ctl plan <job> "2026-12-12 22:00"` (local time), `off` cancels. For many:
`hcimig ctl act plan-cutover --wave w-finance --group ready --arg "2026-12-12 22:00" --yes`.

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

**The cutover of a group**

Asked for with *Cut over the group…* on its page (the group's name is typed), with
`hcimig ctl app-group cutover erp-shop --yes`, at a planned time (*Plan the cutover…*, or
`hcimig ctl app-group plan erp-shop "2026-12-12 22:00"`; `off` drops it), or by its wave: a wave's
*plan the cutover* plans a group once, for all its machines, when every machine of the group that is
still to cut over is in that wave; otherwise those machines are refused with that reason.

1. **Nothing is changed unless every machine is ready.** Each must have a good copy and pass the checks
   a single cutover makes. The refusal lists what is missing, machine by machine; the group's page
   shows the same list before anybody asks. A planned cutover that cannot start within one hour of its
   time is not started, and the group says why. While the group's cutover runs, the copies its machines
   make on their own interval are left out.
2. **A copy first.** What a single cutover runs before its final copy (the catch-up of what was written
   since the last copy, or the compare of a change record that is not proven) runs for every machine
   while every source keeps working. These copies take their turn at the limits like any copy. When
   one of them fails, the group's page names the machine and why at once. A copy that hcimig does not
   try again by itself holds the group at once; one that it tries again holds the group when it still
   fails after the group's hold time (*Hold the group after*). The choices are those of step 5: *Try
   again* (now, without waiting for the automatic try), *Start the ones that are good* (the failed
   machine is left out, the rest goes on to its final copies), *Give up*. Nothing was changed yet.
   A copy that **cannot reach its new VM** and keeps trying (its connection refused or lost, the
   reader's attempts 1 to 20) is named on the group's page from its first failed attempt: "its copy
   before the cutover cannot reach the new VM, retrying since <time>, attempt N of 20". It holds the
   group, with the same choices, when it has made no progress for the group's hold time counted from
   the cutover's order (or from its last progress), without waiting for the copy to give up. *Try
   again* then gives it the hold time once more (its copy goes on trying by itself); *Start the ones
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
   its copies: a source that is shut down or disconnected before its final copy (VMware, Hyper-V or SCP
   VM read without an agent, with that choice) is confirmed off; an agent says that its writes are
   paused (Linux with "Also pause writes"), its shadow copy is made (Windows) or its source is opened;
   a VM read through its platform says its snapshot is made. So nothing in front still talks to what
   is behind it once that is copied. A source that does not say so within 2 minutes is not waited for
   longer (its record says so). The moments are recorded per tier in the group's record and in the
   report. Final copies read from one source host start 15 seconds apart.
4. **No new VM is started until every machine is that far.** A machine whose final copy and adaptation
   are good is switched to its own disk and waits, not started. Its page says "Ready, waiting for its
   group".
5. **If one fails, nothing is started.** The others wait, switched and not started, for 30 minutes (per
   group: *Hold the group after*). Then, or at once when a machine failed for good, the group is **held**
   with one reason, and waits for a person:

   | Choice | What it does |
   |---|---|
   | *Try again* (`app-group retry`) | the failed machines' cutovers are started again; the others keep waiting |
   | *Start the ones that are good* (`app-group start-good --yes`) | the machines that are not ready are left out of this cutover and the rest goes on. Your name and the machines left out are written into the record. A machine left out stays as it is, or ends its own cutover by itself, and is cut over alone later |
   | *Give up this cutover* (`app-group give-up --yes`) | no new VM is started. Sources that were shut down or disconnected for it come back in start order, tier 1 first, and each machine's record says what its reader found (section 8.4, "When a held cutover is given up"); the new VMs that were switched go back to the hcimig image, so the next copy sends only what changed. The group can be cut over again |

   A hold ends by itself when its cause is gone (the machine that was behind became ready).
6. **Sources off, then the start by tier.** When every machine is ready, the sources that are still on
   are told what was chosen for them, in reverse start order. Then the new VMs start: tier 1, and each
   next tier when the tier before is **up**. A machine counts as up when its guest tools answer; where
   no tools are reported, when the platform says it runs and the tier's wait is over (2 minutes; per
   group: *Wait after a tier starts*); a hand-made VM counts after the wait; a machine set not to start
   its new VM counts at once. If a tier is not up after 20 minutes, the group is held and names the
   machine it waits for; *Try again* waits longer, *Go on without it* starts the next tiers on your word.

From step 6 on there is no way back by hcimig, as after any cutover (section 8.8).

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
read by its own agent) pauses them only once the new VM has answered on the data connection (connected,
and the token handshake done): while the new VM cannot be reached, its attempts are those of any copy
and the writes are not touched (the record says "This machine's writes are NOT paused"). While they are
paused the connection is watched closely (a ping every 5 s; a read or write that makes no progress for
20 s ends it; on Linux the kernel ends it when data stays unacknowledged for 10 s), and a lost
connection gets one window of 30 s counted from when the new VM was last heard. So the writes go on
again at most about 30 s after the link went silent, and this final copy ends as failed; the next try
is a new final copy that again pauses only once the new VM answers.

**Going back after a group cutover.** When a person goes back from the cutover of machines of a group
(section 8.8), the group's state is `went-back` and each such machine says *Went back*, not "up".

**While a group is cut over**, its machines take orders from the group only: a single stop, copy or
cutover of a member is refused with "this machine is in the cutover of application group erp-shop,
which is running". When no group cutover runs, a member can still be cut over alone; the dialog and the
command line say first that it is in a group and where the group's cutover is.

**A manager that stops while a new VM is being started** (a crash, a power cut) asks the platform when it is
back, before it does anything: a new VM that runs ends the cutover, one that is off was not started and
the source is put back. Until the platform answers, the machine says "the platform is asked whether it
runs", and no copy, start or removal is taken.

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
`GET /api/migration-report?app_group=erp-shop` for one group); the CSV has the columns `app_group`
and `app_tier`.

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
- **No network**: the row says **No network to copy on**; create one in SCP, or sign in to the HCI.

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
subnet; the console's set-up form has no field for that yet (command line and API only).

**The address inside the system.** A Windows with a fixed address gets the address chosen here at its
first start, with the subnet's mask and gateway and the source's DNS servers. With no address chosen, it
gets the source's back when that is in the subnet, and otherwise keeps DHCP and takes what the subnet
gives. A Linux with DHCP takes the subnet's address. The files of a Linux with a fixed address are not
changed by hcimig; Sangfor's guest tools set the subnet's address once they are installed, some minutes
after the first start (seen on CentOS 7 and Windows 7). With the tools install switched off, hcimig warns
and you set the address on the new VM's console.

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
refusal is a `400` (in a batch: the VM's `reason`). Each sentence, what it means, what to do:

| Sentence (as printed) | Meaning | What to do |
|---|---|---|
| "tenant tenant-one has 1 cores left in pool Pool-A: needs 6 (this machine and 2 others waiting for this tenant and pool)" | not enough CPU quota for this VM plus the ones already waiting | raise the quota in SCP, or move some machines to another tenant or wave |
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
| "resource pool Pool-A is HCI 192.0.2.11, which has 2 destinations (hci-a, hci-a2): say which one (destination)" | the pool's HCI has several destinations | add `destination` |
| "destination hci-b does not make VMs on HCI 192.0.2.11, the cluster of resource pool Pool-A (that HCI's: hci-a)" | destination and pool do not match | use the destination of the pool's HCI |
| "there are 2 SCP connections (scp-one, scp-two): say which one (scp)" | ambiguous | give `--scp` |
| "there is no SCP connection: add one first (Connections, kind scp)" | none set up | add it |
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
| Boot image in SCP (an image you named) | that the ISO image the destination names is in SCP, ready, and in this pool | a block, because nothing is uploaded in its place: "SCP has no image "..."": upload the boot ISO in SCP, or let the manager upload it |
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
image is uploaded by the manager by itself, once per pool; **Use an ISO image already in SCP** is for a site
where you put this manager's boot ISO into SCP yourself (download it from the console's header). It must be
the current one: after a manager update, upload the new ISO and choose it again. SCP does not say where an
image's file is. One that is not where SCP puts the images uploaded through its API is refused by its path
(SCP 6.12.0: "The ISO file does not exist. Please check the CD/DVD configuration of the VM and try again.";
6.11.3: "The image file (...) does not exist"); the VM is then made without it and the image goes into its
CD drive by id, so that VM has no tools ISO (next paragraph). That the 6.12.0 sentence is taken so is
tested on the fake SCP, not yet on a real one.

**A new VM without HCI's tools image.** When SCP did not take the boot image by its path, the VM is made
with the image by id and has no tools ISO; the same after *Start it from the boot image again*. The
machine's page and the Cut over dialog say so before the cutover: the tools are not installed by themselves
(a Windows system then starts from an IDE disk); install them from the VM's page in SCP afterwards.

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
   the network changes.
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
SCP ..."), next to **Try the 12 refused again**.

A machine that goes into a pool names its sixth step "Running in SCP"; handed over, its state reads
"In SCP" in both lists (`in_scp` on its row). The last column of the board is "Running on HCI or in SCP"
when the manager has destinations of both kinds.

**A failure never undoes the cutover.** The new VM is ready but not started, and the source was not
touched, unless it was shut down or taken off the network before the final copy: then it stays so, the
machine says "THE SOURCE IS OFF", and a third choice brings it back (7.6). The detail says:
"cut over; not yet in tenant tenant-one: <SCP's message>. The new VM is ready but not started, and the
source was not touched: hand over again, or start it under the admin project (Start outside the tenant)".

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
  rest of the cutover follows (what was chosen for the source, then the start).
- **Give up, bring the source back** (console, or `POST /api/jobs/<id>/stop`): offered when the source was
  shut down or taken off the network before the final copy, because then nothing of the machine runs
  while the hand-over waits (the machine's page says "THE SOURCE IS OFF"). The new VM is not started, the
  source is started or connected again, and the machine is copied again before its next cutover.
- **Start outside the tenant** (console "Start outside the tenant", act `start-anyway`): runs the rest of the cutover now, with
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

Refusals of these actions: "this job is not handed to SCP"; "the hand-over to SCP happens at the
cutover: this job is not cut over yet"; "only a cutover whose hand-over to SCP failed waits to be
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
source is never touched.

- The dialog names the new VM hcimig made and where it is: "Its new VM erp-01 stays on hci-a, running
  hcimig's boot image. Setting this machine up again makes another VM and copies everything again."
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
  finished migration among them is refused with the reason and stays in the list, the others go. CLI:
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
| a cutover that waits: source not confirmed off, its address answers, a source started by hand | 8.4 |
| what happens to the source when a held cutover is given up | 8.4 |
| compare every block before the cutover (verify) | 8.5 |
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
and how the hand-over to SCP stands for each machine.

Every machine is in one **group**:

| Group (API) | Console label | What it means |
|---|---|---|
| `problem` | Problems | failed (and not being retried), source or new VM not reporting, or the SCP hand-over failed |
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
| `failed` | Migration stopped | problem (moving while it retries by itself) |
| `src-offline` | Source not reporting | problem |
| `rcv-offline` | New VM not reporting | problem |
| `handover-failed` | Hand-over failed | problem |
| `done` | On HCI | done |

### 8.2 Causes

A machine that is held up has a **cause**, a stable key you can filter on (`--cause`). The text is what
the Today page and the filters show (`causeText` in `internal/manager/machines.go`):

| Cause key | Text on screen | What to do |
|---|---|---|
| `other-manager:<id>` | "Another manager (<id>) is copying these VMs" | section 10.3 |
| `collector-offline:<name>` | "The collector or Hyper-V host <name> is offline" | open the collector VM's console; check its network; it comes back by itself |
| `source-offline:local` | "The source is offline" | check the source machine or its agent |
| `source-offline:<site>` | "The source at <site> is offline" | check the link to that site |
| `receiver-offline:<destination>` | "The new VM on <destination> does not report in" | open the new VM's console on HCI; the boot image menu shows network status |
| `connection-locked:<connection>` | "The connection <connection> needs its sign-in" | sign in to that connection again |
| `vm-late:<destination>` | "The new VM on <destination> was started but has not reported in: open its console on the platform" | section 12, "The new VM never reports in" |
| `vm-claimed:<address>` | "Another machine (<address>) claimed to be its new VM; refused" | check the machine at <address>: it holds the enrollment secret and copied the new VM's MAC (section 6 of docs/security.md); the job goes on with the VM bound first |
| `destination-blocked:<destination>` | "The destination <destination> cannot create VMs (see its check)" | open the destination's check (`hcimig ctl check hci-a`) |
| `destination-full:<destination>` | "The destination <destination> has no room now" | free space or memory on HCI; it continues by itself |
| `handover:<tenant>` | "Cut over, not yet in tenant <tenant>" | section 7.6 |
| `handover:admin` | "Cut over, not yet in its SCP group and networks" | section 7.6 |
| `retrying:<step>` | "Failed at <step>; tried again by itself" | usually wait; it retries 1, 2, 5, 10, 15 minutes |
| `failed:<step>` | "Failed at <step>" | read the trail (section 12) |
| `failed:<step>` of a cutover held for a person | "The cutover waits for a person: an address of the source answered on the new VM's network" (or "...: the hook before the start did not agree", "...: the source is not confirmed off") | section 8.4 (8.12 for the hook) |
| `agent-service` | "Installed, but its service has not reached the manager" | section 12, "The agent's service never reached the manager" |
| `check-look` | "Migrated, needs a look" | section 8.7a |
| `went-back` | "A person went back after the cutover: decide what is next" | section 8.8 |

Today's summary (`/api/summary`) lists every cause with its count and up to five machine names.
`hcimig ctl machines --group problem` lists the machines themselves, with a cause column.

### 8.3 Before the window

1. All machines of the wave are `ready` (In sync). `hcimig ctl machines --wave w-finance --group ready`.
2. No `problem` in the wave: `hcimig ctl machines --wave w-finance --group problem`.
3. Read the **cutover forecast** on each machine's cutover dialog (or `cutover_forecast` in
   `GET /api/jobs/{id}`):
   - "The final copy reads only what changed since the last copy." (VMware change tracking)
   - "If nothing changed since the last copy, nothing is re-read." (a powered-off VM, a machine started
     from the boot image)
   - "This source can't track changes, so every disk is compared in full."
   - "Expected cutover time: about 3 min." or "Expect about 25 min, over 5 minutes. Plan the downtime
     for that." The target is 5 minutes from the click to the new VM started. The estimate is the last
     copy of the same kind plus about 60 s for the adaptation and the switch.
   - "No estimate yet. Run one more copy to get one."
   - "If the last copy is over 10 minutes old, recent changes go first." (a catch-up copy before the
     final one, while the source keeps running)
4. Check what each machine does to its source (`keep` by default). If you chose `keep`, take the source
   off the network yourself before you start the new VM.
5. Read "Checked before starting" on each machine's page: domain controllers, databases, services to
   stop and encrypted disks are decided before the window (below).
6. For SCP: the quota checks run again at the cutover. Run the dry run (section 5.4) the day before.
7. Look at **Short cutover** on each machine (`short_cutover` in `GET /api/machines`): yes or no, and
   why. A "no" means that machine's final copy reads its whole disks: plan its downtime by size, or
   fix the reason first (table below).

#### Domain controllers and database servers

Read "Checked before starting" on each machine's page (API: `guest_roles` of the job; for a VM read
through its platform it is filled after the first copy). A machine found to be a domain controller is
cut over only with its source shut down or off the network before the final copy (`source-after`
`shutdown` or `disconnect` on VMware, Hyper-V and SCP), or on a person's recorded word
(`hcimig ctl accept-role <job> domain-controller`); decide which before the window, because a wave's
"plan cutover" lists such a machine as refused with the reason. While such a cutover waits for a person
(an address that answered), the source stays off; a cutover whose source ran again after its final copy
is not let go on from that copy (8.4). For SQL Server, Exchange and the Linux databases the line names
the services to stop for the final copy. The whole of it, with the usual alternative of building a new
domain controller: [after-migration.md](after-migration.md), section 13.

**Each copy of a Windows VM read through Hyper-V counts inside it as a backup** (the checkpoint is
taken with the guest's backup service): Active Directory notes a backup time at every copy (event
1917), so its warning about a domain controller without a backup stays silent while copies run,
although hcimig asks for a backup of the type copy: keep your own backups going. SQL Server notes a
copy-only backup and truncated no log (seen on the test lab); Exchange is untested. The quiesced final
copy on VMware is untested in this respect. Details: [changes.md](changes.md), sections 3.1 and 3.2. A
Windows agent tells the writers that no backup was made, and Active Directory notes nothing (section
2.3 there).

#### Windows with the agent: services to stop before the final copy

**A Windows machine with the agent keeps running and writing during and after its final copy: nothing
pauses it.** Its final copy reads one shadow copy set of all volumes, taken with the applications'
writers, so a database arrives as its own backup would hold it; what is written after that moment is
on the old machine only. For a machine whose data must be complete: in its cutover dialog, name the
services to stop before the final copy (**Services to stop before the final copy**: the names
`sc query` shows, for example `MSSQLSERVER, SQLSERVERAGENT`; `hcimig ctl act settings --arg
'{"stop_services":["MSSQLSERVER"]}'` for many). They are stopped on the source right before the final
copy, started again by hcimig if the cutover does not happen, and left stopped after it. Save the
names before the window: the machine's record then says whether the source has services of these
names and which services depend on them and are stopped with them.

#### Encrypted disks (BitLocker) and the new VM's TPM

hcimig never asks you to decrypt a source first. What happens depends on the route the machine is
read on, and "Checked before starting" says it for each disk:

- **Read through its platform (VMware, Hyper-V, Nutanix, SCP, HCI) or by the boot image**: a BitLocker
  volume is copied as it is, still encrypted. When it is the Windows system volume, nothing can be
  adapted at the cutover (no VirtIO driver, no HCI tools, the disk stays on IDE), and **Windows asks for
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

| Source | What makes its cutover short | What breaks it (the next copy then compares everything, once) | Proven |
|---|---|---|---|
| VMware VM, powered off | Nothing was written: 256 check blocks per disk | The VM was started in between | yes (67 s cutover) |
| VMware VM, running | Changed-block tracking (turned on by the first copy) | Tracking switched off in Settings; a snapshot or tracking reset by others; a disk resized | yes (test lab: ESXi 6.5 through vCenter 6.7; two running VMs, each compared whole before its cutover, nothing missed) |
| Hyper-V VM | Resilient change tracking: a reference point kept after each copy (at most two per job, and one more while a copy paused or stopped part way waits to go on; removed when the job is deleted or moved; listed in the host check, section 9.4) | Configuration version below 8.0 (upgrade it); checkpoints turned off; the reference point removed by others (the copy asks Hyper-V first and says so); the host's record of reference points lost; a disk resized | yes (test lab: one Windows Server 2022 host; Linux guests, and two running Windows Server 2022 guests under steady writes, each compared whole before its cutover, nothing missed). A disk whose id Hyper-V does not accept (seen on a `.vhd` file) is compared whole |
| Nutanix AHV VM | The machine's setting "Track changes with a protection domain" (Automatic by default: a protection domain holding only this VM is added on the cluster for a VM in none; "Also use the VM's existing protection domain" adds hcimig's local snapshots to the domain a VM is already in; Off: none): changed regions between the protection-domain snapshot kept from the last good copy and the new one (at most two per job, so a failed or retried copy still asks Prism; removed after the cutover and when the job is deleted or moved). Off, or a VM already in a domain under Automatic: every copy compares the whole disks | Setting Off; the VM in another protection domain (Automatic), or in a Metro Availability, synchronous or inactive one; a kept snapshot deleted or expired (7 days); a disk resized; any error from Prism | no (on a real AOS 7.3 cluster: every Prism call of the route, and two snapshots read over iSCSI with the changed regions checked against the data; a whole migration has not run, nor the existing-domain case) |
| Agent inside a running Linux (managed) | The kernel's block trace since the last copy | A restart of the agent or the machine; lost trace events; a kernel without the trace | no (real-kernel tests only) |
| Agent inside a running Windows (managed) | The disk I/O event trace (ETW), checked by a self-test at the agent's start | A failed self-test; lost events; a restart of the agent or the machine; write counters that disagree with the trace | run on the test lab on Windows Server 2022 (two migrations under load, nothing missed) and once on Windows 7 SP1; not yet compared whole on other Windows versions. Trusted by default since 2026-12-23: no compare before the cutover; set the machine's change record to "checked" to have it |
| Machine started from the hcimig image | The kernel's write counters did not move: 256 check blocks per disk | Anything written to the disks while it ran | yes (test lab: CentOS 3.9, 4.8 and 5.4 machines; every compare of the whole disks after an "unchanged" copy found nothing) |

When a copy could not use the tracking, its log says why (step `source.changed-areas`), and the
machine's Short cutover turns to "no" until a copy that can use it again.

**VMware's change tracking does not answer.** VMware can give change ids and still refuse every
question about them (`FileFault`). Each copy tests this. The machine's page and the cutover dialog
then say so, with the expected time: every copy compares the whole disk, the final one too. **Reset
change tracking** (or `hcimig ctl reset-tracking <job>`) switches the tracking off and on again on the
running source VM and starts a copy that compares everything. The next backup that uses the tracking
reads the whole disk once. When the page still says it after that copy, plan the cutover for a full
compare, or shut the source down first. Tested on fakes only.

#### A record that is not proven is checked

A record that says too little means blocks that are
never copied: a new VM that boots and is silently different. So each kind of source has a mode
(`change_record` in `POST /api/options`; a machine can override it with the action
`change-record`):

- **Checked** (the default for every record marked "no" above). Copies use the record and also
  compare a random sample of blocks outside what it reported, at fresh places every copy (about
  0.1 % of the disk, at most about a minute of reading). Before the cutover, hcimig first compares
  the whole disk while the machine keeps running. The cutover dialog says so: "this source's change
  record is not yet proven on real systems: hcimig compares the whole disk first, about 20 min, the
  machine keeps running; the cutover itself then takes about 3 min". For a planned cutover, or a
  wave's "plan the cutover for all", that compare starts by itself so that it ends 15 minutes before
  the planned time. Compares on one host run one after the other, and the plan lists the machines
  whose compare cannot end in time. After the compare, the final copy relies on the record only for
  the minutes since.
- **Trusted** (the default for a proven record): the record is used, with the fixed check blocks
  only.
- **Off**: every copy compares everything, as if the source had no record.

If a sampled block or the compare finds a difference the record did not report, the copy repairs it
and the machine's record is distrusted for good: every later copy compares everything. The machine
page and Today say "the change record of ... missed N blocks: repaired; short cutovers are off for
this machine". If this happened in the compare just before a cutover, the cutover does not start:
choose Cut over again to go ahead with a final copy that compares everything. The diagnostics
bundle has every such case in `records.json` (kind, platform version, offsets, what the record
said). `/api/summary` counts them per kind. Please send the bundle: it is how a record gets proven or
fixed.

### 8.4 During the window

In short: planned cutovers start by themselves; a cutover that cannot finish safely stops **before its
new VM is started** and waits for you, in Problems. The three reasons it waits are below, each with its
ways on; giving the cutover up puts the source back as it was.

- Planned cutovers start by themselves (section 6). To start by hand:
  `hcimig ctl cutover <job> --yes`, or for a wave `POST /api/waves/w-finance/plan-cutover`.
- Watch the **Problems** group. Each problem says its cause and the actions that fix it.
- `hcimig ctl wait <job> --state done` returns only after the SCP hand-over ended.
- In a wave, or with several machines chosen, each machine that waits does so on its own and counts as
  needing you on Today ("Your turn"); the others go on.

#### The source is not confirmed off

With "Shut the source down" or "Take it off the network", the new VM is started only when the source is
known to be off. When the source's platform says the order failed, says nothing within 90 s, or an agent
told to disconnect never answered, the cutover stops at its last step: the copy is complete, the new VM
boots from its own disk, and it is **not started**. The machine is in Problems ("Failed at: source shut
down or taken off the network") and its page says why. Three ways on:

- do nothing: the new VM starts by itself when the platform reports the source off (a guest that takes
  long to shut down);
- **Tell the source again** (`POST /api/jobs/<id>/source-off`), for a source read through its platform:
  the order is given again, its word awaited, the new VM started;
- check the source yourself, shut it down or disconnect it by hand, then **Start the new VM**
  (`POST /api/jobs/<id>/boot`). The record says that a person chose to start.

#### The source's address answers on the new VM's network

At the end of the final copy, before anything is switched, the boot image in the new VM asks on the new
VM's own network cards whether the source's IPv4 addresses answer (a few ARP probes that set no address
and change nothing). Nobody answers: one line in the record, and the cutover goes on. Somebody answers:
**the new VM is not switched to its own disk and not started**, nothing is done to the source, and the
machine is in Problems ("Not started: the source's address is in use"). Its page names the address and
the MAC address that answered, and says whether that is the source itself or another machine.

Two answers stop nothing, and the record says why: an address the source had from DHCP, which the new VM
will not hold; and, for a new VM in an SCP tenant, an address outside the tenant's subnets (the look is
made on the network the copy runs on, not on the tenant's subnet).

This is what happens with the default choice "Leave it as it is" when the source and the new VM are on
the same network: the cutover ends waiting for you instead of starting a second machine with the same
address. With "Shut the source down" or "Take it off the network" the source's own answer is expected
and nothing waits because of it; an answer from another machine waits all the same. Ways on:

- take the machine that answers off the network (shut the source down, disable its cards), then **Look
  again and start** (`hcimig ctl start-held <job> look`, `POST /api/jobs/<id>/boot?arg=look`): the new VM
  asks again and the cutover goes on by itself when nobody answers;
- **Start anyway** (`hcimig ctl start-held <job> anyway --yes`): your word, recorded, for an address that
  is meant to answer;
- **Start with network cards disconnected** (`hcimig ctl start-held <job> cards-off --yes`; Sangfor HCI,
  not for a VM handed to SCP): the new VM starts with every card disconnected; connect them on the
  platform later;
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
read through its platform, which reports none, at the first address set in the copied system's own
settings.

A network device that answers for every address (proxy ARP) makes every cutover wait: set
`address_check=warn` for those machines (`--address-check warn`), or switch "Look for the source's
address before starting a new VM" off in Settings.

#### While a cutover waits, the source stays off

A source that hcimig shut down or disconnected before the final copy (a VMware, Hyper-V or SCP VM)
**stays off (or off the network) while the machine waits**, for as long as it waits: a source started
again while the new VM waits would write what the new VM never gets (seen on the test lab: a domain
controller wrote directory objects in between). It is started or connected again only when you give the
cutover up (below). If an older manager put the source back itself, letting the cutover go on makes a
new final copy first, with the source off again; for a domain controller it is refused: cut over again.

**A source started outside hcimig while the cutover waits.** The manager asks the source's reader what
the platform says now (VMware: power state and boot time; Hyper-V: state and uptime; SCP: power state;
for a source taken off the network: which cards are connected) about once a minute while the cutover
waits, and again before any release goes on (*Look again and start*, the look finding nobody, *start
anyway*, a hook's release). A source seen running is written into the machine's record at once, as a
warning with the time it started ("THE SOURCE WAS STARTED OUTSIDE HCIMIG (since about 09:52 UTC) …"),
and into its application group's hold. Then:

- a domain controller is refused, also on your word: cut over again;
- another machine is **not** shut down again by hcimig (somebody started it, perhaps on purpose) and the
  cutover keeps waiting: cut over again (a new final copy, with the source shut down first), or shut the
  source down yourself and then choose *start anyway*: the new VM starts from the old copy, and the
  record says that what the source wrote while it ran is not on it. *Start anyway* is refused while the
  source still runs: hcimig never starts the new VM beside it;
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
cutover* on the group's page, `hcimig ctl app-group give-up <group> --yes`; for a hook hold, **Stop**,
section 8.12) starts no new VM and puts the source back as it was before the cutover:

- a VMware, Hyper-V or SCP VM that hcimig shut down: its reader is asked to start it again; cards its
  reader disconnected: it is asked to connect them again. The record first says that the reader was
  asked, then, when the reader answers, what it found, also on the machine's line:
  - "The source VM was running already when its reader was to start it again (started outside hcimig):
    nothing was started" (for cards: "The source's network cards were connected already ...");
  - "The source's reader started the source VM again at 21:14:05 UTC" (or "connected the source's
    network cards again at ...");
  - "THE SOURCE COULD NOT BE STARTED AGAIN: its reader could not do it (...). Start it on its own
    platform by hand" (or "THE SOURCE'S NETWORK CARDS COULD NOT BE CONNECTED AGAIN ...").
  The first two end "Check that its application answers": do so.
- a machine shut down from inside (an agent, the boot image), or cards hcimig has no record of: hcimig
  cannot reach it; the record says what to do by hand (the table of section 8.8).
- a source that was off already before the final copy stays off.

The new VM, already switched to its own disk, is restarted from the hcimig image, so that the next copy
reaches it; where the platform cannot do that, the record and every refusal say to restart it from the
image first (*Start it from the boot image again* on the machine's page). The next copy compares
everything.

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
GiB, 8.2 GiB in use; 31.5 GiB of free space is not read". ReFS and FAT volumes, a volume whose shadow
copy failed, and everything outside the volumes (partition table, EFI partition) are read whole; the
line then says why. A FAT32 or exFAT volume with a drive letter is named as read without a shadow copy
(section 12, "read while Windows was running"), and every volume read so is read in full at the first
copy and after a change of the partitions, and then where the record of writes names a write. The space
outside every volume is read at every copy when it is at most 1 GiB per disk, and a copy after a change
of a disk's partitions (a volume made larger or smaller, a new or deleted partition) reads and compares
everything on that disk that is not the same volume at the same place ("the partitions of
PhysicalDriveN changed since the last copy"): a disk may hand back zeros there without a write. A
verify compares free space as zeros, so space freed since the last copy (a deleted file) is zeroed on
the new VM and is not counted against the source's record of written areas.

**Page file and hibernation file.** VSS does not keep the content of the page files (`pagefile.sys`,
`swapfile.sys`, and any other the registry names) or of `hiberfil.sys`: it reads differently through
each shadow copy without a recorded write. Their clusters are treated like free space: not read, zeros
on the new VM. The files stay; Windows sets up the page file at start, and a zeroed hibernation file
just means a normal start. One thing is lost: a crash dump that a blue screen left in the page file and
that Windows has not yet saved as `MEMORY.DMP`. Save such a dump before the cutover. The step says, per
volume, for example "C: page file and hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys
1.4 GiB)"; a file that cannot be looked up is read, and the line says why.

**Files Windows leaves out of shadow copies.** Windows deletes, inside every shadow copy, the files
listed in the registry under `HKLM\SYSTEM\CurrentControlSet\Control\BackupRestore\FilesNotToSnapshot`
(Windows Update logs, Outlook offline files, the shadow copy stores). They are not on the new VM, as
after any restore of a backup; their folders are. The copies made with the writers read the indexes of
those folders at every copy, as their deletion changes them with no write to the disk; the record line
says, per volume, how many ("C: 12 folder index(es) of files Windows leaves out of shadow copies …").

### 8.6 Keep the night quiet

In short: `act pause` on the other waves holds their copies and everything that would start by
itself; `act resume` lets them go on, and each goes on from what it had done.

Copies of other waves still run on their schedule. To hold them (the console: the wave's page,
**Pause the wave**; or *All machines*, filter by wave, tick them, **Pause**):

```sh
hcimig ctl act pause --wave w-payroll --yes      # a copy under way is paused; nothing starts by itself
hcimig ctl act resume --wave w-payroll --yes
```

A pause ends a copy under way (its source releases its snapshot or checkpoint; what it wrote stays on
the new VM) or waiting, and stops everything that would start by itself (schedule, creation, retry, planned cutover) until resumed. Pausing does not touch a
cutover that has started. The machine's line says "the copy was paused by the operator; blocks already
copied are kept: …", and the source's and the new VM's own lines say "paused by the operator" too (an
older source or new VM says "stopped").

#### When a paused or stopped copy goes on

A copy that only reads what was written since the last good copy goes on that way: its next pass reads
what was written since the last good copy and sends only what the new VM does not have yet.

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
broke off"), how much it does not read again, and why; a reader that was started again since says
"this reader keeps nothing of what the copy … had compared". A reader older than the manager compares
every block again, and the pause line says so ("its reader is older than this manager").

**On Hyper-V** the go-on needs a point Hyper-V can be asked from. A copy paused by the manager or by a
person, or stopped by a person, after it had compared whole blocks, keeps its checkpoint as one more
reference point, marked unfinished; a copy that failed keeps none. The next copy asks Hyper-V what was
written since that point and reads that again. Before it goes by any reference point (this one, or the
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

After a cutover hcimig checks what it can see of the new VM and says which of three it is: on the
machine's page, in its row in the list, and in `hcimig ctl job <job>`.

| It says | It means | What you do |
|---|---|---|
| **Migrated, checked** | the new system itself was seen up: the platform's tools answer in it, or it reported from its first start, or it accepted a connection on its address | nothing |
| **Migrated, not checked yet** | nothing has said yet that its system is up. This is not a failure: hcimig cannot see into this machine (no tools yet, no report, an address the manager cannot reach) | nothing at first. When it stays so, open the VM's console |
| **Migrated, needs a look** | something was found: the platform says the VM is not running or is gone; its fixed IP settings were not given back, or not all were set; data disks its system cannot see; it answered on its address before the cutover and does not answer now; or anything else the migration report finds that needs a person (the adaptation warned, a disk is hidden from the system, zeros where the source could not be read, a hook that did not answer, volumes read without a shadow copy, the new VM started although the source's address answered) | look at the VM's console. The page says what was found and what to do |

The page, `hcimig ctl job` and the migration report give the same verdict: the report's statements
decide it. When the report finds something the check's own rows do not, the check gets a row "The
migration report finds nothing to look at" that says "Needs a look" with the first such statement
(and how many more there are); it goes when that is put right. It is worked out by the manager in the
background, a few seconds after the check changes.

**hcimig changes nothing because of this check.** It does not stop, disconnect or change the new VM,
and it does not touch the source. It tells a person (notification `check.look`), and the planned
cutovers that are left in the machine's wave wait (below). The machine stays "Migrated".

Behind the line, the page lists what was checked and what each statement rests on: the VM was started,
its system is up, it answers on its address, its network cards have their settings, its data disks.
Each row is "Checked" (something looked, and it was right), "Done, not checked" (hcimig did it and
nothing has looked since), "Needs a look" or "Not checked". A row is never called checked when nothing
looked.

- **It answers on its address.** A few TCP connections from the manager to the machine's main address
  (Windows: ports 3389, 445, 135, 5985, 443, 80; other systems: 22, 443, 80, 3389, 445): once before
  the cutover, and up to six times in the 25 minutes after the start. No ping, no scan of other
  addresses, no data sent. Only "it answered before the cutover and is silent now" is a finding. A
  manager that cannot reach that network learns nothing and says "Not checked"; that is never a problem.
  When the source stays on the network with the same address, nothing is looked at (an answer would
  say nothing). Switch it off for the site in Settings ("After a cutover, look whether the new VM
  answers on its address"; `answer_look` in `POST /api/options`), or for one machine with its setting
  `answer_look` = `off`.
- **"Not checked yet" is told once** (notification `check.pending`), when it has lasted longer than
  machines on that destination take to come up: twice the longest of the last 20 that were seen up,
  never less than 10 minutes or more than 2 hours. Until three have been measured it is 20 minutes
  (a first guess, not a measured value). To fix the time yourself: `check_tell_minutes` in
  `POST /api/options` (0: the manager finds it). At that moment the platform is asked once whether
  the VM runs; "stopped" is a finding.
- **Today** counts "needs a look" with what needs a person (cause "Migrated, needs a look"). "Not
  checked yet" is one quiet line with the way to those machines (the list filter `unchecked=yes`).
- **A wave is held** when one of its machines needs a look: its planned cutovers that are left wait
  (also those of application groups with a machine in it),
  and past the window they are recorded as not started, as any planned cutover that could not start.
  Nothing that runs is stopped, and a cutover you start by hand is not held. The hold ends when that
  machine no longer needs a look, when you go back for it (8.8), or when you choose **Release the
  hold** on the wave's page (`POST /api/waves/<name>/release-hold`). "Not checked yet" holds
  nothing. This is the wave's own setting, on by default (the wave's form; `no_check_hold`).
- **An application group** (section 6) counts a member as up from this check as well, and does not
  count one that needs a look.
- A machine alone, in no wave and no group, gets the same check and the same telling.

Not checked: whether the application works. That is still yours: the checklist is section 9 of
docs/after-migration.md.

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
   | took a Windows machine with an agent off the network | on its console: `Enable-NetAdapter -Name *` |
   | took a Linux machine with an agent off the network | on its console: `nmcli networking on`; without NetworkManager, restart it |

   Every change hcimig makes to a source, with its undo, is in docs/changes.md.
3. **What was written on the new VM after the cutover is only there.** Moving that data back is for the
   application's team; decide early, before much is written.
4. **When you went back by hand, the machine stays finished in hcimig**, as the record of what was
   done; nothing there needs undoing. To migrate it again later, remove the machine (you choose whether
   its new VM is deleted, section 7.8) and add it again: the first copy then runs in full. If its agent
   was removed at the cutover, install the agent again first.

**The action Go back** (administrators and operators; on the machine's page under "Going back to the
source", or `hcimig ctl go-back <job> --arg <the machine's name>`). You type the machine's name; the
order is in the audit log and in the machine's record. For a **domain controller** you type its name and
`domain-controller`: bringing an old one back beside others can damage the directory (after-migration,
section 13). It does this, in this order:

1. **It powers the new VM off through its platform** (HCI or SCP). This is the platform's power-off,
   not a shutdown from inside the system: if you can still reach the system, shut it down yourself
   first; a VM that is already off is fine. The VM is not deleted and its disks are not touched. If the
   platform refuses, nothing else is done and the source is left as it is, so the two are never on the
   network together. On a manual destination hcimig cannot power the VM off: you shut it down before
   you confirm.
2. **It brings the source back the way hcimig took it off**, where it can:

   | The cutover... | Go back |
   |---|---|
   | left the source running and on the network | nothing is done to it |
   | shut down a VM that is read through its platform | its reader is told to start it again |
   | disconnected the cards of such a VM | its reader connects again exactly the cards it disconnected |
   | shut down, or took off the network, a machine with an agent or one started from the boot image | hcimig cannot: nothing on that machine listens any more. The page says what you do (power it on, or enable its cards on its console) |
   | left services stopped on the source (chosen at the cutover) | you start them: the page names them |

   Where the reader is not reporting, or the record does not say which cards were disconnected, the
   page says so and you do that step by hand (the table of step 2 above). Once the agent on a source
   you powered on (or put back on the network) reports again, the page and `hcimig ctl job` say "The
   source is on again: hcimig's agent on it reports since ..." instead of "THE SOURCE IS STILL OFF";
   `ctl job` shows its "went back:" line only while the machine stands where going back left it, not
   after a new copy or cutover.
3. **What was written on the new VM since the cutover stays on the new VM only.** hcimig says so
   before you confirm and in the record.
4. **The machine then counts as not cut over**: "Went back to the source", in the list with what needs
   a person. The new VM is kept, off, for you to look at. To cut over again: choose **Restart the new
   VM from the boot image** on its page, wait until it reports in, then copy and cut over; the copy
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
   its Recycle Bin until that is emptied.

The migration goes on meanwhile: the job stays as it was, copies continue, and a cutover is
possible with a test VM still there. A machine is not removed from hcimig while it has a test VM.

What a test VM is not:

- It holds the data of the last copy, not what the source wrote since.
- It has MAC addresses of its own, and a Windows in it does not get the source's fixed addresses
  back. A Linux keeps its own network files, so a fixed address in them is the source's: connect a
  test VM only to a network the source is not on. hcimig never connects it.
- **A domain controller's test VM must never reach the other domain controllers or their clients.**
  For a machine found to be one, the test start is refused until you tick that the test VM stays
  off every network production can reach (`hcimig ctl test-start <job> isolated`); the record says
  that you did ([after-migration.md](after-migration.md), section 13.2).
- It takes the room of the machine's disks on the datastore until the test is ended.
- Guest tools are scheduled as at a cutover, but a test VM never reports them to the manager.

Where: Sangfor HCI that hcimig is signed in to (run on the test lab with HCI 6.12.0). Not yet through
SCP alone, and not for a VM made by hand: there, clone the new VM on the platform yourself while
no copy runs; that clone holds the copied system before its adaptation.

### 8.10 After the wave: the hand-off record

The teams that keep the CMDB, the firewall rules, the backup and the monitoring need to know what moved
and what it is called now. hcimig writes that down per machine, from what it recorded; nothing in it is
guessed. Two files, for one wave or for all machines:

| File | One line per | Where |
|---|---|---|
| machines CSV | machine | a wave's page → **Export** → *CSV for a spreadsheet*; *All machines* → **Export**; `hcimig ctl report --csv --wave w-finance -o machines.csv` |
| cards CSV | network card | the same menus → *CSV, one line per network card*; `hcimig ctl report --cards --wave w-finance -o cards.csv` |

**The machines CSV** keeps the columns it always had, in their place; the hand-off columns come after
them, so a sheet or an import built on the old columns keeps working. The new columns:

| Columns | What they hold |
|---|---|
| `job_id`, `wave` | hcimig's id of the migration, and its wave |
| `source_site`, `source_connection`, `source_datacenter`, `source_cluster`, `source_host`, `source_folder` | where the machine was |
| `source_ref` | what the source platform calls the VM: a vCenter's managed object id (`vm-42`), the VM id of Hyper-V, the VM uuid of Nutanix, the id of SCP or HCI. Empty for a machine read by an agent inside it |
| `source_server_id`, `source_vm_uuid`, `source_bios_uuid` | VMware: the vCenter's own id (its instance UUID), the VM's instance UUID, and the BIOS UUID the guest system sees. A CMDB usually finds a VM by one of these |
| `source_macs`, `source_networks`, `source_ips` | every card of the source, in card order |
| `new_macs`, `new_networks`, `mac_kept` | every card of the new VM, in the same order; `mac_kept` is `yes`, `no` or `some` |
| `new_ips`, `new_ips_from` | the addresses of the new VM and who said them: `guest` (the new system itself, at its first start), `platform` (the fixed address SCP gave the card) or `adaptation` (nothing reported: the fixed settings the adaptation gave the card, as it said). Empty until one of them said so |
| `firmware`, `disks` | BIOS or UEFI; each disk as `name bytes bus` (the bus it ended on: `virtio` or `ide`) |
| `cutover_by` | who ordered the cutover: the account's name, `admin` for the administrator's token, `somchai (planned)` when it started by itself at the time that person had set |
| `source_after`, `source_before_final` | what the cutover did to the source (`keep`, `disconnect`, `shutdown`), and whether it was shut down (`off`) or taken off the network (`net-off`) before the final copy |
| `source_notes`, `source_attributes`, `source_tags` | what people wrote about the VM on the source platform (below) |
| `carried_to_new_vm` | what of that was written onto the new VM |
| `disks_left_out` | the source's disks this migration does not copy, as chosen under "Disks to copy" (`name bytes`), so that nobody takes the new VM for the whole machine |

Several values in one cell are joined with `; `. A cell that starts with `=`, `+`, `-` or `@` gets a
leading `'`, so a spreadsheet shows it as text and never runs it as a formula.

**The cards CSV** has one line per card: card 1 of the source beside card 1 of the new VM (that is how
hcimig makes the new VM's cards), with `source_mac`, `source_network`, `source_ips`, `new_mac`,
`new_network`, `new_ips`, `new_ips_from`, `mac_kept`, `nic_model` and `cutover_at`. This is the file for
firewall rules, DHCP reservations and IP address management. A line with `other` in the `card` column
holds addresses the new system reported on something that is not one of the VM's cards (a bond or a
bridge of its own).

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
  as it is. A ticket system or your monitoring can take the same document (docs/api.md).
- **Email**, through your own SMTP relay: its host and port, STARTTLS or TLS, a user and password if
  the relay wants one, a From address and one or more To addresses.

Add as many as you need (20 at most), and choose for each what it is told about: a machine that needs
a person, something that went offline, a destination that cannot be used, a finished cutover, a
finished wave. A night-shift channel may want everything; a project mailbox only the finished waves.
Press **Send a test** after adding one: the result is shown on its row, and so is the result of every
later message.

What you get, and what you do not:

- One message when a thing *starts* to need a person. None while it stays so, also when its reason
  changes on the way (a failed machine whose source went offline and came back is not told again). What
  was already wrong when you added the first destination is not sent: look at Today for that. A machine
  that is fine again by the time the gathered messages go out (a held cutover started meanwhile) is
  left out of them.
- A collector that takes 200 machines with it is **one** message ("200 machines need you: the
  collector vc-north-col is offline: web-01, web-02 … and 195 more"), not 200.
- A source, a collector or a new VM that stops reporting is told after 10 minutes of silence: most
  come back by themselves.
- A failure that hcimig tries again by itself is not told. When it gives up, it is.
- Each destination gets at most 30 messages in an hour. The last one says that more are held back;
  the console has them all.
- "Wave finished" comes when nothing in the wave moves by itself any more: every machine is cut over
  or needs a person. The message has the counts.

The three numbers (gather for 30 s, 30 an hour, offline after 10 minutes) are first values, not
measured at a real site. Change them under "How often" if they do not fit yours.

A destination that does not answer never slows a copy or a cutover: messages wait in their own line,
are tried three times and then dropped, and the destination's row in Settings says why. A mail relay's
permanent refusal (an answer starting with 5, such as "550 user unknown") is not tried again.

The address of a chat webhook is a secret (anyone who has it can post to your channel), so the console
shows only its host and last four characters, and it is stored with the platform sign-ins. If "Keep
platform sign-ins" is off, addresses are forgotten when the manager restarts and the row says "enter it again".

From the command line: `hcimig ctl notify`, `notify add-webhook --name "ops chat" --url-file FILE`,
`notify test "ops chat"` (`hcimig ctl help`). Addresses and passwords are read from a file, so that
they are not left in the shell's history.

### 8.12 Your own automation around a cutover: hooks

A cutover is rarely alone: a change ticket has to be open, a DNS record or a load balancer has to
point at the new VM, monitoring has to be told. A **cutover hook** lets hcimig ask your automation at
the right moment instead of a person doing it from a list. A hook is an HTTPS address of yours that
gets a JSON document about the machine (docs/api.md, "Hooks"). hcimig runs no scripts
(docs/security.md says why): the address is your automation's own entry, for example a job template
of your automation platform or a small service next to your DNS.

| Point | When it is asked | If it does not answer 2xx |
|---|---|---|
| Before the cutover | when a cutover is asked for, by a person or at its planned time; nothing is changed yet | the cutover does not start. A person sees the answer; a planned cutover is dropped with the reason and is shown as a planned cutover that did not start |
| Before the new VM is started | after the final copy, when the source has been shut down or disconnected (if you chose that), right before hcimig starts the new VM | the new VM is **not started**. The machine shows "The new VM is ready, but the cutover hook did not agree" with the hook's answer, and waits |
| After the cutover | when the cutover is finished | nothing waits: three tries, then a warning in the machine's record (and a notification) so that you do by hand what the hook does |

Use the first for "may this cutover happen now?" (an approved change, a backup that finished). Use the
second for what must be true before users reach the new VM (DNS, load balancer). Use the third for
book-keeping (close the ticket, update the inventory).

Set them in Settings for all machines. A wave or a machine can have its own hook for a point, or "None
here": open the wave or the machine, "Cutover hooks of this wave / machine". The narrowest one wins.
**Send a test** calls the hook with `"test": true` and shows what came back; make your automation answer 200
to a test without doing anything.

When a machine is held before the start, on its page:

- **Ask the hook again and start**: after you put right what the hook complained about.
- **Start without the hook…**: you take over what the hook would have done. The record says that a
  person chose this.
- **Stop**: gives the cutover up. The new VM is not started, and the source is put back as it was
  before the cutover; the record says what the source's reader found (section 8.4, "When a held
  cutover is given up").

While it is held, a source you chose to shut down or disconnect is already off, and the new VM is not
on yet: the service is down. This is on purpose (the alternative is a new VM that users cannot find,
or two machines on one address), but it means a hook before the start must be reliable and quick.

Time: a gate waits 30 seconds for the answer unless you set another limit (120 at most), and that time
is part of the cutover, which is meant to stay under five minutes. A hook that needs longer should
answer at once and do its work before it is asked (the first gate), not hold the second one. With no
answer at all the cutover stops; "on no answer: go on" is there for a hook that is nice to have, and
the record then says the cutover went on without an answer. A refusal always stops.

Your automation should check the signature (set a shared secret; header `X-Hcimig-Signature`), and it
may be asked twice for the same machine, so it must give the same answer to the same question.

From the command line: `hcimig ctl hooks`, `hooks set before-start --url-file FILE --secret-file FILE`,
`hooks set before-cutover --wave night-1 --url-file FILE`, `hooks none before-start --job web-01`,
`hooks test before-start`. A machine that is held: `hcimig ctl boot web-01` asks the hook again and
starts the new VM; `hcimig ctl boot web-01 --arg without-hook` starts it on your own word.

### 8.13 The migration report: what it says and how to read it

The report is the sheet you hand over: for one machine, for a wave, for an application group or for
all machines. It is one HTML file that opens without the network and prints on A4, in English or Thai.
Get it from a machine's page or a wave's page (**Export**), or with `hcimig ctl report <job> -o report.html`,
`hcimig ctl report --wave w-finance -o wave.html` (`--lang th` for Thai).

Every statement in it has one of four states, shown as a shape and a word, and one line that says what
it rests on:

| State | Meaning |
|---|---|
| **Checked** | hcimig looked, and it was so |
| **Done, not checked** | hcimig ordered it; nothing looked afterwards |
| **Needs a look** | a check found a problem: a person has to look |
| **Not checked** | hcimig cannot tell (it does not test applications, for example) |

Nothing is "Checked" without a record behind it. Whether the new system came up is answered only by the
check after the cutover; a machine without that check (cut over by an older build, or the check has not
run yet) has those lines as "Not checked" and is "Not checked yet" as a whole.

A machine's page, top to bottom:

1. **The verdict**: the worst state, in one sentence. Then four figures: how long the cutover took and
   who ordered it, the time without the machine (only where the source was shut down or disconnected
   before the final copy: from the start of that copy to the start of the new VM), the data, and how
   many statements are checked.
2. **What needs you**: each problem with the exact values to type (the addresses card by card with the
   new VM's MAC addresses), then the routine follow-ups as a tick list. A follow-up that the record shows
   as settled is not listed.
3. **From and to**: source and new VM side by side, the network cards paired with the addresses the new
   VM reported, the disks, and the ids for a CMDB.
4. **What was checked**, under three questions: is the copy complete, was it safe to start, did the new
   system come up. This is the part to read with the owner of the machine.
5. **The cutover step by step** (times from the stored steps), **what hcimig changed** on the source and
   in the copied system and whether it is still there, the options chosen and what happened, every copy,
   and the first and last 15 lines of the record.
6. Two lines to sign: the team that ran the migration, and the owner of the machine.

A report of several machines starts with the part to sign, the same at any size (one or two A4
pages): how many machines are checked, not checked yet, need a look or are not finished; what needs a
person, by kind, with the machines' names; the figures (the cutovers' first and last day when they ran
on more than one); the four things left to do on the most machines, the others counted in one line.
Then one line per machine, those that need a person first. After the list, only the machines that are
not closed get a page of their own (at most 200; the rest are in the list and each has its own report),
and that page is short: the verdict, what needs a person and what was checked. The figures, where from
and to, cards, disks, changes, options, copies and the record are in the machine's own report.
`hcimig ctl report --wave w-finance --full` gives every machine its whole page.

A machine that a person took back to its source after the cutover (8.8) is not "migrated" in the report:
its page says "Went back to the source", with what was done to the new VM and to the source as the record
has it, and what the source still needs by hand where hcimig could not bring it back.
Its statements say what the cutover did to the source and then what going back did, that the cutover
started the new VM and going back powered it off (with both times), and what the check after the
cutover had found when the person went back.

Lines that are easy to misread:

- **The source's addresses were free on the new network: "Done, not checked", "rests on the source's
  word"**: the look before the start found only the source itself answering, and this cutover took the
  source off the network after it. Nothing looked again once it was off, so that the addresses were free
  when the new VM started is the source's word, not a look.
- **"waited 2 min for a person, not counted"** beside the cutover's time: the cutover stopped for a person
  (an address that answered, a hook); that wait is shown and is not part of the cutover's duration.
- **"Not copied, as chosen"** in the disks: a disk of the source left out under "Disks to copy". The
  hand-off record names it too (`disks_left_out`). **"Not copied: added to the source after this machine was
  set up"**: a disk a copy found added since, which nobody chose to leave out (`added_later` in the hand-off
  record). After the cutover both lists are the disks as they were when the final copy started.
- **"Needs a person"** for a machine that is not cut over: the list of machines counts it as a problem
  (its source or its new VM does not report, for example); it does not move on by itself.
- **"powered off on its platform (as last listed); not cut over"**: the source VM was off when its
  platform last listed it.
- **Roles: "nothing found that decides how it is migrated (looked at)"**: the machine was looked at and is
  none of the kinds that change how it is migrated; an empty line means it was not looked at.

The verdict of a machine in the report is the one its page and `hcimig ctl job` show (8.7a).

The CSV for a spreadsheet has the same judgement in its last column, `result`: `checked`,
`not-checked-yet` or `needs-a-look` for a machine that is cut over, `went-back` for one that a person took
back to its source, and its state for any other.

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
manager updates it by itself (*Settings → Other sites → Automatic updates* turns that off). The update keeps
the name, host, datastore, network, address and VMs.

- **A copy waits for an update** that is under way: "waits: the collector col-north of vc-north is being
  updated (step upload); the copy starts after it, at the latest at 23:10 on the old collector". After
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
- **Removing it**: `hcimig agent --uninstall` on the machine (or the removal after the cutover) removes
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
- **The Hyper-V host agent is a service too.** Run on a host of the test lab (Windows Server 2022):
  install, a restart of the host, a killed service, removal. The command under *Add a machine → Hyper-V VM*, run in PowerShell as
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
  next copy of the same migration removes it; if there is none, delete it in Hyper-V Manager.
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
  Other sites > Automatic updates*; `collector_auto_update` in `POST /api/options`) switches it off for
  collectors and host services alike. A host service whose build is too old to update itself, or one run
  in a window with `--foreground`, says on its card and in its connection's check: "run the install
  command again on the host: this build is older than the manager and cannot update itself"; do that
  (it keeps the host's identity, above). Run twice on a Windows Server 2022 host of the test lab, each
  time about a minute after the manager came up, with nobody at the host; other Windows versions not yet.
- **Reference points left on a Hyper-V host.** hcimig keeps at most two reference points per job (and
  one more for a copy paused part way), and names them `hcimig-<job>-<time>`. The host's check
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
- The image for powered-off sources (*Download*) works for 30 days; the download says until when.
- **Agents update themselves** when the manager is updated: between copies, never during one, only when
  they run as the service (*Settings*: `agent_auto_update`). A copy waits up to 10 minutes for it; a copy on
  an older agent says so in the job log. An agent run in a terminal is updated by running the install
  command again.
- **The migrated copy** of a source does not come up as a second source: the cutover removes the service
  from the copy, and an agent reporting from a cut-over new VM is refused ("this is the migrated copy").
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
- **A new VM that restarts from another address** (a lost DHCP lease, a changed reservation) pauses its
  job with the problem that two machines claim it, instead of being taken back. Choose **Recreate**.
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

One JSON file with the manager's id, its jobs, waves, archive and job logs. It always holds every job's
token (without them no source reconnects). When the manager keeps sign-ins, it also holds the kept
platform passwords. It never holds the admin token (backups of releases before this one did: see 9.6).
**Keep the file like a password.** Admin only.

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
finds and removes its own snapshots).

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

Filters combine: `actor`, `action`, `action_prefix`, `target`, `since`, `until`, `before` (next page,
from `next_before`), `limit` (1 to 5000, default 200). Newest first.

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
- The clock of a running source is the customer's: hcimig reports it, never changes it. What to do:
  set its time right (NTP) if anything on it depends on the time. Copies, retries, codes and the
  manager's certificate do not depend on any machine's clock, so nothing fails because of it.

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
  of the platform needs a person. (A datastore without room is different: the machine waits in line and
  is looked at again by itself.)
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

#### The new VM never reports in

- You see: cause "The new VM on hci-a was started but has not reported in: open its console on the
  platform", group Problems; in the job log "the new VM "..." was started 6m0s ago from the boot image
  and has not reported in (allowed: 5m0s)".
- Why: the boot image cannot reach the manager: no network card on the right network, no address
  (DHCP), a firewall, or the VM did not boot from the image. The time allowed is twice the longest a
  new VM took on this manager, at least 5 minutes.
- What to do: open the VM's console on HCI. The boot image's screen says what is missing.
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
- If the VM is not running the boot image at all (it could not be started from it: "VM created but could
  not be booted from the hcimig ISO", or it was restarted into something else), press **Start it from
  the boot image again** on the machine's page. hcimig attaches its current boot image and restarts the
  VM; the machine waits for the VM again and takes it by itself when it reports in. The button is there
  for a VM that never reported in, for one that is silent long after its start, and for one that reported
  in and went silent (then the next copy compares both disks once in full; nothing is copied twice). It
  is not there for a VM a person made by hand (`manual` destination): boot that one from the ISO
  yourself.

#### Machines wait to be created

- You see: "waits for its new VM to be created: place 12 of 300 in the line for hci-a, which takes 4
  creations at once", or "waits for room on hci-a: this VM may need up to 500.0 GiB, and datastore
  X has 3.7 TiB free, but new VMs whose first copy has not finished (2) may still write up to 16.8 TiB
  there. ...". The machine's page says "Waiting for datastore space" (or memory, or vCPUs).
- Why: the creation line, or the datastore or memory on HCI is full counting what is already promised.
  Disks count with their full size, not with the data in them, less what a running first copy has done:
  it is the worst case. Only VMs on the same datastore count. No setting of hcimig raises this limit.
- What to do: free space on HCI, or split the wave. Cause `destination-full:hci-a`.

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

#### The agent's service never reached the manager

- You see: the source is in Problems with "Installed, but its service has not reached the manager",
  step `agent.install-failed` in its trail, and on the machine the install command said "its service
  ... has NOT reached the manager" and ended with status 1.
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
  Hyper-V host "<host>", which is not reporting in: start hcimig there", as a warning when the machine is
  set up (its new VM can be made all the same, and nothing is copied to it until the reader reports in) and as
  the answer to a copy. Nothing is to be started on the source: start the host agent service (or the
  collector VM) again.

#### The collector is offline

- You see: cause "The collector or Hyper-V host col-north is offline"; adding a VM says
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

#### The host check lists reference points "left over from an earlier copy or job"

- You see: the host's check, line "Reference points kept by hcimig", says "left over from an earlier
  copy or job: 3 reference points on VM … (jobs …), not in hcimig's record".
- Why: Hyper-V holds reference points with hcimig's name that hcimig's record does not hold: from jobs
  removed while their host was away, or made by an older build.
- What to do: `hcimig ctl check <connection> --remove-left-over`. Only points with hcimig's name are
  removed; those of other products stay. The check then says what it removed (section 9.4).

#### A batch has refused VMs

- You see: item `reason` "its reader did not report in within 10m0s".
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
- What to do: usually nothing. Look at *Settings → Copies at once per host*. Spread waves
  over more hosts. Raise a ceiling only if the customer agrees.

#### A try was taken back

- You see (job log, step `copy.pace`): "with 2 copies at once host esx-07 delivered 60 MB/s in total
  (55 MB/s with 1) and answered 80% slower ..." and the copy goes back to waiting.
- Why: one more copy did not pay, or made the host slower.
- What to do: nothing. The next try is in 30 minutes or later.

#### "Connection lost" on a copy

- You see: "connection lost — trying again at 23:15 (2 of 5)".
- Why: a network cause (reset, timeout, relay). The manager retries after 1, 2, 5, 10, 15 minutes, at
  most 5 tries. Blocks already written stay.
- Before that, inside one copy, the source connects again by itself: up to 20 tries in a row that bring
  nothing new to the new VM, with pauses from 5 seconds to a minute. A try that brought more of the disk
  across starts the count again, so a long copy over a line that drops now and then is not ended by the
  number of drops. Blocks that arrived are not sent again, and the copy's figures ("changed", "on the
  wire") cover all its stretches. Lines a machine wrote while it could not reach the manager appear in
  the record with the time they were written.
- What to do: wait. If all tries fail, check the link and start the copy again.

#### A copy ended because its reader went away

- You see: "the reader was restarted while the pass ran (it enrolled again from ...)", or "the copy
  stopped: the new VM ended its session (...) and the reader has sent nothing for ...".
- Why: the reader restarted, or the new VM dropped the session.
- What to do: nothing when the cause is the connection; automatic tries start the pass again.

#### A machine waits for free space on its source datastore

- You see: "waits: its source datastore is short of free space — trying again at 02:15 (2 of 6). ...
  datastore "ds-prod-01" has 30.0 GiB free of 1000.0 GiB; hcimig keeps 50.0 GiB free on it (5 % of it,
  at least 10 GiB) ...". In the trail: step `source.space`, failed, with `store`, `free`, `capacity`,
  `floor` and, for a copy that was ended on the forecast, `lost_per_min`.
- Why: the copy of a running VM takes a snapshot (Hyper-V: a checkpoint) that grows on that datastore.
  hcimig takes none, and gives up the one it holds, before the datastore is full (section 2.2).
- What to do: nothing at first; it is tried again by itself for most of a day (15 min, 30 min, 1 h, 2 h,
  4 h, 8 h). If it keeps waiting, free space on that datastore (old snapshots of other machines are the
  usual cause), move the VM to a datastore with room, or lower the floor in *Settings > Copying and
  cutover > Ceilings for large sites*. **Copy now** tries at once. A cutover that ended this way did
  not happen: cut over again when there is room.
- If the step has `numbers_may_be_old`: the account of the connection may not refresh a datastore's
  numbers; vCenter's own are up to half an hour old.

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

#### Parts of the source could not be read

- You see: "4.0 MiB of the source could not be read in the copy of ...; it went over as zeros. The next
  copy reads the whole source again; a cutover is refused while this stays".
- Why: read errors on the source disk or its storage.
- What to do: check the source's storage. A cutover with the error left needs your explicit choice.

#### The source disk stopped answering during the copy

- You see: "the source disk stopped answering during the copy (disk 0, at offset ...: places that were
  read moments before can no longer be read) ... Nothing was replaced by zeros", and the copy failed.
- Why: not one bad place but the whole disk: the snapshot, shadow copy or checkpoint the copy read from
  was removed while it ran, or the device is gone. Zeros stand in only for a place a disk that still
  answers cannot give back. Before each such place the sender asks a block it read moments ago; when
  that fails too, the copy ends and the new VM keeps what it held.
- What to do: nothing on the new VM. The manager tries again by itself and that copy opens the source
  anew. If it keeps happening, look at what removes snapshots or checkpoints on the source (a backup
  product, a clean-up job).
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
  scheduled copy, or **Copy now**, tries again and goes through once the disks are as before. A reader
  through the platform sends the VM's description at once after the refusal and at each of its looks
  (every 5 minutes) until the next copy; once the disks are as before, the job says "copy again: the
  disks fit now", also when the disk was added and removed again between two looks.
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
- "this migration copies the disks ..., but the source no longer has ...": the same for a machine added
  with only some of its disks ("Disks to copy"), when one of the chosen disks is gone.
- A disk added to such a machine later is not copied and does not stop the copies: the job's record says
  once "the source has Hard disk 3 (2.0 GiB), added since this migration was set up: it is not copied"
  (step `source.disks-left`), and its "Disks to copy" line names every disk left out. To copy it too,
  remove the migration and add the machine again with that disk chosen.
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
  WITHOUT the applications' writers", or "a shadow copy per volume ... SECONDS APART", or a set "with the
  applications' writers" that names writers which "did NOT do their part". On a final copy the job
  repeats it as a warning.
- Why: the agent asks Windows for one set of all volumes with every application's VSS writer. When a
  writer fails or the set cannot be made, the copy steps down and says which step it took and why
  (the reason is Windows' own: a writer in a failed state, another backup running at that moment, a
  volume without room for shadow copies, a 32-bit agent on 64-bit Windows).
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
  inside the shadow copy, where no record of the disk's writes can see it. hcimig reads the files it
  knows to be rewritten so at every copy (NTFS metadata, Active Directory, DFS Replication, Certificate
  Services, DHCP server: `docs/changes.md` section 2.3); the warning names the files of the blocks that
  were missed (NTFS's own files such as `$LogFile` first; "outside every volume read from a shadow
  copy" for a block past the partitions). Every later copy of this machine compares everything, so its
  data is right; only the cutover takes longer. Please send the diagnostics bundle so that the files can
  be added.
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
  only. Such a volume is read in full at every copy. A volume without a drive letter (the EFI system
  partition) is said in one quiet line and holds nothing. The volume was read while
  Windows wrote to it: what was being written at that time may not fit together on the new VM. The
  record, the cutover dialog and the report name the volume and the reason (an older agent only writes
  its own WARNING line).
  - When the last ordinary copy read a volume that way, a cutover (also a planned one) is refused with
    that reason. Put the cause right (`vssadmin list shadowstorage`, the service, free space) and make
    another copy; or migrate the machine powered off from the boot image (hcimig cannot shut a source
    with the agent down before its final copy, because the agent reads it from inside); or confirm
    that you want to go on as it is: tick the line in the Cut over dialog, or
    `hcimig ctl accept-live <job> yes` (`no` takes it back). Your name and the time are recorded with
    the machine and in the report; a later copy that reads other volumes live asks again.
  - When only the final copy read a volume that way, the cutover goes on: the warning names the
    volume, and the check after the cutover says "needs a look" until a person has checked the
    applications that keep data there.

### 12.5 The cutover and the new VM after it

#### The planned cutover did not start

- You see (job log): "the cutover planned for ... was NOT started: ... Nothing was changed. Plan it
  again, or cut over by hand".
- Why: a copy was still running, the machine was not ready, the source was offline, or the wave's window
  was over, for an hour after the planned time.
- What to do: fix the reason, then plan again or cut over by hand.

#### A cutover failed with "the service ... could not be stopped"

- You see: the final copy of a Windows machine failed at `source.services`, naming a service, with
  "The final copy is not made, and nothing was switched. Started again: ...".
- Why: a service named under "Services to stop before the final copy" did not stop in time (all of
  them together have 15 minutes), or the source has no service of that name. Nothing was copied in
  that try, and what had been stopped runs again.
- What to do: look at the service on the source (`sc query <name>`, its own log). Correct the name, or
  take it off the list, in the cutover dialog; then cut over again.
- "SERVICES MAY STILL BE STOPPED ON THE SOURCE": the cutover did not happen and the source's agent is
  not reporting, so hcimig cannot start them. It does as soon as the agent reports; the line gives
  the `net start` commands for doing it by hand.
- "THE CHOSEN SERVICES WERE NOT STOPPED, as far as hcimig knows": the source ended its final copy
  without saying that it stopped them: its hcimig is older than this setting and does not know the
  order. Update hcimig on the source (section 9.4) and cut over again, or check the applications on
  the new VM before it takes over.

#### Adapting the copied system failed

- You see: failed at a `finalize.*` step (for example `finalize.initramfs`), with the tool's last lines
  in the error.
- Why: the new VM's system could not be prepared for HCI (drivers, boot loader, network names).
- What to do: read the first `FAILED` line of steps.txt and the `finalize.output` lines before it in
  trail.txt. The source is untouched; fix the cause in the source system (often a full `/boot`) and
  copy again.

#### The new VM asks for the BitLocker recovery key

- You see: on the new VM's console, Windows asks for the BitLocker recovery key at its first start; the
  machine's "Checked before starting" said "disk … holds a BitLocker volume (…): it is copied as it is,
  still encrypted".
- Why: the machine was read through its platform or by the boot image, and its system volume is under
  BitLocker. That is expected: hcimig copies the volume as it is, and the new VM's TPM is a new one.
- What to do: type the recovery key. Next time, to start without the prompt, suspend BitLocker on the
  source before the final copy and resume it on the new VM (section 8.3). Do not decrypt the source.

#### The source was not put back: "THE SOURCE COULD NOT BE STARTED AGAIN"

- You see, after a held cutover was given up (or failed or was stopped after the source was shut down
  or taken off the network): "THE SOURCE COULD NOT BE STARTED AGAIN: its reader could not do it (…).
  Start it on its own platform by hand", or "THE SOURCE'S NETWORK CARDS COULD NOT BE CONNECTED AGAIN …".
- Why: the source's reader was asked to put the source back and the platform refused, or the reader
  could not reach it.
- What to do: start the source VM (or connect its cards) on its platform, then check that its
  application answers. "The source VM was running already when its reader was to start it again" means
  somebody started it outside hcimig: nothing was done (section 8.4).

#### Guest tools in the new VM: what happened inside

- You see: on the job, "guest tools: installed, seen at ... UTC" (the platform's word), or the steps
  `tools.install`, `tools.install-failed`, `tools.gave-up` with the try, the vendor installer's exit
  code, the stage (unpacking, packages, initramfs, service, vendor installer) and the end of its output.
- "guest tools: not reported yet" for more than 20 minutes after the new VM's start: not a failure by
  itself, but the system may not have started (it may sit in its boot loader or firmware). Open the
  VM's console on the platform. Across many machines: Today counts them, and the machines list has
  the filter "Cut over, system not seen started" (`unseen=yes`).
- "No report received from the new VM": normal when the new VM sits in a network that cannot reach the
  manager. The install is not affected. Its own log is in the guest: Linux `/var/log/hcimig-vmtools.log`,
  Windows `%SystemRoot%\Temp\hcimig-vmtools.log`.
- After `tools.gave-up` the installer stays in the guest for a run by hand
  (Linux `/var/lib/hcimig-tools/install.sh`).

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
  --dns, or key 2 on the manager's console screen), or use the address instead of the name".
- What to do: `hcimig ctl network --dns "192.0.2.53 192.0.2.54"`, or use the address. A manager that
  has its address by DHCP takes its DNS server from DHCP too; when that network names none, give the
  manager a fixed address together with the DNS server:
  `hcimig ctl network --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53` (an address given means a
  fixed address; the change is confirmed from where you are, or rolled back after 60 s).
- You see: "the DNS server of this manager does not know the name vcenter.example.com: check the name,
  or use the address instead".
- You see: "192.0.2.30 closed the connection as soon as the secure (HTTPS) connection began, also when
  hcimig offered older TLS settings (RSA cipher suites, TLS 1.0/1.1). If it is behind a proxy ...".
  hcimig has already tried its older TLS settings by itself: a platform that needs them (ESXi 6.0,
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
| Stop one copy | `hcimig ctl stop <job>` |
| Put machines into a wave (6) | `hcimig ctl act set-wave --cluster Cluster-A --arg w-finance --yes` (`--arg ""` takes them out) |
| Change a setting on many (5.6) | `hcimig ctl act settings --wave w-finance --arg '{"stop_services":["MSSQLSERVER"]}' --yes` |
| Place many again by the rules (5) | `hcimig ctl act apply-rules --rule finance --yes` |
| Application groups (6.1) | `hcimig ctl app-group create erp-shop`, `app-group add erp-shop <job> --tier 1`, `app-group show erp-shop` |
| Cut over a group (6.1) | `hcimig ctl app-group cutover erp-shop --yes`, or `app-group plan erp-shop "2026-12-12 22:00"`; held: `app-group retry erp-shop`, `app-group start-good erp-shop --yes`, `app-group give-up erp-shop --yes` |
| Plan cutovers (6) | one: `hcimig ctl plan <job> "2026-12-12 22:00"` (`off` cancels); many: `hcimig ctl act plan-cutover --wave w-finance --arg "2026-12-12 22:00" --yes` |
| Planned cutovers that did not start (6) | `hcimig ctl machines --plan missed`; clear the note: `hcimig ctl act plan-cutover --plan missed --arg off --yes` |
| Source choice | `hcimig ctl act source-after --wave w-finance --arg disconnect --yes`, or `hcimig ctl source-after <job> shutdown` |
| Your word for a domain controller, or a volume read live (8.3, 12.4) | `hcimig ctl accept-role <job> domain-controller`, `hcimig ctl accept-live <job> yes` (`off` / `no` take it back) |
| Verify (8.5) | `hcimig ctl verify <job>`, or `hcimig ctl act verify --wave w-finance --group ready --yes` |
| Test start, end test (8.9) | `hcimig ctl test-start <job>` (`isolated` for a domain controller), `hcimig ctl test-end <job>` |
| Cut over one | `hcimig ctl cutover <job> --yes && hcimig ctl wait <job> --state done` |
| A cutover that waits (8.4) | `hcimig ctl start-held <job> look`, `start-held <job> anyway --yes`, `start-held <job> cards-off --yes`; held by a hook (8.12): `hcimig ctl boot <job>` (`--arg without-hook`) |
| Give up a held cutover (8.4) | `hcimig ctl stop <job>`; a group: `hcimig ctl app-group give-up <group> --yes` |
| Go back after a cutover (8.8) | `hcimig ctl go-back <job> --arg <the machine's name>` |
| Restart a new VM from the current boot image | `hcimig ctl reimage <job>` |
| Hand over again (7.6) | `hcimig ctl handover <job>`, or `hcimig ctl act handover --cause handover:tenant-one --yes` |
| Start outside the tenant (7.6) | `hcimig ctl act start-anyway --ids <job> --yes` |
| Change the target | `hcimig ctl target <job> --pool Pool-A --tenant tenant-one --vm-group finance --network vpc:sub-1`; many: `hcimig ctl act set-target --ids <job>,<job> --destination hci-b --yes` |
| Remove machines (7.8) | `hcimig ctl delete <job> --yes` (`--with-vm` also deletes the new VM); many: `hcimig ctl act remove --ids ... --with-vm --yes` |
| Collector (2.1, 9.2) | `hcimig ctl collector deploy vc-north`, `collector status vc-north`, `collector update vc-north --wait` |
| Check a platform | `hcimig ctl check hci-a` (`--deep` also makes and removes a test VM, or a snapshot of `--vm`) |
| Remove hcimig's left-over reference points on a Hyper-V host (9.4) | `hcimig ctl check <connection> --remove-left-over` |
| Remove hcimig from a source or a Hyper-V host | `hcimig ctl node uninstall <node>` |
| Install commands, the new VMs' key (9.4) | `hcimig ctl enroll 7d`, `hcimig ctl enroll renew now` |
| Machines at other sites | `hcimig ctl wan status`, `wan enable --address mgr.example.com:443`, `wan join-code --for hyperv` |
| The manager's own network | `hcimig ctl network --ip 192.0.2.50/24 --gw 192.0.2.1 --dns 192.0.2.53` |
| Backup, restore (10) | `hcimig ctl backup FILE`, `hcimig ctl restore FILE --yes` |
| Take over (10.3) | `hcimig ctl takeover <job> <manager-id> --yes` |
| Report (8.13) | `hcimig ctl report -o report.html`, `report --wave w-finance --lang th -o wave.html`, `report --group erp-shop -o erp.html` |
| Hand-off files of a wave (8.10) | `hcimig ctl report --csv --wave w-finance -o machines.csv`, `hcimig ctl report --cards --wave w-finance -o cards.csv` |
| Who is told (8.11) | `hcimig ctl notify`, `notify add-webhook --name "ops chat" --url-file FILE`, `notify test "ops chat"` |
| Cutover hooks (8.12) | `hcimig ctl hooks`, `hooks set before-start --url-file FILE --secret-file FILE`, `hooks test before-start` |

`hcimig ctl help` lists every command and flag.

Exit codes: 0 ok, 1 error, 2 a command line it does not understand (and `list apply` without
`--yes`, after the preview), 3 timed out, 4 job failed (or a check is blocked), 5 something was refused
in `act`, `batch` or `list apply`.

There is no CLI command for accounts, mapping rules, waves themselves, options or the audit record:
use the console or the API (docs/api.md).
