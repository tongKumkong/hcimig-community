# Running hcimig at enterprise size

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This guide is for the engineer who runs a migration of thousands of VMs from hundreds of clusters with
one hcimig manager. It is written from the code as it is now. Where a sentence is in quotes, it is what
the product prints, word for word, so you can search for it.

Other documents:

- [README.md](../README.md): what hcimig is, its features, the quick start.
- [reference.md](reference.md): status per part, how a copy works, the boot image, logs.
- [docs/api.md](api.md): every API call. This guide points to its sections.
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
- A source that names no host (an agent inside the machine, Hyper-V, Nutanix) is not held at the host
  gate.

In the console: *Settings → Copies at the same time from one host* shows what was found for each host
and can fix a number ("Always one at a time", "Always 2 at the same time", ...). With a fixed number,
nothing is tried.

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
20,000 machines. Logs are capped (500 MB by default, `--log-cap-mb`). Running jobs keep their current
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
  `/api/state?slim=1&ids=...` instead (docs/api.md, "`/api/state?slim=1`").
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
| `tenants` | SCP tenants, written `"<scp connection>/<tenant id or name>"`; `"scp-one/admin"` is the no-tenant case; `"scp-one/*"` is every tenant of that SCP. A job with an SCP target is allowed by its tenant (its HCI destination need not be listed) |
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
the mapping dry run. Settings, destinations, mapping rules, waves themselves, other connections,
accounts, backup and restore are admin only.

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

When an operator tries something it may not do, it gets `403` with a sentence like
"your account op-finance (operator) may not ..." followed by what it tried. Other refusals you may see:

| Sentence | Meaning |
|---|---|
| "your account op-finance (read-only) may not add machines" | the role cannot add machines |
| "your account op-finance may not add machines of vc-south" | that connection is not in its scope |
| "your account op-finance may not migrate to destination hci-b" | that destination is not in its scope |
| "your account op-finance may not migrate into SCP tenant tenant-two" | that tenant is not in its scope |
| "your account op-finance may not use wave w-payroll" | that wave is not in its scope |

---

## 5. Mapping rules: where each machine goes

With hundreds of clusters, you do not want to pick a destination for each VM. **Mapping rules** pick
it. They are stored on the manager (admin only) and used when a job is created without a destination
and without a target. Details: docs/api.md, section E.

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
cutover starts: the speed limit, the data path, pausing writes during the final copy, starting the new VM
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
section F.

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
and warns for those that stay: such a source and its new VM are both on the network after the cutover.

