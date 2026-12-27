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
| `state/index.json`, `state/jobs/<id>.json`, `state/nodes/<id>.json` (`state.json` is only a stub that makes an older release refuse to start) | jobs, nodes, connections (name, URL, user, thumbprint, never a password), destinations, mapping rules, waves, accounts, options | **yes**: each job's `token` (lets a copy connect to the relay; renewed when the job's new VM is replaced), each node's `secret` (and, for a source agent just after a copy, the new one it was given until it first uses it), the new VMs' keys, the manager's own key, the old enrollment secret, the console password hash and each account's password hash (PBKDF2-SHA256) |
| `state/talks/<id>.json` | of a source with the agent inside, and of its migration: the addresses of the machines that were connected to it and of those it connected to, each with the port and the hours of the last week in which it was there, and the name of the program that connected. Compared after the cutover with who is connected to the new VM and with whom that one connects to ([operations.md](operations.md), 8.7a). An operator reads it machine by machine in the Cut over dialog and on the machine's page, and is told of machines that are connected to those of a group or a wave (8.7a and 6.1 there). The report's Excel file lists the connections of the machines whose new VM gets another IP address, for the firewall (8.10 there): whoever may take that report has them. In no backup and no diagnostics; deleted with the source or the migration | no secrets, but it says which of your machines talk to each other |
| `admin-token` | the break-glass admin token the CLI reads; written again when an admin replaces the token (section 3) | **yes** |
| `manager.crt`, `manager.key` | the manager's TLS certificate and key for nodes | **key: yes** |
| `joblogs/<id>.jsonl`, `plans/` | each job's log; the imported machine lists | masked like every log |
| `signins.json` + `signins.key` | platform passwords and SCP secret keys, AES-256-GCM, the key in the second file | **yes**; both on the same disk on purpose (the manager must sign in after a restart with nobody there). Not written when "Keep platform sign-ins" is off or the data is in memory |
| `archive.json` | finished machines moved out of the state (name, origin, destination, target, report) | no secrets |
| `logs/audit.jsonl` (rotated) | who did what: actor, action, target, result, address | no secrets (values pass `trace.Redact`) |
| `second-factor.key` | opens the app keys of the second factors, which are sealed in the state (AES-256-GCM); in a backup, too | **yes** |
| `logs/…` (trace) | every step of every job | passwords, tokens and keys are registered with `trace.Secret` and masked; URLs keep no user info |
| `console-cert.pem`, `console-key.pem` | the console's TLS certificate and key | **key: yes** |
| `console-settings.json` | the boot image's network settings (address, gateway, DNS) | no |
| `restore-pending.json` | a backup waiting to be applied at the next start | **yes** (a backup, below) |
| `restore-applied-<stamp>.json`, `*.before-restore-<stamp>` | the backup once applied; the files it replaced | **yes**: as a backup and as the state; delete them once the restore is confirmed |
| `restore-refused-<stamp>.json` | a restore an earlier release staged whose job or machine ids are not plain names: not applied (section 5) | **yes** (a backup); delete it |
| `setup-code`, `reset-password` | the one-time code for the first password; a file an operator creates to reset it | the code: yes, until used |

Kept only in memory: console sessions (cookie), account sessions (by the
SHA-256 of the bearer token, never the token), failed sign-in counters,
SCP's cached figures (10 minutes), operations of `/api/machines/act`.

**Never in an API answer**: passwords, SCP secret keys, password hashes,
the app key of a second factor and its recovery codes (each once, to the
person who sets it up),
node secrets (also a source's next one, which is not in the diagnostics
bundle either), the new VMs' key and the old enrollment secret (not even
in a download), the admin token (not in a backup either), a job's token
(`GET /api/jobs/{id}` and `/api/state` leave it out). The SCP access key
is shown masked.

## 2. What leaves the manager

The manager calls out to nothing on the internet by itself. It talks to:

- **Source platforms** (vCenter / ESXi, Nutanix Prism, Hyper-V through a
  node on the host): sign-in, inventory, snapshots of the VM being copied
  (its own, named with the manager's id), and — only when an operator
  chose it for that machine — shutting down or disconnecting the source
  at the cutover. The default is to leave the source as it is.
- **HCI** (destination): creating, starting and switching the new VMs,
  uploading the boot image. The manager's own image file is found by its
  exact name and, when HCI lists a size, by its size; a file whose name
  differs only in letter case is not used, and one of the exact name with
  another size stops the new VM's creation until a person deletes or
  renames it.
- **SCP**: signed API calls with the access key; the secret key never
  leaves (requests are signed with it, AK/SK). Reads pools, tenants,
  quotas, networks; at a cutover hands the new VM over (allocate, place,
  start, verify). Objects found by name are taken only when they are the
  manager's: a boot image (or a collector's image) only when it belongs to
  the admin project and carries the description the manager gave it (a
  boot image also its size), so one of the same name that a tenant or another person
  made is never booted or deleted; on the HCI route the VM handed over only
  when it is in the admin project or already in the target tenant (a VM of
  that name and MAC address in any other project is left alone, and the
  hand-over fails in plain words if no other is found). A hand-over done
  again uses the VM's SCP id recorded the first time.
- **Nodes** (collectors, agents, receivers): commands on their poll, and
  for a copy the job's token so sender and receiver can meet at the
  relay (valid for the new VM it was given to, and refused once the
  migration is finished). A node proves itself with its own secret.
- **The machines themselves, around a cutover**: it opens connections to
  ports of the source and of the new VM and closes them again, and asks
  their web sites for the front page, as a visitor without a sign-in
  ([changes.md](changes.md), `check.before` and `check.websites`). The
  source's agent says for which ports, names and addresses; an address that
  is not one of its machine's is not asked. The site's certificate is
  not checked, and nothing secret is sent. Of the answer the manager keeps
  its number and the address to which it leads. `answer_look` off stops all of it.
- **The console and the CLI**: the API over TLS on the admin listener.
- **Addresses an admin set** (section 9): a chat webhook, LINE or an SMTP relay for
  notifications, and the customer's own automation for cutover hooks.
  Nothing is called until an admin sets one.

