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
eval "$(sed -n '/^edit_inplace() {/,/^}/p; /^env_inplace() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p' "$FIN")"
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

# A disk with several paths is called mapper/mpatha, and the agent on the source
# names its partitions the way the system there does (dev_aliases): the map from
# old names to new partitions, with the script's own lines.
jq() {
  case "$2" in
    .machine.disks\[0].name) echo mapper/mpatha ;;
    .machine.disks\[1].name) echo mapper/3600b0 ;;
    .targets\[0].device) echo /dev/vda ;;
    .targets\[1].device) echo /dev/vdb ;;
    *boot_image*) echo 1 ;;
    *dev_aliases*) printf '/dev/mapper/mpathap2\tmpatha2\n/dev/mapper/3600b0-part3\t3600b0p3\n/dev/mapper/other1\tother1\n' ;;
  esac
}
eval "$(sed -n '/^part_of() {/,/^}/p' "$FIN")"
fstype_of() { :; }
JOB=; NDISK=2; unset DEVMAP
sed -n '/^declare -A DEVMAP$/,/^done$/p; /^while IFS=.*read -r alias kname; do$/,/^done </p' "$FIN" | sed 's/\[ -b "\$tp" \]/[ "$n" -le 3 ]/' > "$T/map.sh"
. "$T/map.sh"
[ "${DEVMAP[/dev/mapper/mpathap2]:-}" = /dev/vda2 ] && [ "${DEVMAP[/dev/mapper/3600b0-part3]:-}" = /dev/vdb3 ] && [ -z "${DEVMAP[/dev/mapper/other1]:-}" ] && ok "the partitions of a disk with several paths are followed to the new disks" || fail "several paths: $(for k in "${!DEVMAP[@]}"; do echo "$k=${DEVMAP[$k]}"; done | sort | tr '\n' ' ')"
printf '/dev/mapper/mpathap2 / xfs defaults 0 0\n/dev/mapper/vg-data /data xfs defaults 0 0\n' > "$R/etc/fstab"; : > "$OUT"
fix_device_names fstab "$R/etc/fstab"
grep -q '^UUID=1111-aaaa / xfs' "$R/etc/fstab" && grep -q '^/dev/mapper/vg-data /data' "$R/etc/fstab" && ok "fstab gets UUID= for them, and a volume keeps its name" || fail "fstab: $(cat "$R/etc/fstab")"
unset -f jq fstype_of

# --- Which disk a plain name meant, when the machine was read from outside ----
command -v jq >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1; apt-get install -y -qq --no-install-recommends jq >/dev/null 2>&1; }
command -v jq >/dev/null 2>&1 || { fail "the test container could not install jq"; exit 1; }
eval "$(sed -n '/^part_of() {/,/^}/p; /^FSTAB_FILES() {/,/}$/p; /^resolve_spec() {/,/^}/p' "$FIN")"
for i in 0 1 2; do d=vd$(echo abc | cut -c$((i+1))); for n in "" 1 2 3; do [ -b "/dev/$d$n" ] || mknod "/dev/$d$n" b 253 $((i*16 + ${n:-0})); done; done
TDISKS="/dev/vda /dev/vdb /dev/vdc"; JOB=$T/job.json
# What the partitions here hold: device, type, UUID, folder of the last mount.
have() { sed "s/^ *//" > "$T/have"; }
fstype_of() { awk -v d="$1" '$1==d && $2!="-" {print $2}' "$T/have"; }
blkid() { case "$*" in "-U "*) awk -v u="$2" '$3==u {print $1}' "$T/have" ;; *PART_ENTRY_UUID*) awk -v d="${!#}" '$1==d {print "part-" $1}' "$T/have" | sed 's#/dev/##' ;; *) awk -v d="${!#}" '$1==d && $3!="-" {print $3}' "$T/have" ;; esac; }
dumpe2fs() { echo "Last mounted on:          $(awk -v d="$2" '$1==d {print ($4=="" ? "<not available>" : $4)}' "$T/have")"; }
outside() { # READER ("image" or a platform) ROOT NAMES...: the lines of fstab come from standard input
  local by=$1 root=$2; shift 2; : > "$OUT"; cat > "$R/etc/fstab"
  printf '{"machine":{"platform":"%s","boot_image":%s,"disks":[%s]},"targets":[{"device":"/dev/vda"},{"device":"/dev/vdb"},{"device":"/dev/vdc"}]}' \
    "$([ "$by" = image ] && echo linux || echo "$by")" "$([ "$by" = image ] && echo true || echo false)" "$(for n in "$@"; do printf '{"name":"%s"},' "$n"; done | sed 's/,$//')" > "$JOB"
  NDISK=$#; unset DEVMAP; declare -gA DEVMAP; eval "$(grep '^SDISKS=' "$FIN")"
  eval "$(awk '/^declare -A DEVMAP/{g=1;next} g{print} g&&/^done$/{exit}' "$FIN")"
  eval "$(sed -n '/^# BEGIN guessnames/,/^# END guessnames/p' "$FIN" | sed 's/^declare -A/unset NAMEDISK; declare -gA/')"
  guess_names "$(FSTAB_FILES)" "$root"; fix_device_names fstab "$(FSTAB_FILES)"; echo "$NAMES_OPEN" > "$T/open"
}
is() { # DESCRIPTION EXPECTED: folder=UUID or name, one after the other
  local got; got=$(awk '{printf "%s=%s ", $2, $1}' "$R/etc/fstab" | sed 's/UUID=//g; s/ $//')
  [ "$got" = "$2" ] && ok "$1" || { fail "$1: $got"; sed 's/^/       /' "$OUT"; }
}
have <<'EOF'
  /dev/vda1 ext3 u-boot
  /dev/vda2 ext3 u-root
  /dev/vda3 swap u-swap
  /dev/vdb1 ext3 u-data