The wave's `state` is worked out: `planned`, `copying`, `ready` (every machine copied, or done),
`cutting-over`, `done`. `counts` has `machines`, `new`, `copying`, `ready`, `cutting_over`, `done`,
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
- You take a machine out of its wave. Its planned cutover is cancelled ("… the machine was taken out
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

---

## 7. SCP as a destination

Details: docs/api.md, section H. The route offered is the **admin route**: the new VM is made and copied
on the HCI cluster of an SCP resource pool, like any HCI destination. At the cutover, after the VM is
switched to its own disk and before it is started, SCP is asked to find it, hand it to the tenant (when
there is one), and put it into its group and onto its networks. (A route through SCP itself, without an
HCI sign-in, is not offered.)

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

`--storage-class` is needed only when the tenant has quota for more than one storage class in that
pool.

### 7.3 Quotas

The quota check counts **this machine together with every other job of that tenant and pool not yet
handed over**. So it covers the whole batch and the whole wave, not one VM at a time. Figures are at
most 10 minutes old.

Before you start a large wave into a tenant, run the dry run (section 5.4) and read `totals[].quota`.
The tenant picker also shows what is left per pool when the manager has read it in the last 10 minutes.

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
| Boot image in SCP | whether hcimig's boot image is in SCP for this pool; when it is not, it is uploaded with the first new VM | a warning, never a block: "SCP did not list its images ..." (the account needs the right to list and upload images) |
| Boot image in SCP (an image you named) | that the ISO image the destination names is in SCP, ready, and in this pool | a block, because nothing is uploaded in its place: "SCP has no image "..."": upload the boot ISO in SCP, or let the manager upload it |
| Storage policy of the new VMs' disks | only when the destination names one: that the datastore has it | "datastore ... has no storage policy "..." (it has: ...)": change the settings |
| Make, read and delete a test VM through SCP | only in the deep check: a small VM made as a migration makes one, read back, deleted | SCP's own sentence for what it refused; a block until a check passes again |

**The deep check of an SCP destination** (*Deep check…* on the pool's row, `{"deep": true}`; run on
SCP 6.12.0 on 2026-12-05: 1 min 28 s with the upload of the boot image, about half a minute after that). Reading cannot show everything: on 2026-12-04
two sites met their first refusal (the host name of the VM, the path of the boot image) only when the first
machine was added. The deep check makes that first VM without a machine: `hcimig-check-…`, 1 CPU, 512 MB,
a 1 GiB disk, on the destination's datastore, storage policy and network, with the boot image in its CD
drive (uploaded first when SCP does not have it yet, about a minute). It is never started and its card is
not connected. It is read back and deleted; SCP keeps a deleted VM in its recycle bin until it empties it.
The dialog lists this before anything is made. If the delete fails, the report names the VM and its id so
you can delete it in SCP. It is not tried when a line above it failed. A read-only **Check again**
afterwards shows the test VM line as "not needed" again.

**Storage policy and boot image of an SCP destination** (the pool's row, *Change*; built 2026-12-05; on
SCP 6.12.0 the policy list was read and a test VM was made with a policy that is not the default). Choose a datastore and the form offers its
storage policies (replicas, performance class); with *Automatic* as the datastore, or on an SCP older than
6.9.0, there is none to choose and SCP's default applies. It applies to VMs made from then on. The boot
image is uploaded by the manager by itself, once per pool; **Use an ISO image already in SCP** is for a site
where you put this manager's boot ISO into SCP yourself (download it from the console's header). It must be
the current one: after a manager update, upload the new ISO and choose it again. SCP does not say where an
image's file is. One that is not where SCP puts the images uploaded through its API is refused by its path
(SCP 6.12.0: "The ISO file does not exist. Please check the CD/DVD configuration of the VM and try again.";
6.11.3: "The image file (...) does not exist"); the VM is then made without it and the image goes into its
CD drive by id, so that VM has no tools ISO (next paragraph). Until 2026-12-05 the 6.12.0 sentence was not
taken as that and the VM was not made; the correction is tested on the fake SCP, not yet on a real one.

**A new VM without HCI's tools image.** When SCP did not take the boot image by its path, the VM is made
with the image by id and has no tools ISO; the same after "Restart from the current boot image". The
machine's page and the Cut over dialog say so before the cutover: the tools are not installed by themselves
(a Windows system then starts from an IDE disk); install them from the VM's page in SCP afterwards.

While a line fails the pool's row reads "Can't be used", and no new VM is tried there: a job is refused
with the line's sentence, as on an HCI destination. A check that got no answer from SCP is repeated by
itself after 1, 5 and 15 minutes. What the check cannot tell: whether SCP accepts the VM itself (the
host name, attaching the image); that still shows at the first machine.

### 7.5 The hand-over at the cutover

Each step is in the job's log by name:

1. `scp.find`: SCP looks for the new VM by its exact name in the pool, confirmed by a MAC address. It
   asks again until SCP lists it (3 minutes at first; the deadline adapts to how long SCP took before).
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
SCP ..."), next to **Try the refused ones again**.

A machine that goes into a pool names its sixth step "Running in SCP"; handed over, its state reads
"In SCP" in both lists (`in_scp` on its row). The last column of the board is "Running on HCI or in SCP"
when the manager has destinations of both kinds.

**A failure never undoes the cutover.** The new VM is ready but not started, and the source was not
touched. The detail says:
"cut over; not yet in tenant tenant-one: <SCP's message>. The new VM is ready but not started, and the
source was not touched: hand over again, or start it under the admin project (Start outside the tenant)".

Hand-over failures and what to do:

