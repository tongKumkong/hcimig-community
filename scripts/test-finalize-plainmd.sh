#!/bin/sh
# Test what bootimg/rootfs/usr/lib/hcimig/finalize.sh does on the new VM for
# an md RAID set that was turned into a plain disk on the way, in a
# container:
#   scripts/test-finalize-plainmd.sh
# The block between "# BEGIN plainmd" and "# END plainmd" runs against a
# made-up job file, made-up target "disks" (plain files) and a made-up guest
# root: no real disk or RAID set is touched.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash -c 'command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }; bash /src/scripts/test-finalize-plainmd.sh --inside'
fi
set +e -u
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not in the test image"; exit 1; }
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/plainmd-test.XXXXXX); trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
part_of() { case "$1" in *[0-9]) echo "${1}p$2" ;; *) echo "$1$2" ;; esac; }
has() { grep -q -- "$1" "$T/log"; }
# blkid of this test: what each made-up disk "holds".
blkid() {
  local want="" dev=""
  while [ $# -gt 0 ]; do case "$1" in -s) want=$2; shift ;; -p|-o|value) ;; *) dev=$1 ;; esac; shift; done
  case "$(basename "$dev"):$want" in
    vdb:TYPE) echo ext4 ;; vdb:UUID) echo 1111-aaaa ;;
    vdc:TYPE) echo LVM2_member ;; vdc:UUID) echo pv-uuid ;;
    vdd:PTTYPE) echo gpt ;;
  esac
}
mkdir -p "$T/dev" "$T/root/etc/lvm/devices" "$T/root/etc/mdadm"
for d in vda vdb vdc vdd vdd1 vdd2 vde; do : > "$T/dev/$d"; done
JOB="$T/job.json"
cat > "$JOB" <<JSON
{"machine":{"disks":[
 {"name":"vda","size":1},
 {"name":"md1","size":1,"plain":{"kind":"md","dev":"/dev/md1","names":["/dev/md/data","/dev/disk/by-id/md-name-host:data"],"id":"6B8B4567:327b23c6:643c9869:66334873","level":"raid1"}},
 {"name":"md5","size":1,"plain":{"kind":"md","dev":"/dev/md5","id":"aaaaaaaa:bbbbbbbb:cccccccc:dddddddd","level":"raid5"}},
 {"name":"md126","size":1,"plain":{"kind":"md","dev":"/dev/md9","names":["/dev/disk/by-id/md-name-host:nine"],"level":"raid1"}},
 {"name":"md7","size":1,"plain":{"kind":"md","dev":"/dev/md7","level":"raid0"}}]},
 "targets":[{"device":"$T/dev/vda"},{"device":"$T/dev/vdb"},{"device":"$T/dev/vdc"},{"device":"$T/dev/vdd"},{"device":"$T/dev/vde"}]}
JSON
NDISK=5
declare -A DEVMAP
sed -n '/^# BEGIN plainmd/,/^# END plainmd/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the plainmd block was not found in finalize.sh"; exit 1; }
: > "$T/log"
PLAIN_MD_TEST=1; . "$T/block.sh"

[ "${DEVMAP[/dev/md1]:-}" = "$T/dev/vdb" ] && [ "${DEVMAP[/dev/md/data]:-}" = "$T/dev/vdb" ] && [ "${DEVMAP[/dev/disk/by-id/md-name-host:data]:-}" = "$T/dev/vdb" ] \
  && ok "the set's name and its other names point to its plain disk" || fail "names of md1: ${DEVMAP[/dev/md1]:-none} ${DEVMAP[/dev/md/data]:-none}"
[ "${DEVMAP[/dev/md9p1]:-}" = "$T/dev/vdd1" ] && [ "${DEVMAP[/dev/md9p2]:-}" = "$T/dev/vdd2" ] && [ -z "${DEVMAP[/dev/md9p3]:-}" ] \
  && ok "the partitions of a set that had a table point to the disk's partitions" || fail "partitions of md9: ${DEVMAP[/dev/md9p1]:-none}"
