#!/bin/sh
# Test which display adapters bootimg/rootfs/usr/lib/hcimig/finalize.sh finds
# drivers for in a copied Linux (display_drivers), on made-up module trees:
#   scripts/test-finalize-display.sh
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-display.sh --inside
fi
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
R=$(mktemp -d); FAILS=0
eval "$(sed -n '/^display_drivers() {/,/^}/p' "$FIN")"
KS="6.8.0-1"; boot_kernels() { printf '%s\n' $KS; }
is() { [ "$2" = "$3" ] && echo "ok   $1" || { echo "FAIL $1: \"$2\", want \"$3\""; FAILS=$((FAILS+1)); }; }
k() { mkdir -p "$R/lib/modules/$1"; : > "$R/lib/modules/$1/modules.alias"; : > "$R/lib/modules/$1/modules.builtin"; }
al() { echo "alias pci:v0000$2sv*sd*bc*sc*i* $3" >> "$R/lib/modules/$1/modules.alias"; }
k 6.8.0-1
is "a kernel without any" "$(display_drivers)" ""
al 6.8.0-1 15ADd00000405 vmwgfx; al 6.8.0-1 1234d00001111 bochs; al 6.8.0-1 1013d000000B8 cirrus
is "modules, qxl not among them" "$(display_drivers)" "vmware,std,cirrus"
al 6.8.0-1 1B36d00000100 qxl
is "qxl for the usual device only: not this platform's" "$(display_drivers)" "vmware,std,cirrus"
k 5.15.0-9; al 5.15.0-9 1234d00001111 bochs_drm; KS="6.8.0-1 5.15.0-9"
is "two kernels may start: what both have" "$(display_drivers)" "std"
KS=""
is "no kernel known" "$(display_drivers)" ""
[ "$FAILS" = 0 ]
