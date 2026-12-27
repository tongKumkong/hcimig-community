package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"hcimig/internal/manager"
	"hcimig/internal/proto"
	"hcimig/internal/trace"
	"hcimig/internal/transfer"
)

// hcimig ctl: operate the manager from a shell, a script or an AI agent.
// Every command prints JSON with --json and uses exit codes that can be
// tested: 0 ok, 1 error, 3 timed out waiting, 4 the job failed.

const ctlHelp = `hcimig ctl - operate the manager from the command line

  hcimig ctl [--manager URL] [--token-file FILE] [--json] <command>

Connection (flags or environment):
  --manager      manager URL, ideally with its fingerprint: https://host:8443#sha256=...   (HCIMIG_MANAGER)
  --token-file   file holding the admin token (default hcimig-data/admin-token)            (HCIMIG_ADMIN_TOKEN_FILE)

Commands:
  status                         how many machines stand where, and what waits for you (--json: everything
                                 there is; with thousands of machines ask for one list instead)
  jobs | sources | vms           one list
  machines [--q TEXT] [--group problem|ready|to-start|moving|done] [--site S] [--platform P]
           [--connection C] [--cluster C] [--host H] [--destination D] [--wave W] [--cause K]
           [--rule NAME] [--plan planned|held|waiting|missed] [--old on|net-off|going|off]
           [--left-off] [--other-network] [--sort KEY|-KEY] [--csv] [-o FILE]
                                 every machine the filter matches (values: a,b for several), as a table or CSV.
                                 --old: what the source does after the cutover. --left-off: new VMs that stay off.
                                 --other-network: new VMs that need another address than their source
  act start|plan-cutover|source-after|stop|pause|resume|remove|verify|set-wave|set-target|apply-rules|handover|start-anyway|accept-clock|start-from-copy|mark-checked|old-off|settings
           [--ids a,b | --from FILE.csv | filter flags] [--arg VALUE] --yes
                                 one action on many machines (--from: a CSV with an id column, e.g. from
                                 machines --csv). plan-cutover --arg "YYYY-MM-DD HH:MM"|off; source-after
                                 --arg keep|disconnect|shutdown; set-wave --arg W; stop: as the command stop,
                                 on each of them (of a wave: --wave W); pause: the same, and nothing starts by
                                 itself until resume; set-target: with the flags of the command target
                                 (--destination is the new one there, and picks no machines);
                                 apply-rules places machines the mapping rules placed again (until their new
                                 VM is made); settings --arg '{"path":"relay"}' changes what a migration will
                                 do from its next copy (path, no_compress, freeze, pause_hold, stop_services,
                                 shadow_set, net_shut, pair_wait, start_by_hand, start_destination, keep_agent,
                                 keep_mac, keep_uuid, virtio, cpus, memory_mb, tpm, display, nutanix_pd,
                                 empty_disks), and settings --times "..." or --start-at "..." how fast and when
                                 it copies, at once (as create).
                                 Prints what was done, and what was refused and why; exit 5 when something
                                 was refused
  batch <connection> [--refs vm-1,vm-2 | --from FILE.csv | --cluster C --host H --folder F --q TEXT]
           [--destination D] [--interval MIN] [--source-after ...] [--auto-start] [--wave W]
           [--key KEY] [--no-wait] [--disk-may-move]
                                 add many VMs of a connection: a reader for each, then its job with this
                                 set-up (the flags of create, without those for one machine: --disks,
                                 --empty-disks, --source-cards, --raid, --keep-agent).
                                 --from: a CSV with a ref or name column.
                                 Runs in the manager; prints progress until done. --key: the same key
                                 again returns that batch instead of starting another. VMs already added
                                 are skipped. Exit 5 when some were refused.
                                 --disk-may-move (a Sangfor HCI): your recorded word to start a
                                 powered-off Windows without HCI's guest tools from the boot image.
                                 Needed where HCI does not tell whether its disk is on VirtIO, or some
                                 disks are and some are not. HCI can move them to IDE with that
                                 change, and refuses the way back until its guest tools are in the
                                 system: a Windows that ran on VirtIO may not start then.
                                 Without it such a VM is refused and not touched
  list                           the lists of machines imported for planning (an RVTools export, a CSV)
  list import FILE [--replace LIST]
                                 read a list: an RVTools .xlsx as exported, its sheets as CSV, or a CSV with
                                 hcimig's own columns (docs/example-list.csv). Prints what the list alone says:
                                 counts, sizes, systems with hcimig's proof for each, what needs an agent and
                                 why. Nothing is asked of any platform. --replace: a newer export of that list
                                 (prints what changed; machines are not added twice)
  list show <list>               the same assessment again
  list from <connection> [-o FILE]
                                 the connection's VMs as a list in hcimig's columns, to fill in and import
                                 (when there is no RVTools export or CSV to start from)
  list csv <list> [-o FILE]      the list in hcimig's columns, to fill in wave, group, order, destination,
                                 datastore, network_map, window_start, window_end, owner, note and import again
  list preview <list> <connection> [--wave W1,W2] [--show STATE] [--q TEXT]
                                 match the rows to the connection's VMs (UUID, then BIOS UUID, then name within
                                 its datacenter, cluster and folder) and print what an apply would add, change
                                 and make. Rows that match no VM or could be two are listed, never guessed.
                                 States: add, update, same, not-planned, skip, ambiguous, unmatched, refused
  list apply <list> <connection> [--wave W1,W2] [--key KEY] [--no-wait] --yes
           [--auto-start] [--interval MIN] [--source-after ...] [--times "..."] [--start-at "..."]
           [--set K=V] [--disk-may-move]
                                 do what the preview says: make the waves that are missing (admin), move and
                                 update machines already added, add the others as one batch (as ctl batch).
                                 The machines are added and not started unless --auto-start or --start-at is
                                 given; the other set-up flags are those of batch, but where a machine goes is
                                 said by the list, or by the mapping rules. Without --yes it prints the
                                 preview and exits 2. Exit 5 when some were refused
  list remove <list> --yes       remove a list from the manager (machines added from it stay)
  job <job>                      one job with its log
  create --source S [--name N] [--destination D] [--disks sda,sdb] [--interval MIN]
         [--pool P --tenant T --vm-group G --storage-class C]  (SCP target; also for batch)
         [--network REF[=IP],...]  the new VM's networks, one for each card in their order (HCI: by name)
         [--keep-mac] [--keep-uuid] [--no-quiesce] [--no-start | --start-if-off] [--path auto|direct|relay]
         [--keep-uuid]          the new VM gets the hardware id (BIOS UUID) of the source, for a licence
                                that is bound to it: for a source that is shut down at the cutover and
                                stays off
         [--auto-start]         create the new VM now and start the first copy by itself (without it the
                                machine is added and waits)
         [--times "..."]        how fast its copies go, and when, in the words of the command times:
                                "limit 200", "full", "20:00-06:00 auto rest none" (also for batch, list
                                and act settings; --limit-mbps N is the same as --times "limit N").
                                Without it: automatic, at any time
         [--start-at "2026-01-31 20:00"]
                                as --auto-start, but the first copy starts at that time: only the copy
                                waits (local time; also for batch, list and act settings, which takes
                                "now" too)
         [--wave W]             put the machine into this wave
         [--disks A,B]          the disks to copy. Without it: all but those on USB, which the machine's
                                record then names
         [--empty-disks A,B]    disks that the new VM gets new and empty: in their place and size,
                                with their volumes, drive letters or mounts, and without their
                                files. For recordings or backups that are not worth a copy. The
                                manager refuses a disk that the machine starts from or needs
         [--raid plain|as-is]   software RAID of the source (an md RAID set of Linux). Default plain:
                                a set the source's reader can turn arrives as ONE plain disk with the
                                same data, and its members are not copied (--disks then names disks
                                of that list: "hcimig agent --list" on the source shows it). as-is:
                                the set is copied with its disks and stays software RAID.
         [--source-cards A,B]   the source's network cards that get a card on the new VM. Without it:
                                those it works with (a port without a cable or a VPN's adapter gets
                                none, and the job says so).
         [--set KEY=VALUE,...]  a setting of this migration that has no flag of its own (also for
                                batch), as docs/api.md lists them: guest_tools=off, restore_ip=off,
                                remove_old_tools=off (the old platform's tools stay in the new VM),
                                drop_dead_shadow_storage=off, fix_names=0, ... The manager refuses a
                                key it does not know. adapt=off leaves the copied system as it is
                                (no driver, network setting or platform tool is added): for a
                                destination that is a physical server, or a system that may be
                                migrated back; a destination that reports itself as a physical
                                machine is left as it is by default, adapt=on adapts it all the same.
                                A machine read by its agent: stop_services=NAME;NAME names
                                services that are stopped on the source for the final copy
                                (with the services that depend on them), started again if the cutover
                                does not happen and left stopped after it. The names "sc query" shows
                                after SERVICE_NAME, e.g. --set "stop_services=MSSQLSERVER;W3SVC", on
                                Linux those of systemctl, e.g. "stop_services=postgresql;tomcat".
                                None by default. On Windows shadow_set=off: a shadow copy per volume instead of
                                one set of all volumes with the applications' writers.
                                net_shut=on, off or auto: whether the network of a Windows machine
                                that goes off at the cutover is shut for the final copy
                                (docs/changes.md, 2.5, says what auto does).
                                pair_wait=off: the cutover does not wait for a machine that stands in
                                for this one and is off for its own (docs/after-migration.md, 13.11).
                                start_by_hand=off: the new VM does not start the services that run on
                                the source and are set to start by hand (docs/after-migration.md, 13.8).
         --no-quiesce           writes on the source are not paused for the final copy. The pause
                                exists for a Linux machine read by its agent (its file systems are
                                frozen for the last part of it, usually seconds; without the pause
                                what is written meanwhile is read again until the copy is of one
                                point in time) and for a VMware VM (a quiesced snapshot); for every
                                other source nothing is paused, with or without this flag, and the
                                job says so.
         [--source-after keep|disconnect|shutdown]
                                what is done to the source at cutover. Default keep: nothing, it keeps
                                running on the network. disconnect: it is taken off the network (its
                                network cards are disconnected or disabled) and keeps running.
                                shutdown: it is shut down. A VM read through its platform (VMware,
                                Hyper-V, Nutanix, SCP) goes off before the final copy, so nothing it
                                writes is missed, and is put back if the cutover does not happen; every
                                other source goes off after the final copy. The new VM starts when that
                                is done. With keep the new VM would start beside the running source
                                (same name, same fixed address): when the source's address answers on
                                the new VM's network the new VM is not started and the cutover waits
                                (start-held). Take the source off the network yourself, or add
                                --no-start.
         [--start-if-off]       start the new VM at the end of the cutover also when the source is
                                switched off now (also for batch and list). Without it, the new VM of a
                                VM that is switched off when it is added is left off too, unless the
                                source is seen running before its cutover. VMs of an HCI are not meant:
                                they have to be off to be read. Start it later: start-vm
         [--address-check hold|warn|off]
                                the look for the source's address before the new VM starts (also
                                for batch; the same as --set address_check=...). Default hold: an
                                address that answers stops the cutover before the switch (not one
                                from DHCP when the new VM gets another one). warn: it is recorded
                                and the new VM is started all the same. off: the new VM does not look.
                                --destination: without it, the one configured destination; "manual"
                                only when none is configured or asked for by name; with several, say which.
         [--keep-agent]          (default: the agent is removed from the source after cutover)
  provision <job>                create the new VM and start it from the boot image (destination "manual":
                                 the job's log says what to create yourself)
  tidy-source <job> [--gone]     try again now to remove from the source VM what a copy could not
                                 (a snapshot, a checkpoint); --gone: you removed it yourself
  remove-half-made <job> --yes [--gone]
                                 delete the VM a failed creation may have left on the platform (only
                                 under the name hcimig gave it); --gone: you deleted it yourself, clear
                                 the note and delete nothing
  bind <job> <vm> --yes          use this booted VM for the job: everything on its disks is overwritten.
                                 Without --yes it says what is known of these disks
  sync <job> [now]               start a copy; now: before those of other machines that wait their turn,
                                 and also at a time at which no copies are set to run
  test-start <job> [isolated]    a test start: the platform clones the new VM as it is after the last
                                 copy, the clone is adapted and started with its network cards
                                 disconnected. The source is not touched and the migration goes on
                                 (only on a Sangfor HCI). job <job> shows the test VM and its state. For
                                 a machine found to be a domain controller add "isolated": your word
                                 that the test VM stays off every network production can reach
  accept-role <job> domain-controller|off
                                 a machine found to be a domain controller is cut over only with its
                                 source shut down or off the network before the final copy. This is
                                 your recorded word to cut it over as it is set up (the only domain
                                 controller of its domain, or one that no longer replicates); "off"
                                 takes it back
  accept-live <job> yes|no|pause your recorded word (with your name and the time) to cut over a machine
                                 as it is although its copy may not be of one point in time; "no"
                                 takes it back. Two kinds are not cut over without it:
                                 a Windows machine whose last copy read a volume while Windows was
                                 running, without a shadow copy, when the final copy cannot read again
                                 at its end what is written there meanwhile; a running Linux machine
                                 whose writes the kernel does not record, unless its writes are paused
                                 for the final copy (bulk settings --arg '{"freeze":true}'). A machine
                                 that kept writing until the end of its final copy can also be cut over
                                 with it. Copied powered off from the boot image, a machine needs no
                                 word. "pause" is
                                 for a Linux machine whose writes are not recorded and are to be
                                 paused, when its copies take longer than its agent lets a pause last
                                 (--freeze-max): the pause is tried all the same, for one final copy
  accept-address <job> yes|no
                                cut over although another machine has an IP address that the new VM is to get
  accept-stay-behind <job> yes|no
                                 your recorded word that the disks a machine uses and no copy has (a
                                 Nutanix VM's disks on a volume group) stay behind on purpose; without
                                 it the machine is not cut over. "no" takes it back. The agent inside
                                 the machine copies such disks too
  accept-clock <job>             VMware: the first copy of a running VM waits for a person when its
                                 host's clock differs from hcimig's by more than a minute: VMware Tools
                                 can set the VM's clock to the host's when the copy's snapshot is taken
                                 and again when it is removed. This is your recorded word to copy it
                                 anyway, and starts the copy (many machines: act accept-clock).
                                 sync looks again
  start-from-copy <job> --yes [--arg mixed]
                                 the source is gone for good (its disks died, for example): start the new
                                 VM from the last copy that ended well, without a final one. What was
                                 written on the source after that copy is lost. Only while the source does
                                 not report or its last copy failed; nothing is ordered from a source that
                                 is silent: the old machine must stay off the network. Without --yes it
                                 says as of when the new VM would be. --arg mixed: a later copy broke off
                                 after it had changed some of the disks, and you start it all the same
                                 (make a snapshot of the new VM on its platform first)
  mark-checked <job> [--arg "what you looked at"]
                                 your recorded word that the new VM of a machine that is cut over is in
                                 order, for what hcimig cannot find out by itself: it no longer needs a
                                 look, and its wave goes on. Your name, the time and the note stay in
                                 the record and in the migration report. What is found later needs a
                                 look again (many machines: act mark-checked)
  test-end <job>                 power the test VM off and remove it (HCI: to its Recycle Bin)
  reimage <job>                  restart the new VM from the manager's current boot image
  source-take <job> --yes        a machine with the source's network card asks from another network, and
                                 nothing it says of itself shows that it is the source: your word that it
                                 is (compare the address on its own screen first). The migration goes on
  claimed <job> take --yes | keep | recreate --yes
                                 a machine claims to be this job's new VM, and copying is paused.
                                 take: the new VM is not reporting in and this is the same VM, restarted,
                                 with another address (compare it on the VM's console first); what was
                                 copied stays. keep: the new VM that reported in first, while it does.
                                 recreate: the new VM is deleted and made again, and copied from the start
  verify <job>                   a copy that reads and compares every block of the new VM's disks and
                                 repairs what differs (slower; the report records it)
  reset-tracking <job>           VMware: switch the source VM's changed-block tracking off and on again
                                 (it keeps running), then a copy that compares everything; for a
                                 machine whose tracking does not answer. The next backup that uses
                                 the tracking reads the whole disks once
  update-agent <job>             update the agent on the source to the manager's release now. hcimig does
                                 that by itself, except while the copies go by the record of writes that
                                 the agent holds in its memory: then it waits for a copy that reads
                                 everything, or until after the cutover. Ordered now, that record ends
                                 and the next copy reads and compares every disk
  interval <job> <minutes>       copy the changes every so many minutes (0 = off)
  virtio <job> on|off            off: keep this machine's new VM on an IDE disk after the cutover
  source-after <job> keep|disconnect|shutdown
                                 change what is done to the source at cutover (see create)
  cutover <job> --yes            the final copy; then the copied system is adapted and the new VM started
                                 from its own disk (a source that records what it wrote gets ordinary
                                 copies first, while they make the final one shorter).
                                 One that cannot begin yet (the new VM still reads its disks, a collector
                                 updates itself, the source is busy) starts by itself; what it waits for
                                 is said here and by jobs and job. stop <job> takes it back
  start-held <job> look | anyway --yes | cards-off --yes | connect --yes | tell-again
                                 a cutover that waits with its new VM not started. Before the start
                                 the new VM's boot image asks on its own network (ARP) whether the
                                 source's IPv4 addresses answer; when one does, nothing is switched
                                 or started and the job says which address and which MAC address.
                                 look: ask again, the cutover goes on by itself when nobody answers.
                                 A cutover also waits while its source is not known to be off, or
                                 has not confirmed that the services stopped on it stay stopped, and
                                 goes on by itself when that is known.
                                 anyway: start it on your word (recorded). cards-off: start it with
                                 its network cards disconnected; where the cutover waits for its
                                 source they are connected by themselves once that is off. connect:
                                 connect them now, on your word. tell-again: tell the source once
                                 more to go off. stop <job> gives the cutover up
  cut-power <job> --yes          a source VM that was told to shut down and is still on: switch it off now,
                                 as with a power cut. hcimig waits for one whose system still works (it may
                                 be installing updates), and job says for how long it has waited
  old-off <job> --yes            after a cutover: shut the source down. Its system is asked to, nothing on
                                 it is deleted, and go-back starts it again where hcimig can (many
                                 machines: act old-off --wave W --old on --yes)
  start-vm <job> --yes           after a cutover: start its new VM, one that was left off or stopped since.
                                 The old machine must be off, or off the network
  see-why <job> --yes            after a cutover: the new VM does not start. It is switched off for some
                                 minutes and started from the boot image, which reads its disks and
                                 writes nothing to them; then it gets its own disk back and is started.
                                 job <job> says what was found and what to do
  see-why-end <job>              end that before it is done: the new VM gets its own disk back
  go-back <job> --arg <its name>  after a cutover: power the new VM off through its platform (it is
                                 not deleted, its disks are not touched), then bring the source back
                                 the way hcimig took it off. What hcimig cannot do for the source it
                                 says. The machine's name is the confirmation (a domain
                                 controller: "<name> domain-controller"): this changes
                                 production machines. What was written on the new VM stays there
                                 until the next copy. Do PCs keep copies of this server's files
                                 (file synchronisation)? Read section 8.8 of the guide first
  boot <job> [--arg without-hook]
                                 start the new VM of a cutover that stopped before the start. A cutover hook
                                 that held it is asked again; without-hook starts it on your own word
  handover <job>                 SCP: hand the cut-over VM to its tenant, group and networks again
                                 (safe to repeat; what is done already is skipped)
  target <job> [--destination D] [--datastore S] [--pool P --tenant T --vm-group G] [--network REF[=IP],...]
         [--storage-class C] [--scp CONN]
                                 change where a job goes, until its cutover starts (checked as at create)
  address <job> [ADDRESS/PREFIX|source] [--card N] [--gw G] [--dns "D1 D2"]
                                 the address of the new VM, where it goes into another network than the
                                 source: hcimig writes it into the copied system at the cutover. source:
                                 it keeps the source's. Without an address: what it gets now
  backup <file>                  the whole manager as one file (its id, jobs, waves, archive; passwords
                                 only when the manager keeps sign-ins; never the admin token)
  restore <file> --yes           check a backup and put it in place at the manager's next start
  network [--ip A/P] [--gw G] [--dns "D1 D2"] [--dhcp]
                                 the manager machine's own address, gateway and DNS server (boot image);
                                 a change is confirmed from here, or rolled back after 60 s
  network --name N|none [--anyway]
                                 machines call this manager by a name of your DNS, or by its IP again;
                                 the name is tried first (--anyway: use it although it does not lead here)
  plan <job> ["YYYY-MM-DD HH:MM"|off]
                                 start the cutover by itself at that local time (a maintenance window);
                                 not started if the machine is not ready within an hour of it; off cancels.
                                 Without a time: what is planned, and the hours in which least changes on
                                 the machine, as its copies found it
  app-group                      the application groups: machines of one service (a database, its
                                 application servers, its web servers) that are cut over together, in an
                                 order, or not at all
  app-group show <group>         its machines by tier, and its cutover (what it waits for, what to choose)
  app-group create <group> [--note TEXT]
  app-group add <group> <job>... [--tier N]
                                 put machines in; tier 1 starts first, machines of one tier start together
                                 (a machine is in one group at most)
  app-group tier <group> <job>... --tier N
  app-group remove <group> <job>...
  app-group cutover <group> [--at-once|--in-turn] --yes
                                 cut the whole group over as one order. Refused, with the list of what is
                                 missing, unless every machine is ready. Final copies run in reverse start
                                 order (sources that are shut down or disconnected first go in that
                                 order, each confirmed before the next tier); no new VM is started until
                                 every machine's final copy and adaptation are good; then the new VMs
                                 start tier by tier from tier 1. Machines that stand in for each other
                                 (a cluster, a shared address) are not off together: the group is cut over
                                 in parts then, each when the one before is checked. --at-once: all
                                 together; --in-turn: one after the other again
  app-group plan <group> "YYYY-MM-DD HH:MM"|off [--at-once|--in-turn]
                                 start the group's cutover by itself at that local time
  app-group retry <group>        a held cutover: try what failed again (or wait longer)
  app-group start-good <group> --yes
                                 a held cutover: go on without the machines that are not good; the others
                                 are started (recorded as your decision)
  app-group give-up <group> --yes [--arg <group>]
                                 take the group's cutover back: sources that were shut down or disconnected
                                 come back in start order. Once new VMs were started, --arg confirms it with
                                 the group's name: they are powered off first (not deleted), and what was
                                 written on them stays on their disks only
  app-group go-back <group> --yes --arg <group>
                                 the same after the cutover, also when its machines were cut over one by
                                 one: every new VM of the group is powered off (not deleted), then the
                                 sources come back in start order
  app-group delete <group>       remove the group; its machines stay
  stop <job>                     stop the running copy (what was copied is kept; not while the copied
                                 system is adapted); waits until the job is usable again. Where none
                                 runs: take back what would start by itself (a cutover that waits, a copy
                                 that waits, is tried again or was to go on after a pause). Says what was
                                 taken back. A cutover planned for a time to come stays: plan <job> off
  wait <job> [--state synced|done|ready] [--timeout SECONDS]
                                 wait until the job is in that state (without the flags: synced, 24 h at
                                 most). Exit 3 when the time is over, 4 when the job failed
  takeover <job> <manager-id> --yes
                                 another manager copied this machine and is gone for good: let this
                                 manager remove that manager's snapshots of this machine (only this one)
  manager [--name NAME]          this manager's id and name (another manager names it in its messages);
                                 --name sets the name
  times                          how fast copies go, and when: what is set, and what it says now. Nothing has
                                 to be: by themselves the copies give way to the programs of their source, to
                                 its storage and to what else goes over a line to another site
  times WHAT [--connection C | --site PLACE | --destination D | --wave W | --job J]
                                 set it for all copies, or for those of one of these. It holds at once, for
                                 the copies that run too; a cutover never waits for it. WHAT is
                                   auto | full | limit N | none      for all times
                                   mon-fri 08:00-18:00 limit 50      rows with days, times or both ...
                                   20:00-06:00 auto rest none        ... and what holds for the rest
                                   off                               nothing is set any more
                                 full: the copies give way to nobody. limit: at most N Mbit/s, for all
                                 copies of a connection, a site or a destination together, for each copy
                                 with --wave and --job. none: no copies; one that runs is paused and goes
                                 on by itself afterwards. In such a time only the last copy before a planned
                                 cutover starts by itself, if it would not be ready otherwise. --job J
                                 without WHAT: what holds for this machine
  manager rotate-admin-token --yes
                                 a new admin token: the old one stops at once, as do console sign-ins made with it; the
                                 new one is written only to <data>/admin-token on the manager machine
  delete <job> --yes [--with-vm] remove the machine from hcimig; --with-vm also deletes the new VM hcimig
                                 made for it (never a finished migration's); without it the VM stays
  enroll [24h|7d|30d]            the install commands for sources (their code works that long, default 24h)
  enroll hyperv [N]              the install command for a Hyper-V host; with N (up to 64) for that many
                                 hosts, and the line that runs it on every node of a failover cluster
  enroll renew [now]             new key for the new VMs' boot images (admin); "now" uploads them at once
  trail <job> [--level debug|info|warn|error] [--step S] [--follow] [--json]
                                 every step of the job from every component (default level info;
                                 --step finalize also shows finalize.*; --json prints one event per line)
  report [<job>] [-o FILE] [--xlsx] [--wave W | --group G] [--lang en|th] [--full]
                                 the migration report for one job or all: what was migrated, every copy,
                                 the cutover time, what is left to do. A page (HTML) to print and hand
                                 over; --xlsx (or -o FILE.xlsx): everything in one Excel file, with a
                                 sheet each for machines, what is left to do, network cards, disks and
                                 the columns for a CMDB. --wave: only that wave's machines; --group: one
                                 application group (its cutover, tier by tier); also the filters of
                                 "machines" (--cluster, --destination, -q ...); --cut-over: only machines
                                 that are cut over; --full: a page for every machine, not only for those
                                 that are still open. For scripts: --csv (one line per machine) and
                                 --cards (one line per network card), whose columns never move
  report --as-plan [<job>] [-o FILE] [--wave W | --group G] [--lang en|th]
                                 the plan of what is still to be cut over, to print and have approved:
                                 when each machine moves, for how long, what was found beforehand, what
                                 becomes of the old machine, the steps and the way back
  report --open [<job>]          what is still open in that report, point by point with its machines, and
                                 what is marked as done. The platform is asked again about new VMs that
                                 nothing has confirmed, so a point can close by itself
  report --mark POINT|all [<job>] [--note TEXT] [--yes]
  report --unmark POINT|all [<job>] [--yes]
                                 say that a point is done (the ids are those of --open; may be given
                                 several times), or that it is open again. The report then shows it as
                                 done, with your name, the time and the note. Of several machines it
                                 needs --yes. The filters are those of the report
  bundle [<job>] [-o FILE]       download the diagnostics bundle (.tar.gz) to attach to a support ticket;
                                 start reading at steps.txt inside it. Without <job>: the manager's own
                                 log, node logs and settings (for problems before any machine exists)
  check <connection|destination> [--deep] [--vm VM] [--remove-left-over]
                                 try every call hcimig will need on that platform and print the checklist
                                 (worst first: what failed, what it blocks, what to do). --deep also writes:
                                 on an HCI it creates, edits and deletes a small test VM hcimig-check-*; on
                                 vSphere it takes and removes a snapshot of --vm. Exit 4 when blocked.
                                 Prints only a report made after this request (with its time); without one
                                 in time, the last one, said as such. --remove-left-over (a Hyper-V host):
                                 first remove hcimig's checkpoints that no copy reads from any more, and the
                                 reference points named by hcimig that its record does not hold (left over
                                 from an earlier copy or job); other products' stay
  destination [<name>] [--set KEY=VALUE ...]
                                 the destinations; of one, its settings by their names in the API. --set
                                 changes the ones it names (KEY= takes one back). A closed network without
                                 DHCP: --set copy_network=NETWORK --set copy_range=FIRST-LAST/LENGTH
                                 --set copy_gateway=G (new VMs copy over one more card there)
  collector status <conn>        the collector of a vSphere connection (signed in on the console)
  collector deploy <conn> [--place HOST|CLUSTER] [--datastore D] [--network N] [--cpus N] [--memory GB]
                          [--ip A/24 --gw G --dns S]
                                 put a collector VM at that VMware site and wait until it reports in
                                 (omitted choices take the recommended defaults, 4 CPUs and 4 GB, which is
                                 enough for about 80 VMs read at the same time; exit 3 if it does not report)
  collector remove <conn> --yes [--wait | --force]
                                 stop its readers, delete its VM and its ISO file, forget it
  collector update <conn> [--wait | --force]
                                 start the collector again from this manager's image (same name, place,
                                 addresses and VMs) and wait until it reports in. Both are refused while
                                 copies run through it or a cutover runs or is planned within 30 minutes:
                                 --wait does it when they end (new copies through it wait up to 10 min),
                                 --force interrupts the copies (they continue by themselves; never a cutover)
  node uninstall <node> [--forget] [--timeout SECONDS]
                                 remove hcimig from a source machine (its program, log spool, folders) or
                                 from a Hyper-V host (its readers stop first); --forget also forgets a
                                 source that has no migration. Waits for the answer (default 300 s);
                                 exit 1 with the command to run there yourself when the machine is not
                                 reporting in
  collector deploy <conn> --remote   ... for a VMware site elsewhere: it joins through the public address
  wan status                     machines at other sites: settings, the firewall rule, remote nodes, join codes
  wan enable --address HOST[:PORT] [--listen :8444] [--allow CIDR,...] [--new-vms on|off]
                                 let machines at other sites reach this manager (HOST:PORT as seen from them)
                                 --new-vms on: new VMs may also report in through that address, for
                                 destinations whose networks cannot reach this manager directly (a
                                 tenant's network at a provider)
  wan disable                    stop the public listener
  wan join-code [--for linux|windows|hyperv|vmware|nutanix|other] [--hours 24] [--uses 1]
                                 a one-time code and the command to run on the remote machine
  wan revoke <code-id>           make a join code unusable
` + ctlNotifyHelp + `
<job>, S and <vm> are names or ids. Typical unattended run:
  hcimig ctl create --source web01 --interval 30 && hcimig ctl provision web01 &&
  hcimig ctl wait web01 --state ready && hcimig ctl sync web01 && hcimig ctl wait web01 --state synced &&
  hcimig ctl cutover web01 --yes && hcimig ctl wait web01 --state done
`

