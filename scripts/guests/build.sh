#!/bin/sh
# Build realistic test disks of Red Hat family guests, as a VMware install
# of them looks, for trying the guest adaptation on systems it has not met:
#
#   scripts/guests/build.sh rocky9-uefi|rocky8-bios|all [outdir]
#
#   rocky9-uefi  12 GiB, GPT: EFI system partition (shim + grub2-efi,
#                EFI/rocky and the fallback EFI/BOOT/BOOTX64.EFI), /boot xfs,
#                LVM rl/root (xfs) and rl/swap; NetworkManager keyfile
#   rocky8-bios  12 GiB, MBR, grub2 for BIOS, /boot xfs, LVM as above;
#                ifcfg-ens192 with a HWADDR line
#
# Both: two kernels, each with a host-only ramdisk that holds the VMware
# drivers (vmw_pvscsi, mptspi/mptsas, vmxnet3) and NO VirtIO driver, plus the
# generic rescue entry; SELinux enforcing with every file labelled; a fixed
# address 192.0.2.50/24 on ens192; chrony, sshd (no host keys yet), firewalld,
# open-vm-tools; root's password locked; root logged in by itself on tty1
# and ttyS0 only; about 1.3 GiB of data listed in /root/manifest.sha256.
# Inside, check the data with:  cd / && sha256sum -c --quiet /root/manifest.sha256
#
# Only Docker is needed (a privileged linux/amd64 container of rockylinux:N
# from Docker Hub; packages from dl.rockylinux.org only). The disk is made in
# the Docker volume hcimig-guestbuild, copied out as a sparse file
# <outdir>/<name>.raw (default outdir: build/guests of this tree), and the
# volume is removed again.
set -e
root=$(cd "$(dirname "$0")/../.." && pwd)
what=${1:?usage: scripts/guests/build.sh rocky9-uefi|rocky8-bios|all [outdir]}
out=${2:-$root/build/guests}
mkdir -p "$out"
out=$(cd "$out" && pwd)

one() { # name el firmware
  echo "== $1 (Rocky Linux $2, $3)"
  start=$(date +%s)
  docker volume create hcimig-guestbuild >/dev/null 2>&1 || : # podman refuses one that exists
  rc=0
  docker run --rm --privileged --platform linux/amd64 --name "hcimig-guestbuild-$1" \
    -v hcimig-guestbuild:/work -v "$root/scripts/guests":/g:ro -v "$out":/out \
    "rockylinux:$2" bash /g/inside.sh "$2" "$3" "$1" || rc=$?
  docker volume rm hcimig-guestbuild >/dev/null || true
  [ "$rc" = 0 ] || { echo "FAILED: $1"; exit 1; }
  echo "   built in $(( $(date +%s) - start )) s: $(ls -l "$out/$1.raw" | awk '{print $5}') bytes, $(du -h "$out/$1.raw" | cut -f1) on disk"
}

case "$what" in
  rocky9-uefi) one rocky9-uefi 9 uefi ;;
  rocky8-bios) one rocky8-bios 8 bios ;;
  all) one rocky9-uefi 9 uefi; one rocky8-bios 8 bios ;;
  *) echo "unknown guest $what"; exit 2 ;;
esac
