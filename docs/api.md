# hcimig manager API

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

The manager is driven over HTTPS with JSON: by its web console, by the
`hcimig ctl` command line, and by your scripts. This document is for the
scripts.

**In this file** (read it first):

1. [Start here](#start-here): address, certificate, token, the first calls.
2. [Common tasks](#common-tasks): short recipes for what people do most.
3. [All calls](#all-calls): every call in one table, each linked to its entry.

**In [api-reference.md](api-reference.md)** (look things up):

4. [Reference](api-reference.md#reference): every call in the same shape:
   what it does, who may call it, parameters, an example, the errors.
5. [Objects](api-reference.md#objects): the fields of a job, a machine, a node, a
   connection, a destination, a wave, a group.
6. [Behaviour worth knowing](api-reference.md#behaviour-worth-knowing): the rules behind
   the answers.

## Start here

**Address.** The API is on the manager's console address and port:
`https://<manager>:8443` unless the manager was started with `--port`.
Every example in this document sets two shell variables first:

```sh
M=https://192.0.2.5:8443                 # the manager
T=$(cat hcimig-data/admin-token)         # a token (see below)
```

**Certificate.** The manager makes its own certificate at its first start
(self-signed, for the name `hcimig`). The examples pass `-k` to curl so
that it accepts it. To be sure you talk to your manager, pin its key
instead: the manager prints the certificate's SHA-256 fingerprint at start
(`console https://…:8443 (certificate sha256 …)`), and curl can pin the
public key:

```sh
PIN=$(openssl s_client -connect 192.0.2.5:8443 </dev/null 2>/dev/null \
  | openssl x509 -pubkey -noout | openssl pkey -pubin -outform der \
  | openssl dgst -sha256 -binary | base64)
curl -sk --pinnedpubkey "sha256//$PIN" -H "Authorization: Bearer $T" "$M/api/capabilities"
```

With `--pinnedpubkey` curl refuses any other key even with `-k`. If you
install your own certificate for the console
([`POST /api/tls`](api-reference.md#post-apitls)), browsers and curl trust it the normal
way and `-k` can go; hcimig's own programs keep using the built-in one.

**Token.** Every call needs `Authorization: Bearer <token>`.

- *The admin token.* The manager writes it at start to
  `<data directory>/admin-token` (`hcimig-data/admin-token` by default),
  readable only by the user that runs the manager. It can do everything
  and does not expire. `hcimig ctl` uses the same file (`--token-file`).
- *A named account.* An admin makes accounts with a role
  ([`POST /api/accounts`](api-reference.md#post-apiaccounts)): `admin`, `operator` (works
  with the machines, connections, destinations and waves of its scope) or
  `read-only` (looks only). The account signs in with
  [`POST /api/login`](api-reference.md#post-apilogin) and gets a session token that ends
  12 hours after the sign-in, or after 2 hours without a call, whichever
  is first. An account with a second factor needs a code each time
  (`otp`): give a script an account of its own. The recipe [Get a token and make a first call](#get-a-token-and-make-a-first-call)
  shows both ways step by step.

**Two headers.**

| Header | On | Why |
|---|---|---|
| `Authorization: Bearer $T` | every call | who you are |
| `X-Hcimig: 1` | every call that is not GET | proves the call comes from a program, not a form on another web site |

**A first read.**

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/capabilities"
```
```json
{"api": 5, "features": ["accounts", "archive", "backup", "batch", …], "release": "2026.12.11.0900", "version": "2026.12.11.0900"}
```

**A first change.** Pause one machine (nothing starts by itself until it
is resumed):

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/pause"
```
```json
{"ok": true}
```

**Errors.** A refused call answers with a status code and one sentence a
person can read:

```json
{"error": "missing X-Hcimig header"}
```

| Status | Meaning |
|---|---|
| 400 | the request cannot be done as asked (the sentence says why) |
| 401 | no valid token: `sign in with the admin token` |
| 403 | the header `X-Hcimig` is missing, or your account may not do this: `your account operator1 (operator) may not POST /api/accounts`; also a request that names something outside your account's scope where the call says so (`your account operator1 may not migrate to destination hci-b`), on a create, a batch and on one machine alike |
| 404 | no such thing, or a thing outside your account's scope (`not found`); also a path under a known call that names nothing, such as an unknown action: `there is no call /api/jobs/jweb01aaaa/dance: …` |
| 405 | wrong method: the sentence and the header `Allow` name the methods the path takes, e.g. `this call takes POST only` |
| 409 | it conflicts with what is going on now, or the name is in use (when something is made and when it is renamed alike) |
| 429 | too many failed sign-ins; the header `Retry-After` says how many seconds to wait |
| 500 | the manager failed (the sentence says what) |

**Conventions.**

- Times are RFC 3339 in UTC (`"2026-12-11T08:15:00Z"`). Sizes are bytes
  unless the field name says otherwise (`_mb`, `_gb`).
- A job is named by its id (`jweb01aaaa`) in paths; `hcimig ctl` also
  accepts names.
- **Fields may be added** to any answer at any time: ignore what you do
  not know. Ask [`GET /api/capabilities`](api-reference.md#get-apicapabilities) what a
  manager can do rather than comparing versions.
- Every change made through the API is written to the audit record
  ([`GET /api/audit`](api-reference.md#get-apiaudit)) with the account that made it.
- Every answer carries the header `X-Hcimig-Now`: the manager's clock.

## Common tasks

Short recipes. Each step is one call; the answers are real answers of a manager, trimmed with `…`. Where `hcimig ctl` has a command for the same, it is named.

### Get a token and make a first call

**With the admin token.** The manager writes it to `<data>/admin-token` (mode 600; `hcimig-data/admin-token`
by default, key 7 on the boot console shows it). It does not expire; an admin replaces it with
`hcimig ctl manager rotate-admin-token --yes` (or `POST /api/manager {"rotate_admin_token": true}`, or
Settings > Sign-in and security in the console),
and the old one stops at once. Read it into `$T`:

```sh
M=https://192.0.2.5:8443
T=$(cat hcimig-data/admin-token)
curl -sk -H "Authorization: Bearer $T" "$M/api/me"
```
```json
{"actor": "admin", "role": "admin", "break_glass": true, "accounts": false, "abilities": ["view", "jobs.create", …]}
```

**With a named account** (a script that acts as one person, with that person's scope):

1. An admin creates the account:
   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/accounts" \
     -d '{"name":"operator1","role":"operator","password":"operator1 password","scope":{"connections":["vc-a"],"destinations":["hci-a"]}}'
   ```
   ```json
   {"name": "operator1", "role": "operator", "disabled": false, "created": "2026-12-11T15:18:14Z", "created_by": "admin",
    "scope": {"connections": ["vc-a"], "destinations": ["hci-a"], "tenants": null, "waves": null}}
   ```
2. The script signs in and keeps the token:
   ```sh
   T=$(curl -sk -H 'X-Hcimig: 1' -X POST "$M/api/login" -d '{"name":"operator1","password":"operator1 password"}' | jq -r .token)
   ```
   ```json
   {"token": "1a7c9c6b9ed1…", "expires": "2026-12-12T03:18:14Z", "account": {"name": "operator1", "role": "operator", …}}
   ```
3. It uses the token like the admin token, and asks what it may do:
   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/me"
   ```
   ```json
   {"actor": "operator1", "role": "operator", "break_glass": false, "accounts": true,
    "abilities": ["view", "password.own", "jobs.create", "jobs.act", "jobs.target", "batch", "resolve", "plans"], "scope": {…}}
   ```
4. It signs out when done (the session would end after 2 hours unused, or 12 hours after the sign-in):
   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/logout"
   ```
   ```json
   {"ok": true}
   ```

A call outside the role answers `403` `your account operator1 (operator) may not GET /api/audit`; a
token that ended answers `401` `sign in with the admin token`.

The same with `hcimig ctl`: it always uses the admin token (`--token-file`, default
`hcimig-data/admin-token`, or `HCIMIG_ADMIN_TOKEN_FILE`); it has no named-account sign-in.

### See what is connected

1. The connections, each with its last check and what it reads now:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections"
```
```json
{"connections": [
  {"name": "hci-a", "kind": "hci", "url": "https://192.0.2.10", "user": "admin", "unlocked": true, "checking": false,
   "check": {"kind": "hci", "verdict": "ok", "version": "6.12.0", …}, "sources": []},
  {"name": "vc-a", "kind": "vsphere", "url": "https://vc-a.example.com/sdk", "user": "migrate@vsphere.local", "unlocked": true,
   "check": {"verdict": "ok", …},
   "collector": {"name": "hcimig-collector-vc-a", "state": "ready", "online": true, "vms": 2,
                 "update": {"state": "waiting-copy", "from": "2026.12.01.0900", "to": "2026.12.11.0900", "job": "db01_20261211-0900", "auto": true}, …},
   "sources": [{"vm": "vm-101", "name": "web01", "running": true, "via": "hcimig-collector-vc-a", "added": true, …}, …]}]}
```

   `unlocked: false` means: sign in again before anything that needs the
   platform.

2. The destinations and their boot images:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/destinations"
```
```json
{"destinations": [
  {"name": "hci-a", "driver": "hci", "params": {"connection": "hci-a", …},
   "check": {"kind": "hci-destination", "verdict": "ok", …}, "image": {"state": "ready", …}},
  {"name": "manual", "driver": "manual"}]}
```

3. A connection's VMs, filtered (here: one cluster):

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/vms?cluster=cl-1"
```
```json
{"total": 2, "listed": 4, "page": 1, "page_size": 0, "listed_at": "2026-12-11T09:00:00Z", "age_seconds": 0, "took_ms": 0,
 "vms": [
  {"ref": "vm-102", "name": "db01", "power": "poweredOn", "guest": "Microsoft Windows Server 2019 (64-bit)", "cpus": 4, "memory_mb": 16384,
   "disk_bytes": 279172874240, "disks": 2, "snapshots": false, "added": "jdb01bbbbb",
   "origin": {"site": "local", "connection": "vc-a", "platform": "vsphere", "datacenter": "DC1", "cluster": "cl-1",
              "host": "esx-02.example.com", "folder": "Apps/DB", "networks": ["VM Network"], "datastores": ["ds-1"], …}},
  {"ref": "vm-101", "name": "web01", …, "added": "jweb01aaaa"}]}
```

   Other filters: `q`, `datacenter`, `host`, `folder`, `power`,
   `added=no`; pages with `page` and `page_size`; `format=csv` for a list
   to fill in.

4. The shape of the site, with counts:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-a/tree"
```
```json
{"connection": "vc-a", "by": "host", "vms": 4, "added": 3,
 "datacenters": [{"name": "DC1", "vms": 4, "added": 3, "children": [
   {"name": "cl-1", "vms": 2, "added": 2, "children": [{"name": "esx-01.example.com", "vms": 1, "added": 1}, …]},
   {"name": "cl-2", "vms": 2, "added": 1, …}]}]}
```

   `?by=folder` gives the VM folders instead, each with its `path`.

The same with `hcimig ctl list from vc-a -o plan.csv` (the VMs as a list
to fill in), `hcimig ctl sources` (the sources that reported in) and
`hcimig ctl check vc-a` (a connection's check).

### Add a connection and check it

1. Add the connection. The certificate the server shows is pinned; the
   answer says which one:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections" \
  -d '{"kind":"vsphere","name":"vc-b","url":"https://vc-b.example.com","user":"migrate@vsphere.local","password":"…"}'
```
```json
{"name": "vc-b", "about": "VMware vCenter Server 8.0.2 build-22617221", "checking": true,
 "certificate": {"sha256": "468174fd18ae990a0a1e10568e30f9819a8acd23224c319f4ec3eb4f6f2980d9", "by": "first-use", "ca": false, …}}
```

   Compare `certificate.sha256` with the server's own. To pin a known one
   from the start, send it as `thumbprint`.

2. Wait for the check (`checking: false`) and read it:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/connections/vc-b/check"
```
```json
{"checking": false,
 "report": {"kind": "vsphere", "target": "vc-b", "product": "VMware vCenter Server", "version": "8.0.2", "verdict": "ok",
   "checks": [{"id": "signin", "title": "Sign in", "status": "ok", "core": true, "detail": "as migrate@vsphere.local"},
              {"id": "list-vms", "title": "List the VMs", "status": "ok", "core": true, "detail": "4 VMs"},
              {"id": "priv-read", "title": "Privilege: read disks", "status": "ok"},
              {"id": "priv-snapshot", "title": "Privilege: snapshots", "status": "ok"}]}}
```

   `verdict: blocked` means a core line failed: its `fix` says what to do.

3. After a fix, check again now (`deep` also tries the writes):

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/connections/vc-b/check" -d '{"deep":false}'
```
```json
{"asked": "2026-12-11T09:00:00Z", "report": {"target": "vc-b", "verdict": "ok", "when": "2026-12-11T09:00:00Z", …}}
```

The same with `hcimig ctl check vc-b [--deep]` (no `ctl` command adds a
connection).

### Migrate one VM end to end

The source `mail01` is enrolled (a VM of `vc-a` read through its platform,
node id `smail010000`); the destination is `hci-a`.

1. Make the migration. Say what is done to the source at the cutover and
   that the new VM is started then (`start_destination` is false when left
   out). With `"off_stays_off": true`, as the console sends it, the new VM of
   a machine that is switched off now is left off too. Add
   `"auto_start": true` to make the new VM at once and start the first copy
   when it reports in (then skip step 2).

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs" \
     -d '{"source_node":"smail010000","destination":"hci-a","source_after":"shutdown","start_destination":true,"off_stays_off":true,"freeze":true}'
   ```
   ```json
   {"id": "jmail01dddd",
    "log": ["… job created for source \"mail01\": 1 disk(s), firmware bios",
            "… preflight: Windows: the Sangfor tools (vmTools) install themselves at the first start on HCI. The old platform's tools: VMware Tools, where the system has them, are then uninstalled from the new VM by hcimig (never from the source); …"]}
   ```
   The same with `hcimig ctl create --source mail01 --destination hci-a --source-after shutdown`.

2. Make the new VM. It starts from the hcimig boot image, reports in and
   is bound (`provisioned`, then `ready`).

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jmail01dddd/provision"
   ```
   ```json
   {"ok": true}
   ```
   The same with `hcimig ctl provision jmail01dddd`.

3. Copy, and watch. [sync](api-reference.md#post-apijobsidsync) starts a copy (or puts it
   in its host's line); read `state`, `detail` and `progress` of the job.
   The first copy reads everything; later ones only what changed.

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jmail01dddd/sync"
   curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jmail01dddd"
   ```
   A job that is copying answers like this (here `jdb01bbbbb`, its second copy):
   ```json
   {"id": "jdb01bbbbb", "state": "syncing", "pass_no": 2, "ok_copies": 1,
    "progress": {"phase": "syncing", "disk": 0, "disks": 1, "scanned": 21474836480, "total_done": 21474836480, "total_size": 64424509440, "sent_bytes": 1073741824, "wire_bytes": 536870912, "mode": "direct", "secure": "TLS 1.3", "effort": 1},
    …}
   ```
   Wait for `state` `synced`: `hcimig ctl wait jmail01dddd --state synced`.
   A copy every hour until the cutover: [interval](api-reference.md#post-apijobsidinterval)
   with `arg=60`.

4. Check before the cutover: can it start, what will it run, how long will
   the source be paused.

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jmail01dddd/cutover-check"
   ```
   A machine that is copied answers like this (here `jweb01aaaa`):
   ```json
   {"job": "jweb01aaaa", "can": true, "steps": ["final"],
    "forecast": {"reads": "all", "record": "trusted", "record_proven": true, "last_copy_age_s": 4805, "why": "…"},
    "record": {"mode": "trusted", "from": "default", "proven": true, "kind": "vmware"},
    "roles": []}
   ```
   `can` false comes with `not_now`; a `role_hold`, `live_hold` or `moment_hold` with
   `holds: true`, or an `unreadable` not accepted, refuses the cutover
   when it starts ([Why a cutover is refused](api-reference.md#why-a-cutover-is-refused)).

5. Cut over, now or at a time ([cutover-at](api-reference.md#post-apijobsidcutover-at)).

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jmail01dddd/cutover"
   ```
   ```json
   {"ok": true}
   ```
   The same with `hcimig ctl cutover jmail01dddd --yes`.

6. Watch it end. The job is `cutover` while it runs (`adapting` true
   while the copied system is adapted: it cannot be stopped then), then
   `done` with `detail` `the new VM boots from its own disk …`. Then read
   `check.state`: `pending` until something says the system is up,
   `checked`, or `look` with `why`. A job that ends `failed` says why in
   `detail` and `failed_step`; a cutover that waits for a person has a
   `source_hold` or `hook_hold` ([boot](api-reference.md#post-apijobsidboot)).
   `hcimig ctl wait jmail01dddd --state done`.

### Add many VMs (batch) and follow the batch

1. See where the VMs would go, without adding anything:

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/mappings/resolve" \
     -d '{"connection":"vc-a","selects":[{"cluster":"cl-2"}]}'
   ```
   ```json
   {"items": [{"ref": "vm-103", "name": "app01", "rule": "default for every site", "target": {"destination": "hci-a", …}, "problems": [], …},
              {"ref": "vm-104", "name": "mail01", "rule": "rule ops (2 of 2)", "target": {"destination": "hci-a", "datastore": "DS2", …}, "problems": [], …}],
    "totals": [{"destination": "hci-a", "machines": 2, "cpus": 4, "memory_mb": 16384, "disk_mb": 204800, "capacity": {"known": false, "fits": false}, "quota": null}],
    "unmatched": 0}
   ```

2. Start the batch, with a key of your own so that sending it again never starts it twice (a key belongs
   to the account that sends it: another account's same key starts its own batch):

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/batch" \
     -d '{"key":"wave1-ops","connection":"vc-a","refs":["vm-101","vm-404"],"selects":[{"folder":"Ops"}],
          "setup":{"destination":"hci-a","interval_min":60,"freeze":true,"start_destination":true,"off_stays_off":true,"path":"auto"},"wave":"wave-1"}'
   ```
   ```json
   {"id": "b7f3a9c01b", "key": "wave1-ops", "state": "running", "total": 3, "added": 0, "skipped": 1, "refused": 1, "cursor": 3,
    "progress": "0 of 3 added (1 already there, 1 not added)", "items": […]}
   ```
   Status 202. The same request again answers 200 with this batch.

3. Follow it every few seconds with the last `cursor`, until `state` is not `running`:

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/batch/b7f3a9c01b?since=3"
   ```
   ```json
   {"id": "b7f3a9c01b", "state": "done", "changed_only": true, "cursor": 4, "added": 1, "skipped": 1, "refused": 1,
    "progress": "1 of 3 added (1 already there, 1 not added)",
    "items": [{"ref": "vm-104", "name": "mail01", "state": "added", "job": "jmail01dddd", "node": "smail010000"}]}
   ```

4. Look at what was refused (`items` with `state` `refused` and their `reason`), and at the new
   machines in the list: `GET /api/machines?wave=wave-1`.

The same with `hcimig ctl batch vc-a --refs vm-101,vm-404 --destination hci-a --interval 60 --wave wave-1 --key wave1-ops`
(it follows the batch until it is done; `--no-wait` returns at once; exit 5 when some VMs were refused).

### Act on many (pause, resume, stop, plan a cutover)

1. Count what a filter matches:

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/machines?cluster=cl-1&facets=0&page_size=1"
   ```
   ```json
   {"total": 2, "all": 4, "page": 1, "page_size": 1, "facets": null, "machines": [{"id": "jdb01bbbbb", "cluster": "cl-1", "status": "copying", …}], …}
   ```

2. Pause them, sending the count you saw as `expect` (another count now: 409, nothing done):

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
     -d '{"action":"pause","filter":{"cluster":["cl-1"]},"expect":2}'
   ```
   ```json
   {"action": "pause", "matched": 2,
    "done": [{"id": "jdb01bbbbb", "name": "db01_20261211-0900"}, {"id": "jweb01aaaa", "name": "web01_20261211-0900"}], "refused": []}
   ```
   A pause ends a copy under way, and `resume` lets it go on. The action `stop` ends it for good and takes
   back what waits and would start by itself: a copy, a cutover that was ordered.

3. Resume the paused ones:

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
     -d '{"action":"resume","filter":{"paused":["yes"]},"expect":2}'
   ```
   ```json
   {"action": "resume", "matched": 2,
    "done": [{"id": "jdb01bbbbb", "name": "db01_20261211-0900"}, {"id": "jweb01aaaa", "name": "web01_20261211-0900"}], "refused": []}
   ```

4. Plan the cutover of named machines (an RFC 3339 time within 60 days; `off` drops it):

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
     -d '{"action":"plan-cutover","ids":["jweb01aaaa"],"arg":"2026-12-13T22:00:00+07:00"}'
   ```
   ```json
   {"action": "plan-cutover", "matched": 1, "done": [{"id": "jweb01aaaa", "name": "web01_20261211-0900"}], "refused": []}
   ```
   The row now has `cutover_plan` and `plan: "planned"`; `GET /api/machines?plan=planned` lists them.

5. Read `refused`: each machine that was not acted on has the reason
   (`give the time as 2006-01-02T15:04:05+07:00`, `the cutover has started or is over`, …).

The same with `hcimig ctl act pause --cluster cl-1 --yes`, `hcimig ctl act resume --ids jdb01bbbbb,jweb01aaaa --yes`,
`hcimig ctl act plan-cutover --ids jweb01aaaa --arg "2026-12-13 22:00" --yes` (local time; it counts
the filter itself and sends `expect`; exit 5 when something was refused).

### Change a machine's settings

For many machines, `settings` on [POST /api/machines/act](api-reference.md#post-apimachinesact) with a JSON object
of what changes; for one, [POST /api/jobs/{id}/settings](api-reference.md#post-apijobsidsettings) with the same object
in `arg`. The keys: `times`, `first_copy_at`, `limit_mbps`, `path`, `freeze`, `stop_services`, `shadow_set`,
`start_destination`, `keep_agent`, `keep_mac`, `keep_uuid`, `virtio`, `pause_hold`, `cpus`, `memory_mb`,
`nutanix_pd`, `tpm`, `display`, `copy_priority`, `net_shut`, `pair_wait`, `start_by_hand`, `no_compress`, `empty_disks`. A change holds from the next copy, that of the speed (`times`, `limit_mbps`, `copy_priority`) also for one that runs; none can change once the cutover has started.

1. Many machines:

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/machines/act" \
     -d '{"action":"settings","ids":["jweb01aaaa"],"arg":{"limit_mbps":200,"path":"relay"}}'
   ```
   ```json
   {"action": "settings", "matched": 1, "done": [{"id": "jweb01aaaa", "name": "web01_20261211-0900"}], "refused": []}
   ```

2. A value that is not allowed is refused per machine, and nothing of that machine changes:

   ```json
   {"action": "settings", "matched": 1, "done": [],
    "refused": [{"id": "jweb01aaaa", "name": "web01_20261211-0900", "reason": "limit_mbps: a whole number of Mbit/s, 0 for no limit"}]}
   ```

3. One machine:

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/settings?arg=%7B%22limit_mbps%22%3A200%7D"
   ```
   ```json
   {"ok": true}
   ```

Where it goes is not a setting: `set-target` on [POST /api/machines/act](api-reference.md#post-apimachinesact), or
[PUT /api/jobs/{id}/target](api-reference.md#put-apijobsidtarget). Another address for the new VM, where it goes into
another network than its source: [POST /api/jobs/{id}/addresses](api-reference.md#post-apijobsidaddresses).

The same with `hcimig ctl act settings --ids jweb01aaaa --arg '{"limit_mbps":200,"path":"relay"}' --yes`.

### Follow progress cheaply at scale

1. Read the counts once:

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/summary"
   ```
   ```json
   {"total": 3, "groups": {"done": 0, "moving": 1, "problem": 0, "ready": 1, "to-start": 1}, "turns": {"auto": 1, "done": 0, "you": 2},
    "problems": [], "plans": {"held": 0, "missed": 0, "planned": 0, "waiting": 0}, "built_at": "2026-12-11T15:25:18Z", "took_ms": 0.092, …}
   ```

2. Keep the change stream open:

   ```sh
   curl -skN -H "Authorization: Bearer $T" "$M/api/events"
   ```
   ```text
   retry: 3000

   event: changed
   data: {"t":1797002716270}

   event: heartbeat
   data: {"t":1797002731270}
   ```

3. On each `changed`, read again only what you watch: the summary, or one page of the list with
   its filter and without facets:

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/machines?group=moving&facets=0"
   ```
   ```json
   {"total": 1, "all": 3, "page": 1, "page_size": 100, "facets": null,
    "machines": [{"id": "jdb01bbbbb", "status": "copying", "group": "moving", "turn": "auto", "percent": 33, "phase": "syncing", …}],
    "built_at": "2026-12-11T15:25:18Z", "took_ms": 0.002}
   ```

4. For one machine's detail, [GET /api/jobs/{id}](api-reference.md#get-apijobsid); never the full
   [GET /api/state](api-reference.md#get-apistate) in a loop.

The same with `hcimig ctl machines --group moving` (it reads every page of the list; `--csv -o FILE` for a sheet).

### Waves and application groups

Make the wave (admin), put the machines in, start their copies, and plan the cutover at the window:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves" \
  -d '{"name":"wave-1","window_start":"2027-01-16T15:00:00Z","window_end":"2027-01-16T21:00:00Z","source_after":"keep"}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/add" \
  -d '{"ids":["jweb01aaaa","jdb01bbbbb"]}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/start-copies"
```

Make web01 and db01 one application group, the database first:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups" -d '{"name":"shop"}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/add" -d '{"ids":["jdb01bbbbb"],"tier":1}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/app-groups/shop/add" -d '{"ids":["jweb01aaaa"],"tier":2}'
```

See what would stop the group's cutover now (`not_ready`), then plan the wave: the group's cutover is
planned once, for the window's start, because both machines are in `wave-1`:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/app-groups/shop"
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/waves/wave-1/plan-cutover" -d '{}'
```

Follow the cutover in `cutover` of `GET /api/app-groups/shop`; when `hold` is set, answer with
`retry`, `start-good` or `give-up` (POST `/api/app-groups/shop/<choice>`). When the wave is held for a
machine that needs a look and the rest may go on: `POST /api/waves/wave-1/release-hold`.

From the command line: `hcimig ctl app-group create|add|tier|cutover|plan|retry|start-good|give-up|go-back`,
`hcimig ctl act set-wave ... --yes`, `hcimig ctl act plan-cutover ... --yes`.

### Go back after a cutover

The cutover of `web01` is `done`, and its check says `look` (or the
application does not work on the new VM).

1. Read the job: `state` `done`, `check` with `why`.

   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/jobs/jweb01aaaa"
   ```

2. Go back, with the machine's name as confirmation. The new VM is
   powered off (not deleted), then the source is brought back the way
   hcimig took it off.

   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/jobs/jweb01aaaa/go-back?arg=web01_20261211-0900"
   ```
   ```json
   {"ok": true}
   ```
   Without a finished cutover the answer is
   `{"error": "there is no finished cutover to go back from"}` (400).
   The same with `hcimig ctl go-back web01 --arg web01_20261211-0900`.

3. Read what was done: the job is `failed` with `failed_step`
   `cutover.go-back`, and `back` says what happened to the new VM
   (`back.vm`) and to the source (`back.source`). When `back.by_hand` is
   true, the source needs a person: `back.source` says what to do.

4. To cut over again later: restart the new VM from the hcimig image
   ([reimage](api-reference.md#post-apijobsidreimage)), then [sync](api-reference.md#post-apijobsidsync)
   and [cutover](api-reference.md#post-apijobsidcutover). The next copy compares
   everything and sends only what differs; [boot](api-reference.md#post-apijobsidboot) is
   refused for the old copy.

### The report, what is open in it, and the Excel file

1. See what the report of a wave leaves to a person, and mark what is done. `expect` is the number the
   first call gave (`open`); when it is another one by then, nothing is marked:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report/open?wave=wave-1"
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/migration-report/marks?wave=wave-1" -d '{"points":["*"],"expect":3,"note":"looked at on site"}'
```

2. Take the report to hand over, and one Excel file with everything in it:

```sh
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?wave=wave-1" -o report.html
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=xlsx&wave=wave-1" -o report.xlsx
curl -sk -H "Authorization: Bearer $T" "$M/api/migration-report?format=plan&wave=wave-1" -o plan.html
```

What stands on every report (customer, logo, project, who signs) is set once with
[POST /api/report-settings](api-reference.md#post-apireport-settings), and all of it is optional.

For scripts there are two CSVs whose columns never move: `format=csv` (one line per machine, with the
[hand-off record](api-reference.md#the-hand-off-record) for the CMDB and backup teams) and
`format=csv&rows=cards` (one line per network card, for firewall rules and DHCP). One machine's
record as JSON (any account that sees it): `GET /api/jobs/jweb01aaaa?handoff=1`. From the command
line: `hcimig ctl report --wave wave-1`, with `--as-plan`, `--open`, `--mark all --yes`, `--xlsx`, `--csv`, `--cards`,
`--lang th`, `--full`.

### Hooks and notifications

Ask your automation before each new VM starts, for every machine, and tell it after each cutover of
`wave-1`:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/hooks" \
  -d '{"scope":"global","point":"before-start","url":"https://automation.example.com/hooks/dns-switch","secret":"<shared secret>"}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/hooks" \
  -d '{"scope":"wave","name":"wave-1","point":"after-cutover","url":"https://automation.example.com/hooks/close-ticket"}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/hooks/test" -d '{"scope":"global","point":"before-start"}'
```

Leave db01 out of the start gate: `{"scope":"machine","name":"jdb01bbbbb","point":"before-start","off":true}`;
check what applies with `GET /api/hooks?job=jdb01bbbbb`.

Tell the operations chat of problems and finished cutovers, and test it:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/notifications" \
  -d '{"destination":{"kind":"webhook","name":"ops chat","url":"https://automation.example.com/notify/ops-chat","events":["problem","cutover-done"]}}'
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/notifications/nd3f9a2b7c1e/test"
```

Add `cutover-start` to `events` for the front desk or the night shift: one message 30 minutes before the planned
cutover of a wave or an application group, one when it starts, and one when it has to wait and until when. If the
time is changed or cancelled after that, one more says so.

Your receiver checks `X-Hcimig-Signature` (HMAC-SHA256 of the body with the shared secret) before it
trusts the body. From the command line: `hcimig ctl hooks show|set|none|remove|test`,
`hcimig ctl notify list|add-webhook|add-line|add-email|set|test|remove|limits`.

### Plan from a list

Import the customer's list (an RVTools export as it is, or a CSV such as `docs/example-list.csv`),
read the assessment, preview it against `vc-a`, apply one wave:

```sh
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/plans?name=estate.csv" \
  -H 'Content-Type: text/csv' --data-binary @estate.csv
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa/preview?connection=vc-a"
curl -sk -H "Authorization: Bearer $T" "$M/api/plans/k3v9x2m1qa/preview?connection=vc-a&state=unmatched"
curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/plans/k3v9x2m1qa/apply" \
  -d '{"connection":"vc-a","waves":["wave-1"],"key":"shop-2027-01"}'
```

Resolve `ambiguous` and `unmatched` rows first (a UUID column, or `refresh=1` when a VM is new). To
fill in the plan columns, download `GET /api/plans/k3v9x2m1qa/csv`, edit it, and import it with
`replace=k3v9x2m1qa`: `changes` says which rows differ. Follow the added machines with
`GET /api/jobs/batch/{batch}`. From the command line: `hcimig ctl list import|show|preview|apply|csv|remove`.

### Backup and restore

1. Download the backup and keep it like a password (it holds every job's token, and the kept sign-ins
   when the manager keeps them; never the admin token):
   ```sh
   curl -sk -H "Authorization: Bearer $T" -o mgr-2026-12-11.json "$M/api/backup" && chmod 600 mgr-2026-12-11.json
   ```
   The file starts:
   ```json
   {"format": "hcimig-backup/1", "manager_id": "3f9c0a12", "created": "2026-12-11T15:18:15Z", "version": "2026.12.11.0900",
    "notice": "This file holds every job's token (it lets a copy connect to this manager), … Keep it like a password; only an admin may download it. …", "state": {…}, …}
   ```
2. On the manager to restore (the same one, or a new one replacing a lost one), stage it:
   ```sh
   curl -sk -H "Authorization: Bearer $T" -H 'X-Hcimig: 1' -X POST "$M/api/restore" --data-binary @mgr-2026-12-11.json
   ```
   ```json
   {"ok": true, "manager_id": "3f9c0a12", "jobs": 3, "archived": 1, "signins": true,
    "applies": "at the next start of the manager: restart it now"}
   ```
3. Restart the manager. At the start the backup is put in place; the files it replaces are kept as
   `*.before-restore-<time>`. The restored manager has the backup's id, so it finds its own snapshots on
   the platforms. The manager keeps its own admin token. A backup whose job or machine ids are not
   plain names is refused as a whole when it is staged (400).

The same with `hcimig ctl backup mgr-2026-12-11.json` (written mode 600) and
`hcimig ctl restore mgr-2026-12-11.json --yes`.

### Audit: who did what

1. Everything one account did in a window:
   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/audit?actor=operator1&since=2026-12-11T14:00:00Z&until=2026-12-11T22:00:00Z"
   ```
   ```json
   {"entries": [
     {"at": "2026-12-11T15:18:41.956Z", "actor": "operator1", "action": "account.login", "target": "operator1", "remote": "192.0.2.50:51234"},
     {"at": "2026-12-11T15:18:41.761Z", "actor": "operator1", "action": "account.password", "target": "operator1", "remote": "192.0.2.50:51234",
      "f": {"ended_sessions": 0}}],
    "next_before": ""}
   ```
2. One kind of action, for example every account change and sign-in:
   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/audit?action_prefix=account.&limit=2"
   ```
   ```json
   {"entries": [
     {"at": "2026-12-11T15:18:42.122Z", "actor": "anonymous", "action": "account.login", "target": "nobody9", "remote": "192.0.2.50:51234",
      "result": "wrong name or password; this address is slowed down", "f": {"remote": "192.0.2.50:51234"}},
     {"at": "2026-12-11T15:18:42.094Z", "actor": "anonymous", "action": "account.login", "target": "nobody4", "remote": "192.0.2.50:51234",
      "result": "wrong name or password", "f": {"remote": "192.0.2.50:51234"}}],
    "next_before": "2026-12-11T15:18:42.094Z"}
   ```
   `result` says why something was refused; absent when it was done.
3. The next page: the same filters with `before=<next_before>`, until `next_before` is `""`:
   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/audit?action_prefix=account.&limit=2&before=2026-12-11T15:18:42.094Z"
   ```
4. What happened to one machine, by its name or its job id:
   ```sh
   curl -sk -H "Authorization: Bearer $T" "$M/api/audit?q=web01"
   ```

There is no `hcimig ctl` command for the audit record; the console shows it under Settings.

## All calls

Every call a script may use. **Who**: `admin` (the admin token, the console password or an admin account), `operator` (operator accounts and admins), `any` (every signed-in account, read-only included), `none` (no sign-in). *(scope)*: a named account that is not an admin only reaches the things of its scope; anything else answers 404 `not found`.

| Method | Path | What it does | Who | |
|---|---|---|---|---|
| | **[Manager and sign-in](api-reference.md#manager-and-sign-in)** | | | |
| GET | /api/auth | what the sign-in page shows (console only) | none | [→](api-reference.md#get-apiauth) |
| POST | /api/setup | first set-up of the console password with the setup code (console only) | none | [→](api-reference.md#post-apisetup) |
| POST | /api/login | sign in: a named account (gives a token), the console password or the admin token | none | [→](api-reference.md#post-apilogin) |
| POST | /api/logout | end the caller's session | any | [→](api-reference.md#post-apilogout) |
| POST | /api/password | change the console (break-glass) password | admin | [→](api-reference.md#post-apipassword) |
| GET | /api/tls | the console's own certificate and the built-in one's fingerprint | admin | [→](api-reference.md#get-apitls) |
| POST | /api/tls | install a certificate for the console | admin | [→](api-reference.md#post-apitls) |
| DELETE | /api/tls | go back to the built-in certificate | admin | [→](api-reference.md#delete-apitls) |
| GET | /api/me | who the caller is, its role, scope and abilities | any | [→](api-reference.md#get-apime) |
| POST | /api/me/password | a named account changes its own password | any (named accounts) | [→](api-reference.md#post-apimepassword) |
| POST | /api/me/second-factor | set up, renew or turn off the second factor of one's own sign-in | any | [→](api-reference.md#post-apimesecond-factor) |
| GET | /api/capabilities | release, API level and feature names of this manager | any | [→](api-reference.md#get-apicapabilities) |
| GET | /api/manager | this manager's id, name, uploaded boot images, new VMs' key | admin | [→](api-reference.md#get-apimanager) |
| POST | /api/manager | set the manager's display name, or replace the admin token | admin | [→](api-reference.md#post-apimanager) |
| GET | /api/manager/address | how machines call this manager: name or IP; who lost it | admin | [→](api-reference.md#get-apimanageraddress) |
| POST | /api/manager/address | give it a name, or take it back | admin | [→](api-reference.md#post-apimanageraddress) |
| GET | /api/manager/network | the manager machine's address, gateway, DNS | admin | [→](api-reference.md#get-apimanagernetwork) |
| PUT | /api/manager/network | change them (rolled back unless confirmed in 60 s; boot image only) | admin | [→](api-reference.md#put-apimanagernetwork) |
| POST | /api/manager/network/confirm | keep the waiting network change | admin | [→](api-reference.md#post-apimanagernetworkconfirm) |
| | **[Accounts](api-reference.md#accounts)** | | | |
| GET | /api/accounts | every named account and its open sessions | admin | [→](api-reference.md#get-apiaccounts) |
| POST | /api/accounts | create an account | admin | [→](api-reference.md#post-apiaccounts) |
| PUT | /api/accounts/{name} | change an account's role, scope, password, disabled; turn its second factor off | admin | [→](api-reference.md#put-apiaccountsname) |
| DELETE | /api/accounts/{name} | remove an account | admin | [→](api-reference.md#delete-apiaccountsname) |
| POST | /api/accounts/{name}/signout | end every session of an account | admin | [→](api-reference.md#post-apiaccountsnamesignout) |
| | **[Connections](api-reference.md#connections)** | | | |
| GET | /api/connections | every connection with its check, collector and readers | any (scope) | [→](api-reference.md#get-apiconnections) |
| POST | /api/connections | add a connection, or sign in to one again | admin; operator (`add_sources`, sources only) | [→](api-reference.md#post-apiconnections) |
| GET | /api/connections/{name} | one connection | any (scope) | [→](api-reference.md#get-apiconnectionsname) |
| DELETE | /api/connections/{name} | remove a connection | admin | [→](api-reference.md#delete-apiconnectionsname) |
| GET | /api/connections/{name}/vms | the platform's VMs, filtered and in pages | any (scope) | [→](api-reference.md#get-apiconnectionsnamevms) |
| GET | /api/connections/{name}/vms?format=csv | the VMs as a machine list to fill in | any (scope) | [→](api-reference.md#get-apiconnectionsnamevmsformatcsv) |
| GET | /api/connections/{name}/tree | datacenter > cluster > host with counts | any (scope) | [→](api-reference.md#get-apiconnectionsnametree) |
| GET | /api/connections/{name}/tree?by=folder | datacenter > VM folders with counts | any (scope) | [→](api-reference.md#get-apiconnectionsnametreebyfolder) |
| GET | /api/connections/{name}/check | the connection's last check | admin | [→](api-reference.md#get-apiconnectionsnamecheck) |
| POST | /api/connections/{name}/check | check the connection again now | admin | [→](api-reference.md#post-apiconnectionsnamecheck) |
| POST | /api/connections/{name}/encrypted-only | read the disks of a Nutanix cluster or an SCP over encrypted connections or not at all | admin | [→](api-reference.md#post-apiconnectionsnameencrypted-only) |
| POST | /api/connections/{name}/certificate | trust the server's new certificate, or the first one of a connection with none pinned | admin | [→](api-reference.md#post-apiconnectionsnamecertificate) |
| POST | /api/connections/{name}/attach | start reading one VM as a source | admin | [→](api-reference.md#post-apiconnectionsnameattach) |
| POST | /api/connections/{name}/detach | stop reading one VM | admin | [→](api-reference.md#post-apiconnectionsnamedetach) |
| GET | /api/connections/{name}/places | where a collector can go | admin | [→](api-reference.md#get-apiconnectionsnameplaces) |
| GET | /api/connections/{name}/options | an HCI's datastores, networks and ISO files | admin | [→](api-reference.md#get-apiconnectionsnameoptions) |
| GET | /api/connections/{name}/collector | the collector and the VMs it reads | admin | [→](api-reference.md#get-apiconnectionsnamecollector) |
| POST | /api/connections/{name}/collector | deploy a collector | admin | [→](api-reference.md#post-apiconnectionsnamecollector) |
| DELETE | /api/connections/{name}/collector | remove the collector | admin | [→](api-reference.md#delete-apiconnectionsnamecollector) |
| POST | /api/connections/{name}/collector/update | update the collector to the manager's build | admin | [→](api-reference.md#post-apiconnectionsnamecollectorupdate) |
| | **[Destinations](api-reference.md#destinations)** | | | |
| GET | /api/destinations | every destination with its check and boot image | admin | [→](api-reference.md#get-apidestinations) |
| POST | /api/destinations | add or replace a destination | admin | [→](api-reference.md#post-apidestinations) |
| GET | /api/destinations/{name}/check | a destination's last check | admin | [→](api-reference.md#get-apidestinationsnamecheck) |
| POST | /api/destinations/{name}/check | check a destination again now | admin | [→](api-reference.md#post-apidestinationsnamecheck) |
| POST | /api/destinations/{name}/rename | rename a destination | admin | [→](api-reference.md#post-apidestinationsnamerename) |
| DELETE | /api/destinations/{name} | forget a destination | admin | [→](api-reference.md#delete-apidestinationsname) |
| | **[Sources and nodes](api-reference.md#sources-and-nodes)** | | | |
| GET | /api/nodes | the nodes, short, filtered and in pages | admin; operator (`free=1`, own scope) | [→](api-reference.md#get-apinodes) |
| GET | /api/nodes/{id} | one node whole | admin; operator (own scope) | [→](api-reference.md#get-apinodesid) |
| DELETE | /api/nodes/{id} | forget a node that belongs to no job | admin | [→](api-reference.md#delete-apinodesid) |
| POST | /api/nodes/{id}/uninstall | have an agent remove itself | admin | [→](api-reference.md#post-apinodesiduninstall) |
| GET | /api/enroll | install commands with an install code | admin; operator (own scope) | [→](api-reference.md#get-apienroll) |
| POST | /api/enroll/renew | renew the new VMs' key now | admin | [→](api-reference.md#post-apienrollrenew) |
| | **[Machines and state](api-reference.md#machines-and-state)** | | | |
| GET | /api/state | the whole state (every job and node, whole); not for polling | admin | [→](api-reference.md#get-apistate) |
| GET | /api/state?slim=1 | the state without each job's log and passes | admin | [→](api-reference.md#get-apistateslim1) |
| GET | /api/state?jobs=0 | the shell: connections, destinations, options; no jobs | admin; operator and read-only (own scope) | [→](api-reference.md#get-apistatejobs0) |
| GET | /api/state?ids={ids} | the state of a few named jobs only | admin | [→](api-reference.md#get-apistateidsids) |
| GET | /api/events | change stream (Server-Sent Events): says when to read again | any | [→](api-reference.md#get-apievents) |
| GET | /api/summary | the Today counts: groups, turns, problems by cause, plans | any (scope) | [→](api-reference.md#get-apisummary) |
| GET | /api/machines | one page of machines, filtered, sorted and counted | any (scope) | [→](api-reference.md#get-apimachines) |
| GET | /api/machines?ref=1 | the same, with the source platform's ref of each VM | any (scope) | [→](api-reference.md#get-apimachinesref1) |
| GET | /api/machines?slim=1 | the same for a list: rows without what it does not show | any (scope) | [→](api-reference.md#get-apimachinesslim1) |
| GET | /api/options | the manager's settings, ceilings and floor | admin | [→](api-reference.md#get-apioptions) |
| POST | /api/options | change settings, ceilings and floor | admin | [→](api-reference.md#post-apioptions) |
| GET | /api/times | how fast copies go, and when: what is set, and what it says now | admin | [→](api-reference.md#get-apitimes) |
| POST | /api/times | set or remove that of everything, a source, a place, a destination or a wave | admin | [→](api-reference.md#post-apitimes) |
| POST | /api/times/ask | when a first copy would be ready with a setting, before it is set | admin; operator (one machine in its scope) | [→](api-reference.md#post-apitimesask) |
| | **[Jobs](api-reference.md#jobs)** | | | |
| POST | /api/jobs | make a migration for one source | operator (scope) | [→](api-reference.md#post-apijobs) |
| GET | /api/jobs/{id} | one job, whole: log, passes, forecast, its nodes | any (scope) | [→](api-reference.md#get-apijobsid) |
| GET | /api/jobs/{id}?handoff=1 | the job with its hand-off record | any (scope) | [→](api-reference.md#get-apijobsidhandoff1) |
| GET | /api/jobs/{id}/cutover-check | what a cutover chosen now would do | any (scope) | [→](api-reference.md#get-apijobsidcutover-check) |
| GET | /api/jobs/{id}/cutover-time | what is known of a time for its cutover: when least and most changes, which of its scheduled jobs are due | any (scope) | [→](api-reference.md#get-apijobsidcutover-time) |
| GET | /api/jobs/{id}/trail | every step of the job, as events | any (scope) | [→](api-reference.md#get-apijobsidtrail) |
| GET | /api/jobs/{id}/bundle | the job's diagnostics bundle (.tar.gz) | any (scope) | [→](api-reference.md#get-apijobsidbundle) |
| GET | /api/jobs/{id}/vm-state | whether the new VM runs, asked of its platform | any (scope) | [→](api-reference.md#get-apijobsidvm-state) |
| GET | /api/jobs/{id}/used-by | who used the source and has not come back to the new VM | any (scope) | [→](api-reference.md#get-apijobsidused-by) |
| GET | /api/jobs/{id}/calls | whom the source connects to, and whom of them the new VM has reached | any (scope) | [→](api-reference.md#get-apijobsidcalls) |
| PUT | /api/jobs/{id}/target | change where the machine goes | operator (scope) | [→](api-reference.md#put-apijobsidtarget) |
| POST | /api/jobs/{id}/addresses | another address on the new VM than on its source | operator (scope) | [→](api-reference.md#post-apijobsidaddresses) |
| | **[Job actions](api-reference.md#job-actions)** | | | |
| POST | /api/jobs/{id}/sync | start a copy now | operator (scope) | [→](api-reference.md#post-apijobsidsync) |
| POST | /api/jobs/{id}/verify | a copy that compares every block | operator (scope) | [→](api-reference.md#post-apijobsidverify) |
| POST | /api/jobs/{id}/start | make the new VM if needed, then copy | operator (scope) | [→](api-reference.md#post-apijobsidstart) |
| POST | /api/jobs/{id}/stop | stop the running copy, take back what waits, or give up a held cutover | operator (scope) | [→](api-reference.md#post-apijobsidstop) |
| POST | /api/jobs/{id}/stop-retry | cancel a pending automatic retry | operator (scope) | [→](api-reference.md#post-apijobsidstop-retry) |
| POST | /api/jobs/{id}/pause | nothing starts by itself until resumed | operator (scope) | [→](api-reference.md#post-apijobsidpause) |
| POST | /api/jobs/{id}/resume | end a pause | operator (scope) | [→](api-reference.md#post-apijobsidresume) |
| POST | /api/jobs/{id}/provision | make the new VM on the destination | operator (scope) | [→](api-reference.md#post-apijobsidprovision) |
| POST | /api/jobs/{id}/bind | use a booted VM as the new VM | operator (scope) | [→](api-reference.md#post-apijobsidbind) |
| POST | /api/jobs/{id}/reimage | restart the new VM from the current boot image | operator (scope) | [→](api-reference.md#post-apijobsidreimage) |
| POST | /api/jobs/{id}/remove-half-made | delete a VM a failed creation left | operator (scope) | [→](api-reference.md#post-apijobsidremove-half-made) |
| POST | /api/jobs/{id}/tidy-source | try again to remove a snapshot a copy left on the source | operator (scope) | [→](api-reference.md#post-apijobsidtidy-source) |
| POST | /api/jobs/{id}/accept-clock | a person's word to copy although the clock of the VM's host differs from hcimig's | operator (scope) | [→](api-reference.md#post-apijobsidaccept-clock) |
| POST | /api/jobs/{id}/start-from-copy | the source is gone: start the new VM from its last good copy, without a final one | operator (scope) | [→](api-reference.md#post-apijobsidstart-from-copy) |
| POST | /api/jobs/{id}/mark-checked | a person's word that the new VM is in order after its cutover | operator (scope) | [→](api-reference.md#post-apijobsidmark-checked) |
| POST | /api/jobs/{id}/see-why | read the disks of a new VM that does not start, to say why | operator (scope) | [→](api-reference.md#post-apijobsidsee-why) |
| POST | /api/jobs/{id}/see-why-end | end that, and give the new VM its own disk back | operator (scope) | [→](api-reference.md#post-apijobsidsee-why-end) |
| POST | /api/jobs/{id}/source-take | a machine asks from another network to go on as the source: it is the same machine | operator (scope) | [→](api-reference.md#post-apijobsidsource-take) |
| POST | /api/jobs/{id}/claim-take | the new VM came back with another address: take it | operator (scope) | [→](api-reference.md#post-apijobsidclaim-take) |
| POST | /api/jobs/{id}/claim-keep | two claim the new VM: keep the first | operator (scope) | [→](api-reference.md#post-apijobsidclaim-keep) |
| POST | /api/jobs/{id}/claim-recreate | two claim the new VM: make it again | operator (scope) | [→](api-reference.md#post-apijobsidclaim-recreate) |
| POST | /api/jobs/{id}/takeover | remove a gone manager's snapshots of this machine | admin | [→](api-reference.md#post-apijobsidtakeover) |
| POST | /api/jobs/{id}/test-start | a test start on a clone of the new VM | operator (scope) | [→](api-reference.md#post-apijobsidtest-start) |
| POST | /api/jobs/{id}/test-end | remove the test VM | operator (scope) | [→](api-reference.md#post-apijobsidtest-end) |
| POST | /api/jobs/{id}/cutover | start the cutover | operator (scope) | [→](api-reference.md#post-apijobsidcutover) |
| POST | /api/jobs/{id}/cutover-at | plan the cutover for a time, or drop the plan | operator (scope) | [→](api-reference.md#post-apijobsidcutover-at) |
| POST | /api/jobs/{id}/accept-unreadable | cut over with zeros where the source could not be read | operator (scope) | [→](api-reference.md#post-apijobsidaccept-unreadable) |
| POST | /api/jobs/{id}/accept-role | a person's word for a domain controller | operator (scope) | [→](api-reference.md#post-apijobsidaccept-role) |
| POST | /api/jobs/{id}/accept-live | a person's word for a copy that may not be of one moment | operator (scope) | [→](api-reference.md#post-apijobsidaccept-live) |
| POST | /api/jobs/{id}/accept-stay-behind | a person's word for disks that are not copied | operator (scope) | [→](api-reference.md#post-apijobsidaccept-stay-behind) |
| POST | /api/jobs/{id}/accept-address | do not wait for a machine that has the new VM's IP address | operator (scope) | [→](api-reference.md#post-apijobsidaccept-address) |
| POST | /api/jobs/{id}/boot | start the new VM of a cutover that stopped before the start | operator (scope) | [→](api-reference.md#post-apijobsidboot) |
| POST | /api/jobs/{id}/source-off | tell the source again, then start the new VM | operator (scope) | [→](api-reference.md#post-apijobsidsource-off) |
| POST | /api/jobs/{id}/cut-power | cut the power of a source that is still shutting down | operator (scope) | [→](api-reference.md#post-apijobsidcut-power) |
| POST | /api/jobs/{id}/old-off | shut the source down after the cutover | operator (scope) | [→](api-reference.md#post-apijobsidold-off) |
| POST | /api/jobs/{id}/start-vm | start the new VM of a finished migration | operator (scope) | [→](api-reference.md#post-apijobsidstart-vm) |
| POST | /api/jobs/{id}/handover | hand the new VM to SCP again | operator (scope) | [→](api-reference.md#post-apijobsidhandover) |
| POST | /api/jobs/{id}/start-anyway | start the new VM after a failed SCP hand-over | operator (scope) | [→](api-reference.md#post-apijobsidstart-anyway) |
| POST | /api/jobs/{id}/go-back | undo a finished cutover | operator (scope) | [→](api-reference.md#post-apijobsidgo-back) |
| POST | /api/jobs/{id}/settings | change a machine's settings after set-up | operator (scope) | [→](api-reference.md#post-apijobsidsettings) |
| POST | /api/jobs/{id}/source-after | what is done to the source at the cutover | operator (scope) | [→](api-reference.md#post-apijobsidsource-after) |
| POST | /api/jobs/{id}/interval | a copy every N minutes | operator (scope) | [→](api-reference.md#post-apijobsidinterval) |
| POST | /api/jobs/{id}/virtio | the new VM's disk type after the cutover | operator (scope) | [→](api-reference.md#post-apijobsidvirtio) |
| POST | /api/jobs/{id}/change-record | how far the source's record of changes is trusted | operator (scope; `trusted` admin) | [→](api-reference.md#post-apijobsidchange-record) |
| POST | /api/jobs/{id}/rename | the new VM's name, until it is made | operator (scope) | [→](api-reference.md#post-apijobsidrename) |
| POST | /api/jobs/{id}/set-wave | put the machine in a wave, or take it out | operator (scope, its waves) | [→](api-reference.md#post-apijobsidset-wave) |
| POST | /api/jobs/{id}/set-app-group | put the machine in an application group | operator (scope, its groups) | [→](api-reference.md#post-apijobsidset-app-group) |
| POST | /api/jobs/{id}/delete | remove the machine from hcimig | operator (scope) | [→](api-reference.md#post-apijobsiddelete) |
| | **[Actions on many machines](api-reference.md#actions-on-many-machines)** | | | |
| POST | /api/machines/act | one action on many machines, by ids or by filter | operator (scope) | [→](api-reference.md#post-apimachinesact) |
| GET | /api/machines/act/{id} | progress of an operation (hand-over, remove with VM) | operator (own) | [→](api-reference.md#get-apimachinesactid) |
| GET | /api/machines/act/{id}?since={cursor} | the operation, only what was added since | operator (own) | [→](api-reference.md#get-apimachinesactidsincecursor) |
| | **[Batches](api-reference.md#batches)** | | | |
| POST | /api/jobs/batch | add many VMs of a connection, in the background | operator (scope) | [→](api-reference.md#post-apijobsbatch) |
| POST | /api/jobs/batch?rows=1 | the same, the answer with the machine rows added | operator (scope) | [→](api-reference.md#post-apijobsbatchrows1) |
| GET | /api/jobs/batch | the batches kept, newest first | any (scope) | [→](api-reference.md#get-apijobsbatch) |
| GET | /api/jobs/batch/{id} | one batch with its items | any (scope) | [→](api-reference.md#get-apijobsbatchid) |
| GET | /api/jobs/batch/{id}?since={cursor} | one batch, only the items changed since | any (scope) | [→](api-reference.md#get-apijobsbatchidsincecursor) |
| GET | /api/jobs/batch/{id}?rows=1 | one batch with the machine rows of the jobs it added | any (scope) | [→](api-reference.md#get-apijobsbatchidrows1) |
| POST | /api/jobs/batch/{id}/cancel | cancel a running batch | operator (scope) | [→](api-reference.md#post-apijobsbatchidcancel) |
| | **[Mappings](api-reference.md#mappings)** | | | |
| GET | /api/mappings | the mapping rules and site defaults | admin | [→](api-reference.md#get-apimappings) |
| PUT | /api/mappings | replace the mapping rules and site defaults | admin | [→](api-reference.md#put-apimappings) |
| POST | /api/mappings/resolve | dry run: where the rules send these VMs, and whether it fits | operator (scope) | [→](api-reference.md#post-apimappingsresolve) |
| POST | /api/mappings/networks | the networks of the machines that a rule or a batch takes, with their VLANs | operator (scope) | [→](api-reference.md#post-apimappingsnetworks) |
| | **[Waves](api-reference.md#waves)** | | | |
| GET | /api/waves | waves with state and counts | any (waves in scope) | [→](api-reference.md#get-apiwaves) |
| POST | /api/waves | create a wave | admin | [→](api-reference.md#post-apiwaves) |
| GET | /api/waves/{wave} | one wave, its machines and counts | any (wave in scope) | [→](api-reference.md#get-apiwaveswave) |
| PUT | /api/waves/{wave} | replace a wave's settings | admin | [→](api-reference.md#put-apiwaveswave) |
| DELETE | /api/waves/{wave} | remove a wave | admin | [→](api-reference.md#delete-apiwaveswave) |
| GET | /api/waves/{wave}/together | machines that may be missing in the wave | any (wave in scope) | [→](api-reference.md#get-apiwaveswavetogether) |
| GET | /api/waves/{wave}/cutover-time | what is known of a time for the cutover of its machines, and when they are finished | any (wave in scope) | [→](api-reference.md#get-apiwaveswavecutover-time) |
| POST | /api/waves/{wave}/add | put machines into a wave | operator (wave in scope) | [→](api-reference.md#post-apiwaveswaveadd) |
| POST | /api/waves/{wave}/remove | take machines out of a wave | operator (wave in scope) | [→](api-reference.md#post-apiwaveswaveremove) |
| POST | /api/waves/{wave}/start-copies | start every copy of a wave | operator (wave in scope) | [→](api-reference.md#post-apiwaveswavestart-copies) |
| POST | /api/waves/{wave}/plan-cutover | plan the wave's cutovers | operator (wave in scope) | [→](api-reference.md#post-apiwaveswaveplan-cutover) |
| POST | /api/waves/{wave}/pause | pause every machine of a wave | operator (wave in scope) | [→](api-reference.md#post-apiwaveswavepause) |
| POST | /api/waves/{wave}/resume | resume every machine of a wave | operator (wave in scope) | [→](api-reference.md#post-apiwaveswaveresume) |
| POST | /api/waves/{wave}/release-hold | let a held wave's cutovers go on | operator (wave in scope) | [→](api-reference.md#post-apiwaveswaverelease-hold) |
| POST | /api/waves/{wave}/rename | rename a wave | admin | [→](api-reference.md#post-apiwaveswaverename) |
| | **[Application groups](api-reference.md#application-groups)** | | | |
| GET | /api/app-groups | application groups | any (groups in scope) | [→](api-reference.md#get-apiapp-groups) |
| POST | /api/app-groups | create a group | operator | [→](api-reference.md#post-apiapp-groups) |
| GET | /api/app-groups/{group} | one group, members, cutover | any (group in scope) | [→](api-reference.md#get-apiapp-groupsgroup) |
| PUT | /api/app-groups/{group} | change a group's note and times | operator (group in scope) | [→](api-reference.md#put-apiapp-groupsgroup) |
| DELETE | /api/app-groups/{group} | remove a group | operator (group in scope) | [→](api-reference.md#delete-apiapp-groupsgroup) |
| GET | /api/app-groups/{group}/together | machines that may be missing in the group | any (group in scope) | [→](api-reference.md#get-apiapp-groupsgrouptogether) |
| GET | /api/app-groups/{group}/cutover-time | what is known of a time for the cutover of its machines, and when they are finished | any (group in scope) | [→](api-reference.md#get-apiapp-groupsgroupcutover-time) |
| POST | /api/app-groups/{group}/add | put machines into a group | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupadd) |
| POST | /api/app-groups/{group}/remove | take machines out of a group | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupremove) |
| POST | /api/app-groups/{group}/set-tier | change machines' tier | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupset-tier) |
| POST | /api/app-groups/{group}/rename | rename a group | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgrouprename) |
| POST | /api/app-groups/{group}/cutover | cut the group over now | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupcutover) |
| POST | /api/app-groups/{group}/plan | plan or drop the group's cutover | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupplan) |
| POST | /api/app-groups/{group}/retry | held cutover: try again or wait | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupretry) |
| POST | /api/app-groups/{group}/start-good | held cutover: go on without some | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupstart-good) |
| POST | /api/app-groups/{group}/give-up | give a group's cutover up | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupgive-up) |
| POST | /api/app-groups/{group}/go-back | the whole group back to its sources after its cutover | operator (group in scope) | [→](api-reference.md#post-apiapp-groupsgroupgo-back) |
| | **[Plans from a list](api-reference.md#plans-from-a-list)** | | | |
| GET | /api/plans | imported lists | any (own lists) | [→](api-reference.md#get-apiplans) |
| POST | /api/plans | import a list | operator | [→](api-reference.md#post-apiplans) |
| GET | /api/plans/{id} | one list with its assessment | operator (own list) | [→](api-reference.md#get-apiplansid) |
| GET | /api/plans/{id}?rows=1 | a page of a list's rows | operator (own list) | [→](api-reference.md#get-apiplansidrows1) |
| DELETE | /api/plans/{id} | remove a list | operator (own list) | [→](api-reference.md#delete-apiplansid) |
| GET | /api/plans/{id}/csv | a list as hcimig's CSV | operator (own list) | [→](api-reference.md#get-apiplansidcsv) |
| GET | /api/plans/{id}/preview | what applying a list would do | operator (own list) | [→](api-reference.md#get-apiplansidpreview) |
| POST | /api/plans/{id}/apply | apply a list to a connection | operator (own list) | [→](api-reference.md#post-apiplansidapply) |
| | **[SCP](api-reference.md#scp)** | | | |
| GET | /api/connections/{name}/scp | an SCP's resource pools and their state | admin | [→](api-reference.md#get-apiconnectionsnamescp) |
| GET | /api/connections/{name}/scp/tenants | an SCP's tenants, searched and paged | admin | [→](api-reference.md#get-apiconnectionsnamescptenants) |
| GET | /api/connections/{name}/scp/place | a tenant's groups, networks and quota in a pool | admin | [→](api-reference.md#get-apiconnectionsnamescpplace) |
| PUT | /api/connections/{name}/scp/pools/{az} | link a pool to an HCI connection by hand | admin | [→](api-reference.md#put-apiconnectionsnamescppoolsaz) |
| GET | /api/connections/{name}/scp/pools/{az}/route | what an SCP destination of a pool can use | admin | [→](api-reference.md#get-apiconnectionsnamescppoolsazroute) |
| POST | /api/connections/{name}/scp/pools/{az}/route | save a pool's SCP destination | admin | [→](api-reference.md#post-apiconnectionsnamescppoolsazroute) |
| | **[Hooks](api-reference.md#hooks)** | | | |
| GET | /api/hooks | cutover hooks | admin | [→](api-reference.md#get-apihooks) |
| GET | /api/hooks?job={id} | hooks that apply to one machine | admin | [→](api-reference.md#get-apihooksjobid) |
| POST | /api/hooks | set a hook | admin | [→](api-reference.md#post-apihooks) |
| DELETE | /api/hooks | remove a hook | admin | [→](api-reference.md#delete-apihooks) |
| POST | /api/hooks/test | call a hook now | admin | [→](api-reference.md#post-apihookstest) |
| | **[Notifications](api-reference.md#notifications)** | | | |
| GET | /api/notifications | notification settings and destinations | admin | [→](api-reference.md#get-apinotifications) |
| POST | /api/notifications | change settings, add or change a destination | admin | [→](api-reference.md#post-apinotifications) |
| DELETE | /api/notifications/{id} | remove a destination | admin | [→](api-reference.md#delete-apinotificationsid) |
| POST | /api/notifications/{id}/test | send a test message | admin | [→](api-reference.md#post-apinotificationsidtest) |
| | **[Reports](api-reference.md#reports)** | | | |
| GET | /api/migration-report | the HTML report | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-report) |
| GET | /api/migration-report?format=plan | the plan of what is still to be cut over, to print and have approved | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-reportformatplan) |
| GET | /api/migration-report?format=xlsx | the report as one Excel file | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-reportformatxlsx) |
| GET | /api/migration-report/open | what the report leaves open, and what is marked as done | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-reportopen) |
| POST | /api/migration-report/marks | mark points of the report as done, or as open again | admin; operator (own scope) | [→](api-reference.md#post-apimigration-reportmarks) |
| GET | /api/migration-report?format=csv | report CSV for scripts, one line per machine | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-reportformatcsv) |
| GET | /api/migration-report?format=csv&rows=cards | report CSV, one line per card | admin; operator and read-only (own scope) | [→](api-reference.md#get-apimigration-reportformatcsvrowscards) |
| GET | /api/report-settings | what stands on every report: customer, logo, project, signatures | admin | [→](api-reference.md#get-apireport-settings) |
| POST | /api/report-settings | set it | admin | [→](api-reference.md#post-apireport-settings) |
| | **[Audit](api-reference.md#audit)** | | | |
| GET | /api/audit | the audit record, newest first, filtered and paged | admin | [→](api-reference.md#get-apiaudit) |
| | **[Housekeeping](api-reference.md#housekeeping)** | | | |
| GET | /api/archive | search the archived (finished) machines | admin | [→](api-reference.md#get-apiarchive) |
| POST | /api/archive/run | archive what is due now | admin | [→](api-reference.md#post-apiarchiverun) |
| GET | /api/backup | the whole manager as one file | admin | [→](api-reference.md#get-apibackup) |
| POST | /api/restore | stage a backup for the next start | admin | [→](api-reference.md#post-apirestore) |
| GET | /api/bundle | the manager's diagnostics of the last 24 hours (tar.gz) | admin | [→](api-reference.md#get-apibundle) |
| | **[Other sites](api-reference.md#other-sites)** | | | |
| GET | /api/wan | settings for other sites, the firewall rule, remote nodes, join codes | admin | [→](api-reference.md#get-apiwan) |
| POST | /api/wan | switch other sites on or off, public address, allow-list | admin | [→](api-reference.md#post-apiwan) |
| POST | /api/wan/codes | make a join code with its install commands | admin | [→](api-reference.md#post-apiwancodes) |
| DELETE | /api/wan/codes/{id} | revoke a join code | admin | [→](api-reference.md#delete-apiwancodesid) |
| | **[Calls hcimig's own programs use](api-reference.md#calls-hcimigs-own-programs-use)** | | | |
| GET | /dl/site.iso | the boot image for powered-off sources or a manual job | admin | [→](api-reference.md#get-dlsiteiso) |
| GET | /dl/auto | the agent build for the asking machine | none | [→](api-reference.md#get-dlauto) |
| GET | /dl/{file} | a download by plain name | none | [→](api-reference.md#get-dlfile) |

### Calls only hcimig's own programs use

Not for scripts: hcimig's agents, readers, boot images and the console use them, with credentials a script does not have. They may change without notice. See [Calls hcimig's own programs use](api-reference.md#calls-hcimigs-own-programs-use) for the few details an integrator needs.

| Method | Path | What it does | Credential |
|---|---|---|---|
| POST | /api/node/register | a node enrolls | install or join code, or node credentials |
| POST | /api/node/poll | a node asks for work (long poll) | node credentials |
| POST | /api/node/report | a node reports the end of a command | node credentials |
| POST | /api/node/install | an agent's install command reports what it did | node credentials |
| POST | /api/node/logs | a node sends a batch of its log | node credentials |
| POST | /api/node/child-code | a collector or Hyper-V host asks a code for a reader | node credentials |
| POST | /api/node/role | a boot image asks what it is | install code or new VMs' key |
| POST | /api/node/look | a boot image that looks at the disks of a new VM says what it found | the code of that look |
| GET | /api/node/relay | a node's copy data through the public listener | node credentials |
| POST | /api/tools-report | a migrated VM reports its guest tools install | the job's report code |
| GET | / and /ui/{file} | the web console | none (the console then signs in) |