| Sentence | Meaning | What to do |
|---|---|---|
| "SCP has no VM named "fin-db01-hci" in pool Pool-A: check that the VM exists on the HCI cluster of this pool and that SCP has picked it up (it can take a few minutes after the VM is made)" | SCP has not listed the VM yet | wait a few minutes, then Hand over again |
| "SCP has 2 VMs named "fin-db01-hci" in pool Pool-A that match (ids ...): rename the extra ones in HCI or SCP so the VM to hand over is unique, then try again" | name clash | rename the other VM, then Hand over again |
| "SCP has a VM named "fin-db01-hci" in pool Pool-A, but none of its network cards (...) has the MAC address of the migrated VM (...): it may be another VM with the same name" | a different VM with that name | find and rename it |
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
| `vm-claimed:<address>` | "Another machine (<address>) claimed to be its new VM; refused" | check the machine at <address>: it holds the enrollment secret and copied the new VM's MAC (section 3 of docs/security.md); the job goes on with the VM bound first |
| `destination-blocked:<destination>` | "The destination <destination> cannot create VMs (see its check)" | open the destination's check (`hcimig ctl check hci-a`) |
| `destination-full:<destination>` | "The destination <destination> has no room now" | free space or memory on HCI; it continues by itself |
| `handover:<tenant>` | "Cut over, not yet in tenant <tenant>" | section 7.6 |
| `handover:admin` | "Cut over, not yet in its SCP group and networks" | section 7.6 |
| `retrying:<step>` | "Failed at <step>; tried again by itself" | usually wait; it retries 1, 2, 5, 10, 15 minutes |
| `failed:<step>` | "Failed at <step>" | read the trail (section 12) |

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
5. For SCP: the quota checks run again at the cutover. Run the dry run (section 5.4) the day before.
6. Look at **Short cutover** on each machine (`short_cutover` in `GET /api/machines`): yes or no, and
   why. A "no" means that machine's final copy reads its whole disks: plan its downtime by size, or
   fix the reason first (table below).

**What keeps a cutover short, by kind of source.** A cutover is the final copy, adapting the guest
and switching the new VM to its own disk. Only the final copy can grow with the size of the disks,
and only when the source cannot say what was written since the last copy. "Not proven" means built
and tested against fakes, not yet run on a real system of that kind.

| Source | What makes its cutover short | What breaks it (the next copy then compares everything, once) | Proven |
|---|---|---|---|
| VMware VM, powered off | Nothing was written: 256 check blocks per disk | The VM was started in between | yes (67 s cutover) |
| VMware VM, running | Changed-block tracking (turned on by the first copy) | Tracking switched off in Settings; a snapshot or tracking reset by others; a disk resized | yes (lab: ESXi 6.5 through vCenter 6.7; two running VMs, each compared whole before its cutover, nothing missed) |
| Hyper-V VM | Resilient change tracking: a reference point kept after each copy (at most two per job, removed when the job is deleted or moved, listed in the host check) | Configuration version below 8.0 (upgrade it); checkpoints turned off; the reference point removed by others; the host's record of reference points lost; a disk resized | yes (lab: one Windows Server 2022 host; Linux guests, and two running Windows Server 2022 guests under steady writes, each compared whole before its cutover, nothing missed, 2026-12-10). A disk whose id Hyper-V does not accept (seen on a `.vhd` file) is compared whole |
| Nutanix AHV VM | The machine's setting "Track changes with a protection domain" (Automatic by default: a protection domain holding only this VM is added on the cluster for a VM in none; "Also use the VM's existing protection domain" adds hcimig's local snapshots to the domain a VM is already in; Off: none): changed regions between the protection-domain snapshot kept from the last good copy and the new one (at most two per job, so a failed or retried copy still asks Prism; removed after the cutover and when the job is deleted or moved). Off, or a VM already in a domain under Automatic: every copy compares the whole disks | Setting Off; the VM in another protection domain (Automatic), or in a Metro Availability, synchronous or inactive one; a kept snapshot deleted or expired (7 days); a disk resized; any error from Prism | no (on a real AOS 7.3 cluster: every Prism call of the route, and two snapshots read over iSCSI with the changed regions checked against the data; a whole migration has not run, nor the existing-domain case) |
| Agent inside a running Linux (managed) | The kernel's block trace since the last copy | A restart of the agent or the machine; lost trace events; a kernel without the trace | no (real-kernel tests only) |
| Agent inside a running Windows (managed) | The disk I/O event trace (ETW), checked by a self-test at the agent's start | A failed self-test; lost events; a restart of the agent or the machine; write counters that disagree with the trace | run on the lab on Windows Server 2022 (two migrations under load, nothing missed) and once on Windows 7 SP1; not yet on other Windows versions, so the compare before the cutover stays |
| Machine started from the hcimig image | The kernel's write counters did not move: 256 check blocks per disk | Anything written to the disks while it ran | yes (lab: CentOS 3.9, 4.8 and 5.4 machines; every compare of the whole disks after an "unchanged" copy found nothing) |