### The disks' data on the network

From the program that reads a disk to the new VM the data are always encrypted (TLS 1.2 or newer), also where they
go through the manager or a collector. Both ends prove that they know the secret of this one copy, and the proof
covers the certificate, so nobody in between can read or change them. How the data come to the program that reads
them depends on the source:

| The disks of | are read by | over | Encrypted |
|---|---|---|---|
| a machine with the agent, or started from the boot image | the agent or the boot image in it | nothing: in the machine itself | nothing crosses the network |
| a Hyper-V VM | the host agent | nothing: on the host itself | nothing crosses the network |
| a VMware VM | the manager or a collector | the ESXi host's own protocol (NFC, TCP 902) or HTTPS (TCP 443) | yes (TLS) |
| a Nutanix VM | the manager or a collector | iSCSI: the Data Services IP (TCP 3260) and the controller VMs (TCP 3205) | **no**: Nutanix gives disks over iSCSI without encryption |
| a Nutanix VM where iSCSI cannot be used | the manager or a collector | the image download of Prism (TCP 9440) | yes (HTTPS) |
| a VM of an SCP | the manager or a collector | a disk port of its cluster node | yes (TLS) where the SCP offers it, else **no** |
| a disk image file | the computer the file is read on | the way to the file's folder | as that folder is reached |

Where the disks of a Nutanix cluster or an SCP must not cross the network unencrypted there are three ways:

- **hcimig's agent inside the machine**: encrypted from the machine on, and as quick as before. The best way for
  a large machine.
- **A collector on that cluster itself**: the unencrypted part is then only the way from the cluster's nodes to a VM
  on it. What leaves for elsewhere is encrypted.
- **"Read disks encrypted only"** at the connection (*Add a machine*, the connection's details; an administrator;
  `POST /api/connections/{name}/encrypted-only`). Off unless chosen. A Nutanix cluster is then read over HTTPS
  only. That way does not say what changed, so every copy, the final one too, compares the whole disks. A machine
  of an SCP that offers its disks only without encryption is not copied. A reader of an earlier release, which does
  not know the choice, gets no copy to make.

The migration report says it of each machine ("Disk data on the network"), of all machines how many came without
encryption, and as `disk_data_encrypted` in its CSV.

A **backup** (`GET /api/backup`) is the state (job tokens, node secrets,
account hashes), the archive, the job logs and the manager's certificate
with its private key (without it every agent refuses a restored manager).
The admin token and the console's own certificate are always left out.
When sign-ins are kept the file also carries `signins.json`
and its key, i.e. every platform password. The file says so in its
`notice` field. Backups made by releases before this one carry the admin
token when sign-ins were kept (the default): after upgrading, replace the
token once (section 3).

## 3. Who may do what

Three ways in:

- **Break-glass admin**: the console password (cookie session, 12 h) or
  the admin token (CLI, `Authorization: Bearer`). Everything. The admin
  token does not expire; an admin replaces it with `hcimig ctl manager
  rotate-admin-token --yes` (`POST /api/manager {"rotate_admin_token":
  true}`, or the console: Settings > Sign-in and security > Console
  password > *Renew the admin token*): the old token stops at once, the
  browser sessions opened with it end (those opened with the console
  password go on), and the new token is written only to
  `<data>/admin-token` on the manager machine, never into an answer. A
  token set by
  `HCIMIG_ADMIN_TOKEN` (the boot image's `admin_token`) is changed there
  instead (`409`). The console password does not change. Audited
  (`manager.change`, `admin_token: rotated`).
- **Named accounts** (`/api/accounts`), each with a role and a scope
  (connections, destinations, `scp/tenant`s, waves, may add sources). A
  tenant in a scope is matched by its id, or by its exact name, letter case
  included, and only while no other tenant of that SCP has the name; `admin`
  is the admin project only, never a tenant called Admin:

| | admin | operator | read-only |
|---|---|---|---|
| `/api/machines`, `/api/summary`, `/api/me`, `/api/waves`, `/api/connections` (list), `/api/capabilities`, events | all | in scope | in scope |
| `/api/plans` (machine lists), `/api/app-groups` | all | own lists / groups whose machines are all in scope | the same |
| a connection's VMs, tree and last check | all | in scope | in scope |
| `/api/state?jobs=0` (what the console starts from) | all | its connections; the destinations in its scope or used by its machines, by name and kind, without their settings | the same |
| the migration report, its Excel file and CSVs, and what is open in it | all | its machines | its machines |
| mark points of the report as done | yes | its machines | no |
| the machines without a migration yet (`/api/nodes?free=1`, `/api/nodes/{id}`), an install code | all | its own agents and the VMs of its connections | no |
| a job, its trail; batches; act operations | all | in scope / own (a batch: in scope as a machine of it would be, by its connection, its destination or SCP tenant and its wave; a batch that decides per VM by rules or a list: own only) | jobs in scope |
| create jobs, batches, act on machines, set a job's target, resolve | yes | in scope (what is named is checked against the scope) | no |
| wave actions (on machines in scope; making, changing, renaming and removing a wave is admin only) | yes | waves in scope; releasing a wave's hold and planning an application group's cutover only when every machine concerned is in scope | no |
| add a source connection | yes | only with `add_sources` | no |
| take a machine over from another manager | yes | **no** | no |
| mappings, destinations, SCP pools, settings, network, accounts, audit, archive, **backup, restore**, TLS, updates | yes | no | no |
| own password and second factor (`POST /api/me/password`, `/api/me/second-factor`) | yes | yes | yes |

Anything not listed is refused (`403`) for operators and read-only
accounts; something outside the scope answers `404`, as if it did not
exist. A path with a slash at its end or an empty part (`//`) is refused
(`403`) to named accounts: write it without. Reads of a wave (its list,
its page, the summary's wave windows) count and name only the machines in
the account's scope; a hold raised by a machine outside it shows only
that the wave is held, and since when.

A batch key (`key` of `POST /api/jobs/batch`) belongs to the account that
sends it: the same key from another account starts that account's own
batch and returns nothing of the other one. A machine is put into an
application group named indirectly (an imported list's `group` column, a
mapping rule) only when the account may use that group (one it sees, or
a new one, made as its own); otherwise the machine is added without it
and its record says why. For an account with a scope, an SCP target is
checked against its tenants before anything SCP says about that pool is
looked at: a target outside the scope gets one answer whatever exists
there. An operator cannot add a connection under the name of a removed
connection that machines or jobs still name (`409`): it would gain those
machines; an admin can.

**The scope rule** (one function, `inScope` in
`internal/manager/accounts.go`, used for seeing and for acting): a machine
is in an account's scope only when its **source side** (a connection
granted to the account or added by it; an agent source only for a job the
account created or a node enrolled with the account's install code or
Hyper-V host code) **and** its **destination side** (the destination, or the
SCP tenant) are both in scope. A machine with no destination yet is decided
by its source. A wave scope narrows further and never grants: a
destination-only operator never sees machines from sources it was not given.
A tenant named in a target or a mapping rule is found the same way (its id,
or its exact name; a name several tenants share is refused, and so is one
that only matches in another letter case), so SCP's list order never
decides which tenant a job goes to. Saving an account refuses a new
tenant entry that the last-read tenant list has only in another letter
case or under several tenants (`400`); an entry an earlier release
stored in another letter case no longer grants that tenant, and a refusal
for that tenant names the entry.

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
  passwords within a minute lock that name for a minute. An unknown name,
  a disabled account and a wrong password answer the same `401` "wrong
  name or password" after the same work (a dummy hash check), so names
  cannot be found out. A good sign-in ends only the failures that address
  made under the same name: wrong console passwords and wrong passwords of
  other accounts stay counted. Every sign-in and failure is audited
  (`account.login`, with the address). At most 10,000 names are counted;
  stale ones are dropped first.
- **Second factor** (`secondfactor.go`; how to use it:
  [operations.md](operations.md), section 4.4): a code of an
  authenticator app (TOTP, RFC 6238: six digits, 30 s, the step before and
  after counts too) besides the password, for a named account or the
  console password. Off until a person sets it up; `second_factor_required`
  (off) asks it of admins, operators and the console password from their
  next sign-in, and such a sign-in can call nothing but
  `/api/me/second-factor` before. A code counts once. Wrong ones are counted
  per sign-in, not per address: 5 free, then a lockout that doubles from 2 s
  up to 15 min. The ten recovery codes are kept as PBKDF2 hashes. It is
  asked after the password, so an answer that asks for it tells that the
  password was right. **The admin token is not asked for one**: whoever can
  read `<data>/admin-token` has the manager's own disk. Where a rule wants
  every administrator behind a gateway for privileged access, let the
  firewall admit only that gateway to the console's port.
- **Sessions of named accounts**: end 12 h after the sign-in, or after
  2 h unused; on sign-out; when the password changes (all other sessions
  of that account); when an admin disables or deletes the account or
  calls `POST /api/accounts/{name}/signout`.
- **Disabling, making read-only or removing an account** also revokes the
  install and source image codes it made (an agent enrolled before keeps
  working with its own secret), cancels its running batches, and stops
  its running operations of `/api/machines/act` (those under way finish;
  the rest are refused with the reason, `stopped` on the operation). Work
  started in its name makes no more machines: every job it would create
  is refused (`your account <name> is no longer active`). A code is also
  checked against its account at every use, so a code an earlier release
  left is refused the same way. Enabled again, the account is shown a new
  install code.
- **A removed account's records** (connections, machines, jobs, batches,
  application groups, imported lists, operations) are marked as made by
  `<name> (removed)`. An account name has no spaces, so no account owns
  them any more, a new account of the same name included; an admin still
  sees them and who made them. Creating an account first releases in the
  same way anything that still names that name (records an earlier
  release left).
- **Passwords**: PBKDF2-SHA256, 210,000 iterations, a 16-byte salt, a
  32-byte key; the console password needs at least 10 characters, an
  account's at least 12.
  Changing one's own password needs the current one (same slow-down).

## 5. The other outward-facing calls

- `PUT /api/manager/network` (admin): only on the boot image; the address,
  gateway and DNS are parsed as IP addresses, the card name must be a
  plain interface name of this computer; the change rolls back by itself
  after 60 s unless confirmed. Audited.
- `POST /api/manager/address` (admin): the name by which machines call the
  manager: letters, digits, hyphens and dots, or an IP of one of its own
  cards. It is looked up, and `https://<name>:<port>` is asked with the
  manager's own certificate pinned, before it is saved; `anyway` skips
  that. Audited as `manager.address`.
- Machines learn the manager's addresses (name, IP, public address) with the
  answers to their polls, over their authenticated channel, and keep them in
  their node file. They try another one only when the one in use is silent
  or the manager's own changed, and only a server with the pinned key counts:
  nothing, not even the node's id, is sent to anybody else. An address that
  is wrong costs a machine nothing but the try.
- `POST /api/restore` (admin): must be an hcimig backup whose state
  belongs to its manager id, and every job, machine record and job log in
  it must have a plain id (letters, digits, `-`, `_`) equal to the id its
  record holds, since the ids become file names, and a certificate in it
  must belong to its key; otherwise the whole file
  is refused (`400`) and nothing is staged. Staged in
  `restore-pending.json` (0600), applied at the next start. A restore an
  earlier release staged that fails the same check is not applied: it is
  renamed `restore-refused-<stamp>.json` and the start records why. A
  state file edited by hand with such ids loads without those records,
  and the start says which. The manager always keeps its own admin token:
  a token in an older backup does not come back with a restore. Audited
  with the counts.
- `POST /api/manager {"rotate_admin_token": true}` (admin): section 3.
- `POST /api/jobs/{id}/takeover` (admin): only adds the other manager's id
  to the job; the next copy removes that manager's snapshots of the
  source VM. Audited.
- SCP connection: the secret key is accepted on `POST /api/connections`,
  kept in memory and (when sign-ins are kept) in the vault; it is not in
  `state.json`, any answer or a backup without kept sign-ins, and masked in
  logs (tested in `hardening_test.go`).
