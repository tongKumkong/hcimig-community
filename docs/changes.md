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
| Source machine (Linux agent) | program `/usr/local/sbin/hcimig`, node file `/var/lib/hcimig/node.json`, unit `/etc/systemd/system/hcimig-agent.service` (or one line in `/etc/rc.local`), log spool | install command | No, by default: removed after cutover (`cleanup.agent`). Yes, when "Remove the agent" is off | `systemctl status hcimig-agent`, `hcimig logs` | `sudo /usr/local/sbin/hcimig agent --uninstall` |
| Source machine (Linux agent) | private kernel trace instance `instances/hcimig` (write record) | first copy, until the agent stops | No | `ls /sys/kernel/tracing/instances/` | stop the agent; it is removed at close |
| Source machine (Linux agent) | file systems frozen (`FIFREEZE`) | final copy only, when "Also pause writes during the final copy" is on (off by default; otherwise one `sync`, nothing held) | No: thawed when the new VM has every disk stored (before it adapts the system), or by the guard after 60 min | step `source.freeze` / `source.thaw` | automatic; the guard process thaws if the agent dies |
| Source machine (Windows agent) | program `%ProgramFiles%\hcimig\hcimig.exe`, node file `%ProgramData%\hcimig\node.json`, scheduled task `hcimig-agent`, log spool | install command | No, by default (`cleanup.agent`) | `schtasks /Query /TN hcimig-agent /V /FO LIST` | `hcimig.exe agent --uninstall` |
| Source machine (Windows agent) | VSS shadow copies; ETW session `hcimig write tracking` (Windows 7 / 2008 R2: `NT Kernel Logger`); test file `write-tracking-test.bin` | each copy; ETW from the first copy until the agent stops | No | `vssadmin list shadows`, `logman query -ets` | automatic; leftovers removed at the next copy |
| Source machine (agent) | network cards disabled, or shut down | cutover, only if chosen | Disabled: yes. Shut down: yes | step `power.source-off` | enable the cards / start the machine |
| Source platform (VMware) | temporary snapshot `hcimig-m<id>-<time>` | each copy of a running VM | No | step `source.snapshot`, vSphere snapshot list | automatic; by hand if the record says "WAS NOT REMOVED" |
| Source platform (VMware) | changed-block tracking (CBT) switched on | first copy, unless switched off in Settings | **Yes** | VM option `changeTrackingEnabled` | switch it off in vSphere |
| Source platform (VMware) | NICs "Connected" off, or guest shutdown / power off | cutover, only if chosen | Yes | step `power.source-off` | tick "Connected" again / power on |
| Source platform (VMware) | collector VM and its ISO | only when an operator deploys one | Yes, until removed | VM annotation "hcimig collector" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Hyper-V) | checkpoint per copy, RCT reference points, host agent service (task `hcimig-hyperv-host`) | each copy / while the host agent is installed | Checkpoints no; reference points until the job's cutover, or until the job is detached or the host agent removed | step `source.snapshot`, `source.refpoint` | automatic; **Remove** on the host (`cleanup.host-agent`) |
| Source platform (Hyper-V) | VM Notes text and NICs disconnected from their switch | cutover, only if "disconnect" chosen | Yes | VM Notes | reconnect each adapter to the switch named in the Notes |
| Source platform (Hyper-V) | guest shutdown (`Stop-VM`), before the final copy | cutover, only if "shut down" chosen | Yes, once the cutover has happened; started again if it does not | step `power.source-off`, `power.source-on` | start the VM |
| Source platform (Nutanix) | collector VM `hcimig-collector-xxxx` and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM description "hcimig collector: created by hcimig, safe to delete when no migration is running"; image annotation names hcimig | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`) |
| Source platform (Nutanix) | snapshot, then a temporary volume group opened for an hcimig iSCSI name (or, when iSCSI cannot be used, one temporary image per disk) | each copy | No: removed at the end of each copy | step `source.snapshot`, `source.volume-group`, `source.image` | automatic; names start with `hcimig-` |
| Source platform (Nutanix, **on by default**: the machine's setting "Track changes with a protection domain" = Automatic; proven by a whole migration on one cluster, AOS 7.3) | a protection domain `hcimig-<vm>-m<owner>-pd` holding only this VM, for a VM that is in no protection domain, and its local out-of-band snapshots (kept 7 days by the cluster at most); instead of the plain snapshot each copy reads one of them through a temporary volume group | first copy | **Yes** while the migration runs: the domain and the snapshots of the last copies (at most two); removed when the job is done or deleted, or by the next copy after the setting is switched off | Prism > Data Protection, step `source.snapshot` (`protection_domain`, `pd_snapshot`) | automatic; to not have it at all, set the machine's setting to Off (job param `nutanix_pd=off`) before its first copy; by hand: delete its snapshots, remove the VM from it, delete the domain |
| Source platform (Nutanix, only when the setting is "Also use the VM's existing protection domain"; untested) | for a VM that is already in a protection domain: hcimig's own local out-of-band snapshots in **that** domain. Each covers every VM of the domain | each copy | The snapshots of the last copies (at most two) while the migration runs; the last ones expire by themselves after 7 days. Nothing else of the domain changes | Prism > Data Protection > the domain's local snapshots, step `source.snapshot` | automatic; delete hcimig's snapshots by hand only if needed (they are the out-of-band ones taken while the migration ran) |
| Source platform (HCI source, untested) | CD drive set to the boot image, boot order CD first, VM powered on | start of the migration of a powered-off VM | No: put back when the job is done or deleted (`hci-source.restore`). The image file stays on the datastore | the job's list of changes | automatic; by hand from the recorded original values |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | temporary snapshot `hcimig-m<id>-<time>`; the VM locked "for backup" (shown as "Backing up"); one read-only disk port per disk on a cluster node | each copy, also of a running VM | No: ports closed, lock ended and snapshot removed at the end of the pass. The lock ends by itself within 5 minutes after a reader that died | step `source.snapshot`, `source.snapshot-remove`; SCP's operation log | automatic; a leftover snapshot is removed by the next copy, or delete it by name in SCP |
| Source platform (Sangfor SCP source, run on SCP 6.12.0 only) | changed-block tracking (CBT) switched on for the VM | first copy, unless switched off in Settings; never when it is already on | **Yes** | SCP: the VM's CBT state | switch it off in SCP when no backup product uses it |
| Source platform (Sangfor SCP collector, untested) | collector VM `hcimig-collector-xxxx` (admin project, chosen resource pool) and its ISO image of the same name (an update adds `-<hash>`) | only when an operator deploys one | Yes, until removed | VM and image description "hcimig collector: created by hcimig, safe to delete when no migration runs" | **Remove** on the connection (`collector.remove`, `cleanup.collector-iso`): the VM goes to SCP's recycle bin |
| New VM | created on the destination; its disks receive the copy | set-up | Yes (it is the result) | the job | delete it on the destination |
| New VM | adaptation of the copied system (`finalize.*`) | cutover, after the final copy | Yes | step ids in section 4 | section 4, per change |
| Destination platform (HCI) | boot image file on the datastore; VM switched to its disk; tools image loaded | set-up / cutover | Image: yes | step `boot.switch-to-disk`, `tools.load` | delete the image when no VM uses it |
| Manager | job record, trail, audit log `logs/audit.jsonl` | always | Yes | console, `/api/audit`, bundle | not undone: it is the audit trail |

---

## 1. Linux agent source

### 1.1 Install

The install command shown under "Add a machine" downloads the program with `curl` (with `wget` when
that curl cannot speak TLS 1.2, as on RHEL/CentOS 6 before 6.7; the SHA-256 check of the file decides
either way) and runs `sudo env HCIMIG_ENROLL=<code> ./hcimig agent --manager '<url>'` (without `sudo`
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
| Node file | `/var/lib/hcimig/node.json` | dir 0700, file 0600 | JSON: the manager URL with its certificate pin (`#sha256=`), the node id, the node secret, the name. The install code is never written to disk |
| Service with systemd | `/etc/systemd/system/hcimig-agent.service` (0644), link in `multi-user.target.wants` | | `Restart=on-failure`, `RestartSec=10`, `RestartPreventExitStatus=3`, after `network-online.target`. The description says how to remove it. Then `systemctl daemon-reload`, `enable`, `restart` |
| Service without systemd | one line in `/etc/rc.local`, ending `# hcimig-agent` (a line of an earlier install is replaced); `/var/lib/hcimig/loop.pid` and `agent.pid` (the process numbers of the loop and of the agent it runs) | file made 0755 | a restart loop (`/bin/sh -c ... hcimig-agent-loop`) that starts the agent again 10 s after a failure and ends when the agent ends with exit code 0 (removed, or stopped on purpose) or 3 (no longer known to the manager), or when the program is gone. It ignores the hang-up signal, so it outlives the terminal it was installed from. A second install starts a new loop, which stops the agent of the one before (a `kill` of the process in `agent.pid`, only when its command line names hcimig); the old loop then ends by itself. `HOME` is set to `/root` when rc.local gives none. Put before a final `exit 0`. A new file starts with `#!/bin/sh`. The loop is also started at once. Nothing watches the loop itself: when the loop is killed, its agent runs on but is not started again after that until the next start of the machine or the next install (seen on the lab, CentOS 6) |