When a copy could not use the tracking, its log says why (step `source.changed-areas`), and the
machine's Short cutover turns to "no" until a copy that can use it again.

**A record that is not proven is checked.** A record that says too little means blocks that are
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

- Planned cutovers start by themselves (section 6). To start by hand:
  `hcimig ctl cutover <job> --yes`, or for a wave `POST /api/waves/w-finance/plan-cutover`.
- Watch the **Problems** group. Each problem says its cause and the actions that fix it.
- `hcimig ctl wait <job> --state done` returns only after the SCP hand-over ended.
- **The source is not confirmed off.** With "Shut the source down" or "Take it off the network", the new
  VM is started only when the source is known to be off. When the source's platform says the order
  failed, says nothing within 90 s, or an agent told to disconnect never answered, the cutover stops at
  its last step: the copy is complete, the new VM boots from its own disk, and it is **not started**. The
  machine is in Problems ("Failed at: source shut down or taken off the network") and its page says why.
  Three ways on:
  - do nothing: the new VM starts by itself when the platform reports the source off (a guest that takes
    long to shut down);
  - **Tell the source again** (`POST /api/jobs/<id>/source-off`), for a source read through its platform:
    the order is given again, its word awaited, the new VM started;
  - check the source yourself, shut it down or disconnect it by hand, then **Start the new VM**
    (`POST /api/jobs/<id>/boot`). The record says that a person chose to start.
  Before 2026-12-04 the new VM was started all the same and only the record said so.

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

**Free space of a Windows source.** The agent asks each NTFS volume's shadow copy which clusters are free
and does not read them; the new VM gets zeros there. A copy, a verify and the cutover therefore take time in
proportion to the data, not to the size of the disk. The source's step says, per volume, for example
"C: NTFS 39.7 GiB, 8.2 GiB in use; 31.5 GiB of free space is not read". ReFS and FAT volumes, a volume whose
shadow copy failed, and everything outside the volumes (partition table, EFI partition) are read whole; the
line then says why. A verify compares free space as zeros, so space freed since the last copy (a deleted file)
is zeroed on the new VM and is not counted against the source's record of written areas.

**Page file and hibernation file.** VSS does not keep the content of the page files (`pagefile.sys`,
`swapfile.sys`, and any other the registry names) or of `hiberfil.sys`: it reads differently through each shadow
copy without a recorded write, which used to make every cutover compare the whole disk. Their clusters are now
treated like free space: not read, zeros on the new VM. The files stay; Windows sets up the page file at start,
and a zeroed hibernation file just means a normal start. One thing is lost: a crash dump that a blue screen left
in the page file and that Windows has not yet saved as `MEMORY.DMP`. Save such a dump before the cutover. The step
says, per volume, for example "C: page file and hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys
1.4 GiB)"; a file that cannot be looked up is read as before, and the line says why.

### 8.6 Keep the night quiet

Copies of other waves still run on their schedule. To hold them:

```sh
hcimig ctl act pause --wave w-payroll --yes      # a copy under way stops; nothing starts by itself
hcimig ctl act resume --wave w-payroll --yes
```

A pause stops a copy under way or waiting, and stops everything that would start by itself (schedule,
creation, retry, planned cutover) until resumed. Pausing does not touch a cutover that has started.

### 8.7 Acting on many machines safely

`hcimig ctl act` with a filter first counts the machines the filter matches, then sends that number as
`expect`. If the number changed in between, the manager answers `409` and does nothing. Run it again
and read the new number. The answer lists what was done and what was refused, with the reason; the CLI
exits 5 when something was refused.

### 8.8 Going back after a cutover

hcimig copies one way and does not go back for you: going back changes production machines, so a person
does it. The page of a finished machine has the steps under **Going back to the source**, for what that
cutover did. In order:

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
4. **In hcimig the machine stays finished**, as the record of what was done; nothing there needs undoing.
   To migrate it again later, remove the machine (you choose whether its new VM is deleted, section 7.8)
   and add it again: the first copy then runs in full. If its agent was removed at the cutover, install
   the agent again first.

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
- It takes the room of the machine's disks on the datastore until the test is ended.
- Guest tools are scheduled as at a cutover, but a test VM never reports them to the manager.

