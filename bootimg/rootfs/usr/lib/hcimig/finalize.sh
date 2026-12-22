#!/bin/bash
# hcimig finalize: adapt a freshly copied guest to its new (KVM / Sangfor HCI)
# hardware. Runs inside the boot image after the last block of the final pass
# is on disk. Usage: finalize.sh <job.json>
#
# It uses the guest's own tools (dracut, update-initramfs, mkinitrd ...) in a
# chroot, and only inbox Windows drivers, so it does not depend on a list of
# supported OS versions. Every step is independent: a step that cannot be
# applied prints a WARN line and the others still run.
#
# Progress is also printed as machine-readable lines, one per event, which
# the receiver turns into finalize.<step> events of the migration trail:
#   ##hcimig step=<name> status=start|ok|fail|skip|warn|fact [key=<k>] [msg=<text>]
# They only report; nothing the script does to the guest depends on them.
#
# Options (job.options, all optional):
#   fix_linux=0|1  fix_windows=0|1  fix_uefi=0|1  fix_names=0|1   (default 1)
#   keep_mac=1     destination NICs keep the source MAC addresses
#   agent_cleanup=1 agent_os=linux|windows agent_system_drive=C:
#   agent_paths=<kind TAB path, one per line>   remove the copy of the source
#                  agent from the guest (see "agent-cleanup" below)
#   nics=<json>    [{"name":"ens192","old_mac":"..","mac":".."}] new MAC per source NIC
#   adapt=0        leave the copied system as it is (see "asis" below): for a
#                  destination that is a physical machine, or a machine the
#                  system may be migrated back to
#   guest_tools=0  do not install the platform's guest tools at the first start
#   restore_ip=0   do not give a Windows its fixed IP settings back (see winnet)
#   card_addrs=<json>  [{"ip":"..","cidr":"..","gw":"..","dhcp":true}] per new card, in
#                  order ({} where nothing is known): the address the new VM's
#                  network has for it (a subnet of an SCP tenant; see cardaddrs)
#   remove_old_tools=0  do not take the old platform's guest tools (VMware Tools,
#                  open-vm-tools ...) out of the copied system (see oldtools)
#   tools_report_token, tools_report_job, tools_report_url (base URLs,
#   space-separated), tools_report_pin (curl --pinnedpubkey hashes),
#   tools_report_fp (certificate SHA-256 fingerprints, space-separated),
#   tools_report_limit (seconds a report may take, default 15),
#   tools_report_retry (seconds to wait before each further try of a report
#   that reached nobody, space-separated, default "10 30")
#                  the guest tools install reports to the manager (see guesttools)
set -u
JOB=${1:?usage: finalize.sh job.json}
export LC_ALL=C PATH=/usr/sbin:/usr/bin:/sbin:/bin
WARNINGS=0
R=/mnt/hcimig-root
P=/mnt/hcimig-probe
mkdir -p "$R" "$P"

CUR=detect   # step the WARN lines belong to
log()  { echo "[finalize] $*"; }
warn() { echo "[finalize] WARN: $*"; WARNINGS=$((WARNINGS+1)); echo "##hcimig step=$CUR status=warn msg=$*"; }
mark() { # step status [message]
  local s=$1 st=$2; shift 2
  [ "$st" = start ] && CUR=$s
  if [ $# -gt 0 ]; then echo "##hcimig step=$s status=$st msg=$*"; else echo "##hcimig step=$s status=$st"; fi
}
fact() { # step key value
  local s=$1 k=$2; shift 2
  echo "##hcimig step=$s status=fact key=$k msg=$*"
}
opt()  { local v; v=$(jq -r --arg k "$1" '.options[$k] // empty' "$JOB"); echo "${v:-$2}"; }

# Edit a file without replacing its inode, so ownership, mode and SELinux
# label of the guest file survive.
edit_inplace() { # file sed-args...
  local f=$1 t; shift; t=$(mktemp)
  if sed "$@" "$f" > "$t" && ! cmp -s "$t" "$f"; then cat "$t" > "$f"; fi
  rm -f "$t"
}
# Give a file we created the SELinux label of a neighbour.
label_like() { # new reference
  local v; v=$(getfattr -h -n security.selinux --only-values "$2" 2>/dev/null | tr -d '\0') || return 0
  [ -n "$v" ] && setfattr -h -n security.selinux -v "$v" "$1" 2>/dev/null
  return 0
}
part_of() { # disk-device partition-number -> partition device
  case "$1" in *[0-9]) echo "${1}p$2" ;; *) echo "$1$2" ;; esac
}

NDISK=$(jq '.targets | length' "$JOB")
# The firmware: what the job set for this machine (a disk image file cannot
# say how its machine started; the job may), else what the source reported.
FIRMWARE=$(opt firmware "$(jq -r '.machine.firmware // ""' "$JOB")")
log "source: $(jq -r '.machine.hostname + " / " + .machine.os' "$JOB") / $FIRMWARE$([ -n "$(opt firmware "")" ] && echo " (the firmware as set for this job)"), $NDISK disk(s)"
fact detect source "$(jq -r '.machine.hostname + " / " + .machine.os' "$JOB") / $FIRMWARE"
fact detect disks "$NDISK"

# --------------------------------------------------------------------------
# 0. Partition tables
mark partitions start
udevadm settle -t 20 2>/dev/null
for i in $(seq 0 $((NDISK-1))); do
  dev=$(jq -r ".targets[$i].device" "$JOB")
  ssize=$(jq -r ".machine.disks[$i].size" "$JOB"); tsize=$(jq -r ".targets[$i].size" "$JOB")
  table=$(jq -r ".machine.disks[$i].table // \"\"" "$JOB")
  fact partitions "disk$i" "$dev: table ${table:-none}, source $ssize bytes, destination $tsize bytes"
  if [ "$table" = gpt ] && [ "$tsize" -gt "$ssize" ]; then
    # The destination disk is larger: move the backup GPT to the real end.
    sgdisk -e "$dev" >/dev/null 2>&1 && log "$dev: moved backup GPT header to the end of the disk" && fact partitions gpt_backup_moved "$dev"
  fi
  blockdev --flushbufs "$dev" 2>/dev/null
  partprobe "$dev" 2>/dev/null || blockdev --rereadpt "$dev" 2>/dev/null || partx -u "$dev" 2>/dev/null
done
udevadm trigger --subsystem-match=block --action=change 2>/dev/null
udevadm settle -t 30 2>/dev/null

# BEGIN asis --------------------------------------------------------------------
# adapt=0: the copied system is left as it is. Everything this script adds
# is for the virtual hardware of the platform (VirtIO drivers, a ramdisk
# that finds a VirtIO disk, names and network settings for the new cards,
# the platform's tools, a boot entry): on a physical machine, and on a
# machine the system may go back to, that is wrong or not wanted. Nothing
# of it is done then. What is still done:
#   - the partition tables are re-read, and a GPT's backup header is moved
#     to the end of a larger disk (above): that belongs to the disk;
#   - the copy of hcimig's own agent is removed, when the source had one
#     and the migration does not keep it: left in, it would start on the
#     destination and report as the source.
# Without an agent to remove no file system is opened at all, no RAID set
# put together and no volume group activated.
ADAPT=$(opt adapt 1)
AS_IS_LEFT=0
as_is_whole() { [ "$ADAPT" != 1 ] && [ "$(opt agent_cleanup 0)" != 1 ]; }
# as_is_skip linux|windows: in the walk, this system is not opened.
as_is_skip() {
  [ "$ADAPT" != 1 ] || return 1
  [ "$(opt agent_cleanup 0)" = 1 ] && [ "$(opt agent_os "")" = "$1" ] && [ "${AGENT_CLEANUP_DONE:-0}" != 1 ] && return 1
  return 0
}
as_is_finish() {
  local n
  log "the copied system is left as it is (adapt=0): no driver added, no ramdisk rebuilt, no device or network name changed, no network setting or platform tool placed, no boot entry written"
  n=$(jq '[.machine.disks[]? | select((.plain.kind // "") != "")] | length' "$JOB" 2>/dev/null)
  [ "${n:-0}" -gt 0 ] && warn "this migration turned $n software RAID set(s) into plain disks, and the system is left as it is: it still looks for its RAID sets and will not find what was on them. Set the migration up again with the sets copied as they are, or with the adaptation"
  log "RESULT adapted=as-is"
  fact cleanup warnings "$WARNINGS"
  log "RESULT warnings=$WARNINGS"
  if [ "$WARNINGS" -gt 0 ]; then
    log "finished with $WARNINGS warning(s): the copied system was left as it is - read the WARN lines above"
  else
    log "finished: the copied system was left as it is"
  fi
}
if as_is_whole; then
  mark partitions ok "partition tables re-read"
  mark detect skip "the copied system is left as it is (adapt=0): no file system on it was opened"
  mark uefi skip "left as it is (adapt=0)"
  mark agent-cleanup skip "not asked: the job keeps the agent, or nothing was installed on the source"
  as_is_finish
  exit 0
fi
# END asis ----------------------------------------------------------------------

mdadm --assemble --scan >/dev/null 2>&1
udevadm settle -t 20 2>/dev/null
# BEGIN mdsets ------------------------------------------------------------------
# Linux software RAID (md): one line per set in the record, with its members
# and whether it is whole. A set that came up with a member missing is said
# loudly: what is changed on it here reaches only the members that are here,
# and the guest then rebuilds the others, or starts from a stale one.
MD_SYS=${MD_SYS:-/sys}
md_report() {
  local m n lvl want deg st mem have
  for m in "$MD_SYS"/block/md*/md; do
    [ -d "$m" ] || continue
    n=${m%/md}; n=${n##*/}
    lvl=$(cat "$m/level" 2>/dev/null); want=$(cat "$m/raid_disks" 2>/dev/null)
    deg=$(cat "$m/degraded" 2>/dev/null); st=$(cat "$m/array_state" 2>/dev/null)
    mem=$(ls "$MD_SYS/block/$n/slaves" 2>/dev/null | tr '\n' ' '); mem=${mem% }
    have=0; [ -n "$mem" ] && have=$(echo "$mem" | wc -w | tr -d ' ')
    log "RAID set $n: ${lvl:-level not known}, $have of ${want:-?} members here (${mem:-none}), state ${st:-not known}"
    fact scan md_set "$n: ${lvl:-level not known}, $have of ${want:-?} members (${mem:-none}), ${st:-state not known}"
    case "$st" in
      inactive|'') warn "RAID set $n (${mem:-no members}) could not be started here: not enough of its members are on the disks of this migration. What lies on it is not adapted. Check that every disk of the source is in the migration." ;;
      *) case "$deg" in ''|0) ;; *) warn "RAID set $n (${lvl:-RAID}) was put together with $deg member(s) missing (here: ${mem:-none}). Changes made here reach only these members; the guest rebuilds the others at its first start, or cannot start from them. Check that every disk of the source is in the migration." ;; esac ;;
    esac
  done
}
md_report
# END mdsets --------------------------------------------------------------------
vgscan --mknodes >/dev/null 2>&1; vgchange -ay >/dev/null 2>&1
udevadm settle -t 20 2>/dev/null
# The disks were written raw, so do not trust cached udev data: probe.
fstype_of()   { blkid -p -o value -s TYPE "$1" 2>/dev/null; }
parttype_of() { blkid -p -o value -s PART_ENTRY_TYPE "$1" 2>/dev/null | tr A-Z a-z; }
# BEGIN ldm ---------------------------------------------------------------------
# Windows dynamic disks (the Logical Disk Manager). A volume that Windows
# mirrors over two disks lies on both, and the kernel here shows each half
# as a partition of its own: a change written into one half alone would
# leave a mirrored Windows system volume with two different halves, which
# Windows then reads from in turn. libldm (ldmtool) puts every volume of
# such disks together the way Windows does, a mirror as a mirror, so that
# what the adaptation writes reaches both halves. The adaptation then works
# on those volumes, and the partitions of these disks are left out of its
# walk (an EFI system partition excepted: it is no dynamic volume).
# Nothing here is done when the disks carry no dynamic volumes or the tool
# cannot put them together: everything is then as it was before.
LDM_DISKS=""; LDM_VOLS=""
ldm_up() {
  local names n dev d g v t created
  command -v ldmtool >/dev/null 2>&1 || return 0
  names=$(ldmtool create all 2>/dev/null | jq -r '.[]?' 2>/dev/null)
  if [ -n "$names" ]; then
    udevadm settle -t 20 2>/dev/null
    for n in $names; do
      dev=/dev/mapper/$n; [ -b "$dev" ] || continue
      LDM_VOLS="$LDM_VOLS $dev"
      for d in $(lsblk -srpno NAME,TYPE "$dev" 2>/dev/null | awk '$2=="disk"{print $1}'); do
        case " $LDM_DISKS " in *" $d "*) ;; *) LDM_DISKS="$LDM_DISKS $d" ;; esac
      done
    done
  fi
  # A mirrored volume that could not be put together is the one case that
  # must be said: it would be changed one half at a time.
  for g in $(ldmtool scan 2>/dev/null | jq -r '.[]?' 2>/dev/null); do
    for v in $(ldmtool show diskgroup "$g" 2>/dev/null | jq -r '.volumes[]?' 2>/dev/null); do
      t=$(ldmtool show volume "$g" "$v" 2>/dev/null | jq -r '.type // ""' 2>/dev/null)
      created=$(ldmtool show volume "$g" "$v" 2>/dev/null | jq -r '.device // ""' 2>/dev/null)
      fact scan ldm_volume "$v: ${t:-type not named}${created:+, put together as $created}"
      [ "$t" = mirrored ] && [ ! -b "$created" ] && warn "Windows dynamic disks: the mirrored volume $v could not be put together here. If it is the Windows system volume, the adaptation changes its two halves one at a time: after the first start check the volume in Disk Management, and if Windows reports errors on it, remove the mirror and add it again"
    done
  done
  [ -n "$LDM_VOLS" ] && log "Windows dynamic disks: volumes put together the way Windows does:$LDM_VOLS (on$LDM_DISKS); the adaptation works on these, a mirrored volume through its mirror"
  return 0
}
ldm_down() {
  [ -n "$LDM_VOLS" ] || return 0
  ldmtool remove all >/dev/null 2>&1
  LDM_VOLS=""
}
all_blockdevs() {
  local name type pk
  lsblk -rpno NAME,TYPE,PKNAME 2>/dev/null | while read -r name type pk; do
    case "$type" in rom|loop) continue ;; esac
    case "$name" in */fd[0-9]*|/dev/mapper/ldm_part_*) continue ;; esac
    if [ "$type" = part ] && [ -n "$pk" ]; then
      case " $LDM_DISKS " in *" $pk "*) [ "$(fstype_of "$name")" = vfat ] || continue ;; esac
    fi
    echo "$name"
  done | sort -u
}
# END ldm -----------------------------------------------------------------------
ldm_up
log "partitions found: $(all_blockdevs | tr '\n' ' ')"
mark partitions ok "partition tables re-read"
mark scan start
fact scan block_devices "$(all_blockdevs | tr '\n' ' ')"

# Map "source partition name" -> "destination device", e.g. sda2 -> /dev/sda2,
# cciss/c0d0p1 -> /dev/sda1, nvme0n1p3 -> /dev/sda3.
declare -A DEVMAP
for i in $(seq 0 $((NDISK-1))); do
  sname=$(jq -r ".machine.disks[$i].name" "$JOB"); tdev=$(jq -r ".targets[$i].device" "$JOB")
  case "$sname" in sd*|hd*|vd*|xvd*|nvme*|cciss/*|ida/*|mmcblk*) ;; *) continue ;; esac
  for n in $(seq 1 64); do
    tp=$(part_of "$tdev" "$n"); [ -b "$tp" ] || continue
    DEVMAP["/dev/$(basename "$(part_of "/dev/$sname" "$n")")"]=$tp
    case "$sname" in cciss/*|ida/*) DEVMAP["/dev/${sname}p$n"]=$tp ;; esac
  done
done

# BEGIN plainmd -----------------------------------------------------------------
# Software RAID that was turned into plain disks on the way (the source's
# reader read what an md RAID set held, /dev/mdN, as one disk and did not
# copy its members: .machine.disks[i].plain). On this VM there is no such
# set any more, so:
#   - the set's names (/dev/md0, /dev/md/data, their partitions) are mapped
#     to the disk that holds its content now: fstab, crypttab and the boot
#     loader's files then get UUID= in their place like every other name
#     of the old hardware (fix_device_names);
#   - the set's ARRAY line in the guest's mdadm.conf is commented out
#     (plain_md_conf), so that nothing waits for it or reports it missing;
#   - what is on each such disk is put in the record, and a name that
#     could not be replaced is said (plain_md_check).
# Nothing here runs for a migration without such disks.
PLAIN_MD_DEVS=""; PLAIN_MD_UUIDS=""; PLAIN_MD_N=0
declare -A PLAIN_MD_BYID   # set UUID (hex only) -> the disk that holds the set's content here
plain_isblk() { [ -b "$1" ] || { [ -n "${PLAIN_MD_TEST:-}" ] && [ -e "$1" ]; }; }
# plain_md_add NAME DISK: one more name under which the system may know a
# set that is the plain disk DISK here, with the names of its partitions.
# Under /dev/md/ the partitions of "data" are data1, data2 and those of
# "set0" are set0p1, set0p2 (mdadm's udev rule); /dev/mdN has mdNpM.
plain_md_add() {
  local nm=$1 tdev=$2 n tp
  printf '%s\n' "$nm" | grep -q '^/dev/[A-Za-z0-9_.:/+-]*$' || return 0
  [ -z "${DEVMAP[$nm]:-}" ] || return 0
  DEVMAP["$nm"]=$tdev; PLAIN_MD_DEVS="$PLAIN_MD_DEVS $nm"
  for n in $(seq 1 64); do
    tp=$(part_of "$tdev" "$n"); plain_isblk "$tp" || continue
    DEVMAP["${nm}p$n"]=$tp; DEVMAP["${nm}-part$n"]=$tp
    case "$nm" in /dev/md/*[!0-9]) DEVMAP["$nm$n"]=$tp ;; esac
  done
}
plain_md_map() {
  local i kind sdev tdev id n tp nm names setname jname what
  for i in $(seq 0 $((NDISK-1))); do
    kind=$(jq -r ".machine.disks[$i].plain.kind // \"\"" "$JOB" 2>/dev/null); [ "$kind" = md ] || continue
    sdev=$(jq -r ".machine.disks[$i].plain.dev // \"\"" "$JOB"); tdev=$(jq -r ".targets[$i].device" "$JOB")
    case "$sdev" in /dev/md*) ;; *) continue ;; esac
    id=$(jq -r ".machine.disks[$i].plain.id // \"\"" "$JOB" | tr 'A-F' 'a-f' | tr -cd '0-9a-f')
    names="$sdev $(jq -r "(.machine.disks[$i].plain.names // []) | .[]" "$JOB" 2>/dev/null | grep '^/dev/[A-Za-z0-9_.:/+-]*$' | tr '\n' ' ')"
    PLAIN_MD_N=$((PLAIN_MD_N+1))
    PLAIN_MD_DEVS="$PLAIN_MD_DEVS $names"; [ -n "$id" ] && { PLAIN_MD_UUIDS="$PLAIN_MD_UUIDS $id"; PLAIN_MD_BYID["$id"]=$tdev; }
    for nm in $names; do
      DEVMAP["$nm"]=$tdev
      for n in $(seq 1 64); do
        tp=$(part_of "$tdev" "$n"); plain_isblk "$tp" || continue
        DEVMAP["${nm}p$n"]=$tp; DEVMAP["${nm}-part$n"]=$tp
        case "$nm" in /dev/md/*[!0-9]) DEVMAP["$nm$n"]=$tp ;; esac
      done
    done
    # The set's own name (its superblock: by-id/md-name-HOST:NAME) is what
    # /dev/md/NAME is made from at each start. That link may be missing at
    # the moment the source was looked at (a set put together by hand under
    # a number has none) while fstab still uses it: seen on the lab.
    setname=""
    for nm in $names; do
      case "$nm" in /dev/disk/by-id/md-name-*) setname=${nm#/dev/disk/by-id/md-name-} ;; esac
    done
    if [ -n "$setname" ]; then
      plain_md_add "/dev/md/${setname##*:}" "$tdev"; plain_md_add "/dev/md/$setname" "$tdev"
    fi
    # Said by the name this migration has for the set; the number the
    # source's system gives it can differ after a restart there.
    jname=$(jq -r ".machine.disks[$i].name // \"\"" "$JOB"); what=${sdev#/dev/}
    [ -n "$jname" ] && [ "$jname" != "$what" ] && what="$jname (the source's system calls it ${sdev#/dev/} now)"
    log "RAID set $what${setname:+, \"${setname##*:}\",} of the source is the plain disk $tdev here ($(jq -r ".machine.disks[$i].plain.level // \"md\"" "$JOB"); its members were not copied)"
    fact scan plain_md "${jname:-${sdev#/dev/}} -> $tdev${id:+ (set UUID $id)}${setname:+ (name $setname)}"
  done
  return 0
}
# plain_md_names ROOT: the names the system's own mdadm.conf gives these
# sets ("ARRAY /dev/md/data ... UUID=... name=host:data"): a set is called
# that at every start of the source, whatever it was called at the moment
# the source was looked at. Each is followed to the plain disk like the
# names the source reported. Read before the lines are commented out.
plain_md_names() {
  local r=$1 f dev uuid name tdev nm
  [ "$PLAIN_MD_N" -gt 0 ] || return 0
  for f in "$r/etc/mdadm.conf" "$r/etc/mdadm/mdadm.conf"; do
    [ -f "$f" ] || continue
    while read -r dev uuid name; do
      tdev=${PLAIN_MD_BYID[$uuid]:-}; [ -n "$tdev" ] || continue
      for nm in "$dev" ${name:+"/dev/md/${name##*:}" "/dev/md/$name"}; do
        case "$nm" in /dev/*) ;; *) continue ;; esac
        [ -z "${DEVMAP[$nm]:-}" ] || continue
        plain_md_add "$nm" "$tdev"
        [ -n "${DEVMAP[$nm]:-}" ] && { log "${f#$r} calls a RAID set that is the plain disk $tdev here $nm: that name is followed to the disk too"; fact scan plain_md_name "$nm -> $tdev (from ${f#$r})"; }
      done
    done < <(awk '
      function flush(   i, w, nw, d, u, nm, x) {
        if (!isarray) return
        nw = split(joined, w, /[ \t]+/); d = "-"; u = ""; nm = ""
        for (i = 1; i <= nw; i++) {
          if (w[i] == "ARRAY" && i < nw && w[i+1] !~ /=/) d = w[i+1]
          if (tolower(w[i]) ~ /^uuid=/) { x = tolower(substr(w[i], 6)); gsub(/[^0-9a-f]/, "", x); u = x }
          if (tolower(w[i]) ~ /^name=/) nm = substr(w[i], 6)
        }
        if (u != "") print d, u, nm
      }
      /^[ \t]*#/ { next }
      /^[^ \t]/ || /^[ \t]*$/ { flush(); isarray = ($1 == "ARRAY"); joined = "" }
      { joined = joined " " $0 }
      END { flush() }' "$f")
  done
  return 0
}
# plain_md_conf ROOT: comment out the ARRAY lines of these sets (by name or
# by UUID; a line may go on over lines that begin with a blank).
plain_md_conf() {
  local r=$1 f t n
  [ "$PLAIN_MD_N" -gt 0 ] || return 0
  for f in "$r/etc/mdadm.conf" "$r/etc/mdadm/mdadm.conf"; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    t=$(mktemp)
    n=$(awk -v devs="$PLAIN_MD_DEVS" -v uuids="$PLAIN_MD_UUIDS" -v out="$t" '
      function flush(   i, k, hit, x, w, nw) {
        if (nbuf == 0) return
        hit = 0
        if (isarray) {
          nw = split(joined, w, /[ \t]+/)
          for (i = 1; i <= nw; i++) {
            if (w[i] in D) hit = 1
            if (tolower(w[i]) ~ /^uuid=/) { x = tolower(substr(w[i], 6)); gsub(/[^0-9a-f]/, "", x); if (x in U) hit = 1 }
          }
        }
        for (k = 1; k <= nbuf; k++) print (hit ? "# hcimig: this RAID set is a plain disk on this VM: " : "") buf[k] > out
        if (hit) changed++
        nbuf = 0
      }
      BEGIN { n = split(devs, d, " "); for (i = 1; i <= n; i++) D[d[i]] = 1; m = split(uuids, u, " "); for (i = 1; i <= m; i++) U[u[i]] = 1; changed = 0 }
      /^[^ \t]/ || /^[ \t]*$/ { flush(); isarray = ($1 == "ARRAY"); joined = "" }
      { buf[++nbuf] = $0; joined = joined " " $0 }
      END { flush(); print changed }' "$f")
    if [ "${n:-0}" -gt 0 ] && ! cmp -s "$t" "$f"; then
      cat "$t" > "$f"
      log "${f#$r}: $n ARRAY line(s) commented out: the RAID set(s) they name are plain disks on this VM"
      fact fstab change "${f#$r}: $n ARRAY line(s) of RAID sets that are plain disks here commented out"
    fi
    rm -f "$t"
  done
  return 0
}
# plain_md_monitor ROOT: with no RAID set left on this VM, the service that
# watches RAID sets has nothing to watch, and on systemd it then ends as
# "failed" at every start (seen on the lab, Rocky 9.6: mdmonitor.service,
# "Failed with result 'protocol'"), which every monitoring of failed units
# reports. Its start at boot is taken away (the link in a *.wants folder);
# the unit and the package stay. Only when no set at all is left: no ARRAY
# line in mdadm.conf, no set on this VM's disks (the image has put together
# what it found, see mdsets above), and none the source's inventory lists
# as copied as it is (disk_sets).
plain_md_monitor() {
  local r=$1 f l m n=0
  [ "$PLAIN_MD_N" -gt 0 ] || return 0
  for m in "${MD_SYS:-/sys}"/block/md*/md; do
    [ -d "$m" ] && return 0
  done
  for f in "$r/etc/mdadm.conf" "$r/etc/mdadm/mdadm.conf"; do
    [ -f "$f" ] && grep -q '^[[:space:]]*ARRAY[[:space:]]' "$f" && return 0
  done
  jq -e '[.machine.disk_sets[]? | select((.name // "") | test("md RAID"))] | length > 0' "$JOB" >/dev/null 2>&1 && return 0
  for l in "$r"/etc/systemd/system/*.wants/mdmonitor.service; do
    [ -L "$l" ] || continue
    rm -f "$l" && { n=$((n+1)); log "${l#$r} removed: no RAID set is left on this VM, and the service that watches RAID sets would end as failed at every start. To have it back: systemctl enable mdmonitor"; }
  done
  [ "$n" -gt 0 ] && fact fstab change "mdmonitor.service is no longer started at boot ($n link(s) removed): no RAID set is left on this VM"
  return 0
}

# plain_md_check ROOT: what each such disk holds, and names left behind.
plain_md_check() {
  local r=$1 i kind sdev tdev t tbl nm f
  [ "$PLAIN_MD_N" -gt 0 ] || return 0
  for i in $(seq 0 $((NDISK-1))); do
    kind=$(jq -r ".machine.disks[$i].plain.kind // \"\"" "$JOB" 2>/dev/null); [ "$kind" = md ] || continue
    sdev=$(jq -r ".machine.disks[$i].plain.dev // \"\"" "$JOB"); tdev=$(jq -r ".targets[$i].device" "$JOB")
    t=$(blkid -p -o value -s TYPE "$tdev" 2>/dev/null); tbl=$(blkid -p -o value -s PTTYPE "$tdev" 2>/dev/null)
    fact scan plain_md_holds "${sdev#/dev/} on $tdev: ${t:-${tbl:+a $tbl partition table}}${t:+ (UUID $(blkid -p -o value -s UUID "$tdev" 2>/dev/null))}"
    case "$t$tbl" in
      "") warn "the plain disk $tdev (the source's RAID set ${sdev#/dev/}) holds nothing this image recognises: no file system, no LVM volume, no partition table. That is right for a set a database used raw; if it held a file system, check it on the new VM before use" ;;
      *linux_raid_member*) warn "the plain disk $tdev (the source's RAID set ${sdev#/dev/}) holds a member of another RAID set: the system puts that set together from it at its start" ;;
    esac
    if [ "$t" = LVM2_member ] && [ -s "$r/etc/lvm/devices/system.devices" ]; then
      # LVM's own list of the devices it may use still names the set. A
      # list that carries the machine's identity (PRODUCT_UUID) is looked
      # up again by LVM itself when that identity changed, which it has on
      # a new VM: the volume group came up at the first start on the lab
      # (lvm2 2.03.28, Rocky 9.6, 2026-12-06) and LVM rewrote the entry.
      # Without that line, or with the refresh switched off, it does not.
      if grep -q '^PRODUCT_UUID=' "$r/etc/lvm/devices/system.devices" && ! grep -qE '^[[:space:]]*device_ids_refresh[[:space:]]*=[[:space:]]*0' "$r/etc/lvm/lvm.conf" 2>/dev/null; then
        log "LVM's list of devices (/etc/lvm/devices/system.devices) still names the source's RAID set ${sdev#/dev/}; its volume is on the plain disk $tdev now. LVM finds it there by itself at the first start and corrects the list (the list carries the machine's identity, which is new on this VM)"
        fact scan plain_md_lvm "${sdev#/dev/} on $tdev: system.devices is corrected by LVM itself at the first start"
      else
        warn "the LVM volume of the source's RAID set ${sdev#/dev/} is on the plain disk $tdev now, and this system keeps a list of the devices LVM may use (/etc/lvm/devices/system.devices) that names the old one and that LVM will not look up again by itself (the list has no PRODUCT_UUID line, or device_ids_refresh is 0 in lvm.conf). If the volume group does not come up at the first start, run: vgimportdevices -a"
      fi
    fi
    if [ "$t" = LVM2_member ]; then
      grep -qE '^[[:space:]]*(global_)?filter[[:space:]]*=' "$r/etc/lvm/lvm.conf" 2>/dev/null && warn "the LVM volume of the source's RAID set ${sdev#/dev/} is on the plain disk $tdev now, and /etc/lvm/lvm.conf has a filter: check that it lets LVM look at the new disk (a filter that names /dev/md devices only does not)"
    fi
  done
  for nm in $PLAIN_MD_DEVS; do
    for f in "$r/etc/fstab" "$r/etc/crypttab"; do
      [ -f "$f" ] || continue
      grep -v '^[[:space:]]*#' "$f" | grep -q "$nm\([^0-9a-zA-Z]\|\$\)" && warn "${f#$r} still names $nm, a RAID set that is a plain disk on this VM, and no UUID was found to write in its place: the system will not find it at its start. Put the new disk's name or UUID there (see the record for which disk it is)"
    done
  done
  return 0
}
plain_md_map
# END plainmd -------------------------------------------------------------------

# Names that contain the old hardware's identity: /dev/disk/by-id/<model and
# serial>-partN and /dev/disk/by-path/<controller position>-partN. The disk
# has a new serial and sits on a new controller here, so these names no
# longer exist. (Older SUSE releases write them into fstab and GRUB.)
#
# 1. What the source agent saw: it recorded each such name with the kernel
#    name it pointed to.
while IFS=$'\t' read -r alias kname; do
  [ -n "$alias" ] && [ -n "${DEVMAP[/dev/$kname]:-}" ] && DEVMAP["$alias"]=${DEVMAP[/dev/$kname]}
done < <(jq -r '(.machine.dev_aliases // {}) | to_entries[] | "\(.key)\t\(.value)"' "$JOB" 2>/dev/null)

# 2. Without an agent on the source (VMware, or an older agent) nothing was
#    recorded. Then the name itself still says which partition number it is,
#    and the destination disks say which disk has such a partition with the
#    filesystem fstab expects. A name is mapped only when exactly one disk
#    fits; otherwise it is left alone and reported.
TDISKS=$(for i in $(seq 0 $((NDISK-1))); do jq -r ".targets[$i].device" "$JOB"; done)
has_part() { [ -b "$(part_of "$1" "$2")" ]; }
declare -A ALIASDISK ALIASBAD
guess_aliases() { # files that may contain such names
  local files=$1 ref base n d ok cands want got f
  local refs; refs=$(for f in $files; do [ -f "$f" ] && grep -oh '/dev/disk/by-\(id\|path\)/[^][:space:]"'"'"',;)(]*-part[0-9]\+' "$f"; done 2>/dev/null | sort -u)
  [ -n "$refs" ] || return 0
  for ref in $refs; do
    [ -n "${DEVMAP[$ref]:-}" ] && continue
    base=${ref%-part*}
    if [ -z "${ALIASDISK[$base]:-}" ]; then
      cands=""
      for d in $TDISKS; do
        ok=1
        # Every partition this name is used with must exist on the disk, and
        # carry the filesystem fstab says it has.
        for n in $(printf '%s\n' "$refs" | grep -F -- "$base-part" | sed 's/.*-part//' | sort -un); do
          has_part "$d" "$n" || { ok=0; break; }
          want=$(awk -v s="$base-part$n" '$1==s{print $3; exit}' "$R/etc/fstab" 2>/dev/null)
          case "$want" in ""|auto|none) continue ;; esac
          got=$(fstype_of "$(part_of "$d" "$n")")
          [ "$got" = "$want" ] || { ok=0; break; }
        done
        [ "$ok" = 1 ] && cands="$cands $d"
      done
      set -- $cands
      if [ $# -eq 1 ]; then
        ALIASDISK[$base]=$1
        log "$base is the disk $1 here (the only disk whose partitions fit)"
        fact fstab alias_disk "$base -> $1"
      else
        if [ -z "${ALIASBAD[$base]:-}" ]; then
          ALIASBAD[$base]=1
          warn "cannot tell which disk $base was ($# disks fit): references to it are left unchanged; after the first boot replace them with UUID= in /etc/fstab and the boot loader"
        fi
        continue
      fi
    fi
    n=${ref##*-part}
    has_part "${ALIASDISK[$base]}" "$n" && DEVMAP["$ref"]=$(part_of "${ALIASDISK[$base]}" "$n")
  done
}

# Resolve an fstab spec to a device that exists here.
resolve_spec() {
  case "$1" in
    UUID=*)      blkid -U "${1#UUID=}" 2>/dev/null ;;
    LABEL=*)     blkid -L "${1#LABEL=}" 2>/dev/null ;;
    PARTUUID=*)  blkid -t "PARTUUID=${1#PARTUUID=}" -o device 2>/dev/null | head -1 ;;
    PARTLABEL=*) blkid -t "PARTLABEL=${1#PARTLABEL=}" -o device 2>/dev/null | head -1 ;;
    /dev/*)      if [ -n "${DEVMAP[$1]:-}" ]; then echo "${DEVMAP[$1]}"; elif [ -b "$1" ]; then echo "$1"; fi ;;
  esac
}
for spec in "${!DEVMAP[@]}"; do fact scan devmap "$spec -> ${DEVMAP[$spec]}"; done
for dev in $(all_blockdevs); do
  t=$(fstype_of "$dev"); [ -n "$t" ] && fact scan filesystem "$dev: $t $(parttype_of "$dev")"
done
mark scan ok

# BEGIN agent-cleanup --------------------------------------------------------
# The source's disks were copied block for block, so the hcimig agent that
# ran on the source (its program file and its log spool) is inside this
# guest too. Remove exactly the paths the agent reported to the manager
# (option agent_paths: lines "program|spool|dir<TAB>path"), each checked:
#   program  a regular file named hcimig* (any case)
#   spool    a directory named hcimig*, or log-spool-* inside a hcimig* one
#   dir      a directory named hcimig*
#   unit     hcimig-agent.service in a systemd folder; rcline: its rc.local line
#   task     the Windows startup task hcimig-agent (by name, see ac_task)
# Never a symbolic link itself; a link on the way is followed only inside
# the guest ("/" and ".." stop at the guest root; on Windows never); never
# the boot image's /dev /proc /sys /run; never across filesystems. Windows
# paths only on the system volume (the agent's system drive letter).
# Nothing else in the guest is touched; problems are WARN lines and never
# make the adaptation fail.
AC_REMOVED=0; AC_MISSING=0; AC_REFUSED=0; AC_SKIPPED=0; AGENT_CLEANUP_DONE=0
ac_report() { # removed|missing|skipped|refused path [why]
  local p=$2 why=${3:-}
  case "$1" in
    removed) AC_REMOVED=$((AC_REMOVED+1)); log "agent cleanup: removed $p"; fact agent-cleanup removed "$p" ;;
    missing) AC_MISSING=$((AC_MISSING+1)); log "agent cleanup: not found $p" ;;
    skipped) AC_SKIPPED=$((AC_SKIPPED+1)); log "agent cleanup: skipped $p: $why" ;;
    refused) AC_REFUSED=$((AC_REFUSED+1)); warn "agent cleanup: refused $p: $why" ;;
  esac
}
# ac_resolve root rel ci: rel ("/a/b/c") inside root with every directory on
# the way resolved inside the guest. ci=1 (NTFS): names match in any case
# and no link is followed. Prints the guest path; status 1: something on the
# way does not exist, 2: a link that is not followed.
ac_resolve() {
  local root=$1 rel=$2 ci=$3 cur="" comp found tgt hops=0 pat
  local -a q t
  IFS=/ read -r -a q <<< "$rel"
  while [ ${#q[@]} -gt 0 ]; do
    comp=${q[0]}; q=("${q[@]:1}")
    case "$comp" in ""|.) continue ;; ..) cur=${cur%/*}; continue ;; esac
    if [ "$ci" = 1 ]; then
      pat=$(printf '%s' "$comp" | sed 's/[][*?\\]/\\&/g')
      found=$(find "$root$cur/" -mindepth 1 -maxdepth 1 -iname "$pat" -print -quit 2>/dev/null)
      [ -n "$found" ] || return 1
      comp=${found##*/}
    fi
    if [ ${#q[@]} -gt 0 ] && [ -L "$root$cur/$comp" ]; then
      [ "$ci" = 1 ] && return 2
      hops=$((hops+1)); [ "$hops" -le 40 ] || return 2
      tgt=$(readlink "$root$cur/$comp") || return 2
      case "$tgt" in /*) cur="" ;; esac
      IFS=/ read -r -a t <<< "$tgt"
      q=("${t[@]}" "${q[@]}")
      continue
    fi
    cur="$cur/$comp"
  done
  printf '%s\n' "${cur:-/}"
}
# ac_task root windows name: the agent's startup task (round 11), offline:
# its file System32\Tasks\hcimig-agent and its registration in the SOFTWARE
# hive (TaskCache\Tree\hcimig-agent, TaskCache\Tasks\{Id} whose Path is
# \hcimig-agent, and {Id} under Boot, Plain, Logon, Maintenance). Exactly
# that one task; anything else is refused.
AC_TASKROOT='\Microsoft\Windows NT\CurrentVersion\Schedule\TaskCache'
ac_task() {
  local root=$1 os=$2 name=$3 win tf sw id path reg l k n=0 did=""
  [ "$os" = windows ] || { ac_report refused "task $name" "not a Windows system"; return 0; }
  [ "$name" = hcimig-agent ] || { ac_report refused "task $name" "not the task hcimig-agent"; return 0; }
  win=$(ci "$root" Windows) || { ac_report missing "task $name (no Windows folder)"; return 0; }
  # The task's file: a regular file of exactly this name.
  if tf=$(ci "$win" System32 Tasks hcimig-agent); then
    if [ -f "$tf" ] && [ ! -L "$tf" ]; then
      if rm -f -- "$tf" 2>/dev/null && [ ! -e "$tf" ]; then ac_report removed "task file \\Windows\\System32\\Tasks\\hcimig-agent"; did=1
      else ac_report refused "task file \\Windows\\System32\\Tasks\\hcimig-agent" "could not be deleted"; fi
    else
      ac_report refused "task file \\Windows\\System32\\Tasks\\hcimig-agent" "not a regular file"
    fi
  fi
  # Its registration in the offline registry.
  sw=$(ci "$win" System32 config SOFTWARE) || { [ -n "$did" ] || ac_report missing "task $name"; return 0; }
  if ! hivexget "$sw" "$AC_TASKROOT\\Tree\\hcimig-agent" >/dev/null 2>&1; then
    [ -n "$did" ] || ac_report missing "task $name"
    return 0
  fi
  id=$(hivexget "$sw" "$AC_TASKROOT\\Tree\\hcimig-agent" Id 2>/dev/null | tr -d '\r\n')
  reg=$(mktemp)
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[-HKEY_LOCAL_MACHINE\\SOFTWARE%s\\Tree\\hcimig-agent]\r\n\r\n' "$AC_TASKROOT" > "$reg"
  if [[ $id =~ ^\{[0-9A-Fa-f-]{36}\}$ ]]; then
    path=$(hivexget "$sw" "$AC_TASKROOT\\Tasks\\$id" Path 2>/dev/null | tr -d '\r\n')
    if [ "$path" = '\hcimig-agent' ]; then
      printf '[-HKEY_LOCAL_MACHINE\\SOFTWARE%s\\Tasks\\%s]\r\n\r\n' "$AC_TASKROOT" "$id" >> "$reg"
      for k in Boot Plain Logon Maintenance; do
        hivexsh "$sw" <<<"cd $AC_TASKROOT\\$k\\$id" >/dev/null 2>&1 && printf '[-HKEY_LOCAL_MACHINE\\SOFTWARE%s\\%s\\%s]\r\n\r\n' "$AC_TASKROOT" "$k" "$id" >> "$reg"
      done
    elif [ -n "$path" ]; then
      ac_report refused "task registration $id" "its path is $path, not \\hcimig-agent"
    fi
  fi
  cp -f "$sw" "$sw.hcimig-bak"
  if hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$sw" "$reg" 2>/tmp/hivex-task.log; then
    ac_report removed "task $name (its registration in the registry)"
    rm -f "$sw.hcimig-bak"
  else
    cp -f "$sw.hcimig-bak" "$sw"; rm -f "$sw.hcimig-bak"
    ac_report refused "task $name (its registration)" "the registry could not be changed: $(tail -1 /tmp/hivex-task.log 2>/dev/null)"
  fi
  rm -f "$reg"
  return 0
}
ac_one() { # root linux|windows system-drive kind path
  local root=$1 os=$2 sd=$3 kind=$4 p=$5 rel gp rc top full base parent ci=0
  [ "$kind" = task ] && { ac_task "$root" "$os" "$p"; return 0; }
  if [ "$os" = windows ]; then
    case "$p" in [A-Za-z]:\\*) ;; *) ac_report skipped "$p" "not a path on a local Windows volume"; return 0 ;; esac
    if [ "$(printf '%s' "${p:0:2}" | tr a-z A-Z)" != "$sd" ]; then
      ac_report skipped "$p" "on drive ${p:0:2}, not the system volume $sd (only that volume is adapted)"; return 0
    fi
    rel=$(printf '%s' "${p:2}" | tr '\\' /); ci=1
  else
    case "$p" in /*) rel=$p ;; *) ac_report refused "$p" "not an absolute path"; return 0 ;; esac
  fi
  rc=0; gp=$(ac_resolve "$root" "$rel" "$ci") || rc=$?
  [ "$rc" = 1 ] && { ac_report missing "$p"; return 0; }
  [ "$rc" = 0 ] || { ac_report refused "$p" "its path goes through a symbolic link, which is not followed"; return 0; }
  top=${gp#/}; top=${top%%/*}
  case "$top" in "") ac_report refused "$p" "it is the root of the guest"; return 0 ;; esac
  if [ "$os" != windows ]; then
    case "$top" in dev|proc|sys|run) ac_report refused "$p" "/$top here belongs to the boot image, not to the guest"; return 0 ;; esac
  fi
  full=$root$gp
  base=$(printf '%s' "${gp##*/}" | tr A-Z a-z)
  parent=${gp%/*}; parent=$(printf '%s' "${parent##*/}" | tr A-Z a-z)
  if [ "$kind" = unit ]; then
    # The agent's service (round 11): the unit file or its enable link,
    # exactly hcimig-agent.service under systemd's own folders.
    [ "$os" != windows ] || { ac_report refused "$p" "not a Linux path"; return 0; }
    [ "$base" = hcimig-agent.service ] || { ac_report refused "$p" "not hcimig-agent.service"; return 0; }
    case "$parent" in system|*.wants) ;; *) ac_report refused "$p" "not in a systemd unit folder"; return 0 ;; esac
    [ -L "$full" ] || [ -e "$full" ] || { ac_report missing "$p"; return 0; }
    if rm -f -- "$full" 2>/dev/null && [ ! -L "$full" ] && [ ! -e "$full" ]; then ac_report removed "$p"; else ac_report refused "$p" "could not be deleted"; fi
    return 0
  fi
  if [ "$kind" = rcline ]; then
    # The start line of the agent in rc.local (a system without systemd).
    # Red Hat 5 and 6: /etc/rc.local is a link to rc.d/rc.local (seen on
    # CentOS 6.6: the line stayed in the new VM and its loop ran for ever).
    # Such a link is followed by hand, one step, inside the guest only, to
    # a file that is itself named rc.local.
    if [ "$os" != windows ] && [ "$base" = rc.local ] && [ -L "$full" ]; then
      local lt; lt=$(readlink "$full" 2>/dev/null)
      case "$lt" in
        ""|*..*) lt="" ;;
        /*) lt="$root$lt" ;;
        *) lt="${full%/*}/$lt" ;;
      esac
      [ -n "$lt" ] && [ "${lt##*/}" = rc.local ] && [ -f "$lt" ] && [ ! -L "$lt" ] && [ ! -L "${lt%/*}" ] || { ac_report refused "$p" "a link that does not lead to an rc.local file of this system"; return 0; }
      full=$lt
    fi
    # SUSE 11 and before: /etc/init.d/after.local (cmd/hcimig, rcFile).
    [ "$base" = after.local ] && [ "${full%/*}" = "$root/etc/init.d" ] && base=rc.local
    [ "$os" != windows ] && [ "$base" = rc.local ] && [ -f "$full" ] && [ ! -L "$full" ] || { ac_report refused "$p" "not an rc.local file"; return 0; }
    grep -q '# hcimig-agent$' "$full" || { ac_report missing "$p (the hcimig-agent line)"; return 0; }
    if sed -i '/# hcimig-agent$/d' "$full" 2>/dev/null; then ac_report removed "$p (the hcimig-agent line)"; else ac_report refused "$p" "could not be changed"; fi
    return 0
  fi
  [ -L "$full" ] && { ac_report refused "$p" "it is a symbolic link"; return 0; }
  [ -e "$full" ] || { ac_report missing "$p"; return 0; }
  base=$(printf '%s' "${gp##*/}" | tr A-Z a-z)
  parent=${gp%/*}; parent=$(printf '%s' "${parent##*/}" | tr A-Z a-z)
  case "$kind" in
    program)
      [ -f "$full" ] || { ac_report refused "$p" "not a regular file"; return 0; }
      case "$base" in hcimig*) ;; *) ac_report refused "$p" "not named hcimig*"; return 0 ;; esac
      if rm -f -- "$full" 2>/dev/null && [ ! -e "$full" ]; then ac_report removed "$p"; else ac_report refused "$p" "could not be deleted"; fi ;;
    spool|dir)
      [ -d "$full" ] || { ac_report refused "$p" "not a directory"; return 0; }
      case "$base" in
        hcimig*) ;;
        log-spool-*)
          [ "$kind" = spool ] || { ac_report refused "$p" "not named hcimig*"; return 0; }
          case "$parent" in hcimig*) ;; *) ac_report refused "$p" "a log spool outside a folder named hcimig*"; return 0 ;; esac ;;
        *) ac_report refused "$p" "not named hcimig*"; return 0 ;;
      esac
      rm -rf --one-file-system -- "$full" 2>/dev/null
      if [ -e "$full" ]; then ac_report refused "$p" "could not be deleted completely"; else ac_report removed "$p"; fi ;;
    *) ac_report refused "$p" "unknown kind $kind" ;;
  esac
  return 0
}
# ac_sweep root linux|windows system-drive: the hcimig folders in which an
# agent or its install run may have kept log spools, as the source's own
# removal sweeps them (cmd/hcimig/uninstall.go, hcimigFoldersHere), for every
# user of the copied system. The agent reports only the spool it writes
# itself; the lab (release 142) found /root/.cache/hcimig/log-spool-* of the
# install run on the new VM after two cutovers. Places:
#   Linux    /tmp/hcimig, /var/tmp/hcimig, /root/.cache/hcimig,
#            /var/lib/hcimig (where the service keeps its spool since the
#            build after release 153; its node file there goes by the
#            path the agent reported), and <home>/.cache/hcimig of each
#            home in the guest's /etc/passwd
#   Windows  \Windows\System32\config\systemprofile\AppData\Local\hcimig (the
#            service), \Windows\Temp\hcimig, and for each folder in \Users:
#            AppData\Local\hcimig and AppData\Local\Temp\hcimig
# In each folder named hcimig that is there: its log-spool-* folders (not a
# link; one marked as a Hyper-V host reader's is left, as on the source),
# then the folder itself when it is empty. Anything else in it stays and is
# said. Nothing is said of a place that is not there.
ac_sweep() {
  local root=$1 os=$2 sd=$3 ci=0 c gp full s shown users u h base
  local -a cands=()
  local -A seen=()
  if [ "$os" = windows ]; then
    ci=1
    cands+=(/Windows/System32/config/systemprofile/AppData/Local/hcimig /Windows/Temp/hcimig)
    if users=$(ac_resolve "$root" /Users 1 2>/dev/null) && [ -d "$root$users" ] && [ ! -L "$root$users" ]; then
      while IFS= read -r u; do
        [ -n "$u" ] && [ ! -L "$u" ] || continue
        cands+=("$users/${u##*/}/AppData/Local/hcimig" "$users/${u##*/}/AppData/Local/Temp/hcimig")
      done <<< "$(find "$root$users" -mindepth 1 -maxdepth 1 -type d 2>/dev/null)"
    fi
  else
    cands+=(/tmp/hcimig /var/tmp/hcimig /root/.cache/hcimig /var/lib/hcimig)
    if [ -f "$root/etc/passwd" ] && [ ! -L "$root/etc/passwd" ]; then
      while IFS=: read -r _ _ _ _ _ h _; do
        case "$h" in /|"") continue ;; /*) ;; *) continue ;; esac
        case "$h" in *..*) continue ;; esac
        cands+=("${h%/}/.cache/hcimig")
      done < "$root/etc/passwd"
    fi
  fi
  for c in "${cands[@]}"; do
    gp=$(ac_resolve "$root" "$c" "$ci" 2>/dev/null) || continue
    [ -z "${seen[$gp]:-}" ] || continue
    seen[$gp]=1
    if [ "$os" != windows ]; then
      case "${gp#/}" in dev|dev/*|proc|proc/*|sys|sys/*|run|run/*) continue ;; esac
    fi
    full=$root$gp
    [ -d "$full" ] && [ ! -L "$full" ] || continue
    base=$(printf '%s' "${gp##*/}" | tr A-Z a-z)
    [ "$base" = hcimig ] || continue
    if [ "$os" = windows ]; then shown="$sd$(printf '%s' "$gp" | tr / '\\')"; else shown=$gp; fi
    while IFS= read -r s; do
      [ -n "$s" ] && [ -d "$s" ] && [ ! -L "$s" ] || continue
      if [ "$os" = windows ]; then u="$shown\\${s##*/}"; else u="$shown/${s##*/}"; fi
      if [ -e "$s/reader-of-host" ]; then
        ac_report skipped "$u" "the log spool of a reader a Hyper-V host's service started (that service's own removal takes it)"
        continue
      fi
      rm -rf --one-file-system -- "$s" 2>/dev/null
      if [ -e "$s" ]; then ac_report refused "$u" "could not be deleted completely"; else ac_report removed "$u"; fi
    done <<< "$(find "$full" -mindepth 1 -maxdepth 1 -type d -iname 'log-spool-*' 2>/dev/null)"
    if [ -z "$(ls -A "$full" 2>/dev/null)" ]; then
      if rmdir -- "$full" 2>/dev/null; then ac_report removed "$shown"; else ac_report refused "$shown" "could not be deleted"; fi
    else
      ac_report skipped "$shown" "it holds other files than hcimig's log spools; left"
    fi
  done
  return 0
}
# agent_cleanup guest-root linux|windows: once, on the system the agent ran on.
agent_cleanup() {
  local root=$1 os=$2 sd kind p
  [ "$(opt agent_cleanup 0)" = 1 ] && [ "$(opt agent_os "")" = "$os" ] && [ "$AGENT_CLEANUP_DONE" != 1 ] || return 0
  AGENT_CLEANUP_DONE=1
  mark agent-cleanup start
  sd=$(opt agent_system_drive C: | tr a-z A-Z)
  while IFS=$'\t' read -r kind p; do
    [ -n "$kind" ] && [ -n "$p" ] || continue
    ac_one "$root" "$os" "$sd" "$kind" "$p"
  done <<< "$(opt agent_paths "")"
  ac_sweep "$root" "$os" "$sd"
  sync
  log "RESULT agent-cleanup removed=$AC_REMOVED not-found=$AC_MISSING refused=$AC_REFUSED skipped=$AC_SKIPPED"
  mark agent-cleanup ok "copy of the hcimig agent: $AC_REMOVED removed, $AC_MISSING not found, $AC_REFUSED refused, $AC_SKIPPED skipped"
  return 0
}
# END agent-cleanup ----------------------------------------------------------

# --------------------------------------------------------------------------
# Linux

umount_root() {
  mark unmount start
  for m in dev/pts dev proc sys run; do umount -l "$R/$m" 2>/dev/null; done
  umount -R "$R" 2>/dev/null || umount -l "$R" 2>/dev/null
  mark unmount ok "Linux root unmounted"
}

# BEGIN kernels
# guest_kernels: the kernels this system can start, one version a line: the
# folders under /lib/modules with a modules.dep, without those that are no
# kernel at all. A third party's driver package leaves such a folder behind
# for a kernel that is not installed: no kernel image, no kernel/ with the
# kernel's own drivers, nothing built in. Seen on Anolis OS 8.9 as it comes
# from its own disc (the lab, 2026-12-15: kmod-ast built for an earlier
# kernel, and the ramdisk made for it). Counted as a kernel, it "lacked"
# the VirtIO drivers and the new VM stayed on an IDE disk and e1000 cards.
# Nor those that run only under the Xen hypervisor (xen_only_kernel), when
# the system has another: the new VM cannot start them.
guest_kernels() {
  local k all any=
  all=$(module_kernels)
  for k in $all; do xen_only_kernel "$k" || { any=1; echo "$k"; }; done
  [ -n "$any" ] || [ -z "$all" ] || printf '%s\n' "$all"
}
module_kernels() {
  local d k f
  for d in "$R"/lib/modules/*/; do
    [ -e "${d}modules.dep" ] || continue
    k=$(basename "$d")
    if [ ! -d "${d}kernel" ] && [ ! -s "${d}modules.builtin" ] && [ ! -e "${d}vmlinuz" ]; then
      for f in vmlinuz vmlinux kernel Image bzImage; do [ -e "$R/boot/$f-$k" ] && break; f=; done
      [ -n "$f" ] || continue
    fi
    echo "$k"
  done
}
# xen_only_kernel KVER: a kernel built for Xen alone (Red Hat 5 "el5xen",
# SUSE 10 and 11 "-xen"). The later ones carry Xen beside everything else
# (CONFIG_XEN with CONFIG_PARAVIRT) and start on any machine.
xen_only_kernel() {
  if [ -f "$R/boot/config-$1" ]; then grep -qE '^CONFIG_X86(_64)?_XEN=y' "$R/boot/config-$1"; return; fi
  case "$1" in *[0-9]xen|*-xen) return 0 ;; esac
  return 1
}
# xen_menu: a system that came from a Xen host may start such a kernel, or
# the Xen hypervisor itself, by default. Its boot menu (GRUB of those years)
# is set to the first entry with an ordinary kernel; without one nothing can
# be done here, and it is said.
xen_menu() {
  local f def new k xen= plain=
  for k in $(module_kernels); do if xen_only_kernel "$k"; then xen="$xen $k"; else plain="$plain $k"; fi; done
  [ -n "$xen" ] || return 0
  fact grub xen_kernels "${xen# }"
  # The platform's installer (HCI 6.12) wants virtio_blk in the ramdisk of
  # every kernel it finds, these too, and ends with "Current system is not
  # support virtio!" (SUSE 11 on the lab, 2026-12-15).
  [ -z "$plain" ] || log "this system also has a kernel for a Xen host (${xen# }): the platform's guest tools do not install while it is there. Remove that kernel package in the new VM (it cannot start here); the tools are tried again at the next start"
  if [ -z "$plain" ]; then
    warn "every kernel of this system (${xen# }) runs only on a Xen host: the new VM will NOT start. Install the distribution's ordinary kernel on the source (SUSE: kernel-default; Red Hat: kernel), then cut over again"
    return 0
  fi
  for f in "$R/boot/grub/grub.conf" "$R/boot/grub/menu.lst"; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    def=$(sed -n -E 's/^[[:space:]]*default[[:space:]=]+([0-9]+|saved).*/\1/p' "$f" | head -1)
    [ "$def" = saved ] && def=$(sed -n '1s/[^0-9].*//p' "$R/boot/grub/default" 2>/dev/null)
    new=$(awk -v def="${def:-0}" -v xen="$xen " '
      BEGIN { n = -1; pick = -1 }
      /^[ \t]*title[ \t=]/ { n++; spare = (tolower($0) ~ /failsafe|rescue|single|recovery/) }
      /^[ \t]*kernel[ \t=]/ && n >= 0 {
        bad = ($0 ~ /\/xen[^\/ \t]*\.gz/); v = ""
        if (match($0, /vmlinu[xz]-[^ \t]+/)) v = substr($0, RSTART + 8, RLENGTH - 8)
        if (v ~ /^xen$/ || (v != "" && index(xen, " " v " "))) bad = 1
        if (n == def) defbad = bad
        if (!bad && v != "" && pick < 0 && !spare) pick = n
      }
      END { if (!defbad) print "fine"; else if (pick >= 0) print pick }' "$f")
    case "$new" in
      fine) continue ;;
      "") warn "${f#$R}: the entry this system starts by default needs a Xen host, and no entry starts an ordinary kernel (installed: ${plain# }): the new VM will not start by itself; add an entry for it on the source, then cut over again"; continue ;;
    esac
    edit_inplace "$f" -E "s/^([[:space:]]*default[[:space:]=]+)([0-9]+|saved).*/\\1$new/"
    grep -qE '^[[:space:]]*default[[:space:]=]' "$f" || { edit_inplace "$f" "1i default $new"; }
    log "${f#$R}: the default entry needs a Xen host and cannot start here: the menu now starts entry $new, with an ordinary kernel ($(awk -v w="$new" 'BEGIN { n = -1 } /^[ \t]*title[ \t=]/ { if (++n == w) { sub(/^[ \t]*title[ \t=]+/, ""); print; exit } }' "$f"))"
    fact grub default "${f#$R}: ${def:-0} -> $new (the entry before needs Xen)"
  done
  return 0
}
# kernel_never_has MOD KVER: the kernel has the driver nowhere: not built
# in, no module file in its tree. Nothing can be put in its ramdisk then.
kernel_never_has() {
  local d="$R/lib/modules/$2"
  grep -qs "/$1\.ko" "$d/modules.builtin" && return 1
  [ -n "$(find "$d" -name "$1.ko*" -print -quit 2>/dev/null)" ] && return 1
  return 0
}
# boot_kernels: the kernels the system starts by default, of guest_kernels:
# the newest (grub-mkconfig lists kernels newest first, and entry 0 is the
# default), the one /boot/vmlinuz points at (Debian, Ubuntu), and one that
# GRUB_DEFAULT or the saved entry (grubenv) names. When the default is a
# number other than 0 or a name without a kernel version of this system,
# which entry starts cannot be told: every kernel is printed.
boot_kernels() {
  local all k def="" saved="" e f out=""
  all=$(guest_kernels)
  [ -n "$all" ] || return 0
  def=$(sed -n 's/^[[:space:]]*GRUB_DEFAULT=//p' "$R/etc/default/grub" 2>/dev/null | tail -1 | tr -d "\"'")
  if [ "$def" = saved ]; then
    for e in "$R"/boot/grub/grubenv "$R"/boot/grub2/grubenv "$R"/boot/efi/EFI/*/grubenv; do
      [ -f "$e" ] && saved=$(sed -n 's/^saved_entry=//p' "$e" | tail -1) && [ -n "$saved" ] && break
    done
    def=$saved
  fi
  if [ -n "$def" ] && [ "$def" != 0 ]; then
    for k in $all; do
      [ "${def#*"$k"}" != "$def" ] && out="$out $k"
    done
    [ -n "$out" ] || { printf '%s\n' $all; return 0; }
  fi
  f=$(readlink "$R/boot/vmlinuz" 2>/dev/null); f=${f##*/vmlinuz-}; f=${f#vmlinuz-}
  { printf '%s\n' $out; printf '%s\n' $all | sort -V | tail -1
    for k in $all; do [ "$k" = "$f" ] && echo "$k"; done; } | awk 'NF && !s[$0]++'
}
# left_out MOD KVER: a kernel the system does not start by default that has
# the driver nowhere does not hold the new VM back from the VirtIO device:
# it is named in the record instead (field, 2026-12-21: an Ubuntu 24.04
# with the module tree of an old kernel half removed went to IDE and e1000
# although the kernel it starts has both drivers built in).
left_out() {
  kernel_never_has "$1" "$2" || return 1
  boot_kernels | grep -qx "$2" && return 1
  return 0
}
# move_leftover KVER: the files in /boot of a kernel left out above (no
# VirtIO anywhere, not started by default) are moved aside to
# /var/backups/hcimig-leftover-kernel-KVER/ when no installed package owns
# any of them (Debian, Ubuntu: dpkg's file lists): what a removed kernel
# package left behind. The platform's tools installer then installs (it
# refuses while such a kernel has a config and a ramdisk in /boot; field
# 2026-12-21). Moved, not deleted; no package script runs, the boot menu
# and the package database are not changed (owner 2026-12-21: automatic
# when it is safe). Returns 1, moving nothing, when that cannot be told.
move_leftover() {
  local k=$1 f files="" dst="/var/backups/hcimig-leftover-kernel-$1"
  [ -d "$R/var/lib/dpkg/info" ] || return 1
  for f in "config-$k" "initrd.img-$k" "initramfs-$k.img" "initrd-$k" "initrd-$k.img" "System.map-$k" "vmlinuz-$k" "vmlinux-$k"; do
    [ -e "$R/boot/$f" ] || continue
    grep -qsxF "/boot/$f" "$R"/var/lib/dpkg/info/*.list && return 1
    files="$files $f"
  done
  [ -n "$files" ] || return 1
  mkdir -p "$R$dst" || return 1
  chmod 700 "$R$dst"
  for f in $files; do
    mv "$R/boot/$f" "$R$dst/" || { warn "moving /boot/$f aside failed: what was moved is in $dst"; return 1; }
  done
  printf 'Moved here by hcimig at the migration (%s): what was left in /boot of kernel %s,\nwhose packages were removed before. It has no VirtIO driver and is not the kernel\nthis system starts. To put the files back: sudo mv %s/*-%s* /boot/\n' \
    "$(date -u '+%Y-%m-%d %H:%M UTC')" "$k" "$dst" "$k" > "$R$dst/README-hcimig.txt"
  log "kernel $k: what its removed packages left in /boot (${files# }) was moved to $dst, so the platform's tools can install (their installer refuses while it is in /boot); nothing was deleted, to put it back: sudo mv $dst/*-$k* /boot/"
  fact initramfs leftover_moved "$k: ${files# } -> $dst"
  return 0
}
# leftover_hint KVER: for a kernel left out above whose kernel config and
# ramdisk are still in /boot, the command that removes what is left of it.
# hcimig does not remove it (owner 2026-12-21: suggest, do not clean the
# system on its behalf), but the platform's tools installer checks every
# kernel with a /boot/config-* and a ramdisk, and refuses to install while
# one lacks VirtIO (HCI's vmtools-install.sh, "Current system is not
# support virtio!"; field 2026-12-21). Prints nothing when that is not so.
leftover_hint() {
  local k=$1 img="" c pk=""
  [ -e "$R/boot/config-$k" ] || return 0
  for c in "/boot/initrd.img-$k" "/boot/initramfs-$k.img" "/boot/initrd-$k" "/boot/initrd-$k.img"; do
    [ -e "$R$c" ] && { img=$c; break; }
  done
  [ -n "$img" ] || return 0
  # Debian, Ubuntu: the packages of that kernel that are removed but not
  # purged ("rc"); their purge removes the leftover files.
  if [ -f "$R/var/lib/dpkg/status" ]; then
    pk=$(awk -v k="$k" 'BEGIN{RS=""} /\nStatus: deinstall ok config-files/ && $0 ~ ("Package: [^\n]*" k) { match($0, /Package: [^\n]+/); print substr($0, RSTART+9, RLENGTH-9) }' "$R/var/lib/dpkg/status" | tr '\n' ' ')
  fi
  if [ -n "$pk" ]; then
    echo "sudo apt purge ${pk% }"
  else
    echo "sudo rm /boot/config-$k $img (after checking that no package still owns them)"
  fi
}
# END kernels

# BEGIN initramfs
# ramdisk_ready KVER IMG: the ramdisk of this kernel already carries every
# driver the new hardware needs to find the root disk (VirtIO, and IDE for a
# VM that is run without VirtIO), in the ramdisk or built into the kernel.
# Such a ramdisk is kept: rebuilding one takes half a minute per kernel (lab:
# 33 of the 40 seconds a Linux adaptation took), and a system with several
# kernels would spend minutes of the cutover on it. The disks are a copy,
# byte for byte, so nothing else the ramdisk holds has changed.
RAMDISK_NEEDS="virtio_blk virtio_scsi virtio_pci ata_piix sd_mod"
# ramdisk_list IMG: the names of the files in a ramdisk of the guest, by the
# guest's own listing tool; a system that has none (Red Hat / CentOS 4 and
# 5: mkinitrd only) has a plain compressed cpio archive, which is read from
# here. Without this such a ramdisk counted as "lacks the VirtIO driver"
# right after it had been rebuilt with it (seen on CentOS 5.4).
ramdisk_list() {
  local img=$1 list c
  list=$(chroot "$R" sh -c "lsinitramfs '$img' 2>/dev/null || lsinitrd '$img' 2>/dev/null || lsinitcpio '$img' 2>/dev/null" 2>/dev/null)
  if [ -z "$list" ] && [ -f "$R$img" ]; then
    for c in "gzip -dc" "xz -dc" "zstd -dc" "bzip2 -dc" "cat"; do
      list=$($c "$R$img" 2>/dev/null | cpio -it 2>/dev/null)
      [ -n "$list" ] && break
    done
  fi
  [ -n "$list" ] && printf '%s\n' "$list"
}
ramdisk_ready() {
  local kver=$1 img=$2 list m
  [ "$(opt fix_rebuild_ramdisk 0)" = 1 ] && return 1
  list=$(ramdisk_list "$img")
  [ -n "$list" ] || { fact initramfs unreadable "$img"; return 1; }
  for m in $RAMDISK_NEEDS; do
    grep -qs "/$m\.ko" "$R/lib/modules/$kver/modules.builtin" && continue
    # A driver this kernel does not have at all (VirtIO before 2.6.25) is
    # not something a rebuild could add.
    [ -n "$(find "$R/lib/modules/$kver" -name "$m.ko*" -print -quit 2>/dev/null)" ] || continue
    printf '%s\n' "$list" | grep -q "/$m\.ko" || { fact initramfs lacks "$img: $m"; return 1; }
  done
  return 0
}

# kernel_has_ide KVER: this kernel reaches a disk on the VM's IDE controller
# by itself, without any driver from a ramdisk (the old IDE disk driver and
# the PIIX controller driver are part of the kernel: Red Hat / CentOS 3, 4
# and 5 are built that way). Read from the kernel's own configuration file.
kernel_has_ide() {
  grep -qs '^CONFIG_BLK_DEV_IDEDISK=y' "$R/boot/config-$1" && grep -qs '^CONFIG_BLK_DEV_PIIX=y' "$R/boot/config-$1"
}
# kernel_before KVER X.Y.Z: the kernel is older than that version.
kernel_before() {
  local v=${1%%-*}
  [ "$v" != "$2" ] && [ "$(printf '%s\n%s\n' "$v" "$2" | sort -V | head -1)" = "$v" ]
}
# ramdisk_steps FILE: what the start script of a mkinitrd ramdisk does to
# find the root disk (LVM, software RAID, device-mapper, suspend), one word
# per line. Used to check a rebuilt ramdisk against the one the system had.
ramdisk_steps() {
  local c
  for c in "gzip -dc" "cat"; do
    $c "$1" 2>/dev/null | cpio -i --quiet --to-stdout init ./init linuxrc ./linuxrc 2>/dev/null
  done | grep -oE 'vgscan|vgchange|raidautorun|mdadm|dm create|cryptsetup|mkrootdev' | sort -u
}

INITRD_OK=0; INITRD_TOOL=none; INITRD_KEPT=0; INITRD_REBUILT=0
rebuild_initramfs() {
  local kvers kver img c t0 done=0 todo keep with lost mods="virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod"
  INITRD_KEPT=0; INITRD_REBUILT=0
  kvers=$(guest_kernels)
  fact initramfs kernels "$(echo $kvers)"
  [ -n "$kvers" ] || { warn "no kernel modules found under /lib/modules; initramfs not rebuilt"; return; }

  if chroot "$R" sh -c 'command -v dracut' >/dev/null 2>&1; then
    INITRD_TOOL=dracut
    # Generic (non host-only) initramfs: contains the storage and network
    # drivers for any hardware, including virtio and IDE.
    mkdir -p "$R/etc/dracut.conf.d"
    printf '# added by hcimig: the machine moved to new hardware\nhostonly="no"\n' > "$R/etc/dracut.conf.d/99-hcimig.conf"
    label_like "$R/etc/dracut.conf.d/99-hcimig.conf" "$R/etc/dracut.conf"
    for kver in $kvers; do
      img=
      for c in "/boot/initramfs-$kver.img" "/boot/initrd-$kver" "/boot/initrd.img-$kver" "/boot/initrd-$kver.img"; do
        [ -e "$R$c" ] && { img=$c; break; }
      done
      [ -n "$img" ] || continue
      t0=$SECONDS
      if ramdisk_ready "$kver" "$img"; then
        log "ramdisk kept, it already carries the disk drivers of the new hardware: $img"; done=1; INITRD_KEPT=$((INITRD_KEPT+1))
      elif chroot "$R" dracut -f "$img" "$kver" >/tmp/dracut.log 2>&1; then
        label_like "$R$img" "$R/boot/vmlinuz-$kver"
        log "initramfs rebuilt with dracut: $img ($((SECONDS - t0)) s)"; done=1; INITRD_REBUILT=$((INITRD_REBUILT+1))
        fact initramfs seconds "$kver: $((SECONDS - t0))"
      else
        warn "dracut failed for kernel $kver: $(tail -2 /tmp/dracut.log | tr '\n' ' ')"
      fi
    done
  elif chroot "$R" sh -c 'command -v update-initramfs' >/dev/null 2>&1; then
    INITRD_TOOL=update-initramfs
    local mf="$R/etc/initramfs-tools/modules"
    touch "$mf"
    for m in $mods; do grep -qx "$m" "$mf" || echo "$m" >> "$mf"; done
    [ -f "$R/etc/initramfs-tools/initramfs.conf" ] && edit_inplace "$R/etc/initramfs-tools/initramfs.conf" 's/^MODULES=dep/MODULES=most/'
    todo=
    for kver in $kvers; do
      img="/boot/initrd.img-$kver"
      [ -e "$R$img" ] || continue
      if ramdisk_ready "$kver" "$img"; then
        log "ramdisk kept, it already carries the disk drivers of the new hardware: $img"; done=1; INITRD_KEPT=$((INITRD_KEPT+1))
      else
        todo="$todo $kver"
      fi
    done
    if [ -z "$todo" ] && [ "$INITRD_KEPT" -eq 0 ]; then
      # No ramdisk was found under the usual name: as before, all of them.
      if chroot "$R" update-initramfs -u -k all >/tmp/uir.log 2>&1; then
        log "initramfs rebuilt with update-initramfs for all kernels"; done=1; INITRD_REBUILT=1
      else
        warn "update-initramfs failed: $(tail -2 /tmp/uir.log | tr '\n' ' ')"
      fi
    fi
    for kver in $todo; do
      t0=$SECONDS
      if chroot "$R" update-initramfs -u -k "$kver" >/tmp/uir.log 2>&1; then
        log "initramfs rebuilt with update-initramfs: $kver ($((SECONDS - t0)) s)"; done=1; INITRD_REBUILT=$((INITRD_REBUILT+1))
        fact initramfs seconds "$kver: $((SECONDS - t0))"
      else
        warn "update-initramfs failed for kernel $kver: $(tail -2 /tmp/uir.log | tr '\n' ' ')"; done=0; break
      fi
    done
  elif chroot "$R" sh -c 'command -v mkinitcpio' >/dev/null 2>&1; then
    INITRD_TOOL=mkinitcpio
    grep -q hcimig "$R/etc/mkinitcpio.conf" 2>/dev/null || printf '\n# added by hcimig\nMODULES+=(%s)\n' "$mods" >> "$R/etc/mkinitcpio.conf"
    chroot "$R" mkinitcpio -P >/tmp/mkic.log 2>&1 && { log "initramfs rebuilt with mkinitcpio"; done=1; INITRD_REBUILT=1; } || warn "mkinitcpio failed: $(tail -2 /tmp/mkic.log | tr '\n' ' ')"
  elif chroot "$R" sh -c 'command -v mkinitfs' >/dev/null 2>&1; then
    INITRD_TOOL=mkinitfs
    [ -f "$R/etc/mkinitfs/mkinitfs.conf" ] && edit_inplace "$R/etc/mkinitfs/mkinitfs.conf" '/^features=/{/virtio/!s/"$/ virtio scsi ata"/}'
    for kver in $kvers; do chroot "$R" mkinitfs "$kver" >/dev/null 2>&1 && { log "initramfs rebuilt with mkinitfs: $kver"; done=1; INITRD_REBUILT=$((INITRD_REBUILT+1)); }; done
  elif chroot "$R" sh -c 'command -v mkinitrd' >/dev/null 2>&1; then
    INITRD_TOOL=mkinitrd
    if [ -f "$R/etc/sysconfig/kernel" ] && grep -q '^INITRD_MODULES=' "$R/etc/sysconfig/kernel"; then
      # SUSE style
      for m in $mods; do
        grep -q "^INITRD_MODULES=.*\b$m\b" "$R/etc/sysconfig/kernel" || edit_inplace "$R/etc/sysconfig/kernel" "s/^INITRD_MODULES=\"\(.*\)\"/INITRD_MODULES=\"\1 $m\"/"
      done
      chroot "$R" mkinitrd >/tmp/mkird.log 2>&1 && { log "initrd rebuilt with mkinitrd (SUSE)"; done=1; INITRD_REBUILT=1; } || warn "mkinitrd failed: $(tail -2 /tmp/mkird.log | tr '\n' ' ')"
    else
      # Red Hat 4/5 style
      for kver in $kvers; do
        img="/boot/initrd-$kver.img"; [ -e "$R$img" ] || continue
        if ramdisk_ready "$kver" "$img"; then
          log "ramdisk kept, it already carries the disk drivers of the new hardware: $img"; done=1; INITRD_KEPT=$((INITRD_KEPT+1))
          continue
        fi
        # A system from before kernel 2.6.18 (Red Hat / CentOS 3 and 4): its
        # ramdisk tool decides from the look of /dev what the ramdisk must
        # do, and /dev here is not laid out as it knows it. Seen on CentOS
        # 4.8: the rebuilt ramdisk had lost its LVM step and the system
        # stopped with a kernel panic. Such a kernel has the IDE disk driver
        # built in and finds the VM's IDE disk by itself, so the ramdisk the
        # system has is left exactly as it is and the VM stays on IDE.
        if kernel_before "$kver" 2.6.18 && kernel_has_ide "$kver" && [ "$(opt fix_rebuild_ramdisk 0)" != 1 ]; then
          log "ramdisk left as it is: $img (kernel $kver has the IDE disk driver built in and finds the new VM's IDE disk by itself; the ramdisk tool of a system this old is not run from outside it). The VM stays on an IDE disk"
          fact initramfs left "$img: kernel $kver reaches an IDE disk by itself"
          done=1; INITRD_KEPT=$((INITRD_KEPT+1))
          continue
        fi
        with=
        for m in $mods; do
          [ -n "$(find "$R/lib/modules/$kver" -name "$m.ko*" -print -quit 2>/dev/null)" ] && with="$with --with=$m"
        done
        # mkinitrd writes over the ramdisk the system started with for
        # years, from a kernel that is not its own. The one it had is kept
        # beside it (once; a later run does not replace that copy), for a
        # start that fails: boot the rescue CD and copy it back.
        keep="$img.before-hcimig"
        [ -e "$R$keep" ] || cp -p "$R$img" "$R$keep" 2>/dev/null || { rm -f "$R$keep"; keep=; }
        t0=$SECONDS
        if chroot "$R" mkinitrd -f $with "$img" "$kver" >/tmp/mkird.log 2>&1; then
          # The new ramdisk must still do everything the old one did to find
          # the root disk. One that lost a step is not used.
          lost=
          [ -n "$keep" ] && lost=$(comm -23 <(ramdisk_steps "$R$keep") <(ramdisk_steps "$R$img") | tr '\n' ' ')
          if [ -n "${lost// /}" ]; then
            cp -p "$R$keep" "$R$img" && rm -f "$R$keep"
            fact initramfs lost_steps "$img: $lost"
            if kernel_has_ide "$kver"; then
              log "initrd: the ramdisk mkinitrd built for $kver had lost what the system needs to find its root disk ($lost): the one it had is back in place, unchanged. The VM stays on an IDE disk, which this kernel finds by itself"
              done=1; INITRD_KEPT=$((INITRD_KEPT+1))
            else
              warn "the ramdisk mkinitrd built for $kver had lost what the system needs to find its root disk ($lost): the one it had is back in place, unchanged. If the system does not find its disk, rebuild the ramdisk from its rescue CD"
            fi
            continue
          fi
          log "initrd rebuilt with mkinitrd: $img ($with ), $((SECONDS - t0)) s${keep:+; the one it had is kept as $keep}"; done=1; INITRD_REBUILT=$((INITRD_REBUILT+1))
          fact initramfs seconds "$kver: $((SECONDS - t0))"
          [ -n "$keep" ] && fact initramfs before "$keep"
        else
          warn "mkinitrd failed for $kver: $(tail -2 /tmp/mkird.log | tr '\n' ' ')"
          # A failed run may have left a broken file: the one it had goes back.
          [ -n "$keep" ] && cmp -s "$R$keep" "$R$img" || { [ -n "$keep" ] && cp -p "$R$keep" "$R$img" && log "initrd: $img put back as it was"; }
          [ -n "$keep" ] && cmp -s "$R$keep" "$R$img" && rm -f "$R$keep"
        fi
      done
    fi
  else
    warn "no initramfs tool found in the guest (dracut, update-initramfs, mkinitcpio, mkinitfs, mkinitrd)"
  fi
  [ "$done" = 1 ] || warn "initramfs was NOT rebuilt; if the guest does not find its root disk, boot its rescue kernel entry"
  INITRD_OK=$done
  fact initramfs kept "$INITRD_KEPT"
  fact initramfs rebuilt "$INITRD_REBUILT"
}
# END initramfs

# Can this guest start from a VirtIO disk? On Sangfor HCI the boot loader
# reads an emulated IDE disk very slowly (minutes of black screen before the
# kernel starts), a VirtIO disk at full speed. The destination driver turns
# VirtIO on only if this check says yes: every kernel that has a ramdisk must
# carry the virtio_blk driver (built in, or inside the rebuilt ramdisk), and
# nothing in fstab may still name the disk by its old /dev/sdX name.
VIRTIO_OK=0
check_virtio() {
  local kver img c ok=1 n=0 list left=""
  VIRTIO_OK=0
  [ "$INITRD_OK" = 1 ] || { fact initramfs virtio "no: the ramdisk was not rebuilt"; return; }
  for kver in $(guest_kernels); do
    img=
    for c in "/boot/initrd.img-$kver" "/boot/initramfs-$kver.img" "/boot/initrd-$kver" "/boot/initrd-$kver.img"; do
      [ -e "$R$c" ] && { img=$c; break; }
    done
    [ -n "$img" ] || continue
    grep -qs 'virtio_blk' "$R/lib/modules/$kver/modules.builtin" && { n=$((n+1)); continue; }
    list=$(ramdisk_list "$img")
    printf '%s\n' "$list" | grep -q 'virtio_blk' && { n=$((n+1)); continue; }
    if left_out virtio_blk "$kver"; then left="$left $kver"; continue; fi
    n=$((n+1)); ok=0; fact initramfs virtio_missing "$img"
  done
  if [ -n "$left" ]; then
    local lk hint
    for lk in $left; do
      move_leftover "$lk" && continue
      hint=$(leftover_hint "$lk")
      [ -n "$hint" ] && warn "kernel $lk is only partly installed (its drivers are gone, its config and ramdisk are still in /boot). The platform's tools installer checks every such kernel and will refuse to install the guest tools while it is there; the system itself starts fine from its default kernel. hcimig leaves it as it is. To let the tools install, run on the new VM: $hint ; the tools are tried again at its next start"
    done
    fact initramfs virtio_left_out "${left# }"
    log "kernel(s)${left} have no VirtIO disk driver at all (not built in, no module file, so none can be put in their ramdisk) and are not what this system starts by default: on the new VM's VirtIO disk they would not find their root disk; the default kernel ($(boot_kernels | tr '\n' ' ' | sed 's/ $//')) does"
  fi
  if [ "$n" -eq 0 ]; then fact initramfs virtio "no: no kernel with a ramdisk was found"; return; fi
  if [ "$ok" != 1 ]; then fact initramfs virtio "no: a ramdisk lacks the virtio_blk driver"; return; fi
  # A line for a CD or floppy drive, or one that is not mounted at the
  # start (noauto), does not hold the system back: CentOS 4 has
  # "/dev/hdc /media/cdrom auto ...,noauto,..." (the lab, 2026-12-05).
  if awk '$1 ~ /^\/dev\/(sd|hd|xvd)[a-z]/ && $3 !~ /^(iso9660|udf|iso9660,udf|udf,iso9660)$/ && $4 !~ /(^|,)noauto(,|$)/ && $2 !~ /(cdrom|cdrw|dvd|floppy)/ {f=1} END{exit !f}' "$R/etc/fstab" 2>/dev/null; then fact initramfs virtio "no: /etc/fstab still names a disk by /dev/sdX"; return; fi
  VIRTIO_OK=1
  fact initramfs virtio "yes: all $n ramdisk(s) carry virtio_blk"
}

# Replace /dev/<disk><n> references (and /dev/disk/by-id, by-path names) by
# UUID= so they do not depend on whether the disk shows up as sda, vda or hda
# on the new hardware, nor on its serial number or controller position.
# Called twice with the two groups of files (fstab-like, boot loader) so
# the trail shows them as two steps; the edits are the same as in one call.
# boot_knows_uuid: the program that finds the root disk at the start of this
# system understands root=UUID=. Red Hat's nash before release 5 (Red Hat /
# CentOS 3 and 4) knows LABEL= and device names only: a root=UUID= written
# into their boot menu would stop the start at "mount: error mounting".
boot_knows_uuid() {
  [ -f "$R/sbin/nash" ] && ! grep -qa 'UUID=' "$R/sbin/nash" && return 1
  return 0
}
# old_boot_name DEVICE: what such a system can be given in place of a disk
# name that no longer fits: LABEL= when the file system has a label, else
# the name the partition has on the new VM's first IDE disk (hda) for a
# kernel that drives IDE disks itself. Nothing when neither is certain.
old_boot_name() {
  local dev=$1 label num disk k ide=1
  label=$(blkid -s LABEL -o value "$dev" 2>/dev/null)
  case "$label" in "") ;; *[!A-Za-z0-9_/.-]*) ;; *) echo "LABEL=$label"; return ;; esac
  disk=$(lsblk -no PKNAME "$dev" 2>/dev/null | head -1); num=$(printf '%s' "$dev" | grep -oE '[0-9]+$')
  [ -n "$disk" ] && [ -n "$num" ] && [ "/dev/$disk" = "$(printf '%s\n' $TDISKS | head -1)" ] || return
  for k in $(guest_kernels); do kernel_has_ide "$k" || ide=0; done
  [ "$ide" = 1 ] && echo "/dev/hda$num"
}
fix_device_names() { # step files
  local f spec uuid changed files=$2 step=$1 before after n=0 to old live only
  for spec in "${!DEVMAP[@]}"; do
    uuid=$(blkid -s UUID -o value "${DEVMAP[$spec]}" 2>/dev/null)
    to=${uuid:+UUID=$uuid}
    if ! boot_knows_uuid; then
      # A system this old: a label or the IDE name is what all of it
      # understands (its boot program reads no UUID= at all, and its
      # swapon none for a swap area). In fstab, where neither is certain,
      # UUID= is still written: its mount and fsck read that.
      old=$(old_boot_name "${DEVMAP[$spec]}")
      if [ -n "$old" ]; then
        to=$old
      elif [ "$step" = grub ]; then
        for f in $files; do
          [ -f "$f" ] && [ ! -L "$f" ] && grep -q "$spec\([^0-9a-zA-Z]\|$\)" "$f" && \
            warn "${f#$R} names $spec, and this system's start program knows neither UUID= nor a label for it: if the system does not find its root disk, give it the partition's new name (on an IDE disk: /dev/hda...) at the boot menu"
        done
        continue
      fi
      [ "$to" = "$spec" ] && continue
    fi
    [ -n "$to" ] || continue
    for f in $files; do
      [ -f "$f" ] && [ ! -L "$f" ] || continue
      [ "$(basename "$f")" = grubenv ] && continue   # fixed-size file; leave it alone
      # In fstab and crypttab a comment line is only a note (an installer's
      # "# / was on /dev/vda2 during installation"): it is left as it is and
      # is no change for the record (seen on the lab, Ubuntu 24.04,
      # 2026-12-06). Not so in the boot loader's files: Debian's menu.lst
      # keeps real settings in comment lines ("# kopt=root=/dev/sda1").
      live='.'; only=''
      case "$(basename "$f")" in fstab|crypttab) live='^[[:space:]]*[^#[:space:]]'; only='/^[[:space:]]*#/!' ;; esac
      grep "$live" "$f" | grep -q "$spec\([^0-9a-zA-Z]\|$\)" || continue
      before=$(grep "$live" "$f" | grep "$spec\([^0-9a-zA-Z]\|$\)" | head -3 | tr '\n' '|')
      edit_inplace "$f" "${only}s#$spec\([^0-9a-zA-Z]\|\$\)#$to\1#g"
      after=$(grep "$live" "$f" | grep -F "$to" | head -3 | tr '\n' '|')
      log "${f#$R}: $spec -> $to"
      fact "$step" change "${f#$R}: ${before} -> ${after}"
      n=$((n+1))
    done
  done
  NAMES_CHANGED=$n
}
FSTAB_FILES() { echo "$R/etc/fstab $R/etc/crypttab"; }
BOOT_FILES() {
  echo "$R/etc/default/grub $R/etc/kernel/cmdline"
  ls "$R"/boot/grub/grub.conf "$R"/boot/grub/menu.lst "$R"/boot/grub/grub.cfg "$R"/boot/grub2/grub.cfg \
     "$R"/boot/efi/EFI/*/grub.cfg "$R"/boot/efi/EFI/*/grub.conf "$R"/boot/loader/entries/*.conf \
     "$R"/boot/grub2/grubenv "$R"/etc/sysconfig/grub 2>/dev/null
}

# BEGIN nics ------------------------------------------------------------------
# Can this system use a VirtIO network card? The new VM has VirtIO cards
# while the boot image copies (the image always has the driver); at the
# switch to its own disk the platform gives it VirtIO cards only when this
# says yes, else e1000, which every system of the last twenty years knows.
# A Linux needs virtio_net and virtio_pci for every kernel it may start,
# built in or as a module; unlike the disk driver they need not be in the
# ramdisk (the card is brought up after the root file system is mounted).
# The kernels: those with a kernel image or a ramdisk under /boot; when
# /boot names none, every module tree with a modules.dep.
VIRTIO_NET_OK=0; VIRTIO_NET_WHY=""
check_virtio_net() {
  local d k n=0 m f miss="" list="" kerns left=""
  VIRTIO_NET_OK=0; VIRTIO_NET_WHY=""
  for k in $(guest_kernels); do
    for f in vmlinuz-"$k" vmlinux-"$k" initrd.img-"$k" initramfs-"$k".img initrd-"$k" initrd-"$k".img; do
      [ -e "$R/boot/$f" ] && { list="$list $k"; break; }
    done
  done
  kerns=$list
  if [ -z "$kerns" ]; then
    kerns=$(guest_kernels)
  fi
  for k in $kerns; do
    d="$R/lib/modules/$k"
    # A kernel the system does not start by default, without the driver
    # anywhere, is named instead (left_out).
    if left_out virtio_net "$k" || left_out virtio_pci "$k"; then left="$left $k"; continue; fi
    n=$((n+1))
    for m in virtio_net virtio_pci; do
      grep -qs "/$m\.ko" "$d/modules.builtin" && continue
      [ -n "$(find "$d" -name "$m.ko*" -print -quit 2>/dev/null)" ] && continue
      miss="$miss $k:$m"
    done
  done
  if [ -n "$left" ]; then
    fact nics virtio_net_left_out "${left# }"
    log "kernel(s)${left} have no VirtIO network driver and are not what this system starts by default: started on the new VM they would have no network"
  fi
  if [ "$n" = 0 ]; then
    VIRTIO_NET_WHY="no kernel with its modules was found"
  elif [ -n "$miss" ]; then
    VIRTIO_NET_WHY="a kernel lacks the VirtIO network driver (${miss# })"
  else
    VIRTIO_NET_OK=1; VIRTIO_NET_WHY="all $n kernel(s) carry virtio_net"
  fi
  fact nics virtio_net "$([ "$VIRTIO_NET_OK" = 1 ] && echo yes || echo no): $VIRTIO_NET_WHY"
}

# nic_final_model: the card model this system meets at its first start.
# The option nic_model: "asis" (hcimig does not switch the card: a VM a
# person made, a physical machine), a model the job asked for, or nothing
# (the platform gets VirtIO when check_virtio_net said yes, else e1000;
# a Windows may get an rtl8139 instead, see win_own_card).
nic_final_model() {
  case "$(opt nic_model "")" in
    asis) echo "" ;;
    virtio) echo virtio ;; e1000) echo e1000 ;; rtl8139) echo rtl8139 ;;
    *) [ "$VIRTIO_NET_OK" = 1 ] && echo virtio || echo e1000 ;;
  esac
}
# nic_model_ids MODEL: the PCI ids the platform's card of that model has
# (vendor device subvendor subdevice; QEMU's, as Sangfor HCI shows them).
nic_model_ids() {
  case "$1" in
    virtio)  echo "1af4 1000 1af4 0001" ;;
    e1000)   echo "8086 100e 1af4 1100" ;;
    rtl8139) echo "10ec 8139 1af4 1100" ;;
  esac
}

# The network cards of this VM, in hardware order (one MAC address a line).
# HCIMIG_LOCAL_MACS replaces the list in tests.
local_macs() {
  if [ -n "${HCIMIG_LOCAL_MACS+x}" ]; then printf '%s\n' $HCIMIG_LOCAL_MACS; return; fi
  local p
  for p in /sys/class/net/*; do
    [ -e "$p/device" ] || continue
    printf '%s %s\n' "$(readlink -f "$p/device")" "$(cat "$p/address" 2>/dev/null)"
  done | sort | awk '$2 != "" {print $2}'
}

# The names this system's own network settings use for its wired cards, in
# natural order (ens160 before ens192, eth0 before eth1). They are the truth
# about which names matter when the source was read from outside (a VM read
# through its platform reports labels such as "Network adapter 1"; a
# powered-off machine read from the boot image reports the image's names).
guest_nic_names() {
  local f n
  {
    for f in "$R"/etc/netplan/*.yaml "$R"/etc/netplan/*.yml; do
      [ -f "$f" ] || continue
      # Keys under "ethernets:"; a set-name inside an entry wins over its key.
      awk '
        function flush() { if (cur != "") print (setn != "" ? setn : cur); cur = ""; setn = "" }
        /^[[:space:]]*#/ || /^[[:space:]]*$/ { next }
        { match($0, /^ */); i = RLENGTH }
        ineth && i <= ethi { flush(); ineth = 0 }
        /^[[:space:]]*ethernets:[[:space:]]*$/ { ineth = 1; ethi = i; keyi = -1; next }
        ineth {
          if (keyi < 0) keyi = i
          if (i == keyi) { flush(); k = $0; sub(/^ */, "", k); sub(/:.*/, "", k); gsub(/["\047]/, "", k); cur = k }
          else if ($0 ~ /^[[:space:]]*set-name:/) { v = $0; sub(/^[^:]*:[[:space:]]*/, "", v); gsub(/["\047[:space:]]/, "", v); setn = v }
        }
        END { flush() }' "$f"
    done
    for f in "$R"/etc/sysconfig/network-scripts/ifcfg-* "$R"/etc/sysconfig/network/ifcfg-*; do
      [ -f "$f" ] || continue
      case "$f" in *.bak|*.orig|*.rpmsave|*.rpmnew|*~) continue ;; esac
      n=$(sed -n 's/^DEVICE=//p' "$f" | tr -d "\"'" | head -1); [ -n "$n" ] || n=${f##*/ifcfg-}
      printf '%s\n' "$n"
    done
    for f in "$R"/etc/NetworkManager/system-connections/*; do
      [ -f "$f" ] && grep -Eq '^type=(ethernet|802-3-ethernet)' "$f" && sed -n 's/^interface-name=//p' "$f" | head -1
    done
    for f in "$R"/etc/network/interfaces "$R"/etc/network/interfaces.d/*; do
      [ -f "$f" ] && awk '$1 == "iface" && $3 == "inet" { print $2 }' "$f"
    done
    for f in "$R"/etc/systemd/network/*.network; do
      [ -f "$f" ] && sed -n 's/^Name=//p' "$f"
    done
  } 2>/dev/null | tr -d '\r' | grep -E '^[A-Za-z][A-Za-z0-9_-]{0,14}$' \
    | grep -Ev '^(lo$|bond|br|team|vlan|virbr|docker|veth|tun|tap|wl|ww|dummy|ib|sit|gre|wg|vnet|ovs)' | sort -uV
}

# The hardware address the system's own settings tie a card name to (ifcfg
# HWADDR, NetworkManager mac-address), lower case; nothing when none does.
guest_mac_for() { # NAME
  local f n
  {
    for f in "$R"/etc/sysconfig/network-scripts/ifcfg-* "$R"/etc/sysconfig/network/ifcfg-*; do
      [ -f "$f" ] || continue
      case "$f" in *.bak|*.orig|*.rpmsave|*.rpmnew|*~) continue ;; esac
      n=$(sed -n 's/^DEVICE=//p' "$f" | tr -d "\"'" | head -1); [ -n "$n" ] || n=${f##*/ifcfg-}
      [ "$n" = "$1" ] && sed -n 's/^HWADDR=//p' "$f" | tr -d "\"' "
    done
    for f in "$R"/etc/NetworkManager/system-connections/*; do
      [ -f "$f" ] && grep -qx "interface-name=$1" "$f" && sed -n 's/^mac-address=//p' "$f"
    done
  } 2>/dev/null | tr -d '\r' | tr A-Z a-z | grep -E '^([0-9a-f]{2}:){5}[0-9a-f]{2}$' | head -1
}

# guest_udev_old: this system's udev is older than version 098 (Red Hat /
# CentOS 4 and 5, SUSE 10). Such a udev does not know the keys DRIVERS and
# ATTR{..}; it skips a key it does not know and keeps the rest of the rule,
# so a naming rule written with them gave its name to EVERY network device
# (seen on CentOS 5.4, udev 095: the loopback device came up as "eth0", the
# card as "eth1_rename", and the system had no network). Told by the
# program itself: a udev that knows ATTR carries the word.
guest_udev_old() {
  local b
  for b in sbin/udevadm bin/udevadm usr/bin/udevadm usr/sbin/udevadm lib/systemd/systemd-udevd usr/lib/systemd/systemd-udevd; do
    { [ -e "$R/$b" ] || [ -L "$R/$b" ]; } && return 1
  done
  for b in sbin/udevd sbin/udev lib/udev/udevd; do
    [ -f "$R/$b" ] || continue
    grep -qa 'ATTR' "$R/$b" && return 1
    return 0
  done
  return 1
}

# kudzu, the hardware check of Red Hat / CentOS 3, 4 and 5, runs at every
# start and compares the cards it finds with its list from the start before
# (/etc/sysconfig/hwconf). A network card of the list that is gone has its
# settings taken away without a question on release 5 (ifcfg-ethN renamed to
# ifcfg-ethN.bak, the "alias ethN" line removed; seen on CentOS 5.4: the
# migrated system came up with no network), and on releases 3 and 4 its
# screen offers "Remove Configuration", which deletes ifcfg-ethN (kudzu's
# hwconf.c, unconfigure). A card that is not in the list is new hardware to
# releases 3 and 4: a screen that waits 30 seconds at every start until
# somebody answers it (seen on CentOS 3.9 with the record taken out).
# So each card's record is rewritten to describe this VM's card the way
# kudzu itself would write it: kudzu compares the device name, the driver,
# the PCI ids and (release 5) the address, finds its list in order and does
# nothing. Records of cards this VM does not have are taken out.
#
# kudzu_nic NAME OLD-MAC NEW-MAC "VENDOR DEVICE [SUBVENDOR SUBDEVICE]" DRIVER
kudzu_nic() {
  local f="$R/etc/sysconfig/hwconf" name=$1 old=$2 new=$3 ids=$4 drv=$5 t hit idx hasmac vid did sv sd desc="" row
  [ -f "$f" ] && [ ! -L "$f" ] && grep -q '^class: NETWORK' "$f" || return 0
  # Which record: the one with the old card's address, else the one with
  # this name that is not already another card of this VM.
  hit=$(awk -v old="$old" -v name="$name" -v taken=" $KUDZU_MACS " '
      function flush() {
        if (net) {
          if (old != "" && hw == tolower(old) && !byhw) byhw = r " " (hw != "")
          if (dev == name && (hw == "" || index(taken, " " hw " ") == 0) && !bydev) bydev = r " " (hw != "")
        }
        net = 0; hw = ""; dev = ""
      }
      /^-[[:space:]]*$/ { flush(); r++; next }
      /^class: NETWORK/ { net = 1 }
      /^network\.hwaddr:/ { hw = tolower($2) }
      /^device:/ { dev = $2 }
      END { flush(); print (byhw ? byhw : bydev) }' "$f")
  idx=${hit%% *}; hasmac=${hit##* }
  [ -n "$idx" ] || return 0
  set -- $ids; vid=${1:-}; did=${2:-}; sv=${3:-ffff}; sd=${4:-ffff}
  # The driver and the description kudzu will find for this card: its own
  # table of releases 3 and 4, where the system has it.
  if [ -n "$vid" ] && [ -f "$R/usr/share/hwdata/pcitable" ]; then
    row=$(awk -F'\t' -v v="0x$vid" -v d="0x$did" 'tolower($1) == v && tolower($2) == d && $3 ~ /^"/ { print $3 "\t" $4; exit }' "$R/usr/share/hwdata/pcitable" 2>/dev/null)
    if [ -n "$row" ]; then
      drv=$(printf '%s' "${row%%$'\t'*}" | tr -d '"'); desc=${row#*$'\t'}
      case "$desc" in '"'*'"') ;; *) desc="" ;; esac
    fi
  fi
  t=$(mktemp)
  if awk -v idx="$idx" -v new="$new" -v hasmac="$hasmac" -v drv="$drv" -v desc="$desc" -v vid="$vid" -v did="$did" -v sv="$sv" -v sd="$sd" '
      function mac(like) { return (like ~ /[A-F]/) ? toupper(new) : new }
      /^-[[:space:]]*$/ { r++; print; next }
      r != idx { print; next }
      /^network\.hwaddr:/ { print "network.hwaddr: " mac($2); next }
      /^driver:/ { print (drv != "" ? "driver: " drv : $0); if (hasmac != 1) print "network.hwaddr: " new; next }
      /^desc:/ && desc != "" { print "desc: " desc; next }
      /^vendorId:/ && vid != "" { print "vendorId: " vid; next }
      /^deviceId:/ && vid != "" { print "deviceId: " did; next }
      /^subVendorId:/ && vid != "" { print "subVendorId: " sv; next }
      /^subDeviceId:/ && vid != "" { print "subDeviceId: " sd; next }
      { print }' "$f" > "$t"; then cat "$t" > "$f"; KUDZU_MACS="$KUDZU_MACS $new"; KUDZU_DONE=$((KUDZU_DONE+1)); fi
  rm -f "$t"
  log "/etc/sysconfig/hwconf: the record of $name now describes this VM's card ($new${vid:+, $vid:$did}${drv:+, driver $drv}), so kudzu finds its list in order at the first start"
}
# kudzu_nics_rest: the network records left over (cards this VM does not
# have) are taken out; kudzu would take those cards' settings away.
kudzu_nics_rest() {
  local f="$R/etc/sysconfig/hwconf" n t
  [ -f "$f" ] && [ ! -L "$f" ] || return 0
  n=$(awk -v keep=" $KUDZU_MACS " '
      function flush() { if (net && (hw == "" || index(keep, " " hw " ") == 0)) c++; net = 0; hw = "" }
      /^-[[:space:]]*$/ { flush(); next }
      /^class: NETWORK/ { net = 1 }
      /^network\.hwaddr:/ { hw = tolower($2) }
      END { flush(); print c + 0 }' "$f" 2>/dev/null)
  if [ "${n:-0}" -gt 0 ]; then
    t=$(mktemp)
    if awk -v keep=" $KUDZU_MACS " '
        function flush() { if (rec != "" && !(net && (hw == "" || index(keep, " " hw " ") == 0))) printf "%s", rec; rec = ""; net = 0; hw = "" }
        /^-[[:space:]]*$/ { flush() }
        { rec = rec $0 "\n" }
        /^class: NETWORK/ { net = 1 }
        /^network\.hwaddr:/ { hw = tolower($2) }
        END { flush() }' "$f" > "$t"; then cat "$t" > "$f"; fi
    rm -f "$t"
    log "/etc/sysconfig/hwconf: $n network card record(s) of cards this VM does not have taken out (kudzu would take their settings away at the first start)"
  fi
  [ "$((KUDZU_DONE + ${n:-0}))" -gt 0 ] && fact nics change "/etc/sysconfig/hwconf: $KUDZU_DONE network card record(s) rewritten for this VM's card(s), ${n:-0} taken out"
  return 0
}
KUDZU_MACS=; KUDZU_DONE=0

# local_nic_id MAC: PCI vendor and device, and the subsystem's where it can
# be read ("8086 100e 1af4 1100"), of this VM's card with that address.
# Tests give HCIMIG_LOCAL_NIC_IDS="mac=vendor:device[:subvendor:subdevice] ...".
local_nic_id() {
  local p e
  if [ -n "${HCIMIG_LOCAL_NIC_IDS+x}" ]; then
    for e in $HCIMIG_LOCAL_NIC_IDS; do [ "${e%%=*}" = "$1" ] && { echo "${e#*=}" | tr ':' ' '; return; }; done
    return
  fi
  for p in /sys/class/net/*; do
    [ "$(cat "$p/address" 2>/dev/null)" = "$1" ] && [ -r "$p/device/vendor" ] && [ -r "$p/device/device" ] || continue
    printf '%s %s' "$(sed 's/^0x//' "$p/device/vendor")" "$(sed 's/^0x//' "$p/device/device")"
    [ -r "$p/device/subsystem_vendor" ] && [ -r "$p/device/subsystem_device" ] && printf ' %s %s' "$(sed 's/^0x//' "$p/device/subsystem_vendor")" "$(sed 's/^0x//' "$p/device/subsystem_device")"
    echo; return
  done
}
# display_drivers: which of the display adapters the platform offers every
# kernel this system starts by default has a driver for (modules.alias, or
# built in), as "vmware,qxl,std,cirrus" or a part of it; empty when none is
# found (an old system, whose X has drivers of its own). The platform's QXL
# is 1b36:0101 (HCI 6.12), which Linux' qxl driver does not name.
display_drivers() {
  local k name id mod d all out="" n
  all=$(boot_kernels)
  [ -n "$all" ] || return 0
  while read -r name id mod; do
    n=1
    for k in $all; do
      d="$R/lib/modules/$k"
      grep -qsiE "^alias pci:v0000$id" "$d/modules.alias" && continue
      grep -qsE "/($mod)\.ko" "$d/modules.builtin" && continue
      n=0; break
    done
    [ "$n" = 1 ] && out="$out,$name"
  done <<'DISPLAYS'
vmware 15ADd00000405 vmwgfx
qxl 1B36d00000101 qxl
std 1234d00001111 bochs|bochs-drm
cirrus 1013d000000B8 cirrus|cirrus-qemu
DISPLAYS
  printf '%s' "${out#,}"
}
# guest_driver_for VENDOR DEVICE: the driver this system's own kernels name
# for that PCI network card (modules.pcimap, or modules.alias), or nothing.
guest_driver_for() {
  local v d k m
  v=$(printf '%s' "$1" | tr A-F a-f); d=$(printf '%s' "$2" | tr A-F a-f)
  case "$v$d" in *[!0-9a-f]*|"") return ;; esac
  if [ "$v" = 1af4 ]; then
    # A VirtIO card: its PCI driver is virtio_pci, the card's own is virtio_net.
    [ -n "$(find "$R"/lib/modules/*/kernel -name 'virtio_net.*o*' -print -quit 2>/dev/null)" ] && echo virtio_net
    return
  fi
  for k in "$R"/lib/modules/*/; do
    m=$(awk -v v="0x0000$v" -v d="0x0000$d" 'tolower($2) == v && tolower($3) == d { print $1; exit }' "${k}modules.pcimap" 2>/dev/null)
    [ -n "$m" ] || m=$(awk -v p="pci:v0000${v}d0000${d}sv" '$1 == "alias" && index(tolower($2), p) == 1 { print $3; exit }' "${k}modules.alias" 2>/dev/null)
    [ -n "$m" ] && { printf '%s\n' "$m" | tr - _; return; }
  done
}

NICS_SKIP=; NICS_DONE=
fix_nics() {
  local n i name old new rules="$R/etc/udev/rules.d/70-hcimig-net.rules" body="" nics pinned="" moved=0 rule=write drv cur ids f fm fids
  NICS_SKIP=; NICS_DONE="interface names pinned to the new MAC addresses"
  local gnames cold; gnames=$(guest_nic_names | tr '\n' ' ')
  cold=$(jq -r '.machine.boot_image // false' "$JOB")
  nics=$(opt nics "")
  if [ -z "$nics" ] && [ "$(opt keep_mac 0)" = 1 ]; then
    nics=$(jq -c '[.machine.nics[] | {name:.name, old_mac:.mac, mac:.mac}]' "$JOB")
  fi
  if [ -z "$nics" ]; then
    # This script runs on the new VM itself, so its network cards ARE the
    # cards the migrated system will see: pair them with the source's cards
    # in order (first with first). Works the same for a VM the manager
    # created and for one a person created by hand.
    local mine; mine=$(local_macs | tr '\n' ' ')
    nics=$(jq -c --arg m "$mine" '($m | split(" ") | map(select(length > 0))) as $d
      | [(.machine.nics // []) | to_entries[] | select(.key < ($d | length)) | {name: .value.name, old_mac: .value.mac, mac: $d[.key]}]' "$JOB")
    # A card whose reported name the system's own settings do not know, on
    # a source that was read from outside, takes the next name those
    # settings do use: otherwise the settings would apply to no card and the
    # system would start without network.
    local have want
    have=$(echo "$mine" | wc -w); want=$(jq '(.machine.nics // []) | length' "$JOB")
    if [ "$want" = 0 ] && [ -n "${gnames// /}" ] && [ "$have" -gt 0 ]; then
      # The source reported no cards at all (an image file is sent; it has
      # none). The system's own settings say which names it uses: this VM's
      # cards take them, in order, or those settings would apply to no card.
      nics=$(jq -nc --arg m "$mine" --arg g "$gnames" '($m | split(" ") | map(select(length > 0))) as $d
        | ($g | split(" ") | map(select(length > 0))) as $G
        | [range(0; [($d | length), ($G | length)] | min) as $i | {name: $G[$i], old_mac: "", mac: $d[$i]}]')
      echo "$nics" | jq -r 'to_entries[] | "card \(.key + 1) of this VM takes the name \"\(.value.name)\" from the network settings of the system (the source reported no network cards)"' \
        | while IFS= read -r n; do log "NICs: $n"; fact nics name "$n"; done
      want=$have
    fi
    if [ "$want" = 0 ] && [ "$(jq -r '.machine.platform // ""' "$JOB")" = image ]; then
      # A disk image file has no cards to report: nothing to pair and
      # nothing to warn of (every image source ended with this one warning).
      log "NICs: this VM has $have network card(s); the source is a disk image file and reported none: the system's own network settings decide"
    else
      log "NICs: this VM has $have network card(s), the source had $want; paired in order"
      [ "$have" = "$want" ] || warn "NICs: the new VM has $have network card(s) and the source had $want: check the network settings of the migrated system"
    fi
  fi
  # The names: whichever way the cards were paired (in order, by the
  # manager's list, or with the same addresses), a name the system's own
  # settings do not know is not kept for a source read from outside.
  if [ -n "${gnames// /}" ]; then
    nics=$(echo "$nics" | jq -c --arg g "$gnames" --arg cold "$cold" '
      ($g | split(" ") | map(select(length > 0))) as $G
      | . as $n
      | ($G - [$n[].name]) as $free
      | reduce range(0; $n | length) as $i ({out: [], free: $free};
          $n[$i] as $c
          | (($c.name // "") | test("^[A-Za-z][A-Za-z0-9_.-]{0,14}$")) as $valid
          | if any($G[]; . == $c.name) then .out += [$c]
            elif (($valid | not) or $cold == "true") and (.free | length) > 0
              then .out += [$c + {name: .free[0], reported: $c.name}] | .free |= .[1:]
            else .out += [$c] end)
      | .out')
    echo "$nics" | jq -r 'to_entries[] | select(.value.reported != null) | "card \(.key + 1) is \"\(.value.name)\" in this system\u0027s own network settings (the source reported \"\(.value.reported)\")"' \
      | while IFS= read -r n; do log "NICs: $n"; fact nics name "$n"; done
  fi
  if [ -z "${gnames// /}" ] && [ "$(echo "$nics" | jq '[.[] | select((.name // "") | test("^[A-Za-z][A-Za-z0-9_.-]{0,14}$") | not)] | length')" != 0 ]; then
    # Seen on the lab: a source whose own netplan was "ethernets: {}". It
    # had no network before the migration either; say so instead of
    # leaving a silent "names pinned: none".
    log "NICs: this system's own network settings name no network card, and the source was read from outside: there is no name to keep. If it has no network after its start, it had no working network settings before the migration either (check its netplan / ifcfg / NetworkManager files)"
    fact nics name "the system's own settings name no card"
  fi
  KUDZU_MACS=; KUDZU_DONE=0
  n=$(echo "$nics" | jq 'length'); [ "$n" -gt 0 ] || { kudzu_nics_rest; NICS_SKIP="no network interfaces to pin"; return; }
  # With keep_mac the new VM gets the source's addresses: the files keep
  # what they have (said so, not "updated": the lab, 2026-12-05).
  local macs_word="updated to the new VM's MAC addresses"
  [ "$(opt keep_mac 0)" != 1 ] || { macs_word="left with the source's MAC addresses, which the new VM gets"; NICS_DONE="interface names pinned to the cards' MAC addresses (the source's, which the new VM gets)"; }
  # The naming rule is for a udev that understands it. A system without
  # udev (Red Hat / CentOS 3) or with one older than version 098 keeps the
  # names through its own settings files, which carry the card's address;
  # those are updated below either way.
  if [ ! -d "$R/etc/udev/rules.d" ]; then
    rule=none; NICS_DONE="the system's own settings files $macs_word (no udev in this system: no naming rule)"
    log "NICs: this system has no /etc/udev/rules.d: no naming rule is written; its own settings files keep the names"
  elif guest_udev_old; then
    rule=old; NICS_DONE="the system's own settings files $macs_word (udev older than 098: no naming rule)"
    log "NICs: this system's udev is older than version 098 and would not understand the naming rule: none is written; its own settings files keep the names"
    fact nics rule "not written: udev older than 098"
  fi
  for i in $(seq 0 $((n-1))); do
    name=$(echo "$nics" | jq -r ".[$i].name"); old=$(echo "$nics" | jq -r ".[$i].old_mac" | tr A-Z a-z); new=$(echo "$nics" | jq -r ".[$i].mac" | tr A-Z a-z)
    [ -n "$new" ] || continue
    # The source's address is not known (an image file): the system's own
    # settings may still tie the name to the old card's address (ifcfg
    # HWADDR, NetworkManager mac-address), which no card here has.
    [ "$old" != null ] && [ -n "$old" ] || old=$(guest_mac_for "$name")
    # Pin the name only when it is a real interface name of the guest. A VM
    # read through its platform (no agent inside) reports labels such as
    # "Network adapter 1": there only the address is updated below.
    if printf '%s' "$name" | grep -Eq '^[A-Za-z][A-Za-z0-9_.-]{0,14}$'; then
      if [ "$rule" = write ]; then
        body="$body"'SUBSYSTEM=="net", ACTION=="add", DRIVERS=="?*", ATTR{address}=="'"$new"'", ATTR{type}=="1", NAME="'"$name"'"'$'\n'
        pinned="$pinned $name=$new"
      fi
      # Systems that load a card's driver by its name ("alias eth0 e1000" in
      # modules.conf, Red Hat / CentOS 3; modprobe.conf, 4 and 5): the line
      # names the old card's driver. It gets the driver this system's own
      # kernel has for this VM's card; when none is found it is left as it is.
      # (With "same MAC addresses" on a platform that gives the card the
      # source's address only at the switch to its own disk, no card here
      # has that address yet: the card in the same place is the one.)
      ids=$(local_nic_id "$new"); drv=
      [ -n "$ids" ] || ids=$(local_nic_id "$(local_macs | sed -n "$((i+1))p")")
      # The card this system meets is the model the platform gives it at
      # the switch to its own disk, which may not be the one it copies
      # with (VirtIO while copying, e1000 for a system without the driver).
      fm=$(nic_final_model)
      if [ -n "$fm" ] && [ -n "$ids" ]; then
        set -- $ids; fids=$(nic_model_ids "$fm")
        [ "$(printf '%s %s' "$1" "$2" | tr A-F a-f)" = "$(echo "$fids" | cut -d' ' -f1-2)" ] || ids=$fids
      fi
      [ -n "$ids" ] && drv=$(guest_driver_for $ids)
      kudzu_nic "$name" "$old" "$new" "$ids" "$drv"
      for f in "$R/etc/modules.conf" "$R/etc/modprobe.conf"; do
        [ -f "$f" ] && [ ! -L "$f" ] || continue
        cur=$(awk -v n="$name" '$1 == "alias" && $2 == n { print $3; exit }' "$f")
        [ -n "$cur" ] || continue
        if [ -z "$drv" ]; then
          log "${f#$R}: \"alias $name $cur\" left as it is (no driver for this VM's card $ids found in this system's kernels: check it if the card does not come up)"
        elif [ "$cur" != "$drv" ]; then
          edit_inplace "$f" "s/^\(alias[[:space:]][[:space:]]*$name[[:space:]][[:space:]]*\)$cur[[:space:]]*$/\1$drv/"
          log "${f#$R}: alias $name $cur -> $drv (the driver for this VM's card)"; fact nics change "${f#$R}: alias $name $cur -> $drv"
        fi
      done
    fi
    if [ "$old" != "$new" ] && [ -n "$old" ]; then
      # The MAC changed: update every place the guest pinned the old one.
      # (The files under sysconfig/networking are what Red Hat's network
      # tool keeps beside network-scripts, as hard links or as copies.)
      for f in "$R"/etc/sysconfig/network-scripts/ifcfg-* "$R"/etc/sysconfig/network/ifcfg-* "$R"/etc/netplan/*.yaml \
               "$R"/etc/sysconfig/networking/devices/ifcfg-* "$R"/etc/sysconfig/networking/profiles/*/ifcfg-* \
               "$R"/etc/NetworkManager/system-connections/* "$R"/etc/network/interfaces "$R"/etc/network/interfaces.d/* \
               "$R"/etc/systemd/network/*; do
        [ -f "$f" ] && grep -qi "$old" "$f" && { edit_inplace "$f" "s/$old/$new/Ig"; log "${f#$R}: MAC $old -> $new"; fact nics change "${f#$R}: $old -> $new"; moved=$((moved+1)); }
      done
      if [ "$rule" = old ]; then
        # An old udev keeps its own list of names by address: the address
        # is updated there, in the form that udev understands.
        for f in "$R/etc/udev/rules.d/70-persistent-net.rules" "$R/etc/udev/rules.d/30-net_persistent_names.rules"; do
          [ -f "$f" ] && grep -qi "$old" "$f" && { edit_inplace "$f" "s/$old/$new/Ig"; log "${f#$R}: MAC $old -> $new"; fact nics change "${f#$R}: $old -> $new"; moved=$((moved+1)); }
        done
      fi
    fi
  done
  kudzu_nics_rest
  if [ "$rule" = write ]; then
    # Old persistent-net rules were generated for the old hardware.
    for f in "$R/etc/udev/rules.d/70-persistent-net.rules" "$R/etc/udev/rules.d/30-net_persistent_names.rules"; do
      [ -f "$f" ] && { : > "$f"; log "${f#$R}: cleared (replaced by 70-hcimig-net.rules)"; }
    done
    if [ -n "$body" ]; then
      printf '# written by hcimig: keep the interface names the system had before migration\n%s' "$body" > "$rules"
      label_like "$rules" "$R/etc/udev/rules.d"
    fi
    log "NICs: names pinned:${pinned:- none}; settings files updated to the new address: $moved"
  else
    # A rule of an earlier run of this script would be misread by this udev.
    [ -f "$rules" ] && grep -q 'written by hcimig' "$rules" && { rm -f "$rules"; log "${rules#$R}: removed (this system's udev would not understand it)"; }
    log "NICs: no naming rule for this system; settings files updated to the new address: $moved"
  fi
}

# Red Hat's own network service ("network", initscripts) waits five seconds
# for a card's link before it asks for an address by DHCP, and gives up for
# good when there is none ("failed; no link present. Check cable?"). On the
# lab (CentOS 6.6 on HCI, 2026-12-05, five runs) the card that HCI changes
# to VirtIO once its tools are installed had its link 8.1 to 8.5 s after the
# service asked, at the first start with that card: the VM stayed without
# an address until a person ran ifup. LINKDELAY is that system's own
# setting for this wait, and the wait ends as soon as the link is there
# (same lab: link after 8.5 s, then the address). Written only where the
# service knows the setting, only into the files of cards that get their
# address by DHCP at start, and never over a value that is already there.
# fix_linkdelay=0 leaves the files alone.
LINKDELAY_SECONDS=30
nic_linkdelay() {
  local nf="$R/etc/sysconfig/network-scripts/network-functions" f n=0
  [ "$(opt fix_linkdelay 1)" = 1 ] || { log "NICs: LINKDELAY not written (fix_linkdelay=0)"; return 0; }
  [ -f "$nf" ] || return 0   # no Red Hat network service here
  if ! grep -q 'LINKDELAY' "$nf"; then
    # The decision is in the record (asked for after the CentOS 3 run).
    fact nics linkdelay "not written: this system's network service does not know LINKDELAY (it has its own fixed wait for the link)"
    return 0
  fi
  for f in "$R"/etc/sysconfig/network-scripts/ifcfg-*; do
    [ -f "$f" ] && [ ! -L "$f" ] || continue
    case "${f##*/}" in ifcfg-lo|*.bak|*.orig|*.rpmsave|*.rpmnew|*~) continue ;; esac
    grep -qi "^[[:space:]]*BOOTPROTO=[\"']*\(dhcp\|bootp\)" "$f" || continue
    grep -qi "^[[:space:]]*ONBOOT=[\"']*no" "$f" && continue
    # Only a plain card. For a bonding master, a bridge and every card
    # with a fixed address the same setting is a plain sleep of that many
    # seconds at every start (ifup-eth of Red Hat 5 and 6, read on the lab).
    case "${f##*/}" in ifcfg-bond*|ifcfg-br*|ifcfg-team*|ifcfg-*:*) continue ;; esac
    grep -qi "^[[:space:]]*\(BONDING_OPTS\|BONDING_MASTER\|MASTER\|SLAVE\|BRIDGE\|TEAM_\|DEVICETYPE\)=\|^[[:space:]]*TYPE=[\"']*\(Bond\|Bridge\|Team\|Vlan\)" "$f" && continue
    grep -q '^[[:space:]]*LINKDELAY=' "$f" && { log "${f#$R}: LINKDELAY is set already, left as it is"; continue; }
    [ -z "$(tail -c1 "$f")" ] || echo >> "$f"
    printf '# added by hcimig: seconds to wait for the link of the card at start (the default of 5 was too short for a card changed on the new platform)\nLINKDELAY=%s\n' "$LINKDELAY_SECONDS" >> "$f"
    log "${f#$R}: LINKDELAY=$LINKDELAY_SECONDS added (the network service waits up to that long for the card's link before it asks for an address; it waited 5 s)"
    fact nics change "${f#$R}: LINKDELAY=$LINKDELAY_SECONDS added"
    n=$((n+1))
  done
  return 0
}
# END nics --------------------------------------------------------------------

# os_line ROOT: id|version|name of a Linux system (os-release, or the
# first line of an older release file), one line, no "|" inside.
os_line() {
  local r=$1 id="" ver="" name="" f
  if [ -f "$r/etc/os-release" ]; then
    id=$(sed -n 's/^ID=//p' "$r/etc/os-release" | head -1 | tr -d '"'"'"'')
    ver=$(sed -n 's/^VERSION_ID=//p' "$r/etc/os-release" | head -1 | tr -d '"'"'"'')
    name=$(sed -n 's/^PRETTY_NAME=//p' "$r/etc/os-release" | head -1 | tr -d '"'"'"'')
  fi
  if [ -z "$name" ]; then
    for f in redhat-release centos-release oracle-release SuSE-release alpine-release debian_version; do
      [ -f "$r/etc/$f" ] && { name="$f: $(head -1 "$r/etc/$f")"; break; }
    done
  fi
  printf '%s|%s|%s' "$id" "$ver" "$name" | tr -d '\r\n' | cut -c1-200
}
# win_os_line SOFTWARE-HIVE: product|build|edition of a Windows (the
# registry's own English names, whatever the language of the system). The
# manager sets the new VM's guest type from this name, and ProductName is
# not to be believed for the year: Windows 11 still says "Windows 10"
# there. Same rule as inventory.WindowsName (internal/inventory/winname.go)
# and probe-guest: keep them the same.
win_os_line() {
  local k='\Microsoft\Windows NT\CurrentVersion' p b e it n yr="" ed=""
  p=$(hivexget "$1" "$k" ProductName 2>/dev/null | tr -d '\r|')
  b=$(hivexget "$1" "$k" CurrentBuildNumber 2>/dev/null | tr -d '\r|')
  e=$(hivexget "$1" "$k" EditionID 2>/dev/null | tr -d '\r|')
  it=$(hivexget "$1" "$k" InstallationType 2>/dev/null | tr -d '\r|')
  n=$(printf '%s' "$b" | tr -dc '0-9'); n=${n:-0}
  case "$it" in
    *[Ss]erver*)
      if [ "$n" -ge 26100 ]; then yr=2025; elif [ "$n" -ge 20348 ]; then yr=2022
      elif [ "$n" -eq 17763 ]; then yr=2019; elif [ "$n" -eq 14393 ]; then yr=2016; fi
      if [ -n "$yr" ]; then
        case "$p" in *"Windows Server"*) ed=$(printf '%s' "$p" | sed -E 's/^(Microsoft )?Windows Server( [0-9]{4}( R2)?)?//') ;; esac
        p="Windows Server $yr$ed"
      fi ;;
    *) case "$p" in "Windows 10"*) [ "$n" -ge 22000 ] && p="Windows 11${p#Windows 10}" ;; esac ;;
  esac
  printf '%s|%s|%s' "$p" "$b" "$e" | tr -d '\n' | cut -c1-200
}

# BEGIN fstabopts
# fstab_subvol FSTYPE OPTIONS: the subvolume options of a Btrfs fstab line
# ("subvol=@var", "subvolid=258"), comma-joined, or nothing. Without them a
# mount of the same device gives the DEFAULT subvolume: /var or /boot kept
# as a subvolume of their own (openSUSE and SLES do that) would show the
# root's content instead of theirs, and the adaptation would work on that.
fstab_subvol() {
  local o="" x
  [ "$1" = btrfs ] || return 0
  for x in $(printf '%s' "$2" | tr ',' ' '); do
    case "$x" in subvol=*|subvolid=*) o="$o${o:+,}$x" ;; esac
  done
  printf '%s' "$o"
}
# END fstabopts

# BEGIN selinux ------------------------------------------------------------------
# The guest's programs that ran here (a package removal, VMware's own
# uninstaller, the tool that makes the ramdisk) wrote files without a SELinux
# label: labels are given by the running kernel, and the boot image's has no
# SELinux. In the new VM such a file is "unlabeled", and a service SELinux
# confines may not read it. Seen on a CentOS 7 on the lab (2026-12-14): the
# uninstaller had ldconfig write /etc/ld.so.cache, and postfix did not start
# any more (a library "not found"). So every file that was made or changed
# here and has no label gets the one the guest's own policy names for it
# (its matchpathcon, which only answers), or, where that cannot be asked or
# names none, the label of its folder, as a running SELinux would have done.
SEL_MARK=""
selinux_mark() { SEL_MARK=$(mktemp) || SEL_MARK=""; }
sel_label() { getfattr -h -n security.selinux --only-values "$1" 2>/dev/null | tr -d '\0'; } # FILE
SEL_LABEL_RE='^[A-Za-z0-9_.-]+:[A-Za-z0-9_.-]+:[A-Za-z0-9_.-]+(:[A-Za-z0-9_.,:-]+)?$'
selinux_labels() { # ROOT
  local root=$1 mode d p l n=0 bad=0 rc dirs=() files=() asked=""
  [ -n "$SEL_MARK" ] && [ -e "$SEL_MARK" ] || return 0
  # A guest that labels its files: SELinux is not switched off in its
  # settings, and /etc itself carries a label.
  mode=$(sed -n 's/^[[:space:]]*SELINUX=[[:space:]]*\([a-z]*\).*/\1/p' "$root/etc/selinux/config" 2>/dev/null | tail -n 1)
  if [ -z "$mode" ] || [ "$mode" = disabled ] || [ -z "$(sel_label "$root/etc")" ]; then rm -f "$SEL_MARK"; SEL_MARK=""; return 0; fi
  for d in etc usr boot opt root tmp var lib lib64 bin sbin; do
    [ -d "$root/$d" ] && [ ! -L "$root/$d" ] && dirs+=("$root/$d")
  done
  # The folders that may hold millions of files of the machine's own work
  # are not walked: nothing that runs here writes there.
  while IFS= read -r -d '' p; do
    case "$p" in *$'\n'*) continue ;; esac
    [ -n "$(sel_label "$p")" ] || files+=("$p")
  done < <(timeout 300 find "${dirs[@]}" \( -path "$root/var/lib/docker" -o -path "$root/var/lib/containers" -o -path "$root/var/lib/kubelet" \
      -o -path "$root/var/www" -o -path "$root/var/spool" -o -path "$root/var/lib/mysql" -o -path "$root/var/lib/pgsql" -o -path "$root/var/lib/libvirt/images" \) -prune \
      -o \( -type f -o -type d -o -type l \) -cnewer "$SEL_MARK" -print0 2>/dev/null)
  rm -f "$SEL_MARK"; SEL_MARK=""
  [ ${#files[@]} -gt 0 ] || { fact selinux files_without_label 0; return 0; }
  # Folders before what is in them: a file may take its folder's label.
  while IFS= read -r p; do
    l=$(guest_run 30 matchpathcon -n "${p#"$root"}" 2>/dev/null | head -n 1)
    if printf '%s\n' "$l" | grep -qE "$SEL_LABEL_RE"; then asked=1; else l=$(sel_label "${p%/*}"); fi
    if [ -n "$l" ] && setfattr -h -n security.selinux -v "$l" "$p" 2>/dev/null && [ "$(sel_label "$p")" = "$l" ]; then n=$((n+1)); else bad=$((bad+1)); fi
  done < <(printf '%s\n' "${files[@]}" | head -n 2000 | sort)
  [ ${#files[@]} -le 2000 ] || bad=$((bad + ${#files[@]} - 2000))
  log "SELinux: $n file(s) written here got their label ($([ -n "$asked" ] && echo "named by the system's own policy" || echo "from their folder"))"
  fact selinux labelled "$n"
  if [ "$bad" -gt 0 ]; then
    warn "SELinux: $bad file(s) written here have no label and it could not be set: if a service does not start on the new VM, run 'restorecon -R /etc /usr /var /boot' there"
  fi
}
# END selinux

fix_linux_root() { # device [mount options]
  local dev=$1 mopts=${2:-} spec mp fstype rest d bl sub
  mark mount start
  mount ${mopts:+-o "$mopts"} "$dev" "$R" 2>/dev/null || { warn "cannot mount Linux root $dev read-write"; mark mount fail "cannot mount Linux root $dev read-write"; return; }
  # The name as os-release gives it, or (systems before os-release, such
  # as RHEL/CentOS 3 to 6) the first line of the release file.
  local osname; osname=$(os_line "$R" | cut -d'|' -f3-); [ -n "$osname" ] || osname="unknown distribution"
  log "Linux root on $dev: $osname"
  fact mount os linux
  fact mount root "$dev${mopts:+ ($mopts)}"
  fact mount distro "$osname"
  # One fixed line for the manager's per-system results (os-results.jsonl).
  log "RESULT os=linux|$(os_line "$R")"
  ga_linux "$R"   # read only: the addresses in its settings (guestaddrs)
  # Old-hardware names in fstab must be understood before fstab is followed.
  CUR=mount; guess_aliases "$(FSTAB_FILES)"
  # Mount what the chroot needs, following the guest's own fstab, and
  # /usr/local where it is a volume of its own (SLES and openSUSE keep it as
  # a Btrfs subvolume): the copy of the hcimig agent is in /usr/local/sbin,
  # and it stayed on a SLES 15 for that reason (the lab, 2026-12-15). Not
  # needed to start the system, so one that is not found here (a network
  # share) is a line in the record and no warning.
  local with=""
  while read -r spec mp fstype rest; do
    case "$spec" in \#*|"") continue ;; esac
    case "$mp" in /boot|/boot/efi|/efi|/usr|/usr/local|/var) ;; *) continue ;; esac
    d=$(resolve_spec "$spec")
    if [ "$mp" = /usr/local ] && { [ -z "$d" ] || [ ! -b "$d" ]; }; then log "fstab: $spec for /usr/local is not on these disks, not opened"; continue; fi
    [ -n "$d" ] && [ -b "$d" ] || { warn "fstab: cannot find $spec for $mp"; continue; }
    sub=$(fstab_subvol "$fstype" "${rest%%[[:space:]]*}")
    mkdir -p "$R$mp"; if mount ${sub:+-o "$sub"} "$d" "$R$mp" 2>/dev/null; then with="$with${with:+, }$mp${sub:+ ($sub)}"; else warn "cannot mount $d on $mp${sub:+ ($sub)}"; fi
  done < <(awk '$2=="/boot"||$2=="/usr"||$2=="/var"{print} $2=="/boot/efi"||$2=="/efi"||$2=="/usr/local"{e=e"\n"$0} END{print e}' "$R/etc/fstab" 2>/dev/null)
  for m in dev proc sys; do mount --bind "/$m" "$R/$m" 2>/dev/null; done
  mount --bind /dev/pts "$R/dev/pts" 2>/dev/null
  [ -d "$R/run" ] && mount -t tmpfs tmpfs "$R/run" 2>/dev/null
  fact mount fstab_mounts "$(awk '$1!~/^#/ && NF>=2 {printf "%s %s %s; ", $1, $2, $3}' "$R/etc/fstab" 2>/dev/null)"
  bl=unknown
  { [ -f "$R/boot/grub/menu.lst" ] || [ -f "$R/boot/grub/grub.conf" ]; } && bl=grub-legacy
  { [ -f "$R/boot/grub2/grub.cfg" ] || [ -f "$R/boot/grub/grub.cfg" ]; } && bl=grub2
  ls "$R"/boot/loader/entries/*.conf >/dev/null 2>&1 && bl="$bl+bls-entries"
  [ -f "$R/boot/extlinux/extlinux.conf" ] && bl="$bl+extlinux"
  ls "$R"/boot/efi/EFI/*/grub*.cfg >/dev/null 2>&1 && bl="$bl+efi-grub.cfg"
  fact mount bootloader "$bl"
  if [ -n "$with" ]; then
    mark mount ok "Linux root $dev mounted with $with as the guest's fstab says"
  else
    mark mount ok "Linux root $dev mounted (its fstab has no separate /boot, /usr or /var)"
  fi

  if [ "$ADAPT" != 1 ]; then
    # Left as it is: opened only to take hcimig's own agent out of the copy.
    log "Linux system on $dev: left as it is (adapt=0); only the copy of the hcimig agent is removed"
    agent_cleanup "$R" linux
    AS_IS_LEFT=$((AS_IS_LEFT+1))
    umount_root
    return
  fi
  selinux_mark
  plain_md_names "$R"  # before its ARRAY lines are commented out
  plain_md_conf "$R"   # before the ramdisk is made again: it carries a copy of mdadm.conf
  plain_md_monitor "$R"
  # The old platform's tools, before the ramdisk is made again.
  linux_old_tools "$R"
  mark initramfs start
  rebuild_initramfs
  fact initramfs tool "$INITRD_TOOL"
  if [ "$INITRD_OK" = 1 ]; then log "RESULT initramfs=$INITRD_TOOL ok"; else log "RESULT initramfs=$INITRD_TOOL failed"; fi
  if [ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 0 ]; then mark initramfs ok "ramdisks kept: all $INITRD_KEPT need nothing more to find the disk of the new hardware"
  elif [ "$INITRD_OK" = 1 ]; then mark initramfs ok "initramfs rebuilt with $INITRD_TOOL ($INITRD_REBUILT rebuilt, $INITRD_KEPT kept)"; else mark initramfs fail "initramfs was NOT rebuilt (tool: $INITRD_TOOL); see the WARN lines"; fi
  if [ "$(opt fix_names 1)" = 1 ]; then
    CUR=grub; guess_aliases "$(BOOT_FILES)"   # /boot is mounted now: the boot loader may use such names too
    NAMES_CHANGED=0; mark fstab start; fix_device_names fstab "$(FSTAB_FILES)"; mark fstab ok "$NAMES_CHANGED file(s) changed to names that fit the new hardware"
    NAMES_CHANGED=0; mark grub start;  fix_device_names grub "$(BOOT_FILES)"; xen_menu; mark grub ok "$NAMES_CHANGED boot loader file(s) changed to names that fit the new hardware"
  else
    mark fstab skip "fix_names=0"; mark grub skip "fix_names=0"
  fi
  plain_md_check "$R"
  check_virtio
  # One fixed line the manager looks for (it only gets this script's log).
  if [ "$VIRTIO_OK" = 1 ]; then log "RESULT virtio=yes (the guest can start from a VirtIO disk)"; else log "RESULT virtio=no (the disk stays on IDE)"; fi
  check_virtio_net
  if [ "$VIRTIO_NET_OK" = 1 ]; then log "RESULT virtio_net=yes ($VIRTIO_NET_WHY)"; else log "RESULT virtio_net=no ($VIRTIO_NET_WHY; the network cards stay e1000)"; fi
  log "RESULT display=$(display_drivers) (display adapters the kernel that starts has a driver for)"
  mark nics start
  fix_nics
  nic_linkdelay
  ca_linux
  if [ -n "$NICS_SKIP" ]; then mark nics skip "$NICS_SKIP"; else mark nics ok "$NICS_DONE"; fi
  # The platform's tools, installed by themselves at the first start.
  tools_firstboot_linux "$R"
  selinux_labels "$R"   # the last step that may run a program of the guest
  agent_cleanup "$R" linux
  LINUX_DONE=1
  umount_root
}

# --------------------------------------------------------------------------
# Windows: make the inbox IDE/AHCI drivers start at boot. They exist in every
# Windows release, so no driver package and no version table is needed. With
# them the disk is reachable on first boot; Sangfor's guest tools can then
# install the virtio drivers from inside Windows.
ci() { # case-insensitive path lookup under a mount: ci /mnt Windows System32 config
  local p=$1 n e; shift
  for n in "$@"; do
    e=$(find "$p" -maxdepth 1 -iname "$n" -print -quit 2>/dev/null); [ -n "$e" ] || return 1; p=$e
  done
  echo "$p"
}

# BEGIN winvirtio --------------------------------------------------------------
# Windows on a VirtIO disk from its first start on the new platform.
#
# Windows finds its boot disk only through a driver that is already inside
# it and registered as a boot driver. The platform's own tools image has the
# driver (HCI: VMOptimizationTools.iso, loaded into the VM as a second CD
# drive; folders viostor/<Windows version>/<amd64|x86>/). When that image is
# there, the driver for this Windows version is copied in and registered
# offline, the way virt-v2v does it. When the system already has the driver
# (the tools were installed before the migration) it is only made a boot
# driver. Without either, the system stays on emulated IDE.
#
# HCIMIG_TOOLS_DIR names an already mounted tools image (tests).
TOOLS_MNT=/mnt/hcimig-tools
TOOLS_STAGE=${HCIMIG_TOOLS_STAGE:-/var/lib/hcimig-tools-stage}
tools_dir() {
  if [ -n "${HCIMIG_TOOLS_DIR+x}" ]; then [ -d "$HCIMIG_TOOLS_DIR/viostor" ] && echo "$HCIMIG_TOOLS_DIR"; return; fi
  # The copy taken when the platform loaded the image (stage-tools): the
  # platform takes the image out of the drive again long before a long
  # final pass is over.
  [ -d "$TOOLS_STAGE/viostor" ] && { echo "$TOOLS_STAGE"; return; }
  mountpoint -q "$TOOLS_MNT" 2>/dev/null && [ -d "$TOOLS_MNT/viostor" ] && { echo "$TOOLS_MNT"; return; }
  local d
  mkdir -p "$TOOLS_MNT"
  for d in /dev/sr[0-9]*; do
    [ -b "$d" ] || continue
    [ "$(blkid -o value -s LABEL "$d" 2>/dev/null)" = HCIMIG ] && continue   # this image's own medium
    mount -o ro "$d" "$TOOLS_MNT" 2>/dev/null || continue
    [ -d "$TOOLS_MNT/viostor" ] && { echo "$TOOLS_MNT"; return; }
    umount "$TOOLS_MNT" 2>/dev/null
  done
}

# utf16hex TEXT: the bytes of TEXT as UTF-16LE, "xx,xx,...", for .reg files.
utf16hex() { printf '%s' "$1" | iconv -f UTF-8 -t UTF-16LE | od -An -v -tx1 | tr -s ' \n' ',' | sed 's/^,//; s/,$//'; }

# win_driver_folder HAS_DRIVERDATABASE VERSION: the tools image's folder for
# a Windows version ("10.0", "6.3", "6.1", "6.0", "5.2", "5.1").
win_driver_folder() {
  case "$2" in
    10.*) echo Win10 ;; 6.2|6.3) echo Win8 ;; 6.1) echo Win7 ;; 6.0) echo Wlh ;; 5.2) echo Wnet ;; 5.1) echo WXp ;;
    *) [ "$1" = 1 ] && echo Win10 || echo "" ;;
  esac
}

# regchain ROOT A B C: the key ROOT\A\B\C with every level above it. The
# merge tool creates a key only when its parent exists, so each level is
# named (naming a key that is there changes nothing).
regchain() {
  local k=$1 p; shift
  for p in "$@"; do k="$k\\$p"; printf '[%s]\r\n\r\n' "$k"; done
}

# win_virtio_reg CS DDB: registry lines that make viostor a boot driver.
# DDB=1: the hive has \DriverDatabase (Windows 8 and later); 0: older
# systems use the critical device database.
win_virtio_reg() {
  local cs=$1 ddb=$2 id p pk='viostor.inf_hcimig' cf='viostor_conf' K='HKEY_LOCAL_MACHINE\SYSTEM'
  regchain "$K" "$cs" Services viostor
  printf '[%s\\%s\\Services\\viostor]\r\n"Type"=dword:00000001\r\n"Start"=dword:00000000\r\n"ErrorControl"=dword:00000001\r\n"Group"="SCSI miniport"\r\n"ImagePath"=hex(2):%s,00,00\r\n\r\n' \
    "$K" "$cs" "$(utf16hex 'system32\drivers\viostor.sys')"
  printf '[%s\\%s\\Services\\viostor\\Parameters]\r\n"BusType"=dword:00000001\r\n\r\n' "$K" "$cs"
  printf '[%s\\%s\\Services\\viostor\\Parameters\\PnpInterface]\r\n"5"=dword:00000001\r\n\r\n' "$K" "$cs"
  if [ "$ddb" = 1 ]; then
    regchain "$K" DriverDatabase DriverInfFiles viostor.inf
    printf '[%s\\DriverDatabase\\DriverInfFiles\\viostor.inf]\r\n@=hex(7):%s,00,00,00,00\r\n"Active"="%s"\r\n"Configurations"=hex(7):%s,00,00,00,00\r\n\r\n' \
      "$K" "$(utf16hex "$pk")" "$pk" "$(utf16hex "$cf")"
    regchain "$K" DriverDatabase DriverPackages "$pk"
    printf '[%s\\DriverDatabase\\DriverPackages\\%s]\r\n"Version"=hex:00,ff,09,00,00,00,00,00,7b,e9,36,4d,25,e3,ce,11,bf,c1,08,00,2b,e1,03,18,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00,00\r\n\r\n' "$K" "$pk"
    regchain "$K\\DriverDatabase\\DriverPackages\\$pk" Configurations "$cf"
    printf '[%s\\DriverDatabase\\DriverPackages\\%s\\Configurations\\%s]\r\n"ConfigFlags"=dword:00000000\r\n"Service"="viostor"\r\n\r\n' "$K" "$pk" "$cf"
    regchain "$K\\DriverDatabase\\DriverPackages\\$pk" Descriptors PCI
    regchain "$K\\DriverDatabase" DeviceIds PCI
    for id in 'VEN_1AF4&DEV_1001&SUBSYS_00021AF4&REV_00' 'VEN_1AF4&DEV_1042&SUBSYS_11001AF4&REV_01'; do
      printf '[%s\\DriverDatabase\\DeviceIds\\PCI\\%s]\r\n"viostor.inf"=hex:01,ff,00,00\r\n\r\n' "$K" "$id"
      printf '[%s\\DriverDatabase\\DriverPackages\\%s\\Descriptors\\PCI\\%s]\r\n"Configuration"="%s"\r\n\r\n' "$K" "$pk" "$id" "$cf"
    done
  else
    regchain "$K" "$cs" Control CriticalDeviceDatabase
    for id in 'pci#ven_1af4&dev_1001&subsys_00021af4&rev_00' 'pci#ven_1af4&dev_1001' 'pci#ven_1af4&dev_1042&subsys_11001af4&rev_01' 'pci#ven_1af4&dev_1042'; do
      printf '[%s\\%s\\Control\\CriticalDeviceDatabase\\%s]\r\n"Service"="viostor"\r\n"ClassGUID"="{4D36E97B-E325-11CE-BFC1-08002BE10318}"\r\n\r\n' "$K" "$cs" "$id"
    done
  fi
}

# win_virtio ROOT SYSTEMHIVE CS REGFILE: prepare the Windows in ROOT for a
# VirtIO disk. Appends to REGFILE (merged by the caller with the rest) and
# sets WIN_VIRTIO to "", "present" (driver was in the system) or "injected",
# and WIN_VIRTIO_WHY to the reason when it stays empty.
WIN_VIRTIO=""; WIN_VIRTIO_WHY=""
win_virtio() {
  local root=$1 hive=$2 cs=$3 reg=$4 tools ddb=0 ver="" arch=x86 folder src sw drv dst d f have_sys=0 have_svc=0
  WIN_VIRTIO=""; WIN_VIRTIO_WHY=""
  hivexsh "$hive" <<<'cd \DriverDatabase' >/dev/null 2>&1 && ddb=1
  drv=$(ci "$root" Windows System32 drivers) || drv=$(ci "$root" WINNT System32 drivers) || { WIN_VIRTIO_WHY="no System32\\drivers folder"; return; }
  ci "$drv" viostor.sys >/dev/null && have_sys=1
  hivexget "$hive" "\\$cs\\Services\\viostor" Start >/dev/null 2>&1 && have_svc=1
  if [ "$have_sys" = 1 ] && [ "$have_svc" = 1 ]; then
    # Installed by the platform's tools before the migration: the caller
    # has already made the service a boot driver.
    WIN_VIRTIO=present
    log "Windows: the VirtIO disk driver (viostor) is already installed in this system"
    fact registry virtio "driver already in the system"
    return
  fi
  tools=$(tools_dir)
  if [ -z "$tools" ]; then
    WIN_VIRTIO_WHY="no VirtIO disk driver in this Windows and no tools image in a CD drive of this VM (on HCI: load vmTools into the VM before cutover)"
    return
  fi
  sw=$(ci "$(dirname "$hive")" SOFTWARE) && ver=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentVersion 2>/dev/null | tr -d '\r' | head -1)
  # Windows 10 and later still say "6.3" there and add a separate number.
  [ -n "$sw" ] && hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentMajorVersionNumber >/dev/null 2>&1 && ver=10.0
  ci "$root" Windows SysWOW64 >/dev/null && arch=amd64
  folder=$(win_driver_folder "$ddb" "$ver")
  src=""
  [ -n "$folder" ] && src=$(ci "$tools" viostor "$folder" "$arch")
  if [ -z "$src" ] || ! ci "$src" viostor.sys >/dev/null; then
    WIN_VIRTIO_WHY="the tools image has no VirtIO disk driver for this Windows (version ${ver:-unknown}, $arch)"
    return
  fi
  cp -f "$(ci "$src" viostor.sys)" "$drv/viostor.sys" || { WIN_VIRTIO_WHY="could not copy viostor.sys into the system"; return; }
  # The other VirtIO drivers go next to it, where Windows looks for drivers
  # when it meets new hardware (DevicePath, set by the caller): the complete
  # driver package is then installed by Windows itself at its first start.
  dst="$(dirname "$(dirname "$drv")")/Drivers/hcimig-virtio"
  for d in viostor vioscsi netkvm balloon vioserial; do
    f=$(ci "$tools" "$d" "$folder" "$arch") || continue
    mkdir -p "$dst/$d" && cp -f "$f"/* "$dst/$d/" 2>/dev/null
  done
  # Windows before Vista has no driver of its own for the platform's USB 3.0
  # controller (PCI 1033:0194), and the tools are not installed there by
  # hcimig. The tools image carries the maker's driver for it (one folder
  # for every Windows; it names that device and is signed by Microsoft), so
  # it goes next to the others and Windows installs it by itself.
  case "$ver" in
    5.*) f=$(ci "$tools" nusb3 "$arch") && ci "$f" nusb3xhc.inf >/dev/null && mkdir -p "$dst/nusb3" && cp -f "$f"/* "$dst/nusb3/" 2>/dev/null &&
           log "Windows: USB 3.0 controller driver (nusb3, $arch) copied from the tools image; Windows installs it at its first start" ;;
  esac
  win_virtio_reg "$cs" "$ddb" >> "$reg"
  WIN_VIRTIO=injected
  log "Windows: VirtIO disk driver (viostor, $folder/$arch) copied from the tools image and registered as a boot driver"
  fact registry virtio "driver injected from the tools image ($folder/$arch)"
}

# win_virtio_net ROOT SYSTEMHIVE CS: can this Windows use a VirtIO network
# card (netkvm)? The new VM has VirtIO cards while the boot image copies;
# at the switch to its own disk the platform gives it VirtIO cards only
# when this says yes, else e1000 (Windows has a driver of its own for it).
# Sets WIN_NETKVM to:
#   present  the driver is installed in the system (netkvm.sys and its
#            service: the platform's tools were installed before);
#   staged   the driver package for this Windows version is in
#            %SystemRoot%\Drivers\hcimig-virtio\netkvm (copied by win_virtio,
#            or here from the tools image) and the one-time first-start
#            script installs it with pnputil before it gives back the fixed
#            network settings (NETKVM_SCHEDULED; Windows also finds it there
#            by itself, DevicePath). Never on a Windows before Vista /
#            Server 2008: no pnputil there, and the platform's drivers are
#            not installed unattended on it (see tools_firstboot_windows);
#   ""       no: WIN_NETKVM_WHY says why; the cards become e1000, or
#            rtl8139 (win_own_card).
WIN_NETKVM=""; WIN_NETKVM_WHY=""; NETKVM_SCHEDULED=""
WIN_CARD=""; WIN_CARD_RESULT="RESULT nic_model=rtl8139 (this Windows has a driver of its own for that card and none for the e1000)"
win_virtio_net() {
  local root=$1 hive=$2 cs=$3 win drv sw ver="" bld="" arch=x86 ddb=0 folder tools src dst
  WIN_NETKVM=""; WIN_NETKVM_WHY=""; NETKVM_SCHEDULED=""
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || { WIN_NETKVM_WHY="no Windows folder"; return; }
  drv=$(ci "$win" System32 drivers) || { WIN_NETKVM_WHY="no System32\\drivers folder"; return; }
  if ci "$drv" netkvm.sys >/dev/null && hivexget "$hive" "\\$cs\\Services\\netkvm" Start >/dev/null 2>&1; then
    WIN_NETKVM=present
    log "Windows: the VirtIO network driver (netkvm) is already installed in this system"
    fact registry virtio_net "driver already in the system"
    return
  fi
  sw=$(ci "$(dirname "$hive")" SOFTWARE) && {
    ver=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentVersion 2>/dev/null | tr -d '\r' | head -1)
    bld=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
    hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentMajorVersionNumber >/dev/null 2>&1 && ver=10.0
  }
  case "$ver" in 5.*) bld=${bld:-2600} ;; esac
  # Before Vista a certificate added to the trusted publishers is not
  # enough for a network card. inf\certclas.inf lists the device classes
  # for which Windows wants Microsoft's own signature; Net is on it, System
  # is not. Server 2003 R2 SP2 on the lab (2026-12-15), certificates added:
  # the balloon and serial drivers (System) went in by themselves, netkvm
  # (Net), same signer, was "blocked (server install)", 0x800b0109. XP SP3
  # the same (0x800b0110): its wizard installs it, and the card works, only
  # after a person at the screen chooses "Continue Anyway". A
  # VirtIO card there is a VM without a network. Lowering the driver
  # signing policy of somebody's Windows is not ours to do.
  if [ -n "$bld" ] && [ "$bld" -lt 6000 ]; then
    WIN_NETKVM_WHY="Windows older than Vista / Server 2008 (build $bld): it installs a network driver by itself only with Microsoft's own signature, which the platform's driver does not have"
    return
  fi
  hivexsh "$hive" <<<'cd \DriverDatabase' >/dev/null 2>&1 && ddb=1
  ci "$root" Windows SysWOW64 >/dev/null && arch=amd64
  folder=$(win_driver_folder "$ddb" "$ver")
  dst="$win/Drivers/hcimig-virtio/netkvm"
  if ! ci "$dst" netkvm.inf >/dev/null 2>&1; then
    tools=$(tools_dir)
    src=""
    [ -n "$tools" ] && [ -n "$folder" ] && src=$(ci "$tools" netkvm "$folder" "$arch")
    if [ -z "$src" ] || ! ci "$src" netkvm.inf >/dev/null || ! ci "$src" netkvm.sys >/dev/null; then
      if [ -z "$tools" ]; then
        WIN_NETKVM_WHY="no VirtIO network driver in this Windows and no tools image in a CD drive of this VM"
      else
        WIN_NETKVM_WHY="the tools image has no VirtIO network driver for this Windows (version ${ver:-unknown}, $arch)"
      fi
      return
    fi
    mkdir -p "$dst" && cp -f "$src"/* "$dst/" 2>/dev/null
    ci "$dst" netkvm.inf >/dev/null 2>&1 || { WIN_NETKVM_WHY="could not copy the VirtIO network driver into the system"; return; }
    log "Windows: VirtIO network driver package (netkvm, $folder/$arch) copied from the tools image"
  fi
  WIN_NETKVM=staged; NETKVM_SCHEDULED=1
  log "Windows: the VirtIO network driver (netkvm) is installed at the first start, before the network settings are given back"
  fact registry virtio_net "driver package in the system, installed at the first start"
}

# win_own_card ROOT: the card for a Windows that gets no VirtIO one: e1000,
# unless none of its driver descriptions (Windows\inf, its own and those a
# vendor added) knows that card and one knows the RTL8139. Windows XP is
# such a system: with an e1000 it stood without any network (the lab,
# 2026-12-15). Windows 8 and later know no RTL8139, so they never get one.
win_own_card() {
  local inf f e1000= rtl=
  inf=$(ci "$1" Windows inf) || inf=$(ci "$1" WINNT inf) || { echo e1000; return; }
  for f in "$inf"/*; do
    case "$f" in *.[iI][nN][fF]) ;; *) continue ;; esac
    # Some are written in UTF-16: the zero bytes go before the search.
    case "$(tr -d '\000' < "$f" 2>/dev/null | grep -aoiE 'VEN_(8086&DEV_100E|10EC&DEV_8139)' | tr a-z A-Z | sort -u | tr '\n' ' ')" in
      *100E*) e1000=1; break ;;
      *8139*) rtl=1 ;;
    esac
  done
  if [ -z "$e1000" ] && [ -n "$rtl" ]; then echo rtl8139; else echo e1000; fi
}

# win_device_path SOFTWAREHIVE: let Windows find the copied driver packages.
win_device_path() {
  local sw=$1 reg cur
  cur=$(hivexget "$sw" '\Microsoft\Windows\CurrentVersion' DevicePath 2>/dev/null | tr -d '\r' | head -1)
  case "$cur" in *hcimig-virtio*) return 0 ;; esac
  [ -n "$cur" ] || cur='%SystemRoot%\inf'
  cur="$cur;%SystemRoot%\\Drivers\\hcimig-virtio\\viostor;%SystemRoot%\\Drivers\\hcimig-virtio\\vioscsi;%SystemRoot%\\Drivers\\hcimig-virtio\\netkvm;%SystemRoot%\\Drivers\\hcimig-virtio\\balloon;%SystemRoot%\\Drivers\\hcimig-virtio\\vioserial"
  # sw is <Windows>/System32/config/SOFTWARE.
  [ -d "$(dirname "$(dirname "$(dirname "$sw")")")/Drivers/hcimig-virtio/nusb3" ] && cur="$cur;%SystemRoot%\\Drivers\\hcimig-virtio\\nusb3"
  reg=$(mktemp)
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion]\r\n"DevicePath"=hex(2):%s,00,00\r\n\r\n' "$(utf16hex "$cur")" > "$reg"
  cp -f "$sw" "$sw.hcimig-bak"
  if hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$sw" "$reg" 2>/tmp/hivex-sw.log; then rm -f "$reg" "$sw.hcimig-bak"; return 0; fi
  cp -f "$sw.hcimig-bak" "$sw"; rm -f "$reg" "$sw.hcimig-bak"
  return 1
}

# win_trust_drivers SOFTWAREHIVE: let a Windows before 10 / Server 2016
# install the platform's drivers that were copied in.
#
# Such a Windows installs a driver by itself only when it can check the
# signature of its catalogue. The platform's drivers for these systems are
# signed by the platform's maker with a certificate from a public authority
# whose root an old Windows without root updates does not have. Seen on a
# real Windows Server 2003 R2 SP2 (the lab, 2026-12-06), its own setup log:
# the serial driver was found where it had been copied and then "blocked
# (server install) ... A certificate chain could not be built to a trusted
# root authority"; Windows went on asking for it at every sign-in.
# The tools image carries the three certificates for exactly this (its
# folder cert, with Microsoft's tool for adding roots): the root, the
# authority between, and the maker's own. They are put where the platform's
# own installer puts them: Trusted Root Certification Authorities,
# Intermediate Certification Authorities and Trusted Publishers of the
# machine. The root is added only when it is the one expected, by its
# fingerprint (DigiCert Assured ID Root CA, which every Windows that gets
# root updates trusts already); with another root nothing is added.
# Windows Vista to 8.1 / Server 2008 to 2012 R2 need them too, and one more
# root. Seen on a real Windows 7 SP1 (the lab, 2026-12-15): the first start
# gave it the network driver with pnputil and Windows refused it as
# "unsigned" (0x80096005, its setupapi.dev.log); the card came only twelve
# minutes later, when the platform's installer had added these certificates
# itself, and by then the fixed address had been given up. The time stamp
# on those drivers leads to another root (DigiCert Trusted Root G4, also in
# the folder cert), and without the maker's own certificate pnputil, which
# nobody can answer at that moment, refuses a driver it could check.
# The drivers for Windows 10 / Server 2016 and newer that the first start
# needs are signed by Microsoft: nothing is added there.
# A certificate the Windows already has is left exactly as it is (an
# administrator may have limited what it is trusted for).
# Switch: trust_platform_drivers=0 (Windows then asks for those drivers at
# an administrator's sign-in until somebody lets it install them; from
# Vista on they come with the platform's tools installer).
WIN_TRUST_ROOT=0563B8630D62D75ABBC8AB1E4BDFB5A899B24D43
WIN_TRUST_ROOT_TS=DDFB16CD4931C973A2037D3FC83A4D7D775D05E4
WIN_TRUST=""
win_trust_drivers() {
  local sw=$1 ver tools cdir reg f der th len hex name store want kept="" added="" K='HKEY_LOCAL_MACHINE\SOFTWARE'
  WIN_TRUST=""
  ver=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentVersion 2>/dev/null | tr -d '\r' | head -1)
  case "$ver" in
    5.*) ;;
    # Windows 10 / Server 2016 and newer also call themselves 6.3 here.
    6.*) hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentMajorVersionNumber >/dev/null 2>&1 && return 0 ;;
    *) return 0 ;;
  esac
  if [ "$(opt trust_platform_drivers 1)" != 1 ]; then
    log "driver signatures: the platform's certificates are not added (trust_platform_drivers=0): Windows asks for the copied drivers at an administrator's sign-in until somebody lets it install them"
    fact registry driver_trust "not added (switched off)"; return 0
  fi
  tools=$(tools_dir)
  [ -n "$tools" ] && cdir=$(ci "$tools" cert) || { log "driver signatures: the tools image has no folder of certificates; Windows will ask for the copied drivers it cannot check"; fact registry driver_trust "not added: no certificates in the tools image"; return 0; }
  reg=$(mktemp); der=$(mktemp)
  printf 'Windows Registry Editor Version 5.00\r\n\r\n' > "$reg"
  while read -r name store want; do
    # The time stamps' root: only where the drivers' time stamps need it. A
    # tools image without it is an older one, whose drivers do not either.
    [ "$name" = SfVirtioSha256Root.cer ] && case "$ver" in 5.*) continue ;; esac
    f=$(ci "$cdir" "$name") || { [ "$name" = SfVirtioSha256Root.cer ] && continue; added=""; kept=""; break; }
    # DER as it is; a text file (PEM) is decoded.
    if head -c 10 "$f" | grep -q -- '-----BEGIN'; then sed '/^-----/d' "$f" | tr -d '\r' | base64 -d > "$der" 2>/dev/null; else cat "$f" > "$der"; fi
    th=$(sha1sum "$der" | cut -c1-40 | tr 'a-f' 'A-F'); len=$(wc -c < "$der" | tr -d ' ')
    [ "$len" -gt 100 ] || { added=""; kept=""; break; }
    if [ "$store" = ROOT ] && [ "$th" != "${!want}" ]; then
      warn "driver signatures: the root certificate in the tools image ($name, fingerprint $th) is not the one expected (${!want}): nothing is added to this Windows; it will ask for the copied drivers it cannot check"
      fact registry driver_trust "not added: unexpected root $th"; rm -f "$reg" "$der"; return 0
    fi
    if hivexget "$sw" "\\Microsoft\\SystemCertificates\\$store\\Certificates\\$th" Blob >/dev/null 2>&1; then kept="$kept $store:$th"; continue; fi
    # A certificate in the registry: one property (32, the certificate
    # itself) as id, 1, length, bytes; Windows works out the rest.
    hex=$( { printf '\040\0\0\0\001\0\0\0'; printf "$(printf '\\%03o\\%03o\\%03o\\%03o' $((len & 255)) $((len >> 8 & 255)) $((len >> 16 & 255)) $((len >> 24 & 255)))"; cat "$der"; } | od -An -v -tx1 | tr -s ' \n' ',' | sed 's/^,//; s/,$//')
    regchain "$K" Microsoft SystemCertificates "$store" Certificates "$th" >> "$reg"
    printf '[%s\\Microsoft\\SystemCertificates\\%s\\Certificates\\%s]\r\n"Blob"=hex:%s\r\n\r\n' "$K" "$store" "$th" "$hex" >> "$reg"
    added="$added $store:$th"
  done <<'CERTS'
SfVirtioSha1Root.cer ROOT WIN_TRUST_ROOT
SfVirtioSha1Mediate.cer CA -
SfVirtioSha1.cer TrustedPublisher -
SfVirtioSha256Root.cer ROOT WIN_TRUST_ROOT_TS
CERTS
  rm -f "$der"
  if [ -z "$added" ] && [ -n "$kept" ]; then
    rm -f "$reg"
    log "driver signatures: this Windows has the certificates of the platform's drivers already:$kept; nothing is added"
    fact registry driver_trust "there already:$kept"; return 0
  fi
  if [ -z "$added" ]; then
    rm -f "$reg"
    log "driver signatures: the tools image does not carry the three certificates expected for this Windows; nothing is added, and Windows will ask for the copied drivers it cannot check"
    fact registry driver_trust "not added: certificates not found in the tools image"; return 0
  fi
  cp -f "$sw" "$sw.hcimig-bak"
  if hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$sw" "$reg" 2>/tmp/hivex-sw.log; then
    rm -f "$reg" "$sw.hcimig-bak"; WIN_TRUST=1
    log "driver signatures: this Windows (version $ver) cannot check the signature of the platform's drivers on its own (the roots of their authority are missing in a Windows of this age without root updates). The certificates the tools image carries for it are added to the machine's certificate stores, as the platform's installer does:$added${kept:+ (there already:$kept)}. Undo: certmgr.msc (Computer account), delete them there"
    fact registry driver_trust "added:$added"
    return 0
  fi
  cp -f "$sw.hcimig-bak" "$sw"; rm -f "$reg" "$sw.hcimig-bak"
  warn "driver signatures: the certificates could not be written ($(tail -1 /tmp/hivex-sw.log 2>/dev/null)); Windows will ask for the copied drivers it cannot check"
  return 1
}
# END winvirtio ----------------------------------------------------------------

# BEGIN guesttools -------------------------------------------------------------
# The platform's own guest tools (HCI: vmTools) installed by themselves at
# the first start of the migrated system.
#
# The tools image is in a CD drive of this VM at cutover (see tools_dir).
# Its installers run unattended (Linux: the switch Sangfor's own migration
# tool uses, "scmtinstall"; Windows: "/quiet", see tools_firstboot_windows).
# The installer and what it needs are copied into the
# migrated system, together with something that runs it exactly once at the
# first start and then removes itself:
#   Linux    a one-time systemd unit; on a system without systemd (SysV
#            init, upstart: RHEL/CentOS 6, SLES 11, Ubuntu 14.04) two lines
#            in its rc.local, which that system runs at the end of a start
#   Windows  a one-time service (the system account, no sign-in needed)
# Nothing is installed when the tools are already there, when the option
# guest_tools is 0, or when there is no tools image. The result is in
# /var/log/hcimig-vmtools.log or %SystemRoot%\Temp\hcimig-vmtools.log.
#
# The install also reports what happened to the manager, when the manager
# gave this job a tools report code (options tools_report_*): at its start,
# after each try and at its end, with what the system is (distribution,
# kernel, init system, ...), how long the installer took, its status and,
# on a failure, the end of its output. The code is good only for these
# reports of this one job (see docs/security.md). It lies next to the
# first-start script, readable by root / SYSTEM and Administrators only,
# and is removed when the install has ended for good. A manager that
# cannot be reached is normal (the new VM may sit in another network):
# the install runs exactly the same, and only its local log says that the
# reports were not sent.
TOOLS_SCHEDULED=""
TOOLS_REPORT=""

# win_volume_begin: a new Windows volume is being adapted. Every volume is
# mounted at the same path, so what was made new on the one before says
# nothing about this one.
win_volume_begin() { WIN_FRESH_SET=""; }

# win_sd_hex dir|file: the security descriptor (hex) of hcimig's own
# folders and files in a Windows: owner and group Administrators, nothing
# inherited, full control for SYSTEM (S-1-5-18) and Administrators
# (S-1-5-32-544) and nobody else. A folder's entries are for what Windows
# makes in it later, too.
win_sd_hex() {
  local fl=00; [ "$1" = dir ] && fl=03
  printf '%s' 0100049048000000580000000000000014000000 0200340002000000 \
    "00${fl}1400ff011f00" 010100000000000512000000 \
    "00${fl}1800ff011f00" 01020000000000052000000020020000 \
    01020000000000052000000020020000 01020000000000052000000020020000
}
# win_lock_tree DIR: gives DIR and everything in it that owner and those
# rights, offline, and reads them back. The NTFS drivers give what they make
# "Everyone: full control", and a file does not take over its folder's
# rights (seen with ntfs-3g, 2026-12-14), so each one is set. ntfs3 and
# ntfs-3g have their own name for the descriptor. WIN_LOCK: that name.
win_lock_tree() {
  local dir=$1 a d f all good
  WIN_LOCK=""; d=$(win_sd_hex dir); f=$(win_sd_hex file)
  # By the driver, never by trying: ntfs-3g takes the other's name too,
  # keeps the value as something of its own and reads it back, with the
  # real rights unchanged.
  case "$(findmnt -n -o FSTYPE -T "$dir" 2>/dev/null | tail -n 1)" in
    ntfs3) a=system.ntfs_security ;;
    fuseblk|fuse|fuse.ntfs*|ntfs-3g) a=system.ntfs_acl ;;
    *) return 1 ;;
  esac
  # Every file of an NTFS has a descriptor: one must be there to be changed.
  getfattr -h -e hex -n "$a" "$dir" 2>/dev/null | grep -q "^$a=0x01" || return 1
  find "$dir" -type d -exec setfattr -h -n "$a" -v "0x$d" {} + 2>/dev/null || return 1
  find "$dir" -type f -exec setfattr -h -n "$a" -v "0x$f" {} + 2>/dev/null || return 1
  all=$(find "$dir" -printf x | wc -c)
  good=$( { find "$dir" -type d -exec getfattr -h -e hex -n "$a" {} + 2>/dev/null | grep -cix "$a=0x$d"
            find "$dir" -type f -exec getfattr -h -e hex -n "$a" {} + 2>/dev/null | grep -cix "$a=0x$f"; } | awk '{n+=$1} END {print n+0}')
  [ "$all" = "$good" ] || return 1
  WIN_LOCK=$a
}

# win_fresh_dir WINDOWS-FOLDER NAME: a folder of hcimig's own under the copied
# Windows's Temp folder, made NEW: the path is in WIN_DIR. What the system
# runs from there at its first start runs as the system account, and
# %SystemRoot%\Temp is a place where an ordinary user of the source may make
# folders and then owns them. So whatever the copied system already holds
# under that name, in any spelling of capitals, is removed whole first (a
# link is removed, never followed) and nothing of it is used: no script, no
# flag, no counter. Once per VOLUME and folder: the parts of one adaptation
# share the folder they made. The rights of the new folder are set by the
# first-start script itself, before it runs anything from it (own_cmd_lines),
# and before that offline, here (win_lock_tree).
win_fresh_dir() {
  local win=$1 name=$2 tmp e had=""
  WIN_DIR=""
  tmp=$(ci "$win" Temp 2>/dev/null) || tmp="$win/Temp"
  [ ! -L "$tmp" ] || { warn "first start: the Temp folder of this Windows is a link; nothing is placed there"; return 1; }
  mkdir -p "$tmp" 2>/dev/null || return 1
  [ "${WIN_FRESH_SET:-}" = 1 ] || { declare -gA WIN_FRESH=(); WIN_FRESH_SET=1; }
  if [ -z "${WIN_FRESH[$tmp/$name]:-}" ]; then
    while IFS= read -r e; do
      [ -n "$e" ] || continue
      had=1
      rm -rf -- "$e" 2>/dev/null
      if [ -e "$e" ] || [ -L "$e" ]; then warn "first start: a folder named $name that the copied system already held could not be removed; nothing is placed there"; return 1; fi
    done <<< "$(find "$tmp" -maxdepth 1 -iname "$name" 2>/dev/null)"
    [ -z "$had" ] || log "first start: the copied system already held a folder named $name in its Temp folder (from the source, or from an earlier adaptation): removed whole, nothing of it is used"
    mkdir "$tmp/$name" 2>/dev/null || return 1
    win_lock_tree "$tmp/$name" || :   # before anything is in it; again, and judged, when it is filled
    WIN_FRESH[$tmp/$name]=1
  fi
  [ -d "$tmp/$name" ] && [ ! -L "$tmp/$name" ] || return 1
  WIN_DIR="$tmp/$name"
}

# own_cmd_lines: the FIRST lines of the first-start script after its two
# "set" lines, Windows line ends. Before anything else in the folder is
# called: the folder and all in it (and the tools copy, when there is one)
# get the Administrators as owner and rights for the system account and the
# Administrators only, by SID, nothing inherited. Files written from the
# boot image carry whatever rights its NTFS driver gave them.
# /reset comes first: /inheritance:r and /grant:r take away only what a
# folder inherits, and an entry of its own for somebody else (the driver's
# "Everyone: full control") stayed, with icacls saying that all went well
# (Windows 7 on the lab, 2026-12-14).
# OFF says whether the adaptation had set the same rights offline and read
# them back (win_lock_tree; firstboot_windows writes "ok" in once that is
# so): then nobody else could ever open these files. OWN says how icacls
# went: ok; none (Windows before Vista: no icacls with these switches);
# failed (then no tools install, no report, no uninstall of the old tools;
# the short parts, network settings and the like, run only with OFF=ok, and
# PARTS is empty otherwise). A Vista without a service pack has an icacls
# without these switches: failed.
own_cmd_lines() { # [tools]: also the copy of the tools image
  printf '%s\r\n' \
    'set OWN=ok' \
    'set OFF=no' \
    'set PARTS=1' \
    'ver | find "Version 5." >nul && set OWN=none' \
    'if not exist "%SystemRoot%\System32\icacls.exe" set OWN=none' \
    'if "%OWN%"=="ok" icacls "%FB%" /setowner *S-1-5-32-544 /T /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" icacls "%FB%" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" icacls "%FB%" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" icacls "%FB%\*" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed'
  [ "${1:-}" = tools ] && printf '%s\r\n' \
    'set TB=%SystemRoot%\Temp\hcimig-vmtools' \
    'if "%OWN%"=="ok" if exist "%TB%" icacls "%TB%" /setowner *S-1-5-32-544 /T /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" if exist "%TB%" icacls "%TB%" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" if exist "%TB%" icacls "%TB%" /inheritance:r /grant:r *S-1-5-18:(OI)(CI)F *S-1-5-32-544:(OI)(CI)F /Q >> "%LOG%" 2>&1 || set OWN=failed' \
    'if "%OWN%"=="ok" if exist "%TB%" icacls "%TB%\*" /reset /T /Q >> "%LOG%" 2>&1 || set OWN=failed'
  printf '%s\r\n' \
    'if "%OWN%"=="none" echo %DATE% %TIME% hcimig: first start: this Windows is older than Vista or has no icacls: the rights of %FB% stay as the adaptation left them (set offline: %OFF%) >> "%LOG%"' \
    'if "%OWN%"=="failed" echo %DATE% %TIME% hcimig: first start: the rights of %FB% could not be limited to the system account and the Administrators (icacls, see above; set offline: %OFF%). No guest tools install, no report to the manager, no uninstall of the old platform tools. Install the tools by hand >> "%LOG%"' \
    'if "%OWN%"=="failed" if "%OFF%"=="no" set PARTS=' \
    'if not defined PARTS echo %DATE% %TIME% hcimig: first start: the rights were not set offline either, so nothing at all is run from %FB%: the fixed network settings, the disk policy, the shadow storage and the device settings are NOT done. Do them by hand >> "%LOG%"'
}

# tools_report_prog DIR linux|windows: hcimig's own small program that makes
# the connection (cmd/hcimig-report), beside the script that calls it. An
# old system's own means cannot always do it: PowerShell 2.0 never asks for
# TLS 1.2 (Windows 7 on the lab, 2026-12-15: no report ever arrived), an old
# curl cannot either or cannot check the certificate. Without the program,
# or where it cannot run, the script sends with what the system has.
TOOLS_REPORT_PROGS=${TOOLS_REPORT_PROGS:-/usr/lib/hcimig/report}
tools_report_prog() {
  local dir=$1 os=$2 arch=386 to=hcimig-report win
  if [ "$os" = windows ]; then
    to=hcimig-report.exe
    win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
    ci "$win" SysWOW64 >/dev/null 2>&1 && arch=amd64
    [ -z "${WIN_NT60:-}" ] || os=windows60
  else
    local f
    for f in lib64/ld-linux-x86-64.so.2 lib/x86_64-linux-gnu/ld-linux-x86-64.so.2 lib/ld-musl-x86_64.so.1; do
      { [ -e "$root/$f" ] || [ -L "$root/$f" ]; } && { arch=amd64; break; }
    done
  fi
  [ -f "$TOOLS_REPORT_PROGS/$os-$arch" ] || return 0
  if cp "$TOOLS_REPORT_PROGS/$os-$arch" "$dir/$to" 2>/dev/null && chmod 0700 "$dir/$to"; then return 0; fi
  rm -f "$dir/$to"
  log "the report program could not be placed; the new VM reports with its own means"
}

# tools_report_place DIR linux|windows [WHAT]: writes the report settings
# (and, for Linux, report.sh) into DIR. Nothing when the manager gave no
# code or a value does not look as expected. WHAT: who reports, for the
# log, when it is not the tools install (firstboot_windows: a first-start
# script without a tools install says once that the system is up).
tools_report_place() {
  local dir=$1 os=$2 what=${3:-guest tools: the install} tok job url pin fp lim rty
  local re_rty='^[0-9 ]{0,20}$' re_tok='^[0-9a-f]{32,64}$' re_job='^[A-Za-z0-9_-]{1,64}$' re_url='^[][A-Za-z0-9.:/ _-]{8,600}$' re_pin='^[A-Za-z0-9+/=;]{0,400}$' re_fp='^[0-9a-fA-F ]{0,400}$' re_lim='^[0-9]{1,3}$'
  TOOLS_REPORT=""
  tok=$(opt tools_report_token ''); job=$(opt tools_report_job ''); url=$(opt tools_report_url '')
  pin=$(opt tools_report_pin ''); fp=$(opt tools_report_fp ''); lim=$(opt tools_report_limit 15)
  rty=$(opt tools_report_retry '10 30')
  if [ -z "$tok" ] || [ -z "$url" ]; then
    log "$what does not report to the manager (no report code for this job)"; return 0
  fi
  if ! [[ $tok =~ $re_tok && $job =~ $re_job && $url =~ $re_url && $pin =~ $re_pin && $fp =~ $re_fp && $lim =~ $re_lim && $rty =~ $re_rty ]]; then
    warn "$what: the report settings from the manager do not look as expected; nothing is reported"; return 0
  fi
  ( umask 077
    printf 'job=%s\ntoken=%s\nurl=%s\npin=%s\nfp=%s\nlimit=%s\nretry=%s\n' "$job" "$tok" "$url" "$pin" "$fp" "$lim" "$rty" > "$dir/report.conf" ) || { warn "$what: could not write the report settings"; return 0; }
  chmod 0600 "$dir/report.conf"
  if [ "$os" = linux ]; then
    tools_report_sh > "$dir/report.sh" && chmod 0700 "$dir/report.sh"
  else
    [ -n "${WIN_OWN_REPORT:-}" ] || tools_report_ps1 > "$dir/hcimig-report.ps1"
  fi
  tools_report_prog "$dir" "$os"
  TOOLS_REPORT=1
  log "$what reports to the manager ($url) when the new VM can reach it"
  [ -n "${3:-}" ] || fact tools report "arranged: $url"
}

# report.sh, the Linux reporter. Plain sh (it may run on old systems);
# sends with hcimig-report beside it; where that cannot run with curl, else
# wget; neither: nothing is sent. Every send is ended
# after the limit (report.conf, default 15 s) whatever the tool does.
tools_report_sh() {
  cat <<'REP'
#!/bin/sh
# Placed by hcimig at migration: reports the guest tools install to the
# hcimig manager. Usage: report.sh EVENT TRY [STATUS SECONDS FROMLINE WRAPPER]
# Never fails and never holds anything up: a manager that cannot be
# reached is normal; the result is then only in the log below.
D=/var/lib/hcimig-tools
LOG=/var/log/hcimig-vmtools.log
C=$D/report.conf
[ -r "$C" ] || exit 0
umask 077
cf() { sed -n "s/^$1=//p" "$C" | head -n 1; }
TOKEN=$(cf token); JOB=$(cf job); URLS=$(cf url); PIN=$(cf pin); LIMIT=$(cf limit)
case "$LIMIT" in ''|*[!0-9]*) LIMIT=15 ;; esac
RETRY=$(cf retry); case "$RETRY" in *[!0-9\ ]*) RETRY="10 30" ;; esac
grep -q '^retry=' "$C" || RETRY="10 30"
[ -n "$TOKEN" ] && [ -n "$URLS" ] || exit 0
EV=${1:-start}; TRY=${2:-0}; STATUS=${3:-}; SECS=${4:-}; FROM=${5:-}; WRAP=${6:-}
note() { echo "$(date) hcimig: report '$EV': $*" >> "$LOG"; }
num() { case "$1" in ''|*[!0-9]*) printf null ;; *) printf '%s' "$1" ;; esac; }
# js: stdin as one JSON string (control characters dropped, lines joined).
js() { tr '\t' ' ' | tr -d '\000-\010\013-\037\177' | sed 's/\\/\\\\/g; s/"/\\"/g' | awk 'BEGIN{ORS=""; printf "\""} {if (NR>1) printf "\\n"; printf "%s", $0} END{printf "\""}'; }
jv() { printf '%s' "$1" | cut -c1-300 | head -n 1 | js; }
# What this system is: each item cheap, each may stay empty.
osr() { [ -r /etc/os-release ] && sed -n "s/^$1=//p" /etc/os-release | head -n 1 | sed 's/^"//; s/"$//; s/^'"'"'//; s/'"'"'$//'; }
OS_ID=$(osr ID); OS_VER=$(osr VERSION_ID); OS_NAME=$(osr PRETTY_NAME)
if [ -z "$OS_NAME" ]; then
  for f in /etc/redhat-release /etc/centos-release /etc/oracle-release /etc/SuSE-release /etc/SUSE-brand /etc/alpine-release /etc/debian_version /etc/issue; do
    [ -r "$f" ] && { OS_NAME="$(basename "$f"): $(head -n 1 "$f")"; break; }
  done
fi
KERNEL=$(uname -r 2>/dev/null); ARCH=$(uname -m 2>/dev/null)
if [ -d /run/systemd/system ]; then INIT=systemd
elif [ -x /sbin/openrc ] || [ -d /run/openrc ]; then INIT=openrc
elif [ -x /sbin/initctl ] && /sbin/initctl version 2>/dev/null | grep -q upstart; then INIT=upstart
elif [ -f /etc/inittab ]; then INIT=sysvinit
else INIT=other; fi
PKG=""; for p in rpm dpkg zypper apk; do command -v "$p" >/dev/null 2>&1 && PKG="$PKG $p"; done; PKG=${PKG# }; [ -n "$PKG" ] || PKG=none
if command -v getenforce >/dev/null 2>&1; then SEL=$(getenforce 2>/dev/null | tr 'A-Z' 'a-z')
elif [ -r /sys/fs/selinux/enforce ]; then case "$(cat /sys/fs/selinux/enforce)" in 1) SEL=enforcing ;; *) SEL=permissive ;; esac
elif [ -r /selinux/enforce ]; then case "$(cat /selinux/enforce)" in 1) SEL=enforcing ;; *) SEL=permissive ;; esac
else SEL=off; fi
AA=off; [ "$(cat /sys/module/apparmor/parameters/enabled 2>/dev/null)" = Y ] && AA=enabled
FW=bios; [ -d /sys/firmware/efi ] && FW=uefi
RDEV=$(awk '$2=="/" {d=$1} END{print d}' /proc/mounts 2>/dev/null); RDISK=""; BUS=unknown
command -v lsblk >/dev/null 2>&1 && RDISK=$(lsblk -rnso NAME,TYPE "$RDEV" 2>/dev/null | awk '$2=="disk"{print $1}' | tail -n 1)
case "$RDISK" in
  vd*) BUS=virtio-blk ;; nvme*) BUS=nvme ;; hd*) BUS=ide ;; xvd*) BUS=xen ;;
  sd*) case "$(readlink -f "/sys/block/$RDISK/device" 2>/dev/null)" in *virtio*) BUS=virtio-scsi ;; *ata*) BUS=ata ;; *) BUS=scsi ;; esac ;;
esac
IRT=none
for t in dracut update-initramfs mkinitcpio mkinitrd; do command -v "$t" >/dev/null 2>&1 && { IRT=$t; break; }; done
[ "$IRT" = update-initramfs ] && IRT=initramfs-tools
# The addresses this system has now, per card: "mac=address/prefix;...".
# For the hand-off record of the migration (the new VM's addresses, for the
# people who keep the CMDB and the firewall rules). Read, nothing changed;
# empty without the ip command. Not the loopback, not IPv6 link-local.
ADDRS=""
if command -v ip >/dev/null 2>&1; then
  ADDRS=$(ip -o addr show 2>/dev/null | awk '($3=="inet"||$3=="inet6") && $4 !~ /^fe80:/ && $4 !~ /^127\./ && $4 != "::1/128" {sub(/@.*/, "", $2); sub(/:$/, "", $2); print $2, $4}' | while read -r i a; do
    m=$(cat "/sys/class/net/$i/address" 2>/dev/null)
    case "$m" in ''|00:00:00:00:00:00) ;; *) printf '%s=%s;' "$m" "$a" ;; esac
  done | cut -c1-600)
fi
INST=""; [ -f "$D/VMOptimizationToolsLinux.tar.gz" ] && command -v md5sum >/dev/null 2>&1 && INST="VMOptimizationToolsLinux.tar.gz md5 $(md5sum "$D/VMOptimizationToolsLinux.tar.gz" | cut -c1-12)"
# The installer's output of this try, its end, and the stage it ended in
# (named only where its own words say).
TF=$D/.report-$$-tail; : > "$TF"
case "$FROM" in ''|*[!0-9]*) ;; *)
  case "$EV" in failed|gave-up) k=60 ;; *) k=20 ;; esac
  tail -n +"$((FROM + 1))" "$LOG" 2>/dev/null | tail -n "$k" | cut -c1-200 > "$TF" ;;
esac
STAGE=""
if [ "$EV" = failed ] || [ "$EV" = gave-up ]; then
  best=0
  for c in "unpacking:tar: |gzip: |unexpected end of file|cannot unpack|No space left" "packages:rpm |dpkg|yum |dnf |zypper|apt-get|dependenc" "initramfs:dracut|mkinitrd|update-initramfs|initramfs|initrd" "service:systemctl|chkconfig|update-rc.d|insserv|service "; do
    l=$(grep -niE "${c#*:}" "$TF" 2>/dev/null | tail -n 1 | cut -d: -f1)
    [ -n "$l" ] && [ "$l" -ge "$best" ] && { best=$l; STAGE=${c%%:*}; }
  done
  [ "$STATUS" = 127 ] && ! command -v bash >/dev/null 2>&1 && STAGE=no-bash
  [ -n "$STAGE" ] || STAGE=vendor-installer
fi
# The programs to send with, in order. curl first (it can check the
# manager's key). wget is tried after it only when curl could not agree on
# an encrypted connection at all (its status 35) and is too old to check
# the key anyway: on Red Hat / CentOS 6 the system's curl cannot speak
# TLS 1.2 and its wget can (seen on CentOS 6.6: every report ended with
# curl status 35). Never after a key that did not match, and not after a
# manager that does not answer (that would only double the wait).
TOOLS=""; PINNED=unchecked
if command -v curl >/dev/null 2>&1; then TOOLS=curl
  if [ -n "$PIN" ] && { curl --help all 2>/dev/null; curl --help 2>/dev/null; } | grep -q -- '--pinnedpubkey'; then PINNED=pinned; fi
fi
command -v wget >/dev/null 2>&1 && TOOLS="$TOOLS wget"
# First of all hcimig's own program: it needs nothing of this system and
# always checks the manager's certificate.
[ -x "$D/hcimig-report" ] && TOOLS="hcimig $TOOLS"
[ -n "$TOOLS" ] || { note "not sent: neither curl nor wget in this system"; exit 0; }
BF=$D/.report-$$-body
# runfor N CMD...: CMD, ended after N seconds whatever it does.
runfor() {
  t=$1; shift
  "$@" & p=$!
  i=0
  while kill -0 "$p" 2>/dev/null; do
    if [ "$i" -ge "$t" ]; then kill "$p" 2>/dev/null; sleep 1; kill -9 "$p" 2>/dev/null; break; fi
    sleep 1; i=$((i + 1))
  done
  wait "$p"
}
RC=$D/.report-$$-rc
sent=""; over=""
# A report that reached nobody (not sent, not refused) is tried again after
# 10 s and after 30 s more (report.conf retry): the platform's tools
# installer may restart the network just before the last report (lab,
# Ubuntu 26.04: "network is unreachable" 2 s after the installer ended),
# and the manager hears the result only from here.
for WAIT in first $RETRY; do
[ "$WAIT" = first ] || { note "nobody reached; trying again in $WAIT s"; sleep "$WAIT"; }
for TOOL in $TOOLS; do
  case "$TOOL" in hcimig) TLS=pinned ;; curl) TLS=$PINNED ;; *) TLS=unchecked ;; esac
  {
    printf '{"job":%s,"event":%s,"try":%s,"exit":%s,"seconds":%s,"wrapper":%s,"stage":%s,"tls":%s,"tool":%s,"installer":%s,' \
      "$(jv "$JOB")" "$(jv "$EV")" "$(num "$TRY")" "$(num "$STATUS")" "$(num "$SECS")" "$(jv "$WRAP")" "$(jv "$STAGE")" "$(jv "$TLS")" "$(jv "$TOOL")" "$(jv "$INST")"
    printf '"env":{"system":"linux","os_id":%s,"os_version":%s,"os_name":%s,"kernel":%s,"arch":%s,"init":%s,"packages":%s,"selinux":%s,"apparmor":%s,"firmware":%s,"root_bus":%s,"initramfs":%s,"addrs":%s},' \
      "$(jv "$OS_ID")" "$(jv "$OS_VER")" "$(jv "$OS_NAME")" "$(jv "$KERNEL")" "$(jv "$ARCH")" "$(jv "$INIT")" "$(jv "$PKG")" "$(jv "$SEL")" "$(jv "$AA")" "$(jv "$FW")" "$(jv "$BUS")" "$(jv "$IRT")" "$(printf '%s' "$ADDRS" | head -n 1 | js)"
    printf '"text":%s}' "$(js < "$TF")"
  } > "$BF"
  if [ "$TOOL" = hcimig ]; then
    # 0 sent, 3 refused, 4 not sent: its word is final (a certificate that
    # does not match must not be followed by a way that does not look).
    # Anything else: it could not run here.
    runfor $((LIMIT * 2 + 5)) "$D/hcimig-report" "$C" "$BF" > "$RC" 2>/dev/null; st=$?
    case "$st" in
      0|3|4) while read -r l; do note "$l"; done < "$RC"
        case "$st" in 0) sent=1 ;; 3) over=1 ;; esac
        break ;;
    esac
    note "hcimig's own program cannot run here (status $st); trying what this system has"
    continue
  fi
  # The code goes in a file, not on the command line (where other users of
  # the system could see it).
  : > "$RC"
  if [ "$TOOL" = curl ]; then printf 'header = "Authorization: HcimigTools %s"\n' "$TOKEN" > "$RC"
  else printf 'header = Authorization: HcimigTools %s\ncheck_certificate = off\n' "$TOKEN" > "$RC"; fi
  tries=0; notls=""
  for u in $URLS; do
    tries=$((tries + 1)); [ "$tries" -gt 2 ] && break
    if [ "$TOOL" = curl ]; then
      if [ "$TLS" = pinned ]; then pinopt="--pinnedpubkey"; pinval=$PIN; else pinopt="--globoff"; pinval=""; fi
      code=$(runfor "$LIMIT" curl -sS -K "$RC" -k $pinopt $pinval --connect-timeout 5 --max-time "$LIMIT" -o /dev/null -w '%{http_code}' \
        -H 'Content-Type: application/json' --data-binary "@$BF" "$u/api/tools-report" 2>/dev/null); st=$?
    else
      WGETRC=$RC runfor "$LIMIT" wget -q -T 5 -t 1 -O /dev/null --header='Content-Type: application/json' --post-file="$BF" "$u/api/tools-report" 2>/dev/null; st=$?
      # wget's status 8: the server answered with an error (a refusal).
      case "$st" in 0) code=200 ;; 8) code=400 ;; *) code="" ;; esac
    fi
    case "$code" in
      2??) note "sent to $u ($TOOL, TLS $TLS)"; sent=1; break ;;
      4??) note "refused by $u ($TOOL${code:+, HTTP $code}): the report code is not valid there any more"; over=1; break ;;
      *) note "not sent to $u ($TOOL status $st${code:+, HTTP $code})"
         [ "$TOOL" = curl ] && [ "$st" = 35 ] && notls=1 ;;
    esac
  done
  [ -z "$sent" ] && [ -z "$over" ] && [ -n "$notls" ] && [ "$PINNED" = unchecked ] || break
  case " $TOOLS " in *" wget "*) note "curl of this system could not agree on an encrypted connection with the manager (too old for TLS 1.2?); trying wget" ;; esac
done
[ -n "$sent" ] || [ -n "$over" ] && break
done
rm -f "$RC" "$BF" "$TF"
exit 0
REP
}

# hcimig-report.ps1, the Windows reporter (PowerShell 2.0 and newer). It
# sends with hcimig-report.exe beside it, else with .NET. The
# manager's certificate is checked by its fingerprint. Every send ends
# after 10 s. Called by the first-start script; never stops it.
tools_report_ps1() {
  cat <<'REP' | sed 's/$/\r/'
# Placed by hcimig at migration: reports the guest tools install to the
# hcimig manager. Never stops the install: a manager that cannot be reached
# is normal; the result is then only in hcimig-vmtools.log.
# An argument that has nothing to say is the word na: a lone dash is not
# an argument PowerShell hands to a script (lab, 2026-12-03: every call
# with one ended before it did anything; only 'try', which has none, got
# through).
param([string]$Event = 'start', [string]$Try = '0', [string]$Exit = 'na', [string]$Stage = 'na', [string]$Boot = 'na')
$ErrorActionPreference = 'SilentlyContinue'
$root = $env:SystemRoot
$fb = Join-Path $root 'Temp\hcimig-firstboot'
$log = Join-Path $root 'Temp\hcimig-vmtools.log'
$res = Join-Path $root 'Temp\VMOptimizationToolsInstallResult'
# Another part of the first-start script reports through this file too (the
# old platform's tools, events old-*): it names its own log, how long its
# work took and what it worked on.
if ($env:HCIMIG_REP_LOG) { $log = $env:HCIMIG_REP_LOG }
# Said on the standard output, which the caller has put into the log: the
# first-start script holds that file open, so nobody else can write to it
# (lab, 2026-12-15: no such line had ever reached a log on Windows).
function Note([string]$t) { try { [Console]::Out.WriteLine((Get-Date).ToString('yyyy-MM-dd HH:mm:ss') + " hcimig: report '" + $Event + "': " + $t); [Console]::Out.Flush() } catch {} }
function J($s) {
  if ($s -eq $null) { return 'null' }
  $s = [string]$s
  $b = New-Object Text.StringBuilder
  [void]$b.Append('"')
  foreach ($c in $s.ToCharArray()) {
    $n = [int]$c
    if ($c -eq [char]34) { [void]$b.Append('\"') }
    elseif ($c -eq [char]92) { [void]$b.Append('\\') }
    elseif ($n -eq 10) { [void]$b.Append('\n') }
    elseif ($n -lt 32) { }
    else { [void]$b.Append($c) }
  }
  [void]$b.Append('"')
  return $b.ToString()
}
function N([string]$s) { if ($s -match '^-?[0-9]+$') { return $s } return 'null' }
function Cut([string]$s, [int]$n) { if ($s -eq $null) { return '' } if ($s.Length -gt $n) { return $s.Substring(0, $n) } return $s }
$conf = @{}
try { foreach ($l in (Get-Content (Join-Path $fb 'report.conf'))) { $i = $l.IndexOf('='); if ($i -gt 0) { $conf[$l.Substring(0, $i)] = $l.Substring($i + 1).Trim() } } } catch {}
if (-not $conf['token'] -or -not $conf['url']) { exit 0 }
# How long the installer took: from the try to its end.
$secs = '-'
$tf = Join-Path $fb 'hcimig-try.txt'
if ($Event -eq 'try') { try { Set-Content -Path $tf -Value ([DateTime]::UtcNow.Ticks) } catch {} }
elseif ($Event -like 'old-*') { if ($env:HCIMIG_REP_SECS -match '^[0-9]{1,6}$') { $secs = $env:HCIMIG_REP_SECS } }
elseif ($Event -ne 'start') { try { $t0 = [long](Get-Content $tf | Select-Object -First 1); $secs = [string][int](([DateTime]::UtcNow.Ticks - $t0) / 10000000) } catch {} }
# What this system is: each item cheap, each may stay empty.
$e = @{}
$e['system'] = 'windows'
try { $cv = Get-ItemProperty 'HKLM:\SOFTWARE\Microsoft\Windows NT\CurrentVersion'; $e['os_name'] = [string]$cv.ProductName; $e['edition'] = [string]$cv.EditionID; $e['build'] = [string]$cv.CurrentBuildNumber; if ($cv.UBR) { $e['build'] = $e['build'] + '.' + [string]$cv.UBR }; $e['os_version'] = [string]$cv.CurrentVersion; $b = [int]$cv.CurrentBuildNumber; $n = [string]$cv.ProductName; if ([string]$cv.InstallationType -match 'Server') { $y = ''; if ($b -ge 26100) { $y = '2025' } elseif ($b -ge 20348) { $y = '2022' } elseif ($b -eq 17763) { $y = '2019' } elseif ($b -eq 14393) { $y = '2016' }; if ($y -and ($n -match 'Windows Server')) { $n = 'Windows Server ' + $y + ($n -replace '^(Microsoft )?Windows Server( [0-9]{4}( R2)?)?', '') } } elseif ($b -ge 22000) { $n = $n -replace '^Windows 10', 'Windows 11' }; $e['os_name'] = $n } catch {}
try { $os = Get-WmiObject Win32_OperatingSystem; $e['caption'] = [string]$os.Caption; $e['os_version'] = [string]$os.Version } catch {}
$a = $env:PROCESSOR_ARCHITEW6432; if (-not $a) { $a = $env:PROCESSOR_ARCHITECTURE }; $e['arch'] = [string]$a
try { $e['ps_version'] = [string]$PSVersionTable.PSVersion } catch {}
if ($env:firmware_type) { $e['firmware'] = [string]$env:firmware_type } else { try { if ((bcdedit /enum '{current}' 2>$null | Out-String) -match 'winload\.efi') { $e['firmware'] = 'UEFI' } else { $e['firmware'] = 'BIOS' } } catch {} }
try { $d = Get-WmiObject Win32_DiskDrive | Where-Object { $_.Index -eq 0 } | Select-Object -First 1; if ($d) { $e['root_bus'] = [string]$d.InterfaceType + ' ' + [string]$d.Model } } catch {}
# What the network part found, when it ran before this (its RESULT line).
try { $nl = @(Get-Content (Join-Path $root 'Temp\hcimig-net.log') | Where-Object { $_ -match 'hcimig: network: RESULT ' } | Select-Object -Last 1); if ($nl.Count -gt 0) { $e['network'] = ([string]$nl[0] -replace '^.*hcimig: network: RESULT ', '') } } catch {}
# The addresses this system has now, per card: "mac=address/mask;...". For
# the hand-off record of the migration. Read, nothing changed. Not IPv6
# link-local.
try {
  $al = @()
  foreach ($n in @(Get-WmiObject Win32_NetworkAdapterConfiguration -Filter 'IPEnabled=TRUE')) {
    $ips = @($n.IPAddress); $sns = @($n.IPSubnet)
    for ($i = 0; $i -lt $ips.Count; $i++) {
      $ip = [string]$ips[$i]
      if (-not $ip -or $ip -match '^fe80:') { continue }
      $sn = ''; if ($i -lt $sns.Count) { $sn = [string]$sns[$i] }
      $al += ([string]$n.MACAddress).ToLower() + '=' + $ip + '/' + $sn
    }
  }
  if ($al.Count -gt 0) { $e['addrs'] = Cut ([string]::Join(';', $al)) 600 }
} catch {}
$inst = ''
try { $vi = (Get-Item (Join-Path $root 'Temp\hcimig-vmtools\VMOptimizationTools.exe')).VersionInfo; $inst = 'VMOptimizationTools.exe ' + [string]$vi.FileVersion } catch {}
if ($Event -like 'old-*') { $inst = Cut ([string]$env:HCIMIG_REP_INST) 120 }
# The end of the installer's account; on a failure also its result file.
$text = ''
try {
  $k = 20; if ($Event -eq 'failed' -or $Event -eq 'gave-up' -or $Event -eq 'old-failed') { $k = 60 }
  $lines = @(Get-Content $log | Select-Object -Last $k | ForEach-Object { Cut $_ 200 })
  if (($Event -eq 'failed' -or $Event -eq 'gave-up') -and (Test-Path $res)) { $lines += '--- VMOptimizationToolsInstallResult:'; $lines += @(Get-Content $res | Select-Object -First 20 | ForEach-Object { Cut $_ 200 }) }
  $text = [string]::Join("`n", $lines)
} catch {}
$tls = 'pinned'
try { [Net.ServicePointManager]::SecurityProtocol = 3072 } catch { $tls = 'pinned, TLS 1.2 not available' }
$script:fps = @()
foreach ($f in ([string]$conf['fp']).Split(' ')) { if ($f) { $script:fps += $f.ToUpper() } }
[Net.ServicePointManager]::ServerCertificateValidationCallback = { param($s, $c, $h, $x) $script:fps -contains [BitConverter]::ToString([Security.Cryptography.SHA256]::Create().ComputeHash($c.GetRawCertData())).Replace('-', '') }
$ep = @()
foreach ($k in @('system','os_name','os_version','caption','edition','build','arch','ps_version','firmware','root_bus','network')) { if ($e[$k]) { $ep += (J $k) + ':' + (J (Cut $e[$k] 300)) } }
if ($e['addrs']) { $ep += (J 'addrs') + ':' + (J $e['addrs']) }
$wrap = ''
if ($Boot -ne 'na' -and $Boot -ne '-') { $wrap = 'start of Windows ' + $Boot }
$stg = ''; if ($Stage -ne 'na' -and $Stage -ne '-') { $stg = $Stage }
$body = '{"job":' + (J $conf['job']) + ',"event":' + (J $Event) + ',"try":' + (N $Try) + ',"exit":' + (N $Exit) + ',"seconds":' + (N $secs) +
  ',"wrapper":' + (J $wrap) + ',"stage":' + (J $stg) + ',"tls":' + (J $tls) + ',"tool":"powershell","installer":' + (J $inst) +
  ',"env":{' + [string]::Join(',', $ep) + '},"text":' + (J $text) + '}'
$bytes = [Text.Encoding]::UTF8.GetBytes($body)
# First hcimig's own program: it needs nothing of this Windows (the .NET 2.0
# of a Windows 7 without updates never asks for TLS 1.2). 0 sent, 3 refused,
# 4 not sent: its word is final. Anything else: it could not run here.
$own = Join-Path $fb 'hcimig-report.exe'
# A report that reached nobody (not sent, not refused) is tried again after
# 10 s and after 30 s more (report.conf retry): the platform's tools
# installer may restart the network just before the last report, and the
# manager hears the result only from here.
$useOwn = Test-Path $own
$waits = @(0)
$rt = '10 30'; if ($conf.ContainsKey('retry')) { $rt = [string]$conf['retry'] }
foreach ($x in $rt.Split(' ')) { if ($x -match '^[0-9]{1,3}$') { $waits += [int]$x } }
$first = $true
foreach ($w in $waits) {
  if ($first) { $first = $false } elseif ($w -ge 0) { Note ('nobody reached; trying again in ' + $w + ' s'); if ($w -gt 0) { Start-Sleep -Seconds $w } }
  $done = $false
  if ($useOwn) {
    $bf = Join-Path $fb 'hcimig-report-body.json'
    $st = -1; $o = @()
    try {
      [IO.File]::WriteAllBytes($bf, [Text.Encoding]::UTF8.GetBytes($body.Replace('"tls":' + (J $tls) + ',"tool":"powershell"', '"tls":"pinned","tool":"hcimig"')))
      $global:LASTEXITCODE = -1
      $o = @(& $own (Join-Path $fb 'report.conf') $bf 2>$null)
      $st = $LASTEXITCODE
    } catch {}
    Remove-Item $bf
    if ((0, 3, 4) -contains $st) {
      foreach ($l in $o) { Note $l }
      if ((0, 3) -contains $st) { exit 0 }
      continue
    }
    Note ("hcimig's own program cannot run here (status " + $st + '); trying with PowerShell')
    $useOwn = $false
  }
  $n = 0
  foreach ($u in ([string]$conf['url']).Split(' ')) {
    if (-not $u) { continue }
    $n++; if ($n -gt 2) { break }
    try {
      $rq = [Net.HttpWebRequest]::Create($u + '/api/tools-report')
      $rq.Method = 'POST'; $rq.Timeout = 10000; $rq.ReadWriteTimeout = 10000; $rq.KeepAlive = $false; $rq.Proxy = $null
      $rq.ContentType = 'application/json'; $rq.ContentLength = $bytes.Length
      $rq.Headers.Add('Authorization', 'HcimigTools ' + $conf['token'])
      $st = $rq.GetRequestStream(); $st.Write($bytes, 0, $bytes.Length); $st.Close()
      $rs = $rq.GetResponse(); $code = [int]$rs.StatusCode; $rs.Close()
      Note ('sent to ' + $u + ' (HTTP ' + $code + ')')
      $done = $true; break
    } catch {
      $code = 0
      try { $code = [int]$_.Exception.InnerException.Response.StatusCode } catch {}
      if ($code -ge 400 -and $code -lt 500) { Note ('refused by ' + $u + ' (HTTP ' + $code + '): the report code is not valid there any more'); $done = $true; break }
      Note ('not sent to ' + $u + ': ' + (Cut ([string]$_.Exception.Message) 200))
    }
  }
  if ($done) { break }
}
exit 0
REP
}

guest_has_virtio_serial() { # ROOT
  local k
  for k in "$1"/lib/modules/*/; do
    [ -e "${k}modules.dep" ] || continue
    grep -qs 'virtio_console' "${k}modules.builtin" && return 0
    [ -n "$(find "$k" -name 'virtio_console.ko*' -print -quit 2>/dev/null)" ] && return 0
  done
  grep -qs '^CONFIG_VIRTIO_CONSOLE=y' "$1"/boot/config-* 2>/dev/null && return 0
  return 1
}
tools_firstboot_linux() { # ROOT
  local root=$1 tools dst unit f rc="" t
  TOOLS_SCHEDULED=""
  [ "$(opt guest_tools 1)" = 1 ] || { log "guest tools: not asked for (switched off, in Settings or for this migration)"; return; }
  # Tools that came along with the copy (the source ran on this platform):
  # the step is placed all the same. The installer leaves them as they are,
  # and run-once.sh tells the platform that the new VM has them, which
  # nothing else would.
  if [ -e "$root/usr/local/VMOptimizationTools" ] || [ -L "$root/usr/local/VMOptimizationTools" ]; then
    log "guest tools: already installed in this system; the platform is told at the first start"; fact tools present "already installed"
  fi
  if [ ! -d "$root/etc/systemd/system" ] || { [ ! -e "$root/usr/lib/systemd/systemd" ] && [ ! -e "$root/lib/systemd/systemd" ]; }; then
    # No systemd. Such a system runs its rc.local at the end of every start
    # (Red Hat family: /etc/rc.d/rc.local, with /etc/rc.local a link to it;
    # Debian family: /etc/rc.local; SUSE: /etc/init.d/after.local). An
    # rc.local that exists but may not be run is left alone: making it
    # runnable would start whatever else its owner had switched off.
    # A SUSE runs after.local only, and runs it whatever its mode: an
    # rc.local there is run by nobody (the agent of builds before 2026-12-15
    # made one, and the tools' lines that went into it never ran).
    if [ -e "$root/etc/SuSE-release" ] && [ -d "$root/etc/init.d" ] && [ ! -L "$root/etc/init.d/after.local" ]; then
      rc=etc/init.d/after.local
    else
      for f in etc/rc.d/rc.local etc/rc.local etc/init.d/after.local; do
        [ -f "$root/$f" ] && [ ! -L "$root/$f" ] && { rc=$f; break; }
      done
    fi
    if [ -n "$rc" ] && [ "$rc" != etc/init.d/after.local ] && [ ! -x "$root/$rc" ]; then
      log "guest tools: this system does not start with systemd and its /$rc is not set to run; install the platform's tools by hand after its first start"
      fact tools state "not scheduled: no systemd, rc.local switched off"; return
    fi
    if [ -z "$rc" ]; then
      if [ -e "$root/etc/SuSE-release" ] && [ -d "$root/etc/init.d" ]; then rc=etc/init.d/after.local
      elif [ -d "$root/etc/rc.d/init.d" ]; then rc=etc/rc.d/rc.local
      elif [ -d "$root/etc/init.d" ] && [ -e "$root/etc/debian_version" ]; then rc=etc/rc.local
      else
        log "guest tools: this system does not start with systemd and has no rc.local; install the platform's tools by hand after its first start"
        fact tools state "not scheduled: no systemd"; return
      fi
    fi
  fi
  # The platform's tools talk to the host through a VirtIO serial port. A
  # system none of whose kernels has that driver (before 2.6.32; seen on
  # CentOS 5.4: the installer ended with "channelser.virtserial0.0 not exist
  # and does not support installation" at each of its three tries) cannot
  # run them: nothing is placed, and the job does not wait for a report.
  if ! guest_has_virtio_serial "$root"; then
    log "guest tools: not for this system (none of its kernels has the VirtIO serial driver the platform's tools need); nothing is placed in it"
    fact tools state "not scheduled: no VirtIO serial driver in this system's kernels"; return
  fi
  tools=$(tools_dir)
  if [ -z "$tools" ] || [ ! -f "$tools/install.sh" ] || [ ! -f "$tools/VMOptimizationToolsLinux.tar.gz" ]; then
    log "guest tools: no tools image with a Linux installer in a CD drive of this VM; install the platform's tools by hand after the first start"
    fact tools state "not scheduled: no tools image"; return
  fi
  dst="$root/var/lib/hcimig-tools"
  mkdir -p "$dst" || return
  for f in install.sh VMOptimizationToolsLinux.tar.gz busybox_x64 busybox_x86 sangfor-uos-ca-certificates.deb; do
    [ -f "$tools/$f" ] && cp -f "$tools/$f" "$dst/"
  done
  # Only systems with dpkg can take the .deb path of the installer.
  { [ -e "$root/usr/bin/dpkg" ] || [ -e "$root/bin/dpkg" ]; } && [ -f "$tools/VMOptimizationTools.deb" ] && cp -f "$tools/VMOptimizationTools.deb" "$dst/"
  cat > "$dst/run-once.sh" <<'RUN'
#!/bin/sh
# Placed by hcimig at migration: installs the platform's guest tools.
# No time limit anywhere: how long the installer takes depends on the system
# (it rebuilds the initramfs), so it is judged by how it ends, not by a
# clock. It runs beside the start of the system, which does not wait for it.
# Ended well: everything hcimig placed is removed. Not ended well (failed,
# or the system was switched off in the middle): it is tried again at the
# next start, three starts at most; after that the copies stay for a run by
# hand (cd /var/lib/hcimig-tools; ./install.sh).
D=/var/lib/hcimig-tools
U=/etc/systemd/system/hcimig-vmtools.service
LOG=/var/log/hcimig-vmtools.log
cd "$D" || exit 0
n=$(cat "$D/attempts" 2>/dev/null); case "$n" in ''|*[!0-9]*) n=0 ;; esac
n=$((n + 1)); echo "$n" > "$D/attempts"
# Reports to the manager (report.sh, only when the migration arranged it):
# never in the way of the install. The one at the start goes in the
# background; the last one of a run comes after the installer has ended.
# A manager that cannot be reached changes nothing here.
rep() { [ -f "$D/report.sh" ] && sh "$D/report.sh" "$@" </dev/null >/dev/null 2>&1; return 0; }
ev=try; [ "$n" = 1 ] && ev=start
rep "$ev" "$n" &
echo "$(date) hcimig: installing the platform's guest tools (install.sh -scmtinstall), try $n of 3" >> "$LOG"
l0=$(wc -l < "$LOG" 2>/dev/null); t0=$(date +%s 2>/dev/null)
bash ./install.sh -scmtinstall </dev/null >> "$LOG" 2>&1
rc=$?
secs=$(( $(date +%s 2>/dev/null || echo 0) - ${t0:-0} ))
echo "$(date) hcimig: installer ended with status $rc" >> "$LOG"
# The tools came along with the copy (the source ran on this platform
# already): the installer skips, and with it the one message that tells the
# platform they are there. HCI then shows "not installed" for tools that
# run (Ubuntu 14.04 on the lab, 2026-12-15). It is sent here with the tools'
# own program, as their installer does at its end.
if [ "$rc" = 0 ] && tail -n 1 /var/log/sangfor_vmtools_install.log 2>/dev/null | grep -q 'already installed, skip'; then
  case "$(uname -m)" in x86_64) a=x64 ;; aarch64) a=aarch64 ;; *) a=x86 ;; esac
  p=/usr/local/VMOptimizationTools/$a/vtp-sangfor-vmstools-install
  for i in 1 2 3 4 5 6; do
    [ -x "$p" ] || break
    if "$p" InstallSuccess </dev/null >/dev/null 2>&1; then
      echo "$(date) hcimig: the tools were installed already; the platform is told that this VM has them" >> "$LOG"; break
    fi
    sleep 10
  done
fi
if [ "$rc" != 0 ] && [ "$n" -lt 3 ]; then
  echo "$(date) hcimig: it is tried again at the next start of this system" >> "$LOG"
  rep failed "$n" "$rc" "$secs" "$l0" retry-next-start
  exit 0
fi
# The unit and the rc.local lines go only now. While the installer runs the
# unit's file has to stay: the installer reloads systemd, and a running unit
# whose file is gone is left with systemd's defaults (on the lab its time
# limit became 90 seconds and the installer was stopped in the middle, Rocky
# 9.6, 2026-12-03).
systemctl disable hcimig-vmtools.service >/dev/null 2>&1
rm -f "$U" /etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service
for f in /etc/rc.d/rc.local /etc/rc.local /etc/init.d/after.local; do
  [ -f "$f" ] && [ ! -L "$f" ] && grep -q 'hcimig-vmtools' "$f" 2>/dev/null && sed -i '/hcimig-vmtools/d' "$f"
done
# The last report; then the report code goes, whatever the result.
if [ "$rc" = 0 ]; then rep ok "$n" "$rc" "$secs" "$l0" done; else rep gave-up "$n" "$rc" "$secs" "$l0" left-for-a-run-by-hand; fi
rm -f "$D/report.conf" "$D/report.sh" "$D/hcimig-report" "$D"/.report-*
# Installed: the copies are not needed any more. Failed three times: they
# stay, so the installer can be run by hand.
[ "$rc" = 0 ] && cd / && rm -rf "$D"
exit 0
RUN
  tools_report_place "$dst" linux
  chmod 0755 "$dst/run-once.sh" "$dst/install.sh" 2>/dev/null
  if [ -n "$rc" ]; then
    # Two marked lines, before a closing "exit 0" when the file has one
    # (Debian's does). The run is put in the background: the start of the
    # system does not wait for the installer.
    t=$(mktemp)
    {
      if [ -f "$root/$rc" ]; then
        awk -v a='# hcimig-vmtools: placed by hcimig at migration; runs once and removes these two lines' \
            -v b='[ -x /var/lib/hcimig-tools/run-once.sh ] && /bin/sh /var/lib/hcimig-tools/run-once.sh >/dev/null 2>&1 & # hcimig-vmtools' '
          { line[NR] = $0; if ($0 ~ /^exit 0[ \t]*$/) last = NR }
          END { for (i = 1; i <= NR; i++) { if (i == last) { print a; print b }; print line[i] }
                if (!last) { print a; print b } }' "$root/$rc"
      else
        printf '%s\n' '#!/bin/sh' '# hcimig-vmtools: placed by hcimig at migration; runs once and removes these two lines' \
          '[ -x /var/lib/hcimig-tools/run-once.sh ] && /bin/sh /var/lib/hcimig-tools/run-once.sh >/dev/null 2>&1 & # hcimig-vmtools'
      fi
    } > "$t"
    if [ -f "$root/$rc" ]; then cat "$t" > "$root/$rc"; else cat "$t" > "$root/$rc" && chmod 0755 "$root/$rc"; fi
    rm -f "$t"
    label_like "$root/$rc" "$root/etc"
    label_like "$dst" "$root/var/lib"
    for f in "$dst"/*; do label_like "$f" "$root/var/lib"; done
    TOOLS_SCHEDULED=linux
    log "guest tools: the platform's tools will be installed by themselves at the first start of this system, from /$rc (no systemd here; result in /var/log/hcimig-vmtools.log)"
    fact tools state "scheduled for the first start"
    log "RESULT tools=scheduled"
    return
  fi
  unit="$root/etc/systemd/system/hcimig-vmtools.service"
  cat > "$unit" <<'UNIT'
[Unit]
Description=Install the platform's guest tools once (placed by hcimig at migration)
After=multi-user.target
ConditionPathExists=/var/lib/hcimig-tools/run-once.sh

[Service]
# simple, not oneshot: the start of the system does not wait for the
# installer, and no start time limit applies to it (how long it takes
# depends on the system; a limit stopped it in the middle on the lab).
Type=simple
ExecStart=/bin/sh /var/lib/hcimig-tools/run-once.sh
StandardInput=null
TimeoutStartSec=infinity

[Install]
WantedBy=multi-user.target
UNIT
  mkdir -p "$root/etc/systemd/system/multi-user.target.wants"
  ln -sf ../hcimig-vmtools.service "$root/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service"
  # SELinux: new files made from outside carry no label.
  label_like "$unit" "$root/etc/systemd/system"
  label_like "$root/etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service" "$root/etc/systemd/system"
  label_like "$dst" "$root/var/lib"
  for f in "$dst"/*; do label_like "$f" "$root/var/lib"; done
  TOOLS_SCHEDULED=linux
  log "guest tools: the platform's tools will be installed by themselves at the first start of this system (result in /var/log/hcimig-vmtools.log)"
  fact tools state "scheduled for the first start"
  log "RESULT tools=scheduled"
}

# tools_firstboot_windows ROOT CS: copies the installer into the system and
# sets TOOLS_SCHEDULED; the one-time service that runs it is placed by
# firstboot_windows (with the network settings, if there are any).
tools_firstboot_windows() {
  local root=$1 cs=$2 tools win dst e n hive
  TOOLS_SCHEDULED=""
  [ "$(opt guest_tools 1)" = 1 ] || { log "guest tools: not asked for (switched off, in Settings or for this migration)"; return; }
  tools=$(tools_dir)
  if [ -z "$tools" ] || [ ! -f "$tools/VMOptimizationTools.exe" ]; then
    log "guest tools: no tools image with a Windows installer in a CD drive of this VM; install the platform's tools by hand after the first start"
    fact tools state "not scheduled: no tools image"; return
  fi
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return
  # Windows before Vista / Server 2008 (XP, Server 2003: build below 6000):
  # the tools are left to a person. Learned on a real Windows Server 2003
  # R2 SP2 on the lab (2026-12-05): run unattended at the first start the
  # installer ends with status 0 and its failure file, three times over;
  # run by hand it asks for a restart of Windows in the middle ("and may
  # be required again during installation"), and from that moment the
  # console's keyboard and mouse are dead until the restart. Such a
  # Windows also has no PowerShell (nothing could be reported to the
  # manager, which would wait for a result that never comes) and no
  # pnputil. The system starts without the tools: its disk driver is put
  # in offline (winvirtio) and the network card is one it knows.
  local swh bld
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  if [ -n "${bld:-}" ] && [ "$bld" -lt 6000 ]; then
    log "guest tools: not installed by hcimig on this Windows (build $bld, older than Windows Vista / Server 2008): the platform's installer asks for restarts there and cannot be watched from outside. Install the tools by hand at the VM's console after the first start, when a restart suits"
    fact tools state "not scheduled: Windows older than Vista / Server 2008; install the platform's tools by hand"
    return
  fi
  # No "already installed" check on Windows: the only sign found so far,
  # Sangfor's service sftoolservice, is also left by the installer's
  # /scmtinstall mode, which did NOT give working tools on the lab. It is
  # only noted, and the installer runs.
  hive=$(ci "$win" System32 config SYSTEM 2>/dev/null) && hivexget "$hive" "\\$cs\\Services\\sftoolservice" Start >/dev/null 2>&1 && {
    log "guest tools: this system already has Sangfor's service sftoolservice (an earlier install of the tools, possibly incomplete); the installer runs anyway"
    fact tools sftoolservice "present before the migration"
  }
  win_fresh_dir "$win" hcimig-vmtools || { warn "guest tools: the folder for the installer could not be made new in the system; the tools are not installed by hcimig"; return; }
  dst=$WIN_DIR
  # Everything of the image except the Linux packages.
  for e in "$tools"/*; do
    n=${e##*/}
    case "$n" in
      *.deb|*.tar.gz|ModulesUpdate|busybox_*|install.sh|README*|LinuxUpdate.XML) continue ;;
    esac
    cp -rf "$e" "$dst/" 2>/dev/null
  done
  [ -f "$dst/VMOptimizationTools.exe" ] || { warn "guest tools: the installer could not be copied into the system"; return; }
  if win_lock_tree "$dst"; then fact tools folder_rights "set offline and read back ($WIN_LOCK)"
  else fact tools folder_rights "not set offline"; log "guest tools: the rights of the installer's folder could not be set offline; the first-start script sets them"; fi
  # The installer's mode. Learned on a real Windows Server 2022 on HCI 6.12
  # (2026-12-02): "/scmtinstall" (the mode Sangfor's own migration tool
  # uses on the SOURCE, before it migrates) ends with status 0 but only
  # places a helper service that stops again at once; no driver for HCI's
  # communication device (virtio-serial) is installed and HCI keeps showing
  # "vmTools is not installed". "/quiet", the ordinary unattended install,
  # installs the drivers and the agent, and HCI reports the tools within a
  # minute, without a restart. The virtio-serial driver is also offered to
  # Windows beforehand from the copy next to the disk driver: installed by
  # hand that way it went onto the device without a question.
  #
  # The script. Learned on a real Windows Server (2026-12-02): run half a
  # minute into the start of Windows, the installer fails ("... to register
  # service"), still ends with status 0, and leaves its reason in
  # %SystemRoot%\Temp\VMOptimizationToolsInstallResult; run a few minutes
  # later it goes through. So the script waits, takes that file (not the
  # status) as the sign of failure, and tries again a few times.
  #   - A start of Windows that ends before the installer was started (for
  #     example a restart for new hardware) is repeated at the next start,
  #     at most five times.
  #   - Once the installer was started and Windows went down under it (it
  #     may restart Windows itself), it is never started again.
  #   - The wait before the installer counts only when it really waited.
  #     Lab, 2026-12-10 (Windows Server 2022 from Hyper-V): Windows went
  #     down for its restart for the new disk device 40 s into the wait,
  #     the wait ended, the script still wrote "installer started", was
  #     ended a moment later, and the next start read "Windows restarted
  #     while the installer ran": the tools were never installed. A wait
  #     that ends with an error now leaves no mark, and the next start of
  #     Windows begins again.
  # The script itself is written by firstboot_windows (tools_cmd_lines).
  TOOLS_SCHEDULED=windows
  log "guest tools: the platform's tools will be installed by themselves at the first start of this Windows (result in %SystemRoot%\\Temp\\hcimig-vmtools.log)"
  fact tools state "scheduled for the first start"
  log "RESULT tools=scheduled"
}

# net_again_lines: the fixed network settings once more, for a card that had
# no driver at the first go (the lab, 2026-12-15, Windows 7: the installer
# brought it two minutes after the ten minutes were over). Before the report
# to the manager, which needs the network. setlocal: the network part has
# counters of its own with the same names.
net_again_lines() {
  [ -n "${NET_SCHEDULED:-}" ] || return 0
  printf '%s\r\n' \
    'if defined PARTS if exist "%FB%\hcimig-net-again.cmd" setlocal' \
    'if defined PARTS if exist "%FB%\hcimig-net-again.cmd" set NAGAIN=1' \
    'if defined PARTS if exist "%FB%\hcimig-net-again.cmd" call "%FB%\hcimig-net-again.cmd"' \
    'if defined NAGAIN del /f /q "%FB%\hcimig-net-again.cmd"' \
    'if defined NAGAIN endlocal'
}

# tools_cmd_lines: the tools part of the first-start script (see
# firstboot_windows), Windows line ends. Its commands and their order are
# the ones proven on the lab on 2026-12-02. New since: after a good install
# the copy of the tools image (the size of the image) is removed, unless a
# Run entry of Windows points into it; after a failure it stays, for a run
# by hand.
tools_cmd_lines() {
  printf '%s\r\n' \
    'cd /d "%SystemRoot%\Temp\hcimig-vmtools"' \
    'if exist hcimig-started.flag goto interrupted' \
    'echo x>> hcimig-starts.txt' \
    'set N=0' \
    'for /f %%a in ('"'"'find /c "x" ^< hcimig-starts.txt'"'"') do set N=%%a' \
    'if %N% GTR 5 goto toomany' \
    'rem What the reporter itself prints (nothing, when all is well) goes to the log: a reporter that cannot even start says why there.' \
    '%REP% start 0 na na %N% <nul >> "%LOG%" 2>&1' \
    'echo %DATE% %TIME% hcimig: start %N% of Windows; waiting until it has finished starting >> "%LOG%"' \
    'ping -n 61 127.0.0.1 >nul' \
    'set WAITRC=%ERRORLEVEL%' \
    'rem A wait that ended with an error did not wait: Windows is going down (it restarts itself once for new hardware), or ping cannot run here.' \
    'rem A second way to wait tells the two apart; when Windows is going down it fails at once too, and this start does not count as an install.' \
    'if not "%WAITRC%"=="0" powershell -NoProfile -Command "Start-Sleep -Seconds 60" >nul 2>&1 && set WAITRC=0' \
    'if not "%WAITRC%"=="0" goto waitcut' \
    'echo x> hcimig-started.flag' \
    'set TRY=0' \
    ':again' \
    'set /a TRY+=1' \
    '%REP% try %TRY% <nul >> "%LOG%" 2>&1' \
    'if exist "%RES%" del /f /q "%RES%" >nul 2>&1' \
    'rem pnputil of Windows 10 and Server 2016 and newer; the older form for Windows 7, 8 and Server 2008 R2, 2012.' \
    'rem The version decides: the new form on an old Windows only prints its usage screen into the log (lab, Windows 7).' \
    'set VIOSER=%SystemRoot%\Drivers\hcimig-virtio\vioserial\vioser.inf' \
    'set PNPNEW=0' \
    'ver | find "Version 10." >nul && set PNPNEW=1' \
    'if exist "%VIOSER%" echo %DATE% %TIME% hcimig: adding the serial-port driver first; if Windows does not take it here, the installer below brings its own >> "%LOG%"' \
    'if exist "%VIOSER%" if "%PNPNEW%"=="1" pnputil /add-driver "%VIOSER%" /install >> "%LOG%" 2>&1' \
    'if exist "%VIOSER%" if "%PNPNEW%"=="0" pnputil -i -a "%VIOSER%" >> "%LOG%" 2>&1' \
    'rem Windows Vista / Server 2008: the installer is a 32-bit program there and, run by the system account, puts the disk driver' \
    'rem where the 64-bit Windows does not look for it ("Failed to install FastIO disk driver"). A driver Windows already has passes.' \
    'set WLH=0' \
    'ver | find "Version 6.0." >nul && set WLH=1' \
    'if "%WLH%"=="1" for %%d in (viostor vioscsi netkvm balloon) do if exist "%SystemRoot%\Drivers\hcimig-virtio\%%d\%%d.inf" pnputil -i -a "%SystemRoot%\Drivers\hcimig-virtio\%%d\%%d.inf" >> "%LOG%" 2>&1' \
    'echo %DATE% %TIME% hcimig: VMOptimizationTools.exe /quiet (attempt %TRY%) >> "%LOG%"' \
    'VMOptimizationTools.exe /quiet >> "%LOG%" 2>&1' \
    'set RC=%ERRORLEVEL%' \
    'echo %DATE% %TIME% hcimig: installer ended with status %RC% >> "%LOG%"' \
    'if not exist "%RES%" goto installed' \
    'echo %DATE% %TIME% hcimig: the installer reports a failure: >> "%LOG%"' \
    'type "%RES%" >> "%LOG%" 2>&1' \
    'echo.>> "%LOG%"' \
    'if %TRY% GEQ 5 goto failed' \
    '%REP% failed %TRY% %RC% vendor-result-file <nul >> "%LOG%" 2>&1' \
    'ping -n 61 127.0.0.1 >nul' \
    'goto again' \
    ':installed' \
    'echo %DATE% %TIME% hcimig: RESULT installed (attempt %TRY%) >> "%LOG%"'
  net_again_lines
  printf '%s\r\n' \
    '%REP% ok %TRY% %RC% na <nul >> "%LOG%" 2>&1' \
    'cd /d "%SystemRoot%\Temp"' \
    'reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\Run" 2>nul | find /i "hcimig-vmtools" >nul && goto keepcopy' \
    'reg query "HKLM\SOFTWARE\Microsoft\Windows\CurrentVersion\RunOnce" 2>nul | find /i "hcimig-vmtools" >nul && goto keepcopy' \
    'reg query "HKLM\SOFTWARE\Wow6432Node\Microsoft\Windows\CurrentVersion\Run" 2>nul | find /i "hcimig-vmtools" >nul && goto keepcopy' \
    'reg query "HKLM\SOFTWARE\Wow6432Node\Microsoft\Windows\CurrentVersion\RunOnce" 2>nul | find /i "hcimig-vmtools" >nul && goto keepcopy' \
    'rd /s /q "%SystemRoot%\Temp\hcimig-vmtools" >> "%LOG%" 2>&1' \
    'if exist "%SystemRoot%\Temp\hcimig-vmtools" echo %DATE% %TIME% hcimig: the copy of the tools image could not be removed completely >> "%LOG%"' \
    'if not exist "%SystemRoot%\Temp\hcimig-vmtools" echo %DATE% %TIME% hcimig: the copy of the tools image was removed >> "%LOG%"' \
    'goto remove' \
    ':keepcopy' \
    'echo %DATE% %TIME% hcimig: the copy of the tools image is kept: a Run entry of Windows points into it >> "%LOG%"' \
    'goto remove' \
    ':failed' \
    'echo %DATE% %TIME% hcimig: RESULT failed after %TRY% attempts; install the tools by hand >> "%LOG%"' \
    '%REP% gave-up %TRY% %RC% vendor-result-file <nul >> "%LOG%" 2>&1' \
    'goto remove' \
    ':waitcut' \
    'echo %DATE% %TIME% hcimig: the wait before the installer was cut short (Windows is going down, as it does once for new hardware): the installer was not started; the next start of Windows tries again >> "%LOG%"' \
    'exit /b 0' \
    ':interrupted' \
    'echo %DATE% %TIME% hcimig: RESULT unknown: Windows restarted while the installer ran; it is not started again >> "%LOG%"'
  net_again_lines
  printf '%s\r\n' \
    '%REP% gave-up 0 na restarted-during-install <nul >> "%LOG%" 2>&1' \
    'goto remove' \
    ':toomany' \
    'echo %DATE% %TIME% hcimig: RESULT not installed: Windows ended five times before the installer could start >> "%LOG%"' \
    '%REP% gave-up 0 na windows-ended-before-install <nul >> "%LOG%" 2>&1'
}

# win_quiet_hw ROOT: Windows before Vista / Server 2008 (XP, Server 2003)
# opens its "Found New Hardware" wizard at EVERY sign-in of an administrator
# for each device it has no driver for, until somebody clicks through the
# wizard to its last page. On the new platform such a Windows always has a
# few: seen on a Windows Server 2003 R2 SP2 on the lab (2026-12-06), the
# platform's channel for its tools (PCI 1AF4:1003), its USB 3.0 controller
# (PCI 1033:0194) and QEMU's configuration device (ACPI QEMU0002); the
# wizard's process (rundll32 newdev.dll,ClientSideInstall) ran in every
# console session. With ConfigFlags 0x40 on those three devices (the value
# the wizard's own last page, "do not prompt me again", sets) the next
# sign-in had no wizard and the devices stood in Device Manager as "no
# driver" (code 28).
# The device entries do not exist before the first start on the new
# hardware, so this is done there, by the one-time service: a script that
# sets the value on devices that (1) have one of the IDs below, all of them
# devices of the platform that are of no use without the platform's tools,
# and (2) have no driver. A network card, a disk controller and every other
# device are never touched: there a missing driver is something a person
# must see. Switch: quiet_new_hardware=0.
#
# Never a device a driver was copied in for (owner, 2026-12-06: a device is
# given its driver, not silenced). The first version marked every device of
# the list that had no driver at the first start, and so also the serial
# port, whose driver lay ready and had only been refused for its signature
# (win_trust_drivers), and the USB 3.0 controller, whose driver the tools
# image carries (win_virtio). Now the IDs that a copied driver package names
# are taken off the list here, before the script is written: on a Windows
# Server 2003 with the tools image of the lab that leaves QEMU's
# configuration device, for which the image has a driver from Windows 7 on
# only.
HW_SCHEDULED=""
HW_QUIET_IDS=""
HW_IDS='VEN_1AF4&DEV_1002 VEN_1AF4&DEV_1003 VEN_1AF4&DEV_1005 VEN_1AF4&DEV_1043 VEN_1AF4&DEV_1044 VEN_1AF4&DEV_1045 VEN_1033&DEV_0194 VEN_1B36&DEV_000D QEMU0002'
HW_QUIET=""
win_quiet_hw() {
  local root=$1 win swh bld
  HW_SCHEDULED=""; HW_QUIET=""; HW_QUIET_IDS=""
  [ "$(opt quiet_new_hardware 1)" = 1 ] || { log "new hardware: Windows is left to ask about devices without a driver (quiet_new_hardware=0)"; return 0; }
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  # Vista / Server 2008 and later do not ask at every sign-in, and there
  # the platform's tools bring the drivers.
  [ -n "${bld:-}" ] && [ "$bld" -lt 6000 ] || return 0
  local dst id keep="" have=""
  dst=$(ci "$win" Drivers hcimig-virtio 2>/dev/null) || dst=""
  for id in $HW_IDS; do
    # INF files are plain text or UTF-16: without the zero bytes both read alike.
    if [ -n "$dst" ] && cat "$dst"/*/*.[iI][nN][fF] 2>/dev/null | tr -d '\000' | grep -qiF -- "$id"; then have="$have $id"; else keep="$keep $id"; fi
  done
  HW_QUIET_IDS=${keep# }
  [ -n "$have" ] && log "new hardware: a driver from the platform's tools image was copied in for:$have. Windows installs it by itself at the first start; these devices are never marked \"do not ask again\""
  [ -n "$HW_QUIET_IDS" ] || { log "new hardware: a driver was copied in for every device of the platform this Windows (build $bld) may meet; nothing is marked \"do not ask again\""; fact registry quiet_new_hardware "not needed: a driver is in place for each (build $bld)"; return 0; }
  HW_SCHEDULED=1; HW_QUIET=1
  log "new hardware: this Windows (build $bld) would open its \"Found New Hardware\" wizard at every administrator sign-in for a device it has no driver for. No driver for this Windows exists for: $HW_QUIET_IDS. At the first start those of them that the VM has are marked \"do not ask again\" (result in %SystemRoot%\\Temp\\hcimig-hw.log; undo in Device Manager: \"Reinstall driver\")"
  fact registry quiet_new_hardware "scheduled for the first start (build $bld): $HW_QUIET_IDS"
}
# win_usb_pointer ROOT HIVE CS REGFILE: Windows before Vista / Server 2008
# and the platform's USB pointer device. Sangfor HCI attaches a USB tablet
# (USB\VID_0627&PID_0001) to a VM for as long as the VM's web console is
# open. Lab, Server 2003 R2 SP2, two migrated VMs: with that device driven by
# Windows' own HID driver a restart or shutdown never finished (empty grey
# screen, the system idle, only a power-off from the platform ends it: 8 of
# 8, with nobody signed in too, with the PIC and with the APIC HAL, with
# USB selective suspend switched off too); with the console closed, so the
# device absent, it always finished (5 of 5 right after, 80 and more in the
# series before); and with the device attached but disabled in Windows it
# finished as well (3 of 3 disabled after Windows had installed it, 3 of 3
# disabled before Windows had ever seen it). It was not the Virtual PC
# additions, not the Shutdown Event Tracker and not the Found New Hardware
# wizard, which were suspected first.
# So the device is disabled in Windows: ConfigFlags bit 1, the value
# "Disable" in Device Manager sets. Here, offline, for the name the
# platform gives the device on its standard board (the same on both lab
# VMs); and at the first start, by the one-time script, for every entry of
# that device Windows already has under another name (another board: such
# an entry takes effect from the next start). The web console's pointer
# then works as a PS/2 mouse. A source that has such an entry already (it
# ran on this platform before) keeps its other flags. Undo: Device Manager,
# "Enable" on the device. Switch: usb_pointer_off=0.
USBPTR_ID='Vid_0627&Pid_0001'
USBPTR_INST='28754-0000:00:18.7-7'
HW_POINTER=""
win_usb_pointer() {
  local root=$1 hive=$2 cs=$3 reg=$4 win swh bld cur new key
  HW_POINTER=""
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  [ -n "${bld:-}" ] && [ "$bld" -lt 6000 ] || return 0
  if [ "$(opt usb_pointer_off 1)" != 1 ]; then
    log "USB pointer: left as it is (usb_pointer_off=0). On Sangfor HCI close the web console of this VM before every shutdown or restart of this Windows (build $bld): with the console open the platform attaches a USB pointer device, and Windows of this age then does not finish shutting down"
    fact registry usb_pointer "left on (usb_pointer_off=0)"
    return 0
  fi
  key="\\$cs\\Enum\\USB\\$USBPTR_ID\\$USBPTR_INST"
  if cur=$(hivexget "$hive" "$key" ConfigFlags 2>/dev/null) && [ -n "$cur" ]; then
    cur=$(( $(printf '%s' "$cur" | tr -dc '0-9a-fA-Fx') )); new=$(( cur | 1 ))
  elif hivexsh "$hive" <<<"cd $key" >/dev/null 2>&1; then
    new=1
  else
    new=$(( 0x41 )) # a new entry: disabled, and not asked about at sign-in
  fi
  regchain 'HKEY_LOCAL_MACHINE\SYSTEM' "$cs" Enum USB "$USBPTR_ID" >> "$reg"
  printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Enum\\USB\\%s\\%s]\r\n"ConfigFlags"=dword:%08x\r\n\r\n' "$cs" "$USBPTR_ID" "$USBPTR_INST" "$new" >> "$reg"
  HW_POINTER=1; HW_SCHEDULED=1
  log "USB pointer: this Windows (build $bld) does not finish a shutdown or restart while it drives the USB pointer device that Sangfor HCI attaches whenever the web console of the VM is open (proven on the lab with Server 2003). That device is disabled in this Windows (ConfigFlags bit 1, as \"Disable\" in Device Manager): the web console's pointer works as a PS/2 mouse instead. Undo: Device Manager, \"Enable\" on the device, or usb_pointer_off=0 before the migration. On a board where the platform names the device differently, the first start disables the entries Windows has by then (%SystemRoot%\\Temp\\hcimig-hw.log), from the next start on: until then close the web console before a shutdown or restart"
  fact registry usb_pointer "disabled (build $bld; ConfigFlags $(printf '0x%x' "$new") on USB\\$USBPTR_ID\\$USBPTR_INST)"
}
# hw_cmd_lines: the script for that, Windows line ends.
hw_cmd_lines() {
  local id find=""
  for id in ${HW_QUIET_IDS:-$HW_IDS}; do find="$find /c:\"$id\""; done
  printf '%s\r\n' \
    '@echo off' \
    'rem Placed by hcimig at migration, run once at the first start as the system account.' \
    'rem Windows before Vista opens "Found New Hardware" at every administrator sign-in for a' \
    'rem device without a driver. This marks the devices of the new platform for which no' \
    'rem driver for this Windows exists, and only while they have none, as "do not ask again":' \
    'rem ConfigFlags 0x40, the value the last page of that wizard sets. Undo: Device Manager,' \
    'rem "Reinstall driver" on the device, or delete the value named in hcimig-hw.log.' \
    'rem It also keeps Windows from driving the USB pointer device that the platform attaches' \
    'rem while the web console of the VM is open (USB\VID_0627&PID_0001): with it a Windows of' \
    'rem this age does not finish a shutdown or restart. ConfigFlags bit 1, what "Disable" in' \
    'rem Device Manager sets. Undo: Device Manager, "Enable" on the device.' \
    'set HWLOG=%SystemRoot%\Temp\hcimig-hw.log' \
    'echo %DATE% %TIME% hcimig: devices of the new platform >> "%HWLOG%"' \
    'call :all' \
    'rem Once more when Windows has gone through its new devices.' \
    'ping -n 91 127.0.0.1 >nul' \
    'call :all' \
    'echo %DATE% %TIME% hcimig: done >> "%HWLOG%"' \
    'goto :eof' \
    ':all'
  [ -n "${HW_QUIET:-}" ] && printf '%s\r\n' 'call :scan'
  [ -n "${HW_POINTER:-}" ] && printf '%s\r\n' 'call :pointer'
  printf '%s\r\n' \
    'goto :eof' \
    ':pointer' \
    "for /f \"delims=\" %%I in ('reg query \"HKLM\\SYSTEM\\CurrentControlSet\\Enum\\USB\\$USBPTR_ID\" 2^>nul ^| findstr /i /b /c:\"HKEY_\"') do if /i not \"%%I\"==\"HKEY_LOCAL_MACHINE\\SYSTEM\\CurrentControlSet\\Enum\\USB\\$USBPTR_ID\" call :ptroff \"%%I\"" \
    'goto :eof' \
    ':ptroff' \
    'set CF=0' \
    "for /f \"tokens=3\" %%F in ('reg query \"%~1\" /v ConfigFlags 2^>nul ^| findstr /i \"ConfigFlags\"') do set CF=%%F" \
    'set /a "BIT=%CF% & 1"' \
    'if "%BIT%"=="1" goto :eof' \
    'set /a "NEW=%CF% | 1"' \
    'reg add "%~1" /v ConfigFlags /t REG_DWORD /d %NEW% /f >nul 2>&1 && echo %DATE% %TIME% hcimig: the platform USB pointer device is disabled in Windows from its next start or the next time it is attached, until then close the web console of the VM before a shutdown or restart: "%~1" >> "%HWLOG%"' \
    'goto :eof' \
    ':scan' \
    "for %%B in (PCI ACPI) do for /f \"delims=\" %%D in ('reg query \"HKLM\\SYSTEM\\CurrentControlSet\\Enum\\%%B\" 2^>nul ^| findstr /i$find') do for /f \"delims=\" %%I in ('reg query \"%%D\" 2^>nul ^| findstr /i /b /c:\"HKEY_\"') do if /i not \"%%I\"==\"%%D\" call :quiet \"%%I\"" \
    'goto :eof' \
    ':quiet' \
    'reg query "%~1" /v Service >nul 2>&1 && goto :eof' \
    'reg query "%~1" /v Driver >nul 2>&1 && goto :eof' \
    'reg query "%~1" /v ConfigFlags 2>nul | findstr /i /c:"0x40" >nul && goto :eof' \
    'reg add "%~1" /v ConfigFlags /t REG_DWORD /d 64 /f >nul 2>&1 && echo %DATE% %TIME% hcimig: ConfigFlags 0x40 set, Windows will not ask about it again: "%~1" >> "%HWLOG%"' \
    'goto :eof'
}

# win_dead_stores ROOT: the stores of the source's shadow copies that the
# copy did not read.
#
# A Windows agent does not read the files in which Windows keeps its shadow
# copies (System Volume Information\{id}{3808876b-...}): Windows drops the
# shadow copies of a copied volume at its first start whatever was copied
# (Volsnap 29, "aborted during detection"), so reading them at every copy
# was time for nothing. On the new VM the files are still there with their
# size, holding zeros, and nothing removes them: Windows only gives the
# shadow copies up (lab, Windows Server 2022, release 76: 35 files, 4.2 GiB
# on a 40 GiB volume; a file server keeps tens of gigabytes there). The
# agent says so in the option shadow_stores_not_read; without it nothing is
# done here, since a copy that read them may well have brought shadow
# copies that work.
#
# They cannot be taken away here: only the system volume is open, and
# whether Windows gave them up is known only once it runs. So the one-time
# service does it at the first start: it asks Windows for its shadow copies
# (vssadmin list shadows), and only when there is none it deletes the
# store files of every volume, never the catalogue (the file named
# {3808876b-...} alone). A store Windows still uses is held open by it and
# cannot be deleted. Log: %SystemRoot%\Temp\hcimig-vss.log.
# Switch: drop_dead_shadow_storage=0.
VSS_SCHEDULED=""
VSS_SUFFIX='{3808876b-c176-4e48-b7ae-04046e6cc752}'
win_dead_stores() {
  local root=$1 win swh bld left
  VSS_SCHEDULED=""
  left=$(opt shadow_stores_not_read "")
  [ -n "$left" ] || return 0
  if [ "$(opt drop_dead_shadow_storage 1)" != 1 ]; then
    log "shadow copy storage: $left of the source's shadow copies were not read and stay on the new VM as files of zeros in System Volume Information (drop_dead_shadow_storage=0). Windows has no use for them; they take their size from the free space until somebody deletes them"
    fact registry dead_shadow_storage "left on the new VM: $left (drop_dead_shadow_storage=0)"
    return 0
  fi
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  if [ -z "${bld:-}" ] || [ "$bld" -lt 6000 ]; then
    log "shadow copy storage: $left of the source's shadow copies were not read and stay on the new VM as files of zeros in System Volume Information: removing them at the first start is not built for this Windows (build ${bld:-unknown})"
    fact registry dead_shadow_storage "left on the new VM: $left (not built for build ${bld:-unknown})"
    return 0
  fi
  VSS_SCHEDULED=1
  log "shadow copy storage: $left of the source's shadow copies were not read; on the new VM they are files of zeros in System Volume Information that Windows has no use for. At the first start, once Windows has given up the shadow copies that came along with the disks (it always does), these files are deleted on every volume; when Windows still lists a shadow copy nothing is deleted (result in %SystemRoot%\\Temp\\hcimig-vss.log)"
  fact registry dead_shadow_storage "removal scheduled for the first start: $left"
}
# vss_cmd_lines: the script for that, Windows line ends.
vss_cmd_lines() {
  printf '%s\r\n' \
    '@echo off' \
    'rem Placed by hcimig at migration, run once at the first start as the system account.' \
    'rem The copy did not read the files in which the source kept its shadow copies: here' \
    'rem they hold zeros. Windows gives up the shadow copies of a copied volume at its first' \
    'rem start and leaves the files behind. This deletes them, on every volume, when Windows' \
    'rem lists no shadow copy at all; the catalogue is never touched.' \
    'set VSLOG=%SystemRoot%\Temp\hcimig-vss.log' \
    'set VSTMP=%SystemRoot%\Temp\hcimig-vss.tmp' \
    'set VSSFX='"$VSS_SUFFIX" \
    'echo %DATE% %TIME% hcimig: shadow copy storage that came along with the disks >> "%VSLOG%"' \
    'if not exist "%SystemRoot%\System32\vssadmin.exe" goto vsnotool' \
    'rem Windows gives the copied shadow copies up while it starts; a moment for that.' \
    'ping -n 31 127.0.0.1 >nul' \
    '"%SystemRoot%\System32\vssadmin.exe" list shadows > "%VSTMP%" 2>&1' \
    'set VSOK=0' \
    'for /f %%a in ('"'"'find /c /i "vssadmin" ^< "%VSTMP%"'"'"') do set VSOK=%%a' \
    'set VSN=0' \
    'for /f %%a in ('"'"'find /c "{" ^< "%VSTMP%"'"'"') do set VSN=%%a' \
    'del /f /q "%VSTMP%" >nul 2>&1' \
    'if "%VSOK%"=="0" goto vsnotool' \
    'if not "%VSN%"=="0" goto vsalive' \
    'set VSC=0' \
    'for /f "tokens=*" %%v in ('"'"'mountvol ^| find "\\?\Volume{"'"'"') do call :vsvol "%%v"' \
    'echo %DATE% %TIME% hcimig: done, %VSC% file[s] looked at >> "%VSLOG%"' \
    'goto :eof' \
    ':vsnotool' \
    'echo %DATE% %TIME% hcimig: Windows could not be asked for its shadow copies [vssadmin]: nothing deleted >> "%VSLOG%"' \
    'goto :eof' \
    ':vsalive' \
    'echo %DATE% %TIME% hcimig: Windows lists shadow copies: their storage is left alone, nothing deleted >> "%VSLOG%"' \
    'goto :eof' \
    ':vsvol' \
    'for /f "delims=" %%f in ('"'"'dir /a:-d /b "%~1System Volume Information\{*}%VSSFX%" 2^>nul'"'"') do call :vsfile "%~1System Volume Information\%%f"' \
    'goto :eof' \
    ':vsfile' \
    'set /a VSC+=1' \
    'set VSZ=%~z1' \
    'del /f /a /q "%~1" >nul 2>&1' \
    'if exist "%~1" echo %DATE% %TIME% hcimig: left, Windows did not let it be deleted: "%~1" >> "%VSLOG%"' \
    'if not exist "%~1" echo %DATE% %TIME% hcimig: deleted "%~1", %VSZ% bytes >> "%VSLOG%"' \
    'goto :eof'
}

# The disks of the new VM, online at its first start.
#
# Windows (Vista / Server 2008 and later) brings a disk it meets in a
# place it has not seen a disk in before online or not by its "new disk
# policy" (SAN policy: Services\partmgr\Parameters, SanPolicy: 1 online,
# 2 offline for shared buses, 3 offline, 4 offline for internal disks).
# With 2, what server editions come with, a VirtIO disk counts as a shared
# one. On the new platform a migrated system meets its data disks in new
# places, so they come up offline and read-only: the volumes on them are
# missing until somebody brings each disk online by hand (seen on the lab,
# 2026-12-07, Windows Server 2022: one of five data disks). The system's
# own disk is never held back.
#
# So the copied registry says "online" for the first start, when Windows
# meets the disks and remembers each as online, and the one-time service
# then puts back what the source had (the value, or no value). A disk that
# was held offline on the source is not told apart here: it comes online
# with the others where its place is new. Nothing when the policy is
# "online" already, on a Windows before Vista (no such policy), or when
# the VM has one disk. Log: %SystemRoot%\Temp\hcimig-disks.log.
# Switch: fix_disks_online=0.
DISKS_SCHEDULED=""; DISKS_OLD=""
win_policy_name() {
  case "$1" in
    1) echo 'online' ;; 2) echo 'offline for shared buses' ;; 3) echo 'offline' ;; 4) echo 'offline for internal disks' ;;
    '') echo 'not set' ;; *) echo "value $1" ;;
  esac
}
win_disks_online() { # ROOT HIVE CS REGFILE
  local root=$1 hive=$2 cs=$3 reg=$4 win swh bld old K='HKEY_LOCAL_MACHINE\SYSTEM'
  DISKS_SCHEDULED=""; DISKS_OLD=""
  case "${NDISK:-}" in ''|*[!0-9]*|0|1) return 0 ;; esac
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  [ -n "${bld:-}" ] && [ "$bld" -ge 6000 ] || return 0
  old=$(hivexget "$hive" "\\$cs\\Services\\partmgr\\Parameters" SanPolicy 2>/dev/null | tr -dc '0-9' | cut -c1-9)
  if [ "$old" = 1 ]; then
    fact registry new_disk_policy "online already: nothing to do"
    return 0
  fi
  if [ "$(opt fix_disks_online 1)" != 1 ]; then
    log "disks: this Windows brings a disk it meets in a new place online by its new-disk policy, which is \"$(win_policy_name "$old")\" here, and nothing is done about it (fix_disks_online=0): data disks of the new VM may come up offline; bring them online in Disk Management"
    fact registry new_disk_policy "left as it is: $(win_policy_name "$old") (fix_disks_online=0)"
    return 0
  fi
  regchain "$K" "$cs" Services partmgr Parameters >> "$reg"
  printf '[%s\\%s\\Services\\partmgr\\Parameters]\r\n"SanPolicy"=dword:00000001\r\n\r\n' "$K" "$cs" >> "$reg"
  DISKS_SCHEDULED=1; DISKS_OLD=$old
  log "disks: this Windows brings a disk it meets in a new place online by its new-disk policy, which is \"$(win_policy_name "$old")\" here, and the new VM's $((NDISK-1)) data disk(s) may be in new places. For the first start the policy is \"online\", so that they come up as they were; the first start then puts back what the source had (log %SystemRoot%\\Temp\\hcimig-disks.log). A disk that was held offline on the source may come online with them"
  fact registry new_disk_policy "online for the first start, then back to: $(win_policy_name "$old")"
}
# disks_cmd_lines: the script that puts the policy back, Windows line ends.
disks_cmd_lines() {
  local old=$DISKS_OLD san=""
  case "$old" in 2) san=OfflineShared ;; 3) san=OfflineAll ;; 4) san=OfflineInternal ;; esac
  printf '%s\r\n' \
    '@echo off' \
    'rem Placed by hcimig at migration, run once at the first start as the system account.' \
    'rem For this first start the new-disk policy of this Windows [SAN policy] was set to' \
    'rem online, so that the disks of the new VM came up as they were on the source. Windows' \
    'rem has met them by now and remembers each as online. This puts the policy back to what' \
    'rem the source had, and writes the list of disks into the log.' \
    'set DKLOG=%SystemRoot%\Temp\hcimig-disks.log' \
    'set DKTMP=%SystemRoot%\Temp\hcimig-disks.tmp' \
    'set DKKEY=HKLM\SYSTEM\CurrentControlSet\Services\partmgr\Parameters' \
    'echo %DATE% %TIME% hcimig: the new-disk policy was online for this first start; what the source had: '"$(win_policy_name "$old")"' >> "%DKLOG%"' \
    'rem A moment for Windows to meet every disk.' \
    'ping -n 21 127.0.0.1 >nul'
  if [ -n "$old" ]; then
    printf '%s\r\n' 'reg add "%DKKEY%" /v SanPolicy /t REG_DWORD /d '"$old"' /f >> "%DKLOG%" 2>&1'
  else
    printf '%s\r\n' 'reg delete "%DKKEY%" /v SanPolicy /f >> "%DKLOG%" 2>&1'
  fi
  printf '%s\r\n' \
    'if errorlevel 1 echo %DATE% %TIME% hcimig: the policy could NOT be put back: it stays online; set it with diskpart, command san >> "%DKLOG%"' \
    'if not exist "%SystemRoot%\System32\diskpart.exe" goto dkend'
  # The running Windows too, where the value has a name diskpart knows.
  [ -n "$san" ] && printf '%s\r\n' 'echo san policy='"$san"'> "%DKTMP%"'
  printf '%s\r\n' \
    'echo list disk>> "%DKTMP%"' \
    '"%SystemRoot%\System32\diskpart.exe" /s "%DKTMP%" >> "%DKLOG%" 2>&1' \
    'del /f /q "%DKTMP%" >nul 2>&1' \
    ':dkend' \
    'echo %DATE% %TIME% hcimig: done >> "%DKLOG%"' \
    'goto :eof'
}

# firstboot_windows ROOT CS REGFILE: ONE one-time service for what a
# migrated Windows does by itself at its first start, placed when any part
# is asked for: first the fixed network settings (NET_SCHEDULED, see
# winnet), then the platform's tools (TOOLS_SCHEDULED), or, on a Windows
# before Vista, the devices without a driver (HW_SCHEDULED, win_quiet_hw);
# the dead stores of shadow copies (VSS_SCHEDULED, win_dead_stores); the
# new-disk policy put back (DISKS_SCHEDULED, win_disks_online); and, last of
# all, the old platform's tools uninstalled (OLDTOOLS_SCHEDULED, oldtools).
# Appends the service to REGFILE (merged by the caller) and writes the script:
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd   the script
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-net.cmd   the network part
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-hw.cmd    the devices part
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-vss.cmd   the shadow storage part
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-disks.cmd the new-disk policy part
#   %SystemRoot%\Temp\hcimig-firstboot\hcimig-oldtools.ps1 the old-tools part
#   %SystemRoot%\Temp\hcimig-vmtools\                   the tools installer
# Every ending removes the service and the script's own folder (its last
# line; cmd then finds no next line and ends).
#
# Without a tools install the script still says ONE thing to the manager,
# when the manager gave this job a report code: "up", with what the cards
# got and the addresses of the system (the reporter of the tools install,
# hcimig-report.ps1, sent once at the end). That is what the check after
# the cutover rests on where no guest tools answer. A manager that cannot
# be reached is normal: the script ends the same way, a little later. A
# Windows without PowerShell (before Vista) sends nothing.
# win_ps_major SOFTWARE-HIVE: the major version of the PowerShell the copied
# Windows carries, from its own registry (3.0 and newer say so under
# PowerShell\3, 1.0 and 2.0 under PowerShell\1); nothing when it does not say.
win_ps_major() {
  local v
  v=$(hivexget "$1" '\Microsoft\PowerShell\3\PowerShellEngine' PowerShellVersion 2>/dev/null | tr -d '\r' | head -1)
  [ -n "$v" ] || v=$(hivexget "$1" '\Microsoft\PowerShell\1\PowerShellEngine' PowerShellVersion 2>/dev/null | tr -d '\r' | head -1)
  v=${v%%.*}
  case "$v" in ''|*[!0-9]*) return 0 ;; esac
  printf '%s' "${v:0:3}"
}

FIRSTBOOT_PLACED=""
firstboot_windows() {
  local root=$1 cs=$2 reg=$3 win fb up="" psold="" swh bld="" K='HKEY_LOCAL_MACHINE\SYSTEM'
  FIRSTBOOT_PLACED=""
  [ -n "$TOOLS_SCHEDULED$NET_SCHEDULED${NETKVM_SCHEDULED:-}${HW_SCHEDULED:-}${VSS_SCHEDULED:-}${DISKS_SCHEDULED:-}${OLDTOOLS_SCHEDULED:-}" ] || return 0
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  # The reporter script needs PowerShell 2.0. Vista has none, Server 2008
  # has 1.0 or none, a Server Core may have none: there hcimig's own program
  # writes the report too (hcimig-report self). Without that program such a
  # system gets no reporter and is not asked for a report it cannot send.
  WIN_OWN_REPORT=""; WIN_NT60=""
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) &&
    bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  [ -n "$bld" ] && [ "$bld" -lt 7600 ] && WIN_NT60=1
  if ! ci "$win" System32 WindowsPowerShell v1.0 powershell.exe >/dev/null 2>&1; then psold=1
  elif [ -n "$WIN_NT60" ] && { psold=$(win_ps_major "$swh"); [ "${psold:-0}" -lt 2 ]; }; then psold=1
  else psold=""; fi
  if [ -n "$psold" ] && ls "$TOOLS_REPORT_PROGS/windows${WIN_NT60:+60}"-* >/dev/null 2>&1; then psold=""; WIN_OWN_REPORT=1; fi
  win_fresh_dir "$win" hcimig-firstboot && fb=$WIN_DIR || { warn "first start: could not create the folder for the one-time script${DISKS_SCHEDULED:+; the new-disk policy of this Windows stays \"online\" (set it back with diskpart, command san)}"; return 0; }
  {
    printf '%s\r\n' \
      '@echo off' \
      'rem Placed by hcimig at migration: runs once at the first start on the new platform:' \
      'rem the fixed network settings first, then the platform guest tools; then it removes itself.' \
      'setlocal'
    if [ "$TOOLS_SCHEDULED" = windows ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-vmtools.log' 'set RES=%SystemRoot%\Temp\VMOptimizationToolsInstallResult'
    elif [ -n "$NET_SCHEDULED${NETKVM_SCHEDULED:-}" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-net.log'
    elif [ -n "${HW_SCHEDULED:-}" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-hw.log'
    elif [ -n "${VSS_SCHEDULED:-}" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-vss.log'
    elif [ -n "${DISKS_SCHEDULED:-}" ] || [ -z "${OLDTOOLS_SCHEDULED:-}" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-disks.log'
    else
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-oldtools.log'
    fi
    printf '%s\r\n' 'set FB=%SystemRoot%\Temp\hcimig-firstboot'
    # The folder's owner and rights, before anything in it is called.
    if [ "$TOOLS_SCHEDULED" = windows ]; then own_cmd_lines tools; else own_cmd_lines; fi
    # A start of Windows that comes while the old-tools part runs: the
    # parts before it are done (oldtools_cmd_lines).
    [ -n "${OLDTOOLS_SCHEDULED:-}" ] && printf '%s\r\n' 'if exist "%FB%\hcimig-parts-done.flag" goto remove'
    # up: no tools install, and the manager gave a report code.
    if [ "$TOOLS_SCHEDULED" != windows ] && [ -n "$(opt tools_report_token '')" ] && [ -n "$(opt tools_report_url '')" ] && [ -z "$psold" ]; then up=1; fi
    if [ "$TOOLS_SCHEDULED" = windows ] || [ -n "$up" ]; then
      # The report code: readable by SYSTEM and Administrators only (by
      # their SIDs, the same in every language of Windows). Where that
      # cannot be set, the code is removed and nothing is reported.
      printf '%s\r\n' \
        'set REP=rem' \
        'if exist "%FB%\report.conf" icacls "%FB%\report.conf" /reset >nul 2>&1 || del /f /q "%FB%\report.conf" >nul 2>&1' \
        'if exist "%FB%\report.conf" icacls "%FB%\report.conf" /inheritance:r /grant:r *S-1-5-18:F *S-1-5-32-544:F >nul 2>&1 || del /f /q "%FB%\report.conf" >nul 2>&1' \
        "$(if [ -n "$WIN_OWN_REPORT" ]; then echo 'if not "%OWN%"=="failed" if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.exe" set REP="%FB%\hcimig-report.exe" self'
           else echo 'if not "%OWN%"=="failed" if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.ps1" set REP=%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "%FB%\hcimig-report.ps1"'; fi)"
    fi
    if [ -n "${NETKVM_SCHEDULED:-}" ]; then
      # The VirtIO network driver first (win_virtio_net): the new VM's
      # cards are VirtIO cards, and the network settings below wait for a
      # card with the right address, which Windows lists only once it has
      # the card's driver. pnputil's form follows the Windows version, as
      # for the serial-port driver in tools_cmd_lines.
      printf '%s\r\n' \
        'set NETKVM=%SystemRoot%\Drivers\hcimig-virtio\netkvm\netkvm.inf' \
        'set NKLOG=%SystemRoot%\Temp\hcimig-net.log' \
        'set NKNEW=0' \
        'ver | find "Version 10." >nul && set NKNEW=1' \
        'if exist "%NETKVM%" echo %DATE% %TIME% hcimig: network: installing the VirtIO network driver (netkvm) for the new network cards >> "%NKLOG%"' \
        'if exist "%NETKVM%" if "%NKNEW%"=="1" pnputil /add-driver "%NETKVM%" /install >> "%NKLOG%" 2>&1' \
        'if exist "%NETKVM%" if "%NKNEW%"=="0" pnputil -i -a "%NETKVM%" >> "%NKLOG%" 2>&1' \
        'if exist "%NETKVM%" echo %DATE% %TIME% hcimig: network: pnputil ended with status %ERRORLEVEL% >> "%NKLOG%"'
    fi
    if [ -n "$NET_SCHEDULED" ]; then
      printf '%s\r\n' \
        'if defined PARTS if exist "%FB%\hcimig-net.cmd" call "%FB%\hcimig-net.cmd"'
      # A card without its settings: kept for a second go after the
      # platform's installer, which may be what brings the card's driver
      # (net_again_lines).
      [ "$TOOLS_SCHEDULED" = windows ] && printf '%s\r\n' \
        'if defined NBAD if not "%NBAD%"=="0" if exist "%FB%\hcimig-net.cmd" copy /y "%FB%\hcimig-net.cmd" "%FB%\hcimig-net-again.cmd" >nul'
      printf '%s\r\n' \
        'if exist "%FB%\hcimig-net.cmd" del /f /q "%FB%\hcimig-net.cmd"'
    fi
    if [ -n "${VSS_SCHEDULED:-}" ]; then
      printf '%s\r\n' \
        'if defined PARTS if exist "%FB%\hcimig-vss.cmd" call "%FB%\hcimig-vss.cmd"' \
        'if exist "%FB%\hcimig-vss.cmd" del /f /q "%FB%\hcimig-vss.cmd"'
    fi
    if [ -n "${DISKS_SCHEDULED:-}" ]; then
      printf '%s\r\n' \
        'if defined PARTS if exist "%FB%\hcimig-disks.cmd" call "%FB%\hcimig-disks.cmd"' \
        'if exist "%FB%\hcimig-disks.cmd" del /f /q "%FB%\hcimig-disks.cmd"'
    fi
    if [ "$TOOLS_SCHEDULED" = windows ]; then
      printf '%s\r\n' 'if "%OWN%"=="failed" goto ownskip'
      tools_cmd_lines
      printf '%s\r\n' ':ownskip'
    fi
    if [ -n "${HW_SCHEDULED:-}" ]; then
      printf '%s\r\n' \
        'if defined PARTS if exist "%FB%\hcimig-hw.cmd" call "%FB%\hcimig-hw.cmd"' \
        'if exist "%FB%\hcimig-hw.cmd" del /f /q "%FB%\hcimig-hw.cmd"'
    fi
    if [ -n "$up" ]; then
      # One word to the manager that this system is up (see above). What
      # the reporter itself prints (nothing, when all is well) goes to the log.
      printf '%s\r\n' \
        "$([ -n "$WIN_OWN_REPORT" ] || printf '%s ' 'if exist "%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe"')"'%REP% up 0 na na na <nul >> "%LOG%" 2>&1'
    fi
    printf '%s\r\n' ':remove'
    # The old platform's tools, last of all (oldtools).
    [ -n "${OLDTOOLS_SCHEDULED:-}" ] && oldtools_cmd_lines
    printf '%s\r\n' \
      'cd /d "%SystemRoot%\Temp"' \
      'sc config hcimig-vmtools start= disabled >> "%LOG%" 2>&1' \
      'sc delete hcimig-vmtools >> "%LOG%" 2>&1' \
      'reg delete "HKLM\SYSTEM\CurrentControlSet\Services\hcimig-vmtools" /f >nul 2>&1' \
      'rd /s /q "%FB%" >nul 2>&1'
  } > "$fb/hcimig-run.cmd"
  [ -n "${HW_SCHEDULED:-}" ] && hw_cmd_lines > "$fb/hcimig-hw.cmd"
  [ -n "${VSS_SCHEDULED:-}" ] && vss_cmd_lines > "$fb/hcimig-vss.cmd"
  [ -n "${DISKS_SCHEDULED:-}" ] && disks_cmd_lines > "$fb/hcimig-disks.cmd"
  if [ -n "${OLDTOOLS_SCHEDULED:-}" ]; then
    oldtools_ps1 > "$fb/hcimig-oldtools.ps1"
    printf 'disabled=%s\r\n' "${OLDTOOLS_DISABLED:-}" > "$fb/hcimig-oldtools.conf"
  fi
  if [ "$TOOLS_SCHEDULED" = windows ]; then
    if [ -n "$psold" ]; then log "guest tools: the install does not report to the manager (this Windows has no PowerShell 2.0 or newer, which the reporter needs); the result is in %SystemRoot%\\Temp\\hcimig-vmtools.log"
    else tools_report_place "$fb" windows; fi
  fi
  [ -n "$up" ] && tools_report_place "$fb" windows "first start: the new system"
  # All its files are there: owner and rights offline, then the script is
  # told (written in place: a new file would lose them).
  if win_lock_tree "$fb"; then
    fact registry folder_rights "set offline and read back ($WIN_LOCK)"
    local run; run=$(mktemp)
    sed 's/^set OFF=no\r*$/set OFF=ok\r/' "$fb/hcimig-run.cmd" > "$run" && cat "$run" > "$fb/hcimig-run.cmd"
    rm -f "$run"
  else
    fact registry folder_rights "not set offline"
    log "first start: the rights of the script's folder could not be set offline; the script sets them itself, before it runs anything else"
  fi
  # A service whose program is cmd.exe: the service manager starts it at
  # boot as the system account. cmd does not answer like a service and is
  # ended after half a minute, so it only starts a second cmd that runs
  # the script; that one is left alone. The service keeps the name it had
  # when it only installed the tools (the name proven on the lab).
  regchain "$K" "$cs" Services hcimig-vmtools >> "$reg"
  printf '[%s\\%s\\Services\\hcimig-vmtools]\r\n"Type"=dword:00000010\r\n"Start"=dword:00000002\r\n"ErrorControl"=dword:00000000\r\n"ObjectName"="LocalSystem"\r\n"DisplayName"="hcimig: first start after the migration (network settings, platform guest tools), once"\r\n"ImagePath"=hex(2):%s,00,00\r\n\r\n' \
    "$K" "$cs" "$(utf16hex '%SystemRoot%\System32\cmd.exe /c start "hcimig" /min %SystemRoot%\System32\cmd.exe /c %SystemRoot%\Temp\hcimig-firstboot\hcimig-run.cmd')" >> "$reg"
  FIRSTBOOT_PLACED=1
}
# END guesttools ---------------------------------------------------------------

# BEGIN oldtools ---------------------------------------------------------------
# The OLD platform's guest tools (VMware Tools, open-vm-tools, ...) taken out
# of the migrated system. Only ever the copy: nothing is removed on the
# source, so the way back needs nothing.
#
# The vendor's own uninstaller does the removing; hcimig deletes no vendor's
# registration, files or drivers by hand.
#   Linux    here, offline, inside the guest and before the ramdisk is made
#            again: the guest's own package manager, after a trial removal
#            that shows nothing else needs the packages; a tar install by
#            its own /usr/bin/vmware-uninstall-tools.pl.
#   Windows  an uninstall needs a running Windows. Here the product is found
#            in the copied registry and its auto-start user-mode services
#            are set to disabled (the first start then has no "unrecoverable
#            error", and this is what stays where the uninstall cannot run);
#            no kernel driver and no class filter is touched. The uninstall
#            itself runs at the first start as the LAST part of the one-time
#            script (firstboot_windows), after the fixed network settings
#            and the platform's tools: hcimig-oldtools.ps1, below.
#
# Why the Windows part is not a plain "msiexec /x" (what virt-v2v does and
# its manual calls "known not to work in most cases"): custom actions of
# VMware's installer ask the VMware host a question through the backdoor
# port without first looking whether there is one; anywhere else that
# instruction faults, the action crashes, and on Windows Server 2019 the
# whole uninstall ends with 1603. Those actions (names starting
# VM_LogStart, VM_CheckRequirements, VM_UninstGHIRestGuestHandle,
# VM_SendMsiLogToHost) are taken out of the cached installer first, a copy
# of it kept, the file seen to be free again, and then VMware's
# own uninstall runs, with /norestart (without it, it restarts Windows).
#
# Never removed: a product a present disk controller or network card is
# using (looked at in the running Windows), tools of the platform the
# system is running on, VirtIO driver packages (Nutanix VirtIO, Nutanix VM
# Mobility: Nutanix itself says a Windows no longer starts without them),
# Sangfor's own tools.
#
# What is said, one line per product, for the manager:
#   RESULT oldtools=<state>|<product>|<version>|<why>
#   RESULT oldtools=none
# states: scheduled (uninstalled at the first start), removed (here,
# offline), kept (stays on purpose, nothing to do), manual (hcimig does not
# uninstall it: a person does), failed, off (found; switched off).
# <product> is always a name of the table below, never text of the guest;
# a version or a tool's answer from the guest passes ot_ver / ot_line.
#
# Option remove_old_tools=0 switches it off.
OLDTOOLS_SCHEDULED=""; OLDTOOLS_DISABLED=""; OLDTOOLS_VER=""
OT_QUEUE=()
# How long a removal inside a Linux guest may take (seconds).
OT_LIMIT=${HCIMIG_OT_LIMIT:-900}

# ot_ver TEXT: a version or package name as the guest gives it.
ot_ver() { printf '%s' "$1" | tr -cd 'A-Za-z0-9._:+~-' | cut -c1-60; }
# ot_line TEXT [MAX]: one line of a guest program's answer, for the record:
# no line ends or control characters, nothing that reads as a result or a
# step line of this script, no field separator.
ot_line() {
  printf '%s' "$1" | tr '\r\n\t|' '    ' | tr -d '\000-\037\177' | sed 's/RESULT /RESULT_/g; s/##hcimig/#hcimig/g' | cut -c1-"${2:-160}"
}
# ot_say STATE PRODUCT VERSION [WHY]
ot_say() {
  log "RESULT oldtools=$1|$2|$3|${4:-}"
  fact oldtools "$1" "$2${3:+ $3}${4:+: $4}"
}
# ot_queue STATE PRODUCT VERSION [WHY]: said by ot_flush, once it is known
# whether the registry could be changed (a scheduled uninstall is only
# true when the one-time service is registered).
ot_queue() { OT_QUEUE+=("$1|$2|$3|${4:-}"); }
# ot_flush [failed]
ot_flush() {
  local e st p v why
  for e in ${OT_QUEUE[@]+"${OT_QUEUE[@]}"}; do
    IFS='|' read -r st p v why <<<"$e"
    [ "$st" = none ] && { log "RESULT oldtools=none"; continue; }
    if [ "${1:-}" = failed ] && [ "$st" = scheduled ]; then
      st=manual; why="the registry could not be changed, so nothing uninstalls it at the first start: uninstall it at the new VM's console"
    fi
    ot_say "$st" "$p" "$v" "$why"
  done
  if [ "${1:-}" = failed ] && [ -n "$OLDTOOLS_DISABLED" ]; then
    log "old platform tools: the registry could not be changed, so the services named above are NOT disabled: they keep their automatic start ($OLDTOOLS_DISABLED)"
  fi
  OT_QUEUE=()
}

# guest_run SECONDS CMD...: a program of the guest, run inside the guest
# ($R), with a time limit and nothing to read from. Where the kernel allows
# it the program gets a mount, process and network namespace of its own: a
# fresh /proc that shows only itself and that it can read and not write
# (what lies under /proc/sys is the running kernel's, the boot image's too,
# and is guarded by the user, not by a right), a /dev that holds six plain devices
# (and the usual links to its own open files) and no disk, a /sys it can
# read and not write (nothing of the machine's firmware under it), and no
# network. And it runs without the rights a package removal never needs,
# taken AFTER the change of root and for every program it starts in turn:
# it cannot change root again (the way out of a changed root), mount, make
# a device node, load a kernel module, reach a disk or a port directly,
# look into a process outside (the starter of its namespace, whose root is
# the boot image's), set the clock or restart the machine. So nothing of
# the boot image is within its reach: not /run/hcimig, not the disks. The
# ONE place this step starts a guest's program from. What is mounted for
# it is gone when it ends. When one of these cannot be made so, nothing of
# the guest is run (GUEST_ISO=2) and the tools are left to a person.
GUEST_ISO=""; GUEST_DROP=""
# The capabilities taken, by number (linux/capability.h), setpcap last:
# dac_read_search (files by handle, past every path) net_admin net_raw sys_module sys_rawio sys_chroot sys_ptrace sys_admin
# sys_boot sys_time mknod audit_control mac_override mac_admin syslog
# wake_alarm block_suspend audit_read perfmon bpf checkpoint_restore setpcap.
GUEST_DROP_SET='2 12 13 16 17 18 19 21 22 25 27 30 32 33 34 35 36 37 38 39 40 8'
# guest_enter ROOT CAPS CMD...: changes root, takes the rights (prctl
# PR_CAPBSET_DROP: what is not in that set no program gets back, whatever
# its file says), then becomes CMD. perl, because the change of root needs
# the very right that must be gone afterwards: no tool does both in order.
# The number of prctl is the processor family's (the boot image is amd64;
# arm64 is known for the tests): on any other, nothing is entered.
guest_enter() {
  perl -e '
    my ($r, $caps, @cmd) = @ARGV;
    my $m = `uname -m`; chomp $m;
    my $prctl = $m eq "x86_64" ? 157 : $m eq "aarch64" ? 167 : 0;
    $prctl or die "hcimig: guest_enter: no prctl number known for $m\n";
    chroot($r) or die "hcimig: guest_enter: chroot: $!\n";
    chdir("/") or die "hcimig: guest_enter: chdir: $!\n";
    for my $c (split / /, $caps) {
      my ($nr, $op, $cap, $z) = ($prctl, 24, $c + 0, 0);
      next if syscall($nr, $op, $cap, $z, $z, $z) == 0;
      next if $!{EINVAL};   # a capability this kernel does not know
      die "hcimig: guest_enter: right $c could not be taken: $!\n";
    }
    exec { $cmd[0] } @cmd; print STDERR "hcimig: guest_enter: $cmd[0]: $!\n"; exit 127;' "$@"
}
# guest_setup ROOT: the mounts, inside the new namespaces. Fails, with the
# reason, when one is not as it must be.
guest_setup() {
  local r=$1 d n real
  for d in proc dev sys; do
    [ -d "$r/$d" ] && [ ! -L "$r/$d" ] || { echo "hcimig: /$d of this system is not a plain folder"; return 1; }
  done
  real=$(mktemp -d) && mount --rbind /dev "$real" || { echo "hcimig: the devices could not be reached"; return 1; }
  mount -t proc -o ro,nosuid,nodev,noexec proc "$r/proc" || { echo "hcimig: no /proc of its own"; return 1; }
  if [ -e "$r/proc/kcore" ]; then mount --bind "$real/null" "$r/proc/kcore" || { echo "hcimig: /proc/kcore could not be covered"; return 1; }; fi
  for n in sys/kernel/core_pattern sysrq-trigger; do   # opened only, nothing written
    [ ! -e "$r/proc/$n" ] || ! ( : >> "$r/proc/$n" ) 2>/dev/null || { echo "hcimig: /proc/$n can be written"; return 1; }
  done
  mount -t tmpfs -o mode=0755,size=64k tmpfs "$r/dev" || { echo "hcimig: no /dev of its own"; return 1; }
  for n in null zero full random urandom tty; do
    : > "$r/dev/$n" && mount --bind "$real/$n" "$r/dev/$n" || { echo "hcimig: no /dev/$n"; return 1; }
  done
  ln -s /proc/self/fd "$r/dev/fd"; ln -s /proc/self/fd/0 "$r/dev/stdin"; ln -s /proc/self/fd/1 "$r/dev/stdout"; ln -s /proc/self/fd/2 "$r/dev/stderr"
  mount -t sysfs -o ro,nosuid,nodev,noexec sysfs "$r/sys" || mount -t tmpfs -o ro,size=4k tmpfs "$r/sys" || { echo "hcimig: no /sys of its own"; return 1; }
  umount -l "$real" && rmdir "$real" || { echo "hcimig: the devices could not be put away"; return 1; }
} 2>/dev/null
# guest_isolated SECONDS CMD...: status 125 and the reason when it is not run.
guest_isolated() {
  local lim=$1; shift
  timeout -k 10 "$lim" unshare --mount --pid --net --fork --kill-child bash -c "$(declare -f guest_enter guest_setup)"'
    r=$1; drop=$2; shift 2
    why=$(guest_setup "$r") || { echo "${why:-hcimig: the isolation could not be made}" >&2; exit 125; }
    guest_enter "$r" "$drop" "$@"' guest_run "$R" "$GUEST_DROP_SET" "$@" </dev/null
}
# guest_run_probe: once, and not from inside a $( ): what it finds is kept.
# Says in the record of every run which way the guest's programs ran.
guest_run_probe() {
  local why
  [ -z "$GUEST_ISO" ] || return 0
  if ! unshare --mount --pid --net --fork --kill-child true >/dev/null 2>&1; then
    GUEST_ISO=0
    log "old platform tools: the guest's programs run in a plain chroot here (a namespace of their own is refused)"
    fact oldtools guest_run "plain chroot"
  elif why=$(guest_isolated 30 sh -c : 2>&1); then
    GUEST_ISO=1; GUEST_DROP=$GUEST_DROP_SET
    log "old platform tools: the guest's programs run isolated (namespaces of their own, read-only /proc and /sys, rights taken)"
    fact oldtools guest_run "isolated, rights taken"
  else
    GUEST_ISO=2
    log "old platform tools: no program of the guest is run: the isolation could not be made ($(ot_line "$(printf '%s\n' "$why" | tail -n 1)" 140))"
    fact oldtools guest_run "not run"
  fi
}
guest_run() {
  local lim=$1
  [ -n "$GUEST_ISO" ] || guest_run_probe >/dev/null
  case "$GUEST_ISO" in
    1) guest_isolated "$@" ;;
    0) shift; timeout -k 10 "$lim" chroot "$R" "$@" </dev/null ;;
    *) echo "hcimig: not run: the isolation could not be made" >&2; return 125 ;;
  esac
}

# linux_pkg_remove rpm|dpkg PRODUCT VERSION PKG...: a trial first; a set
# another installed package needs stays.
linux_pkg_remove() {
  local pm=$1 prod=$2 ver=$3 out rc p left="" pol="" ; shift 3
  if [ "$pm" = rpm ]; then out=$(guest_run 180 rpm -e --test "$@" 2>&1); rc=$?
  else out=$(guest_run 180 dpkg --dry-run --remove "$@" 2>&1); rc=$?; fi
  if [ "$rc" != 0 ]; then
    ot_say kept "$prod" "$ver" "another installed package needs it ($(ot_line "$(printf '%s\n' "$out" | grep -i -m1 -E ' depends on |is needed by' || printf '%s\n' "$out" | grep -i -m1 -E 'depend|requir' || printf '%s\n' "$out" | grep -v '^$' | tail -n 1)" 140)); nothing was removed"
    return
  fi
  if [ "$pm" = rpm ]; then
    out=$(guest_run "$OT_LIMIT" rpm -e "$@" 2>&1); rc=$?
  else
    # No service of the guest is stopped or started from here: the usual
    # answer file for that, when the guest has none of its own. Made and
    # removed from inside the guest, so that a link the guest has at that
    # path leads nowhere outside it; never written over one that is there.
    pol=$(guest_run 30 sh -c 'set -C; if [ -d /usr/sbin ] && [ ! -e /usr/sbin/policy-rc.d ] && [ ! -L /usr/sbin/policy-rc.d ]; then printf "#!/bin/sh\nexit 101\n" > /usr/sbin/policy-rc.d && chmod 0755 /usr/sbin/policy-rc.d && echo made; fi' 2>/dev/null)
    out=$(guest_run "$OT_LIMIT" env DEBIAN_FRONTEND=noninteractive dpkg --remove "$@" 2>&1); rc=$?
    [ "$pol" = made ] && guest_run 30 rm -f /usr/sbin/policy-rc.d >/dev/null 2>&1
  fi
  for p in "$@"; do
    if [ "$pm" = rpm ]; then guest_run 60 rpm -q "$p" >/dev/null 2>&1 && left="$left $p"
    else guest_run 60 dpkg-query -W -f '${Status}' "$p" 2>/dev/null | grep -q 'ok installed' && left="$left $p"; fi
  done
  if [ -z "$left" ]; then
    ot_say removed "$prod" "$ver" "packages removed with the system's own $pm: $*"
  else
    [ "$rc" = 124 ] && out="it did not end within $((OT_LIMIT / 60)) minutes and was stopped"
    ot_say failed "$prod" "$ver" "still installed:$left ($(ot_line "$(printf '%s\n' "$out" | grep -v '^$' | tail -n 1)" 140)): remove it in the new VM"
    warn "old platform tools: $prod could not be removed (still installed:$left)"
  fi
}

# linux_tools_left ROOT: what VMware's uninstaller leaves in the system,
# named for the record and left alone (seen on CentOS 7 with the tar
# install, 2026-12-14). Taking the SELinux entries out would mean building
# the guest's policy again offline; they name files and a domain of the
# tools only. Looked at from outside: no link of the guest is followed at
# the end of a path, and only fixed words are written.
linux_tools_left() {
  local root=$1 f left=""
  for f in "$root"/etc/selinux/*/contexts/files/file_contexts.local; do
    [ -f "$f" ] && [ ! -L "$f" ] && grep -qE '^/[^[:space:]]*(vmtoolsd|vmware-tools)' "$f" 2>/dev/null && { left="$left; SELinux file contexts of the tools"; break; }
  done
  for f in "$root"/etc/selinux/*/active/modules/*/permissive_vmtools_t "$root"/var/lib/selinux/*/active/modules/*/permissive_vmtools_t; do
    [ -d "$f" ] && [ ! -L "$f" ] && { left="$left; SELinux policy module permissive_vmtools_t"; break; }
  done
  for f in /var/lib/vmware /etc/vmware-tools /usr/lib/vmware-tools; do
    [ -d "$root$f" ] && [ ! -L "$root$f" ] && left="$left; $f"
  done
  [ -n "$left" ] || return 0
  log "old platform tools: left behind by the uninstaller, not removed by hcimig: ${left#; }"
  fact oldtools left_behind "${left#; }"
}

# linux_old_tools ROOT: see the head of this block. Called before the
# ramdisk is made again.
linux_old_tools() {
  local root=$1 said=0 pm="" list="" name ver vm="" vmver="" lis="" lisver="" osp="" rc out f
  mark oldtools start
  local has_pkg=0 has_tar=0 has_lis=0
  { [ -e "$root/usr/bin/vmtoolsd" ] || [ -e "$root/usr/sbin/vmtoolsd" ] || [ -e "$root/usr/bin/vmware-toolbox-cmd" ]; } && has_pkg=1
  [ -f "$root/usr/bin/vmware-uninstall-tools.pl" ] && [ -f "$root/etc/vmware-tools/locations" ] && has_tar=1
  ls -d "$root"/lib/modules/*/extra/microsoft-hyper-v >/dev/null 2>&1 && has_lis=1
  if [ "$(opt remove_old_tools 1)" != 1 ]; then
    [ "$has_tar" = 1 ] && { ot_say off "VMware Tools (tar install)" "" "switched off, in Settings or for this migration"; said=1; }
    [ "$has_pkg" = 1 ] && [ "$has_tar" = 0 ] && { ot_say off "open-vm-tools" "" "switched off, in Settings or for this migration"; said=1; }
    [ "$has_lis" = 1 ] && { ot_say off "Linux Integration Services (Hyper-V)" "" "switched off, in Settings or for this migration"; said=1; }
    [ "$said" = 1 ] || log "RESULT oldtools=none"
    mark oldtools skip "remove_old_tools=0"; return
  fi
  [ "$has_pkg$has_tar$has_lis" = 000 ] || guest_run_probe
  if [ "$GUEST_ISO" = 2 ]; then
    local no="nothing of this system could be run safely from the boot image: remove it in the new VM"
    [ "$has_tar" = 1 ] && { ot_say manual "VMware Tools (tar install)" "" "$no"; said=1; }
    [ "$has_pkg" = 1 ] && [ "$has_tar" = 0 ] && { ot_say manual "open-vm-tools" "" "$no"; said=1; }
    [ "$has_lis" = 1 ] && { ot_say manual "Linux Integration Services (Hyper-V)" "" "$no"; said=1; }
    has_pkg=0; has_tar=0; has_lis=0
  fi
  # A tar install: VMware's own uninstaller. It would make every ramdisk
  # again from its record of the install; the three lines stop that (as
  # virt-v2v does), and the ramdisk is made again right after this step.
  if [ "$has_tar" = 1 ]; then
    said=1
    # Appended from inside the guest: a link at that path stays inside it.
    guest_run 30 sh -c 'printf "remove_answer RESTORE_RAMDISK_CMD\nremove_answer RESTORE_RAMDISK_KERNELS\nremove_answer RESTORE_RAMDISK_ONECALL\n" >> /etc/vmware-tools/locations' >/dev/null 2>&1
    out=$(guest_run "$OT_LIMIT" /usr/bin/vmware-uninstall-tools.pl 2>&1); rc=$?
    if [ "$rc" = 0 ] && [ ! -e "$root/usr/bin/vmware-uninstall-tools.pl" ]; then
      ot_say removed "VMware Tools (tar install)" "" "by its own /usr/bin/vmware-uninstall-tools.pl"
      linux_tools_left "$root"
    else
      [ "$rc" = 124 ] && out="it did not end within $((OT_LIMIT / 60)) minutes and was stopped"
      ot_say failed "VMware Tools (tar install)" "" "its own uninstaller ended with status $rc ($(ot_line "$(printf '%s\n' "$out" | grep -v '^$' | tail -n 1)" 140)): run /usr/bin/vmware-uninstall-tools.pl in the new VM"
      warn "old platform tools: the VMware Tools uninstaller of this system ended with status $rc; three lines \"remove_answer RESTORE_RAMDISK_...\" were added to /etc/vmware-tools/locations"
    fi
  fi
  # Packages.
  if [ "$has_pkg" = 1 ] || [ "$has_lis" = 1 ]; then
    if [ -s "$root/var/lib/dpkg/status" ] && guest_run 30 sh -c 'command -v dpkg-query' >/dev/null 2>&1; then
      pm=dpkg; list=$(guest_run 120 dpkg-query -W -f '${Package} ${Version} ${Status}\n' 2>/dev/null | sed -n 's/ install ok installed$//p')
    elif guest_run 30 sh -c 'command -v rpm' >/dev/null 2>&1; then
      pm=rpm; list=$(guest_run 180 rpm -qa --qf '%{NAME} %{VERSION}-%{RELEASE}\n' 2>/dev/null)
    fi
    while read -r name ver; do
      [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9+._-]{0,80}$ ]] || continue
      case "$name" in
        vmware-tools-libraries-*) osp=1 ;;
        open-vm-tools) vm="$vm $name"; vmver=$(ot_ver "$ver") ;;
        open-vm-tools-*|vmware-tools-*|VMwareTools|kmod-vmware-tools*) vm="$vm $name"; [ -n "$vmver" ] || vmver=$(ot_ver "$ver") ;;
        microsoft-hyper-v*|kmod-microsoft-hyper-v*) lis="$lis $name"; [ -n "$lisver" ] || lisver=$(ot_ver "$ver") ;;
      esac
    done <<<"$list"
    if [ -n "$osp" ]; then
      said=1
      ot_say manual "VMware Tools (packages)" "$vmver" "its vmware-tools-libraries packages stand in for parts of the system and need replacements from the system's repositories first: remove them in the new VM"
    elif [ -n "$vm" ]; then
      said=1
      # shellcheck disable=SC2086
      linux_pkg_remove "$pm" "open-vm-tools" "$vmver" $vm
    elif [ "$has_pkg" = 1 ] && [ "$has_tar" = 0 ]; then
      said=1
      ot_say manual "open-vm-tools" "" "found in the system, but not as a package its package manager knows: remove it in the new VM if it is not needed (its service does not start off VMware)"
    fi
    if [ -n "$lis" ]; then
      said=1
      # shellcheck disable=SC2086
      linux_pkg_remove "$pm" "Linux Integration Services (Hyper-V)" "$lisver" $lis
    fi
    # Package sources at vmware.com: switched off, where a file names no other.
    for f in "$root"/etc/yum.repos.d/*.repo; do
      [ ! -L "$root/etc" ] && [ ! -L "$root/etc/yum.repos.d" ] || break   # a link could lead out of the guest
      [ -f "$f" ] && [ ! -L "$f" ] || continue
      grep -qE '^[[:space:]]*baseurl[[:space:]]*=[[:space:]]*https?://([^/]+\.)?vmware\.com/' "$f" || continue
      grep -E '^[[:space:]]*baseurl[[:space:]]*=' "$f" | grep -qvE 'https?://([^/]+\.)?vmware\.com/' && continue
      grep -qE '^[[:space:]]*enabled[[:space:]]*=[[:space:]]*1' "$f" || continue
      edit_inplace "$f" -E 's/^([[:space:]]*enabled[[:space:]]*=[[:space:]]*)1/\10/'
      log "old platform tools: package source ${f#"$root"} (vmware.com) switched off (enabled=0)"
      fact oldtools repo "${f#"$root"} switched off"
    done
  fi
  # Named only.
  if [ -d "$root/usr/local/nutanix/ngt" ]; then
    said=1
    ot_say manual "Nutanix Guest Tools" "" "hcimig does not uninstall it: remove it in the new VM with Nutanix's own uninstall script (under /usr/local/nutanix/ngt)"
  fi
  [ "$said" = 1 ] || log "RESULT oldtools=none"
  mark oldtools ok "the old platform's tools were looked for"
}

# The products a Windows is looked through for. DisplayName as an extended
# regular expression (case ignored) ~ name in the record ~ what is done.
OT_WIN_TABLE='^VMware Tools$~VMware Tools~uninstall
^Nutanix Guest Tools$~Nutanix Guest Tools~manual-nutanix
^(Citrix (XenServer|VM|Hypervisor) |XenServer |XCP-ng ).*Tools~Xen guest tools (Citrix, XenServer, XCP-ng)~manual
^Oracle (VM )?VirtualBox Guest Additions~VirtualBox Guest Additions~manual
^(Parallels|Virtuozzo) Tools~Parallels Tools~manual'
OT_VMW_SERVICES='VMTools VGAuthService vm3dservice GISvc VMwareCAFCommAmqpListener VMwareCAFManagementAgentHost'

# win_old_tools ROOT SYSTEMHIVE CS REGFILE: see the head of this block.
# Sets OLDTOOLS_SCHEDULED (firstboot_windows then places the script) and
# OLDTOOLS_DISABLED (the services set to disabled; the caller counts the
# registry change). What it found is said by ot_flush.
win_old_tools() {
  local root=$1 hive=$2 cs=$3 reg=$4 win sw bld="" inst="" pat prod act dn dv ver svc st ty seen=" " off="" psv=""
  OLDTOOLS_SCHEDULED=""; OLDTOOLS_DISABLED=""; OLDTOOLS_VER=""; OT_QUEUE=()
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  sw=$(ci "$win" System32 config SOFTWARE 2>/dev/null) || { log "old platform tools: the SOFTWARE hive was not found; nothing looked for"; return 0; }
  [ "$(opt remove_old_tools 1)" = 1 ] || off=1
  bld=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  inst=$( for k in '\Microsoft\Windows\CurrentVersion\Uninstall' '\Wow6432Node\Microsoft\Windows\CurrentVersion\Uninstall'; do
            hivexregedit --export --unsafe-printable-strings --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$sw" "$k" 2>/dev/null
          done | tr -d '\r' | awk '
            function out() { if (n != "") print n "\t" v; n = ""; v = "" }
            /^\[/ { out(); next }
            /^"DisplayName"=str\([0-9]+\):"/ { n = $0; sub(/^"DisplayName"=str\([0-9]+\):"/, "", n); sub(/"$/, "", n) }
            /^"DisplayVersion"=str\([0-9]+\):"/ { v = $0; sub(/^"DisplayVersion"=str\([0-9]+\):"/, "", v); sub(/"$/, "", v) }
            END { out() }' )
  if [ -z "$inst" ]; then
    log "old platform tools: no list of installed programs could be read from this Windows; nothing looked for"
    return 0
  fi
  while IFS='~' read -r pat prod act; do
    [ -n "$pat" ] || continue
    dv=$(printf '%s\n' "$inst" | awk -F'\t' -v p="$pat" 'tolower($1) ~ tolower(p) { print $2; found = 1; exit } END { exit !found }') || continue
    case "$seen" in *" $prod "*) continue ;; esac
    seen="$seen$prod "
    ver=$(ot_ver "$dv")
    if [ -n "$off" ]; then ot_queue off "$prod" "$ver" "switched off, in Settings or for this migration"; continue; fi
    case "$act" in
      manual) ot_queue manual "$prod" "$ver" "hcimig does not uninstall this product: uninstall it at the new VM's console if it is not needed" ;;
      manual-nutanix) ot_queue manual "$prod" "$ver" "hcimig does not uninstall it: uninstall Nutanix Guest Tools at the new VM's console, and KEEP \"Nutanix VirtIO\" and \"Nutanix VM Mobility\" (Nutanix: a Windows no longer starts without their drivers)" ;;
      uninstall)
        # Its auto-start user-mode services: disabled. Never a driver.
        for svc in $OT_VMW_SERVICES; do
          st=$(hivexget "$hive" "\\$cs\\Services\\$svc" Start 2>/dev/null | tr -dc '0-9')
          ty=$(hivexget "$hive" "\\$cs\\Services\\$svc" Type 2>/dev/null | tr -dc '0-9')
          [ "$st" = 2 ] || continue
          case "$ty" in 16|32|272|288) ;; *) continue ;; esac
          printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Services\\%s]\r\n"Start"=dword:00000004\r\n\r\n' "$cs" "$svc" >> "$reg"
          OLDTOOLS_DISABLED="$OLDTOOLS_DISABLED${OLDTOOLS_DISABLED:+ }$svc"
        done
        [ -n "$OLDTOOLS_DISABLED" ] && { log "old platform tools: $prod: services set to disabled (they were automatic): $OLDTOOLS_DISABLED"; fact oldtools disabled "$OLDTOOLS_DISABLED"; }
        if [ -n "$bld" ] && [ "$bld" -lt 6000 ]; then
          ot_queue manual "$prod" "$ver" "Windows older than Vista / Server 2008 (build $bld): hcimig uninstalls nothing there${OLDTOOLS_DISABLED:+; its services are set to disabled}: uninstall it at the new VM's console"
        elif ! ci "$win" System32 WindowsPowerShell v1.0 powershell.exe >/dev/null 2>&1; then
          ot_queue manual "$prod" "$ver" "this Windows has no PowerShell, which the uninstall at the first start needs${OLDTOOLS_DISABLED:+; its services are set to disabled}: uninstall it at the new VM's console"
        elif [ -n "$bld" ] && [ "$bld" -lt 7600 ] && { psv=$(win_ps_major "$sw"); [ "${psv:-0}" -lt 2 ]; }; then
          # Vista / Server 2008 can carry PowerShell 1.0 (2.0 came as an
          # update): the script needs 2.0. From Windows 7 / Server 2008 R2
          # on, 2.0 or newer is part of Windows.
          ot_queue manual "$prod" "$ver" "this Windows has PowerShell ${psv:+$psv.x }older than 2.0, and the uninstall at the first start needs 2.0 or newer${OLDTOOLS_DISABLED:+; its services are set to disabled}: uninstall it at the new VM's console"
        else
          OLDTOOLS_SCHEDULED=1; OLDTOOLS_VER=$ver
          ot_queue scheduled "$prod" "$ver" "uninstalled at the first start, after the platform's tools (result in %SystemRoot%\\Temp\\hcimig-oldtools.log)"
        fi ;;
    esac
  done <<<"$OT_WIN_TABLE"
  [ "${#OT_QUEUE[@]}" -gt 0 ] || ot_queue none "" ""
  return 0
}

# oldtools_cmd_lines: the old-tools part of the first-start script, at its
# ":remove" label (firstboot_windows), Windows line ends. The mark before
# it makes a start of Windows that comes while this part runs go straight
# to it: the parts before are done and are not done twice.
oldtools_cmd_lines() {
  printf '%s\r\n' \
    'set OTLOG=%SystemRoot%\Temp\hcimig-oldtools.log' \
    'set OTPS=%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe' \
    'if "%OWN%"=="failed" echo %DATE% %TIME% hcimig: old tools: nothing is uninstalled: the rights of the first-start folder could not be limited (see the first-start log). Uninstall the old platform tools at the console >> "%OTLOG%"' \
    'if "%OWN%"=="failed" goto otdone' \
    'echo x> "%FB%\hcimig-parts-done.flag"' \
    'if exist "%FB%\hcimig-oldtools.ps1" if not exist "%OTPS%" echo %DATE% %TIME% hcimig: old tools: no PowerShell in this Windows: nothing is uninstalled >> "%OTLOG%"' \
    'if exist "%FB%\hcimig-oldtools.ps1" if exist "%OTPS%" "%OTPS%" -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "%FB%\hcimig-oldtools.ps1" <nul >> "%OTLOG%" 2>&1' \
    ':otdone'
}

# hcimig-oldtools.ps1 (PowerShell 2.0 and newer). What it writes goes to
# its standard output, which the first-start script appends to
# %SystemRoot%\Temp\hcimig-oldtools.log.
oldtools_ps1() {
  cat <<'PS1' | sed 's/$/\r/'
# Placed by hcimig at migration: uninstalls VMware Tools from this system,
# which no longer runs on VMware, with VMware's own uninstaller. Runs once,
# as the last part of hcimig's first-start script. It never restarts
# Windows and it removes nothing a present disk controller or network card
# is using. Its account: %SystemRoot%\Temp\hcimig-oldtools.log.
$ErrorActionPreference = 'SilentlyContinue'
$root = $env:SystemRoot
$fb = Join-Path $root 'Temp\hcimig-firstboot'
$dir = Join-Path $root 'hcimig-oldtools'
$log = Join-Path $root 'Temp\hcimig-oldtools.log'
$ps = Join-Path $root 'System32\WindowsPowerShell\v1.0\powershell.exe'
$t0 = [DateTime]::UtcNow
$script:ver = ''
$guid = '^\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}$'
$known = @('VMTools', 'VGAuthService', 'vm3dservice', 'GISvc', 'VMwareCAFCommAmqpListener', 'VMwareCAFManagementAgentHost')
function Say([string]$t) { [Console]::Out.WriteLine((Get-Date).ToString('yyyy-MM-dd HH:mm:ss') + ' hcimig: old tools: ' + $t); [Console]::Out.Flush() }
# One report to the manager through the reporter of the first-start script
# (when the manager gave this migration a report code). EVENT, the
# uninstaller's status (or na), one word on how it went.
function Tell([string]$ev, [string]$status, [string]$stage) {
  $rep = Join-Path $fb 'hcimig-report.ps1'
  if (-not (Test-Path $rep) -or -not (Test-Path (Join-Path $fb 'report.conf'))) { return }
  $env:HCIMIG_REP_LOG = $log
  $env:HCIMIG_REP_SECS = [string][int]([DateTime]::UtcNow - $t0).TotalSeconds
  $env:HCIMIG_REP_INST = ('VMware Tools ' + $script:ver).Trim()
  & $ps -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $rep $ev 0 $status $stage | ForEach-Object { [Console]::Out.WriteLine([string]$_) }
}
function Find-Product {
  foreach ($k in @('HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall', 'HKLM:\SOFTWARE\Wow6432Node\Microsoft\Windows\CurrentVersion\Uninstall')) {
    foreach ($s in @(Get-ChildItem $k)) {
      $p = Get-ItemProperty $s.PSPath
      if ([string]$p.DisplayName -eq 'VMware Tools' -and [string]$s.PSChildName -match $guid) {
        return @([string]$s.PSChildName, ([string]$p.DisplayVersion -replace '[^A-Za-z0-9._-]', ''))
      }
    }
  }
  return $null
}
# The services the adaptation had set to disabled are given their automatic
# start back: for a system that keeps its VMware Tools.
function Restore-Services {
  $names = @()
  try { foreach ($l in @(Get-Content (Join-Path $fb 'hcimig-oldtools.conf'))) { if ($l -match '^disabled=(.*)$') { $names = $Matches[1].Split(' ') } } } catch {}
  foreach ($n in $names) {
    if ($known -contains $n) { & sc.exe config $n start= auto | Out-Null; Say ('service ' + $n + ' has its automatic start back') }
  }
}
# A folder of its own for the copy of the cached installer and msiexec's
# log: SYSTEM and Administrators only, nothing inherited, and that is read
# back before the folder is used. A folder of that name somebody else made
# is not used.
function Own-Folder {
  if (Test-Path -LiteralPath $dir) {
    $o = ''
    try { $o = (Get-Acl -Path $dir).GetOwner([Security.Principal.SecurityIdentifier]).Value } catch {}
    if ($o -ne 'S-1-5-18' -and $o -ne 'S-1-5-32-544') { return $false }
    if ((Get-Item -LiteralPath $dir -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) { return $false }
  } else {
    New-Item -ItemType Directory -Path $dir | Out-Null
  }
  if (-not (Test-Path -LiteralPath $dir)) { return $false }
  & icacls.exe $dir /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
  if ($LASTEXITCODE -ne 0) { return $false }
  # Read back: nobody but SYSTEM and Administrators is allowed anything there.
  try {
    $acl = Get-Acl -Path $dir
    foreach ($r in $acl.GetAccessRules($true, $true, [Security.Principal.SecurityIdentifier])) {
      $who = [string]$r.IdentityReference.Value
      if ([string]$r.AccessControlType -eq 'Allow' -and $who -ne 'S-1-5-18' -and $who -ne 'S-1-5-32-544') { return $false }
    }
    $o = $acl.GetOwner([Security.Principal.SecurityIdentifier]).Value
    if ($o -ne 'S-1-5-18' -and $o -ne 'S-1-5-32-544') { return $false }
  } catch { return $false }
  # Its files are made new: one that is already there is removed first and
  # never written through.
  foreach ($n in @('VMwareTools-cached-installer.msi.orig', 'msiexec-uninstall.log', 'started.flag')) {
    $f = Join-Path $dir $n
    if (Test-Path -LiteralPath $f) { Remove-Item -LiteralPath $f -Force }
    if (Test-Path -LiteralPath $f) { return $false }
  }
  return $true
}
function Packed([string]$g) {
  $h = $g.Trim('{}').Replace('-', '')
  $r = ''
  foreach ($seg in @(@(0, 8), @(8, 4), @(12, 4))) { $c = $h.Substring($seg[0], $seg[1]).ToCharArray(); [Array]::Reverse($c); $r += (-join $c) }
  for ($i = 16; $i -lt 32; $i += 2) { $r += $h.Substring($i + 1, 1) + $h.Substring($i, 1) }
  return $r.ToUpper()
}
function Addrs {
  $a = @()
  foreach ($n in @(Get-WmiObject Win32_NetworkAdapterConfiguration -Filter 'IPEnabled=TRUE')) {
    foreach ($ip in @($n.IPAddress)) { if ($ip -and ([string]$ip) -notmatch '^fe80:') { $a += ([string]$n.MACAddress).ToLower() + '=' + [string]$ip } }
  }
  return ,$a
}
function Installer-Busy { try { $m = [Threading.Mutex]::OpenExisting('Global\_MSIExecute'); $m.Close(); return $true } catch { return $false } }
function Com([object]$o, [string]$name, [string]$kind, $a) { return $o.GetType().InvokeMember($name, $kind, $null, $o, $a) }
# Takes the custom actions that ask the VMware host out of the cached
# installer (one transaction). Returns their names. Runs in a PowerShell of
# its own (below): the objects keep the file open until that process ends,
# and an installer that is open somewhere is not used by Windows, which then
# takes the untouched second copy VMware keeps (seen on Windows Server 2016
# with Tools 11.1.1, 2026-12-14: status 1603).
function Edit-Package([string]$pkg) {
  $gone = @(); $inst = $null; $db = $null; $v = $null
  try {
    $inst = New-Object -ComObject WindowsInstaller.Installer
    $db = Com $inst 'OpenDatabase' 'InvokeMethod' @($pkg, 1)
    $names = @()
    $v = Com $db 'OpenView' 'InvokeMethod' @('SELECT `Action` FROM `CustomAction`')
    [void](Com $v 'Execute' 'InvokeMethod' $null)
    while ($true) {
      $r = Com $v 'Fetch' 'InvokeMethod' $null
      if ($r -eq $null) { break }
      $a = [string](Com $r 'StringData' 'GetProperty' @(1))
      if ($a -match '^(VM_LogStart|VM_CheckRequirements|VM_UninstGHIRestGuestHandle|VM_SendMsiLogToHost)[A-Za-z0-9_.]{0,80}$') { $names += $a }
    }
    [void](Com $v 'Close' 'InvokeMethod' $null)
    foreach ($a in $names) {
      foreach ($t in @('CustomAction', 'InstallExecuteSequence', 'InstallUISequence', 'AdminExecuteSequence', 'AdminUISequence', 'AdvtExecuteSequence')) {
        try {
          $q = Com $db 'OpenView' 'InvokeMethod' @('DELETE FROM `' + $t + '` WHERE `Action`=''' + $a + '''')
          [void](Com $q 'Execute' 'InvokeMethod' $null)
          [void](Com $q 'Close' 'InvokeMethod' $null)
        } catch {}
      }
      $gone += $a
    }
    if ($gone.Count -gt 0) { [void](Com $db 'Commit' 'InvokeMethod' $null) }
  } catch {
    [Console]::Out.WriteLine('ERR ' + $_.Exception.Message)
    $gone = @()
  }
  foreach ($o in @($v, $db, $inst)) { if ($o -ne $null) { try { [void][Runtime.InteropServices.Marshal]::ReleaseComObject($o) } catch {} } }
  $v = $null; $db = $null; $inst = $null
  [GC]::Collect(); [GC]::WaitForPendingFinalizers()
  return ,$gone
}

if ($args.Count -eq 2 -and [string]$args[0] -eq 'edit') {
  foreach ($a in (Edit-Package ([string]$args[1]))) { [Console]::Out.WriteLine('GONE ' + $a) }
  exit 0
}
# Is nobody holding the file open? Waits up to two minutes.
function Is-Free([string]$file) {
  for ($i = 0; $i -lt 60; $i++) {
    try { ([IO.File]::Open($file, [IO.FileMode]::Open, [IO.FileAccess]::ReadWrite, [IO.FileShare]::None)).Close(); return $true } catch {}
    Start-Sleep -Seconds 2
  }
  return $false
}

$found = Find-Product
$flag = Join-Path $dir 'started.flag'
if (Test-Path -LiteralPath $flag) {
  # Windows went down while the uninstall ran. It is not started a second time.
  if ($found -eq $null) { Say 'RESULT removed: Windows restarted while the uninstall ran, and VMware Tools is no longer installed'; Tell 'old-ok' 'na' 'after-restart'; Remove-Item -LiteralPath $dir -Recurse -Force; exit 0 }
  $script:ver = $found[1]
  Say 'RESULT failed: Windows restarted while the uninstall ran and VMware Tools is still installed; it is not started again. Uninstall it at the console'
  Tell 'old-failed' 'na' 'restarted'
  exit 0
}
if ($found -eq $null) {
  Say 'RESULT removed: VMware Tools is not installed in this system (any more)'
  Tell 'old-ok' 'na' 'already-gone'
  exit 0
}
$code = $found[0]; $script:ver = $found[1]
Say ('VMware Tools ' + $script:ver + ' is installed, product ' + $code)

# 1. Not on the platform these tools belong to.
$maker = ''
try { $c = Get-WmiObject Win32_ComputerSystem; $maker = ([string]$c.Manufacturer + ' ' + [string]$c.Model).Trim() } catch {}
if ($maker -match 'VMware') {
  Say ('RESULT kept: this system runs on VMware (' + $maker + '): its tools stay')
  Restore-Services
  Tell 'old-left' 'na' 'on-vmware'
  exit 0
}
# 2. Nothing a present disk controller or network card is using.
$busy = @()
foreach ($d in @(Get-WmiObject Win32_PnPSignedDriver)) {
  if ([string]$d.DriverProviderName -notmatch 'VMware') { continue }
  if (@('SCSIADAPTER', 'HDC', 'NET', 'DISKDRIVE') -notcontains ([string]$d.DeviceClass).ToUpper()) { continue }
  $id = ([string]$d.DeviceID).Replace('\', '\\').Replace("'", "\'")
  $e = Get-WmiObject Win32_PnPEntity -Filter ("DeviceID='" + $id + "'")
  if ($e -ne $null -and [int]$e.ConfigManagerErrorCode -eq 0) { $busy += [string]$d.DeviceName }
}
if ($busy.Count -gt 0) {
  Say ('RESULT kept: a device of this machine works with a VMware driver (' + [string]::Join(', ', $busy) + '): VMware Tools stays, because its uninstall would take that driver away')
  Restore-Services
  Tell 'old-left' 'na' 'in-use'
  exit 0
}
# 3. No other installation at the same time.
$w = 0
while ((Installer-Busy) -and $w -lt 40) { if ($w -eq 0) { Say 'another installation is running; waiting for it (up to 10 minutes)' }; Start-Sleep -Seconds 15; $w++ }

if (-not (Own-Folder)) {
  Say ('RESULT failed: the folder ' + $dir + ' is not, and could not be made, SYSTEM''s and the Administrators'' alone; nothing was done. Uninstall VMware Tools at the console')
  Tell 'old-failed' 'na' 'folder'
  exit 0
}
Tell 'old-start' 'na' 'na'
$before = Addrs

# 4. The cached installer: a copy, then the actions that ask the VMware host out.
$method = 'plain'
$pkg = ''
try { $pkg = [string](Get-ItemProperty ('HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Installer\UserData\S-1-5-18\Products\' + (Packed $code) + '\InstallProperties')).LocalPackage } catch {}
$want = '^' + [Regex]::Escape((Join-Path $root 'Installer')) + '\\[0-9A-Za-z]{1,40}\.msi$'
$usable = $false
if ($pkg -match $want -and (Test-Path -LiteralPath $pkg)) {
  $it = Get-Item -LiteralPath $pkg -Force
  if (-not ($it.Attributes -band [IO.FileAttributes]::ReparsePoint)) { $usable = $true }
}
if ($usable) {
  $copy = Join-Path $dir 'VMwareTools-cached-installer.msi.orig'
  try { [IO.File]::Copy($pkg, $copy, $false) } catch { Say ('the copy could not be made: ' + $_.Exception.Message) }
  if ((Test-Path -LiteralPath $copy) -and (Get-Item -LiteralPath $copy).Length -eq $it.Length) {
    $gone = @()
    foreach ($l in @(& $ps -NoProfile -NonInteractive -ExecutionPolicy Bypass -File (Join-Path $fb 'hcimig-oldtools.ps1') edit $pkg)) {
      if ([string]$l -match '^GONE ([A-Za-z0-9_.]{1,120})$') { $gone += $Matches[1] }
      elseif ([string]$l -match '^ERR (.*)$') { Say ('the cached installer could not be changed (' + $Matches[1] + '): the uninstall runs on it as it is') }
    }
    if ($gone.Count -gt 0) {
      $method = 'edited'
      Say ('the cached installer ' + $pkg + ' was changed: ' + $gone.Count + ' custom action(s) that ask the VMware host were taken out (' + [string]::Join(', ', $gone) + '); the file as it was: ' + $copy)
    } else {
      Remove-Item -LiteralPath $copy -Force
      Say ('the cached installer ' + $pkg + ' has none of the custom actions that ask the VMware host; it is used as it is')
    }
  } else {
    Say 'the cached installer could not be copied first, so it is not changed; the uninstall runs on it as it is'
  }
} else {
  Say 'the cached installer of VMware Tools was not found where Windows keeps them; the uninstall runs without that change'
}
if ($usable -and -not (Is-Free $pkg)) {
  Say ('RESULT failed: the cached installer ' + $pkg + ' is held open by another program, so Windows would not use it; the uninstall was not started. Uninstall VMware Tools at the console')
  Tell 'old-failed' 'na' 'locked'
  exit 0
}

# 5. VMware's own uninstall. No restart; its window never shows.
$msilog = Join-Path $dir 'msiexec-uninstall.log'
try { ([IO.File]::Open($flag, [IO.FileMode]::CreateNew)).Close() } catch {}
$rc = -1; $try = 0; $over = $false
while ($try -lt 3) {
  $try++
  $psi = New-Object Diagnostics.ProcessStartInfo
  $psi.FileName = Join-Path $root 'System32\msiexec.exe'
  $psi.Arguments = '/x ' + $code + ' /qn /norestart REBOOT=ReallySuppress /L*v "' + $msilog + '"'
  $psi.UseShellExecute = $false; $psi.CreateNoWindow = $true
  Say ('msiexec ' + $psi.Arguments + ' (try ' + $try + ')')
  $p = [Diagnostics.Process]::Start($psi)
  if ($p -eq $null) { Say 'msiexec could not be started'; break }
  if (-not $p.WaitForExit(2700000)) { $over = $true; break }
  $rc = $p.ExitCode
  Say ('msiexec ended with status ' + $rc)
  if ($rc -ne 1618) { break }
  Start-Sleep -Seconds 60
}
if ($over) {
  Say 'RESULT failed: the uninstall has not ended after 45 minutes; it is left running (an installer is never stopped half way). Look at VMware Tools at the console'
  Tell 'old-failed' 'na' 'timeout'
  exit 0
}
Remove-Item -LiteralPath $flag -Force
$after = Addrs
$lost = @(); foreach ($a in $before) { if ($after -notcontains $a) { $lost += $a } }
$still = Find-Product
# What counts is whether the product is still registered: a step after the
# removal itself may fail and give the whole run a status of its own.
if ($still -eq $null) {
  if (@(0, 3010, 1641, 1605) -notcontains $rc) { Say ('msiexec ended with status ' + $rc + ', but VMware Tools is no longer installed') }
  $stage = $method
  if ($rc -eq 3010 -or $rc -eq 1641) { $stage += ',restart' }
  if ($lost.Count -gt 0) { $stage += ',net-changed'; Say ('LOOK AT THE NETWORK of this system: after the uninstall these addresses are no longer on their cards: ' + [string]::Join(' ', $lost)) }
  # What stays, for the record, and whether a driver of it is running now.
  # An entry that names no file any more is an empty key: not a driver.
  $stay = @()
  foreach ($f in @((Join-Path $env:ProgramFiles 'VMware\VMware Tools'), (Join-Path $env:CommonProgramFiles 'VMware'), (Join-Path $env:ProgramData 'VMware'))) { if ($f -and (Test-Path -LiteralPath $f)) { $stay += $f } }
  foreach ($s in @('vmci', 'vsock', 'vmhgfs', 'VMMEMCTL', 'vmmouse', 'vmusbmouse', 'vm3dmp', 'vmrawdsk', 'pvscsi', 'vmxnet3ndis6', 'vsepflt', 'vnetWFP', 'vnetflt', 'giappdef', 'glxgi', 'fastdumpx64', 'vm3dmp_loader', 'vm3dmp-debug', 'vm3dmp-stats')) {
    if ((Get-ItemProperty ('HKLM:\SYSTEM\CurrentControlSet\Services\' + $s)).ImagePath) {
      $d = Get-WmiObject Win32_SystemDriver -Filter ("Name='" + $s + "'")
      if ($d -ne $null -and [string]$d.State -eq 'Running') { $s += ' (running)' }
      $stay += ('driver entry ' + $s)
    }
  }
  if ($stay.Count -gt 0) { Say ('left behind by VMware''s uninstaller: ' + [string]::Join('; ', $stay)) }
  if ($rc -eq 3010 -or $rc -eq 1641) { Say ('RESULT removed: VMware Tools ' + $script:ver + ' was uninstalled (status ' + $rc + '); the removal is complete at the next restart of Windows. hcimig does not restart it') }
  else { Say ('RESULT removed: VMware Tools ' + $script:ver + ' was uninstalled (status ' + $rc + ')') }
  Tell 'old-ok' ([string]$rc) $stage
  Remove-Item -LiteralPath $dir -Recurse -Force
  exit 0
}
# Not removed. The reasons from msiexec's own log go into this account.
try {
  $why = @(Get-Content -LiteralPath $msilog -Encoding Unicode | Where-Object { $_ -match 'Return value 3|Error [0-9]{4}\.|returned actual error code|Installation failed|Removal failed' } | Select-Object -Last 12)
  foreach ($l in $why) { if ($l.Length -gt 200) { $l = $l.Substring(0, 200) }; Say ('msiexec: ' + $l) }
} catch {}
Say ('RESULT failed: VMware Tools ' + $script:ver + ' is still installed (msiexec status ' + $rc + '). Its services stay disabled. Uninstall it at the console; msiexec''s log is ' + $msilog)
Tell 'old-failed' ([string]$rc) ($method + ',msi')
exit 0
PS1
}
# END oldtools -----------------------------------------------------------------

# BEGIN cardaddrs ----------------------------------------------------------------
# Where the new VM's cards go to a network that gives each card an address
# of its own (a VPC subnet of an SCP tenant), the source's fixed address may
# not fit there. Seen on the lab (2026-12-14): a Windows 7 moved to a tenant
# subnet, with an address chosen for its card, got the source's address back
# and nothing reached it until the platform's tools, once installed, set the
# subnet's address (some 15 minutes). The manager says what it knows per
# card (option card_addrs).
ca_get() { opt card_addrs "" | jq -r --argjson i "$1" --arg k "$2" '(.[$i] // {})[$k] // empty | tostring' 2>/dev/null; } # INDEX KEY
ca_ip4() { printf '%s' "$1" | grep -Eq '^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$'; }
ca_int() { local IFS=.; set -- $1; echo $(( ($1 << 24) | ($2 << 16) | ($3 << 8) | $4 )); }
ca_bits() { local n=${1#*/}; printf '%s' "$n" | grep -Eq '^([1-9]|[12][0-9]|3[0-2])$' && echo "$n"; } # CIDR -> prefix length
ca_in() { # IP CIDR: the address is in that network
  local n m; ca_ip4 "$1" && ca_ip4 "${2%/*}" && n=$(ca_bits "$2") && [ -n "$n" ] || return 1
  m=$(( (0xffffffff << (32 - n)) & 0xffffffff ))
  [ $(( $(ca_int "$1") & m )) = $(( $(ca_int "${2%/*}") & m )) ]
}
ca_mask() { local m=$(( (0xffffffff << (32 - $1)) & 0xffffffff )); echo "$((m >> 24 & 255)).$((m >> 16 & 255)).$((m >> 8 & 255)).$((m & 255))"; } # LENGTH
# ca_linux: a Linux keeps its own network files. When they fix an address
# that the new network does not have, the platform's tools set the right one
# after their install (seen on a CentOS 7, 2026-12-14): a line in the record.
# Without the tools nothing does: a warning.
ca_linux() {
  local n i ip cidr a fit want="" lost=""
  n=$(opt card_addrs "" | jq -r 'length' 2>/dev/null); [ "${n:-0}" -gt 0 ] 2>/dev/null && [ -n "$GUEST_ADDRS" ] || return 0
  for i in $(seq 0 $((n-1))); do
    ip=$(ca_get "$i" ip); cidr=$(ca_get "$i" cidr)
    [ -n "$ip$cidr" ] || return 0   # a card on a network nothing is known of: the address may be its
    want="${want:+$want; }card $((i+1)): ${ip:-an address given by the network} in ${cidr:-its network}$([ -n "$(ca_get "$i" gw)" ] && echo ", gateway $(ca_get "$i" gw)")"
  done
  for a in $GUEST_ADDRS; do
    fit=""
    for i in $(seq 0 $((n-1))); do
      ip=$(ca_get "$i" ip); cidr=$(ca_get "$i" cidr)
      if [ -n "$ip" ]; then [ "$a" = "$ip" ] && fit=1; else ca_in "$a" "$cidr" && fit=1; fi
    done
    [ -n "$fit" ] || lost="${lost:+$lost }$a"
  done
  [ -n "$lost" ] || return 0
  if [ "$(opt guest_tools 1)" = 1 ]; then
    log "network: this Linux has the fixed address(es) $lost in its own network settings, and the new VM's network has others for it ($want). hcimig does not change them: the platform's tools set the network's address once they are installed, some minutes after the first start. If the new VM does not answer then, set the address on its console"
  else
    warn "network: this Linux has the fixed address(es) $lost in its own network settings, and the new VM's network has others for it ($want). hcimig does not change them, and the platform's tools, which would set the address, are not installed here: set it (or DHCP) on the new VM's console after the first start"
  fi
  fact nics card_addrs "not fitting: $lost; $want"
}
# END cardaddrs

# BEGIN winnet -----------------------------------------------------------------
# A migrated Windows gets its fixed (static) IPv4 settings back by itself.
#
# Windows sees the new VM's network card as new hardware: it gets a new
# adapter with DHCP, and the old adapter, with the fixed settings, stays in
# the registry as a hidden device. Here the old settings are read from the
# copied registry (Services\Tcpip\Parameters\Interfaces\{GUID}: EnableDHCP,
# IPAddress, SubnetMask, DefaultGateway, NameServer) and a small script is
# placed that the one-time service (firstboot_windows) runs at the first
# start, before the tools: it waits for the new card (by its MAC address)
# and sets the same settings with netsh.
#
# Which new card gets which settings is never guessed:
#   1. the source's own agent saw the addresses per card (a Windows agent
#      inside the running source): a card is found by its address, and the
#      source's card N is the new VM's card N (as for Linux, nics block);
#   2. otherwise only when the new VM has exactly one card and the registry
#      holds exactly one fixed configuration (the same settings on several
#      interfaces, an old adapter and its successor, count as one);
#   3. otherwise nothing is applied and the record names every fixed
#      configuration, for the engineer to type.
# Besides IPv4 the same script gives back, each checked afterwards (from
# Vista / Server 2008 on; see wn_read and wn_more_cmd): IPv6 DNS servers,
# WINS servers, the connection's DNS suffix, NetBIOS over TCP/IP on or off,
# and DNS registration set by hand. Not given back, only named: a fixed
# IPv6 address (found, not read whole: wn_ip6_static), a VLAN id set in the
# card's driver, adapters that are not a card (teams, virtual switches).
#
# Option restore_ip=0 switches this off. NET_SCHEDULED is set when the
# script is placed; NET_RESULT is the text of the record's RESULT line.
WIN_NETCLASS='{4D36E972-E325-11CE-BFC1-08002BE10318}'
NET_SCHEDULED=""; NET_RESULT=""
WN_N=0
WN_NAME=(); WN_ADDR=(); WN_GW=(); WN_GWM=(); WN_IFM=(); WN_DNS=(); WN_NOTE=(); WN_VIRT=(); WN_SIG=()
WN_GUID=(); WN_GIVE=(); WN_WINS=(); WN_SUFFIX=(); WN_DNS6=(); WN_NBT=(); WN_DREG=()
declare -A WN_IP6=()
WN_OLD=0; WN_IP6_LOOSE=""

# wn_vals HIVE KEY VALUE: the IPv4 addresses in a value (multi-string or a
# comma / space separated string), one a line, in their order; anything
# that is not an IPv4 address (empty strings, text) is left out.
wn_vals() {
  hivexget "$1" "$2" "$3" 2>/dev/null | tr -d '\r' | tr ', ' '\n\n' | grep -E '^([0-9]{1,3}\.){3}[0-9]{1,3}$'
}
# wn_raw HIVE KEY VALUE: a value as hivexget prints it, one line a string.
wn_raw() { hivexget "$1" "$2" "$3" 2>/dev/null | tr -d '\r'; }
# wn_prefix MASK: 255.255.255.0 -> 24; "" for a mask that is not one.
wn_prefix() {
  local IFS=. o n=0 z=0
  for o in $1; do
    case "$o" in
      255) [ "$z" = 0 ] || return 0; n=$((n+8)) ;;
      254|252|248|240|224|192|128)
        [ "$z" = 0 ] || return 0; z=1
        case "$o" in 254) n=$((n+7)) ;; 252) n=$((n+6)) ;; 248) n=$((n+5)) ;; 240) n=$((n+4)) ;; 224) n=$((n+3)) ;; 192) n=$((n+2)) ;; 128) n=$((n+1)) ;; esac ;;
      0) z=1 ;;
      *) return 0 ;;
    esac
  done
  echo "$n"
}
# wn_safe TEXT: a connection name as it may appear in the Windows script
# and the record (letters, digits and a few signs; cmd's special
# characters can never get in).
wn_safe() { printf '%s' "$1" | tr -cd 'A-Za-z0-9 ._#+-' | cut -c1-60; }

# wn_ip6_hex ADDR: an IPv6 address as 32 hex digits; fails for anything
# else (a zone "%1", an IPv4 tail, text).
wn_ip6_hex() {
  local a=$1 l r g out="" n i
  [[ $a =~ ^[0-9A-Fa-f:]+$ ]] && [[ $a == *:* ]] || return 1
  if [[ $a == *::* ]]; then
    [[ ${a#*::} == *::* ]] && return 1
    l=${a%%::*}; r=${a#*::}
  else
    l=$a; r=""
  fi
  local -a L=() Rr=()
  [ -n "$l" ] && IFS=: read -r -a L <<<"$l"
  [ -n "$r" ] && IFS=: read -r -a Rr <<<"$r"
  n=$(( ${#L[@]} + ${#Rr[@]} ))
  if [[ $a == *::* ]]; then [ "$n" -le 7 ] || return 1; else [ "$n" = 8 ] || return 1; fi
  for g in "${L[@]}"; do [[ $g =~ ^[0-9A-Fa-f]{1,4}$ ]] || return 1; out="$out$(printf '%04x' $((16#$g)))"; done
  for ((i=n; i<8; i++)); do out="${out}0000"; done
  for g in "${Rr[@]}"; do [[ $g =~ ^[0-9A-Fa-f]{1,4}$ ]] || return 1; out="$out$(printf '%04x' $((16#$g)))"; done
  echo "$out"
}
# wn_ip6_str HEX32 [single]: the address written short (RFC 5952: lower
# case, the longest run of two or more zero groups as "::"); with "single"
# a lone zero group is shortened too (some Windows print it so).
wn_ip6_str() {
  local h=$1 min=2 i g bs=-1 bl=0 cs=-1 cl=0 out=""
  [ "${2:-}" = single ] && min=1
  local -a G=()
  for ((i=0; i<8; i++)); do G[$i]=$(printf '%x' $((16#${h:$((i*4)):4}))); done
  for ((i=0; i<8; i++)); do
    if [ "${G[$i]}" = 0 ]; then [ "$cs" -lt 0 ] && cs=$i; cl=$((cl+1)); [ "$cl" -gt "$bl" ] && { bs=$cs; bl=$cl; }
    else cs=-1; cl=0; fi
  done
  [ "$bl" -lt "$min" ] && bs=-1
  for ((i=0; i<8; i++)); do
    if [ "$i" = "$bs" ]; then out="$out::"; i=$((i+bl-1)); continue; fi
    case "$out" in ""|*:) out="$out${G[$i]}" ;; *) out="$out:${G[$i]}" ;; esac
  done
  echo "$out"
}
# wn_ip6 ADDR: the address in its short form, or fails.
wn_ip6() { local h; h=$(wn_ip6_hex "$1") || return 1; wn_ip6_str "$h"; }

# wn_ip6_static HIVE CS: fixed IPv6 addresses kept in the system's settings,
# into WN_IP6[{GUID}] (by interface) and WN_IP6_LOOSE (of no interface
# found). From Vista on Windows keeps addresses set by hand (netsh, the
# dialog) in its persistent store, Control\Nsi\{eb004a01-...} (the IPv6
# module), table 10 (unicast addresses): one value per address, named
# <interface LUID, 16 hex digits><address, 32 hex digits>, the data a
# binary record whose layout (prefix length, lifetimes) is not documented.
# So the addresses are FOUND, not given back. The LUID is matched to an
# interface by the card's NetLuidIndex and *IfType (class key): LUID =
# IfType<<48 | NetLuidIndex<<24, written little-endian. Written from
# memory of that store, not checked against a real system: a value that
# does not look so is left alone. Only global (2000::/3) and unique local
# (fc00::/7) addresses count; link-local ones Windows makes by itself.
wn_ip6_static() {
  local hive=$1 cs=$2 nsi cls sub idx typ luid g n h a
  local -a VN=()
  local -A BYLUID=()
  WN_IP6=(); WN_IP6_LOOSE=""
  nsi="\\$cs\\Control\\Nsi\\{eb004a01-9b1a-11d4-9123-0050047759bc}\\10"
  cls="\\$cs\\Control\\Class\\$WIN_NETCLASS"
  mapfile -t VN < <(printf 'cd %s\nlsval\n' "$nsi" | hivexsh "$hive" 2>/dev/null | tr -d '\r' | grep -oE '^"[0-9A-Fa-f]{48}"=' | tr -d '"=' | tr A-F a-f)
  [ "${#VN[@]}" = 0 ] && return 0
  for sub in $(printf 'cd %s\nls\n' "$cls" | hivexsh "$hive" 2>/dev/null | tr -d '\r' | grep -E '^[0-9]{4}$'); do
    g=$(wn_raw "$hive" "$cls\\$sub" NetCfgInstanceId | head -1 | tr a-z A-Z)
    idx=$(wn_raw "$hive" "$cls\\$sub" NetLuidIndex | head -1 | tr -cd '0-9')
    typ=$(wn_raw "$hive" "$cls\\$sub" '*IfType' | head -1 | tr -cd '0-9')
    [ -n "$g" ] && [ -n "$idx" ] && [ -n "$typ" ] || continue
    luid=$(printf '000000%02x%02x%02x%02x%02x' $((idx & 255)) $(((idx >> 8) & 255)) $(((idx >> 16) & 255)) $((typ & 255)) $(((typ >> 8) & 255)))
    BYLUID[$luid]=$g
  done
  for n in "${VN[@]}"; do
    h=${n:16:32}
    case "$h" in 2*|3*|fc*|fd*) ;; *) continue ;; esac
    a=$(wn_ip6_str "$h")
    g=${BYLUID[${n:0:16}]:-}
    if [ -n "$g" ]; then WN_IP6[$g]="${WN_IP6[$g]:+${WN_IP6[$g]} }$a"
    else WN_IP6_LOOSE="${WN_IP6_LOOSE:+$WN_IP6_LOOSE }$a"; fi
    log "network: a fixed IPv6 address in the system's settings: $a (interface ${g:-not found, LUID ${n:0:16}})"
  done
}

# wn_old HIVE: 1 for a Windows older than Vista / Server 2008 (read from
# the SOFTWARE hive beside HIVE, as win_virtio_net does), else 0.
wn_old() {
  local sw ver="" bld=""
  sw=$(ci "$(dirname "$1")" SOFTWARE) && {
    ver=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentVersion 2>/dev/null | tr -d '\r' | head -1)
    bld=$(hivexget "$sw" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  }
  case "$ver" in 5.*) bld=${bld:-2600} ;; esac
  if [ -n "$bld" ] && [ "$bld" -lt 6000 ]; then echo 1; else echo 0; fi
}

# wn_read HIVE CS: every interface with fixed IPv4 settings, into WN_*:
#   WN_NAME  its connection name ("Ethernet0"), or its id
#   WN_ADDR  "ip/mask ip/mask ..." in the registry's order
#   WN_GW    gateways; WN_DNS  DNS servers (in order)
#   WN_GWM   the gateways' metrics, one per gateway (0: automatic)
#   WN_IFM   the interface metric when one is set by hand, else empty
#   WN_NOTE  what is set there but is not given back ("; " separated):
#            a fixed IPv6 address, a VLAN id of the card's driver, a virtual
#            adapter, and on Windows before Vista the settings of WN_GIVE
#   WN_GIVE  the settings besides IPv4 that the first start gives back
#            (in words): WN_WINS WINS servers, WN_SUFFIX the connection's
#            DNS suffix, WN_DNS6 IPv6 DNS servers, WN_NBT NetBIOS over
#            TCP/IP (1 on, 2 off), WN_DREG DNS registration (off|suffix)
#   WN_VIRT  1: the adapter is not a card (team, virtual switch, VPN)
#   WN_SIG   the settings in one string, to see two that are the same
wn_read() {
  local hive=$1 cs=$2 key g ips masks i ip m p addr gw gwm ifm dns name pnp note give v d cls sub
  local -a IA=() MA=() GA=() GM=()
  local -A CLASSOF=()
  WN_N=0
  key="\\$cs\\Services\\Tcpip\\Parameters\\Interfaces"
  cls="\\$cs\\Control\\Class\\$WIN_NETCLASS"
  for g in $(printf 'cd %s\nls\n' "$key" | hivexsh "$hive" 2>/dev/null | tr -d '\r' | grep -E '^\{[0-9A-Fa-f-]+\}$'); do
    [ "$(wn_raw "$hive" "$key\\$g" EnableDHCP | head -1)" = 0 ] || continue
    mapfile -t IA < <(wn_raw "$hive" "$key\\$g" IPAddress)
    mapfile -t MA < <(wn_raw "$hive" "$key\\$g" SubnetMask)
    addr=""
    for i in "${!IA[@]}"; do
      ip=${IA[$i]}; m=${MA[$i]:-}
      printf '%s' "$ip" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}$' || continue
      [ "$ip" = 0.0.0.0 ] && continue
      p=$(wn_prefix "$m"); [ -n "$p" ] || { log "network: $ip on interface $g has no usable mask ($m); left out"; continue; }
      addr="$addr $ip/$m"
    done
    addr=${addr# }
    [ -n "$addr" ] || continue
    # The gateways and, in the same order, their metrics (seen on the lab:
    # a Windows 7 set up with netsh has metric 1, which used to be named as
    # "type this by hand" on every such machine).
    mapfile -t GA < <(wn_vals "$hive" "$key\\$g" DefaultGateway)
    mapfile -t GM < <(wn_raw "$hive" "$key\\$g" DefaultGatewayMetric)
    gw=""; gwm=""
    for i in "${!GA[@]}"; do
      [ "${GA[$i]}" = 0.0.0.0 ] && continue
      m=$(printf '%s' "${GM[$i]:-}" | tr -cd '0-9' | cut -c1-4)
      gw="$gw ${GA[$i]}"; gwm="$gwm $((10#${m:-0}))"
    done
    gw=${gw# }; gwm=${gwm# }
    dns=$(wn_vals "$hive" "$key\\$g" NameServer | tr '\n' ' '); dns=${dns% }
    name=$(wn_safe "$(wn_raw "$hive" "\\$cs\\Control\\Network\\$WIN_NETCLASS\\$g\\Connection" Name | head -1)")
    pnp=$(wn_raw "$hive" "\\$cs\\Control\\Network\\$WIN_NETCLASS\\$g\\Connection" PnPInstanceId | head -1 | tr a-z A-Z)
    note=""; give=""
    WN_WINS[$WN_N]=""; WN_SUFFIX[$WN_N]=""; WN_DNS6[$WN_N]=""; WN_NBT[$WN_N]=""; WN_DREG[$WN_N]=""
    # Given back at the first start (wn_more_cmd) from Vista / Server 2008
    # on; on an older Windows named for a person, as before (its netsh has
    # no "interface ipv4" / "ipv6 ... dnsservers").
    v=$(wn_vals "$hive" "\\$cs\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$g" NameServerList | tr '\n' ' '); v=${v% }
    [ -n "$v" ] && { WN_WINS[$WN_N]=$v; give="$give; WINS servers $v"; }
    v=$(wn_raw "$hive" "$key\\$g" Domain | head -1 | tr -cd 'A-Za-z0-9.-' | cut -c1-200)
    [ -n "$v" ] && { WN_SUFFIX[$WN_N]=$v; give="$give; DNS suffix of the connection $v"; }
    ifm=$(wn_raw "$hive" "$key\\$g" InterfaceMetric | head -1 | tr -cd '0-9' | cut -c1-4); ifm=$((10#${ifm:-0})); [ "$ifm" = 0 ] && ifm=""
    v=""; for d in $(wn_raw "$hive" "\\$cs\\Services\\Tcpip6\\Parameters\\Interfaces\\$g" NameServer | tr ', ' '\n\n' | grep ':'); do
      d=$(wn_ip6 "$d") || { log "network: \"$d\" in the IPv6 DNS servers of interface $g is not an IPv6 address; left out"; continue; }
      v="$v $d"
    done; v=${v# }
    [ -n "$v" ] && { WN_DNS6[$WN_N]=$v; give="$give; IPv6 DNS servers $v"; }
    # NetBIOS over TCP/IP: 1 on, 2 off (0, the default: as DHCP says, on for fixed settings).
    v=$(wn_raw "$hive" "\\$cs\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$g" NetbiosOptions | head -1 | tr -cd '0-9')
    case "$v" in 1) WN_NBT[$WN_N]=1; give="$give; NetBIOS over TCP/IP on" ;; 2) WN_NBT[$WN_N]=2; give="$give; NetBIOS over TCP/IP off" ;; esac
    # "Register this connection's addresses in DNS" off, or "use this
    # connection's suffix in DNS registration" on (both not the default).
    [ "$(wn_raw "$hive" "$key\\$g" RegistrationEnabled | head -1)" = 0 ] && { WN_DREG[$WN_N]=off; give="$give; its addresses not registered in DNS"; }
    [ -z "${WN_DREG[$WN_N]}" ] && [ "$(wn_raw "$hive" "$key\\$g" RegisterAdapterName | head -1)" = 1 ] && { WN_DREG[$WN_N]=suffix; give="$give; registered in DNS also under the connection's suffix"; }
    v=${WN_IP6[$(printf '%s' "$g" | tr a-z A-Z)]:-}
    [ -n "$v" ] && note="$note; fixed IPv6 address(es) $v: not given back (the prefix length and an IPv6 gateway are not read): type them on the new card (netsh interface ipv6 add address)"
    if [ "${WN_OLD:-0}" = 1 ] && [ -n "$give" ]; then
      note="$note; type these by hand, Windows older than Vista / Server 2008:${give#;}"
      give=""; WN_WINS[$WN_N]=""; WN_SUFFIX[$WN_N]=""; WN_DNS6[$WN_N]=""; WN_NBT[$WN_N]=""; WN_DREG[$WN_N]=""
    fi
    WN_GIVE[$WN_N]=${give#; }
    # A VLAN id is a setting of the card's driver (its class key).
    if [ "${#CLASSOF[@]}" = 0 ]; then
      CLASSOF[none]=1
      for sub in $(printf 'cd %s\nls\n' "$cls" | hivexsh "$hive" 2>/dev/null | tr -d '\r' | grep -E '^[0-9]{4}$'); do
        v=$(wn_raw "$hive" "$cls\\$sub" NetCfgInstanceId | head -1 | tr a-z A-Z)
        [ -n "$v" ] && CLASSOF[$v]=$sub
      done
    fi
    sub=${CLASSOF[$(printf '%s' "$g" | tr a-z A-Z)]:-}
    if [ -n "$sub" ]; then
      v=$(wn_raw "$hive" "$cls\\$sub" VlanID | head -1 | tr -cd '0-9'); [ -n "$v" ] && [ "$v" != 0 ] && note="$note; VLAN id $v was set in the old card's driver and the new card does not carry it: put the new VM's card on a network with VLAN $v on the platform (HCI: the virtual network or port the card is connected to), or set VLAN id $v in the new card's driver if its port passes tagged traffic"
    fi
    WN_VIRT[$WN_N]=0
    case "$pnp" in
      ""|PCI\\*|VMBUS\\*) ;;
      *) WN_VIRT[$WN_N]=1; note="$note; not a network card but a virtual adapter (${pnp%%\\*}: a team, a virtual switch or a VPN)" ;;
    esac
    WN_GUID[$WN_N]=$g; WN_NAME[$WN_N]=${name:-$g}; WN_ADDR[$WN_N]=$addr; WN_GW[$WN_N]=$gw; WN_DNS[$WN_N]=$dns
    WN_GWM[$WN_N]=$gwm; WN_IFM[$WN_N]=$ifm
    WN_NOTE[$WN_N]=${note#; }; WN_SIG[$WN_N]="$addr|$gw|$dns"
    WN_N=$((WN_N+1))
  done
}

# wn_desc K: the settings of interface K in words, for the record.
wn_desc() {
  local k=$1 a s=""
  for a in ${WN_ADDR[$k]}; do s="$s ${a%/*}/$(wn_prefix "${a#*/}")"; done
  printf '"%s": address%s, gateway %s, DNS %s' "${WN_NAME[$k]}" "$s" "${WN_GW[$k]:-none}" "${WN_DNS[$k]:-none}"
}
# wn_short K: the same, short, for the RESULT line.
wn_short() {
  local k=$1 a s=""
  for a in ${WN_ADDR[$k]}; do s="$s ${a%/*}/$(wn_prefix "${a#*/}")"; done
  printf '%s:%s' "${WN_NAME[$k]}" "$s"
  [ -n "${WN_GW[$k]}" ] && printf ' gw %s' "${WN_GW[$k]// /,}"
  [ -n "${WN_DNS[$k]}" ] && printf ' dns %s' "${WN_DNS[$k]// /,}"
  return 0
}

# wn_card_cmd K MAC N: the lines of hcimig-net.cmd for one card: a
# subroutine :setN with the netsh commands, and the call that finds the
# card and runs it.
wn_card_cmd() {
  local k=$1 mac=$2 n=$3 a first=1 i=1 d gw1="" g m gi=0
  local -a GWM=(${WN_GWM[$k]:-})
  mac=$(printf '%s' "$mac" | tr a-z A-Z | tr : -)
  set -- ${WN_ADDR[$k]}
  printf '%s\r\n' "set MAC=$mac" "set OLD=${WN_NAME[$k]}" "set IP1=${1%/*}" "call :card set$n"
  [ -n "${WN_GIVE[$k]:-}" ] && { printf '%s\r\n' "if defined NIC call :more$n"; wn_more_cmd "$k" "$n" >> "$WN_SUBS"; }
  {
    printf ':set%s\n' "$n"
    for g in ${WN_GW[$k]}; do gw1=$g; break; done
    # A metric the source set by hand goes with its gateway; 0 is "automatic".
    m=${GWM[0]:-0}; [ "$m" = 0 ] && m=""
    for a in ${WN_ADDR[$k]}; do
      if [ "$first" = 1 ]; then
        printf 'netsh interface ipv4 set address name="%%NIC%%" source=static address=%s mask=%s%s%s >> "%%NLOG%%" 2>&1 || set /a SBAD+=1\n' "${a%/*}" "${a#*/}" "${gw1:+ gateway=$gw1}" "${gw1:+${m:+ gwmetric=$m}}"
        first=0
      else
        printf 'netsh interface ipv4 add address name="%%NIC%%" address=%s mask=%s >> "%%NLOG%%" 2>&1 || call :has %s || set /a SBAD+=1\n' "${a%/*}" "${a#*/}" "${a%/*}"
      fi
    done
    for g in ${WN_GW[$k]}; do
      gi=$((gi+1))
      [ "$gi" = 1 ] && continue
      m=${GWM[$((gi-1))]:-0}; [ "$m" = 0 ] && m=""
      printf 'netsh interface ipv4 add route prefix=0.0.0.0/0 interface="%%NIC%%" nexthop=%s%s >> "%%NLOG%%" 2>&1\n' "$g" "${m:+ metric=$m}"
    done
    [ -n "${WN_IFM[$k]:-}" ] && printf 'netsh interface ipv4 set interface interface="%%NIC%%" metric=%s >> "%%NLOG%%" 2>&1\n' "${WN_IFM[$k]}"
    for d in ${WN_DNS[$k]}; do
      if [ "$i" = 1 ]; then
        printf 'netsh interface ipv4 set dnsservers name="%%NIC%%" source=static address=%s validate=no >> "%%NLOG%%" 2>&1 || netsh interface ipv4 set dnsservers name="%%NIC%%" source=static address=%s >> "%%NLOG%%" 2>&1 || set /a SBAD+=1\n' "$d" "$d"
      else
        printf 'netsh interface ipv4 add dnsservers name="%%NIC%%" address=%s index=%s validate=no >> "%%NLOG%%" 2>&1 || netsh interface ipv4 add dnsservers name="%%NIC%%" address=%s index=%s >> "%%NLOG%%" 2>&1 || set /a SBAD+=1\n' "$d" "$i" "$d" "$i"
      fi
      i=$((i+1))
    done
    printf 'exit /b 0\n'
  } >> "$WN_SUBS"
}

# wn_more_cmd K N: the subroutine :moreN of hcimig-net.cmd, run once the
# card was found (NIC, MAC): the settings of WN_GIVE besides IPv4. netsh for
# the IPv6 DNS servers and the WINS servers; the rest has no netsh word and
# is written into the new adapter's own keys with reg.exe (its interface id
# read from getmac's "Transport Name", \Device\Tcpip_{id}, by :guid). Then
# it waits until every one is in place (looking every 3 s for 30 s), sets
# them once more if not, and logs each one: done, or FAILED (NXBAD).
wn_more_cmd() {
  local k=$1 n=$2 d i=1 t a1 a2 IFK='HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%' NBK='HKLM\SYSTEM\CurrentControlSet\Services\NetBT\Parameters\Interfaces\Tcpip_%NGUID%'
  local -a SETL=() CHK=() WHAT=()
  for d in ${WN_DNS6[$k]:-}; do
    if [ "$i" = 1 ]; then
      SETL+=("netsh interface ipv6 set dnsservers name=\"%NIC%\" source=static address=$d validate=no >> \"%NLOG%\" 2>&1 || netsh interface ipv6 set dnsservers name=\"%NIC%\" source=static address=$d >> \"%NLOG%\" 2>&1")
    else
      SETL+=("netsh interface ipv6 add dnsservers name=\"%NIC%\" address=$d index=$i validate=no >> \"%NLOG%\" 2>&1 || netsh interface ipv6 add dnsservers name=\"%NIC%\" address=$d index=$i >> \"%NLOG%\" 2>&1")
    fi
    # Windows may print an address with one zero group shortened or not.
    a1=$d; a2=$(wn_ip6_str "$(wn_ip6_hex "$d")" single)
    t="/c:\"[ :]$a1 *\$\""; [ "$a2" != "$a1" ] && t="$t /c:\"[ :]$a2 *\$\""
    CHK+=("netsh interface ipv6 show dnsservers name=\"%NIC%\" 2>nul | findstr /r /i $t >nul 2>&1")
    WHAT+=("IPv6 DNS server $d")
    i=$((i+1))
  done
  i=1
  for d in ${WN_WINS[$k]:-}; do
    if [ "$i" = 1 ]; then
      SETL+=("netsh interface ipv4 set winsservers name=\"%NIC%\" source=static address=$d >> \"%NLOG%\" 2>&1")
    else
      SETL+=("netsh interface ipv4 add winsservers name=\"%NIC%\" address=$d index=$i >> \"%NLOG%\" 2>&1")
    fi
    CHK+=("netsh interface ipv4 show winsservers name=\"%NIC%\" 2>nul | findstr /r /c:\"[ :]$d *\$\" >nul 2>&1")
    WHAT+=("WINS server $d")
    i=$((i+1))
  done
  if [ -n "${WN_SUFFIX[$k]:-}" ]; then
    SETL+=("if defined NGUID reg add \"$IFK\" /v Domain /t REG_SZ /d ${WN_SUFFIX[$k]} /f >> \"%NLOG%\" 2>&1")
    CHK+=("reg query \"$IFK\" /v Domain 2>nul | find /i \" ${WN_SUFFIX[$k]}\" >nul 2>&1")
    WHAT+=("DNS suffix of the connection ${WN_SUFFIX[$k]}")
  fi
  if [ -n "${WN_NBT[$k]:-}" ]; then
    SETL+=("if defined NGUID reg add \"$NBK\" /v NetbiosOptions /t REG_DWORD /d ${WN_NBT[$k]} /f >> \"%NLOG%\" 2>&1")
    CHK+=("reg query \"$NBK\" /v NetbiosOptions 2>nul | find \"0x${WN_NBT[$k]}\" >nul 2>&1")
    WHAT+=("NetBIOS over TCP/IP $([ "${WN_NBT[$k]}" = 2 ] && echo off || echo on)")
  fi
  case "${WN_DREG[$k]:-}" in
    off)
      SETL+=("if defined NGUID reg add \"$IFK\" /v RegistrationEnabled /t REG_DWORD /d 0 /f >> \"%NLOG%\" 2>&1")
      CHK+=("reg query \"$IFK\" /v RegistrationEnabled 2>nul | find \"0x0\" >nul 2>&1")
      WHAT+=("its addresses not registered in DNS") ;;
    suffix)
      SETL+=("if defined NGUID reg add \"$IFK\" /v RegisterAdapterName /t REG_DWORD /d 1 /f >> \"%NLOG%\" 2>&1")
      CHK+=("reg query \"$IFK\" /v RegisterAdapterName 2>nul | find \"0x1\" >nul 2>&1")
      WHAT+=("registered in DNS also under the connection's suffix") ;;
  esac
  printf ':more%s\n' "$n"
  printf '%s\n' "echo %DATE% %TIME% hcimig: network: \"%NIC%\" also gets: ${WN_GIVE[$k]} >> \"%NLOG%\"" 'set XTRY=0'
  if [ -n "${WN_SUFFIX[$k]:-}${WN_NBT[$k]:-}${WN_DREG[$k]:-}" ]; then
    printf '%s\n' 'call :guid' "if not defined NGUID echo %DATE% %TIME% hcimig: network: the interface id of \"%NIC%\" (%MAC%) is not in getmac's answer: the settings kept in its own keys cannot be written >> \"%NLOG%\""
  fi
  printf ':more%s_set\n' "$n"
  printf '%s\n' "${SETL[@]}"
  printf '%s\n' 'set XWAIT=0'
  printf ':more%s_look\n' "$n"
  printf '%s\n' 'set XBAD=0'
  for t in "${CHK[@]}"; do printf '%s\n' "$t || set /a XBAD+=1"; done
  printf '%s\n' "if %XBAD% EQU 0 goto more${n}_log" 'set /a XWAIT+=1' "if %XWAIT% LSS 10 ping -n 4 127.0.0.1 >nul" "if %XWAIT% LSS 10 goto more${n}_look" \
    'set /a XTRY+=1' \
    "if %XTRY% LSS 2 echo %DATE% %TIME% hcimig: network: %XBAD% of these are not in place on \"%NIC%\" 30 s after they were set; set once more >> \"%NLOG%\"" \
    "if %XTRY% LSS 2 goto more${n}_set"
  printf ':more%s_log\n' "$n"
  for i in "${!CHK[@]}"; do
    printf '%s\n' 'set XOK=0' "${CHK[$i]} && set XOK=1" \
      "if %XOK%==1 echo %DATE% %TIME% hcimig: network: done: \"%NIC%\" has ${WHAT[$i]} >> \"%NLOG%\"" \
      "if %XOK%==0 echo %DATE% %TIME% hcimig: network: FAILED: \"%NIC%\" has not got ${WHAT[$i]}, see the answers above >> \"%NLOG%\"" \
      'if %XOK%==0 set /a NXBAD+=1'
  done
  printf 'exit /b 0\n'
}

# win_network ROOT HIVE CS: reads, decides, and places hcimig-net.cmd.
win_network() {
  local root=$1 hive=$2 cs=$3 win fb k j i ip hits nnew nsrc agent desc why="" placed=0 n=0 short=""
  local -a NEW=() DISTINCT=() TARGET=()
  local -A SEEN=() USED=()
  NET_SCHEDULED=""; NET_RESULT=""
  mark network start
  if [ "$(opt restore_ip 1)" != 1 ]; then
    why="switched off in Settings"
    case "$(opt restore_ip_why "")" in
      test) why="a test VM is not given the source's addresses" ;;
      job)  why="switched off for this machine" ;;
    esac
    log "network: fixed IP settings are not given back ($why)"
    NET_RESULT="off ($why)"
    mark network skip "$why"; return 0
  fi
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || { NET_RESULT="not-restored (no Windows folder)"; mark network skip "no Windows folder"; return 0; }
  # A network part of an earlier adaptation of these disks is not kept.
  fb=$(ci "$win" Temp hcimig-firstboot 2>/dev/null) && [ ! -L "$fb" ] && rm -f "$fb/hcimig-net.cmd" 2>/dev/null
  fb=""
  WN_OLD=$(wn_old "$hive")
  wn_ip6_static "$hive" "$cs"
  wn_read "$hive" "$cs"
  # Fixed IPv6 addresses of no interface with fixed IPv4 settings: named.
  local g6 v6=$WN_IP6_LOOSE
  for g6 in "${!WN_IP6[@]}"; do
    hivexget "$hive" "\\$cs\\Services\\Tcpip\\Parameters\\Interfaces\\$g6" EnableDHCP 2>/dev/null | tr -d '\r' | grep -qx 0 && \
      [ -n "$(wn_vals "$hive" "\\$cs\\Services\\Tcpip\\Parameters\\Interfaces\\$g6" IPAddress | grep -vx 0.0.0.0)" ] && continue
    v6="${v6:+$v6 }${WN_IP6[$g6]}"
  done
  [ -n "$v6" ] && warn "network: this Windows has fixed IPv6 address(es) in its settings that are not given back: $v6 (the prefix length and an IPv6 gateway are not read): type them on the new VM's card if it still needs them (netsh interface ipv6 add address)"
  if [ "$WN_N" = 0 ]; then
    log "network: no interface of this Windows has fixed IPv4 settings (DHCP): nothing to give back"
    fact network state "dhcp only"
    NET_RESULT="dhcp (nothing to restore)"
    mark network ok "DHCP only: nothing to restore"; return 0
  fi
  for k in $(seq 0 $((WN_N-1))); do
    log "network: fixed settings found: $(wn_desc "$k")"
    fact network interface "$(wn_desc "$k")"
    [ -n "${WN_GIVE[$k]}" ] && fact network also "${WN_NAME[$k]}: ${WN_GIVE[$k]}"
    [ -n "${WN_NOTE[$k]}" ] && fact network not_restored "${WN_NAME[$k]}: ${WN_NOTE[$k]}"
  done
  # The same settings on several interfaces (an old adapter and the one
  # that replaced it) are one configuration.
  for k in $(seq 0 $((WN_N-1))); do
    [ "${WN_VIRT[$k]}" = 1 ] && continue
    [ -n "${SEEN[${WN_SIG[$k]}]:-}" ] && { log "network: \"${WN_NAME[$k]}\" has the same settings as \"${WN_NAME[${SEEN[${WN_SIG[$k]}]}]}\" (an adapter of earlier hardware): counted once"; continue; }
    SEEN[${WN_SIG[$k]}]=$k; DISTINCT+=("$k")
  done
  # The new VM's cards, in the order the source's cards were paired with
  # them (see fix_nics): the cards of this VM, or the list in the option.
  if [ -n "$(opt nics "")" ]; then
    mapfile -t NEW < <(opt nics "" | jq -r '.[].mac // empty' 2>/dev/null | tr A-Z a-z | grep -E '^([0-9a-f]{2}:){5}[0-9a-f]{2}$')
  else
    mapfile -t NEW < <(local_macs | tr A-Z a-z | grep -E '^([0-9a-f]{2}:){5}[0-9a-f]{2}$')
    if [ "$(opt keep_mac 0)" = 1 ]; then
      # The job keeps the source's MAC addresses. Where hcimig operates the
      # destination, this VM has addresses of its own while this runs and
      # its cards get the source's at the switch to its own disk: the
      # settings are tied to the address each card will have then.
      local km kn=0
      for k in "${!NEW[@]}"; do
        km=$(jq -r --argjson i "$k" '(.machine.nics // [])[$i].mac // ""' "$JOB" 2>/dev/null | tr A-Z a-z)
        if [[ $km =~ ^([0-9a-f]{2}:){5}[0-9a-f]{2}$ ]] && [ "$km" != "${NEW[$k]}" ]; then NEW[$k]=$km; kn=$((kn+1)); fi
      done
      [ "$kn" = 0 ] || { log "network: the new VM keeps the source's MAC addresses: the settings are tied to those ($kn card(s) get theirs at the switch to the VM's own disk)"; fact network keep_mac "$kn card(s)"; }
    fi
  fi
  nnew=${#NEW[@]}
  nsrc=$(jq '(.machine.nics // []) | length' "$JOB" 2>/dev/null); nsrc=${nsrc:-0}
  # Addresses per card are known only from an agent inside the running
  # Windows. A machine read from the boot image reports the image's own
  # addresses, a VM read through its platform none.
  agent=$(jq -r 'if (.machine.platform == "windows") and ((.machine.boot_image // false) | not) and ([(.machine.nics // [])[] | (.addrs // [])[]] | length > 0) then 1 else 0 end' "$JOB" 2>/dev/null)
  fact network cards "new VM: $nnew, source: $nsrc, addresses per card from an agent: $([ "$agent" = 1 ] && echo yes || echo no)"
  if [ "${#DISTINCT[@]}" = 0 ]; then
    why="the fixed settings are on virtual adapters only (teams, virtual switches), which the new VM does not have"
  elif [ "$nnew" = 0 ]; then
    why="this VM has no network card"
  elif [ "$agent" = 1 ]; then
    for k in "${DISTINCT[@]}"; do
      ip=${WN_ADDR[$k]%%/*}
      hits=$(jq -r --arg ip "$ip" '[(.machine.nics // []) | to_entries[] | select([(.value.addrs // [])[] | split("/")[0]] | index($ip)) | .key] | map(tostring) | join(" ")' "$JOB" 2>/dev/null)
      set -- $hits
      if [ $# = 0 ]; then
        log "network: \"${WN_NAME[$k]}\" ($ip) was on none of the source's cards when its agent last reported (an adapter of earlier hardware, or a card without a link): not given back"
        fact network unmatched "${WN_NAME[$k]}: no card of the source had $ip"
      elif [ $# -gt 1 ]; then
        why="$ip was on more than one card of the source"; TARGET=(); break
      elif [ "$1" -ge "$nnew" ]; then
        warn "network: the source's card $(( $1 + 1 )) had $ip, and the new VM has only $nnew card(s): its settings are not given back"
      elif [ -n "${USED[$1]:-}" ]; then
        why="two different fixed configurations belong to the source's card $(( $1 + 1 ))"; TARGET=(); break
      else
        USED[$1]=1; TARGET+=("$k:${NEW[$1]}")
        log "network: \"${WN_NAME[$k]}\" was the source's card $(( $1 + 1 )) (its agent saw $ip there): its settings go to the new card $(( $1 + 1 )) (${NEW[$1]})"
        # IPv6 addresses the agent saw on that card: a fixed one is named
        # by wn_ip6_static; the others came from the network (router
        # advertisement, DHCPv6), which gives them to the new card too.
        v6=$(jq -r --argjson i "$1" '[((.machine.nics // [])[$i].addrs // [])[] | split("/")[0] | select(test(":")) | select(test("^(fe80|::1$)"; "i") | not)] | join(" ")' "$JOB" 2>/dev/null)
        [ -n "$v6" ] && [ -z "${WN_IP6[$(printf '%s' "${WN_GUID[$k]:-}" | tr a-z A-Z)]:-}" ] && log "network: the source's card $(( $1 + 1 )) also had the IPv6 address(es) $v6; no fixed IPv6 address of that card was found in the system's settings, so they are taken to come from the network (router advertisement, DHCPv6), which gives them to the new card the same way"
      fi
    done
    [ -z "$why" ] && [ "${#TARGET[@]}" = 0 ] && why="none of the fixed addresses was on a card of the source when its agent last reported"
  elif [ "$nnew" = 1 ] && [ "${#DISTINCT[@]}" = 1 ]; then
    k=${DISTINCT[0]}; TARGET=("$k:${NEW[0]}")
    log "network: one network card on this VM and one fixed configuration in the system: \"${WN_NAME[$k]}\" goes to the card ${NEW[0]}"
  elif [ "$nnew" = 1 ]; then
    why="this VM has one network card and the system has ${#DISTINCT[@]} different fixed configurations; which one belongs to it is not known (an agent inside the source would have told)"
  else
    why="this VM has $nnew network cards and nothing says which fixed configuration belongs to which card (an agent inside the source would have told)"
  fi
  if [ -n "$why" ] || [ "${#TARGET[@]}" = 0 ]; then
    why=${why:-nothing could be matched to a card}
    for k in "${DISTINCT[@]}"; do
      warn "network: NOT given back, type it on the console after the first start: $(wn_desc "$k")${WN_GIVE[$k]:+; also: ${WN_GIVE[$k]}}${WN_NOTE[$k]:+; and: ${WN_NOTE[$k]}}"
    done
    for k in $(seq 0 $((WN_N-1))); do
      [ "${WN_VIRT[$k]}" = 1 ] && warn "network: NOT given back (${WN_NOTE[$k]}): $(wn_desc "$k")"
    done
    log "network: fixed IP settings not given back: $why"
    NET_RESULT="not-restored ($why)"
    mark network skip "fixed IP settings NOT given back: $why"
    return 0
  fi
  # A card whose new network has an address of its own for it: that one is
  # set, with the source's other settings; or, when the network gives it by
  # DHCP and the source's does not fit there, the card keeps DHCP.
  if [ -n "$(opt card_addrs "")" ]; then
    local ci cip ccidr cgw a0 bits rest a
    local -a KEEP=()
    for i in "${!TARGET[@]}"; do
      k=${TARGET[$i]%%:*}; ci=""
      for j in "${!NEW[@]}"; do [ "${NEW[$j]}" = "${TARGET[$i]#*:}" ] && { ci=$j; break; }; done
      cip=$(ca_get "${ci:-0}" ip); ccidr=$(ca_get "${ci:-0}" cidr); cgw=$(ca_get "${ci:-0}" gw); bits=$(ca_bits "$ccidr")
      a0=${WN_ADDR[$k]%% *}; a0=${a0%/*}
      if [ -n "$cip" ] && ca_ip4 "$cip" && [ -n "$bits" ]; then
        [ "$a0" = "$cip" ] && { KEEP+=("${TARGET[$i]}"); continue; }
        log "network: \"${WN_NAME[$k]}\" had $a0 on the source; the new VM's card $((ci+1)) was given the address $cip/$bits${cgw:+, gateway $cgw} on its network: that one is set, with the DNS servers and other settings of the source"
        fact network new_address "${WN_NAME[$k]}: $a0 -> $cip/$bits${cgw:+ gw $cgw}"
        rest=${WN_ADDR[$k]#"${WN_ADDR[$k]%% *}"}
        [ -n "$rest" ] && warn "network: \"${WN_NAME[$k]}\" also had the address(es)$(for a in $rest; do printf ' %s' "${a%/*}"; done) on the source: not set on the new VM, whose network gives this card one address"
        WN_ADDR[$k]="$cip/$(ca_mask "$bits")"; WN_GW[$k]=""; WN_GWM[$k]=""
        ca_ip4 "$cgw" && { WN_GW[$k]=$cgw; WN_GWM[$k]=0; }
        KEEP+=("${TARGET[$i]}")
      elif [ -z "$cip" ] && [ -n "$bits" ] && [ "$(ca_get "${ci:-0}" dhcp)" = true ] && ! ca_in "$a0" "$ccidr"; then
        log "network: \"${WN_NAME[$k]}\" had the fixed address $a0 on the source, which is not in the new network $ccidr: the new card $((ci+1)) keeps DHCP and gets its address from there"
        fact network left_dhcp "${WN_NAME[$k]}: $a0 is not in $ccidr"
        warn "network: not set on the new VM, because its card gets an address from its network: $(wn_desc "$k")${WN_GIVE[$k]:+; also: ${WN_GIVE[$k]}}. Set by hand what it still needs (DNS servers of its domain, for example)"
      else
        [ -n "$bits" ] && ! ca_in "$a0" "$ccidr" && warn "network: \"${WN_NAME[$k]}\" gets its address $a0 back, which is not in the new network $ccidr: the new VM is not reachable until it has one of that network"
        KEEP+=("${TARGET[$i]}")
      fi
    done
    TARGET=("${KEEP[@]}")
    if [ "${#TARGET[@]}" = 0 ]; then
      NET_RESULT="platform (the source's fixed address is not in the new network, which gives the new VM its address)"
      mark network ok "the new VM's network gives the address: the source's fixed one does not fit there"
      return 0
    fi
  fi
  # The script for the first start.
  win_fresh_dir "$win" hcimig-firstboot && fb=$WIN_DIR || { warn "network: could not create the folder for the first-start script"; NET_RESULT="not-restored (could not write into the system)"; mark network fail "could not write into the system"; return 0; }
  WN_SUBS=$(mktemp)
  {
    printf '%s\r\n' \
      '@echo off' \
      'rem Placed by hcimig at migration: gives the new network card(s) the fixed IPv4 settings' \
      'rem this Windows had before. Called once by hcimig-run.cmd; result in %SystemRoot%\Temp\hcimig-net.log.' \
      'set NLOG=%SystemRoot%\Temp\hcimig-net.log' \
      'set NOK=0' \
      'set NBAD=0' \
      'set NXBAD=0' \
      'set NGUID=' \
      'if not defined FB set FB=%SystemRoot%\Temp\hcimig-firstboot' \
      "echo %DATE% %TIME% hcimig: network: ${#TARGET[@]} card(s) to give fixed settings >> \"%NLOG%\""
    for i in "${!TARGET[@]}"; do
      wn_card_cmd "${TARGET[$i]%%:*}" "${TARGET[$i]#*:}" "$((i+1))"
    done
    printf '%s\r\n' \
      "if %NBAD% GTR 0 echo %DATE% %TIME% hcimig: network: RESULT not all set: %NOK% of ${#TARGET[@]} card(s) have their settings, see above >> \"%NLOG%\"" \
      "if %NBAD% EQU 0 if %NXBAD% GTR 0 echo %DATE% %TIME% hcimig: network: RESULT not all set: %NOK% of ${#TARGET[@]} card(s) have their fixed addresses, %NXBAD% other setting(s) FAILED, see above >> \"%NLOG%\"" \
      "if %NBAD% EQU 0 if %NXBAD% EQU 0 echo %DATE% %TIME% hcimig: network: RESULT set: %NOK% of ${#TARGET[@]} card(s) have their fixed settings >> \"%NLOG%\"" \
      'exit /b 0' \
      '' \
      'rem call :card setN  - finds the card with MAC %MAC% (up to 10 minutes), leaves it alone when an' \
      'rem earlier start of Windows finished :setN on it (the file hcimig-net-setN.ok) and it still has %IP1%,' \
      'rem otherwise runs :setN and waits until Windows lists the address (it does so some seconds' \
      'rem after a set, longer on a card whose driver has just come: looking at once called settings' \
      'rem FAILED that were in place moments later); set once more only after a minute.' \
      'rem SBAD counts the netsh calls of :setN that were refused. A Windows that restarts itself' \
      'rem during its first start on new hardware refuses them ("A system shutdown is in progress")' \
      'rem after the first address is on the card: the rest (more addresses, the DNS servers) is then' \
      'rem missing, so the card is not marked, and the next start sets everything again.' \
      ':card' \
      'call :find' \
      'if not defined NIC goto card_none' \
      'call :has %IP1%' \
      'if not errorlevel 1 if exist "%FB%\hcimig-net-%1.ok" goto card_have' \
      'echo %DATE% %TIME% hcimig: network: adapter "%NIC%" (%MAC%) gets the fixed settings of "%OLD%" >> "%NLOG%"' \
      'set SBAD=0' \
      'call :%1' \
      'call :waithas %IP1% 20' \
      'set WBAD=%ERRORLEVEL%' \
      'if %WBAD% EQU 0 if %SBAD% EQU 0 goto card_ok' \
      'if %WBAD% NEQ 0 echo %DATE% %TIME% hcimig: network: %IP1% is not on "%NIC%" a minute after netsh; set once more >> "%NLOG%"' \
      'if %WBAD% EQU 0 echo %DATE% %TIME% hcimig: network: "%NIC%" has %IP1% but %SBAD% netsh call(s) for its other settings were refused, see the answers above (a restart of Windows that has begun does that; the next start then sets them); set once more in a minute >> "%NLOG%"' \
      'if %WBAD% EQU 0 ping -n 61 127.0.0.1 >nul' \
      'set SBAD=0' \
      'call :%1' \
      'call :waithas %IP1% 40' \
      'set WBAD=%ERRORLEVEL%' \
      'if %WBAD% EQU 0 if %SBAD% EQU 0 goto card_ok' \
      'if %WBAD% NEQ 0 echo %DATE% %TIME% hcimig: network: FAILED: %IP1% is not on "%NIC%" two minutes after the second netsh, see its answers above >> "%NLOG%"' \
      'if %WBAD% EQU 0 echo %DATE% %TIME% hcimig: network: FAILED: "%NIC%" has %IP1% but %SBAD% netsh call(s) for its other settings (more addresses, DNS servers) were refused twice, see the answers above >> "%NLOG%"' \
      'set /a NBAD+=1' \
      'exit /b 0' \
      ':card_ok' \
      'echo done > "%FB%\hcimig-net-%1.ok"' \
      'echo %DATE% %TIME% hcimig: network: done: "%NIC%" has %IP1% (listed after about %WSEC% s) >> "%NLOG%"' \
      'set /a NOK+=1' \
      'exit /b 0' \
      ':card_have' \
      'echo %DATE% %TIME% hcimig: network: "%NIC%" (%MAC%) already has %IP1%, set at an earlier start of this Windows: nothing changed >> "%NLOG%"' \
      'set /a NOK+=1' \
      'exit /b 0' \
      ':card_none' \
      'if not defined NAGAIN echo %DATE% %TIME% hcimig: network: FAILED: no adapter with MAC %MAC% appeared within 10 minutes; nothing changed >> "%NLOG%"' \
      'if defined NAGAIN echo %DATE% %TIME% hcimig: network: FAILED: no adapter with MAC %MAC% either after the platform guest tools; nothing changed >> "%NLOG%"' \
      'set /a NBAD+=1' \
      'exit /b 0' \
      '' \
      ':find' \
      'set NIC=' \
      'set TRY=0' \
      ':find_again' \
      'for /f "tokens=1 delims=," %%a in ('"'"'getmac /v /fo csv /nh 2^>nul ^| find /i "%MAC%"'"'"') do set NIC=%%~a' \
      'if defined NIC exit /b 0' \
      'set /a TRY+=1' \
      'if %TRY% GEQ 60 exit /b 1' \
      'if defined NAGAIN if %TRY% GEQ 12 exit /b 1' \
      'ping -n 11 127.0.0.1 >nul' \
      'goto find_again' \
      '' \
      'rem call :guid  - NGUID: the interface id of the card with MAC %MAC% ({...}, from getmac'"'"'s' \
      'rem \Device\Tcpip_{...}), only when its key is there; else empty.' \
      ':guid' \
      'set NGUID=' \
      'for /f "tokens=2 delims={}" %%g in ('"'"'getmac /v /fo csv /nh 2^>nul ^| find /i "%MAC%"'"'"') do set NGUID={%%g}' \
      'if not defined NGUID exit /b 1' \
      'reg query "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" >nul 2>&1 || set NGUID=' \
      'exit /b 0' \
      '' \
      ':has' \
      'netsh interface ipv4 show addresses name="%NIC%" 2>nul | findstr /r /c:"[ :]%1 *$" >nul' \
      'exit /b %ERRORLEVEL%' \
      '' \
      'rem call :waithas IP N  - looks for the address every 3 seconds, at most N+1 times.' \
      ':waithas' \
      'set WTRY=0' \
      ':waithas_again' \
      'set /a WSEC=WTRY*3' \
      'call :has %1' \
      'if not errorlevel 1 exit /b 0' \
      'set /a WTRY+=1' \
      'if %WTRY% GTR %2 exit /b 1' \
      'ping -n 4 127.0.0.1 >nul' \
      'goto waithas_again' \
      ''
    sed 's/$/\r/' "$WN_SUBS"
  } > "$fb/hcimig-net.cmd"
  rm -f "$WN_SUBS"
  NET_SCHEDULED=1
  for i in "${!TARGET[@]}"; do
    k=${TARGET[$i]%%:*}
    short="$short; $(wn_short "$k")"
    [ -n "${WN_GIVE[$k]}" ] && log "network: also given back on \"${WN_NAME[$k]}\" at the first start, each checked there afterwards: ${WN_GIVE[$k]}"
    [ -n "${WN_NOTE[$k]}" ] && warn "network: given back on \"${WN_NAME[$k]}\" except: ${WN_NOTE[$k]}"
  done
  for k in $(seq 0 $((WN_N-1))); do
    [ "${WN_VIRT[$k]}" = 1 ] && warn "network: NOT given back (${WN_NOTE[$k]}): $(wn_desc "$k")"
  done
  short=${short#; }
  log "network: the fixed settings will be given back by themselves at the first start of this Windows (result in %SystemRoot%\\Temp\\hcimig-net.log)"
  fact network state "scheduled for the first start: $short"
  NET_RESULT="scheduled ($short)"
  mark network ok "fixed IP settings scheduled for the first start: $short"
}
# END winnet -------------------------------------------------------------------

# umount_windows DEV: unmounts the Windows volume and only returns when
# everything is on the disk. With the ntfs-3g driver "umount" returns at once
# while the driver's own process still writes and closes the volume; a VM
# that is restarted in that moment starts Windows on a half-written file
# system.
umount_windows() {
  local dev=$1 i=0
  sync
  umount "$P" 2>/dev/null
  while pgrep -f "ntfs.*$dev( |\$)" >/dev/null 2>&1; do
    i=$((i+1)); [ "$i" -gt 300 ] && { warn "Windows volume $dev: the file system driver is still writing after 60 s"; break; }
    sleep 0.2
  done
  blockdev --flushbufs "$dev" 2>/dev/null
  sync
}

fix_windows() { # device
  local dev=$1 cfg hive cs reg svc n=0 why=""
  win_volume_begin
  mark mount start
  umount "$P" 2>/dev/null
  if ! why=$(mount -t ntfs3 -o rw,noatime "$dev" "$P" 2>&1) || grep -q " $P ntfs3 ro" /proc/mounts; then
    grep -q " $P ntfs3 ro" /proc/mounts && why="mounted read-only (the volume was not closed cleanly)"
    umount "$P" 2>/dev/null
    fact mount ntfs3 "not used: $(printf '%s' "${why:-no reason given}" | tr '\n' ' ' | cut -c1-160)"
    mount -t ntfs-3g -o rw,remove_hiberfile "$dev" "$P" 2>/dev/null || { warn "Windows volume $dev cannot be mounted read-write; boot-start drivers NOT enabled"; mark mount fail "Windows volume $dev cannot be mounted read-write"; return; }
  fi
  fact mount os windows
  fact mount driver "$(awk -v p="$P" '$2==p{print $3}' /proc/mounts | head -1)"
  cfg=$(ci "$P" Windows System32 config) || cfg=$(ci "$P" WINNT System32 config) || { umount "$P"; mark mount skip "no Windows\\System32\\config on $dev"; return; }
  hive=$(ci "$cfg" SYSTEM) || { umount "$P"; warn "Windows on $dev: SYSTEM hive not found"; mark mount fail "SYSTEM hive not found on $dev"; return; }
  log "Windows system volume on $dev"
  local swv; swv=$(ci "$cfg" SOFTWARE 2>/dev/null) && log "RESULT os=windows|$(win_os_line "$swv")"
  ga_windows "$hive"   # read only: the addresses in its settings (guestaddrs)
  mark mount ok "Windows system volume $dev mounted read-write"
  if [ "$ADAPT" != 1 ]; then
    # Left as it is: opened only to take hcimig's own agent out of the copy.
    log "Windows on $dev: left as it is (adapt=0); only the copy of the hcimig agent is removed"
    agent_cleanup "$P" windows
    AS_IS_LEFT=$((AS_IS_LEFT+1))
    mark unmount start; umount_windows "$dev"; mark unmount ok "Windows volume unmounted and written to disk"
    return
  fi
  mark registry start
  cp -f "$hive" "$hive.hcimig-bak"
  cs=$(hivexget "$hive" '\Select' Current 2>/dev/null | grep -o '[0-9]*' | head -1); cs=$(printf 'ControlSet%03d' "${cs:-1}")
  reg=$(mktemp)
  echo 'Windows Registry Editor Version 5.00' > "$reg"; echo >> "$reg"
  for svc in atapi intelide pciide msahci storahci viostor vioscsi; do
    hivexget "$hive" "\\$cs\\Services\\$svc" Start >/dev/null 2>&1 || continue
    printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Services\\%s]\r\n"Start"=dword:00000000\r\n\r\n' "$cs" "$svc" >> "$reg"
    if hivexsh "$hive" <<<"cd \\$cs\\Services\\$svc\\StartOverride" >/dev/null 2>&1; then
      printf '[-HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Services\\%s\\StartOverride]\r\n\r\n' "$cs" "$svc" >> "$reg"
    fi
    n=$((n+1)); enabled="${enabled:-} $svc"
  done
  # Windows XP / 2003 also need the controller in the critical device database.
  if hivexsh "$hive" <<<"cd \\$cs\\Control\\CriticalDeviceDatabase" >/dev/null 2>&1; then
    while IFS='|' read -r id service guid; do
      printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Control\\CriticalDeviceDatabase\\%s]\r\n"Service"="%s"\r\n"ClassGUID"="%s"\r\n\r\n' "$cs" "$id" "$service" "$guid" >> "$reg"
    done <<'EOF'
primary_ide_channel|atapi|{4D36E96A-E325-11CE-BFC1-08002BE10318}
secondary_ide_channel|atapi|{4D36E96A-E325-11CE-BFC1-08002BE10318}
*pnp0600|atapi|{4D36E96A-E325-11CE-BFC1-08002BE10318}
pci#ven_8086&dev_7010|intelide|{4D36E96A-E325-11CE-BFC1-08002BE10318}
pci#ven_8086&dev_7111|intelide|{4D36E96A-E325-11CE-BFC1-08002BE10318}
pci#cc_0101|pciide|{4D36E96A-E325-11CE-BFC1-08002BE10318}
EOF
  fi
  fact registry control_set "$cs"
  # VirtIO disk driver: already in the system, or taken from the tools image.
  win_virtio "$P" "$hive" "$cs" "$reg"
  [ "$WIN_VIRTIO" = injected ] && n=$((n+1))
  # VirtIO network driver: already in the system, or installed at the first start.
  win_virtio_net "$P" "$hive" "$cs"
  # The platform's tools, installed by themselves at the first start.
  tools_firstboot_windows "$P" "$cs"
  # The fixed network settings, given back at the first start.
  win_network "$P" "$hive" "$cs"
  CUR=registry
  # A Windows before Vista: no "Found New Hardware" at every sign-in.
  win_quiet_hw "$P"
  # And no hang at shutdown from the platform's USB pointer device.
  win_usb_pointer "$P" "$hive" "$cs" "$reg"
  [ -n "$HW_POINTER" ] && n=$((n+1))
  # The stores of the source's shadow copies that were not read.
  win_dead_stores "$P"
  # The new VM's data disks online at the first start (the new-disk policy).
  win_disks_online "$P" "$hive" "$cs" "$reg"
  [ -n "$DISKS_SCHEDULED" ] && n=$((n+1))
  # The old platform's tools: found, their services disabled, the
  # uninstall placed for the first start.
  win_old_tools "$P" "$hive" "$cs" "$reg"
  [ -n "$OLDTOOLS_DISABLED" ] && n=$((n+1))
  # One one-time service runs them all (network first).
  firstboot_windows "$P" "$cs" "$reg"
  [ "$FIRSTBOOT_PLACED" = 1 ] && n=$((n+1))
  if [ "$n" -gt 0 ] && hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SYSTEM' "$hive" "$reg" 2>/tmp/hivex.log; then
    log "Windows: boot-start enabled for inbox storage drivers:${enabled:-} ($cs)"
    fact registry boot_start "${enabled:-}"
    mark registry ok "boot-start enabled for inbox storage drivers:${enabled:-} ($cs)"
    WINDOWS_DONE=1
    if [ "$WIN_VIRTIO" = injected ] || [ "$WIN_NETKVM" = staged ]; then
      local swh; swh=$(ci "$cfg" SOFTWARE) && { win_device_path "$swh" || warn "Windows: could not tell Windows where the other VirtIO drivers are ($(tail -1 /tmp/hivex-sw.log 2>/dev/null)); the disk driver itself is in place"; }
      # A Windows before 10: so that it can install them by itself.
      [ -n "$swh" ] && win_trust_drivers "$swh"
    fi
    if [ -n "$WIN_VIRTIO" ]; then
      VIRTIO_OK=1
      log "RESULT virtio=yes (Windows carries the VirtIO disk driver: $WIN_VIRTIO)"
    else
      log "Windows: stays on an IDE disk: $WIN_VIRTIO_WHY"
      fact registry virtio "no: $WIN_VIRTIO_WHY"
      log "RESULT virtio=no (the disk stays on IDE)"
    fi
    case "$WIN_NETKVM" in
      present) log "RESULT virtio_net=yes (Windows carries the VirtIO network driver: present)" ;;
      staged)  log "RESULT virtio_net=yes (Windows gets the VirtIO network driver at its first start: staged)" ;;
      *)       WIN_CARD=$(win_own_card "$P")
               log "Windows: the network cards become $WIN_CARD: $WIN_NETKVM_WHY"
               fact registry virtio_net "no: $WIN_NETKVM_WHY"
               log "RESULT virtio_net=no ($WIN_NETKVM_WHY; the network cards become $WIN_CARD)" ;;
    esac
    [ "$WIN_CARD" = rtl8139 ] && log "$WIN_CARD_RESULT"
    [ -n "$NET_RESULT" ] && log "RESULT network=$NET_RESULT"
    ot_flush
  else
    # The one-time service is not registered: nothing installs a driver
    # that is only staged.
    ot_flush failed
    if [ "$WIN_NETKVM" = present ]; then log "RESULT virtio_net=yes (Windows carries the VirtIO network driver: present)"
    else WIN_CARD=$(win_own_card "$P"); log "RESULT virtio_net=no (the registry could not be changed; the network cards become $WIN_CARD)"; fi
    [ "$WIN_CARD" = rtl8139 ] && log "$WIN_CARD_RESULT"
    if [ -n "$NET_SCHEDULED" ]; then
      warn "network: the fixed settings are NOT given back: the one-time service could not be registered"
      log "RESULT network=not-restored (the registry could not be changed)"
    elif [ -n "$NET_RESULT" ]; then
      log "RESULT network=$NET_RESULT"
    fi
    cp -f "$hive.hcimig-bak" "$hive"
    warn "Windows: registry update failed ($(tail -1 /tmp/hivex.log 2>/dev/null)); original hive restored"
    mark registry fail "registry update failed ($(tail -1 /tmp/hivex.log 2>/dev/null)); original hive restored"
  fi
  rm -f "$reg"; sync
  agent_cleanup "$P" windows
  mark unmount start; umount_windows "$dev"; mark unmount ok "Windows volume unmounted and written to disk"
}

# --------------------------------------------------------------------------
# UEFI: firmware boot entries live in NVRAM and did not travel with the
# disk. Make sure the removable-media path exists so any firmware boots it.
fix_esp() { # device
  local dev=$1 efi boot src d
  mark uefi start
  fact uefi esp "$dev"
  mount -t vfat "$dev" "$P" 2>/dev/null || { mark uefi skip "ESP $dev cannot be mounted"; return; }
  efi=$(ci "$P" EFI) || { umount "$P"; mark uefi skip "ESP $dev has no EFI directory"; return; }
  fact uefi loaders "$(ls "$efi" 2>/dev/null | tr '\n' ' ')"
  if ci "$efi" BOOT BOOTX64.EFI >/dev/null; then umount "$P"; mark uefi skip "fallback loader EFI/BOOT/BOOTX64.EFI already present on $dev"; return; fi
  boot=$(ci "$efi" BOOT) || { boot="$efi/BOOT"; mkdir -p "$boot"; }
  if src=$(ci "$efi" Microsoft Boot bootmgfw.efi); then
    cp "$src" "$boot/BOOTX64.EFI" && log "ESP $dev: installed Windows boot manager as fallback loader"
  else
    for d in "$efi"/*/; do
      case "$(basename "$d" | tr a-z A-Z)" in BOOT|MICROSOFT) continue ;; esac
      if src=$(ci "$d" shimx64.efi); then
        cp "$src" "$boot/BOOTX64.EFI"; cp "$d"/* "$boot/" 2>/dev/null
        log "ESP $dev: installed $(basename "$d") shim as fallback loader"; break
      elif src=$(ci "$d" grubx64.efi); then
        cp "$src" "$boot/BOOTX64.EFI"; [ -f "$d/grub.cfg" ] && cp "$d/grub.cfg" "$boot/"
        log "ESP $dev: installed $(basename "$d") grub as fallback loader"; break
      fi
    done
    ci "$efi" BOOT BOOTX64.EFI >/dev/null || warn "ESP $dev: no boot loader found to install as fallback; add a UEFI boot entry by hand if the VM does not boot"
  fi
  if ci "$efi" BOOT BOOTX64.EFI >/dev/null; then mark uefi ok "fallback loader installed on $dev"; else mark uefi fail "no boot loader found on $dev to install as fallback"; fi
  sync; umount "$P" 2>/dev/null
}

# BEGIN encrypted
# A volume that is encrypted on the disk (BitLocker, LUKS) was copied as it
# is, block for block, and cannot be read here: nothing inside it can be
# adapted (no driver, no tools, no network settings). It is recognized by its
# first bytes, so that the record says this and not "no system found".
# BitLocker also when it is suspended or waiting to be switched on: the
# volume is in the BitLocker format either way; such a volume keeps its key
# in the clear (bitlocker_clear_key) and is "BitLocker-suspended".
encrypted_of() { # device or file -> "BitLocker" | "BitLocker-suspended" | "LUKS" | nothing
  local sig
  sig=$(dd if="$1" bs=1 skip=3 count=8 2>/dev/null | tr -d '\0')
  if [ "$sig" = "-FVE-FS-" ]; then
    if bitlocker_clear_key "$1"; then echo BitLocker-suspended; else echo BitLocker; fi
    return
  fi
  sig=$(dd if="$1" bs=1 count=4 2>/dev/null | tr -d '\0')
  [ "$sig" = "LUKS" ] && { echo LUKS; return; }
  case "$(fstype_of "$1")" in BitLocker) echo BitLocker ;; crypto_LUKS) echo LUKS ;; esac
}
# bitlocker_clear_key: does this BitLocker volume keep its key in the clear
# (protection suspended, or not switched on yet)? Windows then opens it at
# the start without asking for a key. The same reading as the manager's
# (inventory.BitLockerClearKey): Windows 7 / Server 2008 R2 and later only
# (the identifier at byte 160); the metadata copies named at bytes 176, 184
# and 192; the first that reads whole decides; a key protector of type 0 is
# the clear key. Anything that does not read as such: no (the safe side).
bitlocker_clear_key() { # device or file -> exit 0 when suspended
  local h o i k b shift_by
  h=$(dd if="$1" bs=8 skip=20 count=5 2>/dev/null | od -An -v -tu1 | tr -s ' \n' ' ')
  # shellcheck disable=SC2086
  set -- "$1" $h
  [ $# -eq 41 ] || return 1
  [ "${2}.${3}.${4}.${5}.${6}.${7}.${8}.${9}.${10}.${11}.${12}.${13}.${14}.${15}.${16}.${17}" = "59.214.103.73.41.46.216.74.131.153.246.163.57.227.208.1" ] || return 1
  for i in 0 1 2; do
    shift_by=$((18 + 8 * i))
    o=0
    for k in 7 6 5 4 3 2 1 0; do
      eval "b=\${$((shift_by + k))}"
      o=$(( (o << 8) | b ))
    done
    [ "$o" -gt 0 ] && [ $((o % 512)) = 0 ] || continue
    case $(dd if="$1" bs=512 skip=$((o / 512)) count=128 2>/dev/null | od -An -v -tu1 | awk '
      { for (i = 1; i <= NF; i++) b[n++] = $i + 0 }
      function u16(p) { return b[p] + 256 * b[p+1] }
      function u32(p) { return u16(p) + 65536 * u16(p+2) }
      END {
        if (n < 112) { print "bad"; exit }
        sig = sprintf("%c%c%c%c%c%c%c%c", b[0], b[1], b[2], b[3], b[4], b[5], b[6], b[7])
        if (sig != "-FVE-FS-" || u16(10) != 2) { print "bad"; exit }
        size = u32(64)
        if (u32(68) != 1 || u32(72) != 48 || size < 48 || 64 + size > n) { print "bad"; exit }
        end = 64 + size
        for (p = 112; p + 8 <= end; p += es) {
          es = u16(p)
          if (es < 8 || p + es > end) break
          if (u16(p+2) == 2 && u16(p+4) == 8 && es >= 36 && u16(p+34) == 0) { print "clear"; exit }
        }
        print "keyed"
      }') in
      clear) return 0 ;;
      keyed) return 1 ;;
    esac
  done
  return 1
}
ENC_BITLOCKER=""; ENC_LUKS=""; ENC_BL_SUSPENDED=""
note_encrypted() { # device kind: remembered; said after the walk (report_encrypted)
  case "$2" in
    BitLocker) ENC_BITLOCKER="$ENC_BITLOCKER $1" ;;
    BitLocker-suspended) ENC_BITLOCKER="$ENC_BITLOCKER $1"; ENC_BL_SUSPENDED="$ENC_BL_SUSPENDED $1" ;;
    LUKS) ENC_LUKS="$ENC_LUKS $1" ;;
  esac
}
bl_suspended() { case " $ENC_BL_SUSPENDED " in *" $1 "*) return 0 ;; esac; return 1; }
# What an encrypted volume means depends on whether the system itself could
# be read: a data volume next to a readable system is only named.
report_encrypted() {
  local d
  for d in $ENC_BITLOCKER; do
    if [ "${WINDOWS_DONE:-0}" != 0 ] && bl_suspended "$d"; then
      warn "$d is a BitLocker volume (not the Windows system volume): it was copied exactly as it is, still encrypted. Windows itself was adapted. BitLocker is suspended on it: Windows opens it without asking for a key; run Resume-BitLocker for it on the new VM afterwards"
    elif [ "${WINDOWS_DONE:-0}" != 0 ]; then
      warn "$d is a BitLocker volume (not the Windows system volume): it was copied exactly as it is, still encrypted. Windows itself was adapted. The volume is unlocked the way it was on the source; have its password or recovery key at hand"
    elif bl_suspended "$d"; then
      warn "$d is a BitLocker volume: it was copied exactly as it is, still encrypted, and cannot be read here. Nothing in it was adapted: no VirtIO disk driver, no HCI tools, the disk stays on IDE. BitLocker is suspended on it: Windows starts without asking for the key; run Resume-BitLocker on the new VM afterwards (a volume whose key is kept by a TPM needs the new VM's TPM 2.0). For an adapted system, migrate it through the agent inside Windows"
    else
      warn "$d is a BitLocker volume: it was copied exactly as it is, still encrypted, and cannot be read here. Nothing in it was adapted: no VirtIO disk driver, no HCI tools, the disk stays on IDE. At its first start on HCI Windows asks for the BitLocker recovery key: that is expected, have the key at hand. To start without the prompt, suspend BitLocker on the source before the final copy and resume it on the new VM. For an adapted system, migrate it through the agent inside Windows"
    fi
  done
  for d in $ENC_LUKS; do
    if [ "${LINUX_DONE:-0}" != 0 ]; then
      warn "$d is a LUKS-encrypted volume (not the system's root): it was copied exactly as it is. The system itself was adapted. The volume is opened the way it was on the source"
    else
      warn "$d is a LUKS-encrypted volume: it was copied exactly as it is and cannot be read here. Nothing inside it was adapted (no ramdisk check, no network names, no HCI tools). The system still asks for its passphrase at the start, as before; if it does not find its disk on HCI, start it from its rescue entry and rebuild the ramdisk with the virtio drivers"
    fi
  done
}
# END encrypted

# BEGIN guestaddrs ---------------------------------------------------------------
# The IPv4 addresses the copied system holds by its own network settings.
# They are collected while its file systems are open anyway and printed in
# one line at the end ("RESULT addrs=192.0.2.10 192.0.2.11"). The boot
# image then asks on the new VM's own network cards whether one of them
# answers there, before the VM is started with this system (the receiver,
# internal/addrlook): a source read through its platform reports no
# addresses, so its own settings are the only place to learn them.
# Nothing is changed here, in the system or on the network: files and the
# registry are only read.
#   Linux:   the fixed addresses in ifcfg files (Red Hat, SUSE),
#            /etc/network/interfaces, netplan, NetworkManager connections
#            and systemd-networkd. An address from DHCP is not in any of
#            them and is not found.
#   Windows: every interface's fixed addresses, and for an interface with
#            DHCP the address of a lease that has not run out (a DHCP
#            server gives the same card the same address again).
# Settings of a card the machine no longer has (an adapter of earlier
# hardware) are found too: the registry and the files keep them.
# IPv6 addresses are not collected. A system left as it is (adapt=0) is
# not opened for this: the line is then missing, and only the addresses
# its source reported itself are looked for.
GUEST_ADDRS=""
# ga_add WORD...: every word that is an IPv4 address ("192.0.2.10" or
# "192.0.2.10/24") a machine could hold is added, once.
ga_add() {
  local w ip
  for w in "$@"; do
    ip=${w%%/*}
    printf '%s' "$ip" | grep -Eq '^([0-9]{1,3}\.){3}[0-9]{1,3}$' || continue
    case "$ip" in 0.*|127.*|169.254.*|255.*|22[4-9].*|23[0-9].*|24[0-9].*|25[0-5].*) continue ;; esac
    case " $GUEST_ADDRS " in *" $ip "*) ;; *) GUEST_ADDRS="${GUEST_ADDRS:+$GUEST_ADDRS }$ip" ;; esac
  done
}
# ga_linux ROOT: the fixed addresses in a Linux system's network settings.
ga_linux() {
  local r=$1 f
  for f in "$r"/etc/sysconfig/network-scripts/ifcfg-* "$r"/etc/sysconfig/network/ifcfg-*; do
    [ -f "$f" ] || continue
    case "$f" in *ifcfg-lo|*.bak|*.orig|*.rpmsave|*.rpmnew|*~) continue ;; esac
    # IPADDR=192.0.2.10, IPADDR0=..., IPADDR_1='192.0.2.10/24' (SUSE)
    ga_add $(sed -n -E "s/^[[:space:]]*IPADDR[_0-9A-Za-z]*=[\"']?([0-9.]+(\/[0-9]+)?).*/\1/p" "$f" 2>/dev/null)
  done
  for f in "$r"/etc/network/interfaces "$r"/etc/network/interfaces.d/*; do
    [ -f "$f" ] || continue
    ga_add $(sed -n -E 's/^[[:space:]]*address[[:space:]]+([0-9.]+(\/[0-9]+)?).*/\1/p' "$f" 2>/dev/null)
  done
  for f in "$r"/etc/netplan/*.yaml; do
    [ -f "$f" ] || continue
    # A card's addresses are written with their prefix ("192.0.2.10/24"),
    # in one line after "addresses:" or as list items; name servers have
    # no prefix, routes ("- to: 10.0.0.0/8") do not start with an address.
    ga_add $(grep -E "^[[:space:]]*(addresses:|-[[:space:]]*[\"']?[0-9])" "$f" 2>/dev/null | grep -oE '([0-9]{1,3}\.){3}[0-9]{1,3}/[0-9]{1,2}')
  done
  for f in "$r"/etc/NetworkManager/system-connections/*; do
    [ -f "$f" ] || continue
    # address1=192.0.2.10/24,192.0.2.1 (the old form: addresses1=192.0.2.10;24;192.0.2.1;)
    ga_add $(sed -n -E 's/^address(es)?[0-9]*=([0-9.]+).*/\2/p' "$f" 2>/dev/null)
  done
  for f in "$r"/etc/systemd/network/*.network; do
    [ -f "$f" ] || continue
    ga_add $(sed -n -E 's/^[[:space:]]*Address=([0-9.]+).*/\1/p' "$f" 2>/dev/null)
  done
  return 0
}
# ga_windows HIVE: the addresses in a Windows system's SYSTEM hive.
ga_windows() {
  local hive=$1 cs key g lt now
  cs=$(hivexget "$hive" '\Select' Current 2>/dev/null | grep -o '[0-9]*' | head -1); cs=$(printf 'ControlSet%03d' "${cs:-1}")
  key="\\$cs\\Services\\Tcpip\\Parameters\\Interfaces"
  now=$(date +%s)
  for g in $(printf 'cd %s\nls\n' "$key" | hivexsh "$hive" 2>/dev/null | tr -d '\r' | grep -E '^\{[0-9A-Fa-f-]+\}$'); do
    if [ "$(hivexget "$hive" "$key\\$g" EnableDHCP 2>/dev/null | tr -d '\r' | head -1)" = 0 ]; then
      ga_add $(hivexget "$hive" "$key\\$g" IPAddress 2>/dev/null | tr -d '\r' | tr ', ' '\n\n')
    else
      lt=$(hivexget "$hive" "$key\\$g" LeaseTerminatesTime 2>/dev/null | tr -cd '0-9' | cut -c1-12)
      [ -n "$lt" ] && [ "$lt" -gt "$now" ] && ga_add $(hivexget "$hive" "$key\\$g" DhcpIPAddress 2>/dev/null | tr -d '\r' | tr ', ' '\n\n')
    fi
  done
  return 0
}
# ga_result: the one line the receiver reads, when something was found.
ga_result() {
  [ -n "$GUEST_ADDRS" ] || return 0
  fact detect guest_addrs "$GUEST_ADDRS"
  log "RESULT addrs=$GUEST_ADDRS"
}
# END guestaddrs -----------------------------------------------------------------

# --------------------------------------------------------------------------
# Walk every filesystem on the destination disks.
LINUX_DONE=0; WINDOWS_DONE=0; FOUND_OS=0
mark detect start
for dev in $(all_blockdevs); do
  enc=$(encrypted_of "$dev"); [ -n "$enc" ] && { fact detect encrypted "$dev ($enc)"; note_encrypted "$dev" "$enc"; continue; }
  fstype=$(fstype_of "$dev"); [ -n "$fstype" ] || continue
  case "$fstype" in
    ext2|ext3|ext4|xfs|reiserfs|jfs|f2fs)
      [ "$(opt fix_linux 1)" = 1 ] || continue
      mount -o ro "$dev" "$P" 2>/dev/null || continue
      isroot=0; [ -f "$P/etc/fstab" ] && { [ -e "$P/etc/os-release" ] || [ -e "$P/bin/sh" ] || [ -e "$P/usr/bin" ]; } && isroot=1
      umount "$P"
      [ "$isroot" = 1 ] && { FOUND_OS=1; fact detect linux_root "$dev ($fstype)"; if as_is_skip linux; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Linux system on $dev: left as it is (adapt=0), not opened"; else fix_linux_root "$dev"; fi; } ;;
    btrfs)
      [ "$(opt fix_linux 1)" = 1 ] || continue
      for sv in "" @ root; do
        mount -o "ro${sv:+,subvol=$sv}" "$dev" "$P" 2>/dev/null || continue
        isroot=0; [ -f "$P/etc/fstab" ] && isroot=1
        # Which subvolume the file system's default is, for the record: on a
        # system with snapshots it is one of them (openSUSE:
        # @/.snapshots/1/snapshot), and the line said only "btrfs".
        svd=""; [ -n "$sv" ] || svd=$(btrfs subvolume show "$P" 2>/dev/null | head -n 1 | tr -d '\r' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
        case "$svd" in ""|/|"<FS_TREE>") svd="" ;; esac
        umount "$P"
        [ "$isroot" = 1 ] && { FOUND_OS=1; fact detect linux_root "$dev (btrfs${sv:+ subvol=$sv}${svd:+, the default subvolume $svd})"; if as_is_skip linux; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Linux system on $dev: left as it is (adapt=0), not opened"; else fix_linux_root "$dev" "${sv:+subvol=$sv}"; fi; break; }
      done ;;
    ntfs)
      [ "$(opt fix_windows 1)" = 1 ] || continue
      mount -t ntfs3 -o ro "$dev" "$P" 2>/dev/null || mount -t ntfs-3g -o ro "$dev" "$P" 2>/dev/null || continue
      iswin=0; { ci "$P" Windows System32 config >/dev/null || ci "$P" WINNT System32 config >/dev/null; } && iswin=1
      umount "$P"
      [ "$iswin" = 1 ] && { FOUND_OS=1; fact detect windows_system "$dev"; if as_is_skip windows; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Windows on $dev: left as it is (adapt=0), not opened"; else fix_windows "$dev"; fi; } ;;
  esac
done
report_encrypted
if [ "$ADAPT" != 1 ]; then
  mark detect ok "$AS_IS_LEFT system(s) found and left as they are (adapt=0)"
elif [ "$FOUND_OS" = 1 ]; then
  mark detect ok "operating system found (Linux adapted: $LINUX_DONE, Windows adapted: $WINDOWS_DONE)"
elif [ -n "$ENC_BITLOCKER$ENC_LUKS" ]; then
  mark detect fail "no system could be adapted: the disks hold encrypted volumes (${ENC_BITLOCKER:+BitLocker:$ENC_BITLOCKER}${ENC_BITLOCKER:+${ENC_LUKS:+; }}${ENC_LUKS:+LUKS:$ENC_LUKS}), copied as they are"
else
  mark detect fail "no Linux or Windows installation recognized on the destination disks"
fi

if [ "$ADAPT" != 1 ]; then
  mark uefi skip "left as it is (adapt=0)"
elif [ "$(opt fix_uefi 1)" = 1 ]; then
  HAS_ESP=0
  for dev in $(all_blockdevs); do
    [ "$(fstype_of "$dev")" = vfat ] || continue
    case "$(parttype_of "$dev")" in c12a7328-f81f-11d2-ba4b-00a0c93ec93b|0xef) HAS_ESP=1; fix_esp "$dev" ;; esac
  done
  [ "$HAS_ESP" = 1 ] || mark uefi skip "no EFI system partition on the destination disks (BIOS boot)"
else
  mark uefi skip "fix_uefi=0"
fi

if [ "$AGENT_CLEANUP_DONE" != 1 ]; then
  if [ "$(opt agent_cleanup 0)" = 1 ]; then
    mark agent-cleanup skip "no $(opt agent_os '') system was adapted on these disks, so the copy of the agent was not looked for"
  else
    mark agent-cleanup skip "not asked: the job keeps the agent, or nothing was installed on the source"
  fi
fi

mark cleanup start
sync
ldm_down
vgchange -an >/dev/null 2>&1
mdadm --stop --scan >/dev/null 2>&1
mark cleanup ok "disks synced, volume groups and RAID sets stopped"

if [ "$ADAPT" != 1 ]; then
  as_is_finish
  exit 0
fi
if [ "$FOUND_OS" != 1 ]; then
  log "RESULT adapted=none"
  if [ -n "$ENC_BITLOCKER$ENC_LUKS" ]; then
    log "the system is on an encrypted volume; data copied, nothing adapted"
    log "RESULT encrypted=${ENC_BITLOCKER:+bitlocker}${ENC_BITLOCKER:+${ENC_LUKS:+,}}${ENC_LUKS:+luks}"
  else
    log "no Linux or Windows installation recognized on the destination disks; data copied, nothing adapted"
  fi
fi
[ "$FIRMWARE" = uefi ] && log "reminder: this guest boots with UEFI; the VM firmware must be UEFI"
ga_result
fact cleanup warnings "$WARNINGS"
log "RESULT warnings=$WARNINGS"
if [ "$WARNINGS" -gt 0 ]; then
  log "finished with $WARNINGS warning(s) - read the WARN lines above before booting the VM"
else
  log "finished: guest adapted, no warnings"
fi
exit 0
