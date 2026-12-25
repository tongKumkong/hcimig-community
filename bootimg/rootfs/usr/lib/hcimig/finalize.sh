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
#                  agent from the guest (see "agent-cleanup" below); without
#                  agent_cleanup=1 the copy stays, without what it had noted
#                  on the source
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
# label of the guest file survive. Status 0: the file has the new text; 1:
# there was nothing to change; 2: it could not be written, which is said,
# and it has its old text.
edit_inplace() { # file sed-args...
  local f=$1 t rc=1; shift; t=$(mktemp)
  if sed "$@" "$f" > "$t" && ! cmp -s "$t" "$f"; then put_text "$t" "$f"; rc=$?; fi
  rm -f "$t"; return $rc
}
# env_inplace FILE -e SCRIPT: the same for GRUB's environment block, where
# release 8 of Red Hat's family keeps the kernel's options: lines of text, then
# "#" up to a size that must stay as it is.
env_inplace() {
  local f=$1 t n rc=1; shift; t=$(mktemp)
  if sed -e '$s/^##*$//' "$@" "$f" > "$t"; then
    n=$(( $(stat -c %s "$f") - $(stat -c %s "$t") ))
    if [ "$n" -lt 0 ]; then rc=2; warn "${f#"$R"} is full: the kernel's options in it still name a disk of the old machine. If the new VM does not find its root disk, give the new name (root=UUID=...) at the boot menu"
    else head -c "$n" /dev/zero | tr '\0' '#' >> "$t"; cmp -s "$t" "$f" || { put_text "$t" "$f"; rc=$?; }; fi
  fi
  rm -f "$t"; return $rc
}
# free_bytes PATH: what can still be written on its file system from here.
# ext4 keeps a twentieth for root, which df does not count as free, and a
# little that nobody gets.
free_bytes() {
  stat -f -c '%T %a %f %b %S' "$1" 2>/dev/null | awk '{ n = $2; if ($1 ~ /^ext/) { r = int($4 / 50); n = $3 - (r > 4096 ? 4096 : r) } printf "%.0f\n", (n > 0 ? n * $5 : 0) }'
}
# put_text NEW FILE: the text of NEW into FILE, whole or not at all. A write
# starts by emptying the file, and on a file system that is full nothing
# could be put into it again: so the room is looked at first, and the old
# text goes back when the new one does not arrive.
put_text() {
  local was free; was=$(mktemp)
  free=$(free_bytes "$2")
  if cat "$2" > "$was" && [ "${free:-0}" -gt $(( $(stat -c %s "$1") + 65536 )) ]; then
    if cat "$1" > "$2" && cmp -s "$1" "$2"; then rm -f "$was"; return 0; fi
    cmp -s "$was" "$2" || cat "$was" > "$2"
  fi 2>/dev/null
  if cmp -s "$was" "$2"; then warn "${2#"$R"} could not be changed (${free:-0} bytes free on its file system): it is as it was"
  else warn "${2#"$R"} could not be changed and its old text could not be put back: copy this file from the source to the new VM before its first start"; fi
  rm -f "$was"; return 2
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
# BEGIN sectors -----------------------------------------------------------------
# A partition table counts in sectors. Made on a disk with sectors of 4096
# bytes, its numbers are eight times too small for a disk with sectors of
# 512, which the new VM has, and a GPT is looked for in another place: the
# disk looks empty, though every byte of its partitions is there. The same
# table is written in sectors of 512 (34 KB at most), worked out and checked
# in an empty file of the disk's size first. The partitions themselves are
# not touched: what Linux makes on such a disk (ext4, XFS, Btrfs, FAT, swap,
# LVM, RAID members, LUKS) is found on one with smaller sectors. NTFS is
# not, so a disk with Windows' partitions stays as it is and is named.
peek() { dd if="$1" bs=1 skip="$2" count="$3" status=none 2>/dev/null | tr -d '\0'; } # DEVICE BYTE COUNT
# table_4096 DEVICE NUMBER: gpt or dos when its table counts in 4096 bytes
# and the disk does not. A GPT shows it by its place. An MBR has the same
# place on both: the source must have had such sectors, and something must
# begin where its numbers say then, and nothing where they say now. On a
# disk that is one file system, what looks like a table is a left-over.
table_4096() {
  local s old=0 new=0
  [ "$(blockdev --getss "$1" 2>/dev/null)" = 512 ] && [ "$(peek "$1" 512 8)" != "EFI PART" ] &&
    [ -z "$(blkid -p -s TYPE -o value "$1" 2>/dev/null)" ] || return 1
  [ "$(peek "$1" 4096 8)" != "EFI PART" ] || { echo gpt; return 0; }
  [ "$(jq -r ".machine.disks[$2].sector_size // 0" "$JOB")" = 4096 ] || return 1
  for s in $(sfdisk -d "$1" 2>/dev/null | sed -n 's/^[^ ]* : start= *\([0-9]*\),.*/\1/p'); do
    [ -z "$(blkid -p -O $((s * 4096)) -s TYPE -o value "$1" 2>/dev/null)" ] || old=1
    [ -z "$(blkid -p -O $((s * 512)) -s TYPE -o value "$1" 2>/dev/null)" ] || new=1
  done
  [ "$old$new" = 10 ] && echo dos
}
sectors_512() { # DEVICE gpt|dos
  local dev=$1 d f was want s n=1 size why="its table could not be read"
  size=$(blockdev --getsize64 "$dev"); d=$(mktemp -d); f=$d/disk
  if truncate -s "$size" "$f" && dd if="$dev" of="$f" bs=4096 count=64 conv=notrunc status=none 2>/dev/null &&
     was=$(sfdisk --sector-size 4096 -d "$f" 2>/dev/null) && [ -n "$was" ]; then
    for s in $(printf '%s\n' "$was" | sed -n 's/^[^ ]* : start= *\([0-9]*\),.*/\1/p'); do
      case "$(peek "$dev" $((s * 4096 + 3)) 8)" in NTFS*|-FVE-FS-|ReFS*)
        rm -rf "$d"
        warn "$dev was made with sectors of 4096 bytes and holds partitions of Windows, which cannot be used on the new VM's disk with sectors of 512: the disk looks empty there. It is copied whole and was not changed. Do not format it; copy its files from the source over the network"
        return 1 ;;
      esac
    done
    want=$(printf '%s\n' "$was" | perl -0777 -pe '
      s/^(device|first-lba|last-lba|sector-size):.*\n//mg; my $n = /^table-length: *(\d+)/m ? $1 : 128;
      s/^(label: gpt\n)/$1 . "first-lba: " . (2 + int(($n + 3) \/ 4)) . "\n"/me;
      s/^(\S+ : start= *)(\d+)(, size= *)(\d+)/$1 . $2 * 8 . $3 . $4 * 8/mge')
    [ "$2" = dos ] || n=$(printf '%s\n' "$want" | sed -n 's/^first-lba: //p')
    why="it does not fit into a table for sectors of 512"
    # Logical partitions of an MBR are described all over the disk.
    if [ "$2" = dos ] && printf '%s\n' "$want" | grep -qE 'type=(5|f|85)(,|$)'; then why="it has an extended partition"
    # The program that starts an old BIOS machine shares the first sector.
    elif printf '%s\n' "$want" | sfdisk --no-reread --no-tell-kernel --wipe never --wipe-partitions never "$f" >/dev/null 2>&1 &&
       dd if="$dev" of="$f" bs=440 count=1 conv=notrunc status=none 2>/dev/null && same_table "$f" "$want"; then
      why="it could not be written"
      if { [ "$2" = dos ] || dd if="$f" of="$dev" bs=512 skip=$((size / 512 - n + 1)) seek=$((size / 512 - n + 1)) count=$((n - 1)) conv=notrunc,fsync status=none 2>/dev/null; } &&
         dd if="$f" of="$dev" bs=512 count="$n" conv=notrunc,fsync status=none 2>/dev/null && same_table "$dev" "$want"; then
        rm -rf "$d"
        log "$dev: its partition table was made for sectors of 4096 bytes and is now one for this disk's 512; the partitions are where they were"
        fact partitions sectors "$dev: table written for sectors of 512 bytes instead of 4096"
        return 0
      fi
    fi
  fi
  rm -rf "$d"
  warn "$dev was made with sectors of 4096 bytes, and the new VM's disk has 512: its partitions are copied whole, but the new VM does not see them ($why). Do not format it; copy its files from the source over the network"
  return 1
}
# same_table DEVICE WANT: it reads as WANT says (sfdisk's own text).
same_table() {
  local t='/^label/p; s/^[^ ]*[^0-9 ]\([0-9]* : start=\)/\1/; /^[0-9]* : start=/{s/  *//g; p}'
  [ "$(sfdisk -d "$1" 2>/dev/null | sed -n "$t")" = "$(printf '%s\n' "$2" | sed -n "$t")" ]
}
# END sectors -------------------------------------------------------------------
# BEGIN oldboot -----------------------------------------------------------------
# The boot sector of a Windows of before Vista (XP, Server 2003) reads its disk
# by cylinder, head and sector, worked out with the numbers the BIOS of its old
# machine had for that disk (a Smart Array controller: 32 sectors per track, some
# laptops: 240 heads). With other numbers in the new VM's BIOS it reads the
# wrong sectors, and the VM stops before Windows begins. `hcimig bootsector`
# knows what the BIOS of a QEMU virtual machine says (SeaBIOS; internal/bootgeo)
# and writes it in their place, only on a disk that starts such a Windows and
# only when the numbers do not fit. The BIOS of a physical machine says what it
# likes, so nothing is done there.
old_boot() { # DEVICE
  local out
  [ "$(opt adapt 1)" = 1 ] && [ "$(opt fix_windows 1)" = 1 ] && grep -qw hypervisor "${CPUINFO:-/proc/cpuinfo}" || return 0
  if ! out=$("${HCIMIG_BIN:-/usr/bin/hcimig}" bootsector "$1" 2>&1); then
    warn "$1: whether an old Windows (before Vista) on it finds its loader in the new VM could not be looked at (${out:-no answer}). If the new VM stops with \"A disk read error occurred\" or \"NTLDR is missing\", make the final copy again"
    return 0
  fi
  case "$out" in
    none*) return 0 ;;
    set*) log "$1: the boot sector of this Windows read its disk with the numbers of its old machine's BIOS; it has the new VM's now: ${out#set }" ;;
  esac
  fact partitions boot_sector "$1: $out"
}
# END oldboot -------------------------------------------------------------------
mark partitions start
udevadm settle -t 20 2>/dev/null
for i in $(seq 0 $((NDISK-1))); do
  dev=$(jq -r ".targets[$i].device" "$JOB")
  ssize=$(jq -r ".machine.disks[$i].size" "$JOB"); tsize=$(jq -r ".targets[$i].size" "$JOB")
  table=$(jq -r ".machine.disks[$i].table // \"\"" "$JOB")
  fact partitions "disk$i" "$dev: table ${table:-none}, source $ssize bytes, destination $tsize bytes"
  if t=$(table_4096 "$dev" "$i"); then sectors_512 "$dev" "$t"
  elif [ "$table" = gpt ] && [ "$tsize" -gt "$ssize" ]; then
    # The destination disk is larger: move the backup GPT to the real end.
    sgdisk -e "$dev" >/dev/null 2>&1 && log "$dev: moved backup GPT header to the end of the disk" && fact partitions gpt_backup_moved "$dev"
  fi
  old_boot "$dev"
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
#   - the partition tables are re-read, a GPT's backup header is moved to
#     the end of a larger disk, and a table made for other sectors is
#     written for this disk's (above): that belongs to the disk;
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
# cciss/c0d0p1 -> /dev/sda1, nvme0n1p3 -> /dev/sda3. A disk with several paths is
# mapper/mpatha; the source's names for its partitions come with dev_aliases.
# Only when an agent in the running system read the disks: a machine started
# from the hcimig image was read under the names of the image's own kernel,
# which can be others than the installed system's, and can stand for another
# disk of it (guess_names finds those out).
declare -A DEVMAP
OWN_NAMES=$(jq -r 'if .machine.boot_image == true or ((.machine.platform // "linux") != "linux") then 0 else 1 end' "$JOB")
IMAGE_DISKS=$(jq -r 'if .machine.boot_image == true then .machine.disks[]?.name else empty end' "$JOB")   # those names of the image's own kernel
for i in $(seq 0 $((NDISK-1))); do
  [ "$OWN_NAMES" = 1 ] || break
  sname=$(jq -r ".machine.disks[$i].name" "$JOB"); tdev=$(jq -r ".targets[$i].device" "$JOB")
  case "$sname" in sd*|hd*|vd*|xvd*|nvme*|cciss/*|ida/*|mmcblk*|mapper/*) ;; *) continue ;; esac
  [ -z "$(fstype_of "$tdev")" ] || DEVMAP["/dev/$sname"]=$tdev   # a file system on the whole disk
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
      put_text "$t" "$f" || { rm -f "$t"; continue; }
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
#    fits; otherwise it is left alone and reported. Where the agent did record
#    them, a name that it does not know is on no disk of this copy.
ALIASES_KNOWN=$(jq -r --arg own "$OWN_NAMES" '((.machine.dev_aliases // {}) | length) as $n | if $own == "1" and $n > 0 and $n < 4096 then 1 else 0 end' "$JOB" 2>/dev/null)
TDISKS=$(for i in $(seq 0 $((NDISK-1))); do jq -r ".targets[$i].device" "$JOB"; done)
SDISKS=$(jq -r '.machine.disks[]?.name' "$JOB")   # the same disks as the source calls them, one on a line
has_part() { [ -b "$(part_of "$1" "$2")" ]; }
declare -A ALIASDISK ALIASBAD
# alias_kind NAME: a disk can have a name of each kind (scsi-3..., ata-..., wwn-...,
# one by its place); two names of one kind are two disks.
alias_kind() { sed -E 's#.*/by-path/.*#path#; s#.*/by-id/(scsi-.|[^-]*).*#\1#' <<< "$1"; }
guess_aliases() { # files that may contain such names [device opened as /: the files are fstab and crypttab]
  local files=$1 root=${2:-} ref base n d ok cands f p used="" twin
  local -A fits typ mp want
  [ "$ALIASES_KNOWN" = 0 ] || return 0
  local refs; refs=$(for f in $files; do [ -f "$f" ] && grep -oh '/dev/disk/by-\(id\|path\)/[^][:space:]"'"'"',;)(]*-part[0-9]\+' "$f"; done 2>/dev/null | sort -u)
  [ -n "$refs" ] || return 0
  # What fstab names by its UUID or label is not what another line means.
  [ -z "$root" ] || used=$(awk '$1 ~ /^((UUID|LABEL|PARTUUID|PARTLABEL)=|\/dev\/disk\/by-)/ && $2 != "/" { print $1 }' "$R/etc/fstab" 2>/dev/null | while read -r ref; do resolve_spec "$ref"; done | tr '\n' ' ')
  for base in $(printf '%s\n' "$refs" | sed 's/-part[0-9]*$//' | sort -u); do
    [ -z "${ALIASDISK[$base]:-}${ALIASBAD[$base]:-}" ] || continue
    # Every partition this name is used with must exist on the disk, and carry
    # the filesystem fstab says it has; the one for / is the one opened here.
    mp=(); want=()
    for ref in $(printf '%s\n' "$refs" | grep -F -- "$base-part"); do
      n=${ref##*-part}; read -r "mp[$n]" "want[$n]" < <(awk -v s="$ref" '$1 == s && (!n++ || $2 == "/") { m = $2 " " $3 } END { print m }' "$R/etc/fstab" 2>/dev/null)
    done
    for d in $TDISKS; do
      ok=1
      for n in "${!mp[@]}"; do
        has_part "$d" "$n" || { ok=0; break; }
        p=$(part_of "$d" "$n")
        case "$root|${mp[$n]}|${want[$n]}" in
          "|"*|*"||"*) ;;
          *"|/|"*) [ "$p" = "$root" ] || { ok=0; break; } ;;
          *"|btrfs") ;;   # one file system can have many folders
          *) case " $root $used" in *" $p "*) ok=0; break ;; esac ;;
        esac
        [ -n "${typ[$p]+x}" ] || typ[$p]=$(fstype_of "$p")
        type_fits "${want[$n]}" "${typ[$p]}" || { ok=0; break; }
      done
      [ "$ok" = 1 ] && fits[$base]="${fits[$base]:-} $d"
    done
  done
  for ref in $refs; do
    [ -n "${DEVMAP[$ref]:-}" ] && continue
    base=${ref%-part*}
    if [ -z "${ALIASDISK[$base]:-}" ]; then
      [ -z "${ALIASBAD[$base]:-}" ] || continue
      cands=${fits[$base]:-}; twin=""
      # Two names and one disk for both: the disk of one was left out of the copy,
      # and its folder would get the data of the other.
      if [ -n "$root" ]; then for n in "${!fits[@]}"; do [ "$n" = "$base" ] || [ "${fits[$n]}" != "$cands" ] || [ "$(alias_kind "$n")" != "$(alias_kind "$base")" ] || twin=$n; done; fi
      set -- $cands
      if [ $# -eq 1 ] && [ -z "$twin" ]; then
        ALIASDISK[$base]=$1
        log "$base is the disk $1 here (the only disk whose partitions fit)"
        fact fstab alias_disk "$base -> $1"
      else
        ALIASBAD[$base]="fit:$cands"
        warn "cannot tell which disk $base was (disks that fit:${cands:- none}${twin:+; $twin fits the same}): references to it are left unchanged: write UUID= in their place, in /etc/fstab and the boot loader"
        continue
      fi
    fi
    n=${ref##*-part}
    has_part "${ALIASDISK[$base]}" "$n" && DEVMAP["$ref"]=$(part_of "${ALIASDISK[$base]}" "$n")
  done
}

# BEGIN guessnames ----------------------------------------------------------------
# Plain names of disks (/dev/sdb1, /dev/hda2, /dev/cciss/c0d0p1) in a system
# that was read from outside: by its platform, or by the hcimig image on the
# powered-off machine. Nobody recorded which disk each name meant, so it is
# worked out, disk by disk, from what is certain to what is likely:
#   1. the line for / is the file system that is opened as / here;
#   2. the system's own table of names and UUIDs (blkid.tab, on systems from
#      before /run), when that UUID is on the partition with that number;
#      after 1 and 2 a line that does not fit (its partition is gone, or holds
#      something else) says nothing against the disk: it did not on the source;
#   3. the only disk left whose partitions carry what the lines say, as long
#      as every name can have a disk of its own: of two names for one disk, one
#      was left out of the copy, and its folder would get the data of the other;
#   4. of several, the one whose ext file system was last mounted at the
#      folder the line names;
#   5. the place the name says, when nothing found before speaks against it:
#      the disk the boot image had under the same name on the source, else by
#      the order of the disks. Where several disks fit it is said as a
#      warning, because a person can know better.
# What is still open is left as it is, and the first start waits for a
# person (NAMES_OPEN).
declare -A NAMEDISK
GUESSED=""; NAMES_OPEN=""; NAME_REFS=""; NAME_USED=""; NAME_ROOT=""; NAME_IMAGE=""; NAME_ORDER=""   # NAME_ORDER: disks known by step 5 only
name_disk() { case "$1" in /dev/[shvx]*) printf '%s' "$1" | sed -E 's/[0-9]+$//' ;; *) printf '%s' "$1" | sed -E 's/p[0-9]+$//' ;; esac; }
name_part() { local b; b=$(name_disk "$1"); b=${1#"$b"}; echo "${b#p}"; }
name_order() { # DISK NAME: the how-manieth disk it says it is, from 0
  case "$1" in
    /dev/*d[a-z]) printf '%d\n' $(( $(printf '%d' "'${1: -1}") - 97 )) ;;
    /dev/cciss/c0d*|/dev/ida/c0d*|/dev/rd/c0d*) echo "${1##*d}" ;;
    /dev/nvme*n1) echo "$1" | tr -cd '0-9\n' | sed 's/1$//' ;;
    /dev/mmcblk*) echo "${1#/dev/mmcblk}" ;;
  esac
}
# name_place DISK NAME: the disk here at the place it says. The boot image's
# names (NAME_IMAGE) leave a gap where a disk was left out of the copy. The
# order is that of the source: the copy puts the disk that the machine starts
# from first, and its number there says which it was ("Hard disk 2").
name_place() {
  local i all=$TDISKS
  if [ -n "$NAME_IMAGE" ]; then i=$(printf '%s\n' $NAME_IMAGE | grep -nxF -- "${1#/dev/}" | head -n 1 | cut -d: -f1)
  else
    i=$(name_order "$1"); i=${i:+$((i + 1))}
    [ "$(sed -E 's/([0-9]+|[a-z])$//' <<< "$SDISKS" | sort -u | wc -l)" != 1 ] || all=$(paste -d' ' <(tr ' ' _ <<< "$SDISKS") <(printf '%s\n' $TDISKS) | sort -V | cut -d' ' -f2)
  fi
  [ -z "$i" ] || printf '%s\n' $all | sed -n "${i}p"
}
here() { if [ -z "$2" ]; then echo "$1"; else part_of "$1" "$2"; fi; } # DISK NUMBER
# name_refs FILES: the plain names in them: NAME|FOLDER|TYPE|must (the start
# waits for it). In the boot loader's files only partitions are looked for. In
# crypttab the folder is the volume's name and the type "crypt", or "new": a
# swap area or /tmp that is made anew, with a new key, at every start. A swap
# area in fstab has "swap" for "must": SysV init and systemd start without it
# (sysinit.target only wants swap.target); Upstart's mountall asks for it. And
# "late" is a folder that start scripts go on without (rc.sysinit of Red Hat 5
# and 6: a failed check stops the start, a failed mount does not): one that is
# not checked first (the line's last number is 0) and that the system itself
# does not need.
name_refs() {
  local f ask= sysv=
  [ -e "$R/sbin/mountall" ] && [ ! -L "$R/sbin/init" ] && ask=1   # a link: systemd took over
  [ -z "$ask" ] && [ -f "$R/sbin/init" ] && [ ! -L "$R/sbin/init" ] && sysv=1
  local re='/dev/((s|h|v|xv)d[a-z]+[0-9]*|(cciss|ida|rd)/c[0-9]+d[0-9]+(p[0-9]+)?|(nvme[0-9]+n[0-9]+|mmcblk[0-9]+)(p[0-9]+)?)'
  for f in $1; do
    [ -f "$f" ] || continue
    case "${f##*/}" in
      fstab) awk -v re="^$re\$" -v ask="$ask" -v sysv="$sysv" '$1 ~ re && $3 !~ /^(iso9660|udf|iso9660,udf|udf,iso9660)$/ && $2 !~ /(cdrom|cdrw|dvd|floppy)/ { print $1 "|" $2 "|" $3 "|" ($4 ~ /(^|,)(noauto|nofail)(,|$)/ ? "" : ($3 == "swap" && !ask ? "swap" : (sysv && $6 + 0 == 0 && $2 !~ /^\/(boot|usr|var)?$/ ? "late" : "must"))) }' "$f" ;;
      crypttab) awk -v re="^$re\$" '$2 ~ re { new = ($3 ~ /random$/ || $4 ~ /(^|,)(swap|tmp)/); print $2 "|" $1 "|" (new ? "new" : "crypt") "|" ($4 ~ /(^|,)(noauto|nofail|swap)(,|$)/ ? "" : "must") }' "$f" ;;
      *) grep -oE "$re" "$f" | grep -E '(d[a-z]+|p)[0-9]+$' | sed 's/$/|||/' ;;
    esac
  done | awk '!s[$0]++'
}
line_fits() { # PARTITION HERE, FOLDER, TYPE: a line can mean it, and no other line does
  local got=$1
  [ -b "$got" ] || return 1
  # The boot loader (no folder) names the same partitions as fstab.
  [ -z "$2" ] || case " $NAME_USED " in *" $got "*) return 1 ;; esac
  case "$2" in /?*|swap|none) [ "$got" != "$NAME_ROOT" ] || return 1 ;; esac
  [ "$3" != new ] || return 0   # it carries no mark, and says nothing of its disk
  [ -n "${fs[$1]+x}" ] || fs[$1]=$(fstype_of "$1")
  got=${fs[$1]}; [ -n "$got" ] || [ "$3" = crypt ] || return 1
  type_fits "$3" "$got"
}
type_fits() { # TYPE IN THE LINE, TYPE OF THE PARTITION
  case "$1|$2" in "|"*|"auto|"*|"none|"*|ext[234]"|"ext[234]|"crypt|"|"crypt|crypto_LUKS"|"swap|swsuspend"|*ntfs*"|ntfs"|"msdos|vfat") ;; *) [ "$1" = "$2" ] ;; esac
}
# name_fits DISK_NAME DISK_HERE [FOLDER]: every line with this name fits this
# disk; with a folder, the line for that one does. The disk with /boot is
# always here, so what is left in fstab of an old partition must not keep
# /boot closed.
name_fits() {
  local ref mp want must
  while IFS='|' read -r ref mp want must; do
    [ "${dsk[$ref]}" = "$1" ] && { [ -z "${3:-}" ] || [ "$mp" = "$3" ]; } || continue
    line_fits "$(here "$2" "${num[$ref]}")" "$mp" "$want" || return 1
  done <<< "$NAME_REFS"
}
name_is() { # DISK NAME, DISK HERE, WHY
  NAMEDISK[$1]=$2
  log "$1 of this system is the disk $2 here ($3)"
  fact fstab alias_disk "$1 -> $2 ($3)"
}
own_disk() { # DISK NAME: one that it fits for itself alone; a name that has it moves to another
  local d
  for d in ${fit[$1]:-}; do
    case " $seen " in *" $d "*) continue ;; esac; seen="$seen $d"
    [ -z "${own[$d]:-}" ] || own_disk "${own[$d]}" && { own[$d]=$1; return 0; }
  done
  return 1
}
guess_names() { # FILES [DEVICE OPENED AS /]
  local root=${2:-} ref mp want must b d n u t bases open cands left free i fits f seen short sys
  local -A dsk num fs last all fit own
  [ "$OWN_NAMES" = 1 ] && return 0
  NAME_REFS=$(name_refs "$1"); [ -n "$NAME_REFS" ] || return 0
  # A server can have thirty disks and as many lines: what a name consists of,
  # what a partition holds (fs, last) and which disk fits (all) is asked once.
  while IFS='|' read -r ref mp want must; do dsk[$ref]=$(name_disk "$ref"); num[$ref]=$(name_part "$ref"); done <<< "$NAME_REFS"
  # What fstab names by its UUID or label is not what a plain name means.
  NAME_ROOT=$root; NAME_USED=$(awk '$1 ~ /^((UUID|LABEL|PARTUUID|PARTLABEL)=|\/dev\/disk\/by-)/ && $2 != "/" { print $1 }' "$R/etc/fstab" 2>/dev/null | tr -d '"' | while read -r ref; do resolve_spec "$ref"; done | tr '\n' ' ')
  # A disk that only a "new" volume names is not guessed at all: whatever is
  # taken for such a volume is written over at the first start.
  bases=$(printf '%s\n' "$NAME_REFS" | grep -v '|new|' | cut -d'|' -f1 | while read -r ref; do echo "${dsk[$ref]}"; done | sort -u)
  # The boot image's names count where the system's are of the same kind (an
  # older kernel says hda or cciss/c0d0 for what the image calls sda), and the
  # first disk is among them: else the image's own USB stick can have that name.
  NAME_IMAGE=""
  for d in $IMAGE_DISKS; do [ "$(name_order "/dev/$d")" != 0 ] || NAME_IMAGE=$IMAGE_DISKS; done
  for b in $bases; do
    t=$(printf '%s' "${b#/dev/}" | sed -E 's/^(x?[a-z]d)[a-z]+$/\1/; s/[0-9/].*//')
    printf '%s\n' $IMAGE_DISKS | grep -q "^$t" || NAME_IMAGE=""
  done
  # 1 and 2
  while IFS='|' read -r ref mp want must; do
    b=${dsk[$ref]}; n=${num[$ref]}; [ -z "${NAMEDISK[$b]:-}" ] || continue
    if [ "$mp" = / ] || { [ -z "$mp" ] && grep -hsE "root=$ref([^0-9a-zA-Z]|\$)" $1 >/dev/null; }; then
      for d in $TDISKS; do [ "$(here "$d" "$n")" = "$root" ] && { name_is "$b" "$d" "its system partition is number $n there"; break; }; done
    fi
    [ -z "${NAMEDISK[$b]:-}" ] || continue
    u=$(cat "$R/etc/blkid/blkid.tab" "$R/etc/blkid.tab" 2>/dev/null | grep -F ">$ref<" | sed -n 's/.* UUID="\([^"]*\)".*/\1/p' | head -n 1)
    [ -n "$u" ] && t=$(blkid -U "$u" 2>/dev/null) || continue
    for d in $TDISKS; do [ "$(here "$d" "$n")" = "$t" ] && { name_is "$b" "$d" "by the UUID in the system's own table of names"; break; }; done
  done <<< "$NAME_REFS"
  # 3, 4 and 5, again as long as one of them finds something
  sys=$(printf '%s\n' "$NAME_REFS" | sed -n 's#|/boot|.*##p' | head -n 1); sys=${sys:+${dsk[$sys]}}
  for b in $bases; do
    [ -z "${NAMEDISK[$b]:-}" ] || continue
    for d in $TDISKS; do
      name_fits "$b" "$d" && all[$b]="${all[$b]:-} $d"
      [ "$b" = "$sys" ] && name_fits "$b" "$d" /boot && all[$b boot]="${all[$b boot]:-} $d"
    done
  done
  while :; do
    open=""; left=""
    for b in $bases; do [ -n "${NAMEDISK[$b]:-}" ] || open="$open $b"; done
    [ -n "$open" ] || break
    free=""; for d in $TDISKS; do case " ${NAMEDISK[*]:-} " in *" $d "*) ;; *) free="$free $d" ;; esac; done
    for b in $bases; do [ -z "${NAMEDISK[$b]:-}" ] || [ "$(name_place "$b")" = "${NAMEDISK[$b]}" ] || NAME_IMAGE=""; done
    fit=()
    for b in $open; do
      for i in "" " boot"; do
        for d in ${all[$b$i]:-}; do case "$free " in *" $d "*) fit[$b]="${fit[$b]:-} $d" ;; esac; done
        [ -z "${fit[$b]:-}" ] || break
      done
    done
    # The disks that more names fit than there are of them.
    own=(); short=""; for b in $open; do seen=""; [ -z "${fit[$b]:-}" ] || own_disk "$b" || short="$short$seen"; done
    for b in $open; do
      cands=${fit[$b]:-}; [ -n "$cands" ] || continue
      set -- "$1" "$root" $cands
      # (Where the boot image saw no disk of that name, this one can be another's.)
      [ $# = 3 ] && case "$short " in *" $3 "*) false ;; esac && { [ -z "$NAME_IMAGE" ] || [ "$b" = "$sys" ] || [ -n "$(name_place "$b")" ]; } &&
        { name_is "$b" "$3" "the only disk left whose partitions fit"; left=again; break; }
      fits=""
      while IFS='|' read -r ref mp want must; do
        [ "${dsk[$ref]}" = "$b" ] && case "$mp" in /?*) ;; *) false ;; esac || continue
        for d in $cands; do
          t=$(here "$d" "${num[$ref]}"); [ -n "${last[$t]+x}" ] || last[$t]=$(dumpe2fs -h "$t" 2>/dev/null | sed -n 's/^Last mounted on: *//p')
          [ "${last[$t]}" = "$mp" ] && fits="$fits $d"
        done
      done <<< "$NAME_REFS"
      fits=$(printf '%s\n' $fits | sort -u)
      [ -n "$fits" ] && [ "$(printf '%s\n' "$fits" | wc -l)" = 1 ] && { name_is "$b" "$fits" "its file system was last mounted at the folder this system's line names"; left=again; break; }
    done
    [ -z "$left" ] || continue
    fits=1; t=""
    for b in $bases; do
      d=$(name_place "$b")
      case "$t " in *" $d "*) fits=0; break ;; esac; t="$t ${d:--}"   # hda and sda are both the first
      if [ -z "$d" ]; then
        # No disk at that place: it is gone when it fits none here either and,
        # by the boot image's names, when the start does not wait for it. Else
        # another can be the one that is missing: only /boot is sure to be here.
        [ -z "${NAMEDISK[$b]:-}${fit[$b]:-}" ] && continue
        [ -n "$NAME_IMAGE" ] && ! printf '%s\n' "$NAME_REFS" | grep -qE "^$b(p?[0-9]+)?\|.*\|must\$" && continue
        [ "$(name_order "$sys")" = 0 ] || fits=0; open=" $sys"; continue
      fi
      if [ -n "${NAMEDISK[$b]:-}" ]; then [ "${NAMEDISK[$b]}" = "$d" ] || fits=0
      else case "${fit[$b]:-} " in *" $d "*) ;; *) fits=0 ;; esac; fi
    done
    [ "$fits" = 1 ] || break
    for b in $open; do
      d=$(name_place "$b"); [ -n "$d" ] && [ -z "${NAMEDISK[$b]:-}" ] || continue
      n="by the order of the disks"; [ -z "$NAME_IMAGE" ] || n="by the name the hcimig image had for it"
      name_is "$b" "$d" "$n"; NAME_ORDER="$NAME_ORDER $b "
      set -- "$1" "$root" ${fit[$b]}; [ $# -gt 3 ] || continue
      t=$(printf '%s\n' "$NAME_REFS" | grep -E "^$b(p?[0-9]+)?\|[^|]" | cut -d'|' -f1,2 | tr '|\n' ' ,' | sed 's/,$//; s/ ,/,/g; s/,/, /g')
      [ -z "$t" ] || warn "several disks fit $b of this system: it was taken for the disk $d $n. Check on the new VM that these folders hold what they should: $t"
    done
    break
  done
  while IFS='|' read -r ref mp want must; do
    b=${dsk[$ref]}; d=${NAMEDISK[$b]:-}; t=${d:+$(here "$d" "${num[$ref]}")}
    [ "$want" != new ] || case "$NAME_ORDER|$(fstype_of "$t")" in *" $b "*) t="" ;; *"|"|*"|swap") ;; *) t="" ;; esac
    [ -z "$t" ] || [ "$mp" = / ] || line_fits "$t" "$mp" "$want" || t=""
    if [ -n "$t" ]; then [ -n "${DEVMAP[$ref]:-}" ] || { DEVMAP["$ref"]=$t; GUESSED="$GUESSED $ref"; }; continue; fi
    [ "$want|$must" != "new|" ] || warn "crypttab names $ref for $mp, a swap area with a new key at every start, and which partition of this VM that is cannot be told: the line is as it was, and the new VM starts without it. Write the partition's name in /dev/disk/by-partuuid there"
    if [ "$must" = late ]; then   # it is asked about when it can be here
      for f in ${d:-$TDISKS}; do
        [ -n "$d" ] || case " ${NAMEDISK[*]:-} " in *" $f "*) continue ;; esac
        t=$(here "$f" "${num[$ref]}"); [ -b "$t" ] || continue
        line_fits "$t" "$mp" "$want" || [ -z "$(fstype_of "$t")" ] && must=must
      done
    fi
    if [ "$must" = late ] || { [ "$must" != must ] && [ -n "$d" ] && [ -n "$mp" ] && [ "$want" != new ]; }; then
      log "fstab or crypttab names $ref for $mp, and no partition here can be that one: the line is as it was, and this system starts without it"; continue
    fi
    [ "$must" != swap ] || warn "fstab names $ref as a swap area, and which partition of this VM that is cannot be told: the line is as it was, and the new VM starts without it (systemd first waits 90 seconds for it). On the new VM write the UUID of a swap area there, or take the line out"
    [ "$must" = must ] || continue
    case "$NAMES_OPEN" in *"$ref"*) continue ;; esac
    cands=""; for f in ${all[$b]:-}; do case " ${NAMEDISK[*]:-} " in *" $f "*) ;; *) cands="$cands $f" ;; esac; done
    NAMES_OPEN="$NAMES_OPEN${NAMES_OPEN:+, }$ref${mp:+ ($mp)}"
    t="Write $([ "$want" = new ] && echo "the partition's name in /dev/disk/by-partuuid" || echo "the UUID of the file system") there on the source"
    [ -n "$cands" ] || t="Was that disk left out of the copy? Then give the line the option nofail on the source, or take it out: the new VM would stop in its repair shell. If it was not: $t"
    warn "$([ "$want" = crypt ] && echo crypttab || echo fstab) names $ref${mp:+ for $mp}, and which disk of this VM that is cannot be told (disks that fit:${cands:- none}): the line is as it was. $t, then cut over again"
  done <<< "$NAME_REFS"
  return 0
}
# END guessnames ------------------------------------------------------------------