Where: Sangfor HCI that hcimig is signed in to (run on the lab with HCI 6.12.0). Not yet through
SCP alone, and not for a VM made by hand: there, clone the new VM on the platform yourself while
no copy runs; that clone holds the copied system before its adaptation.

---

## 9. Upgrading the manager and the collectors

### 9.1 Order

1. Take a backup (section 10.1) and copy it off the manager.
2. Choose a quiet time: no cutover running or planned in the next 30 minutes.
3. Update the manager. With a data disk, its state, the kept sign-ins and the SCP connection stay
   (seen at every upgrade on the lab). Keep the previous image as a fallback.
4. After it starts: sign in again (all sessions end at a restart). If the manager does not keep
   sign-ins, sign in to every connection again: until then their machines show
   "The connection <name> needs its sign-in".
5. Collectors update by themselves (9.2).
6. New VMs that run an older boot image: see 9.3.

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

A collector that reports an older build shows *Update available*. While no copy runs through it, the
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
adaptation) is part of that image. Its page says which build it runs and offers **Restart from the
current image**. A VM that no copy was started for is restarted without asking. One with a copy is
restarted only when asked; its next copy then compares the disks once in full (nothing is copied twice).

### 9.4 Install commands, the new VMs' key, and the agent service (round 11)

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
  Linux `hcimig-agent.service` (or a line in `/etc/rc.local` without systemd), Windows a startup task
  `hcimig-agent` running as SYSTEM. Its identity is in `/var/lib/hcimig/node.json` or
  `%ProgramData%\hcimig\node.json`, readable by root / SYSTEM and Administrators only; the install code
  is never written. `--foreground` runs it in the terminal only, as before.
- **Removing it**: `hcimig agent --uninstall` on the machine (or the removal after the cutover) removes
  the service, the identity file and the program. The copy on the new VM loses them too.
- **The Hyper-V host agent is a service too (2026-12-07).** Run on the lab on one host (Windows
  Server 2022): install, a restart of the host, a killed service, removal. The command under *Add a machine → Hyper-V VM*, run in PowerShell as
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
  in the window as before and installs nothing; so does a shell that is not elevated, and it says so.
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
- **The Hyper-V host agent does not update itself.** Running the console's command again on the host
  updates it (above).
- **The new VMs' key** is only in the boot image the manager uploads to a destination. It renews by itself
  every 30 days; destinations get the new image at their next new VM. To renew at once (for example after
  someone copied an image off a datastore): *Settings > This manager > The new VMs' key > Renew now…* in
  the console (it shows the key's generation and dates, never the key), or `hcimig ctl enroll renew` (add
  `now` to upload everywhere at once). New VMs already created keep working.
