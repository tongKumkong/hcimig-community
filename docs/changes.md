# What hcimig changes, where, and how to undo it

> hcimig is a community-supported tool. It is not an official Sangfor product and is not covered by Sangfor support.

This page is for the operating-system and application teams who must agree to a migration, and for
the auditors who check it afterwards. It lists every change hcimig makes: on the source machine, on
the source platform, in the new VM, on the destination platform and on the manager. For each change it
says when it happens, whether it stays, how to see it and how to undo it.

It is written from the code as it is now. Where it names a step id (for example `finalize.fstab`), that
id appears in the job's record ("What happened, step by step", the trail, the diagnostics bundle).
Where behaviour depends on the operating system or on a tool being present, each case is given.

Related pages: [after-migration.md](after-migration.md) (the new VM in detail, and the checks after
its first start), [operations.md](operations.md) (running the migration), [security.md](security.md)
(what the manager stores and who may do what). Thai: [changes.th.md](changes.th.md).

Examples use the documentation address ranges `192.0.2.0/24` and `198.51.100.0/24` and invented names.

---

## Summary

| Where | What | When | Stays after? | How to see it | How to undo |
|---|---|---|---|---|---|
| Source machine (Linux agent) | program `/usr/local/sbin/hcimig`, node file `/var/lib/hcimig/node.json` (written again with a new node secret after each copy), unit `/etc/systemd/system/hcimig-agent.service` (or one line in `/etc/rc.local`; SUSE 11 and before: `/etc/init.d/after.local`), log spool (`/var/lib/hcimig/log-spool-<hex>/`) | install command | No, by default: removed after cutover (`cleanup.agent`). Yes, when "Remove the agent" is off | `systemctl status hcimig-agent`, `hcimig logs` | `sudo /usr/local/sbin/hcimig agent --uninstall` |
| Source machine (Linux agent) | private kernel trace instance `instances/hcimig` (write record) | first copy, until the agent stops | No | `ls /sys/kernel/tracing/instances/` | stop the agent; it is removed at close |
| Source machine (Linux agent) | file systems frozen (`FIFREEZE`) | final copy only, when "Also pause writes during the final copy" is on (off by default; otherwise one `sync`, nothing held) | No: thawed when the new VM has every disk stored (before it adapts the system), or by the guard after 60 min. With "Keep writes paused until the source is off the network" (off by default; section 1.5): thawed only when the machine's network cards are down | step `source.freeze` / `source.thaw` | automatic; the guard process thaws if the agent dies |
| Source machine (Windows agent) | program `%ProgramFiles%\hcimig\hcimig.exe`, node file `%ProgramData%\hcimig\node.json` (written again with a new node secret after each copy), scheduled task `hcimig-agent`, log spool; the folder `%ProgramData%\hcimig` made, or set right, with owner Administrators and rights for SYSTEM and Administrators only, and anything in it that hcimig did not make deleted (section 2.1) | install command | No, by default (`cleanup.agent`) | `schtasks /Query /TN hcimig-agent /V /FO LIST` | `hcimig.exe agent --uninstall` |
| Source machine (Windows agent) | VSS shadow copies: one set of all volumes, taken at one moment with the applications' VSS writers, backup type "copy" (section 2.3); ETW session `hcimig write tracking` (Windows 7 / 2008 R2: `NT Kernel Logger`); test file `write-tracking-test.bin` | each copy; ETW from the first copy until the agent stops | No | `vssadmin list shadows`, `vssadmin list writers`, `logman query -ets` | automatic; leftovers removed at the next copy |
| Source machine (Windows agent) | services stopped (`source.services`), with the services that depend on them; record `%ProgramData%\hcimig\stopped-services.json` | right before the final copy, **only the services a person named** for this machine (`stop_services`; none by default) | **Yes, after a cutover**: they stay stopped. Started again by hcimig when the cutover does not happen | step `source.services`; `sc query <name>`; the migration report | `net start "<name>"` (the record and the report give the commands) |
| Source machine (agent) | network cards disabled, or shut down | cutover, only if chosen | Disabled: yes. Shut down: yes | step `power.source-off` | enable the cards / start the machine |
| Source platform (VMware) | temporary snapshot `hcimig-m<id>-<time>` | each copy of a running VM | No | step `source.snapshot`, vSphere snapshot list | automatic; by hand if the record says "WAS NOT REMOVED" |
| Source platform (VMware) | free space and capacity of the VM's datastores read; `RefreshDatastore` asked when vCenter's numbers are old (a read: nothing on the datastore changes); hcimig's own snapshot removed early when the datastore runs short | before each snapshot of a running VM, and every few minutes while it is held | No | step `source.space` | nothing to undo; the floor is in Settings |
| Source platform (VMware) | changed-block tracking (CBT) switched on | first copy, unless switched off in Settings | **Yes** | VM option `changeTrackingEnabled` | switch it off in vSphere |
| Source platform (VMware) | changed-block tracking switched off and on again, with a snapshot taken and removed in between | only when a person orders **Reset change tracking** (`reset-tracking`) | On, as before; its record starts anew, so the next backup that uses it reads the whole disks once | step `source.tracking-reset` | nothing to undo |
| Source platform (VMware) | NICs "Connected" off, or guest shutdown / power off | cutover, only if chosen: **before the final copy** | Yes, once the cutover has happened; put back as it was if it does not | step `power.source-off`, `power.source-on` | tick "Connected" again / power on |
| Source platform (VMware) | collector VM and its ISO | only when an operator deploys one | Yes, until removed | VM annotation "hcimig collector" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Hyper-V) | checkpoint per copy, RCT reference points (two of good copies, one of a paused or stopped copy), host agent service (task `hcimig-hyperv-host`; it replaces its own program when the manager is updated) | each copy / while the host agent is installed | Checkpoints no; reference points until the job's cutover, or until the job is detached or the host agent removed; left-over points named `hcimig-<job>-<time>` on request (`ctl check --remove-left-over`) | step `source.snapshot`, `source.refpoint` | automatic; **Remove** on the host (`cleanup.host-agent`) |
| Source platform (Hyper-V) | VM Notes text and NICs disconnected from their switch | cutover, only if "disconnect" chosen: **before the final copy** | Yes, once the cutover has happened; connected again and the Notes line removed if it does not | VM Notes; step `power.source-off`, `power.source-on` | reconnect each adapter to the switch named in the Notes |
| Source platform (Hyper-V) | guest shutdown (`Stop-VM`), before the final copy | cutover, only if "shut down" chosen | Yes, once the cutover has happened; started again if it does not | step `power.source-off`, `power.source-on` | start the VM |
| Source platform (Nutanix) | collector VM `hcimig-collector-xxxx` and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM description "hcimig collector: created by hcimig, safe to delete when no migration is running"; image annotation names hcimig | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Nutanix) | snapshot, then a temporary volume group opened for an hcimig iSCSI name (or, when iSCSI cannot be used, one temporary image per disk) | each copy | No: removed at the end of each copy | step `source.snapshot`, `source.volume-group`, `source.image` | automatic; names start with `hcimig-` |
| Source platform (Nutanix, **on by default**: the machine's setting "Track changes with a protection domain" = Automatic; proven by a whole migration on one cluster, AOS 7.3) | a protection domain `hcimig-<vm>-m<owner>-pd` holding only this VM, for a VM that is in no protection domain, and its local out-of-band snapshots (kept 7 days by the cluster at most); instead of the plain snapshot each copy reads one of them through a temporary volume group | first copy | **Yes** while the migration runs: the domain and the snapshots of the last copies (at most two); removed when the job is done or deleted, or by the next copy after the setting is switched off | Prism > Data Protection, step `source.snapshot` (`protection_domain`, `pd_snapshot`) | automatic; to not have it at all, set the machine's setting to Off (job param `nutanix_pd=off`) before its first copy; by hand: delete its snapshots, remove the VM from it, delete the domain |
| Source platform (Nutanix, only when the setting is "Also use the VM's existing protection domain"; untested) | for a VM that is already in a protection domain: hcimig's own local out-of-band snapshots in **that** domain. Each covers every VM of the domain | each copy | The snapshots of the last copies (at most two) while the migration runs; the last ones expire by themselves after 7 days. Nothing else of the domain changes | Prism > Data Protection > the domain's local snapshots, step `source.snapshot` | automatic; delete hcimig's snapshots by hand only if needed (they are the out-of-band ones taken while the migration ran) |
| Source platform (HCI source, run on HCI 6.12 only) | CD drive set to the boot image, boot order CD first, memory 2048 MB if the VM has less than 1536 MB, VM powered on | start of the migration of a powered-off VM | No: put back when the job is done or deleted (`hci-source.restore`). The image file stays on the datastore | the job's list of changes | automatic; by hand from the recorded original values |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | temporary snapshot `hcimig-m<id>-<time>`; the VM locked "for backup" (shown as "Backing up"); one read-only disk port per disk on a cluster node | each copy, also of a running VM | No: ports closed, lock ended and snapshot removed at the end of the pass. The lock ends by itself within 5 minutes after a reader that died | step `source.snapshot`, `source.snapshot-remove`; SCP's operation log | automatic; a leftover snapshot is removed by the next copy, or delete it by name in SCP |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | changed-block tracking (CBT) switched on for the VM | first copy, unless switched off in Settings; never when it is already on | **Yes** | SCP: the VM's CBT state | switch it off in SCP when no backup product uses it |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | "Connect" off on every network card (an edit of the VM through SCP: **with it SCP also wrote the async IO mode `aio=native` into the disks' settings** of a VM that had been made on the HCI side), or guest shutdown | cutover, only if chosen: **before the final copy** | Yes, once the cutover has happened; connected or started again if it does not. The IO mode stays | step `power.source-off` (it quotes SCP's own list of what the edit changed), `power.source-on` | tick "Connect" again / power on |
| Source platform (Sangfor SCP collector, untested) | collector VM `hcimig-collector-xxxx` (admin project, chosen resource pool) and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM and image description "hcimig collector: created by hcimig, safe to delete when no migration runs" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`): the VM goes to SCP's recycle bin |
| New VM | created on the destination; its disks receive the copy | set-up | Yes (it is the result) | the job | delete it on the destination |
| New VM | adaptation of the copied system (`finalize.*`) | cutover, after the final copy | Yes | step ids in section 4 | section 4, per change |
| New VM | the OLD platform's guest tools taken out of the copied system (`finalize.oldtools`, 4.2 and 4.3a): on Linux VMware's and Microsoft's own packages by the system's own `rpm` / `dpkg`, a tar install of VMware Tools by its own uninstaller; on Windows VMware Tools by VMware's own uninstaller, after its cached installer file was changed. Never on the source | Linux: cutover, in the adaptation. Windows: the new VM's first start, as the last part of the one-time script | Yes (they are gone from the new VM; the source keeps them) | steps `finalize.oldtools`, `oldtools.*`; the machine's page "Old platform tools"; the migration report; `%SystemRoot%\Temp\hcimig-oldtools.log` | install them again in the new VM if wanted. To keep them: Settings "Remove the old platform's tools after migration" off, or `remove_old_tools=off`, before the cutover |
| New VM's network | ARP probes (sender address 0.0.0.0) for the source's IPv4 addresses, sent by the boot image in the new VM; when one answers the cutover waits and the new VM is not started | cutover, after the adaptation, before the switch; again when a person chooses "Look again and start". Not with `address_check=off` | No: a few broadcast frames, nothing is configured | step `address.look`, `RESULT addr-probe=` in the adaptation log | nothing to undo |
| New VM | every network card disconnected at its start | only when a person chooses "Start with network cards disconnected" for a cutover that waits because the source's address answered (Sangfor HCI) | **Yes**, until connected | step `address.look`, `boot.switch-to-disk` (field `cards`) | connect the cards on the platform; a restart from the hcimig image (`reimage`) connects them |
| New VM | its disks looked at, read-only, to say what the system is used for (a domain controller, a database server): switched to read-only, mounted without journal replay, released (4.1b) | after a copy of a source read through its platform: the first, then at most once a day; never before a cutover | No | step `guest.look` in the new VM's record, `guest.roles` in the job's | nothing to undo: nothing is written |
| Source machine (agent) | **read only**: the names of database units and processes (Linux), `ProductType` and the names and `Start` value of nine kinds of service key (Windows) (1.2, 2.2) | with each report of the machine | No: nothing is left | the job's `guest_roles`, step `guest.roles` | nothing to undo |
| New VM | a virtual TPM 2.0 of its own (section 4.1) | creation, when the source has a TPM or the machine's setting says on | Yes | the platform's VM settings ("Enable TPM 2.0"), the record | turn it off with the VM powered off |
| Destination platform (HCI) | boot image file on the datastore (the manager's own is found by its exact file name and, when HCI lists a size, by its size: a file whose name differs only in letter case is left alone and the manager uploads its own; a file of the exact name with another listed size is not used, and making a new VM fails with that reason until a person deletes or renames the file); VM switched to its disk; tools image loaded | set-up / cutover | Image: yes | step `boot.switch-to-disk`, `tools.load` | delete the image when no VM uses it |
| Manager | job record, trail, audit log `logs/audit.jsonl` | always | Yes | console, `/api/audit`, bundle | not undone: it is the audit trail |

---

## 1. Linux agent source

### 1.1 Install

The install command shown under "Add a machine" downloads the program as `hcimig-agent` into the current
folder with `curl`, which accepts only the manager's key, runs it as root (`sudo` where there is one) and
deletes the file when it ends. The longer command under *Older Linux* downloads it as `hcimig` with `curl` (with `wget` when
that curl cannot speak TLS 1.2, as on RHEL/CentOS 6 before 6.7, and over plain HTTP from the same port
when neither can; the SHA-256 check of the file decides every time) and runs `sudo env HCIMIG_ENROLL=<code> ./hcimig agent --manager '<url>'` (without `sudo`
when it is already root). After an install it deletes the downloaded `hcimig` from the current
folder (the installed program is its own copy); the file stays when nothing was installed. The
install code is used by the install command only: the installed service proves itself with its node
file, is not given the code (also not in its environment), and does not use one. On a
kernel older than 2.6.32 it stops before the download and says to use the boot ISO. Run as root with `--manager`, the
program installs itself as a service (`cmd/hcimig/service.go`, `installService`). Without root it runs
only in the terminal and installs nothing.

| Item | Path or name | Mode | Notes |
|---|---|---|---|
| Program | `/usr/local/sbin/hcimig` | 0755 | copied through `hcimig.new` and a rename. `/usr/local/sbin` is used so that SELinux gives it the ordinary program label of that folder |
| Node file | `/var/lib/hcimig/node.json` | dir 0700, file 0600 | JSON: the manager URL with its certificate pin (`#sha256=`), the node id, the node secret, the name. The install code is never written to disk. After each copy of this machine ends, the manager gives the agent a new node secret, and the agent writes the file again with it (same place, same mode, through a temporary file and a rename) before it uses it; the copy of the file that went to the new VM with the disks then no longer works. When the file cannot be written, the agent keeps the secret it has. An agent of a build before this behaviour keeps its secret until it updates itself. Record: `node.rekeyed` in the manager's audit, `enroll.rekeyed` in the agent's log While this machine's writes are paused for a cutover the new secret waits: the file is written when the writes go on, and not at all when the agent is removed then (the manager ends the old secret with the cutover). |
| Service with systemd | `/etc/systemd/system/hcimig-agent.service` (0644), link in `multi-user.target.wants` | | `Restart=on-failure`, `RestartSec=10`, `RestartPreventExitStatus=3`, after `network-online.target`. The description says how to remove it. Then `systemctl daemon-reload`, `enable`, `restart` |
| Service without systemd | one line in `/etc/rc.local`, on SUSE 11 and before in `/etc/init.d/after.local` (the file these systems run at the end of a start; builds before 2026-12-15 wrote the line into `/etc/rc.local` there, which nothing runs: a new install takes it out), ending `# hcimig-agent` (a line of an earlier install is replaced); `/var/lib/hcimig/loop.pid` and `agent.pid` (the process numbers of the loop and of the agent it runs) | file made 0755 | a restart loop (`/bin/sh -c ... hcimig-agent-loop`) that starts the agent again 10 s after a failure and ends when the agent ends with exit code 0 (removed, or stopped on purpose) or 3 (no longer known to the manager), or when the program is gone. It ignores the hang-up signal, so it outlives the terminal it was installed from. A second install starts a new loop, which stops the agent of the one before (a `kill` of the process in `agent.pid`, only when its command line names hcimig); the old loop then ends by itself. `HOME` is set to `/root` when rc.local gives none. Put before a final `exit 0`. A new file starts with `#!/bin/sh`. The loop is also started at once. Nothing watches the loop itself: when the loop is killed, its agent runs on but is not started again after that until the next start of the machine or the next install (seen on the lab, CentOS 6) |

systemd is used when `systemctl` exists and `/run/systemd/system` exists.

The installer waits up to 10 minutes for the service to report in, and reports the outcome to the
manager (`agent.install` or `agent.install-failed`). On failure it collects, read-only:
`systemctl status`, `journalctl -u hcimig-agent -n 40`, the `rc.local` line, `ps`, the spool tail and
the last SELinux AVC line from `/var/log/audit/audit.log`.

### 1.2 Idle

- The agent runs as root. It polls the manager over HTTPS with the pinned certificate
  (`/api/node/poll`, `/api/node/register`, `/api/node/logs`, `/api/node/report`). It opens no listening
  port.
- Log spool: the service's in `/var/lib/hcimig/log-spool-<hex>/`, beside its node file; the install
  run's in `/root/.cache/hcimig/log-spool-<hex>/` (dir 0700, files 0600, never opened through a link; a
  spool folder that is not private to the user, or lies in a folder others can change, is not used and
  the events stay in memory): `events.jsonl` (rotated, 4 files, 64 MB together by default),
  `state.json`, `agent.log` (rotated `agent.log.1`, `.2`). Secrets are masked before writing.
- A service of an earlier version kept its spool in `/tmp/hcimig/log-spool-<hex>/` (systemd, which
  gives it no home) or `/root/.cache/hcimig/log-spool-<hex>/` (rc.local). At its first start after the
  update the agent copies that spool's files (without following links) into the new folder, removes
  them, and removes the old `log-spool-<hex>` folder and its `hcimig` folder when they are empty; the
  record says "the log spool moved from … to …". An old folder that is not root's alone is left
  untouched, nothing in it is read or sent, and the record says so. Nothing is moved when the new
  folder already holds events. The unit, the `rc.local` line, the program and the node file are not
  changed for this.
- Disks are not read while idle. Once the first copy has started, the write record (1.3) keeps running
  until the agent stops.
- With what it reports of its machine, the agent says whether the system is a database server
  (PostgreSQL, MySQL / MariaDB, MongoDB, Oracle). For that it **reads**: the names of the links
  under `/etc/systemd/system/*.wants/` and `*.requires/`, the names of the start links in
  `/etc/rc[2-5].d/` (and `/etc/rc.d/rc[2-5].d/`), each process's name in `/proc/<pid>/comm`, and
  whether `/etc/oratab` has a line that names a database. Nothing is started, stopped, written or
  asked of the database. Only names of those kinds leave the machine. What the manager does with
  it: [after-migration.md](after-migration.md), section 13.

### 1.3 Copy

| Part | What happens | Step |
|---|---|---|
| Priority | Since 2026-12-21: the agent runs below the machine's own programs, so the applications come first and a copy goes slower while the machine is busy. Every thread of the agent gets `nice` 10 and the lowest best-effort disk priority (`ioprio_set`, best effort level 7; not "idle", which a busy disk could hold up for good), set again every 15 s for threads made since. A final (cutover) copy runs at normal priority, as the applications wait for it, and the agent goes back down afterwards; where going back up is not allowed (no `CAP_SYS_NICE`), the final copy stays low and the log says so. Since 2026-12-23 every copy of a machine runs at normal priority when its setting **Copy priority on the source** is Normal (job setting `copy_priority=normal`; default low; an older agent stays low). Not on a machine started from the hcimig boot image. Nothing outside the agent's own process is changed | `priority` |
| Reading | Disks are opened read-only (`O_RDONLY`, `O_DIRECT` with a buffered fallback). The inventory reads `/sys`, `/proc` and files in `/etc`; while no copy runs the agent reads it again every 5 minutes (less often on a machine where that takes long) and sends it to the manager only when something changed, for example a RAID set that lost a member or a disk that was added. Nothing is written to the disks | `source.open`, `inventory` |
| Write record | A private trace instance `instances/hcimig` (mode 0700) is made under `/sys/kernel/tracing` or `/sys/kernel/debug/tracing`. If neither is mounted, tracefs (or debugfs) is mounted there and unmounted at close. Events `block/block_bio_queue` and `block/block_rq_complete`, reads filtered out; buffer 1–8 MiB per CPU. No kernel module is loaded and no other program is started. A self-test writes a marker to `trace_marker`. A leftover instance from a crash is removed at the next start. Needs root and a kernel with trace instances (3.10 or later) | `source.record-*` |
| Flush | Every copy that does not freeze, the final one included: one `sync`, so what Linux still holds in memory is on the disks before they are read. Nobody is stopped from writing; a `sync` that takes longer than a minute is not waited for. This is the default for a Linux agent since 2026-12-09: enough for a trial, and for production when the services are stopped before the cutover. |
| Freeze | Only on the final copy, and only when "Also pause writes during the final copy" is switched on (off by default for a Linux agent since 2026-12-09: a freeze holds every writing program until the final copy ends). `sync`, then `FIFREEZE` on ext2/3/4, xfs, btrfs, reiserfs, jfs and f2fs mounts backed by `/dev`, deepest first, `/` last. A guard process `hcimig thaw-guard <minutes> <mounts>` thaws them if the agent dies, or after `--freeze-max` (60 minutes by default). A final copy that the guard cut short this way is **not used**: the pass ends with an error before the new VM adapts anything ("released by the freeze time limit"), nothing is switched, and the cutover has to be started again (what was read after the thaw is not from one moment; built 2026-12-05, tested on the engine with a stand-in, not yet with a real freeze that ran out). Thawed when the new VM has confirmed every disk as written and synced | `source.freeze`, `source.thaw` |

The freeze is held only while the final copy reads the disks. As soon as the new VM has confirmed
every disk as written and synced, the agent thaws the file systems; the adaptation of the new VM
(section 5) runs after that and reads nothing of the source, so applications do not wait for it. What
an application writes after the thaw is not on the new VM: stop it, or choose to disconnect or shut
down the source, when nothing may be written after the final copy. The guard's limit bounds the freeze
if the agent dies. The same holds for the other readers: a VMware snapshot (quiesced or not), Windows
shadow copies and a Hyper-V checkpoint of the final copy are released at that moment, while the new VM
adapts the system.

**Keeping the pause until the source is off the network** (job setting `pause_hold`, off by default;
the cutover dialog offers "Keep writes paused until the source is off the network" for a Linux machine
with the agent when "Also pause writes" is ticked and the source is to be shut down or taken off the
network). The agent then does not thaw when the disks are stored: the file systems stay frozen while
the new VM is adapted and switched to its own disk, and are thawed only after the machine's network
cards are down (section 1.5). Every program that writes waits for all of that time: 44 seconds in the
lab runs, of which the copy itself took 23. What this gives: no write that the source confirmed to
anyone over the network after the final copy is missing on the new VM. What it does not give: requests
that reached the source during the pause wait in memory and are written on the source at the thaw,
unanswered (the cards are down by then); they are not on the new VM, and whoever sent them got no
answer.

**Preselected for databases and application groups**. When nobody has chosen,
`pause_hold` is on for a machine where it fits (a Linux agent on its own system, "Also pause writes"
ticked, the source to be shut down or taken off the network) **and** a database was found on it
(PostgreSQL, MariaDB/MySQL, Oracle, MongoDB, SQL Server) or it is in an application group. Reason: a lab
run showed such a source going on for 40 to 90 seconds after its final copy, and what it
wrote then was not on the new VM. The cutover dialog shows the box ticked and says why; it can be
unticked. A person's choice is kept with who made it and when, and an explicit "off" stays off (also for
jobs that had an explicit value before). The record line `cutover.pause-hold` at the start of the
cutover says which applies. The alternative not taken: keep it off by default and only warn. Whenever a
source ran on after its final copy without the pause kept, the record and the report say for how long
(from the thaw to the source going off) and that what was written in that time is not on the new VM; for
a database with "shut down" or "disconnect" it is a warning-level row.

**A final copy whose connection is lost while the writes are paused**. The agent
does not go on retrying with the file systems frozen. It tries to reach the new VM again for **30
seconds** (2 s apart, each attempt waits 10 s at most), then thaws, tells the manager at once why (the
line goes out without writing to the frozen disks first), and the final copy ends as failed: held or
asked like any other failed final copy, nothing adapted, the source untouched apart from the pause. A
new final copy pauses the writes again. 30 seconds: a link that drops or flaps is back within seconds,
and the database clients measured on the lab waited about 30 seconds before they gave up. When every
disk had already been stored, the agent instead thaws and goes on (the copy is good). While a pause
lasts, the job and its group show "writes on the source paused since <time>".

Since 2026-12-11 (after release 141) the agent **pauses the writes only after the new VM has answered**:
it connects and completes a small exchange first, on the first try and on every retry, so a final copy
that cannot reach the new VM does not freeze the source at all (on the lab an automatic retry had frozen
the source for another 49 s while the link was still down). While the writes are paused the agent
watches the connection closely: one small message every 5 s, the link counted as lost after 20 s without
an answer, and on Linux the kernel told to give up unacknowledged data after 10 s (`TCP_USER_TIMEOUT` on
that one connection; no system setting is changed). The 30 seconds count from the moment the new VM was
last heard, not from when the loss was noticed (measured on the lab before this: released after 1 min
44 s, because the loss was only noticed at a 60 s limit). Written 2026-12-11, not yet run on a real
system.