EOF
FS4='/dev/cciss/c0d0p2 / ext3 defaults 1 1\n/dev/cciss/c0d0p1 /boot ext3 defaults 1 2\n/dev/cciss/c0d1p1 /data ext3 defaults 1 2\n/dev/cciss/c0d0p3 swap swap defaults 0 0\n'
printf "$FS4" | outside linux /dev/vda2 cciss/c0d0 cciss/c0d1
is "read by an agent: its names are the system's own" "/=u-root /boot=u-boot /data=u-data swap=u-swap"
printf "$FS4" | outside image /dev/vda2 sda sdb
is "an old HP server, read by the image as sda and sdb" "/=u-root /boot=u-boot /data=u-data swap=u-swap"
# Pasted from blkid, as mount and systemd take it.
got="$(resolve_spec 'UUID="u-boot"') $(resolve_spec "UUID='u-boot'")"
[ "$got" = "/dev/vda1 /dev/vda1" ] && ok "a file system named by a UUID in quotes is found" || fail "a UUID in quotes: $got"
grep -q WARN "$OUT" && fail "a warning, though all of it is certain: $(cat "$OUT")" || ok "and nothing is asked of a person"
have <<'EOF'
  /dev/vda1 ext3 u-data
  /dev/vdb1 ext3 u-boot
  /dev/vdb2 ext3 u-root
  /dev/vdb3 swap u-swap
EOF
printf '/dev/sda2 / ext3 defaults 1 1\n/dev/sda1 /boot ext3 defaults 1 2\n/dev/sdb1 /data ext3 defaults 1 2\n/dev/sda3 swap swap defaults 0 0\n' | outside image /dev/vdb2 sda sdb
is "the image counts the two disks the other way round: every line gets its own disk" "/=u-root /boot=u-boot /data=u-data swap=u-swap"
have <<'EOF'
  /dev/vda1 xfs u-boot
  /dev/vda2 LVM2_member u-pv
  /dev/vdb1 xfs u-data
EOF
printf 'UUID=u-boot /boot xfs defaults 0 0\n/dev/sdb1 /data xfs defaults 0 0\n' | outside vmware /dev/mapper/vg-root "Hard disk 1" "Hard disk 2"
is "VMware, one line by hand: the disk no other line means" "/boot=u-boot /data=u-data"
grep -q WARN "$OUT" && fail "a warning, though only one disk fits: $(cat "$OUT")" || ok "without a warning"
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 ext4 u-one /srv
  /dev/vdc1 ext4 u-two /data
EOF
printf 'UUID=u-root / ext4 defaults 0 1\n/dev/sdb1 /data ext4 defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 2" "Hard disk 3"
is "two disks fit: the one last mounted at that folder" "/=u-root /data=u-two"
have <<'EOF'
  /dev/vda1 xfs u-root
  /dev/vdb1 xfs u-one
  /dev/vdc1 xfs u-two