type ctl struct {
	base, token string
	hc          *http.Client
	json        bool
	mgrVersion  string            // the manager's release, once asked (httpError)
	mgrClock    time.Duration     // how far the manager's clock is ahead of this computer's (clockNote)
	causes      map[string]string // the causes of the rows read, in words (machines)
	// colForce, colWait: collector update / remove --force, --wait.
	colForce, colWait bool
}

// orderWait: how long the answer to an order may take. The manager answers when the
// platform has done its part: the first new VM of a site also uploads the boot image, a
// busy SCP takes minutes for a power order, and a cutover hook has up to two. An order that
// ctl does not wait for is carried out all the same, and a script would take it for failed.
const orderWait = 20 * time.Minute

func (c *ctl) call(method, path string, body interface{}) (map[string]interface{}, error) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Hcimig", "1")
	req.Header.Set("X-Hcimig-TZ", localZone())
	req.Header.Set("Content-Type", "application/json")
	hc := *c.hc
	if method != "GET" && hc.Timeout < orderWait {
		hc.Timeout = orderWait
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, c.noAnswer(err)
	}
	defer resp.Body.Close()
	if at, err := http.ParseTime(resp.Header.Get("Date")); err == nil {
		c.mgrClock = time.Until(at)
	}
	var out map[string]interface{}
	b, _ := io.ReadAll(resp.Body)
	json.Unmarshal(b, &out)
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.httpError(method, path, resp.StatusCode, b)
	}
	return out, nil
}

// httpError: the manager's own message; without one (a call this manager
// does not have answers the router's plain "404 page not found"), say so,
// never an empty "<nil>".
func (c *ctl) httpError(method, path string, code int, body []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	json.Unmarshal(body, &e)
	if e.Error != "" {
		return errors.New(localTimes(e.Error))
	}
	call := method + " " + strings.SplitN(path, "?", 2)[0]
	if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
		return fmt.Errorf("this manager (release %s) is older than this CLI (release %s) and has no %s: update the manager, or use the CLI that came with it",
			c.managerVersion(), Version, call)
	}
	msg := strings.TrimSpace(string(body))
	if len(msg) > 200 {
		msg = msg[:200]
	}
	if msg == "" {
		msg = http.StatusText(code)
	}
	return fmt.Errorf("%s: HTTP %d: %s", call, code, msg)
}

// shellPath: the state without the machines (connections, destinations, options), which stays
// small. The whole one is every machine there is, and the manager does nothing else while it
// encodes them: nearly two seconds at 20,000 machines.
const shellPath = "/api/state?jobs=0"

