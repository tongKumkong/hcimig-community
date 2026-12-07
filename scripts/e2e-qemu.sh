#!/bin/sh
# Local rehearsal without any HCI: boot the hcimig ISO in a QEMU VM that has
# the virtual hardware the tool requests on HCI (IDE disk, e1000 NIC),
# migrate a raw disk image into it with a final pass, then boot the VM from
# the migrated disk and wait for a login prompt on the serial console.
#
#   scripts/e2e-qemu.sh <source.raw> [workdir] [bios|uefi]
set -e
src=$1; work=${2:-/tmp/hcimig-e2e}; fw=${3:-bios}
root=$(cd "$(dirname "$0")/.." && pwd)
agent=${HCIMIG_AGENT:-$root/dist/hcimig-$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')}
port=${PORT:-17443}
[ -f "$src" ] || { echo "usage: $0 source.raw [workdir] [bios|uefi]"; exit 2; }
mkdir -p "$work"; cd "$work"; rm -f serial-*.log qemu.pid mon.sock
size=$(wc -c < "$src"); rm -f target.img; truncate -s $((size + 64*1024*1024)) target.img
fwargs=""
if [ "$fw" = uefi ]; then
  code=$(ls /opt/homebrew/share/qemu/edk2-x86_64-code.fd /usr/share/OVMF/OVMF_CODE.fd 2>/dev/null | head -1)
  fwargs="-drive if=pflash,format=raw,readonly=on,file=$code"
fi
common="-machine pc -cpu max -smp 4 -m 2048 -accel tcg,thread=multi $fwargs -drive file=target.img,if=ide,format=raw \
  -netdev user,id=n0,hostfwd=tcp:127.0.0.1:$port-:7443 -device e1000,netdev=n0,mac=52:54:00:12:34:56 -display none -monitor none -pidfile qemu.pid -daemonize"
stop() { [ -f qemu.pid ] && kill "$(cat qemu.pid)" 2>/dev/null; rm -f qemu.pid; sleep 1; }
trap stop EXIT

echo "== 1. boot the hcimig ISO on the empty VM ($fw)"
qemu-system-x86_64 $common -cdrom "$root/dist/hcimig-boot.iso" -boot d -serial file:serial-iso.log
i=0; until grep -q 'listening on' serial-iso.log 2>/dev/null; do i=$((i+1)); [ $i -gt 120 ] && { echo "boot image did not come up"; tail -20 serial-iso.log; exit 1; }; sleep 3; done
token=$(tr -d '\r' < serial-iso.log | sed -n 's/.*--token \([0-9a-f]*\).*/\1/p' | tail -1)
echo "   receiver is up"

echo "== 2. final pass: send $src"
HCIMIG_TOKEN=$token "$agent" agent --target 127.0.0.1:$port --image "$src" --final --fix keep_mac=0 2>&1 | grep -vE 'syncing:' | sed 's/^/   /'
stop

echo "== 3. boot the VM from the migrated disk"
qemu-system-x86_64 $common -boot c -serial file:serial-disk.log
i=0; until grep -qiE 'login:' serial-disk.log 2>/dev/null; do
  i=$((i+1)); [ $i -gt 200 ] && { echo "NO LOGIN PROMPT - last console output:"; tr -d '\r' < serial-disk.log | tail -25; exit 1; }; sleep 3
done
echo "   guest reached a login prompt:"; tr -d '\r' < serial-disk.log | grep -aiE 'login:|Welcome to|Linux version' | tail -3 | sed 's/^/   /'
echo "== PASS"
