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
| Source machine (Linux agent) | private kernel trace instance `instances/hcimig` (write record) | first copy, until the agent stops | No | `ls /sys/kernel/tracing/instances/` | stop the agent; it is removed at close. One that a killed agent, or an agent before its own update, has left goes when an agent starts and when hcimig is removed; by hand `rmdir /sys/kernel/tracing/instances/hcimig`; the record says so (step `track.left`) |
| Source machine (Linux agent) | two options of the copy's own network connection, never of the system: the congestion control BBR instead of the usual one, and a larger send buffer (up to 32 MiB). BBR only when the system lists it already: nothing is loaded | during a copy, only when the link loses packets or is long and sending is the slow part (reference, "Reliability") | No: they end with the connection | the step `disk.send` in the record; `ss -tin` during the copy | nothing to undo |
| Source machine (Linux agent) | file systems frozen (`FIFREEZE`) | final copy only, for its last moment, when "Also pause writes at the end of the final copy" is on (off by default; otherwise nothing is held: `sync`, and what is written meanwhile is read again) | No: thawed when the new VM has every disk stored (before it adapts the system), or by the guard after 60 min. With "Keep writes paused until the source is off the network" (off by default; section 1.5): thawed only when the machine's network cards are down | step `source.freeze` / `source.thaw` | automatic; the guard process thaws if the agent dies |
| Source machine (Windows agent) | program `%ProgramFiles%\hcimig\hcimig.exe`, node file `%ProgramData%\hcimig\node.json` (written again with a new node secret after each copy), scheduled task `hcimig-agent`, log spool; the folder `%ProgramData%\hcimig` made, or set right, with owner Administrators and rights for SYSTEM and Administrators only, and anything in it that hcimig did not make deleted (section 2.1) | install command | No, by default (`cleanup.agent`) | `schtasks /Query /TN hcimig-agent /V /FO LIST` | `& 'C:\Program Files\hcimig\hcimig.exe' agent --uninstall` (PowerShell as Administrator) |
| Source machine (Windows agent) | VSS shadow copies: one set of all volumes, taken at one moment with the applications' VSS writers, backup type "copy" (section 2.3); ETW session `hcimig write tracking` (Windows 7 / 2008 R2: `NT Kernel Logger`, unless another program holds it); test file `write-tracking-test.bin` | each copy; ETW from the first copy until the agent stops | No | `vssadmin list shadows`, `vssadmin list writers`, `logman query -ets` | automatic; leftovers removed at the next copy |
| Source machine (Windows agent) | asked not to go to sleep by itself: a power request of the agent's process (section 2.3) | while a copy runs; after a final copy up to 30 minutes more | No: ends with the copy, or with the agent | step `source.awake`; `powercfg /requests` | automatic |
| Source machine (Windows agent) | services stopped (`source.services`), with the services that depend on them, a domain controller's directory (`NTDS`) last; record `%ProgramData%\hcimig\stopped-services.json` | right before the final copy, **only the services a person named** for this machine (`stop_services`; none by default) | **Yes, after a cutover**: they stay stopped. Started again by hcimig when the cutover does not happen | step `source.services`; `sc query <name>`; the migration report | `net start "<name>"` (the record and the report give the commands) |
| Source machine (Windows agent) | network shut for everything but hcimig (`source.net-shut`): temporary filters of the Windows Filtering Platform in memory, held by a process of hcimig's (section 2.5) | right before the shadow copies of the final copy, **only when the source is to be shut down or taken off the network at the cutover** and its setting `net_shut` says so (section 2.5) | No: the filters end with that process or, once the machine was told to shut down, with Windows | step `source.net-shut`; `netsh wfp show state` lists them as "hcimig: ..." while they exist | nothing to undo; ending hcimig opens the network at once, and so does a restart |
| Source machine (Linux agent) | services stopped (`source.services`), with the units that need them and the sockets, timers and paths that would start them again; record `/var/lib/hcimig/stopped-services.json`; under systemd a temporary timer `hcimig-services-back` until they run again or the new VM took over | for the final copy, when little of it is left to read (before it, where the writes of this machine are not recorded; section 1.5), **only the services a person named** for this machine (`stop_services`; none by default) | **Yes, after a cutover**: they stay stopped. Started again by hcimig when the cutover does not happen. The timer: No | step `source.services`; `systemctl status <name>`; the migration report | `systemctl start <name>`, or `service <name> start` (the record and the report give the commands) |
| Source machine (agent) | network cards disabled, or shut down | cutover, only if chosen | Disabled: yes. Shut down: yes | step `power.source-off` | enable the cards / start the machine |
| Source platform (VMware) | temporary snapshot `hcimig-m<id>-<time>` | each copy of a running VM | No | step `source.snapshot`, vSphere snapshot list | automatic; what vSphere refuses to remove is tried again by itself, also after the cutover (step `source.left`, action `tidy-source`) |
| Source platform (VMware) | free space and capacity of the VM's datastores read; `RefreshDatastore` asked when vCenter's numbers are old (a read: nothing on the datastore changes); hcimig's own snapshot removed early when the datastore runs short | before each snapshot of a running VM, and every few minutes while it is held | No | step `source.space` | nothing to undo; the floor is in Settings |
| Source platform (VMware) | changed-block tracking (CBT) switched on | first copy, unless switched off in Settings | **Yes** | VM option `changeTrackingEnabled` | switch it off in vSphere |
| Source platform (VMware) | changed-block tracking switched off and on again, with a snapshot taken and removed in between | only when a person orders **Reset change tracking** (`reset-tracking`) | On, as before; its record starts anew, so the next backup that uses it reads the whole disks once | step `source.tracking-reset` | nothing to undo |
| Source platform (VMware) | NICs "Connected" off, or guest shutdown / power off | cutover, only if chosen: **before the final copy** | Yes, once the cutover has happened; put back as it was if it does not | step `power.source-off`, `power.source-on` | tick "Connected" again / power on |
| Source platform (VMware) | collector VM and its ISO | only when an operator deploys one | Yes, until removed | VM annotation "hcimig collector" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Hyper-V) | checkpoint per copy, RCT reference points (two of good copies, for a time three, and one of a copy that did not finish), host agent service (task `hcimig-hyperv-host`; it replaces its own program when the manager is updated) | each copy / while the host agent is installed | Checkpoints no; reference points until the job's cutover, or until the job is detached or the host agent removed; left-over points named `hcimig-<job>-<time>` on request (`ctl check --remove-left-over`) | step `source.snapshot`, `source.refpoint` | automatic; **Remove** on the host (`cleanup.host-agent`) |
| Source platform (Hyper-V) | VM Notes text and NICs disconnected from their switch | cutover, only if "disconnect" chosen: **before the final copy** | Yes, once the cutover has happened; connected again and the Notes line removed if it does not | VM Notes; step `power.source-off`, `power.source-on` | reconnect each adapter to the switch named in the Notes |
| Source platform (Hyper-V) | guest shutdown (`Stop-VM`), before the final copy | cutover, only if "shut down" chosen | Yes, once the cutover has happened; started again if it does not | step `power.source-off`, `power.source-on` | start the VM |
| Source platform (Hyper-V) | the VM's automatic start action, only when it is "always start": set to "nothing" (`Set-VM -AutomaticStartAction`), with a line in the VM's notes | with that shutdown | Yes, once the cutover has happened; set back and the line taken out when hcimig starts the VM again | step `power.source-off`, `power.source-on`; the VM's notes | set it to "always start" |
| Source platform (Nutanix) | collector VM `hcimig-collector-xxxx` and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM description "hcimig collector: created by hcimig, safe to delete when no migration is running"; image annotation names hcimig | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Nutanix) | snapshot, then one temporary volume group per disk, opened for an hcimig iSCSI name (or, when iSCSI cannot be used, one temporary image per disk) | each copy | No: removed at the end of each copy | step `source.snapshot`, `source.volume-group`, `source.image` | automatic; names start with `hcimig-` |
| Source platform (Nutanix, **on by default**: the machine's setting "Track changes with a protection domain" = Automatic; proven by a whole migration on one cluster, AOS 7.3) | a protection domain `hcimig-<vm>-m<owner>-pd` holding only this VM, for a VM that is in no protection domain, and its local out-of-band snapshots (kept 7 days by the cluster at most); instead of the plain snapshot each copy reads one of them through temporary volume groups | first copy | **Yes** while the migration runs: the domain and the snapshots of the last copies (at most two); removed when the job is done or deleted, or by the next copy after the setting is switched off. **Until then a protection policy of Prism Central does not take this VM** ("already protected in a legacy PD") | Prism > Data Protection, step `source.snapshot` (`protection_domain`, `pd_snapshot`) | automatic; to not have it at all, set the machine's setting to Off (job param `nutanix_pd=off`) before its first copy; by hand: delete its snapshots, remove the VM from it, delete the domain |
| Source platform (Nutanix, only when the setting is "Also use the VM's existing protection domain"; untested) | for a VM that is already in a protection domain with other VMs: snapshots of this VM alone where the cluster takes them, else hcimig's own local out-of-band snapshots in **that** domain, each of which covers every VM of the domain | each copy | The snapshots of the last copies (at most two) while the migration runs; the last ones expire by themselves after 7 days. Nothing else of the domain changes | Prism > Data Protection > the domain's local snapshots, step `source.snapshot` | automatic; delete hcimig's snapshots by hand only if needed (they are the out-of-band ones taken while the migration ran) |
| Source platform (Nutanix; untested on a real cluster) | network cards disconnected, or guest shutdown / power off | cutover, only if chosen: **before the final copy** | Yes, once the cutover has happened; put back as it was if it does not | step `power.source-off`, `power.source-on` | connect the cards again in Prism / power on |
| Source platform (HCI source, run on HCI 6.12 only) | CD drive set to the boot image, boot order CD first, memory 2048 MB if the VM has less than 1536 MB, VM powered on | start of the migration of a powered-off VM | No: put back when the job is done or deleted (`hci-source.restore`). The image file stays on the datastore | the job's list of changes | automatic; by hand from the recorded original values |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | temporary snapshot `hcimig-m<id>-<time>`; the VM locked "for backup" (shown as "Backing up"); a read-only port on a cluster node for each disk the job copies, while that disk is read (at most 4 at one time) | each copy, also of a running VM | No: ports closed, lock ended and snapshot removed at the end of the pass. The lock ends by itself within 5 minutes after a reader that died | step `source.snapshot`, `source.snapshot-remove`; SCP's operation log | automatic; a leftover snapshot is removed by the next copy, or delete it by name in SCP |
| Source platform (Sangfor SCP source) | free space and size of the VM's datastores read from SCP's list; hcimig's own snapshot removed early when a datastore runs short | before each snapshot of a running VM, and every few minutes while it is held | No | step `source.space` | nothing to undo; the floor is in Settings |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | changed-block tracking (CBT) switched on for the VM | first copy, unless switched off in Settings; never when it is already on | **Yes** | SCP: the VM's CBT state | switch it off in SCP when no backup product uses it |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | "Connect" off on every network card (an edit of the VM through SCP: **with it SCP also wrote the async IO mode `aio=native` into the disks' settings** of a VM that had been made on the HCI side), or guest shutdown | cutover, only if chosen: **before the final copy** | Yes, once the cutover has happened; connected or started again if it does not. The IO mode stays | step `power.source-off` (it quotes SCP's own list of what the edit changed), `power.source-on` | tick "Connect" again / power on |
| Source platform (Sangfor SCP collector, untested) | collector VM `hcimig-collector-xxxx` (admin project, chosen resource pool) and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM and image description "hcimig collector: created by hcimig, safe to delete when no migration runs" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`): the VM goes to SCP's recycle bin |
| New VM | created on the destination; its disks receive the copy | set-up | Yes (it is the result) | the job | delete it on the destination |
| New VM | zeros written to blocks of a new disk that hold something although nothing was copied there (the disks of a VM hcimig made are read through once, while the first copies run) | from the first copy on, only when such a block is found | Yes | step `disk.hash` in the new VM's record: "N of them were not empty" | nothing to undo: the source has zeros there |
| New VM | adaptation of the copied system (`finalize.*`) | cutover, after the final copy | Yes | step ids in section 4 | section 4, per change |
| New VM | the OLD platform's guest tools taken out of the copied system (`finalize.oldtools`, 4.2 and 4.3a): on Linux VMware's and Microsoft's own packages by the system's own `rpm` / `dpkg`, a tar install of VMware Tools by its own uninstaller; on Windows VMware Tools by VMware's own uninstaller, after its cached installer file was changed. Never on the source | Linux: cutover, in the adaptation. Windows: the new VM's first start, as the last part of the one-time script | Yes (they are gone from the new VM; the source keeps them) | steps `finalize.oldtools`, `oldtools.*`; the machine's page "Old platform tools"; the migration report; `%SystemRoot%\Temp\hcimig-oldtools.log` | install them again in the new VM if wanted. To keep them: Settings "Remove the old platform's tools after migration" off, or `remove_old_tools=off`, before the cutover |
| New VM's network | ARP probes (sender address 0.0.0.0) for the source's IPv4 addresses, sent by the boot image in the new VM; when one answers the cutover waits and the new VM is not started | cutover, after the adaptation, before the switch; again when a person chooses "Look again and start". Not with `address_check=off` | No: a few broadcast frames, nothing is configured | step `address.look`, `RESULT addr-probe=` in the adaptation log | nothing to undo |
| New VM | every network card disconnected at its start | only when a person chooses "Start without the network" for a cutover that waits because the source's address answered (Sangfor HCI), or because its source is not known to be off (Sangfor HCI, also through SCP) | **Yes**, until connected: by itself when the source a cutover waits for is off, otherwise by a person ("Connect the network") | step `address.look`, `boot.switch-to-disk` (field `cards`), `power.dest-net` (which cards, connected or disconnected), the job's `vm_cards_off` | "Connect the network" on the machine's page, `hcimig ctl start-held <job> connect --yes`, or on the platform; only cards that hcimig disconnected are connected again. A restart from the hcimig image (`reimage`) connects them too |
| New VM | its disks looked at, read-only, to say what the system is used for (a domain controller, a database server): switched to read-only, mounted without journal replay, released (4.1b) | after a copy of a source read through its platform: the first, then at most once a day; never before a cutover | No | step `guest.look` in the new VM's record, `guest.roles` in the job's | nothing to undo: nothing is written |
| Source machine (agent) | **read only**: the names of database units and processes (Linux), `ProductType` and the names and `Start` value of nine kinds of service key (Windows) (1.2, 2.2) | with each report of the machine | No: nothing is left | the job's `guest_roles`, step `guest.roles` | nothing to undo |
| New VM | a virtual TPM 2.0 of its own (section 4.1) | creation, when the source has a TPM or the machine's setting says on | Yes | the platform's VM settings ("Enable TPM 2.0"), the record | turn it off with the VM powered off |
| Destination platform (HCI) | boot image file on the datastore (the manager's own is found by its exact file name and, when HCI lists a size, by its size: a file whose name differs only in letter case is left alone and the manager uploads its own; a file of the exact name with another listed size is not used, and making a new VM fails with that reason until a person deletes or renames the file); VM switched to its disk; tools image loaded | set-up / cutover | Image: yes | step `boot.switch-to-disk`, `tools.load` | delete the image when no VM uses it |
| Manager | job record, trail, audit log `logs/audit.jsonl` | always | Yes | console, `/api/audit`, bundle | not undone: it is the audit trail |

---

## 1. Linux agent source

### 1.1 Install

The install command shown under "Add a machine" downloads the program as `hcimig-agent` into the current
folder with `curl`, or with `wget` where that fails (a standard Debian has no curl), either of which accepts
only the manager's key, runs it as root (`sudo` where there is one) and
deletes the file when it ends. The file stays when the server refused to run it (a folder mounted `noexec`,
`fapolicyd`, KYSEC: operations guide, 12.3); hcimig changes none of these controls. The longer command under *Older Linux* downloads it as `hcimig` with `curl` (with `wget` when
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
| Node file | `/var/lib/hcimig/node.json` | dir 0700, file 0600 | JSON: the manager URL with its certificate pin (`#sha256=`), the node id, the node secret, the name, and the machine it was given on (hardware UUID, addresses of the network cards). Until the manager has accepted the agent's registration, nothing else is sent to it with this id and secret. On another machine with a copy of these disks an install does not take them over, and a removal by hand does not report as this machine. The install code is never written to disk. After each copy of this machine ends, the manager gives the agent a new node secret, and the agent writes the file again with it (same place, same mode, through a temporary file and a rename) before it uses it; the copy of the file that went to the new VM with the disks then no longer works. When the file cannot be written, the agent keeps the secret it has. An agent of a build before this behaviour keeps its secret until it updates itself. Record: `node.rekeyed` in the manager's audit, `enroll.rekeyed` in the agent's log While this machine's writes are paused for a cutover the new secret waits: the file is written when the writes go on, and not at all when the agent is removed then (the manager ends the old secret with the cutover). |
| Service with systemd | `/etc/systemd/system/hcimig-agent.service` (0644), link in `multi-user.target.wants` | | `Restart=on-failure`, `RestartSec=10`, `RestartPreventExitStatus=3`, `SuccessExitStatus=130`, `RestartForceExitStatus=130`, after `network-online.target`. The description says how to remove it. Then `systemctl daemon-reload`, `enable`, `restart` |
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
  `state.json`, `agent.log` (rotated `agent.log.1`, `.2`). Secrets are masked before writing. The
  install run takes its own spool away again, and the `hcimig` folder when it is empty, once the service
  has reached the manager. When the service did not, the spool stays and the run says where it is.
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
  (PostgreSQL, MySQL / MariaDB, MongoDB, Oracle) or runs etcd. For that it **reads**: the names of the links
  under `/etc/systemd/system/*.wants/` and `*.requires/`, the names of the start links in
  `/etc/rc[2-5].d/` (and `/etc/rc.d/rc[2-5].d/`), each process's name in `/proc/<pid>/comm`
  (of PostgreSQL's processes also `/proc/<pid>/cmdline`, which says whether one replicates), whether
  `/etc/oratab` has a line that names a database, and whether `/etc/mongod.conf` names a replica set. Nothing is started, stopped, written or
  asked of the database. Only names of those kinds leave the machine. What the manager does with
  it: [after-migration.md](after-migration.md), section 13.
- It also says what runs now and does not start again by itself after a restart (after-migration.md, section 13.8). For
  that it asks systemd about the units behind the ports the machine serves (`systemctl show`), and **reads**
  `/etc/fstab`, `/proc/self/mountinfo` and the names of the mount units, Docker's settings (`/etc/docker/daemon.json`),
  of each container the files `config.v2.json` and `hostconfig.json` (its name, image, labels, state and restart policy
  are taken, its environment variables are not), and the units, init scripts and cron files, to see whether one of them
  starts a container. Nothing is enabled, started or written.

### 1.3 Copy

| Part | What happens | Step |
|---|---|---|
| Priority | Since 2026-12-21: the agent runs below the machine's own programs, so the applications come first and a copy goes slower while the machine is busy. Every thread of the agent gets `nice` 10 and the lowest best-effort disk priority (`ioprio_set`, best effort level 7; not "idle", which a busy disk could hold up for good), set again every 15 s for threads made since. Two threads keep the priority the agent was started with (since 2026-12-24): the one that reads the write record, which came too late on a machine whose CPUs are all busy, so that the record was lost, and the one that makes the small reads of the next row, which measures how long the disk takes. A final (cutover) copy runs at normal priority, as the applications wait for it, and the agent goes back down afterwards; where going back up is not allowed (no `CAP_SYS_NICE`), the final copy stays low and the log says so. Since 2026-12-23 every copy of a machine runs at normal priority when its setting **Copy priority on the source** is Normal (job setting `copy_priority=normal`; default low; an older agent stays low). Not on a machine started from the hcimig boot image. Nothing outside the agent's own process is changed | `priority` |
| How much is read at once | Since 2026-12-24 (before: 4 to 8 reads of 1 MiB at once, by the number of CPUs). Of the kernel's disk schedulers only `cfq` (kernel 2.6.32) follows a best-effort disk priority, so the agent measures instead. A copy at low priority begins with one read of 128 KiB at a time, takes one step more while that brings at least a tenth more data (larger reads, then up to 16 of 1 MiB at once), and reads 4 KiB up to ten times a second to see how long the machine's own programs wait for the disk: beside its own reads, and every 30 s for a moment without them. When such a small read takes clearly longer than without the copy (1 ms more on a quick disk; 5 ms, or as long again up to 10 ms, on one that needs 2 ms or more by itself), the copy asks for half as much at once. Since 2026-12-25 it first makes sure that it is the cause: it stands still for twelve small reads and asks for twelve more right after, beside its own. When they take as long without it, it changes nothing: storage that other machines use too is slow by itself now and then. And with one read at a time it goes by what it has measured: how much reads of 128 KiB, 256 KiB, 512 KiB and 1 MiB bring, and how long each holds the disk. It takes the size, and where needed a rest after each read (at the most three times as long as the read took), that brings the most for what the others wait. When the disk suddenly brings half or twice as much, because somebody else has come or gone, it measures them again. (The release before always went down to 128 KiB. Where every request costs a fixed time, such a read holds the disk nearly as long as one of 1 MiB and brings a fraction: 7 MB/s were copied from a disk that gave 95.) It keeps a quarter of the best speed that it had on the disk, unless small reads wait more than 20 ms longer because of it (4 ms on a quick disk). It reads the kernel's counters (`/sys/block/<disk>/stat`), for which it lets its own reads end once a second, and while they show no other program at the disk it holds nothing back. Since 2026-12-25 it minds the machine's **writes**, too, which small reads say nothing about: a disk scheduler may serve every read at once and let writes wait (kernel 4.12 with `cfq`, a disk that takes one request at a time, an older release: a flushed write of 4 KiB took more than six minutes beside the copy). The same counters say how many writes are done, how long they took and how many wait. Some seconds into a copy, then less and less often down to every 30 s, and as soon as writes take much longer than before, the copy stands still for a quarter of a second (up to a second where few writes are done in that). When the writes come at least twice as fast then, or are done in half the time, and one of them waits clearly longer because of the copy (as much as a small read may, on top of what small reads wait beside it), and again half a second later, the copy gives way to them: fewer reads at once, and a break after each stretch of reading, as long as the reading, then 3, 7 and 15 times as long, until the writes come about as fast as without it. It keeps a quarter of its best speed there, too, unless one write waits more than 20 ms longer because of it; then a sixteenth of the disk's time. It tries shorter breaks again after 10 s, or after up to a minute where that was too much before. Where the writes come no faster without the copy, the storage is slow for everybody: the copy keeps a quarter of the time, and its record says so. The line in the record that says that the copy gives way also says how fast it goes then, how long the rest of the disk takes at that speed (from ten minutes on), and that the machine's setting `copy_priority=normal` ends it. A final copy, a copy that pauses the writes, a copy at normal priority and a machine started from the boot image only look for the most data: 4 to 8 reads at once, more where that brings more. In a final copy that goes by the write record up to four disks are read side by side, and these reads are for all of them together. Nothing is written or set for this | `disk.send` (`reads_at_once`, `gave_way_s`; `writes_held_up`: how many times faster the writes came without the copy, at the most; `disk_share_pct`: the copy's part of the disk's time at the end) |
| When memory runs out | Since 2026-12-24: the agent asks the kernel to end it before any other program when the machine runs out of memory (`/proc/self/oom_score_adj` 1000, its own process only), so that it is not the database that goes. The small process that lets paused writes go on again (`thaw-guard`) asks for the opposite (-1000). The service starts the agent again, and the copy goes on | `priority` (debug, only when it could not be set) |
| Reading | Disks are opened read-only (`O_RDONLY`, `O_DIRECT` with a buffered fallback). The inventory reads `/sys`, `/proc` and files in `/etc`, among them which TCP ports programs serve to other machines (`/proc/net/tcp`; the names from `/proc/<pid>/fd`, read only when a listener is new); while no copy runs the agent reads it again every 5 minutes (less often on a machine where that takes long) and sends it to the manager only when something changed, for example a RAID set that lost a member or a disk that was added. Since 2026-12-24 the hidden second path of an NVMe disk is not listed, and a device that only shows what lies on listed disks is not copied a second time: one that the kernel links to them (bcache, DRBD), and a backup agent's snapshot (no hardware behind it, as large as a listed disk, partition or volume, the same data in its first MiB, and nothing of the machine on it). The machine's notes name it. A SAN disk that the system's multipath service has put together is one disk, `mapper/mpatha`, read and recorded through that device; its paths are not listed. Nothing is written to the disks | `source.open`, `inventory` |
| Write record | A private trace instance `instances/hcimig` (mode 0700) is made under `/sys/kernel/tracing` or `/sys/kernel/debug/tracing`. If neither is mounted, tracefs (or debugfs) is mounted there and unmounted at close. Events `block/block_bio_queue` and `block/block_rq_complete`, reads filtered out; on a disk of a software RAID 0 or linear set also `block/block_bio_remap`, for what that set hands on to it (since 2026-12-24); buffer 8 MiB for each CPU, less where all together would take more than 1/256 of the memory or 1/32 of what is free, and never less than 1 MiB (until 2026-12-24: 64 MiB shared by all CPUs). After a burst of writes that it did not hold, that pass compares the disk in full and the buffer is made up to four times as large, 32 MiB for each CPU and 1/64 of the memory at the most. No kernel module is loaded and no other program is started. A self-test writes a marker to `trace_marker`. What was written is kept in areas of 4 KiB (since 2026-12-24; 64 KiB before), in the agent's memory: at most 128 MiB for all disks together, or a 64th of the machine's memory when that is less. Where that is not enough the areas get twice as large, again and again until it is. With many disks it can be more: each disk may have up to 21 MiB in any case. Since 2026-12-24 a discard is not taken for a write: what a mounted file system gives up (`fstrim`, which most distributions run once a week, or the mount option `discard`) is not read again by the next copy. This holds for ext4, XFS, Btrfs and F2FS on a partition, on a plain (linear) LVM volume and on a RAID 1, with kernel 4.8 or later. To know where they lie, the agent reads `/sys/fs` and `/sys/class/block` and, for LVM, asks the device mapper for its tables (`/dev/mapper/control`, as `dmsetup table` does; never for that of an encrypted device). A discard anywhere else counts as a write, as before. At such a place the new VM keeps what it held until then; no file has it. A leftover instance from a crash is removed at the next start. Needs root and a kernel with trace instances (3.10 or later) | `source.record-*` |
| Free space | Since 2026-12-24. What is free in a mounted file system is not read, and the new VM has zeros there (before, all of it was copied, with every deleted file that still lay in it). The agent asks for it after the write record was cut: XFS and ext4 with `FS_IOC_GETFSMAP` (kernel 4.12 or later), Btrfs with `BTRFS_IOC_FS_INFO`, `BTRFS_IOC_DEV_INFO`, `BTRFS_IOC_SPACE_INFO` and `BTRFS_IOC_TREE_SEARCH_V2`. These calls only read. XFS is asked by a thread of the agent that has laid down `CAP_SYS_ADMIN`, because it then answers from its own list of free places. Each of these file systems is written out (`syncfs`) before and after the question, as `sync` does. Of a swap partition in use (`/proc/swaps`) only the first 64 KiB are read. Where all this lies is read from `/proc/self/mountinfo`, `/sys/fs` and `/sys/class/block`, for LVM as for the write record. Only whole blocks of 1 MiB are left out, on a partition, a plain (linear) LVM volume or a RAID 1. What the write record names is read all the same, so nothing is missing that was taken into use since; a final copy leaves free space out only when it reads whole disks and the writes of every disk are recorded, and a copy that pauses the writes from its start reads everything. A file system that is mounted read-only, has found errors in itself or does not answer within 2 minutes is read whole, and so is a Btrfs with RAID 5 or 6 (its parity covers what is free as well) | a line for each file system in the copy's log, `disk.send` (`fs_free_bytes`) |
| Flush | Every copy that does not freeze, the final one included: one `sync`, so what Linux still holds in memory is on the disks before they are read, and one more before the end of a final copy. Nobody is stopped from writing; a `sync` that takes longer than a minute (20 s at the end of a final copy) is not waited for. What the services stopped for a final copy left in memory is waited for longer, up to 10 minutes: each file system on a disk is then written out by itself (`syncfs`), so a network mount whose server does not answer does not hold that up (where one cannot be written out by itself, as with Btrfs, everything is, with `sync`). When it is not done by then the copy goes on, and the check after the cutover asks for a look at the files that these services wrote last. This is the default for a Linux agent since 2026-12-09 |
| One moment | Every final copy of a running Linux machine, since 2026-12-24. While the copy reads, programs go on writing, so its parts are of different moments. At its end the areas written meanwhile are read again, then the ones written during that, in ever shorter rounds; the last ones are kept in the agent's memory (at most 1/16 of what is free, 16 to 256 MiB) and sent when they fit together. The copy then shows every disk as it was at one moment, as after a power cut. Only a copy that is exactly of one moment counts: also parts a few milliseconds apart can hold a state the disks never had. It is looked for up to 10 seconds, and up to a minute while its rounds take no more than half a second (three longer ones in a row end that). A machine that writes to the same places without a break, or faster than it can be read, does not get there: the final copy ends **without being used**, nothing is adapted or switched and the source goes on. Nothing is written on the source for this, and no program waits. Before that date the final copy read each place once: file systems and databases on the new VM could be damaged without saying so (measured: with 40 s of reading under load, 0 of 9 ext4 copies were whole; with the rounds every one was) | `source.moment` |
| Freeze | Only at the end of the final copy, and only when "Also pause writes at the end of the final copy" is switched on (off by default for a Linux agent since 2026-12-09). Since 2026-12-24 it begins when 4 MiB or less is left to read again, or when what is left no longer gets less, and ends when that is read: usually seconds or less. Where the kernel does not record the writes (no trace instances, a disk it has no event for) it lasts for the whole final copy, as before. `sync`, then `FIFREEZE` on ext2/3/4, xfs, btrfs, reiserfs, jfs and f2fs mounts backed by `/dev`, deepest first, `/` last. Nothing is frozen before the guard process `hcimig thaw-guard <minutes> <mounts>` has said that it is there (it is waited for for up to 2 minutes, which a machine with loaded storage can need to start a program; without it the final copy ends with an error); it thaws them if the agent dies, or after `--freeze-max` (60 minutes by default; an installed agent keeps the value it was installed with since 2026-12-25). A freeze that is to last for the whole final copy is not begun when every copy of the machine after the first took longer than that: the cutover is refused before anything is frozen, unless a person says to try it (section 6.1; since 2026-12-25). It does so too when systemd ends the rest of the agent's service at that moment (until 2026-12-24 that ended the guard as well, and all but the first file systems stayed frozen; proven with a real systemd and 8 file systems). During the pause the list of what is frozen stands in `/run/hcimig-paused`; if the agent and its guard are killed together, the agent's next start (10 s later) thaws them and its log says so. A final copy that the guard cut short this way is **not used**: the pass ends with an error before the new VM adapts anything ("released by the freeze time limit"), nothing is switched, and the cutover has to be started again (what was read after the thaw is not from one moment; built 2026-12-05, tested on the engine with a stand-in, not yet with a real freeze that ran out). Thawed when the new VM has confirmed every disk as written and synced | `source.freeze`, `source.thaw` |

The freeze is held only while the final copy reads the disks, and since 2026-12-24 only for the last of
that. When the last places are read, or (where it lasts for the whole copy) as soon as the new VM has
confirmed every disk as written and synced, the agent thaws the file systems; the adaptation of the new VM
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
anyone over the network after the final copy is missing on the new VM. What it does not give: what a
program confirms from its memory and writes later (Redis as shipped) is on no copy, unless that service is
stopped for the final copy. And requests that reached the source during the pause wait in memory and are
written on the source at the thaw, unanswered (the cards are down by then); they are not on the new VM,
and whoever sent them got no answer.

**Preselected for databases and application groups**. When nobody has chosen,
`pause_hold` is on for a machine where it fits (a Linux agent on its own system, "Also pause writes"
ticked, the source to be shut down or taken off the network) **and** a database was found on it
(PostgreSQL, MariaDB/MySQL, Oracle, MongoDB, SQL Server) or it is in an application group. Reason: a lab
run showed such a source going on for 40 to 90 seconds after its final copy, and what it
wrote then was not on the new VM. The cutover dialog shows the box ticked and says why; it can be
unticked. A person's choice is kept with who made it and when, and an explicit "off" stays off (also for
jobs that had an explicit value before). The record line `cutover.pause-hold` at the start of the
cutover says which applies. The alternative not taken: keep it off by default and only warn. Whenever a
source ran on after its final copy without the pause kept, the record and the report say for about how
long and that what was written in that time is not on the new VM: from the thaw, or on Windows from the
moment its first shadow copy was made, until nobody answered at its address any more. Where nothing
could be looked at, it is "at least" until the machine said that it begins to shut down. For a database
with "shut down" or "disconnect" it is a warning-level row.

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
seconds for each answer; before 2026-12-24, when the pause lasted for as long as the final copy read):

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
the applications before the cutover, or keep the pause (the final copy of a Linux machine is of one moment
without it too). The kept pause loses nothing that was confirmed,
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
- Not asked while the copies of its machine go by the record of writes the agent holds in its memory (it
  ends with the program): the update is made after the cutover, before a verify, or when a person orders it
  (*Update now*, `hcimig ctl update-agent`).