// managerVersion: the manager's release, from the state (asked once).
func (c *ctl) managerVersion() string {
	if c.mgrVersion != "" {
		return c.mgrVersion
	}
	c.mgrVersion = "unknown"
	req, err := http.NewRequest("GET", c.base+shellPath, nil)
	if err != nil {
		return c.mgrVersion
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return c.mgrVersion
	}
	defer resp.Body.Close()
	var st struct {
		Options struct {
			Version string `json:"version"`
		} `json:"options"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 256<<20)).Decode(&st) == nil && st.Options.Version != "" {
		c.mgrVersion = st.Options.Version
	}
	return c.mgrVersion
}

func (c *ctl) shell() map[string]interface{} {
	s, err := c.call("GET", shellPath, nil)
	if err != nil {
		fatal("%v", err)
	}
	return s
}

// node is one machine as the manager has it, nil for one that it does not have.
func (c *ctl) node(id string) map[string]interface{} {
	n, err := c.call("GET", "/api/nodes/"+url.PathEscape(id), nil)
	if err != nil && err.Error() != "no such node" {
		fatal("%v", err)
	}
	return n
}

// sourceKind: what the source of a job is: "runs" (a machine running its
// own system; also when it cannot be told), "image" (a machine started
// from the hcimig image) or "file" (a disk image file).
func (c *ctl) sourceKind(node string) string {
	m := obj(c.node(node), "machine")
	switch {
	case m["boot_image"] == true:
		return "image"
	case str(m, "platform") == "image":
		return "file"
	}
	return "runs"
}

// queryEscape: a value for a query string (where a local "url" hides the package).
func queryEscape(s string) string { return url.QueryEscape(s) }

func list(s map[string]interface{}, key string) []map[string]interface{} {
	var out []map[string]interface{}
	if l, ok := s[key].([]interface{}); ok {
		for _, x := range l {
			if m, ok := x.(map[string]interface{}); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func str(m map[string]interface{}, k string) string {
	if v, ok := m[k]; ok && v != nil {
		return fmt.Sprint(v)
	}
	return ""
}

// find resolves a name or id; ambiguous or unknown names are errors that
// list the choices, so an automated caller can correct itself.
func find(items []map[string]interface{}, what, ref string) map[string]interface{} {
	var hit []map[string]interface{}
	var names []string
	for _, it := range items {
		names = append(names, str(it, "name"))
		if str(it, "id") == ref || strings.EqualFold(str(it, "name"), ref) {
			hit = append(hit, it)
		}
	}
	if len(hit) > 1 {
		one, why := ofOneName(hit)
		if one == nil {
			fatal("%s %q: %s", what, ref, why)
		}
		return one
	}
	if len(hit) != 1 {
		fatal("%s %q: there is none of that name or id (there are: %s)", what, ref, firstNames(names))
	}
	return hit[0]
}

// ofOneName: which of several items of one name is meant; nil: what to tell the person who
// named it. A machine that was installed again under a new identity leaves its old entries
// listed, offline (the lab, 2026-12-05), and so does one that was migrated: the one that
// reports is meant. But where the servers of two sites are called alike, the one whose line
// is down is no old entry. Items without the field (jobs, destinations) are not told apart.
func ofOneName(hit []map[string]interface{}) (one map[string]interface{}, why string) {
	var on []map[string]interface{}
	var ids []string
	for _, it := range hit {
		id := str(it, "id")
		if it["online"] == true {
			on = append(on, it)
			id += " reports from " + str(it, "remote")
		}
		ids = append(ids, id)
	}
	list := strings.Join(ids, ", ")
	if len(on) == 1 {
		old := true
		for _, it := range hit {
			old = old && (it["online"] == true || it["migrated"] == true || !otherCards(it, on[0]))
		}
		if old {
			return on[0], ""
		}
	}
	if _, isNode := hit[0]["online"].(bool); isNode && len(on) == 0 {
		return nil, fmt.Sprintf("%d entries of this name and none of them is reporting in (ids: %s). If the machine was migrated or its agent removed, install the agent on it again and use the new entry; to use an earlier entry all the same, name its id", len(hit), list)
	}
	return nil, fmt.Sprintf("there are %d of this name: give the id of the one you mean (%s)", len(hit), list)
}

// otherCards: a and b have network cards, and none in common: they are two machines.
func otherCards(a, b map[string]interface{}) bool {
	x, y := strs(a, "macs"), strs(b, "macs")
	for _, m := range x {
		for _, n := range y {
			if strings.EqualFold(m, n) {
				return false
			}
		}
	}
	return len(x) > 0 && len(y) > 0
}

func (c *ctl) emit(v interface{}, human func()) {
	if c.json || human == nil {
		b, _ := json.MarshalIndent(v, "", "  ")
		fmt.Println(string(b))
		return
	}
	human()
}

// lastFinishedPass: the newest pass that ended (worked or failed), nil when
// none has: a pass that runs has no figures yet.
func lastFinishedPass(ps []interface{}) map[string]interface{} {
	for i := len(ps) - 1; i >= 0; i-- {
		p, _ := ps[i].(map[string]interface{})
		if p == nil {
			continue
		}
		secs, _ := p["seconds"].(float64)
		if ok, _ := p["ok"].(bool); ok || str(p, "error") != "" || secs > 0 {
			return p
		}
	}
	return nil
}

// asOf: as of when a new VM holds its source, in a job's from_copy or last_copy.
func asOf(c map[string]interface{}) string {
	if to := str(c, "data_to"); to != "" {
		return "between " + localTimes(str(c, "data_at")) + " and " + localTimes(to)
	}
	return "at " + localTimes(str(c, "data_at"))
}

// jobFacts prints what holds a job up or what it is doing: where it
// stopped, the cause the machine list gives, and the progress of a running
// pass.
func (c *ctl) jobFacts(j map[string]interface{}, cause string) {
	if st := str(j, "failed_step"); st != "" && inLineWords(j) != "" {
		fmt.Printf("   the copy before it stopped at: %s\n", st)
	} else if st != "" {
		fmt.Printf("   stopped at: %s\n", st)
	}
	if cause != "" {
		fmt.Printf("   cause: %s\n", localTimes(cause))
	}
	if o := orderedWords(j); o != "" {
		fmt.Println("   " + localTimes(o) + " (hcimig ctl stop takes it back)")
	}
	if f, ok := j["from_copy"].(map[string]interface{}); ok && (str(j, "state") == "done" || str(j, "state") == "cutover") {
		fmt.Printf("   started from the last copy, without a final one: the new VM holds the source as it was %s\n", asOf(f))
	}
	if l, ok := j["last_copy"].(map[string]interface{}); ok {
		fmt.Printf("   if the source is gone for good: hcimig ctl start-from-copy %s starts the new VM as the source was %s\n", str(j, "name"), asOf(l))
	}
	facts, notes := addressLines(j)
	for _, l := range append(append(append(facts, aheadNotes(j)...), notes...), timesOfJob(j)...) {
		fmt.Println("   " + l)
	}
	if e, ok := j["source_elsewhere"].(map[string]interface{}); ok && str(e, "taken") == "" {
		fmt.Printf("   source: silent, and a machine with its network card asks from another network. If the source's own screen shows %s, it is the source: hcimig ctl source-take %s --yes\n", claimsFrom(e), str(j, "name"))
	}
	if w, ok := j["source_shutting"].(map[string]interface{}); ok {
		fmt.Println("   source: " + shuttingWords(w, time.Now()) + ". To switch it off now: hcimig ctl cut-power " + str(j, "name") + " --yes")
	}
	if l := oldWords(j); l != "" {
		fmt.Println("   source: " + l)
	}
	// The check after the cutover: one line, then what each statement
	// rests on, as the manager recorded it.
	if c, ok := j["check"].(map[string]interface{}); ok && str(j, "state") == "done" {
		line := map[string]string{"checked": "Migrated, checked", "look": "Migrated, needs a look", "off": "Migrated, left off"}[str(c, "state")]
		if line == "" {
			line = "Migrated, not checked yet"
		}
		if w := str(c, "why"); w != "" {
			line += ": " + localTimes(w)
		}
		fmt.Printf("   check: %s\n", line)
		if p, ok := c["person"].(map[string]interface{}); ok {
			by := str(p, "by")
			if by == "" {
				by = "a person"
			}
			line = by + " looked at the new VM (" + localTimes(str(p, "at")) + ") and says that it is in order"
			if left, _ := p["left"].([]interface{}); len(left) > 0 {
				line = by + " says that the new VM was started (" + localTimes(str(p, "at")) + ")"
			}
			if n := str(p, "note"); n != "" {
				line += ": " + n
			}
			fmt.Printf("     %s\n", line)
		}
		for _, x := range list(c, "rows") {
			fmt.Printf("     %-8s %-8s %s\n", str(x, "key"), str(x, "state"), localTimes(str(x, "text")))
		}
	}
	for _, l := range noStartLines(j) {
		fmt.Println("   " + l)
	}
	if b, ok := j["back"].(map[string]interface{}); ok && str(j, "state") == "failed" && str(j, "failed_step") == "cutover.go-back" {
		// Only while the machine stands where going back left it: the
		// record stays on the job, but after a new copy or cutover its
		// "THE SOURCE IS STILL OFF" was a stale alarm (the lab, release 141).
		fmt.Printf("   went back: %s. %s\n", localTimes(str(b, "vm")), localTimes(str(b, "source")))
	}
	if p, ok := j["progress"].(map[string]interface{}); ok && (str(j, "state") == "syncing" || str(j, "state") == "cutover") {
		done, _ := p["total_done"].(float64)
		total, _ := p["total_size"].(float64)
		pct := 0.0
		if total > 0 {
			pct = done * 100 / total
		}
		fmt.Printf("   progress: %s %.1f %%%s: compared %s of %s, sent %s (%s on the wire)\n", str(p, "phase"), pct, aboutLeft(j),
			transfer.Human(int64(done)), transfer.Human(int64(total)), transfer.Human(num(p, "sent_bytes")), transfer.Human(num(p, "wire_bytes")))
	}
}

// noStartLines: why the new VM of a machine does not start, as hcimig read it from its
// disks, or that it is looking (a job's no_start). Nothing once its system is up.
func noStartLines(j map[string]interface{}) (out []string) {
	l, _ := j["no_start"].(map[string]interface{})
	c, _ := j["check"].(map[string]interface{})
	if l == nil {
		return nil
	}
	if str(l, "state") != "over" {
		out = append(out, "why the new VM does not start: hcimig is looking since "+localTimes(str(l, "at"))+": "+localTimes(str(l, "detail")))
		if s := str(l, "state"); s != "back" && s != "off" {
			out = append(out, "  to end it: hcimig ctl see-why-end "+str(j, "name"))
		}
		return out
	}
	for _, r := range list(c, "rows") {
		if str(r, "key") == "up" && str(r, "state") == "checked" {
			return nil
		}
	}
	if str(l, "end") != "looked" {
		return []string{"why the new VM does not start: hcimig could not look: " + localTimes(str(l, "why")) + "; " + localTimes(str(l, "detail"))}
	}
	out = append(out, "why the new VM does not start (read from its disks "+localTimes(str(l, "since"))+"):")
	for _, f := range list(l, "found") {
		out = append(out, "  "+localTimes(str(f, "text")))
		if do := str(f, "do"); do != "" {
			out = append(out, "    what to do: "+do)
		}
	}
	if log := str(l, "log"); log != "" {
		lines := strings.Split(strings.TrimRight(log, "\n"), "\n")
		if len(lines) > 10 {
			lines = lines[len(lines)-10:]
		}
		out = append(out, "  the last lines of "+str(l, "log_from")+":")
		for _, s := range lines {
			out = append(out, "    "+s)
		}
	}
	return out
}

// oldWords says what the source of a machine that is cut over does now (a job's
// old_now, old_vm); empty where nothing was left to do about it.
func oldWords(j map[string]interface{}) string {
	o, _ := j["old_now"].(map[string]interface{})
	v, _ := j["old_vm"].(map[string]interface{})
	by := func(m map[string]interface{}) string {
		if who := str(m, "by"); who != "" {
			return ", as " + who + " ordered"
		}
		return ""
	}
	s := ""
	switch str(o, "state") {
	case "going":
		w, _ := v["order"].(map[string]interface{})
		return "being shut down" + by(w) + " (" + localTimes(str(w, "at")) + ")"
	case "off":
		if t := str(v, "shut_at"); t != "" {
			return "shut down after the cutover" + by(map[string]interface{}{"by": v["shut_by"]}) + " (" + localTimes(t) + ")"
		}
		if t := str(v, "seen_off"); t != "" {
			return "off since " + localTimes(t) + "; hcimig did not shut it down"
		}
		return ""
	case "on":
		s = "it runs"
	case "net-off":
		s = "it runs without its network"
	case "":
		return ""
	}
	if on, _ := o["can_shut"].(bool); on {
		return s + ". To shut it down: hcimig ctl old-off " + str(j, "name") + " --yes"
	}
	if why := str(o, "cannot_shut"); why != "" {
		s += ". It cannot be shut down from here: " + localTimes(why)
	}
	return s
}

// shuttingWords says how it stands with a source that was told to shut down and
// is still on (a job's source_shutting).
func shuttingWords(w map[string]interface{}, now time.Time) string {
	since, _ := time.Parse(time.RFC3339Nano, str(w, "since"))
	s := "told to shut down " + agoShort(now.Sub(since)) + " and still on"
	if works, _ := w["works"].(bool); works {
		s += "; its system still works"
	}
	if t := str(w, "cut_ordered"); t != "" {
		s += "; its power is being cut, as ordered at " + localTimes(t)
	} else if why := str(w, "cut_failed"); why != "" {
		s += "; its power could not be cut: " + why
	}
	return s
}

// jobRow: the job's row in the machine list and its cause in words (nil
// and "" from a manager without the list). It is asked for by its id: more
// names than one page holds can have this one's name in them.
func (c *ctl) jobRow(j map[string]interface{}) (map[string]interface{}, string) {
	res, err := c.call("GET", "/api/machines?"+url.Values{"q": {str(j, "id")}, "page_size": {"50"}, "facets": {"0"}}.Encode(), nil)
	if err != nil {
		return nil, ""
	}
	texts, _ := res["cause_text"].(map[string]interface{})
	for _, r := range list(res, "machines") {
		if str(r, "id") != str(j, "id") {
			continue
		}
		k := str(r, "cause")
		if k != "" && texts != nil && str(texts, k) != "" {
			k = str(texts, k) + " (" + k + ")"
		}
		return r, k
	}
	return nil, ""
}

// orderedWords: a job, or its row in the machine list, whose cutover was ordered
// and has not begun: since when, and what it waits for ("": there is none, or the
// manager is older and does not say).
func orderedWords(j map[string]interface{}) string {
	w := str(j, "cutover_waits")
	if w == "" {
		return ""
	}
	since := "its planned time has come"
	if t := localTime(str(j, "cutover_ordered")); t != "" {
		since = "ordered at " + t
	}
	return "CUTOVER WAITS (" + since + ", starts by itself): " + w
}

// inLineWords: the line of a machine whose next copy waits its turn while its own words are still
// those that the copy before it failed with; "" where they say it themselves. Without it "ctl jobs"
// showed only the old failure, as if the machine stood still because of it.
func inLineWords(j map[string]interface{}) string {
	pos, _ := j["queue_pos"].(float64)
	d := str(j, "detail")
	if pos < 1 || d == "" || strings.HasPrefix(d, "waits") {
		return ""
	}
	n, _ := j["queue_len"].(float64)
	if n < pos {
		n = pos
	}
	at := ""
	if w := str(j, "queue_for"); w != "" {
		at = " at " + w
	}
	was := "failed: "
	if strings.HasPrefix(d, "paused by the manager") { // no failure: it made room for the others
		was = "was "
	}
	return fmt.Sprintf("waits its turn%s: place %.0f of %.0f in its line; the copy before it %s%s", at, pos, n, was, d)
}

// untilWords: until when what was ordered waits, as the end of a sentence ("": not said).
func untilWords(out map[string]interface{}) string {
	if t := localTime(str(out, "until")); t != "" {
		return ", until " + t
	}
	return ""
}

// localTime: a time in an answer by this computer's clock ("": s is none).
func localTime(s string) string {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

// localWhen: localTime of a value in an answer; one that is no time as it came.
func localWhen(v interface{}) string {
	if v == nil {
		return "-"
	}
	s := fmt.Sprint(v)
	if t := localTime(s); t != "" {
		return t
	}
	return s
}

// firstNames: the names that a refused one is told, not thousands of them.
func firstNames(names []string) string {
	const most = 12
	if len(names) == 0 {
		return "none"
	}
	sort.Strings(names)
	if n := len(names) - most; n > 0 {
		return strings.Join(names[:most], ", ") + fmt.Sprintf(" and %d more", n)
	}
	return strings.Join(names, ", ")
}

func num(m map[string]interface{}, k string) int64 {
	f, _ := m[k].(float64)
	return int64(f)
}

// managerZone: the zone of the manager's clock, read from the offset of the
// job's creation time (the job log's times are written in it).
func managerZone(j map[string]interface{}) *time.Location {
	if t, err := time.Parse(time.RFC3339Nano, str(j, "created")); err == nil {
		_, off := t.Zone()
		return time.FixedZone("", off)
	}
	return time.UTC
}

// logLineLocal turns the "MM-DD HH:MM:SS text" of a job log line, written
// in the manager's zone and without a year, into this computer's time with
// the year (taken from the job's creation; a month before it is the next
// year). Other lines are printed as they are.
func logLineLocal(line string, zone *time.Location, created string) string {
	// Since release 40: "2006-01-02 15:04:05 -07:00 text".
	const withZone = "2006-01-02 15:04:05 -07:00"
	if len(line) > len(withZone) && line[len(withZone)] == ' ' {
		if t, err := time.Parse(withZone, line[:len(withZone)]); err == nil {
			return t.Local().Format("2006-01-02 15:04:05") + manager.LocalTimes(line[len(withZone):], time.Local, t)
		}
	}
	if len(line) < 15 || line[14] != ' ' {
		return line
	}
	ct, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return line
	}
	ct = ct.In(zone)
	t, err := time.ParseInLocation("2006-01-02 15:04:05", fmt.Sprintf("%04d-%s", ct.Year(), line[:14]), zone)
	if err != nil {
		return line
	}
	if t.Before(ct.Add(-24 * time.Hour)) {
		t = t.AddDate(1, 0, 0) // the log went past a new year
	}
	return t.Local().Format("2006-01-02 15:04:05") + line[14:]
}

func gib(v interface{}) string {
	f, _ := v.(float64)
	return fmt.Sprintf("%.1f GiB", f/(1<<30))
}

func ctlMain(args []string) {
	fs := newFlags("ctl")
	mgr := fs.String("manager", envOr("HCIMIG_MANAGER", "https://127.0.0.1:8443"), "manager URL")
	tf := fs.String("token-file", envOr("HCIMIG_ADMIN_TOKEN_FILE", "hcimig-data/admin-token"), "file with the admin token")
	asJSON := fs.Bool("json", false, "print JSON")
	// A wrong flag before the command: how ctl is called, not every command.
	top, _, _ := strings.Cut(ctlHelp, "\nCommands:\n")
	fs.Usage = func() { fmt.Fprint(os.Stderr, top+"\nAll commands: hcimig ctl help\n") }
	fs.Parse(args)
	rest := fs.Args()
	if len(rest) == 0 {
		fmt.Fprint(os.Stderr, ctlHelp)
		os.Exit(2)
	}
	if rest[0] == "help" {
		// No token needed: also the smoke test of a built CLI
		// (scripts/check.sh).
		if len(rest) > 1 && ctlPart(rest[1]) != "" {
			fmt.Print(ctlPart(rest[1]))
			return
		}
		fmt.Print(ctlHelp)
		return
	}
	tok, err := os.ReadFile(*tf)
	if err != nil {
		fatal("cannot read the admin token: %v (use --token-file)", err)
	}
	pin, url := "", *mgr
	if i := strings.Index(url, "#sha256="); i >= 0 {
		pin, url = url[i+8:], url[:i]
	}
	c := &ctl{base: strings.TrimRight(url, "/"), token: strings.TrimSpace(string(tok)), json: *asJSON,
		hc: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{TLSClientConfig: proto.PinnedTLS(pin)}}}

	cmd, a := rest[0], rest[1:]
	// Notifications and cutover hooks parse their own flags (ctlnotify.go).
	switch cmd {
	case "notify":
		c.notifyCmd(a)
		return
	case "hooks":
		c.hooksCmd(a)
		return
	}
	// Flags may follow the positional arguments (ctl cutover web01 --yes).
	sub := newFlags("ctl " + cmd)
	sub.Usage = flagHelp(cmd)
	yes := sub.Bool("yes", false, "confirm")
	withVM := sub.Bool("with-vm", false, "delete: also delete the new VM hcimig made")
	goneFlag := sub.Bool("gone", false, "remove-half-made, tidy-source: you deleted it yourself; clear the note only")
	source := sub.String("source", "", "")
	name := sub.String("name", "", "")
	destn := sub.String("destination", "", "") // empty: the manager picks the only real destination
	disks := sub.String("disks", "", "")
	emptyDisks := sub.String("empty-disks", "", "")
	srcCards := sub.String("source-cards", "", "")
	interval := sub.Int("interval", 0, "")
	keepMAC := sub.Bool("keep-mac", false, "")
	keepUUID := sub.Bool("keep-uuid", false, "")
	raid := sub.String("raid", "", "")
	var sets multi
	sub.Var(&sets, "set", "")
	addrCheck := sub.String("address-check", "", "") // create, batch: the job setting address_check
	noQ := sub.Bool("no-quiesce", false, "")
	// What is done to the source at cutover is never chosen for the
	// person: without a flag nothing is done to it. The two older flags
	// are still accepted.
	srcAfter := sub.String("source-after", "", "")
	keepSrc := sub.Bool("keep-source-running", false, "")
	shutSrc := sub.Bool("shutdown-source", false, "")
	noStart := sub.Bool("no-start", false, "")
	ifOff := sub.Bool("start-if-off", false, "")
	path := sub.String("path", "auto", "")
	limit := sub.Int("limit-mbps", 0, "")
	timesF := sub.String("times", "", "") // create, batch, list apply, act settings (ctltimes.go)
	startAt := sub.String("start-at", "", "")
	jobF := sub.String("job", "", "")
	want := sub.String("state", "synced", "")
	timeout := sub.Int("timeout", 86400, "")
	level := sub.String("level", "info", "")
	stepF := sub.String("step", "", "")
	follow := sub.Bool("follow", false, "")
	outF := sub.String("o", "", "")
	reportCSV := sub.Bool("csv", false, "")
	reportCards := sub.Bool("cards", false, "")
	reportPlan := sub.Bool("as-plan", false, "")
	reportLang := sub.String("lang", "en", "")
	reportFull := sub.Bool("full", false, "")
	reportXLSX := sub.Bool("xlsx", false, "")
	reportCut := sub.Bool("cut-over", false, "")
	reportOpen := sub.Bool("open", false, "")
	var reportMark, reportUnmark wholeWords
	sub.Var(&reportMark, "mark", "")
	sub.Var(&reportUnmark, "unmark", "")
	subJSON := sub.Bool("json", false, "")
	place := sub.String("place", "", "")
	dstore := sub.String("datastore", "", "")
	network := sub.String("network", "", "")
	cpus := sub.Int("cpus", 0, "")
	memGB := sub.Int("memory", 0, "")
	ip := sub.String("ip", "", "")
	gw := sub.String("gw", "", "")
	dns := sub.String("dns", "", "")
	dhcp := sub.Bool("dhcp", false, "")
	anyway := sub.Bool("anyway", false, "")
	pool := sub.String("pool", "", "")
	tenant := sub.String("tenant", "", "")
	group := sub.String("vm-group", "", "") // the VM group in SCP; --group is the list filter (problem, ready, ...)
	storageClass := sub.String("storage-class", "", "")
	scpConn := sub.String("scp", "", "")
	// target: what --pool/--tenant/--vm-group/--network/--storage-class/
	// --datastore say (nil: nothing). --network: a comma list, one per
	// card in order, each <ref>[=<ip>].
	target := func() map[string]interface{} {
		if *pool == "" && *tenant == "" && *group == "" && *network == "" && *storageClass == "" && *dstore == "" {
			return nil
		}
		t := map[string]interface{}{"destination": *destn, "datastore": *dstore, "pool": *pool, "tenant": *tenant, "group": *group,
			"create_group": *group != "", "storage_class": *storageClass, "scp": *scpConn}
		if *network != "" {
			var cards []map[string]string
			for _, n := range splitList(*network) {
				ref, ip, _ := strings.Cut(n, "=")
				cards = append(cards, map[string]string{"network": ref, "ip": ip})
			}
			t["cards"] = cards
		}
		for k, v := range t {
			if v == "" || v == false {
				delete(t, k)
			}
		}
		return t
	}
	remote := sub.Bool("remote", false, "")
	address := sub.String("address", "", "")
	listen := sub.String("listen", "", "")
	allow := sub.String("allow", "", "")
	newVMs := sub.String("new-vms", "", "")
	forW := sub.String("for", "linux", "")
	hours := sub.Int("hours", 24, "")
	uses := sub.Int("uses", 1, "")
	keepAgent := sub.Bool("keep-agent", false, "")
	tierF := sub.Int("tier", 0, "")
	atOnceF, inTurnF := sub.Bool("at-once", false, ""), sub.Bool("in-turn", false, "")
	noteF := sub.String("note", "", "")
	forget := sub.Bool("forget", false, "")
	deep := sub.Bool("deep", false, "")
	vmF := sub.String("vm", "", "")
	leftOver := sub.Bool("remove-left-over", false, "")
	var mf machineFilter
	sub.StringVar(&mf.q, "q", "", "")
	sub.StringVar(&mf.group, "group", "", "")
	sub.StringVar(&mf.site, "site", "", "")
	sub.StringVar(&mf.platform, "platform", "", "")
	sub.StringVar(&mf.connection, "connection", "", "")
	sub.StringVar(&mf.cluster, "cluster", "", "")
	sub.StringVar(&mf.host, "host", "", "")
	sub.StringVar(&mf.wave, "wave", "", "")
	sub.StringVar(&mf.cause, "cause", "", "")
	sub.StringVar(&mf.rule, "rule", "", "")
	sub.StringVar(&mf.plan, "plan", "", "")
	sub.StringVar(&mf.old, "old", "", "")
	sub.BoolVar(&mf.leftOff, "left-off", false, "")
	sub.BoolVar(&mf.otherNet, "other-network", false, "")
	cardF := sub.Int("card", 0, "")
	sub.StringVar(&mf.sort, "sort", "", "")
	folder := sub.String("folder", "", "")
	refs := sub.String("refs", "", "")
	ids := sub.String("ids", "", "")
	from := sub.String("from", "", "")
	key := sub.String("key", "", "")
	argF := sub.String("arg", "", "")
	autoStart := sub.Bool("auto-start", false, "")
	noWait := sub.Bool("no-wait", false, "")
	diskMayMove := sub.Bool("disk-may-move", false, "")
	force := sub.Bool("force", false, "")
	waitFor := sub.Bool("wait", false, "")
	replace := sub.String("replace", "", "") // list import: the list this file is a newer export of
	show := sub.String("show", "", "")       // list preview: only the rows in this state
	var pos []string
	for len(a) > 0 {
		if strings.HasPrefix(a[0], "-") {
			sub.Parse(a)
			a = sub.Args()
			continue
		}
		pos, a = append(pos, a[0]), a[1:]
	}
	if f := foreignFlag(sub, cmd); f != "" {
		fmt.Fprintf(os.Stderr, "hcimig: %s does not take %s; nothing was done\n", cmd, f)
		sub.Usage()
		os.Exit(2)
	}
	if *addrCheck != "" {
		// A flag of its own for the job setting; the manager checks the value.
		sets = append(sets, "address_check="+*addrCheck)
	}
	arg := func(i int, what string) string {
		if len(pos) <= i {
			fatal("%s: missing %s (hcimig ctl help %s)", cmd, what, cmd)
		}
		return pos[i]
	}
	job := func() map[string]interface{} { return c.jobByRef(arg(0, "<job>")) }
	act := func(j map[string]interface{}, action, argv string) map[string]interface{} {
		p := "/api/jobs/" + str(j, "id") + "/" + action
		if argv != "" {
			p += "?arg=" + argv
		}
		out, err := c.call("POST", p, nil)
		if err != nil {
			fatal("%v", err)
		}
		if out == nil {
			out = map[string]interface{}{}
		}
		return out
	}
	printJobs := func(js []map[string]interface{}) {
		w := 20
		for _, j := range js {
			if n := len([]rune(str(j, "name"))); n > w {
				w = n
			}
		}
		if w > 64 {
			w = 64
		}
		fmt.Printf("%-*s %-12s %-10s %s\n", w, "JOB", "STATE", "SCHEDULE", "DETAIL")
		for _, j := range js {
			sch := "manual"
			if n, _ := j["interval_min"].(float64); n > 0 {
				sch = fmt.Sprintf("%.0f min", n)
			}
			d := str(j, "detail")
			if d == "" {
				d = copyUnderWay(j)
			}
			if ps, ok := j["passes"].([]interface{}); ok && d == "" {
				if p := lastFinishedPass(ps); p != nil && p["ok"] == true { // of one that broke off: nothing it compared counts
					d = fmt.Sprintf("last copy: %s changed of %s compared", gib(p["changed"]), gib(p["compared"]))
				}
			}
			if t := str(j, "last_pass"); t != "" && d == "" {
				d = "last copy began " + localWhen(t) // the list has no figures of it
			}
			if t, ok := j["test"].(map[string]interface{}); ok {
				// A test start in progress belongs in the row: without it
				// the list said nothing of a test VM that runs, or of what
				// the platform did with it (the lab, 2026-12-07).
				td := "test start: " + str(t, "state")
				if x := str(t, "detail"); x != "" {
					td += " (" + x + ")"
				}
				if d != "" {
					td += "; " + d
				}
				d = td
			}
			if w := inLineWords(j); w != "" {
				d = w
			}
			if h, _ := j["heard"].(map[string]interface{}); str(h, "line_down") != "" {
				d = str(h, "text") // a running copy without a line: more than what the last one did
			}
			if o := orderedWords(j); o != "" {
				// It starts by itself: more than what the last copy did.
				if d != "" && !strings.Contains(o, strings.TrimPrefix(d, "waits: ")) {
					o += "; " + d
				}
				d = o
			}
			name := str(j, "name")
			if r := []rune(name); len(r) > w {
				name = string(r[:w-1]) + "…"
			}
			st := str(j, "status") // the machine list's word, as "ctl jobs" shows it
			if st == "" {
				st = str(j, "state")
			}
			fmt.Printf("%-*s %-12s %-10s %s\n", w, name, st, sch, localTimes(d))
		}
	}
	printNodes := func(ns []map[string]interface{}, kind string) {
		for _, l := range nodeTable(ns, kind, time.Now()) {
			fmt.Println(l)
		}
	}

	if *subJSON {
		c.json = true
	}
	switch cmd {
	case "trail":
		j := job()
		c.trail(str(j, "id"), trace.NormLevel(*level), *stepF, *follow)
		return
	case "report":
		id := ""
		if len(pos) > 0 {
			id = str(job(), "id")
		}
		if mf.group != "" && id != "" {
			fatal("report: give a machine or --group, not both")
		}
		if mf.group != "" && mf.wave != "" {
			fatal("report: give --wave or --group, not both")
		}
		if mf.group != "" {
			// The report of one application group (--group is a filter of
			// the machine list elsewhere; a report has none: lab,
			// 2026-12-11, it wrote the report of all machines instead).
			if _, err := c.call("GET", "/api/app-groups/"+pathEscape(mf.group), nil); err != nil {
				fatal("report --group %s: %v (the report of one application group: give the group's name, see hcimig ctl app-group list)", mf.group, err)
			}
		}
		mf.destination = *destn
		which := reportWhich(id, mf, *reportCut)
		switch {
		case len(reportMark) > 0 && len(reportUnmark) > 0:
			fatal("report: give --mark or --unmark, not both")
		case len(reportMark) > 0:
			c.reportMarks(which, id, reportMark, *noteF, false, *yes)
		case len(reportUnmark) > 0:
			c.reportMarks(which, id, reportUnmark, *noteF, true, *yes)
		case *reportOpen:
			c.reportOpen(which, *reportLang)
		default:
			c.report(which, *outF, *reportXLSX, *reportCSV, *reportCards, *reportPlan, *reportLang, *reportFull)
		}
		return
	case "bundle":
		if len(pos) == 0 {
			c.bundle("", *outF)
			return
		}
		c.bundle(str(job(), "id"), *outF)
		return
	case "check":
		c.check(arg(0, "<connection|destination>"), *deep, *vmF, *timeout, *leftOver)
		return
	case "wan":
		c.wan(arg(0, "status|enable|disable|join-code|revoke"), pos, *address, *listen, *allow, *newVMs, *forW, *hours, *uses)
		return
	case "status":
		if !c.json {
			c.status(os.Stdout)
			return
		}
		// Everything, for the scripts that read it.
		s, err := c.call("GET", "/api/state", nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(s, nil)
	case "jobs":
		rows, _ := c.machines(mf)
		var js []map[string]interface{}
		for _, r := range rows {
			if str(r, "kind") == "job" {
				r["state"] = r["status"]
				js = append(js, r)
			}
		}
		c.emit(js, func() { printJobs(js) })
	case "sources", "vms":
		kind := map[string]string{"sources": "agent", "vms": "receiver"}[cmd]
		out := c.nodes(kind)
		c.emit(out, func() { printNodes(out, kind) })
	case "machines":
		mf.destination = *destn
		rows, total := c.machines(mf)
		w := io.Writer(os.Stdout)
		if *outF != "" {
			f, err := os.Create(*outF)
			if err != nil {
				fatal("%v", err)
			}
			defer f.Close()
			w = f
		}
		if c.json && !*reportCSV {
			c.emit(rows, nil)
			return
		}
		printMachines(rows, c.causes, *reportCSV, w)
		if !*reportCSV && *outF == "" {
			fmt.Printf("%d machine(s)\n", total)
		}
	case "act":
		action := arg(0, "<action>")
		if action != "set-target" { // there it is where the machines go from now on
			mf.destination = *destn
		}
		var idl []string
		if *ids != "" {
			idl = splitList(*ids)
		} else if *from != "" {
			idl = readCSVColumn(*from, "id")
		}
		v := *argF
		if action == "remove" && *withVM {
			v = "with-vm" // also delete the new VMs hcimig made (an operation)
		}
		if action == "set-target" && v == "" {
			// The target from the same flags as ctl target.
			t := target()
			if t == nil && *destn != "" {
				t = map[string]interface{}{"destination": *destn}
			}
			if t == nil {
				fatal("act set-target: give --destination [--datastore], or --pool --tenant --vm-group --network ..., or --arg JSON")
			}
			b, _ := json.Marshal(t)
			v = string(b)
		}
		if action == "settings" && (*timesF != "" || *startAt != "") {
			set := map[string]interface{}{}
			if v != "" && json.Unmarshal([]byte(v), &set) != nil {
				fatal("--arg: give a JSON object with what changes")
			}
			addTimes(set, *timesF, *startAt)
			b, _ := json.Marshal(set)
			v = string(b)
		}
		if action == "plan-cutover" && v != "" && v != "off" {
			at, err := timeSaid(v)
			if err != nil {
				fatal("--arg: %v, or off", err)
			}
			v = at.Format(time.RFC3339)
		}
		c.actMany(action, v, idl, mf, *yes)
	case "batch":
		conn := arg(0, "<connection>")
		if f := givenOf(sub, "disks", "empty-disks", "source-cards", "raid", "keep-agent"); f != "" {
			fatal("batch does not take --%s: it is for one machine (hcimig ctl create)", f)
		}
		body := map[string]interface{}{"connection": conn, "key": *key, "wave": mf.wave}
		switch {
		case *refs != "":
			body["refs"] = splitList(*refs)
		case *from != "":
			// A CSV with a ref column, or a name column (names are
			// looked up in the connection's list).
			if vals := readCSVColumnOpt(*from, "ref"); vals != nil {
				body["refs"] = vals
			} else {
				body["refs"] = c.refsByName(conn, readCSVColumn(*from, "name"))
			}
		case mf.cluster != "" || mf.host != "" || *folder != "" || mf.q != "":
			body["select"] = map[string]string{"cluster": mf.cluster, "host": mf.host, "folder": *folder, "q": mf.q}
		default:
			fatal("batch: give --refs, --from FILE, or --cluster/--host/--folder/--q")
		}
		after, err := sourceAfterFlag(*srcAfter, *keepSrc, *shutSrc)
		if err != nil {
			fatal("%v", err)
		}
		body["setup"] = map[string]interface{}{"destination": *destn, "interval_min": *interval, "keep_mac": *keepMAC, "keep_uuid": *keepUUID, "freeze": !*noQ,
			"source_after": after, "start_destination": !*noStart, "off_stays_off": !*ifOff, "path": *path, "limit_mbps": *limit, "auto_start": *autoStart}
		if p, err := setFlags(sets); err != nil {
			fatal("%v", err)
		} else if p != nil {
			body["setup"].(map[string]interface{})["params"] = p
		}
		if t := target(); t != nil {
			body["setup"].(map[string]interface{})["target"] = t
		}
		if *diskMayMove {
			body["setup"].(map[string]interface{})["disk_may_move"] = true
		}
		addTimes(body["setup"].(map[string]interface{}), *timesF, *startAt)
		c.batch(conn, body, !*noWait)
	case "list":
		if f := givenOf(sub, "destination", "datastore", "network", "pool", "tenant", "vm-group", "storage-class", "scp"); f != "" {
			fatal("list does not take --%s: the list says where each machine goes (its columns destination, datastore and network_map), and the mapping rules where it does not", f)
		}
		if f := givenOf(sub, "disks", "empty-disks", "source-cards", "raid", "keep-agent"); f != "" {
			fatal("list does not take --%s: it is for one machine (hcimig ctl create)", f)
		}
		lo := listOpts{replace: *replace, waves: splitList(mf.wave), show: *show, q: mf.q, key: *key, out: *outF, yes: *yes, wait: !*noWait}
		if *autoStart || *interval > 0 || *srcAfter != "" || *keepSrc || *shutSrc || *limit > 0 || *timesF != "" || *startAt != "" || *noQ || *noStart || *ifOff || *keepMAC || *keepUUID || *path != "auto" || *diskMayMove || len(sets) > 0 {
			// The set-up of ctl batch, for the machines the list adds.
			after, err := sourceAfterFlag(*srcAfter, *keepSrc, *shutSrc)
			if err != nil {
				fatal("%v", err)
			}
			lo.setup = map[string]interface{}{"interval_min": *interval, "keep_mac": *keepMAC, "keep_uuid": *keepUUID, "freeze": !*noQ, "source_after": after,
				"start_destination": !*noStart, "off_stays_off": !*ifOff, "path": *path, "limit_mbps": *limit, "auto_start": *autoStart}
			if p, err := setFlags(sets); err != nil {
				fatal("%v", err)
			} else if p != nil {
				lo.setup["params"] = p
			}
			if *diskMayMove {
				lo.setup["disk_may_move"] = true
			}
			addTimes(lo.setup, *timesF, *startAt)
		}
		c.lists(pos, lo)
	case "job":
		j := job()
		row, cause := c.jobRow(j)
		if row != nil && str(row, "status") != "" {
			j["status"] = str(row, "status")
		}
		c.emit(j, func() {
			printJobs([]map[string]interface{}{j})
			c.jobFacts(j, cause)
			if l, ok := j["log"].([]interface{}); ok {
				zone := managerZone(j)
				fmt.Printf("   log (times in this computer's zone, %s):\n", manager.ZoneLabel(time.Local, time.Now()))
				for _, x := range l {
					fmt.Println("  ", logLineLocal(fmt.Sprint(x), zone, str(j, "created")))
				}
			}
		})
	case "create":
		if *source == "" {
			fatal("create: --source is required")
		}
		n := find(c.nodes("agent"), "source", *source)
		// Without --name the manager names it, in the time zone of its
		// Settings or else this computer's (sent with every call).
		after, err := sourceAfterFlag(*srcAfter, *keepSrc, *shutSrc)
		if err != nil {
			fatal("%v", err)
		}
		body := map[string]interface{}{"source_node": str(n, "id"), "name": *name, "destination": *destn, "interval_min": *interval,
			"keep_mac": *keepMAC, "keep_uuid": *keepUUID, "freeze": !*noQ, "source_after": after, "shutdown_source": after == "shutdown", "start_destination": !*noStart, "off_stays_off": !*ifOff, "path": *path, "limit_mbps": *limit,
			"keep_agent": *keepAgent, "auto_start": *autoStart}
		addTimes(body, *timesF, *startAt)
		if mf.wave != "" {
			body["wave"] = mf.wave
		}
		switch *raid {
		case "", "plain":
		case "as-is":
			body["raid_as_is"] = true
		default:
			fatal("--raid is plain (the default: a software RAID set the source's reader can turn arrives as one plain disk) or as-is (copied with its disks, as it is)")
		}
		if *disks != "" {
			body["disks"] = splitList(*disks)
		}
		if *emptyDisks != "" {
			body["empty_disks"] = splitList(*emptyDisks)
		}
		if *srcCards != "" {
			body["cards"] = splitList(*srcCards)
		}
		if p, err := setFlags(sets); err != nil {
			fatal("%v", err)
		} else if p != nil {
			body["params"] = p
		}
		if t := target(); t != nil {
			body["target"] = t
			delete(body, "destination")
		}
		out, err := c.call("POST", "/api/jobs", body)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			fmt.Println("created job", out["id"])
			// What the manager said at creation (the pre-check's notes,
			// "this source was migrated before", ...) is said here too,
			// not only in the job's record.
			for _, l := range createNotes(out["log"]) {
				fmt.Println("  " + l)
			}
		})
	case "provision", "sync", "handover", "verify", "reset-tracking", "update-agent", "test-start", "test-end", "reimage":
		av := ""
		if cmd == "test-start" && len(pos) > 1 {
			// "isolated": the word asked for a domain controller's test VM.
			av = pos[1]
		}
		if cmd == "sync" && len(pos) > 1 {
			av = pos[1] // "now": not behind the copies of other machines
		}
		out := act(job(), cmd, av)
		c.emit(map[string]string{"ok": cmd}, func() {
			if cmd == "sync" || cmd == "verify" {
				fmt.Println(copyOrdered(out, pos[0]))
				return
			}
			if out["creating"] == true {
				fmt.Println(vmOrdered(out))
				return
			}
			fmt.Println(cmd, "started")
		})
	case "cut-power":
		j := job()
		w, ok := j["source_shutting"].(map[string]interface{})
		if !ok {
			fatal("cut-power %s: the source of this machine is not being shut down now", str(j, "name"))
		}
		if !*yes {
			fatal("cut-power %s switches its source off now, as with a power cut (%s). What its system has not finished is lost: one that installs updates may not start again. Repeat with --yes to confirm", str(j, "name"), shuttingWords(w, time.Now()))
		}
		act(j, "cut-power", "")
		c.emit(map[string]string{"ok": "cut-power"}, func() {
			fmt.Println("the source is being switched off (see: hcimig ctl job " + str(j, "name") + ")")
		})
	case "old-off":
		j := job()
		if !*yes {
			look := ""
			if chk, _ := j["check"].(map[string]interface{}); str(chk, "state") == "off" {
				look = " Its new VM is off too: start it when the machine is needed (hcimig ctl start-vm " + str(j, "name") + ")."
			} else if str(chk, "state") != "checked" && str(j, "state") == "done" {
				look = " Its new VM is not checked yet: look at it first."
			}
			fatal("old-off %s shuts its source down now. Nothing on it is deleted.%s Repeat with --yes to confirm", str(j, "name"), look)
		}
		act(j, "old-off", "")
		c.emit(map[string]string{"ok": "old-off"}, func() {
			fmt.Println("the source is being shut down (see: hcimig ctl job " + str(j, "name") + ")")
		})
	case "start-vm":
		j := job()
		if !*yes {
			also := ""
			if o := oldWords(j); o != "" {
				also = " Its source: " + strings.TrimSuffix(o, ".") + "."
			}
			fatal("start-vm %s starts its new VM.%s Two machines with one name and one address must not run on one network. Repeat with --yes to confirm", str(j, "name"), also)
		}
		act(j, "start-vm", "")
		c.emit(map[string]string{"ok": "start-vm"}, func() {
			fmt.Println("the new VM is started (see: hcimig ctl job " + str(j, "name") + ", its line check)")
		})
	case "see-why":
		j := job()
		if !*yes {
			fatal("see-why %s switches its new VM off for some minutes and starts it from the boot image, which reads its disks and writes nothing to them. Then it gets its own disk back and is started. Repeat with --yes to confirm", str(j, "name"))
		}
		act(j, "see-why", "")
		c.emit(map[string]string{"ok": "see-why"}, func() {
			fmt.Println("hcimig looks why the new VM does not start; what it finds is in: hcimig ctl job " + str(j, "name"))
		})
	case "see-why-end":
		j := job()
		act(j, "see-why-end", "")
		c.emit(map[string]string{"ok": "see-why-end"}, func() {
			fmt.Println("hcimig stops looking; the new VM gets its own disk back (see: hcimig ctl job " + str(j, "name") + ")")
		})
	case "start-held":
		// A cutover that waits with the new VM not started (the job's
		// source_hold): because its copied system may not start, because an
		// address of the source answered on the new VM's network, because
		// the source is not known to be off, or because it has not confirmed
		// that its stopped services stay stopped. Or the platform did not
		// start it (start_refused): "anyway" asks again.
		// connect also for a finished machine whose new VM was started with
		// its network cards disconnected (vm_cards_off).
		j := job()
		how := ""
		if len(pos) > 1 {
			how = pos[1]
		}
		hold, _ := j["source_hold"].(map[string]interface{})
		if hold == nil && str(j, "start_refused") == "" && !(how == "connect" && j["vm_cards_off"] != nil) {
			fatal("start-held %s: this machine's cutover does not wait with its new VM not started", str(j, "name"))
		}
		switch how {
		case "connect":
			if !*yes {
				fatal("start-held %s connect puts the new VM on the network on your word (%s): repeat with --yes to confirm", str(j, "name"), localTimes(str(j, "detail")))
			}
			act(j, "connect-cards", "")
			c.emit(map[string]string{"ok": "start-held", "how": how}, func() { fmt.Println("the new VM's network cards are connected") })
		case "tell-again":
			act(j, "source-off", "")
			c.emit(map[string]string{"ok": "start-held", "how": how}, func() {
				fmt.Println("the source is told again to go off; the new VM is started when it is (see: hcimig ctl job " + str(j, "name") + ")")
			})
		case "look":
			act(j, "boot", "look")
			c.emit(map[string]string{"ok": "start-held", "how": "look"}, func() {
				fmt.Println("the new VM looks again whether the address answers on its network; the cutover goes on by itself when nobody does (see: hcimig ctl job " + str(j, "name") + ")")
			})
		case "anyway", "cards-off":
			if !*yes {
				fatal("start-held %s %s starts the new VM on your word, although hcimig could not see that it is safe (%s): repeat with --yes to confirm", str(j, "name"), how, localTimes(str(j, "detail")))
			}
			arg := ""
			if how == "cards-off" {
				arg = "cards-off"
			}
			act(j, "boot", arg)
			c.emit(map[string]string{"ok": "start-held", "how": how}, func() { fmt.Println("the new VM is being started; the record says it was a person's choice") })
		default:
			fatal("start-held <job> look | anyway --yes | cards-off --yes | connect --yes | tell-again (look: only for a cutover that waits because an address answered; connect: for a new VM started with cards-off; tell-again: for one that waits until its source is off)")
		}
	case "source-take":
		// A machine asks from another network to go on as the source.
		j := job()
		e, _ := j["source_elsewhere"].(map[string]interface{})
		if e == nil {
			fatal("source-take %s: no machine asks from another network to go on as its source", str(j, "name"))
		}
		if !*yes {
			fatal("source-take %s: compare the address on the source's own screen with %s; if it is the same machine, repeat with --yes", str(j, "name"), claimsFrom(e))
		}
		act(j, "source-take", "")
		c.emit(map[string]string{"ok": "source-take"}, func() {
			fmt.Println("taken: the source goes on when it asks again, within about half a minute; what was copied stays")
		})
	case "claimed":
		// Another machine claims to be the new VM: what the machine's page
		// offers for it.
		j, how := job(), arg(1, "take|keep|recreate")
		cl, _ := j["claimed"].(map[string]interface{})
		if cl == nil {
			fatal("claimed %s: no other machine claims to be its new VM", str(j, "name"))
		}
		at := claimsFrom(cl)
		said := map[string]string{
			"take":     "taken: the VM at " + at + " is bound with its next report, within about two minutes; the next copy compares the disks once",
			"keep":     "the new VM that reported first is kept",
			"recreate": "the new VM is being deleted and made again",
		}[how]
		switch {
		case said == "":
			fatal("claimed <job> take --yes | keep | recreate --yes")
		case how == "take" && !*yes:
			fatal("claimed %s take: open the new VM's console on the platform and compare its address with %s; if it is the same VM, repeat with --yes", str(j, "name"), at)
		case how == "recreate" && !*yes:
			fatal("claimed %s recreate deletes the new VM with what was copied to it and starts over: repeat with --yes to confirm", str(j, "name"))
		}
		act(j, "claim-"+how, "")
		c.emit(map[string]string{"ok": "claimed", "how": how}, func() { fmt.Println(said) })
	case "accept-role":
		// A person's word to cut over a domain controller whose source
		// keeps running on the network past the final copy; "off" takes
		// it back. Recorded with the machine and in the audit record.
		v := arg(1, "domain-controller|off")
		act(job(), "accept-role", v)
		c.emit(map[string]string{"ok": "accept-role", "arg": v}, func() {
			if v == "off" {
				fmt.Println("taken back: the cutover is refused again as the machine is set up")
			} else {
				fmt.Println("recorded: this machine is cut over as it is set up")
			}
		})
	case "accept-live":
		// A person's word to cut over a Windows machine whose last copy
		// read volumes without a shadow copy, or a running machine whose
		// final copy may not show one moment; "pause": to have its
		// writes paused although that looks too short; "no" takes it back.
		// Recorded with the machine (who and when) and in the audit record.
		v := arg(1, "yes|no|pause")
		if v != "yes" && v != "no" && v != "pause" {
			fatal("accept-live <job> yes|no|pause")
		}
		act(job(), "accept-live", v)
		c.emit(map[string]string{"ok": "accept-live", "arg": v}, func() {
			if v == "no" {
				fmt.Println("taken back: the cutover is refused again while the reason for your word stands")
			} else if v == "pause" {
				fmt.Println("recorded: writes are paused for the final copy, although it may take longer than the agent lets a pause last. If it does, that copy is not used and nothing is cut over")
			} else {
				fmt.Println("recorded: this machine is cut over as it is, although its copy may not be of one point in time")
			}
		})
	case "accept-address":
		v := arg(1, "yes|no")
		if v != "yes" && v != "no" {
			fatal("accept-address <job> yes|no")
		}
		act(job(), "accept-address", v)
		c.emit(map[string]string{"ok": "accept-address", "arg": v}, func() {
			if v == "yes" {
				fmt.Println("recorded: a cutover does not wait for the machine that has this address")
			} else {
				fmt.Println("taken back: a cutover waits until the address is free")
			}
		})
	case "accept-stay-behind":
		// A person's word that disks no copy of this machine has stay
		// behind on purpose; "no" takes it back. Recorded with the machine
		// (who and when) and in the audit record.
		v := arg(1, "yes|no")
		if v != "yes" && v != "no" {
			fatal("accept-stay-behind <job> yes|no")
		}
		act(job(), "accept-stay-behind", v)
		c.emit(map[string]string{"ok": "accept-stay-behind", "arg": v}, func() {
			if v == "no" {
				fmt.Println("taken back: the cutover waits again for your word on the disks that are not copied")
			} else {
				fmt.Println("recorded: the disks that are not copied stay behind, and the new VM starts without them")
			}
		})
	case "accept-clock":
		act(job(), "accept-clock", "")
		c.emit(map[string]string{"ok": "accept-clock"}, func() {
			fmt.Println("recorded: this machine is copied although its host's clock differs from hcimig's. The copy starts now, or when its turn comes")
		})
	case "start-from-copy":
		// Without --yes the manager is asked with no word: it answers what the order
		// would do, or why it cannot be given.
		if *argF != "" && *argF != "mixed" {
			fatal("start-from-copy <job> --yes [--arg mixed]")
		}
		v := *argF
		if v == "" && *yes {
			v = "yes"
		} else if !*yes {
			v = ""
		}
		act(job(), "start-from-copy", v)
		c.emit(map[string]string{"ok": "start-from-copy", "arg": v}, func() {
			fmt.Println("the new VM is prepared to start from the last copy that ended well. Keep the old machine off the network: the two are the same machine")
		})
	case "mark-checked":
		act(job(), "mark-checked", queryEscape(*argF))
		c.emit(map[string]string{"ok": "mark-checked"}, func() {
			fmt.Println("recorded: you looked at the new VM, and it is in order. The migration report says so with your name")
		})
	case "go-back":
		if at, over := licenceEnd(job()); over {
			fmt.Fprintln(os.Stderr, "note: the VMware licence of the source's host ended on "+localTimes(at)+". If it was not renewed, the source does not start and both machines are off: check that in vSphere first")
		}
		if *argF == "" {
			fatal("go-back: give the machine's name with --arg to confirm (it changes production machines)")
		}
		act(job(), "go-back", queryEscape(*argF))
		// Said what was done (it printed nothing, lab 2026-12-10): the
		// record of the going back, read again.
		after := job()
		back, _ := after["back"].(map[string]interface{})
		c.emit(map[string]interface{}{"ok": "go-back", "back": back}, func() {
			fmt.Println("went back after the cutover:")
			fmt.Println("   new VM: " + localTimes(str(back, "vm")))
			fmt.Println("   source: " + localTimes(str(back, "source")))
			n := str(after, "name")
			fmt.Printf("   to cut over again: hcimig ctl reimage %s, then sync %s, then cutover %s --yes\n", n, n, n)
			fmt.Println("   what was written on the new VM since the cutover is only there, and that sync overwrites it: save what is still needed of it first")
		})
	case "boot":
		// The new VM of a cutover that stopped before the start. A cutover
		// hook that held it is asked again; --arg without-hook starts it on
		// the caller's word (the record says so).
		act(job(), "boot", *argF)
		c.emit(map[string]string{"ok": cmd}, func() { fmt.Println("the new VM is switched to its disk and started as chosen") })
	case "bind":
		j, vm := job(), find(c.nodes("receiver"), "vm", arg(1, "<vm>"))
		fmt.Fprintln(os.Stderr, "note: "+disksOfVM(vm))
		if !*yes {
			fatal("bind %s %s: everything on the disks of that VM is overwritten: repeat with --yes to confirm", str(j, "name"), str(vm, "name"))
		}
		act(j, "bind", str(vm, "id"))
		c.emit(map[string]string{"ok": "bind"}, func() { fmt.Println("bound") })
	case "stop":
		j := job()
		out := act(j, "stop", "")
		// The source confirms, or the manager closes the pass after 30 s.
		deadline := time.Now().Add(time.Duration(*timeout) * time.Second)
		if *timeout == 86400 {
			deadline = time.Now().Add(90 * time.Second)
		}
		for {
			j = c.jobByRef(str(j, "id"))
			st := str(j, "state")
			if j["stopping"] == nil && st != "syncing" && st != "cutover" {
				for _, k := range []string{"took_back", "plan_stays", "plan_group", "said"} {
					if out[k] != nil {
						j[k] = out[k] // what the answer to the order said
					}
				}
				c.emit(j, func() {
					said, d := str(out, "said"), str(j, "detail")
					if said != "" && said != d {
						fmt.Println(localTimes(said))
					}
					if d == "" {
						d = st
					}
					fmt.Println(str(j, "name")+":", localTimes(d)) // not "is ready": so is one without its first copy
				})
				return
			}
			if time.Now().After(deadline) {
				c.emit(j, func() { fmt.Println("the time to wait is over:", str(j, "name"), "is", st) })
				os.Exit(3)
			}
			time.Sleep(time.Second)
		}
	case "network":
		if *name != "" { // how machines call it: a name, or ("none") its IP
			n := *name
			if n == "none" {
				n = ""
			}
			out, err := c.call("POST", "/api/manager/address", map[string]interface{}{"name": n, "anyway": *anyway})
			if err != nil {
				fatal("%v", err)
			}
			c.emit(out, func() {
				fmt.Println("machines call this manager at", str(out, "called"))
				printMoved(out)
			})
			return
		}
		if *ip == "" && *gw == "" && *dns == "" && !*dhcp {
			out, err := c.call("GET", "/api/manager/network", nil)
			if err != nil {
				fatal("%v", err)
			}
			if a, err := c.call("GET", "/api/manager/address", nil); err == nil { // an older manager has none
				out["machines_call"] = a
			}
			c.emit(out, func() {
				b, _ := json.MarshalIndent(out, "", "  ")
				fmt.Println(string(b))
			})
			return
		}
		// Only what is given is sent: what is left out stays as it is.
		body := map[string]string{}
		for k, v := range map[string]string{"ip": *ip, "gw": *gw, "dns": *dns} {
			if v != "" {
				body[k] = v
			}
		}
		if *dhcp {
			body = map[string]string{"net": "dhcp"}
		}
		out, err := c.call("PUT", "/api/manager/network", body)
		if err != nil {
			fatal("%v", err)
		}
		// Confirmed by reaching the manager again: at its new address if it
		// changed. Without that, it rolls back by itself.
		bases := []string{c.base}
		if *ip != "" {
			if scheme, rest, ok := strings.Cut(c.base, "://"); ok {
				hostport := strings.SplitN(rest, "/", 2)[0]
				nb := scheme + "://" + strings.SplitN(*ip, "/", 2)[0]
				if i := strings.LastIndex(hostport, ":"); i >= 0 && !strings.Contains(hostport[i:], "]") {
					nb += hostport[i:]
				}
				bases = append([]string{nb}, bases...)
			}
		}
		b, cerr := confirmNetwork(bases, 55*time.Second, 3*time.Second, func(base string, limit time.Duration) error {
			cc, hc := *c, *c.hc
			hc.Timeout = limit
			cc.base, cc.hc = base, &hc
			_, err := cc.call("POST", "/api/manager/network/confirm", map[string]string{})
			return err
		})
		if cerr == nil {
			c.emit(out, func() { fmt.Println("network changed and confirmed through", b) })
			return
		}
		fatal("the change could not be confirmed (%v): it is taken back by itself at %s", cerr, localWhen(out["rolls_back_at"]))
	case "target":
		j := job()
		t := target()
		if t == nil && *destn != "" {
			t = map[string]interface{}{"destination": *destn}
		}
		if t == nil {
			fatal("target: give --destination [--datastore] [--network ...], or --pool --tenant --vm-group --network ref[=ip],... [--storage-class]")
		}
		out, err := c.call("PUT", "/api/jobs/"+str(j, "id")+"/target", t)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			var t *manager.Target
			b, _ := json.Marshal(out["target"])
			json.Unmarshal(b, &t)
			fmt.Println(str(j, "name"), "goes to", orDash(t.Words(), str(out, "destination")))
		})
	case "destination":
		one := ""
		if len(pos) > 0 {
			one = pos[0]
		}
		c.destinationCmd(one, sets)
	case "address":
		j, a := job(), ""
		if len(pos) > 1 {
			a = pos[1]
		}
		c.addressCmd(j, a, *cardF, *gw, *dns)
	case "backup":
		file := arg(0, "<file>")
		resp, err := c.get("/api/backup")
		if err != nil {
			fatal("%v", err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			fatal("%v", err)
		}
		if err := os.WriteFile(file, b, 0o600); err != nil {
			fatal("%v", err)
		}
		c.emit(map[string]interface{}{"file": file, "bytes": len(b)}, func() { fmt.Printf("backup written to %s (%d bytes)\n", file, len(b)) })
	case "restore":
		file := arg(0, "<file>")
		if !*yes {
			fatal("restore replaces this manager's state at its next start: add --yes")
		}
		b, err := os.ReadFile(file)
		if err != nil {
			fatal("%v", err)
		}
		out, err := c.call("POST", "/api/restore", json.RawMessage(b))
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			fmt.Printf("the backup of manager %v is checked and ready. It is put in place %v\n", out["manager_id"], out["applies"])
			if n := str(out, "note"); n != "" {
				fmt.Println("note:", n)
			}
		})
	case "times":
		kind, name := "all", ""
		for _, f := range [][2]string{{"source", mf.connection}, {"site", mf.site}, {"destination", *destn}, {"wave", mf.wave}, {"machine", *jobF}} {
			if f[1] == "" {
				continue
			}
			if name != "" {
				fatal("times: give one of --connection, --site, --destination, --wave and --job")
			}
			kind, name = f[0], f[1]
		}
		var j map[string]interface{}
		if kind == "machine" {
			j = c.jobByRef(name)
		}
		c.times(pos, kind, name, j)
	case "app-group":
		turn := map[bool]string{true: "at once"}[*atOnceF]
		if *inTurnF {
			turn = "in turn"
		}
		c.appGroup(pos, *tierF, *noteF, turn, *argF, *yes)
	case "interval":
		every := arg(1, "<minutes>")
		act(job(), "interval", every)
		c.emit(map[string]string{"ok": "interval"}, func() {
			if every == "0" {
				fmt.Println("no schedule: a copy starts when you order one")
			} else {
				fmt.Println("the changes are copied every", every, "min")
			}
		})
	case "plan":
		// A time for the cutover, in this computer's local time, or "off".
		j := job()
		if len(pos) < 2 {
			c.planned(j)
			return
		}
		v := pos[1]
		if v != "off" {
			at, err := timeSaid(v)
			if err != nil {
				fatal("%v, or off", err)
			}
			c.noteTime("/api/jobs/"+str(j, "id"), at, "hcimig ctl plan "+str(j, "name"))
			v = at.Format(time.RFC3339)
		}
		act(j, "cutover-at", queryEscape(v))
		c.emit(map[string]string{"ok": "plan", "at": v}, func() {
			if v == "off" {
				fmt.Println("the planned cutover was cancelled")
			} else {
				fmt.Printf("cutover planned for %s: it starts by itself when the machine is ready then, or gets ready within an hour of it\n", localWhen(v))
			}
		})
	case "virtio":
		v := arg(1, "on|off")
		act(job(), "virtio", v)
		c.emit(map[string]string{"ok": "virtio", "virtio": v}, func() {
			if v == "off" {
				fmt.Println("the new VM stays on an IDE disk after the cutover")
			} else {
				fmt.Println("the new VM starts from a VirtIO disk when its system has the driver")
			}
		})
	case "source-after":
		v := arg(1, "keep|disconnect|shutdown")
		act(job(), "source-after", v)
		c.emit(map[string]string{"ok": "source-after", "source_after": v}, func() {
			when := " (a VM read through its platform before the final copy, so nothing it writes is missed; it is put back if the cutover does not happen)"
			fmt.Println(map[string]string{"keep": "nothing is done to the source at cutover: one that runs keeps running, on the network",
				"disconnect": "at cutover the source is taken off the network and keeps running" + when,
				"shutdown":   "at cutover the source is shut down" + when}[v])
		})
	case "takeover":
		j := job()
		from := arg(1, "<manager-id>")
		if !*yes {
			fatal("taking %s over from manager %s lets this manager remove that manager's snapshots of it: repeat with --yes to confirm", str(j, "name"), from)
		}
		act(j, "takeover", from)
		c.emit(map[string]string{"ok": "takeover", "from": from}, func() {
			fmt.Println(str(j, "name"), "taken over from manager", from+": its next copy removes that manager's snapshots of it")
		})
	case "manager":
		if len(pos) > 0 && pos[0] == "rotate-admin-token" {
			if !*yes {
				fatal("manager rotate-admin-token: the current admin token stops at once (scripts and other machines that hold it too), as do console sign-ins made with it: repeat with --yes")
			}
			out, err := c.call("POST", "/api/manager", map[string]bool{"rotate_admin_token": true})
			if err != nil {
				fatal("%v", err)
			}
			c.emit(out, func() {
				fmt.Printf("the admin token was replaced; the new one is in %v on the manager machine (hcimig ctl there reads it from that file)\n", out["admin_token_file"])
			})
			break
		}
		var body interface{}
		if *name != "" {
			body = map[string]string{"name": *name}
		}
		method := "GET"
		if body != nil {
			method = "POST"
		}
		out, err := c.call(method, "/api/manager", body)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() { fmt.Printf("manager %v  %v\n", out["id"], out["display_name"]) })
	case "tidy-source":
		j, arg, done := job(), "", "hcimig tries again now to remove it from the source"
		if *goneFlag {
			arg, done = "gone", "noted: nothing is left on the source"
		}
		act(j, cmd, arg)
		c.emit(map[string]string{"ok": cmd}, func() { fmt.Println(done) })
	case "remove-half-made":
		j := job()
		if !*yes {
			fatal("remove-half-made %s deletes a VM on the platform: repeat with --yes to confirm", str(j, "name"))
		}
		arg := ""
		if *goneFlag {
			arg = "gone"
		}
		act(j, cmd, arg)
		c.emit(map[string]string{"ok": cmd}, func() { fmt.Println("the half-made VM is cleared: the VM can be created again") })
	case "cutover", "delete":
		j := job()
		var check map[string]interface{}
		if cmd == "cutover" { // also without --yes: there is time for it yet
			facts, notes := addressLines(j)
			me, _ := c.call("GET", "/api/me", nil)
			check, _ = c.call("GET", "/api/jobs/"+str(j, "id")+"/cutover-check", nil)
			if check != nil {
				delete(j, "see_to") // the check has a line for each of them, with what to do
			}
			for _, l := range append(append(append(append(facts, worksOnNote(me, j)...), aheadNotes(j)...), checkNotes(str(j, "name"), check)...), notes...) {
				fmt.Fprintln(os.Stderr, l)
			}
		}
		// What the console shows before a cutover: the source is left
		// running and the new VM is started beside it.
		if cmd == "cutover" && str(j, "app_group") != "" {
			// Its service is cut over together by the group's own order.
			fmt.Fprintf(os.Stderr, "note: %s is in application group %s. This cuts over this machine alone; to cut the group over together, in its order: hcimig ctl app-group cutover %s --yes\n", str(j, "name"), str(j, "app_group"), str(j, "app_group"))
		}
		if cmd == "cutover" {
			kind := c.sourceKind(str(j, "source_node"))
			if j["source_off"] == true {
				kind = "off"
			}
			if _, off := j["source_found_off"].(map[string]interface{}); off {
				fmt.Fprintf(os.Stderr, `note: the source of %s is switched off, so its new VM is left off too at the end of the cutover. To have it started then: hcimig ctl act settings --ids %s --arg '{"start_destination":true}' --yes; to start it later: hcimig ctl start-vm %s --yes`+"\n", str(j, "name"), str(j, "id"), str(j, "name"))
			}
			for _, n := range cutoverNotes(str(j, "name"), str(j, "source_after"), j["start_destination"] == true, j["keep_mac"] == true, kind, str(obj(j, "params"), "address_check")) {
				fmt.Fprintln(os.Stderr, n)
			}
			if n := twiceNote(j, check); n != "" {
				fmt.Fprintln(os.Stderr, n)
			}
			if v := str(j, "vm_older"); v != "" {
				how := "restart it before the cutover: hcimig ctl reimage " + str(j, "name")
				if str(j, "destination") == "manual" {
					how = "start it from a new download of its boot image before the cutover"
				}
				fmt.Fprintf(os.Stderr, "note: the new VM of %s still runs the boot image of an older build (%s), and that build adapts the copied system. To use the manager's own, %s (the next copy then compares the disks once in full)\n", str(j, "name"), v, how)
			}
			if ph, _ := j["pause_hold"].(map[string]interface{}); ph != nil && ph["fits"] == true {
				fmt.Fprintln(os.Stderr, "note: "+localTimes(pauseHoldWords(str(j, "name"), str(j, "id"), ph)))
			}
		}
		if !*yes {
			fatal("%s %s changes production: repeat with --yes to confirm", cmd, str(j, "name"))
		}
		arg := ""
		if cmd == "delete" && *withVM {
			arg = "with-vm"
		}
		out := act(j, cmd, arg)
		out["ok"] = cmd
		c.emit(out, func() {
			if w := str(out, "cutover_waits"); w != "" {
				fmt.Printf("ordered: the cutover of %s has not begun. It waits: %s. It starts by itself as soon as that is over%s\n   hcimig ctl stop %s takes it back\n", str(j, "name"), localTimes(w), untilWords(out), str(j, "name"))
				if strings.HasPrefix(w, "another machine on the new VM's network has") {
					fmt.Printf("   hcimig ctl accept-address %s yes does not wait for it\n", str(j, "name"))
				}
				if obj(out, "cutover_waits_for") != nil {
					fmt.Printf("   hcimig ctl act settings --ids %s --arg '{\"pair_wait\":false}' --yes does not wait: both can be off at the same time\n", str(j, "id"))
				}
				return
			}
			fmt.Println(cmd, "started")
		})
	case "wait":
		ref := str(job(), "id")
		deadline := time.Now().Add(time.Duration(*timeout) * time.Second)
		for {
			j := c.jobByRef(ref)
			st := str(j, "state")
			there, failed := isThere(j, *want)
			if there {
				c.emit(j, func() { fmt.Println(str(j, "name"), "is", st) })
				return
			}
			if failed {
				c.emit(j, func() { fmt.Println(str(j, "name"), "FAILED:", localTimes(str(j, "detail"))) })
				os.Exit(4)
			}
			if time.Now().After(deadline) {
				c.emit(j, func() { fmt.Println("the time to wait is over:", str(j, "name"), "is", st) })
				os.Exit(3)
			}
			time.Sleep(3 * time.Second)
		}
	case "collector":
		c.colForce, c.colWait = *force, *waitFor
		c.collector(arg(0, "status|deploy|remove|update"), arg(1, "<connection>"), *yes, *timeout,
			manager.CollectorReq{Place: *place, Datastore: *dstore, Network: *network, IP: *ip, GW: *gw, DNS: *dns, CPUs: *cpus, MemoryMB: *memGB * 1024, Remote: *remote})
	case "node":
		if arg(0, "uninstall") != "uninstall" {
			fatal("node: only \"uninstall\" (hcimig ctl help node)")
		}
		wait := *timeout
		if wait > 3600 {
			wait = 300
		}
		c.nodeUninstall(arg(1, "<node>"), *forget, time.Duration(wait)*time.Second)
	case "enroll":
		opt := func(i int) string {
			if len(pos) > i {
				return pos[i]
			}
			return ""
		}
		if opt(0) == "renew" {
			// A new key for the new VMs' boot images (admin). The images
			// follow at each destination's next new VM, or now with --now.
			path := "/api/enroll/renew"
			if opt(1) == "now" {
				path += "?upload=now"
			}
			out, err := c.call("POST", path, map[string]interface{}{})
			if err != nil {
				fatal("%v", err)
			}
			c.emit(out, func() {
				fmt.Printf("new VMs' key renewed (generation %v). New VMs already created keep working.\n", out["gen"])
				for _, d := range list(out, "destinations") {
					what := map[string]string{"next-vm": "new image uploaded at its next new VM", "uploading": "new image being uploaded now", "manual": "made by hand: each job's image has its own code"}[str(d, "done")]
					fmt.Printf("  %-24s %s\n", str(d, "destination"), what)
				}
			})
			return
		}
		if opt(0) == "hyperv" {
			path, n := "/api/enroll", opt(1)
			if n != "" {
				path += "?hyperv_hosts=" + queryEscape(n)
			}
			out, err := c.call("GET", path, nil)
			if err != nil {
				fatal("%v", err)
			}
			if n != "" && n != "1" && str(out, "hyperv_cluster") == "" {
				fatal("this manager is of an earlier version: its command is good for one host. Update the manager, or run \"hcimig ctl enroll hyperv\" for each host")
			}
			c.emit(out, func() {
				hc, _ := out["hyperv_code"].(map[string]interface{})
				fmt.Printf("Run the line under the host's Windows, on the host, in PowerShell as Administrator.\n\n%s", systemCommands(out, "hyperv", noHostThere))
				if all := str(out, "hyperv_cluster"); all != "" {
					fmt.Printf("Every node of a failover cluster at once (run it on one node; it uses PowerShell remoting):\n  %s\n\n", all)
				}
				if hosts := hc["max_uses"]; hosts != nil {
					used := ""
					if u, _ := hc["uses"].(float64); u > 0 {
						used = fmt.Sprintf(" (%v of them done)", u)
					}
					fmt.Printf("Works for %v host(s)%s until %s.\n", hosts, used, localWhen(hc["expires"]))
				}
			})
			return
		}
		path := "/api/enroll"
		if v := opt(0); v != "" {
			path += "?valid=" + strings.TrimSpace(v) // 24h, 7d or 30d (the manager checks)
		}
		out, err := c.call("GET", path, nil)
		if err != nil {
			fatal("%v", err)
		}
		c.emit(out, func() {
			ic, _ := out["install_code"].(map[string]interface{})
			fmt.Printf("Run the line under the machine's system, on the machine: Linux as root, Windows in PowerShell as Administrator.\n\n%s%s",
				systemCommands(out, "linux", noAgentThere), systemCommands(out, "windows", noAgentThere))
			fmt.Printf("These commands work until %s.\nA machine that is off: start it from the boot image at %v\n", localWhen(ic["expires"]), out["iso"])
		})
	default:
		fmt.Fprintln(os.Stderr, "hcimig: "+noSuchCommand(cmd))
		os.Exit(2)
	}
}

// nodeUninstall removes hcimig from a source machine or a Hyper-V host and
// waits until the node has answered.
func (c *ctl) nodeUninstall(ref string, forget bool, wait time.Duration) {
	n := find(append(c.nodes("agent"), c.nodes("hyperv-host")...), "node", ref)
	id := str(n, "id")
	if str(n, "kind") == "hyperv-host" {
		conn := ""
		for _, cn := range list(c.shell(), "connections") {
			if str(cn, "kind") == "hyperv" && str(cn, "node_id") == id {
				conn = str(cn, "name")
			}
		}
		if conn == "" {
			fatal("no Hyper-V connection for %s", str(n, "name"))
		}
		out, err := c.call("DELETE", "/api/connections/"+url.PathEscape(conn), nil)
		if err != nil {
			fatal("%v", err)
		}
		if cmd := str(out, "command"); cmd != "" {
			c.emit(out, func() {
				fmt.Printf("%s is not reporting in, so hcimig is still on it. It is out of the list now; to remove hcimig from the host, run this there:\n  %s\n", str(n, "name"), cmd)
			})
			os.Exit(1)
		}
	} else {
		p := "/api/nodes/" + url.PathEscape(id) + "/uninstall"
		if forget {
			p += "?forget=1"
		}
		if _, err := c.call("POST", p, nil); err != nil {
			fatal("%v", err)
		}
	}
	deadline := time.Now().Add(wait)
	for {
		cur := c.node(id)
		r, _ := cur["removal"].(map[string]interface{})
		st := str(r, "state")
		switch {
		case cur == nil || st == "removed":
			c.emit(map[string]interface{}{"node": str(n, "name"), "state": "removed", "removal": r}, func() { fmt.Println("hcimig removed from", str(n, "name")) })
			return
		case st == "partial" || st == "refused" || st == "unreachable":
			c.emit(map[string]interface{}{"node": str(n, "name"), "state": st, "removal": r}, func() {
				said := map[string]string{"partial": "hcimig was removed only in part", "refused": "hcimig was not removed", "unreachable": "hcimig was not removed"}[st]
				if d := localTimes(str(r, "detail")); d != "" {
					said += ". " + d
				}
				fmt.Println(str(n, "name")+":", said)
				if res, ok := r["result"].(map[string]interface{}); ok {
					if l, ok := res["left"].([]interface{}); ok {
						for _, x := range l {
							fmt.Println("  left:", x)
						}
					}
				}
				if cmd := str(r, "command"); cmd != "" && st != "partial" {
					fmt.Println("run this on the machine:\n ", cmd)
				}
			})
			os.Exit(1)
		}
		if time.Now().After(deadline) {
			c.emit(map[string]interface{}{"node": str(n, "name"), "state": st}, func() {
				fmt.Println(str(n, "name"), "has not answered yet. The same command again waits for its answer")
			})
			os.Exit(3)
		}
		time.Sleep(2 * time.Second)
	}
}

func (c *ctl) get(path string) (*http.Response, error) {
	req, err := http.NewRequest("GET", c.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, c.noAnswer(err)
	}
	if resp.StatusCode != 200 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
		return nil, c.httpError("GET", path, resp.StatusCode, b)
	}
	return resp, nil
}

// trail prints the events of a job, oldest first; with follow it keeps
// printing new ones until interrupted.
func (c *ctl) trail(id, level, step string, follow bool) {
	// From the very first event, page by page: asked without "since" the
	// manager answers with the newest events only, and the start of a long
	// job (its creation, its first copy) would be left out without a word.
	since := time.Unix(0, 0).UTC().Format(time.RFC3339Nano)
	if !c.json {
		fmt.Fprintf(os.Stderr, "# times on the manager's clock, in this computer's zone (%s); p<N> is the number of the copy (p0: before the first one)\n", manager.ZoneLabel(time.Local, time.Now()))
	}
	for {
		q := url.Values{"level": {level}, "limit": {"5000"}}
		if step != "" {
			q.Set("step", step)
		}
		if since != "" {
			q.Set("since", since)
		}
		resp, err := c.get("/api/jobs/" + url.PathEscape(id) + "/trail?" + q.Encode())
		if err != nil {
			fatal("%v", err)
		}
		var out struct {
			Events []trace.Event `json:"events"`
			More   bool          `json:"more"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if err != nil {
			fatal("reading the trail: %v", err)
		}
		for i := range out.Events {
			e := &out.Events[i]
			if c.json {
				b, _ := json.Marshal(e)
				fmt.Println(string(b))
			} else {
				fmt.Println(manager.TrailLineIn(e, time.Local))
			}
			since = e.RT.UTC().Format(time.RFC3339Nano)
		}
		if out.More && since != "" {
			continue // more after this page
		}
		if !follow {
			return
		}
		time.Sleep(2 * time.Second)
	}
}

