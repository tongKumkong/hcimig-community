#!/bin/sh
# Writes the two files that go with every image and every release:
#   THIRD-PARTY-PACKAGES.txt   which software of other projects is in the image, at which version
#   THIRD-PARTY-LICENSES.txt   their licence texts, as their packages ship them
# usage: mknotice.sh <collected> <out> <version>
# <collected> is filled while the image is built (Dockerfile, hardware/pick-firmware.sh):
#   doc/<package>/copyright ...   packages.txt   kernel-packages.txt   firmware-packages.txt   bootloader-packages.txt
# The build fails when a list is empty or the licence texts are missing: an
# image must not leave the build without them.
set -e
src=$1; out=$2; ver=$3
for f in packages.txt kernel-packages.txt firmware-packages.txt bootloader-packages.txt; do
  [ -s "$src/$f" ] || { echo "mknotice: $f is missing or empty" >&2; exit 1; }
done
n=$(find "$src/doc" -type f -name copyright | wc -l)
[ "$n" -ge 100 ] || { echo "mknotice: only $n licence files were collected" >&2; exit 1; }
find "$src/doc" -type f -path '*linux-image-*' -name copyright | grep -q . || { echo "mknotice: the kernel's licence file is missing" >&2; exit 1; }
find "$src/doc" -type f -path '*linux-firmware*' | grep -q . || { echo "mknotice: the firmware packages' licence files are missing" >&2; exit 1; }
mkdir -p "$out"
{
cat <<TXT
hcimig boot image $ver: software from other projects
=====================================================================

hcimig's own code is licensed under the Apache License 2.0 (see LICENSE and
NOTICE); it includes code of OpenVDDK, under the same licence (see NOTICE). The boot image (hcimig-boot.iso, hcimig-manager.iso, and the files
for network boot) is a small Linux system and therefore also contains
software from other projects:

  - packages of the Ubuntu distribution, release 26.04, installed as Ubuntu
    publishes them (documentation, unused kernel modules and a few unused
    programs are removed to save memory; nothing is recompiled or patched);
  - the Ubuntu kernel and its modules;
  - firmware files for storage and network hardware, from Ubuntu's
    linux-firmware packages;
  - the GRUB boot loader.

Each of them keeps its own licence. The licence texts, as the packages ship
them, are in THIRD-PARTY-LICENSES.txt next to this file.

Source code. The lists below give every package with its version and its
source package. The source of each is published by Ubuntu at
    https://launchpad.net/ubuntu/+source/<source package>/<source version>
and can be fetched on an Ubuntu system with
    apt-get source <source package>=<source version>

hcimig is a community-supported tool. It is not affiliated with or endorsed
by Canonical Ltd or by Sangfor. Ubuntu is a trademark of Canonical Ltd.

TXT
echo "System packages (package, version, source package, source version)"
echo "---------------------------------------------------------------------"
sort "$src/packages.txt"
echo
echo "Kernel and modules (package, version; source package: linux)"
echo "---------------------------------------------------------------------"
sort "$src/kernel-packages.txt"
echo
echo "Firmware (package, version; source package: linux-firmware). Only the"
echo "files that storage and network drivers ask for are taken."
echo "---------------------------------------------------------------------"
sort "$src/firmware-packages.txt"
echo
echo "Boot loader (package, version, source package, source version)"
echo "---------------------------------------------------------------------"
sort "$src/bootloader-packages.txt"
} > "$out/THIRD-PARTY-PACKAGES.txt"
{
echo "hcimig boot image $ver: licence texts of the software from other projects"
echo "(the list of packages and where their source is: THIRD-PARTY-PACKAGES.txt)"
(cd "$src/doc" && find . -type f ! -name '*.gz' | sort) | while IFS= read -r f; do
  printf '\n\n=====================================================================\n%s\n=====================================================================\n\n' "${f#./}"
  cat "$src/doc/$f"
done
} > "$out/THIRD-PARTY-LICENSES.txt"
echo "licences: $n package licence files, $(wc -l < "$src/packages.txt") system packages, $(du -k "$out/THIRD-PARTY-LICENSES.txt" | cut -f1) KB of licence text"
