#!/bin/sh
# Test how bootimg/rootfs/usr/lib/hcimig/finalize.sh has the boot sector of a
# Windows of before Vista made ready for the new VM's BIOS (old_boot):
#   scripts/test-finalize-oldboot.sh
# Runs the block between "# BEGIN oldboot" and "# END oldboot" in a container
# with a stand-in for `hcimig bootsector`; what that command does to a disk is
# tested in internal/bootgeo and cmd/hcimig. The repository is mounted
# read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-oldboot.sh --inside
fi
set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/oldboot-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0; OUT=$T/out; CPUINFO=$T/cpu; HCIMIG_BIN=$T/hcimig
ok()   { echo "ok   $*"; }
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
log()  { echo "LOG $*" >> "$OUT"; }
warn() { echo "WARN $*" >> "$OUT"; }
fact() { echo "FACT $*" >> "$OUT"; }
OPTS=" "; opt() { case "$OPTS" in *" $1="*) local v=${OPTS#*" $1="}; echo "${v%% *}" ;; *) echo "$2" ;; esac; }
eval "$(sed -n '/^# BEGIN oldboot/,/^# END oldboot/p' "$FIN")"
type old_boot >/dev/null 2>&1 && ok "the block loads on its own" || { fail "block not found"; exit 1; }
grep -q '^  old_boot "\$dev"$' "$FIN" && ok "it is run for every disk" || fail "nothing runs it"

# run LINE STATUS: what the command prints and how it ends.
run() {
  printf '#!/bin/sh\necho "$@" >> %s\necho "%s"\nexit %s\n' "$T/calls" "$1" "$2" > "$HCIMIG_BIN"; chmod +x "$HCIMIG_BIN"
  : > "$OUT"; : > "$T/calls"; old_boot /dev/sdx
}
echo "flags : fpu hypervisor sse2" > "$CPUINFO"
run "set 63 sectors per track and 255 heads (boot sector 32 said 32 and 255)" 0
[ "$(cat "$T/calls")" = "bootsector /dev/sdx" ] && ok "the command gets the disk" || fail "called with: $(cat "$T/calls")"
grep -q "^FACT partitions boot_sector /dev/sdx: set 63 .*said 32 and 255" "$OUT" && grep -q "^LOG /dev/sdx: .*it has the new VM's now: 63 sectors" "$OUT" && ok "written: the old numbers are in the record" || fail "written: $(cat "$OUT")"
run "fits: boot sector 63 says 63 sectors per track and 255 heads" 0
grep -q "^FACT .*fits" "$OUT" && ! grep -q "LOG\|WARN" "$OUT" && ok "nothing to change: only a fact" || fail "fits: $(cat "$OUT")"
run none 0; [ ! -s "$OUT" ] && ok "no old Windows: nothing said" || fail "none: $(cat "$OUT")"
run "sector 63 cannot be read" 1
grep -q '^WARN /dev/sdx: .*(sector 63 cannot be read).*"NTLDR is missing"' "$OUT" && ok "a failure says what may happen" || fail "failure: $(cat "$OUT")"
for OPTS in " adapt=0 " " fix_windows=0 "; do
  run set 0; [ ! -s "$T/calls" ] && ok "not run with$OPTS" || fail "run with$OPTS"
done
OPTS=" "; echo "flags : fpu sse2" > "$CPUINFO"
run set 0; [ ! -s "$T/calls" ] && ok "not run on a physical machine" || fail "run on a physical machine"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
