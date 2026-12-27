#!/bin/sh
# Test the disks that the new VM gets new and empty, with the real programs of the
# boot image's own release, in a container:
#   scripts/test-finalize-newdisks.sh
# First hcimig's own part (internal/receiver/newdisk.go): disks as older systems made
# them, up to 8 TB (files without content), described and made again. Then the block
# between "# BEGIN newdisks" and "# END newdisks" of finalize.sh with a made-up job.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  work=$(mktemp -d "$HOME/.cache/hcimig-newdisks.XXXXXX")
  trap 'rm -rf "$work"' EXIT
  docker run --rm -m 2500m --cpus 2 -v "$root":/src:ro -v hcimig-gocache:/root/.cache -v "$work":/out -w /src \
    -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false "${HCIMIG_GO_IMAGE:-golang:alpine}" sh -c 'go build -o /out/hcimig ./cmd/hcimig && go test -c -o /out/newdisk.test ./internal/receiver'
  docker run --rm --privileged -v "$root":/src:ro -v "$work":/t:ro -e HCIMIG_BIN=/t/hcimig "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-newdisks.sh --inside
  exit
fi
set +e -u
need="jq sfdisk mkfs.ext4 mkfs.xfs mkntfs ntfslabel losetup setfattr partprobe"
miss() { for c in $need; do command -v "$c" >/dev/null 2>&1 || echo "$c"; done; }
[ -z "$(miss)" ] || { apt-get update -qq >/dev/null 2>&1 && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends jq fdisk e2fsprogs xfsprogs ntfs-3g mount util-linux attr parted >/dev/null 2>&1; }
[ -z "$(miss)" ] || { echo "FAIL not available in the test container: $(miss)"; exit 1; }
i=0; while [ $i -lt 64 ]; do [ -b /dev/loop$i ] || mknod -m 600 /dev/loop$i b 7 $i; i=$((i+1)); done
# A test that was stopped in the middle can have left a free one read-only.
for d in /sys/block/loop*; do
  [ "$(cat "$d/ro")" = 0 ] || [ -e "$d/loop/backing_file" ] || blockdev --setrw "/dev/${d##*/}"
done
FAILS=0
HCIMIG_LIVE=1 /t/newdisk.test -test.v -test.run '^TestNewDisk(IsLikeTheOldOne|WithoutTheOldRights)$' 2>&1 | grep -vE '^=== ' ; [ "${PIPESTATUS[0]}" = 0 ] || FAILS=$((FAILS+1))

