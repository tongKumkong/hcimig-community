#!/bin/sh
# Runs the whole of bootimg/rootfs/usr/lib/hcimig/finalize.sh on small
# made-up guests, in a container:
#   scripts/test-finalize-guests.sh [case ...]
# Each guest is a real disk (a loop device) with a partition table, real
# file systems, a tiny root it can change into, and ramdisks that are real
# archives; the tools that make ramdisks are stand-ins. Only the PATH line
# of the script is changed: programs that could reach another disk of the
# container's host (mdadm, LVM, udev, partprobe ...) are stand-ins, and
# lsblk names the loop disk only.
set -e
if [ "${1:-}" != --inside ]; then
  root=$(cd "$(dirname "$0")/.." && pwd)
  exec docker run --rm --privileged -v "$root":/src:ro "${HCIMIG_TEST_IMAGE:-ubuntu:26.04}" bash /src/scripts/test-finalize-guests.sh --inside "$@"
fi
shift
set +e -u
# The machine this runs on may be a VM or not; the question about an old
# Windows' boot sector is only asked in one (test-finalize-oldboot.sh).
export CPUINFO=/dev/null
miss=; for p in jq mkfs.btrfs mkfs.xfs mkfs.vfat sfdisk sgdisk cpio zstd getfattr modprobe; do command -v $p >/dev/null 2>&1 || miss=1; done
[ -z "$miss" ] || { apt-get update -qq >/dev/null 2>&1; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends xfsprogs btrfs-progs dosfstools e2fsprogs jq cpio zstd xz-utils gdisk fdisk attr kmod >/dev/null 2>&1; }
for p in jq mkfs.btrfs mkfs.xfs mkfs.vfat sfdisk sgdisk cpio zstd getfattr modprobe; do command -v $p >/dev/null 2>&1 || { echo "FAIL the test container could not install its packages (network, or no space left in Docker)"; exit 1; }; done
W=$(mktemp -d /tmp/guests.XXXXXX); M=$W/m; LOOP=""; FAILS=0
mkdir -p "$W/stub" "$M"
trap 'umount -R /mnt/hcimig-root 2>/dev/null; umount /mnt/hcimig-probe 2>/dev/null; umount -R "$M" 2>/dev/null; [ -z "$LOOP" ] || losetup -d "$LOOP"; rm -rf "$W"' EXIT
fail() { echo "FAIL $*"; FAILS=$((FAILS+1)); }
want() { # DESCRIPTION STATUS
  [ "$2" = 0 ] && { echo "ok   $1"; return; }
  fail "$1"; grep -E 'RESULT|WARN|finished' "$W/out" | grep -v '^##' | cut -c1-300 | sed 's/^/       /'; head -5 "$W/err" | sed 's/^/       stderr: /'
}
said() { grep -q -- "$1" "$W/out"; }
for p in mdadm vgscan vgchange pvs lvs udevadm ldmtool partprobe partx; do printf '#!/bin/sh\nexit 0\n' > "$W/stub/$p"; done
cat > "$W/stub/lsblk" <<X2
#!/bin/sh
. $W/dev
case "\$*" in
  *PKNAME*/*) case "\$*" in *\${LOOP}p*) basename "\$LOOP" ;; esac ;;
  *PKNAME*) echo "\$LOOP disk"; for p in \${LOOP}p*; do [ -b "\$p" ] && echo "\$p part \$LOOP"; done; [ -z "\$SET" ] || echo "\$SET raid1 \${LOOP}p1" ;;
  *" \${LOOP}p"*) echo "\${*##* }" ;;
  *) echo "\$LOOP"; for p in \${LOOP}p*; do [ -b "\$p" ] && echo "\$p"; done ;;
esac
X2
chmod +x "$W"/stub/*
sed "s#^export LC_ALL=C PATH=.*#export LC_ALL=C PATH=$W/stub:/usr/sbin:/usr/bin:/sbin:/bin#" /src/bootimg/rootfs/usr/lib/hcimig/finalize.sh > "$W/finalize.sh"

# A root to change into: a shell and a few programs with their libraries.
BASE=$W/base; mkdir -p "$BASE"/etc "$BASE"/usr/bin "$BASE"/usr/sbin "$BASE"/usr/lib "$BASE"/boot "$BASE"/proc "$BASE"/sys "$BASE"/dev "$BASE"/run "$BASE"/tmp "$BASE"/var/tmp "$BASE"/root
ln -s usr/bin "$BASE/bin"; ln -s usr/sbin "$BASE/sbin"; ln -s usr/lib "$BASE/lib"
for b in bash sh cat ls mkdir rm cp mv touch sed grep cpio gzip zstd find env sha1sum depmod blkid; do
  l=$(command -v $b) || continue; l=$(readlink -f "$l"); cp --update=none "$l" "$BASE/usr/bin/" 2>/dev/null; [ "$(basename "$l")" = $b ] || ln -sfn "$(basename "$l")" "$BASE/usr/bin/$b"
  for so in $(ldd "$l" 2>/dev/null | grep -o '/[^ ]*'); do t=$BASE$so; case "$so" in /lib/*) t=$BASE/usr$so ;; esac; mkdir -p "$(dirname "$t")"; [ -e "$t" ] || cp -L "$so" "$t"; done
done
base() { cp -a "$BASE/." "$M/"; printf 'NAME="%s"\nID=%s\nPRETTY_NAME="%s"\nVERSION_ID=1\n' "$1" "$2" "$1" > "$M/etc/os-release"; } # NAME ID
DRIVERS="virtio_blk virtio_scsi virtio_pci virtio_net ata_piix ahci sd_mod"
mods() { # KVER: a module tree with these drivers as modules
  local d=$M/usr/lib/modules/$1 m; mkdir -p "$d/kernel/drivers"
  : > "$d/modules.dep"; echo "kernel/fs/ext4/ext4.ko" > "$d/modules.builtin"
  for m in $DRIVERS; do : > "$d/kernel/drivers/$m.ko.zst"; done
}
ramdisk() { # FILE KVER MODULE...: a zstd archive with these module files
  local f=$1 k=$2 t m; shift 2; t=$(mktemp -d); mkdir -p "$t/usr/lib/modules/$k/kernel" "$(dirname "$f")"
  : > "$t/init"; for m in "$@"; do : > "$t/usr/lib/modules/$k/kernel/$m.ko.zst"; done
  ( cd "$t" && find . | cpio -o -H newc 2>/dev/null | zstd -q ) > "$f"; rm -rf "$t"
}
tool() { # NAME SCRIPT: a stand-in for a program of the guest
  printf '#!/bin/sh\n%s\n' "$2" > "$M/usr/bin/$1"; chmod +x "$M/usr/bin/$1"
}
attach() { # [SECTOR SIZE]
  LOOP=$(losetup -fP ${1:+-b "$1"} --show "$W/disk.img"); echo "LOOP=$LOOP" > "$W/dev"
  nodes; P1=${LOOP}p1; P2=${LOOP}p2
}
# The container's own /dev does not follow the kernel: a partition read again has a new number.
nodes() { local n; rm -f "$LOOP"p*; for n in "/sys/class/block/${LOOP#/dev/}/${LOOP#/dev/}"p*; do [ ! -e "$n" ] || mknod "/dev/${n##*/}" b $(tr ':' ' ' < "$n/dev"); done; }
newdisk() { # OS [LINES FOR sfdisk]: a disk of 1200 MiB; without lines an EFI partition and one for Linux
  local n; [ -z "$LOOP" ] || { umount -R "$M" 2>/dev/null; losetup -d "$LOOP"; rm -f "$LOOP"p*; }
  rm -f "$W/disk.img"; truncate -s 1200M "$W/disk.img"
  printf '%b' "${2:-label: gpt\nsize=300MiB, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\ntype=0FC63DAF-8483-4772-8E79-3D69D8477DE4\n}" | sfdisk -q "$W/disk.img"
  attach
  [ -b "$P1" ] || { echo "FAIL no partition devices here"; exit 1; }
  jq -n --arg d "$LOOP" --arg os "$1" '{targets:[{device:$d,size:1258291200}],machine:{hostname:"guest",os:$os,firmware:"uefi",disks:[{name:"sda",size:1258291200,table:"gpt"}]},
    options:{guest_tools:"0",nics:"[{\"name\":\"ens192\",\"old_mac\":\"00:50:56:00:00:01\",\"mac\":\"fe:fc:fe:00:00:02\"}]"}}' > "$W/job.json"
  [ -n "${2:-}" ] || mkfs.vfat -F 32 -n EFI "$P1" >/dev/null
}
job() { jq "$1" "$W/job.json" > "$W/job.new" && mv "$W/job.new" "$W/job.json"; }
uuid() { blkid -p -s UUID -o value "$1"; }
run() { umount -R "$M" 2>/dev/null; bash "$W/finalize.sh" "$W/job.json" > "$W/out" 2> "$W/err"; RC=$?; }
starts() { sed -n 's/^\[finalize\] RESULT starts=//p' "$W/out"; }
guest() { # an ext4 root, one kernel; $K $G: set by the caller
  mkfs.ext4 -q -F "$P2"; mount "$P2" "$M"; base "$1" "$2"; mods "$K"; echo "UUID=$(uuid "$P2") / ext4 defaults 0 1" > "$M/etc/fstab"; : > "$M/boot/vmlinuz-$K"
}

# --- A root that df calls full ---------------------------------------------------
# ext4 keeps a part of its room for root: the system's services find none, the
# adaptation does.
case_fullroot() {
  K=6.4.0-150600.23.7-default
  newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" $DRIVERS; tool dracut 'exit 1'
  echo "/dev/sda2 / ext4 defaults 0 1" > "$M/etc/fstab"; sync; fallocate -l "$(stat -f -c '%a %S' "$M" | awk '{ printf "%.0f", $1 * $2 }')" "$M/var/fill"
  [ "$(df -Pk "$M" | awk 'NR == 2 { print $4 }')" = 0 ]; want "nothing is free on it for the system's services" $?
  run; mount "$P2" "$M"
  [ "$(cat "$M/etc/fstab")" = "UUID=$(uuid "$P2") / ext4 defaults 0 1" ] && ! said "could not be changed" && [ "$(starts)" = yes ]; want "its files are changed all the same" $?; umount "$M"
}

# --- Will the new VM start? -----------------------------------------------------
case_starts() {
  K=6.4.0-150600.23.7-default
  newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" $DRIVERS; tool dracut 'exit 1'; run
  [ "$RC" = 0 ] && [ "$(starts)" = yes ] && said 'finished: guest adapted, no warnings\|finished with 1 warning'; want "a system whose ramdisk has the drivers: starts=yes" $?
  # Its ramdisk has none of them and cannot be made again.
  newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" vmw_pvscsi sd_mod; tool dracut 'echo "no space left"; exit 1'; run
  case "$(starts)" in "no|kernel $K, which it starts by default, has a driver for the new VM"*) true ;; *) false ;; esac; want "no driver in it and the tool fails: starts=no, with the kernel" $?
  # On VirtIO not, on IDE yes.
  newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" ata_piix sd_mod; tool dracut 'exit 1'; run
  [ "$(starts)" = ide ]; want "a system that only finds an IDE disk: starts=ide" $?
  # A root file system that is recognised and cannot be mounted.
  newdisk "Linux"; mkfs.xfs -q -f "$P2"; mount "$P2" "$M"; base "SUSE Linux Enterprise Server 15 SP6" sles; echo "UUID=$(uuid "$P2") / xfs defaults 0 1" > "$M/etc/fstab"; umount "$M"
  dd if=/dev/zero of="$P2" bs=64k seek=1 count=1 conv=notrunc status=none; sync; run
  case "$(starts)" in "unknown|no Linux or Windows system was found, and these file systems could not be opened: $P2 (xfs)") true ;; *) false ;; esac; want "a damaged root file system: starts=unknown, and which one" $?
  grep -q "WARN: the file system on $P2 (xfs) cannot be opened by the boot image: .*[a-z]" "$W/out" && ! said 'guest adapted' && said 'RESULT adapted=none'; want "with the reason, and nobody says that the guest was adapted" $?
  # Nothing that is a system.
  newdisk "Linux"; mkfs.ext4 -q -F "$P2"; run
  [ "$(starts)" = 'unknown|no Linux or Windows system was found on the copied disks' ] && said 'finished: nothing was adapted' && ! said WARN; want "disks without a system: starts=unknown, nothing was adapted" $?
  # A root of a kind this image has no driver for: UFS, by its mark alone.
  newdisk "Linux"; printf '\124\031\001\000' | dd of="$P2" bs=1 seek=$((8192 + 1372)) conv=notrunc status=none; sync; run
  case "$(starts)" in "unknown|no Linux or Windows system was found, and these file systems could not be opened: $P2 (ufs, no driver for it in the boot image)") ! said WARN ;; *) false ;; esac; want "a root the boot image has no driver for is named with its kind" $?
  # Encrypted: said by its own line, not here.
  newdisk "Linux"; printf 'LUKS\272\276\000\002' | dd of="$P2" conv=notrunc status=none; run
  [ -z "$(starts)" ] && said 'RESULT encrypted=luks'; want "an encrypted system has its own line" $?
  # Left as it is on purpose.
  newdisk "Linux"; job '.options.adapt="0"'; guest "Other" other; run
  [ -z "$(starts)" ] && said 'RESULT adapted=as-is'; want "a system left as it is on purpose is not judged" $?
}