- Install commands (*Add a machine*, on the LAN and for a remote source
  alike): the program runs as root, so it comes only from this manager.
  The short commands: curl accepts only the manager's key
  (`--pinnedpubkey`); on Windows the file comes over plain HTTP from the
  manager's own port and is run only when `Get-FileHash` gives the
  SHA-256 printed in the command (for another site: HTTPS, with the
  certificate's SHA-256 checked). No script is downloaded and run.
  The commands for older systems:
  PowerShell checks the certificate's SHA-256 (the manager's or the
  console certificate); curl pins their keys where it knows
  `--pinnedpubkey`, and in every case the Linux command runs the file
  only when its SHA-256 is one of the Linux builds this manager serves
  (printed in the command), so an old curl (RHEL/CentOS 6 and 7) still
  works. Where curl cannot speak TLS 1.2 at all (RHEL/CentOS 6 before
  6.7) the command fetches the file with `wget`, which checks **no
  certificate** there: the SHA-256 check alone decides what is run (a
  listener in the middle can see the request, which carries no secret,
  and can make the download fail, not replace the program). Where the
  system's own programs have no TLS 1.2 at all (Windows 7 and Server
  2008 R2 without updates, an old Linux) the command fetches the file
  over **plain HTTP from the same port**, under the same check, which the
  Windows command makes too. Without TLS the admin port and the public
  listener answer `GET /dl/auto` only, the file that HTTPS gives to
  anybody as well; every other path and method gets 400
  (`internal/manager/plainport.go`, tested in `plainport_test.go`). The
  join code, sign-in and all node traffic exist only over TLS. A command
  copied before the manager's builds were updated refuses the new file:
  copy it again.
- A job's `params` cannot change a destination's connection, address,
  certificate pin, sign-in or boot ISO (`internal/manager/jobparams.go`).

- `POST /api/tools-report` (no sign-in): guarded by the job's **tools
  report code**, below.
- `POST /api/node/look` (no sign-in): what a boot image found that a
  person has look at the disks of a new VM that does not start
  ([changes.md](changes.md), 5.3). `/api/node/role` gives it a code for
  that with its answer `look`; the manager keeps the hash, takes one
  report for it, within 20 minutes and only while that look is under way,
  and counts wrong codes per address. The body is at most 64 KiB. The
  image sends codes of findings: what the manager does not know is left
  out, the parts of a sentence are cleaned and cut at 200 characters, and
  at most 8,000 characters of a log are kept. The worst a holder can do is
  have a wrong reason shown, and name the wrong one of two disk types
  (VirtIO, IDE) for a Windows whose type its platform does not show.
- **The public listener** (Settings > Other sites and closed networks, off by default): only
  the node calls, `/dl/auto` and the agent programs. A connection that
  has not proved a credential has 1 min to send a request body and 2 min
  to take an answer (a download also as long as its file takes at
  32 KiB/s) and is closed after 5 min. At most 32 connections per address
  (4 more for each node that proved itself from it in the last 10
  minutes) and 256 unauthenticated ones in all; connections from an
  address where a node proved itself in that time do not count toward the
  256, so strangers cannot keep a known site's nodes out. `/dl/auto` and
  `/dl/<file>` write at most one record line per address and outcome a
  minute, with the count of the others. Details: [reference.md](reference.md),
  "Machines at other sites (WAN)".
- **The relay**: before a connection has proved the job's token, a frame
  may be at most 4 KiB (checked before anything is set aside), and the
  relay port holds at most 1024 such connections (128 from one address).
  Then the first message of a source says the number of its copy, and only
  the copy that is under way is handed on to the new VM. The new VM checks
  that number too, for a source that reaches it directly: the job's token
  alone lets nobody write to it after a copy has ended.
- **Files a person gives the manager**: an imported list is limited to a
  64 MiB file, 1 GiB unpacked, 100,000 rows, 4 MiB per row and 256 MiB of
  kept text, and at most two are read at once. Disk images read as a
  source (VHD, VHDX) and NBD answers with numbers outside the file or the
  request are refused as errors, not followed.
- `POST /api/node/install` (node credentials): the agent's install
  command, `agent --uninstall` and a failed self-update say how it went.
  Nothing new is open: it is the node's own secret, for that node only.
  Its text (service status, journal, Task Scheduler output, a SELinux
  denial) is capped at 16 KiB (the body at 64 KiB) and masked like every log.

### The tools report code

- **What it can do**: send the first-start reports of one job's new VM
  (`POST /api/tools-report`), nothing else: about the guest tools install,
  that the new system is up, about the uninstall of the old platform's
  tools (`old-start`, `old-ok`, `old-left`, `old-failed`), and which ports
  the new system has open to other machines, who is connected to them,
  whom the system connects to, how many people are signed in, which of
  the programs that the manager asked for run, which disks and drives it
  has (letter or folder, label and size), and whether its Windows is
  activated (`look`; no name of a person, of no other program, and no
  product key); with each of them the time that the
  new system's clock shows. It is not a node
  secret, not an enrolment code, opens no admin or node route, and reads
  nothing; a `look` is answered with the time of the next one,
  whether to say who is connected, and the names of the programs that ran
  at a desktop of the source (tested in `toolsreport_test.go`,
  `oldtools_test.go`, `servesudp_test.go`, `users_test.go` and
  `calls_test.go`, `newclock_test.go`, `deskprograms_test.go`, `activation_test.go`,
  `ownservices_test.go`, `newdrives_test.go`, `otherkernels_test.go`). The
  worst a holder can do is write false or noisy reports into that one
  job's trail, at most 40 of at most 16 KiB each, every string capped and
  masked, and make that job's check say that a UDP port is open again, or
  is not, that those who used the source are back, that others are
  reached or are not, that its clock is right or wrong, that a program
  runs or does not, that its Windows is activated or is not, that a drive
  of the source is there or is missing, and
  that services of the source run or do not (at most 6,000 times
  `look`, kept as one state; of the addresses in it at most 8,000 that the
  source did not know);
  the platform's own word stays the truth for "installed". An
  old-tools report changes only that job's `old_tools` entries, and only
  for a product whose uninstall the job's own adaptation scheduled; it
  moves neither the job's state nor the tools install's, and a report
  that names anything else is dropped.
