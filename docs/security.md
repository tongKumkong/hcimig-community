# hcimig manager: what it keeps, what leaves it, who may do what

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

Written from the code (`internal/manager`). Where this and the code
disagree, the code is right and this file is out of date.

What hcimig changes on sources, platforms and new VMs, and how to audit it: [changes.md](changes.md).

## 1. What is stored where

Everything lives in the manager's data directory (`hcimig-data/` next to
the binary, or the data disk of the boot image). Files are written `0600`
(`manager.crt`, a public certificate, `0644`) through a temporary file,
fsync and rename. With `data_in_memory` (the
boot image without a data disk) nothing below survives a restart.

| file | holds | secret? |
|---|---|---|
| `state/index.json`, `state/jobs/<id>.json`, `state/nodes/<id>.json` (`state.json` is only a stub that makes an older release refuse to start) | jobs, nodes, connections (name, URL, user, thumbprint, never a password), destinations, mapping rules, waves, accounts, options | **yes**: each job's `token` (lets a copy connect to the relay), each node's `secret`, the new VMs' keys, the manager's own key, the old enrollment secret, the console password hash and each account's password hash (PBKDF2-SHA256) |
| `admin-token` | the break-glass admin token the CLI reads | **yes** |
| `manager.crt`, `manager.key` | the manager's TLS certificate and key for nodes | **key: yes** |
| `joblogs/<id>.jsonl`, `plans/` | each job's log; the imported machine lists | masked like every log |
| `signins.json` + `signins.key` | platform passwords and SCP secret keys, AES-256-GCM, the key in the second file | **yes**; both on the same disk on purpose (the manager must sign in after a restart with nobody there). Not written when "Keep platform sign-ins" is off or the data is in memory |
| `archive.json` | finished machines moved out of the state (name, origin, destination, target, report) | no secrets |
| `logs/audit.jsonl` (rotated) | who did what: actor, action, target, result, address | no secrets (values pass `trace.Redact`) |
| `logs/…` (trace) | every step of every job | passwords, tokens and keys are registered with `trace.Secret` and masked; URLs keep no user info |
| `console-cert.pem`, `console-key.pem` | the console's TLS certificate and key | **key: yes** |
| `console-settings.json` | the boot image's network settings (address, gateway, DNS) | no |
| `restore-pending.json` | a backup waiting to be applied at the next start | **yes** (a backup, below) |
| `restore-applied-<stamp>.json`, `*.before-restore-<stamp>` | the backup once applied; the files it replaced | **yes**: as a backup and as the state; delete them once the restore is confirmed |
| `setup-code`, `reset-password` | the one-time code for the first password; a file an operator creates to reset it | the code: yes, until used |

Kept only in memory: console sessions (cookie), account sessions (by the
SHA-256 of the bearer token, never the token), failed sign-in counters,
SCP's cached figures (10 minutes), operations of `/api/machines/act`.

**Never in an API answer**: passwords, SCP secret keys, password hashes,
node secrets, the new VMs' key and the old enrollment secret (not even
in a download), the admin token, a job's token (`GET /api/jobs/{id}` and
`/api/state` leave it out). The SCP access key is shown masked.

## 2. What leaves the manager

The manager calls out to nothing on the internet by itself. It talks to:

- **Source platforms** (vCenter / ESXi, Nutanix Prism, Hyper-V through a
  node on the host): sign-in, inventory, snapshots of the VM being copied
  (its own, named with the manager's id), and — only when an operator
  chose it for that machine — shutting down or disconnecting the source
  at the cutover. The default is to leave the source as it is.
- **HCI** (destination): creating, starting and switching the new VMs,
  uploading the boot image.
- **SCP**: signed API calls with the access key; the secret key never
  leaves (requests are signed with it, AK/SK). Reads pools, tenants,
  quotas, networks; at a cutover hands the new VM over (allocate, place,
  start, verify).
- **Nodes** (collectors, agents, receivers): commands on their poll, and
  for a copy the job's token so sender and receiver can meet at the
  relay. A node proves itself with its own secret.
- **The console and the CLI**: the API over TLS on the admin listener.
- **Addresses an admin set** (section 9): a chat webhook or an SMTP relay for
  notifications, and the customer's own automation for cutover hooks.
  Nothing is called until an admin sets one.

A **backup** (`GET /api/backup`) is the state (job tokens, node secrets,
account hashes), the archive and the job logs; the admin token is left out unless
sign-ins are kept, in which case the file also carries `signins.json`
and its key, i.e. every platform password. The file says so in its
`notice` field.

## 3. Who may do what

Three ways in:

- **Break-glass admin**: the console password (cookie session, 12 h) or
  the admin token (CLI, `Authorization: Bearer`). Everything.
- **Named accounts** (`/api/accounts`), each with a role and a scope
  (connections, destinations, `scp/tenant`s, waves, may add sources):

| | admin | operator | read-only |
|---|---|---|---|
| `/api/machines`, `/api/summary`, `/api/me`, `/api/waves`, `/api/connections` (list), `/api/capabilities`, events | all | in scope | in scope |
| `/api/plans` (machine lists), `/api/app-groups` | all | own lists / groups whose machines are all in scope | the same |
| a connection's VMs and tree | all | in scope | in scope |
| a job, its trail; batches; act operations | all | in scope / own | jobs in scope |
| create jobs, batches, act on machines, set a job's target, resolve | yes | in scope (what is named is checked against the scope) | no |
| wave actions (on machines in scope; renaming a wave is admin only) | yes | waves in scope | no |
| add a source connection | yes | only with `add_sources` | no |
| take a machine over from another manager | yes | **no** | no |
| mappings, destinations, SCP pools, settings, network, accounts, audit, archive, **backup, restore**, TLS, updates | yes | no | no |
| own password (`POST /api/me/password`) | yes | yes | yes |

Anything not listed is refused (`403`) for operators and read-only
accounts; something outside the scope answers `404`, as if it did not
exist.

**The scope rule** (one function, `inScope` in
`internal/manager/accounts.go`, used for seeing and for acting): a machine
is in an account's scope only when its **source side** (a connection
granted to the account or added by it; an agent source only for a job the
account created or a node enrolled with the account's install code) **and** its **destination side** (the destination, or the
SCP tenant) are both in scope. A machine with no destination yet is decided
by its source. A wave scope narrows further and never grants: a
destination-only operator never sees machines from sources it was not given.

The job bundle for a limited account carries only the connections in its
scope and only this job's own events; the whole-manager bundle
(`/api/bundle`) is admin only. Platform certificates (accepting a changed
one) are admin only.

## 4. Sign-in protection

- **Console password / admin token** (sign-in at `POST /api/login`; a
  wrong Bearer token on another route is answered `401` and not counted):
  per address, 5 wrong tries free,
  then a lockout that doubles from 2 s up to 15 min (`guard.go`); every
  sign-in and every failure is in the audit (`console.login`) and the
  trace.
- **Named accounts**: the same per-address slow-down (so trying many names
  from one place slows down like many passwords), plus per name: 5 wrong
  passwords within a minute are meant to lock that name for a minute (see
  section 6, what is left open). An unknown name,
  a disabled account and a wrong password answer the same `401` "wrong
  name or password" after the same work (a dummy hash check), so names
  cannot be found out. Every sign-in and failure is audited
  (`account.login`, with the address). At most 10,000 names are counted;
  stale ones are dropped first.
- **Sessions of named accounts**: end 12 h after the sign-in, or after
  2 h unused; on sign-out; when the password changes (all other sessions
  of that account); when an admin disables or deletes the account or
  calls `POST /api/accounts/{name}/signout`.
- **Passwords**: PBKDF2-SHA256, 210,000 iterations, a 16-byte salt, a
  32-byte key; the console password needs at least 10 characters, an
  account's at least 12.
  Changing one's own password needs the current one (same slow-down).