systemd is used when `systemctl` exists and `/run/systemd/system` exists.

The installer waits up to 10 minutes for the service to report in, and reports the outcome to the
manager (`agent.install` or `agent.install-failed`). On failure it collects, read-only:
`systemctl status`, `journalctl -u hcimig-agent -n 40`, the `rc.local` line, `ps`, the spool tail and
the last SELinux AVC line from `/var/log/audit/audit.log`.

### 1.2 Idle

- The agent runs as root. It polls the manager over HTTPS with the pinned certificate
  (`/api/node/poll`, `/api/node/register`, `/api/node/logs`, `/api/node/report`). It opens no listening
  port.
- Log spool: `/root/.cache/hcimig/log-spool-<hex>/` (dir 0700, files 0600): `events.jsonl` (rotated,
  4 files, 64 MB together by default), `state.json`, `agent.log` (rotated `agent.log.1`, `.2`).
  Secrets are masked before writing.
- Disks are not read while idle. Once the first copy has started, the write record (1.3) keeps running
  until the agent stops.

### 1.3 Copy

| Part | What happens | Step |
|---|---|---|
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

### 1.3a Software RAID read as plain disks (the default; run on the lab on 2026-12-06 with CentOS 6.6 and Rocky 9.6)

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
disconnect or shut down (section 5).

### 1.6 After the job

With "Remove the agent from the source after cutover" on (the default), the manager sends `uninstall`
(step `cleanup.agent`). The agent waits up to one minute for a running copy, otherwise refuses. It
removes:

- in the spool directory, only `events.jsonl[.N]`, `state.json[.tmp]` and `agent.log[.N]`; other files
  are kept and reported;