- The agent downloads `/dl/auto?...` from its manager over the pinned connection into
  `/usr/local/sbin/hcimig.new` (0755, at most 512 MB), runs it once to check its version, and renames it
  over the program. It exits with code 4 and the service starts the new program.
- Trail: `agent.update`, `agent.updated`, `agent.update-failed`.

### 1.5 Cutover

Nothing is done to the source unless a person chose it ("The source at cutover"):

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
released all the same and the record says "the source could not be taken off the network".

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

**Services to stop for the final copy** (job setting `stop_services`; empty by default). A pause of the
writes leaves a database in the state of a power cut; a service that was stopped has closed its data. A
person names the services, as `systemctl` shows them (`postgresql@14-main`, `tomcat`; `.service` can be left
out). The cutover dialog offers the services that write to this machine's disks, with about how much,
whatever product they are: that is read from `/proc/<pid>/io` and `/proc/<pid>/cgroup`, and no program is
asked anything. Nothing is ever stopped because hcimig found it.

| When | What the agent does on the source | Step |
|---|---|---|
| Little of the final copy is left to read, what was read has arrived on the new VM, and it is this machine's turn in its application group. Before the copy reads anything instead, as soon as the new VM has answered on the data connection: when the writes to one of its disks are not recorded, and when that record failed in the final copy before this one | With systemd: `systemctl show` says what goes down with a named service (what requires it, is bound to it or is part of it) and what would start it again (its sockets, timers and paths). These are stopped first, then the service (`systemctl stop`). Without systemd: `/etc/init.d/<name> stop`, or `stop <name>` for an Upstart job. Each name is written to `/var/lib/hcimig/stopped-services.json` (0600) before it is stopped, and one that cannot be written there is not stopped. All of them together have 15 minutes. Meanwhile the copy goes on sending what is written, also what a database writes out at its end. When the last one has ended, everything is flushed to the disks and read once more: the moment that the new VM gets lies after that, within a pause of the writes when that was chosen | `source.services`, then `source.moment` |
| A service cannot be stopped, or it is refused | **The final copy is not made**, and what was stopped is started again. Refused before anything is touched, and before the copy reads anything: a name the machine does not have; a unit that could not be started again (masked, temporary) or that systemd does not let be stopped by hand (`RefuseManualStop`); one whose stop would take hcimig, D-Bus, a part of systemd or a mounted file system down with it | `source.services` (failed) |
| systemd had to end a service by force | The copy goes on, and the record warns that its data may not be closed | `source.services` (warning) |
| The final copy fails or is stopped, or the agent ends in the middle of it | The services are started again at once: sockets first, then the last one stopped first. When the agent was killed, its next start does it, also after a restart of the machine; under systemd a temporary timer `hcimig-services-back` (`systemd-run`; removed when the services run again or the new VM took over) does it within about four minutes when the agent does not come back. An init script is always started again, whatever its `status` said | `source.services` |
| The new VM starts, with a copy of this record on its disks | The record names the machine it was made on (hardware UUID, addresses of the network cards). The adaptation takes it out of the new VM, also when the agent is kept (4.2). An agent that still finds the record of another machine (not this hardware UUID, and none of these cards) removes it and starts nothing because of it. When that is not certain, for example after a new mainboard, it starts the services at once, and the manager is told once it has accepted the agent's registration | `source.services`, in that machine's own log |
| The final copy is good | As on Windows (2.5): the services stay stopped while the cutover goes on, are started when it does not happen, or when no manager was heard for 15 minutes and none had said that the new VM is about to be started, and stay stopped once the new VM took over | `source.services` |

Tested in a container with systemd; not run on the lab.

### 1.6 After the job

With "Remove the agent after cutover" on (the default), the manager sends `uninstall`
(step `cleanup.agent`). The agent waits up to one minute for a running copy, otherwise refuses. It
removes:

- in the spool directory, only `events.jsonl[.N]`, `state.json[.tmp]` and `agent.log[.N]`; other files
  are kept and reported;
- since 2026-12-11 (after release 141), every log spool folder of hcimig on the machine, not only the
  running agent's own: `hcimig/log-spool-*` under the temp folder, `/tmp`, `/var/tmp`, `/root/.cache`,
  `log-spool-*` in `/var/lib/hcimig` (and that folder when it is empty), and the cache folder of the user who ran the install (the install run keeps its own spool there; since
  2026-12-25 it removes that itself, 1.1). A spool that a running reader of this machine uses is kept and named. The
  service is stopped before the folders are removed, so its last line cannot create one again. The
  result line says "removed (N removed, nothing of hcimig's left)" or "partial" with what is left and
  why;
- the service: `systemctl disable`, the unit, `daemon-reload`, and lines ending `# hcimig-agent` in
  `/etc/rc.local` (SUSE 11 and before: `/etc/init.d/after.local`); without systemd also `loop.pid` and `agent.pid` in `/var/lib/hcimig`. A removal run
  by hand (`hcimig agent --uninstall`, section 1.7) also stops the running agent: `systemctl stop
  hcimig-agent`, or without systemd the ordinary stop signal to the process named in `agent.pid` (only
  when its command line names hcimig). The agent that removes itself on the manager's order just
  ends, which ends the loop (a loop started by a build before 2026-12-05 does not end that way: the
  agent sends it the stop signal, when its parent is a shell running that loop or `rc.local`);
- the node file;
- the program, only if its name starts with `hcimig` and it is a regular file;
- empty directories named `hcimig*`.

Symbolic links are never followed. The result (`removed`, `partial` or `refused`) and the list of what
was left are reported to the manager.

An agent that did not answer (its machine was off, or the manager was restarted before the agent fetched
the order) is told again when it reports in, at most three times. It then only removes itself: an order to
shut down or to go off the network is not repeated. It is left in place when its source is still being
migrated, for example after a cutover that did not happen, and when a person has installed it again.

With "Remove the agent" off, everything in 1.1 stays and the agent keeps running. The new VM keeps its
copy of the agent too, without what the agent had noted on the source (4.2).

### 1.7 Manual removal

```
sudo /usr/local/sbin/hcimig agent --uninstall
sudo /usr/local/sbin/hcimig agent --uninstall --log-spool /var/lib/hcimig/log-spool-<hex>
```

(the service's spool; an install run's, when it stayed, is under `/root/.cache/hcimig`).

It prints one line per item (`removed`, `not found`, `LEFT`) and `result: <state>`, and exits 1 unless
everything was removed. The "Clean up" part of the machine's page shows the exact command when the
agent was offline.

---

## 2. Windows agent source

### 2.1 Install

The install command (Windows 10 / Server 2016 and newer) downloads `hcimig-agent.exe` into the current folder,
runs it only when its SHA-256 is the one in the command, and deletes it when it ends. It uses only PowerShell's
own commands, so it also runs where a company controls which programs may run; what to allow there:
[security.md](security.md), section 6. The longer command under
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
| Scheduled task | `hcimig-agent` (`%SystemRoot%\System32\Tasks\hcimig-agent`) | created from `%ProgramData%\hcimig\hcimig-agent.xml` (made new in the state folder, deleted afterwards) with `schtasks /Create /XML /F`, then `/Run`. Two triggers: at the start of Windows, and every minute. Runs as SYSTEM (`S-1-5-18`) with highest privileges, no battery limits, no time limit, restart every minute on failure (999 times), one instance: while the agent runs the minute trigger does nothing, and an agent that was ended or crashed is started again within a minute. The task names a normal priority (`<Priority>4</Priority>`): Windows starts the program of a task that names none at below-normal CPU and low disk priority. An agent installed by an earlier build (start-up trigger only, or no priority) that has updated itself makes its task anew once, with the same command line and what was missing, and says so in its log; a task that has both is left alone. A second copy of the service agent on one machine ends at once: the running one holds the lock file `%ProgramData%\hcimig\agent.lock` open, shared with nobody, and Windows deletes it when that agent ends. A named lock `Global\hcimig-agent-service` (what earlier builds held) counts only while SYSTEM or Administrators own it, i.e. while an agent of an earlier build still runs during an update; one made by another account keeps nothing from starting. The description says how to remove it |

The installer waits up to 30 s for the process to start and up to 10 minutes for the service to report
in. On failure it reports `schtasks /Query /V` and the spool tail.

### 2.2 Idle

As on Linux: outbound HTTPS only, no listening port. The task runs as SYSTEM, so the spool is in
`%SystemRoot%\System32\config\systemprofile\AppData\Local\hcimig\log-spool-<hex>\`. The install run's is in
`%LOCALAPPDATA%\hcimig\log-spool-<hex>\` of the person who ran it, until the service has reached the manager (1.1).

With what it reports of its machine, the agent says whether Windows is a domain controller, runs
SQL Server, Exchange, DFS Replication, DHCP, WINS, AD LDS, a certificate authority or a licence service, or is a failover cluster node. For that it **reads** two places of the
registry: the value `ProductType` under `HKLM\SYSTEM\CurrentControlSet\Control\ProductOptions`, and
the names of the keys under `HKLM\SYSTEM\CurrentControlSet\Services` with the `Start` value of
those named `NTDS`, `DFSR`, `DHCPServer`, `CertSvc`, `WINS`, `ADAM_<instance>`, `MSSQLSERVER`, `MSSQL$<instance>`, `SQLSERVERAGENT`, `SQLAgent$<instance>`,
`MSExchangeIS`, `MSExchangeTransport`, `MSExchangeFrontEndTransport`, `ClusSvc`, `hasplms`, `lmadmin`
and `CodeMeter.exe`. No service is
asked, started or stopped, the directory and the databases are not opened, and nothing is written.
Of the programs that serve a port to other machines it also reads which service they belong to (for a
program that is none itself, the service that started it: Windows' list of processes with their parents, and
when these were started), that service's start type, `TriggerInfo` and, in the other services' keys,
`DependOnService`, or the number of the session they run in, to say what does not start by itself after a
restart (after-migration.md, section 13.8). Only those names leave the machine. What the manager does with it:
[after-migration.md](after-migration.md), section 13.

### 2.3 Copy

| Part | What happens | Step |
|---|---|---|
| Priority | Since 2026-12-21: the agent process runs at **below normal** CPU priority (`SetPriorityClass`), so the applications come first and a copy goes slower while the machine is busy; programs it starts take the CPU class from it. Its disk requests are at **normal** priority since 2026-12-24 (`NtSetInformationProcess` ProcessIoPriority for the process, `SetFileInformationByHandle` FileIoPriorityHintInfo on each handle it reads the disks with). Before, they were at low, and on Windows that is not a little below normal: its disk driver keeps one low request in the disk at a time and, while the machine's own requests come less than 50 ms apart, lets one through every half second or so. A busy file server was read at 1.75 MiB/s that way. The same rule of Windows holds for the machine's own programs: one that runs at low disk priority itself, as the program of a scheduled task does unless the task names another priority, gets one or two reads a second beside a copy (measured on Windows Server 2008 R2: 2 a second, against 47 to 104 for a program at normal priority). Two threads have the CPU priority of a normal program: the one that reads the write record (since 2026-12-25; before, it could come too late on a server whose CPUs are all busy, and the record would be lost), and the one that makes the small reads of the row "Reading". A final (cutover) copy runs at normal CPU priority, as the applications wait for it, and the agent goes back down afterwards. Since 2026-12-23 every copy of a machine runs at normal priority when its setting **Copy priority on the source** is Normal (job setting `copy_priority=normal`; default low; an older agent stays low). Nothing outside the agent's own process is changed | `priority` |
| Staying awake | While a copy or a compare runs, the agent asks Windows not to go to sleep by itself (`PowerCreateRequest`, `PowerSetRequest`; `powercfg /requests` lists it), and after a final copy for up to 30 minutes more, until the source has its last order. Nothing in a power plan is changed, and the request ends with the agent's process, however that ends. A person can still send the machine to sleep or close its lid. On battery Windows drops the request some minutes after the time it would have slept; the record of the copy says when the machine runs on its battery. The same is asked on a Hyper-V host while one of its VMs is copied | `source.awake` |
| Reading | Raw reads of `\\.\PhysicalDriveN`. How many run at once is found while the copy runs (1 to 16, since 2026-12-24; 4 before): more as long as that brings more data. Beside the applications the agent also reads 4 KiB somewhere on the disk now and then, once while its copy holds still for a moment and then beside it. When that takes clearly longer because of the copy, the copy reads less at once, down to one read at a time with rests; a quarter of the time always stays its own. These small reads are timed with Windows' performance counter, by one thread that has the CPU priority of a normal program and looks for the end of each read for up to 8 ms: at most 3 % of one CPU. A final copy, and a machine whose **Copy priority on the source** is Normal, do not give way. Whether other programs use the disk is asked of Windows' own counters (`IOCTL_DISK_PERFORMANCE`): where Windows did not count that disk's requests yet, the question makes it count them until it restarts. The inventory (disks, volumes, registry values, Windows' own table of the TCP ports programs serve; once per start of the agent `netsh int ipv4 show dynamicport tcp`, which only shows) is read again every 5 minutes while no copy runs (less often where that takes long) and sent to the manager only when something changed. Nothing is written to the disks | `source.open`, `inventory` |
| VSS | **One shadow copy set of all fixed NTFS and ReFS volumes of the copy, taken at one moment, with the applications' VSS writers** (below). When that cannot be made: one set without writers; when no set can be made: one shadow copy per volume through WMI `Win32_ShadowCopy.Create(<volume>, 'ClientAccessible')`, as before 2026-12-10. The record of the copy says which of the three it was. The ids are written to `%ProgramData%\hcimig\shadows.txt` (made new in the state folder, owner Administrators). Deleted when the new VM has every disk stored, at the latest at the end of the pass. Leftovers from a crash, and a shadow copy that could not be deleted (named with a WARNING), are deleted at the start of the next pass: only ids of the form Windows gives (`{GUID}`) read back from `shadows.txt` are used; any other line is ignored and said in the log ("the record of shadow copies left by an earlier run holds a line that is not a shadow copy's id; it is ignored") | `source.vss` |
| NTFS bitmap | The free-cluster bitmap of each NTFS volume is read from its shadow copy (`FSCTL`), so free space is not read or sent. Since 2026-12-24 a volume that is read without a shadow copy is asked itself (the same `FSCTL_GET_VOLUME_BITMAP` on the running volume, opened for reading). A copy that another one follows leaves that free space out; a final copy only what is free still and was free at the copy before, and when it compares everything it reads free space too | |
| Page and hibernation files | Not read, like free space: `pagefile.sys` and `swapfile.sys` in the root of each NTFS volume, any other page file the registry names (`Session Manager\Memory Management`: `ExistingPageFiles`, `PagingFiles`), and `hiberfil.sys`. Their places on the disk are asked of the shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, read-only). On the new VM the files exist with their size and their content is zeros; Windows sets them up anew at its first start. **A crash dump waiting in the page file after a blue screen is not carried over.** Only a plain file with the system mark is treated this way: a link, a folder, a compressed file or an ordinary file of that name is copied in full, and the record says why. The registry is read, not changed | `source.vss` (fields `files`, `fs_files_not_read`) |
| Partition layout and the space outside the volumes | Each copy reads every disk's partition table (raw read, as above) and keeps, in memory, where each partition lies, its own id and the volume and file system in it, for the last 8 copies. **When the layout changed since the last good copy** (a volume made larger or smaller, moved, made, deleted or formatted with another file system; since 2026-12-24 also one that was offline in between, or with another node of a failover cluster: Windows then makes a new device for it), that copy reads and compares in full every part of the disk that is not the same volume at the same place in both, whatever the write record says, and the record says what changed ("the partitions of PhysicalDriveN changed since the last copy: …"). Why: a virtual or thin disk hands back zeros where Windows told it space is no longer used (TRIM), which is no write: on the lab (release 141) a shrunk D: and a new partition left 31 blocks past the end of every partition that the compare before the cutover found and took for a wrong record. **The space outside every volume** (partition tables, the gaps between and after the partitions, a partition without a volume such as the Microsoft reserved partition) is read in full at the first copy and where the partitions changed, then where the write record names a write (from release 143; at every copy, when it is at most 1 GiB, on a disk whose partition table cannot be read). Nothing is changed on the source for it | `source.vss`, `source.changed-areas` |
| Volumes without a shadow copy | A volume that is neither NTFS nor ReFS (FAT32, exFAT) is read while Windows runs, without a shadow copy: hcimig asks Windows for shadow copies of NTFS and ReFS volumes only (whether Windows' own provider takes a FAT volume into a set has not been tried). From release 142 such a volume with a drive letter or mount folder is named like an NTFS volume whose shadow copy failed (`live` in the copy's report: the cutover is held until a person accepts it, `accept-live`); until then it was read without a word. A volume without a drive letter (the EFI system partition) is said in one quiet line per disk and not held. From release 143 a volume read without a shadow copy is read in full at the first copy and where the partitions changed, then where the write record names a write (in full at every copy on a disk whose partition table cannot be read). **Such a volume that lies encrypted on the disk (BitLocker; its first sector there tells) is read through Windows' own volume**, `\\?\Volume{…}`, opened for reading only: decrypted, as from its shadow copy. When that cannot be read either, the copy does not start and says why. Until 2026-12-24 it was read from the physical drive, encrypted, which does not fit what a copy from the shadow copy delivered (found by reading the code; the change has automated tests only) | `source.vss` (field `live`) |
| Shadow copies that Windows drops | When Windows drops the shadow copy of a volume while a copy reads it (its storage area is full or cannot grow in time), the copy ends, nothing goes over as zeros, and the next one makes a new shadow copy. hcimig asks WMI `Win32_ShadowStorage` what the storage area may hold, reading only, and says it in the record; it changes no limit. A volume that lost its shadow copy during two copies is read while Windows runs until one copy got through; the final copy always asks for a shadow copy of it (automated tests only) | `source.vss` (fields `live`, `later`) |
| File names in the record | When blocks differ that the write record did not name, the agent asks the shadow copy which files hold up to 32 of them (`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, read-only; from release 142 up to 255 clusters of each block, was 8, and NTFS's own files are named first; a part of a block outside every volume read from a shadow copy is named as such) and puts at most 8 path names into the warning (Windows 7 / 2008 R2 does not answer this for a shadow copy: the warning then says so, with the cluster number for `fsutil volume querycluster`). These path names reach the manager, the trail and the diagnostics bundle; file content does not | `disk.send`, `source.record-wrong` (field `owners`) |
| Write record | ETW kernel session named `hcimig write tracking` (Windows 8 and later, private system logger; the Windows version decides, 6.2 and later), disk I/O events. A session left by an earlier run is stopped and started again. Windows 7 / 2008 R2: uses `NT Kernel Logger` only if no other program owns it, with the marker `%ProgramData%\hcimig\kernel-logger-started`; if another program owns it (Windows' own tasks take it for minutes at a time, tools such as Process Monitor for as long as they run), hcimig starts an ordinary session of its own since 2026-12-24, also named `hcimig write tracking`, which listens to Windows' provider `Microsoft-Windows-Kernel-Disk`; no other program ends it. It is used only when it shows the write of the self-test, and shows it once, and only for a disk that counts its writes itself (`IOCTL_DISK_PERFORMANCE`): at every copy that count is read at a moment when nothing is written to the disk, and it must be exactly what the session showed. If it is not, every copy compares that disk in full as long as this agent runs. If there is no such moment within 2 seconds, this copy or the next one does. Where no session can be used at all, write tracking is off for that copy, the record says so, and the next copy tries again. The ordinary session has not yet run on a real Windows. If something else ends hcimig's session, hcimig does not stop a session of that name again (it may be the other program's by then), removes its marker, and starts a new session at the next copy, which compares everything. Buffers of 64 KB: 4 to 16 MiB from the start and 16 to 32 MiB at the most, by the number of CPUs (since 2026-12-25; a server with 4 CPUs had 512 KiB and 1 MiB before). What was written is kept in areas of 4 KiB (since 2026-12-24; 64 KiB before), in the agent's memory: at most 128 MiB for all disks together, or a 64th of the machine's memory when that is less. Where that is not enough the areas get twice as large, again and again until it is; until 2026-12-24 the next copy compared such a disk in full. With many disks it can be more: each disk may have up to 7 MiB in any case. Self-test: a 1 MiB file `%ProgramData%\hcimig\write-tracking-test.bin` is written (it must be on NTFS) and the trace must show it. The session, the marker and the test file are removed when the agent stops, and when hcimig is removed: the removal ends write tracking first, and also stops a session that an agent ended by force left running (the `NT Kernel Logger` only when the marker says hcimig started it) | `source.record-*` |
| Free space taken into use | A copy that relies on the write record also reads the areas that were free space (or a page file) at the copy before and belong to a file now, written or not: the new VM holds zeros there, and Windows hands out clusters without writing them (a file made larger ahead of its data, the storage area of a shadow copy). The agent keeps the lists of the last 8 copies in memory; nothing is written on the source for it | `source.changed-areas` |
| Files a disk copies by itself | A storage array or Hyper-V can copy a file when Windows asks it to (ODX), and the write record does not show it. Since 2026-12-24 each copy asks every disk with a write record whether it can do that (`IOCTL_STORAGE_QUERY_PROPERTY`, the copy offload property, read-only). On a disk that can, a copy that relies on the write record also reads the files whose entry in the NTFS file table was written since the copy before; the entries are read from the shadow copy. Nothing on the source is changed, and ODX is not switched off | `source.changed-areas` |
| Shadow copy storage | The files in which Windows keeps its shadow copies (`System Volume Information\*{3808876b-c176-4e48-b7ae-04046e6cc752}`) are found on each shadow copy (directory listing and `FSCTL_GET_RETRIEVAL_POINTERS`, read-only). Windows opens these files for nobody, SYSTEM included, unless the program holds the backup privilege: the agent enables `SeBackupPrivilege` in its own process for this (nothing on the machine is changed; it ends with the process). **The store of each shadow copy (`{its id}{3808876b-…}`) is not read, like a page file: on the new VM these files exist with their size and their content is zeros.** Windows itself names them as not to be backed up (`FilesNotToBackup`), and it drops the shadow copies of a copied volume at the first start of the new VM whatever was copied (seen on three migrations of Windows Server 2022: Volsnap event 29, "the shadow copies of volume C: were aborted during detection"). **Restore points and previous versions of the source therefore do not come along; the source keeps its own, and Windows makes new ones on the new VM.** The empty store files would stay in `System Volume Information` on the new VM and take their size from the volume's free space (lab, Windows Server 2022: 35 files, 4.2 GiB of a 40 GiB volume); from the release after 76 the new VM deletes them at its first start (the row on `drop_dead_shadow_storage` in section 4, "The new VM"). The catalogue (the file named `{3808876b-…}` alone, small) is read at every copy like any file and is never used to check the write record. The same holds, on a volume made of pieces on several disks (Windows' own mirror, spanned, striped), for the boot status files `\Boot\bootstat.dat` and `<system root>\bootstat.dat`: Windows' boot programs write them to one disk only, so the halves of a mirrored system volume differ there without a write Windows saw (found on a lab Windows Server 2022, where the compare before the cutover took it for a missed write). If a store cannot be found on the shadow copy, the record of the copy says so, it is read like any file, and a difference found there makes every block be compared. Until release 74 the stores were read again at every copy (2.6 to 4 GiB a copy on the lab's Windows Server 2022) | `source.vss` (fields `files`, `fs_files_not_read`) |