## 5. The other outward-facing calls

- `PUT /api/manager/network` (admin): only on the boot image; the address,
  gateway and DNS are parsed as IP addresses, the card name must be a
  plain interface name of this computer; the change rolls back by itself
  after 60 s unless confirmed. Audited.
- `POST /api/restore` (admin): must be an hcimig backup whose state
  belongs to its manager id; staged in `restore-pending.json` (0600),
  applied at the next start. Audited with the counts.
- `POST /api/jobs/{id}/takeover` (admin): only adds the other manager's id
  to the job; the next copy removes that manager's snapshots of the
  source VM. Audited.
- SCP connection: the secret key is accepted on `POST /api/connections`,
  kept in memory and (when sign-ins are kept) in the vault; it is not in
  `state.json`, any answer or a backup without kept sign-ins, and masked in
  logs (tested in `hardening_test.go`).
- Install commands (*Add a machine*, on the LAN and for a remote source
  alike): the program runs as root, so it comes only from this manager.
  PowerShell checks the certificate's SHA-256 (the manager's or the
  console certificate); curl pins their keys where it knows
  `--pinnedpubkey`, and in every case the Linux command runs the file
  only when its SHA-256 is one of the Linux builds this manager serves
  (printed in the command), so an old curl (RHEL/CentOS 6 and 7) still
  works. Where curl cannot speak TLS 1.2 at all (RHEL/CentOS 6 before
  6.7) the command fetches the file with `wget`, which checks **no
  certificate** there: the SHA-256 check alone decides what is run (a
  listener in the middle can see the request, which carries no secret,
  and can make the download fail, not replace the program). A command
  copied before the manager's builds were updated refuses the new file:
  copy it again.
- A job's `params` cannot change a destination's connection, address,
  certificate pin, sign-in or boot ISO (`internal/manager/jobparams.go`).

- `POST /api/tools-report` (no sign-in): guarded by the job's **tools
  report code**, below.
- `POST /api/node/install` (node credentials): the agent's install
  command, `agent --uninstall` and a failed self-update say how it went.
  Nothing new is open: it is the node's own secret, for that node only.
  Its text (service status, journal, Task Scheduler output, a SELinux
  denial) is capped at 16 KiB (the body at 64 KiB) and masked like every log.

### The tools report code

- **What it can do**: send reports about the guest tools install of one
  job (`POST /api/tools-report`), nothing else. It is not a node secret,
  not an enrolment code, opens no admin or node route, and reads nothing
  (tested in `toolsreport_test.go`). The worst a holder can do is write
  false or noisy tools reports into that one job's trail, at most 40 of at
  most 16 KiB each, every string capped and masked; the platform's own
  word stays the truth for "installed".
- **How the manager keeps it**: a new random code per cutover, kept only
  as its SHA-256 in the job's state (never shown by the API), compared in
  constant time.
  It expires 7 days after the cutover (7 days after the new VM's start
  once it started), is used up after 40 reports, is taken back when a
  final pass schedules no tools or the install has said its last word and
  the platform reports the tools, and goes with the job when the job is
  deleted. Wrong codes from one address are locked out like failed
  sign-ins.
- **Where it lies in the guest**: Linux `/var/lib/hcimig-tools/report.conf`,
  mode 0600 (root only); Windows `%SystemRoot%\Temp\hcimig-firstboot\report.conf`,
  rights cut to SYSTEM and Administrators by SID before any report (the
  file is deleted where that fails). Removed when the install ends for
  good (installed, or gave up). The manager masks the code in its own
  logs.