EOF
printf 'UUID=u-root / xfs defaults 0 1\n/dev/sdc1 /data xfs defaults 0 2\n/dev/sdb1 /srv xfs defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 2" "Hard disk 3"
is "nothing tells them apart: the order of the disks" "/=u-root /data=u-two /srv=u-one"
grep -q 'WARN several disks fit /dev/sdc of this system: it was taken for the disk /dev/vdc by the order of the disks.*: /dev/sdc1 /data' "$OUT" && ok "and that is said, with the folder to look at" || fail "$(cat "$OUT")"
# The line for / shows that the order does not hold: no guess for the rest.
have <<'EOF'
  /dev/vda1 xfs u-one
  /dev/vdb1 xfs u-two
  /dev/vdc1 xfs u-three
  /dev/vdc2 xfs u-root
EOF
printf '/dev/sda2 / xfs defaults 0 1\n/dev/sdb1 /data xfs defaults 0 2\n/dev/sdc1 /srv xfs defaults,nofail 0 2\n' | outside image /dev/vdc2 sda sdb sdc
is "the order is known to be wrong: the lines stay as they are" "/=u-root /data=/dev/sdb1 /srv=/dev/sdc1"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && grep -q 'WARN fstab names /dev/sdb1 for /data.*(disks that fit: /dev/vda /dev/vdb)' "$OUT" && ok "the line the start waits for is named with the disks that fit; one with nofail is not" || fail "open: $(cat "$T/open"); $(cat "$OUT")"
# The folder of a disk that was left out of the copy: with its UUID in the line
# the next cutover would go on, and the new VM would stop for want of that disk.
printf 'UUID=u-root / xfs defaults 0 1\n/dev/sdb1 /data ext4 defaults 0 2\n' | outside vmware /dev/vdc2 "Hard disk 1" "Hard disk 2" "Hard disk 3"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && grep -q 'WARN fstab names /dev/sdb1 for /data.*(disks that fit: none).*left out of the copy.*nofail' "$OUT" && ok "no disk fits: the way out for a disk that was left out is named" || fail "open: $(cat "$T/open"); $(cat "$OUT")"
# A swap area on a disk that is not here (left out of the copy, or taken out of
# the machine long ago): systemd and SysV init start without it. Upstart's
# mountall asks at the console.
swapless() { printf 'UUID=u-root / xfs defaults 0 1\n/dev/sdb1 swap swap defaults 0 0\n' | outside vmware /dev/vdc2 "Hard disk 1" "Hard disk 2" "Hard disk 3"; }
swapless
is "a swap area on a disk that is not here: its line stays" "/=u-root swap=/dev/sdb1"
[ -z "$(cat "$T/open")" ] && [ "$(grep -c WARN "$OUT")" = 1 ] && grep -q 'WARN fstab names /dev/sdb1 as a swap area' "$OUT" && ok "the start does not wait for it, and a person is told what to write" || fail "open: $(cat "$T/open"); $(cat "$OUT")"
mkdir -p "$R/sbin"; : > "$R/sbin/mountall"; swapless; rm "$R/sbin/mountall"
[ "$(cat "$T/open")" = "/dev/sdb1 (swap)" ] && ok "with mountall it does" || fail "mountall, open: $(cat "$T/open"); $(cat "$OUT")"
mkdir -p "$R/etc/blkid"; echo '<device DEVNO="0x0811" TIME="1" UUID="u-two" TYPE="xfs">/dev/sdb1</device>' > "$R/etc/blkid/blkid.tab"
printf '/dev/sda2 / xfs defaults 0 1\n/dev/sdb1 /data xfs defaults 0 2\n' | outside image /dev/vdc2 sda sdb sdc
is "the system's own table of names decides" "/=u-root /data=u-two"; rm -rf "$R/etc/blkid"
have <<'EOF'
  /dev/vda1 xfs u-root
  /dev/vdb xfs u-whole
EOF
printf '/dev/sda1 / xfs defaults 0 1\n/dev/sdb /data xfs defaults 0 2\n/dev/hdc /media/cdrom auto ro 0 0\n' | outside image /dev/vda1 sda sdb
is "a file system on a whole disk; a CD drive is not asked about" "/=u-root /data=u-whole /media/cdrom=/dev/hdc"
printf '/dev/sda1 / xfs defaults 0 1\n/dev/sdb /data xfs defaults 0 2\n' | outside linux /dev/vda1 sda sdb
is "the same where an agent read it" "/=u-root /data=u-whole"