[ -z "${DEVMAP[/dev/vda]:-}" ] && ok "a disk of the source that is no set is left to the usual mapping" || fail "vda was mapped here"
has "fact scan plain_md md1 -> $T/dev/vdb (set UUID 6b8b4567327b23c6643c986966334873)" && ok "one record line per set, with its UUID" || fail "record: $(cat "$T/log")"
[ "$PLAIN_MD_N" = 4 ] && ok "four sets counted" || fail "count $PLAIN_MD_N"
# A set's own name: /dev/md/NAME is made from it at every start, also when
# the link was missing at the moment the source was looked at (seen on the
# lab: fstab had /dev/md/alpha, the source reported only by-id/md-name-...).
[ "${DEVMAP[/dev/md/nine]:-}" = "$T/dev/vdd" ] && [ "${DEVMAP[/dev/md/host:nine]:-}" = "$T/dev/vdd" ] \
  && ok "/dev/md/NAME is followed from the set's own name when the source did not report that link" || fail "/dev/md/nine: ${DEVMAP[/dev/md/nine]:-none}"
[ "${DEVMAP[/dev/md/nine1]:-}" = "$T/dev/vdd1" ] && [ "${DEVMAP[/dev/md/ninep2]:-}" = "$T/dev/vdd2" ] && [ "${DEVMAP[/dev/md/data1]:-unset}" = unset ] \
  && ok "the partitions of a named set are followed in both spellings (nine1, ninep2)" || fail "/dev/md/nine1: ${DEVMAP[/dev/md/nine1]:-none}"
has 'RAID set md126 (the source.s system calls it md9 now), "nine", of the source is the plain disk' && ok "a set is said by the name this migration has for it, with the number of now and its own name" || fail "line of md126: $(grep 'RAID set' "$T/log")"
has 'RAID set md1, "data", of the source is the plain disk' && ok "a set whose number did not change is said plainly" || fail "line of md1: $(grep 'RAID set' "$T/log")"

# mdadm.conf: by name, by another name, by UUID (in another spelling, on a
# continuation line); other sets and other lines stay.
cat > "$T/root/etc/mdadm.conf" <<'CONF'
# mdadm.conf written by anaconda
MAILADDR root
AUTO +imsm +1.x -all
ARRAY /dev/md0 level=raid1 num-devices=2 UUID=00000000:00000000:00000000:00000000
ARRAY /dev/md1 level=raid1 num-devices=2 UUID=6b8b4567:327b23c6:643c9869:66334873
ARRAY /dev/md/five metadata=1.2 name=host:five
   UUID=AAAAAAAA:BBBBBBBB:CCCCCCCC:DDDDDDDD
ARRAY /dev/md9 level=raid1 num-devices=2
   devices=/dev/vdc3,/dev/vdd1
ARRAY /dev/md17 level=raid1 num-devices=2 UUID=17171717:17171717:17171717:17171717
CONF
cp "$T/root/etc/mdadm.conf" "$T/before"
# The names mdadm.conf itself gives a set are followed too (read before
# its lines are commented out), found by the set's UUID.
: > "$T/log"; plain_md_names "$T/root"
[ "${DEVMAP[/dev/md/five]:-}" = "$T/dev/vdc" ] && [ "${DEVMAP[/dev/md/host:five]:-}" = "$T/dev/vdc" ] \
  && ok "the name mdadm.conf gives a set (found by its UUID, on a continuation line) points to its plain disk" || fail "/dev/md/five: ${DEVMAP[/dev/md/five]:-none}; $(cat "$T/log")"
[ -z "${DEVMAP[/dev/md0]:-}" ] && [ -z "${DEVMAP[/dev/md17]:-}" ] && ok "names of sets that stayed sets are not mapped" || fail "md0 or md17 was mapped"
has "fact scan plain_md_name /dev/md/five -> $T/dev/vdc (from /etc/mdadm.conf)" && ok "and the record says where the name came from" || fail "record: $(cat "$T/log")"
cmp -s "$T/root/etc/mdadm.conf" "$T/before" && ok "reading the names changes nothing in the file" || fail "mdadm.conf changed by plain_md_names"
: > "$T/log"; plain_md_names "$T/root"; has plain_md_name && fail "a second read records the names again" || ok "a second read adds nothing"
: > "$T/log"; plain_md_conf "$T/root"
c="$T/root/etc/mdadm.conf"
grep -q '^ARRAY /dev/md0 ' "$c" && grep -q '^ARRAY /dev/md17 ' "$c" && ok "the lines of sets that stayed sets are untouched" || fail "other sets changed: $(cat "$c")"
grep -q '^# hcimig: this RAID set is a plain disk on this VM: ARRAY /dev/md1 ' "$c" && ok "a line is commented out by the set's name" || fail "md1 line: $(cat "$c")"
grep -q '^# hcimig: this RAID set is a plain disk on this VM: ARRAY /dev/md/five ' "$c" && grep -q '^# hcimig: this RAID set is a plain disk on this VM:    UUID=AAAAAAAA' "$c" \
  && ok "a line is found by its UUID on a continuation line, and both lines are commented out" || fail "md5 by UUID: $(cat "$c")"
