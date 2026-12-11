# hcimig manager API

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This is the contract between the manager and anything that drives it: the
console, the `hcimig ctl` command line, scripts. Everything here is JSON
over HTTPS on the manager's admin port.

## Conventions

- **Sign-in.** Every call below needs the admin session cookie (the console)
  or `Authorization: Bearer <admin token>`. Without it: `401 {"error": "sign in with the admin token"}`.
- **Changes** (anything but GET) also need the header `X-Hcimig: 1`;
  without it: `403 {"error": "missing X-Hcimig header"}`.
- **Errors** are always `{"error": "<a sentence a person can read>"}` with
  status 400 (the request cannot be done as asked), 404 (no such thing),
  405 (wrong method), 409 (it conflicts with what is going on), 500.
- **Times** are RFC 3339 in UTC (`"2026-12-03T08:15:00Z"`). Sizes are bytes
  unless the field name says `_mb`.
- **Fields may be added** to any answer at any time. Ignore what you do not
  know. Fields are only removed with a note here first.
- **Audit.** Every change made through the API is recorded (see
  [Audit](#audit)).

---

## A. Several managers on the same platforms

Every manager has an **id**: 8 lowercase hex digits, made at its first
start, kept in its state (and so in a backup), and a **display name**.

Readers name their snapshots `hcimig-m<id>-<time>` (VMware) or
`hcimig-<vm>-m<id>-<time>` (Nutanix). A reader removes only snapshots of
its own manager, plus old snapshots without an id (from before ids existed,
so upgrades do not leave them behind). When a VM has a snapshot of
**another** manager, the copy stops, nothing is removed, and the job's
detail/log says:

> manager "Bangkok DC" (aaaa1111) is copying this VM: VM "web01" has its
> snapshot "hcimig-maaaa1111-20261203T081500Z". Nothing was removed. If that
> manager is gone for good, take this machine over from it …

Hyper-V checkpoints were always named after the job (job ids are unique
per manager), so a manager never removed another one's checkpoints.

The problem cause of such a machine is `other-manager:<id>`
(see [/api/machines](#c1-get-apimachines)).

### GET /api/manager

```json
{
  "id": "3f9c0a12",
  "name": "Bangkok DC",
  "display_name": "Bangkok DC",
  "version": "1.31.0",
  "images": [
    {"name": "hcimig-site-1a2b3c4d5e.iso", "datastore": "DS1", "destination": "hci-bkk",
     "at": "2026-12-01T03:00:00Z", "current": false, "removable": true}
  ],
  "image_delete": "not supported by the HCI driver: removable images are listed, not deleted"
}
```

- `name` is what was set; `display_name` falls back to the host name.
- `images`: boot images this manager uploaded. `current`: the image new VMs
  boot from now (or one a destination still uses). `removable`: an older
  one of this manager no destination uses. They are **not** deleted: the
  HCI driver has no delete call. Show them so a person can delete them in
  HCI.
- `unreadable` and `unreadable_note` (round 7, only when not empty): what
  the last start could not read from the data disk (the state is one file
  per job and node since round 7: a file damaged by a disk fault loses
  that record only), e.g. `["job web01_20261203-0900 (a1b2c3d4e5)"]`. The
  manager runs with the rest; the log says where the file was kept.
  Show it as a warning to admins.
- `new_vm_key` (capability `manager.new-vm-key`): `{"gen": 3, "created":
  "…", "renews": "…", "why": "renewed"}`: the generation of the new VMs'
  key, since when, and when it renews by itself. Never the key. `POST
  /api/enroll/renew[?upload=now]` makes the next generation now and answers
  `{"gen": 4, "destinations": [{"destination", "image", "before", "done"}]}`
  with `done` `next-vm`, `uploading` or `manual`.

### The floor on a source datastore

Capability `options.source-free`. `GET /api/options` has `source_free_pct`
(default 5) and `source_free_gib` (default 10): the free space the readers
keep on a datastore (a volume of a Hyper-V host) while a snapshot or
checkpoint of a running VM grows there. `POST /api/options` sets them:
`source_free_pct` 1 to 50, `source_free_gib` 1 to 100000, `0` for the
default; another number is answered with 400. Both are also in `ceilings`
(below) with `default`, `max` and `set`, so a page that lists the ceilings
shows them without knowing them. A change applies from the next copy that
starts.

A copy that was refused or ended for this reason leaves the job `failed`
with `failed_step` `source.space`. While the manager tries it again by
itself, `retry_at`, `retry_no` and `retry_max` (6) are set as for a lost
connection, `retry_why` is `"space"` (absent for a network retry), the
row's `cause` is `retrying:source.space` and `detail` starts with
`waits: its source datastore is short of free space`. After the last try,
or for a final copy (never retried), `retry_at` is absent and `cause` is
`failed:source.space`. `retry_why` is on `GET /api/jobs/{id}` and in the
full state only, not in the rows of `/api/machines` or the slim state.

The order to copy that a reader gets (`sync` in the node API) carries
`space`: `{"share_pct", "amount_gib", "need"}`, each left out when 0
(`need`: bytes this VM is expected to write while it is copied). Only for a
VMware or Hyper-V source; a reader that does not know the field keeps no
floor.

### Ceilings in GET /api/options

Capability `options.ceilings`. Beside each ceiling's value by its key
(`copies_per_host_max`, `copies_per_datastore_max`, `copies_per_site_max`,
`copies_total_max`, `creates_per_destination_max`, `batch_parallel_max`,
`handover_parallel_max`, and the two keys of the floor above), `ceilings`
lists them for a page:
`[{"key": "copies_total_max", "value": 100, "default": 100, "max": 10000,
"set": false}, …]`. `set` says a person changed it. `POST /api/options`
with a key sets it; `0` goes back to the default.

### A connection's collector

`collector` in a vSphere, Nutanix AHV or Sangfor SCP connection has
`place`, `datastore`, `network`, `vm_ref` and the `ips` it reports (on
Nutanix: the cluster, the storage container, the AHV network; on SCP: the
resource pool, its datastore, the admin project's classic network or
"Edge/port group", and SCP's id of the VM). Capability `collector.where` adds
`address` (`{"ip", "gw", "dns"}`, only when it was given an address by
hand; without it the collector asks DHCP) and `remote: true` for a
collector at another site.

### POST /api/manager

Body `{"name": "Bangkok DC"}` (at most 64 characters, no quotes,
backslashes or line breaks). Answers like GET.

### POST /api/jobs/{job}/takeover?arg={manager id}

For a machine another manager was copying and that manager is gone for
good: this manager's next copy of **this machine only** removes that
manager's snapshots of it. Answer `{"ok": true}`. Errors (400): not 8 hex
digits; this manager's own id. Repeating it is harmless.

CLI: `hcimig ctl takeover <job> <manager-id> --yes`, `hcimig ctl manager [--name NAME]`.

The job shows the managers it took over from in `adopt: ["aaaa1111"]`.

New VMs on HCI do **not** carry the manager's id: the HCI create form used
by the driver has no description field. The job (destination, `vm.id`) is
the record of which manager made a VM.

---

## Audit

### GET /api/audit?limit=200&target={id}&action={action}&actor={name}&action_prefix={p}&since={t}&until={t}&before={t}

Newest first. Every filter is optional and they combine (round 5):
`actor` (exact), `action` (exact), `action_prefix` (`machines.`,
`account.`), `target` (exact), `since` / `until` (RFC 3339, inclusive),
`before` (RFC 3339, exclusive: the next page). A time that does not parse
is `400`. `limit` 1–5000, default 200.

```json
{"entries": [
  {"at": "2026-12-03T08:15:00Z", "actor": "admin", "action": "job.cutover", "target": "a1b2c3d4e5",
   "remote": "192.0.2.5:51234", "result": "", "f": {"arg": ""}}
],
 "next_before": "2026-12-03T08:15:00Z"}
```

- Paging: `next_before` is the time of the last entry given when the page
  is full (`""` when there is no more). Ask again with
  `before=<next_before>` and the same filters.
- `actor` is the account's name, `"admin"` for the break-glass sign-in.
- `result` is `""` when it was done, otherwise the reason it was refused.
- `action` values: `job.<action>` (sync, cutover, stop, provision, delete,
  takeover, …), `manager.rename`, and those of the later sections.

---

## Creating a job: the destination when none is given

`POST /api/jobs` with no `destination` (or `""`):

- exactly one real destination is configured: that one;
- none is configured: `"manual"` (a VM made by hand);
- several: `400 {"error": "there are 2 destinations (hci-a, hci-b): say which one this machine goes to"}`.

A source read through its platform (a reader of a vSphere, Hyper-V,
Nutanix or SCP VM): before the job is made the manager asks its reader to
look at the VM now and waits up to 15 s for the answer, so that a disk
added since its last look (every 5 minutes) is in the job. Not asked when
the reader reported its inventory less than 30 s ago. A reader that does
not answer in time, or is older than this order (it enrols without
`knows: ["inventory-now"]`), does not stop the job: it is made from the
last look, and its record says when that was (step `inventory`).

`"manual"` is used otherwise only when it is asked for by name. (Before
release 32 an empty destination always meant `"manual"`, and so did the CLI
default.) Mapping rules, when they exist, are applied first (E); a
`target` in the request (E, H) says more than a destination.

`params` (here and in a batch's `setup.params`) takes only a job's own
settings: `virtio`, `disk_bus`, `nic_model`, `guest_tools`, `restore_ip`,
`change_record`, `catch_up`, `shutdown_order`, `pause_hold`, `stop_services`, `shadow_set`, `address_check` (`hold`, the default also
without the param: when an address of the source answers on the new VM's network before its start, the
cutover waits for a person; `warn`: it is recorded and the new VM is started all the same; `off`: the new
VM's boot image does not look; see `source_hold` with `why` `address` below), `storage`, `storage_policy`, `network`,
`networks`, `preallocate`, `cpu`, `tpm` (`on`: the new VM is made with a virtual
TPM 2.0, HCI `tpm_enabled` 1, SCP `advanced_option.tpm_enabled` 1; `off`: without one;
without the param the new VM gets a TPM 2.0 when the source has a TPM, the source's
`machine.tpm` being `"2.0"` or `"1.2"`; `"none"` or absent there: none), `nutanix_pd` (a VM read from a Nutanix
cluster: `auto`, the default, also when the job has no such param: a VM in no
protection domain is read through one hcimig adds on the cluster for it alone, so
later copies and the cutover read only what changed, removed when the job is done
or deleted; a VM already in a protection domain compares whole disks and its note
says why; `existing`: as `auto`, and a VM already in a protection domain is read
through hcimig's own local snapshots in that domain (they cover every VM of it,
are deleted by hcimig or expire after 7 days; nothing else of the domain changes;
not for a Metro Availability, synchronously replicated or inactive domain;
untested on a real cluster); `off`: no protection domain, every copy compares the
whole disks), `firmware` (`bios` or `uefi`, only for a source
that is a disk image file: such a file cannot say how its machine started, the
firmware is read off its partition table, and a disk with both a BIOS-boot and an
EFI partition is taken as BIOS; every other source says it itself and the setting
is refused), `drop_dead_shadow_storage` (`off`: the unread
stores of a Windows source's shadow copies stay on the new VM), `adapt` (`off`:
the copied system is left as it is, see [hardware.md](hardware.md); `on`: it is
adapted also on a destination that reports itself as a physical machine), and the
adaptation's switches `fix_linux`, `fix_windows`, `fix_names`, `fix_uefi`,
`fix_linkdelay`, `fix_rebuild_ramdisk`, `fix_disks_online` (each `0` or `1`;
`fix_disks_online=0`: a migrated Windows keeps its new-disk policy at the first
start, and data disks may come up offline; the manager refused
the first six from the release that listed a job's settings until 2026-12-06,
although this page named them). (`shutdown_order=after`: a VMware, Hyper-V or SCP VM read without an agent,
with "shut down" or "disconnect" chosen, is shut down or taken off the network
after the cutover, as in earlier releases, instead of before the final copy. `pause_hold=on`: a Linux machine
with the agent, with `freeze` and "shut down" or "disconnect", keeps its writes paused from the final copy
until its network cards are down; `off`: the pause ends when the final copy is stored. No such param (since
2026-12-11): on where a database was found on the machine or it is in an application group, else off (the
job's `pause_hold` view below says which). It is ignored for every other kind of source; see
[changes.md](changes.md), section 1.5.)
(`stop_services`: a Windows machine with the agent on its own system only, else `400`: the services stopped
on the source right before the final copy, by the name `sc query` shows after SERVICE_NAME, separated by
commas, semicolons or blanks, at most 20, each of letters, digits and `_ . $ -`; kept as a comma-separated
list; no such param: none is stopped. `shadow_set`: `on`, the default, also without the param: a Windows
agent reads all volumes of a copy from one shadow copy set taken with the applications' VSS writers;
`off`: a shadow copy per volume. See [changes.md](changes.md), sections 2.3 and 2.5.)

`freeze` ("pause writes on the source for the final copy") is kept only where hcimig can do it: a Linux
machine with the agent on its own system, and a VMware VM. For every other source a job is created with
`freeze` false whatever the request says (the command line and a batch send `true` by default), `settings`
does not set it, and the job's record says so once (`job.option`). Until 2026-12-10 such a job kept
`freeze: true` and its record and report said that writes had been paused; a job stored that way is put
right when the manager loads it. Anything else is `400`, the batch before
any VM is added: a destination's own key (`connection`, `url`,
`thumbprint`, `user`, `pass`, `user_env`, `pass_env`, `iso`,
`iso_unlisted`, `pool`, `group`, `image`, ...) gets "a job may not set
"url": it is a setting of the destination; ...", a key starting with `_`
"... the manager's own", an unknown key "a job has no setting "x"; the
settings a job may have are ...". A job stored earlier with such a key
keeps it, but the destination's value is used.

---

## B. Where each machine comes from: `origin`

Every listed VM, every source node (`nodes[]` of `/api/state`) and every
job carries `origin`:

```json
"origin": {
  "site": "local",
  "connection": "vc-bkk",
  "platform": "vsphere",
  "datacenter": "DC One",
  "cluster": "Prod Cluster",
  "host": "esx01.example",
  "folder": "Finance/Web",
  "networks": ["VM Network", "DPG-Prod"],
  "datastores": ["datastore 1"],
  "at": "2026-12-03T08:15:00Z"
}
```

- `site`: `"local"` (read from this manager's site), the name of the
  collector or Hyper-V host that reads it, or the address a source at
  another site reaches the manager from.
- `platform`: `vsphere`, `hyperv`, `nutanix`, `hci`, or `agent` (an hcimig
  agent inside the machine; then `reports` lists what it can say about
  itself: `["hostname", "os", "disks", "network cards and addresses"]`,
  and the platform fields are empty).
- `networks`: one entry per network card, in card order.
- Fields that are not known are left out. What each platform gives:

| platform | datacenter | cluster | host | folder | networks | datastores |
|---|---|---|---|---|---|---|
| vsphere | yes | yes (empty: a standalone host) | yes | yes | yes | yes |
| nutanix | – | the Prism Element's name | host name (uuid if unreadable) | – | yes | storage containers |
| hyperv | – | – | the host | – | – | – |
| hci (as a source) | – | – | – | – | – | the VM's config datastore |

- `at`: when the connection last listed it. `gone: true`: the last listing
  no longer had it; the rest is as last seen. A job keeps its origin when
  the source goes away.
- The job also has `source_ref` (its VM on that connection); a source node
  has `connection` and `vm_ref` (empty for an agent inside its machine).
  Readers of an older release do not say which VM they read: their origin
  has only `site` until they are updated.
- For the hand-off record (below, "The hand-off record"), an origin also
  carries what the platform calls the VM and what people wrote about it
  there. All optional, left out when empty:

```json
"origin": {"...": "...",
  "server_id": "0d5b7a2c-1111-4222-8333-444455556666",
  "vm_uuid": "5031aaaa-bbbb-cccc-dddd-eeeeffff0001",
  "bios_uuid": "4231aaaa-bbbb-cccc-dddd-eeeeffff0001",
  "notes": "Owner: finance. Change window: Sunday 02:00.",
  "attributes": {"owner": "finance", "backup": "daily"},
  "tags": ["environment=production", "tier=database"]}
```

| field | vsphere | nutanix | scp | hyperv, hci, agent |
|---|---|---|---|---|
| `server_id` | the vCenter's instance UUID (`about.instanceUuid`) | – | – | – |
| `vm_uuid` | `config.instanceUuid` | – | – | – |
| `bios_uuid` | `config.uuid`, the id the guest system sees | – | – | – |
| `notes` | `config.annotation`, first 2,000 characters | the VM's description | the VM's description | – |
| `attributes` | custom attributes by name; at most 64, each value at most 300 characters | – | – | – |
| `tags` | each as `category=name`, sorted | – | – | – |

  The ids are lower case. vSphere notes, attributes and ids come with the
  property read that lists the VMs (no further call per VM); the names of
  the custom attributes are one more read per listing. Tags are read
  through vCenter's tagging interface (the vSphere Automation API, `/api`
  on 7.0 and later, `/rest` before) with a session of its own that is
  signed out again: one call for the tags of up to 500 VMs, then one call
  per tag and per category in use (at most 5,000 names). A direct ESXi
  host is not asked. A vCenter without that interface, or an account that
  may not read tags, gives no tags and never an error: the VM list then
  carries `"tags": "not read: ..."` (one sentence) beside `vms`, and
  `"tags": "read: 12 tag(s) in use, on 340 of 2000 VM(s)"` when it worked.
  Everything hcimig does there is a read. The tagging calls are written
  from VMware's reference and were not run against a real vCenter.
- No list and no state answer carries more for this: an origin is on a
  listed VM, a source node and a job as before; `POST
  /api/mappings/resolve` leaves `notes` out of its items.

---

## C3. VMs of a connection

### GET /api/connections/{name}/vms

The VM list is kept in memory per connection. A list younger than 10
minutes is answered from memory; `refresh=1` asks the platform again
(several requests at once share one listing). Hyper-V lists always come
from the host agent's last report (it is asked again when older than 30 s).

Parameters, all optional:

| name | meaning |
|---|---|
| `q` | part of the name or guest OS (any case), or the exact ref |
| `datacenter`, `cluster`, `host` | exact |
| `folder` | that folder and its subfolders (`Finance` matches `Finance/Web`) |
| `power` | `poweredOn` / `poweredOff` |
| `added` | `yes` / `no` |
| `page`, `page_size` | from 1; `page_size` up to 5000. Without `page_size`: every match (as before) |
| `refresh` | `1`: list again now |
| `format` | `csv`: every match (no paging) as a list in hcimig's own columns (the header of `GET /api/plans/<id>/csv`), with hcimig's first look at each VM and the plan columns empty, to fill in and import (`POST /api/plans`). `hcimig ctl list from <connection> -o plan.csv` |

```json
{
  "vms": [
    {"ref": "vm-42", "name": "web01", "power": "poweredOn", "guest": "Ubuntu Linux (64-bit)",
     "cpus": 4, "memory_mb": 8192, "disk_bytes": 107374182400, "disks": 2, "snapshots": false,
     "origin": {"site": "local", "connection": "vc-bkk", "platform": "vsphere", "cluster": "Prod Cluster", "...": "..."},
     "added": "a1b2c3d4e5"}
  ],
  "total": 1830,
  "listed": 20000,
  "page": 1, "page_size": 100,
  "listed_at": "2026-12-03T08:15:00Z", "age_seconds": 42, "took_ms": 9500
}
```

- `total`: matches of the filter; `listed`: VMs in the whole list.
- `added`: the job id (or, before a job is set up, the source node id) of
  a VM already added; absent otherwise.
- Hyper-V adds `listed_at`/`list_error` of the host as before; HCI rows may
  carry `blocked` (a reason key) and `error`.
- Rows are now always the same shape: `snapshots` is `false` where it was
  missing (Nutanix, HCI), `guest` and the numbers are present on HCI rows
  that could not be read.

### GET /api/connections/{name}/tree

```json
{"connection": "vc-bkk", "vms": 20000, "added": 312, "listed_at": "...", "age_seconds": 42,
 "datacenters": [
   {"name": "DC One", "vms": 20000, "added": 312, "children": [
     {"name": "Prod Cluster", "vms": 1200, "added": 40, "children": [
       {"name": "esx01.example", "vms": 60, "added": 2}
     ]}
   ]}
 ]}
```

Datacenter > cluster > host, sorted by name. A name is `""` where the
platform has no such level (a standalone ESXi host has cluster `""`;
Nutanix and Hyper-V have datacenter `""`). Same `refresh` as above.

**`?by=folder`** (round 5): datacenter > VM folder > sub-folder, the same
counts; each folder node carries `path` (`"Finance/Web"`), the value
`select.folder` of a batch takes (a folder takes its sub-folders too). A
VM counts in its folder and every folder above it; VMs in no folder are
under a node named `""` (path `""`). Platforms without VM folders
(Nutanix, Hyper-V, HCI) answer one `""` node per datacenter. The answer
says `"by": "host"` or `"by": "folder"`; any other `by` is `400`.

```json
{"connection": "vc-bkk", "by": "folder", "vms": 20000, "added": 312,
 "datacenters": [
   {"name": "DC One", "vms": 20000, "added": 312, "children": [
     {"name": "Finance", "path": "Finance", "vms": 900, "added": 12, "children": [
       {"name": "Web", "path": "Finance/Web", "vms": 300, "added": 4}
     ]}
   ]}
 ]}
```

---

## C1. GET /api/machines

One page of machines (jobs, and sources without a job yet), filtered,
sorted and counted by the manager.

| parameter | meaning |
|---|---|
| `q` | part of the name, source name, an IP address, connection, destination, VM ref or id (any case) |
| `group` | `problem`, `ready`, `to-start`, `moving`, `done` |
| `site`, `platform`, `connection`, `cluster`, `host`, `destination`, `pool`, `tenant`, `wave`, `rule`, `cause` | `rule` is the mapping rule that placed the machine, by its name (a default or "the wave's target" as the target's `rule` says it; empty when a person chose the place). `pool` and `tenant` are the SCP resource pool and tenant a machine goes into, by name (rows carry both; empty for a machine not going through SCP). Exact value; repeat the parameter for several (`site=a&site=b`); `""` (`cluster=`) matches rows without one |
| `queued` | `yes` (also `1`, `true`): only machines that wait their turn; `no`: only the others |
| `paused` | `yes`: only paused machines; `no`: only the others |
| `unseen` | `yes`: only machines that were cut over and started and whose system the platform has not seen start for more than 20 minutes (guest tools "not reported yet"); `no`: only the others. Also a facet; the row has `unseen: true`; `GET /api/summary` has `unseen_vms` |
| `test` | `yes`: only machines that have a test VM (a test start that was not ended); `no`: only the others. Also a facet. The row's `test` is the test's state; `GET /api/summary` has `test_vms`, their number |
| `plan` | where the planned cutover stands: `planned`, `waiting` (its time has come and it could not start yet), `missed` (it did not start). Also a facet, and `plan` in each row. Capability `machines.plan` |
| `sort` | `name` (default), `activity` (what needs someone first, then what runs now, ready, to start, finished last; the latest first in each: the console's default), `created`, `percent`, `size`, `status`, `last_pass`, or any filter name; `-` before it for descending |
| `page`, `page_size` | from 1; `page_size` 1–1000, default 100 |
| `facets` | `0`: leave the facets out (faster) |
| `ref` | `1`: each row also has `source_ref`, what the source platform calls the VM (`vm-42`, a VM id; absent for a machine read by an agent inside it). Left out otherwise: the console's lists do not need it. `hcimig ctl machines` asks for it, and its `--csv` has `source_ref` as its last column |

```json
{
  "total": 312, "all": 20000, "page": 1, "page_size": 100,
  "machines": [
    {"id": "a1b2c3d4e5", "kind": "job", "name": "web01-hci", "source": "web01", "source_id": "f00ba12345",
     "state": "failed", "status": "failed", "group": "problem", "turn": "you",
     "cause": "failed:copy.disk", "detail": "…",
     "site": "local", "platform": "vmware", "connection": "vc-bkk", "datacenter": "DC One",
     "cluster": "Prod Cluster", "host": "esx01", "folder": "Finance/Web",
     "destination": "hci-a", "wave": "", "os": "Ubuntu 22.04", "ips": ["10.0.0.7"], "disk_bytes": 107374182400,
     "percent": 0, "source_online": true, "created": "…", "cutover_plan": null, "retry_at": null, "last_pass": "…"}
  ],
  "facets": {
    "group": [{"value": "problem", "count": 312}, {"value": "done", "count": 9000}],
    "cluster": [{"value": "Prod Cluster", "count": 1200}],
    "cause": [{"value": "", "count": 19600}, {"value": "failed:copy.disk", "count": 280}]
  },
  "cause_text": {"failed:copy.disk": "Failed at copy.disk"},
  "cause_words": {"failed:copy.disk": {"key": "cause.failed", "args": {"step": "copy.disk"}}},
  "built_at": "…", "took_ms": 1.4
}
```

- `in_scp`: true for a machine that is cut over and handed over: its new
  VM is in its tenant (or its SCP group). The lists then read "In SCP".
- `into`: for a machine going into an SCP pool, the pool and the tenant
  in names (`"Pool-A · finance"`); its `destination` is then the HCI
  behind the pool. `q` searches it too.
- `kind`: `job`, or `source` (no job yet: `id` is the node id; `status`
  `setup`, or `src-offline-idle` in group `problem`).
- `status` is the console's (web/core.js `describeJob`): `create-vm`,
  `vm-starting`, `waiting-vm`, `ready`, `queued`, `scheduled-first`,
  `copying-first`, `copying`, `synced`, `cutting-over`, `failed`, `done`,
  `src-offline`, `rcv-offline`, `handover-failed` (round 5). `turn` and
  `group` follow from it: `done` → done; failed (not being retried) /
  source or new VM offline / `handover-failed` → problem (turn `you`); the
  manager's turn (copying, queued, planned cutover, retrying) → moving;
  `synced` → ready; otherwise to-start.
- **`handover-failed`** (round 5): cut over, but the hand-over to SCP
  failed, so the VM is not in its tenant and not started (job `state` is
  `done`, `scp.state` `failed`, `scp.pending` true). Group `problem`, turn
  `you`, `cause` `handover:<tenant name>` (text "Cut over, not yet in
  tenant X"), counted in `/api/summary` `groups.problem`, `turns.you`,
  `problems`, and in its wave's `problems` (the wave counts it under
  `cutting_over`, not `done`). `actions`: `["handover", "start-anyway"]`,
  both `/api/machines/act` actions (select with
  `cause=handover:<tenant>`). After a hand-over that works the row is
  `done`; after Start outside the tenant it is `done` with `note` "started without the
  hand-over to SCP: not yet in tenant X" and `actions: ["handover"]`.
- `origin_gone` (round 7): the source VM is no longer listed by its
  connection (the job's `origin.gone`); the row keeps its place. Absent
  when false.
- `short_cutover` (round 8): whether the source can say what was written
  between copies, so that the cutover stays short whatever the size of
  the disks. `{short, how, why, proven, reads}`: `short` yes/no; `how` the
  mechanism ("VMware changed-block tracking", "Hyper-V resilient change
  tracking", "Nutanix changed regions", "the kernel's block trace
  (managed agent)", "the disk I/O event trace of Windows (ETW, managed
  agent)", "the kernel's write counters of the hcimig image"); `why` one
  sentence in English, including what to do (a Hyper-V VM of
  configuration version 5.0: "this VM's configuration version is 5.0:
  every copy compares the whole disk; upgrade the configuration version
  ..."); `proven` false while the mechanism has not run on a real system
  of that kind; `reads` once a copy ended well, the forecast's `reads`
  (a source that could track but whose last copy left no usable record
  turns `short` false, and `why` says so). Absent when the source's kind
  is not known yet. Source rows (no job) carry it too.
- `cutover_forecast` (job, `GET /api/jobs/{id}`, `/api/state`) round 8:
  also `why`, `how` (as `short_cutover`), `last_copy_at` and
  `last_copy_age_s` (when the last good copy ended, and how long ago: what
  the source wrote since is what the cutover brings over).
- `cause_words` (round 7): each cause of the facets and of the page as a
  text key and its parameters, for the console to word in EN or TH
  (`cause_text` stays, in English, for the CLI). Keys:
  `cause.other-manager` {manager}, `cause.collector-offline` {collector},
  `cause.source-offline` {where}, `cause.source-offline.local`,
  `cause.receiver-offline` {destination}, `cause.connection-locked`
  {connection}, `cause.destination-blocked` {destination},
  `cause.destination-full` {destination}, `cause.handover` {tenant},
  `cause.handover.admin`, `cause.retrying` {step}, `cause.failed` {step},
  `cause.vm-claimed` {from} (round 10).
  `/api/summary` `problems[]` carry the same as `words`.
- `note` (round 5): a quiet remark on a row, not a problem.
- `actions` (round 5): the act actions that fix this row's problem.
- **Pipeline fields** (round 5; absent when empty, so older rows read the
  same):

| field | meaning |
|---|---|
| `interval_min` | minutes between scheduled copies (0: none) |
| `next_sync` | when the next scheduled copy starts (only with an interval) |
| `cutover_plan` | the planned cutover (already there) |
| `plan_wait` | why the planned cutover has not started yet (its time has come), e.g. "the source is offline". Empty when nothing holds it |
| `plan_missed` | `{at, why, when}`: a planned cutover that was not started (an hour after its time, or its wave's window ended). Cleared by a new plan, a cutover, or by cancelling the plan (`cutover-at` / `plan-cutover` with `off`: a person saw it; the log says so) |
| `step` | the latest step logged for the job, a `stepname.*` key (`copy.disk`, `cutover.final`, …); empty after a restart of the manager until the next step |
| `doing` | a slow call to the platform under way, in words ("creating the VM") |
| `phase` | of the copy under way: `hashing`, `syncing`, `finalizing` |
| `paused` | a person paused it |
| `queue_for`, `queue_pos`, `queue_len`, `queued_behind` | it waits its turn: for what (host, datastore, site, all copies, creation on a destination), its place (1 first) of how many, and the machine it waits for |

  `queued` and `paused` are also facets (values `yes` / `no`), so the
  counts for "waits its turn" and "paused" come with every page.
- **Facets**: for each filter, the count of each value among the rows that
  pass all the *other* filters (so a selected cluster still shows the
  counts of the other clusters). Sorted by count. `""` counts rows without a
  value.
- **Problem cause** (`cause`): a stable key, `kind:value`, for grouping:

| key | meaning |
|---|---|
| `other-manager:<id>` | another manager's snapshot is on the VM |
| `collector-offline:<name>` | the collector / Hyper-V host that reads it is offline |
| `source-offline:<site>` | the source itself is offline |
| `receiver-offline:<destination>` | the new VM does not report in |
| `vm-claimed:<address>` | another machine claimed to be the job's new VM (refused, audited as `node.refused`); the job's `claimed` {at, from, name, macs} says who |
| `connection-locked:<connection>` | that connection (source or destination) needs its sign-in |
| `destination-blocked:<destination>` | its check says VMs cannot be created there |
| `destination-full:<destination>` | waiting for room on it |
| `retrying:<step>` | failed at that step; the manager tries again by itself |
| `failed:<step>` | failed at that step (`unknown` when not known) |

  `cause_text` says each key of the page's facets in words.
- The rows are rebuilt when the state changes, at most once a second while
  copies run, at once after any change made through the API, and at least
  every 5 s. They are built in chunks of 1000 machines per hold of the
  manager's lock.

Measured (`TestScaleMachines`, Docker on the dev Mac, median of 30):

| | 5,000 jobs | 20,000 jobs |
|---|---|---|
| first page, all facets | 1.5 ms | 5.3 ms |
| `group=problem&sort=-created` | 0.9 ms | 2.8 ms |
| `q=…&cluster=…` | 0.3 ms | 1.2 ms |
| page 20 sorted by site, no facets | 1.8 ms | 8.1 ms |
| `/api/summary` | 0.2 ms | 1.1 ms |
| rows rebuilt after a change (whole request) | 8 ms | 51 ms |
| longest hold of the lock while rebuilding | 1.1 ms | 5.1 ms |

## C2. GET /api/summary

What Today shows, without the list.

```json
{
  "total": 20000,
  "groups": {"problem": 312, "ready": 4000, "to-start": 1200, "moving": 488, "done": 14000},
  "turns": {"you": 5500, "auto": 500, "done": 14000},
  "problems": [
    {"cause": "collector-offline:col-bkk", "text": "The collector or Hyper-V host col-bkk is offline", "count": 120,
     "sample": ["web01-hci", "web02-hci", "web03-hci", "web04-hci", "web05-hci"]}
  ],
  "connections_signin": {"count": 1, "names": ["vc-bkk"]},
  "capacity": [
    {"destination": "hci-a", "waiting": 40, "fits": 12, "note": "…", "checked": "…"}
  ],
  "waves": [],
  "version": "2026.12.03.0854",
  "built_at": "…", "took_ms": 1.1
}
```

- `problems`: every cause with its count, most first; up to 5 names each.
  A cause is given also for machines not in group `problem` (for example
  `connection-locked` on one that waits to start).
- `connections_signin`: connections whose password is not in memory (after
  a restart until someone signs in again; Hyper-V needs none).
- `capacity`: destinations whose last capacity check fits fewer new VMs
  than are waiting to be created there.
- `plans` (capability `machines.plan`): `{"planned": n, "waiting": n,
  "missed": n}`: planned cutovers still to come, past their time and
  waiting, and not started. The machines: `GET /api/machines?plan=missed`.
- `waves`: the next cutover window of each wave (empty until waves exist,
  see F).
- `app_groups_held` (capability `app-groups`): the application groups
  whose cutover is held and waits for a person (see F.1); empty otherwise.
- `record_missed` (round 9): per kind of source (`vmware`, `hyperv`,
  `nutanix`, `scp`, `linux`, `windows`, `image`), `{machines, blocks}`:
  machines whose change record was caught wrong and is not repaired yet
  (no copy has ended well since; finished machines are not counted), and
  the blocks it missed (see "Trust in a source's record of what
  changed"). `{}` when none. Repaired ones stay in each job's
  `record_wrong` and in the diagnostics bundle.

## Trust in a source's record of what changed (round 9)

Copies after the first read only what the source's record says was
written. A record not yet proven on real systems is *checked* by default.
The mechanisms and their status are listed in `GET /api/options`
`change_record.<kind>.mechs`. Today the proven ones are VMware's
unchanged-disk check (content id) on a stopped VM, VMware CBT on a running
VM and the write counters of a machine started from the hcimig image.
Hyper-V RCT, Nutanix changed regions, SCP's change tracking, Windows ETW
and the Linux block trace are not proven.

Round 10: on a source read while it runs (the Linux and Windows agents), a
check block that differs outside the record may have been written by the
guest after the pass's cut. It is sent, listed in the disk's
`check_pending` (byte offsets) and in the memo, and the next pass decides:
the record of what was written since that cut must name it, otherwise the
record is wrong (`report_wrong`) and that pass compares everything before
anything is trusted. A final pass, or a source read from a snapshot,
decides at once as before.

| mode | what copies do | before a cutover |
|---|---|---|
| `off` | compare everything (no record) | nothing more |
| `checked` | use the record, plus a random sample outside it (fresh places each pass; 0.1 % of the disk's blocks, 256 to 8192, at most about a minute of reading) | a compare-everything copy, the source running |
| `trusted` | use the record (fixed check blocks only) | nothing more |

- **Settings**: `GET /api/options` `change_record` is
  `{kind: {mode, default, set, mechs: [{id, name, proven, note}]}}`. Change
  it with `POST /api/options {"change_record": {"hyperv": "trusted"}}`,
  where the value is one of `off`, `checked`, `trusted` or `default`. An
  unknown kind or mode returns 400.
- **Per job**: the action `change-record` (job action, or
  `POST /api/machines/act`) with arg `off`, `checked`, `trusted` or
  `default`, stored as `params.change_record`. Refused once the cutover
  has started.
- **Cut over**: with `checked`, a cutover chosen now first runs a
  compare-everything copy while the source keeps running (pass
  `audit: true`). The final copy follows by itself. It is skipped when such
  a copy ended less than 3 h ago, or when the forecast already says
  `reads: "all"`.
- **Planned cutover**: the compare starts by itself so that it ends 15 min
  before the planned time, with half again its expected time to spare.
  Compares on one platform host are stacked one after the other.
- **Caught wrong**: a sampled block or the compare finds a difference the
  record did not report. The copy repairs it. The job gets `record_wrong`
  `{at, pass, kind, mech, how, mode, audit, repaired (a copy has ended
  well since: nothing is left to do, show it as a fact, not a warning),
  missed, platform, agent, version, disks: [{disk, size, missed, missed_at (byte offsets, first
  16), areas (-1: it said nothing changed), sampled}]}`, and every later
  copy compares everything. Step `source.record-missed` (error) says
  "the change record of <how> missed N block(s) (found by …): repaired;
  short cutovers are off for this machine". If it was the compare before a
  cutover, the final copy is not started: step `cutover.compare-first`
  fails with "the cutover was NOT started …". The diagnostics bundle
  carries `records.json` with every `record_wrong` and the modes.
- **Pass fields**: `audit` (it compared everything and counted what the
  record missed) and `record_missed`.
- **Disk stats** of a pass result: `sampled`, `audited`, `record_missed`,
  `missed_at`, `record_areas`.

### GET /api/jobs/{id}/cutover-check

What a cutover chosen now would do, for the Cut over dialog. Nothing is
started.

```json
{"job": "j1", "can": true, "not_now": "",
 "steps": ["compare", "final"],
 "forecast": {"…": "as cutover_forecast"},
 "short_cutover": {"…": "as the row's"},
 "record": {"mode": "checked", "from": "default", "proven": false, "kind": "hyperv", "note": "…"},
 "record_wrong": null,
 "scp_asked": true, "scp": ""}
```

`scp_asked` is there for a machine that goes into an SCP pool: the
manager looked at SCP's side as the start of a cutover does (tenant
linked to the pool, group, networks, quota left for this machine). `scp`
is why SCP would refuse it now, in its or the manager's words; empty
means it would take it, as far as the manager's copy of SCP tells. A
refusal also sets `can` false and `not_now` to "SCP would not take the
new VM: …".

`steps` lists, in order, `compare` (compare everything, source running),
`catch-up` (copy what was written since the last copy, source running)
and `final` (source paused). `not_now` says why a cutover cannot be
chosen now.

`roles` (always there, `[]` for most machines) and `role_hold` say what
the machine is used for and whether a domain controller's cutover would
be refused as it is set up: "What a machine is used for", at the end of
this document.

### What the console shows

- **Machine row / page**: `short_cutover.short`, `how` and `why` as before
  (with `checked`, `why` ends with "Not yet proven on real systems, so it
  is checked: …"). `short_cutover.record` is `checked`, `trusted` or
  `off`. When `short_cutover.missed` > 0, show a warning: "The change
  record of <how> missed <missed> blocks: repaired; short cutovers are off
  for this machine." The details come from the job's `record_wrong`.
- **Cut over dialog**: read `GET /api/jobs/{id}/cutover-check`. When
  `forecast.compare_first` is set, show `forecast.why`:
  "this source's change record is not yet proven on real systems: hcimig
  compares the whole disk first, about N min, the machine keeps running;
  the cutover itself then takes about M min". N is `compare_seconds` and M
  is `seconds`. Then show `seconds` as the outage. When `record_wrong` is
  set, show the warning above.
- **Planned cutover**: `forecast.compare_at` gives the start of the
  compare: "A compare of the whole disk starts at <compare_at>, the machine
  keeps running."
- **Wave "plan the cutover for all"**: the answer carries
  `compares {count, from, late: [ids], unknown: [ids]}`.
  - `late`: their compare cannot end before the window. It starts at once
    and runs until done, and the cutover then compares again when the
    compare did not finish.
  - `unknown`: no copy that read everything yet, so an hour is assumed.
- **Today**: `record_missed` per kind. Example: "Hyper-V: the change
  record missed blocks on 2 machines".
- **Settings**: `change_record` per kind, with each mechanism's `proven`
  and `note`.

New forecast fields: `record`, `record_proven`, `compare_first`,
`compare_seconds`, `compare_at`. New `short_cutover` fields: `record`,
`record_from`, `missed`. Step labels: `source.record-audit`,
`source.record-missed`, `cutover.compare-first`.

---

## D1. POST /api/jobs/batch: add many VMs of a connection

```json
{
  "key": "wave1-cluster-a",
  "connection": "vc-bkk",
  "select": {"cluster": "Prod Cluster", "host": "", "folder": "Finance", "q": "", "datacenter": "", "power": ""},
  "setup": {"destination": "hci-a", "interval_min": 60, "source_after": "", "auto_start": true,
            "freeze": true, "start_destination": true, "path": "auto", "limit_mbps": 0, "keep_mac": false, "params": {}},
  "wave": ""
}
```

- What to add: `refs` (`["vm-42", "vm-43"]`), `select` (the filters of
  `/api/connections/<name>/vms`), `selects` (several such scopes:
  `[{"cluster": "A"}, {"cluster": "B"}, {"host": "esx07"}, {"folder": "Finance"}]`),
  or any of them together (round 5; before, `refs` and `select` excluded
  each other). The batch takes the union, each VM once, in the order of
  the list. At most 500 scopes; an empty scope (`{}`) is refused (it would
  take every VM). All scopes are of the one `connection`.
- `setup`: the fields of `POST /api/jobs` for every job. Without
  `setup.destination` the rule of [Creating a job](#creating-a-job-the-destination-when-none-is-given)
  applies (several destinations: 400 with their names).
  `use_mapping: true` (no destination or target in `setup`): the mapping
  rules decide per VM (E); a VM no rule takes is `refused` with the
  reason. With rules stored, a setup without destination and target does
  the same. `setup.target`: one target for every VM (E, H).
- `wave`: a wave that exists (F); every VM joins it.
- `key` (optional): the same key again answers `200` with the batch it
  started; nothing is started twice. Without a key, a VM already added is
  `skipped` (never a second job).

Answer `202` with the batch; follow it with `GET /api/jobs/batch/{id}`:

```json
{"id": "7f3a9c01b2", "key": "wave1-cluster-a", "connection": "vc-bkk", "created": "…", "finished": null,
 "state": "running", "total": 500, "added": 312, "skipped": 4, "refused": 2,
 "progress": "312 of 500 added (4 already there, 2 refused)", "parallel": 12,
 "items": [
   {"ref": "vm-42", "name": "web01", "state": "added", "job": "a1b2c3d4e5", "node": "f00ba12345"},
   {"ref": "vm-43", "name": "web02", "state": "refused", "reason": "its reader did not report in within 10m0s"},
   {"ref": "vm-44", "name": "web03", "state": "enrolling"}
 ]}
```

- Item `state`: `waiting`, `attaching` (its reader is being started),
  `enrolling` (waiting for it to report in), `added`, `skipped`, `refused`
  (with `reason`). Batch `state`: `running`, `done`, `cancelled`.
- Readers are started a few at a time: 4 at first, one more each time a
  reader reports in within a minute, half as many when one fails or takes
  over 3 minutes; never more than the setting `batch_parallel_max`
  (`POST /api/options`, default 32, 0 = default). `parallel` is the number now.
- `?rows=1` (round 7) on the answer of `POST /api/jobs/batch` and on
  `GET /api/jobs/batch/{id}`: the batch plus `job_ids` (the jobs it
  added so far) and `rows`, their machine rows in the shape of C1
  (without the ones the account may not see). A page adds these to its
  lists instead of fetching the state again; ask once more when `state`
  is no longer `running`. About 600 bytes a row.
- `GET /api/jobs/batch`: every batch, newest first, without items.
  `POST /api/jobs/batch/{id}/cancel`: the VMs not added yet are refused
  ("the batch was cancelled"); readers already started keep running and
  show as sources without a job.
- Batches live in the manager's memory (the 50 newest finished ones are
  kept). After a restart a running batch is gone; sending it again adds only
  what is missing.

## D2. POST /api/machines/act: one action on many machines

```json
{"action": "pause", "filter": {"cluster": ["Prod Cluster"], "group": ["to-start"]}, "expect": 120}
{"action": "plan-cutover", "ids": ["a1b2c3d4e5", "b2c3d4e5f6"], "arg": "2026-12-06T22:00:00+07:00"}
```

| action | arg | what it does on each machine |
|---|---|---|
| `start` | – | a machine whose new VM hcimig creates: created in its line, then the first copy (as Save and start); otherwise a copy now (or in its turn) |
| `plan-cutover` | RFC 3339 time, or `off` | as `POST /api/jobs/<id>/cutover-at` |
| `source-after` | `keep`, `disconnect`, `shutdown`, `""` | as `POST /api/jobs/<id>/source-after` |
| `pause` | – | stops a copy under way or waiting for its turn; nothing starts by itself (schedule, creation, retry, planned cutover) until resumed |
| `resume` | – | ends a pause (so does any start, copy or cutover a person orders) |
| `remove` | – | as `POST /api/jobs/<id>/delete` |

- Either `ids` or `filter` (the parameters of `/api/machines`, each a list).
  With a filter, `expect` is required: the number of machines the caller
  saw it match. If it matches another number now, `409` and nothing is done.
- Answer (always 200 once the request is valid):

```json
{"action": "pause", "matched": 120,
 "done": [{"id": "a1b2c3d4e5", "name": "web01-hci"}],
 "refused": [{"id": "b2c3d4e5f6", "name": "db01-hci", "reason": "the cutover has started or is over"},
             {"id": "zzz", "name": "", "reason": "no such machine"}]}
```

- Sources without a job are refused ("this source has no migration set up
  yet"). Every machine acted on is in the audit record
  (`machines.<action>`).
- A paused job has `paused: true`, status `paused` in `/api/machines`
  (group `to-start`). `pause` and `resume` and `start` also work as
  `POST /api/jobs/{id}/pause|resume|start`.

### Slow actions run as an operation: `handover` (round 5)

`handover` (SCP: hand over again) takes seconds per machine, so it is
answered at once with **`202`** and an operation; the machines are handed
over a few at a time in the background. The answer has the fields of the
200 answer (`action`, `matched`, `done`, `refused`) and more:

```json
{"id": "5d1e0c9a7b", "action": "handover", "account": "", "state": "running", "created": "…", "finished": null,
 "matched": 1000, "parallel": 2, "running": [{"id": "a1b2c3d4e5", "name": "web01-hci"}], "waiting": 997,
 "done": [], "refused": [{"id": "zzz", "name": "", "reason": "no such machine"}],
 "progress": "0 of 1000 done, 1 refused, 2 under way (2 at once)"}
```

`GET /api/machines/act/{id}` answers the same shape until `state` is
`done` (then `finished` is set and `running` is empty). The last 50
operations are kept (in memory: a restart forgets them; the audit keeps
each machine's result, `machines.handover` with `operation`, and the start,
`machines.handover.start`). A named account sees its own operations only.

How many at once adapts: it starts at 2, one more after each hand-over
that took under 10 s, half as many after one that failed or took over
60 s, never above the setting `handover_parallel_max` (default 8, at most
100; `POST /api/options` `{"handover_parallel_max": 16}`). Every other action still answers `200` when
it is done.

## D3. Smaller calls the CLI uses instead of /api/state

- `GET /api/jobs/{id}`: one job, whole (log, passes), as in `/api/state`.
- `POST /api/jobs/{id}/{action}` (`delete`, `start`, ...) on a job that no longer exists answers **404** `no such job`
  (400 before 2026-12-04): a console that still shows it takes a `delete` as done and drops it.
- `POST /api/jobs/{id}/rename?arg=<name>`: the new VM's name, until the new VM is made (then rename it on
  the platform). At most 80 characters, no `/`, `\\` or control characters. The system inside keeps its own
  computer name.
- `GET /api/nodes[?kind=agent|receiver|collector|hyperv-host]`:
  `{"nodes": [{"id", "kind", "name", "online", "remote", "version", "last_seen", "job_id", "via", "connection", "vm_ref", "platform", "os", "disk_mb", "origin"}]}`.
- `GET /api/nodes/{id}`: one node whole, as in `/api/state` (its `machine`:
  system, size, disks, network cards; `online`; `uninstall_command`), never
  its secret. The console's set-up page reads it, because the list above
  leaves the machine out. Admin only, like the list.

CLI: `hcimig ctl machines [filters] [--csv] [-o FILE]`,
`hcimig ctl act <action> [--ids … | --from FILE.csv | filters] [--arg …] --yes`,
`hcimig ctl batch <connection> [--refs … | --from FILE.csv | --cluster … --host … --folder … --q …] [create's flags] [--auto-start] [--key K]`.
`wait`, `job`, `jobs`, `sources`, `vms`, `create`, `bind`, `stop` and every
`<job>` lookup no longer fetch `/api/state`.

---

## E. Mapping rules: where each machine goes

### The target

A target says where a machine goes. The same shape is used by rules, by
site defaults, by `POST /api/jobs` (`target`), by a batch
(`setup.target`) and in each job (`job.target`):

```json
{"destination": "hci-a", "datastore": "ssd-pool",
 "pool": "", "tenant": "", "group": "", "create_group": false, "storage_class": "", "scp": "",
 "networks": {"VM Network": "Edge-1/vlan20", "*": "Edge-1"}}
```

- `destination`: a configured destination. Empty: as in "Creating a job"
  above; with an SCP `pool`, the destination on the HCI connection linked
  to that pool (H).
- `datastore`: the HCI datastore the new VM is made on. Empty: the
  destination's (which stays the fallback).
- `networks`: per **source network** (the name the source platform gives
  the card's network) where the card goes; `"*"` for every other card.
  Without `pool`: an HCI network (`"Switch"` or `"Switch/port group"`) the
  new VM is made with; cards with no entry get the destination's network.
  With `pool`: an SCP network `ref` from the pickers (H), applied at the
  cutover; the HCI destination's own network stays the copy-time network,
  and cards with no entry stay where they are.
- `pool`, `tenant`, `group`, `create_group`, `storage_class`, `scp`: the SCP
  route, see H. Empty `pool` = not through SCP.

`job.target` is the resolved form. It also has:

```json
{"rule": "rule finance (1 of 5)",
 "cards": [{"source_network": "VM Network", "network": "vpc:sub-1", "ip": "192.168.77.50", "label": "one-vpc / one-subnet (192.168.77.0/24)"}],
 "pool_name": "Pool-A", "tenant_name": "tenant-one", "group_name": "finance"}
```

`cards`: one entry per network card of the new VM, in order.
`POST /api/jobs` may give `target.cards` instead of `target.networks`
(per card, with an optional fixed `ip` for a VPC subnet); `networks` is
turned into `cards` from the source's cards.

### GET /api/mappings, PUT /api/mappings

```json
{"version": 4,
 "rules": [
   {"name": "finance", "note": "",
    "match": {"site": "", "connection": "vc-bkk", "cluster": "Prod", "host": "", "folder": "Finance",
              "network": "", "name": "fin-*"},
    "target": {"destination": "hci-a", "networks": {"*": "Edge-1/vlan30"}}}
 ],
 "defaults": {"bkk": {"destination": "hci-a"}, "*": {"destination": "hci-b"}}}
```

- `PUT` replaces all of it (rules in order, defaults per site) and answers
  the stored form with the next `version`. Send the `version` you read:
  another one answers `409` and nothing changes. Audited as `mappings.set`.
  A target that names a destination, connection or pool that does not
  exist is refused (`400`, the rule named).
- `match`: every field given must match; an empty one matches anything.
  `site`, `connection`, `cluster`, `host`: equal, case ignored. `folder`:
  that folder or one below it (`Finance` matches `Finance/Payroll`).
  `network`: one of the source's networks. `name`: the source VM's name, a
  pattern with `*` and `?`, case ignored.
  `tag`: one of the origin's `tags` matches. `"environment=production"`
  compares category and name; a value without `=` (`"production"`) is a
  tag's name in any category. `attribute`: one of the origin's
  `attributes` matches. `"owner=finance*"` compares name and value; a
  value without `=` (`"owner"`) means the VM has that attribute, whatever
  its value. `*` and `?` in either part (`*` also passes a `/`), case
  ignored, spaces around `=` ignored. An origin without tags or
  attributes matches no such rule. `"env="` (an empty side) is refused
  with `400`.
- Rule `name` is required and unique; a rule's target must say something
  (destination, datastore, pool or networks).
- Order: the first rule that matches wins; else the default of the
  machine's site; else `defaults["*"]`; else "Creating a job" above. The
  resolved target says in `rule` what chose it: `"rule finance (1 of 5)"`,
  `"default for site bkk"`, `"default for every site"`,
  `"the only destination"`, `"given"` (the request named it).
- Rules are applied when a job is created with neither `destination` nor
  `target` (`POST /api/jobs`; a batch with `use_mapping: true`, which now
  works, or with no destination in `setup`). What a request names always
  wins.
- **SCP targets in rules and defaults: one form** (round 5). The stored
  form holds SCP's **ids**: `pool` (the pool id), `tenant` (the project
  id), `group` (the group id), and each `networks` value as a network
  `ref` (`vpc:<subnet id>` / `classic:<switch id>` / `edge:<port group id>`). On `PUT` each may be
  given by id or by name (any case; a network also by its label,
  `vpc/subnet` or `edge/port group` name); the answer echoes the names as `pool_name`,
  `tenant_name`, `group_name` and `network_names` (same keys as
  `networks`). Sending the answer back unchanged is accepted. A name SCP
  does not know is `400` naming the rule and, for a network, the tenant's
  networks. A group not found with `create_group: true` is kept by name
  (made at the cutover). When SCP cannot be read at that moment, the rule
  is stored as written and resolved when used (as before).
- **`scp`** of an SCP target: filled in when there is one SCP connection;
  **required** once there are several: `400` "rule fin: there are 2 SCP
  connections (scp-a, scp-b): say which one this rule uses (scp)". A rule
  stored while there was one SCP connection keeps its `scp`, so adding a
  second SCP later does not change where it goes.

### POST /api/mappings/resolve: dry run

Input: what a batch takes (`connection` + `refs`, `select` and / or
`selects`, each VM once), or
`{"nodes": [ids]}` (enrolled sources). Optional `"mappings": {...}`
resolves against rules not stored yet (the editor's preview). Read-only.

```json
{"items": [
   {"ref": "vm-42", "name": "fin-db01", "node": "",
    "origin": {"site": "bkk", "connection": "vc-bkk", "cluster": "Prod", "folder": "Finance", "networks": ["VM Network"]},
    "rule": "rule finance (1 of 5)", "target": {"destination": "hci-a", "...": "resolved target"},
    "need": {"cpus": 4, "memory_mb": 16384, "disk_mb": 204800},
    "problems": []},
   {"ref": "vm-43", "name": "x", "rule": "", "target": null,
    "problems": ["no rule matches and there are 2 destinations (hci-a, hci-b): say which one this machine goes to"]}],
 "totals": [
   {"destination": "hci-a", "pool": "", "tenant": "", "machines": 12, "cpus": 48, "memory_mb": 196608, "disk_mb": 2457600,
    "capacity": {"known": true, "checked": "…", "memory_free_mb": 524288, "disk_free_mb": 9000000, "fits": true, "note": ""},
    "quota": null},
   {"destination": "hci-a", "pool": "az-1", "tenant": "proj…", "tenant_name": "tenant-one", "machines": 3, "cpus": 6,
    "memory_mb": 12288, "disk_mb": 184320, "capacity": {"known": false},
    "quota": {"fits": false, "text": "tenant tenant-one has 1 cores left in pool Pool-A: needs 6 (3 machines here, 0 jobs waiting)"}}],
 "unmatched": 1}
```

- `networks` (round 5): one entry per network card of the machine,
  `{"card": 1, "source_network": "VM Network", "network": "LAN-A", "label": "", "mapped": true}`.
  `network` is the destination network the card resolved to (for an SCP
  pool its id or VPC subnet ref, with `label` its name and kind);
  `mapped: false` with `"text": "not mapped"` when no rule, default or
  given target says where that source network goes. `unmapped_cards`
  counts those per item. Given also when the target as a whole could not
  be resolved (then from the rule's network map, names as written in the
  rule), so a batch can show a per-card picker only for the cards that
  need one and send them back as `setup.target.cards` or per job with
  `PUT /api/jobs/{id}/target`. A card of a plain HCI destination that is
  not mapped stays on the destination's default network.
- `capacity`: the destination's last known figures (memory of its healthy
  nodes and the datastore's free space, minus what is already planned
  there); `known: false` when not read yet. `fits` compares this group's
  total.
- `quota` (an SCP pool with a tenant): the tenant's quota left in the pool
  against this group plus every job of that tenant and pool not yet handed
  over. An item's `problems` hold the checks of H (tenant not linked to the
  pool, no such network or group).

---

## H. SCP as a destination (the admin route)

The new VM is made and copied on the HCI cluster of an SCP resource pool,
as with any HCI destination. At the cutover, after it was switched to its
own disk and before it is started, SCP is asked to find it, to hand it to
the tenant (when there is one) and to put it into its group and onto its
networks.

### The SCP route: a pool with no HCI sign-in

A pool can also be used through SCP alone: an **SCP destination** (driver
`scp`, parameters `connection`, `pool`, `network`, `storage`, `group`)
makes, copies, switches and starts the VM with SCP's API, under the admin
project (docs/changes.md 4.1a); the hand-over below is the same. A pool's
`route` is `hci` when its HCI route is ready (the default when both are) and
`scp` when only an SCP destination makes it ready; `scp_destinations`
lists them. A pool that is not ready says in its `text` that an SCP
destination would do.

`GET /api/connections/{scp}/scp/pools/{az}/route` reads from SCP what the
destination can be given:

```json
{"pool": "az-1", "pool_name": "Pool-A",
 "datastores": [{"id": "ds…", "name": "VirtualDatastore1", "free_mb": 7340032}],
 "networks": [{"id": "dvs…", "name": "migration-copy"}],
 "groups": [{"id": "grp…", "name": "hcimig"}], "destinations": []}
```

Networks and groups are the admin project's in that pool. `POST` the same
path with `{"network": id or name, "storage": "", "group": "", "name": ""}`
saves the destination (`network` is required: the new VMs reach the
manager from it while they copy; `storage` empty is *automatic*: the
virtual datastore (aSAN, SCP type `vs`) with most room, never another kind;
an iSCSI, FC, NFS, VMFS or local datastore is used only when named; `name`
defaults to `scp-<pool>`). Each datastore in the GET carries `type` and
`virtual`. Answers `{"ok": true, "name": "scp-pool-a"}`
or 400 with SCP's or the manager's reason. A VMware pool is refused.

Made by itself (2026-12-11): for an SCP connection added by an admin
from this release on, the first `GET /api/connections/{scp}/scp` after
the add (it waits for the step) and every one with `?refresh=1` save the
SCP destination of each pool that is not ready (`needs-sign-in`, `locked`,
`needs-destination`), has none, and where the admin project has exactly
one network to copy on: as the POST above with only that network, with
`"auto": "1"` among its `params`. The same answer then lists the pool
`ready` with `route: scp`. Not done while the manager has exactly one
real destination (a job without a destination goes there; see "Creating
a job"), when `scp-<pool>` names another destination, or for a pool whose
SCP destination a person removed: such a pool carries
`"route_removed": true` in the pool list. A POST of the route (Change
settings) saves without the mark. No new call to SCP beyond one route
read per such pool.

Capability `scp.route-policy-image` (2026-12-05) adds two optional
choices. A datastore in the GET carries `policies`: `[{"id": "0282ee1e",
"name": "3_replica", "replica": "rep3", "default": true}]`, the storage
policies SCP lists for it (none on an SCP older than 6.9.0, and none for
external datastores); the GET also has `images` (`[{"id", "name"}]`: the
ISO images SCP has for the pool that no manager uploaded) and `image_now`
(the name the manager's own boot image has in SCP). The POST takes
`storage_policy` (a policy's id or name; only together with `storage`,
because a policy belongs to its datastore) and `image` (an ISO image's id
or name: the new VMs boot from it and the manager uploads nothing). Both
are saved by id with `storage_policy_name` and `image_name` beside them;
left out, they are cleared: SCP's default policy, the manager's own image.
The list of policies was read on SCP 6.12.0, and a test VM was made
there with `storage_policy_id` (a policy that is not the default,
2026-12-05). A named image whose file is not at the path of an uploaded
image goes into the VM's CD drive by id (`vm.no_tools`).

A job's `vm.no_tools` (capability `machines.no-tools`) is true when the
platform's tools image is not in the new VM and the driver cannot put it
there: a VM made through SCP whose boot image went in by id, or one
restarted from a newer boot image.

### Adding an SCP connection

`POST /api/connections`:

```json
{"kind": "scp", "name": "scp-demo", "url": "https://scp.example",
 "access_key": "…", "secret_key": "…", "thumbprint": ""}
```

or `"user"` and `"password"` instead of the keys. Answer as for other
kinds: `{"name", "about": "Sangfor SCP 6.12.0 …", "checking": true}`.

- The secret key or password is kept and locked like every other sign-in
  (memory; the data disk only with "keep sign-ins"; `unlocked` in the
  connection list). Unlock with the same call. The access key is the
  connection's `user`, shown everywhere as its first 4 characters and
  `…` (`"0123…"`). Both are registered as secrets: never in logs,
  state dumps or bundles. The connection's `auth` is `"keys"` or
  `"password"`.
- `thumbprint` empty: the certificate seen at this first sign-in is pinned
  (stored as the connection's `thumbprint`); every later call must see the
  same one.
- `GET /api/connections/{scp}/vms` answers `400`: an SCP connection is
  where VMs go.

### GET /api/connections/{scp}/scp[?refresh=1]

Pools, their clusters and whether hcimig can migrate into them. Read from
SCP at most every 10 minutes (`refresh=1`: now). Tenants are counted here,
not listed.

```json
{"connection": "scp-demo", "version": "6.12.0", "at": "…", "age_s": 42, "took_ms": 812, "error": "",
 "tenants": 89,
 "pools": [
   {"id": "az-1", "name": "Pool-A", "type": "hci", "status": "normal", "version": "6.12.0",
    "target": true, "state": "ready",
    "text": "VMs are made on HCI 192.0.2.11 (connection hci-a-conn, destination hci-a) and handed over at the cutover",
    "cluster": {"id": "cl-1", "name": "Pool-A", "ip": "192.0.2.11", "cpu_total_mhz": 0, "cpu_used_mhz": 0,
                "memory_total_mb": 0, "memory_used_mb": 0, "storage_total_mb": 0, "storage_used_mb": 0},
    "hci": {"connection": "hci-a-conn", "address": "192.0.2.11", "linked_by": "address", "unlocked": true,
            "destinations": ["hci-a"]},
    "tenants": 81},
   {"id": "az-2", "name": "Pool-B", "type": "hci", "target": false, "state": "needs-sign-in",
    "text": "sign in to HCI 192.0.2.25 to migrate into this pool", "hci": {"address": "192.0.2.25"}},
   {"id": "az-3", "name": "vCenter", "type": "vmware", "target": false, "state": "not-a-target",
    "text": "a VMware pool: not a target"}]}
```

- `state`: `ready`; `needs-sign-in` (no HCI connection to that address);
  `locked` (the HCI connection exists but its password is not in memory);
  `needs-destination` (signed in, but no destination uses that HCI
  connection: add one, it gives the datastore and the copy-time network);
  `not-a-target` (VMware pool). Only `ready` pools are offered.
- `hci.linked_by`: `address` (an HCI connection whose address is the
  cluster's `ip`) or `override`.

### PUT /api/connections/{scp}/scp/pools/{az}

`{"hci_connection": "hci-a-conn"}` links the pool to an HCI connection by hand
(SCP knows the cluster by another address); `""` takes the link back.
Audited as `scp.link`.

### GET /api/connections/{scp}/scp/tenants?q=&pool=&offset=0&limit=50

The tenant picker, searched in the cached list (name or id contains `q`,
case ignored; `pool`: only tenants linked to that pool; `limit` at most 500).
`{"total": 81, "items": [{"id": "proj…", "name": "tenant-one", "enabled": true, "pools": ["az-1", "az-2"]}]}`.
Filtered and paged on the manager from the cached list: a page view never
reads SCP's tenants again.

Round 5: a row also carries the tenant's quota left per pool when the
manager has read it in the last 10 minutes (any `place`, check or dry run
of that tenant reads it), so a picker needs no call per tenant:

```json
{"id": "proj…", "name": "tenant-one", "enabled": true, "pools": ["az-1"],
 "quota_at": "…",
 "quota": [{"pool": "az-1", "pool_name": "Pool-A", "cores_left": 12, "memory_mb_left": 49152,
            "storage": [{"storage_class": "tag-1", "name": "Gold", "mb_left": 2048000}]}]}
```

`-1` is no limit. With `pool=` only that pool's entry is given. No
`quota` field: not read yet (open the tenant's `place` to read it); the
list never reads quotas from SCP by itself (2,000 tenants would be 2,000
calls).
"No tenant" is not in the list: it is the empty `tenant` (the VM stays
under SCP's admin project, on its classic network unless cards are given).

### GET /api/connections/{scp}/scp/place?pool={az}&tenant={id, or empty}[&refresh=1]

Everything the pickers need for one tenant in one pool, read on demand,
kept 10 minutes per tenant and pool:

```json
{"pool": "az-1", "pool_name": "Pool-A", "tenant": "proj…", "tenant_name": "tenant-one", "linked": true, "error": "",
 "at": "…", "age_s": 3,
 "groups": [{"id": "grp-1", "name": "Default group"}],
 "networks": [{"ref": "vpc:sub-1", "kind": "vpc", "label": "one-vpc / one-subnet (192.168.77.0/24)",
               "vpc": "one-vpc", "subnet": "one-subnet", "cidr": "192.168.77.0/24", "gateway": "192.168.77.1", "dhcp": true},
              {"ref": "classic:dvs-one", "kind": "classic", "label": "one-switch (classic)", "switch": "one-switch"},
              {"ref": "edge:pg-40", "kind": "edge", "label": "Edge1 / VLAN40 (edge, VLAN 40)", "switch": "Edge1", "port_group": "VLAN40", "vlan": "40"}],
 "no_network_text": "",
 "quota": {"cores": {"limit": 4, "in_use": 3, "left": 1, "waiting": 2},
           "memory_mb": {"limit": 8192, "in_use": 2048, "left": 6144, "waiting": 4096},
           "storage": [{"tag": "1111…", "name": "Fast storage", "limit": 102400, "in_use": 0, "left": 102400, "waiting": 61440}]},
 "waiting_jobs": 1}
```

- `left` = limit − in use; `-1` = unlimited. `waiting`: what jobs of this
  tenant and pool not yet handed over will take. Show `left − waiting`
  next to the choice.
- No tenant: `quota` is null (no quota applies).
- `linked: false`: the tenant is not linked to the pool (`error` says so).
  `no_network_text`: the tenant has no network in the pool (SCP's own
  sentence); hcimig never creates networks.

### The target of a job

`POST /api/jobs` (`target`), a batch (`setup.target`), a rule's target:

```json
{"target": {"scp": "scp-demo", "pool": "az-1", "tenant": "tenant-one", "group": "finance", "create_group": true,
            "cards": [{"network": "vpc:sub-1", "ip": "192.168.77.50"}]}}
```

> **`start_destination` defaults to `false` in `POST /api/jobs`.** The
> console and the CLI ask for the start (and send `true` when chosen); a
> hand-written request that leaves it out gets a new VM that is **left
> off** after the cutover, so `scp.verify` does not run then. This default
> is kept on purpose: starting the new VM while the source is kept
> (`source_after: keep`) would put two machines on the network with one
> address. Start it later with `POST /api/jobs/{id}/start-vm`: for a job
> handed to SCP that also asks SCP whether the VM runs and records it
> (`job.scp.verified`, `job.scp.verify`).

- `pool` (az id) is required for SCP. `tenant`: id or name; empty = no
  tenant (nothing is handed over). `group`: id or name; empty = keep the
  default group. `create_group`: make the group when it does not exist.
  `cards`/`networks`: a network `ref`, id or label; `ip` only for a VPC
  subnet. `scp`: only needed with several SCP connections.
- `destination` may be left out: the destination on the pool's HCI
  connection (several: `400` naming them).
- `storage_class` (storage tag id or its name): taken from the tenant's
  quota when it has exactly one storage class in the pool; with several it
  must be given, and the refusal lists them with what is left:
  `"tenant tenant-one has quota for 2 storage classes in pool Pool-A: say which one the disks go on (storage_class): Bulk storage (2222…, unlimited); Fast storage (1111…, 204800 MB left)"`.
  Recorded in the job after the hand-over from SCP's record of the disks.

### Checks before anything is copied

At `POST /api/jobs`, per item of a batch, in `resolve`, and again when a
cutover starts (figures at most 10 minutes old): the pool is ready; the
tenant is linked to the pool; the group exists (with `create_group` it is
made at the job's creation); every card's network is one of the tenant's
in that pool; the tenant's quota in the pool holds this machine's cores,
memory and disks **together with every other job of that tenant and pool
not yet handed over** (which covers the batch and the wave). A refusal is
`400` in SCP's kind of sentence:
`"tenant tenant-one has 1 cores left in pool Pool-A: needs 6 (this machine and 2 others waiting for this tenant and pool)"`.
In a batch it is the item's `reason`.

### The hand-over at the cutover: `job.scp`

Each step is in the job's log by name: `scp.find` (the new VM by exact
name in the pool, confirmed by a MAC address; asked again until SCP lists
it, with a deadline adapted to how long SCP took before, 3 minutes at
first), `scp.allocate` (only with a tenant; about 45 s; SCP detaches the
card, as expected), `scp.place` (one edit: group and cards, MACs kept; the
text of SCP's task is logged), the start as before, `scp.verify` (SCP says
the VM runs).

```json
"scp": {"connection": "scp-demo", "state": "done", "server_id": "5f1c…", "found_s": 12,
        "allocated": true, "placed": true, "started": true, "seconds": 61,
        "task_text": "Modified: Group: \"Default group\" -> \"finance\"; …", "error": "", "at": "…"}
```

- `state`: `waiting` (until the cutover), `running`, `done`, `failed`.
- **When the job is `done`** (round 5, one rule): a job with an SCP target
  stays in `state: cutover` (status `cutting-over`, step
  `cutover.handover`, detail "the new VM is switched to its own disk;
  handing it over to SCP", `doing` "handing the new VM to SCP") until the
  hand-over has ended. It becomes `done` only after a hand-over that
  worked (then the start and `scp.verify` when the job starts the VM), or
  after one that failed (below, with cause `handover:<tenant>`). Every
  reader of the state follows from that one field: `/api/machines` rows
  and groups, `/api/summary`, waves, reports, the event stream and `ctl
  wait --state done`. Before round 5 a job left off after the cutover was
  `done` while `scp.state` was still `running`.
- `verified`, `verify`: when SCP was last asked whether the started VM
  runs, and its answer (`running`, or what SCP said instead); set by the
  start at the cutover and by `start-vm`.
- **Network card model**: hcimig creates the new VM's cards as
  **`virtio`** while the boot image copies, and at the cutover sets them to
  `virtio` when the adaptation found the VirtIO network driver in the
  system, else **`e1000`** (works in every guest); the job's `nic_model`
  (`virtio`, `e1000` or `rtl8139`; anything else is refused) sets both. The
  job says what the cards became: `nic_after` (the model) and `nic_why`
  (`driver`, `no-driver`, `job`, or `platform` when the platform did not take
  the model asked for). The hand-over never changes the model: `scp.place` sends each card back
  with every field SCP returned for it (model, jumbo frames and anything
  else) except its network (VPC/subnet or switch, fixed address), so a
  place changes nothing nobody asked for. Change the model on HCI or in
  SCP afterwards if wanted.
- A failure never undoes the cutover. The job is `done`; `detail`:
  "cut over; not yet in tenant X: <SCP's message>. The new VM is ready but
  not started, and the source was not touched: hand over again, or start
  it under the admin project (Start outside the tenant)".
- **Start outside the tenant**: `POST /api/jobs/{id}/start-anyway` (act:
  `start-anyway`) runs the rest of the cutover now with the VM where it is
  (under the admin project; after a successful allocation, in the tenant
  without its network), so a night cutover never waits for someone to
  raise a quota. Hand over again later works on the running VM. The new VM is started
  anyway only when the failure left it on the network it was meant for
  (no tenant and no cards). `/api/machines` shows a job whose hand-over
  failed as status `handover-failed`, group `problem`, turn `you`, cause
  `handover:<tenant name>` (`handover:admin` without a tenant) until a
  hand-over works or Start outside the tenant is chosen (round 5; before, it sat in
  `done` and could not be found; see C1). SCP's sentences name the pool
  by its name, not its id.
- **Hand over again**: `POST /api/jobs/{id}/handover`, in
  `/api/machines/act` as `handover`, CLI `hcimig ctl handover <job>`. Safe
  to repeat: a VM already in the tenant is not allocated again, one already
  in its group and on its networks is not edited again: each card as SCP
  shows it (subnet or switch, fixed address, MAC, connected) is compared
  with the target and the log says "already in tenant X, group Y, on its
  networks: nothing to do". When an edit is needed, its step carries
  `differs` (what was not as the target says, card by card). When it succeeds
  the rest of the cutover follows (what was chosen for the source, then the
  start when the job starts the new VM).
- A manager restarted during a hand-over marks it `failed` ("the manager
  restarted during the hand-over"); hand it over again.
- In `/api/machines/act`, `handover` runs as an operation, a few machines
  at once (D2, round 5).
- The route through SCP itself (no HCI sign-in; VM made through SCP) is
  "The SCP route" above. A test fake for SCP is `internal/scp/scptest`.
- `cutover.time` has `scp_s`, the SCP part of the cutover, and says it.

---

## The check after a cutover, and going back (capability `after-check`)

**`job.check`** is on a job whose cutover is done (the full job; `/api/state?slim=1` leaves out
`rows`):

```json
{"state": "look", "why": "it answered on 192.0.2.40 before the cutover and does not answer now",
 "since": "2026-12-10T02:00:00Z", "at": "2026-12-10T02:25:00Z", "told": "look", "looks": 6,
 "rows": [
  {"key": "started", "state": "done", "text": "the platform took hcimig's order to start the new VM at …", "at": "…"},
  {"key": "up", "state": "unknown", "text": "…", "at": "…"},
  {"key": "answers", "state": "look", "text": "…", "at": "…"},
  {"key": "cards", "state": "checked", "text": "…", "at": "…"}]}
```

- `state`: `checked`, `pending` (not checked yet) or `look` (needs a look). It is `look` when a row
  is `look`, else `checked` when the row `up` is `checked`, else `pending`. `why`: one sentence.
- A row's `key`: `started`, `up`, `answers`, `cards`, `disks` (`disks` only with more than one disk).
  A row's `state`: `checked` (something looked and it was right), `done` (hcimig did it, nothing has
  looked), `look`, `unknown`. `text` says what the statement rests on.
- `told`: what a person was told last (`look`, `pending`); `looks`: looks at the address so far;
  `closed`: nothing more will be looked at by itself.
- `job.answer_before`: the look at the source's address before the cutover,
  `{"addr", "port", "how": "accepted|refused|none", "at"}`.
- The job's own setting `answer_look` (`on`, `off`; one of a job's `params`, set like the others)
  switches the look at the address for that machine; the site's switch is `answer_look` in
  `/api/options`.

**In the lists.** A row of `GET /api/machines` has `check` (`checked`, `pending`, `look`) once its
cutover is done. A machine that needs a look keeps `status` and `group` `done`, with `turn` `you`,
`cause` `check-look` and the sentence in `note`. `unchecked=yes|no` filters on "cut over and not
checked yet". `GET /api/summary` has `checks: {"checked": n, "pending": n, "look": n}`.

**Options.** `GET /api/options` has `answer_look` (bool, default true) and `check_tell_minutes`
(0: the manager finds when "not checked yet" is told; 1 to 1440 fixes it). `POST /api/options`
takes both.

**The new system's report.** `POST /api/tools-report` takes the event `up` ("the system is up"),
sent once from a Windows first start that has no tools install; it is not recorded as a report of the
tools install. Every report of a new system counts as "its system is up".

### POST /api/jobs/{id}/go-back?arg={the machine's name}

A job action like the others (not for a read-only account). Goes back after a finished cutover:
powers the new VM off through its platform, then brings the source back the way hcimig took it off
(docs/operations.md 8.8). `arg` must be the job's name. Refused, with the reason as text, when the
cutover is not done, without the name, when the source is no longer known to hcimig or gone from its
platform, and when the platform refuses the power-off (then nothing else was done). Afterwards:

```json
{"state": "failed", "failed_step": "cutover.go-back",
 "back": {"at": "…", "by": "ann", "vm": "the new VM \"erp-db\" was powered off through its platform (not deleted; …)",
          "source": "The source's reader was told to start the source VM again (…)", "by_hand": false,
          "check": "look", "why": "…"}}
```

`back.by_hand`: the source needs a person, and `back.source` says what. The job's last pass has
`given_up`; `check` is gone; the row's `cause` is `went-back`. `boot` is refused for this job;
`reimage`, then a copy and a cutover, is the way to cut over again (a new cutover clears `back`).

### Waves: the hold

A wave has `no_check_hold` (bool, default false: the wave holds) in `POST`/`PUT /api/waves`, and
while it is held `hold: {"job", "name", "why", "at"}`: the machine that needs a look. Planned
cutovers of a held wave wait (`plan_wait` on the job says why). `POST /api/waves/{name}/release-hold`
ends the hold on a person's word: `{"ok": true}`, 409 when the wave is not held; audit
`wave.release-hold`. The hold also ends by itself when that machine no longer needs a look, went back
or left the wave.

## F. Waves

```json
{"name": "w-finance", "note": "finance, weekend 1", "interval_min": 30,
 "window_start": "2026-12-12T22:00:00Z", "window_end": "2026-12-13T04:00:00Z",
 "max_copies": 10, "limit_mbps": 500,
 "target": {"pool": "az-1", "tenant": "tenant-one", "cards": [{"network": "vpc:sub-1"}]},
 "source_after": "keep", "created": "…"}
```

- `GET /api/waves`: `{"waves": [{...wave, "state", "counts"}]}`.
  `POST /api/waves` creates (`409` when the name exists), `PUT
  /api/waves/{name}` replaces, `GET /api/waves/{name}` adds `jobs` (ids),
  `DELETE` only when every machine in it is cut over or taken out.
  Audited: `wave.create`, `wave.change`, `wave.remove`, `wave.<action>`.
- `state` is derived: `planned` (nothing started), `copying`, `ready`
  (every machine copied, or done), `cutting-over` (one is), `done`.
  `counts`: `machines`, `new`, `copying`, `ready`, `cutting_over`, `done`,
  `problems` (failed, or hand-over to SCP failed), `paused`,
  `plan_waiting` and `plan_missed` (planned cutovers past their time and
  waiting, and not started; capability `machines.plan`).
  Round 7: a machine whose copy was started and has not begun yet (its
  new VM is created first, in line, or the copy waits its turn) counts
  as `copying`, so a wave whose copies were started is no longer
  `planned`.
- Joining a wave (`job.wave`; a machine is in one wave at most): its
  `interval_min` applies when the job has none, `limit_mbps` caps the
  job's, and `source_after` (default `keep`: the source is left as it is)
  applies when nobody chose for the job. `max_copies`: copies of the wave
  at a time, within the global limits (the scheduler starts the next one
  when one ends).
- What a machine has from its wave follows the wave (capability
  `waves.follow`). `job.wave_gave` lists the settings the job has from
  its wave and not from a choice for the job itself: `"interval"`,
  `"source_after"`. `PUT /api/waves/{name}` carries a changed
  `interval_min` and `source_after` to the wave's jobs that are marked
  (not to one in `cutover` or `done`), says so in each job's log, and
  answers `"applied": {"source_after": N, "interval": N,
  "own_source_after": K, "own_interval": K}`: how many jobs changed, and
  how many keep a choice of their own that differs. The actions
  `source-after` and `interval` on a job take its mark away;
  `source-after` with an empty argument on a job in a wave gives it the
  wave's choice again. A job that leaves its wave (`remove`, `set-wave
  ""`, or into another wave) goes back to "nothing chosen" for its source
  when that was the wave's choice (its log says so) and keeps its
  interval as its own. Jobs that joined before 2026-12-05 carry no mark:
  their settings count as their own.
- `limit_mbps` of a wave is a ceiling, worked out when a copy starts: the
  lower of the job's own `limit_mbps` and its wave's. It is no longer
  written into the job, so `job.limit_mbps` is the job's own only; it
  ends when the job leaves the wave and follows a change of the wave at
  the next copy.
- `GET /api/waves/{name}` also answers `own` (`own_source_after`,
  `own_interval`: as above) and `sources` (`{"keep", "disconnect",
  "shutdown"}`: what will be done to the sources of its jobs not cut
  over, `keep` also where nothing is chosen).
- `POST /api/waves/{name}/rename` `{"to": "<new name>"}` (admin;
  capability `waves.rename`): the wave, its jobs and the accounts limited
  to it carry the new name; `{"name", "was", "machines"}`. `409` when the
  name exists, `400` for a name with `/ ? #` or while a batch is still
  adding machines to the wave. Archived machines keep the old name.
  Audited `wave.rename`.
- `target`: where its machines go when a job names no destination or
  target: after the mapping rules (a rule still wins per machine), before
  the site defaults; `rule` says `"the wave's target"`. The SCP quota
  check counts every job of the tenant and pool not yet handed over,
  which includes the whole wave.
- Actions, `POST /api/waves/{name}/{action}`, answer
  `{"action", "wave", "done": [ids], "refused": [{"id", "reason"}]}`:
  `add` / `remove` with `{"ids": [...]}`; `start-copies`; `plan-cutover`
  (at `window_start`, or `{"at": "<RFC 3339>"}` inside the window); `pause`;
  `resume`. A planned cutover whose wave's window is over is dropped with
  the reason in the job's log.
- A planned cutover does not outlive its plan (2026-12-04). `PUT
  /api/waves/{name}` with another window cancels the planned cutovers of
  the wave's machines that lay in the old window and are outside the new
  one; the answer then carries `"plans_cancelled": N` (left out when 0)
  and each job's log says so. `remove` and `set-wave ""` cancel the
  planned cutover of a machine that leaves its wave.
- `source_after: "disconnect"` is refused for a source hcimig cannot take
  off the network (a Nutanix VM, a VM read through SCP) at `POST
  /api/jobs`, at the `source-after` action (single and bulk) and in a
  batch (the item is refused with the reason). A wave that says
  `disconnect` leaves such a source as it is (`keep`) and its log says why.
- Also: `POST /api/jobs` with `wave`, batch `wave`, `/api/machines/act`
  action `set-wave` (`arg`: the wave, `""` to take out), `/api/machines`
  dimension `wave`, `/api/summary` `waves` (coming windows, soonest first:
  `name`, `window_start`, `window_end`, `state`, `machines`),
  `GET /api/migration-report?wave=<name>`, and `POST /api/mappings/resolve`
  with `"wave"` (its target in the preview).

### F.1 Application groups (capability `app-groups`)

The machines of one service, with a start order, cut over as one order
(operations.md 6.1; every step and its way back: changes.md 5.1).

```json
{"name": "erp-shop", "note": "the shop", "account": "",
 "tier_wait_seconds": 0, "hold_after_minutes": 0,
 "cutover_plan": null, "plan_wait": "", "plan_missed": null, "created": "…"}
```

- A job carries `app_group` and `app_tier` (1 starts first; both left out
  when it is in no group). A machine is in one group at most. While it
  waits for its group in a cutover, the job is `"state": "cutover"` with
  `group_wait`: `{"since", "switched", …}` (its final copy and adaptation
  are done, its new VM is switched to its own disk and **not started**).
  The last pass of a machine whose group cutover was given up has
  `"given_up": true`: its new VM must not be started; the job is `failed`
  with `failed_step: "group.give-up"` and is cut over again. The same mark
  is set on the final copy of a cutover that waited for a person and was
  given up (`stop` on the machine, or its group's give-up while it waited
  at the address check, for its source, or for a hook): `boot` is refused.
- `GET /api/app-groups`: `{"groups": [{...group, "state", "counts",
  "cutover"}]}`. `state` is derived: `empty`, `copying`, `ready` (every
  machine in sync), `cutting-over`, `held` (its cutover waits for a
  person), `done`, `partly-done` (some machines cut over, the others in
  sync). `counts`: `machines`, `tiers`, `ready`, `copying`, `done`,
  `problems`. `cutover` is the running or the last cutover, or `null`:

  ```json
  {"id": "…", "asked": "…", "by": "noi", "phase": "final-copies", "active": true,
   "tier": 3, "tiers": 3, "hold": null, "ended": null, "why": "", "decisions": [],
   "machines": 4, "ready": 1, "started": 0, "up": 0, "failed": 0, "left_out": 0}
  ```

  `phase`: `copies-before`, `final-copies` (tier by tier, the last tier
  first), `waiting` (every final copy asked for; not all ready yet),
  `sources-off`, `starting` (tier by tier, tier 1 first), `done`,
  `giving-up`, `given-up`, `not-started` (`why` says why). `hold`, when
  the cutover waits for a person: `{"at", "why", "job", "name", "text",
  "choices"}` with `why` one of `member-failed`, `too-long`,
  `source-held`, `start-failed`, `not-up`, `copy-failed` (since
  2026-12-11: a copy before the cutover failed and is not tried again by
  itself, or still fails after the group's hold time), `copy-stuck`
  (since the build after release 141: a copy before the cutover cannot reach
  its new VM, its reader tries again, and it made no progress for the
  group's hold time counted from the cutover's order; it becomes
  `copy-failed` when the copy gives up; since the build after release 142
  the time counts from the member's last data moved, not from a pass that
  starts again, and both holds end only with a person's choice, the member
  left out, or its copy moving data or done), and `choices` the
  actions that are possible now, of `retry`, `start-good`, `give-up`.
  `decisions`: what people chose, each with their name. `holds` (since
  2026-12-11): every time it was held, `[{"at", "until", "why", "name",
  "text"}]` (`until` absent while it is). `notes`: what a person should
  know now, machine by machine (writes paused since when, a failed copy
  and when it is tried again, a copy that cannot reach its new VM:
  retrying since when, attempt N of M). `went_back`: how many of its machines a
  person went back from after it.
- `POST /api/app-groups` `{"name", "note", "tier_wait_seconds",
  "hold_after_minutes"}` creates (`409` when the name exists; `0` in the
  two times means the manager's value: 120 s and 30 min). `PUT
  /api/app-groups/{name}` changes note and times. `DELETE` removes the
  group, its machines stay (`{"ok": true, "machines": n}`); refused while
  it is cutting over.
- `GET /api/app-groups/{name}`: `{"group", "state", "counts", "members",
  "sources", "not_ready", "cutover"}`. `members`, by tier then name:
  `{"id", "name", "tier", "state", "status", "note", "source_after",
  "source_first", "wave", "detail", "up_how", "skipped"}` and `started`,
  `up` (times) once they are; `status` is the machine's part in the
  running or last cutover: `""`, `waiting`, `copy-before`, `final-copy`,
  `ready`, `source-told`, `starting`, `started`, `up`, `failed`,
  `left-out`, `given-up`, `went-back` (since 2026-12-11). Also (since
  2026-12-11) `pause_hold` (the job's view, below) for a Linux machine
  with the agent, and `writes_paused_since` while its writes are paused.
  The group's `state` can also be `went-back`. A member's `moment` /
  `moment_how` say when its final copy's view of the source was taken in
  the running or last cutover (`writes paused`, `shadow copy made`,
  `snapshot made`, `source opened`); the next tier's final copies start
  after it. `sources`: `{"keep", "disconnect", "shutdown"}`,
  how many sources of the machines not cut over yet are left running,
  disconnected, shut down. `not_ready`: `[{"id", "name", "reason"}]`, what
  a cutover asked for now would be refused for (empty: it can start, or
  one runs).
- `POST /api/app-groups/{name}/{action}` with `{"ids", "tier", "to",
  "at"}` as the action needs, answers `{"action", "group", "done",
  "refused": [{"id", "name", "reason"}]}`:

  | action | what |
  |---|---|
  | `add` | `ids` join at `tier` (0: tier 1, or the tier they have) |
  | `set-tier` | `ids` get `tier` (1 to 20) |
  | `remove` | `ids` leave the group |
  | `rename` | `to`: the new name; its machines follow. A mapping rule that names the old group is not changed: edit the rule too |
  | `cutover` | one order for the group. `409` with `refused` (every machine that is not ready, with the reason) and nothing changed, unless all are ready |
  | `plan` | `at`: the time of a planned cutover (RFC 3339); without `at` the plan is dropped. Not started if it cannot start within one hour of it (`plan_missed`) |
  | `retry`, `start-good`, `give-up` | the choices of a held cutover (`give-up` also while the final copies run). `400` when the cutover is not in a state for it |

  Audited: `app-group.create`, `app-group.change`, `app-group.remove`,
  `app-group.<action>`.
- Scope: an account that is not an admin gets a group only when every
  machine of it is in its scope (and an empty group it made); otherwise
  `404`. Operators may do everything above; read-only accounts get `403`
  on every call that is not a `GET`.
- Also: `POST /api/jobs` and `POST /api/jobs/batch` with `app_group` and
  `app_tier` (the group is made when it is not there; an account that is
  not an admin must be able to see the group); the job action and
  `/api/machines/act` action `set-app-group` (`arg`: `name` or
  `name:tier`, `""` to take out); a mapping rule's `app_group` and
  `app_tier` (the first rule that matches a machine gives it that group
  when the machine is added); `/api/summary` `app_groups_held` (the groups
  whose cutover is held, longest first, at most 20: `name`, `since`,
  `why`, `machine`, `text`); `GET /api/migration-report?app_group=<name>`
  (the report has a section per group; the CSV has the columns
  `app_group`, `app_tier`); a wave's `plan-cutover` plans a group once
  when every machine of it that is still to cut over is in that wave, and
  refuses its machines otherwise.
- While a group is cutting over, the job actions on its machines are
  refused (`400`, "this machine is in the cutover of application group …,
  which is running") except `rename`, `test-end`, and `boot` /
  `source-off` on a machine whose own start is held.

---

## Planning from a list (`plans`)

The list a customer already has (an RVTools export, a CSV) is read by the
manager, assessed before any platform is connected, and later matched to
the VMs of a connection and applied. `GET /api/capabilities` lists `plans`
when a manager has this; the ability is `plans` (admins and operators).

A list belongs to the account that imported it: that account and admins
see it, nobody else (`404`). The file itself is not kept, only its
cleaned rows, in `plans/` on the data disk. **Lists are not part of the
backup** (`GET /api/backup`): after a restore, import the file again. What
a list said about a machine that was added stays with the machine
(`job.plan`, below) and is in the backup. At most 20 lists.

### What is read

| File | How it is recognised |
|---|---|
| RVTools export, `.xlsx`, as it is | a workbook with a sheet `vInfo`; `vDisk`, `vNetwork`, `vPartition` and `vDatastore` are read when present, every other sheet is skipped |
| The same sheets saved as CSV | one `.csv` (a vInfo sheet is known by its header), or several in a `.zip` (vInfo, vDisk, vNetwork, vPartition, vDatastore are told apart by their headers) |
| A CSV of hcimig's own | a header row with a column `name`; the other columns below, in any order, any of them left out. `docs/example-list.csv` is one. `GET /api/plans/{id}/csv` writes this form |
| Any other `.xlsx` | its first sheet, read as the CSV of hcimig's own |

- The file is data: nothing in it is run. Formulas are not evaluated (a
  cell's stored value is taken), macros and links are not opened, and
  every value is cleaned (control characters and direction marks removed,
  cut to a length). The CSV hcimig writes puts `'` in front of a value
  that a spreadsheet would run (`=`, `+`, `-`, `@` first).
- Columns are found by name, not by place; case, spaces and punctuation in
  a header do not matter, and `MiB` and `MB` are the same. A column hcimig
  does not use is listed in `unknown_columns` and not read. Numbers may
  use either decimal mark and thousands separators (`1,234.5`, `1.234,5`,
  `1 234,5`).
- A CSV may be separated by `,` `;` or a tab, in UTF-8 (with or without a
  mark) or UTF-16.
- Limits, each a plain refusal that says what to do: the file 64 MiB, what
  a workbook or zip unpacks to 1 GiB, 100,000 machines. `.xls` (the old
  Excel form) is refused: save it as `.xlsx` or CSV.
- **The RVTools column names hcimig looks for were taken from public
  sample exports of RVTools 3.x and 4.x. No real export has been run
  through this reader yet.** A column it expected and did not find is
  named in `missing_columns`, so a list from a version that names a column
  differently says so instead of silently reading less.

From `vInfo`: `VM`, `Powerstate`, `Template`, `SRM Placeholder`, `DNS
Name`, `CPUs`, `Memory`, `NICs`, `Disks`, `Provisioned MiB` (or `MB`), `In
Use MiB`, `Folder`, `Firmware`, `EFI Secure boot`, `FT State`,
`Datacenter`, `Cluster`, `Host`, `OS according to the configuration file`
(and `... the VMware Tools`), `VM ID`, `VM UUID`, `SMBIOS UUID`, `Primary
IP Address`. From `vDisk`: `Raw`, `Disk Mode`, `Sharing mode`, `Shared
Bus`, `Path` (the datastore, looked up in `vDatastore` for its `Type`).
From `vNetwork`: `Network`. From `vPartition`: `Consumed MiB`. The sheets
are joined by `VM ID`, else by the VM's name.

The plan columns, in a CSV of hcimig's own:

| Column | Meaning |
|---|---|
| `wave` | the wave the machine joins (no `/ ? #`). An apply by an admin makes a wave that does not exist |
| `group`, `order` | the application group the machine belongs to and its place in the group's start order (0 to 9999). Stored with the machine (`job.plan`), and the machine is put into the application group of that name with `order` as its tier (section F.1): the group is made when there is none. A name that is not a group's name (letters, digits, `. _ -`, no spaces), an order above 20, or a group that is cutting over does not refuse the machine: it is added without the group and its record and the apply's answer say why. A list never takes a machine out of a group or moves it to another |
| `destination` | a configured destination. Empty: mapping rules, the wave's target, or the only destination decide, as for any new machine. An SCP pool and tenant are not named here: use a mapping rule or the wave's target |
| `datastore`, `network_map` | used together with `destination`: the datastore of the new VM, and `source network=destination network` pairs with `;` between (`*` as the source network: every other card) |
| `window_start`, `window_end` | the wave's cutover window, when the wave is made by the apply: `2027-01-16 22:00` (the zone of the request, `X-Hcimig-TZ`, else UTC) or RFC 3339. `16/01/2027` is not read: day and month cannot be told apart |
| `owner`, `note` | who to ask about the machine, and a note. Stored with the machine |

In an RVTools sheet a plan column must be called `hcimig wave`, `hcimig
group` and so on (a custom attribute of the customer's own may be called
Group or Notes); `Owner` alone is taken as it is.

### POST /api/plans?name={file name}[&replace={list id}]

The body is the file itself (any `Content-Type`). `name` is a label and is
cleaned; nothing of it reaches the data disk. `replace`: this file is a
newer export of that list: it takes its place under the same id,
`version` goes up by one, and `changes` says what differs. Answer:

```json
{"id": "k3v9x2m1qa", "name": "estate.xlsx", "kind": "rvtools-xlsx", "created": "…", "updated": "…", "version": 2,
 "account": "", "bytes": 3762144, "sha256": "…", "rows": 20012,
 "sheets": ["vInfo", "vDisk", "vNetwork", "vPartition"], "unknown_columns": ["Annotation", "CostCenter"],
 "missing_columns": [], "notes": ["3 rows have no name and were left out"],
 "assessment": {
   "machines": 19950, "templates": 40, "placeholders": 0, "no_disks": 22,
   "powered_on": 18200, "powered_off": 1740, "suspended": 10, "power_unknown": 0,
   "cpus": 81200, "memory_mb": 327680000,
   "provisioned_mb": 2147483648, "provisioned_known": 19950, "used_mb": 1288490188, "used_known": 19950,
   "guest_used_mb": 966367641, "guest_used_known": 17300,
   "verdicts": {"tested": 9100, "untested": 9800, "as-is": 50, "not-known": 1000},
   "routes": {"agentless": 19100, "agent": 800, "off": 50},
   "systems": [{"system": "Windows Server 2019", "family": "windows", "verdict": "tested", "machines": 4100, "provisioned_mb": 524288000, "note": ""}],
   "flags": [{"flag": "rdm", "machines": 310, "text": "has a raw device mapping (RDM): …"}],
   "planned": 0, "problems": 0,
   "basis": "From the list only: nothing was asked of any platform or machine. Every machine is checked again, against the machine itself, when it is added.",
   "unknown": ["whether the machine still exists and looks as the list says (the list is as old as its export)", "…"]},
 "changes": {"added": 12, "removed": 3, "changed": 40, "same": 19957,
             "added_names": ["…"], "removed_names": ["…"], "changed_names": ["…"]}}
```

- `kind`: `rvtools-xlsx`, `rvtools-csv`, `csv`, `xlsx`.
- `assessment` is what the list alone says. `verdicts`: hcimig's own proof
  for the machine's system, from the same record as "What has been run"
  in the README: `tested` (a machine of this system was migrated in the
  lab), `untested` (built for it, not run), `as-is` (not Linux or Windows:
  the disks are copied and nothing inside is adapted), `not-known` (the
  list does not name the system). `routes`: `agentless` (read from
  outside, nothing installed), `agent` (the agent inside the machine is
  needed), `off` (only switched off, from the boot image); a template, an
  SRM placeholder and a machine without a disk are counted in
  `templates`, `placeholders`, `no_disks` and in nothing else.
- `flags`: `rdm`, `independent`, `shared-disk`, `vsan`, `vvol`,
  `no-disks`, `secure-boot`, `template`, `placeholder`, `fault-tolerant`,
  each with its sentence. They are what the list shows; the reader's own
  check of the VM (snapshots, encryption, linked clones) happens when the
  machine is added.
- `*_known`: how many machines the list gives that number for (`-1` in a
  row means "not said"). `planned`: rows with a plan column filled in;
  `problems`: rows with a plan value that could not be read (the row's
  `problems`, also a column of the CSV).
- `unknown`: what no list can say. hcimig has no table of destination
  limits (largest disk, most CPUs); the destination is asked when the
  machine is added and before the new VM is created.
- `changes` (only after `replace`): rows are compared by the VM's UUID,
  else its BIOS UUID and name, else its id and name, else its place and
  name. The names are the first 20 of each.
- `400` with one sentence when the file cannot be read or a limit is
  reached; nothing is kept then. The audit entry `plan.import` has the
  file's name, size and SHA-256, never its content.

### GET /api/plans, GET /api/plans/{id}, DELETE /api/plans/{id}

- `GET /api/plans`: `{"plans": [...], "max": 20, "max_bytes": 67108864}`,
  newest first, each as above without `assessment` and `changes`.
- `GET /api/plans/{id}`: one list with its assessment.
  With `?rows=1`: also `total`, `page`, `page_size` (at most 500) and
  `list`, the rows of that page; filters `q` (in name, system text,
  cluster), `verdict`, `route`, `flag`, `wave`, `planned=yes|no`. A row:
  what the list says (`name`, `ref`, `uuid`, `bios_uuid`, `datacenter`,
  `cluster`, `host`, `folder`, `power`, `os`, `cpus`, `memory_mb`,
  `disks`, `nics`, `provisioned_mb`, `used_mb`, `guest_used_mb`,
  `networks`, `flags`), the plan (`wave`, `group`, `order`,
  `destination`, `datastore`, `network_map`, `window_start`,
  `window_end`, `owner`, `note`, `problems`) and hcimig's reading of it
  (`system`, `verdict`, `route`, `why`).
- `GET /api/plans/{id}/csv`: every row in hcimig's own columns, with the
  verdict, to fill in the plan columns and import again with `replace`.
- `DELETE`: the list is removed. Machines added from it stay as they are.

### GET /api/plans/{id}/preview?connection={name}

What applying the list to that connection would do. Nothing changes (it is
a `GET` and leaves no audit entry). Other parameters: `wave=` (repeat it
for several; only the rows of these waves), `state=`, `q=`, `page=`,
`page_size=` (at most 500, default 100), `refresh=1` (list the
connection's VMs again first).

```json
{"list": "k3v9x2m1qa", "version": 2, "connection": "vc-bkk", "listed_at": "…",
 "counts": {"add": 180, "update": 12, "same": 300, "not-planned": 19400, "skip": 62,
            "ambiguous": 3, "unmatched": 41, "refused": 2},
 "waves": [{"name": "w-shop", "exists": false, "make": true, "machines": 180,
            "window_start": "2027-01-16T15:00:00Z", "window_end": "2027-01-16T21:00:00Z", "note": ""}],
 "destinations": [{"destination": "hci-a", "machines": 180, "cpus": 720, "memory_mb": 2949120, "disk_mb": 36864000}],
 "total": 20000, "page": 1, "page_size": 100,
 "items": [{"key": "u:5001…", "name": "shop-web-01", "state": "add", "by": "uuid", "ref": "vm-1042", "vm": "shop-web-01-new",
            "wave": "w-shop", "destination": "hci-a", "decided": "the list", "datastore": "", "networks": {"VM Network": "prod-10"},
            "group": "shop", "order": 2, "verdict": "tested"}],
 "applied": false}
```

**Matching** a row to a VM of the connection, in this order, never a
guess:

1. the VM's instance UUID (`VM UUID`); the same value is also looked for
   among the BIOS UUIDs, because some lists write that one there;
2. the BIOS UUID (`SMBIOS UUID`). Clones share it: then the VM of that
   UUID with the row's name, or none;
3. the VM's id on the platform together with its name;
4. the name, among the VMs whose datacenter, cluster and folder do not
   contradict the row's (a folder is the same when one path is the end of
   the other).

A row that gives a UUID which no VM has is `unmatched` even when a VM of
its name exists (that VM is another machine). Two candidates:
`ambiguous`, with up to five of them named. Two rows that reach one VM:
the second is `ambiguous`. `by` says how a row was matched (`uuid`,
`bios-uuid`, `id`, `id+name`, `name+place`, `name`). vSphere connections
list both UUIDs; on the other platforms a row is matched by the VM's id or
its name.

`state` of an item:

| State | Meaning |
|---|---|
| `add` | matched, not added yet, and the list gives a wave or a destination: an apply adds it |
| `update` | already added; `changes` says what an apply changes (`wave: none -> w-shop`, `group`, `order`, `owner`, `note`) |
| `same` | already added and as the list says. A difference an apply does not make is in `notes` (a destination: where a machine goes is changed on the machine, not from a list; a wave after the cutover started) |
| `not-planned` | matched; the list gives it no wave and no destination, so it is not added |
| `skip` | a template, an SRM placeholder, a machine without a disk |
| `ambiguous`, `unmatched` | see above; `reason` says why |
| `refused` | matched, and it cannot be added as the list says: the VM cannot be read, the destination is not configured, no rule decides among several destinations, or the account's scope does not cover the wave, the destination, the SCP tenant or the machine. An operator cannot make waves: a wave that does not exist is a refusal |

Without `state`, the items come in this order: refused, ambiguous,
unmatched, add, update, not-planned, same, skip.

Where a machine to add goes (`destination`, and `decided`: what says so)
is worked out as `POST /api/jobs` does it: the list's destination, else
the first mapping rule that takes the VM, else the wave's target, else the
site's default, else the only destination. `destinations` adds up what
would be added per destination, from the sizes the connection lists (not
the list's). `waves`: each wave a row to add or move names; `make`: the
apply makes it, with the window when every row of the wave gives the same
one (`note` says when they differ; an existing wave's window is never
changed from a list).

### POST /api/plans/{id}/apply

```json
{"connection": "vc-bkk", "waves": ["w-shop"], "key": "shop-2027-01",
 "setup": {"interval_min": 60, "auto_start": true, "freeze": true, "start_destination": true, "path": "auto", "source_after": ""}}
```

Does what the preview says, worked out again at this moment by the same
code, for the account that asks:

1. makes the waves marked `make` (admins only; audit `wave.create`);
2. for `update` items: moves the machine to the list's wave and stores the
   list's group, order, owner and note with it; the machine's trail gets
   a `plan.apply` line with the changes;
3. starts **one batch** (D1) for the `add` items, each VM with its own
   wave, destination, datastore and networks. The batch is the ordinary
   one: a reader per VM, as many at once as it adapts to, a job per VM
   through the checks of `POST /api/jobs` (scope, destination, limits). A
   VM refused there is `refused` in the batch with the reason.

- `setup`: as in D1 (its `destination` and `target` are not read).
  **Without `setup` the machines are added and not started**: quiesce on,
  the new VM started at cutover, nothing done to the source, no schedule.
  A person or the wave starts them.
- `waves`: only the rows of these waves. `key`: the same key again
  returns the batch it started.
- Answer: the outcome as in the preview (first page, every state), with
  `"applied": true`, `"batch": "<id>"` (follow it with `GET
  /api/jobs/batch/{id}`), `"waves_made": [...]`, `"updated": n`. `400`
  "nothing to do" when the list adds and changes nothing.
- An apply never removes a machine, never changes a machine whose row is
  gone from a newer list, and never changes a source. Applying a list
  twice adds nothing twice (a VM already added is `same` or `update`).
- Audit: `plan.apply` with the connection, the counts, the waves made and
  the batch; `plan.remove` for a `DELETE`.

### `job.plan`

```json
"plan": {"list": "k3v9x2m1qa", "key": "u:5001…", "group": "shop", "order": 2, "owner": "A. Person", "note": "front end"}
```

On a job that was added from a list or updated by one (in `GET
/api/jobs/{id}` and the full state; not in the list rows of
`/api/machines` and not in the slim state). `group` and `order` are kept
for application groups; this version stores them and does nothing with
them.

### Command line

```sh
hcimig ctl list import estate.xlsx                 # read it, print the assessment
hcimig ctl list csv k3v9x2m1qa -o plan.csv         # fill in wave, destination …
hcimig ctl list from vc-bkk -o plan.csv            # no list to start from: the connection's VMs
hcimig ctl list import plan.csv --replace k3v9x2m1qa
hcimig ctl list preview k3v9x2m1qa vc-bkk --show unmatched
hcimig ctl list apply k3v9x2m1qa vc-bkk --wave w-shop --yes
```

`list` alone prints the lists, `list show` the assessment again, `list
remove <id> --yes` removes one. `apply` without `--yes` prints the preview
and exits 2; with it, it follows the batch like `ctl batch` (exit 5 when a
VM was refused). `--auto-start`, `--interval`, `--source-after`,
`--limit-mbps`, `--set` are the set-up of `ctl batch`.

---

## G. Housekeeping: archive, backup and restore, audit

### Archive

- A machine whose cutover finished (and, for SCP, whose hand-over is done)
  more than `archive_after_days` ago (Settings, `POST /api/options`; default
  30, at most 3650) leaves `state.json`, `/api/state`, `/api/machines` and
  `/api/summary`, checked once an hour. It goes to `<data>/archive.json`
  with its report record. Its finished source node goes with it.
- `GET /api/archive?q=&wave=&offset=&limit=` (newest first, `limit` ≤ 1000,
  default 100) → `{"total", "items": [{"id", "name", "source", "origin",
  "destination", "target", "wave", "state", "detail", "created", "done_at",
  "archived_at"}]}`; `q` matches name, source, id, destination, source ref.
- `POST /api/archive/run`: archive now → `{"archived": n}`.
- `GET /api/migration-report` (and `?wave=`) still lists archived machines.

### Backup and restore

- `GET /api/backup` → one JSON file (`Content-Disposition: attachment`):
  `{"format": "hcimig-backup/1", "manager_id", "created", "version",
  "state", "archive", "signins"}`. The manager id travels with it, so a
  restored manager is the same manager to the platforms (snapshot names,
  leftovers). **Secrets:** when the manager keeps sign-ins (Settings,
  `keep_signins`), `signins` holds the kept platform passwords (encrypted,
  with their key) and `state` the admin token; when it does not, neither is
  in the file. The tokens the sources use to report in are always in
  `state` (without them no source reconnects): keep the file like a
  password either way.
- `POST /api/restore` with that file as the body: checked (format, the id in
  the state matches) and staged, `{"ok", "manager_id", "jobs", "archived",
  "signins", "applies": "at the next start of the manager: restart it now"}`.
  At the next start the replaced `state.json` and `archive.json` are kept
  as `*.before-restore-<time>`. A file without the admin token keeps the
  token of the manager it is restored on.
- CLI: `hcimig ctl backup <file>` (written mode 600), `hcimig ctl restore
  <file> --yes`.
- **Job logs (round 6)**: a job's log is no longer in the state; the backup
  carries the logs as `"job_logs": {"<job id>": ["line", …]}` and a restore
  puts them back (the replaced log folder is kept as
  `joblogs.before-restore-<time>`). A backup from an older build (logs
  inside `state`) restores as before.

### Job logs (round 6)

- The manager keeps each job's log (the last 200 lines) in its own file
  and only the **last 20 lines** with the job. So `log` in `/api/state`
  (full form) and in the event stream's job is the end of the log;
  **`GET /api/jobs/{id}` has the whole log**, as do the report and the
  archive. `logs` in the event stream's job counts every line logged (a
  change mark), not the lines shown.
- state.json is about a third of its old size (logs were 70 % of it):
  20 MiB instead of 61 at 5,000 jobs, 76 instead of 240 at 20,000.

### The copy that compares everything (round 6)

- `POST /api/jobs/{id}/verify` (act: `verify`, CLI `hcimig ctl verify
  <job>`): starts a copy that re-reads the new VM's disks instead of
  trusting the receiver's record of them, and compares every block with
  the source (both disks read in full; as long as a first copy). Not
  during or after the cutover.
- The job's `rehash_next` is true until such a copy ends well. The manager
  sets it by itself after a copy whose source's report of changed areas
  was caught wrong (`source.report-wrong`): such a copy sent some blocks
  twice, which a receiver before this build could write out of order. The
  next copy (also the cutover's final copy) then re-reads the new VM's
  disks. The log says "the next copy also re-reads the new VM's disks…".
- A pass's `rehash` is true for such a copy.

### Audit

Every change made through the API is one line of the audit record: the
calls with their own action names (`job.*`, `jobs.batch`, `machines.*`,
`wave.*`, `mappings.set`, `scp.link`, `account.*`, `archive.run`,
`manager.backup`, `manager.restore`, ...). A change to a destination, a
connection or the settings has its own entry too:

| action | target | `f` |
|---|---|---|
| `destination.add`, `destination.change` | the destination | `driver`; for a change `changed`: the names of the settings that differ (their values are in the destination) |
| `destination.remove`, `destination.check` | the destination | |
| `connection.add`, `connection.signin` (again under its name) | the connection | `kind`, `address`, and `user` unless it is an access key. Never a password or a key |
| `connection.remove`, `connection.check`, `connection.attach`, `connection.detach` | the connection | |
| `settings.change` (`POST /api/options`) | | `set`: the settings sent, with their new values |
| `node.remove`, `node.uninstall` | the node's id | `name`, `kind` |
| `manager.wan`, `wan.code.add`, `wan.code.remove`, `manager.certificate.set`, `manager.certificate.remove`, `report.settings` | | |

A path nobody named is still recorded, as `api.<method>` with the path
(never the body). A refused call's `result` is the answer's own words
(`HTTP <code>` when it had none). Entries are read by time with `since`
and `until` (RFC 3339). The hand-over to SCP, run by the manager at the cutover, is
`scp.handover` (with SCP's message when it failed). Calls an account may
not make are `refused` with the reason. `actor`: see Accounts.

---

## `/api/state?slim=1`

The same document without what grows with each machine's history: each
job has no `log`, `passes` or `memo`; instead `pass_count` and `last_pass`
(the last pass without its `finalize` text), and (round 7):

| field | meaning |
|---|---|
| `ok_copies` | finished copies before the cutover (passes `ok` and not `final`). 0: the first copy is still to come or under way; more: a copy now is "copying again" |
| `last_ok_pass` | the latest pass that ended well (the final one included), without `finalize_log`: "last copy at …" and the machine page's header |
| `log_lines` | lines logged in all; changes when a line is added (the page's change mark) |

`GET /api/jobs/{id}` carries the same three next to its whole `passes`
and `log`. The whole job is
`GET /api/jobs/{id}` (with its log and passes). **The full form
(without `slim=1`) will go away**: at thousands of machines it is tens of
megabytes a poll. Consoles and scripts should move to `slim=1`, and to
`/api/machines` / `/api/summary` for lists.

### Lighter still (round 5): `jobs=0`, `ids=`

- `GET /api/state?jobs=0`: everything but the jobs (and without the
  nodes that belong to a job): connections, destinations, options,
  platforms, the WAN, free nodes. A few KB at any size: the "shell" every
  page needs.
  Since round 7 the shell is lean (165 KB with 400 connections and 100
  destinations, whatever the number of machines; it was 3.5 MB):

  | left out of the shell | where it is now |
  |---|---|
  | each connection's check lines (`check.checks`, `kind`, `target`) | `GET /api/connections` (whole); the shell keeps `check` with `verdict`, `product`, `version`, `tested`, `when`, `deep`, `leftover` |
  | each connection's `sources` (the VMs its collector or host reads now) | `GET /api/connections`; the shell has `source_count` |
  | each destination's check lines | `GET /api/destinations` (new: every destination, whole); the shell keeps the same short `check` |
  | nodes without a job (sources not set up, free receivers) | `GET /api/nodes?free=1` (new filter), and the sources as rows in `/api/machines` |
  | the collectors' and Hyper-V hosts' `status` | `GET /api/connections` (`sources`); the shell keeps these nodes without it |
  | `checking: false`, `about: ""` on connections | left out when empty |

- `GET /api/state?slim=1&ids=a,b,c`: only these jobs (slim or whole).
- `GET /api/jobs/{id}` now carries what `/api/state` adds to a job:
  `failed_step` (while failed), `adapting`, `cutover_forecast`. The machine
  page needs only this call. Round 7: also `nodes`, the job's source and
  new VM in the shape of `GET /api/nodes` (no need to read that list).

### Round 9: size and speed at 20,000

- `GET /api/state?slim=1&ids=a,b` sends only those jobs' own nodes (their
  source and new VM), not every node.
- The `nodes` of `GET /api/jobs/{id}` also carry `ips`, `macs`, `machine`
  (the inventory) and `status`.
- `GET /api/nodes` (with or without `free=1`, `kind=`) takes `q=` (words
  that must all be in the name, id, address, OS, platform, connection or
  site), `offset=`, `limit=` (no limit: all, as before) and `count=1` (only
  the counts). The answer adds `total` (after `q`) and `kinds`
  (`{kind: count}`), plus `offset`.
- A wave's counts and the machine list use one rule for "starts by
  itself" (`waveStarted`). A machine saved with "start" counts as copying
  in the wave and shows `scheduled-first` (turn `auto`) in the list. The
  exception is a machine whose new VM a person still has to create (manual
  destination): it is "to start" in both.
- `GET /api/jobs/batch/{id}?since=<cursor>`: the counts, plus only the
  items that changed after the cursor (`changed_only: true`). Every answer
  carries `cursor`. Without `since` the whole list is sent.
  `GET /api/machines/act/{id}?since=<cursor>` does the same for an
  operation: `done` and `refused` hold only what was added since. It also
  carries `done_count`, `refused_count` and `cursor` (`"<done>.<refused>"`),
  and `running` is always whole.
- `GET /api/connections/{name}`: one connection as `GET /api/connections`
  lists it, with its check lines and `sources` (each with its `error`).
  Returns 404 when the connection is unknown or outside the account's
  scope.
- `POST /api/destinations/{name}/check` for an SCP destination (driver
  `scp`): a read-only look through SCP. The report has `kind`
  `"scp-destination"` and the checks `signin`, `scp-datastore`,
  `scp-room`, `scp-network`, `scp-image`, `scp-vm`; a failed `signin`,
  `scp-datastore` or `scp-network` makes the
  verdict `blocked` and refuses job creation there with its sentence
  (`scp-image` and `scp-room`, the memory and CPU of the pool's cluster,
  only warn). `scp-vm` is `skip` unless the body is
  `{"deep": true}` (capability `scp.deep-check`; a manager without it
  answers `400` "an SCP destination has no deep check"): a small test VM
  `hcimig-check-…` is then made through SCP as a migration makes one,
  never started, read back and deleted; a failure blocks the destination
  with SCP's sentence, and a test VM that could not be deleted is named
  in the report's `leftover`. The read-only check also runs when the
  destination is saved (`POST …/scp/pools/{pool}/route` answers
  `"checking": true`) and with the check of its SCP connection.
- A job's `half_made_vm` (capability `machines.half-made`): the
  platform's id of a VM whose creation failed half way and that the
  platform may have kept; the job is `failed` with `failed_step`
  `provision.create`. While it is set, `POST /api/jobs/{id}/provision`
  is refused ("the last try may have left a half-made VM ... delete it
  first"). `POST /api/jobs/{id}/remove-half-made` looks on the platform
  and deletes that VM with its empty disks, only while it still has the
  name hcimig gave it (one that is gone: nothing is deleted; one with
  another name: `400`, never deleted); with `?arg=gone` nothing is
  deleted and the mark is cleared on the caller's word (recorded).
  `delete` with `with-vm` clears it the same way.
- A job's `source_hold` (`{"at", "why": "failed"|"silent", "after":
  "shutdown"|"disconnect", "again": bool}`): the cutover did not start the
  new VM because the source was not confirmed off; the job is `failed`
  with `failed_step` `power.source-off`. `POST /api/jobs/{id}/boot` starts
  the new VM on the caller's word (recorded); `POST
  /api/jobs/{id}/source-off` (only with `again`) tells the source's
  platform again, waits for its word and starts the new VM, or answers
  `400` and holds again. The new VM starts by itself when the source's
  platform reports the source off.
- The same `source_hold` with `"why": "address"` (since 2026-12-10): the
  cutover stopped BEFORE the switch to the new VM's own disk, because an
  IPv4 address of the source answered on the new VM's own network when
  the boot image in the new VM asked for it (ARP probes with sender
  address 0.0.0.0, after the adaptation; IPv6 is not looked for). The job
  is `failed` with `failed_step` `address.look`; the last pass is final,
  ok and finalized; the new VM still runs the boot image; nothing was done
  to the source. Its fields: `after` (`keep`|`shutdown`|`disconnect`: what
  the job does to its source), `addrs` (`[{"ip", "mac", "card", "source":
  bool}]`: who answered; `source` true: the MAC address is a card of the
  source, else another machine holds the address; `card`: the new VM's
  card, by the boot image's name), `look` (every address looked for, as
  `ip#card` separated by spaces), `looking` and `look_at` (a look that
  was ordered again and has not answered yet), `cards_off` (true: this
  destination can start the VM with its cards disconnected), `final`
  (when the final copy ended), `source_seen` (true: a look of this hold
  saw a card of the source itself answer). `again` is never set and `source-off`
  answers `400`. `POST /api/jobs/{id}/boot` takes:
  - `?arg=look`: the boot image is told to look again (`400` when the
    new VM does not report, or a look is under way; the new VM's node
    gets the order `addr-probe` with `id`, `addrs` and `cards`, and
    reports `addr_look` `{"id", "result", "at"}` in its status, `result`
    as the `RESULT addr-probe=` line of the adaptation log:
    [changes.md](changes.md), 4.2). The answer comes
    with the new VM's next report: nobody answers and the cutover goes on
    by itself (switch, hand-over, the source's order, start: as a cutover
    that never waited); somebody still answers and `addrs` is renewed;
    it could not be seen, or nothing came within 60 s (a first guess; an
    image from before this order never answers), and the job keeps
    waiting, with a warning in its record;
  - no `arg`: the cutover goes on although the address answered, on the
    caller's word (recorded as a warning with the address, the MAC
    address and the age of the final copy);
  - `?arg=cards-off` (only with `cards_off`, else `400`): the same, and
    every network card of the new VM is disconnected at the switch and
    read back before the start; the job's detail says so.
  `cutover` runs a new final copy, which looks anew; any new pass clears
  the hold. A source that was shut down or disconnected before the final
  copy is put back by the manager while the job waits, as after any
  cutover that did not happen.
  A cutover is NOT held, and only says what was seen in its record (step
  `address.look`), when: nobody answered; the look could not be made (an
  older boot image, a card without a link, no address known: a VM read
  through its platform names none, so the fixed addresses in the copied
  system's settings are used, and an address from DHCP on a Linux read
  that way is not known); the only answer is the source's own card and
  this cutover shuts the source down or disconnects it afterwards (the
  start then waits for the source as above); the job's param
  `address_check` is `warn` (looked, recorded as a warning, started all
  the same) or `off` (not looked); the manager's option `address_check`
  is false (`GET`/`POST /api/options`, a boolean, default true; a job's
  own param wins); hcimig does not start the VM (`start_destination`
  false, a hand-made destination: the record then says not to start it
  yet).
- A held cutover (`source_hold` or `hook_hold`, state `failed`) whose
  source was shut down or taken off the network before the final copy
  keeps it so while it waits (since 2026-12-11). `POST
  /api/jobs/{id}/stop` on such a job gives the cutover up: the holds are
  cleared and the source is put back. `source_off_for_final` (`off` or
  `net-off`): the final copy was taken with the source so; when the source
  ran again after it, `boot` (any argument) makes a new final copy first,
  or is refused with `400` for a domain controller.
- A job's `pause_hold` (since 2026-12-11; `{"fits", "on", "chosen", "by",
  "at", "preset", "machine"}`): `fits` it can be kept for this machine as
  set now, `on` it will be, `chosen` `on`/`off` when a person chose (`by`,
  `at` who and when; empty for a value set before that was recorded),
  `preset` why hcimig preselects it ("" when it does not), `machine` a
  Linux agent on its own system. `POST /api/jobs/{id}/settings` with
  `pause_hold` records the caller as `by`.
- A job's `writes_paused_since` (since 2026-12-11): the time the source's
  writes were paused for the running final copy; absent once they go on.
  `final_moment`, `final_let_go`: when the last final copy's view of the
  source was taken and when its writes went on again. `source_ran_on`
  (`{"from", "to", "seconds", "how", "pause_kept", "database"}`): how long
  the source ran on after its final copy before it went off (`pause_kept`:
  its writes stayed paused until then; `how` `keep`: it stays on, no `to`). A pass's `ended`: when it ended.
- A final copy that ends because its connection to the new VM was lost
  while the source's writes were paused (since 2026-12-11) fails with a
  `detail` that begins "the connection to the new VM was lost while this
  machine's writes were paused for the final copy"; the manager tries it
  again as a new final copy, as after any lost connection.
- A job's `source_paused` (true): a Linux source with `pause_hold` said
  that its final copy is stored and that it keeps its writes paused. It
  is cleared when the source is told to go off, when the source says that
  it let its writes go on, and when the job leaves `cutover` (the manager
  then sends the source `release-source`).
- A Windows machine read by its agent (since 2026-12-10; all four are absent
  for every other source and from an older manager). A job's `shadow`
  (`{mode, volumes, apart, writers, failed, why}`) says how its volumes
  were held for the last copy: `mode` is `writers` (one shadow copy set of
  all volumes, taken with the applications' VSS writers; `writers` names
  those that took part, `failed` those that did not, each with the state
  it failed in), `set` (one set without writers) or `volumes` (a shadow
  copy per volume, seconds apart); `apart` names volumes that were not in
  the set; `why` says why the better step was not taken. A pass has the
  same word as `shadow`. `source_services`: the services the source was
  told to stop for the final copy that is running or pending;
  `source_services_stopped`: those it said it stopped (with the services
  that depended on them; `source_services_heard` is true once it has said
  so, also when none was running: a final copy that ends without that
  word, from an agent older than the setting, is a warning in the job's
  record). They are cleared when the cutover is over: the
  manager then sends the source `start-services` unless the job is
  `done`, in which case `services_left_stopped` names what stays stopped
  on the old machine. A machine's `stop_candidates` (in a node's
  `machine`) are service names offered for `stop_services`; nothing is
  stopped because it is listed there.
- `POST /api/jobs/{id}/delete?arg=with-vm`: removes the machine and
  deletes the new VM hcimig made for it, with its disks, on its
  destination (on Sangfor HCI and SCP it goes to the platform's recycle
  bin; the manager log says so). Without `arg` the VM is left (the
  manager log names it).
  `400` for a finished migration ("its new VM is the machine in use
  now"), on a destination hcimig does not operate, and when the platform
  refuses the deletion: the machine is then not removed.
- `POST /api/machines/act` with `{"action": "remove", "arg": "with-vm"}`
  (capability `act.remove-with-vm`) does the same for many machines. It
  runs as an operation, like `handover`: the answer is `202` with the
  operation, followed with `GET /api/machines/act/{id}`; each machine is
  in `done` or in `refused` with the reason above. Without `arg` it is one
  request as before and no VM is touched.
- `DELETE /api/nodes/{id}` (forget a source that is not set up): for a VM
  read through its platform (vSphere, Hyper-V, Nutanix, SCP) its reader is
  stopped first, on its collector or host or in the manager, and the VM
  leaves the list that is read again after a restart; the answer then has
  `"reader_stopped": true` (capability `nodes.forget-stops-reader`).
  Nothing changes on the VM. An HCI source is not put back by it: that is
  `POST /api/connections/{hci}/detach?vm=`.
- `POST /api/destinations/{name}/rename` (admin, capability
  `destinations.rename`) with `{"to": "bkk-prod"}`: the destination, the
  machines that go there or went there, the mapping rules, site defaults
  and waves that name it and the accounts limited to it carry the new
  name. Answers `{"name", "was", "machines"}`. `400` for a name that is
  empty, longer than 64 characters or has `/ ? # " \`; `409` for a name
  another destination has (letter case ignored), while the destination is
  being checked, and while a batch still adds machines to it; `404` when
  there is no such destination. Connections cannot be renamed.
- `DELETE /api/destinations/{name}` (admin): forgets the destination.
  Nothing on the platform changes and its connection stays. `409` while
  machines not cut over, a mapping rule, a site default or a wave still
  send machines there; the error names them (`destination hci-a is still
  in use: 3 machine(s) not cut over go there (erp-01, erp-02, erp-03):
  change where they go, or remove them; … Then remove it`). `404` for an
  unknown name. Audit action `destination.remove` (refusals too).
- `DELETE /api/connections/{name}` of an SCP: `409` while an SCP
  destination uses it or a machine not cut over, a rule or a wave goes
  into one of its pools (`SCP scp-one is still in use: destination
  scp-pool-a makes its VMs through this SCP: remove it first. Then remove
  it`).
- `POST /api/connections` under the name of an existing SCP connection
  keeps its `server_name` when none is given (as it keeps the pool links).

What the console should change (it reads the full state today):

| page | today | instead |
|---|---|---|
| every page (shell) | `/api/state` | `/api/state?jobs=0`, again on events |
| machine page | the job in `/api/state` | `GET /api/jobs/{id}`; its agent and receiver from `GET /api/nodes` (D3) |
| machine lists, Pipeline | jobs in `/api/state` | `GET /api/machines` (rows, facets, `queued` / `paused`) |
| Today | jobs in `/api/state` | `GET /api/summary` and `GET /api/machines?state=…&page_size=…` |
| waves | jobs in `/api/state` | `GET /api/waves` (counts and state per wave) and `/api/machines?wave=…` |
| a few named jobs | `/api/state` | `/api/state?slim=1&ids=…` |
| first copy or copying again, the six steps, "last copy at" | `passes` of each job | `ok_copies`, `last_pass` (its `ok`, `final`, `paused`), `last_ok_pass` |
| change marks (redraw when something moved) | `passes.length`, `log.length` | `pass_count`, `log_lines` (or the event stream's `logs`) |
| after sending a batch | `/api/state` again | `POST /api/jobs/batch?rows=1`, then `GET /api/jobs/batch/{id}?rows=1` until it is done |
| "no longer listed" on a row | `origin.gone` of the job | `origin_gone` of the row |

After these, no page needs the full state. Measured at 20,000 machines
(the scale fill of the tests): a sign-in that fetches `/api/me`,
`/api/capabilities`, `/api/state?jobs=0`, `/api/summary`, `/api/waves`
and one page of `/api/machines` moves about 3.5 MB (the shell: nodes
not in a job 1.9 MB, connections 1.4 MB, destinations 0.2 MB; the page
45 KB; the rest under 2 KB) instead of 242 MB for `/api/state` (1.2 s on
the manager alone, 4 s in the console's sign-in), or 54 MB for
`/api/state?slim=1`.

The full `/api/state` stays for admins until the console no longer needs
it.

---

## Accounts: named sign-ins with roles and scopes

The admin token (`Authorization: Bearer <admin token>`) and the console
password stay as they are: the **break-glass** account, actor `admin` in
the audit record, never limited. Named accounts are added by it (or by an
account with role `admin`).

### The account

```json
{"name": "noi", "role": "operator", "disabled": false, "created": "…", "created_by": "admin",
 "scope": {"connections": ["vc-bkk"], "destinations": ["hci-a"], "tenants": ["scp-demo/tenant-one"],
           "waves": ["w-finance"], "add_sources": true}}
```

- `role`: `admin` (everything, accounts included; `scope` is ignored),
  `operator` (sees and acts within its scope), `read-only` (sees within its
  scope, changes nothing).
- `scope`, each a list; `"*"` = all of that kind, empty = none:
  - `connections`: the source connections whose VMs it sees and adds;
  - `destinations`: the destinations its machines may go to;
  - `tenants`: SCP tenants, `"<scp connection>/<tenant id or name>"`;
    `"<scp>/admin"` is the no-tenant case, `"<scp>/*"` every tenant of
    that SCP. A job with an SCP target is allowed by its tenant (its HCI
    destination need not be listed);
  - `waves`: narrows: a machine in a wave is in scope only when the wave
    is listed (when the account has any); it never grants by itself;
  - `add_sources`: it may add its own source connections (and they are in
    its scope from then on: the connection's `account` is the account).
- **One scope rule (round 10), for seeing and for acting alike**: a
  machine is inside an account's scope only when BOTH
  - its **source side** is inside: its source connection is granted to the
    account or was added by it (`add_sources`); an agent source (no
    connection) only when the account created the job (the job's
    `account`); AND
  - its **destination side** is inside: the destination, or for an SCP
    target the tenant. A machine with no destination yet is decided by its
    source side alone;
  - and a wave scope only narrows further: it never grants.

  A destination alone, or a connection alone, therefore shows the machines
  that are inside on the other side too, not every machine that touches
  it. The job bundle (`/api/jobs/{id}/bundle`) for a limited account holds
  only the connections in its scope and only this job's own events (no
  manager-wide tail); `/api/bundle` (the whole manager, with every machine's
  copy log of the last 24 hours) is admin only.
  Lists
  are filtered by the manager (`/api/machines`, `/api/summary`,
  `/api/waves`, connections, batches); a machine outside the scope answers
  `404` as if it did not exist.
- What an **operator** may **use**: create jobs and batches from a source
  in scope to a destination or tenant in scope (wave in scope when one is
  named), run job actions and `/api/machines/act` on machines it sees, the
  actions of waves in scope, `POST /api/mappings/resolve`. Everything else
  (settings, destinations, mappings, waves themselves, connections other
  than its own sources, accounts, backup, restore) is `admin` only: `403`
  with `"your account noi (operator) may not …"`.
- `/api/state` is for `admin` and break-glass only. An account's console
  reads `/api/machines`, `/api/summary`, `/api/waves`, `GET
  /api/connections` → `{"connections": [...]}` and `GET /api/jobs/{id}`,
  and listens to `/api/events` (it carries no data, only "changed": the
  page then reads its lists again).
- Filtered for an account: `/api/waves` and the summary's `waves` (its
  waves only), the summary's `signin` (its connections) and `capacity`
  (its destinations). `POST /api/mappings/resolve`: sources and
  connections outside its scope are "no such source", a target outside it
  is a problem of that item ("your account … may not migrate to …"), a
  wave outside it is `400`, and draft `mappings` are `403`.
- Read-only and operator accounts may `GET`: `/api/me`, `/api/events`, `/api/machines`,
  `/api/summary`, `/api/waves[/{name in scope}]`, `/api/connections`,
  `/api/jobs/{id in scope}`, `/api/jobs/batch[/{id}]` (theirs, or of a
  connection in scope), `/api/capabilities`, and
  `/api/connections/{name}/vms|tree` of a connection in scope or added by
  the account. `/api/state` (every form) is for admins. Anything else
  answers `403`.

### Calls

- `POST /api/login` `{"name", "password"}` → `{"token", "expires",
  "account": {...}}`. Then `Authorization: Bearer <token>` (and
  `X-Hcimig: 1` on changes, as always). Sessions last 12 hours, live in
  memory (a restart signs everybody out) and end at `POST /api/logout`.
  Five wrong passwords for a name: refused for a minute.
- The sign-in also sets the cookie `hcimig_account` (HttpOnly, Secure,
  SameSite=Strict, the same 12 h; round 5): it is the same session as the
  token, so `/api/events` and plain download links work in a browser. It
  ends with the session (logout, expiry, 2 h idle, revoke); logout clears
  it. Changes still need `X-Hcimig: 1`.
- `GET /api/me` → `{"actor", "role", "scope", "break_glass": bool,
  "accounts": bool, "abilities": [...]}` (round 5). `accounts`: named
  accounts exist (also in `GET /api/auth` as `accounts`, before sign-in:
  show the name field on the sign-in page only then). `abilities`: what
  this caller may do; the console offers only those. Names: `view`,
  `password.own`, `jobs.create`, `jobs.act`, `jobs.target`, `batch`,
  `resolve`, `plans` (import a list of machines and apply it, see
  "Planning from a list"), `waves.act` (operator with waves in scope),
  `sources.add` (operator with "may add own sources"), and admin only:
  `jobs.takeover`, `mappings.edit`, `destinations.edit`,
  `connections.edit`, `scp.edit`, `settings`, `network`, `accounts`,
  `audit`, `archive`, `backup`, `restore`. Read-only: `view`,
  `password.own`. Names are only added.
- Operators read `GET /api/connections/{name}/vms` and `/tree` of the
  connections in their scope and of those they added themselves (their
  `account`); another connection is `404`.
- `GET /api/accounts`, `POST /api/accounts` `{"name", "role", "scope",
  "password"}`, `PUT /api/accounts/{name}` (role, scope, disabled; a
  password only when given), `DELETE /api/accounts/{name}` (its sessions
  end). Passwords: at least 12 characters; stored as PBKDF2-SHA256
  (210 000 rounds, 16-byte salt), compared in constant time; never
  returned.
- Changes, in jobs, batches, connections: `account` names the account that
  made them (absent: admin).
- Audit: every entry's `actor` is the account's name (`admin` for the
  break-glass account); account changes are `account.create`,
  `account.change`, `account.remove`, sign-ins `account.login` (refusals
  too, with the reason).

---

## The manager's network, and names that cannot be looked up

### `/api/manager/network` (admin only)

On a manager started from the hcimig boot image (elsewhere: `409`, the
operating system's to set). The same settings as keys 1 and 2 of its
console screen.

- `GET` → `{"managed", "settings": {"net": "static"|"dhcp", "ip", "gw",
  "dns", "nic"}, "addresses": [{"nic", "mac", "addr"}], "gateway",
  "dns": [servers in use], "kept": bool (a data disk keeps it after a
  restart), "pending": {"settings", "rolls_back_at"}?}`.
- `PUT` `{"net"?, "ip"?: "192.0.2.50/24", "gw"?, "dns"?: "192.0.2.53
  192.0.2.54", "nic"?}`: on a static address only what is given changes
  (`{"dns": "..."}` sets just the DNS server). With `"net": "dhcp"` the DNS
  server comes from DHCP (`dns` refused). Applied at once →
  `{"applied", "rolls_back_at", "confirm"}`; **rolled back after 60 s**
  unless `POST /api/manager/network/confirm` arrives (at the new address
  if the address changed) → `{"ok", "kept"}`. Confirmed settings are
  written to the data disk as the console screen writes them, so they
  hold after a restart and with a newer image. One change at a time
  (`409`). Audited: `manager.network.set|confirm|rollback`.
- CLI: `hcimig ctl network` shows; `hcimig ctl network --dns "D1 D2"`,
  `--ip A/P --gw G`, `--dhcp` changes and confirms (trying the new address
  first).

### Sign-in failures in one sentence

When adding a connection (any kind), checking a connection or a
destination (the failed check's `detail`), or reading SCP (pools,
tenants, groups, networks) fails because a name cannot be looked up, the
answer is: "this manager cannot look up names (no DNS
server is set, or it does not answer): set one in the manager's network
settings (…), or use the address instead of the name"; a name the DNS
server does not know: "the DNS server of this manager does not know the
name <name>: …". When the URL is an address and the server closes the
connection (EOF, reset): "<address> did not answer on its address; if it
is behind a proxy it may only answer under its name: use the name (and
make sure this manager can look names up), or give the name as
server_name on the connection". The system's own error is in the log at
debug level.

- SCP connections take `"server_name"` (a host name): sent as the TLS
  server name and the `Host` header when the URL is an address (sites
  without DNS). The certificate is pinned as before.

---

## Collector updates and running copies; passes whose reader is gone

### One gate between a collector's update and its readers' copies

- While an update of a collector runs, a copy of a machine read through
  it does not start: `detail` "waits: the collector <name> of <connection>
  is being updated (step upload); the copy starts after it, at the latest
  at HH:MM on the old collector". After 10 minutes it starts on the old
  collector and the update is put off.
- A cutover never waits for an update that has not touched the collector
  VM yet: the update is put off. Once the update has removed the old
  collector VM, a cutover asked for becomes a cutover planned for now
  (`cutover_plan`, log "the cutover waits: …"): it starts by itself when
  the collector is back (and is dropped, as every planned cutover, an hour
  after its time).
- The update does not touch the collector VM while a copy of its readers
  runs, a cutover runs, or a cutover is planned within the next 30
  minutes; it is put off instead (the new ISO is deleted, nothing else
  changes; the automatic update tries again 15 minutes later at the
  earliest).
- **Asked by a person (round 7): update and removal.**
  `POST /api/connections/{c}/collector/update {"wait": bool, "force": bool}`
  (`interrupt` is the older name of `force`) and
  `DELETE /api/connections/{c}/collector[?wait=1|?force=1]`. While copies
  of its readers run, a cutover runs, or one is planned within 30 minutes:
  - neither: refused. Copies: `409 {"code": "busy", "jobs": [names], "job":
    first, "error": "2 copies run through this collector (web01, db02): it
    is updated when they end; say --force to interrupt them now"}`. A
    cutover: `400` "not now: the cutover of X is planned for 22:30, and a
    cutover goes first; say --wait to have it updated after that".
  - `wait`: `200 {"ok": true, "pending": true}`; the collector shows
    `pending: {"action": "update"|"remove", "asked", "why"}`, the manager
    does it by itself when nothing holds it back. New copies through the
    collector wait meanwhile, for at most 10 minutes after the request
    (`detail` "waits: the collector X of C is to be updated when the copies
    through it end; this copy starts at the latest at HH:MM"); cutovers
    never wait.
  - `force`: goes ahead over running copies (they fail and are retried by
    themselves once the collector is back); never over a cutover.
  Both are in the audit (`collector.update`, `collector.remove` with
  `force`, `wait`, `pending`). The console's Update should send `wait` by
  default and `force` only after a second confirmation.

### A pass whose reader is gone ends by itself

A running pass (`syncing`, `cutover` before the guest adaptation) is
ended as failed by the manager when:

- its reader enrolls again (its program started anew): "the reader was
  restarted while the pass ran (it enrolled again from <address>) …";
- the new VM's receiver says its session ended (failed or idle, after the
  pass started) and the reader has sent no progress for 4 times the longest
  pause between its reports in this pass (2 to 15 minutes): "the copy
  stopped: the new VM ended its session (<its error>) and the reader has
  sent nothing for <time>".

When the cause is the connection, the automatic tries start the pass again
(1, 2, 5, 10, 15 minutes; each in the trail as `pass.retry`). A cutover's
final pass is resumed the same way, and the job's log says "the cutover's
final pass is started again by itself at HH:MM: nothing was switched, the
guest was not adapted yet". Once the receiver adapts the guest
(`finalizing`, `finalized`), nothing here acts. Trail step: `pass.lost`.

---

## A job's target after creation

- `PUT /api/jobs/{id}/target` with a target (the shape of `target` in
  `POST /api/jobs`: `destination`, `datastore`, `cards`, or `pool`,
  `tenant`, `group`, `create_group`, `storage_class`, `scp`) →
  `{"id", "destination", "target"}`. Checked as at creation (mapping
  order, the wave's target, tenant, networks, storage class, SCP quota,
  the account's scope). Allowed until the cutover starts (`409`-like `400`
  "the cutover has started or is over" after). Once the new VM exists its
  destination, datastore and (for a non-SCP target) its networks stay;
  what the hand-over to SCP does may still change. A different
  `datastore` is then refused, also from "as the destination" ("the new
  VM already exists on datastore X, and hcimig does not move it: …"); a
  target without `datastore` keeps the VM's own. With `?remake=1` the
  target is checked as for a machine without a VM, then the new VM
  hcimig made is deleted with its disks and the job is `new` again with
  the new target (its copies are gone, a planned cutover is dropped; with
  "Save and start" the VM is made again by itself). `400` while a copy
  runs, for a VM a person made by hand, and when the platform refuses the
  deletion ("so nothing was changed"). The job's `made`
  (`{at, storage, networks}`) says what the VM was made with: the
  machine's own datastore and per-card networks, or the destination's
  settings of that moment; `storage` is empty when the destination chose. Audited `job.target`;
  the job's log says what changed.
- `POST /api/jobs/{id}/settings?arg=<JSON>`: a machine's settings after
  its set-up. `arg` is a JSON object with only what changes:
  `limit_mbps` (0 = no limit), `path` (`auto`, `direct`, `relay`),
  `freeze` (true is not set, and the record says so, for a source hcimig
  cannot pause: anything but a Linux machine with the agent and a VMware
  VM), `pause_hold` (true or false, the job param of the same name
  as `on`/`off`; `400` unless the source is a Linux machine with the
  agent on its own system), `stop_services` (a list of service names, or
  one string of them; `[]` for none; the job param of the same name; `400`
  for a name that is not a service's name and for a source that is not a
  Windows machine with the agent on its own system; the source then says
  in the job's record, step `source.services`, whether it has services of
  these names), `shadow_set` (true or false, the job param `shadow_set`
  as `on`/`off`), `start_destination`, `keep_agent`, `keep_mac`, `virtio`
  (capability `settings.virtio`: false keeps the new VM on an IDE disk
  after the cutover, true is the normal rule; the same choice as action
  `virtio`), `nutanix_pd` (a VM read from a Nutanix cluster only: `"auto"`,
  `"existing"` or `"off"`, the job param of the same name; `"off"` goes
  back to comparing whole disks and has the next copy remove the domain
  hcimig added), and, until
  the new VM is made, `cpus` and `memory_mb` (the size it is made with;
  memory is rounded up to a multiple of 512 MB) and `tpm` (`"source"`,
  `"on"` or `"off"`, the job param of the same name, `"source"` being no
  param; the job's `spec.tpm` follows it; `400` once the new VM is made). Everything is
  checked before anything is changed; a change holds from the next copy
  (a copy that runs goes on as it started). `400` once the cutover has
  started ("these settings cannot change any more"), for an unknown key
  (the disks to copy are fixed at the set-up), and for
  `keep_mac` on a VM a person made by hand. The job's log says what
  changed (step `job.option`); audited `job.settings`. Also
  `/api/machines/act` action `settings` with `arg` as an object, for many
  machines at once (e.g. one speed limit for a wave). Capability
  `jobs.settings`.
- `/api/machines/act` action `set-target`, `arg`: the target as a JSON
  **object** (`"arg": {"destination": "hci-a", "datastore": "DS2"}`).
  A string holding that JSON is still accepted. Every other action's
  `arg` is a string.
- `/api/machines/act` action `apply-rules` (no `arg`; capability
  `machines.apply-rules`): places each machine again by the mapping
  rules as they are now (its wave's target and the defaults included).
  Only a job the rules placed (`target.rule` set and not `"given"`) and
  only until its new VM is made; the others are in `refused` with the
  reason ("where this machine goes was chosen for it, not by a rule: …",
  "its new VM … already exists: …"). A `done` item whose place did not
  change carries `"note": "unchanged"`. The job's log says which rule
  places it now. Rows of `GET /api/machines` carry `rule` (the rule's
  name), which is also a filter and a facet.
- CLI: `hcimig ctl target <job> --pool P --tenant T --vm-group G --network
  vpc:SUBNET=IP,classic:SWITCH [--storage-class C]`, or `--destination D
  [--datastore S]`. The same flags on `ctl create` and `ctl batch` send
  the target at creation, and on `ctl act set-target --ids … --yes` (or a
  filter) the target for many jobs (sent as the `arg` object).

---

## Time zone of job names

The manager names jobs that are created without a `name`:
`mig_<source>_<YYYYMMDD-HHMM>`. The time is in:

1. the zone set in Settings: `POST /api/options {"time_zone":
   "Asia/Bangkok"}` (an IANA name, or an offset such as `+07:00`; `""`
   goes back to rule 2; `400` for anything else; shown in `options`);
2. otherwise the zone of whoever asks: the header `X-Hcimig-TZ` (same
   forms) on `POST /api/jobs` and `POST /api/jobs/batch`. The CLI sends
   its computer's zone with every call and no longer names jobs itself;
   **the console should send the browser's zone**
   (`Intl.DateTimeFormat().resolvedOptions().timeZone`);
3. otherwise UTC (the manager VM's own clock).

## A job's token

`GET /api/jobs/{id}`, `/api/state` (both forms), `/api/machines` and the
diagnostics bundle do not contain the job's `token`: only the job's own
nodes use it, and they get it in their commands. It is in `state.json`
and therefore in a backup (`GET /api/backup`): a restored manager needs it
for the receivers and readers bound to its jobs. A backup is to be kept
like a password.

## Capabilities: is this manager older? (round 5)

### GET /api/capabilities

Any signed-in caller (every role). No lock, no state: cheap enough to ask
once per console load or CLI run. **One shape**, this one; `version` and
`release` are the same value (both kept: the console reads `version`).
Consoles should not read boolean keys: there are none.

```json
{"release": "0.9.34", "version": "0.9.34", "api": 5,
 "features": ["accounts", "archive", "backup", "batch", "batch.selects", "capabilities", "connections.server-name",
              "connections.tree", "connections.tree.folder", "connections.vms", "jobs.target", "jobs.time-zone",
              "machines", "machines.act", "machines.act.operations", "machines.pipeline", "manager.network",
              "mappings", "mappings.resolve", "mappings.resolve.networks", "mappings.scp-ids", "scp",
              "scp.tenants.quota", "state.slim", "state.lean", "audit", "audit.filters", "accounts.cookie",
              "me.abilities", "act.target-object", "connections.inventory.own", "summary", "waves", "plans"]}
```

(The order of `features` means nothing; test with "contains".)

- `404` here: a manager from before round 5. Say once "this manager is
  older (release X): some views are not available" (the release is in
  `/api/state` `options.version`, or `/api/manager`), and hide what needs
  the missing families, instead of failing call by call.
- `features`: one name per endpoint family or change of shape; names are
  only added, never renamed. `api` goes up by one with each round of
  changes to this contract (5 = this round).

| feature | what it covers |
|---|---|
| `app-groups` | F.1: `/api/app-groups`, the job fields `app_group`, `app_tier`, `group_wait`, the action `set-app-group`, `/api/summary` `app_groups_held` |
| `machines.pipeline` | C1 Pipeline fields and the `queued` / `paused` filters |
| `batch.selects` | D1 / E `selects` (several scopes) |
| `connections.tree.folder` | C3 tree `?by=folder` |
| `mappings.resolve.networks` | E dry run `networks` per card |
| `scp.tenants.quota` | H tenant rows with `quota` |
| `machines.act.operations` | D2 `handover` as an operation |
| `plans` | Planning from a list: `/api/plans`, `job.plan` |
| `machines.apply-rules` | act `apply-rules`; `rule` in the rows, as a filter and a facet |
| `machines.plan` | `plan` in the rows, as a filter and a facet; `plans` in the summary; `plan_waiting` / `plan_missed` in a wave's counts |
| `mappings.scp-ids` | E rule targets stored by id, `scp` required with several SCPs |
| `state.lean` | `/api/state?jobs=0`, `?ids=`; `GET /api/jobs/{id}` with `failed_step`, `adapting`, `cutover_forecast` |
| `audit` / `audit.filters` | the audit; `actor`, `action_prefix`, `since`, `until`, `before`, `next_before` |
| `accounts.cookie` | the account sign-in sets `hcimig_account` |
| `me.abilities` | `/api/me` `accounts`, `abilities`; `/api/auth` `accounts` |
| `act.target-object` | `set-target` `arg` as an object |
| `connections.inventory.own` | operators read vms / tree of connections in scope or their own |
| `jobs.plain-disks` | software RAID as plain disks, below |

### Software RAID as plain disks (`jobs.plain-disks`)

- A source's `machine` may carry `plain`: what its reader can turn.
  `{"disks": [...], "changes": [{"set": "md RAID set md0 (raid1)", "disk": "md0", "size": 2146435072, "from": ["vdb1", "vdc1"], "note": "…"}], "dropped": ["vdb", "vdc"], "kept": [{"set": "…", "why": "…"}]}`.
  `disks` is the whole disk list in that case (a disk that was a set has
  `plain: {"kind": "md", "dev": "/dev/md0", …}`; a disk with members left
  empty has `blank`). `machine.disks` stays the disks as they are. No
  `plain`, or no `changes`: nothing to choose.
- `POST /api/jobs` takes `raid_as_is` (boolean). Left out or `false`, and
  the source has `plain.changes`: the job turns the sets (`plain_disks:
  true`, `plain_changes`, `plain_dropped` on the job; `spec.disk_mb` from
  `plain.disks`), and `disks`, when given, names disks of `plain.disks`
  (`400` with the list to choose from otherwise). `true`: the disks are
  copied as they are and the job keeps `raid_as_is`. Fixed when the
  machine is set up: to change it, remove the machine and set it up again.
- A console shows the choice only when `plain.changes` is not empty.
- A job that turns sets also keeps `plain_ids`: each plain disk's name in
  this migration and the set's own id (md: its UUID) as it was when the
  machine was set up, for the sets whose id the reader could tell
  (`{"md127": "0252…"}`). The order of a copy carries it, and the reader
  follows each set by its id: Linux numbers sets without a number of
  their own anew at every start, so after a restart of the source the
  name `md127` may belong to another set. The job's names stay; its record
  says once that the system numbers the sets otherwise now. A reader or
  manager that does not know the field reads by name, as before.

## Sign-ins and sessions (round 5 hardening)

See `docs/security.md` for what is stored where and who may do what.

- `POST /api/me/password` `{"current": "…", "new": "…"}` (any named
  account): changes its own password (at least 12 characters). Answer
  `{"ok": true, "signed_out": 2}`: the account's other sessions end, this
  one stays. A wrong `current` is `400` `{"code": "wrong_current"}` and
  counts as a failed sign-in of the address. The break-glass sign-in keeps
  using `POST /api/password`.
- `GET /api/accounts` gives each account's `sessions`: how many of its
  sign-ins are open now (left out when none; capability
  `accounts.sessions`).
- `POST /api/accounts/{name}/signout` (admin): ends every session of that
  account; `{"ok": true, "signed_out": 3}`. Disabling or deleting an
  account, or an admin setting its password, does the same.
- A named account's session ends 12 h after the sign-in or after **2 h
  unused** (new). Then `401`: sign in again.
- Wrong sign-ins slow down **per address** as well as per name: 5 free,
  then `429` with `Retry-After` doubling from 2 s to 15 min. An unknown
  name answers exactly like a wrong password.
- The audit has every sign-in and failure: `account.login` (named),
  `console.login` (console password or admin token), with the address.
- `POST /api/jobs/{id}/takeover` is admin only (an operator gets `403`).
- `GET /api/backup` (admin only, as before) has a `notice` field saying
  what the file holds ("This file holds every job's token …; only an admin
  may download it."), longer when the kept sign-ins are in it. Show it
  before the download.
- `PUT /api/manager/network`: `nic` must be a plain interface name
  (letters, digits, `.`, `_`, `-`, at most 15) of this computer.

## Who a node is (round 10)

What a machine may enrol as, and what changed for the console:

- `POST /api/node/register` with the **enrollment secret** creates an
  `agent` (a source) or a `receiver` (a new VM) only. A `collector` or a
  `hyperv-host` is refused (`code-required`).
- A **collector** enrolls with the join code the manager made for it when it
  deployed it (also on this site now, not only at another site): one use,
  built into the collector's own ISO, valid only for a collector of that
  name (`JoinCode.collector`), and good again for the same node after a
  restart (`rejoin`). A collector code an admin makes by hand admits one
  collector; it is never given an existing collector's connection.
- A **Hyper-V host** enrolls with a join code made for a Hyper-V host.
  `GET /api/enroll`: `hyperv` (the command) now carries such a code, and
  `hyperv_code` {`id`, `expires`} names it (one use, 24 h; once used, the
  next `GET /api/enroll` shows a new one). The other commands still carry
  the enrollment secret. At another site, a join code made `for: "hyperv"`.
- A node's `kind` is fixed at its first enrolment, and the name of a
  collector or Hyper-V host too. Enrolling again as another kind or name is
  refused (`identity`) and audited (`node.refused`, actor `node`).
- A new collector or Hyper-V host may not take the name of one that is
  reporting (unless its code was made for that collector: an update).
- A node found again without its secret (it restarted) is taken back, while
  it is live or in a job, only from the network (/24, /64) it reported
  from; otherwise refused and audited. Taken back: audited `node.reclaimed`.
- A new VM is bound to its job once. A later claim (another machine naming
  the MACs of a bound VM, or the same name from another network) is
  refused, audited, written to the job's log (step `bind.claimed`) and kept
  on the job as `claimed` {`at`, `from`, `name`, `macs`}. The machine row
  is then a problem with cause `vm-claimed:<address>` until the job is done.
- A poll that was waiting when its node enrolled again gets nothing queued
  after that (401 `unknown node: enroll again`).

## Install codes, the new VMs' key, two machines for one new VM (round 11)

This replaces the round 10 rules above where they differ. See
`docs/security.md` §6 for what each credential may do.

- `GET /api/enroll[?valid=24h|7d|30d]` (admin, and operators for their own
  scope): the commands carry an **install code** made for the caller
  (agents only, any number of machines, in the caller's source scope). The
  caller's current code is reused while it has at least half its life
  left. New in the answer: `install_code` {`id`, `expires`, `valid`,
  `valid_choices` ["24h","7d","30d"], `uses`, `account`}. Gone from the
  answer: `enroll` (the old secret). Default `24h`; anything else is `400`.
  Console: one "Valid for" choice next to the command (24 hours / 7 days /
  30 days) and the line "works until <expires>".
- An expired or revoked code: the register call answers `401` with one
  sentence (English, then Thai) naming the console's address; the agent
  prints it and exits with status 3. Audited `node.refused`.
- `POST /api/enroll/renew[?upload=now]` (admin): a new generation of the
  new VMs' key. Answer `{"gen": N, "destinations": [{"destination",
  "image_before", "image", "done"}]}`, `done` one of `next-vm` (the new
  image goes up at the destination's next new VM), `uploading` (with
  `upload=now`, a few destinations at a time; an SCP destination's image
  goes into SCP for its resource pool, and its check line "Boot image in
  SCP" says the result), `manual` (hand-made VMs get
  a job code instead). New VMs already created keep working. The key also
  renews by itself every 30 days. CLI: `hcimig ctl enroll renew [now]`.
- `GET /dl/site.iso`: always the image for powered-off **sources** (any
  `mode` asked for gives that), with a source code valid 30 days in the
  caller's scope; headers `X-Hcimig-Code-Expires`, `X-Hcimig-Code-Id`.
  `?job=ID`: the image for the hand-made new VM of that job (manual
  destination), with a one-use code for that job's new VM only. The image a
  destination boots new VMs from is never downloadable. Network settings
  for the image itself, all optional: `ip` (address/prefix), `gw`, `dns`,
  `nic` (name, pattern or MAC), `vlan` (1 to 4094), `bond` (two or more
  card names, or a pattern), `bond_mode` (`lacp` or `backup`, only with
  `bond`). A value the image would not use answers 400 and makes no code.
- `GET /api/summary`: `notices` [{`id`, `text`, `text_th`, `until`}]: after
  the upgrade, `legacy-install` says until when install commands copied
  before it still work (7 days).
- `POST /api/node/role` answers an HCI source VM with `enroll`: the
  one-use agent code it enrols with. Given **once per source record**, and
  only while the manager waits for that VM (`preparing`/`starting`, no node
  reads it yet). A second ask with its MACs answers `hold` with "the
  manager gives the VM X its code once, and …; if this VM was restarted,
  put it back on its card in the console and add it again" (trace step
  `hci-source.role-refused`).
- A second machine that enrols from the boot image with the MACs of an
  HCI source VM another node already reads is refused (register answers
  the error "the HCI VM X is already read by the source "Y" (id …): …";
  trace step `hci-source.second-node` names both nodes); the record keeps
  its node.
- `POST /api/jobs/{id}/bind?arg=<receiver id>` is refused (`400`) when
  that new VM belongs to another job (bound to it, or made for it): "that
  new VM belongs to <job>: release it there first". An operator gets
  `403` "your account X may not use that new VM: it belongs to a machine
  outside your scope" when that job is outside the account's scope.
- Two machines for one new VM: the job keeps `claimed` (as in round 10)
  and now **pauses**: a copy under way stops, queued and planned copies do
  not start (error "Two machines claim to be the new VM of this
  migration…"). Actions (`POST /api/jobs/{id}/{action}`): `claim-keep`
  (keep the one that reported first; copies may start again) and
  `claim-recreate` (the new VM is deleted on the destination and created
  again, with new MAC addresses; HCI destinations; for a manual destination
  the answer says what to do by hand). Step `bind.claimed` carries the
  text in English and Thai (`text_th`).
- `GET /api/wan/codes` (admin, Settings): lists the install, source-image,
  job and HCI-source codes too (`for`: `agent`, `source-iso`, `receiver`,
  `hci-source`), with `account` and `job`; `DELETE` revokes as before.
- Nodes carry `account` (the account whose install code enrolled them);
  jobs carry `image_gen` and `boot_image`.
- The manager's image list (`GET /api/manager`): an image is `removable`
  only when no destination uses it and no unfinished job's new VM was
  created with it.
- `hcimig agent --manager …` leaves a service (see operations.md); new
  flags `--foreground` (run in the terminal, install nothing) and
  `--node-file` (set by the service).

## Round 11, from the lab runs (addendum 2)

- **Guest tools after a cutover (J)**: `tools` on the job is what the
  platform reports, with no deadline: `waiting` ("not reported yet"),
  `running` (with `tools_seen`; the job log says "the new VM started its
  system"), `not-known` (a platform without such a call, e.g. SCP),
  `vm-gone`. After 20 minutes the job log says once what to look at (the
  VM's console) and the state stays `waiting`. Older jobs' `missing` /
  `unknown` become `waiting`. Asked one stream per destination, more and
  more rarely (30 s, 2 min, 10 min, 30 min), stopped after 14 days.
- **SCP switch to disk (K)**: the firmware the record names
  (`advance_param.bios`) is sent back and read back; a change is an error
  before the VM is started. A record without it: not known (not run on SCP).
- **Compare-everything copy of a running agent source (L)**: per disk
  `written_during` (blocks written while the copy ran, named by the record
  asked again after the read: sent, not a miss); on the pass
  `written_during` and the job step `source.written-during` (info). Only
  `record_missed` raises `source.record-missed`.
- **Agents update themselves (M)**: nodes carry `service` (runs as the
  service) and `updating` {`at`, `from`, `to`, `tries`, `error`}. Settings
  `agent_auto_update` (default on). A copy waits up to 10 minutes for an
  update under way (not a cutover); a copy on an older agent logs
  `pass.agent-older`.
- **The migrated copy (N)**: an agent that reports from a cut-over new VM
  (one of the MAC addresses the manager gave it) is refused
  (`migrated-copy`, audited `node.refused`). Not refused, because it cannot
  be the agent that came over with the disks: an agent enrolling there with
  an install command made after that cutover, the same node enrolling again
  later, a reader of the VM's platform, and the source boot image. Such a
  node carries `migrated_from` (the earlier job's id). While the attempt
  limiter holds that address off, its 429 answer keeps the reason.
- **A pass that stands still (O)**: the job carries `heard` {`source_at`,
  `session_ended`, `session_error`, `text`, `session_over`} after a minute
  without a progress report whose numbers moved; with `session_over` the
  row is a problem with cause `pass-session-ended`, and the pass is ended
  and started again by itself.
- **A copy that cannot reach its new VM** (since the build after release 141): the job
  carries `link_trouble` {`since`, `last`, `attempt`, `of`, `target`,
  `error`, `pass`, `wait_s`} from the reader's first warning that its
  connection to the new VM is refused or lost until the copy moves data
  again, the reader says "connected" or "reconnected", the pass ends well or
  a person stops it (since the build after release 142 a new pass, also the
  manager's automatic try, no longer clears it). `of` is 0 from an older
  reader; `pass` is the pass of the latest warning, `wait_s` the pause the
  reader announced before its next attempt. While that warning is younger
  than twice `wait_s` plus a minute (3 minutes without `wait_s`), the
  manager does not end the pass as lost. `moved_at`: when the copy last
  moved data (bytes read, compared or sent went up within one pass).

## Platform certificates: pinned on first use (round 10)

Every connection that signs in over HTTPS (vSphere/ESXi, HCI, Nutanix, SCP)
trusts exactly one certificate. Hyper-V hosts are not signed in to (the host
agent calls the manager), so there is nothing to pin there.

- `POST /api/connections` without `thumbprint`: the certificate the server
  shows now is pinned (its SHA-256 becomes `thumbprint`). With `thumbprint`
  (SHA-256, or SHA-1 for vSphere and Nutanix): that one. Entering the
  password again under the same name and address keeps the pin.
  The answer carries `certificate` (below).
- A connection added by an older release is pinned at the next start.
- `certificate` on the connection (`GET /api/connections[/{name}]`):
  `{sha256, by: first-use|given|accepted|renewed, at, ca, subject, issuer,
  not_after}`. `ca`: valid for the address under the system's certificate
  authorities when pinned. Show the fingerprint on the card.
- `certificate_changed` `{sha256, at, ca, subject, issuer, not_after}`: the
  server showed another certificate. Nothing is sent to it; a sign-in
  answers 400 "the certificate of <name> changed since it was added: it was
  SHA-256 …, it is now … (subject, issued by …). Nothing was sent to it. If
  the change is expected …, an admin accepts the new one on the
  connection's card; otherwise someone may be in between", and its check
  is `blocked` with the line `certificate` first.
- `sign_in_refused` `{at, last, retry_at, n, text}`: the platform refused
  the sign-in the manager holds (its own answer: vSphere `InvalidLogin`,
  Prism HTTP 401, HCI's refusal of the sign-in, SCP's refusal of a user
  name and password; never a server that does not answer, a certificate
  or a missing permission). `text` is the platform's words. Until
  `retry_at` the manager does not use that sign-in by itself (calls that
  need it answer "… refused the sign-in the manager holds … The manager
  does not try the old sign-in again before HH:MM, so that the account is
  not locked out"); one try after it clears the note or renews it (15
  minutes each time). A sign-in entered by a person is always tried and,
  when taken, clears the note. Machines read through the connection have
  the cause `connection-locked:<connection>`. An SCP signed in with an
  access key pair is not covered (its refusals are per call).
- `POST /api/connections/{name}/certificate` `{"accept": "<sha256>"}`
  (admin only): the certificate the server shows now becomes the pinned
  one, if it is the one given (409 otherwise: look again). Audited
  `connection.certificate-accepted` {from, to, subject, issuer}.
- When the pinned certificate and the new one were both CA-valid for the
  address, the new one is taken by itself and audited
  `connection.certificate-renewed` (actor `manager`): a CA certificate
  renewed needs nobody.

## Unreadable source ranges refuse the cutover (round 10)

A copy that cannot read part of the source sends zeros there and leaves no
memo (the next copy reads everything again). A **final pass** that meets
unreadable ranges now refuses the cutover before the guest is adapted:
nothing is switched, the source keeps running, the pass fails at step
`source.unreadable` with "N MiB of the source could not be read (disk D at
OFFSET, …): the cutover is refused …". It is not retried by itself.

- `job.unreadable` `{bytes, at, final, detail, accepted, accepted_at}`:
  set by any copy that met unreadable ranges, cleared by a later copy that
  read everything without one (not by a final pass).
- `POST /api/jobs/{id}/accept-unreadable?arg=yes|no` (operator in scope,
  audited as every job action): the next final pass goes on with zeros
  there (`Command.accept_unreadable`).
- `GET /api/jobs/{id}/cutover-check`: `unreadable` (the same object).
- Migration report: `unreadable` on the machine, a warning line, and the
  CSV columns `unreadable_bytes`, `unreadable_accepted`.
- The report says where a machine goes in SCP: resource pool, tenant, VM
  group and how the hand-over stands (at the cutover, running, done,
  failed). CSV columns, added at the end: `scp_pool`, `scp_tenant`,
  `scp_group`, `scp_handover` (`waiting`, `running`, `done`, `failed`;
  empty when not through SCP), `scp_handover_at`, `network`,
  `datastore`. Network and datastore are what the new VM was made with
  when that is known (the job's `made`), else the destination's setting.

Console: show `job.unreadable.detail` on the row and in the Cut over
dialog, with a "Go on with zeros there" choice that calls the action.

## CSV files (round 10)

Every cell of every CSV the manager or the CLI writes (migration report,
its CSV with one line per network card, `hcimig ctl machines --csv`) that
starts with `=`, `+`, `-`, `@`, a tab or a carriage return gets a leading
`'`, so that a spreadsheet does not read it as a formula.

## The hand-off record

What the teams that keep the CMDB, the firewall rules, the backup and the
monitoring need of a migrated machine, made from what the manager
recorded. It is in three places, and in no list and no state answer:

### `handoff` in GET /api/jobs/{id}?handoff=1

Only with `handoff=1`: without it the answer is what it was (the console
reads a few jobs at sign-in and does not need the record).

```json
"handoff": {
  "job": "a1b2c3d4e5", "machine": "mig_web01_20261202-0900", "state": "done", "wave": "w-finance",
  "source": {
    "name": "web01", "platform": "vsphere", "ref": "vm-42",
    "server_id": "0d5b7a2c-1111-4222-8333-444455556666",
    "vm_uuid": "5031aaaa-bbbb-cccc-dddd-eeeeffff0001", "bios_uuid": "4231aaaa-bbbb-cccc-dddd-eeeeffff0001",
    "site": "local", "connection": "vc-north", "datacenter": "DC One", "cluster": "Cluster-A",
    "host": "esx01.example", "folder": "Finance/Web",
    "cards": [{"card": 1, "name": "Network adapter 1", "mac": "00:50:56:00:00:01", "network": "VM Network", "addrs": ["192.0.2.10"]}],
    "notes": "Owner: finance", "attributes": {"owner": "finance"}, "tags": ["environment=production"],
    "after": "keep", "before_final": ""},
  "new_vm": {
    "id": "6095326346864", "name": "mig_web01_20261202-0900", "destination": "hci-a", "platform": "hci",
    "datastore": "ssd-01", "pool": "", "tenant": "", "group": "",
    "cards": [{"card": 1, "mac": "fe:fc:fe:00:00:01", "network": "Edge-1/vlan20", "mac_kept": false,
               "model": "virtio", "addrs": ["192.0.2.10/24"], "addrs_from": "guest"}],
    "other_addrs": [], "carried": []},
  "disks": [{"name": "Hard disk 1", "bytes": 64424509440, "bus": "virtio"}],
  "firmware": "bios",
  "cutover_at": "2026-12-02T12:01:04Z", "cutover_by": "somchai"
}
```

- `source.ref`: the platform's own reference of the VM: a vCenter's
  managed object id, the VM id of Hyper-V, the VM uuid of Nutanix, the id
  of SCP or HCI; absent for a machine read by an agent inside it.
  `server_id`, `vm_uuid`, `bios_uuid`, `notes`, `attributes`, `tags`: as
  in `origin` (section B).
- `source.cards` and `new_vm.cards`: card *n* of the source is card *n* of
  the new VM. `mac_kept`: the new card has the MAC address of the source's
  card of that number. `model`: `virtio` or `e1000` after the cutover,
  absent before. When the source is no longer known to the manager, its
  cards come from the new VM's specification and have no addresses.
- `new_vm.cards[].addrs` with `addrs_from`: `guest`, the new system said
  so in its first-start report (`env.addrs` of `POST /api/tools-report`),
  as `address/prefix`; or `platform`, the fixed address SCP gave the card
  at the hand-over. What the guest says replaces what the platform said.
  Absent until one of them said so: hcimig reads no addresses from the HCI
  platform. `other_addrs`: addresses the new system reported on something
  that is not one of the VM's cards. The job itself has them as
  `vm_addrs: [{"mac", "addrs", "from", "at"}]`.
- `disks[].bus`: what the disk is on after the cutover (`virtio`, `ide`);
  absent before. `cutover_at`: absent until the machine is cut over.
- `cutover_by`: who ordered the cutover: an account's name, `admin` for
  the administrator's token or password, `<name> (planned)` when it
  started by itself at the time that person had set with `cutover-at` (a
  wave's `plan-cutover` counts), `planned` when nobody is recorded (a plan
  made before this release). The job has `cutover_by` and
  `cutover_plan_by`.
- `source.after`: `keep` | `disconnect` | `shutdown`; `before_final`:
  `off` or `net-off` when the source was shut down or taken off the
  network before the final copy.
- `new_vm.carried`: what of the source's tags was written onto the new
  VM, in words (`"SCP tags: environment=production"`); the job has it as
  `carried`.

An archived machine keeps the record with its report.

### GET /api/migration-report

The migration report as one HTML page with no outside resource (it opens
offline and prints on A4). Query: `job=<id>` one machine; `wave=<name>`
or `app_group=<name>` the machines of a wave or an application group;
neither: all machines. `lang=en|th`; `tz=<minutes east of UTC>` for the
times; `customer=<name>` for the first line; `view=1` to show it in the
browser instead of downloading it.

A report of several machines is a first page (counts, what needs a
person, figures, sign lines), one line per machine, and then a page for
each machine that is not closed: cut over and not checked yet, in need
of a look, failed or held (at most 200 of them; the others are in the
list). `full=1` gives every machine its page; a full report of more than
200 machines is written to the response page by page.

Every statement on a machine's page has one of four states: checked,
done and not checked, needs a look, not checked. Those about the new
system come from the job's `check` (the check after the cutover); a job
without it has them as not checked. The machine's result is the CSV's
`result` column, below.

### GET /api/migration-report?format=csv

One line per machine. The last column is `result`: `checked`,
`not-checked-yet` or `needs-a-look` for a machine that is cut over
(state `done`), `went-back` for one that a person took back to its
source, and the machine's state for any other. A sheet
built on the columns before it keeps working.

The columns it had before stay where they were;
the record's columns follow them, in this order: `job_id`, `wave`,
`source_site`, `source_connection`, `source_server_id`, `source_ref`,
`source_vm_uuid`, `source_bios_uuid`, `source_datacenter`,
`source_cluster`, `source_host`, `source_folder`, `source_macs`,
`source_networks`, `source_ips`, `new_macs`, `new_networks`, `new_ips`,
`new_ips_from` (`guest` | `platform` | `adaptation`), `mac_kept` (`yes` | `no` | `some`), `firmware`, `disks`
(each `name bytes bus`), `cutover_by`, `source_after`,
`source_before_final`, `source_notes`, `source_attributes`
(`name=value`), `source_tags`, `carried_to_new_vm`, `disks_left_out`
(each `name bytes`: the disks not copied, as chosen or added to the source
after the machine was set up; after the cutover, as at its final copy). Several values in one
cell are joined with `"; "`. A machine archived before this release has
these cells empty. `result` follows them. New columns will again be added
at the end.

### GET /api/migration-report?format=csv&rows=cards

One line per network card, for firewall rules, DHCP reservations and IP
address management; `job=` and `wave=` as for the report; the file is
named `hcimig-cards-….csv`. Columns: `machine`, `job_id`, `wave`, `state`,
`card` (1, 2, … or `other` for `other_addrs`), `source_card`,
`source_mac`, `source_network`, `source_ips`, `new_vm`, `new_vm_id`,
`destination`, `new_mac`, `new_network`, `new_ips`, `new_ips_from`,
`mac_kept` (`yes` | `no`), `nic_model`, `cutover_at` (RFC 3339, UTC).
`hcimig ctl report --cards [--wave W] [-o FILE]` fetches it; `--csv
--wave W` the machines file of one wave.

### Source tags onto the new VM: `carry_tags`

`POST /api/options {"carry_tags": true}` (admin; default off, and
`GET /api/options` has the key only when it is on): after a hand-over to
SCP ended well, the source VM's tags (at most 20, each cut to 64
characters; first guesses) are put on the new VM as SCP tags, beside the
tags it has: a tag of that name in the VM's tenant or in the admin
project is used, else one is made (`GET` and `POST
/janus/20180725/servers/tags`), then one edit of the VM with nothing but
`tags` (`PUT /janus/20210725/servers/{id}`), and the VM is read back.
Trail step `scp.tags`. A failure is one line in the job's record and
changes nothing else: the hand-over is done, the tags are in the hand-off
record. **These SCP calls are written from SCP's OpenAPI document (6.10)
and were not run against a real SCP**, which is why the setting is off by
default. Custom attributes and notes are not written anywhere on the
destination, and nothing is written to an HCI VM.

## What a verify compares, and what it takes on the platform's word (round 10)

Areas the source platform calls unused (VMware's allocated-blocks list,
Nutanix, Hyper-V) are zeros on its word. Every copy reads a sample of them
anyway (the first 16 blocks, then one in 64); a copy that compares
everything (verify, the compare before a cutover) reads one in 8. One
sampled block holding data stops trusting the list for the machine.

- Each disk of a pass result: `unallocated` (blocks called unused),
  `unused_read` (of those, read and checked).
- Each pass (`job.passes[]`): `unused`, `unused_read` (bytes).
- The verify's line in the job log says: compared X with the source,
  differences repaired Y; of Z called unused, R read as a sample, Z−R taken
  on the platform's word as zeros.

## Small rules (round 10)

- `change-record` set to `trusted` (the job action, `params.change_record`
  at job or batch creation, `change_record` in `POST /api/options`) is for
  an admin only (`403` otherwise). Lowering it (`checked`, `off`,
  `default`) stays open to an operator in scope.
- The access log line names the account (`<account> POST /api/... -> 200`;
  `admin` for the break-glass sign-in, `unknown` before sign-in) and has an
  `actor` field.
- `GET /api/events` stays open for a named account (it closed at the first
  heartbeat); it closes when the session ends or the account is disabled.
- `GET /api/connections/{name}` answers a named account for a connection in
  its scope (was `404`).
- PowerShell literals built by hcimig double the typographic single quotes
  (U+2018 to U+201B) as well as `'`.

## Collector removal step (round 10)

While a collector's `state` is `removing`, its view (the connection's
`collector`) carries `step`:

- `stopping-readers`: the collector was told to stop its readers; the
  manager waits for a status after that order (up to the detach wait);
- `deleting-vm`: its VM is being powered off and deleted in vSphere (and
  its ISO file removed).

`step` is absent in every other state.

## A new VM started later than its cutover (round 10)

After a hand-over to SCP that failed, the job is `done` with
`scp.pending`; `handover` again or `start-anyway` starts the new VM later.
It holds the source as it was at its final copy. When that copy ended more
than 10 minutes before and the source still reports in, the job logs a
warning (step `cutover.final-age`, fields `final_end`, `age_s`) and
`detail` ends with "Note: the new VM holds the source as it was at its
final copy, … ago; … what it wrote since is not on the new VM". Nothing is
done to the source because of it.

## Free space of a Windows agent's volumes is not read

A Windows agent reads each NTFS volume through a VSS shadow copy and asks
that shadow copy for the volume's allocation bitmap. Clusters the file
system calls free are not read: their content does not matter (VSS does not
keep it stable from one shadow copy to the next) and they reach the new VM
as zeros. ReFS, FAT, a volume without a shadow copy, the partition table,
the EFI system partition and gaps between partitions are read as before.
This is not the platform's list of unused areas (`unallocated`,
`unused_read`): nothing is sampled and nothing is distrusted.

- Step `source.vss`: one line per volume, for example
  "C: NTFS 39.7 GiB, 8.2 GiB in use; 31.5 GiB of free space is not read",
  or "... read whole, free space included (reason)". Fields `volumes`
  (per volume: `name`, `fs`, `disk`, `size`, `used`, `free`, `not_read`,
  `why`) and `fs_free_not_read` (bytes, all volumes).
- Step `disk.send`: `fs_free_blocks`, `fs_free_bytes` (blocks wholly in
  free space: not read, compared as zeros). A block only partly free is
  read; its free bytes count as zeros on both sides.
- Each disk of a pass result: `fs_free` (blocks). Each pass
  (`job.passes[]`) and step `pass.done`: `fs_free` (bytes).
- The verify's line in the job log ends with "X of it is free space of the
  source's file system: compared as zeros, not read".

Console: a copy with `fs_free` says, next to `unused`, "X free space of the
source's file system: not read, zeros on the new VM".

### Page and hibernation files are not read either

The page files (root `pagefile.sys` and `swapfile.sys` of each such volume,
and any other page file on it that the registry names under `Session
Manager\Memory Management`, `ExistingPageFiles` / `PagingFiles`) and the
root `hiberfil.sys` are treated exactly like free space: VSS does not keep
their content, so it reads differently through each shadow copy with no
write recorded. Their clusters are taken from the shadow copy itself and
are not read; the files stay in the copied file system with zeros as
content, and Windows makes them anew at start. The one thing lost: a crash
dump that a blue screen left in the page file, not yet saved as
`MEMORY.DMP`. A file that is missing, cannot be opened on the shadow copy,
is resident or compressed, or gives any error is read as before; the step
says why, one line per file.

- Step `source.vss`: one line per volume, for example "C: page file and
  hibernation file: 1.4 GiB in 1 file(s) not read (pagefile.sys 1.4 GiB);
  they are zeros on the new VM and Windows makes them anew. A crash dump
  that a blue screen left in the page file is not carried over". Per volume
  in `volumes`: `files` (`name`, `bytes`) and `files_not_read` (bytes; not
  part of `free` or `not_read`). On the step: `fs_files_not_read` (bytes,
  all volumes).
- Step `disk.send`: `fs_files_blocks`, `fs_files_bytes` (blocks not read
  that hold bytes of these files, and those bytes). `fs_free_blocks` counts
  only blocks with no such bytes; `fs_free_bytes` is the free-space bytes
  of all blocks not read.
- Each disk of a pass result: `fs_files` (blocks; `fs_free` + `fs_files`
  are all blocks not read for the file system's sake). Each pass and step
  `pass.done`: `fs_files` (bytes). The verify's line adds "X of it holds the
  source's page and hibernation files: compared as zeros, not read".

### Naming what holds blocks the record missed

When blocks differ outside the areas the source's record reports, a
Windows agent asks the shadow copy which files hold them
(`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, Windows 7 / 2008 R2 and later; the
first 32 such blocks, one cluster each). The warning then ends with
"(they lie in: \pagefile.sys, \Windows\…)" and carries `owners` (at most 8
distinct paths, each cut to its last 160 bytes). This is in the `disk.send`
events "check block(s) outside the reported areas differ" and "... but N
of the checked blocks outside them differ", in `source.record-wrong`, and
in a `disk.send` warning after a compare-everything copy that counted
`record_missed`. Older Windows, other sources and any error: no names, no
failure.

## Reports from inside the machines: guest tools and agent installs

What happens inside a guest reports back to the manager, successes as
well as failures, with a record of the system it happened on. It lands in
the job's or node's trail, in the job and node objects, and in
`os-results.jsonl` of the support bundles. Reporting never holds up or
fails an install: every send is bounded, and a report that cannot be sent
changes nothing but a line in the local log.

### POST /api/tools-report (no sign-in; the job's tools report code)

At a cutover that may schedule the platform's guest tools, the manager
issues a **tools report code** for that one job and gives it to the
adaptation, which leaves it next to the first-start script in the new VM.
The first-start script sends one small JSON object per event:

    Authorization: HcimigTools <code>
    {"job": "...", "event": "start|try|ok|failed|gave-up", "try": 2,
     "exit": 1,            // the vendor installer's own status
     "wrapper": "...",     // hcimig's own script: what it did next, or why it ended
     "seconds": 41, "stage": "unpacking|packages|initramfs|service|vendor-installer|no-bash",
     "tls": "pinned|unchecked", "tool": "curl|wget|powershell",
     "installer": "VMOptimizationToolsLinux.tar.gz md5 ...",
     "env": {...}, "text": "last lines of the installer's output"}

`env` (every key optional): Linux `system`, `os_id`, `os_version`,
`os_name` (os-release, or the first line of the legacy release file),
`kernel`, `arch`, `init`, `packages`, `selinux`, `apparmor`, `firmware`,
`root_bus`, `initramfs`; Windows `caption`, `build`, `edition`, `arch`,
`ps_version`, and `network`: what the first-start script found after it
gave the cards their fixed IP settings (`set: 2 of 2 card(s) have their
fixed settings` or `not all set: ...`; the job's line and record then say
it, a "not all set" as a warning). Both systems: `addrs`, the addresses of
every card as `mac=address/prefix;mac=address/prefix;…` (Linux from `ip -o
addr`, Windows from `Win32_NetworkAdapterConfiguration`, where an IPv4
mask may be dotted; no loopback, no IPv6 link-local; at most 600
characters). The manager checks each pair (a MAC address, an address),
keeps at most 32 cards with 16 addresses each as the job's `vm_addrs`
(the hand-off record) and does not store the text itself. Other keys are
dropped. Every field is untrusted text:
strings are capped, control characters removed, and secrets masked with
the same redaction as every log.

Answers: 200 `{"ok": true}`; 400 not JSON; 401 no code, a wrong code,
another job's code, or a job that no longer exists; 410 the code expired
or is used up; 413 a body over 16 KiB; 429 after repeated refusals from
one address. Refusals are logged once a minute per address and reason
(step `tools.report-refused`, debug), never with the body or the code.
The route is on the admin listener and, when it is ready, the public one.

Each accepted report is a step of the job's trail:

- `tools.install`: start, a try, or ok;
- `tools.install-failed`: a try failed (exit codes, stage, output's end);
- `tools.gave-up`: the last try failed; the installer stays in the guest
  for a run by hand.

The job's `tools_report` holds the last report: `at`, `event`, `try`,
`exit`, `seconds`, `stage`, `os`, `kernel`, `installer`, `tls`, `text`,
`env`, plus `reports`, `first_at`, `after_start_seconds` (from the new
VM's start to the first report), `tries`, `failed_tries`. `tools_log` is
the install's own log in the guest (`/var/log/hcimig-vmtools.log`,
`%SystemRoot%\Temp\hcimig-vmtools.log`). The platform's `tools` state
stays the truth for "installed"; a report says how it went, or why not.
With no report and no word from the platform, the job's hint says "no
report received from the new VM" and names that log.

### POST /api/node/install (node credentials)

The agent's install command, `agent --uninstall` and a failed self-update
report here with the node's own `X-Hcimig-Node: id:secret`, on both
listeners. Body (64 KiB at most), by `phase`:

- `begin` `{how, program, replaced}`: the installer is about to write
  the service. `how`: `systemd`, `rc.local` or `windows-task`.
- `wait`: answers `{"seen": bool, "seen_at": t, "after_seconds": n}`:
  whether the service (a registration with `service: true`) has
  registered since `begin`. The installer asks every few seconds.
- `done` `{outcome, seconds, reason, evidence, env, how, program,
  replaced}`: `outcome` is `installed`, `not-seen`, `failed` or
  `unconfirmed` (the manager could not be asked). `evidence` on failure:
  `systemctl status` and the last journal lines, or `schtasks /Query /V
  /FO LIST` as the system prints it (localized; not parsed), the
  service's last log lines, the last SELinux denial when SELinux enforces
  and the audit log is readable. Capped at 16 KiB and masked.
- `uninstall` `{removed, left, not_found}`: what `agent --uninstall`
  did (step `agent.uninstall`).
- `update-failed` `{version, reason}`: why a self-update did not end on
  the new version; the reason goes into the node's `updating.error`
  (step `agent.update-failed`).

Node field `install`: `at`, `how`, `state` (`waiting`, `installed`,
`not-seen`, `failed`, `unconfirmed`, `installed-late`), `ok`, `seconds`
(until the service was seen), `text` (reason and evidence), `program`,
`replaced`, `env`, `service_seen`, `done`. Trail steps `agent.install`
and `agent.install-failed`. A source whose install failed, or that began
installing and has not been seen from its service 15 minutes later, is in
Problems with cause `agent-service` ("Installed, but its service has not
reached the manager") and what to look at on the machine. A service that
arrives later clears it (`installed-late`).

### Test start (a look at the migrated machine, the source left alone)

- `POST /api/jobs/{id}/test-start` (CLI `hcimig ctl test-start <job>`): for
  a `synced` job on a destination that can clone the new VM (Sangfor HCI,
  signed in). The platform clones the new VM; the clone is adapted and
  started with its network cards disconnected. The source gets no command.
  Refused with the reason when a copy runs, no copy has ended, the new VM
  no longer holds the copied machine's description (restarted since the
  last copy), a test VM exists already, or the destination cannot clone.
  A machine found to be a domain controller needs `?arg=isolated` (CLI
  `hcimig ctl test-start <job> isolated`): "What a machine is used for",
  at the end of this document.
- `POST /api/jobs/{id}/test-end` (CLI `hcimig ctl test-end <job>`): powers
  the test VM off and removes it (HCI: to its Recycle Bin).
- Job field `test`: `state` (`cloning`, `booting`, `adapting`, `adapted`,
  `starting`, `running`, `failed`, `ending`), `detail`, `vm` (`id`, `name`,
  `macs`), `started`, `data_as_of` (when the copy ended whose data the
  test VM holds), `booted_at`, `running_at`, `node`, `virtio`, `log` (the
  adaptation's log). Absent when there is no test.
- Node field `test_of`: a machine started from the boot image that is the
  test copy of that job's new VM. It gets the command `adapt` (`machine`,
  `options`) and never `serve`; `bind` refuses it.
- Trail steps `test.clone`, `test.report-in`, `test.adapt`, `test.start`,
  `test.end`. `DELETE` of a job is refused while it has a test VM.

### os-results.jsonl

In a job's bundle (that job) and the manager's bundle (all jobs, then
all agent installs). One flat JSON line each, no machine names,
addresses or MACs; the job id is the only identifier. Fields:
`docs/operations.md` §12.

## What a machine is used for: domain controllers and database servers

The guide is `docs/after-migration.md` §13. Nothing here changes a
source; what is read is listed in `docs/changes.md`.

### The roles

A role is `{kind, name, evidence, stop}`:

- `kind`: `domain-controller`, `sql-server`, `exchange`,
  `failover-cluster`, `postgresql`, `mysql`, `oracle`, `mongodb`.
- `name`: the SQL Server instance (`MSSQLSERVER` for the default one);
  absent for the other kinds.
- `evidence`: what was found, in words ("service MSSQL$ERP").
- `stop`: the services (Windows) or units (Linux) to stop for a clean
  final copy, in the order to stop them; absent when there is none to
  name (a domain controller, a cluster node, a database found only as a
  running process).

Where they are:

- Node field `machine.roles`: what a source hcimig runs in says of
  itself (an agent; the boot image on a powered-off source). Absent
  when none was found, and always for a VM read through its platform.
- Job field `guest_roles`: `{at, from, roles}`. `from` is `source` (read
  in the running system), `source-disks` (the boot image on the
  powered-off source) or `copied-disks` (the boot image in the new VM,
  after a copy). Absent until something was read; `roles` is `[]` when
  the copied disks were looked at and nothing was found. For an agent
  source it is absent while the agent reports no role.
- Job field `role_ack`: `{kind, at}`, a person's word to cut over a
  domain controller as the machine is set up. Absent without one.
- Job field `roles_said`: the manager's own note of the roles whose
  pre-check line was written. Not in `/api/state?slim=1`.
- A line `preflight: …` per role in the job's log and trail (step
  `preflight`, field `role: true`), written when the role is first
  known. Trail steps `guest.roles` (what was found, and from where) and
  `guest.role-accepted`.
- Migration report: "Found to be" per machine; CSV columns `roles` (the
  labels, `; ` between them) and `role_accepted` (`true` or empty),
  added at the end.

### GET /api/jobs/{id}/cutover-check: `roles` and `role_hold`

```json
{"roles": [
   {"kind": "domain-controller", "label": "domain controller",
    "evidence": "Windows calls itself a domain controller (ProductType LanmanNT); service NTDS",
    "note": "a domain controller whose source keeps running on the network until after the final copy: the cutover is refused as it is set up"},
   {"kind": "sql-server", "name": "ERP", "label": "SQL Server (instance ERP)",
    "evidence": "service MSSQL$ERP", "stop": ["SQLAgent$ERP", "MSSQL$ERP"],
    "note": "…"}],
 "role_hold": {"kind": "domain-controller", "holds": true, "why": "…",
               "safe_after": ["shutdown", "disconnect"], "accepted": false}}
```

`roles` is always there (`[]` for a machine with none). `note` says, in
English, what the role means for a cutover chosen now. `role_hold` is
there for a domain controller whose source is running (not for a
powered-off one): `holds` says that a cutover asked for now would be
refused, `why` what is refused and the ways to go on, `safe_after` the
choices for the source with which hcimig takes it off before the final
copy so that no word is needed (`[]` for an agent or a Nutanix VM, or
with the job setting `shutdown_order=after`), `accepted` and
`accepted_at` a person's word. `can` does not include it, as it does
not include `unreadable`: it says whether a cutover can be chosen at
all.

### The rule, and the actions

- `POST /api/jobs/{id}/cutover`, `cutover-at` with a time, and a final
  copy asked for in any other way are refused with `role_hold.why`
  while `holds` is true. Nothing has been touched then. A cutover
  planned before the role was known waits with that reason
  (`plan_wait`) and, when the time a late start is allowed is over, is
  given up as any plan that could not start (`plan_missed`).
- `POST /api/jobs/{id}/accept-role?arg=domain-controller` (operator in
  scope, audited as every job action; CLI `hcimig ctl accept-role <job>
  domain-controller`): the person's word. `arg=off` takes it back.
  Refused once the cutover has started, and for a machine that was not
  found to be a domain controller. The word falls by itself when a
  later read no longer finds the role. It does not end a pending
  automatic retry.
- `GET /api/jobs/{id}/cutover-check` also has `live_hold` for a Windows
  machine whose last ordinary copy read volumes while Windows was
  running, without a shadow copy (`volumes`: "D: (why)", `at`, `holds`,
  `why`, `accepted`, `accepted_at`, `accepted_by`); absent otherwise and
  for a machine read powered off from the boot image. While `holds` is
  true a cutover, a planned one and the final copy are refused with
  `why`. `POST /api/jobs/{id}/accept-live?arg=yes` (CLI `hcimig ctl
  accept-live <job> yes`) is the person's word, kept with who and when;
  `arg=no` takes it back. A later copy that reads the same volumes so
  keeps the word, one that reads others asks again, one that reads
  every volume from a shadow copy ends the hold (job field
  `shadow_live`). A final copy that read volumes so: the job's `shadow.live`
  lists them and the check after the cutover has a row `live` (look).
- `POST /api/jobs/{id}/test-start?arg=isolated` (CLI `hcimig ctl
  test-start <job> isolated`): for a machine found to be a domain
  controller the test start is refused without `arg=isolated`, the
  person's word that the test VM stays off every network production
  can reach; trail step `test.clone` records it. Other machines take
  the call with or without it.

### The look at the copied disks

For a source nothing of hcimig runs in (`vmware`, `hyperv`, `nutanix`,
`scp`/HCI, an image file), the manager adds the option `look=1` to a
copy's `sync` command (`Command.options`) when the job has no
`guest_roles` yet or they are older than 24 hours (a first value, not
a setting yet). Never for a final copy or a copy on the way to a
cutover. The option travels with the pass (`finish` message options);
a receiver that does not know it, or was started without `--look-cmd`,
ignores it.

The receiver (`hcimig receiver --look-cmd <program>`; the boot image
passes `/usr/lib/hcimig/probe-guest`) runs the program after it has
answered the pass, so the source is not kept waiting, and only after a
pass that ended well on every disk. The program gets the destination
disks in `HCIMIG_PROBE_DISKS`, is ended after 30 s, and is always
followed by `<program> --release` (15 s). It prints one line of JSON:
`{hostname, os, platform, look: {product_type, services, units,
oratab}}`; names that are not of the kinds listed above are dropped.

Receiver status (the new VM's node field `status`): `guest` (that
object) and `guest_at` (when the look ended). They keep
the last good look; a failed look is a line in the receiver's record
(step `guest.look`) and changes neither them nor the pass.
## Notifications and cutover hooks

Capabilities `notifications` and `hooks`. Every call in this section is for admins only (the admin
token, the console's password session, or an account with the role admin); an operator or a read-only
account gets 403. Every change is in the audit record (`notifications.add`, `notifications.change`,
`notifications.remove`, `notifications.test`, `notifications.settings`, `hooks.set`, `hooks.remove`,
`hooks.test`) without the address, the secret or the password.

Both send an HTTPS POST from the manager to an address an admin set. For every such call:

- The address must be `https://`, without a user or password in it. The full address is kept with the
  platform sign-ins (`signins.json`, encrypted) and is never returned: answers carry `where`, the
  scheme and host and the last four characters of the path (`https://chat.example.com/…Xy9Z`). With
  "Keep sign-ins" off, addresses and secrets live in memory only and are gone after a restart
  (`address_kept: false`); they are entered again.
- The server's certificate is checked against the system's authorities, or, when `fingerprint` is set
  (SHA-256 of the certificate, 64 hex digits, colons allowed), against that fingerprint only. There is
  no way to switch the check off.
- A redirect is not followed: it counts as the answer.
- Headers: `Content-Type: application/json`, `User-Agent: hcimig-manager`, `X-Hcimig-Event`
  (`notify.<kind>` or `hook.<point>`), `X-Hcimig-Delivery` (an id, also in the record), and, when a
  shared secret is set, `X-Hcimig-Signature: sha256=<hex>`: HMAC-SHA256 of the exact body with the
  secret as key. Check it before trusting the body.
- Only the first line of the answer (300 characters at most) is kept.

### Notifications

`GET /api/notifications`

```json
{
  "destinations": [
    {"id": "nd3f9a", "name": "ops chat", "kind": "webhook", "off": false, "events": [],
     "where": "https://chat.example.com/…Xy9Z", "fingerprint": "", "has_secret": true, "address_kept": true,
     "last": {"at": "2026-12-10T02:14:09Z", "ok": true, "kind": "cutover.done", "error": ""},
     "sent_last_hour": 3, "held_back": 0, "created": "2026-12-09T08:00:00Z", "by": "admin"},
    {"id": "nd71c2", "name": "ops mail", "kind": "email", "off": false, "events": ["problem"],
     "host": "relay.example.com", "port": 587, "tls": "starttls", "user": "hcimig", "from": "hcimig@example.com",
     "to": ["ops@example.com"], "fingerprint": "", "has_secret": true,
     "last": null, "sent_last_hour": 0, "held_back": 0, "created": "2026-12-09T08:05:00Z", "by": "admin"}
  ],
  "settings": {"gather_seconds": 30, "per_hour": 30, "offline_minutes": 10,
               "defaults": {"gather_seconds": 30, "per_hour": 30, "offline_minutes": 10}},
  "categories": ["problem", "offline", "platform", "cutover-done", "wave-done"],
  "signins_kept": true
}
```

`events` is the list of categories a destination wants; empty means all. `last` is the result of the
last message (or test) to that destination, `null` before the first. `held_back` counts messages not
sent because of the hourly limit and not yet reported to the destination. At most 20 destinations.

`POST /api/notifications` takes `settings`, `destination`, or both, and answers like GET.

- `{"settings": {"gather_seconds": 30, "per_hour": 30, "offline_minutes": 10}}`: each is optional;
  0 means the default. Ranges: 5 to 600, 1 to 1000, 1 to 1440.
- `{"destination": {...}}` without `id` adds one; with `id` it changes that one, and a field that is
  left out stays as it is (so the address, the secret and the password are never sent back to change
  something else). Fields: `kind` (`webhook` or `email`, on adding), `name`, `off`, `events`,
  `fingerprint`; for a webhook `url`, `secret` (`""` removes it); for email `host`, `port` (default
  587, or 465 with `tls: "tls"`, 25 with `"none"`), `tls` (`starttls` the default, `tls`, `none`),
  `user`, `password`, `from`, `to` (a list). A user and password are refused with `tls: "none"`, and
  `starttls` fails when the relay does not offer it: a password is never sent in clear.

`DELETE /api/notifications/{id}` removes one (its kept address and secret too).

`POST /api/notifications/{id}/test` sends a test message now and answers
`{"at": "...", "ok": true, "kind": "test", "error": ""}`; `ok: false` with `error` when it did not
arrive (still HTTP 200: the call worked, the destination did not).

**What is told.** The manager looks at the same rows as `GET /api/machines` and tells when a machine
*starts* to need a person; it does not repeat while that stays so, and does not tell what was already so
when the first destination was added or the manager started. One stretch of trouble (until the machine is
fine again or cut over) is told once per `kind`, also when its `cause` changes on the way. An event whose
state is over when the gathered messages are sent is left out of them.

| `kind` | category | when |
|---|---|---|
| `machine.failed` | `problem` | a step failed and is not being tried again by itself |
| `machine.waiting` | `problem` | a machine waits for a person's decision for another reason |
| `cutover.held` | `problem` | the new VM is ready but was not started: the source is not confirmed off, or the hook before the start did not agree |
| `cutover.missed` | `problem` | a planned cutover did not start |
| `handover.failed` | `problem` | the hand-over to SCP failed |
| `hook.after-failed` | `problem` | the hook after a cutover could not be told |
| `collector.offline`, `source.offline`, `new-vm.silent` | `offline` | silent for `offline_minutes` (it often comes back by itself) |
| `destination.unusable` | `platform` | a destination is full or blocked, or a platform sign-in is needed |
| `cutover.done` | `cutover-done` | a cutover finished |
| `wave.done` | `wave-done` | nothing in a wave moves by itself any more: every machine is cut over or needs a person |
| `test` | | the test button |

Events of one kind and cause that happen within `gather_seconds` become one message. A destination
gets at most `per_hour` messages in an hour: the last one says that more are held back, and the first
one after that says how many were. A message that fails is tried three times (at once, after 5 s,
after 30 s), then dropped; the destination's `last` says why. A mail relay's permanent refusal (5xx) is not
tried again. Sending never holds up the manager.

The body of a webhook message (fields are only ever added):

```json
{
  "version": 1, "id": "5f0c9a1b2c3d4e5f", "kind": "collector.offline", "category": "offline",
  "time": "2026-12-10T02:14:09Z",
  "manager": {"id": "ab12cd34", "name": "bkk"},
  "text": "14 machines (wave W3) need you: The collector or Hyper-V host esx-col-1 is offline: web-01, web-02, web-03, web-04, web-05 and 9 more",
  "count": 14,
  "machines": [{"id": "j-3f2a", "name": "web-01"}],
  "wave": "W3", "cause": "collector-offline:esx-col-1", "cause_text": "The collector or Hyper-V host esx-col-1 is offline",
  "link": "https://192.0.2.10:8443/#/machines?view=table&group=problem"
}
```

`text` is the whole message in one line of plain English: a chat tool that takes `{"text": ...}`
shows it as it is. `machine` (one `{id, name}`) is set instead of `machines` when `count` is 1;
`machines` lists at most 20. `wave` is set when all of them are in one wave. `counts`
(`machines`, `done`, `problems`) comes with `wave.done`. `detail` is the machine's own line when there
is one machine. `held_back` and `limit_reached` are the hourly limit, `test: true` a test. An email
carries the same text as its subject and body, with the link.

### Cutover hooks

Three points: `before-cutover` and `before-start` are gates, `after-cutover` is told. A hook can be
set for all machines (`scope: "global"`), for a wave (`"wave"`, `name` the wave) or for a machine
(`"machine"`, `name` the job id). For each point the narrowest one that is set applies: the machine's,
else its wave's, else the global one. A wave or a machine can also say "none here" (`off: true`).

`GET /api/hooks[?job=<id>]`

```json
{
  "global": {"before-start": {"where": "https://automation.example.com/…a1b2", "fingerprint": "", "timeout_seconds": 30,
                              "on_silent": "stop", "has_secret": true, "address_kept": true,
                              "set": "2026-12-09T08:00:00Z", "by": "admin"}},
  "waves": {"night-1": {"before-start": {"off": true, "set": "...", "by": "admin"}}},
  "machines": {"j-3f2a": {"name": "web-01", "before-cutover": {"where": "...", "...": "..."}}},
  "points": ["before-cutover", "before-start", "after-cutover"],
  "limits": {"gate_default_seconds": 30, "after_default_seconds": 10, "max_seconds": 120},
  "signins_kept": true
}
```

Every level has the three points; a point with no hook at that level is `null` (left out of the
example above). With `job`, the answer also has `job`, `wave` and `effective`: per point the hook that applies to that
machine, with `from` (`machine`, `wave` or `global`), or `{"off": true, "from": ...}`; a point with no
hook is left out.

`POST /api/hooks` sets one and answers like GET:
`{"scope": "wave", "name": "night-1", "point": "before-start", "url": "https://...", "secret": "...",
"fingerprint": "", "timeout_seconds": 30, "on_silent": "stop"}`. Changing one, a field left out stays
(`url` and `secret` too). `timeout_seconds`: 0 is the default (30 for a gate, 10 for each try after
the cutover), 120 at most. `on_silent` (`stop`, the default, or `go`) is for the two gates: what to do
when there is no answer at all. `{"scope": ..., "name": ..., "point": ..., "off": true}` says "none
here" for a wave or a machine.

`DELETE /api/hooks?scope=&name=&point=` removes one; the wider one applies again. A wave's hooks
follow a rename of the wave and go when the wave is removed; a machine's go with its job.

`POST /api/hooks/test` with `{"scope", "name", "point"}` calls the hook now with `"test": true` in the
body and answers `{"ok": true, "status": 200, "answer": "...", "error": "", "took_ms": 41, "where":
"...", "delivery": "..."}` (`status` 0 and `error` when there was no answer).

**What a gate decides.** An answer 2xx within the time limit: the cutover goes on. Any other answer:
it stops. No answer (time over, not reachable, certificate not as expected, the address not kept any
more): it stops, unless `on_silent` is `go`. One call per question; a gate is not retried by itself.

- `before-cutover` is asked by `POST /api/jobs/{id}/cutover` (and by a planned cutover at its time)
  before anything is changed. Refused: the call answers 400 with the hook's answer, nothing started.
  A planned cutover is dropped, as in `plan_missed`, with the hook's answer as the reason.
- `before-start` is asked after the final copy and the adaptation, when the new VM is on its own disk
  and the source was dealt with as chosen, right before the manager starts the new VM. It is asked
  only when the manager starts the new VM itself (not for a hand-made destination, not with "start
  the new VM" off). Refused: the job is `failed` with `failed_step: "hook.before-start"` and

  ```json
  "hook_hold": {"at": "...", "point": "before-start", "why": "refused", "status": 503,
                "answer": "the DNS change failed", "where": "https://automation.example.com/…a1b2", "from": "global"}
  ```

  (`why` is `refused` or `silent`). `POST /api/jobs/{id}/boot` asks the hook again and starts the new
  VM when it agrees; `POST /api/jobs/{id}/boot?arg=without-hook` starts it on the caller's word, and
  the record says so. In `GET /api/machines` such a machine has the cause `failed:hook.before-start`.
- `after-cutover` is sent when the cutover is recorded as done, three tries (at once, after 30 s,
  after 2 min). Nothing waits for it.

Each call is a step `hook.<point>` in the job's trail (fields `where`, `status`, `ms`, `set_for`,
`delivery`).

The body (fields are only ever added):

```json
{
  "version": 1, "point": "before-start", "time": "2026-12-10T02:14:09Z",
  "manager": {"id": "ab12cd34", "name": "bkk"},
  "machine": {"id": "j-3f2a", "name": "web-01", "os": "Rocky Linux 9.6"},
  "wave": "night-1",
  "source": {"name": "web-01", "platform": "linux", "addresses": ["192.0.2.21"], "macs": ["00:50:56:00:00:01"], "after": "shutdown"},
  "new_vm": {"id": "8371094625113", "name": "web-01", "macs": ["fe:fc:fe:00:00:01"], "keeps_mac": false},
  "destination": {"name": "hci-a", "kind": "hci"},
  "link": "https://192.0.2.10:8443/#/machine/j-3f2a"
}
```

`source.after` is what the cutover does to the source: `keep`, `disconnect` or `shutdown`.
`new_vm.started` (true or false) is in `after-cutover` only. `test: true` marks a test call. A hook
can be called more than once for a machine (asked again, a cutover tried again): make it give the same
answer to the same question.