- **Two machines claim one new VM**: the machine shows the problem and its copies stop until you choose
  *Keep the one that reported first* or *Recreate the new VM* (deleted and made again; its copy starts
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

---

## 10. Backup, restore, and a second manager

### 10.1 Backup

```sh
hcimig ctl backup /secure/place/mgr-2026-12-12.json      # written with mode 600
```

One JSON file with the manager's id, its jobs, waves, archive and job logs. It always holds every job's
token (without them no source reconnects). When the manager keeps sign-ins, it also holds the kept
platform passwords and the admin token. **Keep the file like a password.** Admin only.

### 10.2 Restore

```sh
hcimig ctl restore /secure/place/mgr-2026-12-12.json --yes
```

The file is checked (format, and that its state belongs to its manager id) and staged. It applies **at
the next start**: restart the manager. The replaced `state.json`, `state/` folder, `archive.json` and job logs
are kept as `*.before-restore-<time>`. A file without the admin token keeps the token of the manager it is restored
on. Refusals: "this is not an hcimig backup file", "the backup's state does not belong to its manager
id".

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

**A second manager after a lost one**: restore the lost manager's backup on the new one. It becomes the
same manager (same id), so no take-over is needed. Take-over is for machines that a *different* manager
was copying.

---

## 11. The audit record

Every change made through the API is one line: who (`actor`: the account name, `admin` for break-glass),
what (`action`), on what (`target`), from where (`remote`), and `result` (`""` when done, otherwise the
reason it was refused). Sign-ins and their failures are in it too (`account.login`, `console.login`).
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

**Times and time zones**

- Each place says its zone: the job's short log and details ("trying again at 23:15 UTC+07:00") use
  the zone in *Settings* (UTC without one); `hcimig ctl job` and `ctl trail` print in the zone of the
  computer they run on and say so in their first line; the console uses the browser's zone.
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

---

**The new VM could not be created**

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

**The new VM never reports in**

- You see: cause "The new VM on hci-a was started but has not reported in: open its console on the
  platform", group Problems; in the job log "the new VM "..." was started 6m0s ago from the boot image
  and has not reported in (allowed: 5m0s)".
- Why: the boot image cannot reach the manager: no network card on the right network, no address
  (DHCP), a firewall, or the VM did not boot from the image. The time allowed is twice the longest a
  new VM took on this manager, at least 5 minutes.
- What to do: open the VM's console on HCI. The boot image's screen says what is missing.
- A **black screen with only a cursor** on a VM with **UEFI firmware and one core**: the boot image does
  not start on such a VM on HCI when its display adapter is **Cirrus** (HCI's UEFI firmware then leaves
  the kernel no memory below 1 MB, and it stops before the screen comes up). Since 2026-12-06 hcimig
  makes UEFI VMs with the Standard VGA adapter (and, as a second safeguard, with two cores while the
  boot image runs; the system gets its one core at cutover). For a VM made before that, press **Start
  it from the boot image again**: it gets Standard VGA and two cores for the copy. A VM you made by
  hand: choose Standard VGA as its display adapter (or give it two cores for the copy).
- A migrated **UEFI system that stays in its boot loader** (Debian 12 and other systems with GRUB 2.06:
  `error: cannot allocate real mode pages`, then the boot menu for ever): the same cause, a UEFI VM
  with the Cirrus display adapter. Power the VM off, set its display adapter to Standard VGA on HCI
  (or on SCP: the VM's settings, graphics card), start it. hcimig sets this itself at cutover, on HCI
  since 2026-12-06 and through SCP since 2026-12-07.
  A VM you made by hand keeps what you chose: the instructions for it name Standard VGA.
- If the VM is not running the boot image at all (it could not be started from it: "VM created but could
  not be booted from the hcimig ISO", or it was restarted into something else), press **Start it from
  the boot image again** on the machine's page. hcimig attaches its current boot image and restarts the
  VM; the machine waits for the VM again and takes it by itself when it reports in. The button is there
  for a VM that never reported in, for one that is silent long after its start, and for one that reported
  in and went silent (then the next copy compares both disks once in full; nothing is copied twice). It
  is not there for a VM a person made by hand (`manual` destination): boot that one from the ISO
  yourself.

**The agent cannot enroll, or "does not match the pinned fingerprint"**

- You see on the source (`hcimig logs`, or `agent.log`): "the manager certificate does not match the
  pinned fingerprint", or enrollment refused; on the manager, step `api.tls` "admin listener: ... bad
  certificate: a program at that address refused this manager's certificate".
- Why: the agent was started with the address and fingerprint of a manager whose certificate has
  changed since (a new data disk, a restore), or of another manager.
- What to do: start the agent again with the address and fingerprint the console shows now
  (*Add machine*). Do not turn the check off.

**Adapting the copied system failed**

- You see: failed at a `finalize.*` step (for example `finalize.initramfs`), with the tool's last lines
  in the error.
- Why: the new VM's system could not be prepared for HCI (drivers, boot loader, network names).
- What to do: read the first `FAILED` line of steps.txt and the `finalize.output` lines before it in
  trail.txt. The source is untouched; fix the cause in the source system (often a full `/boot`) and
  copy again.

**The agent's service never reached the manager**

- You see: the source is in Problems with "Installed, but its service has not reached the manager",
  step `agent.install-failed` in its trail, and on the machine the install command said "its service
  ... has NOT reached the manager" and ended with status 1.
- Why: the install command now waits until the service it left registers with the manager (it says
  "installed" only then). There is no short deadline: it prints one "still waiting" line when it takes
  longer than usual and gives up after 10 minutes. On the lab two causes were found: SELinux confining
  the service so it could not connect, and a Windows startup task that never started.
- What to do: read the evidence in the event (or the node's `install.text`): `systemctl status` and
  the journal, or the Task Scheduler's own listing of the task (in the system's language), the
  service's last log lines, and the last SELinux denial when there is one. Fix that on the machine,
  then run the install command again. "unconfirmed" means the manager could not be asked; the service
  may be fine: look at the machine in the console. A service that arrives later clears the problem.

**Guest tools in the new VM: what happened inside**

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

**os-results.jsonl: which systems go through, across sites**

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
- `install` (kind agent-install): `how` (systemd, rc.local, windows-task), `ok`, `seen_after_seconds`,
  `replaced`, `reason` (the state when not seen), `version`, `env`.

**Parts of the source could not be read**

- You see: "4.0 MiB of the source could not be read in the copy of ...; it went over as zeros. The next
  copy reads the whole source again; a cutover is refused while this stays".
- Why: read errors on the source disk or its storage.
- What to do: check the source's storage. A cutover with the error left needs your explicit choice.

**The source disk stopped answering during the copy**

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

**Lines on a new VM that look like errors but are not**

- "connection test from ..." and "a connection closed without being used" (debug): the manager or a
  collector tested the port. Nothing to do.
- "refused a connection from ...": a program that does not know the job's token. Something else on the
  network tried the port.
- "the manager is out of reach through the relay ...: open TCP port 7443 from this VM to the manager"
  (said once after a minute): the new VM cannot reach the relay. Open the port.

**A verify repaired differences**

- You see: "compared every block: 60 GiB, differences repaired: 14.0 MiB (12.0 MiB in what the source's
  record reported as written since the last copy, expected while the machine runs; 2.0 MiB the record
  had not reported: ...)".
- Why: the machine kept running, so blocks written since the last copy differ: that is expected. Blocks
  the record had not reported were either written after the verify began, or the record missed them;
  `source.record-missed` then says so and later copies compare everything.
- What to do: nothing for the expected part. A cutover's final copy covers what is written later.

---

**Many machines say "Waiting for its turn"**

- You see: "this copy waits its turn: "web07" is being copied from the same host (esx-07), which takes 1
  at once (...). It starts by itself" or "waits its turn: datastore ... takes 4 at once; place 3 of 40 in
  its line".
- Why: a gate is full (section 2.2). On a busy host the manager keeps one copy at a time on purpose.
- What to do: usually nothing. Look at *Settings → Copies at the same time from one host*. Spread waves
  over more hosts. Raise a ceiling only if the customer agrees.

**A try was taken back**

- You see (job log, step `copy.pace`): "with 2 copies at once host esx-07 delivered 60 MB/s in total
  (55 MB/s with 1) and answered 80% slower ..." and the copy goes back to waiting.
- Why: one more copy did not pay, or made the host slower.
- What to do: nothing. The next try is in 30 minutes or later.

**Machines wait to be created**

- You see: "waits for its new VM to be created: place 12 of 300 in the line for hci-a, which takes 4
  creations at once", or "waits for room: hci-a has room for 20 of the 300 new VMs planned there (...):
  ... It is created by itself once there is room (copies finish, VMs are removed, or the ceiling is
  raised on the platform)".
- Why: the creation line, or the datastore or memory on HCI is full counting what is already promised.
- What to do: free space on HCI, or split the wave. Cause `destination-full:hci-a`.

**A batch has refused VMs**

- You see: item `reason` "its reader did not report in within 10m0s".
- Why: the reader on the collector (or the manager) could not start or reach the VM.
- What to do: check the collector (`hcimig ctl collector status vc-north`); send the same batch again,
  only what is missing is added.
- You see: "no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine
  goes to". What to do: section 5.5.

**"Connection lost" on a copy**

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

**A copy ended because its reader went away**

- You see: "the reader was restarted while the pass ran (it enrolled again from ...)", or "the copy
  stopped: the new VM ended its session (...) and the reader has sent nothing for ...".
- Why: the reader restarted, or the new VM dropped the session.
- What to do: nothing when the cause is the connection; automatic tries start the pass again.

**A connection needs its sign-in after a restart**

- You see: cause text "The connection vc-north needs its sign-in"; in checks and calls,
  "sign in to this connection again: this manager does not have its password any more".
- Why: the manager does not keep sign-ins (*Settings → What this manager keeps*), or has no data disk.
- What to do: sign in again in the console. For SCP: "sign in to SCP scp-one again: this manager does
  not have its secret key any more".

**A platform refuses the sign-in the manager keeps (a rotated password, a locked account)**

- You see: on Today "<name> refused the sign-in kept here"; the same box on the connection's card (under
  *Add a machine*, *Destinations*, or the SCP card) with the platform's own words, and the badge
  "Sign-in refused"; its machines show "The connection <name> needs its sign-in".
- Why: the password or key was changed on the platform, or the account is locked, disabled or expired.
- What the manager does: it stops using that sign-in by itself, so that repeated tries do not lock the
  account out, and tries it once every 15 minutes. If the platform takes it again (an identity source that
  was away), the box goes away by itself. Copies already made are kept.
- What to do: press **Sign in again** on the box and enter the new password, under the same name. Machines
  go on from where they were. A collector at a VMware site and a reader that is already running keep the
  sign-in they were given; the new one is used for everything the manager starts from then on.

**Adding a connection fails with a name**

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
- You see: "192.0.2.30 did not answer on its address; if it is behind a proxy it may only answer under
  its name: use the name (and make sure this manager can look names up), or give the name as
  server_name on the connection".
- What to do: use the name, or for SCP give `server_name`.

**The collector is offline**

- You see: cause "The collector or Hyper-V host col-north is offline"; adding a VM says
  "the collector col-north is being updated; add the VM again when it reports in (a few minutes)" when
  it is in an update.
- What to do: open the collector VM's console in vSphere; the menu shows network status. When it
  restarts, nothing has to be done: the manager sends it its VMs again and cut-short copies continue.
- A Hyper-V host: on the host, look at the task `hcimig-hyperv-host` in Task Scheduler (it should be
  running) and at its log in `C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`. A host agent
  started with `--foreground` runs only while its window is open.

**The planned cutover did not start**

- You see (job log): "the cutover planned for ... was NOT started: ... Nothing was changed. Plan it
  again, or cut over by hand".
- Why: a copy was still running, the machine was not ready, the source was offline, or the wave's window
  was over, for an hour after the planned time.
- What to do: fix the reason, then plan again or cut over by hand.

**Cut over, not yet in the tenant**

- You see: status "Hand-over failed", cause "Cut over, not yet in tenant tenant-one".
- What to do: section 7.5 and 7.6.

**Another manager is copying**

- You see: "manager "..." (aaaa1111) is copying this VM: ... Nothing was removed. ..."
- What to do: section 10.3. Never take over from a manager that still runs.

**An operator cannot see a machine**

- You see: `404` for a machine that exists, or the machine is missing from lists.
- Why: it is outside the account's scope (section 4.2).
- What to do: an admin adds the connection, destination, tenant or wave to the scope.

**A many-machine action answers 409**

- Why: the number of machines the filter matches changed since you counted.
- What to do: run it again and check the new count.

**The console is slow to sign in at very large size**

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
| Add a cluster | `hcimig ctl batch vc-north --cluster Cluster-A --wave w-finance --auto-start --key w-finance-a` |
| Add from a list | `hcimig ctl batch vc-north --from vms.csv --destination hci-a` (a `ref` or `name` column) |
| Start many | `hcimig ctl act start --wave w-finance --group to-start --yes` |
| Pause, resume | `hcimig ctl act pause --wave w-payroll --yes` |
| Plan cutovers | `hcimig ctl act plan-cutover --wave w-finance --arg "2026-12-12 22:00" --yes` |
| Source choice | `hcimig ctl act source-after --wave w-finance --arg disconnect --yes` |
| Verify | `hcimig ctl verify <job>` |
| Test start, end test (8.9) | `hcimig ctl test-start <job>`, `hcimig ctl test-end <job>` |
| Cut over one | `hcimig ctl cutover <job> --yes && hcimig ctl wait <job> --state done` |
| Hand over again | `hcimig ctl handover <job>`, or `hcimig ctl act handover --cause handover:tenant-one --yes` |
| Start outside the tenant | `hcimig ctl act start-anyway --ids <job> --yes` |
| Change the target | `hcimig ctl target <job> --pool Pool-A --tenant tenant-one --vm-group finance --network vpc:sub-1` |
| Collector | `hcimig ctl collector status vc-north`, `collector update vc-north` |
| Check a platform | `hcimig ctl check hci-a` |
| Backup, restore | `hcimig ctl backup FILE`, `hcimig ctl restore FILE --yes` |
| Take over | `hcimig ctl takeover <job> <manager-id> --yes` |
| Report | `hcimig ctl report -o report.html` |

Exit codes: 0 ok, 1 error, 3 timed out, 4 job failed (or a check is blocked), 5 something was refused
in `act` or `batch`.

There is no CLI command for accounts, mapping rules, waves themselves, options or the audit record:
use the console or the API (docs/api.md).