The agent flag `--no-snapshot` makes no shadow copy at all: every volume is read while Windows runs, as
in the row *Volumes without a shadow copy*. What is written while a copy reads may not fit together on
the new VM, so every volume is named (`live`) and the cutover is held until a person accepts that. The
manager never sends the flag; a person must give it to the agent, and the installed service keeps it
(also `--no-shadow-set`, below). Until 2026-12-24 the install dropped both flags without a word, and the
manager was not told that a copy was read this way: an agent installed with one of them before that has
to be installed again.

**The shadow copy set and what it does on the source.** For each copy the agent acts as a VSS
requester, the way a backup program does (`IVssBackupComponents` of `vssapi.dll`; no program or driver
is installed for it):

| Step | What happens on the source | Said in the record |
|---|---|---|
| 1. With writers | Windows asks every VSS writer (SQL Server, Exchange, Active Directory, the registry, ...) to close its data for a backup, takes all volumes at the same moment, and lets the writers go on. An application sees a short hold of its writes (seconds), as with any VSS backup, and logs it as its own backups do (SQL Server: "I/O is frozen on database ...", "I/O was resumed ..."). The backup type is **copy**: no log is truncated and the base of an application's differential backups does not move. An application may still note the copy in its own history: SQL Server adds a row marked copy-only and snapshot to `msdb.dbo.backupset` for each database, and writes "Database backed up" to its log (seen on a real system, 2026-12-10); backup tools that read that history show it as a copy-only backup. On the lab's SQL Server every copy's row was type D, `is_copy_only` 1, `is_snapshot` 1, and `differential_base_lsn` and `last_log_backup_lsn` did not change: the copy is no differential base and does not break a log backup chain. **These rows and the "Database backed up" lines cannot be avoided with the writers: SQL Server writes them itself at the end of its part of the snapshot.** Only the databases SQL Server has open at that moment take part: SQL Server Express closes an idle database (auto close), which is then copied as it lies on disk, closed. No component is selected for backup, nothing is restored. The Hyper-V writer is left out, so the VMs of a Hyper-V host are not given checkpoints. So is Oracle's (`Oracle VSS Writer - <SID>`), since 2026-12-24: it would put the source's database into backup mode for every copy, and the data files would arrive in that mode. The database arrives as after a power cut, at the one moment of all volumes. **At the end of the copy the writers are told that no backup of theirs was made** (`AbortBackup`), not that one completed (`BackupComplete`, used until 2026-12-11): told it completed, Active Directory took every copy for a backup of itself (its backup time in `repadmin /showbackup` moved, DS event 1917, ESENT event 2005 "This will be a Full shadow copy", lab 2026-12-10), so a migration copy silenced the warnings about a directory without a backup (event 2089). Told "no backup", a writer does nothing it does after a completed backup of itself: no log is truncated and no backup time is noted. The freeze and the snapshot are over before that call, so the copy is the same. ESENT-based writers (Active Directory, DFS Replication) may log that their shadow copy was ended without a backup; this is expected. **After the abort the writers are asked their state once more** (`GatherWriterStatus`, at most 15 s from release 143, 30 s before, then `FreeWriterStatus`), before the set is deleted and the session released, and the record says what they answered. **The price of the abort: the writers that took part stay "[5] Waiting for completion" in `vssadmin list writers`** until the next backup session on the machine (seen on the lab with release 141: 9 of 12 writers, NTDS, DFS Replication, Registry and System among them; they went back to Stable when copies ended with `BackupComplete`). A backup monitor that flags writers not in Stable flags them. The session says a copy backup without "bootable system state" (`SetBackupState(false, false, VSS_BT_COPY, false)`; until release 141 it said bootable system state: ESENT still logged "This will be a Full shadow copy"). **ESENT event 2005 "This will be a Full shadow copy" stays with release 142 as well** (lab, every copy on the domain controller): ESENT says what kind of shadow copy of its own database it takes part in, not that a backup was made; with it no log was truncated, the backup time in `repadmin /showbackup` did not move and no DS event 1917 was logged | "one shadow copy set of N volume(s), taken at one moment with the applications' writers", with the writers that took part; at its end "The writers at the end of the copy: …" |
| 1a. A writer fails | The set is tried once more after 10 s. If writers fail again and the set itself can be made, it is kept: the writers that took part have their data closed, the failed ones are named. A writer counts as having taken part only when, after the snapshot, the same run of it that prepared is still there in a good state (waiting for the end of the backup, or stable) and reports no failure. One that is gone after the snapshot, still waiting for the freeze or the thaw, or a new run of it (its program ended and was started again during the copy) is named as failed, and what it keeps is said to be on the copy as after a power cut. **A writer that failed only after the snapshot had been made** (state 11: it froze, held still and thawed; SQL Server 2008 and 2008 R2 do so at every backup that chooses no components, as this one, later versions with a database that closes itself) has its data whole on the copy: since 2026-12-24 the first set is kept and a line in the record says it. Not so for a writer that recovers its database inside the shadow copy (below), nor when the writers' descriptions could not be read. **The set's own session reports a writer whose program ended as it last was** (the lab, release 141: the SQL Server writer's program ended 156 ms into the set, SQL Server logged "BACKUP failed" and never froze, and the writer was still counted). From release 142 the writers are therefore asked once more after the snapshot **in a second session of their own** (a second `IVssBackupComponents`: `InitializeForBackup`, `SetBackupState`, `GatherWriterMetadata`; no set, no snapshot; at most 15 s from release 143, 1 minute before; asked only when a writer that took part was named by its run; writers see one more "identify" request, as from `vssadmin list writers`); a run of the set that does not answer there is named as failed ("its program ended during the copy"). When that question fails or times out, the record says it could not be confirmed and the copy goes on as judged before. **A writer that failed at the first try and is not in the second set** (the lab, release 142: `sqlwriter.exe` ended during the first set, and the second set was taken without SQL Server's writer, the service not running) was named only in the debug record, and the copy said the data was closed as for a backup. From release 143 it is named failed in that copy's set: "SqlServerWriter (failed at the first try: …; this copy's set was taken without it: SQL Server's databases are as after a power cut; SQL Server recovers them at its start)". The record line is then the warning, `ctl job` and the report's row "Shadow copies of the last copy" name it, and at a final copy it is the warning `source.vss`. The debug record says how long each call of the set took (`shadow copy set: how long each call took`) | a warning that names each failed writer and the state it failed in |
| 1b. Another program is making its shadow copy, or the disks are too busy | Windows makes one shadow copy at a time (`0x80042316`; `Win32_ShadowCopy.Create` returns 9). The agent waits for the other program: every 15 s it begins an empty set, without writers, and gives it up at once, until Windows lets it do so. Nothing is frozen and no application is asked for that. It waits at most 20 min in an ordinary copy and 3 min in a final one (1 min when the copy before waited in vain); then the set is made as in step 1. **Before services are stopped for a final copy** (section 2.5) the agent asks the same once: while another program is at it, nothing is stopped and the cutover waits, tried again by itself for an hour. **Before the first source of an application group goes off** it asks the same once too, and once a minute for as long as the group waits for that program. Neither is asked when the last copy had no shadow copy of any volume and a person accepted that: the final copy then reads without one. A set that could not be made because the disks were too busy (`0x80042313`, `0x80042314`) or because the provider refused (`0x80042306`, `0x8004230F`) is tried three times, 2 and 5 min apart (a final copy: 10 and 20 s). Until 2026-12-24 there was one more try after 10 s for all of these, and the volumes were then read while Windows wrote | "waiting for another program's shadow copy (a backup?) ...", "the other program's shadow copy is made (waited 4m30s) ..." |
| 1c. The shadow copy service does not answer | A call to the service that has not come back after 3 min is not waited for any longer (3 min more than the limit of what the writers do in it; a shadow copy made through WMI, or deleted: 10 min). The copy goes on as in step 4, and the service is not asked again until that call has come back; what the call made by then is given up. **Before services are stopped for a final copy** that needs a shadow copy this is found out: nothing is stopped and the cutover waits, tried again by itself for an hour. **Before the first source of an application group goes off** 10 s without an answer are enough: every source goes on serving, and the agent is asked again every minute, never with two questions at once. Until 2026-12-24 a copy waited for ever, also at the end of a final copy while the services were still stopped | "Windows' shadow copy service did not answer within 3m0s" (a group: "within 10s"), "... has still not answered an earlier call of hcimig" |
| 2. Without writers | When the writers cannot be gathered or prepared twice, or the set cannot be made with them: one set of all volumes without writers. One moment for all volumes; every application's data is as after a power cut at that moment | a warning, with the reason |
| 3. Per volume | When no set can be made (a 32-bit agent on 64-bit Windows cannot be a requester, and is the one case not tried again; VSS refuses with and without writers): one shadow copy per volume, one after the other, as before. A session VSS does not open for now (seen right after services were stopped for a final copy: `0x80042301`) is tried again after 10 s and then without writers, like any other step. On a domain controller whose directory service (`NTDS`) is stopped, Windows makes no set as long as it is stopped (Application log, source VSS, event 26): none is tried there, and nothing is waited for | a warning that the volumes are from moments **seconds apart**, with the reason: data an application keeps on several volumes may not fit together |
| 4. No shadow copy of a volume | An ordinary copy reads the volume while Windows runs, and a cutover is held. A **final copy** does not, when the copy before it had a shadow copy of that volume: it ends before it reads anything, the services stopped for it are started again, and the cutover did not happen | "the final copy did not start, and the cutover did not happen: ..." with the reason |

**The registry, right before the shadow copies of a final copy** (since 2026-12-25). Windows keeps changes of its
registry in memory and writes them to the disk about once a minute; a shadow copy does not make it write. What a
program had set in the last minute was then missing on the new VM. The agent now asks Windows to write each loaded
part of its registry to the disk (`RegFlushKey`), which is what Windows does by itself a little later. Nothing in the
registry is changed. It takes a fraction of a second (54 ms at most for one part on the lab's Windows Server 2025) and
is given up after 5 s. The local accounts (`SAM`) are left out: Windows writes a new account or password at once.
Said in the record: "registry written to the disk before the shadow copies: ..."; a part that was not written is
named in a warning.

A volume Windows does not take into a set is left out of it, named, and gets a shadow copy of its own.
**One volume without room does not cost the others their set** (since 2026-12-24): Windows begins the
storage of a volume's shadow copy with 32 MB on a volume under 500 MB and with 320 MB on a larger one, and
refuses the whole set when one of them has less free (`0x8004231F`). The set is then made again at once
without the volumes that have too little; each of those is named and gets a shadow copy of its own if
Windows makes one. A volume of at most 1 GiB without a drive letter or folder (the 100 MB of Windows 7 and
Server 2008 R2 with the start-up files) is said in a quiet line only and read like the EFI system
partition when it gets none: it holds no cutover.
**The shadow copies are made by Windows' own provider**, asked for by its id
(`{b5946137-7b9f-4925-af80-51abd60b20d5}`, since 2026-12-24). Until then none was named, and Windows takes a
storage array's provider first, then any other maker's (a storage kit or a backup product leaves them behind
on servers), and its own last. Only a volume its own provider refuses is asked for once more with none
named; the record then says which provider made that shadow copy.
After the copy the agent tells the writers that no backup of theirs was made and deletes the set.

**What the writers write into the shadow copy.** While a set with writers is made, ESENT-based writers
(Active Directory, DFS Replication, Certificate Services, the DHCP server, Exchange) finish their own
recovery inside the shadow copy, and NTFS logs it there. None of it reaches the disk, so the write
record cannot name it. Each copy read from such a set therefore reads and compares, whatever the
record says, the places on that shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, read-only) of: `$MFT`,
`$MFTMirr`, `$LogFile`, `$Bitmap`, `$Extend\$UsnJrnl:$J`, the TxF log in `$Extend\$RmMetadata\$TxfLog`;
the databases and logs of **every writer that says it recovers inside the shadow copy** (the flag
`VSS_CF_BACKUP_RECOVERY` in its own description, read from the writers of the set since 2026-12-24:
Active Directory, every AD LDS instance, any other maker's writer with it); the databases and log
folders the registry names for Active Directory (`NTDS\Parameters`), each AD LDS instance
(`ADAM_<instance>\Parameters`), Certificate Services (`CertSvc\Configuration`) and the DHCP server
(`DHCPServer\Parameters`); and the DFS Replication databases in
`System Volume Information\DFSR\database_*`. A folder is looked for on the volume it lies on, also
one mounted in a folder or reached through a link (`GetFinalPathNameByHandle`, read-only); of a folder
with more than 512 files the last written are read. NTFS does not let `$LogFile` and
`$Bitmap` be opened by name, not on a shadow copy either ("Access is denied" at every copy on the lab,
release 141); from release 142 such a file is placed from its file record instead
(`FSCTL_GET_NTFS_FILE_RECORD` on the shadow copy device, read-only: the record's data runs say which
clusters hold it), and so are, at every such copy, the file table's own bitmap (`$MFT`'s `$BITMAP`), the
root folder's index, `$Secure`, `$UpCase`, `$Extend`, and the indexes of the folders that hold the
stores above and of `System Volume Information` (a database engine makes and removes files there in
the shadow copy). The record line of each volume says which files were placed from their records.
The next copy reads the same places again. Nothing is changed on the source for it; it costs a read of these files per copy (on a
large domain controller mostly the directory database). When one of them cannot be placed, or a
folder that holds them cannot be listed to its end, the record names it, and the
whole volume (its free space still not read) is read and compared at this copy and the next, whatever the
record of writes says. (Until 2026-12-25 a folder that could not be listed counted as empty, and nothing
said so. Until 2026-12-24
a file that could not be placed was left to a compare of the whole disk before the cutover, which a
Windows machine no longer gets by default.) SQL Server's writer does not write into the shadow copy. Written 2026-12-11; the reading of the
writers' descriptions has not yet run on a real system.

