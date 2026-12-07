#!/bin/sh
# Make a boot image with this tree's scripts and hcimig binary for the
# emulator runs, without a full image build (which downloads Ubuntu
# packages): the last bootimg/build.sh output (the Docker image
# hcimig-bootimg:build, which keeps the unpacked root) is packed again with
# bootimg/rootfs/ and the given binary laid over it.
#
#   scripts/guests/repack-iso.sh <hcimig linux-amd64 binary> <out.iso>
#
# The archive is compressed faster than in a release (zstd -6): this image
# is for tests only. What differs from bootimg/build.sh: the Ubuntu packages
# and the first stage are those of the last full build.
set -e
root=$(cd "$(dirname "$0")/../.." && pwd)
bin=$(cd "$(dirname "$1")" && pwd)/$(basename "$1")
out=$(cd "$(dirname "$2")" && pwd); name=$(basename "$2")
version=${VERSION:-guesttest-$(date -u +%m%d.%H%M)}
docker run --rm --platform linux/amd64 -v "$root/bootimg/rootfs":/newroot:ro -v "$bin":/hcimig:ro -v "$out":/o \
  -e V="$version" -e N="$name" hcimig-bootimg:build bash -c '
set -e
cp -a /newroot/. /rootfs/
chmod 0755 /rootfs/usr/bin/hcimig-menu /rootfs/usr/lib/hcimig/*
cp /hcimig /rootfs/usr/bin/hcimig; chmod 0755 /rootfs/usr/bin/hcimig
cp /hcimig /rootfs/usr/share/hcimig/dist/hcimig-linux-amd64 2>/dev/null || true
echo "$V" > /rootfs/etc/hcimig-version
cd /rootfs
find . -xdev -print0 | cpio --null -o -H newc --quiet | zstd -T0 -6 -q > /iso/boot/initrd.img
size=$(stat -c %s /iso/boot/initrd.img); sum=$(sha256sum /iso/boot/initrd.img | cut -d" " -f1)
echo "$size $sum" > /iso/boot/initrd.img.sum
echo "$size $sum $(du -skx . | cut -f1) $V" > /stage1/hcimig-stage1/expect
cd /stage1 && find . -print0 | cpio --null -o -H newc -R 0:0 --quiet | xz -6 --check=crc32 > /iso/boot/stage1.img
grub-mkrescue -o /o/$N /iso -- -volid HCIMIG >/dev/null 2>&1
echo "packed $V: $(stat -c %s /o/$N) bytes"'