# Resolve an fstab spec to a device that exists here. A plain name counts
# only when it is known which disk it means: that this image has a disk of
# that name says nothing.
resolve_spec() {
  set -- "${1//[\"\']/}"   # mount and systemd take UUID="..." too, as blkid prints it
  case "$1" in
    UUID=*)      blkid -U "${1#UUID=}" 2>/dev/null ;;
    LABEL=*)     blkid -L "${1#LABEL=}" 2>/dev/null ;;
    PARTUUID=*)  blkid -t "PARTUUID=${1#PARTUUID=}" -o device 2>/dev/null | head -1 ;;
    PARTLABEL=*) blkid -t "PARTLABEL=${1#PARTLABEL=}" -o device 2>/dev/null | head -1 ;;
    /dev/*)
      if [ -n "${DEVMAP[$1]:-}" ]; then echo "${DEVMAP[$1]}"; return; fi
      case "$1" in /dev/[shv]d[a-z]*|/dev/xvd*|/dev/cciss/*|/dev/ida/*|/dev/rd/*|/dev/nvme*|/dev/mmcblk*) return ;; esac
      [ -b "$1" ] && echo "$1" ;;
  esac
}
for spec in "${!DEVMAP[@]}"; do fact scan devmap "$spec -> ${DEVMAP[$spec]}"; done
for dev in $(all_blockdevs); do
  t=$(fstype_of "$dev"); [ -n "$t" ] && fact scan filesystem "$dev: $t $(parttype_of "$dev")"
done
mark scan ok

# BEGIN winwrite -----------------------------------------------------------------
# What is written onto the volume of a copied Windows.
#
# Its registry files ("hives": SYSTEM, SOFTWARE), two things:
# 1. A running Windows writes a change of its registry into a log beside the
#    file first (SYSTEM.LOG1, SYSTEM.LOG2) and into the file up to an hour
#    later; at its start it takes the logs over. The copy of a running machine
#    is such a file. hivex, which edits it here, does not know the logs and
#    marks the file as complete: Windows then leaves them out for good. So
#    `hcimig hive settle` takes them over first, as Windows would.
# 2. hivex writes by emptying the file and filling it again. On a volume that
#    is full this leaves a cut registry, and a Windows that does not start. So
#    the change is made in a work copy, that is checked, and only what differs
#    is written into the file, in its place (`hcimig hive put`).
HCIMIG_BIN=${HCIMIG_BIN:-/usr/bin/hcimig}
HIVE_WHY=""    # why the last call failed
HIVE_STATE=""  # what hive_load found (clean, applied, lost), or damaged
WIN_DAMAGED="" # the registry file whose writing began and did not end (starts_result)

# room_on PATH: free kilobytes of its file system.
room_on() { df -Pk "$1" 2>/dev/null | awk 'NR==2{print $4}' | grep . || echo 0; }

room_words() { echo "$(( $(room_on "$1") / 1024 )) MB are free on the volume"; }

# win_room FOLDER FILE...: whether FILEs (or folders) fit into FOLDER with 32 MB
# to spare, for what is more important and written after them, and for Windows'
# own start. SPARE: another number of kilobytes, for what the new VM needs.
win_room() {
  local d=$1; shift
  [ "$(room_on "$d")" -gt $(( $(du -ckL "$@" 2>/dev/null | awk 'END{print $1+0}') + ${SPARE:-32768} )) ]
}

# win_put SRC DST: a file onto the volume; one that did not arrive whole (no
# room, an error of the disk) is taken away again, and an old DST stays.
win_put() {
  if cp -f "$1" "$2.hcimig-new" 2>/dev/null && cmp -s "$1" "$2.hcimig-new" && mv -f "$2.hcimig-new" "$2" 2>/dev/null; then return 0; fi
  rm -f "$2.hcimig-new"; return 1
}

# win_put_dir SRC DST: the files of a driver package into a folder of its own,
# all of them or none.
win_put_dir() {
  local f good=1
  mkdir -p "$2" 2>/dev/null && SPARE=8192 win_room "$2" "$1" || good=0
  for f in "$1"/*; do
    [ "$good" = 1 ] && [ -f "$f" ] || continue
    win_put "$f" "$2/${f##*/}" || good=0
  done
  [ "$good" = 1 ] && return 0
  rm -rf -- "$2"; rmdir -p --ignore-fail-on-non-empty "$(dirname "$2")" 2>/dev/null
  return 1
}

# hive_work HIVE: a name for a work copy, in memory or, when that is short,
# beside the file.
hive_work() {
  local d
  for d in /tmp "$(dirname "$1")"; do
    win_room "$d" "$1" && { echo "$d/hcimig-work.hiv"; return 0; }
  done
  return 1
}

# hive_load HIVE NAME WORK: HIVE as Windows would have it at its next start.
hive_load() {
  local out
  out=$("$HCIMIG_BIN" hive settle "$1" "$3" 2>&1) || { HIVE_WHY=${out:-it cannot be read}; return 1; }
  HIVE_STATE=${out%% *}
  case "$HIVE_STATE" in
    applied)
      log "registry $2: the copy was made while Windows ran; the last changes were only in the log beside the file and are taken over, as Windows does at its start ($out)"
      fact registry "log_$2" "$out" ;;
    lost) HIVE_WHY=${out#lost } ;;
  esac
}

# hive_put WORK HIVE NAME
hive_put() {
  local out rc
  out=$("$HCIMIG_BIN" hive put "$1" "$2" 2>&1); rc=$?
  [ "$rc" = 0 ] && return 0
  HIVE_WHY=$out
  [ "$rc" = 1 ] || { HIVE_STATE=damaged; WIN_DAMAGED=$3; warn "Windows: the registry file $3 on the new disk is damaged ($out): this Windows will not start. Make the final copy again"; }
  return 1
}

# hive_settle HIVE NAME: takes the log over at once, for all that reads HIVE
# from here on. A log that cannot be taken over is left to hive_merge: a file
# that is not changed here is still Windows' own business.
hive_settle() {
  local w
  w=$(hive_work "$1") || return 0
  hive_load "$1" "$2" "$w" && [ "$HIVE_STATE" = applied ] && hive_put "$w" "$1" "$2"
  rm -f "$w"; return 0
}

# hive_merge HIVE NAME REGFILE: the lines of REGFILE into HIVE. When it fails,
# HIVE is what it was and HIVE_WHY says why.
hive_merge() {
  local w out lost="" rc=1
  w=$(hive_work "$1") || { HIVE_WHY="no room for a work copy, neither in memory nor on the volume"; return 1; }
  if hive_load "$1" "$2" "$w"; then
    [ "$HIVE_STATE" = lost ] && lost=$HIVE_WHY
    if ! out=$(hivexregedit --merge --prefix "HKEY_LOCAL_MACHINE\\$2" "$w" "$3" 2>&1); then HIVE_WHY=$(printf '%s' "$out" | tail -1)
    elif ! out=$("$HCIMIG_BIN" hive check "$w" 2>&1); then HIVE_WHY=$out
    elif hive_put "$w" "$1" "$2"; then rc=0
    fi
  fi
  rm -f "$w"
  if [ "$rc" = 0 ] && [ -n "$lost" ]; then
    warn "Windows: the copy was made while Windows ran, and the last changes of its registry ($2, up to about an hour) were only in a log that cannot be taken over: $lost. The new VM has the settings of before them. To have them all, shut the source down and copy once more"
    fact registry "log_$2" "lost: $lost"
  fi
  return "$rc"
}
# win_hibernated ROOT: a Windows that was hibernated, or shut down with Fast
# Startup (the default of a PC), keeps its kernel in hiberfil.sys and wakes it
# up at the next start: on the new VM a kernel made on other hardware, which
# still holds the state of a disk that was written here. The first page of
# the file has the mark the boot manager looks for. It becomes zeros, as
# Windows leaves it after it has woken up, and Windows starts afresh.
# (ntfs-3g deletes such a file at the mount: remove_hiberfile.)
win_hibernated() {
  local f
  f=$(ci "$1" hiberfil.sys) && [ -f "$f" ] && [ ! -L "$f" ] || return 0
  case "$(head -c 4 "$f" 2>/dev/null | tr -d '\0')" in hibr|HIBR) ;; *) return 0 ;; esac
  dd if=/dev/zero of="$f" bs=4096 count=1 conv=notrunc 2>/dev/null; sync "$f" 2>/dev/null
  if [ -z "$(head -c 4096 "$f" 2>/dev/null | tr -d '\0')" ]; then
    log "Windows was hibernated, or shut down with Fast Startup, when it was copied. That state belongs to the old hardware and is given up: the new VM starts Windows afresh"
    fact mount hibernated "given up: Windows starts afresh"
  else
    warn "Windows was hibernated when it was copied, and that state could not be given up: the new VM would wake up a system made for the old hardware. If it stops or hangs at its first start, choose \"Delete restoration data\" on its console, or start the source, shut it down with \"shutdown /s /t 0\" and copy once more"
  fi
}
# END winwrite -------------------------------------------------------------------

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
  hive_settle "$sw" SOFTWARE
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
  if hive_merge "$sw" SOFTWARE "$reg"; then ac_report removed "task $name (its registration in the registry)"
  else ac_report refused "task $name (its registration)" "the registry could not be changed: $HIVE_WHY"; fi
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
# said. Nothing is said of a place that is not there. With a fourth word the
# agent stays: only spools go, and no user's folders are looked through (that
# is asked of every machine, and a terminal server has thousands of users).
ac_sweep() {
  local root=$1 os=$2 sd=$3 stays=${4:-} ci=0 c gp full s shown users u h base
  local -a cands=()
  local -A seen=()
  if [ "$os" = windows ]; then
    ci=1
    cands+=(/Windows/System32/config/systemprofile/AppData/Local/hcimig /Windows/Temp/hcimig)
    if [ -z "$stays" ] && users=$(ac_resolve "$root" /Users 1 2>/dev/null) && [ -d "$root$users" ] && [ ! -L "$root$users" ]; then
      while IFS= read -r u; do
        [ -n "$u" ] && [ ! -L "$u" ] || continue
        cands+=("$users/${u##*/}/AppData/Local/hcimig" "$users/${u##*/}/AppData/Local/Temp/hcimig")
      done <<< "$(find "$root$users" -mindepth 1 -maxdepth 1 -type d 2>/dev/null)"
    fi
  else
    cands+=(/tmp/hcimig /var/tmp/hcimig /root/.cache/hcimig /var/lib/hcimig)
    if [ -z "$stays" ] && [ -f "$root/etc/passwd" ] && [ ! -L "$root/etc/passwd" ]; then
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
    [ -z "$stays" ] || continue
    if [ -z "$(ls -A "$full" 2>/dev/null)" ]; then
      if rmdir -- "$full" 2>/dev/null; then ac_report removed "$shown"; else ac_report refused "$shown" "could not be deleted"; fi
    else
      ac_report skipped "$shown" "it holds other files than hcimig's log spools; left"
    fi
  done
  return 0
}
# ac_noted root linux|windows system-drive: what the agent had noted in its state
# folder of the machine it ran on. The final copy reads that folder before it
# ends, so the new VM has it as it was at that moment of the source:
#   stopped-services.json   the services stopped for that very copy: a copied
#       agent that is started takes the copy for broken off, starts them and
#       tells the manager, in the source's name, that the source serves again
#   kernel-logger-started   (Windows) that the NT Kernel Logger's session is
#       hcimig's own: it would end the one of another program
#   shadowset-try.txt, shadows.txt   (Windows) the shadow copies that were just
#       being made on the source, which count here as a try that never ended
ac_noted() {
  local root=$1 os=$2 sd=$3 ci=0 dir=/var/lib/hcimig f u
  local -a files=(stopped-services.json stopped-services.json.new)
  [ "$os" != windows ] || { ci=1; dir=/ProgramData/hcimig; files+=(kernel-logger-started shadowset-try.txt shadows.txt); }
  dir=$(ac_resolve "$root" "$dir" "$ci" 2>/dev/null) && [ -d "$root$dir" ] && [ ! -L "$root$dir" ] || return 0
  for f in "${files[@]}"; do
    [ -f "$root$dir/$f" ] && [ ! -L "$root$dir/$f" ] || continue
    if [ "$os" = windows ]; then u="$sd$(printf '%s' "$dir/$f" | tr / '\\')"; else u=$dir/$f; fi
    if rm -f -- "$root$dir/$f" 2>/dev/null && [ ! -e "$root$dir/$f" ]; then ac_report removed "$u"; else ac_report refused "$u" "could not be deleted"; fi
  done
}
# agent_cleanup guest-root linux|windows: once, on the system the agent ran on.
# An agent that the migration keeps stays in the copy too, but not what it had
# noted on the source, nor its log spool: the lines in it are the source's, and
# what this copy would add to it has the numbers of the source's next ones.
agent_cleanup() {
  local root=$1 os=$2 sd kind p
  if [ "$(opt agent_cleanup 0)" != 1 ]; then
    local CUR=agent-cleanup
    ac_noted "$root" "$os" C:
    ac_sweep "$root" "$os" C: stays
    return 0
  fi
  [ "$(opt agent_os "")" = "$os" ] && [ "$AGENT_CLEANUP_DONE" != 1 ] || return 0
  AGENT_CLEANUP_DONE=1
  mark agent-cleanup start
  sd=$(opt agent_system_drive C: | tr a-z A-Z)
  while IFS=$'\t' read -r kind p; do
    [ -n "$kind" ] && [ -n "$p" ] || continue
    ac_one "$root" "$os" "$sd" "$kind" "$p"
  done <<< "$(opt agent_paths "")"
  ac_noted "$root" "$os" "$sd"
  ac_sweep "$root" "$os" "$sd"
  sync
  log "RESULT agent-cleanup removed=$AC_REMOVED not-found=$AC_MISSING refused=$AC_REFUSED skipped=$AC_SKIPPED"
  mark agent-cleanup ok "copy of the hcimig agent: $AC_REMOVED removed, $AC_MISSING not found, $AC_REFUSED refused, $AC_SKIPPED skipped"
  return 0
}
# END agent-cleanup ----------------------------------------------------------

# --------------------------------------------------------------------------
# Linux

# BEGIN roroot -------------------------------------------------------------------
# A system can keep its root read-only by itself: on SLE Micro, openSUSE
# MicroOS and Leap Micro it is a Btrfs snapshot with that property. It mounts
# for writing without a word, and then takes no change. The property is taken
# off for the adaptation and set again at its end, as SUSE's own updater does.
# On some of them /etc is an overlay whose upper layer is in /var: a file
# there hides the one in the snapshot, so the changes are made through it.
ROOT_WAS_RO=""; ETC_OVER=""
root_open() { # DEVICE: fails when the root takes no change
  local why
  if [ "$(btrfs property get -ts "$R" ro 2>/dev/null)" = "ro=true" ] && btrfs property set -ts "$R" ro false 2>/dev/null; then
    ROOT_WAS_RO=1; trap root_close EXIT
    log "the root of this system is a read-only snapshot: it is writable while it is adapted, and read-only again afterwards"
    fact mount root_readonly "yes: opened for the adaptation"
  fi
  if why=$( { : > "$R/etc/.hcimig-write"; } 2>&1 ); then rm -f "$R/etc/.hcimig-write"; return 0; fi
  why=${why##*: }
  # No room for one more file is no reason to leave a system as it is: what is
  # there can still be changed, and each step says what it could not write.
  [ "$why" != "No space left on device" ] || return 0
  warn "the root file system $1 takes no change (${why:-no reason given}): nothing in this system was adapted"
  starts_is unknown "its root file system $1 takes no change (${why:-no reason given}), so nothing in it was adapted"
  return 1
}
etc_overlay() { # when /var is mounted
  local o k v l="" u="" w=""
  o=$(awk '$2 == "/etc" && $3 == "overlay" { print $4; exit }' "$R/etc/fstab" 2>/dev/null); [ -n "$o" ] || return 0
  while IFS='=' read -r k v; do
    case "$k" in lowerdir|upperdir|workdir) ;; *) continue ;; esac
    v=$(printf '%s\n' "$v" | tr ':' '\n' | sed "s#^/sysroot/#/#; s#^#$R#" | tr '\n' ':'); v=${v%:}
    case "$k" in lowerdir) l=$v ;; upperdir) u=$v ;; workdir) w=$v ;; esac
  done < <(printf '%s\n' "$o" | tr ',' '\n')
  if [ -d "$u" ] && mkdir -p "$w" && mount -t overlay overlay -o "lowerdir=$l,upperdir=$u,workdir=$w" "$R/etc" 2>/dev/null; then
    ETC_OVER=1; fact mount etc_overlay "changes go to ${u#"$R"}"
  else warn "the upper layer of /etc (${u#"$R"}) could not be opened: a file in it hides what is changed in the snapshot"; fi
}
root_close() {
  if [ -n "$ETC_OVER" ]; then
    # What mounts /etc at the start reads the fstab below it.
    umount "$R/etc" 2>/dev/null || umount -l "$R/etc" 2>/dev/null; ETC_OVER=""
    [ "$ADAPT" != 1 ] || [ "$(opt fix_names 1)" != 1 ] || fix_device_names fstab "$R/etc/fstab"
  fi
  [ -n "$ROOT_WAS_RO" ] || return 0
  btrfs property set -ts "$R" ro true 2>/dev/null || warn "the root of this system could not be made read-only again: on the new VM run: btrfs property set -ts / ro true"
  ROOT_WAS_RO=""; trap - EXIT
}
# END roroot ---------------------------------------------------------------------

