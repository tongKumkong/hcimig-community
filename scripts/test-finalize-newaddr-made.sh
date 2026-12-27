#!/bin/bash
# Test the block "linuxaddrs" of bootimg/rootfs/usr/lib/hcimig/finalize.sh with systems made at
# random: one or two cards with several addresses, gateways and routes, in the six forms of network
# files. What the files say afterwards is read and judged by scripts/newaddr-made.py, which knows the
# rules and not the script; and a second run on the same files has to change nothing.
#   scripts/test-finalize-newaddr-made.sh [COUNT [SEED]]      180 systems, always the same ones
#   KEEP=1 in the container's environment leaves them in /tmp/made
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-newaddr-made.sh --inside "$@"
fi
COUNT=${2:-180} SEED=${3:-1}
python3 -c 'import yaml' 2>/dev/null && command -v jq >/dev/null && command -v netplan >/dev/null || {
  apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends jq netplan.io python3-yaml >/dev/null 2>&1
  python3 -c 'import yaml' && command -v jq >/dev/null && command -v netplan >/dev/null || { echo "FAIL the test container could not install its packages"; exit 1; }
}
set -u; export LC_ALL=C
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
MADE=/tmp/made; mkdir "$MADE" && python3 /src/scripts/newaddr-made.py make "$MADE" "$COUNT" "$SEED" || { echo "FAIL the systems could not be made"; exit 1; }

log()  { echo "[finalize] $*" >> "$T/log"; }
warn() { log "WARN: $*"; WARNINGS=$((WARNINGS+1)); }
fact() { :; }
label_like() { :; }
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
declare -A OPT=([card_addrs]="")
T="" R="" JOB="" WARNINGS=0 GUEST_ADDRS=""
eval "$(sed -n '/^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
for b in nics cardaddrs guestaddrs linuxaddrs; do eval "$(sed -n "/^# BEGIN $b/,/^# END $b/p" "$FIN")"; done
type la_set >/dev/null 2>&1 || { echo "FAIL the block was not found"; exit 1; }
run() { : > "$T/log"; WARNINGS=0; GUEST_ADDRS=""; ga_linux "$R"; la_set; ga_result >> "$T/log"; }
says() { grep -o 'RESULT new-addrs=.*' "$T/log"; }

part() { # K OF: every OF-th of them, from the K-th on
  local d said
  T=$(mktemp -d /tmp/part.XXXXXX)
  for d in "$MADE"/*/; do
    d=${d%/}; [ $((10#${d##*/} % $2)) = "$1" ] || continue
    JOB=$d/job.json; R=$d/root; OPT=([card_addrs]="$(cat "$d/card_addrs")")
    run; cp "$T/log" "$d/log"; cp -a "$R" "$d/after"; said=$(says)
    run
    if ! diff -r "$d/after" "$R" > "$T/diff"; then { echo "changes the files:"; cat "$T/diff"; } > "$d/twice"
    elif [ "$(says)" != "$said" ]; then echo "says $(says) and not $said" > "$d/twice"
    else echo same > "$d/twice"; fi
  done
}
n=$(nproc); [ "$n" -le 6 ] || n=6
for k in $(seq 0 $((n-1))); do part "$k" "$n" & done; wait
python3 /src/scripts/newaddr-made.py check "$MADE" | tee /tmp/said
[ -n "${KEEP:-}" ] || rm -rf "$MADE"
if [ "$(grep -c '^ok' /tmp/said)" = 6 ] && ! grep -q '^FAIL' /tmp/said; then echo PASS; else echo "FAILED (systems made from the number $SEED)"; exit 1; fi