grep -q '^# hcimig: this RAID set is a plain disk on this VM: ARRAY /dev/md9 ' "$c" && grep -q '^# hcimig: this RAID set is a plain disk on this VM:    devices=' "$c" \
  && ok "a line without a UUID is found by name, with its continuation" || fail "md9: $(cat "$c")"
[ "$(grep -c '^MAILADDR root$\|^AUTO +imsm\|^# mdadm.conf written' "$c")" = 3 ] && ok "the other lines of the file are as they were" || fail "other lines: $(cat "$c")"
[ "$(wc -l < "$c")" = "$(wc -l < "$T/before")" ] && ok "no line was added or lost" || fail "line count changed"
has '/etc/mdadm.conf: 3 ARRAY line(s) commented out' && ok "the log says how many lines" || fail "log: $(cat "$T/log")"
cp "$c" "$T/once"; : > "$T/log"; plain_md_conf "$T/root"
cmp -s "$c" "$T/once" && ! has 'commented out' && ok "a second run changes nothing" || fail "second run changed the file: $(cat "$c")"
[ ! -e "$T/root/etc/mdadm/mdadm.conf" ] && ok "a file that is not there is not made" || fail "mdadm/mdadm.conf appeared"

# What each disk holds, and what is left behind.
printf '%s\n' '# /dev/md7 was here once' 'UUID=1111-aaaa /data ext4 defaults 0 2' '/dev/md7 /raw xfs defaults 0 0' '/dev/md70 /other xfs defaults 0 0' > "$T/root/etc/fstab"
: > "$T/root/etc/lvm/devices/system.devices"; echo 'IDTYPE=md_uuid IDNAME=x DEVNAME=/dev/md5 PVID=y' > "$T/root/etc/lvm/devices/system.devices"
printf '%s\n' 'devices {' '  # filter = [ "a|.*|" ]' '  filter = [ "a|/dev/md.*|", "r|.*|" ]' '}' > "$T/root/etc/lvm/lvm.conf"
: > "$T/log"; plain_md_check "$T/root"
has "fact scan plain_md_holds md1 on $T/dev/vdb: ext4 (UUID 1111-aaaa)" && ok "a file system on the plain disk is recorded" || fail "holds: $(cat "$T/log")"
has "fact scan plain_md_holds md9 on $T/dev/vdd: a gpt partition table" && ok "a partition table on the plain disk is recorded" || fail "holds table: $(cat "$T/log")"
grep 'WARN' "$T/log" | grep -q 'md7) holds nothing this image recognises' && ok "a disk with nothing recognised is said" || fail "no warning for an empty-looking disk"
grep 'WARN' "$T/log" | grep 'recognises' | grep -q 'md1)' && fail "a disk with a file system was called empty" || ok "a disk with a file system is not called empty"
grep 'WARN' "$T/log" | grep -q 'md5 is on the plain disk .*system.devices.*will not look up again by itself' && ok "LVM's device list without the machine's identity is a warning" || fail "no word on system.devices"
printf '%s\n' 'PRODUCT_UUID=0892c024-4e61-4036-90ed-3d05019e4e5b' 'IDTYPE=md_uuid IDNAME=x DEVNAME=/dev/md5 PVID=y' > "$T/root/etc/lvm/devices/system.devices"
: > "$T/log"; plain_md_check "$T/root"
grep 'WARN' "$T/log" | grep -q 'system.devices' && fail "a list LVM corrects by itself is a warning: $(grep system.devices "$T/log")" || ok "a list that carries the machine's identity is no warning"
has "LVM finds it there by itself at the first start" && ok "and the record says that LVM corrects it" || fail "no line on the list: $(cat "$T/log")"
printf '%s\n' 'devices {' '  device_ids_refresh = 0' '}' > "$T/root/etc/lvm/lvm.conf"
: > "$T/log"; plain_md_check "$T/root"
grep 'WARN' "$T/log" | grep -q 'system.devices' && ok "with the refresh switched off it is a warning again" || fail "refresh off not seen"
printf '%s\n' 'devices {' '  # filter = [ "a|.*|" ]' '  filter = [ "a|/dev/md.*|", "r|.*|" ]' '}' > "$T/root/etc/lvm/lvm.conf"
: > "$T/log"; plain_md_check "$T/root"
grep 'WARN' "$T/log" | grep -q 'lvm.conf has a filter' && ok "an LVM filter is pointed out" || fail "no word on the LVM filter"
grep 'WARN' "$T/log" | grep -q 'fstab still names /dev/md7,' && ok "a name left in fstab is said" || fail "no warning for the name left in fstab: $(cat "$T/log")"
grep 'WARN' "$T/log" | grep -q 'still names /dev/md1,' && fail "a name that is not in fstab was reported" || ok "names that are gone from fstab are not reported"

