#!/bin/sh
# Test the Windows dynamic-disk part of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# in a container (the script needs bash 4+ and jq):
#   scripts/test-finalize-ldm.sh
# The block between "# BEGIN ldm" and "# END ldm" runs with stand-ins for
# ldmtool, lsblk and blkid: no real disk is touched. What libldm itself does
# with a real dynamic disk is a matter for the lab, not for this test.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-ldm.sh --inside
fi
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
command -v jq >/dev/null 2>&1 || { echo "FAIL jq is not available in the test container"; exit 1; }
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/ldm-test.XXXXXX); trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
udevadm() { :; }
mkdir -p "$T/bin" "$T/dev/mapper"
# Stand-ins. A machine with a basic disk sda, two dynamic disks sdb+sdc that
# carry a mirrored volume (Volume1) and a spanned one (Volume2), and a GPT
# dynamic disk sdd with an EFI system partition.
fstype_of() { case "$1" in /dev/sda1|/dev/sdb1|/dev/sdc1|/dev/sdb2|/dev/sdd2|/dev/mapper/ldm_vol_Dg0_Volume1|/dev/mapper/ldm_vol_Dg0_Volume2) echo ntfs ;; /dev/sdd1) echo vfat ;; esac; }
LSBLK_ALL='/dev/sda disk
/dev/sda1 part /dev/sda
/dev/sdb disk
/dev/sdb1 part /dev/sdb
/dev/sdb2 part /dev/sdb
/dev/sdc disk
/dev/sdc1 part /dev/sdc
/dev/sdd disk
/dev/sdd1 part /dev/sdd
/dev/sdd2 part /dev/sdd
/dev/sr0 rom
/dev/mapper/ldm_part_Dg0_Disk1-01 dm
/dev/mapper/ldm_part_Dg0_Disk2-01 dm
/dev/mapper/ldm_vol_Dg0_Volume1 raid1
/dev/mapper/ldm_vol_Dg0_Volume2 dm'
lsblk() {
  case "$*" in
    *-s*ldm_vol_Dg0_Volume1*) printf '/dev/mapper/ldm_vol_Dg0_Volume1 raid1\n/dev/mapper/ldm_part_Dg0_Disk1-01 dm\n/dev/sdb disk\n/dev/mapper/ldm_part_Dg0_Disk2-01 dm\n/dev/sdc disk\n' ;;
    *-s*ldm_vol_Dg0_Volume2*) printf '/dev/mapper/ldm_vol_Dg0_Volume2 dm\n/dev/sdb disk\n/dev/sdc disk\n/dev/sdd disk\n' ;;
    *) echo "$LSBLK_ALL" ;;
  esac
}
eval "$(sed -n '/^# BEGIN ldm/,/^# END ldm/p' "$FIN" | sed "s#/dev/mapper/\$n#$T/dev/mapper/\$n#")"
type ldm_up >/dev/null 2>&1 && ok "the ldm block loads on its own" || { fail "block not found"; exit 1; }

# 1. No ldmtool in the image, or no dynamic disk: everything as before.
command() { [ "$2" = ldmtool ] && return 1; builtin command "$@"; }
LDM_DISKS=""; LDM_VOLS=""; : > "$T/log"; ldm_up
[ -z "$LDM_VOLS$LDM_DISKS" ] && ok "no ldmtool: nothing is put together" || fail "no ldmtool: $LDM_VOLS / $LDM_DISKS"
got=$(all_blockdevs | tr '\n' ' ')
case "$got" in *"/dev/sdb1 "*"/dev/sdc1 "*) ok "no dynamic volumes: every partition is walked as before" ;; *) fail "partitions missing: $got" ;; esac
case "$got" in *sr0*|*ldm_part_*) fail "a CD drive or a piece of a volume is in the walk: $got" ;; *) ok "CD drives and the pieces of volumes are never walked" ;; esac
unset -f command

