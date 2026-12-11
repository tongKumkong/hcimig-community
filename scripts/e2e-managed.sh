#!/bin/sh
# Managed rehearsal without any HCI: manager + site ISO + a QEMU "destination
# VM" that enrolls by itself + an agent sending an image, driven through the
# manager API (create job -> provision -> sync -> cutover). The VM has no
# port forward, so the data must travel through the manager's relay.
#
#   scripts/e2e-managed.sh <source.raw> [workdir]
#   HCIMIG_BIN, HCIMIG_DIST: this machine's hcimig and the folder with the built
#   files, when they are not in dist/.
set -e
src=$1; work=${2:-/tmp/hcimig-e2e-managed}
root=$(cd "$(dirname "$0")/.." && pwd)
bin=${HCIMIG_BIN:-$root/dist/hcimig-$(uname -s | tr A-Z a-z)-$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')}
[ -f "$src" ] || { echo "usage: $0 source.raw [workdir]"; exit 2; }
rm -rf "$work"; mkdir -p "$work"; cd "$work"
P=18443; RP=17444
pids=""
cleanup() { for p in $pids; do kill "$p" 2>/dev/null; done; [ -f qemu.pid ] && kill "$(cat qemu.pid)" 2>/dev/null; true; }
trap cleanup EXIT

echo "== 1. manager"
"$bin" manager --data "$work/mgr" --dist "${HCIMIG_DIST:-$root/dist}" --port $P --relay-port $RP > manager.log 2>&1 &
pids="$pids $!"
i=0; until grep -q 'console  https' manager.log 2>/dev/null; do i=$((i+1)); [ $i -gt 50 ] && { cat manager.log; exit 1; }; sleep 0.2; done
url=$(sed -n 's/.*console  \(https:[^ ]*\).*sha256 \([0-9a-f]*\)).*/\1#sha256=\2/p' manager.log | head -1)
admin=$(cat "$work/mgr/admin-token")
api() { m=$1; p=$2; shift 2; curl -sk -X "$m" -H "Authorization: Bearer $admin" -H 'X-Hcimig: 1' -H 'Content-Type: application/json' "https://127.0.0.1:$P$p" "$@"; }
jqs() { api GET /api/state | jq -r "$1"; }
echo "   up at ${url%%#*}"

echo "== 2. source agent (enrolls, then waits for instructions)"
HCIMIG_ENROLL=$(api GET /api/enroll | jq -r '.. | strings' | sed -n "s/.*HCIMIG_ENROLL='\{0,1\}\([A-Za-z0-9_-]*\).*/\1/p" | head -1) "$bin" agent --manager "$url" --image "$src" --name e2e-source > agent.log 2>&1 &
pids="$pids $!"
i=0; until [ "$(jqs '[.nodes[]|select(.kind=="agent" and .online)]|length')" = 1 ]; do i=$((i+1)); [ $i -gt 50 ] && { cat agent.log; exit 1; }; sleep 1; done
sid=$(jqs '.nodes[]|select(.kind=="agent")|.id')

echo "== 3. job: create, provision (manual destination)"
jid=$(api POST /api/jobs -d "{\"source_node\":\"$sid\",\"name\":\"e2e-vm\",\"destination\":\"manual\",\"path\":\"relay\"}" | jq -r .id)
api POST "/api/jobs/$jid/provision" >/dev/null
wait_state() { i=0; until s=$(jqs ".jobs[]|select(.id==\"$jid\")|.state"); [ "$s" = "$1" ]; do
    [ "$s" = failed ] && { echo "job failed: $(jqs ".jobs[]|select(.id==\"$jid\")|.detail")"; jqs ".jobs[]|select(.id==\"$jid\")|.log[]"; exit 1; }
    i=$((i+1)); [ $i -gt ${2:-200} ] && { echo "timeout waiting for $1 (state $s)"; exit 1; }; sleep 3; done; }
echo "== 4. the image for this job's new VM (boots, enrolls and binds by itself), then sync and cutover"
# /dl/site.iso alone is the image that boots a source machine; with ?job= it is the image for that job's new VM.
curl -sk -H "Authorization: Bearer $admin" -o site.iso "https://127.0.0.1:$P/dl/site.iso?job=$jid"
size=$(wc -c < "$src"); truncate -s $((size + 64*1024*1024)) target.img
qemu-system-x86_64 -machine pc -cpu max -smp 4 -m 2048 -accel tcg,thread=multi -drive file=target.img,if=ide,format=raw \
  -netdev user,id=n0 -device e1000,netdev=n0,mac=52:54:00:aa:bb:01 -display none -monitor none -pidfile qemu.pid -daemonize \
  -cdrom site.iso -boot d -serial file:serial-iso.log
i=0; until [ "$(jqs '[.nodes[]|select(.kind=="receiver" and .online)]|length')" = 1 ]; do i=$((i+1)); [ $i -gt 100 ] && { echo "VM did not enroll"; tr -d '\r' < serial-iso.log | tail -15; exit 1; }; sleep 3; done
echo "   VM enrolled: $(jqs '.nodes[]|select(.kind=="receiver")|.name + " disks(MB)=" + (.disk_mb|tostring)')"
wait_state ready 40;  echo "   VM bound to the job automatically"
api POST "/api/jobs/$jid/sync" >/dev/null; wait_state synced; echo "   first sync done"
api POST "/api/jobs/$jid/sync" >/dev/null; wait_state synced; echo "   second sync done"
api POST "/api/jobs/$jid/cutover" >/dev/null; wait_state done 300
jqs ".jobs[]|select(.id==\"$jid\")|.log[]" | sed 's/^/   /' | cut -c1-200
jqs ".jobs[]|select(.id==\"$jid\")|.passes[]|\"   pass final=\(.final) ok=\(.ok) changed=\(.changed) wire=\(.wire) sec=\(.seconds|floor)\""
grep -c 'relay: job' manager.log | sed 's/^/   relay sessions: /'

echo "== 5. boot the VM from its own disk"
i=0; while [ -f qemu.pid ] && kill -0 "$(cat qemu.pid 2>/dev/null)" 2>/dev/null; do i=$((i+1)); [ $i -gt 30 ] && { kill "$(cat qemu.pid)"; break; }; sleep 2; done   # manual driver powers the VM off
rm -f qemu.pid
qemu-system-x86_64 -machine pc -cpu max -smp 4 -m 2048 -accel tcg,thread=multi -drive file=target.img,if=ide,format=raw \
  -netdev user,id=n0 -device e1000,netdev=n0,mac=52:54:00:aa:bb:01 -display none -monitor none -pidfile qemu.pid -daemonize -boot c -serial file:serial-disk.log
i=0; until grep -qi 'login:' serial-disk.log 2>/dev/null; do i=$((i+1)); [ $i -gt 200 ] && { echo "NO LOGIN PROMPT"; tr -d '\r' < serial-disk.log | tail -20; exit 1; }; sleep 3; done
echo "   guest reached a login prompt"; cmp -n "$size" "$src" target.img >/dev/null 2>&1 && echo "   (disk identical to source)" || echo "   (disk differs from the source image, as expected after the guest was adapted and booted)"
echo "== PASS"