# What is left in fstab of a partition that is gone, or a swap area that is none
# any more, says nothing against the disk the system itself is on: / and /boot
# are found all the same.
FS3='/dev/sda2 / ext3 defaults 1 1\n/dev/sda1 /boot ext3 defaults 1 2\n/dev/sda3 swap swap defaults 0 0\n'
system() { printf '  /dev/vda1 ext3 u-boot\n  /dev/vda2 ext3 u-root\n  /dev/vda3 %s\n' "$1" | have; }
quiet() { [ -z "$(cat "$T/open")" ] && ! grep -q WARN "$OUT" && ok "and nothing is asked of a person" || fail "open: $(cat "$T/open"); $(cat "$OUT")"; }
for by in image vmware; do
  system "- -"; printf "$FS3" | outside $by /dev/vda2 sda
  is "$by: the swap area has lost its mark: / and /boot are found" "/=u-root /boot=u-boot swap=/dev/sda3"; quiet
  system "swsuspend u-swap"; printf "$FS3" | outside $by /dev/vda2 sda
  is "$by: the swap area holds a system that was sent to sleep" "/=u-root /boot=u-boot swap=u-swap"; quiet
  system "swap u-swap"; printf "$FS3/dev/sda7 /old ext3 noauto 0 0\n" | outside $by /dev/vda2 sda
  is "$by: a line for a partition that is gone keeps no other from its own" "/=u-root /boot=u-boot swap=u-swap /old=/dev/sda7"; quiet
done
# With / on LVM the line for /boot decides, where all others that count fit too.
have <<'EOF'
  /dev/vda1 ext3 u-boot
  /dev/vda2 LVM2_member u-pv
  /dev/vdb1 xfs u-data
EOF
BOOTLVM='/dev/VolGroup00/LogVol00 / ext3 defaults 1 1\n/dev/sda1 /boot ext3 defaults 1 2\n'
printf "$BOOTLVM/dev/sda7 /old ext3 noauto 0 0\n/dev/sda3 swap swap defaults 0 0\n" | outside vmware /dev/mapper/VolGroup00-LogVol00 "Hard disk 1"
is "/ on LVM: /boot is found beside lines for partitions that are gone" "/=/dev/VolGroup00/LogVol00 /boot=u-boot /old=/dev/sda7 swap=/dev/sda3"; quiet
printf "$BOOTLVM/dev/sda7 /old ext3 defaults 1 2\n" | outside vmware /dev/mapper/VolGroup00-LogVol00 "Hard disk 1"
is "and beside one the start waits for" "/=/dev/VolGroup00/LogVol00 /boot=u-boot /old=/dev/sda7"
[ "$(cat "$T/open")" = "/dev/sda7 (/old)" ] && ok "a person is asked about that line alone" || fail "gone, open: $(cat "$T/open")"
# A folder of data is not given to a disk its other lines do not fit: its own can
# have been left out of the copy.
printf "UUID=u-boot /boot ext3 defaults 1 2\n/dev/sdb1 /data xfs defaults 1 2\n/dev/sdb2 swap swap defaults 0 0\n" | outside vmware /dev/mapper/VolGroup00-LogVol00 "Hard disk 1" "Hard disk 2"
is "a folder of data is not guessed that way" "/boot=u-boot /data=/dev/sdb1 swap=/dev/sdb2"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && ok "and a person is asked" || fail "open: $(cat "$T/open")"
# Two names for the one disk that is here: the other was left out of the copy.
# Which it is must be known: its folder would get the data of the other.
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 xfs u-srv
EOF
printf 'UUID=u-root / ext4 defaults 0 1\n/dev/sdb1 /data xfs defaults 0 2\n/dev/sdc1 /srv xfs defaults,nofail 0 2\n' | outside image /dev/vda1 sda sdc
is "a disk was left out of the copy: no folder gets the data of another" "/=u-root /data=/dev/sdb1 /srv=/dev/sdc1"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && grep -q 'WARN fstab names /dev/sdb1 for /data.*(disks that fit: /dev/vdb)' "$OUT" && ok "and a person is asked" || fail "left out, open: $(cat "$T/open"); $(cat "$OUT")"
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 ext4 u-srv /srv
EOF
printf 'UUID=u-root / ext4 defaults 0 1\n/dev/sdb1 /data ext4 defaults 0 2\n/dev/sdc1 /srv ext4 defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 3"
is "the same, and the file system knows its folder" "/=u-root /data=/dev/sdb1 /srv=u-srv"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && ok "the folder without its disk is asked about" || fail "left out, ext4, open: $(cat "$T/open"); $(cat "$OUT")"
# The boot image had names of its own for the disks it read, and what it left out
# makes a gap in them: they say more than the order of the disks that are here.
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 xfs u-srv
  /dev/vdc1 xfs u-logs
