#!/bin/sh
# Test how bootimg/rootfs/usr/lib/hcimig/finalize.sh corrects where the GRUB
# package of Debian and Ubuntu installs itself (block grubmemory):
#   scripts/test-finalize-grubmemory.sh
# With the real debconf, that of the container itself.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-grubmemory.sh --inside
fi
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d); trap 'rm -rf "$T"' EXIT; FAILS=0; OUT=$T/out
log() { echo "LOG $*" >> "$OUT"; }; fact() { :; }; warn() { echo "WARN $*" >> "$OUT"; }
chroot() { shift; "$@"; }
timeout() { shift; "$@"; }
eval "$(sed -n '/^# BEGIN grubmemory/,/^# END grubmemory/p' "$FIN")"
type grub_memory >/dev/null 2>&1 && command -v debconf-communicate >/dev/null || { echo "FAIL the function or debconf is missing"; exit 1; }
head -c 512 /dev/zero > "$T/plain"; { head -c 400 /dev/zero; printf 'GRUB \0Geom'; head -c 100 /dev/zero; } > "$T/grub"
Q=""
check() { # DESCRIPTION FIRMWARE VIRTIO DISKS STORED EXPECTED [WORDS]
  FIRMWARE=$2 VIRTIO_OK=$3 TDISKS=$4; : > "$OUT"
  Q=grub-pc/install_devices; [ "$2" = uefi ] && Q=grub-efi/install_devices
  echo "grub-pc $Q multiselect $5" | debconf-set-selections
  grub_memory ""
  local got; got=$(gm_get "" $Q)
  if [ "$got" = "$6" ] && { [ -z "${7:-}" ] && [ ! -s "$OUT" ] || grep -q -- "${7:-^$}" "$OUT"; }; then echo "ok   $1"; else echo "FAIL $1: stored '$got'; $(cat "$OUT")"; FAILS=$((FAILS+1)); fi
}
check "BIOS, VirtIO: the disk's new name" bios 1 "$T/grub $T/plain" /dev/sda /dev/vda 'LOG .* installed itself to /dev/sda, .* now to /dev/vda'
check "a name with the old serial number" bios 1 "$T/grub" /dev/disk/by-id/scsi-36000c29aaaa /dev/vda 'now to /dev/vda'
check "GRUB on the second disk, and on two disks" bios 1 "$T/plain $T/grub $T/grub" "/dev/sdb, /dev/sdc" "/dev/vdb, /dev/vdc" 'now to /dev/vdb, /dev/vdc'
check "it stays on IDE: the name is still right, nothing is changed" bios 0 "$T/grub" /dev/sda /dev/sda
check "IDE, a name with the old serial number" bios 0 "$T/grub" /dev/disk/by-id/ata-x /dev/sda 'now to /dev/sda'
check "from a VirtIO disk to a VirtIO disk: nothing is changed" bios 1 "$T/grub" /dev/vda /dev/vda
check "nothing stored: nothing is changed" bios 1 "$T/grub" "" ""
check "UEFI: emptied, so the package takes the mounted partition" uefi 1 "$T/grub" /dev/sda1 "" 'now to the EFI partition mounted at /boot/efi'
printf 'FGET grub-efi/install_devices seen\n' | debconf-communicate 2>/dev/null | grep -q '^0 false' && echo "ok   and marked as not seen" || { echo "FAIL still marked as seen"; FAILS=$((FAILS+1)); }
debconf-set-selections() { cat >/dev/null; }
Q=grub-pc/install_devices; FIRMWARE=bios VIRTIO_OK=1 TDISKS=$T/grub; echo "grub-pc $Q multiselect /dev/sda" | command debconf-set-selections; : > "$OUT"; grub_memory ""
grep -q 'WARN .* still installs itself to /dev/sda.*sudo dpkg-reconfigure grub-pc' "$OUT" && echo "ok   a memory that did not take it is a warning, with the command" || { echo "FAIL $(cat "$OUT")"; FAILS=$((FAILS+1)); }
[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