- **How the manager keeps it**: a new random code per cutover, kept only
  as its SHA-256 in the job's state (never shown by the API), compared in
  constant time.
  It expires 7 days after the cutover (7 days after the new VM's start
  once it started), is used up after 40 reports (6,000 of `look`, counted
  apart), is taken back when a
  final pass placed no reporter in the new system (no tools install and no
  first-start script: the adaptation's own record line says which, read
  only at the start of a line) or the install has said its last word and
  the platform reports the tools, goes with the job when the job is
  deleted, and ends with the new VM it was written into: when that VM is
  deleted, made again, restarted from the boot image or replaced by
  another, or the migration is undone. Wrong codes from one address are locked out like failed
  sign-ins.
- **Where it lies in the guest**: Linux `/var/lib/hcimig-tools/report.conf`,
  mode 0600 (root only); Windows `%SystemRoot%\Temp\hcimig-firstboot\report.conf`,
  rights cut to SYSTEM and Administrators by SID before any report (the
  file is deleted where that fails). Removed when the install ends for
  good (installed, or gave up). The manager masks the code in its own
  logs.
- **The first-start folders on Windows**: `%SystemRoot%\Temp\hcimig-firstboot`
  (the one-time script and its parts) and `%SystemRoot%\Temp\hcimig-vmtools`
  (the copy of the tools installer) hold what the system account runs at
  the new VM's first start, in a place where an ordinary user may make
  folders. The adaptation removes whatever the copied system already
  holds under these names (any capitals; a link is removed, not followed)
  and makes them new, so no script, flag or installer of the source's is
  used. Still offline it gives the folders and every file in them the
  Administrators as owner and rights for SYSTEM and Administrators only,
  and reads that back (the NTFS drivers would leave "Everyone: full
  control"); the record says `folder_rights`. The first lines of the
  script set the same again with `icacls` before anything is called
  (entries of the folder's own for other accounts are reset first: taking
  off only what is inherited left "Everyone" in, found on a real Windows
  before any release had these lines). When
  `icacls` fails: no tools install, no report, no uninstall of the old
  tools; when the offline way had failed too, nothing at all is run from
  the folder. Tested in `scripts/test-finalize-oldtools.sh`, on a real
  NTFS volume with the ntfs-3g driver; the `icacls` lines were run as the
  system account on a real Windows 7. Not yet seen: the offline setting
  with the ntfs3 driver (the one used first). **Limit**: Windows before Vista (XP, Server 2003) has no
  `icacls` with these switches, so only the offline setting protects it; where
  that is not possible (a FAT32 volume) no report code is put there and the new VM does
  not report.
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
  the manager-wide setting): then no code stays good and nothing is placed
  on Linux. A Windows system that gets a first-start script (fixed
  addresses to give back, the old platform's tools to uninstall) still
  reports with the code, through PowerShell and so always with the
  certificate's fingerprint checked.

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
| **install code** (agent code) | the commands under *Add a machine* (`/api/enroll`), made for the person who opens it | agents only, any number, in the source scope of the account that made it (`Node.Account`); an agent bound to a platform VM only for a connection in that scope | 24 h, or 7 / 30 days ("valid for"); revocable; listed for admins in Settings (`/api/wan/codes`); revoked when its account is disabled, made read-only or removed, and refused while that account is not active |
| **source image code** | the image a person downloads for powered-off sources (`/dl/site.iso`, `hcimig manager --iso`) | agents only (scoped like the account that downloaded it) | 30 days; the date is in the download (`X-Hcimig-Code-Expires`); ends with its account, as the install code |
| **job code** | the image for the hand-made VM of a *manual* destination (`/dl/site.iso?job=ID`) | one receiver, bound to that job; that machine again after a restart (below) | one use, 7 days; for the machine that used it until its migration is finished |
| **new VMs' key** (receiver key) | only in the boot image the manager uploads itself: to a destination, and to the datastore of an HCI cluster whose VM is added as a source (the same image starts that VM; it stays on that datastore) | receivers only, and only with the MAC addresses of a new VM (below); on the public listener only while *New VMs report in through the public address* is on (Settings → Other sites and closed networks, off by default) | renews by itself every 30 days and on demand (`POST /api/enroll/renew`); an older generation stays only while new VMs created with it remain |
| **HCI source code** | the role answer to an HCI source VM started from the boot image | that one agent; only the machine that enrols with the code given for that VM is bound to its record | one use, 24 h |
| manager's own key | given by the manager to its own local readers (agentless VMware) | agents only, never from the public listener | permanent, never shown |
| collector / Hyper-V codes | the console's commands to add a collector or a Hyper-V host; a Hyper-V code is made per account, like the install code | that collector / one Hyper-V host, or so many when asked for. A Hyper-V code made for an account binds only a Hyper-V connection in that account's scope, and a host it adds is that account's connection; an admin's binds any | one use, 24 h (a Hyper-V code: as many hosts as the caller asked for with `hyperv_hosts`, at most 64). The same node may use it again after a restart, only while that node is silent (no report for 90 s) and from the network it last reported from (/24, /64); each such reclaim is audited (`node.reclaimed`, by join code) and shown as a warning |
| **node secret** | each node's own, given at enrolment; kept in its node file (agent, Hyper-V host), or in memory (receiver, collector: `/run/hcimig/collector-node.json`) | proves that node only | as long as the node; a source agent inside its machine is given a new one after each copy of that machine, so the one copied onto the new VM stops working. An agent sends nothing else with it before the manager has accepted its registration |

**The Hyper-V host agent as a service.** The Hyper-V code is used
once, in memory, by the install command. The host's own id and secret are
then kept in `%ProgramData%\hcimig\hyperv-host.json`, beside the agent's
`node.json` and with the same access: SYSTEM and Administrators only. The
service proves itself with that file only; it keeps no code, and each of
its readers asks the manager for a one-time code of its own (the manager
gives those to any Hyper-V host or collector that proves its own id and
secret). Stopping or removing the service by hand goes through a request
file in the same folder, so only SYSTEM and Administrators can ask it.

**The Windows state folder** (`%ProgramData%\hcimig`: the node files, the
startup tasks' definitions while they are registered, the request file, the
removal task's script, the services' lock files, the records of shadow
copies, write tracking and stopped services). Programs running as SYSTEM
read these files and act on them, and any user may create folders in
`%ProgramData%`. So before anything in it is written or read, the folder is
made safe: a real folder, not a link; owner Administrators (or SYSTEM);
SYSTEM and Administrators only, full control handed down, nothing
inherited. A folder that already exists with another owner or other rights
is set right as a whole, and every entry in it whose owner is not SYSTEM or
Administrators, every link and every file with a second name is deleted
unread and named in the log. Each file hcimig makes there is made new and
given owner Administrators before anything is written into it, the node
file's secret included. When the folder cannot be made safe, nothing there
is written or read: the install fails and the service ends, with the
reason. The service's single-instance guard is a lock file in that folder,
so no other account can hold it first. The ids of old shadow copies read
back from it are used only in the form Windows gives them (`{GUID}`). What
is changed on the machine: [changes.md](changes.md), section 2.1.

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
  image's key and its MACs, only while the bound receiver is silent, and
  only when one of these holds:
  - it reports from the very address the bound receiver reported from;
  - it names the hardware UUID that the bound receiver named (the platform
    gives it to the VM, and nobody in its network sees it), and it did not
    claim to be that VM while the bound receiver still reported;
  - hcimig itself restarted it (*Start it from the boot image again*, or
    after a cutover that was given up) and it has not reported since: from
    any address, like a first report. The manager writes this down before
    it asks the platform, so its own restart does not lose it. It ends with
    the report that is taken, or when the bound receiver asks for work
    after all;
  - a person said that it is the new VM (*It is the same VM*):
    from the address that person was shown only.
- From any other address, the same /24 included, the job pauses and a
  person is asked; the bound node keeps its secret and the job's token is
  not handed out. A claim while hcimig restarts the VM, or from the right
  address while the bound receiver's last report is under 90 seconds old,
  is refused and waits: nothing is stopped, unless the bound receiver asks
  for work after the claim came; then there are two machines and the job
  pauses. A claim is not counted as a failed enrolment of its address.
- The hand-made new VM of a *manual* destination comes back with the code of
  its own image, which is good for that one migration. It is taken back only
  while its earlier start is silent and only with one of its network cards:
  with the image it was started from, from the network it reported from (/24,
  /64) or with the same hardware UUID; with one downloaded since, from any. A machine with other network
  cards takes its place only with an image downloaded after it went silent,
  with empty disks that are large enough, and not while a copy or a cutover
  to it is open. A refusal is shown on the migration and does not count as a
  failed enrolment.
- An agent that was installed again (it brings an install command, not
  its own id and secret) goes on as the source it was, with its
  migration: with the command that enrolled it, by its name and a
  network card; with another command, by the machine's identity (the
  hardware UUID and the system's own id; the id that Windows gave itself
  at setup is in every copy of its disks and counts alone only with a
  network card; an image file: that file, not written since; a machine
  started from the boot image: a network card and a disk). Two machines
  that both name disks by numbers of their own, none of them in both, are
  two machines, whatever their boards say: PCs that were made from one disk
  image can all give the same UUID. Only in
  the scope of the account that made the command. With
  another command it never takes the place of one that runs: if that one
  reported in the last 90 seconds, a network card of the machine has to
  be the same too, and hcimig asks it. When it answers, they are two
  machines and the second gets an entry of its own; when it does not,
  the second waits until the 90 seconds are over. An agent that said
  that it was removed counts as stopped at once. It is asked all the
  same before its place is taken: a machine with a copy of its disks (a
  clone, a test VM) has its id and secret and can say it too. A source
  that reports in after a removal by hand is not marked as removed.
