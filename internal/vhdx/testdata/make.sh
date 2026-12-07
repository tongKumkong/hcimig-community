#!/bin/sh
# Regenerates the fixtures of internal/vhdx from one raw image with known
# content and holes (written by the package's own test, TestWriteRaw), using
# qemu-img as an independent producer of VHDX and VHD files.
#   needs: Docker (scripts/go.sh) and qemu-img on this computer
#   usage: internal/vhdx/testdata/make.sh
set -e
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../../.." && pwd)
QEMU_IMG=${QEMU_IMG:-qemu-img}
cd "$root"
scripts/go.sh test ./internal/vhdx/ -run '^TestWriteRaw$' -count=1 -args -write-raw testdata/raw.img
cd "$here"
rm -f ./*.gz
"$QEMU_IMG" convert -f raw -O vhdx -o subformat=dynamic raw.img dyn.vhdx
"$QEMU_IMG" convert -f raw -O vhdx -o subformat=dynamic,block_size=1M raw.img dyn1m.vhdx
"$QEMU_IMG" convert -f raw -O vhdx -o subformat=fixed raw.img fixed.vhdx
"$QEMU_IMG" convert -f raw -O vpc -o subformat=dynamic,force_size=on raw.img dyn.vhd
"$QEMU_IMG" convert -f raw -O vpc -o subformat=fixed,force_size=on raw.img fixed.vhd
for f in dyn.vhdx dyn1m.vhdx fixed.vhdx dyn.vhd fixed.vhd; do
	gzip -9 -n "$f"
done
rm -f raw.img
"$QEMU_IMG" --version | head -1 > qemu-img-version.txt
ls -l