// bundle saves the diagnostics bundle of a job.
func (c *ctl) bundle(id, out string) {
	// The manager reads every record before it sends the first byte: 59.5 s
	// for 131 machines on the lab (2026-12-15), and more with more of them.
	c.hc.Timeout = 30 * time.Minute
	p := "/api/jobs/" + url.PathEscape(id) + "/bundle"
	if id == "" {
		p, id = "/api/bundle", "manager"
	}
	resp, err := c.get(p)
	if err != nil {
		fatal("%v", err)
	}
	defer resp.Body.Close()
	if out == "" {
		if _, p, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil && p["filename"] != "" {
			out = filepath.Base(p["filename"])
		} else {
			out = "hcimig-" + id + ".tar.gz"
		}
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		fatal("%v", err)
	}
	n, err := io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fatal("writing %s: %v", out, err)
	}
	c.emit(map[string]interface{}{"file": out, "bytes": n}, func() {
		first := "steps.txt"
		if id == "manager" {
			first = "README.txt"
		}
		fmt.Printf("wrote %s (%d KiB). Read %s in it first.\n", out, (n+1023)/1024, first)
	})
}

// wan shows and changes the settings for machines at other sites.
// printMoved names the machines that know the manager only at an address of before (the
// "moved" of /api/wan and /api/manager/address), each with what brings it back.
func printMoved(v map[string]interface{}) {
	mv, _ := v["moved"].(map[string]interface{})
	l, _ := mv["not"].([]interface{})
	if len(l) == 0 {
		return
	}
	fmt.Printf("Its address changed (before: %v), and %d machine(s) do not know the present one:\n", mv["was"], len(l))
	do := map[string]string{"install": "run the install command there once more (it keeps its place)", "screen": "press 3 on its screen and type the new address",
		"itself": "hcimig restarts this new VM by itself"}
	for _, x := range l {
		n, _ := x.(map[string]interface{})
		fmt.Printf("  %-24s %-12s last seen %s: %s\n", str(n, "name"), str(n, "kind"), localWhen(n["last_seen"]), do[str(n, "do")])
	}
}

