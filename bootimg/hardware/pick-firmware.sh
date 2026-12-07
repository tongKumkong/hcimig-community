#!/bin/bash
# Run while the boot image is built (Dockerfile): collects the firmware
# files that the image's storage and network drivers ask for, and only
# those, under /hcimig-hardware. They do NOT go into the system that every
# start loads into memory: the build packs that folder as a file of its own
# on the medium (boot/hardware.img, the "hardware pack"), and the first
# stage loads it only on a physical machine or when the boot menu's entry
# for one is chosen (owner, 2026-12-06: a VM does not need it loaded).
#
# Why: the image starts physical servers too, as a source that is read with
# its system switched off and as a destination. Some of their cards do
# nothing without a file the driver loads: no link on a Broadcom NetXtreme
# II (bnx2, bnx2x) or a QLogic FastLinQ (qed), no full function on an Intel
# E810 (ice), no start for some Fibre Channel adapters. Ubuntu's firmware
# packages are several hundred MB, most of it for graphics and wireless
# cards, and every MB of the image is held in RAM: so the files are taken
# by what the drivers name (modinfo -F firmware), about 12 MB.
#
# What was taken and what a driver names but Ubuntu does not ship is written
# to /usr/share/hcimig/hardware-firmware.txt (check.sh reads it).
set -eu
KVER=$(cat /etc/hcimig-kernel)
K=/usr/lib/modules/$KVER/kernel
# Ubuntu's packages that hold files for these drivers (measured 2026-12-06
# on 26.04: misc 5.4 MB, qlogic 4.9, netronome 1.3, realtek 0.1, intel-misc).
PKGS="linux-firmware-misc linux-firmware-qlogic linux-firmware-realtek linux-firmware-netronome linux-firmware-intel-misc"
# Where the drivers of disks, disk controllers and wired network cards are.
DIRS="drivers/ata drivers/scsi drivers/message drivers/nvme drivers/block drivers/net/ethernet drivers/net/phy drivers/net/usb drivers/net/fddi drivers/usb/host"
# Not taken: the ASICs of network switches (3.6 MB), which no server has.
SKIP='^(mlxsw_.*)$'

mkdir -p /tmp/fw/x && cd /tmp/fw
# shellcheck disable=SC2086
apt-get download $PKGS >/dev/null
for d in *.deb; do dpkg-deb --fsys-tarfile "$d" | busybox tar -x -C x; done
SRC=/tmp/fw/x/usr/lib/firmware
[ -d "$SRC" ] || { echo "pick-firmware: Ubuntu's firmware packages have no usr/lib/firmware" >&2; exit 1; }
DST=/hcimig-hardware/usr/lib/firmware
LIST=/usr/share/hcimig/hardware-firmware.txt
mkdir -p "$DST" "$(dirname "$LIST")"
: > "$LIST.tmp"
shopt -s nullglob
cd "$K"
for dir in $DIRS; do
  [ -d "$dir" ] || continue
  while read -r ko; do
    m=${ko##*/}; m=${m%%.ko*}
    [[ $m =~ $SKIP ]] && continue
    while read -r f; do
      [ -n "$f" ] || continue
      got=0
      # A name may hold a pattern; a file may be stored compressed, and may
      # be a link to the file of another version: the link's target is taken.
      for g in "$SRC"/$f "$SRC"/$f.zst "$SRC"/$f.xz; do
        [ -f "$g" ] || continue
        rel=${g#"$SRC"/}
        mkdir -p "$DST/$(dirname "$rel")"
        cp -L "$g" "$DST/$rel" && got=1
      done
      if [ "$got" = 1 ]; then echo "present $m $f"; else echo "missing $m $f"; fi >> "$LIST.tmp"
    done < <(modinfo -F firmware "$ko" 2>/dev/null)
  done < <(find "$dir" -name '*.ko*' | sort)
done
sort -u "$LIST.tmp" > "$LIST"; rm -f "$LIST.tmp"
chmod -R a+rX "$DST"
echo "firmware: $(grep -c '^present ' "$LIST") file(s) for $(grep '^present ' "$LIST" | cut -d' ' -f2 | sort -u | wc -l) driver(s), $(du -sk "$DST" | cut -f1) KB; $(grep -c '^missing ' "$LIST") named by a driver but not shipped by Ubuntu"
# The firmware packages' names, versions and licence texts go with the image
# (licences/mknotice.sh puts them on the ISO and next to a release).
mkdir -p /hcimig-licences/doc
ls /tmp/fw/*.deb | sed -e 's|.*/||' -e 's/_all\.deb$//' -e 's/_amd64\.deb$//' -e 's/_/ /' > /hcimig-licences/firmware-packages.txt
(cd /tmp/fw/x/usr/share/doc && find . -type f ! -name '*.gz' | cpio -pdm --quiet /hcimig-licences/doc)
cd / && rm -rf /tmp/fw