# The block of finalize.sh: a VMware VM with a first disk, one that is a file system as a
# whole, one with a table, and one whose disk on the new VM is too small.
export LC_ALL=C PATH=/usr/sbin:/usr/bin:/sbin:/bin
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/newdisks.XXXXXX); R=$T/root; JOB=$T/job.json; LOOPS=""
trap 'umount "$T/mnt" 2>/dev/null; for l in $LOOPS; do losetup -d "$l"; rm -f "$l"p*; done; rm -rf "$T"' EXIT
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
is()   { if [ "$2" = "$3" ]; then ok "$1"; else fail "$1: \"$2\", not \"$3\""; fi; }
log()  { echo "$*" >> "$T/log"; }
warn() { echo "WARN: $*" >> "$T/log"; }
fact() { echo "fact $*" >> "$T/log"; }
mark() { echo "mark $*" >> "$T/log"; }
has()  { if grep -qF -- "$1" "$T/log"; then ok "said: $1"; else fail "not said: $1"; sed 's/^/     /' "$T/log"; fi; }
not()  { if grep -qF -- "$1" "$T/log"; then fail "said: $1"; else ok "not said: $1"; fi; }
guest_run() { echo "system_u:object_r:var_t:s0"; } # matchpathcon
declare -A DEVMAP=()
eval "$(sed -n '/^plain_name() /p; /^resolve_spec() {/,/^}/p; /^sel_label() /p; /^SEL_LABEL_RE=/p' "$FIN")"
sed -n '/^# BEGIN newdisks/,/^# END newdisks/p' "$FIN" > "$T/block.sh"
[ -s "$T/block.sh" ] || { echo "FAIL the newdisks block was not found in finalize.sh"; exit 1; }
. "$T/block.sh"
loop() { D=$(losetup -f --show -P "$1") && LOOPS="$LOOPS $D"; } # FILE: sets D
nodes() { # DEVICE: its partitions, which nobody makes in a container
  local p; partprobe "$1" 2>/dev/null
  for p in /sys/block/"${1#/dev/}"/"${1#/dev/}"p*; do
    [ -e "$p/dev" ] && [ ! -b "/dev/${p##*/}" ] && mknod "/dev/${p##*/}" b "$(cut -d: -f1 "$p/dev")" "$(cut -d: -f2 "$p/dev")"
  done
}
mkdir -p "$T/mnt" "$R/etc/selinux"
# Of this run alone: a container sees the loop devices of the whole machine, and an id
# leads to the first disk that has it.
U1=$(cat /proc/sys/kernel/random/uuid); U2=$(cat /proc/sys/kernel/random/uuid)
truncate -s 512M "$T/old1" "$T/new1" "$T/old2" "$T/new2"; truncate -s 100M "$T/new3" "$T/old4" "$T/new4" "$T/new5"
mkfs.ext4 -q -L rec -U $U1 "$T/old1"
mount -o loop "$T/old1" "$T/mnt" && { chown 1500:1600 "$T/mnt"; chmod 2770 "$T/mnt"; echo x > "$T/mnt/file"; umount "$T/mnt"; }
printf 'label: gpt\nstart=2048\n' | sfdisk -q "$T/old2"
loop "$T/old2"; nodes "$D"; mkfs.xfs -q -L arch -m uuid=$U2 -i nrext64=0,exchange=0 -n parent=0 "${D}p1"; losetup -d "$D"; rm -f "$D"p*; LOOPS=""
mkntfs -Q -F -q -L cams "$T/old4" >/dev/null 2>&1
for n in 1 2 4; do
  HCIMIG_DESCRIBE=$T/old$n /t/newdisk.test -test.run '^TestDescribeForTheScript$' >"$T/out" 2>&1 || { cat "$T/out"; fail "old$n was not described"; }
done
# What the new VM's disks have on them before: another file system, and a table.
mkfs.xfs -q -f "$T/new1"; printf 'label: dos\nstart=4096\n' | sfdisk -q "$T/new2"
for n in 1 2 3 4 5; do loop "$T/new$n"; eval "D$n=$D"; done
: > "$T/log"; echo '{"machine":{"platform":"vmware","disks":[{"name":"Hard disk 1"}]},"targets":[{"disk":0,"device":"/dev/none","size":1}]}' > "$JOB"
new_disks; new_needed "$R"; new_folders "$R"
is "a job without such disks: nothing is done or said" "$(cat "$T/log")" ""
jq -n --slurpfile a "$T/old1.json" --slurpfile b "$T/old2.json" --slurpfile c "$T/old4.json" --arg d1 "$D1" --arg d2 "$D2" --arg d3 "$D3" --arg d4 "$D4" --arg d5 "$D5" '
  {machine: {platform: "vmware", disks: [{name: "Hard disk 1"}, {name: "Hard disk 2", index: 1, new: $a[0]}, {name: "Hard disk 3", index: 2, new: $b[0]}, {name: "Hard disk 4", index: 3, new: ($b[0] | .fs[0].id = "6f1f7b0e-52a1-4b68-9a0e-0d5a3c1f0a03")},
     {name: "Hard disk 5", index: 4, new: $c[0]}, {name: "Hard disk 6", index: 5, new: ($c[0] | del(.fs[0].rights))}]},
   targets: [{disk: 0, device: "/dev/none", size: 1}, {disk: 1, device: $d1, size: 536870912}, {disk: 2, device: $d2, size: 536870912}, {disk: 3, device: $d3, size: 104857600}, {disk: 4, device: $d4, size: 104857600}, {disk: 5, device: $d5, size: 104857600}]}' > "$JOB"