- **TLS, decided plainly**: a report is sent over HTTPS to the manager's
  addresses. The manager's key is checked where the system's tool can:
  curl with `--pinnedpubkey` (the manager's and the console certificate's
  keys) and PowerShell (the certificate's SHA-256 fingerprint). Where it
  cannot (wget, or a curl too old to pin), the report is **sent without
  checking the certificate** and says so (`tls: unchecked`). wget is used
  when the system has no curl, and after a curl that could not agree on
  an encrypted connection at all (its status 35: RHEL/CentOS 6 before
  6.7 cannot speak TLS 1.2 with curl and can with wget) and is too old
  to pin anyway; never in place of a curl that can check the key. The reason:
  the reports are worth more than what a listener in the middle would
  learn, which is the tools output and a code good only for this job's
  tools reports. If that trade is not acceptable at a site, switch the
  guest tools off for those jobs (job parameter `guest_tools=off`, or
  the manager-wide setting): then no code is issued and nothing is placed.

## 6. Nodes: who a node is, and who may enroll

A node (an agent in a source, the receiver in a new VM, a collector, a
Hyper-V host agent) registers with the manager once with a credential and
then proves itself with its own id and secret.

**In one sentence: with an agent code a person can add fake sources inside
that code's scope until it expires, and nothing else.**

### The credentials (`internal/manager/credentials.go`)

No single secret serves every node: each credential below creates only
its own kind of node.

| credential | where it is | creates | lives |
|---|---|---|---|
| **install code** (agent code) | the commands under *Add a machine* (`/api/enroll`), made for the person who opens it | agents only, any number, in the source scope of the account that made it (`Node.Account`) | 24 h, or 7 / 30 days ("valid for"); revocable; listed for admins in Settings (`/api/wan/codes`) |
| **source image code** | the image a person downloads for powered-off sources (`/dl/site.iso`, `hcimig manager --iso`) | agents only (scoped like the account that downloaded it) | 30 days; the date is in the download (`X-Hcimig-Code-Expires`) |
| **job code** | the image for the hand-made VM of a *manual* destination (`/dl/site.iso?job=ID`) | one receiver, bound to that job | one use, 7 days |
| **new VMs' key** (receiver key) | only in the boot image the manager uploads to a destination itself | receivers only, and only with the MAC addresses of a new VM (below); on the public listener only while *New VMs report in through the public address* is on (Settings → Other sites, off by default) | renews by itself every 30 days and on demand (`POST /api/enroll/renew`); an older generation stays only while new VMs created with it remain |
| **HCI source code** | the role answer to an HCI source VM started from the boot image | that one agent | one use, 24 h |
| manager's own key | given by the manager to its own local readers (agentless VMware) | agents only, never from the public listener | permanent, never shown |
| collector / Hyper-V codes | the console's commands to add a collector or a Hyper-V host | that collector / one Hyper-V host | one use, 24 h (the same node may use it again) |

**The Hyper-V host agent as a service.** The Hyper-V code is used
once, in memory, by the install command. The host's own id and secret are
then kept in `%ProgramData%\hcimig\hyperv-host.json`, beside the agent's
`node.json` and with the same access: SYSTEM and Administrators only. The
service proves itself with that file only; it keeps no code, and each of
its readers asks the manager for a one-time code of its own (the manager
gives those to any Hyper-V host or collector that proves its own id and
secret). Stopping or removing the service by hand goes through a request
file in the same folder, so only SYSTEM and Administrators can ask it.

**A receiver is admitted only when both hold**: the key of the image
generation the manager created that very VM with (`Job.ImageGen`) **and**
the MAC addresses of a new VM the manager created that is still waiting for
its first report. A key alone, or MAC addresses alone, admit nothing. The
key is never in an API answer, the console, the CLI or a download.

**The old shared enrollment secret** of a manager that had one: it enrols
**agents** for 7 days after the keys were made (the console's notices say
until when) and is then refused; for receivers it is accepted only as
generation 0, i.e. by the rule above, for new VMs created with it that have
not reported yet.

**Other rules:**

- Kind and name are fixed; a refusal is audited (`node.refused`).
- A new VM is bound once. A second machine that holds the key and claims
  the MACs of a bound new VM is refused **and pauses the job**: no copy
  starts until a person chooses *keep the one that reported first* or
  *recreate the new VM* (deleted and created again, with new MAC addresses).
- A new VM is never taken back by name and address. A new VM that restarted
  (it runs from memory and lost its secret) is taken back only with its
  image's key and its MACs, and only while the bound receiver is silent.
- An agent may still be taken back from the same network (/24, /64).
- The boot image is out of the new VM's CD drive before the migrated system
  first starts: the HCI driver reads the VM back after switching it to its
  disk and empties the drive again if needed; it does not start the VM
  while the image stays.

### What a holder of each credential can and cannot do

**Install code / source image code**

- Can: add agents (sources) inside the code's account scope until it
  expires or is revoked. They appear in the console and nothing happens to
  them until a person starts a migration.
- Cannot: create a receiver, a collector or a Hyper-V host; pose as a new
  VM; reach the console API; add sources outside its account's scope;
  enrol anything after it expires (the agent says so, with the console's
  address).

**New VMs' key** (only someone who can read a boot image on a destination
datastore)