EOF
ROOT4='UUID=u-root / ext4 defaults 0 1\n'
printf "$ROOT4/dev/sdc1 /srv xfs defaults 0 2\n" | outside image /dev/vda1 sda sdc sdd
is "a disk was left out of the copy: the image's name for the next one counts, not its place" "/=u-root /srv=u-srv"
grep -q 'WARN several disks fit /dev/sdc of this system: it was taken for the disk /dev/vdb by the name the hcimig image had for it.*: /dev/sdc1 /srv' "$OUT" && ok "and that is said, with the folder to look at" || fail "$(cat "$OUT")"
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 xfs u-data
EOF
printf "$ROOT4/dev/sdb1 /data xfs defaults 0 2\n/dev/sdc1 /mnt/usb xfs noauto 0 0\n" | outside image /dev/vda1 sda sdb
is "two names for one disk, and the image had one of them" "/=u-root /data=u-data /mnt/usb=/dev/sdc1"; quiet
printf "$ROOT4/dev/sdc1 /backup xfs defaults,nofail 0 0\n" | outside image /dev/vda1 sda sdb
is "the image had no disk of that name: the folder does not get another disk's data" "/=u-root /backup=/dev/sdc1"
printf "$ROOT4/dev/sdb1 /mnt/usb xfs noauto 0 0\n/dev/sdc1 /data xfs defaults 0 2\n" | outside image /dev/vda1 sda sdb
is "the system counted a USB stick between its disks: nothing is guessed" "/=u-root /mnt/usb=/dev/sdb1 /data=/dev/sdc1"
[ "$(cat "$T/open")" = "/dev/sdc1 (/data)" ] && grep -q 'disks that fit: /dev/vdb)' "$OUT" && ok "a person is asked, and told which disk fits" || fail "stick between, open: $(cat "$T/open"); $(cat "$OUT")"
printf "$ROOT4/dev/sdb1 /data xfs defaults 0 2\n" | outside image /dev/vda1 sdb sdc
is "the image's own USB stick was sda: its names say nothing" "/=u-root /data=u-data"; quiet
have <<'EOF'
  /dev/vda1 ext3 u-boot
  /dev/vda2 LVM2_member u-pv
EOF
printf "$BOOTLVM" | outside image /dev/mapper/VolGroup00-LogVol00 sdb
is "nor do they keep /boot closed" "/=/dev/VolGroup00/LogVol00 /boot=u-boot"; quiet
# Three names for two disks: the one that fits only the first, and the one that
# fits only the second, prove nothing either.
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vdb1 xfs u-srv
  /dev/vdb2 xfs u-logs
  /dev/vdc1 xfs u-opt
  /dev/vdc3 ext4 u-tmp
EOF
printf 'UUID=u-root / ext4 defaults 0 1\n/dev/sdb2 /data xfs defaults 0 2\n/dev/sdc1 /srv xfs defaults 0 2\n/dev/sdd3 /opt ext4 defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 3" "Hard disk 4"
is "three names for two disks: nothing is taken for certain" "/=u-root /data=/dev/sdb2 /srv=/dev/sdc1 /opt=/dev/sdd3"
# As many disks as names: one that only fits the first leaves the second to the other.
printf 'UUID=u-root / ext4 defaults 0 1\n/dev/sdc2 /logs xfs defaults 0 2\n/dev/sdb1 /opt xfs defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 2" "Hard disk 3"
is "two names for two disks: one can only be the first, so the other is the second" "/=u-root /logs=u-logs /opt=u-opt"
[ -z "$(cat "$T/open")" ] && ! grep -q WARN "$OUT" && ok "and nothing is asked" || fail "two for two: $(cat "$OUT")"
# A name of a disk that is gone, and that fits nothing here, says nothing about
# the order of the others.
have <<'EOF'
  /dev/vda1 ext3 u-boot
  /dev/vda2 LVM2_member u-pv
  /dev/vdb1 ext3 u-data
EOF
TDISKS="/dev/vda /dev/vdb"
printf "$BOOTLVM/dev/sdb1 /data ext3 defaults 1 2\n/dev/sdc1 /mnt/usb vfat noauto,user 0 0\n" | outside image /dev/mapper/VolGroup00-LogVol00 sda sdb
is "a USB stick's line does not keep two disks from their order" "/=/dev/VolGroup00/LogVol00 /boot=u-boot /data=u-data /mnt/usb=/dev/sdc1"
[ -z "$(cat "$T/open")" ] && ok "and nothing is asked" || fail "stick, open: $(cat "$T/open")"
printf "$BOOTLVM/dev/sdb1 /data ext3 defaults 1 2\n/dev/sdc1 /srv ext3 defaults 1 2\n" | outside vmware /dev/mapper/VolGroup00-LogVol00 "Hard disk 1" "Hard disk 2"
is "one of three disks is not here, and it can be either of two: only /boot is certain" "/=/dev/VolGroup00/LogVol00 /boot=u-boot /data=/dev/sdb1 /srv=/dev/sdc1"
[ "$(cat "$T/open")" = "/dev/sdb1 (/data), /dev/sdc1 (/srv)" ] && ok "a person is asked about the two" || fail "one of two, open: $(cat "$T/open"); $(cat "$OUT")"
# The copy puts the disk that the machine starts from first; on the source it was
# the second.
have <<'EOF'
  /dev/vda1 xfs u-boot
  /dev/vda2 LVM2_member u-pv
  /dev/vdb1 xfs u-data