- **A source from another network.** While a source has a migration and
  comes without its secret (installed again, started from the boot image
  again, the reader of a VM started again), it is taken back from the
  network it reported from (/24, /64). From another one, for example because
  the line of its site has another public address now, only while the
  earlier one is silent (one that reported in the last 90 seconds is asked
  first) and only when one of these holds:
  - the host or collector that started its reader made it a code for that
    (one use): that one has proved who it is with its own id and secret;
  - it has a network card of the source, and besides that something that its
    network does not see: the hardware UUID, the number of one of its disks
    (WWN or serial number, as the disk itself gives it) or, for an agent,
    the machine's identity;
  - a person said that it is the source (*It is the same machine*), after
    comparing the address: from that network only, and the word ends when
    the machine does not come within ten minutes.

  Where neither is there, the migration's page asks, and the machine waits
  and asks again every 20 seconds: it gets no secret, no data and no order.
  When the source still runs, the other one is refused, and is told how it
  becomes a source of its own. None of this counts as a failed enrolment of
  its address: a site's machines share one, and a lockout would meet all of
  them. Each one taken back is audited (`node.reclaimed`, with the address
  before and what showed it), and stands in the migration's record.
- A collector or Hyper-V host is taken back by its join code only while
  it is silent (90 s; a host agent that said that it was removed: at once)
  and from the network it reported from, and each such
  reclaim is audited. A collector keeps its id and secret in memory
  (`/run`) while its VM runs, so a restart of its program proves itself
  with them; only a restart of the VM needs the code. A collector that comes
  back from another network with its code is taken when it names the hardware
  UUID that it named before: the VM is the same. Without that it is refused:
  update or redeploy the collector from its connection, or run the Hyper-V
  host command again.
