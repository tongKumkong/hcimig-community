#!/bin/sh
# Test how bootimg/rootfs/usr/lib/hcimig/finalize.sh recognizes volumes that
# are encrypted on the disk (BitLocker, LUKS) and what it says about them:
#   scripts/test-finalize-encrypted.sh
# The block between "# BEGIN encrypted" and "# END encrypted" runs in a
# container against small files standing in for volumes. Nothing outside the
# container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-encrypted.sh --inside
fi

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/enc-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
OUT=$T/out; WARNINGS=0
warn() { echo "WARN: $*" >> "$OUT"; WARNINGS=$((WARNINGS+1)); }
fstype_of() { blkid -p -o value -s TYPE "$1" 2>/dev/null; }
eval "$(sed -n '/^# BEGIN encrypted/,/^# END encrypted/p' "$FIN")"
type encrypted_of >/dev/null 2>&1 && type report_encrypted >/dev/null 2>&1 && ok "the block loads on its own" || { fail "block not found"; exit 1; }

vol() { dd if=/dev/zero of="$1" bs=1M count=4 status=none; }
put() { printf "$3" | dd of="$1" bs=1 seek="$2" conv=notrunc status=none; }

vol "$T/bde";   put "$T/bde" 0 '\353\130\220-FVE-FS-'          # a BitLocker volume's first sector
vol "$T/luks";  put "$T/luks" 0 'LUKS\272\276\000\002'         # a LUKS2 header
vol "$T/ntfs";  put "$T/ntfs" 0 '\353\122\220NTFS    '         # plain NTFS
vol "$T/empty"
[ "$(encrypted_of "$T/bde")" = BitLocker ] && ok "a BitLocker volume is recognized by its first sector" || fail "BitLocker not recognized: '$(encrypted_of "$T/bde")'"
[ "$(encrypted_of "$T/luks")" = LUKS ] && ok "a LUKS volume is recognized" || fail "LUKS not recognized: '$(encrypted_of "$T/luks")'"
[ -z "$(encrypted_of "$T/ntfs")" ] && ok "plain NTFS is not taken for encrypted" || fail "NTFS taken for $(encrypted_of "$T/ntfs")"
[ -z "$(encrypted_of "$T/empty")" ] && ok "an empty volume is not taken for encrypted" || fail "empty taken for $(encrypted_of "$T/empty")"
[ -z "$(encrypted_of "$T/missing")" ] && ok "a device that cannot be read is not taken for encrypted" || fail "missing device"

# The system volume itself is encrypted: said with what to do.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; WINDOWS_DONE=0; LINUX_DONE=0
note_encrypted /dev/vda3 BitLocker; report_encrypted
[ "$WARNINGS" = 1 ] && grep -q '/dev/vda3 is a BitLocker volume: .*Nothing in it was adapted.*recovery key.*manage-bde -off' "$OUT" && ok "an encrypted Windows system volume: nothing adapted, recovery key, what to do" || { fail "system volume message"; cat "$OUT"; }

# Only a data volume is encrypted next to a Windows that was adapted.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; WINDOWS_DONE=1
note_encrypted /dev/vdb2 BitLocker; report_encrypted
grep -q '/dev/vdb2 is a BitLocker volume (not the Windows system volume)' "$OUT" && ! grep -q 'stays on IDE' "$OUT" && ok "an encrypted data volume next to an adapted Windows is only named" || { fail "data volume message"; cat "$OUT"; }

# LUKS: root inside it, and a data volume next to an adapted system.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; WINDOWS_DONE=0; LINUX_DONE=0
note_encrypted /dev/vda3 LUKS; report_encrypted
grep -q '/dev/vda3 is a LUKS-encrypted volume: .*Nothing inside it was adapted' "$OUT" && ok "LUKS with the root inside: nothing adapted, said" || { fail "LUKS root message"; cat "$OUT"; }
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; LINUX_DONE=1
note_encrypted /dev/vdb1 LUKS; report_encrypted
grep -q 'not the system.s root' "$OUT" && ok "a LUKS data volume next to an adapted system is only named" || { fail "LUKS data message"; cat "$OUT"; }

# Nothing encrypted: nothing said.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""
report_encrypted
[ "$WARNINGS" = 0 ] && [ ! -s "$OUT" ] && ok "no encrypted volume: no message" || fail "message without an encrypted volume"

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