**Files Windows deletes inside the shadow copy.** Windows' own "Shadow Copy Optimization Writer"
deletes, inside a shadow copy made with the writers, the files the registry lists under
`HKLM\SYSTEM\CurrentControlSet\Control\BackupRestore\FilesNotToSnapshot` (on the lab: Windows
Update's folder `%windir%\softwaredistribution` with its downloads and logs, the Outlook offline files
under each user profile, the heat files of storage tiering). The agent leaves this writer out of its
shadow copy sets, as it does Hyper-V's, so these files are copied and nothing is deleted. The registry
key stays as it is. What follows is for a set in which Windows ran the writer all the same: the files are
not on the copy then, and with them the
change is to the indexes of the folders they were in, the file table and the bitmap, again with no
write to the disk: the lab's one missed block of release 142 lay on the index of
`\Windows\softwaredistribution\DataStore\Logs`. At each copy from such a set the agent reads
every value of that key (read only; `%variables%`, `$UserProfile$` as each profile, `$AllVolumes$` and a
leading `\` as every volume), and places from their file records the index of each folder named, and of
every folder under it when the line ends with `/s`. The walk stops at 50 000 folders, after 30 s per
volume, or at a folder that cannot be listed; that volume is then read and compared in full at every copy (its free space still not), and
the record says so. A line with a wildcard in its folder part is named and left out. The record line
of each volume gives the number of folder indexes and their size. The same copies also place the
indexes of `$Extend\$ObjId`, `$Quota`, `$Reparse` and `$Deleted` from their records.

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
migration report has the line "Shadow copies of the last copy (Windows)".

Two things are kept on the source for this, both in `%ProgramData%\hcimig\`: `shadows.txt` (above) and
`shadowset-try.txt`, one line with the build and a count. The agent writes it before it calls VSS and
removes it after; when the program ended in the middle of those calls twice in a row with the same
build, no set is tried on this machine until hcimig is updated (the copy then uses step 3 and says so;
deleting the file allows a new try). Both files go with hcimig at removal. A file of either name that hcimig did not make (one an earlier build left after a run by hand as an administrator on a client edition of Windows, which gives such a file the administrator's own account as owner) is deleted when the folder is set right (2.1): the try count starts again, and a shadow copy such a record named is not deleted by hcimig (`vssadmin list shadows` shows it).

To turn the set off: per machine the job setting `shadow_set=off` (`hcimig ctl create --set
shadow_set=off`, or `{"shadow_set": false}` in the machine's settings), per source the agent flag
`--no-shadow-set`. The copy then makes a shadow copy per volume as in step 3.

**Shadow copies that nobody writes into (off by default, for a test).** With the job setting
`shadow_set=read-only` the agent asks for the set of step 1 with `VSS_VOLSNAP_ATTR_NO_AUTORECOVERY`: Windows
makes the shadow copies read-only at once, no writer recovers its database in them and no file is deleted
in them. The record of writes then names every difference between two copies, and the places above (the NTFS
file table, the databases) are not read again: on a volume with millions of files they are most of what a
copy without changes reads. The copy after a change from one kind of set to the other still reads them once.
A database is recovered from its logs by its own application at the new VM's first start, as after a power
cut. It counts only when Windows says of each finished shadow copy that it is read-only; else the set is
made as in step 1 and the record says why ("are not used: ..."). Not yet run on a real Windows: after such
copies let one compare everything ("Record of what changed" on "Off") before anybody relies on it.

The time limits of the calls are first values, not measured on large systems: 10 minutes to gather the
writers, 15 to prepare, 15 to make the set; 15 seconds to ask them again after the snapshot and 15
seconds to ask their state at the end (from release 143; 1 minute and 30 seconds before: with release
142 the shadow copy step took 23 to 39 s on the lab, 14 to 17 s before).

**Nothing pauses writes on a Windows source.** A shadow copy is a picture of one moment; the machine
keeps running and what it writes after that moment is not on the new VM. When it is to be shut down or
taken off the network at the cutover, its network can be shut for the final copy instead, so that nobody
stores anything on it after that moment (`net_shut`, section 2.5). The job setting "pause writes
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
| `disconnect` | the agent tells the manager "off the network in 10 s", then runs PowerShell itself, before it exits: `Get-NetAdapter -Physical \| Disable-NetAdapter`; on Windows without that command (7 / 2008 R2), `Win32_NetworkAdapter.Disable()`. It then looks (for up to 5 s) whether a physical card is still enabled; if one is, it tells the manager, which does not start the new VM (or says in capitals that both are on the network, when the new VM was already started; the check after the cutover then has a row that asks a person to look). No address or setting is changed | Yes, across a restart | `Enable-NetAdapter`, or `ncpa.cpl`, at the machine's own console |
| `shutdown` | `shutdown /s /t 10 /c "hcimig: migrated to Sangfor HCI"` | Yes | start the machine |

**Services to stop for the final copy** (job setting `stop_services`; empty by default; the cutover
dialog asks for it, for a machine with the agent only; for Linux see 1.5). A person names the services that hold
the data, by the name `sc query` shows after SERVICE_NAME (`MSSQLSERVER`, `MSSQL$PAYROLL`, `W3SVC`).
Nothing is ever stopped because hcimig found it: only names a person gave. When the setting is saved,
the agent is asked whether the machine has services of these names and answers in the record
(`source.services`); nothing is changed by that.

| When | What the agent does on the source | Step |
|---|---|---|
| The final copy is ordered, and the new VM has answered on the data connection | For each named service, in the order given: the running services that depend on it are stopped, then the service itself (PowerShell, `ServiceController.Stop()`, the same as the Services window). A service that is not running is left alone and is not started later. Before each stop the name is written to `%ProgramData%\hcimig\stopped-services.json` (0600), so it is known after a restart of the agent or of the machine; a service whose name cannot be written there is not stopped. All of them together have 15 minutes (a first value). A stop of the copy asked meanwhile ends it before the next service, and what was stopped is started again. Then the shadow copy set is taken and the final copy reads it | `source.services` |
| A service cannot be stopped, or no service has that name | **The final copy is not made.** What was stopped is started again, last stopped first, and the job fails with the service's name. Nothing was switched | `source.services` (failed) |
| The final copy fails or is stopped, or the agent ends in the middle of it | The agent starts the services again at once, without an order: after the copy when it failed, at its next start when it was ended. A second try of the final copy stops them again | `source.services` |
| The new VM starts, with a copy of this record on its disks | As on Linux (1.5): the adaptation takes it out, and an agent that finds the record of another machine removes it and starts nothing because of it | `source.services`, in that machine's own log |
| The cutover does not happen (the final copy fails, a person stops it, the adaptation or the switch fails, a held-back new VM is given up) | The manager tells the agent to start the services again, by the rule it uses to start a source it shut down (`power.source-on`): not while a try of the final copy is pending, not while a person still decides about a held-back new VM. The agent starts what its own record names, last stopped first, and removes the record. A service that does not start stays in the record and is named with the command. An ordinary copy ordered for the same machine does the same, should the manager's order have been lost. With the agent not reporting, the job warns "services may still be stopped on the source" with the commands, and sends the order when it reports again | `source.services` |
| The cutover is done | **The services stay stopped on the old machine**, so that nothing is written to them there. The new VM starts them at its first start, as soon as its network is set (`sc start`, result in `%SystemRoot%\Temp\hcimig-services.log`), also one whose start is delayed or manual; neither the agent nor the adaptation changes a service's start type. On a node of a failover cluster the services set to manual are left to the cluster. The machine's page says that first and names the old machine in a quiet line after it, with `net start "<name>"` for going back only; the migration report lists them in the changes on the source, not as a thing to do. Not said at all once hcimig shut the source down (they start with it, should it be started again). The record file goes with hcimig at removal | `source.services` |

An agent older than this setting does not know the order and stops nothing: the job then warns "the
chosen services were not stopped, as far as hcimig knows" when its final copy ends.

**The network shut for the final copy.** Only when a person chose that the source is shut down or taken
off the network at the cutover, and never for one that is left running. The machine's setting `net_shut`
decides: `on`, `off`, or `auto` for what hcimig does when nobody chose.
**In this release `auto` is `on`.**
Where the network stays open, a Windows machine serves its clients until it is off, some minutes after
the moment its final copy shows, and what it confirms to them in that time is on no copy.

| When | What the agent does on the source | Step |
|---|---|---|
| The final copy is ordered | A second process of the same program (`hcimig net-shut`) starts and gets ready: it loads what it needs, and tries on this Windows that a block goes away by itself (an empty sublayer of the Windows Filtering Platform, there for a moment). Nothing is shut yet. On a machine whose storage is loaded the start of a program can take minutes: when the process is not ready in time, the final copy waits for it for up to 2 minutes, before services are stopped and before the shadow copies, and the machine serves on meanwhile. The process ends when the cutover does not come to it | `source.net-shut` |
| The new VM has answered, and the named services are stopped | That process adds filters to the Windows Filtering Platform, all at once: every new and every open connection is cut, remote control (RDP) included. Let through: the machine to itself, hcimig's own connections, name lookups (port 53), DHCP, ICMP, the manager's look whether the machine is still on (from its addresses, to the ports 3389, 135 and 5985 only: a client at the same address is cut like any other), and the file servers the machine is connected to at that moment (SMB, NFS). Windows Firewall, its rules and its service are not touched. Then hcimig checks over new connections that it still reaches the manager and the new VM; if not, the network is opened again and the copy goes on without it. Only then the shadow copy set is made | `source.net-shut` |
| The machine shuts down, or its cards are disabled | The network stays shut until then. A Windows that goes down ends hcimig's programs before its services, and its shared folders last of all. So as soon as Windows has taken the order to shut down, that process adds the same filters once more without a tie to itself (`source.net-stays`): Windows drops them when it is down, and the next start finds nothing. They are deleted when the network is to open after all, when the machine still runs 15 minutes later, and whenever an agent starts on it. Where Windows does not take them, the record warns that the network opens some seconds before the services end (`source.net-ends`). hcimig's program file may stay in its folder; the removal task (section 2.6) deletes it should the old machine ever be started again | `source.net-stays`, `source.net-ends` |
| The final copy fails or is stopped, another copy is ordered, or the cutover does not take the machine off | The network opens at once, before stopped services are started again | `source.net-open` |
| The manager is not reached for 2 minutes, no order comes for 15 minutes after the final copy, or the machine still runs 15 minutes after it was told to shut down | The agent opens it by itself and says why | `source.net-open` |
| hcimig ends, is ended or hangs, and the machine was not told to shut down; or Windows restarts | The filters are gone with the process that made them: Windows removes them. That process ends when the agent does, and 30 seconds after the agent's last sign | |

**Not shut, and the record says why**: a machine with an iSCSI disk or a connection to iSCSI or NVMe
storage (TCP port 3260 or 4420), a node of a failover cluster, a machine with a mounted virtual disk
file and a connection to a file server (the file may lie there), a machine whose connections Windows
does not list, one where the service "Base Filtering Engine" does not run, and one where a trial shows
that the filters would not vanish by themselves. The final copy is made all the same, and the machine
serves on until it goes off.

What the machine writes by itself after the shadow copies (its own logs, a scheduled task) is not on the
new VM, as with every shutdown.

The setting is given with a new job (`hcimig ctl create --set net_shut=off`) or, until the cutover
starts, to a machine that is set up (`hcimig ctl act settings --ids ID --arg '{"net_shut":"off"}'`). With
`shutdown_order=after` and nothing chosen for `net_shut` the network stays open too.

After a good final copy the agent says with each contact that the services are stopped, and the manager
answers with what fits: leave them (the cutover goes on, a person decides, or it is not known yet
whether the new VM runs), start them (it did not happen, or the manager does not know the migration any
more), or keep them stopped (the new VM took over). An agent that hears no manager for 15 minutes after the final copy starts them by itself, unless it
was told before that they stay stopped. Right before the new VM is started the manager asks the source whether they are
stopped still, and has it write down that they stay stopped until the manager says otherwise (`stay` in the same record
file). From then on the agent does not start them by itself, also when it does not hear the manager any more; its log
names the command that does. A source that is left running has to confirm this first: until then the cutover waits
(`source.services-stay`), goes on by itself with that word, and a person can start the new VM without it, but not the
one of a domain controller whose directory service was stopped. A source that is to go off, and has neither fetched that
order nor confirmed, is waited for as well when its network and the new VM's do not meet. When the new VM is not started
after all, the source is told to start them again, until it has. The manager does not start a new VM from a final copy after which these
services ran again, nor when the source has been silent for so long that they must be running: that
cutover ends as failed, with the reason, and the source stays the machine in use: an order to go off
that it has not fetched yet is taken back, and a new VM that was switched to its own disk already is
restarted from the boot image. A source that had taken the order goes off; that cutover waits for a
person, and giving it up brings the source back as after every cutover. A person can have the
new VM started from that copy all the same, but not the one of a domain controller whose directory
service (`NTDS`) was stopped for it: that takes a new final copy. An application group is
held before anything of it is started, and trying again takes the final copy of that machine again. A
cutover that waited for its source to go off does not go on by itself: a person decides. When hcimig is
removed from the source while services are stopped, they are started first, unless the new VM took over
or was about to be started, or the machine goes off for it.

Until the new VM took over, the agent looks whether these services are stopped still: every 30 seconds,
at its own start before it says anything of them, and when the manager asks right before it tells the
source to go off and starts the new VM. It only reads (Windows: the service control manager; Linux:
`systemctl show`, `initctl status`). When one of them runs, or the machine was restarted after the final
copy, the agent says that they do not count as stopped any more, and why. The manager then has it start
the others too, because the source is the machine in use again; once the new VM took over it starts
nothing. When a source that is to go off does not answer that question within 20 seconds, or a source cannot
see it, the cutover goes on and the record says so.

### 2.6 After the job

As on Linux (`cleanup.agent`): the task is deleted (`schtasks /Delete /TN hcimig-agent /F`), the node
file, the spool files, the program and the empty `hcimig` folders are removed. Since 2026-12-25 the
removal also looks into `AppData\Local\hcimig` of every profile on the machine, for spools that install
runs of earlier versions left there (seen on a source in the lab after its cutover). Only the files named
in 1.6 go, then the folders when they are empty. Each is opened first, must lie at the very path it was
found at, and is deleted through the same handle: a link somebody put there is not followed. A running program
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
| Snapshot `hcimig-m<8 hex manager id>-<UTC time>` (no memory). Its description says it is temporary and safe to delete when hcimig is not running | each copy of a powered-on VM | No: removed at the end of the pass; retried; if removal fails the record says "the snapshot ... was not removed", the machine's page names it, and it is tried again after 5, 20 and 50 minutes, then less often, and with the next copy, until it is gone. The same holds for a Hyper-V checkpoint, an SCP snapshot, and Nutanix snapshots, images and volume groups | step `source.snapshot`, `source.snapshot-remove`, `source.left` |
| Quiesced snapshot | final copy with "Pause writes during the final copy" on | No | falls back to crash-consistent if VMware Tools do not run or quiescing fails. hcimig asks vSphere only for `quiesce=true` (`CreateSnapshot_Task`, no memory); the type of backup that VMware Tools' VSS requester makes inside a Windows guest is VMware Tools' own (hcimig sets none; vSphere 6.5 and later have a call that takes a backup type, `CreateSnapshotEx_Task`, which hcimig does not use). **Untested:** what a quiesced snapshot changes in a Windows guest's applications; expect what a Hyper-V checkpoint with the guest's help does (3.2): Active Directory notes a backup (event 1917), SQL Server notes a backup in its history; whether logs are truncated depends on VMware Tools' backup type |
| The VM's clock: VMware Tools, not hcimig, can set it to the ESXi host's time | when a snapshot of a running VM with VMware Tools is taken and again when it is removed (one that was left, too), so at the start of each copy and at its end, forward or backward, also when the periodic synchronization is off. Not with these seven settings = 0 in the VM: `time.synchronize.continue`, `.restore`, `.resume.disk`, `.resume.host`, `.shrink`, `.tools.startup`, `.tools.enable` | The VM keeps the host's time until its own time service or a person corrects it (Ubuntu 22.04 with systemd-timesyncd: less than a second; Windows Server 2016: 19 seconds; CentOS 7 with chronyd: only when chronyd was started again); a clock put right during a copy jumps again at its end. Nothing is seen of it where the host's clock is right | hcimig reads the host's clock (`QueryDateTime`, a read) before it does anything to the VM. More than a minute from the reader's: the first copy waits for a person and nothing is done to the VM (step `source.clock`, action `accept-clock`); later copies write a line in the record. hcimig sets neither the host's clock nor these settings. The effect and the seven settings were measured on ESXi 6.5. **The question is tested on fakes only** |
| `ConsolidateVMDisks_Task`: VMware merges the VM's delta files into its disks | after a snapshot of hcimig is removed and vSphere says the disks need it (`runtime.consolidationNeeded`); up to 6 times within about 4 minutes when a file is locked, again after 5, 20 and 50 minutes, then less often, and at the next copy. Between copies not while a task changes the VM's files or another product's snapshot younger than a day is on it | no | steps `source.snapshot-remove`, `source.left`. If it stays locked the machine's page and the record say so ("VMware could not consolidate the VM's disks"), with the other VM that uses the disk, if there is one: hcimig reads the disks of the VMs on the same datastores for that and changes nothing on them. By hand: the VM in vSphere, Snapshots, Consolidate. A VM that needs it because of another product's snapshot is not touched: the copy waits for that product (step `source.held`), and in the end says the same advice |
| Leftover snapshots | next copy | | hcimig's own are removed; another manager's stop the copy; a snapshot not made by hcimig is never touched: it is not removed, merged or renamed, and hcimig's own goes on top of it and away again. One younger than a day is taken as a backup at work: nothing is read, and the copy waits and is tried again by itself for about 11 hours (step `source.held`), a cutover for an hour, before anything is done to the source. With an older one the VM is copied as it is. One that is taken in the same seconds as hcimig's own is seen by what hcimig's snapshot froze: hcimig's is removed again and the copy waits. **Tested on fakes only** |
| Free space of the datastores the snapshot grows on (those of the VM's disks and of its snapshot directory): `summary.capacity`, `summary.freeSpace` and `info.timestamp` read in one call; `RefreshDatastore` on such a datastore when its numbers have not moved since hcimig's last look (vCenter renews them only about every half hour by itself). `RefreshDatastore` makes the host report the datastore's size again: nothing on the datastore changes, and an account that may not ask for it is served with vCenter's own numbers | before each snapshot of a powered-on VM; then about every 2 minutes while the snapshot is held (30 s to 10 min: more often near the floor, less often when vCenter answers slowly) | No | step `source.space`; one line per pass when there was room all along. Under the floor (Settings: 5 % of the datastore, at least 10 GiB, by default) **no snapshot is taken**; while one is held, or when the fall measured says the floor is reached before the copy ends, **the copy is ended and its snapshot removed** (the ordinary removal, consolidation included). The copy waits and is tried again by itself (15 min, 30 min, 1 h, 2 h, 4 h, 8 h); a final copy is not tried again and a source taken off the network for it is put back. **Tested on fakes only, not yet run against a real vSphere** |
| CBT: `ReconfigVM_Task changeTrackingEnabled=true` | first copy, unless Settings "Turn on change tracking (CBT) on VMware and SCP VMs" is off; not on a host with ESXi 6.0 before build 3247720, whose tracking leaves writes out; not on a VM that has a snapshot, and not on a linked clone | **Yes. No code switches it off** | VM advanced settings; switch it off in vSphere |
| CBT reset: `ReconfigVM_Task changeTrackingEnabled=false`, a snapshot taken and removed (`hcimig-...tracking-<UTC time>`), `changeTrackingEnabled=true`; the VM keeps running | only when a person orders **Reset change tracking**, for a VM whose tracking does not answer or is not trusted (docs/operations.md section 8, "What keeps a cutover short") | On, as before. The record starts anew: the next backup that uses CBT reads the whole disks once. If it could not be switched on again the record says so, and the next copy tries again unless switched off in Settings | step `source.tracking-reset`. **Tested on fakes only, not yet run against a real vSphere** |
| Disk read over NFC (port 902 of the ESXi host): ESXi 7 and later refuse a running VM's disk files over HTTPS (HTTP 500), so the base disk the snapshot froze is opened **read-only** through the host's NFC service with a one-time ticket (`NfcGetVmFiles`) and read by offset, the stream encrypted and pinned to the host's certificate. The disk being read has one to four sessions, each with 4 MiB of the host's NFC memory (at most 16 MiB for one copy; docs/operations.md 2.2) | each copy of a running VM whose disk the HTTPS file access refuses; also of any other VM, powered off too, where NFC was measured to be at least as fast (docs/operations.md 2.2), and always for a disk on vSAN or vVol or one encrypted by vSphere. For a VM that can be read no other way a session without a disk is opened and closed first, when the machine is added and before its snapshot, to ask whether the host can do it; the connection check asks hosts before ESXi 7 the same way. A powered-off VM whose disk is open this way may not be startable until the copy is stopped or done | No: nothing is written; a session ends 3 seconds after the last read, and before the snapshot is removed | log line "disk ... is read over NFC"; an NFC session in the host's log |
| Snapshot to create CBT files on a powered-off VM | first copy with CBT and "skip unused areas" | No | created and removed at once |
| `disconnect` | cutover, if chosen: **before the final copy**, so that nothing reaches the VM over the network that the copy would miss. After the cutover instead with the job setting `shutdown_order=after`, and when taking it off the network before the copy did not work | Yes, once the cutover has happened. If it does not happen, hcimig puts each card back as it was (its two settings, by device key; step `power.source-on`, `how=reconnect`); the manager keeps the list of cards for that | "Connected" and "Connect at power on" off on every card; port group and MAC unchanged. Undo: tick both again. **Tested on fakes only, not yet run against a real vSphere** |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed; the final copy then reads the disks of the powered-off VM, without a snapshot. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`PowerOnVM_Task`, step `power.source-on`); while an automatic try of the final copy is pending it stays off. When its reader does not report just then, it is started as soon as the reader does, and the machine counts as one that needs a person until it runs | `ShutdownGuest`, then `PowerOff` if the guest is still running after 10 minutes, or at once when it has no VMware Tools to ask; never because vSphere did not answer. Undo: power on. The order "before the final copy" and the start after a cutover that did not happen ran against a real vCenter on 2026-12-25 |
| Collector VM | only when an operator deploys one | Yes, until **Remove** | 4 CPUs with the CPU shares of two (2000, custom) and 4 GB (or what was chosen), no disk, one VMXNET3 card, ISO `hcimig/hcimig-collector.iso` on a datastore, annotation "hcimig collector: created by hcimig, safe to delete when no migration is running". While it runs, the collector keeps its node id and secret in memory, in `/run/hcimig/collector-node.json` (root only, 0600): a restart of its program proves itself with them, and the file is gone when the VM restarts (the Nutanix and SCP collectors start from the same image and do the same). **Remove** deletes it only if the annotation is there (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); the ISO stays if vSphere cannot be reached |

A powered-off VM is read without a snapshot. Disks are read as files through the datastore's HTTP
interface, or over NFC (the row above).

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
| Priority of the readers on the host | every copy | no | Since 2026-12-21 the reader processes on the Hyper-V host run at below-normal CPU priority, so the host's VMs come first; a final (cutover) copy at normal priority. Their disk requests are at normal priority since 2026-12-24 (at low before; section 2.3 says what that did) |
| Host agent `hcimig hyperv-host` (a service; run on the lab on one host, Windows Server 2022: install, restart of the host, a killed service, removal, self-update) | the console's command, run by a person on the host in PowerShell as Administrator | until it is removed | Program `%ProgramFiles%\hcimig\hcimig.exe` (the same place as the agent's). Identity file `%ProgramData%\hcimig\hyperv-host.json`: the host's own id and secret, readable by SYSTEM and Administrators only; the join code is never written. Startup task `hcimig-hyperv-host`: runs `hcimig.exe hyperv-host --manager URL --foreground --node-file ...` as SYSTEM at the start of Windows and every minute, one instance at a time (the same triggers and settings as the agent's task), registered from `%ProgramData%\hcimig\hcimig-hyperv-host.xml` (made new, deleted afterwards); one that an earlier build made without a priority is made anew once, as the agent's is (2.1). While the service runs it holds the lock file `%ProgramData%\hcimig\hyperv-host.lock` (deleted by Windows when it ends; a named lock `Global\hcimig-hyperv-host-service` of an earlier build counts only while SYSTEM or Administrators own it). The folder is kept as the agent's (2.1). A request file `hyperv-host.request` in the same folder for a few seconds when a new install or `--uninstall` asks the service to stop; one that hcimig did not make is deleted unread. It starts reader processes. Logs: its own log spool and its readers' in the system account's cache folder (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`). With `--foreground`, or in a shell that is not elevated, it runs only while its window is open, installs none of this, and its readers' log spools are in the user's cache folder |
| Checkpoint `hcimig-<job>-<UTC time>` (`Checkpoint-VM`), or a recovery checkpoint when RCT is usable (configuration version 8 or later) | each copy | No: `Remove-VMSnapshot` at the end; leftovers of the same job at the next copy; other jobs' checkpoints are only noted, listed by the host check, and removed when an operator asks for it (`hcimig ctl check <connection> --remove-left-over`) or when hcimig is removed from the host. A checkpoint that Hyper-V finished making after the copy had given it up is found through Hyper-V's own job and removed; one that is only probably hcimig's is said and never removed | If checkpoints are disabled on the VM, the copy is refused. A recovery checkpoint is asked for with the guest's help first (application-consistent). When Hyper-V refuses that (a guest without Hyper-V's backup service: a Linux without `hyperv-daemons`, a guest that is still starting; error 32770), it is taken without the guest (crash-consistent: the disks as after a power loss) and the record says so with Hyper-V's reason. After each copy Hyper-V merges the checkpoint's differencing file (`.avhdx`) back into the disk by itself. If that merge fails or is interrupted (Hyper-V's events 19100 and 19090 in its VMMS Admin log, which the host agent only reads), the VM keeps running on the differencing file with nothing lost; the record says so in Hyper-V's words (step `source.snapshot-remove`) and the copy goes on. Hyper-V merges at its next checkpoint operation or when the VM is shut down; the next copy's checkpoint is that operation, and when Hyper-V changes the chain of disk files while that checkpoint is taken, the host agent reads the list again (it does not fail the copy) and asks Hyper-V's log only about its own operation; if the file is still there after the migration, merge it in Hyper-V Manager (Edit Disk, Merge) with the VM off. **A disk taken out of the VM while hcimig's checkpoint holds it**: Hyper-V does not merge that disk's differencing file (`.avhdx`) back, and it stays on the host; the record names it ("left on the host: <path>; it belongs to a disk no longer attached"). Hyper-V may instead merge it at the moment the disk is taken out: hcimig looks for the file before it names it, and when it is not there the record says "merged by Hyper-V when the disk was taken out". hcimig does not delete a file of a disk it no longer sees attached: delete it when you are sure (it holds what was written to that disk after the checkpoint). The other disks are merged as usual, and the copy no longer waits for the one that left. **What a checkpoint taken with the guest's help changes inside a Windows guest:** the guest's backup service (the integration service "Backup (volume shadow copy)") makes it a backup with the applications' VSS writers. Active Directory notes a backup at every copy (Directory Service event 1917, `dSASignature` set; `repadmin /showbackup` shows the time of the last copy), so its warning about a directory without a backup (event 2089) stays silent while copies run: keep your own backups of a domain controller going. SQL Server logs the freeze and the thaw (3197/3198) and "Database backed up" (18264), and adds a row per database to `msdb.dbo.backupset`; on the lab these rows were `is_copy_only` 1, and `differential_base_lsn` and `last_log_backup_lsn` did not move: no log was truncated. Exchange: not tested. The guest is asked for a backup of the type copy (`GuestBackupType` 2 of the checkpoint settings; Hyper-V of Windows Server 2016 and later has it; the lab host took it). If the host refuses that, the checkpoint is taken again without it, with the guest's help, and the record says so; a host without the setting is not asked. What the type copy does, as run on the lab: SQL Server records each copy as copy-only (no log truncated, no differential base moved); Active Directory records a backup all the same (event 1917, `repadmin /showbackup` shows the copy's time), so on this route every migration copy resets its warning about a directory without a backup. hcimig does not avoid that; keep your own backups of a domain controller going (with the Windows agent too, a copy-type backup reported complete moved it, section 2.3). Hyper-V has no call for a checkpoint with the guest's help that the guest does not count as a backup; only a checkpoint without the guest (crash-consistent) avoids it, and hcimig does not choose that by itself. The record line of each copy says which backup type was asked, and that Active Directory records a backup all the same. That line follows the guest's system as its disks show it (NTFS: the Windows text; ext, XFS, Btrfs, LVM: "the guest's backup daemon (hv_vss_daemon) froze its file systems for the checkpoint", nothing of a backup; neither or both: one neutral clause), read from the first sectors of each partition: Hyper-V does not report the guest's system reliably. A standard or production checkpoint (`Checkpoint-VM`, configuration version below 8) has no such setting |
| Reading the disk files on the host | every copy | no | Read-only, shared with every other program, past the host's file cache (`FILE_FLAG_NO_BUFFERING`) and with several reads at once, each on a handle of its own. The files' tables and small pieces go through the cache. How many reads run at once (1 to 16) is found while the copy runs, as on Linux (1.3, "How much is read at once"): 4 KiB of the disk's oldest file are read up to ten times a second to see how long a VM on that storage waits, and the copy reads less at once when it makes them wait clearly longer. The VMs always count as at work. A final copy, and a VM whose **Copy priority on the source** is Normal, only look for the most data; up to four disks of a final copy that goes by the record are read side by side, with no more reads at once than for one |
| The name of the system in each VM, as its guest says it to Hyper-V (`Msvm_KvpExchangeComponent`, a read) | when the host lists its VMs (every five minutes, and when the list is asked for), and when a VM is read | no | Only the name, version, build, service pack and kind of the system are taken; the addresses and the host name that a guest says there are not. One question for the whole host, or for the one VM. Not run on a real host yet |
| RCT reference points | each copy | 2 per job of good copies (3 while neither of the two newest has a change tracking id for every disk), and one more while a copy that was paused, stopped or broken off part way waits for the next one (marked unfinished in the record), recorded in `<cache folder>\hcimig\hyperv-refpoints` of the account the host agent runs as (the system account for the service) | removed after the job's cutover (the manager tells the host agent, step `source.refpoint-remove`), and when the job is detached or the host agent is removed. Only those hcimig made for that job; another product's reference points are never touched. Points that could not be removed are listed there. A copy that was refused, whose VM could not be read, or that ended before it had compared anything keeps no reference point: its checkpoint is removed and the last good copy's point stays the one the next copy reads from. A copy that was paused, stopped by a person or broken off (the connection to the new VM was lost, the watch on free space ended it) after it had compared whole blocks keeps its checkpoint as that one more reference point, so that the next copy of the same reader goes on from what it compared instead of comparing from the first block. It never counts as a good copy: no copy that reads only what was written goes by it, it never pushes out the two good ones, a newer one replaces it, and the next good copy removes it; the job's cutover, a detach of the reader and the removal of the host agent remove it with the others. The host check lists it as the point of a copy that did not finish, with how far that copy compared. Before a copy goes by a reference point (the last good copy's, or the one of a copy that stopped), Hyper-V is asked whether the VM still has it; when it does not (removed outside hcimig), or the question fails, the copy compares the disks whole, says why, and a point that is gone leaves the record. Reference points left over: a reference point keeps the name of the checkpoint it was made from, `hcimig-<job>-<UTC time>`; one with that name that the record does not hold (an earlier build, a record lost) is listed by the host check as left over from an earlier copy or job, and removed with its job at the cutover and at a detach of the reader, all of them when hcimig is removed from the host, and on request with `hcimig ctl check <connection> --remove-left-over` (step `source.refpoint-remove`, one line per point). A reference point without that name is never removed. A pass that is turning its checkpoint into a reference point leaves a small file `<vm>__<job>.making` beside the record until the point is on record (one older than a day is ignored and removed), so that the clean-up does not take that point. A copy that failed keeps none. A point is on record, with its change tracking ids, as soon as Hyper-V has made it. Which id belongs to which disk is asked when the merge of the checkpoint's file has ended; when the copy stops waiting for that (after 30 minutes, or because another product's checkpoint lies on top), the next copy asks it on the files it holds. A final copy does not wait: its report goes out as soon as the point is on record, and the merge goes on beside the cutover. A disk that has no id in the last copy's point is asked about from the point of an earlier good copy, never from a newer one; without any, the copy's record says that nothing can be asked, and a cutover first makes a copy while the source runs. Run on the real host: a point removed by hand made the next copy compare whole and say why; the host check listed 11 left-over points on three VMs and `--remove-left-over` removed them, leaving another product's point and the live jobs' points in place; a paused copy went on from its point. |
| Hyper-V's own change record: files `<disk>.rct` and `<disk>.mrt` beside each disk file | the first copy of a VM with change tracking; Hyper-V makes them with its first recovery checkpoint | **Yes**: Hyper-V goes on recording. The files are Hyper-V's: leave them | A VM that a backup product reads through the host has them already. The record is kept at every write of the VM. On Windows Server 2019, 2022 and Azure Stack HCI without the updates of October 2023 (KB5031361, KB5031364) it can slow the writes of a busy VM down a lot, and that shows after the copy, not during it: install the newest Windows update on the hosts before the first copy. The host check gives the build with its update number (`10.0.20348.2031` and later has it on Server 2022, `10.0.17763.4974` on Server 2019). hcimig does not measure the VM's own writes |
| Free space of the volumes the checkpoint's `.avhdx` files grow on (the folder of each disk file): asked from Windows on the host (`GetDiskFreeSpaceExW`, `GetVolumePathNameW`), a read | before each checkpoint of a running VM; then about every 2 minutes while it is held | No | step `source.space`. The same floor and the same consequences as for a VMware datastore (3.1): no checkpoint under the floor; a copy that holds one is ended and its checkpoint removed. A VM that is off is not concerned. A VM without change tracking gets a standard checkpoint, which writes the VM's memory to its folder for checkpoint files at once: the volume of that folder needs room for the memory besides the floor (not looked at when the VM allows production checkpoints only). Run on the lab host with the floor raised in Settings (the copy refused before any checkpoint, the looks during a copy); not yet with a volume really filled, cluster shared volumes or SMB shares |
| `disconnect` | cutover, if chosen: **before the final copy**. After the cutover instead with the job setting `shutdown_order=after`, and when it did not work before the copy | Yes, once the cutover has happened. If it does not happen, hcimig connects each adapter to its switch again (found by the adapter's id; `Connect-VMNetworkAdapter`, then `Disconnect-VMNetworkAdapter` and `Connect-VMNetworkAdapter` once more, see the lab note) and removes its line from the Notes (step `power.source-on`, `how=reconnect`) | the old switch and VLAN of each adapter are written to the VM's Notes (`Set-VM -Notes`) and the job's record, then `Disconnect-VMNetworkAdapter`. All adapters or none: when Hyper-V refuses one, those that came off before it are connected again and the line goes out of the Notes. When Hyper-V refuses that too, the final copy does not begin, and the adapters that are still off count as disconnected: the line then names only them, and they are connected again if the cutover does not happen. Undo: connect each adapter to the switch named there; **if the guest still shows the adapter as disconnected, disconnect and connect it once more.** Lab, a Windows Server 2022 host and guest: the adapter left its switch about a second after the order, the guest's own log shows its link down from that second, and the new VM's copy of that log ends with those lines, so the final copy's checkpoint was taken after it. Found there: **after a checkpoint taken while the adapter is off its switch, a connect does not always reach the guest** (the host says connected, the guest's link stays down: 6 of 10 tries, by hand as well as through hcimig; Hyper-V's logs show no difference); a second disconnect and connect brought the link up every time (6 of 6). hcimig's put-back therefore always makes that second round (3 of 3 on the lab); the host cannot see the guest's link, so the record tells you to look inside the guest |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed; the final copy then takes its checkpoint of the VM that is off and reads only what Hyper-V reports as written. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`Start-VM`, step `power.source-on`); while an automatic try of the final copy is pending it stays off | `Stop-VM -Force` (the guest's own shutdown through integration services). Undo: start the VM. A VM whose automatic start action is "always start" would start at the next restart of its host although it was off, beside the new VM: that setting becomes "nothing" in the same step, with a line in the VM's notes that says what it was (`Set-VM -AutomaticStartAction Nothing -Notes`), and is set back when hcimig starts the VM again. The other two settings are not touched. A VM that was off before the cutover is not touched either. Lab, a Windows Server 2022 guest: in the other order the source ran 63 s past the final copy's checkpoint and three rounds of a test writer were on the old VM only |
| A VM that moved to another host (a cluster moved it, or a person) | when a copy is to start, the old host's list no longer has the VM and exactly one other host's list has it | no | The reader on the old host is stopped and one is started on the new host (`source.moved`, `collector.attach`): the same migration, the same new VM. The old host's record of reference points stays there, for a VM that comes back. A checkpoint that a copy left on the VM went with it, and the next copy removes it. Not run on a real cluster yet |
| Removal | **Remove** on the host, or `hyperv-host --uninstall` on it | | `cleanup.host-agent`: stops the readers (each removes the checkpoint of the copy it was making; waits up to 45 min; refuses if one still runs), then deletes the task `hcimig-hyperv-host` and `hyperv-host.json`, removes the program and the spools, removes the `hcimig` folders that are then empty, and drops the reference points. By hand, when the manager is gone: `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` in PowerShell as Administrator. A running service is asked to do that same removal and the command waits for it; what is left afterwards, or everything when no service runs, the command removes, and it drops the reference points in the system account's record and in its own. Each reader puts a file `reader-of-host` (the host's name) into its log spool, and the removal, by the service or by hand, takes every spool in that folder that carries it: also those of readers the running service never saw (a migration finished before the service last started, an earlier installation for another manager). A spool without the file (a reader of an older version, or an hcimig agent installed on the same machine) is kept, and so is the folder then. When hcimig is removed from a host while migrations that are not finished read their VM through it, the manager writes that into each of them, and gives them their reader back when the service is installed on that host again (same host name). A VM whose reader does not report in while its host agent (or a vSphere/Nutanix/SCP collector) does gets its reader started there again when a migration is set up for it, a copy of it is asked for, or a batch finds it already added (`collector.attach`, record step `source.reader`); nothing is started in the guest. A reader ended by force leaves the checkpoint of its running copy: the next copy of the same job or this removal takes it away; one that stays is named with the PowerShell line that removes it |
| Self-update of the host service (run on the lab host: two updates in a row, the readers back by themselves, nobody at the host) | asked by the manager when the service reports an older release, says it can (`self-update`), automatic updates are on (`no_collector_auto_update` off) and nothing needs the host (no copy or cutover through its readers, none about to start or planned within 30 min, no lost copy that may still run, no held cutover whose source it would bring back) | the new program stays; `hcimig.exe.old` until the next update or the removal | `hyperv-host.update`: downloads `/dl/auto?os=windows&...&ver=<Windows version>` into `%ProgramFiles%\hcimig\hcimig.exe.new`, checks it against the `X-Hcimig-Sha256` header and runs it once (`version`); asks the manager again (`update-ready`; put off when something started meanwhile, the download deleted); then stops its readers as a service stop does (each removes its checkpoint), renames `hcimig.exe` to `hcimig.exe.old` and the new one into place, exits with code 4, and a detached `cmd /c ping -n 6 127.0.0.1 >nul & schtasks /Run /TN hcimig-hyperv-host` starts the task again; the readers are sent again by the manager (`hyperv-host.updated`). A failure (`hyperv-host.update-failed`) deletes the download, puts the old program back if it was renamed, lets the readers start again and keeps the old service. Undo: run the console's install command of the older release on the host |

**Beside the nightly backup.** A copy waits while a backup product's checkpoint is on the VM. The other
way round nobody waits: a copy that is still running when the backup starts holds its checkpoint, the
backup's comes on top of it, and both have to be merged. What the backup product makes of such a night is
its own matter; some read the whole VM again at their next backup. Start the first, long copy of a
large VM so that it does not run into the backup window, or pause it before the window and resume it
afterwards ([operations.md](operations.md), 8.6): the pause lets the checkpoint merge, and on a VM with
change tracking the copy goes on where it stopped. The same keeps a first copy that takes days from
holding one checkpoint all that time.

### 3.3 Nutanix AHV

| Change | When | Stays? | Notes |
|---|---|---|---|
| Snapshot, named `hcimig-<vm>-m<owner>-<time>` | each copy, also of a powered-off VM | No: deleted at the end of the pass | step `source.snapshot` |
| Free space of the storage containers of the VM's disks (`GET v2.0/storage_containers`, `usage_stats`), a read | before each snapshot of a VM that runs, then about every 2 minutes while it is held | No | step `source.space`; floor and outcome as for a VMware datastore (3.1), but the floor lies above the 5 % at which a cluster takes no writes any more: by default 10 % of the container stay free. A copy that finds less takes no snapshot and also removes what is kept for this VM (its protection domain and snapshots, below): the next copy compares the whole disk. **Tested on fakes only, not yet run against a real cluster** |
| One temporary volume group per disk of the snapshot, named like the snapshot plus the disk and `-vg` (`hcimig-<vm>-m<owner>-<time>-scsi.0-vg`), description naming the VM's uuid; opened for one iSCSI initiator `iqn.2026-12.org.hcimig:<vm>-<time>` and read over iSCSI (read-only commands only) from the cluster's Data Services IP, port 3260 (on a cluster with a network of its own for iSCSI: from its address there, or from the ordinary one when only that answers), which hands the login to a controller VM on port 3205 | each copy, when the cluster has such an address and port 3260 answers | No: logged out, closed for that initiator and deleted at the end of the pass, also right away when the copy falls back to images. All disks are read this way or none. When a controller VM stays away for more than 3 minutes, a disk gets a second one (`-2-vg`) of the same snapshot | step `source.volume-group`; a volume group attached to any initiator that is not hcimig's is never touched |
| One temporary image per disk, same name plus the disk | each copy where iSCSI cannot be used (the machine's notes say why) | No: deleted at the end of the pass | step `source.image` |
| Kept snapshots | none outside the protection-domain route below: Prism Element reports changed regions only between protection-domain snapshots | – | snapshots kept by an older version are removed by the next copy; delete by name `hcimig-` in Prism |
| Protection domain `hcimig-<vm>-m<owner>-pd` (**by default**: the machine's setting "Track changes with a protection domain" is Automatic unless changed, also for a job set up before this setting existed; job param `nutanix_pd` = `auto`, `existing` or `off`) | made by the first copy (`POST v2.0/protection_domains`), the VM added to it (`protect_vms`). Only for a VM that is in no protection domain | **Yes** while the migration runs. Removed when the job is done or deleted (the manager, two minutes after the reader stops), or by the next copy after the setting is switched to Off: the VM taken out of it (`unprotect_vms`), hcimig's snapshots deleted, the domain deleted and checked gone. Snapshots in it that hcimig did not take are never deleted: a backup product keeps its own of the VM there, and Nutanix does not delete a domain that holds one. The VM is out of the domain then; the manager tries the rest again after 10 minutes, 1 hour and 6 hours, then once a day until the domain is gone, also after a restart. The connection's platform check names what waits, and for what. While the VM is in the domain, a protection policy of Prism Central does not take it | Prism > Data Protection > Protection Domains. Only a domain with this name that holds no other VM is ever changed or deleted; a domain of another manager's name holding the VM stops the copy (take the machine over). **To switch it off**: the machine's settings, "Track changes with a protection domain" = Off (every copy then compares the whole disk). By hand: delete the domain's snapshots, remove the VM, delete the domain |
| Out-of-band snapshot of that domain (crash-consistent, local only: no remote site, `snapshot_retention_time_secs` 7 days, 20 minutes and 34 seconds: the odd part tells hcimig's snapshots from others in the domain) | each copy on this route, in place of the plain snapshot; its disk files are cloned into temporary volume groups like the ones above (no image fallback on this route) | The one of the last copy stays until the next copy has asked Prism which regions changed since; at most two of earlier copies; the final copy keeps only the one it compared with. All go with the domain; each expires by itself after 7 days | step `source.snapshot` (`pd_snapshot`). When anything on this route fails at the start of a copy (a call refused, the volume group refused, the snapshot not there after 3 minutes or three times the longest so far, or a new alert of the domain about this VM: the alerts are read while waiting), that copy removes its own snapshot and reads a plain snapshot instead (whole-disk compare); the machine's notes and the log say why. A final copy does not try it when the copy before failed |
| A VM that is already in a protection domain hcimig did not make | Automatic: nothing is added to that domain, every copy reads a plain snapshot and compares the whole disk; the machine's note names the domain and the setting "Also use the VM's existing protection domain" | – | the domain is never changed |
| Snapshot of this VM alone (`POST v3/vm_snapshots`: crash-consistent, end date in 7 days, named like the plain snapshot; **untested on a real cluster**, a cluster that refuses the call is asked once); its disk files are cloned into temporary volume groups like the ones above | each copy of a VM that hcimig's own domain cannot hold: one that the cluster refuses to put into it (a policy of Prism Central protects it), or one in a domain with other VMs, or in a Metro Availability, synchronous or inactive one, with the setting "Also use the VM's existing protection domain" | The ones the next copies compare with (at most two). All go with the job; each expires by itself after 7 days | step `source.snapshot` (`pd_snapshot`), the machine's note ("read from a snapshot of this VM alone"). The cluster keeps it in the VM's domain or in one of its own; no domain, schedule or policy is changed |
| hcimig's snapshots in the VM's existing protection domain (when a snapshot of the VM alone cannot be had; only with "Also use the VM's existing protection domain", job param `nutanix_pd=existing`; **untested on a real cluster**) | each copy: an out-of-band snapshot of **that** domain (crash-consistent, local only, 7 days), read like the one above. It covers every VM of the domain; the machine's note says "the VM's existing protection domain <name>: hcimig adds snapshots there (they cover all N VMs of it, stay local, are deleted by hcimig or expire after 7 days)" | The ones the next copies compare with (at most two). hcimig deletes only snapshot ids it took itself (known to its reader, or named by its change token); any it no longer knows (a reader restarted, the job's end) expire after 7 days | No VM is protected or unprotected, no schedule changed, the domain never deleted; the domain's own snapshots are never touched. Not used (plain snapshot, whole-disk compare, the note says why) when the domain is a Metro Availability one, replicates synchronously, or is not active |
| Changed regions and allocated regions | each copy on the protection-domain route | – | read-only: `POST v3/data/changed_regions` between this copy's snapshot file and the kept one's; on a copy with nothing to compare with (also the first copy of a job set up before this route existed), against no reference, so never-written areas are not read (a sample of them is read and checked). A disk is asked about in parts, 4 to 16 at a time as long as Prism answers quickly, fewer when it does not. A part whose answer names more than 2,000 regions is cut in two and asked again (on some AOS versions an answer above 4,000 is said to be incomplete), and a part without an answer is read and compared. The log says how many parts, the most regions in one answer and what was compared for want of one |
| `shutdown` (**untested on a real cluster**) | cutover, if chosen: before the final copy (with the job setting `shutdown_order=after`, or a reader from a release before this, after it) | Yes; when the cutover does not happen hcimig starts the VM again | `POST v2.0/vms/{uuid}/set_power_state`: ACPI shutdown, power off if the VM still runs after 10 minutes, `ON` to start it again; the power state is read back each time |
| `disconnect` (**untested on a real cluster**) | cutover, if chosen: before the final copy, as above | Yes; when the cutover does not happen hcimig connects the same cards again | `PUT v2.0/vms/{uuid}/nics/{mac}` for each connected card: its description as Prism gave it, with `is_connected` changed and nothing else; the cards are read back. Network, MAC address and model stay. All cards or none: when one cannot be disconnected, those done before it are connected again. When Prism does not answer that for 5 minutes, the final copy does not begin, and the cards count as disconnected: they are connected again if the cutover does not happen. With a card that carries several VLANs (`vlan_mode` Trunked) nothing is changed: the call could lose which |
| Collector VM (untested on a real cluster) | only when an operator deploys one | Yes, until **Remove** | ISO image `hcimig-collector-xxxx` (annotation names hcimig) uploaded into the chosen storage container; VM of the same name, 4 vCPU and 4 GB (or what was chosen), no disk, one CD-ROM (ide.0) cloned from that image, one NIC on the chosen AHV network, description "hcimig collector: created by hcimig, safe to delete when no migration is running". An update makes a new image `hcimig-collector-xxxx-<hash>`, recreates the VM from it and deletes the old image. **Remove** powers the VM off and deletes it only if the description is there, then deletes the image (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); a deployment that fails deletes its image again; the image stays if Prism cannot be reached |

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

**A Windows without HCI's tools.** For it HCI shows "Support VirtIO: no" whatever its disk is on, and
the change in step 3 sends that back. HCI can then move a disk from VirtIO to IDE, and it refuses to
move it back until its tools are in the system. A Windows that ran on VirtIO may not start from IDE.
So such a VM is not changed before a person has said so. The console asks; `hcimig ctl batch` and
`hcimig ctl list apply` refuse the VM without `--disk-may-move`, the API without `disk_may_move=yes`.
Who said so is kept with the VM and in the record (`hci-source.add`). Once the image runs, it sees what
the disk is on, and in the registry what the system last ran on. The VM's card and the record
(`hci-source.disks`) then say whether HCI moved the disk, with the way back.

The image runs as a SOURCE: it switches every disk to read-only in the kernel (`blockdev --setro`) and
mounts file systems read-only without journal replay to read the host name.

When the job is done or deleted, or the source removed (`hci-source.restore`): the VM is powered off
(only if hcimig powered it on), and the CD drive, the boot order and, if it was changed, the memory
are put back. Each change shows `restored` or `failed` on the job.

Every other setting goes back to HCI as it was read: each disk's own storage policy too, and a setting
that HCI's console never sends and another program wrote (SCP writes the async I/O mode, `aio=native`,
into the disks of a VM with every edit). If HCI does not take such a setting back, the VM is changed
without it. The edits of a new VM do the same. After each change of a source the settings are compared.
What is different is named on the VM's card and in the record (`hci-source.settings`), for example
"disk ide0: async I/O mode native -> not set". What HCI writes by itself when it saves a VM (a disk's
state and creation time, a card's reply flags) is no difference.

A VM that a person took back is left alone. When the image is no longer in the CD drive, or the boot
order is no longer CD first, the VM was started again by hand and runs its own system: it is not
powered off and nothing is changed on it. The record says so, with what is still different from before
(`left`).

A VM that was put back can be added again. It is started from the image again, with the same changes as
above. A migration of it that is not finished, for example after **Go back**, goes on with it; its next
copy compares everything.

### 3.4a Sangfor SCP as source: a running VM (run on SCP 6.12.0 only)

For a VM on SCP, or on an HCI cluster that SCP manages, SCP and HCI **6.11.3 or newer**. Nothing is
installed in the guest and the VM is not stopped. hcimig uses the interface the platform offers to
backup software. When an SCP connection is added or checked, hcimig asks SCP one read-only question
about one VM ("can this be read from outside?", check `live-read`); an older SCP answers no, and its
VMs are then not offered as sources. Nor is a VM whose disks the platform encrypts: from outside they can
only be read encrypted. Use the agent inside such a VM. The new VM's disks are then not encrypted, unless
the platform you migrate to is told to encrypt them.

| Change | When | Stays? | How to see / undo |
|---|---|---|---|
| Changed-block tracking (CBT) switched on for the VM (`PUT .../cbt/status`, action `enable`; no restart) | first copy, when it is off and Settings "Turn on change tracking (CBT) on VMware and SCP VMs" is on | **Yes. No code switches it off or resets it.** Tracking that was already on is used as it is. The copy goes on when SCP shows it on for the VM and for each disk that is read, whatever SCP's task says | the VM's CBT state in SCP. Undo: switch it off in SCP when nothing else uses it |
| Snapshot `hcimig-m<8 hex manager id>-<UTC time>` | each copy | No: removed at the end of the pass (retried for a minute). If that fails the record says so and the next copy removes it. The same for a snapshot that SCP took without answering: the copy looks for it by its name when it ends. It counts as removed when SCP's task says so, or when SCP shows it neither in the VM's list nor by its id. In the second case, and for one that SCP was asked for and never showed, the reader looks once more 5 minutes and 35 minutes after the copy, also after the last one, and removes it if it is there. When SCP answers the order with an error of its own (HTTP 500 without a reason why not), the copy looks for the snapshot after 30 seconds, 1, 2 and 5 minutes, reads it when it has come, and asks for another one only when it has not (a final copy asks once more, at once). One removal at a time. A copy that is stopped while its source is opened orders nothing more and takes back what it had ordered | step `source.snapshot`, `source.snapshot-remove`; SCP's snapshot list |
| Backup lock: the VM shows as "Backing up"; while it holds, SCP refuses some operations on the VM (for example deleting its snapshots) | each copy, from the snapshot to the end of the pass | No: ended at the end of the pass. It is set for 5 minutes and extended while reading, so it ends by itself within 5 minutes after a reader that died. One that ran out because SCP did not answer for that long is taken again. One that SCP set without answering ends by itself, and the copy waits for that | SCP's VM list and operation log |
| A read-only port on a cluster node for each disk the job copies (NBD; TLS with the cluster's own authority when the platform offers it). It is opened when the copy comes to the disk; a pass has at most 4 at one time, a first copy mostly one. The reader connects to the node's address on the port SCP names | each copy | No: closed when the disk is done, at the latest at the end of the pass | SCP's operation log ("Create disk resources") |
| Leftover snapshots | next copy | | hcimig's own (this manager's id, name of a pass) are removed; another manager's stop the copy; snapshots not made by hcimig are never touched |
| Free space of the datastores the VM's disks lie on, where the snapshot grows: read from SCP's list of datastores (`GET /janus/20180725/storages`) | before each snapshot of a running VM; then about every 2 minutes while it is held | No | step `source.space`. The same floor and the same consequences as for a VMware datastore (3.1): no snapshot under the floor; a copy that holds one is ended and its snapshot removed. A VM that is off is not concerned. An account to which SCP does not list the datastore: the record says so, and the copy runs without this look. Not yet run on a real SCP |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed. After the cutover instead with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen, hcimig starts the VM again through SCP (step `power.source-on`) | the guest is asked to shut down through SCP. When SCP does not say what became of the order, the VM is watched for up to 10 minutes and asked once more; while it is not known whether the VM is off, the final copy does not begin. Undo: power on. Lab, SCP 6.12 over HCI 6.12, a Rocky Linux 9 guest: off 17 to 22 s after the order; SCP's snapshot of the VM that is off took about a minute and its change tracking still answered (2 MiB in 27 areas: the final copy read 21 blocks and its check sample); a cutover stopped on purpose started the VM again, 1 min 48 s after it had gone off (SCP's snapshot cannot be interrupted and is removed first) |
| `disconnect` | cutover, if chosen: **before the final copy**. After the cutover instead with the job setting `shutdown_order=after`, and when it did not work before the copy | Yes, once the cutover has happened. If it does not happen, hcimig ticks "Connect" again on the cards it had switched off (by their ids; step `power.source-on`, `how=reconnect`) | an edit of the VM through SCP (`PUT /janus/20210725/servers/{id}`): every card is sent back as SCP returned it (network, MAC address, model, address) with only "Connect" off, and the VM is read back. When SCP does not answer, the VM's record says which cards are off; while it is not known, the final copy does not begin, and the cards count as disconnected: they are connected again if the cutover does not happen. Undo: tick "Connect" on each card. Lab, a running Rocky Linux 9 guest: the card's link went down inside the guest 9 to 11 s after the order and came up again 9 s after a cutover stopped on purpose; a real cutover left the VM running, off the network and still on its switch. **The edit changed more than the cards:** on that VM, which had been made on the HCI side, HCI's settings of its disk gained `aio=native` (SCP writes it with any edit of such a VM; when it takes effect, and what the mode was before, is not known). The two CD images loaded in it stayed loaded. The step's record quotes SCP's own list of what the edit changed |
| Collector VM (untested on a real SCP) | only when an operator deploys one (optional: for a platform at another site or behind a slow link) | Yes, until **Remove** | Private ISO image `hcimig-collector-xxxx` of the admin project, distributed to the chosen resource pool (`POST /janus/20180725/images`, then its upload). VM of the same name made in the admin project by `POST /janus/20180725/servers/config`: 4 cores and 4 GB (or what was chosen), one empty 2 GB disk (SCP makes no VM without a disk; the collector runs from memory and does not use it), the image in its CD drive (`ide2`), CD first, one VirtIO card on the chosen classic network (or edge port group) of the admin project, description "hcimig collector: created by hcimig, safe to delete when no migration runs"; powered on. An update makes a new image `hcimig-collector-xxxx-<hash>`, recreates the VM from it with the cores and memory the old one had, and deletes the old image. An image is taken for the collector's, to boot or to delete, only when it belongs to the admin project and carries that description; one of the same name made by anyone else is left alone. **Remove** powers the VM off and deletes it to SCP's recycle bin only if its name starts with `hcimig-collector-`, then deletes the image (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); a deployment that fails deletes its image again; the image stays if SCP cannot be reached |

What hcimig does **not** touch: the platform's own backup policies, scheduled-snapshot policies and
disaster-recovery plans, and their backups and snapshots. When the VM is covered by one, the copy's
record says so. When the platform is backing the VM up at the moment a copy wants to start, the copy
waits its turn (up to 30 minutes) and then starts; it never pauses, changes or cancels the platform's
task. A cutover looks for such a backup before the source is shut down or taken off the network, and
waits for its end while the source serves. When one begins after that, the final copy waits for a minute;
then the cutover ends and the source is put back.

**Beside the nightly backup.** While a copy runs, the VM is "Backing up": a platform backup that falls into
that time waits or is skipped according to the platform's own rules. The other way round, the vendor's
guide says that the platform's own backup, continuous protection and disaster recovery interrupt a reader
from outside: the copy then ends and is tried again by itself. Start the first, long copy of a large VM so
that it does not run into the backup window, or pause it before the window and resume it afterwards
([operations.md](operations.md), 8.6): the pause ends the lock and removes the snapshot, and on a VM with
change tracking the copy goes on where it stopped. The same keeps a first copy that takes days from
holding one snapshot all that time.

**To do once on each cluster that is a source**: an administrator enables *Agentless backup data transfer
service* in HCI under *System > Port Management*. The vendor's guide asks for it before a reader from
outside can work. hcimig names the switch in the check of the SCP connection and when a copy gets no port,
and does not touch it. The speed limit for each disk is set there too.

The platform serves only so many disks at once: 10 of one datastore and 16 on one node unless it was
set otherwise, for all readers together. When it gives no port for a disk, the record says so once, the
platform is asked again with growing pauses, and the disks that have their port are read meanwhile. A
copy that has waited 5 minutes for one disk ends and is tried again by itself. A disk is read with two
requests of 1 MiB at once to begin with, and with more (up to 16) only while that brings more data. When
the answers take much longer than in the minutes before, the copy asks for half as much. The platform
holds each disk to 100 MB/s (800 Mbit/s) by itself, unless that was set otherwise. Disks that SCP's record
calls shared with other VMs or physical (a LUN given to the VM) are handed to no reader from outside:
they are not copied, and the machine's notes name them.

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

What is free in the machine's NTFS volumes is not read, as for a VM that is off (3.7): the image reads
their file tables on the disks it copies, and mounts nothing for it.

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
- **Another disk of the same size in the same place** is not refused where the platform gives no lasting
  identity that hcimig holds a disk to (SCP, disks read by an agent). Each good copy notes which disks it
  read; the next copy compares a disk that is another one in full, whatever the platform says was written
  since, and its log says "it is another disk than the last copy read in this place". An SCP disk has the
  name of its slot (`virtio1`): there a disk whose writes SCP did not record until this copy had that
  switched on is compared in full.
- **A restart can give disks other names.** Linux names its SCSI, SATA and NVMe disks (`sda`, `nvme0n1`)
  anew at every start, and a VirtIO disk (`vdb`) has another name once one was added before it. Windows
  numbers its disks (`PhysicalDrive1`) as it finds them. So a name can go to another disk. The migration
  keeps what stays with each of its disks (`disk_places`). On Linux: the disk's own id
  (`/sys/block/<name>/device/wwid`), for a VirtIO disk its serial number where each disk has one of its own
  (`/sys/block/<name>/serial`), else its controller and its address there. On Windows: the id in its
  partition table (GPT GUID, MBR signature). After a restart the agent reads the same disks in the same
  order, whatever they are called now, and its log says which names changed (step `source.open`). The
  migration's report and hand-off keep the names of the day it was set up. Beside software RAID that becomes
  plain disks the other disks are followed the same way, and the sets by their own ids. The names count, as
  before, for a Linux disk on SAS, FC or iSCSI without an id of its own, and for a Windows machine with a
  chosen disk that has no partition table. A migration that an earlier release set up follows its disks from
  the moment its agent has updated itself; when its source was started again since it was set up, nobody can
  say whether the names had changed by then, so its record lists what the next copy reads and asks you to look
  once (step `source.disk-names`). A disk that the
  migration leaves out (`left_places`) is never read under the name of a chosen one: when a chosen disk is
  not found and its name has gone to such a disk, the copy stops with that reason and nothing is read.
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
  nothing is changed. On Nutanix it is one call for this VM. The cluster's networks, volume groups and
  protection domains are listed when the VM's configuration has changed, at most an hour after the last
  time, before each copy, and when a person asks for a look.
- Free space, since 2026-12-24: of a VM that is off (VMware, Hyper-V, Nutanix, and SCP for a VM with one disk) what
  is free in an NTFS volume is not read, and the new VM has zeros there. To know it, hcimig reads each
  disk's partition table and the start of each partition (128 KiB), and of each NTFS volume the file
  table's first records, the names in its first folder and in
  `System Volume Information`, the start of `hiberfil.sys` and of `$LogFile`, and `$Bitmap`, all from the
  same disks as the copy. Only volumes that Windows has closed are taken at that word; the rest is read
  whole ([operations.md](operations.md), 8.5). The platform is asked twice whether the VM is off, before and
  after its disks are opened. Nothing is written. The copy's log has a line for each volume.

---

## 4. The new VM

### 4.1 How it is created

On HCI the manager creates the VM through the API (`internal/dest/dest.go`, `SpecFor`;
`internal/dest/hci/hci.go`):

| Setting | Value |
|---|---|
| CPUs | the source's count (2 if unknown). With UEFI firmware the VM has at least 2 cores **while the boot image runs in it**: a one-CPU source gets its one core in the edit that switches the VM to its own disk at cutover. Reason: on HCI 6.12 a UEFI VM with one core does not start the boot image (its kernel finds no free memory below 1 MB and panics before the screen comes up; lab). **On HCI up to 4 cores while it copies**, because unpacking, checking and writing keep more than one busy: only while the cluster has given out less than half of the vCPUs it offers, and never more cards times cores than the VM has GB of memory; when HCI refuses, the VM is made with the source's number. It gets the source's number in the same edit, before its system starts for the first time. A core count somebody set on the platform meanwhile is left alone. **Sockets:** one; when the cores do not fit into one processor of the smallest healthy node, the smallest number with which they do and which divides them evenly (12 cores on nodes with 2 processors of 8: 2 x 6), never more than the node has or than the edition of Windows uses (2; Home 1; Server as it comes). A VM with more cores than the whole node gets as many as the node has (24 cores: 2 x 12). The record says so; when HCI's figures do not tell how many cores one processor has, it is one. Through SCP the same, without the additional cores for the copy; if SCP refuses the edit, the VM keeps 2 cores and the job says what to set by hand (SCP 6.12 took that edit in the lab; its record of the VM showed it half a minute later) |
| CPU model (HCI, signed in to directly) | the cluster's own setting for new VMs (HCI's "vCPU type", read from HCI when the VM is made: what HCI's console gives a new VM). **A newer model instead** when that setting has no SSE4.2 and POPCNT (`core2duo`, `phenom`: the defaults of older HCI versions, which stay after an upgrade) or lacks what the source's system is known to need (Red Hat Enterprise Linux 10 and its family: AVX2), and every node runs a newer one: `Haswell-noTSX`, else the newest model every node runs, so that the VM can still move between all nodes. The record says so (`provision.create`). A Windows from build 26100 on (Windows 11 24H2, Server 2025) or a release 9 or later of the Red Hat family is not created on a cluster none of whose common models has what it needs: the machine stops at `provision.check` with the reason, before anything is made or copied. The destination's parameter `cpu` always wins and is never changed; `Haswell-noTSX` only when HCI does not answer the question. On every route the new VM's boot image reads what its processor really offers, and a machine whose system needs more is warned about before its first copy. The destination check has a line for it and refuses a model that not every node runs. Read on HCI 6.12.0 on 2026-12-05; a cluster with another CPU vendor has not been seen |
| Display adapter (HCI, signed in to directly) | BIOS firmware: Cirrus (`graphic_type=cirrus`). UEFI firmware: Standard VGA (`graphic_type=std`), since 2026-12-06. Reason: with Cirrus, HCI 6.12's UEFI firmware leaves a system no usable memory below 1 MB; on the lab the boot image did not start on one core and a migrated Debian 12 never started (its GRUB: "cannot allocate real mode pages"), and the same VM with Standard VGA and nothing else changed started both. A UEFI VM that hcimig made earlier with Cirrus is set to Standard VGA in the edit that switches it to its own disk and when it is started from the boot image again; a display type somebody chose on the platform (neither of the two) is left alone. Through SCP the VM is still made with Cirrus (the value SCP's create call takes for another adapter is not known), and a UEFI VM is set to Standard VGA in the edit that switches it to its own disk (`advance_param.graphic_type` `std`; since 2026-12-07, after a migrated Debian 12 on a VM made by hand in an SCP tenant stayed in its boot loader with Cirrus and got past it with that one setting changed by hand). Run on a real SCP 6.12 the same day (release 110): SCP's record of the VM said `std` afterwards and the migrated Debian 12 came up at its first start. While the boot image runs, such a VM has two cores (next row) |
| Display adapter after the cutover (HCI and through SCP) | since 2026-12-22, set in the edit that switches the VM to its own disk: Standard VGA (`graphic_type=std`) for a Linux whose kernels that start all have its driver (`bochs`; the adaptation reports `RESULT display=...`) and for Windows 8, Server 2012 and later. Older Windows and an older Linux keep the adapter the VM was made with (Cirrus for BIOS, Standard VGA for UEFI). The machine's setting "Display adapter after the cutover" (job param `display`: `cirrus`, `std`, `qxl`, `vmware`) decides otherwise; a UEFI VM never gets Cirrus. QXL and VMware compatible are given only when chosen: on HCI 6.12 Linux' `qxl` driver does not take the platform's QXL (`1b36:0101`; the screen stays at the firmware's size), and on Ubuntu 26.04 `vmwgfx` fails on VMware compatible and leaves the system without a screen. An adapter somebody set on the platform to one of those two is left alone. Nothing is changed inside the system. Undo: choose another adapter on the platform with the VM powered off |
| Memory | the source's size, at least 2048 MB, rounded up to 512 MB. A Hyper-V VM with dynamic memory has no fixed size: the new VM gets the most that VM had, or asked for, whenever hcimig looked (the host lists its VMs every five minutes), at least its startup memory and never more than its maximum. Until the new VM is made the figure follows what is seen; a size a person set stays. A VM that was never seen running gets its startup memory, with a warning that names its maximum |
| TPM | a virtual TPM 2.0 (HCI `tpm_enabled=1`, "Enable TPM 2.0"; through SCP `advanced_option.tpm_enabled` 1, read back as `advance_param.tpm` 1 and kept through the switch to the VM's own disk, seen on SCP 6.12) when the source has a TPM; none (`tpm_enabled=0`) when it has none or its reader cannot say. The machine's setting "TPM 2.0 on the new VM" (job param `tpm`: `on`, `off`) decides otherwise, until the VM is made. It is a new, empty TPM: nothing of the source's TPM is copied, and nothing is changed on the source. The pre-check and the record say so. Run on the lab with the setting on: on HCI and through SCP 6.12 the new VM got its TPM. Not yet run end to end: a TPM given because the source has one (the source's TPM has been read on Hyper-V only). Undo: turn "Enable TPM 2.0" off on the platform with the VM powered off (Windows with BitLocker then asks for its recovery key) |
| Firmware | the source's (BIOS when unknown) |
| Disks | one per source disk (with software RAID turned into plain disks, 1.3a: one per disk of that plan), same size (rounded up), on the destination's datastore; when it names none, the virtual datastore (aSAN) with most free space, never an iSCSI, FC, NFS or local one. No VM is made on the own disk of one node when the HCI has several: HCI refuses it, because hcimig leaves the choice of the node to HCI. Their space is given out dynamically (thin, the metadata written ahead), on HCI and through SCP. A disk above 16 TB is thin; between 8 and 16 TB dynamic is asked for, and thin when HCI refuses it. The record names such a disk. `preallocate` in the destination's settings decides for all disks instead (HCI). Their storage policy (how many copies of each block the storage keeps) is the one the destination names. When the datastore has none of that name, no VM is made, and the message lists those it has. Without a name it is `2_replica` where the datastore has it, else its first one (HCI), or SCP's default |
| Network cards | One for each card the source works with. A physical machine read by its agent gets none for a port without a cable and without an address, for the second port of a bond, for the USB card of the server's management controller, for one that has only a 169.254 address, and for Wi-Fi beside a card in use; any machine gets none for an adapter of a program (a VPN, virtual machines, Wi-Fi Direct). An adapter with a fixed address is always kept, a virtual one when it has the default gateway too (a team, a virtual switch), and at least one card always. One that shows up only after the set-up (a VPN that is connected by then) is left out in the same way. A VM keeps every card of its own; so does a Linux machine started from the boot image. The job's record names the cards left out and why; tick others under *Advanced options* at the set-up, or `cards` in the API (`hcimig ctl create --source-cards`). VirtIO while the boot image copies (it has the driver; an emulated e1000 is a 1 Gbit link that costs the host CPU for every packet), on the destination's network; MAC from HCI, or the source's MACs at cutover with "same MAC addresses". After cutover: VirtIO if the adaptation reported `RESULT virtio_net=yes`, e1000 otherwise, or RTL8139 for a Windows whose own drivers know that card and not the e1000 (Windows XP: `RESULT nic_model=rtl8139`); the job's `nic_model` (virtio, e1000 or rtl8139) sets both. The model is changed in an edit of its own while the VM is powered off, after the edit that switches it to its own disk and before the MAC addresses: each card keeps its address, network and connect state (HCI: the card's setting `<model>=<MAC>,...` with only the model changed; SCP: the VM's cards sent back as SCP returned them with `model` changed). Read back; a platform that refuses it never stops the cutover: the record (`boot.switch-to-disk`, `boot.nic-model`, warning) and the job's `nic_after` / `nic_why` say what the cards are and what to set by hand. Not run on a real platform yet |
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

**When the platform does not answer an order** (a creation, an edit, power on or off, a delete), hcimig
reads the VM on the platform first. An edit, a power order or a delete is given again only when the VM
does not show it; an edit given twice asks for the same settings. The creation of a VM is not given again
before hcimig has looked for the VM that was asked for: on HCI by its id or by the MAC addresses HCI gave
for it, through SCP by its id or by a word of eight characters that stands in the VM's description
("made by hcimig: the new VM of a migration (1f2e3d4c)"). The word means nothing else and can be removed
after the migration. SCP can carry out an order and leave its own task for it on "waiting": when a task has
not moved for 10 to 30 seconds, the order counts as carried out once SCP's record of the VM (or of the boot
image) shows it twice in a row. The same holds when SCP cannot show the task, or ends it as failed without a
reason. An order that SCP answers with an error of its own (HTTP 500 without a reason why not) is one without
an answer, not a refusal. Unless SCP says that it is busy, a new VM that it does not show four minutes later counts
as refused, and is asked for once more without the settings that not every SCP takes. A platform may show a VM only some time after the order: hcimig looks for it until the
order is one minute old, and waits for one that is still being made until the order is ten minutes old. A VM
that was asked for on another datastore or on other networks than the machine has now is not used: a person
deletes it.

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
Since 2026-12-24 a Windows source with an agent is looked at the same way, because the same look says of
every Windows what may keep it from its next start: names in the filter lists of its disks and volumes
whose driver is gone, a nearly full system volume, a hibernated system, a Windows XP or Server 2003 whose
licence is bound to its old machine, a write filter that is on, a Windows that is told not to start without its
own hypervisor. They are lines of the check before
starting; nothing is changed for them.
Also since 2026-12-24 the look runs one program of a copied Linux (`/usr/bin/true`, as the user `nobody`,
from the read-only mount; it does nothing): newer systems are compiled for newer CPUs, and only on the new
VM can be seen whether the CPU model it was given is new enough. When it is not, the check before starting
has a line with the way out, and every later copy looks again until it is cured. For this alone the disks of
a Linux with an agent, or read from the boot image, are looked at too, but only by a new VM whose CPU model
is older than `Haswell` (below x86-64-v3).

On the new VM, for the seconds the look takes (it is ended after 30):

- the destination disks are switched to read-only in the kernel (`blockdev --setro`) and their
  partition tables read again;
- RAID sets and volume groups found on them are put together read-only, in the boot image's memory;
- the system's volume is mounted read-only without replaying a journal (ext: `noload`, XFS:
  `norecovery`, NTFS and FAT32 read-only), and the unit links, `/etc/oratab`, or the `SYSTEM` registry file, the
  names of the driver files it points to and the first bytes of `hiberfil.sys` are read, and of a Windows
  before Vista the word of its product id that says how it was sold;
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
| Cutover | powered off; CD drives emptied, disk first, VirtIO block on (or IDE when the adaptation found no VirtIO driver); then the real guest type (with the KVM clock and Pause-Loop Exiting on); the source's MACs when asked; then the hand-over to the tenant, group and networks as on the HCI route (section 5) | |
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
| `finalize.partitions` | `sgdisk -e` moves the backup GPT header to the end of a larger disk. A partition table made for sectors of 4096 bytes is written anew in sectors of 512, which the new VM's disk has: the same partitions in the same places, with their names and identities, at most 34 KB at the beginning and the end of the disk. Not when a partition holds NTFS, BitLocker or ReFS, nor an MBR with an extended partition: that is said, and the disk stays as it was copied. LVM and RAID are assembled for the adaptation. The volumes of Windows dynamic disks are put together with libldm (device-mapper devices `ldm_vol_*`, in the memory of the boot image only: nothing is written to the disks by this), so that a mirrored Windows volume is changed through its mirror, and taken apart again in `finalize.cleanup` | No (the old backup header position, and the table for sectors of 4096 bytes, are not kept) |
| `finalize.partitions` | Windows of before Vista (XP, Server 2003: the boot sector of the active partition starts `NTLDR`) on an MBR disk, since 2026-12-24, only when its boot programs would read other sectors than they mean: they work with the numbers the BIOS of the old machine had for the disk, and the new VM's BIOS (SeaBIOS) has others. In the boot sector and in the volume's own copy of it the sectors per track and the heads (bytes 18h to 1Bh); in the partition table the cylinder, head and sector of the partitions in use. Where the partitions begin and end stays. Not on a physical machine, and not with `fix_windows=0` | the record has the old bytes (line `boot_sector`); Windows itself does not use these numbers |
| `finalize.scan` | finds file systems, LVM, RAID. For an md RAID set that travelled as a plain disk (1.3a): one line with the set, the disk it is on here and what that disk holds; a warning when nothing is recognised on the disk, or when `fstab` still names the set. LVM's own list and filter: see the row "LVM's settings" below | nothing changed |
| `finalize.detect` | finds the Linux root or the Windows system volume (NTFS; for Windows XP and older also FAT32) | nothing changed |
| `finalize.mount` | Linux: root read-write, plus `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var`, and `/usr/local` where it is a volume of its own (SLES and openSUSE: the agent's copy is in there, and stayed on a SLES 15 on the lab before 2026-12-15). Windows: `ntfs3`; if that fails or is read-only, `ntfs-3g` with `remove_hiberfile`. Since 2026-12-24: when `ntfs-3g` had to be used and the volume's journal was in use, it empties the journal; the record warns, and after the last write `ntfsfix` sets the volume's "check me" mark, so that Windows checks it at its first start. A Windows that was hibernated or shut down with Fast Startup: the first 4 KB of `hiberfil.sys` become zeros on the new VM's disk, also with "leave as it is", because the volume was opened for writing. A Linux whose programs do not run on the CPU model of the new VM: nothing in it is changed, and the cutover waits for a person | `remove_hiberfile` **deletes the hibernation file** |
| `finalize.mount` (a read-only root) | Linux on a Btrfs snapshot with the property read-only (SLE Micro, openSUSE MicroOS, Leap Micro): the property is taken off (`btrfs property set -ts <root> ro false`) while the system is adapted. Where fstab makes `/etc` an overlay, the changes go to its upper layer (in `/var/lib/overlay`), and `/etc/fstab` in the snapshot gets the same disk names. A root that takes no change all the same is left as it is, and the cutover waits for a person. A root that only has no room for one more file (since 2026-12-24) is no such root: what is there is changed, and a warning names each thing that could not be written | Yes, by itself: the property is set again at the end, also when the adaptation stops early |
| `finalize.mount` (LVM's settings) | Two settings of LVM can name the old machine's disks: its list of the disks it may use (`/etc/lvm/devices/system.devices`) and a `filter` or `global_filter` in `/etc/lvm/lvm.conf` or `lvmlocal.conf`. The system's own LVM is asked which of its volumes it finds on the new disks (`lvm pvs` in a chroot, on a copy of `/etc/lvm`, with the names the disks have on VirtIO and on IDE; it changes nothing). Only when a volume group the system uses is not found, and only as much as makes LVM find it: the list is renamed; a filter that names the old machine's disks means the new ones too (`sda` becomes `x?[hsv]da`), so what it hides on purpose, such as the disk below a DRBD device, stays hidden; where that is not enough (multipath names, disks with other letters than on the source) the filter is put into comments (`# hcimig: it kept LVM from the disks of the new machine:`). A ramdisk is changed only for what it holds of this itself: the same filter in its own copy of `lvm.conf` or `lvmlocal.conf` is changed the same way, and one that holds the list is built again (dracut does not put the list into a ramdisk). When LVM cannot be run here, the list is renamed and a filter is only named in a warning | Yes: the list stays as `system.devices.hcimig-<UTC time>` beside it, a filter put into comments is still there; in a filter that was changed, write `sd` for `x?[hsv]d` again |
| `finalize.initramfs` | ramdisks kept if they already carry `virtio_blk virtio_scsi virtio_pci ata_piix sd_mod`. Otherwise the missing ones of `virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod`, with the modules they need, are added to the ramdisk the system has, from its own `/lib/modules`; its list of modules is made again (`depmod`), and a RAID set that is a plain disk on the new VM is taken out of the list of what it opens before the root (SUSE: `rd.md.uuid=` in its `etc/cmdline.d`); a filter of LVM that had to be changed in the system (above) is changed in the ramdisk's own `etc/lvm/lvm.conf` or `lvmlocal.conf` too, and one that only the ramdisk still has, because the system's was taken out after it was made, is put into comments there; nothing else in it changes. Where that cannot be done, it is rebuilt in a chroot with the system's own tool. dracut: `/etc/dracut.conf.d/99-hcimig.conf` with `add_drivers+=` and these drivers (written even when the ramdisks are kept), or with `hostonly="no"` after a full build (not where the ramdisk holds such a list: that build is called with `--no-hostonly --kernel-cmdline` and the list). update-initramfs: modules added to `/etc/initramfs-tools/modules`, `MODULES=dep` changed to `MODULES=most`. mkinitcpio: a `MODULES+=` line. mkinitfs: `features=`. SUSE: `INITRD_MODULES` in `/etc/sysconfig/kernel`. Red Hat 4/5: `mkinitrd --with`, only for kernels 2.6.18 and later or without a built-in IDE driver; a rebuilt ramdisk that lost a step of the old one (LVM, RAID, encryption, root device) is thrown away and the old one put back. With every tool that takes a file name (dracut, `mkinitramfs`, Red Hat's `mkinitrd`) the new ramdisk is built in `/var/tmp/hcimig-ramdisk.*` (or `/run`, in memory), checked, and only then swapped with the one in `/boot` (or on the EFI partition, where the boot menu names it there); a full `/boot` leaves the old one as it was, with a warning. The other tools write in place, with a compared copy to go back to. The working folder is removed. Debian, Ubuntu: `/var/lib/initramfs-tools/<kernel>` gets the new checksum and `/etc/initramfs/post-update.d` is run, as `update-initramfs` does | Red Hat 4/5 `mkinitrd`: **yes**, the replaced ramdisk stays as `<name>.before-hcimig` in `/boot`. The other tools: **no**, a rebuilt ramdisk replaces the old one with no backup. The config changes stay and apply to later kernels too |
| `finalize.initramfs` (leftover kernel, since 2026-12-21) | Debian and Ubuntu: what a removed kernel package left in `/boot` (`config-`, `initrd.img-`, `System.map-`, `vmlinuz-` of that version) is **moved** to `/var/backups/hcimig-leftover-kernel-<version>/` (mode 700, with a `README-hcimig.txt`), only when that kernel has no VirtIO disk driver anywhere, is not the one the system starts by default (the newest, the `/boot/vmlinuz` link, GRUB's default or saved entry), no installed package owns any of the files (dpkg's file lists), and the root file system keeps 32 MB free when `/boot` is a file system of its own. The platform's tools installer refuses while such a kernel is in `/boot`. No package script runs; the boot menu and the package database are not changed. When a package still owns a file, there is no room, or on another distribution, nothing is moved and the record gives the command instead. Record: `leftover_moved` | yes: `sudo mv /var/backups/hcimig-leftover-kernel-<version>/*-<version>* /boot/` |
| `finalize.fstab` | `/dev/sdXN` (also `hd`, `xvd`, `cciss`, `ida`, `nvme`, `mmcblk`, and a whole disk that holds a file system), `by-id` and `by-path` names in `/etc/fstab` and `/etc/crypttab` replaced by `UUID=`, in `/etc/crypttab` by `/dev/disk/by-partuuid/...` for a volume that has no UUID (a swap area with a new key at every start); which disk a name meant on a machine that no agent read is worked out from the system itself, and a line where that cannot be told stays as it is ([after-migration.md](after-migration.md) 3.4). A line whose disk is not on the new VM (left out of the copy; named by `UUID=`, `LABEL=`, `PARTUUID=`, `by-id`, `by-path` or an LVM or RAID name) gets the option `nofail`, so that the system starts without it: in `/etc/fstab` also for what is mounted below or from that folder, and with `nobootwait` where Upstart's `mountall` reads it; where a check from before systemd does not know `nofail`, the line's last number becomes `0`. A mount unit of such a disk that `local-fs.target` requires is moved from `/etc/systemd/system/local-fs.target.requires/` to `local-fs.target.wants/`. `/boot`, the EFI partition, `/usr` and `/var` are not treated this way: the cutover waits (comment lines of these two files are left as they are and are not recorded). A new file `/etc/udev/rules.d/99-hcimig-disks.rules` when the system's own rules in that folder know a partition by the serial number or WWN of its old disk: for each such rule one with the same `SYMLINK`, `OWNER`, `GROUP`, `MODE`, `OPTIONS` and `RUN` (a `NAME` becomes a `SYMLINK`), matched by `ID_PART_ENTRY_UUID`. The same for rules that know the partition of a multipath disk by `DM_NAME` or `DM_UUID`; its rule also gives it its old name in `/dev/mapper` back. The system's rules are not changed; one that names a whole disk, or cannot be read, is a WARN line with its place. For a set that travelled as a plain disk (1.3a) the same for `/dev/mdN`, `/dev/md/<name>`, their partitions and `by-id/md-*` names; and in `/etc/mdadm.conf` and `/etc/mdadm/mdadm.conf` its `ARRAY` line (found by name or UUID, with its continuation lines) is commented out with the prefix `# hcimig: this RAID set is a plain disk on this VM:`, before the ramdisk is rebuilt. When no RAID set at all is left on the new VM (no `ARRAY` line, no set copied as it is), the link `/etc/systemd/system/*.wants/mdmonitor.service` is removed: with nothing to watch, that service ends as failed at every start. The unit and the package stay | No backup; edited in place. Undo: remove the prefix; `systemctl enable mdmonitor` |
| `finalize.fstab` (iSCSI) | for a disk the agent copied from iSCSI storage: `node.startup` and `node.conn[N].startup` become `manual` in the entries of its target under `/var/lib/iscsi/nodes/<target>/` and `/etc/iscsi/nodes/<target>/`, only when every disk of that target was copied. The new VM would otherwise sign in again and have the disk twice, with one UUID. An entry for disks that were not copied stays as it is and is named in the record | no; back: `iscsiadm -m node -T <target> -o update -n node.startup -v automatic` |
| `finalize.grub` (where the GRUB package installs itself) | Debian and Ubuntu, only when debconf remembers a disk that the new VM does not have: on BIOS `grub-pc/install_devices` is set to the disk(s) with GRUB in the first sector, by the name on the new VM (`/dev/vda`, or `/dev/sda` on IDE); on UEFI `grub-efi/install_devices` is emptied and marked as not seen, and the package takes the partition mounted at `/boot/efi`. Without this the package's next update fails, and every update after it. Done with the system's own `debconf-set-selections`; GRUB itself is not installed again | `sudo dpkg-reconfigure grub-pc` (or `grub-efi-amd64`) sets another disk |
| `finalize.grub` | in GRUB's menu of old systems (`grub.conf`, `menu.lst`): when the default entry needs a Xen host (the hypervisor itself, or a kernel built for Xen alone: Red Hat 5 `...el5xen`, SUSE 10 and 11 `...-xen`), `default` is set to the first entry with an ordinary kernel; with no such kernel nothing is changed and a WARN says that the new VM will not start. Also the same replacement in `/etc/default/grub`, `/etc/kernel/cmdline`, `grub.cfg`, `grub.conf`, `menu.lst`, EFI `grub.cfg`, BLS entries (in `/boot` and on the EFI partition), `extlinux.conf`, `/etc/sysconfig/grub`, and in the kernel's options in `grubenv` (release 8 of Red Hat's family keeps them there; the file keeps its size). A system whose boot program (`/sbin/nash` of Red Hat / CentOS 3 and 4) does not know `UUID=` gets `LABEL=<label>` or the IDE name `/dev/hdaN` there and in `/etc/fstab` instead; where neither is certain the boot file keeps the name with a WARN line | No backup |
| `finalize.nics` | `/etc/udev/rules.d/70-hcimig-net.rules` pins each interface name to its new MAC; `70-persistent-net.rules` and `30-net_persistent_names.rules` emptied; the old MAC replaced by the new one in ifcfg, netplan, NetworkManager, `interfaces` and systemd-networkd files, also under `/etc/sysconfig/networking/`. Where an entry of netplan, NetworkManager or `/etc/systemd/network` asks for the old card's driver (`hv_netvsc`, `vmxnet3`), the new card's driver is written there (the record has each line: "driver ... -> ..."). For a file of the distribution in `/usr/lib/systemd/network` (Amazon Linux 2023: `80-ec2.network`) a changed copy with the same name is written to `/etc/systemd/network`; its `MTUBytes` is a comment there. Undo: delete the copy. Old systems: with no `/etc/udev/rules.d` or a udev older than 098 no naming rule is written, and the old MAC is replaced inside `70-persistent-net.rules` / `30-net_persistent_names.rules` instead of emptying them; in `/etc/sysconfig/hwconf` (kudzu's hardware list) each network card's record is rewritten to describe this VM's card (`network.hwaddr`, `driver`, `desc`, `vendorId`, `deviceId`, `subVendorId`, `subDeviceId`; the other lines of the record stay), and records of cards this VM does not have are taken out, so that kudzu neither sets `ifcfg-ethN` aside nor shows its hardware screen at a start; the driver in the `alias ethN` line of `/etc/modprobe.conf` or `/etc/modules.conf` is set to the one this system has for the new card. With "same MAC addresses" (`keep_mac`) the MACs do not change. **Red Hat family with the `network` service (a `network-functions` that knows `LINKDELAY`):** two lines are appended to each `ifcfg-*` in `/etc/sysconfig/network-scripts` whose card gets its address by DHCP at start and has no `LINKDELAY` yet (a plain card only: never a bonding master, a bridge, a member card, an alias or a card with a fixed address, where the same setting is a plain sleep at every start): a comment "added by hcimig" and `LINKDELAY=30`. The service then waits up to 30 s for the card's link instead of 5 before it asks for an address, and goes on as soon as the link is there (CentOS 6.6 on the lab: the link of the card HCI changes to VirtIO after its tools came 8.1 to 8.5 s late at the first start with that card, and the VM had no address until `ifup`; with the line it got its address by itself). Not written with `fix_linkdelay=0`. Undo: delete the two lines **A machine that cloud-init set up in a cloud, and where cloud-init would run on the new VM** (its own `ds-identify` says so): the new file `/etc/cloud/cloud-init.disabled` switches it off, because without its cloud it would take the new VM for a new machine (DHCP for the fixed address, new SSH host keys, the first user's password locked). A system without systemd gets `/etc/cloud/cloud.cfg.d/99-hcimig.cfg` with `manual_cache_clean: true` instead. Not written with `fix_cloud_init=0`. Undo: delete the file SUSE 9 and 10: `ifcfg-eth-id-<MAC>`, `ifroute-eth-id-<MAC>` and `ifservices-eth-id-<MAC>` in `/etc/sysconfig/network` are renamed to the new address (each with a line in the record) | No backup |
| `finalize.registry` | Since 2026-12-24, before all else: what a running Windows had written only into the logs of its registry (`SYSTEM.LOG1/.LOG2`, `SOFTWARE.LOG1/.LOG2`, changes of up to an hour) is taken over into the SYSTEM and SOFTWARE hive, as Windows does at its start; before, those changes were lost with the first edit. A log that cannot be used is a warning. Then the SYSTEM hive is copied to `Windows\System32\config\SYSTEM.hcimig-bak` (when the volume has the room and 32 MB more). Every hive is changed in a work copy in memory, checked, and only what differs is written into the file, in its place; when that fails the file is what it was. `Start=0` for `atapi`, `intelide`, `pciide`, `msahci`, `storahci`, `viostor`, `vioscsi` where present, and their `StartOverride` keys deleted. Critical device database IDE entries added where that key exists. VirtIO driver injected when missing (`System32\drivers\viostor.sys`, `%SystemRoot%\Drivers\hcimig-virtio\{viostor,vioscsi,netkvm,balloon,vioserial}`, on Windows before Vista also `…\nusb3` (the maker's driver for the platform's USB 3.0 controller, signed by Microsoft, from the tools image), the `viostor` service, driver database package or critical device entries, `DevicePath` extended). The VirtIO network driver (`netkvm`) for Windows Vista / Server 2008 and later: when `netkvm.sys` and its service are not in the system, the package for its version is copied to `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (also when the disk driver was installed already) and named in `DevicePath`; the one-time first-start service installs it with `pnputil` before the fixed network settings (section 4.3) | `SYSTEM.hcimig-bak` **stays** (it is the hive with its logs taken over, without hcimig's changes). Driver files and `DevicePath` stay |
| `finalize.registry` | Windows, since 2026-12-24: `AutoReboot` = 0 under `HKLM\SYSTEM\<control set>\Control\CrashControl` **for the first start**, so that the stop code of a Windows that does not come up stays on the console. Not when it is 0 already, and only together with the first-start script, which puts back the source's value (or deletes the value when the source had none) at its end | put back at the end of the first start; by hand: System Properties, Startup and Recovery, "Automatically restart" |
| `finalize.registry` | Windows with the drivers of XenServer / XCP-ng (or AWS PV Drivers), since 2026-12-24, when the new machine is not a Xen one: `xenfilt` and `scsifilt` are taken out of `UpperFilters` / `LowerFilters` of the classes `{4D36E96A-E325-11CE-BFC1-08002BE10318}` (IDE controllers) and `{4D36E97D-E325-11CE-BFC1-08002BE10318}` (System); an emptied value is deleted. Of the services xenagent, xenbus, xenbus_monitor, xencons, xencons_monitor, xendisk, xenfilt, xenhid, xeniface, XenInstall, xennet, XenSvc, xenvbd, xenvif and xenvkbd, those present get `Start` = 4. Nothing is done when no such filter is there | the record has the old lists and the old `Start` values (`finalize.registry`, `xen_filters` and `xen_services`); `SYSTEM.hcimig-bak` has the registry as it was |
| `finalize.network` | Windows with `restore_ip` on: reads fixed IPv4 settings (of a NIC team too, when the source's agent listed the team as a card) and writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd`, which sets them again with `netsh` at the first start, only when the card is certain (one card and one configuration, addresses per card from the source's agent or, since 2026-12-24, for a machine started from the boot image each card's place on the PCI bus). The same script also gives the new card the WINS servers and, from Vista / Server 2008 on, the IPv6 DNS servers (`netsh interface ipv4 set/add winsservers`, `netsh interface ipv6 set/add dnsservers`; XP and Server 2003 have other words for all of it, since 2026-12-24 used there: `netsh interface ip set/add address`, `dns` and `wins`), and writes into the NEW adapter's own registry keys (`Tcpip\Parameters\Interfaces\{new id}`, `NetBT\Parameters\Interfaces\Tcpip_{new id}`, with `reg add`) the connection's DNS suffix (`Domain`), NetBIOS over TCP/IP set by hand (`NetbiosOptions`), DNS registration set by hand (`RegistrationEnabled` 0, `RegisterAdapterName` 1) and, on XP and Server 2003, an interface metric set by hand (`InterfaceMetric`); each checked afterwards and logged `done` or `FAILED`. A card counts as finished only when none of its `netsh` calls for an address or a DNS server was refused; the script then leaves a mark `hcimig-net-setN.ok` in the same folder (removed with it). A Windows that restarts itself during its first start refuses those calls halfway ("A system shutdown is in progress"): the card has no mark, and the next start sets everything again. A fixed IPv6 address is only named, never set. Log `%SystemRoot%\Temp\hcimig-net.log` | settings are read, not changed in the copy; on the new card the source's own values; the log stays On a subnet of an SCP tenant the script sets the address chosen for the card with the subnet's mask and gateway instead of the source's; with none chosen and a source address outside the subnet no script is placed and the card keeps DHCP. A Linux's network files are not changed by hcimig for this: the record names the address that does not fit (the platform's tools set the subnet's one after their install; a warning when their install is off) |
| `finalize.registry` | Windows whose agent stopped services before the final copy (section 2.5): the first-start script `hcimig-run.cmd` gets one `sc start "<name>"` per service, a service before those that depend on it, right after the network settings. How a service starts is not changed. Result in `%SystemRoot%\Temp\hcimig-services.log` | |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `quiet_new_hardware` on: writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-hw.cmd`. At the first start, as the system account, it sets `ConfigFlags` = 0x40 ("do not ask again", the value the last page of the Found New Hardware wizard sets) under `HKLM\SYSTEM\CurrentControlSet\Enum\PCI\…` and `…\Enum\ACPI\…` on devices of the new platform that have **no driver** and one of these IDs: `VEN_1AF4&DEV_1002/1003/1005/1043/1044/1045` (the platform's tools channel, memory balloon, random numbers), `VEN_1033&DEV_0194` and `VEN_1B36&DEV_000D` (USB 3.0 controller), `QEMU0002` (configuration device). **An ID that a copied driver package names is taken off this list when the script is written**: a device is given its driver, not silenced. With the tools image of HCI 6.x on Server 2003 that leaves `QEMU0002`, `VEN_1AF4&DEV_1005` and `VEN_1B36&DEV_000D` (no driver for this Windows in the image); the record names both groups. A network card, a disk controller, any device with a driver and every other device are never touched. Log `%SystemRoot%\Temp\hcimig-hw.log` names each device changed | no (the value did not exist before); undo: Device Manager, "Reinstall driver" on the device, or delete the value; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later with `drop_dead_shadow_storage` on (the default; a job turns it off with its setting `drop_dead_shadow_storage=off`, through the API or `hcimig ctl create --set drop_dead_shadow_storage=off`), only when the agent on the source said that it left stores of shadow copies unread (they are zeros on the new VM): writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-vss.cmd`. At the first start, as the system account, it waits 30 s, asks Windows for its shadow copies (`vssadmin list shadows`) and, **only when Windows lists none**, deletes on every volume the files `System Volume Information\{id}{3808876b-c176-4e48-b7ae-04046e6cc752}`. The catalogue (the file named `{3808876b-…}` alone) and every other file are never touched; when Windows lists a shadow copy, or cannot be asked, nothing is deleted; a store Windows still uses is held open by it and cannot be deleted. Log `%SystemRoot%\Temp\hcimig-vss.log` names each file deleted with its size, and each one Windows did not let go | no (the files held zeros); with the switch off the files stay until somebody deletes them; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later, a VM with more than one disk, with `fix_disks_online` on (the default; a job turns it off with its setting `fix_disks_online=0`), when the system's new-disk policy (SAN policy, `HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters`, value `SanPolicy`) is not "online" already: in the copied SYSTEM hive `SanPolicy` is set to 1 (online) **for the first start**, and `%SystemRoot%\Temp\hcimig-firstboot\hcimig-disks.cmd` is written. At the first start, as the system account, it waits 20 s, puts `SanPolicy` back to the value the source had (or deletes the value when the source had none), tells the running Windows the same with `diskpart` (`san policy=…`, where the value has a name), and writes `diskpart`'s `list disk` into the log `%SystemRoot%\Temp\hcimig-disks.log`. Reason: with the policy "offline for shared buses", which server editions come with, Windows holds a disk it meets in a place it has not seen a disk in before offline and read-only when the disk counts as shared, and a VirtIO disk does; a migrated system meets its data disks in new places, so volumes were missing until each disk was brought online by hand (seen on the lab on Windows Server 2022, 2026-12-07: one data disk of five). Windows remembers a disk it has brought online. Run on the lab the same day on that system: all five data disks online at the first start, the policy back at its value about 70 s after the start, the disks still online after a restart. Not run yet: another Windows version, and a system whose registry has no such value. **Not told apart:** a disk that was held offline on the source comes online with the others where its place is new | the policy is back as on the source after the first start; the disks stay online; the log stays. Undo for one disk: Disk Management, "Offline" |
| `finalize.registry` | Windows before 10 / Server 2016 (XP and Server 2003 to 8.1 and Server 2012 R2) with `trust_platform_drivers` on (the default), when drivers were copied in from the tools image: three certificates from the tools image's `cert` folder (from Vista / Server 2008 on a fourth, below) are added to the machine's certificate stores, as the platform's own installer does: `SfVirtioSha1Root.cer` (DigiCert Assured ID Root CA) to Trusted Root Certification Authorities, `SfVirtioSha1Mediate.cer` (DigiCert Assured ID Code Signing CA-1) to Intermediate Certification Authorities, `SfVirtioSha1.cer` (the platform maker's code-signing certificate) to Trusted Publishers: one key each under `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<SHA-1 fingerprint>`. Reason: a Windows of this age without root updates cannot check the signature of the platform's drivers and refuses to install them unattended (its `setupapi.log`: "blocked (server install) … a certificate chain could not be built to a trusted root authority"), then asks for them at every administrator sign-in. From Vista / Server 2008 on also `SfVirtioSha256Root.cer` (DigiCert Trusted Root G4) to Trusted Root Certification Authorities: the time stamps on the drivers for Windows 7 and 8 lead to it, and without it Windows 7 refused the network driver at its first start as unsigned (`0x80096005` in its `setupapi.dev.log`) and the new VM had no network until the platform's installer had run. A root is added only when its fingerprint is `0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43` or, for the second, `DDFB16CD4931C973A2037D3FC83A4D7D775D05E4`; with any other file nothing is added. A certificate the Windows has already is left exactly as it is. Windows 10 / Server 2016 and newer get none. The record names store and fingerprint of each | no (the keys did not exist); undo: `certmgr.msc` for the computer account, delete the certificates the record names. With the switch off Windows asks for those drivers until somebody lets it install them |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `usb_pointer_off` on (the default): in the copied SYSTEM hive, `ConfigFlags` bit 1 ("disabled", the value "Disable" in Device Manager sets) on `Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7`, the USB pointer device Sangfor HCI attaches while the VM's web console is open; the entry is made (value 0x41: disabled, not asked about) when the system does not have it yet, and an entry that exists keeps its other flags. At the first start `hcimig-hw.cmd` sets the same bit on every other entry of that device Windows has by then (another board), named in `%SystemRoot%\Temp\hcimig-hw.log`. Reason: while Windows of this age drives that device, a restart or shutdown never finishes (after-migration.md 4.3). The web console's pointer then works as a PS/2 mouse | no; undo: Device Manager, "Enable" on the device (HID-compliant / USB input device), or delete the value |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) on a virtual machine (since 2026-12-24): in the copied SYSTEM hive, `Start` = 4 (disabled) on the drivers of a real processor: every service that a device of the class Processor under `Enum\ACPI` names (`intelppm`, `processr`'s service `Processor`, AMD's), and `Intelppm` and `Processor` in any case; where one of these two does not exist, its key is made with this one value, so that Windows does not start it for the new processor. At the first start `hcimig-hw.cmd` sets the same value again on those that Windows switched on while it set up the new processor (`%SystemRoot%\Temp\hcimig-hw.log`). Nothing is deleted. Reason: these drivers use registers a virtual processor may refuse, and Windows stops with a blue screen | no; undo: put the old `Start` value back (it is in the record, "Their Start value before"), delete a key that was "not there" |
| `finalize.tools` | places the platform's guest tools for the first start (4.3) | |
| `finalize.oldtools` | the OLD platform's guest tools in the copied system, with `remove_old_tools` on (the default; off in Settings "Remove the old platform's tools after migration", or for one migration with its setting `remove_old_tools=off`; switched off they are found and named, and nothing is changed). Nothing is deleted by hand: the vendor's own uninstaller or the system's own package manager does the removing. **Linux**, before the ramdisks are looked at: the packages `open-vm-tools`, `open-vm-tools-*`, `vmware-tools-*`, `VMwareTools`, `kmod-vmware-tools*` (VMware) and `microsoft-hyper-v*`, `kmod-microsoft-hyper-v*` (Microsoft's Linux Integration Services) are removed with the system's own `rpm -e` or `dpkg --remove`, after a trial (`rpm -e --test`, `dpkg --dry-run --remove`) showed that no other installed package needs them. When one does (for example a meta package that depends on open-vm-tools), nothing is removed and the line says which ("kept"). While `dpkg --remove` runs, a file `/usr/sbin/policy-rc.d` (exit 101: no service is stopped or started) exists where the system had none; it is deleted afterwards. A tar install of VMware Tools is removed by its own `/usr/bin/vmware-uninstall-tools.pl`, after three lines `remove_answer RESTORE_RAMDISK_CMD`, `…_KERNELS`, `…_ONECALL` were appended to `/etc/vmware-tools/locations` (so that it does not put back the ramdisks of its record; the adaptation makes them right after). What that uninstaller leaves behind stays and is named in the record (`left_behind`): its SELinux file contexts and policy module `permissive_vmtools_t`, and `/var/lib/vmware`. Packages `vmware-tools-libraries-*` (VMware's older packages that stand in for parts of the system) are not removed: named for a person. A file in `/etc/yum.repos.d/` whose every `baseurl` is at `vmware.com` gets `enabled=1` changed to `enabled=0`. Nutanix Guest Tools (`/usr/local/nutanix/ngt`) is named for a person and not removed. Each program of the guest is run through one entry: a time limit (15 minutes for a removal), nothing to read from, and where the kernel allows it a mount, process and network namespace of its own (no network, its own `/proc`, a `/dev` with six plain devices and no disk); there its `/proc` and `/sys` are read-only (so it cannot change settings of the running kernel), and it runs without the rights a package removal never needs, taken after the change of root and for every program it starts in turn (the kernel's capability bounding set): it cannot change root again (the way out of a changed root), mount, make a device node, load a kernel module, reach a disk or port directly, look into a process outside, set the clock or restart the machine. Nothing of the boot image is within its reach (not its settings in `/run/hcimig`, not the disks). The record of every adaptation says which way ran (`guest_run`: `isolated, rights taken`, `plain chroot` where namespaces are refused, or `not run` when the isolation could not be made completely: then no program of the guest is started and the tools are left to a person). The few files this step itself writes for those programs (`/usr/sbin/policy-rc.d` for the time of a `dpkg` removal and only where the guest has none, three lines added to `/etc/vmware-tools/locations`) are written from inside the guest, so a link at such a path cannot lead outside it. **Windows**: the list of installed programs is read from the copied SOFTWARE hive (`Microsoft\Windows\CurrentVersion\Uninstall` and the same under `Wow6432Node`). For VMware Tools, those of its services `VMTools`, `VGAuthService`, `vm3dservice`, `GISvc`, `VMwareCAFCommAmqpListener`, `VMwareCAFManagementAgentHost` and, since 2026-12-24, `VMUpgradeHelper` and `VMware Physical Disk Helper Service` that start automatically are set to disabled (`Start=4`) in the copied SYSTEM hive; no driver and no class filter is touched. On Windows XP / Server 2003 (since 2026-12-24), an entry under `Microsoft\Windows NT\CurrentVersion\Winlogon\Notify` of the copied SOFTWARE hive whose library (`DllName`) is VMware's, by its name `VMUpgradeAtShutdown…` or by the maker the file in `System32` names, is moved with all its values to `…\Winlogon\hcimig-Notify`: off VMware that library ends the sign-in process at every shutdown, and Windows stops with `c000021a`. The file stays. From Windows Vista / Server 2008 on, in a system with PowerShell 2.0 or newer (part of Windows from Windows 7 / Server 2008 R2 on; on Vista / Server 2008 the copied registry must say 2.0, as PowerShell 1.0 cannot run the script), its uninstall is placed for the first start (4.3a); on Windows XP / Server 2003 only the services are disabled and the product is named for a person. Nutanix Guest Tools, Xen guest tools (Citrix, XenServer, XCP-ng), VirtualBox Guest Additions and Parallels Tools are named for a person and nothing of them is changed; "Nutanix VirtIO" and "Nutanix VM Mobility" are never offered for removal (their drivers may be what the system starts from). The integration components of Hyper-V are part of Windows and are not touched. One line per product, `RESULT oldtools=` with the state (`scheduled`, `removed`, `kept`, `manual`, `failed`, `off`), product, version and reason, or `RESULT oldtools=none`. A system left as it is (4.2a) is not looked at | Linux: no copy of the packages is kept; the source still has them and the system's repositories can install them again. `/etc/vmware-tools/locations` keeps the three added lines when its uninstaller failed. Windows: `SYSTEM.hcimig-bak` has the services' old `Start` values; `sc config <name> start= auto` sets one back; the entry under `hcimig-Notify` moved back to `Notify` is in use from the next start |
| `finalize.selinux` | only a Linux whose own settings have SELinux on (`SELINUX=enforcing` or `permissive` in `/etc/selinux/config`) and whose `/etc` carries a label; a guest with SELinux disabled, or without it, is not touched. After the ramdisk step: files, folders and links under `/etc /usr /boot /opt /root /tmp /var` (and `/lib /lib64 /bin /sbin` where they are folders) that were changed since the adaptation of this system began and have no `security.selinux` attribute get one. The label is the one the guest's own policy names (`matchpathcon`, only asked), otherwise that of the folder. No file that has a label is changed, no content is changed. Not walked: the folders of containers, databases, web sites, spools and VM images under `/var`. The job's log says how many. To undo or redo on the new VM: `restorecon -Rv /etc /usr /var /boot` |
| `finalize.agent-cleanup` | removes the copy of the agent that came with the disks: the paths the agent reported and, since the build after release 142, every hcimig log spool the copied system holds, in the places the source's own removal looks (1.6): Linux `/tmp/hcimig`, `/var/tmp/hcimig`, `/root/.cache/hcimig`, `/var/lib/hcimig` (where the service keeps its spool since the build after release 153; its node file there goes by the path the agent reported) and `<home>/.cache/hcimig` for each home in the copy's `/etc/passwd`; Windows `\Windows\System32\config\systemprofile\AppData\Local\hcimig`, `\Windows\Temp\hcimig` and, for each folder in `\Users`, `AppData\Local\hcimig` and `AppData\Local\Temp\hcimig`. In each such folder only its `log-spool-*` folders go (not a link; one marked as a Hyper-V host reader's stays and is named), then the folder when it is empty; anything else in it stays and is named. Each removed path is a line of the record ("agent cleanup: removed …") and counted in its result line. Before, the install run's spool (`/root/.cache/hcimig/log-spool-*`) stayed on the new VM (the lab, release 142). The start line in `rc.local` is taken out also where `/etc/rc.local` is a link to `rc.d/rc.local` (Red Hat / CentOS 5 and 6): the link is followed one step, inside the copied system only, and only to a file named `rc.local`. Windows: also the task file `System32\Tasks\hcimig-agent` and its `TaskCache` keys in the SOFTWARE hive. When the agent is kept, its copy stays. Then, and when no agent was used, only what hcimig had noted on the source is removed, when there is any: `stopped-services.json` in the agent's state folder and the log spools in the places above that are no user's (their folders stay), on Windows also `kernel-logger-started`, `shadowset-try.txt` and `shadows.txt` in `\ProgramData\hcimig`. The source keeps its own | No |
| `finalize.unmount` | unmounts and flushes. Windows, after that: NTFS keeps the access rights of all files in one list (`$Secure:$SDS`, two copies), and the kernel's driver leaves the up to 15 unused bytes before an entry it adds as the disk had them. Windows has zeros there, and `chkdsk /scan` calls the list corrupt without them. These bytes become zeros, and so does the unused end of a full block of the list; no entry and no file is changed. Where they are zeros already, nothing is written. A list that cannot be followed is left as it is, with a warning | the record has how many bytes and where the first ones are (line `access_rights`); they belonged to nothing |
| `finalize.uefi` | if `EFI/BOOT/BOOTX64.EFI` is missing: copies `bootmgfw.efi`, or the shim (`shimx64.efi`, SUSE `shim.efi`) with the files of its folder, or `grubx64.efi` with `grub.cfg` there, or the `grub.efi` of Red Hat 6 and its relatives (GRUB 0.97) together with a new `EFI/BOOT/BOOTX64.conf` that hands over to the system's own `grub.conf`. Each file arrives whole or not at all; a full EFI partition is a warning. Since 2026-12-24 also when the EFI partition is kept on two disks as a RAID set: the files go through the set, so both halves have them | the added loader stays |
| `finalize.cleanup` | `vgchange -an`, `mdadm --stop` | |
| `finalize.detect` (fact `guest_addrs`) | reads the fixed IPv4 addresses out of the copied system's own settings: on Linux `ifcfg-*` (`IPADDR`), `/etc/network/interfaces`, netplan, NetworkManager connection files and systemd-networkd `.network` files; on Windows the SYSTEM hive (`IPAddress` of an interface with DHCP off; a DHCP address only while its lease has not run out). Reported as `RESULT addrs=`. Only read: used for the address look below when the source itself named no address of its own (a VM read through its platform, a machine started from the hcimig image). Not with `adapt=off` | nothing changed |
| `finalize.nics` (`RESULT dhcp-addrs=`) | for each card of a Linux source that has one IPv4 address and no fixed one, whether it came from DHCP and what the DHCP server will know the new VM by. Read for it, never written: the files above, `/etc/NetworkManager/NetworkManager.conf` and `conf.d`, `/etc/dhcp/dhclient*.conf`, `/etc/dhclient*.conf`, `/etc/sysconfig/network/dhcp`, wicked's last lease in `/var/lib/wicked`. Not for a machine started from the hcimig image, nor with "same MAC addresses" | nothing changed |
| `address.look` | the address look before the start, after the adaptation of a final copy (not for a test copy, not with `address_check=off`): the boot image sends ARP probes (sender address 0.0.0.0, RFC 5227) for each IPv4 address of the source out of the new VM's own network cards: on the matching card where the source said which card holds the address and the new VM has as many cards, else on every card. 3 probes per address, about 1.5 s in all (first guesses, not yet measured on a slow network). No address is set on any card and a probe does not change another machine's ARP table. The answer is `RESULT addr-probe=` in the adaptation log: `clear`, `answered <address>=<MAC address>@<card>`, `not-known` (a card without a link, a card that could not be opened) or `none` (no address known). IPv6 is not looked for. For a new VM whose cards all go to subnets of an SCP tenant, an answer for an address outside those subnets stops nothing, nor does one for an address the source had from DHCP and the new VM will not get. What the manager does with it: section 5, step 9a | nothing changed on the new VM or the source: a few broadcast frames on the new VM's network |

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
| `finalize.partitions` | the partition tables are re-read; `sgdisk -e` moves the backup GPT header to the end of a larger disk; a table made for sectors of 4096 bytes is written for a disk with 512 (see 4.2) | no; it belongs to the disk, not to the system |
| `finalize.agent-cleanup` | only when the source ran hcimig's agent and the migration does not keep it: the system it ran on is mounted and the copy of the agent is removed, as in 4.2 (left in, it would start on the destination and report as the source). Without an agent to remove no file system is opened at all (a kept agent takes the source's record of stopped services out of the copy itself when it starts there, 1.5) | as in 4.2 |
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
| Placed when | tools image present, `guest_tools` on, a kernel of the system has the VirtIO serial driver (`virtio_console`), and `/var/lib` has room for the installer | tools image with `VMOptimizationTools.exe` present, `guest_tools` on, and Windows Vista / Server 2008 or later (on XP and Server 2003 nothing is placed for the tools: they are installed by hand) |
| Files | `/var/lib/hcimig-tools/` (installer, packages, `run-once.sh`, `attempts`, `report.conf` 0600, `report.sh` 0700, `hcimig-report` 0700: hcimig's own small program that sends the reports, about 4 MB, removed with them) | `%SystemRoot%\Temp\hcimig-vmtools\`, `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd`, `hcimig-net.cmd`, `report.conf` limited to SYSTEM and Administrators, `hcimig-report.ps1`, `hcimig-report.exe`: hcimig's own small program that sends the reports, about 4 MB, not signed, removed with the folder). `hcimig-run.cmd` installs the VirtIO network driver first when the adaptation put it in (`pnputil` with `%SystemRoot%\Drivers\hcimig-virtio\netkvm\netkvm.inf`; log `%SystemRoot%\Temp\hcimig-net.log`); the driver stays, as a driver installed by hand would. When a card went without its fixed settings, `hcimig-net.cmd` is kept as `hcimig-net-again.cmd` and run once more right after the tools installer, which may have brought the card's driver (it then waits up to 2 minutes for the card). **Both folders are made new and then locked.** During the adaptation, a folder named `hcimig-firstboot` or `hcimig-vmtools` that the copied system already holds in its Temp folder (in any spelling of capitals; a link is removed, never followed) is removed whole before hcimig writes its own: `%SystemRoot%\Temp` is a place where an ordinary user may make folders, and what is run from these two runs as the system account. Still offline, the folders and every file in them get the owner Administrators and rights for SYSTEM and Administrators only, read back afterwards (record: `folder_rights`). At the first start, before anything in them is called, `hcimig-run.cmd` sets the same again: it runs `icacls <folder> /setowner *S-1-5-32-544 /T`, `icacls <folder> /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F` and `icacls <folder>\* /reset /T` on each (owner Administrators; rights for SYSTEM and Administrators only, nothing inherited). When one of these fails, nothing that starts a program or a script from them is run (no tools install, no report, no uninstall of the old tools) and the log says so; the network settings and the other short parts are still run when the rights had been set offline, and are not run when that had failed too. Windows before Vista (no `icacls` with these switches): the offline setting stays, one log line. Vista without a service pack has an `icacls` without these switches, which counts as failed: its tools are to be installed by hand |
| Started by | unit `/etc/systemd/system/hcimig-vmtools.service` and its link, or two `rc.local` lines (SUSE 11 and before: `/etc/init.d/after.local`) marked `# hcimig-vmtools` | service `hcimig-vmtools` (own process, automatic, LocalSystem) running `hcimig-run.cmd` through `cmd.exe`. A script does not answer Windows as a service program does: the System log gets one Error 7009 ("A timeout was reached ... while waiting for the hcimig-vmtools service to connect") for each start the service saw; expected, the script runs on ([after-migration.md](after-migration.md), 5.2) |
| Tries | 3 starts | 5 tries per start, 5 starts |
| Removes itself | unit or lines always; `/var/lib/hcimig-tools` after success only. While the last report is still tried (row "Reports"), all of it stays, a day at most | service and `hcimig-firstboot` always, in the same way after the last report; `hcimig-vmtools` copy after success only |
| Log (stays) | `/var/log/hcimig-vmtools.log` | `%SystemRoot%\Temp\hcimig-vmtools.log`, `%SystemRoot%\Temp\VMOptimizationToolsInstallResult`; `%SystemRoot%\Temp\hcimig-net.log` (written by `hcimig-net.cmd` when it sets the fixed addresses again, and by `hcimig-run.cmd` when it installs the VirtIO network driver) and `%SystemRoot%\Temp\hcimig-disks.log` (written at the first start when the new-disk policy is put back, section 4.2, `finalize.registry`) and `%SystemRoot%\Temp\hcimig-vss.log` (written at the first start when the storage of shadow copies that were not copied is removed, `drop_dead_shadow_storage`, section 4.2): kept as evidence of what the first start did; the check after the cutover and the after-migration guide point to them. Delete them by hand once they are not needed |
| Tools there already (the source ran on HCI) | the installer skips and changes nothing; the step then tells HCI once that the new VM has the tools (their own program, `vtp-sangfor-vmstools-install InstallSuccess`) | the installer runs as usual |
| Changed by the platform's own installer (not hcimig's files) | its service `SangforVMSTool` and its packages; **it disables the `qemu-guest-agent` service where the system has one** (its log: "Detect qemu-guest-agent service may conflict with vmtools, try to disable it"; the package stays installed; seen on Fedora 45, 2026-12-06). Nothing else of it has been listed by us: its log above is the record | its own services and drivers; not listed by us |
| Reports | to the manager's `/api/tools-report` with a per-job code (7 days, at most 40 reports), sent by `hcimig-report`, which brings its own TLS 1.2 and always checks the manager's certificate, so an old system's own programs do not matter. Only where it cannot run: `curl`; `wget` when the system has no curl, or when its curl is too old to check the manager's key and could not agree on an encrypted connection (RHEL/CentOS 6 before 6.7). A report that reached no address (not sent, not refused) is tried again after 10 s and after 30 s more (`retry` in `report.conf`): the platform's tools installer may restart the network just before the last report. **The last word of a first start** (`ok`, `gave-up`, `up`, and how the uninstall of the old tools ended) that still reached nobody, as on a new VM that was started with its network cards disconnected, is said again by `hcimig-report later` for a day at most: within seconds after the network of the system has changed, else after pauses that grow from 1 to 15 minutes. It is written anew each time, with the addresses of that moment. A restart in between goes on with it, and the installer does not run again. Until then the files `later-<event>`, `later.waited` and `ended` are in the folder; they leave with the rest | the same (`hcimig-report.exe`; where it cannot run, PowerShell, which on a Windows 7 / Server 2008 R2 without updates cannot make the connection, and nothing is said again later); the mark of a restart is `hcimig-late.flag` |
| Windows without PowerShell 2.0 (XP, Server 2003, Vista, Server 2008, a Server Core without it; XP and Server 2003 only when the rights of the folder could be set offline, since 2026-12-24) | | `hcimig-report.exe` also writes the report (`hcimig-report.exe self ...`), and `hcimig-report.ps1` is not placed; it reads the system's name and version with `reg query` and the cards' addresses, and changes nothing |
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
| 1 | `cutover.plan` | a planned cutover starts at its time (it is not started if it cannot start within 1 hour of it); a person's Cut over drops the plan. The same limit, and the end of the wave's window, is asked again before the final copy (step 6): when the copy before it (steps 3, 4) is not finished by then, the copy goes on and the cutover does not (`latecutover.go`). One a person started: within 3 hours, or half as much again and an hour as was said | yes | untouched |
| 2 | `cutover.wait-collector` | waits for the VMware collector | yes | untouched |
| 2a | `cutover.wait-source` | the source still ends a copy that was stopped, or its agent is updating itself: the cutover starts by itself when the source is free (within 1 hour, like a planned one) | yes | untouched |
| 3 | `cutover.compare-first` | the source's change record is not proven yet, or the new VM was restarted from the boot image (or restarted otherwise) and has no record of what is on its disks since, or a cutover tried since the last good copy got through its final copy (given up, gone back from, failed after it), which leaves the new VM no record either: a copy that compares everything runs first, with the source running (no freeze, no pause of writes, nothing shut down); the final copy follows by itself. Before, that last case went straight to the final copy, which compared every disk with the source's writes paused (the lab: 24 GiB, 1 min 46 s paused) | yes | untouched |
| 4 | `cutover.catch-up` | no copy has ended well yet (since 2026-12-25), the last copy began more than 10 minutes ago, or more than about 30 seconds of copying are left: a normal copy runs first, with the source running, and again while that makes the final copy clearly shorter, at most five times and not beyond the time the final copy may start. Ahead of a planned cutover whose last copy will have begun more than an hour before it, one more normal copy runs so that it ends about 15 minutes before its time | yes | untouched (a VM read through its platform: one snapshot or checkpoint more per copy, removed at its end) |
| 5 | `tools.load` | the platform's tools image is put in the new VM's CD drive | yes | untouched |
| 6 | `pass.start` | "CUTOVER started: the final copy, with the source's writes paused for it" (or "… while the source writes on"). Freeze or quiesced snapshot if chosen. Unreadable source areas refuse the cutover (`source.unreadable`) unless accepted | yes | frozen / snapshot only |
| 6c | `copy.pace`, `copy.wait-turn` on **other** machines | while this final copy reads its source, the other copies from the same platform host or through the same site (collector, link between sites) are paused at a block boundary: their sources end the pass and remove its snapshot or checkpoint as at a normal end, what was written to their new VMs is kept, and no new copy starts from that host or site (not the destination datastore: since 2026-12-11, after release 143, a copy to the same datastore from another host and site starts as usual). Each one's record says "gives way to the cutover of <name>", and at the end "this copy goes on" or "this copy takes its place in the line again (waits for …)". They go on by themselves when this final copy has read its source; their next pass takes a new snapshot or checkpoint and reads what was written since their last good copy (all of the disk where the source keeps no record) | yes: they go on by themselves | **other sources**: one snapshot or checkpoint removed early, a new one at their next pass |
| 6b | `cutover.pause-hold` | a Linux agent with writes paused and "shut down" or "disconnect": one line says whether the pause is kept until the source is off the network, and why (chosen by whom, turned off by whom, or preselected because a database was found / the machine is in an application group). A warning when a database was found and it is not kept | yes: the job setting `pause_hold` | untouched (the pause itself is step 6) |
| 6a | `source.services` | an agent on a running machine, only when services were named for it (`stop_services`): they are stopped on the source when the new VM has answered, before the shadow copy set is taken (section 2.5); on a Linux machine at the end of its final copy, before its last moment and before its writes are paused (section 1.5). One that cannot be stopped ends the cutover here, and what was stopped is started again | yes | the named services are stopped; started again if the cutover does not happen, left stopped after it |
| 6d | `source.moment` | a running Linux machine read by its agent: the end of its final copy, which reads again what was written meanwhile until the copy shows one moment (section 1.3). When it does not get there, or the kernel's record of the writes fails, the cutover ends here (after a failed record it is tried again by itself after 10 s and 1 min) | yes | with "Also pause writes": its writes wait for this step |
| 6e | `cutover.vm-older` | the new VM still runs the boot image of an older hcimig when the final copy begins: one warning that the older image adapts the copied system, and how to use the current one (restart the new VM from it before a cutover; the next copy then compares the disks once). A record line only: it changes nothing | | |
| 7 | `cutover.retry` | a final pass whose reader went away is started again by itself | yes | as in 6 |
| 8 | `finalize.*` | the adaptation (section 4). It cannot be stopped once started | the new VM's disks change; the source is not touched | released at the end |
| 9 | `finalize.not-adapted` | warning: nothing recognised or encrypted | | |
| 9 | `finalize.starts` | the manager reads the adaptation's verdict about the first start (`RESULT starts=`). `yes`, `ide`, an encrypted system and one left as it is on purpose (`adapt=off`, or `fix_linux=0` / `fix_windows=0` for a system of that kind) go on. `no` (no driver for the new VM's disk, a volume group not found, a registry file of Windows damaged while it was written) `unknown` (the root file system could not be opened, no system found) and a system that would miss disks (no VirtIO driver in what it starts from, and more disks than IDE shows): the cutover stops here, the new VM is not switched to its own disk and not started, and it waits for a person. Where hcimig neither starts the new VM nor touches the source, only the line | yes: cut over again, start all the same, or give up | untouched, or as step 1 left it |
| 9a | `address.look` | the manager reads what the new VM's boot image saw when it asked for the source's IPv4 addresses on the new VM's own network (4.2). Nobody answered: one quiet line, the cutover goes on. It could not be seen (an image from before the look, a card without a link, no address known): the line says why and the cutover goes on as it always did. Nobody answered while the source was on its own network with those addresses: the two networks do not meet (the job's `net_apart`), and step 14 holds nothing back for the source. The source's own card answered and this cutover shuts the source down or disconnects it at step 13: expected, said in one line, and step 14 waits for the source. Nothing looks again once the source is off (the boot image ends at the switch, step 10): that the address was free at the start rests on the source's word, and a line at the end of the cutover and the report's "Address free" row say so. **Any other answer (the source is left running on that network, or another machine holds the address): the cutover stops here.** The job is `failed` at `address.look` with `source_hold.why` = `address`; it names the address, the MAC address that answered and whether that is a card of the source. The new VM is not switched and not started, and its boot image keeps running so that it can look again. A person then takes the machine that answers off the network and chooses "Look again and start" (the cutover goes on at step 10 by itself when nobody answers), or uses an override (6.1), or cuts over again. Not held, only said: a job with `address_check=warn`, a new VM that hcimig does not start ("Start the new VM" off, a hand-made destination) | yes: nothing was switched | untouched. A VMware, Hyper-V, Nutanix or SCP VM that was shut down or disconnected before the final copy (step 6) **stays off, or off the network, while the cutover waits**, however long; it is started or connected again (`power.source-on`) only when the cutover is given up (`stop` on the held machine, step `cutover.held`). Letting the cutover go on after hcimig itself put the source back: a new final copy first, with the source off again (`cutover.held`); a domain controller is refused (cut over again). **Read only**: while the cutover waits, about once a minute, and before any release goes on, the source's reader asks its platform what it says of the source now (`source.look` in the reader's record: power state, boot time or uptime, connected cards; nothing is changed). A source started (or connected) outside hcimig is written into the record at once (`cutover.held`, a warning with the time) and is **not** shut down again by hcimig: the cutover waits for a person (cut over again, or shut the source down yourself and start anyway); a domain controller is refused |
| 10 | `boot.switch-to-disk` | the new VM is powered off, its CD emptied, boot from disk, VirtIO or IDE, MACs if kept | if it fails: the job fails and **the source is untouched** | untouched |
| 11 | `cutover.handover`, `scp.place` | SCP only: the new VM is placed in its tenant. If it fails, the new VM is not started; the source is untouched, or, when it was shut down or disconnected before the final copy, stays so until a person chooses ("Hand over again", "Start outside the tenant", or give the cutover up, which brings the source back) | yes | untouched, or as step 1 left it |
| 11a | `scp.tags` | SCP only, and only with the setting `carry_tags` on (default off): the source VM's tags are put on the new VM as SCP tags (section 4.4). If it fails: one line in the record, the cutover goes on | yes (remove the tags in SCP) | untouched |
| 12 | `cleanup.agent` | agent sources with "Remove the agent" on: the agent removes itself, then shuts down or disconnects if chosen | the agent can be installed again | changed only if chosen |
| 13 | `power.source-off` | `shutdown` or `disconnect` as chosen (for a VMware, Hyper-V, Nutanix or SCP VM read without an agent both were done at step 6 already, before the final copy, and this step only records it; `power.source-on` when the cutover then did not happen); `keep` logs a skip with the words "nothing is done to the source"; as a warning when the new VM is started beside the running source (both are then on the network with one name and, where it is fixed, one address). The command line prints the same note before it starts such a cutover. A source that was off already when its final copy was to shut it down: hcimig did not shut it down and never starts it (not when the cutover does not happen, not when going back), and nothing is ordered of it here (before, it was told to shut down "(cutover complete)" and a go-back told its reader to start it); while the cutover waits for a person and before the new VM starts, its platform is asked whether it is still off, as for a source hcimig shut down (read only: one started meanwhile holds the cutover, a domain controller is refused; before, nobody looked and the new VM could be started beside it) | yes (start it / enable the cards) | only as chosen |
| 14 | `power.dest-on` | the new VM is started when the source is off, unless "Start the new VM" is off. What says so: the source's word (agent: its reported delay; platform: awaited at most 90 s), or its address, which answered this manager before the cutover and does not any more. **Read only**: the manager opens a TCP connection to that one port of the source (and closes it) every 25 s while the cutover waits, every 2 s once the source said that it is off, every 2.5 minutes while it waits for a person, and once to port 47, on which nothing listens, to tell a firewall that answers for the source. A source that says it goes off and still answers gets up to 5 minutes. Networks that do not meet (step 9a, or a tenant's subnet that does not contain the source's addresses): the new VM starts after the usual time, with a warning and a row of the check when the source did not confirm it. **Otherwise the new VM is not started** when the source's platform says the order failed or says nothing in that time, when an agent never fetched the order (it is taken back and given again when the new VM is started), when an agent said nothing and its machine still answers or its card was seen on the new VM's network, or when an agent told to disconnect said nothing (the job stops at `power.source-off`, "the new VM is ready but was not started"). It starts by itself when the source is off, unless that worked on for more than 30 minutes after the final copy. A destination that refuses the start is asked four times within about a minute (each time again only after the source's platform was asked whether the source is still off as it was for the final copy; the new VM is not started beside a source that somebody started meanwhile); then the cutover waits for a person with the source as it is (the job stops at `power.dest-on`), who has it started again or gives the cutover up, which orders the new VM off (`power.dest-off`) and then brings the source back. While a cutover waits for its source, a person can tell the source again (`source-off`), start the new VM with its network cards disconnected (`boot` `cards-off`, step `power.dest-net`), start it on their own word (`boot`, recorded as theirs), or give the cutover up (`stop`) | yes | read only: one TCP connection at a time to a port that answered before |
| 15 | `cutover.final-age` | warning when the new VM is started long after the final copy and the source still reports in | | |
| 16 | `cutover.time` | how long the cutover took | | |
| 16a | `cutover.bitlocker` | a machine read by the agent inside Windows that has BitLocker volumes: one warning that the new VM's copies of those volumes are not encrypted (Windows hands the agent the volumes decrypted) and that BitLocker is to be turned on again in the new VM. A record line only: it changes nothing on the new VM, the source or a platform | | |