# --- A VM whose CPU model is too old for the system's programs ------------------
case_cpu() {
  local how
  K=6.12.0-55.el10.x86_64
  for how in 'echo "Fatal glibc error: CPU does not support x86-64-v3" >&2; exit 127' 'kill -ILL $$'; do
    newdisk "Linux"; guest "Rocky Linux 10.0 (Red Quartz)" rocky; ramdisk "$M/boot/initramfs-$K.img" "$K" vmw_pvscsi sd_mod; tool true "$how"; tool dracut 'touch /ran; exit 1'; run
    case "$how:$(starts)" in
      echo*:'no|its programs do not run on the CPU model this VM has ("Fatal glibc error: CPU does not support x86-64-v3"), so nothing was adapted.'*'a newer CPU model (HCI: vCPU type; x86-64-v3 needs Haswell or newer), start it again and cut over again') true ;;
      kill*:'no|its programs do not run on the CPU model this VM has ("Illegal instruction"), so nothing was adapted.'*'give it a newer CPU model (HCI: vCPU type)'*) true ;;
      *) false ;;
    esac; want "${how%% *}: starts=no, with the program's own words and the way out" $?
    [ "$(grep -c 'WARN: ' "$W/out")" = 1 ] && ! said 'guest adapted' && ! said 'RESULT adapted=none'; want "${how%% *}: one warning, and nobody says that the guest was adapted, or that no system was recognized" $?
    mount "$P2" "$M"; [ ! -e "$M/ran" ] && [ -z "$(find "$M/etc" -name '*hcimig*')" ]; want "${how%% *}: nothing in the system was changed" $?
  done
  # A program that fails for another reason, or none at all, says nothing about the CPU.
  newdisk "Linux"; guest "Rocky Linux 10.0 (Red Quartz)" rocky; ramdisk "$M/boot/initramfs-$K.img" "$K" $DRIVERS; tool true 'echo "true: error while loading shared libraries" >&2; exit 127'; tool dracut 'exit 1'; run
  [ "$(starts)" = yes ] && ! said 'CPU model'; want "another failure of that program is not taken for the CPU" $?
}