- A node is bound to a platform VM (a reader's connection and VM) only
  when its credential proves it: the manager's own key, an admin's code,
  a collector's or Hyper-V host's reader code for the connection it
  serves, an account's code for a connection in that account's scope, or
  the node's own secret for the connection it is already bound to.
  Otherwise it stays an agent of its own. When several connections share
  a reader's address, it is bound to the one whose collector started it,
  then the one that started that VM's reader, the one it was bound to
  before, the admin's, or the only owner's; with two accounts and nothing
  to tell them apart it is bound to none.
- After each copy of a source machine ends, an agent inside that machine
  that knows the command is given a new node secret (`rekey`). It writes
  it to its node file before it uses it; the manager takes the present
  secret until the new one is first used, then only the new one
  (`node.rekeyed` in the audit). A machine that comes with an earlier one
  (the source set back to a snapshot, a clone of it, a new VM with the copied
  node file) is refused, and the source's row says so while the source itself
  does not report. An agent whose writes are paused for a
  cutover takes it when they go on; when the agent is removed before
  that, the manager ends the old secret with the cutover. A source
  agent's own word that its
  machine is off or off the network is not taken: only a reader through
  the platform switches a source off first. An unchanged agent on a test
  VM that enrols anew is refused.
- The boot image reads its settings (the manager's address, the key or
  code) only from the medium it started from: the device its first stage
  checked, or after a start without the first stage the one hcimig CD or
  USB stick. A volume labelled `HCIMIG` on another disk, such as one copied
  from a source, is never read, so a copied disk cannot send a new VM to
  another manager. A manager address that is not a host name, an IPv4
  address or an IPv6 address in brackets with a port, or any value that is
  not plain text, stops the start in rescue mode with the reason on the
  console; the menu passes host and port to its connection test as
  arguments, never as part of a command.
- The boot image is out of the new VM's CD drive before the migrated system
  first starts: the HCI driver reads the VM back after switching it to its
  disk and empties the drive again if needed; it does not start the VM
  while the image stays.

### What a holder of each credential can and cannot do

**Install code / source image code**

- Can: add agents (sources) inside the code's account scope until it
  expires or is revoked. They appear in the console and nothing happens to
  them until a person starts a migration. Go on as a source of that scope
  that was there before, by the rule for an agent installed again (above).
- Cannot: create a receiver, a collector or a Hyper-V host; pose as a new
  VM; reach the console API; add sources outside its account's scope;
  bind its agent to a VM of a connection outside its account's scope (the
  agent stays an agent of its own); get an answer from
  `/api/node/role`; enrol anything after it expires, or once its account
  is disabled, made read-only or removed (the agent says so, with the
  console's address).

**New VMs' key** (only someone who can read a boot image on a destination
datastore, or on the datastore of an HCI cluster whose VM was added as a
source)

- Can: report as the receiver of a new VM that has not reported yet **if**
  it also has that VM's MAC addresses and is first. When the real VM then
  reports, the job pauses and a person chooses.
- Cannot: create anything else; be admitted without the MACs of a waiting
  new VM; take a bound new VM's place (the job pauses instead), also while
  it is silent, from another address, unless hcimig has just restarted
  that VM (then as for a first report); join a job's relay with a token
  given to a new VM that was replaced since; be used from the internet;
  outlive the generations still in use.

