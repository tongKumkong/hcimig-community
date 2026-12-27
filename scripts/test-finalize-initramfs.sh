#!/bin/sh
# Test the ramdisk part of bootimg/rootfs/usr/lib/hcimig/finalize.sh in a
# container (the script needs bash 4+):
#   scripts/test-finalize-initramfs.sh
# The block between "# BEGIN initramfs" and "# END initramfs" runs against a
# directory standing in for the mounted root of a migrated Linux system, with
# stand-ins for the guest's own tools (update-initramfs, dracut, lsinitramfs,
# lsinitrd) that record how they were called. Nothing outside the container
# is written; the repository is mounted read-only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  # /small/boot: a /boot of 4 MiB, for the cases where it is too full.
  exec docker run --rm --tmpfs /small/boot:size=4m -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-initramfs.sh --inside
fi

command -v cpio >/dev/null 2>&1 || { apt-get update -qq >/dev/null 2>&1 && apt-get install -y -qq cpio >/dev/null 2>&1 || echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; }
command -v cpio >/dev/null 2>&1 || { echo "FAIL cpio is not available in the test container"; exit 1; }

set +e -u   # as finalize.sh runs: no -e
FIN=/src/bootimg/rootfs/usr/lib/hcimig/finalize.sh
T=$(mktemp -d /tmp/initramfs-test.XXXXXX)
trap 'rm -rf "$T"' EXIT
FAILS=0
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
ok()   { echo "ok   $*"; }
WARNINGS=0; CUR=initramfs
log()  { echo "[finalize] $*" >> "$OUT"; }
warn() { echo "[finalize] WARN: $*" >> "$OUT"; WARNINGS=$((WARNINGS+1)); }
mark() { :; }
fact() { local s=$1 k=$2; shift 2; echo "##hcimig step=$s status=fact key=$k msg=$*" >> "$OUT"; }
label_like() { :; }
eval "$(sed -n '/^edit_inplace() {/,/^}/p; /^free_bytes() {/,/^}/p; /^put_text() {/,/^}/p; /^room_on() {/,/^}/p; /^lvm_filter() {/,/^}/p' "$FIN")"   # room_on: win_room too
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
# The guest's tools are stand-ins in $R/fakebin; they see the root as $FAKE_ROOT.
chroot() { local r=$1; shift; [ "$1" = env ] && case "$2" in TMPDIR=*) shift 2 ;; esac; ( PATH="$r/fakebin:/usr/bin:/bin" FAKE_ROOT="$r" "$@" ); }
eval "$(sed -n '/^# BEGIN kernels/,/^# END kernels/p' "$FIN")"
eval "$(sed -n '/^# BEGIN initramfs/,/^# END initramfs/p' "$FIN")"
eval "$(sed -n '/^check_virtio() {/,/^}/p; /^linux_ramdisks() {/,/^}/p; /^ramdisks_place() {/,/^}/p' "$FIN")"
eval "$(sed -n '/^# BEGIN starts/,/^# END starts/p' "$FIN")"; LVM_LOST=""; NAMES_OPEN=""; FOLDERS_LOST=""
type rebuild_initramfs >/dev/null 2>&1 && type ramdisk_ready >/dev/null 2>&1 && ok "the initramfs block loads on its own" || { fail "block not found"; exit 1; }

