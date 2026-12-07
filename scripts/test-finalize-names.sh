#!/bin/sh
# Test how bootimg/rootfs/usr/lib/hcimig/finalize.sh replaces device names
# of the old hardware in a system's files (fix_device_names):
#   scripts/test-finalize-names.sh
# Runs the function in a container against made-up files. Nothing outside
# the container is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-names.sh --inside
fi

set +e -u
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/names-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
OUT=$T/out; R=$T/root; mkdir -p "$R/etc" "$R/boot/grub"
log()  { echo "LOG $*" >> "$OUT"; }
fact() { echo "FACT $*" >> "$OUT"; }
warn() { echo "WARN $*" >> "$OUT"; }
blkid() { echo 1111-aaaa; }
boot_knows_uuid() { return 0; }
eval "$(sed -n '/^edit_inplace() {/,/^}/p' "$FIN")"
eval "$(sed -n '/^fix_device_names() {/,/^}/p' "$FIN")"
type fix_device_names >/dev/null 2>&1 && type edit_inplace >/dev/null 2>&1 && ok "the function loads on its own" || { fail "function not found"; exit 1; }
declare -A DEVMAP

# An installer's note in a comment, the live entry already by UUID (Ubuntu).
cat > "$R/etc/fstab" <<'EOF'
# / was on /dev/vda2 during curtin installation
/dev/disk/by-uuid/9f0c / ext4 defaults 0 1
  # /dev/vda2 again, indented
EOF
cp "$R/etc/fstab" "$T/fstab.before"
DEVMAP=([/dev/vda2]=/dev/vda2); : > "$OUT"
fix_device_names fstab "$R/etc/fstab"
cmp -s "$R/etc/fstab" "$T/fstab.before" && ok "a name that only a comment line holds: the file is left as it is" || fail "the comment was rewritten: $(cat "$R/etc/fstab")"
[ ! -s "$OUT" ] && [ "$NAMES_CHANGED" = 0 ] && ok "and no change is recorded" || fail "recorded: $(cat "$OUT") n=$NAMES_CHANGED"

# A live entry and a comment with the same name: the entry changes, the comment stays.
cat > "$R/etc/fstab" <<'EOF'
# /boot was on /dev/sda1 during installation
/dev/sda1 /boot ext4 defaults 0 2
/dev/sda10 /data ext4 defaults 0 2
EOF
DEVMAP=([/dev/sda1]=/dev/vda1); : > "$OUT"
fix_device_names fstab "$R/etc/fstab"
grep -q '^UUID=1111-aaaa /boot ext4' "$R/etc/fstab" && ok "a live entry gets UUID=" || fail "entry not rewritten: $(cat "$R/etc/fstab")"
grep -q '^# /boot was on /dev/sda1 during installation$' "$R/etc/fstab" && ok "the comment above it keeps its words" || fail "comment changed: $(cat "$R/etc/fstab")"
grep -q '^/dev/sda10 /data' "$R/etc/fstab" && ok "a longer name that starts the same is not touched" || fail "sda10 changed"
grep -q 'FACT fstab change /etc/fstab: /dev/sda1 /boot ext4 defaults 0 2| -> UUID=1111-aaaa /boot ext4 defaults 0 2|' "$OUT" && [ "$NAMES_CHANGED" = 1 ] && ok "the record shows the entry before and after, without the comment" || fail "record: $(cat "$OUT")"

# crypttab: the same rule.
printf '# old: /dev/sda3\ncr_data /dev/sda3 none luks\n' > "$R/etc/crypttab"
DEVMAP=([/dev/sda3]=/dev/vda3); : > "$OUT"
fix_device_names fstab "$R/etc/crypttab"
grep -q '^# old: /dev/sda3$' "$R/etc/crypttab" && grep -q '^cr_data UUID=1111-aaaa none luks$' "$R/etc/crypttab" && ok "crypttab: the entry changes, the comment stays" || fail "crypttab: $(cat "$R/etc/crypttab")"

# The boot loader's files: Debian's menu.lst keeps settings in comment lines.
printf '# kopt=root=/dev/sda1 ro\nkernel /vmlinuz root=/dev/sda1 ro\n' > "$R/boot/grub/menu.lst"
DEVMAP=([/dev/sda1]=/dev/vda1); : > "$OUT"
fix_device_names grub "$R/boot/grub/menu.lst"
grep -q '^# kopt=root=UUID=1111-aaaa ro$' "$R/boot/grub/menu.lst" && grep -q '^kernel /vmlinuz root=UUID=1111-aaaa ro$' "$R/boot/grub/menu.lst" && ok "menu.lst: the setting in the comment line is changed too" || fail "menu.lst: $(cat "$R/boot/grub/menu.lst")"

[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