umount_root() {
  mark unmount start
  root_close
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
    warn "every kernel of this system (${xen# }) runs only on a Xen host: the new VM will not start. Install the distribution's ordinary kernel on the source (SUSE: kernel-default; Red Hat: kernel), then cut over again"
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
    if grep -qE '^[[:space:]]*default[[:space:]=]' "$f"; then edit_inplace "$f" -E "s/^([[:space:]]*default[[:space:]=]+)([0-9]+|saved).*/\\1$new/"
    else edit_inplace "$f" "1i default $new"; fi || {
      warn "${f#$R}: the entry this system starts by default needs a Xen host, and the menu could not be changed: choose the entry with number $new (the first is 0) at the new VM's console at its first start"; continue; }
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
# which entry starts cannot be told: every kernel is printed. A kernel without
# a ramdisk that no entry of the boot menu names is not one of them: an update
# that found /boot full leaves it behind, and the system goes on with the
# kernel before it.
boot_kernels() {
  local all k def="" saved="" e f out="" menu
  all=$(guest_kernels)
  [ -n "$all" ] || return 0
  menu=$(printf '%s\n' "${BOOT_ENTRIES:-}" | awk -F'|' '$4 == "menu" { print $1 }')
  [ -z "$menu" ] || all=$(for k in $all; do { printf '%s\n' "$menu" | grep -qxF -- "$k" || ramdisk_of "$k" >/dev/null; } && echo "$k"; done)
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
# when it is safe). Returns 1, moving nothing, when that cannot be told or
# there is no room for them.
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
  # From a /boot of its own they are copied: not when that fills the root.
  # shellcheck disable=SC2086
  [ "$(stat -c %d "$R/boot")" = "$(stat -c %d "$R$dst")" ] || ( cd "$R/boot" && win_room "$R$dst" $files ) || { rmdir "$R$dst" 2>/dev/null; return 1; }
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
# ramdisk_list IMG: the names of the files in a ramdisk of the guest. They are
# read from here: the guest's own tool takes five times as long (Rocky Linux 9:
# 3 s and more), each ramdisk is looked at several times in the cutover, and
# some systems have no such tool (Red Hat / CentOS 4 and 5, Alpine). It is
# asked where the list lacks the program that a start begins with: a ramdisk
# packed in a way that is not known here. What it says needs that program too:
# the tool of Ubuntu 14.04 and Debian 7 prints the file's name, and nothing more
# of a ramdisk that has processor microcode in front. A ramdisk inside a unified
# kernel image (one .efi file with the kernel) is always read from here.
ramdisk_list() {
  local img=$1 list="" t start='(^|[ /])(init|linuxrc)( |$)'
  case "$img" in
    *.efi)
      t=$(mktemp) && pe_section "$R$img" .initrd > "$t" && list=$(archive_list "$t"); rm -f "$t" ;;
    *)
      [ ! -f "$R$img" ] || list=$(archive_list "$R$img") || list=""
      if ! printf '%s\n' "$list" | grep -qE "$start"; then
        t=$(chroot "$R" sh -c "lsinitramfs '$img' 2>/dev/null || lsinitrd '$img' 2>/dev/null || lsinitcpio '$img' 2>/dev/null" 2>/dev/null)
        { [ -z "$list" ] || printf '%s\n' "$t" | grep -qE "$start"; } && list=$t
      fi ;;
  esac
  [ -n "$list" ] && printf '%s\n' "$list"
}
# archive_list FILE: a ramdisk is one or more cpio archives, one behind the
# other; those at its beginning are not compressed (processor microcode, on
# newer Ubuntu the modules too), the last one mostly is.
archive_list() {
  local o
  o=$(archive_main "$1" 3>&1 >/dev/null) || return 1   # the names are printed below
  archive_main "$1" 3>/dev/null
  [ -z "$o" ] || unpack_from "$1" "$o" | cpio -it 2>/dev/null
}
# archive_main FILE: prints the names in the uncompressed archives, and on
# descriptor 3 where the compressed one begins (nothing: there is none).
archive_main() {
  perl -e '
    open my $f, "<", $ARGV[0] or exit 1; binmode $f; open my $w, ">&=", 3;
    my ($size, $o, $s) = (-s $f, 0, 0);
    while ($o + 110 <= $size) {
      my ($h, $n); seek $f, $o, 0; read $f, $h, 110;
      if ($h !~ /^07070[12]/) { print $w "$o\n"; last }
      my ($len, $nl) = (hex(substr $h, 54, 8), hex(substr $h, 94, 8));
      exit 1 if $nl > 65536; read $f, $n, $nl; $n =~ s/\0.*//s;
      $o = $s + (($o - $s + 110 + $nl + 3) & ~3); $o = $s + (($o - $s + $len + 3) & ~3);
      if ($n ne "TRAILER!!!") { print "$n\n"; next }
      my $b; seek $f, $o, 0;   # zeros fill the room up to the next archive
      while (read $f, $b, 4096) { if ($b =~ /[^\0]/) { $o += $-[0]; last } $o += length $b }
      $s = $o;
    }' "$1"
}
unpack_from() { # FILE OFFSET: the compressed archive that begins there
  local c
  case "$(od -An -tx1 -j "$2" -N 6 "$1" | tr -d ' \n')" in
    1f8b*) c="gzip -dc" ;; fd377a585a00) c="xz -dc" ;; 28b52ffd*) c="zstd -dc" ;; 425a68*) c="bzip2 -dc" ;;
    5d0000*) c="xz --format=lzma -dc" ;; 02214c18*|04224d18*) c="lz4 -dc" ;; *) return 1 ;;
  esac
  tail -c +$(($2 + 1)) "$1" | $c 2>/dev/null
}
# pe_section FILE NAME: the content of a section of an EFI program.
pe_section() {
  perl -e '
    my ($h, $b); open my $f, "<", $ARGV[0] or exit 1; binmode $f; binmode STDOUT;
    read $f, $h, 4096; exit 1 if substr($h, 0, 2) ne "MZ";
    my $p = unpack "V", substr $h, 60, 4; exit 1 if $p > 2048 || substr($h, $p, 4) ne "PE\0\0";
    my ($n, $t) = (unpack("v", substr $h, $p + 6, 2), $p + 24 + unpack("v", substr $h, $p + 20, 2));
    for my $i (0 .. $n - 1) {
      my ($name, $vs, $va, $rs, $at) = unpack "Z8V4", substr $h, $t + 40 * $i, 24;
      next if $name ne $ARGV[1]; $rs = $vs if $vs && $vs < $rs; seek $f, $at, 0;
      while ($rs > 0) { my $k = read $f, $b, $rs > 1048576 ? 1048576 : $rs; last if !$k; print $b; $rs -= $k }
      exit 0;
    }
    exit 1' "$1" "$2"
}
ramdisk_ready() {
  local re old
  [ "$(opt fix_rebuild_ramdisk 0)" = 1 ] && return 1
  re=$(plain_md_args) && ramdisk_args "$2" | grep -qiE "$re" && { fact initramfs lacks "$2: it waits for a RAID set that is a plain disk here"; return 1; }
  ramdisk_has "$1" "$2" || return 1
  # LVM's settings in it are older than the system's own when those were
  # changed since: just now for the new disks, or by the administrator.
  [ -n "${LVM_CHANGED:-}" ] || [ -n "$(find "$R/etc/lvm" -maxdepth 1 -name 'lvm*.conf' -newercm "$R$2" 2>/dev/null)" ] || return 0
  old=$(ramdisk_lvm "$2"); [ -z "$old" ] || { fact initramfs lacks "$2: the changed settings of LVM ($(echo $old))"; return 1; }
}
# ramdisk_lvm IMG [NAMES OF ITS FILES, ITS ARCHIVE UNPACKED]: the files in it
# with settings of LVM that can keep it from the new disks: the list that was
# moved aside (lvm_guest), or a copy of lvm.conf or lvmlocal.conf with a filter
# that the system's own does not have, or no longer has. Most ramdisks have
# neither, and LVM then uses every disk there. One that cannot be read counts
# as having the filter that was changed.
ramdisk_lvm() {
  local names f o d was
  [ -n "${LVM_CHANGED:-}${LVM_PVS:-}" ] || return 0
  names=$(printf '%s\n' "${2:-$(ramdisk_list "$1")}" | grep -oE 'etc/lvm/[^ ]+$' | sort -u)
  case "${LVM_CHANGED:-}" in *list*) printf '%s\n' "$names" | grep -xF "etc/lvm/$LVM_LIST" ;; esac
  names=$(printf '%s\n' "$names" | grep -xE 'etc/lvm/lvm(local)?\.conf') || return 0
  # Of two files with one name the later one counts, as at the start.
  d=$(mktemp -d)
  if [ -n "${3:-}" ]; then cat "$3"; elif o=$(archive_main "$R$1" 3>&1 >/dev/null) && [ -n "$o" ]; then unpack_from "$R$1" "$o"; fi |
    ( cd "$d" && cpio -idu --quiet --no-absolute-filenames '*etc/lvm/lvm*.conf' ) 2>/dev/null
  for f in $names; do
    if [ -f "$d/$f" ]; then was=$(lvm_filter show "$d/$f"); [ -z "$was" ] || [ "$was" = "$(lvm_filter show "$R/$f" 2>/dev/null)" ] || echo "$f"
    else case "${LVM_CHANGED:-}" in *filter*) echo "$f" ;; esac; fi
  done
  rm -rf "$d"
}
# ramdisk_args IMG: what dracut wrote into a ramdisk for the kernel's command
# line. SUSE keeps there what to open before the root (LVM, RAID, encryption),
# and the start waits for each of them for ever.
ramdisk_args() {
  local o
  o=$(archive_main "$R$1" 3>&1 >/dev/null) && [ -n "$o" ] || return 0
  unpack_from "$R$1" "$o" | cpio -i --quiet --to-stdout '*etc/cmdline.d/*' 2>/dev/null
}
# plain_md_args: a pattern for those that name a RAID set that is a plain disk
# here; fails when there is no such set.
plain_md_args() {
  [ -n "${PLAIN_MD_UUIDS:-}" ] && echo "rd[._]md[._]uuid=($(printf '%s\n' $PLAIN_MD_UUIDS | sed 's/./&[:-]*/g' | paste -sd'|' -))"
}
ramdisk_has() { # KVER IMG: only the drivers
  local kver=$1 img=$2 list m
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

# A new ramdisk is never written over the one the system has. It is built
# aside, looked through, and put in its place only when it is whole and
# there is room for it: a /boot that is nearly full is common, and a tool
# that writes straight into it leaves a ramdisk cut short, or none at all,
# and ends without an error (seen with dracut 057).
RAMDISK_ROOM=1048576   # bytes that must stay free beside a new ramdisk
RAMDISK_DIR=""         # where new ones are built, as the guest sees it
RAMDISK_WHY=""         # why put_ramdisk did not put one in place
RAMDISK_DID=""         # what add_drivers did to one
mib() { echo $(( ($1 + 1048575) / 1048576 )); }
ramdisk_dir() {
  local d n best="" most=-1
  [ -z "$RAMDISK_DIR" ] || return 0
  for d in /var/tmp /run /tmp; do
    [ -d "$R$d" ] && [ ! -L "$R$d" ] || continue
    n=$(free_bytes "$R$d"); n=${n:-0}
    [ "$n" -gt "$most" ] && { most=$n; best=$d; }
    [ "$most" -ge 1073741824 ] && break
  done
  RAMDISK_DIR=$(mktemp -d "$R$best/hcimig-ramdisk.XXXXXX" 2>/dev/null)
  RAMDISK_DIR=${RAMDISK_DIR#"$R"}
  [ -n "$RAMDISK_DIR" ]
}
# ramdisk_of KVER: the ramdisk file of a kernel, as the guest sees it: by
# its name, else the one the boot menu starts it with.
ramdisk_of() {
  local c
  for c in "/boot/initramfs-$1.img" "/boot/initrd.img-$1" "/boot/initrd-$1" "/boot/initrd-$1.img" "$(boot_entry "$1" 3)"; do
    [ -n "$c" ] && [ -e "$R$c" ] && { echo "$c"; return 0; }
  done
  return 1
}
# kernel_file KVER: its kernel file; none: it cannot be what the system starts.
kernel_file() {
  local c t
  for c in "/boot/vmlinuz-$1" "/boot/vmlinux-$1" "/boot/kernel-$1" "/boot/Image-$1" "/boot/bzImage-$1" "$(boot_entry "$1" 2)"; do
    [ -n "$c" ] && [ -e "$R$c" ] && { echo "$c"; return 0; }
  done
  # By another name, and in no menu that is read here (Slackware:
  # vmlinuz-huge-... and vmlinuz-generic-..., LILO): what /boot/vmlinuz
  # points at is the one that starts.
  t=$(readlink "$R/boot/vmlinuz" 2>/dev/null)
  for c in "$R/boot/${t##*/}" "$R"/boot/vmlinuz* "$R"/boot/bzImage* "$R"/boot/kernel*; do
    c=${c#"$R"}; case "$c" in *rescue*) continue ;; esac
    [ -f "$R$c" ] && [ "$(kernel_version "$c" -)" = "$1" ] && { echo "$c"; return 0; }
  done
  return 1
}
# The kernels as the boot menu starts them, one line each, as the guest sees
# the files: VERSION|KERNEL|RAMDISK|menu (the last: a menu names it, it is not
# only a file in /boot). Many systems do not name the files by
# the version: Arch takes the package's name, Alpine the flavour, GRUB2-BLS
# and systemd-boot keep both in folders of the EFI partition, and a unified
# kernel image is one file. read_boot_entries is called when /boot is
# mounted, and again when the files may have changed.
BOOT_ENTRIES=""
read_boot_entries() { BOOT_ENTRIES=$(boot_entries); }
boot_entry() { printf '%s\n' "$BOOT_ENTRIES" | awk -F'|' -v k="$1" -v n="$2" '$1 == k && $n != "" { print $n; exit }'; } # KVER FIELD
boot_entries() {
  local f v k r x n
  { for f in "$R"/boot/loader/entries/*.conf "$R"/boot/efi/loader/entries/*.conf "$R"/efi/loader/entries/*.conf \
      "$R"/boot/grub/grub.cfg "$R"/boot/grub2/grub.cfg "$R"/boot/efi/EFI/*/grub.cfg "$R"/efi/EFI/*/grub.cfg \
      "$R"/boot/grub/menu.lst "$R"/boot/grub/grub.conf "$R"/boot/extlinux/extlinux.conf "$R"/boot/extlinux.conf; do
      # Of each entry: the version it names, its kernel, its ramdisks.
      [ -f "$f" ] && tr -d "\"'" < "$f" | awk '
        function out() { if (k != "") print (v == "" ? "-" : v) "|" k "|" r; k = r = "" }
        { key = tolower($1) }
        key ~ /^(menuentry|title|label)$/ { out() }
        key == "version" { v = $2 }
        key ~ /^(linux|linux16|linuxefi|kernel)$/ { out(); for (i = 2; i <= NF && $i ~ /^--/; i++); k = $i }
        key ~ /^(initrd|initrd16|initrdefi)$/ { for (i = 2; i <= NF; i++) r = r " " $i }
        key == "append" { for (i = 2; i <= NF; i++) if ($i ~ /^initrd=/) r = r " " substr($i, 8) }
        END { out() }'
    done
  } 2>/dev/null | while IFS='|' read -r v k r; do
    case "$k$r" in *rescue*|*fallback*) continue ;; esac
    k=$(boot_path "$k") && v=$(kernel_version "$k" "$v") || continue
    n=; for x in ${r//,/ }; do case "$x" in *ucode*|*'$'*) ;; *) n=$(boot_path "$x") ;; esac; done
    echo "$v|$k|$n|menu"
  done
  # What no menu here names: the files themselves, a ramdisk by the same ending.
  for f in "$R"/boot/vmlinuz-*; do
    [ -f "$f" ] && k=${f#"$R"} && case "$k" in *rescue*) false ;; esac && v=$(kernel_version "$k" -) || continue
    x=${k#/boot/vmlinuz-}
    for n in "/boot/initramfs-$x.img" "/boot/initramfs-$x" "/boot/initrd-$x" "/boot/initrd-$x.img" "/boot/initrd.img-$x"; do
      [ -f "$R$n" ] && { echo "$v|$k|$n"; break; }
    done
  done
  for f in "$R"/boot/EFI/Linux/*.efi "$R"/boot/efi/EFI/Linux/*.efi "$R"/efi/EFI/Linux/*.efi; do
    [ -f "$f" ] && k=${f#"$R"} && case "$k" in *rescue*|*fallback*) false ;; esac || continue
    v=$(kernel_version "$k" "$(pe_section "$f" .uname | tr -d '\0\n ')") && echo "$v|$k|$k"
  done
}
# boot_path PATH: the file a boot menu means. It counts from the partition
# the menu's loader reads, which can be /, /boot or the EFI partition; on
# Btrfs the name of the subvolume can stand before it.
boot_path() {
  local p=${1#(*)} d q
  p="/${p#/}"
  for q in "$p" "/boot${p##*/boot}"; do
    for d in "" /boot /boot/efi /efi; do [ -f "$R$d$q" ] && { echo "$d$q"; return 0; }; done
  done
  return 1
}
# kernel_version FILE HINT: which of the installed kernels this file is.
kernel_version() {
  local f=$1 k v all
  all=$(guest_kernels)
  for k in $all; do case "$f/" in *"-$k/"*|*"/$k/"*) echo "$k"; return 0 ;; esac; [ "$k" = "$2" ] && { echo "$k"; return 0; }; done
  # The x86 kernel file says its version itself, behind the mark HdrS.
  if [ "$(od -An -c -j 514 -N 4 "$R$f" 2>/dev/null | tr -d ' ')" = HdrS ]; then
    v=$(od -An -tu2 -j 526 -N 2 "$R$f" | tr -d ' ')
    v=$(tail -c +$((v + 513)) "$R$f" | head -c 200 | tr '\0' '\n' | head -n 1 | cut -d' ' -f1)
    for k in $all; do [ "$k" = "$v" ] && { echo "$k"; return 0; }; done
  fi
  for k in $all; do
    v=$(cat "$R/lib/modules/$k/pkgbase" 2>/dev/null) && [ -n "$v" ] && [ "${f##*/}" = "vmlinuz-$v" ] && { echo "$k"; return 0; }
  done
  [ -n "$all" ] && [ "$(printf '%s\n' "$all" | wc -l)" = 1 ] && echo "$all"
}
# put_ramdisk NEW IMG: NEW takes the place of IMG (both as the guest sees
# them). Beside the old one where both fit, then renamed; where only the
# room of the old one makes it fit, the old one is copied away and compared
# first, and goes back when the new one does not arrive whole. What fits
# neither way is not begun. Fails with the reason in RAMDISK_WHY.
put_ramdisk() {
  local new=$R$1 img=$R$2 need free old keep t
  t=$(readlink "$img"); case "$t" in "") ;; /*) img=$R$t ;; *) img=${img%/*}/$t ;; esac
  need=$(stat -c %s "$new" 2>/dev/null) && old=$(stat -c %s "$img" 2>/dev/null) && free=$(free_bytes "${img%/*}") || { RAMDISK_WHY="the files could not be read"; return 1; }
  if [ "$free" -ge $((need + RAMDISK_ROOM)) ]; then
    t="$img.hcimig-new"
    if cp "$new" "$t" 2>/dev/null && sync -f "$t" 2>/dev/null && cmp -s "$new" "$t"; then
      chown --reference="$img" "$t" 2>/dev/null; chmod --reference="$img" "$t" 2>/dev/null; label_like "$t" "$img"
      mv -f "$t" "$img" && sync -f "$img" && return 0
    fi
    rm -f "$t"; RAMDISK_WHY="it could not be written to ${2%/*}"; return 1
  fi
  if [ $((free + old)) -lt $((need + RAMDISK_ROOM)) ]; then
    RAMDISK_WHY="${2%/*} is too full for it (it needs $(mib "$need") MiB; $(mib "$free") MiB are free, and the one it replaces has $(mib "$old") MiB)"; return 1
  fi
  keep="$R$RAMDISK_DIR/keep"
  cp "$img" "$keep" 2>/dev/null && sync -f "$keep" 2>/dev/null && cmp -s "$img" "$keep" || { rm -f "$keep"; RAMDISK_WHY="${2%/*} holds only one of the two, and there is no room elsewhere to keep the old one meanwhile"; return 1; }
  : > "$img"; sync -f "$img"   # its room is free now
  if cat "$new" > "$img" 2>/dev/null && sync -f "$img" && cmp -s "$new" "$img"; then rm -f "$keep"; return 0; fi
  RAMDISK_WHY="it could not be written to ${2%/*}"
  : > "$img"; sync -f "$img"; cat "$keep" > "$img" 2>/dev/null; sync -f "$img"
  if cmp -s "$keep" "$img"; then rm -f "$keep"; return 1; fi
  RAMDISK_WHY="$RAMDISK_WHY, and the old one could not be put back: $2 is broken, a good copy is ${keep#"$R"}"
  RAMDISK_BROKEN=1
  return 1
}
# ramdisk_lost OLD NEW: the programs that open a root disk (LVM, RAID,
# encryption ...) that OLD carries and NEW does not.
ramdisk_lost() {
  comm -23 <(ramdisk_openers "$1") <(ramdisk_openers "$2") | tr '\n' ' '
}
ramdisk_openers() { ramdisk_list "$1" | grep -oE '/(lvm|mdadm|cryptsetup|systemd-cryptsetup|btrfs|zpool|iscsistart|clevis)( |$)' | tr -d '/ ' | sort -u; }
# add_drivers KVER IMG NEW: NEW is IMG with the drivers it lacks, and what
# they need, added from the system's own module tree. Seconds, where a new
# build takes half a minute and more, and the file hardly grows: a build
# that is not tied to the old hardware collects every driver there is. The
# list of modules is made again by the system's own depmod, and udev in the
# ramdisk then loads a driver by the hardware it sees. What it says of the old
# disks is changed with it: a RAID set to wait for, a filter of LVM. Fails
# without a word, and the full build follows, when
#   - no udev is in it (systems before that name every driver in a script);
#   - it waits for a disk by a name of the old hardware;
#   - LVM's list of the old disks is in it: adding takes nothing out;
#   - it is packed in a way that is not known here, or any check fails.
add_drivers() {
  local kver=$1 img=$2 new=$R$3 w="$R$RAMDISK_DIR/add" o c list base m p f d re old rc=1
  [ "$(opt fix_rebuild_ramdisk 0)" != 1 ] && [ -s "$R$img" ] || return 1
  o=$(archive_main "$R$img" 3>&1 >/dev/null) && [ -n "$o" ] || return 1
  case "$(od -An -tx1 -j "$o" -N 6 "$R$img" | tr -d ' \n')" in
    1f8b*) c="gzip -n -c" ;; fd377a585a00) c="xz --check=crc32 --lzma2=dict=1MiB -T0 -c" ;; 28b52ffd*) c="zstd -q -T0 -12 -c" ;; *) return 1 ;;
  esac
  rm -rf "$w"; mkdir -p "$w/t" || return 1
  if unpack_from "$R$img" "$o" > "$w/main" && one_archive "$w/main"; then
    list=$(archive_list "$R$img"); old=$(ramdisk_lvm "$img" "$list" "$w/main")
    base=$(cpio -it --quiet < "$w/main" 2>/dev/null | grep -o -m 1 ".*lib/modules/$kver\(/\|\$\)"); base=${base%/}
    if [ -n "$base" ] && [ "${old#*/devices/}" = "$old" ] && printf '%s\n' "$list" | grep -qE '/(systemd-)?udevd$' && ! printf '%s\n' "$list" | grep -qE 'by(-|\\x2d)(id|path)' &&
       ( cd "$w/t" && cpio -idm --quiet --no-absolute-filenames "$base" "$base/*" '*etc/cmdline.d/*' '*etc/crypttab' '*cryptroot/crypttab' '*conf/conf.d/*' < ../main ) 2>/dev/null &&
       ! grep -rqsE --exclude-dir=modules '/dev/disk/by-(id|path)|/dev/([sh]d[a-z]|cciss/|nvme[0-9]|mmcblk[0-9])' "$w/t"; then
      d=${base#./}; mkdir -p "$w/t/usr"
      case "$d" in usr/lib/*) [ -e "$w/t/lib" ] || ln -s usr/lib "$w/t/lib" ;; *) [ -e "$w/t/usr/lib" ] || ln -s ../lib "$w/t/usr/lib" ;; esac
      : > "$w/added"   # each file with the folders above it, which the kernel wants first
      for m in $RAMDISK_MODS; do
        for f in $({ chroot "$R" modprobe -C /dev/null -S "$kver" --show-depends "$m" || modprobe -d "$R/" -C /dev/null -S "$kver" --show-depends "$m"; } 2>/dev/null | awk '$1 == "insmod" { print $2 }'); do
          # Unpacked: what opens a packed module is not in every ramdisk.
          f="$R/lib/modules/$kver/${f#*/lib/modules/"$kver"/}"; p=${f#"$R/lib/modules/$kver/"}; p=${p%.ko*}.ko
          ls "$w/t/$d/$p"* >/dev/null 2>&1 && continue
          mkdir -p "$w/t/$d/${p%/*}" && case "$f" in *.xz) xz -dc ;; *.zst) zstd -dc ;; *.gz) gzip -dc ;; *) cat ;; esac < "$f" > "$w/t/$d/$p" 2>/dev/null || break 2
          while echo "$base/$p" >> "$w/added"; [ "$p" != "${p%/*}" ]; do p=${p%/*}; done
        done
      done
      # A RAID set that is a plain disk here is no longer waited for.
      re=$(plain_md_args) && for f in "$w"/t/etc/cmdline.d/*; do
        grep -qsiE "$re" "$f" && sed -i -E "s/$re//gI" "$f" && echo "etc/cmdline.d/${f##*/}" >> "$w/added"
      done
      # Its copy of LVM's filter becomes as the system's own is: changed the same
      # way, or put into comments where the system has none any more. The rest
      # of the copy stays: dracut writes a setting of its own into it.
      [ -z "$old" ] || ( cd "$w/t" && cpio -idu --quiet --no-absolute-filenames '*etc/lvm/lvm*.conf' < ../main ) 2>/dev/null
      for f in $old; do
        lvm_filter "$LVM_HOW" "$w/t/$f" > "$w/lvm" && [ "$(lvm_filter show "$w/lvm")" = "$(lvm_filter show "$R/$f" 2>/dev/null)" ] && cat "$w/lvm" > "$w/t/$f" && echo "$f" >> "$w/added"
      done
      if chroot "$R" depmod -b "$RAMDISK_DIR/add/t" "$kver" >/dev/null 2>&1 &&
         ( cd "$w/t" && { cat ../added; find "$base" -maxdepth 1 -type f -name 'modules.*'; } | sort -u | cpio -o -H newc -R 0:0 --quiet --append -F ../main ) 2>/dev/null &&
         { head -c "$o" "$R$img" && $c < "$w/main"; } > "$new" 2>/dev/null && unpack_from "$new" "$o" | cmp -s - "$w/main" &&
         [ -z "$(comm -23 <(printf '%s\n' "$list" | sort -u) <(archive_list "$new" | sort -u))" ] && ramdisk_has "$kver" "$3" && { [ -z "$old" ] || [ -z "$(ramdisk_lvm "$3")" ]; }; then
        rc=0; RAMDISK_DID="the settings for the old disks were changed in"
        ! grep -q '\.ko$' "$w/added" || RAMDISK_DID="the missing drivers were added to"
      fi
    fi
  fi
  rm -rf "$w"; [ "$rc" = 0 ] || rm -f "$new"
  return "$rc"
}
# one_archive FILE: it holds one archive and nothing behind it. What stands
# behind the first one would be written over when files are added to it.
one_archive() {
  [ -z "$(archive_main "$1" 3>&1 >/dev/null)" ] && [ "$(archive_main "$1" 3>/dev/null | wc -l)" = "$(cpio -it --quiet < "$1" 2>/dev/null | wc -l)" ]
}
# dracut_conf LINE: hcimig's settings for dracut, for the ramdisks of this
# system's later kernels too.
dracut_conf() {
  local f="$R/etc/dracut.conf.d/99-hcimig.conf" t
  mkdir -p "${f%/*}"; t="$f.new"
  if printf '# added by hcimig: the machine moved to new hardware\n%s\n' "$1" > "$t" 2>/dev/null && [ "$(tail -n 1 "$t")" = "$1" ] && mv -f "$t" "$f"; then label_like "$f" "$R/etc/dracut.conf"
  else rm -f "$t"; warn "/etc/dracut.conf.d/99-hcimig.conf could not be written: a kernel update on the new VM may make a ramdisk without the drivers for a VirtIO disk"; fi
}
# build_ramdisk KVER FILE IMG: the guest's own tool makes a ramdisk in FILE, to
# take the place of IMG.
build_ramdisk() {
  local kver=$1 out=$2 m with= args re
  case "$INITRD_TOOL" in
    none) echo "this system has none of dracut, update-initramfs, mkinitcpio, mkinitfs and mkinitrd"; return 1 ;;
    dracut)
      # Not only what the hardware here needs: the drivers for any hardware.
      # Such a ramdisk opens only what it is told to: what the old one was.
      re=$(plain_md_args) || re=' $'
      args=$(ramdisk_args "$3" | tr -s ' ' '\n' | grep -E '^rd\.(lvm|md|luks|dm)\.' | grep -viE "$re" | sort -u | tr '\n' ' ')
      if [ -n "$args" ]; then chroot "$R" env TMPDIR="$RAMDISK_DIR" dracut -f "$out" "$kver" --no-hostonly --kernel-cmdline "$args"
      else
        dracut_conf 'hostonly="no"'
        chroot "$R" env TMPDIR="$RAMDISK_DIR" dracut -f "$out" "$kver"
      fi ;;
    update-initramfs) chroot "$R" env TMPDIR="$RAMDISK_DIR" mkinitramfs -o "$out" "$kver" ;;
    mkinitrd)
      for m in $RAMDISK_MODS; do
        [ -n "$(find "$R/lib/modules/$kver" -name "$m.ko*" -print -quit 2>/dev/null)" ] && with="$with --with=$m"
      done
      # shellcheck disable=SC2086
      chroot "$R" mkinitrd -f $with "$out" "$kver" ;;
  esac
}
# new_ramdisk KVER IMG: a new ramdisk for this kernel, built aside with the
# guest's own tool, checked, and put in place of IMG. IMG stays as it is
# when any of it fails, and that is said.
new_ramdisk() {
  local kver=$1 img=$2 new="$RAMDISK_DIR/new-$1" t0=$SECONDS lost keep= added= t f
  if add_drivers "$kver" "$img" "$new"; then added=1
  elif ! build_ramdisk "$kver" "$new" "$img" >/tmp/ramdisk.log 2>&1 || [ ! -s "$R$new" ]; then
    if [ "$INITRD_TOOL" = none ]; then warn "the ramdisk of kernel $kver lacks a driver for the new hardware, and no new one can be made: $(tail -1 /tmp/ramdisk.log); $img is as it was"
    else warn "$INITRD_TOOL failed for kernel $kver: $(tail -2 /tmp/ramdisk.log | tr '\n' ' '); $img is as it was"; fi
    rm -f "$R$new"; return 1
  fi
  # add_drivers has looked through its own already.
  lost=$(if [ -n "$added" ]; then :; elif [ "$INITRD_TOOL" = mkinitrd ]; then comm -23 <(ramdisk_steps "$R$img") <(ramdisk_steps "$R$new") | tr '\n' ' '; else ramdisk_lost "$img" "$new"; fi)
  if [ -n "${lost// /}" ]; then
    rm -f "$R$new"; fact initramfs lost_steps "$img: $lost"
    if kernel_has_ide "$kver"; then
      log "ramdisk: the one $INITRD_TOOL built for $kver had lost what the system needs to find its root disk ($lost): it is not used, $img is as it was. The VM stays on an IDE disk, which this kernel finds by itself"
      INITRD_KEPT=$((INITRD_KEPT+1)); return 0
    fi
    warn "the ramdisk $INITRD_TOOL built for $kver had lost what the system needs to find its root disk ($lost): it is not used, $img is as it was. If the system does not find its disk, rebuild the ramdisk from its rescue CD"
    return 1
  fi
  if [ -z "$added" ] && ! ramdisk_has "$kver" "$new"; then
    rm -f "$R$new"; warn "the ramdisk $INITRD_TOOL built for kernel $kver does not carry the disk drivers of the new hardware: it is not used, $img is as it was"
    return 1
  fi
  if [ "$INITRD_TOOL" = mkinitrd ] && [ ! -e "$R$img.before-hcimig" ] && [ "$(free_bytes "$R${img%/*}")" -gt $(( $(stat -c %s "$R$img") + $(stat -c %s "$R$new") + RAMDISK_ROOM )) ]; then
    # The one this system started with for years stays beside it, for a
    # start that fails: boot the rescue CD and copy it back.
    keep="$img.before-hcimig"; cp -p "$R$img" "$R$keep" 2>/dev/null && cmp -s "$R$img" "$R$keep" || { rm -f "$R$keep"; keep=; }
  fi
  if ! put_ramdisk "$new" "$img"; then
    rm -f "$R$new"; [ -z "$keep" ] || rm -f "$R$keep"
    warn "the new ramdisk of kernel $kver was not put in place: $RAMDISK_WHY$([ "$RAMDISK_BROKEN" = 1 ] || echo ". $img is as it was")"
    return 1
  fi
  rm -f "$R$new"
  if [ "$INITRD_TOOL" = update-initramfs ]; then
    # The tool's own note of the ramdisk it made (some releases do not
    # touch one that differs from it), and those that want to be told.
    f="$R/var/lib/initramfs-tools/$kver"
    [ ! -s "$f" ] || { t=$(mktemp); chroot "$R" sha1sum "$img" > "$t" 2>/dev/null && ! cmp -s "$t" "$f" && put_text "$t" "$f"; rm -f "$t"; }
    [ ! -d "$R/etc/initramfs/post-update.d" ] || chroot "$R" run-parts --arg="$kver" --arg="$img" /etc/initramfs/post-update.d >/dev/null 2>&1
  fi
  if [ -n "$added" ]; then log "initramfs: $RAMDISK_DID $img ($((SECONDS - t0)) s)"; fact initramfs added "$img"
  else log "initramfs rebuilt with $INITRD_TOOL: $img ($((SECONDS - t0)) s)${keep:+; the one it had is kept as $keep}"; fi
  fact initramfs seconds "$kver: $((SECONDS - t0))"
  [ -z "$keep" ] || fact initramfs before "$keep"
  INITRD_REBUILT=$((INITRD_REBUILT+1))
}
# rebuild_in_place CMD...: a tool that writes all ramdisks itself, where
# they are. Each is copied and compared first; one that is no good
# afterwards goes back.
rebuild_in_place() {
  local kver img t0=$SECONDS bad="" n=0
  for kver in $(guest_kernels); do
    img=$(ramdisk_of "$kver") || continue
    cp "$R$img" "$R$RAMDISK_DIR/was-$kver" 2>/dev/null && cmp -s "$R$img" "$R$RAMDISK_DIR/was-$kver" && continue
    rm -f "$R$RAMDISK_DIR"/was-*; warn "$INITRD_TOOL was not run: there is no room to keep a copy of $img meanwhile. The ramdisks are as they were"
    return 1
  done
  "$@" >/tmp/ramdisk.log 2>&1 || warn "$INITRD_TOOL failed: $(tail -2 /tmp/ramdisk.log | tr '\n' ' ')"
  for kver in $(guest_kernels); do
    img=$(ramdisk_of "$kver") || continue
    if ramdisk_has "$kver" "$img" && { [ ! -e "$R$RAMDISK_DIR/was-$kver" ] || [ -z "$(ramdisk_lost "$RAMDISK_DIR/was-$kver" "$img")" ]; }; then n=$((n+1)); continue; fi
    bad="$bad $kver"; [ -e "$R$RAMDISK_DIR/was-$kver" ] || continue
    if put_ramdisk "$RAMDISK_DIR/was-$kver" "$img"; then warn "the ramdisk $INITRD_TOOL made for kernel $kver cannot be used: $img is as it was before"
    else warn "the ramdisk $INITRD_TOOL made for kernel $kver cannot be used, and the one before could not be put back: $RAMDISK_WHY"; fi
  done
  rm -f "$R$RAMDISK_DIR"/was-*
  RAMDISK_BAD="$RAMDISK_BAD$bad"
  [ "$n" -gt 0 ] || return 1
  log "initramfs rebuilt with $INITRD_TOOL: $n ($((SECONDS - t0)) s)"; INITRD_REBUILT=$((INITRD_REBUILT+n))
}

INITRD_OK=0; INITRD_TOOL=none; INITRD_KEPT=0; INITRD_REBUILT=0
RAMDISK_BAD=""; RAMDISK_BROKEN=0   # kernels whose ramdisk is no good; one was damaged
RAMDISK_MODS="virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod"
rebuild_initramfs() {
  local kvers kver img t m todo="" none="" f
  INITRD_KEPT=0; INITRD_REBUILT=0; RAMDISK_BAD=""; RAMDISK_BROKEN=0; INITRD_TOOL=none; INITRD_OK=0
  kvers=$(guest_kernels); read_boot_entries
  fact initramfs kernels "$(echo $kvers)"
  [ -n "$kvers" ] || { warn "no kernel modules found under /lib/modules; initramfs not rebuilt"; return; }
  for t in dracut update-initramfs mkinitcpio mkinitfs mkinitrd; do
    chroot "$R" sh -c "command -v $t" >/dev/null 2>&1 && { INITRD_TOOL=$t; break; }
  done
  # The tool's settings, for this rebuild and the system's next one.
  case "$INITRD_TOOL" in
    dracut)
      # dracut takes what the hardware it runs on needs. While the new VM is
      # on an IDE disk that is no VirtIO driver, and a later kernel would
      # not start when the disk is switched to VirtIO.
      t=""; for m in $RAMDISK_MODS; do [ -z "$(find "$R/lib/modules/$(printf '%s\n' $kvers | sort -V | tail -n 1)" -name "$m.ko*" -print -quit 2>/dev/null)" ] || t="$t $m"; done
      [ -z "$t" ] || dracut_conf "add_drivers+=\"$t \"" ;;
    update-initramfs)
      f="$R/etc/initramfs-tools/modules"; touch "$f"
      t=$(mktemp); { cat "$f"; for m in $RAMDISK_MODS; do grep -qx "$m" "$f" || echo "$m"; done; } > "$t"
      cmp -s "$t" "$f" || put_text "$t" "$f"; rm -f "$t"
      [ -f "$R/etc/initramfs-tools/initramfs.conf" ] && edit_inplace "$R/etc/initramfs-tools/initramfs.conf" 's/^MODULES=dep/MODULES=most/' ;;
    mkinitcpio)
      f="$R/etc/mkinitcpio.conf"
      if [ -f "$f" ] && ! grep -q hcimig "$f"; then
        t=$(mktemp); { cat "$f"; printf '\n# added by hcimig\nMODULES+=(%s)\n' "$RAMDISK_MODS"; } > "$t"
        put_text "$t" "$f"; rm -f "$t"
      fi ;;
    mkinitfs) [ -f "$R/etc/mkinitfs/mkinitfs.conf" ] && edit_inplace "$R/etc/mkinitfs/mkinitfs.conf" '/^features=/{/virtio/!s/"$/ virtio scsi ata"/}' ;;
    mkinitrd)
      if grep -qs '^INITRD_MODULES=' "$R/etc/sysconfig/kernel"; then
        INITRD_TOOL="mkinitrd (SUSE)"
        for m in $RAMDISK_MODS; do
          grep -q "^INITRD_MODULES=.*\b$m\b" "$R/etc/sysconfig/kernel" || edit_inplace "$R/etc/sysconfig/kernel" "s/^INITRD_MODULES=\"\(.*\)\"/INITRD_MODULES=\"\1 $m\"/"
        done
      fi ;;
  esac
  for kver in $kvers; do
    img=$(ramdisk_of "$kver") || { none="$none $kver"; continue; }
    if ramdisk_ready "$kver" "$img"; then
      log "ramdisk kept, it already carries the disk drivers of the new hardware: $img"; INITRD_KEPT=$((INITRD_KEPT+1))
    # A system from before kernel 2.6.18 (Red Hat / CentOS 3 and 4): its
    # ramdisk tool decides from the look of /dev what the ramdisk must
    # do, and /dev here is not laid out as it knows it. Seen on CentOS
    # 4.8: the rebuilt ramdisk had lost its LVM step and the system
    # stopped with a kernel panic. Such a kernel has the IDE disk driver
    # built in and finds the VM's IDE disk by itself, so the ramdisk the
    # system has is left exactly as it is and the VM stays on IDE.
    elif [ "$INITRD_TOOL" = mkinitrd ] && kernel_before "$kver" 2.6.18 && kernel_has_ide "$kver" && [ "$(opt fix_rebuild_ramdisk 0)" != 1 ]; then
      log "ramdisk left as it is: $img (kernel $kver has the IDE disk driver built in and finds the new VM's IDE disk by itself; the ramdisk tool of a system this old is not run from outside it). The VM stays on an IDE disk"
      fact initramfs left "$img: kernel $kver reaches an IDE disk by itself"
      INITRD_KEPT=$((INITRD_KEPT+1))
    else
      todo="$todo $kver"
    fi
  done
  if [ -n "$todo$none" ] && ! ramdisk_dir; then
    [ -z "$todo" ] || warn "no folder of this system can be written to build a ramdisk in (/var/tmp, /run, /tmp): the ramdisks are as they were"
    RAMDISK_BAD=$todo
  else
    case "$INITRD_TOOL" in
      none|dracut|update-initramfs|mkinitrd)
        for kver in $todo; do
          img=$(ramdisk_of "$kver")
          case "$img" in *.efi)
            warn "kernel $kver starts from one file that holds its ramdisk too ($img), and that ramdisk lacks a driver for the new hardware: hcimig does not make such a file anew. Make it on the source with the drivers $RAMDISK_MODS, then cut over again"
            RAMDISK_BAD="$RAMDISK_BAD $kver"; continue ;;
          esac
          new_ramdisk "$kver" "$img" || RAMDISK_BAD="$RAMDISK_BAD $kver"
        done ;;
      mkinitcpio|mkinitfs)
        # Also where no ramdisk was found at all: the tool knows its own names.
        if [ -n "$todo" ] || [ "$INITRD_KEPT" = 0 ]; then
          if [ "$INITRD_TOOL" = mkinitfs ]; then rebuild_in_place mkinitfs_all; else rebuild_in_place chroot "$R" mkinitcpio -P; fi
        fi ;;
      *) [ -z "$todo" ] || rebuild_in_place chroot "$R" mkinitrd ;;
    esac
  fi
  if [ -n "$RAMDISK_DIR" ]; then
    [ "$RAMDISK_BROKEN" = 1 ] || rm -rf "${R:?}$RAMDISK_DIR"
    RAMDISK_DIR=""
  fi
  # The kernels the system starts by itself decide: one of them without a
  # good ramdisk is not made up for by another kernel that has one.
  INITRD_OK=1
  [ $((INITRD_KEPT + INITRD_REBUILT)) -gt 0 ] || INITRD_OK=0
  for kver in $(boot_kernels); do
    case " $RAMDISK_BAD " in *" $kver "*) INITRD_OK=0; continue ;; esac
    case " $none " in *" $kver "*)
      [ -n "$(kernel_file "$kver")" ] && ! grep -qs '/virtio_blk\.ko' "$R/lib/modules/$kver/modules.builtin" && ! kernel_has_ide "$kver" || continue
      INITRD_OK=0; warn "kernel $kver, which this system starts by default, has no ramdisk that could be found" ;;
    esac
  done
  [ "$INITRD_OK" = 1 ] || warn "the initramfs was not rebuilt. If the new VM does not find its root disk, start its rescue kernel entry"
  fact initramfs kept "$INITRD_KEPT"
  fact initramfs rebuilt "$INITRD_REBUILT"
}
mkinitfs_all() { local k rc=0; for k in $(guest_kernels); do chroot "$R" mkinitfs "$k" || rc=1; done; return $rc; }
# END initramfs

# BEGIN lvmguest -----------------------------------------------------------------
# LVM's own settings can name the disks of the old machine, in two places:
#   - its list of the disks it may use (/etc/lvm/devices/system.devices). An
#     entry names a disk by the number its hardware reported, and the new
#     VM's disk has none, or another. Some releases of LVM then refuse the
#     disk, others find it by LVM's mark on it and correct the list;
#   - a filter in lvm.conf that lets LVM look at /dev/sd* or
#     /dev/mapper/mpath* only, where the new disk is /dev/vda.
# The volume of / is opened in the ramdisk, mostly without the list, so the
# new VM starts, waits for /home or /var and ends in the repair shell.
#
# No release is looked up for this: the system's own LVM is asked, in its
# own root and with its own settings, which of the physical volumes here it
# finds, by the names the disks have on VirtIO (vda) and on IDE (sda, hda).
# It is asked with a copy of its settings, so a question changes nothing.
# Only what makes it find a volume it did not find is then changed: the list
# is moved aside (without one, LVM uses every disk), a filter is made to name
# the new disks too, or put into comments where that is not enough. What the
# source did not use either (not in the list, found by neither name, in no
# start file) is no reason to change anything.
LVM_CHANGED=""   # "list", "filter": what was changed
LVM_HOW=""       # the filter: how (lvm_filter)
LVM_LOST=""      # volume groups it needs and does not find on this VM
disk_letters() { # N -> a, b ... z, aa, ab ...
  local n=$1 s=""
  while :; do s=$(printf "\\$(printf '%03o' $((97 + n % 26)))")$s; n=$((n / 26 - 1)); [ "$n" -ge 0 ] || break; done
  echo "$s"
}
# lvm_ask PREFIX SETTINGS: the ids of the physical volumes this system's LVM
# finds with these settings (a folder that stands for its /etc/lvm) when the
# disks are called PREFIXa, PREFIXb ... Fails when it cannot be run.
lvm_ask() {
  local pre=$1 conf=$2 i=0 d n p nodes="" parts
  for d in $TDISKS; do
    n=$pre$(disk_letters $i); i=$((i+1)); nodes="$nodes $d:$n"
    case "$d" in *[0-9]) parts=("$d"p[0-9]*) ;; *) parts=("$d"[0-9]*) ;; esac
    for p in "${parts[@]}"; do [ -b "$p" ] && nodes="$nodes $p:$n${p##*[!0-9]}"; done
  done
  for p in /dev/md[0-9]*; do [ -b "$p" ] && nodes="$nodes $p:${p#/dev/}"; done
  # shellcheck disable=SC2016,SC2086
  unshare --mount bash -c '
    r=$1; conf=$2; shift 2
    mount -t tmpfs -o mode=0755 tmpfs "$r/dev" && mount --bind "$conf" "$r/etc/lvm" && mkdir "$r/dev/mapper" || exit 125
    mknod "$r/dev/null" c 1 3; mknod "$r/dev/zero" c 1 5; mknod "$r/dev/random" c 1 8; mknod "$r/dev/urandom" c 1 9
    n=$(awk "\$2 == \"device-mapper\" {print \$1}" /proc/misc); [ -z "$n" ] || mknod "$r/dev/mapper/control" c 10 "$n"
    for n in "$@"; do m=$(stat -L -c %t "${n%:*}"); p=$(stat -L -c %T "${n%:*}"); mknod "$r/dev/${n##*:}" b $((16#$m)) $((16#$p)) || exit 125; done
    out=$(DM_DISABLE_UDEV=1 LVM_SUPPRESS_FD_WARNINGS=1 timeout -k 5 60 chroot "$r" lvm pvs --noheadings -o pv_uuid,pv_name --config "devices{obtain_device_list_from_udev=0}") || [ $? = 5 ] || exit 125
    printf "%s\n" "$out" | awk "\$2 ~ /^\\/dev\\// {print \$1}"' lvm_ask "$R" "$conf" $nodes </dev/null 2>/tmp/lvm-ask.log
}
# vg_needed GROUP: one of its volumes is in fstab, in crypttab or on the
# line the system starts with, by name, UUID or label.
vg_needed() {
  local vg=$1 lv v
  cat $(FSTAB_FILES) $(BOOT_FILES) 2>/dev/null | grep -v '^[[:space:]]*#' > /tmp/lvm-need
  grep -qF -e "/dev/mapper/${vg//-/--}-" -e "/dev/$vg/" -e "lvm.lv=$vg/" -e "lvm.vg=$vg" /tmp/lvm-need && return 0
  for lv in $(lvs --noheadings -o lv_path "$vg" 2>/dev/null); do
    for v in UUID LABEL; do
      v=$(blkid -p -s "$v" -o value "$lv" 2>/dev/null); [ -n "$v" ] && grep -qF -- "=$v" /tmp/lvm-need && return 0
    done
  done
  return 1
}
# lvm_missing SETTINGS: the physical volumes (lines "ID GROUP") that this
# system needs or used and that its LVM does not find by one of the names.
lvm_missing() {
  local old=sd a b id vg dev
  for id in $(guest_kernels); do kernel_has_ide "$id" && old=hd; done
  a=$(lvm_ask vd "$1") && b=$(lvm_ask "$old" "$1") || return 1
  while read -r id vg dev; do
    case " $(echo $a) " in *" $id "*) case " $(echo $b) " in *" $id "*) continue ;; esac ;; esac
    case " $(echo $a $b) $LVM_USED " in *" $id "*) echo "$id $vg" ;; *) vg_needed "$vg" && ! below_drbd "$dev" && echo "$id $vg" ;; esac
  done <<<"$LVM_PVS"
  return 0
}
# below_drbd DEVICE: it carries DRBD's own mark at its end. The system reads
# such a disk through DRBD, and its settings hide the disk itself from LVM.
below_drbd() { [ "$(blkid -p -n drbd -s TYPE -o value "$1" 2>/dev/null)" = drbd ]; }
# lvm_filter HOW FILE: LVM's settings with their filter, also one that goes on
# over several lines, made to fit the new disks. names: where it names the old
# machine's disks (sda) it means the new ones too (vda). What it hides on
# purpose stays hidden so: LVM would take the disk below a DRBD device at the
# start, and what is written there never reaches the other machine. show: only
# the filters are printed. Else the whole filter is put into comments.
lvm_filter() {
  awk -v how="$1" '
    !more && /^[ \t]*(devices\/)?(global_)?filter[ \t]*=/ { more = 1; open = 0 }
    more {
      s = $0; gsub(/"[^"]*"/, "", s); sub(/#.*/, "", s)
      if (s ~ /\[/) open = 1
      if (!open || s ~ /\]/) more = 0
      if (how == "show") print
      else if (how == "names") gsub(/x?[sv]d/, "x?[hsv]d")
      else $0 = "# hcimig: it kept LVM from the disks of the new machine: " $0
    }
    how != "show" { print }' "$2"
}
# lvm_same_letters: the disks had the letters on the source that they have here
# (sda is vda, sdb is vdb), as far as their names there are known.
lvm_same_letters() {
  local n i=0
  while read -r n; do
    case "$n" in sd*|vd*|xvd*) [ "${n#*d}" = "$(disk_letters $i)" ] || return 1 ;; esac
    i=$((i+1))
  done <<<"$SDISKS"
}
# lvm_without WHAT FROM TO: the settings of FROM in TO, without the list, with
# the filter changed (lvm_filter), or both. Status 1: there is nothing to
# change in a filter.
lvm_without() {
  local f rc=1
  rm -rf "$3"; mkdir -p "$3"; cp -a "$2/." "$3/"
  case "$1" in list*) rm -f "$3/$LVM_LIST" ;; esac
  [ "$1" != list ] || return 0
  for f in lvm.conf lvmlocal.conf; do
    [ -f "$2/$f" ] || continue
    lvm_filter "${1#list }" "$2/$f" > "$3/$f"; cmp -s "$2/$f" "$3/$f" || rc=0
  done
  return $rc
}
lvm_guest() { # ROOT
  local r=$1 w f try miss rest id vg dev n best did="" vgs
  LVM_CHANGED=""; LVM_LOST=""; LVM_LISTED=""; LVM_USED=""
  [ -d "$r/etc/lvm" ] && [ ! -L "$r/etc/lvm" ] || return 0
  LVM_PVS=$(pvs --noheadings -o pv_uuid,vg_name,pv_name 2>/dev/null | awk 'NF == 3 && $3 ~ /^\/dev\// {print $1, $2, $3}')
  [ -n "$LVM_PVS" ] || return 0
  LVM_LIST=$(sed -n -E 's/^[[:space:]]*(devices\/)?devicesfile[[:space:]]*=[[:space:]]*"([A-Za-z0-9_.-]+)".*/\2/p' "$r/etc/lvm/lvm.conf" 2>/dev/null | tail -1)
  LVM_LIST="devices/${LVM_LIST:-system.devices}"
  while read -r id vg dev; do   # what it has as a DRBD device is not the disk itself
    grep -s "PVID=${id//-/}" "$r/etc/lvm/$LVM_LIST" | grep -qv '/dev/drbd' && LVM_LISTED="$LVM_LISTED $id"
  done <<<"$LVM_PVS"
  LVM_USED=$LVM_LISTED
  w=$(mktemp -d); mkdir "$w/asis"; cp -a "$r/etc/lvm/." "$w/asis/"
  if ! miss=$(lvm_missing "$w/asis"); then
    fact scan lvm "this system's LVM could not be asked ($(tail -n 1 /tmp/lvm-ask.log 2>/dev/null | cut -c1-160))"
    # Every disk here is one of this machine's, so without the list it finds
    # at least what it found before.
    [ -n "$LVM_LISTED" ] && did=list
    grep -qsE '^[[:space:]]*(devices/)?(global_)?filter[[:space:]]*=' "$r/etc/lvm/lvm.conf" && warn "/etc/lvm/lvm.conf has a filter, and this system's own LVM could not be asked whether it finds its volumes on the new disks with it. A filter that names the old disks (/dev/sd*, multipath) has to let LVM look at the new ones (/dev/vd*): check it if a volume group does not come up at the first start"
    miss=""
  elif [ -n "$miss" ]; then
    best=$(printf '%s\n' "$miss" | wc -l)
    LVM_USED="$LVM_LISTED $(lvm_ask sd "$w/asis" | tr '\n' ' ')"   # what the source's LVM saw is not to be lost
    for try in list names "list names" filter "list filter"; do
      case "$try" in list*) [ -s "$r/etc/lvm/$LVM_LIST" ] || continue ;; esac
      case "$try" in *names) lvm_same_letters || continue ;; esac
      lvm_without "$try" "$w/asis" "$w/try" || continue
      rest=$(lvm_missing "$w/try") || continue
      n=$(printf '%s' "$rest" | grep -c .)
      if [ "$n" -lt "$best" ]; then best=$n; did=$try; miss=$rest; fi
      [ "$n" -gt 0 ] || break
    done
    [ -n "$did" ] || fact scan lvm "not found by this system's LVM, whatever its settings: $(printf '%s' "$miss" | tr '\n' ';')"
  fi
  vgs=$(printf '%s\n' "$LVM_PVS" | awk -v l=" $LVM_LISTED " 'index(l, " " $1 " ") {print $2}' | sort -u | tr '\n' ' ')
  case "$did" in *list*)
    f="$LVM_LIST.hcimig-$(date -u +%Y%m%d%H%M%S)"
    if mv "$r/etc/lvm/$LVM_LIST" "$r/etc/lvm/$f" 2>/dev/null; then
      LVM_CHANGED=list
      log "/etc/lvm/$LVM_LIST, LVM's list of the disks it may use, names the old machine's disks: moved aside to /etc/lvm/$f, so that LVM finds the volume group(s) ${vgs}on the new ones. Without a list LVM uses every disk of the VM; to have one again, run on the new VM: vgimportdevices -a"
      fact fstab change "/etc/lvm/$LVM_LIST -> /etc/lvm/$f (it named the old machine's disks)"
    else
      warn "/etc/lvm/$LVM_LIST, LVM's list of the disks it may use, names the old machine's disks and could not be moved aside: the volume group(s) ${vgs}will not come up at the first start until this is run in the repair shell: vgimportdevices -a"
      miss=${miss:-$LVM_PVS}
    fi ;;
  esac
  case "$did" in *filter|*names)
    for f in lvm.conf lvmlocal.conf; do
      [ -f "$r/etc/lvm/$f" ] || continue
      lvm_filter "${did#list }" "$r/etc/lvm/$f" > "$w/new"
      cmp -s "$w/new" "$r/etc/lvm/$f" && continue
      put_text "$w/new" "$r/etc/lvm/$f" || { miss=${miss:-$LVM_PVS}; continue; }
      LVM_CHANGED="$LVM_CHANGED filter"; LVM_HOW=${did#list }
      case "$did" in
        *names) log "/etc/lvm/$f: its filter names the old machine's disks (sda): it means the new ones (vda) too now, and hides what it hid"
          fact fstab change "/etc/lvm/$f: its filter names the new disks too" ;;
        *) log "/etc/lvm/$f: its filter let LVM look at the old machine's disks only: put into comments"
          fact fstab change "/etc/lvm/$f: filter put into comments (it kept LVM from the new disks)" ;;
      esac
    done ;;
  esac
  # Without its list or its filter LVM may see a disk that they hid.
  if [ -n "$LVM_CHANGED" ]; then
    rm -rf "$w/now"; cp -a "$r/etc/lvm" "$w/now"; n=" $(lvm_ask vd "$w/now" | tr '\n' ' ') "
    while read -r id vg dev; do
      case "$n" in *" $id "*) case " $LVM_USED " in *" $id "*) ;; *) below_drbd "$dev" && warn "the volume group $vg is on a DRBD device, and this system's LVM now sees the disk below it too: it would use that disk by itself at the start, and what is written there does not reach the other machine of the pair. Before you start DRBD on the new VM, hide the disk from LVM again: a filter in the devices section of /etc/lvm/lvm.conf that refuses it" ;; esac ;; esac
    done <<<"$LVM_PVS"
  fi
  LVM_LOST=$(printf '%s\n' "$miss" | awk 'NF {print $2}' | sort -u | tr '\n' ' '); LVM_LOST=${LVM_LOST% }
  [ -z "$LVM_LOST" ] || warn "this system's own LVM does not find the volume group(s) $LVM_LOST on the disks of this VM: what is mounted from them is missing at the first start"
  rm -rf "$w"
}
# END lvmguest -------------------------------------------------------------------