# 2. ldmtool puts both volumes together.
ldmtool() {
  case "$*" in
    "create all") echo '["ldm_vol_Dg0_Volume1", "ldm_vol_Dg0_Volume2"]' ;;
    scan) echo '["03c0c4fd-8b4c-11e9-a0e7-000c29d1b5f4"]' ;;
    "show diskgroup "*) echo '{"name":"Dg0","guid":"03c0c4fd","volumes":["Volume1","Volume2"],"disks":["Disk1","Disk2","Disk3"]}' ;;
    "show volume "*" Volume1") echo "{\"name\":\"Volume1\",\"type\":\"mirrored\",\"device\":\"$T/dev/mapper/ldm_vol_Dg0_Volume1\"}" ;;
    "show volume "*" Volume2") echo "{\"name\":\"Volume2\",\"type\":\"spanned\",\"device\":\"$T/dev/mapper/ldm_vol_Dg0_Volume2\"}" ;;
    "remove all") echo removed >> "$T/log" ;;
  esac
}
# Block devices cannot be made in a test container: "-b" is asked of files.
eval "$(declare -f ldm_up | sed 's/\[ -b "\$dev" \]/[ -e "$dev" ]/; s/\[ ! -b "\$created" \]/[ ! -e "$created" ]/')"
: > "$T/dev/mapper/ldm_vol_Dg0_Volume1"; : > "$T/dev/mapper/ldm_vol_Dg0_Volume2"
lsblk() {
  case "$*" in
    *-s*ldm_vol_Dg0_Volume1*) printf 'x raid1\n/dev/sdb disk\n/dev/sdc disk\n' ;;
    *-s*ldm_vol_Dg0_Volume2*) printf 'x dm\n/dev/sdb disk\n/dev/sdc disk\n/dev/sdd disk\n' ;;
    *) echo "$LSBLK_ALL" ;;
  esac
}
LDM_DISKS=""; LDM_VOLS=""; : > "$T/log"; ldm_up
[ "$LDM_DISKS" = " /dev/sdb /dev/sdc /dev/sdd" ] && ok "the disks of the volumes are known" || fail "disks: '$LDM_DISKS'"
grep -q "a mirrored volume through its mirror" "$T/log" && ok "the record says the volumes were put together" || fail "no record line: $(cat "$T/log")"
grep -q "WARN" "$T/log" && fail "a warning although every volume was put together: $(grep WARN "$T/log")" || ok "no warning"
got=$(all_blockdevs | tr '\n' ' ')
for want in /dev/sda1 /dev/mapper/ldm_vol_Dg0_Volume1 /dev/mapper/ldm_vol_Dg0_Volume2 /dev/sdd1; do
  case " $got" in *" $want "*) ok "walked: $want" ;; *) fail "not walked: $want (got: $got)" ;; esac
done
for no in /dev/sdb1 /dev/sdb2 /dev/sdc1 /dev/sdd2 ldm_part_; do
  case "$got" in *"$no"*) fail "a half or a piece of a dynamic volume is still walked: $no (got: $got)" ;; *) ok "left to the volume: $no" ;; esac
done
ldm_down; grep -q removed "$T/log" && [ -z "$LDM_VOLS" ] && ok "the volumes are taken apart again at the end" || fail "not removed"

# 3. The mirror cannot be put together: said, and its halves are walked as before.
ldmtool() {
  case "$*" in
    "create all") echo '[]' ;;
    scan) echo '["03c0c4fd"]' ;;
    "show diskgroup "*) echo '{"volumes":["Volume1"]}' ;;
    "show volume "*) echo '{"name":"Volume1","type":"mirrored"}' ;;
  esac
}
LDM_DISKS=""; LDM_VOLS=""; : > "$T/log"; ldm_up
grep -q "WARN.*mirrored volume Volume1 could not be put together" "$T/log" && ok "a mirror that cannot be put together is said" || fail "no warning: $(cat "$T/log")"
case "$(all_blockdevs | tr '\n' ' ')" in *"/dev/sdb1 "*) ok "and its halves are walked as before" ;; *) fail "halves not walked" ;; esac

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS FAILED"; exit 1; }