func (c *ctl) wan(action string, pos []string, address, listen, allow, newVMs, forW string, hours, uses int) {
	show := func(v map[string]interface{}) {
		c.emit(v, func() {
			on := "off"
			if v["enabled"] == true {
				on = "on"
			}
			fmt.Printf("Machines at other sites: %s", on)
			if v["running"] == true {
				fmt.Printf(" (public listener %v running)", v["listen"])
			} else if e := str(v, "error"); e != "" {
				fmt.Printf(" (not running: %s)", e)
			}
			fmt.Println()
			if r, ok := v["rule"].(map[string]interface{}); ok {
				fmt.Printf("Firewall: %v\n", r["text"])
			}
			if u := str(v, "public_url"); u != "" {
				fmt.Printf("Remote nodes use: %s\n", u)
			}
			if a, ok := v["allow"].([]interface{}); ok && len(a) > 0 {
				fmt.Printf("Allowed from: %v\n", a)
			}
			printMoved(v)
			if v["new_vms"] == true {
				fmt.Println("New VMs may report in through the public address (for destinations whose networks cannot reach this manager directly).")
			}
			ns, _ := v["remote_nodes"].([]interface{})
			if v["connected"] != true {
				fmt.Println("No remote machine has connected yet.")
			}
			for _, x := range ns {
				n := x.(map[string]interface{})
				in := "not reporting in"
				if n["online"] == true {
					in = "reporting in"
				}
				fmt.Printf("  %-24s %-12s %-16s from %v\n", str(n, "name"), str(n, "kind"), in, n["remote"])
			}
			if cs, _ := v["codes"].([]interface{}); len(cs) > 0 {
				fmt.Println("Join codes:")
				for _, x := range cs {
					jc := x.(map[string]interface{})
					fmt.Printf("  %-10s %-10s %-8s uses %v/%v  works until %s\n", str(jc, "id"), str(jc, "for"), str(jc, "state"), jc["uses"], jc["max_uses"], localWhen(jc["expires"]))
				}
			}
		})
	}
	switch action {
	case "status":
		v, err := c.call("GET", "/api/wan", nil)
		if err != nil {
			fatal("%v", err)
		}
		show(v)
	case "enable", "disable":
		cur, err := c.call("GET", "/api/wan", nil)
		if err != nil {
			fatal("%v", err)
		}
		body := map[string]interface{}{"enabled": action == "enable", "public_address": str(cur, "public_address"), "listen": str(cur, "listen"), "allow": cur["allow"]}
		if address != "" {
			body["public_address"] = address
		}
		if listen != "" {
			body["listen"] = listen
		}
		switch newVMs {
		case "":
		case "on", "off":
			body["new_vms"] = newVMs == "on"
		default:
			fatal("--new-vms: on or off")
		}
		if allow != "" {
			body["allow"] = splitList(allow)
		}
		v, err := c.call("POST", "/api/wan", body)
		if err != nil {
			fatal("%v", err)
		}
		show(v)
	case "join-code":
		v, err := c.call("POST", "/api/wan/codes", map[string]interface{}{"for": forW, "hours": hours, "max_uses": uses})
		if err != nil {
			fatal("%v", err)
		}
		c.emit(v, func() {
			fmt.Printf("Join code %v (good for %v use(s), until %s). ", v["id"], v["max_uses"], localWhen(v["expires"]))
			switch none := map[string]string{"linux": noAgentThere, "windows": noAgentThere, "hyperv": noHostThere}[forW]; none {
			case "":
				fmt.Printf("Run this on the remote machine:\n\n  %v\n", v[forW])
			default:
				fmt.Printf("Run the line under its system on the remote machine.\n\n%s", systemCommands(v, forW, none))
			}
		})
	case "revoke":
		if len(pos) < 2 {
			fatal("wan revoke: missing <code-id>")
		}
		if _, err := c.call("DELETE", "/api/wan/codes/"+url.PathEscape(pos[1]), nil); err != nil {
			fatal("%v", err)
		}
		c.emit(map[string]string{"ok": "revoked"}, func() { fmt.Println("revoked") })
	default:
		fatal("wan: status | enable | disable | join-code | revoke")
	}
}