# SUSE's dracut writes what to open before the root into the ramdisk, not on the kernel's
# command line, and the start waits for each of them for ever. Swap on a RAID set of its own
# is on that list too, and that set is a plain disk on the new VM.
case_plainwait() {
  local had set=0f1e2d3c:4b5a6978:8796a5b4:c3d2e1f0 root=11112222:33334444:55556666:77778888; K=6.4.0-150600.23.7-default
  suse() { # MODULES IN THE RAMDISK
    newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; rm -rf "$M/usr/lib/modules/$K"; tree "$M" "$K" virtio $DRIVERS; depmod -b "$M" "$K" 2>/dev/null
    rm -rf "$W/t"; tree "$W/t" "$K" $1; mkdir -p "$W/t/usr/lib/systemd" "$W/t/etc/cmdline.d"; echo init > "$W/t/init"; echo udevd > "$W/t/usr/lib/systemd/systemd-udevd"; ln -s usr/lib "$W/t/lib"; depmod -b "$W/t" "$K" 2>/dev/null
    echo " rd.lvm.lv=system/root " > "$W/t/etc/cmdline.d/90lvm.conf"; echo " rd.md.uuid=$root rd.md.uuid=$set" > "$W/t/etc/cmdline.d/90mdraid.conf"; echo "root=UUID=1" > "$W/t/etc/cmdline.d/95root-dev.conf"
    ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null | zstd -q ) > "$M/boot/initrd-$K"; ramdisk "$M/root/new" "$K" $DRIVERS; tool dracut 'echo "$@" > /root/called; cat /root/new > "$2"'
    job ".machine.disks += [{name:\"md1\",size:314572800,plain:{kind:\"md\",level:\"raid1\",dev:\"/dev/md1\",id:\"$set\"}}] | .targets += [{device:\"$P1\",size:314572800}]"
  }
  opened() { rm -rf "$W/n"; mkdir "$W/n"; zstd -dcq "$M/boot/initrd-$K" | ( cd "$W/n" && cpio -idmu --quiet ); echo $(cat "$W/n"/etc/cmdline.d/*); }
  for had in "vmw_pvscsi sd_mod" "virtio $DRIVERS"; do
    suse "$had"; run; mount "$P2" "$M"
    [ "$(starts)" = yes ] && [ ! -e "$M/root/called" ] && [ "$(opened)" = "rd.lvm.lv=system/root rd.md.uuid=$root root=UUID=1" ] && [ "$(cat "$W/n/init")" = init ]; want "SUSE, a ramdisk with \"${had%% *}\": it no longer waits for the RAID set that is a plain disk here; the rest is as it was" $?; umount "$M"
  done
  # A ramdisk for any hardware opens nothing by itself: it is told what the old one was.
  suse "vmw_pvscsi sd_mod"; job '.options.fix_rebuild_ramdisk="1"'; run; mount "$P2" "$M"
  [ "$(starts)" = yes ] && grep -q -- "^-f [^ ]* $K --no-hostonly --kernel-cmdline rd.lvm.lv=system/root rd.md.uuid=$root *\$" "$M/root/called" && ! grep -q hostonly "$M/etc/dracut.conf.d/99-hcimig.conf"; want "built anew: LVM and the RAID set of the root are still opened, and later ramdisks are made the system's own way" $?; umount "$M"
}

# --- A second disk that is new and empty -----------------------------------------
# It is made before anything looks at the disks, so what fstab mounts from it is there
# and no line is changed. A disk that the system needs is named to the manager.
case_newdisks() {
  local u=0a1b2c3d-1111-4222-8333-444455557777 two was
  K=6.4.0-150600.23.7-default; truncate -s 64M "$W/two.img"; two=$(losetup -f --show "$W/two.img")
  cat > "$W/hcimig" <<EOF
#!/bin/sh
case "\$*" in
  "new-disks --needed "*) [ ! -e "\$3/etc/needs" ] || echo '[{"disk":"sdb","why":"paging"}]' ;;
  "new-disks "*) mkfs.ext4 -q -F -U $u $two && echo "made 1 $two ext4 $u" ;;
esac
EOF
  chmod +x "$W/hcimig"; export HCIMIG_BIN=$W/hcimig
  newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" $DRIVERS; tool dracut 'exit 1'
  job ".machine.disks += [{name:\"sdb\",size:67108864,new:{fs:[]}}] | .targets += [{disk:1,device:\"$two\",size:67108864}]"
  printf 'UUID=%s /srv/rec ext4 defaults 0 2\n/srv/rec/cam1 /cams/1 none bind 0 0\n' $u >> "$M/etc/fstab"; was=$(cat "$M/etc/fstab")
  run; mount "$P2" "$M"; [ "$(cat "$M/etc/fstab")" = "$was" ] && [ "$(starts)" = yes ] && said "sdb ($two) is new and empty, as chosen: made again with ext4 $u" && ! said "RESULT needed="; want "a new and empty disk is there for fstab, which stays as it was" $?
  umount "$M"; mount "$two" "$M"; [ -d "$M/cam1" ]; want "the folder that fstab binds from it is made" $?
  umount "$M"; mount "$P2" "$M"; : > "$M/etc/needs"; run; said '^\[finalize\] RESULT needed=\[{"disk":"sdb","why":"paging"}\]$'; want "a disk that the system needs is named" $?
  losetup -d "$two"; unset HCIMIG_BIN
}

# --- Folders whose disk was left out of the copy --------------------------------
# With "UUID=... /data" and no such disk the start waits 90 seconds and stops in the
# repair shell: such a line gets nofail on the new VM, and a warning names the folder.
case_absent() {
  local x=0a1b2c3d-1111-4222-8333-444455556666 u=$M/etc/systemd/system q was
  K=6.4.0-150600.23.7-default
  machine() { newdisk "Linux"; guest "SUSE Linux Enterprise Server 15 SP6" sles; ramdisk "$M/boot/initrd-$K" "$K" $DRIVERS; tool dracut 'exit 1'; mkdir -p "$M/usr/lib/systemd" "$M/sbin"; ln -s ../usr/lib/systemd/systemd "$M/sbin/init"; }
  line() { awk -v m="$1" '$2 == m || $2 == m "/"' "$M/etc/fstab"; }
  machine; q=$(uuid "$P1"); e2label "$P2" "disk 1"
  cat >> "$M/etc/fstab" <<EOF
# UUID=$x /old ext4 defaults 0 2
LABEL=disk\\0401 /here4 ext4 defaults 0 0
UUID=$x /data/ ext4 defaults 0 2
LABEL=my\\040files	/srv	xfs	rw,noatime	0	0
PARTUUID=$x /p1 xfs defaults 0 0
/dev/disk/by-uuid/$x /p2 xfs defaults
/dev/disk/by-id/scsi-36000c29-part1 /p3 ext3 acl,user_xattr 1 2
/dev/mapper/absentvg-archive /p4 xfs defaults 0 0
/dev/absentvg/logs /p5 xfs
UUID=$x none swap sw 0 0
/data/share /export none bind 0 0
UUID=$q /data/efi vfat defaults 0 0
UUID=$q /here vfat defaults 0 0
/dev/disk/by-uuid/$q /here2 vfat defaults 0 0
LABEL=EFI /here3 vfat defaults 0 0
UUID=$x /k1 ext4 defaults,nofail 0 2
UUID=$x /k2 ext4 noauto 0 0
UUID=$x /k3 ext4 _netdev 0 0
UUID=$x /k4 ext4 defaults,x-systemd.automount 0 0
server:/vol /k5 nfs defaults 0 0
/dev/sr0 /k6 auto ro 0 0
LABEL=CD /k7 iso9660 ro 0 0
tmpfs /k8 tmpfs size=1g 0 0
/etc/skel /k9 none bind 0 0
EOF
  cp "$M/etc/fstab" "$W/fstab.was"; run; mount "$P2" "$M"
  [ "$(line /data)" = "UUID=$x /data/ ext4 defaults,nofail 0 2" ] && [ "$(line /srv)" = "$(printf 'LABEL=my\\040files\t/srv\txfs\trw,noatime,nofail\t0\t0')" ]; want "a folder by UUID and one by label whose disk is not here: nofail, the rest of the line as it was" $?
  [ "$(for n in 1 2 3 4 5; do line /p$n | awk '{print $4}'; done | paste -sd' ' -)" = "defaults,nofail defaults,nofail acl,user_xattr,nofail defaults,nofail defaults,nofail" ]; want "the same by partition UUID, by-uuid, a name of the old hardware and LVM, also without options" $?
  [ "$(line none | awk '{print $4}')" = sw,nofail ] && [ "$(line /export)" = "/data/share /export none bind,nofail 0 0" ] && [ "$(line /data/efi | awk '{print $4}')" = defaults,nofail ]; want "a swap area, and what is mounted from or below such a folder" $?
  [ "$(diff "$W/fstab.was" "$M/etc/fstab" | grep -c '^>')" = 10 ]; want "what is here, on the network, on demand, or already nofail stays as it was" $?
  [ "$(starts)" = yes ] && said "WARN: no disk of this VM has what fstab mounts at /data (UUID=$x), /srv (LABEL=my.040files), /p1 .*, /p5 (/dev/absentvg/logs): .*nofail was added.*not mounted either (/export, /data/efi)" && [ "$(grep -c 'WARN: no disk of this VM' "$W/out")" = 1 ]; want "the new VM starts, and one warning names the folders" $?
  was=$(cat "$M/etc/fstab"); run; mount "$P2" "$M"; [ "$(cat "$M/etc/fstab")" = "$was" ]; want "a second time nothing more is changed" $?

  # What the source had not mounted either, by its agent's word: whatever is wrong with
  # the line, the new VM starts as the source worked. Not a word of a missing disk.
  machine; q=$(uuid "$P1"); job '.options.not_mounted="/cache\n/data\n/my\\040photos\n/k1\n/k2\n/var\n/gone"'
  cat >> "$M/etc/fstab" <<EOF
tmpfs /cache tmpfs size=2Q,mode=755 0 0
UUID=$x /data ext4 defaults 0 2
UUID=$q /my\\040photos vfat
/cache/share /export none bind 0 0
tmpfs /cache2 tmpfs size=1g 0 0
UUID=$x /k1 ext4 defaults,nofail 0 2
UUID=$x /k2 ext4 noauto 0 0
UUID=$q /var vfat defaults 0 0
EOF
  cp "$M/etc/fstab" "$W/fstab.was"; run; mount "$P2" "$M"
  [ "$(diff "$W/fstab.was" "$M/etc/fstab" | sed -n 's/^> //p' | paste -sd'|' -)" = "tmpfs /cache tmpfs size=2Q,mode=755,nofail 0 0|UUID=$x /data ext4 defaults,nofail 0 2|UUID=$q /my\\040photos vfat defaults,nofail|/cache/share /export none bind,nofail 0 0" ]; want "what the source had not mounted: nofail, whatever the line is, and what hangs on it" $?
  [ "$(starts)" = yes ] && said "the source had nothing mounted at /cache, /data, /my" && ! said "no disk of this VM has"; want "said once, and not as a disk that is missing" $?

  # What the system cannot be without: a person decides before the source goes off.
  for n in /var /usr /boot; do
    machine; echo "UUID=$x $n ext4 defaults 0 2" >> "$M/etc/fstab"; run; mount "$P2" "$M"
    case "$(starts)" in "no|it needs folders that no disk of this VM has: $n (UUID=$x)") [ "$(line $n)" = "UUID=$x $n ext4 defaults 0 2" ] ;; *) false ;; esac; want "$n is not here: starts=no with the folder, the line stays" $?
  done

  # Something encrypted is here: the name can be inside.
  machine; printf 'LUKS\272\276\000\002' | dd of="$P1" conv=notrunc status=none; printf 'UUID=%s /data ext4 defaults 0 2\n/dev/mapper/lost /lost ext4 defaults 0 2\n/dev/mapper/here /secret ext4 defaults 0 2\n' "$x" >> "$M/etc/fstab"
  printf '# a note\nhere %s none luks\nlost UUID=%s\nlost2 UUID=%s none\nlost3 UUID=%s none luks,discard\nkept UUID=%s none luks,nofail\n' "$P1" $x $x $x $x > "$M/etc/crypttab"
  sed -i "s#^here .*#here PARTUUID=$(blkid -p -s PART_ENTRY_UUID -o value "$P1") none luks#" "$M/etc/crypttab"; run; mount "$P2" "$M"
  [ "$(line /data)$(line /secret)" = "UUID=$x /data ext4 defaults 0 2/dev/mapper/here /secret ext4 defaults 0 2" ] && said "WARN: fstab mounts UUID=$x at /data, and no file system seen here has that name. It can be inside $P1 (crypto_LUKS), " && [ "$(starts)" = yes ]; want "a name that can be inside an encrypted partition: the line stays, and both cases are said" $?
  [ "$(line /lost | awk '{print $4}')" = defaults,nofail ]; want "a volume whose encrypted partition is not here" $?
  [ "$(sed 1,2d "$M/etc/crypttab" | cut -d' ' -f1,3- | paste -sd'|' -)" = "lost none nofail|lost2 none nofail|lost3 none luks,discard,nofail|kept none luks,nofail" ] && [ "$(grep -c '^here .* none luks$' "$M/etc/crypttab")" = 1 ]; want "crypttab: nofail for those that are not here, one with fewer columns too" $?

  # A name of the old hardware that a partition here can have had: a person says which it is.
  machine; printf '/dev/disk/by-id/scsi-36000c29-part1 /data vfat defaults 0 2\n/dev/mapper/mpathb /san xfs defaults 0 2\n' >> "$M/etc/fstab"
  cat > "$W/stub/lvs" <<'EOF'
#!/bin/sh
case "$*" in
  *vg_name*) printf '  data-1 logs     Vwi---tz--\n  data-1 archive  -wi-----p-\n' ;;
  *lv_path*) printf '  /dev/data-1/logs     Vwi---tz--\n  /dev/data-1/archive  -wi-----p-\n  /dev/data-1/root  -wi-ao----\n' ;;
esac
EOF
  printf '/dev/mapper/data--1-logs /l1 xfs defaults 0 2\n/dev/data-1/logs /l2 xfs defaults 0 2\n/dev/mapper/data--1-archive /l3 xfs defaults 0 2\n/dev/data-1/archive /l4 xfs defaults 0 2\n' >> "$M/etc/fstab"; cp "$M/etc/fstab" "$W/fstab.was"; run; mount "$P2" "$M"
  case "$(starts)" in "unknown|its fstab names disks by names of the old machine"*": /dev/mapper/mpathb (/san)") true ;; *) false ;; esac; want "a disk with several paths, by the old machine's name: the cutover waits for a person" $?
  [ "$(diff "$W/fstab.was" "$M/etc/fstab" | sed -n 's/^> //p' | paste -sd'|' -)" = "UUID=$(uuid "$P1") /data vfat defaults 0 2|/dev/mapper/data--1-archive /l3 xfs defaults,nofail 0 2|/dev/data-1/archive /l4 xfs defaults,nofail 0 2" ]; want "by-id: the only disk that fits; LVM: a volume that is here and not open is left, one with a missing disk is not" $?
  machine; echo "UUID=$x /data ext4 defaults 0 2" >> "$M/etc/fstab"; run; mount "$P2" "$M"
  [ "$(line /data | cut -d' ' -f4)" = defaults ] && said "WARN: fstab mounts UUID=$x at /data, .* inside /dev/data-1/logs (not active), which"; want "a name that can be on a volume LVM does not open here is not taken for missing" $?
  printf '#!/bin/sh\nexit 0\n' > "$W/stub/lvs"
  machine; job '.machine.dev_aliases={"/dev/disk/by-id/scsi-1":"sda2"}'; printf '/dev/mapper/mpathb /san xfs defaults 0 2\n' >> "$M/etc/fstab"; run; mount "$P2" "$M"
  [ "$(line /san | awk '{print $4}')" = defaults,nofail ] && [ "$(starts)" = yes ]; want "when the agent on the source told these names, one it does not know was left out" $?

  # Two names of the old hardware and one disk that fits both: the other was left out,
  # and its folder must not get the data of this one.
  two() { machine; printf '/dev/disk/by-id/scsi-3aaaa-part1 /data1 vfat defaults 0 2\n/dev/disk/by-id/%s-part1 /data2 vfat defaults 0 2\n' "$1" >> "$M/etc/fstab"; }
  two scsi-3bbbb; cp "$M/etc/fstab" "$W/fstab.was"; run; mount "$P2" "$M"
  cmp -s "$W/fstab.was" "$M/etc/fstab" && case "$(starts)" in "unknown|"*"/dev/disk/by-id/scsi-3aaaa-part1 (/data1), /dev/disk/by-id/scsi-3bbbb-part1 (/data2)") true ;; *) false ;; esac; want "two disks by id and one of them is here: neither line is changed, the cutover waits" $?
  two scsi-3bbbb; job '.machine.dev_aliases={"/dev/disk/by-id/scsi-3aaaa-part1":"sda1"}'; run; mount "$P2" "$M"
  [ "$(line /data1)|$(line /data2)|$(starts)" = "UUID=$(uuid "$P1") /data1 vfat defaults 0 2|/dev/disk/by-id/scsi-3bbbb-part1 /data2 vfat defaults,nofail 0 2|yes" ]; want "the agent on the source told what the first is: it gets its UUID, the other nofail" $?
  two scsi-3bbbb; job '.machine.dev_aliases={"/dev/disk/by-id/ata-3aaaa-part1":"sda1"} | .machine.boot_image=true'; run; mount "$P2" "$M"
  ! grep -q nofail "$M/etc/fstab" && case "$(starts)" in unknown*) true ;; *) false ;; esac; want "read from the boot image, an old system can have other names: nothing is taken for left out" $?
  two wwn-0x5000; run; mount "$P2" "$M"; [ "$(grep -c "^UUID=$(uuid "$P1") /data" "$M/etc/fstab")" = 2 ]; want "names of two kinds can be one disk" $?
  machine; printf '/dev/disk/by-id/scsi-3bbbb-part1 /data2 vfat defaults 0 2\nUUID=%s /data1 vfat defaults 0 2\n' "$(uuid "$P1")" >> "$M/etc/fstab"; run; mount "$P2" "$M"
  [ "$(line /data2)" = "/dev/disk/by-id/scsi-3bbbb-part1 /data2 vfat defaults,nofail 0 2" ] && [ "$(starts)" = yes ]; want "a disk that another line names by its UUID is not taken for it" $?
  machine; printf '/dev/disk/by-id/scsi-3cccc-part2 /home ext4 defaults 0 2\n' >> "$M/etc/fstab"; run; mount "$P2" "$M"; [ "$(line /home | cut -d' ' -f4)" = defaults,nofail ]; want "nor the root file system for another folder" $?
  machine; printf '/dev/disk/by-id/scsi-3cccc-part2 / ext4 defaults 0 1\n/dev/disk/by-id/scsi-3cccc-part1 /boot/efi vfat defaults 0 2\n' > "$M/etc/fstab"; run; mount "$P2" "$M"; [ "$(cut -d' ' -f1 "$M/etc/fstab" | paste -sd' ' -)" = "UUID=$(uuid "$P2") UUID=$(uuid "$P1")" ] && [ "$(starts)" = yes ]; want "the disk with / is known by it" $?

  # Names under /dev/mapper that the running system makes itself: from a file, from a
  # device that is no disk, by VDO. With nofail the services would no longer wait for them.
  for n in agent image; do
    vols() { machine; [ $n = image ] || job '.machine.dev_aliases={"/dev/disk/by-id/scsi-1":"sda2"}'; cat >> "$M/etc/fstab"; cp "$M/etc/fstab" "$W/fstab.was"; }
    vols <<< $'/dev/mapper/box /box ext4 defaults 0 2\n/dev/mapper/raw-data /raw ext4 defaults 0 2'
    printf 'box /srv/box.img /root/box.key luks\nraw-data /dev/nbd0 /root/raw.key plain\n' > "$M/etc/crypttab"; run; mount "$P2" "$M"
    cmp -s "$W/fstab.was" "$M/etc/fstab" && ! said 'WARN' && [ "$(starts)" = yes ]; want "a volume of crypttab that is made from a file is not taken for missing ($n)" $?
    vols <<< $'/dev/mapper/vdo1 /v xfs defaults,x-systemd.requires=vdo.service 0 0\n/dev/mapper/my-vdo /w xfs defaults 0 0\n/dev/mapper/gone /g xfs defaults 0 0'
    printf 'config: !Configuration\n  vdos:\n' > "$M/etc/vdoconf.yml"
    for q in "vdo1 /dev/disk/by-partuuid/$(blkid -p -s PART_ENTRY_UUID -o value "$P1")" "my-vdo /dev/nbd0" "gone /dev/disk/by-id/dm-uuid-LVM-$x"; do printf '    %s: !VDOService\n      activated: enabled\n      device: %s\n      uuid: null\n' ${q% *} "${q#* }"; done >> "$M/etc/vdoconf.yml"
    run; mount "$P2" "$M"
    [ "$(diff "$W/fstab.was" "$M/etc/fstab" | sed -n 's/^> //p')" = "/dev/mapper/gone /g xfs defaults,nofail 0 0" ] && [ "$(grep -c WARN: "$W/out")" = 1 ] && [ "$(starts)" = yes ]; want "a volume of VDO is missing only when what it is made from is ($n)" $?
  done

  # A RAID set: its disks are not here; or a member is, and the set has another name in the image.
  machine; echo "/dev/md3 /data ext4 defaults 0 2" >> "$M/etc/fstab"; run; mount "$P2" "$M"
  [ "$(line /data | awk '{print $4}')" = defaults,nofail ]; want "a RAID set none of whose disks is here" $?
  machine; wipefs -qa "$P1"; for n in '4096 \374\116\053\251\001' '4240 \010' '4312 \005\117\053\251'; do printf "${n#* }" | dd of="$P1" bs=1 seek="${n% *}" conv=notrunc status=none; done; echo "/dev/md3 /data ext4 defaults 0 2" >> "$M/etc/fstab"
  sync; run; mount "$P2" "$M"
  [ "$(blkid -p -o value -s TYPE "$P1")" = linux_raid_member ] && [ "$(line /data | awk '{print $4}')" = defaults ] && ! said 'no disk of this VM'; want "a RAID set with a member here is not taken for one that is missing" $?

  # Names that are made at the start: by VDO from its partition, by the system's own udev rules.
  machine; wipefs -qa "$P1"; printf 'dmvdo001' | dd of="$P1" conv=notrunc status=none; mkdir -p "$M/etc/udev/rules.d"; echo 'KERNEL=="sd?1", ENV{ID_SERIAL}=="3600", SYMLINK+="san/data%n"' > "$M/etc/udev/rules.d/70-san.rules"
  printf '/dev/mapper/vdo1 /data xfs defaults,x-systemd.requires=vdo.service 0 0\n/dev/san/data1 /san xfs defaults 0 0\n' >> "$M/etc/fstab"; cp "$M/etc/fstab" "$W/fstab.was"; run; mount "$P2" "$M"
  cmp -s "$W/fstab.was" "$M/etc/fstab" && [ "$(starts)" = yes ] && said "WARN: fstab mounts /dev/mapper/vdo1 at /data, .* inside $P1 (vdo), which" && ! said 'WARN: .* /san'; want "names that are made at the start (VDO, the system's udev rules) are left" $?

  # A mount unit that the start requires; another that is only wanted.
  machine; mkdir -p "$u/local-fs.target.requires" "$u/multi-user.target.wants"; mv "$M/etc/fstab" "$M/etc/fstab.real"; ln -s fstab.real "$M/etc/fstab"
  for n in need want off; do printf '[Mount]\nWhat=/dev/disk/by-uuid/%s\nWhere=/%s\nType=xfs\n' "$x" "$n" > "$u/$n.mount"; done
  ln -s /etc/systemd/system/need.mount "$u/local-fs.target.requires/need.mount"; ln -s /etc/systemd/system/want.mount "$u/multi-user.target.wants/want.mount"; run; mount "$P2" "$M"
  [ -L "$u/local-fs.target.wants/need.mount" ] && [ ! -e "$u/local-fs.target.requires/need.mount" ] && [ ! -L "$u/local-fs.target.requires/need.mount" ] && [ -L "$u/multi-user.target.wants/want.mount" ] && [ "$(starts)" = yes ]; want "a mount unit the start requires is only wanted now" $?
  said 'WARN: no disk of this VM has .* need.mount mounts at /need' && said 'WARN: no disk of this VM has .* want.mount mounts at /want' && ! said 'off.mount'; want "both folders are named, one that is not enabled is not" $?

  # Start scripts from before systemd: a check that does not know nofail is skipped.
  for n in "SysV" "SysV, its check knows nofail" "Upstart"; do
    machine; rm "$M/sbin/init"; echo init > "$M/sbin/init"; echo fsck > "$M/sbin/fsck"
    case "$n" in *knows*) echo nofail > "$M/sbin/fsck" ;; Upstart) echo "bootwait nobootwait optional" > "$M/sbin/mountall" ;; esac
    printf 'UUID=%s /data ext4 defaults 1 2\n' $x >> "$M/etc/fstab"; run; mount "$P2" "$M"
    case "$n|$(line /data)" in "SysV|UUID=$x /data ext4 defaults,nofail 1 0"|"SysV, "*"|UUID=$x /data ext4 defaults,nofail 1 2"|"Upstart|UUID=$x /data ext4 defaults,nobootwait,nofail 1 2") true ;; *) false ;; esac; want "$n: the words it understands" $?
  done
}

# --- Kernels and ramdisks that are not named by the kernel's version ------------
kernel() { # FILE VERSION: the head of an x86 kernel file, which says its version
  mkdir -p "$(dirname "$1")"; { head -c 514 /dev/zero; printf 'HdrS\0\0\0\0\0\0\0\0\100\0'; head -c 48 /dev/zero; printf '%s (build@host) #1 SMP\0' "$2"; head -c 200 /dev/zero; } > "$1"
}
menu() { printf "menuentry 'x' {\n\tlinux\t%s root=UUID=1 rw\n\tinitrd\t%s\n}\n" "$1" "$2"; } # KERNEL RAMDISKS
case_names() {
  local K2 E f img
  # Arch: two kernels, named by their packages; mkinitcpio writes them where they are.
  K=6.17.9-arch1-1; K2=6.12.61-1-lts
  newdisk "Linux"; guest "Arch Linux" arch; mods "$K2"; rm "$M/boot/vmlinuz-$K"; mkdir -p "$M/boot/grub"
  kernel "$M/boot/vmlinuz-linux" "$K"; kernel "$M/boot/vmlinuz-linux-lts" "$K2"
  ramdisk "$M/boot/initramfs-linux.img" "$K" vmw_pvscsi sd_mod; ramdisk "$M/boot/initramfs-linux-lts.img" "$K2" vmw_pvscsi sd_mod; : > "$M/boot/initramfs-linux-fallback.img"; : > "$M/boot/intel-ucode.img"
  { menu /boot/vmlinuz-linux '/boot/intel-ucode.img /boot/initramfs-linux.img'; menu /boot/vmlinuz-linux '/boot/initramfs-linux-fallback.img'; menu /boot/vmlinuz-linux-lts '/boot/intel-ucode.img /boot/initramfs-linux-lts.img'; } > "$M/boot/grub/grub.cfg"
  ramdisk "$M/root/new1" "$K" $DRIVERS; ramdisk "$M/root/new2" "$K2" $DRIVERS; printf 'MODULES=()\n' > "$M/etc/mkinitcpio.conf"
  tool mkinitcpio '[ "$1" = -P ] && cat /root/new1 > /boot/initramfs-linux.img && cat /root/new2 > /boot/initramfs-linux-lts.img'
  run; [ "$(starts)" = yes ] && said 'RESULT virtio=yes' && said 'initramfs rebuilt with mkinitcpio: 2 '; want "Arch, two kernels: both ramdisks are found, made anew and checked, VirtIO" $?
  # The tool fails on one of them: that one is what it was.
  newdisk "Linux"; guest "Arch Linux" arch; rm "$M/boot/vmlinuz-$K"; kernel "$M/boot/vmlinuz-linux" "$K"; ramdisk "$M/boot/initramfs-linux.img" "$K" vmw_pvscsi sd_mod ata_piix
  cp "$M/boot/initramfs-linux.img" "$M/root/old"; printf 'MODULES=()\n' > "$M/etc/mkinitcpio.conf"; tool mkinitcpio 'echo torn > /boot/initramfs-linux.img; exit 1'
  run; mount "$P2" "$M"; cmp -s "$M/root/old" "$M/boot/initramfs-linux.img" && [ "$(starts)" = ide ]; want "without a menu, by its package; what the tool left behind is replaced by the old one" $?; umount "$M"
  # Alpine: the flavour, a ramdisk that has everything, a menu with bare names.
  K=6.18.2-0-lts
  newdisk "Linux"; guest "Alpine Linux v3.23" alpine; mods 6.17.1-0-virt; rm "$M/boot/vmlinuz-$K"; ln -s . "$M/boot/boot"; kernel "$M/boot/vmlinuz-lts" "$K"; ramdisk "$M/boot/initramfs-lts" "$K" $DRIVERS
  printf 'DEFAULT menu.c32\nLABEL lts\n  MENU LABEL Linux lts\n  LINUX vmlinuz-lts\n  INITRD initramfs-lts\n  APPEND root=/dev/sda2 modules=ext4 quiet\n' > "$M/boot/extlinux.conf"
  mkdir -p "$M/etc/mkinitfs"; echo 'features="ata base scsi virtio ext4"' > "$M/etc/mkinitfs/mkinitfs.conf"; tool mkinitfs 'echo called >> /root/called'
  run; mount "$P2" "$M"; [ "$(starts)" = yes ] && said 'ramdisk kept.*: /boot/initramfs-lts' && [ ! -e "$M/root/called" ]; want "Alpine: the ramdisk named by the flavour is found and kept" $?
  grep -q "root=UUID=$(uuid "$P2")" "$M/boot/extlinux.conf"; want "the disk name in its menu is replaced" $?; umount "$M"
  # openSUSE with GRUB2-BLS: both on the EFI partition, in a folder named by the version.
  K=6.18.1-1-default; E=$M/boot/efi; img=opensuse-tumbleweed/$K/initrd-0a1b2c3d
  for f in fstab type; do
    newdisk "Linux"; guest "openSUSE Tumbleweed" opensuse-tumbleweed; rm "$M/boot/vmlinuz-$K"; mkdir -p "$E" "$M/efi"; mount "$P1" "$E"; mkdir -p "$E/loader/entries" "$E/EFI/BOOT"; : > "$E/EFI/BOOT/BOOTX64.EFI"
    [ $f = type ] || echo "UUID=$(uuid "$P1") /boot/efi vfat utf8 0 0" >> "$M/etc/fstab"
    kernel "$E/opensuse-tumbleweed/$K/linux-9f8e7d" "$K"; ramdisk "$E/$img" "$K" vmw_pvscsi sd_mod; ramdisk "$M/root/new" "$K" $DRIVERS
    printf 'title openSUSE Tumbleweed\nversion %s\noptions root=/dev/sda2\nlinux /opensuse-tumbleweed/%s/linux-9f8e7d\ninitrd /%s\n' "$K" "$K" "$img" > "$E/loader/entries/opensuse-tumbleweed-$K-1.conf"
    tool dracut 'cat /root/new > "$2"'
    run; mount "$P2" "$M"; mount "$P1" "$E"
    [ "$(starts)" = yes ] && said 'RESULT virtio=yes' && cmp -s "$M/root/new" "$E/$img" && ! ls "$E/${img%/*}" | grep -q hcimig; want "a ramdisk on the EFI partition (found by $f) is made anew where the menu names it" $?
    [ $f = type ] || { grep -q "root=UUID=$(uuid "$P2")" "$E"/loader/entries/*.conf; want "the disk name in the menu entry there is replaced" $?; }
    umount "$E"
  done
  # A unified kernel image.
  K=6.17.9-arch1-1
  for f in good bad; do
    newdisk "Linux"; guest "Arch Linux" arch; rm "$M/boot/vmlinuz-$K"; mkdir -p "$M/efi"; mount "$P1" "$M/efi"
    if [ $f = good ]; then ramdisk "$W/uki" "$K" $DRIVERS; else ramdisk "$W/uki" "$K" vmw_pvscsi sd_mod; fi
    mkdir -p "$M/efi/EFI/Linux"; uki "$M/efi/EFI/Linux/arch-linux.efi" "$K" "$W/uki"; umount "$M/efi"; tool dracut 'exit 1'
    run
    if [ $f = good ]; then [ "$(starts)" = yes ]; want "a unified kernel image whose ramdisk has the drivers: VirtIO" $?
    else case "$(starts)" in no*) grep -q 'WARN: kernel .* starts from one file that holds its ramdisk too (/efi/EFI/Linux/arch-linux.efi)' "$W/out" ;; *) false ;; esac; want "one that lacks them is named, and the verdict is no" $?; fi
  done
  # The own reader: microcode and modules uncompressed in front, then the compressed part.
  K=6.8.0-90-generic
  newdisk "Linux"; guest "Ubuntu 24.04" ubuntu; ramdisk "$W/main" "$K" sd_mod ata_piix
  ( mkdir -p "$W/e/kernel/x86/microcode" "$W/e2/usr/lib/modules/$K/kernel"; echo cpu > "$W/e/kernel/x86/microcode/GenuineIntel.bin"; cd "$W/e2" && for f in virtio_blk virtio_scsi virtio_pci virtio_net ahci; do echo x > "usr/lib/modules/$K/kernel/$f.ko.zst"; done; cd "$W/e" && find . | cpio -o -H newc 2>/dev/null; cd "$W/e2" && find . | cpio -o -H newc 2>/dev/null; cat "$W/main" ) > "$M/boot/initrd.img-$K"
  tool dracut 'exit 1'; run; [ "$(starts)" = yes ] && said "ramdisk kept.*: /boot/initrd.img-$K"; want "a ramdisk of several archives is read whole" $?
}
# --- A root that is read-only by the system's own choice ------------------------
snapshot() { # NAME ID: a Btrfs whose default subvolume is a snapshot; sets $S
  mkfs.btrfs -q -f "$P2"; mount "$P2" "$M"; mkdir -p "$M/.snapshots/1"; btrfs subvolume create "$M/.snapshots/1/snapshot" >/dev/null; S=.snapshots/1/snapshot
  local top=$M; M=$M/$S; base "$1" "$2"; mods "$K"; : > "$M/boot/vmlinuz-$K"; ramdisk "$M/boot/initrd-$K" "$K" vmw_pvscsi sd_mod; ramdisk "$M/root/new" "$K" $DRIVERS; tool dracut 'cat /root/new > "$2"'
  printf '/dev/sda2 / btrfs defaults 0 0\n' > "$M/etc/fstab"; M=$top
  btrfs subvolume set-default "$(btrfs subvolume list "$M" | awk '/snapshot$/{print $2; exit}')" "$M"
}
case_readonly() {
  local n; K=6.4.0-24-default
  newdisk "Linux"; snapshot "openSUSE MicroOS" opensuse-microos; btrfs property set "$M/$S" ro true
  run; mount "$P2" "$M"
  [ "$(starts)" = yes ] && grep -q "^UUID=$(uuid "$P2") / " "$M/etc/fstab" && cmp -s "$M/root/new" "$M/boot/initrd-$K" && [ -f "$M/etc/dracut.conf.d/99-hcimig.conf" ]; want "a read-only snapshot as root: adapted like any other" $?
  [ "$(btrfs property get -ts "$M" ro)" = ro=true ]; want "and read-only again afterwards" $?; umount "$M"
  # SLE Micro 5: /etc is an overlay with its upper layer in /var.
  newdisk "Linux"; snapshot "SUSE Linux Enterprise Micro 5.5" sle-micro; mkdir -p "$M/$S/var/lib/overlay/1/etc" "$M/$S/var/lib/overlay/1/work-etc"
  echo 'overlay /etc overlay defaults,lowerdir=/sysroot/etc,upperdir=/sysroot/var/lib/overlay/1/etc,workdir=/sysroot/var/lib/overlay/1/work-etc,x-systemd.requires-mounts-for=/var,x-initrd.mount 0 0' >> "$M/$S/etc/fstab"
  cp "$M/$S/etc/fstab" "$M/$S/var/lib/overlay/1/etc/fstab"; btrfs property set "$M/$S" ro true
  run; mount "$P2" "$M"
  grep -q "^UUID=" "$M/etc/fstab" && grep -q "^UUID=" "$M/var/lib/overlay/1/etc/fstab"; want "/etc as an overlay: the name is replaced in both layers" $?
  [ -f "$M/var/lib/overlay/1/etc/dracut.conf.d/99-hcimig.conf" ] && [ ! -e "$M/etc/dracut.conf.d/99-hcimig.conf" ] && [ "$(btrfs property get -ts "$M" ro)" = ro=true ]; want "what is new goes where the running system looks" $?; umount "$M"
  # One that stays read-only (a received snapshot): nothing is said to be done.
  newdisk "Linux"; snapshot "openSUSE MicroOS" opensuse-microos; btrfs property set "$M/$S" ro true; mkdir "$M/got"; btrfs send -q "$M/$S" 2>/dev/null | btrfs receive -q "$M/got" 2>/dev/null
  btrfs subvolume set-default "$(btrfs subvolume list "$M" | awk '/got\/snapshot$/{print $2; exit}')" "$M"
  run; case "$(starts)" in "unknown|its root file system $P2 takes no change (Read-only file system)"*) ! said 'file(s) changed' && ! said 'guest adapted' ;; *) false ;; esac; want "a root that takes no change: starts=unknown, and no step says it was done" $?
  # Not one more file fits on it (no free inode): what is there is still changed.
  newdisk "Linux"; guest "Debian GNU/Linux 12 (bookworm)" debian; umount "$M"; mkfs.ext4 -q -F -N 1200 "$P2"; mount "$P2" "$M"; base "Debian GNU/Linux 12 (bookworm)" debian; mods "$K"
  echo '/dev/sda2 / ext4 defaults 0 1' > "$M/etc/fstab"; ramdisk "$M/boot/initrd.img-$K" "$K" $DRIVERS; : > "$M/boot/vmlinuz-$K"; mkdir -p "$M/etc/initramfs-tools" "$M/etc/udev/rules.d" "$M/many"; : > "$M/etc/initramfs-tools/modules"; tool update-initramfs 'exit 0'
  n=0; while { : > "$M/many/$n"; } 2>/dev/null; do n=$((n+1)); done
  run; mount "$P2" "$M"; [ "$n" -gt 0 ] && [ "$(starts)" = yes ] && grep -q "^UUID=$(uuid "$P2") / " "$M/etc/fstab"; want "a root without room for one more file: adapted, and it starts" $?; umount "$M"
}
# --- The loader a new VM's firmware looks for ------------------------------------
esp() { K=6.4.0-1-default; newdisk "Linux"; guest "$1" "$2"; ramdisk "$M/boot/initrd-$K" "$K" $DRIVERS; tool dracut 'exit 1'; umount "$M"; mount "$P1" "$M"; mkdir -p "$M/EFI/$3"; } # NAME ID FOLDER
case_uefi() {
  local f
  esp "CentOS release 6.10 (Final)" centos redhat; echo grub097 > "$M/EFI/redhat/grub.efi"; echo menu > "$M/EFI/redhat/grub.conf"
  run; mount "$P1" "$M"
  cmp -s "$M/EFI/redhat/grub.efi" "$M/EFI/BOOT/BOOTX64.EFI" && grep -q 'configfile (hd0,0)/EFI/redhat/grub.conf' "$M/EFI/BOOT/BOOTX64.conf" && said 'finished: guest adapted, no warnings'; want "Red Hat 6: grub.efi becomes the standard loader, with a menu that hands over to the system's own" $?
  esp "SUSE Linux Enterprise Server 15 SP6" sles sles; for f in shim.efi grub.efi MokManager.efi grub.cfg; do echo "$f" > "$M/EFI/sles/$f"; done
  run; mount "$P1" "$M"
  [ "$(cat "$M/EFI/BOOT/BOOTX64.EFI")" = shim.efi ] && [ "$(cat "$M/EFI/BOOT/grub.efi")" = grub.efi ] && [ -f "$M/EFI/BOOT/MokManager.efi" ]; want "SUSE: shim.efi, with the loader it starts" $?
  esp "Rocky Linux 9" rocky rocky; for f in shimx64.efi grubx64.efi mmx64.efi grub.cfg; do echo "$f" > "$M/EFI/rocky/$f"; done; mkdir "$M/EFI/rocky/fw"
  run; mount "$P1" "$M"
  [ "$(cat "$M/EFI/BOOT/BOOTX64.EFI")" = shimx64.efi ] && [ -f "$M/EFI/BOOT/grubx64.efi" ]; want "shimx64.efi as before" $?
  # Kept on two disks: the file system is on a RAID set, which has no partition type.
  esp "Debian GNU/Linux 12 (bookworm)" debian debian; for f in shimx64.efi grubx64.efi grub.cfg; do echo "$f" > "$M/EFI/debian/$f"; done; umount "$M"
  cp "$P1" "$W/set.img"; dd if=/dev/zero of="$P1" bs=1M count=1 conv=notrunc status=none; f=$(losetup -f --show "$W/set.img"); mknod /dev/md77 b $((0x$(stat -c %t "$f"))) $((0x$(stat -c %T "$f"))); echo SET=/dev/md77 >> "$W/dev"
  run; mount /dev/md77 "$M"
  [ "$(cat "$M/EFI/BOOT/BOOTX64.EFI")" = shimx64.efi ] && [ -f "$M/EFI/BOOT/grubx64.efi" ] && ! said 'BIOS boot'; want "an EFI partition on a RAID set gets the standard loader too" $?; umount "$M"; losetup -d "$f"; rm -f /dev/md77 "$W/set.img"
  # Hardly any room: the loader and what it starts come first.
  esp "Rocky Linux 9" rocky rocky; for f in fwupdx64 mmx64 shimx64-rocky; do head -c 1500000 /dev/urandom > "$M/EFI/rocky/$f.efi"; done; head -c 900000 /dev/urandom > "$M/EFI/rocky/shimx64.efi"; head -c 1500000 /dev/urandom > "$M/EFI/rocky/grubx64.efi"; echo menu > "$M/EFI/rocky/grub.cfg"
  head -c 400000000 /dev/zero > "$M/fill" 2>/dev/null; truncate -s -3500000 "$M/fill"
  run; mount "$P1" "$M"
  cmp -s "$M/EFI/rocky/shimx64.efi" "$M/EFI/BOOT/BOOTX64.EFI" && cmp -s "$M/EFI/rocky/grubx64.efi" "$M/EFI/BOOT/grubx64.efi" && [ -f "$M/EFI/BOOT/grub.cfg" ] && ! ls "$M/EFI/BOOT" | grep -q hcimig && ! said WARN; want "hardly any room there: the shim and its GRUB, and nobody is asked for more" $?
  # A full partition: nothing half written, and it is said.
  esp "Rocky Linux 9" rocky rocky; head -c 3000000 /dev/urandom > "$M/EFI/rocky/shimx64.efi"; echo grub > "$M/EFI/rocky/grubx64.efi"; head -c 400000000 /dev/zero > "$M/fill" 2>/dev/null; truncate -s -1000000 "$M/fill"
  run; mount "$P1" "$M"
  [ ! -e "$M/EFI/BOOT/BOOTX64.EFI" ] && ! ls "$M/EFI/BOOT" | grep -q hcimig && said 'WARN: ESP .* could not be written (0 MiB free there)\|WARN: ESP .* could not be written (1 MiB free there)' && said 'WARN: ESP .*no fallback loader was installed'; want "a full EFI partition: no loader cut short, and a warning" $?
}
# --- The missing drivers go into the ramdisk the system has ----------------------
ko() { # FILE NAME EXPORTED NEEDED ALIAS: a module as far as depmod reads it
  mkdir -p "$(dirname "$1")"
  perl -e '
    my ($n, $ex, $nd, $al) = @ARGV; binmode STDOUT;
    my $mi = "name=$n\0license=GPL\0" . ($al ? "alias=$al\0" : ""); my $ks = join "", map { "$_\0" } split / /, $ex;
    my ($st, $sy) = ("\0", "\0" x 24);
    for (split / /, $nd) { $sy .= pack "VCCvQ<Q<", length $st, 0x10, 0, 0, 0, 0; $st .= "$_\0" }
    my @s = ([".modinfo", 1, $mi], ["__ksymtab_strings", 1, $ks], [".strtab", 3, $st], [".symtab", 2, $sy]);
    my $ss = "\0"; my ($off, $body, $sh) = (64, "", "\0" x 64);
    for (@s, [".shstrtab", 3, undef]) {
      my $no = length $ss; $ss .= "$_->[0]\0"; my $d = defined $_->[2] ? $_->[2] : $ss; $d .= "\0" x (-length($d) & 7);
      $sh .= pack "VVQ<Q<Q<Q<VVQ<Q<", $no, $_->[1], 0, 0, $off, length(defined $_->[2] ? $_->[2] : $ss), $_->[1] == 2 ? (3, 1) : (0, 0), 8, $_->[1] == 2 ? 24 : 0;
      $body .= $d; $off += length $d;
    }
    print "\x7fELF\2\1\1", "\0" x 9, pack("vvVQ<Q<Q<VvvvvvV0", 1, 62, 1, 0, 0, $off, 0, 64, 0, 0, 64, 6), pack("v", 5), $body, $sh;' "$2" "$3" "$4" "$5" > "$1"
}
tree() { # DIRECTORY KVER MODULE...: a module tree, some modules needing others
  local d=$1/usr/lib/modules/$2 m; mkdir -p "$d/kernel"; echo kernel/fs/ext4/ext4.ko > "$d/modules.builtin"; : > "$d/modules.order"; shift 2
  for m in "$@"; do case $m in
    virtio) ko "$d/kernel/drivers/virtio/virtio.ko" virtio "register_virtio_driver" "" "" ;;
    virtio_blk) ko "$d/kernel/drivers/block/virtio_blk.ko" virtio_blk "" register_virtio_driver "virtio:d00000002v*" ;;
    *) ko "$d/kernel/drivers/x/$m.ko" $m "" "$(case $m in virtio_*) echo register_virtio_driver ;; esac)" "" ;;
  esac; done
}
case_adddrivers() {
  local c pre o; K=5.14.0-503.el9.x86_64
  for c in gzip xz zstd; do printf '#!/bin/sh\necho "%s $*" >> %s/packs\nexec /usr/bin/%s "$@"\n' $c "$W" $c > "$W/stub/$c"; done; chmod +x "$W"/stub/*
  for c in gzip "xz --check=crc32" zstd; do
    newdisk "Linux"; guest "Rocky Linux 9" rocky; rm -rf "$M/usr/lib/modules/$K"; tree "$M" "$K" virtio $DRIVERS vmw_pvscsi; depmod -b "$M" "$K" 2>/dev/null
    # Its modules are packed, those in its ramdisk are not.
    [ "${c%% *}" != xz ] || { find "$M/usr/lib/modules/$K" -name '*.ko' -exec xz {} +; depmod -b "$M" "$K" 2>/dev/null; }
    # A system from before /lib went into /usr.
    [ "$c" != gzip ] || { mkdir "$M/lib.d"; for o in "$M"/usr/lib/*; do ln -s "../usr/lib/${o##*/}" "$M/lib.d/"; done; rm "$M/lib.d/modules" "$M/lib"; mv "$M/usr/lib/modules" "$M/lib.d/"; mv "$M/lib.d" "$M/lib"; }
    rm -rf "$W/t"; tree "$W/t" "$K" vmw_pvscsi sd_mod; mkdir -p "$W/t/usr/lib/systemd" "$W/t/etc/cmdline.d" "$W/e/kernel/x86/microcode"; echo init > "$W/t/init"; echo udevd > "$W/t/usr/lib/systemd/systemd-udevd"; echo cpu > "$W/e/kernel/x86/microcode/GenuineIntel.bin"
    echo "rd.lvm.lv=rl/root" > "$W/t/etc/cmdline.d/90lvm.conf"; ln -s usr/lib "$W/t/lib"; depmod -b "$W/t" "$K" 2>/dev/null
    { ( cd "$W/e" && find . | cpio -o -H newc 2>/dev/null ); ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null | $c ); } > "$M/boot/initramfs-$K.img"; cp "$M/boot/initramfs-$K.img" "$W/had"
    tool dracut 'echo called > /root/called; exit 1'; : > "$W/packs"; run; mount "$P2" "$M"
    [ "$(starts)" = yes ] && said "the missing drivers were added to /boot/initramfs-$K.img" && [ ! -e "$M/root/called" ]; want "${c%% *}: the drivers are added, and no ramdisk is built" $?
    # To look into it, to add to it, to prove the new one; each time is a second or two. (xz: and seven modules.)
    o="$(grep -c '^[a-z]* -dc$' "$W/packs") $(grep -c ' -c$' "$W/packs")"; [ "$o" = "$([ "${c%% *}" = xz ] && echo 10 || echo 3) 1" ]; want "  it was unpacked three times and packed once ($o)" $?
    # As the kernel does it: one archive after the other into one root.
    o=$(( ($(cd "$W/e" && find . | cpio -o -H newc 2>/dev/null | wc -c)) )); rm -rf "$W/n"; mkdir "$W/n"
    tail -c +$((o + 1)) "$M/boot/initramfs-$K.img" | ${c%% *} -dc | ( cd "$W/n" && cpio -idmu --quiet )
    cmp -s <(head -c "$o" "$W/had") <(head -c "$o" "$M/boot/initramfs-$K.img") && [ "$(cat "$W/n/init")" = init ] && [ -L "$W/n/lib" ] &&
      modprobe -d "$W/n" -C /dev/null -S "$K" --show-depends virtio_blk 2>/dev/null | grep -c insmod | grep -qx 2 && grep -q 'virtio:d00000002v.* virtio_blk' "$W/n/lib/modules/$K/modules.alias" && [ -z "$(find "$W/n" -name '*.ko.*')" ]; want "  unpacked it is the old one, and its list knows virtio_blk by the hardware, with the driver it needs" $?
    grep -q '^add_drivers+=" virtio_blk .*sd_mod "$' "$M/etc/dracut.conf.d/99-hcimig.conf" && ! grep -q hostonly "$M/etc/dracut.conf.d/99-hcimig.conf"; want "  later kernels get the drivers too, without a ramdisk for any hardware" $?; umount "$M"
  done
  # A second archive behind the first would be lost: built anew.
  newdisk "Linux"; guest "Rocky Linux 9" rocky; rm -rf "$M/usr/lib/modules/$K"; tree "$M" "$K" virtio $DRIVERS; depmod -b "$M" "$K" 2>/dev/null
  { ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null ); ( cd "$W/e" && find . | cpio -o -H newc 2>/dev/null ); } | gzip > "$M/boot/initramfs-$K.img"
  ramdisk "$M/root/new" "$K" $DRIVERS; tool dracut 'cat /root/new > "$2"'; run; mount "$P2" "$M"
  [ "$(starts)" = yes ] && said 'initramfs rebuilt with dracut' && cmp -s "$M/root/new" "$M/boot/initramfs-$K.img"; want "one with a second archive in it is built anew" $?; umount "$M"
  # One that waits for the old disk is built anew.
  newdisk "Linux"; guest "Rocky Linux 9" rocky; rm -rf "$M/usr/lib/modules/$K"; tree "$M" "$K" virtio $DRIVERS; depmod -b "$M" "$K" 2>/dev/null
  rm "$W/t/etc/cmdline.d/90lvm.conf"; echo 'root=/dev/disk/by-id/scsi-36000c29aaaa-part2' > "$W/t/etc/cmdline.d/95root.conf"; ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null | gzip ) > "$M/boot/initramfs-$K.img"
  ramdisk "$M/root/new" "$K" $DRIVERS; tool dracut 'cat /root/new > "$2"'; run; mount "$P2" "$M"
  [ "$(starts)" = yes ] && said 'initramfs rebuilt with dracut' && grep -q 'hostonly="no"' "$M/etc/dracut.conf.d/99-hcimig.conf"; want "one that names the old disk is built anew, for any hardware" $?; umount "$M"
  rm "$W"/stub/gzip "$W"/stub/xz "$W"/stub/zstd
}
# --- LVM's settings named the old disks, and a full /boot ----------------------------
# The system's LVM is a stand-in: it finds the volume group unless a list or a
# filter names the old disk. Two kernels, each with a ramdisk of 24 MiB in a
# /boot that has no room for the 40 MiB a ramdisk for any hardware takes.
case_lvmset() {
  local id=AAAAaa-BBBB-CCCC-DDDD-EEEE-FFFF-GGGGgg K2=5.14.0-503.14.1.el9_5.x86_64 k f P3; K=5.14.0-570.17.1.el9_6.x86_64
  el9() { # MODULES IN THE RAMDISKS, FILTER LINE OF THE SYSTEM, OF THE RAMDISKS, [LIST IN THEM]
    newdisk "Linux" 'label: gpt\nsize=100MiB, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\nsize=900MiB, type=0FC63DAF-8483-4772-8E79-3D69D8477DE4\nsize=64MiB, type=0FC63DAF-8483-4772-8E79-3D69D8477DE4\n'; P3=${LOOP}p3
    mkfs.vfat -F 32 "$P1" >/dev/null 2>&1; mkfs.ext4 -q -F -m 0 -O ^has_journal "$P3"; guest "Rocky Linux 9" rocky; rm -rf "$M/usr/lib/modules/$K" "$M"/boot/*; mount "$P3" "$M/boot"
    echo "UUID=$(uuid "$P3") /boot ext4 defaults 0 2" >> "$M/etc/fstab"; mkdir -p "$M/etc/lvm/devices" "$M/etc/default"; echo 'GRUB_CMDLINE_LINUX="rd.lvm.lv=rl/data"' > "$M/etc/default/grub"
    printf 'devices {\n%s\n}\n' "$2" > "$M/etc/lvm/lvm.conf"; [ -n "$2" ] || printf 'VERSION=1.1.2\nIDTYPE=sys_serial IDNAME=OLD DEVNAME=/dev/sda3 PVID=%s\n' "${id//-/}" > "$M/etc/lvm/devices/system.devices"
    for k in "$K" "$K2"; do
      tree "$M" "$k" virtio $DRIVERS vmw_pvscsi; depmod -b "$M" "$k" 2>/dev/null; : > "$M/boot/vmlinuz-$k"
      rm -rf "$W/t"; tree "$W/t" "$k" $1; mkdir -p "$W/t/usr/lib/systemd" "$W/t/etc/lvm/devices"; echo init > "$W/t/init"; echo udevd > "$W/t/usr/lib/systemd/systemd-udevd"; ln -s usr/lib "$W/t/lib"; depmod -b "$W/t" "$k" 2>/dev/null
      printf 'devices {\n%s\n}\nglobal {\n\tlocking_type = 4\n}\n' "$3" > "$W/t/etc/lvm/lvm.conf"; [ -z "${4:-}" ] || cp "$M/etc/lvm/devices/system.devices" "$W/t/etc/lvm/devices/"
      head -c 24M /dev/urandom > "$W/t/usr/lib/firmware"; ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null | gzip -1 ) > "$M/boot/initramfs-$k.img" || fail "the made-up /boot is too small"
      cp "$M/boot/initramfs-$k.img" "$W/had-$k"
    done
    tool lvm 'grep -qs OLD /etc/lvm/devices/system.devices && exit 0; case "$(grep "^[[:space:]]*filter" /etc/lvm/lvm.conf)" in ""|*hsv*) echo "  '"$id"' /dev/vda3" ;; esac'
    for k in "$K" "$K2"; do   # what the tool builds: LVM and every driver
      rm -rf "$W/t"; mkdir -p "$W/t/usr/sbin" "$W/t/usr/lib/modules/$k"; : > "$W/t/usr/sbin/lvm"; for f in $DRIVERS; do : > "$W/t/usr/lib/modules/$k/$f.ko"; done
      ( cd "$W/t" && find . | cpio -o -H newc 2>/dev/null | gzip ) > "$M/root/new-$k"
    done
    tool dracut 'echo "$3" >> /root/called; cat "/root/new-$3" > "$2"; [ -e /root/small ] || cat /root/pad >> "$2"'; head -c 40M /dev/zero > "$M/root/pad"
    printf '#!/bin/sh\necho "  %s rl %s"\n' "$id" "$P2" > "$W/stub/pvs"
  }
  opened() { rm -rf "$W/n"; mkdir "$W/n"; gzip -dc "$M/boot/initramfs-$1.img" | ( cd "$W/n" && cpio -idmu --quiet ); }
  after() { run; mount "$P2" "$M" && mount "$P3" "$M/boot"; }
  el9 "vmw_pvscsi sd_mod" "" ""; after
  ls "$M/etc/lvm/devices" | grep -q '^system.devices.hcimig-' && [ ! -e "$M/root/called" ] && [ "$(starts)" = yes ] && ! said 'WARN: .*ramdisk'; want "LVM's list was moved aside, /boot is nearly full: the new VM starts, and no ramdisk is built" $?
  for k in "$K" "$K2"; do
    opened "$k"; said "the missing drivers were added to /boot/initramfs-$k.img" && [ -e "$W/n/usr/lib/modules/$k/kernel/drivers/block/virtio_blk.ko" ] && grep -q 'locking_type = 4' "$W/n/etc/lvm/lvm.conf"; want "  $k: it got the drivers and is otherwise as it was" $?
  done
  el9 "virtio $DRIVERS" "" ""; after
  [ "$(grep -c 'ramdisk kept' "$W/out")" = 2 ] && cmp -s "$M/boot/initramfs-$K.img" "$W/had-$K" && cmp -s "$M/boot/initramfs-$K2.img" "$W/had-$K2" && [ ! -e "$M/root/called" ] && [ "$(starts)" = yes ]; want "the same with the drivers in them: not touched" $?
  # A filter: a ramdisk has the system's own, one was made without it.
  el9 "virtio $DRIVERS" $'\tfilter = [ "a|^/dev/sda|", "r|.*|" ]' $'\tfilter = [ "a|^/dev/sda|", "r|.*|" ]'; after
  opened "$K"; [ ! -e "$M/root/called" ] && [ "$(starts)" = yes ] && said "the settings for the old disks were changed in /boot/initramfs-$K.img" && ! said 'missing drivers were added' && grep -qF 'filter = [ "a|^/dev/x?[hsv]da|", "r|.*|" ]' "$M/etc/lvm/lvm.conf" &&
    [ "$(cat "$W/n/etc/lvm/lvm.conf")" = $'devices {\n\tfilter = [ "a|^/dev/x?[hsv]da|", "r|.*|" ]\n}\nglobal {\n\tlocking_type = 4\n}' ]; want "a filter in the ramdisk's own lvm.conf means the new disks too, and the rest of that file stays" $?
  el9 "virtio $DRIVERS" $'\tfilter = [ "a|^/dev/sda|", "r|.*|" ]' $'\t# filter = [ "a|^/dev/sda|" ]'; after
  [ "$(grep -c 'ramdisk kept' "$W/out")" = 2 ] && [ ! -e "$M/root/called" ] && grep -qF 'x?[hsv]da' "$M/etc/lvm/lvm.conf"; want "  one without that filter is not touched" $?
  # A filter the administrator took out of lvm.conf, or changed, after the ramdisks were made.
  el9 "vmw_pvscsi sd_mod" $'\t# filter = [ "a|.*|" ]' $'\tfilter = [ "a|^/dev/sda3$|", "r|.*|" ]'; after; opened "$K"
  [ ! -e "$M/root/called" ] && [ "$(starts)" = yes ] && said "the missing drivers were added to /boot/initramfs-$K.img" && grep -q '^# hcimig: .*filter = ' "$W/n/etc/lvm/lvm.conf" && ! grep -q '^[[:space:]]*filter' "$W/n/etc/lvm/lvm.conf" && grep -q 'locking_type = 4' "$W/n/etc/lvm/lvm.conf"; want "a filter that only the ramdisk still has is taken out of it" $?
  el9 "vmw_pvscsi sd_mod" $'\tfilter = [ "a|^/dev/[sv]d|", "r|/dev/drbd|", "r|.*|" ] # hsv' $'\tfilter = [ "a|^/dev/sda3$|", "r|.*|" ]'; : > "$M/root/small"; after
  [ "$(sort "$M/root/called" | tr '\n' ' ')" = "$K2 $K " ] && [ "$(starts)" = yes ] && cmp -s "$M/boot/initramfs-$K.img" "$M/root/new-$K"; want "where the system has another filter now, the ramdisk is built anew with it" $?
  # The list in the ramdisk itself (a setting of the administrator's): nothing that is added takes it out.
  el9 "virtio $DRIVERS" "" "" list; : > "$M/root/small"; after
  [ "$(sort "$M/root/called" | tr '\n' ' ')" = "$K2 $K " ] && [ "$(starts)" = yes ] && cmp -s "$M/boot/initramfs-$K.img" "$M/root/new-$K"; want "ramdisks that hold the list are built anew" $?
  umount "$M/boot"; umount "$M"; printf '#!/bin/sh\nexit 0\n' > "$W/stub/pvs"
}
# --- A disk made with sectors of 4096 bytes -----------------------------------------
case_sectors() {
  local was t; K=5.14.0-503.el9.x86_64
  # The disk is read again after its table was written, as partprobe does it.
  { echo '#!/bin/bash'; echo ". $W/dev"; declare -f nodes; echo 'case "$1" in "$LOOP") /usr/sbin/blockdev --rereadpt "$LOOP"; nodes ;; esac; exit 0'; } > "$W/stub/partprobe"
  big() { # LINES FOR sfdisk: the disk as its first machine sees it
    newdisk "Linux"; umount -R "$M" 2>/dev/null; losetup -d "$LOOP"; rm -f "$LOOP"p*; rm -f "$W/disk.img"; truncate -s 1200M "$W/disk.img"
    printf '%b' "$1" | sfdisk -q --sector-size 4096 "$W/disk.img"; attach 4096
    mkfs.vfat -F 32 -S 4096 "$P1" >/dev/null 2>&1; guest "Rocky Linux 9" rocky; ramdisk "$M/boot/initramfs-$K.img" "$K" $DRIVERS; tool dracut 'exit 1'; echo here > "$M/root/file"; umount "$M"
  }
  small() { # and on the new VM: more room, smaller sectors
    was=$(sfdisk --sector-size 4096 -d "$W/disk.img" 2>/dev/null | sed -n 's/^[^ ]*[^0-9]\([0-9]* : .*\)/\1/p'); losetup -d "$LOOP"; rm -f "$LOOP"p*; truncate -s 1201M "$W/disk.img"; attach
    job ".targets[0]={device:\"$LOOP\",size:1259339776} | .machine.disks[0].sector_size=4096"
  }
  big 'label: gpt\nlabel-id: 11111111-2222-4333-8444-555555555555\nfirst-lba: 6\nstart=6, size=70000, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B, name="EFI System"\nstart=76800, size=200000, type=0FC63DAF-8483-4772-8E79-3D69D8477DE4, name="data 1", attrs="GUID:60"\n'; small
  [ ! -b "$P1" ]; want "4096: on a disk with sectors of 512 its partitions are not seen" $?
  run; [ "$(starts)" = yes ] && said "$LOOP: its partition table was made for sectors of 4096 bytes and is now one for this disk's 512"; want "  its table is written for them, and the system on it is adapted" $?
  t=$(sfdisk -d "$LOOP" 2>/dev/null); [ "$(printf '%s\n' "$was" | perl -pe 's/(start= *)(\d+)(, size= *)(\d+)/$1.$2*8 .$3.$4*8/e; s/ +//g')" = "$(printf '%s\n' "$t" | sed -n 's/^[^ ]*[^0-9]\([0-9]* : .*\)/\1/p' | tr -d ' ')" ] && [ "$(printf '%s\n' "$was" | wc -l)" = 2 ] && printf '%s\n' "$t" | grep -qi '^label-id: 11111111-2222-4333-8444-555555555555'; want "  the same partitions: place, size, type, name, identity, marks" $?
  sgdisk -v "$LOOP" 2>&1 | grep -q 'No problems found'; want "  both copies of the table are whole, the second at the end of the larger disk" $?
  e2fsck -fn "$P2" >/dev/null 2>&1 && mount -o ro "$P2" "$M" && [ "$(cat "$M/root/file")" = here ] && umount "$M" && mount -o ro "$P1" "$M" && umount "$M"; want "  the file systems open" $?
  head -c 65536 "$LOOP" > "$W/t1"; run; [ "$(starts)" = yes ] && ! said 'sectors of 4096' && cmp -s "$W/t1" <(head -c 65536 "$LOOP"); want "  a second run changes nothing more" $?
  # An MBR says nothing of its sectors.
  big 'label: dos\nstart=256, size=70000, type=c\nstart=76800, size=200000, type=83, bootable\n'; small; job '.machine.disks[0].table="mbr"'; run
  [ "$(starts)" = yes ] && said 'is now one for this disk' && sfdisk -d "$LOOP" 2>/dev/null | grep -q 'p2 : start= *614400, size= *1600000, type=83, bootable'; want "4096, MBR: the same" $?
  head -c 512 "$LOOP" > "$W/t1"; run; [ "$(starts)" = yes ] && ! said 'sectors of 4096' && cmp -s "$W/t1" <(head -c 512 "$LOOP"); want "  a second run changes nothing more" $?
  # NTFS cannot be used there.
  big 'label: gpt\nstart=256, size=70000, type=C12A7328-F81F-11D2-BA4B-00A0C93EC93B\nstart=76800, size=200000, type=EBD0A0A2-B9E5-4433-87C0-68B6B72699C7\n'; printf '\353R\220NTFS    ' | dd of="$P2" conv=notrunc status=none; sync; small
  head -c 65536 "$LOOP" > "$W/t1"; run; cmp -s "$W/t1" <(head -c 65536 "$LOOP") && said "WARN: $LOOP was made with sectors of 4096 bytes and holds partitions of Windows"; want "4096 with NTFS: named, and nothing is written to it" $?
  printf '#!/bin/sh\nexit 0\n' > "$W/stub/partprobe"
}
# --- Rules of udev that know a disk by its serial number ------------------------------
case_diskrules() {
  local u f n; K=5.14.0-503.el9.x86_64; f=etc/udev/rules.d/99-hcimig-disks.rules
  rules() { # RULE...: a guest with these rules; sda2 stands for the database's partition
    newdisk "Linux"; guest "Oracle Linux Server 9" ol; ramdisk "$M/boot/initramfs-$K.img" "$K" $DRIVERS; tool dracut 'exit 1'; mkdir -p "$M/etc/udev/rules.d"
    printf '%s\n' "# names for ASM" "$@" > "$M/etc/udev/rules.d/99-oracle-asmdevices.rules"; cp "$M/etc/udev/rules.d/99-oracle-asmdevices.rules" "$W/had"; umount "$M"
    job '.machine.dev_aliases={"/dev/disk/by-id/scsi-36000c29aaaabbbbccccddddeeee0001f":"sda","/dev/disk/by-id/scsi-36000c29aaaabbbbccccddddeeee0001f-part1":"sda1","/dev/disk/by-id/scsi-36000c29aaaabbbbccccddddeeee0001f-part2":"sda2","/dev/disk/by-id/wwn-0x6000c29aaaabbbbccccddddeeee0001f-part2":"sda2","/dev/disk/by-id/ata-VBOX_HARDDISK_VB12345678-9abcdef0-part2":"sda2"}'"${PATHS:-}"
    u=$(blkid -p -s PART_ENTRY_UUID -o value "$P2"); run; mount "$P2" "$M"; cmp -s "$W/had" "$M/etc/udev/rules.d/99-oracle-asmdevices.rules" || fail "the system's own rules were changed"
  }
  has() { grep -qxF -- "$1" "$M/$f"; }
  rules 'KERNEL=="sd?2", SUBSYSTEM=="block", PROGRAM=="/usr/lib/udev/scsi_id -g -u -d /dev/$parent", RESULT=="36000c29aaaabbbbccccddddeeee0001f", SYMLINK+="oracleasm/asm-disk1", OWNER="oracle", GROUP="dba", MODE="0660"'
  has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"oracleasm/asm-disk1\", OWNER=\"oracle\", GROUP=\"dba\", MODE=\"0660\"" && [ "$(grep -c '^SUB' "$M/$f")" = 1 ] && ! said 'WARN' && [ "$(starts)" = yes ]; want "a partition known by scsi_id: the same name and owner by its own identity" $?; umount "$M"
  rules 'ACTION=="add|change", ENV{DEVTYPE}=="partition", ENV{ID_SERIAL}=="36000C29AAAABBBBCCCCDDDDEEEE0001F", \' '  KERNEL=="sd[a-c]2", OWNER="grid", RUN+="/bin/sh -c '"'"'mknod /dev/asmdisk1 b $major $minor; chown grid:asmadmin /dev/asmdisk1'"'"'"' 'KERNEL=="sd*2", ENV{ID_WWN}=="0x6000c29aaaabbbbccccddddeeee0001f", NAME="oracleasm/w%n"' 'KERNEL=="sd*2", ENV{ID_SERIAL_SHORT}=="VB12345678-9abcdef0", SYMLINK+="asm-v"'
  has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", OWNER=\"grid\", RUN+=\"/bin/sh -c 'mknod /dev/asmdisk1 b \$major \$minor; chown grid:asmadmin /dev/asmdisk1'\"" && has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"oracleasm/w%n\"" && has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"asm-v\"" && ! said WARN; want "a rule over two lines, the other ways to write the number, and a node made by a program" $?; umount "$M"
  rules 'KERNEL=="sd?", ENV{ID_SERIAL}=="36000c29aaaabbbbccccddddeeee0001f", SYMLINK+="asm-whole"' 'KERNEL=="sd?2", ENV{ID_SERIAL}=="36000c29aaaabbbbccccddddeeee0001f", SYMLINK+="asm-%c"' 'KERNEL=="sd?2", ENV{ID_SERIAL}=="36000c29ffffffffffffffffffffffff", SYMLINK+="asm-other"' 'KERNEL=="eth*", ATTR{address}=="00:50:56:00:00:01", NAME="eth0"'
  [ ! -e "$M/$f" ] && said 'WARN: udev gives these disks their names and owners by a serial number .*rules.d, 99-oracle-asmdevices.rules line 2 (sda); 99-oracle-asmdevices.rules line 3 (sda2). Change these rules'; want "a whole disk and a rule that cannot be read: named, not guessed" $?; umount "$M"
  # Two disks with several paths, as the agent records them: the second has no partitions.
  PATHS='| .machine.disks[0].name="mapper/asm1" | .machine.dev_aliases={"/dev/mapper/asm1":"mapper/asm1","/dev/mapper/asm1p1":"asm1p1","/dev/mapper/asm1p2":"asm1p2","/dev/mapper/asm2":"mapper/asm2","/dev/disk/by-id/dm-uuid-mpath-3600a0980aaaabbbb":"mapper/asm1","/dev/disk/by-id/dm-uuid-part1-mpath-3600a0980aaaabbbb":"asm1p1","/dev/disk/by-id/dm-uuid-part2-mpath-3600a0980aaaabbbb":"asm1p2","/dev/disk/by-id/dm-uuid-mpath-3600a0980ccccdddd":"mapper/asm2","/dev/disk/by-id/scsi-3600a0980aaaabbbb":"mapper/asm1","/dev/disk/by-id/scsi-3600a0980aaaabbbb-part2":"asm1p2"}'
  rules 'KERNEL=="dm-*", ENV{DM_NAME}=="asm*p2", OWNER:="grid", GROUP:="asmadmin", MODE:="660"' 'ENV{DM_UUID}=="part2-mpath-3600a0980aaaabbbb", ENV{DM_NAME}!="asm1p1", SYMLINK+="oracleasm/a"' 'ENV{DM_NAME}=="vg-lv", OWNER="mail"'
  has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", OWNER:=\"grid\", GROUP:=\"asmadmin\", MODE:=\"660\", SYMLINK+=\"mapper/asm1p2\"" && has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"oracleasm/a\", SYMLINK+=\"mapper/asm1p2\"" && [ "$(grep -c '^SUB' "$M/$f")" = 2 ] && ! said WARN; want "a disk that had several paths: its partition keeps the owner and its name in /dev/mapper" $?; umount "$M"
  rules 'KERNEL=="sd?2", PROGRAM=="/usr/lib/udev/scsi_id -g -u -d /dev/$parent", RESULT=="3600a0980aaaabbbb", SYMLINK+="asm-a"' 'KERNEL=="sd?1", RESULT=="3600a0980aaaabbbb", SYMLINK+="asm-b"' 'KERNEL!="dm-*", ENV{DM_NAME}=="asm1p2", OWNER="mail"'
  has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"asm-a\", SYMLINK+=\"mapper/asm1p2\"" && [ "$(grep -c '^SUB' "$M/$f")" = 1 ] && ! said WARN; want "  a rule for one of its paths is followed too" $?; umount "$M"
  rules 'KERNEL=="dm-*", ENV{DM_UUID}=="mpath-3600a0980aaaabbbb", OWNER="grid"' 'ENV{DM_NAME}=="asm*", OWNER="oracle"'
  has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", OWNER=\"oracle\", SYMLINK+=\"mapper/asm1p2\"" && [ "$(grep -c '^SUB' "$M/$f")" = 2 ] && said 'rules.d, 99-oracle-asmdevices.rules line 2 (mapper/asm1); 99-oracle-asmdevices.rules line 3 (mapper/asm2). Change these rules'; want "  the disk itself, and one without partitions, are named" $?; umount "$M"; PATHS=
  # A VirtIO disk (HCI, KVM, AHV): the number its platform gave it, which can be short.
  for n in 3205358252958-4 db1; do
    PATHS='| .machine.disks[0].name="vda" | .machine.dev_aliases={"/dev/disk/by-id/virtio-'"$n"'":"vda","/dev/disk/by-id/virtio-'"$n"'-part2":"vda2","/dev/disk/by-id/lvm-pv-uuid-db2":"vda2"}'
    rules 'KERNEL=="vd?2", SUBSYSTEM=="block", ENV{ID_SERIAL}=="'"$n"'", SYMLINK+="oracleasm/v", OWNER="grid"' 'KERNEL=="vd?2", ENV{ID_SERIAL}=="db2", OWNER="mail"' 'KERNEL=="vd?2", PROGRAM=="/sbin/which", RESULT=="db1", OWNER="mail"'
    has "SUBSYSTEM==\"block\", ENV{ID_PART_ENTRY_UUID}==\"$u\", SYMLINK+=\"oracleasm/v\", OWNER=\"grid\"" && [ "$(grep -c '^SUB' "$M/$f")" = 1 ] && ! said WARN; want "a partition of a VirtIO disk, by the number of its platform" $?; umount "$M"
  done; PATHS=
  rules 'KERNEL=="sd*", SUBSYSTEM=="block", ENV{DM_MULTIPATH_DEVICE_PATH}=="1", GROUP="disk"'
  [ ! -e "$M/$f" ] && ! said WARN; want "rules without a serial number are no matter for this" $?; umount "$M"
}
# --- Windows XP on FAT32 --------------------------------------------------------------
case_fat32() {
  local C S='HKEY_LOCAL_MACHINE\SYSTEM' W5='HKEY_LOCAL_MACHINE\SOFTWARE\Microsoft' tok=0123456789abcdef0123456789abcdef
  command -v hivexregedit >/dev/null 2>&1 || { apt-get update -qq; DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends libhivex-bin libwin-hivex-perl python3-minimal; } >/dev/null 2>&1
  sed -n '/^cat > "\$T\/mkhive.py"/,/^PY$/p' /src/scripts/test-finalize-winvirtio.sh | sed '1d;$d' > "$W/mkhive.py"
  # hcimig's own program for registry files has its tests elsewhere.
  printf '#!/bin/sh\ncase "$2" in settle) cp "$3" "$4"; echo clean ;; put) cat "$3" > "$4" ;; esac\n' > "$W/hcimig"; chmod +x "$W/hcimig"; export HCIMIG_BIN=$W/hcimig
  newdisk "Microsoft Windows XP" 'label: dos\nsize=300MiB, type=c\ntype=c, bootable\n'
  job ".machine.firmware=\"bios\" | .options += {tools_report_token:\"$tok\",tools_report_job:\"j1\",tools_report_url:\"https://192.0.2.10:8443\"}"
  mkfs.vfat -F 32 "$P1" >/dev/null; mkfs.vfat -F 32 "$P2" >/dev/null   # files, and the system
  mount "$P2" "$M"; C=$M/WINDOWS/system32/config; mkdir -p "$C" "$M/WINDOWS/Temp"; python3 "$W/mkhive.py" "$C/system"; python3 "$W/mkhive.py" "$C/software"
  { printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s\\Select]\r\n"Current"=dword:00000001\r\n\r\n[%s\\ControlSet001]\r\n\r\n[%s\\ControlSet001\\Services]\r\n\r\n' "$S" "$S" "$S"
    printf '[%s\\ControlSet001\\Services\\%s]\r\n"Start"=dword:00000004\r\n\r\n' "$S" atapi "$S" intelide; } > "$W/s.reg"
  printf 'Windows Registry Editor Version 5.00\r\n\r\n[%s]\r\n\r\n[%s\\Windows NT]\r\n\r\n[%s\\Windows NT\\CurrentVersion]\r\n"ProductName"="Microsoft Windows XP"\r\n"CurrentVersion"="5.1"\r\n"CurrentBuildNumber"="2600"\r\n\r\n' "$W5" "$W5" "$W5" > "$W/w.reg"
  hivexregedit --merge --prefix "$S" "$C/system" "$W/s.reg" && hivexregedit --merge --prefix 'HKEY_LOCAL_MACHINE\SOFTWARE' "$C/software" "$W/w.reg"; want "the registry of the made-up Windows" $?
  run; [ "$(starts)" = yes ] && said 'RESULT os=windows|Microsoft Windows XP' && said "Windows system volume on $P2"; want "a Windows on FAT32 is found, behind a FAT32 of files, and adapted" $?
  mount "$P2" "$M"; [ "$(hivexget "$C/system" '\ControlSet001\Services\intelide' Start | tr -dc 0-9)" = 0 ] && [ -f "$C/system.hcimig-bak" ]; want "its disk driver starts with the system, and the registry file as it was is beside it" $?
  ! grep -rqa "$tok" "$M" && said 'has no rights: its users can change every file'; want "FAT32 has no rights: no code for a report is put there, and the record says so" $?; umount "$M"
}
uki() { # FILE KVER RAMDISK: an EFI program with the sections .uname and .initrd
  perl -e '
    my ($k, $r) = @ARGV; local $/; open F, "<", $r; binmode F; my $i = <F>; binmode STDOUT;
    my $h = "MZ" . ("\0" x 58) . pack("V", 64) . "PE\0\0" . pack("v2V3v2", 0x8664, 2, 0, 0, 0, 0, 0);
    $h .= pack("a8V4x16", ".uname", length $k, 0, length $k, 512) . pack("a8V4x16", ".initrd", length $i, 0, length($i) + 100, 1024);
    print $h, "\0" x (512 - length $h), $k, "\0" x (512 - length $k), $i, "\0" x 100;' "$2" "$3" > "$1"
}

[ $# -gt 0 ] || set -- $(declare -F | sed -n 's/^declare -f case_//p')
for c in "$@"; do echo "--- $c"; "case_$c"; done
echo; if [ "$FAILS" = 0 ]; then echo "PASS test-finalize-guests"; else echo "$FAILS check(s) failed"; exit 1; fi