- Can: report as the receiver of a new VM that has not reported yet **if**
  it also has that VM's MAC addresses and is first. When the real VM then
  reports, the job pauses and a person chooses.
- Cannot: create anything else; be admitted without the MACs of a waiting
  new VM; take a bound new VM's place (the job pauses instead); be used
  from the internet; outlive the generations still in use.

**Job code**: one receiver for one job's hand-made VM, once.

**A node's own secret**: that node only.

### What is left open

- The new VMs' key is in the image on the destination datastore; anyone who
  can read that datastore and knows a waiting VM's MACs could race it.
  Closing that needs a per-VM credential (below); it is not built.
- The same key also asks `/api/node/role`, which hands an HCI source VM its
  one-use source code: the manager gives it once per source record, only
  while it waits for that VM to start and no node reads it, and never
  binds a second machine to a record that has a node. Someone with the key
  and the VM's MACs who asks in the minute between the manager starting
  the VM and the VM asking could still be first; the real VM is then held
  and the console shows a warning, and a person puts the VM back.
- Old images are marked removable but not deleted (HCI's call to delete an
  ISO is not known yet).
- The per-name lockout of named accounts (section 4) does not take hold
  in the code as it is: only the per-address slow-down limits guessing.

### Not built: a per-VM credential

The idea: keep one shared boot image per destination and give each new VM
a second tiny CD (an ISO of a few KB) holding a code made for that VM only,
one use, valid until its first report. The boot image would use it instead
of the key, and the shared key would no longer be needed. On HCI a VM has
several CD drives, so it is one more drive in the create form and about
three upload calls per VM; through SCP's own create call it would need one
registered image per VM. At thousands of VMs these small ISOs must be deleted
after the first report, and the HCI driver has no call to delete an ISO, so
it is not built: left-over code ISOs would pile up on production datastores.
Until then the rule above (image key and MACs together, first report only,
a second one pauses the job) holds.

## 7. Platform certificates

hcimig pins the TLS certificate of every platform it signs in to (vCenter
and ESXi, Sangfor HCI, Nutanix, SCP) on first use: the SHA-256
fingerprint, who accepted it and when (`connection.certificate`).

- A certificate signed by a CA the manager trusts and renewed with the same
  subject is taken by itself (recorded).
- Any other change stops sign-ins to that platform: the connection shows
  `certificate_changed` with the old and new fingerprints, and an admin
  accepts the new one (`POST /api/connections/{name}/certificate`, audited).
- A connection without a pin is pinned at the manager's start.
- Hyper-V has no outward call to pin: the host agent calls the manager.

## 8. Files people open

Every CSV the manager or the CLI writes prefixes a cell that starts with
`=`, `+`, `-`, `@`, a tab or a carriage return with `'`, so that a
spreadsheet does not run it as a formula. PowerShell literals hcimig
builds double every kind of single quote (`'` and U+2018 to U+201B).