EOF
for by in image vmware; do
  if [ $by = image ]; then set -- sdb sda; else set -- "Hard disk 2" "Hard disk 1"; fi
  printf '/dev/mapper/vg-root / xfs defaults 0 0\n/dev/sdb1 /boot xfs defaults 0 0\n/dev/sda1 /data xfs defaults 0 0\n' | outside $by /dev/mapper/vg-root "$@"
  is "$by: the disk it starts from was the second" "/=/dev/mapper/vg-root /boot=u-boot /data=u-data"
done; set --
# An IDE disk and a SCSI disk are both the first of their kind.
printf '/dev/VolGroup00/LogVol00 / ext3 defaults 1 1\n/dev/hda1 /boot ext3 defaults 1 2\n/dev/sda1 /data ext3 defaults 1 2\n' | outside vmware /dev/mapper/VolGroup00-LogVol00 "Hard disk 1" "Hard disk 2"
is "hda and sda do not both become the first disk" "/=/dev/VolGroup00/LogVol00 /boot=/dev/hda1 /data=/dev/sda1"
[ "$(cat "$T/open")" = "/dev/hda1 (/boot), /dev/sda1 (/data)" ] && ok "a person is asked about both" || fail "hda and sda, open: $(cat "$T/open"); $(cat "$OUT")"
# A disk that is not here (a USB disk of old): start scripts go on without one that
# is not checked first, systemd stops in its repair shell.
usb() { TDISKS=/dev/vda; system "swap u-swap"; printf "$FS3/dev/sdb1 /mnt/usb ext3 defaults 0 $1\n" | outside vmware /dev/vda2 "Hard disk 1"; }
mkdir -p "$R/sbin"; : > "$R/sbin/init"; usb 0
is "SysV init, a disk that is not here: the other lines are changed" "/=u-root /boot=u-boot swap=u-swap /mnt/usb=/dev/sdb1"; quiet
usb 2; [ "$(cat "$T/open")" = "/dev/sdb1 (/mnt/usb)" ] && ok "one it checks first: it would stop there, a person is asked" || fail "checked, open: $(cat "$T/open")"
ln -sf ../lib/systemd/systemd "$R/sbin/init"; usb 0; [ "$(cat "$T/open")" = "/dev/sdb1 (/mnt/usb)" ] && ok "with systemd a person is asked" || fail "systemd, open: $(cat "$T/open")"
# Several disks fit: SysV init would go on without the folder, and what runs there
# would write into an empty one.
TDISKS="/dev/vda /dev/vdb /dev/vdc"; rm "$R/sbin/init"; : > "$R/sbin/init"; have <<'EOF'
  /dev/vda1 xfs u-one
  /dev/vdb1 xfs u-two
  /dev/vdc1 xfs u-three
  /dev/vdc2 xfs u-root
