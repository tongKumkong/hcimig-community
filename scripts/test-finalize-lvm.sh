#!/bin/sh
# Test how bootimg/rootfs/usr/lib/hcimig/finalize.sh makes the copied
# system's own LVM find its volumes on the new disks, in a container:
#   scripts/test-finalize-lvm.sh
# The block between "# BEGIN lvmguest" and "# END lvmguest" runs against a
# small made-up guest root with the REAL lvm program in it, and two loop
# devices with a real physical volume each (nothing is activated: no
# device-mapper device is made). A setting stands for the releases that do
# not correct their list by themselves: device_ids_refresh=0.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-lvm.sh --inside
fi
set +e -u
command -v lvm >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends lvm2 >/dev/null 2>&1; }
command -v lvm >/dev/null 2>&1 || { echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; exit 1; }
export LC_ALL=C PATH=/usr/sbin:/usr/bin:/sbin:/bin LVM_SUPPRESS_FD_WARNINGS=1
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/lvm-test.XXXXXX); R=$T/root; FAILS=0; LOOPS=""
trap 'umount "$R/proc" "$R/sys" "$R/dev" 2>/dev/null; for l in $LOOPS; do losetup -d "$l"; done; rm -rf "$T"' EXIT
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
has()  { grep -q -- "$1" "$T/log"; }
eval "$(sed -n '/^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
guest_kernels() { echo 5.14.0-1; }
kernel_has_ide() { return 1; }
FSTAB_FILES() { echo "$R/etc/fstab $R/etc/crypttab"; }
BOOT_FILES() { echo "$R/etc/default/grub"; }
sed -n '/^# BEGIN lvmguest/,/^# END lvmguest/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the lvmguest block was not found in finalize.sh"; exit 1; }
. "$T/block.sh"

# The guest: a root of its own with the real lvm program and its libraries.
mkdir -p "$R"/dev "$R"/proc "$R"/sys "$R"/run/lock "$R"/etc/lvm/devices "$R"/etc/default "$R"/usr/sbin "$R"/tmp
for f in $(command -v lvm) $(ldd "$(command -v lvm)" | grep -oE '/[^ ]+'); do mkdir -p "$R$(dirname "$f")"; cp -L "$f" "$R$f"; done
mount -t proc proc "$R/proc"; mount --bind /sys "$R/sys"; mount -t tmpfs tmpfs "$R/dev"
# Two disks, a volume group on each: one the system mounts, one it does not.
TDISKS=""
for n in root spare; do
  truncate -s 64M "$T/$n.img"; l=$(losetup -f --show "$T/$n.img"); LOOPS="$LOOPS $l"; TDISKS="$TDISKS $l"
  pvcreate -q -ff -y "$l" >/dev/null 2>&1; vgcreate -q "vg-$n" "$l" >/dev/null 2>&1