## 9. Notifications and cutover hooks: calls to addresses an admin set

Two features make the manager call an address that is not a platform or a node: notifications (a chat
webhook, an SMTP relay) and cutover hooks (the customer's own automation). Neither calls anything
until an admin sets it. What they are and how to use them: [operations.md](operations.md) §8.11 and §8.12; the
calls and documents: [api-reference.md](api-reference.md), "Notifications" and "Hooks".

**Why a hook is an HTTPS call and never a script.** A script set in the console would run on the
manager, as the manager: with every platform password in memory, the new VMs' key and the whole
state within reach, and with whatever the manager's network can reach. Whoever can set a hook could
then run any command there, and a mistake in a script could stop the manager in the middle of a
cutover. A call keeps the two apart: the automation runs where it already runs, with its own rights
and its own record, and hcimig hands it only a document about one machine.

**Who may set them.** Admins only (the admin token, the console's password session, an account with
the role admin). An operator cannot read or change them, not for a wave or a machine in its scope
either: a hook sends machine names and addresses to an address somebody typed, and can stop a
cutover. Every change and every test is in the audit record, with the address cut to its host and never the secret.

**What is sent.**

- A notification: the manager's id and name, machine names and job ids, the wave, the cause in words,
  one line of the machine's state, the name of the collector, connection or destination the cause is
  about, and a link to the console (the manager's own address). No machine address, no MAC address,
  no credential.
- A hook: the same, and the source's addresses and MAC addresses, its platform kind and operating
  system, what the cutover does to the source, the new VM's id, name and MAC addresses and the
  destination's name. This is what a DNS or load-balancer change needs; send it only to your own
  automation.

**How the call is protected.**

- HTTPS only; an address with a user or password in it is refused. The certificate is checked
  against the system's authorities, or against a pinned SHA-256 fingerprint when one is set (for an
  internal server with a private certificate). There is no setting that skips the check.
- A redirect is not followed, so a hook cannot be sent on to another host.
- With a shared secret, the body is signed: `X-Hcimig-Signature: sha256=<HMAC-SHA256(secret, body)>`.
  The receiver should check it and should not act on an unsigned call. The signature covers the body
  only; a receiver that must refuse replays can use the `time` field and `X-Hcimig-Delivery`.
- Every call has a time limit (a notification 15 s, a gate hook 30 s and an after-cutover hook 10 s
  unless set, 120 s at most), and only
  the first 300 characters of the first line of an answer are kept, passed through the same masking
  as the logs.
- Email: STARTTLS (the default) is refused when the relay does not offer it; `tls` speaks TLS from
  the first byte; `none` is for a relay inside the network that takes mail without a sign-in, and
  refuses a user and password, so they are never sent over a connection that is not encrypted.

**Where the secrets are.** A webhook address (chat tools put the token in it), a shared secret and an
SMTP password are kept with the platform sign-ins: `signins.json`, AES-256-GCM, section 1. They are in
a backup only when sign-ins are (section 2). With "Keep sign-ins" off they live in memory and are
entered again after a restart; a gate hook whose address is gone stops the cutover rather than letting
it pass. They are never in an API answer, in the state file, in the audit record or in a log: answers
and records carry the host and the last four characters of the path.

**What a hook can and cannot do to a migration.** A gate hook can stop a cutover from starting, and
can keep a new VM from being started; it cannot make hcimig do anything else, and its answer is only
recorded, never interpreted beyond its HTTP status. A hook that is down therefore stops cutovers
(unless set to "on no answer: go on"): treat the hook's server as part of the cutover. An admin can
always start a held new VM without the hook; the record says who did.

**Limits against a flood.** Notifications are gathered (30 s unless set), limited per destination (30 an
hour unless set)
and sent from a line of at most 5000 events, outside the manager's lock: a destination that hangs
delays only its own messages. At most 20 destinations.