EOF
printf '/dev/sda2 / xfs defaults 0 0\n/dev/sdb1 /data xfs defaults 0 0\n' | outside image /dev/vdc2 sda sdb sdc
[ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && ok "SysV init, several disks fit: a person is asked" || fail "several, open: $(cat "$T/open"); $(cat "$OUT")"
# The folder is most likely here: only its neighbour is gone, or its file system is
# one that blkid cannot name.
mayhave() { TDISKS="/dev/vda /dev/vdb"; printf '  /dev/vda1 ext3 u-boot\n  /dev/vdb1 %s\n' "$1" | have; printf 'UUID=u-boot /boot ext3 defaults 1 2\n/dev/sdb1 /data ext4 defaults 0 0\n/dev/sdb2 swap swap defaults 0 0\n' | outside vmware /dev/mapper/vg-root "Hard disk 1" "Hard disk 2"; }
for what in "ext4 u-data" "- -"; do
  mayhave "$what"; [ "$(cat "$T/open")" = "/dev/sdb1 (/data)" ] && ok "SysV init, the disk can be here ($what): a person is asked" || fail "can be here ($what), open: $(cat "$T/open"); $(cat "$OUT")"
done
mayhave "LVM2_member u-pv"; [ -z "$(cat "$T/open")" ] && ok "and not when that partition is something else for certain" || fail "LVM, open: $(cat "$T/open")"
TDISKS="/dev/vda /dev/vdb /dev/vdc"; rm "$R/sbin/init"
have <<'EOF'
  /dev/vda1 ext4 u-root
  /dev/vda2 ntfs u-win
  /dev/vda3 vfat u-dos
EOF
printf '/dev/sda1 / ext4 defaults 0 1\n/dev/sda2 /win ntfs-3g defaults 0 0\n/dev/sda3 /dos msdos defaults 0 0\n' | outside vmware /dev/vda1 "Hard disk 1"
is "a driver's name for the file system is not another file system" "/=u-root /win=u-win /dos=u-dos"
# fstab by UUID, the kernel line by name: the same partitions once more.
system "swap u-swap"; outside image /dev/vda2 sda <<'EOF'
UUID=u-root / ext3 defaults 1 1
UUID=u-boot /boot ext3 defaults 1 2
UUID=u-swap swap swap defaults 0 0
EOF
printf 'kernel /vmlinuz ro root=/dev/sda2 resume=/dev/sda3 quiet\n' > "$R/boot/grub/grub.conf"
guess_names "$R/boot/grub/grub.conf" /dev/vda2; fix_device_names grub "$R/boot/grub/grub.conf"
[ "$(cat "$R/boot/grub/grub.conf")" = "kernel /vmlinuz ro root=UUID=u-root resume=UUID=u-swap quiet" ] && ok "fstab by UUID, the kernel line by name: root= and resume= are changed" || fail "kernel line: $(cat "$R/boot/grub/grub.conf"); $(cat "$OUT")"
# Release 8 of Red Hat's family has the kernel's options in GRUB's environment
# block: text, and "#" up to 1024 bytes.
block() { { printf '# GRUB Environment Block\nsaved_entry=0123-4.18\n%skernelopts=root=/dev/sda2 ro resume=/dev/sda3 quiet \nboot_success=0\n' "$1"; head -c 1024 /dev/zero | tr '\0' '#'; } | head -c 1024 > "$E"; }
mkdir -p "$R/boot/grub2"; E=$R/boot/grub2/grubenv; block ""; : > "$OUT"
guess_names "$E" /dev/vda2; fix_device_names grub "$E"
[ "$(sed '$d' "$E")" = "$(printf '# GRUB Environment Block\nsaved_entry=0123-4.18\nkernelopts=root=UUID=u-root ro resume=UUID=u-swap quiet \nboot_success=0')" ] && [ "$(stat -c %s "$E")" = 1024 ] && [ -z "$(sed -n '$p' "$E" | tr -d '#')" ] && ! grep -q WARN "$OUT" && ok "the options in GRUB's environment block are changed, and it keeps its size" || fail "grubenv: $(cat "$E"); $(cat "$OUT")"
block "note=$(head -c 902 /dev/zero | tr '\0' x)
"; cp "$E" "$T/full"; : > "$OUT"; guess_names "$E" /dev/vda2; fix_device_names grub "$E"
[ "$(tail -c 2 "$T/full" | tr -d '\n')" = '#' ] && [ "$(stat -c %s "$E")" = 1024 ] && grep -q 'resume=/dev/sda3\|root=/dev/sda2' "$E" && grep -q 'WARN /boot/grub2/grubenv is full: .*(root=UUID=...) at the boot menu' "$OUT" && ok "one without room for the longer name is left as it is, and it is said" || fail "a full grubenv: $(tail -c 120 "$E"); $(cat "$OUT")"
rm "$E"
# Two disks have a partition 3, and only resume= names one: by the order, and there is no folder to look at.
have <<'EOF'
  /dev/vda1 ext3 u-boot
  /dev/vda2 LVM2_member u-pv
  /dev/vda3 swap u-swap
  /dev/vdb3 ext3 u-data
EOF
outside image /dev/mapper/vg-root sda sdb <<'EOF'
UUID=u-boot /boot ext3 defaults 1 2
UUID=u-swap swap swap defaults 0 0
EOF
printf 'kernel /vmlinuz ro root=/dev/mapper/vg-root resume=/dev/sda3\n' > "$R/boot/grub/grub.conf"
guess_names "$R/boot/grub/grub.conf" /dev/mapper/vg-root; fix_device_names grub "$R/boot/grub/grub.conf"
grep -q 'resume=UUID=u-swap$' "$R/boot/grub/grub.conf" && ! grep -q WARN "$OUT" && ok "resume= alone goes by the order of the disks, without a warning" || fail "resume alone: $(cat "$R/boot/grub/grub.conf"); $(cat "$OUT")"
rm "$R/boot/grub/grub.conf"

# A swap area with a new key at every start (an installer's "encrypted swap") has
# no mark: it says nothing of the disk, and keeps no other line from its own.
by_part() { mkdir -p "$R/usr/lib/udev/rules.d"; echo 'ENV{ID_PART_ENTRY_UUID}=="?*", SYMLINK+="disk/by-partuuid/$env{ID_PART_ENTRY_UUID}"' > "$R/usr/lib/udev/rules.d/60-persistent-storage.rules"; }
second() { awk '{print $2}' "$R/etc/crypttab" | tr '\n' ' '; }
have <<'EOF'
  /dev/vda1 ext4 u-boot
  /dev/vda2 ext4 u-root
  /dev/vda3 - -
  /dev/vdb1 - -
EOF
KEYS='cryptswap1 /dev/sda3 /dev/urandom swap,cipher=aes-cbc-essiv:sha256\ncryptswap2 /dev/sdb1 /dev/urandom swap\n'; FS3='/dev/sda2 / ext4 defaults 0 1\n/dev/sda1 /boot ext4 defaults 0 2\n/dev/mapper/cryptswap1 none swap sw 0 0\n'
by_part; printf "$KEYS" > "$R/etc/crypttab"; printf "$FS3" | outside vmware /dev/vda2 "Hard disk 1" "Hard disk 2"
is "a swap area with a new key at every start: the lines for / and /boot find their disk" "/=u-root /boot=u-boot none=/dev/mapper/cryptswap1"
[ "$(second)" = "/dev/disk/by-partuuid/part-vda3 /dev/sdb1 " ] && ok "crypttab: it follows them, by its partition's own identity; one on another disk is not guessed, it would be written over" || fail "crypttab: $(cat "$R/etc/crypttab"); $(cat "$OUT")"
[ -z "$(cat "$T/open")" ] && [ "$(grep -c WARN "$OUT")" = 1 ] && grep -q 'WARN crypttab names /dev/sdb1 for cryptswap2' "$OUT" && ok "the start does not wait for that one, and a person is told what to write" || fail "open: $(cat "$T/open"); $(cat "$OUT")"
printf "$KEYS" > "$R/etc/crypttab"; printf "$FS3" | outside linux /dev/vda2 sda sdb
[ "$(second)" = "/dev/disk/by-partuuid/part-vda3 /dev/disk/by-partuuid/part-vdb1 " ] && ! grep -q WARN "$OUT" && ok "read by an agent: both are known" || fail "agent: $(cat "$R/etc/crypttab"); $(cat "$OUT")"
rm -r "$R/usr"; printf "$KEYS" > "$R/etc/crypttab"; printf "$FS3" | outside linux /dev/vda2 sda sdb
[ "$(second)" = "/dev/sda3 /dev/sdb1 " ] && ok "a system whose udev does not make such names keeps its own" || fail "old udev: $(cat "$R/etc/crypttab")"
# It is written over, so its disk must be certain, and the partition empty or a swap area.
by_part; have <<'EOF'
  /dev/vda1 xfs u-root
  /dev/vda2 xfs u-old
  /dev/vdb1 xfs u-one
  /dev/vdb2 - -
  /dev/vdc1 xfs u-two
  /dev/vdc2 - -
EOF
printf 'cs1 /dev/sda2 /dev/urandom swap\ncs2 /dev/sdb2 /dev/urandom swap\n' > "$R/etc/crypttab"
printf '/dev/sda1 / xfs defaults 0 1\n/dev/sdb1 /srv xfs defaults 0 2\n/dev/sdc1 /data xfs defaults 0 2\n' | outside vmware /dev/vda1 "Hard disk 1" "Hard disk 2" "Hard disk 3"
is "two disks taken by their order" "/=u-root /srv=u-one /data=u-two"
[ "$(second)" = "/dev/sda2 /dev/sdb2 " ] && [ "$(grep -c 'WARN crypttab names' "$OUT")" = 2 ] && ok "no such line goes to a partition with a file system, nor to a disk that is only likely" || fail "crypttab: $(cat "$R/etc/crypttab"); $(cat "$OUT")"
rm -rf "$R/etc/crypttab" "$R/usr"

[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