# Can this guest start from a VirtIO disk? On Sangfor HCI the boot loader
# reads an emulated IDE disk very slowly (minutes of black screen before the
# kernel starts), a VirtIO disk at full speed. The destination driver turns
# VirtIO on only if this check says yes: every kernel that has a ramdisk must
# carry the virtio_blk driver (built in, or inside the rebuilt ramdisk), and
# nothing in fstab may still name the disk by its old /dev/sdX name.
VIRTIO_OK=0
check_virtio() {
  local kver img ok=1 n=0 list left=""
  VIRTIO_OK=0
  [ "$INITRD_OK" = 1 ] || { fact initramfs virtio "no: the ramdisk was not rebuilt"; return; }
  for kver in $(guest_kernels); do
    img=$(ramdisk_of "$kver") || continue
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
  # On IDE a name such as /dev/sda3 can still be right. /dev/cciss/... or
  # /dev/nvme... is on no bus of the new VM, and on IDE a system sees three
  # disks only. A line for a CD or floppy drive, or one the start does not
  # wait for (noauto, nofail), does not hold the system back: CentOS 4 has
  # "/dev/hdc /media/cdrom auto ...,noauto,..." (the lab, 2026-12-05).
  if awk '$1 ~ /^\/dev\/(sd|hd|xvd)[a-z]/ && $3 !~ /^(iso9660|udf|iso9660,udf|udf,iso9660)$/ && $4 !~ /(^|,)(noauto|nofail)(,|$)/ && $2 !~ /(cdrom|cdrw|dvd|floppy)/ {f=1} END{exit !f}' "$R/etc/fstab" 2>/dev/null; then fact initramfs virtio "no: /etc/fstab still names a disk by a name of the old hardware"; return; fi
  VIRTIO_OK=1
  fact initramfs virtio "yes: all $n ramdisk(s) carry virtio_blk"
}