**What the source's applications do while their writes are paused** (run on the lab: Rocky
Linux 9.6 with PostgreSQL 13, MariaDB 10.5 and nginx 1.20 as the distribution installs them, and a client
outside that sent each of them one write, one read and one page request a second and waited up to 90
seconds for each answer):

| | Pause during the final copy only | Pause kept until off the network | A freeze of 150 s, made by hand |
|---|---|---|---|
| Writes waited | 1.7 s | 47 s | 150 s |
| Database writes | one waited 1.6 s; none failed | none answered from the first second; the 44 that arrived were committed on the source at the release, unanswered | waited; after about 100 s both databases had no connection left and refused new ones ("remaining connection slots are reserved", "Too many connections"), so requests failed instead of waiting |
| Database reads | not touched | PostgreSQL answered all through; MariaDB stopped answering 21 s into the pause | PostgreSQL until its connections ran out; MariaDB stopped after 15 s |
| A static page from nginx | one waited 1.6 s | not served at all: nginx writes its access log for each request | the same; served again after the thaw |
| A new SSH login | worked | worked | worked |
| A service with a 10-second systemd watchdog that writes before each heartbeat | not touched | killed by systemd ("Failed with result 'watchdog'", core dump) and started again; the kill took effect at the release | the same |
| Logging | not touched | `auditd` waited; the journal (in memory on this system) and `logger` went on | with the journal on disk `systemd-journald` waited too (`logger` still returned); audit records went to the kernel log, which dropped some ("kauditd_printk_skb: callbacks suppressed"); the kernel wrote nine "blocked for more than 120 seconds" warnings |
| After the release | | every service went on by itself, none failed | the same |
| Database writes the client had confirmed that are missing on the new VM | 59 of 118 in each database: the source stayed on the network 57 s after the final copy | 0 of 73 | |
| The databases on the new VM | both start with their own crash recovery, as after a power cut, and hold every write confirmed before the final copy | the same, and every confirmed write | |

So the plain pause costs the applications almost nothing and protects nothing after the final copy: stop
the applications before the cutover, or keep the pause. The kept pause loses nothing that was confirmed,
and for its length every program that writes anything, a log line included, stands still. Not looked at:
members of a cluster (Pacemaker, keepalived, Patroni, Galera, a replica set): a member that writes
nothing for most of a minute is likely to be taken for dead by the others, and fenced or replaced in the
middle of the cutover, so take it out of its cluster first; a hardware watchdog; Debian and Ubuntu;
containers; a load of more than a few requests a second. **Not paused at all, and not said in the record:**
a program that writes straight to a disk or partition without a file system (Oracle ASM, raw devices),
and a file system that cannot be frozen (FAT, so the EFI partition).

### 1.3a Software RAID read as plain disks (the default; run on the lab with CentOS 6.6 and Rocky 9.6)

