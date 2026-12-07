#!/bin/sh
# Test bootimg/rootfs/usr/lib/hcimig/probe-guest (what a powered-off source
# calls itself) in a container:
#   scripts/test-probe-guest.sh
# Small filesystem images stand in for the source's disks; they are built
# without mounting (mkfs -d) and handed to the script through
# HCIMIG_PROBE_DEVS. Mounting them needs loop devices, hence --privileged.
# The Windows branch (registry hives) is not covered here.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-probe-guest.sh --inside
fi
need="jq mkfs.ext4 mkfs.xfs"
for c in $need; do command -v "$c" >/dev/null 2>&1 || miss=1; done
[ -z "${miss:-}" ] || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq e2fsprogs xfsprogs >/dev/null 2>&1; }
for c in $need; do command -v "$c" >/dev/null 2>&1 || { echo "FAIL $c is not available in the test container"; exit 1; }; done

set +e -u
PROBE=/src/bootimg/rootfs/usr/lib/hcimig/probe-guest
T=$(mktemp -d /tmp/probe-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
export HCIMIG_PROBE_MNT=$T/mnt
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { [ "$1" = "$2" ] && ok "$3" || fail "$3 (got: $1, want: $2)"; }

ext4() { rm -f "$2"; truncate -s 64M "$2"; mkfs.ext4 -q -F -d "$1" "$2"; }
probe() { HCIMIG_PROBE_DEVS="$*" bash "$PROBE"; }

# 1. Ubuntu: os-release is a relative link into /usr/lib, as shipped.
R=$T/ubuntu; mkdir -p "$R/etc" "$R/usr/lib" "$R/usr/bin"; ln -s usr/bin "$R/bin"
printf 'NAME="Ubuntu"\nPRETTY_NAME="Ubuntu 22.04.4 LTS"\nID=ubuntu\n' > "$R/usr/lib/os-release"
ln -s ../usr/lib/os-release "$R/etc/os-release"
echo "web01" > "$R/etc/hostname"; echo "# fstab" > "$R/etc/fstab"
ext4 "$R" "$T/ubuntu.img"
out=$(probe "$T/ubuntu.img:ext4")
is "$(echo "$out" | jq -r .hostname)" web01 "Ubuntu: host name from /etc/hostname"
is "$(echo "$out" | jq -r .os)" "Ubuntu 22.04.4 LTS" "Ubuntu: system name through the os-release link"
is "$(echo "$out" | jq -r .platform)" linux "Ubuntu: platform"

# 2. An absolute os-release link must be followed inside the disk, not into
#    the running system (the container is Ubuntu 26.04: that would show).
R=$T/abs; mkdir -p "$R/etc" "$R/usr/lib" "$R/bin"
printf 'PRETTY_NAME="Debian GNU/Linux 12 (bookworm)"\n' > "$R/usr/lib/os-release"
ln -s /usr/lib/os-release "$R/etc/os-release"; echo "db-1.example.org" > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/abs.img"
out=$(probe "$T/abs.img:ext4")
is "$(echo "$out" | jq -r .os)" "Debian GNU/Linux 12 (bookworm)" "absolute link is read from the disk, not from the running system"
is "$(echo "$out" | jq -r .hostname)" db-1.example.org "dotted host name kept"

# 3. Old Red Hat style: no os-release, name in sysconfig, on XFS.
R=$T/el6; mkdir -p "$R/etc/sysconfig" "$R/bin"
echo "CentOS release 6.10 (Final)" > "$R/etc/redhat-release"
printf 'NETWORKING=yes\nHOSTNAME="erp-app"\n' > "$R/etc/sysconfig/network"; : > "$R/etc/fstab"
rm -f "$T/el6.img"; truncate -s 400M "$T/el6.img"; mkfs.xfs -q -f -p "$R" "$T/el6.img" 2>/dev/null || mkfs.xfs -q -f "$T/el6.img"
out=$(probe "$T/el6.img:xfs")
if [ "$(echo "$out" | jq -r '.os // empty')" = "" ]; then
  # mkfs.xfs here cannot populate from a directory: use ext4 for the content check.
  ext4 "$R" "$T/el6.img"; out=$(probe "$T/el6.img:ext4")
fi
is "$(echo "$out" | jq -r .os)" "CentOS release 6.10 (Final)" "old Red Hat: system name from redhat-release"
is "$(echo "$out" | jq -r .hostname)" erp-app "old Red Hat: host name from sysconfig/network"

# 4. A data disk first, the system second: the data disk is passed over.
R=$T/data; mkdir -p "$R/backups"; echo x > "$R/backups/file"
ext4 "$R" "$T/data.img"
out=$(probe "$T/data.img:ext4" "$T/ubuntu.img:ext4")
is "$(echo "$out" | jq -r .hostname)" web01 "a data disk is skipped and the system disk found after it"

# 5. Nothing recognisable: an empty object, exit status 0.
out=$(probe "$T/data.img:ext4"); rc=$?
is "$out" "{}" "no system found gives an empty object"
is "$rc" 0 "and does not fail the caller"

# 6. "localhost" is not a name worth showing; odd characters are dropped.
R=$T/lh; mkdir -p "$R/etc" "$R/bin"; printf 'PRETTY_NAME="Rocky Linux 9.3"\n' > "$R/etc/os-release"; echo "localhost.localdomain" > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/lh.img"; out=$(probe "$T/lh.img:ext4")
is "$(echo "$out" | jq -r '.hostname // "none"')" none "localhost is not reported as a name"
is "$(echo "$out" | jq -r .os)" "Rocky Linux 9.3" "the system name still is"
R=$T/odd; mkdir -p "$R/etc" "$R/bin"; printf 'PRETTY_NAME="X"\n' > "$R/etc/os-release"; printf 'my host;rm -rf\n' > "$R/etc/hostname"; : > "$R/etc/fstab"
ext4 "$R" "$T/odd.img"; out=$(probe "$T/odd.img:ext4")
is "$(echo "$out" | jq -r .hostname)" "myhostrm-rf" "characters outside letters, digits, dot, dash and underscore are dropped"

# 7. Nothing was written to an image by probing it.
before=$(sha256sum "$T/ubuntu.img" | cut -d' ' -f1); probe "$T/ubuntu.img:ext4" >/dev/null
is "$(sha256sum "$T/ubuntu.img" | cut -d' ' -f1)" "$before" "the disk is byte-for-byte unchanged after the probe"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