for try in first second; do   # the new VM can be started twice
  : > "$T/log"; NEW_DISKS=" "; new_disks; nodes "$D2"
  is "$try start: the file system on the whole disk" "$(blkid -p -o value -s TYPE -s UUID -s LABEL "$D1" | sort | paste -sd' ')" "$(printf '%s\n' ext4 rec $U1 | sort | paste -sd' ')"
  is "$try start: the one in a partition" "$(blkid -p -o value -s TYPE -s UUID -s LABEL "${D2}p1" | sort | paste -sd' ')" "$(printf '%s\n' xfs arch $U2 | sort | paste -sd' ')"
  mount "$D1" "$T/mnt" && { is "$try start: nothing is in it" "$(ls "$T/mnt")" "lost+found"; is "$try start: its first folder" "$(stat -c '%u:%g %a' "$T/mnt")" "1500:1600 2770"; echo y > "$T/mnt/left"; umount "$T/mnt"; }
done
has "Hard disk 2 ($D1) is new and empty, as chosen: made again with ext4 \"rec\" $U1"
has "WARN: Hard disk 4 was to be new and empty, and its file system could not be made: this disk is smaller"
has "mark newdisks fail 1 of them could not be made"
# The rights of the first folder of an NTFS: brought over, or said (here by an older reader).
has "Hard disk 5 ($D4) is new and empty, as chosen: made again with ntfs \"cams\" "; not "WARN: Hard disk 5"
has "WARN: Hard disk 6 is new and empty, as chosen, but its first folder does not have the permissions that it had: "
has "hcimig could not do it for the volume \"cams\" (100.0 MiB): the program that read the source was too old to say what they were"
jq '.targets |= map(select(.disk == 5))' "$JOB" > "$T/j"; ( JOB=$T/j; : > "$T/log"; NEW_DISKS=" "; new_disks; is "and that disk counts as made" "$NEW_DISKS" " $D5 " )
has "mark newdisks ok"
# What fstab wants to find there, and the label that SELinux goes by.
printf '%s\n' "UUID=$U1 /srv/rec ext4 defaults 0 2" "/srv/rec/cam\\0401 /cams/1 none bind 0 0" "UUID=$U2 /srv/rec/arch xfs defaults 0 0" "/srv/rec/../../x /mnt none bind 0 0" "#/srv/rec/no /no none bind 0 0" "/var/log /srv/rec/log none rw,bind 0 0" > "$R/etc/fstab"
echo SELINUX=enforcing > "$R/etc/selinux/config"; setfattr -n security.selinux -v system_u:object_r:etc_t:s0 "$R/etc"
: > "$T/log"; new_folders "$R"
mount "$D1" "$T/mnt" && { is "the folders that fstab names" "$(cd "$T/mnt" && find . -mindepth 1 -type d | sort | paste -sd,)" "./arch,./cam 1,./log,./lost+found"; is "the label of the first folder" "$(sel_label "$T/mnt")" "system_u:object_r:var_t:s0"; umount "$T/mnt"; }
has "/srv/rec is new and empty: made in it, because fstab names them: "
is "nothing stays mounted" "$(grep -c "$T/" /proc/mounts)" 0
# What the system needs on such a disk stops the cutover: here a swap file.
: > "$T/log"; new_needed "$R"; is "a system that needs none of them" "$(cat "$T/log")" ""
echo "/srv/rec/arch/swap none swap sw 0 0" >> "$R/etc/fstab"
: > "$T/log"; new_needed "$R"
is "the disk that is needed, and why" "$(sed -n 's/^RESULT needed=//p' "$T/log" | jq -r '.[] | .disk + " " + .why + " " + .on')" "Hard disk 3 paging /srv/rec/arch"
jq '.machine.platform = "linux"' "$JOB" > "$T/j" && cat "$T/j" > "$JOB"
: > "$T/log"; new_needed "$R"; is "an agent in the system knows it better" "$(cat "$T/log")" ""
[ "$FAILS" = 0 ] && echo PASS || { echo "FAILED: $FAILS"; exit 1; }