# BEGIN diskrules ---------------------------------------------------------------
# Rules of udev that know a disk by its serial number and give it a name and
# an owner: database servers have them for Oracle ASM. The new disk has
# another number, so no rule fits, and the database finds no disk. For each
# partition such a rule meant (the source recorded which number was which
# disk) the same is written into a file of hcimig's own, by the partition's
# own identity, which came along with it. The system's files stay as they
# are. A whole disk without partitions has nothing of that kind: its rule,
# and one that cannot be read here, is named for a person. A disk that had
# several paths there (multipath) was called /dev/mapper/NAME, and rules know
# it by that name too: its partitions get the name back.
disk_rules() {
  local d k u new open f="$R/etc/udev/rules.d/99-hcimig-disks.rules"
  grep -qsE 'RESULT|ID_(SERIAL|SCSI_SERIAL|WWN)|DM_(UUID|NAME)|[{](serial|wwid)[}]' "$R"/etc/udev/rules.d/*.rules || return 0
  d=$(mktemp -d)
  jq -r '(.machine.dev_aliases // {}) | to_entries[] | "\(.key)\t\(.value)"' "$JOB" > "$d/alias" 2>/dev/null
  for k in "${!DEVMAP[@]}"; do
    case "$k" in /dev/disk/*) continue ;; esac
    # Read by the system's own program: its udev knows what that prints.
    u=$(chroot "$R" blkid -p -o udev "${DEVMAP[$k]}" 2>/dev/null | sed -n 's/^ID_PART_ENTRY_UUID=//p')
    [ -z "$u" ] || printf '%s\t%s\n' "${k#/dev/}" "$u"
  done > "$d/parts"
  perl -e '
    my ($af, $pf, @files) = @ARGV; my (%dev, %uuid, %name, %dm);   # %name, %dm: of a disk with several paths, and of its partitions: NAME in /dev/mapper, udev knows it as DM_UUID
    # One number, written in several ways: 36000c29..., 0x6000c29..., naa.6000c29...
    sub norm { my $n = lc shift; $n =~ s/^(naa\.|0x)//; $n =~ s/^3(?=[0-9a-f]{16}(?:[0-9a-f]{16})?$)//; return $n }
    sub fits { my ($pat, $n) = @_; for (split /\|/, $pat, -1) { my $p = quotemeta; $p =~ s/\\\*/.*/g; $p =~ s/\\\?/./g; $p =~ s/\\\[(.*?)\\\]/"[" . ($1 =~ s{\\(.)}{$1}gr) . "]"/ge; return 1 if $n =~ /^$p$/ } return 0 }
    open my $a, "<", $af or exit; while (<$a>) { chomp; my ($l, $k) = split /\t/; $dev{norm($1)}{$k} = 1 if $l =~ m{^/dev/disk/by-id/(?!(?:dm|lvm|md)-)\w+-(.+?)(?:-part\d+)?$}; $name{$k} = $1 if $l =~ m{^/dev/mapper/(.+)$}; $dm{$k} = $1 if $l =~ m{^/dev/disk/by-id/dm-uuid-((?:part\d+-)?mpath-.+)$} }
    open my $p, "<", $pf or exit; while (<$p>) { chomp; my ($k, $u) = split /\t/; $uuid{$k} = $u }
    for my $file (@files) {
      open my $f, "<", $file or next; my ($l, $no) = ("", 0);
      while (<$f>) {
        $no++; s/[\r\n]+$//; if (s/\\$//) { $l .= $_; next }
        my $r = $l . $_; $l = ""; next if $r =~ /^\s*(#|$)/;
        my (@cond, @set, %on, $odd);
        while ($r =~ /\G[\s,]*([A-Za-z_]+(?:\{[^}]*\})?)\s*(==|!=|\+=|:=|-=|=)\s*"((?:[^"\\]|\\.)*)"/gc) {
          my ($k, $o, $v) = ($1, $2, $3);
          if ($o eq "==" && $k =~ /^(RESULT|ENV\{(ID_(SERIAL|SERIAL_SHORT|SCSI_SERIAL|WWN|WWN_WITH_EXTENSION))\}|ATTRS?\{(serial|wwid)\})$/) {
            for my $n (map { norm($_) } split /\|/, $v) {
              for my $id (keys %dev) { %on = (%on, %{$dev{$id}}) if $id eq $n && $k ne "RESULT" || length $n > 7 && ($id eq $n || $id =~ /_\Q$n\E$/) }
            }
          } elsif ($k =~ /^ENV\{DM_(NAME|UUID)\}$/) {
            my $h = $1 eq "NAME" ? \%name : \%dm; push @cond, [$k, $o, $v, $h];
            if ($o eq "==") { fits($v, $h->{$_}) and $on{$_} = 1 for keys %$h }
          } elsif ($k eq "PROGRAM" || $k =~ /^IMPORT/) { }
          elsif ($o eq "==" || $o eq "!=") { push @cond, [$k, $o, $v] }
          elsif ($k =~ /^(SYMLINK|OWNER|GROUP|MODE|OPTIONS|RUN(\{\w+\})?)$/) { push @set, "$k$o\"$v\""; $odd = 1 if $v =~ /%c|\$result/ }
          elsif ($k eq "NAME") { push @set, "SYMLINK+=\"$v\"" if $v ne "" }
          else { $odd = 1 }
        }
        next if !%on || !@set; $odd = 1 if substr($r, pos($r) // 0) =~ /\S/;
        my (@parts, @whole);
        for my $k (sort keys %on) {
          my $part = $name{$k} ? $k !~ m{^mapper/} : $k =~ /^(?:[a-z]+\d+|.*\dp\d+)$/ && $k !~ m{^(?:nvme\d+n\d+|mmcblk\d+|c\d+d\d+)$}; my $ok = 0;
          # As udev meets it. A disk with several paths: as dm-N, and as each of its paths.
          my @as = ([$k, $part ? "partition" : "disk"]);
          @as = (["dm-0", "disk", 1], ["sda" . ($part && $k =~ /(\d+)$/ ? $1 : ""), $as[0][1]]) if $name{$k};
          for my $as (@as) {
            my $all = 1;
            for (@cond) {
              my ($c, $o, $v, $h) = @$_; my $is;
              if ($h) { $is = $as->[2] ? fits($v, $h->{$k} // "") : 0 } elsif ($c eq "KERNEL") { $is = fits($v, $as->[0]) } elsif ($c eq "SUBSYSTEM") { $is = fits($v, "block") }
              elsif ($c eq "ENV{DEVTYPE}") { $is = fits($v, $as->[1]) }
              elsif ($c =~ /^(ACTION|BUS|SUBSYSTEMS)$/) { next } else { $odd = 1; next }
              $all = 0 if $is != ($o eq "==");
            }
            $ok ||= $all;
          }
          push @{$part ? \@parts : \@whole}, $k if $ok;
        }
        next if !@parts && !@whole;
        (my $where = $file) =~ s{.*/}{};
        # A disk whose partitions the rule means as well is not named for itself.
        @whole = grep { (my $b = $_) =~ s{^mapper/}{}; !grep { /^\Q$b\Ep?\d+$/ } @parts } @whole;
        unshift @whole, splice @parts if $odd || grep { !$uuid{$_} } @parts;
        print "D\t$where line $no (" . join(", ", map { $name{$_} ? "mapper/$name{$_}" : $_ } @whole) . ")\n" if @whole;
        print "R\tSUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$uuid{$_}\", " . join(", ", @set, $name{$_} ? "SYMLINK+=\"mapper/$name{$_}\"" : ()) . "\n" for @parts;
      }
    }' "$d/alias" "$d/parts" "$R"/etc/udev/rules.d/*.rules > "$d/out"
  new=$(sed -n 's/^R\t//p' "$d/out" | awk '!s[$0]++'); open=$(sed -n 's/^D\t//p' "$d/out" | head -n 20 | paste -sd ';' - | sed 's/;/; /g')
  if [ -n "$new" ]; then
    { echo "# added by hcimig: the rules of this folder that know a partition by the serial number of its old disk,"; echo "# by the partition's own identity"; printf '%s\n' "$new"; } > "$d/new"
    if cp "$d/new" "$f.new" 2>/dev/null && cmp -s "$d/new" "$f.new" && mv -f "$f.new" "$f"; then
      label_like "$f" "$(ls "$R"/etc/udev/rules.d/*.rules | grep -v 99-hcimig-disks | head -n 1)"
      log "$(printf '%s\n' "$new" | wc -l) rule(s) of udev that know a partition by its old disk's serial number: written by the partition's own identity too, in /etc/udev/rules.d/99-hcimig-disks.rules"
      fact fstab disk_rules "$(printf '%s\n' "$new" | wc -l)"
    else rm -f "$f.new"; warn "/etc/udev/rules.d/99-hcimig-disks.rules could not be written: the names and owners that rules of udev give to disks by their serial number are missing on the new VM"; fi
  fi
  [ -z "$open" ] || warn "udev gives these disks their names and owners by a serial number that the new VM's disks do not have (typical for Oracle ASM): /etc/udev/rules.d, $open. Change these rules on the new VM before the database starts"
  rm -rf "$d"
}
# END diskrules -----------------------------------------------------------------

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
  local f spec uuid changed files=$2 step=$1 before after n=0 to old live only part edit
  for spec in "${!DEVMAP[@]}"; do
    uuid=$(blkid -s UUID -o value "${DEVMAP[$spec]}" 2>/dev/null)
    to=${uuid:+UUID=$uuid}; part=""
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
    if [ -z "$to" ]; then
      # An encrypted volume without a mark of its own (a swap area that gets a
      # new key at every start): crypttab can name the partition itself.
      part=$(blkid -p -s PART_ENTRY_UUID -o value "${DEVMAP[$spec]}" 2>/dev/null); [ -n "$part" ] && [ "$step" = fstab ] || continue
      grep -hs 'disk/by-partuuid' "$R"/usr/lib/udev/rules.d/*.rules "$R"/lib/udev/rules.d/*.rules | grep -qv '"gpt"' || continue
      to=/dev/disk/by-partuuid/$part
    fi
    for f in $files; do
      [ -f "$f" ] && [ ! -L "$f" ] || continue
      [ -z "$part" ] || [ "${f##*/}" = crypttab ] || continue
      # In fstab and crypttab a comment line is only a note (an installer's
      # "# / was on /dev/vda2 during installation"): it is left as it is and
      # is no change for the record (seen on the lab, Ubuntu 24.04,
      # 2026-12-06). Not so in the boot loader's files: Debian's menu.lst
      # keeps real settings in comment lines ("# kopt=root=/dev/sda1").
      live='.'; only=''; edit=edit_inplace
      case "$(basename "$f")" in fstab|crypttab) live='^[[:space:]]*[^#[:space:]]'; only='/^[[:space:]]*#/!' ;; grubenv) edit=env_inplace ;; esac
      grep "$live" "$f" | grep -q "$spec\([^0-9a-zA-Z]\|$\)" || continue
      before=$(grep "$live" "$f" | grep "$spec\([^0-9a-zA-Z]\|$\)" | head -3 | tr '\n' '|')
      $edit "$f" -e "${only}s#$spec\([^0-9a-zA-Z]\|\$\)#$to\1#g" || continue   # it said why
      after=$(grep "$live" "$f" | grep -F "$to" | head -3 | tr '\n' '|')
      log "${f#$R}: $spec -> $to"
      fact "$step" change "${f#$R}: ${before} -> ${after}"
      n=$((n+1))
    done
  done
  NAMES_CHANGED=$n
}
FSTAB_FILES() { echo "$R/etc/fstab $R/etc/crypttab"; }
# BEGIN absent --------------------------------------------------------------------
# Folders whose disk is not on this VM: it was left out of the copy, or taken out
# of the source long ago. The start waits 90 seconds for such a disk and then
# stops in the repair shell. So the line gets the option nofail here: the system
# starts, the folder is empty, and a WARN line names it; when the disk is added to
# the VM, the line works again as it is. Where the system itself cannot be without
# the folder, nothing is changed and the cutover waits for a person (FOLDERS_LOST).
# Plain names (/dev/sdb1) are not looked at: which disk they mean is asked above.
FOLDERS_LOST=""
declare -A CRYPT_IS   # name that crypttab or VDO makes under /dev/mapper -> state of what is below it
# closed_here: what is on these disks and cannot be looked into here. A name that
# is not found can be inside. (A disk of LVM that nothing is on yet holds nothing.)
closed_here() {
  local d t
  for d in $(all_blockdevs); do
    t=$(fstype_of "$d")
    [ "$t" != LVM2_member ] || [ "$(pvs --noheadings --nosuffix --units b -o pv_used "$d" 2>/dev/null | tr -d ' ')" != 0 ] || continue
    case "$t" in crypto_LUKS|BitLocker|LVM2_member|*_raid_member|zfs_member|bcache|stratis|vdo|drbd) lsblk -rpno NAME "$d" 2>/dev/null | grep -qvxF "$d" || echo "$d ($t)" ;; esac
  done
  # A volume that LVM knows and that is not open here, unless a disk of its group
  # is missing or it is never opened by itself.
  lvs --noheadings -o lv_path,lv_attr 2>/dev/null | awk 'NF == 2 && $2 !~ /^....a/ && $2 !~ /^........p/ && $2 !~ /^.........k/ { print $1 " (not active)" }'
}
# lv_state GROUP/VOLUME or GROUP-VOLUME (as in /dev/mapper, where a "-" in a name
# is doubled): here; out, when a disk of its group is missing; nothing when LVM
# does not know it.
lv_state() {
  lvs --noheadings -o vg_name,lv_name,lv_attr 2>/dev/null | awk -v n="$1" '{ v = $1; l = $2; gsub(/-/, "--", v); gsub(/-/, "--", l) }
    n == $1 "/" $2 || n == v "-" l { print ($3 ~ /^........p/ ? "out" : "here"); exit }'
}
# disk_state NAME TYPE: is what fstab calls NAME on this VM? here; out: no; open: a
# name of the old hardware that a disk here can have had; unseen, and path for the
# name of a disk with several paths: not found, and whether it can be inside
# something is not looked at. Nothing for no such name.
disk_state() {
  local s d c
  s=$(printf '%b' "${1//[\"\']/}")   # "\040" is a space in fstab, "\x20" in a name under /dev/disk
  case "$s" in
    /dev/disk/by-uuid/*) s=UUID=${s##*/} ;; /dev/disk/by-label/*) s=LABEL=${s#/dev/disk/by-label/} ;;
    /dev/disk/by-partuuid/*) s=PARTUUID=${s##*/} ;; /dev/disk/by-partlabel/*) s=PARTLABEL=${s#/dev/disk/by-partlabel/} ;;
  esac
  case "$s" in
    UUID=*|LABEL=*|PARTUUID=*|PARTLABEL=*|/dev/mapper/*|/dev/md[0-9_/]*|/dev/disk/by-id/*|/dev/disk/by-path/*) ;;
    /dev/*/*/*|/dev/cciss/*|/dev/ida/*|/dev/rd/*|/dev/block/*|/dev/loop/*) return ;;
    /dev/*/*) ;;   # /dev/GROUP/VOLUME
    *) return ;;
  esac
  d=$(resolve_spec "$s"); [ -z "$d" ] || { echo here; return; }
  case "$s" in
    UUID=*|PARTUUID=*) c=${s#*=}; for c in "${c,,}" "${c^^}"; do [ -z "$(resolve_spec "${s%%=*}=$c")" ] || { echo here; return; }; done ;;
    /dev/mapper/*) c=${s#/dev/mapper/}
      [ -z "${CRYPT_IS[$c]+x}" ] || { echo "${CRYPT_IS[$c]}"; return; }   # empty: made from a file or a plain name, which says nothing here
      c=$(lv_state "$c"); [ -z "$c" ] || { echo "$c"; return; }
      # No volume of LVM ("GROUP-VOLUME"): a disk with several paths, named by the old machine.
      sed 's/--//g' <<< "${s#/dev/mapper/}" | grep -q - || [ "$ALIASES_KNOWN" = 1 ] || { echo path; return; } ;;
    /dev/disk/*|/dev/md*) ;;
    /dev/*/*) c=$(lv_state "${s#/dev/}"); [ -z "$c" ] || { echo "$c"; return; }
      # A name that the system's own udev rules make: disk_rules looks after those.
      c=${s#/dev/}; ! grep -qsE "(SYMLINK|NAME).*[\" ]${c%%/*}/" "$R"/etc/udev/rules.d/*.rules "$R"/lib/udev/rules.d/*.rules </dev/null || return ;;
  esac
  case "$s" in
    # The image can have put a RAID set together under another name (/dev/md127).
    # One that travelled as a plain disk is said by plain_md_check.
    /dev/md*|/dev/disk/by-id/md-*) [ "$PLAIN_MD_N" = 0 ] || return; for d in $(all_blockdevs); do [ "$(fstype_of "$d")" != linux_raid_member ] || return; done ;;
    /dev/disk/by-id/dm-*|/dev/disk/by-id/lvm-*) ;;
    /dev/disk/by-id/*|/dev/disk/by-path/*)   # which disks fit: guess_aliases, or a file system on the whole disk
      c=${ALIASBAD[${s%-part*}]:-}; c=${c#fit:}
      [ "${s%-part[0-9]*}" != "$s" ] || for d in $TDISKS; do [ "$(fstype_of "$d")" != "$2" ] || c=$d; done
      [ "$ALIASES_KNOWN" = 1 ] || [ -z "$c" ] && echo out || echo open; return ;;
  esac
  echo unseen
}
# is_absent NAME TYPE [what it is not looked for in]: sets ST to here, out or open,
# or to closed, when it can be inside what CLOSED names. The disks are only looked
# at for the first name that is not found. A disk with several paths is in no
# volume of LVM; the name can be that of an encrypted one that a script opens.
is_absent() {
  local no=${3:-nothing}
  ST=$(disk_state "$1" "$2"); case "$ST" in unseen) ;; path) no="$no|LVM2_member|not active" ;; *) return 0 ;; esac
  [ -n "${CLOSED+x}" ] || CLOSED=$(closed_here)
  if grep -vE "\\(($no)\\)\$" <<< "$CLOSED" | grep -q .; then ST=closed
  elif [ "$ST" = path ]; then ST=open; else ST=out; fi
}
fix_absent() {
  local f n s mp type opts ST o=nofail pass='' lines='' swaps='' lost='' names='' below='' more u unit
  FOLDERS_LOST=""; CRYPT_IS=(); unset CLOSED
  f=$R/etc/crypttab
  if [ -f "$f" ] && [ ! -L "$f" ]; then
    while read -r n mp s opts; do   # an encrypted partition is not looked for in another one
      is_absent "$s" crypto_LUKS crypto_LUKS; CRYPT_IS[$mp]=$ST
      [ "$ST" = out ] || continue
      case ",$opts," in *,nofail,*|*,noauto,*) continue ;; esac
      lines="$lines $n"; names="$names${names:+, }$mp ($s)"
    done < <(awk '!/^[[:space:]]*(#|$)/ && NF > 1 {print NR, $1, $2, ($4 == "" ? "-" : $4)}' "$f")
    if [ -n "$lines" ]; then
      set --; for n in $lines; do set -- "$@" -e "${n}s/^([[:space:]]*[^[:space:]]+[[:space:]]+[^[:space:]]+)[[:space:]]*\$/\\1 none/" -e "${n}s/^(([[:space:]]*[^[:space:]]+){3})[[:space:]]*\$/\\1 nofail/;t" -e "${n}s/^(([[:space:]]*[^[:space:]]+[[:space:]]+){3}[^[:space:]]+)/\\1,nofail/"; done
      edit_inplace "$f" -E "$@" && { log "crypttab: no disk of this VM has $names: the option nofail was added, the start does not wait for it"; fact fstab change "/etc/crypttab: nofail added for $names"; }
    fi
  fi
  # A volume of VDO (RHEL 7 and 8) is made at the start from what VDO's own file
  # names: LVM's volume is found there as before, a disk by a name of the old
  # hardware is not.
  while read -r mp s; do
    case "$s" in /dev/disk/by-id/dm-*|/dev/disk/by-id/md-*) ;; /dev/disk/by-id/*|/dev/disk/by-path/*) continue ;; esac
    is_absent "$s" vdo; CRYPT_IS[$mp]=$ST
  done < <(awk '$2 == "!VDOService" {n = $1; gsub(/["\047]|:$/, "", n)} $1 == "device:" && n != "" {print n, $2; n = ""}' "$R/etc/vdoconf.yml" 2>/dev/null)
  f=$R/etc/fstab; lines=""; names=""
  [ -f "$f" ] && [ ! -L "$f" ] || f=/dev/null
  if [ -f "$R/sbin/init" ] && [ ! -L "$R/sbin/init" ]; then   # not systemd
    # Upstart's mountall has a word of its own. A check of the file systems that
    # does not know nofail stops the start: then the line is not checked first.
    if [ -e "$R/sbin/mountall" ]; then ! grep -qs nobootwait "$R/sbin/mountall" || o=nobootwait,nofail
    elif ! grep -qs nofail "$R/sbin/fsck"; then pass=0; fi
  fi
  while read -r n s mp type opts; do
    case ",$opts," in *,nofail,*|*,noauto,*|*,nobootwait,*|*,_netdev,*|*systemd.automount*) continue ;; esac
    case "$type" in ext[234]|ext4dev|xfs|btrfs|jfs|reiserfs|f2fs|nilfs2|vfat|msdos|exfat|ntfs*|swap|auto) ;; *) continue ;; esac
    [ "$mp" != / ] || continue
    is_absent "$s" "$type"; mp=${mp%/}
    case "$type|$ST|$mp" in
      swap*"|out|"*) swaps="$swaps${swaps:+, }$s"; lines="$lines $n" ;;
      swap*) ;;
      *"|out|/boot"|*"|out|/boot/efi"|*"|out|/efi"|*"|out|/usr"|*"|out|/var") FOLDERS_LOST="$FOLDERS_LOST${FOLDERS_LOST:+, }$mp ($s)" ;;
      *"|out|"*) lost="$lost $mp"; names="$names${names:+, }$mp ($s)"; lines="$lines $n" ;;
      *"|open|"*) NAMES_OPEN="$NAMES_OPEN${NAMES_OPEN:+, }$s ($mp)"
        warn "fstab names $s for $mp, a name of the old hardware, and which disk of this VM that is cannot be told: the line is as it was. Write the UUID of the file system there on the source (or, when its disk was left out of the copy, the option nofail), then cut over again" ;;
      *"|closed|"*) warn "fstab mounts $s at $mp, and no file system seen here has that name. It can be inside $(paste -sd, - <<< "$CLOSED" | sed 's/,/, /g'), which is not opened here: then nothing is to be done. If it is on a disk that was left out of the copy, the new VM stops in its repair shell: give the line the option nofail on the source, then cut over again" ;;
    esac
  done < <(awk '!/^[[:space:]]*(#|$)/ && NF > 2 {print NR, $1, $2, $3, ($4 == "" ? "-" : $4)}' "$f")
  # What is mounted below such a folder, or from it (a bind, an image file), fails
  # with it and stops the start as well.
  more=1
  while [ -n "$lost" ] && [ -n "$more" ]; do
    more=""
    while read -r n s mp opts; do
      case " $lines " in *" $n "*) continue ;; esac
      case ",$opts," in *,nofail,*|*,noauto,*|*,nobootwait,*|*,_netdev,*) continue ;; esac
      for u in $lost; do
        case "$mp/|$s/" in "$u/"*"|"*|*"|$u/"*) lines="$lines $n"; lost="$lost $mp"; below="$below${below:+, }$mp"; more=1; break ;; esac
      done
    done < <(awk '!/^[[:space:]]*(#|$)/ && NF > 2 {print NR, $1, $2, ($4 == "" ? "-" : $4)}' "$f")
  done
  if [ -n "$lines" ]; then
    set --; for n in $lines; do set -- "$@" -e "${n}s/^(([[:space:]]*[^[:space:]]+){3})[[:space:]]*\$/\\1 defaults/" -e "${n}s/^(([[:space:]]*[^[:space:]]+[[:space:]]+){3}[^[:space:]]+)/\\1,$o/" ${pass:+-e "${n}s/^(([[:space:]]*[^[:space:]]+[[:space:]]+){5})[0-9]+/\\1$pass/"}; done
    if edit_inplace "$f" -E "$@"; then
      fact fstab change "/etc/fstab: $o added for $names${below:+, $below}${swaps:+${names:+, }swap $swaps}"
      [ -z "$swaps" ] || log "fstab: no disk of this VM has the swap area $swaps: the option $o was added, the start does not wait for it"
      [ -z "$names" ] || warn "no disk of this VM has what fstab mounts at $names: the disk was left out of the copy, or the source had it no longer. So that the new VM starts without it, the option $o was added to the line on the new VM. The folder is empty there${below:+, and what belongs below it or comes from it is not mounted either ($below)}: see to it that no service works in it before its disk is added"
    else FOLDERS_LOST="$FOLDERS_LOST${FOLDERS_LOST:+${names:+, }}$names"; fi
  fi
  # Mount units: only one that the start requires stops it.
  for u in "$R"/etc/systemd/system/*.mount; do
    [ -f "$u" ] && [ ! -L "$u" ] || continue
    unit=${u##*/}; find "$R/etc/systemd/system" -path "*.wants/$unit" -o -path "*.requires/$unit" 2>/dev/null | grep -q . || continue
    s=$(sed -n 's/^What=[[:space:]]*//p' "$u" | tail -n 1); mp=$(sed -n 's/^Where=[[:space:]]*//p' "$u" | tail -n 1); type=$(sed -n 's/^Type=[[:space:]]*//p' "$u" | tail -n 1)
    is_absent "$s" "$type"; [ "$ST" = out ] || continue
    n=$R/etc/systemd/system/local-fs.target
    if [ -L "$n.requires/$unit" ]; then
      mkdir -p "$n.wants" && mv "$n.requires/$unit" "$n.wants/$unit" && fact fstab change "/etc/systemd/system/local-fs.target.requires/$unit moved to local-fs.target.wants" || { FOLDERS_LOST="$FOLDERS_LOST${FOLDERS_LOST:+, }$mp ($s)"; continue; }
    fi
    warn "no disk of this VM has $s, which the unit $unit mounts at $mp: the disk was left out of the copy, or the source had it no longer. The new VM starts without it, and the folder is empty there: see to it that no service works in it before its disk is added"
  done
  [ -z "$FOLDERS_LOST" ] || warn "the system needs folders that no disk of this VM has: $FOLDERS_LOST. The new VM would stop in its repair shell. Copy that disk too (Disks to copy), or correct fstab on the source, then cut over again"
  return 0
}
# END absent ----------------------------------------------------------------------
BOOT_FILES() {
  echo "$R/etc/default/grub $R/etc/kernel/cmdline"
  ls "$R"/boot/grub/grub.conf "$R"/boot/grub/menu.lst "$R"/boot/grub/grub.cfg "$R"/boot/grub2/grub.cfg \
     "$R"/boot/efi/EFI/*/grub.cfg "$R"/boot/efi/EFI/*/grub.conf "$R"/efi/EFI/*/grub.cfg "$R"/boot/loader/entries/*.conf \
     "$R"/boot/efi/loader/entries/*.conf "$R"/efi/loader/entries/*.conf "$R"/boot/extlinux/extlinux.conf "$R"/boot/extlinux.conf \
     "$R"/boot/grub2/grubenv "$R"/boot/efi/EFI/*/grubenv "$R"/etc/sysconfig/grub 2>/dev/null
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

# What this system's own network settings ask of a wired card, one entry a
# line: FILE|NAME|MAC|DRIVER. NAME is the name the card must have, or patterns
# for it ("ens*"); MAC its address, in small letters; DRIVER its driver, or
# "path:..." for its place in the old machine. What an entry does not ask for
# is empty. The readers add a fifth: how the DHCP server knows this machine by
# this entry (card, id or same: nic_leases), empty when it does not ask one for
# an IPv4 address. This is the truth about names when the source was read from
# outside: a VM read through its platform reports labels ("Network adapter 1",
# "nic0", "net0"), a machine started from the boot image the image's names.
#
# In netplan the word above an entry is the card's name only when the entry
# has no "match:"; with one it is a free label ("nics", "id0", "all-en"), and
# a card with that name fits no entry at all.
#
# ini_get FILE SECTION KEY: the values of a key, in one line.
ini_get() {
  awk -v s="[$2]" -v k="$3" '
    { sub(/\r$/, "") }
    /^[[:space:]]*\[/ { t = $0; gsub(/[[:space:]]/, "", t); on = (t == s); next }
    on && /^[[:space:]]*[A-Za-z]/ && index($0, "=") {
      t = $0; sub(/=.*/, "", t); gsub(/[[:space:]]/, "", t); if (t != k) next
      t = $0; sub(/^[^=]*=[[:space:]]*/, "", t); sub(/[[:space:]]*$/, "", t); v = (t == "") ? "" : v (v != "" ? " " : "") t
    }
    END { print v }' "$1" 2>/dev/null
}
# fits VALUE LIST: does the value fit a list of patterns ("ens* eth0"), read as
# systemd reads it: a "!" before the list turns it round.
fits() {
  local v=$1 l=$2 no=1 p rc glob=1
  case "$l" in '!'*) l=${l#!}; no=0 ;; esac
  case $- in *f*) glob=0 ;; esac
  rc=$no; set -f
  [ -z "$v" ] || for p in $l; do case "$v" in $p) rc=$((1 - no)); break ;; esac; done
  [ "$glob" = 0 ] || set +f
  return $rc
}
# netplan_lines FILE...: netplan's YAML with one key in each line, also where
# it is written in braces on one line; before each file a line "=FILE".
netplan_lines() {
  awk '
    function out() { sub(/^[[:space:]]+/, "", tok); sub(/[[:space:]]+$/, "", tok); if (tok != "") print substr(pad, 1, ind + depth) tok; tok = "" }
    BEGIN { pad = "                                                                                                                                " }
    FNR == 1 { out(); depth = 0; sq = 0; print "=" FILENAME }
    {
      q = ""; if (depth == 0 && sq == 0) { match($0, /^ */); ind = RLENGTH }
      for (i = 1; i <= length($0); i++) {
        c = substr($0, i, 1)
        if (q != "") { tok = tok c; if (c == q) q = ""; continue }
        if (c == "\"" || c == "\047") { q = c; tok = tok c; continue }
        if (c == "#" && (i == 1 || substr($0, i - 1, 1) ~ /[[:space:]]/)) break
        if (c == "[") sq++
        if (c == "]" && sq > 0) sq--
        if (sq == 0 && c == "{") { out(); depth++; continue }
        if (sq == 0 && depth > 0 && c == ",") { out(); continue }
        if (sq == 0 && depth > 0 && c == "}") { out(); depth--; continue }
        tok = tok c
      }
      if (depth == 0 && sq == 0) out(); else tok = tok " "
    }
    END { out() }' "$@"
}
netplan_rules() {
  set -- "$R"/etc/netplan/*.yaml; [ -f "$1" ] || return 0
  # An entry can be spread over several files: they are put together by its label.
  netplan_lines "$@" | awk -v cut="${#R}" -v nm="$(nm_knows "")" '
    function val(s) { sub(/^[^:]*:/, "", s); return words(s) }
    function words(s) { gsub(/[]["\047,]/, " ", s); gsub(/[[:space:]]+/, " ", s); sub(/^ /, "", s); sub(/ $/, "", s); return s }
    # systemd-networkd asks, unless the file, its cards or this one say NetworkManager.
    function how(id, r) { r = (id in rend) ? rend[id] : cards != "" ? cards : all_; return !dhcp[id] ? "" : r == "NetworkManager" ? nm : cid[id] == "mac" ? "card" : "id" }
    /^=/ { file = substr($0, 2 + cut); eth = 0; topi = -1; next }
    { match($0, /^ */); i = RLENGTH; k = substr($0, i + 1) }
    k == "network:" { topi = -2; next }
    topi == -2 { topi = i }
    i == topi && k ~ /^renderer:/ { all_ = val(k); next }
    eth && i <= ethi { eth = 0 }
    !eth { if (k == "ethernets:") { eth = 1; ethi = i; keyi = -1; m = 0 } next }
    keyi < 0 { keyi = i }
    i == keyi && k ~ /^renderer:/ { cards = val(k); next }
    i == keyi { id = k; sub(/:.*/, "", id); gsub(/["\047]/, "", id); if (!(id in at)) { all[++n] = id; at[id] = file } m = 0; next }
    m && i <= mi { m = 0 }
    k ~ /^set-name:/ { set[id] = val(k); next }
    k ~ /^renderer:/ { rend[id] = val(k); next }
    k ~ /^dhcp4:/ { dhcp[id] = (tolower(val(k)) ~ /^(true|yes|on|y)$/); next }
    k ~ /^dhcp-identifier:/ { cid[id] = val(k); next }
    k ~ /^match:/ { has[id] = 1; at[id] = file; m = 1; mi = i; list = 0; next }
    !m { next }
    k ~ /^name:/ { name[id] = val(k) }
    k ~ /^macaddress:/ { mac[id] = tolower(val(k)) }
    list && k ~ /^- / { drv[id] = drv[id] (drv[id] != "" ? " " : "") words(substr(k, 3)); next }
    { list = 0 }
    k ~ /^driver:/ { drv[id] = val(k); list = 1 }
    END { for (j = 1; j <= n; j++) { id = all[j]; print at[id] "|" (set[id] != "" ? set[id] : (id in has) ? name[id] : id) "|" mac[id] "|" drv[id] "|" how(id) } }'
}
ifcfg_rules() {
  local f n m
  ifcfg_get() { sed -n "s/^[[:space:]]*$1=//p" "$f" | tr -d "\"' " | tail -n 1; }
  for f in "$R"/etc/sysconfig/network-scripts/ifcfg-* "$R"/etc/sysconfig/network/ifcfg-*; do
    [ -f "$f" ] || continue
    # (ifcfg-eth0-range0: more addresses for eth0, no card.)
    case "$f" in *.bak|*.orig|*.rpmsave|*.rpmnew|*~|*-range[0-9]*) continue ;; esac
    # A team is no card, its ports are ("TeamPort").
    case "$(ifcfg_get TYPE) $(ifcfg_get DEVICETYPE) $(ifcfg_get VLAN)" in *TeamPort*) ;; *[Bb]ond*|*[Bb]ridge*|*[Tt]eam*|*[Vv]lan*|*[Ww]ireless*|*" yes") continue ;; esac
    n=$(ifcfg_get DEVICE); m=$(ifcfg_get HWADDR | tr A-Z a-z)
    if [ -z "$n" ]; then
      n=${f##*/ifcfg-}
      case "$f:$n" in
        # SUSE 9 and 10 name the file after the card's address or place.
        *-id-??:??:??:??:??:??) m=$(printf '%s' "${n##*-id-}" | tr A-Z a-z); n="" ;;
        *-bus-*) echo "${f#"$R"}|||path:${n##*-bus-}|$(ifcfg_knows "")"; continue ;;
        # Red Hat: a profile without DEVICE is for the card with that address,
        # or for any; the file's name is only the profile's.
        */network-scripts/*:eth[0-9]*|*/network-scripts/*:en[sopx][0-9a-f]*|*/network-scripts/*:em[0-9]*|*/network-scripts/*:p[0-9]*) ;;
        */network-scripts/*) n="" ;;
      esac
    fi
    echo "${f#"$R"}|$n|$m||$(ifcfg_knows "$n")"
  done
}
# ifcfg_knows NAME: for the file ifcfg_rules reads. SUSE's wicked has changed
# its own default from the card's address to an identifier it keeps by the
# card's name (/var/lib/wicked); which one it sends is in its last lease.
ifcfg_knows() {
  local id="" c
  case "$(ifcfg_get BOOTPROTO | tr A-Z a-z)" in dhcp6*) return 0 ;; dhcp*|bootp) ;; *) return 0 ;; esac
  case "$f" in
    */network-scripts/*) nm_knows "$(ifcfg_get DHCP_CLIENT_ID)" ;;
    *)
      id=$(ifcfg_get DHCLIENT_CLIENT_ID)$(f="$R/etc/sysconfig/network/dhcp"; ifcfg_get DHCLIENT_CLIENT_ID)
      c=$(sed -n 's/.*<client-id>\(..\).*/\1/p' "$R/var/lib/wicked/lease-$1-dhcp-ipv4.xml" | head -n 1)
      if [ -n "$id" ]; then echo same
      elif [ ! -d "$R/var/lib/wicked" ] || [ "$c" = 01 ]; then echo card
      elif [ "$c" = ff ]; then echo same
      else echo id; fi ;;
  esac
}
# nm_knows ID: the same for NetworkManager (ID: "dhcp-client-id" of a profile),
# which sends the card's address unless it is told otherwise there, for all
# connections, or in the settings of dhclient, which some releases start.
nm_knows() {
  local id=$1
  [ -n "$id" ] || id=$(cat "$R"/usr/lib/NetworkManager/conf.d/*.conf "$R"/etc/NetworkManager/NetworkManager.conf "$R"/etc/NetworkManager/conf.d/*.conf | sed -n 's/^[[:space:]]*ipv4\.dhcp-client-id[[:space:]]*=[[:space:]]*//p' | tail -n 1)
  case "$id" in "") dhclient_knows ;; mac|perm-mac|none) echo card ;; *) echo same ;; esac
}
dhclient_knows() {
  if cat "$R"/etc/dhcp/dhclient*.conf "$R"/etc/dhclient*.conf | grep -v '^[[:space:]]*#' | grep -E 'send[[:space:]]+dhcp-client-identifier' | grep -Eqv '=[[:space:]]*hardware'; then echo same; else echo card; fi
}
nm_rules() { # FOLDER
  local f n m w
  for f in "$1"/*; do
    [ -f "$f" ] && grep -Eq '^type=(ethernet|802-3-ethernet)[[:space:]]*$' "$f" || continue
    n=$(ini_get "$f" connection interface-name); [ -n "$n" ] || n=$(ini_get "$f" match interface-name | tr ';|&' '   ')
    m=$(ini_get "$f" ethernet mac-address)$(ini_get "$f" 802-3-ethernet mac-address)
    w=""; case "$(ini_get "$f" ipv4 method)" in auto) w=$(nm_knows "$(ini_get "$f" ipv4 dhcp-client-id)") ;; esac
    echo "${f#"$R"}|$n|$(printf '%s' "$m" | tr A-Z a-z)|$(ini_get "$f" match driver | tr ';' ' ')|$w"
  done
}
ifupdown_rules() {
  local f
  for f in "$R"/etc/network/interfaces "$R"/etc/network/interfaces.d/*; do
    [ -f "$f" ] || continue
    # A bridge, a bond or a VLAN is no card, whatever it is called (vmbr0). A
    # member of a bond is one, and Debian has it repeat the mode of the bond.
    awk -v f="${f#"$R"}" -v dhclient="$(dhclient_knows)" '
      function flush() { if (cur != "" && (member || !other)) print f "|" cur "|||" how; cur = how = ""; member = other = 0 }
      $1 == "iface" { flush(); if ($3 ~ /^inet6?$/ && $4 != "loopback") cur = $2; if ($3 == "inet" && $4 == "dhcp") how = dhclient; next }
      $1 == "client" && how != "" { how = "same" }
      $1 ~ /^(auto|allow-.*|mapping|source.*)$/ { flush(); next }
      $1 ~ /^bond[-_]master$/ { member = 1 }
      $1 ~ /^(bridge[-_](ports|stp|fd)|bond[-_](slaves|mode)|vlan[-_]raw[-_]device|ovs_type)$/ { other = 1 }
      END { flush() }' "$f"
  done | sort -u
}
networkd_rules() { # FOLDER...: of two files with one name the one in the first folder counts, as for systemd
  local d f t w
  for d in "$@"; do ls "$d"/*.network 2>/dev/null; done | awk -F/ '!s[$NF]++' | while IFS= read -r f; do
    [ -s "$f" ] || continue   # empty, or a link to /dev/null: switched off
    t=$(ini_get "$f" Match Type); [ -z "$t" ] || fits ether "$t" || continue
    t=$(ini_get "$f" Match Kind); [ -z "$t" ] || fits "" "$t" || continue
    # For containers, wireless cards, or cards systemd is to leave alone.
    [ -z "$(ini_get "$f" Match Virtualization)$(ini_get "$f" Match WLANInterfaceType)$(ini_get "$f" Match SSID)" ] || continue
    case "$(ini_get "$f" Link Unmanaged)" in yes|true|on|1) continue ;; esac
    w=""; case "$(ini_get "$f" Network DHCP | tr A-Z a-z)" in yes|true|on|1|y|both|ipv4|v4)
      w=id; case "$(ini_get "$f" DHCPv4 ClientIdentifier)$(ini_get "$f" DHCP ClientIdentifier)" in mac) w=card ;; esac ;; esac
    t=$(ini_get "$f" Match Path)
    d=$(ini_get "$f" Match PermanentMACAddress); [ -n "$d" ] || d=$(ini_get "$f" Match MACAddress)
    echo "${f#"$R"}|$(ini_get "$f" Match Name)|$(printf '%s' "$d" | tr A-Z a-z)|${t:+path:$t}$([ -n "$t" ] || ini_get "$f" Match Driver)|$w"
  done
}
networkd_on() { local l; for l in "$R"/etc/systemd/system/*.wants/systemd-networkd.service "$R"/usr/lib/systemd/system/*.wants/systemd-networkd.service; do [ -L "$l" ] || [ -e "$l" ] && return 0; done; return 1; }
# card_rules [DIR] [how]: all of them. With DIR (netplan_made) what the system's
# own netplan makes of its files is read instead of these. With "how" the fifth
# word of an entry is there too.
card_rules() {
  {
    if [ -n "${1:-}" ]; then networkd_rules "$1/run/systemd/network"; nm_rules "$1/run/NetworkManager/system-connections"; else netplan_rules; fi
    ifcfg_rules; nm_rules "$R/etc/NetworkManager/system-connections"; ifupdown_rules
    if networkd_on; then networkd_rules "$R/etc/systemd/network" "$R/usr/lib/systemd/network" "$R/lib/systemd/network"; else networkd_rules "$R/etc/systemd/network"; fi
  } 2>/dev/null | tr -d '\r' | awk -F'|' -v how="${2:-}" '
    $2 != "" && $2 !~ /[] *?[!]/ && ($2 !~ /^[A-Za-z][A-Za-z0-9_-]*$/ || length($2) > 15 ||
      $2 ~ /^(lo$|bond|br|team|vlan|virbr|docker|veth|tun|tap|wl|ww|dummy|ib|sit|gre|wg|vnet|ovs)/) { next }
    { l = $1 "|" $2 "|" $3 "|" $4 (how != "" ? "|" $5 : "") } !s[l]++ { print l }' | sort -t'|' -s -k2,2V
}
# The names these settings give their wired cards, in natural order (ens160
# before ens192, eth0 before eth1).
guest_nic_names() { card_rules | awk -F'|' '$2 != "" && $2 !~ /[] *?[!]/ && !s[$2]++ { print $2 }'; }
# The hardware address they tie a name to; nothing when none does.
guest_mac_for() { card_rules | awk -F'|' -v n="$1" '$2 == n && $3 ~ /^([0-9a-f][0-9a-f]:)+[0-9a-f][0-9a-f]$/ { print $3; exit }'; } # NAME
# The name that this system's udev gives the card with one of these addresses:
# systemd's .link files, the lists of older systems, and the rule of hcimig
# itself (this script can run again on the same disks).
udev_name_for() { # MAC...
  local f m a
  for a in "$@"; do
    for f in "$R"/etc/systemd/network/*.link; do
      [ -s "$f" ] || continue
      m="$(ini_get "$f" Match PermanentMACAddress) $(ini_get "$f" Match MACAddress)"
      fits "$a" "$(printf '%s' "$m" | tr A-Z a-z)" && ini_get "$f" Link Name
    done
    for f in 70-persistent-net.rules 30-net_persistent_names.rules 70-hcimig-net.rules; do
      grep -i "^[^#]*\"$a\"" "$R/etc/udev/rules.d/$f" | sed -n -e 's/.*NAME="\([^"%]*\)".*/\1/p' -e 's/.*rename_netiface %k \([^" ]*\)".*/\1/p'
    done
  done 2>/dev/null | grep -E '^[A-Za-z][A-Za-z0-9_-]{0,14}$' | tail -n 1
}
# fitting_name PATTERNS TAKEN [REPORTED]: a name for a card whose settings only
# give a pattern ("ens*"), which is not one of TAKEN. First the reported one,
# then one that something else in this system's /etc uses (a firewall,
# keepalived), which then goes on working; else a usual one, else the pattern
# with a number in place of its star.
fitting_name() ( # in a subshell, for set -f
  set -f
  try() { printf '%s' "$1" | grep -Eq '^[A-Za-z][A-Za-z0-9_-]{0,14}$' && fits "$1" "$pat" && case "$taken" in *" $1 "*) return 1 ;; esac; }
  pat=$1 taken=$2
  for n in ${3:-} $(printf '%s\n' $pat | grep -v '[]*?[!]'); do try "$n" && { echo "$n"; return 0; }; done
  used=$(timeout 20 grep -rIhsE '(eth|ens|eno|em|enp[0-9]+s)[0-9]' "$R/etc" | grep -vE '^[[:space:]]*[#;]' | grep -owE '(eth|ens|eno|em)[0-9]{1,3}|enp[0-9]{1,3}s[0-9]{1,3}(f[0-9]{1,2})?' | sort -uV)
  for n in $used $(seq -f 'ens%g' 192 207) $(seq -f 'eth%g' 0 15) $(seq -f 'eno%g' 1 16) $(seq -f 'enp%gs0' 1 16); do
    try "$n" && { echo "$n"; return 0; }
  done
  for p in $pat; do
    for n in $(seq 0 15); do n=$(printf '%s' "$p" | sed -E "s/\[!?(.)[^]]*\]/\1/g; s/[*?]/$n/; s/\*//g; s/\?/0/g"); try "$n" && { echo "$n"; return 0; }; done
  done
  return 1
)
# card_driver MAC PLACE: the driver of this VM's card at the first start of the
# copied system (PLACE: its line in local_macs, where no card has the address yet).
card_driver() {
  local fm ids; fm=$(nic_final_model)
  case "$fm" in virtio) echo virtio_net; return ;; e1000) echo e1000; return ;; rtl8139) ids=$(nic_model_ids "$fm") ;; esac
  [ -n "${ids:-}" ] || ids=$(local_nic_id "$1"); [ -n "$ids" ] || ids=$(local_nic_id "$(local_macs | sed -n "${2}p")")
  case "$ids" in "") ;; 1af4*) echo virtio_net ;; *) guest_driver_for $ids ;; esac
}
# card_fits NAME MAC DRIVER, ENTRY-NAME ENTRY-MAC ENTRY-DRIVER: is this entry
# for this card? An empty DRIVER is not known: nothing speaks against it.
card_fits() {
  { [ -z "$4" ] || fits "$1" "$4"; } && { [ -z "$5" ] || fits "$2" "$5"; } &&
    case "$6" in "") ;; path:*) false ;; *) [ -z "$3" ] || fits "$3" "$6" ;; esac
}
# new_driver FILE OLD NEW: the entry of this file that asks for a card by the
# old card's driver asks for the new card's. A file of the distribution stays
# as it is: its copy in /etc counts instead, without the size of packets, which
# was the old network's (9001 bytes on Amazon's).
new_driver() {
  local f=$R$1 to="/etc/systemd/network/${1##*/}" o t; o=$(printf '%s' "${2%% *}" | sed 's/[^A-Za-z0-9_-]/\\&/g')
  case "$1" in
    /etc/netplan/*) edit_inplace "$f" -E -e "s/(driver:[[:space:]]*\[?[[:space:]]*[\"']?)$o([\"',}[:space:]]|\]|\$)/\1$3\2/" -e "/driver:[[:space:]]*\$/{n;s/^([[:space:]]*-[[:space:]]*[\"']?)$o/\1$3/}" ;;
    /etc/systemd/network/*) edit_inplace "$f" -E "s/^([[:space:]]*Driver[[:space:]]*=[[:space:]]*).*/\1$3/" ;;
    /etc/NetworkManager/*) edit_inplace "$f" -E "s/^([[:space:]]*driver[[:space:]]*=[[:space:]]*).*/\1$3;/" ;;
    *.network)
      t=$(mktemp); mkdir -p "$R/etc/systemd/network" && : > "$R$to" || { rm -f "$t"; return 2; }
      { echo "# written by hcimig: $1 for the network card of the new VM"; sed -E -e "s/^([[:space:]]*Driver[[:space:]]*=[[:space:]]*).*/\1$3/" -e 's/^[[:space:]]*MTUBytes[[:space:]]*=/#&/' "$f"; } > "$t"
      if put_text "$t" "$R$to"; then chmod 644 "$R$to"; label_like "$R$to" "$R/etc/systemd/network"; else rm -f "$R$to"; fi
      rm -f "$t"; [ -s "$R$to" ] && [ -f "$R$to" ] ;;
    *) return 1 ;;
  esac
}
# netplan_made: this system's own netplan writes, from a copy of its files, what
# it would write at the start; the folder is in NETPLAN_MADE. Status 1: there is
# none, or it does not run here; 2: it refuses the files (NETPLAN_SAID).
# "configure" is the part that writes them since netplan 1.2.
NETPLAN_MADE=""; NETPLAN_SAID=""
netplan_made() {
  local d=/run/hcimig-netplan g p="" l rc
  [ -d "$R/run" ] && ls "$R"/etc/netplan/*.yaml >/dev/null 2>&1 || return 1
  for g in /usr/libexec/netplan/configure /usr/libexec/netplan/generate /usr/lib/netplan/generate /lib/netplan/generate; do [ -x "$R$g" ] && { p=$g; break; }; done
  [ -n "$p" ] || return 1
  rm -rf "$R$d"
  for l in etc/netplan usr/lib/netplan lib/netplan; do
    ls "$R/$l"/*.yaml >/dev/null 2>&1 || continue
    mkdir -p "$R$d/$l" && cp "$R/$l"/*.yaml "$R$d/$l/" && chmod 600 "$R$d/$l"/*.yaml || return 1
  done 2>/dev/null
  [ -n "$GUEST_ISO" ] || guest_run_probe >/dev/null   # here, for what it finds to be kept
  NETPLAN_SAID=$(guest_run 60 "$p" --root-dir "$d" 2>&1); rc=$?
  [ "$rc" != 0 ] || { NETPLAN_MADE=$R$d; return 0; }
  rm -rf "$R$d"
  # It can also fail for a reason of its own here; that says nothing of the files.
  printf '%s' "$NETPLAN_SAID" | grep -qiE 'error in network definition|invalid yaml' && return 2
  return 1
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
      { print }' "$f" > "$t" && put_text "$t" "$f"; then KUDZU_MACS="$KUDZU_MACS $new"; KUDZU_DONE=$((KUDZU_DONE+1)); else rm -f "$t"; return 0; fi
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
        END { flush() }' "$f" > "$t" && put_text "$t" "$f"; then
      log "/etc/sysconfig/hwconf: $n network card record(s) of cards this VM does not have taken out (kudzu would take their settings away at the first start)"
    else n=0; fi
    rm -f "$t"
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
# name_cards: what the cards of CARD_NAME are called in the copied system. The
# agent in a running system reports the names they have: they are kept. For a
# source read from outside the system's own settings say it: the entry for the
# old card's address, else the next one; where they give a pattern, a name that
# fits it. A card no entry gives a name to gets none: the system names it.
CARD_NAME=(); CARD_OLD=(); CARD_NEW=(); CARD_DRV=()
name_cards() { # RULES HOW: "image" (its cards are not known), "boot" (started from the boot image), "platform" or "inside"
  local f n m d i k hit name taken=" " rn=() rm=() used=() said=() from
  [ -z "$1" ] || while IFS='|' read -r f n m d; do rn+=("$n"); rm+=("$m"); used+=(""); done <<< "$1"
  nc_pattern() { case "$1" in *[]\ \*\?\[!]*) return 0 ;; esac; return 1; }
  nc_outside() { [ "$2" != inside ] || ! printf '%s' "${CARD_NAME[$1]}" | grep -Eq '^[A-Za-z][A-Za-z0-9_.-]{0,14}$'; }
  nc_give() { # CARD ENTRY
    local e
    said[$1]=1; name=${rn[$2]}; [ -n "${CARD_OLD[$1]}" ] || CARD_OLD[$1]=${rm[$2]}
    # An entry without a name: nothing speaks against the one the boot image saw.
    [ -n "$name" ] || [ "$3" != boot ] || name=${CARD_NAME[$1]}
    if nc_pattern "$name"; then
      from=; [ "$3" != boot ] || from=${CARD_NAME[$1]}
      name=$(fitting_name "${rn[$2]}" "$taken" "$from") || name=""
      [ -z "$name" ] || { f="card $(($1+1)) gets the name \"$name\": the network settings of this system are for cards called \"${rn[$2]}\""; log "NICs: $f"; fact nics name "$f"; }
    else
      used[$2]=1
      if [ "$3" = image ]; then f="card $(($1+1)) of this VM takes the name \"$name\" from the network settings of the system (the source reported no network cards)"
      else f="card $(($1+1)) is \"$name\" in this system's own network settings (the source reported \"${CARD_NAME[$1]}\")"; fi
      [ -z "$name" ] || [ "$name" = "${CARD_NAME[$1]}" ] || { log "NICs: $f"; fact nics name "$f"; }
    fi
    CARD_NAME[$1]=$name; taken="$taken$name "
    # Other files can speak of the same card (a second profile, what an upgrade
    # left behind): its name is not there for the next one.
    [ -z "$name" ] || for e in "${!rn[@]}"; do [ "${rn[$e]}" != "$name" ] || used[$e]=1; done
  }
  # The cards that are known: by the address, or by the name reported.
  for i in "${!CARD_NAME[@]}"; do
    nc_outside "$i" "$2" || { taken="$taken${CARD_NAME[$i]} "; for k in "${!rn[@]}"; do [ "${rn[$k]}" != "${CARD_NAME[$i]}" ] || used[$k]=1; done; continue; }
    hit=""
    # (Its new address stands there when this script ran on these disks before.)
    for k in "${!rn[@]}"; do [ -z "${used[$k]}" ] && { fits "${CARD_OLD[$i]}" "${rm[$k]}" || fits "${CARD_NEW[$i]}" "${rm[$k]}"; } && { hit=$k; break; }; done
    if [ -z "$hit" ] && n=$(udev_name_for ${CARD_OLD[$i]} ${CARD_NEW[$i]}) && [ -n "$n" ]; then
      # Only where the settings go by that name, or by none: a list can be
      # left over from a release that named its cards otherwise.
      name=""; hit=none
      for k in "${!rn[@]}"; do
        [ -n "${rn[$k]}" ] || continue; name=1
        fits "$n" "${rn[$k]}" && [ -z "${used[$k]}" ] || continue
        hit=""; nc_pattern "${rn[$k]}" || used[$k]=1
      done
      if [ "$hit" = none ] && [ -n "$name" ]; then hit=""
      else rn+=("$n"); rm+=(""); used+=(""); hit=$((${#rn[@]} - 1)); fi
    fi
    [ -n "$hit" ] || for k in "${!rn[@]}"; do [ -n "${rn[$k]}" ] && [ "${rn[$k]}" = "${CARD_NAME[$i]}" ] && [ -z "${used[$k]}" ] && { hit=$k; break; }; done
    [ -z "$hit" ] || nc_give "$i" "$hit" "$2"
  done
  # The others, in order: a name; an entry that only has an address (an image's
  # card); a pattern, which can be for several cards; and last a name that is
  # tied to an address this machine did not have.
  for i in "${!CARD_NAME[@]}"; do
    [ -z "${said[$i]:-}" ] && nc_outside "$i" "$2" || continue
    hit=""
    for f in plain address pattern other; do
      for k in "${!rn[@]}"; do
        n=${rn[$k]}; m=${rm[$k]}; [ -z "${used[$k]}" ] || continue
        # An entry for the address of another card of the source is that one's.
        case " ${CARD_OLD[*]} " in *" ${m:-none} "*) continue ;; esac
        case "$f" in
          plain) [ -n "$n" ] && ! nc_pattern "$n" && { [ -z "$m" ] || [ -z "${CARD_OLD[$i]}" ]; } ;;
          address) [ -z "$n" ] && [ -n "$m" ] && [ -z "${CARD_OLD[$i]}" ] ;;
          pattern) nc_pattern "$n" ;;
          other) [ -n "$n" ] ;;
        esac && { hit=$k; break 2; }
      done
    done
    if [ -n "$hit" ]; then nc_give "$i" "$hit" "$2"
    elif [ "$2" = boot ]; then taken="$taken${CARD_NAME[$i]} "   # nothing speaks against the name the boot image saw
    else CARD_NAME[$i]=""; fi
  done
}
# nic_leases HOW: which addresses of the source came from DHCP, and does the new
# VM get another one there? The new VM is not started while an address of the
# source answers on its network, because two machines must not hold one. For an
# address from DHCP that would be wrong: the new VM's card has a MAC address of
# its own and is given another one (the lab, 2026-12-25: a Linux left running
# beside its copy was held for its lease). But a server goes by the identifier
# a machine sends, and that can be copied with the system. So for each address
# (GUEST_LEASES, "192.0.2.10=card"):
#   card  the server knows the machine by the card's address: another address
#   same  by an identifier the new VM has too: it gets the same address
#   id    by one made of the machine-id, which is copied, and of the place of
#         the card (systemd-networkd: the first of the names udev has for it by
#         its slot): that can be the same. It is when the card of this VM has
#         the name the source's has.
# Nothing is said, and an address that answers holds the new VM as ever: when
# the card has a second address (one of them may be a cluster's), when a file
# fixes it, when no setting for the card says DHCP (it sits on a bond, a bridge
# or a VLAN, or a script set it), when the new VM gets the source's MAC
# addresses, and for the addresses of the boot image.
LEASES_ASKED=0
nic_leases() {
  local i ip all w word f n m d now="" both=""
  [ "$1" != boot ] && [ "$(opt keep_mac 0)" != 1 ] || return 0
  all=$(card_rules "" how)
  for i in "${!CARD_NAME[@]}"; do
    ip=$(jq -r --argjson i "$i" --arg m "${CARD_OLD[$i]}" '(.machine.nics // [])[$i] // {} | select((.mac // "" | ascii_downcase) == $m) | [(.addrs // [])[] | split("/")[0] | select(test("^[0-9.]+$")) | select(test("^(127|169[.]254)[.]") | not)] | unique | select(length == 1) | .[0]' "$JOB")
    [ -n "$ip" ] || continue
    case " $GUEST_ADDRS " in *" $ip "*) continue ;; esac
    word=none
    while IFS='|' read -r f n m d w; do
      [ -n "$f" ] && card_fits "${CARD_NAME[$i]}" "${CARD_OLD[$i]}" "" "$n" "$m" "" || continue
      case "$word:$w" in none:*) word=$w ;; *:same|:*|card:id) word=$w ;; esac
    done <<< "$all"
    # No setting for this card: NetworkManager asks DHCP for it by itself.
    [ "$word" != none ] || { word=""; nm_by_itself && word=$(nm_knows "" 2>/dev/null); }
    [ -n "$word" ] || continue
    n=$(local_name "${CARD_NEW[$i]}")
    case "$word:$n" in id:en[ops][0-9]*) [ "$n" != "${CARD_NAME[$i]}" ] || word=same ;; esac
    case "$word" in
      card) w="the DHCP server knows it by its card's MAC address, and the new VM's card has another: it gets another address" ;;
      same) w="it gives the DHCP server an identifier that was copied with the system: the new VM gets the same address" ;;
      *) w="it gives the DHCP server an identifier made of the machine-id, which was copied with the system, and of the card's place: the new VM may get the same address" ;;
    esac
    log "NICs: card $((i+1))${CARD_NAME[$i]:+ (${CARD_NAME[$i]})} of the source has $ip from DHCP; $w"
    now="$now $ip=$word"
  done
  # Two systems on these disks: which one starts is not decided here, so that
  # only what is true of both is said.
  if [ "$LEASES_ASKED" = 1 ]; then for w in $now; do case " $GUEST_LEASES " in *" $w "*) both="$both $w" ;; esac; done; now=$both; fi
  GUEST_LEASES=${now# }; LEASES_ASKED=1
}
# The name the boot image gives the card of this VM with this address.
# HCIMIG_LOCAL_NAMES="mac=name ..." replaces it in tests.
local_name() { # MAC
  local p
  if [ -n "${HCIMIG_LOCAL_NAMES+x}" ]; then printf '%s\n' $HCIMIG_LOCAL_NAMES | sed -n "s/^$1=//p"; return; fi
  for p in /sys/class/net/*; do [ -e "$p/device" ] && [ "$(cat "$p/address" 2>/dev/null)" = "$1" ] && echo "${p##*/}"; done
}
nm_by_itself() {
  [ -n "$(ls -d "$R"/etc/systemd/system/*.wants/NetworkManager.service "$R"/etc/rc.d/rc[35].d/S*NetworkManager 2>/dev/null)" ] &&
    ! cat "$R"/usr/lib/NetworkManager/conf.d/*.conf "$R"/etc/NetworkManager/NetworkManager.conf "$R"/etc/NetworkManager/conf.d/*.conf 2>/dev/null | grep -Eq '^[[:space:]]*no-auto-default[[:space:]]*='
}
# cards_fit RULES new|old: does one of these entries fit a card of this VM, or
# (old) of the source, whatever driver and place it had there?
cards_fit() {
  local f n m d i
  while IFS='|' read -r f n m d; do
    for i in "${!CARD_NAME[@]}"; do
      if [ "$2" = old ]; then card_fits "${CARD_NAME[$i]}" "${CARD_OLD[$i]}" "" "$n" "$m" "" && return 0
      else card_fits "${CARD_NAME[$i]}" "${CARD_NEW[$i]}" "${CARD_DRV[$i]}" "$n" "$m" "$d" && return 0; fi
    done
  done <<< "$1"
  return 1
}
# nics_drivers RULES: a card that no entry fits, because the one for it asks for
# the old card's driver (cloud images: hv_netvsc, ena, vmxnet3).
nics_drivers() {
  local f n m d i drv
  for i in "${!CARD_NAME[@]}"; do
    drv=${CARD_DRV[$i]}; [ -n "$drv" ] || continue
    while IFS='|' read -r f n m d; do card_fits "${CARD_NAME[$i]}" "${CARD_NEW[$i]}" "$drv" "$n" "$m" "$d" && continue 2; done <<< "$1"
    while IFS='|' read -r f n m d; do
      case "$d" in ""|'!'*|path:*) continue ;; esac
      card_fits "${CARD_NAME[$i]}" "${CARD_NEW[$i]}" "" "$n" "$m" "" || continue
      new_driver "$f" "$d" "$drv" || continue
      log "$f: driver $d -> $drv (the driver of this VM's card)"; fact nics change "$f: driver $d -> $drv"
    done <<< "$1"
  done
}
# nics_judge WAS: with everything changed, do this system's settings find a
# card of this VM? Its own netplan says what it makes of its files, where it
# runs here. WAS is 1 when they were for a card of the source, or when that is
# not known.
nics_judge() {
  local made="" rules asks
  netplan_made
  case $? in
    0) made=$NETPLAN_MADE ;;
    2) warn "NICs: this system's own netplan refuses its files, so the new VM starts without the network settings in them: $(printf '%s' "$NETPLAN_SAID" | sed 's|/run/hcimig-netplan||g' | grep -v '^$' | grep -v -i 'too open' | head -n 3 | tr -s '\r\n ' ' ' | cut -c1-240). Correct /etc/netplan on its console" ;;
  esac
  rules=$(card_rules "$made"); [ -z "$made" ] || rm -rf "$made"
  [ -n "$rules" ] && [ "$1" = 1 ] && ! cards_fit "$rules" new || return 0
  asks=$(printf '%s\n' "$rules" | awk -F'|' '{ s = ($2 != "" ? "name " $2 : ""); if ($3 != "") s = s (s != "" ? ", " : "") "address " $3; if ($4 != "") s = s (s != "" ? ", " : "") (sub(/^path:/, "", $4) ? "place " : "driver ") $4; if (!w[s]++) print s }' | head -n 6 | paste -sd ';' - | sed 's/;/; /g')
  warn "NICs: none of this system's network settings is for a card of the new VM: it starts without them. They are for a card with: $asks. The new VM's card(s): ${CARD_NEW[*]}. Correct the settings on its console after the start"
}

fix_nics() {
  local n i name old new rules="$R/etc/udev/rules.d/70-hcimig-net.rules" body="" nics pinned="" moved=0 rule=write drv cur ids f fm fids
  local how asked was=1 to
  NICS_SKIP=; NICS_DONE="interface names pinned to the new MAC addresses"
  # Whose word counts for the names (name_cards).
  how=$(jq -r 'if .machine.boot_image then "boot" elif .machine.platform == "image" then "image" elif (.machine.platform // "linux") == "linux" then "inside" else "platform" end' "$JOB")
  asked=$(card_rules)
  nics=$(opt nics "")
  if [ -z "$nics" ] && [ "$(opt keep_mac 0)" = 1 ]; then
    nics=$(jq -c '[.machine.nics[]? | {name:.name, old_mac:.mac, mac:.mac}]' "$JOB")
  fi
  if [ -z "$nics" ]; then
    # This script runs on the new VM itself, so its network cards ARE the
    # cards the migrated system will see: pair them with the source's cards
    # in order (first with first). Works the same for a VM the manager
    # created and for one a person created by hand.
    local mine have want; mine=$(local_macs | tr '\n' ' ')
    nics=$(jq -c --arg m "$mine" '($m | split(" ") | map(select(length > 0))) as $d
      | [(.machine.nics // []) | to_entries[] | select(.key < ($d | length)) | {name: .value.name, old_mac: .value.mac, mac: $d[.key]}]' "$JOB")
    have=$(echo "$mine" | wc -w); want=$(jq '(.machine.nics // []) | length' "$JOB")
    if [ "$want" = 0 ] && [ -n "$asked" ] && [ "$have" -gt 0 ]; then
      # The source reported no cards at all (an image file is sent; it has
      # none). The system's own settings say which it has: this VM's cards
      # take them, in order, or those settings would apply to no card.
      nics=$(jq -nc --arg m "$mine" '[$m | split(" ")[] | select(length > 0) | {name: "", old_mac: "", mac: .}]'); how=image
    elif [ "$want" = 0 ] && [ "$how" = image ]; then
      # A disk image file has no cards to report: nothing to pair and
      # nothing to warn of (every image source ended with this one warning).
      log "NICs: this VM has $have network card(s); the source is a disk image file and reported none: the system's own network settings decide"
    else
      log "NICs: this VM has $have network card(s), the source had $want; paired in order"
      [ "$have" = "$want" ] || warn "NICs: the new VM has $have network card(s) and the source had $want: check the network settings of the migrated system"
    fi
  fi
  # The names: whichever way the cards were paired (in order, by the
  # manager's list, or with the same addresses).
  CARD_NAME=(); CARD_OLD=(); CARD_NEW=(); CARD_DRV=()
  while IFS='|' read -r name old new; do
    CARD_NAME+=("$name"); CARD_OLD+=("$old"); CARD_NEW+=("$new"); CARD_DRV+=("$(card_driver "$new" "${#CARD_NEW[@]}")")
  done < <(echo "$nics" | jq -r '.[] | [(.name // "" | gsub("[|\n]"; " ")), (.old_mac // "" | ascii_downcase), (.mac // "" | ascii_downcase)] | join("|")')
  name_cards "$asked" "$how"
  nic_leases "$how"
  [ "$how" != inside ] || cards_fit "$asked" old || was=0
  if [ "${#CARD_NAME[@]}" -gt 0 ] && [ -z "$(printf '%s' "${CARD_NAME[@]}")" ]; then
    log "NICs: this system's own network settings name no network card, and the source was read from outside: there is no name to keep, the system names its cards itself$([ -n "$asked" ] || echo ". No settings for a wired card were found in it at all (netplan, ifcfg, NetworkManager, interfaces, systemd-networkd): give it its address on the console if it has none after its start")"
    fact nics name "the system's own settings name no card"
  fi
  nics=$(for i in "${!CARD_NAME[@]}"; do printf '%s|%s|%s\n' "${CARD_NAME[$i]}" "${CARD_OLD[$i]}" "${CARD_NEW[$i]}"; done | jq -Rnc '[inputs | split("|") | {name: .[0], old_mac: .[1], mac: .[2]}]')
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
        elif [ "$cur" != "$drv" ] && edit_inplace "$f" "s/^\(alias[[:space:]][[:space:]]*$name[[:space:]][[:space:]]*\)$cur[[:space:]]*$/\1$drv/"; then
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
        [ -f "$f" ] && grep -qi "$old" "$f" && edit_inplace "$f" "s/$old/$new/Ig" && { log "${f#$R}: MAC $old -> $new"; fact nics change "${f#$R}: $old -> $new"; moved=$((moved+1)); }
      done
      # SUSE 9 and 10 name the files after the address (ifcfg-eth-id-<address>,
      # and ifroute-, ifservices- beside it).
      for f in "$R"/etc/sysconfig/network/if*-id-*; do
        case "$(printf '%s' "${f##*/}" | tr A-Z a-z)" in *-id-"$old") ;; *) continue ;; esac
        to=${f%-*}-$new
        [ ! -e "$to" ] && mv -- "$f" "$to" 2>/dev/null || { warn "${f#$R} is named after the old card's address and could not be renamed to ${to##*/}: this card has no address on the new VM until that is done"; continue; }
        log "${f#$R}: renamed to ${to##*/} (the card's address on the new VM)"; fact nics change "${f#$R}: renamed to ${to##*/}"; moved=$((moved+1))
      done
      if [ "$rule" = old ]; then
        # An old udev keeps its own list of names by address: the address
        # is updated there, in the form that udev understands.
        for f in "$R/etc/udev/rules.d/70-persistent-net.rules" "$R/etc/udev/rules.d/30-net_persistent_names.rules"; do
          [ -f "$f" ] && grep -qi "$old" "$f" && edit_inplace "$f" "s/$old/$new/Ig" && { log "${f#$R}: MAC $old -> $new"; fact nics change "${f#$R}: $old -> $new"; moved=$((moved+1)); }
        done
      fi
    fi
  done
  kudzu_nics_rest
  if [ "$rule" = write ]; then
    if [ -n "$body" ]; then
      f=$(mktemp); printf '# written by hcimig: keep the interface names the system had before migration\n%s' "$body" > "$f"; chmod 0644 "$f"
      if win_put "$f" "$rules"; then label_like "$rules" "$R/etc/udev/rules.d"
      else
        warn "${rules#$R} could not be written ($(free_bytes "$R/etc") bytes free on its file system): the names of the network cards are not pinned. If the new VM has no network after its first start, compare the names its cards have with those in its network settings (names and addresses to pin:$pinned)"
        pinned=; NICS_DONE="the names of the network cards could not be pinned"
      fi
      rm -f "$f"
    fi
    # Old persistent-net rules were generated for the old hardware: they go,
    # or they push this VM's cards to other names. Where nothing took their
    # place and the cards have the source's addresses, they still fit.
    for f in "$R/etc/udev/rules.d/70-persistent-net.rules" "$R/etc/udev/rules.d/30-net_persistent_names.rules"; do
      [ -f "$f" ] && { [ -n "$pinned" ] || [ "$(opt keep_mac 0)" != 1 ]; } && { : > "$f"; log "${f#$R}: cleared (its rules are for the old hardware)"; }
    done
    log "NICs: names pinned:${pinned:- none}; settings files updated to the new address: $moved"
  else
    # A rule of an earlier run of this script would be misread by this udev.
    [ -f "$rules" ] && grep -q 'written by hcimig' "$rules" && { rm -f "$rules"; log "${rules#$R}: removed (this system's udev would not understand it)"; }
    log "NICs: no naming rule for this system; settings files updated to the new address: $moved"
  fi
  nics_drivers "$(card_rules)"
  nics_judge "$was"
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
  local nf="$R/etc/sysconfig/network-scripts/network-functions" f t n=0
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
    t=$(mktemp)
    { cat "$f"; [ -z "$(tail -c1 "$f")" ] || echo
      printf '# added by hcimig: seconds to wait for the link of the card at start (the default of 5 was too short for a card changed on the new platform)\nLINKDELAY=%s\n' "$LINKDELAY_SECONDS"; } > "$t"
    if put_text "$t" "$f"; then rm -f "$t"; else rm -f "$t"; continue; fi
    log "${f#$R}: LINKDELAY=$LINKDELAY_SECONDS added (the network service waits up to that long for the card's link before it asks for an address; it waited 5 s)"
    fact nics change "${f#$R}: LINKDELAY=$LINKDELAY_SECONDS added"
    n=$((n+1))
  done
  return 0
}
# END nics --------------------------------------------------------------------

