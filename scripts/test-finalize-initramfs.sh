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
  exec docker run --rm -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-initramfs.sh --inside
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
edit_inplace() { local f=$1 t; shift; t=$(mktemp); if sed "$@" "$f" > "$t" && ! cmp -s "$t" "$f"; then cat "$t" > "$f"; fi; rm -f "$t"; }
declare -A OPT
opt()  { local v=${OPT[$1]:-}; echo "${v:-$2}"; }
# The guest's tools are stand-ins in $R/fakebin; they see the root as $FAKE_ROOT.
chroot() { local r=$1; shift; ( PATH="$r/fakebin:/usr/bin:/bin" FAKE_ROOT="$r" "$@" ); }
eval "$(sed -n '/^# BEGIN kernels/,/^# END kernels/p' "$FIN")"
eval "$(sed -n '/^# BEGIN initramfs/,/^# END initramfs/p' "$FIN")"
eval "$(sed -n '/^check_virtio() {/,/^}/p' "$FIN")"
type rebuild_initramfs >/dev/null 2>&1 && type ramdisk_ready >/dev/null 2>&1 && ok "the initramfs block loads on its own" || { fail "block not found"; exit 1; }

ALL="virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod ext4"
listing() { # the file list of a ramdisk that holds these drivers
  local kver=$1 m; shift
  echo "usr/bin/busybox"
  for m in "$@"; do echo "usr/lib/modules/$kver/kernel/drivers/x/$m.ko.zst"; done
}
guest() { # name tool: a fresh guest root with two kernels
  R=$T/root.$1; OUT=$T/out.$1; : > "$OUT"; WARNINGS=0; OPT=()
  mkdir -p "$R/fakebin" "$R/boot" "$R/etc/initramfs-tools" "$R/etc/dracut.conf.d"
  echo 'MODULES=dep' > "$R/etc/initramfs-tools/initramfs.conf"
  for k in 5.15.0-119-generic 5.15.0-91-generic; do
    mkdir -p "$R/lib/modules/$k/kernel"; : > "$R/lib/modules/$k/modules.dep"; : > "$R/lib/modules/$k/modules.builtin"
    for m in $ALL; do : > "$R/lib/modules/$k/kernel/$m.ko.zst"; done   # the kernel has these drivers as modules
  done
  cat > "$R/fakebin/lsinitramfs" <<'X'
#!/bin/sh
cat "$FAKE_ROOT$1.list" 2>/dev/null
X
  cp "$R/fakebin/lsinitramfs" "$R/fakebin/lsinitrd"
  if [ "$2" = update-initramfs ]; then
    cat > "$R/fakebin/update-initramfs" <<'X'
#!/bin/sh
echo "update-initramfs $*" >> "$FAKE_ROOT/calls"
[ -e "$FAKE_ROOT/tool-fails" ] && { echo "E: no space left"; exit 1; }
exit 0
X
    for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/boot/initrd.img-$k"; done
  else
    cat > "$R/fakebin/dracut" <<'X'
#!/bin/sh
echo "dracut $*" >> "$FAKE_ROOT/calls"
exit 0
X
    for k in 5.15.0-119-generic 5.15.0-91-generic; do : > "$R/boot/initramfs-$k.img"; done
  fi
  chmod +x "$R"/fakebin/*
  : > "$R/calls"
}
calls() { wc -l < "$R/calls" | tr -d ' '; }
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
listing 5.15.0-91-generic virtio_blk virtio_pci ata_piix sd_mod > "$R/boot/initrd.img-5.15.0-91-generic.list"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && [ "$(cat "$R/calls")" = "update-initramfs -u -k 5.15.0-91-generic" ]; want "only the ramdisk that lacks a driver is rebuilt" $?
grep -q 'key=lacks msg=/boot/initrd.img-5.15.0-91-generic: virtio_scsi' "$OUT"; want "the record names the missing driver" $?

# 3. Drivers built into the kernel count.
guest builtin update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do
  listing $k ext4 > "$R/boot/initrd.img-$k.list"
  for m in virtio_blk virtio_scsi virtio_pci ata_piix sd_mod; do echo "kernel/drivers/x/$m.ko" >> "$R/lib/modules/$k/modules.builtin"; done
done
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 2 ] && [ "$(calls)" = 0 ]; want "drivers built into the kernel need no ramdisk rebuild" $?

# 4. A ramdisk that cannot be listed is rebuilt, and so is everything when asked.
guest unreadable update-initramfs
listing 5.15.0-119-generic $ALL > "$R/boot/initrd.img-5.15.0-119-generic.list"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && [ "$(cat "$R/calls")" = "update-initramfs -u -k 5.15.0-91-generic" ]; want "a ramdisk that cannot be listed is rebuilt" $?
guest forced update-initramfs
for k in 5.15.0-119-generic 5.15.0-91-generic; do listing $k $ALL > "$R/boot/initrd.img-$k.list"; done
OPT[fix_rebuild_ramdisk]=1
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_REBUILT" = 2 ] && [ "$(calls)" = 2 ]; want "the fix_rebuild_ramdisk option rebuilds every ramdisk" $?

# 5. The tool fails: said plainly, and the adaptation knows.
guest fails update-initramfs
: > "$R/tool-fails"
rebuild_initramfs
[ "$INITRD_OK" = 0 ] && grep -q 'WARN: update-initramfs failed for kernel' "$OUT" && grep -q 'initramfs was NOT rebuilt' "$OUT"; want "a failing rebuild is reported, not hidden" $?

# 6. A Red Hat style system (dracut, ramdisk made for the old hardware only):
#    rebuilt per kernel; one that is already generic is kept.
guest dracut dracut
listing 5.15.0-119-generic vmw_pvscsi sd_mod ext4 > "$R/boot/initramfs-5.15.0-119-generic.img.list"
listing 5.15.0-91-generic $ALL > "$R/boot/initramfs-5.15.0-91-generic.img.list"
rebuild_initramfs
[ "$INITRD_OK" = 1 ] && [ "$INITRD_KEPT" = 1 ] && [ "$INITRD_REBUILT" = 1 ] && [ "$(cat "$R/calls")" = "dracut -f /boot/initramfs-5.15.0-119-generic.img 5.15.0-119-generic" ]; want "dracut: the ramdisk made for the old hardware is rebuilt, the generic one kept" $?
grep -q 'hostonly="no"' "$R/etc/dracut.conf.d/99-hcimig.conf"; want "dracut is set to build generic ramdisks from now on" $?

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
  mkdir -p "$R/fakebin" "$R/boot" "$R/etc" "$R/lib/modules/$K/kernel"; : > "$R/lib/modules/$K/modules.dep"
  for m in "$@"; do : > "$R/lib/modules/$K/kernel/$m.ko"; done
  cat > "$R/fakebin/mkinitrd" <<'X'
#!/bin/sh
# stand-in: writes a gzip cpio archive that holds the drivers asked for
echo "mkinitrd $*" >> "$FAKE_ROOT/calls"
[ -e "$FAKE_ROOT/tool-fails" ] && { echo "No module x found"; : > "$FAKE_ROOT$3"; exit 1; }
d=$(mktemp -d); mkdir -p "$d/lib"; cat "$FAKE_ROOT/new-init" > "$d/init" 2>/dev/null || echo init > "$d/init"; img=
for a in "$@"; do case "$a" in --with=*) : > "$d/lib/${a#--with=}.ko" ;; /boot/*) img=$a ;; esac; done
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
ramdisk_ready 2.6.18-164.el5 /boot/initrd-2.6.18-164.el5.img; want "the rebuilt ramdisk counts as ready (virtio_scsi, which this kernel lacks, is not asked of it)" $?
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
xen_menu; [ "$WARNINGS" = 1 ] && grep -q 'the new VM will NOT start' "$OUT"; want "only Xen kernels: said loudly" $?
xen_guest el5noentry 2.6.18-194.el5xen:xen 2.6.18-194.el5:plain
printf 'default=0\ntitle Xen\n\tkernel /vmlinuz-2.6.18-194.el5xen ro\n' > "$R/boot/grub/grub.conf"
xen_menu; [ "$WARNINGS" = 1 ] && grep -q 'no entry starts an ordinary kernel' "$OUT"; want "no entry with an ordinary kernel: said" $?
# A kernel that carries Xen beside everything else is an ordinary one.
xen_guest pv 4.18.0-513.el8.x86_64:pvops; xen_menu
[ ! -s "$OUT" ] && [ "$(guest_kernels)" = 4.18.0-513.el8.x86_64 ]; want "a kernel with Xen built in beside the rest is left alone" $?

[ "$FAILS" = 0 ] && echo "PASS" || { echo "$FAILS check(s) failed"; exit 1; }