A Linux source that mirrors or stripes its data itself (an md RAID set) does not need that on the new
platform, which keeps copies of every virtual disk: a RAID inside the VM writes everything twice, takes
the space twice and rebuilds itself at the first start. So by default each set that the agent can turn
arrives as **one plain disk with the same data**, and the set's members are not copied. It is a choice
per machine, shown on the set-up form only for a machine that has such a set ("Turn software RAID into
plain disks", ticked; untick it to copy the sets with their disks as before), and `--raid as-is` in
`hcimig ctl create`. The machine's record says which was chosen and what each set becomes.

| Part | What happens |
|---|---|
| On the source | Nothing is changed. The agent reads `/dev/mdN`, the device through which the running system itself presents what the set holds, read-only, in place of the set's member disks. A degraded set is read whole through it. For the set's UUID it reads `/sys/block/mdN/md/uuid` or, where the kernel has none, 4 KiB of one member's superblock. The migration keeps that UUID and follows the set by it: Linux numbers a set without a number of its own anew at each start (`md127`, `md126`, ...), so after a restart of the source the set is read under whatever number it has then, and the migration's record says so once |
| Which sets | Every started md set **except**: one the system starts from (it holds `/`, `/boot`, `/boot/efi` or `/usr`, or the kernel's command line names it by device or `rd.md.uuid`), a firmware RAID (IMSM, DDF), a set built on or part of another set, a set whose members are not partitions of the disks in the migration, and any set on a system that does not show what its root file system lies on (a kernel before 2.6.27: Red Hat / CentOS 5 and older; or a root mounted from a name without a device). Those are copied as they are, and the pre-check names each with the reason |
| The disks of the new VM | One disk per turned set, of the set's size (what `/dev/mdN` holds: a file system, an LVM volume or a partition table, with no table added). A source disk that holds nothing but members of turned sets is not copied. A source disk that holds other things too is still copied, with the members read as zeros: the partition is there and empty, and the set's superblock with it, so the new VM cannot put a second, stale copy of the set together |
| Later copies | Writes to a set read as a plain disk are recorded on the set's own device (`/sys/block/mdN`, kernel 3.10 and later, with the same checks against the kernel's counters as for any disk; run on the lab on kernel 5.14 with RAID 1 and RAID 5 sets under constant writes: a compare of every block afterwards found nothing the record had not named): a later copy reads what was written to the set since the copy before. What md writes to the members by itself (a rebuild, its superblocks) does not change what the set holds. Where the record cannot be used or checked (older kernels; a set whose counters the kernel does not keep), every copy compares that disk in full and says so. A copy that finds the counters of the disks under the set unchanged since the copy before does not read it again. On a source disk copied with members as zeros, writes inside the members are not read |
| On the new VM | See `finalize.scan`, `finalize.fstab` in 4.2: the set's names in `fstab`, `crypttab` and the boot loader's files become `UUID=`, and its `ARRAY` line in `mdadm.conf` is commented out. The names followed are `/dev/mdN`, every name the source reported for the set, `/dev/md/NAME` made from the set's own name (also when that link was missing on the source at that moment), and the name the system's own `mdadm.conf` gives the set (found by the set's UUID, read before the line is commented out), each with its partitions (`mdNpM`, `NAMEpM`, `NAMEM`) |
| If the source changes | A set that was stopped or removed after the set-up makes the next copy fail with that reason, before anything is read; nothing switches to "as it is" by itself. Remove the machine and set it up again |

**Windows: volumes on dynamic disks (built 2026-12-07; run on the lab the same day on one system,
Windows Server 2022 with five volumes of the five kinds on four dynamic disks; no other Windows
version yet).** The same choice, same default, for a Windows source read by its agent.

| Part | What happens |
|---|---|
| On the source | Nothing is changed. The agent reads each such volume through its own device (`\\?\Volume{...}`) and, as for every NTFS volume, from a shadow copy of it, read-only, in place of the dynamic disks the volume lies on. To decide, it reads the partition table of each disk (a dynamic disk is an MBR partition of type 0x42 or the two GPT partition types of Windows' disk management), the first sector and the length of each volume, and runs `diskpart` with the one command `list volume` |
| Which volumes | All of a machine's volumes on dynamic disks, or none: every dynamic disk carries the list of all volumes and disks of its group, so a dynamic disk copied beside the plain disks would show the turned volumes a second time, as failed ones. **None is turned** when one of them: holds Windows itself, or lies on a disk the machine can start from; is not NTFS; has a file system made for sectors other than 512 bytes, or one that does not fit the volume's length; has a piece on a disk that is not in the migration; or when `diskpart` lists another number of volumes than can be opened (a failed volume has no device and would be left behind) or cannot be asked. Then every disk is copied as it is, and the pre-check names each volume with the reason |
| The disks of the new VM | One disk per volume, a whole number of GiB: a GPT partition table made by hcimig, then from 1 MiB on one basic-data partition of the volume's exact length that holds what the volume held, whatever it was made of (simple, extended, spanned, striped, mirrored, RAID-5). The partition's own id in the table is the volume's id; Windows keeps drive letters and mount folders against that id, so the new VM shows the volume under the same letter and folders with nothing changed in its registry (tried by hand on Windows Server 2022 with a virtual disk file, 2026-12-06; on the lab run of 2026-12-07 all five volumes, one of them also mounted in a folder, came up under their letters, labels and that folder, file checks clean). The table is the same bytes at every copy. The dynamic disks themselves are not copied. Disks that are not dynamic are copied as always |
| Later copies | Windows' writes are recorded per physical drive. For a volume whose pieces lie in it as a straight run or as stripes (simple, extended, spanned, striped, mirrored; Windows is asked where bytes of each piece are, and the answer is checked at a few hundred places), what was written inside its pieces is read as written to its plain disk, so a later copy reads only that and a check sample (built 2026-12-07; run on the lab the same day on Windows Server 2022: with writers running on every volume, later copies read the four such volumes by the record, and a compare of every block found nothing the record had missed; one system, no other Windows version yet). For this the dynamic drives the volume lies on are added to the agent's record of writes (read-only, as for every disk). A RAID-5 volume, where a byte's place depends on where the parity lies, has no record: every copy compares its disk in full, reading what the file system uses, and the copy says so. A volume whose pieces are not where they were at the copy before (a mirror added or taken away, a piece moved) is compared in full once |
| On the new VM | Nothing is changed for it inside Windows beyond what every migrated Windows with more than one disk gets: the new-disk policy is "online" for the first start, so that the new disks come up by themselves, and is then put back (section 4, `fix_disks_online`). Before that was built, the first run on the lab left one of five such disks offline; with it, the second run had all five online at the first start |
| If the source changes | A volume made larger or smaller so that its plain disk would have another size, or one that is gone, makes the next copy fail with that reason before anything is read. Remove the machine and set it up again |

Not built yet: a Windows system on dynamic disks and volumes that are not NTFS (copied as they are),
a record of writes for a RAID-5 volume of Windows read as a plain disk, sets the system starts from, the
boot image and platform readers (they send no plan, so they copy as they are).

### 1.4 Self-update

- Asked by the manager only when the agent runs as the service, reports an older release, and no copy
  runs or is about to start. At most 3 tries per manager version, one hour apart. Switched off in
  Settings with `agent_auto_update` set to false (stored as `no_agent_auto_update`).
- The agent downloads `/dl/auto?...` from its manager over the pinned connection into
  `/usr/local/sbin/hcimig.new` (0755, at most 512 MB), runs it once to check its version, and renames it
  over the program. It exits with code 4 and the service starts the new program.
- Trail: `agent.update`, `agent.updated`, `agent.update-failed`.

### 1.5 Cutover

Nothing is done to the source unless a person chose it ("The source machine at cutover"):

| Choice | What the agent does | Stays? | Undo |
|---|---|---|---|
| `keep` (default; also when nothing is chosen) | nothing | | |
| `disconnect` | after 10 s: `nmcli networking off` if NetworkManager runs, then `ip link set dev <card> down` for every card except `lo`. No configuration file is changed | With NetworkManager: across a restart. Without it: **the cards come back at the next restart** (the record says so in capitals) | `nmcli networking on`, or `ip link set dev <card> up` |
| `shutdown` | with systemd: `systemd-run --on-active=10 ... systemctl poweroff`; otherwise `shutdown -h +1` | Yes | start the machine |

With the agent and "Remove the agent" on (the default), the order is: remove the agent first, then
disconnect or shut down (section 5). With `keep` the agent is removed only once the new VM is started
(since 2026-12-11): a cutover that waits for a person before the start (an address that answered, a
hook) keeps hcimig on the source, so that a next copy can still be made from it; the record says
"hcimig stays on the source until the new VM is started".

With "Keep writes paused until the source is off the network" (`pause_hold`, Linux agent, with
`disconnect` or `shutdown`) the order is another one, and nothing waits 10 seconds:

| Step | What the agent does | Recorded |
|---|---|---|
| 1 | Tells the manager that the machine is off the network in 3 seconds (the last thing it can say), and for a removal that it removes itself afterwards | `power.source-off`, `cleanup.agent` ("removes itself ... once that machine is off the network") |
| 2 | Sets every network card with a device behind it down, except `lo`, with the kernel call `SIOCSIFFLAGS` (flag `IFF_UP` cleared). No program is started and nothing is written to a disk for this: the file systems are still frozen | the machine's own log: "network cards down at 12:13:21.377 (ens18); the writes were let go at 12:13:21.386" |
| 3 | Thaws the file systems (`FITHAW`), stops the guard | `source.thaw` in the machine's own log |
| 4 | Tells the network service to leave the cards down. `disconnect`: as in the table above (`nmcli networking off`, `ip link set ... down`), which stays across a restart with NetworkManager. `shutdown`: `nmcli -w 3 device disconnect <card>` and `ip link set dev <card> down`, which holds until the machine is off only: **a source that is started again later comes up on the network as before** | NetworkManager's own log |
| 5 | Removes hcimig (section 1.6), when "Remove the agent" is on. The manager is not told the outcome: the list of what was removed is in the machine's own log (journal, `/var/log/messages`) | there only |
| 6 | `shutdown`: shuts the machine down as in the table above | |

The pause is given up, and the record says so with a warning, when the machine cannot be sure that the
cutover still goes on: the manager was not reached for 2 minutes, no order came for 15 minutes, another
copy was ordered, hcimig is stopped on the machine, or the manager says that the cutover did not happen
(`release-source`). The guard's 60 minutes bound everything as before. If the manager then repeats the
final copy of that cutover, the agent does not take the earlier result: it pauses the writes again,
copies what was written meanwhile and has the new VM adapted again (that copy compares the whole disks:
2 min 19 s for 20 GiB on the lab, under the pause). When a card could not be set down, the pause is
released all the same and the record says "THE SOURCE COULD NOT BE TAKEN OFF THE NETWORK".

Run on the lab with a running Rocky Linux 9.6 (UEFI, xfs on LVM, NetworkManager), a
service on it that confirms a request only after it wrote it to disk with `fsync`, and a client outside
that sent two requests a second: `disconnect` (every one of the 136 confirmed requests on the new VM,
none confirmed after the freeze began), `shutdown` (96 of 96; the machine was off according to the
platform, and came back on the network when it was started again), and `disconnect` with the manager
cut off from the source for four minutes from the moment the pause began (the pause ended by itself
after 2 minutes, the source confirmed 282 more requests, the manager repeated the final copy, and all
383 confirmed requests were on the new VM). The first run of that last case, one release earlier, had
lost 245 confirmed requests: the earlier copy's result was taken although the pause was gone; that is
what the rule above fixes. Not run: a Linux without NetworkManager, without systemd, with more than one
card, with bonded cards or VLAN cards; the manager's `release-source` after a failed switch.

### 1.6 After the job

With "Remove the agent from the source after cutover" on (the default), the manager sends `uninstall`
(step `cleanup.agent`). The agent waits up to one minute for a running copy, otherwise refuses. It
removes:

- in the spool directory, only `events.jsonl[.N]`, `state.json[.tmp]` and `agent.log[.N]`; other files
  are kept and reported;
- since 2026-12-11 (after release 141), every log spool folder of hcimig on the machine, not only the
  running agent's own: `hcimig/log-spool-*` under the temp folder, `/tmp`, `/var/tmp`, `/root/.cache`,
  `log-spool-*` in `/var/lib/hcimig` (and that folder when it is empty), and the cache folder of the user who ran the install (the install run keeps its own spool there; the
  lab found it left behind). A spool that a running reader of this machine uses is kept and named. The
  service is stopped before the folders are removed, so its last line cannot create one again. The
  result line says "removed (N removed, nothing of hcimig's left)" or "partial" with what is left and
  why;
- the service: `systemctl disable`, the unit, `daemon-reload`, and lines ending `# hcimig-agent` in
  `/etc/rc.local` (SUSE 11 and before: `/etc/init.d/after.local`); without systemd also `loop.pid` and `agent.pid` in `/var/lib/hcimig`. A removal run
  by hand (`hcimig agent --uninstall`, section 9) also stops the running agent: `systemctl stop
  hcimig-agent`, or without systemd the ordinary stop signal to the process named in `agent.pid` (only
  when its command line names hcimig). The agent that removes itself on the manager's order just
  ends, which ends the loop (a loop started by a build before 2026-12-05 does not end that way: the
  agent sends it the stop signal, when its parent is a shell running that loop or `rc.local`);
- the node file;
- the program, only if its name starts with `hcimig` and it is a regular file;
- empty directories named `hcimig*`.

Symbolic links are never followed. The result (`removed`, `partial` or `refused`) and the list of what
was left are reported to the manager.

With "Remove the agent" off, everything in 1.1 stays and the agent keeps running.

### 1.7 Manual removal

```
sudo /usr/local/sbin/hcimig agent --uninstall
sudo /usr/local/sbin/hcimig agent --uninstall --log-spool /var/lib/hcimig/log-spool-<hex>
```

(the service's spool; an install run's spool is under `/root/.cache/hcimig`).

It prints one line per item (`removed`, `not found`, `LEFT`) and `result: <state>`, and exits 1 unless
everything was removed. The "Clean up" part of the machine's page shows the exact command when the
agent was offline.

---

## 2. Windows agent source

### 2.1 Install

The install command (Windows 10 / Server 2016 and newer) downloads `hcimig-agent.exe` into the current folder,
runs it only when its SHA-256 is the one in the command, and deletes it when it ends. The longer command under
*Older Windows* runs on PowerShell 2.0 or later: it downloads `hcimig.exe` into the current folder
(over HTTPS; over plain HTTP from the same port where this Windows has no TLS 1.2 of its own, such as
Windows 7 and Server 2008 R2 without updates), deletes it again unless its SHA-256 is one of the manager's
builds, and runs `hcimig.exe agent --manager '<url>'`. Run as Administrator, it installs itself, and the
command then deletes the downloaded `hcimig.exe` from the current folder (the installed program is its
own copy). The downloaded file stays when nothing was installed.

| Item | Path or name | Notes |
|---|---|---|
| Program | `%ProgramFiles%\hcimig\hcimig.exe` | copied through `hcimig.exe.new` and a rename |
| State folder | `%ProgramData%\hcimig` | made, or set right again, before anything in it is written or read, by the install and by every start of the agent and the Hyper-V host service: a real folder (a link in its place is removed, not what it leads to), owner Administrators (SYSTEM is accepted too), a protected list with SYSTEM and Administrators full control handed down to what is in it, nothing inherited from `%ProgramData%` (`O:BAD:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)`). Every entry in it is looked at: one whose owner is not SYSTEM or Administrators, a link, or a file with a second name was not made by hcimig; it is deleted, nothing of it is used, and the agent's log names it ("… was not made by hcimig (its owner was not SYSTEM or Administrators, or it was a link): it was removed and nothing in it was used"). An entry of the right owner with other rights gets the folder's rights again. The one exception: a node file (`node.json`, `hyperv-host.json`) of an earlier build whose rights were already SYSTEM and Administrators only is kept and given owner Administrators. Each file hcimig makes there is made new (never opened as it is) and given owner Administrators before anything is written into it. The log says the folder's owner and rights as Windows reads them back, at the install and at each start of the service (`state folder check: …`). When the folder cannot be made safe nothing is written to it or read from it: the install fails and the service ends, both with the reason (the task starts the service again each minute) |
| Node file | `%ProgramData%\hcimig\node.json` | content as on Linux, and written again with a new node secret after each copy as on Linux. Written to `node.json.tmp`, made new in the state folder and given owner Administrators before the secret goes in, then renamed: owner Administrators, SYSTEM and Administrators only. A node file given by hand outside the state folder (`--node-file`) gets its rights with `icacls` before the secret goes in: folder `/inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F`, file `*S-1-5-18:F *S-1-5-32-544:F` |
| Scheduled task | `hcimig-agent` (`%SystemRoot%\System32\Tasks\hcimig-agent`) | created from `%ProgramData%\hcimig\hcimig-agent.xml` (made new in the state folder, deleted afterwards) with `schtasks /Create /XML /F`, then `/Run`. Two triggers: at the start of Windows, and every minute. Runs as SYSTEM (`S-1-5-18`) with highest privileges, no battery limits, no time limit, restart every minute on failure (999 times), one instance: while the agent runs the minute trigger does nothing, and an agent that was ended or crashed is started again within a minute. An agent installed by an earlier build (start-up trigger only) that has updated itself makes its task anew once, with the same command line and the second trigger, and says so in its log. A second copy of the service agent on one machine ends at once: the running one holds the lock file `%ProgramData%\hcimig\agent.lock` open, shared with nobody, and Windows deletes it when that agent ends. A named lock `Global\hcimig-agent-service` (what earlier builds held) counts only while SYSTEM or Administrators own it, i.e. while an agent of an earlier build still runs during an update; one made by another account keeps nothing from starting. The description says how to remove it |

The installer waits up to 30 s for the process to start and up to 10 minutes for the service to report
in. On failure it reports `schtasks /Query /V` and the spool tail.

### 2.2 Idle

As on Linux: outbound HTTPS only, no listening port. The task runs as SYSTEM, so the spool is in
`%SystemRoot%\System32\config\systemprofile\AppData\Local\hcimig\log-spool-<hex>\`.

With what it reports of its machine, the agent says whether Windows is a domain controller, runs
SQL Server or Exchange, or is a failover cluster node. For that it **reads** two places of the
registry: the value `ProductType` under `HKLM\SYSTEM\CurrentControlSet\Control\ProductOptions`, and
the names of the keys under `HKLM\SYSTEM\CurrentControlSet\Services` with the `Start` value of
those named `NTDS`, `MSSQLSERVER`, `MSSQL$<instance>`, `SQLSERVERAGENT`, `SQLAgent$<instance>`,
`MSExchangeIS`, `MSExchangeTransport`, `MSExchangeFrontEndTransport` and `ClusSvc`. No service is
asked, started or stopped, the directory and the databases are not opened, and nothing is written.
Only those names leave the machine. What the manager does with it:
[after-migration.md](after-migration.md), section 13.

### 2.3 Copy

| Part | What happens | Step |
|---|---|---|
| Priority | Since 2026-12-21: the agent process runs at **below normal** CPU priority and low disk priority (`SetPriorityClass`, `NtSetInformationProcess` ProcessIoPriority), so the applications come first and a copy goes slower while the machine is busy; programs it starts take the CPU class from it. A final (cutover) copy runs at normal priority, as the applications wait for it, and the agent goes back down afterwards. Since 2026-12-23 every copy of a machine runs at normal priority when its setting **Copy priority on the source** is Normal (job setting `copy_priority=normal`; default low; an older agent stays low). Nothing outside the agent's own process is changed | `priority` |
| Reading | Raw reads of `\\.\PhysicalDriveN`. The inventory (disks, volumes, registry values) is read again every 5 minutes while no copy runs (less often where that takes long) and sent to the manager only when something changed. Nothing is written to the disks | `source.open`, `inventory` |
| VSS | **One shadow copy set of all fixed NTFS and ReFS volumes of the copy, taken at one moment, with the applications' VSS writers** (below). When that cannot be made: one set without writers; when no set can be made: one shadow copy per volume through WMI `Win32_ShadowCopy.Create(<volume>, 'ClientAccessible')`, as before 2026-12-10. The record of the copy says which of the three it was. The ids are written to `%ProgramData%\hcimig\shadows.txt` (made new in the state folder, owner Administrators). Deleted when the new VM has every disk stored, at the latest at the end of the pass. Leftovers from a crash are deleted at the start of the next pass: only ids of the form Windows gives (`{GUID}`) read back from `shadows.txt` are used; any other line is ignored and said in the log ("the record of shadow copies left by an earlier run holds a line that is not a shadow copy's id; it is ignored") | `source.vss` |
| NTFS bitmap | The free-cluster bitmap of each NTFS volume is read from its shadow copy (`FSCTL`), so free space is not read or sent | |
| Page and hibernation files | Not read, like free space: `pagefile.sys` and `swapfile.sys` in the root of each NTFS volume, any other page file the registry names (`Session Manager\Memory Management`: `ExistingPageFiles`, `PagingFiles`), and `hiberfil.sys`. Their places on the disk are asked of the shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, read-only). On the new VM the files exist with their size and their content is zeros; Windows sets them up anew at its first start. **A crash dump waiting in the page file after a blue screen is not carried over.** Only a plain file with the system mark is treated this way: a link, a folder, a compressed file or an ordinary file of that name is copied in full, and the record says why. The registry is read, not changed | `source.vss` (fields `files`, `fs_files_not_read`) |
| Partition layout and the space outside the volumes | Each copy reads every disk's partition table (raw read, as above) and keeps, in memory, where each partition lies, its own id and the volume and file system in it, for the last 8 copies. **When the layout changed since the last good copy** (a volume made larger or smaller, moved, made, deleted or formatted with another file system), that copy reads and compares in full every part of the disk that is not the same volume at the same place in both, whatever the write record says, and the record says what changed ("the partitions of PhysicalDriveN changed since the last copy: …"). Why: a virtual or thin disk hands back zeros where Windows told it space is no longer used (TRIM), which is no write: on the lab (release 141) a shrunk D: and a new partition left 31 blocks past the end of every partition that the compare before the cutover found and took for a wrong record. **The space outside every volume** (partition tables, the gaps between and after the partitions, a partition without a volume such as the Microsoft reserved partition) is read and compared at every copy when it is at most 1 GiB per disk; more than that (a disk made larger and its volume not) is left to the write record and said. Nothing is changed on the source for it | `source.vss`, `source.changed-areas` |
| Volumes without a shadow copy | A volume that is neither NTFS nor ReFS (FAT32, exFAT) is read while Windows runs, without a shadow copy: hcimig asks Windows for shadow copies of NTFS and ReFS volumes only (whether Windows' own provider takes a FAT volume into a set has not been tried). From release 142 such a volume with a drive letter or mount folder is named like an NTFS volume whose shadow copy failed (`live` in the copy's report: the cutover is held until a person accepts it, `accept-live`); until then it was read without a word. A volume without a drive letter (the EFI system partition) is said in one quiet line per disk and not held. **Every volume read without a shadow copy is read and compared in full at every copy** (one without a letter when at most 1 GiB), whatever the write record says | `source.vss` (field `live`) |
| File names in the record | When blocks differ that the write record did not name, the agent asks the shadow copy which files hold up to 32 of them (`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, read-only; from release 142 up to 255 clusters of each block, was 8, and NTFS's own files are named first; a part of a block outside every volume read from a shadow copy is named as such) and puts at most 8 path names into the warning (Windows 7 / 2008 R2 does not answer this for a shadow copy: the warning then says so, with the cluster number for `fsutil volume querycluster`). These path names reach the manager, the trail and the diagnostics bundle; file content does not | `disk.send`, `source.record-wrong` (field `owners`) |
| Write record | ETW kernel session named `hcimig write tracking` (Windows 8 and later, private system logger; the Windows version decides, 6.2 and later), disk I/O events. A session left by an earlier run is stopped and started again. Windows 7 / 2008 R2: uses `NT Kernel Logger` only if no other program owns it, with the marker `%ProgramData%\hcimig\kernel-logger-started`; if another program owns it, write tracking is off for that copy, the record says so, and the next copy tries again (Windows' own tasks take this session for minutes at a time). If something else ends hcimig's session, hcimig does not stop a session of that name again (it may be the other program's by then), removes its marker, and starts a new session at the next copy, which compares everything. Buffers 64 KB, at most 32 MiB. Self-test: a 1 MiB file `%ProgramData%\hcimig\write-tracking-test.bin` is written (it must be on NTFS) and the trace must show it. The session, the marker and the test file are removed when the agent stops, and when hcimig is removed: the removal ends write tracking first, and also stops a session that an agent ended by force left running (the `NT Kernel Logger` only when the marker says hcimig started it) | `source.record-*` |
| Free space taken into use | A copy that relies on the write record also reads the areas that were free space (or a page file) at the copy before and belong to a file now, written or not: the new VM holds zeros there, and Windows hands out clusters without writing them (a file made larger ahead of its data, the storage area of a shadow copy). The agent keeps the lists of the last 8 copies in memory; nothing is written on the source for it | `source.changed-areas` |
| Shadow copy storage | The files in which Windows keeps its shadow copies (`System Volume Information\*{3808876b-c176-4e48-b7ae-04046e6cc752}`) are found on each shadow copy (directory listing and `FSCTL_GET_RETRIEVAL_POINTERS`, read-only). Windows opens these files for nobody, SYSTEM included, unless the program holds the backup privilege: the agent enables `SeBackupPrivilege` in its own process for this (nothing on the machine is changed; it ends with the process). **The store of each shadow copy (`{its id}{3808876b-…}`) is not read, like a page file: on the new VM these files exist with their size and their content is zeros.** Windows itself names them as not to be backed up (`FilesNotToBackup`), and it drops the shadow copies of a copied volume at the first start of the new VM whatever was copied (seen on three migrations of Windows Server 2022: Volsnap event 29, "the shadow copies of volume C: were aborted during detection"). **Restore points and previous versions of the source therefore do not come along; the source keeps its own, and Windows makes new ones on the new VM.** The empty store files would stay in `System Volume Information` on the new VM and take their size from the volume's free space (lab, Windows Server 2022: 35 files, 4.2 GiB of a 40 GiB volume); from the release after 76 the new VM deletes them at its first start (the row on `drop_dead_shadow_storage` in section 4, "The new VM"). The catalogue (the file named `{3808876b-…}` alone, small) is read at every copy like any file and is never used to check the write record. The same holds, on a volume made of pieces on several disks (Windows' own mirror, spanned, striped), for the boot status files `\Boot\bootstat.dat` and `<system root>\bootstat.dat`: Windows' boot programs write them to one disk only, so the halves of a mirrored system volume differ there without a write Windows saw (found on a lab Windows Server 2022, where the compare before the cutover took it for a missed write). If a store cannot be found on the shadow copy, the record of the copy says so, it is read like any file, and a difference found there makes every block be compared. Until release 74 the stores were read again at every copy (2.6 to 4 GiB a copy on the lab's Windows Server 2022) | `source.vss` (fields `files`, `fs_files_not_read`) |

The agent flag `--no-snapshot` reads the live disks without VSS ("crash-consistent at best"). The
manager never sends it; a person must start the agent with it.

**The shadow copy set and what it does on the source.** For each copy the agent acts as a VSS
requester, the way a backup program does (`IVssBackupComponents` of `vssapi.dll`; no program or driver
is installed for it):

| Step | What happens on the source | Said in the record |
|---|---|---|
| 1. With writers | Windows asks every VSS writer (SQL Server, Exchange, Active Directory, the registry, ...) to close its data for a backup, takes all volumes at the same moment, and lets the writers go on. An application sees a short hold of its writes (seconds), as with any VSS backup, and logs it as its own backups do (SQL Server: "I/O is frozen on database ...", "I/O was resumed ..."). The backup type is **copy**: no log is truncated and the base of an application's differential backups does not move. An application may still note the copy in its own history: SQL Server adds a row marked copy-only and snapshot to `msdb.dbo.backupset` for each database, and writes "Database backed up" to its log (seen on a real system, 2026-12-10); backup tools that read that history show it as a copy-only backup. On the lab's SQL Server every copy's row was type D, `is_copy_only` 1, `is_snapshot` 1, and `differential_base_lsn` and `last_log_backup_lsn` did not change: the copy is no differential base and does not break a log backup chain. **These rows and the "Database backed up" lines cannot be avoided with the writers: SQL Server writes them itself at the end of its part of the snapshot.** Only the databases SQL Server has open at that moment take part: SQL Server Express closes an idle database (auto close), which is then copied as it lies on disk, closed. No component is selected for backup, nothing is restored. The Hyper-V writer is left out, so the VMs of a Hyper-V host are not given checkpoints. **At the end of the copy the writers are told that no backup of theirs was made** (`AbortBackup`), not that one completed (`BackupComplete`, used until 2026-12-11): told it completed, Active Directory took every copy for a backup of itself (its backup time in `repadmin /showbackup` moved, DS event 1917, ESENT event 2005 "This will be a Full shadow copy", lab 2026-12-10), so a migration copy silenced the warnings about a directory without a backup (event 2089). Told "no backup", a writer does nothing it does after a completed backup of itself: no log is truncated and no backup time is noted. The freeze and the snapshot are over before that call, so the copy is the same. ESENT-based writers (Active Directory, DFS Replication) may log that their shadow copy was ended without a backup; this is expected. **After the abort the writers are asked their state once more** (`GatherWriterStatus`, at most 15 s from release 143, 30 s before, then `FreeWriterStatus`), before the set is deleted and the session released, and the record says what they answered. **The price of the abort: the writers that took part stay "[5] Waiting for completion" in `vssadmin list writers`** until the next backup session on the machine (seen on the lab with release 141: 9 of 12 writers, NTDS, DFS Replication, Registry and System among them; they went back to Stable when copies ended with `BackupComplete`). A backup monitor that flags writers not in Stable flags them. The session says a copy backup without "bootable system state" (`SetBackupState(false, false, VSS_BT_COPY, false)`; until release 141 it said bootable system state: ESENT still logged "This will be a Full shadow copy"). **ESENT event 2005 "This will be a Full shadow copy" stays with release 142 as well** (lab, every copy on the domain controller): ESENT says what kind of shadow copy of its own database it takes part in, not that a backup was made; with it no log was truncated, the backup time in `repadmin /showbackup` did not move and no DS event 1917 was logged | "one shadow copy set of N volume(s), taken at one moment with the applications' writers", with the writers that took part; at its end "The writers at the end of the copy: …" |
| 1a. A writer fails | The set is tried once more after 10 s. If writers fail again and the set itself can be made, it is kept: the writers that took part have their data closed, the failed ones are named. A writer counts as having taken part only when, after the snapshot, the same run of it that prepared is still there in a good state (waiting for the end of the backup, or stable) and reports no failure. One that is gone after the snapshot, still waiting for the freeze or the thaw, or a new run of it (its program ended and was started again during the copy) is named as failed, and what it keeps is said to be on the copy as after a power cut. **The set's own session reports a writer whose program ended as it last was** (the lab, release 141: the SQL Server writer's program ended 156 ms into the set, SQL Server logged "BACKUP failed" and never froze, and the writer was still counted). From release 142 the writers are therefore asked once more after the snapshot **in a second session of their own** (a second `IVssBackupComponents`: `InitializeForBackup`, `SetBackupState`, `GatherWriterMetadata`; no set, no snapshot; at most 15 s from release 143, 1 minute before; asked only when a writer that took part was named by its run; writers see one more "identify" request, as from `vssadmin list writers`); a run of the set that does not answer there is named as failed ("its program ended during the copy"). When that question fails or times out, the record says it could not be confirmed and the copy goes on as judged before. **A writer that failed at the first try and is not in the second set** (the lab, release 142: `sqlwriter.exe` ended during the first set, and the second set was taken without SQL Server's writer, the service not running) was named only in the debug record, and the copy said the data was closed as for a backup. From release 143 it is named failed in that copy's set: "SqlServerWriter (failed at the first try: …; this copy's set was taken without it: SQL Server's databases are as after a power cut; SQL Server recovers them at its start)". The record line is then the warning, `ctl job` and the report's row "Shadow copies of the last copy" name it, and at a final copy it is the warning `source.vss`. The debug record says how long each call of the set took (`shadow copy set: how long each call took`) | a warning that names each failed writer and the state it failed in |
| 2. Without writers | When the writers cannot be gathered or prepared twice, or the set cannot be made with them: one set of all volumes without writers. One moment for all volumes; every application's data is as after a power cut at that moment | a warning, with the reason |
| 3. Per volume | When no set can be made (a 32-bit agent on 64-bit Windows cannot be a requester, and is the one case not tried again; VSS refuses with and without writers): one shadow copy per volume, one after the other, as before. A session VSS does not open for now (seen right after services were stopped for a final copy: `0x80042301`) is tried again after 10 s and then without writers, like any other step | a warning that the volumes are from moments **seconds apart**, with the reason: data an application keeps on several volumes may not fit together |

A volume Windows does not take into a set is left out of it, named, and gets a shadow copy of its own.
After the copy the agent tells the writers that no backup of theirs was made and deletes the set.

**What the writers write into the shadow copy.** While a set with writers is made, ESENT-based writers
(Active Directory, DFS Replication, Certificate Services, the DHCP server, Exchange) finish their own
recovery inside the shadow copy, and NTFS logs it there. None of it reaches the disk, so the write
record cannot name it. Each copy read from such a set therefore reads and compares, whatever the
record says, the places on that shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, read-only) of: `$MFT`,
`$MFTMirr`, `$LogFile`, `$Bitmap`, `$Extend\$UsnJrnl:$J`, the TxF log in `$Extend\$RmMetadata\$TxfLog`;
the databases and log folders the registry names for Active Directory (`NTDS\Parameters`), Certificate
Services (`CertSvc\Configuration`) and the DHCP server (`DHCPServer\Parameters`); and the DFS
Replication databases in `System Volume Information\DFSR\database_*`. NTFS does not let `$LogFile` and
`$Bitmap` be opened by name, not on a shadow copy either ("Access is denied" at every copy on the lab,
release 141); from release 142 such a file is placed from its file record instead
(`FSCTL_GET_NTFS_FILE_RECORD` on the shadow copy device, read-only: the record's data runs say which
clusters hold it), and so are, at every such copy, the file table's own bitmap (`$MFT`'s `$BITMAP`), the
root folder's index, `$Secure`, `$UpCase`, `$Extend`, and the indexes of the folders that hold the
stores above and of `System Volume Information` (a database engine makes and removes files there in
the shadow copy). The record line of each volume says which files were placed from their records.
The next copy reads the same places again. Nothing is changed on the source for it; it costs a read of these files per copy (on a
large domain controller mostly the directory database). A file that cannot be found or opened is
named in the record; blocks there that differ are found by the compare before the cutover, which then
turns short cutovers off and says that a shadow copy with application writers changes blocks hcimig's
change record cannot see. SQL Server's writer does not write into the shadow copy. Written 2026-12-11,
not yet run on a real system.

**Files Windows deletes inside the shadow copy.** Windows' own shadow copy writer
deletes, inside every shadow copy, the files the registry lists under
`HKLM\SYSTEM\CurrentControlSet\Control\BackupRestore\FilesNotToSnapshot` (on the lab: the Windows
Update logs `%windir%\softwaredistribution\DataStore\Logs\*` /s, the Outlook offline files under each
user profile, the shadow copy stores themselves). The files are not on the copy, and with them the
change is to the indexes of the folders they were in, the file table and the bitmap, again with no
write to the disk: the lab's one missed block of release 142 lay on the index of
`\Windows\softwaredistribution\DataStore\Logs`. At each copy from a set with writers the agent reads
every value of that key (read only; `%variables%`, `$UserProfile$` as each profile, `$AllVolumes$` and a
leading `\` as every volume), and places from their file records the index of each folder named, and of
every folder under it when the line ends with `/s`. The walk stops at 50 000 folders or 30 s per
volume; that volume is then read and compared in full at every copy (its free space still not), and
the record says so. A line with a wildcard in its folder part is named and left out. The record line
of each volume gives the number of folder indexes and their size. The same copies also place the
indexes of `$Extend\$ObjId`, `$Quota`, `$Reparse` and `$Deleted` from their records. These files are
not copied: they are not on the new VM, as in any restore of a backup (the folders are).

**Where a missed block differs.** When a copy that compares everything finds a
block the record did not name, the receiver on the new VM (the same program in the boot image) reads
what the block held before it writes it, and says which 4 KiB pieces of it differed and whether the new
VM held zeros there; the agent then names what holds each of those pieces on the shadow copy
(`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, read-only, up to 64 pieces). Both go into the record line and the
manager's `source.record-missed` line ("Where exactly: …"). A receiver or an agent from before release
143 does not do it; then the files of each such block are named as before.

**The space outside every volume, a volume read live (FAT32 and others without a shadow copy) and the
EFI system partition** are read in full at the first copy and where the partitions
changed, and then where the record of writes names a write; a block that differs there without a
recorded write is sent and is never counted against the record (it was written after the shadow copy's
moment, or holds what a running machine leaves). Until release 142 they were read and compared in full
at every copy. The record says how much of them each copy read by the record. A final copy that
was read from less than a set with every writer is a warning on the job (`source.vss`), and the
migration report has the line "Shadow copies of the last copy".

Two things are kept on the source for this, both in `%ProgramData%\hcimig\`: `shadows.txt` (above) and
`shadowset-try.txt`, one line with the build and a count. The agent writes it before it calls VSS and
removes it after; when the program ended in the middle of those calls twice in a row with the same
build, no set is tried on this machine until hcimig is updated (the copy then uses step 3 and says so;
deleting the file allows a new try). Both files go with hcimig at removal. A file of either name that hcimig did not make (one an earlier build left after a run by hand as an administrator on a client edition of Windows, which gives such a file the administrator's own account as owner) is deleted when the folder is set right (2.1): the try count starts again, and a shadow copy such a record named is not deleted by hcimig (`vssadmin list shadows` shows it).

To turn the set off: per machine the job setting `shadow_set=off` (`hcimig ctl create --set
shadow_set=off`, or `{"shadow_set": false}` in the machine's settings), per source the agent flag
`--no-shadow-set`. The copy then makes a shadow copy per volume as in step 3.

The time limits of the calls are first values, not measured on large systems: 10 minutes to gather the
writers, 15 to prepare, 15 to make the set; 15 seconds to ask them again after the snapshot and 15
seconds to ask their state at the end (from release 143; 1 minute and 30 seconds before: with release
142 the shadow copy step took 23 to 39 s on the lab, 14 to 17 s before).

**Nothing pauses writes on a Windows source.** A shadow copy is a picture of one moment; the machine
keeps running and what it writes after that moment is not on the new VM. The job setting "pause writes
for the final copy" (`freeze`) does nothing for a Windows agent and is never set for one: a request
for it (the command line and a batch send it by default) is not kept, and the record says so
(`job.option`). The same holds for Hyper-V, Nutanix and SCP sources and for a machine started from the
hcimig image. What a person can have instead is in section 2.5.

### 2.4 Self-update

As on Linux, with one difference: Windows cannot replace a running program, so the old one is renamed
to `%ProgramFiles%\hcimig\hcimig.exe.old` and the new one put in its place. The agent exits with code 4
and a detached `cmd /c ping -n 6 127.0.0.1 >nul & schtasks /Run /TN hcimig-agent` starts the task again.

`hcimig.exe.old` stays until the next self-update replaces it or hcimig is removed: the removal deletes
it with the program (and the removal task of section 2.6 deletes it when it could not be deleted then).

### 2.5 Cutover

| Choice | What the agent does | Stays? | Undo |
|---|---|---|---|
| `keep` (default) | nothing | | |
| `disconnect` | the agent tells the manager "off the network in 10 s", then runs PowerShell itself, before it exits: `Get-NetAdapter -Physical \| Disable-NetAdapter`; on Windows without that command (7 / 2008 R2), `Win32_NetworkAdapter.Disable()`. It then looks (for up to 5 s) whether a physical card is still enabled; if one is, it tells the manager, which does not start the new VM (or says in capitals that both are on the network, when the new VM was already started). No address or setting is changed | Yes, across a restart | `Enable-NetAdapter`, or `ncpa.cpl`, at the machine's own console |
| `shutdown` | `shutdown /s /t 10 /c "hcimig: migrated to Sangfor HCI"` | Yes | start the machine |

**Services to stop before the final copy** (job setting `stop_services`; empty by default; the cutover
dialog asks for it, for a Windows machine with the agent only). A person names the services that hold
the data, by the name `sc query` shows after SERVICE_NAME (`MSSQLSERVER`, `MSSQL$PAYROLL`, `W3SVC`).
Nothing is ever stopped because hcimig found it: only names a person gave. When the setting is saved,
the agent is asked whether the machine has services of these names and answers in the record
(`source.services`); nothing is changed by that.

| When | What the agent does on the source | Step |
|---|---|---|
| The final copy is ordered | For each named service, in the order given: the running services that depend on it are stopped, then the service itself (PowerShell, `ServiceController.Stop()`, the same as the Services window). A service that is not running is left alone and is not started later. After each stop the name is written to `%ProgramData%\hcimig\stopped-services.json` (0600), so it is known after a restart of the agent or of the machine. All of them together have 15 minutes (a first value). A stop of the copy asked meanwhile ends it before the next service, and what was stopped is started again. Then the shadow copy set is taken and the final copy reads it | `source.services` |
| A service cannot be stopped, or no service has that name | **The final copy is not made.** What was stopped is started again, last stopped first, and the job fails with the service's name. Nothing was switched | `source.services` (failed) |
| The cutover does not happen (the final copy fails, a person stops it, the adaptation or the switch fails, a held-back new VM is given up) | The manager tells the agent to start the services again, by the rule it uses to start a source it shut down (`power.source-on`): not while a try of the final copy is pending, not while a person still decides about a held-back new VM. The agent starts what its own record names, last stopped first, and removes the record. A service that does not start stays in the record and is named with the command. An ordinary copy ordered for the same machine does the same, should the manager's order have been lost. With the agent not reporting, the job warns "SERVICES MAY STILL BE STOPPED ON THE SOURCE" with the commands, and sends the order when it reports again | `source.services` |
| The cutover is done | **The services stay stopped on the old machine**, so that nothing is written to them there. The new VM starts them by itself, as Windows is set to start them: neither the agent nor the adaptation changes a service's start type. The machine's page says that first and names the old machine in a quiet line after it, with `net start "<name>"` for going back only; the migration report lists them in the changes on the source, not as a thing to do. Not said at all once hcimig shut the source down (they start with it, should it be started again). The record file goes with hcimig at removal | `source.services` |

An agent older than this setting does not know the order and stops nothing: the job then warns "THE
CHOSEN SERVICES WERE NOT STOPPED, as far as hcimig knows" when its final copy ends.

The agent never starts these services by itself because time has passed or because it lost the manager:
during a cutover the new VM is taking over, and a service started again on the old machine would take
writes the new VM never sees. If the manager is lost for good in the middle of a cutover, start them by
hand: the record file names them.

### 2.6 After the job

As on Linux (`cleanup.agent`): the task is deleted (`schtasks /Delete /TN hcimig-agent /F`), the node
file, the spool files, the program and the empty `hcimig` folders are removed. A running program
cannot delete itself: a one-time scheduled task `hcimig-remove` (system account, script
`%ProgramData%\hcimig\hcimig-remove.ps1`, registered from `%ProgramData%\hcimig\hcimig-remove.xml`, which
is deleted once registered; both made new in the state folder, owner Administrators) deletes it, and after it
the program's own folder (`C:\Program Files\hcimig`) when nothing else is in it. The task runs at once (it tries for two minutes)
and again at every start of Windows until the file is gone, so a source that is shut down at cutover is
finished at its next start; then the task deletes itself and its script, and then `%ProgramData%\hcimig`
when it is empty (the agent's lock file `agent.lock` is in it until the agent has ended, so the removal
itself does not report that folder as kept). If hcimig has been installed
again by then, the task leaves the program alone and only removes itself; the installer also deletes a
task an earlier removal left, its script, and the script `%SystemRoot%\Temp\hcimig-remove.ps1` that
builds before this one used. Where the task cannot be made (a program run by hand without
Administrator), a PowerShell helper waits for the process to end (at most 300 s) and deletes the file
(10 tries, 2 s apart); if that cannot start either, the file and then its folder are marked for deletion
at the next restart (`MoveFileEx` delay-until-reboot). The helper and the restart mark also delete
`%ProgramData%\hcimig` when it is empty. The result says `after-exit` or `at-restart` in
those cases. Check: `schtasks /Query /TN hcimig-remove` (not there once it has finished).

### 2.7 Manual removal

In an Administrator PowerShell:

```
& 'C:\Program Files\hcimig\hcimig.exe' agent --uninstall
```

### 2.8 Looking before a copy (`--try-open`)

`hcimig.exe agent --try-open`, run by a person as Administrator, does what a copy does to open this
machine and nothing more: one shadow copy per volume (the same call as in 2.3), the questions about
where each volume lies on its disks, and the comparison of each piece of a volume of several pieces
with its shadow copy. It prints every line a copy would log, and for each compared place where it was
read on the disk and in the shadow copy and how the data begin (16 bytes, on the terminal only: these
lines never go to the manager or to a log file). Then the shadow copies are removed. Nothing is
installed, no write tracking is started, nothing is sent, no manager is contacted. On Linux the same
switch opens and closes the disks; with `--freeze` it would freeze and thaw the file systems, so leave
that out.

---

## 3. Agentless sources

### 3.1 VMware (vCenter or ESXi)

The reader signs in to vSphere with the account given to the connection (from the environment, or
from standard input with `--vsphere-cred-stdin`) and signs out at the end of each session (`Logout`).

| Change | When | Stays? | How to see / undo |
|---|---|---|---|
| Snapshot `hcimig-m<8 hex manager id>-<UTC time>` (no memory). Its description says it is temporary and safe to delete when hcimig is not running | each copy of a powered-on VM | No: removed at the end of the pass; retried; if removal fails the record says "SNAPSHOT ... WAS NOT REMOVED, delete it in vSphere by hand" | step `source.snapshot`, `source.snapshot-remove` |
| Quiesced snapshot | final copy with "Hold writes" on | No | falls back to crash-consistent if VMware Tools do not run or quiescing fails. hcimig asks vSphere only for `quiesce=true` (`CreateSnapshot_Task`, no memory); the type of backup that VMware Tools' VSS requester makes inside a Windows guest is VMware Tools' own (hcimig sets none; vSphere 6.5 and later have a call that takes a backup type, `CreateSnapshotEx_Task`, which hcimig does not use). **Untested:** what a quiesced snapshot changes in a Windows guest's applications; expect what a Hyper-V checkpoint with the guest's help does (3.2): Active Directory notes a backup (event 1917), SQL Server notes a backup in its history; whether logs are truncated depends on VMware Tools' backup type |
| Leftover snapshots | next copy | | hcimig's own are removed; another manager's stop the copy; a snapshot not made by hcimig stops the copy (consolidate it first) |
| Free space of the datastores the snapshot grows on (those of the VM's disks and of its snapshot directory): `summary.capacity`, `summary.freeSpace` and `info.timestamp` read in one call; `RefreshDatastore` on such a datastore when its numbers have not moved since hcimig's last look (vCenter renews them only about every half hour by itself). `RefreshDatastore` makes the host report the datastore's size again: nothing on the datastore changes, and an account that may not ask for it is served with vCenter's own numbers | before each snapshot of a powered-on VM; then about every 2 minutes while the snapshot is held (30 s to 10 min: more often near the floor, less often when vCenter answers slowly) | No | step `source.space`; one line per pass when there was room all along. Under the floor (Settings: 5 % of the datastore, at least 10 GiB, by default) **no snapshot is taken**; while one is held, or when the fall measured says the floor is reached before the copy ends, **the copy is ended and its snapshot removed** (the ordinary removal, consolidation included). The copy waits and is tried again by itself (15 min, 30 min, 1 h, 2 h, 4 h, 8 h); a final copy is not tried again and a source taken off the network for it is put back. **Tested on fakes only, not yet run against a real vSphere** |
| CBT: `ReconfigVM_Task changeTrackingEnabled=true` | first copy, unless Settings "Let VMware record which disk areas change" is off | **Yes. No code switches it off** | VM advanced settings; switch it off in vSphere |
| CBT reset: `ReconfigVM_Task changeTrackingEnabled=false`, a snapshot taken and removed (`hcimig-...tracking-<UTC time>`), `changeTrackingEnabled=true`; the VM keeps running | only when a person orders **Reset change tracking**, for a VM whose tracking does not answer | On, as before. The record starts anew: the next backup that uses CBT reads the whole disks once. If it could not be switched on again the record says so, and the next copy tries again unless switched off in Settings | step `source.tracking-reset`. **Tested on fakes only, not yet run against a real vSphere** |
| Disk read over NFC (port 902 of the ESXi host): ESXi 7 and later refuse a running VM's disk files over HTTPS (HTTP 500), so the base disk the snapshot froze is opened **read-only** through the host's NFC service with a one-time ticket (`NfcGetVmFiles`) and read by offset, the stream encrypted and pinned to the host's certificate | each copy of a running VM whose disk the HTTPS file access refuses | No: nothing is written; the session ends before the snapshot is removed | log line "disk ... is read over NFC"; an NFC session in the host's log |
| Snapshot to create CBT files on a powered-off VM | first copy with CBT and "skip unused areas" | No | created and removed at once |
| `disconnect` | cutover, if chosen: **before the final copy**, so that nothing reaches the VM over the network that the copy would miss. After the cutover instead with the job setting `shutdown_order=after`, and when taking it off the network before the copy did not work | Yes, once the cutover has happened. If it does not happen, hcimig puts each card back as it was (its two settings, by device key; step `power.source-on`, `how=reconnect`); the manager keeps the list of cards for that | "Connected" and "Connect at power on" off on every card; port group and MAC unchanged. Undo: tick both again. **Tested on fakes only, not yet run against a real vSphere** |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed; the final copy then reads the disks of the powered-off VM, without a snapshot. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`PowerOnVM_Task`, step `power.source-on`); while an automatic try of the final copy is pending it stays off | `ShutdownGuest`, then `PowerOff` if the guest is still running after 10 minutes. Undo: power on. **The order "before the final copy" and the start after a cutover that did not happen are tested on fakes only, not yet run against a real vSphere** |
| Collector VM | only when an operator deploys one | Yes, until **Remove** | no disk, one e1000 card, ISO `hcimig/hcimig-collector.iso` on a datastore, annotation "hcimig collector: created by hcimig, safe to delete when no migration is running". While it runs, the collector keeps its node id and secret in memory, in `/run/hcimig/collector-node.json` (root only, 0600): a restart of its program proves itself with them, and the file is gone when the VM restarts (the Nutanix and SCP collectors start from the same image and do the same). **Remove** deletes it only if the annotation is there (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); the ISO stays if vSphere cannot be reached |

A powered-off VM is read without a snapshot. Disks are read as files through the datastore's HTTP
interface.

**What the manager reads when it lists a connection's VMs (nothing is changed).** With each VM's name,
host and cards it reads, in the same request, the VM's notes (`config.annotation`, the first 2,000
characters kept), its two ids (`config.instanceUuid`, `config.uuid`) and its custom attribute values;
the vCenter's own id (`about.instanceUuid`) and the names of the custom attributes are one more read.
On a vCenter it then reads the VMs' tags through vCenter's tagging interface (the vSphere Automation
API): it signs in there with the connection's account (`POST /api/session`, or
`/rest/com/vmware/cis/session` on older versions), asks which tags are attached to the VMs and the
name and category of each tag in use, and signs out (`DELETE` of that session). vCenter's own events
show one more session of that account per listing. A direct ESXi host is not asked. If the interface
is not there or the account may not read tags, the listing says in one line that tags were not read
and goes on. Nothing on vSphere is created, edited or deleted by this. The tagging calls are written
from VMware's reference and **were not run against a real vCenter**. What was read is kept on the
manager with the VM's place (cluster, host, folder) and goes into the hand-off record of the migration
report (docs/operations.md, section 8.10).

### 3.2 Hyper-V

Tested on one real host on the lab (Windows Server 2022): Linux guests of generation 1 and 2 and
running Windows Server 2022 guests of generation 1 and 2 migrated whole. Not run: a failover cluster or shared storage, another host version (the check on the
host says "not tested with this Windows version" there).

| Change | When | Stays? | Notes |
|---|---|---|---|
| Priority of the readers on the host | every copy | no | Since 2026-12-21 the reader processes on the Hyper-V host run at below-normal CPU priority and low disk priority, so the host's VMs come first; a final (cutover) copy at normal priority |
| Host agent `hcimig hyperv-host` (a service; run on the lab on one host, Windows Server 2022: install, restart of the host, a killed service, removal, self-update) | the console's command, run by a person on the host in PowerShell as Administrator | until it is removed | Program `%ProgramFiles%\hcimig\hcimig.exe` (the same place as the agent's). Identity file `%ProgramData%\hcimig\hyperv-host.json`: the host's own id and secret, readable by SYSTEM and Administrators only; the join code is never written. Startup task `hcimig-hyperv-host`: runs `hcimig.exe hyperv-host --manager URL --foreground --node-file ...` as SYSTEM at the start of Windows and every minute, one instance at a time (the same triggers and settings as the agent's task), registered from `%ProgramData%\hcimig\hcimig-hyperv-host.xml` (made new, deleted afterwards). While the service runs it holds the lock file `%ProgramData%\hcimig\hyperv-host.lock` (deleted by Windows when it ends; a named lock `Global\hcimig-hyperv-host-service` of an earlier build counts only while SYSTEM or Administrators own it). The folder is kept as the agent's (2.1). A request file `hyperv-host.request` in the same folder for a few seconds when a new install or `--uninstall` asks the service to stop; one that hcimig did not make is deleted unread. It starts reader processes. Logs: its own log spool and its readers' in the system account's cache folder (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`). With `--foreground`, or in a shell that is not elevated, it runs only while its window is open, installs none of this, and its readers' log spools are in the user's cache folder |
| Checkpoint `hcimig-<job>-<UTC time>` (`Checkpoint-VM`), or a recovery checkpoint when RCT is usable (configuration version 8 or later) | each copy | No: `Remove-VMSnapshot` at the end; leftovers of the same job at the next copy; other jobs' checkpoints are only noted | If checkpoints are disabled on the VM, the copy is refused. A recovery checkpoint is asked for with the guest's help first (application-consistent). When Hyper-V refuses that (a guest without Hyper-V's backup service: a Linux without `hyperv-daemons`, a guest that is still starting; error 32770), it is taken without the guest (crash-consistent: the disks as after a power loss) and the record says so with Hyper-V's reason. After each copy Hyper-V merges the checkpoint's differencing file (`.avhdx`) back into the disk by itself. If that merge fails (Hyper-V's event 19100 in its VMMS Admin log, which the host agent only reads), the VM keeps running on the differencing file with nothing lost; the record says so in Hyper-V's words (step `source.snapshot-remove`) and the copy goes on. Hyper-V merges at its next checkpoint operation or when the VM is shut down; the next copy's checkpoint is that operation, and when Hyper-V changes the chain of disk files while that checkpoint is taken, the host agent reads the list again (it does not fail the copy) and asks Hyper-V's log only about its own operation; if the file is still there after the migration, merge it in Hyper-V Manager (Edit Disk, Merge) with the VM off. **A disk taken out of the VM while hcimig's checkpoint holds it**: Hyper-V does not merge that disk's differencing file (`.avhdx`) back, and it stays on the host; the record names it ("left on the host: <path>; it belongs to a disk no longer attached"). Hyper-V may instead merge it at the moment the disk is taken out: hcimig looks for the file before it names it, and when it is not there the record says "merged by Hyper-V when the disk was taken out". hcimig does not delete a file of a disk it no longer sees attached: delete it when you are sure (it holds what was written to that disk after the checkpoint). The other disks are merged as usual, and the copy no longer waits for the one that left. **What a checkpoint taken with the guest's help changes inside a Windows guest:** the guest's backup service (the integration service "Backup (volume shadow copy)") makes it a backup with the applications' VSS writers. Active Directory notes a backup at every copy (Directory Service event 1917, `dSASignature` set; `repadmin /showbackup` shows the time of the last copy), so its warning about a directory without a backup (event 2089) stays silent while copies run: keep your own backups of a domain controller going. SQL Server logs the freeze and the thaw (3197/3198) and "Database backed up" (18264), and adds a row per database to `msdb.dbo.backupset`; on the lab these rows were `is_copy_only` 1, and `differential_base_lsn` and `last_log_backup_lsn` did not move: no log was truncated. Exchange: not tested. The guest is asked for a backup of the type copy (`GuestBackupType` 2 of the checkpoint settings; Hyper-V of Windows Server 2016 and later has it; the lab host took it). If the host refuses that, the checkpoint is taken again without it, with the guest's help, and the record says so; a host without the setting is not asked. What the type copy does, as run on the lab: SQL Server records each copy as copy-only (no log truncated, no differential base moved); Active Directory records a backup all the same (event 1917, `repadmin /showbackup` shows the copy's time), so on this route every migration copy resets its warning about a directory without a backup. hcimig does not avoid that; keep your own backups of a domain controller going (with the Windows agent too, a copy-type backup reported complete moved it, section 2.3). Hyper-V has no call for a checkpoint with the guest's help that the guest does not count as a backup; only a checkpoint without the guest (crash-consistent) avoids it, and hcimig does not choose that by itself. The record line of each copy says which backup type was asked, and that Active Directory records a backup all the same. That line follows the guest's system as its disks show it (NTFS: the Windows text; ext, XFS, Btrfs, LVM: "the guest's backup daemon (hv_vss_daemon) froze its file systems for the checkpoint", nothing of a backup; neither or both: one neutral clause), read from the first sectors of each partition: Hyper-V does not report the guest's system reliably. A standard or production checkpoint (`Checkpoint-VM`, configuration version below 8) has no such setting |
| RCT reference points | each copy | at most 2 per job of good copies, and one more while a copy that was paused or stopped part way waits for the next one (marked unfinished in the record), recorded in `<cache folder>\hcimig\hyperv-refpoints` of the account the host agent runs as (the system account for the service) | removed after the job's cutover (the manager tells the host agent, step `source.refpoint-remove`), and when the job is detached or the host agent is removed. Only those hcimig made for that job; another product's reference points are never touched. Points that could not be removed are listed there. A copy that copied nothing (refused, stopped, failed) keeps no reference point: its checkpoint is removed and the last good copy's point stays the one the next copy reads from. A copy paused by the manager or stopped by a person after it had compared whole blocks keeps its checkpoint as that one more reference point, so that the next copy of the same reader goes on from what it compared instead of comparing from the first block. It never counts as a good copy: no copy that reads only what was written goes by it, it never pushes out the two good ones, a newer pause replaces it, and the next good copy removes it; the job's cutover, a detach of the reader and the removal of the host agent remove it with the others. The host check lists it as the point of a copy paused or stopped part way, with how far that copy compared. Before a copy goes by a reference point (the last good copy's, or the one of a copy that stopped), Hyper-V is asked whether the VM still has it; when it does not (removed outside hcimig), or the question fails, the copy compares the disks whole, says why, and a point that is gone leaves the record. Reference points left over: a reference point keeps the name of the checkpoint it was made from, `hcimig-<job>-<UTC time>`; one with that name that the record does not hold (an earlier build, a record lost) is listed by the host check as left over from an earlier copy or job, and removed with its job at the cutover and at a detach of the reader, all of them when hcimig is removed from the host, and on request with `hcimig ctl check <connection> --remove-left-over` (step `source.refpoint-remove`, one line per point). A reference point without that name is never removed. A pass that is turning its checkpoint into a reference point leaves a small file `<vm>__<job>.making` beside the record until the point is on record (one older than a day is ignored and removed), so that the clean-up does not take that point. A copy that failed keeps none. Run on the real host: a point removed by hand made the next copy compare whole and say why; the host check listed 11 left-over points on three VMs and `--remove-left-over` removed them, leaving another product's point and the live jobs' points in place; a paused copy went on from its point. |
| Free space of the volumes the checkpoint's `.avhdx` files grow on (the folder of each disk file): asked from Windows on the host (`GetDiskFreeSpaceExW`, `GetVolumePathNameW`), a read | before each checkpoint of a running VM; then about every 2 minutes while it is held | No | step `source.space`. The same floor and the same consequences as for a VMware datastore (3.1): no checkpoint under the floor; a copy that holds one is ended and its checkpoint removed. A VM that is off is not concerned. Run on the lab host with the floor raised in Settings (the copy refused before any checkpoint, the looks during a copy); not yet with a volume really filled, cluster shared volumes or SMB shares |
| `disconnect` | cutover, if chosen: **before the final copy**. After the cutover instead with the job setting `shutdown_order=after`, and when it did not work before the copy | Yes, once the cutover has happened. If it does not happen, hcimig connects each adapter to its switch again (found by the adapter's id; `Connect-VMNetworkAdapter`, then `Disconnect-VMNetworkAdapter` and `Connect-VMNetworkAdapter` once more, see the lab note) and removes its line from the Notes (step `power.source-on`, `how=reconnect`) | the old switch and VLAN of each adapter are written to the VM's Notes (`Set-VM -Notes`) and the job's record, then `Disconnect-VMNetworkAdapter`. Undo: connect each adapter to the switch named there; **if the guest still shows the adapter as disconnected, disconnect and connect it once more.** Lab, a Windows Server 2022 host and guest: the adapter left its switch about a second after the order, the guest's own log shows its link down from that second, and the new VM's copy of that log ends with those lines, so the final copy's checkpoint was taken after it. Found there: **after a checkpoint taken while the adapter is off its switch, a connect does not always reach the guest** (the host says connected, the guest's link stays down: 6 of 10 tries, by hand as well as through hcimig; Hyper-V's logs show no difference); a second disconnect and connect brought the link up every time (6 of 6). hcimig's put-back therefore always makes that second round (3 of 3 on the lab); the host cannot see the guest's link, so the record tells you to look inside the guest |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed; the final copy then takes its checkpoint of the VM that is off and reads only what Hyper-V reports as written. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`Start-VM`, step `power.source-on`); while an automatic try of the final copy is pending it stays off | `Stop-VM -Force` (the guest's own shutdown through integration services). Undo: start the VM. Lab, a Windows Server 2022 guest: in the other order the source ran 63 s past the final copy's checkpoint and three rounds of a test writer were on the old VM only |
| Removal | **Remove** on the host, or `hyperv-host --uninstall` on it | | `cleanup.host-agent`: stops the readers (each removes the checkpoint of the copy it was making; waits up to 45 min; refuses if one still runs), then deletes the task `hcimig-hyperv-host` and `hyperv-host.json`, removes the program and the spools, removes the `hcimig` folders that are then empty, and drops the reference points. By hand, when the manager is gone: `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` in PowerShell as Administrator. A running service is asked to do that same removal and the command waits for it; what is left afterwards, or everything when no service runs, the command removes, and it drops the reference points in the system account's record and in its own. Each reader puts a file `reader-of-host` (the host's name) into its log spool, and the removal, by the service or by hand, takes every spool in that folder that carries it: also those of readers the running service never saw (a migration finished before the service last started, an earlier installation for another manager). A spool without the file (a reader of an older version, or an hcimig agent installed on the same machine) is kept, and so is the folder then. When hcimig is removed from a host while migrations that are not finished read their VM through it, the manager writes that into each of them, and gives them their reader back when the service is installed on that host again (same host name). A VM whose reader does not report in while its host agent (or a vSphere/Nutanix/SCP collector) does gets its reader started there again when a migration is set up for it, a copy of it is asked for, or a batch finds it already added (`collector.attach`, record step `source.reader`); nothing is started in the guest. A reader ended by force leaves the checkpoint of its running copy: the next copy of the same job removes it, otherwise delete it in Hyper-V Manager |
| Self-update of the host service (run on the lab host: two updates in a row, the readers back by themselves, nobody at the host) | asked by the manager when the service reports an older release, says it can (`self-update`), automatic updates are on (`no_collector_auto_update` off) and nothing needs the host (no copy or cutover through its readers, none about to start or planned within 30 min, no lost copy that may still run, no held cutover whose source it would bring back) | the new program stays; `hcimig.exe.old` until the next update or the removal | `hyperv-host.update`: downloads `/dl/auto?os=windows&...&ver=<Windows version>` into `%ProgramFiles%\hcimig\hcimig.exe.new`, checks it against the `X-Hcimig-Sha256` header and runs it once (`version`); asks the manager again (`update-ready`; put off when something started meanwhile, the download deleted); then stops its readers as a service stop does (each removes its checkpoint), renames `hcimig.exe` to `hcimig.exe.old` and the new one into place, exits with code 4, and a detached `cmd /c ping -n 6 127.0.0.1 >nul & schtasks /Run /TN hcimig-hyperv-host` starts the task again; the readers are sent again by the manager (`hyperv-host.updated`). A failure (`hyperv-host.update-failed`) deletes the download, puts the old program back if it was renamed, lets the readers start again and keeps the old service. Undo: run the console's install command of the older release on the host |

### 3.3 Nutanix AHV

| Change | When | Stays? | Notes |
|---|---|---|---|
| Snapshot, named `hcimig-<vm>-m<owner>-<time>` | each copy, also of a powered-off VM | No: deleted at the end of the pass | step `source.snapshot` |
| Temporary volume group of the snapshot's disks, same name, description naming the VM's uuid; opened for one iSCSI initiator `iqn.2026-12.org.hcimig:<vm>-<time>` and read over iSCSI (read-only commands only) from the cluster's Data Services IP, port 3260, which hands the login to a controller VM on port 3205 | each copy, when the cluster has a Data Services IP and port 3260 answers | No: logged out, closed for that initiator and deleted at the end of the pass, also right away when the copy falls back to images | step `source.volume-group`; a volume group attached to any initiator that is not hcimig's is never touched |
| One temporary image per disk, same name plus the disk | each copy where iSCSI cannot be used (the machine's notes say why) | No: deleted at the end of the pass | step `source.image` |
| Kept snapshots | none outside the protection-domain route below: Prism Element reports changed regions only between protection-domain snapshots | – | snapshots kept by an older version are removed by the next copy; delete by name `hcimig-` in Prism |
| Protection domain `hcimig-<vm>-m<owner>-pd` (**by default**: the machine's setting "Track changes with a protection domain" is Automatic unless changed, also for a job set up before this setting existed; job param `nutanix_pd` = `auto`, `existing` or `off`) | made by the first copy (`POST v2.0/protection_domains`), the VM added to it (`protect_vms`). Only for a VM that is in no protection domain | **Yes** while the migration runs. Removed when the job is done or deleted (the manager, two minutes after the reader stops), or by the next copy after the setting is switched to Off: its snapshots deleted, the VM taken out of it (`unprotect_vms`), the domain deleted and checked gone | Prism > Data Protection > Protection Domains. Only a domain with this name that holds no other VM is ever changed or deleted; a domain of another manager's name holding the VM stops the copy (take the machine over). **To switch it off**: the machine's settings, "Track changes with a protection domain" = Off (every copy then compares the whole disk). By hand: delete the domain's snapshots, remove the VM, delete the domain |
| Out-of-band snapshot of that domain (crash-consistent, local only: no remote site, `snapshot_retention_time_secs` 7 days) | each copy on this route, in place of the plain snapshot; its disk files are cloned into the temporary volume group above (no image fallback on this route) | The one of the last copy stays until the next copy has asked Prism which regions changed since; at most two of earlier copies; the final copy keeps only the one it compared with. All go with the domain; each expires by itself after 7 days | step `source.snapshot` (`pd_snapshot`). When anything on this route fails at the start of a copy (a call refused, the snapshot not appearing in time, the volume group refused), that copy removes its own snapshot and reads a plain snapshot instead (whole-disk compare); the machine's notes and the log say why |
| A VM that is already in a protection domain hcimig did not make | Automatic: nothing is added to that domain, every copy reads a plain snapshot and compares the whole disk; the machine's note names the domain and the setting "Also use the VM's existing protection domain" | – | the domain is never changed |
| hcimig's snapshots in the VM's existing protection domain (only with "Also use the VM's existing protection domain", job param `nutanix_pd=existing`; **untested on a real cluster**) | each copy: an out-of-band snapshot of **that** domain (crash-consistent, local only, 7 days), read like the one above. It covers every VM of the domain; the machine's note says "the VM's existing protection domain <name>: hcimig adds snapshots there (they cover all N VMs of it, stay local, are deleted by hcimig or expire after 7 days)" | The ones the next copies compare with (at most two). hcimig deletes only snapshot ids it took itself (known to its reader, or named by its change token); any it no longer knows (a reader restarted, the job's end) expire after 7 days | No VM is protected or unprotected, no schedule changed, the domain never deleted; the domain's own snapshots are never touched. Not used (plain snapshot, whole-disk compare, the note says why) when the domain is a Metro Availability one, replicates synchronously, or is not active |
| Changed regions and allocated regions | each copy on the protection-domain route | – | read-only: `POST v3/data/changed_regions` between this copy's snapshot file and the kept one's; on a copy with nothing to compare with (also the first copy of a job set up before this route existed), against no reference, so never-written areas are not read (a sample of them is read and checked) |
| `shutdown` | cutover, if chosen | Yes | ACPI shutdown, then power off |
| `disconnect` | | | **refused**: "disconnect its cards in Prism, or choose to shut it down" |
| Collector VM (untested on a real cluster) | only when an operator deploys one | Yes, until **Remove** | ISO image `hcimig-collector-xxxx` (annotation names hcimig) uploaded into the chosen storage container; VM of the same name, 2 vCPU, 4 GB, no disk, one CD-ROM (ide.0) cloned from that image, one NIC on the chosen AHV network, description "hcimig collector: created by hcimig, safe to delete when no migration is running". An update makes a new image `hcimig-collector-xxxx-<hash>`, recreates the VM from it and deletes the old image. **Remove** powers the VM off and deletes it only if the description is there, then deletes the image (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); a deployment that fails deletes its image again; the image stays if Prism cannot be reached |

The reader signs in to Prism with the connection's account; a collector on the cluster gets the same
account from the manager (in memory, on the reader's standard input).

### 3.4 HCI as source (run on HCI 6.12 only)

Only for a powered-off VM. The manager:

1. uploads the boot image to the VM's datastore if it is missing (it is **not** deleted later);
2. records each change with the original value before making it;
3. sets the VM's CD drive to the image and its boot order to CD first (`dc`), and powers it on
   (step `hci-source.start`). A VM with less than 1536 MB of memory is given 2048 MB in the same
   change: the image runs from memory and does not start with less than about 1.2 GB, and the VMs of
   old systems often have less.

The image runs as a SOURCE: it switches every disk to read-only in the kernel (`blockdev --setro`) and
mounts file systems read-only without journal replay to read the host name.

When the job is done or deleted, or the source removed (`hci-source.restore`): the VM is powered off
(only if hcimig powered it on), and the CD drive, the boot order and, if it was changed, the memory
are put back. Other differences are
reported (`hci-source.settings`). Each change shows `restored` or `failed` on the job.

### 3.4a Sangfor SCP as source: a running VM (run on SCP 6.12.0 only)

For a VM on SCP, or on an HCI cluster that SCP manages, SCP and HCI **6.11.3 or newer**. Nothing is
installed in the guest and the VM is not stopped. hcimig uses the interface the platform offers to
backup software. When an SCP connection is added or checked, hcimig asks SCP one read-only question
about one VM ("can this be read from outside?", check `live-read`); an older SCP answers no, and its
VMs are then not offered as sources.

| Change | When | Stays? | How to see / undo |
|---|---|---|---|
| Changed-block tracking (CBT) switched on for the VM (`PUT .../cbt/status`, action `enable`; no restart) | first copy, when it is off and Settings "Let the platform record which disk areas change" is on | **Yes. No code switches it off or resets it.** Tracking that was already on is used as it is | the VM's CBT state in SCP. Undo: switch it off in SCP when nothing else uses it |
| Snapshot `hcimig-m<8 hex manager id>-<UTC time>` | each copy | No: removed at the end of the pass (retried for a minute). If that fails the record says so and the next copy removes it | step `source.snapshot`, `source.snapshot-remove`; SCP's snapshot list |
| Backup lock: the VM shows as "Backing up"; while it holds, SCP refuses some operations on the VM (for example deleting its snapshots) | each copy, from the snapshot to the end of the pass | No: ended at the end of the pass. It is set for 5 minutes and extended while reading, so it ends by itself within 5 minutes after a reader that died | SCP's VM list and operation log |
| One read-only disk port per disk on a cluster node (NBD; TLS with the cluster's own authority when the platform offers it). The reader connects to the node's address on the port SCP names | each copy | No: closed at the end of the pass | SCP's operation log ("Create disk resources") |
| Leftover snapshots | next copy | | hcimig's own (this manager's id, name of a pass) are removed; another manager's stop the copy; snapshots not made by hcimig are never touched |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen, hcimig starts the VM again through SCP (step `power.source-on`) | the guest is asked to shut down through SCP. Undo: power on. Lab, SCP 6.12 over HCI 6.12, a Rocky Linux 9 guest: off 17 to 22 s after the order; SCP's snapshot of the VM that is off took about a minute and its change tracking still answered (2 MiB in 27 areas: the final copy read 21 blocks and its check sample); a cutover stopped on purpose started the VM again, 1 min 48 s after it had gone off (SCP's snapshot cannot be interrupted and is removed first) |
| `disconnect` | cutover, if chosen: **before the final copy**. After the cutover instead with the job setting `shutdown_order=after`, and when it did not work before the copy | Yes, once the cutover has happened. If it does not happen, hcimig ticks "Connect" again on the cards it had switched off (by their ids; step `power.source-on`, `how=reconnect`) | an edit of the VM through SCP (`PUT /janus/20210725/servers/{id}`): every card is sent back as SCP returned it (network, MAC address, model, address) with only "Connect" off, and the VM is read back. Undo: tick "Connect" on each card. Lab, a running Rocky Linux 9 guest: the card's link went down inside the guest 9 to 11 s after the order and came up again 9 s after a cutover stopped on purpose; a real cutover left the VM running, off the network and still on its switch. **The edit changed more than the cards:** on that VM, which had been made on the HCI side, HCI's settings of its disk gained `aio=native` (SCP writes it with any edit of such a VM; when it takes effect, and what the mode was before, is not known). The two CD images loaded in it stayed loaded. The step's record quotes SCP's own list of what the edit changed |
| Collector VM (untested on a real SCP) | only when an operator deploys one (optional: for a platform at another site or behind a slow link) | Yes, until **Remove** | Private ISO image `hcimig-collector-xxxx` of the admin project, distributed to the chosen resource pool (`POST /janus/20180725/images`, then its upload). VM of the same name made in the admin project by `POST /janus/20180725/servers/config`: 2 cores, 4 GB, one empty 2 GB disk (SCP makes no VM without a disk; the collector runs from memory and does not use it), the image in its CD drive (`ide2`), CD first, one VirtIO card on the chosen classic network (or edge port group) of the admin project, description "hcimig collector: created by hcimig, safe to delete when no migration runs"; powered on. An update makes a new image `hcimig-collector-xxxx-<hash>`, recreates the VM from it with the cores and memory the old one had, and deletes the old image. An image is taken for the collector's, to boot or to delete, only when it belongs to the admin project and carries that description; one of the same name made by anyone else is left alone. **Remove** powers the VM off and deletes it to SCP's recycle bin only if its name starts with `hcimig-collector-`, then deletes the image (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); a deployment that fails deletes its image again; the image stays if SCP cannot be reached |

What hcimig does **not** touch: the platform's own backup policies, scheduled-snapshot policies and
disaster-recovery plans, and their backups and snapshots. When the VM is covered by one, the copy's
record says so. When the platform is backing the VM up at the moment a copy wants to start, the copy
waits its turn (up to 30 minutes) and then starts; it never pauses, changes or cancels the platform's
task. While hcimig's own pass runs, the VM is "Backing up", so a platform backup that falls into that
window waits or is skipped by the platform according to its own rules: plan the first, long copy
outside the backup window of an important VM.

The snapshot of a running VM is crash-consistent (what is on the disks at that moment). For an
application-consistent final copy, shut the VM down before the cutover.

### 3.5 Physical machines and VMs started from the boot image

Nothing is installed. The machine runs the image from memory and reads its disks. `disconnect` does
not apply (the machine is not running its own system).

To say what the machine calls itself, and whether it is a domain controller or a database server
(the names of 1.2 and 2.2), the image mounts the system's volume read-only, without replaying a
journal, after every disk was switched to read-only in the kernel; for Windows it reads the
`SYSTEM` and `SOFTWARE` registry files there. Nothing is written.

The image is a 64-bit Linux that runs from memory: the machine needs a 64-bit processor and about
1.1 GB of memory or more, whatever system is on its disks (seen on the lab, with old
32-bit Linux VMs of 256 to 512 MB). A VM with less is given more memory, and a 64-bit processor
type, by a person for the time of the copy. Only for a VM that hcimig itself starts from the image
(an HCI source, 3.4) does hcimig give the memory, and take it back afterwards.

On a physical server the image loads the drivers of the server's disk controllers and network cards
and, for the cards that need one, their firmware file from the image's hardware pack
(`boot/hardware.img`, loaded only on a physical machine or when its boot menu entry is chosen; into
the card's memory, for the time the image runs; nothing is written to the card's flash, no firmware is updated, no RAID
controller setting is read or changed). What the image covers and how that is checked:
[hardware.md](hardware.md). The machine tells the manager whether it is a physical machine or a VM
and, from its DMI data, the maker and model (shown with the machine; used for section 4.2a). The
stick or virtual disk it was started from (an ISO 9660 volume labelled `HCIMIG...`) is not listed
among its disks: it is neither copied nor written to.

Where the image reads its settings (the manager's address and its code), on every machine it starts
(a source, a new VM, a collector, the manager's own ISO): only from the boot medium its first stage
found and checked, looked for on CD drives and USB or card-reader devices first and on other disks
only after 10 seconds without one, and recorded in `/etc/hcimig-medium`; after a compatibility start
or a network boot (no first stage), from the one hcimig CD or USB stick attached, if there is one. A volume labelled `HCIMIG` on any other
disk, such as a disk copied from a source, is never read; one line in the log of
`hcimig-config.service` names it ("a volume labelled HCIMIG on /dev/… was not used: …"). The kernel
command line (`hcimig.<key>=`) still wins over the medium. Settings that cannot be used (a manager
address that is not a host name, IPv4 address or IPv6 address in brackets with a port; a value that
is not plain text; a recorded medium that cannot be read; two hcimig media after a compatibility
start) stop the start in rescue mode (the menu and its shell only): nothing runs by itself, the console shows "THE SETTINGS OF THIS
START ARE NOT USED." with the reason (also in `/run/hcimig/config-error`), and the menu shows
`SETTINGS NOT USED`. Nothing is written to any disk for this.

### 3.6 Sessions and accounts

- Platform passwords (vCenter/ESXi, Nutanix, HCI) are kept on the manager's data disk, encrypted, in
  `signins.json` with the key in `signins.key` (0600), unless "Keep platform sign-ins" is off. See
  [security.md](security.md).
- hcimig creates no accounts on sources or platforms.
- When a platform refuses the sign-in the manager keeps (a rotated password, a locked account), the manager
  stops using it by itself and tries it once every 15 minutes, so that its tries do not add to the account's
  lockout count. A person signing in again is always tried.
- A collector does the same for the readers it runs. The readers of one connection share one sign-in: after
  a start one reader signs in first and the others follow once it stayed up (about 20 seconds). When the
  platform refuses the sign-in, none of that connection's readers tries it again for 15 minutes, then one
  tries once. The connection's card says "sign in again"; the new sign-in is sent to the collector's readers
  at once. (Before, every reader started again by itself, 5 seconds doubling to 5 minutes, each start a
  failed sign-in on that account.)

### 3.7 The disks a copy reads

- A job may copy only some of a VM's disks ("Disks to copy"). Every reader applies the choice (VMware,
  Hyper-V, Nutanix, SCP). A chosen disk that the source no longer has stops the copy with a reason that
  names it; the snapshot or checkpoint taken for that copy is removed. A disk added to the VM after the
  choice is not copied: the copy goes on with the chosen disks, and the job's record says once that the new
  disk exists and is not copied (step `source.disks-left`); the job's "Disks to copy" line names it.
- The first good copy onto a new VM fixes the set of source disks (name and size). Each later copy is held
  to it before anything is sent: with a disk removed or added on the source, or (VMware) another disk in
  its place, the copy is refused and nothing is written to the new VM. Recorded as `source.disk-set`. The
  refusal ends the copy at once and **its snapshot or checkpoint is removed right away** (before release
  141 the reader tried the same copy again for up to about 15 minutes with the snapshot held, and the
  manager then tried it as after a lost connection). The manager does not try such a refusal again by
  itself; the job waits with the reason, and the next scheduled copy or "Copy now" goes through once the
  disks fit again. The same holds for every refusal no further try can change (a disk that does not fit
  the new VM, two different versions). Undo: put the disk back as it was and copy again, or remove the
  migration and add the machine again. Nothing is changed on the source by this check.
- **Checked before the snapshot or checkpoint**: a reader through the platform
  (VMware, Hyper-V, Nutanix, SCP) compares the disks of the VM's description with that set before it asks
  for a snapshot or checkpoint. A copy that is going to be refused is refused there, and nothing is done
  to the source: no snapshot, no checkpoint, no backup in the guest (before, a Hyper-V copy took its
  checkpoint with the guest's backup service first: 17 s, the guest's writes held briefly, and Active
  Directory and SQL Server noted a backup, for a copy that then copied nothing). The check after the
  snapshot stays and decides; when the description cannot be read, the copy goes on to it.
- When the disks fit again, the job's line says "copy again: the disks fit now" as soon as the reader's
  description shows the earlier set; the job stays failed until the next good copy.
- A reader of a VM through its platform (VMware, Hyper-V, Nutanix, SCP) reads the VM's description again
  about every 5 minutes while no copy runs (less often when that read is slow), so that a disk added
  since it started is known when a migration is set up. This is a read of the VM's configuration only;
  nothing is changed.

---

## 4. The new VM

### 4.1 How it is created

On HCI the manager creates the VM through the API (`internal/dest/dest.go`, `SpecFor`;
`internal/dest/hci/hci.go`):

| Setting | Value |
|---|---|
| CPUs | the source's count (2 if unknown). With UEFI firmware the VM has at least 2 cores **while the boot image runs in it**: a one-CPU source gets its one core in the edit that switches the VM to its own disk at cutover. Reason: on HCI 6.12 a UEFI VM with one core does not start the boot image (its kernel finds no free memory below 1 MB and panics before the screen comes up; lab). A core count somebody set on the platform meanwhile is left alone. Through SCP the same; if SCP refuses the edit, the VM keeps 2 cores and the job says what to set by hand (that edit has not run on a real SCP yet) |
| CPU model (HCI, signed in to directly) | the cluster's own setting for new VMs (HCI's "vCPU type", read from HCI when the VM is made: what HCI's console gives a new VM); the destination's parameter `cpu` when set; `Haswell-noTSX` only when HCI does not answer the question. The destination check has a line for it and refuses a model that not every node runs. Read on HCI 6.12.0 on 2026-12-05; a cluster with another CPU vendor has not been seen |
| Display adapter (HCI, signed in to directly) | BIOS firmware: Cirrus (`graphic_type=cirrus`). UEFI firmware: Standard VGA (`graphic_type=std`), since 2026-12-06. Reason: with Cirrus, HCI 6.12's UEFI firmware leaves a system no usable memory below 1 MB; on the lab the boot image did not start on one core and a migrated Debian 12 never started (its GRUB: "cannot allocate real mode pages"), and the same VM with Standard VGA and nothing else changed started both. A UEFI VM that hcimig made earlier with Cirrus is set to Standard VGA in the edit that switches it to its own disk and when it is started from the boot image again; a display type somebody chose on the platform (neither of the two) is left alone. Through SCP the VM is still made with Cirrus (the value SCP's create call takes for another adapter is not known), and a UEFI VM is set to Standard VGA in the edit that switches it to its own disk (`advance_param.graphic_type` `std`; since 2026-12-07, after a migrated Debian 12 on a VM made by hand in an SCP tenant stayed in its boot loader with Cirrus and got past it with that one setting changed by hand). Run on a real SCP 6.12 the same day (release 110): SCP's record of the VM said `std` afterwards and the migrated Debian 12 came up at its first start. While the boot image runs, such a VM has two cores (next row) |
| Display adapter after the cutover (HCI and through SCP) | since 2026-12-22, set in the edit that switches the VM to its own disk: Standard VGA (`graphic_type=std`) for a Linux whose kernels that start all have its driver (`bochs`; the adaptation reports `RESULT display=...`) and for Windows 8, Server 2012 and later. Older Windows and an older Linux keep the adapter the VM was made with (Cirrus for BIOS, Standard VGA for UEFI). The machine's setting "Display adapter after the cutover" (job param `display`: `cirrus`, `std`, `qxl`, `vmware`) decides otherwise; a UEFI VM never gets Cirrus. QXL and VMware compatible are given only when chosen: on HCI 6.12 Linux' `qxl` driver does not take the platform's QXL (`1b36:0101`; the screen stays at the firmware's size), and on Ubuntu 26.04 `vmwgfx` fails on VMware compatible and leaves the system without a screen. An adapter somebody set on the platform to one of those two is left alone. Nothing is changed inside the system. Undo: choose another adapter on the platform with the VM powered off |
| Memory | the source's size, at least 2048 MB, rounded up to 512 MB |
| TPM | a virtual TPM 2.0 (HCI `tpm_enabled=1`, "Enable TPM 2.0"; through SCP `advanced_option.tpm_enabled` 1, read back as `advance_param.tpm` 1 and kept through the switch to the VM's own disk, seen on SCP 6.12) when the source has a TPM; none (`tpm_enabled=0`) when it has none or its reader cannot say. The machine's setting "TPM 2.0 on the new VM" (job param `tpm`: `on`, `off`) decides otherwise, until the VM is made. It is a new, empty TPM: nothing of the source's TPM is copied, and nothing is changed on the source. The pre-check and the record say so. Run on the lab with the setting on: on HCI and through SCP 6.12 the new VM got its TPM. Not yet run end to end: a TPM given because the source has one (the source's TPM has been read on Hyper-V only). Undo: turn "Enable TPM 2.0" off on the platform with the VM powered off (Windows with BitLocker then asks for its recovery key) |
| Firmware | the source's (BIOS when unknown) |
| Disks | one per source disk (with software RAID turned into plain disks, 1.3a: one per disk of that plan), same size (rounded up), on the destination's datastore; when it names none, the virtual datastore (aSAN) with most free space, never an iSCSI, FC, NFS or local one |
| Network cards | VirtIO while the boot image copies (it has the driver; an emulated e1000 is a 1 Gbit link that costs the host CPU for every packet), on the destination's network; MAC from HCI, or the source's MACs at cutover with "same MAC addresses". After cutover: VirtIO if the adaptation reported `RESULT virtio_net=yes`, e1000 otherwise, or RTL8139 for a Windows whose own drivers know that card and not the e1000 (Windows XP: `RESULT nic_model=rtl8139`); the job's `nic_model` (virtio, e1000 or rtl8139) sets both. The model is changed in an edit of its own while the VM is powered off, after the edit that switches it to its own disk and before the MAC addresses: each card keeps its address, network and connect state (HCI: the card's setting `<model>=<MAC>,...` with only the model changed; SCP: the VM's cards sent back as SCP returned them with `model` changed). Read back; a platform that refuses it never stops the cutover: the record (`boot.switch-to-disk`, `boot.nic-model`, warning) and the job's `nic_after` / `nic_why` say what the cards are and what to set by hand. Not run on a real platform yet |
| Disk bus | VirtIO while the boot image copies. After cutover: VirtIO if the adaptation reported `RESULT virtio=yes` and the job's `virtio` is not `off`; IDE otherwise. A system left as it is (`adapt=off`) gets VirtIO when every disk of the source is a VirtIO disk there, IDE otherwise. On IDE a system sees three disks: a migration sure to end on IDE with more is refused at set-up, and one that ends there at the cutover is warned about (step `boot.ide-disks`, job field `ide_hidden`). **What HCI shows and what it does (seen on HCI 6.12):** for a Windows guest type whose tools are not installed, HCI shows "Support VirtIO" as off whatever the disks are on, and turns it on by itself once the tools have reported in. A VM switched at the cutover from the copy's settings with VirtIO does run on VirtIO disks (seen inside the guest and in HCI's own change log). hcimig says so in a plain line of the record (`boot.switch-to-disk`, the VM's `disk_hint`) and names the disk type in every later edit of the switch (the source's MAC addresses, the CD drive). A VM that is put back on the boot image after the switch gets the copy's settings again by name (guest type Linux, VirtIO). Saving a change to such a VM's settings on HCI before the tools are installed sends the shown "off" back: HCI then moves the disks to IDE and refuses VirtIO again until the tools are in. Where HCI refuses VirtIO outright (a VM whose disk is already on IDE), the record says so (warning at `boot.switch-to-disk`, the VM's `ide_kept` and `disk_note`) and the VM starts on IDE with its own guest type. Only when that VM has more disks than IDE shows, it keeps the guest type "Linux" instead, with which HCI takes VirtIO, so that no disk is missing; the note says to set the guest type after the tools are installed |

A new VM is deleted by hcimig only when a person chooses it, in one of three places, always before the
cutover: "recreate" for a VM that two machines claimed (`claim-recreate`); "Also delete the new VM" when a
machine is removed (`delete` with `with-vm`); and "Make the new VM again with these settings" when its
destination, datastore or networks must change (`PUT /api/jobs/{id}/target?remake=1`). Only the VM hcimig
made for that machine is deleted, with its disks; never the VM of a finished migration, never a VM a person
made by hand, never anything of the source. Such a VM may hold a copy, so it is deleted the way the
platform's own Delete button does it: on HCI it goes to **HCI's Recycle Bin** (`diskremain=1`), in SCP to
SCP's recycle bin. A person can restore it there until the platform empties the bin (HCI's dialog for that
button says 30 days), and its disks take their space on the datastore until then. hcimig does not take a
restored VM back: the machine is set up again and copied from the start. See [after-migration.md](after-migration.md) section 2 for the
full list of VM settings.

**A half-made VM** (a creation the platform began and then reported as failed) is deleted only when a
person asks ("Delete the half-made VM…", action `remove-half-made`, or removing the machine with its new
VM): by the id the platform gave it, only while it still carries the name hcimig gave it, with its empty
disks (on HCI: for good, nothing goes to the Recycle Bin; in SCP: to the recycle bin). Nothing was ever
copied into it.

**The deep check of a destination** (only when a person presses *Deep check…* and confirms what the dialog
lists, or `POST /api/destinations/{name}/check` with `{"deep": true}`; never by itself) makes one test VM
on the platform and removes it again: `hcimig-check-<8 hex>`, 1 CPU, 512 MB, one 1 GiB disk, its card
not connected. On HCI it is created, read, edited as a cutover edits a VM (empty CD, boot from disk; three times: as
for a Windows system with a VirtIO disk, as for a Windows system on IDE, as for a Linux system with a
VirtIO disk; an HCI that gives a Windows guest type no VirtIO disk is named in the result, it is not a
failure),
started for a moment and powered off again (its disk and CD drive are empty, so nothing boots; the start
is what shows whether the cluster's hosts run a VM made this way, the CPU model above all: HCI takes any
model at the creation and refuses it at the start), and deleted with its disk for good (not to the
Recycle Bin). The whole sequence, the three edits and the start
included, ran on a real HCI 6.12 on 2026-12-07 (all three edits were taken). Through SCP it is never
started: it is made as a migration makes a VM (the
destination's datastore, storage policy, network, the boot image in its CD drive; the boot image is
uploaded first if SCP does not have it yet), read back and deleted to SCP's recycle bin. The delete is
attempted also after a failure; a test VM that could not be removed is named in the report ("LEFTOVER")
with its id, to delete by hand.

### 4.1b A look at the copied disks between two copies (run on the lab on NTFS; not yet on LVM or md)

For a source nothing of hcimig runs in (VMware, Hyper-V, Nutanix, HCI, SCP, an image file) the
manager cannot ask the machine what it is. Instead, after the first copy and then at most once a
day, the boot image in the **new VM** looks at the disks the copy has just written, to say whether
the system is a domain controller, SQL Server, Exchange, a failover cluster node or a Linux database
server (the names of 1.2 and 2.2). **Nothing is done on the source or its platform for this.**

On the new VM, for the seconds the look takes (it is ended after 30):

- the destination disks are switched to read-only in the kernel (`blockdev --setro`) and their
  partition tables read again;
- RAID sets and volume groups found on them are put together read-only, in the boot image's memory;
- the system's volume is mounted read-only without replaying a journal (ext: `noload`, XFS:
  `norecovery`, NTFS read-only), and the unit links, `/etc/oratab`, or the `SYSTEM` registry file
  are read;
- everything is released (unmounted, volume groups and RAID sets stopped) and the disks are
  writable again; the release runs a second time after every look, also one that failed or was
  ended, and the new VM drops its cached view of the disks.

It runs after the copy has been answered, so the source's snapshot is not held for it, and never
after a final copy or a copy on the way to a cutover. No copy can start while it runs. A look that
fails is a line in the new VM's record (step `guest.look`) and changes nothing else. What was found
is in the job (`guest_roles`), as lines of the check before starting, and in the record (step
`guest.roles`). Tested in a container on a loop device: the disk is byte for byte the same after
the look. Not yet run on a real new VM with LVM, RAID or NTFS, nor followed there by a copy.

What was found carries the version of the rules that judged it (`guest_roles.rules`). When an update
of hcimig changes those rules, a look judged by an older version (or recorded without one) is taken
again after the next copy, not only after a day; a role the new look no longer finds is said in the
record ("no longer taken for ...", since 2026-12-11, after release 141: a plain Windows Server taken
for a domain controller by release 140 stayed one on its job until then). The look is made by the
boot image the new VM runs: one started from an older image collects what that image knew.

### 4.1a Through SCP alone (the SCP route: a pool with no HCI sign-in)

When a resource pool is used through an SCP destination (`internal/dest/scpdest`), every step above is
done with SCP's API instead of HCI's. What changes on SCP:

| What | Change | Undone |
|---|---|---|
| Boot ISO | uploaded once per pool and boot image, when the first new VM is made or when an admin renews the new VMs' key with "upload now" (never by the destination's check, which only reads), as a **private ISO image of the admin project** (`hcimig-site-…`); it carries the new VMs' enrolment key, like the copy hcimig puts on an HCI datastore. An image is taken for the manager's own only when it has that name, belongs to the admin project, carries the manager's description and, once active, the boot image's size; an image of that name in the pool that fails any of these (made by a tenant, another person or another manager) is left alone, never booted and never deleted, and is named in the destination's check and in the job's record. The manager then uploads its own beside it; SCP keeps both and tells them apart by id | its description names the manager (`hcimig boot image of manager <id>`); when a newer one is uploaded, the manager deletes **its own** older ones (admin project, its description) that no VM it made in the pool has in a CD drive (never another manager's, never one of another owner); the last one stays until deleted in SCP |
| New VM | made with *create from configuration* in the **admin project** of the pool, on the classic network (a classic switch, or an edge's VLAN port group: `device_id` the edge, `port_id` the group) and datastore of the SCP destination, in its VM group if one is set; Linux guest type, VirtIO disks, Q35 board, HA on, memory rounded up to whole GB (the call takes GB); boot ISO in the first CD drive and HCI's tools ISO (`local:iso/vmtools/VMOptimizationTools.iso`) in another; MAC from SCP. If SCP does not have the boot ISO's file at the path on any datastore of the pool (seen on SCP 6.11.3), the VM is made with the tools ISO only and the boot ISO is then put into its CD drive by image id: SCP keeps only that drive, so the tools ISO is not in the VM | |
| Cutover | powered off; CD drives emptied, disk first, VirtIO block on (or IDE when the adaptation found no VirtIO driver); then the real guest type (Windows types with kvmclock on); the source's MACs when asked; then the hand-over to the tenant, group and networks as on the HCI route (section 5) | |
| Storage policy of the disks | only when the SCP destination names one: the VM is made with that policy of its datastore (`storage_policy_id`; from the SCP document, not run yet). Without it nothing is sent and SCP applies its default | change the policy on the VM in SCP |
| Boot ISO named by hand | when the SCP destination names an ISO image already in SCP, that image is put into the new VMs' CD drive and hcimig uploads none and removes none | |
| Boot ISO update | the CD drive is given the new image; SCP then keeps only that drive, so the tools ISO is no longer in the VM | |
| Remove (recreate) | powered off and deleted to **SCP's recycle bin** | SCP empties it after its retention time |

If SCP refuses the real guest type, the VM keeps the Linux type and the disk is left as the adaptation
chose; the job's record says to set the type in SCP after the tools are installed.

### 4.2 Adaptation steps

The adaptation (`bootimg/rootfs/usr/lib/hcimig/finalize.sh`) runs inside the new VM after the final
copy. It works on the copied disks, not on the source. A step that fails writes a WARN line and the
others still run. The receiver adds `finalize.output` (the full log) and the manager adds
`finalize.not-adapted` when no system was recognised or the system is encrypted.

| Step id | Change | Original kept? |
|---|---|---|
| `finalize.partitions` | `sgdisk -e` moves the backup GPT header to the end of a larger disk. LVM and RAID are assembled for the adaptation. The volumes of Windows dynamic disks are put together with libldm (device-mapper devices `ldm_vol_*`, in the memory of the boot image only: nothing is written to the disks by this), so that a mirrored Windows volume is changed through its mirror, and taken apart again in `finalize.cleanup` | No (the old backup header position is not kept) |
| `finalize.scan` | finds file systems, LVM, RAID. For an md RAID set that travelled as a plain disk (1.3a): one line with the set, the disk it is on here and what that disk holds; a line when the guest's `/etc/lvm/devices/system.devices` still names the set (LVM corrects that list by itself at the first start when it carries a `PRODUCT_UUID` line; seen with lvm2 2.03.28); a warning when nothing is recognised on the disk, when that list has no such line or `device_ids_refresh = 0`, when an LVM `filter` may keep LVM from the new disk, or when `fstab` still names the set | nothing changed |
| `finalize.detect` | finds the Linux root or the Windows system volume | nothing changed |
| `finalize.mount` | Linux: root read-write, plus `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var`, and `/usr/local` where it is a volume of its own (SLES and openSUSE: the agent's copy is in there, and stayed on a SLES 15 on the lab before 2026-12-15). Windows: `ntfs3`; if that fails or is read-only, `ntfs-3g` with `remove_hiberfile` | `remove_hiberfile` **deletes the hibernation file** |
| `finalize.initramfs` | ramdisks kept if they already carry `virtio_blk virtio_scsi virtio_pci ata_piix sd_mod`. Otherwise rebuilt in a chroot with the system's own tool. dracut: `/etc/dracut.conf.d/99-hcimig.conf` with `hostonly="no"` (written even when the ramdisks are kept). update-initramfs: modules added to `/etc/initramfs-tools/modules`, `MODULES=dep` changed to `MODULES=most`. mkinitcpio: a `MODULES+=` line. mkinitfs: `features=`. SUSE: `INITRD_MODULES` in `/etc/sysconfig/kernel`. Red Hat 4/5: `mkinitrd --with`, only for kernels 2.6.18 and later or without a built-in IDE driver; a rebuilt ramdisk that lost a step of the old one (LVM, RAID, encryption, root device) is thrown away and the old one put back | Red Hat 4/5 `mkinitrd`: **yes**, the replaced ramdisk stays as `<name>.before-hcimig` in `/boot`. The other tools: **no**, a rebuilt ramdisk replaces the old one with no backup. The config changes stay and apply to later kernels too |
| `finalize.initramfs` (leftover kernel, since 2026-12-21) | Debian and Ubuntu: what a removed kernel package left in `/boot` (`config-`, `initrd.img-`, `System.map-`, `vmlinuz-` of that version) is **moved** to `/var/backups/hcimig-leftover-kernel-<version>/` (mode 700, with a `README-hcimig.txt`), only when that kernel has no VirtIO disk driver anywhere, is not the one the system starts by default (the newest, the `/boot/vmlinuz` link, GRUB's default or saved entry), and no installed package owns any of the files (dpkg's file lists). The platform's tools installer refuses while such a kernel is in `/boot`. No package script runs; the boot menu and the package database are not changed. When a package still owns a file, or on another distribution, nothing is moved and the record gives the command instead. Record: `leftover_moved` | yes: `sudo mv /var/backups/hcimig-leftover-kernel-<version>/*-<version>* /boot/` |
| `finalize.fstab` | `/dev/sdXN`, `by-id` and `by-path` names in `/etc/fstab` and `/etc/crypttab` replaced by `UUID=` (comment lines of these two files are left as they are and are not recorded). For a set that travelled as a plain disk (1.3a) the same for `/dev/mdN`, `/dev/md/<name>`, their partitions and `by-id/md-*` names; and in `/etc/mdadm.conf` and `/etc/mdadm/mdadm.conf` its `ARRAY` line (found by name or UUID, with its continuation lines) is commented out with the prefix `# hcimig: this RAID set is a plain disk on this VM:`, before the ramdisk is rebuilt. When no RAID set at all is left on the new VM (no `ARRAY` line, no set copied as it is), the link `/etc/systemd/system/*.wants/mdmonitor.service` is removed: with nothing to watch, that service ends as failed at every start. The unit and the package stay | No backup; edited in place. Undo: remove the prefix; `systemctl enable mdmonitor` |
| `finalize.grub` | in GRUB's menu of old systems (`grub.conf`, `menu.lst`): when the default entry needs a Xen host (the hypervisor itself, or a kernel built for Xen alone: Red Hat 5 `...el5xen`, SUSE 10 and 11 `...-xen`), `default` is set to the first entry with an ordinary kernel; with no such kernel nothing is changed and a WARN says that the new VM will not start. Also the same replacement in `/etc/default/grub`, `/etc/kernel/cmdline`, `grub.cfg`, `grub.conf`, `menu.lst`, EFI `grub.cfg`, BLS entries, `/etc/sysconfig/grub` (`grubenv` is never edited). A system whose boot program (`/sbin/nash` of Red Hat / CentOS 3 and 4) does not know `UUID=` gets `LABEL=<label>` or the IDE name `/dev/hdaN` there and in `/etc/fstab` instead; where neither is certain the boot file keeps the name with a WARN line | No backup |
| `finalize.nics` | `/etc/udev/rules.d/70-hcimig-net.rules` pins each interface name to its new MAC; `70-persistent-net.rules` and `30-net_persistent_names.rules` emptied; the old MAC replaced by the new one in ifcfg, netplan, NetworkManager, `interfaces` and systemd-networkd files, also under `/etc/sysconfig/networking/`. Old systems: with no `/etc/udev/rules.d` or a udev older than 098 no naming rule is written, and the old MAC is replaced inside `70-persistent-net.rules` / `30-net_persistent_names.rules` instead of emptying them; in `/etc/sysconfig/hwconf` (kudzu's hardware list) each network card's record is rewritten to describe this VM's card (`network.hwaddr`, `driver`, `desc`, `vendorId`, `deviceId`, `subVendorId`, `subDeviceId`; the other lines of the record stay), and records of cards this VM does not have are taken out, so that kudzu neither sets `ifcfg-ethN` aside nor shows its hardware screen at a start; the driver in the `alias ethN` line of `/etc/modprobe.conf` or `/etc/modules.conf` is set to the one this system has for the new card. With "same MAC addresses" (`keep_mac`) the MACs do not change. **Red Hat family with the `network` service (a `network-functions` that knows `LINKDELAY`):** two lines are appended to each `ifcfg-*` in `/etc/sysconfig/network-scripts` whose card gets its address by DHCP at start and has no `LINKDELAY` yet (a plain card only: never a bonding master, a bridge, a member card, an alias or a card with a fixed address, where the same setting is a plain sleep at every start): a comment "added by hcimig" and `LINKDELAY=30`. The service then waits up to 30 s for the card's link instead of 5 before it asks for an address, and goes on as soon as the link is there (CentOS 6.6 on the lab: the link of the card HCI changes to VirtIO after its tools came 8.1 to 8.5 s late at the first start with that card, and the VM had no address until `ifup`; with the line it got its address by itself). Not written with `fix_linkdelay=0`. Undo: delete the two lines | No backup |
| `finalize.registry` | SYSTEM hive copied to `Windows\System32\config\SYSTEM.hcimig-bak` first. `Start=0` for `atapi`, `intelide`, `pciide`, `msahci`, `storahci`, `viostor`, `vioscsi` where present, and their `StartOverride` keys deleted. Critical device database IDE entries added where that key exists. VirtIO driver injected when missing (`System32\drivers\viostor.sys`, `%SystemRoot%\Drivers\hcimig-virtio\{viostor,vioscsi,netkvm,balloon,vioserial}`, on Windows before Vista also `…\nusb3` (the maker's driver for the platform's USB 3.0 controller, signed by Microsoft, from the tools image), the `viostor` service, driver database package or critical device entries, `DevicePath` extended). The VirtIO network driver (`netkvm`) for Windows Vista / Server 2008 and later: when `netkvm.sys` and its service are not in the system, the package for its version is copied to `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (also when the disk driver was installed already) and named in `DevicePath`; the one-time first-start service installs it with `pnputil` before the fixed network settings (section 4.3) | `SYSTEM.hcimig-bak` **stays** (it is the original hive). Driver files and `DevicePath` stay |
| `finalize.network` | Windows with `restore_ip` on: reads fixed IPv4 settings and writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd`, which sets them again with `netsh` at the first start, only when the card is certain. From Vista / Server 2008 on the same script also gives the new card the IPv6 DNS servers and WINS servers (`netsh interface ipv6 set/add dnsservers`, `netsh interface ipv4 set/add winsservers`), and writes into the NEW adapter's own registry keys (`Tcpip\Parameters\Interfaces\{new id}`, `NetBT\Parameters\Interfaces\Tcpip_{new id}`, with `reg add`) the connection's DNS suffix (`Domain`), NetBIOS over TCP/IP set by hand (`NetbiosOptions`) and DNS registration set by hand (`RegistrationEnabled` 0, `RegisterAdapterName` 1); each checked afterwards and logged `done` or `FAILED`. A card counts as finished only when none of its `netsh` calls for an address or a DNS server was refused; the script then leaves a mark `hcimig-net-setN.ok` in the same folder (removed with it). A Windows that restarts itself during its first start refuses those calls halfway ("A system shutdown is in progress"): the card has no mark, and the next start sets everything again. A fixed IPv6 address is only named, never set. Log `%SystemRoot%\Temp\hcimig-net.log` | settings are read, not changed in the copy; on the new card the source's own values; the log stays On a subnet of an SCP tenant the script sets the address chosen for the card with the subnet's mask and gateway instead of the source's; with none chosen and a source address outside the subnet no script is placed and the card keeps DHCP. A Linux's network files are not changed by hcimig for this: the record names the address that does not fit (the platform's tools set the subnet's one after their install; a warning when their install is off) |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `quiet_new_hardware` on: writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-hw.cmd`. At the first start, as the system account, it sets `ConfigFlags` = 0x40 ("do not ask again", the value the last page of the Found New Hardware wizard sets) under `HKLM\SYSTEM\CurrentControlSet\Enum\PCI\…` and `…\Enum\ACPI\…` on devices of the new platform that have **no driver** and one of these IDs: `VEN_1AF4&DEV_1002/1003/1005/1043/1044/1045` (the platform's tools channel, memory balloon, random numbers), `VEN_1033&DEV_0194` and `VEN_1B36&DEV_000D` (USB 3.0 controller), `QEMU0002` (configuration device). **An ID that a copied driver package names is taken off this list when the script is written**: a device is given its driver, not silenced. With the tools image of HCI 6.x on Server 2003 that leaves `QEMU0002`, `VEN_1AF4&DEV_1005` and `VEN_1B36&DEV_000D` (no driver for this Windows in the image); the record names both groups. A network card, a disk controller, any device with a driver and every other device are never touched. Log `%SystemRoot%\Temp\hcimig-hw.log` names each device changed | no (the value did not exist before); undo: Device Manager, "Reinstall driver" on the device, or delete the value; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later with `drop_dead_shadow_storage` on (the default; a job turns it off with its setting `drop_dead_shadow_storage=off`, through the API or `hcimig ctl create --set drop_dead_shadow_storage=off`), only when the agent on the source said that it left stores of shadow copies unread (they are zeros on the new VM): writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-vss.cmd`. At the first start, as the system account, it waits 30 s, asks Windows for its shadow copies (`vssadmin list shadows`) and, **only when Windows lists none**, deletes on every volume the files `System Volume Information\{id}{3808876b-c176-4e48-b7ae-04046e6cc752}`. The catalogue (the file named `{3808876b-…}` alone) and every other file are never touched; when Windows lists a shadow copy, or cannot be asked, nothing is deleted; a store Windows still uses is held open by it and cannot be deleted. Log `%SystemRoot%\Temp\hcimig-vss.log` names each file deleted with its size, and each one Windows did not let go | no (the files held zeros); with the switch off the files stay until somebody deletes them; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later, a VM with more than one disk, with `fix_disks_online` on (the default; a job turns it off with its setting `fix_disks_online=0`), when the system's new-disk policy (SAN policy, `HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters`, value `SanPolicy`) is not "online" already: in the copied SYSTEM hive `SanPolicy` is set to 1 (online) **for the first start**, and `%SystemRoot%\Temp\hcimig-firstboot\hcimig-disks.cmd` is written. At the first start, as the system account, it waits 20 s, puts `SanPolicy` back to the value the source had (or deletes the value when the source had none), tells the running Windows the same with `diskpart` (`san policy=…`, where the value has a name), and writes `diskpart`'s `list disk` into the log `%SystemRoot%\Temp\hcimig-disks.log`. Reason: with the policy "offline for shared buses", which server editions come with, Windows holds a disk it meets in a place it has not seen a disk in before offline and read-only when the disk counts as shared, and a VirtIO disk does; a migrated system meets its data disks in new places, so volumes were missing until each disk was brought online by hand (seen on the lab on Windows Server 2022, 2026-12-07: one data disk of five). Windows remembers a disk it has brought online. Run on the lab the same day on that system: all five data disks online at the first start, the policy back at its value about 70 s after the start, the disks still online after a restart. Not run yet: another Windows version, and a system whose registry has no such value. **Not told apart:** a disk that was held offline on the source comes online with the others where its place is new | the policy is back as on the source after the first start; the disks stay online; the log stays. Undo for one disk: Disk Management, "Offline" |
| `finalize.registry` | Windows before 10 / Server 2016 (XP and Server 2003 to 8.1 and Server 2012 R2) with `trust_platform_drivers` on (the default), when drivers were copied in from the tools image: SOFTWARE hive copied first and put back if the change fails. Three certificates from the tools image's `cert` folder (from Vista / Server 2008 on a fourth, below) are added to the machine's certificate stores, as the platform's own installer does: `SfVirtioSha1Root.cer` (DigiCert Assured ID Root CA) to Trusted Root Certification Authorities, `SfVirtioSha1Mediate.cer` (DigiCert Assured ID Code Signing CA-1) to Intermediate Certification Authorities, `SfVirtioSha1.cer` (the platform maker's code-signing certificate) to Trusted Publishers: one key each under `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<SHA-1 fingerprint>`. Reason: a Windows of this age without root updates cannot check the signature of the platform's drivers and refuses to install them unattended (its `setupapi.log`: "blocked (server install) … a certificate chain could not be built to a trusted root authority"), then asks for them at every administrator sign-in. From Vista / Server 2008 on also `SfVirtioSha256Root.cer` (DigiCert Trusted Root G4) to Trusted Root Certification Authorities: the time stamps on the drivers for Windows 7 and 8 lead to it, and without it Windows 7 refused the network driver at its first start as unsigned (`0x80096005` in its `setupapi.dev.log`) and the new VM had no network until the platform's installer had run. A root is added only when its fingerprint is `0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43` or, for the second, `DDFB16CD4931C973A2037D3FC83A4D7D775D05E4`; with any other file nothing is added. A certificate the Windows has already is left exactly as it is. Windows 10 / Server 2016 and newer get none. The record names store and fingerprint of each | no (the keys did not exist); undo: `certmgr.msc` for the computer account, delete the certificates the record names. With the switch off Windows asks for those drivers until somebody lets it install them |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `usb_pointer_off` on (the default): in the copied SYSTEM hive, `ConfigFlags` bit 1 ("disabled", the value "Disable" in Device Manager sets) on `Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7`, the USB pointer device Sangfor HCI attaches while the VM's web console is open; the entry is made (value 0x41: disabled, not asked about) when the system does not have it yet, and an entry that exists keeps its other flags. At the first start `hcimig-hw.cmd` sets the same bit on every other entry of that device Windows has by then (another board), named in `%SystemRoot%\Temp\hcimig-hw.log`. Reason: while Windows of this age drives that device, a restart or shutdown never finishes (after-migration.md 4.3). The web console's pointer then works as a PS/2 mouse | no; undo: Device Manager, "Enable" on the device (HID-compliant / USB input device), or delete the value |
| `finalize.tools` | places the platform's guest tools for the first start (4.3) | |
| `finalize.oldtools` | the OLD platform's guest tools in the copied system, with `remove_old_tools` on (the default; off in Settings "Remove the old platform's tools after migration", or for one migration with its setting `remove_old_tools=off`; switched off they are found and named, and nothing is changed). Nothing is deleted by hand: the vendor's own uninstaller or the system's own package manager does the removing. **Linux**, before the ramdisks are looked at: the packages `open-vm-tools`, `open-vm-tools-*`, `vmware-tools-*`, `VMwareTools`, `kmod-vmware-tools*` (VMware) and `microsoft-hyper-v*`, `kmod-microsoft-hyper-v*` (Microsoft's Linux Integration Services) are removed with the system's own `rpm -e` or `dpkg --remove`, after a trial (`rpm -e --test`, `dpkg --dry-run --remove`) showed that no other installed package needs them. When one does (for example a meta package that depends on open-vm-tools), nothing is removed and the line says which ("kept"). While `dpkg --remove` runs, a file `/usr/sbin/policy-rc.d` (exit 101: no service is stopped or started) exists where the system had none; it is deleted afterwards. A tar install of VMware Tools is removed by its own `/usr/bin/vmware-uninstall-tools.pl`, after three lines `remove_answer RESTORE_RAMDISK_CMD`, `…_KERNELS`, `…_ONECALL` were appended to `/etc/vmware-tools/locations` (so that it does not put back the ramdisks of its record; the adaptation makes them right after). What that uninstaller leaves behind stays and is named in the record (`left_behind`): its SELinux file contexts and policy module `permissive_vmtools_t`, and `/var/lib/vmware`. Packages `vmware-tools-libraries-*` (VMware's older packages that stand in for parts of the system) are not removed: named for a person. A file in `/etc/yum.repos.d/` whose every `baseurl` is at `vmware.com` gets `enabled=1` changed to `enabled=0`. Nutanix Guest Tools (`/usr/local/nutanix/ngt`) is named for a person and not removed. Each program of the guest is run through one entry: a time limit (15 minutes for a removal), nothing to read from, and where the kernel allows it a mount, process and network namespace of its own (no network, its own `/proc`, a `/dev` with six plain devices and no disk); there its `/proc` and `/sys` are read-only (so it cannot change settings of the running kernel), and it runs without the rights a package removal never needs, taken after the change of root and for every program it starts in turn (the kernel's capability bounding set): it cannot change root again (the way out of a changed root), mount, make a device node, load a kernel module, reach a disk or port directly, look into a process outside, set the clock or restart the machine. Nothing of the boot image is within its reach (not its settings in `/run/hcimig`, not the disks). The record of every adaptation says which way ran (`guest_run`: `isolated, rights taken`, `plain chroot` where namespaces are refused, or `not run` when the isolation could not be made completely: then no program of the guest is started and the tools are left to a person). The few files this step itself writes for those programs (`/usr/sbin/policy-rc.d` for the time of a `dpkg` removal and only where the guest has none, three lines added to `/etc/vmware-tools/locations`) are written from inside the guest, so a link at such a path cannot lead outside it. **Windows**: the list of installed programs is read from the copied SOFTWARE hive (`Microsoft\Windows\CurrentVersion\Uninstall` and the same under `Wow6432Node`). For VMware Tools, those of its services `VMTools`, `VGAuthService`, `vm3dservice`, `GISvc`, `VMwareCAFCommAmqpListener`, `VMwareCAFManagementAgentHost` that start automatically are set to disabled (`Start=4`) in the copied SYSTEM hive; no driver and no class filter is touched. From Windows Vista / Server 2008 on, in a system with PowerShell 2.0 or newer (part of Windows from Windows 7 / Server 2008 R2 on; on Vista / Server 2008 the copied registry must say 2.0, as PowerShell 1.0 cannot run the script), its uninstall is placed for the first start (4.3a); on Windows XP / Server 2003 only the services are disabled and the product is named for a person. Nutanix Guest Tools, Xen guest tools (Citrix, XenServer, XCP-ng), VirtualBox Guest Additions and Parallels Tools are named for a person and nothing of them is changed; "Nutanix VirtIO" and "Nutanix VM Mobility" are never offered for removal (their drivers may be what the system starts from). The integration components of Hyper-V are part of Windows and are not touched. One line per product, `RESULT oldtools=` with the state (`scheduled`, `removed`, `kept`, `manual`, `failed`, `off`), product, version and reason, or `RESULT oldtools=none`. A system left as it is (4.2a) is not looked at | Linux: no copy of the packages is kept; the source still has them and the system's repositories can install them again. `/etc/vmware-tools/locations` keeps the three added lines when its uninstaller failed. Windows: `SYSTEM.hcimig-bak` has the services' old `Start` values; `sc config <name> start= auto` sets one back |
| `finalize.selinux` | only a Linux whose own settings have SELinux on (`SELINUX=enforcing` or `permissive` in `/etc/selinux/config`) and whose `/etc` carries a label; a guest with SELinux disabled, or without it, is not touched. After the ramdisk step: files, folders and links under `/etc /usr /boot /opt /root /tmp /var` (and `/lib /lib64 /bin /sbin` where they are folders) that were changed since the adaptation of this system began and have no `security.selinux` attribute get one. The label is the one the guest's own policy names (`matchpathcon`, only asked), otherwise that of the folder. No file that has a label is changed, no content is changed. Not walked: the folders of containers, databases, web sites, spools and VM images under `/var`. The job's log says how many. To undo or redo on the new VM: `restorecon -Rv /etc /usr /var /boot` |
| `finalize.agent-cleanup` | removes the copy of the agent that came with the disks: the paths the agent reported and, since the build after release 142, every hcimig log spool the copied system holds, in the places the source's own removal looks (1.6): Linux `/tmp/hcimig`, `/var/tmp/hcimig`, `/root/.cache/hcimig`, `/var/lib/hcimig` (where the service keeps its spool since the build after release 153; its node file there goes by the path the agent reported) and `<home>/.cache/hcimig` for each home in the copy's `/etc/passwd`; Windows `\Windows\System32\config\systemprofile\AppData\Local\hcimig`, `\Windows\Temp\hcimig` and, for each folder in `\Users`, `AppData\Local\hcimig` and `AppData\Local\Temp\hcimig`. In each such folder only its `log-spool-*` folders go (not a link; one marked as a Hyper-V host reader's stays and is named), then the folder when it is empty; anything else in it stays and is named. Each removed path is a line of the record ("agent cleanup: removed …") and counted in its result line. Before, the install run's spool (`/root/.cache/hcimig/log-spool-*`) stayed on the new VM (the lab, release 142). The start line in `rc.local` is taken out also where `/etc/rc.local` is a link to `rc.d/rc.local` (Red Hat / CentOS 5 and 6): the link is followed one step, inside the copied system only, and only to a file named `rc.local`. Windows: also the task file `System32\Tasks\hcimig-agent` and its `TaskCache` keys in the SOFTWARE hive (a temporary backup is used during the edit) | No |
| `finalize.unmount` | unmounts and flushes | |
| `finalize.uefi` | if `EFI/BOOT/BOOTX64.EFI` is missing: copies `bootmgfw.efi`, or the shim with the files of its folder, or `grubx64.efi` with `grub.cfg` there | the added loader stays |
| `finalize.cleanup` | `vgchange -an`, `mdadm --stop` | |
| `finalize.detect` (fact `guest_addrs`) | reads the fixed IPv4 addresses out of the copied system's own settings: on Linux `ifcfg-*` (`IPADDR`), `/etc/network/interfaces`, netplan, NetworkManager connection files and systemd-networkd `.network` files; on Windows the SYSTEM hive (`IPAddress` of an interface with DHCP off; a DHCP address only while its lease has not run out). Reported as `RESULT addrs=`. Only read: used for the address look below when the source itself named no address (a VM read through its platform). Not with `adapt=off` | nothing changed |
| `address.look` | the address look before the start, after the adaptation of a final copy (not for a test copy, not with `address_check=off`): the boot image sends ARP probes (sender address 0.0.0.0, RFC 5227) for each IPv4 address of the source out of the new VM's own network cards: on the matching card where the source said which card holds the address and the new VM has as many cards, else on every card. 3 probes per address, about 1.5 s in all (first guesses, not yet measured on a slow network). No address is set on any card and a probe does not change another machine's ARP table. The answer is `RESULT addr-probe=` in the adaptation log: `clear`, `answered <address>=<MAC address>@<card>`, `not-known` (a card without a link, a card that could not be opened) or `none` (no address known). IPv6 is not looked for. For a new VM whose cards all go to subnets of an SCP tenant, an answer for an address outside those subnets stops nothing. What the manager does with it: section 5, step 9a | nothing changed on the new VM or the source: a few broadcast frames on the new VM's network |

New Linux files get the SELinux label of a neighbouring file. A file that a program of the guest wrote in these steps (the old tools' uninstaller, the package manager, the ramdisk tool) has no label, because the boot image runs without SELinux: where the guest uses SELinux it gets the one the guest's own policy names (`matchpathcon`), or its folder's. Encrypted volumes (BitLocker, LUKS) are
copied as they are and not adapted (`finalize.not-adapted`).

### 4.2a The copied system left as it is (`adapt=off`)

For a destination that is a physical server, and for a system that may be migrated back to where it
came from: what the adaptation adds is for the platform's virtual hardware, and there it is wrong
or not wanted. A migration is left as it is

- when it is set up so, for any destination: "Leave the copied system as it is" on the set-up form
  (More options; off by default, a new VM is adapted), or `adapt=off` through the API or
  `hcimig ctl create --set adapt=off`. A VM that hcimig creates on the platform then keeps its IDE
  disk (the change to a VirtIO disk follows the adaptation's finding);
- by itself, when the destination machine reports that it is a physical machine. `adapt=on` has it
  adapted all the same. A migration that turned software RAID into plain disks (1.3a) is adapted
  also on a physical machine, because the system has to be told about its disks; the platform's
  tools are never placed on a physical machine.

Then, of the table in 4.2, only these are done:

| Step id | Change | Original kept? |
|---|---|---|
| `finalize.partitions` | the partition tables are re-read; `sgdisk -e` moves the backup GPT header to the end of a larger disk | no; it belongs to the disk, not to the system |
| `finalize.agent-cleanup` | only when the source ran hcimig's agent and the migration does not keep it: the system it ran on is mounted and the copy of the agent is removed, as in 4.2 (left in, it would start on the destination and report as the source). Without an agent to remove no file system is opened at all | as in 4.2 |
| `finalize.as-is` | the record's line that says the system was left as it is, and why (chosen, or the destination's maker and model) | |

Nothing else: no driver, no ramdisk, no change to `fstab`, the boot loader's files or device names,
no network setting, no registry change, no first-start script, no tools, no boot entry. With
`adapt=off` the machine's software RAID is copied as it is (a system that is not changed cannot be
told that a set became a plain disk). The finished migration reads "left as it is", not "not
adapted". The copied system must itself have the drivers for the destination's disk controller and
network card: it has them when it goes back to the machine or the platform it came from.

### 4.3 Guest tools and first-start scripts

| | Linux | Windows |
|---|---|---|
| Placed when | tools image present, `guest_tools` on, and a kernel of the system has the VirtIO serial driver (`virtio_console`) | tools image with `VMOptimizationTools.exe` present, `guest_tools` on, and Windows Vista / Server 2008 or later (on XP and Server 2003 nothing is placed for the tools: they are installed by hand) |
| Files | `/var/lib/hcimig-tools/` (installer, packages, `run-once.sh`, `attempts`, `report.conf` 0600, `report.sh` 0700, `hcimig-report` 0700: hcimig's own small program that sends the reports, about 4 MB, removed with them) | `%SystemRoot%\Temp\hcimig-vmtools\`, `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd`, `hcimig-net.cmd`, `report.conf` limited to SYSTEM and Administrators, `hcimig-report.ps1`, `hcimig-report.exe`: hcimig's own small program that sends the reports, about 4 MB, not signed, removed with the folder). `hcimig-run.cmd` installs the VirtIO network driver first when the adaptation put it in (`pnputil` with `%SystemRoot%\Drivers\hcimig-virtio\netkvm\netkvm.inf`; log `%SystemRoot%\Temp\hcimig-net.log`); the driver stays, as a driver installed by hand would. When a card went without its fixed settings, `hcimig-net.cmd` is kept as `hcimig-net-again.cmd` and run once more right after the tools installer, which may have brought the card's driver (it then waits up to 2 minutes for the card). **Both folders are made new and then locked.** During the adaptation, a folder named `hcimig-firstboot` or `hcimig-vmtools` that the copied system already holds in its Temp folder (in any spelling of capitals; a link is removed, never followed) is removed whole before hcimig writes its own: `%SystemRoot%\Temp` is a place where an ordinary user may make folders, and what is run from these two runs as the system account. Still offline, the folders and every file in them get the owner Administrators and rights for SYSTEM and Administrators only, read back afterwards (record: `folder_rights`). At the first start, before anything in them is called, `hcimig-run.cmd` sets the same again: it runs `icacls <folder> /setowner *S-1-5-32-544 /T`, `icacls <folder> /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F` and `icacls <folder>\* /reset /T` on each (owner Administrators; rights for SYSTEM and Administrators only, nothing inherited). When one of these fails, nothing that starts a program or a script from them is run (no tools install, no report, no uninstall of the old tools) and the log says so; the network settings and the other short parts are still run when the rights had been set offline, and are not run when that had failed too. Windows before Vista (no `icacls` with these switches): the offline setting stays, one log line. Vista without a service pack has an `icacls` without these switches, which counts as failed: its tools are to be installed by hand |
| Started by | unit `/etc/systemd/system/hcimig-vmtools.service` and its link, or two `rc.local` lines (SUSE 11 and before: `/etc/init.d/after.local`) marked `# hcimig-vmtools` | service `hcimig-vmtools` (own process, automatic, LocalSystem) running `hcimig-run.cmd` through `cmd.exe`. A script does not answer Windows as a service program does: the System log gets one Error 7009 ("A timeout was reached ... while waiting for the hcimig-vmtools service to connect") for each start the service saw; expected, the script runs on ([after-migration.md](after-migration.md), 5.2) |
| Tries | 3 starts | 5 tries per start, 5 starts |
| Removes itself | unit or lines always; `/var/lib/hcimig-tools` after success only | service and `hcimig-firstboot` always; `hcimig-vmtools` copy after success only |
| Log (stays) | `/var/log/hcimig-vmtools.log` | `%SystemRoot%\Temp\hcimig-vmtools.log`, `%SystemRoot%\Temp\VMOptimizationToolsInstallResult`; `%SystemRoot%\Temp\hcimig-net.log` (written by `hcimig-net.cmd` when it sets the fixed addresses again, and by `hcimig-run.cmd` when it installs the VirtIO network driver) and `%SystemRoot%\Temp\hcimig-disks.log` (written at the first start when the new-disk policy is put back, section 4.2, `finalize.registry`) and `%SystemRoot%\Temp\hcimig-vss.log` (written at the first start when the storage of shadow copies that were not copied is removed, `drop_dead_shadow_storage`, section 4.2): kept as evidence of what the first start did; the check after the cutover and the after-migration guide point to them. Delete them by hand once they are not needed |
| Tools there already (the source ran on HCI) | the installer skips and changes nothing; the step then tells HCI once that the new VM has the tools (their own program, `vtp-sangfor-vmstools-install InstallSuccess`) | the installer runs as usual |
| Changed by the platform's own installer (not hcimig's files) | its service `SangforVMSTool` and its packages; **it disables the `qemu-guest-agent` service where the system has one** (its log: "Detect qemu-guest-agent service may conflict with vmtools, try to disable it"; the package stays installed; seen on Fedora 45, 2026-12-06). Nothing else of it has been listed by us: its log above is the record | its own services and drivers; not listed by us |
| Reports | to the manager's `/api/tools-report` with a per-job code (7 days, at most 40 reports), sent by `hcimig-report`, which brings its own TLS 1.2 and always checks the manager's certificate, so an old system's own programs do not matter. Only where it cannot run: `curl`; `wget` when the system has no curl, or when its curl is too old to check the manager's key and could not agree on an encrypted connection (RHEL/CentOS 6 before 6.7). A report that reached no address (not sent, not refused) is tried again after 10 s and after 30 s more (`retry` in `report.conf`): the platform's tools installer may restart the network just before the last report | the same (`hcimig-report.exe`; where it cannot run, PowerShell, which on a Windows 7 / Server 2008 R2 without updates cannot make the connection) |
| Windows without PowerShell 2.0 (Vista, Server 2008, a Server Core without it) | | `hcimig-report.exe` also writes the report (`hcimig-report.exe self ...`), and `hcimig-report.ps1` is not placed; it reads the system's name and version with `reg query` and the cards' addresses, and changes nothing |
| Read for the report (nothing is changed) | besides the system's name and version: the addresses of every network card (`ip -o addr show`; left out where the system has no `ip` command) | the same from WMI (`Win32_NetworkAdapterConfiguration`, cards with an address) |

The addresses go into the hand-off record of the migration report (the new VM's addresses per card);
the manager keeps the checked list on the job, not the text the system sent.

**Without a tools install** (`guest_tools` off, or nothing to install on this system) a Windows
system that still gets a first-start script, because its fixed IP settings are given back, also gets
`report.conf`, `hcimig-report.ps1` and `hcimig-report.exe` in `%SystemRoot%\Temp\hcimig-firstboot\`. The script sends one
report, `up` ("the system is up", with the system's name, version and card addresses as above), after
its network part and only where the system has PowerShell; the two files leave with the first-start
folder. The manager therefore issues the per-job code at every cutover, not only with a tools install.
The report feeds the check after the cutover (5.3) and changes nothing. Linux gets nothing new: a
Linux system without a tools install has no first-start script and sends no report.

### 4.3a The old platform's tools at the first start (Windows; run on the lab on Windows Server 2016)

VMware Tools can only be uninstalled by a running Windows, so for Windows the removal of
`finalize.oldtools` (4.2) happens in the new VM, never on the source.

| | |
|---|---|
| Placed when | VMware Tools is in the copied system's list of installed programs, `remove_old_tools` is on, Windows Vista / Server 2008 or later, and the system has PowerShell 2.0 or newer (the script is written for 2.0 and is started with Windows PowerShell's own `powershell.exe`, whichever version that is: 2.0 to 5.1; the version it ran under is in the record, `old_tools[].ps`). The test VM of a test start gets it too, so that it behaves as the cutover will |
| Files | `%SystemRoot%\Temp\hcimig-firstboot\hcimig-oldtools.ps1` and `hcimig-oldtools.conf` (the names of the services the adaptation disabled); while it runs, `hcimig-parts-done.flag` there. Its working folder `%SystemRoot%\hcimig-oldtools\`, made by the script and limited to SYSTEM and Administrators with inheritance removed; the permissions are read back before the folder is used, and its files are made new, never written over one that is there (a folder of that name that is already there and belongs to somebody else, or one that anybody else is still allowed into, stops the script, and nothing is changed): `VMwareTools-cached-installer.msi.orig`, `msiexec-uninstall.log`, `started.flag` |
| When | as the LAST part of `hcimig-run.cmd` (service `hcimig-vmtools`, LocalSystem; 4.3): after the fixed IP settings, the platform's tools install and the report `up`. Once. If Windows restarts while it runs, the uninstall is not started a second time: the script only looks whether the product is still installed |
| Looked at first (nothing changed) | (1) the computer's maker and model (WMI): on VMware the tools stay. (2) the drivers of the present, working disk controllers, disks and network cards (`Win32_PnPSignedDriver`): when one is VMware's, the tools stay, because their uninstall would take that driver away. In both cases the services the adaptation disabled get their automatic start back (`sc config <name> start= auto`). (3) another installation that is running: waited for, up to 10 minutes |
| **The cached installer is changed** | Windows keeps the installer of VMware Tools as `%SystemRoot%\Installer\<name>.msi` (named by `LocalPackage` under `HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData\S-1-5-18\Products\<id>\InstallProperties`; used only when it is a plain file in that folder). It is first copied to `%SystemRoot%\hcimig-oldtools\VMwareTools-cached-installer.msi.orig`. Then the rows whose action name starts with `VM_LogStart`, `VM_CheckRequirements`, `VM_UninstGHIRestGuestHandle` or `VM_SendMsiLogToHost` are deleted from its tables `CustomAction`, `InstallExecuteSequence`, `InstallUISequence`, `AdminExecuteSequence`, `AdminUISequence` and `AdvtExecuteSequence` (through Windows Installer's own interface, in one transaction). Why: these actions ask the VMware host a question without looking whether there is one; off VMware they crash, and on some versions of Windows (Server 2019) the whole uninstall then ends with error 1603. The change is made by a PowerShell process of its own, which has ended before the uninstall starts; when another program still holds the file open after two minutes, the uninstall is not started (Windows would use VMware's unchanged second copy under `Common Files\VMware\InstallerCache`, and fail). Where the file cannot be found, copied or changed, the uninstall is tried on it as it is |
| The uninstall | `msiexec /x {product code} /qn /norestart REBOOT=ReallySuppress /L*v %SystemRoot%\hcimig-oldtools\msiexec-uninstall.log`: VMware's own uninstaller. Tried up to 3 times when another installation holds Windows Installer; waited for up to 45 minutes and never stopped half way. **Windows is never restarted by it**: where the uninstaller wants a restart (status 3010), the record says "complete at the next restart of Windows" |
| What stays | whatever VMware's uninstaller leaves (folders, driver entries that still name a driver file; one whose driver is running is marked so): listed in the log, not deleted by hcimig. After a success the working folder is removed with the copy of the installer. After a failure it stays, with the copy and msiexec's log; the product's services stay disabled |
| Network | the addresses of every card are read before and after (WMI). One that is no longer on its card is said in the log and to the manager ("look at the network"); this part sets no address itself |
| Log (stays) | `%SystemRoot%\Temp\hcimig-oldtools.log` |
| Reports | events `old-start`, `old-ok`, `old-left`, `old-failed` to `/api/tools-report` with the job's report code (4.3). They change the product's line in the job's `old_tools` and write trail steps `oldtools.start`, `oldtools.removed`, `oldtools.left`, `oldtools.failed`; nothing else of the job. When no report came 30 minutes after the new VM's start (normal for a VM that cannot reach the manager): `oldtools.not-reported`, and the line says where to look |
| Undo | install VMware Tools again from VMware's installer (in a VM that runs on VMware). After a failed uninstall the changed installer can be put back by copying `VMwareTools-cached-installer.msi.orig` over the file the log names |

### 4.4 The source's tags on the new VM in SCP (`carry_tags`, off by default)

Only with the setting `carry_tags` on (`POST /api/options`; it is off unless someone switches it on),
only for a new VM that goes through SCP, and only after its hand-over ended well:

| Change | When | Stays? | How to see / undo |
|---|---|---|---|
| SCP VM tags named after the source VM's tags (`category=name`, at most 20, each at most 64 characters) are made in SCP where no tag of that name exists in the VM's tenant or the admin project (`POST /janus/20180725/servers/tags`) | step `scp.tags`, after the hand-over | **Yes.** hcimig never deletes a tag | SCP's tag list; delete a tag there when nothing uses it |
| The new VM gets those tags, beside the tags it has: one edit of the VM that sends only `tags` (`PUT /janus/20210725/servers/{id}`); the VM is read back | step `scp.tags` | Yes | the VM's tags in SCP; the job's record names them ("the source's tags were put on the new VM in SCP: ..."); remove them on the VM's page in SCP |

A tag that cannot be made or set is one line in the job's record ("the source's tags were not put on
the new VM in SCP (...)"); the hand-over and the migration are not affected. **These SCP calls are
written from SCP's OpenAPI document and were not run against a real SCP.** SCP may write more than was
asked with any edit of a VM (seen on SCP 6.12 with other edits: the disks' async IO mode `aio=native`);
SCP's own description of the edit is written into the job's record. Nothing is written to a new VM on
HCI, and notes and custom attributes are not written to any destination: they are in the hand-off
record only.

---

## 5. The cutover, step by step

In code order (`internal/manager/manager.go`: `startCutover`, `startCutoverPass`, `startPass`,
`passDone`, `switchDestination`, `sourceOff`, `startDestination`; `scpjob.go`):

| # | Step id | What happens | Reversible? | The source |
|---|---|---|---|---|
| 1 | `cutover.plan` | a planned cutover starts at its time (it is not started if it cannot start within 1 hour of it); a person's Cut over drops the plan | yes | untouched |
| 2 | `cutover.wait-collector` | waits for the VMware collector | yes | untouched |
| 3 | `cutover.compare-first` | the source's change record is not proven yet, or the new VM was restarted from the boot image (or restarted otherwise) and has no record of what is on its disks since, or a cutover tried since the last good copy got through its final copy (given up, gone back from, failed after it), which leaves the new VM no record either: a copy that compares everything runs first, with the source running (no freeze, no pause of writes, nothing shut down); the final copy follows by itself. Before, that last case went straight to the final copy, which compared every disk with the source's writes paused (the lab: 24 GiB, 1 min 46 s paused) | yes | untouched |
| 4 | `cutover.catch-up` | the last copy is old: a normal copy runs first, with the source running | yes | untouched |
| 5 | `tools.load` | the platform's tools image is put in the new VM's CD drive | yes | untouched |
| 6 | `pass.start` | "CUTOVER started: final pass (quiesce source: true/false)". Freeze or quiesced snapshot if chosen. Unreadable source areas refuse the cutover (`source.unreadable`) unless accepted | yes | frozen / snapshot only |
| 6c | `copy.pace`, `copy.wait-turn` on **other** machines | while this final copy reads its source, the other copies from the same platform host or through the same site (collector, link between sites) are paused at a block boundary: their sources end the pass and remove its snapshot or checkpoint as at a normal end, what was written to their new VMs is kept, and no new copy starts from that host or site (not the destination datastore: since 2026-12-11, after release 143, a copy to the same datastore from another host and site starts as usual). Each one's record says "gives way to the cutover of <name>", and at the end "this copy goes on" or "this copy takes its place in the line again (waits for …)". They go on by themselves when this final copy has read its source; their next pass takes a new snapshot or checkpoint and reads what was written since their last good copy (all of the disk where the source keeps no record) | yes: they go on by themselves | **other sources**: one snapshot or checkpoint removed early, a new one at their next pass |
| 6b | `cutover.pause-hold` | a Linux agent with writes paused and "shut down" or "disconnect": one line says whether the pause is kept until the source is off the network, and why (chosen by whom, turned off by whom, or preselected because a database was found / the machine is in an application group). A warning when a database was found and it is not kept | yes: the job setting `pause_hold` | untouched (the pause itself is step 6) |
| 6a | `source.services` | a Windows agent, only when services were named for the machine (`stop_services`): they are stopped on the source before the shadow copy set is taken (section 2.5). One that cannot be stopped ends the cutover here, and what was stopped is started again | yes | the named services are stopped; started again if the cutover does not happen, left stopped after it |
| 7 | `cutover.retry` | a final pass whose reader went away is started again by itself | yes | as in 6 |
| 8 | `finalize.*` | the adaptation (section 4). It cannot be stopped once started | the new VM's disks change; the source is not touched | released at the end |
| 9 | `finalize.not-adapted` | warning: nothing recognised or encrypted | | |
| 9a | `address.look` | the manager reads what the new VM's boot image saw when it asked for the source's IPv4 addresses on the new VM's own network (4.2). Nobody answered: one quiet line, the cutover goes on. It could not be seen (an image from before the look, a card without a link, no address known): the line says why and the cutover goes on as it always did. The source's own card answered and this cutover shuts the source down or disconnects it at step 13: expected, said in one line, and step 14 waits for the source as before. Nothing looks again once the source is off (the boot image ends at the switch, step 10): that the address was free at the start rests on the source's word, and a line at the end of the cutover and the report's "Address free" row say so. **Any other answer (the source is left running on that network, or another machine holds the address): the cutover stops here.** The job is `failed` at `address.look` with `source_hold.why` = `address`; it names the address, the MAC address that answered and whether that is a card of the source. The new VM is not switched and not started, and its boot image keeps running so that it can look again. A person then takes the machine that answers off the network and chooses "Look again and start" (the cutover goes on at step 10 by itself when nobody answers), or uses an override (6.1), or cuts over again. Not held, only said: a job with `address_check=warn`, a new VM that hcimig does not start ("Start the new VM" off, a hand-made destination) | yes: nothing was switched | untouched. A VMware, Hyper-V or SCP VM that was shut down or disconnected before the final copy (step 6) **stays off, or off the network, while the cutover waits**, however long; it is started or connected again (`power.source-on`) only when the cutover is given up (`stop` on the held machine, step `cutover.held`). Letting the cutover go on after hcimig itself put the source back: a new final copy first, with the source off again (`cutover.held`); a domain controller is refused (cut over again). **Read only**: while the cutover waits, about once a minute, and before any release goes on, the source's reader asks its platform what it says of the source now (`source.look` in the reader's record: power state, boot time or uptime, connected cards; nothing is changed). A source started (or connected) outside hcimig is written into the record at once (`cutover.held`, a warning with the time) and is **not** shut down again by hcimig: the cutover waits for a person (cut over again, or shut the source down yourself and start anyway); a domain controller is refused |
| 10 | `boot.switch-to-disk` | the new VM is powered off, its CD emptied, boot from disk, VirtIO or IDE, MACs if kept | if it fails: the job fails and **the source is untouched** | untouched |
| 11 | `cutover.handover`, `scp.place` | SCP only: the new VM is placed in its tenant. If it fails, the new VM is not started; the source is untouched, or, when it was shut down or disconnected before the final copy, stays so until a person chooses ("Hand over again", "Start outside the tenant", or give the cutover up, which brings the source back) | yes | untouched, or as step 1 left it |
| 11a | `scp.tags` | SCP only, and only with the setting `carry_tags` on (default off): the source VM's tags are put on the new VM as SCP tags (section 4.4). If it fails: one line in the record, the cutover goes on | yes (remove the tags in SCP) | untouched |
| 12 | `cleanup.agent` | agent sources with "Remove the agent" on: the agent removes itself, then shuts down or disconnects if chosen | the agent can be installed again | changed only if chosen |
| 13 | `power.source-off` | `shutdown` or `disconnect` as chosen (for a VMware, Hyper-V or SCP VM read without an agent both were done at step 6 already, before the final copy, and this step only records it; `power.source-on` when the cutover then did not happen); `keep` logs a skip with the words "nothing is done to the source"; as a warning when the new VM is started beside the running source (both are then on the network with one name and, where it is fixed, one address). The command line prints the same note before it starts such a cutover. A source that was off already when its final copy was to shut it down: hcimig did not shut it down and never starts it (not when the cutover does not happen, not when going back), and nothing is ordered of it here (before, it was told to shut down "(cutover complete)" and a go-back told its reader to start it); while the cutover waits for a person and before the new VM starts, its platform is asked whether it is still off, as for a source hcimig shut down (read only: one started meanwhile holds the cutover, a domain controller is refused; before, nobody looked and the new VM could be started beside it) | yes (start it / enable the cards) | only as chosen |
| 14 | `power.dest-on` | the new VM is started, after the source said it is off (agent: its reported delay; platform: its word, awaited at most 90 s), unless "Start the new VM" is off. **When the source's platform says the order failed, or says nothing in that time, or an agent told to disconnect never answered, the new VM is not started** (the job stops at `power.source-off`, "the new VM is ready on its own disk but was not started"): the two are never on the network together by hcimig's doing. It starts by itself when the word comes; a person can tell the source again (`source-off`) or start the new VM on their own word (`boot`, recorded as theirs) | yes | |
| 15 | `cutover.final-age` | warning when the new VM is started long after the final copy and the source still reports in | | |
| 16 | `cutover.time` | how long the cutover took | | |
| 16a | `cutover.bitlocker` | a machine read by the agent inside Windows that has BitLocker volumes: one warning that the new VM's copies of those volumes are not encrypted (Windows hands the agent the volumes decrypted) and that BitLocker is to be turned on again in the new VM. A record line only: it changes nothing on the new VM, the source or a platform | | |

Every pass, the final one included, also ends with `pass.done` (its numbers, or why it failed) and,
where they apply: `copy.verify` (a copy that compared every block), `source.written-during` (blocks
written on the running source while it was read; they were sent) and `source.unused-list-wrong` (the
source platform's list of unused areas was wrong; from then on everything is read).

A failed adaptation leaves the job `failed` with "data is complete but adapting the guest failed; see
the log, then run cutover again or boot manually". Nothing was switched, and the source is untouched.

A hand-made ("manual") destination: `boot.switch-to-disk` is skipped and the new VM's boot image is told
to power off; a person switches the VM to its disk. In that case the source is told before the new VM
is switched.

**"Untouched" means**: hcimig sent the source nothing that changes it. Its disks were only read; the
freeze, snapshot or shadow copy of the final pass was released; it keeps running on the network with
the agent still on it.

**How to go back** after a finished cutover: power off the new VM; start the source again (`shutdown`)
or enable its cards (`disconnect`). What the new VM wrote after its start is not on the source.

### 5.1 Calls to your own systems: cutover hooks and notifications

hcimig can call addresses that an admin set (Settings, "Notifications and hooks"). Nothing is called
until an admin sets one. Each call is an HTTPS POST of a JSON document. hcimig runs no script and no
command of yours, on the manager or anywhere else.

**Cutover hooks** are called at three points of a cutover. What a hook then does (a DNS record, a
load balancer, a change ticket) is done by your own automation, with its own rights. It is not a change
made by hcimig, and hcimig's record holds only the call and the answer.

| Step id | When | What hcimig does with the answer | The source |
|---|---|---|---|
| `hook.before-cutover` | when a cutover is asked for, by a person or at its planned time, before step 1 changes anything | only an answer 2xx lets the cutover start. Anything else: it does not start and the person sees the answer; a planned cutover is dropped with the reason (`cutover.plan`) | untouched |
| `hook.before-start` | after step 13, when the new VM is on its own disk and the source was dealt with as chosen, right before step 14. Asked only when hcimig itself starts the new VM | only an answer 2xx lets the new VM start. Anything else: the new VM is **not started** and the machine is held (failed at `hook.before-start`) until a person asks the hook again, or starts the new VM on their own word (job action `boot` with the argument `without-hook`, in the audit record) | as chosen at step 13: a source set to `shutdown` or `disconnect` is already off, or off the network, while the machine is held. **Given up** (`stop` on the held machine, or its application group gives up; since 2026-12-11, after release 145): the source is put back as it was before the cutover, the way going back does it (`power.source-on`: started again, or exactly the cards its reader disconnected connected again; where hcimig cannot, the record says what to do by hand; a source that was off already stays off), and the new VM, already on its own disk, is restarted from the hcimig image (`provision.reimage`; where the platform cannot, the record says to do it first). Before, the record said "Nothing was done to the source" and the source stayed off |
| `hook.after-cutover` | when the cutover is recorded as done | nothing waits for it: it is tried 3 times (at once, after 30 s, after 2 min) and the result is a line in the record | as chosen |

A gate waits 30 s for its answer unless set otherwise (120 s at most). No answer at all (the time is
over, the address cannot be reached, the certificate is not the expected one) stops like a refusal,
unless that hook is set to "on no answer: go on"; the record then says on what ground the cutover went
on. A hook can be called more than once for a machine (asked again by a person, a cutover tried
again): it must give the same answer to the same question.

The document a hook gets names the machine, its wave, the source's addresses and MAC addresses, what
the cutover does to the source, the new VM's id, name and MAC addresses, and the destination.

How to see it: every call is a step `hook.<point>` in the machine's record, with the host that was
called, the HTTP status, how long it took and the first line of the answer. How to undo: remove the hook
(Settings, or `hcimig ctl hooks remove`). What your automation did is undone in your automation.

**Notifications** tell a chat webhook or a mailbox (through your SMTP relay) that something needs a
person. They change nothing anywhere. The kinds: `machine.failed`, `machine.waiting`, `cutover.held`,
`cutover.missed`, `collector.offline`, `source.offline`, `new-vm.silent`, `destination.unusable`,
`handover.failed`, `check.look` (a machine needs a look after its cutover), `check.pending` (a machine
is still not checked, told once), `check.wave-held` (a wave's planned cutovers wait because of such a
machine), and the milestones `cutover.done` and `wave.done`. A machine a person went back for is told
as `machine.failed` with the cause "went back". A message carries the manager's
name, machine names, the wave, one line of text and a link to the console. It carries no machine
address and no password. A notification that cannot be sent is a warning in the manager's log
(`notify.send`) and a line in Settings; it never holds up a copy or a cutover.

### 5.2 The cutover of an application group

An application group is the machines of one service, with a start order (tier 1 starts first). Its
cutover is one order for all of them (`internal/manager/appgroupcut.go`). Each machine still goes
through the steps of the table above and keeps its own record; the group changes **when** three of
them happen, and adds the steps below to each machine's record.

| Step id | What happens | Reversible? | The source |
|---|---|---|---|
| `group.cutover` | the order is taken only when every machine of the group is ready; otherwise nothing is changed and the refusal lists what is missing per machine. Also: a person's choice during a hold ("start the ones that are good", "try again"), in their name | yes | untouched |
| `group.copy-before` | the copy a single cutover runs first (`cutover.catch-up`, `cutover.compare-first`) runs for every machine, with every source running | yes | untouched |
| (steps 6 to 11 of each machine) | the final copies start tier by tier in **reverse** start order: the last tier first, tier 1 last. Final copies read from one source host start 15 seconds apart | yes | as in step 6 |
| `power.source-off` before the final copy | a source that is shut down or disconnected before its final copy (VMware, Hyper-V or SCP VM read without an agent, with that choice) is told so tier by tier in the same reverse order: the sources of a tier are confirmed off before the tier before it is told. A source that does not confirm holds the group | `power.source-on` brings it back | changed only if chosen |
| `group.wait` | the machine's final copy, adaptation and `boot.switch-to-disk` are done. **Its new VM is not started**: it stays switched to its own disk, off, until every machine of the group is that far | yes, see `group.give-up` | as chosen; a Linux agent source that keeps writes paused stays paused only as long as its own guard allows (it lets go by itself after 15 minutes: a long wait is then on a source that writes again, see operations.md 6.1) |
| `group.hold` | a machine failed for good, or the others were not ready within 30 minutes (per group: `hold_after_minutes`). Nothing is started. The group waits for a person with one reason and the choices the manager gives | yes | as it is |
| `group.give-up` | a person gave the cutover up before any new VM was started. Sources that were shut down or disconnected for it are started or connected again (`power.source-on`), in start order, tier 1 first, 90 seconds between tiers. Each new VM that was switched is restarted from the hcimig image, so the next copy sends only what changed. Each machine is left `failed` with that sentence and is cut over again later | this is the way back | back as before the cutover |
| `power.source-off` for the others | when every machine is ready, the sources not told yet are told what was chosen for them, again in reverse start order, each tier confirmed (or waited for at most as a single cutover waits) before the tier before it | as after any cutover | changed only if chosen |
| `group.start` | the new VMs are started tier by tier, tier 1 first (`power.dest-on` in each machine's record) | no: from here on it is a finished cutover | off or disconnected if chosen |
| `group.up` | a machine counts as up: its guest tools answer; or, where no tools are reported, the platform says it runs and the tier's wait is over (2 minutes; per group: `tier_wait_seconds`); a hand-made VM counts after the wait. The record says which. The next tier starts when the tier before is up; after 20 minutes the group is held and names the machine it waits for | | |

**Order of the sources.** With tiers 1 (database), 2 (application), 3 (web): the web servers' sources
go off first, then the application servers', then the database's. The new VMs start in the opposite
order: database, application, web. When a cutover is given up, the sources come back in start order.

**Nothing is done to a source that nobody chose to change.** A group does not add a shutdown or a
disconnect: each machine keeps its own choice (`keep`, `disconnect`, `shutdown`). The cutover dialog of
the group says how many sources stay on the network.

**A hold never starts or stops anything by itself.** "Start the ones that are good" leaves the other
machines out of this cutover: a machine left out stays as it is, or ends its own cutover by itself if
that still runs, and a source that was shut down or disconnected for it before its final copy is put
back by the usual rule of a cutover that did not happen. The choice and the name of who made it are in
the record of the group's cutover and of each machine.

**How to see it**: the group's page (*Waves → Application groups*) shows each machine's part and the
choices made; `hcimig ctl app-group show <name>`; the migration report has a section per group; the
audit record has `app-group.cutover`, `app-group.start-good`, `app-group.retry`, `app-group.give-up`.

---

### 5.3 After the cutover: the check, and going back

After a cutover hcimig checks what it can see of the new VM (docs/operations.md, 8.7a). **The check
changes nothing**: not on the new VM, not on the source, not on a platform.

| Step in the record | What happens | What it changes |
|---|---|---|
| `check.before` | when a cutover starts: one look whether the source's main address accepts a TCP connection (Windows: 3389, 445, 135, 5985, 443, 80; others: 22, 443, 80, 3389, 445). Not with `answer_look` off | nothing: a connection is opened and closed, no data is sent |
| `check.answers` | after the new VM's start: the same look at the same address, up to six times (90 s, 3, 6, 10, 15 and 25 minutes after), at most 8 machines at a time | nothing, as above |
| `check.first-start` | the new system reported from its first start that it is up (4.3) | nothing |
| `check.state` | what the check says changed: checked, needs a look (with why), or "still not checked" told once | nothing on any machine. A notification `check.look` or `check.pending` |
| `check.wave-hold` | the machine's wave was held because it needs a look, or that hold ended (the machine no longer needs a look, a person went back for it, or a person released it: audit `wave.release-hold`) | the planned cutovers left in that wave wait; nothing that runs is stopped |
| `cutover.go-back` | a person ordered **Go back** with the machine's name (6.2) | see below |
| `power.dest-off` | the power-off of the new VM for going back | the new VM is off |

**Going back** is the only part that changes machines, and only on a person's order:

- **New VM**: powered off through its platform (HCI: the VM's power-off; SCP: its stop call). Not a
  shutdown from inside the system. The VM is not deleted, its disks, its settings and its network
  cards are not touched. If the power-off fails, nothing else is done. On a manual destination hcimig
  does nothing to the VM and says so.
- **Source**: only what undoes what this cutover did. A VM shut down through its platform: its reader
  is told to start it (`start-source`). Cards its reader disconnected: the reader connects again
  exactly those cards (`reconnect-source`). A machine with an agent, or one started from the boot
  image, that was shut down or taken off the network: nothing, hcimig cannot reach it; the record says
  what a person must do. A source that was left running: nothing; if hcimig removed itself from it at
  that cutover, the record says so and that it must be installed again before the next copy (the same
  machine enrols as the same source: hardware UUID and system id, or for an older agent its name and
  card). When the reader then says it started the source or connected its cards (`power.source-on`),
  `job.back.source` says that instead of "was told", with the time (`job.back.source_at`).
- **In hcimig**: the job becomes "failed" at the step `cutover.go-back` (not cut over), `job.back`
  records who, when, and what was done to each side; the check and the tools watch of the ended
  cutover are dropped.

How to see it: the steps above in the machine's record, the audit log entry of the action, and
`job.back`. How to undo going back: nothing was deleted. Restart the new VM from the boot image
(`reimage`) and cut over again; the copy compares everything. On Sangfor HCI, `reimage` connects
again the network cards that were left disconnected (a start "with network cards disconnected"): the
boot image reports to the manager over the network (step `provision.reimage`, field `cards_connected`).

## 6. Overrides

### 6.1 The overrides

Every job action is recorded in the audit log as `job.<action>` (target the job id, field `arg`), or
`machines.<action>` when given to several machines at once. Refused calls are recorded too.

| Override | Action / option | What safety it skips | What the operator is told | Recorded |
|---|---|---|---|---|
| Cut over although source areas could not be read | `accept-unreadable` (`yes` / `no`) | the refusal to cut over on unread data: those areas are zeros in the new VM | "the operator chose to cut over although ... could not be read: the new VM has zeros there" | step `source.unreadable` (warning), the job, `cutover-check`, migration report, audit |
| Cut over a domain controller whose source keeps running on the network until after the final copy | `accept-role` `domain-controller` (or `off` to take it back) | the refusal to cut over a domain controller unless its source is shut down, or off the network, before the final copy: the new VM may start with a state the other domain controllers have moved past (USN rollback). Meant for the only domain controller of a domain, or one that no longer replicates | why it is refused and the ways to go on, in the Cut over dialog and in the refusal | step `guest.role-accepted` (warning), the job (`role_ack`), `cutover-check`, migration report, audit |
| Cut over a Windows machine whose last copy read volumes without a shadow copy | `accept-live` `yes` (or `no` to take it back) | the refusal to cut over while the last ordinary copy read a volume while Windows was running, without a shadow copy (none could be made or opened): what was being written then may not fit together on the new VM. Not needed when the machine is copied powered off from the boot image | the volumes and the reason, in the record, the Cut over dialog and the refusal | step `source.vss-accepted` (warning), the job (`shadow_live`, with who and when), `cutover-check` (`live_hold`), migration report, audit. A copy that reads other volumes so asks again |
| Test start of a domain controller's copy | `test-start` `isolated` | the refusal to make a test VM of a domain controller: it is your word that the test VM stays off every network production can reach (hcimig starts it with its cards disconnected) | the reason, in the dialog and in the refusal | step `test.clone` (warning), audit |
| How far the source's change record is trusted | `change-record` `off`, `checked`, `trusted` (or `default`); Settings per kind | `off`: none (every copy compares everything). `checked`: samples are compared. `trusted`: only what the record lists is read; nothing is checked. Only an admin may set `trusted` | the mode on the job and in each pass | `source.record-*`, audit. A record caught wrong is never trusted again (`source.record-missed`, `source.report-wrong`) |
| Start a VM whose SCP hand-over failed | `start-anyway` | placement in the tenant | where it starts, and `cutover.final-age` if the final copy is old | `power.dest-on` (warning), audit |
| Start a VM whose adaptation failed | the API action `boot` (the console shows it only after a good adaptation) | **the adaptation result**: the manager does not check it for this action. It switches the new VM to its disk, starts it if "Start the new VM" is on, and marks the job done. The source is not touched. Nothing else is skipped: the action is refused unless the cutover stopped after a final copy that copied everything (or held the new VM back because the source was not confirmed off); a machine that was only copied, or whose final copy failed, is not switched or started by it | the job's detail | `boot.switch-to-disk`, audit |
| Forced stop | `stop` | none in the data: blocks already written stay. Refused once the adaptation has started. The source releases its snapshot, freeze or shadow copies; if a read hangs, it is released after 20 s anyway. If the source does not confirm within 30 s, the manager closes the pass and says so | "stopped by the operator" | `pass.stop`, audit |
| Restart the new VM from the current boot image | `reimage` | the new VM's in-memory record of its disks: the next copy compares everything once | the build it ran and the new one | `provision.reimage`, audit |
| Resume | `resume` | none; it lifts `pause` | | `job.option`, audit |
| No snapshot | agent flag `--no-snapshot` (Windows) | consistency: live disks are read | "crash-consistent at best" | the agent's flags in its record |
| Freeze off | job option "Hold writes on the source" off | consistency on Linux agent and VMware sources: no freeze, no quiesced snapshot. For every other kind of source the option is always off: hcimig has nothing to pause there, and a request for it is not kept (`job.option` says so) | `pass.start`: "quiesce source: false" | job record, migration report |
| Shadow copy set off | job setting `shadow_set=off`, or agent flag `--no-shadow-set` (Windows agent) | the volumes of one copy are from moments seconds apart, and no application's writer is asked | `source.vss`: "a shadow copy per volume ... seconds apart" | the pass, the job (`shadow`), migration report |
| Services to stop before the final copy | job setting `stop_services` (Windows agent) | none: it adds a stop of the named services on the source (section 2.5) | the cutover dialog and `source.services` | job record, migration report |
| Guest tools off | Settings "Install the HCI tools" off, or `guest_tools=off` | the tools install at first start (Windows still gets the VirtIO driver) | "guest tools: not asked for" | the adaptation log, `api` event |
| Old platform's tools stay | Settings "Remove the old platform's tools after migration" off, or `remove_old_tools=off` | none: the old platform's tools stay in the new VM as they were copied, their services as they were | `RESULT oldtools=off`; the machine's page "Left installed (removal off)"; a line in the report's list of things to do | adaptation log, `api` event |
| Fixed IP settings off | Settings, or `restore_ip=off` | Windows fixed IPv4 settings are not set again | `RESULT network=off` | adaptation log |
| Start a new VM although its source's address answers | `boot` (no arg) on a job whose `source_hold.why` is `address`; console "Start anyway"; `hcimig ctl start-held <job> anyway --yes` | the wait of step 9a: the new VM is switched to its disk and started while the address still answered at the last look. Two machines may then hold one address | the confirmation names the address and the MAC address | `address.look` (warning): "a person started the new VM although ... answers from ...: theirs to have checked", with the age of the final copy; audit |
| Start it with its network cards disconnected | `boot` `cards-off` on the same hold (Sangfor HCI, a VM not handed to SCP; the job's `source_hold.cards_off` says whether it is offered) | none on the network: every card of the new VM is set to disconnected at the switch and read back before the start (`connect=off`); a card that is still connected stops the start. **Changes the new VM**: its cards stay disconnected until a person connects them on the platform | what it does, and to connect the cards afterwards | `address.look` (warning), `boot.switch-to-disk` (field `cards`), the job's detail, audit |
| Address look: said only, or off | job setting `address_check=warn` or `off` (`--address-check`, `--set`); for the whole manager Settings "Look for the source's address before starting a new VM" off (`/api/options` `address_check`). A job's own setting wins | `warn`: the wait of step 9a (the look runs, an answer is a warning line and the new VM is started). `off`: the look itself (no ARP probe is sent) | the cutover dialog's line for a source left running says that the look is off | `address.look` (warning) with `warn`; the `api` event for the Settings switch; the job's settings |
| VirtIO off | `virtio` `off` | the new VM stays on IDE | `job.option` | audit |
| Take over another manager's snapshots | `takeover` (arg: the other manager) | the refusal to touch snapshots another hcimig manager made on this source: this manager's reader may remove them | the job | audit |

### 6.2 Every job action and what it changes

The job actions are `POST /api/jobs/<id>/<action>?arg=...`; several machines at once use
`POST /api/machines/act` with the names in the second column.

| Action | Several machines | What it changes |
|---|---|---|
| `start` | `start` | creates the new VM when hcimig creates it, else starts a copy |
| `provision` | | creates the new VM on the destination |
| `bind` | | makes a reported VM this job's new VM |
| `claim-keep`, `claim-recreate` | | two VMs claimed the job: keep the first, or delete the new VM and create it again |
| `sync` | | one copy; the source is read, nothing else |
| `verify` | `verify` | one copy that re-reads the new VM's disks and compares every block |
| `cutover` | | the cutover (section 5) |
| `cutover-at` | `plan-cutover` | plans the cutover for a time, or `off` |
| `interval` | | the time between automatic copies |
| `source-after` | `source-after` | `keep`, `disconnect`, `shutdown` or empty (nothing chosen: nothing is done). Refused once the cutover has started |
| `virtio` | | `on` or `off` |
| `settings` | `settings` | what hcimig does for this machine from its next copy on: `limit_mbps`, `path`, `freeze`, `start_destination`, `keep_agent`, `keep_mac`, and until the new VM is made `cpus` and `memory_mb`, the size it is made with (a JSON object with only what changes). Refused once the cutover has started; `keep_mac` also for a VM a person made by hand. Nothing on the source or on a platform changes when it is saved: `keep_mac` changes which MAC addresses the new VM gets at the cutover (step `boot.switch-to-disk`, "MACs if kept") |
| `rename` | | the name the new VM will be made with. Only until the new VM exists (also after a failed creation that made none); afterwards the VM is renamed on its platform. Nothing on the source or on a platform changes |
| `accept-unreadable` | | see 6.1 |
| `accept-role` | | see 6.1. Records a person's word with the job; nothing on the source, a platform or the new VM changes when it is given |
| `accept-live` | | see 6.1. Records a person's word (with who and when) with the job; nothing on the source, a platform or the new VM changes when it is given |
| `change-record` | | see 6.1 |
| `stop` | | stops the running copy (6.1) |
| `stop-retry` | | cancels a pending automatic retry |
| `pause`, `resume` | `pause`, `resume` | nothing starts by itself while paused; a running copy is stopped |
| `reimage` | | restarts the new VM from the current boot image. A machine that had failed because its new VM never reported in is waited for again (`provisioned`). Sangfor HCI: network cards left disconnected are connected again first (since 2026-12-11; a warning line in `provision.reimage` names them) |
| `test-start` | | **Source: nothing.** New VM: nothing (the platform reads it to clone it; no copy runs meanwhile). Platform: one more VM, `<new VM>-test`, a full clone with MAC addresses of its own; it is restarted from the boot image, the platform's tools image is put in its CD drive as at a cutover (a Windows system takes its VirtIO disk driver from it), its system is adapted as in 4.2 (without the source's MAC addresses, `restore_ip` off, no tools report code), every card is disconnected (read back) and it is started. Sangfor HCI signed in to; see the operations guide 8.9 |
| `test-end` | | powers the test VM off and removes it (HCI: to its Recycle Bin). Nothing else |
| `takeover` | | see 6.1 |
| `handover` | `handover` | SCP: hand the new VM over again |
| `start-anyway` | `start-anyway` | see 6.1 |
| `set-app-group` | `set-app-group` | puts the machine into an application group (`name` or `name:tier`; `""` takes it out). Nothing is changed on the source or the new VM by this. It decides when the machine's source is told and when its new VM is started in a cutover of the group (section 5.1). Refused while the group is being cut over |
| `set-wave` | `set-wave` | moves the machine into a wave. What is done to its source at the cutover is then the wave's choice where nobody chose for the machine, and follows the wave if an admin changes it (until the cutover starts; the machine's record says so). Out of the wave, that choice ends: nothing is done to the source unless someone chooses again |
| | `set-target` | the target of the machine (destination, datastore, networks, or SCP pool and tenant). Through `PUT /api/jobs/{id}/target?remake=1` (the console: "Make the new VM again with these settings", confirmed by typing the name) the new VM hcimig made is deleted with its disks first: the copies so far are lost, a planned cutover is dropped, and the VM is made again with the new target. If the platform refuses the deletion nothing is changed |
| | `apply-rules` | places the machine again by the mapping rules as they are now, when a person asks: only a machine the rules placed, and only until its new VM is made. Nothing on a platform changes; the new VM is then made in the new place |
| `boot` | | see 6.1. On a cutover that waits because an address answered (step 9a) also `boot` `look`: **source: nothing; new VM: nothing** (its boot image gets the order `addr-probe` and sends the ARP probes of 4.2 again); the cutover goes on at step 10 by itself when nobody answers, and keeps waiting when somebody does, when it could not be seen, or when the boot image does not answer within 60 s (an image from before this order) |
| `source-off` | yes, as chosen for the cutover | for a cutover that holds the new VM back because the source was not confirmed off: tells the source's platform again to shut the source down or disable its cards, waits for its word, then starts the new VM (or holds it again). Not for a source with the agent, which has removed itself by then. Undo: start the source / enable its cards |
| `start-vm` | | starts the new VM of a finished migration |
| `go-back` | | after a finished cutover, with the machine's name as the argument (5.3): powers the new VM off through its platform (it is not deleted, its disks are not touched; if that fails nothing else is done), then tells the source's reader to start the source again, or to connect its cards again, where this cutover had shut it down or disconnected it. What hcimig cannot do for the source it says. The job is then "failed" at `cutover.go-back`. Refused without the name, when the cutover is not done, and when the source is no longer known or is gone from its platform |
| `delete` | `remove` | deletes the job record only. The new VM and the source stay as they are (the manager log names the VM that is left). Refused while a copy runs. With the argument `with-vm` (the console: "Also delete the new VM", never ticked by default) the new VM hcimig made for this machine is deleted on its destination with its disks first, and what reported in as that VM is forgotten; if the VM cannot be deleted the machine is not removed. Never for a finished migration, never on a destination hcimig does not operate, never the source. hcimig cannot undo it: the copy is made again from the start (on HCI and SCP the deleted VM is in the platform's recycle bin for a time, see section 4.1) |

**Planned, not in the code**: "Start from the last copy" (start the new VM itself from what an
earlier copy left, without a final pass). No action does this today; `test-start` starts a clone of
it instead and leaves the new VM as the copy's target.

---

## 7. What hcimig never does

Verified in the code:

- It never stops, disconnects or changes a new VM, and never touches a source, because of what the
  check after a cutover found (5.3). Going back is done only on a person's order with the machine's
  name, and it never deletes the new VM.
- It never deletes a source VM or its disks. The only VM deletion on a source platform is the collector,
  and only when its annotation (Prism: description; SCP: its name `hcimig-collector-...`) says hcimig
  made it.
- It never writes to a source disk. Agents open disks read-only; the boot image as source switches
  disks to read-only in the kernel.
- It never shuts down or disconnects a source unless a person chose `shutdown` or `disconnect`. The
  default is `keep`, and nothing chosen is treated as `keep`.
- It never changes a source's network configuration files. `disconnect` disables cards; it does not
  edit them.
- It never loads a kernel module or a driver on a source.
- It never stops, starts or asks a service, a database or a directory on a source. To say that a
  machine is a domain controller or a database server it reads names (1.2, 2.2, 4.1b).
- The source agent never opens a listening port.
- It never removes a file it did not write: the uninstaller removes only named files and `hcimig*`
  names, and never follows symbolic links.
- It never changes a host name, `/etc/hosts`, `machine-id`, SSH host keys, users, Windows SID, domain
  membership or application configuration in the new VM.
- It never uninstalls, disables or changes the old platform's tools on a source. They are taken out of
  the copy only (4.2 `finalize.oldtools`, 4.3a), so a source that is started again still has them.
- In a new VM it deletes no file, driver or registry entry of another vendor's tools by hand: the
  vendor's own uninstaller or the system's own package manager does the removing. It never removes
  a product that a present disk controller or network card of the machine works with, never a VirtIO
  driver package, and it never restarts Windows for an uninstall.
- It never deletes a new VM, except "recreate" for a claimed VM before the cutover.

---

## 8. How to audit

### 8.1 Where the record is

| Source | What | How to get it |
|---|---|---|
| The trail | every step of every job, per pass, with step ids | machine page "What happened, step by step"; `GET /api/jobs/<id>/trail` |
| Audit log | who did what: actor, action, target, result, address | `<data>/logs/audit.jsonl` (rotated at 20 MB, 10 files); `GET /api/audit` (admin) |
| Job bundle | `steps.txt`, `trail.txt`, `trail.jsonl`, `job.json`, `nodes.json`, `versions.txt`, `os-results.jsonl` | `GET /api/jobs/<id>/bundle` |
| `os-results.jsonl` | one line per machine: platform, route, system, what the adaptation did, tools install, agent install | in the bundles |
| Agent log on the machine | what the agent did, and events not yet sent | `hcimig logs` on the source |
| Migration report | per machine: copies, cutover time, changes in the copied system, what is left | `GET /api/migration-report` (HTML, CSV, `lang=th`) |

### 8.2 Checklist: Linux source

```
systemctl status hcimig-agent
ls -l /usr/local/sbin/hcimig* /var/lib/hcimig /etc/systemd/system/hcimig-agent.service
grep -n '# hcimig-agent' /etc/rc.local /etc/init.d/after.local 2>/dev/null
ls /sys/kernel/tracing/instances/ /sys/kernel/debug/tracing/instances/ 2>/dev/null
findmnt -t tracefs,debugfs
pgrep -a -f 'hcimig thaw-guard'
sudo /usr/local/sbin/hcimig logs
nmcli networking; ip -br link
```

### 8.3 Checklist: Windows source

```
schtasks /Query /TN hcimig-agent /V /FO LIST
dir "%ProgramFiles%\hcimig" "%ProgramData%\hcimig"
icacls "%ProgramData%\hcimig"
vssadmin list shadows
vssadmin list writers
type "%ProgramData%\hcimig\stopped-services.json"
logman query -ets
"%ProgramFiles%\hcimig\hcimig.exe" logs
powershell -c "Get-NetAdapter | Format-Table Name,Status"
```

`icacls` shows only `NT AUTHORITY\SYSTEM:(OI)(CI)(F)` and `BUILTIN\Administrators:(OI)(CI)(F)`, nothing
inherited, and `dir /q "%ProgramData%\hcimig"` shows every file owned by Administrators or SYSTEM (2.1).

### 8.4 Checklist: new VM

Linux:

```
cat /etc/udev/rules.d/70-hcimig-net.rules
ls -l /etc/dracut.conf.d/99-hcimig.conf; grep -n '^MODULES' /etc/initramfs-tools/initramfs.conf
ls /var/lib/hcimig-tools /etc/systemd/system/hcimig-vmtools.service 2>/dev/null
grep -n hcimig /etc/rc.local /etc/rc.d/rc.local /etc/init.d/after.local 2>/dev/null
cat /var/log/hcimig-vmtools.log
rpm -q open-vm-tools 2>/dev/null; dpkg -l open-vm-tools 2>/dev/null   # the old platform's tools
```

Windows:

```
dir %SystemRoot%\System32\config\SYSTEM.hcimig-bak
dir %SystemRoot%\Drivers\hcimig-virtio
dir %SystemRoot%\Temp\hcimig-*
sc query hcimig-vmtools
reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion" /v DevicePath
type %SystemRoot%\Temp\hcimig-oldtools.log
dir %SystemRoot%\hcimig-oldtools
sc qc VMTools
```

### 8.5 Checklist: platforms

- VMware: no snapshot whose name starts with `hcimig-`; CBT on or off as agreed; NICs "Connected".
- Hyper-V: no checkpoint `hcimig-*`; VM Notes; adapters connected.
- Nutanix: no snapshot, image or volume group whose name starts with `hcimig-` (apart from the
  collector VM and its image `hcimig-collector-*` while a collector is deployed); no iSCSI client
  `iqn.2026-12.org.hcimig:...` attached to any volume group; no protection domain whose name starts
  with `hcimig-` once the job is done or deleted (Data Protection > Protection Domains), and the VM in
  no domain again, or still in the one it was in (with "existing": that domain's VMs and schedules as
  before; hcimig's last out-of-band snapshots there expire within 7 days).
- HCI source: CD drive, boot order and memory as before; the boot image file on the datastore.
- Sangfor SCP source: no snapshot whose name starts with `hcimig-`; the VM no longer "Backing up";
  CBT on or off as agreed; the platform's own backup and DR policies unchanged; no VM or image
  `hcimig-collector-*` unless a collector is deployed (a removed one is in SCP's recycle bin until SCP
  empties it).