# BEGIN cloudinit --------------------------------------------------------------
# cloud-init set this machine up at its first start in a cloud, and looks at
# every start whether it is still that machine: it asks the cloud. The new VM
# has no such cloud. Most systems then leave cloud-init off by themselves,
# because its first step (ds-identify) finds no cloud. Where that step is
# missing, only reports (Ubuntu 16.04), or believes a list with one cloud in it
# without a look (Amazon Linux, templates with a list of their own), cloud-init
# takes the new VM for a new machine: DHCP in place of the fixed address, new
# SSH host keys, the password of its first user locked, and minutes of waiting
# for the cloud before the system goes on starting.
#
# There it is switched off, the way its own guide describes: the state the
# other systems reach by themselves. (Its setting manual_cache_clean, "trust
# what you know", keeps a machine too, but only until the system gets another
# Python: cloud-init then throws away what it knows, and a release upgrade
# months later would do the damage.) Only a system without systemd has no such
# switch and gets that setting. fix_cloud_init=0 leaves cloud-init alone.
fix_cloud_init() {
  local i ds id="" rc f off=/etc/cloud/cloud-init.disabled keep=/etc/cloud/cloud.cfg.d/99-hcimig.cfg why boot=""
  [ -f "$R/etc/cloud/cloud.cfg" ] && [ ! -e "$R$off" ] && [ ! -e "$R$keep" ] || return 0
  # What set it up ("DataSourceAzure: DataSourceAzure [seed=/dev/sr0]").
  # "instance" is a link, most often with a full path.
  i=$(readlink "$R/var/lib/cloud/instance" 2>/dev/null) || return 0
  case "$i" in /*) i=$R$i ;; *) i=$R/var/lib/cloud/$i ;; esac
  ds=$(head -n 1 "$i/datasource" 2>/dev/null | sed 's/^[^:]*: *//; s/ \[.*//; s/^DataSource//')
  # Never set up by a cloud, or from files that came along on the disks (the
  # installer of Ubuntu does that): it finds the same again.
  case "$ds" in ""|None) return 0 ;; esac
  for f in "$R"/var/lib/cloud/seed/*/meta-data; do [ ! -f "$f" ] || return 0; done
  for f in cidata CIDATA config-2 CONFIG-2; do [ -z "$(blkid -t "LABEL=$f" -o device 2>/dev/null)" ] || return 0; done
  [ "$(opt fix_cloud_init 1)" = 1 ] || { log "cloud-init: left alone (fix_cloud_init=0), although the cloud that set this machine up ($ds) is not there on the new VM"; return 0; }
  for f in /usr/libexec/cloud-init/ds-identify /usr/lib/cloud-init/ds-identify /lib/cloud-init/ds-identify; do [ -x "$R$f" ] && { id=$f; break; }; done
  why="this system has no step that looks for the cloud first"
  if [ -n "$id" ]; then
    [ -n "$GUEST_ISO" ] || guest_run_probe >/dev/null
    guest_run 60 "$id" --force >/dev/null 2>&1; rc=$?
    rm -rf "$R/run/cloud-init"
    case $rc in
      0) why="its own first step ($id) would let it run" ;;
      1|2) why="" ;;
      *) why="its own first step ($id) could not be asked here" ;;
    esac
  fi
  # What it does at every start on the source, it no longer does here.
  ! ls "$R"/var/lib/cloud/scripts/per-boot/* >/dev/null 2>&1 || boot="the scripts in /var/lib/cloud/scripts/per-boot"
  ! grep -qs '^bootcmd:' "$i/cloud-config.txt" || boot="${boot:+$boot and }the commands under \"bootcmd\" in its user data (/var/lib/cloud/instance/cloud-config.txt)"
  if [ -z "$why" ]; then
    log "cloud-init: the cloud that set this machine up ($ds) is not there on the new VM; it stays off by itself"
  # (The generator puts the name together: "/etc/cloud/cloud-init." and "disabled".)
  elif grep -qs '/etc/cloud/cloud-init\.' "$R"/lib/systemd/system-generators/cloud-init-generator "$R"/usr/lib/systemd/system-generators/cloud-init-generator "$R"/lib/systemd/system/cloud-init*.service "$R"/usr/lib/systemd/system/cloud-init*.service; then
    if ! printf '# written by hcimig: the cloud that set this machine up (%s) is not there on the new VM.\n# cloud-init would take it for a new machine: other addresses, new SSH host keys.\n# Delete this file to let cloud-init run again.\n' "$ds" > "$R$off"; then
      rm -f "$R$off"; warn "cloud-init could not be switched off ($off): at its first start the new VM may lose its fixed address and get new SSH host keys"; return 0
    fi
    label_like "$R$off" "$R/etc/cloud/cloud.cfg"
    log "cloud-init: switched off by $off: the cloud that set this machine up ($ds) is not there on the new VM, and $why. Addresses, SSH host keys and passwords stay as they are. Delete the file to let it run again"
    fact nics cloud_init "switched off ($off): the cloud that set this machine up is not there"
  else
    mkdir -p "$R/etc/cloud/cloud.cfg.d"
    if ! printf '# written by hcimig: the cloud that set this machine up (%s) is not there on the new VM.\n# cloud-init trusts what it knows of this machine and does not look for the cloud.\n# Delete this file to let it look again.\nmanual_cache_clean: true\n' "$ds" > "$R$keep"; then
      rm -f "$R$keep"; warn "cloud-init could not be told to keep this machine as it is ($keep): at its first start the new VM may lose its fixed address and get new SSH host keys"; return 0
    fi
    label_like "$R$keep" "$R/etc/cloud/cloud.cfg"; boot=""
    log "cloud-init: told to keep what it knows ($keep): the cloud that set this machine up ($ds) is not there on the new VM, and $why. Delete the file to let it look for a cloud again"
    fact nics cloud_init "told to keep what it knows ($keep): the cloud that set this machine up is not there"
  fi
  [ -z "$boot" ] || warn "cloud-init does not run on the new VM (its cloud, $ds, is not there), and on the source it ran $boot at every start. If they are still needed, start them another way on the new VM, for example by a systemd service"
}
# END cloudinit ----------------------------------------------------------------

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

# BEGIN iscsi --------------------------------------------------------------------
# A disk that came from iSCSI storage is a plain disk of this VM now. The
# copied system would sign in to that storage again at its first start, by
# the entry it keeps for it, and have the disk twice with one UUID: which of
# them it mounts is chance, and the old server may be on the other. The
# entry is set to manual where every disk of the target was copied. An entry
# for disks that were not copied stays: the system needs it.
fix_iscsi() {
  local how t d f n auto='^(node\.(startup|conn\[[0-9]+\]\.startup)[[:space:]]*=[[:space:]]*)(automatic|onboot)[[:space:]]*$'
  while IFS=$'\t' read -r how t; do
    case "$t" in ""|*[!A-Za-z0-9.:_-]*) continue ;; esac
    if [ "$how" != copied ]; then
      log "iSCSI: this system signs in to $t by itself, for disks that were not copied: left so. The old server must stay off that storage"
      fact fstab iscsi "still signs in to $t by itself (disks not copied)"
      continue
    fi
    n=0
    for d in "$R/var/lib/iscsi/nodes/$t" "$R/etc/iscsi/nodes/$t"; do
      [ -d "$d" ] || continue
      while IFS= read -r f; do
        n=$((n+1)); grep -Eq "$auto" "$f" || continue   # manual already (this script ran before)
        edit_inplace "$f" -E "s/$auto/\1manual/" || continue   # it said why
        log "${f#$R}: node.startup -> manual (its disks are plain disks of this VM now)"; fact fstab change "${f#$R}: node.startup -> manual"
      done < <(find "$d" -type f 2>/dev/null)
    done
    [ "$n" -gt 0 ] || warn "iSCSI: $t is signed in to by itself, and no entry for it was found: the new system may have its disks twice. Check with: iscsiadm -m session"
  done < <(jq -r '[.machine.disks[]?.name] as $have | .machine.iscsi[]? | select(.auto)
    | (if all(.luns[]; any(.[]; . as $d | $have | index($d) != null)) then "copied" else "left" end) + "\t" + .target' "$JOB" 2>/dev/null)
}
# END iscsi ----------------------------------------------------------------------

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
SEL_MARK=""; SEL_CLOCK=0
selinux_mark() { SEL_MARK=$(mktemp) || SEL_MARK=""; SEL_CLOCK=$(sel_clock); }
sel_clock() { echo $(($(date +%s) - $(cut -d. -f1 /proc/uptime))); } # another number once this VM's clock was set
sel_label() { getfattr -h -n security.selinux --only-values "$1" 2>/dev/null | tr -d '\0'; } # FILE
SEL_LABEL_RE='^[A-Za-z0-9_.-]+:[A-Za-z0-9_.-]+:[A-Za-z0-9_.-]+(:[A-Za-z0-9_.,:-]+)?$'
# sel_bare: of the paths it reads (a zero byte after each) those without a label. One
# program for all: with one for each, a system whose clock was ahead, all of its files
# newer than the mark, stood here for minutes with its source off (the lab, 2026-12-25).
sel_bare() {
  perl -e '
    my $m = `uname -m`; chomp $m; $/ = "\0";
    my ($nr, $of, $none) = ($m eq "x86_64" ? 192 : $m eq "aarch64" ? 9 : exit 3, "security.selinux", 0);   # lgetxattr
    while (my $p = <STDIN>) { chomp $p; print "$p\0" if syscall($nr, $p, $of, $none, $none) <= 0 }'
}
selinux_labels() { # ROOT
  local root=$1 mode d p l n=0 bad=0 now="" clock dirs=() files=() ahead=() asked=""
  local -A named=()
  [ -n "$SEL_MARK" ] && [ -e "$SEL_MARK" ] || return 0
  # A guest that labels its files: SELinux is not switched off in its
  # settings, and /etc itself carries a label.
  mode=$(sed -n 's/^[[:space:]]*SELINUX=[[:space:]]*\([a-z]*\).*/\1/p' "$root/etc/selinux/config" 2>/dev/null | tail -n 1)
  if [ -z "$mode" ] || [ "$mode" = disabled ] || [ -z "$(sel_label "$root/etc")" ]; then rm -f "$SEL_MARK"; SEL_MARK=""; return 0; fi
  for d in etc usr boot opt root tmp var lib lib64 bin sbin; do
    [ -d "$root/$d" ] && [ ! -L "$root/$d" ] && dirs+=("$root/$d")
  done
  # What is newer than this moment was not written here: the source's clock was ahead.
  clock=$(($(sel_clock) - SEL_CLOCK)); now=$(mktemp) && [ "${clock#-}" -le 1 ] && ahead=(! -cnewer "$now")
  # The folders that may hold millions of files of the machine's own work
  # are not walked: nothing that runs here writes there.
  while IFS= read -r -d '' p; do
    case "$p" in *$'\n'*) ;; *) files+=("$p") ;; esac
  done < <(timeout 300 find "${dirs[@]}" \( -path "$root/var/lib/docker" -o -path "$root/var/lib/containers" -o -path "$root/var/lib/kubelet" \
      -o -path "$root/var/www" -o -path "$root/var/spool" -o -path "$root/var/lib/mysql" -o -path "$root/var/lib/pgsql" -o -path "$root/var/lib/libvirt/images" \) -prune \
      -o \( -type f -o -type d -o -type l \) -cnewer "$SEL_MARK" ${ahead[@]+"${ahead[@]}"} -print0 2>/dev/null | sel_bare)
  rm -f "$SEL_MARK" "$now"; SEL_MARK=""
  [ ${#files[@]} -gt 0 ] || { fact selinux files_without_label 0; return 0; }
  [ ${#files[@]} -le 2000 ] || { bad=$((${#files[@]} - 2000)); files=("${files[@]:0:2000}"); }
  # Asked once for all of them: each start reads the whole policy.
  while IFS= read -r l; do
    case "$l" in /*$'\t'*) named["${l%$'\t'*}"]=${l##*$'\t'} ;; esac
  done < <(guest_run 120 matchpathcon "${files[@]#"$root"}" 2>/dev/null)
  # Folders before what is in them: a file may take its folder's label.
  while IFS= read -r p; do
    l=${named["${p#"$root"}"]:-}
    if printf '%s\n' "$l" | grep -qE "$SEL_LABEL_RE"; then asked=1; else l=$(sel_label "${p%/*}"); fi
    if [ -n "$l" ] && setfattr -h -n security.selinux -v "$l" "$p" 2>/dev/null && [ "$(sel_label "$p")" = "$l" ]; then n=$((n+1)); else bad=$((bad+1)); fi
  done < <(printf '%s\n' "${files[@]}" | sort)
  log "SELinux: $n file(s) written here got their label ($([ -n "$asked" ] && echo "named by the system's own policy" || echo "from their folder"))"
  fact selinux labelled "$n"
  if [ "$bad" -gt 0 ]; then
    warn "SELinux: $bad file(s) written here have no label and it could not be set: if a service does not start on the new VM, run 'restorecon -R /etc /usr /var /boot' there"
  fi
}
# END selinux

# BEGIN grubmemory ---------------------------------------------------------------
# Debian and Ubuntu remember in debconf where their GRUB package installs
# itself: a disk (BIOS) or the EFI partition (Ubuntu), by the name it had
# when the system was installed. On the new VM that name does not exist, and
# weeks later the package's next update fails, and every update after it. So
# the memory gets the disk that has GRUB in its first sector here, by its
# name on the new VM; for the EFI partition it is emptied, and the package
# takes the one mounted at /boot/efi by itself.
gm_get() { printf 'GET %s\n' "$2" | timeout 60 chroot "$1/" env DEBIAN_FRONTEND=noninteractive debconf-communicate 2>/dev/null | sed -n 's/^0 //p' | head -n 1; } # ROOT QUESTION
grub_memory() { # ROOT, after it is known whether the disk is VirtIO or IDE
  local r=$1 q=grub-pc/install_devices own=grub-pc cur d x n=0 p=sd names="" want="" gone=""
  [ "$FIRMWARE" = uefi ] && { q=grub-efi/install_devices; own=grub-common; }
  [ -s "$r/var/cache/debconf/config.dat" ] && chroot "$r/" sh -c 'command -v debconf-communicate && command -v debconf-set-selections' >/dev/null 2>&1 || return 0
  cur=$(gm_get "$r" "$q"); [ -n "$cur" ] || return 0
  [ "$VIRTIO_OK" = 1 ] && p=vd
  for d in $TDISKS; do
    n=$((n+1)); x=/dev/$p$(echo abcdefghijklmnopqrstuvwxyz | cut -c$n); names="$names $x "
    head -c 440 "$d" 2>/dev/null | grep -aq GRUB && want="$want${want:+, }$x"
  done
  for x in ${cur//,/ }; do case "$names" in *" ${x%%[0-9]*} "*) ;; *) gone="$gone $x" ;; esac; done
  [ -n "$gone" ] || return 0
  if [ "$FIRMWARE" = uefi ]; then
    want=""; echo "$own $q multiselect" | timeout 60 chroot "$r/" debconf-set-selections --unseen >/dev/null 2>&1
    printf 'FSET %s seen false\n' "$q" | timeout 60 chroot "$r/" env DEBIAN_FRONTEND=noninteractive debconf-communicate >/dev/null 2>&1
  else
    want=${want:-/dev/${p}a}; echo "$own $q multiselect $want" | timeout 60 chroot "$r/" debconf-set-selections >/dev/null 2>&1
  fi
  if [ "$(gm_get "$r" "$q")" = "$want" ]; then
    log "GRUB's own updates: the package installed itself to$gone, which this VM does not have; now to ${want:-the EFI partition mounted at /boot/efi}"
    fact grub package_target "$cur -> ${want:-the mounted EFI partition}"
  else
    warn "the GRUB package of this system still installs itself to$gone, which this VM does not have: its next update will fail. On the new VM run: sudo dpkg-reconfigure $([ "$FIRMWARE" = uefi ] && echo grub-efi-amd64 || echo grub-pc)"
  fi
}
# END grubmemory -----------------------------------------------------------------

# BEGIN starts
# Will the new VM start this system? One line tells the manager, which lets
# a cutover wait for a person when the answer is no or not known, before the
# source is switched off:
#   RESULT starts=yes            it finds its disk, on VirtIO
#   RESULT starts=ide            it finds its disk on IDE, where it stays
#   RESULT starts=no|WHY         it does not
#   RESULT starts=unknown|WHY    it could not be opened or changed here
# Of several systems on the disks the best answer counts: which of them the
# machine starts is not known here. Nothing is said for a system that was
# left as it is on purpose, or that is on an encrypted volume.
STARTS=""; STARTS_WHY=""
UNOPENED=""   # file systems the boot image could not open: "/dev/vda2 (xfs)"
starts_is() { # STATE [WHY]
  local s rank=0 had=0 n=0
  for s in no unknown ide yes; do n=$((n+1)); [ "$1" = "$s" ] && rank=$n; [ "$STARTS" = "$s" ] && had=$n; done
  [ "$rank" -gt "$had" ] && { STARTS=$1; STARTS_WHY=${2:-}; }
  return 0
}
starts_result() {
  local why
  if [ "$FOUND_OS" != 1 ]; then
    [ -z "$ENC_BITLOCKER$ENC_LUKS" ] || return 0
    if [ -n "$UNOPENED" ]; then starts_is unknown "no Linux or Windows system was found, and these file systems could not be opened: $UNOPENED"
    else starts_is unknown "no Linux or Windows system was found on the copied disks"; fi
  fi
  # Begun and not finished (hive_put): whatever else went well.
  [ -z "${WIN_DAMAGED:-}" ] || { STARTS=no; STARTS_WHY="the registry file $WIN_DAMAGED of its Windows was damaged while it was written (see the WARN lines): make the final copy again"; }
  why=$(printf '%s' "$STARTS_WHY" | tr '\r\n|' '   ' | cut -c1-600)
  log "RESULT starts=${STARTS:-unknown}${why:+|$why}"
}
# not_opened DEVICE FSTYPE WORDS: a file system the boot image cannot open,
# with the kernel's own reason where it gave one.
not_opened() {
  local k
  k=$(dmesg 2>/dev/null | grep -F "${1##*/}" | tail -n 1 | sed 's/^\[[^]]*\] *//')
  k=$(printf '%s' "${k:-$3}" | tr '\r\n' '  ' | cut -c1-200)
  case "$3" in *"unknown filesystem type"*)
    # Whether that matters is known when a system was found or not.
    log "the file system on $1 ($2) is copied whole, and the boot image has no driver to open it"
    UNOPENED="$UNOPENED${UNOPENED:+, }$1 ($2, no driver for it in the boot image)"; return ;;
  esac
  warn "the file system on $1 ($2) cannot be opened by the boot image: ${k:-no reason given}"
  UNOPENED="$UNOPENED${UNOPENED:+, }$1 ($2)"
}
# kernel_finds KVER: the disks this kernel finds at its start, with what is
# built into it and what its ramdisk carries: "virtio", "ide", both, or none.
kernel_finds() {
  local kver=$1 img list="" out="" b="$R/lib/modules/$1/modules.builtin" c="$R/boot/config-$1"
  img=$(ramdisk_of "$kver") && list=$(ramdisk_list "$img")
  [ -f "$c" ] || { img=$(kernel_file "$kver"); c="$R/boot/config-${img##*/vmlinuz-}"; }
  kf_has() { # MODULE CONFIG
    grep -qs "/$1\.ko" "$b" || grep -qs "^CONFIG_$2=y" "$c" || printf '%s\n' "$list" | grep -qE "(^|[/ ])$1\.ko"
  }
  kf_has virtio_blk VIRTIO_BLK && kf_has virtio_pci VIRTIO_PCI && out=virtio
  if kernel_has_ide "$kver" || { kf_has sd_mod BLK_DEV_SD && kf_has ata_piix ATA_PIIX; } || { kf_has piix BLK_DEV_PIIX && { kf_has ide-disk BLK_DEV_IDEDISK || kf_has ide-gd_mod IDE_GD; }; }; then out="$out ide"; fi
  echo "${out# }"
}
starts_linux() { # after the ramdisks, the names and check_virtio
  local k f n=0 ide=1 vio=1
  if [ "$RAMDISK_BROKEN" = 1 ]; then starts_is no "a ramdisk of this system was damaged while it was replaced (see the WARN lines)"; return; fi
  if [ -n "$LVM_LOST" ]; then starts_is no "its own LVM does not find the volume group(s) $LVM_LOST on the disks of this VM"; return; fi
  if [ -n "$FOLDERS_LOST" ]; then starts_is no "it needs folders that no disk of this VM has: $FOLDERS_LOST"; return; fi
  if [ -n "$NAMES_OPEN" ]; then starts_is unknown "its fstab names disks by names of the old machine, and which disks of this VM they are could not be told: $NAMES_OPEN"; return; fi
  for k in $(boot_kernels); do
    [ -n "$(kernel_file "$k")$(ramdisk_of "$k")" ] || continue
    n=$((n+1)); f=" $(kernel_finds "$k") "
    case "$f" in *" ide "*) ;; *) ide=0 ;; esac
    case "$f" in *" virtio "*) ;; *) vio=0 ;; esac
    [ "$f" = "  " ] || continue
    # No ramdisk found: that it has none, and what is built in, is only known
    # from a menu that is read here and from the kernel's own list.
    if [ -n "$(ramdisk_of "$k")" ] || { [ -n "$(boot_entry "$k" 4)" ] && { [ -s "$R/lib/modules/$k/modules.builtin" ] || [ -f "$R/boot/config-$k" ]; }; }; then
      starts_is no "kernel $k, which it starts by default, has a driver for the new VM's disk neither built in nor in its ramdisk"
    else starts_is unknown "no ramdisk was found for kernel $k, which it starts by default, and whether a driver for the new VM's disk is built in could not be told"; fi
    return
  done
  if [ "$VIRTIO_OK" = 1 ]; then starts_is yes
  elif [ "$n" = 0 ]; then starts_is unknown "no kernel was found that this system starts"
  elif [ "$ide" = 1 ]; then starts_is ide
  elif [ "$vio" = 1 ]; then starts_is no "its disk stays on IDE (see the line \"initramfs virtio\"), and the kernel it starts by default has no driver for an IDE disk"
  else starts_is unknown "its kernels do not all find the new VM's disk, and which of them it starts could not be told"; fi
}
# END starts

# cpu_too_old ROOT: is this VM's CPU too old for the system's own programs?
# Prints what one of them says about it, nothing when it runs. Newer systems
# are compiled for newer CPUs (release 9 of Red Hat's family for x86-64-v2,
# release 10 for v3), and the VM has the CPU model the platform gives it. A
# program that is not there, or that fails for another reason, says nothing.
# probe-guest asks the same after a copy (cpu_look), before the cutover.
cpu_too_old() {
  local p out rc
  for p in /usr/bin/true /bin/true; do
    out=$(ulimit -c 0; timeout -k 5 30 chroot "$1" "$p" 2>&1 </dev/null); rc=$?
    case "$out" in *"CPU does not support"*) ot_line "$out" 80; return ;; esac
    [ "$rc" != 132 ] || { echo "Illegal instruction"; return; }   # 128 + SIGILL
  done
}
# cpu_wanted MESSAGE: which CPU models have the level it names.
cpu_wanted() {
  case "$1" in
    *x86-64-v2*) echo "; x86-64-v2 needs Nehalem or newer" ;;
    *x86-64-v3*) echo "; x86-64-v3 needs Haswell or newer" ;;
    *x86-64-v4*) echo "; x86-64-v4 needs Skylake-Server or newer" ;;
  esac
}

fix_linux_root() { # device [mount options]
  local dev=$1 mopts=${2:-} spec mp fstype rest d bl sub
  mark mount start
  mount ${mopts:+-o "$mopts"} "$dev" "$R" 2>/dev/null || { warn "cannot mount Linux root $dev read-write"; mark mount fail "cannot mount Linux root $dev read-write"; starts_is unknown "its root file system $dev could not be opened for writing, so nothing in it was adapted"; return; }
  root_open "$dev" || { mark mount fail "the root file system $dev takes no change"; root_close; umount "$R"; return; }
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
  CUR=mount; guess_aliases "$(FSTAB_FILES)" "$dev"
  for d in $GUESSED; do unset "DEVMAP[$d]"; done; GUESSED=""; NAMES_OPEN=""; NAME_ORDER=""; NAMEDISK=()   # of another system on these disks
  guess_names "$(FSTAB_FILES)" "$dev"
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
  etc_overlay
  # systemd opens the EFI partition by its type, without a line in fstab, at
  # /efi or at an empty /boot; the kernels can be there.
  if [ -z "$(boot_entries)" ]; then
    mp=; for m in /efi /boot; do [ -d "$R$m" ] && [ -z "$(ls -A "$R$m" 2>/dev/null)" ] && { mp=$m; break; }; done
    for d in ${mp:+$(all_blockdevs)}; do
      [ "$(fstype_of "$d")" = vfat ] && [ "$(parttype_of "$d")" = c12a7328-f81f-11d2-ba4b-00a0c93ec93b ] && mount "$d" "$R$mp" 2>/dev/null || continue
      [ -n "$(boot_entries)" ] && { with="$with${with:+, }$mp (the EFI partition, found by its type)"; break; }
      umount "$R$mp"
    done
  fi
  for m in dev proc sys; do mount --bind "/$m" "$R/$m" 2>/dev/null; done
  mount --bind /dev/pts "$R/dev/pts" 2>/dev/null
  [ -d "$R/run" ] && mount -t tmpfs tmpfs "$R/run" 2>/dev/null
  fact mount fstab_mounts "$(awk '$1!~/^#/ && NF>=2 {printf "%s %s %s; ", $1, $2, $3}' "$R/etc/fstab" 2>/dev/null)"
  bl=unknown
  { [ -f "$R/boot/grub/menu.lst" ] || [ -f "$R/boot/grub/grub.conf" ]; } && bl=grub-legacy
  { [ -f "$R/boot/grub2/grub.cfg" ] || [ -f "$R/boot/grub/grub.cfg" ]; } && bl=grub2
  ls "$R"/boot/loader/entries/*.conf >/dev/null 2>&1 && bl="$bl+bls-entries"
  ls "$R"/boot/efi/loader/entries/*.conf "$R"/efi/loader/entries/*.conf 2>/dev/null | grep -q . && bl="$bl+efi-bls-entries"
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
  # Nothing is changed in a system whose programs do not run here: the
  # adaptation needs them, and would read every failure as something missing.
  local cpu; cpu=$(cpu_too_old "$R")
  if [ -n "$cpu" ]; then
    cpu="its programs do not run on the CPU model this VM has (\"$cpu\"), so nothing was adapted. Shut the new VM down on the platform, give it a newer CPU model (HCI: vCPU type$(cpu_wanted "$cpu")), start it again and cut over again"
    warn "Linux system on $dev: $cpu"
    fact mount cpu "$cpu"
    starts_is no "$cpu"
    umount_root
    return
  fi
  selinux_mark
  plain_md_names "$R"  # before its ARRAY lines are commented out
  plain_md_conf "$R"   # before the ramdisk is made again: it carries a copy of mdadm.conf
  plain_md_monitor "$R"
  # The old platform's tools, before the ramdisk is made again.
  linux_old_tools "$R"
  lvm_guest "$R"       # before the ramdisk is made again: it can carry LVM's settings
  mark initramfs start
  rebuild_initramfs
  fact initramfs tool "$INITRD_TOOL"
  if [ "$INITRD_OK" = 1 ]; then log "RESULT initramfs=$INITRD_TOOL ok"; else log "RESULT initramfs=$INITRD_TOOL failed"; fi
  if [ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 0 ]; then mark initramfs ok "ramdisks kept: all $INITRD_KEPT need nothing more to find the disk of the new hardware"
  elif [ "$INITRD_OK" = 1 ]; then mark initramfs ok "$INITRD_REBUILT ramdisk(s) made ready for the new hardware, $INITRD_KEPT kept (tool: $INITRD_TOOL)"; else mark initramfs fail "the initramfs was not rebuilt (tool: $INITRD_TOOL); see the WARN lines"; fi
  if [ "$(opt fix_names 1)" = 1 ]; then
    CUR=grub; guess_aliases "$(BOOT_FILES)"; guess_names "$(BOOT_FILES)" "$dev"   # /boot is mounted now: the boot loader may use such names too
    NAMES_CHANGED=0; mark fstab start; fix_device_names fstab "$(FSTAB_FILES)"; fix_absent; disk_rules; mark fstab ok "$NAMES_CHANGED file(s) changed to names that fit the new hardware"
    NAMES_CHANGED=0; mark grub start;  fix_device_names grub "$(BOOT_FILES)"; xen_menu; mark grub ok "$NAMES_CHANGED boot loader file(s) changed to names that fit the new hardware"
  else
    mark fstab skip "fix_names=0"; mark grub skip "fix_names=0"
  fi
  fix_iscsi
  plain_md_check "$R"
  check_virtio
  # One fixed line the manager looks for (it only gets this script's log).
  if [ "$VIRTIO_OK" = 1 ]; then log "RESULT virtio=yes (the guest can start from a VirtIO disk)"; else log "RESULT virtio=no (the disk stays on IDE)"; fi
  starts_linux
  grub_memory "$R"
  check_virtio_net
  if [ "$VIRTIO_NET_OK" = 1 ]; then log "RESULT virtio_net=yes ($VIRTIO_NET_WHY)"; else log "RESULT virtio_net=no ($VIRTIO_NET_WHY; the network cards stay e1000)"; fi
  log "RESULT display=$(display_drivers) (display adapters the kernel that starts has a driver for)"
  mark nics start
  fix_nics
  nic_linkdelay
  fix_cloud_init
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
  # The other VirtIO drivers go next to it, where Windows looks for drivers
  # when it meets new hardware (DevicePath, set by the caller): the complete
  # driver package is then installed by Windows itself at its first start.
  # First of all the disk driver, and with it everything or nothing: without
  # its package Windows does not finish the installation of the driver.
  dst="$(dirname "$(dirname "$drv")")/Drivers/hcimig-virtio"
  if ! win_put_dir "$src" "$dst/viostor" || ! win_put "$(ci "$src" viostor.sys)" "$drv/viostor.sys"; then
    rm -rf -- "$dst"
    WIN_VIRTIO_WHY="the VirtIO disk driver could not be copied into the system: $(room_words "$drv")"
    return
  fi
  for d in vioscsi netkvm balloon vioserial; do
    f=$(ci "$tools" "$d" "$folder" "$arch") || continue
    win_put_dir "$f" "$dst/$d" || log "Windows: the driver package $d could not be copied into the system ($(room_words "$dst")); it comes with the platform's tools"
  done
  # Windows before Vista has no driver of its own for the platform's USB 3.0
  # controller (PCI 1033:0194), and the tools are not installed there by
  # hcimig. The tools image carries the maker's driver for it (one folder
  # for every Windows; it names that device and is signed by Microsoft), so
  # it goes next to the others and Windows installs it by itself.
  case "$ver" in
    5.*) f=$(ci "$tools" nusb3 "$arch") && ci "$f" nusb3xhc.inf >/dev/null && win_put_dir "$f" "$dst/nusb3" &&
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
    win_put_dir "$src" "$dst" || { WIN_NETKVM_WHY="the VirtIO network driver could not be copied into the system: $(room_words "$win")"; return; }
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
  local sw=$1 reg cur rc
  cur=$(hivexget "$sw" '\Microsoft\Windows\CurrentVersion' DevicePath 2>/dev/null | tr -d '\r' | head -1)
  case "$cur" in *hcimig-virtio*) return 0 ;; esac
  [ -n "$cur" ] || cur='%SystemRoot%\inf'
  cur="$cur;%SystemRoot%\\Drivers\\hcimig-virtio\\viostor;%SystemRoot%\\Drivers\\hcimig-virtio\\vioscsi;%SystemRoot%\\Drivers\\hcimig-virtio\\netkvm;%SystemRoot%\\Drivers\\hcimig-virtio\\balloon;%SystemRoot%\\Drivers\\hcimig-virtio\\vioserial"
  # sw is <Windows>/System32/config/SOFTWARE.
  [ -d "$(dirname "$(dirname "$(dirname "$sw")")")/Drivers/hcimig-virtio/nusb3" ] && cur="$cur;%SystemRoot%\\Drivers\\hcimig-virtio\\nusb3"
  reg=$(mktemp)
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[HKEY_LOCAL_MACHINE\\SOFTWARE\\Microsoft\\Windows\\CurrentVersion]\r\n"DevicePath"=hex(2):%s,00,00\r\n\r\n' "$(utf16hex "$cur")" > "$reg"
  hive_merge "$sw" SOFTWARE "$reg"; rc=$?
  rm -f "$reg"; return "$rc"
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
  if hive_merge "$sw" SOFTWARE "$reg"; then
    rm -f "$reg"; WIN_TRUST=1
    log "driver signatures: this Windows (version $ver) cannot check the signature of the platform's drivers on its own (the roots of their authority are missing in a Windows of this age without root updates). The certificates the tools image carries for it are added to the machine's certificate stores, as the platform's installer does:$added${kept:+ (there already:$kept)}. Undo: certmgr.msc (Computer account), delete them there"
    fact registry driver_trust "added:$added"
    return 0
  fi
  rm -f "$reg"
  warn "driver signatures: the certificates could not be written ($HIVE_WHY); Windows will ask for the copied drivers it cannot check"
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
  # A script that is cut in the middle must never be there to run.
  [ "$(room_on "$tmp")" -gt 16384 ] || { warn "first start: this Windows' volume is full ($(room_words "$tmp")): nothing is placed there for the first start"; return 1; }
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
# The version is looked for by its number alone: "ver" says the word before it
# in Windows' own language ("versie 5.1.2600" in Dutch).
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
    'ver | find " 5." >nul && set OWN=none' \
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
    'if not defined PARTS echo %DATE% %TIME% hcimig: first start: the rights were not set offline either, so nothing at all is run from %FB%: the fixed network settings, the disk policy, the shadow storage and the device settings are not done. Do them by hand >> "%LOG%"'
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
[ -z "$HCIMIG_REP_LATE" ] || RETRY=""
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
# How the install ended has to arrive: left for hcimig-report later, which
# runs this script again with these words (run-once.sh, finish).
case "$EV" in ok|gave-up)
  if [ -n "$sent" ] || [ -n "$over" ]; then rm -f "$D/later-$EV"
  else printf '%s\n' "$EV" "$TRY" "$STATUS" "$SECS" "$FROM" "$WRAP" > "$D/later-$EV"; fi ;;
esac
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
# How the first start ended has to arrive: written down before it is tried,
# taken back when it did. What is left, hcimig-report later says again at the
# end of the first-start script, by running this script with these words.
$mark = Join-Path $fb ('later-' + $Event)
if (('ok', 'gave-up', 'up', 'old-ok', 'old-left', 'old-failed') -contains $Event) {
  $ml = @($Event, $Try, $Exit, $Stage, $Boot)
  foreach ($k in @('HCIMIG_REP_LOG', 'HCIMIG_REP_SECS', 'HCIMIG_REP_INST')) { $v = [Environment]::GetEnvironmentVariable($k); if ($v) { $ml += 'env ' + $k + '=' + $v } }
  Set-Content -Path $mark -Value $ml
}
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
if ($env:HCIMIG_REP_LATE) { $rt = '' }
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
      if ((0, 3) -contains $st) { Remove-Item $mark; exit 0 }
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
  if ($done) { Remove-Item $mark; break }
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
  local root=$1 tools dst unit f rc="" t n
  local -a files=()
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
  for f in install.sh VMOptimizationToolsLinux.tar.gz busybox_x64 busybox_x86 sangfor-uos-ca-certificates.deb; do
    [ -f "$tools/$f" ] && files+=("$tools/$f")
  done
  # Only systems with dpkg can take the .deb path of the installer.
  { [ -e "$root/usr/bin/dpkg" ] || [ -e "$root/bin/dpkg" ]; } && [ -f "$tools/VMOptimizationTools.deb" ] && files+=("$tools/VMOptimizationTools.deb")
  # A system started with a file system that these copies have filled misses
  # more than the tools.
  if ! mkdir -p "$dst" 2>/dev/null || ! win_room "$dst" "${files[@]}" || ! cp -f "${files[@]}" "$dst/" 2>/dev/null; then
    rm -rf -- "$dst"
    warn "guest tools: not installed by hcimig: their installer does not fit into /var/lib of this system ($(( $(room_on "$root/var/lib") / 1024 )) MB free). Make room on the new VM, then install the platform's tools by hand"
    fact tools state "not scheduled: no room in /var/lib"; return
  fi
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
# finish: the install is over (its status is $1). A last report that reached
# nobody is said again first, for a day at most (hcimig-report later): the
# new VM may have been started without its network. Then everything hcimig
# placed goes. The unit and the rc.local lines go only here: a restart in
# between comes back to this, and while the installer runs the unit's file
# has to stay: the installer reloads systemd, and a running unit whose file
# is gone is left with systemd's defaults (on the lab its time limit became
# 90 seconds and the installer was stopped in the middle, Rocky 9.6,
# 2026-12-03).
finish() {
  if [ -x "$D/hcimig-report" ] && ls "$D"/later-* >/dev/null 2>&1; then
    "$D/hcimig-report" later "$D" sh "$D/report.sh" </dev/null >> "$LOG" 2>&1
  fi
  systemctl disable hcimig-vmtools.service >/dev/null 2>&1
  rm -f "$U" /etc/systemd/system/multi-user.target.wants/hcimig-vmtools.service
  for f in /etc/rc.d/rc.local /etc/rc.local /etc/init.d/after.local; do
    [ -f "$f" ] && [ ! -L "$f" ] && grep -q 'hcimig-vmtools' "$f" 2>/dev/null && sed -i '/hcimig-vmtools/d' "$f"
  done
  # The report code goes, whatever the result.
  rm -f "$D/report.conf" "$D/report.sh" "$D/hcimig-report" "$D/ended" "$D"/.report-* "$D"/later*
  # Installed: the copies are not needed any more. Failed three times: they
  # stay, so the installer can be run by hand.
  [ "$1" = 0 ] && cd / && rm -rf "$D"
  exit 0
}
[ -f "$D/ended" ] && finish "$(cat "$D/ended")"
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
echo "$rc" > "$D/ended"
if [ "$rc" = 0 ]; then rep ok "$n" "$rc" "$secs" "$l0" done; else rep gave-up "$n" "$rc" "$secs" "$l0" left-for-a-run-by-hand; fi
finish "$rc"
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
    if [ -f "$root/$rc" ]; then put_text "$t" "$root/$rc"
    else { cat "$t" > "$root/$rc" && chmod 0755 "$root/$rc"; } 2>/dev/null || { rm -f "$root/$rc"; false; }; fi
    n=$?; rm -f "$t"
    if [ "$n" != 0 ]; then
      rm -rf -- "$dst"
      warn "guest tools: not installed by hcimig: /$rc, which would start their installer, could not be written. Install the platform's tools by hand after the first start"
      fact tools state "not scheduled: /$rc could not be written"; return
    fi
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
  local root=$1 cs=$2 tools win dst e hive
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
  # Everything of the image except the Linux packages.
  local -a parts=()
  for e in "$tools"/*; do
    case "${e##*/}" in
      *.deb|*.tar.gz|ModulesUpdate|busybox_*|install.sh|README*|LinuxUpdate.XML) ;;
      *) parts+=("$e") ;;
    esac
  done
  if ! win_room "$win" "${parts[@]}"; then
    warn "guest tools: not installed by hcimig: the installer needs $(du -cmL "${parts[@]}" 2>/dev/null | awk 'END{print $1}') MB on this Windows' volume and $(room_words "$win"). Make room on the new VM, then install the platform's tools by hand"
    fact tools state "not scheduled: no room on the volume"; return
  fi
  win_fresh_dir "$win" hcimig-vmtools || { warn "guest tools: the folder for the installer could not be made new in the system; the tools are not installed by hcimig"; return; }
  dst=$WIN_DIR
  if ! cp -rf "${parts[@]}" "$dst/" 2>/dev/null || [ ! -f "$dst/VMOptimizationTools.exe" ]; then
    rm -rf -- "$dst"
    warn "guest tools: the installer could not be copied into the system; install the platform's tools by hand"; return
  fi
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
    'ver | find " 10." >nul && set PNPNEW=1' \
    'if exist "%VIOSER%" echo %DATE% %TIME% hcimig: adding the serial-port driver first; if Windows does not take it here, the installer below brings its own >> "%LOG%"' \
    'if exist "%VIOSER%" if "%PNPNEW%"=="1" pnputil /add-driver "%VIOSER%" /install >> "%LOG%" 2>&1' \
    'if exist "%VIOSER%" if "%PNPNEW%"=="0" pnputil -i -a "%VIOSER%" >> "%LOG%" 2>&1' \
    'rem Windows Vista / Server 2008: the installer is a 32-bit program there and, run by the system account, puts the disk driver' \
    'rem where the 64-bit Windows does not look for it ("Failed to install FastIO disk driver"). A driver Windows already has passes.' \
    'set WLH=0' \
    'ver | find " 6.0." >nul && set WLH=1' \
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
# win_cpu_drivers ROOT HIVE CS REGFILE: the processor's own drivers of a
# Windows before Vista / Server 2008 (intelppm.sys, processr.sys, AMD's). They
# set the power states of a processor by its special registers. A virtual
# processor may refuse that, or is of another make than the old one, and the
# driver then stops Windows: at the start, soon after the desktop, or at a
# shutdown (Microsoft about Virtual PC; Red Hat bug 737600, an XP from a
# laptop on KVM). Without them such a Windows runs as before: a virtual
# machine has no power states of its own to set.
#
# So every driver this Windows names for a processor it knew is switched off
# (Start=4), and with them the two it takes by itself for a processor it meets
# for the first time, Intelppm and Processor, also where they are not there
# yet: in Red Hat's case Intelppm stood at 4, and Windows stopped in
# processr.sys until there was a key Processor with Start=4 as well. Nothing is
# deleted. Setting up the new processor may switch one on again, so the script
# of the first start looks at them too.
#
# From Vista on they are left alone: switching them off there broke a Windows
# 10 (Red Hat bug 1372668). So are they on a new machine that is a real one.
CPU_CLASS='{50127DC3-0F36-415E-A6CC-4CB3BE910B65}'
HW_CPU=""
win_cpu_drivers() {
  local root=$1 hive=$2 cs=$3 reg=$4 win swh bld key dev inst svc st names="Intelppm Processor" was=""
  HW_CPU=""
  grep -qw hypervisor "${CPUINFO:-/proc/cpuinfo}" || return 0
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) && bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  [ -n "${bld:-}" ] && [ "$bld" -lt 6000 ] || return 0
  key="\\$cs\\Enum\\ACPI"
  while IFS= read -r dev; do
    [ -n "$dev" ] || continue
    while IFS= read -r inst; do
      [ -n "$inst" ] || continue
      st=$(hivexget "$hive" "$key\\$dev\\$inst" ClassGUID 2>/dev/null | tr -d '\r')
      [ "${st^^}" = "$CPU_CLASS" ] || continue
      svc=$(hivexget "$hive" "$key\\$dev\\$inst" Service 2>/dev/null | tr -d '\r')
      # A name is a word here: the list and the script take it as one.
      case "$svc" in ''|*[!A-Za-z0-9_.-]*) continue ;; esac
      case " ${names,,} " in *" ${svc,,} "*) ;; *) names="$names $svc" ;; esac
    done < <(printf 'cd %s\nls\n' "$key\\$dev" | hivexsh "$hive" 2>/dev/null | tr -d '\r')
  done < <(printf 'cd %s\nls\n' "$key" | hivexsh "$hive" 2>/dev/null | tr -d '\r')
  for svc in $names; do
    st=$(hivexget "$hive" "\\$cs\\Services\\$svc" Start 2>/dev/null | tr -dc '0-9')
    was="$was${was:+, }$svc (${st:-not there})"
    [ "$st" = 4 ] || printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Services\\%s]\r\n"Start"=dword:00000004\r\n\r\n' "$cs" "$svc" >> "$reg"
  done
  HW_CPU=1; HW_SCHEDULED=1
  log "processor drivers: switched off in this Windows (build $bld), which a driver made for a real processor can stop with a blue screen on a virtual one. Their Start value before: $was. The first start looks at them once more (%SystemRoot%\\Temp\\hcimig-hw.log). Undo: put the old Start value back under Services"
  fact registry processor_drivers "off (Start=4), before: $was"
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
    'rem And it keeps the drivers of a real processor switched off (Services, Start 4).' \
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
  [ -n "${HW_CPU:-}" ] && printf '%s\r\n' 'call :cpu'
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
    ':cpu' \
    'call :cpuoff Intelppm' \
    'call :cpuoff Processor' \
    "for /f \"delims=\" %%D in ('reg query \"HKLM\\SYSTEM\\CurrentControlSet\\Enum\\ACPI\" 2^>nul ^| findstr /i /b /c:\"HKEY_\"') do for /f \"delims=\" %%I in ('reg query \"%%D\" 2^>nul ^| findstr /i /b /c:\"HKEY_\"') do if /i not \"%%I\"==\"%%D\" call :cpudev \"%%I\"" \
    'goto :eof' \
    ':cpudev' \
    "reg query \"%~1\" /v ClassGUID 2>nul | findstr /i /c:\"$CPU_CLASS\" >nul || goto :eof" \
    "for /f \"tokens=3\" %%S in ('reg query \"%~1\" /v Service 2^>nul ^| findstr /i \"Service\"') do call :cpuoff \"%%S\"" \
    'goto :eof' \
    ':cpuoff' \
    'set ST=' \
    "for /f \"tokens=3\" %%S in ('reg query \"HKLM\\SYSTEM\\CurrentControlSet\\Services\\%~1\" /v Start 2^>nul ^| findstr /i \"Start\"') do set ST=%%S" \
    'if not defined ST goto :eof' \
    'if "%ST%"=="0x4" goto :eof' \
    'reg add "HKLM\SYSTEM\CurrentControlSet\Services\%~1" /v Start /t REG_DWORD /d 4 /f >nul 2>&1 && echo %DATE% %TIME% hcimig: the processor driver %~1 is switched off from the next start of Windows on, it was Start %ST% >> "%HWLOG%"' \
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