- the service: `systemctl disable`, the unit, `daemon-reload`, and lines ending `# hcimig-agent` in
  `/etc/rc.local`; without systemd also `loop.pid` and `agent.pid` in `/var/lib/hcimig`. A removal run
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
sudo /usr/local/sbin/hcimig agent --uninstall --log-spool /root/.cache/hcimig/log-spool-<hex>
```

It prints one line per item (`removed`, `not found`, `LEFT`) and `result: <state>`, and exits 1 unless
everything was removed. The "Clean up" part of the machine's page shows the exact command when the
agent was offline.

---

## 2. Windows agent source

### 2.1 Install

The install command runs PowerShell (2.0 or later): it downloads `hcimig.exe` into the current folder
and runs `hcimig.exe agent --manager '<url>'`. Run as Administrator, it installs itself, and the
command then deletes the downloaded `hcimig.exe` from the current folder (the installed program is its
own copy). The downloaded file stays when nothing was installed.

| Item | Path or name | Notes |
|---|---|---|
| Program | `%ProgramFiles%\hcimig\hcimig.exe` | copied through `hcimig.exe.new` and a rename |
| Node file | `%ProgramData%\hcimig\node.json` | content as on Linux. ACLs set with `icacls`: folder `/inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F`, file `*S-1-5-18:F *S-1-5-32-544:F` (SYSTEM and Administrators only) |
| Scheduled task | `hcimig-agent` (`%SystemRoot%\System32\Tasks\hcimig-agent`) | created from `%ProgramData%\hcimig\task.xml` (deleted afterwards) with `schtasks /Create /XML /F`, then `/Run`. Two triggers: at the start of Windows, and every minute. Runs as SYSTEM (`S-1-5-18`) with highest privileges, no battery limits, no time limit, restart every minute on failure (999 times), one instance: while the agent runs the minute trigger does nothing, and an agent that was ended or crashed is started again within a minute. An agent installed by an earlier build (start-up trigger only) that has updated itself makes its task anew once, with the same command line and the second trigger, and says so in its log. A second copy of the service agent on one machine ends at once (a named lock of Windows, `Global\hcimig-agent-service`). The description says how to remove it |

The installer waits up to 30 s for the process to start and up to 10 minutes for the service to report
in. On failure it reports `schtasks /Query /V` and the spool tail.

### 2.2 Idle

As on Linux: outbound HTTPS only, no listening port. The task runs as SYSTEM, so the spool is in
`%SystemRoot%\System32\config\systemprofile\AppData\Local\hcimig\log-spool-<hex>\`.

### 2.3 Copy

| Part | What happens | Step |
|---|---|---|
| Reading | Raw reads of `\\.\PhysicalDriveN`. The inventory (disks, volumes, registry values) is read again every 5 minutes while no copy runs (less often where that takes long) and sent to the manager only when something changed. Nothing is written to the disks | `source.open`, `inventory` |
| VSS | One shadow copy per fixed NTFS or ReFS volume, through WMI `Win32_ShadowCopy.Create(<volume>, 'ClientAccessible')`. Their ids are written to `%ProgramData%\hcimig\shadows.txt` (0600). Deleted at the end of the pass. Leftovers from a crash are deleted at the start of the next pass | `source.vss` |
| NTFS bitmap | The free-cluster bitmap of each NTFS volume is read from its shadow copy (`FSCTL`), so free space is not read or sent | |
| Page and hibernation files | Not read, like free space: `pagefile.sys` and `swapfile.sys` in the root of each NTFS volume, any other page file the registry names (`Session Manager\Memory Management`: `ExistingPageFiles`, `PagingFiles`), and `hiberfil.sys`. Their places on the disk are asked of the shadow copy (`FSCTL_GET_RETRIEVAL_POINTERS`, read-only). On the new VM the files exist with their size and their content is zeros; Windows sets them up anew at its first start. **A crash dump waiting in the page file after a blue screen is not carried over.** Only a plain file with the system mark is treated this way: a link, a folder, a compressed file or an ordinary file of that name is copied in full, and the record says why. The registry is read, not changed | `source.vss` (fields `files`, `fs_files_not_read`) |
| File names in the record | When blocks differ that the write record did not name, the agent asks the shadow copy which files hold up to 32 of them (`FSCTL_LOOKUP_STREAM_FROM_CLUSTER`, read-only) and puts at most 8 path names into the warning (Windows 7 / 2008 R2 does not answer this for a shadow copy: the warning then says so, with the cluster number for `fsutil volume querycluster`). These path names reach the manager, the trail and the diagnostics bundle; file content does not | `disk.send`, `source.record-wrong` (field `owners`) |
| Write record | ETW kernel session named `hcimig write tracking` (Windows 8 and later, private system logger; the Windows version decides, 6.2 and later), disk I/O events. A session left by an earlier run is stopped and started again. Windows 7 / 2008 R2: uses `NT Kernel Logger` only if no other program owns it, with the marker `%ProgramData%\hcimig\kernel-logger-started`; if another program owns it, write tracking is off for that copy, the record says so, and the next copy tries again (Windows' own tasks take this session for minutes at a time). If something else ends hcimig's session, hcimig does not stop a session of that name again (it may be the other program's by then), removes its marker, and starts a new session at the next copy, which compares everything. Buffers 64 KB, at most 32 MiB. Self-test: a 1 MiB file `%ProgramData%\hcimig\write-tracking-test.bin` is written (it must be on NTFS) and the trace must show it. The session, the marker and the test file are removed when the agent stops, and when hcimig is removed: the removal ends write tracking first, and also stops a session that an agent ended by force left running (the `NT Kernel Logger` only when the marker says hcimig started it) | `source.record-*` |
| Free space taken into use | A copy that relies on the write record also reads the areas that were free space (or a page file) at the copy before and belong to a file now, written or not: the new VM holds zeros there, and Windows hands out clusters without writing them (a file made larger ahead of its data, the storage area of a shadow copy). The agent keeps the lists of the last 8 copies in memory; nothing is written on the source for it | `source.changed-areas` |
| Shadow copy storage | The files in which Windows keeps its shadow copies (`System Volume Information\*{3808876b-c176-4e48-b7ae-04046e6cc752}`) are found on each shadow copy (directory listing and `FSCTL_GET_RETRIEVAL_POINTERS`, read-only). Windows opens these files for nobody, SYSTEM included, unless the program holds the backup privilege: the agent enables `SeBackupPrivilege` in its own process for this (nothing on the machine is changed; it ends with the process). **The store of each shadow copy (`{its id}{3808876b-…}`) is not read, like a page file: on the new VM these files exist with their size and their content is zeros.** Windows itself names them as not to be backed up (`FilesNotToBackup`), and it drops the shadow copies of a copied volume at the first start of the new VM whatever was copied (seen on three migrations of Windows Server 2022: Volsnap event 29, "the shadow copies of volume C: were aborted during detection"). **Restore points and previous versions of the source therefore do not come along; the source keeps its own, and Windows makes new ones on the new VM.** The empty store files would stay in `System Volume Information` on the new VM and take their size from the volume's free space (lab, Windows Server 2022: 35 files, 4.2 GiB of a 40 GiB volume); from the release after 76 the new VM deletes them at its first start (the row on `drop_dead_shadow_storage` in section 4, "The new VM"). The catalogue (the file named `{3808876b-…}` alone, small) is read at every copy like any file and is never used to check the write record. The same holds, on a volume made of pieces on several disks (Windows' own mirror, spanned, striped), for the boot status files `\Boot\bootstat.dat` and `<system root>\bootstat.dat`: Windows' boot programs write them to one disk only, so the halves of a mirrored system volume differ there without a write Windows saw (found on a lab Windows Server 2022, where the compare before the cutover took it for a missed write). If a store cannot be found on the shadow copy, the record of the copy says so, it is read like any file, and a difference found there makes every block be compared. Until release 74 the stores were read again at every copy (2.6 to 4 GiB a copy on the lab's Windows Server 2022) | `source.vss` (fields `files`, `fs_files_not_read`) |

The agent flag `--no-snapshot` reads the live disks without VSS ("crash-consistent at best"). The
manager never sends it; a person must start the agent with it.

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

### 2.6 After the job

As on Linux (`cleanup.agent`): the task is deleted (`schtasks /Delete /TN hcimig-agent /F`), the node
file, the spool files, the program and the empty `hcimig` folders are removed. A running program
cannot delete itself: a one-time scheduled task `hcimig-remove` (system account, script
`%SystemRoot%\Temp\hcimig-remove.ps1`) deletes it, and after it the program's own folder
(`C:\Program Files\hcimig`) when nothing else is in it. The task runs at once (it tries for two minutes)
and again at every start of Windows until the file is gone, so a source that is shut down at cutover is
finished at its next start; then the task deletes itself and its script. If hcimig has been installed
again by then, the task leaves the program alone and only removes itself; the installer also deletes a
task an earlier removal left. Where the task cannot be made (a program run by hand without
Administrator), a PowerShell helper waits for the process to end (at most 300 s) and deletes the file
(10 tries, 2 s apart); if that cannot start either, the file and then its folder are marked for deletion
at the next restart (`MoveFileEx` delay-until-reboot). The result says `after-exit` or `at-restart` in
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
| Quiesced snapshot | final copy with "Hold writes" on | No | falls back to crash-consistent if VMware Tools do not run or quiescing fails |
| Leftover snapshots | next copy | | hcimig's own are removed; another manager's stop the copy; a snapshot not made by hcimig stops the copy (consolidate it first) |
| CBT: `ReconfigVM_Task changeTrackingEnabled=true` | first copy, unless Settings "Let VMware record which disk areas change" is off | **Yes. No code switches it off** | VM advanced settings; switch it off in vSphere |
| Disk read over NFC (port 902 of the ESXi host): ESXi 7 and later refuse a running VM's disk files over HTTPS (HTTP 500), so the base disk the snapshot froze is opened **read-only** through the host's NFC service with a one-time ticket (`NfcGetVmFiles`) and read by offset, the stream encrypted and pinned to the host's certificate | each copy of a running VM whose disk the HTTPS file access refuses | No: nothing is written; the session ends before the snapshot is removed | log line "disk ... is read over NFC"; an NFC session in the host's log |
| Snapshot to create CBT files on a powered-off VM | first copy with CBT and "skip unused areas" | No | created and removed at once |
| `disconnect` | cutover, if chosen | Yes | "Connected" and "Connect at power on" off on every card; port group and MAC unchanged. Undo: tick both again |
| `shutdown` | cutover, if chosen: **before the final copy**, so that nothing the VM writes is missed; the final copy then reads the disks of the powered-off VM, without a snapshot. After the cutover instead (the order of earlier releases) with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`PowerOnVM_Task`, step `power.source-on`); while an automatic try of the final copy is pending it stays off | `ShutdownGuest`, then `PowerOff` if the guest is still running after 10 minutes. Undo: power on. **The order "before the final copy" and the start after a cutover that did not happen are tested on fakes only, not yet run against a real vSphere** |
| Collector VM | only when an operator deploys one | Yes, until **Remove** | no disk, one e1000 card, ISO `hcimig/hcimig-collector.iso` on a datastore, annotation "hcimig collector: created by hcimig, safe to delete when no migration is running". **Remove** deletes it only if the annotation is there (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); the ISO stays if vSphere cannot be reached |

A powered-off VM is read without a snapshot. Disks are read as files through the datastore's HTTP
interface.

### 3.2 Hyper-V

Tested on one real host on the lab (Windows Server 2022): Linux guests of generation 1 and 2
(2026-12-06 and 07) and running Windows Server 2022 guests of generation 1 and 2 migrated whole
(2026-12-10). Not run: a failover cluster or shared storage, another host version (the check on the
host says "not tested with this Windows version" there).

| Change | When | Stays? | Notes |
|---|---|---|---|
| Host agent `hcimig hyperv-host` (a service since 2026-12-07; run on the lab on one host (Windows Server 2022, 2026-12-07): install, restart of the host, a killed service, removal) | the console's command, run by a person on the host in PowerShell as Administrator | until it is removed | Program `%ProgramFiles%\hcimig\hcimig.exe` (the same place as the agent's). Identity file `%ProgramData%\hcimig\hyperv-host.json`: the host's own id and secret, readable by SYSTEM and Administrators only; the join code is never written. Startup task `hcimig-hyperv-host`: runs `hcimig.exe hyperv-host --manager URL --foreground --node-file ...` as SYSTEM at the start of Windows and every minute, one instance at a time (the same triggers and settings as the agent's task). A request file `hyperv-host.request` in the same folder for a few seconds when a new install or `--uninstall` asks the service to stop. It starts reader processes. Logs: its own log spool and its readers' in the system account's cache folder (`C:\Windows\System32\config\systemprofile\AppData\Local\hcimig`). With `--foreground`, or in a shell that is not elevated, it runs only while its window is open, installs none of this, and its readers' log spools are in the user's cache folder |
| Checkpoint `hcimig-<job>-<UTC time>` (`Checkpoint-VM`), or a recovery checkpoint when RCT is usable (configuration version 8 or later) | each copy | No: `Remove-VMSnapshot` at the end; leftovers of the same job at the next copy; other jobs' checkpoints are only noted | If checkpoints are disabled on the VM, the copy is refused. A recovery checkpoint is asked for with the guest's help first (application-consistent). When Hyper-V refuses that (a guest without Hyper-V's backup service: a Linux without `hyperv-daemons`, a guest that is still starting; error 32770), it is taken without the guest (crash-consistent: the disks as after a power loss) and the record says so with Hyper-V's reason (since 2026-12-06; before, such a guest could not be copied). After each copy Hyper-V merges the checkpoint's differencing file (`.avhdx`) back into the disk by itself. If that merge fails (Hyper-V's event 19100 in its VMMS Admin log, which the host agent only reads), the VM keeps running on the differencing file with nothing lost; the record says so in Hyper-V's words (step `source.snapshot-remove`) and the copy goes on. Hyper-V merges at its next checkpoint operation or when the VM is shut down; the next copy's checkpoint is that operation, and when Hyper-V changes the chain of disk files while that checkpoint is taken, the host agent reads the list again (it does not fail the copy) and asks Hyper-V's log only about its own operation; if the file is still there after the migration, merge it in Hyper-V Manager (Edit Disk, Merge) with the VM off |
| RCT reference points | each copy | at most 2 per job, recorded in `<cache folder>\hcimig\hyperv-refpoints` of the account the host agent runs as (the system account for the service) | removed after the job's cutover (since 2026-12-07: the manager tells the host agent, step `source.refpoint-remove`; before, they stayed until the next line's cases), and when the job is detached or the host agent is removed. Only those hcimig made for that job; another product's reference points are never touched. Points that could not be removed are listed there |
| `disconnect` | cutover, if chosen | Yes | the old switch and VLAN of each adapter are written to the VM's Notes (`Set-VM -Notes`) and the job's record, then `Disconnect-VMNetworkAdapter`. Undo: connect each adapter to the switch named there |
| `shutdown` | cutover, if chosen: **before the final copy** (since release 128, 2026-12-10), so that nothing the VM writes is missed; the final copy then takes its checkpoint of the VM that is off and reads only what Hyper-V reports as written. After the cutover instead (the order of earlier releases) with the job setting `shutdown_order=after`, and when the shutdown before the copy did not work | Yes, once the cutover has happened. If it does not happen (the final copy failed for good or was stopped, the guest could not be adapted, the new VM could not be switched to its own disk), hcimig starts the VM again (`Start-VM`, step `power.source-on`); while an automatic try of the final copy is pending it stays off | `Stop-VM -Force` (the guest's own shutdown through integration services). Undo: start the VM. Lab, 2026-12-10, a Windows Server 2022 guest: in the old order the source ran 63 s past the final copy's checkpoint and three rounds of a test writer were on the old VM only |
| Removal | **Remove** on the host, or `hyperv-host --uninstall` on it | | `cleanup.host-agent`: stops the readers (each removes the checkpoint of the copy it was making; waits up to 45 min; refuses if one still runs), then deletes the task `hcimig-hyperv-host` and `hyperv-host.json`, removes the program and the spools, removes the `hcimig` folders that are then empty, and drops the reference points. By hand, when the manager is gone: `& 'C:\Program Files\hcimig\hcimig.exe' hyperv-host --uninstall` in PowerShell as Administrator. A running service is asked to do that same removal and the command waits for it; what is left afterwards, or everything when no service runs, the command removes, and it drops the reference points in the system account's record and in its own. Each reader puts a file `reader-of-host` (the host's name) into its log spool, and the removal, by the service or by hand, takes every spool in that folder that carries it: also those of readers the running service never saw (a migration finished before the service last started, an earlier installation for another manager). Since 2026-12-07; before that such a spool stayed and every later removal ended "partial" over it. A spool without the file (a reader of an older version, or an hcimig agent installed on the same machine) is kept, and so is the folder then. When hcimig is removed from a host while migrations that are not finished read their VM through it, the manager writes that into each of them, and gives them their reader back when the service is installed on that host again (same host name). A reader ended by force leaves the checkpoint of its running copy: the next copy of the same job removes it, otherwise delete it in Hyper-V Manager |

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

### 3.4 HCI as source (untested)

Only for a powered-off VM. The manager:

1. uploads the boot image to the VM's datastore if it is missing (it is **not** deleted later);
2. records each change with the original value before making it;
3. sets the VM's CD drive to the image and its boot order to CD first (`dc`), and powers it on
   (step `hci-source.start`).

The image runs as a SOURCE: it switches every disk to read-only in the kernel (`blockdev --setro`) and
mounts file systems read-only without journal replay to read the host name.

When the job is done or deleted, or the source removed (`hci-source.restore`): the VM is powered off
(only if hcimig powered it on), and the CD drive and boot order are put back. Other differences are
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
| `shutdown` | cutover, if chosen | Yes | the guest is asked to shut down through SCP. Undo: power on |
| `disconnect` | | | not offered through this route yet: disconnect the cards in SCP, or choose to shut it down |
| Collector VM (untested on a real SCP) | only when an operator deploys one (optional: for a platform at another site or behind a slow link) | Yes, until **Remove** | Private ISO image `hcimig-collector-xxxx` of the admin project, distributed to the chosen resource pool (`POST /janus/20180725/images`, then its upload). VM of the same name made in the admin project by `POST /janus/20180725/servers/config`: 2 cores, 4 GB, one empty 2 GB disk (SCP makes no VM without a disk; the collector runs from memory and does not use it), the image in its CD drive (`ide2`), CD first, one VirtIO card on the chosen classic network (or edge port group) of the admin project, description "hcimig collector: created by hcimig, safe to delete when no migration runs"; powered on. An update makes a new image `hcimig-collector-xxxx-<hash>`, recreates the VM from it with the cores and memory the old one had, and deletes the old image. **Remove** powers the VM off and deletes it to SCP's recycle bin only if its name starts with `hcimig-collector-`, then deletes the image (`collector.detach`, `collector.remove`, `cleanup.collector-iso`); a deployment that fails deletes its image again; the image stays if SCP cannot be reached |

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

The image is a 64-bit Linux that runs from memory: the machine needs a 64-bit processor and about
1.1 GB of memory or more, whatever system is on its disks (seen on the lab, 2026-12-05, with old
32-bit Linux VMs of 256 to 512 MB). A VM with less is given more memory, and a 64-bit processor
type, by a person for the time of the copy; hcimig does not change the source VM's settings.

On a physical server the image loads the drivers of the server's disk controllers and network cards
and, for the cards that need one, their firmware file from the image's hardware pack
(`boot/hardware.img`, loaded only on a physical machine or when its boot menu entry is chosen; into
the card's memory, for the time the image runs; nothing is written to the card's flash, no firmware is updated, no RAID
controller setting is read or changed). What the image covers and how that is checked:
[hardware.md](hardware.md). The machine tells the manager whether it is a physical machine or a VM
and, from its DMI data, the maker and model (shown with the machine; used for section 4.2a). The
stick or virtual disk it was started from (an ISO 9660 volume labelled `HCIMIG...`) is not listed
among its disks: it is neither copied nor written to.

### 3.6 Sessions and accounts

- Platform passwords (vCenter/ESXi, Nutanix, HCI) are kept on the manager's data disk, encrypted, in
  `signins.json` with the key in `signins.key` (0600), unless "Keep platform sign-ins" is off. See
  [security.md](security.md).
- hcimig creates no accounts on sources or platforms.
- When a platform refuses the sign-in the manager keeps (a rotated password, a locked account), the manager
  stops using it by itself and tries it once every 15 minutes, so that its tries do not add to the account's
  lockout count. A person signing in again is always tried.

---

## 4. The new VM

### 4.1 How it is created

On HCI the manager creates the VM through the API (`internal/dest/dest.go`, `SpecFor`;
`internal/dest/hci/hci.go`):

| Setting | Value |
|---|---|
| CPUs | the source's count (2 if unknown). With UEFI firmware the VM has at least 2 cores **while the boot image runs in it**: a one-CPU source gets its one core in the edit that switches the VM to its own disk at cutover. Reason: on HCI 6.12 a UEFI VM with one core does not start the boot image (its kernel finds no free memory below 1 MB and panics before the screen comes up; lab, 2026-12-06). A core count somebody set on the platform meanwhile is left alone. Through SCP the same; if SCP refuses the edit, the VM keeps 2 cores and the job says what to set by hand (that edit has not run on a real SCP yet) |
| CPU model (HCI, signed in to directly) | the cluster's own setting for new VMs (HCI's "vCPU type", read from HCI when the VM is made: what HCI's console gives a new VM); the destination's parameter `cpu` when set; `Haswell-noTSX` only when HCI does not answer the question. The destination check has a line for it and refuses a model that not every node runs. Read on HCI 6.12.0 on 2026-12-05; a cluster with another CPU vendor has not been seen |
| Display adapter (HCI, signed in to directly) | BIOS firmware: Cirrus (`graphic_type=cirrus`). UEFI firmware: Standard VGA (`graphic_type=std`), since 2026-12-06. Reason: with Cirrus, HCI 6.12's UEFI firmware leaves a system no usable memory below 1 MB; on the lab the boot image did not start on one core and a migrated Debian 12 never started (its GRUB: "cannot allocate real mode pages"), and the same VM with Standard VGA and nothing else changed started both. A UEFI VM that hcimig made earlier with Cirrus is set to Standard VGA in the edit that switches it to its own disk and when it is started from the boot image again; a display type somebody chose on the platform (neither of the two) is left alone. Through SCP the VM is still made with Cirrus (the value SCP's create call takes for another adapter is not known), and a UEFI VM is set to Standard VGA in the edit that switches it to its own disk (`advance_param.graphic_type` `std`; since 2026-12-07, after a migrated Debian 12 on a VM made by hand in an SCP tenant stayed in its boot loader with Cirrus and got past it with that one setting changed by hand). Run on a real SCP 6.12 the same day (release 110): SCP's record of the VM said `std` afterwards and the migrated Debian 12 came up at its first start. While the boot image runs, such a VM has two cores (next row) |
| Memory | the source's size, at least 2048 MB, rounded up to 512 MB |
| Firmware | the source's (BIOS when unknown) |
| Disks | one per source disk (with software RAID turned into plain disks, 1.3a: one per disk of that plan), same size (rounded up), on the destination's datastore; when it names none, the virtual datastore (aSAN) with most free space, never an iSCSI, FC, NFS or local one |
| Network cards | VirtIO while the boot image copies (it has the driver; an emulated e1000 is a 1 Gbit link that costs the host CPU for every packet), on the destination's network; MAC from HCI, or the source's MACs at cutover with "same MAC addresses". After cutover: VirtIO if the adaptation reported `RESULT virtio_net=yes`, e1000 otherwise; the job's `nic_model` (virtio, e1000 or rtl8139) sets both. The model is changed in an edit of its own while the VM is powered off, after the edit that switches it to its own disk and before the MAC addresses: each card keeps its address, network and connect state (HCI: the card's setting `<model>=<MAC>,...` with only the model changed; SCP: the VM's cards sent back as SCP returned them with `model` changed). Read back; a platform that refuses it never stops the cutover: the record (`boot.switch-to-disk`, `boot.nic-model`, warning) and the job's `nic_after` / `nic_why` say what the cards are and what to set by hand. Not run on a real platform yet |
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

### 4.1a Through SCP alone (the SCP route: a pool with no HCI sign-in)

When a resource pool is used through an SCP destination (`internal/dest/scpdest`), every step above is
done with SCP's API instead of HCI's. What changes on SCP:

| What | Change | Undone |
|---|---|---|
| Boot ISO | uploaded once per pool and boot image, when the first new VM is made or when an admin renews the new VMs' key with "upload now" (never by the destination's check, which only reads), as a **private ISO image of the admin project** (`hcimig-site-…`); it carries the new VMs' enrolment key, like the copy hcimig puts on an HCI datastore | its description names the manager (`hcimig boot image of manager <id>`); when a newer one is uploaded, the manager deletes **its own** older ones that no VM it made in the pool has in a CD drive (never another manager's); the last one stays until deleted in SCP |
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
| `finalize.mount` | Linux: root read-write, plus `/boot`, `/boot/efi`, `/efi`, `/usr`, `/var`. Windows: `ntfs3`; if that fails or is read-only, `ntfs-3g` with `remove_hiberfile` | `remove_hiberfile` **deletes the hibernation file** |
| `finalize.initramfs` | ramdisks kept if they already carry `virtio_blk virtio_scsi virtio_pci ata_piix sd_mod`. Otherwise rebuilt in a chroot with the system's own tool. dracut: `/etc/dracut.conf.d/99-hcimig.conf` with `hostonly="no"` (written even when the ramdisks are kept). update-initramfs: modules added to `/etc/initramfs-tools/modules`, `MODULES=dep` changed to `MODULES=most`. mkinitcpio: a `MODULES+=` line. mkinitfs: `features=`. SUSE: `INITRD_MODULES` in `/etc/sysconfig/kernel`. Red Hat 4/5: `mkinitrd --with`, only for kernels 2.6.18 and later or without a built-in IDE driver; a rebuilt ramdisk that lost a step of the old one (LVM, RAID, encryption, root device) is thrown away and the old one put back | Red Hat 4/5 `mkinitrd`: **yes**, the replaced ramdisk stays as `<name>.before-hcimig` in `/boot`. The other tools: **no**, a rebuilt ramdisk replaces the old one with no backup. The config changes stay and apply to later kernels too |
| `finalize.fstab` | `/dev/sdXN`, `by-id` and `by-path` names in `/etc/fstab` and `/etc/crypttab` replaced by `UUID=` (comment lines of these two files are left as they are and are not recorded). For a set that travelled as a plain disk (1.3a) the same for `/dev/mdN`, `/dev/md/<name>`, their partitions and `by-id/md-*` names; and in `/etc/mdadm.conf` and `/etc/mdadm/mdadm.conf` its `ARRAY` line (found by name or UUID, with its continuation lines) is commented out with the prefix `# hcimig: this RAID set is a plain disk on this VM:`, before the ramdisk is rebuilt. When no RAID set at all is left on the new VM (no `ARRAY` line, no set copied as it is), the link `/etc/systemd/system/*.wants/mdmonitor.service` is removed: with nothing to watch, that service ends as failed at every start. The unit and the package stay | No backup; edited in place. Undo: remove the prefix; `systemctl enable mdmonitor` |
| `finalize.grub` | the same replacement in `/etc/default/grub`, `/etc/kernel/cmdline`, `grub.cfg`, `grub.conf`, `menu.lst`, EFI `grub.cfg`, BLS entries, `/etc/sysconfig/grub` (`grubenv` is never edited). A system whose boot program (`/sbin/nash` of Red Hat / CentOS 3 and 4) does not know `UUID=` gets `LABEL=<label>` or the IDE name `/dev/hdaN` there and in `/etc/fstab` instead; where neither is certain the boot file keeps the name with a WARN line | No backup |
| `finalize.nics` | `/etc/udev/rules.d/70-hcimig-net.rules` pins each interface name to its new MAC; `70-persistent-net.rules` and `30-net_persistent_names.rules` emptied; the old MAC replaced by the new one in ifcfg, netplan, NetworkManager, `interfaces` and systemd-networkd files, also under `/etc/sysconfig/networking/`. Old systems: with no `/etc/udev/rules.d` or a udev older than 098 no naming rule is written, and the old MAC is replaced inside `70-persistent-net.rules` / `30-net_persistent_names.rules` instead of emptying them; in `/etc/sysconfig/hwconf` (kudzu's hardware list) each network card's record is rewritten to describe this VM's card (`network.hwaddr`, `driver`, `desc`, `vendorId`, `deviceId`, `subVendorId`, `subDeviceId`; the other lines of the record stay), and records of cards this VM does not have are taken out, so that kudzu neither sets `ifcfg-ethN` aside nor shows its hardware screen at a start; the driver in the `alias ethN` line of `/etc/modprobe.conf` or `/etc/modules.conf` is set to the one this system has for the new card. With "same MAC addresses" (`keep_mac`) the MACs do not change. **Red Hat family with the `network` service (a `network-functions` that knows `LINKDELAY`):** two lines are appended to each `ifcfg-*` in `/etc/sysconfig/network-scripts` whose card gets its address by DHCP at start and has no `LINKDELAY` yet (a plain card only: never a bonding master, a bridge, a member card, an alias or a card with a fixed address, where the same setting is a plain sleep at every start): a comment "added by hcimig" and `LINKDELAY=30`. The service then waits up to 30 s for the card's link instead of 5 before it asks for an address, and goes on as soon as the link is there (CentOS 6.6 on the lab: the link of the card HCI changes to VirtIO after its tools came 8.1 to 8.5 s late at the first start with that card, and the VM had no address until `ifup`; with the line it got its address by itself). Not written with `fix_linkdelay=0`. Undo: delete the two lines | No backup |
| `finalize.registry` | SYSTEM hive copied to `Windows\System32\config\SYSTEM.hcimig-bak` first. `Start=0` for `atapi`, `intelide`, `pciide`, `msahci`, `storahci`, `viostor`, `vioscsi` where present, and their `StartOverride` keys deleted. Critical device database IDE entries added where that key exists. VirtIO driver injected when missing (`System32\drivers\viostor.sys`, `%SystemRoot%\Drivers\hcimig-virtio\{viostor,vioscsi,netkvm,balloon,vioserial}`, on Windows before Vista also `…\nusb3` (the maker's driver for the platform's USB 3.0 controller, signed by Microsoft, from the tools image), the `viostor` service, driver database package or critical device entries, `DevicePath` extended). The VirtIO network driver (`netkvm`) for Windows Vista / Server 2008 and later: when `netkvm.sys` and its service are not in the system, the package for its version is copied to `%SystemRoot%\Drivers\hcimig-virtio\netkvm` (also when the disk driver was installed already) and named in `DevicePath`; the one-time first-start service installs it with `pnputil` before the fixed network settings (section 4.3) | `SYSTEM.hcimig-bak` **stays** (it is the original hive). Driver files and `DevicePath` stay |
| `finalize.network` | Windows with `restore_ip` on: reads fixed IPv4 settings and writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd`, which sets them again with `netsh` at the first start, only when the card is certain. Log `%SystemRoot%\Temp\hcimig-net.log` | settings are read, not changed; the log stays |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `quiet_new_hardware` on: writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-hw.cmd`. At the first start, as the system account, it sets `ConfigFlags` = 0x40 ("do not ask again", the value the last page of the Found New Hardware wizard sets) under `HKLM\SYSTEM\CurrentControlSet\Enum\PCI\…` and `…\Enum\ACPI\…` on devices of the new platform that have **no driver** and one of these IDs: `VEN_1AF4&DEV_1002/1003/1005/1043/1044/1045` (the platform's tools channel, memory balloon, random numbers), `VEN_1033&DEV_0194` and `VEN_1B36&DEV_000D` (USB 3.0 controller), `QEMU0002` (configuration device). **An ID that a copied driver package names is taken off this list when the script is written**: a device is given its driver, not silenced. With the tools image of HCI 6.x on Server 2003 that leaves `QEMU0002`, `VEN_1AF4&DEV_1005` and `VEN_1B36&DEV_000D` (no driver for this Windows in the image); the record names both groups. A network card, a disk controller, any device with a driver and every other device are never touched. Log `%SystemRoot%\Temp\hcimig-hw.log` names each device changed | no (the value did not exist before); undo: Device Manager, "Reinstall driver" on the device, or delete the value; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later with `drop_dead_shadow_storage` on (the default; a job turns it off with its setting `drop_dead_shadow_storage=off`, through the API or `hcimig ctl create --set drop_dead_shadow_storage=off`), only when the agent on the source said that it left stores of shadow copies unread (they are zeros on the new VM): writes `%SystemRoot%\Temp\hcimig-firstboot\hcimig-vss.cmd`. At the first start, as the system account, it waits 30 s, asks Windows for its shadow copies (`vssadmin list shadows`) and, **only when Windows lists none**, deletes on every volume the files `System Volume Information\{id}{3808876b-c176-4e48-b7ae-04046e6cc752}`. The catalogue (the file named `{3808876b-…}` alone) and every other file are never touched; when Windows lists a shadow copy, or cannot be asked, nothing is deleted; a store Windows still uses is held open by it and cannot be deleted. Log `%SystemRoot%\Temp\hcimig-vss.log` names each file deleted with its size, and each one Windows did not let go | no (the files held zeros); with the switch off the files stay until somebody deletes them; the log stays |
| `finalize.registry` | Windows Vista / Server 2008 and later, a VM with more than one disk, with `fix_disks_online` on (the default; a job turns it off with its setting `fix_disks_online=0`), when the system's new-disk policy (SAN policy, `HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters`, value `SanPolicy`) is not "online" already: in the copied SYSTEM hive `SanPolicy` is set to 1 (online) **for the first start**, and `%SystemRoot%\Temp\hcimig-firstboot\hcimig-disks.cmd` is written. At the first start, as the system account, it waits 20 s, puts `SanPolicy` back to the value the source had (or deletes the value when the source had none), tells the running Windows the same with `diskpart` (`san policy=…`, where the value has a name), and writes `diskpart`'s `list disk` into the log `%SystemRoot%\Temp\hcimig-disks.log`. Reason: with the policy "offline for shared buses", which server editions come with, Windows holds a disk it meets in a place it has not seen a disk in before offline and read-only when the disk counts as shared, and a VirtIO disk does; a migrated system meets its data disks in new places, so volumes were missing until each disk was brought online by hand (seen on the lab on Windows Server 2022, 2026-12-07: one data disk of five). Windows remembers a disk it has brought online. Run on the lab the same day on that system: all five data disks online at the first start, the policy back at its value about 70 s after the start, the disks still online after a restart. Not run yet: another Windows version, and a system whose registry has no such value. **Not told apart:** a disk that was held offline on the source comes online with the others where its place is new | the policy is back as on the source after the first start; the disks stay online; the log stays. Undo for one disk: Disk Management, "Offline" |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `trust_platform_drivers` on (the default), when drivers were copied in from the tools image: SOFTWARE hive copied first and put back if the change fails. Three certificates from the tools image's `cert` folder are added to the machine's certificate stores, as the platform's own installer does: `SfVirtioSha1Root.cer` (DigiCert Assured ID Root CA) to Trusted Root Certification Authorities, `SfVirtioSha1Mediate.cer` (DigiCert Assured ID Code Signing CA-1) to Intermediate Certification Authorities, `SfVirtioSha1.cer` (the platform maker's code-signing certificate) to Trusted Publishers: one key each under `HKLM\SOFTWARE\Microsoft\SystemCertificates\{ROOT,CA,TrustedPublisher}\Certificates\<SHA-1 fingerprint>`. Reason: a Windows of this age without root updates cannot check the signature of the platform's drivers and refuses to install them unattended (its `setupapi.log`: "blocked (server install) … a certificate chain could not be built to a trusted root authority"), then asks for them at every administrator sign-in. The root is added only when its fingerprint is `0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43`; with any other file nothing is added. The record names store and fingerprint of each | no (the keys did not exist); undo: `certmgr.msc` for the computer account, delete the three certificates. With the switch off Windows asks for those drivers until somebody lets it install them |
| `finalize.registry` | Windows before Vista / Server 2008 (XP, Server 2003) with `usb_pointer_off` on (the default): in the copied SYSTEM hive, `ConfigFlags` bit 1 ("disabled", the value "Disable" in Device Manager sets) on `Enum\USB\Vid_0627&Pid_0001\28754-0000:00:18.7-7`, the USB pointer device Sangfor HCI attaches while the VM's web console is open; the entry is made (value 0x41: disabled, not asked about) when the system does not have it yet, and an entry that exists keeps its other flags. At the first start `hcimig-hw.cmd` sets the same bit on every other entry of that device Windows has by then (another board), named in `%SystemRoot%\Temp\hcimig-hw.log`. Reason: while Windows of this age drives that device, a restart or shutdown never finishes (after-migration.md 4.3). The web console's pointer then works as a PS/2 mouse | no; undo: Device Manager, "Enable" on the device (HID-compliant / USB input device), or delete the value |
| `finalize.tools` | places the platform's guest tools for the first start (4.3) | |
| `finalize.agent-cleanup` | removes the copy of the agent that came with the disks: only the paths the agent reported. The start line in `rc.local` is taken out also where `/etc/rc.local` is a link to `rc.d/rc.local` (Red Hat / CentOS 5 and 6): the link is followed one step, inside the copied system only, and only to a file named `rc.local`. Windows: also the task file `System32\Tasks\hcimig-agent` and its `TaskCache` keys in the SOFTWARE hive (a temporary backup is used during the edit) | No |
| `finalize.unmount` | unmounts and flushes | |
| `finalize.uefi` | if `EFI/BOOT/BOOTX64.EFI` is missing: copies `bootmgfw.efi`, or the shim with the files of its folder, or `grubx64.efi` with `grub.cfg` there | the added loader stays |
| `finalize.cleanup` | `vgchange -an`, `mdadm --stop` | |

New Linux files get the SELinux label of a neighbouring file. Encrypted volumes (BitLocker, LUKS) are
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
| Placed when | tools image present, `SangforVMSTool` not installed, `guest_tools` on, and a kernel of the system has the VirtIO serial driver (`virtio_console`) | tools image with `VMOptimizationTools.exe` present, `guest_tools` on, and Windows Vista / Server 2008 or later (on XP and Server 2003 nothing is placed for the tools: they are installed by hand) |
| Files | `/var/lib/hcimig-tools/` (installer, packages, `run-once.sh`, `attempts`, `report.conf` 0600, `report.sh` 0700) | `%SystemRoot%\Temp\hcimig-vmtools\`, `%SystemRoot%\Temp\hcimig-firstboot\` (`hcimig-run.cmd`, `hcimig-net.cmd`, `report.conf` limited to SYSTEM and Administrators, `hcimig-report.ps1`). `hcimig-run.cmd` installs the VirtIO network driver first when the adaptation put it in (`pnputil` with `%SystemRoot%\Drivers\hcimig-virtio\netkvm\netkvm.inf`; log `%SystemRoot%\Temp\hcimig-net.log`); the driver stays, as a driver installed by hand would |
| Started by | unit `/etc/systemd/system/hcimig-vmtools.service` and its link, or two `rc.local` lines marked `# hcimig-vmtools` | service `hcimig-vmtools` (own process, automatic, LocalSystem) running `hcimig-run.cmd` |
| Tries | 3 starts | 5 tries per start, 5 starts |
| Removes itself | unit or lines always; `/var/lib/hcimig-tools` after success only | service and `hcimig-firstboot` always; `hcimig-vmtools` copy after success only |
| Log (stays) | `/var/log/hcimig-vmtools.log` | `%SystemRoot%\Temp\hcimig-vmtools.log`, `%SystemRoot%\Temp\VMOptimizationToolsInstallResult` |
| Changed by the platform's own installer (not hcimig's files) | its service `SangforVMSTool` and its packages; **it disables the `qemu-guest-agent` service where the system has one** (its log: "Detect qemu-guest-agent service may conflict with vmtools, try to disable it"; the package stays installed; seen on Fedora 45, 2026-12-06). Nothing else of it has been listed by us: its log above is the record | its own services and drivers; not listed by us |
| Reports | to the manager's `/api/tools-report` with a per-job code (7 days, at most 40 reports), sent with `curl`; with `wget` when the system has no curl, or when its curl is too old to check the manager's key and could not agree on an encrypted connection (RHEL/CentOS 6 before 6.7) | the same (PowerShell) |