// colHint: what to say after a refused update or removal.
func colHint(err error, what string) string {
	switch {
	case strings.Contains(err.Error(), "through this collector ("):
		return "\nsay --wait to have it " + what + " when they end (new copies through it wait meanwhile)"
	case strings.Contains(err.Error(), "a cutover goes first"):
		return ""
	}
	return ""
}

// collector shows, deploys or removes the collector of a vSphere connection.
func (c *ctl) collector(action, connRef string, yes bool, timeout int, req manager.CollectorReq) {
	conn := func() map[string]interface{} { return find(list(c.shell(), "connections"), "connection", connRef) }
	cn := str(conn(), "name")
	colOf := func() map[string]interface{} {
		m, _ := conn()["collector"].(map[string]interface{})
		return m
	}
	show := func(col map[string]interface{}) string {
		if col == nil {
			return "no collector"
		}
		s := fmt.Sprintf("%s: %s", str(col, "name"), str(col, "state"))
		if str(col, "state") == "uploading" {
			s += fmt.Sprintf(" %s%%", str(col, "progress"))
		}
		if str(col, "state") == "ready" {
			in := "not reporting in"
			if col["online"] == true {
				in = "reporting in"
			}
			s += fmt.Sprintf(" (%s, reads %s VM(s), %s)", in, str(col, "vms"), strings.Trim(str(col, "ips"), "[]"))
		}
		if d := localTimes(str(col, "detail")); d != "" {
			s += " - " + d
		}
		if u, _ := col["update"].(map[string]interface{}); u != nil {
			s += fmt.Sprintf(" - update %s -> %s: %s", str(u, "from"), str(u, "to"), str(u, "state"))
			if str(u, "state") == "running" {
				s += " (" + str(u, "step")
				if str(u, "step") == "upload" {
					s += " " + str(u, "progress") + "%"
				}
				s += ")"
			}
			if d := localTimes(str(u, "detail")); d != "" {
				s += " - " + d
			}
		}
		return s
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	switch action {
	case "status":
		col := colOf()
		c.emit(col, func() { fmt.Println(show(col)) })
	case "deploy":
		out, err := c.call("POST", "/api/connections/"+url.PathEscape(cn)+"/collector", req)
		if err != nil {
			fatal("%v", err)
		}
		if !c.json {
			size := ""
			if n := out["cpus"]; n != nil { // an older manager does not say it
				size = fmt.Sprintf(", %v CPU", n)
			}
			if num(out, "memory_mb") > 0 {
				size += ", " + gibMB(out["memory_mb"]) + " of memory"
			}
			fmt.Printf("deploying %v on %v, datastore %v, network %v%s\n", out["name"], out["place"], out["datastore"], out["network"], size)
		}
		last := ""
		for {
			col := colOf()
			if s := show(col); s != last && !c.json {
				fmt.Println(s)
				last = s
			}
			switch {
			case col == nil:
				fatal("the collector is not in the list any more: somebody removed it meanwhile")
			case str(col, "state") == "ready":
				c.emit(col, nil2(c.json))
				return
			case str(col, "state") == "failed":
				c.emit(col, nil2(c.json))
				os.Exit(4)
			case str(col, "late") == "true" || time.Now().After(deadline):
				c.emit(col, nil2(c.json))
				os.Exit(3)
			}
			time.Sleep(3 * time.Second)
		}
	case "remove":
		if !yes {
			fatal("collector remove %s deletes the collector VM: repeat with --yes to confirm", cn)
		}
		q := ""
		if c.colForce {
			q = "?force=1"
		} else if c.colWait {
			q = "?wait=1"
		}
		if _, err := c.call("DELETE", "/api/connections/"+url.PathEscape(cn)+"/collector"+q, nil); err != nil {
			fatal("%v%s", err, colHint(err, "removed"))
		}
		last := ""
		for {
			col := colOf()
			if p, _ := col["pending"].(map[string]interface{}); p != nil {
				if s := "waits: " + localTimes(str(p, "why")); s != last && !c.json {
					fmt.Println(s)
					last = s
				}
				time.Sleep(5 * time.Second)
				continue
			}
			if col == nil {
				c.emit(map[string]string{"ok": "removed"}, func() {
					fmt.Println("collector removed: its VM and its ISO file on the datastore are deleted (a file that could not be deleted is named in hcimig ctl bundle)")
				})
				return
			}
			if str(col, "state") == "failed" {
				c.emit(col, func() { fmt.Println(show(col)) })
				os.Exit(4)
			}
			if time.Now().After(deadline) {
				c.emit(col, func() { fmt.Println("timed out: " + show(col)) })
				os.Exit(3)
			}
			time.Sleep(2 * time.Second)
		}
	case "update":
		if _, err := c.call("POST", "/api/connections/"+url.PathEscape(cn)+"/collector/update", map[string]bool{"force": c.colForce, "wait": c.colWait}); err != nil {
			fatal("%v%s", err, colHint(err, "updated"))
		}
		last := ""
		for {
			col := colOf()
			if p, _ := col["pending"].(map[string]interface{}); p != nil {
				if s := "waits: " + localTimes(str(p, "why")); s != last && !c.json {
					fmt.Println(s)
					last = s
				}
				time.Sleep(5 * time.Second)
				continue
			}
			if s := show(col); s != last && !c.json {
				fmt.Println(s)
				last = s
			}
			if col == nil {
				fatal("the collector is not in the list any more: somebody removed it meanwhile")
			}
			u, _ := col["update"].(map[string]interface{})
			switch {
			case u == nil:
				c.emit(col, func() { fmt.Printf("collector %s updated: hcimig %s\n", str(col, "name"), str(col, "version")) })
				return
			case str(u, "state") == "failed":
				c.emit(col, nil2(c.json))
				os.Exit(4)
			case str(u, "late") == "true" || time.Now().After(deadline):
				c.emit(col, nil2(c.json))
				os.Exit(3)
			}
			time.Sleep(3 * time.Second)
		}
	default:
		fatal("collector: status, deploy, remove or update")
	}
}

// nil2 prints nothing more in human mode (the progress lines said it all).
func nil2(asJSON bool) func() {
	if asJSON {
		return nil
	}
	return func() {}
}

// check runs the compatibility check of a connection or an HCI destination
// and prints its checklist. A destination's boot image is put on its
// datastore in the background: wait for it (up to timeout seconds).
func (c *ctl) check(ref string, deep bool, vm string, timeout int, leftOver bool) {
	st := c.shell()
	base := ""
	name := ""
	for _, x := range list(st, "connections") {
		if str(x, "name") == ref {
			base, name = "/api/connections/", ref
		}
	}
	for _, x := range list(st, "destinations") {
		// An HCI and its sign-in have the same name as a rule: the check of the destination
		// is the one with its settings, and signs in as well.
		if d := str(x, "driver"); str(x, "name") == ref && (base == "" || !leftOver && (d == "hci" || d == "scp")) {
			base, name = "/api/destinations/", ref
		}
	}
	if base == "" {
		var names []string
		for _, k := range []string{"connections", "destinations"} {
			for _, x := range list(st, k) {
				names = append(names, str(x, "name"))
			}
		}
		fatal("check: there is no connection or destination %q (there are: %s)", ref, firstNames(names))
	}
	long := *c
	hc := *c.hc
	hc.Timeout = 40 * time.Minute // a deep check creates and removes things
	long.hc = &hc
	if !c.json && deep {
		fmt.Println("deep check: hcimig makes a small test VM there, or a snapshot of --vm, and removes it again ...")
	}
	body := map[string]interface{}{"deep": deep, "vm": vm}
	if leftOver {
		if base != "/api/connections/" {
			fatal("check: --remove-left-over is for a Hyper-V host's connection, not a destination")
		}
		body["remove_left_over"] = true
	}
	out, err := long.call("POST", base+url.PathEscape(name)+"/check", body)
	if err != nil {
		fatal("%v", err)
	}
	rep, _ := out["report"].(map[string]interface{})
	// A host agent answers on its own time: until its answer comes, the
	// manager hands back the last report it had. Only one made after this
	// request is printed as the answer (asked: the manager's time of the
	// request; a manager that does not say it is waited for as before).
	asked, _ := time.Parse(time.RFC3339Nano, str(out, "asked"))
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	if timeout > 900 {
		deadline = time.Now().Add(15 * time.Minute)
	}
	for (running(rep) || staleReport(rep, asked)) && time.Now().Before(deadline) {
		time.Sleep(checkPoll)
		g, err := c.call("GET", base+url.PathEscape(name)+"/check", nil)
		if err != nil {
			fatal("%v", err)
		}
		if r, ok := g["report"].(map[string]interface{}); ok {
			rep = r
		}
	}
	c.emit(rep, func() {
		if l := reportTimeLine(rep, asked); l != "" {
			fmt.Println(l)
		}
		printReport(rep)
	})
	if str(rep, "verdict") == "blocked" {
		os.Exit(4)
	}
}

// checkPoll: how often a check that is not answered yet is asked again.
var checkPoll = 2 * time.Second

// staleReport: the report is from before the request asked (the manager's
// time); false when the manager did not say when it asked. A report that
// somebody else made (a Hyper-V host's own check) carries "got", the
// manager's time of taking it in: that is compared, because the report's
// own time is the host's clock, and a host a second behind the manager
// made every answer look older than its request (the lab, 2026-12-11: ctl
// check waited its whole 15 minutes with the answer there).
func staleReport(rep map[string]interface{}, asked time.Time) bool {
	if asked.IsZero() {
		return false
	}
	if g, err := time.Parse(time.RFC3339Nano, str(rep, "got")); err == nil {
		return g.Before(asked)
	}
	w, err := time.Parse(time.RFC3339Nano, str(rep, "when"))
	return err != nil || w.Before(asked)
}

// reportTimeLine: when the printed report was made, and, for one made
// before the request, that no new one came in time.
func reportTimeLine(rep map[string]interface{}, asked time.Time) string {
	w, err := time.Parse(time.RFC3339Nano, str(rep, "when"))
	if err != nil {
		return ""
	}
	at := w.Local().Format("2006-01-02 15:04:05")
	if staleReport(rep, asked) {
		ref := w // the manager's time of taking it in, where it says one
		if g, err := time.Parse(time.RFC3339Nano, str(rep, "got")); err == nil {
			ref = g
		}
		return fmt.Sprintf("no new report came within the wait: this is the last one, made %s (%s before this request)", at, asked.Sub(ref).Round(time.Second))
	}
	return "report made " + at
}

func running(rep map[string]interface{}) bool {
	cs, _ := rep["checks"].([]interface{})
	for _, x := range cs {
		if m, ok := x.(map[string]interface{}); ok && str(m, "status") == "running" {
			return true
		}
	}
	return false
}

// printReport prints a check report as a table, worst first.
func printReport(rep map[string]interface{}) {
	cs, _ := rep["checks"].([]interface{})
	ok, ran := 0, 0
	for _, x := range cs {
		m := x.(map[string]interface{})
		if str(m, "status") != "skip" {
			ran++
		}
		if str(m, "status") == "ok" {
			ok++
		}
	}
	verdict := map[string]string{"ok": "READY", "limited": "LIMITED", "blocked": "BLOCKED"}[str(rep, "verdict")]
	fmt.Printf("%s  %s - %d of %d checks passed", str(rep, "target"), verdict, ok, ran)
	if about := str(rep, "about"); about != "" {
		fmt.Printf("  (%s)", about)
	}
	fmt.Println()
	if str(rep, "version") != "" && str(rep, "tested") != "true" {
		fmt.Println("  hcimig was not tested with this version")
	}
	fmt.Printf("%-8s %-45s %s\n", "RESULT", "CHECK", "DETAIL")
	for _, x := range cs {
		m := x.(map[string]interface{})
		fmt.Printf("%-8s %-45s %s\n", strings.ToUpper(str(m, "status")), str(m, "title"), localTimes(str(m, "detail")))
		if s := str(m, "status"); s == "fail" || s == "warn" {
			if b := str(m, "blocks"); b != "" {
				fmt.Printf("%-8s %-45s blocks: %s\n", "", "", localTimes(b))
			}
			if f := str(m, "fix"); f != "" {
				fmt.Printf("%-8s %-45s to do:  %s\n", "", "", localTimes(f))
			}
		}
	}
	if l := str(rep, "leftover"); l != "" {
		fmt.Printf("the deep check could not remove %s: delete it yourself\n", l)
	}
}

// nodeTable is the list "ctl sources" and "ctl vms" print: by name, of one
// name the one that reports first and then the newest. A machine installed
// again under a new identity leaves its earlier entries listed, offline,
// with the jobs they belonged to: they are told apart by when they were
// last seen and marked, so that nobody picks one of them (the lab,
// 2026-12-05: four entries of one name, nothing to tell them apart).
func nodeTable(ns []map[string]interface{}, kind string, now time.Time) []string {
	var rows []map[string]interface{}
	for _, n := range ns {
		if str(n, "kind") == kind {
			rows = append(rows, n)
		}
	}
	on := func(n map[string]interface{}) bool { v, _ := n["online"].(bool); return v }
	seen := func(n map[string]interface{}) time.Time {
		t, _ := time.Parse(time.RFC3339Nano, str(n, "last_seen"))
		return t
	}
	sort.SliceStable(rows, func(a, b int) bool {
		x, y := rows[a], rows[b]
		if nx, ny := strings.ToLower(str(x, "name")), strings.ToLower(str(y, "name")); nx != ny {
			return nx < ny
		}
		if on(x) != on(y) {
			return on(x)
		}
		return seen(x).After(seen(y))
	})
	out := []string{fmt.Sprintf("%-24s %-8s %-16s %-10s %-10s %s", strings.ToUpper(kind), "ONLINE", "ADDRESS", "ID", "LAST SEEN", "")}
	for i, n := range rows {
		last, note := "now", ""
		if !on(n) {
			last = "never"
			if t := seen(n); !t.IsZero() {
				last = agoShort(now.Sub(t))
			}
			if i > 0 && strings.EqualFold(str(rows[i-1], "name"), str(n, "name")) {
				note = "earlier entry of this name"
			}
		}
		out = append(out, strings.TrimRight(fmt.Sprintf("%-24s %-8s %-16s %-10s %-10s %s", str(n, "name"), str(n, "online"), str(n, "remote"), str(n, "id"), last, note), " "))
	}
	return out
}

// agoShort: "40 s ago", "12 min ago", "7 h ago", "3 d ago".
func agoShort(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%d h ago", int(d.Hours()))
	}
	return fmt.Sprintf("%d d ago", int(d.Hours()/24))
}

