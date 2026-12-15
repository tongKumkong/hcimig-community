#!/bin/sh
# Test the Btrfs subvolume options of fstab lines in
# bootimg/rootfs/usr/lib/hcimig/finalize.sh (the block between
# "# BEGIN fstabopts" and "# END fstabopts"), and, where the container may
# use loop devices, a real Btrfs with /var as a subvolume of its own:
#   scripts/test-finalize-btrfs.sh
# Runs in a container. Nothing outside the container is written; the
# repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash -c 'command -v mkfs.btrfs >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq btrfs-progs >/dev/null 2>&1; }; sh /src/scripts/test-finalize-btrfs.sh --inside'
fi

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/btrfs-test.XXXXXX)
trap 'umount "$T/var" "$T/top" 2>/dev/null; [ -n "${LOOP:-}" ] && losetup -d "$LOOP" 2>/dev/null; rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }

sed -n '/^# BEGIN fstabopts/,/^# END fstabopts/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the fstabopts block was not found in finalize.sh"; exit 1; }
sv() { bash -c ". '$T/block.sh'; fstab_subvol \"\$1\" \"\$2\"" _ "$1" "$2"; }
eq() { [ "$2" = "$3" ] && ok "$1" || fail "$1: got '$2', want '$3'"; }

eq "openSUSE /var"              "$(sv btrfs 'subvol=/@/var')"                         "subvol=/@/var"
eq "among other options"        "$(sv btrfs 'rw,noatime,compress=zstd:1,subvol=@var,space_cache=v2')" "subvol=@var"
eq "by id"                      "$(sv btrfs 'defaults,subvolid=258')"                 "subvolid=258"
eq "both"                       "$(sv btrfs 'subvolid=258,subvol=@var')"              "subvolid=258,subvol=@var"
eq "Btrfs without a subvolume"  "$(sv btrfs 'defaults')"                              ""
eq "ext4 never"                 "$(sv ext4 'defaults,subvol=x')"                      ""
eq "no options"                 "$(sv btrfs '')"                                      ""
# The line that uses it mounts with the option and says so.
grep -qF 'mount ${sub:+-o "$sub"} "$d" "$R$mp"' "$FIN" && ok "the fstab mounts use it" || fail "the fstab mounts do not pass the subvolume"

# Which lines of fstab are opened, and in which order: the two lines of
# finalize.sh that choose them, run on the fstab of a SLES 15. /usr/local is
# a subvolume of its own there and holds the copy of the hcimig agent.
printf '%s\n' 'UUID=a / btrfs defaults 0 0' 'UUID=a /usr/local btrfs subvol=/@/usr/local 0 0' 'UUID=a /var btrfs subvol=/@/var 0 0' \
  'UUID=b /usr ext4 defaults 0 2' 'UUID=a /home btrfs subvol=/@/home 0 0' 'UUID=c /boot/efi vfat defaults 0 2' '#UUID=d /usr/local ext4 defaults 0 2' > "$T/fstab"
grep -F "done < <(awk '\$2==\"/boot\"" "$FIN" | sed "s/.*<(awk '//; s/' \"\$R.*//" > "$T/pick.awk"
got=$(awk -f "$T/pick.awk" "$T/fstab" | while read -r spec mp rest; do case "$spec" in \#*|"") continue ;; esac; printf '%s ' "$mp"; done)
eq "the volumes opened, /usr before /usr/local" "$got" "/var /usr /usr/local /boot/efi "
grep -qF '/boot|/boot/efi|/efi|/usr|/usr/local|/var) ;;' "$FIN" && ok "/usr/local is among the folders opened" || fail "/usr/local is not opened"

# A real Btrfs: the default subvolume is the root, /var is "@var".
if command -v mkfs.btrfs >/dev/null 2>&1 && truncate -s 300M "$T/img" && LOOP=$(losetup -f --show "$T/img" 2>/dev/null) && mkfs.btrfs -q "$LOOP" 2>/dev/null; then
  mkdir -p "$T/top" "$T/var"
  if mount "$LOOP" "$T/top" 2>/dev/null; then
    btrfs subvolume create "$T/top/@var" >/dev/null 2>&1
    echo root > "$T/top/which"; echo var > "$T/top/@var/which"
    umount "$T/top"
    mount "$LOOP" "$T/var" 2>/dev/null; eq "without the option: the default subvolume (the trap)" "$(cat "$T/var/which" 2>/dev/null)" "root"; umount "$T/var" 2>/dev/null
    o=$(sv btrfs 'defaults,subvol=@var')
    mount -o "$o" "$LOOP" "$T/var" 2>/dev/null; eq "with the option from fstab: /var's own content" "$(cat "$T/var/which" 2>/dev/null)" "var"; umount "$T/var" 2>/dev/null
    # The record names the default subvolume when it is not the top one (a
    # system with snapshots: openSUSE's root is @/.snapshots/1/snapshot).
    grep -F 'svd=$(btrfs subvolume show "$P"' "$FIN" | head -n 1 > "$T/svd.sh"; grep -F 'case "$svd" in' "$FIN" | head -n 1 >> "$T/svd.sh"
    svd_of() { bash -c "P='$T/top'; sv=''; svd=''; . '$T/svd.sh'; printf '%s' \"\$svd\""; }
    mount "$LOOP" "$T/top" 2>/dev/null; eq "the top subvolume as default: nothing added" "$(svd_of)" ""
    mkdir -p "$T/top/@/.snapshots/1"; btrfs subvolume create "$T/top/@/.snapshots/1/snapshot" >/dev/null 2>&1
    btrfs subvolume set-default "$T/top/@/.snapshots/1/snapshot" >/dev/null 2>&1; umount "$T/top"
    mount "$LOOP" "$T/top" 2>/dev/null; eq "a snapshot as default: named" "$(svd_of)" "@/.snapshots/1/snapshot"; umount "$T/top" 2>/dev/null
    grep -qF '${svd:+, the default subvolume $svd}' "$FIN" && ok "the root line of the record carries it" || fail "the root line does not name the default subvolume"
  else
    echo "skip the real Btrfs mount (no Btrfs in this kernel)"
  fi
else
  echo "skip the real Btrfs part (no loop device or mkfs.btrfs here)"
fi
[ "$FAILS" = 0 ] && echo "all passed" || { echo "$FAILS failed"; exit 1; }