---

## 5. The cutover, step by step

In code order (`internal/manager/manager.go`: `startCutover`, `startCutoverPass`, `startPass`,
`passDone`, `switchDestination`, `sourceOff`, `startDestination`; `scpjob.go`):

| # | Step id | What happens | Reversible? | The source |
|---|---|---|---|---|
| 1 | `cutover.plan` | a planned cutover starts at its time (it is not started if it cannot start within 1 hour of it); a person's Cut over drops the plan | yes | untouched |
| 2 | `cutover.wait-collector` | waits for the VMware collector | yes | untouched |
| 3 | `cutover.compare-first` | the source's change record is not proven yet: a copy that compares everything runs first, with the source running | yes | untouched |
| 4 | `cutover.catch-up` | the last copy is old: a normal copy runs first, with the source running | yes | untouched |
| 5 | `tools.load` | the platform's tools image is put in the new VM's CD drive | yes | untouched |
| 6 | `pass.start` | "CUTOVER started: final pass (quiesce source: true/false)". Freeze or quiesced snapshot if chosen. Unreadable source areas refuse the cutover (`source.unreadable`) unless accepted | yes | frozen / snapshot only |
| 7 | `cutover.retry` | a final pass whose reader went away is started again by itself | yes | as in 6 |
| 8 | `finalize.*` | the adaptation (section 4). It cannot be stopped once started | the new VM's disks change; the source is not touched | released at the end |
| 9 | `finalize.not-adapted` | warning: nothing recognised or encrypted | | |
| 10 | `boot.switch-to-disk` | the new VM is powered off, its CD emptied, boot from disk, VirtIO or IDE, MACs if kept | if it fails: the job fails and **the source is untouched** | untouched |
| 11 | `cutover.handover`, `scp.place` | SCP only: the new VM is placed in its tenant. If it fails, the new VM is not started and the source is untouched ("Start outside the tenant" or "Hand over again") | yes | untouched |
| 12 | `cleanup.agent` | agent sources with "Remove the agent" on: the agent removes itself, then shuts down or disconnects if chosen | the agent can be installed again | changed only if chosen |
| 13 | `power.source-off` | `shutdown` or `disconnect` as chosen; `keep` logs a skip with the words "nothing is done to the source"; as a warning when the new VM is started beside the running source (both are then on the network with one name and, where it is fixed, one address). The command line prints the same note before it starts such a cutover | yes (start it / enable the cards) | only as chosen |
| 14 | `power.dest-on` | the new VM is started, after the source said it is off (agent: its reported delay; platform: its word, awaited at most 90 s), unless "Start the new VM" is off. **When the source's platform says the order failed, or says nothing in that time, or an agent told to disconnect never answered, the new VM is not started** (the job stops at `power.source-off`, "the new VM is ready on its own disk but was not started"): the two are never on the network together by hcimig's doing. It starts by itself when the word comes; a person can tell the source again (`source-off`) or start the new VM on their own word (`boot`, recorded as theirs) | yes | |
| 15 | `cutover.final-age` | warning when the new VM is started long after the final copy and the source still reports in | | |
| 16 | `cutover.time` | how long the cutover took | | |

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