ALL="virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod ext4"
listing() { # the file list of a ramdisk that holds these drivers
  local kver=$1 m; shift
  echo "usr/bin/busybox"
  for m in "$@"; do echo "usr/lib/modules/$kver/kernel/drivers/x/$m.ko.zst"; done
}
guest() { # name tool: a fresh guest root with two kernels
  R=$T/root.$1; OUT=$T/out.$1; : > "$OUT"; WARNINGS=0; OPT=()
  mkdir -p "$R/fakebin" "$R/boot" "$R/var/tmp" "$R/etc/initramfs-tools" "$R/etc/dracut.conf.d"
  echo 'MODULES=dep' > "$R/etc/initramfs-tools/initramfs.conf"
  for k in 5.15.0-119-generic 5.15.0-91-generic; do
    mkdir -p "$R/lib/modules/$k/kernel"; : > "$R/lib/modules/$k/modules.dep"; : > "$R/lib/modules/$k/modules.builtin"
    for m in $ALL; do : > "$R/lib/modules/$k/kernel/$m.ko.zst"; done   # the kernel has these drivers as modules
  done
  # A made-up ramdisk is an empty file with its listing beside it; one a
  # stand-in tool made is a real archive, which the script reads itself.
  cat > "$R/fakebin/lsinitramfs" <<'X'
#!/bin/sh
[ -s "$FAKE_ROOT$1" ] && exit 1
cat "$FAKE_ROOT$1.list" 2>/dev/null
X
  cp "$R/fakebin/lsinitramfs" "$R/fakebin/lsinitrd"
  # The tool: writes an archive with every driver the kernel has, the files
  # named in tool-adds, and tool-size KiB that cannot be packed.
  cat > "$R/fakebin/tool" <<'X'
#!/bin/sh
echo "${0##*/} $*" >> "$FAKE_ROOT/calls"
case "$1" in -*) shift ;; esac
: > "$FAKE_ROOT/at-work.$2"; ls "$FAKE_ROOT"/at-work.* | wc -l >> "$FAKE_ROOT/at-once"; sleep "$(cat "$FAKE_ROOT/tool-takes" 2>/dev/null || echo 0)"; rm "$FAKE_ROOT/at-work.$2"
[ -e "$FAKE_ROOT/tool-fails" ] || grep -qsx "$2" "$FAKE_ROOT/tool-fails-for" && { echo cut > "$FAKE_ROOT$1"; echo "E: no space left"; exit 1; }
d=$(mktemp -d) || exit 1; mkdir -p "$d/usr/bin" "$d/usr/lib/modules/$2/kernel"
[ -e "$FAKE_ROOT/tool-forgets" ] || for m in "$FAKE_ROOT/lib/modules/$2/kernel"/*.ko*; do : > "$d/usr/lib/modules/$2/kernel/${m##*/}"; done
for a in $(cat "$FAKE_ROOT/tool-adds" 2>/dev/null); do : > "$d/usr/bin/$a"; done
head -c "$(cat "$FAKE_ROOT/tool-size" 2>/dev/null || echo 1)k" /dev/urandom > "$d/data"
( cd "$d" && find . | cpio -o -H newc 2>/dev/null | gzip -c ) > "$FAKE_ROOT$1"; rm -rf "$d"
X
  if [ "$2" = update-initramfs ]; then
    cp "$R/fakebin/tool" "$R/fakebin/mkinitramfs"; printf '#!/bin/sh\nexit 0\n' > "$R/fakebin/update-initramfs"
    for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/boot/initrd.img-$k"; done
  else
    cp "$R/fakebin/tool" "$R/fakebin/dracut"
    for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/boot/initramfs-$k.img"; done
  fi
  chmod +x "$R"/fakebin/*
  : > "$R/calls"
}
calls() { wc -l < "$R/calls" | tr -d ' '; }
# noted KVER: update-initramfs' own note of the ramdisk it made, as it was before.
noted() {
  N=$R/var/lib/initramfs-tools/$1; mkdir -p "${N%/*}"; echo "0123  /boot/initrd.img-$1" > "$N"
  printf '#!/bin/sh\n[ ! -e "$FAKE_ROOT/no-sum" ] && [ -s "$FAKE_ROOT$1" ] && echo "4567  $1"\n' > "$R/fakebin/sha1sum"; chmod +x "$R/fakebin/sha1sum"
}
# built KVER...: the tool was run for exactly these kernels, none of them
# told to write into /boot.
built() { [ "$(awk '{print $NF}' "$R/calls" | sort)" = "$(printf '%s\n' "$@" | sort)" ] && ! grep -q ' /boot/' "$R/calls"; }
want() { # description, condition already evaluated as $?
  [ "$2" = 0 ] && ok "$1" || { fail "$1"; echo "--- output"; cat "$OUT"; echo "--- calls"; cat "$R/calls"; }
}

# 1. A system whose ramdisks hold drivers for any hardware (Ubuntu, Debian):
#    nothing is rebuilt.
guest generic update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k $ALL > "$R/boot/initrd.img-$k.list"; done
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$INITRD_REBUILT" = 0 ] && [ "$(calls)" = 0 ]; want "ramdisks that carry the drivers are kept, no tool is run" $?
grep -qx virtio_blk "$R/etc/initramfs-tools/modules" && grep -q '^MODULES=most' "$R/etc/initramfs-tools/initramfs.conf"; want "the guest's settings are still prepared for its next kernel update" $?
grep -q 'ramdisk kept' "$OUT"; want "the log says the ramdisks were kept" $?

# 2. One kernel's ramdisk lacks a driver: only that one is rebuilt.
guest one update-initramfs
listing 5.15.0-119-generic $ALL > "$R/boot/initrd.img-5.15.0-119-generic.list"
listing 5.15.0-91-generic virtio_blk virtio_pci ata_piix > "$R/boot/initrd.img-5.15.0-91-generic.list"
noted 5.15.0-91-generic; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && built 5.15.0-91-generic; want "only the ramdisk that lacks a driver is rebuilt" $?
grep -q 'key=lacks msg=/boot/initrd.img-5.15.0-91-generic: sd_mod' "$OUT"; want "the record names the missing driver" $?
[ "$(cat "$N")" = "4567  /boot/initrd.img-5.15.0-91-generic" ]; want "update-initramfs' own note of the ramdisk follows" $?

# 2b. The listing tool of Ubuntu 14.04 prints the file's name and fails at the
#     processor microcode in front of the ramdisk, that of Debian 7 prints the
#     name and ends well.
for rc in 2 0; do
  guest early$rc update-initramfs; printf '#!/bin/sh\necho "$1"\nexit %s\n' $rc > "$R/fakebin/lsinitramfs"
  for k in 5.15.0-119-generic 5.15.0-91-generic; do
    FAKE_ROOT=$R "$R/fakebin/mkinitramfs" -o "/boot/initrd.img-$k" $k; mkdir -p "$T/kernel/x86/microcode"; : > "$T/kernel/x86/microcode/GenuineIntel.bin"
    { ( cd "$T" && find kernel | cpio -o -H newc --quiet ); cat "$R/boot/initrd.img-$k"; } > "$T/early"; cp "$T/early" "$R/boot/initrd.img-$k"
  done
  : > "$R/calls"; rebuild_initramfs
  [ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$WARNINGS" = 0 ] && [ "$(calls)" = 0 ]; want "a listing tool that knows no microcode in front (status $rc): the ramdisk is read without it" $?
  OPT[fix_rebuild_ramdisk]=1; rebuild_initramfs
  [ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$WARNINGS" = 0 ]; want "nor is a new one refused by what that tool says" $?
done

# 3. Drivers built into the kernel count.
guest builtin update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do
  listing $k ext4 > "$R/boot/initrd.img-$k.list"
  for m in virtio_blk virtio_scsi virtio_pci ata_piix sd_mod; do echo "kernel/drivers/x/$m.ko" >> "$R/lib/modules/$k/modules.builtin"; done
done
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ]; want "drivers built into the kernel need no ramdisk rebuild" $?

# 3b. Which drivers a ramdisk needs: of the controller that the new VM's disk is
#     on, and of the one the manager moves it to. RAMDISK_SYS is this machine's /sys.
disk() { # NAME, then its drivers from the disk up to the bus, as DRIVER or DRIVER=MODULE
  local n=$1 p=$T/sys/devices/pci0000:00 d i=9; shift
  for d in "$@"; do i=$((i-1)); set -- "$@" "$i:$d"; shift; done
  for d in $(printf '%s\n' "$@" | sort); do
    d=${d#*:}; p="$p/${d%=*}.0"; mkdir -p "$p" "$T/sys/bus/drivers/${d%=*}"; ln -s "$T/sys/bus/drivers/${d%=*}" "$p/driver"
    [ "$d" = "${d%=*}" ] || { mkdir -p "$T/sys/module/${d#*=}"; ln -s "$T/sys/module/${d#*=}" "$T/sys/bus/drivers/${d%=*}/module"; }
  done
  mkdir -p "$T/sys/class/block/$n"; ln -s "$p" "$T/sys/class/block/$n/device"; TDISKS="${TDISKS:+$TDISKS }/dev/$n"
}
RAMDISK_SYS=$T/sys; TDISKS=""; disk vda virtio_blk virtio-pci=virtio_pci
kvm() { # GUEST: what a KVM host's VM has: a ramdisk made for its own disk
  INITRD_OK=0; VIRTIO_OK=0; INITRD_KEPT=0
  guest "$1" dracut; for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k virtio_blk virtio_pci ext4 > "$R/boot/initramfs-$k.img.list"; done
}
kvm kvm; OPT[disk_after]=virtio; linux_ramdisks; check_virtio; linux_ramdisks ide
[ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ] && ! grep -q lacks "$OUT"; want "a ramdisk with the driver of the new VM's own controller is kept, whatever other machines need" $?
kvm kvmide; OPT[disk_after]=virtio; printf '/dev/sda3 swap swap defaults 0 0\n' > "$R/etc/fstab"; linux_ramdisks; check_virtio; linux_ramdisks ide
[ "$INITRD_OK$VIRTIO_OK" = 10 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$(calls)" = 2 ]; want "a name in fstab keeps its disk on IDE after all: the ramdisks get the drivers for IDE" $?
kvm kvmno; linux_ramdisks; check_virtio; linux_ramdisks ide
[ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$(calls)" = 2 ] && grep -q 'key=lacks msg=.*: ata_piix' "$OUT"; want "a manager that does not say where the disk goes: IDE is asked for as before" $?
kvm kvmfail; OPT[disk_after]=virtio; : > "$R/tool-fails"; listing 5.15.0-119-generic ata_piix sd_mod > "$R/boot/initramfs-5.15.0-119-generic.img.list"; linux_ramdisks; check_virtio; linux_ramdisks ide
[ "$INITRD_OK$VIRTIO_OK" = 00 ] && [ "$(grep -c 'WARN: dracut failed for kernel 5.15.0-119' "$OUT")" = 1 ] && [ "$(grep -c 119-generic "$R/calls")" = 1 ]; want "the ramdisk that could not be made is not tried a second time" $?
TDISKS=""; disk vdb virtio_blk virtio-pci=virtio_pci shpchp=shpchp; echo 0x060400 > "$T/sys/devices/pci0000:00/shpchp.0/class"
kvm kvmbridge; OPT[disk_after]=virtio; for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/lib/modules/$k/kernel/shpchp.ko"; done
linux_ramdisks; check_virtio; linux_ramdisks ide
[ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ] && ! grep -q lacks "$OUT"; want "a disk behind a PCI bridge: the driver for the bridge's hot plugging is not asked for" $?
TDISKS=""; disk nvme0n1 nvme=nvme; disk xvda vbd=xen_blkfront; kvm metal
for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/lib/modules/$k/kernel/nvme.ko.zst"; : > "$R/lib/modules/$k/kernel/xen-blkfront.ko.zst"; listing $k $ALL > "$R/boot/initramfs-$k.img.list"; done
echo usr/lib/modules/5.15.0-91-generic/kernel/nvme.ko >> "$R/boot/initramfs-5.15.0-91-generic.img.list"
rebuild_initramfs
[ "$INITRD_REBUILT" = 2 ] && grep -q 'key=lacks msg=.*119-generic.img: nvme' "$OUT" && grep -q 'key=lacks msg=.*91-generic.img: xen_blkfront' "$OUT" && [ "$(calls)" = 2 ]; want "disks on another controller: its driver is asked for too, by either spelling of its file" $?
RAMDISK_SYS=/sys; TDISKS=""

# 3c. The machine is off for the kernel that it starts by itself. The others wait for
#     the first start of the new system, where something of hcimig's runs then.
N=5.15.0-119-generic; O=5.15.0-91-generic; P=5.15.0-60-generic
waits() { # GUEST [TOOL]: a system with three kernels, no ramdisk has a driver, and one that says how it goes
  guest "$1" "${2:-dracut}"; INITRD_OK=0; VIRTIO_OK=0; LVM_CHANGED=""; cp -a "$R/lib/modules/$O" "$R/lib/modules/$P"
  for k in $N $O $P; do f="$R/boot/initramfs-$k.img"; [ "${2:-dracut}" = dracut ] || f="$R/boot/initrd.img-$k"; : > "$f"; listing $k ext4 > "$f.list"; done
  mkdir -p "$R/etc/systemd/system" "$R/usr/lib/systemd"; : > "$R/usr/lib/systemd/systemd"
  OPT[tools_report_ramdisks]=1; OPT[tools_report_token]=t; OPT[tools_report_url]=u
}
for t in dracut update-initramfs; do
  waits "wait-$t" $t; linux_ramdisks; check_virtio
  built $N && [ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ "$RAMDISK_LATER" = "$P $O" ] && [ "$WARNINGS" = 0 ] && grep -q "($P $O) are looked at after its first start" "$OUT"; want "$t: one build for three kernels, the others wait for the first start" $?
done
mkdir -p "$R/d"; ramdisks_sh() { echo '# end'; }; RAMDISK_NEEDS="virtio_blk virtio_pci "; ramdisks_place "$R/d"
[ "$(cat "$R/d/ramdisks")" = "tool update-initramfs
needs virtio_blk virtio_pci 
later 0 $P /boot/initrd.img-$P
later 0 $O /boot/initrd.img-$O" ]; want "  the new system gets the list: the tool, the drivers, the kernels with their files" $?
LVM_CHANGED=" filter"; ramdisks_place "$R/d"; LVM_CHANGED=""; grep -qx 'anew 1' "$R/d/ramdisks"; want "  and hears when every ramdisk must be made anew" $?
ramdisks_sh() { echo cut; }; ramdisks_place "$R/d"; [ -z "$(ls "$R/d")" ]; want "  a list without the script that reads it is not left there" $?
mkdir -p "$R/var/lib/hcimig-tools"; echo x > "$R/var/lib/hcimig-tools/ramdisks"; ramdisks_now; built $N && [ -n "$RAMDISK_LATER" ]; want "  nothing more is done here where it is placed" $?
rm "$R/var/lib/hcimig-tools/ramdisks"; ramdisks_now; built $N $O $P && [ -z "$RAMDISK_LATER" ]; want "  where it could not be, the others are made here after all" $?
waits wait-bad; echo $N > "$R/tool-fails-for"; linux_ramdisks; check_virtio; ramdisks_left
built $N $O $P && [ "$INITRD_OK$VIRTIO_OK" = 00 ] && [ -z "$RAMDISK_LATER" ] && [ "$INITRD_REBUILT" = 2 ] && [ "$WARNINGS" = 2 ] && ! grep -q RESULT.ramdisks_left "$OUT"; want "the one it starts by itself fails: the others are made before the start, as they are what is left to start it with" $?
for t in "no manager that hears it" "no first start by systemd" "started once with another kernel" "/boot is not written to" "all are wanted anew"; do
  waits wait-no
  case "$t" in "no manager"*) OPT[tools_report_ramdisks]= ;; "no first"*) rm -r "$R/etc/systemd" ;; started*) mkdir "$R/boot/grub2"; echo "next_entry=$O" > "$R/boot/grub2/grubenv" ;;
    /boot*) echo 'UUID=1 /boot xfs defaults,ro 0 0' > "$R/etc/fstab" ;; all*) OPT[fix_rebuild_ramdisk]=1 ;; esac
  linux_ramdisks; check_virtio
  built $N $O $P && [ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ -z "$RAMDISK_LATER" ]; want "none waits: $t" $?
done
waits wait-one; rm "$R/lib/modules/$O/kernel/virtio_blk.ko.zst"; mv "$R/boot/initramfs-$P.img" "$R/boot/other-$P.img"; mv "$R/boot/initramfs-$P.img.list" "$R/boot/other-$P.img.list"
mkdir "$R/boot/grub"; printf 'menuentry x {\n\tlinux /vmlinuz-%s root=/dev/sda1\n\tinitrd /other-%s.img\n}\n' $P $P > "$R/boot/grub/grub.cfg"; : > "$R/boot/vmlinuz-$P"; linux_ramdisks
[ -z "$RAMDISK_LATER" ] && built $N $O $P; want "nor one under another name, or of a kernel without VirtIO: they are judged here as before" $?

# 3d. Side by side, as many as this VM has CPUs; the record is in the order of the kernels.
for n in 1 2 9; do
  waits "side$n"; OPT[tools_report_ramdisks]=; echo 0.5 > "$R/tool-takes"; echo $O > "$R/tool-fails-for"; eval "nproc() { echo $n; }"; linux_ramdisks; check_virtio; ramdisks_left; unset -f nproc
  [ "$(sort -n "$R/at-once" | tail -n 1)" = $((n < 3 ? n : 3)) ] && built $N $O $P && [ "$INITRD_REBUILT" = 2 ] && [ "$INITRD_OK$VIRTIO_OK" = 10 ] && [ "$RAMDISK_BAD" = " $O" ] && [ "$WARNINGS" = 1 ] &&
    [ "$(grep -o "initramfs rebuilt with.*$P\|WARN: dracut failed for kernel $O: E: no space left\|initramfs rebuilt with.*$N" "$OUT" | grep -o '5.15.0-[0-9]*' | tr '\n' ' ')" = "5.15.0-119 5.15.0-60 5.15.0-91 " ] &&
    grep -qx "\[finalize\] RESULT ramdisks_left=dracut tool:$O" "$OUT" && [ -z "$(ls "$R/var/tmp")" ]; want "$n CPU(s): $((n < 3 ? n : 3)) at once, and one that fails is named and holds nobody up" $?
done

waits onide; OPT[tools_report_ramdisks]=; echo $O > "$R/tool-fails-for"; listing $O ata_piix sd_mod ext4 > "$R/boot/initramfs-$O.img.list"; linux_ramdisks; check_virtio; linux_ramdisks ide; ramdisks_left
[ "$INITRD_OK$VIRTIO_OK" = 10 ] && [ "$RAMDISK_BAD" = " $O" ] && ! grep -q RESULT.ramdisks_left "$OUT"; want "the disk stays on IDE, and the kernel without a new ramdisk finds it there: nothing is said of it" $?
INITRD_TOOL="mkinitrd (SUSE)"; rm "$R/boot/initramfs-$O.img.list"; ramdisks_left; grep -qx "\[finalize\] RESULT ramdisks_left=mkinitrd(SUSE) tool:$O" "$OUT"; want "  the tool's name is one word there" $?

# 4. A ramdisk that cannot be listed is rebuilt, and so is everything when asked.
guest unreadable update-initramfs
listing 5.15.0-119-generic $ALL > "$R/boot/initrd.img-5.15.0-119-generic.list"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && built 5.15.0-91-generic; want "a ramdisk that cannot be listed is rebuilt" $?
guest forced update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k $ALL > "$R/boot/initrd.img-$k.list"; done
OPT[fix_rebuild_ramdisk]=1; noted 5.15.0-91-generic; : > "$R/no-sum"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$(calls)" = 2 ]; want "the fix_rebuild_ramdisk option rebuilds every ramdisk" $?
[ "$(cat "$N")" = "0123  /boot/initrd.img-5.15.0-91-generic" ]; want "a note that cannot be made anew is not left empty" $?

# 4b. LVM's settings were changed for the new disks (the step before this
#     one). What counts is what a ramdisk itself holds of the old ones.
LVM_LIST=devices/system.devices; LVM_HOW=names
guest lvmlist update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do { listing $k $ALL; echo etc/lvm; echo etc/lvm/lvm.conf; echo etc/lvm/devices; echo etc/lvm/lvmlocal.conf; } > "$R/boot/initrd.img-$k.list"; done
LVM_CHANGED=list; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ] && ! grep -q lacks "$OUT"; want "LVM's list was moved aside: ramdisks that never held it are kept, also with an lvm.conf in them" $?
echo etc/lvm/devices/system.devices >> "$R/boot/initrd.img-5.15.0-91-generic.list"; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && built 5.15.0-91-generic && grep -q 'key=lacks msg=/boot/initrd.img-5.15.0-91-generic: the changed settings of LVM (etc/lvm/devices/system.devices)' "$OUT"; want "only the one that holds the list is made again, and the record says why" $?
packed() { # KVER LVM.CONF: a real ramdisk with every driver and this file
  local d m; d=$(mktemp -d); mkdir -p "$d/etc/lvm" "$d/usr/lib/modules/$1/kernel"; : > "$d/init"; printf '%b' "$2" > "$d/etc/lvm/lvm.conf"
  for m in $ALL; do : > "$d/usr/lib/modules/$1/kernel/$m.ko"; done
  ( cd "$d" && find . | cpio -o -H newc 2>/dev/null | gzip -c ) > "$R/boot/initrd.img-$1"; rm -rf "$d"
}
guest lvmfilter update-initramfs
packed 5.15.0-119-generic 'devices {\n\t# filter = [ "a|^/dev/sda|" ]\n\tscan = "/dev"\n}\n'; packed 5.15.0-91-generic 'devices {\n\tfilter = [ "a|^/dev/sda|",\n\t\t"r|.*|" ]\n}\n'
LVM_CHANGED=" filter"; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && built 5.15.0-91-generic && grep -q 'generic: the changed settings of LVM (etc/lvm/lvm.conf)' "$OUT"; want "a filter was changed: only a ramdisk whose own lvm.conf has it is made again, not one with the comment" $?
mkdir -p "$R/etc/lvm"; printf 'devices {\n\tfilter = [ "a|^/dev/sda|" ]\n}\n' > "$R/etc/lvm/lvm.conf"
LVM_CHANGED=list; packed 5.15.0-91-generic 'devices {\n\tfilter = [ "a|^/dev/sda|" ]\n}\nglobal {\n\tlocking_type = 4\n}\n'; : > "$R/calls"
printf '#!/bin/sh\n: > "$FAKE_ROOT/asked"\nexit 1\n' > "$R/fakebin/lsinitramfs"; rebuild_initramfs
[ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ]; want "a filter that was not changed is no reason" $?
[ ! -e "$R/asked" ]; want "a ramdisk that can be read from here is not listed by the system's own slow tool" $?
# The administrator changed it, and made no ramdisk after that.
LVM_CHANGED=""; LVM_PVS="id rl /dev/vda3"; sleep 1; printf 'devices {\n\t# filter = [ "a|^/dev/sda|" ]\n}\n' > "$R/etc/lvm/lvm.conf"; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && built 5.15.0-91-generic && grep -q '91-generic: the changed settings of LVM (etc/lvm/lvm.conf)' "$OUT"; want "a filter that only the ramdisk still has: it is made again" $?
LVM_PVS=""; packed 5.15.0-91-generic 'devices {\n\tfilter = [ "a|^/dev/sda|" ]\n}\n'; : > "$R/calls"; rebuild_initramfs
[ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ]; want "without LVM on the disks it is no reason" $?
guest strange update-initramfs; printf '#!/bin/sh\ncat "$FAKE_ROOT$1.list"\n' > "$R/fakebin/lsinitramfs"
for k in 5.15.0-119-generic 5.15.0-91-generic; do echo "packed in a way of its own" > "$R/boot/initrd.img-$k"; { echo init; listing $k $ALL; } > "$R/boot/initrd.img-$k.list"; done
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ]; want "one packed in a way that is not known here is listed by that tool" $?
guest lvmunread update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k $ALL > "$R/boot/initrd.img-$k.list"; done
echo etc/lvm/lvm.conf >> "$R/boot/initrd.img-5.15.0-91-generic.list"
LVM_CHANGED=" filter"; rebuild_initramfs; LVM_CHANGED=""
[ "$INITRD_OK" = 1 ] && built 5.15.0-91-generic; want "an lvm.conf that cannot be read counts as the old one" $?

# 5. The tool fails: said plainly, and the adaptation knows.
guest fails update-initramfs
: > "$R/tool-fails"
rebuild_initramfs
[ "$INITRD_OK" = 0 ] && grep -q 'WARN: update-initramfs failed for kernel' "$OUT" && grep -q 'initramfs was not rebuilt' "$OUT"; want "a failing rebuild is reported, not hidden" $?
[ ! -s "$R/boot/initrd.img-5.15.0-91-generic" ] && [ -z "$(ls "$R/var/tmp")" ]; want "what the failing tool left behind is not in /boot, nor anywhere else" $?

# 6. A Red Hat style system (dracut, ramdisk made for the old hardware only):
#    rebuilt per kernel; one that is already generic is kept.
guest dracut dracut
listing 5.15.0-119-generic vmw_pvscsi sd_mod ext4 > "$R/boot/initramfs-5.15.0-119-generic.img.list"
listing 5.15.0-91-generic $ALL > "$R/boot/initramfs-5.15.0-91-generic.img.list"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && built 5.15.0-119-generic; want "dracut: the ramdisk made for the old hardware is rebuilt, the generic one kept" $?
grep -q 'hostonly="no"' "$R/etc/dracut.conf.d/99-hcimig.conf"; want "dracut is set to build generic ramdisks from now on" $?

# 6a. The new ramdisk is looked through before it takes the old one's place.
guest forgets dracut; : > "$R/tool-forgets"
listing 5.15.0-119-generic $ALL > "$R/boot/initramfs-5.15.0-119-generic.img.list"
listing 5.15.0-91-generic sd_mod > "$R/boot/initramfs-5.15.0-91-generic.img.list"
rebuild_initramfs
[ ! -s "$R/boot/initramfs-5.15.0-91-generic.img" ] && grep -q 'WARN: the ramdisk dracut built for kernel 5.15.0-91-generic does not carry the disk drivers' "$OUT" && [ "$INITRD_OK" = 1 ]; want "a new ramdisk without the drivers is not used; the kernel that starts has a good one" $?
guest lvmlost dracut
for k in 5.15.0-119-generic 5.15.0-91-generic; do { listing $k sd_mod; echo usr/sbin/lvm; } > "$R/boot/initramfs-$k.img.list"; done
rebuild_initramfs
[ "$INITRD_OK" = 0 ] && [ ! -s "$R/boot/initramfs-5.15.0-119-generic.img" ] && grep -q 'WARN: .*had lost what the system needs to find its root disk (lvm ' "$OUT"; want "nor one that no longer opens LVM" $?
echo lvm > "$R/tool-adds"; : > "$OUT"; : > "$R/calls"; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ -s "$R/boot/initramfs-5.15.0-119-generic.img" ] && ramdisk_has 5.15.0-91-generic /boot/initramfs-5.15.0-91-generic.img; want "one that has both takes its place" $?

# 6a2. A /boot that is nearly full (4 MiB here). What fits beside the old
#      one, or in its place, is written; what does not is not begun.
small() { # KiB of the old ramdisks, KiB of the new ones
  guest small dracut; mv "$R" "$T/small.src"; rm -rf /small/boot/* /small/[a-ac-z]*; mv "$T/small.src"/boot/* /small/boot/; rmdir "$T/small.src/boot"; mv "$T/small.src"/* /small/; rm -rf "$T/small.src"; R=/small
  for k in 5.15.0-119-generic 5.15.0-91-generic; do
    d=$(mktemp -d); mkdir -p "$d/usr/lib/modules/$k"; : > "$d/usr/lib/modules/$k/sd_mod.ko"; head -c "$1k" /dev/urandom > "$d/data"
    ( cd "$d" && find . | cpio -o -H newc 2>/dev/null | gzip -c ) > "$R/boot/initramfs-$k.img"; rm -rf "$d"; : > "$R/boot/vmlinuz-$k"
    cp "$R/boot/initramfs-$k.img" "$T/small-$k"
  done
  echo "$2" > "$R/tool-size"
}
same() { cmp -s "$T/small-$1" "$R/boot/initramfs-$1.img"; }
small 900 700; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$WARNINGS" = 0 ] && [ -z "$(ls "$R/boot" | grep hcimig)" ]; want "room for both: replaced, nothing left beside them" $?
small 1300 1500; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$WARNINGS" = 0 ] && ramdisk_has 5.15.0-119-generic /boot/initramfs-5.15.0-119-generic.img && ramdisk_has 5.15.0-91-generic /boot/initramfs-5.15.0-91-generic.img; want "room only in the place of the old one: replaced there" $?
small 1300 2600; rebuild_initramfs
[ "$INITRD_OK" = 0 ] && same 5.15.0-119-generic && same 5.15.0-91-generic && grep -q 'WARN: .*was not put in place: /boot is too full for it (it needs 3 MiB; 2 MiB are free, and the one it replaces has 2 MiB)' "$OUT"; want "no room either way: not begun, every ramdisk is as it was, and it is said with the numbers" $?
[ -z "$(ls "$R/var/tmp")" ]; want "and what was built aside is gone" $?
# The write goes wrong half way: the old one goes back.
small 1300 1500; cat() { if [ $# = 1 ] && case "$1" in */new-*) true ;; *) false ;; esac; then head -c 300000 "$1"; else command cat "$@"; fi; }
rebuild_initramfs; unset -f cat
[ "$INITRD_OK" = 0 ] && same 5.15.0-119-generic && same 5.15.0-91-generic && grep -q 'WARN: .*it could not be written to /boot. /boot/initramfs-5.15.0-119-generic.img is as it was' "$OUT"; want "a write that breaks off: the old ramdisk is back, whole" $?
# The kernel that starts by default has no ramdisk at all.
small 900 700; rm -f "$R/boot/initramfs-5.15.0-119-generic.img"; rebuild_initramfs
[ "$INITRD_OK" = 0 ] && [ "$INITRD_REBUILT" = 1 ] && grep -q 'WARN: kernel 5.15.0-119-generic, which this system starts by default, has no ramdisk' "$OUT"; want "the default kernel without a ramdisk: another kernel's does not make up for it" $?