# win_crash_screen HIVE CS: a Windows that stops at its first start restarts
# by itself, and after the second time it shows its repair, which has no
# driver for a VirtIO disk and finds no Windows. The stop code, the one line
# that says why, is then gone. So the automatic restart is off until the first
# start has ended well; the first-start script puts back what the source had.
CRASH_SCHEDULED=""; CRASH_OLD=""
win_crash_screen() {
  CRASH_SCHEDULED=""
  CRASH_OLD=$(hivexget "$1" "\\$2\\Control\\CrashControl" AutoReboot 2>/dev/null | tr -dc '0-9' | cut -c1-9)
  [ "$CRASH_OLD" = 0 ] || CRASH_SCHEDULED=1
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
    'if errorlevel 1 echo %DATE% %TIME% hcimig: the policy could not be put back: it stays online; set it with diskpart, command san >> "%DKLOG%"' \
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
# winnet), then the services stopped for the final copy (win_back_services),
# then the platform's tools (TOOLS_SCHEDULED), or, on a Windows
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
# Windows without PowerShell 2.0 sends with hcimig's own program alone.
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

# win_back_services HIVE CS: the services hcimig stopped on the source
# before the final copy (option start_services, the agent's own list: a
# service before those that depend on it). The first start starts them as
# soon as the network is set. Left to Windows, one with "Automatic (Delayed
# Start)", as SQL Server's setup makes it since 2022, came two minutes after
# the others (the lab: 141 of 432 s without the service), and one that
# somebody had started by hand did not come at all. How they start is not
# changed. On a node of a failover cluster the cluster starts its own, which
# are set to manual.
win_back_services() {
  local hive=$1 cs=$2 n out="" clus
  clus=$(hivexget "$hive" "\\$cs\\Services\\ClusSvc" Start 2>/dev/null)
  for n in $(opt start_services ''); do
    case "$n" in *[!A-Za-z0-9_.\$-]*) continue ;; esac
    case "$clus" in *2) case "$(hivexget "$hive" "\\$cs\\Services\\$n" Start 2>/dev/null)" in *3) continue ;; esac ;; esac
    out="$out $n"
  done
  printf '%s' "${out# }"
}

FIRSTBOOT_PLACED=""
firstboot_windows() {
  local root=$1 cs=$2 reg=$3 win fb up="" psold="" swh bld="" svcs="" n K='HKEY_LOCAL_MACHINE\SYSTEM'
  FIRSTBOOT_PLACED=""
  win=$(ci "$root" Windows) || win=$(ci "$root" WINNT) || return 0
  [ -z "$(opt start_services '')" ] || svcs=$(win_back_services "$(ci "$win" System32 config SYSTEM)" "$cs")
  [ -n "$TOOLS_SCHEDULED$NET_SCHEDULED${NETKVM_SCHEDULED:-}${HW_SCHEDULED:-}${VSS_SCHEDULED:-}${DISKS_SCHEDULED:-}${CRASH_SCHEDULED:-}${OLDTOOLS_SCHEDULED:-}$svcs" ] || return 0
  # The reporter script needs PowerShell 2.0. Vista has none, Server 2008
  # has 1.0 or none, a Server Core may have none: there hcimig's own program
  # writes the report too (hcimig-report self). Without that program such a
  # system gets no reporter and is not asked for a report it cannot send.
  WIN_OWN_REPORT=""; WIN_NT60=""
  swh=$(ci "$win" System32 config SOFTWARE 2>/dev/null) &&
    bld=$(hivexget "$swh" '\Microsoft\Windows NT\CurrentVersion' CurrentBuildNumber 2>/dev/null | tr -dc '0-9')
  [ -n "$bld" ] && [ "$bld" -lt 7600 ] && WIN_NT60=1
  if ! ci "$win" System32 WindowsPowerShell v1.0 powershell.exe >/dev/null 2>&1 ||
     { [ -n "$WIN_NT60" ] && { psold=$(win_ps_major "$swh"); [ "${psold:-0}" -lt 2 ]; }; }; then
    psold="this Windows has no PowerShell 2.0 or newer, which the reporter needs"
  else psold=""; fi
  if [ -n "$psold" ] && ls "$TOOLS_REPORT_PROGS/windows${WIN_NT60:+60}"-* >/dev/null 2>&1; then psold=""; WIN_OWN_REPORT=1; fi
  win_fresh_dir "$win" hcimig-firstboot && fb=$WIN_DIR || { warn "first start: could not create the folder for the one-time script${DISKS_SCHEDULED:+; the new-disk policy of this Windows stays \"online\" (set it back with diskpart, command san)}"; return 0; }
  # A Windows before Vista cannot keep the report code from its other users
  # itself (own_cmd_lines: no icacls): only one where the adaptation can gets it.
  [ -z "$psold" ] && [ "${bld:-6000}" -lt 6000 ] && ! win_lock_tree "$fb" &&
    psold="this Windows cannot keep the report code from its other users, and on this file system the adaptation cannot either"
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
    elif [ -n "${DISKS_SCHEDULED:-}" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-disks.log'
    elif [ -n "$svcs" ]; then
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-services.log'
    else
      printf '%s\r\n' 'set LOG=%SystemRoot%\Temp\hcimig-oldtools.log'
    fi
    printf '%s\r\n' 'set FB=%SystemRoot%\Temp\hcimig-firstboot'
    # The folder's owner and rights, before anything in it is called.
    if [ "$TOOLS_SCHEDULED" = windows ]; then own_cmd_lines tools; else own_cmd_lines; fi
    # up: no tools install, and the manager gave a report code.
    if [ "$TOOLS_SCHEDULED" != windows ] && [ -n "$(opt tools_report_token '')" ] && [ -n "$(opt tools_report_url '')" ] && [ -z "$psold" ]; then up=1; fi
    if [ "$TOOLS_SCHEDULED" = windows ] || [ -n "$up" ]; then
      # The report code: readable by SYSTEM and Administrators only (by
      # their SIDs, the same in every language of Windows). Where that
      # cannot be set, the code is removed and nothing is reported. Before
      # Vista (OWN=none) it has these rights from the adaptation, or goes.
      printf '%s\r\n' \
        'set REP=rem' \
        'if "%OWN%"=="none" if not "%OFF%"=="ok" if exist "%FB%\report.conf" del /f /q "%FB%\report.conf" >nul 2>&1' \
        'if not "%OWN%"=="none" if exist "%FB%\report.conf" icacls "%FB%\report.conf" /reset >nul 2>&1 || del /f /q "%FB%\report.conf" >nul 2>&1' \
        'if not "%OWN%"=="none" if exist "%FB%\report.conf" icacls "%FB%\report.conf" /inheritance:r /grant:r *S-1-5-18:F *S-1-5-32-544:F >nul 2>&1 || del /f /q "%FB%\report.conf" >nul 2>&1' \
        "$(if [ -n "$WIN_OWN_REPORT" ]; then echo 'if not "%OWN%"=="failed" if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.exe" set REP="%FB%\hcimig-report.exe" self'
           else echo 'if not "%OWN%"=="failed" if exist "%FB%\report.conf" if exist "%FB%\hcimig-report.ps1" set REP=%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe -NoProfile -NonInteractive -ExecutionPolicy Bypass -File "%FB%\hcimig-report.ps1"'; fi)"
      # A start of Windows while the last report is still tried (:late).
      printf '%s\r\n' 'if exist "%FB%\hcimig-late.flag" goto late'
    fi
    # A start of Windows that comes while the old-tools part runs: the
    # parts before it are done (oldtools_cmd_lines).
    [ -n "${OLDTOOLS_SCHEDULED:-}" ] && printf '%s\r\n' 'if exist "%FB%\hcimig-parts-done.flag" goto remove'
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
        'ver | find " 10." >nul && set NKNEW=1' \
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
    if [ -n "$svcs" ]; then
      # "sc start" does not wait for the service. One that Windows has
      # started already is said so (1056), nothing more.
      printf '%s\r\n' "echo %DATE% %TIME% hcimig: starting the services that were stopped on the old machine before the final copy: $svcs >> \"%SystemRoot%\\Temp\\hcimig-services.log\""
      for n in $svcs; do
        printf '%s\r\n' "sc start \"$n\" >> \"%SystemRoot%\\Temp\\hcimig-services.log\" 2>&1"
      done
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
    # This Windows has come up: a stop restarts it again (win_crash_screen).
    [ -n "${CRASH_SCHEDULED:-}" ] && printf '%s\r\n' \
      "$(if [ -n "$CRASH_OLD" ]; then echo 'reg add "HKLM\SYSTEM\CurrentControlSet\Control\CrashControl" /v AutoReboot /t REG_DWORD /d '"$CRASH_OLD"' /f >> "%LOG%" 2>&1'
         else echo 'reg delete "HKLM\SYSTEM\CurrentControlSet\Control\CrashControl" /v AutoReboot /f >> "%LOG%" 2>&1'; fi)" \
      'if errorlevel 1 echo %DATE% %TIME% hcimig: first start: the automatic restart after a stop of Windows could not be put back: set it in System Properties, Startup and Recovery >> "%LOG%"'
    # The old platform's tools, last of all (oldtools).
    [ -n "${OLDTOOLS_SCHEDULED:-}" ] && oldtools_cmd_lines
    if [ "$TOOLS_SCHEDULED" = windows ] || [ -n "$up" ]; then
      # A last report that reached nobody (the new VM may have been started
      # without its network) is said again, for a day at most. Never from a
      # folder that others may write to.
      printf '%s\r\n' \
        ':late' \
        'if not "%OWN%"=="failed" if exist "%FB%\later-*" if exist "%FB%\hcimig-report.exe" echo late > "%FB%\hcimig-late.flag"' \
        'if not "%OWN%"=="failed" if exist "%FB%\hcimig-late.flag" if exist "%FB%\report.conf" "%FB%\hcimig-report.exe" later "%FB%" %REP% <nul >> "%LOG%" 2>&1'
    fi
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
    if [ -n "$psold" ]; then log "guest tools: the install does not report to the manager ($psold); the result is in %SystemRoot%\\Temp\\hcimig-vmtools.log"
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
  elif [ "$(findmnt -n -o FSTYPE -T "$fb" 2>/dev/null | tail -n 1)" = vfat ]; then
    fact registry folder_rights "none: FAT32"
    log "first start: this Windows stands on FAT32, which has no rights: its users can change every file of it, the first-start script too"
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
  if [ -n "${CRASH_SCHEDULED:-}" ]; then
    regchain "$K" "$cs" Control CrashControl >> "$reg"
    printf '[%s\\%s\\Control\\CrashControl]\r\n"AutoReboot"=dword:00000000\r\n\r\n' "$K" "$cs" >> "$reg"
    log "first start: should this Windows stop with an error, the stop code stays on the console (no automatic restart); when the first start has ended well that is set back"
    fact registry crash_screen "stays at the first start, then back to: ${CRASH_OLD:-no value}"
  fi
  FIRSTBOOT_PLACED=1
  [ -z "$svcs" ] || log "Windows: the first start starts the services that hcimig stopped before the final copy, as soon as the network is set: $svcs"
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
    log "old platform tools: the registry could not be changed, so the services named above are not disabled: they keep their automatic start ($OLDTOOLS_DISABLED)"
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
      edit_inplace "$f" -E 's/^([[:space:]]*enabled[[:space:]]*=[[:space:]]*)1/\10/' || continue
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
^(Citrix (XenServer|VM|Hypervisor) |XenServer |XCP-ng ).*(Tools|Management Agent|Guest Agent)~Xen guest tools (Citrix, XenServer, XCP-ng)~manual
^AWS PV Drivers~AWS PV Drivers (Amazon EC2)~manual
^Oracle (VM )?VirtualBox Guest Additions~VirtualBox Guest Additions~manual
^(Parallels|Virtuozzo) Tools~Parallels Tools~manual'
# The last two are of Tools up to 5.x (the time of XP, Server 2003 and 2008).
OT_VMW_SERVICES=(VMTools VGAuthService vm3dservice GISvc VMwareCAFCommAmqpListener VMwareCAFManagementAgentHost VMUpgradeHelper "VMware Physical Disk Helper Service")

# ot_signin WINDIR SOFTWAREHIVE: a library of VMware Tools in the sign-in
# process of a Windows before Vista / Server 2008. Such a Windows loads
# libraries that programs name under Winlogon\Notify into winlogon (Vista took
# this away). VMware's, VMUpgradeAtShutdownWXP.dll, asks the VMware host at
# each shutdown with an instruction only VMware answers: elsewhere winlogon
# ends, and Windows stops with c000021a. Reported from KVM (Red Hat bug
# 890497), Hyper-V and Proxmox; the services have no part in it. So its entry
# goes from that list to a key beside it, with all it holds. The file stays:
# VMware's uninstaller needs it.
ot_signin() {
  local win=$1 sw=$2 key='\Microsoft\Windows NT\CurrentVersion\Winlogon' K='HKEY_LOCAL_MACHINE\SOFTWARE' sub dll f reg out=""
  reg=$(mktemp); printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s%s\\hcimig-Notify]\r\n\r\n' "$K" "$key" > "$reg"
  while IFS= read -r sub; do
    case "$sub" in ''|*[!A-Za-z0-9_.\ -]*) continue ;; esac
    dll=$(hivexget "$sw" "$key\\Notify\\$sub" DllName 2>/dev/null | tr -d '\r' | head -1)
    dll=${dll##*[\\/]}
    # VMware's by its name, or by what the file says of its maker.
    case "${dll,,}" in
      '') continue ;;
      vmupgradeatshutdown*) ;;
      *) f=$(ci "$win" System32 "$dll" 2>/dev/null) && [ -f "$f" ] && tr -d '\000' < "$f" 2>/dev/null | grep -qaF 'CompanyNameVMware' || continue ;;
    esac
    hivexregedit --export --prefix "$K" "$sw" "$key\\Notify\\$sub" 2>/dev/null | tr -d '\r' | grep '^[[@"]' | sed 's/^\(\[.*\\Winlogon\\\)Notify\\/\n\1hcimig-Notify\\/; s/$/\r/' >> "$reg"
    printf '\r\n[-%s%s\\Notify\\%s]\r\n\r\n' "$K" "$key" "$sub" >> "$reg"
    out="$out${out:+, }$sub ($(ot_line "$dll" 80))"
  done < <(printf 'cd %s\nls\n' "$key\\Notify" | hivexsh "$sw" 2>/dev/null | tr -d '\r')
  if [ -n "$out" ]; then
    if hive_merge "$sw" SOFTWARE "$reg"; then
      log "old platform tools: a library of VMware Tools is taken out of the sign-in process of this Windows, which it would stop with a blue screen at each shutdown off VMware: $out. Its entry was moved, with its values, from Winlogon\\Notify to Winlogon\\hcimig-Notify (SOFTWARE); the file stays, VMware's uninstaller needs it"
      fact oldtools signin "taken out: $out"
    else
      warn "Windows: a library of VMware Tools in the sign-in process could not be taken out ($HIVE_WHY): $out. This Windows may stop with a blue screen at each shutdown. On the new VM, rename that file in System32 and restart"
    fi
  fi
  rm -f "$reg"
}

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
  [ -z "$off" ] && [ -n "$bld" ] && [ "$bld" -lt 6000 ] && ot_signin "$win" "$sw"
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
        for svc in "${OT_VMW_SERVICES[@]}"; do
          st=$(hivexget "$hive" "\\$cs\\Services\\$svc" Start 2>/dev/null | tr -dc '0-9')
          ty=$(hivexget "$hive" "\\$cs\\Services\\$svc" Type 2>/dev/null | tr -dc '0-9')
          [ "$st" = 2 ] || continue
          case "$ty" in 16|32|272|288) ;; *) continue ;; esac
          printf '[HKEY_LOCAL_MACHINE\\SYSTEM\\%s\\Services\\%s]\r\n"Start"=dword:00000004\r\n\r\n' "$cs" "$svc" >> "$reg"
          OLDTOOLS_DISABLED="$OLDTOOLS_DISABLED${OLDTOOLS_DISABLED:+, }$svc"
        done
        [ -n "$OLDTOOLS_DISABLED" ] && { log "old platform tools: $prod: services set to disabled (they were automatic): $OLDTOOLS_DISABLED"; fact oldtools disabled "$OLDTOOLS_DISABLED"; }
        if [ -n "$bld" ] && [ "$bld" -lt 6000 ]; then
          ot_queue manual "$prod" "$ver" "Windows older than Vista / Server 2008 (build $bld): hcimig uninstalls nothing there${OLDTOOLS_DISABLED:+; its services are set to disabled}: uninstall it at the new VM's console. Where VMware's uninstaller refuses to run off VMware, it can stay: nothing of it runs"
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
$known = @('VMTools', 'VGAuthService', 'vm3dservice', 'GISvc', 'VMwareCAFCommAmqpListener', 'VMwareCAFManagementAgentHost', 'VMUpgradeHelper', 'VMware Physical Disk Helper Service')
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
  try { foreach ($l in @(Get-Content (Join-Path $fb 'hcimig-oldtools.conf'))) { if ($l -match '^disabled=(.*)$') { $names = $Matches[1].Split(',') } } } catch {}
  foreach ($n in $names) {
    $n = $n.Trim()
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
  if ($lost.Count -gt 0) { $stage += ',net-changed'; Say ('check the network of this system: after the uninstall these addresses are no longer on their cards: ' + [string]::Join(' ', $lost)) }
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
# win_xen_out HIVE CS REGFILE: a Windows with the drivers of XenServer or
# XCP-ng. They put xenfilt (older ones scsifilt) in front of every device of
# the classes System and IDE controllers, and xen.sys, which it needs, does not
# start on a processor that does not say Xen. Windows then starts no device of
# these classes, the disk's controller among them: stop 0x7B, with the right
# disk driver in place. So on the new VM these names are taken out of the two
# lists and the Xen services are disabled: the same classes, names and
# services as XCP-ng's own repair of such a Windows (XenBootFix). Drivers and
# programs stay; what was there goes into the record.
XEN_FILTERS=" xenfilt scsifilt "
XEN_SERVICES="xenagent xenbus xenbus_monitor xencons xencons_monitor xendisk xenfilt xenhid xeniface XenInstall xennet XenSvc xenvbd xenvif xenvkbd"
XEN_OUT=""
win_xen_out() {
  local hive=$1 cs=$2 reg=$3 class label v key f st svc was="" off="" K='HKEY_LOCAL_MACHINE\SYSTEM'
  local -a old=() left=()
  XEN_OUT=""
  grep -qi xen /sys/hypervisor/type 2>/dev/null && return 0   # the new machine is a Xen one itself
  while read -r class label; do
    key="\\$cs\\Control\\Class\\$class"
    for v in UpperFilters LowerFilters; do
      mapfile -t old < <(hivexget "$hive" "$key" "$v" 2>/dev/null | tr -d '\r' | grep .)
      left=()
      for f in "${old[@]}"; do case "$XEN_FILTERS" in *" ${f,,} "*) ;; *) left+=("$f") ;; esac; done
      [ "${#left[@]}" = "${#old[@]}" ] && continue
      was="$was${was:+; }$v of the class $label: ${old[*]}"
      printf '[%s%s]\r\n"%s"=' "$K" "$key" "$v" >> "$reg"
      if [ "${#left[@]}" = 0 ]; then printf -- '-\r\n\r\n' >> "$reg"
      else printf 'hex(7):' >> "$reg"; for f in "${left[@]}"; do printf '%s,00,00,' "$(utf16hex "$f")"; done >> "$reg"; printf '00,00\r\n\r\n' >> "$reg"; fi
    done
  done <<'CLASSES'
{4D36E96A-E325-11CE-BFC1-08002BE10318} hdc
{4D36E97D-E325-11CE-BFC1-08002BE10318} System
CLASSES
  [ -n "$was" ] || return 0
  for svc in $XEN_SERVICES; do
    st=$(hivexget "$hive" "\\$cs\\Services\\$svc" Start 2>/dev/null | tr -dc '0-9')
    [ -n "$st" ] && [ "$st" != 4 ] || continue
    printf '[%s\\%s\\Services\\%s]\r\n"Start"=dword:00000004\r\n\r\n' "$K" "$cs" "$svc" >> "$reg"
    off="$off${off:+, }$svc ($st)"
  done
  XEN_OUT=1
  log "Windows: the drivers of XenServer / XCP-ng in this system stand in front of its disk controllers and do not start outside Xen: Windows would stop with 0x7B. On the new VM they are taken out of these lists (what was there: $was)${off:+ and these services are disabled (their old Start value): $off}. Uninstall the Xen tools when the new VM runs well"
  fact registry xen_filters "taken out: $was"
  [ -z "$off" ] || fact registry xen_services "disabled, with the old Start value: $off"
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
#   2. otherwise when the new VM has exactly one card and the registry
#      holds exactly one fixed configuration (the same settings on several
#      interfaces, an old adapter and its successor, count as one);
#   3. otherwise, for a machine read from the boot image, by the place of
#      each card on its PCI bus, when that is clear for all (wn_places);
#   4. otherwise nothing is applied and the record names every fixed
#      configuration, for the engineer to type.
# Besides IPv4 the same script gives back, each checked afterwards (see
# wn_read and wn_more_cmd): IPv6 DNS servers (from Vista / Server 2008 on),
# WINS servers, the connection's DNS suffix, NetBIOS over TCP/IP on or off,
# and DNS registration set by hand. Not given back, only named: a fixed
# IPv6 address (found, not read whole: wn_ip6_static), a VLAN id set in the
# card's driver, adapters that are not a card (teams, virtual switches).
# Before Vista netsh has other words for all of it: "interface ip" for
# "interface ipv4", addr= for address=, dns and wins for dnsservers and
# winsservers, show address for show addresses (WN_OLD).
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
#            adapter, and on Windows before Vista IPv6 DNS servers
#   WN_GIVE  the settings besides IPv4 that the first start gives back
#            (in words): WN_WINS WINS servers, WN_SUFFIX the connection's
#            DNS suffix, WN_DNS6 IPv6 DNS servers, WN_NBT NetBIOS over
#            TCP/IP (1 on, 2 off), WN_DREG DNS registration (off|suffix);
#            before Vista also WN_IFM, for which its netsh has no word
#   WN_VIRT  the adapter's id when it is not a card (team, virtual switch,
#            VPN), else empty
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
    # Given back at the first start (wn_more_cmd).
    v=$(wn_vals "$hive" "\\$cs\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$g" NameServerList | tr '\n' ' '); v=${v% }
    [ -n "$v" ] && { WN_WINS[$WN_N]=$v; give="$give; WINS servers $v"; }
    v=$(wn_raw "$hive" "$key\\$g" Domain | head -1 | tr -cd 'A-Za-z0-9.-' | cut -c1-200)
    [ -n "$v" ] && { WN_SUFFIX[$WN_N]=$v; give="$give; DNS suffix of the connection $v"; }
    ifm=$(wn_raw "$hive" "$key\\$g" InterfaceMetric | head -1 | tr -cd '0-9' | cut -c1-4); ifm=$((10#${ifm:-0})); [ "$ifm" = 0 ] && ifm=""
    v=""; for d in $(wn_raw "$hive" "\\$cs\\Services\\Tcpip6\\Parameters\\Interfaces\\$g" NameServer | tr ', ' '\n\n' | grep ':'); do
      d=$(wn_ip6 "$d") || { log "network: \"$d\" in the IPv6 DNS servers of interface $g is not an IPv6 address; left out"; continue; }
      v="$v $d"
    done; v=${v# }
    if [ -n "$v" ] && [ "${WN_OLD:-0}" = 1 ]; then note="$note; IPv6 DNS servers $v (type them by hand: Windows older than Vista / Server 2008)"
    elif [ -n "$v" ]; then WN_DNS6[$WN_N]=$v; give="$give; IPv6 DNS servers $v"; fi
    # NetBIOS over TCP/IP: 1 on, 2 off (0, the default: as DHCP says, on for fixed settings).
    v=$(wn_raw "$hive" "\\$cs\\Services\\NetBT\\Parameters\\Interfaces\\Tcpip_$g" NetbiosOptions | head -1 | tr -cd '0-9')
    case "$v" in 1) WN_NBT[$WN_N]=1; give="$give; NetBIOS over TCP/IP on" ;; 2) WN_NBT[$WN_N]=2; give="$give; NetBIOS over TCP/IP off" ;; esac
    # "Register this connection's addresses in DNS" off, or "use this
    # connection's suffix in DNS registration" on (both not the default).
    [ "$(wn_raw "$hive" "$key\\$g" RegistrationEnabled | head -1)" = 0 ] && { WN_DREG[$WN_N]=off; give="$give; its addresses not registered in DNS"; }
    [ -z "${WN_DREG[$WN_N]}" ] && [ "$(wn_raw "$hive" "$key\\$g" RegisterAdapterName | head -1)" = 1 ] && { WN_DREG[$WN_N]=suffix; give="$give; registered in DNS also under the connection's suffix"; }
    v=${WN_IP6[$(printf '%s' "$g" | tr a-z A-Z)]:-}
    [ -n "$v" ] && note="$note; fixed IPv6 address(es) $v: not given back (the prefix length and an IPv6 gateway are not read): type them on the new card (netsh interface ipv6 add address)"
    [ "${WN_OLD:-0}" = 1 ] && [ -n "$ifm" ] && give="$give; interface metric $ifm"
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
    WN_VIRT[$WN_N]=""
    case "$pnp" in
      ""|PCI\\*|VMBUS\\*|XENVIF\\*|XENBUS\\*) ;;
      *) WN_VIRT[$WN_N]=$pnp ;;
    esac
    WN_GUID[$WN_N]=$g; WN_NAME[$WN_N]=${name:-$g}; WN_ADDR[$WN_N]=$addr; WN_GW[$WN_N]=$gw; WN_DNS[$WN_N]=$dns
    WN_GWM[$WN_N]=$gwm; WN_IFM[$WN_N]=$ifm
    WN_NOTE[$WN_N]=${note#; }; WN_SIG[$WN_N]="$addr|$gw|$dns"
    WN_N=$((WN_N+1))
  done
}