**Job code** (in the image downloaded for one job's hand-made VM)

- Can: enrol one receiver for that job, once; take that VM's place while it
  is silent, with its MAC addresses and from its network.
- Cannot: take its place while it reports, or with other MACs; be used for
  another job. An image downloaded after that VM went silent can bring
  another machine in its place, with empty disks: treat the file as a secret
  until the job is finished.

**Collector or Hyper-V code** (in the collector's ISO; in the command a
person ran on the host)

- Can: enrol that one collector or host; take it back while it is silent,
  from the network it last reported from.
- Cannot: take the place of a collector or host that is reporting, from
  anywhere; take it back from another network; (a Hyper-V code of an
  account) bind a Hyper-V connection outside that account's scope.

**A node's own secret**: that node only. A source agent's is renewed
after each copy, so the copy on the new VM's disks no longer works once
the source took its new one.

### Windows machines where programs are controlled

hcimig's programs carry no publisher's signature. Where Windows only runs what is allowed, allow hcimig
before the install command is run:

| What controls it | What to allow |
|---|---|
| App Control for Business (WDAC), AppLocker | A rule made from the file itself, for App Control `New-CIPolicyRule -Level Hash -DriverFilePath .\hcimig-windows-amd64.exe`. Both compare a hash of the program's code (Authenticode), not the SHA-256 that hcimig shows. Each release needs its own rule. Or a path rule for `C:\Program Files\hcimig\*` (App Control: Windows 10 1903 and newer), where only administrators can write: create that folder and run the install command in it |
| Defender's rule "Block executable files from running unless they meet a prevalence, age, or trusted list criterion" (`01443614-cd74-433a-b99e-2ecdc07bfc25`) | An exclusion of this rule for the same folder; run the install command in it |
| Smart App Control (Windows 11) | It has no exception for a single program. Read the machine powered off with the boot image, or have its owner switch Smart App Control off (Windows Security, App & browser control). Whether it can be switched on again without a new installation depends on the Windows version |
| An endpoint product that reports or refuses new filters of the Windows Filtering Platform | The program `hcimig net-shut`, which the agent starts for the final copy of a source that is to be shut down or taken off the network, where the machine's setting `net_shut` says so. It blocks every connection but hcimig's own and the few that the machine cannot do without ([changes.md](changes.md), 2.5). The filters are in memory only and end with that program. Refused, the network stays open and the record says so |

Under App Control, PowerShell runs in its Constrained Language Mode, which refuses calls of .NET:

- The install command for Windows 10, Server 2016 and newer uses only what that mode allows. The command
  for another site does not, as it checks the manager's certificate: open *The command cannot fetch the
  program?* below it and take the steps shown there.
- What the agent asks PowerShell for on the source works in that mode: a volume's own shadow copy,
  stopping and starting services, switching the network cards off.

**The new VM's first start** is the second place. What runs there once lies in `%SystemRoot%\Temp\hcimig-firstboot`
(scripts, and `hcimig-report.exe`, which tells the manager that the system is up) and, for the platform's tools,
in `%SystemRoot%\Temp\hcimig-vmtools`. It runs as SYSTEM and takes itself away afterwards. Where the scripts are
refused, the new VM has no fixed IP address and nothing is heard of it.

| What controls it | What that means for the first start |
|---|---|
| AppLocker | As a rule nothing: its rules hold for what users start, not for what runs as SYSTEM. Where the policy has *Services enforcement* switched on (possible from Windows 10 and Server 2016 on), allow the two folders |
| App Control for Business (WDAC) | The `.cmd` scripts run, and what they start is checked. They set the IP addresses with Windows' own `netsh`. `hcimig-report.exe` is not signed: without a rule for it the new system does not report |
| A program control of another maker | It may refuse the scripts. When the new VM does not answer and nothing was heard of its first start, the check after the cutover names such a program. hcimig knows it by the group that its driver is in (`FSFilter Security Enhancer`, "lockdown and enhanced access control lists" in Microsoft's words), not by a list of products. **See why it does not start** says when Windows did start and the script did not |

Allow the folders for this one start and take the rule away again: every user of a Windows may create a folder in
`%SystemRoot%\Temp`, and a rule that stays would let programs run from there. Scripts that were refused stay where
they are, and Windows tries them again at every start: allow them and restart the new VM. This is from Microsoft's
documentation and from the scripts; it was not tried on the lab.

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
- Someone who holds the key and the VM's MACs can still claim a new VM that
  is silent when they take its exact address on its network (or sit behind
  the same NAT as the new VMs on the public listener), and from any address
  between hcimig restarting that VM and its next report. The real VM then
  reports as a second machine, and the job pauses. A new VM that something
  else restarted and that comes back from another address (a lost DHCP
  lease) pauses its job too: a person compares the address with the VM's
  console and takes it, with what was copied.
- A collector's ISO carries its join code for as long as the collector
  lives, because its VM may restart at any time (HA included). Someone
  with a copy of that ISO who is on the collector's own network (or behind
  the same NAT, for a remote one) can still take its place while it is
  silent, for example while its VM is off, and then receives the
  connection's sign-in with its readers' orders. The reclaim is audited
  and shown as a warning that says what to do if it was not a restart.
- A running clone of a source (made with its memory while a copy ran) that
  wakes up during that same copy holds the token and the number of the copy
  that is under way. When the source's own connection is broken at that
  moment, the clone's session is taken for it. After that copy it is
  refused.
- A source agent of a build before this one does not know `rekey` and
  keeps its node secret, so the node file on a new VM copied from it
  works until that agent updates itself (the service updates between
  copies). With a current agent the copied secret still works during the
  copy itself, until the copy ends and the source takes its new one.
- Readers that already run with an order given while their connection had
  no pinned certificate keep it until they restart; a collector's readers
  get the pinned order when the certificate is accepted.
- The time limits of the public listener bound each stranger connection,
  not a stranger who keeps reconnecting: for a site with no enrolled node
  yet, such a stranger can still hold the 256 unauthenticated places.
- On HCI a file carries no owner: the manager's boot image file is told
  apart only by its exact name and, when HCI's list gives one, its size.
  Who may put or rename files in a datastore's iso folder is a matter of
  HCI's accounts and roles. When HCI does not list the file yet but
  answers an upload with "already exists", the file of that exact name is
  taken as the manager's.
- On Windows a node file of an earlier build is kept when its rights were
  already SYSTEM and Administrators only, whatever its owner (on client
  editions an administrator's own account owns what it made), so that an
  update keeps the machine's identity. A user who made the state folder
  before such an install and planted a node file with exactly those
  rights would have it believed.
- A user who opened a file in the state folder before it was set right
  keeps that open handle: Windows does not take it back. While such a file
  is held open the folder cannot be made safe, and the service ends with
  that reason until it is closed.
- The boot image looks at plain disks too after 10 seconds without a CD
  or USB medium, for platforms that attach an ISO as a disk. On a machine
  whose real CD is missing or not detected by then, a copied disk holding
  a copy of the very same build's image could be taken as the medium.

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
- A connection without a pin (added by an earlier release) is pinned at
  the manager's start when its server answers within a few seconds. One
  whose server did not answer is not signed in to at all: its card shows
  `certificate_unpinned`, a check reads the certificate the server shows
  without signing in, and an admin accepts it on the card
  (`POST /api/connections/{name}/certificate`) or signs in to the
  connection again, which pins. Until then nothing is sent to it, and the
  Nutanix and SCP clients check the certificate against the system's
  authorities instead of accepting any.
- Hyper-V has no outward call to pin: the host agent calls the manager.

## 8. Files people open

Every CSV the manager or the CLI writes prefixes a cell that starts with
`=`, `+`, `-`, `@`, a tab or a carriage return with `'`, so that a
spreadsheet does not run it as a formula. PowerShell literals hcimig
builds double every kind of single quote (`'` and U+2018 to U+201B).

## 9. Notifications and cutover hooks: calls to addresses an admin set

Two features make the manager call an address that is not a platform or a node: notifications (a chat
webhook, LINE, an SMTP relay) and cutover hooks (the customer's own automation). Neither calls anything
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

- A notification: the manager's id and name, machine names and job ids, whose machine it is (the owner that an
  imported list names, which may be a person, the SCP tenant, the application group), the wave, the cause in words,
  one line of the machine's state, the name of the collector, connection or destination the cause is
  about, and a link to the console (the manager's own address). No machine address, no MAC address,
  no credential.
- A notification to LINE: the manager's name, the same line of text and the link, as a chat message. It goes to
  `api.line.me` and is kept by LINE like any chat. Besides it hcimig asks there for the number of messages used
  this month.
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
- LINE: always the same address, its certificate checked against the system's authorities, the token in the header
  `Authorization` only.
- Email: STARTTLS (the default) is refused when the relay does not offer it; `tls` speaks TLS from
  the first byte; `none` is for a relay inside the network that takes mail without a sign-in, and
  refuses a user and password, so they are never sent over a connection that is not encrypted.

**Where the secrets are.** A webhook address (chat tools put the token in it), a shared secret, a LINE token and an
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