---

## 6. Overrides

### 6.1 The overrides

Every job action is recorded in the audit log as `job.<action>` (target the job id, field `arg`), or
`machines.<action>` when given to several machines at once. Refused calls are recorded too.

| Override | Action / option | What safety it skips | What the operator is told | Recorded |
|---|---|---|---|---|
| Cut over although source areas could not be read | `accept-unreadable` (`yes` / `no`) | the refusal to cut over on unread data: those areas are zeros in the new VM | "the operator chose to cut over although ... could not be read: the new VM has zeros there" | step `source.unreadable` (warning), the job, `cutover-check`, migration report, audit |
| How far the source's change record is trusted | `change-record` `off`, `checked`, `trusted` (or `default`); Settings per kind | `off`: none (every copy compares everything). `checked`: samples are compared. `trusted`: only what the record lists is read; nothing is checked. Only an admin may set `trusted` | the mode on the job and in each pass | `source.record-*`, audit. A record caught wrong is never trusted again (`source.record-missed`, `source.report-wrong`) |
| Start a VM whose SCP hand-over failed | `start-anyway` | placement in the tenant | where it starts, and `cutover.final-age` if the final copy is old | `power.dest-on` (warning), audit |
| Start a VM whose adaptation failed | the API action `boot` (the console shows it only after a good adaptation) | **the adaptation result**: the manager does not check it for this action. It switches the new VM to its disk, starts it if "Start the new VM" is on, and marks the job done. The source is not touched | the job's detail | `boot.switch-to-disk`, audit |
| Forced stop | `stop` | none in the data: blocks already written stay. Refused once the adaptation has started. The source releases its snapshot, freeze or shadow copies; if a read hangs, it is released after 20 s anyway. If the source does not confirm within 30 s, the manager closes the pass and says so | "stopped by the operator" | `pass.stop`, audit |
| Restart the new VM from the current boot image | `reimage` | the new VM's in-memory record of its disks: the next copy compares everything once | the build it ran and the new one | `provision.reimage`, audit |
| Resume | `resume` | none; it lifts `pause` | | `job.option`, audit |
| No snapshot | agent flag `--no-snapshot` (Windows) | consistency: live disks are read | "crash-consistent at best" | the agent's flags in its record |
| Freeze off | job option "Hold writes on the source" off | consistency on Linux agent and VMware sources: no freeze, no quiesced snapshot | `pass.start`: "quiesce source: false" | job record, migration report |
| Guest tools off | Settings "Install the HCI tools" off, or `guest_tools=off` | the tools install at first start (Windows still gets the VirtIO driver) | "guest tools: not asked for" | the adaptation log, `api` event |
| Fixed IP settings off | Settings, or `restore_ip=off` | Windows fixed IPv4 settings are not set again | `RESULT network=off` | adaptation log |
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
| `change-record` | | see 6.1 |
| `stop` | | stops the running copy (6.1) |
| `stop-retry` | | cancels a pending automatic retry |
| `pause`, `resume` | `pause`, `resume` | nothing starts by itself while paused; a running copy is stopped |
| `reimage` | | restarts the new VM from the current boot image. A machine that had failed because its new VM never reported in is waited for again (`provisioned`) |
| `test-start` | | **Source: nothing.** New VM: nothing (the platform reads it to clone it; no copy runs meanwhile). Platform: one more VM, `<new VM>-test`, a full clone with MAC addresses of its own; it is restarted from the boot image, the platform's tools image is put in its CD drive as at a cutover (a Windows system takes its VirtIO disk driver from it), its system is adapted as in 4.2 (without the source's MAC addresses, `restore_ip` off, no tools report code), every card is disconnected (read back) and it is started. Sangfor HCI signed in to; see the operations guide 8.9 |
| `test-end` | | powers the test VM off and removes it (HCI: to its Recycle Bin). Nothing else |
| `takeover` | | see 6.1 |
| `handover` | `handover` | SCP: hand the new VM over again |
| `start-anyway` | `start-anyway` | see 6.1 |
| `set-wave` | `set-wave` | moves the machine into a wave. What is done to its source at the cutover is then the wave's choice where nobody chose for the machine, and follows the wave if an admin changes it (until the cutover starts; the machine's record says so). Out of the wave, that choice ends: nothing is done to the source unless someone chooses again |
| | `set-target` | the target of the machine (destination, datastore, networks, or SCP pool and tenant). Through `PUT /api/jobs/{id}/target?remake=1` (the console: "Make the new VM again with these settings", confirmed by typing the name) the new VM hcimig made is deleted with its disks first: the copies so far are lost, a planned cutover is dropped, and the VM is made again with the new target. If the platform refuses the deletion nothing is changed |
| | `apply-rules` | places the machine again by the mapping rules as they are now, when a person asks: only a machine the rules placed, and only until its new VM is made. Nothing on a platform changes; the new VM is then made in the new place |
| `boot` | | see 6.1 |
| `source-off` | yes, as chosen for the cutover | for a cutover that holds the new VM back because the source was not confirmed off: tells the source's platform again to shut the source down or disable its cards, waits for its word, then starts the new VM (or holds it again). Not for a source with the agent, which has removed itself by then. Undo: start the source / enable its cards |
| `start-vm` | | starts the new VM of a finished migration |
| `delete` | `remove` | deletes the job record only. The new VM and the source stay as they are (the manager log names the VM that is left). Refused while a copy runs. With the argument `with-vm` (the console: "Also delete the new VM", never ticked by default) the new VM hcimig made for this machine is deleted on its destination with its disks first, and what reported in as that VM is forgotten; if the VM cannot be deleted the machine is not removed. Never for a finished migration, never on a destination hcimig does not operate, never the source. hcimig cannot undo it: the copy is made again from the start (on HCI and SCP the deleted VM is in the platform's recycle bin for a time, see section 4.1) |

**Planned, not in the code**: "Start from the last copy" (start the new VM itself from what an
earlier copy left, without a final pass). No action does this today; `test-start` starts a clone of
it instead and leaves the new VM as the copy's target.

---

## 7. What hcimig never does

Verified in the code:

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
- The source agent never opens a listening port.
- It never removes a file it did not write: the uninstaller removes only named files and `hcimig*`
  names, and never follows symbolic links.
- It never changes a host name, `/etc/hosts`, `machine-id`, SSH host keys, users, Windows SID, domain
  membership or application configuration in the new VM.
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
grep -n '# hcimig-agent' /etc/rc.local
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
logman query -ets
"%ProgramFiles%\hcimig\hcimig.exe" logs
powershell -c "Get-NetAdapter | Format-Table Name,Status"
```

### 8.4 Checklist: new VM

Linux:

```
cat /etc/udev/rules.d/70-hcimig-net.rules
ls -l /etc/dracut.conf.d/99-hcimig.conf; grep -n '^MODULES' /etc/initramfs-tools/initramfs.conf
ls /var/lib/hcimig-tools /etc/systemd/system/hcimig-vmtools.service 2>/dev/null
grep -n hcimig /etc/rc.local /etc/rc.d/rc.local 2>/dev/null
cat /var/log/hcimig-vmtools.log
```

Windows:

```
dir %SystemRoot%\System32\config\SYSTEM.hcimig-bak
dir %SystemRoot%\Drivers\hcimig-virtio
dir %SystemRoot%\Temp\hcimig-*
sc query hcimig-vmtools
reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion" /v DevicePath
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
- HCI source: CD drive and boot order as before; the boot image file on the datastore.
- Sangfor SCP source: no snapshot whose name starts with `hcimig-`; the VM no longer "Backing up";
  CBT on or off as agreed; the platform's own backup and DR policies unchanged; no VM or image
  `hcimig-collector-*` unless a collector is deployed (a removed one is in SCP's recycle bin until SCP
  empties it).
