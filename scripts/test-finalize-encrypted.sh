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

# A BitLocker volume of Windows 7 and later with its metadata: one copy 64 KiB
# in, a description entry and two key protectors, the second of type $2
# ('\\000\\000' is the clear key of a suspended volume, '\\000\\010' a
# recovery password). The same layout as the manager's test (inventory).
fve() {
  vol "$1"; put "$1" 0 '\353\130\220-FVE-FS-'
  put "$1" 160 '\073\326\147\111\051\056\330\112\203\231\366\243\071\343\320\001'
  put "$1" 176 '\000\000\001\000\000\000\000\000'
  put "$1" 65536 '\055FVE-FS-'; put "$1" 65546 '\002\000'
  put "$1" 65600 '\230\000\000\000\001\000\000\000\060\000\000\000'
  put "$1" 65648 '\020\000\007\000\002\000'
  put "$1" 65664 '\054\000\002\000\010\000\001\000'; put "$1" 65698 '\000\001'
  put "$1" 65708 '\054\000\002\000\010\000\001\000'; put "$1" 65742 "$2"
}
fve "$T/locked" '\000\010'
fve "$T/susp" '\000\000'
fve "$T/vista" '\000\000'; put "$T/vista" 160 '\000\000\000\000'
fve "$T/torn" '\000\000'; put "$T/torn" 65536 '\055XXX-XX-'
[ "$(encrypted_of "$T/locked")" = BitLocker ] && ok "a BitLocker volume with a TPM and a recovery password is locked" || fail "locked volume: '$(encrypted_of "$T/locked")'"
[ "$(encrypted_of "$T/susp")" = BitLocker-suspended ] && ok "a BitLocker volume with the clear key is suspended" || fail "suspended volume: '$(encrypted_of "$T/susp")'"
[ "$(encrypted_of "$T/vista")" = BitLocker ] && ok "a header without the Windows 7 identifier is not judged" || fail "vista header: '$(encrypted_of "$T/vista")'"
[ "$(encrypted_of "$T/torn")" = BitLocker ] && ok "metadata that does not read as such is taken for locked" || fail "torn metadata: '$(encrypted_of "$T/torn")'"

# The system volume itself is encrypted: said with what to do.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; ENC_BL_SUSPENDED=""; WINDOWS_DONE=0; LINUX_DONE=0
note_encrypted /dev/vda3 BitLocker; report_encrypted
[ "$WARNINGS" = 1 ] && grep -q '/dev/vda3 is a BitLocker volume: .*Nothing in it was adapted.*recovery key: that is expected, have the key at hand.*suspend BitLocker on the source before the final copy and resume it on the new VM.*through the agent inside Windows' "$OUT" && ! grep -qi 'manage-bde\|turn BitLocker off\|decrypt' "$OUT" && ok "an encrypted Windows system volume: nothing adapted, the recovery key expected, the options, no decrypting first" || { fail "system volume message"; cat "$OUT"; }

# The system volume is suspended: no key asked, resume on the new VM.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; ENC_BL_SUSPENDED=""; WINDOWS_DONE=0; LINUX_DONE=0
note_encrypted /dev/vda3 BitLocker-suspended; report_encrypted
[ "$WARNINGS" = 1 ] && grep -q '/dev/vda3 is a BitLocker volume: .*Nothing in it was adapted.*BitLocker is suspended on it: Windows starts without asking for the key; run Resume-BitLocker on the new VM afterwards' "$OUT" && ! grep -q 'recovery key' "$OUT" && ok "a suspended Windows system volume: starts without a key, resume afterwards" || { fail "suspended system volume message"; cat "$OUT"; }

# Only a data volume is encrypted next to a Windows that was adapted.
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=""; WINDOWS_DONE=1
note_encrypted /dev/vdb2 BitLocker; report_encrypted
grep -q '/dev/vdb2 is a BitLocker volume (not the Windows system volume)' "$OUT" && ! grep -q 'stays on IDE' "$OUT" && ok "an encrypted data volume next to an adapted Windows is only named" || { fail "data volume message"; cat "$OUT"; }

# LUKS with its key in the old machine's TPM: the new VM asks for a key nobody
# typed before. The header names what opens the volume, from byte 4096 on.
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || fail "the test container could not install jq (network, or no space left)"
luks2() { vol "$1"; put "$1" 0 'LUKS\272\276\000\002\000\000\000\000\000\000\100\000'; printf '{"keyslots":{},"tokens":{%s}}' "$2" | dd of="$1" bs=4096 seek=1 conv=notrunc status=none; }
clevis() { printf '"0":{"type":"clevis","jwe":{"protected":"%s"}}' "$(printf '{"alg":"dir","clevis":{"pin":"%s","x":"??>"},"enc":"A256GCM"}' "$1" | base64 -w0 | tr '+/' '-_' | tr -d =)"; }
luks2 "$T/l.sd" '"0":{"type":"systemd-recovery"},"1":{"type":"systemd-tpm2"}'; luks2 "$T/l.ub" '"0":{"type":"ubuntu-fde"}'; luks2 "$T/l.cl" "$(clevis tpm2)"
luks2 "$T/l.tang" "$(clevis tang)"; luks2 "$T/l.pw" ""
r=; for f in sd ub cl tang pw; do luks_tpm "$T/l.$f" && r="$r $f"; done; luks_tpm "$T/luks" && r="$r nosize"
[ "$r" = " sd ub cl" ] && ok "a key in the TPM is seen (systemd, Ubuntu, clevis); a passphrase or a Tang server is none" || fail "keys in the TPM:$r"
: > "$OUT"; WARNINGS=0; ENC_BITLOCKER=""; ENC_LUKS=" $T/l.sd"; WINDOWS_DONE=0; LINUX_DONE=0; report_encrypted
grep -q "asks on its console for the volume's recovery key" "$OUT" && ! grep -q 'as before' "$OUT" && [ "$WARNINGS" = 1 ] && ok "root under it: the recovery key is asked for" || { fail "LUKS with a TPM, root"; cat "$OUT"; }
: > "$OUT"; LINUX_DONE=1; report_encrypted
grep -q "not the system's root.*asks on its console for the volume's recovery key" "$OUT" && ok "a data volume under it: the same" || { fail "LUKS with a TPM, data"; cat "$OUT"; }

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
