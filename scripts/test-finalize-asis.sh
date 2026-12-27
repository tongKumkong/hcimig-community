#!/bin/sh
# Test the "left as it is" path of bootimg/rootfs/usr/lib/hcimig/finalize.sh
# (adapt=0, the block between "# BEGIN asis" and "# END asis"):
#   scripts/test-finalize-asis.sh
# Runs in a container against made-up job files. Nothing outside the
# container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash -c 'command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq jq >/dev/null 2>&1; }; bash /src/scripts/test-finalize-asis.sh --inside'
fi

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/asis-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }

sed -n '/^# BEGIN asis/,/^# END asis/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the asis block was not found in finalize.sh"; exit 1; }
cat > "$T/pre.sh" <<'EOF'
set -u
WARNINGS=0; CUR=detect
log()  { echo "[finalize] $*"; }
warn() { echo "[finalize] WARN: $*"; WARNINGS=$((WARNINGS+1)); }
mark() { echo "mark $*"; }
fact() { echo "fact $*"; }
opt()  { local v; v=$(jq -r --arg k "$1" '.options[$k] // empty' "$JOB"); echo "${v:-$2}"; }
EOF
# run JOB-JSON [commands after the block]: the block as the script runs it.
run() {
  echo "$1" > "$T/job.json"
  JOB="$T/job.json" bash -c ". '$T/pre.sh'; . '$T/block.sh'; echo REACHED-THE-WALK; ${2:-:}" > "$T/out" 2>&1
  echo "rc=$?" >> "$T/out"
}
has() { grep -qF -- "$1" "$T/out"; }

# The usual migration: the block does nothing and the script goes on.
run '{"options":{},"machine":{"disks":[{"name":"vda"}]}}' 'as_is_skip linux && echo SKIP-LINUX; as_is_whole && echo WHOLE'
has REACHED-THE-WALK && ! has 'RESULT adapted=as-is' && ! has SKIP-LINUX && ! has WHOLE && ok "without adapt=0 the adaptation runs as before" || fail "default changed: $(cat "$T/out")"
[ "$(grep -c . "$T/out")" = 2 ] && ok "and the block prints nothing" || fail "output without adapt=0: $(cat "$T/out")"

# Left as it is, no agent to remove: nothing is opened, the script ends.
run '{"options":{"adapt":"0","agent_cleanup":"0"},"machine":{"disks":[{"name":"sda"}]}}'
! has REACHED-THE-WALK && has 'rc=0' && ok "adapt=0 without an agent to remove ends before any file system is opened" || fail "went on: $(cat "$T/out")"
has '[finalize] RESULT adapted=as-is' && ok "the result line the manager reads is there" || fail "no result line: $(cat "$T/out")"
has 'mark detect skip' && has 'mark uefi skip' && has 'mark agent-cleanup skip' && has 'mark partitions ok' && ok "every step of the record is closed" || fail "steps: $(cat "$T/out")"
has '[finalize] RESULT warnings=0' && has 'finished: the copied system was left as it is' && ! has WARN && ok "no warning, and the last line says what was done" || fail "end: $(cat "$T/out")"
! has 'RESULT adapted=none' && ! has 'RESULT virtio=yes' && ok "it is neither \"no system found\" nor \"can start from VirtIO\"" || fail "wrong result lines: $(cat "$T/out")"

# Left as it is, with an agent of a Linux source to remove: the walk runs,
# the Linux system is opened for that only, a Windows system is not.
run '{"options":{"adapt":"0","agent_cleanup":"1","agent_os":"linux"},"machine":{"disks":[{"name":"sda"}]}}' 'as_is_skip linux && echo SKIP-LINUX; as_is_skip windows && echo SKIP-WINDOWS; AGENT_CLEANUP_DONE=1; as_is_skip linux && echo SKIP-LINUX-AFTER; as_is_finish'
has REACHED-THE-WALK && ok "with an agent to remove the walk runs" || fail "ended early: $(cat "$T/out")"
! grep -qx 'SKIP-LINUX' "$T/out" && ok "the system the agent ran on is opened" || fail "linux skipped: $(cat "$T/out")"
grep -qx 'SKIP-WINDOWS' "$T/out" && ok "a system of the other kind is not opened" || fail "windows not skipped"
grep -qx 'SKIP-LINUX-AFTER' "$T/out" && ok "once the agent is removed, a further system of that kind is not opened" || fail "second linux opened"
[ "$(grep -c 'RESULT adapted=as-is' "$T/out")" = 1 ] && ok "the end of the walk gives the same result line" || fail "result line after the walk: $(cat "$T/out")"

# RAID sets turned into plain disks and the system left as it is: said loudly.
run '{"options":{"adapt":"0"},"machine":{"disks":[{"name":"vda"},{"name":"md1","plain":{"kind":"md","dev":"/dev/md1"}}]}}'
has 'WARN: this migration turned 1 software RAID set(s) into plain disks, and the system is left as it is' && has 'RESULT warnings=1' && ok "plain disks with an unchanged system are a warning" || fail "no warning for plain disks: $(cat "$T/out")"

# The script itself: the switch is documented and every place that changes
# the guest is behind it.
grep -q '^#   adapt=0 ' "$FIN" && ok "the option is in the script's list" || fail "adapt=0 not documented in the header"
n=$(grep -c 'as_is_skip \(linux\|windows\)' "$FIN"); [ "$n" -ge 3 ] && ok "all three places of the walk ask first ($n)" || fail "walk places that ask: $n"
awk '/^fix_esp\(\)/{f=1} END{exit !f}' "$FIN" && grep -q 'mark uefi skip "left as it is (adapt=0)"' "$FIN" && ok "the boot entry step is behind it" || fail "uefi step"
# In the two functions that change a system, nothing is written before the switch is asked.
awk '/^fix_linux_root\(\)/{f=1} f&&/ADAPT/{print "asked"; exit} f&&/(linux_ramdisks|fix_device_names|fix_nics|tools_firstboot_linux|plain_md_conf)/{print "changed-first"; exit}' "$FIN" | grep -qx asked && ok "Linux: asked before anything is changed" || fail "Linux: a change comes before the switch"
awk '/^fix_windows\(\)/{f=1} f&&/ADAPT/{print "asked"; exit} f&&/(hcimig-bak|hive_settle|hive_merge|hive_put|soft_write|win_put|win_virtio|tools_firstboot_windows)/{print "changed-first"; exit}' "$FIN" | grep -qx asked && ok "Windows: asked before anything is changed" || fail "Windows: a change comes before the switch"

[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