Every pass, the final one included, also ends with `pass.done` (its numbers, or why it failed) and,
where they apply: `copy.verify` (a copy that compared every block), `source.written-during` (blocks
written on the running source while it was read; they were sent) and `source.unused-list-wrong` (the
source platform's list of unused areas was wrong; from then on everything is read).

A failed adaptation leaves the job `failed` with "everything is copied, but the copied system could not be
prepared for the new VM: the log says why. Cure that and cut over again, or start the new VM from its own
disk as it is". Nothing was switched, and the source is untouched.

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
| `group.copy-before` | the copy a single cutover runs first (`cutover.catch-up`, `cutover.compare-first`) runs for every machine, with every source running. Those that waited for a slower machine are copied again together before the first source goes off | yes | untouched |
| `group.wait-source` | before the first source of the group is paused, shut down or disconnected, the reader of every VM is asked whether a final copy could begin now (a question to the platform), and so is the agent of every Windows machine (a question to Windows, steps 1b and 1c in section 2.3). While another program is at work on one of them the group waits and asks again every minute; when that does not end within the time the group's copies may take, nothing is started | yes | untouched |
| (steps 6 to 11 of each machine) | the final copies start tier by tier in **reverse** start order: the last tier first, tier 1 last. Final copies read from one source host start 15 seconds apart | yes | as in step 6 |
| `power.source-off` before the final copy | a source that is shut down or disconnected before its final copy (VMware, Hyper-V, Nutanix or SCP VM read without an agent, with that choice) is told so tier by tier in the same reverse order: the sources of a tier are confirmed off before the tier before it is told. A source that does not confirm holds the group | `power.source-on` brings it back | changed only if chosen |
| `group.wait` | the machine's final copy, adaptation and `boot.switch-to-disk` are done. **Its new VM is not started**: it stays switched to its own disk, off, until every machine of the group is that far | yes, see `group.give-up` | as chosen; a Linux agent source that keeps writes paused stays paused only as long as its own guard allows (it lets go by itself after 15 minutes: a long wait is then on a source that writes again, see operations.md 6.1) |
| `group.hold` | a machine failed for good, or the others were not ready within 30 minutes (per group: `hold_after_minutes`). Nothing is started. The group waits for a person with one reason and the choices the manager gives | yes | as it is |
| `group.give-up` | a person gave the cutover up before any new VM was started. Sources that were shut down or disconnected for it are started or connected again (`power.source-on`), in start order, tier 1 first, 90 seconds between tiers. Each new VM that was switched is restarted from the hcimig image, so the next copy sends only what changed. Each machine is left `failed` with that sentence and is cut over again later. Nothing of this is done while one of these new VMs runs because somebody started it on its platform: the answer names it | this is the way back | back as before the cutover |
| `power.source-off` for the others | when every machine is ready, the sources not told yet are told what was chosen for them, again in reverse start order, each tier confirmed (or waited for at most as a single cutover waits) before the tier before it | as after any cutover | changed only if chosen |
| `group.start` | the new VMs are started tier by tier, tier 1 first (`power.dest-on` in each machine's record) | no: from here on it is a finished cutover | off or disconnected if chosen |
| `group.up` | a machine counts as up: its guest tools answer; or, where no tools are reported, the platform says it runs and the tier's wait is over (2 minutes; per group: `tier_wait_seconds`); in both cases the ports that accepted connections before the cutover accept them again; a hand-made VM counts after the wait. The record says which. The next tier starts when the tier before is up; after 20 minutes the group is held and names the machine it waits for | | |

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
| `check.before` | when a cutover starts: one look on which ports the source's main address accepts a TCP connection: the usual ones (Windows: 3389, 445, 135, 5985, 443, 80; others: 22, 443, 80, 3389, 445), those its agent reports, and where its roles usually listen; at most 24. Not with `answer_look` off | nothing: a connection is opened and closed, no data is sent |
| `check.answers` | after the new VM's start: the ports that accepted before, and the usual ones, up to six times (90 s, 3, 6, 10, 15 and 25 minutes after) and every 15 s while the system is up and a port is missing, at most 8 machines at a time | nothing, as above |
| `check.first-start` | the new system reported from its first start that it is up (4.3) | nothing |
| `check.state` | what the check says changed: checked, needs a look (with why), or "not checked yet" told once | nothing on any machine. A notification `check.look` or `check.pending` |
| `check.wave-hold` | the machine's wave was held because it needs a look, or that hold ended (the machine no longer needs a look, a person went back for it, or a person released it: audit `wave.release-hold`) | the planned cutovers left in that wave wait; nothing that runs is stopped |
| `cutover.go-back` | a person ordered **Go back** with the machine's name (6.2) | see below |
| `power.dest-off` | the power-off of the new VM for going back; and, when its platform did not start it at the end of a cutover, before its source is started again (the cutover is given up, the machine removed, or the manager was restarted meanwhile): the platform may still carry out a start that it did not answer for. The same when hcimig sees that somebody started that source, or connected it again, while the cutover still waits; a new VM that the platform says runs is not powered off then. Through SCP the order is given also when SCP shows the VM as off | the new VM is off |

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
again the network cards that were left disconnected (a start "with network cards disconnected"; not a
card that a person disconnected beside connected ones): the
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
| Cut over a running Linux machine as it is, although its final copy may not be of one point in time | `accept-live` `yes` (or `no` to take it back) | the refusal to start a cutover while the kernel does not record what is written on the machine and its writes are not paused either; and the end of a final copy that did not come to one moment (section 1.3, "One moment"): the copy is used as it is, and a file system or a database on the new VM may be damaged and not say so. Meant for a machine whose programs are stopped before | which disks and why, in the record, the Cut over dialog and the refusal | step `source.moment-accepted` (warning), the job (`one_moment`, with who and when), `cutover-check` (`moment_hold`), the check after the cutover ("needs a look") and the migration report when the copy is not of one moment, audit |
| Have a running Linux machine's writes paused for its final copy although the pause looks too short | `accept-live` `pause` (or `no` to take it back) | the refusal to start a cutover while the kernel does not record what is written on the machine, its writes are to be paused, and every copy after the first took longer than its agent lets a pause last (`--freeze-max`): its writes are paused all the same. If the final copy is not through when the agent ends the pause, it is not used and nothing is cut over, and the word is asked for again | how long the copies took and the agent's limit, in the Cut over dialog and the refusal | step `source.moment-accepted` (warning), the job (`one_moment`: `pause_at`, `pause_by`), `cutover-check` (`moment_hold`), audit |
| Cut over a machine although some disks it uses are not copied | `accept-stay-behind` `yes` (or `no` to take it back) | the refusal to cut over a machine that uses disks its platform does not give to a copy (a Nutanix VM's disks on a volume group): the new VM starts without them. Meant for disks the new VM does not need, or whose data gets there another way. Not needed when the machine is migrated with the agent inside it, which copies such disks too | how many disks, their size and the volume group, in the pre-check, the record, the Cut over dialog and the refusal | step `source.stay-behind` (warning), the job (`stay_behind`: which disks, who and when), `cutover-check` (`stay_hold`), the disks left out in the migration report, audit. One disk more asks again |
| Copy a running VMware VM although its host's clock differs from hcimig's | `accept-clock` | the wait of its first copy: VMware Tools can set the VM's clock to the host's time when the snapshot is taken and again when it is removed (section 3.1): the time in the VM can jump at the start and at the end of a copy | the host, what both clocks say, what follows and how to avoid it, on the machine's page | step `source.clock` (warning), the job (`host_clock`, with who and when), audit. Asked once for a machine; later copies and the cutover write a line |
| Test start of a domain controller's copy | `test-start` `isolated` | the refusal to make a test VM of a domain controller: it is your word that the test VM stays off every network production can reach (hcimig starts it with its cards disconnected) | the reason, in the dialog and in the refusal | step `test.clone` (warning), audit |
| How far the source's change record is trusted | `change-record` `off`, `checked`, `trusted` (or `default`); Settings per kind | `off`: none (every copy compares everything). `checked`: samples are compared. `trusted`: only what the record lists is read, and a small fixed sample. Only an admin may set `trusted` | the mode on the job and in each pass | `source.record-*`, audit. A record caught wrong is never trusted again (`source.record-missed`, `source.report-wrong`). Hyper-V: when a compare of the whole disk shows that the record left out only blocks that read as zeros, it stays in use (`source.unnamed-zeros`) |
| Start a VM whose SCP hand-over failed | `start-anyway` | placement in the tenant | where it starts, and `cutover.final-age` if the final copy is old | `power.dest-on` (warning), audit |
| Start a VM whose adaptation failed | the API action `boot` (the console shows it only after a good adaptation) | **the adaptation result**: the manager does not check it for this action. It switches the new VM to its disk, starts it if "Start the new VM" is on, and marks the job done. The source is not touched. Nothing else is skipped: the action is refused unless the cutover stopped after a final copy that copied everything (or held the new VM back because the source was not confirmed off); a machine that was only copied, or whose final copy failed, is not switched or started by it | the job's detail | `boot.switch-to-disk`, audit |
| Go on with a cutover whose new VM the platform did not switch to its own disk | `boot` (no arg) on a job that failed at `boot.switch-to-disk` after a good final copy; console "Boot from own disk…" | none: steps 10 to 14 follow as in any cutover, so the source goes off as chosen before the new VM starts. (Until 2026-12-25 nothing was ordered of the source there, and both machines were at work.) What the source wrote since the final copy is not on the new VM: when it worked on for more than 30 minutes, or its writes or its network, held for the final copy, were let go, the first order is refused with that reason, and the second one goes on from that copy | how long the source worked on after the final copy, and what is done to it | `boot.switch-to-disk`, `cutover.final-age` (warning, from 10 minutes on), audit |
| Forced stop | `stop` | none in the data: blocks already written stay. Refused once the adaptation has started. The source releases its snapshot, freeze or shadow copies; if a read hangs, it is released after 20 s anyway. If the source does not confirm within 30 s, the manager closes the pass and says so | "stopped by the operator" | `pass.stop`, audit |
| Restart the new VM from the current boot image | `reimage` | the new VM's in-memory record of its disks: the next copy compares everything once | the build it ran and the new one | `provision.reimage`, audit |
| Take a new VM back that came with another address and that hcimig did not restart | `claim-take` | the pause of a machine whose new VM another address claims to be: that it is the same VM rests on the person who compared the address with the VM's console. The boot image's key and the VM's network cards are asked for as always | the address before and now, and where to look | `bind.claimed`, `bind.address`, audit |
| Resume | `resume` | none; it lifts `pause` | | `job.option`, audit |
| No snapshot | agent flag `--no-snapshot` (Windows) | the shadow copies: every volume is read while Windows runs, and what is written meanwhile may not fit together on the new VM. The cutover is held until `accept-live` (above) | `source.open`: "no shadow copies are made (--no-snapshot)", and a warning for each volume | the pass, the job (`shadow`), migration report |
| Freeze off | job option "Pause writes during the final copy" off | VMware: no quiesced snapshot (the disks are as after a power cut). Linux agent: nothing is paused; the final copy reads again what was written meanwhile until it shows one moment, and is not used when it cannot. For every other kind of source the option is always off: hcimig has nothing to pause there, and a request for it is not kept (`job.option` says so) | `pass.start`: "quiesce source: false" | job record, migration report |
| Shadow copy set off | job setting `shadow_set=off`, or agent flag `--no-shadow-set` (Windows agent) | the volumes of one copy are from moments seconds apart, and no application's writer is asked | `source.vss`: "a shadow copy per volume ... seconds apart" | the pass, the job (`shadow`), migration report |
| Services to stop for the final copy | job setting `stop_services` (Windows and Linux agent) | none: it adds a stop of the named services on the source (sections 1.5 and 2.5) | the cutover dialog and `source.services` | job record, migration report |
| Guest tools off | Settings "Install the HCI tools" off, or `guest_tools=off` | the tools install at first start (Windows still gets the VirtIO driver) | "guest tools: not asked for" | the adaptation log, `api` event |
| Old platform's tools stay | Settings "Remove the old platform's tools after migration" off, or `remove_old_tools=off` | none: the old platform's tools stay in the new VM as they were copied, their services as they were | `RESULT oldtools=off`; the machine's page "Left installed (removal off)"; a line in the report's list of things to do | adaptation log, `api` event |
| Fixed IP settings off | Settings, or `restore_ip=off` | Windows fixed IPv4 settings are not set again | `RESULT network=off` | adaptation log |
| Start a new VM although its copied system may not start | `boot` (no arg) on a job whose `source_hold.why` is `adapt`; console "Start anyway"; `hcimig ctl start-held <job> anyway --yes` | the wait of step 9 (`finalize.starts`): the new VM is switched to its disk and started, and the source is treated as this cutover was set up. The look at the source's address comes after it and can still hold the start | the confirmation names the reason | `finalize.starts` (warning): "a person let the cutover go on although ..."; audit |
| Start a new VM although its source's address answers | `boot` (no arg) on a job whose `source_hold.why` is `address`; console "Start anyway"; `hcimig ctl start-held <job> anyway --yes` | the wait of step 9a: the new VM is switched to its disk and started while the address still answered at the last look. Two machines may then hold one address | the confirmation names the address and the MAC address | `address.look` (warning): "a person started the new VM although ... on its network", with the age of the final copy; audit |
| Start a new VM although its source has not confirmed that the services stopped on it stay stopped | `boot` (no arg) on a job whose `source_hold.why` is `services`; console "Start the new VM"; `hcimig ctl start-held <job> anyway --yes` | the wait `source.services-stay` (2.5): the new VM is started, and the source's agent may start these services again beside it. Refused for a domain controller whose directory service was stopped | the confirmation names the services | `source.services` (warning): "a person started the new VM although the source had not confirmed ..."; a row of the check after the cutover until the source has said what became of them; audit |
| Start it with its network cards disconnected | `boot` `cards-off` on the same hold (Sangfor HCI, a VM not handed to SCP), or on a cutover that waits until its source is off (Sangfor HCI, also through SCP; not for a domain controller, nor where a hook decides about the start); the job's `source_hold.cards_off` says whether it is offered | none on the network: every card of the new VM is set to disconnected at the switch, or before the start, and read back (`connect=off`); a card that is still connected stops the start. **Changes the new VM**: its cards stay disconnected until a person connects them (`connect-cards`, or on the platform); where the cutover waits for its source, until that is off: hcimig then connects the ones it had disconnected | what it does, and to connect the cards afterwards | `address.look` (warning), `boot.switch-to-disk` (field `cards`), the job's detail, audit |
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
| `claim-take`, `claim-keep`, `claim-recreate` | | another machine claims to be the new VM: take it as the same VM with another address (only while the new VM is silent; nothing is changed on it), keep the first (only while that one reports), or delete the new VM and create it again |
| `sync` | | one copy; the source is read, nothing else |
| `verify` | `verify` | one copy that re-reads the new VM's disks and compares every block |
| `update-agent` | `update-agent` | the agent on the source replaces its program with the manager's release and starts again (section 1.4) |
| `cutover` | | the cutover (section 5) |
| `cutover-at` | `plan-cutover` | plans the cutover for a time, or `off` |
| `interval` | | the time between automatic copies |
| `source-after` | `source-after` | `keep`, `disconnect`, `shutdown` or empty (nothing chosen: nothing is done). Refused once the cutover has started |
| `virtio` | | `on` or `off` |
| `settings` | `settings` | what hcimig does for this machine from its next copy on: `limit_mbps`, `path`, `freeze`, `start_destination`, `keep_agent`, `keep_mac`, and until the new VM is made `cpus` and `memory_mb`, the size it is made with (a JSON object with only what changes). Refused once the cutover has started; `keep_mac` also for a VM a person made by hand. Nothing on the source or on a platform changes when it is saved: `keep_mac` changes which MAC addresses the new VM gets at the cutover (step `boot.switch-to-disk`) |
| `rename` | | the name the new VM will be made with. Only until the new VM exists (also after a failed creation that made none); afterwards the VM is renamed on its platform. Nothing on the source or on a platform changes |
| `accept-unreadable` | | see 6.1 |
| `accept-role` | | see 6.1. Records a person's word with the job; nothing on the source, a platform or the new VM changes when it is given |
| `accept-live` | | see 6.1. Records a person's word (with who and when) with the job; nothing on the source, a platform or the new VM changes when it is given |
| `accept-stay-behind` | | see 6.1. Records a person's word (with who and when) with the job; nothing on the source, a platform or the new VM changes when it is given |
| `accept-clock` | `accept-clock` | see 6.1. Records a person's word (with who and when) with the job and starts the first copy |
| `change-record` | | see 6.1 |
| `stop` | | stops the running copy (6.1), or takes back one that waits |
| `stop-retry` | | cancels a pending automatic retry; a copy that was given up because its source did not report is ended there and not taken up again |
| `pause`, `resume` | `pause`, `resume` | nothing starts by itself while paused; a running copy is stopped |
| `reimage` | | restarts the new VM from the current boot image. When a cutover had given it the source's MAC addresses (`keep_mac`), it gets its own back first, on HCI and through SCP (since 2026-12-25; the record names them): the source is on the network with the others. If the platform refuses that, the VM stays off. The next cutover gives it the source's again. Through SCP, a VM that was switched to its own disk gets its CD drive first in the boot order again, its disks on VirtIO and the guest type Linux, as it was made, and is started only when SCP shows the image in the drive and the CD drive first. Until 2026-12-25 such a VM started from its own disk, the migrated system beside its source. After a cutover that was given up the manager does this by itself; where it fails it is tried again after 1, 2, 5, 10, 15 and 30 minutes and then every hour, for a day (not when the VM is gone or the platform refuses the sign-in, and never a VM that runs from its own disk by then). A machine that had failed because its new VM never reported in is waited for again (`provisioned`). Sangfor HCI: network cards left disconnected are connected again first (since 2026-12-11; a warning line in `provision.reimage` names them) |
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
| `delete` | `remove` | deletes the job record only. The new VM stays as it is (the manager log names it). So does the source, unless hcimig shut it down or took it off the network for a cutover that did not finish: its reader is then told to start or connect it again, and when no reader reports the manager log says that the source is still off. Refused while a copy runs. With the argument `with-vm` (the console: "Also delete the new VM", never ticked by default) the new VM hcimig made for this machine is deleted on its destination with its disks first, and what reported in as that VM is forgotten; if the VM cannot be deleted the machine is not removed. Never for a finished migration, never on a destination hcimig does not operate; the source is never deleted. hcimig cannot undo it: the copy is made again from the start (on HCI and SCP the deleted VM is in the platform's recycle bin for a time, see section 4.1) |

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
pgrep -a -f 'hcimig thaw-guard'; cat /run/hcimig-paused   # nothing: no writes are paused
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
cat /etc/udev/rules.d/70-hcimig-net.rules /etc/udev/rules.d/99-hcimig-disks.rules
cat /etc/dracut.conf.d/99-hcimig.conf; grep -n '^MODULES' /etc/initramfs-tools/initramfs.conf
ls -l /etc/lvm/devices/*.hcimig-* 2>/dev/null; grep -n hcimig /etc/lvm/lvm.conf /etc/lvm/lvmlocal.conf 2>/dev/null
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
  with `hcimig-` once the job is done or deleted (Data Protection > Protection Domains; one that holds
  a backup product's snapshot goes when that snapshot has gone), and the VM in
  no domain again, or still in the one it was in (with "existing": that domain's VMs and schedules as
  before; hcimig's last out-of-band snapshots there expire within 7 days).
- HCI source: CD drive, boot order and memory as before; the boot image file on the datastore.
- Sangfor SCP source: no snapshot whose name starts with `hcimig-`; the VM no longer "Backing up";
  CBT on or off as agreed; the platform's own backup and DR policies unchanged; no VM or image
  `hcimig-collector-*` unless a collector is deployed (a removed one is in SCP's recycle bin until SCP
  empties it).