# 6a3. A setting on a file system that is full: a write empties the file
#      first, so it is not begun.
rm -rf /small/boot/*; R=/small; OUT=$T/out.full; : > "$OUT"; printf 'UUID=1 / ext4\n/dev/sda2 /data ext4\n' > "$R/boot/fstab"; command cp "$R/boot/fstab" "$T/fstab.was"
head -c 8m /dev/zero > "$R/boot/fill" 2>/dev/null
edit_inplace "$R/boot/fstab" 's#/dev/sda2#UUID=2#'; rc=$?
[ "$rc" = 2 ] && cmp -s "$T/fstab.was" "$R/boot/fstab" && grep -q 'WARN: /boot/fstab could not be changed (0 bytes free on its file system): it is as it was' "$OUT"; want "a full file system: the file keeps its text, and it is said" $?
rm -f "$R/boot/fill"; edit_inplace "$R/boot/fstab" 's#/dev/sda2#UUID=2#' && grep -q '^UUID=2 /data' "$R/boot/fstab" && { edit_inplace "$R/boot/fstab" 's#/dev/sda2#UUID=2#'; [ $? = 1 ]; }; want "with room it is changed; nothing to change is told apart" $?

# 6b. A folder under /lib/modules that is no kernel: a third party's driver made for a kernel
#     that is not installed, with the ramdisk made for it (Anolis OS 8.9 as installed; the lab,
#     2026-12-15: the new VM stayed on an IDE disk because that ramdisk has no VirtIO).
guest anolis dracut
for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k $ALL > "$R/boot/initramfs-$k.img.list"; done
L=5.10.134-16.an8; mkdir -p "$R/lib/modules/$L/extra/drivers/gpu"; : > "$R/lib/modules/$L/modules.dep"; : > "$R/lib/modules/$L/extra/drivers/gpu/ast.ko"
: > "$R/boot/initramfs-$L.img"; listing $L ata_piix sd_mod > "$R/boot/initramfs-$L.img.list"
[ "$(echo $(guest_kernels))" = "5.15.0-119-generic 5.15.0-91-generic" ]; want "a folder with only a third party's driver is not a kernel" $?
rebuild_initramfs; check_virtio
[ "$INITRD_OK" = 1 ] && [ "$(calls)" = 0 ] && [ "$VIRTIO_OK" = 1 ]; want "its ramdisk is left alone, and the disk is VirtIO" $?
: > "$R/boot/vmlinuz-$L"; : > "$OUT"; check_virtio
[ "$(guest_kernels | wc -l)" -eq 3 ] && [ "$VIRTIO_OK" = 1 ] && grep -q "key=virtio_left_out msg=$L" "$OUT"; want "with a kernel image it is one; without VirtIO anywhere and not started by default, it is named and does not hold the disk back" $?
mkdir -p "$R/etc/default"; echo 'GRUB_DEFAULT=saved' > "$R/etc/default/grub"; mkdir -p "$R/boot/grub2"; echo "saved_entry=0123abcd-$L" > "$R/boot/grub2/grubenv"; check_virtio
[ "$VIRTIO_OK" = 0 ]; want "the saved entry starts that kernel: then it counts, and the disk stays IDE" $?
echo 'GRUB_DEFAULT="1>2"' > "$R/etc/default/grub"; check_virtio
[ "$VIRTIO_OK" = 0 ]; want "a default that cannot be told (a submenu position): every kernel counts" $?
echo 'GRUB_DEFAULT=0' > "$R/etc/default/grub"; rm -f "$R/boot/vmlinuz-$L"; mkdir -p "$R/lib/modules/$L/kernel"; check_virtio
[ "$VIRTIO_OK" = 1 ]; want "so it is with a kernel/ folder of its own" $?
: > "$R/lib/modules/$L/kernel/virtio_blk.ko.xz"; check_virtio
[ "$VIRTIO_OK" = 0 ]; want "a kernel that has the driver as a module but not in its ramdisk counts (its ramdisk is to be rebuilt, never skipped)" $?

# 6b. The field case (2026-12-21, Ubuntu 24.04.4): three kernels, the two
#     newer ones with VirtIO built in; the module tree of the oldest is
#     half removed (no VirtIO anywhere) but its ramdisk is still in /boot.
guest ubuntu24 update-initramfs
rm -rf "$R/lib/modules"/*; rm -f "$R"/boot/*
for k in 6.8.0-149-generic 6.8.0-155-generic; do
  mkdir -p "$R/lib/modules/$k/kernel"; : > "$R/lib/modules/$k/modules.dep"
  printf 'kernel/drivers/block/virtio_blk.ko\nkernel/drivers/virtio/virtio_pci.ko\nkernel/drivers/net/virtio_net.ko\n' > "$R/lib/modules/$k/modules.builtin"
  : > "$R/boot/vmlinuz-$k"; : > "$R/boot/initrd.img-$k"; listing $k ata_piix ahci sd_mod > "$R/boot/initrd.img-$k.list"
done
O=6.8.0-110-generic; mkdir -p "$R/lib/modules/$O/kernel/fs"; : > "$R/lib/modules/$O/modules.dep"; : > "$R/lib/modules/$O/kernel/fs/ext4.ko.zst"
: > "$R/boot/initrd.img-$O"; listing $O ext4 > "$R/boot/initrd.img-$O.list"
ln -s vmlinuz-6.8.0-155-generic "$R/boot/vmlinuz"
INITRD_OK=1; : > "$OUT"; check_virtio
[ "$VIRTIO_OK" = 1 ] && grep -q "key=virtio_left_out msg=$O" "$OUT" && grep -q "default kernel (6.8.0-155-generic)" "$OUT"; want "Ubuntu 24.04 with a half-removed old kernel: VirtIO disk, the old kernel named" $?
! grep -q "WARN" "$OUT"; want "without its kernel config in /boot nothing more is said" $?
: > "$R/boot/config-$O"; mkdir -p "$R/var/lib/dpkg"
printf 'Package: linux-image-%s\nStatus: deinstall ok config-files\nVersion: 1\n\nPackage: linux-modules-%s\nStatus: deinstall ok config-files\nVersion: 1\n\nPackage: linux-image-6.8.0-155-generic\nStatus: install ok installed\nVersion: 1\n\nPackage: bash\nStatus: deinstall ok config-files\nVersion: 1\n' "$O" "$O" > "$R/var/lib/dpkg/status"
: > "$OUT"; WARNINGS=0; check_virtio
[ "$VIRTIO_OK" = 1 ] && [ "$WARNINGS" = 1 ] && grep -q "WARN: kernel $O is only partly installed.*run on the new VM: sudo apt purge linux-image-$O linux-modules-$O ;" "$OUT" && ! grep -q "purge.*bash" "$OUT" && [ -e "$R/boot/config-$O" ]; want "no dpkg file lists to tell who owns the files: a suggestion with the purge of exactly its removed packages; nothing is moved" $?
rm -f "$R/var/lib/dpkg/status"; : > "$OUT"; check_virtio
grep -q "run on the new VM: sudo rm /boot/config-$O /boot/initrd.img-$O" "$OUT"; want "without a package record, the files are named" $?
# A package still owns one of them: nothing moved, the suggestion stays.
mkdir -p "$R/var/lib/dpkg/info"; printf '/boot/config-%s\n' "$O" > "$R/var/lib/dpkg/info/linux-image-$O.list"; : > "$R/boot/System.map-$O"
: > "$OUT"; WARNINGS=0; check_virtio
[ "$WARNINGS" = 1 ] && [ -e "$R/boot/config-$O" ] && [ -e "$R/boot/initrd.img-$O" ] && [ ! -d "$R/var/backups/hcimig-leftover-kernel-$O" ]; want "a file a package still owns: nothing is moved, the suggestion is given" $?
# Nobody owns them, /boot is a file system of its own, and the root has no room for them.
was=$R; rm -rf /small/boot/* /small/[a-ac-z]*; cp -a "$R/." /small/; R=/small; rm -f "$R/var/lib/dpkg/info/linux-image-$O.list"
: > "$OUT"; WARNINGS=0; SPARE=1000000000000 check_virtio
[ "$WARNINGS" = 1 ] && [ -e "$R/boot/config-$O" ] && [ -e "$R/boot/initrd.img-$O" ] && [ ! -d "$R/var/backups/hcimig-leftover-kernel-$O" ]; want "no room on the root file system: nothing is moved, the suggestion is given" $?
: > "$OUT"; WARNINGS=0; check_virtio
[ "$WARNINGS" = 0 ] && [ ! -e "$R/boot/config-$O" ] && [ -e "$R/var/backups/hcimig-leftover-kernel-$O/config-$O" ]; want "room there: they are moved from a /boot of its own too" $?
rm -rf /small/boot/* /small/[a-ac-z]*; R=$was
# Nobody owns them (the packages were removed): moved aside, said, no warning.
rm -f "$R/var/lib/dpkg/info/linux-image-$O.list"; printf '/boot/vmlinuz-6.8.0-155-generic\n' > "$R/var/lib/dpkg/info/linux-image-6.8.0-155-generic.list"
: > "$OUT"; WARNINGS=0; check_virtio
B="$R/var/backups/hcimig-leftover-kernel-$O"
[ "$VIRTIO_OK" = 1 ] && [ "$WARNINGS" = 0 ] && [ ! -e "$R/boot/config-$O" ] && [ ! -e "$R/boot/initrd.img-$O" ] && [ ! -e "$R/boot/System.map-$O" ] \
  && [ -e "$B/config-$O" ] && [ -e "$B/initrd.img-$O" ] && [ -e "$B/System.map-$O" ] && grep -qF "sudo mv /var/backups/hcimig-leftover-kernel-$O/*-$O* /boot/" "$B/README-hcimig.txt" \
  && grep -q "key=leftover_moved msg=$O: config-$O initrd.img-$O System.map-$O -> /var/backups/hcimig-leftover-kernel-$O" "$OUT"; want "unowned leftovers of the dead kernel are moved aside (not deleted), with the way back, and no warning" $?
[ -e "$R/boot/vmlinuz-6.8.0-155-generic" ] && [ -e "$R/boot/initrd.img-6.8.0-155-generic" ] && [ -e "$R/boot/config-6.8.0-149-generic" -o ! -e "$R/boot/config-6.8.0-149-generic" ]; want "the kernels it starts are untouched" $?

# 7. Red Hat / CentOS 5: only mkinitrd, no tool that lists a ramdisk. The
#    ramdisk is a gzip cpio archive and is read as such; one made for the
#    old hardware is rebuilt with the drivers this kernel has, and the one
#    the system had is kept beside it.
old_guest() { # name kernel modules-the-kernel-has...
  R=$T/root.$1; OUT=$T/out.$1; : > "$OUT"; WARNINGS=0; OPT=(); K=$2; shift 2
  mkdir -p "$R/fakebin" "$R/boot" "$R/etc" "$R/var/tmp" "$R/lib/modules/$K/kernel"; : > "$R/lib/modules/$K/modules.dep"
  for m in "$@"; do : > "$R/lib/modules/$K/kernel/$m.ko"; done
  cat > "$R/fakebin/mkinitrd" <<'X'
#!/bin/sh
# stand-in: writes a gzip cpio archive that holds the drivers asked for
echo "mkinitrd $*" >> "$FAKE_ROOT/calls"
img=; for a in "$@"; do case "$a" in /*) img=$a ;; esac; done
[ -e "$FAKE_ROOT/tool-fails" ] && { echo "No module x found"; : > "$FAKE_ROOT$img"; exit 1; }
d=$(mktemp -d) || exit 1; mkdir -p "$d/lib"; cat "$FAKE_ROOT/new-init" > "$d/init" 2>/dev/null || echo init > "$d/init"
for a in "$@"; do case "$a" in --with=*) : > "$d/lib/${a#--with=}.ko" ;; esac; done
( cd "$d" && find . | cpio -o -H newc 2>/dev/null | gzip -c ) > "$FAKE_ROOT$img"; rm -rf "$d"
X
  chmod +x "$R"/fakebin/*; : > "$R/calls"
}
ramdisk() { # file modules...: a gzip cpio ramdisk as mkinitrd makes it
  local f=$1 d; shift; d=$(mktemp -d); mkdir -p "$d/lib"; printf '%s\n' "${INIT:-init}" > "$d/init"
  for m in "$@"; do : > "$d/lib/$m.ko"; done
  ( cd "$d" && find . | cpio -o -H newc 2>/dev/null | gzip -c ) > "$f"; rm -rf "$d"
}
old_guest el5 2.6.18-164.el5 virtio_blk virtio_pci virtio_net ata_piix ahci sd_mod ext3
ramdisk "$R/boot/initrd-2.6.18-164.el5.img" ata_piix sd_mod ext3
cp "$R/boot/initrd-2.6.18-164.el5.img" "$T/el5.orig"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && [ "$INITRD_KEPT" = 0 ]; want "mkinitrd: a ramdisk made for the old hardware is rebuilt, and counted as rebuilt" $?
grep -q -- '--with=virtio_blk' "$R/calls" && ! grep -q -- '--with=virtio_scsi' "$R/calls"; want "mkinitrd: asked for the drivers this kernel has, not for one it lacks" $?
cmp -s "$T/el5.orig" "$R/boot/initrd-2.6.18-164.el5.img.before-hcimig"; want "mkinitrd: the ramdisk the system had is kept beside the new one" $?
grep -q 'key=before msg=/boot/initrd-2.6.18-164.el5.img.before-hcimig' "$OUT"; want "mkinitrd: the record names the kept file" $?
ramdisk_list /boot/initrd-2.6.18-164.el5.img | grep -q 'virtio_blk'; want "a ramdisk without a listing tool is read as a cpio archive" $?
ramdisk_ready 2.6.18-164.el5 /boot/initrd-2.6.18-164.el5.img; want "the rebuilt ramdisk counts as ready" $?
# A second run: nothing to do, and the kept copy is not replaced.
: > "$R/calls"; rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 0 ] && [ "$(calls)" = 0 ] && cmp -s "$T/el5.orig" "$R/boot/initrd-2.6.18-164.el5.img.before-hcimig"; want "mkinitrd: a second run keeps the ramdisk and the first copy" $?

# 8. Red Hat / CentOS 4 (kernel 2.6.9: no VirtIO at all). A ramdisk that
#    has what this kernel can offer is left exactly as it is.
old_guest el4 2.6.9-89.EL ata_piix sd_mod ext3
ramdisk "$R/boot/initrd-2.6.9-89.EL.img" ata_piix sd_mod ext3 jbd
cp "$R/boot/initrd-2.6.9-89.EL.img" "$T/el4.orig"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 0 ] && [ "$(calls)" = 0 ] && cmp -s "$T/el4.orig" "$R/boot/initrd-2.6.9-89.EL.img" && [ ! -e "$R/boot/initrd-2.6.9-89.EL.img.before-hcimig" ]; want "a kernel without VirtIO: its ramdisk is not touched" $?

# 8b. Red Hat / CentOS 4.8: the kernel has VirtIO drivers, but the system is
#     from before 2.6.18 and its kernel finds an IDE disk by itself: the
#     ramdisk tool is not run (on the lab its ramdisk came out without LVM).
old_guest el48 2.6.9-89.EL virtio_blk virtio_pci virtio_net ata_piix sd_mod ext3
printf 'CONFIG_IDE=y\nCONFIG_BLK_DEV_IDEDISK=y\nCONFIG_BLK_DEV_PIIX=y\nCONFIG_VIRTIO_BLK=m\n' > "$R/boot/config-2.6.9-89.EL"
INIT='lvm vgscan --ignorelockingfailure
lvm vgchange -ay --ignorelockingfailure VolGroup00
mkrootdev /dev/root' ramdisk "$R/boot/initrd-2.6.9-89.EL.img" ext3 jbd dm-mod
cp "$R/boot/initrd-2.6.9-89.EL.img" "$T/el48.orig"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 0 ] && [ "$(calls)" = 0 ] && cmp -s "$T/el48.orig" "$R/boot/initrd-2.6.9-89.EL.img"; want "a system from before 2.6.18 with IDE in its kernel: mkinitrd is not run, the ramdisk is untouched" $?
grep -q 'ramdisk left as it is' "$OUT" && grep -q 'key=left' "$OUT"; want "the record says the ramdisk was left and why" $?
# Asked for by the operator: rebuilt, but a ramdisk that lost its LVM step
# is not used; the one the system had goes back.
: > "$OUT"; OPT[fix_rebuild_ramdisk]=1; echo 'mkrootdev /dev/root' > "$R/new-init"
rebuild_initramfs
[ "$(calls)" = 1 ] && cmp -s "$T/el48.orig" "$R/boot/initrd-2.6.9-89.EL.img" && [ ! -e "$R/boot/initrd-2.6.9-89.EL.img.before-hcimig" ] && [ "$INITRD_REBUILT" = 0 ] && [ "$INITRD_OK" = 1 ] && [ "$WARNINGS" = 0 ]; want "a rebuilt ramdisk that lost its LVM step is thrown away, the original is back" $?
grep -q 'key=lost_steps msg=/boot/initrd-2.6.9-89.EL.img: vgchange vgscan' "$OUT"; want "the record names the lost steps" $?
# The same when the kernel could not find an IDE disk by itself: a warning.
old_guest el48w 2.6.9-89.EL virtio_blk virtio_pci ata_piix sd_mod
INIT='lvm vgscan
mkrootdev /dev/root' ramdisk "$R/boot/initrd-2.6.9-89.EL.img" ext3; echo 'mkrootdev /dev/root' > "$R/new-init"
rebuild_initramfs
[ "$WARNINGS" -ge 1 ] && grep -q "WARN: the ramdisk mkinitrd built for 2.6.9-89.EL had lost" "$OUT"; want "without IDE in the kernel the lost step is a warning" $?
# A rebuilt ramdisk that keeps every step is used.
old_guest el5lvm 2.6.18-164.el5 virtio_blk virtio_pci ata_piix sd_mod
INIT='lvm vgscan
lvm vgchange -ay VolGroup00
mkrootdev /dev/root' ramdisk "$R/boot/initrd-2.6.18-164.el5.img" ext3
printf 'insmod /lib/virtio_blk.ko\nlvm vgscan\nlvm vgchange -ay VolGroup00\nmkrootdev /dev/root\n' > "$R/new-init"
rebuild_initramfs
[ "$INITRD_REBUILT" = 1 ] && [ "$WARNINGS" = 0 ] && [ -e "$R/boot/initrd-2.6.18-164.el5.img.before-hcimig" ] && ramdisk_list /boot/initrd-2.6.18-164.el5.img | grep -q virtio_blk; want "a rebuilt ramdisk that keeps its LVM step is used (CentOS 5)" $?

# 9. mkinitrd fails: the ramdisk is put back as it was.
old_guest el5fail 2.6.18-164.el5 virtio_blk virtio_pci ata_piix sd_mod
ramdisk "$R/boot/initrd-2.6.18-164.el5.img" sd_mod
cp "$R/boot/initrd-2.6.18-164.el5.img" "$T/el5f.orig"; : > "$R/tool-fails"
rebuild_initramfs
[ "$INITRD_OK" = 0 ] && grep -q 'WARN: mkinitrd failed' "$OUT" && cmp -s "$T/el5f.orig" "$R/boot/initrd-2.6.18-164.el5.img"; want "mkinitrd fails: reported, and the ramdisk is back as it was" $?

# 10. The verdict on VirtIO and /etc/fstab: a line for the CD or floppy
# drive, or one not mounted at the start, does not keep the disk on IDE (a
# real CentOS 4.8 has "/dev/hdc /media/cdrom auto ...,noauto,..."); a line
# that names a partition of the disk still does.
eval "$(sed -n '/^check_virtio() {/,/^}/p' "$FIN")"
old_guest el5cd 2.6.18-164.el5 virtio_blk virtio_pci ata_piix sd_mod
ramdisk "$R/boot/initrd-2.6.18-164.el5.img" virtio_blk virtio_pci sd_mod
printf 'LABEL=/ / ext3 defaults 1 1\n/dev/hdc /media/cdrom auto pamconsole,exec,noauto,managed 0 0\n/dev/fd0 /media/floppy auto pamconsole,exec,noauto,managed 0 0\n/dev/hdd /mnt/dvd iso9660 ro 0 0\n' > "$R/etc/fstab"
INITRD_OK=1; check_virtio
[ "$VIRTIO_OK" = 1 ] && grep -q 'key=virtio msg=yes' "$OUT"; want "fstab: lines for the CD and floppy drives do not keep the disk on IDE" $?
printf 'LABEL=/ / ext3 defaults 1 1\n/dev/hdc /media/cdrom auto noauto 0 0\n/dev/hda3 swap swap defaults 0 0\n' > "$R/etc/fstab"
: > "$OUT"; check_virtio
[ "$VIRTIO_OK" = 0 ] && grep -q 'fstab still names a disk' "$OUT"; want "fstab: a line that names a partition of the disk still keeps it on IDE" $?
# A disk that was left out of the copy: IDE brings none of these names back, and hides the fourth disk.
for x in '/dev/cciss/c0d1p1 swap swap defaults 0 0' '/dev/nvme1n1p1 /backup xfs defaults,nofail 0 2' '/dev/sdb1 /backup ext3 defaults,nofail 0 2'; do
  printf 'LABEL=/ / ext3 defaults 1 1\n%s\n' "$x" > "$R/etc/fstab"; : > "$OUT"; check_virtio; [ "$VIRTIO_OK" = 1 ]; want "fstab: \"$x\" does not" $?
done

# 11. Kernels that run only on a Xen host (Red Hat 5, SUSE 11): not counted
# when there is another, and the boot menu starts an ordinary one.
xen_guest() { # name; then kernels as KVER:xen|plain|pvops
  local x k; R=$T/root.$1; OUT=$T/out.$1; : > "$OUT"; WARNINGS=0; shift
  mkdir -p "$R/boot/grub"
  for x in "$@"; do k=${x%%:*}; mkdir -p "$R/lib/modules/$k/kernel"; : > "$R/lib/modules/$k/modules.dep"
    case "${x#*:}" in
      xen) echo 'CONFIG_X86_64_XEN=y' ;; pvops) printf 'CONFIG_XEN=y\nCONFIG_PARAVIRT=y\n' ;; *) echo '# CONFIG_X86_64_XEN is not set' ;;
    esac > "$R/boot/config-$k"; done
}
xen_guest sles11x 3.0.76-0.11-default:plain 3.0.76-0.11-xen:xen
printf '# Modified by YaST2\ndefault 2\ntimeout 8\n\ntitle Failsafe -- SLES 11\n    root (hd0,1)\n    kernel /boot/vmlinuz-3.0.76-0.11-default root=/dev/sda2 noapic\ntitle SLES 11 SP3\n    root (hd0,1)\n    kernel /boot/vmlinuz-3.0.76-0.11-default root=/dev/sda2\ntitle Xen -- SLES 11\n    root (hd0,1)\n    kernel /boot/xen.gz vga=mode-0x314\n    module /boot/vmlinuz-3.0.76-0.11-xen root=/dev/sda2\n' > "$R/boot/grub/menu.lst"
[ "$(guest_kernels)" = 3.0.76-0.11-default ]; want "a kernel for Xen alone is not counted beside an ordinary one" $?
xen_menu
grep -qx 'default 1' "$R/boot/grub/menu.lst" && [ "$(grep -c . "$R/boot/grub/menu.lst")" = 13 ] && [ "$WARNINGS" = 0 ] && grep -q 'starts entry 1, with an ordinary kernel (SLES 11 SP3)' "$OUT" && grep -q 'guest tools do not install while it is there' "$OUT"; want "the menu no longer starts the Xen hypervisor, nor the failsafe entry" $?
cp "$R/boot/grub/menu.lst" "$T/menu1"; xen_menu; cmp -s "$T/menu1" "$R/boot/grub/menu.lst"; want "a second run changes nothing" $?
# No room for the new text of the menu: it stays, and what to do at the console is said.
sed -i 's/^default 1$/default 2/' "$R/boot/grub/menu.lst"; cp "$R/boot/grub/menu.lst" "$T/menu1"; : > "$OUT"; WARNINGS=0
was=$(declare -f free_bytes); free_bytes() { echo 0; }; xen_menu; eval "$was"
cmp -s "$T/menu1" "$R/boot/grub/menu.lst" && [ "$WARNINGS" = 2 ] && grep -q 'choose the entry with number 1 ' "$OUT" && ! grep -q 'the menu now starts' "$OUT"; want "no room for the menu: it stays, and nobody says it was changed" $?
# A Xen guest: the menu starts the Xen kernel itself (no hypervisor line), and has no default line.
xen_guest el5x 2.6.18-194.el5xen:xen 2.6.18-194.el5:plain
printf 'timeout=5\ntitle CentOS (2.6.18-194.el5xen)\n\troot (hd0,0)\n\tkernel /vmlinuz-2.6.18-194.el5xen ro root=LABEL=/\ntitle CentOS (2.6.18-194.el5)\n\troot (hd0,0)\n\tkernel /vmlinuz-2.6.18-194.el5 ro root=LABEL=/\n' > "$R/boot/grub/grub.conf"; ln -s ./grub.conf "$R/boot/grub/menu.lst"
xen_menu
[ "$(head -1 "$R/boot/grub/grub.conf")" = 'default 1' ] && [ -L "$R/boot/grub/menu.lst" ] && [ "$WARNINGS" = 0 ]; want "a Xen guest of Red Hat 5: the ordinary kernel is started" $?
# The ordinary one is the default already: nothing is touched.
xen_guest el5ok 2.6.18-194.el5xen:xen 2.6.18-194.el5:plain
printf 'default=0\ntitle CentOS (2.6.18-194.el5)\n\tkernel /vmlinuz-2.6.18-194.el5 ro\ntitle CentOS Xen\n\tkernel /xen.gz-2.6.18-194.el5\n\tmodule /vmlinuz-2.6.18-194.el5xen ro\n' > "$R/boot/grub/grub.conf"; cp "$R/boot/grub/grub.conf" "$T/ok"
xen_menu; cmp -s "$T/ok" "$R/boot/grub/grub.conf" && [ "$WARNINGS" = 0 ]; want "an ordinary default entry stays" $?
# Nothing but Xen kernels; and an ordinary kernel without an entry.
xen_guest el5only 2.6.18-194.el5xen:xen
[ "$(guest_kernels)" = 2.6.18-194.el5xen ]; want "with nothing else the Xen kernel is still listed" $?
xen_menu; [ "$WARNINGS" = 1 ] && grep -q 'the new VM will not start' "$OUT"; want "only Xen kernels: said loudly" $?
xen_guest el5noentry 2.6.18-194.el5xen:xen 2.6.18-194.el5:plain
printf 'default=0\ntitle Xen\n\tkernel /vmlinuz-2.6.18-194.el5xen ro\n' > "$R/boot/grub/grub.conf"
xen_menu; [ "$WARNINGS" = 1 ] && grep -q 'no entry starts an ordinary kernel' "$OUT"; want "no entry with an ordinary kernel: said" $?
# A kernel that carries Xen beside everything else is an ordinary one.
xen_guest pv 4.18.0-513.el8.x86_64:pvops; xen_menu
[ ! -s "$OUT" ] && [ "$(guest_kernels)" = 4.18.0-513.el8.x86_64 ]; want "a kernel with Xen built in beside the rest is left alone" $?

# Which kernel the system starts, and whether it finds the new disk.
decide() { read_boot_entries; rebuild_initramfs; check_virtio; STARTS=""; STARTS_WHY=""; starts_linux; }
# An update found /boot full: the newer kernel has its modules and its file, no
# ramdisk and no entry in the menu. /boot/vmlinuz points at it already.
halfway() { # GUEST: the entries come from standard input
  guest "$1" update-initramfs; listing 5.15.0-91-generic $ALL > "$R/boot/initrd.img-5.15.0-91-generic.list"
  rm "$R/boot/initrd.img-5.15.0-119-generic"; for k in 5.15.0-119-generic 5.15.0-91-generic; do echo kernel > "$R/boot/vmlinuz-$k"; echo kernel/drivers/block/loop.ko > "$R/lib/modules/$k/modules.builtin"; done
  ln -s vmlinuz-5.15.0-119-generic "$R/boot/vmlinuz"; mkdir -p "$R/boot/grub"; cat > "$R/boot/grub/grub.cfg"; decide
}
halfway half <<'X'
menuentry 'Ubuntu, with Linux 5.15.0-91-generic' {
	linux	/vmlinuz-5.15.0-91-generic root=UUID=u ro
	initrd	/initrd.img-5.15.0-91-generic
}
X
[ "$(boot_kernels)" = 5.15.0-91-generic ] && [ "$INITRD_OK$VIRTIO_OK" = 11 ] && [ "$STARTS" = yes ] && [ "$WARNINGS" = 0 ]; want "a newer kernel that no entry of the menu names holds nothing back: VirtIO, starts=yes" $?
echo cut > "$R/boot/initrd.img-5.15.0-119-generic"; [ "$(boot_kernels)" = 5.15.0-119-generic ]; want "with a ramdisk it counts: a menu that is read here need not be the one that starts" $?
halfway halfmenu <<'X'
menuentry 'Ubuntu, with Linux 5.15.0-119-generic' {
	linux	/vmlinuz-5.15.0-119-generic root=UUID=u ro
}
menuentry 'Ubuntu, with Linux 5.15.0-91-generic' {
	linux	/vmlinuz-5.15.0-91-generic root=UUID=u ro
	initrd	/initrd.img-5.15.0-91-generic
}
X
[ "$STARTS" = no ] && case "$STARTS_WHY" in "kernel 5.15.0-119-generic, "*) true ;; *) false ;; esac; want "one that the menu does name, without a ramdisk: starts=no" $?
# Everything built in and no ramdisk, the kernel's file by a name of its own, LILO (Slackware).
alone() { # GUEST VERSION FILE
  R=$T/root.$1; OUT=$T/out.$1; : > "$OUT"; WARNINGS=0; OPT=(); mkdir -p "$R/fakebin" "$R/boot" "$R/etc" "$R/var/tmp" "$R/lib/modules/$2/kernel"
  printf '#!/bin/sh\necho "$*" >> "$FAKE_ROOT/calls"; exit 1\n' > "$R/fakebin/mkinitrd"; chmod +x "$R/fakebin/mkinitrd"; : > "$R/calls"
  : > "$R/lib/modules/$2/modules.dep"; echo kernel > "$R/boot/$3"; ln -s "$3" "$R/boot/vmlinuz"; echo 'image = /boot/vmlinuz' > "$R/etc/lilo.conf"
}
alone slack15 5.15.19 vmlinuz-huge-5.15.19; for m in $ALL; do echo "kernel/$m.ko"; done > "$R/lib/modules/5.15.19/modules.builtin"
decide; [ "$STARTS" = ide ] && [ "$(calls)" = 0 ]; want "a kernel with everything built in, under a name of its own: starts=ide" $?
alone slack13 2.6.29.6-smp vmlinuz-huge-smp-2.6.29.6-smp; cp "$R/boot/vmlinuz-huge-smp-2.6.29.6-smp" "$R/boot/vmlinuz-generic-smp-2.6.29.6-smp"; echo 'CONFIG_ATA_PIIX=m' > "$R/boot/config-generic-smp-2.6.29.6-smp"; printf 'CONFIG_ATA_PIIX=y\nCONFIG_BLK_DEV_SD=y\n' > "$R/boot/config-huge-smp-2.6.29.6-smp"
decide; [ "$STARTS" = ide ]; want "the same before modules.builtin: by the configuration beside its file" $?
alone slackgen 5.15.19 vmlinuz-generic-5.15.19; echo kernel/drivers/block/loop.ko > "$R/lib/modules/5.15.19/modules.builtin"; echo ramdisk > "$R/boot/initrd.gz"
decide; [ "$STARTS" = unknown ]; want "a ramdisk that only LILO knows: whether it starts is not known" $?
alone own 2.6.27.10 vmlinuz-2.6.27.10; mkdir -p "$R/boot/grub"; printf 'default=0\ntitle own\n\tkernel /vmlinuz-2.6.27.10 ro root=/dev/sda2\n' > "$R/boot/grub/grub.conf"
decide; [ "$STARTS" = unknown ]; want "an own kernel without a ramdisk, and no file that says what is built in: not known either" $?

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