// cutoverNotes is what "ctl cutover" says about the source before it asks
// for the cutover, as the console's dialog does. kind: "runs" (a machine
// running its own system), "image" (a machine started from the hcimig
// image, its own system off) or "file" (a disk image file). addrCheck: the
// job's address_check ("" or "hold": the default).
func cutoverNotes(name, after string, start, keepMAC bool, kind, addrCheck string) []string {
	if !start {
		return nil
	}
	var out []string
	keep := after == "" || after == "keep"
	switch {
	case keep && kind == "runs":
		// What the look before the start does follows the machine's
		// address_check: with "warn" the new VM is started all the same
		// (lab r139, ops 9: the note said it would not be).
		look := "If the source's address answers on the new VM's network and the new VM would use it too, the new VM is not started and the cutover waits for you (hcimig ctl start-held " + name + " look, once the source is off that network)."
		switch addrCheck {
		case "warn":
			look = "If the source's address answers on the new VM's network, that is recorded as a warning and the new VM is started all the same (this machine's address check is set to warn)."
		case "off":
			look = "The new VM does not look for the source's address before it starts (this machine's address check is off)."
		}
		out = append(out, "note: nothing is done to the source of "+name+" at the cutover (a source that runs keeps running), and the new VM is started: two machines then have one name and, where the new VM keeps it, one address. "+look+" To have hcimig take the source off, say so first: hcimig ctl source-after "+name+" disconnect|shutdown")
	case keep && kind == "image":
		// Its own system is off now, so nothing clashes at the cutover;
		// it does when somebody starts the machine from its own disk
		// later (asked on the lab, 2026-12-05: the command said nothing).
		out = append(out, "note: nothing is done to the source of "+name+": it stays started from the boot image, its own system off. Do not start it from its own disk while the new VM is in use: the two are the same machine. To have hcimig shut it down at the cutover, say so first: hcimig ctl source-after "+name+" shutdown")
	}
	// The same MAC addresses on two machines that are both on the
	// network: also a machine started from the hcimig image, whose
	// card stays up whatever its own system does.
	if keepMAC && kind != "file" && (keep || (after == "disconnect" && kind == "image")) {
		out = append(out, "note: the new VM of "+name+" gets the source's MAC addresses and is started while the source's cards are still on the network: two machines with one MAC address disturb each other, and a DHCP server gives both the same address. Unplug the source at the cutover, or have hcimig shut it down: hcimig ctl source-after "+name+" shutdown")
	}
	return out
}

