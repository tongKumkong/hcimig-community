#!/bin/sh
# Test how the boot image keeps the manager's data disk (bootimg, data-disk):
#   scripts/test-data-disk.sh
# - a blank disk is prepared once; one with anything on it is left alone
# - a disk made larger on the platform is used to its end: at the next start,
#   and while it is mounted ("data-disk grow"); what is on it stays
# - "grow" with no disk mounted does nothing
# Runs in a container; --privileged for loop devices that stand in for the
# disk. Nothing outside the container is written.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-data-disk.sh --inside
fi
command -v mkfs.ext4 >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq e2fsprogs >/dev/null 2>&1; }
command -v resize2fs >/dev/null 2>&1 || { echo "FAIL resize2fs is not available in the test container"; exit 1; }
set +e -u
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
has()  { case "$1" in *"$2"*) ok "$3";; *) fail "$3 (said: $1)";; esac; }
hasnt(){ case "$1" in *"$2"*) fail "$3 (said: $1)";; *) ok "$3";; esac; }
D=/tmp/hcimig-data; img=/tmp/disk.img; export HCIMIG_DATA_DIR=$D
size() { stat -f -c '%b %S' "$D" | awk '{print int($1*$2/1048576)}'; }
# The script looks for the disk by its label and among the machine's disks; a
# test machine has others. Both are answered here with the test's own disk.
mkdir -p /tmp/bin
cat > /tmp/bin/blkid <<'E'
#!/bin/sh
if [ "$1" = -L ]; then
  [ -s /tmp/dev ] && [ "$(/usr/sbin/blkid -p -o value -s LABEL "$(cat /tmp/dev)")" = "$2" ] && cat /tmp/dev && exit 0
  exit 2
fi
exec /usr/sbin/blkid "$@"
E
cat > /tmp/bin/lsblk <<'E'
#!/bin/sh
case "$*" in *NAME,TYPE*) [ -s /tmp/shown ] && echo "$(cat /tmp/shown) disk"; exit 0;; esac
echo x
E
chmod +x /tmp/bin/*
run() { PATH=/tmp/bin:$PATH bash /src/bootimg/rootfs/usr/lib/hcimig/data-disk "$@"; }
truncate -s 300M "$img"
loop=$(losetup --show -f "$img") || { echo "FAIL no loop device in the test container"; exit 1; }
echo "$loop" > /tmp/dev
trap 'umount "$D" 2>/dev/null; losetup -d "$loop" 2>/dev/null' EXIT

out=$(run grow); rc=$?
[ "$rc" = 1 ] && ok "grow with nothing mounted ends with 1" || fail "grow with nothing mounted: exit $rc"
has "$out" "nothing to make larger" "and says so"
mountpoint -q "$D" && fail "grow mounted a disk over a running manager's data" || ok "and mounts nothing"

mkfs.ext4 -q -L HCIMIG-DATA "$loop"
out=$(run); rc=$?
[ "$rc" = 0 ] && has "$out" "manager state is kept on $loop" "the data disk is mounted" || fail "start: exit $rc: $out"
hasnt "$out" "made larger" "nothing is said of a size that did not change"
a=$(size)
head -c 5000000 /dev/urandom > "$D/jobs.json"; sum=$(sha256sum < "$D/jobs.json")

out=$(run grow); rc=$?
[ "$rc" = 0 ] && [ "$(size)" = "$a" ] && ok "grow on a disk of the same size changes nothing" || fail "grow, same size: exit $rc, $a then $(size) MiB"

# Larger while the manager runs.
truncate -s 900M "$img"; losetup -c "$loop"
out=$(run grow); rc=$?
b=$(size)
[ "$rc" = 0 ] && [ "$b" -gt 700 ] && ok "made larger while it is mounted: $a MiB, then $b MiB" || fail "grow while mounted: exit $rc, $a then $b MiB: $out"
has "$out" "it was made larger and is used to its end" "and says so"
[ "$(sha256sum < "$D/jobs.json")" = "$sum" ] && ok "what is on it stays" || fail "the data changed"

# Larger while the VM is off: the next start takes it.
umount "$D"; truncate -s 1500M "$img"; losetup -c "$loop"
out=$(run); rc=$?
c=$(size)
[ "$rc" = 0 ] && [ "$c" -gt 1200 ] && ok "made larger while the VM was off: $c MiB at the next start" || fail "at the next start: exit $rc, $c MiB: $out"
has "$out" "it was made larger and is used to its end" "and says so"
[ "$(sha256sum < "$D/jobs.json")" = "$sum" ] && ok "what is on it stays" || fail "the data changed"
out=$(run); hasnt "$out" "made larger" "said once"
umount "$D"

# A blank disk is prepared once; one with something on it never.
truncate -s 0 "$img"; truncate -s 300M "$img"; losetup -c "$loop"
ln -s "$loop" /tmp/blank; echo /tmp/blank > /tmp/shown # the script never takes a loop device by its own name
out=$(run); has "$out" "prepared the blank disk /tmp/blank" "a blank disk is prepared"
mountpoint -q "$D" && ok "and mounted" || fail "the prepared disk is not mounted: $out"
umount "$D"
truncate -s 0 "$img"; truncate -s 300M "$img"; losetup -c "$loop"; printf 'somebody' | dd of="$loop" bs=1 seek=1000000 conv=notrunc 2>/dev/null
out=$(run); rc=$?
[ "$rc" = 1 ] && has "$out" "in memory only" "a disk with something on it is left alone" || fail "a disk with something on it: exit $rc: $out"
[ "$(dd if="$loop" bs=1 skip=1000000 count=8 2>/dev/null)" = somebody ] && ok "and what is on it is still there" || fail "it was written to"

[ "$FAILS" = 0 ] && echo "all data disk checks passed" || { echo "$FAILS data disk check(s) failed"; exit 1; }