# wn_place HIVE CS K: where the card of interface K sat and what it is, as
# the boot image writes it ("0000:02:05.0 8086:100f"); nothing when Windows
# does not say it. The place is in LocationInformation of the device: from
# Vista on it ends in "(bus,device,function)", before that it is a sentence in
# the language of the system with these three numbers and no other.
wn_place() {
  local pnp loc
  pnp=$(wn_raw "$1" "\\$2\\Control\\Network\\$WIN_NETCLASS\\${WN_GUID[$3]}\\Connection" PnPInstanceId | head -1)
  loc=$(wn_raw "$1" "\\$2\\Enum\\$pnp" LocationInformation | head -1)
  [[ $loc =~ \(([0-9]+),([0-9]+),([0-9]+)\)$ ]] || [[ $loc =~ ^[^0-9]*([0-9]+)[^0-9]+([0-9]+)[^0-9]+([0-9]+)[^0-9]*$ ]] || return 0
  loc=$(printf '0000:%02x:%02x.%x' "$((10#${BASH_REMATCH[1]}))" "$((10#${BASH_REMATCH[2]}))" "$((10#${BASH_REMATCH[3]}))")
  [[ ${pnp,,} =~ ^pci\\ven_([0-9a-f]{4})\&dev_([0-9a-f]{4}) ]] && echo "$loc ${BASH_REMATCH[1]}:${BASH_REMATCH[2]}"
}
# wn_places HIVE CS K...: which card of a machine read from the boot image
# does each configuration K belong to? The image knows the cards' addresses
# and places (.nics[].pci) and not their settings, Windows the settings and
# places and not the addresses. PLACED[K] becomes the number of the card.
# Fails, with the reason in WN_WHY, unless every configuration meets
# exactly one card and no two the same: an adapter of earlier hardware, or
# buses that are numbered in another way, end here.
declare -A PLACED=()
WN_WHY=""
wn_places() {
  local hive=$1 cs=$2 k o p hits; shift 2
  PLACED=(); WN_WHY="an agent inside the source would have told"
  jq -e '[(.machine.nics // [])[] | select(.pci)] | length > 0' "$JOB" >/dev/null 2>&1 || return 1
  for k in "$@"; do
    # The same settings can stand on several interfaces: the one whose card
    # is there counts.
    hits=""
    for o in $(seq 0 $((WN_N-1))); do
      [ -z "${WN_VIRT[$o]}" ] && [ "${WN_SIG[$o]}" = "${WN_SIG[$k]}" ] || continue
      p=$(wn_place "$hive" "$cs" "$o"); [ -n "$p" ] || continue
      hits="$hits $(jq -r --arg p "$p" '(.machine.nics // []) | to_entries[] | select(.value.pci == $p) | .key' "$JOB" 2>/dev/null)"
    done
    hits=$(printf '%s\n' $hits | sort -u)
    case "$hits" in
      ''|*[!0-9]*) WN_WHY="\"${WN_NAME[$k]}\" fits $([ -n "$hits" ] && echo "more than one" || echo none) of the source's cards by its place on the PCI bus"; return 1 ;;
    esac
    case " ${PLACED[*]} " in *" $hits "*) WN_WHY="two different fixed configurations belong to the source's card $((hits + 1)) by its place on the PCI bus"; return 1 ;; esac
    PLACED[$k]=$hits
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
  local k=$1 mac=$2 n=$3 a first=1 i=1 d gw1="" g m gi=0 old=${WN_OLD:-0}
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
      if [ "$old" = 1 ] && [ "$first" = 1 ]; then
        # A gateway needs its metric there (1 is the usual one), and one that
        # is not named stays as the card has it.
        printf 'netsh interface ip set address name="%%NIC%%" source=static addr=%s mask=%s gateway=%s >> "%%NLOG%%" 2>&1 || set /a SBAD+=1\n' "${a%/*}" "${a#*/}" "${gw1:-none}${gw1:+ gwmetric=${m:-1}}"
        first=0
      elif [ "$old" = 1 ]; then
        printf 'netsh interface ip add address name="%%NIC%%" addr=%s mask=%s >> "%%NLOG%%" 2>&1 || call :has %s || set /a SBAD+=1\n' "${a%/*}" "${a#*/}" "${a%/*}"
      elif [ "$first" = 1 ]; then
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
      [ "$old" = 1 ] && { printf 'netsh interface ip add address name="%%NIC%%" gateway=%s gwmetric=%s >> "%%NLOG%%" 2>&1\n' "$g" "${m:-1}"; continue; }
      printf 'netsh interface ipv4 add route prefix=0.0.0.0/0 interface="%%NIC%%" nexthop=%s%s >> "%%NLOG%%" 2>&1\n' "$g" "${m:+ metric=$m}"
    done
    [ "$old" = 0 ] && [ -n "${WN_IFM[$k]:-}" ] && printf 'netsh interface ipv4 set interface interface="%%NIC%%" metric=%s >> "%%NLOG%%" 2>&1\n' "${WN_IFM[$k]}"
    for d in ${WN_DNS[$k]}; do
      if [ "$old" = 1 ]; then
        printf 'netsh interface ip %s dns name="%%NIC%%" %s >> "%%NLOG%%" 2>&1 || set /a SBAD+=1\n' "$([ "$i" = 1 ] && echo set || echo add)" "$([ "$i" = 1 ] && echo "source=static addr=$d" || echo "addr=$d index=$i")"
      elif [ "$i" = 1 ]; then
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
# read from getmac's "Transport Name", \Device\Tcpip_{id}, by :guid; a new
# VM that is started without its network has none there). Then
# it waits until every one is in place (looking every 3 s for 30 s), sets
# them once more if not, and logs each one: done, or FAILED (NXBAD).
wn_more_cmd() {
  local k=$1 n=$2 d i=1 t a1 a2 old=${WN_OLD:-0} sp=" " IFK='HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%' NBK='HKLM\SYSTEM\CurrentControlSet\Services\NetBT\Parameters\Interfaces\Tcpip_%NGUID%'
  local -a SETL=() CHK=() WHAT=()
  [ "$old" = 1 ] && sp="" # its reg.exe puts tabs around the kind of a value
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
    if [ "$old" = 1 ]; then
      SETL+=("netsh interface ip $([ "$i" = 1 ] && echo set || echo add) wins name=\"%NIC%\" $([ "$i" = 1 ] && echo "source=static addr=$d" || echo "addr=$d index=$i") >> \"%NLOG%\" 2>&1")
    elif [ "$i" = 1 ]; then
      SETL+=("netsh interface ipv4 set winsservers name=\"%NIC%\" source=static address=$d >> \"%NLOG%\" 2>&1")
    else
      SETL+=("netsh interface ipv4 add winsservers name=\"%NIC%\" address=$d index=$i >> \"%NLOG%\" 2>&1")
    fi
    CHK+=("netsh interface $([ "$old" = 1 ] && echo 'ip show wins' || echo 'ipv4 show winsservers') name=\"%NIC%\" 2>nul | findstr /r /c:\"[ :]$d *\$\" >nul 2>&1")
    WHAT+=("WINS server $d")
    i=$((i+1))
  done
  if [ -n "${WN_SUFFIX[$k]:-}" ]; then
    SETL+=("if defined NGUID reg add \"$IFK\" /v Domain /t REG_SZ /d ${WN_SUFFIX[$k]} /f >> \"%NLOG%\" 2>&1")
    CHK+=("reg query \"$IFK\" /v Domain 2>nul | find /i \"$sp${WN_SUFFIX[$k]}\" >nul 2>&1")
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
  if [ "$old" = 1 ] && [ -n "${WN_IFM[$k]:-}" ]; then
    SETL+=("if defined NGUID reg add \"$IFK\" /v InterfaceMetric /t REG_DWORD /d ${WN_IFM[$k]} /f >> \"%NLOG%\" 2>&1")
    CHK+=("reg query \"$IFK\" /v InterfaceMetric 2>nul | find \"$(printf '0x%x' "${WN_IFM[$k]}")\" >nul 2>&1")
    WHAT+=("interface metric ${WN_IFM[$k]}")
  fi
  printf ':more%s\n' "$n"
  printf '%s\n' "echo %DATE% %TIME% hcimig: network: \"%NIC%\" also gets: ${WN_GIVE[$k]} >> \"%NLOG%\"" 'set XTRY=0'
  if printf '%s\n' "${SETL[@]}" | grep -q NGUID; then
    printf '%s\n' 'call :guid' "if not defined NGUID echo %DATE% %TIME% hcimig: network: the interface id of \"%NIC%\" (%MAC%) is neither in getmac's answer nor found by its name: the settings kept in its own keys cannot be written >> \"%NLOG%\""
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
  # Addresses per card are known only from an agent inside the running
  # Windows. A machine read from the boot image reports the image's own
  # addresses, a VM read through its platform none.
  agent=$(jq -r 'if (.machine.platform == "windows") and ((.machine.boot_image // false) | not) and ([(.machine.nics // [])[] | (.addrs // [])[]] | length > 0) then 1 else 0 end' "$JOB" 2>/dev/null)
  wn_teams "$agent"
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
    if [ -n "${WN_PROG[$k]:-}" ]; then fact network program_adapter "${WN_NAME[$k]}"
    elif [ -n "${WN_NOTE[$k]}" ]; then fact network not_restored "${WN_NAME[$k]}: ${WN_NOTE[$k]}"; fi
  done
  # The same settings on several interfaces (an old adapter and the one
  # that replaced it) are one configuration.
  for k in $(seq 0 $((WN_N-1))); do
    [ -n "${WN_VIRT[$k]}" ] && continue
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
  fact network cards "new VM: $nnew, source: $nsrc, addresses per card from an agent: $([ "$agent" = 1 ] && echo yes || echo no)"
  if [ "${#DISTINCT[@]}" = 0 ] && wn_programs_only; then
    wn_virtual_said
    log "network: the source's cards have no fixed IPv4 settings (DHCP): nothing to give back"
    fact network state "dhcp only"
    NET_RESULT="dhcp (nothing to restore)"
    mark network ok "DHCP only: nothing to restore"; return 0
  fi
  if [ "${#DISTINCT[@]}" = 0 ]; then
    why="the fixed settings are on virtual adapters only (teams, virtual switches), which the new VM does not have"
  elif [ "$nnew" = 0 ]; then
    why="this VM has no network card"
  elif [ "$WN_OLD" = 1 ] && ! ci "$win" System32 getmac.exe >/dev/null; then # Windows 2000, XP Home
    why="this Windows has no getmac.exe, with which its first start finds the new card"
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
  elif wn_places "$hive" "$cs" "${DISTINCT[@]}"; then
    for k in "${DISTINCT[@]}"; do
      i=${PLACED[$k]}
      if [ "$i" -ge "$nnew" ]; then
        warn "network: the settings of \"${WN_NAME[$k]}\" belong to the source's card $((i + 1)), and the new VM has only $nnew card(s): not given back: $(wn_desc "$k")"
      else
        TARGET+=("$k:${NEW[$i]}")
        log "network: \"${WN_NAME[$k]}\" was the source's card $((i + 1)) (the card at the same place of its PCI bus: $(jq -r --argjson i "$i" '.machine.nics[$i].pci' "$JOB")): its settings go to the new card $((i + 1)) (${NEW[$i]})"
      fi
    done
  else
    why="this VM has $nnew network cards and nothing says which fixed configuration belongs to which card ($WN_WHY)"
  fi
  if [ -n "$why" ] || [ "${#TARGET[@]}" = 0 ]; then
    why=${why:-nothing could be matched to a card}
    for k in "${DISTINCT[@]}"; do
      warn "network: not given back, set it on the console after the first start: $(wn_desc "$k")${WN_GIVE[$k]:+; also: ${WN_GIVE[$k]}}${WN_NOTE[$k]:+; and: ${WN_NOTE[$k]}}"
    done
    wn_virtual_said
    log "network: fixed IP settings not given back: $why"
    NET_RESULT="not-restored ($why)"
    mark network skip "fixed IP settings not given back: $why"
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
  win_fresh_dir "$win" hcimig-firstboot && fb=$WIN_DIR || { for ((k=0; k<WN_N; k++)); do warn "network: not given back, set it on the console after the first start: $(wn_desc "$k")"; done; NET_RESULT="not-restored (could not write into the system)"; mark network fail "could not write into the system"; return 0; }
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
      'rem \Device\Tcpip_{...}), only when its key is there; else empty. For a card without a link' \
      'rem getmac says "Media disconnected" there: the id then comes from the registry, by the name' \
      'rem getmac gave (%NIC%), when exactly one connection has it.' \
      ':guid' \
      'set NGUID=' \
      'for /f "tokens=2 delims={}" %%g in ('"'"'getmac /v /fo csv /nh 2^>nul ^| find /i "%MAC%"'"'"') do set NGUID={%%g}' \
      'if defined NGUID goto guid_key' \
      'set NGN=0' \
      'for /f "tokens=4 delims={}" %%g in ('"'"'reg query "HKLM\SYSTEM\CurrentControlSet\Control\Network\{4D36E972-E325-11CE-BFC1-08002BE10318}" /s /f "%NIC%" /d /e 2^>nul ^| find /i "\Connection"'"'"') do set NGUID={%%g}& set /a NGN+=1' \
      'if not "%NGN%"=="1" set NGUID=' \
      'if not defined NGUID exit /b 1' \
      ':guid_key' \
      'reg query "HKLM\SYSTEM\CurrentControlSet\Services\Tcpip\Parameters\Interfaces\%NGUID%" >nul 2>&1 || set NGUID=' \
      'exit /b 0' \
      '' \
      ':has' \
      "netsh interface $([ "$WN_OLD" = 1 ] && echo 'ip show address' || echo 'ipv4 show addresses') name=\"%NIC%\" 2>nul | findstr /r /c:\"[ :]%1 *\$\" >nul" \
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
  wn_virtual_said
  short=${short#; }
  log "network: the fixed settings will be given back by themselves at the first start of this Windows (result in %SystemRoot%\\Temp\\hcimig-net.log)"
  fact network state "scheduled for the first start: $short"
  NET_RESULT="scheduled ($short)"
  mark network ok "fixed IP settings scheduled for the first start: $short"
}
# wn_teams AGENT: a team stands for the cards under it. Those have no address
# of their own, so the agent of a server with a team lists the team as a card
# and the new VM has one card for it: the team's settings belong there. Which
# virtual adapter is a team: Windows' own by its id; one of a card maker (or
# the switch of Hyper-V) when it has the gateway and every address the agent
# saw is on a virtual adapter. A VPN is not one: beside it the real card has
# an address. The others get the note why they are left out.
# WN_PROG: an adapter of a program (a VPN, VMware Workstation, WSL, Docker): made
# by software and without a gateway, which is also how the agent tells them
# (internal/source/cards.go), on a machine whose card has an address, or on a VM.
# Its settings stay with its program, and nobody has to type them: a PC with DHCP
# was to be looked at for its VPN's address (the lab, 2026-12-25).
wn_teams() {
  local k a hits listed vm real=0 vips=""
  local -a A=()
  WN_PROG=()
  vm=$(jq -r 'if (.machine.boot_image // false) then 0 elif (.machine.platform // "") | IN("vmware", "hyperv", "nutanix", "scp") then 1 else 0 end' "$JOB" 2>/dev/null)
  if [ "$1" = 1 ]; then
    for k in $(seq 0 $((WN_N-1))); do [ -z "${WN_VIRT[$k]}" ] || for a in ${WN_ADDR[$k]}; do vips="$vips ${a%%/*} "; done; done
    while read -r -a A; do
      for a in "${A[@]}"; do case "$vips" in *" $a "*) continue 2 ;; esac; done
      real=1
    done < <(jq -r '(.machine.nics // [])[] | [(.addrs // [])[] | split("/")[0] | select(test("^[0-9.]+$")) | select(startswith("169.254.") | not)] | select(length > 0) | join(" ")' "$JOB" 2>/dev/null)
  fi
  for k in $(seq 0 $((WN_N-1))); do
    [ -n "${WN_VIRT[$k]}" ] || continue
    a=${WN_ADDR[$k]%%/*}; listed=""
    if [ "$1" = 1 ]; then
      hits=$(jq --arg ip "$a" '[(.machine.nics // [])[] | select([(.addrs // [])[] | split("/")[0]] | index($ip))] | length' "$JOB" 2>/dev/null)
      listed=$hits
      case "${WN_VIRT[$k]}" in 'COMPOSITEBUS\MS_IMPLAT_MP'*) ;; *) { [ "$real" = 0 ] && [ -n "${WN_GW[$k]}" ]; } || hits=0 ;; esac
      if [ "$hits" = 1 ]; then
        log "network: \"${WN_NAME[$k]}\" ($a) is a team or a virtual switch, and the source's agent listed it in the place of the cards under it: its settings are treated like a card's (the team itself is not built again)"
        WN_VIRT[$k]=""; continue
      fi
    fi
    if [ -z "${WN_GW[$k]}" ] && { [ "$vm" = 1 ] || [ "$real$listed" = 10 ]; }; then
      case "${WN_VIRT[$k]}" in
        'COMPOSITEBUS\MS_IMPLAT_MP'*) ;;
        'ROOT\'*|'SWD\'*|'SW\'*|'BTH\'*|'COMPOSITEBUS\'*|'{'*) WN_PROG[$k]=1; continue ;;
      esac
    fi
    WN_NOTE[$k]="${WN_NOTE[$k]}${WN_NOTE[$k]:+; }not a network card but a virtual adapter (${WN_VIRT[$k]%%\\*}: a team, a virtual switch or a VPN)"
  done
}
# wn_programs_only: every fixed setting of this Windows is on an adapter of a program.
wn_programs_only() {
  local k
  for k in $(seq 0 $((WN_N-1))); do [ -n "${WN_PROG[$k]:-}" ] || return 1; done
}
# wn_virtual_said: the virtual adapters whose settings no card gets.
wn_virtual_said() {
  local k
  for k in $(seq 0 $((WN_N-1))); do
    [ -n "${WN_VIRT[$k]}" ] || continue
    if [ -n "${WN_PROG[$k]:-}" ]; then log "network: not a card but an adapter of a program (a VPN, virtual machines), nothing to give back: $(wn_desc "$k")"
    else warn "network: not given back (${WN_NOTE[$k]}): $(wn_desc "$k")"; fi
  done
}
# END winnet -------------------------------------------------------------------

# win_sds_gaps DEV: ntfs3 leaves a few bytes of old disk content in NTFS's list of
# access rights ($Secure) when it adds one to it (win_lock_tree). chkdsk /scan calls
# the list corrupt then, on a new VM where nothing is broken (Windows 10 on the lab,
# 2026-12-25). `hcimig ntfs-sds` writes the zeros that Windows has there
# (internal/source/ntfssds.go), and nothing where they are there already.
win_sds_gaps() {
  local out
  if ! out=$("$HCIMIG_BIN" ntfs-sds "$1" 2>&1); then
    warn "Windows volume $1: its list of access rights could not be looked at after the adaptation (${out:-no answer}). If chkdsk on the new VM finds a corrupt security descriptor, no file is damaged: \"chkdsk C: /spotfix\" (before Windows 8 and Server 2012 \"chkdsk C: /f\") and a restart put it right"
    return
  fi
  case "$out" in
    zeroed*) blockdev --flushbufs "$1" 2>/dev/null
             fact unmount access_rights "$1: $out" ;;
  esac
}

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
  win_sds_gaps "$dev"
  if [ "$WIN_JOURNAL" = "$dev" ]; then
    # Sets the mark that makes Windows check the volume at its next start.
    ntfsfix "$dev" >/tmp/ntfsfix.log 2>&1 || warn "Windows volume $dev could not be marked for a check at the first start ($(tail -1 /tmp/ntfsfix.log)); run chkdsk on it after the first start"
    WIN_JOURNAL=""
  fi
}

# WIN_JOURNAL: the volume whose NTFS journal was thrown away. NTFS writes a
# change of its own structures into a journal first; after a copy of a running
# machine the journal has to be applied. ntfs3 does that at the mount and does
# not write when it cannot. ntfs-3g, taken then, empties the journal and
# writes on (its option "recover", the default).
WIN_JOURNAL=""

fix_windows() { # device
  local dev=$1 cfg hive cs reg svc n=0 why=""
  win_volume_begin
  mark mount start
  umount "$P" 2>/dev/null
  if [ "$(fstype_of "$dev")" = vfat ]; then
    mount -t vfat -o rw,noatime "$dev" "$P" 2>/dev/null || { warn "Windows volume $dev (FAT32) cannot be mounted read-write; its boot-start drivers were not enabled"; mark mount fail "Windows volume $dev cannot be mounted read-write"; return; }
  elif ! why=$(mount -t ntfs3 -o rw,noatime "$dev" "$P" 2>&1) || grep -q " $P ntfs3 ro" /proc/mounts; then
    grep -q " $P ntfs3 ro" /proc/mounts && why="mounted read-only (the volume was not closed cleanly)"
    umount "$P" 2>/dev/null
    fact mount ntfs3 "not used: $(printf '%s' "${why:-no reason given}" | tr '\n' ' ' | cut -c1-160)"
    ntfs-3g.probe --readwrite "$dev" >/dev/null 2>&1; [ $? = 15 ] && WIN_JOURNAL=$dev
    mount -t ntfs-3g -o rw,remove_hiberfile "$dev" "$P" 2>/dev/null || { warn "Windows volume $dev cannot be mounted read-write; its boot-start drivers were not enabled"; mark mount fail "Windows volume $dev cannot be mounted read-write"; return; }
  fi
  fact mount os windows
  fact mount driver "$(awk -v p="$P" '$2==p{print $3}' /proc/mounts | head -1)"
  cfg=$(ci "$P" Windows System32 config) || cfg=$(ci "$P" WINNT System32 config) || { umount "$P"; mark mount skip "no Windows\\System32\\config on $dev"; return; }
  hive=$(ci "$cfg" SYSTEM) || { umount "$P"; warn "Windows on $dev: SYSTEM hive not found"; mark mount fail "SYSTEM hive not found on $dev"; return; }
  log "Windows system volume on $dev"
  if [ "$WIN_JOURNAL" = "$dev" ]; then
    warn "Windows volume $dev: the copy was made while Windows was writing, and the journal in which NTFS keeps its unfinished changes could not be applied. Files written in the last seconds before the copy may be missing or damaged; Windows is told to check this volume at its first start. For a whole copy shut the source down and copy once more"
    fact mount journal "not applied; Windows checks the volume at its first start"
  fi
  win_hibernated "$P"   # before anything is written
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
  hive_settle "$hive" SYSTEM
  [ -n "$swv" ] && hive_settle "$swv" SOFTWARE
  # The way back for hcimig's own changes; without room for it there is none.
  if ! { win_room "$cfg" "$hive" && win_put "$hive" "$hive.hcimig-bak"; }; then
    log "Windows: no room on $dev for a copy of the SYSTEM registry file as it was; it is changed without one"
    fact registry backup "none: no room on the volume"
  fi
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
  # Nor a blue screen from the drivers of a real processor.
  win_cpu_drivers "$P" "$hive" "$cs" "$reg"
  [ -n "$HW_CPU" ] && n=$((n+1))
  # The stores of the source's shadow copies that were not read.
  win_dead_stores "$P"
  # The new VM's data disks online at the first start (the new-disk policy).
  win_disks_online "$P" "$hive" "$cs" "$reg"
  [ -n "$DISKS_SCHEDULED" ] && n=$((n+1))
  # Should it stop at its first start, the reason stays on the screen.
  win_crash_screen "$hive" "$cs"
  # The old platform's tools: found, their services disabled, the
  # uninstall placed for the first start.
  win_old_tools "$P" "$hive" "$cs" "$reg"
  [ -n "$OLDTOOLS_DISABLED" ] && n=$((n+1))
  # Drivers of the old platform that keep Windows from its disk here.
  win_xen_out "$hive" "$cs" "$reg"
  [ -n "$XEN_OUT" ] && n=$((n+1))
  # One one-time service runs them all (network first).
  firstboot_windows "$P" "$cs" "$reg"
  [ "$FIRSTBOOT_PLACED" = 1 ] && n=$((n+1))
  if [ "$n" -gt 0 ] && hive_merge "$hive" SYSTEM "$reg"; then
    log "Windows: boot-start enabled for inbox storage drivers:${enabled:-} ($cs)"
    fact registry boot_start "${enabled:-}"
    mark registry ok "boot-start enabled for inbox storage drivers:${enabled:-} ($cs)"
    WINDOWS_DONE=1
    if [ "$WIN_VIRTIO" = injected ] || [ "$WIN_NETKVM" = staged ]; then
      local swh; swh=$(ci "$cfg" SOFTWARE) && { win_device_path "$swh" || warn "Windows: could not tell Windows where the other VirtIO drivers are ($HIVE_WHY); the disk driver itself is in place"; }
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
      warn "network: the fixed settings are not given back: the one-time service could not be registered"
      log "RESULT network=not-restored (the registry could not be changed)"
    elif [ -n "$NET_RESULT" ]; then
      log "RESULT network=$NET_RESULT"
    fi
    [ "$HIVE_STATE" = damaged ] || HIVE_WHY="$HIVE_WHY; it is as it was"
    warn "Windows: the registry could not be changed: $HIVE_WHY"
    mark registry fail "the registry could not be changed: $HIVE_WHY"
  fi
  rm -f "$reg"; sync
  agent_cleanup "$P" windows
  mark unmount start; umount_windows "$dev"; mark unmount ok "Windows volume unmounted and written to disk"
}

# --------------------------------------------------------------------------
# UEFI: firmware boot entries live in NVRAM and did not travel with the
# disk. Make sure the removable-media path exists so any firmware boots it.
# The firmware of a new VM has no start entry for this system and takes
# EFI/BOOT/BOOTX64.EFI. Where that is missing, the system's own loader is put
# there, with what it reads.
esp_put() { # FILE NEW: whole or not at all
  cp "$1" "$2.hcimig-new" 2>/dev/null && sync -f "$2.hcimig-new" && cmp -s "$1" "$2.hcimig-new" && mv -f "$2.hcimig-new" "$2" && return 0
  rm -f "$2.hcimig-new"; warn "ESP $ESP_DEV: ${2#"$P"} could not be written ($(mib "$(free_bytes "$P")") MiB free there)"; return 1
}
fix_esp() { # device
  local ESP_DEV=$1 dev=$1 efi boot src d f n i=0 name done=""
  mark uefi start
  fact uefi esp "$dev"
  mount -t vfat "$dev" "$P" 2>/dev/null || { mark uefi skip "ESP $dev cannot be mounted"; return; }
  efi=$(ci "$P" EFI) || { umount "$P"; mark uefi skip "ESP $dev has no EFI directory"; return; }
  fact uefi loaders "$(ls "$efi" 2>/dev/null | tr '\n' ' ')"
  if ci "$efi" BOOT BOOTX64.EFI >/dev/null; then umount "$P"; mark uefi skip "fallback loader EFI/BOOT/BOOTX64.EFI already present on $dev"; return; fi
  boot=$(ci "$efi" BOOT) || { boot="$efi/BOOT"; mkdir -p "$boot"; }
  if src=$(ci "$efi" Microsoft Boot bootmgfw.efi); then
    esp_put "$src" "$boot/BOOTX64.EFI" && done="Windows boot manager"
  else
    for d in "$efi"/*/; do
      name=$(basename "$d"); d=${d%/}
      case "$(printf '%s' "$name" | tr a-z A-Z)" in BOOT|MICROSOFT|LINUX) continue ;; esac
      if src=$(ci "$d" shimx64.efi) || src=$(ci "$d" shim.efi); then
        # The shim starts the loader that stands beside it (SUSE: grub.efi) and
        # goes after it: without that one it would start nothing. No start needs
        # what else is in the folder (fwupd's program): as far as it fits.
        for f in "$d"/[Gg][Rr][Uu][Bb]*; do [ -f "$f" ] && { esp_put "$f" "$boot/${f##*/}" || break 2; }; done
        esp_put "$src" "$boot/BOOTX64.EFI" && done="$name shim" || break
        for f in "$d"/*; do [ -f "$f" ] && [ ! -e "$boot/${f##*/}" ] && [ "$(stat -c %s "$f")" -lt "$(free_bytes "$P")" ] && esp_put "$f" "$boot/${f##*/}"; done; break
      elif src=$(ci "$d" grubx64.efi); then
        if [ -f "$d/grub.cfg" ]; then esp_put "$d/grub.cfg" "$boot/grub.cfg" || break; fi
        esp_put "$src" "$boot/BOOTX64.EFI" && done="$name grub"; break
      elif src=$(ci "$d" grub.efi) && [ -f "$d/grub.conf" ]; then
        # The first GRUB (Red Hat 6 and its relatives) reads a menu named
        # after its own file. That one only hands over to the system's own,
        # so later kernel updates are seen.
        n=$(blkid -p -o value -s PART_ENTRY_NUMBER "$dev" 2>/dev/null)
        for f in $TDISKS; do [ "$(part_of "$f" "${n:-1}")" = "$dev" ] && break; i=$((i+1)); done
        [ "$i" -lt "$NDISK" ] || i=0
        f=$(mktemp); printf '# written by hcimig: the new machine starts this loader by its standard name\ndefault=0\ntimeout=0\nhiddenmenu\ntitle the menu of this system\n\tconfigfile (hd%d,%d)/EFI/%s/grub.conf\n' "$i" "$((${n:-1} - 1))" "$name" > "$f"
        esp_put "$f" "$boot/BOOTX64.conf" && esp_put "$src" "$boot/BOOTX64.EFI" && done="$name grub (0.97)"; rm -f "$f"; break
      fi
    done
  fi
  if [ -n "$done" ]; then
    log "ESP $dev: installed $done as fallback loader"; mark uefi ok "fallback loader installed on $dev"
  else
    warn "ESP $dev: no fallback loader was installed; add a UEFI boot entry by hand if the VM does not boot"; mark uefi fail "no boot loader could be installed as fallback on $dev"
  fi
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
# luks_tpm DEVICE: is a key of this LUKS volume kept in a TPM, which did not
# come along? The same reading as the manager's (inventory.LUKSTPM): the header
# of version 2 names what opens the volume in a text from byte 4096 on.
luks_tpm() {
  local n
  n=$(dd if="$1" bs=1 skip=6 count=10 2>/dev/null | od -An -v -tx1 | tr -d ' \n')
  case "$n" in 0002*) n=$((16#${n#0002})) ;; *) return 1 ;; esac
  [ "$n" -gt 4096 ] && [ "$n" -le 4194304 ] || return 1
  dd if="$1" bs=4096 skip=1 count=$((n / 4096 - 1)) 2>/dev/null | sed -z 1q | tr -d '\0' | jq -e '
    [.tokens[]? | .type as $t | select($t == "systemd-tpm2" or $t == "ubuntu-fde" or ($t == "clevis"
      and (.jwe.protected | split("-") | join("+") | split("_") | join("/") | @base64d | fromjson | .clevis.pin)? == "tpm2"))] | length > 0' >/dev/null 2>&1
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
      warn "$d is a BitLocker volume: it was copied exactly as it is, still encrypted, and cannot be read here. Nothing in it was adapted: no VirtIO disk driver, no guest tools, the disk stays on IDE. BitLocker is suspended on it: Windows starts without asking for the key; run Resume-BitLocker on the new VM afterwards (a volume whose key is kept by a TPM needs the new VM's TPM 2.0). For an adapted system, migrate it through the agent inside Windows"
    else
      warn "$d is a BitLocker volume: it was copied exactly as it is, still encrypted, and cannot be read here. Nothing in it was adapted: no VirtIO disk driver, no guest tools, the disk stays on IDE. At its first start on HCI Windows asks for the BitLocker recovery key: that is expected, have the key at hand. To start without the prompt, suspend BitLocker on the source before the final copy and resume it on the new VM. For an adapted system, migrate it through the agent inside Windows"
    fi
  done
  for d in $ENC_LUKS; do
    if [ "${LINUX_DONE:-0}" != 0 ] && luks_tpm "$d"; then
      warn "$d is a LUKS-encrypted volume (not the system's root) whose key is kept in the old machine's TPM: it was copied exactly as it is. The system itself was adapted. When it opens the volume, most often at its start, it asks on its console for the volume's recovery key or a passphrase"
    elif luks_tpm "$d"; then
      warn "$d is a LUKS-encrypted volume whose key is kept in the old machine's TPM: it was copied exactly as it is and cannot be read here. Nothing inside it was adapted (no ramdisk check, no network names, no guest tools). At its start it asks on its console for the volume's recovery key or a passphrase: have one at hand. If it does not find its disk on HCI, start it from its rescue entry and rebuild the ramdisk with the virtio drivers"
    elif [ "${LINUX_DONE:-0}" != 0 ]; then
      warn "$d is a LUKS-encrypted volume (not the system's root): it was copied exactly as it is. The system itself was adapted. The volume is opened the way it was on the source"
    else
      warn "$d is a LUKS-encrypted volume: it was copied exactly as it is and cannot be read here. Nothing inside it was adapted (no ramdisk check, no network names, no guest tools). The system still asks for its passphrase at the start, as before; if it does not find its disk on HCI, start it from its rescue entry and rebuild the ramdisk with the virtio drivers"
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
# What fix_nics finds out about the source's addresses from DHCP (nic_leases)
# goes with it, in a line of its own ("RESULT dhcp-addrs=192.0.2.12=card").
GUEST_ADDRS=""; GUEST_LEASES=""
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
# ga_result: the lines the receiver and the manager read, when something was
# found. An address that another system on these disks fixes is no lease.
ga_result() {
  local w l=""
  [ -z "$GUEST_ADDRS" ] || { fact detect guest_addrs "$GUEST_ADDRS"; log "RESULT addrs=$GUEST_ADDRS"; }
  for w in $GUEST_LEASES; do case " $GUEST_ADDRS " in *" ${w%=*} "*) ;; *) l="$l $w" ;; esac; done
  [ -z "$l" ] || { fact detect dhcp_addrs "${l# }"; log "RESULT dhcp-addrs=${l# }"; }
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
      why=$(mount -o ro "$dev" "$P" 2>&1) || { not_opened "$dev" "$fstype" "$why"; continue; }
      isroot=0; [ -f "$P/etc/fstab" ] && { [ -e "$P/etc/os-release" ] || [ -e "$P/bin/sh" ] || [ -e "$P/usr/bin" ]; } && isroot=1
      umount "$P"
      [ "$isroot" = 1 ] && { FOUND_OS=1; fact detect linux_root "$dev ($fstype)"; if as_is_skip linux; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Linux system on $dev: left as it is (adapt=0), not opened"; else fix_linux_root "$dev"; fi; } ;;
    btrfs)
      [ "$(opt fix_linux 1)" = 1 ] || continue
      for sv in "" @ root; do
        why=$(mount -o "ro${sv:+,subvol=$sv}" "$dev" "$P" 2>&1) || { [ -n "$sv" ] && continue; not_opened "$dev" "$fstype" "$why"; break; }
        isroot=0; [ -f "$P/etc/fstab" ] && isroot=1
        # Which subvolume the file system's default is, for the record: on a
        # system with snapshots it is one of them (openSUSE:
        # @/.snapshots/1/snapshot), and the line said only "btrfs".
        svd=""; [ -n "$sv" ] || svd=$(btrfs subvolume show "$P" 2>/dev/null | head -n 1 | tr -d '\r' | sed 's/^[[:space:]]*//;s/[[:space:]]*$//')
        case "$svd" in ""|/|"<FS_TREE>") svd="" ;; esac
        umount "$P"
        [ "$isroot" = 1 ] && { FOUND_OS=1; fact detect linux_root "$dev (btrfs${sv:+ subvol=$sv}${svd:+, the default subvolume $svd})"; if as_is_skip linux; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Linux system on $dev: left as it is (adapt=0), not opened"; else fix_linux_root "$dev" "${sv:+subvol=$sv}"; fi; break; }
      done ;;
    zfs_member|bcachefs|nilfs2|ufs|vxfs) not_opened "$dev" "$fstype" "unknown filesystem type" ;;
    ntfs|vfat) # Windows XP and older can stand on FAT32
      [ "$(opt fix_windows 1)" = 1 ] || continue
      if [ "$fstype" = vfat ]; then
        case "$(parttype_of "$dev")" in c12a7328-f81f-11d2-ba4b-00a0c93ec93b|0xef) continue ;; esac # the start partition of UEFI: fix_esp
        mount -t vfat -o ro "$dev" "$P" 2>/dev/null || continue
      else
        mount -t ntfs3 -o ro "$dev" "$P" 2>/dev/null || mount -t ntfs-3g -o ro "$dev" "$P" 2>/dev/null || continue
      fi
      iswin=0; { ci "$P" Windows System32 config >/dev/null || ci "$P" WINNT System32 config >/dev/null; } && iswin=1
      umount "$P"
      [ "$iswin" = 1 ] && { FOUND_OS=1; fact detect windows_system "$dev"; if as_is_skip windows; then AS_IS_LEFT=$((AS_IS_LEFT+1)); log "Windows on $dev: left as it is (adapt=0), not opened"; else
        wdone=$WINDOWS_DONE; WINDOWS_DONE=0; fix_windows "$dev"
        if [ "$WINDOWS_DONE" != 0 ]; then starts_is yes; else starts_is unknown "the Windows on $dev could not be given the drivers for the new VM's disk (see the WARN lines)"; WINDOWS_DONE=$wdone; fi
      fi; } ;;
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
    # A RAID set has no partition type: it is the EFI partition, kept on two
    # disks, when it holds what one holds.
    case "$(parttype_of "$dev"):$dev" in c12a7328-f81f-11d2-ba4b-00a0c93ec93b:*|0xef:*|:/dev/md*) HAS_ESP=1; fix_esp "$dev" ;; esac
  done
  [ "$HAS_ESP" = 1 ] || mark uefi skip "no EFI system partition on the destination disks (BIOS boot)"
else
  mark uefi skip "fix_uefi=0"
fi

if [ "$AGENT_CLEANUP_DONE" != 1 ]; then
  if [ "$(opt agent_cleanup 0)" = 1 ]; then
    mark agent-cleanup skip "no $(opt agent_os '') system was adapted on these disks, so the copy of the agent was not looked for"
  elif [ "$AC_REMOVED" -gt 0 ]; then
    mark agent-cleanup ok "the job keeps the agent, or nothing was installed on the source; what hcimig had noted there was removed from the copy: $AC_REMOVED"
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
starts_result
[ "$FIRMWARE" = uefi ] && log "reminder: this guest boots with UEFI; the VM firmware must be UEFI"
ga_result
fact cleanup warnings "$WARNINGS"
log "RESULT warnings=$WARNINGS"
if [ "$WARNINGS" -gt 0 ]; then
  log "finished with $WARNINGS warning(s) - read the WARN lines above before booting the VM"
elif [ "$LINUX_DONE$WINDOWS_DONE" = 00 ]; then
  log "finished: nothing was adapted"
else
  log "finished: guest adapted, no warnings"
fi
exit 0