// worksOnNote: this command runs on the source itself, as the manager sees it by the address
// (works_on of GET /api/me): its connection ends with that machine's.
func worksOnNote(me, j map[string]interface{}) []string {
	on := obj(me, "works_on")
	if on == nil || str(on, "job") != str(j, "id") || str(on, "after") == "keep" {
		return nil
	}
	return []string{"note: you work on " + str(j, "name") + ", the machine that is about to be moved. Your connection ends during the cutover, which goes on by itself. To watch it, use another computer"}
}

// aheadNotes is what a person had better put right on the source of a job before
// its cutover, by the record of its machine that comes with the job.
func aheadNotes(j map[string]interface{}) []string {
	if st := str(j, "state"); st == "cutover" || st == "done" {
		return nil
	}
	var src map[string]interface{}
	for _, n := range list(j, "nodes") {
		if str(n, "id") == str(j, "source_node") {
			src = obj(n, "machine")
		}
	}
	name := str(j, "name")
	var out []string
	if t := str(src, "restart_wait_since"); t != "" {
		out = append(out, "note: Windows on "+name+" has been waiting for a restart since "+localTimes(t)+", to finish updates or a changed feature. Restart it before the cutover: otherwise this is done during the cutover, which can then take an hour or more longer")
	}
	if what := str(src, "shutdown_needs"); what != "" && (str(j, "source_after") == "shutdown" || j["shutdown_source"] == true) {
		does := what + " does not run in it. Its power is cut at the cutover instead. Start " + what
		if str(src, "platform") == "hyperv" {
			does = "its " + what + " does not answer. Switch that on"
		}
		out = append(out, "note: the system of "+name+" cannot be asked to shut down, because "+does+", or shut the VM down from inside before the cutover")
	}
	if str(j, "source_after") == "shutdown" || j["shutdown_source"] == true {
		if at, over := licenceEnd(j); over {
			out = append(out, "note: the VMware licence of the host of "+name+" ended on "+localTimes(at)+". A source that is shut down may not start again: there may be no way back")
		} else if at != "" {
			out = append(out, "note: the VMware licence of the host of "+name+" ends on "+localTimes(at)+". After that a source that is off cannot be started, so you can go back only until then")
		}
	}
	if o := obj(j, "other_start"); str(o, "vm") != "" {
		out = append(out, "note: "+name+": "+(&manager.OtherStart{VM: str(o, "vm"), Needs: str(o, "needs"), Physical: o["physical"] == true}).Text())
	}
	if what := str(j, "see_to"); what != "" {
		out = append(out, "note: programs and data come along to the new VM of "+name+", these do not: "+what+". What to do about each is in its log, in the lines that begin with preflight (hcimig ctl job "+name+")")
	}
	if n := obj(j, "same_name"); n != nil {
		out = append(out, "note: "+name+": "+manager.SameNameText(str(n, "name"), strs(n, "with"), str(n, "network")))
	}
	if v := obj(j, "versions"); v != nil {
		out = append(out, fmt.Sprintf("note: earlier versions of files on %s (\"Previous Versions\": %d, back to %s) stay on the old machine. Keep it for as long as somebody may need one", name, num(v, "states"), localTimes(str(v, "since"))))
	}
	return append(append(out, keepMACNote(j)...), hardwareIDNote(j)...)
}

// twiceNote: the source stays on beside its new VM, and what it starts by itself runs on both.
func twiceNote(j, check map[string]interface{}) string {
	s, after := obj(check, "scheduled"), str(j, "source_after")
	if s == nil || after != "" && after != "keep" || j["shutdown_source"] == true || j["start_destination"] != true {
		return ""
	}
	return fmt.Sprintf("note: the scheduled jobs of %s then run on both (%s): switch them off on one of the two", str(j, "name"), someOf(strs(s, "names"), num(s, "n")))
}

// checkNotes is what the manager's check before a cutover says of what runs on the source
// (its roles, the services that its new VM starts, the jobs that are due now), as the Cut over
// dialog shows it.
func checkNotes(name string, check map[string]interface{}) (out []string) {
	for _, n := range dueNotes(check, "now", "wait until it is through") {
		out = append(out, "note: "+name+": "+n)
	}
	for _, r := range list(check, "roles") {
		if note := str(r, "note"); note != "" {
			out = append(out, "note: "+name+": "+localTimes(note))
		}
	}
	if h := obj(check, "start_by_hand"); len(strs(h, "services")) > 0 {
		does := "also starts"
		if h["off"] == true {
			does = "does not start"
		}
		out = append(out, fmt.Sprintf("note: %s: the new VM %s these services, which run on the source and are set to start by hand: %s (change: hcimig ctl act settings --ids %s --arg '{\"start_by_hand\":%v}' --yes)",
			name, does, strings.Join(strs(h, "services"), ", "), str(check, "job"), h["off"] == true))
	}
	var added []string
	for _, d := range list(check, "disks_added") {
		added = append(added, str(d, "name")+" ("+transfer.Human(num(d, "bytes"))+")")
	}
	if len(added) > 0 {
		out = append(out, "note: "+name+": not copied: "+strings.Join(added, ", ")+", added to the source after this machine was set up. To have it copied, remove this migration and set the machine up again with this disk; or copy its files before the old machine is deleted")
	}
	return out
}

// licenceEnd: when the licence of the source's platform ends, by the job's licence_ends (""
// where no end is near), and whether that day is over.
func licenceEnd(j map[string]interface{}) (at string, over bool) {
	at = str(obj(j, "licence_ends"), "at")
	t, err := time.Parse(time.RFC3339, at)
	return at, err == nil && !t.After(time.Now())
}

// hardwareIDNote: a licence on the source of a job is bound to its hardware id, which the
// new VM is not to get, by its keep_uuid_for; or it gets that id, and the source has to be
// off then.
func hardwareIDNote(j map[string]interface{}) []string {
	name := str(j, "name")
	if k := obj(j, "keep_uuid_for"); k != nil && k["on"] != true {
		how := "To give it this one: hcimig ctl act settings --ids " + str(j, "id") + " --arg '{\"keep_uuid\":true}' --yes"
		switch str(k, "by") {
		case "late":
			how = "SCP gives a hardware id only to a VM that it is making: to have this one, remove the migration together with its new VM and set it up again with --keep-uuid. Else ask the maker for a licence file for the new VM"
		case "platform":
			how = "Ask the maker for a licence file for the new VM before the cutover"
		}
		return []string{"note: the licence of the " + str(k, "what") + " server on " + name + " is bound to its hardware id (BIOS UUID), and the new VM gets one of its own. " + how}
	}
	u := obj(j, "gets_uuid")
	switch {
	case u == nil:
		return nil
	case u["needs_off"] != true:
		return []string{"note: the new VM of " + name + " gets the hardware id of its source (" + str(u, "shown") + "). Leave the source off afterwards: two running machines must not have the same one"}
	}
	return []string{"note: the new VM of " + name + " gets its hardware id (" + str(u, "shown") + "), and two running machines must not have the same one. Have " + name + " shut down at the cutover: hcimig ctl act source-after --ids " + str(j, "id") + " --arg shutdown --yes"}
}

// keepMACNote: the new VM of a job needs the MAC addresses of its source and is not to
// get them, by its keep_mac_for.
func keepMACNote(j map[string]interface{}) []string {
	k, name := obj(j, "keep_mac_for"), str(j, "name")
	if k == nil || k["on"] == true {
		return nil
	}
	why := "hcimig does not adapt the system of " + name + ". A router or a firewall often knows its ports by the MAC address, and"
	gets, give := "the new VM gets an address of its own", "the same ones"
	switch what := str(k, "what"); {
	case str(k, "why") == "dhcp":
		why, give = name+" has its address "+what+" from DHCP.", "the same MAC addresses"
		gets = "With another MAC address the new VM may get another one, and what reaches " + name + " by " + what + " then does not find it"
	case str(k, "why") == "licence":
		why, give = "the licence of the "+what+" server on "+name+" is bound to the MAC address of its network card "+str(k, "card")+" ("+str(k, "mac")+"), and", "this one"
	case what != "":
		why, give = "the settings of the system of "+name+" ("+what+") name the MAC address of its network card "+str(k, "card")+" ("+str(k, "mac")+"), and", "this one"
	}
	how := "hcimig ctl act settings --ids " + str(j, "id") + " --arg '{\"keep_mac\":true}' --yes"
	if str(k, "by") == "platform" {
		how = "set it on the platform, with the new VM switched off and the source off the network"
	}
	return []string{"note: " + why + " " + gets + ". To give it " + give + ": " + how}
}

// sourceAfterFlag is what "ctl create" asks for the source at cutover:
// --source-after, or one of the two older flags. Nothing given is "keep":
// the source is a production machine and is left alone unless a person
// says otherwise.
func sourceAfterFlag(after string, keep, shutdown bool) (string, error) {
	switch after {
	case "keep", "disconnect", "shutdown":
		if (keep && after != "keep") || (shutdown && after != "shutdown") {
			return "", fmt.Errorf("--source-after %s contradicts --keep-source-running or --shutdown-source: give one", after)
		}
		return after, nil
	case "":
	default:
		return "", fmt.Errorf("--source-after: keep, disconnect or shutdown, not %q", after)
	}
	if keep && shutdown {
		return "", fmt.Errorf("--keep-source-running contradicts --shutdown-source: give one")
	}
	if shutdown {
		return "shutdown", nil
	}
	return "keep", nil
}

// readCSVColumnOpt is readCSVColumn, nil when the file has no such column.
func readCSVColumnOpt(file string, name string) []string {
	f, err := os.Open(file)
	if err != nil {
		return nil
	}
	defer f.Close()
	cr := csv.NewReader(f)
	cr.FieldsPerRecord = -1
	h, err := cr.Read()
	if err != nil {
		return nil
	}
	for _, c := range h {
		if strings.EqualFold(strings.TrimSpace(c), name) {
			return readCSVColumn(file, name)
		}
	}
	return nil
}

// refsByName looks VM names up in the connection's list.
func (c *ctl) refsByName(conn string, names []string) []string {
	res, err := c.call("GET", "/api/connections/"+url.PathEscape(conn)+"/vms", nil)
	if err != nil {
		fatal("%v", err)
	}
	by := map[string][]string{}
	for _, v := range list(res, "vms") {
		k := strings.ToLower(str(v, "name"))
		by[k] = append(by[k], str(v, "ref"))
	}
	var out []string
	for _, n := range names {
		switch r := by[strings.ToLower(n)]; len(r) {
		case 1:
			out = append(out, r[0])
		case 0:
			fatal("batch: no VM called %q on %s", n, conn)
		default:
			fatal("batch: %d VMs called %q on %s: give their refs (%s)", len(r), n, conn, strings.Join(r, ", "))
		}
	}
	return out
}

// localTimes: the times the manager wrote into a line (in its own zone,
// "21:07 UTC") in this computer's zone, as every other time ctl shows (the
// lab, release 141: "paused since 21:07 UTC" under a local job log).
func localTimes(s string) string { return manager.LocalTimes(s, time.Local, time.Now()) }

// localZone: this computer's time zone for the manager (X-Hcimig-TZ): its
// IANA name when it can be told (TZ, /etc/localtime), else its offset now.
func localZone() string {
	if tz := os.Getenv("TZ"); tz != "" && !strings.HasPrefix(tz, ":") {
		return tz
	}
	if p, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if i := strings.Index(p, "zoneinfo/"); i >= 0 {
			return p[i+len("zoneinfo/"):]
		}
	}
	return time.Now().Format("-07:00")
}

// createNotes: the lines of a new job's log worth saying after "created
// job": everything but the line that only repeats the creation, without the
// time stamp each line starts with.
var logStampRE = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d [+-]\d\d:\d\d `)

// vmOrdered is what an order to create the new VM did when that VM is not there yet: it comes by
// itself (the manager's answer to provision: creating, detail).
func vmOrdered(out map[string]interface{}) string {
	why := str(out, "detail")
	if why == "" {
		return "the new VM is being created"
	}
	return "the new VM is ordered and not there yet: " + localTimes(why)
}

// disksOfVM: what is known of a booted VM that is to be a machine's new VM.
func disksOfVM(vm map[string]interface{}) string {
	mb, _ := vm["disk_mb"].([]interface{})
	data, _ := vm["disk_data"].([]interface{})
	var sizes []string
	for _, v := range mb {
		n, _ := v.(float64)
		sizes = append(sizes, gib(n*(1<<20)))
	}
	said := "they are empty"
	if len(data) == 0 || len(data) != len(mb) {
		said = "its boot image is an older one and cannot tell whether they are empty: take it only if you are sure"
	}
	for _, d := range data {
		if d == true {
			said = "they already hold data: take it only if you are sure that it is the new, empty VM"
		}
	}
	return fmt.Sprintf("%s (%s), disks: %s; %s", str(vm, "name"), orDash(cell(vm, "ips"), ""), orDash(strings.Join(sizes, ", "), ""), said)
}

func createNotes(log interface{}) []string {
	lines, _ := log.([]interface{})
	var out []string
	for _, v := range lines {
		l, _ := v.(string)
		l = logStampRE.ReplaceAllString(l, "")
		if l == "" || strings.HasPrefix(l, "job created for source") || l == "preflight: no problems found" ||
			strings.HasPrefix(l, "writes on this source are not paused for the final copy: ") { // (asked for by default, not by the person)
			continue
		}
		out = append(out, localTimes(l))
	}
	return out
}

// setFlags reads --set KEY=VALUE (given once with commas, or several
// times) into a job's params; nil when none was given. Which keys a job
// may have, and their values, is the manager's to say.
func setFlags(sets []string) (map[string]string, error) {
	if len(sets) == 0 {
		return nil, nil
	}
	p := map[string]string{}
	for _, kv := range sets {
		i := strings.IndexByte(kv, '=')
		if i <= 0 {
			return nil, fmt.Errorf("--set takes KEY=VALUE (for example --set guest_tools=off), not %q", kv)
		}
		k := strings.TrimSpace(kv[:i])
		if _, twice := p[k]; twice {
			return nil, fmt.Errorf("--set names %q twice", k)
		}
		p[k] = strings.TrimSpace(kv[i+1:])
	}
	return p, nil
}

// pathEscape is url.PathEscape where a variable hides the package's name.
func pathEscape(s string) string { return url.PathEscape(s) }