# The service that watches RAID sets: left alone while a set stays, its
# start at boot taken away when none is left.
mkdir -p "$T/root/etc/systemd/system/multi-user.target.wants" "$T/root/usr/lib/systemd/system"
: > "$T/root/usr/lib/systemd/system/mdmonitor.service"
ln -s /usr/lib/systemd/system/mdmonitor.service "$T/root/etc/systemd/system/multi-user.target.wants/mdmonitor.service"
: > "$T/log"; plain_md_monitor "$T/root"
[ -L "$T/root/etc/systemd/system/multi-user.target.wants/mdmonitor.service" ] && [ ! -s "$T/log" ] && ok "with a set left in mdadm.conf the monitor service stays" || fail "monitor changed with sets left: $(cat "$T/log")"
sed -i 's/^ARRAY /# kept: ARRAY /' "$T/root/etc/mdadm.conf"
# The key is the inventory's own (inventory.Machine.Sets, "disk_sets"): the
# first build of this step read another one and so never saw such a set.
grep -q 'Sets \[\]DiskSet `json:"disk_sets,omitempty"`' /src/internal/inventory/inventory.go && ok "the inventory names its sets disk_sets" || fail "the inventory's key for its sets changed: plain_md_monitor reads disk_sets"
MD_SYS="$T/nosys"; mkdir -p "$MD_SYS/block"
cp "$JOB" "$T/job.keep"; jq '.machine.disk_sets = [{"name":"md RAID set md0 (raid1)","disks":["vda","vdx"]}]' "$T/job.keep" > "$JOB"
: > "$T/log"; plain_md_monitor "$T/root"
[ -L "$T/root/etc/systemd/system/multi-user.target.wants/mdmonitor.service" ] && ok "with a set that is copied as it is the monitor service stays" || fail "monitor removed with a kept set"
cp "$T/job.keep" "$JOB"
mkdir -p "$MD_SYS/block/md127/md"
: > "$T/log"; plain_md_monitor "$T/root"
[ -L "$T/root/etc/systemd/system/multi-user.target.wants/mdmonitor.service" ] && ok "with a set put together on this VM's disks the monitor service stays" || fail "monitor removed with a set on the disks"
rm -rf "$MD_SYS/block/md127"
: > "$T/log"; plain_md_monitor "$T/root"
[ ! -e "$T/root/etc/systemd/system/multi-user.target.wants/mdmonitor.service" ] && [ -e "$T/root/usr/lib/systemd/system/mdmonitor.service" ] && ok "with no set left its start at boot is taken away, the unit stays" || fail "monitor link still there: $(cat "$T/log")"
has 'mdmonitor.service removed: no RAID set is left' && has 'systemctl enable mdmonitor' && ok "the record says so and how to have it back" || fail "log: $(cat "$T/log")"

# A migration without such disks: nothing at all.
echo '{"machine":{"disks":[{"name":"vda","size":1}]},"targets":[{"device":"'"$T"'/dev/vda"}]}' > "$JOB"; NDISK=1
unset DEVMAP; declare -A DEVMAP
: > "$T/log"; . "$T/block.sh"; plain_md_conf "$T/root"; plain_md_monitor "$T/root"; plain_md_check "$T/root"
nmap=0; for k in "${!DEVMAP[@]}"; do nmap=$((nmap+1)); done
[ ! -s "$T/log" ] && [ "$nmap" = 0 ] && ok "a migration without plain disks writes nothing and maps nothing" || fail "wrote: $(cat "$T/log")"
[ "$FAILS" = 0 ] && echo "PASS" || { echo "FAILED: $FAILS"; exit 1; }