done
set -- $TDISKS; D1=$1; D2=$2; SDISKS=$'sda\nsdb'
id_of() { pvs --noheadings -o pv_uuid "$1" 2>/dev/null | tr -d ' '; }
I1=$(id_of "$D1"); I2=$(id_of "$D2")
[ -n "$I1" ] && [ -n "$I2" ] || { echo "FAIL no physical volumes could be made here"; exit 1; }
settings() { # LINES of the devices section
  rm -rf "$R/etc/lvm"; mkdir -p "$R/etc/lvm/devices"; printf 'devices {\n%s\n}\n' "$1" > "$R/etc/lvm/lvm.conf"
}
entry() { echo "IDTYPE=sys_wwid IDNAME=naa.6002248000001111222233334444$1 DEVNAME=/dev/sd$2 PVID=${3//-/}"; }
listed() { { echo "VERSION=1.1.1"; [ $# = 0 ] || printf '%s\n' "$@"; } > "$R/etc/lvm/devices/system.devices"; }
finds() { # by the guest's own LVM, with its real settings
  lvm_ask vd "$R/etc/lvm" | tr '\n' ' '
}
echo '/dev/mapper/vg--root-home /home xfs defaults 0 0' > "$R/etc/fstab"
aside() { ls "$R/etc/lvm/devices" | grep '^system.devices.hcimig-'; }

# 1. A list that names the old hardware, with an LVM that does not correct it.
settings $'\tuse_devicesfile = 1\n\tdevice_ids_refresh = 0'; listed "$(entry a001 a3 "$I1")"
finds | grep -q "$I1" && fail "the list of this test does not keep LVM from the disk" || ok "(this LVM refuses a disk whose number is not the one in its list)"
: > "$T/log"; lvm_guest "$R"
finds | grep -q "$I1" && ok "after the adaptation this system's LVM finds its volume group" || fail "still not found: $(cat "$T/log")"
[ -n "$(aside)" ] && [ ! -e "$R/etc/lvm/devices/system.devices" ] && ok "the list was moved aside, not deleted" || fail "list: $(ls "$R/etc/lvm/devices")"
has 'vgimportdevices -a' && ! has WARN && [ "$LVM_CHANGED" = list ] && [ -z "$LVM_LOST" ] && ok "one line says it and how to have a list again; no warning" || fail "log: $(cat "$T/log")"
# 2. The same list with an LVM that corrects it by itself: left alone.
settings $'\tuse_devicesfile = 1'; listed "$(entry a001 a3 "$I1")"; cp "$R/etc/lvm/devices/system.devices" "$T/before"
: > "$T/log"; lvm_guest "$R"
cmp -s "$T/before" "$R/etc/lvm/devices/system.devices" && [ -z "$LVM_CHANGED" ] && [ ! -s "$T/log" ] && ok "a list this system's LVM corrects by itself is not touched" || fail "changed: $(cat "$T/log")"
# 3. A list that is there and not used.
settings $'\tuse_devicesfile = 0'; listed "$(entry a001 a3 "$I1")"
: > "$T/log"; lvm_guest "$R"; [ -z "$(aside)" ] && [ ! -s "$T/log" ] && ok "a list that is not in use is not touched" || fail "touched: $(cat "$T/log")"
# 4. What the list left out on the source is no reason to change anything.
settings $'\tuse_devicesfile = 1\n\tdevice_ids_refresh = 0'
echo '/dev/sdz1 /x xfs defaults 0 0' > "$R/etc/fstab"; listed "IDTYPE=devname IDNAME=/dev/vda DEVNAME=/dev/vda PVID=${I1//-/}"
: > "$T/log"; lvm_guest "$R"; [ -z "$(aside)" ] && [ -z "$LVM_LOST" ] && ok "a volume group the source did not use changes nothing" || fail "touched for the spare group: $(cat "$T/log")"
listed "$(entry a002 b3 "$I2")"
: > "$T/log"; lvm_guest "$R"; [ -n "$(aside)" ] && finds | grep -q "$I2" && [ -z "$LVM_LOST" ] && ok "a volume group that the list has and no start file names is found again too" || fail "the listed spare group: $(cat "$T/log")"
echo '/dev/mapper/vg--root-home /home xfs defaults 0 0' > "$R/etc/fstab"
# 5. A filter for multipath names, over two lines; the default comment stays.
settings $'\tuse_devicesfile = 0\n\t# filter = [ "a|.*|" ]\n\tfilter = [ "a|^/dev/mapper/mpath|",\n\t  "r|.*|" ] # multipath\n\tscan = "/dev"'
: > "$T/log"; lvm_guest "$R"
finds | grep -q "$I1" && ok "a filter for multipath names no longer hides the new disk" || fail "filter: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
grep -q '^# hcimig: .*"r|\.\*|" \] # multipath' "$R/etc/lvm/lvm.conf" && grep -q '^	scan = "/dev"$' "$R/etc/lvm/lvm.conf" && grep -q '^	# filter = \[ "a|\.\*|" \]$' "$R/etc/lvm/lvm.conf" && [ "$LVM_CHANGED" = " filter" ] \
  && ok "the whole filter is in comments, the lines around it are as they were" || fail "lvm.conf: $(cat "$R/etc/lvm/lvm.conf")"
cp "$R/etc/lvm/lvm.conf" "$T/before"; : > "$T/log"; lvm_guest "$R"; cmp -s "$T/before" "$R/etc/lvm/lvm.conf" && [ ! -s "$T/log" ] && ok "a second run changes nothing" || fail "second run: $(cat "$T/log")"
# 5b. A filter that names the old disks and hides one on purpose (the disk
# below a DRBD device that carries a volume group): that one stays hidden.
for hides in '"a|^/dev/sda$|", "a|^/dev/drbd|", "r|.*|"' '"r|^/dev/sdb$|", "a|^/dev/sd|", "a|^/dev/drbd|", "r|.*|"'; do
  settings $'\tuse_devicesfile = 0\n\tfilter = [ '"$hides ]"
  : > "$T/log"; lvm_guest "$R"
  finds | grep -q "$I1" && ! finds | grep -q "$I2" && ! lvm_ask sd "$R/etc/lvm" | grep -q "$I2" && [ "$LVM_CHANGED" = " filter" ] && [ -z "$LVM_LOST" ] && ! has WARN && ok "a disk that the filter $hides hid on purpose stays hidden from LVM" || fail "LVM sees what was hidden from it on the source: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
done
cp "$R/etc/lvm/lvm.conf" "$T/before"; : > "$T/log"; lvm_guest "$R"; cmp -s "$T/before" "$R/etc/lvm/lvm.conf" && [ ! -s "$T/log" ] && ok "a second run changes nothing in a filter that names the new disks too" || fail "second run: $(cat "$T/log")"
# The second disk was sdc there and is vdb here: the letters say nothing.
SDISKS=$'sda\nsdc'; settings $'\tuse_devicesfile = 0\n\tfilter = [ "a|^/dev/sda$|", "a|^/dev/sdc$|", "r|.*|" ]'
: > "$T/log"; lvm_guest "$R"; SDISKS=$'sda\nsdb'
finds | grep -q "$I1" && finds | grep -q "$I2" && has 'put into comments' && ok "disks that have other letters here: the filter goes, nothing the source used is hidden" || fail "other letters: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
# What blkid knows DRBD's disk by, in the last 4 KB: its magic (version 8.4)
# and, 20 bytes on, the 4096 bytes that a bit of its bitmap stands for.
drbd=$(($(blockdev --getsize64 "$D2") - 4096 + 60)); { printf '\203\164\002\153'; head -c 18 /dev/zero; printf '\020\000'; } | dd of="$D2" bs=1 seek="$drbd" conv=notrunc status=none
[ "$(blkid -p -n drbd -s TYPE -o value "$D2")" = drbd ] || fail "the mark of this test is not DRBD's"
echo '/dev/vg-spare/data /data xfs noauto 0 0' >> "$R/etc/fstab"
settings $'\tuse_devicesfile = 0\n\tfilter = [ "a|^/dev/[hsv]da$|", "a|^/dev/drbd|", "r|.*|" ]'; cp "$R/etc/lvm/lvm.conf" "$T/before"
: > "$T/log"; lvm_guest "$R"; cmp -s "$T/before" "$R/etc/lvm/lvm.conf" && [ ! -s "$T/log" ] && [ -z "$LVM_LOST" ] && ok "a volume group that fstab names and that lies on DRBD is no reason to open the filter" || fail "DRBD: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
sed -i '$d' "$R/etc/fstab"
settings $'\tuse_devicesfile = 0\n\tfilter = [ "a|^/dev/mapper/mpath|", "a|^/dev/drbd|", "r|.*|" ]'
: > "$T/log"; lvm_guest "$R"; finds | grep -q "$I1" && [ -z "$LVM_LOST" ] && [ "$(grep WARN "$T/log" | grep -c 'volume group vg-spare is on a DRBD device')" = 1 ] && ok "a filter that had to go and hid the disk below a DRBD device: a person is told to hide it again" || fail "DRBD: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
settings $'\tuse_devicesfile = 0\n\tfilter = [ "a|^/dev/sd|", "r|.*|" ]'
: > "$T/log"; lvm_guest "$R"; finds | grep -q "$I1" && finds | grep -q "$I2" && ! has WARN && ok "a disk that only has an old mark of DRBD and that LVM used itself is still found" || fail "old mark: $(cat "$R/etc/lvm/lvm.conf") $(cat "$T/log")"
settings $'\tuse_devicesfile = 1\n\tdevice_ids_refresh = 0'; listed "$(entry a001 a3 "$I1")" "$(entry a002 b3 "$I2")"
: > "$T/log"; lvm_guest "$R"; finds | grep -q "$I1" && finds | grep -q "$I2" && ! has WARN && ok "the same with a list: the disk itself was in it" || fail "old mark, listed: $(cat "$T/log")"
head -c 24 /dev/zero | dd of="$D2" bs=1 seek="$drbd" conv=notrunc status=none
# 6. A filter that lets LVM look at every disk stays.
settings $'\tfilter = [ "a/.*/" ]'; cp "$R/etc/lvm/lvm.conf" "$T/before"
: > "$T/log"; lvm_guest "$R"; cmp -s "$T/before" "$R/etc/lvm/lvm.conf" && ok "a filter that hides nothing stays" || fail "changed: $(cat "$R/etc/lvm/lvm.conf")"
# 7. Both at once: a multipath filter and a list. Each alone is not enough.
settings $'\tuse_devicesfile = 1\n\tdevice_ids_refresh = 0\n\tglobal_filter = [ "a|/dev/mapper/mpath|", "r|.*|" ]'; listed "$(entry a001 a3 "$I1")"
: > "$T/log"; lvm_guest "$R"
finds | grep -q "$I1" && [ "$LVM_CHANGED" = "list filter" ] && ok "a list and a filter that both name old disks are both taken out of the way" || fail "both: $LVM_CHANGED $(cat "$T/log")"
# 8. A group the system needs and that nothing makes visible is said by name.
settings $'\tuse_devicesfile = 0\n\tscan = [ "/nowhere" ]'
: > "$T/log"; lvm_guest "$R"
grep WARN "$T/log" | grep -q 'does not find the volume group(s) vg-root ' && [ "$LVM_LOST" = vg-root ] && [ -z "$LVM_CHANGED" ] && ok "a volume group that stays out of reach is a warning with its name, and nothing was changed" || fail "lost: $LVM_LOST $(cat "$T/log")"
# 9. A system whose LVM cannot be run here.
settings $'\tuse_devicesfile = 1\n\tfilter = [ "a|^/dev/sd|", "r|.*|" ]'; listed "$(entry a001 a3 "$I1")"; mv "$R$(command -v lvm)" "$T/lvm.keep"; cp "$R/etc/lvm/lvm.conf" "$T/before"
: > "$T/log"; lvm_guest "$R"
[ -n "$(aside)" ] && cmp -s "$T/before" "$R/etc/lvm/lvm.conf" && grep WARN "$T/log" | grep -q 'has a filter, and this system.s own LVM could not be asked' && ok "an LVM that cannot be asked: the list goes aside, the filter is left to a person and said" || fail "not asked: $(cat "$T/log")"
mv "$T/lvm.keep" "$R$(command -v lvm)"
[ "$(disk_letters 0)$(disk_letters 25)$(disk_letters 26)$(disk_letters 52)" = azaaba ] && ok "disk names go on after z" || fail "letters: $(disk_letters 0) $(disk_letters 25) $(disk_letters 26) $(disk_letters 52)"
[ -z "$(ls "$R/dev")" ] && ok "nothing is left mounted or made in the guest" || fail "left in /dev: $(ls "$R/dev")"

echo; if [ "$FAILS" -eq 0 ]; then echo "PASS test-finalize-lvm"; else echo "$FAILS test(s) failed"; exit 1; fi
