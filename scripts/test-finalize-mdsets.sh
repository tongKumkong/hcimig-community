#!/bin/sh
# Test the md RAID record lines of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# in a container:
#   scripts/test-finalize-mdsets.sh
# The block between "# BEGIN mdsets" and "# END mdsets" runs against a made-up
# /sys tree: no real RAID set is touched.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-mdsets.sh --inside
fi
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/md-test.XXXXXX); trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { echo "[finalize] WARN: $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
mk() { # name level raid_disks degraded state members...
  local n=$1; mkdir -p "$T/sys/block/$n/md" "$T/sys/block/$n/slaves"
  echo "$2" > "$T/sys/block/$n/md/level"; echo "$3" > "$T/sys/block/$n/md/raid_disks"
  [ "$4" = - ] || echo "$4" > "$T/sys/block/$n/md/degraded"; echo "$5" > "$T/sys/block/$n/md/array_state"
  shift 5; for d in "$@"; do : > "$T/sys/block/$n/slaves/$d"; done
}
mk md125 raid1 2 0 clean vdb1 vdc1
mk md126 raid5 3 1 clean vdb2 vdc2
mk md127 raid0 2 - clean vdb3 vdc3
mk md124 raid1 2 0 inactive vdd1
mkdir -p "$T/sys/block/vda"
sed -n '/^# BEGIN mdsets/,/^# END mdsets/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the mdsets block was not found in finalize.sh"; exit 1; }
: > "$T/log"
MD_SYS="$T/sys"; . "$T/block.sh"
has() { grep -q -- "$1" "$T/log"; }
has 'fact scan md_set md125: raid1, 2 of 2 members (vdb1 vdc1), clean' && ok "a whole mirror is one fact line with its members" || fail "whole mirror: $(cat "$T/log")"
grep 'WARN' "$T/log" | grep -q md125 && fail "a whole set must not warn" || ok "a whole set does not warn"
has 'fact scan md_set md126: raid5, 2 of 3 members (vdb2 vdc2), clean' && ok "a degraded RAID 5 is recorded" || fail "degraded fact missing"
grep 'WARN' "$T/log" | grep md126 | grep -q '1 member(s) missing' && ok "a degraded set is said loudly" || fail "no warning for the degraded set"
grep 'WARN' "$T/log" | grep -q md127 && fail "a striped set (no degraded file) must not warn" || ok "a striped set does not warn"
grep 'WARN' "$T/log" | grep md124 | grep -q 'could not be started' && ok "a set that did not start is said loudly" || fail "no warning for the inactive set"
[ "$(grep -c 'fact scan md_set' "$T/log")" = 4 ] && ok "one fact per set, nothing for plain disks" || fail "fact count: $(grep -c 'fact scan md_set' "$T/log")"
# A machine without md: silent.
rm -rf "$T/sys/block"/md*; : > "$T/log"; . "$T/block.sh"
[ -s "$T/log" ] && fail "no md sets must write nothing: $(cat "$T/log")" || ok "a machine without md RAID writes nothing"
[ "$FAILS" = 0 ] && echo "PASS" || { echo "FAILED: $FAILS"; exit 1; }
